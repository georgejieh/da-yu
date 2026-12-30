package review

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/georgejieh/da-yu/internal/provider"
)

// targetVerification is the verification request of a codebase review whose
// unit holds sources.
func targetVerification(t *testing.T, facts ReviewTargetFacts, sources []ContextSource) VerificationRequestContext {
	t.Helper()
	packet, snapshot := targetBasePacket(t, ContextTaskTargetCandidateGeneration, sources, nil)
	target, err := NewContextReviewTarget(facts)
	if err != nil {
		t.Fatal(err)
	}
	if packet, err = packet.WithReviewTarget(target.Within(packet.TargetFieldRoom())); err != nil {
		t.Fatal(err)
	}
	request, err := packet.ProviderRequest()
	if err != nil {
		t.Fatal(err)
	}
	verification, err := NewVerificationRequestContext(request.Payload(), packet.Identity(), packet.ReviewScopeIdentity(), packet.MemoryScopeIdentity(), packet.MemoryIdentity(), snapshot, packet.EvidenceItems(), targetCandidates(t, packet, snapshot, request.Payload()))
	if err != nil {
		t.Fatal(err)
	}
	return verification
}

// The custom checks request of a unit holds its ranges with the lines of
// their files, each once and without how it changed, and nothing of the
// context the review added; an answer cites those lines.
func TestCustomChecksOfAUnitHoldItsRanges(t *testing.T) {
	files := append(targetFiles(), ReviewTargetFile{Path: "app/util.go", StartLine: 20, EndLine: 20, Part: 3, Parts: 3})
	verification := targetVerification(t, targetFacts("u1", files), targetSources(t, files))
	requests, unevaluated, err := CustomChecksRequests(verification, []CustomCheckInput{
		{Name: "util", Text: "Helpers are documented.", Paths: []string{"app/util.go"}},
		{Name: "all", Text: "No global state.", Paths: []string{"app/util.go", "app/main.go"}},
	})
	if err != nil || len(requests) != 1 || unevaluated != nil {
		t.Fatalf("%d requests, unevaluated %+v: %v", len(requests), unevaluated, err)
	}
	payload := requests[0].Payload()
	fields := modelContractFields(t, payload)
	if string(fields["task"]) != `"target_custom_checks"` || string(fields["schema_version"]) != "20" {
		t.Fatalf("task=%s schema_version=%s", fields["task"], fields["schema_version"])
	}
	want := `[{"source_id":"s1","path":"app/util.go","start_line":10,"end_line":11,"content":"// file 2 line 10\n// file 2 line 11\n"},` +
		`{"source_id":"s2","path":"app/util.go","start_line":20,"end_line":20,"content":"// file 3 line 20\n"},` +
		`{"source_id":"s3","path":"app/main.go","start_line":1,"end_line":3,"content":"// file 1 line 1\n// file 1 line 2\n// file 1 line 3\n"}]`
	if string(fields["sources"]) != want {
		t.Fatalf("sources =\n%s\nwant\n%s", fields["sources"], want)
	}
	if want := `[{"name":"util","text":"Helpers are documented.","source_ids":["s1","s2"]},{"name":"all","text":"No global state.","source_ids":["s3","s1","s2"]}]`; string(fields["checks"]) != want {
		t.Fatalf("checks = %s", fields["checks"])
	}
	system, err := TrustedModelRequestInstructions(payload)
	if err != nil || strings.Contains(system, "changed_lines") || !strings.Contains(system, "This is existing code, not a change") {
		t.Fatalf("system text %q: %v", system, err)
	}
	if size, err := TargetCustomChecksSystemChannelBytes(); err != nil || size != uint64(len(system)) {
		t.Fatalf("the estimate counts %d bytes of a system text of %d: %v", size, len(system), err)
	}
	outcomes, err := ParseCustomChecksAnswer(v7Response(t, `{"schema_version":1,"checks":[{"name":"util","status":"fail","reason":"No comment.","evidence":[{"source_id":"s1","start_line":1,"end_line":1},{"source_id":"s2","start_line":20,"end_line":20}]},{"name":"all","status":"pass","reason":"","evidence":[]}]}`), requests[0])
	if err != nil || len(outcomes) != 2 || outcomes[0].Status != CustomCheckFailed || !slices.Equal(outcomes[0].Evidence, []CustomCheckEvidence{{Path: "app/util.go", StartLine: 20, EndLine: 20}}) {
		t.Fatalf("outcomes = %+v, %v", outcomes, err)
	}
}

