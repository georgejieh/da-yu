package webui

import (
	"net/http"
	"strings"

	"github.com/georgejieh/da-yu/internal/reviewapp"
)

// turnState is one message about a finding on its way to the checker, as the
// page reads it.
type turnState = jobState[reviewapp.DiscussionRequest, reviewapp.DiscussionResult]

func newTurns(backend Backend) jobs[reviewapp.DiscussionRequest, reviewapp.DiscussionResult] {
	return jobs[reviewapp.DiscussionRequest, reviewapp.DiscussionResult]{
		work:    backend.Discuss,
		busy:    "the checker is answering another message",
		saving:  "the setup is being saved. Send your message when saving has finished",
		unknown: "no such message",
	}
}

// startTurn sends a message about a finding.
func (s *Server) startTurn(w http.ResponseWriter, r *http.Request) {
	var request reviewapp.DiscussionRequest
	if !readRequest(r, &request) || request.RecordID == "" || request.Finding == "" || strings.TrimSpace(request.Message) == "" {
		writeError(w, http.StatusBadRequest, "the message is not a valid request")
		return
	}
	s.turns.start(s, w, request)
}
