package webui

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/georgejieh/da-yu/internal/reviewapp"
)

const (
	testConversation = "q-0123456789abcdef"
	questionBody     = `{"question":"Where is <b>it</b>?","conversation":"` + testConversation + `"}`
)

// askingBackend makes the backend answer once release is closed, or report a
// stopped question when its context ends first.
func askingBackend(backend *fakeBackend, result reviewapp.QuestionResult) (asked chan reviewapp.QuestionRequest, release chan struct{}) {
	asked, release = make(chan reviewapp.QuestionRequest, 2*keptRuns), make(chan struct{})
	backend.ask = func(ctx context.Context, request reviewapp.QuestionRequest) reviewapp.QuestionResult {
		asked <- request
		select {
		case <-release:
			return result
		case <-ctx.Done():
			return reviewapp.QuestionResult{Code: 1, Problem: "the question was stopped."}
		}
	}
	return asked, release
}

func startQuestion(t *testing.T, server *Server, token string) questionState {
	t.Helper()
	got := do(t, server, http.MethodPost, "/api/questions", token, questionBody, func(r *http.Request) { r.Header.Set("Origin", "http://"+server.host) })
	var state questionState
	if got.Code != http.StatusCreated || json.Unmarshal(got.Body.Bytes(), &state) != nil || len(state.ID) != 16 || state.StartedAt.IsZero() {
		t.Fatalf("question: %d %s", got.Code, got.Body.String())
	}
	return state
}

func readQuestion(t *testing.T, server *Server, token, id string) questionState {
	t.Helper()
	got := do(t, server, http.MethodGet, "/api/questions/"+id, token, "", nil)
	var state questionState
	if got.Code != http.StatusOK || json.Unmarshal(got.Body.Bytes(), &state) != nil {
		t.Fatalf("question: %d %s", got.Code, got.Body.String())
	}
	return state
}

func TestQuestionRoutesNeedTheTokenTheHostAndTheUIsOwnPage(t *testing.T) {
	server, backend, token := newTestServer(t)
	asked, _ := askingBackend(backend, reviewapp.QuestionResult{})
	id := startQuestion(t, server, token).ID
	<-asked
	for _, route := range []struct{ method, path, body string }{
		{http.MethodPost, "/api/questions", questionBody},
		{http.MethodPost, "/api/questions/" + id + "/cancel", ""},
		{http.MethodGet, "/api/questions", ""},
		{http.MethodGet, "/api/questions/" + id, ""},
		{http.MethodGet, "/api/conversations", ""},
		{http.MethodGet, "/api/conversations/" + testConversation, ""},
	} {
		send := func(key string, edit func(*http.Request)) int {
			return do(t, server, route.method, route.path, key, route.body, edit).Code
		}
		refused := map[string]int{"without a token": send("", nil), "with a wrong token": send(strings.Repeat("0", 64), nil)}
		if route.method != http.MethodGet {
			for _, origin := range []string{"https://attacker.example", "null", "http://127.0.0.1:1"} {
				refused["from origin "+origin] = send(token, func(r *http.Request) { r.Header.Set("Origin", origin) })
			}
		}
		for name, code := range refused {
			if code != http.StatusUnauthorized {
				t.Errorf("%s %s %s: %d", route.method, route.path, name, code)
			}
		}
		if code := send(token, func(r *http.Request) { r.Host = "attacker.example" }); code != http.StatusMisdirectedRequest {
			t.Errorf("%s %s with another host name: %d", route.method, route.path, code)
		}
	}
	server.mu.Lock()
	defer server.mu.Unlock()
	if len(asked) != 0 || len(server.questions.kept) != 1 || server.questions.kept[0].stopping {
		t.Fatalf("a refused request did something: %d questions", len(server.questions.kept))
	}
}

func TestAQuestionMustBeAValidRequest(t *testing.T) {
	server, backend, token := newTestServer(t)
	backend.ask = func(context.Context, reviewapp.QuestionRequest) reviewapp.QuestionResult {
		t.Error("a refused request was asked")
		return reviewapp.QuestionResult{}
	}
	for name, body := range map[string]string{
		"not JSON":                `not json`,
		"no body":                 ``,
		"no question":             `{"conversation":"` + testConversation + `"}`,
		"an empty question":       `{"question":" \n"}`,
		"an unknown field":        `{"question":"Why?","model":"x"}`,
		"a wrong type":            `{"question":7}`,
		"the newest conversation": `{"question":"Why?","continue":true}`,
		"another ID":              `{"question":"Why?","conversation":"../` + testConversation + `"}`,
		"trailing data":           questionBody + `{}`,
		"a long body":             `{"question":"` + strings.Repeat("x", maxRequestBytes) + `"}`,
		"a padded body":           questionBody + strings.Repeat(" ", maxRequestBytes),
	} {
		if got := do(t, server, http.MethodPost, "/api/questions", token, body, nil); got.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", name, got.Code)
		}
	}
	id := strings.Repeat("a", 16)
	for _, test := range []struct{ method, path string }{
		{http.MethodPut, "/api/questions"},
		{http.MethodDelete, "/api/questions"},
		{http.MethodGet, "/api/questions/" + id},
		{http.MethodPost, "/api/questions/" + id + "/cancel"},
		{http.MethodGet, "/api/questions/x"},
		{http.MethodPost, "/api/conversations"},
		{http.MethodGet, "/api/conversations/" + testConversation},
		{http.MethodDelete, "/api/conversations/" + testConversation},
		{http.MethodGet, "/api/conversations/..%2f" + testConversation},
		{http.MethodGet, "/api/conversations/" + testConversation + ".json"},
	} {
		if got := do(t, server, test.method, test.path, token, "", nil); got.Code != http.StatusNotFound {
			t.Errorf("%s %s: %d", test.method, test.path, got.Code)
		}
	}
}

