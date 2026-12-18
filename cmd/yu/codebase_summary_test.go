package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/georgejieh/da-yu/internal/fileauthority"
	"github.com/georgejieh/da-yu/internal/provider"
	"github.com/georgejieh/da-yu/internal/review"
	"github.com/georgejieh/da-yu/internal/secretscan"
	"github.com/georgejieh/da-yu/localreview"
	"github.com/georgejieh/da-yu/reviewcontext"
)

func runSummaryCommand(t *testing.T, checkout string, args ...string) (int, string, string) {
	t.Helper()
	t.Chdir(checkout)
	var stdout, stderr bytes.Buffer
	code := run(append([]string{"codebase", "summary"}, args...), &stdout, &stderr)
	if strings.Contains(stdout.String()+stderr.String(), remoteTestKey) {
		t.Fatal("yu codebase summary printed the key")
	}
	return code, stdout.String(), stderr.String()
}

func summaryTestRecord(t *testing.T, stdout string) reviewcontext.SummaryRecord {
	t.Helper()
	var record reviewcontext.SummaryRecord
	if err := json.Unmarshal([]byte(stdout), &record); err != nil {
		t.Fatalf("%v:\n%s", err, stdout)
	}
	return record
}

// summaryTestBytes is the input count of a request as it was sent.
func summaryTestBytes(t *testing.T, payload string) uint64 {
	t.Helper()
	request, err := provider.NewRequest(provider.CapabilityReviewV1, "application/json", []byte(payload))
	if err != nil {
		t.Fatal(err)
	}
	return review.ModelRequestInputBytes(request)
}

