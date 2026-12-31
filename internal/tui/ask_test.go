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

var pressTab = tea.KeyPressMsg{Code: tea.KeyTab}

const (
	firstTalk  = "q-0000000000000001"
	secondTalk = "q-0000000000000002"
)

// askedAbout is an answered question with a cited, a fact and an uncited
// statement.
func askedAbout(question string, at time.Time) reviewapp.QuestionTurn {
	return reviewapp.QuestionTurn{At: at, Commit: headCommit, Question: question, Statements: []reviewapp.QuestionStatement{
		{Text: "Divide returns a / b without a check.", Cites: []reviewapp.QuestionCitation{{Kind: "file", Path: "calc/calc.go", StartLine: 3, EndLine: 4}, {Kind: "module", Label: "calc"}}},
		{Text: "It is part of the public API.", Cites: []reviewapp.QuestionCitation{{Kind: "public_api", Label: "Divide", Path: "calc/calc.go", StartLine: 3}}},
		{Text: "Nothing else divides.", Uncited: true},
	}, Details: []string{"Describes commit 222222222222; model text, checked only for its citations.", "Sent 11 source excerpts (18204 bytes); kept codebase summary: none.", "Cost: $0.004."}}
}

func talks() []reviewapp.Conversation {
	return []reviewapp.Conversation{
		{ID: firstTalk, Turns: []reviewapp.QuestionTurn{askedAbout("Where is the division?", turnTime)}},
		{ID: secondTalk, Turns: []reviewapp.QuestionTurn{askedAbout("How are the cost caps of a codebase review held when several runs are on their way at once?", turnTime.Add(-48*time.Hour)), askedAbout("And then?", turnTime.Add(-24*time.Hour))}},
	}
}

func atConversations(t *testing.T, kept []reviewapp.Conversation) *app {
	t.Helper()
	a, backend := goldenApp(t, readyHome())
	backend.kept = kept
	openConversations(t, a)
	return a
}

func openConversations(t *testing.T, a *app) {
	t.Helper()
	_, cmd := a.Update(press("a"))
	if a.current != screenConversations {
		t.Fatalf("a did not open the conversations: %q", a.status)
	}
	run(a, cmd)
}

// atThread opens the first conversation.
func atThread(t *testing.T, kept []reviewapp.Conversation) *app {
	t.Helper()
	a := atConversations(t, kept)
	_, cmd := a.Update(press("enter"))
	run(a, cmd)
	return a
}

// askingApp is at a new conversation, with a clock the test moves.
func askingApp(t *testing.T, backend *fakeBackend) (*app, *time.Time) {
	t.Helper()
	backend.home = readyHome()
	a := newTestApp(t, backend)
	clock := time.Date(2026, 11, 28, 10, 0, 42, 0, time.UTC)
	a.now = func() time.Time { return clock }
	openConversations(t, a)
	a.Update(press("n"))
	if a.current != screenAsk {
		t.Fatal("n did not start a conversation")
	}
	return a, &clock
}

// send presses Enter and returns the command that asks.
func send(t *testing.T, a *app) tea.Cmd {
	t.Helper()
	a.ticking = false
	_, cmd := a.Update(press("enter"))
	if cmd == nil || a.asking.question == nil {
		t.Fatalf("nothing was sent: %q", a.status)
	}
	batch, ok := cmd().(tea.BatchMsg)
	if !ok || len(batch) == 0 {
		t.Fatal("no command asks")
	}
	return batch[0]
}

// end feeds back what cmd ends with and what follows from it.
func end(a *app, cmd tea.Cmd) {
	_, next := a.Update(cmd())
	run(a, next)
}

