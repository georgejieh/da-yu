import { describe, expect, it } from "vitest";
import {
  checksSummary,
  checkText,
  cost,
  countFindings,
  duration,
  homeHeading,
  recordedWhen,
  recordVerdict,
  reviewedCommits,
  severityName,
  verdict,
  verdictLine,
} from "./format";
import type { CustomCheck, HistoryRecord, Home, Review } from "./types";

function review(overrides: Partial<Review>): Review {
  return {
    status: "findings",
    ci: "blocked",
    finished: true,
    base: "",
    head: "",
    findings: [],
    cost_micro_usd: 0,
    cost_known: false,
    ...overrides,
  };
}

describe("verdict", () => {
  const finding = (severity: string, blocking: boolean) =>
    ({ severity, blocking }) as unknown as Review["findings"][number];
  it("words each result", () => {
    const two = [finding("high", true), finding("low", false)];
    expect(verdict(review({ findings: two }))).toEqual({
      word: "Blocked",
      detail: "1 confirmed problem",
      tone: "high",
    });
    expect(
      verdict(review({ ci: "pass", findings: [finding("low", false)] })),
    ).toEqual({ word: "Advisory", detail: "1 low problem", tone: "medium" });
    expect(verdict(review({ ci: "pass", findings: two })).detail).toBe(
      "2 problems",
    );
    expect(
      verdict(
        review({
          status: "no_candidates",
          regressions: [
            { check: "go", test: "a" },
            { check: "go", test: "b" },
          ],
        }),
      ),
    ).toEqual({ word: "Blocked", detail: "2 test regressions", tone: "high" });
    expect(verdict(review({ status: "no_candidates" })).word).toBe(
      "Nothing confirmed",
    );
    expect(verdict(review({ status: "refused_spending_limit" })).word).toBe(
      "Refused spending limit",
    );
  });

  it("does not count ignored findings, and reads counts like findings", () => {
    const ignored = { ...finding("high", true), ignored: true };
    const words = (
      findings: Review["findings"],
      rest: Partial<Review> = {},
    ) => {
      const full = review({ findings, ...rest });
      const line = verdictLine(verdict(full));
      const record: HistoryRecord = {
        id: "r1",
        recorded_at: "",
        review: { ...full, findings: [] },
        finding_counts: countFindings(findings),
      };
      expect(verdictLine(recordVerdict(record))).toBe(line);
      return line;
    };
    expect(words([ignored, finding("low", false)])).toBe(
      "Advisory: 1 low problem",
    );
    expect(words([ignored])).toBe("Advisory: 1 ignored finding");
    expect(words([ignored, finding("high", true)])).toBe(
      "Blocked: 1 confirmed problem",
    );
    expect(words([finding("hint", false), finding("hint", false)])).toBe(
      "Advisory: 2 hints",
    );
    const incomplete: Partial<Review> = {
      review_kind: "codebase",
      finished: false,
      codebase: {
        path: ".",
        units: 57,
        units_finished: 21,
        files: 1,
        planned_files: 2,
      },
    };
    expect(words([], { ...incomplete, status: "no_candidates" })).toBe(
      "Incomplete: 21 of 57 units",
    );
    expect(words([finding("high", true)], incomplete)).toBe(
      "Incomplete: 21 of 57 units, 1 high problem",
    );
  });

  it("never words an unfinished review without findings as clean", () => {
    const incomplete = { word: "Incomplete", detail: "", tone: "medium" };
    const codebase = {
      path: ".",
      units: 57,
      units_finished: 57,
      files: 431,
      planned_files: 431,
    };
    for (const rest of [
      { status: "no_candidates", finished: false },
      { status: "incomplete", finished: false },
      { status: "incomplete" },
      { status: "incomplete", review_kind: "codebase", codebase },
    ] as Partial<Review>[]) {
      expect(verdict(review({ ci: "inconclusive", ...rest }))).toEqual(
        incomplete,
      );
    }
    expect(verdict(review({ status: "canceled", finished: false })).word).toBe(
      "Canceled",
    );
  });

  it("words a result whose only problem is a custom check", () => {
    const check = (
      status: CustomCheck["status"],
      blocking: boolean,
    ): CustomCheck => ({ name: "rollback", mode: "error", status, blocking });
    expect(
      verdict(
        review({
          status: "no_candidates",
          checks: [check("failed", true), check("could_not_evaluate", true)],
        }),
      ),
    ).toEqual({ word: "Blocked", detail: "1 failed check", tone: "high" });
    expect(
      verdict(
        review({
          status: "no_candidates",
          ci: "inconclusive",
          checks: [check("passed", false), check("could_not_evaluate", true)],
        }),
      ),
    ).toEqual({
      word: "No model finding",
      detail: "a custom check could not be evaluated",
      tone: "medium",
    });
    expect(
      verdict(
        review({
          status: "no_candidates",
          ci: "inconclusive",
          checks: [check("could_not_evaluate", false)],
        }),
      ),
    ).toEqual({ word: "Nothing confirmed", detail: "", tone: "ok" });
    expect(
      verdict(
        review({
          status: "no_candidates",
          ci: "passed",
          checks: [check("failed", false)],
        }),
      ),
    ).toEqual({
      word: "No model finding",
      detail: "1 failed check",
      tone: "medium",
    });
  });

  it("names the failing repository checks of a codebase review", () => {
    const checked = (failing?: number) =>
      verdict(
        review({
          status: "no_candidates",
          ci: "passed",
          review_kind: "codebase",
          codebase: {
            path: ".",
            units: 1,
            units_finished: 1,
            files: 1,
            planned_files: 1,
            repository_checks: { summary: "ran 1 of 1 checks", failing },
          },
        }),
      );
    expect(checked(2)).toEqual({
      word: "No model finding",
      detail: "2 repository check failures",
      tone: "medium",
    });
    expect(checked()).toEqual({
      word: "Nothing confirmed",
      detail: "",
      tone: "ok",
    });
  });

  it("names severities once, without the advisory marker", () => {
    expect(severityName("critical")).toBe("Critical");
    expect(severityName("high")).toBe("High");
    expect(severityName("hint")).toBe("Hint");
  });
});

