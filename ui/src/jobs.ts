import { useCallback, useEffect, useRef, useState } from "react";
import {
  ApiError,
  errorText,
  isAbort,
  retryDelay,
  wait,
  type JobCalls,
} from "./api";

interface Handlers<Job> {
  fail: (error: unknown) => boolean;
  onState: (job: Job) => void;
  // onLost says whether yu ui cannot be reached.
  onLost: (lost: boolean) => void;
  // onGone runs when yu ui does not know the job.
  onGone: () => void;
}

// useJob waits for the background job running to end. running is its ID, or
// empty when none runs.
export function useJob<Job extends { result?: unknown }>(
  running: string,
  read: (id: string, signal: AbortSignal) => Promise<Job>,
  handlers: Handlers<Job>,
) {
  const latest = useRef(handlers);
  latest.current = handlers;
  useEffect(() => {
    if (running === "") {
      return undefined;
    }
    const controller = new AbortController();
    const signal = controller.signal;
    (async () => {
      while (!signal.aborted) {
        try {
          const job = await read(running, signal);
          if (signal.aborted) {
            return;
          }
          latest.current.onLost(false);
          latest.current.onState(job);
          if (job.result) {
            return;
          }
        } catch (error) {
          if (isAbort(error) || signal.aborted || latest.current.fail(error)) {
            return;
          }
          if (error instanceof ApiError && error.status === 404) {
            latest.current.onLost(false);
            latest.current.onGone();
            return;
          }
          latest.current.onLost(true);
          await wait(retryDelay, signal);
        }
      }
    })();
    return () => controller.abort();
  }, [running, read]);
}

// Newest is the newest background job of one kind in this session.
export interface Newest<Job, Request> {
  current: Job | undefined;
  // sending is set while a new job is asked for, and lost while yu ui cannot
  // be reached. problem says why the last one was not started.
  sending: boolean;
  lost: boolean;
  problem: string;
  start: (request: Request) => void;
  stop: () => void;
  clear: () => void;
}

// useNewest follows the newest job of calls: it goes on with one that is
// running when the page loads, and waits for its result. name is the job in a
// sentence. When none runs, the newest one shows if shows says so.
export function useNewest<
  Job extends { id: string; result?: unknown; stopping?: boolean },
  Request,
>(
  enabled: boolean,
  fail: (error: unknown) => boolean,
  calls: JobCalls<Job, Request>,
  name: string,
  shows?: (ended: Job) => boolean,
): Newest<Job, Request> {
  const [current, setCurrent] = useState<Job>();
  const [sending, setSending] = useState(false);
  const [lost, setLost] = useState(false);
  const [problem, setProblem] = useState("");
  const asking = useRef(false);

  const attach = useCallback(() => {
    calls.list().then(
      (list) => {
        const running = list.find((job) => !job.result);
        const newest = list[list.length - 1];
        if (running) {
          setCurrent((shown) => (shown && !shown.result ? shown : running));
        } else if (newest && shows?.(newest)) {
          setCurrent((shown) => shown ?? newest);
        }
      },
      (error: unknown) => {
        fail(error);
      },
    );
  }, [calls, fail, shows]);

  useEffect(() => {
    if (enabled) {
      attach();
    }
  }, [enabled, attach]);

  const running = current && !current.result ? current.id : "";
  useJob(running, calls.read, {
    fail,
    onLost: setLost,
    onState: (job) =>
      setCurrent((shown) =>
        shown?.id === running ? { ...shown, ...job } : shown,
      ),
    onGone: () => {
      setCurrent(undefined);
      setProblem(
        `yu ui no longer has ${name}, for example because it restarted.`,
      );
    },
  });

  const start = useCallback(
    (request: Request) => {
      if (asking.current) {
        return;
      }
      asking.current = true;
      setSending(true);
      setProblem("");
      calls
        .start(request)
        .then(setCurrent, (error: unknown) => {
          if (fail(error)) {
            return;
          }
          setProblem(errorText(error));
          if (error instanceof ApiError && error.status === 409) {
            attach();
          }
        })
        .finally(() => {
          asking.current = false;
          setSending(false);
        });
    },
    [calls, fail, attach],
  );

  const stop = useCallback(() => {
    if (running === "") {
      return;
    }
    const mark = (stopping: boolean) =>
      setCurrent((shown) =>
        shown?.id === running && !shown.result ? { ...shown, stopping } : shown,
      );
    mark(true);
    calls.cancel(running).catch((error: unknown) => {
      fail(error);
      mark(false);
    });
  }, [calls, running, fail]);

  const clear = useCallback(() => {
    setCurrent(undefined);
    setLost(false);
    setProblem("");
  }, []);

  return { current, sending, lost, problem, start, stop, clear };
}
