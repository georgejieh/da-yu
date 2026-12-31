package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/georgejieh/da-yu/internal/fileauthority"
	"github.com/georgejieh/da-yu/internal/filelock"
	"github.com/georgejieh/da-yu/internal/findingtrack"
	"github.com/georgejieh/da-yu/internal/gateway"
	"github.com/georgejieh/da-yu/internal/learning"
	"github.com/georgejieh/da-yu/internal/review"
	"github.com/georgejieh/da-yu/internal/secretscan"
	"github.com/georgejieh/da-yu/localreview"
	"github.com/georgejieh/da-yu/repoarch"
	"github.com/georgejieh/da-yu/repoindex"
	"github.com/georgejieh/da-yu/reviewcontext"
	"github.com/georgejieh/da-yu/spending"
	"github.com/georgejieh/da-yu/syntaxanalysis"
)

// codebaseManyUnitsCheckout is latestChangeCheckout with one more module for
// each of modules, which makes modules+1 units.
func codebaseManyUnitsCheckout(t *testing.T, modules int) string {
	t.Helper()
	checkout := latestChangeCheckout(t)
	files := map[string]string{}
	for i := range modules {
		name := fmt.Sprintf("p%02d", i)
		files[name+"/keep.go"] = "package " + name + "\nconst Keep = 1\n"
	}
	commitFiles(t, checkout, files)
	return checkout
}

// codebaseTestRunPath is the path of the one run folder of dir.
func codebaseTestRunPath(t *testing.T, dir string) string {
	t.Helper()
	folders := codebaseRunFolders(t, dir)
	if len(folders) != 1 {
		t.Fatalf("run folders %v", folders)
	}
	return filepath.Join(dir, codebaseRunsFolder, folders[0])
}

// codebaseSmallestCap is the smallest --max-cost that lets the first run of
// a codebase review of checkout start.
func codebaseSmallestCap(t *testing.T, checkout string) uint64 {
	t.Helper()
	latestFixtureTransport(t)
	_, _, stderr := runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "0.01")
	match := regexp.MustCompile(`give --max-cost (\d+\.\d\d) or more`).FindStringSubmatch(strings.Join(strings.Fields(stderr), " "))
	if match == nil {
		t.Fatalf("no refusal before the first run:\n%s", stderr)
	}
	micro, err := spending.ParseUSD(match[1])
	if err != nil {
		t.Fatal(err)
	}
	return micro
}

// While a codebase review of a setup runs, another is refused before it
// reads or changes what the first keeps, also with --fresh and with another
// configuration. The review holds the lock while its runs go and releases
// it when it ends.
func TestOneCodebaseReviewOfASetupRunsAtATime(t *testing.T) {
	checkout, dir, _ := codebaseStoppedAfterOneUnit(t)
	lockPath := filepath.Join(dir, codebaseRunsLockName)
	lock, err := filelock.Acquire(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	before := codebaseTestSpend(t, dir)
	for _, extra := range [][]string{nil, {"--fresh"}, {"--note", "Another note."}} {
		transport := latestFixtureTransport(t)
		code, stdout, stderr := runReviewCommand(t, checkout, append([]string{"--codebase", "--format", "json", "--max-cost", "5"}, extra...)...)
		if code != 2 || stdout != "" || len(transport.requests) != 0 || !initHas(stderr, "Another codebase review with this setup is running. Nothing was sent.") {
			t.Fatalf("%v: exit=%d requests=%v\n%s\n%s", extra, code, transport.requests, stdout, stderr)
		}
	}
	if after := codebaseTestSpend(t, dir); len(after.Finished) != len(before.Finished) || after.Finished[0] != before.Finished[0] {
		t.Fatalf("spend %+v, then %+v", before, after)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	transport := latestFixtureTransport(t)
	transport.otherFiles, transport.promptTokens = true, 30_000
	transport.targetHook = func(context.Context, string) {
		if held, err := filelock.Acquire(lockPath); !errors.Is(err, filelock.ErrLocked) {
			t.Errorf("the review does not hold the lock: %v", err)
			_ = held.Close()
		}
	}
	_, stdout, _ := runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "5")
	if result := codebaseTestResult(t, stdout); result.Stop != nil {
		t.Fatalf("stopped: %+v", result.Stop)
	}
	if lock, err = filelock.Acquire(lockPath); err != nil {
		t.Fatalf("the lock was not released: %v", err)
	}
	_ = lock.Close()
}

// --fresh drops the stopped review only once the new one may start.
func TestFreshKeepsTheStoppedReviewUntilConsent(t *testing.T) {
	checkout, dir, _ := codebaseStoppedAfterOneUnit(t)
	codebaseConsentTerminal(t, "n\n")
	transport := latestFixtureTransport(t)
	code, _, stderr := runReviewCommand(t, checkout, "--codebase", "--format", "json", "--fresh")
	if code != 2 || len(transport.requests) != 0 || !initHas(stderr, "Start?") || initHas(stderr, "Stopped after") {
		t.Fatalf("exit=%d\n%s", code, stderr)
	}
	if spend := codebaseTestSpend(t, dir); len(spend.Finished) != 1 {
		t.Fatalf("spend %+v", spend)
	}
}

// The cap given when a stopped review continues is the one kept: the next
// continue without --max-cost names it in the estimate and the question.
func TestAContinuedReviewKeepsTheCapAcceptedLast(t *testing.T) {
	checkout, dir, _ := codebaseStoppedAfterOneUnit(t)
	transport := latestFixtureTransport(t)
	code, _, stderr := runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "0.02")
	if code != 2 || len(transport.requests) != 0 || !initHas(stderr, "Stopped at the cost cap after 1 of 3 units") {
		t.Fatalf("exit=%d\n%s", code, stderr)
	}
	var run codebaseRunRecord
	if err := readCodebaseRecord(filepath.Join(codebaseTestRunPath(t, dir), "run.json"), &run); err != nil || run.Cap != 20_000 || !run.CapGiven {
		t.Fatalf("run.json %+v: %v", run, err)
	}
	codebaseConsentTerminal(t, "\n")
	code, _, stderr = runReviewCommand(t, checkout, "--codebase", "--format", "json")
	if code != 2 || len(transport.requests) != 0 || !initHas(stderr, "Stops before spending could pass $0.02 (--max-cost).") || !initHas(stderr, "Continue under the cost cap of $0.02? (Y/n):") {
		t.Fatalf("exit=%d\n%s", code, stderr)
	}
}

