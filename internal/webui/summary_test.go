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
	summaryEstimates    = "/api/codebase/summary/estimates"
	summaryWrites       = "/api/codebase/summary/writes"
	summaryEstimateBody = `{"note":"For new people.","max_cost_micro_usd":500000}`
	summaryWriteBody    = `{"note":"For new people.","estimate_id":"s1","max_cost_micro_usd":400000}`
)

// summarizing makes the backend estimate the summary s1, and write it once
// release is closed or report a stopped one when its context ends first.
func summarizing(backend *fakeBackend, result reviewapp.SummaryResult) (asked chan reviewapp.SummaryRequest, release chan struct{}) {
	asked, release = make(chan reviewapp.SummaryRequest, 2*keptRuns), make(chan struct{})
	backend.estimateSummary = func(context.Context, reviewapp.SummaryRequest) reviewapp.SummaryEstimate {
		return reviewapp.SummaryEstimate{ID: "s1"}
	}
	backend.writeSummary = func(ctx context.Context, request reviewapp.SummaryRequest) reviewapp.SummaryResult {
		asked <- request
		select {
		case <-release:
			return result
		case <-ctx.Done():
			return reviewapp.SummaryResult{Code: 3, Requests: 1, Problem: "The summary was stopped."}
		}
	}
	return asked, release
}

func postSummary(t *testing.T, server *Server, token, path, body string) string {
	t.Helper()
	got := do(t, server, http.MethodPost, path, token, body, nil)
	var state struct{ ID string }
	if got.Code != http.StatusCreated || json.Unmarshal(got.Body.Bytes(), &state) != nil || len(state.ID) != 16 {
		t.Fatalf("%s: %d %s", path, got.Code, got.Body.String())
	}
	return state.ID
}

func readWrite(t *testing.T, server *Server, token, id string) summaryWriteState {
	t.Helper()
	got := do(t, server, http.MethodGet, summaryWrites+"/"+id, token, "", nil)
	var state summaryWriteState
	if got.Code != http.StatusOK || json.Unmarshal(got.Body.Bytes(), &state) != nil || state.Result == nil {
		t.Fatalf("write: %d %s", got.Code, got.Body.String())
	}
	return state
}

