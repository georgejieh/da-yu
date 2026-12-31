import {
  useCallback,
  useEffect,
  useRef,
  useState,
  type ReactNode,
} from "react";
import {
  ApiError,
  cancelReview,
  currentReview,
  errorText,
  getDoctor,
  getHome,
  getRecord,
  isAbort,
  isUnauthorized,
  retryDelay,
  reviewEvents,
  searchFindings,
  startCodebaseReview,
  startReview,
  wait,
} from "./api";
import { Codebase, type CodebaseView } from "./Codebase";
import { Doctor } from "./Doctor";
import { codebaseRequest, useEstimate } from "./estimate";
import { Findings, typing, type Shown, type Target } from "./Findings";
import {
  location,
  modifierName,
  recordedWhen,
  splitChange,
  verdict,
} from "./format";
import { HomeScreen } from "./Home";
import {
  AlertIcon,
  CheckIcon,
  CodebaseIcon,
  DoctorIcon,
  HomeIcon,
  Mark,
  PlayIcon,
  ProgressRing,
  ReviewsIcon,
  RunningIcon,
  SearchIcon,
  SettingsIcon,
  SetupIcon,
} from "./Icons";
import { ErrorCard, Skeleton } from "./parts";
import { readEvents, type Plan } from "./progress";
import { endOf, ReviewProgress, type RunState } from "./ReviewProgress";
import { threadOf, useQuestions } from "./questions";
import { isSearchKey, SearchDialog, type SearchCommand } from "./Search";
import { Settings } from "./Settings";
import { SetupFlow, SetupScreen } from "./Setup";
import { useSummaries } from "./summaries";
import { useSetup } from "./useSetup";
import { StartReview } from "./StartReview";
import { useTurns } from "./turns";
import type {
  CodebaseEstimate,
  CurrentReview,
  Estimate,
  EstimateRequest,
  HistoryRecord,
  Home,
  Result,
  Review,
  ReviewRequest,
  Section,
  Turn,
} from "./types";

type Screen =
  | "home"
  | "start"
  | "review"
  | "findings"
  | "codebase"
  | "doctor"
  | "setup"
  | "settings";

// shownRecord is a saved review as the findings screen shows it.
function shownRecord(record: HistoryRecord): Shown {
  return {
    review: record.review,
    recordId: record.id,
    discussions: record.discussions ?? [],
    when: recordedWhen(record.recorded_at),
    title: record.review.branch ?? "",
  };
}

function newRun(
  id: string,
  note: string,
  plan: Plan,
  codebase?: EstimateRequest,
): RunState {
  return {
    id,
    note,
    plan,
    codebase,
    startedAt: Date.now(),
    events: [],
    done: false,
    lost: false,
    stopping: false,
  };
}

// currentRun is the current review of this session, from its request.
async function currentRun(current: CurrentReview): Promise<RunState> {
  const codebase = await codebaseRequest(current);
  const { request } = current;
  const plan: Plan = request
    ? {
        checks: request.checks === "run",
        modelChecks: request.model_checks === true,
      }
    : {};
  return newRun(current.id, request?.note ?? "", plan, codebase);
}

export function NoToken() {
  return (
    <main className="no-token">
      <p className="brand">
        <Mark /> Da Yu
      </p>
      <h1>Open the address that yu ui printed.</h1>
    </main>
  );
}

