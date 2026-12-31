import { useEffect, useId, useRef } from "react";
import {
  duration,
  modifierName,
  plural,
  recordedWhen,
  sentence,
  sentText,
} from "./format";
import { AlertIcon, RunningIcon } from "./Icons";
import { Commands, ErrorCard, Skeleton } from "./parts";
import {
  answersOf,
  newThread,
  threadOf,
  type AnsweredQuestion,
  type Asking,
} from "./questions";
import { useNow } from "./ReviewProgress";
import { Statement } from "./Statement";
import { Summary } from "./Summary";
import type { Summaries } from "./summaries";
import { maxMessageBytes, messageBytes } from "./turns";
import type { Home, Question } from "./types";

function Asked({ question }: { question: string }) {
  return (
    <div className="chat-asked">
      <p className="caption">You</p>
      <p className="chat-message prewrap">{question}</p>
    </div>
  );
}

function Answered({
  turn,
  fail,
}: {
  turn: AnsweredQuestion;
  fail: (error: unknown) => boolean;
}) {
  return (
    <div className="chat-answer answer">
      <p className="caption">Finder model</p>
      {turn.statements.length === 0 ? (
        <p>The answer kept no statement.</p>
      ) : (
        <ul className="statements">
          {turn.statements.map((statement, index) => (
            <Statement
              key={index}
              statement={statement}
              commit={turn.commit}
              fail={fail}
            />
          ))}
        </ul>
      )}
      <div className="answer-details">
        {turn.details?.map((line, index) => (
          <p key={index} className="caption">
            {line}
          </p>
        ))}
      </div>
      {!turn.kept && (
        <p className="chat-verdict tone-medium">
          <AlertIcon />
          <span>Not saved in a conversation</span>
        </p>
      )}
    </div>
  );
}

function Waiting({ question }: { question: Question }) {
  const now = useNow(true);
  const seconds = Math.max((now - Date.parse(question.started_at)) / 1000, 0);
  return (
    <div className="chat-answer">
      <p className="caption">Finder model</p>
      <p className="chat-verdict tone-muted">
        <RunningIcon />
        <span>{question.stopping ? "Stopping" : "Answering"}</span>
        <span className="numeric" aria-hidden="true">
          {duration(seconds)}
        </span>
      </p>
    </div>
  );
}

function Conversations({ asking }: { asking: Asking }) {
  const { conversations = [], thread, open } = asking;
  return (
    <nav className="card list-card asked" aria-label="Conversations">
      <div className="section-head">
        <h2 className="label">Conversations</h2>
        <button
          type="button"
          className="button button-small"
          disabled={thread === newThread}
          onClick={() => open(newThread)}
        >
          New
        </button>
      </div>
      {asking.listProblem !== "" ? (
        <p className="caption tone-high" role="alert">
          {sentence(asking.listProblem)}
        </p>
      ) : asking.conversations === undefined ? (
        <Skeleton label="Loading the conversations" lines={2} />
      ) : conversations.length === 0 ? (
        <p className="caption">None yet. The newest 20 are kept.</p>
      ) : (
        <ul>
          {conversations.map((item) => (
            <li key={item.id}>
              <button
                type="button"
                className="nav-item asked-item"
                aria-current={item.id === thread ? "true" : undefined}
                onClick={() => open(item.id)}
              >
                <span className="asked-question">{item.first_question}</span>
                <span className="caption">
                  {recordedWhen(item.asked_at)} ·{" "}
                  {plural(item.turns, "question", "questions")}
                </span>
              </button>
            </li>
          ))}
        </ul>
      )}
    </nav>
  );
}

