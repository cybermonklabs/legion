import { expect, test } from "bun:test";
import { DispatchServiceError } from "@legion/envoy-client/dispatch-http";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { createLegionDaemonClient } from "./daemon-client";
import {
  type GoalContextInput,
  omittedRecords,
  readGoalContext,
  readGoalState,
} from "./goal-context";

const ROOT = "ACME-1";
const CHILD = "ACME-2";
const WHEN = new Date("2026-12-01T00:00:00Z");
const moves = (minutes: number) => new Date(WHEN.getTime() - minutes * 60_000).toISOString();
const goal = { openedAt: moves(10080), nextCheckAt: moves(-60) };
const atIssue = `/api/v2/issues/${ROOT}`;
const atOutcome = `${atIssue}/artifacts?slug=goal-check-md`;
const atReviews = "/api/v2/artifacts/spec/reviews";
const atVersion = (doc: string, number: number) => `/api/v2/artifacts/${doc}?version=${number}`;
const encoder = new TextEncoder();
const units = (text: string) => [...text].length;
const headline = (n: number) =>
  `R${n}. ${"Keep the result readable. ".repeat(n > 35 ? 3 : 1).trimEnd()}`;

function spec(version: number, count = 60) {
  let markdown = `## Summary\n\nSpec ${version} ${"🦉".repeat(3_000)}\n\n## Requirements\n\n`;
  const blocks = Array.from({ length: count }, (_, i) => {
    const n = i + 1;
    const id = `r${n}`;
    const from = encoder.encode(markdown).length;
    const title = n === 1 ? "**R1.** Keep the result readable." : `**${headline(n)}**`;
    markdown += `:::requirement{#${id}}\n${title} The body must not enter context.\n:::\n\n`;
    return { type: "requirement", id, from, to: encoder.encode(markdown).length };
  });
  return { slug: "spec", selected_version: { number: version }, markdown, blocks };
}

function plan(slug: string, version: number, serves: readonly number[]) {
  return {
    slug,
    selected_version: { number: version },
    markdown: "Plan body must not enter context.",
    blocks: serves.map((n, i) => ({
      type: "plan_task",
      id: `task-${i}`,
      from: 0,
      to: 0,
      attributes: [
        { name: "serves", value: `dispatch://${ROOT}/spec#b-${n === 35 ? "r%33%35@v3" : `r${n}`}` },
      ],
    })),
  };
}

const person = { kind: "person", actor: { kind: "user", id: "owner" } };

function goalCheck(version: number, markdown: string) {
  return {
    id: "goal-check",
    slug: "goal-check-md",
    latest_version: version,
    version,
    markdown,
    unsettled: false,
  };
}

function answered(docs: ReadonlyMap<string, unknown>, path: string): unknown {
  const { pathname, searchParams } = new URL(path, "http://dispatch.test");
  const include = searchParams.get("include")?.split(",") ?? [];
  const kept = ["slug", "version"].filter((name) => searchParams.has(name));
  const query = kept.map((name) => `?${name}=${searchParams.get(name)}`).join("");
  const held = docs.get(pathname + query);
  if (held === undefined) throw new Error(`Unexpected Dispatch route: ${path}`);
  const shown = (row: object) => {
    if (!("markdown" in row)) return row;
    const { markdown, version, unsettled, blocks, ...own } = row as Record<string, unknown>;
    return {
      ...own,
      ...(include.includes("text") ? { markdown, version, unsettled } : { unsettled: null }),
      ...(include.includes("blocks") ? { blocks } : {}),
    };
  };
  if (!Array.isArray(held)) return shown(held as object);
  const offset = Number(searchParams.get("offset") ?? 0);
  const limit = Math.min(Number(searchParams.get("limit") ?? 50), 200);
  return {
    items: held.slice(offset, offset + limit).map(shown),
    total: held.length,
    limit,
    offset,
  };
}

