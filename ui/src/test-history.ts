import { countFindings, location } from "./format";
import { matches } from "./matching";
import type { FindingSearch, HistoryRecord } from "./types";

// summary is record as the home lists it.
export function summary(record: HistoryRecord): HistoryRecord {
  const { discussions: _, review, ...rest } = record;
  return {
    ...rest,
    review: { ...review, findings: [] },
    finding_counts: countFindings(review.findings),
  };
}

// found answers a search of the findings of history as yu ui does.
export function found(history: HistoryRecord[], query: string): FindingSearch {
  const all = history.flatMap((record) =>
    record.review.findings
      .filter((finding) =>
        matches(`${finding.title} ${location(finding)}`, query),
      )
      .map(({ identity, severity, blocking, title, ...finding }) => ({
        record_id: record.id,
        recorded_at: record.recorded_at,
        branch: record.review.branch,
        identity,
        severity,
        blocking,
        title,
        path: finding.path,
        start_line: finding.start_line,
        end_line: finding.end_line,
      })),
  );
  return { findings: all.slice(0, 20), total: all.length };
}
