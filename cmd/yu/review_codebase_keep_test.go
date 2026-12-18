package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/georgejieh/da-yu/internal/fileauthority"
	"github.com/georgejieh/da-yu/internal/findingtrack"
	"github.com/georgejieh/da-yu/internal/reviewapp"
)

// codebaseKeysByPath runs a codebase review of checkout in JSON and returns
// the report and its findings by path.
func codebaseKeysByPath(t *testing.T, checkout string) (codebaseReview, map[string]codebaseFindingWire) {
	t.Helper()
	_, stdout, stderr := runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "1")
	result := codebaseTestResult(t, stdout)
	if initHas(stderr, "could not be used") || initHas(stderr, "could not be kept") {
		t.Fatalf("the review did not keep everything:\n%s", stderr)
	}
	byPath := map[string]codebaseFindingWire{}
	for _, finding := range result.Findings {
		byPath[finding.Path] = finding
	}
	return result, byPath
}

// codebaseTracked reads the tracked codebase findings of checkout by path.
func codebaseTracked(t *testing.T, checkout string) map[string]findingtrack.Tracked {
	t.Helper()
	tracked, err := readTrackedFindings(filepath.Join(reviewStateFolderFor(t, checkout), codebaseFindingsFileName))
	if err != nil {
		t.Fatal(err)
	}
	byPath := map[string]findingtrack.Tracked{}
	for _, value := range tracked {
		byPath[value.Path] = value
	}
	return byPath
}

// A codebase finding keeps its key from one review to the next. SARIF calls
// it new the first time, unchanged when its severity and title are the same,
// and updated when its severity changed.
func TestCodebaseFindingsKeepTheirKeys(t *testing.T) {
	checkout := codebaseUnitsCheckout(t)
	latestChangeSetup(t, checkout)
	transport := latestFixtureTransport(t)
	transport.otherFiles = true
	_, first := codebaseKeysByPath(t, checkout)
	if len(first) != 3 {
		t.Fatalf("findings %+v", first)
	}
	for path, finding := range first {
		if !reviewapp.ValidFindingKey(finding.Key) {
			t.Fatalf("%s: %+v", path, finding)
		}
	}
	for _, test := range []struct {
		severity, baseline string
	}{{"", baselineUnchanged}, {"medium", baselineUpdated}} {
		transport.verificationSeverity = test.severity
		_, stdout, _ := runReviewCommand(t, checkout, "--codebase", "--format", "sarif", "--max-cost", "1")
		var keys []string
		for _, finding := range first {
			keys = append(keys, finding.Key)
		}
		assertCodebaseSARIF(t, stdout, keys, test.baseline)
		_, again := codebaseKeysByPath(t, checkout)
		for path, finding := range first {
			if again[path].Key != finding.Key {
				t.Fatalf("%s: key %s, then %s", path, finding.Key, again[path].Key)
			}
		}
	}
	tracked := codebaseTracked(t, checkout)
	for path, finding := range first {
		if tracked[path].Key != finding.Key || tracked[path].State != findingtrack.StateOpen || tracked[path].Severity != "medium" {
			t.Fatalf("%s: tracked %+v", path, tracked[path])
		}
	}
	// A first review reports every finding new.
	if err := os.Remove(filepath.Join(reviewStateFolderFor(t, checkout), codebaseFindingsFileName)); err != nil {
		t.Fatal(err)
	}
	transport.verificationSeverity = ""
	_, stdout, _ := runReviewCommand(t, checkout, "--codebase", "--format", "sarif", "--max-cost", "1")
	if strings.Count(stdout, `"baselineState":"new"`) != 3 {
		t.Fatalf("a first review's SARIF:\n%s", stdout)
	}
}