// Ask is the place to ask questions about the code. Questions, answers and
// citations show as plain text.
function Ask({
  asking,
  home,
  fail,
}: {
  asking: Asking;
  home: Home | null;
  fail: (error: unknown) => boolean;
}) {
  const questionId = useId();
  const sentId = useId();
  const countId = useId();
  const box = useRef<HTMLTextAreaElement>(null);
  const log = useRef<HTMLDivElement>(null);
  const { thread, latest, running, see, load } = asking;
  const answers = answersOf(thread, asking.conversation, asking.questions);
  const pending = running && threadOf(running) === thread ? running : undefined;
  const last =
    !pending && latest?.result && threadOf(latest) === thread
      ? latest
      : undefined;
  const draft = asking.drafts[thread] ?? "";
  const size = messageBytes(draft);
  const tooLong = size > maxMessageBytes;
  const ready = size > 0 && !tooLong && !running && !asking.sending;
  const failure = asking.failure.thread === thread ? asking.failure.text : "";
  const destination = home?.rows.find((row) => row.label === "Runs on")?.value;
  const loading =
    thread !== newThread &&
    asking.conversation?.id !== thread &&
    asking.problem === "";

  useEffect(load, [load]);

  const ended = last?.id ?? "";
  useEffect(() => {
    if (ended !== "") {
      see(ended);
    }
  }, [ended, see]);

  // A question on its way and its end scroll into view.
  const moved = pending?.id ?? ended;
  useEffect(() => {
    if (moved !== "") {
      log.current?.lastElementChild?.scrollIntoView?.({ block: "nearest" });
    }
  }, [moved, thread]);

  const send = () => {
    if (ready) {
      box.current?.focus({ preventScroll: true });
      asking.send(draft.trim());
    }
  };

  return (
    <div className="ask-layout">
      <Conversations asking={asking} />
      <section className="card ask" aria-label="Conversation">
        <div
          className="chat-log ask-log"
          role="log"
          aria-label="Questions and answers"
          ref={log}
        >
          {loading && answers.length === 0 && (
            <Skeleton label="Loading the conversation" />
          )}
          {thread !== newThread && asking.problem !== "" && (
            <ErrorCard message={asking.problem} retry={load} />
          )}
          {answers.map((turn) => (
            <div className="chat-turn" key={turn.run_id}>
              <Asked question={turn.question} />
              <Answered turn={turn} fail={fail} />
            </div>
          ))}
          {pending && (
            <div className="chat-turn">
              <Asked question={pending.request.question} />
              <Waiting question={pending} />
            </div>
          )}
          {last?.result?.notices?.map((notice, index) => (
            <p className="caption" key={index}>
              {notice}
            </p>
          ))}
          {last?.result?.problem && (
            <div className="callout tone-box-high" role="alert">
              <p className="callout-title">
                {last.result.turn ? "The answer was not saved" : "No answer"}
              </p>
              <p>{sentence(last.result.problem)}</p>
              {!last.result.turn && last.result.requests > 0 && (
                <p>{sentText(last.result)}</p>
              )}
              <Commands text={last.result.hint ?? ""} />
            </div>
          )}
          {thread === newThread &&
            answers.length === 0 &&
            !pending &&
            !last && (
              <p className="muted">
                Ask where something is, how it works or what uses it. A
                follow-up question sees the earlier ones of its conversation.
              </p>
            )}
        </div>

        <form
          className="chat-form ask-form"
          onSubmit={(event) => {
            event.preventDefault();
            send();
          }}
        >
          {pending && asking.lost && (
            <p className="callout tone-box-medium" role="status">
              Lost the connection to yu ui. Trying again.
            </p>
          )}
          {failure !== "" && (
            <p className="callout tone-box-high" role="alert">
              {sentence(failure)}
            </p>
          )}
          {running && !pending && (
            <div className="chat-other">
              <span className="caption">
                Another question is being answered.
              </span>
              <button
                type="button"
                className="link-button"
                onClick={() => asking.open(threadOf(running))}
              >
                Show it
              </button>
            </div>
          )}
          <div className="section-head">
            <label htmlFor={questionId} className="label">
              {thread === newThread ? "Your question" : "Follow-up question"}
            </label>
            <span
              id={countId}
              className={
                tooLong ? "caption numeric tone-high" : "caption numeric"
              }
            >
              {draft !== "" ? (
                `${size} of ${maxMessageBytes} bytes`
              ) : (
                <span className="keys-hint">
                  <kbd>{modifierName()}</kbd> <kbd>Enter</kbd> asks
                </span>
              )}
            </span>
          </div>
          <textarea
            id={questionId}
            className="note chat-box"
            rows={3}
            ref={box}
            readOnly={pending !== undefined || asking.sending}
            aria-invalid={tooLong || undefined}
            aria-describedby={`${countId} ${sentId}`}
            value={draft}
            onChange={(event) => asking.setDraft(thread, event.target.value)}
            onKeyDown={(event) => {
              if (event.key === "Enter" && (event.ctrlKey || event.metaKey)) {
                event.preventDefault();
                if (!event.repeat) {
                  send();
                }
              }
            }}
          />
          <p className="caption" id={sentId}>
            Each question is one request to the finder model
            {destination && ` on ${destination}`}, sent again only after an
            unusable answer or a rate limit. It holds your question, the earlier
            turns of its conversation, the codebase facts, the kept codebase
            summary and source excerpts, after a scan for secrets. There is no
            estimate: the cost shows with the answer. Nothing is sent when an
            API key is at its spending limit.
          </p>
          <div className="actions chat-actions">
            {pending ? (
              <button
                type="button"
                key="stop"
                className="button button-danger"
                disabled={pending.stopping}
                onClick={(event) => {
                  // The second click of a double click on Ask lands here.
                  if (event.detail < 2) {
                    box.current?.focus({ preventScroll: true });
                    asking.stop(pending.id);
                  }
                }}
              >
                {pending.stopping ? "Stopping…" : "Stop the answer"}
              </button>
            ) : (
              <button
                type="submit"
                key="ask"
                className="button button-primary"
                disabled={!ready}
              >
                Ask
              </button>
            )}
          </div>
        </form>
      </section>
    </div>
  );
}

export type CodebaseView = "ask" | "summary";

const views: Record<
  CodebaseView,
  { name: string; title: string; about: string }
> = {
  ask: {
    name: "Questions",
    title: "Ask about the codebase",
    about:
      "The finder model answers from the code at HEAD, and each statement shows the sources it cites.",
  },
  summary: {
    name: "Summary",
    title: "Codebase summary",
    about:
      "The finder model describes the codebase once, and later reviews and questions get its text.",
  },
};

// Codebase is what the models can say about the code: answers to questions
// and the kept summary.
export function Codebase({
  view,
  onView,
  asking,
  summaries,
  home,
  fail,
}: {
  view: CodebaseView;
  onView: (view: CodebaseView) => void;
  asking: Asking;
  summaries: Summaries;
  home: Home | null;
  fail: (error: unknown) => boolean;
}) {
  return (
    <div className="page">
      <div className="page-head page-head-split">
        <header className="page-head-text">
          <h1 className="title">{views[view].title}</h1>
          <p className="muted">{views[view].about}</p>
        </header>
        <div
          className="segmented codebase-views"
          role="group"
          aria-label="View"
        >
          {(["ask", "summary"] as const).map((name) => (
            <button
              type="button"
              key={name}
              className="segment"
              aria-pressed={view === name}
              onClick={() => onView(name)}
            >
              {views[name].name}
            </button>
          ))}
        </div>
      </div>
      {view === "ask" ? (
        <Ask asking={asking} home={home} fail={fail} />
      ) : (
        <Summary summaries={summaries} fail={fail} />
      )}
    </div>
  );
}
