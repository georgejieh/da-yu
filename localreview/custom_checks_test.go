package localreview

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/georgejieh/da-yu/internal/evidence"
	"github.com/georgejieh/da-yu/internal/review"
)

// customCheckConfigs are a check whose glob matches the fixture's added
// migration 1.sql and one whose glob matches nothing the change touches.
func customCheckConfigs(mode string) []CustomCheckConfig {
	return []CustomCheckConfig{
		{Name: "migration-rollback", Mode: mode, Paths: []string{"*.sql"}, Text: "Each migration has a down step."},
		{Name: "docs-updated", Mode: CustomCheckModeWarning, Paths: []string{"docs/**"}, Text: "The docs describe the change."},
	}
}

// customCheckRun reviews the fixture change, which adds 1.sql, with no
// candidates and the given checks, then asks about them with refusal, the
// verifier answering with answer.
func customCheckRun(t *testing.T, name string, checks []CustomCheckConfig, refusal string, answer func(rmModelPacket) []any) (Result, []CustomCheck, *rmModelFixture) {
	t.Helper()
	return customCheckRunOn(t, name, customCheckTrees{}, checks, refusal, answer)
}

// customCheckTrees are the files of a custom checks run besides the
// fixture's: those the base and the head hold, the head always adding 1.sql,
// those of a policy tree when policy is not nil, and, when changed is not
// nil, the changed files the checks apply to.
type customCheckTrees struct {
	base, head, policy map[string][]byte
	changed            []ChangedFile
}

// customCheckRunOn is customCheckRun with trees.
func customCheckRunOn(t *testing.T, name string, trees customCheckTrees, checks []CustomCheckConfig, refusal string, answer func(rmModelPacket) []any) (Result, []CustomCheck, *rmModelFixture) {
	t.Helper()
	head := map[string][]byte{"1.sql": []byte("CREATE TABLE t (id int);\n")}
	maps.Copy(head, trees.head)
	f := newRmModelFixture(t, rmModelFixtureOptions{generationMode: "empty", extraBase: trees.base, extraHead: head})
	f.verification.customChecks = answer
	options := rmOptions(t, f, rmNewClock())
	options.CustomChecks = checks
	if trees.policy != nil {
		tree := rmWriteTree(t, f.objects, evidence.RevisionAlgorithmSHA1, trees.policy)
		commit := rmWriteObject(t, f.objects, evidence.RevisionAlgorithmSHA1, "commit", []byte("tree "+tree+"\nauthor A <a@example.com> 0 +0000\ncommitter A <a@example.com> 0 +0000\n\npolicy\n"))
		policy, err := evidence.NewRevisionIdentity(evidence.RevisionKindGitCommit, evidence.RevisionAlgorithmSHA1, commit)
		if err != nil {
			t.Fatal(err)
		}
		options.ArtifactCapacity, options.PolicyTree = 1024, policy
	}
	s := rmSession(t, options)
	prepared := rmPrepare(t, s, f, "custom-checks-"+name)
	if _, err := s.Run(context.Background(), prepared); err != nil {
		t.Fatal(err)
	}
	result, outcomes, err := s.EvaluateCustomChecks(context.Background(), prepared, refusal, trees.changed)
	if err != nil {
		t.Fatal(err)
	}
	return WithCustomChecks(result, outcomes), outcomes, f
}

// customChecksAsked is the custom_checks requests the verifier received.
func customChecksAsked(f *rmModelFixture) []rmModelPacket {
	_, captures := f.verification.snapshot()
	var asked []rmModelPacket
	for _, capture := range captures {
		if capture.Packet.Task == "custom_checks" {
			asked = append(asked, capture.Packet)
		}
	}
	return asked
}

// migrationSource is the source ID of 1.sql in a custom_checks request.
func migrationSource(packet rmModelPacket) string {
	for _, source := range packet.Sources {
		if source.Path == "1.sql" {
			return source.ID
		}
	}
	return ""
}

