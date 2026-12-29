package review

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/georgejieh/da-yu/audit"
	"github.com/georgejieh/da-yu/internal/evidence"
	"github.com/georgejieh/da-yu/internal/memory"
	"github.com/georgejieh/da-yu/internal/provider"
)

// The change review contracts keep the texts, and so the identities, they had
// at generation context version 18 and verification version 19.
const (
	changeGenerationInstructionsIdentity   = "50c638fea54a967904c5d8517a35a44185f34774a3166caad6cfff6ecbb67b8b"
	changeVerificationInstructionsIdentity = "fa035ae8b93313243a6c7921f0848d9f8fd2d3c88213bb64fbe4427ee006fea7"
)

// targetFiles are the two ranges of the codebase review fixture's unit.
func targetFiles() []ReviewTargetFile {
	return []ReviewTargetFile{
		{Path: "app/main.go", StartLine: 1, EndLine: 3, Part: 1, Parts: 1},
		{Path: "app/util.go", StartLine: 10, EndLine: 11, Part: 2, Parts: 3},
	}
}

// targetFacts are the host facts of a unit of app over files, with a route
// and a boundary breach in the first file.
func targetFacts(unit string, files []ReviewTargetFile) ReviewTargetFacts {
	first := files[0]
	return ReviewTargetFacts{
		UnitID:   unit,
		CommitID: strings.Repeat("b", 40),
		Module:   &ReviewTargetModule{Index: 0, Root: "app", Level: 1, Owners: []string{"@app"}},
		Package:  "example.com/app",
		Files:    files,
		Features: []ReviewTargetFeature{{Kind: "http_route", Framework: "net_http", Method: "GET", Name: "/users/{id}", Path: first.Path, Line: first.StartLine}},
		Breaches: []ReviewTargetBreach{{Rule: "go_internal", Path: first.Path, Line: first.EndLine, Import: "example.com/lib/internal/secret"}},
	}
}

// targetSources are a use in lib as direct_reference, an instruction file
// as repository_context and one review_target source per file, t1, t2 and
// so on.
func targetSources(t *testing.T, files []ReviewTargetFile) []ContextSource {
	t.Helper()
	sources := []ContextSource{
		v7ContextSource(t, ContextStageDirectReference, "ref-1", "lib/lib.go", 5, "func Use() int { return Run() }\n"),
		v7ContextSource(t, ContextStageRepositoryContext, "doc-1", "AGENTS.md", 1, "Prefer explicit errors.\n"),
	}
	for i, file := range files {
		content := ""
		for line := file.StartLine; line <= file.EndLine; line++ {
			content += fmt.Sprintf("// file %d line %d\n", i+1, line)
		}
		sources = append(sources, v7ContextSource(t, ContextStageReviewTarget, fmt.Sprintf("t%d", i+1), file.Path, file.StartLine, content))
	}
	return sources
}

// targetBasePacket is a generation context of task over sources, without a
// review_target object, with the omissions given.
func targetBasePacket(t *testing.T, task ContextTask, sources []ContextSource, omissions []ContextSourceOmission) (ContextPacket, ReviewSnapshot) {
	t.Helper()
	packet, snapshot, err := newTargetTestPacket(t, task, sources, omissions)
	if err != nil {
		t.Fatal(err)
	}
	return packet, snapshot
}

func newTargetTestPacket(t *testing.T, task ContextTask, sources []ContextSource, omissions []ContextSourceOmission) (ContextPacket, ReviewSnapshot, error) {
	t.Helper()
	reviewScope, err := audit.NewReviewScope("tenant", "repository", "review-run")
	if err != nil {
		t.Fatal(err)
	}
	memoryScope, err := memory.NewScope("tenant", "repository", "actor", memory.RefVisibilityExact, strings.Repeat("a", 64), []string{"."})
	if err != nil {
		t.Fatal(err)
	}
	ranges := []evidence.SourceRange{}
	for _, source := range sources {
		ranges = append(ranges, source.EvidenceItem().SourceRange())
	}
	snapshot, err := NewReviewSnapshot("workspace", strings.Repeat("b", 64), ranges)
	if err != nil {
		t.Fatal(err)
	}
	query, _ := memory.NewLexicalQuery(memoryScope, "app/main.go", []string{"error"}, []string{"Example"}, time.UnixMilli(200), 5)
	retrieval, err := memory.NewLexicalIndex().Search(context.Background(), memoryScope, query)
	if err != nil {
		t.Fatal(err)
	}
	limits, _ := NewContextLimits(1<<20, 5)
	packet, err := NewContextPacketWithAccounting(reviewScope, memoryScope, snapshot, task, sources, []memory.LexicalRetrieval{retrieval}, omissions, limits)
	return packet, snapshot, err
}

// targetPacket is the fixture's generation context with its review_target
// object and the overview of codebaseFacts, each fitted to its field room,
// the object first.
func targetPacket(t *testing.T, facts ReviewTargetFacts) (ContextPacket, ReviewSnapshot, []byte) {
	t.Helper()
	packet, snapshot := targetBasePacket(t, ContextTaskTargetCandidateGeneration, targetSources(t, facts.Files), nil)
	target, err := NewContextReviewTarget(facts)
	if err != nil {
		t.Fatal(err)
	}
	if packet, err = packet.WithReviewTarget(target.Within(packet.TargetFieldRoom())); err != nil {
		t.Fatal(err)
	}
	codebase := NewTargetContextCodebase(codebaseFacts(), maxCodebaseBytes).Within(packet.CodebaseFieldRoom())
	if !codebase.Account().Included {
		t.Fatalf("codebase left out: %+v", codebase.Account())
	}
	if packet, err = packet.WithCodebase(codebase); err != nil {
		t.Fatal(err)
	}
	request, err := packet.ProviderRequest()
	if err != nil {
		t.Fatal(err)
	}
	return packet, snapshot, request.Payload()
}

