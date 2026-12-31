package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/georgejieh/da-yu/internal/provider"
	"github.com/georgejieh/da-yu/internal/review"
	"github.com/georgejieh/da-yu/internal/wallclock"
	"github.com/georgejieh/da-yu/localreview"
	"github.com/georgejieh/da-yu/spending"
)

// Spending limits for `yu local-git model-review`. Before each review
// run starts, and before any credential is read for model dispatch, the
// limits of the API keys the routes use are compared with the local usage
// ledger: a key at or over its limit refuses the run, and one that this run's
// worst case could take past its limit only warns. After a run that sent at
// least one request, one ledger entry is appended and any alert percentage it
// crossed is printed. Every message goes to standard error, so JSON and SARIF
// output stay one document, and every message carries spending.Note. The
// ledger and limits are best effort; the provider's own limit is the
// guarantee.

// Tests replace the clock and the credential lookup; production reads the
// system clock and each provider key from the environment, then the
// credential store (providerCredentialLookup).
var (
	spendingNow                 = func() time.Time { return wallclock.Now() }
	localReviewCredentialLookup = providerCredentialLookup
)

// spendingRecordTimeout bounds the ledger append after a run, which uses its
// own context so a canceled review still records requests it already sent.
const spendingRecordTimeout = 15 * time.Second

// reviewSpending is the spending state of one review invocation.
type reviewSpending struct {
	store  *spending.Store
	scopes []spending.Scope
	models []string
	// planModels are the models of the ChatGPT plan routes.
	planModels []string
	policy     string
	// worst is the most one review run may cost: the per-request bound for
	// each of its two requests, or an investigation policy's run budget.
	worst uint64
	// checks is the most the invocation's model-written check requests may
	// cost: the per-request bound for each of at most
	// review.MaxAuthoredChecks, once for the invocation, a review set
	// included; zero without --model-checks.
	checks uint64
	// customChecks is the most the custom check requests may cost: the
	// per-request bound for each request the review config's checks may
	// need, once for the invocation; zero without checks.
	customChecks uint64
	// recheck is the most the recheck of a review since your last review of
	// the branch may cost: the per-request bound of its one request; zero for
	// any other review.
	recheck uint64
	// runs is how many review runs the invocation may start: 1, or for a
	// specialist review set the general review plus every specialist it may
	// select. The first check warns for all of them.
	runs   int
	text   bool
	stderr io.Writer
	// shown records keys whose status was already printed this invocation.
	shown map[spending.Scope]bool
	// mu serializes checks, ledger appends and messages: specialist members
	// may run concurrently.
	mu sync.Mutex
	// warned is set once the invocation's worst case was checked.
	warned bool
	// retried is what the answer retries allowed so far reserve.
	retried uint64
	// strict is set for a codebase review: no run starts, and no answer
	// retry is sent, when a limited key's recorded spend plus strictHeld and
	// its own reservation could reach the limit, or a limit cannot be read.
	// held is this review's part of strictHeld: what its runs and answer
	// retries in flight reserve, and the spend that could not be recorded,
	// which stays held until the review ends. unrecorded is that spend, and
	// notRecorded is set once an entry could not be recorded.
	strict      bool
	held        uint64
	unrecorded  uint64
	notRecorded bool
	// turn words the lines for a discussion turn instead of a review.
	turn bool
}

// strictHeld is what the strict reviews and summaries at work in this process
// hold of each key, so that together they keep to its limit. strictMu guards
// it, and is taken after a reviewSpending's mu.
var (
	strictMu   sync.Mutex
	strictHeld = map[strictKey]uint64{}
)

// strictKey is a key of the usage ledger in folder.
type strictKey struct {
	folder string
	scope  spending.Scope
}

// addHeld adds amount to what s holds. The caller holds s.mu and strictMu.
func (s *reviewSpending) addHeld(amount uint64) {
	s.held = spending.Sum(s.held, amount)
	for _, scope := range s.scopes {
		key := strictKey{s.store.Directory(), scope}
		strictHeld[key] = spending.Sum(strictHeld[key], amount)
	}
}

// turnWords words a spending line about a review for a discussion turn.
var turnWords = strings.NewReplacer("this review", "this discussion turn", "This review", "This discussion turn", "The review runs", "The turn runs")