func answerMigration(status string, cite bool) func(rmModelPacket) []any {
	return func(packet rmModelPacket) []any {
		evidence := []any{}
		if cite {
			evidence = append(evidence, map[string]any{"source_id": migrationSource(packet), "start_line": 1, "end_line": 1})
		}
		return []any{map[string]any{"name": "migration-rollback", "status": status, "reason": "The migration has no down step.", "evidence": evidence}}
	}
}

// A check applies when a glob matches a changed file; it is asked about with
// that file alone, and its answer sets its status. A failed error-mode check
// blocks under every policy but always-zero; a failure without evidence and a
// warning-mode failure never block. A check left without a valid answer
// could not be evaluated, and an error-mode one keeps every policy but
// always-zero from exiting 0.
func TestCustomChecksAnswers(t *testing.T) {
	for _, test := range []struct {
		name, mode, status, reason string
		answer                     func(rmModelPacket) []any
		exits                      map[ExitPolicy]int
	}{
		{"passed", CustomCheckModeError, review.CustomCheckPassed, "Every migration has a down step.", nil, map[ExitPolicy]int{ExitPolicyDefault: 3, ExitPolicyFindings: 0, ExitPolicyStrict: 0, ExitPolicyAlwaysZero: 0}},
		{"failed with evidence", CustomCheckModeError, review.CustomCheckFailed, "The migration has no down step.", answerMigration("fail", true), map[ExitPolicy]int{ExitPolicyDefault: 4, ExitPolicyFindings: 4, ExitPolicyStrict: 4, ExitPolicyAlwaysZero: 0}},
		{"failed without evidence", CustomCheckModeError, review.CustomCheckInconclusive, review.CustomCheckNoEvidence, answerMigration("fail", false), map[ExitPolicy]int{ExitPolicyDefault: 3, ExitPolicyFindings: 0, ExitPolicyStrict: 0, ExitPolicyAlwaysZero: 0}},
		{"warning failed", CustomCheckModeWarning, review.CustomCheckFailed, "The migration has no down step.", answerMigration("fail", true), map[ExitPolicy]int{ExitPolicyDefault: 3, ExitPolicyFindings: 0, ExitPolicyStrict: 0, ExitPolicyAlwaysZero: 0}},
		{"unknown name", CustomCheckModeError, review.CustomCheckCouldNotEvaluate, review.CustomCheckNotAnswered, func(rmModelPacket) []any {
			return []any{map[string]any{"name": "other-check", "status": "fail", "reason": "Not asked.", "evidence": []any{}}}
		}, map[ExitPolicy]int{ExitPolicyDefault: 3, ExitPolicyFindings: 3, ExitPolicyStrict: 3, ExitPolicyAlwaysZero: 0}},
		{"entry not valid", CustomCheckModeError, review.CustomCheckCouldNotEvaluate, review.CustomCheckNotAnswered, func(rmModelPacket) []any {
			return []any{map[string]any{"name": "migration-rollback", "status": "maybe", "reason": "", "evidence": []any{}}}
		}, map[ExitPolicy]int{ExitPolicyDefault: 3, ExitPolicyFindings: 3, ExitPolicyStrict: 3, ExitPolicyAlwaysZero: 0}},
		{"no answers", CustomCheckModeError, review.CustomCheckCouldNotEvaluate, review.CustomCheckNotAnswered, func(rmModelPacket) []any {
			return []any{}
		}, map[ExitPolicy]int{ExitPolicyDefault: 3, ExitPolicyFindings: 3, ExitPolicyStrict: 3, ExitPolicyAlwaysZero: 0}},
		// An answer whose checks are null is not valid as a whole, so the
		// check could not be evaluated.
		{"answer not valid", CustomCheckModeError, review.CustomCheckCouldNotEvaluate, review.CustomCheckInvalidAnswer, func(rmModelPacket) []any {
			return nil
		}, map[ExitPolicy]int{ExitPolicyDefault: 3, ExitPolicyFindings: 3, ExitPolicyStrict: 3, ExitPolicyAlwaysZero: 0}},
	} {
		t.Run(test.name, func(t *testing.T) {
			result, checks, f := customCheckRun(t, strings.ReplaceAll(test.name, " ", "-"), customCheckConfigs(test.mode), "", test.answer)
			if len(checks) != 2 || checks[0].Name != "migration-rollback" || checks[0].Status != test.status || checks[0].Reason != test.reason || checks[1].Status != CustomCheckNotApplicable {
				t.Fatalf("checks %+v", checks)
			}
			if failed := test.status == review.CustomCheckFailed; failed != (len(checks[0].Evidence) == 1) || failed && (checks[0].Evidence[0] != CustomCheckEvidence{Path: "1.sql", StartLine: 1, EndLine: 1}) {
				t.Fatalf("evidence %+v", checks[0].Evidence)
			}
			for policy, want := range test.exits {
				if code := result.ExitCodeFor(policy); code != want {
					t.Fatalf("exit for %s = %d, want %d", policy, code, want)
				}
			}
			_, captures := f.verification.snapshot()
			var asked []rmModelPacket
			for _, capture := range captures {
				if capture.Packet.Task == "custom_checks" {
					asked = append(asked, capture.Packet)
				}
			}
			if len(asked) != 1 || len(asked[0].Checks) != 1 || asked[0].Checks[0].Name != "migration-rollback" || len(asked[0].Sources) != 1 || asked[0].Sources[0].Path != "1.sql" || asked[0].Sources[0].Content != "CREATE TABLE t (id int);\n" {
				t.Fatalf("custom checks requests %+v", asked)
			}
			if usage := result.wire.TokenUsage; usage == nil || usage.CustomChecks == nil || usage.CustomChecks.RouteAttempts != 1 || usage.RouteAttempts != 3 {
				t.Fatalf("token usage %+v", usage)
			}
			encoded, err := EncodeResult(result)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := ParseCompletedResult(encoded); err != nil {
				t.Fatalf("a result with custom checks does not import: %v", err)
			}
		})
	}
}

