import { act, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { takeToken } from "./api";
import { App } from "./App";
import { sameSettings } from "./estimate";
import { summary } from "./test-history";
import type {
  CodebaseEstimate,
  CurrentReview,
  Estimate,
  EstimateRequest,
  Finding,
  HistoryRecord,
  Home,
  Result,
  ReviewEvent,
  Review,
} from "./types";

const hostile = "<img src=x onerror=alert(1)>";
const head = "4c1d2e9".padEnd(40, "0");
const estimates = "/api/codebase/estimates";
const estimateId = "00112233445566ff";
const runId = "0123456789abcdef";

const home: Home = {
  title: "~/src/ledger",
  ready: true,
  checks: "denied",
  change: "fix/rounding → main · 3 commits",
  review_choice: { problem: "nothing to review", kinds: [] },
  rows: [],
  history: [],
};

function figures(rest: Partial<CodebaseEstimate> = {}): CodebaseEstimate {
  return {
    id: "e1",
    head,
    path: ".",
    destination: "OpenRouter",
    units: 57,
    files: 431,
    bytes: 900_000,
    reviewers: ["general", "security"],
    cost: {
      requests: 228,
      retries: 114,
      expected_micro_usd: 3_100_000,
      most_micro_usd: 9_400_000,
      cap_micro_usd: 5_050_000,
      stops_at_micro_usd: 4_650_000,
      cap_binds: true,
    },
    left_out: "12 generated files",
    code: 0,
    ...rest,
  };
}

interface Reply {
  status: number;
  body: unknown;
}

// Server answers the page as yu ui does. Each estimate gets the next of
// results, and stays on its way when there is none.
interface Server {
  results: CodebaseEstimate[];
  estimateReply?: Reply;
  startReply?: Reply;
  running?: EstimateRequest;
  events?: ReviewEvent[];
  result?: Result;
  // current is the review running when the page loads, kept the estimates
  // that ended before, and history the saved reviews.
  current?: CurrentReview;
  kept?: Estimate[];
  history?: HistoryRecord[];
}

function serve(server: Server) {
  const sent: { path: string; body: Record<string, unknown> }[] = [];
  let request: EstimateRequest | undefined = server.running;
  let result: CodebaseEstimate | undefined;
  const estimate = () => ({
    id: estimateId,
    request,
    started_at: "2026-11-28T12:00:00Z",
    result,
  });
  const answer = (method: string, path: string): Reply | undefined => {
    const ok = (body: unknown) => ({ status: 200, body });
    switch (`${method} ${path}`) {
      case "GET /api/home":
        return ok({ ...home, history: (server.history ?? []).map(summary) });
      case "GET /api/reviews/current":
        return ok(server.current ?? { id: "" });
      case "GET /api/source":
        return ok({ lines: ["one", "two", "three"] });
      case "POST /api/findings/ignore":
        return ok({ ignored: true });
      case "GET /api/doctor":
        return ok([]);
      case "GET /api/discussions":
        return ok({ turns: [] });
      case "GET /api/codebase/summary/estimates":
        return ok({ estimates: [] });
      case "GET /api/codebase/summary/writes":
        return ok({ writes: [] });
      case "GET /api/questions":
        return ok({ questions: [] });
      case `GET ${estimates}`:
        return ok({
          estimates: [
            ...(server.kept ?? []),
            ...(server.running ? [estimate()] : []),
          ],
        });
      case `POST ${estimates}`:
        if (server.estimateReply) {
          return server.estimateReply;
        }
        request = sent[sent.length - 1]!.body;
        result = undefined;
        return { status: 201, body: estimate() };
      case `POST ${estimates}/${estimateId}/cancel`:
        return { status: 202, body: { canceling: true } };
      case `GET ${estimates}/${estimateId}`:
        result = server.results.shift();
        return result && ok(estimate());
      case "POST /api/reviews":
        return server.startReply ?? { status: 201, body: { id: runId } };
      case `GET /api/reviews/${runId}/events`:
        if (!server.events && !server.result) {
          return undefined;
        }
        return ok({
          events: server.events ?? [],
          next: server.events?.length ?? 0,
          done: server.result !== undefined,
          result: server.result,
        });
    }
    const record = server.history?.find(
      ({ id }) => path === `/api/history/${id}`,
    );
    return record
      ? ok(record)
      : { status: 404, body: { error: "no such request" } };
  };
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: string, init: RequestInit = {}) => {
      const [path = "", query = ""] = input.split("?");
      const method = init.method ?? "GET";
      if (method === "POST") {
        sent.push({ path, body: JSON.parse(String(init.body ?? "{}")) });
      }
      const reply =
        path.endsWith("/events") && query !== "from=0"
          ? undefined
          : answer(method, path);
      if (!reply) {
        return new Promise<never>(() => undefined);
      }
      return {
        ok: reply.status < 300,
        status: reply.status,
        json: async () => reply.body,
      } as Response;
    }),
  );
  return {
    bodies: (path: string) =>
      sent.filter((item) => item.path === path).map((item) => item.body),
  };
}

