// The fixture server for the end-to-end checks. It serves the built page
// with the headers yu ui sends and answers the API with fixed data.
// The session token picks the scenario: it is the scenario's name in hex,
// padded with zeros (see fixtures.ts). It holds no secrets.
import { readFileSync } from "node:fs";
import { createServer } from "node:http";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { setups } from "./setups.mjs";

const dist = join(
  dirname(fileURLToPath(import.meta.url)),
  "../../internal/webui/dist",
);
const port = Number(process.env.DA_YU_E2E_PORT ?? 4174);

// The headers of internal/webui/server.go.
const headers = {
  "Content-Security-Policy":
    "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self' data:; font-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'",
  "X-Content-Type-Options": "nosniff",
  "Referrer-Policy": "no-referrer",
  "Cross-Origin-Opener-Policy": "same-origin",
  "Cross-Origin-Resource-Policy": "same-origin",
};

const head = "1a2b3c4d".repeat(5);
const base = "9f8e7d6c".repeat(5);

const review = {
  status: "findings",
  ci: "blocked",
  finished: true,
  base,
  head,
  branch: "fix/rounding",
  reviewers: ["general", "bug_hunter", "security_probe", "drift_auditor"],
  findings: [
    {
      rank: 1,
      identity: "f1",
      severity: "high",
      title:
        "Rounding now truncates negative amounts <script>alert(1)</script>",
      claim:
        "RoundHalfEven now takes the whole part with int64(x), which truncates toward zero. For a negative half such as -2.5 the half-even branch no longer matches, so the value falls through to math.Round and becomes -3 instead of -2.",
      category: "correctness",
      fix: "Use math.RoundToEven(x), or floor before the half-even step.",
      path: "ledger/round.go",
      side: "head",
      start_line: 5,
      end_line: 6,
      blocking: true,
      reviewers: ["general", "bug_hunter"],
      also_reported_as: ["Negative halves round away from zero"],
    },
    {
      rank: 2,
      identity: "f2",
      severity: "medium",
      title: "Totals skip the last page of entries",
      claim: "The loop stops one page early, so the last page is never added.",
      path: "ledger/totals.go",
      side: "head",
      start_line: 3,
      end_line: 3,
      blocking: true,
      reviewers: ["drift_auditor"],
    },
    {
      rank: 3,
      identity: "f3",
      severity: "low",
      title: "Error message includes the account number",
      claim: "The account number is written to the log on a failed lookup.",
      category: "privacy",
      path: "ledger/api.go",
      side: "base",
      start_line: 2,
      end_line: 2,
      blocking: false,
    },
  ],
  regressions: [
    { check: "go test", test: "ledger.TestRoundHalfEven" },
    { check: "go test", test: "ledger.TestTotals" },
  ],
  model_checks: [
    {
      finding: "f1",
      status: "passes_on_base",
      path: "ledger/round_yu_test.go",
      content:
        'func TestYuRoundNegative(t *testing.T) {\n\tif got := RoundHalfEven(-2.5); got != -2 {\n\t\tt.Fatalf("got %d", got)\n\t}\n}',
      tests: ["TestYuRoundNegative"],
    },
  ],
  cost_micro_usd: 410000,
  cost_known: true,
};

const clean = {
  ...review,
  status: "no_candidates",
  ci: "pass",
  findings: [],
  regressions: [],
  model_checks: [],
  cost_micro_usd: 190000,
};

const history = [
  { id: "r1", recorded_at: "2026-11-28T09:12:00Z", review },
  {
    id: "r2",
    recorded_at: "2026-11-27T17:40:00Z",
    review: { ...review, ci: "pass", findings: review.findings.slice(2) },
  },
  {
    id: "r3",
    recorded_at: "2026-11-25T10:00:00Z",
    review: { ...clean, branch: undefined },
  },
];

const rows = [
  { label: "Repository", value: "~/src/ledger", state: "ok" },
  { label: "Setup", value: "~/.config/da-yu/ledger", state: "ok" },
  { label: "Runs on", value: "OpenRouter, zero data retention", state: "ok" },
  { label: "Finder", value: "deepseek-v4-flash", state: "ok" },
  { label: "Checker", value: "claude-haiku-5.5", state: "ok" },
  {
    label: "Spending",
    value: "$3.94 of your $20.00 monthly limit this month (19%)",
    state: "ok",
  },
  {
    label: "Update",
    value: "A newer version is available: 0.1.1",
    state: "attention",
    next: ["yu update"],
  },
];

