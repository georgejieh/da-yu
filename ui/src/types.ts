// The JSON the yu ui server sends, as internal/reviewapp defines it.
// Every string in it is model output or repository text: it is shown as
// plain text only.

export type RowState = "ok" | "optional" | "attention" | "fail";

export interface Row {
  label: string;
  value: string;
  state: RowState;
  next?: string[];
}

export interface Section {
  title: string;
  rows: Row[];
}

export interface Finding {
  rank: number;
  identity: string;
  // key is the tracked finding key, which survives later reviews.
  key?: string;
  severity: "critical" | "high" | "medium" | "low" | "hint";
  title: string;
  claim: string;
  category?: string;
  fix?: string;
  path: string;
  side: "head" | "base";
  start_line: number;
  end_line: number;
  head_line?: number;
  pre_existing?: boolean;
  unproven_origin?: boolean;
  blocking: boolean;
  // unit and module are where a codebase review found it, and findings with
  // the same group state one defect at several places.
  unit?: string;
  module?: string;
  group?: number;
  // ignored is set for a finding you ignored, with your reason, which shows
  // as plain text. An ignored finding never blocks.
  ignored?: boolean;
  ignore_reason?: string;
  // resembles_ignored is the key of a finding you ignored that this one is
  // close to, but not close enough for the ignore to hold.
  resembles_ignored?: string;
  reviewers?: string[];
  also_reported_as?: string[];
  // severity_note says that the host changed the checker's level, from what
  // to what and why; severity is then the host's level. proposed_severity is
  // the finder's level and severity_reason the checker's reason, model text
  // that shows as plain text. All are absent in older records.
  severity_note?: string;
  proposed_severity?: "critical" | "high" | "medium" | "low";
  severity_reason?: string;
}

export interface Regression {
  check: string;
  test: string;
}

export interface ModelCheck {
  finding: string;
  status: string;
  path: string;
  content: string;
  tests: string[];
}

// CustomCheck is a custom check's outcome. evidence holds "PATH:START-END"
// ranges, followed by " (removed)" for base lines of a removed file; blocking
// is set when it keeps CI from passing.
export interface CustomCheck {
  name: string;
  mode: "error" | "warning";
  status:
    | "passed"
    | "failed"
    | "inconclusive"
    | "could_not_evaluate"
    | "not_applicable";
  reason?: string;
  evidence?: string[];
  blocking?: boolean;
}

export interface Review {
  status: string;
  ci: string;
  finished: boolean;
  failure?: string;
  failure_hint?: string;
  base: string;
  head: string;
  branch?: string;
  // review_kind is the kind of review, such as branch or codebase; absent
  // in reviews kept before it. A codebase review has no base.
  review_kind?: string;
  reviewers?: string[];
  unfinished?: string[];
  findings: Finding[];
  regressions?: Regression[];
  model_checks?: ModelCheck[];
  // checks are the outcomes of the repository's custom checks; absent in
  // reviews kept before them and without checks.
  checks?: CustomCheck[];
  omitted?: number;
  excluded?: ExcludedFile[];
  excluded_not_listed?: number;
  cost_micro_usd: number;
  cost_known: boolean;
  note?: string;
  // risk and reading_order are absent in reviews kept before them.
  risk?: Risk;
  reading_order?: string[];
  reading_order_more?: number;
  // change_groups are the finder's groups of the changed files by purpose,
  // grouped by the model and not checked; change_groups_note says why the
  // grouping, or some of its paths, were left out. Both are absent without
  // a grouping.
  change_groups?: ChangeGroup[];
  change_groups_note?: string;
  // since, carried, carried_not_listed and recheck are set for a review of
  // the commits since your last review of the branch; recheck is one line on
  // the checker's second look at the carried findings whose lines changed.
  since?: string;
  carried?: CarriedFinding[];
  carried_not_listed?: number;
  recheck?: string;
  // codebase is set for a codebase review.
  codebase?: CodebaseScope;
}

