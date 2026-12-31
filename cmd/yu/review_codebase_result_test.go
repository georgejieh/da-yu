package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/georgejieh/da-yu/codebaseplan"
	"github.com/georgejieh/da-yu/diagnostics"
	targethandler "github.com/georgejieh/da-yu/handlers/target"
	"github.com/georgejieh/da-yu/internal/evidence"
	"github.com/georgejieh/da-yu/internal/review"
	"github.com/georgejieh/da-yu/localreview"
	"github.com/georgejieh/da-yu/spending"
)

// codebaseTestFinding is a verified finding of a codebase review at line 1
// of path.
func codebaseTestFinding(identity, path, title string, severity diagnostics.Severity) localreview.ReportFinding {
	return localreview.ReportFinding{Identity: identity, Title: title, Claim: "Consume passes zero to Changed, which divides by it.", Severity: severity, Path: path, StartLine: 1, EndLine: 1,
		EvidenceIDs: []string{"e1"}, Category: "correctness", Origin: localreview.FindingOriginExisting}
}

// codebaseTestRun is a member's run of a unit: succeeded with findings, or
// not finished with status, failure detail and no findings when status is
// not a finished one.
type codebaseTestRun struct {
	status, detail string
	findings       []localreview.ReportFinding
}

// codebaseTestReview is the report of a review of two units by the general
// review, u1 of module . with a.go and u2 of module src with src/b.go, with
// one run of each unit; a nil run leaves its unit out. It is not finished.
func codebaseTestReview(t *testing.T, runs ...*codebaseTestRun) *codebaseReview {
	t.Helper()
	head, err := evidence.NewRevisionIdentity(evidence.RevisionKindGitCommit, evidence.RevisionAlgorithmSHA1, strings.Repeat("a", 40))
	if err != nil {
		t.Fatal(err)
	}
	unit := func(id, module, path string, size int) codebaseplan.Unit {
		return codebaseplan.Unit{ID: id, Module: module, Bytes: size, Ranges: []codebaseplan.Range{{Range: targethandler.Range{Path: path, StartLine: 1, EndLine: 3, Part: 1, Parts: 1}, Bytes: size, FileBytes: size}}}
	}
	plan := codebaseplan.Plan{Head: head, Path: ".", Digest: strings.Repeat("b", 64), Units: []codebaseplan.Unit{unit("u1", ".", "a.go", 10), unit("u2", "src", "src/b.go", 20)}}
	r := newCodebaseReview(plan, []review.ContextSpecialist{{}})
	for i, run := range runs {
		state := &r.Units[i]
		if run == nil {
			state.State = codebaseUnitLeftOut
			continue
		}
		state.State = codebaseUnitReviewed
		member := codebaseMemberWire{Member: "general", Status: run.status, RunStatus: "failed", FailureDetail: run.detail}
		if run.status == "findings" || run.status == "no_candidates" {
			member.RunStatus = "succeeded"
			state.labels, state.independence, state.findings = []string{"general"}, []string{""}, [][]localreview.ReportFinding{run.findings}
		}
		state.Members = append(state.Members, member)
	}
	return r
}

// codebaseTestFinish finishes a review estimated at four requests that cost
// nothing, with no cap.
func codebaseTestFinish(r *codebaseReview) {
	r.finish(spending.Estimate{Requests: 4, Costless: 4}, spending.NewCap(0, false), false)
}

// The findings of every unit are merged within their unit and ranked
// together: the stronger finding of the second unit ranks first, and each
// keeps its unit, module and origin.
func TestCodebaseReviewRanksTheFindingsOfEveryUnitTogether(t *testing.T) {
	high := codebaseTestFinding("f1", "a.go", "Division by zero", diagnostics.SeverityError)
	critical := codebaseTestFinding("f2", "src/b.go", "Command built from input", diagnostics.SeverityError)
	critical.ReviewSeverity = diagnostics.ReviewSeverityCritical
	r := codebaseTestReview(t, &codebaseTestRun{status: "findings", findings: []localreview.ReportFinding{high}}, &codebaseTestRun{status: "findings", findings: []localreview.ReportFinding{critical}})
	codebaseTestFinish(r)
	if len(r.Findings) != 2 || r.Findings[0].Unit != "u2" || r.Findings[0].Module != "src" || r.Findings[0].Rank != 1 || r.Findings[1].Unit != "u1" || r.Findings[1].Rank != 2 || r.Findings[1].Origin != localreview.FindingOriginExisting {
		t.Fatalf("findings %+v", r.Findings)
	}
	if r.Status != "findings" || r.CI != "blocked" || !r.Complete || r.Coverage != (codebaseCoverageWire{Files: 2, Bytes: 30, PlannedFiles: 2, PlannedBytes: 30}) {
		t.Fatalf("review %+v", r)
	}
}

