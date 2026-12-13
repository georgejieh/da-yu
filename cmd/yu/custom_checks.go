package main

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/georgejieh/da-yu/internal/review"
	"github.com/georgejieh/da-yu/localreview"
)

// customCheckRequests is the most requests count checks may need: the size of
// their files can split even a few checks over every request allowed.
func customCheckRequests(count int) int {
	return min(count, review.MaxCustomCheckRequests)
}

// customChecksLimitReached is why no custom check request was sent.
const customChecksLimitReached = "a spending limit is reached or could not be read"

// customChecksUnread is why the checks of a run that could not be read back
// were not evaluated.
const customChecksUnread = "the review run could not be read back"

// customChecksNotAnswered is why a review with a single specialist or an
// investigation did not evaluate the checks.
const customChecksNotAnswered = "only a general review that is not an investigation answers custom checks"

// customChecksUnfinished is why the checks of a general review that did not
// finish were not evaluated.
const customChecksUnfinished = "the general review did not finish"

// customChecksUnlisted is why no check was evaluated when Git could not list
// the files the checks apply to.
const customChecksUnlisted = "the changed files could not be listed"

// answersCustomChecks reports whether the review's general member answers
// custom checks: it is not a single specialist and not an investigation.
func answersCustomChecks(options localModelReviewOptions) bool {
	return options.investigation == "" && options.specialist.IsZero()
}

// customCheckFiles lists the files base..head adds, modifies or removes,
// which custom checks apply to, a rename as a removal and an addition, or nil
// when Git cannot list them all.
func customCheckFiles(ctx context.Context, checkout, base, head string) []localreview.ChangedFile {
	listed, truncated, err := initGitLimit(ctx, checkout, 1<<20, "diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--name-status", "-z", base, head, "--")
	if err != nil || truncated {
		return nil
	}
	files := []localreview.ChangedFile{}
	fields := strings.Split(listed, "\x00")
	for ; len(fields) >= 2; fields = fields[2:] {
		change, ok := map[string]string{"A": review.CustomCheckAdded, "M": review.CustomCheckModified, "T": review.CustomCheckModified, "D": review.CustomCheckRemoved}[fields[0]]
		if !ok || fields[1] == "" {
			return nil
		}
		files = append(files, localreview.ChangedFile{Path: fields[1], Change: change})
	}
	if len(fields) != 1 || fields[0] != "" {
		return nil
	}
	return files
}

// unevaluatedCustomChecks reports the checks of a review that asked the
// checker nothing: a check whose globs match none of changed is
// not_applicable, and any other could not be evaluated, for reason. With
// changed nil the files are unknown, and every check could not be
// evaluated.
func unevaluatedCustomChecks(configs []localreview.CustomCheckConfig, changed []localreview.ChangedFile, reason string) []localreview.CustomCheck {
	checks := make([]localreview.CustomCheck, 0, len(configs))
	for _, config := range configs {
		check := localreview.CustomCheck{Name: config.Name, Mode: config.Mode, Status: localreview.CustomCheckNotApplicable, Evidence: []localreview.CustomCheckEvidence{}}
		if changed == nil || slices.ContainsFunc(changed, func(file localreview.ChangedFile) bool { return config.Matches(file.Path) }) {
			check.Status, check.Reason = review.CustomCheckCouldNotEvaluate, reason
		}
		checks = append(checks, check)
	}
	return checks
}

