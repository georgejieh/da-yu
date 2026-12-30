package repochecks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/georgejieh/da-yu/internal/checksandbox"
)

// runHeadOn runs the checks of a tree holding files, answered by answers
// with the number of earlier runs of the same command.
func runHeadOn(t *testing.T, machine host, files map[string]string, budget time.Duration, answers func(attempt int, spec checksandbox.Spec) (checksandbox.Result, error)) HeadReport {
	t.Helper()
	calls := map[string]int{}
	report, err := runHeadWith(context.Background(), Input{HeadTree: writeTree(t, files), Limits: checksandbox.DefaultLimits(), Budget: budget,
		Runner: func(_ context.Context, spec checksandbox.Spec) (checksandbox.Result, error) {
			key := strings.Join(spec.Args, " ")
			calls[key]++
			return answers(calls[key]-1, spec)
		}}, machine)
	if err != nil {
		t.Fatal(err)
	}
	return report
}

var headGoFiles = map[string]string{"go.mod": "module m\n", "a/a.go": "package a", "a.b/b.go": "package b", "tools/go.mod": "module m/tools\n", "tools/x/x.go": "package x"}

// Go tests run over the whole module, a result counts as failing only when
// both runs agree, and each failing test names its package's folder.
func TestRunHeadKeepsFailuresOfBothRuns(t *testing.T) {
	event := func(pack, test, action string) string {
		return fmt.Sprintf(`{"Action":%q,"Package":%q,"Test":%q}`+"\n", action, pack, test)
	}
	var commands []string
	report := runHeadOn(t, fakeHost(t), headGoFiles, 0, func(attempt int, spec checksandbox.Spec) (checksandbox.Result, error) {
		commands = append(commands, strings.Join(spec.Args[1:], " "))
		if spec.Args[1] != "test" || strings.HasSuffix(filepath.ToSlash(spec.Dir), "tools") {
			return checksandbox.Result{}, nil
		}
		flaky := []string{"pass", "fail"}[attempt%2]
		return checksandbox.Result{ExitCode: 1, Stdout: []byte(event("m/a", "TestBroken", "fail") + event("m/a.b", "TestDotted", "fail") + event("m/a", "TestFlaky", flaky) + event("m/a", "TestGood", "pass"))}, nil
	})
	var test HeadResult
	for _, result := range report.Results {
		if !result.Ran && result.Name != "osv-scanner" {
			t.Fatalf("result %+v", result)
		}
		if len(result.Failing) > 0 {
			test = result
		}
	}
	want := []Failure{{Text: "m/a.TestBroken", Package: "a"}, {Text: "m/a.b.TestDotted", Package: "a.b"}}
	if !reflect.DeepEqual(test.Failing, want) || test.Tests != 3 || test.Flaky != 1 {
		t.Fatalf("result %+v", test)
	}
	if !slices.ContainsFunc(commands, func(command string) bool { return strings.HasSuffix(command, "./...") }) {
		t.Fatalf("commands %q", commands)
	}
}

// The scratch folder differs between runs. An output that names it is the
// same failure in both, and a diagnostic is relative to the tree.
func TestRunHeadTakesTheScratchPathOut(t *testing.T) {
	report := runHeadOn(t, fakeHost(t), map[string]string{"go.mod": "module m\n", "a/a.go": "package a"}, 0, func(attempt int, spec checksandbox.Spec) (checksandbox.Result, error) {
		scratch := filepath.Join(t.TempDir(), fmt.Sprintf("run-%d", attempt))
		work := filepath.Join(scratch, "work")
		if spec.Args[1] == "vet" {
			return checksandbox.Result{ExitCode: 1, Stderr: []byte(filepath.Join(work, "a", "a.go") + ":3:2: bad " + filepath.Join(scratch, "home") + "\n"), Work: work}, nil
		}
		name, _ := json.Marshal("TestPath/" + work + "/x")
		return checksandbox.Result{ExitCode: 1, Stdout: []byte(`{"Action":"fail","Package":"m/a","Test":` + string(name) + `}`), Work: work}, nil
	})
	if got := report.Results[0]; !got.Ran || got.Flaky != 0 || len(got.Failing) != 1 || strings.Contains(got.Failing[0].Text, "run-") || got.Failing[0].Package != "a" {
		t.Fatalf("go test %+v", got)
	}
	if got := report.Results[1]; !got.Ran || len(got.Failing) != 1 || got.Failing[0].Path != "a/a.go" || got.Failing[0].Line != 3 || strings.Contains(got.Failing[0].Text, "run-") {
		t.Fatalf("go vet %+v", got)
	}
}

// A check that fails without a failing test is one failing result without a
// file, and one that cannot run says why.
func TestRunHeadReportsAFailureOfTheWholeCheck(t *testing.T) {
	report := runHeadOn(t, fakeHost(t), map[string]string{"go.mod": "module m\n", "a/a.go": "package a"}, 0, func(_ int, spec checksandbox.Spec) (checksandbox.Result, error) {
		if spec.Args[1] == "vet" {
			return checksandbox.Result{}, errors.New("no sandbox")
		}
		return checksandbox.Result{ExitCode: 1, Stdout: goEvents(map[string]string{"TestA": "pass"})}, nil
	})
	if got := report.Results[0]; !got.Ran || len(got.Failing) != 1 || !strings.HasSuffix(got.Failing[0].Text, " (exit status)") || got.Failing[0].Path != "" || got.Failing[0].Package != "" {
		t.Fatalf("go test %+v", got)
	}
	if got := report.Results[1]; got.Ran || got.Reason == "" || len(got.Failing) != 0 {
		t.Fatalf("go vet %+v", got)
	}
}

