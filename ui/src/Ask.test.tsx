import { act, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { takeToken } from "./api";
import { App } from "./App";
import type {
  Conversation,
  Home,
  Question,
  QuestionRequest,
  QuestionResult,
  QuestionTurn,
} from "./types";

const hostile = "<img src=x onerror=alert(1)>";
const commit = "4c1d2e9".padEnd(40, "0");
const one = "q-0123456789abcdef";
const two = "q-fedcba9876543210";

const home: Home = {
  title: "~/src/ledger",
  ready: true,
  checks: "denied",
  change: "main",
  review_choice: { problem: "nothing to review", kinds: [] },
  rows: [{ label: "Runs on", value: "OpenRouter", state: "ok" }],
  history: [],
};

let runs = 0;

function turn(
  question: string,
  rest: Partial<QuestionTurn> = {},
): QuestionTurn {
  runs++;
  return {
    at: new Date(Date.UTC(2026, 11, 30, 8, 0, runs)).toISOString(),
    commit,
    question,
    statements: [
      {
        text: "In the server.",
        cites: [
          { kind: "file", path: "web/server.go", start_line: 2, end_line: 3 },
        ],
      },
      { text: "It is compared in constant time.", cites: [], uncited: true },
    ],
    run_id: `question-${runs}`,
    details: ["Describes commit 4c1d2e9.", "Cost: $0.004."],
    ...rest,
  };
}

interface Server {
  conversations: Conversation[];
  // running is the question being answered when the page loads.
  running?: QuestionRequest;
  // refusal answers the next question sent, in place of starting it.
  refusal?: { status: number; body: unknown };
}

// serve answers the page as yu ui does. A question is answered when end is
// called with its result.
function serve(server: Server) {
  const posts: { path: string; body: unknown }[] = [];
  const reads: string[] = [];
  const questions: Question[] = [];
  let ended: (() => void) | undefined;
  const begin = (request: QuestionRequest) => {
    const question: Question = {
      id: String(questions.length).padStart(16, "0"),
      request,
      started_at: new Date(1e12 + questions.length * 1000).toISOString(),
    };
    questions.push(question);
    return question;
  };
  if (server.running) {
    begin(server.running);
  }
  const answer = async (method: string, path: string): Promise<unknown> => {
    const question = questions.find(({ id }) => path.includes(id));
    if (path.startsWith("/api/source")) {
      return { lines: ["one", "two", "three", "four", "five"] };
    }
    if (path.startsWith("/api/conversations/")) {
      return server.conversations.find(({ id }) => path.endsWith(id));
    }
    if (question && method === "GET") {
      if (!question.result) {
        await new Promise<void>((resolve) => {
          ended = resolve;
        });
      }
      return { ...question };
    }
    return {
      "/api/home": home,
      "/api/doctor": [],
      "/api/reviews/current": { id: "" },
      "/api/discussions": { turns: [] },
      "/api/codebase/estimates": { estimates: [] },
      "/api/codebase/summary/estimates": { estimates: [] },
      "/api/codebase/summary/writes": { writes: [] },
      "/api/questions": { questions: questions.map((item) => ({ ...item })) },
      "/api/conversations": {
        conversations: server.conversations.map(({ id, turns }) => ({
          id,
          asked_at: turns[turns.length - 1]!.at,
          first_question: turns[0]!.question,
          turns: turns.length,
        })),
      },
    }[path.split("?")[0]!];
  };
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init: RequestInit = {}) => {
      const path = String(input);
      const method = init.method ?? "GET";
      let status = 200;
      let body: unknown;
      if (method === "POST") {
        const sent = init.body ? JSON.parse(String(init.body)) : undefined;
        posts.push({ path, body: sent });
        if (path === "/api/questions") {
          const refusal = server.refusal;
          server.refusal = undefined;
          status = refusal?.status ?? 201;
          body = refusal?.body ?? { ...begin(sent as QuestionRequest) };
        } else {
          status = 202;
          body = { canceling: true };
        }
      } else {
        reads.push(path);
        body = await answer(method, path);
        if (body === undefined) {
          status = 404;
          body = { error: "no conversation" };
        }
      }
      return {
        ok: status < 300,
        status,
        json: async () => body,
      } as Response;
    }),
  );
  return {
    posts,
    reads,
    asked: () => posts.filter(({ path }) => path === "/api/questions"),
    begin,
    end: (result: Partial<QuestionResult> & { code: number }) => {
      questions[questions.length - 1]!.result = {
        requests: 0,
        cost_micro_usd: 0,
        cost_known: true,
        ...result,
      };
      ended?.();
    },
  };
}

async function openAsk() {
  render(<App hasToken />);
  fireEvent.click(await screen.findByRole("button", { name: "Codebase" }));
  await screen.findByRole("heading", { name: "Ask about the codebase" });
  return screen.getByRole<HTMLTextAreaElement>("textbox");
}

const askButton = () => screen.getByRole("button", { name: "Ask" });
const conversations = () =>
  within(screen.getByRole("navigation", { name: "Conversations" }));
const log = () => within(screen.getByRole("log"));

