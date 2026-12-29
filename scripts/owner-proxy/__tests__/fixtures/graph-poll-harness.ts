import { afterAll, beforeAll, expect } from "bun:test";
import { randomUUID } from "node:crypto";
import { rmSync } from "node:fs";
import { join } from "node:path";
import { graphItemUrl } from "../../../../skills/owner-proxy/scripts/kinds/graph-items/keys.ts";
import { createGraphKind } from "../../../../skills/owner-proxy/scripts/kinds/graph-items/kind.ts";
import { runGraphJudge } from "../../../../skills/owner-proxy/scripts/kinds/graph-items/kind-judge.ts";
import {
  registeredKind,
  registerKind,
  type WorkItem,
} from "../../../../skills/owner-proxy/scripts/kinds/registry.ts";
import { loadConfig, type ProxyConfig } from "../../../../skills/owner-proxy/scripts/lib/config.ts";
import { newEntry } from "../../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { wakeCommand } from "../../../../skills/owner-proxy/scripts/lib/wake.ts";
import {
  runWake,
  type WakeEntry,
  type WakeScope,
} from "../../../../skills/owner-proxy/scripts/lib/wake-engine.ts";
import { makePoll, PARENT, type Poll, stubPath } from "./graph-poll.ts";

export const A = "q/a.md";
export const B = "q/b.md";
export let current: Poll;
const polls: Poll[] = [];
const saved = { path: process.env.PATH, session: process.env.OMP_SESSION_ID };

// The kind goes in through the engine's own registry, with its judge run in this process
// rather than in a background one.
if (registeredKind("graph_items") === undefined) {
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
}

export function poll(mode: string, ctx: Poll["ctx"]): Poll {
  current = makePoll(mode, ctx);
  polls.push(current);
  process.env.PATH = `${stubPath(current.dir)}:${saved.path}`;
  return current;
}

// Call once at a test file's top level.
export function usePolls(): void {
  beforeAll(() => {
    process.env.OMP_SESSION_ID = PARENT;
  });
  afterAll(() => {
    process.env.PATH = saved.path;
    if (saved.session === undefined) delete process.env.OMP_SESSION_ID;
    else process.env.OMP_SESSION_ID = saved.session;
    for (const p of polls.splice(0)) rmSync(p.dir, { recursive: true, force: true });
  });
}

export const ENGINE_FILTER =
  "lib/ledger.ts entriesOf skips the ## graph_items section, so the engine cannot read back its own " +
  "entries for graph items. These tests need the engine owner's one-line change in entriesOf: " +
  'skip "graph_records" (the graph kind\'s own records) in place of "graph_items".';

// Fails, never skips, while the engine cannot read back a graph_items entry.
export async function needEngineLedger(): Promise<void> {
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

// The engine wakes only in a proxy that was started: a ledger with no start or stop entry gets
// the start the proxy's own `start` writes.
async function started(): Promise<void> {
  const ledger = openLedger(current.ledgerPath);
  if ((await ledger.readDays()).some((e) => e.type === "start" || e.type === "stop")) return;
  await ledger.append(
    newEntry({ type: "start", kind: "proxy", session: PARENT, actor: `agent:${PARENT}` })
  );
}

export async function wake() {
  await started();
  const r = await wakeCommand([], current.configPath);
  expect("reports" in r ? r.reports : []).toEqual([]);
  return r;
}
export const graphWork = (r: object) =>
  ("work" in r ? (r.work as WorkItem[]) : []).filter((w) => w.kind === "graph_items");
export const judge = (work: WorkItem) =>
  registeredKind("graph_items")?.judge(work, loadConfig(current.configPath));
export const writes = () => current.calls.filter((c) => /^(graph\.ts write$|dispatch )/.test(c));

// The engine's own wake over the registered graph source, with its failure reports
// captured: an engine report spawns envoy and dispatch from the PATH the test process
// started with, which no stub in this process can replace.
export async function engineWake(
  config: ProxyConfig,
  others: WakeScope[] = [],
  earlier: WakeEntry[] = []
) {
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
    records: earlier.some((e) => e.type === "start" || e.type === "stop")
      ? earlier
      : [{ type: "start", kind: "proxy", id: "start", at: new Date().toISOString() }, ...earlier],
    sources: [...others, graph],
    append: async (fields) => {
      const entry = { ...fields, id: String(records.length), at: new Date().toISOString() };
      records.push(entry);
      return entry;
    },
    report: async ({ type }) => {
      reports.push(type);
      return { ownerDelivered: true, pending: [], errors: [] };
    },
    alwaysAsk: [],
  });
  return { result, records, reports };
}