// A stopped review whose plan changed or whose files cannot be read is
// refused with what it spent when that is known, never started over; --fresh
// starts over.
func TestAStoppedReviewThatCannotBeContinuedIsRefused(t *testing.T) {
	checkout, dir, store := codebaseStoppedAfterOneUnit(t)
	path := codebaseTestRunPath(t, dir)
	spent := spending.FormatUSD(codebaseLedgerSum(t, store)) + " spent"
	kept := map[string][]byte{}
	for _, name := range []string{"run.json", "spend.json"} {
		content, err := readProtectedFile(filepath.Join(path, name), fileauthority.MaxProtectedWriteBytes)
		if err != nil {
			t.Fatal(err)
		}
		kept[name] = content
	}
	write := func(name string, content []byte) {
		t.Helper()
		if err := fileauthority.ReplaceProtectedFile(t.Context(), filepath.Join(path, name), content, fileauthority.MaxProtectedWriteBytes, nil); err != nil {
			t.Fatal(err)
		}
	}
	plan := regexp.MustCompile(`"plan_digest":"[^"]*"`).ReplaceAll(kept["run.json"], []byte(`"plan_digest":"`+strings.Repeat("0", 64)+`"`))
	for _, test := range []struct {
		name, file string
		content    []byte
		want       string
	}{
		{"changed plan", "run.json", plan, spent},
		{"unreadable run", "run.json", []byte("{"), spent},
		{"missing run", "run.json", nil, spent},
		{"unreadable spend", "spend.json", []byte("{"), "what it spent is not known"},
		{"missing spend", "spend.json", nil, "what it spent is not known"},
	} {
		for name, content := range kept {
			write(name, content)
		}
		if test.content != nil {
			write(test.file, test.content)
		} else if err := os.Remove(filepath.Join(path, test.file)); err != nil {
			t.Fatal(err)
		}
		transport := latestFixtureTransport(t)
		code, stdout, stderr := runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "5")
		if code != 2 || stdout != "" || len(transport.requests) != 0 || !initHas(stderr, "cannot be continued") || !initHas(stderr, test.want) || !initHas(stderr, "Add --fresh to start over.") {
			t.Fatalf("%s: exit=%d requests=%v\n%s\n%s", test.name, code, transport.requests, stdout, stderr)
		}
	}
	transport := latestFixtureTransport(t)
	transport.otherFiles, transport.promptTokens = true, 30_000
	_, stdout, stderr := runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "5", "--fresh")
	if result := codebaseTestResult(t, stdout); result.Stop != nil || result.RunsReused != 1 || len(codebaseRunFolders(t, dir)) != 0 {
		t.Fatalf("--fresh:\n%s\n%s", stdout, stderr)
	}
}

// A review stopped more than seven days ago is not continued.
func TestAnOldStoppedReviewIsNotContinued(t *testing.T) {
	checkout, dir, _ := codebaseStoppedAfterOneUnit(t)
	at := spendingNow().Add(-codebaseRunsKept - time.Hour)
	if err := os.Chtimes(codebaseTestRunPath(t, dir), at, at); err != nil {
		t.Fatal(err)
	}
	transport := latestFixtureTransport(t)
	transport.otherFiles = true
	_, stdout, stderr := runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "5")
	if result := codebaseTestResult(t, stdout); result.Stop != nil || initHas(stderr, "Continuing") {
		t.Fatalf("continued:\n%s\n%s", stdout, stderr)
	}
}

// A review whose run folder cannot be written sends nothing.
func TestACodebaseReviewWithoutARunFolderSendsNothing(t *testing.T) {
	checkout := codebaseUnitsCheckout(t)
	dir := latestChangeSetup(t, checkout)
	if err := os.WriteFile(filepath.Join(dir, codebaseRunsFolder), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	transport := latestFixtureTransport(t)
	code, stdout, stderr := runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "1")
	if code == 0 || stdout != "" || len(transport.requests) != 0 || !initHas(stderr, "Nothing was sent.") {
		t.Fatalf("exit=%d requests=%v\n%s\n%s", code, transport.requests, stdout, stderr)
	}
}

