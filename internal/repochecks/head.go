package repochecks

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/georgejieh/da-yu/internal/checksandbox"
)

// maxFileArgumentBytes bounds the file names of one command, below the
// 32,767 characters of a Windows command line.
const maxFileArgumentBytes = 24 << 10

// HeadResult is one check's outcome on one commit.
type HeadResult struct {
	Name string
	// Ran is false when the check could not run; Reason then says why. For a
	// check that ran, Reason says what to know about its results, or "".
	Ran    bool
	Reason string
	// Tests counts the results on which the runs agree, and Flaky the tests
	// on which they do not.
	Tests, Flaky int
	Failing      []Failure
	// Advisories are the known advisories of the locked package versions,
	// without those an osv-scanner.toml of the tree ignores.
	Advisories []string
}

// Failure is a result that failed in every run.
type Failure struct {
	Text string
	// Path and Line are where a diagnostic is, relative to the tree root,
	// and Package the folder of a failing Go test's package. A failure that
	// names neither has them empty.
	Path    string
	Line    int
	Package string
}

// HeadReport is the outcome of every check detected in one tree.
type HeadReport struct {
	Results []HeadResult
	// Leftovers are the scratch folders that runs could not remove.
	Leftovers []string
}

// RunHead runs every check of the whole head tree on that tree alone, tests
// twice and linters once. It does not read input's BaseTree and Scope.
func RunHead(ctx context.Context, input Input) (HeadReport, error) {
	return runHeadWith(ctx, input, realHost())
}

func runHeadWith(ctx context.Context, input Input, machine host) (HeadReport, error) {
	files, err := listFiles(input.HeadTree)
	if err != nil {
		return HeadReport{}, fmt.Errorf("the tree cannot be read: %w", err)
	}
	checks, err := detect(input.HeadTree, Scope{Changed: files, Whole: true})
	if err != nil {
		return HeadReport{}, fmt.Errorf("the tree cannot be read: %w", err)
	}
	if input.Runner == nil {
		input.Runner = checksandbox.Run
	}
	if input.Budget <= 0 {
		input.Budget = DefaultBudget
	}
	ctx, cancel := context.WithTimeout(ctx, input.Budget)
	defer cancel()
	trees := newTrees(input.HeadTree, input.HeadTree)
	packages := goPackages(input.HeadTree, files)
	var report HeadReport
	input.Runner = withoutScratchPath(collectLeftovers(input.Runner, &report.Leftovers))
	seeds := &goSeeds{homes: map[string]string{}}
	defer seeds.close()
	for _, check := range checks {
		report.Results = append(report.Results, runHeadCheck(ctx, machine, input, check.check, trees, packages, seeds))
	}
	return report, nil
}

func runHeadCheck(ctx context.Context, machine host, input Input, check Check, trees trees, packages map[string]string, seeds *goSeeds) HeadResult {
	result := HeadResult{Name: check.Name}
	var advisories Result
	spec, reason := sandboxSpec(ctx, machine, input.Limits, check, trees, seeds)
	if reason == "" && check.Format == FormatAdvisories {
		reason = withAdvisoryDatabase(machine, &check, &spec, &advisories)
	}
	if reason != "" {
		result.Reason = reason
		return result
	}
	runs, all, problem := runBatches(ctx, input.Runner, spec, check, trees)
	switch {
	case problem != nil && problem.headFailure != "" && check.Format != FormatAdvisories:
		result.Ran, result.Tests = true, 1
		result.Failing = []Failure{{Text: check.Name + " (" + problem.headFailure + ")"}}
		return result
	case problem != nil:
		result.Reason = problem.text
		return result
	}
	result.Ran = true
	if check.Format == FormatAdvisories {
		side := sideRun{runs, all}
		withAdvisoryConfigs(&advisories, check, Scope{}, trees.head, [2]sideRun{side, side})
		result.Reason = advisoryRemarks(advisories)
	}
	outcomes, flaky := stable(runs)
	result.Tests, result.Flaky = len(outcomes), len(flaky)
	for id, outcome := range outcomes {
		if outcome != Fail {
			continue
		}
		if check.Format == FormatAdvisories {
			result.Advisories = append(result.Advisories, id)
			continue
		}
		failure := Failure{Text: id}
		if line, ok := all.located[id]; ok {
			failure = locatedFailure(line)
		} else if check.Format == FormatGoJSON {
			failure.Package = goPackageFolder(packages, id)
		}
		result.Failing = append(result.Failing, failure)
	}
	slices.Sort(result.Advisories)
	slices.SortFunc(result.Failing, func(a, b Failure) int {
		return cmp.Or(strings.Compare(a.Path, b.Path), cmp.Compare(a.Line, b.Line), strings.Compare(a.Text, b.Text))
	})
	result.Failing = slices.Compact(result.Failing)
	return result
}

