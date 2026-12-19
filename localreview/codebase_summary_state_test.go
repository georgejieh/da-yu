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
		{&CodebaseSummary{State: CodebaseSummaryLeftOut, Commit: commit, Model: "gemma4:31b", Reason: CodebaseSummaryModulesNotListed}, "Codebase summary left out: the map lists only some modules, so changes to them since 3f3f3f3f3f3f cannot be ruled out. Run yu codebase summary to write a new one."},
		{&CodebaseSummary{State: CodebaseSummaryLeftOut, Commit: commit, FilesChangedSince: &files, Model: "gemma4:31b", Reason: CodebaseSummaryNotReached}, "Codebase summary left out: no finder request was built to carry it."},
		{&CodebaseSummary{State: CodebaseSummaryLeftOut, Commit: commit, Model: "gemma4:31b", Reason: CodebaseSummaryNotChecked}, "Codebase summary left out: Git could not compare 3f3f3f3f3f3f with the commit it was selected for."},
		{&CodebaseSummary{State: CodebaseSummaryLeftOut, Reason: CodebaseSummaryNotChecked}, "Codebase summary left out: the kept summaries could not be checked."},
		{&CodebaseSummary{State: CodebaseSummaryLeftOut, Reason: CodebaseSummaryNotCountedInTime}, "Codebase summary left out: the kept summaries could not be checked in time."},
		{&CodebaseSummary{State: CodebaseSummarySent, Commit: commit, FilesChangedSince: &files, Model: "gemma\u00a0x"}, "Codebase summary: written for 3f3f3f3f3f3f by gemma\u00a0x, 41 files changed since."},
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
		{State: CodebaseSummaryLeftOut, Commit: commit, Model: "m\u200e", Reason: CodebaseSummaryModulesChanged},
		{State: CodebaseSummaryLeftOut, Commit: commit, Model: " m", Reason: CodebaseSummaryModulesChanged},
		{State: CodebaseSummaryLeftOut, Reason: CodebaseSummaryModulesChanged},
		{State: CodebaseSummaryLeftOut, FilesChangedSince: &files, Reason: CodebaseSummaryNotChecked},
		{State: CodebaseSummaryLeftOut, Commit: commit, Reason: CodebaseSummaryNotChecked},
		{State: CodebaseSummaryLeftOut, Commit: commit, Model: "m", Reason: CodebaseSummaryNotReached},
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
// it left out with not_reached, and the runs of a review that did not send
// it report it left out with no_room when one had a finder context and
// not_reached when none had.
func TestCodebaseSummarySentOnlyWhenAContextCarriedIt(t *testing.T) {
	commit := strings.Repeat("ab", 20)
	files := 2
	selection := &CodebaseSummary{State: CodebaseSummarySent, Commit: commit, FilesChangedSince: &files, Model: "m"}
	if got := WithCodebaseSummary(emptyResult("refused"), selection).wire.CodebaseSummary; got == nil || got.State != CodebaseSummaryLeftOut || got.Reason != CodebaseSummaryNotReached || !got.valid() {
		t.Fatalf("a result without a finder context: %+v", got)
	}
	investigation := emptyResult("refused")
	investigation.wire.Investigation = &investigationResultWire{}
	if got := WithCodebaseSummary(investigation, selection).wire.CodebaseSummary; got != nil {
		t.Fatalf("an investigation reports the summary: %+v", got)
	}
	if got := CombineCodebaseSummary(selection, []*CodebaseSummary{nil, nil}, true); got.State != CodebaseSummaryLeftOut || got.Reason != CodebaseSummaryNoRoom || *got.FilesChangedSince != 2 {
		t.Fatalf("no run sent it: %+v", got)
	}
	if got := CombineCodebaseSummary(selection, []*CodebaseSummary{nil, nil}, false); got.State != CodebaseSummaryLeftOut || got.Reason != CodebaseSummaryNotReached || *got.FilesChangedSince != 2 {
		t.Fatalf("no run had a finder context: %+v", got)
	}
	sent := *selection
	if got := CombineCodebaseSummary(selection, []*CodebaseSummary{nil, &sent}, true); got.State != CodebaseSummarySent || got.Reason != "" {
		t.Fatalf("a run sent it: %+v", got)
	}
	none := &CodebaseSummary{State: CodebaseSummaryNone}
	if got := CombineCodebaseSummary(none, nil, true); got.State != CodebaseSummaryNone || got == none {
		t.Fatalf("none: %+v", got)
	}
	if CombineCodebaseSummary(nil, nil, true) != nil {
		t.Fatal("no selection reports something")
	}
}

// A completed result keeps what the review did with the kept summary
// through encoding and import, and one whose codebase_summary breaks a
// rule is refused.
func TestCompletedResultCarriesTheCodebaseSummary(t *testing.T) {
	plain, _ := checkRegressionRun(t, "summary", rmModelFixtureOptions{generationMode: "empty"})
	files := 3
	selection := &CodebaseSummary{State: CodebaseSummarySent, Commit: strings.Repeat("ab", 20), FilesChangedSince: &files, Model: "gemma4:31b"}
	encoded, err := EncodeResult(WithCodebaseSummary(plain, selection))
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseCompletedResult(encoded)
	if err != nil {
		t.Fatalf("parse: %v\n%s", err, encoded)
	}
	report, err := parsed.Report()
	if err != nil || report.CodebaseSummary == nil || report.CodebaseSummary.State != CodebaseSummaryLeftOut || report.CodebaseSummary.Reason != CodebaseSummaryNoRoom || *report.CodebaseSummary.FilesChangedSince != 3 {
		t.Fatalf("report: %+v %v", report.CodebaseSummary, err)
	}
	object := `"codebase_summary":{"state":"left_out","commit":"` + selection.Commit + `","files_changed_since":3,"model":"gemma4:31b","reason":"no_room"}`
	if !strings.Contains(string(encoded), object) {
		t.Fatalf("JSON:\n%s", encoded)
	}
	for name, change := range map[string][2]string{
		"unknown reason":    {`"reason":"no_room"`, `"reason":"guess"`},
		"control character": {`"model":"gemma4:31b"`, `"model":"gemma4\u001b[2J"`},
		"negative count":    {`"files_changed_since":3`, `"files_changed_since":-3`},
		"short commit":      {`"commit":"` + selection.Commit + `"`, `"commit":"abab"`},
	} {
		tampered := []byte(strings.Replace(string(encoded), object, strings.Replace(object, change[0], change[1], 1), 1))
		if _, err := ParseCompletedResult(tampered); err == nil {
			t.Fatalf("%s: imported", name)
		}
	}
}