// A question shows what it sends and where before it is sent, the answer
// with its sources and its cost, and the next one goes on with the
// conversation it started.
func TestAskingStartsAndContinuesAConversation(t *testing.T) {
	backend := &fakeBackend{}
	a, clock := askingApp(t, backend)
	wantAll(t, view(a), "New conversation", "one request to the finder model", "source excerpts", "secret scan", "The cost shows with the answer.", "Runs on: OpenRouter", "enter send")
	backend.answer = func(_ context.Context, request reviewapp.QuestionRequest) reviewapp.QuestionResult {
		turn := askedAbout(request.Question, *clock)
		if len(backend.kept) == 0 {
			backend.kept = []reviewapp.Conversation{{ID: firstTalk}}
		}
		backend.kept[0].Turns = append(backend.kept[0].Turns, turn)
		return reviewapp.QuestionResult{Conversation: firstTalk, Kept: true, Turn: &turn, Notices: []string{"80% of this month's limit is spent."}}
	}
	a.Update(press("enter"))
	if a.asking.question != nil || !strings.Contains(view(a), "write a question first") {
		t.Fatal("an empty question was sent")
	}
	typeText(a, " Where is")
	a.Update(ctrlJ)
	typeText(a, "it?")
	ask := send(t, a)
	wantAll(t, view(a), "answering", "ctrl+c stop the answer")
	if a.View().Cursor != nil {
		t.Fatal("the box still takes typing")
	}
	*clock = clock.Add(time.Minute)
	end(a, ask)
	wantAll(t, view(a), "Where is", "Divide returns a / b without a check.", "calc/calc.go:3-4", "module calc", "public api Divide at calc/calc.go:3", "Not cited: Nothing else divides.", "Cost: $0.004.", "80% of this month's limit is spent.")
	typeText(a, "Who calls it?")
	end(a, send(t, a))
	want := []reviewapp.QuestionRequest{{Question: "Where is\nit?"}, {Question: "Who calls it?", Conversation: firstTalk}}
	if len(backend.questions) != 2 || backend.questions[0] != want[0] || backend.questions[1] != want[1] {
		t.Fatalf("asked %+v", backend.questions)
	}
	if shown := a.asking.shown; len(shown.turns) != 2 || shown.id != firstTalk {
		t.Fatalf("conversation %q holds %d turns", shown.id, len(shown.turns))
	}
	// A new conversation starts empty.
	_, cmd := a.Update(press("esc"))
	run(a, cmd)
	wantAll(t, view(a), "2 questions")
	a.Update(press("n"))
	if a.asking.shown.id != "" || len(a.asking.shown.turns) != 0 {
		t.Fatal("n opened the last conversation")
	}
}

// One Enter sends one question, also when the key is held while the question
// is answered and refused, and when it opened the conversation.
func TestAHeldEnterSendsOneQuestion(t *testing.T) {
	backend := &fakeBackend{kept: talks()}
	a, clock := askingApp(t, backend)
	typeText(a, "Why?")
	ask := send(t, a)
	hold := func(times int) {
		t.Helper()
		for range times {
			*clock = clock.Add(500 * time.Millisecond)
			if _, cmd := a.Update(press("enter")); cmd != nil {
				t.Fatal("a held Enter sent a question")
			}
		}
	}
	hold(3)
	end(a, ask)
	if a.asking.shown.message.text != "Why?" {
		t.Fatalf("the question did not come back: %q", a.asking.shown.message.text)
	}
	hold(3)
	*clock = clock.Add(time.Minute)
	if _, cmd := a.Update(tea.KeyPressMsg{Code: tea.KeyEnter, IsRepeat: true}); cmd != nil {
		t.Fatal("a repeated Enter sent a question")
	}
	*clock = clock.Add(2 * time.Second)
	end(a, send(t, a))
	// Another key between two Enters makes the second one a press of its own.
	a.Update(press("!"))
	end(a, send(t, a))
	if len(backend.questions) != 3 {
		t.Fatalf("asked %+v", backend.questions)
	}

	// The Enter that opens a conversation does not send its draft.
	a.Update(press("esc"))
	a.Update(press("enter"))
	*clock = clock.Add(time.Minute)
	typeText(a, "draft")
	a.Update(press("esc"))
	a.Update(press("enter"))
	if a.asking.shown.message.text != "draft" {
		t.Fatal("the draft is gone")
	}
	hold(2)
	if len(backend.questions) != 3 {
		t.Fatalf("asked %+v", backend.questions)
	}
}

