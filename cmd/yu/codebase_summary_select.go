package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/georgejieh/da-yu/internal/fileauthority"
	"github.com/georgejieh/da-yu/internal/review"
	"github.com/georgejieh/da-yu/localreview"
	"github.com/georgejieh/da-yu/repoarch"
	"github.com/georgejieh/da-yu/repoprofile"
	"github.com/georgejieh/da-yu/reviewcontext"
)

// A review, and yu codebase, use a kept summary written for the commit
// whose codebase facts they show or for an ancestor of it: of those, the
// ones no other descends from, and of these the one written last. It is
// left out when the module roots or the steering files changed since its
// commit, or when the map lists only some modules and its commit is
// another. Records are read strictly from the private codebase folder; one
// that cannot be read is skipped.

const (
	// maxSummaryEntriesListed bounds the entries of the codebase folder a
	// selection lists, and maxSummaryRecordsRead the records it reads.
	maxSummaryEntriesListed = 256
	maxSummaryRecordsRead   = 64
)

// storedSummary is the kept summary selected for a commit. found is false
// when no readable one was written for the commit or an ancestor of it.
// leftOut is the reason it is not used, one of localreview's codebase
// summary reasons, or ""; it is set without found when the selection could
// not be made. filesChangedSince is set when the files that differ between
// its commit and the commit were counted. unreadable counts the records
// that could not be read, and notRead those listed and not read, past the
// read bound or the deadline.
type storedSummary struct {
	found             bool
	record            reviewcontext.SummaryRecord
	filesChangedSince *int
	leftOut           string
	unreadable        int
	notRead           int
	context           review.ContextCodebaseSummary
}