describe("checks", () => {
  const checks: CustomCheck[] = [
    { name: "naming", mode: "warning", status: "passed" },
    {
      name: "rollback",
      mode: "error",
      status: "failed",
      reason: "No down step.",
      evidence: ["db/1.sql:1-2", "db/0001.sql:3-4 (removed)"],
      blocking: true,
    },
    { name: "docs", mode: "warning", status: "not_applicable" },
    {
      name: "changelog",
      mode: "error",
      status: "could_not_evaluate",
      reason: "the checker did not answer this check",
      blocking: true,
    },
  ];

  it("counts checks by status in a fixed order", () => {
    expect(checksSummary(checks)).toBe(
      "1 passed, 1 failed, 1 could not evaluate, 1 not applicable",
    );
    expect(checksSummary([])).toBe("");
  });

  it("words one check with what blocks and what it cites", () => {
    expect(checks.map(checkText)).toEqual([
      "naming (warning): passed",
      "rollback (error): failed, blocks CI; No down step. (db/1.sql:1-2, db/0001.sql:3-4 (removed))",
      "docs (warning): not applicable",
      "changelog (error): could not evaluate, blocks CI; the checker did not answer this check",
    ]);
  });
});

describe("cost", () => {
  it("shows a known cost in dollars", () => {
    expect(cost(review({ cost_known: true, cost_micro_usd: 3_940_000 }))).toBe(
      "$3.94",
    );
    expect(cost(review({ cost_known: false, cost_micro_usd: 3_940_000 }))).toBe(
      "",
    );
  });
});

describe("reviewedCommits", () => {
  it("names the two commits, or the head of a codebase review", () => {
    expect(
      reviewedCommits(review({ base: "1111111aaaa", head: "2222222bbbb" })),
    ).toBe("1111111 → 2222222");
    expect(
      reviewedCommits(review({ head: "2222222bbbb", review_kind: "codebase" })),
    ).toBe("Codebase at 2222222");
    const scope = { units: 1, units_finished: 1, files: 1, planned_files: 1 };
    const covered = (path: string) =>
      reviewedCommits(
        review({
          head: "2222222bbbb",
          review_kind: "codebase",
          codebase: { ...scope, path },
        }),
      );
    expect(covered(".")).toBe("Codebase at 2222222");
    expect(covered("services/billing")).toBe(
      "Codebase at 2222222 · services/billing",
    );
  });
});

describe("time", () => {
  it("words durations and dates", () => {
    expect(duration(42)).toBe("42s");
    expect(duration(108)).toBe("1m 48s");
    const now = new Date(2026, 10, 28, 12, 0);
    expect(recordedWhen(new Date(2026, 10, 28, 9, 12).toISOString(), now)).toBe(
      "Today 09:12",
    );
    expect(recordedWhen(new Date(2026, 10, 27, 9, 12).toISOString(), now)).toBe(
      "Yesterday 09:12",
    );
    expect(recordedWhen(new Date(2026, 10, 25, 9, 12).toISOString(), now)).toBe(
      "Nov 25 09:12",
    );
  });
});

describe("homeHeading", () => {
  const heading = (change: string, ready = true) =>
    homeHeading({ title: "~/src/ledger", ready, change } as Home);
  it("names the change when there is one to review", () => {
    expect(heading("fix/rounding → main · 3 commits · 4 files")).toEqual([
      "fix/rounding → main",
      "3 commits · 4 files",
    ]);
    expect(heading("")).toEqual(["No change found", ""]);
  });
  it("names the repository and branch when there is nothing to review", () => {
    expect(heading("main → main · 0 commits")).toEqual(["ledger · main", ""]);
    expect(heading("main → main · 0 commits", false)).toEqual([
      "ledger · main",
      "",
    ]);
  });
  it("names the repository and branch without a setup", () => {
    expect(heading("fix/rounding → main · 1 commit", false)).toEqual([
      "ledger · fix/rounding",
      "1 commit",
    ]);
    expect(heading("", false)).toEqual(["ledger", ""]);
  });
  it("names only the repository without a branch checked out", () => {
    const detached = "HEAD (merge base with main)";
    expect(heading(`${detached} · 0 commits`, false)).toEqual(["ledger", ""]);
    expect(heading(`${detached} · 2 commits`)).toEqual(["ledger", "2 commits"]);
  });
});