// Near-identical findings at several places are one finding with its other
// places in text and Markdown, and separate findings in JSON; findings that
// say different things stay apart.
func TestCodebaseReviewShowsNearIdenticalFindingsOnce(t *testing.T) {
	same := codebaseTestReview(t, &codebaseTestRun{status: "findings", findings: []localreview.ReportFinding{codebaseTestFinding("f1", "a.go", "Division by zero", diagnostics.SeverityError)}},
		&codebaseTestRun{status: "findings", findings: []localreview.ReportFinding{codebaseTestFinding("f2", "src/b.go", "Division by zero", diagnostics.SeverityError)}})
	codebaseTestFinish(same)
	text := string(renderCodebaseReviewText(*same, localreview.RenderOptions{}))
	markdown := string(renderCodebaseReviewMarkdown(*same, localreview.RenderOptions{}))
	if strings.Count(text, "\nfinding: ") != 1 || !strings.Contains(text, "also at: src/b.go:1-1\n") || !strings.Contains(markdown, "Also at: `src/b.go:1-1`") {
		t.Fatalf("text:\n%s\nmarkdown:\n%s", text, markdown)
	}
	var stdout bytes.Buffer
	writeCodebaseReview("json", localreview.ExitPolicyDefault, localreview.RenderOptions{}, same, &stdout, &bytes.Buffer{})
	if decoded := codebaseTestResult(t, stdout.String()); len(decoded.Findings) != 2 {
		t.Fatalf("JSON findings %+v", decoded.Findings)
	}
	other := codebaseTestFinding("f2", "src/b.go", "Unclosed file handle leaks descriptors", diagnostics.SeverityError)
	other.Claim = "Load opens the file and never closes it on the error path."
	apart := codebaseTestReview(t, &codebaseTestRun{status: "findings", findings: []localreview.ReportFinding{codebaseTestFinding("f1", "a.go", "Division by zero", diagnostics.SeverityError)}},
		&codebaseTestRun{status: "findings", findings: []localreview.ReportFinding{other}})
	codebaseTestFinish(apart)
	if text := string(renderCodebaseReviewText(*apart, localreview.RenderOptions{})); strings.Count(text, "\nfinding: ") != 2 || strings.Contains(text, "also at: ") {
		t.Fatalf("text:\n%s", text)
	}
}