// CodebaseScope is what a codebase review covered. stop is why it stopped
// before its last run, and units_left_out the units it did not reach. The
// fields after findings_not_kept are absent in older records.
export interface CodebaseScope {
  path: string;
  units: number;
  units_finished: number;
  files: number;
  planned_files: number;
  findings_not_kept?: number;
  max_units?: number;
  checks_run?: boolean;
  repository_checks?: RepositoryChecks;
  left_out?: string;
  stop?: string;
  units_left_out?: number;
  runs_reused?: number;
  cap_micro_usd?: number;
}

// RepositoryChecks is what the repository's checks found at the head of a
// codebase review.
export interface RepositoryChecks {
  summary: string;
  entries?: string[];
  entries_not_kept?: number;
  failing?: number;
}

// CarriedFinding is a finding carried from your last review of the branch.
// Open and not rechecked ones count as if the review had found them; one no
// longer found does not, and is never proven fixed.
export interface CarriedFinding {
  key: string;
  severity: Finding["severity"];
  category?: string;
  title: string;
  path: string;
  start_line: number;
  end_line: number;
  pre_existing: boolean;
  state: "open" | "ignored" | "not_rechecked" | "no_longer_found";
}

// ChangeGroup is one group of changed files. title and purpose are model
// text; other marks the group of the files no group names.
export interface ChangeGroup {
  title: string;
  purpose?: string;
  files: string[];
  other?: boolean;
}

// Risk says how carefully to read a change; summary gives every reason.
export interface Risk {
  level: "low" | "medium" | "high" | "critical";
  summary: string;
}

export interface ExcludedFile {
  path: string;
  glob: string;
}

// HistoryRecord is a saved review. The home lists it with finding_counts and
// no findings or discussions.
export interface HistoryRecord {
  id: string;
  recorded_at: string;
  review: Review;
  discussions?: Discussion[];
  finding_counts?: FindingCounts;
}

// FindingCounts counts the findings you did not ignore by severity, how many
// of them block, and the ignored ones.
export interface FindingCounts {
  severities: Partial<Record<Finding["severity"], number>>;
  blocking: number;
  ignored: number;
}

// FoundFinding is a finding of a saved review that matched a search.
export interface FoundFinding {
  record_id: string;
  recorded_at: string;
  branch?: string;
  identity: string;
  severity: Finding["severity"];
  blocking: boolean;
  title: string;
  path: string;
  start_line: number;
  end_line: number;
}

// FindingSearch is the first findings that matched, and how many did.
export interface FindingSearch {
  findings: FoundFinding[];
  total: number;
}

export interface DiscussionRequest {
  record_id: string;
  finding: string;
  message: string;
  recheck?: boolean;
}

export interface LearningRequest {
  record_id: string;
  finding: string;
  text: string;
  paths: string[];
}

// Learning is a note kept for later reviews; paths empty or null means every
// file.
export interface Learning {
  id: string;
  text: string;
  paths: string[] | null;
  created_at: string;
  from?: { record: string; key: string };
  enabled: boolean;
}

export interface DiscussionTurn {
  at: string;
  message: string;
  recheck?: boolean;
  answer: string;
  verdict: "stands" | "withdrawn" | "unclear";
  cost_micro_usd: number;
  cost_known: boolean;
}

export interface Discussion {
  finding: string;
  withdrawn?: boolean;
  turns: DiscussionTurn[];
}

// A result may carry both a turn and a problem: the checker answered, but
// the answer was not kept.
export interface DiscussionResult {
  code: number;
  problem?: string;
  hint?: string;
  turn?: DiscussionTurn;
  discussion?: Discussion;
  notices?: string[];
}

// Turn is a message of this session: on its way to the checker until it has
// a result.
export interface Turn {
  id: string;
  request: DiscussionRequest;
  started_at: string;
  stopping?: boolean;
  result?: DiscussionResult;
}

// QuestionRequest is a question about the codebase, in the conversation with
// that ID or in a new one.
export interface QuestionRequest {
  question: string;
  conversation?: string;
}

// QuestionCitation is a checked citation: of kind file for lines of path, or
// of a fact about the codebase with its label and, when it has one, its place.
export interface QuestionCitation {
  kind: string;
  label?: string;
  path?: string;
  start_line?: number;
  end_line?: number;
}

