package localreview

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/georgejieh/da-yu/audit"
	"github.com/georgejieh/da-yu/internal/review"
)

// A codebase summary is one request on the finder's route of a codebase
// session: the checker is never asked, and the result carries the checked
// summary, the route, and the request's tokens and spend. A scope is used
// once.
func TestSummarizeCodebaseSendsOneRequestOnTheFinderRoute(t *testing.T) {
	f := newRmModelFixture(t, rmModelFixtureOptions{})
	o := rmOptions(t, f, rmNewClock())
	o.IndexContext = nil
	s, err := NewTargetSession(o, review.ContextSpecialist{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rmClose(t, s) })
	scope, err := audit.NewReviewScope(o.TenantID, o.RepositoryID, "codebase-summary")
	if err != nil {
		t.Fatal(err)
	}
	request, err := review.NewCodebaseSummaryRequest(scope.Identity(), review.CodebaseSummaryInput{
		Scope:       review.CodebaseSummaryWhole,
		Facts:       review.CodebaseSummaryFacts{Commit: f.head, Complete: true, Modules: []review.CodebaseModule{{Root: ".", Languages: []string{"go"}, Files: 2}}},
		EntryPoints: []review.CodebaseSummaryExcerpt{{Path: "a.go", StartLine: 1, EndLine: 2, Text: "package p\nfunc Changed(x int) int { return 10 / x }\n"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	lines := func(path string) (int, bool) { return 3, path == "a.go" }
	result, err := s.SummarizeCodebase(context.Background(), scope, request, lines)
	if err != nil {
		t.Fatal(err)
	}
	generationCalls, captures := f.generation.snapshot()
	verificationCalls, _ := f.verification.snapshot()
	if generationCalls != 1 || verificationCalls != 0 || len(captures) != 1 || captures[0].Packet.Task != "codebase_summary" || captures[0].Packet.Scope != scope.Identity() {
		t.Fatalf("finder calls=%d checker calls=%d captures=%+v", generationCalls, verificationCalls, captures)
	}
	statements := result.Summary.Sections[0].Statements
	want := []review.CodebaseSummaryCitation{{Kind: review.SummaryCiteModule, Label: "."}, {Kind: review.SummaryCiteFile, Path: "a.go", StartLine: 1, EndLine: 2}}
	if len(statements) != 1 || statements[0].Text != "Package p divides by its argument." || !reflect.DeepEqual(statements[0].Cites, want) || result.Summary.DroppedStatements != 0 || result.Summary.SecretStatements != 0 {
		t.Fatalf("summary=%+v", result.Summary)
	}
	if result.Route.RecordIdentity != f.generationRoute || result.Route.Route.AdapterID() != "adapter-a" {
		t.Fatalf("route=%+v", result.Route)
	}
	if !result.Tokens.Known || result.Tokens.RouteAttempts != 1 || *result.Tokens.InputTokens != 100 || *result.Tokens.OutputTokens != 100 {
		t.Fatalf("tokens=%+v", result.Tokens)
	}
	if result.Spend.RequestsSent != 1 {
		t.Fatalf("spend=%+v", result.Spend)
	}
	if _, err := s.SummarizeCodebase(context.Background(), scope, request, lines); !errors.Is(err, ErrSummaryUnavailable) {
		t.Fatalf("a scope was used twice: %v", err)
	}
	if calls, _ := f.generation.snapshot(); calls != 1 {
		t.Fatalf("finder calls=%d", calls)
	}
}

// A session that is not a codebase session has no summary writer.
func TestSummarizeCodebaseNeedsACodebaseSession(t *testing.T) {
	f := newRmModelFixture(t, rmModelFixtureOptions{})
	o := rmOptions(t, f, rmNewClock())
	s, err := NewSession(o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rmClose(t, s) })
	scope, err := audit.NewReviewScope(o.TenantID, o.RepositoryID, "codebase-summary")
	if err != nil {
		t.Fatal(err)
	}
	request, err := review.NewCodebaseSummaryRequest(scope.Identity(), review.CodebaseSummaryInput{
		Scope: review.CodebaseSummaryWhole,
		Facts: review.CodebaseSummaryFacts{Commit: f.head, Complete: true, Modules: []review.CodebaseModule{{Root: ".", Languages: []string{"go"}, Files: 2}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SummarizeCodebase(context.Background(), scope, request, func(string) (int, bool) { return 0, false }); !errors.Is(err, ErrSummaryUnavailable) {
		t.Fatalf("err=%v", err)
	}
	if calls, _ := f.generation.snapshot(); calls != 0 {
		t.Fatalf("finder calls=%d", calls)
	}
}