beforeEach(() => {
  window.sessionStorage.clear();
  window.history.replaceState(null, "", `/#token=${"ab".repeat(32)}`);
  takeToken();
});
afterEach(() => vi.unstubAllGlobals());

describe("asking about the codebase", () => {
  it("says what a question sends, and sends nothing before Ask", async () => {
    const server = serve({ conversations: [] });
    const box = await openAsk();
    expect(
      screen.getByText(/one request to the finder model on OpenRouter/),
    ).toHaveTextContent(
      "There is no estimate: the cost shows with the answer. Nothing is sent when an API key is at its spending limit.",
    );
    expect(askButton()).toBeDisabled();
    fireEvent.change(box, { target: { value: "x".repeat(2049) } });
    expect(askButton()).toBeDisabled();
    fireEvent.change(box, { target: { value: " Where is it? " } });
    fireEvent.keyDown(box, { key: "Enter" });
    expect(server.asked()).toEqual([]);
    fireEvent.click(askButton());
    await screen.findByText("Answering", { selector: ".chat-verdict span" });
    expect(server.asked()).toEqual([
      { path: "/api/questions", body: { question: "Where is it?" } },
    ]);
  });

  it("sends a question once on a double click and a held key", async () => {
    const server = serve({ conversations: [] });
    const box = await openAsk();
    fireEvent.change(box, { target: { value: "Where is it?" } });
    const form = box.closest("form")!;
    // Both reach the page before it draws the first one.
    act(() => {
      fireEvent.submit(form);
      fireEvent.submit(form);
    });
    fireEvent.keyDown(box, { key: "Enter", ctrlKey: true });
    const stop = await screen.findByRole("button", { name: "Stop the answer" });
    fireEvent.click(stop, { detail: 2 });
    expect(server.posts).toHaveLength(1);

    // The question comes back into the box, and a key still held sends it no
    // more.
    server.end({ code: 3, problem: "the provider did not answer." });
    await screen.findByText("The provider did not answer.");
    expect(box).toHaveValue("Where is it?");
    fireEvent.keyDown(box, { key: "Enter", ctrlKey: true, repeat: true });
    expect(server.asked()).toHaveLength(1);
    fireEvent.keyDown(box, { key: "Enter", ctrlKey: true });
    await screen.findByRole("button", { name: "Stop the answer" });
    expect(server.asked()).toHaveLength(2);
  });

  it("shows the answer, its sources and its cost, and goes on with its conversation", async () => {
    const data: Server = { conversations: [] };
    const server = serve(data);
    const box = await openAsk();
    fireEvent.change(box, { target: { value: hostile } });
    fireEvent.click(askButton());
    await screen.findByRole("button", { name: "Stop the answer" });
    const answered = turn(hostile);
    data.conversations = [{ id: one, turns: [answered] }];
    server.end({ code: 0, conversation: one, kept: true, turn: answered });

    expect(await log().findByText("In the server.")).toBeVisible();
    expect(log().getByText(hostile)).toBeVisible();
    expect(document.querySelector("img, .chat-log a")).toBeNull();
    expect(
      log().getByText("It is compared in constant time.").closest("p"),
    ).toHaveTextContent("Not cited: It is compared in constant time.");
    expect(log().getByText("Cost: $0.004.")).toBeVisible();
    expect(
      (
        await conversations().findByText("1 question", { exact: false })
      ).closest("button"),
    ).toHaveAttribute("aria-current", "true");

    const cite = log().getByRole("button", { name: "web/server.go:2-3" });
    fireEvent.click(cite);
    const code = await log().findByRole("region", {
      name: "Code of web/server.go",
    });
    expect(server.reads).toContain(
      `/api/source?commit=${commit}&path=web%2Fserver.go`,
    );
    expect(
      Array.from(code.querySelectorAll(".is-hit .code-text")).map(
        (line) => line.textContent,
      ),
    ).toEqual(["two", "three"]);
    expect(log().getByText(/At 4c1d2e9/)).toBeVisible();
    fireEvent.click(cite);
    expect(
      log().queryByRole("region", { name: "Code of web/server.go" }),
    ).toBeNull();

    fireEvent.change(box, { target: { value: "Who calls it?" } });
    fireEvent.click(askButton());
    await screen.findByRole("button", { name: "Stop the answer" });
    expect(server.asked()[1]!.body).toEqual({
      question: "Who calls it?",
      conversation: one,
    });
  });

  it("opens a kept conversation, and New starts another one", async () => {
    const server = serve({
      conversations: [
        { id: two, turns: [turn("Newer?"), turn("And then?")] },
        {
          id: one,
          turns: [
            turn("Older?", {
              statements: [
                {
                  text: "By a rule.",
                  cites: [
                    { kind: "boundary_rule", label: "web never calls db" },
                    {
                      kind: "breach",
                      label: "web to db",
                      path: "web/db.go",
                      start_line: 4,
                      end_line: 4,
                    },
                  ],
                },
              ],
            }),
          ],
        },
      ],
    });
    const box = await openAsk();
    fireEvent.click(await conversations().findByText("Newer?"));
    expect(await log().findByText("And then?")).toBeVisible();
    fireEvent.click(conversations().getByText("Older?"));
    expect(
      await log().findByText("boundary rule web never calls db"),
    ).toBeVisible();
    expect(
      log().getByRole("button", { name: "web/db.go:4" }).closest("li"),
    ).toHaveTextContent("breach web to db at web/db.go:4");
    expect(log().queryByText("And then?")).toBeNull();
    fireEvent.click(conversations().getByRole("button", { name: "New" }));
    expect(log().queryByText("Older?")).toBeNull();
    fireEvent.change(box, { target: { value: "Fresh?" } });
    fireEvent.click(askButton());
    await screen.findByRole("button", { name: "Stop the answer" });
    expect(server.asked()[0]!.body).toEqual({ question: "Fresh?" });
  });

  it("says why nothing was sent, with the next command", async () => {
    const server = serve({ conversations: [] });
    const box = await openAsk();
    fireEvent.change(box, { target: { value: "Where?" } });
    fireEvent.click(askButton());
    await screen.findByRole("button", { name: "Stop the answer" });
    server.end({
      code: 3,
      problem:
        "an API key of this setup is at its spending limit. Nothing was sent.",
      hint: "yu usage",
    });
    expect(await screen.findByText("No answer")).toBeVisible();
    expect(
      screen.getByText(/^An API key of this setup is at its spending limit/),
    ).toBeVisible();
    expect(screen.getByText("yu usage")).toBeVisible();
    expect(box).toHaveValue("Where?");
  });

  it("says what a question without an answer cost", async () => {
    const server = serve({ conversations: [] });
    const box = await openAsk();
    fireEvent.change(box, { target: { value: "Where?" } });
    fireEvent.click(askButton());
    await screen.findByRole("button", { name: "Stop the answer" });
    server.end({
      code: 1,
      problem: "the question was stopped.",
      requests: 1,
      cost_micro_usd: 4_000,
      cost_known: false,
    });
    await screen.findByText("The question was stopped.");
    screen.getByText("1 request was sent and cost at most $0.01.");
  });

  it("keeps an answer that was not saved on the screen, and says so", async () => {
    const kept = turn("Older?");
    const server = serve({ conversations: [{ id: one, turns: [kept] }] });
    const box = await openAsk();
    fireEvent.click(await conversations().findByText("Older?"));
    await log().findByText("In the server.");
    fireEvent.change(box, { target: { value: "Who?" } });
    fireEvent.click(askButton());
    await screen.findByRole("button", { name: "Stop the answer" });
    server.end({
      code: 1,
      conversation: one,
      problem: "the answer was not saved. Its cost still counts.",
      turn: turn("Who?", {
        statements: [{ text: "Nobody.", cites: [], uncited: true }],
      }),
    });
    expect(await screen.findByText("The answer was not saved")).toBeVisible();
    expect(log().getByText("Nobody.")).toBeVisible();
    expect(log().getAllByText("Not saved in a conversation")).toHaveLength(1);
    expect(box).toHaveValue("");
  });

  it("shows another window's question when one is being answered already", async () => {
    const data: Server = { conversations: [{ id: one, turns: [turn("A?")] }] };
    const server = serve(data);
    const box = await openAsk();
    server.begin({ question: "From another window?", conversation: one });
    data.refusal = {
      status: 409,
      body: { error: "another question is being answered" },
    };
    fireEvent.change(box, { target: { value: "Mine?" } });
    fireEvent.click(askButton());
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Another question is being answered",
    );
    expect(box).toHaveValue("Mine?");
    fireEvent.click(await screen.findByRole("button", { name: "Show it" }));
    expect(await log().findByText("From another window?")).toBeVisible();
    expect(server.asked()).toHaveLength(1);
  });

  it("goes on with a question after a reload, and stops it", async () => {
    const data: Server = {
      conversations: [{ id: one, turns: [turn("A?")] }],
      running: { question: "Still there?", conversation: one },
    };
    const server = serve(data);
    render(<App hasToken />);
    fireEvent.click(
      await screen.findByRole("button", { name: /Answering.*Still there\?/ }),
    );
    expect(await log().findByText("Still there?")).toBeVisible();
    fireEvent.click(screen.getByRole("button", { name: "Stop the answer" }));
    expect(screen.getByRole("button", { name: "Stopping…" })).toBeDisabled();
    expect(server.posts).toEqual([
      { path: "/api/questions/0000000000000000/cancel", body: undefined },
    ]);
    server.end({ code: 1, problem: "the question was stopped." });
    expect(await screen.findByText("The question was stopped.")).toBeVisible();
    expect(screen.getByRole("textbox")).toHaveValue("Still there?");
  });

  it("says when a conversation cannot be read", async () => {
    const data: Server = { conversations: [{ id: one, turns: [turn("A?")] }] };
    serve(data);
    await openAsk();
    const item = await conversations().findByText("A?");
    data.conversations = [];
    fireEvent.click(item);
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "No conversation",
    );
    expect(screen.getByRole("button", { name: "Try again" })).toBeVisible();
  });
});
