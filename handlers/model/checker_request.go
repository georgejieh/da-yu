package model

import (
	"context"
	"time"

	"github.com/georgejieh/da-yu/artifact"
	"github.com/georgejieh/da-yu/audit"
	"github.com/georgejieh/da-yu/controlplane"
	"github.com/georgejieh/da-yu/internal/gateway"
	"github.com/georgejieh/da-yu/internal/provider"
	"github.com/georgejieh/da-yu/internal/review"
)

// checkerRequests sends the requests a review's checker is asked after its
// verification: each is sanitized as a verification request is, authorized
// on the verification's route, claimed, recorded and settled under its own
// authorization, and none ever changes the stored verification.
type checkerRequests struct {
	store     artifact.Store
	catalog   gateway.RouteDispatcherCatalog
	ledger    audit.Ledger
	clock     artifact.Clock
	sanitizer review.VerificationRequestSanitizer
	expected  review.ScannerBinaryDigests
	// wait waits out a rate-limit retry delay; nil waits on a timer.
	wait routeWait
	// answerRetry, when set, lets a request whose answer was not usable be
	// sent once more (see answerRetry).
	answerRetry AnswerRetryGate
}

func newCheckerRequests(store artifact.Store, catalog gateway.RouteDispatcherCatalog, ledger audit.Ledger, clock artifact.Clock, sanitizer review.VerificationRequestSanitizer) (checkerRequests, bool) {
	if nilInterface(store) || catalog.Validate() != nil || nilInterface(ledger) || nilInterface(clock) || nilInterface(sanitizer) || !validDigest(sanitizer.Identity()) {
		return checkerRequests{}, false
	}
	return checkerRequests{store: store, catalog: catalog, ledger: ledger, clock: clock, sanitizer: sanitizer, expected: sanitizer.ExpectedBinaryDigests()}, true
}

// checkerRun is what the checker requests after one stored verification
// share: the scope, lease clock and retry delay of its run, the generation
// and verification authorizations, the stored verification, and the files
// the sanitizer scans the sent sources with, none for custom checks, which
// rebuild their own.
type checkerRun struct {
	scope               audit.ReviewScope
	clock               controlplane.LeaseClock
	retryDelay          uint32
	generation, checker gateway.RouteAttemptAuthorization
	stored              artifact.Artifact
	files               review.SanitizationFiles
}

// checkerAuthorize selects the route of one checker request, given the
// generation and verification authorizations of its run, and records its
// selection at at.
type checkerAuthorize func(ctx context.Context, scope audit.ReviewScope, request provider.Request, generation, verification gateway.RouteAttemptAuthorization, at time.Time) (gateway.RouteAttemptAuthorization, error)

// checkerOutcome is whether a checker request was answered, or why not.
type checkerOutcome int

const (
	checkerAnswered checkerOutcome = iota
	checkerRefused
	checkerOverCeiling
	checkerNoAnswer
)

// send keeps the raw request and its sanitized copy and receipt, sends the
// copy on the route authorize selects, and returns the answer, all on the
// run's lease clock. With an
// answer retry gate, an answer that parse refuses, or one cut off at the
// output allowance, is sent once more, as settleAnswer does for a task's
// request, and the retry's answer is returned. parse may be nil.
func (c checkerRequests) send(ctx context.Context, run checkerRun, raw provider.Request, authorize checkerAuthorize, parse func(provider.Response) error) (provider.Response, checkerOutcome) {
	started := run.clock.Now().UTC()
	if ctx.Err() != nil || started.UnixMilli() <= 0 {
		return provider.Response{}, checkerRefused
	}
	rawArtifact, err := artifact.New(run.scope, artifact.KindContextPacket, "application/json", run.stored.Classification(), artifact.OriginHost, run.stored.Protection(), []string{run.stored.Identity()}, raw.Payload(), started, run.stored.ExpiresAt())
	if err != nil {
		return provider.Response{}, checkerRefused
	}
	sanitized, receipt, err := c.sanitizer.SanitizeVerification(ctx, raw, run.scope.Identity(), run.files)
	if err != nil {
		return provider.Response{}, checkerRefused
	}
	requestArtifact, receiptArtifact, err := review.NewSanitizedEgressArtifacts(rawArtifact, sanitized, receipt, c.expected, started)
	if err != nil {
		return provider.Response{}, checkerRefused
	}
	for _, value := range []artifact.Artifact{rawArtifact, requestArtifact, receiptArtifact} {
		if _, err := c.store.Put(ctx, value, started); err != nil {
			return provider.Response{}, checkerRefused
		}
	}
	dispatchRequest, err := sanitized.ProviderRequest()
	if err != nil {
		return provider.Response{}, checkerRefused
	}
	proof, err := newRawRequestDispatchProof(rawArtifact, requestArtifact, receiptArtifact, c.expected)
	if err == nil {
		proof, err = bindSanitizedDispatchProofScope(proof, run.scope)
	}
	if err != nil {
		return provider.Response{}, checkerRefused
	}
	authorization, err := authorize(ctx, run.scope, dispatchRequest, run.generation, run.checker, started)
	if _, over := gateway.RouteContextShortfallOf(err); over {
		return provider.Response{}, checkerOverCeiling
	}
	if err != nil || authorization.Validate() != nil || authorization.RequestIdentity() != dispatchRequest.Identity() || authorization.ReviewScopeIdentity() != run.scope.Identity() || authorization.RouteRecordIdentity() != run.checker.RouteRecordIdentity() {
		return provider.Response{}, checkerRefused
	}
	dispatch := func(ctx context.Context, authorization gateway.RouteAttemptAuthorization) (gateway.RouteDispatchResult, error) {
		return dispatchAuthorizedSanitizedRouteFromCatalog(ctx, c.catalog, authorization, dispatchRequest, proof)
	}
	for retried := false; ; retried = true {
		attempt, _, settled := settleRoute(ctx, run.scope, run.retryDelay, c.ledger, run.clock, c.wait, authorization, started, dispatch)
		if !settled {
			return provider.Response{}, checkerNoAnswer
		}
		var rejected error
		if attempt.result.Status() != gateway.RouteDispatchFailed {
			if parse == nil {
				return attempt.result.Response(), checkerAnswered
			}
			if rejected = parse(attempt.result.Response()); rejected == nil {
				return attempt.result.Response(), checkerAnswered
			}
		}
		if !retried {
			if next, ok := answerRetry(c.answerRetry, attempt, rejected); ok {
				authorization, started = next, run.clock.Now().UTC()
				continue
			}
		}
		if rejected == nil {
			return provider.Response{}, checkerNoAnswer
		}
		return attempt.result.Response(), checkerAnswered
	}
}
