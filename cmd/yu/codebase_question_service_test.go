package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/georgejieh/da-yu/internal/review"
	"github.com/georgejieh/da-yu/internal/reviewapp"
	"github.com/georgejieh/da-yu/spending"
)

// askPage is the web server of a checkout with a setup, asked questions.
type askPage struct {
	*setupPage
	dir string
}

func newAskPage(t *testing.T, checkout, dir string) askPage {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(checkout)
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	page := askPage{&setupPage{t: t, checkout: resolved}, dir}
	page.serve(terminalBackend{checkout: resolved})
	return page
}

func (p askPage) decode(answer string, value any) {
	p.t.Helper()
	if err := json.Unmarshal([]byte(answer), value); err != nil {
		p.t.Fatalf("%v: %s", err, answer)
	}
}

func (p askPage) start(request map[string]any) (id string) {
	p.t.Helper()
	var job struct{ ID string }
	p.decode(p.send(http.MethodPost, "/api/questions", request, http.StatusCreated), &job)
	return job.ID
}

func (p askPage) result(id string) reviewapp.QuestionResult {
	p.t.Helper()
	var job struct{ Result *reviewapp.QuestionResult }
	p.decode(p.send(http.MethodGet, "/api/questions/"+id, nil, http.StatusOK), &job)
	if job.Result == nil {
		p.t.Fatal("the question did not end")
	}
	return *job.Result
}

func (p askPage) ask(question, conversation string) reviewapp.QuestionResult {
	p.t.Helper()
	return p.result(p.start(map[string]any{"question": question, "conversation": conversation}))
}

func (p askPage) conversations() []reviewapp.ConversationSummary {
	p.t.Helper()
	var list struct {
		Conversations []reviewapp.ConversationSummary
	}
	p.decode(p.send(http.MethodGet, "/api/conversations", nil, http.StatusOK), &list)
	return list.Conversations
}

// private fails the test when an answer of the server held a key or the path
// of the checkout, the setup or the home folder.
func (p askPage) private() {
	p.t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		p.t.Fatal(err)
	}
	heard := p.heard.String()
	for _, secret := range []string{p.checkout, p.dir, home} {
		if replacePath(heard, secret, "PRIVATE") != heard || strings.Contains(heard, filepath.ToSlash(secret)) {
			p.t.Fatalf("an answer holds %s:\n%s", secret, heard)
		}
	}
	if strings.Contains(heard, remoteTestKey) {
		p.t.Fatal("an answer holds the key")
	}
}

// The web server answers a question with one request, goes on with its
// conversation, and serves the conversations of the checkout as text that is
// safe to show.
func TestTheWebServerAsksAndContinuesAConversation(t *testing.T) {
	checkout := latestChangeCheckout(t)
	head := checkoutGit(t, checkout, "rev-parse", "HEAD")
	dir := latestChangeSetup(t, checkout)
	transport := latestFixtureTransport(t)
	page := newAskPage(t, checkout, dir)
	if got := page.conversations(); len(got) != 0 {
		t.Fatalf("conversations %+v", got)
	}
	first := page.ask("Where is\n\u202eChanged defined?", "")
	if first.Code != 0 || !first.Kept || !first.Head || first.Problem != "" || first.Turn == nil || len(transport.requests) != 1 {
		t.Fatalf("result %+v, requests %v", first, transport.requests)
	}
	turn := *first.Turn
	if turn.Commit != head || turn.Question != "Where is\n?Changed defined?" || len(turn.Statements) != 3 || turn.Statements[0].Cites[0].Path != "a.go" || !turn.Statements[1].Uncited {
		t.Fatalf("turn %+v", turn)
	}
	details := strings.Join(turn.Details, "\n")
	for _, want := range []string{"Describes commit " + initShort(head) + ", HEAD; model text", "Sent ", "Dropped from the answer: 1 citation that did not check", "Cost: $0.00."} {
		if !strings.Contains(details, want) {
			t.Errorf("no %q in:\n%s", want, details)
		}
	}
	if !slices.ContainsFunc(first.Notices, func(line string) bool { return strings.HasPrefix(line, "A question sends your question, ") }) {
		t.Fatalf("notices %q", first.Notices)
	}

	second := page.ask("Who calls it?", first.Conversation)
	if second.Code != 0 || second.Conversation != first.Conversation || len(transport.requests) != 2 || !strings.Contains(transport.payloads[1], "Changed divides by its argument.") {
		t.Fatalf("result %+v, requests %v", second, transport.requests)
	}
	list := page.conversations()
	if len(list) != 1 || list[0].ID != first.Conversation || list[0].Turns != 2 || list[0].FirstQuestion != "Where is ?Changed defined?" || !list[0].AskedAt.Equal(second.Turn.At) {
		t.Fatalf("conversations %+v", list)
	}
	var kept reviewapp.Conversation
	page.decode(page.send(http.MethodGet, "/api/conversations/"+first.Conversation, nil, http.StatusOK), &kept)
	if kept.ID != first.Conversation || kept.Checkout != "" || len(kept.Turns) != 2 || kept.Turns[0].Question != turn.Question || len(kept.Turns[0].Details) == 0 {
		t.Fatalf("conversation %+v", kept)
	}
	cite := turn.Statements[0].Cites[0]
	if lines := page.send(http.MethodGet, "/api/source?commit="+turn.Commit+"&path="+cite.Path, nil, http.StatusOK); !strings.Contains(lines, "func Changed(x int)") {
		t.Fatalf("source %s", lines)
	}
	page.private()
}

