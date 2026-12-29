package localreview

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/georgejieh/da-yu/internal/review"
)

// The finder may group the changed files by purpose. The host keeps only
// listed changed files, gives a file named twice to its first group, and
// lists the files no group names under Other changes. The groups are model
// text that no one checked: never evidence, and they change no finding,
// status or exit code.

// changeGroupsAuthority labels every change grouping.
const changeGroupsAuthority = "model_grouped_unchecked"

// ChangeGroupsLabel is how every surface labels change groups.
const ChangeGroupsLabel = "Grouped by the model, not checked"

// otherChangesTitle titles the host's group of the files no group names.
const otherChangesTitle = "Other changes"

// Reasons the finder's grouping was left out: it broke its schema, or it
// named no listed changed file.
const (
	ChangeGroupsDroppedInvalid        = "invalid"
	ChangeGroupsDroppedNoChangedFiles = "no_changed_files"
)

// WalkthroughChangeGroups is the finder's grouping of the listed files by
// purpose. Authority is always model_grouped_unchecked. PathsDropped counts
// the paths it named that are not listed changed files or that an earlier
// group holds. Dropped names why the whole grouping was left out; Groups is
// then empty.
type WalkthroughChangeGroups struct {
	Authority    string                   `json:"authority"`
	Groups       []WalkthroughChangeGroup `json:"groups"`
	PathsDropped int                      `json:"paths_dropped,omitempty"`
	Dropped      string                   `json:"dropped,omitempty"`
}

// WalkthroughChangeGroup is one group. Other marks the host's last group,
// Other changes, which has no purpose.
type WalkthroughChangeGroup struct {
	Title   string   `json:"title"`
	Purpose string   `json:"purpose,omitempty"`
	Files   []string `json:"files"`
	Other   bool     `json:"other,omitempty"`
}

// changeGroupsWalkthrough places the finder's groups on the listed files;
// order is the reading order, which Other changes follows. It is nil when the
// finder sent no grouping.
func changeGroupsWalkthrough(summary review.ChangeSummary, files []WalkthroughFile, order []string) *WalkthroughChangeGroups {
	if summary.IsZero() {
		return nil
	}
	value := &WalkthroughChangeGroups{Authority: changeGroupsAuthority, Groups: []WalkthroughChangeGroup{}}
	if summary.Invalid {
		value.Dropped = ChangeGroupsDroppedInvalid
		return value
	}
	listed := map[string]bool{}
	for _, file := range files {
		listed[file.Path] = true
	}
	placed := map[string]bool{}
	for _, group := range summary.Groups {
		entry := WalkthroughChangeGroup{Title: displayText(group.Title, review.MaxChangeGroupTitleRunes), Purpose: displayText(group.Purpose, review.MaxChangeGroupPurposeRunes), Files: []string{}}
		for _, filePath := range group.Files {
			if !listed[filePath] || placed[filePath] {
				value.PathsDropped++
				continue
			}
			placed[filePath] = true
			entry.Files = append(entry.Files, filePath)
		}
		if len(entry.Files) > 0 {
			value.Groups = append(value.Groups, entry)
		}
	}
	if len(value.Groups) == 0 {
		value.Dropped = ChangeGroupsDroppedNoChangedFiles
		return value
	}
	other := WalkthroughChangeGroup{Title: otherChangesTitle, Files: []string{}, Other: true}
	for _, filePath := range order {
		if !placed[filePath] {
			other.Files = append(other.Files, filePath)
		}
	}
	if len(other.Files) > 0 {
		value.Groups = append(value.Groups, other)
	}
	return value
}

func (g *WalkthroughChangeGroups) clone() *WalkthroughChangeGroups {
	if g == nil {
		return nil
	}
	value := *g
	value.Groups = make([]WalkthroughChangeGroup, 0, len(g.Groups))
	for _, group := range g.Groups {
		group.Files = append([]string{}, group.Files...)
		value.Groups = append(value.Groups, group)
	}
	return &value
}

