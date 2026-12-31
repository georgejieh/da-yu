// Package reviewapp holds what the terminal app and the local web UI share:
// the events of a running review, the run that collects them, and a
// finished review as a person reads it. The yu command implements the
// operations; this package has no terminal, network or file access.
package reviewapp

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// EventKind names one kind of review event.
type EventKind string

const (
	// EventStage starts a stage, such as "Repository checks"; Reviewer
	// names the reviewer it belongs to, if any.
	EventStage EventKind = "stage"
	// EventStageDone ends the current stage after Seconds.
	EventStageDone EventKind = "stage_done"
	// EventReviewers sets how many reviewers the review runs (Total).
	EventReviewers EventKind = "reviewers"
	// EventReviewerStarted and EventReviewerDone bracket one reviewer.
	EventReviewerStarted EventKind = "reviewer_started"
	EventReviewerDone    EventKind = "reviewer_done"
	// EventRequest is a model request of a reviewer: Request is "finder",
	// "checker" or "model", and Retry is set for a request sent again.
	EventRequest EventKind = "request"
	// EventNotice is a line the review would print on standard error, such
	// as a spending warning.
	EventNotice EventKind = "notice"
	// EventUnit says how far a codebase review is (Unit).
	EventUnit EventKind = "unit"
)

// Event is one step of a running review.
type Event struct {
	Kind     EventKind     `json:"kind"`
	At       time.Time     `json:"at"`
	Stage    string        `json:"stage,omitempty"`
	Reviewer string        `json:"reviewer,omitempty"`
	Request  string        `json:"request,omitempty"`
	Retry    bool          `json:"retry,omitempty"`
	Total    int           `json:"total,omitempty"`
	Seconds  float64       `json:"seconds,omitempty"`
	Text     string        `json:"text,omitempty"`
	Unit     *UnitProgress `json:"unit,omitempty"`
}

// Run is one review in progress. Its events are kept in order, so a front
// end that starts watching late, or reconnects, reads them from any index.
type Run struct {
	mu      sync.Mutex
	events  []Event
	changed chan struct{}
	done    chan struct{}
	result  Result
	cancel  context.CancelFunc
	now     func() time.Time
}

// NewRun returns a run that cancel stops.
func NewRun(cancel context.CancelFunc) *Run {
	return &Run{changed: make(chan struct{}), done: make(chan struct{}), cancel: cancel, now: time.Now}
}

// Emit adds an event. It never blocks.
func (r *Run) Emit(event Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if event.At.IsZero() {
		event.At = r.now()
	}
	r.events = append(r.events, event)
	close(r.changed)
	r.changed = make(chan struct{})
}

// Events returns the events from index from on, and a channel that is
// closed when another event arrives or the run finishes.
func (r *Run) Events(from int) ([]Event, <-chan struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	from = min(max(from, 0), len(r.events))
	return append([]Event(nil), r.events[from:]...), r.changed
}

// Finish records the result and ends the run. Only the first call counts.
func (r *Run) Finish(result Result) {
	r.mu.Lock()
	defer r.mu.Unlock()
	select {
	case <-r.done:
		return
	default:
	}
	r.result = result
	close(r.done)
	close(r.changed)
	r.changed = make(chan struct{})
}

// Done is closed when the run has finished.
func (r *Run) Done() <-chan struct{} { return r.done }

// Result is the run's result; it is zero until Done is closed.
func (r *Run) Result() Result {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.result
}

// Cancel stops the review, as Ctrl-C does. Requests already sent are still
// recorded.
func (r *Run) Cancel() {
	if r.cancel != nil {
		r.cancel()
	}
}

// Result is how a review ended. Code is the exit code `yu review`
// would return. Problem is set when no review started, for example without
// a setup, with Hint naming the command that fixes it. Review is set when a
// review ran.
type Result struct {
	Code int `json:"code"`
	// RecordID names the review in the history, when it was saved.
	RecordID string  `json:"record_id,omitempty"`
	Problem  string  `json:"problem,omitempty"`
	Hint     string  `json:"hint,omitempty"`
	Review   *Review `json:"review,omitempty"`
	// EstimateChanged says a codebase review did not start because it is no
	// longer the one estimated.
	EstimateChanged bool `json:"estimate_changed,omitempty"`
}

