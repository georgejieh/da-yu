package localreview

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestCompletedResultImportRefusesUnstartedAndInvalidValues(t *testing.T) {
	for _, status := range []string{"refused", "incomplete", "canceled", "failed"} {
		result, err := NewUnstartedResult(status)
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := EncodeResult(result)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ParseCompletedResult(encoded); err == nil {
			t.Fatal("unstarted result accepted as completed")
		}
		if _, err := result.CompletedMetadata(); err == nil {
			t.Fatal("unstarted result exposed completed metadata")
		}
	}
	if _, err := (Result{}).CompletedMetadata(); err == nil {
		t.Fatal("invalid result exposed metadata")
	}
	for _, encoded := range [][]byte{nil, []byte("null\n"), []byte("{}\n"), make([]byte, MaxResultJSONBytes+1)} {
		if _, err := ParseCompletedResult(encoded); err == nil {
			t.Fatal("invalid result accepted")
		}
	}
}

// A result whose every candidate the checker rejected is no_candidates; a
// capture of 0.1.0-alpha.1 that recorded it as incomplete still imports.
func TestAllRejectedResultImportsUnderEitherStatus(t *testing.T) {
	f := newRmModelFixture(t, rmModelFixtureOptions{verificationMode: "rejected"})
	s := rmSession(t, rmOptions(t, f, rmNewClock()))
	result, err := s.Run(context.Background(), rmPrepare(t, s, f, "all-rejected"))
	if err != nil {
		t.Fatal(err)
	}
	if code := result.ExitCodeFor(ExitPolicyStrict); code != 0 {
		t.Fatalf("strict exit %d", code)
	}
	encoded, err := EncodeResult(result)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"status":"no_candidates"`) {
		t.Fatalf("not no_candidates:\n%s", encoded)
	}
	earlier := []byte(strings.Replace(string(encoded), `"status":"no_candidates"`, `"status":"incomplete"`, 1))
	for name, value := range map[string][]byte{"current": encoded, "0.1.0-alpha.1": earlier} {
		if _, err := ParseCompletedResult(value); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	findings := []byte(strings.Replace(string(encoded), `"status":"no_candidates"`, `"status":"findings"`, 1))
	if _, err := ParseCompletedResult(findings); err == nil {
		t.Fatal("a findings status imported")
	}
}

// A codebase review's result is not importable yet: a change result that
// carries its fields is refused, so its findings cannot be relabelled.
func TestCompletedResultImportRefusesCodebaseFields(t *testing.T) {
	f := newRmModelFixture(t, rmModelFixtureOptions{verificationMode: "rejected"})
	s := rmSession(t, rmOptions(t, f, rmNewClock()))
	result, err := s.Run(context.Background(), rmPrepare(t, s, f, "codebase-fields"))
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := EncodeResult(result)
	if err != nil {
		t.Fatal(err)
	}
	with := func(change func(*resultWire)) []byte {
		var wire resultWire
		if err := json.Unmarshal(encoded, &wire); err != nil {
			t.Fatal(err)
		}
		change(&wire)
		value, err := json.Marshal(wire)
		if err != nil {
			t.Fatal(err)
		}
		return append(value, '\n')
	}
	if _, err := ParseCompletedResult(with(func(*resultWire) {})); err != nil {
		t.Fatalf("the unchanged result: %v", err)
	}
	for name, change := range map[string]func(*resultWire){
		"review_target": func(w *resultWire) {
			w.ReviewTarget = &reviewTargetResultWire{UnitID: "u1", Origin: FindingOriginExisting, Files: []reviewTargetResultFileWire{{Path: "a.go", StartLine: 1, EndLine: 1, Part: 1, Parts: 1}}}
		},
		"outside_target_candidates_omitted": func(w *resultWire) { w.OutsideTargetAnchorOmitted = 1 },
	} {
		if _, err := ParseCompletedResult(with(change)); err == nil {
			t.Fatalf("%s: imported", name)
		}
	}
}
