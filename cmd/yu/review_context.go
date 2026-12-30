package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/georgejieh/da-yu/internal/evidence"
	"github.com/georgejieh/da-yu/internal/review"
	"github.com/georgejieh/da-yu/localreview"
	"github.com/georgejieh/da-yu/repoarch"
	"github.com/georgejieh/da-yu/repoindex"
	"github.com/georgejieh/da-yu/repoprofile"
	"github.com/georgejieh/da-yu/reviewcontext"
	"github.com/georgejieh/da-yu/syntaxanalysis"
)

// maxReviewIndexTime bounds the time a review spends building the index of
// its base and head; a review also gives it at most a quarter of its own
// timeout. A build cut by the bound keeps what it analysed, and the next
// review continues from there.
const maxReviewIndexTime = 2 * time.Minute

// reviewIndexContext is the repository index a direct review reads its
// context from. It is built before the review starts; during the review it
// only loads and plans, once for all the members of a review set.
type reviewIndexContext struct {
	session    *indexSession
	base, head evidence.RevisionIdentity
	// policy is the commit the enforced checks are read from: the review's
	// policy tree (see reviewPolicyTree), or zero for the base.
	policy evidence.RevisionIdentity
	// state is review.ContextIndexOverBudget when the build of either commit
	// was cut by its time bound.
	state string
	once  sync.Once
	plan  review.ContextPlan
	err   error
	// summary is the kept codebase summary selected, once, for the commit
	// the codebase facts describe: the base, or the head of a codebase
	// review. conventions are that commit's, measured once.
	summaryOnce     sync.Once
	summary         atomic.Pointer[storedSummary]
	conventionsOnce sync.Once
	conventions     repoprofile.Conventions
	conventionsErr  error
	// headGraph and headMap are the graph and the map of the head, which the
	// runs of a codebase review share read-only once one is loaded.
	headMu    sync.Mutex
	headGraph *repoindex.Graph
	headMap   *repoarch.Map
}

var reviewIndexContextIdentity = func() string {
	digest := sha256.Sum256(fmt.Appendf(nil, "da-yu/review-index-context/v1:%+v", reviewcontext.DefaultLimits()))
	return hex.EncodeToString(digest[:])
}()

func (c *reviewIndexContext) Identity() string { return reviewIndexContextIdentity }

func (c *reviewIndexContext) close() {
	if c != nil && c.session != nil {
		c.session.close()
	}
}

// reviewIndexAnalyzer is the analyzer of a review's index build: the
// build's syntax workers. Tests replace it to slow the build down.
var reviewIndexAnalyzer = func(workers syntaxanalysis.Analyzer) syntaxanalysis.Analyzer { return workers }

// prepareReviewIndex builds or refreshes the index of a review's base and
// head, and of its policy tree when that is another commit (zero is the
// base), within a share of the time left before ctx's deadline, so that the
// review keeps the rest of it, and says so once when a commit is new to the
// index. It returns nil when the objects have no usable index; the review
// then plans from its own snapshots.
func prepareReviewIndex(ctx context.Context, session *indexSession, base, head, policy evidence.RevisionIdentity, stderr io.Writer) *reviewIndexContext {
	if session == nil {
		return nil
	}
	c := &reviewIndexContext{session: session, base: base, head: head, policy: policy, state: review.ContextIndexUsed}
	build, cancel := review.WithContextPlanDeadline(ctx)
	defer cancel()
	build, cancelMax := context.WithTimeout(build, maxReviewIndexTime)
	defer cancelMax()
	revisions := []evidence.RevisionIdentity{base, head}
	if policy != (evidence.RevisionIdentity{}) && policy != base && policy != head {
		revisions = append(revisions, policy)
	}
	pending := []evidence.RevisionIdentity{}
	for _, revision := range slices.Compact(revisions) {
		snapshot, err := session.index.Snapshot(build, session.algorithm, revision.Digest())
		if err != nil || needsBuild(snapshot) {
			pending = append(pending, revision)
		}
	}
	if len(pending) == 0 {
		return c
	}
	deadline, _ := build.Deadline()
	fmt.Fprintf(stderr, "Indexing the repository for review context (up to %s; later reviews reuse the index).\n", time.Until(deadline).Round(time.Second))
	progress := reviewProgressOf(ctx)
	progress.begin("Indexing the repository", true)
	if !c.build(build, pending) {
		c.state = review.ContextIndexOverBudget
	}
	progress.end()
	return c
}

