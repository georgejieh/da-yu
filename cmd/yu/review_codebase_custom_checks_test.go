package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/georgejieh/da-yu/codebaseplan"
	"github.com/georgejieh/da-yu/diagnostics"
	targethandler "github.com/georgejieh/da-yu/handlers/target"
	"github.com/georgejieh/da-yu/internal/review"
	"github.com/georgejieh/da-yu/localreview"
	"github.com/georgejieh/da-yu/runtimeconfig"
	"github.com/georgejieh/da-yu/spending"
)

// codebaseChecksConfig is a review config whose division-guard covers a.go,
// whose go-docs covers every Go file, and whose docs-current and test-names
// cover files no unit holds.
const codebaseChecksConfig = `version: 1
checks:
  - name: division-guard
    paths: ["a.go"]
    mode: error
    text: Every division guards its divisor.
  - name: go-docs
    paths: ["**/*.go"]
    mode: warning
    text: Exported names have a comment.
  - name: docs-current
    paths: ["docs/**"]
    mode: error
    text: The docs describe the code.
  - name: test-names
    paths: ["**/*_test.go"]
    mode: error
    text: Test names say what they test.
`

// codebaseNumberedChecks is a review config with count error-mode checks
// that cover a.go.
func codebaseNumberedChecks(count int) string {
	config := "version: 1\nchecks:\n"
	for index := range count {
		config += fmt.Sprintf("  - name: check-%d\n    paths: [\"a.go\"]\n    mode: error\n    text: Rule %d holds.\n", index, index)
	}
	return config
}

// codebaseCheckedCheckout is a checkout on main with the units of
// codebaseUnitsCheckout, a test file and config as its review config.
func codebaseCheckedCheckout(t *testing.T, config string) string {
	t.Helper()
	checkout := latestChangeCheckout(t)
	checkoutGit(t, checkout, "checkout", "-q", "main")
	commitFiles(t, checkout, map[string]string{".da-yu/config.yaml": config, "src/keep.go": "package src\nconst Keep = 1\n", "src/keep_test.go": "package src\n"})
	return checkout
}

// codebaseCheckedReview runs a codebase review of checkout with the fixture
// answering the checks by statuses, and no candidates.
func codebaseCheckedReview(t *testing.T, checkout string, statuses map[string]string, args ...string) (int, codebaseReview, *remoteModelTransport, string) {
	t.Helper()
	transport := latestFixtureTransport(t)
	transport.otherFiles, transport.generation, transport.customCheckStatuses = true, "empty", statuses
	code, stdout, stderr := runReviewCommand(t, checkout, append([]string{"--codebase", "--format", "json", "--max-cost", "5"}, args...)...)
	return code, codebaseTestResult(t, stdout), transport, stderr
}

// codebaseCheckSummary words a check's outcome over the review.
func codebaseCheckSummary(check codebaseCustomCheckWire) string {
	return fmt.Sprintf("%s %s %d/%d/%d left out %d", check.Name, check.Status, check.Units, check.UnitsFailed, check.UnitsNotEvaluated, check.FilesLeftOut)
}

func codebaseCheckSummaries(r codebaseReview) []string {
	out := []string{}
	for _, check := range r.CustomChecks {
		out = append(out, codebaseCheckSummary(check))
	}
	return out
}