// The conversations of another checkout are not listed, read or continued.
func TestTheWebServerHidesConversationsOfAnotherCheckout(t *testing.T) {
	checkout := latestChangeCheckout(t)
	dir := latestChangeSetup(t, checkout)
	folder := filepath.Join(dir, questionsFolder)
	if err := ensurePrivateFolder(folder); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(checkout)
	if err != nil {
		t.Fatal(err)
	}
	own := reviewapp.Conversation{ID: "q-0123456789abcdef", Checkout: resolved, Turns: []reviewapp.QuestionTurn{askTestTurn()}}
	other := reviewapp.Conversation{ID: "q-fedcba9876543210", Checkout: t.TempDir(), Turns: []reviewapp.QuestionTurn{askTestTurn()}}
	for _, c := range []reviewapp.Conversation{own, other} {
		if err := keepConversation(context.Background(), folder, c); err != nil {
			t.Fatal(err)
		}
	}
	transport := latestFixtureTransport(t)
	page := newAskPage(t, checkout, dir)
	if list := page.conversations(); len(list) != 1 || list[0].ID != own.ID {
		t.Fatalf("conversations %+v", list)
	}
	page.send(http.MethodGet, "/api/conversations/"+own.ID, nil, http.StatusOK)
	page.send(http.MethodGet, "/api/conversations/"+other.ID, nil, http.StatusNotFound)
	if got := page.ask("Why?", other.ID); got.Code != 2 || !strings.Contains(got.Problem, "belongs to another checkout") || got.Hint != "" || len(transport.requests) != 0 {
		t.Fatalf("result %+v, requests %v", got, transport.requests)
	}
	page.private()
	if strings.Contains(page.heard.String(), filepath.Base(other.Checkout)) {
		t.Fatal("an answer names the other checkout")
	}
}

