package main

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/georgejieh/da-yu/diagnostics"
	"github.com/georgejieh/da-yu/internal/findingtrack"
	"github.com/georgejieh/da-yu/internal/review"
	"github.com/georgejieh/da-yu/internal/reviewapp"
	"github.com/georgejieh/da-yu/localreview"
)

// The findings of a codebase review's record name the routes of their
// finders, also when a stored result stood in for the run.
func TestACodebaseRecordKeepsTheFindersOfFreshAndReusedRuns(t *testing.T) {
	checkout := codebaseUnitsCheckout(t)
	dir := latestChangeSetup(t, checkout)
	for _, reused := range []int{0, 3} {
		latestFixtureTransport(t).otherFiles = true
		_, stdout, stderr := runReviewCommand(t, checkout, "--codebase", "--format", "json", "--max-cost", "1")
		if result := codebaseTestResult(t, stdout); result.RunsReused != reused || len(result.Findings) != 3 {
			t.Fatalf("%d runs reused, want %d\n%s", result.RunsReused, reused, stderr)
		}
		records := readReviewHistory(dir)
		if len(records) == 0 {
			t.Fatal("no record")
		}
		for _, finding := range records[0].Review.Findings {
			if len(finding.Finders) != 1 || finding.Finders[0].Model != "gemma4:31b" {
				t.Fatalf("%d runs reused: finders %+v", reused, finding.Finders)
			}
		}
		if reused > 0 && !reflect.DeepEqual(records[0].Review.Findings[0].Finders, records[len(records)-1].Review.Findings[0].Finders) {
			t.Fatalf("finders %+v", records)
		}
	}
}

// The groups of a record, taken in the order of their numbers and each led
// by its best-ranked finding, are the modules, findings and other places of
// the text report. An ignored finding has no group.
func TestTheGroupsOfACodebaseRecordAreInTheOrderOfTheText(t *testing.T) {
	finding := func(identity, path string, line uint32, title, claim string, severity diagnostics.Severity) localreview.ReportFinding {
		value := codebaseTestFinding(identity, path, title, severity)
		value.StartLine, value.EndLine = line, line
		if claim != "" {
			value.Claim = claim
		}
		return value
	}
	worst := finding("f1", "src/b.go", 1, "Command built from input", "Run passes the query to a shell.", diagnostics.SeverityError)
	worst.ReviewSeverity = diagnostics.ReviewSeverityCritical
	r := codebaseTestReview(t, &codebaseTestRun{status: "findings", findings: []localreview.ReportFinding{
		finding("f2", "a.go", 1, "Division by zero", "", diagnostics.SeverityError),
		finding("f3", "a.go", 3, "Unclosed file handle leaks descriptors", "Load opens the file and never closes it on the error path.", diagnostics.SeverityWarning),
	}}, &codebaseTestRun{status: "findings", findings: []localreview.ReportFinding{
		worst,
		finding("f4", "src/b.go", 2, "Division by zero", "", diagnostics.SeverityError),
		finding("f5", "src/b.go", 3, "Retry loop never stops", "Fetch repeats a refused request without a limit.", diagnostics.SeverityWarning),
		finding("f6", "src/b.go", 40, "Lock held across the callback", "Notify calls the listener while the mutex is taken.", diagnostics.SeverityError),
	}})
	codebaseTestFinish(r)
	ignored := r.Findings[slices.IndexFunc(r.Findings, func(f codebaseFindingWire) bool { return f.Title == "Lock held across the callback" })].FindingIdentity
	r.ignore(map[string]string{ignored: "F-000000000001"}, map[string]string{ignored: "documented"}, nil)

	var want []string
	module := false
	for _, line := range strings.Split(string(renderCodebaseReviewText(*r, localreview.RenderOptions{})), "\n") {
		module = module || strings.HasPrefix(line, "module: ")
		if strings.HasPrefix(line, "ignored") {
			break
		}
		if module && (strings.HasPrefix(line, "module: ") || strings.HasPrefix(line, "finding: ") || strings.HasPrefix(line, "also at: ")) {
			want = append(want, line)
		}
	}
	record := r.record()
	groups := map[int][]reviewapp.Finding{}
	for _, value := range record.Findings {
		if (value.Group == 0) != value.Ignored || value.Unit == "" {
			t.Fatalf("finding %+v", value)
		}
		if value.Group > 0 {
			groups[value.Group] = append(groups[value.Group], value)
		}
	}
	var got []string
	last := ""
	for number := 1; number <= len(groups); number++ {
		group := groups[number]
		if len(group) == 0 {
			t.Fatalf("no group %d: %+v", number, record.Findings)
		}
		if group[0].Module != last {
			last = group[0].Module
			got = append(got, "module: "+last)
		}
		got = append(got, "finding: "+group[0].Severity+" "+group[0].Title)
		var places []string
		for _, other := range group[1:] {
			places = append(places, fmt.Sprintf("%s:%d-%d", other.Path, other.StartLine, other.EndLine))
		}
		if len(places) > 0 {
			got = append(got, "also at: "+strings.Join(places, ", "))
		}
	}
	if len(want) != 7 || !slices.Equal(got, want) {
		t.Fatalf("record %q\ntext %q", got, want)
	}
}