// Review is a finished review as a person reads it.
type Review struct {
	Status string `json:"status"`
	CI     string `json:"ci"`
	// Finished is false when the run stopped before the end; Failure and
	// FailureHint then say why.
	Finished    bool   `json:"finished"`
	Failure     string `json:"failure,omitempty"`
	FailureHint string `json:"failure_hint,omitempty"`
	Base        string `json:"base"`
	Head        string `json:"head"`
	// Branch is the branch that held Head when the review ran, as text safe
	// to show. It is empty for a review of no branch, and in older records.
	Branch string `json:"branch,omitempty"`
	// Kind is the kind of review: branch, since_last, last_commit, commits,
	// uncommitted, staged or codebase. It is empty in older records. For
	// uncommitted and staged, Head is the commit built from the changes,
	// which exists only while a step reads it. A codebase review has no
	// Base, and Codebase says what it covered.
	Kind      string   `json:"review_kind,omitempty"`
	Reviewers []string `json:"reviewers,omitempty"`
	// Unfinished names reviewers that did not finish, with why.
	Unfinished  []string     `json:"unfinished,omitempty"`
	Findings    []Finding    `json:"findings"`
	Regressions []Regression `json:"regressions,omitempty"`
	ModelChecks []ModelCheck `json:"model_checks,omitempty"`
	// Checks are the outcomes of the repository's custom checks, in config
	// order; empty in older records and without checks.
	Checks  []Check `json:"checks,omitempty"`
	Omitted uint32  `json:"omitted,omitempty"`
	// Excluded lists the changed files the repository's review config left
	// out of the review, with the glob that matched each; ExcludedNotListed
	// counts the ones the review did not list.
	Excluded          []ExcludedFile `json:"excluded,omitempty"`
	ExcludedNotListed int            `json:"excluded_not_listed,omitempty"`
	// CostMicroUSD is the cost the provider reported, when CostKnown.
	CostMicroUSD uint64 `json:"cost_micro_usd"`
	CostKnown    bool   `json:"cost_known"`
	// Note is the reviewer's note the review sent, if any.
	Note string `json:"note,omitempty"`
	// LinkedIssues are the GitHub issues the review read and sent as stated
	// intent, as it sent them.
	LinkedIssues []LinkedIssue `json:"linked_issues,omitempty"`
	// Strictness is the level the repository's config set as the default
	// for listing the findings: serious or all, or empty for standard.
	Strictness string `json:"strictness,omitempty"`
	// Risk is how carefully to read the change, and ReadingOrder the
	// changed files in the order to read them, with ReadingOrderMore files
	// past the listed ones. They are empty in older records and for a review
	// without a walkthrough.
	Risk             *Risk    `json:"risk,omitempty"`
	ReadingOrder     []string `json:"reading_order,omitempty"`
	ReadingOrderMore int      `json:"reading_order_more,omitempty"`
	// ChangeGroups are the finder's groups of the changed files by purpose,
	// grouped by the model and not checked; the last may be the host's
	// Other changes. ChangeGroupsNote says why the grouping, or some of its
	// paths, were left out. Both are empty without a grouping.
	ChangeGroups     []ChangeGroup `json:"change_groups,omitempty"`
	ChangeGroupsNote string        `json:"change_groups_note,omitempty"`
	// Since is the head of your last review of the branch, for a review of
	// the commits since it. Carried are the findings of that review this
	// one did not report, counted ones first, CarriedNotListed the ones the
	// result had no room to list, and Recheck one line on the checker's
	// second look at the ones whose lines the commits since changed or
	// deleted.
	Since            string           `json:"since,omitempty"`
	Carried          []CarriedFinding `json:"carried,omitempty"`
	CarriedNotListed int              `json:"carried_not_listed,omitempty"`
	Recheck          string           `json:"recheck,omitempty"`
	// Codebase is set for a review of kind codebase.
	Codebase *CodebaseScope `json:"codebase,omitempty"`
	// CodebaseSummary is what the review did with the kept codebase
	// summary; empty in older records.
	CodebaseSummary *CodebaseSummary `json:"codebase_summary,omitempty"`
}

