package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/georgejieh/da-yu/internal/fileauthority"
	"github.com/georgejieh/da-yu/internal/filelock"
	"github.com/georgejieh/da-yu/internal/gateway"
	"github.com/georgejieh/da-yu/internal/reviewapp"
	"github.com/georgejieh/da-yu/spending"
)

// codebaseService estimates and starts codebase reviews of one checkout as a
// front end does. The process stays in another folder than the checkout.
type codebaseService struct {
	t             *testing.T
	checkout, dir string
	transport     *remoteModelTransport
}

func newCodebaseService(t *testing.T, checkout, dir string) codebaseService {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(checkout)
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	transport := latestFixtureTransport(t)
	transport.otherFiles, transport.promptTokens = true, 30_000
	return codebaseService{t, resolved, dir, transport}
}

func (s codebaseService) request() reviewapp.ReviewRequest {
	return reviewapp.ReviewRequest{Kind: reviewapp.KindCodebase, Checks: "skip"}
}

// unlocked fails the test when the setup's lock is held.
func (s codebaseService) unlocked(name string) {
	s.t.Helper()
	lock, err := filelock.Acquire(filepath.Join(s.dir, codebaseRunsLockName))
	if err != nil {
		s.t.Fatalf("%s: the lock was not released: %v", name, err)
	}
	_ = lock.Close()
}

func (s codebaseService) estimate(request reviewapp.ReviewRequest) reviewapp.CodebaseEstimate {
	s.t.Helper()
	sent := len(s.transport.requests)
	estimate := serviceCodebaseEstimate(s.t.Context(), s.checkout, request)
	if len(s.transport.requests) != sent {
		s.t.Fatalf("an estimate sent %v", s.transport.requests[sent:])
	}
	if (estimate.ID == "") != (estimate.Code != 0) || (estimate.Problem == "") != (estimate.Code == 0) || estimate.Code != 0 && !strings.Contains(estimate.Problem, "Nothing was sent.") {
		s.t.Fatalf("estimate %+v", estimate)
	}
	s.unlocked("estimate")
	for _, notice := range estimate.Notices {
		if estimate.Code != 0 && (strings.Contains(notice, "Nothing was sent.") || strings.Contains(notice, "--")) {
			s.t.Fatalf("the refusal %q is a notice too: %q", estimate.Problem, notice)
		}
	}
	return estimate
}

// refused starts request and expects it to send nothing and to say want.
func (s codebaseService) refused(name string, request reviewapp.ReviewRequest, changed bool, want string) {
	s.t.Helper()
	sent := len(s.transport.requests)
	events, result := waitRun(s.t, startServiceReview(s.t.Context(), s.checkout, request))
	for _, event := range events {
		if strings.Contains(event.Text, "Nothing was sent.") || strings.Contains(event.Text, "--") {
			s.t.Fatalf("%s: the refusal is a notice too: %q", name, event.Text)
		}
	}
	if result.Code != 2 || result.Review != nil || result.RecordID != "" || result.EstimateChanged != changed || !strings.Contains(result.Problem, want) || !strings.Contains(result.Problem, "Nothing was sent.") {
		s.t.Fatalf("%s: %+v", name, result)
	}
	if len(s.transport.requests) != sent {
		s.t.Fatalf("%s: sent %v", name, s.transport.requests[sent:])
	}
	s.unlocked(name)
}

func micro(amount uint64) *uint64 { return &amount }

// The cap binds when it is lower than the most with what a stopped review
// spent.
func TestTheCapBindsBelowTheMost(t *testing.T) {
	for _, test := range []struct {
		limit, most, spent uint64
		want               bool
	}{
		{9_400_000, 9_400_000, 0, false},
		{9_399_999, 9_400_000, 0, true},
		{9_500_000, 9_400_000, 200_000, true},
		{9_600_000, 9_400_000, 200_000, false},
		{^uint64(0) - 1, 9_400_000, ^uint64(0), true},
	} {
		if got := capBinds(test.limit, test.most, test.spent); got != test.want {
			t.Errorf("%+v: %v", test, got)
		}
	}
}

