package repoarch

import (
	"math"
	"testing"
)

// Rank flows to imported modules: in a chain cmd -> app -> lib, lib ranks
// highest and cmd lowest, and a module no one imports ranks as cmd does.
func TestRankModulesFollowsImports(t *testing.T) {
	m := Map{Modules: []Module{{Root: "app"}, {Root: "cmd"}, {Root: "lib"}, {Root: "tool"}},
		Edges: []Edge{{From: "cmd", To: "app", Imports: 2}, {From: "app", To: "lib", Imports: 1}, {From: "lib", To: "lib", Imports: 3}, {From: "app", To: "gone", Imports: 1}}}
	ranks := RankModules(m)
	sum := 0.0
	for _, r := range ranks {
		sum += r
	}
	if len(ranks) != 4 || math.Abs(sum-1) > 1e-9 || !(ranks[2] > ranks[0] && ranks[0] > ranks[1]) || math.Abs(ranks[1]-ranks[3]) > 1e-12 {
		t.Fatalf("ranks %v", ranks)
	}
	if got := RankModules(Map{}); len(got) != 0 {
		t.Fatalf("an empty map ranks %v", got)
	}
	packages := RankPackages(Module{Packages: []Package{{Path: "a"}, {Path: "b"}}, Edges: []Edge{{From: "a", To: "b", Imports: 1}}})
	if len(packages) != 2 || !(packages[1] > packages[0]) {
		t.Fatalf("package ranks %v", packages)
	}
}