// CodebaseSummary is what a review did with the kept codebase summary, as
// its result says: State is sent, left_out or none; Commit, FilesChangedSince
// and Model name a summary sent or left out, and Reason says why one was
// left out.
type CodebaseSummary struct {
	State             string `json:"state"`
	Commit            string `json:"commit,omitempty"`
	FilesChangedSince *int   `json:"files_changed_since,omitempty"`
	Model             string `json:"model,omitempty"`
	Reason            string `json:"reason,omitempty"`
}

// LinkedIssue is a GitHub issue a review read: its repository (OWNER/NAME),
// number, title and text as the review sent them, at most 256 bytes and
// 8 KiB, its state, whether either was cut, and when it was read. A
// discussion of the review sends it again from here; it is never read again.
type LinkedIssue struct {
	Repository string    `json:"repository"`
	Number     int       `json:"number"`
	Title      string    `json:"title"`
	Text       string    `json:"text,omitempty"`
	State      string    `json:"state"`
	Truncated  bool      `json:"truncated,omitempty"`
	ReadAt     time.Time `json:"read_at"`
}

// CarriedFinding is a finding carried from your last review of the branch:
// State is open or ignored when the commits since left its lines as they
// were. When they changed or deleted them it is open when the checker
// confirmed it again, no_longer_found when the checker did not find it
// again, and otherwise not_rechecked. Open and not rechecked ones count as if
// the review had found them; one no longer found does not, and is never
// proven fixed.
type CarriedFinding struct {
	Key         string `json:"key"`
	Severity    string `json:"severity"`
	Category    string `json:"category,omitempty"`
	Title       string `json:"title"`
	Path        string `json:"path"`
	StartLine   uint32 `json:"start_line"`
	EndLine     uint32 `json:"end_line"`
	PreExisting bool   `json:"pre_existing"`
	State       string `json:"state"`
}

// ChangeGroup is one group of changed files: Title and Purpose are model
// text, and Other marks the host's group of the files no group names.
type ChangeGroup struct {
	Title   string   `json:"title"`
	Purpose string   `json:"purpose,omitempty"`
	Files   []string `json:"files"`
	Other   bool     `json:"other,omitempty"`
}

// Risk is a review's risk rating: Level is low, medium, high or critical,
// and Summary the one line that gives every reason, such as "Risk: high,
// because it touches authentication". It never says a change is safe.
type Risk struct {
	Level   string `json:"level"`
	Summary string `json:"summary"`
}

// ExcludedFile is a changed file a paths.exclude glob left out of a review.
type ExcludedFile struct {
	Path string `json:"path"`
	Glob string `json:"glob"`
}

// Record is a review kept in the repository's review history, with the
// discussions of its findings.
type Record struct {
	ID          string       `json:"id"`
	RecordedAt  time.Time    `json:"recorded_at"`
	Review      Review       `json:"review"`
	Discussions []Discussion `json:"discussions,omitempty"`
	// Counts is set in a Summary, which holds no findings.
	Counts *FindingCounts `json:"finding_counts,omitempty"`
}

// FindingCounts counts the findings of a saved review: by severity those not
// ignored, how many of these block, and the ignored ones.
type FindingCounts struct {
	Severities map[string]int `json:"severities"`
	Blocking   int            `json:"blocking"`
	Ignored    int            `json:"ignored"`
}

// Summary is the record as a list of reviews shows it: what the review was
// about, how it ended and its counts, with no finding or discussion.
func (r Record) Summary() Record {
	from, counts := r.Review, FindingCounts{Severities: map[string]int{}}
	for _, finding := range from.Findings {
		if finding.Ignored {
			counts.Ignored++
			continue
		}
		counts.Severities[finding.Severity]++
		if finding.Blocking {
			counts.Blocking++
		}
	}
	review := Review{Status: from.Status, CI: from.CI, Finished: from.Finished, Failure: from.Failure, FailureHint: from.FailureHint, Base: from.Base, Head: from.Head,
		Branch: from.Branch, Kind: from.Kind, Findings: []Finding{}, Regressions: from.Regressions, Checks: from.Checks, CostMicroUSD: from.CostMicroUSD, CostKnown: from.CostKnown}
	if scope := from.Codebase; scope != nil {
		review.Codebase = &CodebaseScope{Path: scope.Path, Units: scope.Units, UnitsFinished: scope.UnitsFinished, FindingsNotKept: scope.FindingsNotKept, Stop: scope.Stop}
		if checks := scope.RepositoryChecks; checks != nil {
			review.Codebase.RepositoryChecks = &RepositoryChecks{Summary: checks.Summary, Failing: checks.Failing}
		}
	}
	return Record{ID: r.ID, RecordedAt: r.RecordedAt, Review: review, Counts: &counts}
}