// build indexes the commits before ctx's deadline with one pool of syntax
// workers and reports whether each build reached every file it could.
func (c *reviewIndexContext) build(ctx context.Context, revisions []evidence.RevisionIdentity) bool {
	deadline, _ := ctx.Deadline()
	if time.Until(deadline) <= 0 {
		return false
	}
	b, tree, pool, err := c.session.builder(revisions[0])
	if err != nil {
		return false
	}
	defer pool.Close()
	trees := []*repoindex.GitTree{tree}
	for _, revision := range revisions[1:] {
		tree, err := repoindex.NewGitTree(c.session.store, revision)
		if err != nil {
			return false
		}
		trees = append(trees, tree)
	}
	b.Analyzer = reviewIndexAnalyzer(pool)
	b.Limits = repoindex.DefaultBuildLimits()
	complete := true
	for _, tree := range trees {
		b.Limits.MaxDuration = time.Until(deadline)
		if b.Limits.MaxDuration <= 0 {
			return false
		}
		snapshot, err := b.Build(ctx, tree)
		complete = complete && err == nil && !needsBuild(snapshot)
	}
	return complete
}

// needsBuild reports a snapshot that a build can still extend: one cut by
// its time limit. Lasting limits, such as the file and byte limits and
// files whose analysis failed, leave it ready and incomplete.
func needsBuild(s repoindex.Snapshot) bool {
	return slices.ContainsFunc(s.Files, func(f repoindex.FileEntry) bool { return f.Status == repoindex.StatusTimeLimit })
}

// ContextPlan loads the indexed base and head and plans their context, once,
// within a share of the time left before ctx's deadline. A commit the build
// did not reach, or a plan that ran out of time, is over budget; a partial
// build is used and the plan says it is incomplete.
func (c *reviewIndexContext) ContextPlan(ctx context.Context, _ evidence.RepositoryIdentity, base, head evidence.RevisionIdentity) (review.ContextPlan, error) {
	if base != c.base || head != c.head {
		return review.ContextPlan{}, errors.New("the review range is not the prepared one")
	}
	c.once.Do(func() { c.plan, c.err = c.planWithCodebase(ctx, nil) })
	return c.plan, c.err
}

// FocusedContextPlan is ContextPlan for the changes to paths alone, planned
// on each call.
func (c *reviewIndexContext) FocusedContextPlan(ctx context.Context, _ evidence.RepositoryIdentity, base, head evidence.RevisionIdentity, paths []string) (review.ContextPlan, error) {
	if base != c.base || head != c.head {
		return review.ContextPlan{}, errors.New("the review range is not the prepared one")
	}
	return c.planWithCodebase(ctx, paths)
}

// planWithCodebase plans within a share of the time left before ctx's
// deadline, then adds the codebase facts within a share of their own, so
// that maps slow to build leave the plan as it is and only the facts out.
// The kept summary is then selected for the base in the time left.
func (c *reviewIndexContext) planWithCodebase(ctx context.Context, paths []string) (review.ContextPlan, error) {
	bounded, cancel := review.WithContextPlanDeadline(ctx)
	defer cancel()
	plan, loaded, err := c.load(bounded, paths)
	// load leaves out the checks when reading them fails, so a plan that ran
	// past the bound is abandoned even when it returned.
	if review.ContextPlanAbandoned(ctx, bounded) {
		return review.UnavailableContextPlan(review.ContextIndexOverBudget), nil
	}
	if err != nil || loaded.head == nil {
		return plan, err
	}
	facts, cancelFacts := review.WithContextPlanDeadline(ctx)
	defer cancelFacts()
	var baseMap *repoarch.Map
	plan.Codebase, baseMap = c.codebase(facts, loaded, paths)
	if baseMap != nil {
		c.selectSummary(ctx, c.base.Digest(), *baseMap)
	}
	plan.CodebaseSummary = c.summary.Load().sendable()
	return plan, nil
}

