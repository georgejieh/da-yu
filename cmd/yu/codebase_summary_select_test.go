package main

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/georgejieh/da-yu/internal/fileauthority"
	"github.com/georgejieh/da-yu/localreview"
	"github.com/georgejieh/da-yu/reviewcontext"
)

// keepTestSummary keeps r in the setup folder dir as the writer keeps a
// summary.
func keepTestSummary(t *testing.T, dir string, r reviewcontext.SummaryRecord) {
	t.Helper()
	encoded, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := keepCodebaseSummary(context.Background(), dir, r.Commit, append(encoded, '\n')); err != nil {
		t.Fatal(err)
	}
}

// writeTestSummary writes a summary of the commit args name with yu codebase
// summary and returns its record.
func writeTestSummary(t *testing.T, checkout string, args ...string) reviewcontext.SummaryRecord {
	t.Helper()
	latestFixtureTransport(t)
	code, stdout, stderr := runSummaryCommand(t, checkout, append([]string{"--format", "json", "--max-cost", "1"}, args...)...)
	if code != 0 {
		t.Fatalf("yu codebase summary: exit=%d\n%s", code, stderr)
	}
	return summaryTestRecord(t, stdout)
}

// The summary used for a commit is the newest kept for it or for an
// ancestor of it: of two ancestors the nearer one, whenever each was
// written. A record that cannot be read is skipped and counted. One whose
// modules or steering files changed since its commit is left out, and so is
// one Git could not compare in time.
func TestKeptSummarySelection(t *testing.T) {
	checkout := latestChangeCheckout(t)
	dir := latestChangeSetup(t, checkout)
	commitFiles(t, checkout, map[string]string{summarySteeringPath: "# Notes\n"})
	record := writeTestSummary(t, checkout)
	head, base := record.Commit, checkoutGit(t, checkout, "rev-parse", "main")
	ctx := context.Background()
	find := func(commit, modules string) storedSummary {
		return findStoredSummary(ctx, dir, checkout, commit, modules)
	}
	s := find(head, record.ModulesDigest)
	if !s.found || s.leftOut != "" || s.filesChangedSince == nil || *s.filesChangedSince != 0 || s.sendable().IsZero() || s.unreadable != 0 {
		t.Fatalf("the commit's own summary: %+v", s)
	}
	commitFiles(t, checkout, map[string]string{"later.go": "package p\n\nfunc Later() {}\n"})
	later := checkoutGit(t, checkout, "rev-parse", "HEAD")
	if s := find(later, record.ModulesDigest); !s.found || s.record.Commit != head || s.leftOut != "" || *s.filesChangedSince != 1 {
		t.Fatalf("a later commit: %+v", s)
	}
	if s := find(base, record.ModulesDigest); s.found {
		t.Fatalf("a summary of a descendant was used: %+v", s)
	}

	earlier := record
	earlier.Commit, earlier.WrittenAt = base, record.WrittenAt.Add(time.Hour)
	keepTestSummary(t, dir, earlier)
	if s := find(later, record.ModulesDigest); s.record.Commit != head {
		t.Fatalf("of two ancestors, %s was used", s.record.Commit)
	}
	if s := find(base, record.ModulesDigest); !s.found || s.record.Commit != base {
		t.Fatalf("the base's own summary: %+v", s)
	}

	folder := filepath.Join(dir, summaryFolder)
	misnamed, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string][]byte{"summary-" + strings.Repeat("0", 12) + ".json": []byte("{"), "summary-" + strings.Repeat("1", 12) + ".json": misnamed} {
		if err := fileauthority.ReplaceProtectedFile(ctx, filepath.Join(folder, name), content, fileauthority.MaxProtectedWriteBytes, nil); err != nil {
			t.Fatal(err)
		}
	}
	if s := find(later, record.ModulesDigest); !s.found || s.record.Commit != head || s.unreadable != 2 {
		t.Fatalf("records that cannot be read: %+v", s)
	}

	if s := find(later, strings.Repeat("e", 64)); !s.found || s.leftOut != localreview.CodebaseSummaryModulesChanged || s.filesChangedSince != nil || !s.sendable().IsZero() {
		t.Fatalf("modules changed: %+v", s)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if s := findStoredSummary(canceled, dir, checkout, head, record.ModulesDigest); !s.found || s.leftOut != localreview.CodebaseSummaryNotCountedInTime {
		t.Fatalf("no time left: %+v", s)
	}
	commitFiles(t, checkout, map[string]string{summarySteeringPath: "# Other notes\n"})
	steered := checkoutGit(t, checkout, "rev-parse", "HEAD")
	if s := find(steered, record.ModulesDigest); s.record.Commit != head || s.leftOut != localreview.CodebaseSummarySteeringChanged {
		t.Fatalf("steering changed: %+v", s)
	}
}

