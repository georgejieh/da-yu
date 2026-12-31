import { useCallback, useEffect, useRef, useState } from "react";
import {
  askQuestion,
  cancelQuestion,
  errorText,
  getConversation,
  listConversations,
  listQuestions,
  readQuestion,
} from "./api";
import { useJob } from "./jobs";
import type {
  Conversation,
  ConversationSummary,
  Question,
  QuestionTurn,
} from "./types";

// newThread is the thread of questions that start a conversation, and of
// answers that were not saved in one.
export const newThread = "";

// threadOf is the conversation a question of this session belongs to, or
// newThread.
export function threadOf({ request, result }: Question): string {
  return (
    (result?.kept ? result.conversation : request.conversation) ?? newThread
  );
}

export interface AnsweredQuestion extends QuestionTurn {
  kept: boolean;
}

// answersOf is the answered questions of a thread: the turns kept in its
// conversation, and those of this session that it does not hold.
export function answersOf(
  thread: string,
  conversation: Conversation | undefined,
  session: Question[],
): AnsweredQuestion[] {
  const kept = conversation?.id === thread ? conversation.turns : [];
  const known = new Set(kept.map((turn) => turn.run_id));
  return [
    ...kept.map((turn) => ({ ...turn, kept: true })),
    ...session.flatMap((question) => {
      const turn = question.result?.turn;
      return turn && threadOf(question) === thread && !known.has(turn.run_id)
        ? [{ ...turn, kept: question.result?.kept ?? false }]
        : [];
    }),
  ].sort((one, two) => Date.parse(one.at) - Date.parse(two.at));
}

// Asking is the questions of this session and the conversations of the
// checkout, with the thread on the screen.
export interface Asking {
  questions: Question[];
  latest: Question | undefined;
  running: Question | undefined;
  // seen is the latest ended question whose end was shown.
  seen: string;
  // lost is set while yu ui cannot be reached.
  lost: boolean;
  sending: boolean;
  // failure says why a question could not be sent, in the thread it is of.
  failure: { thread: string; text: string };
  drafts: Record<string, string>;
  thread: string;
  conversations: ConversationSummary[] | undefined;
  listProblem: string;
  conversation: Conversation | undefined;
  // problem says why the conversation of the thread cannot be shown.
  problem: string;
  setDraft: (thread: string, text: string) => void;
  open: (thread: string) => void;
  send: (question: string) => void;
  stop: (id: string) => void;
  see: (id: string) => void;
  // load reads the conversations again.
  load: () => void;
}

