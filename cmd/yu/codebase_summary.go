package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/georgejieh/da-yu/audit"
	"github.com/georgejieh/da-yu/codebaseplan"
	modelhandler "github.com/georgejieh/da-yu/handlers/model"
	"github.com/georgejieh/da-yu/internal/evidence"
	"github.com/georgejieh/da-yu/internal/fileauthority"
	"github.com/georgejieh/da-yu/internal/gateway"
	"github.com/georgejieh/da-yu/internal/review"
	"github.com/georgejieh/da-yu/internal/wallclock"
	"github.com/georgejieh/da-yu/localreview"
	"github.com/georgejieh/da-yu/repoarch"
	"github.com/georgejieh/da-yu/reviewcontext"
	"github.com/georgejieh/da-yu/spending"
)

// `yu codebase summary` asks the finder model for a summary of a commit of
// the checkout: one request with the commit's facts, steering file, note,
// signatures, documents and entry points when they fit the smallest finder
// route's context, and otherwise one request per top-ranked module and one
// that merges their checked summaries. It prints the estimate and asks
// before it sends anything, keeps the summary in the setup folder and
// prints it.

const (
	summarySteeringPath = review.SummarySteeringPath
	summaryIgnorePath   = repoarch.IgnorePath
	summaryFolder       = "codebase"
	summaryLockName     = "summary.lock"
	// maxSummaryRecords is how many summaries the setup folder keeps.
	maxSummaryRecords = 4
	// maxSummaryRecordSectionsBytes bounds the sections of a record: an
	// answer has at most 24 statements of 240 characters with 4 citations,
	// each a label and a path of the facts, under 1 MiB as indented JSON
	// with every character escaped.
	maxSummaryRecordSectionsBytes = 1 << 20
	// summaryExpectedStatementBytes is the length an estimate expects of
	// each statement of a module summary, one per section.
	summaryExpectedStatementBytes = 160
)

var (
	errSummaryBusy = errors.New("another yu codebase summary is keeping its summary")
	// summaryRecordName matches the file of a kept summary.
	summaryRecordName = regexp.MustCompile(`^summary-[0-9a-f]{12}\.json$`)
	// summaryCeiling is the input bytes each request may take, from the
	// finder routes; tests force a smaller one.
	summaryCeiling = func(routes localreview.EstimatedRoutes) uint64 { return routes.Least }
)

type summaryOptions struct {
	commit, directory, note, format string
	maxCostMicroUSD                 uint64
	maxCostSet                      bool
}

// summaryRequest is a request the summary sends: the whole codebase, one
// module (module is its index) or the merge of the module summaries, with
// what it left out of its lists and its price.
type summaryRequest struct {
	scope   audit.ReviewScope
	kind    string
	module  int
	request review.CodebaseSummaryRequest
	cut     review.CodebaseSummaryCounts
	size    spending.RequestSize
	cost    spending.RequestCost
}

func writeCodebaseSummaryUsage(w io.Writer) {
	fmt.Fprintln(w, "usage: yu codebase summary [--commit REF] [--directory PATH] [--note TEXT] [--max-cost USD] [--format text|markdown|json]   (a summary of the codebase written by the finder model; see docs/codebase.md)")
}

func parseCodebaseSummary(args []string, stdout, stderr io.Writer) (summaryOptions, int, bool) {
	o := summaryOptions{commit: "HEAD", format: "text"}
	var maxCost string
	flags := flag.NewFlagSet("yu codebase summary", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&o.commit, "commit", "HEAD", "")
	flags.StringVar(&o.directory, "directory", "", "")
	flags.StringVar(&o.note, "note", "", "")
	flags.StringVar(&maxCost, "max-cost", "", "")
	flags.StringVar(&o.format, "format", "text", "")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 {
		if errors.Is(err, flag.ErrHelp) {
			writeCodebaseSummaryUsage(stdout)
			return o, 0, true
		}
		writeCodebaseSummaryUsage(stderr)
		return o, 2, true
	}
	if o.format != "text" && o.format != "markdown" && o.format != "json" {
		return o, codebaseFail(stderr, 2, "summary: --format must be text, markdown or json"), true
	}
	flags.Visit(func(f *flag.Flag) { o.maxCostSet = o.maxCostSet || f.Name == "max-cost" })
	if o.maxCostSet {
		micro, err := spending.ParseUSD(maxCost)
		if err != nil || micro > spending.MaxLimitMicroUSD {
			return o, codebaseFail(stderr, 2, "summary: --max-cost: give the most the summary may spend in US dollars, at most %s, with at most two decimals, such as 2 or 0.50.", spending.FormatUSD(spending.MaxLimitMicroUSD)), true
		}
		o.maxCostMicroUSD = micro
	}
	if o.note != "" {
		note, err := readReviewNote(o.note, "")
		if err != nil {
			return o, codebaseFail(stderr, 2, "summary: %v", err), true
		}
		o.note = note
	}
	return o, 0, false
}