// When the end of a run cannot be written to spend.json, no other run
// starts, the review says why and keeps its run folder.
func TestACodebaseReviewStopsWhenARunsEndIsNotRecorded(t *testing.T) {
	checkout := codebaseUnitsCheckout(t)
	dir := latestChangeSetup(t, checkout)
	transport := latestFixtureTransport(t)
	transport.otherFiles = true
	transport.targetHook = func(context.Context, string) {
		// A folder with an entry where the file belongs cannot be replaced.
		path := filepath.Join(codebaseTestRunPath(t, dir), "spend.json")
		if err := errors.Join(os.Remove(path), os.MkdirAll(filepath.Join(path, "entry"), 0o700)); err != nil {
			t.Error(err)
		}
	}
	_, stdout, stderr := runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "1")
	result := codebaseTestResult(t, stdout)
	sent := slices.Compact(codebaseTestUnitsSent(t, transport))
	if result.Stop == nil || result.Stop.Reason != codebaseStopUnrecorded || !slices.Equal(sent, []string{"u1"}) || !initHas(stderr, "how the general review of u1 ended could not be written to the review's run folder") || len(codebaseRunFolders(t, dir)) != 1 {
		t.Fatalf("units sent %v\n%s\n%s", sent, stdout, stderr)
	}
}

// A run folder keeps the reservation of a run whose end it could not write,
// counts a run that ended as interrupted at all it held whatever the ledger
// says, and records a reused run once for a unit and member.
func TestARunFolderRecordsHowRunsEnded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "runs", "run")
	if err := fileauthority.MkdirAllPrivate(filepath.Dir(path)); err != nil {
		t.Fatal(err)
	}
	folder, err := openCodebaseRunFolder(t.Context(), path, codebaseRunRecord{}, codebaseSpendRecord{})
	if err != nil {
		t.Fatal(err)
	}
	reserve := func(id string) {
		t.Helper()
		if err := folder.reserve(t.Context(), id, "u1", "general", 100); err != nil {
			t.Fatal(err)
		}
	}
	reserve("local-1")
	spendPath := filepath.Join(path, "spend.json")
	if err := errors.Join(os.Remove(spendPath), os.MkdirAll(filepath.Join(spendPath, "entry"), 0o700)); err != nil {
		t.Fatal(err)
	}
	if err := folder.finish(t.Context(), codebaseFinishedWire{RunID: "local-1", Kind: codebaseRunSucceeded, SpentMicroUSD: 1}); err == nil {
		t.Fatal("a failed write was not reported")
	}
	if len(folder.spend.Reservations) != 1 || len(folder.spend.Finished) != 0 {
		t.Fatalf("spend %+v", folder.spend)
	}
	if err := os.RemoveAll(spendPath); err != nil {
		t.Fatal(err)
	}
	if err := folder.finish(t.Context(), codebaseFinishedWire{RunID: "local-1", Kind: codebaseRunInterrupted, SpentMicroUSD: 100}); err != nil {
		t.Fatal(err)
	}
	if _, spent, known := resolveInterrupted(folder.spend, nil); spent != 100 || known {
		t.Fatalf("spent %d, known %v", spent, known)
	}
	for _, id := range []string{"local-2", "local-3"} {
		reserve(id)
		if err := folder.finish(t.Context(), codebaseFinishedWire{RunID: id, Kind: codebaseRunReused, UsageKnown: true, Stored: true}); err != nil {
			t.Fatal(err)
		}
	}
	if len(folder.spend.Finished) != 2 || len(folder.spend.Reservations) != 0 || codebaseUnitsDone(folder.spend, []string{"u1"}, []string{"general"}) != 1 {
		t.Fatalf("spend %+v", folder.spend)
	}
}

// undrainedScan is a scan session that cannot be closed.
type undrainedScan struct{}

func (undrainedScan) Sanitize(context.Context, [][]byte) secretscan.Projection {
	return secretscan.Projection{}
}
func (undrainedScan) HelperSHA256() string { return strings.Repeat("7", 64) }
func (undrainedScan) Scan(context.Context, [][]byte) (secretscan.ScanResult, error) {
	return secretscan.ScanResult{}, errors.New("no scan")
}
func (undrainedScan) Close() error { return errors.New("the helper did not exit") }

