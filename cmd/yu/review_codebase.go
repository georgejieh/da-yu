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
	"sync/atomic"

	"github.com/georgejieh/da-yu/agentprofile"
	"github.com/georgejieh/da-yu/codebaseplan"
	"github.com/georgejieh/da-yu/diagnostics"
	targethandler "github.com/georgejieh/da-yu/handlers/target"
	"github.com/georgejieh/da-yu/internal/evidence"
	"github.com/georgejieh/da-yu/internal/review"
	"github.com/georgejieh/da-yu/internal/wallclock"
	"github.com/georgejieh/da-yu/localreview"
	"github.com/georgejieh/da-yu/repoindex"
	"github.com/georgejieh/da-yu/spending"
)

// checkCodebaseReviewFlags refuses --path, --max-cost and --max-units
// without --codebase, and --codebase with a flag a codebase review cannot
// honor. It reads --max-cost and --max-units.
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
	for _, name := range []string{"checks", "model-checks"} {
		if seen[name] {
			fmt.Fprintf(stderr, "yu review: --codebase runs no checks, so it cannot be combined with --%s.\n", name)
			return 2, true
		}
	}
	if len(options.issues) > 0 {
		fmt.Fprintln(stderr, "yu review: --codebase reads no linked issue, so it cannot be combined with --issue.")
		return 2, true
	}
	return 0, false
}

// runCodebaseReview is `yu review --codebase [--path DIR]`: the code at
// HEAD, under DIR when given, reviewed as existing code unit by unit. It
// builds the index of HEAD, plans the units with it, prints the estimate and
// starts only with consent (startConsent) and when the first run fits the
// cost cap. It writes one report of every unit, or a brief of it. It keeps
// the findings' keys and one record in the review history, also for a
// review that stopped early (see review_codebase_keep.go).
func runCodebaseReview(ctx context.Context, w *initWizard, repo repositorySetup, options latestReviewOptions, stdout, stderr io.Writer) int {
	w.say("%s", w.style.paint(initToneHeading, "Da Yu · review the codebase"))
	refuse := func(code int, text string) int {
		w.say("  %s %s", w.bad, text)
		return code
	}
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
		return code
	}
	if !options.ignoreConfig && config.commit != source.head {
		w.say("  %s is read at %s, not at HEAD: a branch does not steer its own review.", localreview.ReviewConfigPath, config.where)
	}
	if len(config.checks) > 0 {
		return refuse(2, fmt.Sprintf("%s lists custom checks, which a codebase review cannot answer yet. Nothing was sent. Run it with --ignore-config, or without the checks.", localreview.ReviewConfigPath))
	}
	if !options.strictnessSet {
		options.strictness = config.strictness
	}
	ctx = withReviewConfig(ctx, config)
	if sayMissingReviewKeys(w, repo.setup) {
		return 3
	}
	// A brief is written from the review in place of its report.
	briefed := options.format == "brief"
	if briefed {
		options.format = "json"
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
		defer progress.stop()
		ctx = withReviewProgress(ctx, progress)
		stdout, stderr = stopWriter{progress, stdout}, progressWriter{progress, stderr}
	}
	prepare, cancel := wallclock.WithTimeout(ctx, parsed.timeout)
	defer cancel()
	inputs, status := prepareLocalModelReview(prepare, &parsed, repository, evidence.RevisionIdentity{}, evidence.RevisionIdentity{}, stderr)
	defer inputs.index.close()
	defer saveTokenRatios(ctx, inputs.tokensPath, inputs.tokens)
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
	limits := codebaseplan.DefaultLimits(localreview.TargetUnitBytes(inputs.inventory, inputs.policy, inputs.budgetTokens))
	if options.units > 0 {
		limits.MaxUnits = options.units
	}
	planning, stopPlanning := wallclock.WithTimeout(ctx, maxReviewIndexTime)
	plan, err := codebasePlan(planning, inputs.index, head, dir, config.exclude, limits)
	planned := err == nil || planning.Err() == nil
	stopPlanning()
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
	w.say("  Reviewing %s at %s as existing code: %d file%s, %d bytes.", terminalText(dir, 200), initShort(source.head), files, initPlural(files), size)
	w.say("  A review sends the selected source to %s.", repo.setup.destination())
	if allowed, _ := readChecksConsent(repo.directory, checksRepository(ctx, w.checkout)); allowed {
		w.say("  %s Repository checks are on, but a codebase review runs no checks.", w.wait)
	}
	estimate, err := localreview.EstimateCodebase(plan, members, inputs.inventory, inputs.policy, inputs.budgetTokens)
	if err != nil || len(estimate.Runs) != len(plan.Units)*len(members) {
		return refuse(1, "The cost of the review could not be estimated. Nothing was sent.")
	}
	costCap := spending.CapFor(estimate.Total, options.maxCostMicroUSD, options.maxCostSet)
	for _, line := range codebaseplan.EstimateLines(plan, spending.EstimateView{Members: localreview.CodebaseMembers(members), Estimate: estimate.Total, Cap: costCap, Given: options.maxCostSet, CapFlag: "--max-cost"}) {
		w.say("  %s", line)
	}
	if first := estimate.Runs[0].Reservation(); !costCap.Allows(first) {
		return refuse(2, capRefusal(costCap, first, 0, 0))
	}
	input := reviewChecksInput
	if options.stopOnStdinClose {
		input = nil
	}
	if !startConsent(ctx, w, input, options.maxCostSet, estimate.Total.CostsNothing()) {
		return 2
	}
	w.say("  Running the review. This can take several minutes; press Ctrl-C to stop.")
	// Every run is sized at the ratios the estimate priced, so no request
	// carries more than its reservation counts; what the runs report is
	// learned for later reviews.
	inputs.tokens = inputs.budgetTokens.Pinned(inputs.tokens)
	inputs.spending = newReviewSpending(inputs, parsed, stderr)
	if inputs.spending != nil {
		inputs.spending.strict = true
	}
	inputs.chatGPT = newPlanReview(inputs, stderr)
	result := runCodebaseUnits(ctx, parsed, inputs, plan, members, estimate.Runs, costCap, w.bad, stderr)
	result.finish(estimate.Total, costCap, options.maxCostSet)
	result.withSummary(inputs.index.summaryOutcome())
	reviewProgressOf(ctx).finish()
	if result.partialCheckout {
		fmt.Fprintln(stderr, partialCheckoutHint)
	}
	inputs.spending.finish()
	render := parsed.renderOptions()
	render.Keys, render.Resembles = keepCodebaseReview(ctx, w, repo, repository, options, config.strictness, result)
	if briefed {
		kept := result.record()
		kept.Note, kept.Branch = options.note, reviewedBranch(ctx, w.checkout, "HEAD")
		var ignored int
		kept.Findings, ignored = withoutIgnored(kept.Findings)
		if err := writeBrief(ctx, w.checkout, repo, *kept, options.strictness, ignored, false, stdout, stderr); err != nil {
			return commandFail(stderr, 1, "review", "the brief could not be written.")
		}
		return result.exitCode(parsed.exitPolicy)
	}
	return writeCodebaseReview(parsed.format, parsed.exitPolicy, render, result, stdout, stderr)
}

