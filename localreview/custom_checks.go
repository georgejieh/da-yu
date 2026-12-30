package localreview

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/georgejieh/da-yu/internal/pathglob"
	"github.com/georgejieh/da-yu/internal/review"
)

// Custom checks are the checks of the repository's review config, answered
// by the checker after verification. A failed error-mode check makes the
// result blocked. An error-mode check that could not be evaluated keeps
// every exit policy but always-zero from exiting 0, as an incomplete review
// does under the default policy. A warning-mode check and an inconclusive
// answer only report.

// Modes of a custom check.
const (
	CustomCheckModeError   = "error"
	CustomCheckModeWarning = "warning"
)

// CustomCheckNotApplicable is the status of a check whose globs match no
// changed file; it is not sent to the checker.
const CustomCheckNotApplicable = "not_applicable"

const (
	maxCustomCheckPathRunes = 300
	// customCheckUnread is why a check whose changed file could not be read
	// back from the run was not evaluated.
	customCheckUnread = "a changed file it covers could not be read"
)

var customCheckNamePattern = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)

// CustomCheckConfig is one check of the review config, read from the policy
// tree.
type CustomCheckConfig struct {
	Name, Mode, Text string
	Paths            []string
}

// ChangedFile is a file a change adds, modifies or removes: its path and how
// it changed, review.CustomCheckAdded, review.CustomCheckModified or
// review.CustomCheckRemoved.
type ChangedFile struct {
	Path, Change string
}

// Matches reports whether one of the check's globs matches path.
func (c CustomCheckConfig) Matches(path string) bool {
	return slices.ContainsFunc(c.Paths, func(glob string) bool { return pathglob.Match(glob, path) })
}

// MatchingCustomChecks returns the checks that cover one of paths, in order.
func MatchingCustomChecks(checks []CustomCheckConfig, paths []string) []CustomCheckConfig {
	var matching []CustomCheckConfig
	for _, check := range checks {
		if slices.ContainsFunc(paths, check.Matches) {
			matching = append(matching, check)
		}
	}
	return matching
}

// CustomCheck is one check's outcome in a result: passed, failed,
// inconclusive, could_not_evaluate or not_applicable, the checker's reason or
// the host's on one line, and the lines the answer cites.
type CustomCheck struct {
	Name     string                `json:"name"`
	Mode     string                `json:"mode"`
	Status   string                `json:"status"`
	Reason   string                `json:"reason,omitempty"`
	Evidence []CustomCheckEvidence `json:"evidence"`
}

