// The registered graph_items judge keeps a verdict when the mode changed after the claim,
// rechecks the stop and the config's mode right before each write in the owner's name,
// and keeps the record of a write it already made when the proxy stops.
import { expect, test } from "bun:test";
import { readGraphRecords } from "../../../skills/owner-proxy/scripts/kinds/graph-items/records.ts";
import type { WorkItem } from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { fenced, judgeRun, LINK, openItem } from "./fixtures/graph-kind.ts";
import { PARENT, setMode } from "./fixtures/graph-poll.ts";
import {
  A,
  current,
  graphWork,
  judge,
  needEngineLedger,
  poll,
  usePolls,
  wake,
  writes,
} from "./fixtures/graph-poll-harness.ts";

usePolls();

const MADE = "https://dispatch.example/issues/ACME-9";
const HAND_ON = {
  verdict: "hand_on",
  act: { type: "hand_on", via: "issue", url: "", to: "legion", tracked_by: "" },
  evidence: [],
  reason: "Legion should hold the renewal.",
};
const ofA = async () =>
  (await readGraphRecords(current.deps.dispatchGet, "REC")).filter((e) => e.item === A);
const stop = () =>
  openLedger(current.ledgerPath).append(
    newEntry({ type: "stop", kind: "proxy", session: PARENT, actor: `agent:${PARENT}` })
  );
const graphWrites = () => writes().filter((c) => c.startsWith("graph.ts write"));

// One open record, listed by the engine's wake in `mode`.
async function listed(mode: "shadow" | "decide"): Promise<WorkItem> {
  poll(mode, { owner: [openItem(A, "2026-11-01")] });
  await needEngineLedger();
  const [work] = graphWork(await wake());
  expect(work?.mode).toBe(mode);
  return work as WorkItem;
}

test("a record listed in shadow and judged after the config turned to decide keeps its verdict as a shadow one", async () => {
  const work = await listed("shadow");
  setMode(current, "decide");
  current.answers.push(fenced(LINK));
  await judge(work);
  expect(current.calls).toContain("judge");
  expect((await ofA()).map((e) => [e.state, e.mode, e.verdict])).toEqual([
    ["final", "shadow", "link"],
  ]);
  expect(writes()).toEqual([]);
});

test.each([
  ["link", LINK],
  ["hand_on", HAND_ON],
])(
  "an owner's change to shadow while the judge runs stops the %s act, and the verdict is kept as a shadow one",
  async (_, answer) => {
    const work = await listed("decide");
    current.deps.judge = async () => {
      current.calls.push("judge");
      setMode(current, "shadow");
      return judgeRun({ text: fenced(answer) });
    };
    await judge(work);
    expect(current.calls).toContain("judge");
    expect(writes()).toEqual([]);
    expect((await ofA()).map((e) => `${e.state} ${e.mode} ${e.verdict}`)).toEqual([
      `final shadow ${answer.verdict}`,
    ]);
  }
);

test("an owner's change to off while the judge runs stops the act and records nothing", async () => {
  const work = await listed("decide");
  current.deps.judge = async () => {
    current.calls.push("judge");
    setMode(current, "off");
    return judgeRun({ text: fenced(LINK) });
  };
  await judge(work);
  expect(current.calls).toContain("judge");
  expect(writes()).toEqual([]);
  expect(await ofA()).toEqual([]);
});

test("a stop after the Dispatch issue was made keeps the record of the issue and stops the graph write", async () => {
  const work = await listed("decide");
  current.answers.push(fenced(HAND_ON));
  current.deps.dispatch = async (argv) => {
    current.calls.push(`dispatch ${argv.join(" ")}`);
    await stop();
    return { code: 0, stdout: `Created ACME-9: Renew a → ${MADE}\n` };
  };
  await expect(judge(work)).rejects.toThrow("The proxy stopped before the graph kind's write");
  expect(writes().filter((c) => c.startsWith("dispatch issue"))).toHaveLength(1);
  expect(graphWrites()).toEqual([]);
  const kept = await ofA();
  expect(kept.map((e) => e.state)).toEqual(["unknown", "in_progress"]);
  expect(kept.at(-1)?.act).toMatchObject({ type: "hand_on", url: MADE, tracked_by: MADE });
});

test("an owner's change to shadow after the Dispatch issue was made keeps the act in_progress and stops the graph write", async () => {
  const work = await listed("decide");
  current.answers.push(fenced(HAND_ON));
  current.deps.dispatch = async (argv) => {
    current.calls.push(`dispatch ${argv.join(" ")}`);
    setMode(current, "shadow");
    return { code: 0, stdout: `Created ACME-9: Renew a → ${MADE}\n` };
  };
  await judge(work);
  expect(writes().filter((c) => c.startsWith("dispatch issue"))).toHaveLength(1);
  expect(graphWrites()).toEqual([]);
  const kept = await ofA();
  expect(kept.map((e) => [e.state, e.mode])).toEqual([
    ["unknown", "decide"],
    ["in_progress", "decide"],
  ]);
  expect(kept.at(-1)?.act).toMatchObject({ type: "hand_on", url: MADE });
});

test("a stop after the graph read and before the graph write stops a link act", async () => {
  const work = await listed("decide");
  current.answers.push(fenced(LINK));
  const read = current.deps.graphCommand;
  current.deps.graphCommand = async (argv) => {
    const answer = await read(argv);
    if (argv[0] === "read") await stop();
    return answer;
  };
  await expect(judge(work)).rejects.toThrow("The proxy stopped before the graph kind's write");
  expect(current.calls).toContain("graph.ts read");
  expect(writes()).toEqual([]);
  expect(await ofA()).toEqual([]);
});