// TargetContextPlan plans the context of one unit of a codebase review of
// the prepared head, files being its ranges, and returns the unit's facts
// from the head map; the overview is the head's. Each range is planned as a
// change to those head lines, with no base. A head the build did not reach,
// or a plan that ran out of time, is over budget; facts the map could not
// give are left at the files alone. The kept summary is selected for the
// head after the facts, in the time left.
func (c *reviewIndexContext) TargetContextPlan(ctx context.Context, _ evidence.RepositoryIdentity, head evidence.RevisionIdentity, files []review.ReviewTargetFile) (review.ContextPlan, review.ReviewTargetFacts, error) {
	facts := review.ReviewTargetFacts{Files: slices.Clone(files)}
	if head != c.head || c.base != c.head {
		return review.ContextPlan{}, facts, errors.New("the review target is not the prepared one")
	}
	bounded, cancel := review.WithContextPlanDeadline(ctx)
	defer cancel()
	headGraph, err := c.loadHead(bounded)
	if errors.Is(err, repoindex.ErrNotIndexed) || err != nil && review.ContextPlanAbandoned(ctx, bounded) {
		return review.UnavailableContextPlan(review.ContextIndexOverBudget), facts, nil
	}
	if err != nil {
		return review.ContextPlan{}, facts, err
	}
	var changes []repoindex.Change
	for _, file := range files {
		line := repoindex.LineRange{Start: file.StartLine, End: file.EndLine}
		if i := len(changes) - 1; i >= 0 && changes[i].Path == file.Path {
			changes[i].HeadLines = append(changes[i].HeadLines, line)
			continue
		}
		changes = append(changes, repoindex.Change{Path: file.Path, HeadLines: []repoindex.LineRange{line}})
	}
	plan, err := reviewcontext.Plan(bounded, headGraph, nil, changes, reviewcontext.DefaultLimits())
	if review.ContextPlanAbandoned(ctx, bounded) {
		return review.UnavailableContextPlan(review.ContextIndexOverBudget), facts, nil
	}
	if err != nil {
		return review.ContextPlan{}, facts, err
	}
	plan.Complete = plan.Complete && c.state == review.ContextIndexUsed
	bounded, cancelFacts := review.WithContextPlanDeadline(ctx)
	defer cancelFacts()
	headMap, err := c.mapHead(bounded, headGraph)
	if err != nil {
		return plan, facts, nil
	}
	plan.Codebase = reviewcontext.Codebase(headMap, headMap, repoarch.GraphInput(headGraph, nil), nil)
	if bounded.Err() == nil {
		paths := make([]string, 0, len(files))
		for _, file := range files {
			paths = append(paths, file.Path)
		}
		c.withConventions(bounded, plan.Codebase, headGraph, paths)
		facts = reviewcontext.TargetFacts(headMap, files)
	} else {
		plan.Codebase = nil
	}
	c.selectSummary(ctx, head.Digest(), headMap)
	plan.CodebaseSummary = c.summary.Load().sendable()
	return plan, facts, nil
}

// loadHead returns the graph of the indexed head, loaded once.
func (c *reviewIndexContext) loadHead(ctx context.Context) (*repoindex.Graph, error) {
	c.headMu.Lock()
	defer c.headMu.Unlock()
	if c.headGraph == nil {
		graph, err := c.session.index.Load(ctx, c.session.algorithm, c.head.Digest())
		if err != nil {
			return nil, err
		}
		c.headGraph = graph
	}
	return c.headGraph, nil
}

// mapHead returns the map of the head, whose graph is graph, built once.
func (c *reviewIndexContext) mapHead(ctx context.Context, graph *repoindex.Graph) (repoarch.Map, error) {
	c.headMu.Lock()
	defer c.headMu.Unlock()
	if c.headMap == nil {
		built, err := reviewCommitMap(ctx, c.session, graph)
		if err == nil {
			err = ctx.Err()
		}
		if err != nil {
			return repoarch.Map{}, err
		}
		c.headMap = &built
	}
	return *c.headMap, ctx.Err()
}

// prepareTarget loads what the runs of a codebase review share and selects
// the kept summary, within ctx. What cannot be loaded is left to the runs.
func (c *reviewIndexContext) prepareTarget(ctx context.Context) {
	graph, err := c.loadHead(ctx)
	if err != nil {
		return
	}
	if headMap, err := c.mapHead(ctx, graph); err == nil {
		c.selectSummary(ctx, c.head.Digest(), headMap)
	}
}

// summaryIdentity names the kept summary the review's finder requests
// carry, or is empty when they carry none.
func (c *reviewIndexContext) summaryIdentity() string {
	selected := c.summary.Load()
	if selected.sendable().IsZero() {
		return ""
	}
	encoded, _ := json.Marshal(selected.record)
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:])
}

// codebaseRunIndex is the index context of one run of a codebase review. It
// sets missing when the run gets no context from the index.
type codebaseRunIndex struct {
	*reviewIndexContext
	missing *atomic.Bool
}

