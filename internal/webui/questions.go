package webui

import (
	"net/http"
	"strings"

	"github.com/georgejieh/da-yu/internal/reviewapp"
)

// questionState is one question about the codebase as the page reads it.
type questionState = jobState[reviewapp.QuestionRequest, reviewapp.QuestionResult]

func newQuestions(backend Backend) jobs[reviewapp.QuestionRequest, reviewapp.QuestionResult] {
	return jobs[reviewapp.QuestionRequest, reviewapp.QuestionResult]{
		work:    backend.Ask,
		busy:    "another question is being answered",
		saving:  "the setup is being saved. Send your question when saving has finished",
		unknown: "no such question",
	}
}

// startQuestion sends a question about the codebase. The page names the
// conversation it shows, so it cannot ask for the newest one.
func (s *Server) startQuestion(w http.ResponseWriter, r *http.Request) {
	var request reviewapp.QuestionRequest
	if !readRequest(r, &request) || strings.TrimSpace(request.Question) == "" || request.Continue ||
		request.Conversation != "" && !conversationName.MatchString(request.Conversation) {
		writeError(w, http.StatusBadRequest, "the question is not a valid request")
		return
	}
	s.questions.start(s, w, request)
}

func (s *Server) listConversations(w http.ResponseWriter, r *http.Request) {
	conversations := append([]reviewapp.ConversationSummary{}, s.backend.Conversations(r.Context())...)
	writeJSON(w, http.StatusOK, map[string][]reviewapp.ConversationSummary{"conversations": conversations})
}

func (s *Server) conversation(w http.ResponseWriter, r *http.Request, id string) {
	conversation, ok := s.backend.Conversation(r.Context(), id)
	if !ok {
		writeError(w, http.StatusNotFound, "no conversation "+id)
		return
	}
	writeJSON(w, http.StatusOK, conversation)
}
