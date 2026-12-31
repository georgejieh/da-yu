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
	"github.com/georgejieh/da-yu/internal/evidence"
	"github.com/georgejieh/da-yu/internal/fileauthority"
	"github.com/georgejieh/da-yu/internal/filelock"
	"github.com/georgejieh/da-yu/internal/gateway"
	"github.com/georgejieh/da-yu/internal/provider"
	"github.com/georgejieh/da-yu/internal/review"
	"github.com/georgejieh/da-yu/internal/reviewapp"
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
	// summaryWriteLockName is held in the setup folder while a summary is
	// estimated or written.
	summaryWriteLockName = "summary-write.lock"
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
	// capAdvice is how to go on under a higher cost cap, given in dollars.
	capAdvice func(need string) string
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
	o := summaryOptions{commit: "HEAD", format: "text", capAdvice: func(need string) string { return "run it again with --max-cost " + need + " or more" }}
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
	p, code := prepareCodebaseSummary(ctx, w, repo, o, stderr)
	defer p.close()
	if code != 0 {
		return code
	}
	if !startConsent(ctx, w, reviewChecksInput, o.maxCostSet, p.estimate.CostsNothing()) {
		return 2
	}
	if code := p.run(); code != 0 {
		return code
	}
	return writeSummary(stdout, stderr, o.format, p.record)
}

// codebaseSummaryRun is a summary that prepareCodebaseSummary planned and
// estimated, before and after it is written.
type codebaseSummaryRun struct {
	ctx     context.Context
	w       *initWizard
	repo    repositorySetup
	options summaryOptions
	stderr  io.Writer
	closers []func()
	// problem is why the summary was refused or stopped, and problemCost the
	// part of it that says what was spent.
	problem, problemCost string

	steering summarySteering
	facts    review.CodebaseSummaryFacts
	files    *summaryFiles
	parsed   localModelReviewOptions
	inputs   localModelReviewInputs
	budget   summaryBudget

	requests []summaryRequest
	estimate spending.Estimate
	costCap  *spending.Cap
	// record is the summary: planned, then with what was sent and answered.
	// costKnown says its cost is exact.
	record    reviewcontext.SummaryRecord
	costKnown bool
}

// close releases what the summary holds, the write lock among it.
func (p *codebaseSummaryRun) close() {
	for _, release := range slices.Backward(p.closers) {
		release()
	}
	p.closers = nil
}

func (p *codebaseSummaryRun) refuse(code int, text string) int {
	p.problem = text
	p.w.say("  %s %s", p.w.bad, text)
	return code
}

// fail is codebaseFail for a summary that could not be prepared.
func (p *codebaseSummaryRun) fail(code int, format string, values ...any) int {
	text := fmt.Sprintf(format, values...)
	p.problem = text + ". Nothing was sent."
	return codebaseFail(p.w.out, code, "%s", text)
}