beforeEach(() => {
  window.history.replaceState(null, "", `/#token=${"ab".repeat(32)}`);
  takeToken();
});

afterEach(() => {
  vi.unstubAllGlobals();
});

const button = (name: string | RegExp) => screen.getByRole("button", { name });
const noStart = () =>
  expect(
    screen.queryByRole("button", { name: /^(Start|Continue) the review$/ }),
  ).toBeNull();
const field = (name: RegExp) => screen.getByRole("textbox", { name });
const type = (name: RegExp, value: string) =>
  fireEvent.change(field(name), { target: { value } });

async function openCodebase() {
  render(<App hasToken />);
  fireEvent.click(
    await screen.findByRole("button", { name: "Review this branch" }),
  );
  fireEvent.click(
    await screen.findByRole("radio", { name: /^Whole codebase/ }),
  );
}

async function estimated(server: Server) {
  const sent = serve(server);
  await openCodebase();
  fireEvent.click(button("Estimate the cost"));
  await screen.findByRole("heading", { name: "Estimate" });
  return sent;
}

const card = () => screen.getByRole("region", { name: "Estimate" });

function row(label: string): string {
  return within(card()).getByText(label).nextElementSibling?.textContent ?? "";
}

describe("a codebase review", () => {
  it("is estimated with its options, and starts from the estimate on a click", async () => {
    const sent = serve({ results: [figures()] });
    await openCodebase();
    expect(screen.queryByText("Model-written checks")).toBeNull();
    noStart();
    type(/^Folder/, " internal/webui ");
    type(/^Cost cap/, "$5.5");
    type(/^Anything the reviewers/, "Look at errors.");
    fireEvent.click(button("Estimate the cost"));
    await screen.findByRole("heading", { name: "Estimate" });
    const request = {
      checks: "skip",
      path: "internal/webui",
      note: "Look at errors.",
      max_cost_micro_usd: 5_500_000,
    };
    expect(sent.bodies(estimates)).toEqual([request]);
    expect(row("Reviews")).toBe("The whole repository at 4c1d2e9");
    expect(row("Size")).toBe("431 files in 57 units");
    expect(row("Reviewers")).toBe("general and security");
    expect(row("Sends source to")).toBe("OpenRouter");
    expect(row("Requests")).toBe("228, and up to 114 retries");
    expect(row("Expected")).toBe("$3.10");
    expect(row("At most")).toBe("$9.40 without the cost cap");
    expect(row("Cost cap")).toBe(
      "$5.05. The review stops before its spending could pass this, even if units are left. No new run starts once more than $4.65 is spent.",
    );
    expect(
      screen.getByText(
        /^The estimate is ready\. At most: \$9\.40 without the cost cap\. Cost cap: \$5\.05\. The review stops/,
      ),
    ).toBeInTheDocument();
    expect(row("Files left out")).toBe("12 generated files");

    expect(sent.bodies("/api/reviews")).toEqual([]);
    fireEvent.click(button("Start the review"));
    await screen.findByRole("heading", { name: "Reviewing internal/webui" });
    expect(sent.bodies("/api/reviews")).toEqual([
      {
        ...request,
        kind: "codebase",
        estimate_id: "e1",
        max_cost_micro_usd: 5_050_000,
      },
    ]);
  });

  it("never starts with Enter or Ctrl-Enter, which estimate again", async () => {
    const sent = await estimated({ results: [figures(), figures()] });
    fireEvent.keyDown(field(/^Anything the reviewers/), {
      key: "Enter",
      ctrlKey: true,
    });
    await vi.waitFor(() => expect(sent.bodies(estimates)).toHaveLength(2));
    await screen.findByRole("button", { name: "Start the review" });
    fireEvent.submit(field(/^Folder/).closest("form")!);
    await vi.waitFor(() => expect(sent.bodies(estimates)).toHaveLength(3));
    noStart();
    expect(sent.bodies("/api/reviews")).toEqual([]);
  });

  it.each([
    ["the folder", () => type(/^Folder/, "src")],
    ["the cost cap", () => type(/^Cost cap/, "4")],
    ["the note", () => type(/^Anything the reviewers/, "Other.")],
    [
      "the checks",
      () =>
        fireEvent.click(
          screen.getByRole("switch", { name: "Repository checks" }),
        ),
    ],
  ])("cannot start once %s changed after the estimate", async (_, change) => {
    await estimated({ results: [figures()] });
    button("Start the review");
    change();
    noStart();
    expect(
      screen.getByText(/^The settings changed, so the last estimate/),
    ).toBeInTheDocument();
    expect(screen.queryByText("$9.40")).toBeNull();
  });

  it("shows no estimate for another kind of review", async () => {
    await estimated({ results: [figures()] });
    fireEvent.click(screen.getByRole("radio", { name: /^Automatic/ }));
    expect(screen.queryByRole("region", { name: "Estimate" })).toBeNull();
  });

  it.each([
    ["does not bind", { cap_micro_usd: 9_400_000 }, false],
    ["binds", { cap_micro_usd: 9_500_000, cap_binds: true }, true],
  ])("says what a cap means that %s", async (_, cap, binds) => {
    const { requests, retries, expected_micro_usd, most_micro_usd } =
      figures().cost;
    await estimated({
      results: [
        figures({
          cost: {
            requests,
            retries,
            expected_micro_usd,
            most_micro_usd,
            ...cap,
          },
        }),
      ],
    });
    expect(row("At most")).toBe(binds ? "$9.40 without the cost cap" : "$9.40");
    expect(row("Cost cap").includes("The review stops before")).toBe(binds);
  });

  it("refuses a cap that is not an amount", async () => {
    serve({ results: [] });
    await openCodebase();
    type(/^Cost cap/, "5.123");
    expect(field(/^Cost cap/)).toBeInvalid();
    expect(field(/^Cost cap/)).toHaveAccessibleDescription(
      /^Type an amount with at most two decimals/,
    );
    expect(button("Estimate the cost")).toBeDisabled();
  });

  it("does not start from an estimate while the cap is not an amount", async () => {
    const sent = await estimated({ results: [figures()] });
    const start = button("Start the review");
    act(() => {
      type(/^Cost cap/, "a lot");
      fireEvent.click(start);
    });
    noStart();
    expect(card()).toHaveTextContent(/^The settings changed/);
    expect(sent.bodies("/api/reviews")).toEqual([]);
    type(/^Cost cap/, "");
    button("Start the review");
  });

  it("says that the price is unknown, or that nothing costs money", async () => {
    const { cost } = figures();
    await estimated({
      results: [
        figures({ cost: { ...cost, price_unknown: 8 } }),
        figures({
          cost: {
            requests: 9,
            retries: 0,
            expected_micro_usd: 0,
            most_micro_usd: 0,
            free: true,
          },
        }),
      ],
    });
    expect(row("Cost cap")).toContain(
      "A request of unknown price counts at the setup's limit for one request.",
    );
    expect(row("At most")).toBe(
      "Unknown: the price of 8 of 228 requests is not known. The others cost at most $9.40.",
    );
    fireEvent.click(button("Estimate the cost"));
    await screen.findByText("Nothing: these models cost nothing per request");
    expect(row("Cost cap")).toBe("None");
    expect(within(card()).queryByText("Expected")).toBeNull();
  });

  it("asks for the cap it needs, and estimates with it", async () => {
    const sent = await estimated({
      results: [
        figures({
          id: undefined,
          code: 2,
          needs_cap_micro_usd: 5_120_001,
          problem: "The cost cap of $5.05 does not allow the next run.",
        }),
        figures(),
      ],
    });
    noStart();
    expect(screen.getByRole("alert")).toHaveTextContent(
      "The cost cap of $5.05 does not allow the next run.",
    );
    fireEvent.click(button("Estimate with a cap of $5.13"));
    await screen.findByRole("button", { name: "Start the review" });
    expect(field(/^Cost cap/)).toHaveValue("5.13");
    expect(sent.bodies(estimates)[1]).toEqual({
      checks: "skip",
      max_cost_micro_usd: 5_130_000,
    });
    expect(sent.bodies("/api/reviews")).toEqual([]);
  });

  it("continues a stopped review or estimates starting over", async () => {
    const sent = await estimated({
      results: [
        figures({
          unfinished: {
            units_done: 21,
            spent_micro_usd: 1_180_000,
            spent_exact: false,
          },
        }),
        figures({ id: "e2" }),
      ],
    });
    expect(card()).toHaveTextContent(
      "A stopped review did 21 of 57 units (up to $1.18 spent). Starting continues it",
    );
    button("Continue the review");
    fireEvent.click(button("Estimate starting over"));
    await screen.findByText(/^This starts over/);
    expect(sent.bodies(estimates)[1]).toEqual({ checks: "skip", fresh: true });
    expect(sent.bodies("/api/reviews")).toEqual([]);
    fireEvent.click(button("Start the review"));
    await screen.findByRole("heading", { name: "Reviewing the codebase" });
    expect(sent.bodies("/api/reviews")[0]).toMatchObject({
      fresh: true,
      estimate_id: "e2",
    });
  });

  it("offers to start over when a stopped review cannot be continued", async () => {
    await estimated({
      results: [
        figures({
          id: undefined,
          units: 0,
          code: 2,
          can_start_over: true,
          problem: "This commit has a stopped review that cannot be continued.",
        }),
      ],
    });
    noStart();
    button("Estimate starting over");
  });

  it("shows a missing key with the command that sets it", async () => {
    await estimated({
      results: [
        figures({
          id: undefined,
          units: 0,
          code: 3,
          problem: "No API key is set for OpenRouter. Nothing was sent.",
          hint: "yu keys set openrouter",
        }),
      ],
    });
    noStart();
    expect(screen.getByText("yu keys set openrouter")).toBeInTheDocument();
  });

  it("says why an estimate did not begin", async () => {
    serve({
      results: [],
      estimateReply: {
        status: 409,
        body: { error: "a codebase review is already being estimated" },
      },
    });
    await openCodebase();
    fireEvent.click(button("Estimate the cost"));
    expect(
      await screen.findByText("A codebase review is already being estimated"),
    ).toBeInTheDocument();
    expect(button("Estimate the cost")).toBeEnabled();
  });

  it.each([
    "a review is already running",
    "this estimate already started a review. Nothing was sent. Get a new estimate to review again",
  ])("shows the refused start: %s", async (error) => {
    await estimated({
      results: [figures()],
      startReply: { status: 409, body: { error } },
    });
    fireEvent.click(button("Start the review"));
    expect(await screen.findByText(error)).toBeInTheDocument();
    button("Show the current review");
  });

  it("offers a new estimate with the same settings when the start is refused", async () => {
    serve({
      results: [figures()],
      result: {
        code: 2,
        estimate_changed: true,
        problem: "The review is no longer the one estimated. Nothing was sent.",
      },
    });
    await openCodebase();
    type(/^Folder/, "src");
    fireEvent.click(button("Estimate the cost"));
    fireEvent.click(
      await screen.findByRole("button", { name: "Start the review" }),
    );
    await screen.findByText(/^The review is no longer the one estimated/);
    fireEvent.click(button("Get a new estimate"));
    expect(field(/^Folder/)).toHaveValue("src");
    expect(
      screen.getByRole("radio", { name: /^Whole codebase/ }),
    ).toBeChecked();
    noStart();
  });

  it("goes on with a running estimate after a reload, and stops it", async () => {
    const sent = serve({
      results: [],
      running: { path: "src", checks: "skip" },
    });
    render(<App hasToken />);
    fireEvent.click(
      await screen.findByRole("button", { name: "Review this branch" }),
    );
    expect(await screen.findByText("Estimating the review…")).toBeVisible();
    expect(field(/^Folder/)).toHaveValue("src");
    expect(button("Estimate the cost")).toBeDisabled();
    fireEvent.click(button("Stop the estimate"));
    await screen.findByText("Stopping the estimate…");
    expect(sent.bodies(`${estimates}/${estimateId}/cancel`)).toHaveLength(1);
  });

  it("shows text of the repository as text", async () => {
    await estimated({
      results: [
        figures({
          path: hostile,
          destination: hostile,
          reviewers: [hostile],
          left_out: hostile,
          notices: [`${hostile} javascript:alert(1)`],
          problem: hostile,
          code: 2,
        }),
      ],
    });
    expect(card()).toHaveTextContent(`${hostile} at 4c1d2e9`);
    expect(card().querySelector("img, a")).toBeNull();
  });
});

