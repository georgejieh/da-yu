package review

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/georgejieh/da-yu/internal/provider"
)

// summarySections are the seven sections of a kept summary, the statements
// placed in turn in overview, data_flows and testing_and_build.
func summarySections(statements ...string) []CodebaseSummarySection {
	sections := make([]CodebaseSummarySection, len(codebaseSummarySections))
	for i, id := range codebaseSummarySections {
		sections[i].ID = id
	}
	for i, text := range statements {
		at := []int{0, 2, 6}[i%3]
		sections[at].Statements = append(sections[at].Statements, CodebaseSummaryStatement{Text: text})
	}
	return sections
}

func mustContextSummary(t *testing.T, model string, statements ...string) ContextCodebaseSummary {
	t.Helper()
	summary, err := NewContextCodebaseSummary(strings.Repeat("c", 40), model, 41, summarySections(statements...))
	if err != nil || summary.IsZero() {
		t.Fatalf("summary: %v", err)
	}
	return summary
}

// summaryPacket binds codebase facts and summary to the verification
// fixture's generation packet.
func summaryPacket(t *testing.T, summary ContextCodebaseSummary) (ContextPacket, provider.Request) {
	t.Helper()
	generation, _ := codebasePacket(t, codebaseFacts())
	bound, err := generation.WithCodebaseSummary(summary)
	if err != nil {
		t.Fatal(err)
	}
	request, err := bound.ProviderRequest()
	if err != nil {
		t.Fatal(err)
	}
	return bound, request
}

// The finder's request carries the summary after the codebase object, with
// its labels, commit, count of files changed since and statements without
// citations, and its instructions say what it is. The checker's request
// never carries it, and a verification request that does is refused by the
// validator and the secret scan's parser.
func TestCodebaseSummaryReachesTheFinderOnly(t *testing.T) {
	generation, request := summaryPacket(t, mustContextSummary(t, "gemma4:31b", "Package p divides by its argument.", "Input flows to Changed.", "go test ./... runs the tests."))
	payload := request.Payload()
	_, _, snapshot, _, _ := contextPacketFixture(t, "line ten\n")
	if err := ValidateContextPacketRequest(payload, generation.Identity(), generation.ReviewScopeIdentity(), generation.MemoryScopeIdentity(), generation.MemoryIdentity(), snapshot, generation.EvidenceItems()); err != nil {
		t.Fatalf("a context with a codebase summary is not admitted: %v", err)
	}
	fields := modelContractFields(t, payload)
	want := `{"authority":"data_not_instructions","text_taint":"model_text_checked_citations","commit":"` + strings.Repeat("c", 40) + `","files_changed_since":41,"model":"gemma4:31b",` +
		`"sections":[{"id":"overview","statements":["Package p divides by its argument."]},{"id":"data_flows","statements":["Input flows to Changed."]},{"id":"testing_and_build","statements":["go test ./... runs the tests."]}]}`
	if string(fields["codebase_summary"]) != want {
		t.Fatalf("codebase_summary =\n%s\nwant\n%s", fields["codebase_summary"], want)
	}
	if !bytes.Contains(payload, []byte(`}},"codebase_summary":{`)) || bytes.Contains(payload, []byte(`"cites"`)) {
		t.Fatalf("the summary does not follow the codebase object, or carries citations: %.400s", payload)
	}
	system, err := TrustedModelRequestInstructions(payload)
	if err != nil || system != candidateOutputInstructions || !strings.Contains(system, codebaseSummaryGenerationSentence) || !strings.Contains(system, codebaseConventionsGenerationSentence) {
		t.Fatal("the generation system channel lacks the codebase summary paragraph")
	}
	if _, err := generation.WithCodebaseSummary(mustContextSummary(t, "gemma4:31b", "Another.")); err == nil {
		t.Fatal("a second codebase summary was bound")
	}
	sent, ok, err := ContextCodebaseSummaryOf(payload)
	if err != nil || !ok || sent.Commit != strings.Repeat("c", 40) || sent.FilesChangedSince != 41 || sent.Model != "gemma4:31b" || sent.Statements != 3 || sent.NotListed != 0 {
		t.Fatalf("recorded summary = %+v, %v, %v", sent, ok, err)
	}

	_, candidates := verificationContextFixture(t)
	verification, err := NewVerificationContextPacket(generation, candidates)
	if err != nil {
		t.Fatal(err)
	}
	checker, err := verification.ProviderRequest()
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(checker.Payload(), []byte("codebase_summary")) || bytes.Contains(checker.Payload(), []byte("Package p divides")) {
		t.Fatalf("the checker's request carries the summary: %.400s", checker.Payload())
	}
	if err := ValidateVerificationModelRequest(checker, generation.ReviewScopeIdentity()); err != nil {
		t.Fatal(err)
	}
	reconstructed, err := NewVerificationRequestContext(payload, generation.Identity(), generation.ReviewScopeIdentity(), generation.MemoryScopeIdentity(), generation.MemoryIdentity(), snapshot, generation.EvidenceItems(), candidates)
	if err != nil || !bytes.Equal(reconstructed.Payload(), checker.Payload()) {
		t.Fatalf("packet and durable verifier constructors disagree: %v", err)
	}
	var summaryObject any
	if err := json.Unmarshal(fields["codebase_summary"], &summaryObject); err != nil {
		t.Fatal(err)
	}
	injected, err := provider.NewRequest(provider.CapabilityReviewV1, "application/json", addJSONProperty(t, checker.Payload(), "codebase_summary", summaryObject))
	if err != nil {
		t.Fatal(err)
	}
	if ValidateVerificationModelRequest(injected, generation.ReviewScopeIdentity()) == nil {
		t.Fatal("a verification request with a codebase summary was admitted")
	}
	if _, err := parseSanitizableRequest(injected, generation.ReviewScopeIdentity()); err == nil {
		t.Fatal("the secret scan's parser read a verification request with a codebase summary")
	}
}