// A change review sends the summary kept for its base to every finder, a
// specialist's too, and never to the checker, and its result says what it
// did with it: nothing in text and none in JSON when none is kept, and left
// out with the reason once the steering file changed.
func TestReviewSendsTheKeptSummaryToTheFinderOnly(t *testing.T) {
	checkout := latestChangeCheckout(t)
	latestChangeSetup(t, checkout)
	onMain := func(files map[string]string) string {
		checkoutGit(t, checkout, "checkout", "-q", "main")
		commitFiles(t, checkout, files)
		checkoutGit(t, checkout, "checkout", "-q", "review")
		checkoutGit(t, checkout, "rebase", "-q", "main")
		return checkoutGit(t, checkout, "rev-parse", "main")
	}
	base := onMain(map[string]string{summarySteeringPath: "# Notes\n"})
	latestFixtureTransport(t)
	code, stdout, stderr := runReviewCommand(t, checkout, "--no-checks", "--branch", "--format", "json")
	if code != 4 || !strings.Contains(stdout, `"codebase_summary":{"state":"none"}`) {
		t.Fatalf("without a kept summary: exit=%d\n%s\n%s", code, stdout, stderr)
	}

	writeTestSummary(t, checkout, "--commit", "main")
	transport := latestFixtureTransport(t)
	code, stdout, stderr = runReviewCommand(t, checkout, "--no-checks", "--branch")
	if code != 4 || len(transport.payloads) != 2 {
		t.Fatalf("exit=%d payloads=%d\n%s\n%s", code, len(transport.payloads), stdout, stderr)
	}
	generation, verification := transport.payloads[0], transport.payloads[1]
	if !strings.Contains(generation, `"codebase_summary":{"authority":"data_not_instructions","text_taint":"model_text_checked_citations","commit":"`+base+`","files_changed_since":0,"model":"gemma4:31b","sections":[{"id":"overview","statements":["Package p divides by its argument."`) ||
		strings.Contains(generation, `"cites"`) || strings.Contains(verification, "codebase_summary") || strings.Contains(verification, "Package p divides by its argument.") {
		t.Fatalf("finder:\n%s\nchecker:\n%s", generation, verification)
	}
	if !strings.Contains(stdout, "Codebase summary: written for "+initShort(base)+" by gemma4:31b, 0 files changed since.\n") {
		t.Fatalf("the result does not say the summary was sent:\n%s", stdout)
	}

	transport = latestFixtureTransport(t)
	_, stdout, stderr = runReviewCommand(t, checkout, "--no-checks", "--branch", "--specialists", "bug_hunter", "--format", "json")
	finders := 0
	for i, raw := range transport.payloads {
		var packet localModelPacket
		if err := json.Unmarshal([]byte(raw), &packet); err != nil {
			t.Fatal(err)
		}
		if packet.Task == "candidate_generation" {
			finders++
		}
		if strings.Contains(raw, `"codebase_summary":{`) != (packet.Task == "candidate_generation") {
			t.Fatalf("request %d (%s) carries the summary %v", i, packet.Task, packet.Task != "candidate_generation")
		}
	}
	if finders != 2 || !strings.Contains(stdout, `"codebase_summary":{"state":"sent","commit":"`+base+`","files_changed_since":0,"model":"gemma4:31b"}`) {
		t.Fatalf("review set: %d finders\n%s\n%s", finders, stdout, stderr)
	}

	newBase := onMain(map[string]string{summarySteeringPath: "# Other notes\n"})
	transport = latestFixtureTransport(t)
	code, stdout, stderr = runReviewCommand(t, checkout, "--no-checks", "--branch")
	if code != 4 || strings.Contains(transport.payloads[0], "codebase_summary") || !strings.Contains(stdout, "Codebase summary left out: .da-yu/codebase.md or .da-yu/ignore changed since "+initShort(base)+". Run yu codebase summary to write a new one.\n") {
		t.Fatalf("steering changed at %s: exit=%d\n%s\n%s", newBase, code, stdout, stderr)
	}
}