// A unit's checks take one request per MaxCustomChecksPerRequest, as an
// estimate counts them.
func TestCustomChecksOfAUnitArePacked(t *testing.T) {
	files := targetFiles()
	verification := targetVerification(t, targetFacts("u1", files), targetSources(t, files))
	for _, count := range []int{1, MaxCustomChecksPerRequest, MaxCustomChecksPerRequest + 1, MaxCustomChecks} {
		var checks []CustomCheckInput
		for index := range count {
			checks = append(checks, CustomCheckInput{Name: fmt.Sprintf("check-%d", index), Text: strings.Repeat("x", maxCustomCheckTextBytes), Paths: []string{files[index%2].Path}})
		}
		requests, unevaluated, err := CustomChecksRequests(verification, checks)
		if err != nil || unevaluated != nil || len(requests) != (count+MaxCustomChecksPerRequest-1)/MaxCustomChecksPerRequest {
			t.Errorf("%d checks: %d requests, unevaluated %v: %v", count, len(requests), unevaluated, err)
		}
	}
}

// A unit's check names files of the unit alone, and a change's check none.
func TestCustomChecksOfAUnitAreChecked(t *testing.T) {
	files := targetFiles()
	unit := targetVerification(t, targetFacts("u1", files), targetSources(t, files))
	change, _ := checkAuthoringFixture(t)
	for name, test := range map[string]struct {
		verification VerificationRequestContext
		check        CustomCheckInput
	}{
		"a file of the context":     {unit, CustomCheckInput{Name: "a", Text: "x", Paths: []string{"lib/lib.go"}}},
		"no file":                   {unit, CustomCheckInput{Name: "a", Text: "x"}},
		"a changed file":            {unit, customCheckInput("a", "x", "app/main.go")},
		"a file and a change":       {unit, CustomCheckInput{Name: "a", Text: "x", Paths: []string{"app/main.go"}, Sources: []CustomCheckSource{{Path: "app/main.go", Change: CustomCheckAdded, Content: "a\n"}}}},
		"a unit's file of a change": {change, CustomCheckInput{Name: "a", Text: "x", Paths: []string{"internal/example.go"}}},
	} {
		if requests, _, err := CustomChecksRequests(test.verification, []CustomCheckInput{test.check}); !errors.Is(err, ErrInvalidCustomChecks) || requests != nil {
			t.Errorf("%s: %d requests, %v", name, len(requests), err)
		}
	}
}

// Only a unit's request has ranges, and it says nothing of a change.
func TestCustomCheckSourcesOfAUnitHaveNoChange(t *testing.T) {
	files := targetFiles()
	verification := targetVerification(t, targetFacts("u1", files), targetSources(t, files))
	requests, _, err := CustomChecksRequests(verification, []CustomCheckInput{{Name: "a", Text: "x", Paths: []string{"app/util.go"}}})
	if err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*customChecksContextWire){
		"unchanged":       func(*customChecksContextWire) {},
		"change":          func(w *customChecksContextWire) { w.Sources[0].Change = CustomCheckAdded },
		"changed lines":   func(w *customChecksContextWire) { w.Sources[0].ChangedLines = []customCheckLinesWire{{10, 10}} },
		"removed lines":   func(w *customChecksContextWire) { w.Sources[0].RemovedLines = []customCheckRemovedWire{{10, "x"}} },
		"no first line":   func(w *customChecksContextWire) { w.Sources[0].StartLine = 0 },
		"lines reversed":  func(w *customChecksContextWire) { w.Sources[0].EndLine = 9 },
		"a change's task": func(w *customChecksContextWire) { w.Task = customChecksTask },
	} {
		wire, err := decodeCustomChecksContextWire(requests[0].Payload())
		if err != nil {
			t.Fatal(err)
		}
		change(&wire)
		if valid := validCustomChecksWire(wire, verification.ReviewScopeIdentity()); valid != (name == "unchanged") {
			t.Errorf("%s: valid %t", name, valid)
		}
	}
}