// invocationRuns is how many review runs an invocation may start.
func invocationRuns(options localModelReviewOptions) int {
	switch request := options.specialists; request.mode {
	case specialistModeExplicit:
		return 1 + len(request.explicit)
	case specialistModeAuto:
		return 1 + request.max
	}
	return 1
}

// newReviewSpending returns nil when no remote route uses an API key or a
// ChatGPT plan: the Ollama sign-in route sends no key, and a model server on
// this machine costs nothing per request, so there is nothing to record.
// Plan routes count against no limit; their runs get plan entries.
func newReviewSpending(inputs localModelReviewInputs, options localModelReviewOptions, stderr io.Writer) *reviewSpending {
	providers := map[string]string{}
	zones := map[string]provider.ProviderZone{}
	var models, planModels []string
	for _, candidate := range inputs.inventory.Candidates() {
		route := candidate.ResolvedRecord().RouteRegistryRecord().RouteCandidateDeclaration().RouteCapabilityDeclaration().RouteReference()
		providers[route.AdapterID()] = route.ProviderID()
		zones[route.AdapterID()] = route.Zone()
		if route.Zone() == provider.ProviderZoneSubscriptionOAuth {
			if !slices.Contains(planModels, route.ModelID()) {
				planModels = append(planModels, route.ModelID())
			}
		} else if !slices.Contains(models, route.ModelID()) {
			models = append(models, route.ModelID())
		}
	}
	var scopes []spending.Scope
	for _, connection := range inputs.policy.Connections() {
		zone, routed := zones[connection.AdapterID()]
		if !routed || !spending.ChargesKey(zone, connection.CredentialEnvironment() != "") {
			continue
		}
		scope, err := spending.NewScope(providers[connection.AdapterID()], connection.CredentialEnvironment())
		if err != nil || slices.Contains(scopes, scope) {
			continue
		}
		scopes = append(scopes, scope)
	}
	if len(scopes) == 0 && len(planModels) == 0 {
		return nil
	}
	bound := inputs.policy.Budget().MaxCostMicroUSD()
	worst, checks := spending.Times(bound, 2), uint64(0)
	if options.investigation != "" {
		worst = inputs.investigationPolicy.MaxCostMicroUSD()
	} else if options.modelChecks {
		checks = spending.Times(bound, review.MaxAuthoredChecks)
	}
	recheck := uint64(0)
	if inputs.sinceLast && options.investigation == "" {
		recheck = bound
	}
	customChecks := uint64(0)
	if len(inputs.customChecks) > 0 && answersCustomChecks(options) {
		customChecks = spending.Times(bound, customCheckRequests(len(inputs.customChecks)))
	}
	s := &reviewSpending{scopes: scopes, models: models, planModels: planModels, policy: inputs.policy.Identity(), worst: worst, checks: checks, customChecks: customChecks, recheck: recheck, runs: invocationRuns(options), text: options.format == "text", stderr: stderr, shown: map[spending.Scope]bool{}}
	dir, err := spending.DefaultDirectory(os.Getenv)
	if err == nil {
		s.store, err = spending.NewStore(dir)
	}
	if err != nil {
		s.say("Spending is not tracked: the usage folder could not be found (set HOME or XDG_STATE_HOME); your provider's own limit still applies.")
	}
	return s
}

// say prints spending lines followed by the note.
func (s *reviewSpending) say(lines ...string) {
	for _, line := range lines {
		if s.turn {
			line = turnWords.Replace(line)
		}
		fmt.Fprintln(s.stderr, line)
	}
	fmt.Fprintln(s.stderr, spending.Note)
}