// prepareCodebaseSummary plans and estimates a summary and sends nothing. It
// prints on w what the summary sends and costs. A code other than 0 is a
// refusal. The setup's summary-write.lock is held from before the commit is
// read until the caller closes the summary, which it must do also after a
// refusal, so that two writers never both spend.
func prepareCodebaseSummary(ctx context.Context, w *initWizard, repo repositorySetup, o summaryOptions, stderr io.Writer) (*codebaseSummaryRun, int) {
	p := &codebaseSummaryRun{ctx: ctx, w: w, repo: repo, options: o, stderr: stderr, costKnown: true}
	refuse := func(code int, text string) (*codebaseSummaryRun, int) { return p, p.refuse(code, text) }
	fail := func(code int, format string, values ...any) (*codebaseSummaryRun, int) {
		return p, p.fail(code, format, values...)
	}
	checkout := w.checkout
	if sayMissingReviewKeys(w, repo.setup) {
		return p, 3
	}
	s, err := openIndexSessionAt(ctx, checkout, repo.directory)
	if err != nil {
		return fail(1, "%v", err)
	}
	p.closers = append(p.closers, s.close)
	revision, err := s.commit(ctx, o.commit)
	if err != nil {
		return fail(2, "--commit: %v", err)
	}
	lock, err := filelock.Acquire(filepath.Join(repo.directory, summaryWriteLockName))
	switch {
	case errors.Is(err, filelock.ErrLocked):
		return refuse(2, "Another codebase summary with this setup is being estimated or written, or waits for its answer in a terminal. Nothing was sent. Try again when it has ended.")
	case err != nil:
		return refuse(1, fmt.Sprintf("The lock of this setup's codebase summaries could not be taken (%v). Nothing was sent.", err))
	}
	p.closers = append(p.closers, func() { _ = lock.Close() })
	source, err := readCommitFacts(ctx, s, revision, stderr)
	var ignored *codebaseplan.IgnoreNotAppliedError
	if errors.As(err, &ignored) {
		return refuse(2, ignored.Error()+" Nothing was sent.")
	}
	if err != nil {
		return fail(1, "%v", err)
	}
	commit := revision.Digest()
	steering, err := readSummarySteering(ctx, checkout, commit)
	if err != nil {
		return refuse(2, err.Error()+". Nothing was sent.")
	}
	record, err := newSummaryRecord(commit, source.facts, steering)
	if err != nil {
		return fail(1, "%v", err)
	}
	facts := source.ranked()

	parsed, repository, err := codebaseRequestOptions(repo.template)
	switch {
	case errors.Is(err, errReviewInvestigates):
		return refuse(2, "This setup's review runs as an investigation or with retained memory, which a summary does not support. Nothing was sent.")
	case err != nil:
		return refuse(2, "This setup's review settings cannot be used for a summary (for example a --timeout over 15m). Nothing was sent.")
	}
	prepare, cancel := wallclock.WithTimeout(ctx, parsed.timeout)
	p.closers = append(p.closers, cancel)
	inputs, status := prepareLocalModelReview(prepare, &parsed, repository, evidence.RevisionIdentity{}, evidence.RevisionIdentity{}, stderr)
	tokensPath, tokens := inputs.tokensPath, inputs.tokens
	p.closers = append(p.closers, func() { saveTokenRatios(ctx, tokensPath, tokens) })
	switch {
	case ctx.Err() != nil:
		return refuse(3, "The summary was stopped before anything was sent.")
	case status != "":
		return refuse(summaryUnstartedCode(status), "The summary could not be prepared. Nothing was sent.")
	}
	routes, budget, ok := finderRequestBudget(inputs)
	if !ok {
		return refuse(1, "This setup has no finder route to send the summary to. Nothing was sent.")
	}

	files := newSummaryFiles(ctx, s, source.graph, source.kinds, steering.content)
	lists := readSummaryLists(files, source.repository)
	moduleOf := summaryModuleOf(facts.Modules)
	newScope := func() (audit.ReviewScope, error) { return newRunScope(parsed, "local-") }
	requests, scope, err := planSummary(facts, lists, moduleOf, summaryCodebaseInput{steering: steering.text, note: o.note}, budget, newScope)
	switch {
	case errors.Is(err, errSummaryDoesNotFit):
		return refuse(1, "The facts of the codebase alone do not fit the context of the smallest finder route, so no summary can be asked for. Nothing was sent.")
	case err != nil:
		return refuse(1, "The summary request could not be built. Nothing was sent.")
	}
	record.Scope = scope
	for _, r := range requests {
		addSummaryCut(&record.Cut.CodebaseSummaryCounts, r.cut)
	}
	if skeleton, err := json.MarshalIndent(record, "", "  "); err != nil || len(skeleton)+maxSummaryRecordSectionsBytes > fileauthority.MaxProtectedWriteBytes {
		return refuse(1, "The summary would be too large to keep, so it was not asked for. Nothing was sent.")
	}

	estimate := priceSummary(requests, routes, inputs.policy.Budget())
	costCap := spending.CapFor(estimate, o.maxCostMicroUSD, o.maxCostSet)
	w.say("  Summarizing the codebase at %s. A summary sends the codebase facts, signatures, documents and entry points to %s.", initShort(commit), repo.setup.destination())
	for _, line := range (spending.EstimateView{Subject: summarySubject(requests, record.Scope), Estimate: estimate, Cap: costCap, Given: o.maxCostSet, CapFlag: "--max-cost"}).Lines() {
		w.say("  %s", line)
	}
	if text := summaryCutText(record.Cut); text != "" {
		w.say("  Left out of the requests: %s.", text)
	}
	p.steering, p.facts, p.files, p.parsed, p.inputs, p.budget = steering, facts, files, parsed, inputs, budget
	p.requests, p.estimate, p.costCap, p.record = requests, estimate, costCap, record
	if first := requests[0].cost.Reserved; !costCap.Allows(first) {
		limit, _ := costCap.Limit()
		return refuse(2, fmt.Sprintf("The first request may cost up to %s, which could pass the cost cap of %s. Nothing was sent. To continue, give --max-cost %s or more.", spending.FormatUSD(first), spending.FormatUSD(limit), strings.TrimPrefix(spending.FormatUSD(first), "$")))
	}
	return p, 0
}

