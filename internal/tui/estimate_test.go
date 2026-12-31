package tui

import (
	"context"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/georgejieh/da-yu/internal/reviewapp"
)

func amount(value uint64) *uint64 { return &value }

// readyFigures is an estimate a review can start from.
func readyFigures() reviewapp.CodebaseEstimate {
	return reviewapp.CodebaseEstimate{
		ID: "e1", Head: headCommit, Path: ".", Destination: "OpenRouter, zero data retention required on every request", Units: 57, Files: 431, Reviewers: []string{"general"}, Checks: true,
		Cost:    reviewapp.WorkCost{Requests: 228, Retries: 114, ExpectedMicroUSD: 3_100_000, MostMicroUSD: 9_400_000, CapMicroUSD: amount(5_050_000), StopsAtMicroUSD: amount(4_650_000), CapBinds: true},
		LeftOut: "12 generated, 3 test files (context only)",
	}
}

func unitProgress() *reviewapp.UnitProgress {
	return &reviewapp.UnitProgress{Unit: 22, Units: 57, UnitsDone: 21, Module: "internal/webui", Path: "internal/webui/server.go", SpentMicroUSD: 1_310_000, SpentExact: true, CapMicroUSD: amount(5_050_000)}
}

// chooseCodebase opens the screen before a review on the codebase.
func chooseCodebase(a *app) {
	a.Update(press("r"))
	for range a.kindRows() {
		a.Update(press("down"))
	}
}

// atEstimate is the app with figures as the estimate of a codebase review.
func atEstimate(t *testing.T, figures reviewapp.CodebaseEstimate) *app {
	t.Helper()
	a, _ := goldenApp(t, kindHome())
	chooseCodebase(a)
	a.Update(press("enter"))
	a.Update(estimateMsg(figures))
	if a.current != screenEstimate {
		t.Fatalf("screen %d", a.current)
	}
	return a
}

// estimated chooses the codebase and estimates it through backend.
func estimated(t *testing.T, backend *fakeBackend) *app {
	t.Helper()
	backend.home = kindHome()
	a := newTestApp(t, backend)
	chooseCodebase(a)
	_, cmd := a.Update(press("enter"))
	run(a, cmd)
	return a
}

// The codebase is estimated with the folder, cap, checks and note chosen. Y
// alone starts it, with the estimate's ID and cap, and a second press of y
// starts nothing.
func TestACodebaseReviewStartsOnlyWithYFromItsEstimate(t *testing.T) {
	backend := &fakeBackend{home: kindHome()}
	a := newTestApp(t, backend)
	chooseCodebase(a)
	wantAll(t, view(a), "Whole codebase", "the code at HEAD as it is, not a change", "all of the repository", "from the expected cost or a stopped review", "enter estimate the cost")
	a.Update(press("p"))
	typeText(a, "my src")
	a.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	typeText(a, "$6.5")
	a.Update(press("enter"))
	a.Update(press("c"))
	a.Update(press("n"))
	typeText(a, "Look at errors.")
	a.Update(press("esc"))
	_, cmd := a.Update(press("enter"))
	wantAll(t, view(a), "Estimating the review", "Nothing is sent to a model.")
	for _, pressed := range []string{"y", "enter", "m", "F"} {
		a.Update(press(pressed))
	}
	if len(backend.requests) != 0 || a.current != screenEstimate {
		t.Fatalf("a running estimate: screen %d, started %+v", a.current, backend.requests)
	}
	run(a, cmd)
	if len(backend.estimated) == 0 {
		t.Fatal("nothing was estimated")
	}
	request := backend.estimated[0]
	if request.MaxCostMicroUSD == nil || *request.MaxCostMicroUSD != 6_500_000 {
		t.Fatalf("estimated %+v", request)
	}
	request.MaxCostMicroUSD = nil
	if request != (reviewapp.ReviewRequest{Kind: reviewapp.KindCodebase, Checks: "skip", Note: "Look at errors.", Path: "my src"}) {
		t.Fatalf("estimated %+v", request)
	}
	wantAll(t, view(a), "The whole repository at 2222222", "431 files in 57 units", "228, and up to 114 retries", "$3.10", "$9.40 without the cost cap",
		"$5.05. The review stops before its spending could pass this, even if units are left. No", "new run starts once more than $4.65 is spent.", "Run first", "12 generated", "y start the review")
	for range 3 {
		a.Update(press("enter"))
	}
	if len(backend.requests) != 0 || a.current != screenEstimate || !strings.Contains(view(a), "press y") {
		t.Fatalf("enter: screen %d, started %+v", a.current, backend.requests)
	}
	a.Update(press("y"))
	a.Update(press("y"))
	if len(backend.requests) != 1 || a.current != screenReview || a.estimate != nil {
		t.Fatalf("y: screen %d, started %+v", a.current, backend.requests)
	}
	started := backend.requests[0]
	if started.EstimateID != "e1" || *started.MaxCostMicroUSD != 5_050_000 || started.Path != "my src" || started.Note != "Look at errors." {
		t.Fatalf("started %+v", started)
	}
	a.startEstimated()
	if len(backend.requests) != 1 {
		t.Fatal("one estimate started two reviews")
	}
}