// With no check that applies, nothing is sent; with a refusal, the checks
// that apply could not be evaluated, nothing is sent, and an error-mode one
// keeps every policy but always-zero from exiting 0.
func TestCustomChecksNotSent(t *testing.T) {
	for _, test := range []struct {
		name, refusal string
		checks        []CustomCheckConfig
		want          string
		exits         map[ExitPolicy]int
	}{
		{"none apply", "", customCheckConfigs(CustomCheckModeError)[1:], CustomCheckNotApplicable, map[ExitPolicy]int{ExitPolicyDefault: 3, ExitPolicyFindings: 0, ExitPolicyStrict: 0, ExitPolicyAlwaysZero: 0}},
		{"refused", "a spending limit is reached", customCheckConfigs(CustomCheckModeError), review.CustomCheckCouldNotEvaluate, map[ExitPolicy]int{ExitPolicyDefault: 3, ExitPolicyFindings: 3, ExitPolicyStrict: 3, ExitPolicyAlwaysZero: 0}},
	} {
		t.Run(test.name, func(t *testing.T) {
			result, checks, f := customCheckRun(t, strings.ReplaceAll(test.name, " ", "-"), test.checks, test.refusal, nil)
			if len(checks) != len(test.checks) || checks[0].Status != test.want || test.refusal != "" && checks[0].Reason != test.refusal {
				t.Fatalf("checks %+v", checks)
			}
			_, captures := f.verification.snapshot()
			for _, capture := range captures {
				if capture.Packet.Task == "custom_checks" {
					t.Fatal("a custom checks request was sent")
				}
			}
			for policy, want := range test.exits {
				if code := result.ExitCodeFor(policy); code != want {
					t.Fatalf("exit for %s = %d, want %d", policy, code, want)
				}
			}
		})
	}
}

