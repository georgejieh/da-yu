package main

import (
	"bufio"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/georgejieh/da-yu/internal/filelock"
	"github.com/georgejieh/da-yu/internal/reviewapp"
	"github.com/georgejieh/da-yu/localreview"
	"github.com/georgejieh/da-yu/reviewcontext"
	"github.com/georgejieh/da-yu/spending"
)

func (p askPage) summary() reviewapp.SummaryView {
	p.t.Helper()
	var view reviewapp.SummaryView
	p.decode(p.send(http.MethodGet, "/api/codebase/summary", nil, http.StatusOK), &view)
	return view
}

func (p askPage) startSummary(work string, request reviewapp.SummaryRequest) (id string) {
	p.t.Helper()
	var job struct{ ID string }
	p.decode(p.send(http.MethodPost, "/api/codebase/summary/"+work, request, http.StatusCreated), &job)
	return job.ID
}

// estimateSummary estimates the summary and checks that the estimate does not
// keep the write lock.
func (p askPage) estimateSummary(request reviewapp.SummaryRequest) reviewapp.SummaryEstimate {
	p.t.Helper()
	var job struct{ Result *reviewapp.SummaryEstimate }
	p.decode(p.send(http.MethodGet, "/api/codebase/summary/estimates/"+p.startSummary("estimates", request), nil, http.StatusOK), &job)
	if job.Result == nil || (job.Result.ID == "") != (job.Result.Code != 0) || (job.Result.Problem == "") != (job.Result.Code == 0) {
		p.t.Fatalf("estimate %+v", job.Result)
	}
	p.summaryUnlocked()
	return *job.Result
}

func (p askPage) summaryResult(id string) reviewapp.SummaryResult {
	p.t.Helper()
	var job struct{ Result *reviewapp.SummaryResult }
	p.decode(p.send(http.MethodGet, "/api/codebase/summary/writes/"+id, nil, http.StatusOK), &job)
	if job.Result == nil {
		p.t.Fatal("the summary did not end")
	}
	return *job.Result
}

func (p askPage) writeSummary(request reviewapp.SummaryRequest) reviewapp.SummaryResult {
	p.t.Helper()
	return p.summaryResult(p.startSummary("writes", request))
}

func (p askPage) summaryUnlocked() {
	p.t.Helper()
	lock, err := filelock.Acquire(filepath.Join(p.dir, summaryWriteLockName))
	if err != nil {
		p.t.Fatalf("the write lock was not released: %v", err)
	}
	_ = lock.Close()
}

