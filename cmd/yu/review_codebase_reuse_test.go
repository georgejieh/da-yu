package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/georgejieh/da-yu/internal/fileauthority"
	"github.com/georgejieh/da-yu/spending"
)

// codebaseStoredResults lists the stored run results of the setup folder
// dir.
func codebaseStoredResults(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(dir, summaryFolder, codebaseUnitsFolder))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		if codebaseUnitResultName.MatchString(entry.Name()) {
			names = append(names, entry.Name())
		}
	}
	return names
}

// codebaseRunFolders lists the run folders of the setup folder dir.
func codebaseRunFolders(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(dir, codebaseRunsFolder))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

// codebaseTestSpend is spend.json of the one run folder of dir.
func codebaseTestSpend(t *testing.T, dir string) codebaseSpendRecord {
	t.Helper()
	folders := codebaseRunFolders(t, dir)
	if len(folders) != 1 {
		t.Fatalf("run folders %v", folders)
	}
	var spend codebaseSpendRecord
	if err := readCodebaseRecord(filepath.Join(dir, codebaseRunsFolder, folders[0], "spend.json"), &spend); err != nil {
		t.Fatal(err)
	}
	return spend
}

func codebaseLedgerSum(t *testing.T, store *spending.Store) uint64 {
	t.Helper()
	sum := uint64(0)
	for _, entry := range spendingMonthEntries(t, store) {
		sum = spending.Sum(sum, entry.CostMicroUSD)
	}
	return sum
}

// codebaseStoppedAfterOneUnit runs a priced review of three units under a
// cap that fits one run, which stops after the first unit, and returns the
// checkout, the setup folder and the usage store.
func codebaseStoppedAfterOneUnit(t *testing.T) (string, string, *spending.Store) {
	t.Helper()
	checkout := codebaseUnitsCheckout(t)
	dir, store := codebasePricedSetup(t, checkout)
	latestFixtureTransport(t)
	_, _, stderr := runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "0.01")
	match := regexp.MustCompile(`give --max-cost (\d+\.\d\d) or more`).FindStringSubmatch(strings.Join(strings.Fields(stderr), " "))
	if match == nil {
		t.Fatalf("no refusal before the first run:\n%s", stderr)
	}
	transport := latestFixtureTransport(t)
	transport.otherFiles, transport.promptTokens = true, 30_000
	_, stdout, stderr := runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", match[1])
	if result := codebaseTestResult(t, stdout); result.Stop == nil || result.Stop.Reason != codebaseStopCap || result.Stop.UnitsDone != 1 {
		t.Fatalf("the review did not stop after one unit:\n%s\n%s", stdout, stderr)
	}
	if folders := codebaseRunFolders(t, dir); len(folders) != 1 {
		t.Fatalf("run folders %v", folders)
	}
	return checkout, dir, store
}

// A second review of an unchanged repository sends nothing, spends nothing,
// and reports the same findings and exit code, its runs counted as reused.
// The first review's run folder is gone once it finished.
func TestASecondCodebaseReviewSendsNothing(t *testing.T) {
	checkout := codebaseUnitsCheckout(t)
	dir, store := codebasePricedSetup(t, checkout)
	transport := latestFixtureTransport(t)
	transport.otherFiles = true
	code, stdout, stderr := runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "5")
	first := codebaseTestResult(t, stdout)
	if first.Stop != nil || first.RunsSent != 3 || first.RunsReused != 0 || len(first.Findings) != 3 || len(codebaseStoredResults(t, dir)) != 3 {
		t.Fatalf("first review: exit=%d\n%s\n%s", code, stdout, stderr)
	}
	if folders := codebaseRunFolders(t, dir); len(folders) != 0 {
		t.Fatalf("a finished review left its run folder: %v", folders)
	}
	entries, spent := len(spendingMonthEntries(t, store)), codebaseLedgerSum(t, store)
	transport = latestFixtureTransport(t)
	transport.otherFiles = true
	again, stdout, stderr := runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "5")
	second := codebaseTestResult(t, stdout)
	if again != code || len(transport.requests) != 0 || second.RunsReused != 3 || second.RunsSent != 0 || second.SpentMicroUSD != 0 || !second.SpentExact ||
		second.Status != first.Status || second.CI != first.CI || len(spendingMonthEntries(t, store)) != entries || codebaseLedgerSum(t, store) != spent {
		t.Fatalf("second review: exit=%d requests=%v\n%s\n%s", again, transport.requests, stdout, stderr)
	}
	if len(second.Findings) != len(first.Findings) {
		t.Fatalf("findings %d, then %d", len(first.Findings), len(second.Findings))
	}
	for i, finding := range second.Findings {
		if finding.FindingIdentity != first.Findings[i].FindingIdentity || finding.Key != first.Findings[i].Key || finding.Unit != first.Findings[i].Unit {
			t.Fatalf("finding %d: %+v, then %+v", i, first.Findings[i], finding)
		}
	}
	for _, unit := range second.Units {
		if len(unit.Members) != 1 || !unit.Members[0].Reused || unit.Members[0].RunStatus != "succeeded" || unit.Members[0].SpentMicroUSD != 0 {
			t.Fatalf("unit %+v", unit)
		}
	}
	_, text, _ := runReviewCommand(t, checkout, "--codebase", "--max-cost", "5")
	if !strings.Contains(text, "\nreused: 3 runs sent nothing: a stored result of the same request stood in\n") {
		t.Fatalf("text:\n%s", text)
	}
}