const (
	// MaxSearchBytes bounds the query of a search of the saved findings, and
	// MaxFoundFindings the findings it lists.
	MaxSearchBytes   = 200
	MaxFoundFindings = 20
)

// FindingSearch is what a search of the saved reviews found: the first
// MaxFoundFindings findings, by rank in the order the reviews were added, and
// in Total how many matched.
type FindingSearch struct {
	Findings []FoundFinding `json:"findings"`
	Total    int            `json:"total"`
	words    []string
}

// FoundFinding is a finding that matched, with the review that has it.
type FoundFinding struct {
	RecordID   string    `json:"record_id"`
	RecordedAt time.Time `json:"recorded_at"`
	Branch     string    `json:"branch,omitempty"`
	Identity   string    `json:"identity"`
	Severity   string    `json:"severity"`
	Blocking   bool      `json:"blocking"`
	Title      string    `json:"title"`
	Path       string    `json:"path"`
	StartLine  uint32    `json:"start_line"`
	EndLine    uint32    `json:"end_line"`
}

// NewFindingSearch is a search for the findings whose title, path and lines
// together have every word of query, in any case.
func NewFindingSearch(query string) FindingSearch {
	return FindingSearch{Findings: []FoundFinding{}, words: strings.Fields(strings.ToLower(query))}
}

// Add searches the findings of record.
func (s *FindingSearch) Add(record Record) {
	for _, finding := range record.Review.Findings {
		text := fmt.Sprintf("%s %s:%d", finding.Title, finding.Path, finding.StartLine)
		if finding.EndLine > finding.StartLine {
			text += fmt.Sprintf("-%d", finding.EndLine)
		}
		text = strings.ToLower(text)
		if slices.ContainsFunc(s.words, func(word string) bool { return !strings.Contains(text, word) }) {
			continue
		}
		s.Total++
		if len(s.Findings) < MaxFoundFindings {
			s.Findings = append(s.Findings, FoundFinding{RecordID: record.ID, RecordedAt: record.RecordedAt, Branch: record.Review.Branch, Identity: finding.Identity,
				Severity: finding.Severity, Blocking: finding.Blocking, Title: finding.Title, Path: finding.Path, StartLine: finding.StartLine, EndLine: finding.EndLine})
		}
	}
}

// DiscussionRequest is one turn of the discussion of a confirmed finding:
// a message about the finding with identity Finding of the saved review
// RecordID. Message is at most 2 KiB of text after trimming. Recheck asks the
// checker to check the finding again with the message in mind; without it
// the message is a question. The checker gives its verdict either way.
type DiscussionRequest struct {
	RecordID string `json:"record_id"`
	Finding  string `json:"finding"`
	Message  string `json:"message"`
	Recheck  bool   `json:"recheck,omitempty"`
}

// DiscussionTurn is one message and the checker's reply. Verdict is
// "stands", "withdrawn" or "unclear". Answer is model output: a front end
// shows it, and Message, as plain text, never as markup.
type DiscussionTurn struct {
	At           time.Time `json:"at"`
	Message      string    `json:"message"`
	Recheck      bool      `json:"recheck,omitempty"`
	Answer       string    `json:"answer"`
	Verdict      string    `json:"verdict"`
	CostMicroUSD uint64    `json:"cost_micro_usd"`
	CostKnown    bool      `json:"cost_known"`
	// TokensKnown says the provider reported the usage of every request the
	// turn sent; only then are InputTokens, OutputTokens and
	// CachedInputTokens set. EstimatedInputTokens is the input the host
	// estimated before sending them, or zero when it is unknown.
	TokensKnown          bool   `json:"tokens_known"`
	InputTokens          uint64 `json:"input_tokens,omitempty"`
	OutputTokens         uint64 `json:"output_tokens,omitempty"`
	CachedInputTokens    uint64 `json:"cached_input_tokens,omitempty"`
	EstimatedInputTokens uint64 `json:"estimated_input_tokens,omitempty"`
}

