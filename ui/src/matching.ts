import { recordedWhen, recordVerdict, verdictLine } from "./format";
import type { HistoryRecord } from "./types";

// shownMatches bounds how many results of one kind are listed.
export const shownMatches = 20;

// recentReviews is how many reviews show before anything is typed.
export const recentReviews = 5;

// longDate is made once: making a date formatter costs far more than using
// one, and the first one made loads the locale data.
const longDate = new Intl.DateTimeFormat("en-US", { dateStyle: "long" });

function longDateOf(at: string): string {
  const when = new Date(at);
  return Number.isNaN(when.getTime()) ? "" : longDate.format(when);
}

// matches reports whether text has every word of the query.
export function matches(text: string, query: string): boolean {
  const all = text.toLowerCase();
  return query
    .toLowerCase()
    .split(/\s+/)
    .every((word) => all.includes(word));
}

// findReviews finds reviews by branch, commit, folder, time and verdict.
export function findReviews(
  history: HistoryRecord[],
  query: string,
): HistoryRecord[] {
  return history.filter((record) => {
    const { recorded_at: at, review } = record;
    return matches(
      [
        review.branch ?? "",
        review.review_kind === "codebase" ? "codebase" : "",
        review.codebase?.path ?? "",
        review.base,
        review.head,
        recordedWhen(at),
        longDateOf(at),
        verdictLine(recordVerdict(record)),
      ].join(" "),
      query,
    );
  });
}