// The checks render as a count line and a line per check that applied in
// text, a Checks section in Markdown and a custom_checks list in JSON.
func TestCustomChecksRender(t *testing.T) {
	result, _, _ := customCheckRun(t, "render", customCheckConfigs(CustomCheckModeError), "", answerMigration("fail", true))
	encoded, text, markdown := renderedResult(t, result)
	for _, want := range []string{
		`"ci_disposition":"blocked"`,
		`"custom_checks":[{"name":"migration-rollback","mode":"error","status":"failed","reason":"The migration has no down step.","evidence":[{"path":"1.sql","start_line":1,"end_line":1}]},{"name":"docs-updated","mode":"warning","status":"not_applicable","evidence":[]}]`,
	} {
		if !strings.Contains(encoded, want) {
			t.Fatalf("JSON lacks %q:\n%s", want, encoded)
		}
	}
	for _, want := range []string{
		"checks: 1 failed, 1 not applicable (source: .da-yu/config.yaml)\n",
		"check: migration-rollback (error): failed, blocks CI; The migration has no down step. (1.sql:1-1)\n",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("text lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "check: docs-updated") {
		t.Fatalf("text lists a check that did not apply:\n%s", text)
	}
	for _, want := range []string{
		"### Checks\n\nChecks: 1 failed, 1 not applicable. Source: `.da-yu/config.yaml`.\n",
		"- `migration-rollback` (error): **failed**, blocks CI. The migration has no down step. `1.sql:1-1`\n",
	} {
		if !strings.Contains(markdown, want) {
			t.Fatalf("Markdown lacks %q:\n%s", want, markdown)
		}
	}
}

// A session for an investigation or a discussion turn refuses custom checks,
// as does one with an invalid check.
func TestCustomChecksOptionsAreChecked(t *testing.T) {
	f := newRmModelFixture(t, rmModelFixtureOptions{})
	for name, checks := range map[string][]CustomCheckConfig{
		"bad name":  {{Name: "Bad Name", Mode: CustomCheckModeError, Paths: []string{"**"}, Text: "x"}},
		"bad mode":  {{Name: "a", Mode: "block", Paths: []string{"**"}, Text: "x"}},
		"no paths":  {{Name: "a", Mode: CustomCheckModeError, Text: "x"}},
		"no text":   {{Name: "a", Mode: CustomCheckModeError, Paths: []string{"**"}}},
		"duplicate": {{Name: "a", Mode: CustomCheckModeError, Paths: []string{"**"}, Text: "x"}, {Name: "a", Mode: CustomCheckModeWarning, Paths: []string{"**"}, Text: "y"}},
		"empty":     {},
	} {
		options := rmOptions(t, f, rmNewClock())
		options.CustomChecks = checks
		if _, err := NewSession(options); err != ErrInvalidSession {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

// A check applies to the text of the changed files its globs match, or of
// the files the caller lists, such as a whole branch: an empty file is text,
// a file that is not text is left out and counted on the outcome, and a
// check with no text file, a file the head lacks, or more files or bytes
// than a request carries is not sent and could not be evaluated.
func TestCustomCheckSources(t *testing.T) {
	unchanged := map[string][]byte{
		"empty.cfg": {},
		"logo.png":  []byte("\x89PNG\x00"),
		"notes.txt": []byte("one\n"),
		"big.dat":   bytes.Repeat([]byte("a\n"), review.MaxCustomCheckSourceBytes/2+1),
	}
	var changed []ChangedFile
	for _, name := range []string{"empty.cfg", "logo.png", "notes.txt", "big.dat", "gone.sql"} {
		changed = append(changed, ChangedFile{Path: name, Change: review.CustomCheckModified})
	}
	for index := range review.MaxCustomCheckSources + 1 {
		name := fmt.Sprintf("m%02d.txt", index)
		unchanged[name] = []byte("line\n")
		changed = append(changed, ChangedFile{Path: name, Change: review.CustomCheckModified})
	}
	check := func(name, glob string) CustomCheckConfig {
		return CustomCheckConfig{Name: name, Mode: CustomCheckModeError, Paths: []string{glob}, Text: "The file is fine."}
	}
	checks := []CustomCheckConfig{
		check("empty", "empty.cfg"),
		{Name: "mixed", Mode: CustomCheckModeError, Paths: []string{"logo.png", "notes.txt"}, Text: "Assets have notes."},
		check("binary", "logo.png"),
		check("too-many", "m*.txt"),
		check("too-big", "big.dat"),
		check("gone", "gone.sql"),
		check("unmatched", "docs/**"),
	}
	_, outcomes, f := customCheckRunOn(t, "sources", customCheckTrees{base: unchanged, head: unchanged, changed: changed}, checks, "", nil)
	answered := "Every migration has a down step."
	want := []struct{ status, reason string }{
		{review.CustomCheckPassed, answered},
		{review.CustomCheckPassed, "1 file it covers is not text and was not read. " + answered},
		{review.CustomCheckCouldNotEvaluate, review.CustomCheckNoText},
		{review.CustomCheckCouldNotEvaluate, review.CustomCheckOverBound},
		{review.CustomCheckCouldNotEvaluate, review.CustomCheckOverBound},
		{review.CustomCheckCouldNotEvaluate, customCheckUnread},
		{CustomCheckNotApplicable, ""},
	}
	if len(outcomes) != len(want) {
		t.Fatalf("checks %+v", outcomes)
	}
	for index, check := range outcomes {
		if check.Name != checks[index].Name || check.Status != want[index].status || check.Reason != want[index].reason {
			t.Errorf("%s: %s %q, want %s %q", check.Name, check.Status, check.Reason, want[index].status, want[index].reason)
		}
	}
	asked := customChecksAsked(f)
	if len(asked) != 1 || len(asked[0].Checks) != 2 || len(asked[0].Sources) != 2 {
		t.Fatalf("custom checks requests %+v", asked)
	}
	paths := []string{asked[0].Sources[0].Path, asked[0].Sources[1].Path}
	slices.Sort(paths)
	if !slices.Equal(paths, []string{"empty.cfg", "notes.txt"}) || slices.ContainsFunc(asked[0].Sources, func(source rmModelSource) bool { return source.Path == "empty.cfg" && source.Content != "" }) {
		t.Fatalf("sources %+v", asked[0].Sources)
	}
}

// sqlSource is the custom_checks source of path in packet.
func sqlSource(packet rmModelPacket, path string) rmModelSource {
	for _, source := range packet.Sources {
		if source.Path == path {
			return source
		}
	}
	return rmModelSource{}
}

// A check sees how each file changed: an added file whole, the head lines a
// modified file changes and the base lines it removes, and a removed file,
// which makes a check of its path apply, with its base content. A failure
// that cites a removed file says so in every format.
func TestCustomChecksSeeHowFilesChanged(t *testing.T) {
	checks := []CustomCheckConfig{
		{Name: "migrations-kept", Mode: CustomCheckModeError, Paths: []string{"*.sql"}, Text: "Every migration keeps its down step."},
		{Name: "old-migration", Mode: CustomCheckModeError, Paths: []string{"old.sql"}, Text: "The old migration stays."},
	}
	trees := customCheckTrees{
		base: map[string][]byte{"keep.sql": []byte("A;\nB;\nC;\n"), "old.sql": []byte("CREATE TABLE o (id int);\n")},
		head: map[string][]byte{"keep.sql": []byte("A;\nC;\n")},
	}
	result, outcomes, f := customCheckRunOn(t, "changes", trees, checks, "", func(packet rmModelPacket) []any {
		var answers []any
		for _, check := range packet.Checks {
			answers = append(answers, map[string]any{"name": check.Name, "status": "fail", "reason": "The old migration is gone.", "evidence": []any{map[string]any{"source_id": sqlSource(packet, "old.sql").ID, "start_line": 1, "end_line": 1}}})
		}
		return answers
	})
	asked := customChecksAsked(f)
	if len(asked) != 1 || len(asked[0].Checks) != 2 || len(asked[0].Sources) != 3 {
		t.Fatalf("custom checks requests %+v", asked)
	}
	added, modified, removed := sqlSource(asked[0], "1.sql"), sqlSource(asked[0], "keep.sql"), sqlSource(asked[0], "old.sql")
	if added.Change != "added" || !reflect.DeepEqual(added.Changed, []rmModelLines{{1, 1}}) || added.Removed != nil {
		t.Fatalf("added source %+v", added)
	}
	if modified.Change != "modified" || modified.Content != "A;\nC;\n" || modified.Changed != nil || !reflect.DeepEqual(modified.Removed, []rmModelRemoved{{1, "B;\n"}}) {
		t.Fatalf("modified source %+v", modified)
	}
	if removed.Change != "removed" || removed.Content != "CREATE TABLE o (id int);\n" || removed.Start != 1 || removed.End != 1 || removed.Changed != nil || removed.Removed != nil {
		t.Fatalf("removed source %+v", removed)
	}
	cited := []CustomCheckEvidence{{Path: "old.sql", StartLine: 1, EndLine: 1, Removed: true}}
	if len(outcomes) != 2 || outcomes[0].Status != review.CustomCheckFailed || !reflect.DeepEqual(outcomes[0].Evidence, cited) || outcomes[1].Status != review.CustomCheckFailed {
		t.Fatalf("checks %+v", outcomes)
	}
	encoded, text, markdown := renderedResult(t, result)
	if !strings.Contains(encoded, `"evidence":[{"path":"old.sql","start_line":1,"end_line":1,"removed":true}]`) ||
		!strings.Contains(text, "check: migrations-kept (error): failed, blocks CI; The old migration is gone. (old.sql:1-1 (removed))\n") ||
		!strings.Contains(markdown, "`old.sql:1-1 (removed)`") {
		t.Fatalf("the removed file is not marked:\n%s\n%s\n%s", encoded, text, markdown)
	}
	if _, err := ParseCompletedResult([]byte(encoded)); err != nil {
		t.Fatalf("a result citing a removed file does not import: %v", err)
	}
}

// For a review since your last review, the files the caller lists changed
// since the policy tree: their lines are told against its content, not the
// run's base.
func TestCustomChecksOfChangedFilesUseThePolicyTree(t *testing.T) {
	checks := []CustomCheckConfig{{Name: "migration-rollback", Mode: CustomCheckModeError, Paths: []string{"*.sql"}, Text: "Each migration has a down step."}}
	trees := customCheckTrees{
		policy:  map[string][]byte{"go.mod": []byte("module example.test/p\n"), "1.sql": []byte("CREATE TABLE t (id int);\nDROP TABLE t;\n"), "gone.sql": []byte("DROP TABLE g;\n")},
		changed: []ChangedFile{{Path: "1.sql", Change: review.CustomCheckModified}, {Path: "gone.sql", Change: review.CustomCheckRemoved}},
	}
	_, outcomes, f := customCheckRunOn(t, "policy-tree", trees, checks, "", nil)
	asked := customChecksAsked(f)
	if len(outcomes) != 1 || outcomes[0].Status != review.CustomCheckPassed || len(asked) != 1 || len(asked[0].Sources) != 2 {
		t.Fatalf("checks %+v, requests %+v", outcomes, asked)
	}
	migration, gone := sqlSource(asked[0], "1.sql"), sqlSource(asked[0], "gone.sql")
	if migration.Change != "modified" || migration.Changed != nil || !reflect.DeepEqual(migration.Removed, []rmModelRemoved{{1, "DROP TABLE t;\n"}}) {
		t.Fatalf("modified source %+v", migration)
	}
	if gone.Change != "removed" || gone.Content != "DROP TABLE g;\n" {
		t.Fatalf("removed source %+v", gone)
	}
	trees.policy = map[string][]byte{"go.mod": []byte("module example.test/p\n")}
	_, outcomes, f = customCheckRunOn(t, "policy-tree-lacks", trees, checks, "", nil)
	if len(outcomes) != 1 || outcomes[0].Status != review.CustomCheckCouldNotEvaluate || outcomes[0].Reason != customCheckUnread || len(customChecksAsked(f)) != 0 {
		t.Fatalf("a file the policy tree lacks: checks %+v", outcomes)
	}
}

// A review that is not since your last review diffs against the run's base
// even with a policy tree, and one since your last review whose policy tree
// matches that base diffs the same way.
func TestCustomChecksDiffAgainstTheRightBase(t *testing.T) {
	checks := []CustomCheckConfig{{Name: "migrations-kept", Mode: CustomCheckModeError, Paths: []string{"keep.sql"}, Text: "Every migration keeps its down step."}}
	base := map[string][]byte{"keep.sql": []byte("A;\nB;\nC;\n")}
	head := map[string][]byte{"keep.sql": []byte("A;\nC;\n")}
	for name, trees := range map[string]customCheckTrees{
		"whole change": {base: base, head: head, policy: map[string][]byte{"go.mod": []byte("module example.test/p\n"), "keep.sql": []byte("Z;\n")}},
		"since last":   {base: base, head: head, policy: map[string][]byte{"go.mod": []byte("module example.test/p\n"), "keep.sql": base["keep.sql"]}, changed: []ChangedFile{{Path: "keep.sql", Change: review.CustomCheckModified}}},
	} {
		_, outcomes, f := customCheckRunOn(t, "base-"+strings.ReplaceAll(name, " ", "-"), trees, checks, "", nil)
		asked := customChecksAsked(f)
		if len(outcomes) != 1 || outcomes[0].Status != review.CustomCheckPassed || len(asked) != 1 {
			t.Fatalf("%s: checks %+v, requests %+v", name, outcomes, asked)
		}
		if kept := sqlSource(asked[0], "keep.sql"); kept.Change != "modified" || kept.Changed != nil || !reflect.DeepEqual(kept.Removed, []rmModelRemoved{{1, "B;\n"}}) {
			t.Fatalf("%s: source %+v", name, kept)
		}
	}
}

// A policy tree base is judged as the run's own base is, however large: one
// that is not text counts as not text, so a modified file is sent with no
// removed lines and a removed one is left out, and text too large to send
// cannot be evaluated.
func TestCustomChecksJudgePolicyTreeBasesAsTheRunDoes(t *testing.T) {
	check := func(name, path string) CustomCheckConfig {
		return CustomCheckConfig{Name: name, Mode: CustomCheckModeError, Paths: []string{path}, Text: "The file is fine."}
	}
	checks := []CustomCheckConfig{check("large-binary", "large.sql"), check("binary-removed", "gone.sql"), check("large-text", "text.sql"), check("small-binary", "small.sql")}
	large := append([]byte("\x00"), bytes.Repeat([]byte("a"), customCheckBaseBytes)...)
	trees := customCheckTrees{
		head:    map[string][]byte{"large.sql": []byte("L;\n"), "text.sql": []byte("T;\n"), "small.sql": []byte("S;\n")},
		policy:  map[string][]byte{"go.mod": []byte("module example.test/p\n"), "large.sql": large, "gone.sql": large, "text.sql": bytes.Repeat([]byte("t\n"), customCheckBaseBytes/2+1), "small.sql": []byte("\x00\x01")},
		changed: []ChangedFile{{Path: "gone.sql", Change: review.CustomCheckRemoved}, {Path: "large.sql", Change: review.CustomCheckModified}, {Path: "small.sql", Change: review.CustomCheckModified}, {Path: "text.sql", Change: review.CustomCheckModified}},
	}
	_, outcomes, f := customCheckRunOn(t, "policy-tree-bases", trees, checks, "", nil)
	want := []struct{ status, reason string }{
		{review.CustomCheckPassed, "Every migration has a down step."},
		{review.CustomCheckCouldNotEvaluate, review.CustomCheckNoText},
		{review.CustomCheckCouldNotEvaluate, review.CustomCheckOverBound},
		{review.CustomCheckPassed, "Every migration has a down step."},
	}
	if len(outcomes) != len(want) {
		t.Fatalf("checks %+v", outcomes)
	}
	for index, outcome := range outcomes {
		if outcome.Status != want[index].status || outcome.Reason != want[index].reason {
			t.Errorf("%s: %s %q, want %s %q", outcome.Name, outcome.Status, outcome.Reason, want[index].status, want[index].reason)
		}
	}
	asked := customChecksAsked(f)
	if len(asked) != 1 || len(asked[0].Sources) != 2 {
		t.Fatalf("custom checks requests %+v", asked)
	}
	for _, source := range asked[0].Sources {
		if source.Change != "modified" || !reflect.DeepEqual(source.Changed, []rmModelLines{{1, 1}}) || source.Removed != nil {
			t.Fatalf("source %+v", source)
		}
	}
}

// A no_candidates result passes the strict policy only when no error-mode
// check failed or went unevaluated; a passed or a warning-mode check keeps
// its 0, and a failed or unevaluated error-mode one makes it non-zero.
func TestCustomChecksDecideTheStrictExit(t *testing.T) {
	plain := emptyResult("no_candidates")
	plain.wire.RunStatus = "succeeded"
	if code := plain.ExitCodeFor(ExitPolicyStrict); code != 0 {
		t.Fatalf("plain strict exit %d", code)
	}
	evidence := []CustomCheckEvidence{{Path: "1.sql", StartLine: 1, EndLine: 1}}
	for _, test := range []struct {
		name  string
		check CustomCheck
		want  int
	}{
		{"passed", CustomCheck{Name: "a", Mode: CustomCheckModeError, Status: review.CustomCheckPassed, Evidence: []CustomCheckEvidence{}}, 0},
		{"warning failed", CustomCheck{Name: "a", Mode: CustomCheckModeWarning, Status: review.CustomCheckFailed, Reason: "No.", Evidence: evidence}, 0},
		{"failed", CustomCheck{Name: "a", Mode: CustomCheckModeError, Status: review.CustomCheckFailed, Reason: "No.", Evidence: evidence}, 4},
		{"could not evaluate", CustomCheck{Name: "a", Mode: CustomCheckModeError, Status: review.CustomCheckCouldNotEvaluate, Reason: review.CustomCheckNotAnswered, Evidence: []CustomCheckEvidence{}}, 3},
	} {
		result := WithCustomChecks(plain, []CustomCheck{test.check})
		if code := result.ExitCodeFor(ExitPolicyStrict); code != test.want {
			t.Errorf("%s: strict exit %d, want %d", test.name, code, test.want)
		}
	}
}

// A list of checks that is not valid fails the result closed: no format
// writes it and every policy exits 1.
func TestCustomChecksThatAreNotValidFailClosed(t *testing.T) {
	plain := emptyResult("no_candidates")
	plain.wire.RunStatus = "succeeded"
	result := WithCustomChecks(plain, []CustomCheck{{Name: "Not A Name", Mode: CustomCheckModeError, Status: review.CustomCheckFailed, Evidence: []CustomCheckEvidence{}}})
	if _, err := EncodeResult(result); err == nil {
		t.Fatal("a result with checks that are not valid encodes")
	}
	for _, policy := range []ExitPolicy{ExitPolicyDefault, ExitPolicyFindings, ExitPolicyStrict, ExitPolicyAlwaysZero} {
		if code := result.ExitCodeFor(policy); code != 1 {
			t.Fatalf("exit for %s = %d, want 1", policy, code)
		}
	}
}

// A result whose failed error-mode check did not block is refused on import.
func TestAFailedCheckThatDoesNotBlockIsNotImported(t *testing.T) {
	result, _, _ := customCheckRun(t, "import", customCheckConfigs(CustomCheckModeError), "", answerMigration("fail", true))
	encoded, err := EncodeResult(result)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseCompletedResult(encoded); err != nil {
		t.Fatalf("the blocked result does not import: %v", err)
	}
	relaxed := bytes.Replace(encoded, []byte(`"ci_disposition":"blocked"`), []byte(`"ci_disposition":"inconclusive"`), 1)
	if bytes.Equal(relaxed, encoded) {
		t.Fatal("the result is not blocked")
	}
	if _, err := ParseCompletedResult(relaxed); err == nil {
		t.Fatal("a failed error-mode check that does not block imported")
	}
}