// A question that the state refuses sends nothing and says why: another one
// that holds the lock, a key at its limit, and a missing key.
func TestTheWebServerSaysWhyAQuestionIsRefused(t *testing.T) {
	checkout := latestChangeCheckout(t)
	dir, store := codebasePricedSetup(t, checkout)
	shortLockWait(t)
	transport := latestFixtureTransport(t)
	page := newAskPage(t, checkout, dir)
	if got := page.ask("Why?", ""); got.Code != 0 || got.Turn.CostMicroUSD == 0 || !strings.Contains(strings.Join(got.Turn.Details, "\n"), "Cost: $") {
		t.Fatalf("priced %+v", got)
	}
	refused := func(code int, problem, hint string) {
		t.Helper()
		if got := page.ask("Why?", ""); got.Code != code || !strings.Contains(got.Problem, problem) || got.Hint != hint || got.Turn != nil || len(transport.requests) != 1 {
			t.Fatalf("result %+v, requests %v", got, transport.requests)
		}
	}
	folder := filepath.Join(dir, questionsFolder)
	lock, err := acquireWaitingLock(context.Background(), filepath.Join(folder, questionsLockName), errQuestionBusy)
	if err != nil {
		t.Fatal(err)
	}
	refused(3, "another question is being answered in this repository. Nothing was sent", "")
	lock.Close()

	spent := spendingMonthEntries(t, store)[0]
	spent.ReviewRunID, spent.CostMicroUSD = "question-"+strings.Repeat("1", 64), 10_000
	if err := store.Append(context.Background(), spent); err != nil {
		t.Fatal(err)
	}
	spendingTestLimit(t, store, 10_000, spending.DefaultAlertPercents)
	refused(3, "at its spending limit. Nothing was sent.", "yu usage")

	t.Setenv("DA_YU_PROVIDER_REMOTE_TEST", "")
	refused(3, "no API key for DA_YU_PROVIDER_REMOTE_TEST", "yu keys set DA_YU_PROVIDER_REMOTE_TEST")

	if err := os.Remove(filepath.Join(dir, "bootstrap.json")); err != nil {
		t.Fatal(err)
	}
	refused(3, "this repository has no Da Yu setup yet", "yu init")
	page.private()
}

// An answer that cannot be saved is shown, and says so; a stopped question
// keeps nothing.
func TestTheWebServerShowsAnUnsavedAnswerAndStops(t *testing.T) {
	checkout := latestChangeCheckout(t)
	dir := latestChangeSetup(t, checkout)
	transport := latestFixtureTransport(t)
	page := newAskPage(t, checkout, dir)
	first := page.ask("Where is Changed defined?", "")
	path := filepath.Join(dir, questionsFolder, first.Conversation+".json")
	statement := func(text string) map[string]any {
		return map[string]any{"contract": review.CodebaseAnswerContract, "schema_version": 1, "statements": []any{map[string]any{"text": text, "cites": []any{}}}}
	}

	asked, release := make(chan struct{}), make(chan struct{})
	transport.questionAnswer = func([]byte) map[string]any {
		close(asked)
		<-release
		return statement("Stopped.")
	}
	id := page.start(map[string]any{"question": "Who calls it?", "conversation": first.Conversation})
	<-asked
	page.send(http.MethodPost, "/api/questions", map[string]any{"question": "And now?"}, http.StatusConflict)
	page.send(http.MethodPost, "/api/questions/"+id+"/cancel", nil, http.StatusAccepted)
	close(release)
	if got := page.result(id); got.Code != 1 || got.Turn != nil || !strings.Contains(got.Problem, "the question was stopped") {
		t.Fatalf("stopped %+v", got)
	}
	if list := page.conversations(); len(list) != 1 || list[0].Turns != 1 {
		t.Fatalf("conversations %+v", list)
	}

	transport.questionAnswer = func([]byte) map[string]any {
		if err := os.Remove(path); err != nil {
			t.Error(err)
		}
		if err := os.MkdirAll(filepath.Join(path, "full"), 0o700); err != nil {
			t.Error(err)
		}
		return statement("Only Consume does.")
	}
	got := page.ask("Who calls it?", first.Conversation)
	if got.Code != 1 || got.Kept || got.Turn == nil || got.Turn.Statements[0].Text != "Only Consume does." || !strings.Contains(got.Problem, "the answer was not saved") || !strings.Contains(got.Problem, "Its cost still counts toward spending.") {
		t.Fatalf("unsaved %+v", got)
	}
	page.private()
}

