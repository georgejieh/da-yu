package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/georgejieh/da-yu/internal/reviewapp"
)

// maxQuestionBytes is the longest question a conversation accepts.
const maxQuestionBytes = 2048

// asking is the conversations about the codebase: the kept ones, the one the
// cursor is on, those opened so far by ID, "" for a new one, the one shown,
// and the question on its way, if any.
type asking struct {
	kept     []reviewapp.ConversationSummary
	loaded   bool
	cursor   int
	threads  map[string]*thread
	shown    *thread
	question *pendingQuestion
}

// thread is a conversation: its turns, the question being written, and what
// the last question reported.
type thread struct {
	id            string
	turns         []askedTurn
	message       textBox
	problem, hint string
	notices       []string
	// sent says what a question without an answer sent and cost, or is empty.
	sent string
	// scroll is how many lines the conversation is scrolled up from its end.
	scroll int
	sourceChoice
}

// sourceChoice is the source that keys choose while choosing is set, the one
// at source, whose code shows when open is set. follow scrolls to it.
type sourceChoice struct {
	choosing, open, follow bool
	source                 int
}

// askedTurn is an answered question; saved is false when the conversation
// does not have it.
type askedTurn struct {
	reviewapp.QuestionTurn
	saved bool
}

// pendingQuestion is the question being answered. One runs at a time.
type pendingQuestion struct {
	pending
	thread *thread
	text   string
}

type (
	questionMsg      reviewapp.QuestionResult
	conversationsMsg []reviewapp.ConversationSummary
	conversationMsg  struct {
		thread *thread
		kept   reviewapp.Conversation
		ok     bool
	}
)

// citedLines are the lines of a file at commit that a source names.
type citedLines struct {
	commit string
	reviewapp.QuestionCitation
}

// sources are the cited lines of the answers, oldest first.
func (t *thread) sources() []citedLines {
	var out []citedLines
	for _, turn := range t.turns {
		out = append(out, statementSources(turn.Commit, turn.Statements)...)
	}
	return out
}

func statementSources(commit string, statements []reviewapp.QuestionStatement) []citedLines {
	var out []citedLines
	for _, statement := range statements {
		for _, cite := range statement.Cites {
			if hasLines(cite) {
				out = append(out, citedLines{commit, cite})
			}
		}
	}
	return out
}

func hasLines(cite reviewapp.QuestionCitation) bool { return cite.Path != "" && cite.StartLine > 0 }

// citeText names the fact a source is of, and its place when it has one.
func citeText(cite reviewapp.QuestionCitation) string {
	place := cite.Path
	if hasLines(cite) {
		place += fmt.Sprintf(":%d", cite.StartLine)
		if cite.EndLine > cite.StartLine {
			place += fmt.Sprintf("-%d", cite.EndLine)
		}
	}
	if cite.Kind == "file" {
		return place
	}
	text := strings.ReplaceAll(cite.Kind, "_", " ") + " " + cite.Label
	if place != "" {
		text += " at " + place
	}
	return text
}

// homeAsk opens the question being answered, or the list of conversations.
func (a *app) homeAsk() tea.Cmd {
	switch {
	case !a.home.Ready:
		a.status = "set up this repository first: press s"
		return nil
	case a.asking.question != nil:
		return a.openThread(a.asking.question.thread.id)
	}
	a.current = screenConversations
	return a.loadConversations()
}

func (a *app) loadConversations() tea.Cmd {
	return func() tea.Msg { return conversationsMsg(a.backend.Conversations(a.ctx)) }
}

// listConversations takes over the kept conversations; the cursor stays on
// the one it was on.
func (a *app) listConversations(kept []reviewapp.ConversationSummary) {
	list := &a.asking
	id := ""
	if list.cursor < len(list.kept) {
		id = list.kept[list.cursor].ID
	}
	list.kept, list.loaded = kept, true
	list.selectID(id)
}

// selectID puts the cursor on the conversation id when it is kept.
func (l *asking) selectID(id string) {
	at := slices.IndexFunc(l.kept, func(c reviewapp.ConversationSummary) bool { return c.ID == id })
	if at < 0 {
		at = min(l.cursor, max(len(l.kept)-1, 0))
	}
	l.cursor = at
}