describe("the progress of a codebase review", () => {
  const at = "2026-11-28T12:00:00Z";
  const unit: ReviewEvent = {
    kind: "unit",
    at,
    unit: {
      unit: 22,
      units: 57,
      units_done: 21,
      module: hostile,
      path: `${hostile}/server.go`,
      spent_micro_usd: 1_310_000,
      spent_exact: true,
      cap_micro_usd: 5_050_000,
    },
  };
  const start = async (server: Partial<Server>) => {
    await estimated({ results: [figures()], ...server });
    fireEvent.click(button("Start the review"));
  };

  it("counts units and spending, and lists no reviewer for each run", async () => {
    await start({
      events: [
        { kind: "stage", at, stage: "Reviewing" },
        { kind: "reviewers", at, total: 114 },
        { kind: "reviewer_started", at, reviewer: "general" },
        unit,
      ],
    });
    const units = await screen.findByRole("region", { name: "Units" });
    expect(units).toHaveTextContent(
      `Unit 22 of 57 · ${hostile} · ${hostile}/server.go`,
    );
    expect(units).toHaveTextContent("$1.31 of the $5.05 cost cap spent");
    expect(units.querySelector("img, a")).toBeNull();
    const bar = within(units).getByRole("progressbar", { name: "Units done" });
    expect(bar).toHaveAttribute("aria-valuenow", "21");
    expect(bar).toHaveAttribute("aria-valuetext", "21 of 57 units done");
    expect(button(/Review running/)).toHaveTextContent("21 of 57 units");
    expect(screen.queryByText(/^Reviewer \d/)).toBeNull();
    expect(screen.queryByRole("heading", { name: "Reviewers" })).toBeNull();
    button("Stop review");
  });

  it("offers to estimate the rest of a review that stopped", async () => {
    const review: Review = {
      status: "incomplete",
      ci: "blocked",
      finished: false,
      base: "",
      head,
      review_kind: "codebase",
      findings: [],
      cost_micro_usd: 1_310_000,
      cost_known: true,
      codebase: {
        path: ".",
        units: 57,
        units_finished: 21,
        files: 100,
        planned_files: 431,
        stop: "canceled",
      },
    };
    await start({ events: [unit], result: { code: 3, review } });
    fireEvent.click(
      await screen.findByRole("button", { name: /Latest review/ }),
    );
    fireEvent.click(button("Estimate the rest"));
    expect(
      screen.getByRole("radio", { name: /^Whole codebase/ }),
    ).toBeChecked();
    noStart();
  });
});

