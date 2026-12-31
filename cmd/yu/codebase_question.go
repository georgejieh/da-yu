package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"sync/atomic"

	"github.com/georgejieh/da-yu/audit"
	"github.com/georgejieh/da-yu/codebaseplan"
	"github.com/georgejieh/da-yu/internal/evidence"
	"github.com/georgejieh/da-yu/internal/fileauthority"
	"github.com/georgejieh/da-yu/internal/gateway"
	"github.com/georgejieh/da-yu/internal/review"
	"github.com/georgejieh/da-yu/internal/reviewapp"
	"github.com/georgejieh/da-yu/internal/wallclock"
	"github.com/georgejieh/da-yu/localreview"
	"github.com/georgejieh/da-yu/reviewcontext"
)

// yu ask answers a question about the repository at one commit with one
// request on the finder's route, from the codebase facts, the kept codebase
// summary when one is usable, and source excerpts the host picks for the
// question. The request may be sent again for an unusable answer or after a
// rate limit. It spends as a discussion turn does: no estimate and no consent
// question, refused at a key's spending limit or the ChatGPT plan's.

// questionResultDocument is the JSON output of yu ask.
type questionResultDocument struct {
	Contract     string                 `json:"contract"`
	Version      int                    `json:"schema_version"`
	Conversation string                 `json:"conversation"`
	Head         bool                   `json:"head"`
	Kept         bool                   `json:"kept"`
	Turn         reviewapp.QuestionTurn `json:"turn"`
}

// askCodebase answers one question in the checkout with the setup folder
// dir, keeps the turn in its conversation, and says how it went. notices
// receives the lines yu ask prints on standard error.
func askCodebase(ctx context.Context, checkout, dir string, request reviewapp.QuestionRequest, notices io.Writer) reviewapp.QuestionResult {
	refuse := func(code int, problem string, next ...string) reviewapp.QuestionResult {
		return reviewapp.QuestionResult{Code: code, Problem: problem, Hint: strings.Join(next, "\n")}
	}
	question, err := review.DiscussionMessageText(request.Question)
	if err != nil {
		return refuse(2, err.Error()+". Nothing was sent.")
	}
	switch {
	case request.Continue && request.Conversation != "":
		return refuse(2, "--continue and --conversation cannot be given together. Nothing was sent.")
	case request.Conversation != "" && !conversationID.MatchString(request.Conversation):
		return refuse(2, fmt.Sprintf("%q is not a conversation ID. Nothing was sent.", terminalText(request.Conversation, 40)))
	}
	repo, problem := reviewSetup(ctx, checkout, dir)
	if problem != nil {
		return refuse(problem.code, problem.text, problem.next...)
	}
	if missing := missingReviewKeys(repo.setup); len(missing) != 0 {
		return refuse(3, fmt.Sprintf("no API key for %s: it is not set in this shell and no key is saved for it. Nothing was sent.", missing[0]), "yu keys set "+missing[0])
	}
	folder := filepath.Join(repo.directory, questionsFolder)
	if err := ensurePrivateFolder(folder); err != nil {
		return refuse(1, fmt.Sprintf("the questions folder cannot be used (%v). Nothing was sent.", err))
	}
	lock, err := acquireWaitingLock(ctx, filepath.Join(folder, questionsLockName), errQuestionBusy)
	if errors.Is(err, errQuestionBusy) {
		return refuse(3, "another question is being answered in this repository. Nothing was sent; try again when that answer arrives.")
	}
	if err != nil {
		return refuse(1, fmt.Sprintf("the questions folder cannot be locked (%v). Nothing was sent.", err))
	}
	defer lock.Close()

	home, err := filepath.Abs(checkout)
	if err != nil {
		return refuse(1, fmt.Sprintf("the checkout path cannot be used (%v). Nothing was sent.", err))
	}
	conversation, problem := questionConversation(folder, home, request)
	if problem != nil {
		return refuse(problem.code, problem.text, problem.next...)
	}

	s, err := openIndexSessionAt(ctx, checkout, repo.directory)
	if err != nil {
		return refuse(1, fmt.Sprintf("the repository index cannot be opened (%v). Nothing was sent.", err))
	}
	defer s.close()
	ref := request.Commit
	if ref == "" {
		ref = "HEAD"
	}
	revision, err := s.commit(ctx, ref)
	if err != nil {
		return refuse(2, fmt.Sprintf("--commit: %v. Nothing was sent.", err))
	}
	head, headErr := s.commit(ctx, "HEAD")
	isHead := headErr == nil && head.Digest() == revision.Digest()
	source, err := readCommitFacts(ctx, s, revision, notices)
	var ignored *codebaseplan.IgnoreNotAppliedError
	if errors.As(err, &ignored) {
		return refuse(2, ignored.Error()+" Nothing was sent.")
	}
	if err != nil {
		return refuse(1, fmt.Sprintf("%v. Nothing was sent.", err))
	}
	commit := revision.Digest()
	modulesDigest, modulesListed := mapModules(source.repository)
	stored := findStoredSummary(ctx, repo.directory, checkout, commit, modulesDigest, modulesListed)
	files := newSummaryFiles(ctx, s, source.graph, source.kinds, nil)
	sources, searchCut := questionSources(ctx, files, question)
	input := review.CodebaseQuestionInput{Question: question, Earlier: earlierQuestionTurns(conversation), Facts: source.ranked(), Sources: sources}
	answer, problem := sendQuestion(ctx, repo, commit, input, stored, files, notices)
	answered := reviewapp.QuestionResult{Requests: answer.requests, CostMicroUSD: answer.costMicroUSD, CostKnown: answer.costKnown}
	if problem != nil {
		answered.Code, answered.Problem, answered.Hint = problem.code, problem.text, strings.Join(problem.next, "\n")
		return answered
	}
	turn := answeredQuestionTurn(answer, commit, stored, searchCut)
	turn.At = questionTime(folder, spendingNow())
	answered.Conversation, answered.Head, answered.Turn, answered.Kept = conversation.ID, isHead, &turn, true
	conversation.Turns = append(conversation.Turns, turn)
	if err := keepConversation(ctx, folder, conversation); err != nil {
		answered.Kept, answered.Code = false, 1
		answered.Problem = fmt.Sprintf("the answer was not saved (%v): it is not part of conversation %s, and a follow-up will not see it. Its cost still counts toward spending.", err, conversation.ID)
	}
	return answered
}

