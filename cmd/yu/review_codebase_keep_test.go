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

// codebaseKeysByPath runs a codebase review of checkout in JSON, sending
// every run, and returns the report and its findings by path.
func codebaseKeysByPath(t *testing.T, checkout string) (codebaseReview, map[string]codebaseFindingWire) {
	t.Helper()
	_, stdout, stderr := runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "1", "--no-reuse")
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
		_, stdout, _ := runReviewCommand(t, checkout, "--codebase", "--format", "sarif", "--max-cost", "1", "--no-reuse")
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
// codebase, with no base; yu brief prints it, and its findings can be
// discussed.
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
	if kept.Kind != reviewKindCodebase || kept.Base != "" || kept.Head != result.HeadDigest || !kept.Finished || kept.Status != "findings" || kept.Codebase == nil || len(kept.Findings) != len(result.Findings) {
		t.Fatalf("kept %+v", kept)
	}
	if scope := kept.Codebase; scope.Path != "." || scope.Units != 3 || scope.UnitsFinished != 3 || scope.Files != result.Coverage.Files || scope.PlannedFiles != result.Coverage.PlannedFiles || scope.FindingsNotKept != 0 || scope.UnitsLeftOut != 0 || scope.Stop != "" {
		t.Fatalf("kept scope %+v", scope)
	}
	for i, finding := range kept.Findings {
		if finding.Key != result.Findings[i].Key || finding.Rank != i+1 || len(finding.Finders) != 1 {
			t.Fatalf("finding %d: %+v", i, finding)
		}
	}
	fakeBriefMasker(t)
	if code, stdout, stderr := runBriefCommand(t, checkout); code != 0 || !strings.Contains(stdout, " reviewed as existing code.\n") {
		t.Fatalf("yu brief: exit=%d\n%s\n%s", code, stdout, stderr)
	}
	sent := len(transport.requests)
	answer := discussFinding(t.Context(), checkout, dir, reviewapp.DiscussionRequest{RecordID: records[0].ID, Finding: kept.Findings[0].Identity, Message: "Is this reachable?"}, io.Discard)
	if answer.Code != 0 || answer.Turn == nil || len(transport.requests) != sent+1 {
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

// A codebase finding you ignore is reported as ignored by the next codebase
// review, in every format as a change review reports one, never blocks, and
// is left out of the brief and marked in the history; reopened, it blocks
// again. Ignoring a codebase finding leaves findings.json as it was, and
// ignoring a change review's finding leaves codebase-findings.json as it was.
func TestAnIgnoredCodebaseFindingNeverBlocks(t *testing.T) {
	checkout := latestChangeCheckout(t)
	dir := latestChangeSetup(t, checkout)
	transport := latestFixtureTransport(t)
	fakeBriefMasker(t)
	folder := reviewStateFolderFor(t, checkout)
	code, stdout, stderr := runReviewCommand(t, checkout)
	change := findingKeyLine.FindStringSubmatch(stdout)
	if code != 4 || change == nil {
		t.Fatalf("branch review: exit=%d\n%s\n%s", code, stdout, stderr)
	}
	// Each review is kept a minute after the one before, under a record ID of
	// its own.
	previous := spendingNow
	t.Cleanup(func() { spendingNow = previous })
	minutes := 0
	reviewCodebase := func(args ...string) (int, string, string) {
		t.Helper()
		minutes++
		spendingNow = func() time.Time { return spendingTestNow.Add(time.Duration(minutes) * time.Minute) }
		return runReviewCommand(t, checkout, append([]string{"--codebase", "--max-cost", "1"}, args...)...)
	}
	transport.otherFiles = true
	code, stdout, stderr = reviewCodebase("--format", "json")
	first := codebaseTestResult(t, stdout)
	if code != 4 || len(first.Findings) != 1 || first.Ignored != nil {
		t.Fatalf("codebase review: exit=%d\n%s\n%s", code, stdout, stderr)
	}
	key := first.Findings[0].Key

	changeFile := stateFileBytes(t, folder, findingsFileName)
	if code, stdout, stderr := runFindingsCommand(t, checkout, "ignore", key, "--reason", "test fixture"); code != 0 || !strings.Contains(stdout, "Ignored "+key) {
		t.Fatalf("ignore: exit=%d\n%s%s", code, stdout, stderr)
	}
	if !bytes.Equal(stateFileBytes(t, folder, findingsFileName), changeFile) {
		t.Fatal("ignoring a codebase finding changed findings.json")
	}
	if code, stdout, _ := runFindingsCommand(t, checkout); code != 0 || !strings.Contains(stdout, "Open:\n  "+change[1]+"  ") || !strings.Contains(stdout, "\nCodebase findings, ignored by you:\n  "+key+"  ") || !strings.Contains(stdout, " at high: test fixture\n") {
		t.Fatalf("list: exit=%d\n%s", code, stdout)
	}

	for policy, want := range map[string]int{"default": 3, "findings": 0, "strict": 0, "always-zero": 0} {
		code, stdout, stderr := reviewCodebase("--exit-code-policy", policy)
		if code != want || strings.Contains(stdout, "\nkey: "+key+"\n") || !strings.Contains(stdout, "\nci: inconclusive\n") || !strings.Contains(stdout, "\nconfirmed findings (ranked): 0\n") || !strings.Contains(stdout, "\nignored by you: 1 (add --all to list them; they never block CI)\n") {
			t.Fatalf("text, %s: exit=%d, want %d\nstdout:\n%s\nstderr:\n%s", policy, code, want, stdout, stderr)
		}
	}
	if code, stdout, _ := reviewCodebase("--all"); code != 3 || !strings.Contains(stdout, "\nignored by you: 1\nfinding: ") || !strings.Contains(stdout, "\nkey: "+key+"\n") || !strings.Contains(stdout, "\nignore reason: test fixture\n") {
		t.Fatalf("text --all: exit=%d\n%s", code, stdout)
	}
	if code, stdout, _ := reviewCodebase("--format", "markdown"); code != 3 || strings.Contains(stdout, key) || !strings.Contains(stdout, "\n### Confirmed findings\n\nNone listed.\n") || !strings.Contains(stdout, "\n_Ignored by you: 1 ") {
		t.Fatalf("Markdown: exit=%d\n%s", code, stdout)
	}
	if code, stdout, _ := reviewCodebase("--format", "markdown", "--all"); code != 3 || !strings.Contains(stdout, "\n### Ignored by you\n\nThey match findings you ignored; they never block CI.\n\n") || !strings.Contains(stdout, "   Ignored: test fixture\n") {
		t.Fatalf("Markdown --all: exit=%d\n%s", code, stdout)
	}
	code, stdout, _ = reviewCodebase("--format", "json")
	result := codebaseTestResult(t, stdout)
	if code != 3 || result.CI != "inconclusive" || result.Ignored == nil || result.Ignored.Count != 1 || result.Ignored.Findings[0].Key != key || result.Ignored.Findings[0].Reason != "test fixture" ||
		len(result.Findings) != 1 || !result.Findings[0].Ignored || result.Findings[0].IgnoreReason != "test fixture" || !strings.Contains(stdout, `"ignored_findings":{"count":1,`) {
		t.Fatalf("JSON: exit=%d\n%s", code, stdout)
	}
	if code, stdout, _ := reviewCodebase("--format", "sarif"); code != 3 || !strings.Contains(stdout, `"suppressions":[{"kind":"external","justification":"test fixture"}]`) {
		t.Fatalf("SARIF: exit=%d\n%s", code, stdout)
	}
	if code, stdout, _ := reviewCodebase("--format", "brief"); code != 3 || strings.Contains(stdout, key) || !strings.Contains(stdout, "\n1 finding you ignored is left out; `yu findings` lists it.\n") {
		t.Fatalf("brief: exit=%d\n%s", code, stdout)
	}
	records := readReviewHistory(dir)
	if len(records) == 0 {
		t.Fatal("no history")
	}
	kept := records[0].Review
	if kept.Kind != reviewKindCodebase || kept.CI != "inconclusive" || len(kept.Findings) != 1 || kept.Findings[0].Key != key || !kept.Findings[0].Ignored || kept.Findings[0].IgnoreReason != "test fixture" {
		t.Fatalf("the history keeps %+v", kept)
	}
	if code, stdout, _ := runBriefCommand(t, checkout); code != 0 || strings.Contains(stdout, key) || !strings.Contains(stdout, "\n1 finding you ignored is left out; `yu findings` lists it.\n") {
		t.Fatalf("yu brief: exit=%d\n%s", code, stdout)
	}
	if code, stdout, _ := runBriefCommand(t, checkout, "--finding", key); code != 0 || !strings.Contains(stdout, key) || !strings.Contains(stdout, "You ignored this finding") {
		t.Fatalf("yu brief --finding: exit=%d\n%s", code, stdout)
	}

	if code, stdout, stderr := runFindingsCommand(t, checkout, "reopen", key); code != 0 || !strings.Contains(stdout, "Reopened "+key) {
		t.Fatalf("reopen: exit=%d\n%s%s", code, stdout, stderr)
	}
	if !bytes.Equal(stateFileBytes(t, folder, findingsFileName), changeFile) {
		t.Fatal("reopening a codebase finding changed findings.json")
	}
	if code, stdout, stderr := reviewCodebase(); code != 4 || !strings.Contains(stdout, "\nkey: "+key+"\n") || strings.Contains(stdout, "gnored by you") {
		t.Fatalf("after the reopen: exit=%d\n%s\n%s", code, stdout, stderr)
	}

	codebaseFile := stateFileBytes(t, folder, codebaseFindingsFileName)
	if code, stdout, stderr := runFindingsCommand(t, checkout, "ignore", change[1], "--reason", "test fixture"); code != 0 || !strings.Contains(stdout, "Ignored "+change[1]) {
		t.Fatalf("ignore the change finding: exit=%d\n%s%s", code, stdout, stderr)
	}
	if !bytes.Equal(stateFileBytes(t, folder, codebaseFindingsFileName), codebaseFile) {
		t.Fatal("ignoring a change review's finding changed codebase-findings.json")
	}
}