// summaryTestNumber is the first number the pattern captures in the words
// of stderr.
func summaryTestNumber(t *testing.T, stderr, pattern string) uint64 {
	t.Helper()
	match := regexp.MustCompile(pattern).FindStringSubmatch(strings.Join(strings.Fields(stderr), " "))
	if match == nil {
		t.Fatalf("stderr lacks %s:\n%s", pattern, stderr)
	}
	n, err := strconv.ParseUint(match[1], 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

const summaryTestHeader = "; model text, not checked by Da Yu beyond its citations. A citation shows the place exists, not that the statement follows from it."

// A summary of a small codebase is one request. Its record names the
// commit, the facts, modules and steering it was written from, the model and
// the route, and keeps the statements with their checked citations; the
// citations that do not check and the statement left with none are dropped
// and counted. The record is kept in a private folder, and a second summary
// of the same commit has the same digests. The estimate gives the bytes the
// request sent, exactly.
func TestCodebaseSummaryWritesAndKeepsASummary(t *testing.T) {
	checkout := latestChangeCheckout(t)
	commitFiles(t, checkout, map[string]string{summarySteeringPath: "# Notes\r\nStress the division.\r\n"})
	head := checkoutGit(t, checkout, "rev-parse", "HEAD")
	dir := latestChangeSetup(t, checkout)
	transport := latestFixtureTransport(t)
	code, stdout, stderr := runSummaryCommand(t, checkout, "--format", "json", "--max-cost", "1", "--note", "For a new maintainer.")
	if code != 0 || !slices.Equal(transport.requests, []string{"codebase_summary:gemma4:31b"}) {
		t.Fatalf("exit=%d requests=%v\n%s\n%s", code, transport.requests, stdout, stderr)
	}
	if sent, estimated := summaryTestBytes(t, transport.payloads[0]), summaryTestNumber(t, stderr, `One request of (\d+) bytes for the whole codebase\.`); sent != estimated {
		t.Fatalf("the estimate gave %d bytes, the request sent %d", estimated, sent)
	}
	if !strings.Contains(transport.payloads[0], "Stress the division.") || strings.Contains(transport.payloads[0], "\\r") || !strings.Contains(transport.payloads[0], "For a new maintainer.") {
		t.Fatalf("the steering file or the note was not sent as given:\n%s", transport.payloads[0])
	}
	record := summaryTestRecord(t, stdout)
	digest := regexp.MustCompile(`^[0-9a-f]{64}$`)
	if record.Contract != reviewcontext.SummaryRecordContract || record.SchemaVersion != 1 || record.Commit != head || !digest.MatchString(record.FactsDigest) || !digest.MatchString(record.ModulesDigest) ||
		!digest.MatchString(record.SteeringDigest) || record.Route == "" || record.Model != "gemma4:31b" || record.RequestsSent != 1 || record.Scope.Kind != reviewcontext.SummaryScopeWhole ||
		record.WrittenAt.IsZero() || record.DroppedStatements != 1 || record.DroppedCitations != 2 || record.SecretStatements != 0 {
		t.Fatalf("record %+v", record)
	}
	var statements []reviewcontext.SummaryRecordStatement
	for _, section := range record.Sections {
		statements = append(statements, section.Statements...)
	}
	if len(record.Sections) != len(review.CodebaseSummarySections()) || len(statements) != 2 || len(statements[0].Cites) != 1 || len(statements[1].Cites) != 1 ||
		statements[0].Cites[0].Kind != review.SummaryCiteFile || statements[0].Cites[0].StartLine != 1 {
		t.Fatalf("sections %+v", record.Sections)
	}
	folder := filepath.Join(dir, summaryFolder)
	path := filepath.Join(folder, "summary-"+head[:12]+".json")
	info, err := os.Lstat(folder)
	if err != nil || !fileauthority.PrivateDirectory(folder, info) || !privateTestFile(t, path) {
		t.Fatalf("the summary is not kept privately: %v", err)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if kept := summaryTestRecord(t, string(content)); kept.FactsDigest != record.FactsDigest || kept.Commit != head || len(kept.Sections) != len(record.Sections) {
		t.Fatalf("kept %+v", kept)
	}

	latestFixtureTransport(t)
	code, stdout, stderr = runSummaryCommand(t, checkout, "--format", "json", "--max-cost", "1")
	again := summaryTestRecord(t, stdout)
	if code != 0 || again.FactsDigest != record.FactsDigest || again.ModulesDigest != record.ModulesDigest || again.SteeringDigest != record.SteeringDigest {
		t.Fatalf("a second summary of %s: exit=%d %+v\n%s", head, code, again, stderr)
	}

	latestFixtureTransport(t)
	code, stdout, stderr = runSummaryCommand(t, checkout, "--max-cost", "1")
	want := "Written by gemma4:31b for commit " + initShort(head) + summaryTestHeader + "\nDropped from the model's answers: 1 statement left with no citation that checks, 2 citations that do not check.\n"
	if code != 0 || !strings.HasPrefix(stdout, want) || !strings.Contains(stdout, "\nOverview\n  - Package p divides by its argument. (") || strings.Contains(stdout, "m99") {
		t.Fatalf("text: exit=%d\n%s\n%s", code, stdout, stderr)
	}
	latestFixtureTransport(t)
	code, stdout, stderr = runSummaryCommand(t, checkout, "--max-cost", "1", "--format", "markdown")
	if code != 0 || !strings.HasPrefix(stdout, "Written by `gemma4:31b` for commit "+initShort(head)+summaryTestHeader+"\n") || !strings.Contains(stdout, "\n## Overview\n\n- Package p divides by its argument. (`") ||
		!regexp.MustCompile("`[a-z]+\\.go:1`").MatchString(stdout) {
		t.Fatalf("markdown: exit=%d\n%s\n%s", code, stdout, stderr)
	}
}

// A summary prints its estimate and asks before it sends anything: without
// a terminal and without --max-cost it refuses, and at the question "n"
// sends nothing. A cap below the first request's reservation is refused
// before the question, naming the smallest cap that lets it start, and
// nothing is recorded.
func TestCodebaseSummaryAsksBeforeItSends(t *testing.T) {
	checkout := latestChangeCheckout(t)
	dir, store := codebasePricedSetup(t, checkout)
	transport := latestFixtureTransport(t)
	code, stdout, stderr := runSummaryCommand(t, checkout)
	if code != 2 || stdout != "" || len(transport.requests) != 0 || !initHas(stderr, "Nothing was sent: there is no terminal to ask at, so work that costs money starts only with --max-cost USD, the most it may spend.") ||
		!initHas(stderr, "1 model request, and up to 1 more if an answer is not usable and is asked for again.") {
		t.Fatalf("no terminal: exit=%d requests=%v\n%s", code, transport.requests, stderr)
	}
	codebaseConsentTerminal(t, "n\n")
	code, stdout, stderr = runSummaryCommand(t, checkout, "--max-cost", "1")
	if code != 2 || stdout != "" || len(transport.requests) != 0 || !initHas(stderr, "Start? (y/N):") || !initHas(stderr, "Nothing was sent.") {
		t.Fatalf("no: exit=%d requests=%v\n%s", code, transport.requests, stderr)
	}
	code, stdout, stderr = runSummaryCommand(t, checkout, "--max-cost", "0.01")
	refusal := regexp.MustCompile(`The first request may cost up to \$(\d+\.\d\d), which could pass the cost cap of \$0\.01\. Nothing was sent\. To continue, give --max-cost (\d+\.\d\d) or more\.`).FindStringSubmatch(strings.Join(strings.Fields(stderr), " "))
	if code != 2 || stdout != "" || len(transport.requests) != 0 || refusal == nil || refusal[1] != refusal[2] || initHas(stderr, "Start?") {
		t.Fatalf("cap: exit=%d requests=%v\n%s", code, transport.requests, stderr)
	}
	if entries := spendingMonthEntries(t, store); len(entries) != 0 {
		t.Fatalf("a summary that did not start was recorded: %+v", entries)
	}
	if _, err := os.Lstat(filepath.Join(dir, summaryFolder)); !os.IsNotExist(err) {
		t.Fatalf("a summary that did not start was kept: %v", err)
	}
	codebaseConsentTerminal(t, "y\n")
	code, _, stderr = runSummaryCommand(t, checkout)
	if code != 0 || len(transport.requests) != 1 || len(spendingMonthEntries(t, store)) != 1 {
		t.Fatalf("yes: exit=%d requests=%v\n%s", code, transport.requests, stderr)
	}
}

// The fifth summary removes the oldest by write time; the four newest stay.
func TestCodebaseSummaryKeepsTheNewestFour(t *testing.T) {
	checkout := latestChangeCheckout(t)
	dir := latestChangeSetup(t, checkout)
	folder := filepath.Join(dir, summaryFolder)
	var heads []string
	start := time.Now().Add(-24 * time.Hour)
	for i := range 5 {
		commitFiles(t, checkout, map[string]string{"n.go": "package p\nconst N = " + strconv.Itoa(i) + "\n"})
		heads = append(heads, checkoutGit(t, checkout, "rev-parse", "HEAD"))
		latestFixtureTransport(t)
		if code, stdout, stderr := runSummaryCommand(t, checkout, "--format", "json", "--max-cost", "1"); code != 0 {
			t.Fatalf("summary %d: exit=%d\n%s\n%s", i, code, stdout, stderr)
		}
		if i < 4 {
			at := start.Add(time.Duration(i) * time.Hour)
			if err := os.Chtimes(filepath.Join(folder, "summary-"+heads[i][:12]+".json"), at, at); err != nil {
				t.Fatal(err)
			}
		}
	}
	for i, head := range heads {
		_, err := os.Lstat(filepath.Join(folder, "summary-"+head[:12]+".json"))
		if (i == 0) != os.IsNotExist(err) {
			t.Fatalf("summary %d: %v", i, err)
		}
	}
}

// summarySplitCheckout is latestChangeCheckout with three Go modules, each
// a program whose main file opens with a long comment, so the whole
// codebase takes more bytes than any one module.
func summarySplitCheckout(t *testing.T) string {
	t.Helper()
	checkout := latestChangeCheckout(t)
	files := map[string]string{}
	for _, name := range []string{"alpha", "beta", "gamma"} {
		files[name+"/go.mod"] = "module example.com/" + name + "\n\ngo 1.22\n"
		files[name+"/main.go"] = "package main\n\n" + strings.Repeat("// The "+name+" service reads its requests and writes the answers.\n", 80) + "func main() { Run() }\n\nfunc Run() {}\n"
	}
	commitFiles(t, checkout, files)
	return checkout
}

// Over a ceiling the whole codebase does not fit, a summary sends one
// request per module, in module order, then one merge of their summaries,
// and keeps the merged summary. The estimate gives the bytes of the module
// requests exactly; the merge's are expected from one statement per section
// of each module summary, so the request sent, from the fixture's two
// statements per module, is at most the expected bytes and more than half
// of them. A cap that stops the summary after its first requests keeps
// nothing and says what was spent.
func TestCodebaseSummarySplitsByModuleOverTheCeiling(t *testing.T) {
	checkout := summarySplitCheckout(t)
	head := checkoutGit(t, checkout, "rev-parse", "HEAD")
	dir := latestChangeSetupPriced(t, checkout, "10000000", "2000000", "1000000", "--specialists", "none")
	store := codebaseTestStore(t)
	transport := latestFixtureTransport(t)
	code, _, stderr := runSummaryCommand(t, checkout)
	whole := summaryTestNumber(t, stderr, `One request of (\d+) bytes for the whole codebase\.`)
	if code != 2 || len(transport.requests) != 0 {
		t.Fatalf("estimate: exit=%d requests=%v\n%s", code, transport.requests, stderr)
	}
	previous := summaryCeiling
	summaryCeiling = func(localreview.EstimatedRoutes) uint64 { return whole - 1 }
	t.Cleanup(func() { summaryCeiling = previous })

	code, _, stderr = runSummaryCommand(t, checkout, "--max-cost", "0.01")
	first := regexp.MustCompile(`give --max-cost (\d+)\.(\d\d) or more`).FindStringSubmatch(strings.Join(strings.Fields(stderr), " "))
	if code != 2 || first == nil || len(transport.requests) != 0 || !initHas(stderr, "The codebase does not fit one request:") {
		t.Fatalf("first reservation: exit=%d\n%s", code, stderr)
	}
	dollars, _ := strconv.Atoi(first[1])
	cents, _ := strconv.Atoi(first[2])
	cents += 100*dollars + 1
	capped := strconv.Itoa(cents/100) + "." + strconv.Itoa(cents%100/10) + strconv.Itoa(cents%10)
	code, stdout, stderr := runSummaryCommand(t, checkout, "--max-cost", capped, "--format", "json")
	sent := len(transport.requests)
	if code != 3 || stdout != "" || sent == 0 || !initHas(stderr, "Stopped after "+strconv.Itoa(sent)+" of ") || !initHas(stderr, "no summary was kept.") {
		t.Fatalf("cap %s: exit=%d requests=%v\n%s", capped, code, transport.requests, stderr)
	}
	if _, err := os.Lstat(filepath.Join(dir, summaryFolder, "summary-"+head[:12]+".json")); !os.IsNotExist(err) {
		t.Fatalf("a summary stopped at the cap was kept: %v", err)
	}
	if entries := spendingMonthEntries(t, store); len(entries) != sent {
		t.Fatalf("%d requests sent, %d recorded", sent, len(entries))
	}

	transport = latestFixtureTransport(t)
	code, stdout, stderr = runSummaryCommand(t, checkout, "--max-cost", "5", "--format", "json")
	record := summaryTestRecord(t, stdout)
	modules := len(record.Scope.Modules)
	if code != 0 || record.Scope.Kind != reviewcontext.SummaryScopeModules || modules < 3 || len(record.Scope.LeftOut) != 0 || len(transport.payloads) != modules+1 || record.RequestsSent != modules+1 {
		t.Fatalf("split: exit=%d requests=%v %+v\n%s", code, transport.requests, record.Scope, stderr)
	}
	var kinds []string
	var moduleBytes uint64
	for i, payload := range transport.payloads {
		var asked struct {
			Scope struct {
				Kind   string `json:"kind"`
				Module string `json:"module"`
			} `json:"scope"`
		}
		if err := json.Unmarshal([]byte(payload), &asked); err != nil {
			t.Fatal(err)
		}
		kinds = append(kinds, asked.Scope.Kind)
		if i < modules {
			moduleBytes += summaryTestBytes(t, payload)
		}
	}
	if want := append(slices.Repeat([]string{"module"}, modules), "merge"); !slices.Equal(kinds, want) {
		t.Fatalf("requests in order %v, want %v", kinds, want)
	}
	estimated := summaryTestNumber(t, stderr, `module requests of (\d+) bytes together`)
	expectedMerge := summaryTestNumber(t, stderr, `then one merge request of about (\d+) bytes`)
	merge := summaryTestBytes(t, transport.payloads[modules])
	if estimated != moduleBytes || merge > expectedMerge || 2*merge <= expectedMerge || merge >= whole {
		t.Fatalf("module requests %d bytes, estimated %d; merge %d bytes, expected %d", moduleBytes, estimated, merge, expectedMerge)
	}
	if record.Sections[0].ID != "overview" || len(record.Sections[0].Statements) != 1 || record.Sections[0].Statements[0].Cites[0].Kind != review.SummaryCiteModule {
		t.Fatalf("merged %+v", record.Sections)
	}
}

// A secret in the steering file stops the summary before anything is
// sent, and names where it was found.
func TestScanHelperStopsASummaryWithASecretInItsSteeringFile(t *testing.T) {
	if os.Getenv(scanHelperIntegrationVariable) != "1" {
		t.Skip("set " + scanHelperIntegrationVariable + "=1 to build and run the real scan helper")
	}
	config := buildScanHelperForReview(t, t.TempDir())
	generation, verification := localReviewGenerationSanitizer, localReviewVerificationSanitizer
	scanner := localReviewScanner
	localReviewGenerationSanitizer, localReviewVerificationSanitizer = nil, nil
	localReviewScanner = func(ctx context.Context, stderr io.Writer) (secretscan.ReviewSessionOpener, error) {
		return prepareReviewScanner(ctx, stderr, config)
	}
	t.Cleanup(func() {
		localReviewGenerationSanitizer, localReviewVerificationSanitizer, localReviewScanner = generation, verification, scanner
	})
	checkout := latestChangeCheckout(t)
	commitFiles(t, checkout, map[string]string{summarySteeringPath: "Explain the division.\nThe deploy key is " + syntheticGitHubToken() + "\n"})
	dir := latestChangeSetup(t, checkout)
	transport := latestFixtureTransport(t)
	code, stdout, stderr := runSummaryCommand(t, checkout, "--max-cost", "1")
	if code != 3 || stdout != "" || len(transport.requests) != 0 || !initHas(stderr, "The secret scan found a secret in the "+review.SummaryInputSteering+"; that request was not sent. Nothing was sent.") {
		t.Fatalf("exit=%d requests=%v\n%s\n%s", code, transport.requests, stdout, stderr)
	}
	if _, err := os.Lstat(filepath.Join(dir, summaryFolder)); !os.IsNotExist(err) {
		t.Fatalf("a refused summary was kept: %v", err)
	}
}

// Headings are ATX headings outside fenced code, as written.
func TestMarkdownHeadingsSkipCodeFences(t *testing.T) {
	content := "# Title\r\ntext\n```sh\n# not a heading\n```\n  ## Usage ##\n#hashtag\n~~~\n# no\n~~~\n    # indented code\n###### Six\n####### seven\n"
	var got []string
	for _, h := range markdownHeadings([]byte(content)) {
		got = append(got, strconv.Itoa(h.line)+":"+h.text)
	}
	if want := []string{"1:# Title", "6:## Usage ##", "12:###### Six"}; !slices.Equal(got, want) {
		t.Fatalf("headings %q, want %q", got, want)
	}
}

// The steering file is sent with LF line breaks, cut at its last line break
// within its bound, and refused when it holds a control character.
func TestSummarySteeringText(t *testing.T) {
	if text, cut, ok := summarySteeringText([]byte("a\r\nb\n")); !ok || text != "a\nb" || cut != 0 {
		t.Fatalf("%q %d %v", text, cut, ok)
	}
	long := strings.Repeat("line of notes\n", 1000)
	text, cut, ok := summarySteeringText([]byte(long))
	if !ok || len(text) > review.MaxSummarySteeringBytes || !strings.HasSuffix(text, "line of notes") || cut != len(strings.TrimSpace(long))-len(text) {
		t.Fatalf("%d bytes kept, %d cut", len(text), cut)
	}
	if _, _, ok := summarySteeringText([]byte("bell\a")); ok {
		t.Fatal("a control character was accepted")
	}
}