// A front end shows no summary, estimates one without sending anything, and
// writes the one estimated with its cap or a lower one. It then shows the
// text, and whether a review of HEAD gets it.
func TestTheWebServerWritesTheSummaryItEstimated(t *testing.T) {
	checkout := latestChangeCheckout(t)
	commitFiles(t, checkout, map[string]string{summarySteeringPath: "# Notes\n"})
	head := checkoutGit(t, checkout, "rev-parse", "HEAD")
	dir, store := codebasePricedSetup(t, checkout)
	transport := latestFixtureTransport(t)
	page := newAskPage(t, checkout, dir)
	if got := page.summary(); got.State != reviewapp.SummaryNone || got.Code != 0 || got.Sentence != "No summary is kept for HEAD or an earlier commit." || len(got.Sections) != 0 {
		t.Fatalf("none %+v", got)
	}
	request := reviewapp.SummaryRequest{Note: "For a new maintainer."}
	estimate := page.estimateSummary(request)
	cost := estimate.Cost
	if estimate.Commit != head || estimate.Destination == "" || !strings.HasPrefix(estimate.Scope, "One request of ") || cost.Requests != 1 || cost.Retries != 1 || cost.CapMicroUSD == nil || cost.CapGiven || cost.Free || cost.ExpectedMicroUSD == 0 {
		t.Fatalf("estimate %+v", estimate)
	}
	if again := page.estimateSummary(request); again.ID != estimate.ID {
		t.Fatalf("ID %s, then %s", estimate.ID, again.ID)
	}
	request.EstimateID, request.MaxCostMicroUSD = estimate.ID, micro(*cost.CapMicroUSD-1)
	result := page.writeSummary(request)
	if result.Code != 0 || result.Problem != "" || result.Requests != 1 || result.CostMicroUSD == 0 || !result.CostKnown || len(transport.requests) != 1 || !strings.Contains(transport.payloads[0], "For a new maintainer.") {
		t.Fatalf("result %+v, requests %v", result, transport.requests)
	}
	if entries := spendingMonthEntries(t, store); len(entries) != 1 || entries[0].CostMicroUSD != result.CostMicroUSD {
		t.Fatalf("entries %+v", entries)
	}
	page.summaryUnlocked()
	page.send(http.MethodPost, "/api/codebase/summary/writes", request, http.StatusConflict)

	shown := page.summary()
	if shown.State != reviewapp.SummaryUsed || shown.Reason != "" || shown.Sentence != "A review of HEAD gets this summary." || shown.Commit != head || shown.Model != "gemma4:31b" || shown.WrittenAt.IsZero() || *shown.FilesChangedSince != 0 {
		t.Fatalf("shown %+v", shown)
	}
	if first := shown.Sections[0]; first.Title != "Overview" || first.Statements[0].Text != "Package p divides by its argument." || first.Statements[0].Cites[0].Path == "" || !strings.Contains(strings.Join(shown.Details, "\n"), "Dropped from the model's answers: 1 statement") {
		t.Fatalf("shown %+v", shown)
	}
	commitFiles(t, checkout, map[string]string{summarySteeringPath: "# Other notes\n"})
	if shown := page.summary(); shown.State != reviewapp.SummaryLeftOut || shown.Reason != localreview.CodebaseSummarySteeringChanged || len(shown.Sections) == 0 ||
		shown.Sentence != "A review of HEAD gets no summary: "+summarySteeringPath+" or .da-yu/ignore changed since "+initShort(head)+"." {
		t.Fatalf("left out %+v", shown)
	}
	page.private()
}

// An index built again from nothing gives the estimate of the same commit the
// same ID, so a start is not refused for it.
func TestTheSummaryEstimateIDDoesNotDependOnTheIndex(t *testing.T) {
	checkout := summarySplitCheckout(t)
	dir, _ := codebasePricedSetup(t, checkout)
	request := reviewapp.SummaryRequest{Note: "For a new maintainer."}
	first := serviceSummaryEstimate(t.Context(), checkout, request)
	if first.ID == "" {
		t.Fatalf("estimate %+v", first)
	}
	for range 3 {
		index := filepath.Join(dir, "index")
		if entries, err := os.ReadDir(index); err != nil || len(entries) == 0 {
			t.Fatalf("no index: %v", err)
		}
		if err := os.RemoveAll(index); err != nil {
			t.Fatal(err)
		}
		if again := serviceSummaryEstimate(t.Context(), checkout, request); again.ID != first.ID {
			t.Fatalf("ID %s, then %s", first.ID, again.ID)
		}
	}
}

