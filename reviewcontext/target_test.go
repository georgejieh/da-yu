package reviewcontext

import (
	"testing"

	"github.com/georgejieh/da-yu/internal/review"
	"github.com/georgejieh/da-yu/repoarch"
)

// The target's module is numbered as the codebase object numbers the modules
// it lists, and a module or package the object cannot name is left unset.
func TestTargetFactsNameOnlyWhatTheCodebaseObjectLists(t *testing.T) {
	head := repoarch.Map{Modules: []repoarch.Module{
		{Root: "a", Languages: []string{"cobol"}},
		{Root: "b", Languages: []string{"go"}, Level: 1, Packages: []repoarch.Package{{Path: "b/p"}, {Path: "b/q "}}},
	}}
	file := func(path string) []review.ReviewTargetFile {
		return []review.ReviewTargetFile{{Path: path, StartLine: 1, EndLine: 2, Part: 1, Parts: 1}}
	}
	if review.ListedCodebaseModule("a", []string{"cobol"}) {
		t.Fatal("the fixture's first module is listed")
	}
	facts := TargetFacts(head, file("b/p/x.go"))
	if facts.Module == nil || facts.Module.Index != 0 || facts.Module.Root != "b" || facts.Module.Level != 1 || facts.Package != "b/p" {
		t.Fatalf("module=%+v package=%q", facts.Module, facts.Package)
	}
	if facts := TargetFacts(head, file("a/x.go")); facts.Module != nil || facts.Package != "" {
		t.Fatalf("an unlisted module was named: %+v %q", facts.Module, facts.Package)
	}
	if facts := TargetFacts(head, file("b/q /x.go")); facts.Module == nil || facts.Package != "" {
		t.Fatalf("a package that cannot be named was set: %+v %q", facts.Module, facts.Package)
	}
}