func TestSummaryRoutesNeedTheTokenTheHostAndTheUIsOwnPage(t *testing.T) {
	server, backend, token := newTestServer(t)
	asked, _ := summarizing(backend, reviewapp.SummaryResult{})
	backend.summary = func(context.Context) reviewapp.SummaryView {
		t.Error("a refused request read the summary")
		return reviewapp.SummaryView{}
	}
	estimate := postSummary(t, server, token, summaryEstimates, summaryEstimateBody)
	write := postSummary(t, server, token, summaryWrites, summaryWriteBody)
	<-asked
	for _, route := range []struct{ method, path, body string }{
		{http.MethodGet, "/api/codebase/summary", ""},
		{http.MethodPost, summaryEstimates, summaryEstimateBody},
		{http.MethodGet, summaryEstimates, ""},
		{http.MethodGet, summaryEstimates + "/" + estimate, ""},
		{http.MethodPost, summaryEstimates + "/" + estimate + "/cancel", ""},
		{http.MethodPost, summaryWrites, strings.Replace(summaryWriteBody, "s1", "s2", 1)},
		{http.MethodGet, summaryWrites, ""},
		{http.MethodGet, summaryWrites + "/" + write, ""},
		{http.MethodPost, summaryWrites + "/" + write + "/cancel", ""},
	} {
		send := func(key string, edit func(*http.Request)) int {
			return do(t, server, route.method, route.path, key, route.body, edit).Code
		}
		refused := map[string]int{"without a token": send("", nil), "with a wrong token": send(strings.Repeat("0", 64), nil)}
		if route.method != http.MethodGet {
			refused["from another origin"] = send(token, func(r *http.Request) { r.Header.Set("Origin", "https://attacker.example") })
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
	if len(asked) != 0 || len(server.summaryEstimates.kept) != 1 || len(server.summaryWrites.kept) != 1 || server.summaryWrites.kept[0].stopping {
		t.Fatal("a refused request did something")
	}
}

func TestASummaryMustBeAValidRequest(t *testing.T) {
	server, backend, token := newTestServer(t)
	asked, _ := summarizing(backend, reviewapp.SummaryResult{})
	for _, path := range []string{summaryEstimates, summaryWrites} {
		for name, body := range map[string]string{
			"no body":          ``,
			"an unknown field": `{"estimate_id":"s1","commit":"main"}`,
			"a negative cap":   `{"estimate_id":"s1","max_cost_micro_usd":-1}`,
			"trailing data":    summaryWriteBody + `{}`,
			"a padded body":    summaryWriteBody + strings.Repeat(" ", maxRequestBytes),
		} {
			if got := do(t, server, http.MethodPost, path, token, body, nil); got.Code != http.StatusBadRequest {
				t.Errorf("%s with %s: %d", path, name, got.Code)
			}
		}
		for _, test := range []struct{ method, path string }{{http.MethodPut, path}, {http.MethodGet, path + "/" + strings.Repeat("a", 16)}, {http.MethodPost, path + "/" + strings.Repeat("a", 16) + "/cancel"}} {
			if got := do(t, server, test.method, test.path, token, "", nil); got.Code != http.StatusNotFound {
				t.Errorf("%s %s: %d", test.method, test.path, got.Code)
			}
		}
	}
	for path, body := range map[string]string{summaryEstimates: summaryWriteBody, summaryWrites: summaryEstimateBody} {
		if got := do(t, server, http.MethodPost, path, token, body, nil); got.Code != http.StatusBadRequest {
			t.Errorf("%s with the other's body: %d", path, got.Code)
		}
	}
	if len(asked) != 0 || len(server.summaryEstimates.kept) != 0 {
		t.Fatal("a refused request did something")
	}
}

// One estimate starts one write, also with a lower cap. A new estimate with
// the same ID allows one more, but not while the first still writes; a write
// refused before it sent anything can be repeated.
func TestAnEstimateStartsOneSummary(t *testing.T) {
	server, backend, token := newTestServer(t)
	asked, release := summarizing(backend, reviewapp.SummaryResult{Requests: 1})
	estimate := func() {
		t.Helper()
		id := postSummary(t, server, token, summaryEstimates, summaryEstimateBody)
		if got := do(t, server, http.MethodGet, summaryEstimates+"/"+id, token, "", nil); !strings.Contains(got.Body.String(), `"id":"s1"`) {
			t.Fatalf("estimate %s", got.Body.String())
		}
	}
	refused := func(want string) {
		t.Helper()
		for _, body := range []string{summaryWriteBody, strings.Replace(summaryWriteBody, "400000", "1", 1)} {
			if got := do(t, server, http.MethodPost, summaryWrites, token, body, nil); got.Code != http.StatusConflict || !strings.Contains(got.Body.String(), want) || len(asked) != 0 {
				t.Fatalf("start: %d %s", got.Code, got.Body.String())
			}
		}
	}
	estimate()
	id := postSummary(t, server, token, summaryWrites, summaryWriteBody)
	if got := <-asked; got.Note != "For new people." || got.EstimateID != "s1" || *got.MaxCostMicroUSD != 400_000 {
		t.Fatalf("asked %+v", got)
	}
	refused("already being written")
	estimate()
	close(release)
	readWrite(t, server, token, id)
	refused("this estimate already started a summary. Nothing was sent.")
	estimate()
	id = postSummary(t, server, token, summaryWrites, summaryWriteBody)
	<-asked
	readWrite(t, server, token, id)
	refused("already started a summary")

	estimate()
	server.summaryWrites.work = func(context.Context, reviewapp.SummaryRequest) reviewapp.SummaryResult {
		return reviewapp.SummaryResult{Code: 2, Problem: "Another codebase summary is being written. Nothing was sent."}
	}
	for range 2 {
		readWrite(t, server, token, postSummary(t, server, token, summaryWrites, summaryWriteBody))
	}
}

// A page that loads later finds the write that runs, and Stop ends it.
func TestStopEndsTheSummary(t *testing.T) {
	server, backend, token := newTestServer(t)
	asked, _ := summarizing(backend, reviewapp.SummaryResult{})
	id := postSummary(t, server, token, summaryWrites, summaryWriteBody)
	<-asked
	if list := do(t, server, http.MethodGet, summaryWrites, token, "", nil).Body.String(); !strings.Contains(list, id) || strings.Contains(list, `"result"`) {
		t.Fatalf("a running write: %s", list)
	}
	if got := do(t, server, http.MethodPost, summaryWrites+"/"+id+"/cancel", token, "", nil); got.Code != http.StatusAccepted {
		t.Fatalf("stop: %d", got.Code)
	}
	if state := readWrite(t, server, token, id); !state.Stopping || state.Result.Problem != "The summary was stopped." {
		t.Fatalf("stopped %+v", state)
	}
}

// Closing the server stops the write, and Serve returns after it has ended.
func TestClosingTheServerStopsTheSummary(t *testing.T) {
	backend := &fakeBackend{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	server, address, err := Listen(ctx, backend, 0, testFiles)
	if err != nil {
		t.Fatal(err)
	}
	asked, ended := make(chan struct{}), false
	backend.writeSummary = func(ctx context.Context, _ reviewapp.SummaryRequest) reviewapp.SummaryResult {
		close(asked)
		<-ctx.Done()
		time.Sleep(50 * time.Millisecond)
		ended = true
		return reviewapp.SummaryResult{Code: 3}
	}
	served := make(chan error, 1)
	go func() { served <- server.Serve() }()
	base, token, _ := strings.Cut(address, "/#token=")
	request, _ := http.NewRequest(http.MethodPost, base+summaryWrites, strings.NewReader(summaryWriteBody))
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := http.DefaultClient.Do(request)
	if err != nil || response.StatusCode != http.StatusCreated {
		t.Fatalf("write: %v %v", response, err)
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

// The setup is neither opened nor saved while a summary is written, and no
// summary is estimated or written while it is saved.
func TestSetupAndSummariesDoNotOverlap(t *testing.T) {
	server, backend, session, send := newSetupServer(t)
	asked, release := summarizing(backend, reviewapp.SummaryResult{Requests: 1})
	wait := func() {
		server.mu.Lock()
		running := server.summaryWrites.running()
		server.mu.Unlock()
		if running != nil {
			<-running
		}
	}
	send(http.MethodPost, summaryWrites, summaryWriteBody)
	<-asked
	if code, body := send(http.MethodPost, "/api/setup", ""); code != http.StatusConflict || !strings.Contains(body, "a codebase summary is being written") {
		t.Fatalf("setup while a summary is written: %d %s", code, body)
	}
	release <- struct{}{}
	wait()
	send(http.MethodPost, "/api/setup", "")
	send(http.MethodPost, summaryWrites, strings.Replace(summaryWriteBody, "s1", "s2", 1))
	<-asked
	if code, body := send(http.MethodPost, "/api/setup/save", `{"revision":1}`); code != http.StatusConflict || !strings.Contains(body, "a codebase summary is being written") {
		t.Fatalf("save while a summary is written: %d %s", code, body)
	}
	close(release)
	wait()
	session.started, session.release = make(chan struct{}, 1), make(chan struct{})
	saved := make(chan int, 1)
	go func() {
		code, _ := send(http.MethodPost, "/api/setup/save", `{"revision":1}`)
		saved <- code
	}()
	<-session.started
	for path, body := range map[string]string{summaryEstimates: summaryEstimateBody, summaryWrites: strings.Replace(summaryWriteBody, "s1", "s3", 1)} {
		if code, answer := send(http.MethodPost, path, body); code != http.StatusConflict || !strings.Contains(answer, "being saved") || len(asked) != 0 {
			t.Fatalf("%s while the setup is saved: %d %s", path, code, answer)
		}
	}
	close(session.release)
	if code := <-saved; code != http.StatusOK {
		t.Fatalf("save: %d", code)
	}
}

// The kept summary is looked up once at a time, and stops when its page
// leaves.
func TestTheSummaryIsReadOnceAtATime(t *testing.T) {
	server, backend, token := newTestServer(t)
	reading := make(chan struct{}, 2)
	backend.summary = func(ctx context.Context) reviewapp.SummaryView {
		reading <- struct{}{}
		<-ctx.Done()
		return reviewapp.SummaryView{}
	}
	left, leave := context.WithCancel(t.Context())
	first, second := make(chan struct{}), make(chan struct{})
	read := func(ctx context.Context, done chan struct{}) {
		defer close(done)
		do(t, server, http.MethodGet, "/api/codebase/summary", token, "", func(r *http.Request) { *r = *r.WithContext(ctx) })
	}
	go read(left, first)
	<-reading
	waiting, stop := context.WithCancel(t.Context())
	go read(waiting, second)
	stop()
	<-second
	if len(reading) != 0 {
		t.Fatal("two reads ran at once")
	}
	leave()
	<-first
	backend.summary = func(context.Context) reviewapp.SummaryView {
		return reviewapp.SummaryView{State: reviewapp.SummaryNone, Sentence: "None."}
	}
	if got := do(t, server, http.MethodGet, "/api/codebase/summary", token, "", nil); strings.TrimSpace(got.Body.String()) != `{"state":"none","sentence":"None.","code":0}` {
		t.Fatalf("summary: %d %s", got.Code, got.Body.String())
	}
}