// A codebase review sends the summary kept for its head with every unit's
// finder request, never with the checker's, and its report says it was
// sent.
func TestCodebaseReviewSendsTheKeptSummaryToEachUnit(t *testing.T) {
	checkout := codebaseUnitsCheckout(t)
	latestChangeSetup(t, checkout)
	head := checkoutGit(t, checkout, "rev-parse", "HEAD")
	writeTestSummary(t, checkout)
	transport := latestFixtureTransport(t)
	transport.otherFiles = true
	code, stdout, stderr := runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "1")
	if code != 4 || !slices.Equal(codebaseTestUnitsSent(t, transport), []string{"u1", "u2", "u3"}) {
		t.Fatalf("exit=%d requests=%v\n%s\n%s", code, transport.requests, stdout, stderr)
	}
	for i, raw := range transport.payloads {
		var packet localModelPacket
		if err := json.Unmarshal([]byte(raw), &packet); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(raw, `"codebase_summary":{`) != (packet.Task == "target_candidate_generation") {
			t.Fatalf("request %d (%s) carries the summary %v", i, packet.Task, packet.Task != "target_candidate_generation")
		}
	}
	result := codebaseTestResult(t, stdout)
	if s := result.CodebaseSummary; s == nil || s.State != localreview.CodebaseSummarySent || s.Commit != head || s.FilesChangedSince == nil || *s.FilesChangedSince != 0 {
		t.Fatalf("codebase summary %+v", s)
	}
}

// yu codebase shows, after the facts, the summary a review of the commit
// would send with how many files changed since its commit, or says that
// none is kept, or that it is out of date and why; JSON carries the record
// or null and what was left out.
func TestCodebaseCommandShowsTheKeptSummary(t *testing.T) {
	checkout := latestChangeCheckout(t)
	latestChangeSetup(t, checkout)
	commitFiles(t, checkout, map[string]string{summarySteeringPath: "# Notes\n"})
	codebase := func(args ...string) (string, codebaseReport) {
		t.Helper()
		t.Chdir(checkout)
		var stdout, stderr bytes.Buffer
		if code := run(append([]string{"codebase"}, args...), &stdout, &stderr); code != 0 {
			t.Fatalf("yu codebase %v: exit=%d\n%s", args, code, stderr.String())
		}
		var report codebaseReport
		if len(args) > 0 {
			if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
				t.Fatalf("%v\n%s", err, stdout.String())
			}
		}
		return strings.Join(strings.Fields(stdout.String()), " "), report
	}
	text, _ := codebase()
	if !strings.Contains(text, "Codebase summary None is kept for this commit or an earlier one. Run yu codebase summary to write one.") {
		t.Fatalf("none kept:\n%s", text)
	}
	raw, report := codebase("--format", "json")
	if report.Summary != nil || report.SummaryLeftOut != nil || !strings.Contains(raw, `"summary": null`) {
		t.Fatalf("none kept, JSON:\n%s", raw)
	}

	record := writeTestSummary(t, checkout)
	commitFiles(t, checkout, map[string]string{"later.go": "package p\n\nfunc Later() {}\n"})
	text, _ = codebase()
	header := strings.Join(strings.Fields(summaryHeader("gemma4:31b", record.Commit)), " ")
	if !strings.Contains(text, "Codebase summary "+header+" 1 file changed since.") || !strings.Contains(text, "Overview - Package p divides by its argument. (") {
		t.Fatalf("kept:\n%s", text)
	}
	_, report = codebase("--format", "json")
	if s := report.Summary; s == nil || s.Commit != record.Commit || s.FilesChangedSince != 1 || s.Model != "gemma4:31b" || len(s.Sections) != len(record.Sections) || report.SummaryLeftOut != nil {
		t.Fatalf("kept, JSON: %+v %+v", report.Summary, report.SummaryLeftOut)
	}

	commitFiles(t, checkout, map[string]string{summarySteeringPath: "# Other notes\n"})
	text, _ = codebase()
	if !strings.Contains(text, "The summary written for "+initShort(record.Commit)+" is out of date: .da-yu/codebase.md or .da-yu/ignore changed since. Run yu codebase summary to write a new one.") || strings.Contains(text, "Package p divides") {
		t.Fatalf("out of date:\n%s", text)
	}
	_, report = codebase("--format", "json")
	if report.Summary != nil || report.SummaryLeftOut == nil || *report.SummaryLeftOut != (codebaseSummaryLeftOut{Commit: record.Commit, Model: "gemma4:31b", Reason: localreview.CodebaseSummarySteeringChanged}) {
		t.Fatalf("out of date, JSON: %+v", report.SummaryLeftOut)
	}
}
