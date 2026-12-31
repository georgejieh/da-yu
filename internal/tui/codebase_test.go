package tui

import (
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/georgejieh/da-yu/internal/reviewapp"
)

// stoppedReview is a codebase review that stopped at its cap, with findings.
func stoppedReview(findings ...reviewapp.Finding) reviewapp.Review {
	return reviewapp.Review{
		Status: "refused", CI: "inconclusive", Kind: reviewapp.KindCodebase, Head: headCommit, Branch: "main", CostMicroUSD: 4_980_000, Note: "Look at errors.",
		Failure: "Stopped at the cost cap after 21 of 57 units ($4.98 spent). To continue, set a cost cap of $5.12 or more.", Unfinished: []string{"u9 general: failed: the model gave no answer"}, Findings: findings,
		Codebase: &reviewapp.CodebaseScope{Path: "src", Units: 57, UnitsFinished: 21, Files: 160, PlannedFiles: 431, MaxUnits: 60, ChecksRun: true, Stop: "cost_cap", UnitsLeftOut: 35, RunsReused: 2, FindingsNotKept: 1, CapMicroUSD: amount(5_050_000),
			LeftOut: "12 generated", RepositoryChecks: &reviewapp.RepositoryChecks{Summary: "go test: 2 failed", Entries: []string{"go test: calc.TestDivide"}, EntriesNotKept: 3}},
	}
}

// A codebase review that did not get to the end never reads as one that
// found nothing, on the home, in its history or on the findings screen.
func TestAnIncompleteCodebaseReviewNeverReadsAsClean(t *testing.T) {
	for _, status := range []string{"refused", "canceled", "failed", "incomplete", "no_candidates"} {
		for _, finished := range []bool{false, true} {
			if finished && status != "incomplete" {
				continue
			}
			for _, size := range [][2]int{{80, 24}, {140, 40}} {
				home := readyHome()
				home.History[0].Review = stoppedReview()
				home.History[0].Review.Status, home.History[0].Review.Finished = status, finished
				a := newTestApp(t, &fakeBackend{home: home})
				a.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
				screens := []string{view(a)}
				a.Update(press("f"))
				screens = append(screens, view(a))
				for index, screen := range screens {
					lower := strings.ToLower(screen)
					if strings.Contains(lower, "nothing found") || strings.Contains(lower, "no problem was found") || !strings.Contains(lower, "incomplete") {
						t.Errorf("%s, finished %t, %v, screen %d:\n%s", status, finished, size, index, screen)
					}
				}
			}
		}
	}
}

// An unfinished review of a change without findings never reads as one that
// found nothing. Its status, when it has one of its own, still shows.
func TestAnUnfinishedChangeReviewNeverReadsAsClean(t *testing.T) {
	for _, test := range []struct {
		status, home string
		finished     bool
	}{
		{"canceled", "canceled", false},
		{"failed", "failed", false},
		{"refused", "refused", false},
		{"incomplete", "incomplete", false},
		{"no_candidates", "incomplete", false},
		{"incomplete", "incomplete", true},
	} {
		for _, size := range [][2]int{{80, 24}, {140, 40}} {
			home := readyHome()
			home.History[0].Review = reviewapp.Review{Status: test.status, CI: "inconclusive", Finished: test.finished, Base: baseCommit, Head: headCommit}
			a := newTestApp(t, &fakeBackend{home: home})
			a.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
			first := view(a)
			a.Update(press("f"))
			for index, screen := range []string{first, view(a)} {
				lower := strings.ToLower(screen)
				want := []string{test.home, "incomplete"}[index]
				if strings.Contains(lower, "nothing found") || strings.Contains(lower, "no problem was found") || !strings.Contains(lower, want) {
					t.Errorf("%s, finished %t, %v, screen %d:\n%s", test.status, test.finished, size, index, screen)
				}
			}
		}
	}
}