// An estimate covers what `yu review --codebase` covers and sends nothing. A
// start with its ID and cap runs that review under the default cap, which
// keeps its stop, and returns the record the review history keeps.
func TestServiceCodebaseReviewStartsFromItsEstimate(t *testing.T) {
	checkout := codebaseUnitsCheckout(t)
	head := checkoutGit(t, checkout, "rev-parse", "HEAD")
	dir, _ := codebasePricedSetup(t, checkout)
	s := newCodebaseService(t, checkout, dir)
	request := s.request()
	estimate := s.estimate(request)
	cost := estimate.Cost
	if estimate.Head != head || estimate.Path != "." || estimate.Units != 3 || estimate.Files != 4 || estimate.Destination == "" || len(estimate.Reviewers) != 1 || estimate.Checks || estimate.Unfinished != nil || estimate.CanStartOver ||
		cost.Requests != 6 || cost.ExpectedMicroUSD == 0 || cost.CapMicroUSD == nil || cost.StopsAtMicroUSD == nil || cost.CapGiven || cost.Free {
		t.Fatalf("estimate %+v", estimate)
	}
	if again := s.estimate(request); again.ID != estimate.ID {
		t.Fatalf("ID %s, then %s", estimate.ID, again.ID)
	}
	var once sync.Once
	var run codebaseRunRecord
	s.transport.targetHook = func(context.Context, string) {
		once.Do(func() {
			folders, _ := filepath.Glob(filepath.Join(dir, codebaseRunsFolder, "*", "run.json"))
			if len(folders) != 1 || readCodebaseRecord(folders[0], &run) != nil {
				t.Errorf("run folders %v", folders)
			}
		})
	}
	request.EstimateID, request.MaxCostMicroUSD = estimate.ID, cost.CapMicroUSD
	_, result := waitRun(t, startServiceReview(t.Context(), s.checkout, request))
	if result.Review == nil || result.Problem != "" || result.Code != 4 || !result.Review.Finished || result.Review.Kind != reviewapp.KindCodebase || result.Review.Head != head || len(result.Review.Findings) == 0 || len(s.transport.requests) != 6 {
		t.Fatalf("result %+v, %d requests", result, len(s.transport.requests))
	}
	if run.Cap != *cost.CapMicroUSD || run.CapGiven {
		t.Fatalf("run.json %+v, want the default cap of %d", run, *cost.CapMicroUSD)
	}
	if history := readReviewHistory(dir); len(history) != 1 || result.RecordID != history[0].ID {
		t.Fatalf("record %q, history %+v", result.RecordID, history)
	}
	s.unlocked("the review")
}

// A start sends nothing unless its ID names the review it would run.
func TestServiceCodebaseReviewRefusesAnotherReviewThanTheEstimated(t *testing.T) {
	checkout := codebaseUnitsCheckout(t)
	dir, store := codebasePricedSetup(t, checkout)
	s := newCodebaseService(t, checkout, dir)
	estimate := s.estimate(s.request())
	start := s.request()
	start.EstimateID, start.MaxCostMicroUSD = estimate.ID, estimate.Cost.CapMicroUSD
	for name, change := range map[string]func(*reviewapp.ReviewRequest){
		"no ID":           func(r *reviewapp.ReviewRequest) { r.EstimateID = "" },
		"unknown ID":      func(r *reviewapp.ReviewRequest) { r.EstimateID = strings.Repeat("0", 64) },
		"ID with a cap":   func(r *reviewapp.ReviewRequest) { r.EstimateID += "-5000000" },
		"ID with no cap":  func(r *reviewapp.ReviewRequest) { r.EstimateID += "-" },
		"another note":    func(r *reviewapp.ReviewRequest) { r.Note = "Look at errors." },
		"another folder":  func(r *reviewapp.ReviewRequest) { r.Path = "src" },
		"another limit":   func(r *reviewapp.ReviewRequest) { r.MaxUnits = 2 },
		"starting over":   func(r *reviewapp.ReviewRequest) { r.Fresh = true },
		"checks that run": func(r *reviewapp.ReviewRequest) { r.Checks = "run" },
	} {
		request := start
		change(&request)
		s.refused(name, request, true, estimateChangedText)
	}
	checkoutGit(t, checkout, "commit", "-q", "--allow-empty", "-m", "moved")
	s.refused("HEAD moved", start, true, estimateChangedText)
	if entries := spendingMonthEntries(t, store); len(entries) != 0 {
		t.Fatalf("ledger entries %+v", entries)
	}
	if history := readReviewHistory(dir); len(history) != 0 {
		t.Fatalf("history %+v", history)
	}
}

