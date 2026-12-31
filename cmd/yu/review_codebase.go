package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/georgejieh/da-yu/agentprofile"
	"github.com/georgejieh/da-yu/codebaseplan"
	"github.com/georgejieh/da-yu/diagnostics"
	targethandler "github.com/georgejieh/da-yu/handlers/target"
	"github.com/georgejieh/da-yu/internal/evidence"
	"github.com/georgejieh/da-yu/internal/filelock"
	"github.com/georgejieh/da-yu/internal/gateway"
	"github.com/georgejieh/da-yu/internal/review"
	"github.com/georgejieh/da-yu/internal/reviewapp"
	"github.com/georgejieh/da-yu/internal/wallclock"
	"github.com/georgejieh/da-yu/localreview"
	"github.com/georgejieh/da-yu/repoindex"
	"github.com/georgejieh/da-yu/spending"
)

// checkCodebaseReviewFlags refuses --path, --max-cost, --max-units,
// --no-reuse and --fresh without --codebase, and --codebase with a flag a
// codebase review cannot honor. It reads --max-cost and --max-units.
func checkCodebaseReviewFlags(options *latestReviewOptions, seen map[string]bool, stderr io.Writer) (int, bool) {
	if !options.codebase {
		if seen["path"] {
			fmt.Fprintln(stderr, "yu review: --path names the folder of a codebase review; give it with --codebase.")
			return 2, true
		}
		for _, name := range []string{"max-cost", "max-units"} {
			if seen[name] {
				fmt.Fprintf(stderr, "yu review: --%s limits a codebase review; give it with --codebase.\n", name)
				return 2, true
			}
		}
		for _, name := range []string{"no-reuse", "fresh"} {
			if seen[name] {
				fmt.Fprintf(stderr, "yu review: --%s applies to a codebase review; give it with --codebase.\n", name)
				return 2, true
			}
		}
		return 0, false
	}
	if seen["max-cost"] {
		micro, err := spending.ParseUSD(options.maxCost)
		if err != nil || micro > spending.MaxLimitMicroUSD {
			fmt.Fprintf(stderr, "yu review: --max-cost: give the most the review may spend in US dollars, at most %s, with at most two decimals, such as 2 or 0.50.\n", spending.FormatUSD(spending.MaxLimitMicroUSD))
			return 2, true
		}
		options.maxCostMicroUSD, options.maxCostSet = micro, true
	}
	if seen["max-units"] {
		units, err := strconv.Atoi(options.maxUnits)
		if err != nil || units < 1 || units > codebaseplan.MaxUnitsBound {
			fmt.Fprintf(stderr, "yu review: --max-units must be a whole number from 1 to %d.\n", codebaseplan.MaxUnitsBound)
			return 2, true
		}
		options.units = units
	}
	for _, name := range []string{"branch", "since-last", "last-commit", "base", "head", "uncommitted", "staged"} {
		if seen[name] {
			fmt.Fprintf(stderr, "yu review: --codebase reviews the code at HEAD, not a change, so it cannot be combined with --%s.\n", name)
			return 2, true
		}
	}
	if seen["model-checks"] {
		fmt.Fprintln(stderr, "yu review: --codebase asks the checker for no tests, so it cannot be combined with --model-checks.")
		return 2, true
	}
	if len(options.issues) > 0 {
		fmt.Fprintln(stderr, "yu review: --codebase reads no linked issue, so it cannot be combined with --issue.")
		return 2, true
	}
	return 0, false
}

// runCodebaseReview is `yu review --codebase [--path DIR]`: the code at
// HEAD, under DIR when given, reviewed as existing code unit by unit. It
// prepares the review, starts it only with consent and writes one report of
// every unit, or a brief of it.
func runCodebaseReview(ctx context.Context, w *initWizard, repo repositorySetup, options latestReviewOptions, stdout, stderr io.Writer) int {
	w.say("%s", w.style.paint(initToneHeading, "Da Yu · review the codebase"))
	// A brief is written from the review in place of its report.
	briefed := options.format == "brief"
	if briefed {
		options.format = "json"
	}
	p, code := prepareCodebaseReview(ctx, w, w, repo, options, stdout, stderr)
	defer p.close()
	if code != 0 {
		return code
	}
	if !p.consent() {
		return 2
	}
	if code := p.run(); code != 0 {
		return code
	}
	if briefed {
		briefing, done := keepingContext(p.ctx, reviewKeepTimeout)
		defer done()
		kept := p.result.record()
		kept.Note, kept.Branch = p.options.note, p.record.Branch
		var ignored int
		kept.Findings, ignored = withoutIgnored(kept.Findings)
		if err := writeBrief(briefing, w.checkout, repo, *kept, p.options.strictness, ignored, false, p.stdout, p.stderr); err != nil {
			return commandFail(p.stderr, 1, "review", "the brief could not be written.")
		}
		return p.result.exitCode(p.parsed.exitPolicy)
	}
	return writeCodebaseReview(p.parsed.format, p.parsed.exitPolicy, p.render, p.result, p.stdout, p.stderr)
}

// codebaseReviewRun is a codebase review that prepareCodebaseReview planned
// and estimated, before and after it runs.
type codebaseReviewRun struct {
	ctx context.Context
	w   *initWizard
	// figures prints what the review covers and costs, and why it was
	// refused.
	figures        *initWizard
	repo           repositorySetup
	options        latestReviewOptions
	stdout, stderr io.Writer
	closers        []func()
	// problem is why the review was refused.
	problem string

	source     localCheckoutSource
	config     reviewConfigUse
	parsed     localModelReviewOptions
	repository evidence.RepositoryIdentity
	inputs     localModelReviewInputs
	members    []review.ContextSpecialist
	labels     []string
	input      io.Reader
	checks     bool

	sizingDigest, configDigest, runPath string
	// unfinished says the review continues a stopped one, whose runs are
	// spend and cost prior, exactly when known.
	unfinished bool
	spend      codebaseSpendRecord
	prior      uint64
	known      bool

	plan     codebaseplan.Plan
	estimate localreview.CodebaseEstimate
	costCap  *spending.Cap
	capGiven bool

	// What run leaves: the result, how to render it, its record in the
	// review history and the record's ID, empty when it could not be kept.
	result   *codebaseReview
	render   localreview.RenderOptions
	record   *reviewapp.Review
	recordID string
}

// close releases what the review holds, the setup's lock among it.
func (p *codebaseReviewRun) close() {
	for _, release := range slices.Backward(p.closers) {
		release()
	}
	p.closers = nil
}

