package model

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/georgejieh/da-yu/artifact"
	"github.com/georgejieh/da-yu/audit"
	"github.com/georgejieh/da-yu/internal/gateway"
	"github.com/georgejieh/da-yu/internal/provider"
	"github.com/georgejieh/da-yu/internal/review"
)

var (
	// ErrInvalidCodebaseQuestionWriter identifies incomplete writer
	// dependencies, or a request or scope it cannot send.
	ErrInvalidCodebaseQuestionWriter = errors.New("invalid codebase question writer")
	// ErrCodebaseQuestionRefused is a request that was not sent: the secret
	// scan could not complete, or no route was authorized for it.
	ErrCodebaseQuestionRefused = errors.New("codebase question request was refused")
	// ErrCodebaseQuestionNotAnswered is a request sent whose route failed.
	ErrCodebaseQuestionNotAnswered = errors.New("codebase question request was not answered")
	// ErrCodebaseQuestionAnswerUnchecked is an answer that came back but
	// whose statements the answer scan could not check.
	ErrCodebaseQuestionAnswerUnchecked = errors.New("codebase question answer could not be checked")
)

// CodebaseQuestionWriter sends a codebase question request on the finder's
// route as CodebaseSummaryWriter sends a summary request. A secret the scan
// finds in the question or the earlier turns is masked and the request is
// sent, as a discussion message's is; one found in the facts, the kept
// summary or the sources stops the request.
type CodebaseQuestionWriter struct{ codebaseWriter }

// NewCodebaseQuestionWriter binds what NewCodebaseSummaryWriter binds.
func NewCodebaseQuestionWriter(store artifact.Store, catalog gateway.RouteDispatcherCatalog, ledger audit.Ledger, authorizer CodebaseSummaryAuthorizer, clock artifact.Clock, sanitizer review.GenerationRequestSanitizer, answers review.AnswerSecretScanner, policyIdentity string, classification artifact.Classification, retention time.Duration) (*CodebaseQuestionWriter, error) {
	w, ok := newCodebaseWriter(store, catalog, ledger, authorizer, clock, sanitizer, answers, policyIdentity, classification, retention)
	if !ok {
		return nil, ErrInvalidCodebaseQuestionWriter
	}
	return &CodebaseQuestionWriter{w}, nil
}

// WithAnswerRetry returns a copy of w that sends a request once more when
// its answer was not usable, when gate allows the retry's reservation.
func (w *CodebaseQuestionWriter) WithAnswerRetry(gate AnswerRetryGate) *CodebaseQuestionWriter {
	copied := *w
	copied.answerRetry = gate
	return &copied
}

// Write sends request in scope and returns its checked answer, with the
// statements the answer scan finds a secret in dropped, and the route that
// answered. A request whose facts, kept summary or sources hold a secret is
// neither stored nor sent, and its error names the kinds of input that held
// one (see review.CodebaseQuestionSecretKinds). An answer that is not valid
// is sent once more with an answer retry gate. The answer holds the
// question as it was sent, each secret masked.
func (w *CodebaseQuestionWriter) Write(ctx context.Context, scope audit.ReviewScope, retryDelayMilliseconds uint32, request review.CodebaseQuestionRequest, files review.SanitizationFiles) (review.CodebaseAnswer, gateway.RecordedRoute, error) {
	if w == nil || nilInterface(ctx) || scope.Validate() != nil || request.Validate() != nil || request.ReviewScopeIdentity() != scope.Identity() {
		return review.CodebaseAnswer{}, gateway.RecordedRoute{}, ErrInvalidCodebaseQuestionWriter
	}
	var sent string
	secrets := func(sanitized review.SanitizedModelRequest, receipt review.SanitizedEgressReceipt) error {
		kinds := slices.DeleteFunc(request.SecretFieldKinds(receipt), func(kind string) bool {
			return kind == review.QuestionInputQuestion || kind == review.QuestionInputTurns
		})
		if len(kinds) > 0 {
			return review.NewCodebaseQuestionSecretError(kinds)
		}
		question, ok := review.SentCodebaseQuestion(sanitized)
		if !ok {
			return ErrCodebaseQuestionRefused
		}
		sent = question
		return nil
	}
	parse := func(response provider.Response) (review.CodebaseAnswer, error) {
		return review.ParseCodebaseAnswer(response, request)
	}
	check := func(ctx context.Context, answer review.CodebaseAnswer) (review.CodebaseAnswer, error) {
		return review.DropSecretAnswerStatements(ctx, w.answers, answer)
	}
	errs := codebaseErrors{invalid: ErrInvalidCodebaseQuestionWriter, refused: ErrCodebaseQuestionRefused, notAnswered: ErrCodebaseQuestionNotAnswered, unchecked: ErrCodebaseQuestionAnswerUnchecked}
	answer, route, err := writeCodebase(ctx, w.codebaseWriter, scope, retryDelayMilliseconds, request, files, errs, secrets, parse, check)
	if err == nil {
		answer.Question = sent
	}
	return answer, route, err
}