// findStoredSummary selects the kept summary of the setup folder dir for
// commit of the checkout, whose map's module roots have modulesDigest ("":
// not known) and are all listed when modulesListed. Git answers every
// question about commits within ctx.
func findStoredSummary(ctx context.Context, dir, checkout, commit, modulesDigest string, modulesListed bool) storedSummary {
	var s storedSummary
	unanswered := func() string {
		if ctx.Err() != nil {
			return localreview.CodebaseSummaryNotCountedInTime
		}
		return localreview.CodebaseSummaryNotChecked
	}
	if dir == "" {
		return s
	}
	records := readSummaryRecords(ctx, filepath.Join(dir, summaryFolder), &s)
	switch {
	case len(records) == 0 && s.notRead > 0:
		s.leftOut = unanswered()
		return s
	case len(records) == 0:
		return s
	case checkout == "":
		s.leftOut = localreview.CodebaseSummaryNotChecked
		return s
	}
	selected, failed := newestUnsuperseded(ctx, checkout, commit, records)
	switch {
	case failed != nil:
		s.found, s.record, s.leftOut = true, *failed, unanswered()
		return s
	case selected == nil && s.notRead > 0:
		s.leftOut = unanswered()
		return s
	case selected == nil:
		return s
	}
	s.found, s.record = true, *selected
	switch {
	case modulesDigest == "":
		s.leftOut = unanswered()
		return s
	case s.record.ModulesDigest != modulesDigest:
		s.leftOut = localreview.CodebaseSummaryModulesChanged
		return s
	case !modulesListed && s.record.Commit != commit:
		s.leftOut = localreview.CodebaseSummaryModulesNotListed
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

// readSummaryRecords reads the kept summaries of folder, at most
// maxSummaryRecordsRead of the first maxSummaryEntriesListed entries,
// until ctx ends, counting in s those it could not read or did not.
func readSummaryRecords(ctx context.Context, folder string, s *storedSummary) []reviewcontext.SummaryRecord {
	info, err := fileauthority.Lstat(folder)
	if err != nil || !fileauthority.PrivateDirectory(folder, info) {
		return nil
	}
	f, err := os.Open(folder)
	if err != nil {
		return nil
	}
	entries, _ := f.ReadDir(maxSummaryEntriesListed)
	f.Close()
	var records []reviewcontext.SummaryRecord
	read := 0
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !summaryRecordName.MatchString(entry.Name()) {
			continue
		}
		if read == maxSummaryRecordsRead || ctx.Err() != nil {
			s.notRead++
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
	return records
}

// newestUnsuperseded is the record written last of those written for
// commit or an ancestor of it that no other of them descends from, ties
// going to the lower commit ID; nil when there is none. A record Git could
// not place is skipped; failed is the newest of them, for when none is
// selected.
func newestUnsuperseded(ctx context.Context, checkout, commit string, records []reviewcontext.SummaryRecord) (selected, failed *reviewcontext.SummaryRecord) {
	slices.SortStableFunc(records, func(a, b reviewcontext.SummaryRecord) int {
		if order := b.WrittenAt.Compare(a.WrittenAt); order != 0 {
			return order
		}
		return strings.Compare(a.Commit, b.Commit)
	})
	fail := func(r *reviewcontext.SummaryRecord) {
		if failed == nil || r.WrittenAt.After(failed.WrittenAt) {
			failed = r
		}
	}
	var candidates []*reviewcontext.SummaryRecord
	for i := range records {
		ancestor, err := gitIsAncestor(ctx, checkout, records[i].Commit, commit)
		switch {
		case err != nil:
			fail(&records[i])
		case ancestor:
			candidates = append(candidates, &records[i])
		}
	}
	for _, candidate := range candidates {
		placed, superseded := true, false
		for _, other := range candidates {
			if other == candidate || superseded {
				continue
			}
			descends, err := gitIsAncestor(ctx, checkout, candidate.Commit, other.Commit)
			placed, superseded = placed && err == nil, descends
		}
		switch {
		case superseded:
		case !placed:
			fail(candidate)
		default:
			return candidate, nil
		}
	}
	return nil, failed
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

// gitIsAncestor reports whether ancestor is commit or an ancestor of it,
// as Git answers; err is set when Git did not answer.
func gitIsAncestor(ctx context.Context, checkout, ancestor, commit string) (bool, error) {
	if ancestor == commit {
		return true, nil
	}
	_, _, err := initGit(ctx, checkout, "merge-base", "--is-ancestor", ancestor, commit)
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false, nil
	}
	return err == nil, err
}

// maxChangedPathBytes bounds the list of changed paths filesChangedBetween
// counts.
const maxChangedPathBytes = 16 << 20

// filesChangedBetween counts the paths that differ between the trees of two
// commits, without reading a file: a renamed file counts as two paths.
func filesChangedBetween(ctx context.Context, checkout, from, to string) (int, error) {
	if from == to {
		return 0, nil
	}
	paths, truncated, err := initGitLimit(ctx, checkout, maxChangedPathBytes, "diff-tree", "-r", "--name-only", "-z", "--no-renames", from, to, "--")
	switch {
	case err != nil:
		return 0, err
	case truncated:
		return 0, errors.New("too many changed paths to count")
	}
	return strings.Count(paths, "\x00"), nil
}

// mapModules is the digest of the module roots of m, as a kept summary
// records it, and whether m lists every module.
func mapModules(m repoarch.Map) (string, bool) {
	listed := !slices.Contains(m.Incomplete, repoarch.ReasonModules)
	digest, err := reviewcontext.ModulesDigest(reviewcontext.SummaryFacts(m, repoprofile.Conventions{}))
	if err != nil {
		return "", listed
	}
	return digest, listed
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
// summary reports as left out with no_room or not_reached (see
// localreview.CombineCodebaseSummary).
func (s storedSummary) outcome() *localreview.CodebaseSummary {
	switch {
	case !s.found && s.leftOut != "":
		return &localreview.CodebaseSummary{State: localreview.CodebaseSummaryLeftOut, Reason: s.leftOut}
	case !s.found:
		return &localreview.CodebaseSummary{State: localreview.CodebaseSummaryNone}
	}
	value := &localreview.CodebaseSummary{State: localreview.CodebaseSummarySent, Commit: s.record.Commit, FilesChangedSince: s.filesChangedSince, Model: s.record.Model}
	if s.leftOut != "" {
		value.State, value.Reason = localreview.CodebaseSummaryLeftOut, s.leftOut
	}
	return value
}