func runCodebaseSummary(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	o, code, done := parseCodebaseSummary(args, stdout, stderr)
	if done {
		return code
	}
	checkout, err := findRepositoryCheckout(ctx)
	if err != nil {
		return codebaseFail(stderr, 1, "this folder is not inside a Git checkout (or git is not installed)")
	}
	dir := discoverSetupDirectory(ctx, checkout)
	if o.directory != "" {
		if dir, err = initValidateDirectory(o.directory); err != nil {
			return codebaseFail(stderr, 1, "--directory: %v", err)
		}
	}
	repo, problem := reviewSetup(ctx, checkout, dir)
	if problem != nil {
		return commandFail(stderr, problem.code, "codebase summary", problem.text, problem.next...)
	}
	w := latestReviewPrinter(ctx, stderr, checkout)
	w.say("%s", w.style.paint(initToneHeading, "Da Yu · summarize the codebase"))
	refuse := func(code int, text string) int {
		w.say("  %s %s", w.bad, text)
		return code
	}
	if sayMissingReviewKeys(w, repo.setup) {
		return 3
	}
	s, err := openIndexSessionAt(ctx, checkout, repo.directory)
	if err != nil {
		return codebaseFail(stderr, 1, "%v", err)
	}
	defer s.close()
	revision, err := s.commit(ctx, o.commit)
	if err != nil {
		return codebaseFail(stderr, 2, "--commit: %v", err)
	}
	graph, err := s.ensureIndexed(ctx, revision, stderr)
	if err != nil {
		return codebaseFail(stderr, 1, "%v", err)
	}
	limits := repoarch.DefaultLimits()
	in, err := commitMapInput(ctx, s, graph, limits)
	if err != nil {
		return codebaseFail(stderr, 1, "a file of the commit could not be read: %v", err)
	}
	m := repoarch.Build(in, limits)
	kinds, notApplied := repoarch.AreaKinds(in, limits)
	if len(notApplied) > 0 {
		return refuse(2, (&codebaseplan.IgnoreNotAppliedError{Reasons: notApplied}).Error()+" Nothing was sent.")
	}
	conventions, err := commitConventions(ctx, s, graph)
	if err != nil {
		return codebaseFail(stderr, 1, "a file of the commit could not be read: %v", err)
	}
	commit := revision.Digest()
	steeringFiles, err := summarySteeringFiles(ctx, checkout, commit)
	if err != nil {
		return refuse(2, err.Error()+". Nothing was sent.")
	}
	steeringContent, _, err := readCommitBlob(ctx, checkout, commit, summarySteeringPath)
	if err != nil {
		return refuse(2, fmt.Sprintf("%s cannot be read at %s: %v. Nothing was sent.", summarySteeringPath, initShort(commit), err))
	}
	steering, steeringCut, ok := summarySteeringText(steeringContent)
	if !ok {
		return refuse(2, summarySteeringPath+" is not plain text: it holds a control character or is not UTF-8. Nothing was sent.")
	}
	mapFacts := reviewcontext.SummaryFacts(m, conventions)
	factsDigest, err := reviewcontext.FactsDigest(mapFacts)
	if err != nil {
		return codebaseFail(stderr, 1, "the facts of the commit could not be encoded: %v", err)
	}
	modulesDigest, err := reviewcontext.ModulesDigest(mapFacts)
	if err != nil {
		return codebaseFail(stderr, 1, "the modules of the commit could not be encoded: %v", err)
	}
	facts := rankedSummaryFacts(mapFacts, repoarch.RankModules(m))

	command := latestReviewCommand(repo.template, "HEAD", "HEAD", latestReviewOptions{})
	parsed, repository, _, _, err := parseLocalModelReview(command[3:])
	if err != nil {
		return refuse(2, "This setup's review settings cannot be used for a summary (for example a --timeout over 15m). Nothing was sent.")
	}
	if parsed.investigation != "" || parsed.retainedMemory != "" {
		return refuse(2, "This setup's review runs as an investigation or with retained memory, which a summary does not support. Nothing was sent.")
	}
	parsed.codebase, parsed.summary, parsed.repositoryChecks, parsed.modelChecks = true, true, false, false
	prepare, cancel := wallclock.WithTimeout(ctx, parsed.timeout)
	defer cancel()
	inputs, status := prepareLocalModelReview(prepare, &parsed, repository, evidence.RevisionIdentity{}, evidence.RevisionIdentity{}, stderr)
	defer saveTokenRatios(ctx, inputs.tokensPath, inputs.tokens)
	switch {
	case ctx.Err() != nil:
		return refuse(3, "The summary was stopped before anything was sent.")
	case status != "":
		return refuse(summaryUnstartedCode(status), "The summary could not be prepared. Nothing was sent.")
	}
	routes := localreview.EstimateFinderRoutes(inputs.inventory, inputs.policy, inputs.budgetTokens)
	budget := summaryBudget{bytes: summaryCeiling(routes), transport: inputs.policy.ModelRequestTransport(inputs.inventory.Candidates())}
	if len(routes.Routes) == 0 || budget.bytes == 0 {
		return refuse(1, "This setup has no finder route to send the summary to. Nothing was sent.")
	}

	files := newSummaryFiles(ctx, s, graph, kinds, steeringContent)
	lists := readSummaryLists(files, m)
	moduleOf := summaryModuleOf(facts.Modules)
	newScope := func() (audit.ReviewScope, error) { return newSummaryScope(parsed) }
	requests, scope, err := planSummary(facts, lists, moduleOf, summaryCodebaseInput{steering: steering, note: o.note}, budget, newScope)
	switch {
	case errors.Is(err, errSummaryDoesNotFit):
		return refuse(1, "The facts of the codebase alone do not fit the context of the smallest finder route, so no summary can be asked for. Nothing was sent.")
	case err != nil:
		return refuse(1, "The summary request could not be built. Nothing was sent.")
	}
	record := reviewcontext.SummaryRecord{
		Contract:       reviewcontext.SummaryRecordContract,
		SchemaVersion:  reviewcontext.SummaryRecordVersion,
		Commit:         commit,
		FactsDigest:    factsDigest,
		ModulesDigest:  modulesDigest,
		SteeringDigest: reviewcontext.SteeringDigest(steeringFiles),
		Scope:          scope,
		Cut:            reviewcontext.SummaryRecordCut{SteeringBytes: steeringCut},
		Sections:       []reviewcontext.SummaryRecordSection{},
	}
	for _, r := range requests {
		addSummaryCut(&record.Cut.CodebaseSummaryCounts, r.cut)
	}
	if skeleton, err := json.MarshalIndent(record, "", "  "); err != nil || len(skeleton)+maxSummaryRecordSectionsBytes > fileauthority.MaxProtectedWriteBytes {
		return refuse(1, "The summary would be too large to keep, so it was not asked for. Nothing was sent.")
	}

	declared := inputs.policy.Budget()
	var estimate spending.Estimate
	for i := range requests {
		requests[i].cost = spending.PriceRequest(routes.Routes, requests[i].size, declared)
		estimate.Add(requests[i].cost, true)
		estimate.LargestRunMicroUSD = max(estimate.LargestRunMicroUSD, requests[i].cost.Reserved)
	}
	costCap := spending.CapFor(estimate, o.maxCostMicroUSD, o.maxCostSet)
	w.say("  Summarizing the codebase at %s. A summary sends the codebase facts, signatures, documents and entry points to %s.", initShort(commit), repo.setup.destination())
	for _, line := range (spending.EstimateView{Subject: summarySubject(requests, record.Scope), Estimate: estimate, Cap: costCap, Given: o.maxCostSet, CapFlag: "--max-cost"}).Lines() {
		w.say("  %s", line)
	}
	if text := summaryCutText(record.Cut); text != "" {
		w.say("  Left out of the requests: %s.", text)
	}
	if first := requests[0].cost.Reserved; !costCap.Allows(first) {
		limit, _ := costCap.Limit()
		return refuse(2, fmt.Sprintf("The first request may cost up to %s, which could pass the cost cap of %s. Nothing was sent. To continue, give --max-cost %s or more.", spending.FormatUSD(first), spending.FormatUSD(limit), strings.TrimPrefix(spending.FormatUSD(first), "$")))
	}
	if !startConsent(ctx, w, reviewChecksInput, o.maxCostSet, estimate.CostsNothing()) {
		return 2
	}
	w.say("  Asking for the summary. This can take a few minutes; press Ctrl-C to stop.")

	// Every request is sized at the ratios the estimate priced.
	inputs.tokens = inputs.budgetTokens.Pinned(inputs.tokens)
	inputs.spending = newReviewSpending(inputs, parsed, stderr)
	if inputs.spending != nil {
		inputs.spending.strict = true
	}
	inputs.chatGPT = newPlanReview(inputs, stderr)
	var retried atomic.Uint64
	var retryRefused atomic.Bool
	retry := codebaseAnswerRetry(costCap, inputs.spending, &retried)
	inputs.answerRetry = func(reserved uint64) bool {
		allowed := retry(reserved)
		retryRefused.Store(!allowed)
		return allowed
	}
	sessionOptions, closeScan, status := memberSessionOptions(ctx, parsed, inputs)
	if status != "" {
		return refuse(summaryUnstartedCode(status), "The summary could not be prepared. Nothing was sent.")
	}
	session, err := localreview.NewTargetSession(sessionOptions, review.ContextSpecialist{})
	if err != nil {
		_ = errors.Join(sessionOptions.ObjectsRoot.Close(), closeScan())
		return refuse(1, "The model session could not be opened. Nothing was sent.")
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), localModelCleanupTimeout(parsed.timeout))
		defer stop()
		_ = errors.Join(session.Close(cleanup), closeScan())
	}()

	var parts []review.CodebaseSummaryPart
	var final localreview.CodebaseSummaryResult
	known := true
	// stopped says why the summary stopped after done requests and what
	// they spent.
	stopped := func(code, done int, why string) int {
		spent, exact := costCap.Spent()
		upTo := ""
		if !exact {
			upTo = "up to "
		}
		return refuse(code, fmt.Sprintf("%s Stopped after %d of %d requests (%s%s spent); no summary was kept.", why, done, len(requests), upTo, spending.FormatUSD(spent)))
	}
	for i, r := range requests {
		if r.kind == review.CodebaseSummaryMerge {
			if len(parts) == 0 {
				return stopped(1, i, fmt.Sprintf("No module summary kept a statement (%s), so the merge was not sent.", summaryDropReasons(record.DroppedStatements, record.SecretStatements)))
			}
			input := review.CodebaseSummaryInput{Scope: review.CodebaseSummaryMerge, Facts: summaryMergeFacts(facts), Parts: parts, SteeringFile: steering, Note: o.note}
			if r.request, err = composeMerge(r.scope.Identity(), input, budget); err != nil {
				return stopped(1, i, "The merge request could not be built.")
			}
			record.Cut.Statements += r.request.NotListed().Statements
		}
		reservation := r.cost.Reserved
		if !costCap.Reserve(reservation) {
			limit, _ := costCap.Limit()
			spent, _ := costCap.Spent()
			need := strings.TrimPrefix(spending.FormatUSD(spending.Sum(spent, costCap.Held(), reservation)), "$")
			return stopped(3, i, fmt.Sprintf("The next request may cost up to %s, which could pass the cost cap of %s; run it again with --max-cost %s or more.", spending.FormatUSD(reservation), spending.FormatUSD(limit), need))
		}
		if !inputs.spending.reserve(reservation) {
			costCap.Settle(reservation, 0, true)
			return stopped(3, i, "The next request could reach a key's spending limit.")
		}
		if inputs.chatGPT.refuse(ctx) {
			costCap.Settle(reservation, 0, true)
			inputs.spending.release(reservation)
			return stopped(3, i, "The ChatGPT plan is paused.")
		}
		before := retried.Load()
		retryRefused.Store(false)
		result, sendErr := session.SummarizeCodebase(ctx, r.scope, r.request, files.lines, files)
		held := spending.Sum(reservation, retried.Load()-before)
		spent, spentKnown := result.Spend.UpperBoundMicroUSD, result.Spend.AllKnown
		if result.Spend.RequestsSent == 0 {
			spent, spentKnown = 0, true
		}
		costCap.Settle(held, spent, spentKnown)
		inputs.spending.recordCost(r.scope.ReviewRunID(), result.Spend, spent, spentKnown)
		inputs.spending.release(held)
		inputs.chatGPT.finish(ctx)
		record.RequestsSent += int(result.Spend.RequestsSent + result.Spend.Plan.RequestsSent)
		record.CostMicroUSD = spending.Sum(record.CostMicroUSD, spent)
		known = known && spentKnown
		if sendErr != nil {
			code, why := summaryFailure(ctx, sendErr)
			if retryRefused.Load() && errors.Is(sendErr, review.ErrInvalidCodebaseSummaryAnswer) {
				code, why = 3, "The model's answer was not a usable summary, and asking again could pass the cost cap or a key's spending limit."
			}
			if i == 0 && record.RequestsSent == 0 {
				return refuse(code, why+" Nothing was sent.")
			}
			return stopped(code, i, why)
		}
		if unrecorded, notRecorded := inputs.spending.unrecordedSpend(); notRecorded {
			return stopped(3, i+1, fmt.Sprintf("Spend of up to %s could not be recorded in the usage ledger.", spending.FormatUSD(unrecorded)))
		}
		record.DroppedStatements += result.Summary.DroppedStatements
		record.DroppedCitations += result.Summary.DroppedCitations
		record.SecretStatements += result.Summary.SecretStatements
		if r.kind == review.CodebaseSummaryModule {
			if summaryStatementCount(result.Summary) == 0 {
				record.Scope.Empty = append(record.Scope.Empty, facts.Modules[r.module].Root)
			} else {
				parts = append(parts, review.CodebaseSummaryPart{Module: r.module, Summary: result.Summary})
			}
		}
		final = result
	}
	if summaryStatementCount(final.Summary) == 0 {
		return stopped(1, len(requests), fmt.Sprintf("The model's answer kept no statement (%s).", summaryDropReasons(final.Summary.DroppedStatements, final.Summary.SecretStatements)))
	}
	inputs.spending.finish()
	route := final.Route.Route
	record.Model, record.Provider, record.Route = route.ModelID(), route.ProviderID(), final.Route.RecordIdentity
	record.WrittenAt, record.UsageKnown = spendingNow().UTC().Truncate(time.Second), known
	record.Sections = reviewcontext.SummaryRecordSections(final.Summary)
	encoded, err := json.MarshalIndent(record, "", "  ")
	if err == nil {
		err = keepCodebaseSummary(ctx, repo.directory, commit, append(encoded, '\n'))
	}
	if err != nil {
		return refuse(1, fmt.Sprintf("The summary could not be kept: %v.", err))
	}
	switch o.format {
	case "json":
		return writeIndexJSON(stdout, stderr, record)
	case "markdown":
		fmt.Fprint(stdout, summaryMarkdown(record))
	default:
		fmt.Fprint(stdout, summaryText(record))
	}
	return 0
}

