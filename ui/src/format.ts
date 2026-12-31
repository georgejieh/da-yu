import type {
  CustomCheck,
  Finding,
  FindingCounts,
  HistoryRecord,
  Home,
  Review,
  Row,
  Section,
  Spent,
} from "./types";

// problemCount counts the doctor rows that fail.
export function problemCount(sections: Section[]): number {
  return sections.reduce(
    (count, section) =>
      count + section.rows.filter((row) => row.state === "fail").length,
    0,
  );
}

export type Tone = "high" | "medium" | "ok" | "muted";

export interface Verdict {
  word: string;
  detail: string;
  tone: Tone;
}

// severityName is the one name of a severity, in the list, the detail and
// the filters.
export function severityName(severity: Finding["severity"]): string {
  return severity.charAt(0).toUpperCase() + severity.slice(1);
}

// countFindings counts the findings of a review as the history does.
export function countFindings(findings: Finding[]): FindingCounts {
  const counts: FindingCounts = { severities: {}, blocking: 0, ignored: 0 };
  for (const finding of findings) {
    if (finding.ignored) {
      counts.ignored++;
      continue;
    }
    counts.severities[finding.severity] =
      (counts.severities[finding.severity] ?? 0) + 1;
    if (finding.blocking) {
      counts.blocking++;
    }
  }
  return counts;
}

// reported is how many findings counts holds that you did not ignore.
export function reported(counts: FindingCounts): number {
  return Object.values(counts.severities).reduce((sum, some) => sum + some, 0);
}

function problems(counts: FindingCounts): string {
  const total = reported(counts);
  const found = Object.entries(counts.severities).filter(([, some]) => some);
  if (total === 0) {
    return plural(counts.ignored, "ignored finding", "ignored findings");
  }
  if (found.length > 1) {
    return plural(total, "problem", "problems");
  }
  const severity = found[0]![0];
  return severity === "hint"
    ? plural(total, "hint", "hints")
    : plural(total, `${severity} problem`, `${severity} problems`);
}

// incomplete reports a review whose result is no clean one, though it may
// list no finding: one that did not reach its end, or one that left something
// undecided.
export function incomplete(review: Review): boolean {
  return !review.finished || review.status === "incomplete";
}

// verdict words a review's result: a word such as Blocked and the counts
// behind it. A finding you ignored never blocks. counts stands in for the
// findings of a review listed without them.
export function verdict(
  review: Review,
  counts = countFindings(review.findings),
): Verdict {
  const { blocking } = counts;
  if (review.review_kind === "codebase" && incomplete(review)) {
    const scope = review.codebase;
    const parts =
      scope && !review.finished
        ? [`${scope.units_finished} of ${plural(scope.units, "unit", "units")}`]
        : [];
    if (reported(counts) > 0) {
      parts.push(problems(counts));
    }
    return {
      word: "Incomplete",
      detail: parts.join(", "),
      tone: review.ci === "blocked" && blocking > 0 ? "high" : "medium",
    };
  }
  const regressions = review.regressions?.length ?? 0;
  const regressionText = plural(
    regressions,
    "test regression",
    "test regressions",
  );
  const failedChecks = (review.checks ?? []).filter(
    (check) => check.blocking && check.status === "failed",
  ).length;
  const unevaluatedCheck = (review.checks ?? []).some(
    (check) => check.blocking && check.status === "could_not_evaluate",
  );
  const flagged =
    review.status === "findings" ||
    (review.status === "no_candidates" &&
      (regressions > 0 || failedChecks > 0));
  if (
    flagged &&
    review.ci === "blocked" &&
    blocking + regressions + failedChecks > 0
  ) {
    let detail = regressionText;
    if (blocking > 0) {
      detail = plural(blocking, "confirmed problem", "confirmed problems");
    } else if (regressions === 0 && failedChecks > 0) {
      detail = plural(failedChecks, "failed check", "failed checks");
    }
    return { word: "Blocked", detail, tone: "high" };
  }
  if (review.status === "findings") {
    return {
      word: "Advisory",
      detail: problems(counts),
      tone: "medium",
    };
  }
  if (review.status === "no_candidates" && regressions > 0) {
    return { word: "Regressions", detail: regressionText, tone: "high" };
  }
  if (review.status === "no_candidates" && unevaluatedCheck) {
    return {
      word: "No model finding",
      detail: "a custom check could not be evaluated",
      tone: "medium",
    };
  }
  if (
    review.status === "incomplete" ||
    (review.status === "no_candidates" && incomplete(review))
  ) {
    return { word: "Incomplete", detail: "", tone: "medium" };
  }
  if (review.status === "no_candidates") {
    const failed = failures(review);
    if (failed !== "") {
      return { word: "No model finding", detail: failed, tone: "medium" };
    }
    return { word: "Nothing confirmed", detail: "", tone: "ok" };
  }
  const words = review.status.replaceAll("_", " ");
  return {
    word: words.charAt(0).toUpperCase() + words.slice(1),
    detail: "",
    tone: "muted",
  };
}

