package model

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/georgejieh/da-yu/artifact"
	"github.com/georgejieh/da-yu/audit"
	"github.com/georgejieh/da-yu/internal/gateway"
	"github.com/georgejieh/da-yu/internal/provider"
	"github.com/georgejieh/da-yu/internal/review"
)

var (
	// ErrInvalidCodebaseWriter identifies incomplete writer dependencies, or
	// a request or scope it cannot send.
	ErrInvalidCodebaseWriter = errors.New("invalid codebase writer")
	// ErrCodebaseRequestRefused is a request that was not sent: the secret
	// scan could not complete, or no route was authorized for it.
	ErrCodebaseRequestRefused = errors.New("codebase request was refused")
	// ErrCodebaseRequestNotAnswered is a request sent whose route failed.
	ErrCodebaseRequestNotAnswered = errors.New("codebase request was not answered")
	// ErrCodebaseAnswerUnchecked is an answer that came back but whose
	// statements the answer scan could not check.
	ErrCodebaseAnswerUnchecked = errors.New("codebase answer could not be checked")
)

// CodebaseAuthorizer selects the finder route of a codebase request, as it
// does a generation request's, and durably records its selection at at.
type CodebaseAuthorizer interface {
	Authorize(ctx context.Context, scope audit.ReviewScope, request provider.Request, policyIdentity string, at time.Time) (gateway.RouteAttemptAuthorization, error)
}

// CodebaseWriter sends codebase summary and question requests on the
// finder's route: sanitized as a generation request is, authorized by the
// generation authorizer, claimed, recorded and settled under its own
// authorization.
type CodebaseWriter struct {
	store          artifact.Store
	catalog        gateway.RouteDispatcherCatalog
	ledger         audit.Ledger
	authorizer     CodebaseAuthorizer
	clock          artifact.Clock
	sanitizer      review.GenerationRequestSanitizer
	expected       review.ScannerBinaryDigests
	answers        review.AnswerSecretScanner
	policyIdentity string
	classification artifact.Classification
	retention      time.Duration
	// wait waits out a rate-limit retry delay; nil waits on a timer.
	wait        routeWait
	answerRetry AnswerRetryGate
}

// NewCodebaseWriter binds the routing, dispatch, audit and storage authority
// of a review's finder, its generation request sanitizer, the scanner of the
// answers' statements, the review policy identity, and the classification
// and retention of the requests it stores.
func NewCodebaseWriter(store artifact.Store, catalog gateway.RouteDispatcherCatalog, ledger audit.Ledger, authorizer CodebaseAuthorizer, clock artifact.Clock,
	sanitizer review.GenerationRequestSanitizer, answers review.AnswerSecretScanner, policyIdentity string, classification artifact.Classification, retention time.Duration) (*CodebaseWriter, error) {
	if nilInterface(store) || catalog.Validate() != nil || nilInterface(ledger) || nilInterface(authorizer) || nilInterface(clock) || nilInterface(sanitizer) || !validDigest(sanitizer.Identity()) ||
		nilInterface(answers) || !validDigest(policyIdentity) || retention <= 0 {
		return nil, ErrInvalidCodebaseWriter
	}
	return &CodebaseWriter{store: store, catalog: catalog, ledger: ledger, authorizer: authorizer, clock: clock, sanitizer: sanitizer, expected: sanitizer.ExpectedBinaryDigests(),
		answers: answers, policyIdentity: policyIdentity, classification: classification, retention: retention}, nil
}

// WithAnswerRetry returns a copy of w that sends a request once more when
// its answer was not usable, when gate allows the retry's reservation.
func (w *CodebaseWriter) WithAnswerRetry(gate AnswerRetryGate) *CodebaseWriter {
	copied := *w
	copied.answerRetry = gate
	return &copied
}

