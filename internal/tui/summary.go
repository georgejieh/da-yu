package tui

import (
	"context"
	"reflect"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/georgejieh/da-yu/internal/reviewapp"
)

// summaryState is the kept codebase summary and the writing of a new one.
type summaryState struct {
	// view is the kept summary, nil until it is read. reads counts the reads,
	// of which only the last one shows.
	view   *reviewapp.SummaryView
	reads  int
	offset int
	sourceChoice
	// note and costCap are the settings of a new summary.
	note, costCap  textBox
	estimate       *summaryEstimate
	estimateOffset int
	// write is the summary being written, if any, and result how the last one
	// ended.
	write  *pending
	result *reviewapp.SummaryResult
}

// summaryEstimate is the estimate of the summary request asks for. result is
// nil while it runs.
type summaryEstimate struct {
	pending
	request reviewapp.SummaryRequest
	result  *reviewapp.SummaryEstimate
}

type (
	summaryViewMsg struct {
		read int
		view reviewapp.SummaryView
	}
	summaryEstimateMsg reviewapp.SummaryEstimate
	summaryResultMsg   reviewapp.SummaryResult
)

var summaryCap = capWords{"The summary stops before its spending could pass this, and then none is kept", "request"}

func (s *summaryState) estimating() bool { return s.estimate != nil && s.estimate.result == nil }

// sources are the cited lines of the kept summary.
func (s *summaryState) sources() []citedLines {
	var out []citedLines
	if s.view != nil {
		for _, section := range s.view.Sections {
			out = append(out, statementSources(s.view.Commit, section.Statements)...)
		}
	}
	return out
}

// request is the summary the settings ask for, or false when the cost cap is
// not an amount.
func (s *summaryState) request() (reviewapp.SummaryRequest, bool) {
	limit, ok := s.costCap.amount()
	return reviewapp.SummaryRequest{Note: strings.TrimSpace(s.note.text), MaxCostMicroUSD: limit}, ok
}

// ready is the estimate a summary can start from: one that found no problem,
// of the settings as they are now.
func (s *summaryState) ready() *summaryEstimate {
	e := s.estimate
	if e == nil || e.result == nil || e.result.Code != 0 || e.result.ID == "" {
		return nil
	}
	if request, ok := s.request(); !ok || !reflect.DeepEqual(request, e.request) {
		return nil
	}
	return e
}

// homeSummary opens the codebase summary.
func (a *app) homeSummary() tea.Cmd {
	if !a.home.Ready {
		a.status = "set up this repository first: press s"
		return nil
	}
	a.current, a.summary.offset, a.summary.sourceChoice = screenSummary, 0, sourceChoice{}
	return a.loadSummary()
}

func (a *app) loadSummary() tea.Cmd {
	a.summary.reads++
	read := a.summary.reads
	return func() tea.Msg { return summaryViewMsg{read, a.backend.Summary(a.ctx)} }
}

func (a *app) showSummary(msg summaryViewMsg) {
	if msg.read == a.summary.reads {
		a.summary.view, a.summary.sourceChoice = &msg.view, sourceChoice{}
	}
}

// summaryKey handles a key of the codebase summary.
func (a *app) summaryKey(pressed string) tea.Cmd {
	s := &a.summary
	if s.choosing {
		if pressed == "esc" || pressed == "tab" {
			s.sourceChoice = sourceChoice{}
			return nil
		}
		return a.sourceKey(pressed, &s.sourceChoice, s.sources())
	}
	if a.scrollKey(pressed, &s.offset) {
		return nil
	}
	switch pressed {
	case "esc", "q":
		a.current = screenHome
	case "tab":
		if len(s.sources()) == 0 {
			a.status = "no summary here cites lines of a file"
			return nil
		}
		s.sourceChoice = sourceChoice{choosing: true, follow: true}
	case "n", "m", "enter":
		switch {
		case s.write != nil:
			a.status = "a summary is being written"
		case pressed == "n":
			a.editing = &s.note
		case pressed == "m":
			a.editing = &s.costCap
		default:
			return a.estimateSummary()
		}
	}
	return nil
}

// estimateSummary shows the estimate of the settings, and makes one unless it
// is there. An estimate sends nothing to a model.
func (a *app) estimateSummary() tea.Cmd {
	s := &a.summary
	request, ok := s.request()
	if !ok {
		a.editing, a.status = &s.costCap, notAnAmount
		return nil
	}
	a.current, s.estimateOffset = screenSummaryEstimate, 0
	if s.ready() != nil {
		return nil
	}
	ctx, cancel := context.WithCancel(a.ctx)
	s.estimate = &summaryEstimate{pending: pending{started: a.now(), cancel: cancel}, request: request}
	estimate := func() tea.Msg {
		defer cancel()
		return summaryEstimateMsg(a.backend.EstimateSummary(ctx, request))
	}
	return tea.Batch(estimate, a.tick())
}

