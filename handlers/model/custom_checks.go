package model

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/georgejieh/da-yu/artifact"
	"github.com/georgejieh/da-yu/audit"
	"github.com/georgejieh/da-yu/controlplane"
	"github.com/georgejieh/da-yu/internal/gateway"
	"github.com/georgejieh/da-yu/internal/provider"
	"github.com/georgejieh/da-yu/internal/review"
)

// ErrInvalidCustomCheckEvaluator identifies incomplete custom check
// evaluator dependencies, or a stored verification or checks it cannot ask
// about.
var ErrInvalidCustomCheckEvaluator = errors.New("invalid custom check evaluator")

// CustomChecksAuthorizer selects the route of a custom checks request, the
// route verification was sent on, independent of generation, and durably
// records its selection at at.
type CustomChecksAuthorizer interface {
	AuthorizeCustomChecks(ctx context.Context, scope audit.ReviewScope, request provider.Request, generation, verification gateway.RouteAttemptAuthorization, at time.Time) (gateway.RouteAttemptAuthorization, error)
}

// CustomCheckEvaluator asks the checker of a stored verification to answer
// the repository's custom checks, in at most review.MaxCustomCheckRequests
// requests of their own on the route that verified the review.
type CustomCheckEvaluator struct {
	checker    checkerRequests
	authorizer CustomChecksAuthorizer
}

// NewCustomCheckEvaluator binds the routing, dispatch, audit and storage
// authority of a review's checker and its verification request sanitizer.
func NewCustomCheckEvaluator(store artifact.Store, catalog gateway.RouteDispatcherCatalog, ledger audit.Ledger, authorizer CustomChecksAuthorizer, clock artifact.Clock, sanitizer review.VerificationRequestSanitizer) (*CustomCheckEvaluator, error) {
	checker, ok := newCheckerRequests(store, catalog, ledger, clock, sanitizer)
	if !ok || nilInterface(authorizer) {
		return nil, ErrInvalidCustomCheckEvaluator
	}
	return &CustomCheckEvaluator{checker: checker, authorizer: authorizer}, nil
}

// Evaluate reads the stored verification of a finished run and the
// generation result, input and context it rests on, and asks the checker
// about checks (see review.CustomChecksRequests). It reads, stores and
// records on the run's lease clock, runClock. retryDelayMilliseconds is the
// verification task's rate-limit retry delay. It returns one outcome per
// check, in the order of checks: a check of a request that was refused, not
// answered or answered with a document that is not valid could not be
// evaluated. It fails, before any request is sent, only when the stored
// verification cannot be read or checks cannot be asked about.
func (e *CustomCheckEvaluator) Evaluate(ctx context.Context, runClock *controlplane.RunClock, scope audit.ReviewScope, retryDelayMilliseconds uint32, verification, generation, input, contextPacket artifact.Artifact, checks []review.CustomCheckInput) ([]review.CustomCheckOutcome, error) {
	if e == nil || nilInterface(ctx) || scope.Validate() != nil || verification.Scope().Identity() != scope.Identity() {
		return nil, ErrInvalidCustomCheckEvaluator
	}
	clock := controlplane.NewLeaseClock(runClock, e.checker.clock)
	stored, err := ParseStoredVerificationResultArtifact(ctx, e.checker.store, clock.Now().UTC(), verification, generation, input, contextPacket)
	if err != nil {
		return nil, ErrInvalidCustomCheckEvaluator
	}
	generationResult, err := ParseGenerationResultArtifact(generation, input, contextPacket)
	if err != nil {
		return nil, ErrInvalidCustomCheckEvaluator
	}
	requests, outcomes, err := review.CustomChecksRequests(stored.VerificationContext(), checks)
	if err != nil {
		return nil, ErrInvalidCustomCheckEvaluator
	}
	run := checkerRun{scope: scope, clock: clock, retryDelay: retryDelayMilliseconds, generation: generationResult.RouteExecution().Authorization(), checker: stored.RouteExecution().Authorization(), stored: verification,
		files: contextSanitizationFiles(e.checker.store, scope, contextPacket, clock.Now().UTC())}
	for _, request := range requests {
		outcomes = append(outcomes, e.evaluate(ctx, run, request)...)
	}
	byName := make(map[string]review.CustomCheckOutcome, len(outcomes))
	for _, outcome := range outcomes {
		byName[outcome.Name] = outcome
	}
	ordered := make([]review.CustomCheckOutcome, 0, len(checks))
	for _, check := range checks {
		outcome, ok := byName[check.Name]
		if !ok {
			outcome = review.CustomCheckOutcome{Name: check.Name, Status: review.CustomCheckCouldNotEvaluate, Reason: review.CustomCheckNotAnswered}
		}
		ordered = append(ordered, outcome)
	}
	return ordered, nil
}

// WithAnswerRetry returns a copy of e that sends a request once more when
// its answer was not usable, when gate allows the retry's reservation.
func (e *CustomCheckEvaluator) WithAnswerRetry(gate AnswerRetryGate) *CustomCheckEvaluator {
	copied := *e
	copied.checker.answerRetry = gate
	return &copied
}

// evaluate sends one custom checks request and reads its answers. When no
// answer can be read, every check of the request could not be evaluated,
// with why.
func (e *CustomCheckEvaluator) evaluate(ctx context.Context, run checkerRun, request review.CustomChecksRequestContext) []review.CustomCheckOutcome {
	unevaluated := func(reason string) []review.CustomCheckOutcome {
		var outcomes []review.CustomCheckOutcome
		for _, name := range request.Names() {
			outcomes = append(outcomes, review.CustomCheckOutcome{Name: name, Status: review.CustomCheckCouldNotEvaluate, Reason: reason})
		}
		return outcomes
	}
	raw, err := request.ProviderRequest()
	if err != nil {
		return unevaluated(review.CustomCheckRefused)
	}
	var outcomes []review.CustomCheckOutcome
	_, outcome := e.checker.send(ctx, run, raw, e.authorizer.AuthorizeCustomChecks, func(response provider.Response) error {
		outcomes, err = review.ParseCustomChecksAnswer(response, request)
		return err
	})
	switch {
	case outcome == checkerRefused:
		return unevaluated(review.CustomCheckRefused)
	case outcome == checkerOverCeiling:
		return unevaluated(review.CustomCheckOverCeiling)
	case outcome == checkerNoAnswer:
		return unevaluated(review.CustomCheckNoAnswer)
	case err != nil:
		return unevaluated(review.CustomCheckInvalidAnswer)
	}
	return outcomes
}

func (e *CustomCheckEvaluator) String() string   { return "custom check evaluator" }
func (e *CustomCheckEvaluator) GoString() string { return "model.CustomCheckEvaluator{<redacted>}" }
func (e *CustomCheckEvaluator) Format(state fmt.State, verb rune) {
	writeModelRedacted(state, verb, "custom check evaluator", "model.CustomCheckEvaluator{<redacted>}")
}