// A start takes the estimate's cap or a lower one that allows the first run.
func TestServiceCodebaseReviewNeverRaisesTheCap(t *testing.T) {
	checkout := codebaseUnitsCheckout(t)
	dir, _ := codebasePricedSetup(t, checkout)
	s := newCodebaseService(t, checkout, dir)
	byDefault := s.estimate(s.request())
	request := s.request()
	request.MaxCostMicroUSD = micro(5_000_000)
	given := s.estimate(request)
	if given.ID == byDefault.ID || !given.Cost.CapGiven || *given.Cost.CapMicroUSD != 5_000_000 || given.Cost.StopsAtMicroUSD != nil {
		t.Fatalf("estimate %+v", given)
	}
	for _, estimate := range []reviewapp.CodebaseEstimate{byDefault, given} {
		start := s.request()
		start.EstimateID = estimate.ID
		s.refused("no cap", start, false, "The start names no cost cap.")
		start.MaxCostMicroUSD = micro(*estimate.Cost.CapMicroUSD + 1)
		s.refused("a higher cap", start, false, "The cost cap is higher than")
		start.MaxCostMicroUSD = micro(1)
		s.refused("a cap below the first run", start, false, "does not allow the next run")
	}
	request.MaxCostMicroUSD = micro(1)
	low := s.estimate(request)
	if low.Code != 2 || low.NeedsCapMicroUSD <= 1 || low.Units != 3 {
		t.Fatalf("estimate under a low cap %+v", low)
	}
	request.MaxCostMicroUSD = micro(low.NeedsCapMicroUSD)
	if enough := s.estimate(request); enough.Code != 0 {
		t.Fatalf("estimate at the cap named %+v", enough)
	}
	request.MaxCostMicroUSD = micro(spending.MaxLimitMicroUSD + 1)
	if refused := s.estimate(request); refused.Code != 2 {
		t.Fatalf("estimate over the highest cap %+v", refused)
	}
	start := s.request()
	start.EstimateID, start.MaxCostMicroUSD = given.ID, micro(low.NeedsCapMicroUSD)
	_, result := waitRun(t, startServiceReview(t.Context(), s.checkout, start))
	var run codebaseRunRecord
	if err := readCodebaseRecord(filepath.Join(codebaseTestRunPath(t, dir), "run.json"), &run); err != nil || run.Cap != low.NeedsCapMicroUSD || !run.CapGiven || result.Review == nil || result.Review.Finished {
		t.Fatalf("run.json %+v (%v), result %+v", run, err, result)
	}
}

// A token ratio that rises after the estimate makes the requests cost more,
// so the start is refused; one that falls does not, since the estimate kept
// its own.
func TestServiceCodebaseReviewRefusesARaisedTokenRatio(t *testing.T) {
	checkout := codebaseUnitsCheckout(t)
	dir, _ := codebasePricedSetup(t, checkout)
	latestFixtureTransport(t).otherFiles = true
	if _, stdout, stderr := runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "5"); !codebaseTestResult(t, stdout).Complete {
		t.Fatalf("first review:\n%s\n%s", stdout, stderr)
	}
	path := tokenRatiosPath(filepath.Join(dir, "routes.json"))
	learned := tokenRatioRoutes(loadTokenRatios(path))
	if len(learned) == 0 {
		t.Fatal("the first review learned no ratio")
	}
	learn := func(perThousand uint64) {
		for index := range learned {
			learned[index].InputBytes, learned[index].InputTokens = 100_000, 100*perThousand
		}
		tokens := gateway.NewTokenEstimator()
		restoreTokenRatios(tokens, learned)
		saveTokenRatios(t.Context(), path, tokens)
	}
	if err := os.Remove(filepath.Join(dir, summaryFolder, codebaseSizingName)); err != nil {
		t.Fatal(err)
	}
	learn(500)
	s := newCodebaseService(t, checkout, dir)
	estimate := s.estimate(s.request())
	learn(400)
	if again := s.estimate(s.request()); again.ID != estimate.ID {
		t.Fatal("a lower ratio changed the estimate")
	}
	learn(900)
	start := s.request()
	start.EstimateID, start.MaxCostMicroUSD = estimate.ID, estimate.Cost.CapMicroUSD
	s.refused("a raised ratio", start, true, estimateChangedText)
}