// openThread shows the conversation id, "" for a new one.
func (a *app) openThread(id string) tea.Cmd {
	t, ok := a.asking.threads[id]
	if !ok {
		t = &thread{id: id, message: textBox{limit: maxQuestionBytes}}
		a.asking.threads[id] = t
	}
	t.scroll, t.choosing, t.open = 0, false, false
	a.asking.shown, a.current = t, screenAsk
	a.asking.selectID(id)
	return a.loadThread(t)
}

// loadThread reads a kept conversation again: a question of `yu ask` may have
// changed it.
func (a *app) loadThread(t *thread) tea.Cmd {
	if t.id == "" {
		return nil
	}
	return func() tea.Msg {
		kept, ok := a.backend.Conversation(a.ctx, t.id)
		return conversationMsg{thread: t, kept: kept, ok: ok}
	}
}

// read takes over the kept turns and leaves those that were not saved in
// their place by time.
func (msg conversationMsg) read() {
	t := msg.thread
	if !msg.ok {
		if t.problem == "" {
			t.problem = "This conversation is no longer kept, or cannot be read."
		}
		return
	}
	unsaved := slices.DeleteFunc(slices.Clone(t.turns), func(turn askedTurn) bool { return turn.saved })
	if len(msg.kept.Turns) < len(t.turns)-len(unsaved) {
		// It was read before the last answer was saved.
		return
	}
	turns := make([]askedTurn, 0, len(msg.kept.Turns)+len(unsaved))
	for _, turn := range msg.kept.Turns {
		turns = append(turns, askedTurn{turn, true})
	}
	t.turns = append(turns, unsaved...)
	slices.SortStableFunc(t.turns, func(x, y askedTurn) int { return x.At.Compare(y.At) })
}

// conversationsKey handles a key on the list of conversations.
func (a *app) conversationsKey(pressed string) tea.Cmd {
	list := &a.asking
	switch pressed {
	case "esc", "q":
		a.current = screenHome
	case "up", "k":
		list.cursor = max(list.cursor-1, 0)
	case "down", "j":
		list.cursor = min(list.cursor+1, max(len(list.kept)-1, 0))
	case "n":
		return a.openThread("")
	case "enter":
		if list.cursor < len(list.kept) {
			return a.openThread(list.kept[list.cursor].ID)
		}
		a.status = "there is no conversation yet: press n"
	}
	return nil
}

// askKey handles a key press on a conversation, where keys type.
func (a *app) askKey(msg tea.KeyPressMsg) tea.Cmd {
	a.status = ""
	t := a.asking.shown
	pressed := msg.String()
	if pressed != "ctrl+c" {
		a.confirmQuit = false
	}
	waiting := a.answering(t)
	switch pressed {
	case "ctrl+c":
		if waiting && !a.asking.question.stopping {
			a.stopQuestion()
			return nil
		}
		return a.quit()
	case "esc":
		if t.choosing {
			t.choosing, t.open = false, false
			return nil
		}
		a.current = screenConversations
		return a.loadConversations()
	case "pgup":
		t.scroll += max(a.rows()/3, 1)
		return nil
	case "pgdown":
		t.scroll = max(t.scroll-max(a.rows()/3, 1), 0)
		return nil
	case "tab":
		a.chooseSource()
		return nil
	}
	switch {
	case a.held && pressed == "enter":
		return nil
	case t.choosing:
		return a.sourceKey(pressed, &t.sourceChoice, t.sources())
	case waiting:
		return nil
	}
	switch pressed {
	case "enter":
		return a.sendQuestion()
	case "shift+enter", "alt+enter", "ctrl+j":
		a.addToQuestion("\n")
	default:
		if !t.message.key(msg, a.askWidth()-4) {
			a.addToQuestion(msg.Key().Text)
		}
	}
	return nil
}

