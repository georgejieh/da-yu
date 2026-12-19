package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/georgejieh/da-yu/internal/fileauthority"
	"github.com/georgejieh/da-yu/internal/review"
	"github.com/georgejieh/da-yu/internal/reviewapp"
	"github.com/georgejieh/da-yu/internal/testsupport"
)

// runAskCommand runs yu ask in checkout. With the clean sanitizer, its
// request is refused unless the files the command gives the secret scan
// hold each source it sends.
func runAskCommand(t *testing.T, checkout string, args ...string) (int, string, string) {
	t.Helper()
	t.Chdir(checkout)
	if clean, ok := localReviewGenerationSanitizer.(testsupport.CleanGenerationSanitizer); ok {
		localReviewGenerationSanitizer = testsupport.FileCheckingGenerationSanitizer{}
		defer func() { localReviewGenerationSanitizer = clean }()
	}
	var stdout, stderr bytes.Buffer
	code := run(append([]string{"ask"}, args...), &stdout, &stderr)
	if strings.Contains(stdout.String()+stderr.String(), remoteTestKey) {
		t.Fatal("yu ask printed the key")
	}
	return code, stdout.String(), stderr.String()
}

func askTestResult(t *testing.T, stdout string) questionResultDocument {
	t.Helper()
	var result questionResultDocument
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatalf("%v:\n%s", err, stdout)
	}
	return result
}

// askTestSources lists the sources a question request sent as path:start-end.
func askTestSources(t *testing.T, payload string) []string {
	t.Helper()
	var asked struct {
		Sources []struct {
			Path      string `json:"path"`
			StartLine int    `json:"start_line"`
			EndLine   int    `json:"end_line"`
		} `json:"sources"`
	}
	if err := json.Unmarshal([]byte(payload), &asked); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, s := range asked.Sources {
		out = append(out, s.Path+":"+strconv.Itoa(s.StartLine)+"-"+strconv.Itoa(s.EndLine))
	}
	return out
}

// A question is one request on the finder's route. Its answer keeps the
// statements with their checked citations, marks the ones left without a
// citation, and is kept in a private conversation file; --continue asks in
// that conversation and sends the earlier turn.
func TestAskAnswersAndKeepsTheConversation(t *testing.T) {
	checkout := latestChangeCheckout(t)
	head := checkoutGit(t, checkout, "rev-parse", "HEAD")
	dir := latestChangeSetup(t, checkout)
	transport := latestFixtureTransport(t)
	code, stdout, stderr := runAskCommand(t, checkout, "--format", "json", "Where is Changed defined?")
	if code != 0 || !slices.Equal(transport.requests, []string{"codebase_question:gemma4:31b"}) {
		t.Fatalf("exit=%d requests=%v\n%s\n%s", code, transport.requests, stdout, stderr)
	}
	if sources := askTestSources(t, transport.payloads[0]); len(sources) == 0 || sources[0] != "a.go:2-2" || strings.Contains(transport.payloads[0], localModelSecret) {
		t.Fatalf("sources %v", sources)
	}
	result := askTestResult(t, stdout)
	turn := result.Turn
	if result.Contract != questionResultContract || result.Version != 1 || !conversationID.MatchString(result.Conversation) || !result.Head || turn.Commit != head ||
		turn.Question != "Where is Changed defined?" || len(turn.Statements) != 3 || turn.DroppedCitations != 1 || turn.Model != "gemma4:31b" || !questionRunID.MatchString(turn.RunID) ||
		turn.Sent.Sources == 0 || turn.Sent.Summary.State != "none" {
		t.Fatalf("result %+v", result)
	}
	if s := turn.Statements; len(s[0].Cites) != 1 || s[0].Cites[0] != (reviewapp.QuestionCitation{Kind: review.SummaryCiteFile, Path: "a.go", StartLine: 2, EndLine: 2}) || s[0].Uncited || !s[1].Uncited || !s[2].Uncited {
		t.Fatalf("statements %+v", turn.Statements)
	}
	folder := filepath.Join(dir, questionsFolder)
	path := filepath.Join(folder, result.Conversation+".json")
	info, err := os.Lstat(folder)
	if err != nil || !fileauthority.PrivateDirectory(folder, info) || !privateTestFile(t, path) {
		t.Fatalf("the conversation is not kept privately: %v", err)
	}

	transport = latestFixtureTransport(t)
	code, stdout, stderr = runAskCommand(t, checkout, "--continue", "Who calls it?")
	if code != 0 || len(transport.payloads) != 1 || !strings.Contains(transport.payloads[0], `"question":"Where is Changed defined?"`) || !strings.Contains(transport.payloads[0], "Changed divides by its argument.") {
		t.Fatalf("exit=%d\n%s\n%s", code, stderr, transport.payloads)
	}
	for _, want := range []string{
		"- Changed divides by its argument. (a.go:", "- Consume calls Changed with zero. (no source)\n", "Describes commit " + initShort(head) + ", HEAD;",
		"Dropped from the answer: 1 citation that did not check", "Cost: $0.00.", "Conversation " + result.Conversation + ".",
	} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("text lacks %q:\n%s", want, stdout)
		}
	}
	conversation, err := openConversation(context.Background(), checkout, result.Conversation)
	if err != nil || len(conversation.Turns) != 2 || conversation.Turns[1].Question != "Who calls it?" || conversation.Turns[1].Sent.EarlierTurns != 1 {
		t.Fatalf("conversation %+v: %v", conversation, err)
	}
	if entries := listConversations(context.Background(), checkout); len(entries) != 1 || entries[0].ID != result.Conversation || entries[0].Turns != 2 || entries[0].FirstQuestion != "Where is Changed defined?" {
		t.Fatalf("entries %+v", entries)
	}
}

