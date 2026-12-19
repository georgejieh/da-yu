package reviewcontext

import (
	"reflect"
	"strings"
	"testing"

	"github.com/georgejieh/da-yu/internal/review"
	"github.com/georgejieh/da-yu/repoarch"
	"github.com/georgejieh/da-yu/repoprofile"
	"github.com/georgejieh/da-yu/syntaxanalysis"
)

// The summary facts number modules and owners as the codebase facts do,
// name a module the map does not list -1, and place each convention at its
// first example; a summary request accepts them as they are.
func TestSummaryFactsComeFromTheMapAndConventions(t *testing.T) {
	text := syntaxanalysis.NewText
	m := repoarch.Map{
		Commit: strings.Repeat("c", 40), Complete: true, FeaturesIncomplete: []string{repoarch.ReasonPublicAPI}, Rules: []string{"go_internal"},
		Modules: []repoarch.Module{
			{Root: "app", Languages: []string{"go"}, Files: 3, Level: 1, Owners: []syntaxanalysis.Text{text("@web")}},
			{Root: "lib", Languages: []string{"go"}, Files: 2},
		},
		Edges:    []repoarch.Edge{{From: "app", To: "lib", Imports: 2}},
		Owners:   repoarch.Owners{Rules: []repoarch.OwnerRule{{Line: 1, Pattern: text("*"), Owners: []syntaxanalysis.Text{text("@web"), text("@core")}}}},
		Breaches: []repoarch.Breach{{Rule: "go_internal", At: repoarch.Location{Path: "app/main.go", Line: 4}, From: "app", To: "lib", Package: "example.com/lib/internal/x"}},
		Areas:    []repoarch.Area{{Kind: repoarch.AreaVendored, Path: "vendor", Files: 9}},
		Features: []repoarch.Feature{{Kind: "cli_command", Framework: "cobra", Name: text("serve"), At: repoarch.Location{Path: "app/cmd.go", Line: 8}, Module: "tools"}},
		PublicAPI: []repoarch.APISymbol{{Name: text("Parse"), Kind: syntaxanalysis.KindFunction, At: repoarch.Location{Path: "lib/parse.go", Line: 5}, Module: "lib",
			Declared: repoarch.DeclaredGoPackage, Users: 1}},
	}
	c := repoprofile.Conventions{
		Naming:    []repoprofile.Naming{{Language: "go", Kind: "function", Style: "camelCase", Count: 9, Of: 10, Examples: []repoprofile.Location{{Path: "lib/parse.go", Line: 5}}}},
		Libraries: []repoprofile.Use{{Language: "go", Purpose: repoprofile.PurposeLogging, Name: "log/slog", Count: 4}},
	}
	facts := SummaryFacts(m, c)
	if facts.Complete || !reflect.DeepEqual(facts.Incomplete, []string{repoarch.ReasonPublicAPI}) || !reflect.DeepEqual(facts.Owners, []string{"@core", "@web"}) ||
		!reflect.DeepEqual(facts.Modules[0].Owners, []int{1}) || facts.Edges[0] != (review.CodebaseEdge{From: 0, To: 1, Imports: 2}) {
		t.Fatalf("facts=%+v", facts)
	}
	if facts.Breaches[0] != (review.CodebaseSummaryBreach{Rule: "go_internal", Path: "app/main.go", Line: 4, Import: "example.com/lib/internal/x", From: 0, To: 1}) ||
		facts.Features[0].Module != -1 || facts.Features[0].Name != "serve" || facts.PublicAPI[0].Module != 1 || facts.PublicAPI[0].Kind != "function" {
		t.Fatalf("facts=%+v", facts)
	}
	want := []review.CodebaseSummaryConvention{
		{Kind: "naming", Language: "go", Subject: "function", Value: "camelCase", Count: 9, Of: 10, Path: "lib/parse.go", Line: 5},
		{Kind: "library", Language: "go", Subject: "logging", Value: "log/slog", Count: 4},
	}
	if !reflect.DeepEqual(facts.Conventions, want) {
		t.Fatalf("conventions=%+v", facts.Conventions)
	}
	request, err := review.NewCodebaseSummaryRequest(strings.Repeat("5", 64), review.CodebaseSummaryInput{Scope: review.CodebaseSummaryWhole, Facts: facts})
	if err != nil {
		t.Fatal(err)
	}
	if got := request.NotListed(); got != (review.CodebaseSummaryCounts{}) {
		t.Fatalf("not listed=%+v", got)
	}
}

// A review lists the conventions of the languages of the files it reviews,
// TSX counting as TypeScript, as the summary facts give them.
func TestReviewConventionsKeepTheLanguagesUnderReview(t *testing.T) {
	c := repoprofile.Conventions{
		Naming: []repoprofile.Naming{
			{Language: "go", Kind: "function", Style: "camel_case", Count: 9, Of: 10, Examples: []repoprofile.Location{{Path: "a.go", Line: 3}}},
			{Language: "python", Kind: "function", Style: "snake_case", Count: 4, Of: 4},
		},
		Libraries: []repoprofile.Use{{Language: "typescript", Purpose: repoprofile.PurposeTesting, Name: "vitest", Count: 2}},
	}
	languages := func(conventions []review.CodebaseSummaryConvention) []string {
		var out []string
		for _, convention := range conventions {
			out = append(out, convention.Kind+":"+convention.Language)
		}
		return out
	}
	if got := languages(ReviewConventions(c, []string{"a.go", "docs/readme.md", ""})); !reflect.DeepEqual(got, []string{"naming:go"}) {
		t.Fatalf("Go files: %v", got)
	}
	if got := languages(ReviewConventions(c, []string{"web/app.tsx", "tool.py"})); !reflect.DeepEqual(got, []string{"naming:python", "library:typescript"}) {
		t.Fatalf("TSX and Python files: %v", got)
	}
	if got := ReviewConventions(c, []string{"a.go"}); got[0].Path != "a.go" || got[0].Line != 3 || got[0].Count != 9 || got[0].Of != 10 {
		t.Fatalf("convention %+v", got[0])
	}
	if got := ReviewConventions(c, []string{"notes.txt"}); len(got) != 0 {
		t.Fatalf("no language: %v", got)
	}
}
