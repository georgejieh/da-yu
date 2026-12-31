package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/georgejieh/da-yu/diagnostics"
	"github.com/georgejieh/da-yu/internal/review"
	"github.com/georgejieh/da-yu/localreview"
	"github.com/georgejieh/da-yu/runtimeconfig"
	"github.com/georgejieh/da-yu/spending"
)

// The checks need one request per eight, at most two; the spending worst
// case counts each at the per-request bound, once for the invocation.
func TestCustomChecksCountInTheSpendingWorstCase(t *testing.T) {
	for count, want := range map[int]int{0: 0, 1: 1, 2: 2, 16: 2, 17: 2} {
		if got := customCheckRequests(count); got != want {
			t.Errorf("%d checks: %d requests, want %d", count, got, want)
		}
	}
	const bound = 1_000_000
	s := &reviewSpending{worst: timesRuns(bound, 2), customChecks: timesRuns(bound, customCheckRequests(9)), runs: 3}
	if got := s.invocationWorst(); got != 8_000_000 {
		t.Fatalf("worst case %d, want three runs of two requests and two custom check requests", got)
	}
}

// A review with checks reserves its custom check requests at the per-request
// bound, and only a review that answers them does; an answer retry that fits
// the limit without them is refused with them, so they stay reserved.
func TestCustomCheckRequestsStayReservedForAnAnswerRetry(t *testing.T) {
	store := spendingTestStore(t)
	args, _ := spendingReviewSetup(t, "json")
	options, _, _, _, err := parseLocalModelReview(args[2:])
	if err != nil {
		t.Fatal(err)
	}
	inventory, policy, err := runtimeconfig.LoadProtectedConfiguration(t.Context(), options.inventory, options.policy)
	if err != nil {
		t.Fatal(err)
	}
	bound := policy.Budget().MaxCostMicroUSD()
	inputs := localModelReviewInputs{inventory: inventory, policy: policy}
	plain := newReviewSpending(inputs, options, io.Discard)
	for index := range 9 {
		inputs.customChecks = append(inputs.customChecks, localreview.CustomCheckConfig{Name: fmt.Sprintf("check-%d", index), Mode: localreview.CustomCheckModeError, Paths: []string{"**"}, Text: "The change is fine."})
	}
	checked := newReviewSpending(inputs, options, io.Discard)
	if plain == nil || checked == nil || plain.customChecks != 0 || checked.customChecks != 2*bound || checked.invocationWorst() != plain.invocationWorst()+2*bound {
		t.Fatalf("custom check reservation %d of worst case %d, plain worst case %d", checked.customChecks, checked.invocationWorst(), plain.invocationWorst())
	}
	specialist, err := review.NewContextSpecialist("security_probe")
	if err != nil {
		t.Fatal(err)
	}
	options.specialist = specialist
	if reserved := newReviewSpending(inputs, options, io.Discard).customChecks; reserved != 0 {
		t.Fatalf("a single specialist reserves %d for custom checks it never sends", reserved)
	}
	// The retry fits beside the review's own worst case, not beside the custom
	// check requests too.
	// A limit is whole cents, so round up to the next one.
	const cent = 10_000
	spendingTestLimit(t, store, (plain.invocationWorst()+bound+cent)/cent*cent, spending.DefaultAlertPercents)
	if bound < cent {
		t.Fatalf("the route's bound %d is under a cent, so the limit cannot tell the two worst cases apart", bound)
	}
	if !plain.allowAnswerRetry(bound) || checked.allowAnswerRetry(bound) {
		t.Fatal("an answer retry does not count the custom check requests")
	}
}

