package tui

import (
	"context"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/georgejieh/da-yu/internal/reviewapp"
)

// keptSummary is a summary a review of HEAD gets.
func keptSummary() reviewapp.SummaryView {
	changed := 3
	return reviewapp.SummaryView{
		State: reviewapp.SummaryUsed, Sentence: "A review of HEAD gets this summary.", Commit: headCommit, Model: "model-a", WrittenAt: turnTime, FilesChangedSince: &changed,
		Details: []string{"Model text, not checked by Da Yu beyond its citations. A citation shows the place exists, not that the statement follows from it."},
		Sections: []reviewapp.SummarySection{
			{Title: "Overview", Statements: []reviewapp.QuestionStatement{
				{Text: "Calc is a library for exact amounts of money, with one package for the arithmetic.", Cites: []reviewapp.QuestionCitation{{Kind: "module", Label: "calc"}}},
				{Text: "Divide returns a / b without a check.", Cites: []reviewapp.QuestionCitation{{Kind: "file", Path: "calc/calc.go", StartLine: 3, EndLine: 4}}},
			}},
			{Title: "Entry points", Statements: []reviewapp.QuestionStatement{
				{Text: "Callers use Divide.", Cites: []reviewapp.QuestionCitation{{Kind: "public_api", Label: "Divide", Path: "calc/calc.go", StartLine: 3}}},
			}},
		},
	}
}

// summaryFigures is an estimate a summary can start from.
func summaryFigures() reviewapp.SummaryEstimate {
	return reviewapp.SummaryEstimate{
		ID: "s1", Commit: headCommit, Destination: "OpenRouter, zero data retention required on every request", Scope: "One request of 41,208 bytes for the whole codebase.", Cut: "2 signatures",
		Cost: reviewapp.WorkCost{Requests: 1, Retries: 1, ExpectedMicroUSD: 21_000, MostMicroUSD: 74_000, CapMicroUSD: amount(60_000), StopsAtMicroUSD: amount(31_500), CapBinds: true},
	}
}

// summaryApp is at the codebase summary that backend keeps.
func summaryApp(t *testing.T, a *app) *app {
	t.Helper()
	_, cmd := a.Update(press("S"))
	if a.current != screenSummary {
		t.Fatalf("S did not open the summary: %q", a.status)
	}
	run(a, cmd)
	return a
}

func atSummary(t *testing.T, view reviewapp.SummaryView) *app {
	t.Helper()
	a, backend := goldenApp(t, readyHome())
	backend.summary = view
	return summaryApp(t, a)
}

func atSummaryEstimate(t *testing.T, figures reviewapp.SummaryEstimate) *app {
	t.Helper()
	a := atSummary(t, keptSummary())
	a.Update(press("enter"))
	a.Update(summaryEstimateMsg(figures))
	if a.current != screenSummaryEstimate {
		t.Fatalf("screen %d", a.current)
	}
	return a
}

// writingApp has a summary on its way, which ended ends.
func writingApp(t *testing.T, backend *fakeBackend) (a *app, ended tea.Cmd) {
	t.Helper()
	backend.home, backend.summary, backend.figures = readyHome(), keptSummary(), summaryFigures()
	a = summaryApp(t, newTestApp(t, backend))
	a.Update(tea.WindowSizeMsg{Width: 120, Height: 60})
	a.ticking = true
	_, cmd := a.Update(press("enter"))
	a.Update(cmd())
	_, ended = a.Update(press("y"))
	if a.summary.write == nil || ended == nil || a.current != screenSummary {
		t.Fatalf("y did not start the summary:\n%s", view(a))
	}
	return a, ended
}

func writes(result reviewapp.SummaryResult) func(context.Context) reviewapp.SummaryResult {
	return func(context.Context) reviewapp.SummaryResult { return result }
}

