// Package tui is the full-screen terminal app that `yu` opens on a
// terminal: a home screen, a review with live progress, the findings with
// their code, a discussion of a finding, questions about the codebase, the
// codebase summary, and the doctor checks. The yu command supplies the Backend; this package draws
// and reads keys, and never touches the network, keys or the review itself.
package tui

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/georgejieh/da-yu/internal/learning"
	"github.com/georgejieh/da-yu/internal/reviewapp"
)

// Backend is what the app asks the yu command for.
type Backend interface {
	// Home is the repository's home: setup rows, change, the kinds of review
	// and history.
	Home(ctx context.Context) reviewapp.Home
	// StartReview starts a review; its events and result follow on the run.
	StartReview(ctx context.Context, request reviewapp.ReviewRequest) *reviewapp.Run
	// EstimateCodebase estimates a codebase review and blocks until it ends;
	// canceling ctx stops it. It sends nothing to a model.
	EstimateCodebase(ctx context.Context, request reviewapp.ReviewRequest) reviewapp.CodebaseEstimate
	// Source returns the lines of path at commit.
	Source(ctx context.Context, commit, path string) ([]string, error)
	// Discuss runs one turn of a finding's discussion and blocks until it
	// ends; canceling ctx stops it. Its text is safe to show as plain text.
	Discuss(ctx context.Context, request reviewapp.DiscussionRequest) reviewapp.DiscussionResult
	// Brief is the Markdown brief for a coding agent of the saved review
	// recordID: of the finding with that identity, or of the whole review when
	// finding is empty.
	Brief(ctx context.Context, recordID, finding string) (string, error)
	// Ignore ignores the tracked finding with the request's key in later
	// reviews, and Reopen lifts the ignore of the finding of kind with key.
	Ignore(ctx context.Context, request reviewapp.IgnoreRequest) error
	Reopen(ctx context.Context, key, kind string) error
	// SaveLearning keeps text you wrote in a finding's discussion as a
	// learning, as `yu learn add` does.
	SaveLearning(ctx context.Context, request reviewapp.LearningRequest) (learning.Learning, error)
	// Ask answers one question about the codebase and blocks until it ends;
	// canceling ctx stops it. Conversations are the ones kept for the
	// checkout, the one asked in last first, and Conversation is one of them,
	// or false when it is not kept. Their text is safe to show as plain text.
	Ask(ctx context.Context, request reviewapp.QuestionRequest) reviewapp.QuestionResult
	Conversations(ctx context.Context) []reviewapp.ConversationSummary
	Conversation(ctx context.Context, id string) (reviewapp.Conversation, bool)
	// Summary is the kept codebase summary for HEAD. EstimateSummary estimates
	// a new one and sends nothing to a model, and WriteSummary writes the
	// estimated one. Both block until they end; canceling ctx stops them.
	Summary(ctx context.Context) reviewapp.SummaryView
	EstimateSummary(ctx context.Context, request reviewapp.SummaryRequest) reviewapp.SummaryEstimate
	WriteSummary(ctx context.Context, request reviewapp.SummaryRequest) reviewapp.SummaryResult
	// Doctor runs the checks of `yu doctor`.
	Doctor(ctx context.Context) []reviewapp.Section
	// Editor is the command that opens path at line in the user's editor.
	Editor(path string, line uint32) (*exec.Cmd, error)
	// Command is `yu args...`, run in this terminal, such as init.
	Command(args ...string) *exec.Cmd
}

// Run shows the app until the user quits.
func Run(ctx context.Context, backend Backend, in io.Reader, out io.Writer) error {
	program := tea.NewProgram(newApp(ctx, backend), tea.WithContext(ctx), tea.WithInput(in), tea.WithOutput(out), tea.WithEnvironment(environment(os.Environ())))
	_, err := program.Run()
	if errors.Is(err, tea.ErrProgramKilled) && ctx.Err() != nil {
		return nil
	}
	return err
}

// environment is env with NO_COLOR, when it is set to anything, set to the one
// value that turns the app's colors off.
func environment(env []string) []string {
	noColor := func(entry string) bool { return strings.HasPrefix(entry, "NO_COLOR=") }
	if !slices.ContainsFunc(env, noColor) {
		return env
	}
	return append(slices.DeleteFunc(slices.Clone(env), noColor), "NO_COLOR=1")
}