// stopSummaryEstimate cancels a running estimate, which then ends with a
// summaryEstimateMsg.
func (a *app) stopSummaryEstimate() {
	if a.summary.estimating() {
		a.summary.estimate.stop()
	}
}

// summaryEstimateEnded shows the estimate, or the summary again when it was
// stopped.
func (a *app) summaryEstimateEnded(msg summaryEstimateMsg) tea.Cmd {
	s := &a.summary
	if !s.estimating() {
		return nil
	}
	result := reviewapp.SummaryEstimate(msg)
	s.estimate.result = &result
	if s.estimate.stopping {
		s.estimate, a.current = nil, screenSummary
	}
	if a.quitting && !a.busy() {
		return tea.Quit
	}
	return nil
}

// summaryEstimateKey handles a key of the estimate. Only y starts the summary.
func (a *app) summaryEstimateKey(pressed string) tea.Cmd {
	s := &a.summary
	if a.scrollKey(pressed, &s.estimateOffset) {
		return nil
	}
	switch pressed {
	case "esc", "q":
		if s.estimating() {
			a.stopSummaryEstimate()
		} else {
			a.current = screenSummary
		}
	case "enter":
		if s.ready() != nil {
			a.status = "enter does not start a summary: press y"
		}
	case "y":
		if !a.held {
			return a.writeSummary()
		}
	case "m":
		if !s.estimating() {
			a.current = screenSummary
			a.editCap(&s.costCap, s.estimate.result.NeedsCapMicroUSD)
		}
	}
	return nil
}

// writeSummary starts the estimated summary under the cap of its estimate,
// and drops the estimate, so that one estimate starts one summary.
func (a *app) writeSummary() tea.Cmd {
	s := &a.summary
	e := s.ready()
	if e == nil {
		return nil
	}
	request := e.request
	request.EstimateID, request.MaxCostMicroUSD = e.result.ID, e.result.Cost.CapMicroUSD
	ctx, cancel := context.WithCancel(a.ctx)
	s.estimate, s.result, s.write = nil, nil, &pending{started: a.now(), cancel: cancel}
	a.current = screenSummary
	write := func() tea.Msg {
		defer cancel()
		return summaryResultMsg(a.backend.WriteSummary(ctx, request))
	}
	return tea.Batch(write, a.tick())
}

// stopSummary stops the summary being written, whose end still arrives, and
// reports false when there is none to stop.
func (a *app) stopSummary() bool {
	if a.summary.write == nil || a.summary.write.stopping {
		return false
	}
	a.summary.write.stop()
	return true
}

// summaryWriteEnded shows how the summary ended, and the one that is kept now.
func (a *app) summaryWriteEnded(msg summaryResultMsg) tea.Cmd {
	s := &a.summary
	if s.write == nil {
		return nil
	}
	s.write = nil
	if a.quitting && !a.busy() {
		return tea.Quit
	}
	result := reviewapp.SummaryResult(msg)
	status := "the new codebase summary is written"
	if result.Code != 0 {
		status = "no new codebase summary: press S on the home screen"
		if result.Problem == "" {
			result.Problem = "It could not be written."
		}
	}
	s.result, s.offset = &result, 0
	if a.current != screenSummary {
		a.status = status
	}
	return tea.Batch(a.loadHome(), a.loadSummary())
}

// summaryView is the kept summary above the settings of a new one, or how
// long one is being written.
func (a *app) summaryView() string {
	s := &a.summary
	width := a.inner() - 4
	title := "New summary"
	var settings []string
	var caret *tea.Position
	if s.write != nil {
		title = "Writing a new summary"
		if s.write.stopping {
			title = "Stopping the summary"
		}
		settings = append([]string{a.running(*s.write)}, a.paragraph("This can take a few minutes. The kept summary stays until the new one is written.", a.theme.muted, width)...)
	} else {
		for _, field := range []kindField{{"Note", &s.note, "press n to write one for the model"}, {"Cost cap", &s.costCap, "from the expected cost"}} {
			lines, at := a.fieldLines(field, max(a.rows()/5, 2), a.summaryFieldRoom())
			if at != nil {
				caret = &tea.Position{X: at.X, Y: len(settings) + at.Y}
			}
			settings = append(settings, lines...)
		}
	}
	height := a.rows() - len(settings) - 2
	lines, selected := a.summaryLines(width)
	if s.follow {
		s.offset, s.follow = s.start(len(lines), height-2, selected), false
	}
	shown, note := scrolled(lines, height-2, &s.offset)
	if caret != nil {
		a.caret = &tea.Position{X: 3 + caret.X, Y: 2 + height + caret.Y}
	}
	body := a.box("Kept summary", note, shown, a.inner(), height, a.editing == nil) + "\n" + a.box(title, "", settings, a.inner(), len(settings)+2, a.editing != nil)

	var keys []key
	switch {
	case a.editing == &s.note:
		keys = []key{{"enter", "new line"}, {"ctrl+u", "clear"}, {"esc", "done"}}
	case a.editing != nil:
		keys = []key{{"enter", "done"}, {"ctrl+u", "clear"}, {"esc", "done"}}
	case s.choosing:
		keys = []key{{"↑↓", "source"}, {"enter", "show or hide its code"}, {"esc", "back to the summary"}}
	default:
		keys = []key{{"enter", "estimate the cost"}, {"n", "note"}, {"m", "cost cap"}}
		if s.write != nil {
			keys = []key{{"ctrl+c", "stop the summary"}}
		}
		if len(s.sources()) > 0 {
			keys = append(keys, key{"tab", "sources"})
		}
		keys = append(keys, key{"pgdn", "scroll"}, key{"?", "help"}, key{"esc", "back"})
	}
	return a.screen(a.header("Codebase summary", ""), body, a.footer(keys, a.status))
}

