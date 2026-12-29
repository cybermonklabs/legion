// An act's graph write, through the real graph.ts writer: its plan is recorded before the
// write, and a resume after a lost final row writes nothing again.
import { expect, test } from "bun:test";
import { performAct } from "../../../skills/owner-proxy/scripts/kinds/graph-items/act.ts";
import {
  type GraphAct,
  type GraphEntry,
  type GraphVerdict,
  parseGraphEntry,
} from "../../../skills/owner-proxy/scripts/kinds/graph-items/entry.ts";
import { sha256Hex } from "../../../skills/owner-proxy/scripts/kinds/graph-items/frontmatter.ts";
import { cli, fakeCtx, RECORD } from "./fixtures/graph-cli.ts";
import { CLOSE, config, entry, LINK, NOW, work } from "./fixtures/graph-kind.ts";

const PATH = "q/a.md";
const H = sha256Hex(RECORD);
const ITEM = work(PATH, { mode: "decide", revision: H });
const MADE = "https://dispatch.example/issues/REC-9";
const HAND_ON = { type: "hand_on", via: "issue", url: "", to: "legion", tracked_by: "" };
const NEW_LINK = { type: "link", urls: ["https://dispatch.example/issues/ACME-4"] };
const judgedOf = (act: GraphAct) =>
  entry({
    id: ITEM.entry_id,
    item: PATH,
    mode: "decide",
    verdict: act.type as GraphVerdict,
    act,
    evidence: ["slack:C1/1"],
    reason: "Tracked.",
  });

// One record behind the real writer; the first final row's append fails.
function world(put: Parameters<typeof fakeCtx>[1] = {}) {
  const ctx = fakeCtx({ [PATH]: RECORD }, put);
  const calls: string[] = [];
  const rows: GraphEntry[] = [];
  let lose = true;
  const deps = {
    graph: async (argv: string[]) => {
      calls.push(argv.at(-1) === "--dry-run" ? "plan" : `graph ${argv[0]}`);
      const { code, json } = await cli(argv, ctx);
      return { code, json };
    },
    dispatch: async (argv: string[]) => {
      calls.push(`dispatch ${argv[0]}`);
      return { code: 0, stdout: `Created REC-9: Renew a → ${MADE}\n` };
    },
    appendEntry: async (e: GraphEntry) => {
      if (e.state === "final" && lose) {
        lose = false;
        calls.push("final lost");
        throw new Error("the day document refused the append");
      }
      calls.push(e.state);
      rows.push(parseGraphEntry(e));
    },
    now: () => NOW,
    repoProjects: new Map<string, string>(),
  };
  return { ctx, calls, rows, deps };
}

test.each([
  ["link", NEW_LINK, ["--remove-tracked-by"]],
  ["close", CLOSE.act, ["--status open"]],
  ["hand_on", HAND_ON, ["--remove-tracked-by"]],
])(
  "a %s act whose graph write landed and whose final row was lost ends in a final row with its reverse, and no second write or note",
  async (_, given, undoes) => {
    const act = given as GraphAct;
    const { ctx, calls, rows, deps } = world();
    const options = { dryRunAsks: false };
    const run = performAct(judgedOf(act), ITEM, config(), deps, options);
    await expect(run).rejects.toThrow("refused");
    const landed = ctx.text(PATH);
    const after = sha256Hex(landed);
    expect(calls.slice(-4)).toEqual(["plan", "in_progress", "graph write", "final lost"]);
    expect(ctx.puts).toHaveLength(1);
    const intent = rows.at(-1) as GraphEntry;
    expect(intent).toMatchObject({ state: "in_progress", revision: H, sha_expected: after });
    expect(intent.reverse).toContain(`--expect-sha256 ${after}`);
    for (const part of undoes) expect(intent.reverse).toContain(part);

    const seen = calls.length;
    const resumed = { ...ITEM, reason: "resume" as const, revision: after, previous: intent };
    const last = await performAct(intent, resumed, config(), deps, options);
    expect(calls.slice(seen)).toEqual(["graph read", "final"]);
    expect(last).toMatchObject({ state: "final", revision: H, sha_after: after });
    expect(last.reverse).toBe(intent.reverse);
    expect(last.act).toEqual(intent.act);
    expect(ctx.puts).toHaveLength(1);
    expect(ctx.text(PATH)).toBe(landed);
    expect(calls.filter((c) => c.startsWith("dispatch"))).toHaveLength(
      act.type === "hand_on" ? 1 : 0
    );
  }
);

test("a link the record already holds ends in a final row and makes no write", async () => {
  const { ctx, calls, rows, deps } = world();
  const options = { dryRunAsks: false };
  await expect(
    performAct(judgedOf(LINK.act as GraphAct), ITEM, config(), deps, options)
  ).rejects.toThrow();
  expect(calls).toEqual(["graph read", "plan", "final lost"]);
  expect(rows).toEqual([]);
  expect(ctx.puts).toEqual([]);
});

test("a resumed plan whose write did not land is planned again, and a write that fails again leaves no plan in its row", async () => {
  const { ctx, calls, rows, deps } = world({ put: { timedOut: true }, showAfter: RECORD });
  const act = NEW_LINK as GraphAct;
  const old = { sha_expected: "d".repeat(64), reverse: "graph.ts reverse --path q/a.md" };
  const intent = { ...judgedOf(act), state: "in_progress" as const, ...old };
  const resumed = { ...ITEM, reason: "resume" as const, previous: intent };
  const last = await performAct(intent, resumed, config(), deps, { dryRunAsks: false });
  expect(calls).toEqual(["graph read", "plan", "in_progress", "graph write", "in_progress"]);
  expect(ctx.puts).toHaveLength(1);
  expect(rows[0]?.sha_expected).not.toBe(old.sha_expected);
  expect(last).toMatchObject({ state: "in_progress", act, sha_expected: null, reverse: null });
});

test("write --dry-run answers the hash and the reverse the write then gives, and puts nothing", async () => {
  const ctx = fakeCtx({ [PATH]: RECORD });
  const args = [
    "write",
    "--path",
    PATH,
    "--expect-sha256",
    H,
    "--entry",
    "e1",
    "--status",
    "answered",
  ];
  const plan = await cli([...args, "--note", "n", "--dry-run"], ctx);
  expect(plan).toMatchObject({
    code: 0,
    json: { result: "planned", sha_before: H, sha_after: null },
  });
  expect(ctx.puts).toEqual([]);
  expect(ctx.text(PATH)).toBe(RECORD);
  const wrote = await cli([...args, "--note", "n"], ctx);
  expect(wrote.json).toMatchObject({ result: "written", sha_after: plan.json.sha_expected });
  expect(wrote.json.reverse).toBe(plan.json.reverse);
  expect(await cli(["reverse", ...args.slice(1), "--dry-run"], ctx)).toMatchObject({ code: 2 });
});
