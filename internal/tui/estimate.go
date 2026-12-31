package tui

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/georgejieh/da-yu/internal/reviewapp"
	"github.com/georgejieh/da-yu/spending"
)

// codebaseEstimate is the estimate of the codebase review request asks for.
// result is nil while it runs.
type codebaseEstimate struct {
	pending
	request reviewapp.ReviewRequest
	result  *reviewapp.CodebaseEstimate
}

type estimateMsg reviewapp.CodebaseEstimate

// codebaseRequest is the codebase review the settings ask for, or false when
// the cost cap is not an amount.
func (a *app) codebaseRequest() (reviewapp.ReviewRequest, bool) {
	request := reviewapp.ReviewRequest{Kind: reviewapp.KindCodebase, Checks: a.checks, Note: strings.TrimSpace(a.note.text), Path: strings.TrimSpace(a.folder.text), Fresh: a.fresh, MaxUnits: a.maxUnits}
	limit, ok := a.costCap.amount()
	request.MaxCostMicroUSD = limit
	return request, ok
}

// amount is the amount typed, nil for none, or false when it is not one.
func (b *textBox) amount() (*uint64, bool) {
	if b.text == "" {
		return nil, true
	}
	limit, err := spending.ParseUSD(b.text)
	return &limit, err == nil
}

// notAnAmount says how to type an amount.
const notAnAmount = "type an amount with at most two decimals, such as 10 or 25.50"

// readyEstimate is the estimate a review can start from: one that found no
// problem, of the settings as they are now.
func (a *app) readyEstimate() *codebaseEstimate {
	e := a.estimate
	if e == nil || e.result == nil || e.result.Code != 0 || e.result.ID == "" {
		return nil
	}
	if request, ok := a.codebaseRequest(); !ok || !reflect.DeepEqual(request, e.request) {
		return nil
	}
	return e
}

// estimating reports an estimate that runs.
func (a *app) estimating() bool { return a.estimate != nil && a.estimate.result == nil }

// estimateCodebase shows the estimate of the settings, and makes one unless
// it is there. An estimate sends nothing to a model.
func (a *app) estimateCodebase() tea.Cmd {
	request, ok := a.codebaseRequest()
	if !ok {
		a.editing, a.status = &a.costCap, notAnAmount
		return nil
	}
	a.current, a.estimateOffset = screenEstimate, 0
	if a.readyEstimate() != nil {
		return nil
	}
	ctx, cancel := context.WithCancel(a.ctx)
	a.estimate = &codebaseEstimate{pending: pending{started: a.now(), cancel: cancel}, request: request}
	estimate := func() tea.Msg {
		defer cancel()
		return estimateMsg(a.backend.EstimateCodebase(ctx, request))
	}
	return tea.Batch(estimate, a.tick())
}

// stopEstimate cancels a running estimate, which then ends with an
// estimateMsg.
func (a *app) stopEstimate() {
	if a.estimating() {
		a.estimate.stop()
	}
}

// estimateEnded shows the estimate, or the settings again when it was
// stopped.
func (a *app) estimateEnded(msg estimateMsg) tea.Cmd {
	if !a.estimating() {
		return nil
	}
	result := reviewapp.CodebaseEstimate(msg)
	stopped := a.estimate.stopping
	a.estimate.result = &result
	if stopped {
		a.estimate, a.current = nil, screenStart
	}
	if a.quitting && !a.busy() {
		return tea.Quit
	}
	return nil
}

// canStartOver reports an estimate with a stopped review to leave behind, or
// one that already does.
func (e *codebaseEstimate) canStartOver() bool {
	return e.result != nil && (e.result.CanStartOver || e.result.Unfinished != nil || e.request.Fresh)
}

// estimateKey handles a key of the estimate. Only y starts the review.
func (a *app) estimateKey(pressed string) tea.Cmd {
	if a.scrollKey(pressed, &a.estimateOffset) {
		return nil
	}
	switch pressed {
	case "esc", "q":
		if a.estimating() {
			a.stopEstimate()
		} else {
			a.current = screenStart
		}
	case "enter":
		if a.readyEstimate() != nil {
			a.status = "enter does not start a review: press y"
		}
	case "y":
		if !a.held {
			return a.startEstimated()
		}
	case "m":
		if !a.estimating() {
			a.current = screenStart
			a.editCap(&a.costCap, a.estimate.result.NeedsCapMicroUSD)
		}
	case "F":
		if a.estimate.canStartOver() {
			a.fresh = !a.fresh
			return a.estimateCodebase()
		}
	}
	return nil
}

// scrollKey moves offset when pressed is a key that scrolls. The view brings
// the offset into range.
func (a *app) scrollKey(pressed string, offset *int) bool {
	page := max(a.rows()-3, 1)
	switch pressed {
	case "down", "j":
		*offset++
	case "up", "k":
		*offset--
	case "pgdown", "space":
		*offset += page
	case "pgup":
		*offset -= page
	default:
		return false
	}
	return true
}

