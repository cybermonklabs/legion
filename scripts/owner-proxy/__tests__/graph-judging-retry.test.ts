import { beforeEach, expect, test } from "bun:test";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { refusalOf } from "../../owner-proxy-audit/backtest-judge.ts";
import type { GraphEntry } from "../../../skills/owner-proxy/scripts/kinds/graph-items/entry.ts";
import type { JudgeRun } from "../../../skills/owner-proxy/scripts/lib/graph-judge.ts";
import { judgeGraphItem } from "../../../skills/owner-proxy/scripts/kinds/graph-items/judging.ts";
import { A, B, CLOSE, entry, fenced, work } from "./fixtures/graph-kind.ts";
import { judging } from "./fixtures/judging-harness.ts";

const scratch = temporaryDirectories("graph-judging-retry");
let state: string;
beforeEach(() => {
  state = scratch();
});

const clean = () => ({ text: fenced(CLOSE) });

test.each([
  ["a judge that called a tool", { tools: ["read"] }, "the judge called read"],
  ["a judge that was offered tools", { declared: ["read", "write"] }, "offered read, write"],
  ["a judge whose stream shows no tool list", { declared: null }, "no tool list"],
  ["a judge with an advisor beside it", { advisor: 1 }, "an advisor ran beside the judge"],
  ["a judge with an unpriced model call", { unpriced: 1 }, "carried no price"],
  ["a judge run that failed", { failure: "the judge exited 1: refused" }, "the judge exited 1"],
] as [string, Partial<JudgeRun>, string][])(
  "%s is a retry, never a verdict",
  async (_name, run, reason) => {
    const j = judging(state, { [A]: [() => ({ ...clean(), ...run })], [B]: [clean] });
    expect(await judgeGraphItem(work(A), j.deps)).toBeNull();
    expect(await judgeGraphItem(work(B), j.deps)).toBeNull();
    const last = (item: string) => j.recorded.filter((e) => e.item === item).at(-1);
    expect(last(A)).toMatchObject({ state: "retry", reason: expect.stringContaining(reason) });
    expect(last(B)).toMatchObject({ state: "final", verdict: "close" });
  }
);

test.each([
  ["no JSON answer", "I cannot tell."],
  ["needs that are no object", fenced({ verdict: null, needs: "everything" })],
  ["an act of another type than the verdict", fenced({ ...CLOSE, verdict: "link" })],
  [
    "a link act with no URL",
    fenced({ ...CLOSE, verdict: "link", act: { type: "link", urls: [] } }),
  ],
  ["an answer whose entry passes 16 KiB", fenced({ ...CLOSE, evidence: ["\u2603".repeat(6_000)] })],
])("the parent and the backtest refuse the same answer: %s", async (_name, text) => {
  const reason = refusalOf({ verdict: null, text, excluded: null, models: [] }, A, "REC");
  expect(reason).not.toBeNull();
  const j = judging(state, { [A]: [() => ({ text })] });
  await judgeGraphItem(work(A), j.deps);
  expect(j.recorded.at(-1)).toMatchObject({ state: "retry", reason });
});

test("an answer with no verdict is a retry with the judge's reason, under the same entry id", async () => {
  const none = { verdict: null, act: null, evidence: [], reason: "The thread is cut off." };
  const j = judging(state, { [A]: [() => ({ text: fenced(none) })] });
  const item = work(A, { reason: "resume" });
  await judgeGraphItem(item, j.deps);
  expect(j.recorded.map((e) => [e.id, e.state, e.reason])).toEqual([
    [item.entry_id, "in_progress", "listed: resume"],
    [item.entry_id, "retry", "The thread is cut off."],
  ]);
});

test("evidence that cannot be read is a retry, and no judge runs", async () => {
  const j = judging(state, {}, { show: { code: 1, stdout: "", stderr: "", timedOut: false } });
  await judgeGraphItem(work(A), j.deps);
  expect(j.calls.filter((c) => c.startsWith("judge"))).toEqual([]);
  expect(j.recorded.at(-1)).toMatchObject({
    state: "retry",
    reason: `the evidence could not be read: ctx record show ${A} exited 1`,
  });
});

test("a judgement that throws is a retry naming the error", async () => {
  const j = judging(state, {
    [A]: [
      () => {
        throw new Error("judge unavailable");
      },
    ],
  });
  expect(await judgeGraphItem(work(A), j.deps)).toBeNull();
  expect(j.recorded.at(-1)).toMatchObject({
    state: "retry",
    reason: "the judgement failed: judge unavailable",
  });
});

test("in decide the chosen act comes back to be performed and is not recorded as final", async () => {
  const j = judging(state, { [A]: [clean], [B]: [clean] });
  const act = await judgeGraphItem(work(A, { mode: "decide" }), j.deps);
  expect(act).toMatchObject({ item: A, state: "final", mode: "decide", verdict: "close" });
  expect(j.recorded.filter((e) => e.item === A).map((e) => e.state)).toEqual(["in_progress"]);
  expect(await judgeGraphItem(work(B), j.deps)).toBeNull();
  expect(j.recorded.filter((e) => e.item === B).map((e) => e.state)).toEqual([
    "in_progress",
    "final",
  ]);
});

test("a judge's reversal stands only when the record body names the item's last act", async () => {
  const act = entry({ id: "e0", state: "final", ...CLOSE } as Partial<GraphEntry>);
  const reversed = () => ({
    text: fenced({ verdict: null, act: null, reason: "Undone.", reversed: true }),
  });
  const run = async (body: string) => {
    const j = judging(scratch(), { [A]: [reversed] }, { bodies: { [A]: body } });
    await judgeGraphItem(work(A), { ...j.deps, acts: new Map([[A, act]]) });
    return j.recorded.at(-1);
  };
  const line = "Reversed at the owner's word: owner proxy entry e0";
  expect(await run(`\n${line}\n`)).toMatchObject({ state: "reversed", reason: "Undone." });
  expect(await run("\nThe owner wrote again.\n")).toMatchObject({
    state: "retry",
    reason: expect.stringContaining(line),
  });
});

test("a resumed item whose entry holds an act it began goes back to be finished, never judged again", async () => {
  const url = "https://dispatch.example/issues/ACME-9";
  const act = { type: "hand_on", via: "issue", url, to: "legion", tracked_by: "" } as const;
  const begun = entry({ id: "e1", mode: "decide", verdict: "hand_on", act, reason: "r" });
  const j = judging(state, { [A]: [clean] });
  const resumed = work(A, { entry_id: "e1", reason: "resume", mode: "decide", previous: begun });
  expect(await judgeGraphItem(resumed, j.deps)).toEqual(begun);
  expect(j.recorded).toEqual([]);
  expect(j.calls.filter((c) => c.startsWith("judge"))).toEqual([]);
  const bare = work(A, { entry_id: "e1", reason: "resume", previous: entry({ id: "e1" }) });
  await judgeGraphItem(bare, j.deps);
  expect(j.recorded.map((e) => e.state)).toEqual(["in_progress", "final"]);
});