// refuse checks every limited key before a run. It reports true when a key is
// at or over its limit; the caller then returns the refusal result without
// opening a session, reading a credential or sending a request. The first
// check of an invocation also warns when its worst case, every run it may
// start, could pass a limit; later checks of a review set only refuse. In
// strict mode reserve checks instead.
func (s *reviewSpending) refuse() bool {
	if s == nil || s.store == nil || s.strict {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	worst := uint64(0)
	if !s.warned {
		worst, s.warned = s.invocationWorst(), true
	}
	now := spendingNow()
	refused := false
	var lines []string
	for _, scope := range s.scopes {
		limit, found, err := s.store.Limit(scope)
		if err == nil && !found {
			continue
		}
		var status spending.Status
		if err == nil {
			status, err = s.store.CurrentStatus(limit, now)
		}
		if err != nil {
			lines = append(lines, fmt.Sprintf("Spending limit not checked for %s: %v. The review runs; your provider's own limit still applies.", scope.CredentialEnvironment, err))
			continue
		}
		switch {
		case status.Reached():
			refused = true
			lines = append(lines, status.ReachedLine())
		case status.WouldCross(worst):
			lines = append(lines, status.WarningLine(worst))
			if s.runs > 1 {
				lines = append(lines, fmt.Sprintf("That counts every review this command may run: the general review and up to %d specialist review%s, each up to %s.", s.runs-1, map[bool]string{true: "", false: "s"}[s.runs == 2], spending.FormatUSD(s.worst)))
			}
			if s.checks > 0 {
				lines = append(lines, fmt.Sprintf("That counts up to %d model-written check requests too, up to %s together.", review.MaxAuthoredChecks, spending.FormatUSD(s.checks)))
			}
			if s.customChecks > 0 {
				lines = append(lines, fmt.Sprintf("That counts the custom check requests too, up to %s.", spending.FormatUSD(s.customChecks)))
			}
			if s.recheck > 0 {
				lines = append(lines, fmt.Sprintf("That counts the checker's second look at earlier findings too, up to %s.", spending.FormatUSD(s.recheck)))
			}
		}
	}
	if len(lines) != 0 {
		s.say(lines...)
	}
	return refused
}

// allowAnswerRetry reports whether a request whose answer was not usable may
// be sent once more, reserving reserved. With limits it is allowed only when
// the recorded spend plus the invocation's worst case, every answer retry
// already allowed and this one could not reach any limit, so a retry never
// takes a key past its limit; a limit that cannot be read refuses it. Without
// limits, or without a usage folder, it is allowed.
func (s *reviewSpending) allowAnswerRetry(reserved uint64) bool {
	if s == nil || s.store == nil {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.strict {
		return s.hold(reserved) == nil
	}
	worst := s.invocationWorst()
	for _, add := range []uint64{s.retried, reserved} {
		worst = min(worst, ^uint64(0)-add) + add
	}
	now := spendingNow()
	for _, scope := range s.scopes {
		limit, found, err := s.store.Limit(scope)
		if err == nil && !found {
			continue
		}
		var status spending.Status
		if err == nil {
			status, err = s.store.CurrentStatus(limit, now)
		}
		if err != nil || status.Reached() || status.WouldCross(worst) {
			return false
		}
	}
	s.retried = min(s.retried, ^uint64(0)-reserved) + reserved
	return true
}

// reserve holds amount, the reservation of a codebase review run, before
// the run starts, or returns the lines that say why not, holding nothing: a
// limited key's recorded spend plus what this process holds of it and amount
// could reach its limit, or a limit that is set cannot be read. Without a usage folder no
// limit can be set.
func (s *reviewSpending) reserve(amount uint64) []string {
	if s == nil || s.store == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hold(amount)
}

// hold adds amount to what strict mode holds, or returns why a limited key
// refuses it. The caller holds s.mu.
func (s *reviewSpending) hold(amount uint64) []string {
	strictMu.Lock()
	defer strictMu.Unlock()
	now := spendingNow()
	var lines []string
	for _, scope := range s.scopes {
		limit, found, err := s.store.Limit(scope)
		if err == nil && !found {
			continue
		}
		var status spending.Status
		if err == nil {
			status, err = s.store.CurrentStatus(limit, now)
		}
		switch {
		case err != nil:
			lines = append(lines, fmt.Sprintf("Spending limit not read for %s: %v. This review was not started and nothing was sent; run yu usage to check the limit.", scope.CredentialEnvironment, err))
		case status.Reached():
			lines = append(lines, status.ReachedLine())
		default:
			others := strictHeld[strictKey{s.store.Directory(), scope}] - s.held
			held := spending.Sum(others, s.held, amount)
			if !status.WouldCross(held) {
				continue
			}
			lines = append(lines, status.WouldReachLine(held))
			if others > 0 {
				lines = append(lines, fmt.Sprintf("That counts up to %s of the codebase review or summary running beside it.", spending.FormatUSD(others)))
			}
		}
	}
	if lines == nil {
		s.addHeld(amount)
	}
	return lines
}

// unrecordedSpend returns the spend strict mode could not record in the
// usage ledger, and whether any entry could not be recorded.
func (s *reviewSpending) unrecordedSpend() (uint64, bool) {
	if s == nil {
		return 0, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.unrecorded, s.notRecorded
}

// release gives back amount that reserve or a strict answer retry held,
// once the run's spend is in the ledger.
func (s *reviewSpending) release(amount uint64) {
	if s == nil || s.store == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	strictMu.Lock()
	defer strictMu.Unlock()
	amount = min(amount, s.held)
	s.held -= amount
	for _, scope := range s.scopes {
		key := strictKey{s.store.Directory(), scope}
		if strictHeld[key] -= min(amount, strictHeld[key]); strictHeld[key] == 0 {
			delete(strictHeld, key)
		}
	}
}

// releaseAll gives back what a strict review still holds when it ends.
func (s *reviewSpending) releaseAll() { s.release(^uint64(0)) }

// invocationWorst is the most the invocation may cost: every review run it
// may start, its model-written check requests, its custom check requests and
// its recheck, saturating.
func (s *reviewSpending) invocationWorst() uint64 {
	worst := spending.Times(s.worst, s.runs)
	for _, add := range []uint64{s.checks, s.customChecks, s.recheck} {
		worst = min(worst, ^uint64(0)-add) + add
	}
	return worst
}

// limitReached reports whether a limited key is at or over its limit, or its
// limit cannot be read. Model-written and custom check requests are then not
// sent, as a run is not started.
func (s *reviewSpending) limitReached() bool {
	if s == nil || s.store == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := spendingNow()
	for _, scope := range s.scopes {
		limit, found, err := s.store.Limit(scope)
		if err == nil && !found {
			continue
		}
		var status spending.Status
		if err == nil {
			status, err = s.store.CurrentStatus(limit, now)
		}
		if err != nil || status.Reached() {
			return true
		}
	}
	return false
}

// recordSince appends the ledger entry of the requests a run sent after its
// spend was before, such as its model-written check requests, as one more
// entry of the run: their settled cost when every request of the run had a
// known one, otherwise their upper bound.
func (s *reviewSpending) recordSince(runID string, before, after localreview.SpendObservation) {
	if after.RequestsSent <= before.RequestsSent {
		return
	}
	sent := localreview.SpendObservation{RequestsSent: after.RequestsSent - before.RequestsSent, UpperBoundMicroUSD: after.UpperBoundMicroUSD - min(before.UpperBoundMicroUSD, after.UpperBoundMicroUSD), AllKnown: after.AllKnown}
	s.recordCost(runID, sent, sent.UpperBoundMicroUSD, sent.AllKnown)
}

// record appends the ledger entry of one run that sent at least one request:
// the settled cost when the result's usage is known, otherwise the observed
// upper bound, in which every request of unknown usage counts at its
// reservation. It then prints any alert percentage the run crossed.
func (s *reviewSpending) record(runID string, result localreview.Result, observed localreview.SpendObservation) {
	if s == nil || s.store == nil {
		return
	}
	cost, known := runCost(result, observed)
	s.recordCost(runID, observed, cost, known)
}

// runCost is what a run cost: the settled cost when the result's usage is
// known, otherwise the observed upper bound.
func runCost(result localreview.Result, observed localreview.SpendObservation) (uint64, bool) {
	if report, err := result.Report(); err == nil && report.UsageKnown {
		return report.ActualCostMicroUSD, true
	}
	return observed.UpperBoundMicroUSD, false
}

// recordCost appends the ledger entries of a run: a plan entry for the
// requests it sent through ChatGPT plan routes, and an entry for the requests
// it sent through keyed routes with cost cost, known when the provider
// reported every request's usage. A run that used both writes both, so that
// key totals count only key spend and plan totals only plan tokens. It then
// prints any alert percentage the keyed entry crossed.
func (s *reviewSpending) recordCost(runID string, observed localreview.SpendObservation, cost uint64, known bool) {
	if s == nil || s.store == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := spendingNow()
	s.recordPlan(runID, observed.Plan, now)
	if observed.RequestsSent == 0 || len(s.scopes) == 0 {
		return
	}
	entry := spending.Entry{RecordedAt: now, ReviewRunID: runID, RuntimePolicyIdentity: s.policy, Scopes: s.scopes, Models: s.models, RequestsSent: min(observed.RequestsSent, spending.MaxRequestsSent), UsageKnown: known, CostMicroUSD: min(cost, spending.MaxEntryCostMicroUSD)}
	// Read each limited key's spend before the append, to see what it crossed.
	before := map[spending.Scope]spending.Status{}
	for _, scope := range s.scopes {
		if limit, found, err := s.store.Limit(scope); err == nil && found {
			if status, err := s.store.CurrentStatus(limit, now); err == nil {
				before[scope] = status
			}
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), spendingRecordTimeout)
	defer cancel()
	if err := s.store.Append(ctx, entry); err != nil {
		if s.strict {
			// The spend stays held, so the limit checks of later runs count it.
			strictMu.Lock()
			s.addHeld(entry.CostMicroUSD)
			strictMu.Unlock()
			s.unrecorded, s.notRecorded = spending.Sum(s.unrecorded, entry.CostMicroUSD), true
			s.say(fmt.Sprintf("This review's spend (up to %s) was not recorded in the usage ledger: %v. It stays held against your spending limits for the rest of this review.", spending.FormatUSD(entry.CostMicroUSD), err))
			return
		}
		s.say(fmt.Sprintf("This review's spend (up to %s) was not recorded in the usage ledger: %v. Spending limits do not count it; your provider's own limit still applies.", spending.FormatUSD(entry.CostMicroUSD), err))
		return
	}
	var lines []string
	for _, scope := range s.scopes {
		status, ok := before[scope]
		if !ok {
			continue
		}
		previous := status.Spend.MicroUSD
		status.Spend.MicroUSD = previous + entry.CostMicroUSD
		if status.Spend.MicroUSD < previous {
			status.Spend.MicroUSD = ^uint64(0)
		}
		status.Spend.Entries++
		if _, crossed := spending.CrossedAlert(status.Limit, previous, status.Spend.MicroUSD); crossed {
			lines = append(lines, status.AlertLine())
		}
	}
	if len(lines) != 0 {
		s.say(lines...)
	}
}

// recordPlan appends the plan entry of a run that sent plan's requests. The
// caller holds s.mu.
func (s *reviewSpending) recordPlan(runID string, plan localreview.PlanObservation, now time.Time) {
	if plan.RequestsSent == 0 || len(s.planModels) == 0 {
		return
	}
	entry := spending.Entry{RecordedAt: now, ReviewRunID: runID, RuntimePolicyIdentity: s.policy, Models: s.planModels, RequestsSent: min(plan.RequestsSent, spending.MaxRequestsSent), UsageKnown: plan.UsageKnown, Plan: true, InputTokens: plan.InputTokens, OutputTokens: plan.OutputTokens, ReasoningTokens: min(plan.ReasoningTokens, plan.OutputTokens)}
	ctx, cancel := context.WithTimeout(context.Background(), spendingRecordTimeout)
	defer cancel()
	if err := s.store.Append(ctx, entry); err != nil {
		line := fmt.Sprintf("This review's ChatGPT plan usage was not recorded in the usage ledger: %v.", err)
		if s.turn {
			line = turnWords.Replace(line)
		}
		fmt.Fprintln(s.stderr, line)
	}
}

// finish prints, for text output, each limited key's state once at the end of
// the invocation, as `yu usage` and `yu init` show it.
func (s *reviewSpending) finish() {
	if s == nil || s.store == nil || !s.text {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := spendingNow()
	var lines []string
	for _, scope := range s.scopes {
		if s.shown[scope] {
			continue
		}
		limit, found, err := s.store.Limit(scope)
		if err != nil || !found {
			continue
		}
		status, err := s.store.CurrentStatus(limit, now)
		if err != nil {
			continue
		}
		s.shown[scope] = true
		lines = append(lines, "Spending: "+status.Summary()+".")
	}
	if len(lines) != 0 {
		s.say(lines...)
	}
}

// batchWithinLimits reports whether runs more review runs could start at once
// without any limited key's recorded spend plus their worst case reaching its
// limit. Specialist members run concurrently only then, so concurrency never
// defeats the one-by-one limit check. Without a usage folder no limit is
// enforced, so nothing is defeated.
func (s *reviewSpending) batchWithinLimits(runs int) bool {
	if s == nil || s.store == nil {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := spendingNow()
	for _, scope := range s.scopes {
		limit, found, err := s.store.Limit(scope)
		if err == nil && !found {
			continue
		}
		if err != nil {
			return false
		}
		status, err := s.store.CurrentStatus(limit, now)
		if err != nil || status.Reached() || status.WouldCross(spending.Times(s.worst, runs)) {
			return false
		}
	}
	return true
}
