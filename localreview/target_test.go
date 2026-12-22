package localreview

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/georgejieh/da-yu/audit"
	targethandler "github.com/georgejieh/da-yu/handlers/target"
	"github.com/georgejieh/da-yu/internal/review"
)

// A codebase review that stops before or after its run is prepared still
// says it is one, in JSON, text and Markdown.
func TestUnstartedCodebaseResultsAreMarked(t *testing.T) {
	f := newRmModelFixture(t, rmModelFixtureOptions{})
	o := rmOptions(t, f, rmNewClock())
	o.IndexContext = nil
	s, err := NewTargetSession(o, review.ContextSpecialist{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rmClose(t, s) })
	_, head := rmRevisions(t, f)
	unit, err := targethandler.NewUnit(head, "u1", []targethandler.Range{{Path: "a.go", StartLine: 1, EndLine: 1, Part: 1, Parts: 1}})
	if err != nil {
		t.Fatal(err)
	}
	scope, err := audit.NewReviewScope(o.TenantID, o.RepositoryID, "codebase-unstarted")
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := s.PrepareTarget(context.Background(), scope, rmHash([]byte("codebase-unstarted")), unit)
	if err != nil {
		t.Fatal(err)
	}
	before, err := NewUnstartedResult("refused")
	if err != nil {
		t.Fatal(err)
	}
	for name, result := range map[string]Result{"prepared": s.unstarted(prepared, "refused"), "not prepared": WithReviewTarget(before, unit)} {
		encoded, err := EncodeResult(result)
		if err != nil {
			t.Fatal(err)
		}
		var text, markdown bytes.Buffer
		if err := RenderResult(&text, result); err != nil {
			t.Fatal(err)
		}
		if err := RenderResultMarkdown(&markdown, result, RenderOptions{}); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(encoded), `"review_target":{"unit_id":"u1","finding_origin":"existing"`) || !strings.Contains(string(encoded), `"head_revision_identity":"`+head.Identity()+`"`) ||
			!strings.Contains(text.String(), "codebase review: 1 file range reviewed as existing code") || !strings.Contains(markdown.String(), "Codebase review: 1 file range reviewed as existing code") {
			t.Fatalf("%s:\n%s\n%s\n%s", name, encoded, text.String(), markdown.String())
		}
	}
}