// A review that did not run to its end, or with runs that did not finish,
// is judged as a review set is: it exits 0 only under always-zero, and
// then only when a run finished.
func TestCodebaseReviewJudgesAReviewThatDidNotFinish(t *testing.T) {
	high := []localreview.ReportFinding{codebaseTestFinding("f2", "src/b.go", "Division by zero", diagnostics.SeverityError)}
	medium := []localreview.ReportFinding{codebaseTestFinding("f2", "src/b.go", "Division by zero", diagnostics.SeverityWarning)}
	failed := &codebaseTestRun{status: "failed", detail: "model_output_invalid"}
	clean := &codebaseTestRun{status: "no_candidates"}
	for _, test := range []struct {
		name                               string
		runs                               []*codebaseTestRun
		stop                               string
		status, ci                         string
		complete                           bool
		standard, findings, strict, always int
	}{
		{"a failed unit", []*codebaseTestRun{failed, clean}, "", "incomplete", "inconclusive", false, 3, 3, 3, 0},
		{"a failed unit beside a high finding", []*codebaseTestRun{failed, {status: "findings", findings: high}}, "", "findings", "blocked", false, 4, 4, 4, 0},
		{"every unit failed", []*codebaseTestRun{failed, failed}, "", "failed", "error", false, 1, 1, 1, 1},
		{"stopped at the cost cap", []*codebaseTestRun{clean, nil}, codebaseStopCap, "refused", "blocked", false, 4, 4, 4, 0},
		{"stopped at the cost cap after a failed run and a finished one", []*codebaseTestRun{failed, clean}, codebaseStopCap, "refused", "blocked", false, 4, 4, 4, 0},
		{"canceled after a failed run and a finished one", []*codebaseTestRun{failed, clean}, codebaseStopCanceled, "canceled", "inconclusive", false, 3, 3, 3, 0},
		{"stopped at the cost cap after the only run failed", []*codebaseTestRun{failed, nil}, codebaseStopCap, "failed", "error", false, 1, 1, 1, 1},
		{"stopped on a repeating failure", []*codebaseTestRun{clean, failed}, codebaseStopFailure, "failed", "error", false, 1, 1, 1, 0},
		{"canceled", []*codebaseTestRun{clean, nil}, codebaseStopCanceled, "canceled", "inconclusive", false, 3, 3, 3, 0},
		{"complete with a medium finding", []*codebaseTestRun{clean, {status: "findings", findings: medium}}, "", "findings", "blocked", true, 4, 0, 4, 0},
		{"complete and clean", []*codebaseTestRun{clean, clean}, "", "no_candidates", "inconclusive", true, 3, 0, 0, 0},
	} {
		r := codebaseTestReview(t, test.runs...)
		if test.stop != "" {
			r.Stop = &codebaseStopWire{Reason: test.stop, UnitsDone: 1, Message: "Stopped after 1 of 2 units."}
			if test.runs[1] == nil {
				r.Units[1].Reason = test.stop
			}
		}
		codebaseTestFinish(r)
		codes := []int{r.exitCode(localreview.ExitPolicyDefault), r.exitCode(localreview.ExitPolicyFindings), r.exitCode(localreview.ExitPolicyStrict), r.exitCode(localreview.ExitPolicyAlwaysZero)}
		if r.Status != test.status || r.CI != test.ci || r.Complete != test.complete || !slices.Equal(codes, []int{test.standard, test.findings, test.strict, test.always}) {
			t.Fatalf("%s: status %s ci %s complete %v codes %v", test.name, r.Status, r.CI, r.Complete, codes)
		}
	}
}

// A finding you ignored does not block a review that stopped early: a
// canceled review whose only high finding is ignored is inconclusive, and
// one that stopped at the cost cap stays blocked by its stop.
func TestAnIgnoredFindingDoesNotBlockACodebaseReviewThatStopped(t *testing.T) {
	high := []localreview.ReportFinding{codebaseTestFinding("f1", "a.go", "Division by zero", diagnostics.SeverityError)}
	for stop, want := range map[string]struct {
		ci   string
		code int
	}{codebaseStopCanceled: {"inconclusive", 3}, codebaseStopCap: {"blocked", 4}} {
		r := codebaseTestReview(t, &codebaseTestRun{status: "findings", findings: high}, nil)
		r.Stop = &codebaseStopWire{Reason: stop, UnitsDone: 1, Message: "Stopped after 1 of 2 units."}
		r.Units[1].Reason = stop
		codebaseTestFinish(r)
		if len(r.Findings) != 1 || r.CI != "blocked" || r.exitCode(localreview.ExitPolicyDefault) != 4 {
			t.Fatalf("%s: ci %s with %d findings before the ignore", stop, r.CI, len(r.Findings))
		}
		identity := r.Findings[0].FindingIdentity
		r.ignore(map[string]string{identity: "F-000000000001"}, map[string]string{identity: "test fixture"}, nil)
		if r.Ignored == nil || r.CI != want.ci || r.exitCode(localreview.ExitPolicyDefault) != want.code {
			t.Fatalf("%s: ci %s exit %d after the ignore", stop, r.CI, r.exitCode(localreview.ExitPolicyDefault))
		}
	}
}

