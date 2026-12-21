package review

import (
	"encoding/json"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Change summary bounds, the schema's: at most MaxChangeGroups groups, each
// with a title and a purpose of at most MaxChangeGroupTitleRunes and
// MaxChangeGroupPurposeRunes characters and at most MaxChangeGroupFiles paths
// of at most MaxChangeGroupPathRunes characters.
const (
	MaxChangeGroups            = 8
	MaxChangeGroupTitleRunes   = 80
	MaxChangeGroupPurposeRunes = 200
	MaxChangeGroupFiles        = 64
	MaxChangeGroupPathRunes    = 4096
)

// ErrInvalidChangeSummary identifies a change_summary that breaks
// model-candidate-batch-v3 or its bounds.
var ErrInvalidChangeSummary = errors.New("invalid change summary")

// ChangeGroup is one group of a change summary: model-written text and paths
// that no one has checked against the change.
type ChangeGroup struct {
	Title, Purpose string
	Files          []string
}

// ChangeSummary is the finder's optional grouping of the changed files by
// purpose. It is never evidence or a candidate and never reaches the checker.
// Invalid marks a change_summary that was dropped because it broke the schema
// or its bounds; Groups is then empty.
type ChangeSummary struct {
	Groups  []ChangeGroup
	Invalid bool
}

// IsZero reports a response without a change summary.
func (s ChangeSummary) IsZero() bool { return len(s.Groups) == 0 && !s.Invalid }

// Validate checks the bounds of an admitted summary.
func (s ChangeSummary) Validate() error {
	if s.Invalid && len(s.Groups) > 0 || len(s.Groups) > MaxChangeGroups {
		return ErrInvalidChangeSummary
	}
	for _, group := range s.Groups {
		if !validChangeGroupLine(group.Title, MaxChangeGroupTitleRunes) || !validChangeGroupLine(group.Purpose, MaxChangeGroupPurposeRunes) || len(group.Files) == 0 || len(group.Files) > MaxChangeGroupFiles {
			return ErrInvalidChangeSummary
		}
		for _, path := range group.Files {
			if !validChangeGroupPath(path) {
				return ErrInvalidChangeSummary
			}
		}
	}
	return nil
}

// Clone copies the summary so no caller aliases its groups.
func (s ChangeSummary) Clone() ChangeSummary {
	clone := ChangeSummary{Invalid: s.Invalid}
	for _, group := range s.Groups {
		clone.Groups = append(clone.Groups, ChangeGroup{Title: group.Title, Purpose: group.Purpose, Files: append([]string(nil), group.Files...)})
	}
	return clone
}

type changeSummaryWire struct {
	Groups []changeGroupWire `json:"groups"`
}

type changeGroupWire struct {
	Title   string   `json:"title"`
	Purpose string   `json:"purpose"`
	Files   []string `json:"files"`
}

// parseChangeSummary admits a change_summary value. It returns
// ErrInvalidChangeSummary for one that breaks the schema or its bounds.
func parseChangeSummary(raw json.RawMessage) (ChangeSummary, error) {
	var root map[string]json.RawMessage
	if firstNonSpace(raw) != '{' || json.Unmarshal(raw, &root) != nil || !exactJSONKeys(root, "groups") || firstNonSpace(root["groups"]) != '[' {
		return ChangeSummary{}, ErrInvalidChangeSummary
	}
	var groups []json.RawMessage
	if json.Unmarshal(root["groups"], &groups) != nil || len(groups) == 0 || len(groups) > MaxChangeGroups {
		return ChangeSummary{}, ErrInvalidChangeSummary
	}
	summary := ChangeSummary{}
	for _, encoded := range groups {
		var fields map[string]json.RawMessage
		if firstNonSpace(encoded) != '{' || json.Unmarshal(encoded, &fields) != nil || !exactJSONKeys(fields, "title", "purpose", "files") ||
			firstNonSpace(fields["title"]) != '"' || firstNonSpace(fields["purpose"]) != '"' || firstNonSpace(fields["files"]) != '[' {
			return ChangeSummary{}, ErrInvalidChangeSummary
		}
		var group changeGroupWire
		if json.Unmarshal(encoded, &group) != nil {
			return ChangeSummary{}, ErrInvalidChangeSummary
		}
		summary.Groups = append(summary.Groups, ChangeGroup{Title: group.Title, Purpose: group.Purpose, Files: group.Files})
	}
	if summary.Validate() != nil {
		return ChangeSummary{}, ErrInvalidChangeSummary
	}
	return summary, nil
}

// validChangeGroupLine accepts nonblank text on one line within limit
// characters, without control or format characters.
func validChangeGroupLine(value string, limit int) bool {
	return validCandidateFreeText(value, limit) && !strings.ContainsAny(value, "\r\n")
}

// validChangeGroupPath accepts a nonempty path within the bound, without
// control or format characters.
func validChangeGroupPath(value string) bool {
	if value == "" || !utf8.ValidString(value) || utf8.RuneCountInString(value) > MaxChangeGroupPathRunes {
		return false
	}
	for _, character := range value {
		if unicode.IsControl(character) || unicode.In(character, unicode.Cf) {
			return false
		}
	}
	return true
}