// summaryUnstartedCode is the exit code of a summary that could not be
// prepared with status: 1 for a failure, otherwise 3.
func summaryUnstartedCode(status string) int {
	if status == "failed" {
		return 1
	}
	return 3
}

// summaryCodebaseInput is what every request of a summary carries besides
// the facts and lists.
type summaryCodebaseInput struct {
	steering, note string
}

// planSummary composes the requests of a summary within budget: one of the
// whole codebase when it leaves no listed fact and nothing for want of bytes
// out, or when there is at most one module; otherwise one per module for
// the first review.MaxSummaryParts listed modules of facts, whose modules
// are in order of rank, then one merge, priced at its expected and most
// bytes. It returns the requests in order and the scope of the summary.
func planSummary(facts review.CodebaseSummaryFacts, lists summaryLists, moduleOf func(string) int, shared summaryCodebaseInput, budget summaryBudget, newScope func() (audit.ReviewScope, error)) ([]summaryRequest, reviewcontext.SummaryRecordScope, error) {
	scope, err := newScope()
	if err != nil {
		return nil, reviewcontext.SummaryRecordScope{}, err
	}
	base := review.CodebaseSummaryInput{Scope: review.CodebaseSummaryWhole, Facts: facts, SteeringFile: shared.steering, Note: shared.note}
	whole, _, full, err := composeSummary(scope.Identity(), base, lists, budget)
	listed := summaryListedModules(facts)
	if err != nil && !errors.Is(err, errSummaryDoesNotFit) {
		return nil, reviewcontext.SummaryRecordScope{}, err
	}
	if len(listed) <= 1 || err == nil && full && summaryFactsListed(whole.NotListed()) {
		if err != nil {
			return nil, reviewcontext.SummaryRecordScope{}, err
		}
		size, err := summaryRequestBytes(whole, budget.transport)
		if err != nil {
			return nil, reviewcontext.SummaryRecordScope{}, err
		}
		request := summaryRequest{scope: scope, kind: review.CodebaseSummaryWhole, module: -1, request: whole, cut: whole.NotListed(), size: spending.RequestSize{Expected: size, Most: size}}
		return []summaryRequest{request}, reviewcontext.SummaryRecordScope{Kind: reviewcontext.SummaryScopeWhole}, nil
	}
	chosen := listed[:min(len(listed), review.MaxSummaryParts)]
	summaryScope := reviewcontext.SummaryRecordScope{Kind: reviewcontext.SummaryScopeModules}
	for i, module := range facts.Modules {
		if slices.Contains(chosen, i) {
			summaryScope.Modules = append(summaryScope.Modules, module.Root)
		} else {
			summaryScope.LeftOut = append(summaryScope.LeftOut, module.Root)
		}
	}
	var requests []summaryRequest
	var provisional []review.CodebaseSummaryPart
	for _, module := range chosen {
		if scope, err = newScope(); err != nil {
			return nil, reviewcontext.SummaryRecordScope{}, err
		}
		input := review.CodebaseSummaryInput{Scope: review.CodebaseSummaryModule, Module: module, Facts: summaryModuleFacts(facts, module, moduleOf), SteeringFile: shared.steering, Note: shared.note}
		request, _, _, err := composeSummary(scope.Identity(), input, lists.within(module, moduleOf), budget)
		if err != nil {
			return nil, reviewcontext.SummaryRecordScope{}, err
		}
		size, err := summaryRequestBytes(request, budget.transport)
		if err != nil {
			return nil, reviewcontext.SummaryRecordScope{}, err
		}
		requests = append(requests, summaryRequest{scope: scope, kind: review.CodebaseSummaryModule, module: module, request: request, cut: request.NotListed(), size: spending.RequestSize{Expected: size, Most: size}})
		provisional = append(provisional, review.CodebaseSummaryPart{Module: module, Summary: expectedModuleSummary(facts.Modules[module].Root)})
	}
	if scope, err = newScope(); err != nil {
		return nil, reviewcontext.SummaryRecordScope{}, err
	}
	merge := review.CodebaseSummaryInput{Scope: review.CodebaseSummaryMerge, Facts: summaryMergeFacts(facts), Parts: provisional, SteeringFile: shared.steering, Note: shared.note}
	expected, err := composeMerge(scope.Identity(), merge, budget)
	if err != nil {
		return nil, reviewcontext.SummaryRecordScope{}, err
	}
	size, err := summaryRequestBytes(expected, budget.transport)
	if err != nil {
		return nil, reviewcontext.SummaryRecordScope{}, err
	}
	requests = append(requests, summaryRequest{scope: scope, kind: review.CodebaseSummaryMerge, module: -1, size: spending.RequestSize{Expected: size, Most: budget.bytes}})
	return requests, summaryScope, nil
}