// One question is answered at a time, a page that loads later finds it, and
// the last ones stay with their results.
func TestAQuestionRunsOnceAndStaysForLateReaders(t *testing.T) {
	server, backend, token := newTestServer(t)
	if got := do(t, server, http.MethodGet, "/api/questions", token, "", nil); strings.TrimSpace(got.Body.String()) != `{"questions":[]}` {
		t.Fatalf("no questions: %s", got.Body.String())
	}
	result := reviewapp.QuestionResult{Code: 1, Problem: "the answer was not saved", Turn: &reviewapp.QuestionTurn{Question: "Why?"}, Notices: []string{"one"}}
	asked, release := askingBackend(backend, result)
	id := startQuestion(t, server, token).ID
	if got := <-asked; got != (reviewapp.QuestionRequest{Question: "Where is <b>it</b>?", Conversation: testConversation}) {
		t.Fatalf("asked %+v", got)
	}
	if got := do(t, server, http.MethodPost, "/api/questions", token, questionBody, nil); got.Code != http.StatusConflict || !strings.Contains(got.Body.String(), "another question is being answered") || len(asked) != 0 {
		t.Fatalf("a second question while one is answered: %d %s", got.Code, got.Body.String())
	}
	if list := do(t, server, http.MethodGet, "/api/questions", token, "", nil); !strings.Contains(list.Body.String(), id) || strings.Contains(list.Body.String(), `"result"`) || list.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("a running question: %s", list.Body.String())
	}
	close(release)
	if state := readQuestion(t, server, token, id); state.Result == nil || state.Result.Turn == nil || state.Result.Problem != result.Problem || state.Result.Notices[0] != "one" || state.Stopping {
		t.Fatalf("ended %+v", state)
	}
	for range keptRuns {
		readQuestion(t, server, token, startQuestion(t, server, token).ID)
	}
	var list struct{ Questions []questionState }
	if got := do(t, server, http.MethodGet, "/api/questions", token, "", nil); json.Unmarshal(got.Body.Bytes(), &list) != nil || len(list.Questions) != keptRuns {
		t.Fatalf("questions %s", got.Body.String())
	}
	if got := do(t, server, http.MethodGet, "/api/questions/"+id, token, "", nil); got.Code != http.StatusNotFound {
		t.Fatalf("the oldest question: %d", got.Code)
	}
}

// Stop ends the question; a reader that leaves does not.
func TestStopEndsTheQuestion(t *testing.T) {
	server, backend, token := newTestServer(t)
	asked, _ := askingBackend(backend, reviewapp.QuestionResult{})
	id := startQuestion(t, server, token).ID
	<-asked
	left, leave := context.WithCancel(t.Context())
	leave()
	do(t, server, http.MethodGet, "/api/questions/"+id, token, "", func(r *http.Request) { *r = *r.WithContext(left) })
	for _, wrong := range []struct{ method, path string }{{http.MethodGet, "/cancel"}, {http.MethodPost, ""}} {
		if got := do(t, server, wrong.method, "/api/questions/"+id+wrong.path, token, "", nil); got.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s %s: %d", wrong.method, wrong.path, got.Code)
		}
	}
	if list := do(t, server, http.MethodGet, "/api/questions", token, "", nil).Body.String(); strings.Contains(list, `"result"`) || strings.Contains(list, `"stopping"`) {
		t.Fatalf("the question was stopped: %s", list)
	}
	if got := do(t, server, http.MethodPost, "/api/questions/"+id+"/cancel", token, "", nil); got.Code != http.StatusAccepted {
		t.Fatalf("stop: %d", got.Code)
	}
	if state := readQuestion(t, server, token, id); !state.Stopping || state.Result == nil || state.Result.Turn != nil || !strings.Contains(state.Result.Problem, "stopped") {
		t.Fatalf("stopped %+v", state)
	}
}