export interface QuestionStatement {
  text: string;
  cites: QuestionCitation[];
  uncited?: boolean;
}

// QuestionTurn is a question and its answer; details are the lines yu ask
// prints under the answer.
export interface QuestionTurn {
  at: string;
  commit: string;
  question: string;
  statements: QuestionStatement[];
  run_id: string;
  details?: string[];
}

// Spent is what was sent, and its cost: an upper bound unless cost_known.
export interface Spent {
  requests: number;
  cost_micro_usd: number;
  cost_known: boolean;
}

// QuestionResult is how a question ended; kept says the turn was saved in
// conversation.
export interface QuestionResult extends Spent {
  code: number;
  problem?: string;
  hint?: string;
  conversation?: string;
  kept?: boolean;
  turn?: QuestionTurn;
  notices?: string[];
}

// Question is a question of this session: being answered until it has a
// result.
export interface Question {
  id: string;
  request: QuestionRequest;
  started_at: string;
  stopping?: boolean;
  result?: QuestionResult;
}

export interface ConversationSummary {
  id: string;
  asked_at: string;
  first_question: string;
  turns: number;
}

export interface Conversation {
  id: string;
  turns: QuestionTurn[];
}

// KeySpending is what one API key spent of its limit in the period; only
// label, state and next count when there is a problem.
export interface KeySpending {
  label: string;
  period: "week" | "month" | "year" | "";
  spent: string;
  limit?: string;
  percent: number;
  alerts?: string;
  state: RowState;
  unreported?: number;
  problem?: string;
  next: string;
}

export type ReviewKind =
  | "since_last"
  | "branch"
  | "last_commit"
  | "uncommitted"
  | "commits"
  | "codebase";

// KindChoice is one kind of review; reason says why it cannot run now.
export interface KindChoice {
  kind: ReviewKind;
  available: boolean;
  summary?: string;
  reason?: string;
}

// ReviewChoice is what a review would cover: auto is the kind chosen when
// none is asked for, with its summary and reason, or absent with problem
// saying why no review can run.
export interface ReviewChoice {
  auto?: ReviewKind;
  summary?: string;
  reason?: string;
  problem?: string;
  kinds: KindChoice[];
}

export interface Home {
  title: string;
  ready: boolean;
  checks?: "allowed" | "denied" | "";
  change?: string;
  review_choice?: ReviewChoice;
  rows: Row[];
  spending?: KeySpending[];
  history: HistoryRecord[];
  // ignores are the findings you ignore now, newest first; ignores_not_listed
  // counts those past the bound.
  ignores?: TrackedIgnore[];
  ignores_not_listed?: number;
}

// FindingKind says whether a change or a codebase review reported a finding.
// A finding of each kind can have the same key.
export type FindingKind = "change" | "codebase";

// TrackedIgnore is a finding you ignored, where a review last reported it,
// and your reason, which shows as plain text.
export interface TrackedIgnore {
  key: string;
  kind: FindingKind;
  severity: Finding["severity"];
  title: string;
  path: string;
  start_line: number;
  end_line: number;
  ignored_at: string;
  ignored_severity: Finding["severity"];
  reason: string;
}

export type EventKind =
  | "stage"
  | "stage_done"
  | "reviewers"
  | "reviewer_started"
  | "reviewer_done"
  | "request"
  | "notice"
  | "unit";

export interface ReviewEvent {
  kind: EventKind;
  at: string;
  stage?: string;
  reviewer?: string;
  request?: "finder" | "checker" | "model";
  retry?: boolean;
  total?: number;
  seconds?: number;
  text?: string;
  unit?: UnitProgress;
}

// UnitProgress is how far a codebase review is: the unit whose run started
// last, counted from 1, and how many finished. spent_micro_usd is an upper
// bound unless spent_exact; without cap_micro_usd there is no cost cap.
export interface UnitProgress {
  unit: number;
  units: number;
  units_done: number;
  module: string;
  path: string;
  spent_micro_usd: number;
  spent_exact: boolean;
  cap_micro_usd?: number;
}