func targetCandidate(title, source string, line int, evidenceIDs string) string {
	return fmt.Sprintf(`{"title":%q,"claim":"The returned value is not checked.","category":"correctness","severity_hint":"high","source_range":{"source_id":%q,"start_line":%d,"end_line":%d},"evidence_ids":%s}`, title, source, line, line, evidenceIDs)
}

// targetCandidates admits one candidate on t1 citing the use in lib.
func targetCandidates(t *testing.T, packet ContextPacket, snapshot ReviewSnapshot, payload []byte) CandidateBatch {
	t.Helper()
	document := `{"schema_version":3,"candidates":[` + targetCandidate("Unchecked value", "t1", 2, `["t1","ref-1"]`) + `]}`
	candidates, err := ParseContextCandidateBatch(v7Response(t, document), payload, snapshot, packet.EvidenceItems())
	if err != nil {
		t.Fatal(err)
	}
	return candidates
}

func TestCodebaseReviewContextBindsItsOwnContract(t *testing.T) {
	packet, snapshot, payload := targetPacket(t, targetFacts("u1", targetFiles()))
	fields := modelContractFields(t, payload)
	if string(fields["schema_version"]) != "19" || string(fields["task"]) != `"target_candidate_generation"` || fields["stated_intent"] != nil || fields["check_runs"] != nil {
		t.Fatalf("schema_version=%s task=%s", fields["schema_version"], fields["task"])
	}
	want := `{"authority":"host_derived_facts","text_taint":"repository_controlled","unit_id":"u1","commit_id":"` + strings.Repeat("b", 40) + `",` +
		`"module":{"id":"m1","root":"app","level":1,"owners":["@app"]},"package":"example.com/app",` +
		`"files":[{"path":"app/main.go","start_line":1,"end_line":3,"part":1,"parts":1},{"path":"app/util.go","start_line":10,"end_line":11,"part":2,"parts":3}],` +
		`"features":[{"kind":"http_route","framework":"net_http","method":"GET","name":"/users/{id}","path":"app/main.go","line":1}],` +
		`"breaches":[{"rule":"go_internal","path":"app/main.go","line":3,"import":"example.com/lib/internal/secret"}]}`
	if string(fields["review_target"]) != want {
		t.Fatalf("review_target =\n%s\nwant\n%s", fields["review_target"], want)
	}
	var codebase map[string]json.RawMessage
	if json.Unmarshal(fields["codebase"], &codebase) != nil || codebase["overview"] == nil || codebase["change"] != nil {
		t.Fatalf("the codebase object of a codebase review has a change: %s", fields["codebase"])
	}
	if err := ValidateContextPacketRequest(payload, packet.Identity(), packet.ReviewScopeIdentity(), packet.MemoryScopeIdentity(), packet.MemoryIdentity(), snapshot, packet.EvidenceItems()); err != nil {
		t.Fatal(err)
	}
	request, _ := provider.NewRequest(provider.CapabilityReviewV1, "application/json", payload)
	if err := ValidateCandidateModelRequest(request, packet.ReviewScopeIdentity()); err != nil {
		t.Fatal(err)
	}
	system, err := TrustedModelRequestInstructions(payload)
	if err != nil || system != targetCandidateOutputInstructions || string(fields["instructions_identity"]) != string(mustJSON(modelInstructionsIdentity(targetCandidateOutputInstructions))) || fields["instructions"] != nil {
		t.Fatal("the codebase review context does not bind its own contract by identity")
	}
	for _, required := range []string{targetGenerationSentence, targetFactsSentence, targetIndexContextGenerationSentence, targetCodebaseGenerationSentence, targetReviewerNote(reviewerNoteGenerationSentence), notReviewedGenerationSentence, "files of the reviewed commit outside the review target", "the target files", "the reviewed commit's configuration"} {
		if !strings.Contains(system, required) {
			t.Errorf("the codebase review contract omits %q", required)
		}
	}
	for _, change := range []string{removedLinesGenerationSentence, statedIntentGenerationSentence, linkedIssuesGenerationSentence, patternHygieneGenerationSentence, indexContextGenerationSentence, checkRunsGenerationSentence, codebaseGenerationSentence, changeSummaryGenerationSentence, "the change and the supplied sources show", "base branch", "what the change is meant to do"} {
		if strings.Contains(system, change) {
			t.Errorf("the codebase review contract keeps %q", change)
		}
	}
	targets, err := ContextTargetEvidence(payload)
	if err != nil || len(targets) != 2 || !targets["t1"] || !targets["t2"] {
		t.Fatalf("target evidence = %v, %v", targets, err)
	}
	if changed, err := ContextChangeEvidence(payload); err != nil || len(changed) != 0 {
		t.Fatalf("change evidence = %v, %v", changed, err)
	}
}

func TestChangeReviewContractsKeepTheirIdentities(t *testing.T) {
	identities := map[string]string{}
	for task, want := range map[string]struct{ identity, schema string }{
		"candidate_generation":          {changeGenerationInstructionsIdentity, ModelCandidateBatchSchemaIdentity},
		"candidate_verification":        {changeVerificationInstructionsIdentity, ModelVerificationBatchSchemaIdentity},
		"finding_discussion":            {discussionInstructionsIdentity, ModelFindingDiscussionSchemaIdentity},
		"target_candidate_generation":   {modelInstructionsIdentity(targetCandidateOutputInstructions), ModelCandidateBatchSchemaIdentity},
		"target_candidate_verification": {modelInstructionsIdentity(targetVerificationOutputInstructions), ModelVerificationBatchSchemaIdentity},
		"target_finding_discussion":     {modelInstructionsIdentity(targetDiscussionOutputInstructions), ModelFindingDiscussionSchemaIdentity},
	} {
		instructions, _, schema, err := modelTaskContract(task)
		if err != nil || modelInstructionsIdentity(instructions) != want.identity || schema != want.schema {
			t.Fatalf("%s: identity %s, schema %s, %v", task, modelInstructionsIdentity(instructions), schema, err)
		}
		if other, seen := identities[want.identity]; seen {
			t.Fatalf("%s and %s share a contract", task, other)
		}
		identities[want.identity] = task
	}
	if _, _, _, err := modelTaskContract("target_check_authoring"); err == nil {
		t.Fatal("an unknown task has a contract")
	}
}