// S shows the kept summary with its facts. A new one is estimated with the
// note and the cap typed, and y alone writes it, once, with the estimate's ID
// and cap. The new text then shows.
func TestASummaryIsWrittenOnlyWithYFromItsEstimate(t *testing.T) {
	backend := &fakeBackend{home: readyHome(), summary: keptSummary(), figures: summaryFigures(), write: writes(reviewapp.SummaryResult{Requests: 1, CostMicroUSD: 21_000, CostKnown: true})}
	a := summaryApp(t, newTestApp(t, backend))
	wantAll(t, view(a), "✓ A review of HEAD gets this summary.", "Written by model-a for commit 2222222 · ", " · 3 files changed since", "Overview", "Divide returns a / b", "calc/calc.go:3-4", "module calc", "Model text, not checked")
	a.Update(press("n"))
	typeText(a, "For Smq.")
	a.Update(press("enter"))
	a.Update(press("esc"))
	a.Update(press("m"))
	typeText(a, "$0.5")
	a.Update(press("enter"))
	a.ticking = true
	_, estimate := a.Update(press("enter"))
	wantAll(t, view(a), "Estimating the summary", "Nothing is sent to a model.")
	for _, pressed := range []string{"y", "enter", "m"} {
		a.Update(press(pressed))
	}
	if len(backend.writes) != 0 || a.current != screenSummaryEstimate {
		t.Fatalf("a running estimate: screen %d, wrote %+v", a.current, backend.writes)
	}
	a.Update(estimate())
	if len(backend.summaries) != 1 || backend.summaries[0].Note != "For Smq." || *backend.summaries[0].MaxCostMicroUSD != 500_000 || backend.summaries[0].EstimateID != "" {
		t.Fatalf("estimated %+v", backend.summaries)
	}
	wantAll(t, view(a), "The codebase at 2222222", "1, and up to 1 retry", "$0.03", "$0.08 without the cost cap", "The summary stops before its spending could pass this, and then none is", "new request starts once more than $0.04 is spent.", "Sends facts to", "OpenRouter", "One request of 41,208 bytes", "2 signatures", "y write the summary")
	for _, pressed := range []tea.KeyPressMsg{press("enter"), press("enter"), press("s"), press("S"), pressTab, {Code: tea.KeySpace, Text: " "}} {
		if _, cmd := a.Update(pressed); cmd != nil {
			t.Fatalf("%s did something", pressed)
		}
	}
	if a.summary.write != nil || a.current != screenSummaryEstimate {
		t.Fatalf("screen %d, wrote %+v", a.current, backend.writes)
	}
	_, write := a.Update(press("y"))
	wantAll(t, view(a), "Writing a new summary", "The kept summary stays until the new one is written.", "Divide returns a / b", "ctrl+c stop the summary")
	if _, again := a.Update(press("y")); again != nil || a.writeSummary() != nil {
		t.Fatal("one estimate started two summaries")
	}
	backend.summary.Sections[0].Statements[1].Text = "Divide checks b now."
	_, after := a.Update(write())
	run(a, after)
	if len(backend.writes) != 1 || backend.writes[0].EstimateID != "s1" || *backend.writes[0].MaxCostMicroUSD != 60_000 || backend.writes[0].Note != "For Smq." {
		t.Fatalf("wrote %+v", backend.writes)
	}
	wantAll(t, view(a), "✓ The new summary is written. It cost $0.03 for 1 request.", "Divide checks b now.")
}

// A key held down writes one summary, and not the one whose estimate arrives
// while y is held.
func TestAHeldKeyWritesOneSummary(t *testing.T) {
	backend := &fakeBackend{home: readyHome(), figures: summaryFigures()}
	a := newTestApp(t, backend)
	clock := time.Date(2026, 11, 28, 10, 0, 42, 0, time.UTC)
	a.now = func() time.Time { return clock }
	summaryApp(t, a)
	a.ticking = true
	hold := func() (started int) {
		for range 4 {
			clock = clock.Add(400 * time.Millisecond)
			if _, cmd := a.Update(press("y")); cmd != nil {
				started++
			}
		}
		return started
	}
	_, estimate := a.Update(press("enter"))
	hold()
	a.Update(estimate())
	if hold() != 0 || a.summary.write != nil {
		t.Fatal("a held y started a summary")
	}
	letGo(a)
	if started := hold(); started != 1 || a.summary.write == nil {
		t.Fatalf("a held y started %d summaries", started)
	}
}