// A run whose session did not close is recorded as interrupted at all it
// held, though the ledger recorded less, and the stopped review counts that
// when it continues.
func TestAnUndrainedRunCountsAtAllItHeld(t *testing.T) {
	checkout := codebaseUnitsCheckout(t)
	dir, store := codebasePricedSetup(t, checkout)
	generation, scanner := localReviewGenerationSanitizer, localReviewScanner
	t.Cleanup(func() { localReviewGenerationSanitizer, localReviewScanner = generation, scanner })
	localReviewGenerationSanitizer = nil
	localReviewScanner = func(context.Context, io.Writer) (secretscan.ReviewSessionOpener, error) {
		localReviewGenerationSanitizer = generation
		return func(context.Context) (secretscan.ReviewSession, error) { return undrainedScan{}, nil }, nil
	}
	transport := latestFixtureTransport(t)
	transport.otherFiles = true
	_, stdout, stderr := runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "5")
	result := codebaseTestResult(t, stdout)
	if result.Stop == nil || result.Stop.Reason != codebaseStopUndrained {
		t.Fatalf("the session closed:\n%s\n%s", stdout, stderr)
	}
	held := result.Units[0].Members[0].ReservedMicroUSD
	spend := codebaseTestSpend(t, dir)
	if len(spend.Reservations) != 0 || len(spend.Finished) != 1 || spend.Finished[0].RunID == "" {
		t.Fatalf("spend %+v", spend)
	}
	want := codebaseFinishedWire{RunID: spend.Finished[0].RunID, Unit: "u1", Member: "general", Kind: codebaseRunInterrupted, SpentMicroUSD: held}
	if spend.Finished[0] != want || codebaseLedgerSum(t, store) >= held {
		t.Fatalf("finished %+v, held %d, ledger %d", spend.Finished[0], held, codebaseLedgerSum(t, store))
	}
	transport = latestFixtureTransport(t)
	transport.otherFiles = true
	_, stdout, stderr = runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "5")
	if result := codebaseTestResult(t, stdout); result.Stop != nil || result.SpentMicroUSD < held || !initHas(stderr, "Stopped after 0 of 3 units (up to "+spending.FormatUSD(held)+" spent).") {
		t.Fatalf("held %d\n%s\n%s", held, stdout, stderr)
	}
}

// Only a session that does not close is reported as not closed.
func TestCloseMemberReportsASessionThatDoesNotClose(t *testing.T) {
	for _, closeErr := range []error{nil, errors.New("close failed")} {
		reported := 0
		member := localModelReviewMember{open: &openMemberSession{close: func() error { return closeErr }, recorded: true}}
		closeMember(localModelReviewInputs{notClosed: func() { reported++ }}, &member)
		if member.closeFailed != (closeErr != nil) || reported != map[bool]int{true: 1}[closeErr != nil] {
			t.Errorf("close error %v: reported %d times, failed %v", closeErr, reported, member.closeFailed)
		}
	}
}