// key is what one API key spent of a limit of $20.00 a month.
function key({ name = "OPENROUTER", ...rest } = {}) {
  const variable = `DA_YU_PROVIDER_${name}`;
  return {
    label: `${variable} (openrouter)`,
    period: "month",
    spent: "$3.94",
    limit: "$20.00",
    percent: 19,
    alerts: "80% and 100%",
    state: "ok",
    next: `yu usage set --credential-env ${variable} --limit USD`,
    ...rest,
  };
}
const unlimited = { limit: undefined, alerts: undefined, state: "optional" };

function home(list, spending = [key()]) {
  return {
    title: "~/src/ledger",
    ready: true,
    checks: "allowed",
    change:
      "fix/rounding → main · 3 commits · 4 files changed, 61 insertions(+), 18 deletions(-)",
    review_choice: {
      auto: "branch",
      summary: "the commits on fix/rounding since its merge base with main",
      reason: "Chosen because HEAD has commits since its merge base with main.",
      kinds: [
        {
          kind: "branch",
          available: true,
          summary: "the commits on fix/rounding since its merge base with main",
        },
        {
          kind: "last_commit",
          available: true,
          summary: "the last commit, HEAD against its first parent",
        },
        { kind: "commits", available: true },
      ],
    },
    rows,
    spending,
    history: list,
  };
}

const doctor = [
  {
    title: "Install",
    rows: [
      { label: "Version", value: "0.1.0", state: "ok" },
      {
        label: "Update",
        value: "0.1.1 is available",
        state: "attention",
        next: ["yu update"],
      },
    ],
  },
  {
    title: "Keys",
    rows: [
      {
        label: "OpenRouter",
        value: "OPENROUTER_API_KEY is not set",
        state: "fail",
        next: ["yu keys"],
      },
    ],
  },
];

const at = (time) => `2026-11-28T${time}Z`;
const running = [
  { kind: "stage", at: at("11:58:00"), stage: "Indexing the repository" },
  {
    kind: "stage_done",
    at: at("11:58:06"),
    stage: "Indexing the repository",
    seconds: 6,
  },
  { kind: "stage", at: at("11:58:06"), stage: "Repository checks" },
  {
    kind: "stage_done",
    at: at("11:58:48"),
    stage: "Repository checks",
    seconds: 42,
  },
  { kind: "stage", at: at("11:58:48"), stage: "Preparing the review" },
  {
    kind: "stage_done",
    at: at("11:58:50"),
    stage: "Preparing the review",
    seconds: 2,
  },
  { kind: "reviewers", at: at("11:58:50"), total: 4 },
  { kind: "stage", at: at("11:58:50"), stage: "Reviewing" },
  { kind: "reviewer_started", at: at("11:58:50"), reviewer: "general" },
  { kind: "reviewer_started", at: at("11:58:50"), reviewer: "bug_hunter" },
  {
    kind: "request",
    at: at("11:58:51"),
    reviewer: "general",
    request: "finder",
  },
  {
    kind: "request",
    at: at("11:58:51"),
    reviewer: "bug_hunter",
    request: "finder",
  },
  {
    kind: "notice",
    at: at("11:59:10"),
    text: "Spending is at 80% of this month's limit.",
  },
  {
    kind: "request",
    at: at("11:59:30"),
    reviewer: "general",
    request: "checker",
  },
  { kind: "reviewer_done", at: at("11:59:40"), reviewer: "general" },
  { kind: "reviewer_started", at: at("11:59:40"), reviewer: "security_probe" },
  {
    kind: "request",
    at: at("11:59:41"),
    reviewer: "security_probe",
    request: "finder",
    retry: true,
  },
];
const finished = [
  ...running,
  { kind: "reviewer_done", at: at("11:59:50"), reviewer: "bug_hunter" },
  { kind: "reviewer_started", at: at("11:59:50"), reviewer: "drift_auditor" },
  { kind: "reviewer_done", at: at("11:59:55"), reviewer: "security_probe" },
  { kind: "reviewer_done", at: at("11:59:58"), reviewer: "drift_auditor" },
  { kind: "stage_done", at: at("11:59:58"), stage: "Reviewing", seconds: 68 },
  { kind: "stage", at: at("11:59:58"), stage: "Finishing" },
];