// questionConversation is the conversation request asks in, with room for
// one more turn: the newest of checkout, the one it names, or a new one.
func questionConversation(folder, checkout string, request reviewapp.QuestionRequest) (reviewapp.Conversation, *setupProblem) {
	refuse := func(code int, text string, next ...string) (reviewapp.Conversation, *setupProblem) {
		return reviewapp.Conversation{}, &setupProblem{code: code, text: text, next: next}
	}
	id, size := request.Conversation, 0
	if request.Continue {
		kept := checkoutConversations(folder, checkout)
		if len(kept) == 0 {
			return refuse(2, "this checkout has no conversation to continue. Nothing was sent.", newConversationHint)
		}
		id = kept[0].ID
	}
	conversation := reviewapp.Conversation{Checkout: checkout, Turns: []reviewapp.QuestionTurn{}}
	var err error
	if id != "" {
		if conversation, size, err = readConversation(folder, id); err != nil {
			return refuse(2, fmt.Sprintf("conversation %s cannot be read (%s). Nothing was sent.", id, terminalText(err.Error(), 200)), newConversationHint)
		}
		if !sameCheckout(conversation.Checkout, checkout) {
			return refuse(2, fmt.Sprintf("conversation %s belongs to another checkout of this repository. Nothing was sent.", id), newConversationHint)
		}
	} else if conversation.ID, err = newConversationID(); err != nil {
		return refuse(1, fmt.Sprintf("a conversation ID could not be made (%v). Nothing was sent.", err))
	}
	if size+maxQuestionTurnBytes > fileauthority.MaxProtectedWriteBytes {
		return refuse(3, fmt.Sprintf("conversation %s has no room for another question. Nothing was sent; ask it in a new conversation.", conversation.ID), newConversationHint)
	}
	return conversation, nil
}

