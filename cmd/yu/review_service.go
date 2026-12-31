package main

import (
	"bytes"
	"context"
	"io"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"github.com/georgejieh/da-yu/internal/reviewapp"
	"github.com/georgejieh/da-yu/localreview"
)

// Reviews for the terminal app and the local web UI run the same path as
// `yu review`: the same setup checks, consent, spending limits and
// sandbox. Progress arrives as events, the lines `yu review` prints on
// standard error arrive as notices, and the result as a reviewapp.Review.

// startServiceReview starts a review of checkout and returns at once; the
// run's events and result follow.
func startServiceReview(parent context.Context, checkout string, request reviewapp.ReviewRequest) *reviewapp.Run {
	ctx, cancel := context.WithCancel(parent)
	run := reviewapp.NewRun(cancel)
	go func() {
		defer cancel()
		run.Finish(serviceReview(ctx, checkout, request, run))
	}()
	return run
}

func serviceReview(ctx context.Context, checkout string, request reviewapp.ReviewRequest, run *reviewapp.Run) reviewapp.Result {
	repo, options, refused := serviceReviewOptions(ctx, checkout, request)
	if refused != nil {
		problem, hint := appSetupProblem(refused, checkout)
		return reviewapp.Result{Code: refused.code, Problem: problem, Hint: hint}
	}
	notices := &noticeWriter{emit: func(event reviewapp.Event) {
		event.Text = withoutCheckoutPath(event.Text, checkout)
		run.Emit(event)
	}}
	defer notices.flush()
	ctx = withReviewProgress(ctx, eventReviewProgress(run.Emit))
	if options.codebase {
		return serviceCodebaseReview(ctx, checkout, repo, options, request, notices)
	}
	var document bytes.Buffer
	latest := runLatestChange(ctx, latestReviewPrinter(ctx, notices, checkout), repo, options, &document, notices)
	latest.uncommitted.remove()
	result := reviewapp.Result{Code: latest.code, RecordID: latest.recordID}
	if latest.outcome.view == nil {
		notices.flush()
		result.Problem = withoutCheckoutPath(notices.last(), checkout)
		return result
	}
	result.Review = appReview(latest.outcome.view, latest.base, latest.head)
	result.Review.Note, result.Review.Branch, result.Review.Kind = options.note, latest.branch, latest.kind
	result.Review.LinkedIssues = recordedLinkedIssues(latest.linkedIssues)
	result.Review.Strictness = keptStrictness(latest.configStrictness)
	return result
}

// serviceReviewOptions are the setup of checkout and the flags of
// `yu review` for request, or why it cannot run.
func serviceReviewOptions(ctx context.Context, checkout string, request reviewapp.ReviewRequest) (repositorySetup, latestReviewOptions, *setupProblem) {
	note, err := readReviewNote(request.Note, "")
	if err != nil {
		return repositorySetup{}, latestReviewOptions{}, &setupProblem{code: 2, text: err.Error() + ". Nothing was sent."}
	}
	options, problem := reviewKindOptions(request)
	if problem != "" {
		return repositorySetup{}, options, &setupProblem{code: 2, text: problem}
	}
	options.format, options.checks, options.noChecks, options.modelChecks, options.note = "json", request.Checks == "run", request.Checks == "skip", request.ModelChecks, note
	repo, unusable := reviewSetup(ctx, checkout, discoverSetupDirectory(ctx, checkout))
	return repo, options, unusable
}

// reviewKindOptions are the flags of `yu review` that pick the request's
// kind of review, or why the request cannot run.
func reviewKindOptions(request reviewapp.ReviewRequest) (latestReviewOptions, string) {
	var options latestReviewOptions
	if request.Kind != reviewKindCodebase && (request.Path != "" || request.MaxUnits != 0 || request.MaxCostMicroUSD != nil || request.EstimateID != "" || request.Fresh) {
		return options, "A folder, a unit limit, a cost cap, an estimate and starting over are only for a codebase review. Nothing was sent."
	}
	switch request.Kind {
	case "":
	case reviewKindBranch:
		options.branch = true
	case reviewKindSinceLast:
		options.sinceLast = true
	case reviewKindLastCommit:
		options.lastCommit = true
	case reviewKindUncommitted:
		options.uncommitted = true
	case reviewKindStaged:
		options.staged = true
	case reviewKindCommits:
		options.base, options.head = strings.TrimSpace(request.Base), strings.TrimSpace(request.Head)
		if options.base == "" {
			return options, "A review of two commits needs a base commit. Nothing was sent."
		}
		return options, ""
	case reviewKindCodebase:
		if problem := codebaseRequestProblem(request); problem != "" {
			return options, problem
		}
		options.codebase, options.path, options.units, options.fresh = true, request.Path, request.MaxUnits, request.Fresh
		if request.MaxCostMicroUSD != nil {
			options.maxCostMicroUSD, options.maxCostSet = *request.MaxCostMicroUSD, true
		}
	default:
		return options, "There is no kind of review named " + strconv.Quote(appText(request.Kind)) + ". Nothing was sent."
	}
	if request.Base != "" || request.Head != "" {
		return options, "Base and head are only for a review of two commits. Nothing was sent."
	}
	return options, ""
}