// The page says for each reason why a review of HEAD does not get the kept
// summary, and shows its text when there is one.
func TestTheSummaryViewSaysWhyItIsLeftOut(t *testing.T) {
	record := reviewcontext.SummaryRecord{Commit: strings.Repeat("c", 40), Model: "m", Sections: []reviewcontext.SummaryRecordSection{{ID: "overview", Statements: []reviewcontext.SummaryRecordStatement{{Text: "It divides."}}}}}
	for reason, want := range map[string]string{
		localreview.CodebaseSummaryModulesChanged:   "the modules changed since cccccccccccc.",
		localreview.CodebaseSummaryModulesNotListed: "the map lists only some modules, so changes to them since cccccccccccc cannot be ruled out.",
		localreview.CodebaseSummarySteeringChanged:  ".da-yu/codebase.md or .da-yu/ignore changed since cccccccccccc.",
		localreview.CodebaseSummaryNotCountedInTime: "the files changed since cccccccccccc could not be counted in time.",
		localreview.CodebaseSummaryNotChecked:       "Git could not compare cccccccccccc with the commit it was selected for.",
		localreview.CodebaseSummaryNoStatements:     "the summary written for cccccccccccc has no statement.",
	} {
		got := appSummaryView(storedSummary{found: true, record: record, leftOut: reason}, "")
		if got.State != reviewapp.SummaryLeftOut || got.Reason != reason || got.Sentence != "A review of HEAD gets no summary: "+want || len(got.Sections) != 1 {
			t.Errorf("%s: %+v", reason, got)
		}
	}
	got := appSummaryView(storedSummary{leftOut: localreview.CodebaseSummaryNotChecked, unreadable: 2, notRead: 3}, "")
	if got.State != reviewapp.SummaryLeftOut || got.Sentence != "A review of HEAD gets no summary: the kept summaries could not be checked." || got.Commit != "" || strings.Join(got.Details, "|") != "Kept summaries that could not be read were skipped: 2.|Kept summaries that were not read: 3." {
		t.Errorf("not checked %+v", got)
	}
}

// Text of the model and the repository reaches the page without control or
// format characters, and without the path of the checkout.
func TestTheSummaryViewIsSafeToShow(t *testing.T) {
	checkout := filepath.Join(t.TempDir(), "a-folder-of-its-own")
	const hostile, safe = "a\x1b]0;x\x07\u202eb", "a?]0;x??b"
	record := reviewcontext.SummaryRecord{Commit: strings.Repeat("c", 40), Model: hostile, Sections: []reviewcontext.SummaryRecordSection{{ID: "overview", Statements: []reviewcontext.SummaryRecordStatement{{
		Text: hostile + " " + checkout, Cites: []reviewcontext.SummaryRecordCitation{{Kind: "file", Label: hostile, Path: hostile}},
	}}}}}
	got := appSummaryView(storedSummary{found: true, record: record, filesChangedSince: new(int)}, checkout)
	if s := got.Sections[0].Statements[0]; got.Model != safe || s.Text != safe+" this repository" || s.Cites[0].Label != safe || s.Cites[0].Path != safe {
		t.Fatalf("shown %+v", got)
	}
}