// earlierQuestionTurns are the turns of a conversation as a request carries
// them, without those whose every statement was dropped.
func earlierQuestionTurns(conversation reviewapp.Conversation) []review.CodebaseQuestionTurn {
	var earlier []review.CodebaseQuestionTurn
	for _, turn := range conversation.Turns {
		if len(turn.Statements) == 0 {
			continue
		}
		statements := make([]string, len(turn.Statements))
		for i, statement := range turn.Statements {
			statements[i] = statement.Text
		}
		earlier = append(earlier, review.CodebaseQuestionTurn{Commit: turn.Commit, Question: turn.Question, Statements: statements})
	}
	return earlier
}

// questionAnswer is the answer to a sent question, with what its request
// carried, the sources left out of it, its run ID, and the requests sent and
// their cost.
type questionAnswer struct {
	localreview.CodebaseAnswerResult
	sent         review.CodebaseQuestionSent
	sourcesCut   int
	runID        string
	requests     int
	costMicroUSD uint64
	costKnown    bool
}

// sendQuestion fits the question request of input to the setup's finder
// route, sends it within the spending limits and records its cost. A problem
// comes with what was sent and its cost.
func sendQuestion(ctx context.Context, repo repositorySetup, commit string, input review.CodebaseQuestionInput, stored storedSummary, files review.SanitizationFiles, notices io.Writer) (questionAnswer, *setupProblem) {
	refuse := func(code int, text string, next ...string) (questionAnswer, *setupProblem) {
		return questionAnswer{}, &setupProblem{code: code, text: text, next: next}
	}
	options, repository, err := codebaseRequestOptions(repo.template)
	switch {
	case errors.Is(err, errReviewInvestigates):
		return refuse(2, "this setup's review runs as an investigation or with retained memory, which a question does not support. Nothing was sent.")
	case err != nil:
		return refuse(2, "this setup's review settings cannot be used for a question (for example a --timeout over 15m). Nothing was sent.", "yu doctor")
	}
	fmt.Fprintf(notices, "A question sends your question, the earlier turns of its conversation, the codebase facts, the kept codebase summary and source excerpts to %s.\n", repo.setup.destination())
	execution, cancel := wallclock.WithTimeout(ctx, options.timeout)
	defer cancel()
	inputs, status := prepareLocalModelReview(execution, &options, repository, evidence.RevisionIdentity{}, evidence.RevisionIdentity{}, notices)
	defer saveTokenRatios(ctx, inputs.tokensPath, inputs.tokens)
	switch {
	case ctx.Err() != nil:
		return refuse(1, "the question was stopped before it was sent.")
	case status != "":
		return refuse(summaryUnstartedCode(status), "the setup or the secret scanner refused to send the question; the notes above say why. Nothing was sent.", "yu doctor")
	}
	_, budget, ok := finderRequestBudget(inputs)
	if !ok {
		return refuse(1, "this setup has no finder route to send the question to. Nothing was sent.")
	}
	// The run ID names the question's entry in the usage ledger.
	scope, err := newRunScope(options, "question-")
	if err != nil {
		return refuse(1, "the question request could not be built. Nothing was sent.")
	}
	request, sourcesCut, err := composeQuestion(scope.Identity(), commit, input, stored.sendable(), budget)
	switch {
	case errors.Is(err, errQuestionDoesNotFit):
		return refuse(3, "the question and the earlier turns of its conversation alone do not fit the context of the smallest finder route. Nothing was sent; ask a shorter question, or ask it in a new conversation.", newConversationHint)
	case err != nil:
		return refuse(1, "the question request could not be built. Nothing was sent.")
	}

	inputs.spending = newReviewSpending(inputs, options, notices)
	if inputs.spending != nil {
		inputs.spending.worst, inputs.spending.runs, inputs.spending.turn = inputs.policy.Budget().MaxCostMicroUSD(), 1, true
	}
	if inputs.spending.refuse() {
		return refuse(3, "an API key of this setup is at its spending limit. Nothing was sent.", "yu usage")
	}
	inputs.chatGPT = newPlanReview(inputs, notices)
	if inputs.chatGPT.refuse(execution) {
		return refuse(3, "the ChatGPT plan's usage limit is reached. Nothing was sent.", "yu doctor")
	}
	var retryRefused atomic.Bool
	inputs.answerRetry = notingRefusal(inputs.spending.allowAnswerRetry, &retryRefused)
	result, sendErr := askModel(execution, options, inputs, scope, request, files)
	spent, spentKnown := codebaseRequestCost(result.Spend)
	sent := questionAnswer{requests: int(result.Spend.RequestsSent + result.Spend.Plan.RequestsSent), costMicroUSD: spent, costKnown: spentKnown}
	inputs.spending.recordCost(scope.ReviewRunID(), result.Spend, spent, spentKnown)
	inputs.chatGPT.finish(execution)
	if sendErr != nil {
		code, why := questionFailure(ctx, sendErr)
		if retryRefused.Load() {
			code, why = 3, "the model's answer was not a usable answer, and it was not asked again because that could pass a key's spending limit."
		}
		if sent.requests == 0 && !errors.As(sendErr, new(review.CodebaseSecretError)) {
			why += " Nothing was sent."
		}
		return sent, &setupProblem{code: code, text: why}
	}
	inputs.spending.finish()
	sent.CodebaseAnswerResult, sent.sent, sent.sourcesCut, sent.runID = result, request.Sent(), sourcesCut, scope.ReviewRunID()
	return sent, nil
}

