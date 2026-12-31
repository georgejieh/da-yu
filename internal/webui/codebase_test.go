package webui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/georgejieh/da-yu/internal/reviewapp"
)

const (
	estimateBody  = `{"path":"src","checks":"skip","note":"Look at errors.","max_units":3,"max_cost_micro_usd":5000000,"fresh":true}`
	codebaseStart = `{"kind":"codebase","path":"src","checks":"skip","estimate_id":"e1","max_cost_micro_usd":5000000}`
)

// estimating makes the backend estimate once release is closed, or report a
// stopped estimate when its context ends first.
func estimating(backend *fakeBackend) (asked chan reviewapp.ReviewRequest, release chan struct{}) {
	asked, release = make(chan reviewapp.ReviewRequest, 2*keptRuns), make(chan struct{})
	backend.estimate = func(ctx context.Context, request reviewapp.ReviewRequest) reviewapp.CodebaseEstimate {
		asked <- request
		select {
		case <-release:
			return reviewapp.CodebaseEstimate{ID: "e1", Units: 3}
		case <-ctx.Done():
			return reviewapp.CodebaseEstimate{Code: 3, Problem: "The review was stopped before anything was sent."}
		}
	}
	return asked, release
}

func startEstimate(t *testing.T, server *Server, token string) estimateState {
	t.Helper()
	got := do(t, server, http.MethodPost, "/api/codebase/estimates", token, estimateBody, func(r *http.Request) { r.Header.Set("Origin", "http://"+server.host) })
	var state estimateState
	if got.Code != http.StatusCreated || json.Unmarshal(got.Body.Bytes(), &state) != nil || len(state.ID) != 16 || state.StartedAt.IsZero() {
		t.Fatalf("estimate: %d %s", got.Code, got.Body.String())
	}
	return state
}

func readEstimate(t *testing.T, server *Server, token, id string) estimateState {
	t.Helper()
	got := do(t, server, http.MethodGet, "/api/codebase/estimates/"+id, token, "", nil)
	var state estimateState
	if got.Code != http.StatusOK || json.Unmarshal(got.Body.Bytes(), &state) != nil {
		t.Fatalf("estimate: %d %s", got.Code, got.Body.String())
	}
	return state
}

