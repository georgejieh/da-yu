package codebaseplan

import (
	"fmt"
	"strings"
	"unicode"

	"github.com/georgejieh/da-yu/spending"
)

// leftOutWords words each reason a file is left out in an estimate.
var leftOutWords = map[string]string{
	ReasonPath:       "outside the folder",
	ReasonIgnored:    "ignored by .da-yu/ignore",
	ReasonVendored:   "vendored",
	ReasonGenerated:  "generated",
	ReasonTest:       "test files (context only)",
	ReasonNotSource:  "not source code",
	ReasonPathFilter: "excluded by paths.exclude",
	ReasonUnnameable: "with paths a review cannot name",
	ReasonNotText:    "not text",
	ReasonUnreadable: "unreadable",
	ReasonFileSize:   "too large",
	ReasonReadLimit:  "past the read limit",
	ReasonUnitCap:    "past the unit limit (--max-units)",
}

// EstimateLines is the text shown before work on plan starts: what plan
// covers, the estimate of view, whose Subject it sets, and what plan
// leaves out by reason.
func EstimateLines(plan Plan, view spending.EstimateView) []string {
	view.Subject = plan.subject()
	lines := view.Lines()
	if text := LeftOutText(plan.LeftOut); text != "" {
		lines = append(lines, "Left out: "+text+".")
	}
	return lines
}

// LeftOutText words the files left out by reason, in the order a plan lists
// the reasons, such as "12 generated, 3 test files (context only)"; it is
// empty when none is.
func LeftOutText(leftOut []LeftOut) string {
	files := map[string]int{}
	for _, left := range leftOut {
		files[left.Reason] += left.Files
	}
	var parts []string
	for _, reason := range reasons {
		if files[reason] > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", files[reason], leftOutWords[reason]))
		}
	}
	return strings.Join(parts, ", ")
}

// subject says what plan covers: "Whole codebase at 4c1d2e9a7b3f: 431
// source files in 57 units, plus repository configuration."
func (p Plan) subject() string {
	where := "Whole codebase"
	if p.Path != "" && p.Path != "." {
		where = strings.Map(func(r rune) rune {
			if unicode.IsControl(r) || unicode.In(r, unicode.Cf) {
				return '?'
			}
			return r
		}, p.Path)
	}
	head := p.Head.Digest()
	head = head[:min(len(head), 12)]
	files, config := map[string]bool{}, false
	for _, unit := range p.Units {
		if unit.Config {
			config = true
			continue
		}
		for _, r := range unit.Ranges {
			files[r.Path] = true
		}
	}
	text := fmt.Sprintf("%s at %s: %d source file%s in %d unit%s", where, head, len(files), plural(len(files)), len(p.Units), plural(len(p.Units)))
	if config {
		text += ", plus repository configuration"
	}
	return text + "."
}

func plural(count int) string {
	if count == 1 {
		return ""
	}
	return "s"
}