// Text of the model, the question and the repository reaches a front end
// without control or format characters.
func TestAQuestionTurnIsSafeToShow(t *testing.T) {
	const hostile = "a\x1b]0;x\x07\u202eb"
	turn := askTestTurn()
	turn.Question, turn.Model = hostile+"\nc", hostile
	turn.Statements = []reviewapp.QuestionStatement{{Text: hostile, Cites: []reviewapp.QuestionCitation{{Kind: "area", Label: hostile, Path: hostile}}}}
	files := 0
	turn.Sent.Summary = reviewapp.QuestionSummary{State: "sent", Commit: strings.Repeat("c", 40), Model: hostile, FilesChangedSince: &files}
	shown := appQuestionTurn(turn, true)
	const safe = "a?]0;x??b"
	if s := shown.Statements[0]; shown.Question != safe+"\nc" || shown.Model != safe || s.Text != safe || s.Cites[0].Label != safe || s.Cites[0].Path != safe || !strings.Contains(strings.Join(shown.Details, "\n"), "by "+safe) {
		t.Fatalf("shown %+v", shown)
	}
	if turn.Statements[0].Cites[0].Label != hostile {
		t.Fatal("the turn given was changed")
	}
}

// The path of the checkout is named, not shown, in each way it is written.
func TestTheCheckoutPathIsNotShown(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	checkout := filepath.Join(home, "a-folder-with-a-long-name", "another-folder-with-a-long-name", "ledger")
	if err := os.MkdirAll(checkout, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{checkout, filepath.ToSlash(checkout), initDisplayPath(checkout)} {
		if got := withoutCheckoutPath("cannot open "+path+": denied", checkout); got != "cannot open this repository: denied" {
			t.Errorf("%s: %s", path, got)
		}
	}
	if got := withoutCheckoutPath("cannot open "+filepath.Join(home, "state")+".", checkout); got != "cannot open "+filepath.Join("~", "state")+"." {
		t.Errorf("home folder: %s", got)
	}
	if got := withoutCheckoutPath("no checkout", ""); got != "no checkout" {
		t.Errorf("without a checkout: %s", got)
	}
}

// A question that was stopped or not answered says what it sent and what
// that cost, as the ledger has it, and so does the command.
func TestAQuestionWithoutAnAnswerSaysWhatItCost(t *testing.T) {
	checkout := latestChangeCheckout(t)
	dir, store := codebasePricedSetup(t, checkout)
	transport := latestFixtureTransport(t)
	page := newAskPage(t, checkout, dir)
	transport.questionAnswer = func([]byte) map[string]any { return map[string]any{"contract": "another"} }
	cost := func(entries int) (requests uint32, micro uint64) {
		t.Helper()
		all := spendingMonthEntries(t, store)
		if len(all) != entries {
			t.Fatalf("ledger %+v", all)
		}
		for _, entry := range all {
			requests, micro = requests+uint32(entry.RequestsSent), micro+entry.CostMicroUSD
		}
		return requests, micro
	}
	got := page.ask("Why?", "")
	if requests, spent := cost(1); got.Code != 1 || got.Turn != nil || got.Requests != 2 || requests != 2 || spent == 0 || got.CostMicroUSD != spent || !got.CostKnown {
		t.Fatalf("unusable %+v", got)
	}
	_, before := cost(1)

	asked, release := make(chan struct{}), make(chan struct{})
	transport.questionAnswer = func([]byte) map[string]any {
		close(asked)
		<-release
		return nil
	}
	id := page.start(map[string]any{"question": "Who calls it?"})
	<-asked
	page.send(http.MethodPost, "/api/questions/"+id+"/cancel", nil, http.StatusAccepted)
	close(release)
	got = page.result(id)
	if _, spent := cost(2); got.Turn != nil || got.Requests != 1 || got.CostMicroUSD == 0 || got.CostMicroUSD != spent-before {
		t.Fatalf("stopped %+v", got)
	}

	transport.questionAnswer = func([]byte) map[string]any { return map[string]any{"contract": "another"} }
	_, before = cost(2)
	code, _, stderr := runAskCommand(t, checkout, "Why?")
	if _, spent := cost(3); code != 1 || !initHas(stderr, "2 requests were sent and cost "+spending.FormatUSD(spent-before)+".") {
		t.Fatalf("the command: exit=%d\n%s", code, stderr)
	}
	t.Setenv("DA_YU_PROVIDER_REMOTE_TEST", "")
	if code, _, stderr := runAskCommand(t, checkout, "Why?"); code != 3 || initHas(stderr, "sent and cost") {
		t.Fatalf("nothing sent: exit=%d\n%s", code, stderr)
	}
}