// appReview is the view of a finished review in the shared model. Text from
// the models and the repository is made safe for a terminal here, once, so
// that no front end shows a control character.
func appReview(view *reviewView, base, head string) *reviewapp.Review {
	out := &reviewapp.Review{Status: view.status, CI: view.ci, Finished: view.finished, Failure: view.failure, FailureHint: view.hint, Base: base, Head: head, Reviewers: view.reviewers, Omitted: view.omitted, Findings: []reviewapp.Finding{}, CostMicroUSD: view.costMicroUSD, CostKnown: view.costKnown}
	for _, member := range view.unfinished {
		out.Unfinished = append(out.Unfinished, member.member+": "+member.text)
	}
	out.CodebaseSummary = appCodebaseSummary(view.codebaseSummary)
	if walk := view.walkthrough; walk != nil {
		for _, file := range walk.Files {
			if file.ExcludedBy != "" {
				out.Excluded = append(out.Excluded, reviewapp.ExcludedFile{Path: reviewViewText(file.Path), Glob: reviewViewText(file.ExcludedBy)})
			}
		}
		out.ExcludedNotListed = walk.FilesExcluded - len(out.Excluded)
	}
	for _, group := range view.ranked {
		finding := group.Finding
		item := appFinding(group, view.keys[finding.Identity], view.finders(group))
		item.IgnoreReason, item.Ignored = view.ignored[finding.Identity]
		if !item.Ignored {
			item.ResemblesIgnored = view.resembles[finding.Identity]
		}
		out.Findings = append(out.Findings, item)
	}
	if view.regressions != nil {
		for _, test := range view.regressions.Tests {
			out.Regressions = append(out.Regressions, reviewapp.Regression{Check: reviewViewText(test.Check), Test: reviewViewText(test.Test)})
		}
	}
	if view.modelChecks != nil {
		for _, check := range view.modelChecks.Kept {
			out.ModelChecks = append(out.ModelChecks, reviewapp.ModelCheck{Finding: check.FindingIdentity, Status: check.Status, Path: check.Path, Content: appText(check.Content), Tests: check.Tests})
		}
	}
	out.Checks = appChecks(view.customChecks)
	if walk := view.walkthrough; walk != nil {
		if walk.Risk != nil {
			out.Risk = &reviewapp.Risk{Level: walk.Risk.Level, Summary: localreview.RiskText(walk.Risk)}
		}
		for _, filePath := range walk.ReadingOrder {
			out.ReadingOrder = append(out.ReadingOrder, reviewViewText(filePath))
		}
		if len(walk.ReadingOrder) > 0 {
			out.ReadingOrderMore = walk.FilesNotListed
		}
		if groups := walk.ChangeGroups; groups != nil {
			for _, group := range groups.Groups {
				item := reviewapp.ChangeGroup{Title: reviewViewText(group.Title), Purpose: reviewViewText(group.Purpose), Other: group.Other}
				for _, filePath := range group.Files {
					item.Files = append(item.Files, reviewViewText(filePath))
				}
				out.ChangeGroups = append(out.ChangeGroups, item)
			}
			out.ChangeGroupsNote = localreview.ChangeGroupsNote(groups)
		}
	}
	if carried := view.incremental; carried != nil {
		out.Since, out.CarriedNotListed, out.Recheck = carried.Since, carried.Unlisted, reviewViewText(carried.Recheck)
		for _, value := range carried.Carried {
			value.Title, value.Path = reviewViewText(value.Title), reviewViewText(value.Path)
			out.Carried = append(out.Carried, reviewapp.CarriedFinding(value))
		}
	}
	return out
}

