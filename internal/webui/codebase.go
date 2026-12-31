package webui

import (
	"context"
	"net/http"

	"github.com/georgejieh/da-yu/internal/reviewapp"
)

// estimateState is one estimate of a codebase review as the page reads it.
type estimateState = jobState[reviewapp.ReviewRequest, reviewapp.CodebaseEstimate]

func newEstimates(work func(context.Context, reviewapp.ReviewRequest) reviewapp.CodebaseEstimate) jobs[reviewapp.ReviewRequest, reviewapp.CodebaseEstimate] {
	return jobs[reviewapp.ReviewRequest, reviewapp.CodebaseEstimate]{
		work:    work,
		busy:    "a codebase review is already being estimated",
		saving:  "the setup is being saved. Estimate the review when saving has finished",
		unknown: "no such estimate",
	}
}

// startEstimate estimates a codebase review, which sends nothing to a model.
func (s *Server) startEstimate(w http.ResponseWriter, r *http.Request) {
	var request reviewapp.ReviewRequest
	if !readRequest(r, &request) || !validChecks(request.Checks) || request.Kind != "" && request.Kind != reviewapp.KindCodebase ||
		request.Base != "" || request.Head != "" || request.ModelChecks || request.EstimateID != "" {
		writeError(w, http.StatusBadRequest, "the estimate request is not valid")
		return
	}
	s.estimates.start(s, w, request)
}

// estimate runs the estimate of request.
func (s *Server) estimate(ctx context.Context, request reviewapp.ReviewRequest) reviewapp.CodebaseEstimate {
	return estimateOnce(s, s.started, func() (reviewapp.CodebaseEstimate, string) {
		estimate := s.backend.EstimateCodebase(ctx, request)
		return estimate, estimate.ID
	})
}

// starts holds the estimate IDs that started work and cannot start more,
// each with that work until it has ended. The server's mu guards it.
type starts map[string]*startedWork

// startedWork is work that an estimate started. unsent reports, once done is
// closed, that it was refused before it sent anything.
type startedWork struct {
	done   <-chan struct{}
	unsent func() bool
}

// settle drops the work that has ended, and the ID of work that was refused
// before it sent anything.
func (s starts) settle() {
	for id, work := range s {
		if work == nil {
			continue
		}
		select {
		case <-work.done:
			if work.unsent() {
				delete(s, id)
			} else {
				s[id] = nil
			}
		default:
		}
	}
}

// estimateOnce runs an estimate and returns it. One with the ID of an
// earlier estimate allows one more start with it, unless the work that ID
// started still ran when this estimate began.
func estimateOnce[Estimate any](s *Server, started starts, run func() (Estimate, string)) Estimate {
	s.mu.Lock()
	started.settle()
	ended := map[string]bool{}
	for id, work := range started {
		ended[id] = work == nil
	}
	s.mu.Unlock()
	estimate, id := run()
	s.mu.Lock()
	defer s.mu.Unlock()
	if ended[id] {
		delete(started, id)
	}
	return estimate
}

// startReview starts the review request asks for, or returns why it does
// not: a codebase review starts once from an estimate. The caller holds mu.
func (s *Server) startReview(request reviewapp.ReviewRequest) (run *reviewapp.Run, refusal string) {
	if request.Kind != reviewapp.KindCodebase || request.EstimateID == "" {
		return s.backend.StartReview(s.ctx, request), ""
	}
	s.started.settle()
	if _, repeated := s.started[request.EstimateID]; repeated {
		return nil, "this estimate already started a review. Nothing was sent. Get a new estimate to review again"
	}
	run = s.backend.StartReview(s.ctx, request)
	s.started[request.EstimateID] = &startedWork{run.Done(), func() bool {
		result := run.Result()
		return result.Review == nil && result.Problem != ""
	}}
	return run, ""
}

// record answers with one saved review and all it holds.
func (s *Server) record(w http.ResponseWriter, r *http.Request, id string) {
	record, ok := s.backend.Record(r.Context(), id)
	if !ok {
		writeError(w, http.StatusNotFound, "no saved review "+id)
		return
	}
	writeJSON(w, http.StatusOK, record)
}