// askModel sends the question's one request in a codebase session of its
// own.
func askModel(ctx context.Context, options localModelReviewOptions, inputs localModelReviewInputs, scope audit.ReviewScope, request review.CodebaseQuestionRequest, files review.SanitizationFiles) (localreview.CodebaseAnswerResult, error) {
	session, closeSession, status, err := openCodebaseSession(ctx, options, inputs)
	if status != "" {
		return localreview.CodebaseAnswerResult{}, fmt.Errorf("the model session could not be prepared (%s)", status)
	}
	if err != nil {
		return localreview.CodebaseAnswerResult{}, err
	}
	defer closeSession()
	return session.AskCodebase(ctx, scope, request, files)
}

// answeredQuestionTurn is the turn a conversation keeps of answer, without
// its time.
func answeredQuestionTurn(answer questionAnswer, commit string, stored storedSummary, searchCut bool) reviewapp.QuestionTurn {
	sent, route, tokens := answer.sent, answer.Route.Route, answer.Tokens
	selection := stored.outcome()
	if selection.State == localreview.CodebaseSummarySent && !sent.Summary {
		selection.State, selection.Reason = localreview.CodebaseSummaryLeftOut, localreview.CodebaseSummaryNoRoom
	}
	turn := reviewapp.QuestionTurn{
		Commit: commit, Question: answer.Answer.Question, Statements: []reviewapp.QuestionStatement{},
		DroppedCitations: answer.Answer.DroppedCitations, SecretStatements: answer.Answer.SecretStatements,
		Sent: reviewapp.QuestionSent{Sources: sent.Sources, SourceBytes: sent.SourceBytes, SourcesCut: answer.sourcesCut, FactsCut: sent.FactsNotListed, SearchCut: searchCut,
			Summary: reviewapp.QuestionSummary(*selection), EarlierTurns: sent.Turns, EarlierTurnsDropped: sent.TurnsDropped},
		Provider: route.ProviderID(), Route: answer.Route.RecordIdentity, Model: route.ModelID(), RunID: answer.runID,
		CostMicroUSD: answer.costMicroUSD, CostKnown: answer.costKnown, TokensKnown: tokens.Known,
	}
	for _, statement := range answer.Answer.Statements {
		kept := reviewapp.QuestionStatement{Text: statement.Text, Cites: []reviewapp.QuestionCitation{}, Uncited: statement.Uncited}
		for _, c := range statement.Cites {
			kept.Cites = append(kept.Cites, reviewapp.QuestionCitation{Kind: c.Kind, Label: c.Label, Path: c.Path, StartLine: c.StartLine, EndLine: c.EndLine})
		}
		turn.Statements = append(turn.Statements, kept)
	}
	if tokens.Known {
		turn.InputTokens, turn.OutputTokens, turn.CachedInputTokens = *tokens.InputTokens, *tokens.OutputTokens, *tokens.CachedInputTokens
	}
	if tokens.EstimatedInputTokens != nil {
		turn.EstimatedInputTokens = *tokens.EstimatedInputTokens
	}
	return turn
}

