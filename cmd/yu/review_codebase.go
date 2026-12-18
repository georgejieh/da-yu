package main

import (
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

	"github.com/georgejieh/da-yu/codebaseplan"
	targethandler "github.com/georgejieh/da-yu/handlers/target"
	"github.com/georgejieh/da-yu/internal/evidence"
	"github.com/georgejieh/da-yu/internal/review"
	"github.com/georgejieh/da-yu/internal/wallclock"
	"github.com/georgejieh/da-yu/localreview"
	"github.com/georgejieh/da-yu/repoindex"
	"github.com/georgejieh/da-yu/runtimeconfig"
	"github.com/georgejieh/da-yu/spending"
)

// checkCodebaseReviewFlags refuses --path, --max-cost and --max-units
// without --codebase, --codebase without --path, and --codebase with a flag
// a codebase review cannot honor. It reads --max-cost and --max-units.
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
	if options.path == "" {
		fmt.Fprintln(stderr, "yu review: --codebase needs --path DIR: for now it reviews one folder that fits one unit.")
		return 2, true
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
	for _, name := range []string{"specialists", "max-specialists"} {
		if seen[name] {
			fmt.Fprintf(stderr, "yu review: --codebase runs one reviewer, so it cannot be combined with --%s; --profile picks a specialist.\n", name)
			return 2, true
		}
	}
	if options.format == "sarif" || options.format == "brief" {
		fmt.Fprintf(stderr, "yu review: --codebase writes text, json or markdown; --format %s cannot show its findings yet.\n", options.format)
		return 2, true
	}
	return 0, false
}