// A record whose units and findings do not fit together keeps the
// top-ranked findings with only their units.
func TestACodebaseRecordIsBoundWithItsUnits(t *testing.T) {
	record := &reviewapp.Review{Status: "findings", CI: "blocked", Finished: true, Head: strings.Repeat("ab", 20), Kind: reviewKindCodebase, Codebase: &reviewapp.CodebaseScope{Path: ".", Units: 40, UnitsFinished: 40}}
	for rank := 1; rank <= 40; rank++ {
		unit := fmt.Sprintf("u%d", rank)
		record.Findings = append(record.Findings, reviewapp.Finding{Rank: rank, Identity: fmt.Sprintf("%064x", rank), Severity: "high", Title: "Finding", Path: "a.go", Side: findingtrack.SideHead, StartLine: 1, EndLine: 1, Unit: unit, Module: ".", Group: rank})
		record.Codebase.ReviewedUnits = append(record.Codebase.ReviewedUnits, reviewapp.ReviewedUnit{ID: unit, Ranges: []reviewapp.UnitRange{{Path: strings.Repeat("x", 200<<10), StartLine: 1, EndLine: 1, Part: 1, Parts: 1}}})
	}
	fitCodebaseRecord(record)
	kept, scope := len(record.Findings), record.Codebase
	if kept == 0 || kept >= 40 || scope.FindingsNotKept != 40-kept || len(scope.ReviewedUnits) != kept || scope.ReviewedUnits[kept-1].ID != record.Findings[kept-1].Unit {
		t.Fatalf("kept %d findings and %d units, not kept %d", kept, len(scope.ReviewedUnits), scope.FindingsNotKept)
	}
	dir := t.TempDir()
	if _, err := recordReviewHistory(t.Context(), dir, record); err != nil {
		t.Fatal(err)
	}
	if records := readReviewHistory(dir); len(records) != 1 || !reflect.DeepEqual(records[0].Review.Codebase, scope) {
		t.Fatalf("history of %d records", len(records))
	}
}

// A codebase record without the fields for units, groups and the request
// still reads.
func TestAnOlderCodebaseRecordReads(t *testing.T) {
	dir := t.TempDir()
	if _, err := recordReviewHistory(t.Context(), dir, &reviewapp.Review{Head: strings.Repeat("ab", 20), Findings: []reviewapp.Finding{}}); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(dir, "reviews", "*.json"))
	if err != nil || len(files) != 1 {
		t.Fatalf("files %v, %v", files, err)
	}
	id := strings.TrimSuffix(filepath.Base(files[0]), ".json")
	at, err := time.Parse("20060102T150405Z", id[:16])
	if err != nil {
		t.Fatal(err)
	}
	older := `{"contract":"da-yu/review-record","schema_version":2,"record":{"id":"` + id + `","recorded_at":"` + at.Format(time.RFC3339) + `","review":{"status":"refused","ci":"blocked","finished":false,` +
		`"failure":"Stopped at the cost cap after 1 of 3 units ($0.02 spent). Continue with yu review --codebase --max-cost 0.11 or more.","base":"","head":"` + strings.Repeat("ab", 20) + `","review_kind":"codebase",` +
		`"findings":[{"rank":1,"identity":"` + strings.Repeat("c", 64) + `","key":"F-000000000001","severity":"high","title":"Division by zero","claim":"It divides by zero.","path":"a.go","side":"head","start_line":1,"end_line":1,"blocking":true}],` +
		`"cost_micro_usd":20000,"cost_known":true,"codebase":{"path":".","units":3,"units_finished":1,"files":2,"planned_files":4}}}}` + "\n"
	if err := os.WriteFile(files[0], []byte(older), 0o600); err != nil {
		t.Fatal(err)
	}
	records := readReviewHistory(dir)
	if len(records) != 1 || !reflect.DeepEqual(records[0].Review.Codebase, &reviewapp.CodebaseScope{Path: ".", Units: 3, UnitsFinished: 1, Files: 2, PlannedFiles: 4}) || len(records[0].Review.Findings) != 1 || records[0].Review.Findings[0].Group != 0 {
		t.Fatalf("history %+v", records)
	}
}

