package reviewapp

// WorkCost is what work that sends several model requests may cost, in
// micro-USD, before it starts.
type WorkCost struct {
	Requests int `json:"requests"`
	// Retries counts the requests that may be sent once more; only
	// MostMicroUSD counts them.
	Retries          int    `json:"retries"`
	ExpectedMicroUSD uint64 `json:"expected_micro_usd"`
	MostMicroUSD     uint64 `json:"most_micro_usd"`
	// PriceUnknown counts the requests whose price is not known.
	PriceUnknown int `json:"price_unknown,omitempty"`
	// CapMicroUSD is the cost cap, or nil for none. StopsAtMicroUSD is set
	// for the default cap: no request starts once more than that is spent.
	CapMicroUSD     *uint64 `json:"cap_micro_usd,omitempty"`
	StopsAtMicroUSD *uint64 `json:"stops_at_micro_usd,omitempty"`
	CapGiven        bool    `json:"cap_given,omitempty"`
	// CapBinds says the cap stops the work before it can cost the most.
	CapBinds bool `json:"cap_binds,omitempty"`
	// Free says no request costs money.
	Free bool `json:"free,omitempty"`
}

// CodebaseEstimate is what a codebase review would cover, send and cost.
// ID is set when the review can start, and names exactly this review. Code
// is 0 then, and otherwise the exit code of `yu review --codebase`, with
// Problem saying why and Hint naming the command that fixes it.
type CodebaseEstimate struct {
	ID string `json:"id,omitempty"`
	// Head is the commit, Path the folder or file under review, "." for the
	// whole repository, and Destination where the source is sent.
	Head        string   `json:"head,omitempty"`
	Path        string   `json:"path,omitempty"`
	Destination string   `json:"destination,omitempty"`
	Units       int      `json:"units"`
	Files       int      `json:"files"`
	Bytes       int      `json:"bytes"`
	Reviewers   []string `json:"reviewers,omitempty"`
	Cost        WorkCost `json:"cost"`
	// LeftOut words the files left out by reason, and Incomplete names what
	// the ranking of the units lacks.
	LeftOut    string   `json:"left_out,omitempty"`
	Incomplete []string `json:"incomplete,omitempty"`
	// Checks says the repository's checks run first.
	Checks bool `json:"checks,omitempty"`
	// Unfinished is the stopped review this one continues.
	Unfinished *UnfinishedReview `json:"unfinished,omitempty"`
	// NeedsCapMicroUSD is set when the cap does not allow the next run, to
	// the smallest cap that does.
	NeedsCapMicroUSD uint64 `json:"needs_cap_micro_usd,omitempty"`
	Code             int    `json:"code"`
	Problem          string `json:"problem,omitempty"`
	Hint             string `json:"hint,omitempty"`
	// CanStartOver says a request with Fresh can get past Problem.
	CanStartOver bool `json:"can_start_over,omitempty"`
	// Notices are what `yu review --codebase` prints besides the estimate.
	Notices []string `json:"notices,omitempty"`
}

// UnfinishedReview is what a stopped codebase review did. SpentMicroUSD is
// an upper bound unless SpentExact.
type UnfinishedReview struct {
	UnitsDone     int    `json:"units_done"`
	SpentMicroUSD uint64 `json:"spent_micro_usd"`
	SpentExact    bool   `json:"spent_exact"`
}

// UnitProgress is how far a codebase review is: the unit whose run started
// last, counted from 1, with its module and first path, how many of Units
// finished, and what was spent. SpentMicroUSD is an upper bound unless
// SpentExact. CapMicroUSD is the cost cap, or nil for none.
type UnitProgress struct {
	Unit          int     `json:"unit"`
	Units         int     `json:"units"`
	UnitsDone     int     `json:"units_done"`
	Module        string  `json:"module"`
	Path          string  `json:"path"`
	SpentMicroUSD uint64  `json:"spent_micro_usd"`
	SpentExact    bool    `json:"spent_exact"`
	CapMicroUSD   *uint64 `json:"cap_micro_usd,omitempty"`
}

// CodebaseScope is what a codebase review covered: the folder, its units
// and how many it reviewed to the end, the files of those units and of the
// whole plan, and the findings the record left out to fit its size bound.
// The fields after FindingsNotKept are absent in older records.
type CodebaseScope struct {
	Path            string `json:"path"`
	Units           int    `json:"units"`
	UnitsFinished   int    `json:"units_finished"`
	Files           int    `json:"files"`
	PlannedFiles    int    `json:"planned_files"`
	FindingsNotKept int    `json:"findings_not_kept,omitempty"`
	// MaxUnits is the unit limit asked for, or 0 for the default. ChecksRun
	// says the repository's checks were allowed to run.
	MaxUnits  int  `json:"max_units,omitempty"`
	ChecksRun bool `json:"checks_run,omitempty"`
	// RepositoryChecks is what the repository's checks found.
	RepositoryChecks *RepositoryChecks `json:"repository_checks,omitempty"`
	// LeftOut words the files left out by reason.
	LeftOut string `json:"left_out,omitempty"`
	// Stop is why the review stopped before its last run, such as cost_cap,
	// and UnitsLeftOut counts the units it did not reach for that reason.
	Stop         string `json:"stop,omitempty"`
	UnitsLeftOut int    `json:"units_left_out,omitempty"`
	RunsReused   int    `json:"runs_reused,omitempty"`
	// CapMicroUSD is the cost cap, or nil for none.
	CapMicroUSD *uint64 `json:"cap_micro_usd,omitempty"`
	// ReviewedUnits are the units that have a finding in the record, and
	// TokenRatios what the units were sized with.
	ReviewedUnits []ReviewedUnit `json:"reviewed_units,omitempty"`
	TokenRatios   []TokenRatio   `json:"token_ratios,omitempty"`
}

// RepositoryChecks is what the repository's checks found at a codebase
// review's head: a summary, and its first entries, each led by the name of
// its check. EntriesNotKept counts the others, and Failing the failing test
// and linter results.
type RepositoryChecks struct {
	Summary        string   `json:"summary"`
	Failing        int      `json:"failing,omitempty"`
	Entries        []string `json:"entries,omitempty"`
	EntriesNotKept int      `json:"entries_not_kept,omitempty"`
}

// ReviewedUnit is a unit of a codebase review and the lines it holds. The
// paths are as Git has them.
type ReviewedUnit struct {
	ID     string      `json:"id"`
	Ranges []UnitRange `json:"ranges"`
}

// UnitRange is a run of lines of a file, part Part of the Parts the file was
// split into.
type UnitRange struct {
	Path      string `json:"path"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
	Part      int    `json:"part"`
	Parts     int    `json:"parts"`
}

// TokenRatio is how many input tokens a route reported for how many bytes.
type TokenRatio struct {
	Zone         string `json:"zone"`
	ProviderID   string `json:"provider_id"`
	AdapterID    string `json:"adapter_id"`
	ConnectionID string `json:"connection_id"`
	ModelID      string `json:"model_id"`
	ModelVersion string `json:"model_version"`
	InputTokens  uint64 `json:"input_tokens"`
	InputBytes   uint64 `json:"input_bytes"`
}
