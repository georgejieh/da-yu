package main

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/georgejieh/da-yu/codebaseplan"
	"github.com/georgejieh/da-yu/internal/review"
	"github.com/georgejieh/da-yu/localreview"
)

// codebaseCustomCheckWire is one check of the review config over a codebase
// review: a review set's fields, where Reason and Evidence are those of the
// first units with its status. Units counts the units that hold a file it
// covers, UnitsFailed those that failed it and UnitsNotEvaluated those it
// was not answered for. FilesLeftOut counts the files of HEAD it covers that
// are not under review.
type codebaseCustomCheckWire struct {
	localreview.CustomCheck
	Units             int `json:"units"`
	UnitsFailed       int `json:"units_failed"`
	UnitsNotEvaluated int `json:"units_not_evaluated"`
	FilesLeftOut      int `json:"files_left_out"`
}

// askCustomChecks asks the checker of member's finished run about the custom
// checks that cover its unit. The member's result becomes the run's result
// read again, which counts the requests, or, when it cannot be read again,
// the session's failure result, so the run counts as failed at the most its
// requests may have cost. It returns nil when nothing was asked or the
// result could not be read.
func askCustomChecks(ctx context.Context, member *localModelReviewMember) []localreview.CustomCheck {
	result, checks, err := member.open.session.EvaluateCustomChecks(ctx, member.open.prepared, "", nil)
	if err != nil {
		return nil
	}
	return member.readAgain(result, checks)
}

func (m *localModelReviewMember) readAgain(result localreview.Result, checks []localreview.CustomCheck) []localreview.CustomCheck {
	if _, err := result.Report(); err != nil {
		m.result = m.open.session.FailureResult()
		return nil
	}
	m.result = result
	return checks
}

// answersAll reports checks that answer each of configs, in order.
func answersAll(checks []localreview.CustomCheck, configs []localreview.CustomCheckConfig) bool {
	return slices.EqualFunc(checks, configs, func(check localreview.CustomCheck, config localreview.CustomCheckConfig) bool {
		return check.Name == config.Name && check.Mode == config.Mode && check.Status != review.CustomCheckCouldNotEvaluate
	})
}

// codebaseSourceNotReviewed words the reasons that leave out source a plan
// would review otherwise. The other reasons leave out what a codebase review
// does not cover, or a file that is not text.
var codebaseSourceNotReviewed = map[string]string{
	codebaseplan.ReasonUnnameable: "under a path a request cannot name",
	codebaseplan.ReasonUnreadable: "unreadable",
	codebaseplan.ReasonFileSize:   "over the file size limit",
	codebaseplan.ReasonReadLimit:  "past the read limit",
	codebaseplan.ReasonUnitCap:    "past the unit limit (--max-units)",
}

// mergeCustomChecks sets the outcome of each of configs over the units of
// plan, the first that applies: failed when a unit failed it, could not be
// evaluated when a unit it covers has no answer or source it covers was not
// reviewed (codebaseSourceNotReviewed), inconclusive when a unit's answer is, passed when every
// unit it covers passed, and not_applicable when it covers no file under
// review. answered is false for a review without the general review, which
// alone answers checks.
func (r *codebaseReview) mergeCustomChecks(plan codebaseplan.Plan, configs []localreview.CustomCheckConfig, answered bool) {
	for _, config := range configs {
		merged := codebaseCustomCheckWire{CustomCheck: localreview.CustomCheck{Name: config.Name, Mode: config.Mode, Status: localreview.CustomCheckNotApplicable, Evidence: []localreview.CustomCheckEvidence{}}}
		answers := map[string][]localreview.CustomCheck{}
		var missing []string
		for index, unit := range r.Units {
			if !slices.ContainsFunc(plan.Units[index].Paths(), config.Matches) {
				continue
			}
			merged.Units++
			check := unit.customCheck(config)
			answers[check.Status] = append(answers[check.Status], check)
			if check.Status == review.CustomCheckCouldNotEvaluate && len(missing) == 0 {
				missing = append(missing, check.Reason)
			}
		}
		merged.UnitsFailed, merged.UnitsNotEvaluated = len(answers[review.CustomCheckFailed]), len(answers[review.CustomCheckCouldNotEvaluate])
		for _, left := range plan.LeftOut {
			count := left.Count(config.Matches)
			merged.FilesLeftOut += count
			if why := codebaseSourceNotReviewed[left.Reason]; why != "" && count > 0 {
				missing = append(missing, fmt.Sprintf("%d file%s it covers %s %s", count, initPlural(count), map[bool]string{true: "is", false: "are"}[count == 1], why))
			}
		}
		switch {
		case merged.UnitsFailed > 0:
			merged.Status = review.CustomCheckFailed
		case len(missing) > 0:
			merged.Status, merged.Reason = review.CustomCheckCouldNotEvaluate, strings.Join(missing, "; ")
			if !answered {
				merged.Reason = customChecksNotAnswered
			}
		case len(answers[review.CustomCheckInconclusive]) > 0:
			merged.Status = review.CustomCheckInconclusive
		case merged.Units > 0:
			merged.Status = review.CustomCheckPassed
		}
		if given := answers[merged.Status]; len(given) > 0 && merged.Status != review.CustomCheckCouldNotEvaluate {
			merged.Reason = given[0].Reason
			if merged.Status == review.CustomCheckPassed && len(given) > 1 {
				merged.Reason = fmt.Sprintf("each of the %d units it covers passed", len(given))
			}
			for _, check := range given {
				merged.Evidence = append(merged.Evidence, check.Evidence...)
			}
			merged.Evidence = merged.Evidence[:min(len(merged.Evidence), review.MaxCustomCheckEvidence)]
		}
		r.CustomChecks = append(r.CustomChecks, merged)
	}
}