// A question refused as given sends nothing: both conversation flags, an ID
// that is not one, a conversation that does not exist, nothing to
// continue, and an empty question.
func TestAskRefusesBeforeSending(t *testing.T) {
	checkout := latestChangeCheckout(t)
	latestChangeSetup(t, checkout)
	transport := latestFixtureTransport(t)
	for _, args := range [][]string{
		{"--continue", "--conversation", "q-0123456789abcdef", "Why?"},
		{"--conversation", "../x", "Why?"},
		{"--conversation", "q-0123456789abcdef", "Why?"},
		{"--continue", "Why?"},
		{" "},
		{},
		{"--format", "yaml", "Why?"},
	} {
		if code, stdout, stderr := runAskCommand(t, checkout, args...); code != 2 || stdout != "" || !strings.Contains(stderr, "yu ask") {
			t.Fatalf("%q: exit=%d\n%s\n%s", args, code, stdout, stderr)
		}
	}
	if len(transport.requests) != 0 {
		t.Fatalf("requests %v", transport.requests)
	}
}

// A priced question is recorded in the usage ledger as one entry under the
// question's run ID.
func TestAskRecordsItsSpend(t *testing.T) {
	checkout := latestChangeCheckout(t)
	_, store := codebasePricedSetup(t, checkout)
	latestFixtureTransport(t)
	code, stdout, stderr := runAskCommand(t, checkout, "--format", "json", "Where is Changed defined?")
	if code != 0 {
		t.Fatalf("exit=%d\n%s", code, stderr)
	}
	turn := askTestResult(t, stdout).Turn
	entries := spendingMonthEntries(t, store)
	if len(entries) != 1 || entries[0].ReviewRunID != turn.RunID || entries[0].RequestsSent != 1 || entries[0].CostMicroUSD != turn.CostMicroUSD || turn.CostMicroUSD == 0 {
		t.Fatalf("entries %+v, turn cost %d", entries, turn.CostMicroUSD)
	}
}

// The sources of a question are the same on every run and follow its words:
// a definition's name, a path segment, or neither, when the central code is
// sent. They are recorded in a golden file, and files the ignore file
// removes are never sent.
func TestAskSourcesAreChosenByTheQuestion(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	checkout := latestChangeCheckout(t)
	commitFiles(t, checkout, map[string]string{
		"parser/parse_tree.go": "package parser\n\n// ParseTree reads a tree.\nfunc ParseTree(text string) []string {\n\treturn splitTree(text)\n}\n\nfunc splitTree(text string) []string { return nil }\n",
		"parser/lexer.go":      "package parser\n\nfunc Lex(text string) []string { return ParseTree(text) }\n",
		"skipped/tree.go":      "package skipped\n\nfunc ParseTree() {}\n",
		summaryIgnorePath:      "skipped/\n",
	})
	latestChangeSetup(t, checkout)
	var golden strings.Builder
	for _, test := range []struct{ question, first string }{
		{"How does parseTree split the text?", "parser/parse_tree.go:"},
		{"What is in the lexer file?", "parser/lexer.go:"},
		{"Why?", ""},
	} {
		var runs [][]string
		for range 2 {
			transport := latestFixtureTransport(t)
			if code, _, stderr := runAskCommand(t, checkout, test.question); code != 0 {
				t.Fatalf("%q: exit=%d\n%s", test.question, code, stderr)
			}
			runs = append(runs, askTestSources(t, transport.payloads[0]))
		}
		if !slices.Equal(runs[0], runs[1]) || len(runs[0]) == 0 || !strings.HasPrefix(runs[0][0], test.first) || slices.ContainsFunc(runs[0], func(s string) bool { return strings.HasPrefix(s, "skipped/") }) {
			t.Fatalf("%q: sources %v", test.question, runs)
		}
		golden.WriteString(test.question + "\n  " + strings.Join(runs[0], "\n  ") + "\n")
	}
	codebaseCheckGolden(t, filepath.Join(wd, "testdata", "codebase-question", "sources.golden"), golden.String())
}