// A run that failed is not stored, so the next review sends it again and
// reuses the others.
func TestAFailedCodebaseRunIsNotStored(t *testing.T) {
	checkout := codebaseUnitsCheckout(t)
	dir := latestChangeSetup(t, checkout)
	for _, want := range [][]string{{"u1", "u2", "u3"}, {"u2"}} {
		transport := latestFixtureTransport(t)
		transport.otherFiles, transport.generation, transport.targetInvalid = true, "empty", map[string]bool{"u2": true}
		_, stdout, stderr := runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "1")
		result := codebaseTestResult(t, stdout)
		if sent := slices.Compact(codebaseTestUnitsSent(t, transport)); !slices.Equal(sent, want) || result.RunsReused != 3-len(want) || result.Units[1].Members[0].RunStatus == "succeeded" {
			t.Fatalf("units sent %v, want %v\n%s\n%s", sent, want, stdout, stderr)
		}
	}
	if stored := codebaseStoredResults(t, dir); len(stored) != 2 {
		t.Fatalf("stored %v", stored)
	}
}

// A stored result that does not read back strictly is a miss, counted in
// the report, and its run is sent.
func TestATamperedStoredResultIsAMiss(t *testing.T) {
	checkout := codebaseUnitsCheckout(t)
	dir := latestChangeSetup(t, checkout)
	latestFixtureTransport(t).otherFiles = true
	runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "1")
	stored := codebaseStoredResults(t, dir)
	if len(stored) != 3 {
		t.Fatalf("stored %v", stored)
	}
	path := filepath.Join(dir, summaryFolder, codebaseUnitsFolder, stored[0])
	content, err := readProtectedFile(path, fileauthority.MaxProtectedWriteBytes)
	if err != nil {
		t.Fatal(err)
	}
	tampered := strings.Replace(string(content), `{`, `{"extra":1,`, 1)
	if err := fileauthority.ReplaceProtectedFile(t.Context(), path, []byte(tampered), fileauthority.MaxProtectedWriteBytes, nil); err != nil {
		t.Fatal(err)
	}
	transport := latestFixtureTransport(t)
	transport.otherFiles = true
	_, stdout, stderr := runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "1")
	result := codebaseTestResult(t, stdout)
	if len(codebaseTestUnitsSent(t, transport)) != 1 || result.RunsReused != 2 || result.RunsSent != 1 || result.StoredUnreadable != 1 || len(result.Findings) != 3 {
		t.Fatalf("requests %v\n%s\n%s", transport.requests, stdout, stderr)
	}
}

