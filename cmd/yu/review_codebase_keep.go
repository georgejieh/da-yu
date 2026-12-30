package main

import (
	"context"
	"slices"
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
		out.Failure = reviewViewText(r.Stop.Message)
	}
	for _, run := range r.unfinished() {
		out.Unfinished = append(out.Unfinished, reviewViewText(run[0]+": "+run[1]))
	}
	for _, finding := range r.Findings {
		item := appFinding(finding.merged, finding.Key, nil)
		item.Ignored, item.IgnoreReason, item.ResemblesIgnored = finding.Ignored, finding.IgnoreReason, finding.ResemblesIgnored
		out.Findings = append(out.Findings, item)
	}
	scope := &reviewapp.CodebaseScope{Path: reviewViewText(r.Path), Units: len(r.Units), Files: r.Coverage.Files, PlannedFiles: r.Coverage.PlannedFiles}
	for _, unit := range r.Units {
		if unit.finished() {
			scope.UnitsFinished++
		}
	}
	out.Codebase = scope
	out.CodebaseSummary = appCodebaseSummary(r.CodebaseSummary)
	return out
}

// fitCodebaseRecord keeps the top-ranked findings of a codebase review's
// record that fit the size bound of a record, and counts the rest in
// Codebase.FindingsNotKept.
func fitCodebaseRecord(review *reviewapp.Review) {
	at := spendingNow().UTC().Truncate(time.Second)
	id := reviewRecordID(at, review.Head)
	all := review.Findings
	fits := func(count int) bool {
		trial, scope := *review, *review.Codebase
		trial.Findings, scope.FindingsNotKept = all[:count], len(all)-count
		trial.Codebase = &scope
		encoded, err := encodeReviewRecord(id, at, trial)
		return err == nil && len(encoded) <= maxReviewRecordBytes
	}
	kept := mostThatFit(len(all), fits)
	if kept == len(all) {
		return
	}
	review.Findings, review.Codebase.FindingsNotKept = all[:kept], len(all)-kept
}
