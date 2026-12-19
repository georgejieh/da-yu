package localreview

import (
	"context"
	"errors"

	"github.com/georgejieh/da-yu/audit"
	"github.com/georgejieh/da-yu/controlplane"
	"github.com/georgejieh/da-yu/internal/gateway"
	"github.com/georgejieh/da-yu/internal/review"
	"github.com/georgejieh/da-yu/internal/wallclock"
)

// ErrSummaryUnavailable is why SummarizeCodebase sent nothing: the session
// is not one NewTargetSession made, or the scope is not a new one of its
// repository.
var ErrSummaryUnavailable = errors.New("codebase summary unavailable")

// CodebaseSummaryResult is a checked codebase summary, the route that wrote
// it, and the tokens and spend of its requests.
type CodebaseSummaryResult struct {
	Summary review.CodebaseSummary
	Route   gateway.RecordedRoute
	Tokens  TokenCount
	Spend   SpendObservation
}

// SummarizeCodebase sends request, a codebase summary request bound to
// scope, on the finder's route of a session NewTargetSession made, and
// returns its checked summary with the tokens and spend of its requests.
// lines gives the line counts of the commit's files the citations are
// checked against, and files the files the secret scan reads around the
// file text the request sends. scope is used for nothing else: no review
// runs in it afterwards. A request the secret scan finds a secret in is not sent, and
// its error names the kinds of input that held one (see
// review.CodebaseSummarySecretKinds). It fails, before anything is sent,
// with ErrSummaryUnavailable, ErrSessionClosed or ErrSessionBusy.
func (s *Session) SummarizeCodebase(ctx context.Context, scope audit.ReviewScope, request review.CodebaseSummaryRequest, lines review.CodebaseSummaryLines, files review.SanitizationFiles) (CodebaseSummaryResult, error) {
	if s == nil || s.summaryWriter == nil || request.ReviewScopeIdentity() != scope.Identity() {
		return CodebaseSummaryResult{}, ErrSummaryUnavailable
	}
	var result CodebaseSummaryResult
	tokens, spend, err := s.sendCodebaseRequest(ctx, scope, ErrSummaryUnavailable, func(execution context.Context, retryDelayMilliseconds uint32) error {
		var err error
		result.Summary, result.Route, err = s.summaryWriter.Write(execution, scope, retryDelayMilliseconds, request, lines, files)
		return err
	})
	result.Tokens, result.Spend = tokens, spend
	return result, err
}

// sendCodebaseRequest runs send, the one request of a codebase summary or
// question bound to scope, as the session's active work, and returns the
// tokens and spend of its requests. It fails, before anything is sent, with
// unavailable when scope is not a new one of the session's repository, or
// with ErrSessionClosed or ErrSessionBusy.
func (s *Session) sendCodebaseRequest(ctx context.Context, scope audit.ReviewScope, unavailable error, send func(ctx context.Context, retryDelayMilliseconds uint32) error) (TokenCount, SpendObservation, error) {
	if ctx == nil || scope.Validate() != nil || scope.TenantID() != s.options.TenantID || scope.RepositoryID() != s.options.RepositoryID {
		return TokenCount{}, SpendObservation{}, unavailable
	}
	policy, err := controlplane.DefaultTaskAttemptPolicy(controlplane.TaskGenerateCandidates)
	if err != nil {
		return TokenCount{}, SpendObservation{}, unavailable
	}
	s.mu.Lock()
	if s.closed || s.closing {
		s.mu.Unlock()
		return TokenCount{}, SpendObservation{}, ErrSessionClosed
	}
	if s.admitted[scope.Identity()] {
		s.mu.Unlock()
		return TokenCount{}, SpendObservation{}, unavailable
	}
	if s.active || s.blocked {
		s.mu.Unlock()
		return TokenCount{}, SpendObservation{}, ErrSessionBusy
	}
	s.routeFailures.reset()
	execution, cancel := wallclock.WithTimeout(ctx, s.options.Timeout)
	done := make(chan struct{})
	s.cancel, s.done, s.active = cancel, done, true
	s.admitted[scope.Identity()] = true
	s.mu.Unlock()
	defer func() { cancel(); s.mu.Lock(); s.active = false; close(done); s.mu.Unlock() }()
	err = send(execution, policy.RetryDelayMilliseconds())
	return s.routeFailures.observedTokens(), s.routeFailures.spent(), err
}
