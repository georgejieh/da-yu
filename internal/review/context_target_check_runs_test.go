package review

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

var targetTestCommit = strings.Repeat("b", 40)

func mustTargetCheckRuns(t *testing.T, runs ...TargetCheckRun) TargetCheckRuns {
	t.Helper()
	value, err := NewTargetCheckRuns(targetTestCommit, runs)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func targetCheckRunsPacket(t *testing.T, runs TargetCheckRuns) (ContextPacket, ReviewSnapshot, []byte) {
	t.Helper()
	packet, snapshot, _ := targetPacket(t, targetFacts("u1", targetFiles()))
	packet, err := packet.WithTargetCheckRuns(runs)
	if err != nil {
		t.Fatal(err)
	}
	request, err := packet.ProviderRequest()
	if err != nil {
		t.Fatal(err)
	}
	return packet, snapshot, request.Payload()
}

func TestTargetCheckRunsAreBounded(t *testing.T) {
	many := func(count int) (entries []string) {
		for i := range count {
			entries = append(entries, fmt.Sprintf("m/a.Test%03d", i))
		}
		return entries
	}
	value := mustTargetCheckRuns(t,
		TargetCheckRun{Name: "go vet"},
		TargetCheckRun{Name: "go test ./...", Failing: append([]string{strings.Repeat("x", 500) + "\x1b[2J", "a\nb"}, many(20)...), FailingOmitted: 3},
		TargetCheckRun{Name: "npm test", Failing: many(20)},
		TargetCheckRun{Name: "ruff", Failing: many(1)},
	)
	if len(value.runs) != 2 || len(value.runs[0].Failing) != 22 || value.runs[0].FailingOmitted != 3 || len(value.runs[1].Failing) != 10 || value.runs[1].FailingOmitted != 10 || value.omitted != 1 {
		t.Fatalf("%+v", value)
	}
	if entry := value.runs[0].Failing[0]; len(entry) > maxCheckRunTestIDBytes || strings.ContainsRune(value.runs[0].Failing[1], '\n') {
		t.Fatalf("entries %q", value.runs[0].Failing[:2])
	}
	names := make([]TargetCheckRun, maxCheckRuns+2)
	for i := range names {
		names[i] = TargetCheckRun{Name: fmt.Sprintf("check %d", i), Failing: []string{"x"}}
	}
	if value := mustTargetCheckRuns(t, names...); len(value.runs) != maxCheckRuns || value.omitted != 2 {
		t.Fatalf("%d runs, %d omitted", len(value.runs), value.omitted)
	}
	if value := mustTargetCheckRuns(t, TargetCheckRun{Name: "go vet"}); !value.IsZero() || value.Identity() != "" || value.Bytes() != 0 {
		t.Fatalf("%+v", value)
	}
	if _, err := NewTargetCheckRuns("HEAD", nil); !errors.Is(err, ErrInvalidTargetCheckRuns) {
		t.Fatalf("err %v", err)
	}
}

func TestTargetCheckRunsFit(t *testing.T) {
	value := mustTargetCheckRuns(t, TargetCheckRun{Name: "one", Failing: []string{"a", "b", "c"}}, TargetCheckRun{Name: "two", Failing: []string{"d"}, FailingOmitted: 4})
	identity := value.Identity()
	if fitted := value.Fit(1<<20, 100); fitted.Identity() != identity {
		t.Fatal("a value that fits was changed")
	}
	fitted := value.Fit(1<<20, 3)
	if len(fitted.runs) != 1 || len(fitted.runs[0].Failing) != 2 || fitted.runs[0].FailingOmitted != 1 || fitted.omitted != 1 {
		t.Fatalf("%+v", fitted)
	}
	if fitted := value.Fit(value.Bytes()-1, 100); fitted.IsZero() || fitted.Bytes() >= value.Bytes() {
		t.Fatalf("%+v", fitted)
	}
	if !value.Fit(10, 100).IsZero() || !value.Fit(1<<20, 1).IsZero() {
		t.Fatal("a value without room was kept")
	}
	if value.Identity() != identity {
		t.Fatal("Fit changed its receiver")
	}
}

// The object and its system channel note are sent only when a check result
// names the unit; the verifier receives neither.
func TestTargetCheckRunsReachOnlyTheFinderOfACodebaseReview(t *testing.T) {
	plain, _, plainPayload := targetPacket(t, targetFacts("u1", targetFiles()))
	if bytes.Contains(plainPayload, []byte("target_check_runs")) {
		t.Fatal("a request without check results names them")
	}
	runs := mustTargetCheckRuns(t, TargetCheckRun{Name: "go test ./...", Failing: []string{"example.com/app.TestRun"}})
	packet, snapshot, payload := targetCheckRunsPacket(t, runs)
	if packet.identity == plain.identity {
		t.Fatal("the packet identity does not bind the check results")
	}
	var sent struct {
		Runs json.RawMessage `json:"target_check_runs"`
	}
	want := `{"source":"` + checkRunsSource + `","authority":"` + checkRunsAuthority + `","commit_id":"` + targetTestCommit + `","runs":[{"name":"go test ./...","failing":["example.com/app.TestRun"]}]}`
	if err := json.Unmarshal(payload, &sent); err != nil || string(sent.Runs) != want {
		t.Fatalf("target_check_runs = %s, %v", sent.Runs, err)
	}
	for name, payload := range map[string][]byte{"without": plainPayload, "with": payload} {
		system, err := TrustedModelRequestInstructions(payload)
		if err != nil || strings.Contains(system, targetCheckRunsNote) != (name == "with") {
			t.Fatalf("%s: %v\n%s", name, err, system)
		}
	}
	verification, err := NewVerificationContextPacket(packet, targetCandidates(t, packet, snapshot, payload))
	if err != nil {
		t.Fatal(err)
	}
	request, err := verification.ProviderRequest()
	if err != nil || bytes.Contains(request.Payload(), []byte("target_check_runs")) || bytes.Contains(request.Payload(), []byte("example.com/app.TestRun")) {
		t.Fatalf("the verifier receives the check results: %v", err)
	}
	system, err := TrustedModelRequestInstructions(request.Payload())
	if err != nil || strings.Contains(system, targetCheckRunsNote) {
		t.Fatalf("the verifier receives the note: %v", err)
	}
}

func TestTargetCheckRunsAreRefusedElsewhere(t *testing.T) {
	runs := mustTargetCheckRuns(t, TargetCheckRun{Name: "go vet", Failing: []string{"app/main.go:1: x"}})
	_, change, _ := specialistPacketFixture(t, "bug_hunter")
	if _, err := change.WithTargetCheckRuns(runs); err == nil {
		t.Fatal("a change review carries target check runs")
	}
	packet, _, _ := targetPacket(t, targetFacts("u1", targetFiles()))
	other, err := NewTargetCheckRuns(strings.Repeat("c", 40), []TargetCheckRun{{Name: "go vet", Failing: []string{"x"}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := packet.WithTargetCheckRuns(other); err == nil {
		t.Fatal("check results of another commit were accepted")
	}
	if _, err := packet.WithTargetCheckRuns(TargetCheckRuns{}); err == nil {
		t.Fatal("an empty object was accepted")
	}
}

// A recorded request whose object breaks its bounds or constants is refused.
func TestTargetCheckRunsReadback(t *testing.T) {
	packet, snapshot, payload := targetCheckRunsPacket(t, mustTargetCheckRuns(t, TargetCheckRun{Name: "go vet", Failing: []string{"app/main.go:1: x"}}))
	validate := func(payload []byte) error {
		return ValidateContextPacketRequest(payload, modelContractDigest(payload), packet.ReviewScopeIdentity(), packet.MemoryScopeIdentity(), packet.MemoryIdentity(), snapshot, packet.EvidenceItems())
	}
	if err := validate(payload); err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string][2]string{
		"entry with a control character": {`"app/main.go:1: x"`, `"app/main.go:1: \u001bx"`},
		"no entry":                       {`"failing":["app/main.go:1: x"]`, `"failing":[]`},
		"unknown field":                  {`"failing":["app/main.go:1: x"]`, `"failing":["app/main.go:1: x"],"note":"x"`},
		"another commit":                 {`"commit_id":"` + targetTestCommit + `","runs"`, `"commit_id":"` + strings.Repeat("c", 40) + `","runs"`},
	} {
		tampered := bytes.Replace(payload, []byte(edit[0]), []byte(edit[1]), 1)
		if bytes.Equal(tampered, payload) || validate(tampered) == nil {
			t.Fatalf("%s: accepted", name)
		}
	}
}

func TestTargetCheckRunTextIsSecretScannedBeforeEgress(t *testing.T) {
	const secret = "sk-proj-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	packet, _, _ := targetCheckRunsPacket(t, mustTargetCheckRuns(t, TargetCheckRun{Name: "lint " + secret, Failing: []string{"app/main.go:1: key " + secret, "app/main.go:2: y"}}))
	raw, err := packet.ProviderRequest()
	if err != nil {
		t.Fatal(err)
	}
	scope := packet.ReviewScopeIdentity()
	document, err := parseSanitizableRequest(raw, scope)
	if err != nil {
		t.Fatal(err)
	}
	client, found := maskedCheckRunsProjection(t, document, secret)
	if found[FieldRoleCheckRunText] != 2 {
		t.Fatalf("the secret was not found in the check run fields: %v", found)
	}
	sanitized, _, err := newFixedGenerationRequestSanitizer(client).SanitizeGeneration(context.Background(), raw, scope, sentLinesFiles(t, raw.Payload()))
	if err != nil {
		t.Fatal(err)
	}
	inner := sanitized.request.Payload()
	if bytes.Contains(inner, []byte(secret)) || !bytes.Contains(inner, []byte("app/main.go:1: key "+strings.Repeat("*", len(secret)))) {
		t.Fatal("the secret was not masked before egress")
	}
}

// The payload and the system channel text of requests without check results,
// of a codebase review's finder and checker and of a change review, are
// fixed.
func TestRequestsWithoutTargetCheckRunsAreFixed(t *testing.T) {
	target, snapshot, payload := targetPacket(t, targetFacts("u1", targetFiles()))
	verification, err := NewVerificationContextPacket(target, targetCandidates(t, target, snapshot, payload))
	if err != nil {
		t.Fatal(err)
	}
	checker, err := verification.ProviderRequest()
	if err != nil {
		t.Fatal(err)
	}
	_, change, _ := specialistPacketFixture(t, "bug_hunter")
	changed, err := change.ProviderRequest()
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, want string
		payload    []byte
	}{
		{"codebase finder", "7dcd6fe62f61f7623916428f8fd2afebc0ecec4d94913abb30488a4576992fbc", payload},
		{"codebase checker", "ff54c62ddf8a1c80afac9e4f3b54dde65df71a736add27210ecae0af6e86a025", checker.Payload()},
		{"change finder", "049fc41301a8cfb8542b3907e337611a536d1f1998f487d0ea5aee2d3fdef42a", changed.Payload()},
	} {
		system, err := TrustedModelRequestInstructions(test.payload)
		if err != nil {
			t.Fatal(err)
		}
		if got := modelContractDigest([]byte(system + "\n" + string(test.payload))); got != test.want {
			t.Errorf("%s: %s", test.name, got)
		}
	}
}
