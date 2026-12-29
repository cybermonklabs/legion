import { afterAll, beforeAll, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { existsSync, readFileSync, rmSync } from "node:fs";
import { join } from "node:path";
import { latestEntries } from "../../../skills/owner-proxy/scripts/kinds/graph-items/entry.ts";
import { sha256Hex } from "../../../skills/owner-proxy/scripts/kinds/graph-items/frontmatter.ts";
import {
  graphItemPath,
  graphItemUrl,
} from "../../../skills/owner-proxy/scripts/kinds/graph-items/keys.ts";
import { createGraphKind } from "../../../skills/owner-proxy/scripts/kinds/graph-items/kind.ts";
import { runGraphJudge } from "../../../skills/owner-proxy/scripts/kinds/graph-items/kind-judge.ts";
import {
  appendGraphRecord,
  readGraphRecords,
} from "../../../skills/owner-proxy/scripts/kinds/graph-items/records.ts";
import {
  registeredKind,
  registerKind,
  type WorkItem,
} from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import { loadConfig, type ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { wakeCommand } from "../../../skills/owner-proxy/scripts/lib/wake.ts";
import {
  runWake,
  type WakeEntry,
  type WakeScope,
} from "../../../skills/owner-proxy/scripts/lib/wake-engine.ts";
import { CLOSE, entry, fenced, LINK, openItem, recordText } from "./fixtures/graph-kind.ts";
import { makePoll, PARENT, type Poll, stubPath } from "./fixtures/graph-poll.ts";

const SCRIPTS = join(import.meta.dir, "../../../skills/owner-proxy/scripts");
const REGISTER = join(SCRIPTS, "kinds/graph-items/register.ts");
const REGISTRY = join(SCRIPTS, "kinds/registry.ts");
const A = "q/a.md";
const B = "q/b.md";
let current: Poll;
const polls: Poll[] = [];
const saved = { path: process.env.PATH, session: process.env.OMP_SESSION_ID };

// The kind goes in through the engine's own registry, with its judge run in this process
// rather than in a background one.
registerKind(
  createGraphKind({
    graph: () => current.deps,
    ledger: (config) => openLedger(config.ledger),
    launch: async (job, config) => {
      await runGraphJudge(job, config, current.deps, openLedger(config.ledger));
      return { pid: 0 };
    },
    session: randomUUID,
    now: () => new Date(),
  })
);

function poll(mode: string, ctx: Poll["ctx"]): Poll {
  current = makePoll(mode, ctx);
  polls.push(current);
  process.env.PATH = `${stubPath(current.dir)}:${saved.path}`;
  return current;
}

beforeAll(() => {
  process.env.OMP_SESSION_ID = PARENT;
});
afterAll(() => {
  process.env.PATH = saved.path;
  if (saved.session === undefined) delete process.env.OMP_SESSION_ID;
  else process.env.OMP_SESSION_ID = saved.session;
  for (const p of polls) rmSync(p.dir, { recursive: true, force: true });
});

const ENGINE_FILTER =
  "lib/ledger.ts entriesOf skips the ## graph_items section, so the engine cannot read back its own " +
  "entries for graph items. These tests need the engine owner's one-line change in entriesOf: " +
  'skip "graph_records" (the graph kind\'s own records) in place of "graph_items".';

// Fails, never skips, while the engine cannot read back a graph_items entry.
async function needEngineLedger(): Promise<void> {
  const ledger = openLedger(join(current.dir, "probe.md"));
  const probe = newEntry({
    type: "found",
    kind: "graph_items",
    item: graphItemUrl("acme/graph", A),
    project: "REC",
    revision: "probe",
    mode: "shadow",
    state: "waiting",
    arrived: new Date().toISOString(),
    session: PARENT,
    actor: `agent:${PARENT}`,
  });
  try {
    await ledger.append(probe);
  } catch (error) {
    throw new Error(`${ENGINE_FILTER} The probe append said: ${String(error)}`);
  }
}

async function wake() {
  const r = await wakeCommand([], current.configPath);
  expect("reports" in r ? r.reports : []).toEqual([]);
  return r;
}
const graphWork = (r: object) =>
  ("work" in r ? (r.work as WorkItem[]) : []).filter((w) => w.kind === "graph_items");
const judge = (work: WorkItem) =>
  registeredKind("graph_items")?.judge(work, loadConfig(current.configPath));
const writes = () => current.calls.filter((c) => /^(graph\.ts write|dispatch )/.test(c));

test("the engine reads back its own entries for graph items", async () => {
  poll("shadow", {});
  await needEngineLedger();
});

test("a graph item's key is the GitHub URL of its record, and the kind maps it back", () => {
  for (const path of [A, "decisions/a b.md", "notes/é#1.md"]) {
    const url = graphItemUrl("acme/graph", path);
    expect(url.startsWith("https://github.com/acme/graph/blob/HEAD/")).toBe(true);
    expect(graphItemPath("acme/graph", url)).toBe(path);
  }
  expect(graphItemPath("acme/other", graphItemUrl("acme/graph", A))).toBeNull();
  expect(graphItemPath("acme/graph", "https://github.com/acme/graph/pull/1")).toBeNull();
});

test("graph_items off reads nothing and lists nothing", async () => {
  poll("off", { owner: [openItem(A, "2026-11-01")] });
  const r = await wake();
  expect(current.calls).toEqual([]);
  expect(graphWork(r)).toEqual([]);
  expect("sources" in r ? r.sources : {}).not.toHaveProperty("graph_items");
});

// The engine's own wake over the registered graph source, with its failure reports
// captured: an engine report spawns envoy and dispatch from the PATH the test process
// started with, which no stub in this process can replace.
async function engineWake(config: ProxyConfig, others: WakeScope[] = []) {
  const registration = registeredKind("graph_items");
  if (registration === undefined) throw new Error("graph_items is not registered");
  const scope = { config, excludeProjects: [] };
  const graph: WakeScope = {
    kind: "graph_items",
    mode: () => config.graph.mode,
    cap: registration.cap,
    verdictDueMs: config.graph.verdictDueMs,
    waiting: () => registration.source.readWaiting(scope),
    full: () => registration.source.readFull(scope),
  };
  const records: WakeEntry[] = [];
  const reports: string[] = [];
  const result = await runWake({
    now: new Date(),
    records: [],
    sources: [...others, graph],
    append: async (fields) => {
      const entry = { ...fields, id: String(records.length), at: new Date().toISOString() };
      records.push(entry);
      return entry;
    },
    report: async ({ type }) => {
      reports.push(type);
    },
    alwaysAsk: [],
  });
  return { result, records, reports };
}

test("an unreadable graph read is recorded as unreadable with its reason and lists nothing", async () => {
  poll("shadow", { owner: { code: 1, stdout: "", stderr: "no server", timedOut: false } });
  const { result, reports } = await engineWake(loadConfig(current.configPath));
  expect(graphWork(result)).toEqual([]);
  expect(result.sources?.graph_items).toMatchObject({
    ok: false,
    error: "ctx open --owner exited 1: no server",
  });
  expect(reports).toContain("source_unreadable");
});

test("graph items come after the other kinds' items, whatever their arrival", async () => {
  poll("shadow", { owner: [openItem(A, "2026-11-01")] });
  const later = new Date(Date.now() + 60_000).toISOString();
  const question = {
    item: "dispatch://ACME-1/ask/q1",
    project: "ACME",
    arrived: later,
    revision: 1,
  };
  const questions: WakeScope = {
    kind: "questions",
    mode: () => "shadow",
    waiting: async () => ({ ok: true, count: 1, items: [question] }),
    full: async () => ({ ok: true, count: 1, items: [question] }),
  };
  const { result } = await engineWake(loadConfig(current.configPath), [questions]);
  expect(result.work.map((w) => w.kind)).toEqual(["questions", "graph_items"]);
});

test("a shadow wake lists each open record once, keyed by its URL, with the read's own fields", async () => {
  poll("shadow", {
    owner: [openItem(A, "2026-11-01")],
    waiting: [openItem(A, "2026-11-01"), openItem(B, "2026-11-02")],
  });
  await needEngineLedger();
  const r = await wake();
  expect(graphWork(r).map((w) => [w.item, w.mode, w.reason])).toEqual([
    [graphItemUrl("acme/graph", A), "shadow", "new"],
    [graphItemUrl("acme/graph", B), "shadow", "new"],
  ]);
  expect("sources" in r ? r.sources.graph_items : undefined).toMatchObject({
    ok: true,
    count: 2,
    owner: [A],
    waiting_on: [A, B],
    running: 0,
    waiting: 0,
  });
  const wakes = readFileSync(join(current.deps.state, "wakes.jsonl"), "utf8").trim().split("\n");
  expect(wakes.map((line) => JSON.parse(line).source)).toEqual(["graph_items"]);
});

test("a shadow judgement through the registered judge records its verdict and writes nothing", async () => {
  poll("shadow", { owner: [openItem(A, "2026-11-01")] });
  await needEngineLedger();
  const [work] = graphWork(await wake());
  current.answers.push(fenced(LINK));
  await judge(work as WorkItem);
  expect(current.calls).toContain("judge");
  expect(writes()).toEqual([]);
  const records = await readGraphRecords(current.deps.dispatchGet, "REC");
  expect(latestEntries(records).get(A)).toMatchObject({
    state: "final",
    mode: "shadow",
    verdict: "link",
  });
  const engine = await openLedger(current.ledgerPath).readDays();
  expect(engine.findLast((e) => e.kind === "graph_items")).toMatchObject({
    type: "handled",
    state: "closed",
  });
  expect(graphWork(await wake())).toEqual([]);
});

test.each(["shadow", "decide"])(
  "an act an earlier decide judgement began is performed in decide and never in shadow (%s)",
  async (mode) => {
    poll(mode, { owner: [openItem(A, "2026-11-01")] });
    await needEngineLedger();
    const begun = entry({
      id: "01930000-0000-7000-8000-0000000000b1",
      item: A,
      at: new Date(Date.now() - 30 * 60_000).toISOString(),
      revision: sha256Hex(recordText(A)),
      mode: "decide",
      state: "in_progress",
      verdict: "link",
      act: LINK.act as never,
      reason: LINK.reason,
    });
    await appendGraphRecord(current.deps, "REC", begun);
    const [work] = graphWork(await wake());
    expect(work).toMatchObject({ reason: "new", mode });
    await judge(work as WorkItem);
    expect(current.calls).not.toContain("judge");
    if (mode === "decide") expect(writes()).toEqual(["graph.ts write"]);
    else expect(writes()).toEqual([]);
  }
);

test("a closed record is judged once and then left until it changes", async () => {
  poll("shadow", { owner: [openItem(A, "2026-11-01")] });
  await needEngineLedger();
  const [work] = graphWork(await wake());
  current.answers.push(fenced(CLOSE));
  await judge(work as WorkItem);
  expect(graphWork(await wake())).toEqual([]);
  expect(existsSync(join(current.deps.state, "wakes.jsonl"))).toBe(true);
});

test("the registered reportSection gives the kind's daily lines from its own records", async () => {
  poll("shadow", { owner: [openItem(A, "2026-11-01")] });
  await needEngineLedger();
  const [work] = graphWork(await wake());
  current.answers.push(fenced(LINK));
  await judge(work as WorkItem);
  const config = loadConfig(current.configPath);
  const lines = await registeredKind("graph_items")?.reportSection?.([], config);
  expect(lines?.split("\n")[0]).toStartWith("graph_items: shadow");
  expect(lines).toContain("unreadable wakes, ");
  expect(lines).toContain("verdicts by act, ");
  expect(lines).toContain("link 1");
});

test("the registered reportSection reports unreadable records in one line", async () => {
  poll("shadow", {});
  const get = current.deps.dispatchGet;
  current.deps.dispatchGet = async (path) =>
    path.includes("artifacts?unlinked") ? { status: 500, body: { error: "down" } } : get(path);
  const lines = await registeredKind("graph_items")?.reportSection?.(
    [],
    loadConfig(current.configPath)
  );
  expect(lines).toStartWith("graph_items: shadow; its records are unreadable:");
});

test("the shipped registration registers graph_items with its cap, due time and no act", () => {
  const run = Bun.spawnSync(
    [
      process.execPath,
      "-e",
      `import "${REGISTER}";
       import { registeredKind } from "${REGISTRY}";
       const k = registeredKind("graph_items");
       console.log(JSON.stringify({ kind: k?.kind, cap: k?.cap, act: typeof k?.act,
         report: typeof k?.reportSection, due: typeof k?.verdictDueMs, judge: typeof k?.judge }));`,
    ],
    { env: { ...process.env, PATH: stubPath(current.dir) } }
  );
  expect(run.stderr.toString()).toBe("");
  expect(JSON.parse(run.stdout.toString())).toEqual({
    kind: "graph_items",
    cap: 2,
    act: "undefined",
    report: "function",
    due: "function",
    judge: "function",
  });
});