// A result that cannot be stored is said once in the report and once on the
// terminal, and spend.json does not say it is stored.
func TestAResultThatCannotBeStoredIsReported(t *testing.T) {
	checkout := codebaseUnitsCheckout(t)
	dir := latestChangeSetup(t, checkout)
	if err := errors.Join(fileauthority.MkdirAllPrivate(filepath.Join(dir, summaryFolder)), os.WriteFile(filepath.Join(dir, summaryFolder, codebaseUnitsFolder), nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	transport := latestFixtureTransport(t)
	transport.otherFiles = true
	transport.targetHook = func(_ context.Context, unit string) {
		if unit != "u2" {
			return
		}
		if spend := codebaseTestSpend(t, dir); len(spend.Finished) != 1 || spend.Finished[0].Stored || codebaseUnitsDone(spend, []string{"u1"}, []string{"general"}) != 0 {
			t.Errorf("spend %+v", spend)
		}
	}
	_, text, stderr := runReviewCommand(t, checkout, "--codebase", "--max-cost", "1")
	const line = "3 run results could not be stored, so a later review sends those runs again"
	if strings.Count(text, "\nnot stored: "+line+"\n") != 1 || strings.Count(strings.Join(strings.Fields(stderr), " "), line) != 1 {
		t.Fatalf("text:\n%s\nstderr:\n%s", text, stderr)
	}
}

// Only a run that finished with every verdict and all its source is stored.
func TestOnlyACompleteRunIsStored(t *testing.T) {
	for _, test := range []struct {
		report localreview.Report
		want   bool
	}{
		{localreview.Report{Status: "findings"}, true},
		{localreview.Report{Status: "no_candidates"}, true},
		{localreview.Report{Status: "incomplete"}, false},
		{localreview.Report{Status: "findings", Inconclusive: 1}, false},
		{localreview.Report{Status: "findings", SourceOmitted: 1}, false},
	} {
		if got := completeCodebaseRun(test.report); got != test.want {
			t.Errorf("%s, %d inconclusive, %d omitted: %v", test.report.Status, test.report.Inconclusive, test.report.SourceOmitted, got)
		}
	}
	checkout := latestChangeCheckout(t)
	dir := latestChangeSetup(t, checkout)
	transport := latestFixtureTransport(t)
	transport.verificationOutcomes = []string{"inconclusive"}
	_, stdout, stderr := runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "1")
	if result := codebaseTestResult(t, stdout); result.RunsSent != 1 || result.Units[0].Members[0].RunStatus != "succeeded" || result.NotStored != 0 || len(codebaseStoredResults(t, dir)) != 0 {
		t.Fatalf("stored %v\n%s\n%s", codebaseStoredResults(t, dir), stdout, stderr)
	}
}

// After Ctrl-C the review continues: the unit it finished is reused, and
// what a killed write left in the store is gone.
func TestACanceledCodebaseReviewContinues(t *testing.T) {
	checkout := codebaseUnitsCheckout(t)
	dir := latestChangeSetup(t, checkout)
	leftover := filepath.Join(dir, summaryFolder, codebaseUnitsFolder, "."+strings.Repeat("a", 64)+".json.0123456789abcdef.tmp")
	if err := errors.Join(fileauthority.MkdirAllPrivate(filepath.Dir(leftover)), os.WriteFile(leftover, nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	input, closer := io.Pipe()
	previous := reviewChecksInput
	reviewChecksInput = input
	t.Cleanup(func() { reviewChecksInput = previous })
	transport := latestFixtureTransport(t)
	transport.otherFiles = true
	transport.targetHook = func(ctx context.Context, unit string) {
		if unit == "u2" {
			_ = closer.Close()
			<-ctx.Done()
		}
	}
	_, stdout, stderr := runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "1", "--stop-on-stdin-close")
	if result := codebaseTestResult(t, stdout); result.Stop == nil || result.Stop.Reason != codebaseStopCanceled || result.Stop.UnitsDone != 1 {
		t.Fatalf("not canceled:\n%s\n%s", stdout, stderr)
	}
	if _, err := os.Lstat(leftover); !os.IsNotExist(err) {
		t.Fatalf("the canceled review did not prune: %v", err)
	}
	reviewChecksInput = previous
	transport = latestFixtureTransport(t)
	transport.otherFiles = true
	_, stdout, stderr = runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "1")
	sent := slices.Compact(codebaseTestUnitsSent(t, transport))
	if result := codebaseTestResult(t, stdout); result.Stop != nil || result.RunsReused != 1 || !slices.Equal(sent, []string{"u2", "u3"}) || !initHas(stderr, "Stopped after 1 of 3 units") {
		t.Fatalf("units sent %v\n%s\n%s", sent, stdout, stderr)
	}
}

// A second review of an unchanged commit sends nothing also when the ratio
// learned from the first would size the units larger; without the kept
// ratios the units would change.
func TestASecondReviewKeepsTheUnitSize(t *testing.T) {
	checkout := latestChangeCheckout(t)
	files := map[string]string{}
	for i := range 7 {
		var content strings.Builder
		fmt.Fprintf(&content, "package big\n")
		for line := 0; content.Len() < 14<<10; line++ {
			fmt.Fprintf(&content, "const Value%dOf%d = %d\n", line, i, line)
		}
		files["big/file"+strconv.Itoa(i)+".go"] = content.String()
	}
	commitFiles(t, checkout, files)
	dir := latestChangeSetup(t, checkout)
	latestFixtureTransport(t).otherFiles = true
	_, stdout, stderr := runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "5")
	first := codebaseTestResult(t, stdout)
	if first.Stop != nil || !first.Complete {
		t.Fatalf("first review:\n%s\n%s", stdout, stderr)
	}
	transport := latestFixtureTransport(t)
	transport.otherFiles = true
	_, stdout, stderr = runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "5")
	if second := codebaseTestResult(t, stdout); second.PlanDigest != first.PlanDigest || second.RunsSent != 0 || len(transport.requests) != 0 {
		t.Fatalf("plan %s, then %s; requests %v\n%s", first.PlanDigest, second.PlanDigest, transport.requests, stderr)
	}
	if err := os.Remove(filepath.Join(dir, summaryFolder, codebaseSizingName)); err != nil {
		t.Fatal(err)
	}
	transport = latestFixtureTransport(t)
	transport.otherFiles = true
	_, stdout, _ = runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "5")
	if third := codebaseTestResult(t, stdout); third.PlanDigest == first.PlanDigest {
		t.Fatal("the learned ratio does not change the units, so this test shows nothing")
	}
}

// The kept ratios size the next review unless the learned one counts more
// tokens per byte, or, for another commit or configuration, less than three
// quarters of the kept one.
func TestCodebaseSizingFollowsTheKeptRatios(t *testing.T) {
	head, other, config := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 64)
	route := tokenRatioRoute{Zone: "local", ProviderID: "provider", AdapterID: "fake", ConnectionID: "connection", ModelID: "model", ModelVersion: "v1", InputBytes: 1000}
	estimator := func(tokens uint64) *gateway.TokenEstimator {
		e, r := gateway.NewTokenEstimator(), route
		if r.InputTokens = tokens; tokens > 0 {
			restoreTokenRatios(e, []tokenRatioRoute{r})
		}
		return e
	}
	// Zero tokens stand for a route that reported no usage, which counts one
	// token per two bytes.
	for _, test := range []struct {
		kept, learned uint64
		head          string
		want          uint64
	}{
		{400, 200, head, 400}, {400, 450, head, 450}, {0, 200, head, 0}, {0, 600, head, 600}, {400, 0, head, 400},
		{400, 301, other, 400}, {400, 299, other, 299}, {400, 450, other, 450}, {0, 374, other, 374}, {0, 376, other, 0},
	} {
		dir := t.TempDir()
		if err := fileauthority.MkdirAllPrivate(filepath.Join(dir, summaryFolder)); err != nil {
			t.Fatal(err)
		}
		if err := keepCodebaseSizing(t.Context(), dir, head, config, estimator(test.kept)); err != nil {
			t.Fatal(err)
		}
		want := tokenRatioRoutes(estimator(test.want))
		if got := tokenRatioRoutes(codebaseSizingTokens(dir, test.head, config, estimator(test.learned))); !slices.Equal(got, want) {
			t.Errorf("kept %d, learned %d, same commit %v: %+v, want %+v", test.kept, test.learned, test.head == head, got, want)
		}
	}
	learned := estimator(300)
	dir := t.TempDir()
	if codebaseSizingTokens(dir, head, config, learned) != learned {
		t.Error("a missing file does not leave the learned ratios")
	}
	noTokens, _ := json.Marshal(codebaseSizingRecord{Contract: codebaseSizingContract, Version: codebaseSizingVersion, Head: head, Config: config, TokenRatios: []tokenRatioRoute{route}})
	if err := fileauthority.MkdirAllPrivate(filepath.Join(dir, summaryFolder)); err != nil {
		t.Fatal(err)
	}
	for _, damaged := range []string{"{", string(noTokens)} {
		if err := os.WriteFile(filepath.Join(dir, summaryFolder, codebaseSizingName), []byte(damaged), 0o600); err != nil {
			t.Fatal(err)
		}
		if codebaseSizingTokens(dir, head, config, learned) != learned {
			t.Errorf("a damaged file does not leave the learned ratios: %s", damaged)
		}
	}
}