// CustomCheckEvidence is a range of head lines of a changed file, or of base
// lines of a file the change removed, which Removed marks.
type CustomCheckEvidence struct {
	Path      string `json:"path"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
	Removed   bool   `json:"removed,omitempty"`
}

// newCustomCheck is a check's outcome as a result shows it: the reason on
// one line, cut and with control and format characters replaced.
func newCustomCheck(config CustomCheckConfig, outcome review.CustomCheckOutcome) CustomCheck {
	check := CustomCheck{Name: config.Name, Mode: config.Mode, Status: outcome.Status, Reason: customCheckReason(outcome.Reason), Evidence: []CustomCheckEvidence{}}
	for _, item := range outcome.Evidence {
		check.Evidence = append(check.Evidence, CustomCheckEvidence{Path: displayText(item.Path, maxCustomCheckPathRunes), StartLine: item.StartLine, EndLine: item.EndLine, Removed: item.Removed})
	}
	return check
}

func customCheckReason(reason string) string {
	return displayText(strings.Join(strings.Fields(reason), " "), review.MaxCustomCheckReasonRunes)
}

func (c CustomCheck) valid() bool {
	if !customCheckNamePattern.MatchString(c.Name) || c.Mode != CustomCheckModeError && c.Mode != CustomCheckModeWarning || c.Evidence == nil ||
		len(c.Evidence) > review.MaxCustomCheckEvidence || customCheckReason(c.Reason) != c.Reason {
		return false
	}
	switch c.Status {
	case CustomCheckNotApplicable, review.CustomCheckCouldNotEvaluate:
		if len(c.Evidence) > 0 || c.Status == CustomCheckNotApplicable && c.Reason != "" {
			return false
		}
	case review.CustomCheckFailed:
		if len(c.Evidence) == 0 {
			return false
		}
	case review.CustomCheckPassed, review.CustomCheckInconclusive:
	default:
		return false
	}
	for _, item := range c.Evidence {
		if item.Path == "" || displayText(item.Path, maxCustomCheckPathRunes) != item.Path || item.StartLine < 1 || item.EndLine < item.StartLine {
			return false
		}
	}
	return true
}

// ValidCustomChecks checks a parsed list: valid checks with distinct names,
// at most review.MaxCustomChecks.
func ValidCustomChecks(checks []CustomCheck) bool {
	if len(checks) > review.MaxCustomChecks {
		return false
	}
	names := map[string]bool{}
	for _, check := range checks {
		if !check.valid() || names[check.Name] {
			return false
		}
		names[check.Name] = true
	}
	return true
}

func cloneCustomChecks(checks []CustomCheck) []CustomCheck {
	if checks == nil {
		return nil
	}
	value := make([]CustomCheck, len(checks))
	for index, check := range checks {
		check.Evidence = append([]CustomCheckEvidence{}, check.Evidence...)
		value[index] = check
	}
	return value
}

// CustomChecksFailed reports a failed error-mode check, which blocks CI.
func CustomChecksFailed(checks []CustomCheck) bool {
	for _, check := range checks {
		if check.Mode == CustomCheckModeError && check.Status == review.CustomCheckFailed {
			return true
		}
	}
	return false
}

// CustomChecksBlock reports an error-mode check that failed or could not be
// evaluated: only the always-zero exit policy then exits 0.
func CustomChecksBlock(checks []CustomCheck) bool {
	for _, check := range checks {
		if check.Mode == CustomCheckModeError && (check.Status == review.CustomCheckFailed || check.Status == review.CustomCheckCouldNotEvaluate) {
			return true
		}
	}
	return false
}

// WithCustomChecks adds the custom checks to a result. A failed error-mode
// check makes it blocked. When the result would pass its output bounds, its
// walkthrough is left out, as for check regressions; nil adds nothing. A
// list that is not valid fails closed: the zero Result, which no format
// writes and every exit policy maps to 1.
func WithCustomChecks(result Result, checks []CustomCheck) Result {
	if !result.valid || checks == nil {
		return result
	}
	if !ValidCustomChecks(checks) {
		return Result{}
	}
	result.sealedJSON, result.sealedText = nil, nil
	if CustomChecksFailed(checks) {
		result.wire.CI = "blocked"
	}
	with := result
	with.wire.CustomChecks = cloneCustomChecks(checks)
	if fitsOutputBounds(with) || result.wire.Walkthrough == nil {
		return with
	}
	with.wire.Walkthrough = nil
	with.wire.Limitations = append(append([]string{}, result.wire.Limitations...), walkthroughOmittedLimitation)
	return with
}

// customCheckStatusOrder is the order of the count line.
var customCheckStatusOrder = []string{review.CustomCheckPassed, review.CustomCheckFailed, review.CustomCheckInconclusive, review.CustomCheckCouldNotEvaluate, CustomCheckNotApplicable}

// CustomChecksSummary counts the checks by status, such as "3 passed, 1
// failed", or is empty without checks.
func CustomChecksSummary(checks []CustomCheck) string {
	counts := map[string]int{}
	for _, check := range checks {
		counts[check.Status]++
	}
	var parts []string
	for _, status := range customCheckStatusOrder {
		if counts[status] > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", counts[status], strings.ReplaceAll(status, "_", " ")))
		}
	}
	return strings.Join(parts, ", ")
}

// CustomCheckSentence words one check that applied: its status and mode,
// what a failure does, the reason and the lines it cites.
func CustomCheckSentence(check CustomCheck) string {
	text := check.Name + " (" + check.Mode + "): " + strings.ReplaceAll(check.Status, "_", " ")
	if check.Mode == CustomCheckModeError && (check.Status == review.CustomCheckFailed || check.Status == review.CustomCheckCouldNotEvaluate) {
		text += ", blocks CI"
	}
	if check.Reason != "" {
		text += "; " + check.Reason
	}
	if places := customCheckPlaces(check); places != "" {
		text += " (" + places + ")"
	}
	return text
}

func customCheckPlaces(check CustomCheck) string {
	places := make([]string, 0, len(check.Evidence))
	for _, item := range check.Evidence {
		places = append(places, CustomCheckPlace(item))
	}
	return strings.Join(places, ", ")
}

// CustomCheckPlace words a range a check cites as PATH:START-END, followed by
// "(removed)" for lines of a removed file.
func CustomCheckPlace(item CustomCheckEvidence) string {
	place := fmt.Sprintf("%s:%d-%d", item.Path, item.StartLine, item.EndLine)
	if item.Removed {
		place += " (removed)"
	}
	return place
}

// CustomChecksText words the checks as text lines: the count, then each
// check that applied.
func CustomChecksText(checks []CustomCheck) []string {
	if len(checks) == 0 {
		return nil
	}
	lines := []string{"checks: " + CustomChecksSummary(checks) + " (source: " + ReviewConfigPath + ")\n"}
	for _, check := range checks {
		if check.Status != CustomCheckNotApplicable {
			lines = append(lines, "check: "+CustomCheckSentence(check)+"\n")
		}
	}
	return lines
}

// CustomChecksMarkdown renders the checks as a Markdown section.
func CustomChecksMarkdown(checks []CustomCheck) string {
	if len(checks) == 0 {
		return ""
	}
	var buffer strings.Builder
	buffer.WriteString("### Checks\n\nChecks: " + MarkdownText(CustomChecksSummary(checks)) + ". Source: " + MarkdownCode(ReviewConfigPath) + ".\n")
	listed := false
	for _, check := range checks {
		if check.Status == CustomCheckNotApplicable {
			continue
		}
		if !listed {
			buffer.WriteString("\n")
			listed = true
		}
		line := "- " + MarkdownCode(check.Name) + " (" + check.Mode + "): **" + strings.ReplaceAll(check.Status, "_", " ") + "**"
		if check.Mode == CustomCheckModeError && (check.Status == review.CustomCheckFailed || check.Status == review.CustomCheckCouldNotEvaluate) {
			line += ", blocks CI"
		}
		if check.Reason != "" {
			line += ". " + MarkdownText(check.Reason)
		}
		if places := customCheckPlaces(check); places != "" {
			line += " " + MarkdownCode(places)
		}
		buffer.WriteString(line + "\n")
	}
	return buffer.String()
}