// The general review of each unit answers the checks that cover it, in one
// request with the ranges they cover, and a failed error-mode check blocks a
// review with no findings. The report, the history and the brief name the
// outcomes. Each run is recorded once with its check requests, and a second
// review sends nothing and gives the same outcomes.
func TestACodebaseReviewAnswersCustomChecks(t *testing.T) {
	checkout := codebaseCheckedCheckout(t, codebaseChecksConfig)
	dir, store := codebasePricedSetup(t, checkout)
	want := []string{"division-guard failed 1/1/0 left out 0", "go-docs passed 2/0/0 left out 1", "docs-current not_applicable 0/0/0 left out 0", "test-names not_applicable 0/0/0 left out 1"}
	statuses := map[string]string{"division-guard": "fail"}
	code, result, transport, stderr := codebaseCheckedReview(t, checkout, statuses)
	if code != 4 || result.Status != "no_candidates" || result.CI != "blocked" || !result.Complete || !slices.Equal(codebaseCheckSummaries(result), want) || codebaseTestRequests(transport, "target_custom_checks") != 2 {
		t.Fatalf("exit=%d status=%s ci=%s checks=%q requests=%v\n%s", code, result.Status, result.CI, codebaseCheckSummaries(result), transport.requests, stderr)
	}
	if evidence := result.CustomChecks[0].Evidence; len(evidence) != 1 || evidence[0] != (localreview.CustomCheckEvidence{Path: "a.go", StartLine: 1, EndLine: 1}) {
		t.Fatalf("evidence %+v", evidence)
	}
	var asked [][]string
	for _, raw := range transport.payloads {
		var payload codebasePayload
		if err := json.Unmarshal([]byte(raw), &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Task != "target_custom_checks" {
			continue
		}
		var paths []string
		for _, source := range payload.Sources {
			paths = append(paths, source.Path)
		}
		asked = append(asked, paths)
		if strings.Contains(raw, "docs-current") || strings.Contains(raw, "test-names") || strings.Contains(raw, `"change"`) {
			t.Fatalf("the request asks about files it does not hold, or a change: %s", raw)
		}
	}
	if !slices.EqualFunc(asked, [][]string{{"a.go", "caller.go"}, {"src/keep.go"}}, slices.Equal) {
		t.Fatalf("asked about %v", asked)
	}
	entries := spendingMonthEntries(t, store)
	sent := []uint64{}
	for _, entry := range entries {
		sent = append(sent, uint64(entry.RequestsSent))
	}
	if !slices.Equal(sent, []uint64{2, 3, 3}) || codebaseLedgerSum(t, store) != result.SpentMicroUSD || !result.SpentExact {
		t.Fatalf("ledger %+v, spent %d", entries, result.SpentMicroUSD)
	}
	records := readReviewHistory(dir)
	if len(records) != 1 || len(records[0].Review.Checks) != 4 || records[0].Review.Checks[0].Name != "division-guard" || records[0].Review.Checks[0].Status != review.CustomCheckFailed {
		t.Fatalf("history %+v", records)
	}
	fakeBriefMasker(t)
	if code, stdout, stderr := runBriefCommand(t, checkout); code != 0 || !strings.Contains(stdout, "division-guard") {
		t.Fatalf("yu brief: exit=%d\n%s\n%s", code, stdout, stderr)
	}

	for policy, want := range map[string]int{"default": 4, "findings": 4, "strict": 4, "always-zero": 0} {
		code, again, transport, stderr := codebaseCheckedReview(t, checkout, nil, "--exit-code-policy", policy)
		if code != want || len(transport.requests) != 0 || again.RunsReused != 3 || again.CI != "blocked" || !slices.EqualFunc(again.CustomChecks, result.CustomChecks, func(a, b codebaseCustomCheckWire) bool {
			return codebaseCheckSummary(a) == codebaseCheckSummary(b) && a.Reason == b.Reason && slices.Equal(a.Evidence, b.Evidence)
		}) {
			t.Fatalf("%s: exit=%d requests=%v checks=%+v\n%s", policy, code, transport.requests, again.CustomChecks, stderr)
		}
	}
	for format, wants := range map[string][]string{
		"text":     {"check: test-names (error): not applicable; it covers only files left out of this review (1)\n", "division-guard"},
		"markdown": {"- `test-names` (error): **not applicable**. it covers only files left out of this review \\(1\\).\n", "division-guard"},
		"sarif":    {`"yuCustomChecks":[{"name":"division-guard","mode":"error","status":"failed"}`, `"uri":"a.go"`},
	} {
		_, stdout, stderr := runReviewCommand(t, checkout, "--codebase", "--format", format, "--max-cost", "5")
		if strings.Contains(stdout, "docs-current (error)") {
			t.Fatalf("%s names a check that covers no file:\n%s", format, stdout)
		}
		for _, want := range wants {
			if !strings.Contains(stdout, want) {
				t.Fatalf("%s lacks %q:\n%s\n%s", format, want, stdout, stderr)
			}
		}
	}
}

// --ignore-config leaves the checks out, and a review with one specialist
// answers none of them: those that cover a file could not be evaluated.
func TestACodebaseReviewWithoutTheGeneralReviewAnswersNoCheck(t *testing.T) {
	checkout := codebaseCheckedCheckout(t, codebaseChecksConfig)
	latestChangeSetup(t, checkout)
	code, result, transport, stderr := codebaseCheckedReview(t, checkout, nil, "--ignore-config", "--exit-code-policy", "strict")
	if code != 0 || result.CustomChecks != nil || codebaseTestRequests(transport, "target_custom_checks") != 0 {
		t.Fatalf("--ignore-config: exit=%d checks=%+v requests=%v\n%s", code, result.CustomChecks, transport.requests, stderr)
	}
	code, result, transport, stderr = codebaseCheckedReview(t, checkout, nil, "--profile", "security_probe", "--exit-code-policy", "strict")
	want := []string{"division-guard could_not_evaluate 1/0/1 left out 0", "go-docs could_not_evaluate 2/0/2 left out 1", "docs-current not_applicable 0/0/0 left out 0", "test-names not_applicable 0/0/0 left out 1"}
	if code != 3 || !slices.Equal(codebaseCheckSummaries(result), want) || result.CustomChecks[0].Reason != customChecksNotAnswered || codebaseTestRequests(transport, "target_custom_checks") != 0 {
		t.Fatalf("--profile: exit=%d checks=%+v requests=%v\n%s", code, result.CustomChecks, transport.requests, stderr)
	}
}

// A check that covers a source file past the unit limit could not be
// evaluated though every unit reviewed passed it, and keeps strict and
// findings from exiting 0.
func TestACheckOfAUnitLeftOutIsNotEvaluated(t *testing.T) {
	checkout := codebaseCheckedCheckout(t, "version: 1\nchecks:\n  - name: everywhere\n    paths: [\"**\"]\n    mode: error\n    text: No secrets.\n")
	latestChangeSetup(t, checkout)
	for _, policy := range []string{"strict", "findings"} {
		code, result, transport, stderr := codebaseCheckedReview(t, checkout, nil, "--max-units", "1", "--exit-code-policy", policy)
		if code != 3 || len(result.CustomChecks) != 1 || result.CustomChecks[0].Status != review.CustomCheckCouldNotEvaluate || result.CustomChecks[0].Units != 1 || result.CustomChecks[0].UnitsNotEvaluated != 0 ||
			result.CustomChecks[0].Reason != "3 files it covers are past the unit limit (--max-units)" {
			t.Fatalf("%s: exit=%d checks=%+v requests=%v\n%s", policy, code, result.CustomChecks, transport.requests, stderr)
		}
	}
	if code, result, _, stderr := codebaseCheckedReview(t, checkout, nil, "--exit-code-policy", "strict"); code != 0 || result.CustomChecks[0].Status != review.CustomCheckPassed || result.CustomChecks[0].Reason != "each of the 3 units it covers passed" {
		t.Fatalf("every unit: exit=%d checks=%+v\n%s", code, result.CustomChecks, stderr)
	}
}

// A check that covers source too large to review could not be evaluated,
// also when it covers nothing else.
func TestACheckOfSourceTooLargeToReviewIsNotEvaluated(t *testing.T) {
	checkout := codebaseCheckedCheckout(t, "version: 1\nchecks:\n  - name: everywhere\n    paths: [\"**\"]\n    mode: error\n    text: No secrets.\n  - name: large\n    paths: [\"large.go\"]\n    mode: error\n    text: No secrets.\n")
	commitFiles(t, checkout, map[string]string{"large.go": "package main\n\n// " + strings.Repeat("x", 200<<10) + "\n"})
	latestChangeSetup(t, checkout)
	code, result, _, stderr := codebaseCheckedReview(t, checkout, nil, "--exit-code-policy", "findings")
	if code == 0 || len(result.CustomChecks) != 2 {
		t.Fatalf("exit=%d checks=%+v\n%s", code, result.CustomChecks, stderr)
	}
	for index, units := range []int{3, 0} {
		if check := result.CustomChecks[index]; check.Status != review.CustomCheckCouldNotEvaluate || check.Units != units || check.Reason != "1 file it covers is over the file size limit" {
			t.Fatalf("check %+v\n%s", check, stderr)
		}
	}
}

// A run whose checks were not answered is not stored, so the next review
// sends it again; one with an inconclusive check is.
func TestOnlyARunWithItsChecksAnsweredIsStored(t *testing.T) {
	checkout := codebaseCheckedCheckout(t, codebaseChecksConfig)
	dir := latestChangeSetup(t, checkout)
	code, result, _, stderr := codebaseCheckedReview(t, checkout, map[string]string{"division-guard": "maybe"}, "--exit-code-policy", "strict")
	if code != 3 || result.CustomChecks[0].Status != review.CustomCheckCouldNotEvaluate || !strings.HasPrefix(result.CustomChecks[0].Reason, "u2: ") || len(codebaseStoredResults(t, dir)) != 2 {
		t.Fatalf("not answered: exit=%d checks=%+v\n%s", code, result.CustomChecks, stderr)
	}
	code, result, transport, stderr := codebaseCheckedReview(t, checkout, map[string]string{"division-guard": "inconclusive"}, "--exit-code-policy", "strict")
	if code != 0 || !slices.Equal(codebaseTestUnitsSent(t, transport), []string{"u2"}) || result.CustomChecks[0].Status != review.CustomCheckInconclusive || len(codebaseStoredResults(t, dir)) != 3 {
		t.Fatalf("inconclusive: exit=%d checks=%+v requests=%v\n%s", code, result.CustomChecks, transport.requests, stderr)
	}
	if _, result, transport, stderr := codebaseCheckedReview(t, checkout, nil); len(transport.requests) != 0 || result.CustomChecks[0].Status != review.CustomCheckInconclusive {
		t.Fatalf("again: checks=%+v requests=%v\n%s", result.CustomChecks, transport.requests, stderr)
	}
}

// A changed text or mode of a check, at the same HEAD, sends again only the
// general review of the units it covers; the specialists' results and the
// other units' stand in.
func TestAChangedCheckResendsOnlyTheGeneralReviewsItCovers(t *testing.T) {
	config := func(text, mode string) map[string]string {
		return map[string]string{".da-yu/config.yaml": "version: 1\nchecks:\n  - name: division-guard\n    paths: [\"a.go\"]\n    mode: " + mode + "\n    text: " + text + "\n"}
	}
	checkout := codebaseCheckedCheckout(t, config("First rule.", "error")[".da-yu/config.yaml"])
	latestChangeSetup(t, checkout)
	policies := []string{checkoutGit(t, checkout, "rev-parse", "HEAD")}
	for _, next := range []map[string]string{config("Second rule.", "error"), config("Second rule.", "warning")} {
		commitFiles(t, checkout, next)
		policies = append(policies, checkoutGit(t, checkout, "rev-parse", "HEAD"))
	}
	checkoutGit(t, checkout, "checkout", "-q", "-b", "feature")
	commitFiles(t, checkout, map[string]string{"src/keep.go": "package src\nconst Keep = 2\n"})
	for index, policy := range policies {
		checkoutGit(t, checkout, "update-ref", "refs/heads/main", policy)
		_, result, transport, stderr := codebaseCheckedReview(t, checkout, nil, "--specialists", "security_probe")
		want, reused := []string{"u2"}, 5
		if index == 0 {
			want, reused = []string{"u1", "u1", "u2", "u2", "u3", "u3"}, 0
		}
		sent := codebaseTestUnitsSent(t, transport)
		slices.Sort(sent)
		if !slices.Equal(sent, want) || result.RunsReused != reused || codebaseTestRequests(transport, "target_custom_checks") != 1 || result.CustomChecks[0].Mode != map[bool]string{true: "warning", false: "error"}[index == 2] {
			t.Fatalf("config %d: sent %v reused %d checks %+v\n%s", index, sent, result.RunsReused, result.CustomChecks, stderr)
		}
	}
}

// A stored result whose checks are not those that cover its unit is a miss.
func TestAStoredResultWithOtherChecksIsAMiss(t *testing.T) {
	configs := []localreview.CustomCheckConfig{{Name: "a", Mode: "error"}, {Name: "b", Mode: "warning"}}
	check := func(name, mode, status string) localreview.CustomCheck {
		return localreview.CustomCheck{Name: name, Mode: mode, Status: status}
	}
	for name, test := range map[string]struct {
		checks []localreview.CustomCheck
		want   bool
	}{
		"both":         {[]localreview.CustomCheck{check("a", "error", "failed"), check("b", "warning", "inconclusive")}, true},
		"none":         {nil, false},
		"one":          {[]localreview.CustomCheck{check("a", "error", "passed")}, false},
		"other name":   {[]localreview.CustomCheck{check("a", "error", "passed"), check("c", "warning", "passed")}, false},
		"other mode":   {[]localreview.CustomCheck{check("a", "error", "passed"), check("b", "error", "passed")}, false},
		"not answered": {[]localreview.CustomCheck{check("a", "error", "passed"), check("b", "warning", "could_not_evaluate")}, false},
	} {
		if got := answersAll(test.checks, configs); got != test.want {
			t.Errorf("%s: %t", name, got)
		}
	}
}

// codebaseRunReservations are the reservations an estimate of a review of
// one unit that holds a.go makes with count checks, with the general review
// and one specialist.
func codebaseRunReservations(t *testing.T, dir string, count int) (localreview.CodebaseEstimate, []uint64) {
	t.Helper()
	inventory, policy, err := runtimeconfig.LoadProtectedConfiguration(t.Context(), filepath.Join(dir, "routes.json"), filepath.Join(dir, "policy.json"))
	if err != nil {
		t.Fatal(err)
	}
	specialist, err := review.NewContextSpecialist("security_probe")
	if err != nil {
		t.Fatal(err)
	}
	var checks []localreview.CustomCheckConfig
	for index := range count {
		checks = append(checks, localreview.CustomCheckConfig{Name: fmt.Sprintf("check-%d", index), Mode: "error", Text: "A rule.", Paths: []string{"a.go"}})
	}
	checks = append(checks, localreview.CustomCheckConfig{Name: "elsewhere", Mode: "error", Text: "A rule.", Paths: []string{"docs/**"}})
	plan := codebaseplan.Plan{Units: []codebaseplan.Unit{{ID: "u1", Bytes: 100, Ranges: []codebaseplan.Range{{Range: targethandler.Range{Path: "a.go", StartLine: 1, EndLine: 3, Part: 1, Parts: 1}, Bytes: 100, FileBytes: 100}}}}}
	estimate, err := localreview.EstimateCodebase(plan, []review.ContextSpecialist{{}, specialist}, checks, inventory, policy, nil)
	if err != nil || len(estimate.Runs) != 2 {
		t.Fatalf("estimate %+v: %v", estimate, err)
	}
	return estimate, []uint64{estimate.Runs[0].Reservation(), estimate.Runs[1].Reservation()}
}

// The general review's run reserves its check requests, one for up to eight
// checks that cover its unit and two for more; a specialist's run reserves
// none. The total counts them.
func TestACodebaseRunReservesItsCheckRequests(t *testing.T) {
	dir, _ := codebasePricedSetup(t, codebaseUnitsCheckout(t))
	without, base := codebaseRunReservations(t, dir, 0)
	if base[0] != base[1] || len(without.Runs[0].CustomChecks) != 0 {
		t.Fatalf("without checks: %+v", without.Runs)
	}
	for count, requests := range map[int]int{1: 1, 8: 1, 9: 2, 16: 2} {
		estimate, reserved := codebaseRunReservations(t, dir, count)
		run := estimate.Runs[0]
		each := run.Checker.Reserved
		if len(run.CustomChecks) != requests || each == 0 || run.CustomChecks[0].Reserved != each || reserved[0] != base[0]+uint64(requests)*each || reserved[1] != base[1] ||
			estimate.Total.LargestRunMicroUSD != reserved[0] || estimate.Total.Requests != without.Total.Requests+requests || estimate.Total.MostMicroUSD <= without.Total.MostMicroUSD {
			t.Errorf("%d checks: %d requests, reserved %v from %v, total %+v", count, len(run.CustomChecks), reserved, base, estimate.Total)
		}
	}
}

// The cost cap and a key's limit refuse a run that fits them without its
// check requests, before anything is sent.
func TestTheCapAndTheKeyLimitCountTheCheckRequests(t *testing.T) {
	checkout := codebaseCheckedCheckout(t, codebaseNumberedChecks(9))
	dir, store := codebasePricedSetup(t, checkout)
	_, without := codebaseRunReservations(t, dir, 0)
	_, with := codebaseRunReservations(t, dir, 9)
	transport := latestFixtureTransport(t)
	transport.otherFiles = true
	refusal := "The next run of this review may cost up to " + spending.FormatUSD(with[0]) + ", which could pass the cost cap of "
	if code, _, stderr := runReviewCommand(t, checkout, "--codebase", "--path", "a.go", "--max-cost", strings.TrimPrefix(spending.FormatUSD(without[0]+10_000), "$")); code != 2 || len(transport.requests) != 0 || !initHas(stderr, refusal) {
		t.Fatalf("cap: exit=%d requests=%v, want %q\n%s", code, transport.requests, refusal, stderr)
	}
	spendingTestLimit(t, store, (without[0]/10_000+1)*10_000, spending.DefaultAlertPercents)
	_, result, transport, stderr := codebaseCheckedReview(t, checkout, nil, "--path", "a.go")
	if len(transport.requests) != 0 || result.Stop == nil || result.Stop.Reason != codebaseStopLimit {
		t.Fatalf("limit: requests=%v stop=%+v\n%s", transport.requests, result.Stop, stderr)
	}
	_, result, transport, stderr = codebaseCheckedReview(t, checkout, nil, "--path", "a.go", "--ignore-config")
	if len(transport.requests) == 0 || result.Stop != nil {
		t.Fatalf("without checks: requests=%v stop=%+v\n%s", transport.requests, result.Stop, stderr)
	}
}

// While a run's check request is in flight the ledger has no entry of the
// run, so a review killed then counts it at all it reserved, the check
// request included, and sends it again.
func TestAReviewKilledDuringACheckRequestCountsTheReservation(t *testing.T) {
	checkout := codebaseCheckedCheckout(t, codebaseNumberedChecks(1))
	dir, store := codebasePricedSetup(t, checkout)
	_, reserved := codebaseRunReservations(t, dir, 1)
	runs, killed := filepath.Join(dir, codebaseRunsFolder), filepath.Join(t.TempDir(), "runs")
	recorded := -1
	transport := latestFixtureTransport(t)
	transport.otherFiles, transport.generation = true, "empty"
	transport.customCheckHook = func(context.Context) {
		recorded = len(spendingMonthEntries(t, store))
		if err := os.CopyFS(killed, os.DirFS(runs)); err != nil {
			t.Error(err)
		}
	}
	runReviewCommand(t, checkout, "--codebase", "--path", "a.go", "--format", "json", "--max-cost", "5")
	if entries := spendingMonthEntries(t, store); recorded != 0 || len(entries) != 1 || entries[0].RequestsSent != 3 {
		t.Fatalf("%d entries during the check request, then %+v", recorded, entries)
	}
	if err := errors.Join(os.RemoveAll(runs), os.CopyFS(runs, os.DirFS(killed)), os.RemoveAll(store.Directory()), os.RemoveAll(filepath.Join(dir, summaryFolder, codebaseUnitsFolder))); err != nil {
		t.Fatal(err)
	}
	if err := filepath.WalkDir(runs, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Chmod(path, map[bool]fs.FileMode{true: 0o700, false: 0o600}[entry.IsDir()])
	}); err != nil {
		t.Fatal(err)
	}
	_, result, transport, stderr := codebaseCheckedReview(t, checkout, nil, "--path", "a.go")
	if !initHas(stderr, "Stopped after 0 of 1 units (up to "+spending.FormatUSD(reserved[0])+" spent). Continuing") && !initHas(stderr, "Stopped after 0 of 1 unit (up to "+spending.FormatUSD(reserved[0])+" spent). Continuing") {
		t.Fatalf("the killed run does not count at %d:\n%s", reserved[0], stderr)
	}
	if result.SpentMicroUSD <= reserved[0] || codebaseTestRequests(transport, "target_custom_checks") != 1 {
		t.Fatalf("spent %d after %d, requests %v", result.SpentMicroUSD, reserved[0], transport.requests)
	}
}