// editCap edits a cost cap, filled in with need when there is one.
func (a *app) editCap(box *textBox, need uint64) {
	if need > 0 {
		box.set(strings.TrimPrefix(spending.FormatUSD(need), "$"))
	}
	a.editing = box
}

// startEstimated starts the estimated review under the cap of its estimate,
// and drops the estimate, so that one estimate starts one review.
func (a *app) startEstimated() tea.Cmd {
	e := a.readyEstimate()
	if e == nil {
		return nil
	}
	a.estimate = nil
	request := e.request
	request.EstimateID, request.MaxCostMicroUSD = e.result.ID, e.result.Cost.CapMicroUSD
	return a.start(request)
}

func (a *app) estimateView() string {
	e := a.estimate
	if e.result == nil {
		return a.estimatingView("codebase review", "Estimating the review", "Planning the units and their cost. Nothing is sent to a model.", e.pending)
	}
	var keys []key
	if a.readyEstimate() != nil {
		start := "start the review"
		if e.result.Unfinished != nil {
			start = "continue the review"
		}
		keys = append(keys, key{"y", start})
	}
	keys = append(keys, capKey(e.result.NeedsCapMicroUSD))
	switch {
	case e.request.Fresh:
		keys = append(keys, key{"F", "do not start over"})
	case e.canStartOver():
		keys = append(keys, key{"F", "start over"})
	}
	return a.estimatedView("codebase review", a.estimateLines(a.inner()-4), &a.estimateOffset, keys)
}

// estimatingView is the screen of an estimate of what while it runs.
func (a *app) estimatingView(what, title, text string, work pending) string {
	keys := []key{{"?", "help"}, {"esc", "stop the estimate"}}
	if work.stopping {
		title, keys = "Stopping the estimate", keys[:1]
	}
	lines := []string{a.running(work), ""}
	lines = append(lines, a.paragraph(text, a.theme.text, a.inner()-4)...)
	return a.screen(a.header("Estimate", what), a.box(title, "", lines, a.inner(), len(lines)+2, true), a.footer(keys, a.status))
}

// running is the spinner of work and how long it has run.
func (a *app) running(work pending) string {
	return a.theme.fg(a.theme.run).Render(spinner[a.frame%len(spinner)]) + " " + a.muted(a.now().Sub(work.started).Round(time.Second).String())
}

// estimatedView is the screen of an estimate of what, with the keys that act
// on it.
func (a *app) estimatedView(what string, lines []string, offset *int, keys []key) string {
	size := min(len(lines)+2, a.rows())
	shown, more := scrolled(lines, size-2, offset)
	return a.screen(a.header("Estimate", what), a.box("Estimate", more, shown, a.inner(), size, true), a.footer(append(keys, key{"?", "help"}, key{"esc", "settings"}), a.status))
}

// capKey is the key that changes the cost cap, to need when there is one.
func capKey(need uint64) key {
	if need > 0 {
		return key{"m", "set a cap of " + spending.FormatUSD(need)}
	}
	return key{"m", "cost cap"}
}

// estimateLines are what an estimate found, what must be known before a
// start first.
func (a *app) estimateLines(width int) []string {
	figures := *a.estimate.result
	lines := a.problemLines(figures.Problem, figures.Hint, width)
	if stopped := figures.Unfinished; stopped != nil {
		lines = append(lines, a.marked(a.theme.state("attention"), fmt.Sprintf("A stopped review did %d of %s (%s spent). Starting continues it, and what it spent counts toward the cost cap.", stopped.UnitsDone, count(figures.Units, "unit"), spentText(stopped.SpentMicroUSD, stopped.SpentExact)), width)...)
	}
	if a.estimate.request.Fresh && figures.Code == 0 {
		lines = append(lines, a.marked("", "This starts over and does not continue a stopped review.", width)...)
	}
	var rows [][2]string
	if figures.Units > 0 {
		rows = estimateRows(figures)
	}
	return a.figureLines(lines, rows, figures.Notices, width)
}

// marked is text on lines beside a mark.
func (a *app) marked(mark, text string, width int) []string {
	lines := wrap(safeLine(text), width-2)
	for index, line := range lines {
		lines[index] = pad(mark, 2) + a.plain(line)
		mark = ""
	}
	return lines
}

// problemLines say what is wrong, if anything, and the commands that help.
func (a *app) problemLines(problem, hint string, width int) []string {
	if problem == "" {
		return nil
	}
	lines := a.marked(a.theme.state("fail"), problem, width)
	for _, next := range strings.Split(hint, "\n") {
		if next != "" {
			lines = append(lines, a.command(printable(next), 2, width)...)
		}
	}
	return lines
}

// figureLines adds the rows that have a value and the notices to lines.
func (a *app) figureLines(lines []string, rows [][2]string, notices []string, width int) []string {
	if len(lines) > 0 && len(rows) > 0 {
		lines = append(lines, "")
	}
	for _, row := range rows {
		if row[1] != "" {
			lines = append(lines, a.field("", row[0], row[1], 22, width)...)
		}
	}
	for index, notice := range notices {
		if index == 0 && len(lines) > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, a.paragraph(safeLine(notice), a.theme.muted, width)...)
	}
	return lines
}