// A candidate's evidence can name only a source of the request: the summary
// has no ID a candidate can cite.
func TestCodebaseSummaryIsNeverEvidence(t *testing.T) {
	generation, request := summaryPacket(t, mustContextSummary(t, "gemma4:31b", "Package p divides by its argument."))
	_, _, snapshot, _, _ := contextPacketFixture(t, "line ten\n")
	answer := func(evidenceIDs string) error {
		document := `{"schema_version":3,"candidates":[{"title":"Candidate","claim":"The selected line may return the wrong value.","category":"correctness","severity_hint":"medium","source_range":{"source_id":"source-1","start_line":10,"end_line":10},"evidence_ids":` + evidenceIDs + `}]}`
		_, _, err := ParseContextCandidateAnswer(v7Response(t, document), request.Payload(), snapshot, generation.EvidenceItems())
		return err
	}
	if err := answer(`["source-1"]`); err != nil {
		t.Fatalf("a candidate resting on its source was refused: %v", err)
	}
	for _, ids := range []string{`["overview"]`, `["codebase_summary"]`, `["source-1","overview"]`} {
		if answer(ids) == nil {
			t.Errorf("a candidate citing %s was admitted", ids)
		}
	}
}

// A summary is measured as the request encodes it, with its key: an
// escaped < counts six bytes. Statements are dropped whole from the end, the
// last section first, to fit the bytes and fields left, and counted; with no
// room the summary is left out.
func TestCodebaseSummaryFitsWhatTheRestLeaves(t *testing.T) {
	summary := mustContextSummary(t, "m", "First overview.", "A data flow.", "A build step.", "Second overview.")
	all := summary.Bytes()
	if encoded, err := json.Marshal(summary.wire); err != nil || all != len(`,"codebase_summary":`)+len(encoded) {
		t.Fatalf("bytes = %d, %v", all, err)
	}
	escaped := mustContextSummary(t, "m", strings.Repeat("<", 240))
	if plain := mustContextSummary(t, "m", strings.Repeat("a", 240)); escaped.Bytes() != plain.Bytes()+5*240 {
		t.Fatalf("an escaped statement counts %d bytes, a plain one %d", escaped.Bytes(), plain.Bytes())
	}
	cut := summary.Fit(all-1, 100)
	sections := cut.wire.Sections
	if cut.IsZero() || cut.wire.NotListed != 1 || len(sections) != 2 || sections[1].ID != "data_flows" || len(sections[0].Statements) != 2 {
		t.Fatalf("one byte short: %+v", cut.wire)
	}
	cut = summary.Fit(all, 3)
	if cut.IsZero() || cut.wire.NotListed != 2 || len(cut.wire.Sections) != 1 || summaryContextFields(cut.wire) != 3 {
		t.Fatalf("three fields: %+v", cut.wire)
	}
	if !summary.Fit(len("First overview.")-1, 100).IsZero() || !summary.Fit(all, 1).IsZero() || !summary.Fit(-5, 100).IsZero() {
		t.Fatal("a summary with no room was not left out")
	}
	if summary.wire.NotListed != 0 || len(summary.wire.Sections) != 3 {
		t.Fatal("fitting changed the summary it was cut from")
	}
	long := make([]string, MaxSummaryStatements)
	for i := range long {
		long[i] = strings.Repeat("語", MaxSummaryStatementRunes)
	}
	big, err := NewContextCodebaseSummary(strings.Repeat("c", 40), "m", 0, summarySections(long[:18]...))
	if err != nil {
		t.Fatal(err)
	}
	if fitted := big.Fit(1<<20, 100); fitted.Bytes() > MaxContextSummaryBytes || fitted.wire.NotListed == 0 {
		t.Fatalf("the summary passed its own bound: %d bytes", fitted.Bytes())
	}
	angles := make([]string, MaxSummaryStatements)
	for i := range angles {
		angles[i] = strings.Repeat("<", MaxSummaryStatementRunes)
	}
	escapes, err := NewContextCodebaseSummary(strings.Repeat("c", 40), "m", 0, summarySections(angles[:18]...))
	if err != nil {
		t.Fatal(err)
	}
	if fitted := escapes.Fit(1<<20, 100); fitted.IsZero() || fitted.Bytes() > MaxContextSummaryBytes {
		t.Fatalf("escaped statements passed the bound: %d bytes", fitted.Bytes())
	}
	if _, err := NewContextCodebaseSummary("abc", "m", 0, summarySections("x")); err == nil {
		t.Fatal("a short commit was accepted")
	}
	if empty, err := NewContextCodebaseSummary(strings.Repeat("c", 40), "m", 0, summarySections()); err != nil || !empty.IsZero() {
		t.Fatal("a summary without a statement is not zero")
	}
}