// A stored result is read strictly: an unknown field, a key other than its
// file's name or counts that do not match are refused.
func TestStoredResultsReadStrictly(t *testing.T) {
	key := strings.Repeat("a", 64)
	valid := codebaseUnitResult{Contract: codebaseUnitResultContract, Version: codebaseUnitResultVersion, Key: key, Head: strings.Repeat("b", 40), Unit: "u1", Member: "general",
		Status: "no_candidates", CreatedAt: "2026-11-13T12:00:00Z"}
	encoded, err := json.Marshal(valid)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := decodeCodebaseUnitResult(encoded, key); !ok {
		t.Fatalf("a valid result was refused: %s", encoded)
	}
	for name, content := range map[string]string{
		"unknown field": strings.Replace(string(encoded), `{`, `{"extra":1,`, 1),
		"other key":     strings.Replace(string(encoded), key, strings.Repeat("c", 64), 1),
		"count":         strings.Replace(string(encoded), `"verified_findings":0`, `"verified_findings":1`, 1),
		"trailing":      string(encoded) + "{}",
	} {
		if _, ok := decodeCodebaseUnitResult([]byte(content), key); ok {
			t.Errorf("%s: accepted", name)
		}
	}
}

// Past a bound the store removes the results the review did not use first,
// the least recently used before the others, and then those it did: the
// bounds hold also when the review used every result.
func TestTheStoreKeepsTheResultsInUse(t *testing.T) {
	dir := t.TempDir()
	store := newCodebaseUnitStore(dir, true)
	if err := fileauthority.MkdirAllPrivate(store.folder); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	var names []string
	for i := range 4 {
		name := strings.Repeat(string(rune('a'+i)), 64)
		path := filepath.Join(store.folder, name+".json")
		if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		at := now.Add(time.Duration(i-10) * time.Hour)
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	store.used[names[0]] = true
	leftover, other := filepath.Join(store.folder, "."+names[1]+".json.0123456789abcdef.tmp"), filepath.Join(store.folder, ".other.tmp")
	for _, path := range []string{leftover, other} {
		if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	prune := func(entries int, bytes int64, want ...string) {
		t.Helper()
		if err := store.pruneTo(entries, bytes); err != nil {
			t.Fatal(err)
		}
		if kept := codebaseStoredResults(t, dir); !slices.Equal(kept, want) {
			t.Fatalf("kept %v, want %v", kept, want)
		}
	}
	prune(2, maxCodebaseUnitResultsBytes, names[0]+".json", names[3]+".json")
	if _, err := os.Lstat(leftover); !os.IsNotExist(err) {
		t.Fatalf("what a killed write left was kept: %v", err)
	}
	if _, err := os.Lstat(other); err != nil {
		t.Fatalf("another file was removed: %v", err)
	}
	// Each result is two bytes.
	store.used[names[3]] = true
	prune(4, 3, names[3]+".json")
}

// --no-reuse reads no stored result, so every run is sent, and still
// stores each finished run.
func TestNoReuseSendsEveryRunAndStillStores(t *testing.T) {
	checkout := codebaseUnitsCheckout(t)
	dir := latestChangeSetup(t, checkout)
	latestFixtureTransport(t).otherFiles = true
	runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "1")
	if err := os.RemoveAll(filepath.Join(dir, summaryFolder, codebaseUnitsFolder)); err != nil {
		t.Fatal(err)
	}
	transport := latestFixtureTransport(t)
	transport.otherFiles = true
	_, stdout, _ := runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "1", "--no-reuse")
	if result := codebaseTestResult(t, stdout); result.RunsReused != 0 || result.RunsSent != 3 || len(codebaseTestUnitsSent(t, transport)) != 3 || len(codebaseStoredResults(t, dir)) != 3 {
		t.Fatalf("requests %v\n%s", transport.requests, stdout)
	}
	transport = latestFixtureTransport(t)
	transport.otherFiles = true
	_, stdout, _ = runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "1", "--no-reuse")
	if result := codebaseTestResult(t, stdout); result.RunsReused != 0 || len(codebaseTestUnitsSent(t, transport)) != 3 {
		t.Fatalf("--no-reuse read the store: %v", transport.requests)
	}
	if code, _, stderr := runReviewCommand(t, checkout, "--no-reuse"); code != 2 || !initHas(stderr, "--no-reuse applies to a codebase review") {
		t.Fatalf("--no-reuse without --codebase: exit=%d\n%s", code, stderr)
	}
}