// run sends the summary's requests and keeps the summary. A code other than 0
// means that no summary was kept; the record then counts what was sent.
func (p *codebaseSummaryRun) run() int {
	ctx, w, stderr, inputs, parsed, costCap, requests, record := p.ctx, p.w, p.stderr, p.inputs, p.parsed, p.costCap, p.requests, &p.record
	refuse := p.refuse
	w.say("  Asking for the summary. This can take a few minutes; press Ctrl-C to stop.")

	// Every request is sized at the ratios the estimate priced.
	inputs.tokens = inputs.budgetTokens.Pinned(inputs.tokens)
	inputs.spending = newReviewSpending(inputs, parsed, stderr)
	if inputs.spending != nil {
		inputs.spending.strict = true
		defer inputs.spending.releaseAll()
	}
	inputs.chatGPT = newPlanReview(inputs, stderr)
	var retried atomic.Uint64
	var retryRefused atomic.Bool
	inputs.answerRetry = notingRefusal(codebaseAnswerRetry(costCap, inputs.spending, &retried), &retryRefused)
	session, closeSession, status, err := openCodebaseSession(ctx, parsed, inputs)
	if status != "" {
		return refuse(summaryUnstartedCode(status), "The summary could not be prepared. Nothing was sent.")
	}
	if err != nil {
		return refuse(1, "The model session could not be opened. Nothing was sent.")
	}
	defer closeSession()

	var parts []review.CodebaseSummaryPart
	var final localreview.CodebaseSummaryResult
	// stopped says why the summary stopped after done requests and what
	// they spent.
	stopped := func(code, done int, why string) int {
		spent, exact := costCap.Spent()
		upTo := ""
		if !exact {
			upTo = "up to "
		}
		p.problemCost = fmt.Sprintf(" (%s%s spent)", upTo, spending.FormatUSD(spent))
		return refuse(code, fmt.Sprintf("%s Stopped after %d of %d requests%s; no summary was kept.", why, done, len(requests), p.problemCost))
	}
	for i, r := range requests {
		if r.kind == review.CodebaseSummaryMerge {
			if len(parts) == 0 {
				return stopped(1, i, fmt.Sprintf("No module summary kept a statement (%s), so the merge was not sent.", summaryDropReasons(record.DroppedStatements, record.SecretStatements)))
			}
			input := review.CodebaseSummaryInput{Scope: review.CodebaseSummaryMerge, Facts: summaryMergeFacts(p.facts), Parts: parts, SteeringFile: p.steering.text, Note: p.options.note}
			if r.request, err = composeMerge(r.scope.Identity(), input, p.budget); err != nil {
				return stopped(1, i, "The merge request could not be built.")
			}
			record.Cut.Statements += r.request.NotListed().Statements
		}
		reservation := r.cost.Reserved
		if why := reserveSummaryRequest(ctx, inputs, costCap, reservation, p.options.capAdvice); why != "" {
			return stopped(3, i, why)
		}
		before := retried.Load()
		retryRefused.Store(false)
		result, sendErr := session.SummarizeCodebase(ctx, r.scope, r.request, p.files.lines, p.files)
		held := spending.Sum(reservation, retried.Load()-before)
		spent, spentKnown := codebaseRequestCost(result.Spend)
		costCap.Settle(held, spent, spentKnown)
		inputs.spending.recordCost(r.scope.ReviewRunID(), result.Spend, spent, spentKnown)
		inputs.spending.release(held)
		inputs.chatGPT.finish(ctx)
		record.RequestsSent += int(result.Spend.RequestsSent + result.Spend.Plan.RequestsSent)
		record.CostMicroUSD = spending.Sum(record.CostMicroUSD, spent)
		p.costKnown = p.costKnown && spentKnown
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
				record.Scope.Empty = append(record.Scope.Empty, p.facts.Modules[r.module].Root)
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
	record.WrittenAt, record.UsageKnown = spendingNow().UTC().Truncate(time.Second), p.costKnown
	record.Sections = reviewcontext.SummaryRecordSections(final.Summary)
	encoded, err := json.MarshalIndent(record, "", "  ")
	if err == nil {
		err = keepCodebaseSummary(ctx, p.repo.directory, record.Commit, append(encoded, '\n'))
	}
	if err != nil {
		p.problemCost = " " + reviewapp.SentText(record.RequestsSent, record.CostMicroUSD, p.costKnown)
		return refuse(1, fmt.Sprintf("The summary could not be kept: %v.%s", err, p.problemCost))
	}
	return 0
}

// newSummaryRecord is the record of a summary of commit before its requests
// are planned.
func newSummaryRecord(commit string, facts review.CodebaseSummaryFacts, steering summarySteering) (reviewcontext.SummaryRecord, error) {
	factsDigest, err := reviewcontext.FactsDigest(facts)
	if err != nil {
		return reviewcontext.SummaryRecord{}, fmt.Errorf("the facts of the commit could not be encoded: %w", err)
	}
	modulesDigest, err := reviewcontext.ModulesDigest(facts)
	if err != nil {
		return reviewcontext.SummaryRecord{}, fmt.Errorf("the modules of the commit could not be encoded: %w", err)
	}
	return reviewcontext.SummaryRecord{
		Contract:       reviewcontext.SummaryRecordContract,
		SchemaVersion:  reviewcontext.SummaryRecordVersion,
		Commit:         commit,
		FactsDigest:    factsDigest,
		ModulesDigest:  modulesDigest,
		SteeringDigest: reviewcontext.SteeringDigest(steering.files),
		Cut:            reviewcontext.SummaryRecordCut{SteeringBytes: steering.cut},
		Sections:       []reviewcontext.SummaryRecordSection{},
	}, nil
}

// priceSummary prices each request on routes and returns the estimate of
// them all.
func priceSummary(requests []summaryRequest, routes localreview.EstimatedRoutes, declared provider.ModelCostBudget) spending.Estimate {
	var estimate spending.Estimate
	for i := range requests {
		requests[i].cost = spending.PriceRequest(routes.Routes, requests[i].size, declared)
		estimate.Add(requests[i].cost, true)
		estimate.LargestRunMicroUSD = max(estimate.LargestRunMicroUSD, requests[i].cost.Reserved)
	}
	return estimate
}

// reserveSummaryRequest reserves a request's most cost against the cost cap
// and the keys' spending limits. It returns why the request cannot be sent,
// with nothing left reserved, or "".
func reserveSummaryRequest(ctx context.Context, inputs localModelReviewInputs, costCap *spending.Cap, reservation uint64, capAdvice func(string) string) string {
	if !costCap.Reserve(reservation) {
		limit, _ := costCap.Limit()
		spent, _ := costCap.Spent()
		need := strings.TrimPrefix(spending.FormatUSD(spending.Sum(spent, costCap.Held(), reservation)), "$")
		return fmt.Sprintf("The next request may cost up to %s, which could pass the cost cap of %s; %s.", spending.FormatUSD(reservation), spending.FormatUSD(limit), capAdvice(need))
	}
	if refused := inputs.spending.reserve(reservation); refused != nil {
		inputs.spending.say(refused...)
		costCap.Settle(reservation, 0, true)
		return "The next request could reach a key's spending limit."
	}
	if inputs.chatGPT.refuse(ctx) {
		costCap.Settle(reservation, 0, true)
		inputs.spending.release(reservation)
		return "The ChatGPT plan is paused."
	}
	return ""
}

// writeSummary prints a kept summary in format.
func writeSummary(stdout, stderr io.Writer, format string, record reviewcontext.SummaryRecord) int {
	switch format {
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
	whole, full, err := composeSummary(scope.Identity(), base, lists, budget)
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
		request, _, err := composeSummary(scope.Identity(), input, lists.within(module, moduleOf), budget)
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
	_, over := gateway.RouteContextShortfallOf(err)
	var secret review.CodebaseSecretError
	switch {
	case ctx.Err() != nil && !over:
		return 3, "The summary was stopped."
	case errors.As(err, &secret):
		return 3, fmt.Sprintf("The secret scan found a secret in the %s; that request was not sent.", strings.Join(secret.Kinds, ", "))
	case errors.Is(err, review.ErrInvalidCodebaseSummaryAnswer):
		return 1, "The model's answer was not a usable summary, also when asked again."
	}
	code, why := codebaseRequestFailure(err)
	return code, strings.ToUpper(why[:1]) + why[1:]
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

// summarySteering is what steers a summary of a commit: the files, the
// steering file's content, its text as a request carries it and the bytes
// cut off that text.
type summarySteering struct {
	files   []reviewcontext.SteeringFile
	content []byte
	text    string
	cut     int
}

// readSummarySteering reads what steers a summary of commit.
func readSummarySteering(ctx context.Context, checkout, commit string) (summarySteering, error) {
	files, err := summarySteeringFiles(ctx, checkout, commit)
	if err != nil {
		return summarySteering{}, err
	}
	content, _, err := readCommitBlob(ctx, checkout, commit, summarySteeringPath)
	if err != nil {
		return summarySteering{}, fmt.Errorf("%s cannot be read at %s: %w", summarySteeringPath, initShort(commit), err)
	}
	text, cut, ok := summarySteeringText(content)
	if !ok {
		return summarySteering{}, errors.New(summarySteeringPath + " is not plain text: it holds a control character or is not UTF-8")
	}
	return summarySteering{files: files, content: content, text: text, cut: cut}, nil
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
	keepNewestFiles(folder, name, summaryRecordName, maxSummaryRecords)
	return nil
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

// summaryModulesText says how many modules a summary was written from, or is
// empty for one of the whole codebase at once.
func summaryModulesText(r reviewcontext.SummaryRecord) string {
	if r.Scope.Kind != reviewcontext.SummaryScopeModules {
		return ""
	}
	return fmt.Sprintf("Written from the summaries of %d module%s; %d left out.", len(r.Scope.Modules), initPlural(len(r.Scope.Modules)), len(r.Scope.LeftOut))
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
	if text := summaryModulesText(r); text != "" {
		fmt.Fprintln(&b, text)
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
	if text := summaryModulesText(r); text != "" {
		fmt.Fprintf(&b, "\n%s\n", text)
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