// A review that asks the checker nothing still reports the checks: one
// whose globs match none of the changed files is not applicable, and any
// other could not be evaluated, with why, so an error-mode check is never
// skipped silently. That is a review with a single specialist or an
// investigation, a general review that did not finish or cannot be read
// back, and a review since your last review whose branch files Git could
// not list; without the list every check could not be evaluated. A file the
// change removes makes a check of its path apply.
func TestCustomChecksOfAReviewThatAsksNothing(t *testing.T) {
	specialist, err := review.NewContextSpecialist("security_probe")
	if err != nil {
		t.Fatal(err)
	}
	configs := []localreview.CustomCheckConfig{
		{Name: "migration-rollback", Mode: localreview.CustomCheckModeError, Paths: []string{"db/**"}, Text: "Each migration has a down step."},
		{Name: "docs-updated", Mode: localreview.CustomCheckModeWarning, Paths: []string{"docs/**"}, Text: "The docs describe the change."},
	}
	unread := &localModelReviewMember{open: &openMemberSession{}}
	added := func(paths ...string) []localreview.ChangedFile {
		var files []localreview.ChangedFile
		for _, path := range paths {
			files = append(files, localreview.ChangedFile{Path: path, Change: review.CustomCheckAdded})
		}
		return files
	}
	for _, test := range []struct {
		name    string
		options localModelReviewOptions
		files   []localreview.ChangedFile
		since   bool
		member  *localModelReviewMember
		reason  string
		applies []bool
	}{
		{"investigation", localModelReviewOptions{investigation: "policy.json"}, added("db/1.sql"), false, &localModelReviewMember{}, customChecksNotAnswered, []bool{true, false}},
		{"specialist", localModelReviewOptions{specialist: specialist}, added("src/a.go"), false, &localModelReviewMember{}, customChecksNotAnswered, []bool{false, false}},
		{"removed file", localModelReviewOptions{specialist: specialist}, []localreview.ChangedFile{{Path: "docs/a.md", Change: review.CustomCheckRemoved}}, false, &localModelReviewMember{}, customChecksNotAnswered, []bool{false, true}},
		{"files unknown", localModelReviewOptions{specialist: specialist}, nil, false, &localModelReviewMember{}, customChecksNotAnswered, []bool{true, true}},
		{"general unfinished", localModelReviewOptions{}, added("db/1.sql", "docs/a.md"), false, &localModelReviewMember{}, customChecksUnfinished, []bool{true, true}},
		{"general unread", localModelReviewOptions{}, added("db/1.sql"), false, unread, customChecksUnread, []bool{true, false}},
		{"branch unlisted", localModelReviewOptions{}, nil, true, &localModelReviewMember{open: &openMemberSession{}}, customChecksUnlisted, []bool{true, true}},
	} {
		t.Run(test.name, func(t *testing.T) {
			inputs := localModelReviewInputs{customChecks: configs, checkedFiles: test.files, sinceLast: test.since}
			var stderr strings.Builder
			checks := evaluateCustomChecks(context.Background(), test.options, inputs, test.member, &stderr)
			if len(checks) != len(configs) || !strings.Contains(stderr.String(), "No custom check requests were sent: "+test.reason+".") {
				t.Fatalf("checks %+v\n%s", checks, stderr.String())
			}
			for index, check := range checks {
				status, reason := localreview.CustomCheckNotApplicable, ""
				if test.applies[index] {
					status, reason = review.CustomCheckCouldNotEvaluate, test.reason
				}
				if check.Name != configs[index].Name || check.Status != status || check.Reason != reason {
					t.Fatalf("check %+v, want %s %q", check, status, reason)
				}
			}
			if localreview.CustomChecksBlock(checks) != test.applies[0] {
				t.Fatalf("an error-mode check that could not be evaluated does not block: %+v", checks)
			}
		})
	}
	if answersCustomChecks(localModelReviewOptions{investigation: "policy.json"}) || answersCustomChecks(localModelReviewOptions{specialist: specialist}) || !answersCustomChecks(localModelReviewOptions{}) {
		t.Fatal("only a general review answers custom checks")
	}
}