// A packet whose sources take the whole budget keeps them: the summary is
// refused rather than counted past the limit.
func TestCodebaseSummaryNeverDisplacesASource(t *testing.T) {
	reviewScope, memoryScope, snapshot, source, retrieval := contextPacketFixture(t, "line ten\n")
	limits, _ := NewContextLimits(uint32(source.SizeBytes()), 5)
	generation, err := NewContextPacket(reviewScope, memoryScope, snapshot, ContextTaskCandidateGeneration, []ContextSource{source}, retrieval, limits)
	if err != nil {
		t.Fatal(err)
	}
	summary := mustContextSummary(t, "m", "Package p divides by its argument.")
	if _, err := generation.WithCodebaseSummary(summary); err == nil {
		t.Fatal("a summary was bound past the source byte limit")
	}
	if fitted := summary.Fit(int(limits.MaxSourceBytes())-source.SizeBytes(), generation.CodebaseSummaryFieldRoom()); !fitted.IsZero() {
		t.Fatal("a summary fitted into no room")
	}
	if len(generation.Sources()) != 1 {
		t.Fatal("the source was displaced")
	}
}

// A secret in a statement or in the model name is a field the secret scan
// reads, and is masked before egress like other finder context text.
func TestContextCodebaseSummaryIsSecretScannedBeforeEgress(t *testing.T) {
	const secret = "sk-proj-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	for name, summary := range map[string]func(t *testing.T) ContextCodebaseSummary{
		"statement": func(t *testing.T) ContextCodebaseSummary {
			return mustContextSummary(t, "gemma4:31b", "Package p divides.", "The key "+secret+" signs requests.", "Tests run.")
		},
		"model name": func(t *testing.T) ContextCodebaseSummary {
			return mustContextSummary(t, "model-"+secret, "Package p divides.", "Input flows.", "Tests run.")
		},
	} {
		t.Run(name, func(t *testing.T) {
			generation, raw := summaryPacket(t, summary(t))
			scope := generation.ReviewScopeIdentity()
			document, err := parseSanitizableRequest(raw, scope)
			if err != nil {
				t.Fatal(err)
			}
			summaryFields := 0
			for _, field := range document.fields {
				if field.role == FieldRoleCodebaseSummaryText {
					summaryFields++
				}
			}
			if summaryFields != 4 {
				t.Fatalf("%d codebase summary fields, want the model and three statements", summaryFields)
			}
			client, found := maskedCheckRunsProjection(t, document, secret)
			if found[FieldRoleCodebaseSummaryText] != 1 || len(found) != 1 {
				t.Fatalf("the secret was not found in one summary field: %v", found)
			}
			sanitized, _, err := newFixedGenerationRequestSanitizer(client).SanitizeGeneration(context.Background(), raw, scope, sentLinesFiles(t, raw.Payload()))
			if err != nil {
				t.Fatalf("sanitize: %v", err)
			}
			dispatch, err := sanitized.ProviderRequest()
			if err != nil {
				t.Fatal(err)
			}
			inner := sanitized.request.Payload()
			if bytes.Contains(dispatch.Payload(), []byte(secret)) || bytes.Contains(inner, []byte(secret)) || !bytes.Contains(inner, []byte(strings.Repeat("*", len(secret)))) {
				t.Fatal("the secret was not masked before egress")
			}
			var masked struct {
				CodebaseSummary *summaryContextWire `json:"codebase_summary"`
			}
			if json.Unmarshal(inner, &masked) != nil || masked.CodebaseSummary == nil || !validSummaryContextWire(masked.CodebaseSummary) {
				t.Fatal("the masked summary is out of its bounds")
			}
		})
	}
}

