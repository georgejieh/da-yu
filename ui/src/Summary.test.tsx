import { act, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { takeToken } from "./api";
import { App } from "./App";
import type {
  Home,
  SummaryEstimate,
  SummaryRequest,
  SummaryResult,
  SummaryView,
  SummaryWrite,
} from "./types";

const hostile = "<img src=x onerror=alert(1)>";
const commit = "4c1d2e9".padEnd(40, "0");

const home: Home = {
  title: "~/src/ledger",
  ready: true,
  checks: "denied",
  change: "main",
  review_choice: { problem: "nothing to review", kinds: [] },
  rows: [],
  history: [],
};

const none: SummaryView = {
  state: "none",
  sentence: "No summary is kept for HEAD or an earlier commit.",
  code: 0,
};
const used: SummaryView = {
  state: "used",
  sentence: "A review of HEAD gets this summary.",
  commit,
  model: "vendor/finder",
  written_at: "2026-12-30T08:00:00Z",
  files_changed_since: 1,
  details: ["Model text."],
  sections: [
    {
      title: "Overview",
      statements: [
        {
          text: `It keeps books. ${hostile}`,
          cites: [
            { kind: "file", path: "web/server.go", start_line: 2, end_line: 3 },
          ],
        },
      ],
    },
  ],
  code: 0,
};
const leftOut: SummaryView = {
  ...used,
  state: "left_out",
  reason: "modules_changed",
  sentence:
    "A review of HEAD gets no summary: the modules changed since 4c1d2e900000.",
};
const figures: SummaryEstimate = {
  id: "s1",
  commit,
  destination: "OpenRouter",
  scope: "One request of 1000 bytes for the whole codebase.",
  cost: {
    requests: 1,
    retries: 1,
    expected_micro_usd: 60_000,
    most_micro_usd: 210_000,
    cap_micro_usd: 90_000,
    cap_binds: true,
  },
  code: 0,
};
const written: SummaryResult = {
  code: 0,
  requests: 1,
  cost_micro_usd: 60_000,
  cost_known: true,
};

interface Server {
  view: SummaryView;
  estimate?: SummaryEstimate;
  // writing is set when a summary is being written as the page loads, and
  // ended are the results of the ones written before, oldest first.
  writing?: boolean;
  ended?: SummaryResult[];
  // estimating is set when an estimate runs as the page loads.
  estimating?: boolean;
  // refusal refuses the next write.
  refusal?: string;
}

// serve answers the page as yu ui does. A write ends when end is called with
// its result.
function serve(server: Server) {
  const posts: { path: string; body?: SummaryRequest }[] = [];
  const reads: string[] = [];
  const requests = new Map<string, SummaryRequest>();
  let result: SummaryResult | undefined;
  let ended: (() => void) | undefined;
  const base = "/api/codebase/summary";
  const job = (id: string) => ({
    id,
    request: requests.get(id) ?? {},
    started_at: new Date(1e12).toISOString(),
  });
  const begin = (kind: string, body: SummaryRequest) => {
    const id = `${kind}${requests.size}`;
    requests.set(id, body);
    return job(id);
  };
  const first: SummaryWrite[] = (server.ended ?? []).map((result) => ({
    ...begin("w", {}),
    result,
  }));
  if (server.writing) {
    first.push(begin("w", {}));
  }
  const estimating = server.estimating ? [begin("e", {})] : [];
  const read = async (path: string): Promise<unknown> => {
    const id = path.slice(path.lastIndexOf("/") + 1);
    if (path.startsWith(`${base}/estimates/`)) {
      return { ...job(id), result: server.estimate ?? figures };
    }
    if (path.startsWith(`${base}/writes/`)) {
      if (!result) {
        await new Promise<void>((resolve) => {
          ended = resolve;
        });
      }
      return { ...job(id), result };
    }
    if (path.startsWith("/api/source")) {
      return { lines: ["one", "two", "three", "four"] };
    }
    return {
      "/api/home": home,
      "/api/doctor": [],
      "/api/reviews/current": { id: "" },
      "/api/discussions": { turns: [] },
      "/api/codebase/estimates": { estimates: [] },
      "/api/questions": { questions: [] },
      "/api/conversations": { conversations: [] },
      [base]: server.view,
      [`${base}/estimates`]: { estimates: estimating },
      [`${base}/writes`]: { writes: first },
    }[path];
  };
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init: RequestInit = {}) => {
      const path = String(input);
      let status = 200;
      let body: unknown;
      if (init.method === "POST") {
        const sent = init.body ? JSON.parse(String(init.body)) : undefined;
        posts.push({ path, body: sent });
        status = 201;
        if (path === `${base}/writes` && server.refusal) {
          status = 409;
          body = { error: server.refusal };
          server.refusal = undefined;
        } else if (path.endsWith("/cancel")) {
          body = { canceling: true };
        } else {
          result = undefined;
          body = begin(path.endsWith("/writes") ? "w" : "e", sent);
        }
      } else {
        reads.push(path);
        body = await read(path);
        if (body === undefined) {
          status = 404;
          body = { error: "not here" };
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
    server,
    posts,
    writes: () => posts.filter(({ path }) => path === `${base}/writes`),
    lookups: () => reads.filter((path) => path === base).length,
    end: (next: SummaryResult) => {
      result = next;
      ended?.();
    },
  };
}

async function openSummary() {
  render(<App hasToken />);
  fireEvent.click(await screen.findByRole("button", { name: "Codebase" }));
  fireEvent.click(await screen.findByRole("button", { name: "Summary" }));
  await screen.findByRole("heading", { name: "Codebase summary" });
}

const button = (name: string) => screen.getByRole("button", { name });
const note = () => screen.getByRole("textbox", { name: /^Note for the model/ });
const cap = () => screen.getByRole("textbox", { name: /^Cost cap/ });

beforeEach(() => {
  window.sessionStorage.clear();
  window.history.replaceState(null, "", `/#token=${"ab".repeat(32)}`);
  takeToken();
});
afterEach(() => vi.unstubAllGlobals());

describe("the codebase summary", () => {
  it("shows the text, where it is from and that a review gets it", async () => {
    const { posts } = serve({ view: used });
    await openSummary();
    const kept = within(
      await screen.findByRole("region", { name: "Kept summary" }),
    );
    kept.getByText("A review of HEAD gets this summary.");
    expect(kept.getByText(/^Written by vendor\/finder/)).toHaveTextContent(
      /commit 4c1d2e9 · .* · 1 file changed since$/,
    );
    kept.getByRole("heading", { name: "Overview" });
    kept.getByText(`It keeps books. ${hostile}`);
    expect(document.querySelector("img[src=x]")).toBeNull();
    fireEvent.click(kept.getByRole("button", { name: "web/server.go:2-3" }));
    await kept.findByRole("region", { name: "Code of web/server.go" });
    expect(posts).toEqual([]);
  });

  it("says why a review does not get it, and still shows it", async () => {
    serve({ view: leftOut });
    await openSummary();
    await screen.findByText(leftOut.sentence!);
    screen.getByText(/^It keeps books/);
  });

  it("says when the summary could not be looked up", async () => {
    serve({
      view: {
        code: 1,
        problem: "the index is damaged.",
        hint: "yu index build",
      },
    });
    await openSummary();
    await screen.findByText("The index is damaged.");
    screen.getByText("yu index build");
  });

  it("writes only from its estimate, once, and shows the new text", async () => {
    const page = serve({ view: none });
    await openSummary();
    await screen.findByText(none.sentence!);
    expect(
      screen.queryByRole("button", { name: "Write the summary" }),
    ).toBeNull();
    fireEvent.change(note(), { target: { value: "For new people." } });
    fireEvent.submit(note().closest("form")!);
    const start = await screen.findByRole("button", {
      name: "Write the summary",
    });
    expect(page.posts).toEqual([
      {
        path: "/api/codebase/summary/estimates",
        body: { note: "For new people." },
      },
    ]);
    expect(screen.getByText("Cost cap").nextElementSibling).toHaveTextContent(
      "$0.09. The summary stops before its spending could pass this, and then none is kept.",
    );

    // Another note is another summary.
    fireEvent.change(note(), { target: { value: "Other." } });
    screen.getByText(/^The settings changed, so/);
    expect(
      screen.queryByRole("button", { name: "Write the summary" }),
    ).toBeNull();
    fireEvent.change(note(), { target: { value: "For new people." } });

    act(() => {
      const again = button("Write the summary");
      fireEvent.click(again);
      fireEvent.click(again);
    });
    expect(start).toBeDefined();
    await screen.findByRole("button", { name: "Stop the summary" });
    expect(page.writes()).toEqual([
      {
        path: "/api/codebase/summary/writes",
        body: {
          note: "For new people.",
          estimate_id: "s1",
          max_cost_micro_usd: 90_000,
        },
      },
    ]);
    const lookups = page.lookups();
    page.server.view = used;
    page.end(written);
    await screen.findByText(
      /^The new summary is written\. It cost \$0\.06 for 1 request\./,
    );
    await screen.findByText("A review of HEAD gets this summary.");
    expect(page.lookups()).toBe(lookups + 1);
    expect(
      screen.queryByRole("button", { name: "Write the summary" }),
    ).toBeNull();
    button("Estimate the cost");
  });

  it("says why no new summary was written and keeps the old one", async () => {
    const page = serve({ view: used });
    await openSummary();
    fireEvent.click(button("Estimate the cost"));
    fireEvent.click(
      await screen.findByRole("button", { name: "Write the summary" }),
    );
    fireEvent.click(
      await screen.findByRole("button", { name: "Stop the summary" }),
    );
    expect(page.posts.at(-1)!.path).toMatch(/\/writes\/w\d\/cancel$/);
    page.end({
      code: 3,
      problem: "the summary was stopped.",
      requests: 2,
      cost_micro_usd: 60_000,
      cost_known: false,
      notices: ["Spending: $0.41 of $25.00."],
    });
    await screen.findByText("The summary was stopped.");
    screen.getByText("2 requests were sent and cost at most $0.06.");
    screen.getByText("Spending: $0.41 of $25.00.");
    screen.getByText(/^It keeps books/);
  });

  it("shows a refused start and the summary that runs already", async () => {
    const page = serve({
      view: used,
      refusal: "a codebase summary is already being written",
    });
    await openSummary();
    fireEvent.click(button("Estimate the cost"));
    fireEvent.click(
      await screen.findByRole("button", { name: "Write the summary" }),
    );
    await screen.findByText("A codebase summary is already being written");
    expect(page.writes()).toHaveLength(1);
  });

  it("offers the cap that the first request needs, and checks a typed one", async () => {
    const page = serve({
      view: none,
      estimate: {
        ...figures,
        id: undefined,
        code: 2,
        problem: "the cost cap of $0.01 does not allow the first request.",
        needs_cap_micro_usd: 104_000,
      },
    });
    await openSummary();
    fireEvent.change(cap(), { target: { value: "a lot" } });
    expect(button("Estimate the cost")).toBeDisabled();
    fireEvent.change(cap(), { target: { value: "0.01" } });
    fireEvent.click(button("Estimate the cost"));
    await screen.findByText(/^The cost cap of \$0\.01 does not allow/);
    expect(
      screen.queryByRole("button", { name: "Write the summary" }),
    ).toBeNull();
    fireEvent.click(button("Estimate with a cap of $0.11"));
    await screen.findByText(/^The cost cap of \$0\.01 does not allow/);
    expect(page.posts.map(({ body }) => body)).toEqual([
      { max_cost_micro_usd: 10_000 },
      { max_cost_micro_usd: 110_000 },
    ]);
    expect(cap()).toHaveValue("0.11");
  });

  it("goes on with a summary being written when the page loads", async () => {
    const page = serve({ view: used, writing: true });
    render(<App hasToken />);
    fireEvent.click(
      await screen.findByRole("button", { name: /^Writing the summary/ }),
    );
    await screen.findByRole("button", { name: "Stop the summary" });
    fireEvent.click(button("Home"));
    page.end(written);
    fireEvent.click(
      await screen.findByRole("button", { name: /^Summary written/ }),
    );
    await screen.findByText(/^The new summary is written/);
    expect(
      screen.queryByRole("button", { name: /^Summary written/ }),
    ).toBeNull();
  });

  it("does not write from an estimate while the cap is not an amount", async () => {
    const page = serve({ view: none });
    await openSummary();
    fireEvent.click(button("Estimate the cost"));
    const start = await screen.findByRole("button", {
      name: "Write the summary",
    });
    act(() => {
      fireEvent.change(cap(), { target: { value: "a lot" } });
      fireEvent.click(start);
    });
    expect(
      screen.queryByRole("button", { name: "Write the summary" }),
    ).toBeNull();
    screen.getByText(/^The settings changed, so the last estimate/);
    expect(page.writes()).toEqual([]);
  });

  it("says after a reload that the newest summary failed, until it was seen", async () => {
    const failed: SummaryResult = {
      ...written,
      code: 1,
      problem: "the model's answer kept no statement.",
    };
    serve({ view: used, ended: [written, failed] });
    const page = render(<App hasToken />);
    fireEvent.click(
      await screen.findByRole("button", { name: /^No new summary/ }),
    );
    await screen.findByText("The model's answer kept no statement.");
    screen.getByText("1 request was sent and cost $0.06.");
    fireEvent.click(button("Estimate the cost"));
    await screen.findByRole("button", { name: "Write the summary" });

    page.unmount();
    render(<App hasToken />);
    await screen.findByRole("button", { name: "Codebase" });
    await act(async () => undefined);
    expect(
      screen.queryByRole("button", { name: /^No new summary/ }),
    ).toBeNull();
  });

  it("keeps an estimate that runs on load beside an older failure", async () => {
    serve({
      view: used,
      ended: [{ ...written, code: 1, problem: "it failed." }],
      estimating: true,
    });
    await openSummary();
    await screen.findByText("It failed.");
    await screen.findByRole("button", { name: "Write the summary" });
  });

  it("shows no older failure, and no success, after a reload", async () => {
    serve({
      view: used,
      ended: [{ ...written, code: 1, problem: "it failed." }, written],
    });
    render(<App hasToken />);
    await screen.findByRole("button", { name: "Codebase" });
    await act(async () => undefined);
    expect(
      screen.queryByRole("button", {
        name: /^(No new summary|Summary written)/,
      }),
    ).toBeNull();
  });
});
