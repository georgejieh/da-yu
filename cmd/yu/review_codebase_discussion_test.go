package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/georgejieh/da-yu/internal/gateway"
	"github.com/georgejieh/da-yu/internal/reviewapp"
)

const codebaseDiscussionRequest = "target_finding_discussion:qwen3.5:397b"

// codebaseChecked is the checker request of unit that transport received, by
// field.
func codebaseChecked(t *testing.T, transport *remoteModelTransport, task, unit string) map[string]json.RawMessage {
	t.Helper()
	for _, raw := range transport.payloads {
		var payload codebasePayload
		var fields map[string]json.RawMessage
		if json.Unmarshal([]byte(raw), &payload) != nil || json.Unmarshal([]byte(raw), &fields) != nil {
			t.Fatal("a request is not JSON")
		}
		if payload.Task == task && payload.ReviewTarget != nil && payload.ReviewTarget.UnitID == unit {
			return fields
		}
	}
	t.Fatalf("no %s of %s in %v", task, unit, transport.requests)
	return nil
}

// discussesTheUnit runs a turn about each finding of record and checks that
// it sends the checker alone what the review's checker got of the finding's
// unit.
func discussesTheUnit(t *testing.T, checkout string, reviewed *remoteModelTransport, record reviewapp.Record) {
	t.Helper()
	for _, finding := range record.Review.Findings {
		transport := latestFixtureTransport(t)
		transport.otherFiles = true
		code, stdout, stderr := runDiscussCommand(t, checkout, "--finding", strconv.Itoa(finding.Rank), "Is this reachable?")
		if code != 0 || !strings.HasPrefix(stdout, remoteDiscussionAnswer) || !strings.Contains(stderr, "of review "+record.ID) || !slices.Equal(transport.requests, []string{codebaseDiscussionRequest}) {
			t.Fatalf("finding %d: exit=%d requests=%v\n%s\n%s", finding.Rank, code, transport.requests, stdout, stderr)
		}
		was := codebaseChecked(t, reviewed, "target_candidate_verification", finding.Unit)
		sent := codebaseChecked(t, transport, "target_finding_discussion", finding.Unit)
		for _, field := range []string{"review_target", "sources", "codebase", "stated_intent", "limits"} {
			if len(sent[field]) == 0 && field != "stated_intent" || !bytes.Equal(sent[field], was[field]) {
				t.Fatalf("finding %d: %s is\n%s\nwant\n%s", finding.Rank, field, sent[field], was[field])
			}
		}
		for _, field := range []string{"learnings", "codebase_summary", "check_runs", "target_check_runs"} {
			if sent[field] != nil {
				t.Fatalf("finding %d: the checker got %s", finding.Rank, field)
			}
		}
		var candidates []json.RawMessage
		if json.Unmarshal(sent["candidates"], &candidates) != nil || len(candidates) != 1 || !bytes.Contains(sent["discussion"], []byte(`"message":"Is this reachable?"`)) {
			t.Fatalf("finding %d: candidates %s, discussion %s", finding.Rank, sent["candidates"], sent["discussion"])
		}
	}
}

// A turn about a codebase finding sends the finding's whole unit as the
// review's checker got it, also after HEAD moved on and changed the files,
// and is kept beside the record.
func TestDiscussSendsTheUnitOfACodebaseFinding(t *testing.T) {
	checkout := codebaseUnitsCheckout(t)
	dir := latestChangeSetup(t, checkout)
	reviewed := latestFixtureTransport(t)
	reviewed.otherFiles = true
	if code, stdout, stderr := runReviewCommand(t, checkout, "--codebase", "--note", reviewNote, "--max-cost", "1"); code != 4 {
		t.Fatalf("review: exit=%d\n%s\n%s", code, stdout, stderr)
	}
	commitFiles(t, checkout, map[string]string{"a.go": "package p\n", "src/keep.go": "package src\n"})
	record := readReviewHistory(dir)[0]
	if len(record.Review.Findings) != 3 || record.Review.Head == checkoutGit(t, checkout, "rev-parse", "HEAD") {
		t.Fatalf("record %+v", record.Review)
	}
	discussesTheUnit(t, checkout, reviewed, record)
	if kept := readReviewHistory(dir)[0].Discussions; len(kept) != 3 || kept[0].Turns[0].Verdict != "stands" {
		t.Fatalf("discussions %+v", kept)
	}
}