// estimateRows are the labels and values of an estimate, the costs before
// the rest.
func estimateRows(figures reviewapp.CodebaseEstimate) [][2]string {
	where := safeLine(figures.Path)
	if where == "" || where == "." {
		where = "The whole repository"
	}
	rows := append([][2]string{
		{"Reviews", where + " at " + short(figures.Head)},
		{"Size", count(figures.Files, "file") + " in " + count(figures.Units, "unit")},
	}, costRows(figures.Cost, reviewCap)...)
	rows = append(rows, [2]string{"Reviewers", safeLine(strings.Join(figures.Reviewers, ", "))}, [2]string{"Sends source to", safeLine(figures.Destination)})
	if figures.Checks {
		rows = append(rows, [2]string{"Repository checks", "Run first"})
	}
	return append(rows, [2]string{"Files left out", safeLine(figures.LeftOut)}, [2]string{"Ranking incomplete", safeLine(strings.Join(figures.Incomplete, ", "))})
}

// costRows are the labels and values of what work sends and costs.
func costRows(cost reviewapp.WorkCost, words capWords) [][2]string {
	requests := fmt.Sprint(cost.Requests)
	switch {
	case cost.Retries == 1:
		requests += ", and up to 1 retry"
	case cost.Retries > 1:
		requests += fmt.Sprintf(", and up to %d retries", cost.Retries)
	}
	rows := [][2]string{{"Requests", requests}}
	if !cost.Free {
		label := "Expected"
		if cost.PriceUnknown > 0 {
			label = "Expected, known prices"
		}
		rows = append(rows, [2]string{label, spending.FormatUSD(cost.ExpectedMicroUSD)})
	}
	return append(rows, [2]string{"At most", mostText(cost)}, [2]string{"Cost cap", capText(cost, words)})
}

// mostText is the most the work can cost, or that it is not known.
func mostText(cost reviewapp.WorkCost) string {
	most := spending.FormatUSD(cost.MostMicroUSD)
	switch {
	case cost.Free:
		return "Nothing: these models cost nothing per request"
	case cost.PriceUnknown > 0:
		return fmt.Sprintf("Unknown: the price of %d of %s is not known. The others cost at most %s.", cost.PriceUnknown, count(cost.Requests, "request"), most)
	case cost.CapBinds:
		return most + " without the cost cap"
	}
	return most
}

// capWords say what a cost cap that binds does, and what the default cap
// starts no more of.
type capWords struct{ binds, next string }

var reviewCap = capWords{"The review stops before its spending could pass this, even if units are left", "run"}

func capText(cost reviewapp.WorkCost, words capWords) string {
	if cost.CapMicroUSD == nil {
		return "None"
	}
	parts := []string{spending.FormatUSD(*cost.CapMicroUSD)}
	if cost.CapBinds {
		parts = append(parts, words.binds)
	}
	if cost.PriceUnknown > 0 {
		parts = append(parts, "A request of unknown price counts at the setup's limit for one request")
	}
	if cost.StopsAtMicroUSD != nil {
		parts = append(parts, "No new "+words.next+" starts once more than "+spending.FormatUSD(*cost.StopsAtMicroUSD)+" is spent")
	}
	if len(parts) == 1 {
		return parts[0]
	}
	return strings.Join(parts, ". ") + "."
}

// unitsHeight is the height of unitsBox.
const unitsHeight = 4

// unitsBox is how far a codebase review is: a meter of the units done above
// the unit that started last and what was spent.
func (a *app) unitsBox(at reviewapp.UnitProgress, width int) string {
	room := width - 4
	module := safeLine(at.Module)
	path := strings.TrimPrefix(safeLine(at.Path), module+"/")
	if module == "." {
		module = "Top folder"
	}
	left := fmt.Sprintf("Unit %d of %d · %s · ", at.Unit, at.Units, module)
	right := fmt.Sprintf("%d done · %s", at.UnitsDone, spentText(at.SpentMicroUSD, at.SpentExact))
	if at.CapMicroUSD != nil {
		right += " of " + spending.FormatUSD(*at.CapMicroUSD)
	} else {
		right += " spent"
	}
	space := max(room-lipgloss.Width(right)-2, 0)
	left += truncateLeft(path, space-lipgloss.Width(left))
	meter := a.meter(a.theme.run, min(at.UnitsDone, at.Units)*room/max(at.Units, 1), room)
	return a.box("Units", "", []string{meter, a.plain(fit(left, space)) + "  " + a.muted(right)}, width, unitsHeight, false)
}

// spentText is an amount spent, led by "up to" when it is an upper bound.
func spentText(amount uint64, exact bool) string {
	if exact {
		return spending.FormatUSD(amount)
	}
	return "up to " + spending.FormatUSD(amount)
}

// safeLine is model or repository text on one line, without control or
// format characters.
func safeLine(text string) string {
	return printable(oneLine.Replace(text))
}

// count is a number of things, such as "1 unit" or "57 units".
func count(n int, name string) string {
	if n != 1 {
		name += "s"
	}
	return fmt.Sprintf("%d %s", n, name)
}