// Discussion is the conversation about one finding of a saved review, oldest
// turn first. Withdrawn is set while its latest verdict is "withdrawn"; the
// review's status, CI disposition and exit code stay as they were.
type Discussion struct {
	Finding   string           `json:"finding"`
	Withdrawn bool             `json:"withdrawn,omitempty"`
	Turns     []DiscussionTurn `json:"turns"`
}

// DiscussionResult is how a turn ended. Code is the exit code `yu
// discuss` returns. Problem and Hint say why no answer came, as Result's do.
// Turn is the turn when the checker answered, and Discussion the finding's
// whole conversation once the turn was kept. When the checker answered but
// the turn could not be kept, Code is 1 and Problem is set beside Turn. Notices are the lines `yu
// discuss` prints on standard error, such as a spending warning.
type DiscussionResult struct {
	Code       int             `json:"code"`
	Problem    string          `json:"problem,omitempty"`
	Hint       string          `json:"hint,omitempty"`
	Turn       *DiscussionTurn `json:"turn,omitempty"`
	Discussion *Discussion     `json:"discussion,omitempty"`
	Notices    []string        `json:"notices,omitempty"`
}

// Finding is one confirmed problem. Its text is model output and may quote
// the repository: a front end shows it as plain text, never as markup.
type Finding struct {
	Rank     int    `json:"rank"`
	Identity string `json:"identity"`
	// Key is the tracked finding key, which later reviews of the repository
	// keep for the same defect. It is empty in records kept before keys, and
	// when the review assigned none.
	Key string `json:"key,omitempty"`
	// Severity is the review severity: critical, high, medium or low. A
	// saved record may also hold hint.
	Severity string `json:"severity"`
	Title    string `json:"title"`
	Claim    string `json:"claim"`
	Category string `json:"category,omitempty"`
	Fix      string `json:"fix,omitempty"`
	Path     string `json:"path"`
	// Side is "head" for lines of the change, "base" for removed lines;
	// HeadLine is then the head line beside the removal, or 0.
	Side           string `json:"side"`
	StartLine      uint32 `json:"start_line"`
	EndLine        uint32 `json:"end_line"`
	HeadLine       uint32 `json:"head_line,omitempty"`
	PreExisting    bool   `json:"pre_existing,omitempty"`
	UnprovenOrigin bool   `json:"unproven_origin,omitempty"`
	// Blocking is whether the finding blocks CI by its severity and origin.
	// An ignored finding never blocks, whatever Blocking says.
	Blocking bool `json:"blocking"`
	// Ignored is set while the finding matches a finding you ignored, for
	// IgnoreReason, which is your text: a front end shows it as plain text.
	Ignored      bool   `json:"ignored,omitempty"`
	IgnoreReason string `json:"ignore_reason,omitempty"`
	// ResemblesIgnored is the key of a finding you ignored that this one is
	// close to, but not close enough for the ignore to hold; it is reported.
	ResemblesIgnored string   `json:"resembles_ignored,omitempty"`
	Reviewers        []string `json:"reviewers,omitempty"`
	AlsoReportedAs   []string `json:"also_reported_as,omitempty"`
	// Finders are the routes whose models proposed the finding, and Evidence
	// the IDs of the sources its verdict cites. A discussion needs both; a
	// review saved without them keeps neither.
	Finders  []Route  `json:"finders,omitempty"`
	Evidence []string `json:"evidence,omitempty"`
	// SeverityNote, when set, says that the host changed the checker's level,
	// from what to what and why; Severity is then the host's level.
	// ProposedSeverity is the finder's proposed level and SeverityReason the
	// checker's reason for its level, model text a front end shows as plain
	// text. All are empty in older records.
	SeverityNote     string `json:"severity_note,omitempty"`
	ProposedSeverity string `json:"proposed_severity,omitempty"`
	SeverityReason   string `json:"severity_reason,omitempty"`
	// Unit, Module and Group are set for a codebase review. Unit is the ID of
	// the unit that has the finding, and Module names its module. Findings
	// with the same Group are near-identical and shown as one, in the module
	// of the first; groups are numbered in the order they are shown. An
	// ignored finding has no group.
	Unit   string `json:"unit,omitempty"`
	Module string `json:"module,omitempty"`
	Group  int    `json:"group,omitempty"`
}