function fixture({ defaultTask = false, taskCount = 300, requirementCount = 60 } = {}) {
  const phase = {
    phase: "reviewing",
    status: "in_progress",
    priority: null,
    resolvedPriority: null,
  } as const;
  const tasks = Array.from({ length: taskCount }, (_, i) => ({
    id: `selected-${String(i).padStart(3, "0")}`,
    state: "running",
    lastMovedAt: i === 0 ? moves(60 * 48) : moves(300 - i),
    // selected-000's worker is between turns, selected-001's is in a turn, and any later task has none.
    ...(i === 0
      ? { claim: "reviewer-a", workerState: "running", workerInTurn: false, role: "reviewer" }
      : {}),
    ...(i === 1
      ? { claim: "reviewer-b", workerState: "running", workerInTurn: true, role: "reviewer" }
      : {}),
  }));
  const state = {
    issues: {
      [ROOT]: {
        ...phase,
        tree: ROOT,
        goal,
        plan: defaultTask
          ? { version: 1, source: "default" }
          : { document: "root-plan", version: 7, source: "document" },
        tasks: [...tasks, { id: "ended", state: "done" }, { id: "left", state: "left" }],
        workers: { reviewer: { claim: { state: "working" as const } } },
      },
      [CHILD]: {
        ...phase,
        tree: ROOT,
        plan: { document: "child-plan", version: 1, source: "document" },
        tasks: [{ id: "child", state: "pending" }],
      },
      "ACME-3": { ...phase, tree: "ACME-3", tasks: [{ id: "other-tree", state: "running" }] },
    },
  };
  const docs = new Map<string, unknown>([
    [atIssue, { primary_artifact_id: "spec" }],
    [
      atReviews,
      [
        {
          id: "third",
          version: 4,
          state: "approved",
          kind: "plan_review",
          actor: { kind: "user", id: "reviewer" },
        },
        {
          id: "second",
          version: 4,
          state: "approved",
          kind: "person",
          actor: { kind: "session", id: "worker" },
        },
        { id: "first", version: 3, state: "approved", ...person },
      ],
    ],
    [atVersion("spec", 3), spec(3, requirementCount)],
    [atVersion("spec", 4), spec(4, requirementCount)],
    [atVersion("spec", 5), spec(5, requirementCount)],
    [
      atVersion("root-plan", 7),
      plan(
        "selected-plan",
        7,
        Array.from({ length: 33 }, (_, i) => i + 1)
      ),
    ],
    [atVersion("root-plan", 8), plan("selected-plan", 8, [60])],
    [atVersion("child-plan", 1), plan("child-selected-plan", 1, [34, 35])],
    [
      atOutcome,
      [
        goalCheck(
          2,
          `# Goal check\n\n## Outcome\n\n${"y".repeat(2_000)}\n\n## Loop breaker\n\nNot the outcome.`
        ),
      ],
    ],
  ]);
  const calls: string[] = [];
  const input: GoalContextInput = {
    root: ROOT,
    state,
    now: () => WHEN.getTime(),
    dispatch: {
      readRoute: async (path) => {
        calls.push(path);
        return { status: 200, payload: answered(docs, path) };
      },
    },
  };
  return { input, docs, calls, tasks };
}

async function textOf(input: GoalContextInput) {
  const result = await readGoalContext(input);
  if (result.kind !== "read") throw new Error(JSON.stringify(result));
  return result.text;
}

function section(text: string, title: string) {
  return text.split(`## ${title}\n`)[1]?.split("\n\n## ")[0]?.split("\n\n")[0] ?? "";
}

function cut(text: string, part: string) {
  const line = text.split("\n").find((line) => line.includes(`with part "${part}"`));
  if (line === undefined) throw new Error(`No cut for ${part}`);
  return {
    count: Number(/\b(\d+) \D+ left out:/.exec(line)?.[1]),
    after: / and after "([^"]+)"/.exec(line)?.[1],
  };
}