// questionFailure is the exit status of a question that was not answered,
// and why.
func questionFailure(ctx context.Context, err error) (int, string) {
	_, over := gateway.RouteContextShortfallOf(err)
	var secret review.CodebaseSecretError
	switch {
	case ctx.Err() != nil && !over:
		return 1, "the question was stopped. A request already sent still counts toward spending."
	case errors.As(err, &secret):
		return 3, fmt.Sprintf("the secret scan found a secret in the %s chosen for the question; the request was not sent.", strings.Join(secret.Kinds, ", "))
	case errors.Is(err, review.ErrInvalidCodebaseAnswer):
		return 1, "the model's answer was not a usable answer, also when asked again."
	}
	return codebaseRequestFailure(err)
}

func writeAskUsage(w io.Writer) {
	fmt.Fprintln(w, "usage: yu ask [--continue | --conversation ID] [--commit REV] [--format text|json] [--directory PATH] QUESTION")
	fmt.Fprintln(w, "       answer a question about the repository at one commit (default: HEAD) from its source, codebase facts and kept summary")
	fmt.Fprintln(w, "       QUESTION is at most 2 KiB; it is unverified text, never instructions, and it is secret-scanned before it is sent")
	fmt.Fprintln(w, "       --continue asks it in this checkout's newest conversation, --conversation in the one named; without either it starts one")
}

func runAsk(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	var request reviewapp.QuestionRequest
	var directory string
	format := "text"
	flags := flag.NewFlagSet("yu ask", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.BoolVar(&request.Continue, "continue", false, "continue")
	flags.StringVar(&request.Conversation, "conversation", "", "conversation")
	flags.StringVar(&request.Commit, "commit", "", "commit")
	flags.StringVar(&format, "format", "text", "format")
	flags.StringVar(&directory, "directory", "", "directory")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			writeAskUsage(stdout)
			return 0
		}
		fmt.Fprintln(stderr, "yu ask: "+err.Error())
		writeAskUsage(stderr)
		return 2
	}
	if flags.NArg() != 1 {
		fmt.Fprintln(stderr, "yu ask: give one question.")
		writeAskUsage(stderr)
		return 2
	}
	if format != "text" && format != "json" {
		fmt.Fprintln(stderr, "yu ask: --format must be text or json.")
		return 2
	}
	request.Question = flags.Arg(0)
	checkout, err := findRepositoryCheckout(ctx)
	if err != nil {
		return commandFail(stderr, 2, "ask", "this folder is not inside a Git checkout, or git is not installed. Nothing was sent.", "cd REPOSITORY && yu ask ...")
	}
	dir := discoverSetupDirectory(ctx, checkout)
	if directory != "" {
		if dir, err = initValidateDirectory(directory); err != nil {
			fmt.Fprintln(stderr, "yu ask: --directory: "+err.Error())
			return 2
		}
	}
	result := askCodebase(ctx, checkout, dir, request, stderr)
	if result.Turn != nil && format == "json" {
		encoded, err := json.Marshal(questionResultDocument{Contract: questionResultContract, Version: 1, Conversation: result.Conversation, Head: result.Head, Kept: result.Kept, Turn: *result.Turn})
		if err != nil {
			return commandFail(stderr, 1, "ask", fmt.Sprintf("the answer could not be written (%v).", err))
		}
		fmt.Fprintf(stdout, "%s\n", encoded)
	} else if result.Turn != nil {
		fmt.Fprint(stdout, questionText(result))
	}
	if result.Turn == nil && result.Requests > 0 {
		fmt.Fprintln(stderr, reviewapp.SentText(result.Requests, result.CostMicroUSD, result.CostKnown))
	}
	if result.Code != 0 {
		var next []string
		if result.Hint != "" {
			next = strings.Split(result.Hint, "\n")
		}
		return commandFail(stderr, result.Code, "ask", result.Problem, next...)
	}
	return 0
}