// A walk cut at its work bound still sends what it found, and says so.
func TestAskSearchStopsAtItsBound(t *testing.T) {
	checkout := latestChangeCheckout(t)
	latestChangeSetup(t, checkout)
	latestFixtureTransport(t)
	limit := questionWalkLimit
	questionWalkLimit = 1
	defer func() { questionWalkLimit = limit }()
	code, stdout, stderr := runAskCommand(t, checkout, "Where is Changed defined?")
	if code != 0 || !strings.Contains(stdout, "the search for sources stopped at its bound") {
		t.Fatalf("exit=%d\n%s\n%s", code, stdout, stderr)
	}
}

// An answer that is not a usable answer is asked for once more, and a
// second one fails with nothing kept.
func TestAskRetriesAnInvalidAnswerOnce(t *testing.T) {
	checkout := latestChangeCheckout(t)
	dir := latestChangeSetup(t, checkout)
	transport := latestFixtureTransport(t)
	transport.questionInvalid = 1
	if code, _, stderr := runAskCommand(t, checkout, "Where is Changed defined?"); code != 0 || len(transport.requests) != 2 {
		t.Fatalf("one invalid answer: exit=%d requests=%v\n%s", code, transport.requests, stderr)
	}
	transport = latestFixtureTransport(t)
	transport.questionInvalid = 2
	code, _, stderr := runAskCommand(t, checkout, "--continue", "Who calls it?")
	if code != 1 || !strings.Contains(stderr, "not a usable answer") {
		t.Fatalf("two invalid answers: exit=%d\n%s", code, stderr)
	}
	if entries := conversationEntries(filepath.Join(dir, questionsFolder), questionCheckoutIdentity(checkout)); len(entries) != 1 || entries[0].Turns != 1 {
		t.Fatalf("entries %+v", entries)
	}
}

func TestQuestionWords(t *testing.T) {
	if got := splitWords("parseHTTPRequest ID_value x2yz, Über"); !slices.Equal(got, []string{"parse", "http", "request", "value", "über"}) {
		t.Fatalf("split=%q", got)
	}
	if got := questionWords("How does the parser parse the HTTP request? How?"); !slices.Equal(got, []string{"parser", "parse", "http", "request"}) {
		t.Fatalf("words=%q", got)
	}
	terms := newQuestionTerms("What does parse_tree do with readConfig?")
	for _, c := range []struct {
		name         string
		score        int
		exact, match bool
	}{
		{"parse_tree", 2, true, true},
		{"readConfig", 2, true, true},
		{"ParseTree", 2, false, true},
		{"treeOf", 1, false, false},
		{"configure", 0, false, false},
		{"loadConfig", 1, false, true},
	} {
		if score, exact, ok := questionMatch(c.name, terms); score != c.score || exact != c.exact || ok != c.match {
			t.Fatalf("%s: score=%d exact=%v ok=%v", c.name, score, exact, ok)
		}
	}
}

// Overlapping ranges of a file merge while they fit the line bound and
// otherwise the later one starts after the earlier one; each keeps the
// lowest priority of its parts.
func TestMergeQuestionRanges(t *testing.T) {
	got := mergeQuestionRanges([]questionRange{
		{path: "b.go", start: 10, end: 20, priority: 0},
		{path: "a.go", start: 1, end: 5, priority: 1},
		{path: "b.go", start: 15, end: 30, priority: 2},
		{path: "b.go", start: 25, end: 25 + review.MaxQuestionSourceLines - 1, priority: 3},
		{path: "a.go", start: 3, end: 4, priority: 4},
	})
	want := []questionRange{
		{path: "b.go", start: 10, end: 30, priority: 0},
		{path: "a.go", start: 1, end: 5, priority: 1},
		{path: "b.go", start: 31, end: 25 + review.MaxQuestionSourceLines - 1, priority: 3},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("ranges=%+v", got)
	}
}