// The estimate of a review that stopped says what it did and spent, and the
// cap it needs. The start continues it, unless its run folder changed since
// the estimate. One that cannot be continued can be started over.
func TestServiceCodebaseReviewContinuesAStoppedReview(t *testing.T) {
	checkout, dir, store := codebaseStoppedAfterOneUnit(t)
	s := newCodebaseService(t, checkout, dir)
	stopped := s.estimate(s.request())
	if stopped.Code != 2 || stopped.NeedsCapMicroUSD <= *stopped.Cost.CapMicroUSD || stopped.Unfinished == nil || stopped.Unfinished.UnitsDone != 1 || !stopped.Unfinished.SpentExact || stopped.Unfinished.SpentMicroUSD != codebaseLedgerSum(t, store) {
		t.Fatalf("estimate %+v", stopped)
	}
	request := s.request()
	request.MaxCostMicroUSD = micro(5_000_000)
	estimate := s.estimate(request)
	start := request
	start.EstimateID = estimate.ID

	path := codebaseTestRunPath(t, dir)
	aside := filepath.Join(t.TempDir(), "run")
	if err := os.Rename(path, aside); err != nil {
		t.Fatal(err)
	}
	s.refused("the run folder is gone", start, true, estimateChangedText)
	if err := os.Rename(aside, path); err != nil {
		t.Fatal(err)
	}

	runFile := filepath.Join(path, "run.json")
	kept, err := readProtectedFile(runFile, fileauthority.MaxProtectedWriteBytes)
	if err != nil {
		t.Fatal(err)
	}
	write := func(content []byte) {
		t.Helper()
		if err := fileauthority.ReplaceProtectedFile(t.Context(), runFile, content, fileauthority.MaxProtectedWriteBytes, nil); err != nil {
			t.Fatal(err)
		}
	}
	write([]byte("{"))
	s.refused("the run folder cannot be read", start, false, "cannot be continued")
	broken := s.estimate(request)
	if broken.Code != 2 || !broken.CanStartOver || strings.Contains(broken.Problem, "--fresh") {
		t.Fatalf("estimate %+v", broken)
	}
	fresh := request
	fresh.Fresh = true
	if over := s.estimate(fresh); over.Code != 0 || over.Unfinished != nil {
		t.Fatalf("estimate of starting over %+v", over)
	}
	write(kept)

	_, result := waitRun(t, startServiceReview(t.Context(), s.checkout, start))
	if result.Review == nil || !result.Review.Finished || len(s.transport.requests) != 4 || result.Review.CostMicroUSD <= stopped.Unfinished.SpentMicroUSD {
		t.Fatalf("result %+v, %d requests", result, len(s.transport.requests))
	}
}

// The start of a review can meet its cap after one unit. Another estimate
// with no cap then takes the cap of that review and names the one that lets
// it go on, which continues it.
func TestServiceCodebaseReviewStoppedAtTheCapGoesOnUnderTheCapNamed(t *testing.T) {
	checkout := codebaseUnitsCheckout(t)
	dir, _ := codebasePricedSetup(t, checkout)
	s := newCodebaseService(t, checkout, dir)
	request := s.request()
	request.MaxCostMicroUSD = micro(1)
	request.MaxCostMicroUSD = micro(s.estimate(request).NeedsCapMicroUSD)
	start := request
	start.EstimateID = s.estimate(request).ID
	_, first := waitRun(t, startServiceReview(t.Context(), s.checkout, start))
	if first.Review == nil || first.Review.Finished || first.Review.Codebase.Stop != codebaseStopCap || first.Review.Codebase.UnitsFinished != 1 {
		t.Fatalf("result %+v", first)
	}
	sent := len(s.transport.requests)

	stopped := s.estimate(s.request())
	if stopped.Code != 2 || stopped.Unfinished == nil || stopped.Unfinished.UnitsDone != 1 || *stopped.Cost.CapMicroUSD != *request.MaxCostMicroUSD || stopped.NeedsCapMicroUSD <= *request.MaxCostMicroUSD {
		t.Fatalf("estimate with no cap %+v", stopped)
	}
	enough := s.request()
	enough.MaxCostMicroUSD = micro(stopped.NeedsCapMicroUSD)
	estimate := s.estimate(enough)
	if estimate.Code != 0 || estimate.Unfinished == nil || *estimate.Unfinished != *stopped.Unfinished || estimate.Cost.CapBinds != (*enough.MaxCostMicroUSD < estimate.Cost.MostMicroUSD+stopped.Unfinished.SpentMicroUSD) {
		t.Fatalf("estimate at the cap named %+v", estimate)
	}
	enough.EstimateID = estimate.ID
	_, second := waitRun(t, startServiceReview(t.Context(), s.checkout, enough))
	if second.Review == nil || second.Review.Codebase.RunsReused != 1 || second.Review.Codebase.UnitsFinished < 2 || second.Review.CostMicroUSD <= stopped.Unfinished.SpentMicroUSD || len(s.transport.requests) == sent {
		t.Fatalf("result %+v, %d requests after %d", second, len(s.transport.requests), sent)
	}
}