func (p *codebaseReviewRun) refuse(code int, text string) int {
	p.problem = text
	p.figures.say("  %s %s", p.figures.bad, text)
	return code
}

// prepareCodebaseReview plans and estimates a review of the code at HEAD,
// and sends nothing. It builds the index of HEAD, plans the units with it
// and prints on figures what the review covers and costs, or why it is
// refused. A review of the
// commit that stopped is continued, or refused when it cannot be. A code
// other than 0 is a refusal. The setup's codebase-runs.lock is held from
// before the earlier review is read until the caller closes the review,
// which it must do also after a refusal.
func prepareCodebaseReview(ctx context.Context, w, figures *initWizard, repo repositorySetup, options latestReviewOptions, stdout, stderr io.Writer) (*codebaseReviewRun, int) {
	p := &codebaseReviewRun{w: w, figures: figures, repo: repo}
	refuse := func(code int, text string) (*codebaseReviewRun, int) { return p, p.refuse(code, text) }
	dir := "."
	if options.path != "" {
		var ok bool
		if dir, ok = codebaseReviewDirectory(w.checkout, options.path); !ok {
			return refuse(2, fmt.Sprintf("--path %s is not inside this repository. Nothing was sent.", terminalText(options.path, 200)))
		}
	}
	source, err := resolveLocalCheckoutHead(ctx, w.checkout)
	if err != nil {
		return refuse(2, "HEAD names no commit to review in this checkout. Nothing was sent.")
	}
	head, err := evidence.NewRevisionIdentity(evidence.RevisionKindGitCommit, evidence.RevisionAlgorithm(source.algorithm), source.head)
	if err != nil {
		return refuse(2, "HEAD names no commit to review in this checkout. Nothing was sent.")
	}
	config, code := loadReviewConfig(ctx, w, source.head, source.head, options.ignoreConfig)
	if code != 0 {
		return p, code
	}
	if !options.ignoreConfig && config.commit != source.head {
		w.say("  %s is read at %s, not at HEAD: a branch does not steer its own review.", localreview.ReviewConfigPath, config.where)
	}
	if !options.strictnessSet {
		options.strictness = config.strictness
	}
	ctx = withReviewConfig(ctx, config)
	if sayMissingReviewKeys(figures, repo.setup) {
		return p, 3
	}
	command := latestReviewCommand(repo.template, "HEAD", "HEAD", options)
	parsed, repository, _, _, err := parseLocalModelReview(command[3:])
	if err != nil {
		var unknown errUnknownModelReviewProfile
		if errors.As(err, &unknown) {
			return refuse(2, unknown.Error())
		}
		return refuse(2, "These flags cannot be combined with this setup's review (for example a --timeout over 15m). Nothing was sent.")
	}
	if parsed.investigation != "" || parsed.retainedMemory != "" {
		return refuse(2, "This setup's review runs as an investigation or with retained memory, which a codebase review does not support. Nothing was sent.")
	}
	parsed.codebase = true
	members, err := codebaseMembers(parsed)
	if err != nil {
		return refuse(1, "The specialists of this review could not be read. Nothing was sent.")
	}
	learnings, unreadable := enabledLearnings(repository, w.checkout)
	if unreadable != "" {
		w.say("  %s %s", w.wait, unreadable)
	} else {
		ctx = withReviewLearnings(ctx, learnings)
	}
	if progress := startReviewProgress(stderr); progress != nil {
		p.closers = append(p.closers, progress.stop)
		ctx = withReviewProgress(ctx, progress)
		stdout, stderr = stopWriter{progress, stdout}, progressWriter{progress, stderr}
	}
	prepare, cancel := wallclock.WithTimeout(ctx, parsed.timeout)
	p.closers = append(p.closers, cancel)
	inputs, status := prepareLocalModelReview(prepare, &parsed, repository, evidence.RevisionIdentity{}, evidence.RevisionIdentity{}, stderr)
	index, tokensPath, tokens := inputs.index, inputs.tokensPath, inputs.tokens
	p.closers = append(p.closers, index.close, func() { saveTokenRatios(ctx, tokensPath, tokens) })
	switch {
	case ctx.Err() != nil:
		return refuse(3, "The review was stopped before anything was sent.")
	case status != "":
		return refuse(codebaseUnstartedCode(status), "The review could not be prepared. Nothing was sent.")
	case inputs.head != head:
		return refuse(2, "HEAD moved while the review was prepared. Nothing was sent; run the review again.")
	case inputs.index == nil:
		return refuse(1, "The repository's Git objects cannot be read. Nothing was sent.")
	}
	lock, err := filelock.Acquire(filepath.Join(repo.directory, codebaseRunsLockName))
	switch {
	case errors.Is(err, filelock.ErrLocked):
		return refuse(2, "Another codebase review with this setup is running. Nothing was sent. Run this one again when it has ended.")
	case err != nil:
		return refuse(1, fmt.Sprintf("The lock of this setup's codebase reviews could not be taken (%v). Nothing was sent.", err))
	}
	p.closers = append(p.closers, func() { _ = lock.Close() })
	input := reviewChecksInput
	if options.stopOnStdinClose {
		input = nil
	}
	checks := reviewChecksAllowed(ctx, w, repo.directory, options, input)
	planning, stopPlanning := wallclock.WithTimeout(ctx, maxReviewIndexTime)
	p.closers = append(p.closers, stopPlanning)
	inputs.index.prepareTarget(planning)
	labels := make([]string, 0, len(members))
	for _, member := range members {
		labels = append(labels, memberLabel(member))
	}
	// The units are sized alike with and without checks, so a unit without a
	// failing result has the same request in both.
	sizingDigest := codebaseRunConfigDigest(inputs, labels, dir, config.digest, options.note, options.units, false)
	configDigest := codebaseRunConfigDigest(inputs, labels, dir, config.digest, options.note, options.units, checks)
	runPath := codebaseRunFolderPath(repo.directory, source.head, configDigest)
	pruneCodebaseRuns(repo.directory)
	var previous codebaseRunRecord
	spend, prior, known := codebaseSpendRecord{Reservations: []codebaseReservationWire{}, Finished: []codebaseFinishedWire{}}, uint64(0), true
	unfinished := false
	if !options.fresh {
		run, recorded, err := readCodebaseRunFolder(runPath, source.head, configDigest)
		if recorded != nil {
			spend, prior, known = resolveInterrupted(*recorded, codebaseLedger())
		}
		switch {
		case errors.Is(err, errCodebaseRunUnusable) && recorded == nil:
			return refuse(2, notContinued("its run folder cannot be read, so what it spent is not known"))
		case errors.Is(err, errCodebaseRunUnusable):
			return refuse(2, notContinued("its run folder cannot be read ("+codebaseSpentText(prior, known)+")"))
		case err == nil && options.noReuse:
			return refuse(2, "This commit has an unfinished codebase review with this setup, which --no-reuse would send again in full. Nothing was sent. Leave out --no-reuse to continue it, or add --fresh to start over.")
		}
		previous, unfinished = run, err == nil
	}
	if unfinished {
		inputs.budgetTokens = gateway.NewTokenEstimator()
		restoreTokenRatios(inputs.budgetTokens, previous.TokenRatios)
	} else {
		inputs.budgetTokens = codebaseSizingTokens(repo.directory, source.head, sizingDigest, inputs.budgetTokens)
	}
	limits := codebaseplan.DefaultLimits(localreview.TargetUnitBytes(inputs.inventory, inputs.policy, inputs.budgetTokens))
	if options.units > 0 {
		limits.MaxUnits = options.units
	}
	plan, err := codebasePlan(planning, inputs.index, head, dir, config.exclude, limits)
	planned := err == nil || planning.Err() == nil
	var ignore *codebaseplan.IgnoreNotAppliedError
	switch {
	case ctx.Err() != nil:
		return refuse(3, "The review was stopped before anything was sent.")
	case !planned:
		return refuse(3, fmt.Sprintf("Planning the review took longer than %d minutes, the time an index build is given, so it was stopped. Nothing was sent.", int(maxReviewIndexTime.Minutes())))
	case errors.As(err, &ignore):
		return refuse(2, ignore.Error()+" Nothing was sent. Fix or shorten the file and run the review again.")
	case err != nil:
		return refuse(2, "The files of HEAD could not be read. Nothing was sent.")
	}
	if len(plan.Units) == 0 {
		return refuse(2, fmt.Sprintf("%s holds no source file to review at HEAD; tests and generated, vendored and excluded files are left out. Nothing was sent.", terminalText(dir, 200)))
	}
	files, size := codebasePlanSize(plan.Units)
	figures.say("  Reviewing %s at %s as existing code: %d file%s, %d bytes.", terminalText(dir, 200), initShort(source.head), files, initPlural(files), size)
	figures.say("  A review sends the selected source to %s.", repo.setup.destination())
	estimate, err := localreview.EstimateCodebase(plan, members, inputs.customChecks, inputs.inventory, inputs.policy, inputs.budgetTokens)
	if err != nil || len(estimate.Runs) != len(plan.Units)*len(members) {
		return refuse(1, "The cost of the review could not be estimated. Nothing was sent.")
	}
	if unfinished && previous.Plan != plan.Digest {
		return refuse(2, notContinued("its units are no longer the ones this review would send ("+codebaseSpentText(prior, known)+")"))
	}
	// A continued review keeps the cap accepted last unless --max-cost sets
	// another.
	maxCost, capGiven := options.maxCostMicroUSD, options.maxCostSet
	if !capGiven && unfinished {
		maxCost, capGiven = previous.Cap, previous.CapGiven
	}
	costCap := spending.CapFor(estimate.Total, maxCost, capGiven)
	for _, line := range codebaseplan.EstimateLines(plan, spending.EstimateView{Members: localreview.CodebaseMembers(members), Estimate: estimate.Total, Cap: costCap, Given: capGiven, CapFlag: "--max-cost"}) {
		figures.say("  %s", line)
	}
	p.ctx, p.options, p.stdout, p.stderr = ctx, options, stdout, stderr
	p.source, p.config, p.parsed, p.repository, p.inputs, p.members, p.labels, p.input, p.checks = source, config, parsed, repository, inputs, members, labels, input, checks
	p.sizingDigest, p.configDigest, p.runPath = sizingDigest, configDigest, runPath
	p.unfinished, p.spend, p.prior, p.known = unfinished, spend, prior, known
	p.plan, p.estimate, p.costCap, p.capGiven = plan, estimate, costCap, capGiven
	first := estimate.Runs[0].Reservation()
	if !unfinished && !costCap.Allows(first) {
		return refuse(2, capRefusal(costCap, first, 0, 0))
	}
	return p, 0
}