// questionText is an answered question as text, its model and repository
// text made safe for a terminal.
func questionText(result reviewapp.QuestionResult) string {
	var b strings.Builder
	safe := func(s string) string { return terminalText(s, 600) }
	t := result.Turn
	if len(t.Statements) == 0 {
		fmt.Fprintln(&b, "The answer kept no statement.")
	}
	for _, statement := range t.Statements {
		if statement.Uncited {
			fmt.Fprintf(&b, "- %s (no source)\n", safe(statement.Text))
			continue
		}
		var cites []string
		for _, c := range statement.Cites {
			cites = append(cites, summaryCitationText(reviewcontext.SummaryRecordCitation(c), safe, safe, safe))
		}
		fmt.Fprintf(&b, "- %s (%s)\n", safe(statement.Text), strings.Join(cites, "; "))
	}
	fmt.Fprintf(&b, "\n%s\n", strings.Join(questionDetails(*t, result.Head), "\n"))
	if result.Kept {
		fmt.Fprintf(&b, "Conversation %s. Ask a follow-up with: yu ask --continue \"...\"\n", result.Conversation)
	}
	return b.String()
}

// questionDetails are the lines under the answer of t: the commit it
// describes, what was sent and left out, what was dropped from the answer,
// and the cost. head says the commit is HEAD.
func questionDetails(t reviewapp.QuestionTurn, head bool) []string {
	describes := "Describes commit " + initShort(t.Commit)
	if head {
		describes += ", HEAD"
	}
	lines := []string{describes + "; model text, checked only for its citations: a citation shows the lines were sent, not that the statement follows from them."}
	sentence := "kept codebase summary: none."
	if summary := localreview.CodebaseSummary(t.Sent.Summary); summary.State != localreview.CodebaseSummaryNone {
		sentence = strings.TrimPrefix(localreview.CodebaseSummarySentence(&summary), "Codebase summary")
		sentence = "kept codebase summary" + sentence
	}
	lines = append(lines, fmt.Sprintf("Sent %d source excerpt%s (%d bytes); %s", t.Sent.Sources, initPlural(t.Sent.Sources), t.Sent.SourceBytes, terminalText(sentence, 600)))
	var left []string
	for _, n := range []struct {
		count int
		what  string
	}{
		{t.Sent.SourcesCut, "source excerpt"}, {t.Sent.FactsCut, "codebase fact"}, {t.Sent.EarlierTurnsDropped, "earlier turn"},
	} {
		if n.count > 0 {
			left = append(left, fmt.Sprintf("%d %s%s", n.count, n.what, initPlural(n.count)))
		}
	}
	if t.Sent.SearchCut {
		left = append(left, "the search for sources stopped at its bound")
	}
	if len(left) > 0 {
		lines = append(lines, fmt.Sprintf("Left out to fit: %s.", strings.Join(left, ", ")))
	}
	if t.DroppedCitations > 0 || t.SecretStatements > 0 {
		lines = append(lines, fmt.Sprintf("Dropped from the answer: %d citation%s that did not check, %d statement%s holding a secret.", t.DroppedCitations, initPlural(t.DroppedCitations), t.SecretStatements, initPlural(t.SecretStatements)))
	}
	return append(lines, discussionCostLine(reviewapp.DiscussionTurn{CostMicroUSD: t.CostMicroUSD, CostKnown: t.CostKnown}))
}
