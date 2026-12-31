package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/georgejieh/da-yu/codebaseplan"
	"github.com/georgejieh/da-yu/internal/reviewapp"
	"github.com/georgejieh/da-yu/spending"
)

// A front end starts a codebase review in two steps: it shows an estimate,
// then starts with the estimate's ID. The start prepares the review again
// and goes on only when it is the one estimated.

const estimateChangedText = "The review is no longer the one estimated. Nothing was sent. Get a new estimate."

// codebaseRequestProblem is why a request for a codebase review cannot run,
// or empty.
func codebaseRequestProblem(request reviewapp.ReviewRequest) string {
	switch {
	case request.ModelChecks:
		return "A codebase review asks the checker for no tests, so model-written checks cannot be chosen. Nothing was sent."
	case request.Path != "" && !filepath.IsLocal(filepath.FromSlash(request.Path)):
		return "The folder to review must be inside the repository and relative to its top folder. Nothing was sent."
	case request.MaxUnits < 0 || request.MaxUnits > codebaseplan.MaxUnitsBound:
		return fmt.Sprintf("The unit limit must be a whole number from 1 to %d. Nothing was sent.", codebaseplan.MaxUnitsBound)
	case request.EstimateID == "" && request.MaxCostMicroUSD != nil && *request.MaxCostMicroUSD > spending.MaxLimitMicroUSD:
		return "The cost cap can be at most " + spending.FormatUSD(spending.MaxLimitMicroUSD) + ". Nothing was sent."
	}
	return ""
}

// prepareServiceCodebaseReview is prepareCodebaseReview for a front end,
// whose folder is relative to checkout and which shows the figures and a
// refusal itself.
func prepareServiceCodebaseReview(ctx context.Context, checkout string, repo repositorySetup, options latestReviewOptions, notices *noticeWriter) (*codebaseReviewRun, int) {
	if options.path != "" {
		options.path = filepath.Join(checkout, filepath.FromSlash(options.path))
	}
	return prepareCodebaseReview(ctx, latestReviewPrinter(ctx, notices, checkout), latestReviewPrinter(ctx, io.Discard, checkout), repo, options, io.Discard, notices)
}

// serviceCodebaseEstimate estimates the codebase review request asks for,
// and sends nothing. It keeps the sizes of the units, so that a start that
// follows plans the same ones.
func serviceCodebaseEstimate(ctx context.Context, checkout string, request reviewapp.ReviewRequest) reviewapp.CodebaseEstimate {
	request.Kind, request.EstimateID = reviewKindCodebase, ""
	repo, options, refused := serviceReviewOptions(ctx, checkout, request)
	if refused != nil {
		problem, hint := appSetupProblem(refused, checkout)
		return reviewapp.CodebaseEstimate{Code: refused.code, Problem: problem, Hint: hint}
	}
	var lines []string
	notices := &noticeWriter{emit: func(event reviewapp.Event) { lines = append(lines, withoutCheckoutPath(event.Text, checkout)) }}
	p, code := prepareServiceCodebaseReview(ctx, checkout, repo, options, notices)
	defer p.close()
	var out reviewapp.CodebaseEstimate
	if p.costCap != nil {
		out = p.appEstimate()
	}
	out.NeedsCapMicroUSD = p.needsCap()
	switch {
	case out.NeedsCapMicroUSD > 0:
		out.Code = 2
	case code != 0:
		out.Code = code
	default:
		p.keepSizing()
		out.ID = p.estimateID()
	}
	if out.Code != 0 {
		out.Problem, out.Hint = p.appProblem()
		out.CanStartOver = strings.HasSuffix(p.problem, startOverHint)
	}
	notices.flush()
	out.Notices = lines
	return out
}