const runId = "0123456789abcdef";
const estimateId = "00112233445566ff";
// estimate is what the whole codebase would cost; its texts hold markup,
// which must show as text.
const estimate = {
  id: "e1",
  head,
  path: ".",
  destination: "OpenRouter, zero data retention",
  units: 57,
  files: 431,
  bytes: 1_840_000,
  reviewers: ["general", "security_probe"],
  cost: {
    requests: 228,
    retries: 114,
    expected_micro_usd: 3_100_000,
    most_micro_usd: 9_400_000,
    cap_micro_usd: 5_050_000,
    stops_at_micro_usd: 4_650_000,
    cap_binds: true,
  },
  left_out: "12 generated files, 88 test files",
  checks: true,
  unfinished: {
    units_done: 21,
    spent_micro_usd: 1_180_000,
    spent_exact: true,
  },
  code: 0,
  notices: [
    ".da-yu/config.yaml is read at <b>main</b>, not at HEAD: a branch does not steer its own review.",
  ],
};
const codebaseRunning = [
  ...running.slice(0, 6),
  { kind: "reviewers", at: at("11:58:50"), total: 114 },
  { kind: "stage", at: at("11:58:50"), stage: "Reviewing" },
  {
    kind: "unit",
    at: at("11:59:41"),
    unit: {
      unit: 22,
      units: 57,
      units_done: 21,
      module: "internal/webui",
      path: "internal/webui/a_file_with_a_rather_long_name_<b>server</b>.go",
      spent_micro_usd: 1_310_000,
      spent_exact: true,
      cap_micro_usd: 5_050_000,
    },
  },
];
// codebaseReview is a finished review of the whole codebase, whose first
// finding is at three places, and codebaseStopped one that did not get to the
// end; their texts hold markup, which must show as text.
const codebaseFinding = (rank, path, title, rest) => ({
  ...review.findings[0],
  rank,
  identity: `c${rank}`,
  key: `F-5b1c9e07a2d${rank}`,
  title,
  path,
  origin: "existing",
  ...rest,
});
const codebaseReview = {
  ...review,
  base: "",
  branch: undefined,
  review_kind: "codebase",
  regressions: [],
  model_checks: [],
  findings: [
    codebaseFinding(1, "internal/webui/server.go", "The body is not bounded", {
      module: "internal/webui",
      group: 1,
    }),
    codebaseFinding(
      2,
      "internal/a_package_with_a_rather_long_name/handler_of_the_other_service.go",
      "The body is not bounded either",
      { module: "internal/a_package_with_a_rather_long_name", group: 1 },
    ),
    codebaseFinding(3, "main.go", "An error is dropped <b>here</b>", {
      module: ".",
      group: 2,
      severity: "medium",
    }),
    codebaseFinding(4, "internal/webui/jobs.go", "The body is not bounded", {
      module: "internal/webui",
      group: 1,
      severity: "low",
      blocking: false,
    }),
    codebaseFinding(5, "internal/webui/events.go", "A timer is never stopped", {
      module: "internal/webui",
      group: 3,
      severity: "low",
      blocking: false,
    }),
  ],
  cost_micro_usd: 3_420_000,
  codebase: {
    path: ".",
    units: 57,
    units_finished: 57,
    files: 431,
    planned_files: 431,
    checks_run: true,
    left_out: "12 generated files, 88 test files",
    runs_reused: 40,
    cap_micro_usd: 5_050_000,
  },
};
const codebaseStopped = {
  ...codebaseReview,
  status: "refused",
  finished: false,
  failure:
    "The review stopped at the cost cap. To continue, set a cost cap of $5.44 or more.",
  findings: codebaseReview.findings.slice(0, 3),
  unfinished: ["internal/<b>webui</b>, unit 22: the answer was cut off"],
  cost_micro_usd: 4_980_000,
  cost_known: false,
  note: "Look at the error paths.",
  codebase: {
    ...codebaseReview.codebase,
    units_finished: 21,
    files: 160,
    findings_not_kept: 2,
    max_units: 60,
    repository_checks: {
      summary: "go test failed on 1 package",
      entries: ["internal/webui: TestServer <img src=x onerror=alert(1)>"],
      entries_not_kept: 3,
    },
    stop: "cost_cap",
    units_left_out: 35,
    runs_reused: undefined,
  },
};
const codebaseHistory = (saved) => [
  { id: "c1", recorded_at: "2026-11-28T10:30:00Z", review: saved },
  ...history,
];

const turnId = "fedcba9876543210";
// keyedReview is the review with tracked keys, and its second finding
// ignored.
const keyedReview = {
  ...review,
  findings: review.findings.map((finding, index) => ({
    ...finding,
    key: `F-3f9a2c71b0d${index}`,
    ...(finding.identity === "f2"
      ? {
          ignored: true,
          ignore_reason: "The last page is added by the caller, see Close.",
        }
      : {}),
  })),
};

// ignores are two findings you ignore, as Settings lists them.
const ignores = [
  {
    key: "F-3f9a2c71b0d1",
    kind: "change",
    severity: "medium",
    title: "Totals skip the last page of entries",
    path: "ledger/totals.go",
    start_line: 3,
    end_line: 3,
    ignored_at: "2026-11-28T10:20:00Z",
    ignored_severity: "medium",
    reason: "The last page is added by the caller, see Close.",
  },
  {
    key: "F-9c41d07e5a22",
    kind: "change",
    severity: "low",
    title: "Hard-coded password in a <b>fixture</b>",
    path: "testdata/seed.go",
    start_line: 10,
    end_line: 14,
    ignored_at: "2026-11-20T08:05:00Z",
    ignored_severity: "low",
    reason: "Test fixture, never deployed.",
  },
];

