package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/georgejieh/da-yu/internal/reviewapp"
	"github.com/georgejieh/da-yu/localreview"
	"github.com/georgejieh/da-yu/spending"
)

// A front end shows the kept summary of HEAD and writes a new one in two
// steps, as it starts a codebase review: an estimate, then a write that
// prepares the summary again and goes on only when it is the one estimated.
// The text of all three is safe to show and does not name the checkout's
// path.

const summaryChangedText = "The summary is no longer the one estimated. Nothing was sent. Get a new estimate."

// serviceSummary is the kept summary that `yu codebase` selects for HEAD of
// checkout.
func serviceSummary(ctx context.Context, checkout string) reviewapp.SummaryView {
	stored, err := headSummary(ctx, checkout)
	if err != nil {
		return reviewapp.SummaryView{Code: 1, Problem: appText(withoutCheckoutPath("The kept summary could not be looked up: "+err.Error()+".", checkout))}
	}
	return appSummaryView(stored, checkout)
}

func headSummary(ctx context.Context, checkout string) (storedSummary, error) {
	s, err := openIndexSessionAt(ctx, checkout, "")
	if err != nil {
		return storedSummary{}, err
	}
	defer s.close()
	revision, err := s.commit(ctx, "HEAD")
	if err != nil {
		return storedSummary{}, err
	}
	graph, err := s.ensureIndexed(ctx, revision, io.Discard)
	if err != nil {
		return storedSummary{}, err
	}
	m, err := commitMap(ctx, s, graph)
	if err != nil {
		return storedSummary{}, fmt.Errorf("a file of the commit could not be read: %w", err)
	}
	modulesDigest, modulesListed := mapModules(m)
	return findStoredSummary(ctx, s.dir, checkout, revision.Digest(), modulesDigest, modulesListed), nil
}

// appSummaryView is a selected summary in the shared model.
func appSummaryView(s storedSummary, checkout string) reviewapp.SummaryView {
	safe := func(text string) string { return appText(withoutCheckoutPath(text, checkout)) }
	out := reviewapp.SummaryView{State: reviewapp.SummaryNone, Reason: s.leftOut, Sentence: "No summary is kept for HEAD or an earlier commit."}
	switch {
	case s.leftOut != "":
		out.State = reviewapp.SummaryLeftOut
		why, _, _ := strings.Cut(localreview.CodebaseSummarySentence(s.outcome()), " Run yu codebase summary")
		out.Sentence = safe("A review of HEAD gets no summary: " + strings.TrimPrefix(why, "Codebase summary left out: "))
	case s.found:
		out.State, out.Sentence = reviewapp.SummaryUsed, "A review of HEAD gets this summary."
	}
	if s.unreadable > 0 {
		out.Details = append(out.Details, fmt.Sprintf("Kept summaries that could not be read were skipped: %d.", s.unreadable))
	}
	if s.notRead > 0 {
		out.Details = append(out.Details, fmt.Sprintf("Kept summaries that were not read: %d.", s.notRead))
	}
	if !s.found {
		return out
	}
	r := s.record
	out.Commit, out.Model, out.WrittenAt, out.FilesChangedSince = r.Commit, safe(r.Model), r.WrittenAt, s.filesChangedSince
	out.Details = append(out.Details, "Model text, not checked by Da Yu beyond its citations. A citation shows the place exists, not that the statement follows from it.")
	if text := summaryModulesText(r); text != "" {
		out.Details = append(out.Details, text)
	}
	if text := summaryDroppedText(r); text != "" {
		out.Details = append(out.Details, text)
	}
	for _, section := range r.Sections {
		if len(section.Statements) == 0 {
			continue
		}
		shown := reviewapp.SummarySection{Title: summarySectionTitles[section.ID]}
		for _, statement := range section.Statements {
			cites := make([]reviewapp.QuestionCitation, 0, len(statement.Cites))
			for _, c := range statement.Cites {
				cites = append(cites, reviewapp.QuestionCitation{Kind: c.Kind, Label: safe(c.Label), Path: appText(c.Path), StartLine: c.StartLine, EndLine: c.EndLine})
			}
			shown.Statements = append(shown.Statements, reviewapp.QuestionStatement{Text: safe(statement.Text), Cites: cites})
		}
		out.Sections = append(out.Sections, shown)
	}
	return out
}

// prepareServiceSummary is prepareCodebaseSummary for a front end, which
// shows the figures itself. It returns why the request cannot be used.
func prepareServiceSummary(ctx context.Context, checkout string, request reviewapp.SummaryRequest, notices io.Writer) (*codebaseSummaryRun, int, *setupProblem) {
	note, err := readReviewNote(request.Note, "")
	if err != nil {
		return nil, 0, &setupProblem{code: 2, text: err.Error() + ". Nothing was sent."}
	}
	o := summaryOptions{commit: "HEAD", note: note, capAdvice: func(need string) string { return "get an estimate with a cap of $" + need + " or more" }}
	if request.EstimateID != "" {
		var known bool
		if o.maxCostMicroUSD, o.maxCostSet, known = capOfEstimate(request.EstimateID); !known {
			return nil, 0, &setupProblem{code: 2, text: summaryChangedText}
		}
	} else if request.MaxCostMicroUSD != nil {
		if *request.MaxCostMicroUSD > spending.MaxLimitMicroUSD {
			return nil, 0, &setupProblem{code: 2, text: "The cost cap can be at most " + spending.FormatUSD(spending.MaxLimitMicroUSD) + ". Nothing was sent."}
		}
		o.maxCostMicroUSD, o.maxCostSet = *request.MaxCostMicroUSD, true
	}
	repo, unusable := reviewSetup(ctx, checkout, discoverSetupDirectory(ctx, checkout))
	if unusable != nil {
		return nil, 0, unusable
	}
	p, code := prepareCodebaseSummary(ctx, latestReviewPrinter(ctx, io.Discard, checkout), repo, o, notices)
	return p, code, nil
}

