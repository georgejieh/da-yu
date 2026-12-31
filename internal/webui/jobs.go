package webui

import (
	"context"
	"net/http"
	"time"
)

// job is one request of the page that runs in the background. The server
// keeps it when it has ended, so a page that loads later sees how. request,
// started and done never change, result is set before done is closed, and
// stopping is guarded by the server's mu.
type job[Request, Result any] struct {
	id       string
	request  Request
	started  time.Time
	cancel   context.CancelFunc
	done     chan struct{}
	result   Result
	stopping bool
}

// jobState is a job as the page reads it; Result is nil while it runs.
type jobState[Request, Result any] struct {
	ID        string    `json:"id"`
	Request   Request   `json:"request"`
	StartedAt time.Time `json:"started_at"`
	Stopping  bool      `json:"stopping,omitempty"`
	Result    *Result   `json:"result,omitempty"`
}

func (j *job[Request, Result]) ended() bool {
	select {
	case <-j.done:
		return true
	default:
		return false
	}
}

// state is how the job stands. The caller holds the server's mu.
func (j *job[Request, Result]) state() jobState[Request, Result] {
	state := jobState[Request, Result]{ID: j.id, Request: j.request, StartedAt: j.started, Stopping: j.stopping}
	if j.ended() {
		state.Result = &j.result
	}
	return state
}

// jobs are the background jobs of one kind, oldest first. One runs at a
// time. The server's mu guards kept.
type jobs[Request, Result any] struct {
	work func(context.Context, Request) Result
	// busy and saving say why a job does not start while another one runs
	// and while the setup is being saved; unknown answers an ID no kept job
	// has.
	busy, saving, unknown string
	kept                  []*job[Request, Result]
}

// running is closed when the job at work has ended, or nil when none runs.
// The caller holds the server's mu.
func (j *jobs[Request, Result]) running() <-chan struct{} {
	if len(j.kept) == 0 || j.kept[len(j.kept)-1].ended() {
		return nil
	}
	return j.kept[len(j.kept)-1].done
}

// start starts a job for request and answers with it, or with why it does
// not start.
func (j *jobs[Request, Result]) start(s *Server, w http.ResponseWriter, request Request) {
	s.mu.Lock()
	state, refusal := j.begin(s, request)
	s.mu.Unlock()
	if refusal != "" {
		writeError(w, http.StatusConflict, refusal)
		return
	}
	writeJSON(w, http.StatusCreated, state)
}

// begin starts a job for request, or returns why it does not start. The
// caller holds the server's mu.
func (j *jobs[Request, Result]) begin(s *Server, request Request) (state jobState[Request, Result], refusal string) {
	if j.running() != nil {
		return state, j.busy
	}
	if s.savingSetup() {
		return state, j.saving
	}
	ctx, cancel := context.WithCancel(s.ctx)
	started := &job[Request, Result]{id: randomID(), request: request, started: time.Now().UTC(), cancel: cancel, done: make(chan struct{})}
	go func() {
		defer cancel()
		defer close(started.done)
		started.result = j.work(ctx, request)
	}()
	j.kept = append(j.kept, started)
	if len(j.kept) > keptRuns {
		j.kept = j.kept[len(j.kept)-keptRuns:]
	}
	return started.state(), ""
}

// list answers with the kept jobs under name.
func (j *jobs[Request, Result]) list(s *Server, w http.ResponseWriter, name string) {
	s.mu.Lock()
	states := make([]jobState[Request, Result], 0, len(j.kept))
	for _, kept := range j.kept {
		states = append(states, kept.state())
	}
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string][]jobState[Request, Result]{name: states})
}

// serve answers with the job id, waiting a while for it to end, or stops it.
func (j *jobs[Request, Result]) serve(s *Server, w http.ResponseWriter, r *http.Request, id string, cancel bool) {
	s.mu.Lock()
	var found *job[Request, Result]
	for _, kept := range j.kept {
		if kept.id == id {
			found = kept
		}
	}
	if found != nil && cancel && r.Method == http.MethodPost {
		found.stopping = true
		found.cancel()
	}
	s.mu.Unlock()
	switch {
	case found == nil:
		writeError(w, http.StatusNotFound, j.unknown)
		return
	case cancel && r.Method == http.MethodPost:
		writeJSON(w, http.StatusAccepted, map[string]bool{"canceling": true})
		return
	case cancel || r.Method != http.MethodGet:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	timer := time.NewTimer(eventsWait)
	defer timer.Stop()
	select {
	case <-found.done:
	case <-timer.C:
	case <-r.Context().Done():
		return
	}
	s.mu.Lock()
	state := found.state()
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, state)
}