test("the approved spec and selected plans are read at their immutable versions, not the latest drafts", async () => {
  const { input, docs, calls } = fixture();
  const before = await textOf(input);
  expect(before).toContain("Approved spec version: 3");
  expect(before).toContain("Spec 3");
  expect(before).toContain("dispatch://ACME-1/artifact/spec@v3");
  expect(before).toContain("dispatch://ACME-1/artifact/selected-plan@v7");
  expect(before).toContain("- r1: R1. Keep the result readable.");
  expect(before).toContain("- r2: R2. Keep the result readable.");
  expect(before).not.toContain("The body must not enter context.");
  expect(before).toContain("60 requirements; 25 unlinked; 301 open tasks");
  expect(before).not.toContain("Plan body");
  expect(before).not.toContain("Not the outcome");
  expect(calls.sort()).toEqual(
    [
      `${atIssue}?exclude=artifacts`,
      `${atReviews}?limit=200&offset=0`,
      `${atVersion("spec", 3)}&include=text,blocks`,
      `${atVersion("root-plan", 7)}&include=text,blocks`,
      `${atVersion("child-plan", 1)}&include=text,blocks`,
      `${atOutcome}&include=text`,
    ].sort()
  );

  docs.set(atReviews, [
    { id: "third", version: 5, state: "approved", ...person },
    { id: "second", version: 4, state: "changes_requested", ...person },
    { id: "first", version: 3, state: "approved", ...person },
  ]);
  const after = await textOf(input);
  expect(after).toContain("Approved spec version: 5");
  expect(after).toContain("Spec 5");
});

test("the newest review of a version decides, also where the reviews fill more than one page", async () => {
  const { input, docs, calls } = fixture({ taskCount: 1, requirementCount: 1 });
  const planReviews = Array.from({ length: 448 }, (_, i) => ({
    id: `plan-review-${i}`,
    version: 5,
    state: "approved",
    kind: "plan_review",
    actor: { kind: "user", id: "reviewer" },
  }));
  const withdrawn = { id: "newest", version: 5, state: "changes_requested", ...person };
  const approved = { id: "older", version: 5, state: "approved", ...person };
  const standing = { id: "oldest", version: 3, state: "approved", ...person };
  docs.set(atReviews, [withdrawn, ...planReviews, approved, standing]);

  expect(await textOf(input)).toContain("Approved spec version: 3");
  expect(calls.filter((path) => path.startsWith(atReviews))).toEqual(
    [0, 199, 398].map((offset) => `${atReviews}?limit=200&offset=${offset}`)
  );

  docs.set(atReviews, [approved, ...planReviews, withdrawn, standing]);
  expect(await textOf(input)).toContain("Approved spec version: 5");
});

test("a spec, a plan or a goal check that comes without its text or its blocks fails the goal context", async () => {
  for (const [at, member] of [
    [atVersion("spec", 3), "markdown"],
    [atVersion("spec", 3), "blocks"],
    [atVersion("root-plan", 7), "blocks"],
    [atOutcome, "markdown"],
  ] as const) {
    const { input, docs } = fixture({ taskCount: 1, requirementCount: 1 });
    const held = docs.get(at);
    const bare = (row: unknown) => ({ ...(row as object), [member]: undefined });
    docs.set(at, Array.isArray(held) ? held.map(bare) : bare(held));
    const read = await readGoalContext(input);
    expect(read, `${at} without ${member}`).toMatchObject({
      kind: "failed",
      reason: expect.stringContaining("unexpected shape"),
    });
  }
});

test("open plan tasks show their state, worker activity and last movement", async () => {
  const text = await textOf(fixture({ taskCount: 3 }).input);
  expect(section(text, "Open plan tasks and their state").split("\n")).toEqual([
    "- ACME-2/child: pending; worker not working; never moved",
    "- ACME-1/selected-000: running; worker not working; moved 2 days ago",
    "- ACME-1/selected-001: running; worker working; moved 4 hours ago",
    "- ACME-1/selected-002: running; worker not working; moved 4 hours ago",
  ]);
  // The spec's R4 asks only whether a worker is working on the task now, which is the daemon's
  // workerInTurn. A worker between turns and no worker at all both answer no, so they print the same
  // words on purpose: do not give them different lines.
  const workerOf = (id: string) =>
    section(text, "Open plan tasks and their state")
      .split("\n")
      .find((line) => line.startsWith(`- ACME-1/${id}:`))
      ?.split("; ")[1];
  const [betweenTurns, inTurn, noWorker] = ["selected-000", "selected-001", "selected-002"].map(
    workerOf
  );
  expect(inTurn).toBe("worker working");
  expect(betweenTurns).toBe("worker not working");
  expect(noWorker).toBe(betweenTurns);
  expect(text.split("\n")[0]).toBe("Legion runtime: goal context");
  expect(text).not.toContain("other-tree");
  expect(text).not.toContain("ACME-1/ended");
  expect(text).not.toContain("ACME-1/left");
});

