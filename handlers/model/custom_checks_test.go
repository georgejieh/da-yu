package model

import (
	"bytes"
	"context"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/georgejieh/da-yu/audit"
	"github.com/georgejieh/da-yu/controlplane"
	"github.com/georgejieh/da-yu/internal/gateway"
	"github.com/georgejieh/da-yu/internal/provider"
	"github.com/georgejieh/da-yu/internal/review"
	"github.com/georgejieh/da-yu/internal/testsupport"
	"github.com/georgejieh/da-yu/internal/wallclock"
)

// customChecksAuthorizer authorizes each custom checks request on the
// verification's route and records its selection at the time it is given,
// or refuses it with err.
type customChecksAuthorizer struct {
	t      *testing.T
	ledger audit.Ledger
	err    error
	calls  int
}

func (a *customChecksAuthorizer) AuthorizeCustomChecks(_ context.Context, scope audit.ReviewScope, request provider.Request, _, verification gateway.RouteAttemptAuthorization, at time.Time) (gateway.RouteAttemptAuthorization, error) {
	a.calls++
	if a.err != nil {
		return gateway.RouteAttemptAuthorization{}, a.err
	}
	authorization := routeAuthorization(a.t, scope, request, "verifier-provider", "test-verifier", "primary/verifier", "verifier-model", "1", strings.Repeat("d", 64), verification.RouteRecordIdentity())
	appendSelectionEvent(a.t, a.ledger, scope, authorization, at)
	return authorization, nil
}

// evaluateAfterVerification runs the verifier of the completed generation
// fixture, then asks a CustomCheckEvaluator about checks through authorizer;
// the checker answers the custom checks request with answer. It returns the
// stored verification, read again after the checks, the dispatcher, the
// run's ledger events and the outcomes.
func evaluateAfterVerification(t *testing.T, authorizer *customChecksAuthorizer, answer gateway.RouteDispatchResult, checks []review.CustomCheckInput) (VerificationResult, *sequenceDispatcher, []audit.Event, []review.CustomCheckOutcome) {
	t.Helper()
	return evaluateWithAnswerRetry(t, authorizer, nil, checks, answer)
}

// evaluateWithAnswerRetry is evaluateAfterVerification with an answer retry
// gate, the checker answering the custom checks requests with answers in
// turn.
func evaluateWithAnswerRetry(t *testing.T, authorizer *customChecksAuthorizer, gate AnswerRetryGate, checks []review.CustomCheckInput, answers ...gateway.RouteDispatchResult) (VerificationResult, *sequenceDispatcher, []audit.Event, []review.CustomCheckOutcome) {
	t.Helper()
	return evaluateOn(t, authorizer, gate, checks, time.UnixMilli(222), nil, answers...)
}