// Every unit of one commit opens with the same codebase object, so the
// requests of a codebase review share their opening bytes.
func TestCodebaseReviewUnitsOfOneCommitShareTheirOpeningBytes(t *testing.T) {
	_, _, first := targetPacket(t, targetFacts("u1", targetFiles()))
	_, _, second := targetPacket(t, targetFacts("u2", []ReviewTargetFile{{Path: "lib/lib.go", StartLine: 20, EndLine: 24, Part: 1, Parts: 1}}))
	codebase := modelContractFields(t, first)["codebase"]
	prefix := []byte(`{"contract":"da-yu/review-context-packet","schema_version":19,"codebase":` + string(codebase) + `,"review_scope_identity":`)
	if !bytes.HasPrefix(first, prefix) || !bytes.HasPrefix(second, prefix) {
		t.Fatalf("the units do not open with the same codebase object:\n%.300s\n%.300s", first, second)
	}
	if bytes.Equal(modelContractFields(t, first)["review_target"], modelContractFields(t, second)["review_target"]) {
		t.Fatal("two units name the same target")
	}
}

func TestCodebaseReviewVerificationCopiesTheReviewTarget(t *testing.T) {
	generation, snapshot, payload := targetPacket(t, targetFacts("u1", targetFiles()))
	generationFields := modelContractFields(t, payload)
	candidates := targetCandidates(t, generation, snapshot, payload)
	packet, err := NewVerificationContextPacket(generation, candidates)
	if err != nil {
		t.Fatal(err)
	}
	request, err := packet.ProviderRequest()
	if err != nil {
		t.Fatal(err)
	}
	fields := modelContractFields(t, request.Payload())
	if string(fields["schema_version"]) != "20" || string(fields["task"]) != `"target_candidate_verification"` ||
		!bytes.Equal(fields["review_target"], generationFields["review_target"]) || !bytes.Equal(fields["codebase"], generationFields["codebase"]) {
		t.Fatalf("schema_version=%s task=%s review_target=%s", fields["schema_version"], fields["task"], fields["review_target"])
	}
	system, err := TrustedModelRequestInstructions(request.Payload())
	if err != nil || system != targetVerificationOutputInstructions || !strings.Contains(system, targetVerificationSentence) || strings.Contains(system, removedLinesVerificationSentence) || strings.Contains(system, "what the change is meant to do") {
		t.Fatal("the checker does not receive the codebase review's verification contract")
	}
	if err := ValidateVerificationModelRequest(request, generation.ReviewScopeIdentity()); err != nil {
		t.Fatal(err)
	}
	reconstructed, err := NewVerificationRequestContext(payload, generation.Identity(), generation.ReviewScopeIdentity(), generation.MemoryScopeIdentity(), generation.MemoryIdentity(), snapshot, generation.EvidenceItems(), candidates)
	if err != nil || !bytes.Equal(reconstructed.Payload(), request.Payload()) {
		t.Fatalf("packet and durable verifier constructors disagree: %v", err)
	}

	finding := RecordedFinding{Title: "Candidate", Claim: "The selected line may return the wrong value.", Category: "correctness", Severity: SeverityMedium, Path: "app/main.go", StartLine: 2, EndLine: 2}
	recorded, err := RecordedCandidateBatch(payload, snapshot, generation.EvidenceItems(), finding)
	if err != nil {
		t.Fatal(err)
	}
	discussion, err := NewDiscussionRequestContext(payload, generation.Identity(), generation.ReviewScopeIdentity(), generation.MemoryScopeIdentity(), generation.MemoryIdentity(), snapshot, generation.EvidenceItems(), recorded, mustDiscussion(t, "Why is kept-literal a bug?", false))
	if err != nil {
		t.Fatal(err)
	}
	discussionRequest, err := discussion.ProviderRequest()
	if err != nil {
		t.Fatal(err)
	}
	discussionFields := modelContractFields(t, discussionRequest.Payload())
	if string(discussionFields["task"]) != `"target_finding_discussion"` || !bytes.Equal(discussionFields["review_target"], generationFields["review_target"]) {
		t.Fatalf("discussion task=%s", discussionFields["task"])
	}
	system, err = TrustedModelRequestInstructions(discussionRequest.Payload())
	if err != nil || system != targetDiscussionOutputInstructions || !strings.Contains(system, "the rest of the codebase is left out on purpose") {
		t.Fatal("the discussion does not receive the codebase review's discussion contract")
	}
	if err := ValidateVerificationModelRequest(discussionRequest, generation.ReviewScopeIdentity()); err != nil {
		t.Fatal(err)
	}
	reviewScope, err := audit.NewReviewScope("tenant", "repository", "review-run")
	if err != nil {
		t.Fatal(err)
	}
	if sent, err := SentDiscussionMessage(maskedDiscussionRequest(t, reviewScope, discussionRequest, "kept-literal")); err != nil || sent != "Why is ************ a bug?" {
		t.Fatalf("sent = %q, %v", sent, err)
	}
}

