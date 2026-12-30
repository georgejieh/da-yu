package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/georgejieh/da-yu/codebaseplan"
	targethandler "github.com/georgejieh/da-yu/handlers/target"
	"github.com/georgejieh/da-yu/internal/checksandbox"
	"github.com/georgejieh/da-yu/internal/evidence"
	"github.com/georgejieh/da-yu/internal/repochecks"
	"github.com/georgejieh/da-yu/internal/review"
	"github.com/georgejieh/da-yu/localreview"
	"github.com/georgejieh/da-yu/spending"
)

// fakeHeadChecks answers the checks of a codebase review with *results and
// returns the number of times they ran.
func fakeHeadChecks(t *testing.T, results *[]repochecks.HeadResult) *int {
	t.Helper()
	calls, previous := 0, runHeadChecks
	runHeadChecks = func(_ context.Context, input repochecks.Input) (repochecks.HeadReport, error) {
		calls++
		if content, err := os.ReadFile(filepath.Join(input.HeadTree, "a.go")); err != nil || !strings.Contains(string(content), "Changed") {
			t.Errorf("the checks do not see the tree of HEAD: %v", err)
		}
		return repochecks.HeadReport{Results: slices.Clone(*results)}, nil
	}
	t.Cleanup(func() { runHeadChecks = previous })
	return &calls
}

// headFailures is a linter that ran with a diagnostic at each of paths.
func headFailures(paths ...string) []repochecks.HeadResult {
	result := repochecks.HeadResult{Name: "go vet ./...", Ran: true, Tests: len(paths)}
	for _, path := range paths {
		result.Failing = append(result.Failing, repochecks.Failure{Text: path + ":2: suspicious result", Path: path, Line: 2})
	}
	return []repochecks.HeadResult{result}
}

// codebaseChecksSent maps the unit of each target generation request to its
// target_check_runs; no verification request may carry one.
func codebaseChecksSent(t *testing.T, transport *remoteModelTransport) map[string]string {
	t.Helper()
	sent := map[string]string{}
	for _, raw := range transport.payloads {
		var payload struct {
			codebasePayload
			Runs json.RawMessage `json:"target_check_runs"`
		}
		if err := json.Unmarshal([]byte(raw), &payload); err != nil || payload.ReviewTarget == nil {
			t.Fatalf("not a target request: %v", err)
		}
		if payload.Task == "target_candidate_generation" {
			sent[payload.ReviewTarget.UnitID] = string(payload.Runs)
		} else if strings.Contains(raw, "target_check_runs") {
			t.Fatal("the verifier received the check results")
		}
	}
	return sent
}