// WriteSummary sends request in scope and returns its checked summary, with
// the statements the answer scan finds a secret in dropped, and the route
// that answered. retryDelayMilliseconds is the rate-limit retry delay; lines
// gives the line counts the citations are checked against, and files the
// files the secret scan reads around the file text it sends. A request the
// secret scan finds a secret in is neither stored nor sent, and its error is
// a review.CodebaseSecretError. An answer that is not a valid summary is
// sent once more with an answer retry gate, and its error is returned when
// the last answer is not valid.
func (w *CodebaseWriter) WriteSummary(ctx context.Context, scope audit.ReviewScope, retryDelayMilliseconds uint32, request review.CodebaseSummaryRequest, lines review.CodebaseSummaryLines, files review.SanitizationFiles) (review.CodebaseSummary, gateway.RecordedRoute, error) {
	if lines == nil {
		return review.CodebaseSummary{}, gateway.RecordedRoute{}, ErrInvalidCodebaseWriter
	}
	secrets := func(_ review.SanitizedModelRequest, receipt review.SanitizedEgressReceipt) error {
		if kinds := request.SecretFieldKinds(receipt); len(kinds) > 0 {
			return review.CodebaseSecretError{Kinds: kinds}
		}
		return nil
	}
	parse := func(response provider.Response) (review.CodebaseSummary, error) {
		return review.ParseCodebaseSummaryAnswer(response, request, lines)
	}
	return writeCodebase(ctx, w, scope, retryDelayMilliseconds, request, files, secrets, parse, review.DropSecretStatements)
}

// WriteAnswer sends request in scope as WriteSummary does and returns its
// checked answer, with the statements the answer scan finds a secret in
// dropped, and the route that answered. A secret in the question or the
// earlier turns is masked and the request is sent, as a discussion
// message's is; one in the facts, the kept summary or the sources stops it.
// The answer holds the question as it was sent, each secret masked.
func (w *CodebaseWriter) WriteAnswer(ctx context.Context, scope audit.ReviewScope, retryDelayMilliseconds uint32, request review.CodebaseQuestionRequest, files review.SanitizationFiles) (review.CodebaseAnswer, gateway.RecordedRoute, error) {
	var sent string
	secrets := func(sanitized review.SanitizedModelRequest, receipt review.SanitizedEgressReceipt) error {
		kinds := slices.DeleteFunc(request.SecretFieldKinds(receipt), func(kind string) bool {
			return kind == review.QuestionInputQuestion || kind == review.QuestionInputTurns
		})
		if len(kinds) > 0 {
			return review.CodebaseSecretError{Kinds: kinds}
		}
		question, ok := review.SentCodebaseQuestion(sanitized)
		if !ok {
			return ErrCodebaseRequestRefused
		}
		sent = question
		return nil
	}
	parse := func(response provider.Response) (review.CodebaseAnswer, error) {
		return review.ParseCodebaseAnswer(response, request)
	}
	answer, route, err := writeCodebase(ctx, w, scope, retryDelayMilliseconds, request, files, secrets, parse, review.DropSecretAnswerStatements)
	if err == nil {
		answer.Question = sent
	}
	return answer, route, err
}

// codebaseRequest is a codebase summary or question request.
type codebaseRequest interface {
	Identity() string
	ReviewScopeIdentity() string
	Validate() error
	ProviderRequest() (provider.Request, error)
}