// An estimate holds for its settings only.
func TestAChangedSettingNeedsAnotherSummaryEstimate(t *testing.T) {
	for _, field := range []string{"n", "m"} {
		backend := &fakeBackend{figures: summaryFigures(), home: readyHome()}
		a := summaryApp(t, newTestApp(t, backend))
		a.ticking = true
		_, cmd := a.Update(press("enter"))
		a.Update(cmd())
		a.Update(press("esc"))
		a.Update(press("enter"))
		if a.summary.estimating() || !strings.Contains(view(a), "y write the summary") {
			t.Fatalf("the estimate of the same settings does not show:\n%s", view(a))
		}
		a.Update(press("esc"))
		a.Update(press(field))
		typeText(a, "4")
		a.Update(press("esc"))
		if a.writeSummary() != nil {
			t.Fatalf("%s: the old estimate started a summary", field)
		}
		a.Update(press("enter"))
		if !a.summary.estimating() {
			t.Fatalf("%s: no new estimate", field)
		}
	}
	a := summaryApp(t, newTestApp(t, &fakeBackend{home: readyHome()}))
	a.Update(press("m"))
	typeText(a, "1.234")
	a.Update(press("enter"))
	a.Update(press("enter"))
	if a.current != screenSummary || a.summary.estimate != nil || !strings.Contains(a.status, "at most two decimals") {
		t.Fatalf("screen %d, status %q", a.current, a.status)
	}
}

// A refused estimate writes nothing and offers the cap that is enough.
func TestARefusedSummaryEstimate(t *testing.T) {
	figures := summaryFigures()
	figures.ID, figures.Code, figures.Problem, figures.NeedsCapMicroUSD = "", 2, "The cost cap does not allow the first request.", 74_000
	a := atSummaryEstimate(t, figures)
	wantAll(t, view(a), "✗ The cost cap does not", "m set a cap of $0.08")
	if _, cmd := a.Update(press("y")); cmd != nil || a.summary.write != nil {
		t.Fatal("a refused estimate started a summary")
	}
	a.Update(press("m"))
	if a.current != screenSummary || a.editing != &a.summary.costCap || a.summary.costCap.text != "0.08" {
		t.Fatalf("screen %d, cap %q", a.current, a.summary.costCap.text)
	}
}

// Esc and quitting stop a running estimate, whose end is waited for.
func TestARunningSummaryEstimateIsStopped(t *testing.T) {
	for _, pressed := range []tea.KeyPressMsg{press("esc"), ctrlC} {
		a := summaryApp(t, newTestApp(t, &fakeBackend{home: readyHome(), figures: summaryFigures()}))
		a.ticking = true
		_, estimate := a.Update(press("enter"))
		if _, cmd := a.Update(pressed); cmd != nil || !a.summary.estimate.stopping {
			t.Fatalf("%s did not stop the estimate", pressed)
		}
		wantAll(t, view(a), "Stopping the estimate")
		_, end := a.Update(estimate())
		if a.summary.estimate != nil || a.current != screenSummary || (end != nil) != (pressed.String() == "ctrl+c") {
			t.Fatalf("%s: screen %d, estimate %+v", pressed, a.current, a.summary.estimate)
		}
	}
}

// Ctrl-C stops the summary and what was kept still shows. Leaving keeps it
// running, S shows it again, and its end is announced.
func TestASummaryCanBeStoppedOrLeft(t *testing.T) {
	stopped := reviewapp.SummaryResult{Code: 1, Problem: "The summary was stopped.", Requests: 1, CostMicroUSD: 5_000}
	backend := &fakeBackend{write: func(ctx context.Context) reviewapp.SummaryResult {
		if ctx.Err() == nil {
			return reviewapp.SummaryResult{Code: 1}
		}
		return stopped
	}}
	a, ended := writingApp(t, backend)
	a.Update(ctrlC)
	wantAll(t, view(a), "Stopping the summary")
	_, after := a.Update(ended())
	run(a, after)
	wantAll(t, view(a), "✗ No new summary. The summary was stopped.", "Divide returns a / b", "enter estimate the cost")

	a, ended = writingApp(t, &fakeBackend{write: writes(reviewapp.SummaryResult{Code: 1})})
	for _, pressed := range []string{"n", "m", "enter"} {
		a.Update(press(pressed))
		if a.editing != nil || a.current != screenSummary || a.status != "a summary is being written" {
			t.Fatalf("%s during a summary: %q", pressed, a.status)
		}
	}
	a.Update(press("esc"))
	wantAll(t, view(a), "a codebase summary is being written: press S")
	a.Update(press("S"))
	wantAll(t, view(a), "Writing a new summary")
	a.Update(press("esc"))
	_, after = a.Update(ended())
	run(a, after)
	wantAll(t, view(a), "no new codebase summary: press S")
	summaryApp(t, a)
	wantAll(t, view(a), "✗ No new summary. It could not be written.", "Divide returns a / b")
}