// A SARIF log over its byte bound keeps the top-ranked results that fit and
// counts the rest in a notification; the JSON report keeps every finding.
func TestCodebaseSARIFKeepsTheTopFindingsThatFit(t *testing.T) {
	r := codebaseTestReview(t, &codebaseTestRun{status: "findings", findings: []localreview.ReportFinding{codebaseTestFinding("f1", "a.go", "Division by zero", diagnostics.SeverityError)}}, &codebaseTestRun{status: "no_candidates"})
	codebaseTestFinish(r)
	first := r.Findings[0]
	r.Findings = nil
	for rank := 1; rank <= 40; rank++ {
		finding := first
		finding.Rank, finding.FindingIdentity, finding.Key = rank, fmt.Sprintf("%064x", rank), fmt.Sprintf("key-%d", rank)
		finding.report.Identity, finding.report.Claim = finding.FindingIdentity, strings.Repeat("x", 200<<10)
		r.Findings = append(r.Findings, finding)
	}
	encoded, err := encodeCodebaseReviewSARIF(*r)
	if err != nil || len(encoded) > maxDiagnosticSARIFBytes {
		t.Fatalf("%d bytes, %v", len(encoded), err)
	}
	var log sarifLog
	if err := json.Unmarshal(encoded, &log); err != nil {
		t.Fatal(err)
	}
	kept := len(log.Runs[0].Results)
	if kept == 0 || kept >= 40 {
		t.Fatalf("kept %d results", kept)
	}
	for _, result := range log.Runs[0].Results {
		var rank int
		if _, err := fmt.Sscanf(result.PartialFingerprints["daYuFindingKey/v1"], "key-%d", &rank); err != nil || rank > kept {
			t.Fatalf("kept the finding of rank %d of %d (%v)", rank, kept, err)
		}
	}
	notice := fmt.Sprintf("the %d lowest-ranked do not fit", 40-kept)
	if !slices.ContainsFunc(log.Runs[0].Invocations[0].ToolExecutionNotifications, func(n sarifNotification) bool { return strings.Contains(n.Message.Text, notice) }) {
		t.Fatalf("no notification says %q: %+v", notice, log.Runs[0].Invocations[0].ToolExecutionNotifications)
	}
}

// A review stopped because a run's session did not shut down counts what
// that run still holds against the cost cap as spent, as an upper bound,
// and is judged failed.
func TestACodebaseReviewCountsTheHoldOfASessionThatDidNotClose(t *testing.T) {
	r := codebaseTestReview(t, &codebaseTestRun{status: "failed", detail: "model_output_invalid"}, nil)
	r.Stop = &codebaseStopWire{Reason: codebaseStopUndrained, Message: "Stopped after 0 of 2 units: the session did not shut down."}
	costCap := spending.NewCap(1_000, true)
	if !costCap.Reserve(400) {
		t.Fatal("the run's reservation was refused")
	}
	r.finish(spending.Estimate{Requests: 4}, costCap, true)
	if r.SpentMicroUSD != 400 || r.SpentExact || r.Status != "failed" || r.Complete {
		t.Fatalf("spent %d (exact %v), status %s", r.SpentMicroUSD, r.SpentExact, r.Status)
	}
}

// The kept record says a review finished only when it is complete: one
// that ran to its end with a run that did not finish is kept as not finished.
func TestACodebaseRecordIsFinishedOnlyWhenComplete(t *testing.T) {
	failed := &codebaseTestRun{status: "failed", detail: "model_output_invalid"}
	clean := &codebaseTestRun{status: "no_candidates"}
	for _, test := range []struct {
		name     string
		runs     []*codebaseTestRun
		finished bool
	}{
		{"complete", []*codebaseTestRun{clean, clean}, true},
		{"a run that did not finish", []*codebaseTestRun{failed, clean}, false},
	} {
		r := codebaseTestReview(t, test.runs...)
		codebaseTestFinish(r)
		if kept := r.record(); r.Stop != nil || kept.Finished != test.finished || kept.Finished != r.Complete {
			t.Fatalf("%s: finished %v, complete %v", test.name, kept.Finished, r.Complete)
		}
	}
}

