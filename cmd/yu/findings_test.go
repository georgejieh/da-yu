package main

import (
	"bytes"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/georgejieh/da-yu/internal/fileauthority"
	"github.com/georgejieh/da-yu/internal/findingtrack"
	"github.com/georgejieh/da-yu/internal/reviewapp"
)

func runFindingsCommand(t *testing.T, checkout string, args ...string) (int, string, string) {
	t.Helper()
	t.Chdir(checkout)
	var stdout, stderr bytes.Buffer
	code := run(append([]string{"findings"}, args...), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestFindingsUsageErrors(t *testing.T) {
	folder := t.TempDir()
	long := strings.Repeat("x", 501)
	for _, args := range [][]string{
		{"mute", "F-3f9a2c71b0d4"},
		{"ignore", "F-3f9a2c71b0d4"},
		{"ignore", "F-3F9A2C71B0D4", "--reason", "fixture"},
		{"ignore", "F-3f9a2c71b0d", "--reason", "fixture"},
		{"ignore", "--reason", "fixture"},
		{"ignore", "F-3f9a2c71b0d4", "F-3f9a2c71b0d5", "--reason", "fixture"},
		{"ignore", "F-3f9a2c71b0d4", "--reason", "a", "--reason", "b"},
		{"ignore", "F-3f9a2c71b0d4", "--reason", "   "},
		{"ignore", "F-3f9a2c71b0d4", "--reason", long},
		{"ignore", "F-3f9a2c71b0d4", "--reason", "bell\a"},
		{"reopen"},
		{"reopen", "F-3f9a2c71b0d4", "--reason", "fixture"},
		{"reopen", "F-3f9a2c71b0d4", "--kind", "branch"},
		{"reopen", "F-3f9a2c71b0d4", "--kind", "change", "--kind", "codebase"},
		{"--kind", "change"},
		{"--all"},
	} {
		code, stdout, stderr := runFindingsCommand(t, folder, args...)
		if code != 2 || stdout != "" || !strings.Contains(stderr, "usage: yu findings") {
			t.Fatalf("%q: exit=%d\nstdout:\n%s\nstderr:\n%s", args, code, stdout, stderr)
		}
	}
	if code, stdout, _ := runFindingsCommand(t, folder, "--help"); code != 0 || !strings.HasPrefix(stdout, "usage: yu findings\n") {
		t.Fatalf("--help: exit=%d\n%s", code, stdout)
	}
	if code, _, stderr := runFindingsCommand(t, folder, "reopen", "F-3f9a2c71b0d4"); code != 2 || !strings.Contains(stderr, "not inside a Git checkout") {
		t.Fatalf("outside a checkout: exit=%d\n%s", code, stderr)
	}
}

// An ignored finding keeps its ignore in a later review, is listed apart,
// never blocks under any exit policy, and blocks again once reopened.
func TestAnIgnoredFindingStaysIgnoredAndNeverBlocks(t *testing.T) {
	checkout := latestChangeCheckout(t)
	latestChangeSetup(t, checkout)
	latestFixtureTransport(t)
	fakeBriefMasker(t)
	code, stdout, stderr := runReviewCommand(t, checkout)
	key := findingKeyLine.FindStringSubmatch(stdout)
	if code != 4 || key == nil {
		t.Fatalf("exit=%d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	if code, _, stderr := runFindingsCommand(t, checkout, "ignore", "F-000000000000", "--reason", "fixture"); code != 2 || !strings.Contains(stderr, "no tracked finding of this repository has the key F-000000000000") {
		t.Fatalf("unknown key: exit=%d\n%s", code, stderr)
	}
	if code, _, stderr := runFindingsCommand(t, checkout, "reopen", key[1]); code != 2 || !strings.Contains(stderr, "is not ignored") {
		t.Fatalf("reopen before an ignore: exit=%d\n%s", code, stderr)
	}
	code, stdout, stderr = runFindingsCommand(t, checkout, "ignore", "--reason", "test fixture "+localModelSecret, key[1])
	if code != 0 || !strings.Contains(stdout, "Ignored "+key[1]) {
		t.Fatalf("ignore: exit=%d\n%s%s", code, stdout, stderr)
	}
	content, err := readProtectedFile(filepath.Join(reviewStateFolderFor(t, checkout), findingsFileName), 1<<22)
	if err != nil || strings.Contains(string(content), localModelSecret) || !strings.Contains(string(content), `"state": "ignored"`) {
		t.Fatalf("the store: %v\n%s", err, content)
	}
	if code, stdout, _ := runFindingsCommand(t, checkout); code != 0 || !strings.Contains(stdout, "Ignored by you:\n  "+key[1]) || !strings.Contains(stdout, ": test fixture ***") {
		t.Fatalf("list: exit=%d\n%s", code, stdout)
	}
	// The saved review's brief follows the ignore made after it.
	if code, stdout, _ := runBriefCommand(t, checkout); code != 0 || strings.Contains(stdout, key[1]) || !strings.Contains(stdout, "\n1 finding you ignored is left out; `yu findings` lists it.\n") {
		t.Fatalf("brief: exit=%d\n%s", code, stdout)
	}
	if code, stdout, _ := runBriefCommand(t, checkout, "--finding", key[1]); code != 0 || !strings.Contains(stdout, key[1]) || !strings.Contains(stdout, "You ignored this finding") {
		t.Fatalf("brief of the finding: exit=%d\n%s", code, stdout)
	}

	for policy, want := range map[string]int{"default": 3, "findings": 0, "strict": 0, "always-zero": 0} {
		code, stdout, stderr := runReviewCommand(t, checkout, "--branch", "--exit-code-policy", policy)
		if code != want || findingKeyLine.MatchString(stdout) || !strings.Contains(stdout, "gnored by you") {
			t.Fatalf("%s: exit=%d, want %d\nstdout:\n%s\nstderr:\n%s", policy, code, want, stdout, stderr)
		}
	}
	if code, stdout, _ := runReviewCommand(t, checkout, "--branch", "--all"); code != 3 || !strings.Contains(stdout, key[1]) || !strings.Contains(stdout, "test fixture") {
		t.Fatalf("--all: exit=%d\n%s", code, stdout)
	}
	if code, stdout, _ := runReviewCommand(t, checkout, "--branch", "--format", "json"); code != 3 || !strings.Contains(stdout, `"ignored_findings":{"count":1,`) || !strings.Contains(stdout, `"key":"`+key[1]+`"`) {
		t.Fatalf("JSON: exit=%d\n%s", code, stdout)
	}
	if code, stdout, _ := runReviewCommand(t, checkout, "--branch", "--format", "sarif"); code != 3 || !strings.Contains(stdout, `"suppressions":[{"kind":"external","justification":"test fixture`) {
		t.Fatalf("SARIF: exit=%d\n%s", code, stdout)
	}

	if code, stdout, stderr := runFindingsCommand(t, checkout, "reopen", key[1]); code != 0 || !strings.Contains(stdout, "Reopened "+key[1]) {
		t.Fatalf("reopen: exit=%d\n%s%s", code, stdout, stderr)
	}
	if code, stdout, stderr := runReviewCommand(t, checkout, "--branch"); code != 4 || !strings.Contains(stdout, "\nkey: "+key[1]+"\n") {
		t.Fatalf("after the reopen: exit=%d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
}

// writeTrackedFile writes findings as the tracked findings file of folder.
func writeTrackedFile(t *testing.T, folder, file string, findings []findingtrack.Tracked) {
	t.Helper()
	encoded, err := findingtrack.Encode(findings, spendingTestNow)
	if err == nil {
		err = fileauthority.MkdirAllPrivate(folder)
	}
	if err == nil {
		err = fileauthority.ReplaceProtectedFile(t.Context(), filepath.Join(folder, file), encoded, findingtrack.MaxBytes, nil)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// trackedFixture is an open tracked finding last seen at spendingTestNow.
func trackedFixture(key, severity, path string, start, end uint32, title string) findingtrack.Tracked {
	seen := findingtrack.Seen{At: spendingTestNow, Commit: strings.Repeat("1", 40)}
	return findingtrack.Tracked{Key: key, State: findingtrack.StateOpen, Severity: severity, Category: "correctness", Title: title, Path: path, Side: findingtrack.SideHead,
		StartLine: start, EndLine: end, LinesHash: strings.Repeat("a", 64), FirstSeen: seen, LastSeen: seen}
}

// ignoredFixture is trackedFixture ignored at spendingTestNow for reason.
func ignoredFixture(key, severity, path string, start, end uint32, title, reason string) findingtrack.Tracked {
	value := trackedFixture(key, severity, path, start, end, title)
	value.State, value.Ignore = findingtrack.StateIgnored, &findingtrack.Ignore{At: spendingTestNow, Reason: reason, Severity: severity, LinesHash: value.LinesHash}
	return value
}

// stateFileBytes reads a file of the review state folder.
func stateFileBytes(t *testing.T, folder, file string) []byte {
	t.Helper()
	content, err := readProtectedFile(filepath.Join(folder, file), findingtrack.MaxBytes)
	if err != nil {
		t.Fatal(err)
	}
	return content
}

// trackedState is the state of the finding with key in a file of the review
// state folder, or empty.
func stateInFile(t *testing.T, folder, file, key string) string {
	t.Helper()
	tracked, err := readTrackedFindings(filepath.Join(folder, file))
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range tracked {
		if value.Key == key {
			return value.State
		}
	}
	return ""
}

// yu findings prints a change review's findings as it always has, then a
// codebase review's under headings of their kind, and yu state counts each
// kind as the list shows it. A codebase file that cannot be read does not
// stop the list of the other.
func TestFindingsListsBothKinds(t *testing.T) {
	checkout := latestChangeCheckout(t)
	latestChangeSetup(t, checkout)
	folder := reviewStateFolderFor(t, checkout)
	if code, stdout, stderr := runFindingsCommand(t, checkout); code != 0 || stdout != "No tracked findings yet; yu review adds them.\n" {
		t.Fatalf("no files: exit=%d\n%s%s", code, stdout, stderr)
	}
	writeTrackedFile(t, folder, findingsFileName, []findingtrack.Tracked{
		trackedFixture("F-000000000001", "high", "a.go", 1, 2, "An open finding"),
		ignoredFixture("F-000000000002", "medium", "a.go", 3, 3, "An ignored finding", "fixture"),
	})
	change := "Open:\n" +
		"  F-000000000001  high    a.go:1-2  An open finding\n" +
		"Ignored by you:\n" +
		"  F-000000000002  medium  a.go:3-3  An ignored finding\n" +
		"                  ignored 2026-11-13 at medium: fixture\n"
	if code, stdout, stderr := runFindingsCommand(t, checkout); code != 0 || stdout != change || stderr != "" {
		t.Fatalf("change findings only: exit=%d\n%s%s", code, stdout, stderr)
	}
	writeTrackedFile(t, folder, codebaseFindingsFileName, []findingtrack.Tracked{
		trackedFixture("F-000000000003", "low", "src/b.go", 5, 9, "A codebase finding"),
		ignoredFixture("F-000000000004", "high", "src/b.go", 12, 12, "Another codebase finding", "codebase fixture"),
	})
	both := change +
		"Codebase findings, open:\n" +
		"  F-000000000003  low     src/b.go:5-9  A codebase finding\n" +
		"Codebase findings, ignored by you:\n" +
		"  F-000000000004  high    src/b.go:12-12  Another codebase finding\n" +
		"                  ignored 2026-11-13 at high: codebase fixture\n"
	if code, stdout, stderr := runFindingsCommand(t, checkout); code != 0 || stdout != both || stderr != "" {
		t.Fatalf("both kinds: exit=%d\n%s%s", code, stdout, stderr)
	}
	code, stdout, _ := runStateCommand(t, checkout)
	for _, want := range []string{"\nTracked findings: 1 open, 1 ignored, 0 gone, 0 not reported, 0 no longer found (2 in all)\n", "\nCodebase findings: 1 open, 1 ignored, 0 gone, 0 not reported, 0 no longer found (2 in all)\n"} {
		if code != 0 || !strings.Contains(stdout, want) {
			t.Fatalf("yu state lacks %q: exit=%d\n%s", want, code, stdout)
		}
	}
	if err := fileauthority.ReplaceProtectedFile(t.Context(), filepath.Join(folder, codebaseFindingsFileName), []byte("{"), findingtrack.MaxBytes, nil); err != nil {
		t.Fatal(err)
	}
	if code, stdout, stderr := runFindingsCommand(t, checkout); code != 1 || stdout != change || !strings.Contains(stderr, initDisplayPath(filepath.Join(folder, codebaseFindingsFileName))+" cannot be read") {
		t.Fatalf("an unreadable codebase file: exit=%d\n%s%s", code, stdout, stderr)
	}
}

// A key is looked up in both files and only the file that holds it is
// written. A key of both kinds needs --kind, which then changes that kind's
// finding alone.
func TestFindingsIgnoresAndReopensEitherKind(t *testing.T) {
	checkout := latestChangeCheckout(t)
	latestChangeSetup(t, checkout)
	fakeBriefMasker(t)
	folder := reviewStateFolderFor(t, checkout)
	writeTrackedFile(t, folder, findingsFileName, []findingtrack.Tracked{trackedFixture("F-000000000001", "high", "a.go", 1, 2, "A change finding")})
	writeTrackedFile(t, folder, codebaseFindingsFileName, []findingtrack.Tracked{
		trackedFixture("F-000000000001", "high", "src/b.go", 5, 9, "A codebase finding with the same key"),
		trackedFixture("F-000000000003", "medium", "src/b.go", 12, 12, "A codebase finding"),
	})
	change, codebase := stateFileBytes(t, folder, findingsFileName), stateFileBytes(t, folder, codebaseFindingsFileName)
	unchanged := func(step, file string, want []byte) {
		t.Helper()
		if !bytes.Equal(stateFileBytes(t, folder, file), want) {
			t.Fatalf("%s changed %s", step, file)
		}
	}

	if code, stdout, stderr := runFindingsCommand(t, checkout, "ignore", "F-000000000003", "--reason", "fixture"); code != 0 || !strings.Contains(stdout, "Ignored F-000000000003") {
		t.Fatalf("ignore a codebase finding: exit=%d\n%s%s", code, stdout, stderr)
	}
	unchanged("ignoring a codebase finding", findingsFileName, change)
	if state := stateInFile(t, folder, codebaseFindingsFileName, "F-000000000003"); state != findingtrack.StateIgnored {
		t.Fatalf("the codebase finding is %s", state)
	}
	codebase = stateFileBytes(t, folder, codebaseFindingsFileName)

	for _, args := range [][]string{{"ignore", "F-000000000001", "--reason", "fixture"}, {"reopen", "F-000000000001"}} {
		if code, _, stderr := runFindingsCommand(t, checkout, args...); code != 2 || !strings.Contains(stderr, "F-000000000001 is the key of a change review's finding and of a codebase review's finding. Say which one with --kind change or --kind codebase.") {
			t.Fatalf("%q of both kinds: exit=%d\n%s", args, code, stderr)
		}
		unchanged("a key of both kinds", findingsFileName, change)
		unchanged("a key of both kinds", codebaseFindingsFileName, codebase)
	}
	if code, _, stderr := runFindingsCommand(t, checkout, "ignore", "F-0000000000ff", "--reason", "fixture"); code != 2 || !strings.Contains(stderr, "no tracked finding of this repository has the key F-0000000000ff.") {
		t.Fatalf("a key of neither kind: exit=%d\n%s", code, stderr)
	}
	if code, _, stderr := runFindingsCommand(t, checkout, "ignore", "F-000000000003", "--reason", "fixture", "--kind", "change"); code != 2 || !strings.Contains(stderr, "no tracked finding of this repository has the key F-000000000003.") {
		t.Fatalf("a codebase key given as a change one: exit=%d\n%s", code, stderr)
	}

	if code, stdout, stderr := runFindingsCommand(t, checkout, "ignore", "--kind", "codebase", "F-000000000001", "--reason", "fixture"); code != 0 || !strings.Contains(stdout, "Ignored F-000000000001") {
		t.Fatalf("ignore --kind codebase: exit=%d\n%s%s", code, stdout, stderr)
	}
	unchanged("ignore --kind codebase", findingsFileName, change)
	if state := stateInFile(t, folder, codebaseFindingsFileName, "F-000000000001"); state != findingtrack.StateIgnored {
		t.Fatalf("the codebase finding is %s", state)
	}
	if code, _, stderr := runFindingsCommand(t, checkout, "reopen", "F-000000000001", "--kind", "change"); code != 2 || !strings.Contains(stderr, "F-000000000001 is not ignored") {
		t.Fatalf("reopen --kind change: exit=%d\n%s", code, stderr)
	}
	codebase = stateFileBytes(t, folder, codebaseFindingsFileName)
	if code, stdout, stderr := runFindingsCommand(t, checkout, "ignore", "F-000000000001", "--kind", "change", "--reason", "fixture"); code != 0 || !strings.Contains(stdout, "Ignored F-000000000001") {
		t.Fatalf("ignore --kind change: exit=%d\n%s%s", code, stdout, stderr)
	}
	unchanged("ignore --kind change", codebaseFindingsFileName, codebase)
	if state := stateInFile(t, folder, findingsFileName, "F-000000000001"); state != findingtrack.StateIgnored {
		t.Fatalf("the change finding is %s", state)
	}
	change = stateFileBytes(t, folder, findingsFileName)
	if code, stdout, stderr := runFindingsCommand(t, checkout, "reopen", "F-000000000001", "--kind", "codebase"); code != 0 || !strings.Contains(stdout, "Reopened F-000000000001") {
		t.Fatalf("reopen --kind codebase: exit=%d\n%s%s", code, stdout, stderr)
	}
	unchanged("reopen --kind codebase", findingsFileName, change)
	if state := stateInFile(t, folder, codebaseFindingsFileName, "F-000000000001"); state != findingtrack.StateOpen {
		t.Fatalf("the reopened codebase finding is %s", state)
	}
}

// The terminal app and the web UI name the kind of the finding they change.
// A request without one that finds the key in both files is refused and
// changes neither, and a change finding is ignored and reopened while the
// codebase file cannot be read.
func TestServiceFindingsChangeTheKindAsked(t *testing.T) {
	checkout := latestChangeCheckout(t)
	latestChangeSetup(t, checkout)
	fakeBriefMasker(t)
	resolved, err := filepath.EvalSymlinks(checkout)
	if err != nil {
		t.Fatal(err)
	}
	folder := reviewStateFolderFor(t, checkout)
	writeTrackedFile(t, folder, findingsFileName, []findingtrack.Tracked{trackedFixture("F-000000000001", "high", "a.go", 1, 2, "A change finding")})
	writeTrackedFile(t, folder, codebaseFindingsFileName, []findingtrack.Tracked{
		trackedFixture("F-000000000001", "high", "src/b.go", 5, 9, "A codebase finding with the same key"),
		trackedFixture("F-000000000003", "medium", "src/b.go", 12, 12, "A codebase finding"),
	})
	const both, only = "F-000000000001", "F-000000000003"
	ignore := func(key, kind string) error {
		return serviceIgnore(t.Context(), resolved, reviewapp.IgnoreRequest{Key: key, Kind: kind, Reason: "fixture"})
	}
	reopen := func(key, kind string) error { return serviceReopen(t.Context(), resolved, key, kind) }
	states := func(step, key, change, codebase string) {
		t.Helper()
		if got := stateInFile(t, folder, codebaseFindingsFileName, key); got != codebase {
			t.Fatalf("%s: the codebase finding is %s", step, got)
		}
		if change == "" {
			return
		}
		if got := stateInFile(t, folder, findingsFileName, key); got != change {
			t.Fatalf("%s: the change finding is %s", step, got)
		}
	}
	change, codebase := stateFileBytes(t, folder, findingsFileName), stateFileBytes(t, folder, codebaseFindingsFileName)
	for name, err := range map[string]error{"ignore": ignore(both, ""), "reopen": reopen(both, "")} {
		if !errors.Is(err, reviewapp.ErrBothKinds) {
			t.Fatalf("%s a key of both kinds without a kind: %v", name, err)
		}
	}
	if !bytes.Equal(stateFileBytes(t, folder, findingsFileName), change) || !bytes.Equal(stateFileBytes(t, folder, codebaseFindingsFileName), codebase) {
		t.Fatal("a refused request changed a finding")
	}
	for _, step := range []struct {
		name             string
		err              func() error
		key              string
		change, codebase string
	}{
		{"ignore the codebase finding", func() error { return ignore(both, reviewapp.FindingKindCodebase) }, both, findingtrack.StateOpen, findingtrack.StateIgnored},
		{"ignore the change finding", func() error { return ignore(both, reviewapp.FindingKindChange) }, both, findingtrack.StateIgnored, findingtrack.StateIgnored},
		{"reopen the codebase finding", func() error { return reopen(both, reviewapp.FindingKindCodebase) }, both, findingtrack.StateIgnored, findingtrack.StateOpen},
		{"reopen the change finding", func() error { return reopen(both, reviewapp.FindingKindChange) }, both, findingtrack.StateOpen, findingtrack.StateOpen},
		{"ignore a key of one kind without a kind", func() error { return ignore(only, "") }, only, "", findingtrack.StateIgnored},
		{"reopen a key of one kind without a kind", func() error { return reopen(only, "") }, only, "", findingtrack.StateOpen},
	} {
		if err := step.err(); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		states(step.name, step.key, step.change, step.codebase)
	}
	if err := ignore(only, reviewapp.FindingKindChange); !errors.Is(err, reviewapp.ErrUnknownFinding) {
		t.Fatalf("a codebase key as a change one: %v", err)
	}
	if err := fileauthority.ReplaceProtectedFile(t.Context(), filepath.Join(folder, codebaseFindingsFileName), []byte("{"), findingtrack.MaxBytes, nil); err != nil {
		t.Fatal(err)
	}
	if err := ignore(both, reviewapp.FindingKindChange); err != nil || stateInFile(t, folder, findingsFileName, both) != findingtrack.StateIgnored {
		t.Fatalf("ignore a change key beside an unreadable codebase file: %v", err)
	}
	if err := reopen(both, reviewapp.FindingKindChange); err != nil || stateInFile(t, folder, findingsFileName, both) != findingtrack.StateOpen {
		t.Fatalf("reopen a change key beside an unreadable codebase file: %v", err)
	}
	if err := ignore(only, reviewapp.FindingKindCodebase); err == nil || errors.Is(err, reviewapp.ErrUnknownFinding) {
		t.Fatalf("a codebase key in an unreadable file: %v", err)
	}
}

// The ignored findings a home lists name their kind, newest first.
func TestAppIgnoresNameTheirKind(t *testing.T) {
	older, newer := ignoredFixture("F-000000000001", "high", "a.go", 1, 2, "A change finding", "fixture"), ignoredFixture("F-000000000001", "high", "src/b.go", 5, 9, "A codebase finding", "fixture")
	newer.Ignore.At = older.Ignore.At.Add(time.Hour)
	listed, more := appIgnores([]findingtrack.Tracked{older}, []findingtrack.Tracked{newer})
	if more != 0 || len(listed) != 2 || listed[0].Kind != reviewapp.FindingKindCodebase || listed[0].Path != "src/b.go" || listed[1].Kind != reviewapp.FindingKindChange || listed[1].Path != "a.go" {
		t.Fatalf("listed %+v", listed)
	}
}
