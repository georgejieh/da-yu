package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/georgejieh/da-yu/codebaseplan"
	"github.com/georgejieh/da-yu/internal/checksandbox"
	"github.com/georgejieh/da-yu/internal/evidence"
	"github.com/georgejieh/da-yu/internal/repochecks"
	"github.com/georgejieh/da-yu/internal/review"
	"github.com/georgejieh/da-yu/internal/scm"
	"github.com/georgejieh/da-yu/localreview"
)

const (
	codebaseChecksContract = "da-yu/codebase-review-checks"
	codebaseChecksVersion  = 1
	codebaseChecksName     = "check-results.json"
	// maxCodebaseCheckEntries bounds the failing results and the advisories a
	// report lists for one check, and maxCodebaseUnitEntries those kept for
	// one check and unit.
	maxCodebaseCheckEntries = 200
	maxCodebaseUnitEntries  = 32
	maxCodebaseCheckText    = 500
)

// runHeadChecks runs a tree's checks; tests replace it.
var runHeadChecks = repochecks.RunHead

// codebaseChecksRecord is check-results.json in the run folder: the results
// of the repository's checks at the head of a codebase review, as its report
// shows them, and the failing results each unit's finder receives. A
// continued review reads it and runs no checks.
type codebaseChecksRecord struct {
	Contract string                   `json:"contract"`
	Version  int                      `json:"schema_version"`
	Head     string                   `json:"head_revision_digest"`
	Config   string                   `json:"config_digest"`
	Checks   []codebaseCheckWire      `json:"checks"`
	Units    []codebaseUnitChecksWire `json:"units"`
}

// codebaseCheckWire is one check of the repository, run on HEAD in the
// sandbox. State is ran or could_not_run; Reason says why it could not run,
// or what to know about the results of one that ran. Tests counts the
// results on which its runs agree, Flaky the tests on which they do not.
type codebaseCheckWire struct {
	Name              string                     `json:"name"`
	State             string                     `json:"state"`
	Reason            string                     `json:"reason,omitempty"`
	Tests             int                        `json:"tests"`
	Flaky             int                        `json:"flaky"`
	Failing           []codebaseCheckFailureWire `json:"failing"`
	FailingOmitted    int                        `json:"failing_omitted,omitempty"`
	Advisories        []string                   `json:"advisories,omitempty"`
	AdvisoriesOmitted int                        `json:"advisories_omitted,omitempty"`
}

// codebaseCheckFailureWire is one failing result and the units whose finder
// received it; without any it names no file or package of a unit.
type codebaseCheckFailureWire struct {
	Text  string   `json:"text"`
	Units []string `json:"unit_ids,omitempty"`
}

type codebaseUnitChecksWire struct {
	Unit string                     `json:"unit_id"`
	Runs []codebaseUnitCheckRunWire `json:"runs"`
}

type codebaseUnitCheckRunWire struct {
	Name           string   `json:"name"`
	Failing        []string `json:"failing"`
	FailingOmitted int      `json:"failing_omitted,omitempty"`
}

// codebaseChecks returns the results of the repository's checks at the head
// of plan: those a stopped review kept in the run folder, or those of a run
// now, which it keeps there. A review canceled during the checks keeps
// nothing.
func codebaseChecks(ctx context.Context, objectsPath string, plan codebaseplan.Plan, config, folder string, stderr io.Writer) codebaseChecksRecord {
	file := filepath.Join(folder, codebaseChecksName)
	record, err := readCodebaseChecks(file, plan.Head.Digest(), config)
	switch {
	case err == nil:
		fmt.Fprintln(stderr, "The check results of the stopped review are used; no check runs again.")
		return record
	case !errors.Is(err, os.ErrNotExist):
		fmt.Fprintln(stderr, "The check results of the stopped review cannot be read, so the checks run again.")
	}
	fmt.Fprintln(stderr, "Running this repository's checks at HEAD in a sandbox (tests twice, linters once)...")
	progress := reviewProgressOf(ctx)
	progress.begin("Repository checks", true)
	checksandbox.SweepStale()
	report, err := headChecksReport(ctx, objectsPath, plan.Head)
	progress.end()
	if err != nil {
		report = repochecks.HeadReport{Results: []repochecks.HeadResult{{Name: "repository checks", Reason: err.Error()}}}
	}
	sayCheckLeftovers(stderr, report.Leftovers)
	if ctx.Err() != nil {
		return codebaseChecksRecord{}
	}
	record = assignCodebaseChecks(plan, config, report)
	fmt.Fprintln(stderr, "Repository checks: "+codebaseChecksText(record.Checks))
	if err := writeCodebaseRecord(ctx, file, record); err != nil {
		fmt.Fprintf(stderr, "The check results could not be kept (%v). If this review stops, continuing it runs the checks again.\n", err)
	}
	return record
}

