package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	modelhandler "github.com/georgejieh/da-yu/handlers/model"
	"github.com/georgejieh/da-yu/internal/fileauthority"
	"github.com/georgejieh/da-yu/internal/provider"
	"github.com/georgejieh/da-yu/internal/review"
	"github.com/georgejieh/da-yu/internal/secretscan"
	"github.com/georgejieh/da-yu/internal/testsupport"
	"github.com/georgejieh/da-yu/localreview"
	"github.com/georgejieh/da-yu/reviewcontext"
	"github.com/georgejieh/da-yu/spending"
)

// runSummaryCommand runs yu codebase summary in checkout. With the clean
// sanitizer, its requests are refused unless the files the command gives
// the secret scan hold each text they send.
func runSummaryCommand(t *testing.T, checkout string, args ...string) (int, string, string) {
	t.Helper()
	t.Chdir(checkout)
	if clean, ok := localReviewGenerationSanitizer.(testsupport.CleanGenerationSanitizer); ok {
		localReviewGenerationSanitizer = testsupport.FileCheckingGenerationSanitizer{}
		defer func() { localReviewGenerationSanitizer = clean }()
	}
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

// summaryUncitedAnswer answers with one statement in each section citing
// only a fact no request lists, so every statement is dropped.
func summaryUncitedAnswer([]byte) map[string]any {
	sections := []any{}
	for _, id := range review.CodebaseSummarySections() {
		statement := map[string]any{"text": "Nothing here checks.", "cites": []any{map[string]any{"fact": "m99"}}}
		sections = append(sections, map[string]any{"id": id, "statements": []any{statement}})
	}
	return map[string]any{"contract": review.CodebaseSummaryContract, "schema_version": 1, "sections": sections}
}

// summaryTestKind is the scope kind of a summary request payload.
func summaryTestKind(t *testing.T, payload []byte) string {
	t.Helper()
	var asked struct {
		Scope struct {
			Kind string `json:"kind"`
		} `json:"scope"`
	}
	if err := json.Unmarshal(payload, &asked); err != nil {
		t.Error(err)
	}
	return asked.Scope.Kind
}

// summaryTestInput is a whole-codebase input with one module.
func summaryTestInput() review.CodebaseSummaryInput {
	return review.CodebaseSummaryInput{Scope: review.CodebaseSummaryWhole, Facts: review.CodebaseSummaryFacts{Commit: strings.Repeat("c", 40), Complete: true,
		Modules: []review.CodebaseModule{{Root: ".", Languages: []string{"go"}, Files: 1}}}}
}

// Files the ignore file removes give a request no signature, heading or
// excerpt, though the same files are sent without it, and nothing under
// .da-yu is sent as a document.
func TestCodebaseSummarySendsNothingFromIgnoredFiles(t *testing.T) {
	checkout := latestChangeCheckout(t)
	commitFiles(t, checkout, map[string]string{
		summarySteeringPath: "# Steering heading\nStress the division.\n",
		"skipped/README.md": "# Skipped heading\n",
		"skipped/core.go":   "package skipped\n\nfunc Core(x int) int { return x }\n\nfunc Use() int { return Core(1) + Core(2) }\n",
	})
	latestChangeSetup(t, checkout)
	transport := latestFixtureTransport(t)
	if code, _, stderr := runSummaryCommand(t, checkout, "--max-cost", "1"); code != 0 || !strings.Contains(transport.payloads[0], "Skipped heading") || !strings.Contains(transport.payloads[0], `"path":"skipped/core.go"`) {
		t.Fatalf("without the ignore file: exit=%d\n%s\n%s", code, stderr, transport.payloads[0])
	}
	commitFiles(t, checkout, map[string]string{summaryIgnorePath: "skipped/\n"})
	transport = latestFixtureTransport(t)
	code, _, stderr := runSummaryCommand(t, checkout, "--max-cost", "1")
	// The facts still name the ignored area by its folder.
	payload := transport.payloads[0]
	if code != 0 || strings.Contains(payload, "Skipped heading") || strings.Contains(payload, "skipped/core.go") || strings.Contains(payload, "skipped/README.md") || strings.Contains(payload, `"path":".da-yu/`) || !strings.Contains(payload, "Stress the division.") {
		t.Fatalf("with the ignore file: exit=%d\n%s\n%s", code, stderr, payload)
	}
}

// The bytes a request is sized at are the input the authorizer counts on
// each transport, the response format included on the local structured
// output one.
func TestSummaryRequestBytesAreWhatTheAuthorizerCounts(t *testing.T) {
	request, _, _, err := composeSummary(strings.Repeat("5", 64), summaryTestInput(), summaryLists{}, summaryBudget{bytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	sent, err := request.ProviderRequest()
	if err != nil {
		t.Fatal(err)
	}
	declared, err := provider.NewModelCostBudget(1, 8192, 1_000_000)
	if err != nil {
		t.Fatal(err)
	}
	var sizes []uint64
	for _, transport := range []review.ModelRequestTransport{review.ModelRequestTransportStandard, review.ModelRequestTransportLocalStructuredOutput} {
		size, err := summaryRequestBytes(request, transport)
		budget, budgetErr := review.ModelRequestBudgetForTransport(sent, declared, transport)
		if err != nil || budgetErr != nil || size != uint64(budget.EstimatedInputTokens()) {
			t.Fatalf("%s: %d bytes, the authorizer counts %d: %v %v", transport, size, budget.EstimatedInputTokens(), err, budgetErr)
		}
		sizes = append(sizes, size)
	}
	if sizes[1] <= sizes[0] {
		t.Fatalf("the response format is not counted: %v", sizes)
	}
}

// Signatures past the most a request carries are counted as left out.
func TestComposeSummaryCountsSignaturesPastTheBound(t *testing.T) {
	var signatures []review.CodebaseSummaryLine
	for i := range review.MaxSummarySignatures + 6 {
		signatures = append(signatures, review.CodebaseSummaryLine{Path: "a.go", Line: i + 1, Text: "func F" + strconv.Itoa(i) + "() {}"})
	}
	request, cut, full, err := composeSummary(strings.Repeat("5", 64), summaryTestInput(), summaryLists{signatures: signatures}, summaryBudget{bytes: 1 << 20})
	if err != nil || cut.Signatures != 6 || request.NotListed().Signatures != 6 || !full {
		t.Fatalf("cut %d, not listed %d, full %v: %v", cut.Signatures, request.NotListed().Signatures, full, err)
	}
}

// Of 33 modules, the one ranked highest is listed first and the one ranked
// lowest is not listed; module indexes move with their modules.
func TestRankedSummaryFactsListTheHighestRanked(t *testing.T) {
	var facts review.CodebaseSummaryFacts
	var ranks []float64
	for i := range review.MaxSummaryModules + 1 {
		facts.Modules = append(facts.Modules, review.CodebaseModule{Root: "m" + strconv.Itoa(i), Languages: []string{"go"}, Files: 1})
		ranks = append(ranks, float64(i))
	}
	facts.Edges = []review.CodebaseEdge{{From: 0, To: review.MaxSummaryModules, Imports: 5}}
	facts.PublicAPI = []review.CodebaseSummarySymbol{{Name: "Run", Kind: "function", Path: "m32/run.go", Line: 1, Module: review.MaxSummaryModules}}
	ranked := rankedSummaryFacts(facts, ranks)
	listed := summaryListedModules(ranked)
	if ranked.Modules[0].Root != "m32" || len(listed) != review.MaxSummaryModules || ranked.Modules[listed[len(listed)-1]].Root != "m1" ||
		ranked.Edges[0] != (review.CodebaseEdge{From: review.MaxSummaryModules, To: 0, Imports: 5}) || ranked.PublicAPI[0].Module != 0 || facts.Modules[0].Root != "m0" {
		t.Fatalf("ranked %+v, listed %v", ranked.Modules[:2], listed)
	}
}

// Setext headings are read at the line of their text when the text is one
// line, outside code fences.
func TestMarkdownHeadingsReadSetextHeadings(t *testing.T) {
	content := "Title\n=====\n\nSub title\r\n---\n\n- item\n---\n```\nCode\n===\n```\nTwo\nlines\n---\n"
	var got []string
	for _, h := range markdownHeadings([]byte(content)) {
		got = append(got, strconv.Itoa(h.line)+":"+h.text)
	}
	if want := []string{"1:Title", "4:Sub title"}; !slices.Equal(got, want) {
		t.Fatalf("headings %q, want %q", got, want)
	}
}

// The line count of a file is its lines with or without a final line
// break, with CRLF breaks; an empty file or one that is not text has none.
func TestSummaryFilesCountLines(t *testing.T) {
	files := &summaryFiles{contents: map[string][]byte{"final.go": []byte("a\nb\n"), "open.go": []byte("a\nb"), "crlf.go": []byte("a\r\nb\r\n"), "empty.go": {}, "image.png": nil}}
	for p, want := range map[string]int{"final.go": 2, "open.go": 2, "crlf.go": 2, "empty.go": 0, "image.png": 0, "missing.go": 0} {
		if n, ok := files.lines(p); n != want || ok != (want > 0) {
			t.Fatalf("%s: %d lines, %v", p, n, ok)
		}
	}
}

// A summary of an earlier commit takes its facts, steering file and files
// from that commit.
func TestCodebaseSummaryOfAnEarlierCommit(t *testing.T) {
	checkout := latestChangeCheckout(t)
	commitFiles(t, checkout, map[string]string{summarySteeringPath: "Alpha notes.\n"})
	earlier := checkoutGit(t, checkout, "rev-parse", "HEAD")
	commitFiles(t, checkout, map[string]string{summarySteeringPath: "Beta notes.\n", "later.go": "package p\n\nfunc Later() {}\n"})
	latestChangeSetup(t, checkout)
	transport := latestFixtureTransport(t)
	code, stdout, stderr := runSummaryCommand(t, checkout, "--commit", "HEAD~1", "--format", "json", "--max-cost", "1")
	if code != 0 || summaryTestRecord(t, stdout).Commit != earlier || !strings.Contains(transport.payloads[0], "Alpha notes.") || strings.Contains(transport.payloads[0], "Beta notes.") ||
		strings.Contains(transport.payloads[0], "later.go") || !strings.Contains(transport.payloads[0], earlier) {
		t.Fatalf("exit=%d\n%s\n%s", code, stderr, transport.payloads[0])
	}
}

// The steering digest changes when the steering file or the ignore file
// changes, and an ignore file past 64 KiB is read.
func TestCodebaseSummarySteeringDigest(t *testing.T) {
	checkout := latestChangeCheckout(t)
	latestChangeSetup(t, checkout)
	var digests []string
	for _, files := range []map[string]string{
		{summarySteeringPath: "Notes.\n"},
		{summaryIgnorePath: strings.Repeat("# "+strings.Repeat("padding ", 12)+"\n", 800) + "skipped/\n"},
		{summarySteeringPath: "Other notes.\n"},
	} {
		commitFiles(t, checkout, files)
		latestFixtureTransport(t)
		code, stdout, stderr := runSummaryCommand(t, checkout, "--format", "json", "--max-cost", "1")
		if code != 0 {
			t.Fatalf("exit=%d\n%s", code, stderr)
		}
		digests = append(digests, summaryTestRecord(t, stdout).SteeringDigest)
	}
	if digests[0] == digests[1] || digests[1] == digests[2] || digests[0] == digests[2] {
		t.Fatalf("digests %q", digests)
	}
}

// A spend entry that cannot reach the usage ledger stops the summary: no
// summary is kept, and it says what was spent.
func TestCodebaseSummaryStopsWhenSpendIsNotRecorded(t *testing.T) {
	checkout := latestChangeCheckout(t)
	dir, store := codebasePricedSetup(t, checkout)
	transport := latestFixtureTransport(t)
	transport.summaryHook = func(string) {
		usage := store.Directory()
		if err := errors.Join(os.RemoveAll(usage), os.MkdirAll(filepath.Dir(usage), 0o700), os.WriteFile(usage, nil, 0o600)); err != nil {
			t.Error(err)
		}
	}
	code, stdout, stderr := runSummaryCommand(t, checkout, "--max-cost", "1")
	if code != 3 || stdout != "" || len(transport.requests) != 1 || !initHas(stderr, "could not be recorded in the usage ledger. Stopped after 1 of 1 requests") || !initHas(stderr, "no summary was kept.") {
		t.Fatalf("exit=%d requests=%v\n%s", code, transport.requests, stderr)
	}
	if _, err := os.Lstat(filepath.Join(dir, summaryFolder)); !os.IsNotExist(err) {
		t.Fatalf("a summary whose spend was not recorded was kept: %v", err)
	}
}

// An answer that is not usable is asked again under a reservation of its
// own, settled with the request's; a cap that fits the request but not its
// retry stops the summary as a cap stop, keeping nothing; and a key's
// strict limit below the first request sends nothing.
func TestCodebaseSummaryRetriesWithinTheCapAndLimits(t *testing.T) {
	checkout := latestChangeCheckout(t)
	dir, store := codebasePricedSetup(t, checkout)
	transport := latestFixtureTransport(t)
	transport.summaryInvalid = 1
	code, stdout, stderr := runSummaryCommand(t, checkout, "--max-cost", "1", "--format", "json")
	entries := spendingMonthEntries(t, store)
	if code != 0 || len(transport.requests) != 2 || summaryTestRecord(t, stdout).RequestsSent != 2 || len(entries) != 1 || entries[0].RequestsSent != 2 {
		t.Fatalf("retried: exit=%d requests=%v entries=%+v\n%s", code, transport.requests, entries, stderr)
	}

	code, _, stderr = runSummaryCommand(t, checkout, "--max-cost", "0.01")
	first := regexp.MustCompile(`give --max-cost (\d+)\.(\d\d) or more`).FindStringSubmatch(strings.Join(strings.Fields(stderr), " "))
	if code != 2 || first == nil {
		t.Fatalf("first reservation: exit=%d\n%s", code, stderr)
	}
	dollars, _ := strconv.Atoi(first[1])
	cents, _ := strconv.Atoi(first[2])
	if cents += 100*dollars + 1; cents < 3 {
		t.Fatalf("the first request reserves too little to tell it from its retry: %s", first[0])
	}
	capped := strconv.Itoa(cents/100) + "." + strconv.Itoa(cents%100/10) + strconv.Itoa(cents%10)
	if err := os.RemoveAll(filepath.Join(dir, summaryFolder)); err != nil {
		t.Fatal(err)
	}
	transport = latestFixtureTransport(t)
	transport.summaryInvalid = 1
	code, stdout, stderr = runSummaryCommand(t, checkout, "--max-cost", capped)
	if code != 3 || stdout != "" || len(transport.requests) != 1 || !initHas(stderr, "asking again could pass the cost cap or a key's spending limit") || !initHas(stderr, "no summary was kept.") {
		t.Fatalf("retry over the cap %s: exit=%d requests=%v\n%s", capped, code, transport.requests, stderr)
	}
	if _, err := os.Lstat(filepath.Join(dir, summaryFolder)); !os.IsNotExist(err) {
		t.Fatalf("a summary stopped at the cap was kept: %v", err)
	}

	var spent uint64
	recorded := spendingMonthEntries(t, store)
	for _, entry := range recorded {
		spent += entry.CostMicroUSD
	}
	spendingTestLimit(t, store, (spent/10_000+1)*10_000, spending.DefaultAlertPercents)
	transport = latestFixtureTransport(t)
	code, _, stderr = runSummaryCommand(t, checkout, "--max-cost", "1")
	if code != 3 || len(transport.requests) != 0 || !initHas(stderr, "The next request could reach a key's spending limit.") || len(spendingMonthEntries(t, store)) != len(recorded) {
		t.Fatalf("limit: exit=%d requests=%v\n%s", code, transport.requests, stderr)
	}
}

// Pruning keeps the summary just written though the four others are
// dated later, and removes the earliest of them.
func TestCodebaseSummaryKeepsTheOneJustWritten(t *testing.T) {
	checkout := latestChangeCheckout(t)
	dir := latestChangeSetup(t, checkout)
	folder := filepath.Join(dir, summaryFolder)
	if err := fileauthority.MkdirPrivate(folder); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(24 * time.Hour)
	var names []string
	for i := range maxSummaryRecords {
		name := "summary-" + strings.Repeat(strconv.Itoa(i), 12) + ".json"
		path := filepath.Join(folder, name)
		at := future.Add(time.Duration(i) * time.Hour)
		if err := errors.Join(os.WriteFile(path, []byte("{}\n"), 0o600), os.Chtimes(path, at, at)); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	latestFixtureTransport(t)
	if code, _, stderr := runSummaryCommand(t, checkout, "--max-cost", "1"); code != 0 {
		t.Fatalf("exit=%d\n%s", code, stderr)
	}
	head := checkoutGit(t, checkout, "rev-parse", "HEAD")
	for i, name := range append(names, "summary-"+head[:12]+".json") {
		if _, err := os.Lstat(filepath.Join(folder, name)); (i == 0) != os.IsNotExist(err) {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

// Commands that find the summary folder absent at once all go on to keep
// their summary in it.
func TestEnsurePrivateFolderAcceptsAFolderMadeMeanwhile(t *testing.T) {
	folder := filepath.Join(t.TempDir(), summaryFolder)
	errs := make(chan error, 16)
	for range cap(errs) {
		go func() { errs <- ensurePrivateFolder(folder) }()
	}
	for range cap(errs) {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
}

// A summary whose answer keeps no statement is not kept and says why; a
// module summary that keeps none is left out of the merge and named in the
// record; when none keeps one the merge is not sent.
func TestCodebaseSummaryKeepsNoEmptySummary(t *testing.T) {
	checkout := summarySplitCheckout(t)
	dir := latestChangeSetup(t, checkout)
	transport := latestFixtureTransport(t)
	transport.summaryAnswer = summaryUncitedAnswer
	code, stdout, stderr := runSummaryCommand(t, checkout, "--max-cost", "1")
	if code != 1 || stdout != "" || len(transport.requests) != 1 || !initHas(stderr, "The model's answer kept no statement (7 statements dropped for citations that do not check, 0 for a secret). Stopped after 1 of 1 requests") {
		t.Fatalf("whole: exit=%d\n%s", code, stderr)
	}
	if _, err := os.Lstat(filepath.Join(dir, summaryFolder)); !os.IsNotExist(err) {
		t.Fatalf("an empty summary was kept: %v", err)
	}
	whole := summaryTestNumber(t, stderr, `One request of (\d+) bytes for the whole codebase\.`)
	previous := summaryCeiling
	summaryCeiling = func(localreview.EstimatedRoutes) uint64 { return whole - 1 }
	t.Cleanup(func() { summaryCeiling = previous })

	transport = latestFixtureTransport(t)
	modules := 0
	transport.summaryAnswer = func(payload []byte) map[string]any {
		if summaryTestKind(t, payload) == "module" {
			if modules++; modules == 1 {
				return summaryUncitedAnswer(payload)
			}
		}
		return remoteSummaryAnswer(payload)
	}
	code, stdout, stderr = runSummaryCommand(t, checkout, "--max-cost", "1", "--format", "json")
	record := summaryTestRecord(t, stdout)
	var merge struct {
		Summaries []json.RawMessage `json:"summaries"`
	}
	last := transport.payloads[len(transport.payloads)-1]
	if err := json.Unmarshal([]byte(last), &merge); err != nil {
		t.Fatal(err)
	}
	if code != 0 || len(record.Scope.Modules) != modules || !slices.Equal(record.Scope.Empty, record.Scope.Modules[:1]) || summaryTestKind(t, []byte(last)) != "merge" || len(merge.Summaries) != modules-1 {
		t.Fatalf("one empty: exit=%d scope=%+v parts=%d\n%s", code, record.Scope, len(merge.Summaries), stderr)
	}

	transport = latestFixtureTransport(t)
	transport.summaryAnswer = summaryUncitedAnswer
	code, stdout, stderr = runSummaryCommand(t, checkout, "--max-cost", "1")
	if code != 1 || stdout != "" || len(transport.requests) != modules || !initHas(stderr, "No module summary kept a statement") || !initHas(stderr, "so the merge was not sent.") {
		t.Fatalf("all empty: exit=%d requests=%v\n%s", code, transport.requests, stderr)
	}
}

// An answer the answer scan could not check is reported as such.
func TestSummaryFailureOfAnUncheckedAnswer(t *testing.T) {
	err := fmt.Errorf("%w: %w", modelhandler.ErrCodebaseSummaryAnswerUnchecked, errors.New("scan failed"))
	if code, why := summaryFailure(context.Background(), err); code != 1 || why != "The model's answer came back, but the answer scan could not check its statements for secrets." {
		t.Fatalf("%d %q", code, why)
	}
}

// With more modules than a summary sends requests for, it sends one for
// each of the review.MaxSummaryParts ranked highest and the merge, and the
// record names the others as left out, in rank order: with no imports
// between them the modules tie, so in map order.
func TestCodebaseSummaryNamesTheModulesLeftOut(t *testing.T) {
	checkout := latestChangeCheckout(t)
	files := map[string]string{}
	for i := range review.MaxSummaryParts + 1 {
		name := "mod" + strconv.Itoa(10+i)
		files[name+"/go.mod"] = "module example.com/" + name + "\n\ngo 1.22\n"
		files[name+"/main.go"] = "package main\n\nfunc main() {}\n"
	}
	commitFiles(t, checkout, files)
	latestChangeSetup(t, checkout)
	latestFixtureTransport(t)
	code, _, stderr := runSummaryCommand(t, checkout, "--max-cost", "1")
	whole := summaryTestNumber(t, stderr, `One request of (\d+) bytes for the whole codebase\.`)
	if code != 0 {
		t.Fatalf("whole: exit=%d\n%s", code, stderr)
	}
	previous := summaryCeiling
	summaryCeiling = func(localreview.EstimatedRoutes) uint64 { return whole - 1 }
	t.Cleanup(func() { summaryCeiling = previous })

	transport := latestFixtureTransport(t)
	code, stdout, stderr := runSummaryCommand(t, checkout, "--max-cost", "1", "--format", "json")
	record := summaryTestRecord(t, stdout)
	var kinds []string
	for _, payload := range transport.payloads {
		kinds = append(kinds, summaryTestKind(t, []byte(payload)))
	}
	all := slices.Sorted(slices.Values(slices.Concat(record.Scope.Modules, record.Scope.LeftOut)))
	if code != 0 || !slices.Equal(kinds, append(slices.Repeat([]string{"module"}, review.MaxSummaryParts), "merge")) || len(record.Scope.Modules) != review.MaxSummaryParts ||
		len(record.Scope.LeftOut) == 0 || !slices.Equal(record.Scope.LeftOut, all[review.MaxSummaryParts:]) || !slices.Contains(record.Scope.LeftOut, "mod22") {
		t.Fatalf("exit=%d kinds=%v scope=%+v\n%s", code, kinds, record.Scope, stderr)
	}
}