// A failing result goes only to the units it names. A path that is no path
// of the plan, whatever its form, names none.
func TestAssignCodebaseChecks(t *testing.T) {
	head, err := evidence.NewRevisionIdentity(evidence.RevisionKindGitCommit, evidence.RevisionAlgorithmSHA1, strings.Repeat("a", 40))
	if err != nil {
		t.Fatal(err)
	}
	part := func(path string, start, end int) codebaseplan.Range {
		return codebaseplan.Range{Range: targethandler.Range{Path: path, StartLine: start, EndLine: end, Part: 1, Parts: 1}}
	}
	plan := codebaseplan.Plan{Head: head, Units: []codebaseplan.Unit{
		{ID: "u1", Ranges: []codebaseplan.Range{part("p/a.go", 1, 10), part("p/b.go", 1, 5)}},
		{ID: "u2", Ranges: []codebaseplan.Range{part("p/a.go", 11, 20)}},
		{ID: "u3", Ranges: []codebaseplan.Range{part("q/c.py", 1, 5), part("p/go.mod", 1, 3)}},
	}}
	diagnostic := func(path string, line int) repochecks.Failure {
		return repochecks.Failure{Text: path + ": bad", Path: path, Line: line}
	}
	units := newCodebaseUnitPaths(plan)
	for name, test := range map[string]struct {
		failure repochecks.Failure
		want    []int
	}{
		"first part":        {diagnostic("p/a.go", 10), []int{0}},
		"second part":       {diagnostic("p/a.go", 11), []int{1}},
		"past the end":      {diagnostic("p/a.go", 21), nil},
		"unknown file":      {diagnostic("p/z.go", 1), nil},
		"absolute path":     {diagnostic("/p/a.go", 1), nil},
		"path upwards":      {diagnostic("q/../p/a.go", 1), nil},
		"control character": {diagnostic("p/a.go\x00", 1), nil},
		"package":           {repochecks.Failure{Text: "m/p.TestA", Package: "p"}, []int{0, 1}},
		"unknown package":   {repochecks.Failure{Text: "m/r.TestA", Package: "r"}, nil},
		"file":              {repochecks.Failure{Text: "p/a.go"}, []int{0, 1}},
		"whole check":       {repochecks.Failure{Text: "go test ./... (exit status)"}, nil},
	} {
		if got := units.of(test.failure); !slices.Equal(got, test.want) {
			t.Errorf("%s: units %v, want %v", name, got, test.want)
		}
	}

	many := repochecks.HeadResult{Name: "ruff", Ran: true}
	for range maxCodebaseCheckEntries + 5 {
		many.Failing = append(many.Failing, diagnostic("q/c.py", 1))
	}
	record := assignCodebaseChecks(plan, "config", repochecks.HeadReport{Results: []repochecks.HeadResult{
		many, {Name: "cargo test", Reason: "cargo is not installed\x1b[2J"}, {Name: "go vet", Ran: true, Failing: []repochecks.Failure{diagnostic("p/b.go", 2), {Text: "\x1b]0;x\a" + strings.Repeat("y", 900)}}},
	}})
	if len(record.Checks) != 3 || len(record.Checks[0].Failing) != maxCodebaseCheckEntries || record.Checks[0].FailingOmitted != 5 || record.Checks[1].State != review.CheckRunCouldNotRun || strings.ContainsRune(record.Checks[1].Reason, '\x1b') {
		t.Fatalf("checks %+v", record.Checks)
	}
	if loose := record.Checks[2].Failing[1]; len(loose.Units) != 0 || strings.ContainsAny(loose.Text, "\x1b\a") || len(loose.Text) > maxCodebaseCheckText+10 {
		t.Fatalf("entry %+v", loose)
	}
	want := []codebaseUnitChecksWire{{Unit: "u1", Runs: []codebaseUnitCheckRunWire{{Name: "go vet", Failing: []string{"p/b.go: bad"}}}}}
	if len(record.Units) != 2 || !reflect.DeepEqual(record.Units[:1], want) || record.Units[1].Unit != "u3" || len(record.Units[1].Runs[0].Failing) != maxCodebaseUnitEntries || record.Units[1].Runs[0].FailingOmitted != maxCodebaseCheckEntries+5-maxCodebaseUnitEntries {
		t.Fatalf("units %+v", record.Units)
	}
	if runs, err := record.unit("u2"); err != nil || !runs.IsZero() {
		t.Fatalf("u2 %+v, %v", runs, err)
	}
}