// A finished review without findings names a test regression or a check that
// did not pass, instead of saying that it found no problem or nothing, in its
// list, its top line and the history.
func TestAReviewWithAFailedTestOrCheckNeverReadsAsClean(t *testing.T) {
	regression := []reviewapp.Regression{{Test: "calc.TestDivide"}}
	ran := func(failing int) *reviewapp.CodebaseScope {
		return &reviewapp.CodebaseScope{Path: ".", Units: 1, UnitsFinished: 1, RepositoryChecks: &reviewapp.RepositoryChecks{Summary: "ran 1 of 1 checks", Failing: failing}}
	}
	for _, test := range []struct {
		want, outcome string
		review        reviewapp.Review
	}{
		{"No finding, but 1 test regression.", "1 regression", reviewapp.Review{CI: "blocked", Regressions: regression}},
		{"No finding, but 1 failed check.", "a check blocks", reviewapp.Review{CI: "blocked", Checks: []reviewapp.Check{{Name: "tests", Status: "failed", Blocking: true}}}},
		{"No finding, but 2 failed checks.", "a check failed", reviewapp.Review{CI: "passed", Checks: []reviewapp.Check{{Name: "tests", Status: "failed"}, {Name: "docs", Status: "failed"}}}},
		{"No finding, but 1 blocking check without an answer.", "a check blocks", reviewapp.Review{CI: "blocked", Checks: []reviewapp.Check{{Name: "tests", Status: "could_not_evaluate", Blocking: true}}}},
		{"No finding, but 1 test regression and 1 failed check.", "1 regression", reviewapp.Review{CI: "blocked", Regressions: regression, Checks: []reviewapp.Check{{Name: "tests", Status: "failed", Blocking: true}}}},
		{"No finding, but 2 repository check failures.", "a check failed", reviewapp.Review{Kind: reviewapp.KindCodebase, CI: "passed", Codebase: ran(2)}},
		{"No problem was found and confirmed. That does not prove the", "nothing found", reviewapp.Review{Kind: reviewapp.KindCodebase, CI: "passed", Codebase: ran(0)}},
		{"No problem was found and confirmed. That does not prove the", "nothing found", reviewapp.Review{CI: "passed", Checks: []reviewapp.Check{{Name: "tests", Status: "passed"}, {Name: "docs", Status: "could_not_evaluate"}}}},
	} {
		reviewed := test.review
		reviewed.Status, reviewed.Finished, reviewed.Base, reviewed.Head = "no_candidates", true, baseCommit, headCommit
		a, _ := atResults(t, reviewed)
		for _, size := range [][2]int{{80, 24}, {140, 40}} {
			a.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
			got := strings.Join(strings.Fields(strings.ReplaceAll(view(a), "│", " ")), " ")
			if !strings.Contains(got, test.want) || strings.Contains(got, "No problem was found") != strings.HasPrefix(test.want, "No problem") {
				t.Errorf("want %q at %v:\n%s", test.want, size, view(a))
			}
			for _, screen := range []screenID{screenFindings, screenHome} {
				a.current = screen
				if !strings.Contains(view(a), test.outcome) {
					t.Errorf("screen %d lacks %q at %v:\n%s", screen, test.outcome, size, view(a))
				}
			}
			a.current = screenFindings
		}
	}
}

// codebaseFindings are findings in three modules, in rank order, the first,
// the third and the fourth of them one defect at three places.
func codebaseFindings() []reviewapp.Finding {
	finding := func(rank int, title, module, path string, group int) reviewapp.Finding {
		id := string(rune('0' + rank))
		return reviewapp.Finding{Rank: rank, Identity: "f" + id, Key: "F-" + id, Severity: "high", Title: title, Claim: "The claim.", Module: module, Path: path, Side: "head", StartLine: 4, EndLine: 4, Blocking: true, Group: group}
	}
	return []reviewapp.Finding{
		finding(1, "Division by zero", "calc", "calc/calc.go", 1),
		finding(2, "Token in the log", ".", "main.go", 2),
		finding(3, "Division by nought", "calc", "calc/mean.go", 1),
		finding(4, "Division by a zero", "stats", "stats/mean.go", 1),
		finding(5, "Lost error", "calc", "calc/read.go", 3),
	}
}

// atResults is the findings screen of review as the newest of the history.
func atResults(t *testing.T, review reviewapp.Review) (*app, *fakeBackend) {
	t.Helper()
	home := kindHome()
	home.History[0].Review = review
	backend := &fakeBackend{home: home}
	a := newTestApp(t, backend)
	a.Update(press("f"))
	return a, backend
}

func shownIdentities(a *app) string {
	var shown []string
	for _, index := range a.findings.shown {
		shown = append(shown, a.findings.review.Findings[index].Identity)
	}
	return strings.Join(shown, " ")
}

