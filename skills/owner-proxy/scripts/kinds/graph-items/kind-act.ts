import { loadConfig, type ProxyConfig } from "../../lib/config.ts";
import { ActHeld, performAct } from "./act.ts";
import type { GraphDeps } from "./deps.ts";
import type { GraphEntry } from "./entry.ts";
import { type RunContext, recorder, whileRunning } from "./kind-run.ts";
import type { GraphWorkItem } from "./listing.ts";

// The act of a decide judgement, through the act executor and the graph writer. Before and
// after the intent row of each write, the proxy must still run and the config, read again,
// must still run graph_items in decide: a judgement can outlast a stop or a change of mode.
export async function judgedAct(
  judged: GraphEntry,
  work: GraphWorkItem,
  config: ProxyConfig,
  deps: GraphDeps,
  ctx: RunContext,
  recorded: GraphEntry[]
): Promise<GraphEntry> {
  const start = recorded.length;
  let writing = false;
  const beforeWrite = async () => {
    await whileRunning(ctx.ledger, "the graph kind's write");
    const mode = loadConfig(config.path).graph.mode;
    if (mode !== "decide") throw new ActHeld(mode);
    writing = true;
  };
  const actDeps = {
    graph: deps.graphCommand,
    dispatch: deps.dispatch,
    appendEntry: recorder(config, deps, ctx, recorded, () => !writing),
    now: deps.now,
    repoProjects: ctx.projects.repoProjects,
    beforeWrite,
  };
  try {
    return await performAct(judged, work, config.graph, actDeps, { dryRunAsks: false });
  } catch (error) {
    if (!(error instanceof ActHeld)) throw error;
    // performAct recorded the row a held act needs: the verdict kept as a shadow one, or the
    // act begun kept in_progress. In off with nothing begun, nothing is recorded.
    return recorded.slice(start).at(-1) ?? judged;
  }
}