// advisoryRemarks names the osv-scanner.toml files that were not used and a
// database past AdvisoryDatabaseMaxAge.
func advisoryRemarks(result Result) string {
	var remarks []string
	for _, config := range result.AdvisoryConfigs {
		remarks = append(remarks, config.File+" was not used: "+config.NotUsed)
	}
	if result.DatabaseAge > AdvisoryDatabaseMaxAge {
		remarks = append(remarks, fmt.Sprintf("the advisory database is %d days old; run yu checks advisories update", int(result.DatabaseAge/(24*time.Hour))))
	}
	return strings.Join(remarks, "; ")
}

// runBatches runs the check on the head tree once for each batch of its
// files and joins the results.
func runBatches(ctx context.Context, runner Runner, spec checksandbox.Spec, check Check, trees trees) ([2]map[string]Outcome, *parsed, *problem) {
	joined := [2]*parsed{newParsed(), newParsed()}
	all := newParsed()
	all.located, all.advisories = map[string]string{}, map[string]Advisory{}
	for _, files := range fileBatches(check) {
		batch := check
		batch.Packages = files
		runs, last, problem := runSide(ctx, runner, spec, batch, trees, trees.head)
		if problem != nil {
			return [2]map[string]Outcome{}, nil, problem
		}
		for index, run := range runs {
			for id, outcome := range run {
				joined[index].record(id, outcome)
			}
			if joined[index].overflow {
				return [2]map[string]Outcome{}, nil, errTooMany
			}
		}
		for id, line := range last.located {
			all.located[id] = line
		}
		for id, advisory := range last.advisories {
			all.advisories[id] = advisory
		}
	}
	return [2]map[string]Outcome{joined[0].tests, joined[1].tests}, all, nil
}

var errTooMany = &problem{text: fmt.Sprintf("it reported more than %d results", maxRunResults)}

// fileBatches splits the check's files so that each batch's arguments stay
// within maxFileArgumentBytes. A check without files is one batch.
func fileBatches(check Check) [][]string {
	batches, size := [][]string{nil}, 0
	for _, file := range check.Packages {
		// Two quotes and a space may be added to each argument.
		length := len(check.FileFlag) + len(file) + 3
		if size > 0 && size+length > maxFileArgumentBytes {
			batches, size = append(batches, nil), 0
		}
		batches[len(batches)-1] = append(batches[len(batches)-1], file)
		size += length
	}
	return batches
}

// withoutScratchPath wraps run to take the path of the run's scratch folder,
// which differs between runs, out of its output: a file of the tree is then
// below /work, as in the Linux sandbox.
func withoutScratchPath(run Runner) Runner {
	return func(ctx context.Context, spec checksandbox.Spec) (checksandbox.Result, error) {
		result, err := run(ctx, spec)
		scratch := filepath.Dir(result.Work)
		if result.Work == "" || filepath.Dir(scratch) == scratch {
			return result, err
		}
		escaped, _ := json.Marshal(scratch)
		forms := []string{scratch, filepath.ToSlash(scratch), strings.Trim(string(escaped), `"`)}
		clean := func(output []byte) []byte {
			for _, form := range forms {
				output = bytes.ReplaceAll(output, []byte(form), nil)
			}
			return output
		}
		result.Stdout, result.Stderr = clean(result.Stdout), clean(result.Stderr)
		if result.Report != nil {
			result.Report = clean(result.Report)
		}
		for index, report := range result.ExtraReports {
			if report != nil {
				result.ExtraReports[index] = clean(report)
			}
		}
		result.Work = "/" + filepath.Base(result.Work)
		return result, err
	}
}

var locatedLine = regexp.MustCompile(`^(.+?):(\d+): `)

// locatedFailure reads a diagnostic's "path:line: message" form.
func locatedFailure(text string) Failure {
	match := locatedLine.FindStringSubmatch(text)
	if match == nil {
		return Failure{Text: text}
	}
	line, _ := strconv.Atoi(match[2])
	return Failure{Text: text, Path: match[1], Line: line}
}

// goPackages maps the import path of each Go package in tree to its folder.
func goPackages(tree string, files []string) map[string]string {
	modules := map[string]string{}
	var folders []string
	for _, file := range files {
		if path.Base(file) == "go.mod" {
			folder := path.Dir(file)
			modules[folder] = goModulePath(tree, folder)
			folders = append(folders, folder)
		}
	}
	// Deepest first, with the root, whose name is as long as a one-letter
	// folder's, last.
	slices.SortFunc(folders, func(a, b string) int {
		return cmp.Compare(len(strings.TrimPrefix(b, ".")), len(strings.TrimPrefix(a, ".")))
	})
	packages := map[string]string{}
	for _, file := range files {
		if !strings.HasSuffix(file, ".go") {
			continue
		}
		folder := path.Dir(file)
		if module, ok := nearest(folders, file); ok && modules[module] != "" {
			packages[path.Join(modules[module], packagePattern(module, folder))] = folder
		}
	}
	return packages
}

// goPackageFolder is the folder of the package whose test or build result id
// names, or "".
func goPackageFolder(packages map[string]string, id string) string {
	best, folder := -1, ""
	for name, candidate := range packages {
		if len(name) > best && (id == name || strings.HasPrefix(id, name+".")) {
			best, folder = len(name), candidate
		}
	}
	return folder
}