// A review that stopped continues: with --max-cost and no terminal it says
// where it stopped and goes on, its finished unit reused, its earlier spend
// counted, and the folder is gone once it finishes.
func TestAStoppedCodebaseReviewContinues(t *testing.T) {
	checkout, dir, store := codebaseStoppedAfterOneUnit(t)
	before := codebaseLedgerSum(t, store)
	line := "Stopped after 1 of 3 units (" + spending.FormatUSD(before) + " spent). Continuing, as --max-cost is given."
	transport := latestFixtureTransport(t)
	transport.otherFiles, transport.promptTokens = true, 30_000
	code, stdout, stderr := runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "5")
	result := codebaseTestResult(t, stdout)
	sent := slices.Compact(codebaseTestUnitsSent(t, transport))
	if code != 4 || result.Stop != nil || !slices.Equal(sent, []string{"u2", "u3"}) || result.RunsReused != 1 || !initHas(stderr, line) {
		t.Fatalf("exit=%d units sent %v\n%s\n%s", code, sent, stdout, stderr)
	}
	if total := codebaseLedgerSum(t, store); result.SpentMicroUSD != total || total > 5_000_000 {
		t.Fatalf("spent %d, ledger %d", result.SpentMicroUSD, total)
	}
	if folders := codebaseRunFolders(t, dir); len(folders) != 0 {
		t.Fatalf("run folders %v", folders)
	}
}

// At a terminal the review asks before it continues, under the cap it was
// given, so a run that cannot fit what is left of it is refused; without a
// terminal and without --max-cost a review that costs money does not start.
func TestAStoppedCodebaseReviewAsksBeforeItContinues(t *testing.T) {
	checkout, _, store := codebaseStoppedAfterOneUnit(t)
	spent := codebaseLedgerSum(t, store)
	codebaseConsentTerminal(t, "\n")
	transport := latestFixtureTransport(t)
	code, _, stderr := runReviewCommand(t, checkout, "--codebase", "--format", "json")
	line := regexp.MustCompile(`Stops before spending could pass (\$\d+\.\d\d) \(--max-cost\)`).FindStringSubmatch(strings.Join(strings.Fields(stderr), " "))
	if line == nil {
		t.Fatalf("the estimate names no cap:\n%s", stderr)
	}
	question := "Stopped after 1 of 3 units (" + spending.FormatUSD(spent) + " spent). Continue under the cost cap of " + line[1] + "? (Y/n):"
	if code != 2 || len(transport.requests) != 0 || !initHas(stderr, question) || !initHas(stderr, "Stopped at the cost cap after 1 of 3 units") {
		t.Fatalf("exit=%d\n%s", code, stderr)
	}
	codebaseConsentTerminal(t, "n\n")
	if code, _, stderr := runReviewCommand(t, checkout, "--codebase", "--format", "json"); code != 2 || len(transport.requests) != 0 || !initHas(stderr, "To start the review over, add --fresh.") {
		t.Fatalf("no: exit=%d\n%s", code, stderr)
	}
}

// Without a terminal and without --max-cost a stopped review that costs
// money neither continues nor starts.
func TestAStoppedCodebaseReviewNeedsMaxCostWithoutATerminal(t *testing.T) {
	checkout, _, _ := codebaseStoppedAfterOneUnit(t)
	transport := latestFixtureTransport(t)
	code, _, stderr := runReviewCommand(t, checkout, "--codebase", "--format", "json")
	if code != 2 || len(transport.requests) != 0 || !initHas(stderr, "starts only with --max-cost USD") || initHas(stderr, "Continuing") {
		t.Fatalf("exit=%d\n%s", code, stderr)
	}
}

