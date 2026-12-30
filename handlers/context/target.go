package context

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"math"
	"slices"
	"sort"
	"time"

	"github.com/georgejieh/da-yu/artifact"
	"github.com/georgejieh/da-yu/controlplane"
	modelhandler "github.com/georgejieh/da-yu/handlers/model"
	targethandler "github.com/georgejieh/da-yu/handlers/target"
	"github.com/georgejieh/da-yu/internal/evidence"
	memorycore "github.com/georgejieh/da-yu/internal/memory"
	"github.com/georgejieh/da-yu/internal/provider"
	"github.com/georgejieh/da-yu/internal/review"
	"github.com/georgejieh/da-yu/internal/sourceoutput"
)

// TargetContextSource is an index context source that also plans the
// context of one unit of a codebase review: index context for the unit's
// ranges of the head, the codebase overview of the head, and the host facts
// about the unit's module, package, features and boundary breaches.
type TargetContextSource interface {
	IndexContextSource
	TargetContextPlan(ctx context.Context, repository evidence.RepositoryIdentity, head evidence.RevisionIdentity, files []review.ReviewTargetFile) (review.ContextPlan, review.ReviewTargetFacts, error)
}

// targetMemoryActor is the memory actor of a codebase review's scope; a
// codebase review retrieves no memory.
const targetMemoryActor = "local-reviewer"

// TargetUnitBytes is the most text one unit of a codebase review may hold
// under a budget: half the source bytes the budget allows, and at most
// target.MaxUnitBytes.
func TargetUnitBytes(budget review.ContextBudget) int {
	if budget == (review.ContextBudget{}) {
		budget = review.DefaultContextBudget()
	}
	return min(int(budget.MaxSourceBytes()/2), targethandler.MaxUnitBytes)
}

// TargetablePath reports whether a codebase review may review a file: not
// a vendored, lock, minified or source-map file.
func TargetablePath(filePath string) bool {
	return !excludedFallbackPath(filePath)
}

// WithReviewTarget returns a copy of a route-granting handler that assembles
// the context of one unit of a codebase review from the output of a target
// task, with note as the reviewer's note. It takes no change intent, check
// runs, finding focus or policy tree. The note is bound into the handler
// identity.
func (h *Handler) WithReviewTarget(note string) (*Handler, error) {
	if h == nil || h.Validate() != nil || h.packetOnly || h.pipeline != nil || h.target || !nilInterface(h.intent) || !h.checkRuns.IsZero() || h.focus != nil || !nilInterface(h.policy) {
		return nil, ErrInvalidHandler
	}
	if _, err := targetIntent(note); err != nil {
		return nil, ErrInvalidHandler
	}
	value := *h
	value.target, value.note = true, note
	value.identity = value.deriveIdentity()
	if value.Validate() != nil {
		return nil, ErrInvalidHandler
	}
	return &value, nil
}

// WithTargetCheckRuns returns a copy of a target-mode handler whose packets
// carry runs, the failing check entries that name the unit, as
// target_check_runs. They are bound into the handler identity.
func (h *Handler) WithTargetCheckRuns(runs review.TargetCheckRuns) (*Handler, error) {
	if h == nil || h.Validate() != nil || !h.target || !h.targetCheckRuns.IsZero() || runs.IsZero() {
		return nil, ErrInvalidHandler
	}
	value := *h
	value.targetCheckRuns = runs
	value.identity = value.deriveIdentity()
	return &value, nil
}

func bindReviewTarget(handler, note, checkRuns string) string {
	encoded, _ := json.Marshal(struct {
		Contract  string `json:"contract"`
		Version   int    `json:"version"`
		Handler   string `json:"handler"`
		Note      string `json:"reviewer_note"`
		CheckRuns string `json:"target_check_runs,omitempty"`
	}{"da-yu/review-target-context-assembly-handler", 1, handler, note, checkRuns})
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:])
}

// validTarget checks a target-mode handler: no change intent, check runs,
// finding focus or policy tree, and an index source that plans units.
func (h *Handler) validTarget() bool {
	if !h.target {
		return h.note == "" && h.targetCheckRuns.IsZero()
	}
	if !nilInterface(h.intent) || !h.checkRuns.IsZero() || h.focus != nil || !nilInterface(h.policy) {
		return false
	}
	if !nilInterface(h.index) {
		if _, ok := h.index.(TargetContextSource); !ok {
			return false
		}
	}
	_, err := targetIntent(h.note)
	return err == nil
}