// learnings are two learnings of the repository, one of them off.
const learnings = [
  {
    id: "L-1a2b3c4d",
    text: "Totals add the last page in Close, so do not report it missing.",
    paths: ["ledger/totals.go"],
    created_at: "2026-11-28T10:30:00Z",
    enabled: true,
  },
  {
    id: "L-9f8e7d6c",
    text: "Fixtures under testdata are never deployed.",
    paths: null,
    created_at: "2026-11-20T08:10:00Z",
    enabled: false,
  },
];

const scenarios = {
  standard: { home: home(history) },
  ignored: {
    home: {
      ...home([{ ...history[0], review: keyedReview }, ...history.slice(1)]),
      ignores,
    },
    learnings,
  },
  first: { home: home([]) },
  estimated: { home: home(history), estimate },
  "estimate-cap": {
    home: home(history),
    estimate: {
      ...estimate,
      id: undefined,
      code: 2,
      needs_cap_micro_usd: 5_120_000,
      problem:
        "The cost cap of $5.05 does not allow the next run, which may cost up to $0.40. Nothing was sent. Get an estimate with a cap of $5.12 or more.",
    },
  },
  estimating: { home: home(history), estimating: true },
  "codebase-running": {
    home: home(history),
    run: {
      events: codebaseRunning,
      request: {
        kind: "codebase",
        checks: "run",
        path: "internal",
        estimate_id: "e1",
      },
    },
  },
  "codebase-done": { home: home(codebaseHistory(codebaseReview)) },
  "codebase-stopped": { home: home(codebaseHistory(codebaseStopped)) },
  "codebase-folder": {
    home: home(
      codebaseHistory({
        ...codebaseReview,
        codebase: {
          ...codebaseReview.codebase,
          path: "internal/services/billing/ledger",
        },
      }),
    ),
  },
  "codebase-empty": {
    home: home(codebaseHistory({ ...codebaseStopped, findings: [] })),
  },
  unlisted: { home: home(history), missing: true },
  "no-spending": {
    home: home(history, [key({ ...unlimited, spent: "$0.00", percent: 0 })]),
  },
  "no-limit": { home: home(history, [key({ ...unlimited, unreported: 1 })]) },
  near: {
    home: home(history, [
      key({ spent: "$17.02", percent: 85, state: "attention" }),
    ]),
  },
  over: {
    home: home(history, [
      key({ spent: "$20.41", percent: 102, state: "fail" }),
    ]),
  },
  "many-keys": {
    home: home(history, [
      key({ spent: "$20.00", percent: 100, state: "fail", unreported: 2 }),
      key({
        name: "SECOND_KEY_OF_THE_TEAM",
        period: "week",
        spent: "$4.40",
        limit: "$5.00",
        percent: 88,
        state: "attention",
      }),
      key({
        ...unlimited,
        name: "THIRD",
        spent: "$0.07",
      }),
    ]),
  },
  unreadable: {
    home: home(history, [
      {
        label: "DA_YU_PROVIDER_OPENROUTER (openrouter)",
        period: "",
        spent: "",
        percent: 0,
        state: "fail",
        problem: "the usage folder cannot be used: a record is not valid",
        next: "yu usage",
      },
    ]),
  },
  local: { home: home(history, []) },
  "many-reviews": {
    home: home(
      Array.from({ length: 24 }, (_, index) => ({
        ...history[index % 3],
        id: `m${index}`,
      })),
    ),
  },
  clean: {
    home: home([{ ...history[2], recorded_at: history[0].recorded_at }]),
  },
  running: { home: home(history), run: { events: running } },
  done: {
    home: home(history),
    run: { events: finished, result: { code: 1, record_id: "r9", review } },
  },
};

const unset = {
  ...home([], []),
  ready: false,
  change: "main → main · 0 commits",
  rows: [
    rows[0],
    {
      label: "Setup",
      value: "none yet",
      state: "fail",
      next: ["yu init"],
    },
  ],
};