// A read of the summary that began before the new one was written does not
// bring the old text back.
func TestAnOlderReadDoesNotReplaceTheSummary(t *testing.T) {
	backend := &fakeBackend{home: readyHome(), summary: keptSummary()}
	a := summaryApp(t, newTestApp(t, backend))
	older := a.loadSummary()()
	backend.summary.Sentence = "The newer one."
	a.Update(a.loadSummary()())
	a.Update(older)
	wantAll(t, view(a), "The newer one.")
}

// Quitting while a summary is written asks first, then stops it and waits for
// its end.
func TestQuittingWaitsForTheSummary(t *testing.T) {
	a, ended := writingApp(t, &fakeBackend{write: writes(reviewapp.SummaryResult{Code: 1})})
	a.Update(press("esc"))
	if _, cmd := a.Update(press("q")); cmd != nil || a.summary.write.stopping || !strings.Contains(view(a), "a summary is being written: press again to stop it and quit") {
		t.Fatalf("quit without asking:\n%s", view(a))
	}
	if _, cmd := a.Update(press("q")); cmd != nil || !a.summary.write.stopping {
		t.Fatal("the summary was not stopped")
	}
	_, cmd := a.Update(ended())
	if cmd == nil {
		t.Fatal("the app did not quit when the summary ended")
	}
	if _, quits := cmd().(tea.QuitMsg); !quits {
		t.Fatal("the app did not quit when the summary ended")
	}

	a.quitting, a.confirmQuit, a.summary.write, a.run = false, false, &pending{}, reviewapp.NewRun(func() {})
	a.asking.question = &pendingQuestion{}
	if got := a.runningText(); got != "a review, a question and a summary are running" {
		t.Fatalf("running: %q", got)
	}
}

// Tab chooses the cited lines, and Enter shows them at the summary's commit
// and estimates nothing.
func TestASummarySourceOpensItsCode(t *testing.T) {
	backend := &fakeBackend{home: readyHome(), summary: keptSummary()}
	a := summaryApp(t, newTestApp(t, backend))
	a.Update(tea.WindowSizeMsg{Width: 120, Height: 60})
	a.Update(pressTab)
	wantAll(t, view(a), "▌ calc/calc.go:3-4", "enter show or hide its code")
	_, cmd := a.Update(press("enter"))
	run(a, cmd)
	wantAll(t, view(a), "▌    3  func Divide(a, b int) int {", "▌    4      return a / b", "     5  }")
	if _, read := a.findings.source[headCommit+":calc/calc.go"]; !read {
		t.Fatalf("read %v", a.findings.source)
	}
	a.Update(press("down"))
	wantAll(t, view(a), "▌ public api Divide at calc/calc.go:3")
	a.Update(press("esc"))
	if a.current != screenSummary || a.summary.choosing || len(backend.summaries) != 0 {
		t.Fatalf("screen %d, estimated %+v", a.current, backend.summaries)
	}
	none := summaryApp(t, newTestApp(t, &fakeBackend{home: readyHome()}))
	none.Update(pressTab)
	wantAll(t, view(none), "no summary here cites lines of a file")
}