// With three runs at once, a failure every run would meet stops the review
// when the run ends, though an earlier run is still going.
func TestAFailureEveryRunWouldMeetStopsBesideASlowRun(t *testing.T) {
	codebaseWithWorkers(t, maxConcurrentSpecialists)
	checkout := codebaseManyUnitsCheckout(t, 9)
	latestChangeSetup(t, checkout)
	transport := latestFixtureTransport(t)
	transport.otherFiles, transport.targetStatuses = true, map[string]int{"u2": 401}
	transport.targetHook = func(ctx context.Context, unit string) {
		if unit == "u1" {
			select {
			case <-ctx.Done():
			case <-time.After(3 * time.Second):
			}
		} else if unit != "u2" {
			time.Sleep(500 * time.Millisecond)
		}
	}
	_, stdout, stderr := runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "1")
	result := codebaseTestResult(t, stdout)
	sent := codebaseTestUnitsSent(t, transport)
	if result.Stop == nil || result.Stop.Reason != codebaseStopFailure || !initHas(stderr, "every later run would end the same way") || slices.Contains(sent, "u5") {
		t.Fatalf("units sent %v\n%s\n%s", sent, stdout, stderr)
	}
}

// While the first run is still going, no run more than codebaseRunsAhead
// places past it starts.
func TestRunsStartOnlySoFarAheadOfASlowRun(t *testing.T) {
	codebaseWithWorkers(t, maxConcurrentSpecialists)
	checkout := codebaseManyUnitsCheckout(t, 11)
	latestChangeSetup(t, checkout)
	transport := latestFixtureTransport(t)
	transport.otherFiles = true
	var mu sync.Mutex
	started, ahead := map[string]bool{}, 0
	transport.targetHook = func(ctx context.Context, unit string) {
		mu.Lock()
		started[unit] = true
		mu.Unlock()
		if unit != "u1" {
			return
		}
		count := func() int {
			mu.Lock()
			defer mu.Unlock()
			return len(started)
		}
		for deadline := time.Now().Add(20 * time.Second); count() < codebaseRunsAhead+1 && time.Now().Before(deadline) && ctx.Err() == nil; {
			time.Sleep(10 * time.Millisecond)
		}
		time.Sleep(time.Second)
		ahead = count() - 1
	}
	_, stdout, stderr := runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "1")
	if result := codebaseTestResult(t, stdout); result.Stop != nil || ahead != codebaseRunsAhead {
		t.Fatalf("%d runs started ahead of the first\n%s\n%s", ahead, stdout, stderr)
	}
}

// With three runs at once, runs that end the same way in a row stop the
// review.
func TestAFailureStreakStopsThreeRunsAtOnce(t *testing.T) {
	codebaseWithWorkers(t, maxConcurrentSpecialists)
	checkout := codebaseManyUnitsCheckout(t, 11)
	latestChangeSetup(t, checkout)
	transport := latestFixtureTransport(t)
	transport.otherFiles, transport.targetStatus = true, 503
	_, stdout, stderr := runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "1")
	result := codebaseTestResult(t, stdout)
	if result.Stop == nil || result.Stop.Reason != codebaseStopFailure || !initHas(stderr, "3 runs in a row") || slices.Contains(codebaseTestUnitsSent(t, transport), "u9") {
		t.Fatalf("units sent %v\n%s\n%s", codebaseTestUnitsSent(t, transport), stdout, stderr)
	}
}