// targetIntent is the stated intent of a codebase review: the reviewer's
// note alone.
func targetIntent(note string) (review.StatedIntent, error) {
	intent, err := review.NewStatedIntent(nil, false)
	if err != nil {
		return review.StatedIntent{}, err
	}
	return intent.WithReviewerNote(note)
}

// assembleTarget assembles the packet of one unit of a codebase review
// within maxSourceBytes. Every review_target source is bound again from the
// head snapshot the target task bound; the target result names files and
// lines, never text. Index context comes from the bound source's unit plan,
// with no enclosing symbols and nothing inside the unit's ranges.
// Repository instruction files come from the head. A unit whose ranges do
// not all fit fails; nothing is left out of it.
func (h *Handler) assembleTarget(ctx context.Context, request controlplane.TaskExecutionRequest, readAt, createdAt time.Time, maxSourceBytes uint32, plans *contextPlanCache) (contextAssembly, provider.Request, controlplane.RunFailure) {
	fail := func(code controlplane.RunFailure) (contextAssembly, provider.Request, controlplane.RunFailure) {
		return contextAssembly{}, provider.Request{}, code
	}
	dependency, ok := request.DependencyOutput("target")
	if !ok || !dependency.Available() {
		return fail(controlplane.RunFailureInvalidInput)
	}
	scope := request.Plan().Scope()
	targetArtifact, err := h.store.Get(ctx, scope, dependency.OutputIdentity(), readAt)
	if err != nil {
		return fail(readFailure(ctx, err))
	}
	result, err := targethandler.ParseResultArtifact(targetArtifact)
	if err != nil || !h.targetCheckRuns.IsZero() && h.targetCheckRuns.Commit() != result.Head.Digest() {
		return fail(controlplane.RunFailureInvalidInput)
	}
	headArtifact, err := h.store.Get(ctx, scope, result.SnapshotArtifact, readAt)
	if err != nil {
		return fail(readFailure(ctx, err))
	}
	head, err := sourceoutput.ParseSnapshotArtifact(headArtifact)
	if err != nil || head.Identity() != result.SnapshotIdentity || head.ManifestIdentity() != result.ManifestIdentity || head.RevisionIdentity() != result.Head.Identity() ||
		head.RepositoryIdentity() != result.Repository.Identity() || headArtifact.Classification() != targetArtifact.Classification() || headArtifact.Protection() != targetArtifact.Protection() {
		return fail(controlplane.RunFailureInvalidInput)
	}
	budget := h.contextBudget()
	if len(result.Files) > review.MaxReviewTargetFiles || result.Bytes() > TargetUnitBytes(budget) {
		return fail(controlplane.RunFailureResourceLimit)
	}
	memoryScope, err := memorycore.NewScope(scope.TenantID(), scope.RepositoryID(), targetMemoryActor, memorycore.RefVisibilityExact, result.Head.Identity(), []string{"."})
	if err != nil {
		return fail(controlplane.RunFailureInvalidInput)
	}
	contents, manifest, expires, loadFailure := h.loadHead(ctx, scope, head, readAt, minimumTime(targetArtifact.ExpiresAt(), headArtifact.ExpiresAt()))
	if loadFailure != 0 {
		return fail(loadFailure)
	}
	defer clearContents(contents)
	files := make([]review.ReviewTargetFile, 0, len(result.Files))
	candidates := make([]review.ContextSource, 0, maximumContextCandidates)
	var reviewed []string
	for _, file := range result.Files {
		content, exists := contents[file.Path]
		if !exists || !memoryScope.AllowsPath(file.Path) || h.filtered(file.Path) || !TargetablePath(file.Path) || !isFallbackText(content) {
			return fail(controlplane.RunFailureInvalidInput)
		}
		repositoryFile, err := evidence.NewRepositoryFile(file.Path, content)
		if err != nil || repositoryFile.Identity() != file.FileIdentity || repositoryFile.Digest() != file.FileDigest {
			return fail(controlplane.RunFailureInvalidInput)
		}
		rangeValue, err := evidence.NewSourceRange(file.Path, file.StartLine, file.EndLine)
		if err != nil {
			return fail(controlplane.RunFailureInvalidInput)
		}
		slice, ok := physicalLineSlice(content, file.StartLine, file.EndLine)
		if !ok {
			return fail(controlplane.RunFailureInvalidInput)
		}
		binding, err := evidence.BindSourceSlice(repositoryFile, content, rangeValue, slice)
		if err != nil || binding.Identity() != file.BindingIdentity || binding.SliceBytes() != file.Bytes {
			return fail(controlplane.RunFailureInvalidInput)
		}
		evidenceItem, err := evidence.NewEvidenceItem(binding.Identity(), evidence.EvidenceKindSource, binding.SliceDigest(), rangeValue)
		if err != nil {
			return fail(controlplane.RunFailureInvalidInput)
		}
		source, err := review.NewBoundContextSource(review.ContextStageReviewTarget, memorycore.TaintRepositoryControlled, evidenceItem, slice, binding)
		if err != nil {
			return fail(controlplane.RunFailureInvalidInput)
		}
		candidates = append(candidates, source)
		files = append(files, review.ReviewTargetFile{Path: file.Path, StartLine: file.StartLine, EndLine: file.EndLine, Part: file.Part, Parts: file.Parts})
		reviewed = append(reviewed, file.Path)
	}
	reviewed = slices.Compact(reviewed)
	pathInstructions, err := review.SelectPathInstructions(h.pathInstructions, reviewed)
	if err != nil {
		return fail(controlplane.RunFailureInvalidInput)
	}
	learnings, err := h.contextLearnings(reviewed)
	if err != nil {
		return fail(controlplane.RunFailureInvalidInput)
	}
	limits, err := review.NewContextLimits(maxSourceBytes, 0)
	if err != nil {
		return fail(controlplane.RunFailureInternal)
	}
	selection, err := review.SelectContextSources(candidates, limits)
	if err != nil || selection.SelectedCount() != len(candidates) {
		return fail(controlplane.RunFailureResourceLimit)
	}
	// Instruction files and intent documents of the head are kept only when
	// they fit after every target source; a target file is never also
	// instruction context.
	tree, omissions, failureCode := h.instructionTreeFiles(ctx, result.Repository, head)
	if failureCode != 0 {
		return fail(failureCode)
	}
	tree = slices.DeleteFunc(tree, func(file treeFile) bool { return slices.Contains(reviewed, file.path) })
	withInstructions, omissions, failureCode := appendRepositoryInstructionCandidates(tree, contents, memoryScope, candidates, omissions, reviewed, pathInstructions.Bytes())
	if failureCode != 0 {
		return fail(failureCode)
	}
	if len(withInstructions) > len(candidates) {
		var instructions []review.ContextSource
		instructions, omissions, failureCode = fitRepositoryInstructionCandidates(selection, withInstructions[len(candidates):], omissions, limits)
		if failureCode != 0 {
			return fail(failureCode)
		}
		candidates = append(candidates, instructions...)
		if selection, err = review.SelectContextSources(candidates, limits); err != nil {
			return fail(controlplane.RunFailureResourceLimit)
		}
	}
	free := func() int {
		return int(limits.MaxSourceBytes()) - int(selection.SelectedBytes())
	}
	pathInstructions = pathInstructions.Fit(free())
	learnings = learnings.Fit(free() - pathInstructions.Bytes())
	intent, err := targetIntent(h.note)
	if err != nil {
		return fail(controlplane.RunFailureInvalidInput)
	}
	intent = intent.Fit(free() - pathInstructions.Bytes() - learnings.Bytes())
	if !plans.planned {
		plans.plan, plans.facts, plans.failure = h.targetContextPlan(ctx, result.Repository, result.Head, files)
		plans.expires, plans.planned = expires, true
	}
	if plans.failure != 0 {
		return fail(plans.failure)
	}
	expires = minimumTime(expires, plans.expires)
	plan := targetPlan(plans.plan, files)
	facts := plans.facts
	facts.UnitID, facts.CommitID, facts.Files = result.UnitID, result.Head.Digest(), files
	left := free() - pathInstructions.Bytes() - learnings.Bytes() - intent.TextBytes()
	checkRuns := h.targetCheckRuns.Fit(left, math.MaxInt)
	left -= checkRuns.Bytes()
	codebase := review.NewTargetContextCodebase(h.filteredCodebase(plan.Codebase), min(budget.CodebaseBytes(), left))
	fit, failureCode := fitIndexContext(plan, contents, memoryScope, selection.SelectedSources(), left-codebase.Bytes(), review.MaxSelectedContextSources-selection.SelectedCount(), maximumContextCandidates-len(candidates))
	if failureCode == 0 {
		failureCode = h.markNotReviewed(fit.sources)
	}
	if failureCode != 0 {
		return fail(failureCode)
	}
	if len(fit.sources) > 0 {
		candidates = append(candidates, fit.sources...)
		if selection, err = review.SelectContextSources(candidates, limits); err != nil {
			return fail(controlplane.RunFailureResourceLimit)
		}
	}
	ranges := make([]evidence.SourceRange, 0, selection.SelectedCount())
	for _, source := range selection.SelectedSources() {
		ranges = append(ranges, source.EvidenceItem().SourceRange())
	}
	snapshot, err := review.NewAcquiredReviewPipelineSnapshot(scope.ReviewRunID(), manifest, ranges)
	if err != nil {
		return fail(controlplane.RunFailureInvalidInput)
	}
	if omissions, err = collapseOmissions(omissions); err != nil {
		return fail(controlplane.RunFailureResourceLimit)
	}
	// The packet needs one memory retrieval; a codebase review retrieves
	// none.
	query, err := memorycore.NewLexicalQuery(memoryScope, files[0].Path, nil, nil, createdAt, 1)
	if err != nil {
		return fail(controlplane.RunFailureInvalidInput)
	}
	retrieval, err := memorycore.NewLexicalRetrieval(memoryScope, query, 0, nil)
	if err != nil {
		return fail(controlplane.RunFailureInvalidInput)
	}
	packet, err := review.NewContextPacketWithAccounting(scope, memoryScope, snapshot, review.ContextTaskTargetCandidateGeneration, candidates, []memorycore.LexicalRetrieval{retrieval}, omissions, limits)
	if err != nil {
		return fail(controlplane.RunFailureInvalidInput)
	}
	if !h.specialist.IsZero() {
		if packet, err = packet.WithSpecialist(h.specialist); err != nil {
			return fail(controlplane.RunFailureInvalidInput)
		}
	}
	if !intent.IsZero() {
		if packet, err = packet.WithStatedIntent(intent); err != nil {
			return fail(controlplane.RunFailureInvalidInput)
		}
	}
	reviewTarget, err := review.NewContextReviewTarget(facts)
	if err != nil {
		return fail(controlplane.RunFailureInvalidInput)
	}
	if reviewTarget = reviewTarget.Within(packet.TargetFieldRoom()); reviewTarget.IsZero() {
		return fail(controlplane.RunFailureResourceLimit)
	}
	if packet, err = packet.WithReviewTarget(reviewTarget); err != nil {
		return fail(controlplane.RunFailureInvalidInput)
	}
	if pathInstructions = pathInstructions.FitFields(packet.CodebaseFieldRoom()); !pathInstructions.IsZero() {
		if packet, err = packet.WithPathInstructions(pathInstructions); err != nil {
			return fail(controlplane.RunFailureInvalidInput)
		}
	}
	if learnings = learnings.FitFields(packet.CodebaseFieldRoom()); !learnings.IsZero() {
		if packet, err = packet.WithLearnings(learnings); err != nil {
			return fail(controlplane.RunFailureInvalidInput)
		}
	}
	if checkRuns = checkRuns.Fit(math.MaxInt, packet.CodebaseFieldRoom()); !checkRuns.IsZero() {
		if packet, err = packet.WithTargetCheckRuns(checkRuns); err != nil {
			return fail(controlplane.RunFailureInvalidInput)
		}
	}
	if codebase = codebase.Within(packet.CodebaseFieldRoom()); codebase.Account().Included {
		if packet, err = packet.WithCodebase(codebase); err != nil {
			return fail(controlplane.RunFailureInvalidInput)
		}
	}
	// The stored codebase summary takes only what every other part of the
	// packet left.
	summary := plan.CodebaseSummary.Fit(free()-pathInstructions.Bytes()-learnings.Bytes()-intent.TextBytes()-checkRuns.Bytes()-codebase.Bytes(), packet.CodebaseSummaryFieldRoom())
	if !summary.IsZero() {
		if packet, err = packet.WithCodebaseSummary(summary); err != nil {
			return fail(controlplane.RunFailureInvalidInput)
		}
	}
	packet, err = packet.WithContextManifest(review.ContextManifestSpec{Budget: budget, Plan: plan, Included: fit.included, Omitted: fit.omitted, Codebase: codebase.Account()})
	if err != nil {
		return fail(controlplane.RunFailureInvalidInput)
	}
	providerRequest, err := packet.ProviderRequest()
	if err != nil {
		return fail(controlplane.RunFailureInternal)
	}
	if packet, err = packet.WithEstimatedTokens(uint32(min(budget.Estimate(providerRequest), math.MaxUint32))); err != nil {
		return fail(controlplane.RunFailureInvalidInput)
	}
	if providerRequest, err = packet.ProviderRequest(); err != nil {
		return fail(controlplane.RunFailureInternal)
	}
	provenance := []string{targetArtifact.Identity(), headArtifact.Identity()}
	sort.Strings(provenance)
	contextArtifact, err := artifact.New(scope, artifact.KindContextPacket, "application/json", targetArtifact.Classification(), artifact.OriginHost, targetArtifact.Protection(), provenance, providerRequest.Payload(), createdAt, expires)
	if err != nil {
		return fail(controlplane.RunFailureResourceLimit)
	}
	return contextAssembly{InvestigationAssembly: modelhandler.InvestigationAssembly{
		Packet: packet, Snapshot: snapshot, MemoryScope: memoryScope, InitialContextArtifact: contextArtifact,
		OmittedSources: fit.omittedSources, OmittedSourcesNotListed: fit.omittedNotListed, HeadSnapshotArtifact: headArtifact,
	}, head: head, sourceBytes: selection.SelectedBytes() + uint32(pathInstructions.Bytes()) + uint32(learnings.Bytes()) + uint32(intent.TextBytes()) + uint32(checkRuns.Bytes()) + uint32(codebase.Bytes()) + uint32(summary.Bytes())}, providerRequest, 0
}

