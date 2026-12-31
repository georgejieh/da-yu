package localreview

import (
	"context"

	"github.com/georgejieh/da-yu/artifact"
	"github.com/georgejieh/da-yu/audit"
	"github.com/georgejieh/da-yu/controlplane"
	"github.com/georgejieh/da-yu/diagnostics"
	contexthandler "github.com/georgejieh/da-yu/handlers/context"
	modelhandler "github.com/georgejieh/da-yu/handlers/model"
	targethandler "github.com/georgejieh/da-yu/handlers/target"
	"github.com/georgejieh/da-yu/internal/evidence"
	"github.com/georgejieh/da-yu/internal/gateway"
	"github.com/georgejieh/da-yu/internal/review"
	"github.com/georgejieh/da-yu/internal/scm"
	"github.com/georgejieh/da-yu/runtimecatalog"
	"github.com/georgejieh/da-yu/runtimeconfig"
)

// FindingOriginExisting is the origin of every finding of a codebase
// review: found in existing code, with no change to have introduced it.
const FindingOriginExisting = "existing"

// outsideTargetAnchorOmittedLimitation names candidates dropped because
// they were located outside the unit a codebase review reviews.
const outsideTargetAnchorOmittedLimitation = "outside_target_candidates_omitted"

// NewTargetSession is NewSession for one unit of a codebase review: the
// head commit alone, reviewed as existing code by the finder and checked by
// the checker, with no base, deterministic analysis, memory or publication
// readiness. Prepare it with PrepareTarget. A zero specialist is the general
// review. It refuses retained memory, check runs, model-written checks,
// linked issues, a policy tree, NoPreExisting, uncommitted changes and an
// index source that cannot plan a unit.
func NewTargetSession(o SessionOptions, specialist review.ContextSpecialist) (*Session, error) {
	return newSession(o, nil, specialist, nil, true)
}

// NewTargetDiscussionSession is NewDiscussionSession for a finding of a
// codebase review. Its run rebuilds the context of the finding's whole unit
// as NewTargetSession's does, and the turn's request is the task
// target_finding_discussion. Prepare it with PrepareTarget and read the turn
// with Discuss. It also refuses what NewTargetSession refuses, a ReuseCheck
// and TargetCheckRuns.
func NewTargetDiscussionSession(o SessionOptions, finding review.RecordedFinding, finders []gateway.RecordedRoute, discussion review.Discussion) (*Session, error) {
	if discussion.IsZero() || len(finders) == 0 {
		return nil, ErrInvalidSession
	}
	return newSession(o, nil, review.ContextSpecialist{}, &discussionTurn{finding: finding, finders: finders, discussion: discussion}, true)
}

func validTargetOptions(o SessionOptions, investigationPolicy *review.InvestigationPolicy, turn *discussionTurn) bool {
	if turn != nil && (o.ReuseCheck != nil || !o.TargetCheckRuns.IsZero()) {
		return false
	}
	if investigationPolicy != nil || o.RetainedMemoryInput != nil || o.CheckRuns != nil || o.ModelCheckFrameworks != nil || o.LinkedIssues != nil || o.LinkedIssuesNotListed != 0 ||
		o.PolicyTree != (evidence.RevisionIdentity{}) || o.NoPreExisting || o.OverlayObjectsRoot != nil || o.UncommittedHead != (evidence.RevisionIdentity{}) {
		return false
	}
	if !nilValue(o.IndexContext) {
		if _, ok := o.IndexContext.(contexthandler.TargetContextSource); !ok {
			return false
		}
	}
	return true
}