// A run a key's limit refuses only because of what the runs in flight hold
// waits for them, and nothing is said of the limit.
func TestAKeyLimitWaitsForTheRunsInFlight(t *testing.T) {
	codebaseWithWorkers(t, maxConcurrentSpecialists)
	checkout := codebaseManyUnitsCheckout(t, 5)
	_, store := codebasePricedSetup(t, checkout)
	run := codebaseSmallestCap(t, checkout)
	transport := latestFixtureTransport(t)
	transport.otherFiles = true
	flight := codebaseInFlight{want: maxConcurrentSpecialists}
	var limit sync.Once
	transport.targetHook = func(ctx context.Context, unit string) {
		flight.hook(ctx, unit)
		limit.Do(func() { spendingTestLimit(t, store, run*5/2, spending.DefaultAlertPercents) })
	}
	_, stdout, stderr := runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "5")
	if result := codebaseTestResult(t, stdout); result.Stop != nil || !result.Complete || flight.most != maxConcurrentSpecialists || initHas(stderr, "Spending limit:") {
		t.Fatalf("%d at once\n%s\n%s", flight.most, stdout, stderr)
	}
}

// The runs of a codebase review share one graph and one map of the head.
func TestCodebaseRunsShareTheHeadMap(t *testing.T) {
	codebaseWithWorkers(t, maxConcurrentSpecialists)
	checkout := codebaseManyUnitsCheckout(t, 5)
	latestChangeSetup(t, checkout)
	var built atomic.Int64
	graphs := map[*repoindex.Graph]bool{}
	var mu sync.Mutex
	reviewCommitMap = func(ctx context.Context, s *indexSession, graph *repoindex.Graph) (repoarch.Map, error) {
		built.Add(1)
		mu.Lock()
		graphs[graph] = true
		mu.Unlock()
		return commitMap(ctx, s, graph)
	}
	t.Cleanup(func() { reviewCommitMap = commitMap })
	transport := latestFixtureTransport(t)
	transport.otherFiles = true
	_, stdout, stderr := runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "1")
	if result := codebaseTestResult(t, stdout); !result.Complete || result.WithoutIndex != 0 || built.Load() != 1 || len(graphs) != 1 {
		t.Fatalf("%d maps\n%s\n%s", built.Load(), stdout, stderr)
	}
}

// A run without context from the index is counted in the report and not
// stored.
func TestARunWithoutIndexContextIsNotStored(t *testing.T) {
	previous := reviewIndexAnalyzer
	reviewIndexAnalyzer = func(syntaxanalysis.Analyzer) syntaxanalysis.Analyzer { return stalledAnalyzer{calls: &atomic.Int64{}} }
	t.Cleanup(func() { reviewIndexAnalyzer = previous })
	checkout := codebaseUnitsCheckout(t)
	dir := latestChangeSetup(t, checkout)
	transport := latestFixtureTransport(t)
	transport.otherFiles = true
	_, stdout, stderr := runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "1", "--timeout", "20s")
	result := codebaseTestResult(t, stdout)
	if result.RunsSent != 3 || result.WithoutIndex != 3 || result.NotStored != 0 || len(codebaseStoredResults(t, dir)) != 0 {
		t.Fatalf("stored %v\n%s\n%s", codebaseStoredResults(t, dir), stdout, stderr)
	}
	if text := renderCodebaseReviewText(result, localreview.RenderOptions{}); !strings.Contains(string(text), "\nwithout index context: 3 runs got no context from the repository index; a later review sends them again\n") {
		t.Fatalf("text:\n%s", text)
	}
}

// A changed learning or kept summary makes another review of the same
// commit.
func TestTheRunConfigurationCoversLearningsAndTheKeptSummary(t *testing.T) {
	summary := func(text string) *reviewIndexContext {
		record := reviewcontext.SummaryRecord{Commit: strings.Repeat("c", 40), Model: "gemma4:31b"}
		for _, id := range review.CodebaseSummarySections() {
			record.Sections = append(record.Sections, reviewcontext.SummaryRecordSection{ID: id})
		}
		record.Sections[0].Statements = []reviewcontext.SummaryRecordStatement{{Text: text}}
		selected := storedSummary{found: true, record: record}
		var err error
		if selected.context, err = reviewcontext.ContextSummary(record, 0); err != nil || selected.sendable().IsZero() {
			t.Fatalf("no summary to send: %v", err)
		}
		index := &reviewIndexContext{}
		index.summary.Store(&selected)
		return index
	}
	digests := map[string]string{}
	for name, inputs := range map[string]localModelReviewInputs{
		"none":           {index: &reviewIndexContext{}},
		"a learning":     {index: &reviewIndexContext{}, learnings: []learning.Learning{{ID: "one", Text: "Prefer explicit errors."}}},
		"another":        {index: &reviewIndexContext{}, learnings: []learning.Learning{{ID: "one", Text: "Prefer short names."}}},
		"a summary":      {index: summary("Package p divides.")},
		"a next summary": {index: summary("Package p adds.")},
	} {
		digest := codebaseRunConfigDigest(inputs, []string{"general"}, ".", "", "", 0, false)
		if other, ok := digests[digest]; ok {
			t.Errorf("%s and %s are the same review", name, other)
		}
		digests[digest] = name
		if codebaseRunConfigDigest(inputs, []string{"general"}, ".", "", "", 0, true) == digest {
			t.Errorf("%s: a review with checks continues one without", name)
		}
	}
}