// --fresh starts over, keeping the stored results; --no-reuse with an
// unfinished review is refused, since it would send the finished runs
// again.
func TestFreshStartsOverAndNoReuseDoesNotContinue(t *testing.T) {
	checkout, _, _ := codebaseStoppedAfterOneUnit(t)
	transport := latestFixtureTransport(t)
	code, _, stderr := runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "5", "--no-reuse")
	if code != 2 || len(transport.requests) != 0 || !initHas(stderr, "which --no-reuse would send again in full. Nothing was sent.") {
		t.Fatalf("--no-reuse: exit=%d\n%s", code, stderr)
	}
	transport.otherFiles, transport.promptTokens = true, 30_000
	_, stdout, stderr := runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "5", "--fresh")
	result := codebaseTestResult(t, stdout)
	if sent := slices.Compact(codebaseTestUnitsSent(t, transport)); !slices.Equal(sent, []string{"u2", "u3"}) || result.RunsReused != 1 || initHas(stderr, "Continuing") {
		t.Fatalf("--fresh: units sent %v\n%s\n%s", sent, stdout, stderr)
	}
}

// A run that started and never ended counts at what the usage ledger
// recorded for its run ID, or else at all it reserved.
func TestAnInterruptedRunCountsAtItsLedgerCost(t *testing.T) {
	checkout, dir, store := codebaseStoppedAfterOneUnit(t)
	ledger := codebaseLedgerSum(t, store)
	folder := filepath.Join(dir, codebaseRunsFolder, codebaseRunFolders(t, dir)[0])
	spend := codebaseTestSpend(t, dir)
	if len(spend.Finished) != 1 || !spend.Finished[0].Stored || len(spend.Reservations) != 0 {
		t.Fatalf("spend %+v", spend)
	}
	finished := spend.Finished[0]
	const lost = 123_456
	spend.Finished = []codebaseFinishedWire{}
	spend.Reservations = []codebaseReservationWire{
		{RunID: finished.RunID, Unit: finished.Unit, Member: finished.Member, ReservedMicroUSD: 4_000_000},
		{RunID: "local-" + strings.Repeat("0", 64), Unit: "u2", Member: "general", ReservedMicroUSD: lost},
	}
	if err := writeCodebaseRecord(t.Context(), filepath.Join(folder, "spend.json"), spend); err != nil {
		t.Fatal(err)
	}
	transport := latestFixtureTransport(t)
	transport.otherFiles, transport.promptTokens = true, 30_000
	_, stdout, stderr := runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "5")
	line := "Stopped after 0 of 3 units (up to " + spending.FormatUSD(ledger+lost) + " spent). Continuing, as --max-cost is given."
	if !initHas(stderr, line) {
		t.Fatalf("stderr lacks %q:\n%s\n%s", line, stdout, stderr)
	}
	if result := codebaseTestResult(t, stdout); result.SpentMicroUSD < ledger+lost {
		t.Fatalf("spent %d, not the earlier %d", result.SpentMicroUSD, ledger+lost)
	}
}

// Another configuration makes another run folder, leaving the stopped
// review's, and a run folder last changed more than seven days ago is
// removed.
func TestRunFoldersFollowTheConfigurationAndAge(t *testing.T) {
	checkout, dir, _ := codebaseStoppedAfterOneUnit(t)
	stopped := codebaseRunFolders(t, dir)[0]
	runs := filepath.Join(dir, codebaseRunsFolder)
	for name, age := range map[string]time.Duration{"aaaaaaaaaaaa-aaaaaaaa": 8 * 24 * time.Hour, "bbbbbbbbbbbb-bbbbbbbb": 6 * 24 * time.Hour} {
		if err := fileauthority.MkdirAllPrivate(filepath.Join(runs, name)); err != nil {
			t.Fatal(err)
		}
		at := spendingNow().Add(-age)
		if err := os.Chtimes(filepath.Join(runs, name), at, at); err != nil {
			t.Fatal(err)
		}
	}
	transport := latestFixtureTransport(t)
	transport.otherFiles = true
	_, stdout, stderr := runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "5", "--note", "Another note.")
	if result := codebaseTestResult(t, stdout); result.Stop != nil || initHas(stderr, "Continuing") {
		t.Fatalf("another configuration continued the stopped review:\n%s\n%s", stdout, stderr)
	}
	if folders := codebaseRunFolders(t, dir); !slices.Equal(folders, []string{stopped, "bbbbbbbbbbbb-bbbbbbbb"}) && !slices.Equal(folders, []string{"bbbbbbbbbbbb-bbbbbbbb", stopped}) {
		t.Fatalf("run folders %v", folders)
	}
}