// evaluateOn is evaluateWithAnswerRetry with an evaluator whose wall clock
// reads wall, evaluating on the run's lease clock run.
func evaluateOn(t *testing.T, authorizer *customChecksAuthorizer, gate AnswerRetryGate, checks []review.CustomCheckInput, wall time.Time, run *controlplane.RunClock, answers ...gateway.RouteDispatchResult) (VerificationResult, *sequenceDispatcher, []audit.Event, []review.CustomCheckOutcome) {
	t.Helper()
	scope, store, ledger, contextArtifact, inputArtifact, generationArtifact, generation := completedGenerationFixture(t)
	verificationContext := generationContextForResult(t, contextArtifact, inputArtifact, generation)
	rawVerificationRequest, _ := verificationContext.ProviderRequest()
	sanitizer := testsupport.NewCleanVerificationSanitizer()
	sanitizedVerification, _, err := sanitizer.SanitizeVerification(context.Background(), rawVerificationRequest, scope.Identity(), nil)
	if err != nil {
		t.Fatal(err)
	}
	verificationRequest, err := sanitizedVerification.ProviderRequest()
	if err != nil {
		t.Fatal(err)
	}
	verificationAuthorization := routeAuthorization(t, scope, verificationRequest, "verifier-provider", "test-verifier", "primary/verifier", "verifier-model", "1", strings.Repeat("e", 64), strings.Repeat("f", 64))
	policy, _ := gateway.NewRouteIndependencePolicy(gateway.RouteIndependenceDistinctProvider)
	authority, err := NewVerificationAuthority(verificationRequest, generation.RouteExecution(), verificationAuthorization, policy)
	if err != nil {
		t.Fatal(err)
	}
	appendSelectionEvent(t, ledger, scope, verificationAuthorization, time.UnixMilli(210))
	authorizer.t, authorizer.ledger = t, ledger
	dispatcher := &sequenceDispatcher{adapterID: "test-verifier", results: append([]gateway.RouteDispatchResult{verificationProviderResult(t, generation.Candidates())}, answers...)}
	catalog, _ := gateway.NewRouteDispatcherCatalog([]gateway.RouteDispatcher{dispatcher})
	handler, err := NewVerificationHandler(store, catalog, ledger, &fixedVerificationAuthorizer{identity: strings.Repeat("a", 64), authority: authority}, fixedClock{at: time.UnixMilli(220)}, sanitizer)
	if err != nil {
		t.Fatal(err)
	}
	completion := handler.Execute(context.Background(), verificationTaskRequest(t, scope, generationArtifact.Identity(), handler.HandlerIdentity()))
	if completion.Status() != controlplane.TaskCompletionSucceeded {
		t.Fatalf("completion=%#v", completion)
	}
	output, err := store.Get(context.Background(), scope, completion.OutputIdentity(), time.UnixMilli(222))
	if err != nil {
		t.Fatal(err)
	}
	before, err := ParseStoredVerificationResultArtifact(context.Background(), store, time.UnixMilli(222), output, generationArtifact, inputArtifact, contextArtifact)
	if err != nil {
		t.Fatal(err)
	}
	evaluator, err := NewCustomCheckEvaluator(store, catalog, ledger, authorizer, fixedClock{at: wall}, sanitizer)
	if err != nil {
		t.Fatal(err)
	}
	if gate != nil {
		evaluator = evaluator.WithAnswerRetry(gate)
	}
	outcomes, err := evaluator.Evaluate(context.Background(), run, scope, 1000, output, generationArtifact, inputArtifact, contextArtifact, checks)
	if err != nil {
		t.Fatal(err)
	}
	after, err := ParseStoredVerificationResultArtifact(context.Background(), store, time.UnixMilli(223), output, generationArtifact, inputArtifact, contextArtifact)
	if err != nil || after.Identity() != before.Identity() {
		t.Fatalf("the verification did not stand: %v", err)
	}
	events, err := ledger.Read(context.Background(), scope, 0, 60)
	if err != nil {
		t.Fatal(err)
	}
	return after, dispatcher, events, outcomes
}

// handlerCustomChecks are a check of a modified file and a removed one, and
// a check of an image only.
func handlerCustomChecks() []review.CustomCheckInput {
	return []review.CustomCheckInput{
		{Name: "main-package", Text: "Every file is in package main.", Sources: []review.CustomCheckSource{
			{Path: "src/main.go", Change: review.CustomCheckModified, Content: "package main\n", Base: "package lib\n"},
			{Path: "src/old.go", Change: review.CustomCheckRemoved, Content: "package lib\n"},
		}},
		{Name: "no-text", Text: "Images are small.", Sources: []review.CustomCheckSource{{Path: "logo.png", Change: review.CustomCheckAdded, Content: "\x00PNG"}}},
	}
}