// The discussion of the first finding: a question, then a re-check. The text
// holds markup, which must show as text.
const asked = [
  {
    at: "2026-11-28T09:20:00Z",
    message: "Refunds are always negative. Would math.Round be enough?",
    answer:
      "No. math.Round rounds half away from zero, so -2.5 becomes -3, but the bank's export rounds it to -2.\n\nUse `math.RoundToEven`, which matches the export for both signs. **Plain text only** <img src=x onerror=alert(1)>",
    verdict: "stands",
    cost_micro_usd: 18000,
    cost_known: true,
  },
  {
    at: "2026-11-28T09:24:00Z",
    message:
      "The caller rounds each amount before it gets here:\nledger/api.go does it for every refund.",
    recheck: true,
    answer:
      "ledger/api.go:131 rounds the amount, so no half reaches this function.",
    verdict: "withdrawn",
    cost_micro_usd: 50000,
    cost_known: false,
  },
];
const discussed = [
  {
    ...history[0],
    discussions: [{ finding: "f1", withdrawn: true, turns: asked }],
  },
  ...history.slice(1),
];

function turn(finding, rest) {
  return {
    id: turnId,
    request: {
      record_id: "r1",
      finding,
      message:
        "Padding happens in the API layer, which this change does not touch.",
      recheck: true,
    },
    started_at: at("11:59:48"),
    ...rest,
  };
}
const refused = {
  code: 3,
  problem:
    "an API key of this setup is at its spending limit. Nothing was sent.",
  hint: "yu usage",
  notices: [
    "A turn sends the finding, its code and your message to OpenRouter.",
  ],
};
const unkept = {
  code: 1,
  problem:
    "the checker answered, but the answer could not be saved in the review history (the disk is full), so it is not part of the discussion. Its cost still counts toward spending.",
  turn: {
    at: at("11:59:55"),
    message:
      "Padding happens in the API layer, which this change does not touch.",
    recheck: true,
    answer: "The source does not show the API layer.",
    verdict: "unclear",
    cost_micro_usd: 20000,
    cost_known: true,
  },
};
Object.assign(scenarios, {
  loading: { hangs: true },
  failing: { fails: "the repository cannot be read: the index is locked" },
  lost: { home: home(history), run: { events: running }, drops: true },
  unsaved: {
    home: home([]),
    run: { events: finished, result: { code: 1, review } },
  },
  discussed: { home: home(discussed) },
  answering: { home: home(discussed), turns: [turn("f1", {})] },
  stopping: { home: home(discussed), turns: [turn("f1", { stopping: true })] },
  elsewhere: { home: home(history), turns: [turn("f2", {})] },
  refused: { home: home(history), turns: [turn("f1", { result: refused })] },
  unkept: { home: home(history), turns: [turn("f1", { result: unkept })] },
  unreachable: {
    home: home(history),
    turns: [turn("f1", {})],
    drops: true,
  },
});

// Conversations about the codebase, the newest first.
const questionId = "0011223344556677";
const conversationId = (index) => `q-${index.toString(16).padStart(16, "0")}`;
const describes =
  "Describes commit 4c1d2e9a0b7c; model text, checked only for its citations: a citation shows the lines were sent, not that the statement follows from them.";
function answered(question, time, statements, details = []) {
  return {
    at: at(time),
    commit: "4c1d2e9a0b7c".padEnd(40, "0"),
    question,
    statements,
    run_id: `question-${time}`,
    details: [describes, ...details],
  };
}
const answer = answered(
  "Where is the web token checked?",
  "11:40:00",
  [
    {
      text: "In the server, before any API route is read. A request without the token gets no data and no reason.",
      cites: [
        {
          kind: "file",
          path: "internal/webui/server.go",
          start_line: 5,
          end_line: 8,
        },
        { kind: "module", label: "internal/webui" },
      ],
    },
    {
      text: "The page keeps it in <b>session storage</b> only.",
      cites: [
        {
          kind: "public_api",
          label: "takeToken",
          path: "ui/src/a/folder/with/a/long/name/that/does/not/fit/on/a/phone/api.ts",
          start_line: 3,
          end_line: 3,
        },
      ],
    },
    { text: "It is compared in constant time.", cites: [], uncited: true },
  ],
  [
    "Sent 11 source excerpts (18204 bytes); kept codebase summary: written for 4c1d2e9a0b7c by deepseek/deepseek-v4-flash, 2 files changed since.",
    "Left out to fit: 3 source excerpts, 12 codebase facts.",
    "Dropped from the answer: 1 citation that did not check, 0 statements holding a secret.",
    "Cost: $0.004.",
  ],
);
const unsavedAnswer = answered(
  "Who calls it?",
  "11:58:00",
  [{ text: "Only the request handler does.", cites: [], uncited: true }],
  [
    "Sent 4 source excerpts (3310 bytes); kept codebase summary: none.",
    "Cost: unknown; the provider did not report the usage, so up to $0.02 is counted.",
  ],
);
const talks = [
  { id: conversationId(1), turns: [answer] },
  ...[
    "How are the cost caps of a codebase review held when several runs are on their way at once?",
    "What writes to the usage ledger?",
    "Which modules import internal/review?",
    "Is there a retry after a rate limit?",
    "What does the ignore file remove?",
  ].map((question, index) => ({
    id: conversationId(index + 2),
    turns: [
      answered(question, `10:0${9 - index}:00`, [
        { text: "By one rule.", cites: [], uncited: true },
      ]),
    ],
  })),
];
const question = (rest) => ({
  id: questionId,
  request: { question: "Who calls it?", conversation: conversationId(1) },
  started_at: at("11:59:48"),
  ...rest,
});
Object.assign(scenarios, {
  "ask-kept": { home: home(history), talks },
  "ask-running": { home: home(history), talks, questions: [question({})] },
  "ask-refused": {
    home: home(history),
    talks,
    questions: [
      question({
        result: {
          code: 3,
          problem:
            "an API key of this setup is at its spending limit. Nothing was sent.",
          hint: "yu usage",
        },
      }),
    ],
  },
  "ask-stopped": {
    home: home(history),
    talks,
    questions: [
      question({
        result: {
          code: 1,
          problem:
            "the question was stopped. A request already sent still counts toward spending.",
          requests: 1,
          cost_micro_usd: 12_000,
          cost_known: false,
        },
      }),
    ],
  },
  "ask-unsaved": {
    home: home(history),
    talks,
    questions: [
      question({
        result: {
          code: 1,
          conversation: conversationId(1),
          problem: `the answer was not saved (the disk is full): it is not part of conversation ${conversationId(1)}, and a follow-up will not see it. Its cost still counts toward spending.`,
          turn: unsavedAnswer,
        },
      }),
    ],
  },
});

