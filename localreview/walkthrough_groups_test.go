package localreview

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/georgejieh/da-yu/internal/review"
)

func groupedFiles(paths ...string) []WalkthroughFile {
	files := []WalkthroughFile{}
	for _, filePath := range paths {
		files = append(files, WalkthroughFile{Path: filePath, Change: "modified"})
	}
	return files
}

// The host keeps listed changed files only, gives a file named twice to its
// first group, and lists the files no group names last, in reading order.
func TestChangeGroupsPlaceTheListedFiles(t *testing.T) {
	files := groupedFiles("a.go", "a_test.go", "b.go", "README.md")
	order := []string{"a.go", "b.go", "a_test.go", "README.md"}
	summary := review.ChangeSummary{Groups: []review.ChangeGroup{
		{Title: "Guard division", Purpose: "Stops a zero divisor from panicking.", Files: []string{"a.go", "a_test.go", "not/changed.go"}},
		{Title: "Rename helper", Purpose: "Renames the helper.", Files: []string{"a.go", "b.go"}},
		{Title: "Nothing listed", Purpose: "Names only unknown files.", Files: []string{"ghost.go"}},
	}}
	groups := changeGroupsWalkthrough(summary, files, order)
	if groups == nil || groups.Authority != "model_grouped_unchecked" || groups.Dropped != "" || groups.PathsDropped != 3 || len(groups.Groups) != 3 {
		t.Fatalf("groups = %+v", groups)
	}
	first, second, other := groups.Groups[0], groups.Groups[1], groups.Groups[2]
	if strings.Join(first.Files, ",") != "a.go,a_test.go" || strings.Join(second.Files, ",") != "b.go" || !other.Other || other.Title != "Other changes" || strings.Join(other.Files, ",") != "README.md" {
		t.Fatalf("groups placed wrongly: %+v", groups.Groups)
	}
	if !groups.valid(files) {
		t.Fatal("placed groups do not validate")
	}
	if note := ChangeGroupsNote(groups); note != "3 paths the model grouped left out: not a listed changed file, or already in an earlier group." {
		t.Fatalf("note = %q", note)
	}
	// Every file grouped: no Other changes.
	whole := changeGroupsWalkthrough(review.ChangeSummary{Groups: []review.ChangeGroup{{Title: "All", Purpose: "Everything.", Files: []string{"b.go", "a.go"}}}}, groupedFiles("a.go", "b.go"), []string{"a.go", "b.go"})
	if len(whole.Groups) != 1 || whole.Groups[0].Other || ChangeGroupsNote(whole) != "" || !whole.valid(groupedFiles("a.go", "b.go")) {
		t.Fatalf("whole = %+v", whole)
	}
	if changeGroupsWalkthrough(review.ChangeSummary{}, files, order) != nil {
		t.Fatal("a finder without a summary has groups")
	}
}

// A grouping the finder broke, or one that names no listed file, is left out
// with a reason instead of failing the review.
func TestChangeGroupsLeftOut(t *testing.T) {
	files := groupedFiles("a.go")
	invalid := changeGroupsWalkthrough(review.ChangeSummary{Invalid: true}, files, []string{"a.go"})
	if invalid.Dropped != ChangeGroupsDroppedInvalid || len(invalid.Groups) != 0 || !invalid.valid(files) || !strings.Contains(ChangeGroupsNote(invalid), "broke its format") {
		t.Fatalf("invalid = %+v", invalid)
	}
	unknown := changeGroupsWalkthrough(review.ChangeSummary{Groups: []review.ChangeGroup{{Title: "T", Purpose: "P", Files: []string{"ghost.go"}}}}, files, []string{"a.go"})
	if unknown.Dropped != ChangeGroupsDroppedNoChangedFiles || len(unknown.Groups) != 0 || unknown.PathsDropped != 1 || !unknown.valid(files) || !strings.Contains(ChangeGroupsNote(unknown), "named no changed file") {
		t.Fatalf("unknown = %+v", unknown)
	}
	encoded, err := json.Marshal(invalid)
	if err != nil || string(encoded) != `{"authority":"model_grouped_unchecked","groups":[],"dropped":"invalid"}` {
		t.Fatalf("JSON = %s (%v)", encoded, err)
	}
}