export interface Result {
  code: number;
  record_id?: string;
  problem?: string;
  hint?: string;
  review?: Review;
  // estimate_changed says a codebase review did not start because it is no
  // longer the one estimated.
  estimate_changed?: boolean;
}

export interface EventsPage {
  events: ReviewEvent[];
  next: number;
  done: boolean;
  result?: Result;
}

// ReviewRequest leaves out kind for the automatic choice; base and head are
// only for a review of two commits.
export interface ReviewRequest {
  kind?: ReviewKind;
  base?: string;
  head?: string;
  checks: "run" | "skip";
  model_checks: boolean;
  note?: string;
}

// CurrentReview is the newest review of this session, and what was asked for;
// id is empty before the first one.
export interface CurrentReview {
  id: string;
  request?: Partial<ReviewRequest> & EstimateRequest & { estimate_id?: string };
}

// EstimateRequest is a codebase review to estimate; path is empty for the
// whole repository, max_units is absent for the default limit, and fresh
// starts a stopped review over.
export interface EstimateRequest {
  path?: string;
  checks?: "run" | "skip";
  note?: string;
  max_units?: number;
  max_cost_micro_usd?: number;
  fresh?: boolean;
}

// WorkCost is what a codebase review may cost before it starts. Only
// most_micro_usd counts the retries, and price_unknown the requests that
// neither amount covers.
export interface WorkCost {
  requests: number;
  retries: number;
  expected_micro_usd: number;
  most_micro_usd: number;
  price_unknown?: number;
  cap_micro_usd?: number;
  stops_at_micro_usd?: number;
  cap_given?: boolean;
  // cap_binds says the cap stops the review before it can cost the most.
  cap_binds?: boolean;
  free?: boolean;
}

export interface SummarySection {
  title: string;
  statements: QuestionStatement[];
}

// SummaryView is the kept codebase summary. sentence says whether a review of
// HEAD gets it or why not. problem is set when it could not be looked up.
export interface SummaryView {
  state?: "none" | "used" | "left_out";
  reason?: string;
  sentence?: string;
  commit?: string;
  model?: string;
  written_at?: string;
  files_changed_since?: number;
  details?: string[];
  sections?: SummarySection[];
  code: number;
  problem?: string;
  hint?: string;
}

export interface SummaryRequest {
  note?: string;
  estimate_id?: string;
  max_cost_micro_usd?: number;
}

// SummaryEstimate is what writing a summary would send and cost. id is set
// when it can start; otherwise problem says why not.
export interface SummaryEstimate {
  id?: string;
  commit?: string;
  destination?: string;
  scope?: string;
  cut?: string;
  cost: WorkCost;
  needs_cap_micro_usd?: number;
  code: number;
  problem?: string;
  hint?: string;
  notices?: string[];
}

// SummaryResult is how writing a summary ended. A code other than 0 says that
// none was kept.
export interface SummaryResult extends Spent {
  code: number;
  problem?: string;
  hint?: string;
  notices?: string[];
}

// SummaryEstimateJob and SummaryWrite run until they have a result.
export interface SummaryEstimateJob {
  id: string;
  request: SummaryRequest;
  started_at: string;
  stopping?: boolean;
  result?: SummaryEstimate;
}

export interface SummaryWrite {
  id: string;
  request: SummaryRequest;
  started_at: string;
  stopping?: boolean;
  result?: SummaryResult;
}

// CodebaseEstimate is what a codebase review would cover, send and cost. id
// is set when it can start; otherwise problem says why not.
export interface CodebaseEstimate {
  id?: string;
  head?: string;
  path?: string;
  destination?: string;
  units: number;
  files: number;
  bytes: number;
  reviewers?: string[];
  cost: WorkCost;
  left_out?: string;
  incomplete?: string[];
  checks?: boolean;
  unfinished?: {
    units_done: number;
    spent_micro_usd: number;
    spent_exact: boolean;
  };
  // needs_cap_micro_usd is the smallest cap that allows the next run, when
  // the cap does not.
  needs_cap_micro_usd?: number;
  code: number;
  problem?: string;
  hint?: string;
  can_start_over?: boolean;
  notices?: string[];
}