// Findings are listed by module, a defect at several places as one entry
// that opens. When the first place is ignored the next stands for the group.
func TestCodebaseFindingsAreListedByModule(t *testing.T) {
	a, _ := atResults(t, stoppedReview(codebaseFindings()...))
	if got := shownIdentities(a); got != "f1 f5 f2" {
		t.Fatalf("listed %q", got)
	}
	screen := view(a)
	wantAll(t, screen, "Findings by module", "incomplete: 21 of 57 units, 5 problems", "Top folder", "and 2 more places", "The same defect is at 2 more places.", "Finding 1 of 3")
	if strings.Contains(screen, "introduced by this change") || strings.Contains(screen, "not listed. Press v") || strings.Contains(screen, "mean.go") {
		t.Fatalf("results:\n%s", screen)
	}
	a.Update(press("enter"))
	if got := shownIdentities(a); got != "f1 f3 f4 f5 f2" {
		t.Fatalf("opened %q", got)
	}
	wantAll(t, view(a), "3 places", "also calc/mean.go:4", "also stats/mean.go:4")
	a.Update(press("down"))
	a.Update(press("down"))
	a.Update(press("enter"))
	if got := shownIdentities(a); got != "f1 f5 f2" || a.findings.cursor != 0 {
		t.Fatalf("closed %q, cursor %d", got, a.findings.cursor)
	}
	a.Update(ignoreMsg{key: "F-1", kind: reviewapp.FindingKindCodebase, reason: "x"})
	if got := shownIdentities(a); got != "f2 f3 f5" {
		t.Fatalf("after an ignore %q", got)
	}
	wantAll(t, view(a), "and 1 more place", "4 problems")
}

// Ignore, brief and discussion work on the selected place, as a finding of a
// codebase review.
func TestEachPlaceIsIgnoredBriefedAndDiscussed(t *testing.T) {
	a, backend := atResults(t, stoppedReview(codebaseFindings()...))
	a.Update(press("enter"))
	a.Update(press("down"))
	_, cmd := a.Update(press("b"))
	run(a, cmd)
	if len(backend.briefs) != 1 || backend.briefs[0][1] != "f3" {
		t.Fatalf("briefs %v", backend.briefs)
	}
	a.Update(press("a"))
	typeText(a, "Why?")
	a.Update(startTurn(t, a, press("enter"))())
	if want := (reviewapp.DiscussionRequest{RecordID: a.home.History[0].ID, Finding: "f3", Message: "Why?"}); len(backend.asked) != 1 || backend.asked[0] != want {
		t.Fatalf("asked %+v", backend.asked)
	}
	a.Update(press("esc"))
	a.Update(press("i"))
	a.Update(press("x"))
	_, cmd = a.Update(press("enter"))
	run(a, cmd)
	if want := (reviewapp.IgnoreRequest{Key: "F-3", Kind: reviewapp.FindingKindCodebase, Reason: "x"}); len(backend.ignores) != 1 || backend.ignores[0] != want {
		t.Fatalf("ignored %+v", backend.ignores)
	}
}

// The notes say what an incomplete review covered, what its checks found,
// what it left out and what it spent.
func TestTheResultSaysWhatAnIncompleteReviewCovered(t *testing.T) {
	review := stoppedReview()
	review.Checks = []reviewapp.Check{{Name: "no-panics", Mode: "error", Status: "failed", Blocking: true}}
	a, _ := atResults(t, review)
	a.Update(tea.WindowSizeMsg{Width: 200, Height: 60})
	screen := view(a)
	at := 0
	for _, want := range []string{"Incomplete: not every unit was reviewed to the end.", "21 of 57 units and 160 of 431 files were.", "Press C to estimate the rest.", "Stopped at the cost cap", "u9 general: failed",
		"Repository checks", "go test: 2 failed", "- go test: calc.TestDivide", "3 more entries were not kept.", "Checks: ", "Units left out: 35, because the review stopped at the cost cap", "Files left out: 12 generated",
		"Findings not kept: 1 lower-ranked finding did not fit", "Reused: 2 runs sent nothing", "Spent: up to $4.98 of the $5.05 cost cap", "Look at errors."} {
		next := strings.Index(screen[at:], want)
		if next < 0 {
			t.Fatalf("%q is missing or out of order:\n%s", want, screen)
		}
		at += next
	}
}

// C opens the settings of a stopped review with an empty cap and starts
// nothing. The unit limit stays until u drops it.
func TestCContinuesAStoppedReview(t *testing.T) {
	for _, defaultLimit := range []bool{false, true} {
		a, backend := atResults(t, stoppedReview())
		a.costCap.set("3")
		_, cmd := a.Update(press("C"))
		if cmd != nil || a.current != screenStart || a.selectedKind() != reviewapp.KindCodebase || len(backend.estimated)+len(backend.requests) != 0 {
			t.Fatalf("screen %d, kind %q, estimated %v", a.current, a.selectedKind(), backend.estimated)
		}
		wantAll(t, view(a), "Reviews at most 60 units. Press u to use the default limit.", "from the expected cost or a stopped review")
		want := reviewapp.ReviewRequest{Kind: reviewapp.KindCodebase, Checks: "run", Note: "Look at errors.", Path: "src", MaxUnits: 60}
		if defaultLimit {
			a.Update(press("u"))
			want.MaxUnits = 0
			if strings.Contains(view(a), "Reviews at most") {
				t.Fatal("the limit still shows")
			}
		}
		_, cmd = a.Update(press("enter"))
		run(a, cmd)
		if len(backend.estimated) == 0 || backend.estimated[0] != want {
			t.Fatalf("estimated %+v, want %+v", backend.estimated, want)
		}
		if len(backend.requests) != 0 {
			t.Fatal("a review started")
		}
	}
	finished := stoppedReview()
	finished.Finished, finished.Status, finished.Codebase.Stop = true, "no_candidates", ""
	a, _ := atResults(t, finished)
	a.Update(press("C"))
	if a.current != screenFindings || strings.Contains(view(a), "estimate the rest") {
		t.Fatalf("a finished review continues:\n%s", view(a))
	}
	wantAll(t, view(a), "No problem was found and confirmed.")
}