// A y held down since before the estimate was there starts no review.
func TestAHeldKeyDoesNotStartTheEstimatedReview(t *testing.T) {
	backend := &fakeBackend{home: kindHome()}
	a := newTestApp(t, backend)
	chooseCodebase(a)
	a.Update(press("enter"))
	a.Update(press("y"))
	a.Update(estimateMsg(readyFigures()))
	a.Update(press("y"))
	if len(backend.requests) != 0 {
		t.Fatalf("started %+v", backend.requests)
	}
	letGo(a)
	a.Update(press("y"))
	if len(backend.requests) != 1 {
		t.Fatal("y did not start the review")
	}
}

// An estimate holds for its settings only: they show it again, and any
// change needs another.
func TestAChangedSettingNeedsAnotherEstimate(t *testing.T) {
	for name, change := range map[string]func(*app){
		"checks": func(a *app) { a.Update(press("c")) },
		"folder": func(a *app) { a.Update(press("p")); typeText(a, "src"); a.Update(press("esc")) },
		"cap":    func(a *app) { a.Update(press("m")); typeText(a, "4"); a.Update(press("esc")) },
		"note":   func(a *app) { a.Update(press("n")); typeText(a, "x"); a.Update(press("esc")) },
	} {
		backend := &fakeBackend{}
		a := estimated(t, backend)
		asked := len(backend.estimated)
		a.Update(press("esc"))
		a.Update(press("enter"))
		if len(backend.estimated) != asked || a.estimating() || !strings.Contains(view(a), "y start the review") {
			t.Fatalf("%s: the estimate of the same settings does not show:\n%s", name, view(a))
		}
		a.Update(press("esc"))
		change(a)
		if a.readyEstimate() != nil || !strings.Contains(view(a), "Estimate the cost again to start.") {
			t.Fatalf("%s: the estimate still holds:\n%s", name, view(a))
		}
		a.startEstimated()
		if len(backend.requests) != 0 {
			t.Fatalf("%s: started %+v", name, backend.requests)
		}
		a.Update(press("enter"))
		if !a.estimating() {
			t.Fatalf("%s: no new estimate", name)
		}
	}
}

// A cap that is not an amount is asked for again, and nothing is estimated.
func TestACapThatIsNoAmountIsNotEstimated(t *testing.T) {
	backend := &fakeBackend{home: kindHome()}
	a := newTestApp(t, backend)
	chooseCodebase(a)
	a.Update(press("m"))
	typeText(a, "1.234")
	a.Update(press("enter"))
	a.Update(press("enter"))
	if a.current != screenStart || a.estimate != nil || a.editing != &a.costCap || !strings.Contains(a.status, "at most two decimals") {
		t.Fatalf("screen %d, status %q", a.current, a.status)
	}
}