func rankOf(ranks []float64, module int) float64 {
	if module < len(ranks) {
		return ranks[module]
	}
	return 0
}

// rankedSummaryFacts are facts with their modules in descending order of
// ranks, ties in map order, and every module index moved with them, so that
// a request that cannot list every module lists the highest ranked.
func rankedSummaryFacts(f review.CodebaseSummaryFacts, ranks []float64) review.CodebaseSummaryFacts {
	order := make([]int, len(f.Modules))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(rankOf(ranks, b), rankOf(ranks, a)) })
	moved := make([]int, len(order))
	out := f
	out.Modules = make([]review.CodebaseModule, len(order))
	for to, from := range order {
		moved[from] = to
		out.Modules[to] = f.Modules[from]
	}
	at := func(module int) int {
		if module >= 0 && module < len(moved) {
			return moved[module]
		}
		return module
	}
	out.Edges = slices.Clone(f.Edges)
	for i := range out.Edges {
		out.Edges[i].From, out.Edges[i].To = at(out.Edges[i].From), at(out.Edges[i].To)
	}
	out.Breaches = slices.Clone(f.Breaches)
	for i := range out.Breaches {
		out.Breaches[i].From, out.Breaches[i].To = at(out.Breaches[i].From), at(out.Breaches[i].To)
	}
	out.Features = slices.Clone(f.Features)
	for i := range out.Features {
		out.Features[i].Module = at(out.Features[i].Module)
	}
	out.PublicAPI = slices.Clone(f.PublicAPI)
	for i := range out.PublicAPI {
		out.PublicAPI[i].Module = at(out.PublicAPI[i].Module)
	}
	return out
}

