package tui

import (
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/georgejieh/da-yu/internal/reviewapp"
)

// kindRow is one row of the kinds of review: the kind it asks for (empty for
// the automatic choice), its name, what it reviews, and why it cannot run.
type kindRow struct {
	kind, name, detail, reason string
	available                  bool
}

// kindNames name the kinds of review the chooser offers.
var kindNames = map[string]string{
	reviewapp.KindSinceLast:   "Since review",
	reviewapp.KindBranch:      "This branch",
	reviewapp.KindLastCommit:  "Last commit",
	reviewapp.KindUncommitted: "Uncommitted",
	reviewapp.KindCommits:     "Two commits",
	reviewapp.KindCodebase:    "Whole codebase",
}

// kindNameWidth is the column of the kinds' names.
const kindNameWidth = 16

// kindRows are the automatic choice, the kinds the home offers and then the
// codebase, or none when the home does not say.
func (a *app) kindRows() []kindRow {
	choice := a.home.Choice
	if choice == nil {
		return nil
	}
	rows := []kindRow{{name: "Automatic", detail: choice.Summary, reason: choice.Problem, available: choice.Auto != ""}}
	for _, kind := range choice.Kinds {
		name, ok := kindNames[kind.Kind]
		if !ok {
			continue
		}
		detail := kind.Summary
		if kind.Kind == reviewapp.KindCommits {
			detail = "the base and head you type"
		}
		rows = append(rows, kindRow{kind: kind.Kind, name: name, detail: detail, reason: kind.Reason, available: kind.Available})
	}
	return append(rows, kindRow{kind: reviewapp.KindCodebase, name: kindNames[reviewapp.KindCodebase], detail: "the code at HEAD as it is, not a change", available: true})
}

// selectedKind is the kind of the selected row, empty for the automatic
// choice.
func (a *app) selectedKind() string {
	if rows := a.kindRows(); a.kindCursor < len(rows) {
		return rows[a.kindCursor].kind
	}
	return ""
}

// selectKind selects the row of kind, or the automatic choice when the home
// does not offer it.
func (a *app) selectKind(kind string) {
	a.kindCursor = max(slices.IndexFunc(a.kindRows(), func(row kindRow) bool { return row.kind == kind }), 0)
}

// kindField is a text field under the selected kind of review; empty is what
// shows while nothing is typed.
type kindField struct {
	label string
	box   *textBox
	empty string
}

// kindFields are the fields of a kind of review.
func (a *app) kindFields(kind string) []kindField {
	switch kind {
	case reviewapp.KindCommits:
		return []kindField{{"Base", &a.base, "press b to type it"}, {"Head", &a.head, "HEAD"}}
	case reviewapp.KindCodebase:
		return []kindField{{"Folder", &a.folder, "all of the repository"}, {"Cost cap", &a.costCap, "from the expected cost or a stopped review"}}
	}
	return nil
}

// kindLines are the kinds of review, the reason of the automatic choice under
// it, and the fields of the selected kind. selected is the line of the
// selected row, and caret where typing goes in the lines while a field is
// edited.
func (a *app) kindLines(width int) (lines []string, selected int, caret *tea.Position) {
	room := width - 2 - kindNameWidth
	blank := strings.Repeat(" ", 2+kindNameWidth)
	offered := false
	for index, row := range a.kindRows() {
		offered = offered || row.kind == reviewapp.KindUncommitted
		text, name, detail := row.detail, a.theme.text, a.theme.muted
		if !row.available {
			text, name, detail = row.reason, a.theme.faint, a.theme.faint
		}
		wrapped := wrap(text, room)
		if index == a.kindCursor {
			selected = len(lines)
		}
		lines = append(lines, a.row(index == a.kindCursor, width, span{pad(row.name, kindNameWidth), name, true}, span{wrapped[0], detail, false}))
		for _, line := range wrapped[1:] {
			lines = append(lines, blank+a.theme.fg(detail).Render(line))
		}
		if index == 0 && row.available && a.home.Choice.Reason != "" {
			for _, line := range wrap(a.home.Choice.Reason, room) {
				lines = append(lines, blank+a.muted(line))
			}
		}
		if index == a.kindCursor {
			for _, field := range a.kindFields(row.kind) {
				shown, at := a.fieldLines(field, 1, room)
				if at != nil {
					caret = &tea.Position{X: at.X, Y: len(lines) + at.Y}
				}
				lines = append(lines, shown...)
			}
		}
	}
	// With uncommitted changes, their own row says how to include them.
	if len(lines) > 0 && !offered {
		lines = append(lines, a.muted("Uncommitted changes are not included."))
	}
	return lines, selected, caret
}

// fieldLines are a field in at most rows lines of room cells beside its
// label, and where typing goes in them while the field is edited.
func (a *app) fieldLines(field kindField, rows, room int) (lines []string, caret *tea.Position) {
	shown, at, column := field.box.view(room)
	start := max(at-rows+1, 0)
	switch {
	case field.box == a.editing:
		caret = &tea.Position{X: 2 + kindNameWidth + column, Y: at - start}
	case field.box.text == "":
		return []string{"  " + a.muted(pad(field.label, kindNameWidth)) + a.muted(field.empty)}, nil
	}
	label := field.label
	for _, line := range shown[start:min(start+rows, len(shown))] {
		lines = append(lines, "  "+a.muted(pad(label, kindNameWidth))+a.plain(line))
		label = ""
	}
	return lines, caret
}
