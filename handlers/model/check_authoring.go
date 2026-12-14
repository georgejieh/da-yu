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

// ErrInvalidCheckWriter identifies incomplete check writer dependencies, or
// a stored verification or a choice of findings it cannot ask checks for.
var ErrInvalidCheckWriter = errors.New("invalid model-written check writer")

// CheckAuthoringAuthorizer selects the route of a check authoring request,
// the route verification was sent on, independent of generation, and
// durably records its selection at at.
type CheckAuthoringAuthorizer interface {
	AuthorizeCheckAuthoring(ctx context.Context, scope audit.ReviewScope, request provider.Request, generation, verification gateway.RouteAttemptAuthorization, at time.Time) (gateway.RouteAttemptAuthorization, error)
}

// CheckWriter asks the checker of a stored verification for model-written
// checks: for each verified finding the caller chose, a check authoring
// request of its own on the route that verified it. Each request is
// sanitized, authorized, claimed, recorded and settled as a verification
// request is, and none ever changes the stored verification.
type CheckWriter struct {
	checker    checkerRequests
	authorizer CheckAuthoringAuthorizer
	frameworks []string
}

// NewCheckWriter binds the routing, dispatch, audit and storage authority of
// a review's checker, its verification request sanitizer, and frameworks,
// the test frameworks whose checks ran on head.
func NewCheckWriter(store artifact.Store, catalog gateway.RouteDispatcherCatalog, ledger audit.Ledger, authorizer CheckAuthoringAuthorizer, clock artifact.Clock, sanitizer review.VerificationRequestSanitizer, frameworks []string) (*CheckWriter, error) {
	sorted, err := review.CheckFrameworks(frameworks)
	checker, ok := newCheckerRequests(store, catalog, ledger, clock, sanitizer)
	if err != nil || !ok || nilInterface(authorizer) {
		return nil, ErrInvalidCheckWriter
	}
	return &CheckWriter{checker: checker, authorizer: authorizer, frameworks: sorted}, nil
}

// Write reads the stored verification of a finished run, its verified
// finding set and the generation result, input and context it rests on, and
// asks for a test of each verified finding named by findings, in that order,
// at most review.MaxAuthoredChecks. It reads, stores and records on the run's
// lease clock, runClock. retryDelayMilliseconds is the verification task's
// rate-limit retry delay. It returns the tests and the findings whose test
// was not written, with why. It fails, before any request is sent, only when
// the stored verification cannot be read or findings cannot be asked for.
func (w *CheckWriter) Write(ctx context.Context, runClock *controlplane.RunClock, scope audit.ReviewScope, retryDelayMilliseconds uint32, verification, generation, input, contextPacket artifact.Artifact, findings []string) ([]review.AuthoredCheck, []review.UnwrittenCheck, error) {
	if w == nil || nilInterface(ctx) || scope.Validate() != nil || verification.Scope().Identity() != scope.Identity() {
		return nil, nil, ErrInvalidCheckWriter
	}
	clock := controlplane.NewLeaseClock(runClock, w.checker.clock)
	stored, err := ParseStoredVerificationResultArtifact(ctx, w.checker.store, clock.Now().UTC(), verification, generation, input, contextPacket)
	if err != nil {
		return nil, nil, ErrInvalidCheckWriter
	}
	generationResult, err := ParseGenerationResultArtifact(generation, input, contextPacket)
	if err != nil {
		return nil, nil, ErrInvalidCheckWriter
	}
	requests, unwritten, err := review.CheckAuthoringRequests(stored.VerificationContext(), stored.VerifiedFindings(), w.frameworks, findings)
	if err != nil {
		return nil, nil, ErrInvalidCheckWriter
	}
	files := contextSanitizationFiles(w.checker.store, scope, contextPacket, clock.Now().UTC())
	run := checkerRun{scope: scope, clock: clock, retryDelay: retryDelayMilliseconds, generation: generationResult.RouteExecution().Authorization(), checker: stored.RouteExecution().Authorization(), stored: verification, files: files}
	var checks []review.AuthoredCheck
	for _, request := range requests {
		check, reason := w.writeCheck(ctx, run, request)
		if reason != "" {
			unwritten = append(unwritten, review.UnwrittenCheck{FindingIdentity: request.FindingIdentity(), Reason: reason, Discarded: reason != review.CheckNotPossible})
			continue
		}
		checks = append(checks, check)
	}
	return checks, unwritten, nil
}

// writeCheck sends one check authoring request and reads the test. It
// returns why no test was written instead when any step fails.
func (w *CheckWriter) writeCheck(ctx context.Context, run checkerRun, request review.CheckAuthoringRequestContext) (review.AuthoredCheck, string) {
	raw, err := request.ProviderRequest()
	if err != nil {
		return review.AuthoredCheck{}, review.CheckRefused
	}
	response, outcome := w.checker.send(ctx, run, raw, w.authorizer.AuthorizeCheckAuthoring, nil)
	switch outcome {
	case checkerRefused:
		return review.AuthoredCheck{}, review.CheckRefused
	case checkerOverCeiling:
		return review.AuthoredCheck{}, review.CheckOverCeiling
	case checkerNoAnswer:
		return review.AuthoredCheck{}, review.CheckNoAnswer
	}
	check, err := review.ParseCheckAuthoringAnswer(response, request)
	switch {
	case errors.Is(err, review.ErrCheckNotPossible):
		return review.AuthoredCheck{}, review.CheckNotPossible
	case err != nil:
		return review.AuthoredCheck{}, review.CheckInvalidAnswer
	}
	return check, ""
}

func (w *CheckWriter) String() string   { return "model-written check writer" }
func (w *CheckWriter) GoString() string { return "model.CheckWriter{<redacted>}" }
func (w *CheckWriter) Format(state fmt.State, verb rune) {
	writeModelRedacted(state, verb, "model-written check writer", "model.CheckWriter{<redacted>}")
}
