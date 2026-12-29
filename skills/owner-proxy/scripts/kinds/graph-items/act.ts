import type { GraphConfig } from "../../lib/graph-config.ts";
import { stringField, stringsField } from "../../lib/json.ts";
import { ActRefused, ActUnconfirmed, ask, handOn } from "./act-dispatch.ts";
import { type ActRows, type GraphCommand, writeAct } from "./act-write.ts";
import type { GraphAct, GraphEntry } from "./entry.ts";
import { parseJudgedAct } from "./entry-act.ts";
import type { GraphWorkItem } from "./listing.ts";
import { itemProjectOf } from "./projects.ts";

export interface ActDeps {
  graph: GraphCommand;
  dispatch: (argv: string[], stdin?: string) => Promise<{ code: number; stdout: string }>;
  appendEntry: (entry: GraphEntry) => Promise<void>;
  now: () => Date;
  repoProjects: ReadonlyMap<string, string>;
  // Runs before and after the intent row of each write in the owner's name: each Dispatch
  // act and the graph write. It throws to hold the write.
  beforeWrite?: () => Promise<void>;
}

// The kind no longer runs in decide, found right before a write: nothing was written.
export class ActHeld extends Error {
  constructor(readonly mode: string) {
    super(`graph_items is ${mode} now, so the act was not performed`);
  }
}

export const PARKED = "the act Dispatch holds waits for a person";
const CALLED = "dispatch was called and its answer is not recorded";
const CHANGED =
  "the record changed after a planned write: it reads neither the revision the write was planned on nor sha_expected, so nothing is written over the change";

export function isDispatchAct(act: GraphAct | null): boolean {
  return act !== null && (act.type === "hand_on" || act.type === "ask");
}

export async function performAct(
  answer: GraphEntry,
  item: GraphWorkItem,
  config: GraphConfig,
  deps: ActDeps,
  options: { dryRunAsks: boolean }
): Promise<GraphEntry> {
  const { act: judged } = parseJudgedAct(answer);
  let made = answer.state === "in_progress" ? judged : null;
  // A resumed plan stays on each row that keeps its act, the newest plan once the act is
  // planned again, so the next wake still tells a landed write from a person's change.
  const resumed = answer.state === "in_progress" && answer.sha_expected !== null;
  const { revision, sha_expected, reverse } = answer;
  let plan: Partial<GraphEntry> = resumed ? { revision, sha_expected, reverse } : {};
  const record = async (over: Partial<GraphEntry>): Promise<GraphEntry> => {
    const at = deps.now().toISOString();
    const clear = { sha_after: null, sha_expected: null, reverse: null, cause: null };
    const entry = { ...answer, at, revision: item.revision, ...clear, ...over };
    await deps.appendEntry(entry);
    if (resumed && entry.state === "in_progress" && entry.sha_expected !== null) {
      plan = { revision: entry.revision, sha_expected: entry.sha_expected, reverse: entry.reverse };
    }
    return entry;
  };
  // A row that keeps the act keeps the judgement's reason and gives its cause apart; a
  // retry row, which is judged again, gives its cause as its reason.
  const unfinished = (cause: string) =>
    made === null
      ? record({ state: "retry", verdict: null, act: null, reason: cause })
      : record({ state: "in_progress", verdict: made.type, act: made, cause, ...plan });
  const parked = (cause: string) =>
    made === null
      ? record({ state: "retry", verdict: null, act: null, reason: cause })
      : record({
          state: "unknown",
          verdict: made.type,
          act: made,
          sha_expected: item.revision,
          cause: `${cause}; ${PARKED}`,
          ...plan,
        });
  // When the gate holds the write, a verdict nothing was made for is kept as a shadow one
  // on a change to shadow; an intent row already written is replaced by a true row.
  const gate = async (superseding: boolean) => {
    try {
      await deps.beforeWrite?.();
    } catch (error) {
      if (made === null && error instanceof ActHeld && error.mode === "shadow") {
        await record({ mode: "shadow" });
      } else if (superseding) {
        await unfinished(error instanceof Error ? error.message : String(error));
      }
      throw error;
    }
  };
  const rows: ActRows = {
    record,
    unfinished,
    parked,
    ready: async (intent) => {
      await gate(false);
      await record(intent);
      await gate(true);
    },
  };

  const read = await deps.graph(["read", "--path", item.item]);
  if (read.code !== 0) return unfinished(`graph.ts read exited ${read.code}`);
  const sha = stringField(read.json, "sha256");
  // A resumed plan, before the listed revision: when the record reads its hash, the write
  // landed and the final row was lost; when it reads neither hash, someone changed it after
  // the write, and no write goes over that change.
  if (resumed) {
    if (sha === sha_expected) {
      return record({ state: "final", act: judged, revision, sha_after: sha, reverse });
    }
    if (sha !== revision) {
      return record({ state: "unknown", act: judged, ...plan, cause: CHANGED });
    }
  }
  if (sha !== item.revision) return unfinished("the record changed after it was listed");

  const calling = () =>
    rows.ready({
      state: "unknown",
      act: judged,
      sha_expected: item.revision,
      cause: CALLED,
      ...plan,
    });
  let act = judged;
  try {
    const project = itemProjectOf(
      stringsField(read.json, "github"),
      deps.repoProjects,
      config.recordsProject
    );
    if (judged.type === "hand_on") {
      act = await handOn(judged, answer, item, project, config, deps, calling);
    }
    if (judged.type === "ask") {
      act = await ask(judged, item, config, deps, options.dryRunAsks, calling);
    }
  } catch (error) {
    if (error instanceof ActUnconfirmed) {
      return record({
        state: "unknown",
        act: judged,
        sha_expected: item.revision,
        cause: `${error.message}; nothing was written, so look for the act in Dispatch before settle-unknown judges the item again`,
        ...plan,
      });
    }
    if (!(error instanceof ActRefused)) throw error;
    return unfinished(error.message);
  }
  if (act !== judged) {
    made = act;
    await record({ state: "in_progress", act });
  }
  return writeAct(act, answer, item, read.json.front, deps.graph, rows);
}