// evaluateCustomChecks asks the general member's checker about the review
// config's custom checks, after its run succeeded, and records the spend of
// what it sent. It leaves the session open. A review since your last review
// of the branch applies them to the files the whole branch changes. A review
// that cannot answer them, or whose general review did not finish or cannot
// be read back, asks nothing: a check that applies could not be evaluated,
// so an error-mode one still keeps the exit non-zero. It returns nil without
// checks.
func evaluateCustomChecks(execution context.Context, options localModelReviewOptions, inputs localModelReviewInputs, member *localModelReviewMember, stderr io.Writer) []localreview.CustomCheck {
	if len(inputs.customChecks) == 0 {
		return nil
	}
	unevaluated := func(reason string) []localreview.CustomCheck {
		fmt.Fprintln(stderr, "No custom check requests were sent: "+reason+".")
		return unevaluatedCustomChecks(inputs.customChecks, inputs.checkedFiles, reason)
	}
	switch {
	case !answersCustomChecks(options):
		return unevaluated(customChecksNotAnswered)
	case member.open == nil:
		return unevaluated(customChecksUnfinished)
	case inputs.sinceLast && inputs.checkedFiles == nil:
		return unevaluated(customChecksUnlisted)
	}
	var changed []localreview.ChangedFile
	if inputs.sinceLast {
		changed = inputs.checkedFiles
	}
	refusal := ""
	if inputs.spending.limitReached() {
		refusal = customChecksLimitReached
		fmt.Fprintln(stderr, "No custom check requests were sent: "+customChecksLimitReached+".")
	}
	before := member.open.session.SpendObservation()
	result, checks, err := member.open.session.EvaluateCustomChecks(execution, member.open.prepared, refusal, changed)
	if _, readErr := result.Report(); readErr == nil {
		member.result = result
	}
	inputs.spending.recordSince(member.open.runID, before, member.open.session.SpendObservation())
	if err != nil {
		return unevaluated(customChecksUnread)
	}
	fmt.Fprintln(stderr, "Checks: "+localreview.CustomChecksSummary(checks)+".")
	return checks
}

// customCheckSARIFRulePrefix starts the rule ID of a failed custom check,
// which ends with the check's name.
const customCheckSARIFRulePrefix = "custom-check/"

// customCheckSARIFResults are the results of the failed custom checks, in
// config order, each at the first lines it cites in a file the head has or,
// when it cites none, at line 1 of the review config, which defines it, with
// the removed lines it cites named in its message; with level error for an
// error-mode check and warning otherwise, their rules, and an error
// notification for each error-mode check that was not evaluated.
func customCheckSARIFResults(checks []localreview.CustomCheck) ([]sarifResult, []sarifRule, []sarifNotification) {
	var results []sarifResult
	var rules []sarifRule
	var notifications []sarifNotification
	for _, check := range checks {
		if check.Status == review.CustomCheckCouldNotEvaluate && check.Mode == localreview.CustomCheckModeError {
			notifications = append(notifications, sarifNotification{Level: "error", Message: sarifMessage{Text: "Custom check " + check.Name + " could not be evaluated: " + check.Reason + "."}})
		}
		if check.Status != review.CustomCheckFailed {
			continue
		}
		level := "warning"
		if check.Mode == localreview.CustomCheckModeError {
			level = "error"
		}
		ruleID := customCheckSARIFRulePrefix + check.Name
		message := "Custom check " + check.Name + " failed (source: " + localreview.ReviewConfigPath + ")"
		location := sarifPhysicalLocation{ArtifactLocation: sarifArtifactLocation{URI: sarifArtifactURI(localreview.ReviewConfigPath)}, Region: sarifRegion{StartLine: 1, EndLine: 1}}
		if index := slices.IndexFunc(check.Evidence, func(item localreview.CustomCheckEvidence) bool { return !item.Removed }); index >= 0 {
			first := check.Evidence[index]
			location = sarifPhysicalLocation{ArtifactLocation: sarifArtifactLocation{URI: sarifArtifactURI(first.Path)}, Region: sarifRegion{StartLine: first.StartLine, EndLine: first.EndLine}}
		} else if len(check.Evidence) > 0 {
			places := make([]string, 0, len(check.Evidence))
			for _, item := range check.Evidence {
				places = append(places, localreview.CustomCheckPlace(item))
			}
			message += ", citing " + strings.Join(places, ", ")
		}
		if check.Reason != "" {
			message += ": " + check.Reason
		}
		results = append(results, sarifResult{RuleID: ruleID, Level: level, Message: sarifMessage{Text: message}, Locations: []sarifLocation{{PhysicalLocation: location}}})
		rules = append(rules, sarifRule{ID: ruleID, ShortDescription: sarifMessage{Text: "Custom check " + check.Name + " of " + localreview.ReviewConfigPath}, DefaultConfiguration: sarifConfiguration{Level: level}})
	}
	return results, rules, notifications
}