// serviceSummaryEstimate estimates the summary request asks for, and sends
// nothing.
func serviceSummaryEstimate(ctx context.Context, checkout string, request reviewapp.SummaryRequest) reviewapp.SummaryEstimate {
	request.EstimateID = ""
	var notices bytes.Buffer
	p, code, refused := prepareServiceSummary(ctx, checkout, request, &notices)
	if refused != nil {
		problem, hint := appSetupProblem(refused, checkout)
		return reviewapp.SummaryEstimate{Code: refused.code, Problem: problem, Hint: hint}
	}
	defer p.close()
	out := reviewapp.SummaryEstimate{Code: code, Notices: noticeLines(withoutCheckoutPath(notices.String(), checkout))}
	if p.costCap != nil {
		out.Commit, out.Destination = p.record.Commit, appText(p.repo.setup.destination())
		out.Scope, out.Cut = summarySubject(p.requests, p.record.Scope), summaryCutText(p.record.Cut)
		out.Cost = appWorkCost(p.estimate, p.costCap, p.options.maxCostSet, 0)
		out.NeedsCapMicroUSD = p.needsCap()
	}
	if code != 0 {
		out.Problem, out.Hint = p.appProblem()
		return out
	}
	out.ID = p.estimateID()
	return out
}

// serviceWriteSummary writes the summary request estimated and keeps it, or
// says why it does not. The kept summaries change only when it is written.
func serviceWriteSummary(ctx context.Context, checkout string, request reviewapp.SummaryRequest) reviewapp.SummaryResult {
	changed := reviewapp.SummaryResult{Code: 2, Problem: summaryChangedText, EstimateChanged: true, CostKnown: true}
	if request.EstimateID == "" {
		return changed
	}
	var notices bytes.Buffer
	p, code, refused := prepareServiceSummary(ctx, checkout, request, &notices)
	if refused != nil {
		problem, hint := appSetupProblem(refused, checkout)
		return reviewapp.SummaryResult{Code: refused.code, Problem: problem, Hint: hint, EstimateChanged: refused.text == summaryChangedText, CostKnown: true}
	}
	defer p.close()
	ended := func(code int) reviewapp.SummaryResult {
		out := reviewapp.SummaryResult{Code: code, Requests: p.record.RequestsSent, CostMicroUSD: p.record.CostMicroUSD, CostKnown: p.costKnown, Notices: noticeLines(withoutCheckoutPath(notices.String(), checkout))}
		if code != 0 {
			out.Problem, out.Hint = p.appProblem()
		}
		return out
	}
	if code != 0 {
		return ended(code)
	}
	if p.estimateID() != request.EstimateID {
		return changed
	}
	costCap, problem := acceptCap(p.costCap, p.estimate, request.MaxCostMicroUSD)
	if problem != "" {
		return reviewapp.SummaryResult{Code: 2, Problem: problem, CostKnown: true}
	}
	p.costCap = costCap
	if p.needsCap() > 0 {
		return ended(2)
	}
	return ended(p.run())
}

// estimateID names the summary p would write: the commit, what is sent,
// where it can go and what each request reserves, and the cost cap.
func (p *codebaseSummaryRun) estimateID() string {
	limit, limited := p.costCap.Limit()
	stop, stops := p.costCap.StopsAt()
	r, requests := p.record, make([]any, 0, len(p.requests))
	for _, request := range p.requests {
		requests = append(requests, []any{request.kind, request.module, request.size, request.cost})
	}
	encoded, _ := json.Marshal([]any{"da-yu/codebase-summary-estimate/v1", r.Commit, r.FactsDigest, r.SteeringDigest, r.Scope, r.Cut, p.options.note,
		p.inputs.inventory.Identity(), p.inputs.policy.Identity(), requests, p.estimate, limit, limited, stop, stops, p.options.maxCostSet})
	return estimateIDOf(encoded, limit, p.options.maxCostSet)
}

// needsCap is the smallest cost cap that allows the first request, or 0 when
// the summary's cap does.
func (p *codebaseSummaryRun) needsCap() uint64 {
	if first := p.requests[0].cost.Reserved; !p.costCap.Allows(first) {
		return first
	}
	return 0
}

// appProblem is why the summary was refused or stopped, without the flags of
// the command line and what was spent, which the result says, and the command
// that fixes it.
func (p *codebaseSummaryRun) appProblem() (problem, hint string) {
	if p.ctx.Err() != nil && p.record.RequestsSent == 0 {
		return "The summary was stopped. Nothing was sent.", ""
	}
	if p.costCap != nil && p.record.RequestsSent == 0 && p.needsCap() > 0 {
		limit, _ := p.costCap.Limit()
		first := spending.FormatUSD(p.needsCap())
		return fmt.Sprintf("The cost cap of %s does not allow the first request, which may cost up to %s. Nothing was sent. Get an estimate with a cap of %s or more.", spending.FormatUSD(limit), first, first), ""
	}
	if p.problem == "" {
		return missingKeysProblem(p.repo.setup)
	}
	text := strings.Replace(p.problem, p.problemCost, "", 1)
	return appText(withoutCheckoutPath(text, p.w.checkout)), ""
}

func appSetupProblem(problem *setupProblem, checkout string) (text, hint string) {
	return appText(withoutCheckoutPath(problem.text, checkout)), appText(withoutCheckoutPath(strings.Join(problem.next, "\n"), checkout))
}
