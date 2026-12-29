import { Unreadable } from "../../lib/commands.ts";
import type { ProxyConfig } from "../../lib/config.ts";
import type { ProxyEntry } from "../../lib/entry.ts";
import { graphDailyLines } from "./daily.ts";
import { recordOutcomes } from "./daily-agreement.ts";
import { readKeptRuns } from "./daily-cost.ts";
import type { GraphDeps } from "./deps.ts";
import type { GraphEntry } from "./entry.ts";
import { printable } from "./print.ts";
import { readGraphRecords } from "./records.ts";
import { readWakes } from "./wakes.ts";

// The day the report covers: the day of the latest entry the report gives the hook,
// or today in UTC when it gives none.
export function reportDay(entries: readonly ProxyEntry[], now: Date): string {
  const latest = entries.reduce((day, entry) => (entry.at > day ? entry.at : day), "");
  return (latest === "" ? now.toISOString() : latest).slice(0, 10);
}

// reportSection (C-hooks): the kind's lines come from its own records, wake lines and
// kept judge runs, so the engine's entries give the hook only the day.
export async function graphReportSection(
  entries: readonly ProxyEntry[],
  config: ProxyConfig,
  deps: GraphDeps
): Promise<string> {
  const graph = config.graph;
  const day = reportDay(entries, deps.now());
  let records: GraphEntry[] = [];
  if (graph.declared) {
    try {
      records = await readGraphRecords(deps.dispatchGet, graph.recordsProject);
    } catch (error) {
      if (!(error instanceof Unreadable)) throw error;
      return printable(`graph_items: ${graph.mode}; its records are unreadable: ${error.message}`);
    }
  }
  const outcome = { ctx: deps.run, get: deps.dispatchGet, gh: deps.gh, now: deps.now };
  const lines = await graphDailyLines(
    graph,
    day,
    { entries: records, wakes: await readWakes(deps.state), kept: await readKeptRuns(deps.state) },
    { ...outcome, metrics: deps.metrics, outcomesOf: recordOutcomes(graph, outcome) }
  );
  return lines.join("\n");
}