// A failed check is one SARIF result under rule custom-check/NAME at the
// first lines it cites in a file the head has or, when it cites only removed
// files, at line 1 of the review config with those lines in its message;
// error for an error-mode check and warning otherwise. An error-mode check
// that was not evaluated is an error notification, and any other outcome is
// neither.
func TestCustomChecksInSARIF(t *testing.T) {
	gone := localreview.CustomCheckEvidence{Path: "db/0.sql", StartLine: 1, EndLine: 2, Removed: true}
	evidence := []localreview.CustomCheckEvidence{gone, {Path: "db/1.sql", StartLine: 3, EndLine: 4}, {Path: "db/2.sql", StartLine: 1, EndLine: 1}}
	results, rules, notifications := customCheckSARIFResults([]localreview.CustomCheck{
		{Name: "migration-rollback", Mode: localreview.CustomCheckModeError, Status: review.CustomCheckFailed, Reason: "No down step.", Evidence: evidence},
		{Name: "migration-kept", Mode: localreview.CustomCheckModeError, Status: review.CustomCheckFailed, Reason: "A migration was removed.", Evidence: []localreview.CustomCheckEvidence{gone}},
		{Name: "docs-updated", Mode: localreview.CustomCheckModeWarning, Status: review.CustomCheckFailed, Reason: "", Evidence: evidence[2:]},
		{Name: "changelog", Mode: localreview.CustomCheckModeError, Status: review.CustomCheckCouldNotEvaluate, Reason: review.CustomCheckNoAnswer, Evidence: []localreview.CustomCheckEvidence{}},
		{Name: "owners", Mode: localreview.CustomCheckModeWarning, Status: review.CustomCheckCouldNotEvaluate, Reason: review.CustomCheckNoAnswer, Evidence: []localreview.CustomCheckEvidence{}},
		{Name: "naming", Mode: localreview.CustomCheckModeError, Status: review.CustomCheckPassed, Evidence: []localreview.CustomCheckEvidence{}},
		{Name: "unclear", Mode: localreview.CustomCheckModeError, Status: review.CustomCheckInconclusive, Reason: review.CustomCheckNoEvidence, Evidence: []localreview.CustomCheckEvidence{}},
	})
	if len(results) != 3 || len(rules) != 3 || len(notifications) != 1 {
		t.Fatalf("results %+v rules %+v notifications %+v", results, rules, notifications)
	}
	removed := results[1]
	if removed.RuleID != "custom-check/migration-kept" || len(removed.Locations) != 1 || removed.Locations[0].PhysicalLocation.ArtifactLocation.URI != ".da-yu/config.yaml" || removed.Locations[0].PhysicalLocation.Region != (sarifRegion{StartLine: 1, EndLine: 1}) ||
		removed.Message.Text != "Custom check migration-kept failed (source: .da-yu/config.yaml), citing db/0.sql:1-2 (removed): A migration was removed." {
		t.Fatalf("result citing only a removed file %+v", removed)
	}
	results, rules = slices.Delete(results, 1, 2), slices.Delete(rules, 1, 2)
	first := results[0]
	region := first.Locations[0].PhysicalLocation.Region
	if first.RuleID != "custom-check/migration-rollback" || first.Level != "error" || first.Message.Text != "Custom check migration-rollback failed (source: .da-yu/config.yaml): No down step." ||
		first.Locations[0].PhysicalLocation.ArtifactLocation.URI != "db/1.sql" || region.StartLine != 3 || region.EndLine != 4 {
		t.Fatalf("result %+v", first)
	}
	if results[1].RuleID != "custom-check/docs-updated" || results[1].Level != "warning" || results[1].Message.Text != "Custom check docs-updated failed (source: .da-yu/config.yaml)" {
		t.Fatalf("result %+v", results[1])
	}
	if rules[0].ID != first.RuleID || rules[0].DefaultConfiguration.Level != "error" || rules[1].DefaultConfiguration.Level != "warning" {
		t.Fatalf("rules %+v", rules)
	}
	if notifications[0].Level != "error" || notifications[0].Message.Text != "Custom check changelog could not be evaluated: "+review.CustomCheckNoAnswer+"." {
		t.Fatalf("notification %+v", notifications[0])
	}
}

// customCheckSet is a completed review set of the general member alone with
// status, its CI disposition as the run gave it.
func customCheckSet(status, ci string) modelReviewSetWire {
	return modelReviewSetWire{Contract: modelReviewSetContract, Version: modelReviewSetVersion, Status: status, CI: ci, Complete: true, runStatus: "succeeded",
		Members:  []setMemberWire{{Member: generalMemberLabel, Launched: true, Status: status, CI: ci, RunStatus: "succeeded", reportAvailable: true, Limitations: []string{}}},
		Findings: []setFindingWire{}, Limitations: []string{}, Summary: setSummaryWire{BySeverity: map[string]int{}, ByCategory: map[string]int{}}}
}