// keepCodebaseReview gives the findings of r their keys, marks the ones you
// ignored and those that resemble one, keeps r in the review history, cut to
// the record's size bound, then keeps the keys, and returns them and the
// resembled keys by finding identity. It says on w what it could not keep
// and each ignore the review lifted.
func keepCodebaseReview(ctx context.Context, w *initWizard, repo repositorySetup, repository evidence.RepositoryIdentity, options latestReviewOptions, level diagnostics.Strictness, r *codebaseReview) (keys, resembles map[string]string) {
	tracker := newCodebaseTracker(repository, w.checkout, repo.directory)
	defer tracker.close()
	tracker.assignCodebase(ctx, r)
	r.ignore(tracker.keys, tracker.ignored, tracker.resembles)
	kept := r.record()
	kept.Note, kept.Branch, kept.Strictness = options.note, reviewedBranch(ctx, w.checkout, "HEAD"), keptStrictness(level)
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
	return tracker.keys, tracker.resembles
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
		return fmt.Sprintf("Stopped at the cost cap after %d of %d units (%s%s spent): no new run starts once %s, 1.5 times the expected cost, is spent. Continue with yu review --codebase --max-cost %s or more.", done, units, upTo, spending.FormatUSD(spent), spending.FormatUSD(stop), need)
	}
	return fmt.Sprintf("Stopped at the cost cap after %d of %d units (%s%s spent). The next run may cost up to %s, which could pass the cap of %s. Continue with yu review --codebase --max-cost %s or more.", done, units, upTo, spending.FormatUSD(spent), spending.FormatUSD(reservation), spending.FormatUSD(limit), need)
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