// summaryFieldRoom is the width of the settings of a new summary.
func (a *app) summaryFieldRoom() int { return a.inner() - 4 - 2 - kindNameWidth }

// summaryLines are how the last summary ended and the kept summary, and the
// line of the chosen source.
func (a *app) summaryLines(width int) (lines []string, selected int) {
	s := &a.summary
	talk := a.newTranscript(width)
	if ended := s.result; ended != nil {
		if ended.Code == 0 {
			talk.lines = a.marked(a.theme.state("ok"), "The new summary is written. It cost "+spentText(ended.CostMicroUSD, ended.CostKnown)+" for "+count(ended.Requests, "request")+".", talk.width)
		} else {
			talk.lines = a.problemLines("No new summary. "+ended.Problem, ended.Hint, talk.width)
			if ended.Requests > 0 {
				talk.add(reviewapp.SentText(ended.Requests, ended.CostMicroUSD, ended.CostKnown), a.theme.muted)
			}
		}
		talk.lines = a.figureLines(talk.lines, nil, ended.Notices, talk.width)
		talk.gap()
	}
	view := s.view
	switch {
	case view == nil:
		return append(talk.lines, a.muted("Reading the summary…")), 0
	case view.Code != 0:
		return append(talk.lines, a.problemLines(view.Problem, view.Hint, talk.width)...), 0
	}
	mark := ""
	switch view.State {
	case reviewapp.SummaryUsed:
		mark = a.theme.state("ok")
	case reviewapp.SummaryLeftOut:
		mark = a.theme.state("attention")
	}
	talk.lines = append(talk.lines, a.marked(mark, view.Sentence, talk.width)...)
	if view.Commit != "" {
		written := "Written by " + safeLine(view.Model) + " for commit " + short(view.Commit) + " · " + a.recordedWhen(view.WrittenAt)
		if view.FilesChangedSince != nil {
			written += " · " + count(*view.FilesChangedSince, "file") + " changed since"
		}
		talk.add(written, a.theme.muted)
	}
	first := 0
	for _, section := range view.Sections {
		talk.say(safeLine(section.Title), "", "")
		if at, ok := talk.statements(view.Commit, section.Statements, s.sourceChoice, first); ok {
			selected = at
		}
		first += len(statementSources(view.Commit, section.Statements))
	}
	if len(view.Details) > 0 {
		talk.gap()
	}
	for _, detail := range view.Details {
		talk.add(detail, a.theme.muted)
	}
	return talk.lines, selected
}

func (a *app) summaryEstimateView() string {
	s := &a.summary
	e := s.estimate
	if e.result == nil {
		return a.estimatingView("codebase summary", "Estimating the summary", "Planning the requests and their cost. Nothing is sent to a model.", e.pending)
	}
	var keys []key
	if s.ready() != nil {
		keys = append(keys, key{"y", "write the summary"})
	}
	width, figures := a.inner()-4, *e.result
	var rows [][2]string
	if figures.Commit != "" {
		rows = append([][2]string{{"Summarizes", "The codebase at " + short(figures.Commit)}}, costRows(figures.Cost, summaryCap)...)
		rows = append(rows, [2]string{"Sends facts to", safeLine(figures.Destination)}, [2]string{"Scope", safeLine(figures.Scope)}, [2]string{"Left out", safeLine(figures.Cut)})
	}
	lines := a.figureLines(a.problemLines(figures.Problem, figures.Hint, width), rows, figures.Notices, width)
	return a.estimatedView("codebase summary", lines, &s.estimateOffset, append(keys, capKey(figures.NeedsCapMicroUSD)))
}