// codebaseInFlight counts the target generation requests in flight and the
// most at once; each waits up to two seconds for want of them.
type codebaseInFlight struct {
	mu              sync.Mutex
	now, most, want int
}

func (c *codebaseInFlight) hook(ctx context.Context, _ string) {
	c.mu.Lock()
	c.now++
	c.most = max(c.most, c.now)
	c.mu.Unlock()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && ctx.Err() == nil {
		c.mu.Lock()
		full := c.now >= c.want
		c.mu.Unlock()
		if full {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	c.mu.Lock()
	c.now--
	c.mu.Unlock()
}

func codebaseWithWorkers(t *testing.T, workers int) {
	t.Helper()
	previous := codebaseWorkers
	codebaseWorkers = workers
	t.Cleanup(func() { codebaseWorkers = previous })
}

// Up to three runs run at once, each in a session of its own, and the
// report is the same, byte for byte apart from run IDs, as with one.
func TestCodebaseRunsRunThreeAtOnce(t *testing.T) {
	checkout := codebaseUnitsCheckout(t)
	latestChangeSetup(t, checkout)
	reports := map[int]string{}
	for _, workers := range []int{1, maxConcurrentSpecialists} {
		codebaseWithWorkers(t, workers)
		transport := latestFixtureTransport(t)
		transport.otherFiles = true
		flight := codebaseInFlight{want: workers}
		transport.targetHook = flight.hook
		_, stdout, stderr := runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "1", "--no-reuse", "--specialists", "security_probe")
		result := codebaseTestResult(t, stdout)
		if result.Stop != nil || !result.Complete || flight.most != workers || codebaseTestRequests(transport, "target_candidate_generation") != 6 {
			t.Fatalf("%d workers: %d at once\n%s\n%s", workers, flight.most, stdout, stderr)
		}
		runIDs := map[string]bool{}
		for _, unit := range result.Units {
			for _, member := range unit.Members {
				if member.ReviewRunID == "" || runIDs[member.ReviewRunID] {
					t.Fatalf("%d workers: run ID %q reused", workers, member.ReviewRunID)
				}
				runIDs[member.ReviewRunID] = true
			}
		}
		reports[workers] = codebaseGoldenHex.ReplaceAllString(stdout, "<hex>")
	}
	if reports[1] != reports[maxConcurrentSpecialists] {
		t.Fatalf("the reports differ:\n%s\n%s", reports[1], reports[maxConcurrentSpecialists])
	}
}

// codebaseSigninSetup saves an Ollama sign-in setup for checkout, whose
// routes reach Ollama Cloud through a fake Ollama app on a loopback address
// that hands each request to the returned transport.
func codebaseSigninSetup(t *testing.T, checkout string) *remoteModelTransport {
	t.Helper()
	keyStoreForTest(t)
	clearSessionKeys(t)
	spendingTestStore(t)
	remoteScannerInstalled(t)
	useRealOllamaTags(t)
	t.Setenv("HOME", t.TempDir())
	transport := &remoteModelTransport{t: t, anonymous: true, models: map[string]string{ollamaTestGenerator: "", ollamaTestVerifier: ""}}
	daemon := newOllamaFakeDaemon(t, ollamaFixtureTags(), transport)
	setup := runInitScriptAsIs(t, checkout, []string{"--no-input", "--provider", ollamaSigninProvider, "--endpoint", daemon.endpoint(), "--generation-model", ollamaTestGenerator, "--verification-model", ollamaTestVerifier,
		"--context-tokens", "131072", "--output-tokens", "8192", "--input-micro-usd-per-million-tokens", "0", "--output-micro-usd-per-million-tokens", "0", "--max-cost-micro-usd", "0",
		"--declare-remote-route", "--declare-ollama-cloud-signin", "--specialists", "none"})
	if setup.code != initExitDone {
		t.Fatalf("setup: exit=%d\n%s\n%s", setup.code, setup.stdout, setup.stderr)
	}
	return transport
}

// Through a model service on a loopback address, here the Ollama app's
// sign-in route, the runs of a codebase review go one at a time however
// many workers are allowed; through a hosted route the same plan sends up
// to three at once. Both are measured by the requests in flight.
func TestCodebaseRunsGoOneAtATimeThroughALoopbackService(t *testing.T) {
	codebaseWithWorkers(t, maxConcurrentSpecialists)
	measure := func(t *testing.T, checkout string, transport *remoteModelTransport) int {
		t.Helper()
		flight := &codebaseInFlight{want: maxConcurrentSpecialists}
		transport.otherFiles, transport.targetHook = true, flight.hook
		_, stdout, stderr := runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "1", "--no-reuse")
		if result := codebaseTestResult(t, stdout); result.Stop != nil || codebaseTestRequests(transport, "target_candidate_generation") != 3 {
			t.Fatalf("requests %v\n%s\n%s", transport.requests, stdout, stderr)
		}
		flight.mu.Lock()
		defer flight.mu.Unlock()
		return flight.most
	}
	t.Run("loopback", func(t *testing.T) {
		checkout := codebaseUnitsCheckout(t)
		if most := measure(t, checkout, codebaseSigninSetup(t, checkout)); most != 1 {
			t.Fatalf("%d runs at once through a loopback service", most)
		}
	})
	t.Run("hosted", func(t *testing.T) {
		checkout := codebaseUnitsCheckout(t)
		latestChangeSetup(t, checkout)
		if most, want := measure(t, checkout, latestFixtureTransport(t)), min(3, codebaseWorkers, maxConcurrentSpecialists); most != want {
			t.Fatalf("%d runs at once through a hosted route, want %d", most, want)
		}
	})
}

