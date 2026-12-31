package tui

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/georgejieh/da-yu/internal/reviewapp"
	"github.com/georgejieh/da-yu/spending"
)

// incomplete reports a review whose result is no clean one, though it may
// list no finding: one that did not reach its end, or one that left something
// undecided.
func incomplete(review reviewapp.Review) bool {
	return !review.Finished || review.Status == "incomplete"
}

func incompleteCodebase(review reviewapp.Review) bool {
	return review.Kind == reviewapp.KindCodebase && incomplete(review)
}

// incompleteText is the result of an incomplete codebase review with the
// units it finished and the problems it found, those you ignored left out.
func incompleteText(review reviewapp.Review) string {
	var parts []string
	if scope := review.Codebase; scope != nil && !review.Finished {
		parts = append(parts, fmt.Sprintf("%d of %s", scope.UnitsFinished, count(scope.Units, "unit")))
	}
	problems := 0
	for _, finding := range review.Findings {
		if !finding.Ignored {
			problems++
		}
	}
	if problems > 0 {
		parts = append(parts, count(problems, "problem"))
	}
	if len(parts) == 0 {
		return "incomplete"
	}
	return "incomplete: " + strings.Join(parts, ", ")
}

// moduleName names a module in the list.
func moduleName(name string) string {
	if name == "." {
		return "Top folder"
	}
	return safeLine(name)
}

// sameGroup reports two findings that state one defect at two places. A
// finding you ignored stands alone.
func sameGroup(a, b reviewapp.Finding) bool {
	return a.Group > 0 && a.Group == b.Group && !a.Ignored && !b.Ignored
}

// byModule puts the listed findings, in rank order, under their modules, the
// module with the best-ranked finding first. Of a group only the best-ranked
// finding shows, with the others after it when the group is open.
func byModule(findings []reviewapp.Finding, listed []int, open map[int]bool) []int {
	var modules []string
	entries, groups := map[string][]int{}, map[int][]int{}
	for _, index := range listed {
		finding := findings[index]
		if finding.Group > 0 && !finding.Ignored {
			groups[finding.Group] = append(groups[finding.Group], index)
			if len(groups[finding.Group]) > 1 {
				continue
			}
		}
		if _, known := entries[finding.Module]; !known {
			modules = append(modules, finding.Module)
		}
		entries[finding.Module] = append(entries[finding.Module], index)
	}
	var shown []int
	for _, module := range modules {
		for _, index := range entries[module] {
			shown = append(shown, index)
			if group := findings[index].Group; open[group] && !findings[index].Ignored && group > 0 {
				shown = append(shown, groups[group][1:]...)
			}
		}
	}
	return shown
}

// relist works out the findings the list shows at its level.
func (a *app) relist() {
	view := &a.findings
	view.listed = shownFindings(view.review.Findings, view.level)
	view.shown = view.listed
	if view.review.Kind == reviewapp.KindCodebase {
		view.shown = byModule(view.review.Findings, view.listed, view.open)
	}
}

// isPlace reports that the shown finding at position is one more place of
// the one above it.
func (a *app) isPlace(position int) bool {
	findings, shown := a.findings.review.Findings, a.findings.shown
	return a.findings.review.Kind == reviewapp.KindCodebase && position > 0 && sameGroup(findings[shown[position-1]], findings[shown[position]])
}

// morePlaces counts the other listed places of a finding's defect.
func (a *app) morePlaces(finding reviewapp.Finding) int {
	if a.findings.review.Kind != reviewapp.KindCodebase {
		return 0
	}
	places := 0
	for _, index := range a.findings.listed {
		if sameGroup(finding, a.findings.review.Findings[index]) {
			places++
		}
	}
	return max(places-1, 0)
}

func (a *app) hasPlaces() bool {
	finding, ok := a.selected()
	return ok && a.morePlaces(finding) > 0
}

// togglePlaces lists or hides the other places of the selected finding, and
// selects the first.
func (a *app) togglePlaces() {
	if !a.hasPlaces() {
		return
	}
	finding, _ := a.selected()
	for a.isPlace(a.findings.cursor) {
		a.selectFinding(a.findings.cursor - 1)
	}
	a.findings.open[finding.Group] = !a.findings.open[finding.Group]
	a.relist()
}

// moduleLines are the findings under their modules, and the lines of the
// selected one.
func (a *app) moduleLines(room, each int) (lines []string, selected int) {
	module := ""
	for position, index := range a.findings.shown {
		finding := a.findings.review.Findings[index]
		place := a.isPlace(position)
		if !place && finding.Module != module {
			module = finding.Module
			lines = append(lines, a.muted(truncate(moduleName(module), room)))
		}
		current := position == a.findings.cursor
		if current {
			selected = len(lines)
		}
		if place {
			lines = append(lines, a.row(current, room, span{strings.Repeat(" ", severityColumn), a.theme.muted, false}, span{"also " + a.findingPlace(finding, "", room-7-severityColumn), a.theme.muted, false}))
			continue
		}
		lines = append(lines, a.findingRows(finding, current, room, each)...)
	}
	return lines, selected
}

// canContinue reports a codebase review that stopped before its last run.
func (a *app) canContinue() bool {
	review := a.findings.review
	return review != nil && review.Codebase != nil && review.Codebase.Stop != ""
}