// useQuestions follows the questions of this session: it reads them when the
// page loads, waits for the one being answered, and puts a question that got
// no answer back in its box. onEnded runs when a question has ended.
export function useQuestions(
  enabled: boolean,
  fail: (error: unknown) => boolean,
  onEnded: () => void,
): Asking {
  const [questions, setQuestions] = useState<Question[]>([]);
  const [seen, setSeen] = useState("");
  const [lost, setLost] = useState(false);
  const [sending, setSending] = useState(false);
  const [failure, setFailure] = useState({ thread: newThread, text: "" });
  const [drafts, setDrafts] = useState<Record<string, string>>({});
  const [thread, setThread] = useState(newThread);
  const [conversations, setConversations] = useState<ConversationSummary[]>();
  const [listProblem, setListProblem] = useState("");
  const [conversation, setConversation] = useState<Conversation>();
  const [problem, setProblem] = useState("");
  const [reads, setReads] = useState(0);
  // busy is set from a send until its question has ended, so that a second
  // press sends nothing.
  const busy = useRef(false);

  const setDraft = useCallback(
    (key: string, text: string) =>
      setDrafts((all) => ({ ...all, [key]: text })),
    [],
  );

  // restore puts a question without an answer back in its box.
  const restore = useCallback((question: Question) => {
    if (question.result && !question.result.turn) {
      const key = threadOf(question);
      setDrafts((all) =>
        all[key] ? all : { ...all, [key]: question.request.question },
      );
    }
  }, []);

  const loaded = useRef(false);
  const refresh = useCallback(() => {
    listQuestions().then(
      (list) => {
        setQuestions((all) =>
          [
            ...all,
            ...list.filter(({ id }) => !all.some((item) => item.id === id)),
          ].sort(
            (one, two) =>
              Date.parse(one.started_at) - Date.parse(two.started_at),
          ),
        );
        const last = list[list.length - 1];
        if (!loaded.current && last) {
          restore(last);
          setThread((shown) => (shown === newThread ? threadOf(last) : shown));
          // What had ended when the page loaded is not news.
          if (last.result) {
            setSeen(last.id);
          }
        }
        loaded.current = true;
      },
      (error: unknown) => {
        fail(error);
      },
    );
  }, [fail, restore]);

  useEffect(() => {
    if (enabled) {
      refresh();
    }
  }, [enabled, refresh]);

  const load = useCallback(() => {
    setListProblem("");
    setReads((count) => count + 1);
    listConversations().then(setConversations, (error: unknown) => {
      if (!fail(error)) {
        setListProblem(errorText(error));
      }
    });
  }, [fail]);

  useEffect(() => {
    if (thread === newThread || reads === 0) {
      return undefined;
    }
    let left = false;
    setProblem("");
    getConversation(thread).then(
      (answer) => {
        if (!left) {
          setConversation(answer);
        }
      },
      (error: unknown) => {
        if (!left && !fail(error)) {
          setProblem(errorText(error));
        }
      },
    );
    return () => {
      left = true;
    };
  }, [thread, reads, fail]);

  const running = questions.find((question) => !question.result);
  const ended = (question: Question) => {
    busy.current = false;
    restore(question);
    // A new conversation takes the place of the thread that started it.
    setThread((shown) =>
      shown === (question.request.conversation ?? newThread)
        ? threadOf(question)
        : shown,
    );
    load();
    onEnded();
  };
  const update = (next: Question) => {
    setQuestions((all) =>
      all.map((question) => (question.id === next.id ? next : question)),
    );
    if (next.result) {
      ended(next);
    }
  };
  useJob(running?.id ?? "", readQuestion, {
    fail,
    onLost: setLost,
    onState: update,
    onGone: () => {
      if (running) {
        update({
          ...running,
          result: {
            code: 1,
            problem: "yu ui no longer knows this question.",
            requests: 0,
            cost_micro_usd: 0,
            cost_known: false,
          },
        });
      }
    },
  });

  const send = (question: string) => {
    if (busy.current) {
      return;
    }
    busy.current = true;
    setSending(true);
    setFailure({ thread, text: "" });
    askQuestion({
      question,
      ...(thread === newThread ? {} : { conversation: thread }),
    })
      .then(
        (started) => {
          setQuestions((all) => [
            ...all.filter(({ id }) => id !== started.id),
            started,
          ]);
          setDraft(thread, "");
        },
        (error: unknown) => {
          busy.current = false;
          if (!fail(error)) {
            setFailure({ thread, text: errorText(error) });
            refresh();
          }
        },
      )
      .finally(() => setSending(false));
  };

  const stop = (id: string) => {
    const mark = (stopping: boolean) =>
      setQuestions((all) =>
        all.map((question) =>
          question.id === id && !question.result
            ? { ...question, stopping }
            : question,
        ),
      );
    mark(true);
    cancelQuestion(id).catch((error: unknown) => {
      fail(error);
      mark(false);
    });
  };

  return {
    questions,
    latest: questions[questions.length - 1],
    running,
    seen,
    lost,
    sending,
    failure,
    drafts,
    thread,
    conversations,
    listProblem,
    conversation,
    problem,
    setDraft,
    open: setThread,
    send,
    stop,
    see: setSeen,
    load,
  };
}