// An estimate that found a problem starts nothing. It offers the cap that is
// enough, and to start over.
func TestARefusedEstimateOffersWhatHelps(t *testing.T) {
	figures := readyFigures()
	figures.ID, figures.Code, figures.Problem, figures.NeedsCapMicroUSD = "", 2, "The cost cap of $1.20 does not allow the next run.", 1_614_500
	figures.Unfinished = &reviewapp.UnfinishedReview{UnitsDone: 21, SpentMicroUSD: 1_180_000}
	backend := &fakeBackend{estimate: func(context.Context, reviewapp.ReviewRequest) reviewapp.CodebaseEstimate { return figures }}
	a := estimated(t, backend)
	wantAll(t, view(a), "✗ The cost cap of $1.20", "A stopped review did 21 of 57 units (up to $1.18 spent).", "m set a cap of $1.62", "F start over")
	a.Update(press("y"))
	if len(backend.requests) != 0 {
		t.Fatalf("started %+v", backend.requests)
	}
	_, cmd := a.Update(press("F"))
	run(a, cmd)
	if last := backend.estimated[len(backend.estimated)-1]; !last.Fresh {
		t.Fatalf("estimated %+v", last)
	}
	a.Update(press("m"))
	if a.current != screenStart || a.editing != &a.costCap || a.costCap.text != "1.62" {
		t.Fatalf("screen %d, cap %q", a.current, a.costCap.text)
	}
}

// Esc stops a running estimate and goes back when it ended. Quitting stops
// it and waits for its end, without asking.
func TestARunningEstimateIsStopped(t *testing.T) {
	for _, pressed := range []tea.KeyPressMsg{press("esc"), ctrlC} {
		backend := &fakeBackend{home: kindHome(), estimate: func(ctx context.Context, _ reviewapp.ReviewRequest) reviewapp.CodebaseEstimate {
			<-ctx.Done()
			return readyFigures()
		}}
		a := newTestApp(t, backend)
		chooseCodebase(a)
		_, cmd := a.Update(press("enter"))
		estimate := cmd().(tea.BatchMsg)[0]
		if _, quit := a.Update(pressed); quit != nil {
			t.Fatalf("%s did not wait for the estimate", pressed)
		}
		wantAll(t, view(a), "Stopping the estimate")
		_, end := a.Update(estimate())
		if a.estimate != nil || a.current != screenStart {
			t.Fatalf("%s: screen %d, estimate %+v", pressed, a.current, a.estimate)
		}
		quits := false
		if end != nil {
			_, quits = end().(tea.QuitMsg)
		}
		if quits != (pressed.String() == "ctrl+c") {
			t.Fatalf("%s: quits %v", pressed, quits)
		}
	}
}

// Quitting during a codebase review asks first, then stops it.
func TestQuittingStopsACodebaseReview(t *testing.T) {
	backend := &fakeBackend{}
	a := estimated(t, backend)
	a.Update(press("y"))
	stopped := false
	a.run = reviewapp.NewRun(func() { stopped = true })
	a.Update(press("h"))
	a.Update(press("q"))
	if stopped {
		t.Fatal("quitting did not ask")
	}
	a.Update(press("q"))
	if !stopped || !a.quitting {
		t.Fatal("the review was not stopped")
	}
}