// continueReview opens the settings of the review shown, which stopped, with
// an empty cost cap. Nothing is estimated yet.
func (a *app) continueReview() {
	if !a.canContinue() {
		return
	}
	if a.run != nil {
		a.status = "a review is running: wait for its end or stop it"
		return
	}
	if len(a.kindRows()) == 0 {
		a.status = "set up this repository first"
		return
	}
	review := a.findings.review
	scope := review.Codebase
	a.selectKind(reviewapp.KindCodebase)
	a.checks, a.modelChecks, a.fresh, a.estimate, a.keepSettings = "skip", false, false, nil, false
	if scope.ChecksRun {
		a.checks = "run"
	}
	a.folder.set("")
	if scope.Path != "." {
		a.folder.set(scope.Path)
	}
	a.costCap.set("")
	a.note.set(review.Note)
	a.maxUnits = scope.MaxUnits
	a.editing, a.current = nil, screenStart
}

// incompleteNotes say how much an incomplete codebase review covered and how
// to go on with it.
func (a *app) incompleteNotes(width int) []string {
	review := a.findings.review
	if !incompleteCodebase(*review) {
		return nil
	}
	if review.Finished {
		return a.paragraph("! Incomplete: at least one run left something undecided, so this is not a clean result.", a.theme.warn, width)
	}
	lines := a.paragraph("! Incomplete: not every unit was reviewed to the end.", a.theme.warn, width)
	scope := review.Codebase
	if scope == nil {
		return lines
	}
	lines = append(lines, a.paragraph(fmt.Sprintf("%d of %s and %d of %s were. The findings come only from the runs that finished.",
		scope.UnitsFinished, count(scope.Units, "unit"), scope.Files, count(scope.PlannedFiles, "file")), a.theme.text, width)...)
	if a.canContinue() {
		lines = append(lines, a.paragraph("Press C to estimate the rest. The review goes on only while HEAD is "+short(review.Head)+" and the setup is the same. Otherwise the estimate is for a new one.", a.theme.muted, width)...)
	}
	return lines
}

// checkEntries are what the repository's checks found.
func (a *app) checkEntries(checks reviewapp.RepositoryChecks, width int) []string {
	lines := a.paragraph(checks.Summary, a.theme.text, width)
	for _, entry := range checks.Entries {
		for index, line := range wrap(entry, width-2) {
			lines = append(lines, map[bool]string{true: "- ", false: "  "}[index == 0]+a.plain(line))
		}
	}
	if more := checks.EntriesNotKept; more > 0 {
		text := fmt.Sprintf("%d more entries were not kept.", more)
		if more == 1 {
			text = "1 more entry was not kept."
		}
		lines = append(lines, a.paragraph(text, a.theme.muted, width)...)
	}
	return lines
}

// stopWords word why a codebase review stopped before its last run.
var stopWords = map[string]string{
	"cost_cap":           "the review stopped at the cost cap",
	"spending_limit":     "the review stopped at a spending limit",
	"canceled":           "the review was stopped",
	"repeating_failure":  "the review stopped after a failure that would repeat",
	"spend_not_recorded": "the spending could not be recorded",
	"session_not_closed": "a run did not close",
}

// coverageNotes are what a codebase review left out, reused and spent.
func (a *app) coverageNotes(review reviewapp.Review, width int) []string {
	scope := review.Codebase
	var lines []string
	say := func(label, value string) {
		lines = append(lines, a.paragraph(label+": "+value, a.theme.text, width)...)
	}
	if scope.UnitsLeftOut > 0 {
		why := stopWords[scope.Stop]
		if why == "" {
			why = "the review stopped"
		}
		say("Units left out", fmt.Sprintf("%d, because %s", scope.UnitsLeftOut, why))
	}
	if scope.LeftOut != "" {
		say("Files left out", scope.LeftOut)
	}
	if scope.FindingsNotKept > 0 {
		say("Findings not kept", count(scope.FindingsNotKept, "lower-ranked finding")+" did not fit in the review history")
	}
	if scope.RunsReused > 0 {
		say("Reused", count(scope.RunsReused, "run")+" sent nothing, because a stored result of the same request was used")
	}
	spent := spentText(review.CostMicroUSD, review.CostKnown)
	if scope.CapMicroUSD != nil {
		spent += " of the " + spending.FormatUSD(*scope.CapMicroUSD) + " cost cap"
	}
	say("Spent", spent)
	return lines
}

// placesMark says how many places a finding's entry stands for.
func (a *app) placesMark(finding reviewapp.Finding) string {
	more := a.morePlaces(finding)
	switch {
	case more == 0:
		return ""
	case a.findings.open[finding.Group]:
		return " · " + count(more+1, "place")
	}
	return " · and " + count(more, "more place")
}

// findingRows are a finding's rows in the list: its title and place on one
// row, or on two.
func (a *app) findingRows(finding reviewapp.Finding, selected bool, room, each int) []string {
	places := a.placesMark(finding)
	label := strings.ToUpper(finding.Severity)
	severity := span{label, a.theme.severity(finding.Severity), true}
	gap := span{strings.Repeat(" ", max(severityColumn-lipgloss.Width(label), 1)), a.theme.text, false}
	if each == 2 {
		return []string{a.row(selected, room, severity, gap, span{finding.Title, a.theme.text, false}),
			a.row(selected, room, span{strings.Repeat(" ", severityColumn), a.theme.muted, false}, span{a.findingPlace(finding, places, room-2-severityColumn), a.theme.muted, false})}
	}
	title := room - 2 - severityColumn
	place := a.findingPlace(finding, places, title/2-2)
	return []string{a.row(selected, room, severity, gap, span{fit(finding.Title, title-lipgloss.Width(place)-2) + "  ", a.theme.text, false}, span{place, a.theme.muted, false})}
}