// The kept codebase summary, and a new one being estimated and written.
const summaryJobId = "0011223344550000";
const summaryUsed = {
  state: "used",
  sentence: "A review of HEAD gets this summary.",
  commit: "4c1d2e9a0b7c".padEnd(40, "0"),
  model: "deepseek/deepseek-v4-flash",
  written_at: at("09:12:00"),
  files_changed_since: 2,
  details: [
    "Model text, not checked by Da Yu beyond its citations. A citation shows the place exists, not that the statement follows from it.",
    "Dropped from the model's answers: 1 statement left with no citation that checks.",
  ],
  sections: [
    {
      title: "Overview",
      statements: [
        {
          text: "Da Yu reviews commits on the user's own machine. The <b>daemon</b> keeps the queue.",
          cites: [
            {
              kind: "file",
              path: "internal/webui/server.go",
              start_line: 5,
              end_line: 8,
            },
            { kind: "module", label: "internal/webui" },
          ],
        },
      ],
    },
    {
      title: "Conventions",
      statements: [
        {
          text: "Every answer of a model is parsed strictly before it is used.",
          cites: [
            {
              kind: "public_api",
              label: "takeToken",
              path: "ui/src/a/folder/with/a/long/name/that/does/not/fit/on/a/phone/api.ts",
              start_line: 3,
              end_line: 3,
            },
          ],
        },
      ],
    },
  ],
  code: 0,
};
const summaryLeftOut = {
  ...summaryUsed,
  state: "left_out",
  reason: "modules_changed",
  sentence:
    "A review of HEAD gets no summary: the modules changed since 4c1d2e9a0b7c.",
  files_changed_since: undefined,
};
const summaryNone = {
  state: "none",
  sentence: "No summary is kept for HEAD or an earlier commit.",
  code: 0,
};
const summaryEstimate = {
  id: "s1",
  commit: head,
  destination: "OpenRouter, zero data retention",
  scope: "One request of 182044 bytes for the whole codebase.",
  cut: "14 signatures, 3 headings",
  cost: {
    requests: 1,
    retries: 1,
    expected_micro_usd: 60_000,
    most_micro_usd: 210_000,
    cap_micro_usd: 90_000,
    stops_at_micro_usd: 80_000,
    cap_binds: true,
  },
  code: 0,
};
Object.assign(scenarios, {
  "summary-used": { home: home(history), summary: summaryUsed },
  "summary-left-out": { home: home(history), summary: summaryLeftOut },
  "summary-writing": {
    home: home(history),
    summary: summaryLeftOut,
    writing: true,
  },
  "summary-failed": {
    home: home(history),
    summary: summaryNone,
    written: {
      code: 1,
      problem:
        "The model's answer kept no statement (7 statements dropped for citations that do not check, 0 for a secret). Stopped after 1 of 1 requests; no summary was kept.",
      requests: 1,
      cost_micro_usd: 60_000,
      cost_known: true,
    },
  },
});