// With consent the checks run once at HEAD before the first request, each
// finder receives the failing results of its unit, and the report lists
// them all without a change of the status or the exit code.
func TestACodebaseReviewSendsEachUnitItsFailingChecks(t *testing.T) {
	checkout := codebaseUnitsCheckout(t)
	latestChangeSetup(t, checkout)
	results := headFailures("a.go", "src/keep.go", "gone.go")
	results[0].Flaky = 1
	results = append(results, repochecks.HeadResult{Name: "cargo test", Reason: "cargo is not installed on this machine"},
		repochecks.HeadResult{Name: "dependency advisories", Ran: true, Advisories: []string{"package-lock.json: minimist 1.2.5: GHSA-xvch-5gv4-984h"}})
	calls := fakeHeadChecks(t, &results)
	review := func(format string, flags ...string) (int, string, string, *remoteModelTransport) {
		transport := latestFixtureTransport(t)
		transport.otherFiles = true
		code, stdout, stderr := runReviewCommand(t, checkout, append([]string{"--codebase", "--format", format, "--max-cost", "1", "--no-reuse"}, flags...)...)
		return code, stdout, stderr, transport
	}
	plainCode, stdout, _, transport := review("json", "--no-checks")
	plain := codebaseTestResult(t, stdout)
	if *calls != 0 || plain.RepositoryChecks != nil || strings.Contains(stdout, "repository_checks") || len(transport.payloads) == 0 {
		t.Fatalf("%d runs\n%s", *calls, stdout)
	}
	for unit, runs := range codebaseChecksSent(t, transport) {
		if runs != "" {
			t.Fatalf("%s received %s", unit, runs)
		}
	}
	code, stdout, stderr, transport := review("json", "--checks")
	result := codebaseTestResult(t, stdout)
	if *calls != 1 || code != plainCode || result.Status != plain.Status || result.CI != plain.CI || len(result.Findings) != len(plain.Findings) {
		t.Fatalf("exit=%d, %d runs\n%s\n%s", code, *calls, stdout, stderr)
	}
	sent := codebaseChecksSent(t, transport)
	if !strings.Contains(sent["u2"], `"failing":["a.go:2: suspicious result"]`) || !strings.Contains(sent["u3"], `"failing":["src/keep.go:2: suspicious result"]`) || sent["u1"] != "" {
		t.Fatalf("sent %v", sent)
	}
	want := []codebaseCheckFailureWire{{Text: "a.go:2: suspicious result", Units: []string{"u2"}}, {Text: "src/keep.go:2: suspicious result", Units: []string{"u3"}}, {Text: "gone.go:2: suspicious result"}}
	if len(result.RepositoryChecks) != 3 || !reflect.DeepEqual(result.RepositoryChecks[0].Failing, want) || len(result.RepositoryChecks[2].Advisories) != 1 {
		t.Fatalf("repository checks %+v", result.RepositoryChecks)
	}
	summary := "ran 2 of 3 checks at HEAD in the sandbox: 3 failing, 1 flaky dropped, 1 known advisory in locked packages, 1 could not run (cargo test: cargo is not installed on this machine)"
	if !initHas(stderr, "Repository checks: "+summary) {
		t.Fatalf("stderr:\n%s", stderr)
	}
	_, text, _, _ := review("text", "--checks")
	for _, line := range []string{"repository checks: " + summary + "\n", "check at HEAD: go vet ./...: failing: a.go:2: suspicious result (in u2)\n", "check at HEAD: go vet ./...: failing: gone.go:2: suspicious result (in no reviewed unit)\n", "check at HEAD: dependency advisories: known advisory: package-lock.json"} {
		if !strings.Contains(text, line) {
			t.Fatalf("the text lacks %q:\n%s", line, text)
		}
	}
	_, markdown, _, _ := review("markdown", "--checks")
	if !strings.Contains(markdown, "### Repository checks at HEAD\n") || !strings.Contains(markdown, "- `go vet ./...`: ") {
		t.Fatalf("markdown:\n%s", markdown)
	}
	_, sarif, _, _ := review("sarif", "--checks")
	if strings.Contains(sarif, "suspicious result") {
		t.Fatalf("a failing check is a SARIF result:\n%s", sarif)
	}
}

// Only the units whose failing results changed are sent again; the others
// reuse a run made without checks.
func TestChangedCheckResultsResendOnlyTheirUnits(t *testing.T) {
	checkout := codebaseUnitsCheckout(t)
	latestChangeSetup(t, checkout)
	results := headFailures("src/keep.go")
	fakeHeadChecks(t, &results)
	for _, step := range []struct {
		name, flag string
		results    []repochecks.HeadResult
		want       []string
	}{
		{"without checks", "--no-checks", nil, []string{"u1", "u2", "u3"}},
		{"with checks", "--checks", headFailures("src/keep.go"), []string{"u3"}},
		{"same results", "--checks", headFailures("src/keep.go"), []string{}},
		{"one more", "--checks", headFailures("a.go", "src/keep.go"), []string{"u2"}},
		{"none", "--checks", headFailures(), []string{}},
	} {
		results = step.results
		transport := latestFixtureTransport(t)
		transport.otherFiles = true
		_, stdout, stderr := runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "1", step.flag)
		if sent := codebaseTestUnitsSent(t, transport); !slices.Equal(sent, step.want) || codebaseTestResult(t, stdout).RunsReused != 3-len(step.want) {
			t.Fatalf("%s: sent %v, want %v\n%s\n%s", step.name, sent, step.want, stdout, stderr)
		}
	}
}