// chooseSource moves the keys from the question to the sources, starting at
// the first one of the last answer that has any, or back.
func (a *app) chooseSource() {
	t := a.asking.shown
	if t.choosing {
		t.choosing, t.open = false, false
		return
	}
	count := len(t.sources())
	if count == 0 {
		a.status = "no answer here cites lines of a file"
		return
	}
	t.choosing, t.open, t.follow = true, false, true
	for index := len(t.turns) - 1; index >= 0; index-- {
		if own := len((&thread{turns: t.turns[index:]}).sources()); own > 0 {
			t.source = count - own
			return
		}
	}
}

// sourceKey chooses one of sources, and shows or hides its code.
func (a *app) sourceKey(pressed string, choice *sourceChoice, sources []citedLines) tea.Cmd {
	last := choice.source
	switch pressed {
	case "up", "k":
		choice.source = max(choice.source-1, 0)
	case "down", "j":
		choice.source = min(choice.source+1, len(sources)-1)
	case "enter":
		choice.open, choice.follow = !choice.open, true
		if choice.open {
			return a.readSource(sources[choice.source].commit, sources[choice.source].Path)
		}
	}
	if choice.source != last {
		choice.open, choice.follow = false, true
	}
	return nil
}

// pasteQuestion adds pasted text to the question while it is being written.
func (a *app) pasteQuestion(text string) {
	if t := a.asking.shown; !t.choosing && !a.answering(t) {
		a.addToQuestion(text)
	}
}

// addToQuestion adds typed or pasted text, up to the question's limit.
func (a *app) addToQuestion(text string) {
	if !a.asking.shown.message.insert(text) {
		a.status = "the question is at its 2 KiB limit"
	}
}

// answering reports that a question of t is being answered.
func (a *app) answering(t *thread) bool {
	return a.asking.question != nil && a.asking.question.thread == t
}

// sendQuestion sends the question; the answer arrives as a questionMsg.
func (a *app) sendQuestion() tea.Cmd {
	t := a.asking.shown
	question := strings.TrimSpace(t.message.text)
	switch {
	case a.asking.question != nil:
		a.status = "a question of another conversation is being answered"
		return nil
	case question == "":
		a.status = "write a question first"
		return nil
	}
	ctx, cancel := context.WithCancel(a.ctx)
	a.asking.question = &pendingQuestion{pending: pending{started: a.now(), cancel: cancel}, thread: t, text: question}
	t.message.set("")
	t.problem, t.hint, t.notices, t.sent, t.scroll = "", "", nil, "", 0
	request := reviewapp.QuestionRequest{Question: question, Conversation: t.id}
	ask := func() tea.Msg {
		defer cancel()
		return questionMsg(a.backend.Ask(ctx, request))
	}
	return tea.Batch(ask, a.tick())
}

// stopQuestion stops the question on its way; its end still arrives.
func (a *app) stopQuestion() {
	if a.asking.question != nil {
		a.asking.question.stop()
	}
}

// questionEnded shows how the question ended. A result may carry both an
// answer and a problem: the answer came but was not saved.
func (a *app) questionEnded(msg questionMsg) tea.Cmd {
	question := a.asking.question
	if question == nil {
		return nil
	}
	a.asking.question = nil
	if a.quitting && !a.busy() {
		return tea.Quit
	}
	t := question.thread
	t.problem, t.hint, t.notices, t.sent = msg.Problem, msg.Hint, msg.Notices, ""
	if !t.choosing {
		t.scroll = 0
	}
	status := "your question was answered"
	if msg.Turn == nil {
		status = "your question was not answered"
		if t.problem == "" {
			t.problem = "The finder model gave no answer."
		}
		if msg.Requests > 0 {
			t.sent = reviewapp.SentText(msg.Requests, msg.CostMicroUSD, msg.CostKnown)
		}
		t.message.set(question.text)
	} else {
		t.turns = append(t.turns, askedTurn{*msg.Turn, msg.Kept})
		if !msg.Kept && t.problem == "" {
			t.problem = "The answer was not saved. Its cost is counted."
		}
		if msg.Kept && t.id == "" {
			delete(a.asking.threads, "")
			t.id = msg.Conversation
			a.asking.threads[t.id] = t
		}
	}
	if a.current != screenAsk || a.asking.shown != t {
		a.status = status
	}
	return tea.Batch(a.loadHome(), a.loadConversations(), a.loadThread(t))
}