// A review whose every run is reused says what the stored runs did with the
// kept summary.
func TestAReusedRunKeepsTheSummaryState(t *testing.T) {
	checkout := codebaseUnitsCheckout(t)
	latestChangeSetup(t, checkout)
	writeTestSummary(t, checkout)
	var states []string
	for range 2 {
		transport := latestFixtureTransport(t)
		transport.otherFiles = true
		_, stdout, stderr := runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "1")
		result := codebaseTestResult(t, stdout)
		if len(states) == 1 && result.RunsReused != 3 {
			t.Fatalf("not reused:\n%s\n%s", stdout, stderr)
		}
		encoded, err := json.Marshal(result.CodebaseSummary)
		if err != nil {
			t.Fatal(err)
		}
		states = append(states, string(encoded))
	}
	if states[0] != states[1] || !strings.Contains(states[0], `"state":"sent"`) {
		t.Fatalf("summary %v", states)
	}
}

// A stopped review keeps what it found as a finished one does: the finding
// you ignored keeps its key and its ignore, which the review that continues
// it finds again.
func TestACanceledCodebaseReviewKeepsYourIgnores(t *testing.T) {
	checkout := codebaseUnitsCheckout(t)
	dir := latestChangeSetup(t, checkout)
	fakeBriefMasker(t)
	previousNow, previousInput := spendingNow, reviewChecksInput
	t.Cleanup(func() { spendingNow, reviewChecksInput = previousNow, previousInput })
	minutes := 0
	review := func(args ...string) (string, string) {
		t.Helper()
		minutes++
		spendingNow = func() time.Time { return spendingTestNow.Add(time.Duration(minutes) * time.Minute) }
		_, stdout, stderr := runReviewCommand(t, checkout, append([]string{"--codebase", "--format", "json", "--max-cost", "1"}, args...)...)
		return stdout, stderr
	}
	transport := latestFixtureTransport(t)
	transport.otherFiles = true
	stdout, _ := review()
	var ignored codebaseFindingWire
	for _, finding := range codebaseTestResult(t, stdout).Findings {
		if finding.Unit == "u1" {
			ignored = finding
		}
	}
	branch := readReviewHistory(dir)[0].Review.Branch
	before := codebaseTracked(t, checkout)[ignored.Path]
	if ignored.Key == "" || branch == "" || before.LinesHash == "" {
		t.Fatalf("finding %+v on %q, tracked %+v", ignored, branch, before)
	}
	if code, _, stderr := runFindingsCommand(t, checkout, "ignore", ignored.Key, "--reason", "test fixture"); code != 0 {
		t.Fatalf("ignore: %s", stderr)
	}

	input, closer := io.Pipe()
	reviewChecksInput = input
	transport.targetHook = func(ctx context.Context, unit string) {
		if unit == "u2" {
			_ = closer.Close()
			<-ctx.Done()
		}
	}
	stdout, stderr := review("--no-reuse", "--stop-on-stdin-close")
	if result := codebaseTestResult(t, stdout); result.Stop == nil || result.Stop.Reason != codebaseStopCanceled || result.Stop.UnitsDone != 1 || len(result.Findings) == 0 {
		t.Fatalf("not stopped after a unit:\n%s\n%s", stdout, stderr)
	}
	held := func(name string) {
		t.Helper()
		record := readReviewHistory(dir)[0].Review
		for _, finding := range record.Findings {
			if finding.Path == ignored.Path && (finding.Key != ignored.Key || !finding.Ignored) {
				t.Errorf("%s: the finding is %s, ignored %v; it was %s", name, finding.Key, finding.Ignored, ignored.Key)
			}
		}
		if record.Branch != branch {
			t.Errorf("%s: branch %q, want %q", name, record.Branch, branch)
		}
		tracked, err := readTrackedFindings(filepath.Join(reviewStateFolderFor(t, checkout), codebaseFindingsFileName))
		if err != nil {
			t.Fatal(err)
		}
		if len(tracked) != 3 {
			t.Errorf("%s: %d tracked findings, want 3", name, len(tracked))
		}
		for _, value := range tracked {
			if value.Path == ignored.Path && (value.Key != ignored.Key || value.State != findingtrack.StateIgnored || value.LinesHash != before.LinesHash) {
				t.Errorf("%s: tracked %+v", name, value)
			}
		}
	}
	held("stopped")

	reviewChecksInput, transport.targetHook = previousInput, nil
	stdout, stderr = review()
	if result := codebaseTestResult(t, stdout); result.Stop != nil || !initHas(stderr, "Stopped after 1 of 3 units") {
		t.Fatalf("not continued:\n%s\n%s", stdout, stderr)
	}
	held("continued")
}

// What a review keeps after it was stopped has its own time, which ends.
func TestKeepingOutlivesAStopForALimitedTime(t *testing.T) {
	ctx, stop := context.WithCancel(t.Context())
	keep, done := keepingContext(ctx, 20*time.Millisecond)
	defer done()
	time.Sleep(60 * time.Millisecond)
	if keep.Err() != nil {
		t.Fatal("the time ran before the stop")
	}
	stop()
	if keep.Err() != nil {
		t.Fatal("the stop ended the keeping")
	}
	select {
	case <-keep.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the keeping never ends")
	}
}