test("child plan links still count when the root runs its default task", async () => {
  const text = await textOf(fixture({ defaultTask: true, taskCount: 0 }).input);
  expect(text).toContain("The root runs the default task: no plan document, no links.");
  expect(text).not.toContain("selects no plan");
  expect(text).toContain("60 requirements; 58 unlinked; 1 open tasks");
});

test("every size cap counts Unicode characters and the cuts return the omitted records only", async () => {
  const { input, tasks } = fixture();
  const text = await textOf(input);
  expect(text.startsWith("Legion runtime: goal context")).toBe(true);
  expect(units(text)).toBeLessThanOrEqual(8_000);
  expect(units(text.split("\n\n")[0] ?? "")).toBeLessThanOrEqual(600);
  expect(units(section(text, "Summary"))).toBeLessThanOrEqual(1_500);
  expect(units(section(text, "Last goal-check outcome"))).toBeLessThanOrEqual(800);
  expect(units(section(text, "Unlinked requirements"))).toBeLessThanOrEqual(1_000);
  expect(text).not.toContain("�");

  const taskCut = cut(text, "tasks");
  const omittedTasks = await omittedRecords(input, "tasks", taskCut.after);
  expect(omittedTasks).toHaveLength(taskCut.count);
  const kept = new Set(
    Array.from(text.matchAll(/^- (ACME-\d+\/[^:]+): (?:pending|running);/gm), (m) => m[1])
  );
  const ordered = ["ACME-2/child", ...tasks.map((task) => `${ROOT}/${task.id}`)];
  expect(kept.has("ACME-1/selected-000")).toBe(true);
  expect(omittedTasks.map((line) => line.split(":")[0])).toEqual(
    ordered.filter((id) => !kept.has(id)).map((id) => `- ${id}`)
  );

  const unlinkedCut = cut(text, "unlinked");
  const omittedUnlinked = await omittedRecords(input, "unlinked", unlinkedCut.after);
  expect(omittedUnlinked).toHaveLength(unlinkedCut.count);
  expect(omittedUnlinked.at(-1)).toBe(`- r60: ${headline(60)}`);
  expect(omittedUnlinked.some((line) => /^- r(33|34|35):/.test(line))).toBe(false);
});

test("the remaining task lines give way before the requirement headlines do", async () => {
  const { input } = fixture({ requirementCount: 120 });
  const text = await textOf(input);
  expect(text).not.toContain("ACME-1/selected-000");
  const headCut = cut(text, "headlines");
  const omitted = await omittedRecords(input, "headlines", headCut.after);
  expect(omitted).toHaveLength(headCut.count);
  const kept = new Set(
    Array.from(section(text, "Requirement headlines").matchAll(/^- (r\d+):/gm), (m) => m[1])
  );
  expect(omitted.map((line) => line.split(":")[0])).toEqual(
    Array.from({ length: 120 }, (_, i) => `r${i + 1}`)
      .filter((id) => !kept.has(id))
      .map((id) => `- ${id}`)
  );
});