// customCheck is the unit's answer to config, or why it has none.
func (u codebaseUnitWire) customCheck(config localreview.CustomCheckConfig) localreview.CustomCheck {
	if index := slices.IndexFunc(u.customChecks, func(check localreview.CustomCheck) bool { return check.Name == config.Name }); index >= 0 {
		check := u.customChecks[index]
		if check.Status == review.CustomCheckCouldNotEvaluate {
			check.Reason = u.ID + ": " + check.Reason
		}
		return check
	}
	reason := "the general review of " + u.ID + " did not finish"
	if slices.ContainsFunc(u.Members, func(m codebaseMemberWire) bool {
		return m.Member == memberLabel(review.ContextSpecialist{}) && m.RunStatus == "succeeded"
	}) {
		reason = u.ID + ": " + customChecksUnread
	}
	return localreview.CustomCheck{Name: config.Name, Mode: config.Mode, Status: review.CustomCheckCouldNotEvaluate, Reason: reason}
}

// customChecks are the checks as a review set holds them.
func (r codebaseReview) customChecks() []localreview.CustomCheck {
	var checks []localreview.CustomCheck
	for _, check := range r.CustomChecks {
		checks = append(checks, check.CustomCheck)
	}
	return checks
}

// notReviewedChecks words each check that covers files of HEAD but none
// under review, with its name and mode.
func (r codebaseReview) notReviewedChecks() [][3]string {
	var entries [][3]string
	for _, check := range r.CustomChecks {
		if check.Status == localreview.CustomCheckNotApplicable && check.FilesLeftOut > 0 {
			entries = append(entries, [3]string{check.Name, check.Mode, fmt.Sprintf("it covers only files left out of this review (%d)", check.FilesLeftOut)})
		}
	}
	return entries
}

func (r codebaseReview) customChecksText() string {
	text := strings.Join(localreview.CustomChecksText(r.customChecks()), "")
	for _, entry := range r.notReviewedChecks() {
		text += fmt.Sprintf("check: %s (%s): not applicable; %s\n", entry[0], entry[1], entry[2])
	}
	return text
}

func (r codebaseReview) customChecksMarkdown() string {
	if len(r.CustomChecks) == 0 {
		return ""
	}
	text := "\n" + localreview.CustomChecksMarkdown(r.customChecks())
	for index, entry := range r.notReviewedChecks() {
		if index == 0 && !slices.ContainsFunc(r.CustomChecks, func(check codebaseCustomCheckWire) bool { return check.Status != localreview.CustomCheckNotApplicable }) {
			text += "\n"
		}
		text += fmt.Sprintf("- %s (%s): **not applicable**. %s.\n", localreview.MarkdownCode(entry[0]), entry[1], localreview.MarkdownText(entry[2]))
	}
	return text
}