func TestCodebaseRoutesNeedTheTokenTheHostAndTheUIsOwnPage(t *testing.T) {
	server, backend, token := newTestServer(t)
	backend.history = []reviewapp.Record{{ID: testRecord}}
	asked, _ := estimating(backend)
	id := startEstimate(t, server, token).ID
	<-asked
	for _, route := range []struct{ method, path, body string }{
		{http.MethodPost, "/api/codebase/estimates", estimateBody},
		{http.MethodPost, "/api/codebase/estimates/" + id + "/cancel", ""},
		{http.MethodPost, "/api/reviews", codebaseStart},
		{http.MethodGet, "/api/codebase/estimates", ""},
		{http.MethodGet, "/api/codebase/estimates/" + id, ""},
		{http.MethodGet, "/api/history/" + testRecord, ""},
		{http.MethodGet, "/api/history/findings?q=claim", ""},
		{http.MethodGet, "/api/reviews/current", ""},
		{http.MethodGet, "/api/home", ""},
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
	if len(asked) != 0 || len(backend.requests) != 0 || len(backend.searches) != 0 || len(server.estimates.kept) != 1 || server.estimates.kept[0].stopping {
		t.Fatalf("a refused request did something: %d estimates, %d reviews", len(server.estimates.kept), len(backend.requests))
	}
}

func TestAnEstimateMustBeAValidRequest(t *testing.T) {
	server, backend, token := newTestServer(t)
	backend.estimate = func(context.Context, reviewapp.ReviewRequest) reviewapp.CodebaseEstimate {
		t.Error("a refused request was estimated")
		return reviewapp.CodebaseEstimate{}
	}
	for name, body := range map[string]string{
		"not JSON":          `not json`,
		"no body":           ``,
		"an unknown field":  `{"path":"src","model":"x"}`,
		"a wrong type":      `{"path":7}`,
		"a negative cap":    `{"max_cost_micro_usd":-1}`,
		"an unknown answer": `{"checks":"always"}`,
		"another kind":      `{"kind":"branch"}`,
		"a base":            `{"base":"main"}`,
		"a head":            `{"head":"main"}`,
		"written checks":    `{"model_checks":true}`,
		"an estimate ID":    `{"estimate_id":"e1"}`,
		"trailing data":     estimateBody + `{}`,
		"a long body":       `{"note":"` + strings.Repeat("x", maxRequestBytes) + `"}`,
		"a padded body":     estimateBody + strings.Repeat(" ", maxRequestBytes),
	} {
		if got := do(t, server, http.MethodPost, "/api/codebase/estimates", token, body, nil); got.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", name, got.Code)
		}
	}
	for name, body := range map[string]string{"an unknown field": `{"kind":"codebase","model":"x"}`, "a padded body": codebaseStart + strings.Repeat(" ", maxRequestBytes)} {
		if got := do(t, server, http.MethodPost, "/api/reviews", token, body, nil); got.Code != http.StatusBadRequest || len(backend.requests) != 0 {
			t.Errorf("start with %s: %d", name, got.Code)
		}
	}
	id := strings.Repeat("a", 16)
	for _, test := range []struct {
		method, path string
		code         int
	}{
		{http.MethodPut, "/api/codebase/estimates", http.StatusNotFound},
		{http.MethodDelete, "/api/codebase/estimates", http.StatusNotFound},
		{http.MethodGet, "/api/codebase/estimates/" + id, http.StatusNotFound},
		{http.MethodPost, "/api/codebase/estimates/" + id + "/cancel", http.StatusNotFound},
		{http.MethodGet, "/api/codebase/estimates/x", http.StatusNotFound},
		{http.MethodPost, "/api/history/" + testRecord, http.StatusNotFound},
		{http.MethodGet, "/api/history/" + testRecord, http.StatusNotFound},
		{http.MethodGet, "/api/history/..%2f" + testRecord, http.StatusNotFound},
	} {
		if got := do(t, server, test.method, test.path, token, "", nil); got.Code != test.code {
			t.Errorf("%s %s: %d", test.method, test.path, got.Code)
		}
	}
}

// One estimate runs at a time, a page that loads later finds it, and it
// stays with its result.
func TestAnEstimateRunsOnceAndStaysForLateReaders(t *testing.T) {
	server, backend, token := newTestServer(t)
	if got := do(t, server, http.MethodGet, "/api/codebase/estimates", token, "", nil); strings.TrimSpace(got.Body.String()) != `{"estimates":[]}` {
		t.Fatalf("no estimates: %s", got.Body.String())
	}
	asked, release := estimating(backend)
	state := startEstimate(t, server, token)
	if got := <-asked; got.Path != "src" || got.Checks != "skip" || got.Note != "Look at errors." || got.MaxUnits != 3 || got.MaxCostMicroUSD == nil || *got.MaxCostMicroUSD != 5_000_000 || !got.Fresh || state.Result != nil {
		t.Fatalf("asked %+v, state %+v", got, state)
	}
	if got := do(t, server, http.MethodPost, "/api/codebase/estimates", token, estimateBody, nil); got.Code != http.StatusConflict || !strings.Contains(got.Body.String(), "already being estimated") {
		t.Fatalf("a second estimate while one runs: %d %s", got.Code, got.Body.String())
	}
	if list := do(t, server, http.MethodGet, "/api/codebase/estimates", token, "", nil); !strings.Contains(list.Body.String(), state.ID) || strings.Contains(list.Body.String(), `"result"`) || list.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("a running estimate: %s", list.Body.String())
	}
	close(release)
	if ended := readEstimate(t, server, token, state.ID); ended.Result == nil || ended.Result.ID != "e1" || ended.Result.Units != 3 || ended.Stopping {
		t.Fatalf("ended %+v", ended)
	}
	startEstimate(t, server, token)
}

