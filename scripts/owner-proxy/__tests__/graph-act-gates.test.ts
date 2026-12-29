// Through the real graph.ts writer: a resumed plan never writes over a change made after
// its write; a resumed act's note is the judgement's own text; and a first gate that holds
// records only the verdict kept as a shadow one.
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
  MADE,
  NEW_LINK,
  OPTIONS,
  PATH,
  world,
} from "./fixtures/graph-act-world.ts";
import { cli, fakeCtx } from "./fixtures/graph-cli.ts";
import { CLOSE, config } from "./fixtures/graph-kind.ts";

const NOTE = `Owner proxy entry ${ITEM.entry_id}: Tracked. Evidence: slack:C1/1`;
const notes = (text: string) => text.split("\n").filter((l) => l.startsWith("Owner proxy entry"));

test.each([
  ["link", NEW_LINK, "retry", "requeued"],
  ["close", CLOSE.act, "retry", "requeued"],
  ["hand_on", HAND_ON, "final", "kept"],
])(
  "a %s plan whose write landed and was then reversed ends unknown with its plan, writes nothing, and settle-unknown resolves it",
  async (_, given, settled, result) => {
    const { ctx, calls, rows, deps } = world();
    const act = given as GraphAct;
    await expect(performAct(judgedOf(act), ITEM, config(), deps, OPTIONS)).rejects.toThrow();
    const plan = rows.at(-1) as GraphEntry;
    expect(await cli(argvOf(plan.reverse as string), ctx)).toMatchObject({ code: 0 });
    const now = sha256Hex(ctx.text(PATH));
    expect([H, plan.sha_expected]).not.toContain(now);

    const seen = calls.length;
    const resumed = { ...ITEM, reason: "resume" as const, revision: now, previous: plan };
    const last = await performAct(plan, resumed, config(), deps, OPTIONS);
    expect(calls.slice(seen)).toEqual(["graph read", "unknown"]);
    expect(ctx.puts).toHaveLength(2);
    const { sha_expected, reverse } = plan;
    expect(last).toMatchObject({ state: "unknown", revision: H, sha_expected, reverse });
    expect(last.reason).toBe("Tracked.");
    expect(last.cause).toContain("the record changed after a planned write");

    const store = fakeCtx({ [PATH]: ctx.text(PATH) }, {}, { entries: [...rows] });
    const settle = await cli(["settle-unknown", "--entry", last.id], store);
    expect(settle).toMatchObject({ code: 0, json: { result } });
    expect(store.puts).toEqual([]);
    expect(store.appended).toHaveLength(1);
    const row = store.appended[0] as GraphEntry;
    expect(String(row.state)).toBe(settled);
    if (settled === "final") {
      expect(row).toMatchObject({ act: last.act, revision: now, sha_after: null, reverse: null });
      expect(row.reason).toBe("Tracked.");
    } else {
      expect(row.reason).toContain("the record changed after the write");
    }
  }
);

test.each([
  [
    "a hold at the gate after its plan row",
    "graph_items is shadow now, so the act was not performed",
  ],
  ["a write that found the record changed", "the record changed before the write"],
])("the note a resumed act writes after %s is the judgement's text", async (name, cause) => {
  const { ctx, rows, deps } = world({}, false);
  const graph = deps.graph;
  let gates = 0;
  if (name.startsWith("a hold")) {
    deps.beforeWrite = async () => {
      gates += 1;
      if (gates === 4) throw new ActHeld("shadow");
    };
  } else {
    deps.graph = async (argv) =>
      argv[0] === "write" && argv.at(-1) !== "--dry-run" ? { code: 3, json: {} } : graph(argv);
  }
  await performAct(judgedOf(HAND_ON as GraphAct), ITEM, config(), deps, OPTIONS).catch((error) =>
    expect(error).toBeInstanceOf(ActHeld)
  );
  const held = rows.at(-1) as GraphEntry;
  expect(held).toMatchObject({ state: "in_progress", act: { url: MADE }, reason: "Tracked." });
  expect(held.cause).toBe(cause);

  deps.beforeWrite = undefined;
  deps.graph = graph;
  const resumed = { ...ITEM, reason: "resume" as const, previous: held };
  expect(await performAct(held, resumed, config(), deps, OPTIONS)).toMatchObject({
    state: "final",
  });
  expect(notes(ctx.text(PATH))).toEqual([NOTE]);
});

test.each([
  ["link", NEW_LINK, ["graph read", "plan", "final"]],
  ["hand_on", HAND_ON, ["graph read", "final"]],
])(
  "a first gate that finds the kind in shadow keeps the %s verdict as a shadow one, with no intent row and no write",
  async (_, act, order) => {
    const { ctx, calls, rows, deps } = world({}, false);
    deps.beforeWrite = async () => {
      throw new ActHeld("shadow");
    };
    const run = performAct(judgedOf(act as GraphAct), ITEM, config(), deps, OPTIONS);
    await expect(run).rejects.toBeInstanceOf(ActHeld);
    expect(calls).toEqual(order);
    expect(rows.map((r) => `${r.state} ${r.mode} ${r.verdict}`)).toEqual([
      `final shadow ${act.type}`,
    ]);
    expect(ctx.puts).toEqual([]);
  }
);

test.each([
  ["the kind is off", new ActHeld("off")],
  ["the proxy stopped", new Error("The proxy stopped before the graph kind's write")],
])("a first gate that finds %s records and writes nothing", async (_, held) => {
  const { ctx, calls, rows, deps } = world({}, false);
  deps.beforeWrite = async () => {
    throw held;
  };
  const run = performAct(judgedOf(NEW_LINK as GraphAct), ITEM, config(), deps, OPTIONS);
  await expect(run).rejects.toBe(held);
  expect(calls).toEqual(["graph read", "plan"]);
  expect(rows).toEqual([]);
  expect(ctx.puts).toEqual([]);
});