// Fact entries are dropped from the ends of the lists, the conventions
// first and the modules last, and counted.
func TestQuestionFactsCut(t *testing.T) {
	facts := review.CodebaseSummaryFacts{
		Modules:     []review.CodebaseModule{{Root: "a"}, {Root: "b"}},
		Rules:       []string{"go_internal"},
		Conventions: []review.CodebaseSummaryConvention{{Value: "camelCase"}},
	}
	cut, counts := questionFactsCut(facts, 3)
	if len(cut.Conventions) != 0 || len(cut.Rules) != 0 || len(cut.Modules) != 1 || cut.Modules[0].Root != "a" || counts.Conventions != 1 || counts.Boundaries != 1 || counts.Modules != 1 {
		t.Fatalf("facts=%+v counts=%+v", cut, counts)
	}
	if questionFactsCount(facts) != 4 || len(facts.Modules) != 2 {
		t.Fatal("the cut changed its input")
	}
}

// A conversation is read strictly: a file whose ID is not its name, with
// an unknown field, or with a value out of bounds is refused; the newest
// conversations are kept, and the one just written always is.
func TestConversationsAreReadStrictly(t *testing.T) {
	folder := filepath.Join(t.TempDir(), questionsFolder)
	if err := ensurePrivateFolder(folder); err != nil {
		t.Fatal(err)
	}
	turn := reviewapp.QuestionTurn{
		At: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), Commit: strings.Repeat("c", 40), Question: "Why?", Statements: []reviewapp.QuestionStatement{{Text: "Because.", Cites: []reviewapp.QuestionCitation{}, Uncited: true}},
		Sent:     reviewapp.QuestionSent{Summary: reviewapp.QuestionSummary{State: "none"}},
		Provider: "ollama-cloud", Route: "route", Model: "gemma4:31b", RunID: "question-" + strings.Repeat("a", 64), CostKnown: true,
	}
	c := reviewapp.Conversation{ID: "q-0123456789abcdef", Checkout: strings.Repeat("e", 64), Turns: []reviewapp.QuestionTurn{turn}}
	if err := keepConversation(context.Background(), folder, c); err != nil {
		t.Fatal(err)
	}
	read, size, err := readConversation(folder, c.ID)
	if err != nil || size == 0 || len(read.Turns) != 1 || read.Turns[0].Question != "Why?" {
		t.Fatalf("read %+v: %v", read, err)
	}
	path := filepath.Join(folder, c.ID+".json")
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for name, changed := range map[string]string{
		"unknown field": strings.Replace(string(content), `"id":`, `"notes": "x", "id":`, 1),
		"other ID":      strings.Replace(string(content), c.ID, "q-fedcba9876543210", 1),
		"run ID":        strings.Replace(string(content), "question-", "local-", 1),
		"no turns":      regexp.MustCompile(`(?s)"turns": \[.*\]`).ReplaceAllString(string(content), `"turns": []`),
		"two documents": string(content) + string(content),
	} {
		if err := fileauthority.ReplaceProtectedFile(context.Background(), path, []byte(changed), fileauthority.MaxProtectedWriteBytes, nil); err != nil {
			t.Fatal(err)
		}
		if _, _, err := readConversation(folder, c.ID); err == nil {
			t.Fatalf("%s: the conversation was read", name)
		}
	}
	for i := range maxConversations + 2 {
		c.ID = "q-" + strings.Repeat("0", 14) + strconv.Itoa(10+i)
		if err := keepConversation(context.Background(), folder, c); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := os.ReadDir(folder)
	if err != nil {
		t.Fatal(err)
	}
	kept := slices.DeleteFunc(entries, func(e os.DirEntry) bool { return !conversationName.MatchString(e.Name()) })
	if len(kept) != maxConversations || !slices.ContainsFunc(kept, func(e os.DirEntry) bool { return e.Name() == c.ID+".json" }) {
		t.Fatalf("kept %d conversations", len(kept))
	}
}