// Closing the server stops the question, and Serve returns after it has
// ended.
func TestClosingTheServerStopsTheQuestion(t *testing.T) {
	backend := &fakeBackend{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	server, address, err := Listen(ctx, backend, 0, testFiles)
	if err != nil {
		t.Fatal(err)
	}
	asked, ended := make(chan struct{}), false
	backend.ask = func(ctx context.Context, _ reviewapp.QuestionRequest) reviewapp.QuestionResult {
		close(asked)
		<-ctx.Done()
		time.Sleep(50 * time.Millisecond)
		ended = true
		return reviewapp.QuestionResult{Code: 1}
	}
	served := make(chan error, 1)
	go func() { served <- server.Serve() }()
	base, token, _ := strings.Cut(address, "/#token=")
	request, _ := http.NewRequest(http.MethodPost, base+"/api/questions", strings.NewReader(questionBody))
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := http.DefaultClient.Do(request)
	if err != nil || response.StatusCode != http.StatusCreated {
		t.Fatalf("question: %v %v", response, err)
	}
	response.Body.Close()
	<-asked
	cancel()
	select {
	case err := <-served:
		if err != nil || !ended {
			t.Fatalf("served %v, ended %v", err, ended)
		}
	case <-time.After(CloseWait):
		t.Fatal("the server did not close")
	}
}

// The setup is neither opened nor saved while a question is answered, and no
// question is sent while it is saved.
func TestSetupAndQuestionsDoNotOverlap(t *testing.T) {
	server, backend, session, send := newSetupServer(t)
	asked, release := askingBackend(backend, reviewapp.QuestionResult{})
	ask := func() {
		t.Helper()
		if code, body := send(http.MethodPost, "/api/questions", questionBody); code != http.StatusCreated {
			t.Fatalf("question: %d %s", code, body)
		}
		<-asked
	}
	end := func() {
		server.mu.Lock()
		running := server.questions.running()
		server.mu.Unlock()
		close(release)
		<-running
	}
	ask()
	if code, body := send(http.MethodPost, "/api/setup", ""); code != http.StatusConflict || !strings.Contains(body, "a question is being answered") {
		t.Fatalf("setup while a question is answered: %d %s", code, body)
	}
	end()
	send(http.MethodPost, "/api/setup", "")
	asked, release = askingBackend(backend, reviewapp.QuestionResult{})
	server.questions.work = backend.ask
	ask()
	if code, body := send(http.MethodPost, "/api/setup/save", `{"revision":1}`); code != http.StatusConflict || !strings.Contains(body, "a question is being answered") {
		t.Fatalf("save while a question is answered: %d %s", code, body)
	}
	end()
	session.started, session.release = make(chan struct{}, 1), make(chan struct{})
	saved := make(chan int, 1)
	go func() {
		code, _ := send(http.MethodPost, "/api/setup/save", `{"revision":1}`)
		saved <- code
	}()
	<-session.started
	if code, body := send(http.MethodPost, "/api/questions", questionBody); code != http.StatusConflict || !strings.Contains(body, "being saved") || len(asked) != 0 {
		t.Fatalf("question while the setup is saved: %d %s", code, body)
	}
	close(session.release)
	if code := <-saved; code != http.StatusOK {
		t.Fatalf("save: %d", code)
	}
}

// The JSON of the conversations, as the page reads it.
func TestTheJSONOfTheConversations(t *testing.T) {
	server, backend, token := newTestServer(t)
	read := func(path string) string {
		t.Helper()
		got := do(t, server, http.MethodGet, path, token, "", nil)
		if got.Code != http.StatusOK || got.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: %d %s", path, got.Code, got.Body.String())
		}
		return strings.TrimSpace(got.Body.String())
	}
	if got := read("/api/conversations"); got != `{"conversations":[]}` {
		t.Fatalf("no conversations: %s", got)
	}
	backend.conversations = []reviewapp.Conversation{{ID: testConversation, Turns: []reviewapp.QuestionTurn{{At: time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC), Question: "Why?", Commit: "abc",
		Statements: []reviewapp.QuestionStatement{{Text: "Because.", Cites: []reviewapp.QuestionCitation{{Kind: "file", Path: "a.go", StartLine: 2, EndLine: 3}}}}, Details: []string{"Cost: $0.00."}}}}}
	if got := read("/api/conversations"); got != `{"conversations":[{"id":"`+testConversation+`","asked_at":"2026-12-30T08:00:00Z","first_question":"Why?","turns":1}]}` {
		t.Fatalf("conversations: %s", got)
	}
	one := read("/api/conversations/" + testConversation)
	if !strings.HasPrefix(one, `{"id":"`+testConversation+`","turns":[{"at":"2026-12-30T08:00:00Z","commit":"abc","question":"Why?","statements":[{"text":"Because.","cites":[{"kind":"file","path":"a.go","start_line":2,"end_line":3}]}]`) || !strings.HasSuffix(one, `"details":["Cost: $0.00."]}]}`) {
		t.Fatalf("conversation: %s", one)
	}
}