// Estimate is an estimate of this session, being worked out until it has a
// result.
export interface Estimate {
  id: string;
  request: EstimateRequest;
  started_at: string;
  stopping?: boolean;
  result?: CodebaseEstimate;
}

// SetupState is a setup session, the steps of yu init as a form. A key's
// text is never in it.
export interface SetupState {
  session: string;
  revision: number;
  phase: "opening" | "choose" | "steps" | "saved" | "blocked";
  busy?: boolean;
  step: number;
  repository: string;
  folder?: string;
  problem?: SetupProblem;
  notice?: SetupNote;
  changes?: SetupChange[];
  scanner?: SetupProblem;
  providers?: SetupProvider[];
  provider?: string;
  // current is the provider of the saved setup.
  current?: string;
  routes?: { value: string; label: string }[];
  route?: string;
  hint?: SetupProblem;
  destination?: string;
  servers?: SetupServer[];
  key?: SetupKey;
  questions?: SetupQuestion[];
  notes?: SetupNote[];
  finder?: SetupModel[];
  checker?: SetupModel[];
  // same_models leaves checker out: its models are the finder's.
  same_models?: boolean;
  rule?: string;
  finder_facts?: string[];
  checker_facts?: string[];
  signin?: SetupSignin;
  chatgpt?: SetupChatGPT;
  spending?: { about: string; unset?: string };
  sandbox?: string;
  summary?: Row[];
  declarations?: { title: string; facts: string[]; doc: string }[];
  probe?: string;
  saved?: SetupSaved;
}

export interface SetupProblem {
  text: string;
  commands?: string[];
  again?: boolean;
}

export interface SetupNote {
  step?: number;
  text: string;
  warning?: boolean;
}

export interface SetupChange {
  setting: "route" | "key" | "spending" | "checks";
  label: string;
  value: string;
  question?: string;
  proposed?: string;
}

export interface SetupProvider {
  key: string;
  name: string;
  about: string;
  detail: string;
}

// SetupSignin says what the sign-in check sends, and how the last check of
// the chosen finder model went.
export interface SetupSignin {
  about: string;
  result?: string;
  ok?: boolean;
  commands?: string[];
}

// SetupChatGPT is the ChatGPT sign-in of a setup on a ChatGPT plan. It names
// accounts by their tag, and holds no token, code or client ID.
export interface SetupChatGPT {
  status:
    | "signed-out"
    | "pending"
    | "signed-in"
    | "failed"
    | "canceled"
    | "timed-out";
  // open is the one-time address on this machine that leads to OpenAI's
  // sign-in page while the sign-in is pending.
  open?: string;
  // account is the tag of the account the setup uses.
  account?: string;
  // accounts are the other accounts saved on this machine.
  accounts?: { tag: string; ready?: boolean }[];
  message?: string;
  // usage is the page where the plan's usage is managed.
  usage: string;
}

export interface SetupServer {
  name: string;
  endpoint: string;
  models: number;
}

// SetupKey says where the provider's key is, never what it is: set when one
// was found, entered with the length of one typed for this setup and ending
// with its last four characters.
export interface SetupKey {
  variable: string;
  provider: string;
  set?: string;
  entered?: number;
  ending?: string;
  checked?: string;
  warning?: boolean;
  problem?: string;
  // unusable says why a saved key cannot be used.
  unusable?: string;
  saves: string;
  later: string;
}

export interface SetupQuestion {
  step: number;
  name: string;
  kind: "text" | "yesno" | "evidence";
  group?: string;
  label: string;
  value: string;
  proposed?: string;
  missing?: boolean;
  problem?: string;
  fetched?: string;
  fetched_from?: string;
  fetched_bytes?: number;
}

export interface SetupModel {
  id: string;
  family?: string;
  price?: string;
  notes?: string[];
}

export interface SetupSaved {
  ready: boolean;
  folder: string;
  summary: string;
  rows: Row[] | null;
  checks: Row[] | null;
}