// The units of a review of one folder, whose file is split into parts, are
// sent as they were also when the ratios learned since would give a unit
// less room.
func TestDiscussSendsThePartOfASplitFile(t *testing.T) {
	checkout := latestChangeCheckout(t)
	var big strings.Builder
	big.WriteString("package big\n")
	for i := 0; big.Len() < 100<<10; i++ {
		fmt.Fprintf(&big, "\nfunc F%04d(x int) int {\n\treturn x*%d + 1 // %s\n}\n", i, i, strings.Repeat("y", 40))
	}
	commitFiles(t, checkout, map[string]string{"big/big.go": big.String()})
	dir := latestChangeSetup(t, checkout)
	reviewed := latestFixtureTransport(t)
	reviewed.otherFiles = true
	if code, stdout, stderr := runReviewCommand(t, checkout, "--codebase", "--path", "big", "--max-cost", "5"); code != 4 {
		t.Fatalf("review: exit=%d\n%s\n%s", code, stdout, stderr)
	}
	record := readReviewHistory(dir)[0]
	if record.Review.Codebase.Path != "big" || !slices.ContainsFunc(record.Review.Codebase.ReviewedUnits, func(unit reviewapp.ReviewedUnit) bool { return unit.Ranges[0].Part == 2 }) {
		t.Fatalf("scope %+v", record.Review.Codebase)
	}
	path := tokenRatiosPath(filepath.Join(dir, "routes.json"))
	learned := tokenRatioRoutes(loadTokenRatios(path))
	if len(learned) == 0 {
		t.Fatal("the review learned no ratio")
	}
	for index := range learned {
		learned[index].InputBytes, learned[index].InputTokens = 100_000, 100_000
	}
	tokens := gateway.NewTokenEstimator()
	restoreTokenRatios(tokens, learned)
	saveTokenRatios(t.Context(), path, tokens)
	discussesTheUnit(t, checkout, reviewed, record)
}

// codebaseDiscussion reviews codebaseUnitsCheckout and returns the record
// with the finding of src/keep.go alone.
func codebaseDiscussion(t *testing.T) (checkout, dir string, transport *remoteModelTransport, record reviewapp.Record) {
	t.Helper()
	checkout = codebaseUnitsCheckout(t)
	dir = latestChangeSetup(t, checkout)
	transport = latestFixtureTransport(t)
	transport.otherFiles = true
	runReviewCommand(t, checkout, "--codebase", "--max-cost", "1")
	record = readReviewHistory(dir)[0]
	record.Review.Findings = slices.DeleteFunc(record.Review.Findings, func(finding reviewapp.Finding) bool { return finding.Path != "src/keep.go" })
	record.Review.Codebase.ReviewedUnits = unitsWithFindings(record.Review.Codebase.ReviewedUnits, record.Review.Findings)
	if len(record.Review.Findings) != 1 || len(record.Review.Codebase.ReviewedUnits) != 1 || len(record.Review.Codebase.ReviewedUnits[0].Ranges) != 1 {
		t.Fatalf("record %+v", record.Review)
	}
	return checkout, dir, transport, record
}

// The checker of a turn is never the model that found the codebase finding.
func TestDiscussACodebaseFindingWithAnotherModel(t *testing.T) {
	checkout, dir, transport, record := codebaseDiscussion(t)
	sent := len(transport.requests)
	finder := &record.Review.Findings[0].Finders[0]
	finder.Model, finder.Record = "qwen3.5:397b", strings.Repeat("ab", 32)
	finder.Adapter, finder.Connection = checkerRoute(t, dir)
	rewriteRecord(t, dir, record)
	if result := discussNow(t, checkout, record); result.Code != 3 || !strings.Contains(result.Problem, "not independent of the model that proposed the finding") || len(transport.requests) != sent {
		t.Fatalf("result %+v, requests %v", result, transport.requests[sent:])
	}
}