func headChecksReport(ctx context.Context, objectsPath string, head evidence.RevisionIdentity) (repochecks.HeadReport, error) {
	var report repochecks.HeadReport
	err := withCommitTrees(ctx, objectsPath, []evidence.RevisionIdentity{head}, func(_ *scm.LocalGitObjectStore, trees []string) (err error) {
		report, err = runHeadChecks(ctx, repochecks.Input{HeadTree: trees[0], Limits: checksandbox.DefaultLimits(), Budget: repochecks.DefaultBudget})
		return err
	})
	return report, err
}

// readCodebaseChecks reads the check results at file strictly. Results of
// another head or configuration are refused, and so are those a request
// could not carry.
func readCodebaseChecks(file, head, config string) (codebaseChecksRecord, error) {
	var record codebaseChecksRecord
	if err := readCodebaseRecord(file, &record); err != nil {
		return codebaseChecksRecord{}, err
	}
	if record.Contract != codebaseChecksContract || record.Version != codebaseChecksVersion || record.Head != head || record.Config != config || record.Checks == nil ||
		slices.ContainsFunc(record.Checks, func(check codebaseCheckWire) bool {
			return check.State != review.CheckRunRan && check.State != review.CheckRunCouldNotRun
		}) {
		return codebaseChecksRecord{}, errors.New("invalid check results")
	}
	for _, unit := range record.Units {
		if _, err := record.unit(unit.Unit); err != nil {
			return codebaseChecksRecord{}, err
		}
	}
	return record, nil
}

// unit is what the finder of the unit id receives, the zero value for none.
func (r codebaseChecksRecord) unit(id string) (review.TargetCheckRuns, error) {
	var runs []review.TargetCheckRun
	for _, unit := range r.Units {
		if unit.Unit != id {
			continue
		}
		for _, run := range unit.Runs {
			runs = append(runs, review.TargetCheckRun(run))
		}
	}
	if len(runs) == 0 {
		return review.TargetCheckRuns{}, nil
	}
	return review.NewTargetCheckRuns(r.Head, runs)
}

// assignCodebaseChecks gives each failing result of report to the units it
// names: a diagnostic to the unit whose range holds its line, a Go test to
// each unit with a Go file in its package's folder, and any other result to
// each unit that holds the file whose path the result is. Paths are only
// compared with those of plan, so a check's output cannot name another file.
func assignCodebaseChecks(plan codebaseplan.Plan, config string, report repochecks.HeadReport) codebaseChecksRecord {
	record := codebaseChecksRecord{Contract: codebaseChecksContract, Version: codebaseChecksVersion, Head: plan.Head.Digest(), Config: config, Checks: []codebaseCheckWire{}, Units: []codebaseUnitChecksWire{}}
	units := newCodebaseUnitPaths(plan)
	runs := make([][]codebaseUnitCheckRunWire, len(plan.Units))
	for _, result := range report.Results {
		check := codebaseCheckWire{Name: codebaseCheckText(result.Name), State: review.CheckRunRan, Reason: codebaseCheckText(result.Reason), Tests: result.Tests, Flaky: result.Flaky, Failing: []codebaseCheckFailureWire{}}
		if !result.Ran {
			check.State = review.CheckRunCouldNotRun
		}
		for _, advisory := range result.Advisories {
			if len(check.Advisories) == maxCodebaseCheckEntries {
				check.AdvisoriesOmitted++
				continue
			}
			check.Advisories = append(check.Advisories, codebaseCheckText(advisory))
		}
		assigned := map[int]*codebaseUnitCheckRunWire{}
		for _, failure := range result.Failing {
			wire := codebaseCheckFailureWire{Text: codebaseCheckText(failure.Text)}
			for _, unit := range units.of(failure) {
				wire.Units = append(wire.Units, plan.Units[unit].ID)
				run := assigned[unit]
				if run == nil {
					run = &codebaseUnitCheckRunWire{Name: check.Name, Failing: []string{}}
					assigned[unit] = run
				}
				if len(run.Failing) == maxCodebaseUnitEntries {
					run.FailingOmitted++
					continue
				}
				run.Failing = append(run.Failing, wire.Text)
			}
			if len(check.Failing) == maxCodebaseCheckEntries {
				check.FailingOmitted++
				continue
			}
			check.Failing = append(check.Failing, wire)
		}
		for unit, run := range assigned {
			runs[unit] = append(runs[unit], *run)
		}
		record.Checks = append(record.Checks, check)
	}
	for index, unit := range plan.Units {
		if len(runs[index]) > 0 {
			record.Units = append(record.Units, codebaseUnitChecksWire{Unit: unit.ID, Runs: runs[index]})
		}
	}
	return record
}