// unitsDone counts the units whose runs all ended in the stopped review.
func (p *codebaseReviewRun) unitsDone() int {
	unitIDs := make([]string, 0, len(p.plan.Units))
	for _, unit := range p.plan.Units {
		unitIDs = append(unitIDs, unit.ID)
	}
	return codebaseUnitsDone(p.spend, unitIDs, p.labels)
}

// consent asks at the terminal whether to start or continue the review, or
// decides without one (startConsent).
func (p *codebaseReviewRun) consent() bool {
	ctx, w, input := p.ctx, p.w, p.input
	free := p.estimate.Total.CostsNothing()
	limit, limited := p.costCap.Limit()
	stopped := fmt.Sprintf("Stopped after %d of %d units (%s).", p.unitsDone(), len(p.plan.Units), codebaseSpentText(p.prior, p.known))
	if p.unfinished && input != nil && costConsentTerminal(input, w.out) {
		question := " Continue?"
		if limited {
			question = " Continue under the cost cap of " + spending.FormatUSD(limit) + "?"
		}
		if !resumeConsent(ctx, w, input, stopped+question) {
			return false
		}
	} else if !startConsent(ctx, w, input, p.options.maxCostSet, free) {
		return false
	} else if p.unfinished {
		why := "it costs nothing"
		if p.options.maxCostSet {
			why = "--max-cost is given"
		}
		w.say("  %s Continuing, as %s.", stopped, why)
	}
	return true
}

// keepSizing keeps the token ratios that sized the units for the next
// review of the commit.
func (p *codebaseReviewRun) keepSizing() {
	if err := keepCodebaseSizing(p.ctx, p.repo.directory, p.source.head, p.sizingDigest, p.inputs.budgetTokens); err != nil {
		p.w.say("  %s The size of this review's units could not be kept, so a later review of this commit may send runs again (%v).", p.w.wait, err)
	}
}

