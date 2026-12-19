package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/georgejieh/da-yu/internal/fileauthority"
	"github.com/georgejieh/da-yu/localreview"
	"github.com/georgejieh/da-yu/repoarch"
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
// one Git could not compare in time, or one of another commit when the map
// lists only some modules.
func TestKeptSummarySelection(t *testing.T) {
	checkout := latestChangeCheckout(t)
	dir := latestChangeSetup(t, checkout)
	commitFiles(t, checkout, map[string]string{summarySteeringPath: "# Notes\n"})
	record := writeTestSummary(t, checkout)
	head, base := record.Commit, checkoutGit(t, checkout, "rev-parse", "main")
	ctx := context.Background()
	find := func(commit, modules string) storedSummary {
		return findStoredSummary(ctx, dir, checkout, commit, modules, true)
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
	if s := findStoredSummary(canceled, dir, checkout, head, record.ModulesDigest, true); s.leftOut != localreview.CodebaseSummaryNotCountedInTime || s.notRead == 0 {
		t.Fatalf("no time left: %+v", s)
	}
	if s := findStoredSummary(ctx, dir, checkout, later, record.ModulesDigest, false); !s.found || s.leftOut != localreview.CodebaseSummaryModulesNotListed || s.filesChangedSince != nil {
		t.Fatalf("some modules not listed: %+v", s)
	}
	if s := findStoredSummary(ctx, dir, checkout, head, record.ModulesDigest, false); !s.found || s.leftOut != "" {
		t.Fatalf("some modules not listed, the summary's own commit: %+v", s)
	}
	if s := findStoredSummary(ctx, dir, "", head, record.ModulesDigest, true); s.found || s.leftOut != localreview.CodebaseSummaryNotChecked {
		t.Fatalf("no checkout: %+v", s)
	}
	commitFiles(t, checkout, map[string]string{summarySteeringPath: "# Other notes\n"})
	steered := checkoutGit(t, checkout, "rev-parse", "HEAD")
	if s := find(steered, record.ModulesDigest); s.record.Commit != head || s.leftOut != localreview.CodebaseSummarySteeringChanged {
		t.Fatalf("steering changed: %+v", s)
	}
}

// A change review sends the summary kept for its base to every finder, a
// specialist's too, and never to the checker, which sees no conventions
// either, and its result says what it did with it: nothing in text and
// none in JSON when none is kept, and left out with the reason once the
// steering file changed.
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
		strings.Contains(generation, `"cites"`) || strings.Contains(verification, "codebase_summary") || strings.Contains(verification, "Package p divides by its argument.") ||
		strings.Contains(verification, `"conventions":`) || strings.Contains(verification, `"conventions_not_listed":`) {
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

// A summary is shown with every string of its record made safe for the
// terminal or for Markdown, whatever the record holds.
func TestSummaryTextEscapesTheRecord(t *testing.T) {
	r := reviewcontext.SummaryRecord{Model: "gemma\x1b[2J", Commit: strings.Repeat("c", 40), Sections: []reviewcontext.SummaryRecordSection{{ID: "overview", Statements: []reviewcontext.SummaryRecordStatement{{
		Text:  "Package p\x1b]8;;x\x07 divides.",
		Cites: []reviewcontext.SummaryRecordCitation{{Kind: "module\x1b[31m", Label: "p\x1b[1m", Path: "a\x1b[2J.go", StartLine: 1, EndLine: 2}},
	}}}}}
	for name, shown := range map[string]string{"text": summaryText(r), "markdown": summaryMarkdown(r)} {
		if strings.ContainsAny(shown, "\x1b\x07") {
			t.Errorf("%s holds a control character: %q", name, shown)
		}
	}
	if markdown := summaryMarkdown(r); !strings.Contains(markdown, "module?\\[31m `p?[1m` at `a?[2J.go:1-2`") {
		t.Errorf("markdown citation: %q", markdown)
	}
}

// placeSummary writes r into the setup folder dir under name, as a record
// the writer did not prune.
func placeSummary(t *testing.T, dir, name string, r reviewcontext.SummaryRecord) {
	t.Helper()
	encoded, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := fileauthority.ReplaceProtectedFile(context.Background(), filepath.Join(dir, summaryFolder, name), encoded, fileauthority.MaxProtectedWriteBytes, nil); err != nil {
		t.Fatal(err)
	}
}

// Of summaries kept for ancestors on both sides of a merge, those another
// descends from are dropped first and the newest of the rest is used,
// whenever a dropped one was written. A record Git cannot place is skipped
// when another is selected, and makes the outcome not_checked when none is.
func TestKeptSummarySelectionAcrossAMerge(t *testing.T) {
	checkout := latestChangeCheckout(t)
	dir := latestChangeSetup(t, checkout)
	record := writeTestSummary(t, checkout)
	fork := checkoutGit(t, checkout, "rev-parse", "HEAD")
	checkoutGit(t, checkout, "checkout", "-q", "-b", "side")
	commitFiles(t, checkout, map[string]string{"a1.go": "package p\n"})
	a := checkoutGit(t, checkout, "rev-parse", "HEAD")
	commitFiles(t, checkout, map[string]string{"b1.go": "package p\n"})
	b := checkoutGit(t, checkout, "rev-parse", "HEAD")
	checkoutGit(t, checkout, "checkout", "-q", "-b", "other", fork)
	commitFiles(t, checkout, map[string]string{"x1.go": "package p\n"})
	x := checkoutGit(t, checkout, "rev-parse", "HEAD")
	checkoutGit(t, checkout, "merge", "-q", "--no-ff", "-m", "merge", "side")
	merge := checkoutGit(t, checkout, "rev-parse", "HEAD")
	for commit, hours := range map[string]int{a: 3, x: 2, b: 1} {
		kept := record
		kept.Commit, kept.WrittenAt = commit, record.WrittenAt.Add(time.Duration(hours)*time.Hour)
		placeSummary(t, dir, "summary-"+shortCommit(commit)+".json", kept)
	}
	ctx := context.Background()
	if s := findStoredSummary(ctx, dir, checkout, merge, record.ModulesDigest, true); !s.found || s.record.Commit != x || s.leftOut != "" {
		t.Fatalf("selected %s for the merge, want %s: %+v", s.record.Commit, x, s)
	}

	unknown := record
	unknown.Commit, unknown.WrittenAt = strings.Repeat("e", 40), record.WrittenAt.Add(4*time.Hour)
	placeSummary(t, dir, "summary-"+shortCommit(unknown.Commit)+".json", unknown)
	if s := findStoredSummary(ctx, dir, checkout, merge, record.ModulesDigest, true); !s.found || s.record.Commit != x || s.leftOut != "" {
		t.Fatalf("a record Git cannot place hid the selection: %+v", s)
	}
	if s := findStoredSummary(ctx, dir, checkout, record.Commit, record.ModulesDigest, true); !s.found || s.record.Commit != record.Commit {
		t.Fatalf("the fork's own summary: %+v", s)
	}
	for _, commit := range []string{a, b, x, record.Commit} {
		if err := os.Remove(filepath.Join(dir, summaryFolder, "summary-"+shortCommit(commit)+".json")); err != nil {
			t.Fatal(err)
		}
	}
	if s := findStoredSummary(ctx, dir, checkout, merge, record.ModulesDigest, true); !s.found || s.record.Commit != unknown.Commit || s.leftOut != localreview.CodebaseSummaryNotChecked {
		t.Fatalf("only a record Git cannot place: %+v", s)
	}
}

// A selection lists at most maxSummaryEntriesListed entries and reads at
// most maxSummaryRecordsRead records, counting those it listed and did not
// read; it never follows a link or reads an entry that is not a regular
// file.
func TestKeptSummarySelectionReadsABoundedFolder(t *testing.T) {
	checkout := latestChangeCheckout(t)
	dir := latestChangeSetup(t, checkout)
	record := writeTestSummary(t, checkout)
	folder := filepath.Join(dir, summaryFolder)
	elsewhere := filepath.Join(t.TempDir(), "summary.json")
	encoded, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(elsewhere, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	linked := "summary-" + strings.Repeat("a", 12) + ".json"
	if err := os.Symlink(elsewhere, filepath.Join(folder, linked)); err != nil {
		t.Logf("no symbolic link: %v", err)
	}
	if err := os.Mkdir(filepath.Join(folder, "summary-"+strings.Repeat("b", 12)+".json"), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if s := findStoredSummary(ctx, dir, checkout, record.Commit, record.ModulesDigest, true); !s.found || s.record.Commit != record.Commit || s.unreadable != 0 || s.notRead != 0 {
		t.Fatalf("a link and a folder: %+v", s)
	}
	fakeCommit := func(i int) string { return fmt.Sprintf("%012x", i+1) + strings.Repeat("0", 28) }
	for i := range maxSummaryRecordsRead + 6 {
		fake := record
		fake.Commit = fakeCommit(i)
		placeSummary(t, dir, "summary-"+shortCommit(fake.Commit)+".json", fake)
	}
	if s := findStoredSummary(ctx, dir, checkout, record.Commit, record.ModulesDigest, true); s.notRead != 7 || s.unreadable != 0 {
		t.Fatalf("%d records: %d not read, %d unreadable", maxSummaryRecordsRead+7, s.notRead, s.unreadable)
	}

	crowded := t.TempDir()
	keepTestSummary(t, crowded, record)
	for i := range maxSummaryEntriesListed + 40 {
		fake := record
		fake.Commit = fakeCommit(i)
		placeSummary(t, crowded, "summary-"+shortCommit(fake.Commit)+".json", fake)
	}
	if s := findStoredSummary(ctx, crowded, checkout, record.Commit, record.ModulesDigest, true); s.notRead > maxSummaryEntriesListed-maxSummaryRecordsRead || s.notRead < maxSummaryEntriesListed-maxSummaryRecordsRead-1 {
		t.Fatalf("%d records: %d not read", maxSummaryEntriesListed+41, s.notRead)
	}
}

// The files changed since a summary's commit are counted from the trees
// alone: a changed file counts once and a renamed one twice.
func TestFilesChangedBetweenCountsPaths(t *testing.T) {
	checkout := latestChangeCheckout(t)
	from := checkoutGit(t, checkout, "rev-parse", "HEAD")
	checkoutGit(t, checkout, "mv", "caller.go", "consumer.go")
	commitFiles(t, checkout, map[string]string{"a.go": "package p\n"})
	to := checkoutGit(t, checkout, "rev-parse", "HEAD")
	ctx := context.Background()
	if n, err := filesChangedBetween(ctx, checkout, from, to); err != nil || n != 3 {
		t.Fatalf("a change and a rename: %d, %v", n, err)
	}
	if n, err := filesChangedBetween(ctx, checkout, to, to); err != nil || n != 0 {
		t.Fatalf("no change: %d, %v", n, err)
	}
	if _, err := filesChangedBetween(ctx, checkout, from, strings.Repeat("e", 40)); err == nil {
		t.Fatal("an unknown commit was counted")
	}
}

// A map that lists only some modules says so to the selection.
func TestMapModulesSaysWhenModulesAreNotListed(t *testing.T) {
	if _, listed := mapModules(repoarch.Map{}); !listed {
		t.Fatal("a complete map is not listed")
	}
	if _, listed := mapModules(repoarch.Map{Incomplete: []string{repoarch.ReasonModules}}); listed {
		t.Fatal("a map past its module limit is listed")
	}
}

// A review run with --directory reads the kept summaries of that setup
// folder, not of the one discovery would find.
func TestReviewReadsTheKeptSummaryOfItsSetupFolder(t *testing.T) {
	keyStoreForTest(t)
	clearSessionKeys(t)
	spendingTestStore(t)
	remoteScannerInstalled(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("DA_YU_PROVIDER_REMOTE_TEST", remoteTestKey)
	args, dir := remoteBootstrapArgs(t, "ollama-cloud")
	checkout := args[slices.Index(args, "--checkout")+1]
	remoteBootstrapInvoke(t, args, 0)
	record := writeTestSummary(t, checkout, "--directory", dir, "--commit", "refs/heads/base")
	latestFixtureTransport(t)
	code, stdout, stderr := runReviewCommand(t, checkout, "--directory", dir, "--no-checks", "--base", "refs/heads/base", "--head", "refs/heads/review", "--format", "json")
	if code != 4 || !strings.Contains(stdout, `"codebase_summary":{"state":"sent","commit":"`+record.Commit+`","files_changed_since":0,`) {
		t.Fatalf("exit=%d\n%s\n%s", code, stdout, stderr)
	}
}