// A refused question says why and goes back to the box; an answer that was
// not saved shows, marked, and does not become part of the conversation.
func TestAQuestionThatFails(t *testing.T) {
	for name, problem := range map[string][2]string{
		"busy":     {"another question is being answered in this repository. Nothing was sent; try again when that answer arrives.", ""},
		"at limit": {"an API key of this setup is at its spending limit. Nothing was sent.", "yu usage"},
		"no key":   {"DA_YU_PROVIDER_OPENROUTER is not set. Nothing was sent.", "yu keys set DA_YU_PROVIDER_OPENROUTER"},
		"silent":   {"", ""},
	} {
		t.Run(name, func(t *testing.T) {
			backend := &fakeBackend{answer: func(context.Context, reviewapp.QuestionRequest) reviewapp.QuestionResult {
				return reviewapp.QuestionResult{Code: 3, Problem: problem[0], Hint: problem[1]}
			}}
			a, _ := askingApp(t, backend)
			a.Update(tea.WindowSizeMsg{Width: 140, Height: 40})
			typeText(a, "Why?")
			end(a, send(t, a))
			want := problem[0]
			if want == "" {
				want = "The finder model gave no answer."
			}
			got := strings.Join(strings.Fields(strings.ReplaceAll(view(a), "│", " ")), " ")
			if !strings.Contains(got, "✗ "+want) || problem[1] != "" && !strings.Contains(got, "→ "+problem[1]) || a.asking.shown.message.text != "Why?" {
				t.Fatalf("message %q:\n%s", a.asking.shown.message.text, view(a))
			}
		})
	}
	turn := askedAbout("Why?", turnTime.Add(time.Hour))
	backend := &fakeBackend{kept: talks(), answer: func(context.Context, reviewapp.QuestionRequest) reviewapp.QuestionResult {
		return reviewapp.QuestionResult{Code: 1, Conversation: firstTalk, Turn: &turn, Problem: "the answer was not saved (the disk is full)."}
	}}
	a, clock := askingApp(t, backend)
	a.Update(press("esc"))
	_, cmd := a.Update(press("enter"))
	run(a, cmd)
	*clock = clock.Add(time.Minute)
	typeText(a, "Why?")
	end(a, send(t, a))
	wantAll(t, view(a), "! Not saved in a conversation", "✗ the answer was not saved (the disk is full).")
	if shown := a.asking.shown; len(shown.turns) != 2 || !shown.turns[0].saved || shown.turns[1].saved || shown.message.text != "" {
		t.Fatalf("turns %+v, message %q", shown.turns, shown.message.text)
	}
	// A read that began before an answer was saved does not take it away.
	shown := a.asking.shown
	shown.turns[1].saved = true
	conversationMsg{thread: shown, kept: talks()[0], ok: true}.read()
	if len(shown.turns) != 2 {
		t.Fatal("an older read took an answer away")
	}
}