// run sends the review's runs and keeps the findings' keys and one record in
// the review history, also for a review that stopped early (see
// review_codebase_keep.go). With consent for the repository's checks
// (reviewChecksAllowed) it runs them at HEAD before the first unit. A code
// other than 0 is a refusal: nothing was sent and there is no result.
func (p *codebaseReviewRun) run() int {
	ctx, w, stderr, inputs, runPath := p.ctx, p.w, p.stderr, p.inputs, p.runPath
	first := p.estimate.Runs[0].Reservation()
	limit, _ := p.costCap.Limit()
	if !p.unfinished {
		if err := os.RemoveAll(runPath); err != nil {
			return p.refuse(1, fmt.Sprintf("The run folder of an earlier review could not be removed (%v). Nothing was sent.", err))
		}
	}
	folder, err := openCodebaseRunFolder(ctx, runPath, codebaseRunRecord{Head: p.source.head, Config: p.configDigest, Cap: limit, CapGiven: p.capGiven, Plan: p.plan.Digest, TokenRatios: tokenRatioRoutes(inputs.budgetTokens)}, p.spend)
	if err != nil {
		return p.refuse(1, fmt.Sprintf("The review's run folder, which counts what it spends, could not be written (%v). Nothing was sent.", err))
	}
	p.costCap.Settle(0, p.prior, p.known)
	if p.unfinished && !p.costCap.Allows(first) {
		return p.refuse(2, capRefusal(p.costCap, first, p.unitsDone(), len(p.plan.Units)))
	}
	p.keepSizing()
	var checked codebaseChecksRecord
	if p.checks {
		checked = codebaseChecks(ctx, p.parsed.objects, p.plan, p.configDigest, runPath, stderr)
		if ctx.Err() != nil {
			if !folder.recorded() {
				_ = os.RemoveAll(runPath)
			}
			return p.refuse(3, "The review was stopped during the repository's checks. Nothing was sent.")
		}
	}
	w.say("  Running the review. This can take several minutes; press Ctrl-C to stop.")
	// Every run is sized at the ratios the estimate priced, so no request
	// carries more than its reservation counts; what the runs report is
	// learned for later reviews.
	inputs.tokens = inputs.budgetTokens.Pinned(inputs.tokens)
	inputs.spending = newReviewSpending(inputs, p.parsed, stderr)
	if inputs.spending != nil {
		inputs.spending.strict = true
		defer inputs.spending.releaseAll()
	}
	inputs.chatGPT = newPlanReview(inputs, stderr)
	store := newCodebaseUnitStore(p.repo.directory, !p.options.noReuse)
	pool := &codebasePool{options: p.parsed, inputs: inputs, head: p.source.head, costCap: p.costCap, store: store, folder: folder, checks: checked}
	result := runCodebaseUnits(ctx, pool, p.plan, p.members, p.estimate.Runs, w.bad, stderr)
	result.StoredUnreadable, result.RepositoryChecks = store.counts(), checked.Checks
	result.maxUnits, result.checksRun, result.tokenRatios, result.routes = p.options.units, p.checks, tokenRatioRoutes(inputs.budgetTokens), inventoryRoutes(inputs.inventory)
	result.mergeCustomChecks(p.plan, inputs.customChecks, answersCustomChecks(p.parsed))
	result.finish(p.estimate.Total, p.costCap, p.capGiven)
	if result.NotStored > 0 {
		w.say("  %s %s", w.wait, result.notStoredText())
	}
	if err := store.prune(); err != nil {
		w.say("  %s The stored results of earlier runs could not be pruned (%v).", w.wait, err)
	}
	if result.Stop == nil || !folder.recorded() {
		if err := os.RemoveAll(runPath); err != nil {
			w.say("  %s The review's run folder could not be removed (%v).", w.wait, err)
		}
	}
	result.withSummary(inputs.index.summaryOutcome())
	reviewProgressOf(ctx).finish()
	if result.partialCheckout {
		fmt.Fprintln(stderr, partialCheckoutHint)
	}
	inputs.spending.finish()
	p.result, p.render = result, p.parsed.renderOptions()
	keep, kept := keepingContext(ctx, reviewKeepTimeout)
	defer kept()
	p.record, p.recordID, p.render.Keys, p.render.Resembles = keepCodebaseReview(keep, w, p.repo, p.repository, p.options, p.config.strictness, result)
	return 0
}

// notContinued words the refusal of a review whose commit has a stopped one
// that cannot be continued because of why.
func notContinued(why string) string {
	return "This commit has a stopped codebase review with this setup that cannot be continued: " + why + ". Nothing was sent." + startOverHint
}

// startOverHint ends notContinued.
const startOverHint = " Add --fresh to start over."

// keepCodebaseReview gives the findings of r their keys, marks the ones you
// ignored and those that resemble one, keeps r in the review history, cut to
// the record's size bound, then keeps the keys, and returns the record, its
// ID, empty when it was not kept, and the keys and the resembled keys by
// finding identity. It says on w what it could not keep
// and each ignore the review lifted.
func keepCodebaseReview(ctx context.Context, w *initWizard, repo repositorySetup, repository evidence.RepositoryIdentity, options latestReviewOptions, level diagnostics.Strictness, r *codebaseReview) (kept *reviewapp.Review, id string, keys, resembles map[string]string) {
	tracker := newCodebaseTracker(repository, w.checkout, repo.directory)
	defer tracker.close()
	tracker.assignCodebase(ctx, r)
	r.ignore(tracker.keys, tracker.ignored, tracker.resembles)
	kept = r.record()
	kept.Note, kept.Branch, kept.Strictness = options.note, reviewedBranch(ctx, w.checkout, "HEAD"), keptStrictness(level)
	kept.Failure = withoutCheckoutPath(kept.Failure, w.checkout)
	fitCodebaseRecord(kept)
	id, err := recordReviewHistory(ctx, repo.directory, kept)
	switch {
	case err != nil:
		w.say("  %s The review could not be kept in this repository's review history (%v).", w.wait, err)
	case kept.Codebase.FindingsNotKept > 0:
		w.say("  %s The review history keeps the %d top-ranked of the review's %d findings; the rest do not fit a record.", w.wait, len(kept.Findings), len(kept.Findings)+kept.Codebase.FindingsNotKept)
	}
	if err := tracker.save(ctx, id); err != nil {
		w.say("  %s The finding keys could not be kept for later codebase reviews (%v).", w.wait, err)
	}
	r.TrackedDropped = tracker.dropped
	if line := tracker.unusableLine(); line != "" {
		w.say("  %s %s", w.wait, line)
	}
	for _, line := range tracker.lifted {
		w.say("  %s %s", w.wait, line)
	}
	return kept, id, tracker.keys, tracker.resembles
}

// codebaseUnstartedCode is the exit code of a review that could not start
// with status, as a change review's unstarted result has it.
func codebaseUnstartedCode(status string) int {
	switch status {
	case "refused":
		return 4
	case "failed":
		return 1
	}
	return 3
}