// summaryFactsListed reports a request that lists every module, feature and
// public API symbol.
func summaryFactsListed(notListed review.CodebaseSummaryCounts) bool {
	return notListed.Modules == 0 && notListed.Features == 0 && notListed.PublicAPI == 0
}

// expectedModuleSummary is the summary an estimate expects of the module at
// root: one statement per section citing the module.
func expectedModuleSummary(root string) review.CodebaseSummary {
	var summary review.CodebaseSummary
	for _, id := range review.CodebaseSummarySections() {
		statement := review.CodebaseSummaryStatement{Text: strings.Repeat("x", summaryExpectedStatementBytes), Cites: []review.CodebaseSummaryCitation{{Kind: review.SummaryCiteModule, Label: root}}}
		summary.Sections = append(summary.Sections, review.CodebaseSummarySection{ID: id, Statements: []review.CodebaseSummaryStatement{statement}})
	}
	return summary
}

// addSummaryCut adds what a request left out to total. The modules, owners
// and conventions every request lists are counted once.
func addSummaryCut(total *review.CodebaseSummaryCounts, c review.CodebaseSummaryCounts) {
	total.Modules, total.Owners, total.Conventions = max(total.Modules, c.Modules), max(total.Owners, c.Owners), max(total.Conventions, c.Conventions)
	total.Edges += c.Edges
	total.Boundaries += c.Boundaries
	total.Areas += c.Areas
	total.Features += c.Features
	total.PublicAPI += c.PublicAPI
	total.Signatures += c.Signatures
	total.Headings += c.Headings
	total.Excerpts += c.Excerpts
	total.EntryPoints += c.EntryPoints
	total.Statements += c.Statements
}