describe("a codebase review after a reload", () => {
  const asked: EstimateRequest = { checks: "run", path: "src", max_units: 40 };
  const current: CurrentReview = {
    id: runId,
    request: {
      ...asked,
      kind: "codebase",
      estimate_id: "e1",
      max_cost_micro_usd: 5_050_000,
    },
  };
  const refused: Result = {
    code: 3,
    problem: "No API key is set for OpenRouter. Nothing was sent.",
  };

  it("is known before its first unit", async () => {
    serve({ results: [], current });
    render(<App hasToken />);
    fireEvent.click(
      await screen.findByRole("button", { name: /Review running/ }),
    );
    await screen.findByRole("heading", { name: "Reviewing src" });
    expect(screen.queryByRole("heading", { name: "Reviewers" })).toBeNull();
  });

  it.each([
    ["the estimated cap", [], "5.05"],
    [
      "no cap when none was given",
      [
        {
          id: estimateId,
          request: asked,
          started_at: "2026-11-28T12:00:00Z",
          result: figures(),
        },
      ],
      "",
    ],
  ])(
    "offers a new estimate with its options and %s",
    async (_, kept: Estimate[], cap) => {
      const sent = serve({ results: [], current, kept, result: refused });
      render(<App hasToken />);
      fireEvent.click(
        await screen.findByRole("button", { name: /Latest review/ }),
      );
      fireEvent.click(button("Get a new estimate"));
      expect(field(/^Folder/)).toHaveValue("src");
      expect(field(/^Cost cap/)).toHaveValue(cap);
      expect(
        screen.getByRole("switch", { name: "Repository checks" }),
      ).toBeChecked();
      expect(screen.getByText(/^Reviews at most 40 units\./)).toBeVisible();
      noStart();
      expect(sent.bodies(estimates)).toEqual([]);
      fireEvent.click(button("Estimate the cost"));
      expect(sent.bodies(estimates)).toEqual([
        cap === "" ? asked : { ...asked, max_cost_micro_usd: 5_050_000 },
      ]);
    },
  );
});