func (c codebaseRunIndex) TargetContextPlan(ctx context.Context, repository evidence.RepositoryIdentity, head evidence.RevisionIdentity, files []review.ReviewTargetFile) (review.ContextPlan, review.ReviewTargetFacts, error) {
	plan, facts, err := c.reviewIndexContext.TargetContextPlan(ctx, repository, head, files)
	if err != nil || plan.State != review.ContextIndexUsed {
		c.missing.Store(true)
	}
	return plan, facts, err
}

// loadedIndex is what a plan was made from.
type loadedIndex struct {
	base, head *repoindex.Graph
	changes    []repoindex.Change
}

// load plans for the whole change, or for the changes to paths alone.
func (c *reviewIndexContext) load(ctx context.Context, paths []string) (review.ContextPlan, loadedIndex, error) {
	headGraph, err := c.session.index.Load(ctx, c.session.algorithm, c.head.Digest())
	if errors.Is(err, repoindex.ErrNotIndexed) {
		return review.UnavailableContextPlan(review.ContextIndexOverBudget), loadedIndex{}, nil
	}
	if err != nil {
		return review.ContextPlan{}, loadedIndex{}, err
	}
	baseGraph, err := c.session.index.Load(ctx, c.session.algorithm, c.base.Digest())
	if errors.Is(err, repoindex.ErrNotIndexed) {
		return review.UnavailableContextPlan(review.ContextIndexOverBudget), loadedIndex{}, nil
	}
	if err != nil {
		return review.ContextPlan{}, loadedIndex{}, err
	}
	changes, err := c.session.changes(ctx, c.head, baseGraph, headGraph)
	if err != nil {
		return review.ContextPlan{}, loadedIndex{}, err
	}
	var plan review.ContextPlan
	if len(paths) > 0 {
		plan, err = reviewcontext.PlanFiles(ctx, headGraph, baseGraph, changes, paths, reviewcontext.DefaultLimits())
	} else {
		plan, err = reviewcontext.Plan(ctx, headGraph, baseGraph, changes, reviewcontext.DefaultLimits())
	}
	if err != nil {
		return review.ContextPlan{}, loadedIndex{}, err
	}
	plan.Complete = plan.Complete && c.state == review.ContextIndexUsed
	// The checks come from the policy tree, else the base tree: the author of
	// a change controls the head and the commits of its branch, and could
	// otherwise claim a check that never ran. Checks that cannot be read are
	// left out.
	policyGraph := baseGraph
	if c.policy != (evidence.RevisionIdentity{}) && c.policy != c.base {
		policyGraph, err = c.session.index.Load(ctx, c.session.algorithm, c.policy.Digest())
	}
	if err == nil {
		if profile, err := repositoryProfile(ctx, c.session, policyGraph); err == nil {
			plan.Checks = profile.EnforcedClasses()
		}
	}
	return plan, loadedIndex{base: baseGraph, head: headGraph, changes: changes}, nil
}

// reviewCommitMap builds the map of an indexed commit for a review's
// codebase facts, and reviewCommitConventions measures its conventions.
// Tests replace them to fail, to slow down or to count.
var (
	reviewCommitMap         = commitMap
	reviewCommitConventions = commitConventions
)

// codebase builds the codebase facts of the change, or of the changes to
// paths alone when there are any, and returns them with the base map. The
// facts are nil when a file the maps read could not be read or ctx ended
// first; the review then goes on without them. Building a map does not
// watch ctx, so it is checked after each.
func (c *reviewIndexContext) codebase(ctx context.Context, loaded loadedIndex, paths []string) (*review.CodebaseFacts, *repoarch.Map) {
	baseMap, err := reviewCommitMap(ctx, c.session, loaded.base)
	if err != nil || ctx.Err() != nil {
		return nil, nil
	}
	headMap, err := reviewCommitMap(ctx, c.session, loaded.head)
	if err != nil || ctx.Err() != nil {
		return nil, &baseMap
	}
	changes := loaded.changes
	if len(paths) > 0 {
		changes = slices.DeleteFunc(slices.Clone(changes), func(change repoindex.Change) bool {
			return !slices.Contains(paths, change.Path) && !slices.Contains(paths, change.BasePath)
		})
	}
	facts := reviewcontext.Codebase(baseMap, headMap, repoarch.GraphInput(loaded.head, nil), changes)
	if ctx.Err() != nil {
		return nil, &baseMap
	}
	var changed []string
	for _, change := range changes {
		changed = append(changed, change.Path, change.BasePath)
	}
	c.withConventions(ctx, facts, loaded.base, changed)
	return facts, &baseMap
}