// A run whose result cannot be read again after its check requests failed.
func TestARunNotReadAgainAfterItsChecksFailed(t *testing.T) {
	member := localModelReviewMember{open: &openMemberSession{}}
	checks := member.readAgain(localreview.Result{}, []localreview.CustomCheck{{Name: "a", Mode: "error", Status: review.CustomCheckPassed}})
	report, err := member.result.Report()
	if checks != nil || err != nil || report.Status != "failed" || report.RunStatus != "unknown" {
		t.Fatalf("checks %+v, report %+v, %v", checks, report, err)
	}
}

// A run canceled during its check request is not stored, and its spend,
// recorded once, counts that request at the most it may have cost.
func TestACheckRequestWithoutAnAnswerCountsAtTheMostItMayCost(t *testing.T) {
	checkout := codebaseCheckedCheckout(t, codebaseNumberedChecks(1))
	dir, store := codebasePricedSetup(t, checkout)
	input, closer := io.Pipe()
	previous := reviewChecksInput
	reviewChecksInput = input
	t.Cleanup(func() { reviewChecksInput = previous })
	transport := latestFixtureTransport(t)
	transport.otherFiles, transport.generation = true, "empty"
	transport.customCheckHook = func(ctx context.Context) {
		_ = closer.Close()
		<-ctx.Done()
	}
	_, stdout, stderr := runReviewCommand(t, checkout, "--codebase", "--path", "a.go", "--format", "json", "--max-cost", "5", "--stop-on-stdin-close")
	result := codebaseTestResult(t, stdout)
	entries := spendingMonthEntries(t, store)
	_, reserved := codebaseRunReservations(t, dir, 1)
	const outputAllowance = 4096 * 2 // micro-USD, at $2 a million tokens
	if result.Complete || result.CustomChecks[0].Status != review.CustomCheckCouldNotEvaluate || len(codebaseStoredResults(t, dir)) != 0 ||
		len(entries) != 1 || entries[0].RequestsSent != 3 || entries[0].UsageKnown || entries[0].CostMicroUSD < outputAllowance || entries[0].CostMicroUSD > reserved[0] || result.SpentMicroUSD != entries[0].CostMicroUSD || result.SpentExact {
		t.Fatalf("ledger %+v, the run reserves %d\n%s\n%s", entries, reserved[0], stdout, stderr)
	}
}