// A continued review uses the check results its run folder holds and runs
// no check. Without them, or with results it cannot read, the checks run
// again.
func TestAContinuedCodebaseReviewKeepsItsCheckResults(t *testing.T) {
	for _, test := range []struct {
		name string
		edit func(t *testing.T, file string)
		runs int
		line string
	}{
		{"kept", func(*testing.T, string) {}, 0, "The check results of the stopped review are used; no check runs again."},
		{"missing", func(t *testing.T, file string) {
			if err := os.Remove(file); err != nil {
				t.Fatal(err)
			}
		}, 1, "Running this repository's checks at HEAD"},
		{"another head", func(t *testing.T, file string) {
			var record codebaseChecksRecord
			if err := readCodebaseRecord(file, &record); err != nil {
				t.Fatal(err)
			}
			record.Head = strings.Repeat("0", 40)
			if err := writeCodebaseRecord(context.Background(), file, record); err != nil {
				t.Fatal(err)
			}
		}, 1, "The check results of the stopped review cannot be read, so the checks run again."},
	} {
		t.Run(test.name, func(t *testing.T) {
			checkout := codebaseUnitsCheckout(t)
			dir, _ := codebasePricedSetup(t, checkout)
			results := headFailures("src/keep.go")
			calls := fakeHeadChecks(t, &results)
			transport := latestFixtureTransport(t)
			transport.otherFiles, transport.promptTokens = true, 30_000
			_, stdout, stderr := runReviewCommand(t, checkout, "--codebase", "--checks", "--format", "json", "--max-cost", strings.TrimPrefix(spending.FormatUSD(codebaseSmallestCap(t, checkout)), "$"))
			if result := codebaseTestResult(t, stdout); result.Stop == nil || *calls != 1 || len(result.RepositoryChecks) != 1 {
				t.Fatalf("%d runs\n%s\n%s", *calls, stdout, stderr)
			}
			test.edit(t, filepath.Join(codebaseTestRunPath(t, dir), codebaseChecksName))
			*calls = 0
			transport = latestFixtureTransport(t)
			transport.otherFiles, transport.promptTokens = true, 30_000
			_, stdout, stderr = runReviewCommand(t, checkout, "--codebase", "--checks", "--format", "json", "--max-cost", "5")
			result := codebaseTestResult(t, stdout)
			if result.Stop != nil || *calls != test.runs || !initHas(stderr, test.line) || len(result.RepositoryChecks) != 1 || len(result.RepositoryChecks[0].Failing) != 1 {
				t.Fatalf("%d runs\n%s\n%s", *calls, stdout, stderr)
			}
			if sent := codebaseChecksSent(t, transport); !strings.Contains(sent["u3"], "src/keep.go:2: suspicious result") {
				t.Fatalf("sent %v", sent)
			}
			if folders := codebaseRunFolders(t, dir); len(folders) != 0 {
				t.Fatalf("run folders %v", folders)
			}
		})
	}
}

// A review stopped during the checks sends nothing and leaves no run folder.
func TestACodebaseReviewStoppedDuringTheChecksSendsNothing(t *testing.T) {
	checkout := codebaseUnitsCheckout(t)
	dir := latestChangeSetup(t, checkout)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	previous := runHeadChecks
	t.Cleanup(func() { runHeadChecks = previous })
	runHeadChecks = func(ctx context.Context, _ repochecks.Input) (repochecks.HeadReport, error) {
		cancel()
		return repochecks.HeadReport{}, ctx.Err()
	}
	transport := latestFixtureTransport(t)
	t.Chdir(checkout)
	var stdout, output bytes.Buffer
	code := runWithContext(ctx, []string{"review", "--codebase", "--checks", "--max-cost", "1"}, &stdout, &output)
	stderr := output.String()
	if code != 3 || len(transport.requests) != 0 || !initHas(stderr, "The review was stopped during the repository's checks. Nothing was sent.") {
		t.Fatalf("exit=%d requests=%v\n%s\n%s", code, transport.requests, stdout.String(), stderr)
	}
	if folders := codebaseRunFolders(t, dir); len(folders) != 0 {
		t.Fatalf("run folders %v", folders)
	}
}