// The kinds of tracked findings. The two are kept apart, so a finding of
// each can have the same key.
const (
	FindingKindChange   = "change"
	FindingKindCodebase = "codebase"
)

// FindingKind is the kind of the review's findings.
func (r Review) FindingKind() string {
	if r.Kind == KindCodebase {
		return FindingKindCodebase
	}
	return FindingKindChange
}

// MaxIgnoreReasonBytes bounds the reason for ignoring a finding.
const MaxIgnoreReasonBytes = 500

// ErrUnknownFinding is the error of an ignore or a reopen whose key names no
// tracked finding of the repository.
var ErrUnknownFinding = errors.New("no tracked finding of this repository has that key")

// ErrBothKinds is the error of an ignore or a reopen that names no kind,
// when a finding of each kind has the key.
var ErrBothKinds = errors.New("a change review's finding and a codebase review's finding have that key; say which kind it is")

// ErrNotIgnored is the error of reopening a finding that is not ignored.
var ErrNotIgnored = errors.New("the finding is not ignored")

// ErrBaseSideFinding is the error of ignoring a finding on removed base
// lines: later reviews cannot follow those lines, so it cannot be ignored.
var ErrBaseSideFinding = errors.New("a finding on removed lines cannot be ignored, because later reviews cannot follow those lines")

// ErrLinesUnknown is the error of ignoring a finding whose cited lines its
// last review did not record, so a later review could not tell whether they
// changed.
var ErrLinesUnknown = errors.New("the last review of this finding did not record its lines; run that review again, then ignore it")

var findingKey = regexp.MustCompile(`^F-[0-9a-f]{12}$`)

// ValidFindingKey reports whether key is a tracked finding key: F- and 12
// lowercase hex digits.
func ValidFindingKey(key string) bool { return findingKey.MatchString(key) }

// IgnoreReason is the reason an ignore keeps: the words of raw joined by
// single spaces. It fails for a reason that is empty, holds a control or
// format character, or is longer than MaxIgnoreReasonBytes.
func IgnoreReason(raw string) (string, error) {
	if !utf8.ValidString(raw) {
		return "", errors.New("the reason is not text")
	}
	text := strings.Join(strings.Fields(raw), " ")
	for _, character := range text {
		if unicode.IsControl(character) || unicode.In(character, unicode.Cf) {
			return "", errors.New("the reason holds a control character")
		}
	}
	switch {
	case text == "":
		return "", errors.New("give a reason")
	case len(text) > MaxIgnoreReasonBytes:
		return "", fmt.Errorf("the reason is longer than %d bytes", MaxIgnoreReasonBytes)
	}
	return text, nil
}

// IgnoreRequest asks to ignore the tracked finding Key in later reviews, for
// Reason. Kind is the finding's kind; without it, a key that a finding of
// each kind has is refused with ErrBothKinds.
type IgnoreRequest struct {
	Key    string `json:"key"`
	Kind   string `json:"kind,omitempty"`
	Reason string `json:"reason"`
}

// LearningRequest asks to keep Text, which you wrote or edited in the
// discussion of the finding with identity Finding of the saved review
// RecordID, as a learning for the path globs Paths, or for every file without
// them.
type LearningRequest struct {
	RecordID string   `json:"record_id"`
	Finding  string   `json:"finding"`
	Text     string   `json:"text"`
	Paths    []string `json:"paths"`
}

// Route names a model route a review used, as the setup declared it. Record
// is the identity of the route's registry record.
type Route struct {
	Record       string `json:"record"`
	Zone         string `json:"zone"`
	Provider     string `json:"provider"`
	Adapter      string `json:"adapter"`
	Connection   string `json:"connection"`
	Model        string `json:"model"`
	ModelVersion string `json:"model_version,omitempty"`
}

// Regression is a test that passed on base and fails on head.
type Regression struct {
	Check string `json:"check"`
	Test  string `json:"test"`
}

// ModelCheck is a test the checker wrote that showed its finding.
type ModelCheck struct {
	Finding string   `json:"finding"`
	Status  string   `json:"status"`
	Path    string   `json:"path"`
	Content string   `json:"content"`
	Tests   []string `json:"tests"`
}