// Ctrl-C stops the answer. Leaving keeps it: a on the home shows it again,
// other conversations wait for it, and its end is announced.
func TestAQuestionCanBeStoppedOrLeft(t *testing.T) {
	backend := &fakeBackend{kept: talks(), answer: func(ctx context.Context, _ reviewapp.QuestionRequest) reviewapp.QuestionResult {
		if ctx.Err() == nil {
			return reviewapp.QuestionResult{Code: 1, Problem: "the question was not stopped."}
		}
		return reviewapp.QuestionResult{Code: 1, Problem: "the question was stopped; a request already sent is still counted."}
	}}
	a, clock := askingApp(t, backend)
	typeText(a, "Why?")
	ask := send(t, a)
	a.Update(ctrlC)
	wantAll(t, view(a), "stopping")
	end(a, ask)
	wantAll(t, view(a), "the question was stopped")

	*clock = clock.Add(time.Minute)
	ask = send(t, a)
	a.Update(press("esc"))
	a.Update(press("enter"))
	*clock = clock.Add(time.Minute)
	typeText(a, "And this?")
	a.Update(press("enter"))
	wantAll(t, view(a), "a question of another conversation is being answered")
	if len(backend.questions) != 1 {
		t.Fatalf("asked %+v", backend.questions)
	}
	a.Update(press("esc"))
	a.Update(press("esc"))
	wantAll(t, view(a), "a question is being answered: press a")
	a.Update(press("a"))
	wantAll(t, view(a), "Why?", "answering")
	a.Update(press("esc"))
	a.Update(press("esc"))
	end(a, ask)
	wantAll(t, view(a), "your question was not answered")
}

// Quitting while a question is answered asks first, then waits for its end,
// and for that of a review that runs beside it.
func TestQuittingWaitsForTheQuestion(t *testing.T) {
	backend := &fakeBackend{}
	a, _ := askingApp(t, backend)
	typeText(a, "Why?")
	ask := send(t, a)
	a.Update(press("esc"))
	a.Update(press("esc"))
	if _, cmd := a.Update(press("q")); cmd != nil || a.asking.question.stopping || !strings.Contains(view(a), "a question is being answered: press again to stop it and quit") {
		t.Fatalf("quit without asking:\n%s", view(a))
	}
	a.Update(press("r"))
	a.Update(press("enter"))
	if a.run == nil || a.asking.question == nil {
		t.Fatal("the review and the question do not run together")
	}
	a.Update(press("h"))
	if _, cmd := a.Update(press("q")); cmd != nil || !strings.Contains(view(a), "a review and a question are running: press again to stop it and quit") {
		t.Fatalf("quit at once:\n%s", view(a))
	}
	if _, cmd := a.Update(press("q")); cmd != nil || !a.asking.question.stopping {
		t.Fatal("the question was not stopped")
	}
	if cmd := a.runEvents(runMsg{done: true, result: reviewapp.Result{Code: 1, Problem: "stopped"}}); cmd != nil {
		if _, quits := cmd().(tea.QuitMsg); quits {
			t.Fatal("the app quit before the question ended")
		}
	}
	_, cmd := a.Update(ask())
	if cmd == nil {
		t.Fatal("the app did not quit when the question ended")
	}
	if _, quits := cmd().(tea.QuitMsg); !quits {
		t.Fatal("the app did not quit when the question ended")
	}
}

// Tab chooses the cited lines, Enter shows them at the commit of the answer
// and sends nothing, and the question that was being written stays.
func TestASourceOpensItsCode(t *testing.T) {
	a := atThread(t, talks())
	a.Update(tea.WindowSizeMsg{Width: 120, Height: 60})
	typeText(a, "draft")
	a.Update(pressTab)
	wantAll(t, view(a), "▌ calc/calc.go:3-4", "enter show or hide its code")
	_, cmd := a.Update(press("enter"))
	run(a, cmd)
	wantAll(t, view(a), "▌    3  func Divide(a, b int) int {", "▌    4      return a / b", "     5  }")
	a.Update(press("down"))
	wantAll(t, view(a), "▌ public api Divide at calc/calc.go:3")
	if strings.Contains(view(a), "func Divide") {
		t.Fatal("the code of the last source still shows")
	}
	a.Update(press("esc"))
	if a.asking.question != nil || a.current != screenAsk || a.asking.shown.message.text != "draft" {
		t.Fatalf("screen %d, message %q", a.current, a.asking.shown.message.text)
	}

	empty := atConversations(t, nil)
	empty.Update(press("n"))
	empty.Update(pressTab)
	wantAll(t, view(empty), "no answer here cites lines of a file")
}

