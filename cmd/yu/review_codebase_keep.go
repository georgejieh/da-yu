package main

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/georgejieh/da-yu/internal/evidence"
	"github.com/georgejieh/da-yu/internal/findingtrack"
	"github.com/georgejieh/da-yu/internal/reviewapp"
)

// A codebase review keeps its findings as a change review does, apart from
// it: the keys in codebase-findings.json (see review_state.go), and one
// record of kind codebase in the review history, which no branch's last
// review and no review choice ever names.

// Baseline states of a codebase finding, as SARIF names them: new when this
// review gave its key, unchanged when the key was tracked before with the
// same severity and title, updated when either changed.
const (
	baselineNew       = "new"
	baselineUnchanged = "unchanged"
	baselineUpdated   = "updated"
)

// newCodebaseTracker is a tracker of the codebase findings of the
// repository.
func newCodebaseTracker(repository evidence.RepositoryIdentity, checkout, setup string) *findingTracker {
	t := newFindingTracker(repository, checkout, setup)
	t.file = codebaseFindingsFileName
	return t
}

// assignCodebase gives the findings of r their keys and baseline states, and
// finds the ones you ignored and those that resemble one (see ignores). A
// tracked finding it did not report is closed only when its file is in a
// unit whose every run finished and in no other unit, and the head descends
// from where it was last seen.
func (t *findingTracker) assignCodebase(ctx context.Context, r *codebaseReview) {
	t.at, t.head = spendingNow().UTC().Truncate(time.Second), r.HeadDigest
	stored, err := t.load(ctx)
	var source *trackingSource
	if err != nil {
		t.unusable = err
		t.close()
	} else {
		source = openTrackingSource(ctx, t.checkout, t.setup, r.HeadDigest)
		defer source.close()
	}
	covered := r.coveredFiles()
	findings := make([]findingtrack.Finding, 0, len(r.Findings))
	for _, finding := range r.Findings {
		value := finding.merged.Finding
		findings = append(findings, findingtrack.Finding{
			Identity: value.Identity, Severity: appSeverity(value), Category: value.Category, Title: reviewViewText(value.Title), Claim: appText(value.Claim),
			Path: value.Path, Side: value.Side.String(), StartLine: value.StartLine, EndLine: value.EndLine,
			LinesHash: source.linesHash(value.Path, value.StartLine, value.EndLine), PreExisting: finding.merged.PreExisting(),
		})
	}
	review := findingtrack.Review{
		Repository: t.id, Head: r.HeadDigest, At: t.at, Findings: findings,
		Locate: source.locate, Declaration: source.declaration,
		Covered: func(tracked findingtrack.Tracked, path string) bool {
			return covered[path] && source.descends(tracked.LastSeen.Commit)
		},
		LinesHash: source.linesHash,
	}
	keys, updated, resembles := findingtrack.Track(stored, review)
	if err == nil {
		t.updated, t.resembles = updated, resembles
		t.ignores(stored, keys)
	}
	t.keys = keys
	before := map[string]findingtrack.Tracked{}
	for _, value := range stored {
		before[value.Key] = value
	}
	for index := range r.Findings {
		finding := &r.Findings[index]
		finding.Key = keys[finding.FindingIdentity]
		previous, tracked := before[finding.Key]
		switch {
		case !tracked:
			finding.baseline = baselineNew
		case previous.Severity == findings[index].Severity && previous.Title == findings[index].Title:
			finding.baseline = baselineUnchanged
		default:
			finding.baseline = baselineUpdated
		}
	}
}

// coveredFiles are the files of the units whose every run finished, less
// those that a unit that did not finish also holds.
func (r codebaseReview) coveredFiles() map[string]bool {
	files, unfinished := map[string]bool{}, map[string]bool{}
	for _, unit := range r.Units {
		into := files
		if !unit.finished() {
			into = unfinished
		}
		for _, value := range unit.Ranges {
			into[value.Path] = true
		}
	}
	for path := range unfinished {
		delete(files, path)
	}
	return files
}

// finished reports a unit that was reviewed and whose every run finished.
func (u codebaseUnitWire) finished() bool {
	return u.State == codebaseUnitReviewed && !slices.ContainsFunc(u.Members, func(m codebaseMemberWire) bool { return m.RunStatus != "succeeded" })
}