// recordVerdict is the verdict of a review of the history.
export function recordVerdict(record: HistoryRecord): Verdict {
  return verdict(record.review, record.finding_counts);
}

export function verdictLine(result: Verdict): string {
  return result.detail === ""
    ? result.word
    : `${result.word}: ${result.detail}`;
}

// failures counts the test regressions, the checks that did not pass and what
// failed in the repository's checks of a codebase review, such as "1 test
// regression and 1 failed check", or is empty.
export function failures({
  regressions = [],
  checks = [],
  codebase,
}: Review): string {
  const failed = checks.filter(({ status }) => status === "failed").length;
  const unanswered = checks.filter(
    ({ status, blocking }) => blocking && status !== "failed",
  ).length;
  return [
    [regressions.length, "test regression", "test regressions"] as const,
    [failed, "failed check", "failed checks"] as const,
    [
      unanswered,
      "blocking check without an answer",
      "blocking checks without an answer",
    ] as const,
    [
      codebase?.repository_checks?.failing ?? 0,
      "repository check failure",
      "repository check failures",
    ] as const,
  ]
    .filter(([count]) => count > 0)
    .map(([count, one, many]) => plural(count, one, many))
    .join(" and ");
}

// splitChange turns "fix/rounding → main · 3 commits · ..." into the branch
// and the rest.
export function splitChange(change: string): [string, string] {
  const [first = "", ...rest] = change.split(" · ");
  return [first, rest.join(" · ")];
}

// homeHeading is the home screen's heading and the line below it. With a
// change to review that is the branch and its base; with no setup, nothing to
// review or no branch checked out it is the repository and its branch.
export function homeHeading(home: Home): [string, string] {
  if (home.ready && !home.change) {
    return ["No change found", ""];
  }
  const [range, detail] = splitChange(home.change ?? "");
  const [branch = "", base] = range.split(" → ");
  const empty = /^0 commits\b/.test(detail);
  if (home.ready && base !== undefined && !empty) {
    return [range, detail];
  }
  const repository = home.title.split(/[\\/]/).pop() ?? "";
  const names = [repository, base === undefined ? "" : branch];
  return [names.filter((name) => name !== "").join(" · "), empty ? "" : detail];
}

// setupCommand sets a repository up.
export const setupCommand = "yu init";

// withoutSetup is rows without the setup command, for a screen that already
// shows it.
export function withoutSetup(rows: Row[]): Row[] {
  return rows.map((row) => ({
    ...row,
    next: row.next?.filter((command) => command !== setupCommand),
  }));
}

// modifierName is the name of the key that goes with shortcuts: Cmd on a
// Mac, Ctrl elsewhere.
export function modifierName(): string {
  const platform =
    (navigator as Navigator & { userAgentData?: { platform?: string } })
      .userAgentData?.platform ??
    navigator.platform ??
    "";
  return /mac|iphone|ipad/i.test(platform) ? "Cmd" : "Ctrl";
}

// cost is what a review cost, or empty when that is not known. Of a codebase
// review it is then the upper bound.
export function cost(review: Review): string {
  if (!review.cost_known) {
    return review.review_kind === "codebase"
      ? `Up to ${usd(review.cost_micro_usd)}`
      : "";
  }
  return `$${(review.cost_micro_usd / 1e6).toFixed(2)}`;
}

// usd writes an amount with two decimals, rounded up to the cent.
export function usd(microUSD: number): string {
  return `$${(Math.ceil(microUSD / 10_000) / 100).toFixed(2)}`;
}

// parseUSD reads an amount such as 10, 10.5 or $0.25 into micro-USD, or
// returns undefined for anything else.
export function parseUSD(text: string): number | undefined {
  const match = /^\$?(\d{1,7})(?:\.(\d{1,2}))?$/.exec(text.trim());
  if (!match) {
    return undefined;
  }
  return Number(match[1]! + (match[2] ?? "").padEnd(2, "0")) * 10_000;
}

// sentence starts text with a capital letter.
export function sentence(text: string): string {
  return text.charAt(0).toUpperCase() + text.slice(1);
}

// sentText says how many requests were sent and what they cost.
export function sentText(spent: Spent): string {
  const were = spent.requests === 1 ? "was" : "were";
  const atMost = spent.cost_known ? "" : "at most ";
  return `${plural(spent.requests, "request", "requests")} ${were} sent and cost ${atMost}${usd(spent.cost_micro_usd)}.`;
}

export function shortCommit(commit: string): string {
  return commit.length > 7 ? commit.slice(0, 7) : commit;
}

// reviewedCommits names what a review compared: base → head, or the head
// of a codebase review and its folder, unless it covered the whole repository.
export function reviewedCommits(review: Review): string {
  if (review.review_kind === "codebase") {
    const folder = review.codebase?.path ?? ".";
    const at = `Codebase at ${shortCommit(review.head)}`;
    return folder === "." || folder === "" ? at : `${at} · ${folder}`;
  }
  return `${shortCommit(review.base)} → ${shortCommit(review.head)}`;
}