// serviceCodebaseReview runs the codebase review request estimated, or says
// why it does not start.
func serviceCodebaseReview(ctx context.Context, checkout string, repo repositorySetup, options latestReviewOptions, request reviewapp.ReviewRequest, notices *noticeWriter) reviewapp.Result {
	changed := reviewapp.Result{Code: 2, Problem: estimateChangedText, EstimateChanged: true}
	if request.EstimateID == "" {
		return changed
	}
	var known bool
	if options.maxCostMicroUSD, options.maxCostSet, known = capOfEstimate(request.EstimateID); !known {
		return changed
	}
	p, code := prepareServiceCodebaseReview(ctx, checkout, repo, options, notices)
	defer p.close()
	refused := func(code int) reviewapp.Result {
		problem, hint := p.appProblem()
		return reviewapp.Result{Code: code, Problem: problem, Hint: hint}
	}
	if code != 0 {
		return refused(code)
	}
	if p.estimateID() != request.EstimateID {
		return changed
	}
	costCap, problem := acceptCap(p.costCap, p.estimate.Total, request.MaxCostMicroUSD)
	if problem != "" {
		return reviewapp.Result{Code: 2, Problem: problem}
	}
	p.capGiven = p.capGiven || costCap != p.costCap
	p.costCap = costCap
	if p.needsCap() > 0 {
		return refused(2)
	}
	if code := p.run(); code != 0 {
		return refused(code)
	}
	return reviewapp.Result{Code: p.result.exitCode(p.parsed.exitPolicy), RecordID: p.recordID, Review: p.record}
}

// estimateID names the review p would run: the commit, what is sent and
// what each run reserves, the cost cap, and what a stopped review it
// continues did. A cap that was given follows the digest, so that a start
// with a lower one can prepare the review that was estimated.
func (p *codebaseReviewRun) estimateID() string {
	limit, limited := p.costCap.Limit()
	stop, stops := p.costCap.StopsAt()
	reservations := make([]uint64, 0, len(p.estimate.Runs))
	for _, run := range p.estimate.Runs {
		reservations = append(reservations, run.Reservation())
	}
	encoded, _ := json.Marshal([]any{"da-yu/codebase-review-estimate/v1", p.source.head, p.configDigest, p.plan.Digest, reservations, p.estimate.Total,
		limit, limited, stop, stops, p.capGiven, p.options.fresh, p.unfinished, p.prior, p.known, p.unitsDone()})
	return estimateIDOf(encoded, limit, p.capGiven)
}

// estimateIDOf is the ID of the work encoded describes, with its cost cap
// when that was given.
func estimateIDOf(encoded []byte, limit uint64, capGiven bool) string {
	digest := sha256.Sum256(encoded)
	id := hex.EncodeToString(digest[:])
	if capGiven {
		id += "-" + strconv.FormatUint(limit, 10)
	}
	return id
}

// capOfEstimate is the cost cap that was given for the estimate with that
// ID, if one was. known is false for an ID no estimate has.
func capOfEstimate(id string) (limit uint64, given, known bool) {
	_, text, given := strings.Cut(id, "-")
	if !given {
		return 0, false, true
	}
	limit, err := strconv.ParseUint(text, 10, 64)
	return limit, true, err == nil
}

// acceptCap is the cost cap of a start: the one of its estimate of total, or
// a lower one that the start sends in its place. It returns why another is
// refused.
func acceptCap(costCap *spending.Cap, total spending.Estimate, accepted *uint64) (*spending.Cap, string) {
	limit, limited := costCap.Limit()
	switch {
	case accepted == nil && limited:
		return nil, "The start names no cost cap. Nothing was sent. Start with the estimate's cap of " + spending.FormatUSD(limit) + " or a lower one."
	case accepted == nil || limited && *accepted == limit:
		return costCap, ""
	case limited && *accepted > limit:
		return nil, "The cost cap is higher than the " + spending.FormatUSD(limit) + " of the estimate. Nothing was sent. Get a new estimate with the higher cap."
	}
	return spending.CapFor(total, *accepted, true), ""
}

