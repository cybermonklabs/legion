// Through the real graph.ts writer: a resumed plan stays on every row that keeps its act,
// so no wake after a failed read, a held write or a refused call writes over a person's
// change to the record.
import { expect, test } from "bun:test";
import { ActHeld, performAct } from "../../../skills/owner-proxy/scripts/kinds/graph-items/act.ts";
import type {
  GraphAct,
  GraphEntry,
} from "../../../skills/owner-proxy/scripts/kinds/graph-items/entry.ts";
import { sha256Hex } from "../../../skills/owner-proxy/scripts/kinds/graph-items/frontmatter.ts";
import {
  argvOf,
  H,
  HAND_ON,
  ITEM,
  judgedOf,
  NEW_LINK,
  OPTIONS,
  PATH,
  world,
} from "./fixtures/graph-act-world.ts";
import { cli } from "./fixtures/graph-cli.ts";
import { CLOSE, config } from "./fixtures/graph-kind.ts";

const CHANGED = "the record changed after a planned write";

// A plan whose write landed and whose final row was lost.
async function landed(act: unknown) {
  const w = world();
  await expect(
    performAct(judgedOf(act as GraphAct), ITEM, config(), w.deps, OPTIONS)
  ).rejects.toThrow();
  const plan = w.rows.at(-1) as GraphEntry;
  expect(plan).toMatchObject({ state: "in_progress", revision: H });
  expect(plan.sha_expected).toBe(sha256Hex(w.ctx.text(PATH)));
  return { ...w, plan };
}

const planOf = ({ revision, sha_expected, reverse }: GraphEntry) => ({
  revision,
  sha_expected,
  reverse,
});

test.each([
  ["close", CLOSE.act],
  ["link", NEW_LINK],
])(
  "a resumed %s plan keeps its plan through a failed read, so the wake after a person reverses the write writes nothing",
  async (_, act) => {
    const { ctx, deps, plan } = await landed(act);
    const graph = deps.graph;
    deps.graph = async (argv) => (argv[0] === "read" ? { code: 2, json: {} } : graph(argv));
    const listed = { ...ITEM, reason: "resume" as const, revision: plan.sha_expected as string };
    const unread = await performAct(plan, listed, config(), deps, OPTIONS);
    expect(unread).toMatchObject({ state: "in_progress", ...planOf(plan), reason: "Tracked." });
    expect(unread.cause).toBe("graph.ts read exited 2");

    deps.graph = graph;
    expect(await cli(argvOf(plan.reverse as string), ctx)).toMatchObject({ code: 0 });
    const reopened = { ...listed, revision: sha256Hex(ctx.text(PATH)), previous: unread };
    const last = await performAct(unread, reopened, config(), deps, OPTIONS);
    expect(last).toMatchObject({ state: "unknown", ...planOf(plan) });
    expect(last.cause).toContain(CHANGED);
    expect(ctx.puts).toHaveLength(2);
  }
);

test("a resumed plan whose record a person changes between its listing and its read ends unknown with its plan", async () => {
  const { ctx, deps, plan } = await landed(CLOSE.act);
  expect(await cli(argvOf(plan.reverse as string), ctx)).toMatchObject({ code: 0 });
  const listed = { ...ITEM, reason: "resume" as const, revision: plan.sha_expected as string };
  const last = await performAct(plan, listed, config(), deps, OPTIONS);
  expect(last).toMatchObject({ state: "unknown", ...planOf(plan) });
  expect(last.cause).toContain(CHANGED);
  expect(ctx.puts).toHaveLength(2);
});

// The plan's write did not land: the record still reads the revision it was planned on.
test.each([
  ["a hold at the gate after the new plan row", "in_progress", 0],
  ["a write that found the record changed", "in_progress", 3],
  ["a write the graph refused", "unknown", 4],
])("a resumed plan whose write did not land keeps its plan after %s", async (_, state, code) => {
  const { plan } = await landed(CLOSE.act);
  const { ctx, rows, deps } = world({}, false);
  const graph = deps.graph;
  let gates = 0;
  deps.beforeWrite = async () => {
    gates += 1;
    if (code === 0 && gates === 2) throw new ActHeld("shadow");
  };
  deps.graph = async (argv) =>
    code !== 0 && argv[0] === "write" && argv.at(-1) !== "--dry-run"
      ? { code, json: { findings: ["a finding"] } }
      : graph(argv);
  const resumed = { ...ITEM, reason: "resume" as const, previous: plan };
  await performAct(plan, resumed, config(), deps, OPTIONS).catch((error) =>
    expect(error).toBeInstanceOf(ActHeld)
  );
  expect(rows.at(-1)).toMatchObject({ state, ...planOf(plan), reason: "Tracked." });
  expect(ctx.puts).toEqual([]);
});

test.each([
  ["refused", 2, "in_progress"],
  ["not confirmed", 1, "unknown"],
])(
  "a resumed plan whose dispatch call is %s keeps its plan on each row, though no writer makes such a row today",
  async (_, code, state) => {
    const { plan } = await landed(HAND_ON);
    const unmade = { ...plan, act: { ...HAND_ON } as GraphAct };
    const { rows, deps } = world({}, false);
    deps.dispatch = async () => ({ code, stdout: "" });
    const resumed = { ...ITEM, reason: "resume" as const, previous: unmade };
    await performAct(unmade, resumed, config(), deps, OPTIONS);
    expect(rows.map((r) => String(r.state))).toEqual(["unknown", state]);
    for (const row of rows) expect(row).toMatchObject(planOf(plan));
  }
);