export function App({ hasToken }: { hasToken: boolean }) {
  const [unauthorized, setUnauthorized] = useState(!hasToken);
  const [screen, setScreen] = useState<Screen>("home");
  const [home, setHome] = useState<Home | null>(null);
  const [homeError, setHomeError] = useState("");
  const [doctor, setDoctor] = useState<Section[] | null>(null);
  const [doctorError, setDoctorError] = useState("");
  const [checking, setChecking] = useState(false);
  const [run, setRun] = useState<RunState | null>(null);
  const [starting, setStarting] = useState(false);
  const [startProblem, setStartProblem] = useState("");
  const [conflict, setConflict] = useState(false);
  const [shown, setShown] = useState<Shown | null>(null);
  const [target, setTarget] = useState<Target | null>(null);
  // opening is the saved review being read, or that could not be.
  const [opening, setOpening] = useState<{
    id: string;
    target: Target | null;
    problem: string;
  } | null>(null);
  const [searching, setSearching] = useState(false);
  const changeRef = useRef("");
  changeRef.current = splitChange(home?.change ?? "")[0];
  const screenRef = useRef(screen);
  screenRef.current = screen;
  const mainRef = useRef<HTMLElement>(null);

  const fail = useCallback((error: unknown): boolean => {
    if (isUnauthorized(error)) {
      setUnauthorized(true);
      return true;
    }
    return false;
  }, []);
  const onUnauthorized = useCallback(() => setUnauthorized(true), []);

  const loadHome = useCallback(() => {
    setHomeError("");
    getHome().then(setHome, (error: unknown) => {
      if (!fail(error)) {
        setHomeError(errorText(error));
      }
    });
  }, [fail]);

  // refresh reads the home and the saved review shown again.
  const shownId = useRef("");
  shownId.current = shown?.recordId ?? "";
  const refresh = useCallback(() => {
    loadHome();
    const id = shownId.current;
    if (id !== "") {
      getRecord(id).then(
        ({ review, discussions = [] }) =>
          setShown((current) =>
            current?.recordId === id
              ? { ...current, review, discussions }
              : current,
          ),
        (error: unknown) => {
          fail(error);
        },
      );
    }
  }, [loadHome, fail]);

  const loadDoctor = useCallback(
    (last = false) => {
      setChecking(true);
      setDoctorError("");
      getDoctor(last)
        .then(setDoctor, (error: unknown) => {
          if (!fail(error)) {
            setDoctorError(errorText(error));
          }
        })
        .finally(() => setChecking(false));
    },
    [fail],
  );

  const talk = useTurns(hasToken, fail, refresh);
  const asking = useQuestions(hasToken, fail, loadHome);
  const summaries = useSummaries(hasToken, fail, loadHome);
  const [codebaseView, setCodebaseView] = useState<CodebaseView>("ask");
  const showSetup = useCallback(() => setScreen("setup"), []);
  const estimates = useEstimate(hasToken, fail);
  const [draft, setDraft] = useState<EstimateRequest>();
  const setup = useSetup(hasToken, fail, showSetup);
  const [setupNotice, setSetupNotice] = useState("");
  const refreshTurns = talk.refresh;

  // wanted is the saved review asked for last.
  const wanted = useRef("");

  // showResult makes the review that just ended the one under Reviews.
  const showResult = useCallback((result: Result) => {
    if (result.review) {
      wanted.current = "";
      setOpening(null);
      setTarget(null);
      setShown({
        review: result.review,
        recordId: result.record_id ?? "",
        discussions: [],
        when: "Just now",
        title: result.review.branch || changeRef.current,
      });
    }
  }, []);

  useEffect(() => {
    if (!hasToken) {
      return;
    }
    loadHome();
    loadDoctor(true);
    currentReview().then(
      async (current) => {
        if (current.id !== "") {
          const next = await currentRun(current);
          setRun((existing) => existing ?? next);
        }
      },
      (error: unknown) => {
        fail(error);
      },
    );
  }, [hasToken, loadHome, loadDoctor, fail]);

  // The events loop: long polls the run's events until it is done.
  const runId = run?.id ?? "";
  useEffect(() => {
    if (runId === "") {
      return undefined;
    }
    const controller = new AbortController();
    const signal = controller.signal;
    let from = 0;
    setRun((current) =>
      current && current.id === runId ? { ...current, events: [] } : current,
    );
    (async () => {
      while (!signal.aborted) {
        try {
          const page = await reviewEvents(runId, from, signal);
          if (signal.aborted) {
            return;
          }
          from = page.next;
          const result = page.done
            ? (page.result ?? {
                code: 1,
                problem: "The review ended without a result.",
              })
            : undefined;
          setRun((current) =>
            current && current.id === runId
              ? {
                  ...current,
                  events:
                    page.events.length > 0
                      ? [...current.events, ...page.events]
                      : current.events,
                  lost: false,
                  done: page.done,
                  result,
                }
              : current,
          );
          if (result) {
            if (result.review) {
              // Findings being read stay.
              if (screenRef.current !== "findings") {
                showResult(result);
              }
              if (screenRef.current === "review") {
                setScreen("findings");
              }
            }
            loadHome();
            return;
          }
        } catch (error) {
          if (isAbort(error) || signal.aborted) {
            return;
          }
          if (fail(error)) {
            return;
          }
          if (error instanceof ApiError && error.status === 404) {
            setRun((current) =>
              current && current.id === runId
                ? {
                    ...current,
                    done: true,
                    result: {
                      code: 1,
                      problem:
                        "yu ui no longer has this review, for example because it restarted.",
                    },
                  }
                : current,
            );
            return;
          }
          setRun((current) =>
            current && current.id === runId
              ? { ...current, lost: true }
              : current,
          );
          await wait(retryDelay, signal);
        }
      }
    })();
    return () => controller.abort();
  }, [runId, fail, loadHome, showResult]);

  // A screen that moved the focus into itself keeps it.
  useEffect(() => {
    if (!mainRef.current?.contains(document.activeElement)) {
      mainRef.current?.focus({ preventScroll: true });
    }
    window.scrollTo?.(0, 0);
  }, [screen]);

  // Escape goes back from starting a review.
  useEffect(() => {
    if (screen !== "start") {
      return undefined;
    }
    const onKey = (event: KeyboardEvent) => {
      const target = event.target;
      if (
        event.key === "Escape" &&
        !(
          target instanceof HTMLElement &&
          ["INPUT", "TEXTAREA", "SELECT"].includes(target.tagName)
        )
      ) {
        setScreen("home");
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [screen]);

  // A repository without a setup shows the setup on a page of its own, which
  // starts a session when no session was open. It starts once: a canceled
  // one is started again with the button.
  const firstSetup = home !== null && !home.ready;
  const started = useRef(false);
  const { first, state: setupState, open: openSession } = setup;
  useEffect(() => {
    if (firstSetup && first === "none" && setupState === null) {
      if (!started.current) {
        started.current = true;
        void openSession();
      }
    }
  }, [firstSetup, first, setupState, openSession]);

  // Ctrl-K (Cmd-K on a Mac), and / outside a text field, open the search.
  useEffect(() => {
    if (unauthorized || firstSetup) {
      return undefined;
    }
    const onKey = (event: KeyboardEvent) => {
      const slash =
        event.key === "/" &&
        !event.altKey &&
        !event.ctrlKey &&
        !event.metaKey &&
        !typing(event.target);
      if (slash || isSearchKey(event)) {
        event.preventDefault();
        setSearching(true);
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [unauthorized, firstSetup]);

  const go = (next: Screen) => {
    setSetupNotice("");
    if (next === "doctor") {
      loadDoctor();
    }
    if (next === "home" || next === "settings") {
      loadHome();
    }
    if (next === "start") {
      setStartProblem("");
      setConflict(false);
      setDraft(undefined);
    }
    setScreen(next);
  };

  // openSetup shows the setup in progress, or starts one.
  const openSetup = () => {
    go("setup");
    if (setup.state === null) {
      void setup.open();
    }
  };

  const closeSetup = async () => {
    if (await setup.close()) {
      go("home");
    }
  };

  const finishSetup = async () => {
    await setup.close();
    go("home");
    loadDoctor(false);
    setSetupNotice("This repository is set up and ready to review.");
  };

  const begin = (starts: Promise<string>, onStarted: (id: string) => void) => {
    setStarting(true);
    setStartProblem("");
    setConflict(false);
    starts
      .then(
        (id) => {
          onStarted(id);
          setScreen("review");
        },
        (error: unknown) => {
          if (fail(error)) {
            return;
          }
          setConflict(error instanceof ApiError && error.status === 409);
          setStartProblem(errorText(error));
        },
      )
      .finally(() => setStarting(false));
  };

  const start = (request: ReviewRequest) =>
    begin(startReview(request), (id) =>
      setRun(
        newRun(id, request.note ?? "", {
          checks: request.checks === "run",
          modelChecks: request.model_checks,
        }),
      ),
    );

  const startCodebase = ({ request }: Estimate, figures: CodebaseEstimate) =>
    begin(startCodebaseReview(request, figures), (id) => {
      setRun(
        newRun(
          id,
          request.note ?? "",
          { checks: request.checks === "run" },
          request,
        ),
      );
      estimates.clear();
    });

  // estimateAgain opens the settings of a codebase review, to continue it when
  // it stopped.
  const estimateAgain = (request: EstimateRequest = {}) => {
    if (estimates.current?.result) {
      estimates.clear();
    }
    go("start");
    setDraft({ ...request, fresh: false });
  };

  // estimateRest opens the settings of a saved codebase review. The cap stays
  // empty, because yu keeps the one of the stopped review.
  const estimateRest = ({ codebase, note }: Review) =>
    estimateAgain({
      path: codebase?.path === "." ? undefined : codebase?.path,
      checks: codebase?.checks_run ? "run" : "skip",
      note,
      max_units: codebase?.max_units,
    });

  const watchCurrent = () => {
    currentReview().then(
      async (current) => {
        if (current.id === "") {
          setStartProblem("No review is running now.");
          setConflict(false);
          return;
        }
        if (run?.id !== current.id) {
          setRun(await currentRun(current));
        }
        setScreen("review");
      },
      (error: unknown) => {
        if (!fail(error)) {
          setStartProblem(errorText(error));
        }
      },
    );
  };

  const stop = () => {
    if (!run) {
      return;
    }
    setRun({ ...run, stopping: true });
    cancelReview(run.id).catch((error: unknown) => {
      fail(error);
      setRun((current) =>
        current ? { ...current, stopping: false } : current,
      );
    });
  };

  // openRecord reads a saved review and shows it, with target chosen.
  const openRecord = (id: string, target: Target | null = null) => {
    refreshTurns();
    setScreen("findings");
    wanted.current = id;
    setOpening({ id, target, problem: "" });
    getRecord(id).then(
      (record) => {
        if (wanted.current === id) {
          setOpening(null);
          setTarget(target);
          setShown(shownRecord(record));
        }
      },
      (error: unknown) => {
        if (!fail(error) && wanted.current === id) {
          setOpening({ id, target, problem: errorText(error) });
        }
      },
    );
  };

  // openTurn shows the discussion a message belongs to.
  const openTurn = (turn: Turn) => {
    const { record_id: id, finding } = turn.request;
    if (shown?.recordId !== id || opening) {
      openRecord(id, { finding, chat: true });
      return;
    }
    setTarget({ finding, chat: true });
    setScreen("findings");
  };

  const openFound = (id: string, finding?: string) => {
    openRecord(id, finding === undefined ? null : { finding, chat: false });
    mainRef.current?.focus({ preventScroll: true });
  };

  const search = useCallback(
    async (query: string, signal: AbortSignal) => {
      try {
        return await searchFindings(query, signal);
      } catch (error) {
        fail(error);
        throw error;
      }
    },
    [fail],
  );

  const openFindings = () => {
    refreshTurns();
    setScreen("findings");
  };

  // Reviews shows the newest review until another one is opened.
  const newest = home?.history[0];
  useEffect(() => {
    if (screen === "findings" && !shown && !opening && newest) {
      openRecord(newest.id);
    }
  });

  if (unauthorized) {
    return <NoToken />;
  }

  // The page of the first setup waits for its session to open.
  const setupOpening =
    firstSetup &&
    (first === "reading" ||
      setup.working === "open" ||
      (first === "none" && !started.current));
  const setupBody =
    setup.state !== null || setupOpening ? (
      <SetupFlow
        control={setup}
        onClose={() => void closeSetup()}
        onDone={() => void finishSetup()}
      />
    ) : (
      <SetupScreen home={home} control={setup} onOpen={openSetup} />
    );

  // Nothing but the setup works yet, so the page has no sidebar.
  if (firstSetup) {
    return (
      <div className="app app-alone">
        <a className="skip-link" href="#main">
          Skip to content
        </a>
        <header className="topbar">
          <p className="brand">
            <Mark /> Da Yu
          </p>
          <p className="sidebar-repo">{home?.title}</p>
        </header>
        <main id="main" ref={mainRef} tabIndex={-1} className="main">
          {setupBody}
        </main>
      </div>
    );
  }

  const running = run !== null && !run.done;
  const change = changeRef.current;
  const nav: {
    screen: Screen;
    label: string;
    icon: ReactNode;
    action: () => void;
  }[] = [
    {
      screen: "home",
      label: "Home",
      icon: <HomeIcon />,
      action: () => go("home"),
    },
    {
      screen: "findings",
      label: "Reviews",
      icon: <ReviewsIcon />,
      action: openFindings,
    },
    {
      screen: "codebase",
      label: "Codebase",
      icon: <CodebaseIcon />,
      action: () => go("codebase"),
    },
    {
      screen: "setup",
      label: "Setup",
      icon: <SetupIcon />,
      action: () => go("setup"),
    },
    {
      screen: "doctor",
      label: "Doctor",
      icon: <DoctorIcon />,
      action: () => go("doctor"),
    },
    {
      screen: "settings",
      label: "Settings",
      icon: <SettingsIcon />,
      action: () => go("settings"),
    },
  ];

  const commands: SearchCommand[] = nav.map((item) => ({
    label: item.label,
    icon: item.icon,
    run: item.action,
  }));
  if (running) {
    commands.unshift({
      label: "Watch the review",
      icon: <RunningIcon />,
      run: () => setScreen("review"),
    });
  } else if (home?.ready) {
    commands.unshift({
      label: "Review this branch",
      icon: <PlayIcon />,
      run: () => go("start"),
    });
  }

  let reviewRow = null;
  if (run) {
    const end = endOf(run);
    const progress = readEvents(run.events, run.plan, end);
    const { unit } = progress;
    const result = run.result?.review ? verdict(run.result.review).word : "";
    reviewRow = (
      <button
        type="button"
        key="review"
        className={running ? "live-row is-running" : "live-row"}
        aria-current={screen === "review" ? "page" : undefined}
        onClick={() => setScreen("review")}
      >
        <ProgressRing
          value={
            unit
              ? unit.units_done / Math.max(unit.units, 1)
              : progress.passed / Math.max(progress.steps.length, 1)
          }
          running={running}
        />
        <span className="live-text">
          <span className="live-title">
            {running ? "Review running" : "Latest review"}
          </span>
          <span className="live-detail">
            {running
              ? unit
                ? `${unit.units_done} of ${unit.units} units`
                : `${progress.passed} of ${progress.steps.length} steps`
              : result || "Did not run"}
          </span>
        </span>
      </button>
    );
  }

  // The message being answered, or an answer not looked at yet.
  const { latest } = talk;
  let turnRow = null;
  if (latest && (!latest.result || latest.id !== talk.seen)) {
    const { record_id: id, finding: identity } = latest.request;
    const about =
      shown?.recordId === id
        ? shown.review.findings.find((item) => item.identity === identity)
        : undefined;
    const record = home?.history.find((item) => item.id === id);
    let icon = <RunningIcon />;
    let words = "Checker answering";
    if (latest.result?.turn) {
      icon = <CheckIcon />;
      words = "Checker answered";
    } else if (latest.result) {
      icon = <AlertIcon />;
      words = "No answer";
    }
    turnRow = (
      <button
        type="button"
        key="turn"
        className="live-row"
        onClick={() => openTurn(latest)}
      >
        {icon}
        <span className="live-text">
          <span className="live-title">{words}</span>
          <span className="live-detail">
            {about
              ? location(about)
              : record &&
                (record.review.branch || recordedWhen(record.recorded_at))}
          </span>
        </span>
      </button>
    );
  }

  // The question being answered, or one that ended and was not looked at yet.
  const asked = asking.latest;
  let questionRow = null;
  if (asked && (!asked.result || asked.id !== asking.seen)) {
    let icon = <RunningIcon />;
    let words = "Answering";
    if (asked.result?.turn) {
      icon = <CheckIcon />;
      words = "Question answered";
    } else if (asked.result) {
      icon = <AlertIcon />;
      words = "No answer";
    }
    questionRow = (
      <button
        type="button"
        key="question"
        className="live-row"
        onClick={() => {
          asking.open(threadOf(asked));
          setCodebaseView("ask");
          go("codebase");
        }}
      >
        {icon}
        <span className="live-text">
          <span className="live-title">{words}</span>
          <span className="live-detail">{asked.request.question}</span>
        </span>
      </button>
    );
  }

  // The summary being written, or one that ended and was not looked at yet.
  const written = summaries.writes.current;
  let summaryRow = null;
  if (written && (!written.result || written.id !== summaries.seen)) {
    let icon = <RunningIcon />;
    let words = "Writing the summary";
    if (written.result?.code === 0) {
      icon = <CheckIcon />;
      words = "Summary written";
    } else if (written.result) {
      icon = <AlertIcon />;
      words = "No new summary";
    }
    summaryRow = (
      <button
        type="button"
        key="summary"
        className="live-row"
        onClick={() => {
          setCodebaseView("summary");
          go("codebase");
        }}
      >
        {icon}
        <span className="live-text">
          <span className="live-title">{words}</span>
          <span className="live-detail">Codebase summary</span>
        </span>
      </button>
    );
  }

  let body;
  switch (screen) {
    case "codebase":
      body = (
        <Codebase
          view={codebaseView}
          onView={setCodebaseView}
          asking={asking}
          summaries={summaries}
          home={home}
          fail={fail}
        />
      );
      break;
    case "start":
      body = home ? (
        <StartReview
          home={home}
          busy={starting}
          problem={startProblem}
          conflict={conflict}
          estimates={estimates}
          draft={draft}
          onStartCodebase={startCodebase}
          onBack={() => go("home")}
          onStart={start}
          onWatch={watchCurrent}
        />
      ) : (
        <div className="page">
          <Skeleton label="Loading" lines={3} />
        </div>
      );
      break;
    case "review":
      body = run ? (
        <ReviewProgress
          run={run}
          change={change}
          onHome={() => go("home")}
          onStop={stop}
          onEstimate={() => estimateAgain(run.codebase)}
          onFindings={() => {
            if (run.result) {
              showResult(run.result);
            }
            setScreen("findings");
          }}
        />
      ) : (
        <div className="page">
          <p className="muted">No review is running.</p>
        </div>
      );
      break;
    case "findings":
      body =
        opening && opening.problem !== "" ? (
          <div className="page">
            <h1 className="title">Reviews</h1>
            <ErrorCard
              message={opening.problem}
              retry={() => openRecord(opening.id, opening.target)}
            />
          </div>
        ) : opening || (!shown && (newest || (!home && homeError === ""))) ? (
          <div className="page">
            <h1 className="title">Reviews</h1>
            <Skeleton label="Loading the reviews" lines={3} />
          </div>
        ) : (
          <Findings
            shown={shown}
            target={target}
            home={home}
            talk={talk}
            onOpenTurn={openTurn}
            onHome={() => go("home")}
            onUnauthorized={onUnauthorized}
            onIgnored={refresh}
            onContinue={estimateRest}
          />
        );
      break;
    case "doctor":
      body = (
        <Doctor
          sections={doctor}
          error={doctorError}
          checking={checking}
          onRun={() => loadDoctor()}
        />
      );
      break;
    case "setup":
      body = setupBody;
      break;
    case "settings":
      body = (
        <Settings
          home={home}
          onChanged={refresh}
          onUnauthorized={onUnauthorized}
        />
      );
      break;
    default:
      body = (
        <HomeScreen
          home={home}
          error={homeError}
          running={running}
          settingUp={setup.state !== null}
          notice={setupNotice}
          doctor={doctorError === "" ? doctor : null}
          checking={checking}
          onRetry={loadHome}
          onStart={() => go("start")}
          onWatch={() => setScreen("review")}
          onOpen={(record) => openRecord(record.id)}
          onDoctor={() => go("doctor")}
          onChangeSetup={openSetup}
        />
      );
  }

  return (
    <div className="app">
      <a
        className="skip-link"
        href="#main"
        onClick={(event) => {
          // The address stays as it is: a fragment in it would be read as
          // the key when the page loads again.
          event.preventDefault();
          mainRef.current?.focus();
        }}
      >
        Skip to content
      </a>
      <header className="sidebar">
        <div className="sidebar-head">
          <p className="brand">
            <Mark /> Da Yu
          </p>
          {home && <p className="sidebar-repo">{home.title}</p>}
        </div>
        <button
          type="button"
          className="search-button"
          aria-label="Search reviews, findings and commands"
          aria-haspopup="dialog"
          aria-keyshortcuts={
            modifierName() === "Cmd" ? "Meta+K /" : "Control+K /"
          }
          onClick={() => setSearching(true)}
        >
          <SearchIcon />
          <span className="search-label">Search</span>
          <kbd>{modifierName()} K</kbd>
        </button>
        {running
          ? [reviewRow, turnRow, questionRow, summaryRow]
          : [turnRow, questionRow, summaryRow, reviewRow]}
        <nav aria-label="Main" className="nav">
          <ul>
            {nav.map((item) => (
              <li key={item.screen}>
                <button
                  type="button"
                  className="nav-item"
                  aria-current={
                    screen === item.screen ||
                    (item.screen === "home" && screen === "start")
                      ? "page"
                      : undefined
                  }
                  onClick={item.action}
                >
                  {item.icon}
                  <span>{item.label}</span>
                </button>
              </li>
            ))}
          </ul>
        </nav>
      </header>
      <main
        id="main"
        ref={mainRef}
        tabIndex={-1}
        className={
          screen === "findings" && shown && !opening ? "main main-wide" : "main"
        }
      >
        {body}
      </main>
      {searching && (
        <SearchDialog
          commands={commands}
          history={home?.history ?? null}
          error={homeError !== ""}
          onSearch={search}
          onOpen={openFound}
          onClose={() => setSearching(false)}
        />
      )}
    </div>
  );
}
