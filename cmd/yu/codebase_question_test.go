package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/georgejieh/da-yu/internal/fileauthority"
	"github.com/georgejieh/da-yu/internal/review"
	"github.com/georgejieh/da-yu/internal/reviewapp"
	"github.com/georgejieh/da-yu/internal/secretscan"
	"github.com/georgejieh/da-yu/internal/testsupport"
	"github.com/georgejieh/da-yu/spending"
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
	conversation, _, err := readConversation(folder, result.Conversation)
	if err != nil || len(conversation.Turns) != 2 || conversation.Turns[1].Question != "Who calls it?" || conversation.Turns[1].Sent.EarlierTurns != 1 {
		t.Fatalf("conversation %+v: %v", conversation, err)
	}
	if entries := checkoutConversations(folder, checkout); len(entries) != 1 || entries[0].ID != result.Conversation || len(entries[0].Turns) != 2 || entries[0].Turns[0].Question != "Where is Changed defined?" {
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
	if entries := checkoutConversations(filepath.Join(dir, questionsFolder), checkout); len(entries) != 1 || len(entries[0].Turns) != 1 {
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

// Overlapping ranges of a file merge while they fit the line bound, keeping
// the higher priority; otherwise the range of higher priority stays whole
// and the other loses the lines they share.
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
	// A matched definition that starts later than a ranked one it overlaps
	// is kept whole, and the ranked one loses the lines they share.
	got = mergeQuestionRanges([]questionRange{
		{path: "a.go", start: 1, end: 120, priority: 1},
		{path: "a.go", start: 90, end: 209, priority: 0},
	})
	want = []questionRange{{path: "a.go", start: 90, end: 209, priority: 0}, {path: "a.go", start: 1, end: 89, priority: 1}}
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
	turn := askTestTurn()
	c := reviewapp.Conversation{ID: "q-0123456789abcdef", Checkout: folder, Turns: []reviewapp.QuestionTurn{turn}}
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
		"repeated key":  strings.Replace(string(content), `"id":`, `"id": "q-0123456789abcdef", "id":`, 1),
	} {
		if err := fileauthority.ReplaceProtectedFile(context.Background(), path, []byte(changed), fileauthority.MaxProtectedWriteBytes, nil); err != nil {
			t.Fatal(err)
		}
		if _, _, err := readConversation(folder, c.ID); err == nil {
			t.Fatalf("%s: the conversation was read", name)
		}
	}
	long := reviewapp.QuestionStatement{Text: strings.Repeat("a", review.MaxAnswerStatementRunes), Cites: []reviewapp.QuestionCitation{}, Uncited: true}
	for name, tamper := range map[string]func(*reviewapp.QuestionTurn){
		"eight long statements": func(t *reviewapp.QuestionTurn) { t.Statements = slices.Repeat([]reviewapp.QuestionStatement{long}, 8) },
		"facts cut":             func(t *reviewapp.QuestionTurn) { t.Sent.FactsCut = maxQuestionFactsCut + 1 },
		"turns dropped":         func(t *reviewapp.QuestionTurn) { t.Sent.EarlierTurnsDropped = 1 },
		"cost":                  func(t *reviewapp.QuestionTurn) { t.CostMicroUSD = maxQuestionCostMicroUSD + 1 },
		"tokens":                func(t *reviewapp.QuestionTurn) { t.TokensKnown, t.InputTokens = true, maxQuestionTokens+1 },
		"unknown tokens":        func(t *reviewapp.QuestionTurn) { t.OutputTokens = 5 },
		"details":               func(t *reviewapp.QuestionTurn) { t.Details = []string{"Cost: $0.00."} },
		"relative checkout":     func(*reviewapp.QuestionTurn) { c.Checkout = "checkout" },
	} {
		tampered := askTestTurn()
		tamper(&tampered)
		c.Turns = []reviewapp.QuestionTurn{tampered}
		if err := keepConversation(context.Background(), folder, c); err != nil {
			t.Fatal(err)
		}
		if _, _, err := readConversation(folder, c.ID); err == nil {
			t.Fatalf("%s: the conversation was read", name)
		}
		c.Checkout, c.Turns = folder, []reviewapp.QuestionTurn{turn}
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

// askTestTurn is a valid kept turn.
func askTestTurn() reviewapp.QuestionTurn {
	return reviewapp.QuestionTurn{
		At: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), Commit: strings.Repeat("c", 40), Question: "Why?", Statements: []reviewapp.QuestionStatement{{Text: "Because.", Cites: []reviewapp.QuestionCitation{}, Uncited: true}},
		Sent:     reviewapp.QuestionSent{Summary: reviewapp.QuestionSummary{State: "none"}},
		Provider: "ollama-cloud", Route: "route", Model: "gemma4:31b", RunID: "question-" + strings.Repeat("a", 64), CostKnown: true,
	}
}

// The room a question reserves holds the largest turn its bounds allow,
// every text made of characters JSON escapes to six bytes.
func TestQuestionTurnBoundHoldsTheLargestTurn(t *testing.T) {
	escaped := func(n int) string { return strings.Repeat("<", n) }
	turn := askTestTurn()
	turn.Question = escaped(review.MaxDiscussionMessageBytes)
	turn.Provider, turn.Route, turn.Model = escaped(200), escaped(200), escaped(200)
	turn.Sent.Summary = reviewapp.QuestionSummary{State: "sent", Commit: strings.Repeat("c", 64), Model: escaped(200), Reason: escaped(200)}
	cite := reviewapp.QuestionCitation{Kind: review.SummaryCiteBreach, Label: escaped(review.MaxAnswerCitationBytes - 512), Path: escaped(512), StartLine: 1_000_000, EndLine: 1_000_000}
	turn.Statements = nil
	for range review.MaxAnswerStatements {
		turn.Statements = append(turn.Statements, reviewapp.QuestionStatement{Text: escaped(review.MaxAnswerRunes / review.MaxAnswerStatements), Cites: slices.Repeat([]reviewapp.QuestionCitation{cite}, review.MaxAnswerCitations)})
	}
	encode := func(turns []reviewapp.QuestionTurn) int {
		encoded, err := json.MarshalIndent(conversationFile{Contract: questionsContract, Version: 1, Conversation: reviewapp.Conversation{ID: "q-0123456789abcdef", Checkout: t.TempDir(), Turns: turns}}, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		return len(encoded)
	}
	if grown := encode([]reviewapp.QuestionTurn{askTestTurn(), turn}) - encode([]reviewapp.QuestionTurn{askTestTurn()}); grown > maxQuestionTurnBytes {
		t.Fatalf("the largest turn takes %d bytes, more than the %d reserved", grown, maxQuestionTurnBytes)
	}
}

// A conversation with less room than a turn can take is refused before
// anything is sent.
func TestAskRefusesAFullConversation(t *testing.T) {
	checkout := latestChangeCheckout(t)
	dir := latestChangeSetup(t, checkout)
	folder := filepath.Join(dir, questionsFolder)
	if err := ensurePrivateFolder(folder); err != nil {
		t.Fatal(err)
	}
	turn := askTestTurn()
	turn.Question = strings.Repeat("<", review.MaxDiscussionMessageBytes)
	turn.Statements = slices.Repeat([]reviewapp.QuestionStatement{{Text: strings.Repeat("<", 250), Cites: []reviewapp.QuestionCitation{}, Uncited: true}}, review.MaxAnswerStatements)
	c := reviewapp.Conversation{ID: "q-0123456789abcdef", Checkout: checkout}
	for size := 0; size+maxQuestionTurnBytes <= fileauthority.MaxProtectedWriteBytes; {
		c.Turns = append(c.Turns, turn)
		encoded, err := json.MarshalIndent(conversationFile{Contract: questionsContract, Version: 1, Conversation: c}, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		size = len(encoded) + 1
	}
	if err := keepConversation(context.Background(), folder, c); err != nil {
		t.Fatal(err)
	}
	transport := latestFixtureTransport(t)
	code, _, stderr := runAskCommand(t, checkout, "--conversation", c.ID, "Why?")
	if code != 3 || len(transport.requests) != 0 || !strings.Contains(stderr, "has no room for another question") {
		t.Fatalf("exit=%d requests=%v\n%s", code, transport.requests, stderr)
	}
}

// Conversations written in the same second keep the order they were
// written in, so --continue takes the one written last.
func TestAskContinuesTheConversationWrittenLast(t *testing.T) {
	checkout := latestChangeCheckout(t)
	dir := latestChangeSetup(t, checkout)
	previous := spendingNow
	spendingNow = func() time.Time { return spendingTestNow }
	t.Cleanup(func() { spendingNow = previous })
	var ids []string
	for _, question := range []string{"Where is Changed defined?", "Who calls Changed?", "Who calls it?"} {
		latestFixtureTransport(t)
		args := []string{"--format", "json", question}
		if len(ids) == 2 {
			args = append([]string{"--continue"}, args...)
		}
		code, stdout, stderr := runAskCommand(t, checkout, args...)
		if code != 0 {
			t.Fatalf("%q: exit=%d\n%s", question, code, stderr)
		}
		ids = append(ids, askTestResult(t, stdout).Conversation)
	}
	if ids[0] == ids[1] || ids[2] != ids[1] {
		t.Fatalf("conversations %v", ids)
	}
	second, _, err := readConversation(filepath.Join(dir, questionsFolder), ids[1])
	if err != nil || len(second.Turns) != 2 || !second.Turns[0].At.Equal(spendingTestNow.Add(time.Nanosecond)) || !second.Turns[1].At.Equal(spendingTestNow.Add(2*time.Nanosecond)) {
		t.Fatalf("conversation %+v: %v", second, err)
	}
}

// A conversation is found by the folder it keeps, however the checkout's
// path is spelled.
func TestConversationsFollowTheCheckoutFolder(t *testing.T) {
	checkout := t.TempDir()
	folder := filepath.Join(t.TempDir(), questionsFolder)
	if err := ensurePrivateFolder(folder); err != nil {
		t.Fatal(err)
	}
	c := reviewapp.Conversation{ID: "q-0123456789abcdef", Checkout: checkout, Turns: []reviewapp.QuestionTurn{askTestTurn()}}
	if err := keepConversation(context.Background(), folder, c); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(checkout, other); err != nil {
		if runtime.GOOS != "windows" {
			t.Fatal(err)
		}
		other = strings.ToUpper(checkout)
	}
	if entries := checkoutConversations(folder, other); len(entries) != 1 || entries[0].ID != c.ID {
		t.Fatalf("entries %+v", entries)
	}
	if entries := checkoutConversations(folder, t.TempDir()); len(entries) != 0 {
		t.Fatalf("another folder's entries %+v", entries)
	}
}

// Configuration and credential files are never a question's sources, even
// when the question names them; documentation is.
func TestAskNeverSendsConfigurationOrKeyFiles(t *testing.T) {
	checkout := latestChangeCheckout(t)
	commitFiles(t, checkout, map[string]string{
		"config/.env.production":  "PORT=8080\n",
		"deploy/server.pem":       "not a certificate\n",
		"config/credentials.json": "{\"user\": \"service\"}\n",
		"docs/credentials.md":     "# Server credentials\n\nThe config holds no credentials.\n",
	})
	latestChangeSetup(t, checkout)
	transport := latestFixtureTransport(t)
	if code, _, stderr := runAskCommand(t, checkout, "Where are the server config credentials?"); code != 0 {
		t.Fatalf("exit=%d\n%s", code, stderr)
	}
	sources := askTestSources(t, transport.payloads[0])
	if !slices.ContainsFunc(sources, func(s string) bool { return strings.HasPrefix(s, "docs/credentials.md:") }) ||
		slices.ContainsFunc(sources, func(s string) bool { return strings.HasPrefix(s, "config/") || strings.HasPrefix(s, "deploy/") }) {
		t.Fatalf("sources %v", sources)
	}
}

// Generated, vendored and binary files are never sources; a file with CRLF line
// breaks is sent with LF; and a definition past 16 KiB is cut at a line
// end.
func TestAskSourcesKeepTheirBounds(t *testing.T) {
	checkout := latestChangeCheckout(t)
	var huge strings.Builder
	huge.WriteString("package a\n\nfunc Enormous() {\n")
	for i := range 100 {
		huge.WriteString("\t_ = \"" + strings.Repeat(strconv.Itoa(i%10), 300) + "\"\n")
	}
	huge.WriteString("}\n")
	commitFiles(t, checkout, map[string]string{
		"enormous.go":                  huge.String(),
		"windows.go":                   "package a\r\n\r\nfunc Windowsy() int {\r\n\treturn 1\r\n}\r\n",
		"vendor/lib/enormous.go":       "package lib\n\nfunc Enormous() {}\n",
		"gen/zz_generated.enormous.go": "package gen\n\nfunc Enormous() {}\n",
		"enormous_data.go":             "package a\x00\x01\nfunc Enormous() {}\n",
	})
	latestChangeSetup(t, checkout)
	transport := latestFixtureTransport(t)
	if code, _, stderr := runAskCommand(t, checkout, "Where are Enormous and Windowsy defined?"); code != 0 {
		t.Fatalf("exit=%d\n%s", code, stderr)
	}
	var asked struct {
		Sources []struct {
			Path      string `json:"path"`
			StartLine int    `json:"start_line"`
			EndLine   int    `json:"end_line"`
			Text      string `json:"text"`
		} `json:"sources"`
	}
	if err := json.Unmarshal([]byte(transport.payloads[0]), &asked); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, s := range asked.Sources {
		seen[s.Path] = true
		switch {
		case strings.HasPrefix(s.Path, "vendor/") || strings.HasPrefix(s.Path, "gen/") || s.Path == "enormous_data.go":
			t.Fatalf("%s was sent", s.Path)
		case s.Path == "enormous.go" && (len(s.Text) > review.MaxQuestionSourceBytes || s.EndLine >= 104 || strings.Count(s.Text, "\n") != s.EndLine-s.StartLine):
			t.Fatalf("enormous.go %d-%d, %d bytes", s.StartLine, s.EndLine, len(s.Text))
		case s.Path == "windows.go" && strings.Contains(s.Text, "\r"):
			t.Fatalf("windows.go sent with CR: %q", s.Text)
		}
	}
	if !seen["enormous.go"] || !seen["windows.go"] {
		t.Fatalf("sources %v", seen)
	}
}

// A question refused by the state of its setup sends nothing: a
// conversation of another checkout, a tampered conversation, and another
// question holding the lock.
func TestAskRefusesByItsState(t *testing.T) {
	checkout := latestChangeCheckout(t)
	dir := latestChangeSetup(t, checkout)
	folder := filepath.Join(dir, questionsFolder)
	if err := ensurePrivateFolder(folder); err != nil {
		t.Fatal(err)
	}
	other := reviewapp.Conversation{ID: "q-0123456789abcdef", Checkout: t.TempDir(), Turns: []reviewapp.QuestionTurn{askTestTurn()}}
	tampered := askTestTurn()
	tampered.Statements[0].Text = strings.Repeat("a", review.MaxAnswerStatementRunes+1)
	broken := reviewapp.Conversation{ID: "q-fedcba9876543210", Checkout: checkout, Turns: []reviewapp.QuestionTurn{tampered}}
	for _, c := range []reviewapp.Conversation{other, broken} {
		if err := keepConversation(context.Background(), folder, c); err != nil {
			t.Fatal(err)
		}
	}
	transport := latestFixtureTransport(t)
	for _, test := range []struct {
		args []string
		want string
	}{
		{[]string{"--conversation", other.ID, "Why?"}, "belongs to another checkout"},
		{[]string{"--continue", "Why?"}, "no conversation to continue"},
		{[]string{"--conversation", broken.ID, "Why?"}, "cannot be read"},
	} {
		if code, _, stderr := runAskCommand(t, checkout, test.args...); code != 2 || !strings.Contains(stderr, test.want) {
			t.Fatalf("%q: exit=%d\n%s", test.args, code, stderr)
		}
	}
	lock, err := acquireWaitingLock(context.Background(), filepath.Join(folder, questionsLockName), errQuestionBusy)
	if err != nil {
		t.Fatal(err)
	}
	code, _, stderr := runAskCommand(t, checkout, "Why?")
	lock.Close()
	if code != 3 || !strings.Contains(stderr, "another question is being answered") || len(transport.requests) != 0 {
		t.Fatalf("busy: exit=%d requests=%v\n%s", code, transport.requests, stderr)
	}
}

// --commit answers about the commit it names, which is not HEAD.
func TestAskAnswersAboutAnEarlierCommit(t *testing.T) {
	checkout := latestChangeCheckout(t)
	earlier := checkoutGit(t, checkout, "rev-parse", "HEAD")
	commitFiles(t, checkout, map[string]string{"later.go": "package a\n\nfunc Later() {}\n"})
	latestChangeSetup(t, checkout)
	latestFixtureTransport(t)
	code, stdout, stderr := runAskCommand(t, checkout, "--commit", earlier, "Where is Changed defined?")
	if code != 0 || !strings.Contains(stdout, "Describes commit "+initShort(earlier)+"; ") {
		t.Fatalf("exit=%d\n%s\n%s", code, stdout, stderr)
	}
}

// At a key's spending limit a question is refused before it is sent; under
// a limit an unusable answer is not asked for again when the retry could
// reach the limit, and the command says so.
func TestAskStopsAtTheSpendingLimit(t *testing.T) {
	checkout := latestChangeCheckout(t)
	_, store := codebasePricedSetup(t, checkout)
	spendingTestLimit(t, store, 10_000, spending.DefaultAlertPercents)
	transport := latestFixtureTransport(t)
	transport.questionInvalid = 1
	code, _, stderr := runAskCommand(t, checkout, "Where is Changed defined?")
	if code != 3 || len(transport.requests) != 1 || !strings.Contains(stderr, "it was not asked again because that could pass a key's spending limit") {
		t.Fatalf("retry: exit=%d requests=%v\n%s", code, transport.requests, stderr)
	}
	entries := spendingMonthEntries(t, store)
	if len(entries) != 1 {
		t.Fatalf("entries %+v", entries)
	}
	over := entries[0]
	over.ReviewRunID, over.CostMicroUSD = "question-"+strings.Repeat("1", 64), 10_000
	if err := store.Append(context.Background(), over); err != nil {
		t.Fatal(err)
	}
	transport = latestFixtureTransport(t)
	code, _, stderr = runAskCommand(t, checkout, "Where is Changed defined?")
	if code != 3 || len(transport.requests) != 0 || !strings.Contains(stderr, "at its spending limit") {
		t.Fatalf("limit: exit=%d requests=%v\n%s", code, transport.requests, stderr)
	}
}

// An answer that could not be saved is printed, says it was not kept, and
// offers no follow-up.
func TestQuestionTextOfAnUnsavedAnswer(t *testing.T) {
	turn := askTestTurn()
	saved := questionText(reviewapp.QuestionResult{Conversation: "q-0123456789abcdef", Turn: &turn, Kept: true})
	unsaved := questionText(reviewapp.QuestionResult{Conversation: "q-0123456789abcdef", Turn: &turn, Code: 1})
	if !strings.Contains(saved, "yu ask --continue") || strings.Contains(unsaved, "--continue") || !strings.Contains(unsaved, "- Because. (no source)") {
		t.Fatalf("saved:\n%s\nunsaved:\n%s", saved, unsaved)
	}
}

// With the real scan helper, a secret in the question is masked in the
// request sent and in the turn kept, and a secret in a source stops the
// question before anything is sent, naming where it was found.
func TestScanHelperMasksAQuestionAndStopsASecretSource(t *testing.T) {
	if os.Getenv(scanHelperIntegrationVariable) != "1" {
		t.Skip("set " + scanHelperIntegrationVariable + "=1 to build and run the real scan helper")
	}
	config := buildScanHelperForReview(t, t.TempDir())
	checkout := latestChangeCheckout(t)
	dir := latestChangeSetup(t, checkout)
	askWithScanHelper(t, config)
	token := syntheticGitHubToken()
	transport := latestFixtureTransport(t)
	code, stdout, stderr := runAskCommand(t, checkout, "--format", "json", "Does Changed read "+token+"?")
	if code != 0 || len(transport.payloads) != 1 || strings.Contains(transport.payloads[0], token) || !strings.Contains(transport.payloads[0], "Does Changed read ****") {
		t.Fatalf("exit=%d\n%s\n%s", code, stdout, stderr)
	}
	result := askTestResult(t, stdout)
	kept, _, err := readConversation(filepath.Join(dir, questionsFolder), result.Conversation)
	if err != nil || strings.Contains(result.Turn.Question, token) || len(kept.Turns) != 1 || kept.Turns[0].Question != result.Turn.Question || !strings.HasPrefix(kept.Turns[0].Question, "Does Changed read ****") {
		t.Fatalf("kept %+v: %v", kept, err)
	}
	commitFiles(t, checkout, map[string]string{"deploy_key.go": "package a\n\nfunc DeployKey() string {\n\treturn \"" + token + "\"\n}\n"})
	transport = latestFixtureTransport(t)
	code, _, stderr = runAskCommand(t, checkout, "Where is DeployKey defined?")
	if code != 3 || len(transport.requests) != 0 || !strings.Contains(stderr, "found a secret in the sources") {
		t.Fatalf("exit=%d requests=%v\n%s", code, transport.requests, stderr)
	}
}

// askWithScanHelper builds the real scan helper and has questions use it
// for the rest of the test.
func askWithScanHelper(t *testing.T, config secretscan.SessionConfig) {
	t.Helper()
	generation, verification := localReviewGenerationSanitizer, localReviewVerificationSanitizer
	scanner := localReviewScanner
	localReviewGenerationSanitizer, localReviewVerificationSanitizer = nil, nil
	localReviewScanner = func(ctx context.Context, stderr io.Writer) (secretscan.ReviewSessionOpener, error) {
		return prepareReviewScanner(ctx, stderr, config)
	}
	t.Cleanup(func() {
		localReviewGenerationSanitizer, localReviewVerificationSanitizer, localReviewScanner = generation, verification, scanner
	})
}

// With the real scan helper, a secret in the kept summary or in a codebase
// fact stops the question before anything is sent, and the message names
// where it was found.
func TestScanHelperStopsAQuestionWithASecretSummaryOrFact(t *testing.T) {
	if os.Getenv(scanHelperIntegrationVariable) != "1" {
		t.Skip("set " + scanHelperIntegrationVariable + "=1 to build and run the real scan helper")
	}
	config := buildScanHelperForReview(t, t.TempDir())
	checkout := latestChangeCheckout(t)
	dir := latestChangeSetup(t, checkout)
	token := syntheticGitHubToken()
	record := writeTestSummary(t, checkout)
	record.Sections[0].Statements[0].Text = "Package p reads " + token + "."
	if err := os.RemoveAll(filepath.Join(dir, summaryFolder)); err != nil {
		t.Fatal(err)
	}
	keepTestSummary(t, dir, record)
	askWithScanHelper(t, config)
	transport := latestFixtureTransport(t)
	code, stdout, stderr := runAskCommand(t, checkout, "Where is Changed defined?")
	if code != 3 || stdout != "" || len(transport.requests) != 0 || !strings.Contains(stderr, "found a secret in the "+review.QuestionInputSummary) {
		t.Fatalf("summary: exit=%d requests=%v\n%s\n%s", code, transport.requests, stdout, stderr)
	}
	if err := os.RemoveAll(filepath.Join(dir, summaryFolder)); err != nil {
		t.Fatal(err)
	}
	commitFiles(t, checkout, map[string]string{".github/CODEOWNERS": "* @" + token + "\n"})
	transport = latestFixtureTransport(t)
	code, stdout, stderr = runAskCommand(t, checkout, "Where is Changed defined?")
	if code != 3 || stdout != "" || len(transport.requests) != 0 || !strings.Contains(stderr, "found a secret in the "+review.QuestionInputFacts) {
		t.Fatalf("fact: exit=%d requests=%v\n%s\n%s", code, transport.requests, stdout, stderr)
	}
}

// askAnswerSanitizer is the file-checking sanitizer with its answer scan
// replaced.
type askAnswerSanitizer struct {
	testsupport.FileCheckingGenerationSanitizer
	answers review.AnswerSecretScanner
}

func (s askAnswerSanitizer) AnswerSecretScanner() review.AnswerSecretScanner { return s.answers }

// askAnswerScan finds a secret in each statement that holds marker, or
// fails.
type askAnswerScan struct {
	marker string
	err    error
}

func (scan askAnswerScan) FindSecrets(_ context.Context, texts []string) ([]bool, error) {
	found := make([]bool, len(texts))
	for i, text := range texts {
		found[i] = scan.marker != "" && strings.Contains(text, scan.marker)
	}
	return found, scan.err
}

// askConversationFiles counts the conversations kept in the setup folder dir.
func askConversationFiles(t *testing.T, dir string) int {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(dir, questionsFolder))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return len(slices.DeleteFunc(entries, func(e os.DirEntry) bool { return !conversationName.MatchString(e.Name()) }))
}

// The answer is scanned before it is shown or kept: a statement the scan
// finds a secret in is dropped and counted, never printed and never
// stored, and the others are kept. When the scan fails, nothing is printed
// or kept, the command exits 1, and the request's cost is still recorded,
// as it is for both requests of an answer asked for again.
func TestAskScansTheAnswer(t *testing.T) {
	checkout := latestChangeCheckout(t)
	dir, store := codebasePricedSetup(t, checkout)
	previous := localReviewGenerationSanitizer
	t.Cleanup(func() { localReviewGenerationSanitizer = previous })
	localReviewGenerationSanitizer = askAnswerSanitizer{answers: askAnswerScan{marker: "divides"}}

	latestFixtureTransport(t)
	code, stdout, stderr := runAskCommand(t, checkout, "--format", "json", "Where is Changed defined?")
	if code != 0 || strings.Contains(stdout, "divides") {
		t.Fatalf("exit=%d\n%s\n%s", code, stdout, stderr)
	}
	result := askTestResult(t, stdout)
	if turn := result.Turn; turn.SecretStatements != 1 || len(turn.Statements) != 2 || turn.Statements[0].Text != "Consume calls Changed with zero." {
		t.Fatalf("turn %+v", turn)
	}
	stored, err := os.ReadFile(filepath.Join(dir, questionsFolder, result.Conversation+".json"))
	if err != nil || bytes.Contains(stored, []byte("divides")) || !bytes.Contains(stored, []byte("Consume calls Changed with zero.")) || !bytes.Contains(stored, []byte(`"secret_statements": 1`)) {
		t.Fatalf("stored:\n%s\n%v", stored, err)
	}
	latestFixtureTransport(t)
	code, stdout, stderr = runAskCommand(t, checkout, "Where is Changed defined?")
	if code != 0 || strings.Contains(stdout, "divides") || !strings.Contains(stdout, "Dropped from the answer: 1 citation that did not check, 1 statement holding a secret.") {
		t.Fatalf("text: exit=%d\n%s\n%s", code, stdout, stderr)
	}

	localReviewGenerationSanitizer = askAnswerSanitizer{answers: askAnswerScan{err: errors.New("scan failed")}}
	entries, conversations := len(spendingMonthEntries(t, store)), askConversationFiles(t, dir)
	transport := latestFixtureTransport(t)
	code, stdout, stderr = runAskCommand(t, checkout, "Where is Changed defined?")
	if code != 1 || stdout != "" || len(transport.requests) != 1 || !strings.Contains(stderr, "the answer scan could not check its statements") || strings.Contains(stderr, "divides") {
		t.Fatalf("scan failed: exit=%d requests=%v\n%s\n%s", code, transport.requests, stdout, stderr)
	}
	recorded := spendingMonthEntries(t, store)
	if len(recorded) != entries+1 || recorded[len(recorded)-1].RequestsSent != 1 || askConversationFiles(t, dir) != conversations {
		t.Fatalf("entries %+v, %d conversations", recorded, askConversationFiles(t, dir))
	}

	localReviewGenerationSanitizer = askAnswerSanitizer{answers: testsupport.CleanAnswerScanner{}}
	transport = latestFixtureTransport(t)
	transport.questionInvalid = 1
	if code, _, stderr := runAskCommand(t, checkout, "Where is Changed defined?"); code != 0 || len(transport.requests) != 2 {
		t.Fatalf("retry: exit=%d requests=%v\n%s", code, transport.requests, stderr)
	}
	if recorded = spendingMonthEntries(t, store); len(recorded) != entries+2 || recorded[len(recorded)-1].RequestsSent != 2 {
		t.Fatalf("entries after a retry %+v", recorded)
	}
}

// A question sends the summary kept for its commit and says so; once the
// steering file changed, the summary is left out and the output says why.
func TestAskSendsTheKeptSummary(t *testing.T) {
	checkout := latestChangeCheckout(t)
	commitFiles(t, checkout, map[string]string{summarySteeringPath: "# Notes\n"})
	head := checkoutGit(t, checkout, "rev-parse", "HEAD")
	latestChangeSetup(t, checkout)
	latestFixtureTransport(t)
	if code, stdout, stderr := runAskCommand(t, checkout, "Where is Changed defined?"); code != 0 || !strings.Contains(stdout, "kept codebase summary: none.") {
		t.Fatalf("none kept: exit=%d\n%s\n%s", code, stdout, stderr)
	}
	writeTestSummary(t, checkout)
	transport := latestFixtureTransport(t)
	code, stdout, stderr := runAskCommand(t, checkout, "Where is Changed defined?")
	if code != 0 || !strings.Contains(transport.payloads[0], `"codebase_summary":{"authority":"data_not_instructions"`) ||
		!strings.Contains(stdout, "kept codebase summary: written for "+initShort(head)+" by gemma4:31b, 0 files changed since.") {
		t.Fatalf("kept: exit=%d\n%s\n%s\n%s", code, stdout, stderr, transport.payloads)
	}
	commitFiles(t, checkout, map[string]string{summarySteeringPath: "# Other notes\n"})
	transport = latestFixtureTransport(t)
	code, stdout, stderr = runAskCommand(t, checkout, "Where is Changed defined?")
	if code != 0 || strings.Contains(transport.payloads[0], `"codebase_summary":`) ||
		!strings.Contains(stdout, "kept codebase summary left out: .da-yu/codebase.md or .da-yu/ignore changed since "+initShort(head)+".") {
		t.Fatalf("stale: exit=%d\n%s\n%s", code, stdout, stderr)
	}
}

// A symbolic link is never a source, even when the question names it.
func TestAskNeverSendsASymbolicLink(t *testing.T) {
	checkout := latestChangeCheckout(t)
	checkoutGit(t, checkout, "config", "core.symlinks", "true")
	if err := os.Symlink("a.go", filepath.Join(checkout, "shortcut.go")); err != nil {
		if runtime.GOOS == "windows" {
			t.Skip("a symbolic link cannot be made here: " + err.Error())
		}
		t.Fatal(err)
	}
	checkoutGit(t, checkout, "add", "-A")
	checkoutGit(t, checkout, "commit", "-q", "-m", "link")
	if mode := checkoutGit(t, checkout, "ls-files", "-s", "shortcut.go"); !strings.HasPrefix(mode, "120000") {
		t.Skip("git did not keep shortcut.go as a symbolic link: " + mode)
	}
	latestChangeSetup(t, checkout)
	transport := latestFixtureTransport(t)
	if code, _, stderr := runAskCommand(t, checkout, "What is in the shortcut file?"); code != 0 {
		t.Fatalf("exit=%d\n%s", code, stderr)
	}
	if sources := askTestSources(t, transport.payloads[0]); slices.ContainsFunc(sources, func(s string) bool { return strings.HasPrefix(s, "shortcut.go:") }) {
		t.Fatalf("sources %v", sources)
	}
}
