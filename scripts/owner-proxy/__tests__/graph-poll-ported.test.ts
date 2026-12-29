// The removed runner's behaviours, each through the engine's registered graph_items kind:
// its source in the engine's own wake, its judge, and its reportSection.
import { expect, test } from "bun:test";
import { readdirSync } from "node:fs";
import { join } from "node:path";
import { latestEntries } from "../../../skills/owner-proxy/scripts/kinds/graph-items/entry.ts";
import { sha256Hex } from "../../../skills/owner-proxy/scripts/kinds/graph-items/frontmatter.ts";
import { WAKE_RUNNING } from "../../../skills/owner-proxy/scripts/kinds/graph-items/kind-source.ts";
import type { DispatchSearch } from "../../../skills/owner-proxy/scripts/kinds/graph-items/needs.ts";
import {
  appendGraphRecord,
  readGraphRecords,
} from "../../../skills/owner-proxy/scripts/kinds/graph-items/records.ts";
import { withWakeLock } from "../../../skills/owner-proxy/scripts/kinds/graph-items/wake-lock.ts";
import {
  pathsOpenOn,
  readWakes,
} from "../../../skills/owner-proxy/scripts/kinds/graph-items/wakes.ts";
import {
  registeredKind,
  type WorkItem,
} from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import { loadConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { Findings } from "../../owner-proxy-audit/findings.ts";
import { wakeActors } from "../../owner-proxy-audit/state-dir.ts";
import { entry, fenced, judgeRun, LINK, openItem } from "./fixtures/graph-kind.ts";
import { PARENT } from "./fixtures/graph-poll.ts";
import {
  A,
  B,
  current,
  engineWake,
  graphWork,
  judge,
  needEngineLedger,
  poll,
  usePolls,
  wake,
  writes,
} from "./fixtures/graph-poll-harness.ts";
import { SESSION } from "./fixtures/wake-harness.ts";

usePolls();

const NEEDS = { verdict: null, act: null, evidence: [], reason: "Is it tracked?" };
const config = () => loadConfig(current.configPath);
const records = async () => readGraphRecords(current.deps.dispatchGet, "REC");
const statesOf = async (path: string) =>
  (await records()).filter((e) => e.item === path).map((e) => e.state);

// One shadow record, listed by the engine's wake and judged by the registered judge.
async function judged(
  answers: Array<() => ReturnType<typeof judgeRun>>,
  search?: DispatchSearch
): Promise<string[]> {
  poll("shadow", { owner: [openItem(A, "2026-11-01")] });
  if (search !== undefined) current.deps.dispatchSearch = search;
  await needEngineLedger();
  const prompts: string[] = [];
  current.deps.judge = async ({ prompt }) => {
    prompts.push(prompt);
    current.calls.push("judge");
    const next = answers.shift();
    if (next === undefined) throw new Error("the test gave no answer for this round");
    return next();
  };
  const [work] = graphWork(await wake());
  await judge(work as WorkItem);
  return prompts;
}

test("one wake at a time: a graph read while another wake holds the lock is unreadable", async () => {
  poll("shadow", { owner: [openItem(A, "2026-11-01")] });
  const inner = await withWakeLock(current.deps.state, () => engineWake(config()));
  expect(inner.held).toBe(true);
  const result = inner.held ? inner.value.result : undefined;
  expect(result?.sources?.graph_items).toMatchObject({ ok: false, error: WAKE_RUNNING });
  expect(graphWork(result ?? {})).toEqual([]);
  expect(current.calls.filter((c) => c.startsWith("ctx"))).toEqual([]);
  const after = await engineWake(config());
  expect(after.result.sources?.graph_items).toMatchObject({ ok: true, count: 1 });
});

test("a judge that is not isolated stops the wake's graph judges before any read", async () => {
  poll("shadow", { owner: [openItem(A, "2026-11-01")] });
  current.deps.checkJudge = async () => "an advisor is on";
  const { result } = await engineWake(config());
  expect(result.sources?.graph_items).toMatchObject({
    ok: false,
    error: "the judge is not isolated: an advisor is on",
  });
  expect(graphWork(result)).toEqual([]);
  expect(current.calls.filter((c) => c.startsWith("ctx"))).toEqual([]);
});

test("the open records of a day are the paths of the wake lines the source wrote", async () => {
  poll("shadow", { owner: [openItem(A, "2026-11-01")], waiting: [openItem(B, "2026-11-02")] });
  const tomorrow = new Date(Date.now() + 86_400_000).toISOString().slice(0, 10);
  const wakes = () => readWakes(current.deps.state);
  expect(() => pathsOpenOn([], tomorrow)).toThrow("no readable wake");
  await engineWake(config());
  expect(pathsOpenOn(await wakes(), tomorrow).sort()).toEqual([A, B]);
});

test("wakeActors reads the Dispatch actor of each wake the source wrote", async () => {
  poll("shadow", { owner: [openItem(A, "2026-11-01")] });
  const since = new Date(Date.now() - 60_000);
  await engineWake(config());
  const findings = new Findings();
  const actors = await wakeActors(current.deps.state, since, new Date(), findings);
  expect([...actors]).toEqual([`session ${SESSION}`]);
  expect(findings.unknown).toEqual([]);
});

test("the prompt puts the reference first, then the mode, the time and the round, then the packet", async () => {
  const [prompt] = await judged([() => judgeRun({ text: fenced(LINK) })]);
  const at = (text: string) => prompt?.indexOf(text) ?? -1;
  expect(prompt?.startsWith("REFERENCE")).toBe(true);
  const order = ["Mode: shadow.", "Now: ", "Round 1 of 2.", "The packet:", "### work-item.json"];
  expect(order.map(at).every((n, i, all) => n > 0 && (i === 0 || n > (all[i - 1] as number)))).toBe(
    true
  );
});

test("a first-round need is served and the judge chooses in its second round", async () => {
  const searched: string[] = [];
  const prompts = await judged(
    [
      () => judgeRun({ text: fenced({ ...NEEDS, needs: { search: ["renew contract"] } }) }),
      () => judgeRun({ text: fenced(LINK) }),
    ],
    async (query) => {
      searched.push(query);
      return { ok: true, text: "No issue matches." };
    }
  );
  expect(searched).toEqual(["renew contract"]);
  expect(prompts.map((p) => p.includes("Round 2 of 2"))).toEqual([false, true]);
  expect(prompts[1]).toContain("### search-1.md");
  expect(latestEntries(await records()).get(A)).toMatchObject({ state: "final", verdict: "link" });
});

test("needs past the search limit are a retry, and no search is sent", async () => {
  const searched: string[] = [];
  const search = ["renew contract", "contract tracking", "renewal issue", "contract owner"];
  await judged([() => judgeRun({ text: fenced({ ...NEEDS, needs: { search } }) })], async (q) => {
    searched.push(q);
    return { ok: true, text: "" };
  });
  expect(searched).toEqual([]);
  expect(await statesOf(A)).toEqual(["retry"]);
});

test.each([
  [
    "a judge run that failed",
    () => judgeRun({ failure: "the judge exited 1" }),
    "the judge exited 1",
  ],
  ["an empty answer", () => judgeRun({ text: "" }), ""],
  ["a refused answer", () => judgeRun({ text: "I will not answer." }), ""],
  [
    "a judgement that throws",
    () => {
      throw new Error("judge unavailable");
    },
    "judge unavailable",
  ],
  [
    "a reversal the record does not name",
    () =>
      judgeRun({ text: fenced({ verdict: null, act: null, reason: "Undone.", reversed: true }) }),
    "",
  ],
] as const)("%s is a retry entry, and nothing is written", async (_name, answer, reason) => {
  await judged([answer]);
  expect(await statesOf(A)).toEqual(["retry"]);
  expect(latestEntries(await records()).get(A)?.reason).toContain(reason);
  expect(writes()).toEqual([]);
});

test("evidence that cannot be read is a retry, and no judge runs", async () => {
  poll("shadow", { owner: [openItem(A, "2026-11-01")] });
  await needEngineLedger();
  const [work] = graphWork(await wake());
  current.ctx.show = { code: 1, stdout: "", stderr: "", timedOut: false };
  await judge(work as WorkItem);
  expect(current.calls).not.toContain("judge");
  expect(await statesOf(A)).toEqual(["retry"]);
  expect(latestEntries(await records()).get(A)?.reason).toContain("the evidence could not be read");
});

test("a shadow judgement keeps its in_progress entry out of the day document, and its run in judgements/", async () => {
  await judged([() => judgeRun({ text: fenced(LINK) })]);
  expect(await statesOf(A)).toEqual(["final"]);
  const final = latestEntries(await records()).get(A);
  const kept = readdirSync(join(current.deps.state, "judgements"));
  expect(kept.some((name) => name.startsWith(`${final?.id}-round-1`))).toBe(true);
});

test("an unpriced model call makes the report's model cost a floor", async () => {
  await judged([() => judgeRun({ text: fenced(LINK), unpriced: 2 })]);
  const lines = await registeredKind("graph_items")?.reportSection?.(
    [],
    config(),
    new Date().toISOString().slice(0, 10)
  );
  expect(lines).toContain("2 model calls carried no price, so the cost is a floor");
});

test("the report's lines lose control and bidirectional format characters", async () => {
  poll("shadow", {});
  const path = "q/\u001b[31mred\u202eevil.md";
  await appendGraphRecord(
    current.deps,
    "REC",
    entry({
      item: path,
      at: new Date().toISOString(),
      revision: sha256Hex("before"),
      state: "unknown",
      sha_expected: sha256Hex("after"),
      reason: "the write could not be confirmed",
    })
  );
  const lines =
    (await registeredKind("graph_items")?.reportSection?.(
      [],
      config(),
      new Date().toISOString().slice(0, 10)
    )) ?? "";
  expect(lines).toContain("unknown writes: 1: q/[31mredevil.md (entry ");
  expect([...lines].filter((c) => c === "\u001b" || c === "\u202e")).toEqual([]);
});

test.each(["shadow", "decide"])(
  "a stop while the judge runs leaves the kind's record and the act unwritten (%s)",
  async (mode) => {
    poll(mode, { owner: [openItem(A, "2026-11-01")] });
    await needEngineLedger();
    const [item] = graphWork(await wake());
    const ledger = openLedger(current.ledgerPath);
    current.deps.judge = async () => {
      current.calls.push("judge");
      await ledger.append(
        newEntry({ type: "stop", kind: "proxy", session: PARENT, actor: `agent:${PARENT}` })
      );
      return judgeRun({ text: fenced(LINK) });
    };
    await expect(judge(item as WorkItem)).rejects.toThrow("The proxy stopped before");
    expect(current.calls).toContain("judge");
    expect((await records()).filter((e) => e.item === A)).toEqual([]);
    expect(writes()).toEqual([]);
    const engine = (await ledger.readDays()).filter((e) => e.kind === "graph_items");
    expect(engine.map((e) => e.type)).not.toContain("handled");
  }
);

test("a graph read that lists nothing after a populated one is confirmed empty, never unreadable", async () => {
  poll("shadow", { owner: [openItem(A, "2026-11-01")] });
  const first = await engineWake(config());
  expect(first.result.sources?.graph_items).toMatchObject({ ok: true, count: 1 });
  current.ctx.owner = [];
  current.ctx.status = { [A]: "completed" };
  const second = await engineWake(config(), [], first.records);
  expect(second.result.sources?.graph_items).toMatchObject({ ok: true, count: 0 });
  expect(second.reports).toEqual([]);
});