test("for an agent that the launcher runs, each part left out names the dispatch command that reads it, not the legion tool", async () => {
  const legionTool = /legion[`]* tool|read_goal_context|with part "/;
  const omitted =
    /^(?:… rest: )?\d+ (task lines|requirement headlines|unlinked requirements) left out: (.*)$/gm;
  const commands = new Map<string, string>();
  for (const { input } of [fixture(), fixture({ requirementCount: 120 })]) {
    expect(await textOf(input)).toMatch(legionTool);
    const text = await textOf({ ...input, byCommand: true });
    expect(text).not.toMatch(legionTool);
    expect(text).toMatch(/^Plan: \S+@v\d+$/m);
    for (const [, part, words] of text.matchAll(omitted)) commands.set(part ?? "", words ?? "");
  }
  expect(Object.fromEntries(commands)).toEqual({
    "task lines": "read each issue's tasks with `dispatch steps --issue <issue>`",
    "requirement headlines": "read them in the spec above with `dispatch doc-read --ref <spec>`",
    "unlinked requirements":
      "compare the spec's requirements with the `serves` of each task in the plans above, which `dispatch doc-read --ref <plan>` prints",
  });
});

test("a failed Dispatch read fails the goal context, and a child does not read Dispatch", async () => {
  const { input, docs, calls } = fixture();
  expect(await readGoalContext({ ...input, root: CHILD })).toEqual({ kind: "closed" });
  expect(calls).toEqual([]);
  docs.delete(atVersion("root-plan", 7));
  expect(await readGoalContext(input)).toMatchObject({ kind: "failed" });
});

test("the outcome is read from the last saved version, not unsettled text", async () => {
  const { input, docs } = fixture({ taskCount: 1, requirementCount: 1 });
  docs.set(atOutcome, [{ ...goalCheck(2, "## Outcome\nUnsettled note"), unsettled: true }]);
  docs.set(atVersion("goal-check", 2), {
    selected_version: { number: 2 },
    markdown:
      "```md\n## Outcome\nNot a heading\n```\n\n## Outcome\nThe saved decision.\n\n## Loop breaker\nNot part of the outcome.",
  });
  const text = await textOf(input);
  expect(text).toContain("The saved decision.");
  expect(text).not.toContain("Not a heading");
  expect(text).not.toContain("Unsettled note");
  expect(text).not.toContain("Not part of the outcome");
});

test("a saved goal-check document without an outcome does not hide the goal or open tasks", async () => {
  const { input, docs } = fixture({ taskCount: 1, requirementCount: 1 });
  docs.set(atOutcome, [goalCheck(2, "## Loop breaker\n\nNo outcome was recorded.")]);
  const text = await textOf(input);
  expect(text).toContain("Approved spec version: 3");
  expect(text).toContain("ACME-1/selected-000");
  expect(text).toContain("goal-check.md version 2 has no Outcome section.");
});

test("only an issue that holds no saved goal check is read as no goal check yet", async () => {
  const { input, docs } = fixture({ taskCount: 1, requirementCount: 1 });
  const unsaved = { ...goalCheck(1, ""), latest_version: null, version: undefined };
  const sameName = { ...goalCheck(1, "## Outcome\nAnother document."), slug: "goal-check-md-2" };
  for (const rows of [[], [{ ...unsaved, unsettled: true }], [sameName]]) {
    docs.set(atOutcome, rows);
    expect(await textOf(input)).toContain("No goal check yet.");
  }
  docs.set(atOutcome, [sameName, goalCheck(2, "## Outcome\nThe goal check.")]);
  expect(await textOf(input)).toContain("The goal check.");

  const withoutOutcome = (code: string, status: number): GoalContextInput => ({
    ...input,
    dispatch: {
      readRoute: (path) => {
        if (path.startsWith(atOutcome))
          throw new DispatchServiceError(code, status, "Outcome read refused");
        return input.dispatch.readRoute(path);
      },
    },
  });
  for (const [code, status] of [
    ["ISSUE_NOT_FOUND", 404],
    ["INTERNAL", 500],
  ] as const)
    expect(await readGoalContext(withoutOutcome(code, status))).toMatchObject({ kind: "failed" });
});

const READER = { claimToken: "legion-acme-acme-1-architect", secret: fixtureSecret("claim") };
const GOAL_VIEW_REFUSAL =
  "GET /legion/v1/state?view=goal failed with 502: goal task state unavailable";

// goalViewDaemon answers the goal view of the root's tree with the refusal given, and the root's plain
// record with the daemon's own rows: the goal if asked for, and the plan and task an import read,
// which the goal view refused to answer.
function goalViewDaemon(
  refusal: { status: number; error: string; code?: string; reason?: string },
  withGoal: boolean
) {
  const asked: string[] = [];
  const record = {
    phase: "reviewing",
    status: "in_progress",
    priority: null,
    resolvedPriority: null,
    tree: ROOT,
    ...(withGoal ? { goal } : {}),
    plan: { document: "root-plan", version: 7, source: "document" },
    tasks: [{ id: "copied-by-the-import", state: "running" }],
  };
  const daemon = createLegionDaemonClient("http://daemon.test", {
    pluginContract: 60,
    fetch: (async (input: Parameters<typeof fetch>[0]) => {
      const url = new URL(input.toString());
      asked.push(`${url.pathname}${url.search}`);
      if (url.pathname === "/legion/v1/state") {
        const { status, ...body } = refusal;
        return Response.json(body, { status });
      }
      if (url.pathname === `/legion/v1/issues/${ROOT}/record`) return Response.json(record);
      return Response.json({ error: `no route ${url.pathname}` }, { status: 404 });
    }) as typeof fetch,
  });
  return { daemon, asked };
}

