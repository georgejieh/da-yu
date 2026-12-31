import type { ReactNode } from "react";
import { sameSettings, type Estimates } from "./estimate";
import { joinNames, plural, sentence, shortCommit, usd } from "./format";
import { Commands } from "./parts";
import type {
  CodebaseEstimate as Figures,
  Estimate,
  EstimateRequest,
  WorkCost,
} from "./types";

// mostText is the most the work can cost, or that it is not known.
export function mostText(cost: WorkCost): string {
  if (cost.free) {
    return "Nothing: these models cost nothing per request";
  }
  if (cost.price_unknown) {
    return `Unknown: the price of ${cost.price_unknown} of ${plural(cost.requests, "request", "requests")} is not known. The others cost at most ${usd(cost.most_micro_usd)}.`;
  }
  return cost.cap_binds
    ? `${usd(cost.most_micro_usd)} without the cost cap`
    : usd(cost.most_micro_usd);
}

// CapWords say what the cost cap does to the work: binds when it can stop it
// early, and next the work that no longer starts.
interface CapWords {
  binds: string;
  next: string;
}

const reviewCap: CapWords = {
  binds:
    "The review stops before its spending could pass this, even if units are left.",
  next: "run",
};

export function capText(cost: WorkCost, words: CapWords): string {
  if (cost.cap_micro_usd === undefined) {
    return "None";
  }
  const parts: string[] = [];
  if (cost.cap_binds) {
    parts.push(words.binds);
  }
  if (cost.price_unknown) {
    parts.push(
      "A request of unknown price counts at the setup's limit for one request.",
    );
  }
  if (cost.stops_at_micro_usd !== undefined) {
    parts.push(
      `No new ${words.next} starts once more than ${usd(cost.stops_at_micro_usd)} is spent.`,
    );
  }
  const cap = usd(cost.cap_micro_usd);
  return parts.length === 0 ? cap : `${cap}. ${parts.join(" ")}`;
}

// costRows are the labels and values of a cost.
export function costRows(cost: WorkCost, words: CapWords): [string, string][] {
  const rows: [string, string][] = [
    [
      "Requests",
      String(cost.requests) +
        (cost.retries > 0
          ? `, and up to ${plural(cost.retries, "retry", "retries")}`
          : ""),
    ],
  ];
  if (!cost.free) {
    rows.push([
      cost.price_unknown ? "Expected, known prices" : "Expected",
      usd(cost.expected_micro_usd),
    ]);
  }
  rows.push(["At most", mostText(cost)], ["Cost cap", capText(cost, words)]);
  return rows;
}

// figureRows are the labels and values of an estimate.
function figureRows(figures: Figures): [string, string][] {
  const { cost } = figures;
  const whole = !figures.path || figures.path === ".";
  const rows: [string, string][] = [
    [
      "Reviews",
      `${whole ? "The whole repository" : figures.path} at ${shortCommit(figures.head ?? "")}`,
    ],
    [
      "Size",
      `${plural(figures.files, "file", "files")} in ${plural(figures.units, "unit", "units")}`,
    ],
    ["Reviewers", joinNames(figures.reviewers ?? [])],
    ["Sends source to", figures.destination ?? ""],
    ...costRows(cost, reviewCap),
  ];
  if (figures.checks) {
    rows.push(["Repository checks", "Run first"]);
  }
  if (figures.left_out) {
    rows.push(["Files left out", figures.left_out]);
  }
  if (figures.incomplete && figures.incomplete.length > 0) {
    rows.push(["Ranking incomplete", figures.incomplete.join(", ")]);
  }
  return rows.filter(([, value]) => value !== "");
}

interface Props {
  estimates: Estimates;
  // settings are what the form asks for now, or undefined when it holds
  // something that cannot be estimated.
  settings: EstimateRequest | undefined;
  starting: boolean;
  onStart: (estimate: Estimate, figures: Figures) => void;
  // onEstimate asks for another estimate with some settings changed.
  onEstimate: (change: Partial<EstimateRequest>) => void;
}