// The budget bounds all checks together.
func TestRunHeadStopsAtTheBudget(t *testing.T) {
	report, err := runHeadWith(context.Background(), Input{HeadTree: writeTree(t, map[string]string{"go.mod": "module m\n", "a/a.go": "package a"}), Limits: checksandbox.DefaultLimits(), Budget: time.Millisecond,
		Runner: func(ctx context.Context, _ checksandbox.Spec) (checksandbox.Result, error) {
			<-ctx.Done()
			return checksandbox.Result{}, ctx.Err()
		}}, fakeHost(t))
	if err != nil || len(report.Results) < 2 {
		t.Fatalf("%+v, %v", report, err)
	}
	for _, result := range report.Results {
		if result.Ran || result.Reason == "" {
			t.Fatalf("result %+v", result)
		}
	}
}

func TestFileBatchesStayBelowTheCommandLineLimit(t *testing.T) {
	var files []string
	for i := range 3000 {
		files = append(files, fmt.Sprintf("folder/of/some/files/file_%04d.py", i))
	}
	batches := fileBatches(Check{Packages: files})
	if len(batches) < 2 || !slices.Equal(slices.Concat(batches...), files) {
		t.Fatalf("%d batches", len(batches))
	}
	for _, batch := range batches {
		if size := len(strings.Join(batch, `" "`)); size > maxFileArgumentBytes {
			t.Fatalf("a batch of %d bytes", size)
		}
	}
	if batches := fileBatches(Check{}); len(batches) != 1 || batches[0] != nil {
		t.Fatalf("batches %v", batches)
	}
}

// ESLint checks the whole tree in one run, not a list of its files.
func TestRunHeadRunsALinterOnTheWholeTree(t *testing.T) {
	var last []string
	runHeadOn(t, fakeHost(t), map[string]string{"eslint.config.js": "", "a.js": "", "b.js": ""}, 0, func(_ int, spec checksandbox.Spec) (checksandbox.Result, error) {
		last = append(last, spec.Args[len(spec.Args)-1])
		return checksandbox.Result{Stdout: []byte("[]")}, nil
	})
	if !slices.Equal(last, []string{"."}) {
		t.Fatalf("last arguments %q", last)
	}
}

// The results of a linter's batches are joined.
func TestRunHeadJoinsTheBatchesOfALinter(t *testing.T) {
	files := map[string]string{}
	for i := range 900 {
		files[fmt.Sprintf("folder_with_a_long_name/script_with_a_long_name_%04d.sh", i)] = ""
	}
	runs := 0
	report := runHeadOn(t, fakeHost(t), files, 0, func(_ int, spec checksandbox.Spec) (checksandbox.Result, error) {
		last := filepath.ToSlash(spec.Args[len(spec.Args)-1])
		if !strings.HasSuffix(last, ".sh") {
			return checksandbox.Result{}, nil
		}
		runs++
		return checksandbox.Result{ExitCode: 1, Stdout: []byte(last + ":1:1: warning: x is unused [SC2034]\n")}, nil
	})
	index := slices.IndexFunc(report.Results, func(result HeadResult) bool { return strings.HasPrefix(result.Name, "shellcheck") })
	if index < 0 || runs < 2 || !report.Results[index].Ran || len(report.Results[index].Failing) != runs {
		t.Fatalf("%d runs, %+v", runs, report.Results)
	}
}

// Advisories are listed apart from failing results, without those an
// osv-scanner.toml of the head tree ignores.
func TestRunHeadListsAdvisoriesWithTheIgnoresOfHead(t *testing.T) {
	answers := func(int, checksandbox.Spec) (checksandbox.Result, error) {
		return checksandbox.Result{ExitCode: 1, Stdout: osvFixture(t), Work: sandboxWork}, nil
	}
	machine := advisoryHost(t, advisoryDatabase(t, 10*24*time.Hour, "npm"))
	files := map[string]string{"package-lock.json": "{}", "osv-scanner.toml": "[[IgnoredVulns]]\nid = \"GHSA-xvch-5gv4-984h\"\nreason = \"not reachable\"\n"}
	report := runHeadOn(t, machine, files, 0, answers)
	index := slices.IndexFunc(report.Results, func(result HeadResult) bool { return len(result.Advisories) > 0 })
	if index < 0 {
		t.Fatalf("results %+v", report.Results)
	}
	got := report.Results[index]
	want := []string{"package-lock.json: lodash 4.17.20: GHSA-29mw-wpgm-hmr9 (fixed in 4.17.21)", "package-lock.json: lodash 4.17.20: GHSA-35jh-r3h4-6jhm (fixed in 4.17.21)"}
	if !got.Ran || !slices.Equal(got.Advisories, want) || len(got.Failing) != 0 || got.Reason != "the advisory database is 10 days old; run yu checks advisories update" {
		t.Fatalf("result %+v", got)
	}
}
