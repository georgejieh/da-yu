package main

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"

	"github.com/georgejieh/da-yu/internal/reviewapp"
)

// maxFirstQuestionCharacters bounds the first question of a conversation in
// a list.
const maxFirstQuestionCharacters = 100

// newConversationHint is the next step of a question that needs a new
// conversation. The apps start one themselves.
const newConversationHint = "yu ask QUESTION"

// serviceQuestion answers one question for the terminal app and the local
// web UI as `yu ask` does. Its text is safe to show and does not name the
// checkout's path.
func serviceQuestion(ctx context.Context, checkout string, request reviewapp.QuestionRequest) reviewapp.QuestionResult {
	var notices bytes.Buffer
	result := askCodebase(ctx, checkout, discoverSetupDirectory(ctx, checkout), request, &notices)
	result.Notices = noticeLines(withoutCheckoutPath(notices.String(), checkout))
	result.Problem = appText(withoutCheckoutPath(result.Problem, checkout))
	if result.Hint == newConversationHint {
		result.Hint = ""
	}
	result.Hint = appText(withoutCheckoutPath(result.Hint, checkout))
	if result.Turn != nil {
		turn := appQuestionTurn(*result.Turn, result.Head)
		result.Turn = &turn
	}
	return result
}

// serviceConversations lists the conversations of checkout, the one asked in
// last first.
func serviceConversations(ctx context.Context, checkout string) []reviewapp.ConversationSummary {
	var out []reviewapp.ConversationSummary
	for _, c := range checkoutConversations(filepath.Join(discoverSetupDirectory(ctx, checkout), questionsFolder), checkout) {
		first := strings.Join(strings.Fields(c.Turns[0].Question), " ")
		out = append(out, reviewapp.ConversationSummary{ID: c.ID, AskedAt: c.Turns[len(c.Turns)-1].At, FirstQuestion: terminalText(first, maxFirstQuestionCharacters), Turns: len(c.Turns)})
	}
	return out
}

// serviceConversation is the conversation id of checkout, safe to show and
// without the checkout's path. It reports false for one that is not kept,
// cannot be read or belongs to another checkout.
func serviceConversation(ctx context.Context, checkout, id string) (reviewapp.Conversation, bool) {
	c, _, err := readConversation(filepath.Join(discoverSetupDirectory(ctx, checkout), questionsFolder), id)
	if err != nil || !sameCheckout(c.Checkout, checkout) {
		return reviewapp.Conversation{}, false
	}
	c.Checkout = ""
	for i, turn := range c.Turns {
		c.Turns[i] = appQuestionTurn(turn, false)
	}
	return c, true
}

// appQuestionTurn is turn with its text safe to show and the lines under its
// answer. head says its commit is HEAD.
func appQuestionTurn(turn reviewapp.QuestionTurn, head bool) reviewapp.QuestionTurn {
	turn.Question, turn.Model = appText(turn.Question), appText(turn.Model)
	statements := make([]reviewapp.QuestionStatement, len(turn.Statements))
	for i, statement := range turn.Statements {
		cites := make([]reviewapp.QuestionCitation, len(statement.Cites))
		for j, c := range statement.Cites {
			c.Label, c.Path = appText(c.Label), appText(c.Path)
			cites[j] = c
		}
		statement.Text, statement.Cites = appText(statement.Text), cites
		statements[i] = statement
	}
	turn.Statements, turn.Details = statements, questionDetails(turn, head)
	return turn
}

// withoutCheckoutPath names the checkout "this repository" where text holds
// its path, and shows the home folder as ~.
func withoutCheckoutPath(text, checkout string) string {
	paths := []string{checkout}
	if resolved, err := filepath.EvalSymlinks(checkout); err == nil {
		paths = append(paths, resolved)
	}
	for _, path := range paths {
		if len(path) < 2 {
			continue
		}
		for _, spelled := range []string{path, filepath.ToSlash(path), initDisplayPath(path)} {
			text = strings.ReplaceAll(text, spelled, "this repository")
		}
	}
	return withoutHomeFolder(text)
}