// codebaseRunCost is what a codebase review run reserves against its cost
// cap before it starts.
type codebaseRunCost struct {
	reservation uint64
	costCap     *spending.Cap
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
		if loaded, err := index.session.index.Load(ctx, index.session.algorithm, head.Digest()); err == nil && loaded.Coverage().Commit == head.Digest() {
			graph = loaded
		}
	}
	return codebaseplan.Build(ctx, codebaseplan.Input{Head: head, Tree: tree, Graph: graph, Exclude: exclude, Path: dir, Limits: limits})
}

// codebaseRunOutcome is what one run of a codebase review did.
type codebaseRunOutcome struct {
	// stop is codebaseStopCap or codebaseStopLimit for a run that was not
	// started because it could pass the cost cap or a key's spending limit;
	// it holds nothing then.
	stop   string
	result localreview.Result
	// reserved is what the run and its answer retries held, and spent what
	// it cost: the settled cost when known is set, otherwise its upper bound.
	reserved, spent uint64
	known           bool
	partialCheckout bool
	// undrained is set when the run's session did not close, so its spend
	// is not final: what the run reserved stays held.
	undrained bool
}

// runCodebaseRun runs one member's review of one unit of a codebase review
// in a fresh session, under the review's timeout, as a direct review of a
// change runs its one member. The run reserves cost.reservation against the
// cost cap and then the keys' spending limits before it starts, each answer
// retry its own reservation, and it settles them once its spend is in the
// ledger. A run whose session did not close settles nothing: it may still
// send, so what it reserved stays held. Runs share inputs: the index, the
// token estimators, the scanner factory and the spending state.
func runCodebaseRun(ctx context.Context, options localModelReviewOptions, inputs localModelReviewInputs, unit targethandler.Unit, specialist review.ContextSpecialist, cost codebaseRunCost) codebaseRunOutcome {
	if !cost.costCap.Reserve(cost.reservation) {
		return codebaseRunOutcome{stop: codebaseStopCap}
	}
	if !inputs.spending.reserve(cost.reservation) {
		cost.costCap.Settle(cost.reservation, 0, true)
		return codebaseRunOutcome{stop: codebaseStopLimit}
	}
	execution, cancel := wallclock.WithTimeout(ctx, options.timeout)
	defer cancel()
	inputs.unit = &unit
	var retried atomic.Uint64
	inputs.answerRetry = codebaseAnswerRetry(cost.costCap, inputs.spending, &retried)
	member, _ := runLocalModelReviewMember(ctx, execution, options, inputs, specialist, false)
	if member.open != nil {
		closeMember(inputs, &member)
		inputs.chatGPT.finish(execution)
	}
	held := spending.Sum(cost.reservation, retried.Load())
	if member.closeFailed {
		return codebaseRunOutcome{result: member.result, reserved: held, spent: held, undrained: true, partialCheckout: member.partialCheckout}
	}
	spent, known := runCost(member.result, member.spent)
	if member.spent.RequestsSent == 0 {
		spent, known = 0, true
	}
	cost.costCap.Settle(held, spent, known)
	inputs.spending.release(held)
	return codebaseRunOutcome{result: member.result, reserved: held, spent: spent, known: known, partialCheckout: member.partialCheckout}
}

