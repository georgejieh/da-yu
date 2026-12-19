package main

import (
	"bytes"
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
	modelhandler "github.com/georgejieh/da-yu/handlers/model"
	"github.com/georgejieh/da-yu/internal/evidence"
	"github.com/georgejieh/da-yu/internal/fileauthority"
	"github.com/georgejieh/da-yu/internal/gateway"
	"github.com/georgejieh/da-yu/internal/review"
	"github.com/georgejieh/da-yu/internal/reviewapp"
	"github.com/georgejieh/da-yu/internal/wallclock"
	"github.com/georgejieh/da-yu/localreview"
	"github.com/georgejieh/da-yu/repoarch"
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
	id, size := request.Conversation, 0
	if request.Continue {
		entries := conversationEntries(folder, home)
		if len(entries) == 0 {
			return refuse(2, "this checkout has no conversation to continue. Nothing was sent.", "yu ask QUESTION")
		}
		id = entries[0].ID
	}
	conversation := reviewapp.Conversation{ID: id, Checkout: home, Turns: []reviewapp.QuestionTurn{}}
	if id != "" {
		if conversation, size, err = readConversation(folder, id); err != nil {
			return refuse(2, fmt.Sprintf("conversation %s cannot be read (%s). Nothing was sent.", id, terminalText(err.Error(), 200)), "yu ask QUESTION")
		}
		if !sameCheckout(conversation.Checkout, home) {
			return refuse(2, fmt.Sprintf("conversation %s belongs to another checkout of this repository. Nothing was sent.", id), "yu ask QUESTION")
		}
	} else if conversation.ID, err = newConversationID(); err != nil {
		return refuse(1, fmt.Sprintf("a conversation ID could not be made (%v). Nothing was sent.", err))
	}
	if size+maxQuestionTurnBytes > fileauthority.MaxProtectedWriteBytes {
		return refuse(3, fmt.Sprintf("conversation %s has no room for another question. Nothing was sent; ask it in a new conversation.", conversation.ID), "yu ask QUESTION")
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
	graph, err := s.ensureIndexed(ctx, revision, notices)
	if err != nil {
		return refuse(1, fmt.Sprintf("%v. Nothing was sent.", err))
	}
	limits := repoarch.DefaultLimits()
	in, err := commitMapInput(ctx, s, graph, limits)
	if err != nil {
		return refuse(1, fmt.Sprintf("a file of the commit could not be read: %v. Nothing was sent.", err))
	}
	m := repoarch.Build(in, limits)
	kinds, notApplied := repoarch.AreaKinds(in, limits)
	if len(notApplied) > 0 {
		return refuse(2, (&codebaseplan.IgnoreNotAppliedError{Reasons: notApplied}).Error()+" Nothing was sent.")
	}
	conventions, err := commitConventions(ctx, s, graph)
	if err != nil {
		return refuse(1, fmt.Sprintf("a file of the commit could not be read: %v. Nothing was sent.", err))
	}
	commit := revision.Digest()
	modulesDigest, modulesListed := mapModules(m)
	stored := findStoredSummary(ctx, repo.directory, checkout, commit, modulesDigest, modulesListed)
	files := newSummaryFiles(ctx, s, graph, kinds, nil)
	sources, searchCut := questionSources(ctx, files, question)
	input := review.CodebaseQuestionInput{Question: question, Facts: rankedSummaryFacts(reviewcontext.SummaryFacts(m, conventions), repoarch.RankModules(m)), Sources: sources}
	for _, turn := range conversation.Turns {
		// A turn whose every statement was dropped has no answer to repeat.
		if len(turn.Statements) == 0 {
			continue
		}
		earlier := review.CodebaseQuestionTurn{Commit: turn.Commit, Question: turn.Question}
		for _, statement := range turn.Statements {
			earlier.Statements = append(earlier.Statements, statement.Text)
		}
		input.Earlier = append(input.Earlier, earlier)
	}

	command := latestReviewCommand(repo.template, "HEAD", "HEAD", latestReviewOptions{})
	options, repository, _, _, err := parseLocalModelReview(command[3:])
	if err != nil {
		return refuse(2, "this setup's review settings cannot be used for a question (for example a --timeout over 15m). Nothing was sent.", "yu doctor")
	}
	if options.investigation != "" || options.retainedMemory != "" {
		return refuse(2, "this setup's review runs as an investigation or with retained memory, which a question does not support. Nothing was sent.")
	}
	options.codebase, options.summary, options.repositoryChecks, options.modelChecks = true, true, false, false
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
	routes := localreview.EstimateFinderRoutes(inputs.inventory, inputs.policy, inputs.budgetTokens)
	budget := summaryBudget{bytes: summaryCeiling(routes), transport: inputs.policy.ModelRequestTransport(inputs.inventory.Candidates())}
	if len(routes.Routes) == 0 || budget.bytes == 0 {
		return refuse(1, "this setup has no finder route to send the question to. Nothing was sent.")
	}
	// The run ID names the question's entry in the usage ledger.
	scope, err := newRunScope(options, "question-")
	if err != nil {
		return refuse(1, "the question request could not be built. Nothing was sent.")
	}
	questionRequest, cut, err := composeQuestion(scope.Identity(), commit, input, stored.sendable(), budget)
	switch {
	case errors.Is(err, errQuestionDoesNotFit):
		return refuse(3, "the question and the earlier turns of its conversation alone do not fit the context of the smallest finder route. Nothing was sent; ask a shorter question, or ask it in a new conversation.", "yu ask QUESTION")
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
	inputs.answerRetry = func(reserved uint64) bool {
		allowed := inputs.spending.allowAnswerRetry(reserved)
		retryRefused.Store(!allowed)
		return allowed
	}
	result, sendErr := sendQuestion(execution, options, inputs, scope, questionRequest, files)
	spent, spentKnown := result.Spend.UpperBoundMicroUSD, result.Spend.AllKnown
	if result.Spend.RequestsSent == 0 {
		spent, spentKnown = 0, true
	}
	inputs.spending.recordCost(scope.ReviewRunID(), result.Spend, spent, spentKnown)
	inputs.chatGPT.finish(execution)
	if sendErr != nil {
		code, why := questionFailure(ctx, sendErr)
		if retryRefused.Load() && errors.Is(sendErr, review.ErrInvalidCodebaseAnswer) {
			code, why = 3, "the model's answer was not a usable answer, and it was not asked again because that could pass a key's spending limit."
		}
		if result.Spend.RequestsSent == 0 && result.Spend.Plan.RequestsSent == 0 && !errors.Is(sendErr, review.ErrCodebaseQuestionSecret) {
			why += " Nothing was sent."
		}
		return refuse(code, why)
	}
	inputs.spending.finish()

	sent := questionRequest.Sent()
	selection := stored.outcome()
	if selection.State == localreview.CodebaseSummarySent && !sent.Summary {
		selection.State, selection.Reason = localreview.CodebaseSummaryLeftOut, localreview.CodebaseSummaryNoRoom
	}
	route := result.Route.Route
	turn := reviewapp.QuestionTurn{
		At: questionTime(folder, spendingNow()), Commit: commit, Question: result.Answer.Question, Statements: []reviewapp.QuestionStatement{},
		DroppedCitations: result.Answer.DroppedCitations, SecretStatements: result.Answer.SecretStatements,
		Sent: reviewapp.QuestionSent{Sources: sent.Sources, SourceBytes: sent.SourceBytes, SourcesCut: cut.sources, FactsCut: sent.FactsNotListed, SearchCut: searchCut,
			Summary: reviewapp.QuestionSummary(*selection), EarlierTurns: sent.Turns, EarlierTurnsDropped: sent.TurnsDropped},
		Provider: route.ProviderID(), Route: result.Route.RecordIdentity, Model: route.ModelID(), RunID: scope.ReviewRunID(),
		CostMicroUSD: spent, CostKnown: spentKnown, TokensKnown: result.Tokens.Known,
	}
	for _, statement := range result.Answer.Statements {
		kept := reviewapp.QuestionStatement{Text: statement.Text, Cites: []reviewapp.QuestionCitation{}, Uncited: statement.Uncited}
		for _, c := range statement.Cites {
			kept.Cites = append(kept.Cites, reviewapp.QuestionCitation{Kind: c.Kind, Label: c.Label, Path: c.Path, StartLine: c.StartLine, EndLine: c.EndLine})
		}
		turn.Statements = append(turn.Statements, kept)
	}
	if t := result.Tokens; t.Known {
		turn.InputTokens, turn.OutputTokens, turn.CachedInputTokens = *t.InputTokens, *t.OutputTokens, *t.CachedInputTokens
	}
	if result.Tokens.EstimatedInputTokens != nil {
		turn.EstimatedInputTokens = *result.Tokens.EstimatedInputTokens
	}
	answered := reviewapp.QuestionResult{Conversation: conversation.ID, Head: isHead, Turn: &turn, Kept: true}
	conversation.Turns = append(conversation.Turns, turn)
	if err := keepConversation(ctx, folder, conversation); err != nil {
		answered.Kept, answered.Code = false, 1
		answered.Problem = fmt.Sprintf("the answer was not saved (%v): it is not part of conversation %s, and a follow-up will not see it. Its cost still counts toward spending.", err, conversation.ID)
	}
	return answered
}

// sendQuestion opens a codebase session for the question's one request,
// sends it, and closes the session.
func sendQuestion(ctx context.Context, options localModelReviewOptions, inputs localModelReviewInputs, scope audit.ReviewScope, request review.CodebaseQuestionRequest, files review.SanitizationFiles) (localreview.CodebaseAnswerResult, error) {
	sessionOptions, closeScan, status := memberSessionOptions(ctx, options, inputs)
	if status != "" {
		return localreview.CodebaseAnswerResult{}, fmt.Errorf("the model session could not be prepared (%s)", status)
	}
	session, err := localreview.NewTargetSession(sessionOptions, review.ContextSpecialist{})
	if err != nil {
		return localreview.CodebaseAnswerResult{}, errors.Join(err, sessionOptions.ObjectsRoot.Close(), closeScan())
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), localModelCleanupTimeout(options.timeout))
		defer stop()
		_ = errors.Join(session.Close(cleanup), closeScan())
	}()
	return session.AskCodebase(ctx, scope, request, files)
}