// codebaseMembers are the members that review each unit of a codebase
// review, in order: the specialist --profile names alone, or the general
// review and then the specialists of --specialists by profile ID. With auto
// they are the direct-review specialists of the highest catalog priority
// (ties by profile ID), as many as --max-specialists allows: a codebase
// review has no change to select them by.
func codebaseMembers(options localModelReviewOptions) ([]review.ContextSpecialist, error) {
	if !options.specialist.IsZero() {
		return []review.ContextSpecialist{options.specialist}, nil
	}
	var chosen []review.ContextSpecialist
	switch request := options.specialists; request.mode {
	case specialistModeExplicit:
		chosen = slices.Clone(request.explicit)
	case specialistModeAuto:
		catalog, err := agentprofile.DefaultCatalog()
		if err != nil {
			return nil, err
		}
		type ranked struct {
			specialist review.ContextSpecialist
			priority   uint8
		}
		var all []ranked
		for _, id := range review.ContextSpecialistProfileIDs() {
			specialist, err := review.NewContextSpecialist(id)
			if err != nil {
				return nil, err
			}
			profile, _ := catalog.Profile(agentprofile.ProfileID(id))
			all = append(all, ranked{specialist, profile.Priority()})
		}
		// The IDs are sorted, so a stable sort keeps ties in ID order.
		slices.SortStableFunc(all, func(a, b ranked) int { return cmp.Compare(b.priority, a.priority) })
		for _, value := range all[:min(len(all), request.max)] {
			chosen = append(chosen, value.specialist)
		}
	}
	slices.SortFunc(chosen, func(a, b review.ContextSpecialist) int { return strings.Compare(a.ProfileID(), b.ProfileID()) })
	return append([]review.ContextSpecialist{{}}, chosen...), nil
}

// codebasePlanSize counts the files and bytes of units: each path once,
// its ranges' bytes together.
func codebasePlanSize(units []codebaseplan.Unit) (files, size int) {
	paths := map[string]bool{}
	for _, unit := range units {
		size += unit.Bytes
		for _, r := range unit.Ranges {
			paths[r.Path] = true
		}
	}
	return len(paths), size
}

// capContinue leads the cost cap that continues a stopped review in
// capRefusal. Only a review with the same folder, note, unit limit and
// checks is continued, so it names no command of its own.
const capContinue = " To continue, run the same command with --max-cost "

// capRefusal words a stop at the cost cap before a run that reserves
// reservation, naming the smallest cap that lets the run start. Before the
// review starts, units is zero and nothing was sent; later it says after
// how many of units the review stopped and what it spent, and when spending
// passed the default cap's stop, that no new run starts past it.
func capRefusal(costCap *spending.Cap, reservation uint64, done, units int) string {
	limit, _ := costCap.Limit()
	spent, exact := costCap.Spent()
	need := strings.TrimPrefix(spending.FormatUSD(spending.Sum(spent, costCap.Held(), reservation)), "$")
	if units == 0 {
		return fmt.Sprintf("The next run of this review may cost up to %s, which could pass the cost cap of %s. Nothing was sent. To continue, give --max-cost %s or more.", spending.FormatUSD(reservation), spending.FormatUSD(limit), need)
	}
	upTo := ""
	if !exact {
		upTo = "up to "
	}
	if stop, stops := costCap.StopsAt(); stops && spent > stop {
		return fmt.Sprintf("Stopped at the cost cap after %d of %d units (%s%s spent): no new run starts once %s, 1.5 times the expected cost, is spent."+capContinue+"%s or more.", done, units, upTo, spending.FormatUSD(spent), spending.FormatUSD(stop), need)
	}
	return fmt.Sprintf("Stopped at the cost cap after %d of %d units (%s%s spent). The next run may cost up to %s, which could pass the cap of %s."+capContinue+"%s or more.", done, units, upTo, spending.FormatUSD(spent), spending.FormatUSD(reservation), spending.FormatUSD(limit), need)
}

// codebaseAnswerRetry allows an answer retry of a run only when its
// reservation fits the cost cap and the keys' spending limits, and adds what
// it reserved to retried.
func codebaseAnswerRetry(costCap *spending.Cap, limits *reviewSpending, retried *atomic.Uint64) func(uint64) bool {
	return func(reserved uint64) bool {
		if !costCap.Reserve(reserved) {
			return false
		}
		if !limits.allowAnswerRetry(reserved) {
			costCap.Settle(reserved, 0, true)
			return false
		}
		retried.Add(reserved)
		return true
	}
}

// codebaseReviewDirectory is --path as a slash-separated path from the top
// of the checkout, "." for the top itself. It follows no link below the top:
// the folder is named by the path as given, from the shallowest of its
// ancestors that is the checkout's top folder. The path need not exist in
// the working tree; HEAD decides what is under it.
func codebaseReviewDirectory(checkout, value string) (string, bool) {
	absolute, err := filepath.Abs(value)
	if err != nil {
		return "", false
	}
	top, err := os.Stat(checkout)
	if err != nil {
		return "", false
	}
	found := ""
	for candidate := absolute; ; candidate = filepath.Dir(candidate) {
		if info, err := os.Stat(candidate); err == nil && os.SameFile(info, top) {
			found = candidate
		}
		if filepath.Dir(candidate) == candidate {
			break
		}
	}
	if found == "" {
		return "", false
	}
	relative, err := filepath.Rel(found, absolute)
	if err != nil {
		return "", false
	}
	return filepath.ToSlash(relative), true
}

// codebasePlan plans the units of a codebase review of dir at head from
// the tree of head and the review's index of head. An index whose build was
// cut by its time bound, or that cannot be loaded, is left out, and the plan
// says its ranking and facts are incomplete.
func codebasePlan(ctx context.Context, index *reviewIndexContext, head evidence.RevisionIdentity, dir string, exclude []string, limits codebaseplan.Limits) (codebaseplan.Plan, error) {
	tree, err := repoindex.NewGitTree(index.session.store, head)
	if err != nil {
		return codebaseplan.Plan{}, err
	}
	var graph *repoindex.Graph
	if index.state == review.ContextIndexUsed {
		if loaded, err := index.loadHead(ctx); err == nil && loaded.Coverage().Commit == head.Digest() {
			graph = loaded
		}
	}
	return codebaseplan.Build(ctx, codebaseplan.Input{Head: head, Tree: tree, Graph: graph, Exclude: exclude, Path: dir, Limits: limits})
}