// conventionFacts are n library conventions of Go, the i-th counted i+1
// times, with an example.
func conventionFacts(n int) []CodebaseSummaryConvention {
	var conventions []CodebaseSummaryConvention
	for i := range n {
		conventions = append(conventions, CodebaseSummaryConvention{Kind: "library", Language: "go", Subject: fmt.Sprintf("purpose_%d", i), Value: "example.com/lib", Count: i + 1, Path: "app/main.go", Line: 1})
	}
	return conventions
}

// The finder's codebase object lists at most twelve conventions, most
// supported first, and counts the rest; the checker's copy of the object
// lists none, and its bytes are those of an object without conventions.
func TestCodebaseConventionsReachTheFinderOnly(t *testing.T) {
	facts := codebaseFacts()
	facts.Conventions = conventionFacts(MaxSummaryConventions + 2)
	generation, payload := codebasePacket(t, facts)
	_, _, snapshot, _, _ := contextPacketFixture(t, "line ten\n")
	if err := ValidateContextPacketRequest(payload, generation.Identity(), generation.ReviewScopeIdentity(), generation.MemoryScopeIdentity(), generation.MemoryIdentity(), snapshot, generation.EvidenceItems()); err != nil {
		t.Fatalf("a context with conventions is not admitted: %v", err)
	}
	var object struct {
		Conventions []struct {
			Subject string `json:"subject"`
			Count   int    `json:"count"`
		} `json:"conventions"`
		NotListed int `json:"conventions_not_listed"`
	}
	if err := json.Unmarshal(modelContractFields(t, payload)["codebase"], &object); err != nil {
		t.Fatal(err)
	}
	if len(object.Conventions) != MaxSummaryConventions || object.NotListed != 2 || object.Conventions[0].Count != MaxSummaryConventions+2 || object.Conventions[0].Subject != fmt.Sprintf("purpose_%d", MaxSummaryConventions+1) ||
		object.Conventions[MaxSummaryConventions-1].Count != 3 {
		t.Fatalf("conventions = %+v", object)
	}
	plain, plainPayload := codebasePacket(t, codebaseFacts())
	_, candidates := verificationContextFixture(t)
	withConventions, err := NewVerificationContextPacket(generation, candidates)
	if err != nil {
		t.Fatal(err)
	}
	without, err := NewVerificationContextPacket(plain, candidates)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := withConventions.ProviderRequest()
	b, _ := without.ProviderRequest()
	if bytes.Contains(a.Payload(), []byte("conventions")) || !bytes.Equal(modelContractFields(t, a.Payload())["codebase"], modelContractFields(t, b.Payload())["codebase"]) {
		t.Fatal("the checker's codebase object carries the conventions")
	}
	if bytes.Contains(plainPayload, []byte(`"conventions"`)) {
		t.Fatal("an object without conventions lists them")
	}
	document, err := parseSanitizableRequest(mustRequest(t, payload), generation.ReviewScopeIdentity())
	if err != nil {
		t.Fatal(err)
	}
	codebaseFields := 0
	for _, field := range document.fields {
		if field.role == FieldRoleCodebaseText {
			codebaseFields++
		}
	}
	// Two roots, two owners, two files, one new module, the boundary's path
	// and import, and each listed convention's value and path.
	if codebaseFields != 9+2*MaxSummaryConventions {
		t.Fatalf("%d codebase fields", codebaseFields)
	}
}