// PrepareTarget prepares the run of one unit of a codebase review in a
// session NewTargetSession or NewTargetDiscussionSession made. The unit names
// the head commit.
func (s *Session) PrepareTarget(ctx context.Context, scope audit.ReviewScope, hostID string, unit targethandler.Unit) (runtimecatalog.PreparedReviewRun, error) {
	if s == nil || ctx == nil || ctx.Err() != nil || !s.codebase {
		return runtimecatalog.PreparedReviewRun{}, ErrInvalidSession
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing || s.closed {
		return runtimecatalog.PreparedReviewRun{}, ErrSessionClosed
	}
	head := unit.Head()
	if scope.TenantID() != s.options.TenantID || scope.RepositoryID() != s.options.RepositoryID || len(s.issued) >= 1024 {
		return runtimecatalog.PreparedReviewRun{}, ErrPreparedReviewMismatch
	}
	if s.options.ObjectStoreProfile == scm.LocalGitObjectStoreProfileLooseAndPackIndexV1 && head.Algorithm() != s.options.ObjectAlgorithm {
		return runtimecatalog.PreparedReviewRun{}, ErrPreparedReviewMismatch
	}
	request, err := runtimecatalog.NewPreparedTargetReviewRequest(runtimecatalog.PreparedReviewRequestOptions{Scope: scope, HostRequestIdentity: hostID, Repository: s.options.Repository, HeadRevision: head, SourceAdapter: s.adapter, SourceRootIdentity: s.rootID, InventoryIdentity: s.options.Inventory.Identity(), RuntimePolicyIdentity: s.options.Policy.Identity(), ReviewPolicyIdentity: s.options.Policy.ReviewPolicyIdentity(), Classification: s.classification, Protection: artifact.ProtectionProcessPrivate, CreatedAt: s.options.Clock.Now(), Retention: s.options.Retention, Catalog: s.catalog}, unit)
	if err != nil {
		return runtimecatalog.PreparedReviewRun{}, err
	}
	prepared, err := runtimecatalog.PrepareReviewRun(ctx, request)
	if err != nil {
		return runtimecatalog.PreparedReviewRun{}, err
	}
	s.issued[prepared.RequestIdentity()] = true
	return prepared, nil
}

// TargetUnitBytes is the most text one unit of a codebase review may hold
// with these routes and this policy, sized with tokens as a session given
// tokens as its BudgetTokens sizes its context; nil sizes it with a new
// estimator.
func TargetUnitBytes(inventory runtimeconfig.RouteInventory, policy runtimeconfig.RuntimePolicy, tokens *gateway.TokenEstimator) int {
	if tokens == nil {
		tokens = gateway.NewTokenEstimator()
	}
	return contexthandler.TargetUnitBytes(routeContextBudget(inventory, policy.Budget().MaxOutputTokens(), tokens))
}

// reviewTargetResultWire is the unit a codebase review result reviewed and
// the origin of its findings.
type reviewTargetResultWire struct {
	UnitID string                       `json:"unit_id"`
	Origin string                       `json:"finding_origin"`
	Files  []reviewTargetResultFileWire `json:"files"`
}

type reviewTargetResultFileWire struct {
	Path      string `json:"path"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
	Part      int    `json:"part"`
	Parts     int    `json:"parts"`
}

func newReviewTargetResultWire(unit targethandler.Unit) *reviewTargetResultWire {
	value := &reviewTargetResultWire{UnitID: unit.ID(), Origin: FindingOriginExisting, Files: []reviewTargetResultFileWire{}}
	for _, r := range unit.Ranges() {
		value.Files = append(value.Files, reviewTargetResultFileWire(r))
	}
	return value
}

// WithReviewTarget marks a result as that of a codebase review of unit, as
// for a review that stopped before its run was prepared.
func WithReviewTarget(result Result, unit targethandler.Unit) Result {
	if !result.valid || result.wire.Investigation != nil {
		return result
	}
	result.sealedJSON, result.sealedText = nil, nil
	result.wire.ReviewTarget = newReviewTargetResultWire(unit)
	result.wire.Head = unit.Head().Identity()
	return result
}

// readTargetResult completes the result of a codebase review run. It has no
// readiness task, so the verified findings are exported here as the
// readiness task of a change review exports them, with a not-applicable
// deterministic check bound to the target task's output, since no
// deterministic analysis ran. A run that did not succeed keeps its status.
func (s *Session) readTargetResult(p runtimecatalog.PreparedReviewRun, state controlplane.ReviewRunState, result Result, verificationArtifact artifact.Artifact, verification modelhandler.VerificationResult, hasVerification bool) (Result, error) {
	unit, ok := p.Unit()
	if !ok {
		return Result{}, ErrInvalidResult
	}
	if state.Status() != controlplane.ReviewRunSucceeded {
		return result, nil
	}
	target, ok := state.Task("target")
	if !ok || target.Status() != controlplane.TaskRuntimeSucceeded || !hasVerification || verificationArtifact.Identity() != result.wire.Output {
		return Result{}, ErrInvalidResult
	}
	check, err := diagnostics.NewNotApplicableDeterministicCheck(target.OutputIdentity())
	if err != nil {
		return Result{}, ErrInvalidResult
	}
	set, err := review.ExportDiagnosticSetWithDeterministicChecks(p.Plan().Scope(), unit.Head().Digest(), verification.IndependentReceipt(), verification.VerifiedFindings(), verification.VerificationContext().SourceCoverage(), []diagnostics.DeterministicCheck{check})
	if err != nil || set.VerificationContextIdentity() != result.wire.VerificationContext || set.SnapshotIdentity() != verification.VerificationContext().SnapshotIdentity() {
		return Result{}, ErrInvalidResult
	}
	encoded, err := diagnostics.EncodeSet(set)
	if err != nil {
		return Result{}, ErrInvalidResult
	}
	result.wire.Diagnostics = encoded
	result.diagnostics = set
	if result, err = withFindingGuidance(result, verification.VerifiedFindings()); err != nil {
		return Result{}, err
	}
	if result, err = withFindingSeverity(result, verification); err != nil {
		return Result{}, err
	}
	result.wire.Status, result.wire.CI = localReadinessDisposition(uint32(set.VerifiedCount()), set.SourceOmittedCount(), uint32(set.InconclusiveCount()))
	// No finding of existing code is pre-existing or of unproven origin:
	// there is no change to have introduced it.
	return judgeResult(result, changeLines{}, nil)
}