const months = [
  "Jan",
  "Feb",
  "Mar",
  "Apr",
  "May",
  "Jun",
  "Jul",
  "Aug",
  "Sep",
  "Oct",
  "Nov",
  "Dec",
];

function two(value: number): string {
  return String(value).padStart(2, "0");
}

// recordedWhen is "Today 09:12", "Yesterday 17:40" or "Nov 25 17:40".
export function recordedWhen(at: string, now = new Date()): string {
  const when = new Date(at);
  if (Number.isNaN(when.getTime())) {
    return "";
  }
  const time = `${two(when.getHours())}:${two(when.getMinutes())}`;
  const day = (date: Date) =>
    new Date(date.getFullYear(), date.getMonth(), date.getDate()).getTime();
  const days = Math.round((day(now) - day(when)) / 86_400_000);
  if (days === 0) {
    return `Today ${time}`;
  }
  if (days === 1) {
    return `Yesterday ${time}`;
  }
  const date = `${months[when.getMonth()]} ${when.getDate()}`;
  if (when.getFullYear() !== now.getFullYear()) {
    return `${date}, ${when.getFullYear()}`;
  }
  return `${date} ${time}`;
}

// duration is "42s", "1m 48s" or "1h 2m".
export function duration(seconds: number): string {
  if (seconds < 1) {
    return "<1s";
  }
  const whole = Math.round(seconds);
  const hours = Math.floor(whole / 3600);
  const minutes = Math.floor((whole % 3600) / 60);
  const rest = whole % 60;
  if (hours > 0) {
    return `${hours}h ${minutes}m`;
  }
  if (minutes > 0) {
    return `${minutes}m ${rest}s`;
  }
  return `${rest}s`;
}

type Place = Pick<Finding, "path" | "start_line" | "end_line">;

export function lastLine(finding: Place): number {
  return Math.max(finding.end_line, finding.start_line);
}

export function location(finding: Place): string {
  let where = `${finding.path}:${finding.start_line}`;
  if (lastLine(finding) > finding.start_line) {
    where += `-${lastLine(finding)}`;
  }
  return where;
}

export function origin(finding: Finding): string {
  if (finding.pre_existing) {
    return "already there before this change";
  }
  if (finding.unproven_origin) {
    return "on unchanged lines the change may affect";
  }
  return "introduced by this change";
}

export function joinNames(names: string[]): string {
  if (names.length <= 1) {
    return names.join("");
  }
  return `${names.slice(0, -1).join(", ")} and ${names[names.length - 1]}`;
}

// proofBase is what a model-written test did on the base commit; on head it
// fails.
export function proofBase(status: string): string {
  return status === "fails_on_head" ? "Does not build" : "Passes";
}

// commitOf is the commit a finding's lines belong to.
export function commitOf(review: Review, finding: Finding): string {
  return finding.side === "base" ? review.base : review.head;
}

export function plural(count: number, one: string, many: string): string {
  return `${count} ${count === 1 ? one : many}`;
}

const checkStatuses: CustomCheck["status"][] = [
  "passed",
  "failed",
  "inconclusive",
  "could_not_evaluate",
  "not_applicable",
];

// checksSummary counts custom checks by status, such as "3 passed, 1 failed".
export function checksSummary(checks: CustomCheck[]): string {
  const parts: string[] = [];
  for (const status of checkStatuses) {
    const count = checks.filter((check) => check.status === status).length;
    if (count > 0) {
      parts.push(`${count} ${status.replaceAll("_", " ")}`);
    }
  }
  return parts.join(", ");
}

// checkText words one custom check: name, mode, status, whether it blocks
// CI, the reason and the lines it cites.
export function checkText(check: CustomCheck): string {
  const status = check.status.replaceAll("_", " ");
  let text = `${check.name} (${check.mode}): ${status}`;
  if (check.blocking) {
    text += ", blocks CI";
  }
  if (check.reason) {
    text += `; ${check.reason}`;
  }
  if (check.evidence && check.evidence.length > 0) {
    text += ` (${check.evidence.join(", ")})`;
  }
  return text;
}

// checkTone is the tone class of a custom check's line.
export function checkTone(check: CustomCheck): string {
  if (check.blocking) {
    return "tone-high";
  }
  return check.status === "passed" ? "muted" : "tone-medium";
}

// fileGlob is the glob that matches path alone: each character a glob gives a
// meaning to goes in brackets.
export function fileGlob(path: string): string {
  return path.replace(/[*?[]/g, (character) => `[${character}]`);
}

// learningScope names the files a learning applies to.
export function learningScope(paths: string[] | null): string {
  return paths && paths.length > 0 ? paths.join(", ") : "the whole repository";
}