// A folder is read relative to the repository, whatever the folder the
// process runs in, and must be inside it.
func TestServiceCodebaseReviewKeepsTheFolderInsideTheRepository(t *testing.T) {
	checkout := codebaseUnitsCheckout(t)
	dir, _ := codebasePricedSetup(t, checkout)
	s := newCodebaseService(t, checkout, dir)
	request := s.request()
	request.Path = "src"
	if inside := s.estimate(request); inside.Code != 0 || inside.Path != "src" || inside.Units != 1 {
		t.Fatalf("estimate %+v", inside)
	}
	const want = "The folder to review must be inside the repository"
	for _, path := range []string{"..", "../other", "src/../..", "/", "/src", filepath.ToSlash(s.checkout)} {
		request.Path, request.EstimateID = path, ""
		if outside := s.estimate(request); outside.Code != 2 || !strings.Contains(outside.Problem, want) {
			t.Fatalf("%s: %+v", path, outside)
		}
		request.EstimateID = strings.Repeat("0", 64)
		s.refused(path, request, false, want)
	}
}

// Another review of the setup refuses the estimate and the start, and a
// canceled review releases the lock.
func TestServiceCodebaseReviewHoldsTheLockOnlyWhileItRuns(t *testing.T) {
	checkout := codebaseUnitsCheckout(t)
	dir, _ := codebasePricedSetup(t, checkout)
	s := newCodebaseService(t, checkout, dir)
	estimate := s.estimate(s.request())
	start := s.request()
	start.EstimateID, start.MaxCostMicroUSD = estimate.ID, estimate.Cost.CapMicroUSD
	arrived := make(chan struct{})
	var once sync.Once
	s.transport.targetHook = func(ctx context.Context, _ string) {
		once.Do(func() { close(arrived) })
		<-ctx.Done()
	}
	run := startServiceReview(t.Context(), s.checkout, start)
	select {
	case <-arrived:
	case <-run.Done():
		t.Fatalf("the review ended early: %+v", run.Result())
	}
	const busy = "Another codebase review with this setup is running. Nothing was sent."
	if second := serviceCodebaseEstimate(t.Context(), s.checkout, s.request()); second.Code != 2 || second.ID != "" || !strings.Contains(second.Problem, busy) {
		t.Fatalf("estimate during a review %+v", second)
	}
	if _, second := waitRun(t, startServiceReview(t.Context(), s.checkout, start)); second.Code != 2 || second.Review != nil || !strings.Contains(second.Problem, busy) {
		t.Fatalf("start during a review %+v", second)
	}
	run.Cancel()
	if _, result := waitRun(t, run); result.Code != 3 || result.Review == nil || result.Review.Finished {
		t.Fatalf("canceled review %+v", result)
	}
	s.unlocked("the canceled review")

	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if stopped := serviceCodebaseEstimate(canceled, s.checkout, s.request()); stopped.Code == 0 || stopped.ID != "" || !strings.Contains(stopped.Problem, "Nothing was sent.") {
		t.Fatalf("canceled estimate %+v", stopped)
	}
	s.unlocked("the canceled estimate")
}

// A missing key is said once, with the command that saves it.
func TestAMissingKeyOfACodebaseReviewIsSaidOnce(t *testing.T) {
	checkout := codebaseUnitsCheckout(t)
	dir, _ := codebasePricedSetup(t, checkout)
	s := newCodebaseService(t, checkout, dir)
	t.Setenv("DA_YU_PROVIDER_REMOTE_TEST", "")
	if got := s.estimate(s.request()); got.Code != 3 || got.Hint != "yu keys set DA_YU_PROVIDER_REMOTE_TEST" || strings.Contains(strings.Join(got.Notices, " "), "DA_YU_PROVIDER_REMOTE_TEST") {
		t.Fatalf("estimate %+v", got)
	}
}

