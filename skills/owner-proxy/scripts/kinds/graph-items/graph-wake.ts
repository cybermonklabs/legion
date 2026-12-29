import { mkdir } from "node:fs/promises";
import { type DispatchGet, Unreadable } from "../../lib/commands.ts";
import type { GraphConfig } from "../../lib/graph-config.ts";
import { packetsRootOf } from "../../lib/graph-judge.ts";
import { type AskState, readGraphAsks } from "./asks.ts";
import type { RunCtx } from "./ctx.ts";
import type { GraphEntry } from "./entry.ts";
import { type GraphWorkItem, listGraphWork } from "./listing.ts";
import { type ProjectMap, readProjectMap } from "./projects.ts";
import { type GraphOpenItem, readGraphItems } from "./source.ts";
import { actorOf, appendWake, previousOf, readWakes, type WakeRecord } from "./wakes.ts";

export interface GraphWakeDeps {
  state: string;
  run: RunCtx;
  get: DispatchGet;
  whoami: () => Promise<{ ok: boolean; text: string }>;
  checkJudge: (dir: string) => Promise<string | null>;
  now: () => Date;
  newId: () => string;
}

export interface GraphWake {
  record: WakeRecord;
  work: GraphWorkItem[];
  projects: ProjectMap | null;
  items: GraphOpenItem[];
  asks: ReadonlyMap<string, AskState>;
}

export async function graphWake(
  config: GraphConfig,
  entries: readonly GraphEntry[],
  deps: GraphWakeDeps
): Promise<GraphWake | null> {
  if (config.mode === "off") return null;
  const at = deps.now().toISOString();
  const whoami = await deps.whoami();
  const actor = whoami.ok ? actorOf(whoami.text) : null;
  const unreadable = async (reason: string): Promise<GraphWake> => {
    const record: WakeRecord = {
      at,
      source: "graph_items",
      ok: false,
      reason,
      dispatch_actor: actor,
    };
    await appendWake(deps.state, record);
    return { record, work: [], projects: null, items: [], asks: new Map() };
  };
  if (actor === null) {
    const said = whoami.text.trim().split("\n")[0];
    const how = whoami.ok ? "named no session" : "failed";
    return unreadable(`the wake's Dispatch actor is unknown: dispatch whoami ${how}: ${said}`);
  }
  const packets = packetsRootOf(deps.state);
  await mkdir(packets, { recursive: true });
  const isolation = await deps.checkJudge(packets);
  if (isolation !== null) return unreadable(`the judge is not isolated: ${isolation}`);
  const read = await readGraphItems(
    config.person,
    deps.run,
    previousOf(await readWakes(deps.state))
  );
  if (!read.ok) return unreadable(read.reason);
  const asks = await readGraphAsks(config, entries, deps.get);
  if (!asks.ok) return unreadable(asks.reason);
  let projects: ProjectMap;
  try {
    projects = await readProjectMap(deps.get);
  } catch (error) {
    if (!(error instanceof Unreadable)) throw error;
    return unreadable(error.message);
  }
  const listing = listGraphWork({
    config,
    items: read.items,
    entries,
    asks: asks.asks,
    now: deps.now(),
    newId: deps.newId,
  });
  const record: WakeRecord = {
    at,
    source: "graph_items",
    ok: true,
    owner: read.owner,
    waiting_on: read.waiting_on,
    items: read.items.length,
    listed: listing.work.map((work) => work.item),
    running: listing.running,
    waiting: listing.waiting,
    dispatch_actor: actor,
  };
  await appendWake(deps.state, record);
  return { record, work: listing.work, projects, items: read.items, asks: asks.asks };
}