// The costs say when the cap does not bind, when there is none, and when a
// price is not known.
func TestTheCostsOfAnEstimate(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*reviewapp.CodebaseEstimate)
		most   string
		limit  string
	}{
		{"cap over the most", func(e *reviewapp.CodebaseEstimate) {
			e.Cost.CapMicroUSD, e.Cost.StopsAtMicroUSD, e.Cost.CapBinds = amount(9_400_000), nil, false
		}, "$9.40", "$9.40"},
		{"cap under the most with what was spent", func(e *reviewapp.CodebaseEstimate) {
			e.Cost.CapMicroUSD, e.Cost.StopsAtMicroUSD = amount(9_400_000), nil
		}, "$9.40 without the cost cap", "$9.40. The review stops before its spending could pass this, even if units are left."},
		{"free", func(e *reviewapp.CodebaseEstimate) { e.Cost = reviewapp.WorkCost{Requests: 2, Free: true} }, "Nothing: these models cost nothing per request", "None"},
		{"unknown price", func(e *reviewapp.CodebaseEstimate) { e.Cost.PriceUnknown, e.Cost.StopsAtMicroUSD = 8, nil }, "Unknown: the price of 8 of 228 requests is not known. The others cost at most $9.40.",
			"$5.05. The review stops before its spending could pass this, even if units are left. A request of unknown price counts at the setup's limit for one request."},
	} {
		figures := readyFigures()
		test.change(&figures)
		if most, limit := mostText(figures.Cost), capText(figures.Cost, reviewCap); most != test.most || limit != test.limit {
			t.Errorf("%s: most %q, cap %q", test.name, most, limit)
		}
	}
}

// Progress says which unit runs, how many are done and what was spent.
func TestACodebaseReviewShowsItsUnits(t *testing.T) {
	a := estimated(t, &fakeBackend{})
	a.Update(press("y"))
	a.Update(runMsg{events: []reviewapp.Event{{Kind: reviewapp.EventUnit, Unit: unitProgress()}}})
	wantAll(t, view(a), "Unit 22 of 57 · internal/webui · server.go", "21 done · $1.31 of $5.05", "whole codebase")
	at := *unitProgress()
	at.Module, at.SpentExact, at.CapMicroUSD = ".", false, nil
	a.Update(runMsg{events: []reviewapp.Event{{Kind: reviewapp.EventUnit, Unit: &at}}})
	wantAll(t, view(a), "Unit 22 of 57 · Top folder · ", "21 done · up to $1.31 spent")
}

// Repository and model text reaches the terminal without control or format
// characters.
func TestHostileTextOfACodebaseReviewIsNotSentToTheTerminal(t *testing.T) {
	const hostile = "a\x1b[2J\x1b]0;x\a\u009b31m\u202eb\r\n\x7fc"
	figures := readyFigures()
	figures.Path, figures.Destination, figures.LeftOut, figures.Problem, figures.Hint = hostile, hostile, hostile, hostile, hostile
	figures.Reviewers, figures.Incomplete, figures.Notices = []string{hostile}, []string{hostile}, []string{hostile}
	a := atEstimate(t, figures)
	a.Update(tea.WindowSizeMsg{Width: 120, Height: 60})
	clean := func(screen string) {
		t.Helper()
		plain := ansi.Strip(screen)
		if !strings.Contains(plain, "a[2J]0;x31m") {
			t.Fatalf("the text does not show:\n%s", plain)
		}
		for _, bad := range []string{"\x1b[2J", "\x1b]", "\a", "\u009b", "\u202e", "\r", "\x7f"} {
			if strings.Contains(screen, bad) {
				t.Errorf("%q reaches the terminal", bad)
			}
		}
	}
	clean(a.View().Content)

	a = atEstimate(t, readyFigures())
	a.Update(press("y"))
	a.request.Path = hostile
	at := unitProgress()
	at.Module, at.Path = hostile, hostile
	a.Update(runMsg{events: []reviewapp.Event{{Kind: reviewapp.EventUnit, Unit: at}, {Kind: reviewapp.EventNotice, Text: hostile}}})
	a.Update(tea.WindowSizeMsg{Width: 140, Height: 40})
	clean(a.View().Content)
}

// Without colors, marks and words carry the state of an estimate.
func TestAnEstimateReadsWithoutColor(t *testing.T) {
	figures := readyFigures()
	figures.ID, figures.Code, figures.Problem = "", 2, "No API key is set."
	figures.Unfinished = &reviewapp.UnfinishedReview{UnitsDone: 1, SpentExact: true}
	a := atEstimate(t, figures)
	wantAll(t, view(a), "✗ No API key is set.", "! A stopped review did 1 of 57 units ($0.00 spent).")
}