// runCodebaseUnits reviews the units of plan in plan order, each by members
// in order, one run at a time; runs are the estimate's, in the same order.
// A run that does not finish is recorded and the next one starts, except
// that no run starts once the next one could pass the cost cap or a key's
// spending limit, once the review is canceled, after a run whose session did
// not close or whose spend could not be recorded, after a run that did not
// finish for a reason no unit causes (codebaseStopsAtOnce), or after runs
// that end the same way in a row (codebaseFailureStreak). A unit is reviewed
// when one of its runs was opened, and done when every run finished. bad
// marks the line that says why it stopped.
func runCodebaseUnits(ctx context.Context, options localModelReviewOptions, inputs localModelReviewInputs, plan codebaseplan.Plan, members []review.ContextSpecialist, runs []localreview.CodebaseRun, costCap *spending.Cap, bad string, stderr io.Writer) *codebaseReview {
	result := newCodebaseReview(plan, members)
	progress := reviewProgressOf(ctx)
	defer progress.setUnit("")
	total, done := len(plan.Units), 0
	var streak codebaseFailureStreak
	stop := func(reason, message string) {
		result.Stop = &codebaseStopWire{Reason: reason, UnitsDone: done, Message: message}
		fmt.Fprintf(stderr, "  %s %s\n", bad, message)
	}
	for index, unit := range plan.Units {
		state := &result.Units[index]
		target, targetErr := unit.Target(plan.Head)
		for m, specialist := range members {
			if result.Stop == nil && ctx.Err() != nil {
				stop(codebaseStopCanceled, fmt.Sprintf("Stopped after %d of %d units: the review was canceled.", done, total))
			}
			if result.Stop != nil {
				state.Members = append(state.Members, codebaseMemberWire{Member: memberLabel(specialist), Status: codebaseNotRun})
				continue
			}
			progress.setUnit(codebaseProgressText(index, total, unit, costCap))
			cost := codebaseRunCost{runs[index*len(members)+m].Reservation(), costCap}
			var outcome codebaseRunOutcome
			if targetErr == nil {
				outcome = runCodebaseRun(ctx, options, inputs, target, specialist, cost)
			}
			switch outcome.stop {
			case codebaseStopCap:
				stop(codebaseStopCap, capRefusal(costCap, cost.reservation, done, total))
			case codebaseStopLimit:
				stop(codebaseStopLimit, fmt.Sprintf("Stopped at a spending limit after %d of %d units.", done, total))
			}
			if outcome.stop != "" {
				state.Members = append(state.Members, codebaseMemberWire{Member: memberLabel(specialist), Status: codebaseNotRun})
				continue
			}
			member := result.addRun(index, specialist, outcome)
			unrecorded, notRecorded := inputs.spending.unrecordedSpend()
			switch {
			case ctx.Err() != nil:
				stop(codebaseStopCanceled, fmt.Sprintf("Stopped after %d of %d units: the review was canceled.", done, total))
			case outcome.undrained:
				stop(codebaseStopUndrained, fmt.Sprintf("Stopped after %d of %d units: the session of the %s review of %s did not shut down, so its spend is not final. Up to %s stays held against the cost cap and spending limits, and nothing more was sent.", done, total, member.Member, unit.ID, spending.FormatUSD(outcome.reserved)))
			case notRecorded:
				stop(codebaseStopUnrecorded, fmt.Sprintf("Stopped after %d of %d units: spend of up to %s could not be recorded in the usage ledger, so it stays held against your spending limits for the rest of this review. Nothing more was sent.", done, total, spending.FormatUSD(unrecorded)))
			case codebaseStopsAtOnce(member):
				stop(codebaseStopFailure, fmt.Sprintf("Stopped after %d of %d units: the %s review of %s did not finish (%s), and every later run would end the same way.", done, total, member.Member, unit.ID, codebaseMemberProblem(member)))
			case streak.add(unit.ID, member):
				stop(codebaseStopFailure, fmt.Sprintf("Stopped after %d of %d units: %d runs in a row, on %d units, did not finish (%s), so later runs would likely end the same way.", done, total, streak.runs, len(streak.units), codebaseMemberProblem(member)))
			}
		}
		state.State = codebaseUnitReviewed
		if !slices.ContainsFunc(state.Members, func(m codebaseMemberWire) bool { return m.Status != codebaseNotRun && m.RunStatus != "not_opened" }) {
			state.State = codebaseUnitLeftOut
			state.Members = slices.DeleteFunc(state.Members, func(m codebaseMemberWire) bool { return m.Status == codebaseNotRun })
			if result.Stop != nil {
				state.Reason = result.Stop.Reason
			}
		}
		if state.finished() {
			done++
		}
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
	first := ""
	if len(unit.Ranges) > 0 {
		first = unit.Ranges[0].Path
	}
	spent, _ := costCap.Spent()
	money := spending.FormatUSD(spent) + " spent"
	if limit, limited := costCap.Limit(); limited {
		money = fmt.Sprintf("%s of %s spent", spending.FormatUSD(spent), spending.FormatUSD(limit))
	}
	return fmt.Sprintf("Unit %d of %d · %s · %s · %s", index+1, total, terminalText(codebaseModuleText(unit.Module, unit.Config), 80), terminalText(first, 120), money)
}