// Text and Markdown say what was reviewed and left out, the cost, why the
// review stopped and which runs did not finish, then list the findings by
// module; JSON is the declared contract. A report that cannot be written
// exits 1.
func TestCodebaseReviewWriters(t *testing.T) {
	findings := []localreview.ReportFinding{codebaseTestFinding("f1", "a.go", "Division by zero", diagnostics.SeverityError)}
	r := codebaseTestReview(t, &codebaseTestRun{status: "findings", findings: findings}, nil)
	r.Stop = &codebaseStopWire{Reason: codebaseStopCap, UnitsDone: 1, Message: "Stopped at the cost cap after 1 of 2 units."}
	r.Units[1].Reason = codebaseStopCap
	r.LeftOut = []codebaseLeftOutWire{{Reason: codebaseplan.ReasonTest, Files: 2, Paths: []string{"a_test.go", "b_test.go"}}}
	codebaseTestFinish(r)
	text := string(renderCodebaseReviewText(*r, localreview.RenderOptions{Verbose: true}))
	for _, want := range []string{"status: refused\nci: blocked\n", "reviewed: the whole codebase at aaaaaaaaaaaa: 1 of 2 units; 1 of 2 files and 10 of 30 bytes in units whose every run finished\n", "reviewers: general\n",
		"units left out: 1 (stopped at the cost cap)\n", "files left out: 2 test files (context only)\n", "cost: expected nothing; spent $0.00; no cap\n", "stopped: Stopped at the cost cap after 1 of 2 units.\n",
		"unit: u2 module=src state=cost_cap ranges=1 bytes=20\n", "module: .\nconfirmed findings (ranked): 1\n", "origin: found in existing code\n", "incomplete: not every unit was reviewed", "comprehensive clearance: false\n"} {
		if !strings.Contains(text, want) {
			t.Fatalf("text lacks %q:\n%s", want, text)
		}
	}
	markdown := string(renderCodebaseReviewMarkdown(*r, localreview.RenderOptions{}))
	if !strings.HasPrefix(markdown, "## Da Yu codebase review\n") || !strings.Contains(markdown, "### Module `.`") || !strings.Contains(markdown, "- Stopped: Stopped at the cost cap after 1 of 2 units.\n") || !strings.HasSuffix(markdown, localreview.MarkdownFooter) {
		t.Fatalf("markdown:\n%s", markdown)
	}
	var stdout, stderr bytes.Buffer
	if code := writeCodebaseReview("json", localreview.ExitPolicyDefault, localreview.RenderOptions{}, r, &stdout, &stderr); code != 4 {
		t.Fatalf("exit %d", code)
	}
	var wire map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &wire); err != nil || wire["contract"] != codebaseReviewContract || wire["schema_version"] != float64(1) || wire["plan_digest"] != strings.Repeat("b", 64) || wire["comprehensive_clearance"] != false {
		t.Fatalf("JSON %v:\n%s", err, stdout.String())
	}
	if code := writeCodebaseReview("text", localreview.ExitPolicyAlwaysZero, localreview.RenderOptions{}, r, errorWriter{}, &stderr); code != 1 {
		t.Fatalf("a report that was not written exits %d", code)
	}
}

// The progress of a unit names it, its module, its first path and the
// spend against the cap; the stop at the cap says after how many units.
func TestCodebaseReviewProgressAndCapText(t *testing.T) {
	unit := codebaseplan.Unit{ID: "u2", Module: "src", Ranges: []codebaseplan.Range{{Range: targethandler.Range{Path: "src/b.go", StartLine: 1, EndLine: 3, Part: 1, Parts: 1}}}}
	costCap := spending.NewCap(100_000, true)
	if got := codebaseProgressText(1, 3, unit, costCap); got != "Unit 2 of 3 · src · src/b.go · $0.00 of $0.10 spent" {
		t.Fatalf("progress %q", got)
	}
	if !costCap.Reserve(30_000) {
		t.Fatal("reservation refused")
	}
	costCap.Settle(30_000, 20_000, true)
	want := "Stopped at the cost cap after 1 of 3 units ($0.02 spent). The next run may cost up to $0.09, which could pass the cap of $0.10. To continue, run the same command with --max-cost 0.11 or more."
	if got := capRefusal(costCap, 90_000, 1, 3); got != want {
		t.Fatalf("cap %q", got)
	}
	unit.Config = true
	if got := codebaseProgressText(0, 1, unit, spending.NewCap(0, false)); got != "Unit 1 of 1 · repository configuration · src/b.go · $0.00 spent" {
		t.Fatalf("progress %q", got)
	}
}

