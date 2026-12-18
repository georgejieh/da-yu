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
	if s == nil || ctx == nil || s.summaryWriter == nil || scope.Validate() != nil || scope.TenantID() != s.options.TenantID || scope.RepositoryID() != s.options.RepositoryID ||
		request.ReviewScopeIdentity() != scope.Identity() {
		return CodebaseSummaryResult{}, ErrSummaryUnavailable
	}
	policy, err := controlplane.DefaultTaskAttemptPolicy(controlplane.TaskGenerateCandidates)
	if err != nil {
		return CodebaseSummaryResult{}, ErrSummaryUnavailable
	}
	s.mu.Lock()
	if s.closed || s.closing {
		s.mu.Unlock()
		return CodebaseSummaryResult{}, ErrSessionClosed
	}
	if s.admitted[scope.Identity()] {
		s.mu.Unlock()
		return CodebaseSummaryResult{}, ErrSummaryUnavailable
	}
	if s.active || s.blocked {
		s.mu.Unlock()
		return CodebaseSummaryResult{}, ErrSessionBusy
	}
	s.routeFailures.reset()
	execution, cancel := wallclock.WithTimeout(ctx, s.options.Timeout)
	done := make(chan struct{})
	s.cancel, s.done, s.active = cancel, done, true
	s.admitted[scope.Identity()] = true
	s.mu.Unlock()
	defer func() { cancel(); s.mu.Lock(); s.active = false; close(done); s.mu.Unlock() }()
	summary, route, err := s.summaryWriter.Write(execution, scope, policy.RetryDelayMilliseconds(), request, lines, files)
	result := CodebaseSummaryResult{Summary: summary, Route: route, Tokens: s.routeFailures.observedTokens(), Spend: s.routeFailures.spent()}
	return result, err
}