describe("the result of a codebase review", () => {
  const finding = (
    identity: string,
    rank: number,
    rest: Partial<Finding> = {},
  ): Finding => ({
    rank,
    identity,
    key: `F-00000000000${rank}`,
    severity: "high",
    title: `Problem ${identity}`,
    claim: "It breaks.",
    path: `${identity}.go`,
    side: "head",
    start_line: 1,
    end_line: 2,
    blocking: true,
    ...rest,
  });
  const findings = [
    finding("a", 1, { module: "web", group: 1 }),
    finding("b", 2, { module: hostile, group: 3, title: hostile }),
    finding("c", 3, { module: "store", group: 1 }),
    finding("d", 4, { module: "web", group: 2 }),
    finding("e", 5, { module: "web", group: 1 }),
  ];
  const record = (rest: Partial<Review> = {}): HistoryRecord => ({
    id: "r1",
    recorded_at: "2026-11-28T12:00:00Z",
    review: {
      status: "findings",
      ci: "blocked",
      finished: true,
      base: "",
      head,
      review_kind: "codebase",
      findings,
      cost_micro_usd: 1_310_000,
      cost_known: true,
      codebase: {
        path: "src",
        units: 57,
        units_finished: 57,
        files: 431,
        planned_files: 431,
      },
      ...rest,
    },
  });
  const stopped = (rest: Partial<Review> = {}): HistoryRecord =>
    record({
      status: "refused",
      finished: false,
      failure: "Stopped at the cost cap after 21 of 57 units.",
      note: "Look at errors.",
      cost_known: false,
      unfinished: [`u22 general: ${hostile}`],
      checks: [{ name: "naming", mode: "warning", status: "passed" }],
      codebase: {
        path: "src",
        units: 57,
        units_finished: 21,
        files: 100,
        planned_files: 431,
        findings_not_kept: 2,
        max_units: 60,
        checks_run: true,
        repository_checks: {
          summary: "1 test failed",
          entries: [`go test: ${hostile}`],
          entries_not_kept: 4,
        },
        left_out: `12 generated files ${hostile}`,
        stop: "cost_cap",
        units_left_out: 35,
        runs_reused: 3,
        cap_micro_usd: 5_050_000,
      },
      ...rest,
    });
  const open = async (saved: HistoryRecord) => {
    const sent = serve({ results: [], history: [saved] });
    render(<App hasToken />);
    fireEvent.click(await screen.findByRole("button", { name: /Codebase at/ }));
    await screen.findByRole("region", { name: "Verdict" });
    return sent;
  };
  const listed = () =>
    Array.from(
      document.querySelectorAll<HTMLElement>("[data-identity]"),
      (item) => item.dataset.identity,
    );

  it("lists findings by module, and near-identical ones as one", async () => {
    await open(record());
    expect(
      screen
        .getAllByRole("region")
        .map((region) => region.getAttribute("aria-labelledby"))
        .filter((id) => id?.startsWith("module-title"))
        .map((id) => document.getElementById(id!)?.textContent),
    ).toEqual(["web", hostile]);
    expect(listed()).toEqual(["a", "d", "b"]);
    expect(document.querySelector("main img, main a[href^='java']")).toBeNull();
    const places = button("and 2 more places");
    expect(places).toHaveAttribute("aria-expanded", "false");
    fireEvent.click(places);
    expect(listed()).toEqual(["a", "c", "e", "d", "b"]);
    fireEvent.keyDown(window, { key: "j" });
    expect(screen.getByRole("heading", { name: "Problem c" })).toBeVisible();
    expect(screen.getByText("· store")).toBeVisible();
    fireEvent.click(button("Hide 2 more places"));
    expect(listed()).toEqual(["a", "d", "b"]);
    expect(screen.getByRole("heading", { name: "Problem a" })).toBeVisible();
    fireEvent.keyDown(window, { key: "j" });
    expect(screen.getByRole("heading", { name: "Problem d" })).toBeVisible();
  });

  it("puts the next place first when the first one is ignored", async () => {
    const sent = await open(record());
    fireEvent.click(button("Ignore"));
    fireEvent.change(field(/^Why ignore it/), { target: { value: "fixture" } });
    const form = screen.getByRole("form", { name: "Ignore this finding" });
    fireEvent.click(within(form).getByRole("button", { name: "Ignore" }));
    await screen.findByRole("button", { name: "Ignored (1)" });
    expect(sent.bodies("/api/findings/ignore")).toEqual([
      { key: "F-000000000001", kind: "codebase", reason: "fixture" },
    ]);
    expect(listed()).toEqual(["b", "c", "d"]);
    button("and 1 more place");
  });

  it("says first what an incomplete review did not cover", async () => {
    await open(stopped());
    expect(screen.getByRole("region", { name: "Verdict" })).toHaveTextContent(
      "Incomplete: 21 of 57 units, 5 high problems",
    );
    expect(
      screen.getByRole("region", { name: "Incomplete review" }),
    ).toHaveTextContent(
      "21 of 57 units and 100 of 431 files were. The findings come only from the runs that finished.Stopped at the cost cap after 21 of 57 units.",
    );
    const notes = Array.from(
      document.querySelectorAll(".findings-list > .list-section"),
      (section) => section.textContent,
    );
    expect(notes).toEqual([
      `Runs that did not finishu22 general: ${hostile}`,
      `Repository checks1 test failedgo test: ${hostile}4 more entries were not kept.`,
      "Checks: 1 passednaming (warning): passed",
      `Coverage and costUnits left out35: the review stopped at the cost capFiles left out12 generated files ${hostile}Findings not kept2 lower-ranked findings did not fit in the review historyReused3 runs sent nothing, because a stored result of the same request was usedSpentUp to $1.31 of the $5.05 cost cap`,
    ]);
    expect(document.querySelector("main img")).toBeNull();
  });

  it("never calls an incomplete review clean", async () => {
    await open(stopped({ findings: [] }));
    expect(screen.getByText("No finding so far")).toBeVisible();
    expect(screen.queryByText("No findings to show")).toBeNull();
    expect(screen.queryByText(/^No problem was found/)).toBeNull();
  });

  it("never calls a review that left something undecided clean", async () => {
    await open(record({ status: "incomplete", findings: [] }));
    expect(screen.getByRole("region", { name: "Verdict" })).toHaveTextContent(
      "Incomplete",
    );
    expect(screen.getByText("No finding so far")).toBeVisible();
    expect(
      screen.getByText(/^At least one run left something undecided/),
    ).toBeVisible();
    expect(screen.queryByText("No findings to show")).toBeNull();
    expect(document.querySelector(".empty-check")).toBeNull();
  });

  it("never calls an unfinished review of a change clean", async () => {
    for (const [status, finished] of [
      ["canceled", false],
      ["no_candidates", false],
      ["incomplete", true],
    ] as [string, boolean][]) {
      const change = record({ status, finished, findings: [], base: head });
      delete change.review.review_kind;
      delete change.review.codebase;
      serve({ results: [], history: [change] });
      const { unmount } = render(<App hasToken />);
      fireEvent.click(
        await screen.findByRole("button", {
          name: status === "canceled" ? /^Canceled/ : /^Incomplete/,
        }),
      );
      expect(await screen.findByText("No finding so far")).toBeVisible();
      expect(screen.queryByText("No findings to show")).toBeNull();
      expect(screen.queryByText(/^No problem was found/)).toBeNull();
      expect(document.querySelector(".empty-check")).toBeNull();
      unmount();
    }
  });

  it("never calls a review with a failed test or check clean", async () => {
    const check = { name: "tests", mode: "warning", status: "failed" };
    const regressions = [{ test: "calc.TestDivide" }];
    for (const [fields, name, said] of [
      [{ ci: "blocked", regressions }, /^Blocked/, undefined],
      [
        {
          ci: "blocked",
          checks: [{ ...check, mode: "error", blocking: true }],
        },
        /^Blocked/,
        undefined,
      ],
      [
        { ci: "passed", checks: [check] },
        /^No model finding/,
        "No model finding: 1 failed check",
      ],
    ] as [Partial<HistoryRecord["review"]>, RegExp, string | undefined][]) {
      const change = record({
        status: "no_candidates",
        finished: true,
        findings: [],
        base: head,
        ...fields,
      });
      delete change.review.review_kind;
      delete change.review.codebase;
      serve({ results: [], history: [change] });
      const { unmount } = render(<App hasToken />);
      fireEvent.click(await screen.findByRole("button", { name }));
      await screen.findByText("No findings to show");
      if (said) {
        expect(
          screen.getByRole("region", { name: "Verdict" }),
        ).toHaveTextContent(said);
      }
      expect(screen.queryByText(/^No problem was found/)).toBeNull();
      expect(document.querySelector(".empty-check")).toBeNull();
      unmount();
    }
  });

  it("goes on with a saved review from its own options, after an estimate", async () => {
    const sent = await open(stopped());
    fireEvent.click(button("Estimate the rest"));
    expect(field(/^Folder/)).toHaveValue("src");
    expect(field(/^Cost cap/)).toHaveValue("");
    noStart();
    expect(sent.bodies(estimates)).toEqual([]);
    fireEvent.click(button("Estimate the cost"));
    expect(sent.bodies(estimates)).toEqual([
      { checks: "run", path: "src", note: "Look at errors.", max_units: 60 },
    ]);
    expect(sent.bodies("/api/reviews")).toEqual([]);
  });

  it("offers no rest for a review that did not stop", async () => {
    await open(record({ finished: false }));
    screen.getByRole("region", { name: "Incomplete review" });
    expect(screen.queryByRole("button", { name: "Estimate the rest" })).toBe(
      null,
    );
  });

  it("asks about a finding of the saved review shown", async () => {
    const sent = await open(record());
    fireEvent.change(field(/^Your message/), { target: { value: "Why?" } });
    fireEvent.click(button("Send"));
    await vi.waitFor(() =>
      expect(sent.bodies("/api/discussions")).toEqual([
        { record_id: "r1", finding: "a", message: "Why?" },
      ]),
    );
  });
});

it("compares every setting of an estimate", () => {
  const request: EstimateRequest = { checks: "skip" };
  expect(sameSettings(request, { checks: "skip", fresh: false })).toBe(true);
  for (const change of [
    { path: "src" },
    { checks: "run" },
    { note: "x" },
    { max_units: 3 },
    { max_cost_micro_usd: 0 },
    { fresh: true },
  ] satisfies EstimateRequest[]) {
    expect(sameSettings(request, { ...request, ...change })).toBe(false);
  }
});