// A custom checks request is a request of its own on the verification's
// route, with its own selection, claim, completion and settlement; its
// answer never changes the verification. It says how each file changed, and
// evidence in a removed file is marked removed. A refused, unanswered or
// invalid request leaves its checks could not evaluate, with why.
func TestCustomChecksAnswers(t *testing.T) {
	failed, err := gateway.NewFailedRouteDispatchResult(gateway.RouteFailurePolicyDenied, gateway.RouteReplayNotDispatched, provider.NewUnknownRouteTokenUsage(), 0)
	if err != nil {
		t.Fatal(err)
	}
	noText := review.CustomCheckOutcome{Name: "no-text", Status: review.CustomCheckCouldNotEvaluate, Reason: review.CustomCheckNoText}
	for _, test := range []struct {
		name   string
		answer gateway.RouteDispatchResult
		want   review.CustomCheckOutcome
	}{
		{"failed", providerDocumentResult(t, `{"schema_version":1,"checks":[{"name":"main-package","status":"fail","reason":"It is not.","evidence":[{"source_id":"s1","start_line":1,"end_line":1}]}]}`),
			review.CustomCheckOutcome{Name: "main-package", Status: review.CustomCheckFailed, Reason: "It is not.", Evidence: []review.CustomCheckEvidence{{Path: "src/main.go", StartLine: 1, EndLine: 1}}}},
		{"failed in a removed file", providerDocumentResult(t, `{"schema_version":1,"checks":[{"name":"main-package","status":"fail","reason":"It was not.","evidence":[{"source_id":"s2","start_line":1,"end_line":1}]}]}`),
			review.CustomCheckOutcome{Name: "main-package", Status: review.CustomCheckFailed, Reason: "It was not.", Evidence: []review.CustomCheckEvidence{{Path: "src/old.go", StartLine: 1, EndLine: 1, Removed: true}}}},
		{"not valid", providerDocumentResult(t, `{"schema_version":1,"verdicts":[]}`),
			review.CustomCheckOutcome{Name: "main-package", Status: review.CustomCheckCouldNotEvaluate, Reason: review.CustomCheckInvalidAnswer}},
		{"no answer", failed, review.CustomCheckOutcome{Name: "main-package", Status: review.CustomCheckCouldNotEvaluate, Reason: review.CustomCheckNoAnswer}},
	} {
		t.Run(test.name, func(t *testing.T) {
			authorizer := &customChecksAuthorizer{}
			result, dispatcher, events, outcomes := evaluateAfterVerification(t, authorizer, test.answer, handlerCustomChecks())
			if authorizer.calls != 1 || len(dispatcher.payloads) != 2 || len(events) != 12 || events[8].Kind() != audit.EventRouteSelected || events[11].Kind() != audit.EventRouteCostReconciled {
				t.Fatalf("authorizer calls %d, dispatches %d, events %d", authorizer.calls, len(dispatcher.payloads), len(events))
			}
			sent, err := provider.NewRequest(provider.CapabilityReviewV1, "application/json", dispatcher.payloads[1])
			if err != nil {
				t.Fatal(err)
			}
			inner, err := review.SanitizedVerificationPayload(sent, result.VerificationContext().ReviewScopeIdentity())
			if err != nil || !bytes.Contains(inner, []byte(`"task":"custom_checks"`)) || bytes.Contains(inner, []byte(`"candidates"`)) || bytes.Contains(inner, []byte("logo.png")) {
				t.Fatalf("the second request is not a custom checks request: %v", err)
			}
			for _, want := range []string{
				`{"source_id":"s1","path":"src/main.go","change":"modified","start_line":1,"end_line":1,"changed_lines":[{"start_line":1,"end_line":1}],"removed_lines":[{"after_line":0,"text":"package lib\n"}],"content":"package main\n"}`,
				`{"source_id":"s2","path":"src/old.go","change":"removed","start_line":1,"end_line":1,"content":"package lib\n"}`,
			} {
				if !bytes.Contains(inner, []byte(want)) {
					t.Fatalf("the request lacks %s:\n%s", want, inner)
				}
			}
			if !reflect.DeepEqual(outcomes, []review.CustomCheckOutcome{test.want, noText}) {
				t.Fatalf("outcomes %+v", outcomes)
			}
		})
	}
}

// Custom checks are evaluated on the run's lease clock: after the wall clock
// steps past the stored verification's retention, as in
// TestCheckAuthoringWritesOnTheRunLeaseClock, the verification is still
// read, and the request is recorded and settled in lease time.
func TestCustomChecksEvaluateOnTheRunLeaseClock(t *testing.T) {
	var stepped atomic.Int64
	t.Cleanup(wallclock.SetElapsedSource(func(at time.Time) time.Duration { return time.Duration(at.UnixNano() - stepped.Load()) }))
	run := controlplane.NewReceiptClock(controlplane.ReviewRunPlan{}, controlplane.TaskLease{}, time.UnixMilli(222))
	step := 400 * 24 * time.Hour
	stepped.Store(int64(step))
	wall := time.UnixMilli(222).Add(step)
	answer := providerDocumentResult(t, `{"schema_version":1,"checks":[{"name":"main-package","status":"pass","reason":"It is.","evidence":[]}]}`)
	_, _, events, outcomes := evaluateOn(t, &customChecksAuthorizer{}, nil, handlerCustomChecks()[:1], wall, run, answer)
	if len(outcomes) != 1 || outcomes[0].Status != review.CustomCheckPassed || len(events) != 12 {
		t.Fatalf("outcomes %+v, events %d", outcomes, len(events))
	}
	for _, event := range events[8:] {
		if event.OccurredAtUnixMilliseconds() != 222 {
			t.Fatalf("%s recorded at %d, not in lease time", event.Kind(), event.OccurredAtUnixMilliseconds())
		}
	}
}