func TestChangeGroupsValidate(t *testing.T) {
	w := memberWalkthrough(2, 300, 0, nil)
	w.Files = groupedFiles("a.go", "b.go")
	w.ReadingOrder = []string{"a.go", "b.go"}
	w.ChangeGroups = changeGroupsWalkthrough(review.ChangeSummary{Groups: []review.ChangeGroup{{Title: "Guard division", Purpose: "Stops a zero divisor.", Files: []string{"a.go"}}}}, w.Files, w.ReadingOrder)
	if w.validate() != nil {
		t.Fatal("a walkthrough with change groups does not validate")
	}
	for name, change := range map[string]func(*WalkthroughChangeGroups){
		"another authority":   func(g *WalkthroughChangeGroups) { g.Authority = "verified" },
		"an unknown reason":   func(g *WalkthroughChangeGroups) { g.Dropped = "tired" },
		"a dropped with rows": func(g *WalkthroughChangeGroups) { g.Dropped = ChangeGroupsDroppedInvalid },
		"no groups":           func(g *WalkthroughChangeGroups) { g.Groups = []WalkthroughChangeGroup{} },
		"a file left out":     func(g *WalkthroughChangeGroups) { g.Groups = g.Groups[:1] },
		"a file twice":        func(g *WalkthroughChangeGroups) { g.Groups[1].Files = []string{"a.go"} },
		"an unlisted file":    func(g *WalkthroughChangeGroups) { g.Groups[1].Files = []string{"b.go", "c.go"} },
		"other first": func(g *WalkthroughChangeGroups) {
			g.Groups[0], g.Groups[1] = g.Groups[1], g.Groups[0]
		},
		"other with a purpose": func(g *WalkthroughChangeGroups) { g.Groups[1].Purpose = "Mine." },
		"a control character":  func(g *WalkthroughChangeGroups) { g.Groups[0].Title = "Guard\x1b[2J" },
		"a long title": func(g *WalkthroughChangeGroups) {
			g.Groups[0].Title = strings.Repeat("t", review.MaxChangeGroupTitleRunes+1)
		},
		"no purpose":     func(g *WalkthroughChangeGroups) { g.Groups[0].Purpose = "" },
		"negative count": func(g *WalkthroughChangeGroups) { g.PathsDropped = -1 },
	} {
		value := w.clone()
		change(value.ChangeGroups)
		if value.validate() == nil {
			t.Errorf("%s validated", name)
		}
	}
	if w.ChangeGroups.Groups[0].Title != "Guard division" {
		t.Fatal("clone aliases the change groups")
	}
}

// Text quotes model text; Markdown escapes it and labels the groups as
// unchecked.
func TestWalkthroughRendersChangeGroups(t *testing.T) {
	w := memberWalkthrough(2, 300, 0, nil)
	w.Files = groupedFiles("a.go", "README.md")
	w.ReadingOrder = []string{"a.go", "README.md"}
	w.ChangeGroups = changeGroupsWalkthrough(review.ChangeSummary{Groups: []review.ChangeGroup{{Title: "Fix **all** <b>bugs</b>", Purpose: "See [here](https://example.com) @team", Files: []string{"a.go", "ghost.go"}}}}, w.Files, w.ReadingOrder)
	text := strings.Join(WalkthroughText(w), "")
	for _, want := range []string{
		"change groups: grouped by the model, not checked\n",
		`change group: "Fix **all** <b>bugs</b>" ("See [here](https://example.com) @team"): a.go` + "\n",
		"change group: other changes: README.md\n",
		"change groups: 1 path the model grouped left out: not a listed changed file, or already in an earlier group\n",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("text lacks %q:\n%s", want, text)
		}
	}
	markdown := WalkthroughMarkdown(w)
	if !strings.Contains(markdown, "### Change groups\n\nGrouped by the model, not checked.\n\n- **Fix \\*\\*all\\*\\* &lt;b&gt;bugs&lt;/b&gt;**: ") || !strings.Contains(markdown, "- **Other changes** (`README.md`)\n") || !strings.Contains(markdown, "\n### What was verified\n") {
		t.Fatalf("Markdown:\n%s", markdown)
	}
	if strings.Contains(markdown, "<b>") || strings.Contains(markdown, "](https://") || strings.Contains(markdown, " @team") {
		t.Fatalf("Markdown kept active model text:\n%s", markdown)
	}
	plain := memberWalkthrough(2, 300, 0, nil)
	if strings.Contains(strings.Join(WalkthroughText(plain), ""), "change group") || strings.Contains(WalkthroughMarkdown(plain), "Change groups") {
		t.Fatal("a walkthrough without change groups shows them")
	}
}