// A start that was refused keeps every setting, and the kind of review
// though the kinds the home offers changed. The next review starts afresh.
func TestARefusedStartKeepsTheSettings(t *testing.T) {
	a, backend := atResults(t, stoppedReview())
	a.Update(press("C"))
	a.Update(press("m"))
	typeText(a, "6")
	a.Update(press("enter"))
	_, cmd := a.Update(press("enter"))
	run(a, cmd)
	asked := backend.estimated[0]
	a.Update(press("y"))
	run(a, a.runEvents(runMsg{done: true, result: reviewapp.Result{Code: 2, Problem: "The review is no longer the one estimated. Nothing was sent. Get a new estimate.", EstimateChanged: true}}))
	home := backend.home
	choice := *home.Choice
	choice.Kinds = slices.Insert(slices.Clone(choice.Kinds), 0, reviewapp.KindChoice{Kind: reviewapp.KindSinceLast, Available: true})
	home.Choice = &choice
	a.Update(homeMsg(home))
	wantAll(t, view(a), "no longer the one estimated")
	a.Update(press("r"))
	if request, ok := a.codebaseRequest(); !ok || a.current != screenStart || a.selectedKind() != reviewapp.KindCodebase || *request.MaxCostMicroUSD != *asked.MaxCostMicroUSD ||
		request.Path != asked.Path || request.Note != asked.Note || request.Checks != asked.Checks || request.MaxUnits != 60 {
		t.Fatalf("kind %q, settings %+v, want %+v", a.selectedKind(), request, asked)
	}
	a.Update(press("esc"))
	a.Update(press("r"))
	if a.selectedKind() != "" || a.maxUnits != 0 {
		t.Fatalf("kind %q, limit %d", a.selectedKind(), a.maxUnits)
	}
}

// Text of the repository and the models in a result reaches the terminal
// without control or format characters.
func TestHostileTextInResultsIsNotSentToTheTerminal(t *testing.T) {
	const hostile = "a\x1b[2J\x1b]0;x\a\u009b31m\u202eb\r\n\x7fc"
	review := stoppedReview(codebaseFindings()...)
	for index := range review.Findings {
		finding := &review.Findings[index]
		finding.Title, finding.Claim, finding.Fix, finding.Path, finding.Module, finding.Category = hostile, hostile, hostile, hostile, hostile, hostile
		finding.Reviewers, finding.AlsoReportedAs, finding.SeverityReason = []string{hostile}, []string{hostile}, hostile
	}
	review.Branch, review.Failure, review.FailureHint, review.Note, review.Unfinished = hostile, hostile, hostile, hostile, []string{hostile}
	review.ReadingOrder, review.Regressions = []string{hostile}, []reviewapp.Regression{{Test: hostile}}
	review.Excluded = []reviewapp.ExcludedFile{{Path: hostile, Glob: hostile}}
	review.Checks = []reviewapp.Check{{Name: hostile, Status: "failed", Reason: hostile, Evidence: []string{hostile}}}
	review.Codebase.LeftOut, review.Codebase.RepositoryChecks.Summary, review.Codebase.RepositoryChecks.Entries = hostile, hostile, []string{hostile}
	a, _ := atResults(t, review)
	a.findings.source[headCommit+":"+hostile] = sourceLines{lines: []string{"", "", "", hostile}}
	a.Update(press("enter"))
	for _, size := range [][2]int{{80, 160}, {200, 160}} {
		a.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		for _, open := range []string{"", "a", "esc"} {
			if open != "" {
				a.Update(press(open))
			}
			screen := a.View().Content
			if !strings.Contains(ansi.Strip(screen), "a[2J]0;x31m") {
				t.Fatalf("the text does not show:\n%s", ansi.Strip(screen))
			}
			for _, bad := range []string{"\x1b[2J", "\x1b]", "\a", "\u009b", "\u202e", "\r", "\x7f"} {
				if strings.Contains(screen, bad) {
					t.Errorf("%v %q: %q reaches the terminal", size, open, bad)
				}
			}
		}
	}
}