// A write sends nothing when it names no estimate, another summary than the
// one estimated, no cost cap or a higher one.
func TestTheWebServerWritesOnlyTheSummaryEstimated(t *testing.T) {
	checkout := latestChangeCheckout(t)
	dir, _ := codebasePricedSetup(t, checkout)
	transport := latestFixtureTransport(t)
	page := newAskPage(t, checkout, dir)
	estimate := page.estimateSummary(reviewapp.SummaryRequest{})
	limit := *estimate.Cost.CapMicroUSD
	refused := func(name string, request reviewapp.SummaryRequest, changed bool, want string) {
		t.Helper()
		if got := page.writeSummary(request); got.Code != 2 || got.EstimateChanged != changed || !strings.Contains(got.Problem, want) || !strings.Contains(got.Problem, "Nothing was sent.") || got.Requests != 0 || len(transport.requests) != 0 {
			t.Fatalf("%s: %+v, requests %v", name, got, transport.requests)
		}
		page.summaryUnlocked()
	}
	page.send(http.MethodPost, "/api/codebase/summary/writes", reviewapp.SummaryRequest{MaxCostMicroUSD: &limit}, http.StatusBadRequest)
	if got := serviceWriteSummary(t.Context(), page.checkout, reviewapp.SummaryRequest{MaxCostMicroUSD: &limit}); !got.EstimateChanged || got.Code != 2 {
		t.Fatalf("no ID: %+v", got)
	}
	refused("no cap", reviewapp.SummaryRequest{EstimateID: estimate.ID}, false, "names no cost cap")
	refused("a higher cap", reviewapp.SummaryRequest{EstimateID: estimate.ID, MaxCostMicroUSD: micro(limit + 1)}, false, "higher")
	refused("a cap below the first request", reviewapp.SummaryRequest{EstimateID: estimate.ID, MaxCostMicroUSD: micro(1)}, false, "does not allow the first request")
	refused("another note", reviewapp.SummaryRequest{Note: "Other.", EstimateID: estimate.ID, MaxCostMicroUSD: &limit}, true, "no longer the one estimated")
	noted := page.estimateSummary(reviewapp.SummaryRequest{Note: "One."})
	refused("another note of the same length", reviewapp.SummaryRequest{Note: "Two.", EstimateID: noted.ID, MaxCostMicroUSD: noted.Cost.CapMicroUSD}, true, "no longer the one estimated")
	refused("an unknown ID", reviewapp.SummaryRequest{EstimateID: "x-y", MaxCostMicroUSD: &limit}, true, "no longer the one estimated")
	refused("a cap added to the ID", reviewapp.SummaryRequest{EstimateID: estimate.ID + "-90000000", MaxCostMicroUSD: micro(90_000_000)}, true, "no longer the one estimated")

	low := page.estimateSummary(reviewapp.SummaryRequest{MaxCostMicroUSD: micro(10_000)})
	if low.Code != 2 || low.NeedsCapMicroUSD <= 10_000 || strings.Contains(low.Problem, "--max-cost") || !strings.Contains(low.Problem, "Get an estimate with a cap of "+spending.FormatUSD(low.NeedsCapMicroUSD)+" or more.") {
		t.Fatalf("a low cap: %+v", low)
	}
	if got := page.estimateSummary(reviewapp.SummaryRequest{MaxCostMicroUSD: micro(spending.MaxLimitMicroUSD + 1)}); got.Code != 2 || !strings.Contains(got.Problem, "can be at most") {
		t.Fatalf("a cap over the limit: %+v", got)
	}
	given := page.estimateSummary(reviewapp.SummaryRequest{MaxCostMicroUSD: micro(1_000_000)})
	if !given.Cost.CapGiven || *given.Cost.CapMicroUSD != 1_000_000 {
		t.Fatalf("a given cap: %+v", given)
	}

	commitFiles(t, checkout, map[string]string{"later.go": "package p\n\nfunc Later() {}\n"})
	refused("another commit", reviewapp.SummaryRequest{EstimateID: estimate.ID, MaxCostMicroUSD: &limit}, true, "no longer the one estimated")

	t.Setenv("DA_YU_PROVIDER_REMOTE_TEST", "")
	if got := page.estimateSummary(reviewapp.SummaryRequest{}); got.Code != 3 || got.Problem != "No API key is set for DA_YU_PROVIDER_REMOTE_TEST. Nothing was sent." || got.Hint != "yu keys set DA_YU_PROVIDER_REMOTE_TEST" {
		t.Fatalf("no key: %+v", got)
	}
	page.private()
}

// The command and the page do not write at once, whichever starts first, and
// neither does the page estimate while a summary is written.
func TestOneSummaryIsWrittenAtATime(t *testing.T) {
	checkout := latestChangeCheckout(t)
	dir, _ := codebasePricedSetup(t, checkout)
	transport := latestFixtureTransport(t)
	page := newAskPage(t, checkout, dir)
	const busy = "Another codebase summary with this setup is being estimated or written, or waits for its answer in a terminal. Nothing was sent."
	estimate := page.estimateSummary(reviewapp.SummaryRequest{})
	request := reviewapp.SummaryRequest{EstimateID: estimate.ID, MaxCostMicroUSD: estimate.Cost.CapMicroUSD}

	asked, release := make(chan struct{}, 1), make(chan struct{})
	transport.summaryHook = func(string) {
		asked <- struct{}{}
		<-release
	}
	id := page.startSummary("writes", request)
	<-asked
	if code, stdout, stderr := runSummaryCommand(t, checkout, "--max-cost", "1"); code != 2 || stdout != "" || !initHas(stderr, busy) {
		t.Fatalf("the command while the page writes: exit=%d\n%s", code, stderr)
	}
	release <- struct{}{}
	if got := page.summaryResult(id); got.Code != 0 {
		t.Fatalf("the page: %+v", got)
	}

	ended := make(chan int, 1)
	go func() {
		var out, errs strings.Builder
		ended <- run([]string{"codebase", "summary", "--max-cost", "1"}, &out, &errs)
	}()
	<-asked
	if got := page.startSummary("estimates", reviewapp.SummaryRequest{}); got == "" {
		t.Fatal("no estimate")
	} else if answer := page.send(http.MethodGet, "/api/codebase/summary/estimates/"+got, nil, http.StatusOK); !strings.Contains(answer, busy) {
		t.Fatalf("an estimate while the command writes: %s", answer)
	}
	if got := serviceWriteSummary(t.Context(), page.checkout, request); got.Code != 2 || !strings.HasPrefix(got.Problem, busy) || got.EstimateChanged {
		t.Fatalf("a write while the command writes: %+v", got)
	}
	close(release)
	if code := <-ended; code != 0 || len(transport.requests) != 2 {
		t.Fatalf("the command: exit=%d requests=%v", code, transport.requests)
	}
	page.summaryUnlocked()
}