// Only a run that failed for a reason no unit causes stops the review at
// once; a provider's refusal of one request, which may be its size or its
// content, does not.
func TestCodebaseStopsAtOnce(t *testing.T) {
	for _, test := range []struct {
		member codebaseMemberWire
		want   bool
	}{
		{codebaseMemberWire{Status: "refused", RunStatus: "failed", FailureDetail: "provider_authentication_failed"}, true},
		{codebaseMemberWire{Status: "refused", RunStatus: "failed", FailureDetail: "provider_payment_required"}, true},
		{codebaseMemberWire{Status: "refused", RunStatus: "failed", FailureDetail: "provider_model_unavailable"}, true},
		{codebaseMemberWire{Status: "refused", RunStatus: "failed", FailureDetail: "provider_model_retired"}, true},
		{codebaseMemberWire{Status: "refused", RunStatus: "failed", FailureDetail: localreview.FailureDetailProviderNoAllowedEndpoint}, true},
		{codebaseMemberWire{Status: "refused", RunStatus: "not_opened"}, true},
		{codebaseMemberWire{Status: "refused", RunStatus: "failed", FailureDetail: "provider_request_rejected"}, false},
		{codebaseMemberWire{Status: "refused", RunStatus: "failed", FailureDetail: "provider_authorization_denied"}, false},
		{codebaseMemberWire{Status: "failed", RunStatus: "failed", FailureDetail: "model_output_invalid"}, false},
		{codebaseMemberWire{Status: "failed", RunStatus: "failed", FailureDetail: "provider_rate_limited"}, false},
		{codebaseMemberWire{Status: "canceled", RunStatus: "not_opened"}, false},
		{codebaseMemberWire{Status: "failed", RunStatus: "unknown"}, false},
		{codebaseMemberWire{Status: "findings", RunStatus: "succeeded"}, false},
	} {
		if got := codebaseStopsAtOnce(test.member); got != test.want {
			t.Fatalf("%+v: %v", test.member, got)
		}
	}
}

// Three runs in a row that end with the same failure and detail stop the
// review once they reviewed two units, also when the failure has no detail;
// a run that finished or failed otherwise starts the count again.
func TestCodebaseFailureStreak(t *testing.T) {
	down := codebaseMemberWire{Status: "failed", RunStatus: "failed", Failure: "provider_server_error"}
	rejected := codebaseMemberWire{Status: "refused", RunStatus: "failed", Failure: "provider_request_rejected", FailureDetail: "provider_request_rejected"}
	ok := codebaseMemberWire{Status: "findings", RunStatus: "succeeded"}
	for _, test := range []struct {
		name  string
		units []string
		runs  []codebaseMemberWire
		stop  int
	}{
		{"three units down", []string{"u1", "u2", "u3"}, []codebaseMemberWire{down, down, down}, 2},
		{"two units, three runs", []string{"u1", "u1", "u2"}, []codebaseMemberWire{down, down, down}, 2},
		{"one unit's three runs", []string{"u1", "u1", "u1"}, []codebaseMemberWire{down, down, down}, -1},
		{"a success between", []string{"u1", "u2", "u3", "u4"}, []codebaseMemberWire{down, down, ok, down}, -1},
		{"another failure between", []string{"u1", "u2", "u3", "u4", "u5"}, []codebaseMemberWire{down, down, rejected, down, down}, -1},
	} {
		var streak codebaseFailureStreak
		stopped := -1
		for i, member := range test.runs {
			if streak.add(test.units[i], member) && stopped < 0 {
				stopped = i
			}
		}
		if stopped != test.stop {
			t.Fatalf("%s: stopped at run %d, want %d", test.name, stopped, test.stop)
		}
	}
}

// The members are the general review and then the specialists by profile
// ID: auto takes those of the highest priority, up to the limit; --profile
// runs its specialist alone.
func TestCodebaseMembers(t *testing.T) {
	specialist := func(id string) review.ContextSpecialist {
		value, err := review.NewContextSpecialist(id)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	for _, test := range []struct {
		options localModelReviewOptions
		want    []string
	}{
		{localModelReviewOptions{}, []string{"general"}},
		{localModelReviewOptions{specialists: specialistRequest{mode: specialistModeAuto, max: 2}}, []string{"general", "bug_hunter", "security_probe"}},
		{localModelReviewOptions{specialists: specialistRequest{mode: specialistModeExplicit, explicit: []review.ContextSpecialist{specialist("security_probe"), specialist("backend")}, max: 3}}, []string{"general", "backend", "security_probe"}},
		{localModelReviewOptions{specialist: specialist("security_probe")}, []string{"security_probe"}},
	} {
		members, err := codebaseMembers(test.options)
		if err != nil {
			t.Fatal(err)
		}
		var labels []string
		for _, member := range members {
			labels = append(labels, memberLabel(member))
		}
		if !slices.Equal(labels, test.want) {
			t.Fatalf("%+v: %v", test.options.specialists, labels)
		}
	}
}