// A review set with nothing proposed passes the strict policy only when no
// error-mode check failed or went unevaluated; its run property lists every
// check with its outcome.
func TestCustomChecksDecideTheStrictExitOfAReviewSet(t *testing.T) {
	evidence := []localreview.CustomCheckEvidence{{Path: "db/1.sql", StartLine: 1, EndLine: 1}}
	for _, test := range []struct {
		name  string
		check localreview.CustomCheck
		want  int
	}{
		{"passed", localreview.CustomCheck{Name: "a", Mode: localreview.CustomCheckModeError, Status: review.CustomCheckPassed, Evidence: []localreview.CustomCheckEvidence{}}, 0},
		{"warning failed", localreview.CustomCheck{Name: "a", Mode: localreview.CustomCheckModeWarning, Status: review.CustomCheckFailed, Reason: "No.", Evidence: evidence}, 0},
		{"failed", localreview.CustomCheck{Name: "a", Mode: localreview.CustomCheckModeError, Status: review.CustomCheckFailed, Reason: "No.", Evidence: evidence}, 4},
		{"could not evaluate", localreview.CustomCheck{Name: "a", Mode: localreview.CustomCheckModeError, Status: review.CustomCheckCouldNotEvaluate, Reason: review.CustomCheckNotAnswered, Evidence: []localreview.CustomCheckEvidence{}}, 3},
	} {
		set := customCheckSet("no_candidates", "inconclusive")
		set.CustomChecks = []localreview.CustomCheck{test.check}
		if localreview.CustomChecksFailed(set.CustomChecks) {
			set.CI = "blocked"
		}
		if code := set.exitCode(localreview.ExitPolicyStrict); code != test.want {
			t.Errorf("%s: strict exit %d, want %d", test.name, code, test.want)
		}
		sarif, err := encodeModelReviewSetSARIF(set, nil)
		if want := `"yuCustomChecks":[{"name":"a","mode":"` + test.check.Mode + `","status":"` + test.check.Status + `"}]`; err != nil || !strings.Contains(string(sarif), want) {
			t.Errorf("%s: SARIF lacks %s: %v\n%s", test.name, want, err, sarif)
		}
	}
}

// Ignoring every finding of a review set leaves it blocked while an
// error-mode check failed.
func TestAnIgnoredSetFindingKeepsAFailedCheckBlocking(t *testing.T) {
	failed := localreview.CustomCheck{Name: "a", Mode: localreview.CustomCheckModeError, Status: review.CustomCheckFailed, Reason: "No.", Evidence: []localreview.CustomCheckEvidence{{Path: "db/1.sql", StartLine: 1, EndLine: 1}}}
	keys, reasons := map[string]string{"finding": "F-3f9a2c71b0d4"}, map[string]string{"finding": "test fixture"}
	for name, checks := range map[string][]localreview.CustomCheck{"without checks": nil, "with a failed check": {failed}} {
		set := customCheckSet("findings", "blocked")
		set.Findings, set.CustomChecks = []setFindingWire{{FindingIdentity: "finding"}}, checks
		set.ignore(keys, reasons)
		if want := map[bool]string{true: "blocked", false: "inconclusive"}[checks != nil]; set.Ignored == nil || set.CI != want {
			t.Errorf("%s: ci=%s, want %s", name, set.CI, want)
		}
	}
}