// conversationsView is the list of conversations.
func (a *app) conversationsView() string {
	list := a.asking
	width, height := a.inner(), a.rows()
	var body string
	switch {
	case !list.loaded:
		body = a.box("Conversations", "", []string{a.muted("Reading the conversations…")}, width, height, false)
	case len(list.kept) == 0:
		body = a.box("Conversations", "", a.paragraph("No conversation yet. Press n to ask a question about this codebase.", a.theme.muted, width-4), width, height, false)
	default:
		body = a.conversationsBox(width, height, true)
	}
	keys := []key{{"n", "new"}, {"↑↓", "choose"}, {"enter", "open"}, {"?", "help"}, {"esc", "back"}}
	if len(list.kept) == 0 {
		keys = []key{{"n", "new"}, {"?", "help"}, {"esc", "back"}}
	}
	return a.screen(a.header("Ask about the codebase", ""), body, a.footer(keys, a.status))
}

// conversationsBox lists the kept conversations by their first question, with
// when each was asked in last and its questions when it has the room.
func (a *app) conversationsBox(width, height int, focused bool) string {
	list := a.asking
	size, room := max(height-2, 1), width-4
	start := window(len(list.kept), size, list.cursor)
	var lines []string
	for index := start; index < min(start+size, len(list.kept)); index++ {
		c := list.kept[index]
		spans := []span{{c.FirstQuestion, a.theme.text, false}}
		if focused {
			asked := count(c.Turns, "question")
			question := max(room-2-whenWidth-lipgloss.Width(asked)-1, 0)
			spans = []span{{pad(a.recordedWhen(c.AskedAt), whenWidth), a.theme.muted, false}, {fit(printable(c.FirstQuestion), question) + " ", a.theme.text, false}, {asked, a.theme.muted, false}}
		}
		// A new conversation beside the list is none of its rows.
		lines = append(lines, a.row(index == list.cursor && (focused || list.shown.id == c.ID), room, spans...))
	}
	note := ""
	if len(list.kept) > size {
		note = fmt.Sprintf("%d of %d", list.cursor+1, len(list.kept))
	}
	return a.box("Conversations", note, lines, width, height, focused)
}

// askList is the width of the list beside a conversation, or 0 when there is
// no room for it or nothing to list.
func (a *app) askList() int {
	if a.inner() < wideColumns || len(a.asking.kept) == 0 {
		return 0
	}
	return min(max(a.inner()/3, 34), 52)
}

// askWidth is the width of a conversation.
func (a *app) askWidth() int {
	if list := a.askList(); list > 0 {
		return a.inner() - list - 1
	}
	return a.inner()
}

// askView is a conversation, the box for a question, and what one sends.
func (a *app) askView() string {
	t := a.asking.shown
	width := a.askWidth()
	waiting := a.answering(t)

	sent := a.sentLines("A question is one request to the finder model, sent again only after an unusable answer or a rate limit. It holds your question, the earlier ones here, the codebase facts, the kept codebase summary and source excerpts, after the secret scan. The cost shows with the answer.", width)
	title := "Follow-up question"
	if len(t.turns) == 0 {
		title = "Your question"
	}
	text, note, boxRows, caret := a.writing(&t.message, "Ask where something is, how it works or what uses it.", waiting, width-4)
	if t.choosing {
		caret = nil
	}
	boxHeight := boxRows + 2
	height := max(a.rows()-boxHeight-len(sent), 3)
	lines, selected := a.askLines(t, waiting, width-4)
	if t.follow {
		t.scroll, t.follow = max(len(lines)-(height-2)-t.start(len(lines), height-2, selected), 0), false
	}
	shown, more := scrolledUp(lines, height-2, &t.scroll)

	name := "Conversation"
	if t.id == "" {
		name = "New conversation"
	}
	body := strings.Join([]string{
		a.box(name, more, shown, width, height, t.choosing),
		a.box(title, note, text, width, boxHeight, !waiting && !t.choosing),
		strings.Join(sent, "\n"),
	}, "\n")
	left := 0
	if list := a.askList(); list > 0 {
		left = list + 1
		body = columns(a.conversationsBox(list, a.rows(), false), body)
	}
	if caret != nil {
		a.caret = &tea.Position{X: left + 3 + caret.X, Y: 1 + height + 1 + caret.Y}
	}

	keys := []key{{"enter", "send"}, {a.newLineKey(), "new line"}, {"pgup", "scroll"}, {"esc", "back"}}
	switch {
	case t.choosing:
		keys = []key{{"↑↓", "source"}, {"enter", "show or hide its code"}, {"pgup", "scroll"}, {"esc", "back to the question"}}
	case waiting:
		keys = []key{{"ctrl+c", "stop the answer"}, {"pgup", "scroll"}, {"esc", "back (the answer keeps coming)"}}
	}
	if !t.choosing && len(t.sources()) > 0 {
		keys = slices.Insert(keys, len(keys)-2, key{"tab", "sources"})
	}
	return a.screen(a.header("Ask about the codebase", ""), body, a.footer(keys, a.status))
}