// Stop ends the estimate; a reader that leaves does not.
func TestStopEndsTheEstimate(t *testing.T) {
	server, backend, token := newTestServer(t)
	asked, _ := estimating(backend)
	id := startEstimate(t, server, token).ID
	<-asked
	left, leave := context.WithCancel(t.Context())
	leave()
	do(t, server, http.MethodGet, "/api/codebase/estimates/"+id, token, "", func(r *http.Request) { *r = *r.WithContext(left) })
	for _, wrong := range []struct{ method, path string }{{http.MethodGet, "/cancel"}, {http.MethodPost, ""}} {
		if got := do(t, server, wrong.method, "/api/codebase/estimates/"+id+wrong.path, token, "", nil); got.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s %s: %d", wrong.method, wrong.path, got.Code)
		}
	}
	if list := do(t, server, http.MethodGet, "/api/codebase/estimates", token, "", nil); strings.Contains(list.Body.String(), `"result"`) || strings.Contains(list.Body.String(), `"stopping"`) {
		t.Fatalf("the estimate was stopped: %s", list.Body.String())
	}
	if got := do(t, server, http.MethodPost, "/api/codebase/estimates/"+id+"/cancel", token, "", nil); got.Code != http.StatusAccepted {
		t.Fatalf("stop: %d", got.Code)
	}
	if state := readEstimate(t, server, token, id); !state.Stopping || state.Result == nil || state.Result.ID != "" || !strings.Contains(state.Result.Problem, "stopped") {
		t.Fatalf("stopped %+v", state)
	}
}