// Checks that fail as a whole do not stop the review; the report says why
// they could not run.
func TestACodebaseReviewGoesOnWithoutItsChecks(t *testing.T) {
	checkout := codebaseUnitsCheckout(t)
	latestChangeSetup(t, checkout)
	previous := runHeadChecks
	t.Cleanup(func() { runHeadChecks = previous })
	runHeadChecks = func(context.Context, repochecks.Input) (repochecks.HeadReport, error) {
		return repochecks.HeadReport{}, errors.New("the tree cannot be read")
	}
	transport := latestFixtureTransport(t)
	transport.otherFiles = true
	_, stdout, stderr := runReviewCommand(t, checkout, "--codebase", "--checks", "--format", "json", "--max-cost", "1")
	result := codebaseTestResult(t, stdout)
	if !result.Complete || len(codebaseTestUnitsSent(t, transport)) != 3 || len(result.RepositoryChecks) != 1 || result.RepositoryChecks[0].State != review.CheckRunCouldNotRun || result.RepositoryChecks[0].Reason != "the tree cannot be read" {
		t.Fatalf("%s\n%s", stdout, stderr)
	}
}

// The sandbox runs the module's tests on HEAD, and the finder of the unit
// that holds the package receives the failing one.
func TestACodebaseReviewRunsTheChecksOfHead(t *testing.T) {
	if err := checksandbox.Available(); err != nil {
		t.Skipf("the check sandbox is unavailable here: %v", err)
	}
	checkout := checksChangeCheckout(t)
	latestChangeSetup(t, checkout)
	transport := latestFixtureTransport(t)
	transport.otherFiles = true
	_, stdout, stderr := runReviewCommand(t, checkout, "--codebase", "--checks", "--format", "json", "--max-cost", "1")
	if initHas(stderr, "could not run (go test") && (initHas(stderr, "user namespaces") || initHas(stderr, "NUL device")) {
		t.Skipf("Go cannot run in the check sandbox here:\n%s", stderr)
	}
	result := codebaseTestResult(t, stdout)
	index := slices.IndexFunc(result.RepositoryChecks, func(check codebaseCheckWire) bool { return strings.HasPrefix(check.Name, "go test") })
	if index < 0 || len(result.RepositoryChecks[index].Failing) != 1 || result.RepositoryChecks[index].Failing[0].Text != "p.TestConsume" || !slices.Equal(result.RepositoryChecks[index].Failing[0].Units, []string{"u2"}) {
		t.Fatalf("%s\n%s", stdout, stderr)
	}
	if sent := codebaseChecksSent(t, transport); !strings.Contains(sent["u2"], "p.TestConsume") {
		t.Fatalf("sent %v", sent)
	}
}

// Text of a check cannot end a Markdown line or code span.
func TestCodebaseChecksMarkdownEscapesCheckText(t *testing.T) {
	r := codebaseTestReview(t, &codebaseTestRun{status: "no_candidates"}, &codebaseTestRun{status: "no_candidates"})
	r.RepositoryChecks = []codebaseCheckWire{{Name: "run `x`", State: review.CheckRunRan, Failing: []codebaseCheckFailureWire{{Text: "a <b> [c](d) *e*"}}}}
	codebaseTestFinish(r)
	markdown := string(renderCodebaseReviewMarkdown(*r, localreview.RenderOptions{}))
	if strings.Contains(markdown, "<b>") || strings.Contains(markdown, "[c](d)") || !strings.Contains(markdown, "Repository checks at HEAD") {
		t.Fatalf("markdown:\n%s", markdown)
	}
}