// Check is a custom check's outcome: its name, its mode (error or warning),
// its status (passed, failed, inconclusive, could_not_evaluate or
// not_applicable), the reason on one line, and the lines it cites as
// "PATH:START-END", followed by " (removed)" for base lines of a removed
// file. Blocking is set when it keeps CI from passing.
type Check struct {
	Name     string   `json:"name"`
	Mode     string   `json:"mode"`
	Status   string   `json:"status"`
	Reason   string   `json:"reason,omitempty"`
	Evidence []string `json:"evidence,omitempty"`
	Blocking bool     `json:"blocking,omitempty"`
}

// checkStatuses is the order ChecksSummary counts the statuses in.
var checkStatuses = []string{"passed", "failed", "inconclusive", "could_not_evaluate", "not_applicable"}

// ChecksSummary counts checks by status, such as "3 passed, 1 failed".
func ChecksSummary(checks []Check) string {
	counts := map[string]int{}
	for _, check := range checks {
		counts[check.Status]++
	}
	var parts []string
	for _, status := range checkStatuses {
		if counts[status] > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", counts[status], strings.ReplaceAll(status, "_", " ")))
		}
	}
	return strings.Join(parts, ", ")
}

// CheckText words one check: name, mode, status, whether it blocks CI, the
// reason and the lines it cites.
func CheckText(check Check) string {
	text := check.Name + " (" + check.Mode + "): " + strings.ReplaceAll(check.Status, "_", " ")
	if check.Blocking {
		text += ", blocks CI"
	}
	if check.Reason != "" {
		text += "; " + check.Reason
	}
	if len(check.Evidence) > 0 {
		text += " (" + strings.Join(check.Evidence, ", ") + ")"
	}
	return text
}

// The kinds of review, as ReviewRequest and Review name them.
const (
	// KindBranch is HEAD against its merge base with the default branch.
	KindBranch = "branch"
	// KindSinceLast is HEAD against the head of your last finished review
	// of the branch.
	KindSinceLast = "since_last"
	// KindLastCommit is HEAD against its first parent.
	KindLastCommit = "last_commit"
	// KindCommits is Base against Head.
	KindCommits = "commits"
	// KindUncommitted is HEAD against a commit built from the staged,
	// unstaged and untracked changes, and KindStaged against one built from
	// the staged changes only.
	KindUncommitted = "uncommitted"
	KindStaged      = "staged"
	// KindCodebase is the code at Head reviewed as existing code, with no
	// Base. It starts from a CodebaseEstimate; it is kept in the history but
	// is never a branch's last review.
	KindCodebase = "codebase"
)

// ReviewRequest is what a front end asks for. Kind is the kind of review,
// or empty to choose it as `yu review` does without a kind flag. Base
// and Head are set only for KindCommits, where Head defaults to HEAD.
// Checks is "run" or "skip", or empty for the answer saved with `yu
// checks`. Note is the reviewer's note for both models: at most 4 KiB of
// text after trimming, or empty for none.
//
// The fields after Note are only for KindCodebase, which takes no Base, Head
// or ModelChecks. Path is the folder or file to review, relative to the
// repository's top folder, or empty for all of it. MaxUnits is the most
// units planned, or 0 for the default. Fresh starts over instead of
// continuing a review that stopped. An estimate takes MaxCostMicroUSD as the
// cost cap, or nil for the default one. A start repeats the estimate's
// request with its ID as EstimateID, and in MaxCostMicroUSD the estimate's
// cap or a lower one, or nil when the estimate has none.
type ReviewRequest struct {
	Kind        string `json:"kind,omitempty"`
	Base        string `json:"base,omitempty"`
	Head        string `json:"head,omitempty"`
	Checks      string `json:"checks,omitempty"`
	ModelChecks bool   `json:"model_checks,omitempty"`
	Note        string `json:"note,omitempty"`

	Path            string  `json:"path,omitempty"`
	MaxUnits        int     `json:"max_units,omitempty"`
	MaxCostMicroUSD *uint64 `json:"max_cost_micro_usd,omitempty"`
	EstimateID      string  `json:"estimate_id,omitempty"`
	Fresh           bool    `json:"fresh,omitempty"`
}