// record is the review as the review history keeps it: kind codebase, the
// head and no base, what it covered, its custom checks and its findings in
// rank order with their keys.
func (r codebaseReview) record() *reviewapp.Review {
	out := &reviewapp.Review{Status: r.Status, CI: r.CI, Finished: r.Complete, Head: r.HeadDigest, Kind: reviewKindCodebase, Reviewers: r.Members,
		Findings: []reviewapp.Finding{}, Checks: appChecks(r.customChecks()), CostMicroUSD: r.SpentMicroUSD, CostKnown: r.SpentExact}
	if r.Stop != nil {
		out.Failure = r.Stop.recordText()
	}
	for _, run := range r.unfinished() {
		out.Unfinished = append(out.Unfinished, reviewViewText(run[0]+": "+run[1]))
	}
	generationRoutes := map[string]map[string]string{}
	for _, unit := range r.Units {
		generationRoutes[unit.ID] = map[string]string{}
		for _, member := range unit.Members {
			generationRoutes[unit.ID][member.Member] = member.generationRoute
		}
	}
	groups := r.groupNumbers()
	for _, finding := range r.Findings {
		item := appFinding(finding.merged, finding.Key, findersOf(r.routes, generationRoutes[finding.Unit], finding.merged.OriginLabels()))
		item.Unit, item.Module, item.Group = finding.Unit, reviewViewText(codebaseModuleText(finding.Module, finding.config)), groups[finding.FindingIdentity]
		item.Ignored, item.IgnoreReason, item.ResemblesIgnored = finding.Ignored, finding.IgnoreReason, finding.ResemblesIgnored
		out.Findings = append(out.Findings, item)
	}
	scope := &reviewapp.CodebaseScope{Path: reviewViewText(r.Path), Units: len(r.Units), Files: r.Coverage.Files, PlannedFiles: r.Coverage.PlannedFiles,
		MaxUnits: r.maxUnits, ChecksRun: r.checksRun, RepositoryChecks: appRepositoryChecks(r.RepositoryChecks), LeftOut: r.leftOutText(), RunsReused: r.RunsReused, CapMicroUSD: r.CapMicroUSD}
	if r.Stop != nil {
		scope.Stop = r.Stop.Reason
	}
	for _, unit := range r.Units {
		if unit.finished() {
			scope.UnitsFinished++
		}
		if unit.State == codebaseUnitLeftOut {
			scope.UnitsLeftOut++
		}
		value := reviewapp.ReviewedUnit{ID: unit.ID}
		for _, lines := range unit.Ranges {
			value.Ranges = append(value.Ranges, reviewapp.UnitRange(lines))
		}
		scope.ReviewedUnits = append(scope.ReviewedUnits, value)
	}
	scope.ReviewedUnits = unitsWithFindings(scope.ReviewedUnits, out.Findings)
	for _, ratio := range r.tokenRatios {
		scope.TokenRatios = append(scope.TokenRatios, reviewapp.TokenRatio(ratio))
	}
	out.Codebase = scope
	out.CodebaseSummary = appCodebaseSummary(r.CodebaseSummary)
	return out
}

// recordText is why the review stopped, without the flag of the command
// line.
func (s codebaseStopWire) recordText() string {
	return reviewViewText(strings.Replace(s.Message, capContinue, " To continue, set a cost cap of $", 1))
}

// groupNumbers numbers the groups of near-identical findings in the order
// text and Markdown show them (modules), by finding identity. An ignored
// finding has none.
func (r codebaseReview) groupNumbers() map[string]int {
	numbers, group := map[string]int{}, 0
	for _, module := range r.modules() {
		for _, finding := range module.groups {
			group++
			numbers[finding.Finding.Identity] = group
			for _, other := range finding.Elsewhere {
				numbers[other.Identity] = group
			}
		}
	}
	return numbers
}

// unitsWithFindings are the units that have one of findings.
func unitsWithFindings(units []reviewapp.ReviewedUnit, findings []reviewapp.Finding) []reviewapp.ReviewedUnit {
	found := map[string]bool{}
	for _, finding := range findings {
		found[finding.Unit] = true
	}
	var kept []reviewapp.ReviewedUnit
	for _, unit := range units {
		if found[unit.ID] {
			kept = append(kept, unit)
		}
	}
	return kept
}

// maxKeptCheckEntries bounds the entries of the repository's checks in a
// record.
const maxKeptCheckEntries = 100

// appRepositoryChecks is what the repository's checks found for the record,
// or nil when they did not run.
func appRepositoryChecks(checks []codebaseCheckWire) *reviewapp.RepositoryChecks {
	if checks == nil {
		return nil
	}
	out := &reviewapp.RepositoryChecks{Summary: reviewViewText(codebaseChecksText(checks))}
	for _, check := range checks {
		out.Failing += len(check.Failing) + check.FailingOmitted
	}
	entries := codebaseChecksEntries(checks)
	for _, entry := range entries[:min(len(entries), maxKeptCheckEntries)] {
		out.Entries = append(out.Entries, reviewViewText(entry[0]+": "+entry[1]))
	}
	out.EntriesNotKept = len(entries) - len(out.Entries)
	return out
}

// fitCodebaseRecord keeps the top-ranked findings of a codebase review's
// record that fit the size bound of a record, with their units, and counts
// the rest in Codebase.FindingsNotKept.
func fitCodebaseRecord(review *reviewapp.Review) {
	at := spendingNow().UTC().Truncate(time.Second)
	id := reviewRecordID(at, review.Head)
	all := review.Findings
	keep := func(count int) reviewapp.Review {
		trial, scope := *review, *review.Codebase
		trial.Findings, scope.FindingsNotKept = all[:count], len(all)-count
		scope.ReviewedUnits = unitsWithFindings(scope.ReviewedUnits, trial.Findings)
		trial.Codebase = &scope
		return trial
	}
	kept := mostThatFit(len(all), func(count int) bool {
		encoded, err := encodeReviewRecord(id, at, keep(count))
		return err == nil && len(encoded) <= maxReviewRecordBytes
	})
	*review = keep(kept)
}
