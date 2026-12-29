import type { GraphConfig } from "../../lib/graph-config.ts";
import { stringField, stringsField } from "../../lib/json.ts";
import { ActRefused, ActUnconfirmed, ask, handOn } from "./act-dispatch.ts";
import type { GraphAct, GraphEntry } from "./entry.ts";
import { parseJudgedAct } from "./entry-act.ts";
import type { GraphWorkItem } from "./listing.ts";
import { itemProjectOf } from "./projects.ts";

export interface ActDeps {
  graph: (argv: string[]) => Promise<{ code: number; json: Record<string, unknown> }>;
  dispatch: (argv: string[], stdin?: string) => Promise<{ code: number; stdout: string }>;
  appendEntry: (entry: GraphEntry) => Promise<void>;
  now: () => Date;
  repoProjects: ReadonlyMap<string, string>;
  // Runs right before each write in the owner's name: each Dispatch act and the graph write.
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

export function isDispatchAct(act: GraphAct | null): boolean {
  return act !== null && (act.type === "hand_on" || act.type === "ask");
}

function trackedBy(act: GraphAct): string[] {
  switch (act.type) {
    case "close":
      return [];
    case "link":
      return act.urls;
    case "hand_on":
      return [act.url];
    case "ask":
      return act.tracked_by === null ? [] : [act.tracked_by];
  }
}

function changeOf(act: GraphAct, answer: GraphEntry, front: unknown): string[] {
  const evidence = answer.evidence.length === 0 ? "" : ` Evidence: ${answer.evidence.join(", ")}`;
  const text = `Owner proxy entry ${answer.id}: ${answer.reason}${evidence}`;
  const note = ["--note", text.replace(/\s+/g, " ").trim()];
  if (act.type === "close") {
    const { quote, source, tier } = act.evidence;
    const claim = ["--quote", quote, "--source", source, "--tier", String(tier)];
    return ["--status", act.status, ...claim, ...note];
  }
  const urls = trackedBy(act);
  const linked = stringsField(front, "tracked_by");
  const links = urls.flatMap((url) => ["--tracked-by", url]);
  return urls.every((url) => linked.includes(url)) ? links : [...links, ...note];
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
  const record = async (over: Partial<GraphEntry>): Promise<GraphEntry> => {
    const at = deps.now().toISOString();
    const entry = { ...answer, at, revision: item.revision, ...over };
    await deps.appendEntry(entry);
    return entry;
  };
  const unfinished = (reason: string) =>
    made === null
      ? record({ state: "retry", verdict: null, act: null, reason })
      : record({ state: "in_progress", verdict: made.type, act: made, reason });
  const parked = (reason: string) =>
    made === null
      ? record({ state: "retry", verdict: null, act: null, reason })
      : record({
          state: "unknown",
          verdict: made.type,
          act: made,
          sha_expected: item.revision,
          reason: `${reason}; ${PARKED}`,
        });

  const read = await deps.graph(["read", "--path", item.item]);
  if (read.code !== 0) return unfinished(`graph.ts read exited ${read.code}`);
  if (stringField(read.json, "sha256") !== item.revision) {
    return unfinished("the record changed after it was listed");
  }

  const calling = async () => {
    await deps.beforeWrite?.();
    return record({ state: "unknown", act: judged, sha_expected: item.revision, reason: CALLED });
  };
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
        reason: `${error.message}; nothing was written, so look for the act in Dispatch before settle-unknown judges the item again`,
      });
    }
    if (!(error instanceof ActRefused)) throw error;
    return unfinished(error.message);
  }
  if (act !== judged) {
    made = act;
    await record({ state: "in_progress", act });
  }

  const change = changeOf(act, answer, read.json.front);
  if (change.length === 0) return record({ state: "final", act });
  const guard = ["--path", item.item, "--expect-sha256", item.revision, "--entry", item.entry_id];
  await deps.beforeWrite?.();
  const { code, json } = await deps.graph(["write", ...guard, ...change]);
  const reverse = stringField(json, "reverse") || null;
  switch (code) {
    case 0:
      return record({ state: "final", act, sha_after: stringField(json, "sha_after"), reverse });
    case 3:
      return unfinished("the record changed before the write");
    case 4:
      return parked(`the graph refused the write: ${stringsField(json, "findings").join("; ")}`);
    case 5:
      return unfinished("the write did not land");
    case 6:
      return record({
        state: "unknown",
        act,
        sha_expected: stringField(json, "sha_expected"),
        reverse,
      });
    default:
      return parked(`graph.ts write exited ${code}`);
  }
}
