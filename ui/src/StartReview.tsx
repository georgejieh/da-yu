import { useId, useState } from "react";
import { CodebaseEstimate } from "./CodebaseEstimate";
import { sameSettings, type Estimates } from "./estimate";
import {
  modifierName,
  parseUSD,
  plural,
  sentence,
  splitChange,
  usd,
} from "./format";
import { ArrowLeftIcon } from "./Icons";
import type {
  CodebaseEstimate as Figures,
  Estimate,
  EstimateRequest,
  Home,
  ReviewChoice,
  ReviewKind,
  ReviewRequest,
} from "./types";

// KindRow is one choice of what to review; kind is empty for the automatic
// choice.
interface KindRow {
  kind: ReviewKind | "";
  name: string;
  available: boolean;
  detail: string;
}

const kindNames: Record<ReviewKind, string> = {
  since_last: "Since my last review",
  branch: "This branch",
  last_commit: "Last commit",
  uncommitted: "My uncommitted changes",
  commits: "Two commits",
  codebase: "Whole codebase",
};

// kindRows are the automatic choice, each kind the home offers and then the
// codebase.
function kindRows(choice: ReviewChoice): KindRow[] {
  const rows: KindRow[] = [
    {
      kind: "",
      name: "Automatic",
      available: Boolean(choice.auto),
      detail: sentence((choice.auto ? choice.summary : choice.problem) ?? ""),
    },
  ];
  for (const option of choice.kinds) {
    if (!(option.kind in kindNames)) {
      continue;
    }
    let detail = option.available ? option.summary : option.reason;
    if (option.kind === "commits" && option.available) {
      detail = "the base and head you type";
    }
    rows.push({
      kind: option.kind,
      name: kindNames[option.kind],
      available: option.available,
      detail: sentence(detail ?? ""),
    });
  }
  rows.push({
    kind: "codebase",
    name: kindNames.codebase,
    available: true,
    detail: "The code at HEAD as it is, not a change",
  });
  return rows;
}

interface Props {
  home: Home;
  busy: boolean;
  problem: string;
  conflict: boolean;
  estimates: Estimates;
  // draft fills in a codebase review that was asked for before.
  draft: EstimateRequest | undefined;
  onStartCodebase: (estimate: Estimate, figures: Figures) => void;
  onBack: () => void;
  onStart: (request: ReviewRequest) => void;
  onWatch: () => void;
}

// The note can be long, but the server takes at most 64 KiB in a request.
const maxNote = 16000;

