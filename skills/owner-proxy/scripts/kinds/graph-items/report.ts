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

const DAY = /^\d{4}-\d{2}-\d{2}$/;

// The day the report covers: the date the report names, or, from a caller that names
// none, the day of the latest entry it gives the hook, or else today in UTC.
export function reportDay(entries: readonly ProxyEntry[], now: Date, day?: string): string {
  if (day !== undefined) {
    if (!DAY.test(day) || Number.isNaN(Date.parse(`${day}T00:00:00Z`))) {
      throw new Error(`the report day must be a date in YYYY-MM-DD form, not ${day}`);
    }
    return day;
  }
  const latest = entries.reduce((last, entry) => (entry.at > last ? entry.at : last), "");
  return (latest === "" ? now.toISOString() : latest).slice(0, 10);
}

// reportSection (C-hooks): the kind's lines for the report's day come from its own
// records, wake lines and kept judge runs, not from the engine's entries.
export async function graphReportSection(
  entries: readonly ProxyEntry[],
  config: ProxyConfig,
  deps: GraphDeps,
  reported?: string
): Promise<string> {
  const graph = config.graph;
  const day = reportDay(entries, deps.now(), reported);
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