// A record is a file on disk: a turn is refused, and nothing is sent, when
// its unit, its commit or the finding's place in the unit is not what the
// repository holds.
func TestDiscussRefusesAnAlteredCodebaseRecord(t *testing.T) {
	checkout, dir, transport, record := codebaseDiscussion(t)
	checkoutGit(t, checkout, "tag", "-a", "-m", "tag", "v1")
	tag := checkoutGit(t, checkout, "rev-parse", "v1")
	encoded, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	sent := len(transport.requests)
	const noUnit, notRebuilt, noCommit, noObject = "does not record the code that was reviewed with this finding", "cannot rebuild the code of this finding", "cannot be read in this checkout", "this checkout does not hold commit abababababab, which review "
	for name, test := range map[string]struct {
		alter func(review *reviewapp.Review, finding *reviewapp.Finding, lines *reviewapp.UnitRange)
		want  string
	}{
		"no units": {func(review *reviewapp.Review, _ *reviewapp.Finding, _ *reviewapp.UnitRange) {
			review.Codebase.ReviewedUnits = nil
		}, noUnit},
		"no scope":     {func(review *reviewapp.Review, _ *reviewapp.Finding, _ *reviewapp.UnitRange) { review.Codebase = nil }, noUnit},
		"another unit": {func(_ *reviewapp.Review, finding *reviewapp.Finding, _ *reviewapp.UnitRange) { finding.Unit = "u9" }, noUnit},
		"lines not in the unit": {func(_ *reviewapp.Review, finding *reviewapp.Finding, _ *reviewapp.UnitRange) {
			finding.StartLine, finding.EndLine = 40, 40
		}, noUnit},
		"file not in the unit": {func(_ *reviewapp.Review, finding *reviewapp.Finding, _ *reviewapp.UnitRange) { finding.Path = "a.go" }, noUnit},
		"a removed line":       {func(_ *reviewapp.Review, finding *reviewapp.Finding, _ *reviewapp.UnitRange) { finding.Side = "base" }, noUnit},
		"part over parts":      {func(_ *reviewapp.Review, _ *reviewapp.Finding, lines *reviewapp.UnitRange) { lines.Part = 2 }, noUnit},
		"path out of the tree": {func(_ *reviewapp.Review, finding *reviewapp.Finding, lines *reviewapp.UnitRange) {
			finding.Path, lines.Path = "../keep.go", "../keep.go"
		}, noUnit},
		"HEAD for a commit": {func(review *reviewapp.Review, _ *reviewapp.Finding, _ *reviewapp.UnitRange) { review.Head = "HEAD" }, noUnit},
		"unknown commit": {func(review *reviewapp.Review, _ *reviewapp.Finding, _ *reviewapp.UnitRange) {
			review.Head = strings.Repeat("ab", 20)
		}, noObject},
		"a tag for a commit":  {func(review *reviewapp.Review, _ *reviewapp.Finding, _ *reviewapp.UnitRange) { review.Head = tag }, noCommit},
		"range past the file": {func(_ *reviewapp.Review, _ *reviewapp.Finding, lines *reviewapp.UnitRange) { lines.EndLine = 4000 }, notRebuilt},
		"unknown path": {func(_ *reviewapp.Review, finding *reviewapp.Finding, lines *reviewapp.UnitRange) {
			finding.Path, lines.Path = "src/gone.go", "src/gone.go"
		}, notRebuilt},
	} {
		var altered reviewapp.Record
		if err := json.Unmarshal(encoded, &altered); err != nil {
			t.Fatal(err)
		}
		test.alter(&altered.Review, &altered.Review.Findings[0], &altered.Review.Codebase.ReviewedUnits[0].Ranges[0])
		rewriteRecord(t, dir, altered)
		if result := discussNow(t, checkout, altered); result.Code != 3 || !strings.Contains(result.Problem, test.want) || !strings.Contains(result.Problem, "Nothing was sent.") || len(transport.requests) != sent {
			t.Errorf("%s: %+v, requests %v", name, result, transport.requests[sent:])
		} else if (test.want == noUnit || test.want == notRebuilt) && result.Hint != "yu review --codebase" {
			t.Errorf("%s: hint %q", name, result.Hint)
		}
	}
	rewriteRecord(t, dir, record)
	if result := discussNow(t, checkout, record); result.Code != 0 || len(transport.requests) != sent+1 {
		t.Fatalf("the record as it was: %+v", result)
	}
}

// Reviewing again names the folder the review was of.
func TestReviewAgainCommandOfACodebaseReview(t *testing.T) {
	for path, want := range map[string]string{".": "yu review --codebase", "my src": `yu review --codebase --path "my src"`} {
		if got := reviewAgainCommand(reviewapp.Review{Kind: reviewKindCodebase, Codebase: &reviewapp.CodebaseScope{Path: path}}); got != want {
			t.Fatalf("%s: %s", path, got)
		}
	}
}