// CodebaseEstimate shows what a codebase review would send and cost. Its
// start control is there only while the settings are the ones estimated.
export function CodebaseEstimate({
  estimates,
  settings,
  starting,
  onStart,
  onEstimate,
}: Props) {
  const { current, sending, lost, problem } = estimates;
  const figures = current?.result;
  const running = sending || (current !== undefined && !figures);
  const stale =
    current !== undefined &&
    (settings === undefined || !sameSettings(current.request, settings));
  const ready = figures !== undefined && figures.code === 0 && !stale;

  let said = "";
  if (running) {
    said = "Estimating the review.";
  } else if (stale) {
    said = "The settings changed. Estimate again.";
  } else if (ready) {
    said = `The estimate is ready. At most: ${mostText(figures.cost)}`;
    if (figures.cost.cap_micro_usd !== undefined) {
      said += `. Cost cap: ${capText(figures.cost, reviewCap)}`;
    }
  }

  let body: ReactNode = null;
  if (running) {
    body = (
      <section className="card" aria-label="Estimate" data-align="page">
        <div className="card-head">
          <h2 className="headline">
            {current?.stopping
              ? "Stopping the estimate…"
              : "Estimating the review…"}
          </h2>
          <button
            type="button"
            className="button button-small"
            disabled={sending || current?.stopping}
            onClick={estimates.stop}
          >
            Stop the estimate
          </button>
        </div>
        <p className="caption">
          Planning the units and their cost. Nothing is sent to a model.
        </p>
        {lost && <p>Lost the connection to yu ui. Trying again.</p>}
      </section>
    );
  } else if (stale) {
    body = (
      <section
        className="callout tone-box-medium"
        aria-label="Estimate"
        data-align="page"
      >
        <p>
          The settings changed, so the last estimate no longer holds. Estimate
          the cost again to start.
        </p>
      </section>
    );
  } else if (figures) {
    body = (
      <section className="card" aria-label="Estimate" data-align="page">
        <h2 className="headline">Estimate</h2>
        {figures.units > 0 && (
          <dl className="rows estimate-rows">
            {figureRows(figures).map(([label, value]) => (
              <div className="row" key={label}>
                <dt>{label}</dt>
                <dd className="numeric">{value}</dd>
              </div>
            ))}
          </dl>
        )}
        {figures.unfinished && (
          <p className="callout tone-box-medium">
            {`A stopped review did ${figures.unfinished.units_done} of ${plural(figures.units, "unit", "units")} (${figures.unfinished.spent_exact ? "" : "up to "}${usd(figures.unfinished.spent_micro_usd)} spent). Starting continues it, and what it spent counts toward the cost cap.`}
          </p>
        )}
        {current?.request.fresh && ready && (
          <p>This starts over and does not continue a stopped review.</p>
        )}
        {figures.problem && (
          <div className="callout tone-box-high" role="alert">
            <p>{sentence(figures.problem)}</p>
            {figures.hint && <Commands text={figures.hint} />}
          </div>
        )}
        {(figures.notices ?? []).map((notice, index) => (
          <p key={index} className="caption">
            {notice}
          </p>
        ))}
        <div className="actions">
          {ready && (
            <button
              type="button"
              className="button button-primary"
              disabled={starting}
              onClick={() => onStart(current!, figures)}
            >
              {starting
                ? "Starting…"
                : figures.unfinished
                  ? "Continue the review"
                  : "Start the review"}
            </button>
          )}
          {figures.needs_cap_micro_usd !== undefined && (
            <button
              type="button"
              className="button"
              onClick={() =>
                onEstimate({
                  max_cost_micro_usd: figures.needs_cap_micro_usd,
                })
              }
            >
              Estimate with a cap of {usd(figures.needs_cap_micro_usd)}
            </button>
          )}
          {(figures.can_start_over || figures.unfinished) && (
            <button
              type="button"
              className="button"
              onClick={() => onEstimate({ fresh: true })}
            >
              Estimate starting over
            </button>
          )}
          {current?.request.fresh && (
            <button
              type="button"
              className="button"
              onClick={() => onEstimate({ fresh: false })}
            >
              Estimate without starting over
            </button>
          )}
        </div>
      </section>
    );
  }

  return (
    <>
      <p className="visually-hidden" aria-live="polite">
        {said}
      </p>
      {body}
      {problem !== "" && !running && (
        <p className="callout tone-box-high" role="alert" data-align="page">
          {sentence(problem)}
        </p>
      )}
    </>
  );
}