// A scenario with a setup in progress; a page that sends to it gets the setup
// back as it is.
for (const [name, setup] of Object.entries(setups)) {
  scenarios[name] = {
    home: ["choose", "saved"].includes(setup.phase) ? home(history) : unset,
    setup,
  };
}
Object.assign(scenarios, {
  "setup-refused": {
    home: home(history),
    refuses: "a review is running. Open the setup when it has finished",
  },
  // A repository without a setup and no session yet: the page opens one.
  "setup-opens": { home: unset, opens: setups["setup-start"] },
  "setup-first-refused": {
    home: unset,
    refuses: "a setup is already in progress, perhaps in another window",
  },
});

// summary is a review as the home lists it.
function summary({ discussions, review, ...record }) {
  const counted = review.findings.filter((finding) => !finding.ignored);
  const severities = {};
  for (const { severity } of counted) {
    severities[severity] = (severities[severity] ?? 0) + 1;
  }
  return {
    ...record,
    review: { ...review, findings: [] },
    finding_counts: {
      severities,
      blocking: counted.filter((finding) => finding.blocking).length,
      ignored: review.findings.length - counted.length,
    },
  };
}

// searched is the findings of history that have every word of the query.
function searched(records, query) {
  const words = query.toLowerCase().split(/\s+/).filter(Boolean);
  const all = records.flatMap(({ id, recorded_at, review }) =>
    review.findings
      .filter(({ title, path }) =>
        words.every((word) => `${title} ${path}`.toLowerCase().includes(word)),
      )
      .map((finding) => ({
        ...finding,
        record_id: id,
        recorded_at,
        branch: review.branch,
      })),
  );
  return { findings: all.slice(0, 20), total: all.length };
}

const source = Array.from({ length: 12 }, (_, index) =>
  index === 4
    ? "\tf := float64(int64(x)) // a long line that scrolls inside the code box and never widens the page"
    : `\tline ${index + 1} of the file`,
);

function scenarioOf(request) {
  const match = /^Bearer ([0-9a-f]{64})$/.exec(
    request.headers.authorization ?? "",
  );
  if (!match) {
    return undefined;
  }
  const name = Buffer.from(match[1].replace(/(00)+$/, ""), "hex").toString();
  return scenarios[name];
}

function send(response, status, body, type) {
  response.writeHead(status, { ...headers, "Content-Type": type });
  response.end(body);
}

function json(response, status, value) {
  send(response, status, JSON.stringify(value), "application/json");
}

const types = {
  ".html": "text/html; charset=utf-8",
  ".js": "text/javascript; charset=utf-8",
  ".css": "text/css; charset=utf-8",
  ".svg": "image/svg+xml",
};

