import { useEffect, useId, type ReactNode } from "react";
import { capText, costRows, mostText } from "./CodebaseEstimate";
import {
  duration,
  parseUSD,
  plural,
  recordedWhen,
  sentence,
  sentText,
  shortCommit,
  usd,
} from "./format";
import { CheckIcon, RunningIcon } from "./Icons";
import { Commands, ErrorCard, Skeleton } from "./parts";
import { useNow } from "./ReviewProgress";
import { Statement } from "./Statement";
import type { Summaries } from "./summaries";
import type {
  SummaryEstimate,
  SummaryRequest,
  SummaryResult,
  SummaryView,
  SummaryWrite,
} from "./types";

// The server takes at most 64 KiB in a request.
const maxNote = 16000;

const summaryCap = {
  binds:
    "The summary stops before its spending could pass this, and then none is kept.",
  next: "request",
};

function Lines({ lines = [] }: { lines?: string[] }) {
  return lines.map((line, index) => (
    <p key={index} className="caption">
      {line}
    </p>
  ));
}

function Problem({
  title,
  problem,
  hint = "",
  children,
}: {
  title?: string;
  problem: string;
  hint?: string;
  children?: ReactNode;
}) {
  return (
    <div className="callout tone-box-high" role="alert" data-align="page">
      {title && <p className="callout-title">{title}</p>}
      <p>{sentence(problem)}</p>
      <Commands text={hint} />
      {children}
    </div>
  );
}

// Kept is the kept summary, and whether a review of HEAD gets it.
function Kept({
  view,
  fail,
}: {
  view: SummaryView;
  fail: (error: unknown) => boolean;
}) {
  const { commit = "", files_changed_since: changed } = view;
  return (
    <section
      className="card summary"
      aria-label="Kept summary"
      data-align="page"
    >
      {view.state === "used" ? (
        <p className="summary-state tone-ok">
          <CheckIcon />
          <span>{view.sentence}</span>
        </p>
      ) : (
        <p
          className={
            view.state === "left_out" ? "callout tone-box-medium" : undefined
          }
        >
          {view.sentence}
        </p>
      )}
      {commit !== "" && (
        <p className="caption">
          Written by {view.model} for commit{" "}
          <span className="mono-small">{shortCommit(commit)}</span> ·{" "}
          {recordedWhen(view.written_at ?? "")}
          {changed !== undefined &&
            ` · ${plural(changed, "file", "files")} changed since`}
        </p>
      )}
      {view.sections?.map((section) => (
        <section key={section.title} className="summary-section">
          <h2 className="headline">{section.title}</h2>
          <ul className="statements">
            {section.statements.map((statement, index) => (
              <Statement
                key={index}
                statement={statement}
                commit={commit}
                fail={fail}
              />
            ))}
          </ul>
        </section>
      ))}
      <Lines lines={view.details} />
    </section>
  );
}

function Writing({
  write,
  lost,
  stop,
}: {
  write: SummaryWrite;
  lost: boolean;
  stop: () => void;
}) {
  const now = useNow(true);
  const seconds = Math.max((now - Date.parse(write.started_at)) / 1000, 0);
  return (
    <section className="card" aria-label="New summary" data-align="page">
      <div className="card-head">
        <h2 className="headline summary-state">
          <RunningIcon />
          <span>
            {write.stopping ? "Stopping the summary" : "Writing a new summary"}
          </span>
          <span className="numeric" aria-hidden="true">
            {duration(seconds)}
          </span>
        </h2>
        <button
          type="button"
          className="button button-small button-danger"
          disabled={write.stopping}
          onClick={stop}
        >
          Stop the summary
        </button>
      </div>
      <p className="caption">
        This can take a few minutes. The kept summary stays until the new one is
        written.
      </p>
      {lost && <p>Lost the connection to yu ui. Trying again.</p>}
    </section>
  );
}

function Ended({ result }: { result: SummaryResult }) {
  if (result.code !== 0) {
    return (
      <Problem
        title="No new summary"
        problem={result.problem ?? "the summary could not be written."}
        hint={result.hint}
      >
        {result.requests > 0 && <p>{sentText(result)}</p>}
        <Lines lines={result.notices} />
      </Problem>
    );
  }
  return (
    <div className="callout tone-box-ok" role="status" data-align="page">
      <p>
        The new summary is written. It cost{" "}
        {result.cost_known ? "" : "at most "}
        {usd(result.cost_micro_usd)} for{" "}
        {plural(result.requests, "request", "requests")}.
      </p>
      <Lines lines={result.notices} />
    </div>
  );
}

function estimateRows(figures: SummaryEstimate): [string, string][] {
  const rows: [string, string][] = [
    ["Summarizes", `The codebase at ${shortCommit(figures.commit ?? "")}`],
    ["Sends codebase facts to", figures.destination ?? ""],
    ["Scope", figures.scope ?? ""],
    ["Left out", sentence(figures.cut ?? "")],
    ...costRows(figures.cost, summaryCap),
  ];
  return rows.filter(([, value]) => value !== "");
}