// A finding the review did not report is closed only in a file of a unit
// whose every run finished: the finding of a.go, in the unit whose run
// failed, stays open.
func TestACodebaseFindingOfAnUnfinishedUnitStaysOpen(t *testing.T) {
	checkout := codebaseUnitsCheckout(t)
	latestChangeSetup(t, checkout)
	transport := latestFixtureTransport(t)
	transport.otherFiles = true
	_, first := codebaseKeysByPath(t, checkout)
	transport.generation, transport.targetInvalid = "empty", map[string]bool{"u2": true}
	if result, _ := codebaseKeysByPath(t, checkout); result.Complete || len(result.Findings) != 0 {
		t.Fatalf("second review %+v", result)
	}
	tracked := codebaseTracked(t, checkout)
	for path, want := range map[string]string{"a.go": findingtrack.StateOpen, ".da-yu/config.yaml": findingtrack.StateNotReported, "src/keep.go": findingtrack.StateNotReported} {
		if tracked[path].Key != first[path].Key || tracked[path].State != want {
			t.Fatalf("%s: tracked %+v, want %s", path, tracked[path], want)
		}
	}
}

// Past the store's bound the oldest closed findings go, and the report says
// how many.
func TestTheCodebaseReviewSaysWhatTheStorePushedOut(t *testing.T) {
	checkout := codebaseUnitsCheckout(t)
	latestChangeSetup(t, checkout)
	folder := reviewStateFolderFor(t, checkout)
	seed := func() {
		t.Helper()
		closed := make([]findingtrack.Tracked, 0, findingtrack.MaxFindings)
		for index := range findingtrack.MaxFindings {
			seen := findingtrack.Seen{At: spendingTestNow.Add(-time.Hour - time.Duration(index)*time.Second), Commit: strings.Repeat("1", 40)}
			closed = append(closed, findingtrack.Tracked{Key: fmt.Sprintf("F-%012x", index), State: findingtrack.StateNotReported, Severity: "high", Category: "correctness", Title: "An older finding",
				Path: "old.go", Side: findingtrack.SideHead, StartLine: 1, EndLine: 1, FirstSeen: seen, LastSeen: seen})
		}
		encoded, err := findingtrack.Encode(closed, spendingTestNow)
		if err == nil {
			err = fileauthority.MkdirAllPrivate(folder)
		}
		if err == nil {
			err = fileauthority.ReplaceProtectedFile(t.Context(), filepath.Join(folder, codebaseFindingsFileName), encoded, findingtrack.MaxBytes, nil)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	seed()
	transport := latestFixtureTransport(t)
	transport.otherFiles = true
	if _, stdout, stderr := runReviewCommand(t, checkout, "--codebase", "--max-cost", "1"); !strings.Contains(stdout, "\ntracking: 3 older tracked findings, closed ones first, no longer kept: at most 2000 are tracked\n") {
		t.Fatalf("text:\n%s\n%s", stdout, stderr)
	}
	seed()
	result, byPath := codebaseKeysByPath(t, checkout)
	tracked, err := readTrackedFindings(filepath.Join(folder, codebaseFindingsFileName))
	if err != nil || result.TrackedDropped != 3 || len(tracked) != findingtrack.MaxFindings || !slices.ContainsFunc(tracked, func(value findingtrack.Tracked) bool { return value.Key == byPath["a.go"].Key }) {
		t.Fatalf("dropped %d, %d tracked, %v", result.TrackedDropped, len(tracked), err)
	}
}

// A branch review after a codebase review, and a codebase review after a
// branch review, leave the other's tracked findings as they were.
func TestCodebaseAndChangeFindingsAreTrackedApart(t *testing.T) {
	checkout := latestChangeCheckout(t)
	latestChangeSetup(t, checkout)
	transport := latestFixtureTransport(t)
	folder := reviewStateFolderFor(t, checkout)
	read := func(name string) []byte {
		t.Helper()
		content, err := readProtectedFile(filepath.Join(folder, name), findingtrack.MaxBytes)
		if err != nil {
			t.Fatal(err)
		}
		return content
	}
	if code, stdout, stderr := runReviewCommand(t, checkout); code != 4 || findingKeyLine.FindStringSubmatch(stdout) == nil {
		t.Fatalf("branch review: exit=%d\n%s\n%s", code, stdout, stderr)
	}
	change := read(findingsFileName)
	// Each review is kept a minute after the one before, under a record ID
	// of its own.
	previous := spendingNow
	t.Cleanup(func() { spendingNow = previous })
	later := func(minutes int) {
		spendingNow = func() time.Time { return spendingTestNow.Add(time.Duration(minutes) * time.Minute) }
	}
	later(1)
	transport.otherFiles = true
	if code, stdout, stderr := runReviewCommand(t, checkout, "--codebase", "--max-cost", "1"); code != 4 || findingKeyLine.FindStringSubmatch(stdout) == nil {
		t.Fatalf("codebase review: exit=%d\n%s\n%s", code, stdout, stderr)
	}
	if !bytes.Equal(read(findingsFileName), change) {
		t.Fatal("the codebase review changed the change review's tracked findings")
	}
	codebase := read(codebaseFindingsFileName)
	later(2)
	transport.otherFiles = false
	if code, stdout, stderr := runReviewCommand(t, checkout, "--branch"); code != 4 {
		t.Fatalf("branch review again: exit=%d\n%s\n%s", code, stdout, stderr)
	}
	if !bytes.Equal(read(codebaseFindingsFileName), codebase) {
		t.Fatal("the branch review changed the codebase review's tracked findings")
	}
	if code, stdout, _ := runStateCommand(t, checkout); code != 0 || !strings.Contains(stdout, "\nTracked findings: 1 open,") || !strings.Contains(stdout, "\nCodebase findings: ") {
		t.Fatalf("yu state: exit=%d\n%s", code, stdout)
	}
}

// A codebase review is kept in the review history as one record of kind
// codebase, with no base; yu brief prints it, and a discussion of its
// findings is refused before anything is sent.
func TestACodebaseReviewIsKeptInTheHistory(t *testing.T) {
	checkout := codebaseUnitsCheckout(t)
	dir := latestChangeSetup(t, checkout)
	transport := latestFixtureTransport(t)
	transport.otherFiles = true
	result, _ := codebaseKeysByPath(t, checkout)
	records := readReviewHistory(dir)
	if len(records) != 1 {
		t.Fatalf("history %+v", records)
	}
	kept := records[0].Review
	scope := reviewapp.CodebaseScope{Path: ".", Units: 3, UnitsFinished: 3, Files: result.Coverage.Files, PlannedFiles: result.Coverage.PlannedFiles}
	if kept.Kind != reviewKindCodebase || kept.Base != "" || kept.Head != result.HeadDigest || !kept.Finished || kept.Status != "findings" || kept.Codebase == nil || *kept.Codebase != scope || len(kept.Findings) != len(result.Findings) {
		t.Fatalf("kept %+v", kept)
	}
	for i, finding := range kept.Findings {
		if finding.Key != result.Findings[i].Key || finding.Rank != i+1 || len(finding.Finders) != 0 {
			t.Fatalf("finding %d: %+v", i, finding)
		}
	}
	fakeBriefMasker(t)
	if code, stdout, stderr := runBriefCommand(t, checkout); code != 0 || !strings.Contains(stdout, " reviewed as existing code.\n") {
		t.Fatalf("yu brief: exit=%d\n%s\n%s", code, stdout, stderr)
	}
	sent := len(transport.requests)
	answer := discussFinding(t.Context(), checkout, dir, reviewapp.DiscussionRequest{RecordID: records[0].ID, Finding: kept.Findings[0].Identity, Message: "Is this reachable?"}, io.Discard)
	if answer.Code != 3 || !strings.Contains(answer.Problem, "is a codebase review, whose findings cannot be discussed yet. Nothing was sent.") || len(transport.requests) != sent {
		t.Fatalf("discussion %+v", answer)
	}
}

// A record too large for the history keeps the top-ranked findings that
// fit, and counts the rest.
func TestACodebaseRecordKeepsTheTopFindingsThatFit(t *testing.T) {
	review := &reviewapp.Review{Status: "findings", CI: "blocked", Finished: true, Head: strings.Repeat("ab", 20), Kind: reviewKindCodebase, Findings: []reviewapp.Finding{},
		Codebase: &reviewapp.CodebaseScope{Path: ".", Units: 40, UnitsFinished: 40}}
	for rank := 1; rank <= 40; rank++ {
		review.Findings = append(review.Findings, reviewapp.Finding{Rank: rank, Identity: fmt.Sprintf("%064x", rank), Severity: "high", Title: "Finding", Claim: strings.Repeat("x", 200<<10), Path: "a.go", Side: findingtrack.SideHead, StartLine: 1, EndLine: 1})
	}
	fitCodebaseRecord(review)
	kept := len(review.Findings)
	if kept == 0 || kept >= 40 || review.Codebase.FindingsNotKept != 40-kept || review.Findings[kept-1].Rank != kept {
		t.Fatalf("kept %d, not kept %d", kept, review.Codebase.FindingsNotKept)
	}
	at := spendingNow().UTC().Truncate(time.Second)
	if encoded, err := encodeReviewRecord(reviewRecordID(at, review.Head), at, *review); err != nil || len(encoded) > maxReviewRecordBytes {
		t.Fatalf("%d bytes, %v", len(encoded), err)
	}
	dir := t.TempDir()
	if _, err := recordReviewHistory(t.Context(), dir, review); err != nil {
		t.Fatal(err)
	}
	if records := readReviewHistory(dir); len(records) != 1 || len(records[0].Review.Findings) != kept || records[0].Review.Codebase.FindingsNotKept != 40-kept {
		t.Fatalf("history %+v", records)
	}
}

// --since-last starts from the last branch review, never from a codebase
// review: after a codebase review it still starts from the branch review,
// and with only a codebase review it has none to start from.
func TestSinceLastNeverStartsFromACodebaseReview(t *testing.T) {
	f := sinceLastCheckout(t)
	commitFiles(t, f.checkout, map[string]string{"b.go": "package p\nfunc Other() int { return 1 }\n"})
	f.transport.otherFiles = true
	if code, stdout, stderr := runReviewCommand(t, f.checkout, "--codebase", "--format", "json", "--max-cost", "1"); code != 4 {
		t.Fatalf("codebase review: exit=%d\n%s\n%s", code, stdout, stderr)
	}
	if branches := branchReviewsOf(t, f.checkout); len(branches) != 1 || branches[0].Head != f.head {
		t.Fatalf("branches %+v", branches)
	}
	f.transport.generation = "empty"
	if code, stdout, stderr := runReviewCommand(t, f.checkout, "--since-last"); code != 4 || !sinceLastStarted(stderr, f.head, "1 commit", 1) {
		t.Fatalf("--since-last: exit=%d\n%s\n%s", code, stdout, stderr)
	}

	checkout := latestChangeCheckout(t)
	latestChangeSetup(t, checkout)
	latestFixtureTransport(t).otherFiles = true
	if code, stdout, stderr := runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "1"); code != 4 {
		t.Fatalf("codebase review: exit=%d\n%s\n%s", code, stdout, stderr)
	}
	if code, _, stderr := runReviewCommand(t, checkout, "--since-last"); code != 3 || !initHas(stderr, "--since-last cannot run: no finished review of review is recorded") {
		t.Fatalf("--since-last: exit=%d\n%s", code, stderr)
	}
	// The automatic choice of a front end never picks a codebase review.
	choice := appReviewChoice(t.Context(), checkout)
	if choice.Auto != reviewKindBranch || slices.ContainsFunc(choice.Kinds, func(kind reviewapp.KindChoice) bool { return kind.Kind == reviewKindCodebase }) {
		t.Fatalf("choice %+v", choice)
	}
}