// Row is one line of a status card: State is "ok", "optional", "attention"
// or "fail", and Next names the commands that fix it.
type Row struct {
	Label string   `json:"label"`
	Value string   `json:"value"`
	State string   `json:"state"`
	Next  []string `json:"next,omitempty"`
}

// Section is a titled group of rows, as `yu doctor` prints them.
type Section struct {
	Title string `json:"title"`
	Rows  []Row  `json:"rows"`
}

// KeySpending is the recorded spending of one API key, as `yu usage`
// reports it: Spent of Limit (empty when none is set) in the Period, "week",
// "month" or "year", that contains now. Both are amounts in dollars, such as
// "$3.94". Label names the key's variable and its provider, never the key.
type KeySpending struct {
	Label  string `json:"label"`
	Period string `json:"period"`
	Spent  string `json:"spent"`
	Limit  string `json:"limit,omitempty"`
	// Percent is Spent as a percentage of Limit, rounded down, and Alerts
	// the limit's alert percentages, such as "80% and 100%".
	Percent uint64 `json:"percent"`
	Alerts  string `json:"alerts,omitempty"`
	// State is "ok", "attention" from the first alert on, "fail" at the
	// limit, or "optional" without one.
	State string `json:"state"`
	// Unreported counts the reviews whose usage was not reported. Spent
	// includes them at their reservation.
	Unreported int `json:"unreported,omitempty"`
	// Problem says why the spending cannot be read; only Label, State and
	// Next are then set.
	Problem string `json:"problem,omitempty"`
	// Next is the command that sets a limit, or shows the problem.
	Next string `json:"next"`
}

// KindChoice is one kind of review a front end offers. Summary says what it
// reviews, when that is known before the review; Reason says why it cannot
// run now, when Available is false.
type KindChoice struct {
	Kind      string `json:"kind"`
	Available bool   `json:"available"`
	Summary   string `json:"summary,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

// ReviewChoice is what a review would cover. Auto is the kind `yu
// review` chooses without a kind flag, with the Summary and Reason it
// prints, or empty when no review can run, with Problem saying why. Kinds
// are the kinds a front end offers, in order.
type ReviewChoice struct {
	Auto    string       `json:"auto,omitempty"`
	Summary string       `json:"summary,omitempty"`
	Reason  string       `json:"reason,omitempty"`
	Problem string       `json:"problem,omitempty"`
	Kinds   []KindChoice `json:"kinds"`
}

// Home is what a front end shows first for a repository: its name, whether
// it has a usable setup, the change a review would cover, the status rows
// of `yu status`, the spending of the setup's keys, and the review
// history. Spending is empty for a setup without keys that cost money, and
// Choice is nil outside a Git checkout.
type Home struct {
	Title string `json:"title"`
	Ready bool   `json:"ready"`
	// Checks is the saved answer for the repository checks: "allowed",
	// "denied", or empty when it was never given.
	Checks   string        `json:"checks,omitempty"`
	Change   string        `json:"change,omitempty"`
	Choice   *ReviewChoice `json:"review_choice,omitempty"`
	Rows     []Row         `json:"rows"`
	Spending []KeySpending `json:"spending,omitempty"`
	History  []Record      `json:"history"`
	// Ignores are the findings you ignore now, newest ignore first, at most
	// MaxListedIgnores; IgnoresNotListed counts the rest.
	Ignores          []TrackedIgnore `json:"ignores,omitempty"`
	IgnoresNotListed int             `json:"ignores_not_listed,omitempty"`
}

// MaxListedIgnores bounds the ignored findings a home lists.
const MaxListedIgnores = 200

// TrackedIgnore is a finding you ignored, as the review state keeps it: where
// a review last reported it, when you ignored it, the severity it had then
// and your reason, which a front end shows as plain text.
type TrackedIgnore struct {
	Key             string `json:"key"`
	Kind            string `json:"kind"`
	Severity        string `json:"severity"`
	Title           string `json:"title"`
	Path            string `json:"path"`
	StartLine       uint32 `json:"start_line"`
	EndLine         uint32 `json:"end_line"`
	IgnoredAt       string `json:"ignored_at"`
	IgnoredSeverity string `json:"ignored_severity"`
	Reason          string `json:"reason"`
}
