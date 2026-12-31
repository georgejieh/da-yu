import { useCallback, useEffect, useState } from "react";
import {
  errorText,
  getSummary,
  isAbort,
  summaryEstimateCalls,
  summaryWriteCalls,
} from "./api";
import { useNewest, type Newest } from "./jobs";
import type {
  SummaryEstimateJob,
  SummaryRequest,
  SummaryView,
  SummaryWrite,
} from "./types";

// seenKey is where the tab keeps the ended write whose end was shown, so that
// a reload does not show it again.
const seenKey = "da-yu-summary-seen";

function keptSeen(): string {
  try {
    return window.sessionStorage.getItem(seenKey) ?? "";
  } catch {
    return "";
  }
}

const failedUnseen = ({ id, result }: SummaryWrite) =>
  result !== undefined && result.code !== 0 && id !== keptSeen();

// Summaries is the kept codebase summary, and the newest estimate and write
// of a new one in this session.
export interface Summaries {
  view: SummaryView | undefined;
  // problem says why the kept summary could not be read.
  problem: string;
  // load reads the kept summary, and returns what stops it.
  load: () => () => void;
  // note and cap are the settings of a new summary as they are typed.
  note: string;
  cap: string;
  setNote: (note: string) => void;
  setCap: (cap: string) => void;
  estimates: Newest<SummaryEstimateJob, SummaryRequest>;
  writes: Newest<SummaryWrite, SummaryRequest>;
  // write writes the summary that was estimated.
  write: (estimate: SummaryEstimateJob) => void;
  // seen is the ended write whose end was shown.
  seen: string;
  see: (id: string) => void;
}

// useSummaries follows the codebase summary. onEnded runs when a write has
// ended.
export function useSummaries(
  enabled: boolean,
  fail: (error: unknown) => boolean,
  onEnded: () => void,
): Summaries {
  const [view, setView] = useState<SummaryView>();
  const [problem, setProblem] = useState("");
  const [note, setNote] = useState("");
  const [cap, setCap] = useState("");
  const [seen, setSeen] = useState(keptSeen);
  const estimates = useNewest(
    enabled,
    fail,
    summaryEstimateCalls,
    "this estimate",
  );
  const writes = useNewest(
    enabled,
    fail,
    summaryWriteCalls,
    "this summary",
    failedUnseen,
  );
  const see = useCallback((id: string) => {
    setSeen(id);
    try {
      window.sessionStorage.setItem(seenKey, id);
    } catch {
      // Without the storage, a reload shows the end of the write again.
    }
  }, []);

  const load = useCallback(() => {
    const controller = new AbortController();
    setProblem("");
    getSummary(controller.signal).then(setView, (error: unknown) => {
      if (!isAbort(error) && !controller.signal.aborted && !fail(error)) {
        setProblem(errorText(error));
      }
    });
    return () => controller.abort();
  }, [fail]);

  // An estimate starts one summary.
  const { clear } = estimates;
  const { id: started = "", result } = writes.current ?? {};
  const running = result ? "" : started;
  useEffect(() => {
    if (running !== "") {
      clear();
    }
  }, [running, clear]);

  const ended = result ? started : "";
  useEffect(() => {
    if (ended !== "") {
      onEnded();
    }
  }, [ended, onEnded]);

  const write = ({ request, result }: SummaryEstimateJob) => {
    if (result?.id) {
      writes.start({
        note: request.note,
        estimate_id: result.id,
        max_cost_micro_usd: result.cost.cap_micro_usd,
      });
    }
  };

  return {
    view,
    problem,
    load,
    note,
    cap,
    setNote,
    setCap,
    estimates,
    writes,
    write,
    seen,
    see,
  };
}
