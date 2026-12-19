package model

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/georgejieh/da-yu/artifact"
	"github.com/georgejieh/da-yu/audit"
	"github.com/georgejieh/da-yu/internal/gateway"
	"github.com/georgejieh/da-yu/internal/provider"
	"github.com/georgejieh/da-yu/internal/review"
)

var (
	// ErrInvalidCodebaseSummaryWriter identifies incomplete writer
	// dependencies, or a request or scope it cannot send.
	ErrInvalidCodebaseSummaryWriter = errors.New("invalid codebase summary writer")
	// ErrCodebaseSummaryRefused is a request that was not sent: the secret
	// scan could not complete, or no route was authorized for it.
	ErrCodebaseSummaryRefused = errors.New("codebase summary request was refused")
	// ErrCodebaseSummaryNotAnswered is a request sent whose route failed.
	ErrCodebaseSummaryNotAnswered = errors.New("codebase summary request was not answered")
	// ErrCodebaseSummaryAnswerUnchecked is an answer that came back but whose
	// statements the answer scan could not check.
	ErrCodebaseSummaryAnswerUnchecked = errors.New("codebase summary answer could not be checked")
)

// CodebaseSummaryAuthorizer selects the finder route of a codebase summary
// request, as it does a generation request's, and durably records its
// selection at at.
type CodebaseSummaryAuthorizer interface {
	Authorize(ctx context.Context, scope audit.ReviewScope, request provider.Request, policyIdentity string, at time.Time) (gateway.RouteAttemptAuthorization, error)
}

// CodebaseSummaryWriter sends a codebase summary request on the finder's
// route: sanitized as a generation request is and refused when the scan
// finds a secret, authorized by the generation authorizer, claimed,
// recorded and settled under its own authorization.
type CodebaseSummaryWriter struct{ codebaseWriter }