// The folders of this account reach neither the notices of a codebase review,
// nor what it returns, nor its record.
func TestServiceCodebaseReviewDoesNotShowTheHomeFolder(t *testing.T) {
	checkout := codebaseUnitsCheckout(t)
	dir, _ := codebasePricedSetup(t, checkout)
	s := newCodebaseService(t, checkout, dir)
	home, err := os.UserHomeDir()
	if err != nil || !strings.HasPrefix(dir, home) {
		t.Fatalf("home %q, setup %q", home, dir)
	}
	s.transport.targetHook = func(context.Context, string) {
		path := filepath.Join(codebaseTestRunPath(t, dir), "spend.json")
		if err := errors.Join(os.Remove(path), os.MkdirAll(filepath.Join(path, "entry"), 0o700)); err != nil {
			t.Error(err)
		}
	}
	estimate := s.estimate(s.request())
	start := s.request()
	start.EstimateID, start.MaxCostMicroUSD = estimate.ID, estimate.Cost.CapMicroUSD
	events, result := waitRun(t, startServiceReview(t.Context(), s.checkout, start))
	if result.Review == nil || !strings.Contains(result.Review.Failure, "run folder ~") {
		t.Fatalf("result %+v", result)
	}
	said := false
	for _, event := range events {
		said = said || strings.Contains(event.Text, "run folder ~")
		if strings.Contains(event.Text, home) {
			t.Errorf("notice %q", event.Text)
		}
	}
	if !said {
		t.Error("no notice says why the review stopped")
	}
	if kept := readReviewHistory(dir)[0].Review.Failure; kept != result.Review.Failure {
		t.Errorf("the record says %q", kept)
	}

	p := &codebaseReviewRun{w: latestReviewPrinter(t.Context(), io.Discard, s.checkout), problem: "The folder " + filepath.Join(home, "state") + " and " + s.checkout + " could not be read. Nothing was sent."}
	if problem, _ := p.appProblem(); problem != "The folder "+filepath.Join("~", "state")+" and this repository could not be read. Nothing was sent." {
		t.Errorf("problem %q", problem)
	}
}

// A codebase review and a summary at work at once in one process keep to a
// key's limit together, and hold nothing once they ended.
func TestAReviewAndASummaryShareAKeysLimit(t *testing.T) {
	checkout := codebaseUnitsCheckout(t)
	dir, store := codebasePricedSetup(t, checkout)
	s := newCodebaseService(t, checkout, dir)
	low := s.request()
	low.MaxCostMicroUSD = micro(1)
	run := s.estimate(low).NeedsCapMicroUSD
	summary := serviceSummaryEstimate(t.Context(), s.checkout, reviewapp.SummaryRequest{MaxCostMicroUSD: micro(1)}).NeedsCapMicroUSD
	if run == 0 || summary == 0 {
		t.Fatalf("a run reserves %d and a summary %d", run, summary)
	}
	spendingTestLimit(t, store, (run+summary)/10_000*10_000, spending.DefaultAlertPercents)
	estimate := s.estimate(s.request())
	start := s.request()
	start.EstimateID, start.MaxCostMicroUSD = estimate.ID, estimate.Cost.CapMicroUSD
	arrived := make(chan struct{})
	var once sync.Once
	s.transport.targetHook = func(ctx context.Context, _ string) {
		once.Do(func() { close(arrived) })
		<-ctx.Done()
	}
	write := func() reviewapp.SummaryResult {
		t.Helper()
		figures := serviceSummaryEstimate(t.Context(), s.checkout, reviewapp.SummaryRequest{})
		return serviceWriteSummary(t.Context(), s.checkout, reviewapp.SummaryRequest{EstimateID: figures.ID, MaxCostMicroUSD: figures.Cost.CapMicroUSD})
	}
	review := startServiceReview(t.Context(), s.checkout, start)
	select {
	case <-arrived:
	case <-review.Done():
		t.Fatalf("the review ended early: %+v", review.Result())
	}
	if got := write(); got.Code != 3 || got.Requests != 0 || !strings.Contains(got.Problem, "could reach a key's spending limit") {
		t.Errorf("a summary beside the review: %+v", got)
	}
	review.Cancel()
	waitRun(t, review)
	if len(strictHeld) != 0 {
		t.Fatalf("held after the review: %v", strictHeld)
	}
	spendingTestLimit(t, store, 100_000_000, spending.DefaultAlertPercents)
	if got := write(); got.Code != 0 || len(strictHeld) != 0 {
		t.Fatalf("a summary after the review: %+v, held %v", got, strictHeld)
	}
}
