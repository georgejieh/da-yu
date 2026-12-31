package webui

import (
	"context"
	"net/http"

	"github.com/georgejieh/da-yu/internal/reviewapp"
)

// summaryEstimateState and summaryWriteState are one estimate and one write
// of the codebase summary as the page reads them.
type (
	summaryEstimateState = jobState[reviewapp.SummaryRequest, reviewapp.SummaryEstimate]
	summaryWriteState    = jobState[reviewapp.SummaryRequest, reviewapp.SummaryResult]
)

func newSummaryEstimates(work func(context.Context, reviewapp.SummaryRequest) reviewapp.SummaryEstimate) jobs[reviewapp.SummaryRequest, reviewapp.SummaryEstimate] {
	return jobs[reviewapp.SummaryRequest, reviewapp.SummaryEstimate]{
		work:    work,
		busy:    "a codebase summary is already being estimated",
		saving:  "the setup is being saved. Estimate the summary when saving has finished",
		unknown: "no such estimate",
	}
}

func newSummaryWrites(backend Backend) jobs[reviewapp.SummaryRequest, reviewapp.SummaryResult] {
	return jobs[reviewapp.SummaryRequest, reviewapp.SummaryResult]{
		work:    backend.WriteSummary,
		busy:    "a codebase summary is already being written",
		saving:  "the setup is being saved. Write the summary when saving has finished",
		unknown: "no such summary",
	}
}

// summary answers with the kept codebase summary of HEAD. HEAD may have to be
// indexed first, so one request does this at a time, and it stops when the
// page leaves.
func (s *Server) summary(w http.ResponseWriter, r *http.Request) {
	select {
	case s.summaryRead <- struct{}{}:
		defer func() { <-s.summaryRead }()
	case <-r.Context().Done():
		return
	}
	writeJSON(w, http.StatusOK, s.backend.Summary(r.Context()))
}

// startSummaryEstimate estimates a codebase summary, which sends nothing to a
// model.
func (s *Server) startSummaryEstimate(w http.ResponseWriter, r *http.Request) {
	var request reviewapp.SummaryRequest
	if !readRequest(r, &request) || request.EstimateID != "" {
		writeError(w, http.StatusBadRequest, "the estimate request is not valid")
		return
	}
	s.summaryEstimates.start(s, w, request)
}

func (s *Server) estimateSummary(ctx context.Context, request reviewapp.SummaryRequest) reviewapp.SummaryEstimate {
	return estimateOnce(s, s.written, func() (reviewapp.SummaryEstimate, string) {
		estimate := s.backend.EstimateSummary(ctx, request)
		return estimate, estimate.ID
	})
}

// startSummaryWrite writes the codebase summary that was estimated, once for
// each estimate.
func (s *Server) startSummaryWrite(w http.ResponseWriter, r *http.Request) {
	var request reviewapp.SummaryRequest
	if !readRequest(r, &request) || request.EstimateID == "" {
		writeError(w, http.StatusBadRequest, "the summary request is not valid")
		return
	}
	state, refusal := s.beginSummaryWrite(request)
	if refusal != "" {
		writeError(w, http.StatusConflict, refusal)
		return
	}
	writeJSON(w, http.StatusCreated, state)
}

func (s *Server) beginSummaryWrite(request reviewapp.SummaryRequest) (state summaryWriteState, refusal string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.written.settle()
	if _, repeated := s.written[request.EstimateID]; repeated && s.summaryWrites.running() == nil {
		return state, "this estimate already started a summary. Nothing was sent. Get a new estimate to write another"
	}
	state, refusal = s.summaryWrites.begin(s, request)
	if refusal == "" {
		write := s.summaryWrites.kept[len(s.summaryWrites.kept)-1]
		s.written[request.EstimateID] = &startedWork{write.done, func() bool { return write.result.Code != 0 && write.result.Requests == 0 }}
	}
	return state, refusal
}
