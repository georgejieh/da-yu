package localreview

import (
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/georgejieh/da-yu/internal/review"
)

// States of the stored codebase summary in a review: sent with the finder's
// requests, left out for a reason, or none stored for the commit the
// review's codebase facts describe or an ancestor of it.
const (
	CodebaseSummarySent    = "sent"
	CodebaseSummaryLeftOut = "left_out"
	CodebaseSummaryNone    = "none"
)

// Reasons a stored codebase summary is left out: the module roots or the
// steering files (.da-yu/codebase.md, .da-yu/ignore) changed since its
// commit, no finder request had room for a statement, the files changed
// since its commit could not be counted before the review's preparation
// deadline, Git could not compare its commit with the reviewed one, or it
// has no statement.
const (
	CodebaseSummaryModulesChanged   = "modules_changed"
	CodebaseSummarySteeringChanged  = "steering_changed"
	CodebaseSummaryNoRoom           = "no_room"
	CodebaseSummaryNotCountedInTime = "not_counted_in_time"
	CodebaseSummaryNotChecked       = "not_checked"
	CodebaseSummaryNoStatements     = "no_statements"
)

var codebaseSummaryReasons = []string{CodebaseSummaryModulesChanged, CodebaseSummarySteeringChanged, CodebaseSummaryNoRoom, CodebaseSummaryNotCountedInTime, CodebaseSummaryNotChecked, CodebaseSummaryNoStatements}

// CodebaseSummary says what a review did with the codebase summary yu
// codebase summary keeps. For a summary sent or left out, Commit is the
// commit it was written for and Model the model that wrote it;
// FilesChangedSince counts the files that differ between Commit and the
// reviewed commit, nil when they were not counted. Reason is set only for
// a summary left out.
type CodebaseSummary struct {
	State             string `json:"state"`
	Commit            string `json:"commit,omitempty"`
	FilesChangedSince *int   `json:"files_changed_since,omitempty"`
	Model             string `json:"model,omitempty"`
	Reason            string `json:"reason,omitempty"`
}

func (c *CodebaseSummary) valid() bool {
	switch {
	case c == nil:
		return true
	case c.State == CodebaseSummaryNone:
		return c.Commit == "" && c.FilesChangedSince == nil && c.Model == "" && c.Reason == ""
	case c.State != CodebaseSummarySent && c.State != CodebaseSummaryLeftOut:
		return false
	}
	if (len(c.Commit) != 40 && len(c.Commit) != 64) || strings.Trim(c.Commit, "0123456789abcdef") != "" || !validSummaryModel(c.Model) ||
		c.FilesChangedSince != nil && *c.FilesChangedSince < 0 {
		return false
	}
	if c.State == CodebaseSummarySent {
		return c.FilesChangedSince != nil && c.Reason == ""
	}
	return slices.Contains(codebaseSummaryReasons, c.Reason) && (c.Reason != CodebaseSummaryNoRoom || c.FilesChangedSince != nil)
}

// validSummaryModel reports a model name of printable text on one line.
func validSummaryModel(model string) bool {
	return model != "" && len(model) <= 200 && utf8.ValidString(model) && !strings.ContainsFunc(model, func(r rune) bool { return !unicode.IsPrint(r) })
}

func (c *CodebaseSummary) clone() *CodebaseSummary {
	if c == nil {
		return nil
	}
	value := *c
	if c.FilesChangedSince != nil {
		n := *c.FilesChangedSince
		value.FilesChangedSince = &n
	}
	return &value
}

// sentCodebaseSummary is the summary a recorded generation context carried,
// or nil for one without.
func sentCodebaseSummary(contextPayload []byte) (*CodebaseSummary, error) {
	sent, ok, err := review.ContextCodebaseSummaryOf(contextPayload)
	if err != nil || !ok {
		return nil, err
	}
	n := sent.FilesChangedSince
	return &CodebaseSummary{State: CodebaseSummarySent, Commit: sent.Commit, FilesChangedSince: &n, Model: sent.Model}, nil
}

// WithCodebaseSummary adds what the review did with the stored codebase
// summary, as selection describes it, to a result whose finder context did
// not carry it: a summary selection could send is reported left out with
// no_room when the result has a finder context, and not at all when it has
// none. A result that records the summary sent keeps it. nil adds nothing.
func WithCodebaseSummary(result Result, selection *CodebaseSummary) Result {
	if !result.valid || selection == nil || !selection.valid() || result.wire.CodebaseSummary != nil || result.wire.Investigation != nil ||
		selection.State == CodebaseSummarySent && result.wire.Context == "" {
		return result
	}
	result.sealedJSON, result.sealedText = nil, nil
	result.wire.CodebaseSummary = CombineCodebaseSummary(selection, nil)
	return result
}

// CodebaseSummarySentence says what a review did with the stored summary,
// or is empty for nil or none.
func CodebaseSummarySentence(c *CodebaseSummary) string {
	if c == nil || c.State == CodebaseSummaryNone {
		return ""
	}
	commit := c.Commit[:min(12, len(c.Commit))]
	if c.State == CodebaseSummarySent {
		return fmt.Sprintf("Codebase summary: written for %s by %s, %d file%s changed since.", commit, c.Model, *c.FilesChangedSince, plural(*c.FilesChangedSince))
	}
	rewrite := " Run yu codebase summary to write a new one."
	switch c.Reason {
	case CodebaseSummaryModulesChanged:
		return "Codebase summary left out: the modules changed since " + commit + "." + rewrite
	case CodebaseSummarySteeringChanged:
		return "Codebase summary left out: " + review.SummarySteeringPath + " or .da-yu/ignore changed since " + commit + "." + rewrite
	case CodebaseSummaryNoRoom:
		return "Codebase summary left out: the finder's context had no room left for it."
	case CodebaseSummaryNotCountedInTime:
		return "Codebase summary left out: the files changed since " + commit + " could not be counted in time."
	case CodebaseSummaryNotChecked:
		return "Codebase summary left out: Git could not compare " + commit + " with the reviewed commit."
	}
	return "Codebase summary left out: the summary written for " + commit + " has no statement." + rewrite
}

// CodebaseSummaryText is the codebase summary line of text output, or
// empty.
func CodebaseSummaryText(c *CodebaseSummary) string {
	if sentence := CodebaseSummarySentence(c); sentence != "" {
		return sentence + "\n"
	}
	return ""
}

// CodebaseSummaryMarkdown is the codebase summary paragraph of Markdown
// output, or empty.
func CodebaseSummaryMarkdown(c *CodebaseSummary) string {
	if sentence := CodebaseSummarySentence(c); sentence != "" {
		return "\n" + MarkdownText(sentence) + "\n"
	}
	return ""
}

// CombineCodebaseSummary is what several finder runs of one review did with
// the stored summary that selection describes: sent when a run sent it,
// as that run recorded it; left out with no_room when the summary could be
// used and no run sent it; otherwise selection.
func CombineCodebaseSummary(selection *CodebaseSummary, runs []*CodebaseSummary) *CodebaseSummary {
	for _, run := range runs {
		if run != nil && run.State == CodebaseSummarySent && run.valid() {
			return run.clone()
		}
	}
	if selection != nil && selection.State == CodebaseSummarySent {
		value := selection.clone()
		value.State, value.Reason = CodebaseSummaryLeftOut, CodebaseSummaryNoRoom
		return value
	}
	return selection.clone()
}