// appChecks are the outcomes of the review config's checks as a review's
// record keeps them.
func appChecks(checks []localreview.CustomCheck) []reviewapp.Check {
	var out []reviewapp.Check
	for _, check := range checks {
		item := reviewapp.Check{Name: check.Name, Mode: check.Mode, Status: check.Status, Reason: reviewViewText(check.Reason), Blocking: localreview.CustomChecksBlock([]localreview.CustomCheck{check})}
		for _, cited := range check.Evidence {
			item.Evidence = append(item.Evidence, reviewViewText(localreview.CustomCheckPlace(cited)))
		}
		out = append(out, item)
	}
	return out
}

// appCodebaseSummary is what a review did with the kept codebase summary,
// as its record keeps it, or nil.
func appCodebaseSummary(c *localreview.CodebaseSummary) *reviewapp.CodebaseSummary {
	if c == nil {
		return nil
	}
	out := &reviewapp.CodebaseSummary{State: c.State, Commit: c.Commit, Model: reviewViewText(c.Model), Reason: c.Reason}
	if c.FilesChangedSince != nil {
		n := *c.FilesChangedSince
		out.FilesChangedSince = &n
	}
	return out
}

// appFinding is a ranked finding in the shared model, with its tracked key
// and the routes of the models that proposed it.
func appFinding(group localreview.MergedFinding, key string, finders []reviewapp.Route) reviewapp.Finding {
	finding := group.Finding
	item := reviewapp.Finding{
		Rank: group.Rank, Identity: finding.Identity, Key: key, Severity: appSeverity(finding),
		Title: reviewViewText(finding.Title), Claim: appText(finding.Claim), Category: finding.Category, Fix: appText(finding.Fix),
		Path: reviewViewText(finding.Path), Side: finding.Side.String(), StartLine: finding.StartLine, EndLine: finding.EndLine, HeadLine: finding.HeadLine,
		PreExisting: group.PreExisting(), UnprovenOrigin: group.UnprovenOrigin(), Blocking: group.Blocking(), Reviewers: group.OriginLabels(),
		Finders: finders, Evidence: finding.EvidenceIDs,
		SeverityNote: localreview.SeverityNoteText(finding.SeverityNote), ProposedSeverity: finding.ProposedSeverity, SeverityReason: appText(finding.SeverityReason),
	}
	for _, other := range group.AlsoReportedAs() {
		item.AlsoReportedAs = append(item.AlsoReportedAs, reviewViewText(other.Title))
	}
	return item
}

// appText makes model and repository text safe to show, as reviewViewText
// does, but keeps line breaks and tabs, which a claim, a fix or a test file
// may need.
func appText(text string) string {
	var out strings.Builder
	for _, character := range text {
		if character != '\n' && character != '\t' && (unicode.IsControl(character) || unicode.In(character, unicode.Cf)) {
			character = '?'
		}
		out.WriteRune(character)
	}
	return out.String()
}

// appSeverity names a finding's review severity: critical, high, medium or
// low. A finding of a diagnostic set that records none shows the level its
// diagnostic severity derives (localreview.ReportFinding.Level).
func appSeverity(finding localreview.ReportFinding) string {
	return string(finding.Level())
}

// noticeWriter turns the lines a review prints into notice events.
type noticeWriter struct {
	mu      sync.Mutex
	emit    func(reviewapp.Event)
	partial []byte
	final   string
}

var _ io.Writer = (*noticeWriter)(nil)

func (n *noticeWriter) Write(b []byte) (int, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.partial = append(n.partial, b...)
	for {
		index := bytes.IndexByte(n.partial, '\n')
		if index < 0 {
			return len(b), nil
		}
		n.sendLocked(string(n.partial[:index]))
		n.partial = n.partial[index+1:]
	}
}

// flush sends a last line that has no newline.
func (n *noticeWriter) flush() {
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(n.partial) > 0 {
		n.sendLocked(string(n.partial))
		n.partial = nil
	}
}

func (n *noticeWriter) sendLocked(line string) {
	line = strings.TrimSpace(terminalText(line, 2000))
	if line == "" {
		return
	}
	n.final = line
	n.emit(reviewapp.Event{Kind: reviewapp.EventNotice, Text: line})
}

// last is the last notice, which says why a review that did not run
// stopped.
func (n *noticeWriter) last() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.final
}
