package reviewapp

import "time"

// The states of a SummaryView.
const (
	// SummaryNone is no summary kept for HEAD or an earlier commit.
	SummaryNone = "none"
	// SummaryUsed is a summary that a review of HEAD gets.
	SummaryUsed = "used"
	// SummaryLeftOut is a summary that a review of HEAD does not get, or
	// summaries that could not be checked.
	SummaryLeftOut = "left_out"
)

// SummarySection is one section of a codebase summary. Its statements are
// model output.
type SummarySection struct {
	Title      string              `json:"title"`
	Statements []QuestionStatement `json:"statements"`
}

// SummaryView is the kept codebase summary that `yu codebase` selects for
// HEAD. Sentence says whether a review of HEAD gets it or why not, and
// Reason names that reason. A left out summary shows its text too. Code is 0
// unless the summary could not be looked up, which Problem and Hint explain.
type SummaryView struct {
	State    string `json:"state,omitempty"`
	Reason   string `json:"reason,omitempty"`
	Sentence string `json:"sentence,omitempty"`
	// Commit is the commit the summary was written for.
	Commit            string    `json:"commit,omitempty"`
	Model             string    `json:"model,omitempty"`
	WrittenAt         time.Time `json:"written_at,omitzero"`
	FilesChangedSince *int      `json:"files_changed_since,omitempty"`
	// Details are the lines a front end shows with the text.
	Details  []string         `json:"details,omitempty"`
	Sections []SummarySection `json:"sections,omitempty"`
	Code     int              `json:"code"`
	Problem  string           `json:"problem,omitempty"`
	Hint     string           `json:"hint,omitempty"`
}

// SummaryRequest asks for a summary of HEAD, with a note for the model and a
// cost cap in micro-USD. An estimate takes no EstimateID; a write names the
// estimate it starts from, with its cap or a lower one.
type SummaryRequest struct {
	Note            string  `json:"note,omitempty"`
	EstimateID      string  `json:"estimate_id,omitempty"`
	MaxCostMicroUSD *uint64 `json:"max_cost_micro_usd,omitempty"`
}

// SummaryEstimate is what writing a summary would send and cost. ID is set
// when it can start, and names exactly this summary. Code is 0 then, and
// otherwise the exit code of `yu codebase summary`, with Problem saying why
// and Hint naming the command that fixes it.
type SummaryEstimate struct {
	ID string `json:"id,omitempty"`
	// Commit is HEAD, and Destination where the requests go. Scope words the
	// requests, and Cut what they leave out.
	Commit      string   `json:"commit,omitempty"`
	Destination string   `json:"destination,omitempty"`
	Scope       string   `json:"scope,omitempty"`
	Cut         string   `json:"cut,omitempty"`
	Cost        WorkCost `json:"cost"`
	// NeedsCapMicroUSD is set when the cap does not allow the first request,
	// to the smallest cap that does.
	NeedsCapMicroUSD uint64 `json:"needs_cap_micro_usd,omitempty"`
	Code             int    `json:"code"`
	Problem          string `json:"problem,omitempty"`
	Hint             string `json:"hint,omitempty"`
	// Notices are what `yu codebase summary` prints besides the estimate.
	Notices []string `json:"notices,omitempty"`
}

// SummaryResult is how writing a summary ended. Code is 0 for a summary that
// was written and kept, and otherwise as a SummaryEstimate's; the summary
// kept before then stays. Requests counts what was sent, which cost
// CostMicroUSD, an upper bound unless CostKnown.
type SummaryResult struct {
	Code    int    `json:"code"`
	Problem string `json:"problem,omitempty"`
	Hint    string `json:"hint,omitempty"`
	// EstimateChanged says nothing was sent because the summary is no longer
	// the one estimated.
	EstimateChanged bool     `json:"estimate_changed,omitempty"`
	Requests        int      `json:"requests"`
	CostMicroUSD    uint64   `json:"cost_micro_usd"`
	CostKnown       bool     `json:"cost_known"`
	Notices         []string `json:"notices,omitempty"`
}