// selectSummary selects the kept codebase summary for commit, whose map is
// m, once; Git answers within ctx.
func (c *reviewIndexContext) selectSummary(ctx context.Context, commit string, m repoarch.Map) {
	c.summaryOnce.Do(func() {
		modulesDigest, modulesListed := mapModules(m)
		selected := findStoredSummary(ctx, c.session.dir, c.session.checkout, commit, modulesDigest, modulesListed)
		c.summary.Store(&selected)
	})
}

// summaryOutcome is what the review reports of the kept codebase summary:
// left out with not_checked when no plan reached its selection, and nil for
// a review without an index.
func (c *reviewIndexContext) summaryOutcome() *localreview.CodebaseSummary {
	switch {
	case c == nil:
		return nil
	case c.summary.Load() == nil:
		return &localreview.CodebaseSummary{State: localreview.CodebaseSummaryLeftOut, Reason: localreview.CodebaseSummaryNotChecked}
	}
	return c.summary.Load().outcome()
}

// withConventions adds to facts the conventions of graph's commit, measured
// once, in the languages of paths. Conventions not measured before ctx
// ends are left out.
func (c *reviewIndexContext) withConventions(ctx context.Context, facts *review.CodebaseFacts, graph *repoindex.Graph, paths []string) {
	if facts == nil {
		return
	}
	c.conventionsOnce.Do(func() {
		c.conventions, c.conventionsErr = reviewCommitConventions(ctx, c.session, graph)
		if c.conventionsErr == nil {
			c.conventionsErr = ctx.Err()
		}
	})
	if c.conventionsErr == nil {
		facts.Conventions = reviewcontext.ReviewConventions(c.conventions, paths)
	}
}

// ChangedFileImports lists the files each of paths imports, for the paths
// the indexed head knows; the walkthrough's reading order follows them.
func (c *reviewIndexContext) ChangedFileImports(ctx context.Context, paths []string) map[string][]string {
	if c == nil {
		return nil
	}
	headGraph, err := c.session.index.Load(ctx, c.session.algorithm, c.head.Digest())
	if err != nil {
		return nil
	}
	imports := map[string][]string{}
	for _, filePath := range paths {
		if files, _, ok := headGraph.Imports(filePath); ok {
			imports[filePath] = files
		}
	}
	return imports
}

// dependents lists the files that depend on the change, from the indexed
// base and head, with the check runs scope they give: all dependents, only
// some when a build was cut or the closure was approximated, cut by a limit
// or has gaps, or none when the review has no index or either commit is
// not indexed.
func (c *reviewIndexContext) dependents(ctx context.Context) ([]string, string) {
	if c == nil {
		return nil, review.CheckRunsChangedOnly
	}
	headGraph, err := c.session.index.Load(ctx, c.session.algorithm, c.head.Digest())
	if err != nil {
		return nil, review.CheckRunsChangedOnly
	}
	baseGraph, err := c.session.index.Load(ctx, c.session.algorithm, c.base.Digest())
	if err != nil {
		return nil, review.CheckRunsChangedOnly
	}
	changes, err := c.session.changes(ctx, c.head, baseGraph, headGraph)
	if err != nil {
		return nil, review.CheckRunsChangedOnly
	}
	result := repoindex.Dependents(headGraph, baseGraph, changes, repoindex.DefaultDependentsLimits())
	paths := slices.Clone(result.TestFiles)
	for _, file := range result.Files {
		paths = append(paths, file.Path)
	}
	slices.Sort(paths)
	scope := review.CheckRunsChangedAndDependents
	if !result.Coverage.Complete || len(result.Gaps) > 0 || !baseGraph.Coverage().Complete || c.state != review.ContextIndexUsed {
		scope = review.CheckRunsChangedAndPartialDependents
	}
	return slices.Compact(paths), scope
}

// openReviewIndexSession opens the index a review uses: the checkout's, or
// for an objects root the one kept for that object store. The kept codebase
// summaries are read from the setup folder the review runs with, the one
// that holds its route inventory, when it has one.
func openReviewIndexSession(ctx context.Context, options localModelReviewOptions, base evidence.RevisionIdentity) *indexSession {
	var session *indexSession
	var err error
	if options.checkout != "" {
		session, err = openIndexSessionAt(ctx, options.checkout, "")
	} else {
		session, err = openIndexSessionForObjects(ctx, options.objects, string(base.Algorithm()), defaultSetupDirectory(options.objects))
	}
	if err != nil {
		return nil
	}
	if dir := inventorySetupDirectory(options.inventory); dir != "" {
		session.dir = dir
	}
	return session
}
