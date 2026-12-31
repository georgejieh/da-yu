import { plural, shortCommit, usd } from "./format";
import { Commands } from "./parts";
import type { CodebaseScope, Finding, Review } from "./types";

// Module is the findings of one module. The findings of a group state one
// defect at several places, the best-ranked first.
export interface Module {
  name: string;
  groups: Finding[][];
}

// modulesOf puts ranked findings under their modules, in the order of each
// module's best finding.
export function modulesOf(findings: Finding[]): Module[] {
  const modules: Module[] = [];
  const groups = new Map<number, Finding[]>();
  for (const finding of findings) {
    const known = finding.group ? groups.get(finding.group) : undefined;
    if (known) {
      known.push(finding);
      continue;
    }
    const group = [finding];
    if (finding.group) {
      groups.set(finding.group, group);
    }
    const name = finding.module ?? "";
    let module = modules.find((item) => item.name === name);
    if (!module) {
      module = { name, groups: [] };
      modules.push(module);
    }
    module.groups.push(group);
  }
  return modules;
}

export function moduleName(name: string): string {
  return name === "." ? "Top folder" : name;
}

const stopWords: Record<string, string> = {
  cost_cap: "the review stopped at the cost cap",
  spending_limit: "the review stopped at a spending limit",
  canceled: "the review was stopped",
  repeating_failure: "the review stopped after a failure that would repeat",
  spend_not_recorded: "the spending could not be recorded",
  session_not_closed: "a run did not close",
};

// Incomplete says how much of the codebase an incomplete review covered, why
// it stopped and how to go on with it.
export function Incomplete({
  review,
  scope,
  onContinue,
}: {
  review: Review;
  scope: CodebaseScope;
  onContinue: () => void;
}) {
  if (review.finished) {
    return (
      <section
        className="callout tone-box-medium"
        aria-label="Incomplete review"
        data-align="findings"
      >
        <p>
          At least one run left something undecided, so this is not a clean
          result.
        </p>
      </section>
    );
  }
  return (
    <section
      className="callout tone-box-medium"
      aria-label="Incomplete review"
      data-align="findings"
    >
      <p className="callout-title">Not every unit was reviewed to the end.</p>
      <p>
        {scope.units_finished} of {plural(scope.units, "unit", "units")} and{" "}
        {scope.files} of {plural(scope.planned_files, "file", "files")} were.
        The findings come only from the runs that finished.
      </p>
      {review.failure && <p>{review.failure}</p>}
      {review.failure_hint && <Commands text={review.failure_hint} />}
      {scope.stop && (
        <>
          <div>
            <button type="button" className="button" onClick={onContinue}>
              Estimate the rest
            </button>
          </div>
          <p className="caption">
            This review goes on only while HEAD is {shortCommit(review.head)}{" "}
            and the setup is the same. Otherwise the estimate is for a new one.
          </p>
        </>
      )}
    </section>
  );
}

// RepositoryChecksNote is what the repository's checks found.
export function RepositoryChecksNote({ scope }: { scope: CodebaseScope }) {
  const checks = scope.repository_checks;
  if (!checks) {
    return null;
  }
  return (
    <section className="list-section" aria-labelledby="repository-checks-title">
      <h2
        id="repository-checks-title"
        className="label muted"
        data-align="findings"
      >
        Repository checks
      </h2>
      <p className="caption">{checks.summary}</p>
      {(checks.entries ?? []).length > 0 && (
        <ul>
          {checks.entries?.map((entry, index) => (
            <li key={index} className="caption">
              {entry}
            </li>
          ))}
        </ul>
      )}
      {(checks.entries_not_kept ?? 0) > 0 && (
        <p className="caption muted">
          {plural(
            checks.entries_not_kept ?? 0,
            "more entry was",
            "more entries were",
          )}{" "}
          not kept.
        </p>
      )}
    </section>
  );
}

// CoverageNotes lists what the review left out, reused and spent.
export function CoverageNotes({
  review,
  scope,
}: {
  review: Review;
  scope: CodebaseScope;
}) {
  const units = scope.units_left_out ?? 0;
  const reused = scope.runs_reused ?? 0;
  const dropped = scope.findings_not_kept ?? 0;
  const spent = `${review.cost_known ? "" : "Up to "}${usd(review.cost_micro_usd)}`;
  const rows: [string, string][] = [
    [
      "Units left out",
      units > 0
        ? `${units}: ${stopWords[scope.stop ?? ""] ?? "the review stopped"}`
        : "",
    ],
    ["Files left out", scope.left_out ?? ""],
    [
      "Findings not kept",
      dropped > 0
        ? `${plural(dropped, "lower-ranked finding", "lower-ranked findings")} did not fit in the review history`
        : "",
    ],
    [
      "Reused",
      reused > 0
        ? `${plural(reused, "run", "runs")} sent nothing, because a stored result of the same request was used`
        : "",
    ],
    [
      "Spent",
      scope.cap_micro_usd === undefined
        ? spent
        : `${spent} of the ${usd(scope.cap_micro_usd)} cost cap`,
    ],
  ];
  return (
    <section className="list-section" aria-labelledby="coverage-title">
      <h2 id="coverage-title" className="label muted" data-align="findings">
        Coverage and cost
      </h2>
      <dl className="coverage">
        {rows
          .filter(([, value]) => value !== "")
          .map(([label, value]) => (
            <div key={label}>
              <dt className="caption muted">{label}</dt>
              <dd className="caption">{value}</dd>
            </div>
          ))}
      </dl>
    </section>
  );
}