// questionFailure is the exit status of a question that was not answered,
// and why.
func questionFailure(ctx context.Context, err error) (int, string) {
	if _, over := gateway.RouteContextShortfallOf(err); over {
		return 3, "the request does not fit the context of the route it was sent to."
	}
	switch {
	case ctx.Err() != nil:
		return 1, "the question was stopped. A request already sent still counts toward spending."
	case errors.Is(err, review.ErrCodebaseQuestionSecret):
		return 3, fmt.Sprintf("the secret scan found a secret in the %s chosen for the question; the request was not sent.", strings.Join(review.CodebaseQuestionSecretKinds(err), ", "))
	case errors.Is(err, modelhandler.ErrCodebaseQuestionRefused):
		return 3, "the request was refused before it was sent: the secret scan could not finish, or no route was allowed to take it."
	case errors.Is(err, modelhandler.ErrCodebaseQuestionNotAnswered):
		return 3, "the provider did not answer the request."
	case errors.Is(err, review.ErrInvalidCodebaseAnswer):
		return 1, "the model's answer was not a usable answer, also when asked again."
	case errors.Is(err, modelhandler.ErrCodebaseQuestionAnswerUnchecked):
		return 1, "the model's answer came back, but the answer scan could not check its statements for secrets."
	}
	return 1, "the request could not be sent."
}