// The record keeps what the repository's checks found, up to a bound, and
// what the units were sized with.
func TestACodebaseRecordKeepsTheChecksAndTheTokenRatios(t *testing.T) {
	r := codebaseTestReview(t, &codebaseTestRun{status: "no_candidates"}, nil)
	failing := codebaseCheckWire{Name: "go test", State: review.CheckRunRan}
	for i := range maxKeptCheckEntries + 5 {
		failing.Failing = append(failing.Failing, codebaseCheckFailureWire{Text: fmt.Sprintf("TestN%d", i), Units: []string{"u1"}})
	}
	r.RepositoryChecks, r.checksRun = []codebaseCheckWire{failing}, true
	r.tokenRatios = []tokenRatioRoute{{Zone: "remote", ModelID: "m", InputTokens: 3, InputBytes: 10}}
	codebaseTestFinish(r)
	scope := r.record().Codebase
	if checks := scope.RepositoryChecks; !scope.ChecksRun || checks == nil || !strings.Contains(checks.Summary, "105 failing") || len(checks.Entries) != maxKeptCheckEntries || checks.EntriesNotKept != 5 || checks.Failing != 105 || checks.Entries[0] != "go test: failing: TestN0 (in u1)" {
		t.Fatalf("checks %+v", checks)
	}
	failing.FailingOmitted = 2
	if checks := appRepositoryChecks([]codebaseCheckWire{failing, failing}); checks.Failing != 214 {
		t.Fatalf("%d failures, want those not listed counted too", checks.Failing)
	}
	if want := []reviewapp.TokenRatio{{Zone: "remote", ModelID: "m", InputTokens: 3, InputBytes: 10}}; !slices.Equal(scope.TokenRatios, want) {
		t.Fatalf("ratios %+v", scope.TokenRatios)
	}
}

// The record of a review that stopped at its cost cap says why in a
// sentence without a flag, and holds what
// continuing it and discussing its findings need.
func TestTheRecordOfAStoppedCodebaseReview(t *testing.T) {
	_, dir, _ := codebaseStoppedAfterOneUnit(t)
	records := readReviewHistory(dir)
	if len(records) != 1 {
		t.Fatalf("history %+v", records)
	}
	kept := records[0].Review
	if !strings.HasPrefix(kept.Failure, "Stopped at the cost cap after 1 of 3 units") || strings.Contains(kept.Failure, "--") || !strings.Contains(kept.Failure, " To continue, set a cost cap of $") || !strings.HasSuffix(kept.Failure, " or more.") || kept.FailureHint != "" {
		t.Fatalf("failure %q, hint %q", kept.Failure, kept.FailureHint)
	}
	scope := kept.Codebase
	if scope.Stop != codebaseStopCap || scope.UnitsLeftOut != 2 || scope.CapMicroUSD == nil || scope.ChecksRun || scope.RepositoryChecks != nil {
		t.Fatalf("scope %+v", scope)
	}
	if len(kept.Findings) != 1 || len(scope.ReviewedUnits) != 1 || scope.ReviewedUnits[0].ID != kept.Findings[0].Unit || !slices.ContainsFunc(scope.ReviewedUnits[0].Ranges, func(lines reviewapp.UnitRange) bool {
		return lines.Path == kept.Findings[0].Path && lines.StartLine <= 1 && lines.EndLine >= 1 && lines.Parts == 1
	}) {
		t.Fatalf("units %+v of %+v", scope.ReviewedUnits, kept.Findings)
	}
}

// A front end gets the unit started last, the units done and the spend with
// each run that starts or ends. The record keeps the unit limit asked for.
func TestServiceCodebaseReviewReportsItsUnits(t *testing.T) {
	checkout := codebaseUnitsCheckout(t)
	dir, _ := codebasePricedSetup(t, checkout)
	s := newCodebaseService(t, checkout, dir)
	request := s.request()
	request.MaxUnits = 50
	estimate := s.estimate(request)
	request.EstimateID, request.MaxCostMicroUSD = estimate.ID, estimate.Cost.CapMicroUSD
	events, result := waitRun(t, startServiceReview(t.Context(), s.checkout, request))
	if result.Review == nil || result.Review.Codebase.MaxUnits != 50 {
		t.Fatalf("result %+v", result)
	}
	var units []reviewapp.UnitProgress
	for _, event := range events {
		if (event.Kind == reviewapp.EventUnit) != (event.Unit != nil) {
			t.Fatalf("event %+v", event)
		}
		if event.Unit != nil {
			units = append(units, *event.Unit)
		}
	}
	if len(units) != 6 {
		t.Fatalf("units %+v", units)
	}
	first, last := units[0], units[5]
	if first.Unit != 1 || first.Units != 3 || first.UnitsDone != 0 || first.Module == "" || first.Path == "" || first.SpentMicroUSD != 0 {
		t.Fatalf("first %+v", first)
	}
	if last.Unit != 3 || last.UnitsDone != 3 || last.SpentMicroUSD != result.Review.CostMicroUSD || last.SpentMicroUSD == 0 || last.CapMicroUSD == nil || *last.CapMicroUSD != *estimate.Cost.CapMicroUSD {
		t.Fatalf("last %+v, review cost %d", last, result.Review.CostMicroUSD)
	}
	if !slices.IsSortedFunc(units, func(a, b reviewapp.UnitProgress) int { return cmp.Compare(a.UnitsDone, b.UnitsDone) }) {
		t.Fatalf("units %+v", units)
	}
}