// newSummaryScope is the scope of one summary request.
func newSummaryScope(options localModelReviewOptions) (audit.ReviewScope, error) {
	return newRunScope(options, "local-")
}

// newRunScope is a scope whose run ID is prefix and a random nonce.
func newRunScope(options localModelReviewOptions, prefix string) (audit.ReviewScope, error) {
	nonce := make([]byte, 32)
	if _, err := rand.Read(nonce); err != nil {
		return audit.ReviewScope{}, err
	}
	return audit.NewReviewScope(options.tenant, options.repository, prefix+hex.EncodeToString(nonce))
}

// summarySteeringText is the steering file as a request carries it: line
// breaks as LF, without surrounding space, cut at its last line break
// within review.MaxSummarySteeringBytes. It returns the bytes cut off, and
// false for a file that is not UTF-8 or holds a control character other
// than a tab or a line break.
func summarySteeringText(content []byte) (string, int, bool) {
	text := strings.TrimSpace(strings.ReplaceAll(string(content), "\r\n", "\n"))
	if !utf8.ValidString(text) || strings.ContainsFunc(text, func(r rune) bool { return r != '\n' && r != '\t' && unicode.IsControl(r) }) {
		return "", 0, false
	}
	if len(text) <= review.MaxSummarySteeringBytes {
		return text, 0, true
	}
	kept := text[:review.MaxSummarySteeringBytes]
	if end := strings.LastIndexByte(kept, '\n'); end > 0 {
		kept = kept[:end]
	}
	for !utf8.ValidString(kept) {
		kept = kept[:len(kept)-1]
	}
	kept = strings.TrimSpace(kept)
	return kept, len(text) - len(kept), true
}

// summaryFailure is the exit status of a request that did not end with a
// summary, and why.
func summaryFailure(ctx context.Context, err error) (int, string) {
	if _, over := gateway.RouteContextShortfallOf(err); over {
		return 3, "The request does not fit the context of the route it was sent to."
	}
	switch {
	case ctx.Err() != nil:
		return 3, "The summary was stopped."
	case errors.Is(err, review.ErrCodebaseSummarySecret):
		return 3, fmt.Sprintf("The secret scan found a secret in the %s; that request was not sent.", strings.Join(review.CodebaseSummarySecretKinds(err), ", "))
	case errors.Is(err, modelhandler.ErrCodebaseSummaryRefused):
		return 3, "The request was refused before it was sent: the secret scan could not finish, or no route was allowed to take it."
	case errors.Is(err, modelhandler.ErrCodebaseSummaryNotAnswered):
		return 3, "The provider did not answer the request."
	case errors.Is(err, review.ErrInvalidCodebaseSummaryAnswer):
		return 1, "The model's answer was not a usable summary, also when asked again."
	case errors.Is(err, modelhandler.ErrCodebaseSummaryAnswerUnchecked):
		return 1, "The model's answer came back, but the answer scan could not check its statements for secrets."
	}
	return 1, "The request could not be sent."
}