// With three runs at once the cost cap still holds: under a cap that fits
// two runs' reservations no third runs beside them, and the review spends
// within it.
func TestTheCostCapHoldsWithThreeRunsAtOnce(t *testing.T) {
	codebaseWithWorkers(t, maxConcurrentSpecialists)
	checkout := codebaseUnitsCheckout(t)
	_, store := codebasePricedSetup(t, checkout)
	latestFixtureTransport(t)
	_, _, stderr := runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "0.01")
	match := regexp.MustCompile(`give --max-cost (\d+\.\d\d) or more`).FindStringSubmatch(strings.Join(strings.Fields(stderr), " "))
	if match == nil {
		t.Fatalf("no refusal:\n%s", stderr)
	}
	limit, err := spending.ParseUSD(match[1])
	if err != nil {
		t.Fatal(err)
	}
	given := strings.TrimPrefix(spending.FormatUSD(limit*2), "$")
	transport := latestFixtureTransport(t)
	transport.otherFiles = true
	flight := codebaseInFlight{want: maxConcurrentSpecialists}
	transport.targetHook = flight.hook
	_, stdout, stderr := runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", given)
	result := codebaseTestResult(t, stdout)
	if flight.most != 2 || codebaseLedgerSum(t, store) > limit*2 || result.SpentMicroUSD > limit*2 {
		t.Fatalf("%d at once, spent %d of %d\n%s\n%s", flight.most, result.SpentMicroUSD, limit*2, stdout, stderr)
	}
}

// Ctrl-C with runs in flight cancels them and starts no other.
func TestCancelStopsTheRunsInFlight(t *testing.T) {
	codebaseWithWorkers(t, maxConcurrentSpecialists)
	checkout := codebaseUnitsCheckout(t)
	latestChangeSetup(t, checkout)
	input, closer := io.Pipe()
	previous := reviewChecksInput
	reviewChecksInput = input
	t.Cleanup(func() { reviewChecksInput = previous })
	transport := latestFixtureTransport(t)
	transport.otherFiles = true
	transport.targetHook = func(ctx context.Context, unit string) {
		_ = closer.Close()
		<-ctx.Done()
	}
	code, stdout, stderr := runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "1", "--stop-on-stdin-close", "--specialists", "security_probe")
	result := codebaseTestResult(t, stdout)
	if code != 3 || result.Stop == nil || result.Stop.Reason != codebaseStopCanceled || codebaseTestRequests(transport, "target_candidate_generation") > maxConcurrentSpecialists {
		t.Fatalf("exit=%d requests=%v\n%s\n%s", code, transport.requests, stdout, stderr)
	}
	if result.Units[2].State != codebaseUnitLeftOut {
		t.Fatalf("units %+v", result.Units)
	}
}