// Text of a conversation reaches the terminal without control or format
// characters.
func TestHostileTextOfAConversationIsNotSentToTheTerminal(t *testing.T) {
	const hostile = "a\x1b[2J\x1b]0;x\a\u009b31m\u202eb\r\n\x7fc"
	turn := askedAbout(hostile, turnTime)
	for index := range turn.Statements {
		statement := &turn.Statements[index]
		statement.Text = hostile
		for at := range statement.Cites {
			statement.Cites[at].Label, statement.Cites[at].Path = hostile, hostile
		}
	}
	turn.Details = []string{hostile}
	a := atThread(t, []reviewapp.Conversation{{ID: firstTalk, Turns: []reviewapp.QuestionTurn{turn}}})
	a.findings.source[headCommit+":"+hostile] = sourceLines{lines: []string{"", "", hostile, hostile}}
	typeText(a, "Why?")
	a.Update(press("enter"))
	a.Update(questionMsg{Problem: hostile, Hint: hostile, Notices: []string{hostile}})
	a.Update(pressTab)
	a.Update(press("enter"))
	for _, size := range [][2]int{{80, 160}, {200, 160}} {
		a.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		for _, current := range []screenID{screenAsk, screenConversations} {
			a.current = current
			screen := a.View().Content
			want := 12
			if current == screenConversations {
				want = 1
			}
			if got := strings.Count(ansi.Strip(screen), "a[2J]0;x31m"); got < want {
				t.Fatalf("the text shows %d times:\n%s", got, ansi.Strip(screen))
			}
			for _, bad := range []string{"\x1b[2J", "\x1b]", "\a", "\u009b", "\u202e", "\r", "\x7f"} {
				if strings.Contains(screen, bad) {
					t.Errorf("%v, screen %d: %q reaches the terminal", size, current, bad)
				}
			}
		}
	}
}

// Without color the chosen conversation and source, and what went wrong,
// are still told apart.
func TestAConversationReadsWithoutColor(t *testing.T) {
	screens := testScreens()
	for name, wants := range map[string][]string{
		"conversations": {"▌ Nov 27", "Where is the division?", "1 question"},
		"ask-source":    {"▌ calc/calc.go:3-4", "Not cited: "},
		"ask-refused":   {"✗ an API key", "→ yu usage"},
		"ask-not-saved": {"! Not saved in a conversation", "✗ the answer was not saved"},
	} {
		wantAll(t, ansi.Strip(frameOf(t, screens[name](t), 140, 60)), wants...)
	}
}

func TestAskingNeedsASetup(t *testing.T) {
	home := readyHome()
	home.Ready = false
	a := newTestApp(t, &fakeBackend{home: home})
	a.Update(press("a"))
	if a.current != screenHome || !strings.Contains(view(a), "set up this repository first") {
		t.Fatalf("screen %d:\n%s", a.current, view(a))
	}
}

// A question without an answer says what was sent and what it cost.
func TestAQuestionWithoutAnAnswerSaysWhatItCost(t *testing.T) {
	for _, test := range []struct {
		result reviewapp.QuestionResult
		want   string
	}{
		{reviewapp.QuestionResult{Code: 1, Problem: "the question was stopped.", Requests: 1, CostMicroUSD: 4_000}, "1 request was sent and cost up to $0.01."},
		{reviewapp.QuestionResult{Code: 1, Requests: 2, CostMicroUSD: 20_000, CostKnown: true}, "2 requests were sent and cost $0.02."},
		{reviewapp.QuestionResult{Code: 3, Problem: "Nothing was sent.", CostKnown: true}, ""},
	} {
		a, _ := askingApp(t, &fakeBackend{answer: func(context.Context, reviewapp.QuestionRequest) reviewapp.QuestionResult { return test.result }})
		typeText(a, "Why?")
		end(a, send(t, a))
		if shown := view(a); !strings.Contains(shown, test.want) || test.want == "" && strings.Contains(shown, "sent and cost") {
			t.Fatalf("want %q:\n%s", test.want, shown)
		}
	}
}