// A continued review brings the answers of the units it finished and does
// not ask about them again.
func TestAContinuedCodebaseReviewKeepsItsAnswers(t *testing.T) {
	checkout := codebaseCheckedCheckout(t, "version: 1\nchecks:\n  - name: config-version\n    paths: [\".da-yu/**\"]\n    mode: error\n    text: The config names its version.\n")
	codebasePricedSetup(t, checkout)
	smallest := strings.TrimPrefix(spending.FormatUSD(codebaseSmallestCap(t, checkout)), "$")
	transport := latestFixtureTransport(t)
	transport.otherFiles, transport.promptTokens, transport.customCheckStatus = true, 50_000, "fail"
	_, stdout, stderr := runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", smallest)
	if result := codebaseTestResult(t, stdout); result.Stop == nil || result.Stop.UnitsDone != 1 || result.CI != "blocked" || result.CustomChecks[0].Status != review.CustomCheckFailed || codebaseTestRequests(transport, "target_custom_checks") != 1 {
		t.Fatalf("the review did not stop after one unit:\n%s\n%s", stdout, stderr)
	}
	_, result, transport, stderr := codebaseCheckedReview(t, checkout, nil)
	if result.Stop != nil || result.RunsReused != 1 || !slices.Equal(codebaseTestUnitsSent(t, transport), []string{"u2", "u3"}) || codebaseTestRequests(transport, "target_custom_checks") != 0 ||
		result.CustomChecks[0].Status != review.CustomCheckFailed || result.CI != "blocked" {
		t.Fatalf("checks %+v requests %v\n%s", result.CustomChecks, transport.requests, stderr)
	}
}