// Summary shows the kept codebase summary and writes a new one, which is
// estimated first. The start control is there only while the settings are the
// ones estimated.
export function Summary({
  summaries,
  fail,
}: {
  summaries: Summaries;
  fail: (error: unknown) => boolean;
}) {
  const id = useId();
  const { view, load, note, cap, estimates, writes, see } = summaries;
  const writing = writes.current && !writes.current.result;
  const result = writes.current?.result;
  const ended = result ? writes.current!.id : "";
  useEffect(load, [load, ended]);
  useEffect(() => {
    if (ended !== "") {
      see(ended);
    }
  }, [ended, see]);

  const limit = parseUSD(cap);
  const badCap = cap.trim() !== "" && limit === undefined;
  const settings: SummaryRequest = {};
  if (note.trim() !== "") {
    settings.note = note;
  }
  if (limit !== undefined) {
    settings.max_cost_micro_usd = limit;
  }
  const { current } = estimates;
  const figures = current?.result;
  const estimating = estimates.sending || (current !== undefined && !figures);
  const stale =
    current !== undefined &&
    (badCap ||
      current.request.note !== settings.note ||
      current.request.max_cost_micro_usd !== settings.max_cost_micro_usd);
  const ready = figures !== undefined && figures.code === 0 && !stale;
  const busy = estimating || writes.sending || writing;

  const estimate = (needed?: number) => {
    if (busy || badCap) {
      return;
    }
    const next = { ...settings };
    if (needed !== undefined) {
      const shown = usd(needed).slice(1);
      summaries.setCap(shown);
      next.max_cost_micro_usd = parseUSD(shown);
    }
    estimates.start(next);
  };

  let said = "";
  if (estimating) {
    said = "Estimating the summary.";
  } else if (stale) {
    said = "The settings changed. Estimate again.";
  } else if (ready) {
    said = `The estimate is ready. At most: ${mostText(figures.cost)}. Cost cap: ${capText(figures.cost, summaryCap)}`;
  }

  let estimated: ReactNode = null;
  if (estimating) {
    estimated = (
      <div className="card-head">
        <p>
          {current?.stopping
            ? "Stopping the estimate…"
            : "Estimating the summary… Nothing is sent to a model."}
        </p>
        <button
          type="button"
          className="button button-small"
          disabled={estimates.sending || current?.stopping}
          onClick={estimates.stop}
        >
          Stop the estimate
        </button>
        {estimates.lost && <p>Lost the connection to yu ui. Trying again.</p>}
      </div>
    );
  } else if (stale) {
    estimated = (
      <p className="callout tone-box-medium">
        The settings changed, so the last estimate no longer holds. Estimate the
        cost again to start.
      </p>
    );
  } else if (figures) {
    estimated = (
      <section className="summary-section" aria-label="Estimate">
        <h3 className="label">Estimate</h3>
        {figures.commit && (
          <dl className="rows estimate-rows">
            {estimateRows(figures).map(([label, value]) => (
              <div className="row" key={label}>
                <dt>{label}</dt>
                <dd className="numeric">{value}</dd>
              </div>
            ))}
          </dl>
        )}
        {figures.problem && (
          <Problem problem={figures.problem} hint={figures.hint} />
        )}
        <Lines lines={figures.notices} />
      </section>
    );
  }

  return (
    <div className="narrow summary-view">
      {summaries.problem !== "" ? (
        <ErrorCard message={summaries.problem} retry={load} />
      ) : view === undefined ? (
        <Skeleton label="Loading the summary" />
      ) : view.code !== 0 ? (
        <Problem
          problem={view.problem ?? "the summary could not be read."}
          hint={view.hint}
        />
      ) : (
        <Kept view={view} fail={fail} />
      )}
      <p className="visually-hidden" aria-live="polite">
        {said}
      </p>
      {result && <Ended result={result} />}
      {writing ? (
        <Writing
          write={writes.current!}
          lost={writes.lost}
          stop={writes.stop}
        />
      ) : (
        <form
          className="card"
          aria-label="Write a new summary"
          data-align="page"
          onSubmit={(event) => {
            event.preventDefault();
            estimate();
          }}
        >
          <h2 className="headline">Write a new summary</h2>
          <div className="field">
            <label className="label" htmlFor={`${id}-note`}>
              Note for the model{" "}
              <span className="muted normal">(optional)</span>
            </label>
            <textarea
              id={`${id}-note`}
              className="note"
              rows={3}
              maxLength={maxNote}
              value={note}
              onChange={(event) => summaries.setNote(event.target.value)}
            />
          </div>
          <div className="field">
            <label className="label" htmlFor={`${id}-cap`}>
              Cost cap in US dollars{" "}
              <span className="muted normal">(optional)</span>
            </label>
            <input
              id={`${id}-cap`}
              className="input"
              type="text"
              inputMode="decimal"
              autoComplete="off"
              aria-invalid={badCap}
              aria-describedby={`${id}-cap-help`}
              value={cap}
              onChange={(event) => summaries.setCap(event.target.value)}
            />
            <p
              className={badCap ? "caption tone-high" : "caption"}
              id={`${id}-cap-help`}
            >
              {badCap
                ? "Type an amount with at most two decimals, such as 1 or 0.50."
                : "Empty takes the cap from the expected cost."}
            </p>
          </div>
          {estimated}
          {[estimates.problem, writes.problem].map(
            (problem) =>
              problem !== "" && <Problem key={problem} problem={problem} />,
          )}
          <div className="actions">
            {ready && (
              <button
                type="button"
                className="button button-primary"
                disabled={writes.sending}
                onClick={() => {
                  if (ready) {
                    summaries.write(current!);
                  }
                }}
              >
                {writes.sending ? "Starting…" : "Write the summary"}
              </button>
            )}
            {figures?.needs_cap_micro_usd !== undefined && !stale && (
              <button
                type="button"
                className="button"
                onClick={() => estimate(figures.needs_cap_micro_usd)}
              >
                Estimate with a cap of {usd(figures.needs_cap_micro_usd)}
              </button>
            )}
            {!ready && (
              <button
                type="submit"
                className="button"
                disabled={busy || badCap}
              >
                Estimate the cost
              </button>
            )}
          </div>
        </form>
      )}
    </div>
  );
}