// summaryDropReasons words the statements dropped from an answer.
func summaryDropReasons(dropped, secret int) string {
	return fmt.Sprintf("%d statement%s dropped for citations that do not check, %d for a secret", dropped, initPlural(dropped), secret)
}

// summarySubject words what a summary sends: one request, or the module
// requests and the merge.
func summarySubject(requests []summaryRequest, scope reviewcontext.SummaryRecordScope) string {
	if len(requests) == 1 {
		return fmt.Sprintf("One request of %d bytes for the whole codebase.", requests[0].size.Expected)
	}
	var modules uint64
	for _, r := range requests[:len(requests)-1] {
		modules += r.size.Expected
	}
	subject := fmt.Sprintf("The codebase does not fit one request: %d module request%s of %d bytes together, then one merge request of about %d bytes.", len(requests)-1, initPlural(len(requests)-1), modules, requests[len(requests)-1].size.Expected)
	if n := len(scope.LeftOut); n > 0 {
		subject += fmt.Sprintf(" %d module%s ranked lower or not listed %s left out.", n, initPlural(n), map[bool]string{true: "is", false: "are"}[n == 1])
	}
	return subject
}

// summaryCutText words what the requests left out, such as "3 signatures,
// 2 headings"; it is empty when nothing was.
func summaryCutText(cut reviewcontext.SummaryRecordCut) string {
	c := cut.CodebaseSummaryCounts
	var parts []string
	for _, entry := range []struct {
		n    int
		noun string
	}{{c.Modules, "module"}, {c.Edges, "import edge"}, {c.Owners, "owner"}, {c.Boundaries, "boundary rule or breach"}, {c.Areas, "area"}, {c.Features, "feature"},
		{c.PublicAPI, "public API symbol"}, {c.Conventions, "convention"}, {c.Signatures, "signature"}, {c.Headings, "heading"}, {c.Excerpts, "intent document"},
		{c.EntryPoints, "entry point"}, {c.Statements, "module summary statement"}, {cut.SteeringBytes, "byte of " + summarySteeringPath}} {
		if entry.n > 0 {
			noun := entry.noun
			if entry.n != 1 {
				noun = strings.Replace(noun, "byte of", "bytes of", 1)
				if !strings.HasPrefix(noun, "bytes of") {
					noun += "s"
				}
			}
			parts = append(parts, fmt.Sprintf("%d %s", entry.n, noun))
		}
	}
	return strings.Join(parts, ", ")
}

// summarySteeringFiles are the files that steer a summary of commit, with
// the blob each has there.
func summarySteeringFiles(ctx context.Context, checkout, commit string) ([]reviewcontext.SteeringFile, error) {
	var files []reviewcontext.SteeringFile
	for _, path := range []string{summarySteeringPath, summaryIgnorePath} {
		entry, err := commitTreeEntry(ctx, checkout, commit, path)
		if err != nil {
			return nil, fmt.Errorf("%s cannot be read at %s: %v", path, initShort(commit), err)
		}
		file := reviewcontext.SteeringFile{Path: path}
		if fields := strings.Fields(entry); len(fields) == 3 {
			file.Blob = fields[2]
		}
		files = append(files, file)
	}
	return files, nil
}

// keepCodebaseSummary writes encoded as the summary of commit in the setup
// folder dir, then removes all but the newest maxSummaryRecords summaries.
func keepCodebaseSummary(ctx context.Context, dir, commit string, encoded []byte) error {
	folder := filepath.Join(dir, summaryFolder)
	if err := ensurePrivateFolder(folder); err != nil {
		return err
	}
	lock, err := acquireWaitingLock(ctx, filepath.Join(folder, summaryLockName), errSummaryBusy)
	if err != nil {
		return err
	}
	defer lock.Close()
	name := "summary-" + shortCommit(commit) + ".json"
	if err := fileauthority.ReplaceProtectedFile(context.WithoutCancel(ctx), filepath.Join(folder, name), encoded, fileauthority.MaxProtectedWriteBytes, nil); err != nil {
		return err
	}
	pruneCodebaseSummaries(folder, name)
	return nil
}

// pruneCodebaseSummaries keeps the summary written, named written, and the
// newest of the others by write time, maxSummaryRecords in all, and
// removes the rest of folder's summaries. The caller holds the summary
// lock.
func pruneCodebaseSummaries(folder, written string) {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return
	}
	type kept struct {
		name string
		at   time.Time
	}
	var records []kept
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !summaryRecordName.MatchString(entry.Name()) || entry.Name() == written {
			continue
		}
		if info, err := entry.Info(); err == nil {
			records = append(records, kept{entry.Name(), info.ModTime()})
		}
	}
	slices.SortFunc(records, func(a, b kept) int { return cmp.Or(b.at.Compare(a.at), strings.Compare(b.name, a.name)) })
	for _, record := range records[min(len(records), maxSummaryRecords-1):] {
		_ = os.Remove(filepath.Join(folder, record.name))
	}
}