// The outcome of a check over the review is the first that applies: failed,
// could not be evaluated, inconclusive, passed, not applicable.
func TestCodebaseCustomCheckOutcomes(t *testing.T) {
	config := localreview.CustomCheckConfig{Name: "a", Mode: localreview.CustomCheckModeError, Text: "A rule.", Paths: []string{"**/*.go"}}
	finished := &codebaseTestRun{status: "no_candidates"}
	failed := &codebaseTestRun{status: "failed", detail: "transport"}
	const pass, fail, unsure, unread = review.CustomCheckPassed, review.CustomCheckFailed, review.CustomCheckInconclusive, review.CustomCheckCouldNotEvaluate
	for name, test := range map[string]struct {
		runs    []*codebaseTestRun
		answers []string
		paths   string
		want    string
		reason  string
		strict  int
	}{
		"failed before not evaluated": {[]*codebaseTestRun{failed, finished}, []string{"", fail}, "", "a failed 2/1/1 left out 0", "u2 says", 4},
		"failed before inconclusive":  {[]*codebaseTestRun{finished, finished}, []string{unsure, fail}, "", "a failed 2/1/0 left out 0", "u2 says", 4},
		"unit not finished":           {[]*codebaseTestRun{finished, failed}, []string{unsure, ""}, "", "a could_not_evaluate 2/0/1 left out 0", "the general review of u2 did not finish", 3},
		"unit left out":               {[]*codebaseTestRun{finished, nil}, []string{pass, ""}, "", "a could_not_evaluate 2/0/1 left out 0", "the general review of u2 did not finish", 3},
		"not answered":                {[]*codebaseTestRun{finished, finished}, []string{pass, unread}, "", "a could_not_evaluate 2/0/1 left out 0", "u2: u2 says", 3},
		"no answer kept":              {[]*codebaseTestRun{finished, finished}, []string{pass, ""}, "", "a could_not_evaluate 2/0/1 left out 0", "u2: " + customChecksUnread, 3},
		"inconclusive":                {[]*codebaseTestRun{finished, finished}, []string{pass, unsure}, "", "a inconclusive 2/0/0 left out 0", "u2 says", 0},
		"passed":                      {[]*codebaseTestRun{finished, finished}, []string{pass, pass}, "", "a passed 2/0/0 left out 0", "each of the 2 units it covers passed", 0},
		"passed in one unit":          {[]*codebaseTestRun{finished, finished}, []string{pass, ""}, "a.go", "a passed 1/0/0 left out 0", "u1 says", 0},
		"not applicable":              {[]*codebaseTestRun{finished, finished}, []string{"", ""}, "docs/**", "a not_applicable 0/0/0 left out 0", "", 0},
	} {
		r := codebaseTestReview(t, test.runs...)
		plan := codebaseplan.Plan{Units: []codebaseplan.Unit{{Ranges: []codebaseplan.Range{{Range: targethandler.Range{Path: "a.go"}}}}, {Ranges: []codebaseplan.Range{{Range: targethandler.Range{Path: "src/b.go"}}}}}}
		for index, status := range test.answers {
			if status == "" {
				continue
			}
			check := localreview.CustomCheck{Name: "a", Mode: config.Mode, Status: status, Reason: r.Units[index].ID + " says", Evidence: []localreview.CustomCheckEvidence{}}
			if status == fail {
				check.Evidence = append(check.Evidence, localreview.CustomCheckEvidence{Path: "src/b.go", StartLine: 1, EndLine: 1})
			}
			r.Units[index].customChecks = []localreview.CustomCheck{check}
		}
		checked := config
		if test.paths != "" {
			checked.Paths = []string{test.paths}
		}
		r.mergeCustomChecks(plan, []localreview.CustomCheckConfig{checked}, true)
		codebaseTestFinish(r)
		got := r.CustomChecks[0]
		if codebaseCheckSummary(got) != test.want || got.Reason != test.reason || (len(got.Evidence) == 1) != (got.Status == fail) {
			t.Errorf("%s: %s, reason %q, evidence %v", name, codebaseCheckSummary(got), got.Reason, got.Evidence)
		}
		if !localreview.ValidCustomChecks(r.customChecks()) {
			t.Errorf("%s: %+v is not a valid check", name, got)
		}
		if strict := r.exitCode(localreview.ExitPolicyStrict); r.Complete && strict != test.strict {
			t.Errorf("%s: strict exits %d, want %d", name, strict, test.strict)
		}
	}
}