// serviceQuestion asks one question for the terminal app and the local web
// UI: the same path as yu ask, with the same setup checks, spending limits
// and conversations. The lines yu ask prints on standard error come back as
// notices.
func serviceQuestion(ctx context.Context, checkout string, request reviewapp.QuestionRequest) reviewapp.QuestionResult {
	var notices bytes.Buffer
	result := askCodebase(ctx, checkout, discoverSetupDirectory(ctx, checkout), request, &notices)
	for _, line := range strings.Split(notices.String(), "\n") {
		if line = strings.TrimSpace(terminalText(line, 2000)); line != "" {
			result.Notices = append(result.Notices, line)
		}
	}
	return result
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
	describes := "Describes commit " + initShort(t.Commit)
	if result.Head {
		describes += ", HEAD"
	}
	fmt.Fprintf(&b, "\n%s; model text, checked only for its citations: a citation shows the lines were sent, not that the statement follows from them.\n", describes)
	sentence := "kept codebase summary: none."
	if summary := localreview.CodebaseSummary(t.Sent.Summary); summary.State != localreview.CodebaseSummaryNone {
		sentence = strings.TrimPrefix(localreview.CodebaseSummarySentence(&summary), "Codebase summary")
		sentence = "kept codebase summary" + sentence
	}
	fmt.Fprintf(&b, "Sent %d source excerpt%s (%d bytes); %s\n", t.Sent.Sources, initPlural(t.Sent.Sources), t.Sent.SourceBytes, safe(sentence))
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
		fmt.Fprintf(&b, "Left out to fit: %s.\n", strings.Join(left, ", "))
	}
	if t.DroppedCitations > 0 || t.SecretStatements > 0 {
		fmt.Fprintf(&b, "Dropped from the answer: %d citation%s that did not check, %d statement%s holding a secret.\n", t.DroppedCitations, initPlural(t.DroppedCitations), t.SecretStatements, initPlural(t.SecretStatements))
	}
	fmt.Fprintln(&b, discussionCostLine(reviewapp.DiscussionTurn{CostMicroUSD: t.CostMicroUSD, CostKnown: t.CostKnown}))
	if result.Kept {
		fmt.Fprintf(&b, "Conversation %s. Ask a follow-up with: yu ask --continue \"...\"\n", result.Conversation)
	}
	return b.String()
}