// codebaseWriter is what a codebase summary or question writer sends with.
type codebaseWriter struct {
	store          artifact.Store
	catalog        gateway.RouteDispatcherCatalog
	ledger         audit.Ledger
	authorizer     CodebaseSummaryAuthorizer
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

func newCodebaseWriter(store artifact.Store, catalog gateway.RouteDispatcherCatalog, ledger audit.Ledger, authorizer CodebaseSummaryAuthorizer, clock artifact.Clock, sanitizer review.GenerationRequestSanitizer, answers review.AnswerSecretScanner, policyIdentity string, classification artifact.Classification, retention time.Duration) (codebaseWriter, bool) {
	if nilInterface(store) || catalog.Validate() != nil || nilInterface(ledger) || nilInterface(authorizer) || nilInterface(clock) || nilInterface(sanitizer) || !validDigest(sanitizer.Identity()) ||
		nilInterface(answers) || !validDigest(policyIdentity) || retention <= 0 {
		return codebaseWriter{}, false
	}
	return codebaseWriter{store: store, catalog: catalog, ledger: ledger, authorizer: authorizer, clock: clock, sanitizer: sanitizer, expected: sanitizer.ExpectedBinaryDigests(),
		answers: answers, policyIdentity: policyIdentity, classification: classification, retention: retention}, true
}

// NewCodebaseSummaryWriter binds the routing, dispatch, audit and storage
// authority of a review's finder, its generation request sanitizer, the
// scanner of the answer's statements, the review policy identity, and the
// classification and retention of the requests it stores.
func NewCodebaseSummaryWriter(store artifact.Store, catalog gateway.RouteDispatcherCatalog, ledger audit.Ledger, authorizer CodebaseSummaryAuthorizer, clock artifact.Clock, sanitizer review.GenerationRequestSanitizer, answers review.AnswerSecretScanner, policyIdentity string, classification artifact.Classification, retention time.Duration) (*CodebaseSummaryWriter, error) {
	w, ok := newCodebaseWriter(store, catalog, ledger, authorizer, clock, sanitizer, answers, policyIdentity, classification, retention)
	if !ok {
		return nil, ErrInvalidCodebaseSummaryWriter
	}
	return &CodebaseSummaryWriter{w}, nil
}

// WithAnswerRetry returns a copy of w that sends a request once more when
// its answer was not usable, when gate allows the retry's reservation.
func (w *CodebaseSummaryWriter) WithAnswerRetry(gate AnswerRetryGate) *CodebaseSummaryWriter {
	copied := *w
	copied.answerRetry = gate
	return &copied
}

// Write sends request in scope and returns its checked summary, with the
// statements the answer scan finds a secret in dropped, and the route that
// answered. retryDelayMilliseconds is the rate-limit retry delay; lines
// gives the line counts the citations are checked against, and files the
// files the secret scan reads around the file text it sends. A request the
// secret scan finds a secret in is neither stored nor sent, and its error
// names the kinds of input that held one (see review.CodebaseSummarySecretKinds).
// An answer that is not a valid summary is sent once more with an answer
// retry gate, and its error is returned when the last answer is not valid.
func (w *CodebaseSummaryWriter) Write(ctx context.Context, scope audit.ReviewScope, retryDelayMilliseconds uint32, request review.CodebaseSummaryRequest, lines review.CodebaseSummaryLines, files review.SanitizationFiles) (review.CodebaseSummary, gateway.RecordedRoute, error) {
	if w == nil || nilInterface(ctx) || scope.Validate() != nil || request.Validate() != nil || request.ReviewScopeIdentity() != scope.Identity() || lines == nil {
		return review.CodebaseSummary{}, gateway.RecordedRoute{}, ErrInvalidCodebaseSummaryWriter
	}
	secrets := func(_ review.SanitizedModelRequest, receipt review.SanitizedEgressReceipt) error {
		if kinds := request.SecretFieldKinds(receipt); len(kinds) > 0 {
			return review.NewCodebaseSummarySecretError(kinds)
		}
		return nil
	}
	parse := func(response provider.Response) (review.CodebaseSummary, error) {
		return review.ParseCodebaseSummaryAnswer(response, request, lines)
	}
	check := func(ctx context.Context, summary review.CodebaseSummary) (review.CodebaseSummary, error) {
		return review.DropSecretStatements(ctx, w.answers, summary)
	}
	errs := codebaseErrors{invalid: ErrInvalidCodebaseSummaryWriter, refused: ErrCodebaseSummaryRefused, notAnswered: ErrCodebaseSummaryNotAnswered, unchecked: ErrCodebaseSummaryAnswerUnchecked}
	return writeCodebase(ctx, w.codebaseWriter, scope, retryDelayMilliseconds, request, files, errs, secrets, parse, check)
}

// codebaseErrors are the errors of one kind of codebase request.
type codebaseErrors struct{ invalid, refused, notAnswered, unchecked error }

// codebaseRequest is a codebase summary or question request.
type codebaseRequest interface {
	Identity() string
	ProviderRequest() (provider.Request, error)
}

// writeCodebase sanitizes, stores, authorizes and sends request, and
// returns its answer as parse reads it and check keeps it. secrets returns
// the error of a sanitized request and its receipt that stops the request
// before it is stored. An
// answer parse refuses is sent once more through the answer retry gate.
func writeCodebase[T any](ctx context.Context, w codebaseWriter, scope audit.ReviewScope, retryDelayMilliseconds uint32, request codebaseRequest, files review.SanitizationFiles, errs codebaseErrors,
	secrets func(review.SanitizedModelRequest, review.SanitizedEgressReceipt) error, parse func(provider.Response) (T, error), check func(context.Context, T) (T, error)) (T, gateway.RecordedRoute, error) {
	var none T
	started := w.clock.Now().UTC()
	if ctx.Err() != nil || started.UnixMilli() <= 0 {
		return none, gateway.RecordedRoute{}, errs.refused
	}
	raw, err := request.ProviderRequest()
	if err != nil {
		return none, gateway.RecordedRoute{}, errs.invalid
	}
	rawArtifact, err := artifact.New(scope, artifact.KindContextPacket, "application/json", w.classification, artifact.OriginHost, artifact.ProtectionProcessPrivate, []string{request.Identity()}, raw.Payload(), started, started.Add(w.retention))
	if err != nil {
		return none, gateway.RecordedRoute{}, errs.invalid
	}
	sanitized, receipt, err := w.sanitizer.SanitizeGeneration(ctx, raw, scope.Identity(), files)
	if err != nil {
		return none, gateway.RecordedRoute{}, fmt.Errorf("%w: %w", errs.refused, err)
	}
	if err := secrets(sanitized, receipt); err != nil {
		return none, gateway.RecordedRoute{}, err
	}
	requestArtifact, receiptArtifact, err := review.NewSanitizedEgressArtifacts(rawArtifact, sanitized, receipt, w.expected, started)
	if err != nil {
		return none, gateway.RecordedRoute{}, errs.refused
	}
	for _, value := range []artifact.Artifact{rawArtifact, requestArtifact, receiptArtifact} {
		if _, err := w.store.Put(ctx, value, started); err != nil {
			return none, gateway.RecordedRoute{}, errs.refused
		}
	}
	dispatchRequest, err := sanitized.ProviderRequest()
	if err != nil {
		return none, gateway.RecordedRoute{}, errs.refused
	}
	proof, err := newGenerationDispatchProof(rawArtifact, requestArtifact, receiptArtifact, w.expected)
	if err == nil {
		proof, err = bindSanitizedDispatchProofScope(proof, scope)
	}
	if err != nil {
		return none, gateway.RecordedRoute{}, errs.refused
	}
	authorization, err := w.authorizer.Authorize(ctx, scope, dispatchRequest, w.policyIdentity, started)
	if _, over := gateway.RouteContextShortfallOf(err); over {
		return none, gateway.RecordedRoute{}, err
	}
	if err != nil {
		return none, gateway.RecordedRoute{}, fmt.Errorf("%w: %w", errs.refused, err)
	}
	if authorization.Validate() != nil || authorization.RequestIdentity() != dispatchRequest.Identity() || authorization.ReviewScopeIdentity() != scope.Identity() {
		return none, gateway.RecordedRoute{}, errs.refused
	}
	dispatch := func(ctx context.Context, authorization gateway.RouteAttemptAuthorization) (gateway.RouteDispatchResult, error) {
		return dispatchAuthorizedSanitizedRouteFromCatalog(ctx, w.catalog, authorization, dispatchRequest, proof)
	}
	for retried := false; ; retried = true {
		attempt, _, settled := settleRoute(ctx, scope, retryDelayMilliseconds, w.ledger, w.clock, w.wait, authorization, started, dispatch)
		if !settled {
			return none, gateway.RecordedRoute{}, errs.notAnswered
		}
		var rejected error
		var answer T
		if attempt.result.Status() != gateway.RouteDispatchFailed {
			if answer, rejected = parse(attempt.result.Response()); rejected == nil {
				route := gateway.RecordedRoute{RecordIdentity: attempt.authorization.RouteRecordIdentity(), Route: attempt.authorization.RouteReference()}
				checked, err := check(ctx, answer)
				if err != nil {
					return none, route, fmt.Errorf("%w: %w", errs.unchecked, err)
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
			return none, gateway.RecordedRoute{}, errs.notAnswered
		}
		return none, gateway.RecordedRoute{}, rejected
	}
}