// The causes the daemon names in its goal view's refusal (readNativeGoalPlans in
// packages/daemon/internal/api/goal_tasks.go, whose test holds each body to these words), for the
// root ACME-1.
const GOAL_VIEW_REASONS: Readonly<Record<string, string>> = {
  "Dispatch holds no workflow for the root": `Dispatch holds no workflow for ${ROOT}, an issue imported into Dispatch's task workflow`,
  "Dispatch holds no state for the selected plan's tasks": `Dispatch omitted 2 selected goal tasks for ${ROOT}, an issue imported into Dispatch's task workflow`,
  "Dispatch selects a step-based plan": `Dispatch selected a step-based plan for ${ROOT}, an issue imported into Dispatch's task workflow`,
  "the daemon has no Dispatch workflow reader": `no Dispatch workflow reader is configured for ${ROOT}, an issue imported into Dispatch's task workflow`,
  "the daemon's read of Dispatch fails": `read the selected goal plan of ${ROOT}: GET /api/v2/issues/${ROOT}/workflow: HTTP 500 Internal Server Error`,
};

test("where the goal view's 502 names its cause, the goal context and the cuts give that cause with the refusal, for each cause the daemon names", async () => {
  for (const [name, reason] of Object.entries(GOAL_VIEW_REASONS)) {
    const { input } = fixture({ requirementCount: 120 });
    const { daemon, asked } = goalViewDaemon(
      { status: 502, error: "goal task state unavailable", reason },
      true
    );

    const read = await readGoalState(daemon, READER, ROOT);

    const shown = `${GOAL_VIEW_REFUSAL} (reason: ${reason})`;
    expect(asked, name).toEqual(["/legion/v1/state?view=goal", `/legion/v1/issues/${ROOT}/record`]);
    expect(read.tasksUnreadable, name).toBe(shown);
    const result = await readGoalContext({ ...input, ...read });
    if (result.kind !== "partial") throw new Error(`${name}: ${JSON.stringify(result)}`);
    expect(result.reason, name).toBe(shown);
    expect(section(result.text, "Open plan tasks and their state"), name).toBe(
      `Could not be read: ${shown}`
    );
    expect(section(result.text, "Unlinked requirements"), name).toBe(`Could not be read: ${shown}`);
    await expect(omittedRecords({ ...input, ...read }, "tasks"), name).rejects.toThrow(
      `The goal context's task lines could not be read: ${shown}`
    );
    await expect(omittedRecords({ ...input, ...read }, "unlinked"), name).rejects.toThrow(
      `The goal context's unlinked requirements could not be read: ${shown}`
    );
  }
});

// goalViewAnswering answers the goal view of the root's tree with the state given.
function goalViewAnswering(state: unknown) {
  return createLegionDaemonClient("http://daemon.test", {
    pluginContract: 60,
    fetch: (async (input: Parameters<typeof fetch>[0]) => {
      const url = new URL(input.toString());
      if (url.pathname === "/legion/v1/state" && url.search === "?view=goal") {
        return Response.json(state);
      }
      return Response.json({ error: `no route ${url.pathname}${url.search}` }, { status: 404 });
    }) as typeof fetch,
  });
}