// runCodebaseReview is `yu review --codebase --path DIR`: the code at HEAD
// under DIR, reviewed as existing code in one unit. A folder whose files do
// not fit one unit is refused before anything is sent. It prints the
// estimate and starts only with consent (startConsent) and when the run fits
// the cost cap. The review is not kept in the review history.
func runCodebaseReview(ctx context.Context, w *initWizard, repo repositorySetup, options latestReviewOptions, stdout, stderr io.Writer) int {
	w.say("%s", w.style.paint(initToneHeading, "Da Yu · review the codebase"))
	refuse := func(code int, text string) int {
		w.say("  %s %s", w.bad, text)
		return code
	}
	dir, ok := codebaseReviewDirectory(w.checkout, options.path)
	if !ok {
		return refuse(2, fmt.Sprintf("--path %s is not inside this repository. Nothing was sent.", terminalText(options.path, 200)))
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
	if parsed.format == "sarif" {
		return refuse(2, "This setup's review writes SARIF, which cannot show a codebase review's findings yet. Nothing was sent. Pass --format text, json or markdown.")
	}
	if parsed.specialists.active() {
		w.say("  %s A codebase review runs the general review; this setup's specialists are not run.", w.wait)
		parsed.specialists = specialistRequest{}
	}
	parsed.codebase = true
	inventory, policy, err := runtimeconfig.LoadProtectedConfiguration(ctx, parsed.inventory, parsed.policy)
	if err != nil {
		return refuse(4, "The setup's routes or policy cannot be read. Nothing was sent. Run yu doctor.")
	}
	tokens := loadTokenRatios(tokenRatiosPath(parsed.inventory))
	limits := codebaseplan.DefaultLimits(localreview.TargetUnitBytes(inventory, policy, tokens))
	if options.units > 0 {
		limits.MaxUnits = options.units
	}
	index := openReviewIndexSession(ctx, parsed, head)
	if index == nil {
		return refuse(1, "The repository's Git objects cannot be read. Nothing was sent.")
	}
	plan, err := codebasePlan(ctx, index, head, dir, config.exclude, limits)
	index.close()
	if err != nil {
		return refuse(2, "The files of HEAD could not be read. Nothing was sent.")
	}
	unit, total, problem := codebaseUnit(plan, dir)
	if problem != "" {
		return refuse(2, problem+" Nothing was sent.")
	}
	files := len(unit.Ranges())
	w.say("  Reviewing %s at %s as existing code: %d file%s, %d bytes.", terminalText(dir, 200), initShort(source.head), files, initPlural(files), total)
	w.say("  A review sends the selected source to %s.", repo.setup.destination())
	if allowed, _ := readChecksConsent(repo.directory, checksRepository(ctx, w.checkout)); allowed {
		w.say("  %s Repository checks are on, but a codebase review runs no checks.", w.wait)
	}
	learnings, unreadable := enabledLearnings(repository, w.checkout)
	if unreadable != "" {
		w.say("  %s %s", w.wait, unreadable)
	} else {
		ctx = withReviewLearnings(ctx, learnings)
	}
	members := []review.ContextSpecialist{parsed.specialist}
	estimate, err := localreview.EstimateCodebase(plan, members, inventory, policy, tokens)
	if err != nil {
		return refuse(1, "The cost of the review could not be estimated. Nothing was sent.")
	}
	costCap := spending.CapFor(estimate.Total, options.maxCostMicroUSD, options.maxCostSet)
	for _, line := range codebaseplan.EstimateLines(plan, spending.EstimateView{Members: localreview.CodebaseMembers(members), Estimate: estimate.Total, Cap: costCap, Given: options.maxCostSet, CapFlag: "--max-cost"}) {
		w.say("  %s", line)
	}
	first := estimate.Runs[0]
	if !costCap.Allows(first.Reservation()) {
		return refuse(2, capRefusal(costCap, first.Reservation()))
	}
	input := reviewChecksInput
	if options.stopOnStdinClose {
		input = nil
	}
	if !startConsent(ctx, w, input, options.maxCostSet, estimate.Total.CostsNothing()) {
		return 2
	}
	w.say("  Running the review. This can take several minutes; press Ctrl-C to stop.")
	return runCodebaseUnit(ctx, w.bad, parsed, repository, unit, codebaseRunCost{first.Reservation(), costCap}, stdout, stderr)
}

// capRefusal says a run that reserves reservation was not started because
// it could pass the cost cap, what the review spent, and the smallest cap
// that lets the run start.
func capRefusal(costCap *spending.Cap, reservation uint64) string {
	limit, _ := costCap.Limit()
	spent, exact := costCap.Spent()
	sent := "Nothing was sent"
	if spent > 0 {
		upTo := ""
		if !exact {
			upTo = "up to "
		}
		sent = fmt.Sprintf("The review spent %s%s and sent nothing more", upTo, spending.FormatUSD(spent))
	}
	need := spending.FormatUSD(spending.Sum(spent, costCap.Held(), reservation))
	return fmt.Sprintf("The next run of this review may cost up to %s, which could pass the cost cap of %s. %s. To continue, give --max-cost %s or more.", spending.FormatUSD(reservation), spending.FormatUSD(limit), sent, strings.TrimPrefix(need, "$"))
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
// the tree of head alone, without the index.
func codebasePlan(ctx context.Context, session *indexSession, head evidence.RevisionIdentity, dir string, exclude []string, limits codebaseplan.Limits) (codebaseplan.Plan, error) {
	tree, err := repoindex.NewGitTree(session.store, head)
	if err != nil {
		return codebaseplan.Plan{}, err
	}
	return codebaseplan.Build(ctx, codebaseplan.Input{Head: head, Tree: tree, Exclude: exclude, Path: dir, Limits: limits})
}

// codebaseUnit returns the one unit of a plan of dir and its size in
// bytes. problem says why the plan holds none or more than one, or names a
// file under dir it left out that a review of one unit refuses: a file it
// could not read, could not name or could not split small enough, or files
// past its read bounds.
func codebaseUnit(plan codebaseplan.Plan, dir string) (unit targethandler.Unit, total int, problem string) {
	shown, limits := terminalText(dir, 200), plan.Limits
	if slices.Contains(plan.Incomplete, codebaseplan.IncompleteTree) {
		return unit, 0, "The files of HEAD could not be listed."
	}
	if paths := plan.LeftOutOf(codebaseplan.ReasonUnnameable).Paths; len(paths) > 0 {
		return unit, 0, fmt.Sprintf("The path %s cannot be named in a review, so a codebase review cannot review it yet; leave it out with paths.exclude in %s.", terminalText(paths[0], 200), localreview.ReviewConfigPath)
	}
	if paths := plan.LeftOutOf(codebaseplan.ReasonUnreadable).Paths; len(paths) > 0 {
		return unit, 0, fmt.Sprintf("%s could not be read.", terminalText(paths[0], 200))
	}
	if paths := plan.LeftOutOf(codebaseplan.ReasonFileSize).Paths; len(paths) > 0 {
		return unit, 0, fmt.Sprintf("%s is over %d bytes, or holds a line over the %d bytes one unit of a codebase review holds with this setup's models; a codebase review cannot review a file that large yet.", terminalText(paths[0], 200), limits.MaxFileBytes, limits.UnitBytes)
	}
	if plan.LeftOutOf(codebaseplan.ReasonReadLimit).Files > 0 {
		return unit, 0, fmt.Sprintf("The files under %s are over %d bytes or %d files to read; give a smaller folder with --path.", shown, limits.MaxReadBytes, limits.MaxReadFiles)
	}
	switch len(plan.Units) {
	case 0:
		return unit, 0, fmt.Sprintf("%s holds no source file to review at HEAD; tests and generated, vendored and excluded files are left out.", shown)
	case 1:
		one := plan.Units[0]
		spec, err := one.Target(plan.Head)
		if err != nil {
			return unit, one.Bytes, "The files could not be made into one unit."
		}
		return spec, one.Bytes, ""
	}
	var split []codebaseplan.Range
	ranges, config, modules := 0, false, map[string]bool{}
	for _, u := range plan.Units {
		ranges += len(u.Ranges)
		config = config || u.Config
		if !u.Config {
			modules[u.Module] = true
		}
		for _, r := range u.Ranges {
			if r.Parts > 1 {
				split = append(split, r)
			}
		}
	}
	switch {
	case len(split) > 0:
		first := slices.MinFunc(split, func(a, b codebaseplan.Range) int { return strings.Compare(a.Path, b.Path) })
		return unit, 0, fmt.Sprintf("%s is %d bytes, over the %d bytes one unit of a codebase review holds with this setup's models; a codebase review cannot review a file that large yet.", terminalText(first.Path, 200), first.FileBytes, limits.UnitBytes)
	case config && len(modules) > 0:
		return unit, 0, fmt.Sprintf("The files under %s form %d units: a codebase review reviews repository configuration, such as CI workflows, Dockerfiles and dependency manifests, apart from source files; give a smaller folder with --path.", shown, len(plan.Units))
	case len(modules) > 1:
		return unit, 0, fmt.Sprintf("The files under %s belong to %d modules, and one unit of a codebase review holds files of one module; give a smaller folder with --path.", shown, len(modules))
	case ranges > limits.MaxUnitRanges:
		return unit, 0, fmt.Sprintf("%s holds more than %d source files, the most one unit of a codebase review holds for now; give a smaller folder with --path.", shown, limits.MaxUnitRanges)
	}
	return unit, 0, fmt.Sprintf("The source files under %s are over %d bytes, the most one unit of a codebase review holds with this setup's models; give a smaller folder with --path.", shown, limits.UnitBytes)
}

// runCodebaseUnit runs the review of one unit and writes its result, as a
// direct review of a change runs its one member. bad marks a refusal. The
// run reserves cost.reservation against the cost cap and the keys' spending
// limits before it starts, each answer retry its own reservation, and it
// settles them once its spend is in the ledger.
func runCodebaseUnit(ctx context.Context, bad string, options localModelReviewOptions, repository evidence.RepositoryIdentity, unit targethandler.Unit, cost codebaseRunCost, stdout, stderr io.Writer) int {
	unstarted := func(status string) int {
		result, err := localreview.NewUnstartedSpecialistResult(status, options.objectStoreProfile, options.specialist)
		if err != nil {
			return 1
		}
		result = localreview.WithReviewTarget(localreview.WithReviewConfig(result, reviewConfigOf(ctx)), unit)
		return writeLocalModelResultWithOptions(options.format, options.exitPolicy, options.renderOptions(), result, stdout, stderr)
	}
	if progress := startReviewProgress(stderr); progress != nil {
		defer progress.stop()
		ctx = withReviewProgress(ctx, progress)
		stdout, stderr = stopWriter{progress, stdout}, progressWriter{progress, stderr}
	}
	execution, cancel := wallclock.WithTimeout(ctx, options.timeout)
	defer cancel()
	inputs, status := prepareLocalModelReview(execution, &options, repository, evidence.RevisionIdentity{}, evidence.RevisionIdentity{}, stderr)
	defer inputs.index.close()
	defer saveTokenRatios(ctx, inputs.tokensPath, inputs.tokens)
	if status == "" && inputs.head != unit.Head() {
		fmt.Fprintf(stderr, "  %s HEAD moved while the files to review were listed. Nothing was sent; run the review again.\n", bad)
		status = "refused"
	}
	if status != "" {
		return unstarted(status)
	}
	inputs.unit = &unit
	inputs.spending = newReviewSpending(inputs, options, stderr)
	if inputs.spending != nil {
		inputs.spending.strict = true
	}
	inputs.chatGPT = newPlanReview(inputs, stderr)
	if !cost.costCap.Reserve(cost.reservation) {
		fmt.Fprintf(stderr, "  %s %s\n", bad, capRefusal(cost.costCap, cost.reservation))
		return unstarted("refused")
	}
	if !inputs.spending.reserve(cost.reservation) {
		cost.costCap.Settle(cost.reservation, 0, true)
		result, err := localreview.NewSpendingLimitRefusalResult(options.objectStoreProfile, options.specialist)
		if err != nil {
			return 1
		}
		result = localreview.WithReviewTarget(localreview.WithReviewConfig(result, reviewConfigOf(ctx)), unit)
		return writeLocalModelResultWithOptions(options.format, options.exitPolicy, options.renderOptions(), result, stdout, stderr)
	}
	var retried atomic.Uint64
	inputs.answerRetry = codebaseAnswerRetry(cost.costCap, inputs.spending, &retried)
	member, ok := runLocalModelReviewMember(ctx, execution, options, inputs, options.specialist, false)
	if member.open != nil {
		closeMember(inputs, &member)
		inputs.chatGPT.finish(execution)
	}
	held := spending.Sum(cost.reservation, retried.Load())
	spent, known := runCost(member.result, member.spent)
	if member.spent.RequestsSent == 0 {
		spent, known = 0, true
	}
	cost.costCap.Settle(held, spent, known)
	inputs.spending.release(held)
	if !ok {
		return 1
	}
	result := localreview.WithReviewConfig(member.result, reviewConfigOf(ctx))
	reviewProgressOf(ctx).finish()
	if member.partialCheckout {
		fmt.Fprintln(stderr, partialCheckoutHint)
	}
	inputs.spending.finish()
	return writeLocalModelResultWithOptions(options.format, options.exitPolicy, options.renderOptions(), result, stdout, stderr)
}