// Closing the server stops the estimate, and Serve returns after it has
// ended.
func TestClosingTheServerStopsTheEstimate(t *testing.T) {
	backend := &fakeBackend{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	server, address, err := Listen(ctx, backend, 0, testFiles)
	if err != nil {
		t.Fatal(err)
	}
	asked, ended := make(chan struct{}), false
	backend.estimate = func(ctx context.Context, _ reviewapp.ReviewRequest) reviewapp.CodebaseEstimate {
		close(asked)
		<-ctx.Done()
		time.Sleep(50 * time.Millisecond)
		ended = true
		return reviewapp.CodebaseEstimate{Code: 3}
	}
	served := make(chan error, 1)
	go func() { served <- server.Serve() }()
	base, token, _ := strings.Cut(address, "/#token=")
	request, _ := http.NewRequest(http.MethodPost, base+"/api/codebase/estimates", strings.NewReader(estimateBody))
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := http.DefaultClient.Do(request)
	if err != nil || response.StatusCode != http.StatusCreated {
		t.Fatalf("estimate: %v %v", response, err)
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

func startCodebase(t *testing.T, server *Server, token, body string) (id string, code int) {
	got := do(t, server, http.MethodPost, "/api/reviews", token, body, nil)
	var created struct{ ID string }
	_ = json.Unmarshal(got.Body.Bytes(), &created)
	return created.ID, got.Code
}

// repeated expects a start with body to be refused, and the current review
// to stay want.
func repeated(t *testing.T, server *Server, backend *fakeBackend, token, body, want string) {
	t.Helper()
	reviews := len(backend.requests)
	got := do(t, server, http.MethodPost, "/api/reviews", token, body, nil)
	if got.Code != http.StatusConflict || !strings.Contains(got.Body.String(), "this estimate already started a review. Nothing was sent.") || len(backend.requests) != reviews {
		t.Fatalf("repeated start: %d %s, %d reviews", got.Code, got.Body.String(), len(backend.requests))
	}
	if current := do(t, server, http.MethodGet, "/api/reviews/current", token, "", nil).Body.String(); !strings.Contains(current, `"`+want+`"`) {
		t.Fatalf("current review %s, want %s", current, want)
	}
	if result := reviewResult(t, server, token, want); result.Review == nil {
		t.Fatalf("the finished review reads %+v", result)
	}
}

// startTogether sends simultaneous starts with one estimate and returns the
// ID of the one review that starts.
func startTogether(t *testing.T, server *Server, backend *fakeBackend, token string) string {
	t.Helper()
	const starts = 8
	type answer struct {
		id   string
		code int
	}
	reviews, answers, begin := len(backend.requests), make(chan answer, starts), make(chan struct{})
	var all sync.WaitGroup
	for range starts {
		all.Go(func() {
			<-begin
			id, code := startCodebase(t, server, token, codebaseStart)
			answers <- answer{id, code}
		})
	}
	close(begin)
	all.Wait()
	close(answers)
	count, started := map[int]int{}, ""
	for got := range answers {
		count[got.code]++
		started += got.id
	}
	if len(backend.requests) != reviews+1 || count[http.StatusCreated] != 1 || count[http.StatusConflict] != starts-1 {
		t.Fatalf("%d reviews, answers %v", len(backend.requests)-reviews, count)
	}
	return started
}

func reviewResult(t *testing.T, server *Server, token, id string) reviewapp.Result {
	t.Helper()
	got := do(t, server, http.MethodGet, "/api/reviews/"+id+"/events?from=0", token, "", nil)
	var page struct {
		Done   bool
		Result reviewapp.Result
	}
	if got.Code != http.StatusOK || json.Unmarshal(got.Body.Bytes(), &page) != nil || !page.Done {
		t.Fatalf("events: %d %s", got.Code, got.Body.String())
	}
	return page.Result
}

// An estimate starts one review, also when its cap is sent lower the second
// time. A start refused before it sent anything can be repeated.
func TestAnEstimateStartsOneReview(t *testing.T) {
	server, backend, token := newTestServer(t)
	if _, code := startCodebase(t, server, token, codebaseStart); code != http.StatusCreated || backend.requests[0].EstimateID != "e1" || backend.requests[0].Path != "src" || *backend.requests[0].MaxCostMicroUSD != 5_000_000 {
		t.Fatalf("start: %d %+v", code, backend.requests)
	}
	backend.runs[0].Finish(reviewapp.Result{Code: 2, Problem: "Another codebase review with this setup is running. Nothing was sent."})
	id, code := startCodebase(t, server, token, codebaseStart)
	if code != http.StatusCreated || len(backend.requests) != 2 {
		t.Fatalf("start after a refusal: %d, %d reviews", code, len(backend.requests))
	}
	if _, code := startCodebase(t, server, token, codebaseStart); code != http.StatusConflict {
		t.Fatalf("start while it runs: %d", code)
	}
	backend.runs[1].Finish(reviewapp.Result{Review: &reviewapp.Review{Finished: true}})
	for _, body := range []string{codebaseStart, codebaseStart, strings.Replace(codebaseStart, "5000000", "4000000", 1)} {
		repeated(t, server, backend, token, body, id)
	}
	if _, code := startCodebase(t, server, token, strings.Replace(codebaseStart, "e1", "e2", 1)); code != http.StatusCreated || len(backend.requests) != 3 {
		t.Fatalf("another estimate: %d, %d reviews", code, len(backend.requests))
	}
	backend.runs[2].Finish(reviewapp.Result{Review: &reviewapp.Review{}})
	for range 2 {
		if _, code := startCodebase(t, server, token, `{}`); code != http.StatusCreated {
			t.Fatalf("a review of a change: %d", code)
		}
		backend.runs[len(backend.runs)-1].Finish(reviewapp.Result{Review: &reviewapp.Review{}})
	}
	if len(backend.requests) != 5 {
		t.Fatalf("%d reviews", len(backend.requests))
	}
}

// Simultaneous starts with one estimate start one review.
func TestSimultaneousStartsStartOneReview(t *testing.T) {
	server, backend, token := newTestServer(t)
	startTogether(t, server, backend, token)
}

// A new estimate can have the ID of an earlier one, and then starts one more
// review. An estimate that began before the earlier review ended does not.
func TestANewEstimateWithTheSameIDStartsOneMoreReview(t *testing.T) {
	server, backend, token := newTestServer(t)
	asked, release := estimating(backend)
	first, _ := startCodebase(t, server, token, codebaseStart)
	early := startEstimate(t, server, token).ID
	<-asked
	backend.runs[0].Finish(reviewapp.Result{Review: &reviewapp.Review{Finished: true}})
	close(release)
	if state := readEstimate(t, server, token, early); state.Result == nil || state.Result.ID != "e1" {
		t.Fatalf("estimate %+v", state)
	}
	repeated(t, server, backend, token, codebaseStart, first)

	readEstimate(t, server, token, startEstimate(t, server, token).ID)
	second := startTogether(t, server, backend, token)
	backend.runs[1].Finish(reviewapp.Result{Review: &reviewapp.Review{}})
	repeated(t, server, backend, token, codebaseStart, second)
}

// The setup is neither opened nor saved while an estimate runs, and no
// estimate starts while it is saved.
func TestSetupAndEstimatesDoNotOverlap(t *testing.T) {
	server, backend, session, send := newSetupServer(t)
	asked, release := estimating(backend)
	send(http.MethodPost, "/api/codebase/estimates", estimateBody)
	<-asked
	if code, body := send(http.MethodPost, "/api/setup", ""); code != http.StatusConflict || !strings.Contains(body, "being estimated") {
		t.Fatalf("setup while an estimate runs: %d %s", code, body)
	}
	server.mu.Lock()
	running := server.estimates.running()
	server.mu.Unlock()
	close(release)
	<-running
	send(http.MethodPost, "/api/setup", "")
	session.started, session.release = make(chan struct{}, 1), make(chan struct{})
	saved := make(chan int, 1)
	go func() {
		code, _ := send(http.MethodPost, "/api/setup/save", `{"revision":1}`)
		saved <- code
	}()
	<-session.started
	if code, body := send(http.MethodPost, "/api/codebase/estimates", estimateBody); code != http.StatusConflict || !strings.Contains(body, "being saved") {
		t.Fatalf("estimate while the setup is saved: %d %s", code, body)
	}
	close(session.release)
	if code := <-saved; code != http.StatusOK {
		t.Fatalf("save: %d", code)
	}
}

// The home lists the reviews with counts in place of their findings and
// discussions, which the review's own route has.
func TestAReviewIsReadInFullOnItsOwn(t *testing.T) {
	server, backend, token := newTestServer(t)
	backend.history = []reviewapp.Record{{ID: testRecord, Discussions: []reviewapp.Discussion{{Finding: "f1"}}, Review: reviewapp.Review{Status: "findings", Head: "abc", Note: "a note", Kind: reviewapp.KindCodebase,
		Codebase: &reviewapp.CodebaseScope{Path: "src", Units: 4, UnitsFinished: 3, Stop: "cost_cap", ReviewedUnits: []reviewapp.ReviewedUnit{{ID: "u1"}}},
		Findings: []reviewapp.Finding{{Identity: "f1", Severity: "high", Claim: "the claim", Blocking: true}, {Identity: "f2", Severity: "low"}, {Identity: "f3", Severity: "low", Blocking: true, Ignored: true}}}}}
	one := do(t, server, http.MethodGet, "/api/history/"+testRecord, token, "", nil)
	record := strings.TrimSpace(one.Body.String())
	if one.Code != http.StatusOK || one.Header().Get("Cache-Control") != "no-store" || !strings.Contains(record, "the claim") || strings.Contains(record, "finding_counts") || !strings.Contains(record, `"finding":"f1"`) || !strings.Contains(record, "reviewed_units") {
		t.Fatalf("record %d %s", one.Code, record)
	}
	short := do(t, server, http.MethodGet, "/api/home", token, "", nil).Body.String()
	for _, want := range []string{`"findings":[]`, `"finding_counts":{"severities":{"high":1,"low":1},"blocking":1,"ignored":1}`, `"review_kind":"codebase"`, `"units_finished":3`, `"stop":"cost_cap"`} {
		if !strings.Contains(short, want) {
			t.Errorf("no %s in %s", want, short)
		}
	}
	for _, left := range []string{"the claim", "discussions", "a note", "reviewed_units"} {
		if strings.Contains(short, left) {
			t.Errorf("%s in %s", left, short)
		}
	}
}

// A search of the saved findings has a bounded query and lists a bounded
// number of findings, but counts every one in every review that matches.
func TestTheFindingsOfEveryReviewAreSearched(t *testing.T) {
	server, backend, token := newTestServer(t)
	at := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	for index := range 30 {
		backend.history = append(backend.history, reviewapp.Record{ID: "r" + strconv.Itoa(index), RecordedAt: at, Review: reviewapp.Review{Branch: "main", Findings: []reviewapp.Finding{
			{Identity: "f1", Severity: "high", Blocking: true, Title: "Rounding <b>truncates</b>", Claim: "the claim", Path: "ledger/Round.go", StartLine: 5, EndLine: 6},
			{Identity: "f2", Severity: "low", Title: "Totals skip a page", Path: "ledger/totals.go", StartLine: 3, EndLine: 3},
		}}})
	}
	backend.history[29].Review.Findings[1].Title = "Only the oldest"
	search := func(query string) (int, reviewapp.FindingSearch, string) {
		got := do(t, server, http.MethodGet, "/api/history/findings?q="+url.QueryEscape(query), token, "", nil)
		var found reviewapp.FindingSearch
		if got.Code == http.StatusOK && (json.Unmarshal(got.Body.Bytes(), &found) != nil || got.Header().Get("Cache-Control") != "no-store") {
			t.Fatalf("%q: %s", query, got.Body.String())
		}
		return got.Code, found, got.Body.String()
	}
	code, found, body := search("round.go:5-6 TRUNCATES")
	want := reviewapp.FoundFinding{RecordID: "r0", RecordedAt: at, Branch: "main", Identity: "f1", Severity: "high", Blocking: true, Title: "Rounding <b>truncates</b>", Path: "ledger/Round.go", StartLine: 5, EndLine: 6}
	if code != http.StatusOK || found.Total != 30 || len(found.Findings) != reviewapp.MaxFoundFindings || found.Findings[0] != want || strings.Contains(body, "the claim") {
		t.Fatalf("%d %s", code, body)
	}
	if _, found, body := search("oldest"); found.Total != 1 || found.Findings[0].RecordID != "r29" || found.Findings[0].Identity != "f2" {
		t.Fatalf("the oldest review: %s", body)
	}
	if code, found, body := search("rounding totals"); code != http.StatusOK || found.Total != 0 || !strings.Contains(body, `"findings":[]`) {
		t.Fatalf("words of two findings: %d %s", code, body)
	}
	if code, _, _ := search(strings.Repeat("a", reviewapp.MaxSearchBytes)); code != http.StatusOK {
		t.Fatalf("the longest query: %d", code)
	}
	searched := len(backend.searches)
	for _, query := range []string{"", " \t", "\xff", strings.Repeat("a", reviewapp.MaxSearchBytes+1)} {
		if code, _, body := search(query); code != http.StatusBadRequest {
			t.Errorf("%q: %d %s", query, code, body)
		}
	}
	if len(backend.searches) != searched {
		t.Fatal("a refused query was searched for")
	}
}

// The current review comes with the request that started it, so a page that
// loads later knows what runs.
func TestTheCurrentReviewNamesItsRequest(t *testing.T) {
	server, backend, token := newTestServer(t)
	current := func() string {
		return strings.TrimSpace(do(t, server, http.MethodGet, "/api/reviews/current", token, "", nil).Body.String())
	}
	if got := current(); got != `{"id":""}` {
		t.Fatalf("before a review: %s", got)
	}
	start := func(body string) string {
		var started struct{ ID string }
		if got := do(t, server, http.MethodPost, "/api/reviews", token, body, nil); got.Code != http.StatusCreated || json.Unmarshal(got.Body.Bytes(), &started) != nil {
			t.Fatalf("start: %d %s", got.Code, got.Body.String())
		}
		return `{"id":"` + started.ID + `","request":` + body + `}`
	}
	first := start(`{"kind":"branch","checks":"run","note":"Look at errors."}`)
	if got := current(); got != first {
		t.Fatalf("current %s, want %s", got, first)
	}
	if got := do(t, server, http.MethodPost, "/api/reviews", token, codebaseStart, nil); got.Code != http.StatusConflict || current() != first {
		t.Fatalf("a refused start: %d, current %s", got.Code, current())
	}
	backend.runs[0].Finish(reviewapp.Result{})
	second := start(`{"kind":"codebase","checks":"skip","path":"src","max_cost_micro_usd":5000000,"estimate_id":"e1"}`)
	if got := current(); got != second {
		t.Fatalf("current %s, want %s", got, second)
	}
}