// codebaseRunOutcome is what one run of a codebase review did.
type codebaseRunOutcome struct {
	result localreview.Result
	// reserved is what the run and its answer retries held, and spent what
	// it cost: the settled cost when known is set, otherwise its upper bound.
	reserved, spent uint64
	known           bool
	partialCheckout bool
	// undrained is set when the run's session did not close, so its spend
	// is not final: what the run reserved stays held.
	undrained bool
	// sent reports a run that sent a request; reused is the stored result
	// that stood in for a run that sent nothing.
	sent   bool
	reused *codebaseUnitResult
	// customChecks are the answers to the custom checks that cover the unit;
	// a stored result has its own.
	customChecks []localreview.CustomCheck
	// indexMissing reports a run without context from the index, notStored a
	// result that could not be written to the store, and unrecorded a run
	// whose end could not be written to spend.json.
	indexMissing, notStored, unrecorded bool
}

// codebaseWorkers bounds how many runs of a codebase review run at once,
// within what specialistConcurrency allows.
var codebaseWorkers = maxConcurrentSpecialists

// codebasePool runs the runs of one codebase review. Runs share the inputs:
// the index, the token estimators, the scanner factory and the spending
// state.
type codebasePool struct {
	options localModelReviewOptions
	inputs  localModelReviewInputs
	head    string
	costCap *spending.Cap
	store   *codebaseUnitStore
	folder  *codebaseRunFolder
	checks  codebaseChecksRecord
	// mu orders what runs and answer retries reserve: the cost cap, the
	// keys' spending limits and spend.json, together.
	mu sync.Mutex
}

// codebaseRunJob is one run: the member at member of the unit at unit,
// what it reserves before it starts, and its host ID.
type codebaseRunJob struct {
	unit, member int
	reservation  uint64
	hostID       string
}

// reserve holds job's reservation against the cost cap, then the keys'
// spending limits, then writes it to spend.json. It returns the stop
// reason of the one that refused it, with the key limit's lines, and then
// holds nothing.
func (p *codebasePool) reserve(ctx context.Context, job codebaseRunJob, unit, member string) (string, []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.costCap.Reserve(job.reservation) {
		return codebaseStopCap, nil
	}
	if lines := p.inputs.spending.reserve(job.reservation); lines != nil {
		p.costCap.Settle(job.reservation, 0, true)
		return codebaseStopLimit, lines
	}
	if p.folder.reserve(ctx, "local-"+job.hostID, unit, member, job.reservation) != nil {
		p.inputs.spending.release(job.reservation)
		p.costCap.Settle(job.reservation, 0, true)
		return codebaseStopUnrecorded, nil
	}
	return "", nil
}

// answerRetry allows an answer retry of the run runID as
// codebaseAnswerRetry does, and only once spend.json holds what it
// reserves.
func (p *codebasePool) answerRetry(ctx context.Context, runID string, retried *atomic.Uint64) func(uint64) bool {
	retry := codebaseAnswerRetry(p.costCap, p.inputs.spending, retried)
	return func(reserved uint64) bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		before := retried.Load()
		if !retry(reserved) {
			return false
		}
		if p.folder.addRetry(ctx, runID, reserved) != nil {
			retried.Store(before)
			p.inputs.spending.release(reserved)
			p.costCap.Settle(reserved, 0, true)
			return false
		}
		return true
	}
}

// run runs job, the review of unit by specialist, in a fresh session under
// the review's timeout, as a direct review of a change runs its one member,
// once job's reservation is held. The finder's request is looked up in the
// store first: when a stored result has its reuse key, nothing is sent and
// the stored result stands in for the run. After a general review that
// finished, the checker is asked about the custom checks that cover the unit.
// The run settles what it and its
// answer retries reserved once its spend is in the ledger, stores its result
// when it is complete, and records how it ended in spend.json. A run whose
// session did not close settles nothing: it may still send, so what it
// reserved stays held, and spend.json counts it as spent.
func (p *codebasePool) run(ctx context.Context, job codebaseRunJob, unit codebaseplan.Unit, target targethandler.Unit, specialist review.ContextSpecialist) codebaseRunOutcome {
	execution, cancel := wallclock.WithTimeout(ctx, p.options.timeout)
	defer cancel()
	inputs, label, runID := p.inputs, memberLabel(specialist), "local-"+job.hostID
	var indexMissing atomic.Bool
	inputs.unit, inputs.hostID, inputs.indexMissing = &target, job.hostID, &indexMissing
	// The entries were bounded when they were assigned or read, so the error
	// is always nil.
	inputs.targetCheckRuns, _ = p.checks.unit(unit.ID)
	inputs.customChecks = nil
	if specialist.IsZero() {
		inputs.customChecks = localreview.MatchingCustomChecks(p.inputs.customChecks, unit.Paths())
	}
	var retried atomic.Uint64
	inputs.answerRetry = p.answerRetry(ctx, runID, &retried)
	var stored atomic.Pointer[codebaseUnitResult]
	inputs.reuseCheck = func(key string) bool {
		found, ok := p.store.lookup(key)
		if !ok || found.Unit != unit.ID || found.Member != label || found.Head != p.head || !answersAll(found.CustomChecks, inputs.customChecks) {
			return false
		}
		stored.Store(&found)
		return true
	}
	unrecorded := false
	inputs.notClosed = func() {
		held := spending.Sum(job.reservation, retried.Load())
		unrecorded = p.folder.finish(ctx, codebaseFinishedWire{RunID: runID, Kind: codebaseRunInterrupted, SpentMicroUSD: held}) != nil
	}
	member, _ := runLocalModelReviewMember(ctx, execution, p.options, inputs, specialist, false)
	var customChecks []localreview.CustomCheck
	if member.open != nil {
		customChecks = askCustomChecks(execution, &member)
		closeMember(inputs, &member)
		inputs.chatGPT.finish(execution)
	}
	held := spending.Sum(job.reservation, retried.Load())
	outcome := codebaseRunOutcome{result: member.result, reserved: held, partialCheckout: member.partialCheckout, indexMissing: indexMissing.Load(), customChecks: customChecks,
		sent: member.spent.RequestsSent > 0 || member.spent.Plan.RequestsSent > 0}
	if member.closeFailed {
		outcome.spent, outcome.undrained, outcome.unrecorded = held, true, unrecorded
		return outcome
	}
	outcome.spent, outcome.known = runCost(member.result, member.spent)
	if member.spent.RequestsSent == 0 {
		outcome.spent, outcome.known = 0, true
	}
	if found := stored.Load(); found != nil && member.result.Reused() && !outcome.sent {
		outcome.reused = found
	}
	p.costCap.Settle(held, outcome.spent, outcome.known)
	p.inputs.spending.release(held)
	report, err := member.result.Report()
	ended := codebaseFinishedWire{RunID: runID, Kind: codebaseRunFailed, SpentMicroUSD: outcome.spent, UsageKnown: outcome.known}
	switch {
	case outcome.reused != nil:
		ended.Kind, ended.Stored = codebaseRunReused, true
	case err == nil && report.RunStatus == "succeeded":
		ended.Kind = codebaseRunSucceeded
		if member.result.ReuseKey() != "" && !outcome.indexMissing && completeCodebaseRun(report) && answersAll(customChecks, inputs.customChecks) {
			err := p.store.keep(ctx, codebaseUnitResult{Key: member.result.ReuseKey(), Head: p.head, Unit: unit.ID, Member: label, Status: report.Status, Independence: report.Independence,
				Findings: localreview.StoreFindings(report.Findings), VerifiedFindings: len(report.Findings), OutsideTargetOmitted: report.OutsideTargetOmitted, CodebaseSummary: report.CodebaseSummary, CustomChecks: customChecks,
				SpentMicroUSD: outcome.spent, UsageKnown: outcome.known, CreatedAt: spendingNow().UTC().Format(time.RFC3339)})
			ended.Stored, outcome.notStored = err == nil, err != nil
		}
	}
	outcome.unrecorded = p.folder.finish(ctx, ended) != nil
	return outcome
}

