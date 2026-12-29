import { beforeEach, expect, test } from "bun:test";
import { existsSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { GraphConfig } from "../graph/config.ts";
import { type GraphWakeDeps, graphWake } from "../graph/graph-wake.ts";
import { readWakes } from "../graph/wakes.ts";
import { A, B, type CtxStub, config, graphCtx, NOW, openItem } from "./fixtures/graph-kind.ts";

const scratch = temporaryDirectories("graph-wake");
let state: string;
beforeEach(() => {
  state = scratch();
});

const SESSION = "01930000-0000-7000-8000-0000000000aa";

function deps(
  ctx: CtxStub,
  over: Partial<GraphWakeDeps> = {}
): GraphWakeDeps & { calls: string[] } {
  const calls: string[] = [];
  let n = 0;
  return {
    calls,
    state,
    run: graphCtx(ctx, calls),
    get: async (path) => {
      calls.push(`GET ${path}`);
      if (path === "/api/v1/settings/project-default-assignees")
        return { status: 200, body: [{ project: "REC", assignee: "ada@example.org" }] };
      if (path.startsWith("/api/v1/asks/open")) return { status: 200, body: { asks: [] } };
      return { status: 404, body: {} };
    },
    whoami: async () => {
      calls.push("dispatch whoami");
      return { ok: true, text: `Session ${SESSION} acts for ada@example.org.` };
    },
    checkJudge: async (dir) => {
      calls.push(`check judge ${dir}`);
      return null;
    },
    now: () => NOW,
    newId: () => `id-${++n}`,
    ...over,
  };
}

const wake = (c: GraphConfig, d: GraphWakeDeps) => graphWake(c, [], d);

test("graph_items off reads nothing and writes no wake", async () => {
  const d = deps({ owner: [openItem(A, "2026-11-01")] });
  expect(await wake(config({ mode: "off", declared: false }), d)).toBeNull();
  expect(d.calls).toEqual([]);
  expect(existsSync(join(state, "wakes.jsonl"))).toBe(false);
});

test("a shadow wake lists each record of both reads once and records what it read", async () => {
  const items = {
    owner: [openItem(A, "2026-11-01")],
    waiting: [openItem(A, "2026-11-01"), openItem(B, "2026-11-02")],
  };
  const d = deps(items);
  const w = await wake(config(), d);
  expect(w?.work.map((i) => [i.item, i.roles, i.entry_id])).toEqual([
    [A, ["owner", "waiting_on"], "id-1"],
    [B, ["waiting_on"], "id-2"],
  ]);
  expect(await readWakes(state)).toEqual([
    {
      at: NOW.toISOString(),
      source: "graph_items",
      ok: true,
      owner: [A],
      waiting_on: [A, B],
      items: 2,
      listed: [A, B],
      running: 0,
      waiting: 0,
      dispatch_actor: { kind: "session", id: SESSION },
    },
  ]);
});

test("an unreadable graph read is recorded as unreadable and lists nothing", async () => {
  const w = await wake(
    config(),
    deps({ owner: { code: 1, stdout: "", stderr: "", timedOut: false } })
  );
  if (w === null) throw new Error("the wake ran no read");
  expect(w.work).toEqual([]);
  expect(w.record).toMatchObject({ ok: false, reason: "ctx open --owner exited 1" });
  expect(await readWakes(state)).toEqual([w.record]);
});

test("the zero check compares with the latest wake whose graph read was readable", async () => {
  await wake(config(), deps({ owner: [], waiting: [openItem(B, "2026-11-02")] }));
  await wake(config(), deps({ owner: { code: 1, stdout: "", stderr: "", timedOut: false } }));
  const third = await wake(config(), deps({ owner: [], waiting: [] }));
  expect(third?.record).toMatchObject({
    ok: false,
    reason: `ctx open --waiting-on read 0 items where it read 1 before, and ${B} still reads open`,
  });
  const closed = await wake(
    config(),
    deps({ owner: [], waiting: [], status: { [B]: "answered" } })
  );
  expect(closed?.record.ok).toBe(true);
});

test("a judge whose settings are not isolated stops the wake before any read", async () => {
  const d = deps(
    { owner: [openItem(A, "2026-11-01")] },
    { checkJudge: async () => "the judge's advisor.enabled is true, not false" }
  );
  const w = await wake(config(), d);
  expect(w?.work).toEqual([]);
  expect(w?.record).toMatchObject({
    ok: false,
    reason: "the judge is not isolated: the judge's advisor.enabled is true, not false",
  });
  expect(d.calls).toEqual(["dispatch whoami"]);
  const clean = deps({ owner: [openItem(A, "2026-11-01")] });
  await wake(config(), clean);
  expect(clean.calls[1]).toBe(`check judge ${join(state, "judge-home", "packets")}`);
});

test.each([
  [
    { ok: false, text: "SIGN_IN_REQUIRED: sign in\nmore" },
    "dispatch whoami failed: SIGN_IN_REQUIRED: sign in",
  ],
  [
    { ok: true, text: "Dispatch answered no identity" },
    "dispatch whoami named no session: Dispatch answered no identity",
  ],
])(
  "a wake whose Dispatch actor is unknown reads nothing and records no actor",
  async (said, reason) => {
    const d = deps({ owner: [openItem(A, "2026-11-01")] }, { whoami: async () => said });
    const w = await wake(config(), d);
    expect(d.calls).toEqual([]);
    expect(w?.record).toEqual({
      at: NOW.toISOString(),
      source: "graph_items",
      ok: false,
      reason: `the wake's Dispatch actor is unknown: ${reason}`,
      dispatch_actor: null,
    });
  }
);

test("a records project whose asks reach someone else makes the wake unreadable", async () => {
  const d = deps({ owner: [openItem(A, "2026-11-01")] });
  const get = d.get;
  d.get = async (path) =>
    path === "/api/v1/settings/project-default-assignees"
      ? { status: 200, body: [{ project: "REC", assignee: "grace@example.org" }] }
      : get(path);
  const w = await wake(config(), d);
  expect(w?.work).toEqual([]);
  expect(w?.record).toMatchObject({
    ok: false,
    reason: expect.stringContaining("grace@example.org"),
  });
});