// valid checks a parsed grouping: closed values, the bounds, and that the
// groups hold every listed file once, the finder's first and Other changes
// last.
func (g *WalkthroughChangeGroups) valid(files []WalkthroughFile) bool {
	if g == nil {
		return true
	}
	if g.Authority != changeGroupsAuthority || g.Groups == nil || g.PathsDropped < 0 || len(g.Groups) > review.MaxChangeGroups+1 {
		return false
	}
	switch g.Dropped {
	case "":
		if len(g.Groups) == 0 {
			return false
		}
	case ChangeGroupsDroppedInvalid:
		return len(g.Groups) == 0 && g.PathsDropped == 0
	case ChangeGroupsDroppedNoChangedFiles:
		return len(g.Groups) == 0
	default:
		return false
	}
	listed := map[string]bool{}
	for _, file := range files {
		listed[file.Path] = true
	}
	placed := map[string]bool{}
	for index, group := range g.Groups {
		if group.Other {
			if index == 0 || index != len(g.Groups)-1 || group.Title != otherChangesTitle || group.Purpose != "" {
				return false
			}
		} else if index == review.MaxChangeGroups || !validChangeGroupText(group.Title, review.MaxChangeGroupTitleRunes) || !validChangeGroupText(group.Purpose, review.MaxChangeGroupPurposeRunes) {
			return false
		}
		if len(group.Files) == 0 {
			return false
		}
		for _, filePath := range group.Files {
			if !listed[filePath] || placed[filePath] {
				return false
			}
			placed[filePath] = true
		}
	}
	return len(placed) == len(listed)
}

func validChangeGroupText(value string, limit int) bool {
	return value != "" && utf8.ValidString(value) && displayText(value, limit) == value
}

// ChangeGroupsNote says why the finder's grouping, or some of its paths, were
// left out; it is empty when nothing was.
func ChangeGroupsNote(g *WalkthroughChangeGroups) string {
	if g == nil {
		return ""
	}
	switch g.Dropped {
	case ChangeGroupsDroppedInvalid:
		return "The model's grouping of the changed files broke its format and was left out."
	case ChangeGroupsDroppedNoChangedFiles:
		return "The model's grouping named no changed file and was left out."
	}
	if g.PathsDropped > 0 {
		return fmt.Sprintf("%d path%s the model grouped left out: not a listed changed file, or already in an earlier group.", g.PathsDropped, plural(g.PathsDropped))
	}
	return ""
}

// changeGroupFiles lists a group's files with code, up to the text bound.
func changeGroupFiles(group WalkthroughChangeGroup, code func(string) string) string {
	parts := []string{}
	for index, filePath := range group.Files {
		if index == maxWalkthroughTextFiles {
			break
		}
		parts = append(parts, code(filePath))
	}
	text := strings.Join(parts, ", ")
	if more := len(group.Files) - len(parts); more > 0 {
		text += fmt.Sprintf(", then %d more file%s", more, plural(more))
	}
	return text
}

// changeGroupsText renders the groups as text lines; titles and purposes are
// quoted.
func changeGroupsText(g *WalkthroughChangeGroups) []string {
	if g == nil {
		return nil
	}
	plain := func(value string) string { return value }
	lines := []string{"change groups: grouped by the model, not checked\n"}
	for _, group := range g.Groups {
		if group.Other {
			lines = append(lines, "change group: other changes: "+changeGroupFiles(group, plain)+"\n")
			continue
		}
		lines = append(lines, "change group: "+strconv.Quote(group.Title)+" ("+strconv.Quote(group.Purpose)+"): "+changeGroupFiles(group, plain)+"\n")
	}
	if note := ChangeGroupsNote(g); note != "" {
		lines = append(lines, "change groups: "+strings.ToLower(note[:1])+strings.TrimSuffix(note[1:], ".")+"\n")
	}
	return lines
}

// changeGroupsMarkdown renders the groups as a Markdown section; model text
// is escaped and paths are code.
func changeGroupsMarkdown(g *WalkthroughChangeGroups) string {
	if g == nil {
		return ""
	}
	var builder strings.Builder
	builder.WriteString("### Change groups\n\n" + ChangeGroupsLabel + ".\n\n")
	for _, group := range g.Groups {
		if group.Other {
			builder.WriteString("- **" + otherChangesTitle + "** (" + changeGroupFiles(group, MarkdownCode) + ")\n")
			continue
		}
		builder.WriteString("- **" + MarkdownText(group.Title) + "**: " + MarkdownText(group.Purpose) + " (" + changeGroupFiles(group, MarkdownCode) + ")\n")
	}
	if note := ChangeGroupsNote(g); note != "" {
		if len(g.Groups) > 0 {
			builder.WriteString("\n")
		}
		builder.WriteString(note + "\n")
	}
	builder.WriteString("\n")
	return builder.String()
}