// A secret in a check's text is masked, and so is the part a range holds of
// a secret its file shows whole: a key whose body the range has without its
// first and last line. Without the unit's files nothing is sent.
func TestCustomChecksOfAUnitAreScannedInTheirFiles(t *testing.T) {
	const header, footer = "-----BEGIN PRIVATE KEY-----\n", "-----END PRIVATE KEY-----\n"
	const body = "ZmFrZS1rZXktYm9keS1saW5lLW9uZQ==\nZmFrZS1rZXktYm9keS1saW5lLXR3bw==\n"
	const secret = "sk-proj-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	pattern := regexp.MustCompile(`-----BEGIN PRIVATE KEY-----\n[A-Za-z0-9+/=\n]{16,}-----END PRIVATE KEY-----|` + secret)
	files := targetFiles()
	sources := targetSources(t, files)
	sources[len(sources)-1] = v7ContextSource(t, ContextStageReviewTarget, "t2", "app/util.go", 10, body)
	verification := targetVerification(t, targetFacts("u1", files), sources)
	requests, _, err := CustomChecksRequests(verification, []CustomCheckInput{{Name: "keys", Text: "Never commit " + secret + ".", Paths: []string{"app/util.go"}}})
	if err != nil || len(requests) != 1 {
		t.Fatal(err)
	}
	raw, err := requests[0].ProviderRequest()
	if err != nil {
		t.Fatal(err)
	}
	scope := verification.ReviewScopeIdentity()
	sanitizer := newFixedVerificationRequestSanitizer(scanningClientFixture{pattern: pattern})
	head := testFiles{LineSideHead: {"app/util.go": strings.Repeat("\n", 8) + header + body + footer}}
	sanitized, receipt, err := sanitizer.SanitizeVerification(context.Background(), raw, scope, head)
	if err != nil {
		t.Fatal(err)
	}
	inner := string(sanitized.request.Payload())
	if strings.Contains(inner, "ZmFrZS1rZXkt") || strings.Contains(inner, secret) || !strings.Contains(inner, `"content":"********************************\n********************************\n"`) {
		t.Fatalf("a secret was not masked: %s", inner)
	}
	if receipt.RedactedByteCount() != 64+len(secret) || validateSanitizedRequestProjection(raw, sanitized, receipt) != nil {
		t.Fatalf("the receipt does not reproduce the masking: %d redacted", receipt.RedactedByteCount())
	}
	masked, err := provider.NewRequest(provider.CapabilityReviewV1, "application/json", sanitized.request.Payload())
	if err != nil || ValidateVerificationModelRequest(masked, scope) != nil {
		t.Fatalf("the masked request does not validate: %v", err)
	}
	if _, _, err := sanitizer.SanitizeVerification(context.Background(), raw, scope, nil); err == nil {
		t.Fatal("a unit's request was sanitized without its files")
	}
}

// A unit's reuse key binds the checks that cover it: their names, texts,
// modes and globs.
func TestCodebaseReuseKeyBindsTheCustomChecks(t *testing.T) {
	facts := targetFacts("u1", targetFiles())
	payload := reuseTestPayload(t, "run-one", 100, facts, targetSources(t, facts.Files))
	keys := map[string]string{}
	for name, checks := range map[string][]CustomCheckDefinition{
		"none":     nil,
		"one":      {{Name: "a", Mode: "error", Text: "x", Paths: []string{"app/**"}}},
		"name":     {{Name: "b", Mode: "error", Text: "x", Paths: []string{"app/**"}}},
		"text":     {{Name: "a", Mode: "error", Text: "y", Paths: []string{"app/**"}}},
		"mode":     {{Name: "a", Mode: "warning", Text: "x", Paths: []string{"app/**"}}},
		"glob":     {{Name: "a", Mode: "error", Text: "x", Paths: []string{"app/util.go"}}},
		"two more": {{Name: "a", Mode: "error", Text: "x", Paths: []string{"app/**"}}, {Name: "b", Mode: "error", Text: "x", Paths: []string{"app/**"}}},
	} {
		binding := reuseTestBinding(t, "model")
		binding.CustomChecks = checks
		key, err := CodebaseUnitReuseKey(payload, binding)
		if err != nil {
			t.Fatal(err)
		}
		if other, found := keys[key]; found {
			t.Errorf("%s and %s share a key", name, other)
		}
		keys[key] = name
	}
}
