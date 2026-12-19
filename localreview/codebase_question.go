package localreview

import (
	"context"
	"errors"

	"github.com/georgejieh/da-yu/audit"
	"github.com/georgejieh/da-yu/internal/gateway"
	"github.com/georgejieh/da-yu/internal/review"
)

// ErrQuestionUnavailable is why AskCodebase sent nothing: the session is
// not one NewTargetSession made, or the scope is not a new one of its
// repository.
var ErrQuestionUnavailable = errors.New("codebase question unavailable")

// CodebaseAnswerResult is a checked answer to a codebase question, the
// route that wrote it, and the tokens and spend of its requests.
type CodebaseAnswerResult struct {
	Answer review.CodebaseAnswer
	Route  gateway.RecordedRoute
	Tokens TokenCount
	Spend  SpendObservation
}

// AskCodebase sends request, a codebase question request bound to scope,
// on the finder's route of a session NewTargetSession made, and returns its
// checked answer with the tokens and spend of its requests. files are the
// files the secret scan reads around the sources the request sends. scope
// is used for nothing else. A request whose facts, kept summary or sources
// the secret scan finds a secret in is not sent, and its error names the
// kinds of input that held one (see review.CodebaseQuestionSecretKinds). It
// fails, before anything is sent, with ErrQuestionUnavailable,
// ErrSessionClosed or ErrSessionBusy.
func (s *Session) AskCodebase(ctx context.Context, scope audit.ReviewScope, request review.CodebaseQuestionRequest, files review.SanitizationFiles) (CodebaseAnswerResult, error) {
	if s == nil || s.questionWriter == nil || request.ReviewScopeIdentity() != scope.Identity() {
		return CodebaseAnswerResult{}, ErrQuestionUnavailable
	}
	var result CodebaseAnswerResult
	tokens, spend, err := s.sendCodebaseRequest(ctx, scope, ErrQuestionUnavailable, func(execution context.Context, retryDelayMilliseconds uint32) error {
		var err error
		result.Answer, result.Route, err = s.questionWriter.Write(execution, scope, retryDelayMilliseconds, request, files)
		return err
	})
	result.Tokens, result.Spend = tokens, spend
	return result, err
}