// A high finding you ignored does not block a review set that did not
// finish: the set is judged by its status again, and a high finding that is
// not ignored still blocks it.
func TestAnIgnoredFindingDoesNotBlockASetThatDidNotFinish(t *testing.T) {
	merged, _ := mergeVerifiedFindings([]string{"general"}, [][]localreview.ReportFinding{{
		severityTestFinding("a", "Seed token is never checked", diagnostics.ReviewSeverityHigh),
		severityTestFinding("b", "Division by zero", diagnostics.ReviewSeverityHigh),
	}})
	if len(merged) != 2 || !hasErrorSeverityFinding(merged) {
		t.Fatalf("merged = %+v", merged)
	}
	keys, reasons := map[string]string{}, map[string]string{}
	for _, finding := range merged {
		keys[finding.FindingIdentity], reasons[finding.FindingIdentity] = "F-3f9a2c71b0d4", "test fixture"
	}
	for _, test := range []struct {
		status string
		kept   int
		want   string
	}{{"canceled", 0, "inconclusive"}, {"failed", 0, "error"}, {"refused", 0, "blocked"}, {"canceled", 1, "blocked"}} {
		set := customCheckSet(test.status, "blocked")
		set.Complete, set.Findings = false, slices.Clone(merged)
		ignored := map[string]string{}
		for _, finding := range merged[test.kept:] {
			ignored[finding.FindingIdentity] = reasons[finding.FindingIdentity]
		}
		set.ignore(keys, ignored)
		if set.Ignored == nil || set.Ignored.Count != len(merged)-test.kept || set.CI != test.want {
			t.Errorf("%s with %d not ignored: ci=%s, want %s", test.status, test.kept, set.CI, test.want)
		}
	}
}

// A review set without model-written checks closes the session the general
// member kept open for the custom checks before the set is built, so a
// session that fails at its close fails the member.
func TestAReviewSetClosesItsGeneralMember(t *testing.T) {
	closed := 0
	members := []localModelReviewMember{{open: &openMemberSession{close: func() error { closed++; return errors.New("close failed") }, recorded: true}}, {}}
	closeGeneralMember(context.Background(), localModelReviewInputs{}, members)
	closeGeneralMember(context.Background(), localModelReviewInputs{}, members)
	report, err := members[0].result.Report()
	if closed != 1 || members[0].open != nil || err != nil || report.Status != "failed" || report.RunStatus != "unknown" {
		t.Fatalf("closed %d times, open %v, report %+v, %v", closed, members[0].open != nil, report, err)
	}
	if _, err := members[1].result.Report(); err == nil {
		t.Fatal("a specialist member changed")
	}
}

// In a review set only the general member answers the custom checks, in one
// request. A failed error-mode check blocks a set with a medium finding
// under the findings policy; an error-mode check that could not be evaluated
// keeps a set with nothing proposed from passing the strict policy.
func TestCustomChecksInAReviewSet(t *testing.T) {
	const config = "version: 1\nchecks:\n  - name: division-guard\n    paths: [\"*.go\"]\n    mode: error\n    text: Every division guards a zero divisor.\n"
	checkout := configCheckout(t, map[string]string{".da-yu/config.yaml": config}, nil)
	latestChangeSetup(t, checkout)
	for _, test := range []struct {
		name, generation, checkStatus, policy, status string
		code                                          int
	}{
		{"failed check", "", "fail", "findings", "failed", 4},
		{"unevaluated check", "empty", "unclear", "strict", review.CustomCheckCouldNotEvaluate, 3},
		{"passed check", "empty", "pass", "strict", review.CustomCheckPassed, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			transport := &remoteModelTransport{t: t, target: "https://ollama.com/v1/chat/completions", models: map[string]string{"gemma4:31b": "", "qwen3.5:397b": ""}, verificationSeverity: "medium", generation: test.generation, customCheckStatus: test.checkStatus}
			remoteModelClient(t, transport)
			code, stdout, stderr := runReviewCommand(t, checkout, "--no-checks", "--branch", "--specialists", "bug_hunter", "--exit-code-policy", test.policy, "--format", "json")
			var set struct {
				Contract     string `json:"contract"`
				Members      []json.RawMessage
				CustomChecks []struct {
					Name   string `json:"name"`
					Status string `json:"status"`
				} `json:"custom_checks"`
			}
			if code != test.code || json.Unmarshal([]byte(stdout), &set) != nil || set.Contract != modelReviewSetContract || len(set.Members) != 2 ||
				len(set.CustomChecks) != 1 || set.CustomChecks[0].Name != "division-guard" || set.CustomChecks[0].Status != test.status {
				t.Fatalf("exit=%d, want %d\nstdout:\n%s\nstderr:\n%s", code, test.code, stdout, stderr)
			}
			asked := 0
			for _, request := range transport.requests {
				if strings.HasPrefix(request, "custom_checks:") {
					asked++
				}
			}
			if asked != 1 {
				t.Fatalf("custom checks requests %v", transport.requests)
			}
		})
	}
}