// codebaseUnitPaths finds the units of a plan, by index, from a path or the
// folder of a Go package.
type codebaseUnitPaths struct {
	ranges   map[string][]codebaseUnitRange
	packages map[string][]int
}

type codebaseUnitRange struct{ unit, start, end int }

func newCodebaseUnitPaths(plan codebaseplan.Plan) codebaseUnitPaths {
	paths := codebaseUnitPaths{ranges: map[string][]codebaseUnitRange{}, packages: map[string][]int{}}
	for index, unit := range plan.Units {
		for _, r := range unit.Ranges {
			paths.ranges[r.Path] = append(paths.ranges[r.Path], codebaseUnitRange{index, r.StartLine, r.EndLine})
			if folder, ok := strings.CutSuffix(r.Path, ".go"); ok {
				folder = path.Dir(folder)
				paths.packages[folder] = append(paths.packages[folder], index)
			}
		}
	}
	return paths
}

// of returns the units failure names, in plan order.
func (p codebaseUnitPaths) of(failure repochecks.Failure) []int {
	var units []int
	switch {
	case failure.Package != "":
		units = slices.Clone(p.packages[failure.Package])
	case failure.Path != "":
		for _, r := range p.ranges[failure.Path] {
			if r.start <= failure.Line && failure.Line <= r.end {
				units = append(units, r.unit)
			}
		}
	default:
		for _, r := range p.ranges[failure.Text] {
			units = append(units, r.unit)
		}
	}
	slices.Sort(units)
	return slices.Compact(units)
}

// codebaseCheckText is text of a check as a report and a request show it:
// the home folder as ~, control and format characters replaced, and cut.
func codebaseCheckText(text string) string {
	return terminalText(withoutHomeFolder(text), maxCodebaseCheckText)
}

// codebaseChecksText says how many checks ran, what they found, and why the
// others could not run.
func codebaseChecksText(checks []codebaseCheckWire) string {
	if len(checks) == 0 {
		return "no checks apply to this repository"
	}
	ran, failing, flaky, advisories := 0, 0, 0, 0
	var skipped []string
	for _, check := range checks {
		if check.State != review.CheckRunRan {
			skipped = append(skipped, check.Name+": "+check.Reason)
			continue
		}
		ran++
		failing += len(check.Failing) + check.FailingOmitted
		flaky += check.Flaky
		advisories += len(check.Advisories) + check.AdvisoriesOmitted
	}
	text := fmt.Sprintf("ran %d of %d checks at HEAD in the sandbox: %d failing, %d flaky dropped", ran, len(checks), failing, flaky)
	if advisories > 0 {
		text += fmt.Sprintf(", %d known advisor%s in locked packages", advisories, map[bool]string{true: "y", false: "ies"}[advisories == 1])
	}
	if len(skipped) > 0 {
		text += fmt.Sprintf(", %d could not run (%s)", len(skipped), strings.Join(skipped, "; "))
	}
	return text
}

// codebaseChecksEntries lists what the checks found at HEAD, each entry with
// the name of its check: the failing results with the units whose reviewers
// received them, the known advisories, and what to know about a check that
// ran.
func codebaseChecksEntries(checks []codebaseCheckWire) [][2]string {
	var entries [][2]string
	add := func(check codebaseCheckWire, text string) { entries = append(entries, [2]string{check.Name, text}) }
	for _, check := range checks {
		for _, failure := range check.Failing {
			where := "in no reviewed unit"
			if len(failure.Units) > 0 {
				where = "in " + strings.Join(failure.Units, ", ")
			}
			add(check, "failing: "+failure.Text+" ("+where+")")
		}
		if check.FailingOmitted > 0 {
			add(check, fmt.Sprintf("%d more failing, not listed", check.FailingOmitted))
		}
		for _, advisory := range check.Advisories {
			add(check, "known advisory: "+advisory)
		}
		if check.AdvisoriesOmitted > 0 {
			add(check, fmt.Sprintf("%d more known advisories, not listed", check.AdvisoriesOmitted))
		}
		if check.State == review.CheckRunRan && check.Reason != "" {
			add(check, "note: "+check.Reason)
		}
	}
	return entries
}

// codebaseChecksMarkdown is the report's section on what the checks found,
// or "" when they found nothing or did not run.
func codebaseChecksMarkdown(checks []codebaseCheckWire) string {
	entries := codebaseChecksEntries(checks)
	if len(entries) == 0 {
		return ""
	}
	var text strings.Builder
	text.WriteString("\n### Repository checks at HEAD\n\nFrom the repository's own checks, run in a sandbox. They do not change the status or the exit code.\n\n")
	for _, entry := range entries {
		fmt.Fprintf(&text, "- %s: %s\n", localreview.MarkdownCode(entry[0]), localreview.MarkdownText(entry[1]))
	}
	return text.String()
}
