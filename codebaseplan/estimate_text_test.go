package codebaseplan

import (
	"strings"
	"testing"

	"github.com/georgejieh/da-yu/handlers/target"
	"github.com/georgejieh/da-yu/internal/evidence"
	"github.com/georgejieh/da-yu/spending"
)

func TestEstimateLinesSayWhatThePlanCoversAndLeavesOut(t *testing.T) {
	head, err := evidence.NewRevisionIdentity(evidence.RevisionKindGitCommit, evidence.RevisionAlgorithmSHA1, testCommit)
	if err != nil {
		t.Fatal(err)
	}
	plan := Plan{Head: head, Path: "src\x1b", Units: []Unit{
		{ID: "u1", Config: true, Ranges: []Range{{Range: target.Range{Path: ".github/workflows/ci.yml"}}}},
		{ID: "u2", Ranges: []Range{{Range: target.Range{Path: "src/a.go", Part: 1, Parts: 2}}, {Range: target.Range{Path: "src/a.go", Part: 2, Parts: 2}}}},
		{ID: "u3", Ranges: []Range{{Range: target.Range{Path: "src/b.go"}}}},
	}, LeftOut: []LeftOut{{Reason: ReasonUnitCap, Files: 2}, {Reason: ReasonTest, Files: 3}}}
	var e spending.Estimate
	e.Add(spending.RequestCost{Free: true}, false)
	lines := EstimateLines(plan, spending.EstimateView{Members: "general review", Estimate: e, Cap: spending.CapFor(e, 0, false), CapFlag: "--max-cost"})
	want := []string{
		"src? at " + testCommit[:12] + ": 2 source files in 3 units, plus repository configuration.",
		"Members: general review; 1 model request.",
		"Left out: 3 test files (context only), 2 past the unit limit (--max-units).",
	}
	if lines[0] != want[0] || lines[1] != want[1] || lines[len(lines)-1] != want[2] {
		t.Fatalf("lines:\n%s", strings.Join(lines, "\n"))
	}
	plan.Path, plan.LeftOut = ".", nil
	if lines := EstimateLines(plan, spending.EstimateView{Members: "general review", Estimate: e, Cap: spending.CapFor(e, 0, false)}); !strings.HasPrefix(lines[0], "Whole codebase at ") || strings.HasPrefix(lines[len(lines)-1], "Left out") {
		t.Fatalf("lines:\n%s", strings.Join(lines, "\n"))
	}
}