// needsCap is the smallest cost cap that allows the review's next run, or 0
// when its cap does.
func (p *codebaseReviewRun) needsCap() uint64 {
	if p.costCap == nil {
		return 0
	}
	limit, _ := p.costCap.Limit()
	costCap, first := spending.CapFor(p.estimate.Total, limit, p.capGiven), p.estimate.Runs[0].Reservation()
	costCap.Settle(0, p.prior, p.known)
	if costCap.Allows(first) {
		return 0
	}
	return spending.Sum(p.prior, first)
}

// appProblem is why the review was refused, without the flags of the
// command line, and the command that fixes it.
func (p *codebaseReviewRun) appProblem() (problem, hint string) {
	if need := p.needsCap(); need > 0 {
		limit, _ := p.costCap.Limit()
		return fmt.Sprintf("The cost cap of %s does not allow the next run, which may cost up to %s. Nothing was sent. Get an estimate with a cap of %s or more.",
			spending.FormatUSD(limit), spending.FormatUSD(p.estimate.Runs[0].Reservation()), spending.FormatUSD(need)), ""
	}
	if p.problem != "" {
		return appText(withoutCheckoutPath(strings.TrimSuffix(p.problem, startOverHint), p.w.checkout)), ""
	}
	if problem, hint := missingKeysProblem(p.repo.setup); problem != "" {
		return problem, hint
	}
	return "The review config could not be used. Nothing was sent.", ""
}

// missingKeysProblem says which keys the setup's routes need and do not
// have, and the commands that save them; it is empty when none is missing.
func missingKeysProblem(setup initSetup) (problem, hint string) {
	missing := missingReviewKeys(setup)
	if len(missing) == 0 {
		return "", ""
	}
	return "No API key is set for " + strings.Join(missing, " and ") + ". Nothing was sent.", "yu keys set " + strings.Join(missing, "\nyu keys set ")
}

// capBinds reports a cap that stops a review before it can cost the most.
// What a stopped review spent counts toward the cap.
func capBinds(limit, most, spent uint64) bool { return limit < spending.Sum(most, spent) }

// appWorkCost is an estimate of total under costCap in the shared model,
// for work that cost spent before.
func appWorkCost(total spending.Estimate, costCap *spending.Cap, capGiven bool, spent uint64) reviewapp.WorkCost {
	cost := reviewapp.WorkCost{Requests: total.Requests, Retries: total.Retries, ExpectedMicroUSD: total.ExpectedMicroUSD, MostMicroUSD: total.MostMicroUSD,
		PriceUnknown: total.PriceUnknown, CapGiven: capGiven, Free: total.CostsNothing()}
	if limit, limited := costCap.Limit(); limited {
		cost.CapMicroUSD, cost.CapBinds = &limit, capBinds(limit, total.MostMicroUSD, spent)
	}
	if stop, stops := costCap.StopsAt(); stops {
		cost.StopsAtMicroUSD = &stop
	}
	return cost
}

// appEstimate is the estimate in the shared model, without its ID.
func (p *codebaseReviewRun) appEstimate() reviewapp.CodebaseEstimate {
	files, size := codebasePlanSize(p.plan.Units)
	out := reviewapp.CodebaseEstimate{
		Head: p.source.head, Path: reviewViewText(p.plan.Path), Destination: p.repo.setup.destination(),
		Units: len(p.plan.Units), Files: files, Bytes: size, Reviewers: p.labels,
		Cost:    appWorkCost(p.estimate.Total, p.costCap, p.capGiven, p.prior),
		LeftOut: codebaseplan.LeftOutText(p.plan.LeftOut), Incomplete: p.plan.Incomplete, Checks: p.checks,
	}
	if p.unfinished {
		out.Unfinished = &reviewapp.UnfinishedReview{UnitsDone: p.unitsDone(), SpentMicroUSD: p.prior, SpentExact: p.known}
	}
	return out
}