// A write that fails or is stopped says what it sent and keeps the summary
// kept before. Closing the server waits for the write to end.
func TestAFailedOrStoppedSummaryKeepsTheOldOne(t *testing.T) {
	checkout := latestChangeCheckout(t)
	dir, store := codebasePricedSetup(t, checkout)
	old := writeTestSummary(t, checkout)
	path := filepath.Join(dir, summaryFolder, "summary-"+old.Commit[:12]+".json")
	kept, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	transport := latestFixtureTransport(t)
	page := newAskPage(t, checkout, dir)
	start := func() string {
		t.Helper()
		estimate := page.estimateSummary(reviewapp.SummaryRequest{})
		return page.startSummary("writes", reviewapp.SummaryRequest{EstimateID: estimate.ID, MaxCostMicroUSD: estimate.Cost.CapMicroUSD})
	}
	unchanged := func(name string) {
		t.Helper()
		if now, err := os.ReadFile(path); err != nil || string(now) != string(kept) {
			t.Fatalf("%s: the kept summary changed: %v", name, err)
		}
		page.summaryUnlocked()
	}
	transport.summaryAnswer = summaryUncitedAnswer
	if got := page.summaryResult(start()); got.Code != 1 || got.Requests != 1 || got.CostMicroUSD == 0 || !strings.Contains(got.Problem, "kept no statement") || !strings.Contains(got.Problem, "no summary was kept") {
		t.Fatalf("failed %+v", got)
	}
	unchanged("failed")

	transport.summaryAnswer = nil
	asked, release := make(chan struct{}, 1), make(chan struct{})
	transport.summaryHook = func(string) {
		asked <- struct{}{}
		<-release
	}
	id := start()
	<-asked
	page.send(http.MethodPost, "/api/codebase/summary/writes/"+id+"/cancel", nil, http.StatusAccepted)
	release <- struct{}{}
	if got := page.summaryResult(id); got.Code == 0 || got.Problem == "" {
		t.Fatalf("stopped %+v", got)
	}
	unchanged("stopped")
	if view := page.summary(); view.State != reviewapp.SummaryUsed || view.Commit != old.Commit {
		t.Fatalf("shown %+v", view)
	}
	page.private()

	before := len(spendingMonthEntries(t, store))
	start()
	<-asked
	page.stopServer()
	select {
	case <-page.serverStopped:
		t.Fatal("the server closed while a summary was written")
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	<-page.serverStopped
	unchanged("closed")
	if entries := spendingMonthEntries(t, store); len(entries) != before+1 {
		t.Fatalf("the spend of the stopped summary was not recorded: %+v", entries)
	}
}

const summaryPromptHelper = "DA_YU_TEST_SUMMARY_PROMPT"

// TestSummaryPromptHelperProcess is the command that waits at its question
// in TestAKilledPromptLeavesNoSummaryLock.
func TestSummaryPromptHelperProcess(t *testing.T) {
	checkout := os.Getenv(summaryPromptHelper)
	if checkout == "" {
		t.Skip("runs as a child process")
	}
	latestFixtureTransport(t)
	codebaseConsentTerminal(t, "")
	reviewChecksInput = os.Stdin
	t.Chdir(checkout)
	run([]string{"codebase", "summary"}, os.Stdout, os.Stderr)
}

// The command holds the lock while its question is open, and it is free when
// the process ends without an answer.
func TestAKilledPromptLeavesNoSummaryLock(t *testing.T) {
	checkout := latestChangeCheckout(t)
	dir, _ := codebasePricedSetup(t, checkout)
	latestFixtureTransport(t)
	page := newAskPage(t, checkout, dir)
	command := exec.Command(os.Args[0], "-test.run=^TestSummaryPromptHelperProcess$")
	command.Env = append(os.Environ(), summaryPromptHelper+"="+checkout)
	answer, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer answer.Close()
	output, err := command.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	heard, question := bufio.NewReader(output), ""
	for !strings.Contains(question, "Start? (y/N):") {
		b, err := heard.ReadByte()
		if err != nil {
			_ = command.Wait()
			t.Fatalf("the command ended before its question: %v\n%s", err, question)
		}
		question += string(b)
	}
	if got := serviceSummaryEstimate(t.Context(), page.checkout, reviewapp.SummaryRequest{}); got.Code != 2 || !strings.Contains(got.Problem, "waits for its answer in a terminal") {
		t.Errorf("an estimate at an open question: %+v", got)
	}
	_ = command.Process.Kill()
	_ = command.Wait()
	page.estimateSummary(reviewapp.SummaryRequest{})
}

// A summary that failed says what it cost once: the apps from the result's
// figures, and the command in its text.
func TestAFailedSummarySaysItsCostOnce(t *testing.T) {
	checkout := latestChangeCheckout(t)
	dir, store := codebasePricedSetup(t, checkout)
	transport := latestFixtureTransport(t)
	page := newAskPage(t, checkout, dir)
	folder := filepath.Join(dir, summaryFolder)
	transport.summaryAnswer = summaryUncitedAnswer
	last := func() string {
		entries := spendingMonthEntries(t, store)
		return spending.FormatUSD(entries[len(entries)-1].CostMicroUSD)
	}
	write := func() reviewapp.SummaryResult {
		t.Helper()
		estimate := page.estimateSummary(reviewapp.SummaryRequest{})
		return page.writeSummary(reviewapp.SummaryRequest{EstimateID: estimate.ID, MaxCostMicroUSD: estimate.Cost.CapMicroUSD})
	}
	if got := write(); got.Requests != 1 || got.CostMicroUSD == 0 || strings.Contains(got.Problem, "$") || !strings.Contains(got.Problem, "Stopped after 1 of 1 requests; no summary was kept.") {
		t.Errorf("no statement: %+v", got)
	}
	if code, _, stderr := runSummaryCommand(t, checkout, "--max-cost", "1"); code == 0 || !initHas(stderr, "Stopped after 1 of 1 requests ("+last()+" spent); no summary was kept.") {
		t.Errorf("the command: exit=%d\n%s", code, stderr)
	}

	// A folder with an entry where the summary belongs cannot be replaced.
	transport.summaryAnswer = nil
	head := checkoutGit(t, checkout, "rev-parse", "HEAD")
	transport.summaryHook = func(string) {
		if err := os.MkdirAll(filepath.Join(folder, "summary-"+head[:12]+".json", "entry"), 0o700); err != nil {
			t.Error(err)
		}
	}
	if got := write(); got.Code != 1 || got.Requests != 1 || got.CostMicroUSD == 0 || !strings.Contains(got.Problem, "could not be kept") || strings.Contains(got.Problem, "$") {
		t.Errorf("not kept: %+v", got)
	}
	if code, _, stderr := runSummaryCommand(t, checkout, "--max-cost", "1"); code != 1 || !initHas(stderr, "could not be kept") || !initHas(stderr, "1 request was sent and cost "+last()+".") {
		t.Errorf("the command: exit=%d\n%s", code, stderr)
	}
}