// Model, repository and backend text reaches the terminal without control or
// format characters.
func TestHostileTextOfASummaryIsNotSentToTheTerminal(t *testing.T) {
	const hostile = "a\x1b[2J\x1b]0;x\a\u009b31m\u202eb\r\n\x7fc"
	clean := func(name string, a *app, want int) {
		t.Helper()
		a.Update(tea.WindowSizeMsg{Width: 140, Height: 160})
		screen := a.View().Content
		if got := strings.Count(ansi.Strip(screen), "a[2J]0;x31m"); got < want {
			t.Fatalf("%s: the text shows %d times:\n%s", name, got, ansi.Strip(screen))
		}
		for _, bad := range []string{"\x1b[2J", "\x1b]", "\a", "\u009b", "\u202e", "\r", "\x7f"} {
			if strings.Contains(screen, bad) {
				t.Errorf("%s: %q reaches the terminal", name, bad)
			}
		}
	}
	kept := keptSummary()
	kept.Sentence, kept.Model, kept.Details = hostile, hostile, []string{hostile}
	kept.Sections = []reviewapp.SummarySection{{Title: hostile, Statements: []reviewapp.QuestionStatement{{Text: hostile, Cites: []reviewapp.QuestionCitation{{Kind: "module", Label: hostile, Path: hostile}}}}}}
	a := atSummary(t, kept)
	a.summary.result = &reviewapp.SummaryResult{Code: 1, Problem: hostile, Hint: hostile, Notices: []string{hostile}}
	clean("the summary", a, 9)
	clean("a problem", atSummary(t, reviewapp.SummaryView{Code: 1, Problem: hostile, Hint: hostile}), 2)
	figures := summaryFigures()
	figures.Destination, figures.Scope, figures.Cut, figures.Problem, figures.Hint, figures.Notices = hostile, hostile, hostile, hostile, hostile, []string{hostile}
	clean("the estimate", atSummaryEstimate(t, figures), 6)
}

// Without color, marks and words carry the state.
func TestASummaryReadsWithoutColor(t *testing.T) {
	screens := testScreens()
	for name, wants := range map[string][]string{
		"summary":                  {"✓ A review of HEAD gets this summary."},
		"summary-left-out":         {"! A review of HEAD gets no summary: the modules changed"},
		"summary-source":           {"▌ calc/calc.go:3-4"},
		"summary-failed":           {"✗ No new summary. An API key", "→ yu usage"},
		"summary-estimate-refused": {"✗ The cost cap of $0.01"},
	} {
		wantAll(t, ansi.Strip(frameOf(t, screens[name](t), 140, 60)), wants...)
	}
}

func TestTheSummaryNeedsASetup(t *testing.T) {
	home := readyHome()
	home.Ready = false
	a := newTestApp(t, &fakeBackend{home: home})
	a.Update(press("S"))
	if a.current != screenHome || !strings.Contains(view(a), "set up this repository first") {
		t.Fatalf("screen %d:\n%s", a.current, view(a))
	}
}

// A summary that failed after a request says what was sent and what it cost.
func TestAFailedSummarySaysWhatItCost(t *testing.T) {
	failed := reviewapp.SummaryResult{Code: 1, Problem: "The model's answer kept no statement.", Requests: 2, CostMicroUSD: 31_000, Notices: []string{"Spending: $0.41 of $25.00."}}
	end := func(result reviewapp.SummaryResult) string {
		a, ended := writingApp(t, &fakeBackend{write: writes(result)})
		_, after := a.Update(ended())
		run(a, after)
		return view(a)
	}
	wantAll(t, end(failed), "✗ No new summary. The model's answer kept no statement.", "2 requests were sent and cost up to $0.04.", "Spending: $0.41 of $25.00.")
	failed.CostKnown = true
	wantAll(t, end(failed), "2 requests were sent and cost $0.04.")
	failed.Requests, failed.CostMicroUSD = 0, 0
	if shown := end(failed); strings.Contains(shown, "sent and cost") {
		t.Fatalf("nothing was sent:\n%s", shown)
	}
}

// A cap that is no longer an amount makes the estimate stale.
func TestACapThatIsNotAnAmountStartsNoSummary(t *testing.T) {
	backend := &fakeBackend{figures: summaryFigures(), home: readyHome()}
	a := summaryApp(t, newTestApp(t, backend))
	a.ticking = true
	_, cmd := a.Update(press("enter"))
	a.Update(cmd())
	a.Update(press("esc"))
	a.Update(press("m"))
	typeText(a, "1.234")
	a.Update(press("esc"))
	if a.summary.ready() != nil || a.writeSummary() != nil {
		t.Fatal("the old estimate started a summary")
	}
	letGo(a)
	a.Update(press("enter"))
	if a.current != screenSummary || strings.Contains(view(a), "y write the summary") {
		t.Fatalf("the old estimate shows:\n%s", view(a))
	}
}
