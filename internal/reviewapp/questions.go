package reviewapp

import (
	"fmt"
	"time"

	"github.com/georgejieh/da-yu/spending"
)

// QuestionRequest is one question about the repository at Commit, a
// revision ("" for HEAD). Question is at most 2 KiB of text after trimming.
// Continue asks it in the newest conversation of the checkout, and
// Conversation in the conversation with that ID; with neither it starts a
// new conversation.
type QuestionRequest struct {
	Question     string `json:"question"`
	Commit       string `json:"commit,omitempty"`
	Continue     bool   `json:"continue,omitempty"`
	Conversation string `json:"conversation,omitempty"`
}

// SentText says that requests were sent and what they cost: at most microUSD
// unless exact.
func SentText(requests int, microUSD uint64, exact bool) string {
	noun, upTo := "requests were", "up to "
	if requests == 1 {
		noun = "request was"
	}
	if exact {
		upTo = ""
	}
	return fmt.Sprintf("%d %s sent and cost %s%s.", requests, noun, upTo, spending.FormatUSD(microUSD))
}

// QuestionCitation is a checked citation of a statement: Kind "file" for
// lines StartLine to EndLine of Path, or the kind of a codebase fact with
// its Label and, when it has one, its place.
type QuestionCitation struct {
	Kind      string `json:"kind"`
	Label     string `json:"label,omitempty"`
	Path      string `json:"path,omitempty"`
	StartLine int    `json:"start_line,omitempty"`
	EndLine   int    `json:"end_line,omitempty"`
}

// QuestionStatement is one statement of an answer with its checked
// citations. Uncited marks a statement left with none. Text is model
// output: a front end shows it as plain text, never as markup.
type QuestionStatement struct {
	Text    string             `json:"text"`
	Cites   []QuestionCitation `json:"cites"`
	Uncited bool               `json:"uncited,omitempty"`
}

// QuestionSummary is what a question did with the kept codebase summary,
// as a review reports it: State "sent", "left_out" or "none", with the
// commit and model of the summary and the reason it was left out.
type QuestionSummary struct {
	State             string `json:"state"`
	Commit            string `json:"commit,omitempty"`
	FilesChangedSince *int   `json:"files_changed_since,omitempty"`
	Model             string `json:"model,omitempty"`
	Reason            string `json:"reason,omitempty"`
}

// QuestionSent counts what a question's request carried: the sources and
// their bytes, the sources and fact entries left out to fit, whether the
// search for sources was cut at its work bound, the kept summary, and the
// earlier turns carried and dropped.
type QuestionSent struct {
	Sources             int             `json:"sources"`
	SourceBytes         int             `json:"source_bytes"`
	SourcesCut          int             `json:"sources_cut,omitempty"`
	FactsCut            int             `json:"facts_cut,omitempty"`
	SearchCut           bool            `json:"search_cut,omitempty"`
	Summary             QuestionSummary `json:"codebase_summary"`
	EarlierTurns        int             `json:"earlier_turns"`
	EarlierTurnsDropped int             `json:"earlier_turns_dropped,omitempty"`
}

// QuestionTurn is one question and its checked answer. DroppedCitations
// counts citations that did not check and SecretStatements statements
// dropped for a secret. RunID names the turn's entry in the usage ledger.
type QuestionTurn struct {
	At               time.Time           `json:"at"`
	Commit           string              `json:"commit"`
	Question         string              `json:"question"`
	Statements       []QuestionStatement `json:"statements"`
	DroppedCitations int                 `json:"dropped_citations,omitempty"`
	SecretStatements int                 `json:"secret_statements,omitempty"`
	Sent             QuestionSent        `json:"sent"`
	Provider         string              `json:"provider"`
	Route            string              `json:"route"`
	Model            string              `json:"model"`
	RunID            string              `json:"run_id"`
	CostMicroUSD     uint64              `json:"cost_micro_usd"`
	CostKnown        bool                `json:"cost_known"`
	// TokensKnown and the token counts are as a DiscussionTurn's.
	TokensKnown          bool   `json:"tokens_known"`
	InputTokens          uint64 `json:"input_tokens,omitempty"`
	OutputTokens         uint64 `json:"output_tokens,omitempty"`
	CachedInputTokens    uint64 `json:"cached_input_tokens,omitempty"`
	EstimatedInputTokens uint64 `json:"estimated_input_tokens,omitempty"`
	// Details are the lines a front end shows under the answer, as `yu ask`
	// prints them. They are never kept.
	Details []string `json:"details,omitempty"`
}

// Conversation is the questions asked in one conversation of a checkout,
// oldest turn first. Checkout is the path of the checkout it belongs to;
// another spelling of the same folder is the same checkout. A front end
// gets it empty.
type Conversation struct {
	ID       string         `json:"id"`
	Checkout string         `json:"checkout,omitempty"`
	Turns    []QuestionTurn `json:"turns"`
}

// ConversationSummary is a conversation in a list: when its last question
// was asked, its first question on one line, cut to fit, and how many turns
// it has.
type ConversationSummary struct {
	ID            string    `json:"id"`
	AskedAt       time.Time `json:"asked_at"`
	FirstQuestion string    `json:"first_question"`
	Turns         int       `json:"turns"`
}

// QuestionResult is how a question ended. Code is the exit code `yu ask`
// exits with: 0 answered, 1 failed, 2 refused as given, 3 refused or at a
// limit, and 4 for a setup that cannot be used. Problem and Hint say why it
// was not answered or not saved; Turn is the answered turn and Kept says it
// was saved in Conversation; Head says Turn's commit is HEAD. Notices are
// the lines `yu ask` prints on standard error, such as a spending warning.
// Requests counts what was sent, which cost CostMicroUSD, an upper bound
// unless CostKnown.
type QuestionResult struct {
	Code         int           `json:"code"`
	Problem      string        `json:"problem,omitempty"`
	Hint         string        `json:"hint,omitempty"`
	Conversation string        `json:"conversation,omitempty"`
	Head         bool          `json:"head,omitempty"`
	Kept         bool          `json:"kept,omitempty"`
	Turn         *QuestionTurn `json:"turn,omitempty"`
	Requests     int           `json:"requests"`
	CostMicroUSD uint64        `json:"cost_micro_usd"`
	CostKnown    bool          `json:"cost_known"`
	Notices      []string      `json:"notices,omitempty"`
}