// targetContextPlan asks the bound source for the unit's plan and facts. A
// failure of the source leaves the unit without index context and facts,
// recorded as the index state; only cancellation fails the task.
func (h *Handler) targetContextPlan(ctx context.Context, repository evidence.RepositoryIdentity, head evidence.RevisionIdentity, files []review.ReviewTargetFile) (review.ContextPlan, review.ReviewTargetFacts, controlplane.RunFailure) {
	source, ok := h.index.(TargetContextSource)
	if nilInterface(h.index) || !ok {
		return review.UnavailableContextPlan(review.ContextIndexUnavailable), review.ReviewTargetFacts{}, 0
	}
	plan, facts, err := source.TargetContextPlan(ctx, repository, head, files)
	if ctx.Err() != nil {
		return review.ContextPlan{}, review.ReviewTargetFacts{}, controlplane.RunFailureCanceled
	}
	if err != nil {
		return review.UnavailableContextPlan(review.ContextIndexFailed), review.ReviewTargetFacts{}, 0
	}
	switch plan.State {
	case review.ContextIndexUsed:
		return plan, facts, 0
	case review.ContextIndexUnavailable, review.ContextIndexOverBudget:
		return review.UnavailableContextPlan(plan.State), facts, 0
	}
	return review.UnavailableContextPlan(review.ContextIndexFailed), review.ReviewTargetFacts{}, 0
}

// targetPlan keeps the index stages a codebase review uses: no enclosing
// symbol, no item that overlaps the unit's ranges, and no changed
// definitions.
func targetPlan(plan review.ContextPlan, files []review.ReviewTargetFile) review.ContextPlan {
	inUnit := func(item review.ContextPlanItem) bool {
		return slices.ContainsFunc(files, func(file review.ReviewTargetFile) bool {
			return file.Path == item.Path && item.StartLine <= file.EndLine && file.StartLine <= item.EndLine
		})
	}
	items := []review.ContextPlanItem{}
	for _, item := range plan.Items {
		if item.Stage != review.ContextStageEnclosingSymbol && !inUnit(item) {
			items = append(items, item)
		}
	}
	plan.Items = items
	if plan.StageOmitted != nil {
		plan.StageOmitted = maps.Clone(plan.StageOmitted)
		delete(plan.StageOmitted, review.ContextStageEnclosingSymbol)
	}
	plan.Changed, plan.Dependents = nil, 0
	return plan
}