test("through the goal view, an imported root that Dispatch selects no plan for is said to run no task, while a root that runs its default task keeps the default task's sentence", async () => {
  const { input } = fixture({ defaultTask: true, taskCount: 0 });
  const child = {
    tree: ROOT,
    plan: { document: "child-plan", version: 1, source: "document" },
    tasks: [{ id: "child", state: "pending" }],
  };
  const unplanned = `Dispatch selects no plan for ${ROOT} yet; the root runs no task.`;
  const defaulted = "The root runs the default task: no plan document, no links.";
  for (const [name, root, want, not] of [
    ["imported root", { tree: ROOT, goal, noPlanSelected: true }, unplanned, defaulted],
    [
      "default-task root",
      { tree: ROOT, goal, plan: { version: 1, source: "default" } },
      defaulted,
      unplanned,
    ],
  ] as const) {
    const read = await readGoalState(
      goalViewAnswering({ issues: { [ROOT]: root, [CHILD]: child } }),
      READER,
      ROOT
    );
    expect(read.tasksUnreadable, name).toBeUndefined();
    const text = await textOf({ ...input, ...read });
    const head = text.split("\n\n")[0]?.split("\n") ?? [];
    expect(head, name).toContain(want);
    expect(text, name).not.toContain(not);
    expect(head, name).toContain("Plan: dispatch://ACME-2/artifact/child-selected-plan@v1");
    expect(text, name).toContain("- ACME-2/child: pending; worker not working; never moved");
  }
});

test("where the daemon's goal view refuses with 502, the goal context keeps the goal, the approved spec, its links and the requirement headlines, and says why the plans and tasks are missing", async () => {
  const { input, calls } = fixture({ requirementCount: 120 });
  const { daemon, asked } = goalViewDaemon(
    { status: 502, error: "goal task state unavailable" },
    true
  );

  const read = await readGoalState(daemon, READER, ROOT);

  expect(asked).toEqual(["/legion/v1/state?view=goal", `/legion/v1/issues/${ROOT}/record`]);
  expect(read.tasksUnreadable).toBe(GOAL_VIEW_REFUSAL);
  const result = await readGoalContext({ ...input, ...read });
  if (result.kind !== "partial") throw new Error(JSON.stringify(result));
  expect(result.reason).toBe(GOAL_VIEW_REFUSAL);
  const { text } = result;
  expect(text.split("\n\n")[0]?.split("\n")).toEqual([
    "Legion runtime: goal context",
    "Deliver the approved spec as fast as possible without compromising its goals.",
    "Approved spec version: 3",
    "Spec: dispatch://ACME-1/artifact/spec@v3",
    "Goal check: dispatch://ACME-1/artifact/goal-check-md",
    "120 requirements; the plans, unlinked requirements and open tasks could not be read",
  ]);
  expect(section(text, "Requirement headlines").split("\n")[0]).toBe(
    "- r1: R1. Keep the result readable."
  );
  expect(section(text, "Last goal-check outcome")).toStartWith("yyy");
  expect(section(text, "Open plan tasks and their state")).toBe(
    `Could not be read: ${GOAL_VIEW_REFUSAL}`
  );
  expect(section(text, "Unlinked requirements")).toBe(`Could not be read: ${GOAL_VIEW_REFUSAL}`);
  expect(text).not.toContain("None.");
  expect(text).not.toContain("copied-by-the-import");
  expect(text).not.toContain("Plan: dispatch://");
  expect(text).not.toContain("default task");
  expect(calls.filter((path) => path.includes("-plan"))).toEqual([]);
  const headCut = cut(text, "headlines");
  expect(await omittedRecords({ ...input, ...read }, "headlines", headCut.after)).toHaveLength(
    headCut.count
  );
  await expect(omittedRecords({ ...input, ...read }, "tasks")).rejects.toThrow(
    `The goal context's task lines could not be read: ${GOAL_VIEW_REFUSAL}`
  );
  await expect(omittedRecords({ ...input, ...read }, "unlinked")).rejects.toThrow(
    `The goal context's unlinked requirements could not be read: ${GOAL_VIEW_REFUSAL}`
  );
});

test("where the daemon's goal view refuses with 502 and the root's record holds no goal, the goal context adds nothing", async () => {
  const { input, calls } = fixture();
  const { daemon } = goalViewDaemon({ status: 502, error: "goal task state unavailable" }, false);

  const read = await readGoalState(daemon, READER, ROOT);

  expect(await readGoalContext({ ...input, ...read })).toEqual({ kind: "closed" });
  expect(calls).toEqual([]);
});

