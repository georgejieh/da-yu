package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/georgejieh/da-yu/codebaseplan"
	modelhandler "github.com/georgejieh/da-yu/handlers/model"
	"github.com/georgejieh/da-yu/internal/evidence"
	"github.com/georgejieh/da-yu/internal/gateway"
	"github.com/georgejieh/da-yu/internal/review"
	"github.com/georgejieh/da-yu/localreview"
	"github.com/georgejieh/da-yu/repoarch"
	"github.com/georgejieh/da-yu/repoindex"
	"github.com/georgejieh/da-yu/reviewcontext"
)

// What yu codebase summary and yu ask share: the facts of a commit, the
// setup's review options, the finder budget, the model session and its cost.

var (
	// errReviewSettings is a setup whose review settings do not parse.
	errReviewSettings = errors.New("the setup's review settings cannot be used")
	// errReviewInvestigates is a setup whose review runs as an investigation
	// or with retained memory, which a codebase request does not support.
	errReviewInvestigates = errors.New("the setup's review runs as an investigation or with retained memory")
)

// commitFacts is an indexed commit: its graph, its map, the kind of area
// each of its files is in, and its facts with the modules in map order.
type commitFacts struct {
	graph      *repoindex.Graph
	repository repoarch.Map
	kinds      []string
	facts      review.CodebaseSummaryFacts
}

// readCommitFacts indexes revision when it is not indexed yet and reads its
// facts. An ignore file that cannot be applied is a
// *codebaseplan.IgnoreNotAppliedError.
func readCommitFacts(ctx context.Context, s *indexSession, revision evidence.RevisionIdentity, notices io.Writer) (commitFacts, error) {
	graph, err := s.ensureIndexed(ctx, revision, notices)
	if err != nil {
		return commitFacts{}, err
	}
	limits := repoarch.DefaultLimits()
	in, err := commitMapInput(ctx, s, graph, limits)
	if err != nil {
		return commitFacts{}, fmt.Errorf("a file of the commit could not be read: %w", err)
	}
	m := repoarch.Build(in, limits)
	kinds, notApplied := repoarch.AreaKinds(in, limits)
	if len(notApplied) > 0 {
		return commitFacts{}, &codebaseplan.IgnoreNotAppliedError{Reasons: notApplied}
	}
	conventions, err := commitConventions(ctx, s, graph)
	if err != nil {
		return commitFacts{}, fmt.Errorf("a file of the commit could not be read: %w", err)
	}
	return commitFacts{graph: graph, repository: m, kinds: kinds, facts: reviewcontext.SummaryFacts(m, conventions)}, nil
}

// ranked are the facts with their modules in descending order of rank.
func (c commitFacts) ranked() review.CodebaseSummaryFacts {
	return rankedSummaryFacts(c.facts, repoarch.RankModules(c.repository))
}

// codebaseRequestOptions are the review options of the setup's template as
// a codebase request uses them. It fails with errReviewSettings or
// errReviewInvestigates.
func codebaseRequestOptions(template []string) (localModelReviewOptions, evidence.RepositoryIdentity, error) {
	command := latestReviewCommand(template, "HEAD", "HEAD", latestReviewOptions{})
	options, repository, _, _, err := parseLocalModelReview(command[3:])
	if err != nil {
		return options, repository, errReviewSettings
	}
	if options.investigation != "" || options.retainedMemory != "" {
		return options, repository, errReviewInvestigates
	}
	options.codebase, options.summary, options.repositoryChecks, options.modelChecks = true, true, false, false
	return options, repository, nil
}

// finderRequestBudget is the setup's finder routes and the input bytes a
// codebase request may take on them, and false when there is no route.
func finderRequestBudget(inputs localModelReviewInputs) (localreview.EstimatedRoutes, summaryBudget, bool) {
	routes := localreview.EstimateFinderRoutes(inputs.inventory, inputs.policy, inputs.budgetTokens)
	budget := summaryBudget{bytes: summaryCeiling(routes), transport: inputs.policy.ModelRequestTransport(inputs.inventory.Candidates())}
	return routes, budget, len(routes.Routes) > 0 && budget.bytes > 0
}

// notingRefusal is the answer retry gate allow, which sets refused to
// whether its last retry was refused.
func notingRefusal(allow func(uint64) bool, refused *atomic.Bool) func(uint64) bool {
	return func(reserved uint64) bool {
		allowed := allow(reserved)
		refused.Store(!allowed)
		return allowed
	}
}

// openCodebaseSession opens a codebase session and returns it with its
// close. A non-empty status is the unstarted status of options that could
// not be prepared; nothing stays open then or on an error.
func openCodebaseSession(ctx context.Context, options localModelReviewOptions, inputs localModelReviewInputs) (*localreview.Session, func(), string, error) {
	sessionOptions, closeScan, status := memberSessionOptions(ctx, options, inputs)
	if status != "" {
		return nil, nil, status, nil
	}
	session, err := localreview.NewTargetSession(sessionOptions, review.ContextSpecialist{})
	if err != nil {
		return nil, nil, "", errors.Join(err, sessionOptions.ObjectsRoot.Close(), closeScan())
	}
	closeSession := func() {
		cleanup, stop := context.WithTimeout(context.Background(), localModelCleanupTimeout(options.timeout))
		defer stop()
		_ = errors.Join(session.Close(cleanup), closeScan())
	}
	return session, closeSession, "", nil
}

// codebaseRequestCost is what the requests of spend may have cost, and
// whether that is known; it is nothing when none was sent.
func codebaseRequestCost(spend localreview.SpendObservation) (uint64, bool) {
	if spend.RequestsSent == 0 {
		return 0, true
	}
	return spend.UpperBoundMicroUSD, spend.AllKnown
}

// codebaseRequestFailure is the exit status of a codebase request that got
// no usable answer, and why, for the errors a summary and a question share.
func codebaseRequestFailure(err error) (int, string) {
	_, over := gateway.RouteContextShortfallOf(err)
	switch {
	case over:
		return 3, "the request does not fit the context of the route it was sent to."
	case errors.Is(err, modelhandler.ErrCodebaseRequestRefused):
		return 3, "the request was refused before it was sent: the secret scan could not finish, or no route was allowed to take it."
	case errors.Is(err, modelhandler.ErrCodebaseRequestNotAnswered):
		return 3, "the provider did not answer the request."
	case errors.Is(err, modelhandler.ErrCodebaseAnswerUnchecked):
		return 1, "the model's answer came back, but the answer scan could not check its statements for secrets."
	}
	return 1, "the request could not be sent."
}

// keepNewestFiles keeps the file named written and the newest others by
// write time, limit in all, of folder's files whose names match names, and
// removes the rest. The caller holds the folder's lock.
func keepNewestFiles(folder, written string, names *regexp.Regexp, limit int) {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return
	}
	type kept struct {
		name string
		at   time.Time
	}
	var files []kept
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !names.MatchString(entry.Name()) || entry.Name() == written {
			continue
		}
		if info, err := entry.Info(); err == nil {
			files = append(files, kept{entry.Name(), info.ModTime()})
		}
	}
	slices.SortFunc(files, func(a, b kept) int { return cmp.Or(b.at.Compare(a.at), strings.Compare(b.name, a.name)) })
	for _, file := range files[min(len(files), limit-1):] {
		_ = os.Remove(filepath.Join(folder, file.name))
	}
}