// start is where total lines start in a room of size lines to show the
// chosen source on line selected, and its code when it is open.
func (c sourceChoice) start(total, size, selected int) int {
	if c.open {
		return selected
	}
	return window(total, size, selected)
}

// askLines is the conversation, oldest question first, with the question on
// its way or the last one's problem at its end, and the line of the chosen
// source.
func (a *app) askLines(t *thread, waiting bool, width int) (lines []string, selected int) {
	talk := a.newTranscript(width)
	first := 0
	for _, turn := range t.turns {
		talk.say("You", "", turn.Question)
		talk.say("Finder model", "", "")
		if at, ok := talk.statements(turn.Commit, turn.Statements, t.sourceChoice, first); ok {
			selected = at
		}
		first += len(statementSources(turn.Commit, turn.Statements))
		talk.gap()
		for _, detail := range turn.Details {
			talk.add(detail, a.theme.muted)
		}
		if !turn.saved {
			talk.add("! Not saved in a conversation", a.theme.warn)
		}
	}
	if waiting {
		talk.say("You", "", a.asking.question.text)
		talk.answering("Finder model", "answering", a.asking.question.pending)
		return talk.lines, selected
	}
	talk.outcome(t.notices, t.problem, t.hint)
	if t.sent != "" {
		talk.add(t.sent, a.theme.muted)
	}
	switch {
	case len(talk.lines) > 0:
	case t.id != "":
		talk.lines = []string{a.muted("Reading the conversation…")}
	default:
		talk.lines = a.paragraph("The finder model answers from the code at HEAD, and each statement shows the sources it cites. A follow-up question sees the earlier ones of its conversation.", a.theme.muted, talk.width)
	}
	return talk.lines, selected
}

// statements adds statements about commit with the sources each one cites,
// numbered from first. It returns the line of the chosen source when that is
// one of them.
func (t *transcript) statements(commit string, statements []reviewapp.QuestionStatement, choice sourceChoice, first int) (selected int, ok bool) {
	a := t.app
	for index, statement := range statements {
		if index > 0 {
			t.gap()
		}
		text := statement.Text
		if statement.Uncited {
			text = "Not cited: " + text
		}
		t.add(text, a.theme.text)
		for _, cite := range statement.Cites {
			tone, chosen := a.theme.muted, false
			if hasLines(cite) {
				tone, chosen = a.theme.accent, choice.choosing && first == choice.source
				first++
			}
			if chosen {
				selected, ok = len(t.lines), true
			}
			for _, line := range wrap(citeText(cite), t.width-4) {
				t.lines = append(t.lines, "  "+a.row(chosen, t.width-2, span{line, tone, false}))
			}
			if chosen && choice.open {
				for _, line := range a.codeLines(commit, cite.Path, cite.StartLine, cite.EndLine, t.width-4) {
					t.lines = append(t.lines, "    "+line)
				}
			}
		}
	}
	return selected, ok
}
