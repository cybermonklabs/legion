import { loadConfig, type ProxyConfig } from "../../lib/config.ts";
import { ActHeld, performAct } from "./act.ts";
import type { GraphDeps } from "./deps.ts";
import type { GraphEntry } from "./entry.ts";
import { type RunContext, recorder, whileRunning } from "./kind-run.ts";
import type { GraphWorkItem } from "./listing.ts";

// The act of a decide judgement, through the act executor and the graph writer. Right
// before each write, the proxy must still run and the config, read again, must still run
// graph_items in decide: a judgement can outlast a stop or an owner's change of mode.
export async function judgedAct(
  judged: GraphEntry,
  work: GraphWorkItem,
  config: ProxyConfig,
  deps: GraphDeps,
  ctx: RunContext,
  recorded: GraphEntry[]
): Promise<GraphEntry> {
  const start = recorded.length;
  let tried = false;
  const beforeWrite = async () => {
    await whileRunning(ctx.ledger, "the graph kind's write");
    const mode = loadConfig(config.path).graph.mode;
    if (mode !== "decide") throw new ActHeld(mode);
    tried = true;
  };
  const actDeps = {
    graph: deps.graphCommand,
    dispatch: deps.dispatch,
    appendEntry: recorder(config, deps, ctx, recorded, () => !tried),
    now: deps.now,
    repoProjects: ctx.projects.repoProjects,
    beforeWrite,
  };
  try {
    return await performAct(judged, work, config.graph, actDeps, { dryRunAsks: false });
  } catch (error) {
    if (!(error instanceof ActHeld)) throw error;
    // An act begun stays in_progress until decide runs again; a verdict with nothing
    // written is kept as a shadow verdict, so the record is not judged again.
    const begun = recorded.slice(start).at(-1) ?? (judged.state === "in_progress" ? judged : null);
    if (begun !== null || error.mode !== "shadow") return begun ?? judged;
    const kept: GraphEntry = { ...judged, mode: "shadow" };
    await recorder(config, deps, ctx, recorded)(kept);
    return kept;
  }
}
