package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/georgejieh/da-yu/internal/fileauthority"
	"github.com/georgejieh/da-yu/internal/review"
	"github.com/georgejieh/da-yu/localreview"
	"github.com/georgejieh/da-yu/repoarch"
	"github.com/georgejieh/da-yu/repoprofile"
	"github.com/georgejieh/da-yu/reviewcontext"
)

// A review, and yu codebase, use the newest kept summary written for the
// commit whose codebase facts they show or for an ancestor of it, unless
// the module roots or the steering files changed since its commit. Records
// are read strictly from the private codebase folder; one that cannot be
// read is skipped.

// maxSummaryRecordsRead bounds the kept summaries a selection reads.
const maxSummaryRecordsRead = 64

// storedSummary is the kept summary selected for a commit. found is false
// when no readable one was written for the commit or an ancestor of it.
// leftOut is the reason it is not used, one of localreview's codebase
// summary reasons, or "". filesChangedSince is set when the files that
// differ between its commit and the commit were counted. unreadable counts
// the records that could not be read.
type storedSummary struct {
	found             bool
	record            reviewcontext.SummaryRecord
	filesChangedSince *int
	leftOut           string
	unreadable        int
	context           review.ContextCodebaseSummary
}

// findStoredSummary selects the kept summary of the setup folder dir for
// commit of the checkout, whose map's module roots have modulesDigest ("":
// not known). Git answers every question about commits within ctx.
func findStoredSummary(ctx context.Context, dir, checkout, commit, modulesDigest string) storedSummary {
	var s storedSummary
	if dir == "" || checkout == "" {
		return s
	}
	folder := filepath.Join(dir, summaryFolder)
	info, err := os.Lstat(folder)
	if err != nil || !fileauthority.PrivateDirectory(folder, info) {
		return s
	}
	entries, err := os.ReadDir(folder)
	if err != nil {
		return s
	}
	var records []reviewcontext.SummaryRecord
	read := 0
	for _, entry := range entries {
		if read == maxSummaryRecordsRead {
			break
		}
		if !entry.Type().IsRegular() || !summaryRecordName.MatchString(entry.Name()) {
			continue
		}
		read++
		record, ok := readSummaryRecord(filepath.Join(folder, entry.Name()))
		if !ok || entry.Name() != "summary-"+shortCommit(record.Commit)+".json" {
			s.unreadable++
			continue
		}
		records = append(records, record)
	}
	// Of two summaries whose commits are not ancestors of one another, the
	// one written last is kept.
	slices.SortStableFunc(records, func(a, b reviewcontext.SummaryRecord) int { return b.WrittenAt.Compare(a.WrittenAt) })
	for _, record := range records {
		if record.Commit != commit && !gitIsAncestor(ctx, checkout, record.Commit, commit) {
			continue
		}
		if !s.found || s.record.Commit != record.Commit && gitIsAncestor(ctx, checkout, s.record.Commit, record.Commit) {
			s.found, s.record = true, record
		}
	}
	if !s.found {
		return s
	}
	unanswered := func() string {
		if ctx.Err() != nil {
			return localreview.CodebaseSummaryNotCountedInTime
		}
		return localreview.CodebaseSummaryNotChecked
	}
	if modulesDigest == "" {
		s.leftOut = unanswered()
		return s
	}
	if s.record.ModulesDigest != modulesDigest {
		s.leftOut = localreview.CodebaseSummaryModulesChanged
		return s
	}
	steering, err := summarySteeringFiles(ctx, checkout, commit)
	if err != nil {
		s.leftOut = unanswered()
		return s
	}
	if reviewcontext.SteeringDigest(steering) != s.record.SteeringDigest {
		s.leftOut = localreview.CodebaseSummarySteeringChanged
		return s
	}
	n, err := filesChangedBetween(ctx, checkout, s.record.Commit, commit)
	if err != nil {
		s.leftOut = unanswered()
		return s
	}
	s.filesChangedSince = &n
	if s.context, err = reviewcontext.ContextSummary(s.record, n); err != nil || s.context.IsZero() {
		s.leftOut = localreview.CodebaseSummaryNoStatements
	}
	return s
}

// readSummaryRecord reads a kept summary, a private regular file the
// writer's bound admits, strictly.
func readSummaryRecord(path string) (reviewcontext.SummaryRecord, bool) {
	content, err := readProtectedFile(path, fileauthority.MaxProtectedWriteBytes)
	if err != nil {
		return reviewcontext.SummaryRecord{}, false
	}
	record, err := reviewcontext.DecodeSummaryRecord(content)
	return record, err == nil
}

// gitIsAncestor reports that Git answered that ancestor is an ancestor of
// commit.
func gitIsAncestor(ctx context.Context, checkout, ancestor, commit string) bool {
	_, _, err := initGit(ctx, checkout, "merge-base", "--is-ancestor", ancestor, commit)
	return err == nil
}

// filesChangedBetween counts the files that differ between two commits.
func filesChangedBetween(ctx context.Context, checkout, from, to string) (int, error) {
	if from == to {
		return 0, nil
	}
	stat, _, err := initGit(ctx, checkout, "diff", "--shortstat", "--no-ext-diff", "--no-textconv", from, to, "--")
	if err != nil {
		return 0, err
	}
	fields := strings.Fields(stat)
	if len(fields) == 0 {
		return 0, nil
	}
	return strconv.Atoi(fields[0])
}

// mapModulesDigest is the digest of the module roots of m, as a kept
// summary records it.
func mapModulesDigest(m repoarch.Map) string {
	digest, err := reviewcontext.ModulesDigest(reviewcontext.SummaryFacts(m, repoprofile.Conventions{}))
	if err != nil {
		return ""
	}
	return digest
}

// sendable is the selected summary as a finder request carries it, or zero
// when there is none to send.
func (s *storedSummary) sendable() review.ContextCodebaseSummary {
	if s == nil || !s.found || s.leftOut != "" {
		return review.ContextCodebaseSummary{}
	}
	return s.context
}

// outcome is what a review reports of the selection: none, left out for a
// reason, or sent, which a run whose finder context did not carry the
// summary reports as left out with no_room (see
// localreview.CombineCodebaseSummary).
func (s storedSummary) outcome() *localreview.CodebaseSummary {
	if !s.found {
		return &localreview.CodebaseSummary{State: localreview.CodebaseSummaryNone}
	}
	value := &localreview.CodebaseSummary{State: localreview.CodebaseSummarySent, Commit: s.record.Commit, FilesChangedSince: s.filesChangedSince, Model: s.record.Model}
	if s.leftOut != "" {
		value.State, value.Reason = localreview.CodebaseSummaryLeftOut, s.leftOut
	}
	return value
}