// completeCodebaseRun reports a run that left nothing for another run of the
// same request to settle: no inconclusive verdict and no omitted source.
func completeCodebaseRun(report localreview.Report) bool {
	return (report.Status == "findings" || report.Status == "no_candidates") && report.Inconclusive == 0 && report.SourceOmitted == 0
}

// codebaseRunsAhead is how many places past the first run not yet accounted
// for a run may start.
const codebaseRunsAhead = 6

// runCodebaseUnits reviews the units of plan by members: one queue of runs
// in plan order, each unit's members in order, as many at once as the
// review set's rule allows (specialistConcurrency), at most
// codebaseWorkers, and none more than codebaseRunsAhead places past the
// first run not yet accounted for. runs are the estimate's, in the same
// order. Each run reserves before it starts, and one the cost cap or a key's
// spending limit refuses while others run waits for one to end. A run that
// does not finish is recorded and later runs still start, except that no run
// starts once the next could pass the cost cap or a key's spending limit,
// once the review is canceled, after a run whose session did not close or
// whose spend could not be recorded, after a run that did not finish for a
// reason no unit causes (codebaseStopsAtOnce), or after runs that end the
// same way in a row (codebaseFailureStreak). Runs are recorded in plan
// order, and the streak counted in that order, so the report of a review
// that ran to its end does not depend on how many ran at once; runs that
// started before a stop end and are recorded. A unit is reviewed when one of
// its runs was opened, and done when every run finished. bad marks the line
// that says why it stopped.
func runCodebaseUnits(ctx context.Context, pool *codebasePool, plan codebaseplan.Plan, members []review.ContextSpecialist, runs []localreview.CodebaseRun, bad string, stderr io.Writer) *codebaseReview {
	result := newCodebaseReview(plan, members)
	progress := reviewProgressOf(ctx)
	defer progress.setUnit("")
	total, count := len(plan.Units), len(plan.Units)*len(members)
	workers, _ := specialistConcurrency(pool.inputs, min(count, codebaseWorkers))
	if workers > 1 {
		progress.setReviewers(count)
		progress.beginWave()
		defer progress.endWave()
	}
	// The stop's message is worded once every started run ended, with the
	// units then done.
	var stopReason string
	var stopMessage func(done int) string
	stop := func(reason string, message func(done int) string) {
		if stopReason == "" {
			stopReason, stopMessage = reason, message
		}
	}
	canceled := func(done int) string {
		return fmt.Sprintf("Stopped after %d of %d units: the review was canceled.", done, total)
	}
	outcomes := make([]*codebaseRunOutcome, count)
	var streak codebaseFailureStreak
	accounted := 0
	account := func() {
		for accounted < count && outcomes[accounted] != nil {
			index := accounted
			accounted++
			unit := plan.Units[index/len(members)]
			member := result.addRun(index/len(members), members[index%len(members)], *outcomes[index])
			if stopReason == "" && streak.add(unit.ID, member) {
				runs, units := streak.runs, len(streak.units)
				stop(codebaseStopFailure, func(done int) string {
					return fmt.Sprintf("Stopped after %d of %d units: %d runs in a row, on %d units, did not finish (%s), so later runs would likely end the same way.", done, total, runs, units, codebaseMemberProblem(member))
				})
			}
		}
	}
	type ended struct {
		index   int
		outcome codebaseRunOutcome
	}
	endings := make(chan ended)
	next, inFlight := 0, 0
	// at is the progress a front end shows, and finished counts the runs of
	// each unit that finished.
	at, finished := reviewapp.UnitProgress{Units: total}, make([]int, total)
	if limit, limited := pool.costCap.Limit(); limited {
		at.CapMicroUSD = &limit
	}
	for {
		for stopReason == "" && next < count && inFlight < workers && next-accounted <= codebaseRunsAhead {
			if ctx.Err() != nil {
				stop(codebaseStopCanceled, canceled)
				break
			}
			index := next
			unit, specialist := plan.Units[index/len(members)], members[index%len(members)]
			target, targetErr := unit.Target(plan.Head)
			hostID, hostErr := newReviewHostID()
			if targetErr != nil || hostErr != nil {
				outcomes[index] = &codebaseRunOutcome{}
				next++
				account()
				continue
			}
			job := codebaseRunJob{unit: index / len(members), member: index % len(members), reservation: runs[index].Reservation(), hostID: hostID}
			refused, lines := pool.reserve(ctx, job, unit.ID, memberLabel(specialist))
			if inFlight > 0 && (refused == codebaseStopCap || refused == codebaseStopLimit) {
				break
			}
			switch refused {
			case codebaseStopCap:
				stop(codebaseStopCap, func(done int) string { return capRefusal(pool.costCap, job.reservation, done, total) })
				continue
			case codebaseStopLimit:
				pool.inputs.spending.say(lines...)
				stop(codebaseStopLimit, func(done int) string {
					return fmt.Sprintf("Stopped at a spending limit after %d of %d units.", done, total)
				})
				continue
			case codebaseStopUnrecorded:
				stop(codebaseStopUnrecorded, func(done int) string {
					return fmt.Sprintf("Stopped after %d of %d units: what the next run reserves could not be written to the review's run folder, so nothing more was sent.", done, total)
				})
				continue
			}
			progress.setUnit(codebaseProgressText(job.unit, total, unit, pool.costCap))
			at.Unit, at.Module, at.Path = job.unit+1, reviewViewText(codebaseModuleText(unit.Module, unit.Config)), reviewViewText(codebaseFirstPath(unit))
			at.SpentMicroUSD, at.SpentExact = pool.costCap.Spent()
			progress.unitProgress(at)
			next++
			inFlight++
			go func() { endings <- ended{index, pool.run(ctx, job, unit, target, specialist)} }()
		}
		if inFlight == 0 {
			break
		}
		end := <-endings
		inFlight--
		outcomes[end.index] = &end.outcome
		if workers > 1 {
			progress.memberDone("")
		}
		member, unitID := codebaseMemberOf(members[end.index%len(members)], end.outcome), plan.Units[end.index/len(members)].ID
		if member.RunStatus == "succeeded" {
			unit := end.index / len(members)
			if finished[unit]++; finished[unit] == len(members) {
				at.UnitsDone++
			}
		}
		at.SpentMicroUSD, at.SpentExact = pool.costCap.Spent()
		progress.unitProgress(at)
		unrecorded, notRecorded := pool.inputs.spending.unrecordedSpend()
		switch {
		case ctx.Err() != nil:
			stop(codebaseStopCanceled, canceled)
		case end.outcome.undrained:
			reserved := end.outcome.reserved
			stop(codebaseStopUndrained, func(done int) string {
				return fmt.Sprintf("Stopped after %d of %d units: the session of the %s review of %s did not shut down, so its spend is not final. Up to %s stays held against the cost cap and spending limits, and nothing more was sent.", done, total, member.Member, unitID, spending.FormatUSD(reserved))
			})
		case notRecorded:
			stop(codebaseStopUnrecorded, func(done int) string {
				return fmt.Sprintf("Stopped after %d of %d units: spend of up to %s could not be recorded in the usage ledger, so it stays held against your spending limits for the rest of this review. Nothing more was sent.", done, total, spending.FormatUSD(unrecorded))
			})
		case end.outcome.unrecorded:
			reserved := end.outcome.reserved
			stop(codebaseStopUnrecorded, func(done int) string {
				return fmt.Sprintf("Stopped after %d of %d units: how the %s review of %s ended could not be written to the review's run folder %s, which still counts the %s it reserved. Nothing more was sent.", done, total, member.Member, unitID, pool.folder.path, spending.FormatUSD(reserved))
			})
		case codebaseStopsAtOnce(member):
			stop(codebaseStopFailure, func(done int) string {
				return fmt.Sprintf("Stopped after %d of %d units: the %s review of %s did not finish (%s), and every later run would end the same way.", done, total, member.Member, unitID, codebaseMemberProblem(member))
			})
		}
		account()
	}
	for index := accounted; index < count; index++ {
		state := &result.Units[index/len(members)]
		state.Members = append(state.Members, codebaseMemberWire{Member: memberLabel(members[index%len(members)]), Status: codebaseNotRun})
	}
	done := 0
	for index := range result.Units {
		state := &result.Units[index]
		state.State = codebaseUnitReviewed
		if !slices.ContainsFunc(state.Members, func(m codebaseMemberWire) bool { return m.Status != codebaseNotRun && m.RunStatus != "not_opened" }) {
			state.State, state.Reason = codebaseUnitLeftOut, stopReason
			state.Members = slices.DeleteFunc(state.Members, func(m codebaseMemberWire) bool { return m.Status == codebaseNotRun })
		}
		if state.finished() {
			done++
		}
	}
	if stopReason != "" {
		result.Stop = &codebaseStopWire{Reason: stopReason, UnitsDone: done, Message: stopMessage(done)}
		fmt.Fprintf(stderr, "  %s %s\n", bad, result.Stop.Message)
	}
	return result
}

