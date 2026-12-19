package localreview

import (
	"fmt"
	"slices"
	"strings"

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
// commit; the map of the commit lists only some modules and the summary was
// written for another commit; no finder request had room for a statement;
// no finder request was built to carry it; the summaries could not be
// checked, or the files changed since its commit counted, before the
// review's preparation deadline; Git could not place or compare its commit,
// or the review did not reach the selection; or it has no statement. The
// last two of the time and Git reasons may name no summary.
const (
	CodebaseSummaryModulesChanged   = "modules_changed"
	CodebaseSummaryModulesNotListed = "modules_not_listed"
	CodebaseSummarySteeringChanged  = "steering_changed"
	CodebaseSummaryNoRoom           = "no_room"
	CodebaseSummaryNotReached       = "not_reached"
	CodebaseSummaryNotCountedInTime = "not_counted_in_time"
	CodebaseSummaryNotChecked       = "not_checked"
	CodebaseSummaryNoStatements     = "no_statements"
)

var codebaseSummaryReasons = []string{CodebaseSummaryModulesChanged, CodebaseSummaryModulesNotListed, CodebaseSummarySteeringChanged, CodebaseSummaryNoRoom, CodebaseSummaryNotReached,
	CodebaseSummaryNotCountedInTime, CodebaseSummaryNotChecked, CodebaseSummaryNoStatements}

// CodebaseSummary says what a review did with the codebase summary yu
// codebase summary keeps. For a summary sent or left out, Commit is the
// commit it was written for and Model the model that wrote it, both empty
// when a summary left out as not_checked or not_counted_in_time was never
// selected; FilesChangedSince counts the paths that differ between Commit
// and the commit the summary was selected for, nil when they were not
// counted. Reason is set only for a summary left out.
type CodebaseSummary struct {
	State             string `json:"state"`
	Commit            string `json:"commit,omitempty"`
	FilesChangedSince *int   `json:"files_changed_since,omitempty"`
	Model             string `json:"model,omitempty"`
	Reason            string `json:"reason,omitempty"`
}

// Valid reports a value WithCodebaseSummary accepts; nil is valid.
func (c *CodebaseSummary) Valid() bool { return c.valid() }

func (c *CodebaseSummary) valid() bool {
	switch {
	case c == nil:
		return true
	case c.State == CodebaseSummaryNone:
		return c.Commit == "" && c.FilesChangedSince == nil && c.Model == "" && c.Reason == ""
	case c.State != CodebaseSummarySent && c.State != CodebaseSummaryLeftOut:
		return false
	}
	unselected := c.State == CodebaseSummaryLeftOut && (c.Reason == CodebaseSummaryNotChecked || c.Reason == CodebaseSummaryNotCountedInTime) && c.Commit == "" && c.Model == ""
	if unselected {
		return c.FilesChangedSince == nil
	}
	if (len(c.Commit) != 40 && len(c.Commit) != 64) || strings.Trim(c.Commit, "0123456789abcdef") != "" || !review.ValidCodebaseSummaryModel(c.Model) ||
		c.FilesChangedSince != nil && *c.FilesChangedSince < 0 {
		return false
	}
	if c.State == CodebaseSummarySent {
		return c.FilesChangedSince != nil && c.Reason == ""
	}
	counted := c.Reason != CodebaseSummaryNoRoom && c.Reason != CodebaseSummaryNotReached || c.FilesChangedSince != nil
	return slices.Contains(codebaseSummaryReasons, c.Reason) && counted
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
// no_room when the result has a finder context, and with not_reached when
// it has none. A result that records the summary sent keeps it, and an
// investigation has none. nil adds nothing.
func WithCodebaseSummary(result Result, selection *CodebaseSummary) Result {
	if !result.valid || selection == nil || !selection.valid() || result.wire.CodebaseSummary != nil || result.wire.Investigation != nil {
		return result
	}
	result.sealedJSON, result.sealedText = nil, nil
	result.wire.CodebaseSummary = CombineCodebaseSummary(selection, nil, result.wire.Context != "")
	return result
}

// CodebaseSummarySentence says what a review did with the stored summary,
// or is empty for nil or none.
func CodebaseSummarySentence(c *CodebaseSummary) string {
	switch {
	case c == nil || c.State == CodebaseSummaryNone:
		return ""
	case c.Commit == "" && c.Reason == CodebaseSummaryNotCountedInTime:
		return "Codebase summary left out: the kept summaries could not be checked in time."
	case c.Commit == "":
		return "Codebase summary left out: the kept summaries could not be checked."
	}
	commit := c.Commit[:min(12, len(c.Commit))]
	if c.State == CodebaseSummarySent {
		return fmt.Sprintf("Codebase summary: written for %s by %s, %d file%s changed since.", commit, c.Model, *c.FilesChangedSince, plural(*c.FilesChangedSince))
	}
	rewrite := " Run yu codebase summary to write a new one."
	switch c.Reason {
	case CodebaseSummaryModulesChanged:
		return "Codebase summary left out: the modules changed since " + commit + "." + rewrite
	case CodebaseSummaryModulesNotListed:
		return "Codebase summary left out: the map lists only some modules, so changes to them since " + commit + " cannot be ruled out." + rewrite
	case CodebaseSummarySteeringChanged:
		return "Codebase summary left out: " + review.SummarySteeringPath + " or .da-yu/ignore changed since " + commit + "." + rewrite
	case CodebaseSummaryNoRoom:
		return "Codebase summary left out: the finder's context had no room left for it."
	case CodebaseSummaryNotReached:
		return "Codebase summary left out: no finder request was built to carry it."
	case CodebaseSummaryNotCountedInTime:
		return "Codebase summary left out: the files changed since " + commit + " could not be counted in time."
	case CodebaseSummaryNotChecked:
		return "Codebase summary left out: Git could not compare " + commit + " with the commit it was selected for."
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
// as that run recorded it; when the summary could be used and no run sent
// it, left out with no_room if a run had a finder context (reached) and
// with not_reached if none had; otherwise selection.
func CombineCodebaseSummary(selection *CodebaseSummary, runs []*CodebaseSummary, reached bool) *CodebaseSummary {
	for _, run := range runs {
		if run != nil && run.State == CodebaseSummarySent && run.valid() {
			return run.clone()
		}
	}
	if selection != nil && selection.State == CodebaseSummarySent {
		value := selection.clone()
		value.State, value.Reason = CodebaseSummaryLeftOut, CodebaseSummaryNoRoom
		if !reached {
			value.Reason = CodebaseSummaryNotReached
		}
		return value
	}
	return selection.clone()
}