test("a goal view that answers is read alone, and any failure of it but the daemon's uncoded 502 refusal of the tree's tasks, another JSON 502 included, fails the goal state read", async () => {
  const answered: string[] = [];
  const answering = createLegionDaemonClient("http://daemon.test", {
    pluginContract: 60,
    fetch: (async (input: Parameters<typeof fetch>[0]) => {
      const url = new URL(input.toString());
      answered.push(`${url.pathname}${url.search}`);
      return Response.json({ issues: { [ROOT]: { tree: ROOT, goal } } });
    }) as typeof fetch,
  });
  expect(await readGoalState(answering, READER, ROOT)).toEqual({
    state: { issues: { [ROOT]: { tree: ROOT, goal } } },
  });
  expect(answered).toEqual(["/legion/v1/state?view=goal"]);

  for (const refusal of [
    { status: 504, error: "state unavailable" },
    { status: 500, error: "state unavailable" },
    { status: 503, error: "state changed while reading" },
    // A JSON 502 from a proxy in front of the daemon says nothing about the tree's tasks.
    { status: 502, error: "upstream unavailable" },
    // The daemon's own goal-task refusal carries no code: a coded 502 is another answer of its.
    { status: 502, error: "goal task state unavailable", code: "DISPATCH_FAILED" },
    // A reason does not make a coded 502 the refusal either.
    {
      status: 502,
      error: "goal task state unavailable",
      code: "DISPATCH_FAILED",
      reason: `read the selected goal plan of ${ROOT}: GET /api/v2/issues/${ROOT}/workflow: HTTP 500 Internal Server Error`,
    },
  ]) {
    const { daemon, asked } = goalViewDaemon(refusal, true);
    const coded = refusal.code === undefined ? "" : ` ${refusal.code}`;
    const given = "reason" in refusal ? ` (reason: ${refusal.reason})` : "";
    await expect(readGoalState(daemon, READER, ROOT)).rejects.toThrow(
      `GET /legion/v1/state?view=goal failed with ${refusal.status}${coded}: ${refusal.error}${given}`
    );
    expect(asked).toEqual(["/legion/v1/state?view=goal"]);
  }
});

// stateAnswerDaemon answers the goal view of the root's tree with the status, body and content type
// given, and the root's plain record as given: a JSON body, or a status and body for a failed read.
function stateAnswerDaemon(
  state: { status: number; body: string; type: string },
  record: { status: number; body: unknown } = {
    status: 200,
    body: {
      phase: "reviewing",
      status: "in_progress",
      priority: null,
      resolvedPriority: null,
      tree: ROOT,
      goal,
    },
  }
) {
  const asked: string[] = [];
  const daemon = createLegionDaemonClient("http://daemon.test", {
    pluginContract: 60,
    fetch: (async (input: Parameters<typeof fetch>[0]) => {
      const url = new URL(input.toString());
      asked.push(`${url.pathname}${url.search}`);
      if (url.pathname === "/legion/v1/state") {
        return new Response(state.body, {
          status: state.status,
          headers: { "content-type": state.type },
        });
      }
      if (url.pathname === `/legion/v1/issues/${ROOT}/record`) {
        return Response.json(record.body, { status: record.status });
      }
      return Response.json({ error: `no route ${url.pathname}` }, { status: 404 });
    }) as typeof fetch,
  });
  return { daemon, asked };
}

test("a 502 whose body is not the daemon's refusal shape fails the goal state read, and the root's record is not read", async () => {
  const { daemon, asked } = stateAnswerDaemon({
    status: 502,
    body: "<html><body><h1>502 Bad Gateway</h1></body></html>",
    type: "text/html",
  });
  await expect(readGoalState(daemon, READER, ROOT)).rejects.toThrow(
    "GET /legion/v1/state?view=goal failed with 502: a body of"
  );
  expect(asked).toEqual(["/legion/v1/state?view=goal"]);
});

test("where the goal view refuses and the root's record read fails, the goal state read fails with the record's error rather than answer a closed goal", async () => {
  const { daemon, asked } = stateAnswerDaemon(
    {
      status: 502,
      body: JSON.stringify({ error: "goal task state unavailable" }),
      type: "application/json",
    },
    { status: 500, body: { error: "state unavailable" } }
  );
  await expect(readGoalState(daemon, READER, ROOT)).rejects.toThrow(
    `GET /legion/v1/issues/${ROOT}/record failed with 500: state unavailable`
  );
  expect(asked).toEqual(["/legion/v1/state?view=goal", `/legion/v1/issues/${ROOT}/record`]);
});