// codebaseUnitIndependentDetails are the failure details no unit can cause:
// the provider did not accept the key, wants payment, or does not serve the
// model, or no endpoint the setup allows serves it.
var codebaseUnitIndependentDetails = []string{"provider_authentication_failed", "provider_payment_required", "provider_model_unavailable", "provider_model_retired",
	localreview.FailureDetailProviderNoAllowedEndpoint}

// codebaseStopsAtOnce reports a run that did not finish for a reason that
// cannot depend on its unit: it was not opened, because the scan helper, the
// credentials, the objects, the ChatGPT plan's usage limit or the session
// refused it, or it failed with one of codebaseUnitIndependentDetails. A
// canceled run is not one.
func codebaseStopsAtOnce(member codebaseMemberWire) bool {
	if member.RunStatus == "succeeded" || member.RunStatus == "unknown" || member.Status == "canceled" {
		return false
	}
	return member.RunStatus == "not_opened" || slices.Contains(codebaseUnitIndependentDetails, member.FailureDetail)
}

// codebaseStreakRuns is how many runs in a row that end the same way stop a
// codebase review, when they reviewed at least two units.
const codebaseStreakRuns = 3

// codebaseFailureStreak counts the last runs in a row that did not finish
// with the same failure and failure detail, and the units they reviewed.
type codebaseFailureStreak struct {
	failure, detail string
	runs            int
	units           []string
}

// add counts the run of member on unit and reports whether the streak now
// stops the review: codebaseStreakRuns runs on at least two units. A run
// that finished, or was canceled, ends the streak.
func (s *codebaseFailureStreak) add(unit string, member codebaseMemberWire) bool {
	if member.RunStatus == "succeeded" || member.Status == "canceled" {
		*s = codebaseFailureStreak{}
		return false
	}
	if s.runs == 0 || s.failure != member.Failure || s.detail != member.FailureDetail {
		*s = codebaseFailureStreak{failure: member.Failure, detail: member.FailureDetail}
	}
	s.runs++
	if !slices.Contains(s.units, unit) {
		s.units = append(s.units, unit)
	}
	return s.runs >= codebaseStreakRuns && len(s.units) >= 2
}

// codebaseProgressText leads the progress of the runs of unit, the
// index-th of total: its module, its first path and what the review spent
// against the cost cap.
func codebaseProgressText(index, total int, unit codebaseplan.Unit, costCap *spending.Cap) string {
	spent, _ := costCap.Spent()
	money := spending.FormatUSD(spent) + " spent"
	if limit, limited := costCap.Limit(); limited {
		money = fmt.Sprintf("%s of %s spent", spending.FormatUSD(spent), spending.FormatUSD(limit))
	}
	return fmt.Sprintf("Unit %d of %d · %s · %s · %s", index+1, total, terminalText(codebaseModuleText(unit.Module, unit.Config), 80), terminalText(codebaseFirstPath(unit), 120), money)
}

// codebaseFirstPath is the path of the first lines of unit.
func codebaseFirstPath(unit codebaseplan.Unit) string {
	if len(unit.Ranges) == 0 {
		return ""
	}
	return unit.Ranges[0].Path
}