// writeCodebase sanitizes, stores, authorizes and sends request, and
// returns its answer as parse reads it and drop leaves it after the answer
// scan. secrets returns the error of a sanitized request and its receipt
// that stops the request before it is stored. An answer parse refuses is
// sent once more through the answer retry gate.
func writeCodebase[T any](ctx context.Context, w *CodebaseWriter, scope audit.ReviewScope, retryDelayMilliseconds uint32, request codebaseRequest, files review.SanitizationFiles,
	secrets func(review.SanitizedModelRequest, review.SanitizedEgressReceipt) error, parse func(provider.Response) (T, error),
	drop func(context.Context, review.AnswerSecretScanner, T) (T, error)) (T, gateway.RecordedRoute, error) {
	var none T
	if w == nil || nilInterface(ctx) || scope.Validate() != nil || request.Validate() != nil || request.ReviewScopeIdentity() != scope.Identity() {
		return none, gateway.RecordedRoute{}, ErrInvalidCodebaseWriter
	}
	started := w.clock.Now().UTC()
	if ctx.Err() != nil || started.UnixMilli() <= 0 {
		return none, gateway.RecordedRoute{}, ErrCodebaseRequestRefused
	}
	raw, err := request.ProviderRequest()
	if err != nil {
		return none, gateway.RecordedRoute{}, ErrInvalidCodebaseWriter
	}
	rawArtifact, err := artifact.New(scope, artifact.KindContextPacket, "application/json", w.classification, artifact.OriginHost, artifact.ProtectionProcessPrivate, []string{request.Identity()}, raw.Payload(), started, started.Add(w.retention))
	if err != nil {
		return none, gateway.RecordedRoute{}, ErrInvalidCodebaseWriter
	}
	sanitized, receipt, err := w.sanitizer.SanitizeGeneration(ctx, raw, scope.Identity(), files)
	if err != nil {
		return none, gateway.RecordedRoute{}, fmt.Errorf("%w: %w", ErrCodebaseRequestRefused, err)
	}
	if err := secrets(sanitized, receipt); err != nil {
		return none, gateway.RecordedRoute{}, err
	}
	requestArtifact, receiptArtifact, err := review.NewSanitizedEgressArtifacts(rawArtifact, sanitized, receipt, w.expected, started)
	if err != nil {
		return none, gateway.RecordedRoute{}, ErrCodebaseRequestRefused
	}
	for _, value := range []artifact.Artifact{rawArtifact, requestArtifact, receiptArtifact} {
		if _, err := w.store.Put(ctx, value, started); err != nil {
			return none, gateway.RecordedRoute{}, ErrCodebaseRequestRefused
		}
	}
	dispatchRequest, err := sanitized.ProviderRequest()
	if err != nil {
		return none, gateway.RecordedRoute{}, ErrCodebaseRequestRefused
	}
	proof, err := newGenerationDispatchProof(rawArtifact, requestArtifact, receiptArtifact, w.expected)
	if err == nil {
		proof, err = bindSanitizedDispatchProofScope(proof, scope)
	}
	if err != nil {
		return none, gateway.RecordedRoute{}, ErrCodebaseRequestRefused
	}
	authorization, err := w.authorizer.Authorize(ctx, scope, dispatchRequest, w.policyIdentity, started)
	if _, over := gateway.RouteContextShortfallOf(err); over {
		return none, gateway.RecordedRoute{}, err
	}
	if err != nil {
		return none, gateway.RecordedRoute{}, fmt.Errorf("%w: %w", ErrCodebaseRequestRefused, err)
	}
	if authorization.Validate() != nil || authorization.RequestIdentity() != dispatchRequest.Identity() || authorization.ReviewScopeIdentity() != scope.Identity() {
		return none, gateway.RecordedRoute{}, ErrCodebaseRequestRefused
	}
	dispatch := func(ctx context.Context, authorization gateway.RouteAttemptAuthorization) (gateway.RouteDispatchResult, error) {
		return dispatchAuthorizedSanitizedRouteFromCatalog(ctx, w.catalog, authorization, dispatchRequest, proof)
	}
	for retried := false; ; retried = true {
		attempt, _, settled := settleRoute(ctx, scope, retryDelayMilliseconds, w.ledger, w.clock, w.wait, authorization, started, dispatch)
		if !settled {
			return none, gateway.RecordedRoute{}, ErrCodebaseRequestNotAnswered
		}
		var rejected error
		var answer T
		if attempt.result.Status() != gateway.RouteDispatchFailed {
			if answer, rejected = parse(attempt.result.Response()); rejected == nil {
				route := gateway.RecordedRoute{RecordIdentity: attempt.authorization.RouteRecordIdentity(), Route: attempt.authorization.RouteReference()}
				checked, err := drop(ctx, w.answers, answer)
				if err != nil {
					return none, route, fmt.Errorf("%w: %w", ErrCodebaseAnswerUnchecked, err)
				}
				return checked, route, nil
			}
		}
		if !retried {
			if next, ok := answerRetry(w.answerRetry, attempt, rejected); ok {
				authorization, started = next, w.clock.Now().UTC()
				continue
			}
		}
		if rejected == nil {
			return none, gateway.RecordedRoute{}, ErrCodebaseRequestNotAnswered
		}
		return none, gateway.RecordedRoute{}, rejected
	}
}
