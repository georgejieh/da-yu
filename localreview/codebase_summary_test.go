package localreview

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/georgejieh/da-yu/audit"
	modelhandler "github.com/georgejieh/da-yu/handlers/model"
	"github.com/georgejieh/da-yu/internal/provider"
	"github.com/georgejieh/da-yu/internal/review"
	"github.com/georgejieh/da-yu/internal/testsupport"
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
	files := summaryHeadFiles{"a.go": "package p\nfunc Changed(x int) int { return 10 / x }\n"}
	result, err := s.SummarizeCodebase(context.Background(), scope, request, lines, files)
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
	if _, err := s.SummarizeCodebase(context.Background(), scope, request, lines, nil); !errors.Is(err, ErrSummaryUnavailable) {
		t.Fatalf("a scope was used twice: %v", err)
	}
	if calls, _ := f.generation.snapshot(); calls != 1 {
		t.Fatalf("finder calls=%d", calls)
	}
}

// summaryTestSanitizer is the file-checking sanitizer with its answer scan
// and its request scan replaced when set.
type summaryTestSanitizer struct {
	testsupport.FileCheckingGenerationSanitizer
	answers review.AnswerSecretScanner
	refused error
}

func (s summaryTestSanitizer) AnswerSecretScanner() review.AnswerSecretScanner { return s.answers }

func (s summaryTestSanitizer) SanitizeGeneration(ctx context.Context, raw provider.Request, scopeIdentity string, files review.SanitizationFiles) (review.SanitizedModelRequest, review.SanitizedEgressReceipt, error) {
	if s.refused != nil {
		return review.SanitizedModelRequest{}, review.SanitizedEgressReceipt{}, s.refused
	}
	return s.FileCheckingGenerationSanitizer.SanitizeGeneration(ctx, raw, scopeIdentity, files)
}

// summaryAnswerScan flags every answer text, or fails.
type summaryAnswerScan struct{ err error }

func (scan summaryAnswerScan) FindSecrets(_ context.Context, texts []string) ([]bool, error) {
	found := make([]bool, len(texts))
	for i := range found {
		found[i] = true
	}
	return found, scan.err
}

// The answer of a summary request is scanned before it is returned, and a
// request the sanitizer refuses is not sent.
func TestSummarizeCodebaseScansItsRequestAndItsAnswer(t *testing.T) {
	scanFailed, refused := errors.New("scan failed"), errors.New("refused")
	for name, test := range map[string]struct {
		sanitizer summaryTestSanitizer
		want      error
		sent      int
		secrets   int
	}{
		"a secret in the answer":    {sanitizer: summaryTestSanitizer{answers: summaryAnswerScan{}}, sent: 1, secrets: 1},
		"an answer scan that fails": {sanitizer: summaryTestSanitizer{answers: summaryAnswerScan{err: scanFailed}}, want: modelhandler.ErrCodebaseSummaryAnswerUnchecked, sent: 1},
		"a refused request":         {sanitizer: summaryTestSanitizer{answers: testsupport.CleanAnswerScanner{}, refused: refused}, want: modelhandler.ErrCodebaseSummaryRefused},
	} {
		t.Run(name, func(t *testing.T) {
			f := newRmModelFixture(t, rmModelFixtureOptions{})
			o := rmOptions(t, f, rmNewClock())
			o.IndexContext, o.GenerationSanitizer = nil, test.sanitizer
			s, err := NewTargetSession(o, review.ContextSpecialist{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { rmClose(t, s) })
			scope, err := audit.NewReviewScope(o.TenantID, o.RepositoryID, "codebase-summary")
			if err != nil {
				t.Fatal(err)
			}
			source := "package p\nfunc Changed(x int) int { return 10 / x }\n"
			request, err := review.NewCodebaseSummaryRequest(scope.Identity(), review.CodebaseSummaryInput{
				Scope:       review.CodebaseSummaryWhole,
				Facts:       review.CodebaseSummaryFacts{Commit: f.head, Complete: true, Modules: []review.CodebaseModule{{Root: ".", Languages: []string{"go"}, Files: 2}}},
				EntryPoints: []review.CodebaseSummaryExcerpt{{Path: "a.go", StartLine: 1, EndLine: 2, Text: source}},
			})
			if err != nil {
				t.Fatal(err)
			}
			result, err := s.SummarizeCodebase(context.Background(), scope, request, func(path string) (int, bool) { return 3, path == "a.go" }, summaryHeadFiles{"a.go": source})
			if !errors.Is(err, test.want) || test.want == nil && err != nil {
				t.Fatalf("error = %v, want %v", err, test.want)
			}
			if calls, _ := f.generation.snapshot(); calls != test.sent {
				t.Fatalf("finder calls = %d, want %d", calls, test.sent)
			}
			kept := 0
			for _, section := range result.Summary.Sections {
				kept += len(section.Statements)
			}
			if kept != 0 || result.Summary.SecretStatements != test.secrets {
				t.Fatalf("summary = %+v", result.Summary)
			}
		})
	}
}

// summaryHeadFiles holds the head files a summary request sends text from.
type summaryHeadFiles map[string]string

func (files summaryHeadFiles) File(_ context.Context, side review.LineSide, path string) ([]byte, error) {
	content, found := files[path]
	if side != review.LineSideHead || !found {
		return nil, errors.New("no such file")
	}
	return []byte(content), nil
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
	if _, err := s.SummarizeCodebase(context.Background(), scope, request, func(string) (int, bool) { return 0, false }, nil); !errors.Is(err, ErrSummaryUnavailable) {
		t.Fatalf("err=%v", err)
	}
	if calls, _ := f.generation.snapshot(); calls != 0 {
		t.Fatalf("finder calls=%d", calls)
	}
}