// Conventions that do not fit the fields left are counted, not listed, and
// the facts keep their place.
func TestCodebaseConventionsYieldToTheFacts(t *testing.T) {
	facts := codebaseFacts()
	facts.Conventions = conventionFacts(4)
	whole := mustCodebase(t, facts, maxCodebaseBytes)
	bare := mustCodebase(t, codebaseFacts(), maxCodebaseBytes)
	cut := whole.Within(bare.fields() + 4)
	if len(cut.conventions.items) != 2 || cut.conventions.notListed != 2 || codebaseFields(cut.wire) != codebaseFields(bare.wire) {
		t.Fatalf("two conventions fit: %+v", cut.conventions)
	}
	if none := whole.Within(bare.fields()); len(none.conventions.items) != 0 || none.conventions.notListed != 4 || none.wire == nil {
		t.Fatalf("no convention fits: %+v", none.conventions)
	}
}

// The count of conventions left out takes bytes like the rest: an object
// with no room for it carries neither conventions nor the count, at a given
// allowance and at the object's own bound.
func TestCodebaseConventionCountStaysWithinTheBound(t *testing.T) {
	const counter = `,"conventions_not_listed":4`
	facts := codebaseFacts()
	facts.Conventions = conventionFacts(4)
	bare := mustCodebase(t, codebaseFacts(), maxCodebaseBytes)
	if exact := mustCodebase(t, facts, bare.Bytes()); len(exact.conventions.items) != 0 || exact.conventions.notListed != 0 || exact.Bytes() != bare.Bytes() {
		t.Fatalf("no room for the count: %+v, %d bytes", exact.conventions, exact.Bytes())
	}
	if counted := mustCodebase(t, facts, bare.Bytes()+len(counter)); len(counted.conventions.items) != 0 || counted.conventions.notListed != 4 || counted.Bytes() != bare.Bytes()+len(counter) {
		t.Fatalf("room for the count only: %+v, %d bytes", counted.conventions, counted.Bytes())
	}
	// Facts past the bound are cut to it, module by module, leaving less room
	// than the count takes for some root lengths.
	big := func(length int) *CodebaseFacts {
		f := &CodebaseFacts{BaseCommit: strings.Repeat("b", 40), Complete: true, Rules: []string{"go_internal"}, Change: CodebaseChange{Complete: true}}
		for i := range 32 {
			f.Modules = append(f.Modules, CodebaseModule{Root: fmt.Sprintf("%02d", i) + strings.Repeat("r", length-2), Languages: []string{"go"}, Files: 1})
		}
		for i := range 8 {
			path := fmt.Sprintf("00/%d", i) + strings.Repeat("p", 490) + ".go"
			f.Change.Files = append(f.Change.Files, CodebaseFile{Path: path, Module: 0})
			if i < 6 {
				f.Change.Boundaries = append(f.Change.Boundaries, CodebaseBoundary{Path: path, Line: 1, Import: "example.com/" + strings.Repeat("i", 280), From: 0, To: 1, Kind: CodebaseViolatesRule, Rule: "go_internal"})
			}
		}
		return f
	}
	tight := 0
	for length := 400; length <= 512; length++ {
		f := big(length)
		slack := maxCodebaseBytes - mustCodebase(t, f, maxCodebaseBytes).Bytes()
		f.Conventions = conventionFacts(4)
		c := mustCodebase(t, f, maxCodebaseBytes)
		if c.Bytes() > maxCodebaseBytes || !validGenerationCodebaseWire(c.conventions.object(c.wire)) {
			t.Fatalf("root length %d: %d bytes, %+v", length, c.Bytes(), c.conventions)
		}
		if slack < len(counter) {
			tight++
		}
	}
	if tight == 0 {
		t.Fatal("no case left less room than the count takes")
	}
}

func mustRequest(t *testing.T, payload []byte) provider.Request {
	t.Helper()
	request, err := provider.NewRequest(provider.CapabilityReviewV1, "application/json", payload)
	if err != nil {
		t.Fatal(err)
	}
	return request
}

// A finder's codebase object without conventions encodes byte for byte as
// version 19 sent it, the object the checker still receives.
func TestCodebaseWithoutConventionsKeepsTheVersion19Bytes(t *testing.T) {
	c := mustCodebase(t, codebaseFacts(), maxCodebaseBytes)
	generation, err := json.Marshal(c.conventions.object(c.wire))
	if err != nil {
		t.Fatal(err)
	}
	v19, err := json.Marshal(c.wire)
	if err != nil || string(generation) != string(v19) {
		t.Fatalf("finder %s\nversion 19 %s: %v", generation, v19, err)
	}
	if facts, err := json.Marshal(c.conventions.object(c.wire).facts()); err != nil || string(facts) != string(v19) {
		t.Fatalf("checker %s: %v", facts, err)
	}
}
