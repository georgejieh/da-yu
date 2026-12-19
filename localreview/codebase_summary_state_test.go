package localreview

import (
	"bytes"
	"strings"
	"testing"
)

// A result says in one line what the review did with the kept codebase
// summary, and nothing when none is kept; JSON carries the object.
func TestCodebaseSummarySaysWhatTheReviewDidWithIt(t *testing.T) {
	commit := strings.Repeat("3f", 20)
	files := 41
	for _, test := range []struct {
		summary *CodebaseSummary
		want    string
	}{
		{&CodebaseSummary{State: CodebaseSummarySent, Commit: commit, FilesChangedSince: &files, Model: "gemma4:31b"}, "Codebase summary: written for 3f3f3f3f3f3f by gemma4:31b, 41 files changed since."},
		{&CodebaseSummary{State: CodebaseSummaryLeftOut, Commit: commit, Model: "gemma4:31b", Reason: CodebaseSummaryModulesChanged}, "Codebase summary left out: the modules changed since 3f3f3f3f3f3f. Run yu codebase summary to write a new one."},
		{&CodebaseSummary{State: CodebaseSummaryLeftOut, Commit: commit, Model: "gemma4:31b", Reason: CodebaseSummarySteeringChanged}, "Codebase summary left out: .da-yu/codebase.md or .da-yu/ignore changed since 3f3f3f3f3f3f. Run yu codebase summary to write a new one."},
		{&CodebaseSummary{State: CodebaseSummaryLeftOut, Commit: commit, FilesChangedSince: &files, Model: "gemma4:31b", Reason: CodebaseSummaryNoRoom}, "Codebase summary left out: the finder's context had no room left for it."},
		{&CodebaseSummary{State: CodebaseSummaryLeftOut, Commit: commit, Model: "gemma4:31b", Reason: CodebaseSummaryNotCountedInTime}, "Codebase summary left out: the files changed since 3f3f3f3f3f3f could not be counted in time."},
		{&CodebaseSummary{State: CodebaseSummaryNone}, ""},
	} {
		if !test.summary.valid() || CodebaseSummarySentence(test.summary) != test.want {
			t.Fatalf("%+v: valid=%v %q", *test.summary, test.summary.valid(), CodebaseSummarySentence(test.summary))
		}
		result := emptyResult("refused")
		result.wire.CodebaseSummary, result.sealedJSON, result.sealedText = test.summary.clone(), nil, nil
		var text bytes.Buffer
		if err := RenderResultWithOptions(&text, result, RenderOptions{}); err != nil || strings.Contains(text.String(), "Codebase summary") != (test.want != "") ||
			test.want != "" && !strings.Contains(text.String(), test.want+"\n") {
			t.Fatalf("text: %v\n%s", err, text.String())
		}
	}
	for _, invalid := range []*CodebaseSummary{
		{},
		{State: "maybe"},
		{State: CodebaseSummaryNone, Commit: commit},
		{State: CodebaseSummarySent, Commit: commit, Model: "m"},
		{State: CodebaseSummarySent, Commit: "HEAD", FilesChangedSince: &files, Model: "m"},
		{State: CodebaseSummaryLeftOut, Commit: commit, Model: "m", Reason: "guess"},
		{State: CodebaseSummaryLeftOut, Commit: commit, Model: "m\x1b[2J", Reason: CodebaseSummaryModulesChanged},
	} {
		if invalid.valid() {
			t.Fatalf("%+v is valid", *invalid)
		}
	}
	encoded, err := EncodeResult(WithCodebaseSummary(emptyResult("refused"), &CodebaseSummary{State: CodebaseSummaryNone}))
	if err != nil || !bytes.Contains(encoded, []byte(`"codebase_summary":{"state":"none"}`)) {
		t.Fatalf("JSON: %v %s", err, encoded)
	}
	if encoded, err := EncodeResult(emptyResult("refused")); err != nil || bytes.Contains(encoded, []byte("codebase_summary")) {
		t.Fatalf("a result without it: %v %s", err, encoded)
	}
}

// A summary the selection could send is reported as sent only by a result
// whose finder context carried it: a result with no finder context reports
// nothing, and the runs of a review that did not send it report it left out
// with no_room.
func TestCodebaseSummarySentOnlyWhenAContextCarriedIt(t *testing.T) {
	commit := strings.Repeat("ab", 20)
	files := 2
	selection := &CodebaseSummary{State: CodebaseSummarySent, Commit: commit, FilesChangedSince: &files, Model: "m"}
	if result := WithCodebaseSummary(emptyResult("refused"), selection); result.wire.CodebaseSummary != nil {
		t.Fatal("a result without a finder context reports the summary")
	}
	if got := CombineCodebaseSummary(selection, []*CodebaseSummary{nil, nil}); got.State != CodebaseSummaryLeftOut || got.Reason != CodebaseSummaryNoRoom || *got.FilesChangedSince != 2 {
		t.Fatalf("no run sent it: %+v", got)
	}
	sent := *selection
	if got := CombineCodebaseSummary(selection, []*CodebaseSummary{nil, &sent}); got.State != CodebaseSummarySent || got.Reason != "" {
		t.Fatalf("a run sent it: %+v", got)
	}
	none := &CodebaseSummary{State: CodebaseSummaryNone}
	if got := CombineCodebaseSummary(none, nil); got.State != CodebaseSummaryNone || got == none {
		t.Fatalf("none: %+v", got)
	}
	if CombineCodebaseSummary(nil, nil) != nil {
		t.Fatal("no selection reports something")
	}
}