createServer((request, response) => {
  const url = new URL(request.url ?? "/", "http://127.0.0.1");
  const path = url.pathname;
  if (path === "/healthz") {
    return json(response, 200, { ok: true });
  }
  if (!path.startsWith("/api/")) {
    const name = path === "/" ? "index.html" : path.slice(1);
    if (
      !/^(index\.html|favicon\.svg|assets\/index-[\w-]+\.(js|css))$/.test(name)
    ) {
      return send(response, 404, "", "text/plain");
    }
    try {
      const body = readFileSync(join(dist, name));
      return send(
        response,
        200,
        body,
        types[name.slice(name.lastIndexOf("."))],
      );
    } catch {
      return send(response, 404, "", "text/plain");
    }
  }
  const scenario = scenarioOf(request);
  if (!scenario) {
    return json(response, 401, {
      error: "the session token is missing or wrong",
    });
  }
  if (scenario.hangs) {
    return undefined;
  }
  if (path === "/api/home" && scenario.fails) {
    return json(response, 500, { error: scenario.fails });
  }
  // Only the first read of a run reaches a page that loses the connection.
  if (
    scenario.drops &&
    (path.startsWith("/api/discussions/") ||
      (path.endsWith("/events") && url.searchParams.get("from") !== "0"))
  ) {
    return request.socket.destroy();
  }
  if (path === "/api/home") {
    return json(response, 200, {
      ...scenario.home,
      history: scenario.home.history.map(summary),
    });
  }
  if (path === "/api/history/findings") {
    const query = url.searchParams.get("q") ?? "";
    return json(response, 200, searched(scenario.home.history, query));
  }
  if (path.startsWith("/api/history/") && !scenario.missing) {
    const id = path.slice("/api/history/".length);
    const record = scenario.home.history.find((item) => item.id === id);
    if (record) {
      return json(response, 200, record);
    }
  }
  if (path.startsWith("/api/history/")) {
    return json(response, 404, {
      error: "this review is no longer in the history",
    });
  }
  if (path === "/api/doctor") {
    return json(response, 200, doctor);
  }
  if (path === "/api/source") {
    return json(response, 200, { lines: source });
  }
  if (path === "/api/reviews/current") {
    return json(response, 200, {
      id: scenario.run ? runId : "",
      request: scenario.run?.request,
    });
  }
  if (path === "/api/reviews" && request.method === "POST") {
    return json(response, 409, { error: "a review is already running" });
  }
  const asked = {
    id: estimateId,
    request: { checks: "run" },
    started_at: at("11:59:50"),
  };
  if (path === "/api/codebase/estimates") {
    return request.method === "POST"
      ? json(response, 201, asked)
      : json(response, 200, {
          estimates: scenario.estimating ? [asked] : [],
        });
  }
  if (path === `/api/codebase/estimates/${estimateId}`) {
    if (scenario.estimate) {
      return json(response, 200, { ...asked, result: scenario.estimate });
    }
    // An estimate holds the long poll open until it ends.
    const timer = setTimeout(() => json(response, 200, asked), 20000);
    request.on("close", () => clearTimeout(timer));
    return undefined;
  }
  if (path === "/api/codebase/summary") {
    return json(response, 200, scenario.summary ?? summaryNone);
  }
  const summaryJob = {
    id: summaryJobId,
    request: {},
    started_at: at("11:59:48"),
  };
  if (path === "/api/codebase/summary/estimates") {
    return request.method === "POST"
      ? json(response, 201, summaryJob)
      : json(response, 200, { estimates: [] });
  }
  if (path === `/api/codebase/summary/estimates/${summaryJobId}`) {
    return json(response, 200, { ...summaryJob, result: summaryEstimate });
  }
  if (path === "/api/codebase/summary/writes") {
    return request.method === "POST"
      ? json(response, 201, summaryJob)
      : json(response, 200, { writes: scenario.writing ? [summaryJob] : [] });
  }
  if (path === `/api/codebase/summary/writes/${summaryJobId}`) {
    if (scenario.written) {
      return json(response, 200, { ...summaryJob, result: scenario.written });
    }
    // A write holds the long poll open until it ends.
    const timer = setTimeout(() => json(response, 200, summaryJob), 20000);
    request.on("close", () => clearTimeout(timer));
    return undefined;
  }
  if (path === "/api/setup" && request.method === "POST" && scenario.refuses) {
    return json(response, 409, { error: scenario.refuses });
  }
  if (path === "/api/setup" && scenario.opens) {
    return json(response, 200, {
      setup: request.method === "POST" ? scenario.opens : null,
    });
  }
  if (path === "/api/setup" || path.startsWith("/api/setup/")) {
    return json(response, 200, { setup: scenario.setup ?? null });
  }
  if (path === "/api/learnings") {
    return json(response, 200, { learnings: scenario.learnings ?? [] });
  }
  if (path === "/api/questions" && request.method === "GET") {
    return json(response, 200, { questions: scenario.questions ?? [] });
  }
  if (path === `/api/questions/${questionId}`) {
    // A question holds the long poll open until it ends.
    const timer = setTimeout(
      () => json(response, 200, scenario.questions[0]),
      20000,
    );
    request.on("close", () => clearTimeout(timer));
    return undefined;
  }
  if (path === "/api/conversations") {
    return json(response, 200, {
      conversations: (scenario.talks ?? []).map(({ id, turns }) => ({
        id,
        asked_at: turns[turns.length - 1].at,
        first_question: turns[0].question,
        turns: turns.length,
      })),
    });
  }
  const talk = scenario.talks?.find(
    ({ id }) => path === `/api/conversations/${id}`,
  );
  if (talk) {
    return json(response, 200, talk);
  }
  if (path === "/api/discussions" && request.method === "GET") {
    return json(response, 200, { turns: scenario.turns ?? [] });
  }
  if (path === `/api/discussions/${turnId}`) {
    // A turn holds the long poll open until it ends.
    const timer = setTimeout(
      () => json(response, 200, scenario.turns[0]),
      20000,
    );
    request.on("close", () => clearTimeout(timer));
    return undefined;
  }
  if (path === `/api/reviews/${runId}/events` && scenario.run) {
    const { events, result } = scenario.run;
    if (url.searchParams.get("from") === "0") {
      return json(response, 200, {
        events,
        next: events.length,
        done: result !== undefined,
        result,
      });
    }
    // A running review holds the long poll open, as yu ui does.
    const timer = setTimeout(
      () =>
        json(response, 200, { events: [], next: events.length, done: false }),
      20000,
    );
    request.on("close", () => clearTimeout(timer));
    return undefined;
  }
  return json(response, 404, { error: "no such request" });
}).listen(port, "127.0.0.1");