// Git lists the files a check may apply to with how they changed, a rename
// as a removal and an addition; when Git cannot list them, nothing is
// listed.
func TestCustomCheckFilesListEveryChange(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("Git is not installed")
	}
	checkout := t.TempDir()
	checkoutGit(t, checkout, "init", "-q", "-b", "main")
	writeRepoFiles(t, checkout, map[string]string{"db/1.sql": "one\n", "db/2.sql": "two\n", "db/3.sql": "three\n"})
	checkoutGit(t, checkout, "add", "-A")
	checkoutGit(t, checkout, "commit", "-q", "-m", "base")
	base := checkoutGit(t, checkout, "rev-parse", "HEAD")
	writeRepoFiles(t, checkout, map[string]string{"db/1.sql": "one!\n", "db/4.sql": "four\n"})
	checkoutGit(t, checkout, "rm", "-q", "db/2.sql")
	checkoutGit(t, checkout, "mv", "db/3.sql", "db/5.sql")
	checkoutGit(t, checkout, "add", "-A")
	checkoutGit(t, checkout, "commit", "-q", "-m", "head")
	head := checkoutGit(t, checkout, "rev-parse", "HEAD")
	want := []localreview.ChangedFile{
		{Path: "db/1.sql", Change: review.CustomCheckModified},
		{Path: "db/2.sql", Change: review.CustomCheckRemoved},
		{Path: "db/3.sql", Change: review.CustomCheckRemoved},
		{Path: "db/4.sql", Change: review.CustomCheckAdded},
		{Path: "db/5.sql", Change: review.CustomCheckAdded},
	}
	if got := customCheckFiles(t.Context(), checkout, base, head); !reflect.DeepEqual(got, want) {
		t.Fatalf("files %+v", got)
	}
	if got := customCheckFiles(t.Context(), checkout, head, head); got == nil || len(got) != 0 {
		t.Fatalf("no change: files %+v", got)
	}
	if got := customCheckFiles(t.Context(), t.TempDir(), base, head); got != nil {
		t.Fatalf("not a repository: files %+v", got)
	}
}

// A review since your last review answers the checks for every file the
// whole branch changes, so a check on a file only an earlier commit of the
// branch changed is still answered, and its failure still blocks. The
// changed lines are told against the policy tree, not the last review.
func TestCustomChecksOfAReviewSinceTheLast(t *testing.T) {
	const config = "version: 1\nchecks:\n  - name: division-guard\n    paths: [\"a.go\"]\n    mode: error\n    text: Every division guards a zero divisor.\n"
	checkout := configCheckout(t, map[string]string{".da-yu/config.yaml": config}, nil)
	latestChangeSetup(t, checkout)
	transport := latestFixtureTransport(t)
	transport.customCheckStatus = "fail"
	head := checkoutGit(t, checkout, "rev-parse", "HEAD")
	branchReviewed(t, checkout)
	commitFiles(t, checkout, map[string]string{"b.go": "package p\nfunc Other() int { return 1 }\n"})
	transport.generation, transport.otherFiles = "empty", true
	transport.requests, transport.payloads = nil, nil
	code, stdout, stderr := runReviewCommand(t, checkout)
	if code != 4 || !sinceLastStarted(stderr, head, "1 commit", 1) || !strings.Contains(stdout, "check: division-guard (error): failed, blocks CI; The migration has no down step. (a.go:1-1)\n") {
		t.Fatalf("exit=%d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	var asked []string
	for index, request := range transport.requests {
		if strings.HasPrefix(request, "custom_checks:") {
			asked = append(asked, transport.payloads[index])
		}
	}
	if len(asked) != 1 || !strings.Contains(asked[0], `"path":"a.go","change":"modified","start_line":1,"end_line":3,"changed_lines":[{"start_line":2,"end_line":2}],"removed_lines":[{"after_line":1,"text":"func Changed(x int) int { if x == 0 { return 0 }; return 10 / x }\n"}]`) {
		t.Fatalf("custom checks requests %v", asked)
	}
}