// A refused request is never sent: its checks could not be evaluated.
func TestCustomChecksRefusedAreNotSent(t *testing.T) {
	authorizer := &customChecksAuthorizer{err: ErrInvalidVerificationAuthority}
	_, dispatcher, events, outcomes := evaluateAfterVerification(t, authorizer, gateway.RouteDispatchResult{}, handlerCustomChecks()[:1])
	if authorizer.calls != 1 || len(dispatcher.payloads) != 1 || len(events) != 8 {
		t.Fatalf("authorizer calls %d, dispatches %d, events %d", authorizer.calls, len(dispatcher.payloads), len(events))
	}
	if !reflect.DeepEqual(outcomes, []review.CustomCheckOutcome{{Name: "main-package", Status: review.CustomCheckCouldNotEvaluate, Reason: review.CustomCheckRefused}}) {
		t.Fatalf("outcomes %+v", outcomes)
	}
}

// A custom checks request whose answer is not usable is sent once more
// under its own claimed and settled authorization, when the gate allows its
// reservation, and the retry's answer decides; a second answer that is not
// usable leaves its checks could not evaluate, with nothing sent a third
// time.
func TestCustomChecksRetryAnAnswerThatIsNotUsable(t *testing.T) {
	passed := providerDocumentResult(t, `{"schema_version":1,"checks":[{"name":"main-package","status":"pass","reason":"It is.","evidence":[]}]}`)
	invalid := providerDocumentResult(t, `{"schema_version":1,"verdicts":[]}`)
	for _, test := range []struct {
		name    string
		allow   bool
		answers []gateway.RouteDispatchResult
		sent    int
		want    review.CustomCheckOutcome
	}{
		{"retried", true, []gateway.RouteDispatchResult{invalid, passed}, 2, review.CustomCheckOutcome{Name: "main-package", Status: review.CustomCheckPassed, Reason: "It is."}},
		{"output exhausted", true, []gateway.RouteDispatchResult{exhaustedAnswer(t), passed}, 2, review.CustomCheckOutcome{Name: "main-package", Status: review.CustomCheckPassed, Reason: "It is."}},
		{"sent once more only", true, []gateway.RouteDispatchResult{invalid, invalid, passed}, 2, review.CustomCheckOutcome{Name: "main-package", Status: review.CustomCheckCouldNotEvaluate, Reason: review.CustomCheckInvalidAnswer}},
		{"spend refused", false, []gateway.RouteDispatchResult{invalid, passed}, 1, review.CustomCheckOutcome{Name: "main-package", Status: review.CustomCheckCouldNotEvaluate, Reason: review.CustomCheckInvalidAnswer}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var reserved []uint64
			_, dispatcher, events, outcomes := evaluateWithAnswerRetry(t, &customChecksAuthorizer{}, countingGate(&reserved, test.allow), handlerCustomChecks()[:1], test.answers...)
			if len(dispatcher.payloads) != 1+test.sent || len(reserved) != 1 {
				t.Fatalf("custom checks requests sent %d, gate asked %d times", len(dispatcher.payloads)-1, len(reserved))
			}
			claims := 0
			for _, event := range events {
				if event.Kind() == audit.EventRouteAttemptClaimed {
					claims++
				}
			}
			// The generation and the verification claimed one attempt each.
			if claims != 2+test.sent {
				t.Fatalf("claims %d, want %d", claims, 2+test.sent)
			}
			if !reflect.DeepEqual(outcomes, []review.CustomCheckOutcome{test.want}) {
				t.Fatalf("outcomes %+v", outcomes)
			}
		})
	}
}