// summarySectionTitles are the section headings of a printed summary.
var summarySectionTitles = map[string]string{"overview": "Overview", "architecture": "Architecture", "data_flows": "Data flows", "domain_terms": "Domain terms",
	"conventions": "Conventions", "constraints": "Constraints", "testing_and_build": "Testing and build"}

// summaryHeader is the first line of a printed summary.
func summaryHeader(model, commit string) string {
	return "Written by " + model + " for commit " + initShort(commit) + "; model text, not checked by Da Yu beyond its citations. A citation shows the place exists, not that the statement follows from it."
}

// summaryDroppedText words the statements and citations dropped from the
// model's answers; it is empty when none was.
func summaryDroppedText(r reviewcontext.SummaryRecord) string {
	var parts []string
	if r.DroppedStatements > 0 {
		parts = append(parts, fmt.Sprintf("%d statement%s left with no citation that checks", r.DroppedStatements, initPlural(r.DroppedStatements)))
	}
	if r.DroppedCitations > 0 {
		parts = append(parts, fmt.Sprintf("%d citation%s that do%s not check", r.DroppedCitations, initPlural(r.DroppedCitations), map[bool]string{true: "es", false: ""}[r.DroppedCitations == 1]))
	}
	if r.SecretStatements > 0 {
		parts = append(parts, fmt.Sprintf("%d statement%s that held a secret", r.SecretStatements, initPlural(r.SecretStatements)))
	}
	if len(parts) == 0 {
		return ""
	}
	return "Dropped from the model's answers: " + strings.Join(parts, ", ") + "."
}

// summaryCitationText words a citation; place formats a path and lines,
// text any other repository text and word the kind.
func summaryCitationText(c reviewcontext.SummaryRecordCitation, place, text, word func(string) string) string {
	at := ""
	if c.Path != "" {
		at = fmt.Sprintf("%s:%d", c.Path, c.StartLine)
		if c.EndLine > c.StartLine {
			at += fmt.Sprintf("-%d", c.EndLine)
		}
		at = place(at)
	}
	if c.Kind == review.SummaryCiteFile {
		return at
	}
	words := word(strings.ReplaceAll(c.Kind, "_", " ")) + " " + text(c.Label)
	if at != "" {
		words += " at " + at
	}
	return words
}

// summaryText is a summary as text, its repository and model text made
// safe for a terminal.
func summaryText(r reviewcontext.SummaryRecord) string {
	var b strings.Builder
	safe := func(s string) string { return terminalText(s, 600) }
	fmt.Fprintln(&b, summaryHeader(safe(r.Model), safe(r.Commit)))
	if text := summaryDroppedText(r); text != "" {
		fmt.Fprintln(&b, text)
	}
	if r.Scope.Kind == reviewcontext.SummaryScopeModules {
		fmt.Fprintf(&b, "Written from the summaries of %d module%s; %d left out.\n", len(r.Scope.Modules), initPlural(len(r.Scope.Modules)), len(r.Scope.LeftOut))
	}
	for _, section := range r.Sections {
		if len(section.Statements) == 0 {
			continue
		}
		fmt.Fprintf(&b, "\n%s\n", summarySectionTitles[section.ID])
		for _, statement := range section.Statements {
			var cites []string
			for _, c := range statement.Cites {
				cites = append(cites, summaryCitationText(c, safe, safe, safe))
			}
			fmt.Fprintf(&b, "  - %s (%s)\n", safe(statement.Text), strings.Join(cites, "; "))
		}
	}
	return b.String()
}

// summaryMarkdown is a summary as Markdown, citations as `path:line`, its
// repository and model text made safe for a terminal first.
func summaryMarkdown(r reviewcontext.SummaryRecord) string {
	var b strings.Builder
	code := func(s string) string { return localreview.MarkdownCode(terminalText(s, 600)) }
	text := func(s string) string { return localreview.MarkdownText(terminalText(s, 600)) }
	fmt.Fprintf(&b, "%s\n", summaryHeader(code(r.Model), text(r.Commit)))
	if dropped := summaryDroppedText(r); dropped != "" {
		fmt.Fprintf(&b, "\n%s\n", dropped)
	}
	if r.Scope.Kind == reviewcontext.SummaryScopeModules {
		fmt.Fprintf(&b, "\nWritten from the summaries of %d module%s; %d left out.\n", len(r.Scope.Modules), initPlural(len(r.Scope.Modules)), len(r.Scope.LeftOut))
	}
	for _, section := range r.Sections {
		if len(section.Statements) == 0 {
			continue
		}
		fmt.Fprintf(&b, "\n## %s\n\n", summarySectionTitles[section.ID])
		for _, statement := range section.Statements {
			var cites []string
			for _, c := range statement.Cites {
				cites = append(cites, summaryCitationText(c, code, code, text))
			}
			fmt.Fprintf(&b, "- %s (%s)\n", text(statement.Text), strings.Join(cites, "; "))
		}
	}
	return b.String()
}