// Ignoring every finding leaves a codebase review blocked while an
// error-mode check failed.
func TestAnIgnoredCodebaseFindingKeepsAFailedCheckBlocking(t *testing.T) {
	high := []localreview.ReportFinding{codebaseTestFinding("f1", "a.go", "Division by zero", diagnostics.SeverityError)}
	for _, mode := range []string{localreview.CustomCheckModeError, localreview.CustomCheckModeWarning} {
		for _, stopped := range []bool{false, true} {
			r := codebaseTestReview(t, &codebaseTestRun{status: "findings", findings: high}, &codebaseTestRun{status: "no_candidates"})
			if stopped {
				r = codebaseTestReview(t, &codebaseTestRun{status: "findings", findings: high}, nil)
				r.Stop = &codebaseStopWire{Reason: codebaseStopCanceled, UnitsDone: 1, Message: "Stopped after 1 of 2 units."}
				r.Units[1].Reason = codebaseStopCanceled
			}
			r.CustomChecks = []codebaseCustomCheckWire{{CustomCheck: localreview.CustomCheck{Name: "a", Mode: mode, Status: review.CustomCheckFailed, Reason: "No.", Evidence: []localreview.CustomCheckEvidence{{Path: "a.go", StartLine: 1, EndLine: 1}}}, Units: 1, UnitsFailed: 1}}
			codebaseTestFinish(r)
			identity := r.Findings[0].FindingIdentity
			r.ignore(map[string]string{identity: "F-000000000001"}, map[string]string{identity: "test fixture"}, nil)
			want, codes := "inconclusive", []int{3, 0, 0}
			if mode == localreview.CustomCheckModeError {
				want, codes = "blocked", []int{4, 4, 4}
			} else if stopped {
				codes = []int{3, 3, 3}
			}
			got := []int{r.exitCode(localreview.ExitPolicyDefault), r.exitCode(localreview.ExitPolicyFindings), r.exitCode(localreview.ExitPolicyStrict)}
			if r.CI != want || !slices.Equal(got, codes) {
				t.Errorf("%s stopped=%t: ci %s exits %v, want %s %v", mode, stopped, r.CI, got, want, codes)
			}
		}
	}
}