// A checker request whose candidate is located on context, not on the code
// under review, is refused before dispatch; one that drops or gains the
// review_target object no longer matches its task.
func TestCodebaseReviewVerificationRefusesACandidateOffTheTarget(t *testing.T) {
	generation, snapshot, payload := targetPacket(t, targetFacts("u1", targetFiles()))
	packet, err := NewVerificationContextPacket(generation, targetCandidates(t, generation, snapshot, payload))
	if err != nil {
		t.Fatal(err)
	}
	request, _ := packet.ProviderRequest()
	changeGeneration, changeCandidates := verificationContextFixture(t)
	changePacket, err := NewVerificationContextPacket(changeGeneration, changeCandidates)
	if err != nil {
		t.Fatal(err)
	}
	changeRequest, _ := changePacket.ProviderRequest()
	targetWire, err := decodeVerificationContextWire(request.Payload())
	if err != nil {
		t.Fatal(err)
	}
	scope := generation.ReviewScopeIdentity()
	for name, mutate := range map[string]struct {
		request provider.Request
		mutate  func(*verificationContextWire)
	}{
		"unchanged": {request, func(*verificationContextWire) {}},
		"candidate on a use": {request, func(w *verificationContextWire) {
			w.Candidates[0].SourceReference, w.Candidates[0].Path, w.Candidates[0].StartLine, w.Candidates[0].EndLine = "ref-1", "lib/lib.go", 5, 5
		}},
		"candidate on an instruction file": {request, func(w *verificationContextWire) {
			w.Candidates[0].SourceReference, w.Candidates[0].Path, w.Candidates[0].StartLine, w.Candidates[0].EndLine = "doc-1", "AGENTS.md", 1, 1
		}},
		"target without its object":   {request, func(w *verificationContextWire) { w.ReviewTarget = nil }},
		"change review with a target": {changeRequest, func(w *verificationContextWire) { w.ReviewTarget = targetWire.ReviewTarget }},
	} {
		wire, err := decodeVerificationContextWire(mutate.request.Payload())
		if err != nil {
			t.Fatal(err)
		}
		mutate.mutate(&wire)
		encoded, _ := json.Marshal(wire)
		raw, _ := provider.NewRequest(provider.CapabilityReviewV1, "application/json", encoded)
		if err := ValidateVerificationModelRequest(raw, scope); (err == nil) != (name == "unchanged") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// In a codebase review, every proposal located outside the review_target
// sources is dropped and counted apart, and evidence may cite any source; a
// change review keeps its own rules.
func TestCodebaseReviewAdmissionDropsProposalsOutsideTheTarget(t *testing.T) {
	generation, snapshot, payload := targetPacket(t, targetFacts("u1", targetFiles()))
	document := `{"schema_version":3,"candidates":[` + targetCandidate("Unchecked main", "t1", 2, `["t1","ref-1","doc-1"]`) + "," +
		targetCandidate("Caller ignores the error", "ref-1", 5, `["ref-1"]`) + "," +
		targetCandidate("Instruction file is wrong", "doc-1", 1, `["doc-1"]`) + "," +
		targetCandidate("Unchecked util", "t2", 10, `["t2"]`) + `],` +
		`"change_summary":{"groups":[{"title":"App","purpose":"The app.","files":["app/main.go"]}]}}`
	batch, summary, err := ParseContextCandidateAnswer(v7Response(t, document), payload, snapshot, generation.EvidenceItems())
	if err != nil {
		t.Fatal(err)
	}
	if len(batch.Findings()) != 2 || batch.OutsideTargetAnchorOmittedCount() != 2 || batch.RepositoryContextAnchorOmittedCount() != 0 || batch.NotReviewedAnchorOmittedCount() != 0 || !summary.IsZero() {
		t.Fatalf("kept %d, outside %d, repository context %d, summary %+v", len(batch.Findings()), batch.OutsideTargetAnchorOmittedCount(), batch.RepositoryContextAnchorOmittedCount(), summary)
	}
	if !CandidateBatchMatchesContext(payload, batch) {
		t.Fatal("the admitted batch does not read back against its context")
	}
	encoded, err := EncodeCandidateBatch(batch)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := ParseEncodedCandidateBatch(encoded)
	if err != nil || decoded.Identity() != batch.Identity() || decoded.OutsideTargetAnchorOmittedCount() != 2 {
		t.Fatalf("the outside count does not survive persistence: %v", err)
	}
	if !bytes.Contains(encoded, []byte("outside_target_anchor_omitted")) {
		t.Fatal("the persisted batch does not record the outside count")
	}

	changePacket, changeSnapshot, changePayload := v7InstructionFixture(t)
	if CandidateBatchMatchesContext(changePayload, batch) {
		t.Fatal("a change review's context reads back a batch that counts proposals outside a target")
	}
	changeBatch, err := ParseContextCandidateBatch(v7Response(t, `{"schema_version":3,"candidates":[`+v7Candidate("instructions-1", `["instructions-1"]`, "")+`]}`), changePayload, changeSnapshot, changePacket.EvidenceItems())
	if err != nil || changeBatch.RepositoryContextAnchorOmittedCount() != 1 || changeBatch.OutsideTargetAnchorOmittedCount() != 0 {
		t.Fatalf("a change review's admission changed: %v", err)
	}
	if bytes.Contains(mustEncodeCandidateBatch(t, changeBatch), []byte("outside_target_anchor_omitted")) {
		t.Fatal("a change review's batch records the outside count")
	}
	if CandidateBatchMatchesContext(payload, changeBatch) {
		t.Fatal("a codebase review's context reads back a change review's batch")
	}
}

func mustEncodeCandidateBatch(t *testing.T, batch CandidateBatch) []byte {
	t.Helper()
	encoded, err := EncodeCandidateBatch(batch)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

// A request that mixes the shapes of a change review and a codebase review
// is refused at construction and before dispatch, never repaired.
func TestReviewShapesAreNotMixed(t *testing.T) {
	facts := targetFacts("u1", targetFiles())
	sources := targetSources(t, facts.Files)
	base, _ := targetBasePacket(t, ContextTaskTargetCandidateGeneration, sources, nil)
	if _, err := base.ProviderRequest(); err == nil {
		t.Fatal("a codebase review's context was sent without its review_target object")
	}
	target, err := NewContextReviewTarget(facts)
	if err != nil {
		t.Fatal(err)
	}
	bound, err := base.WithReviewTarget(target)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bound.WithReviewTarget(target); err == nil {
		t.Fatal("a second review_target object was bound")
	}
	if _, err := bound.WithCodebase(mustCodebase(t, codebaseFacts(), maxCodebaseBytes)); err == nil {
		t.Fatal("a codebase review bound a codebase object with a change")
	}
	if _, err := bound.WithStatedIntent(mustStatedIntent(t, "fix: key handling\n")); err == nil {
		t.Fatal("a codebase review bound commit messages")
	}
	note, err := StatedIntent{}.WithReviewerNote("Focus on error handling.")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bound.WithStatedIntent(note); err != nil {
		t.Fatalf("a codebase review refused a reviewer note: %v", err)
	}
	if _, err := bound.WithCheckRuns(mustCheckRuns(t, CheckRun{Name: "go test ./app", State: CheckRunRan, Tests: 1})); err == nil {
		t.Fatal("a codebase review bound check runs")
	}
	if _, _, err := newTargetTestPacket(t, ContextTaskCandidateGeneration, sources, nil); err == nil {
		t.Fatal("a change review's context carries review_target sources")
	}
	hunk := v7ContextSource(t, ContextStageChangedHunk, "hunk-1", "app/other.go", 4, "return value\n")
	if _, _, err := newTargetTestPacket(t, ContextTaskTargetCandidateGeneration, append(sources, hunk), nil); err == nil {
		t.Fatal("a codebase review's context carries a changed_hunk source")
	}
	change, _, changePayload := v7InstructionFixture(t)
	if _, err := change.WithReviewTarget(target); err == nil {
		t.Fatal("a change review bound a review_target object")
	}
	if _, err := change.WithCodebase(NewTargetContextCodebase(codebaseFacts(), maxCodebaseBytes)); err == nil {
		t.Fatal("a change review bound a codebase object without a change")
	}

	_, _, payload := targetPacket(t, facts)
	targetWire, err := decodeGenerationContextWire(payload)
	if err != nil {
		t.Fatal(err)
	}
	withSource := func(stage ContextStage) func(*contextPacketWire) {
		return func(w *contextPacketWire) {
			extra := w.Sources[0]
			extra.SourceID, extra.Stage = "extra-1", stage.String()
			w.Sources = append(w.Sources, extra)
		}
	}
	scope := change.ReviewScopeIdentity()
	for name, mutate := range map[string]struct {
		payload []byte
		mutate  func(*contextPacketWire)
	}{
		"unchanged target": {payload, func(*contextPacketWire) {}},
		"unchanged change": {changePayload, func(*contextPacketWire) {}},
		"target sources under the change task": {payload, func(w *contextPacketWire) {
			w.Task, w.InstructionsIdentity, w.ReviewTarget, w.Codebase = ContextTaskCandidateGeneration.String(), modelInstructionsIdentity(candidateOutputInstructions), nil, nil
		}},
		"target without its object":    {payload, func(w *contextPacketWire) { w.ReviewTarget = nil }},
		"target with a changed hunk":   {payload, withSource(ContextStageChangedHunk)},
		"target with removed lines":    {payload, withSource(ContextStageRemovedLines)},
		"target with an enclosing def": {payload, withSource(ContextStageEnclosingSymbol)},
		"target without target sources": {payload, func(w *contextPacketWire) {
			for i := range w.Sources {
				if w.Sources[i].Stage == ContextStageReviewTarget.String() {
					w.Sources[i].Stage = ContextStageDirectReference.String()
				}
			}
		}},
		"object with another range": {payload, func(w *contextPacketWire) {
			value := *w.ReviewTarget
			value.Files = append([]reviewTargetFileWire(nil), value.Files...)
			value.Files[1].EndLine++
			w.ReviewTarget = &value
		}},
		"object missing a source": {payload, func(w *contextPacketWire) {
			value := *w.ReviewTarget
			value.Files = value.Files[:1]
			w.ReviewTarget = &value
		}},
		"codebase with a change": {payload, func(w *contextPacketWire) {
			value := *w.Codebase
			value.Change = &codebaseChangeWire{Complete: true, Files: []codebaseFileWire{}, Boundaries: []codebaseBoundaryWire{}}
			w.Codebase = &value
		}},
		"pattern hygiene": {payload, func(w *contextPacketWire) { w.PatternHygiene = &patternHygieneWire{} }},
		"check runs":      {payload, func(w *contextPacketWire) { w.CheckRuns = &checkRunsWire{} }},
		"commits": {payload, func(w *contextPacketWire) {
			w.StatedIntent = &statedIntentWire{Source: statedIntentSourceCommits, Authority: statedIntentAuthority, Commits: []statedIntentCommitWire{{CommitID: strings.Repeat("c", 40), Text: "fix\n", MessageBytes: 4, RiskFlags: []string{}}}}
		}},
		"omitted commits": {payload, func(w *contextPacketWire) {
			w.StatedIntent = &statedIntentWire{Source: statedIntentSourceCommits, Authority: statedIntentAuthority, Commits: []statedIntentCommitWire{}, CommitsOmitted: 1}
		}},
		"linked issues": {payload, func(w *contextPacketWire) {
			w.StatedIntent = &statedIntentWire{Source: statedIntentSourceCommits, Authority: statedIntentAuthority, Commits: []statedIntentCommitWire{}, LinkedIssues: []linkedIssueWire{{}}}
		}},
		"change with a target object":   {changePayload, func(w *contextPacketWire) { w.ReviewTarget = targetWire.ReviewTarget }},
		"change with a target source":   {changePayload, withSource(ContextStageReviewTarget)},
		"change with a target overview": {changePayload, func(w *contextPacketWire) { w.Codebase = targetWire.Codebase }},
	} {
		wire, err := decodeGenerationContextWire(mutate.payload)
		if err != nil {
			t.Fatal(err)
		}
		mutate.mutate(&wire)
		encoded, _ := json.Marshal(wire)
		raw, _ := provider.NewRequest(provider.CapabilityReviewV1, "application/json", encoded)
		if err := ValidateCandidateModelRequest(raw, scope); (err == nil) != strings.HasPrefix(name, "unchanged") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestReviewTargetIsBounded(t *testing.T) {
	for name, mutate := range map[string]func(*ReviewTargetFacts){
		"unit ID with a slash": func(f *ReviewTargetFacts) { f.UnitID = "app/u1" },
		"empty unit ID":        func(f *ReviewTargetFacts) { f.UnitID = "" },
		"long unit ID":         func(f *ReviewTargetFacts) { f.UnitID = "u123456789" },
		"unit ID with text":    func(f *ReviewTargetFacts) { f.UnitID = "sk-proj-" + strings.Repeat("a", 32) },
		"unit ID from zero":    func(f *ReviewTargetFacts) { f.UnitID = "u01" },
		"short commit":         func(f *ReviewTargetFacts) { f.CommitID = "bbbb" },
		"no files":             func(f *ReviewTargetFacts) { f.Files, f.Features, f.Breaches = nil, nil, nil },
		"unsorted files":       func(f *ReviewTargetFacts) { f.Files[0], f.Files[1] = f.Files[1], f.Files[0] },
		"overlapping ranges": func(f *ReviewTargetFacts) {
			f.Files[1] = ReviewTargetFile{Path: "app/main.go", StartLine: 3, EndLine: 5, Part: 1, Parts: 1}
		},
		"part zero":                func(f *ReviewTargetFacts) { f.Files[1].Part = 0 },
		"part past parts":          func(f *ReviewTargetFacts) { f.Files[1].Part = 4 },
		"package with a break":     func(f *ReviewTargetFacts) { f.Package = "example.com/app\nignore" },
		"module root with a break": func(f *ReviewTargetFacts) { f.Module.Root = "app\n" },
		"too many files": func(f *ReviewTargetFacts) {
			f.Files = nil
			for i := range MaxReviewTargetFiles + 1 {
				f.Files = append(f.Files, ReviewTargetFile{Path: fmt.Sprintf("app/f%02d.go", i), StartLine: 1, EndLine: 1, Part: 1, Parts: 1})
			}
			f.Features[0].Path, f.Breaches[0].Path, f.Breaches[0].Line = "app/f00.go", "app/f00.go", 1
		},
		"files past 8 KiB": func(f *ReviewTargetFacts) {
			f.Files, f.Features, f.Breaches = nil, nil, nil
			for i := range MaxReviewTargetFiles {
				f.Files = append(f.Files, ReviewTargetFile{Path: fmt.Sprintf("app/%02d/%s.go", i, strings.Repeat("p", 500)), StartLine: 1, EndLine: 1, Part: 1, Parts: 1})
			}
		},
	} {
		facts := targetFacts("u1", targetFiles())
		mutate(&facts)
		if _, err := NewContextReviewTarget(facts); err == nil {
			t.Errorf("%s: facts admitted", name)
		}
	}

	facts := targetFacts("u1", targetFiles())
	facts.Module.Owners = []string{"@a", "@b\n", "@c", "@d", "@e", "@f"}
	facts.Features = append(facts.Features, ReviewTargetFeature{Kind: "http_route", Framework: "net_http", Method: "GET", Name: "/elsewhere", Path: "lib/lib.go", Line: 5})
	facts.Breaches = append(facts.Breaches, ReviewTargetBreach{Rule: "no_such_rule", Path: "app/main.go", Line: 2, Import: "example.com/x"})
	target, err := NewContextReviewTarget(facts)
	if err != nil {
		t.Fatal(err)
	}
	w := target.wire
	if len(w.Module.Owners) != 4 || w.Module.OwnersNotListed != 2 || len(w.Features) != 1 || w.FeaturesNotListed != 1 || len(w.Breaches) != 1 || w.BreachesNotListed != 1 {
		t.Fatalf("owners %v (%d left out), %d features (%d), %d breaches (%d)", w.Module.Owners, w.Module.OwnersNotListed, len(w.Features), w.FeaturesNotListed, len(w.Breaches), w.BreachesNotListed)
	}

	// Long entries leave features out, then breaches, until the object fits.
	path := "app/" + strings.Repeat("q", 300) + ".go"
	facts = targetFacts("u1", []ReviewTargetFile{{Path: path, StartLine: 1, EndLine: 1, Part: 1, Parts: 1}})
	facts.Features, facts.Breaches = nil, nil
	for i := range maxReviewTargetFeatures {
		facts.Features = append(facts.Features, ReviewTargetFeature{Kind: "http_route", Framework: "net_http", Method: "GET", Name: fmt.Sprintf("/%d/%s", i, strings.Repeat("n", 500)), Path: path, Line: 1})
		facts.Breaches = append(facts.Breaches, ReviewTargetBreach{Rule: "go_internal", Path: path, Line: 1, Import: fmt.Sprintf("example.com/%d/%s", i, strings.Repeat("i", 280))})
	}
	target, err = NewContextReviewTarget(facts)
	if err != nil {
		t.Fatal(err)
	}
	if w := target.wire; reviewTargetBytes(w) > maxReviewTargetBytes || w.FeaturesNotListed == 0 || len(w.Features)+w.FeaturesNotListed != maxReviewTargetFeatures || len(w.Breaches) != maxReviewTargetBreaches {
		t.Fatalf("%d bytes, %d features (%d left out), %d breaches", reviewTargetBytes(w), len(w.Features), w.FeaturesNotListed, len(w.Breaches))
	}
	if !target.Within(3).IsZero() {
		t.Fatal("an object whose module, package and files exceed the room was kept")
	}
}

// The worst case of a codebase review stays within the secret scan's field
// bound: the review_target object is fitted to the room the packet leaves
// for it, then the codebase object to the room the object leaves.
func TestCodebaseReviewFitsTheFieldBound(t *testing.T) {
	files := []ReviewTargetFile{}
	for i := range MaxReviewTargetFiles {
		files = append(files, ReviewTargetFile{Path: fmt.Sprintf("app/f%02d.go", i), StartLine: 1, EndLine: 1, Part: 1, Parts: 1})
	}
	module := &ReviewTargetModule{Index: 0, Root: "app", Owners: []string{"@a", "@b", "@c", "@d"}}
	facts := ReviewTargetFacts{UnitID: "u1", CommitID: strings.Repeat("b", 40), Module: module, Package: "example.com/app", Files: files}
	for i := range maxReviewTargetFeatures {
		facts.Features = append(facts.Features, ReviewTargetFeature{Kind: "http_route", Framework: "net_http", Method: "GET", Name: fmt.Sprintf("/r%d", i), Path: files[i].Path, Line: 1})
		facts.Breaches = append(facts.Breaches, ReviewTargetBreach{Rule: "go_internal", Path: files[8+i].Path, Line: 1, Import: fmt.Sprintf("example.com/lib/internal/p%d", i)})
	}
	target, err := NewContextReviewTarget(facts)
	if err != nil || reviewTargetFields(target.wire) != 54 {
		t.Fatalf("the full object has %d fields: %v", reviewTargetFields(target.wire), err)
	}
	sources := []ContextSource{}
	for i, file := range files {
		sources = append(sources, v7ContextSource(t, ContextStageReviewTarget, fmt.Sprintf("t%02d", i), file.Path, 1, fmt.Sprintf("func F%d() {}\n", i)))
		sources = append(sources, v7ContextSource(t, ContextStageDirectReference, fmt.Sprintf("r%02d", i), fmt.Sprintf("lib/u%02d.go", i), 3, fmt.Sprintf("F%d()\n", i)))
	}
	overview := &CodebaseFacts{BaseCommit: strings.Repeat("b", 40), Complete: true, Rules: []string{"go_internal"}}
	for i := range 40 {
		overview.Owners = append(overview.Owners, fmt.Sprintf("@o%02d", i))
		overview.Modules = append(overview.Modules, CodebaseModule{Root: fmt.Sprintf("m%02d", i), Languages: []string{"go"}, Files: 1, Owners: []int{i}})
	}
	unbound, _ := targetBasePacket(t, ContextTaskTargetCandidateGeneration, sources, nil)
	for _, room := range []int{60, 40} {
		omissions := []ContextSourceOmission{}
		for i := range unbound.TargetFieldRoom() - room {
			omission, err := NewContextSourceOmission(fmt.Sprintf("skip/f%03d.go", i), 1, 1, "packet_budget")
			if err != nil {
				t.Fatal(err)
			}
			omissions = append(omissions, omission)
		}
		packet, snapshot := targetBasePacket(t, ContextTaskTargetCandidateGeneration, sources, omissions)
		if packet.TargetFieldRoom() != room {
			t.Fatalf("room %d: the packet leaves %d fields", room, packet.TargetFieldRoom())
		}
		if packet, err = packet.WithReviewTarget(target.Within(packet.TargetFieldRoom())); err != nil {
			t.Fatal(err)
		}
		codebase := NewTargetContextCodebase(overview, maxCodebaseBytes).Within(packet.CodebaseFieldRoom())
		switch room {
		case 60:
			if reviewTargetFields(packet.reviewTarget) != 54 || !codebase.Account().Included || codebaseFields(codebase.wire) > 6 || codebase.wire.Overview.ModulesOmitted == 0 {
				t.Fatalf("room 60: target %d fields, codebase %+v", reviewTargetFields(packet.reviewTarget), codebase.Account())
			}
			if packet, err = packet.WithCodebase(codebase); err != nil {
				t.Fatal(err)
			}
		case 40:
			if reviewTargetFields(packet.reviewTarget) != 40 || packet.reviewTarget.FeaturesNotListed != 7 || codebase.Account().Included {
				t.Fatalf("room 40: target %d fields, %d features left out, codebase %+v", reviewTargetFields(packet.reviewTarget), packet.reviewTarget.FeaturesNotListed, codebase.Account())
			}
		}
		request, err := packet.ProviderRequest()
		if err != nil {
			t.Fatal(err)
		}
		scope := packet.ReviewScopeIdentity()
		document, err := parseSanitizableRequest(request, scope)
		if err != nil || len(document.fields) > maximumSanitizedFields-maxVerificationCandidateFields {
			t.Fatalf("room %d: the finder's request has %d fields: %v", room, len(document.fields), err)
		}
		candidates := targetCandidatesOn(t, packet, snapshot, request.Payload())
		verification, err := NewVerificationContextPacket(packet, candidates)
		if err != nil {
			t.Fatal(err)
		}
		verificationRequest, _ := verification.ProviderRequest()
		if document, err := parseSanitizableRequest(verificationRequest, scope); err != nil || len(document.fields) > maximumSanitizedFields {
			t.Fatalf("room %d: the checker's request has %d fields: %v", room, len(document.fields), err)
		}
	}
}

// targetCandidatesOn admits one candidate on the first review_target source.
func targetCandidatesOn(t *testing.T, packet ContextPacket, snapshot ReviewSnapshot, payload []byte) CandidateBatch {
	t.Helper()
	document := `{"schema_version":3,"candidates":[` + targetCandidate("Unchecked value", "t00", 1, `["t00"]`) + `]}`
	candidates, err := ParseContextCandidateBatch(v7Response(t, document), payload, snapshot, packet.EvidenceItems())
	if err != nil {
		t.Fatal(err)
	}
	return candidates
}

func TestReviewTargetTextIsSecretScannedBeforeEgress(t *testing.T) {
	const secret = "sk-proj-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	for name, test := range map[string]struct {
		mutate func(*ReviewTargetFacts)
		fields int
	}{
		"module root":   {func(f *ReviewTargetFacts) { f.Module.Root = "app-" + secret }, 1},
		"owner name":    {func(f *ReviewTargetFacts) { f.Module.Owners[0] = "@" + secret }, 1},
		"package":       {func(f *ReviewTargetFacts) { f.Package = "example.com/" + secret }, 1},
		"feature name":  {func(f *ReviewTargetFacts) { f.Features[0].Name = "/users/" + secret }, 1},
		"breach import": {func(f *ReviewTargetFacts) { f.Breaches[0].Import = "example.com/" + secret }, 1},
		"file path": {func(f *ReviewTargetFacts) {
			path := "app/" + secret + ".go"
			f.Files[0].Path, f.Features[0].Path, f.Breaches[0].Path = path, path, path
		}, 3},
	} {
		t.Run(name, func(t *testing.T) {
			facts := targetFacts("u1", targetFiles())
			test.mutate(&facts)
			generation, snapshot, payload := targetPacket(t, facts)
			generationRequest, _ := provider.NewRequest(provider.CapabilityReviewV1, "application/json", payload)
			verification, err := NewVerificationContextPacket(generation, targetCandidates(t, generation, snapshot, payload))
			if err != nil {
				t.Fatal(err)
			}
			verificationRequest, _ := verification.ProviderRequest()
			scope := generation.ReviewScopeIdentity()
			for side, raw := range map[string]provider.Request{"finder": generationRequest, "checker": verificationRequest} {
				document, err := parseSanitizableRequest(raw, scope)
				if err != nil {
					t.Fatalf("%s: %v", side, err)
				}
				codebaseFields := 0
				for _, field := range document.fields {
					if field.role == FieldRoleCodebaseText {
						codebaseFields++
					}
				}
				// The overview's two roots and two owners, then the target's
				// root, owner, package, two file paths, feature path and name,
				// and breach path and import.
				if codebaseFields != 13 {
					t.Fatalf("%s: %d codebase fields", side, codebaseFields)
				}
				client, found := maskedCheckRunsProjection(t, document, secret)
				if found[FieldRoleCodebaseText] != test.fields || name != "file path" && len(found) != 1 {
					t.Fatalf("%s: the secret was not found in the review_target fields: %v", side, found)
				}
				var sanitized SanitizedModelRequest
				if side == "finder" {
					sanitized, _, err = newFixedGenerationRequestSanitizer(client).SanitizeGeneration(context.Background(), raw, scope, sentLinesFiles(t, raw.Payload()))
				} else {
					sanitized, _, err = newFixedVerificationRequestSanitizer(client).SanitizeVerification(context.Background(), raw, scope, sentLinesFiles(t, raw.Payload()))
				}
				if err != nil {
					t.Fatalf("%s: sanitize: %v", side, err)
				}
				dispatch, err := sanitized.ProviderRequest()
				if err != nil {
					t.Fatal(err)
				}
				inner := sanitized.request.Payload()
				if bytes.Contains(dispatch.Payload(), []byte(secret)) || bytes.Contains(inner, []byte(secret)) || !bytes.Contains(inner, []byte(strings.Repeat("*", len(secret)))) {
					t.Fatalf("%s: the secret was not masked before egress", side)
				}
				var masked struct {
					ReviewTarget *reviewTargetWire `json:"review_target"`
				}
				if json.Unmarshal(inner, &masked) != nil || masked.ReviewTarget == nil || !validReviewTargetWire(masked.ReviewTarget) {
					t.Fatalf("%s: the masked object is out of its bounds", side)
				}
			}
		})
	}
}

// Specialist guidance written for change reviews is followed, in a codebase
// review only, by a note that applies it to the review_target sources.
func TestCodebaseReviewSpecialistGuidanceEndsWithTheTargetNote(t *testing.T) {
	specialist, err := NewContextSpecialist("bug_hunter")
	if err != nil {
		t.Fatal(err)
	}
	generation, _, _ := targetPacket(t, targetFacts("u1", targetFiles()))
	bound, err := generation.WithSpecialist(specialist)
	if err != nil {
		t.Fatal(err)
	}
	request, err := bound.ProviderRequest()
	if err != nil {
		t.Fatal(err)
	}
	guidance := fmt.Sprintf(specialistGuidanceHeading, "bug_hunter") + specialist.Instructions()
	system, err := TrustedModelRequestInstructions(request.Payload())
	if err != nil || system != targetCandidateOutputInstructions+guidance+targetSpecialistNote {
		t.Fatal("the codebase review's specialist guidance does not end with the target note")
	}
	_, change, _ := specialistPacketFixture(t, "bug_hunter")
	changeRequest, err := change.ProviderRequest()
	if err != nil {
		t.Fatal(err)
	}
	system, err = TrustedModelRequestInstructions(changeRequest.Payload())
	if err != nil || system != candidateOutputInstructions+guidance || strings.Contains(system, targetSpecialistNote) {
		t.Fatal("a change review's specialist guidance changed")
	}
}