export function StartReview({
  home,
  busy,
  problem,
  conflict,
  estimates,
  draft: asked,
  onStartCodebase,
  onBack,
  onStart,
  onWatch,
}: Props) {
  const draft = estimates.current?.request ?? asked;
  const [checks, setChecks] = useState(
    draft?.checks ? draft.checks === "run" : home.checks === "allowed",
  );
  const [modelChecks, setModelChecks] = useState(false);
  const [note, setNote] = useState(draft?.note ?? "");
  const [kind, setKind] = useState<ReviewKind | "">(draft ? "codebase" : "");
  const [folder, setFolder] = useState(draft?.path ?? "");
  const [cap, setCap] = useState(
    draft?.max_cost_micro_usd === undefined
      ? ""
      : usd(draft.max_cost_micro_usd).slice(1),
  );
  const [maxUnits, setMaxUnits] = useState(draft?.max_units);
  // over holds the settings that start a stopped review over.
  const [over, setOver] = useState<EstimateRequest | undefined>(
    draft?.fresh ? draft : undefined,
  );
  const [base, setBase] = useState("");
  const [head, setHead] = useState("");
  const noteId = useId();
  const noteHelp = useId();
  const kindId = useId();
  const destination =
    home.rows.find((row) => row.label === "Runs on")?.value ?? "";
  const branch = splitChange(home.change ?? "")[0];
  const modifier = modifierName();
  const choice = home.review_choice;
  const rows = choice ? kindRows(choice) : [];
  const selected = rows.find((row) => row.kind === kind);
  const offersUncommitted = rows.some((row) => row.kind === "uncommitted");
  const codebase = kind === "codebase";
  const limit = parseUSD(cap);
  const badCap = cap.trim() !== "" && limit === undefined;
  const estimating =
    estimates.sending ||
    (estimates.current !== undefined && !estimates.current.result);
  const ready =
    (selected === undefined || selected.available) &&
    (kind !== "commits" || base.trim() !== "") &&
    (!codebase || (!badCap && !estimating));

  let settings: EstimateRequest = { checks: checks ? "run" : "skip" };
  if (folder.trim() !== "") {
    settings.path = folder.trim();
  }
  if (note.trim() !== "") {
    settings.note = note;
  }
  if (maxUnits) {
    settings.max_units = maxUnits;
  }
  if (limit !== undefined) {
    settings.max_cost_micro_usd = limit;
  }
  if (over && sameSettings({ ...settings, fresh: true }, over)) {
    settings = over;
  }

  // estimate asks for the cost of the settings with change made to them, and
  // never starts the review.
  const estimate = (change: Partial<EstimateRequest> = {}) => {
    if (busy || !ready) {
      return;
    }
    const next = { ...settings, ...change };
    if (change.max_cost_micro_usd !== undefined) {
      const shown = usd(change.max_cost_micro_usd).slice(1);
      setCap(shown);
      next.max_cost_micro_usd = parseUSD(shown);
    }
    if (!next.fresh) {
      delete next.fresh;
    }
    setOver(next.fresh ? next : undefined);
    estimates.start(next);
  };

  const start = () => {
    if (busy || !ready) {
      return;
    }
    if (codebase) {
      estimate();
      return;
    }
    const request: ReviewRequest = {
      checks: checks ? "run" : "skip",
      model_checks: checks && modelChecks,
      note,
    };
    if (kind !== "") {
      request.kind = kind;
    }
    if (kind === "commits") {
      request.base = base;
      request.head = head;
    }
    onStart(request);
  };

  return (
    <form
      className="page narrow"
      onSubmit={(event) => {
        event.preventDefault();
        start();
      }}
    >
      <div className="page-head">
        <button type="button" className="back-link" onClick={onBack}>
          <ArrowLeftIcon />
          Home
        </button>
        <h1 className="title" data-align="page">
          Review {codebase ? "the codebase" : branch || "this branch"}
        </h1>
        <p className="muted" data-align="page">
          {offersUncommitted
            ? "Your uncommitted changes are reviewed only when you choose them below."
            : "Only committed changes are reviewed. Commit any work you want included."}
        </p>
      </div>

      {choice && (
        <fieldset className="card kind-group" data-align="page">
          <legend className="label">What to review</legend>
          <div className="options">
            {rows.map((row) => (
              <label key={row.kind || "auto"} className="option">
                <input
                  type="radio"
                  name={kindId}
                  checked={kind === row.kind}
                  disabled={!row.available}
                  aria-describedby={`${kindId}-${row.kind || "auto"}`}
                  onChange={() => setKind(row.kind)}
                />
                <span className="option-text">
                  <span className="strong">{row.name}</span>
                  <span
                    className="caption"
                    id={`${kindId}-${row.kind || "auto"}`}
                  >
                    {row.detail}
                  </span>
                  {row.kind === "" && row.available && choice.reason && (
                    <span className="caption muted">{choice.reason}</span>
                  )}
                </span>
              </label>
            ))}
          </div>
          {kind === "commits" && (
            <div className="field-row">
              <div className="field">
                <label className="label" htmlFor={`${kindId}-base`}>
                  Base
                </label>
                <input
                  id={`${kindId}-base`}
                  className="input"
                  type="text"
                  autoComplete="off"
                  spellCheck={false}
                  placeholder="main"
                  value={base}
                  onChange={(event) => setBase(event.target.value)}
                />
              </div>
              <div className="field">
                <label className="label" htmlFor={`${kindId}-head`}>
                  Head
                </label>
                <input
                  id={`${kindId}-head`}
                  className="input"
                  type="text"
                  autoComplete="off"
                  spellCheck={false}
                  placeholder="HEAD"
                  value={head}
                  onChange={(event) => setHead(event.target.value)}
                />
              </div>
            </div>
          )}
          {codebase && (
            <div className="field-row codebase-fields">
              <div className="field">
                <label className="label" htmlFor={`${kindId}-folder`}>
                  Folder <span className="muted normal">(optional)</span>
                </label>
                <input
                  id={`${kindId}-folder`}
                  className="input"
                  type="text"
                  autoComplete="off"
                  spellCheck={false}
                  aria-describedby={`${kindId}-folder-help`}
                  value={folder}
                  onChange={(event) => setFolder(event.target.value)}
                />
                <p className="caption" id={`${kindId}-folder-help`}>
                  A folder or file from the top of the repository. Empty reviews
                  all of it.
                </p>
              </div>
              <div className="field">
                <label className="label" htmlFor={`${kindId}-cap`}>
                  Cost cap in US dollars{" "}
                  <span className="muted normal">(optional)</span>
                </label>
                <input
                  id={`${kindId}-cap`}
                  className="input"
                  type="text"
                  inputMode="decimal"
                  autoComplete="off"
                  aria-invalid={badCap}
                  aria-describedby={`${kindId}-cap-help`}
                  value={cap}
                  onChange={(event) => setCap(event.target.value)}
                />
                <p
                  className={badCap ? "caption tone-high" : "caption"}
                  id={`${kindId}-cap-help`}
                >
                  {badCap
                    ? "Type an amount with at most two decimals, such as 10 or 25.50."
                    : "Empty takes the cap from the expected cost, or keeps the one of a stopped review."}
                </p>
              </div>
            </div>
          )}
          {codebase && maxUnits !== undefined && maxUnits > 0 && (
            <p className="caption">
              Reviews at most {plural(maxUnits, "unit", "units")}.{" "}
              <button
                type="button"
                className="link-button"
                onClick={() => setMaxUnits(undefined)}
              >
                Use the default limit
              </button>
            </p>
          )}
        </fieldset>
      )}

      <section
        className="card group"
        aria-label="Review settings"
        data-align="page"
      >
        <div className="setting">
          <div className="setting-text">
            <label htmlFor="checks" className="label">
              Repository checks
            </label>
            <p className="caption" id="checks-help">
              Runs this repository's tests in a sandbox{" "}
              {codebase ? "at HEAD." : "on the base and head commits."}
            </p>
            {home.checks !== "allowed" && home.checks !== "denied" && (
              <p className="caption tone-medium">
                The repository checks run this repository's code. Turn them on
                only if you trust it.
              </p>
            )}
          </div>
          <input
            id="checks"
            type="checkbox"
            role="switch"
            className="switch"
            aria-describedby="checks-help"
            checked={checks}
            onChange={(event) => {
              setChecks(event.target.checked);
              if (!event.target.checked) {
                setModelChecks(false);
              }
            }}
          />
        </div>
        {!codebase && (
          <div className="setting">
            <div className="setting-text">
              <label htmlFor="model-checks" className="label">
                Model-written checks
              </label>
              <p className="caption" id="model-checks-help">
                {checks
                  ? "The checker writes a test for each confirmed finding."
                  : "Turn on repository checks to use this."}
              </p>
            </div>
            <input
              id="model-checks"
              type="checkbox"
              role="switch"
              className="switch"
              aria-describedby="model-checks-help"
              checked={checks && modelChecks}
              disabled={!checks}
              onChange={(event) => setModelChecks(event.target.checked)}
            />
          </div>
        )}
        <div className="setting">
          <div className="setting-text">
            <span className="label">Sends source to</span>
            <p className="caption">
              The source is scanned for secrets twice before it is sent.
            </p>
          </div>
          <span className="setting-value">{destination || "Not set up"}</span>
        </div>
      </section>

      <section className="card" aria-label="Note" data-align="page">
        <label htmlFor={noteId} className="label">
          Anything the reviewers should know?{" "}
          <span className="muted normal">(optional)</span>
        </label>
        <textarea
          id={noteId}
          className="note"
          rows={5}
          maxLength={maxNote}
          aria-describedby={noteHelp}
          value={note}
          onChange={(event) => setNote(event.target.value)}
          onKeyDown={(event) => {
            if (event.key === "Enter" && (event.ctrlKey || event.metaKey)) {
              event.preventDefault();
              start();
            }
          }}
        />
        <p className="caption" id={noteHelp}>
          Both models get this note with the {codebase ? "source" : "change"}.
          It can point them at what to look at, but it cannot mark a finding as
          fixed or confirmed.
        </p>
      </section>

      {codebase && (
        <CodebaseEstimate
          estimates={estimates}
          settings={badCap ? undefined : settings}
          starting={busy}
          onStart={(estimated, figures) => {
            if (!badCap) {
              onStartCodebase(estimated, figures);
            }
          }}
          onEstimate={estimate}
        />
      )}

      {problem !== "" && (
        <div className="callout tone-box-high" role="alert" data-align="page">
          <p>{problem}</p>
          {conflict && (
            <div>
              <button type="button" className="button" onClick={onWatch}>
                {codebase
                  ? "Show the current review"
                  : "Watch the running review"}
              </button>
            </div>
          )}
        </div>
      )}

      <div className="form-actions" data-align="page">
        <span className="caption">
          <kbd>{modifier}</kbd> <kbd>Enter</kbd> in the note{" "}
          {codebase ? "estimates the cost." : "starts the review."}
        </span>
        <div className="actions">
          <button type="button" className="button" onClick={onBack}>
            Back
          </button>
          <button
            type="submit"
            className={codebase ? "button" : "button button-primary"}
            disabled={busy || !ready}
          >
            {codebase
              ? "Estimate the cost"
              : busy
                ? "Starting…"
                : "Start the review"}
          </button>
        </div>
      </div>
    </form>
  );
}
