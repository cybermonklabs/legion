import { readdir, readFile } from "node:fs/promises";
import { join } from "node:path";
import type { GraphConfig } from "../../lib/graph-config.ts";
import { field, isStrings } from "../../lib/json.ts";
import { COST_LINE, costLine, dayOutcomes } from "./cost.ts";
import type { OutcomeDeps } from "./daily-agreement.ts";
import type { GraphEntry } from "./entry.ts";
import type { MetricsGet } from "./metrics.ts";
import { outcomeEvents } from "./outcome.ts";
import { datedFacts } from "./outcome-facts.ts";
import { githubHistory } from "./outcome-history.ts";
import { pathsOpenOn, type WakeRecord } from "./wakes.ts";

export interface KeptRun {
  at: string;
  mode: GraphEntry["mode"];
  cost: number;
  unpriced: number;
  advisor: number;
}

export interface KeptRuns {
  runs: KeptRun[];
  bad: string[];
}

function keptRunOf(raw: unknown): KeptRun | null {
  const at = field(raw, "at");
  const mode = field(raw, "mode");
  const cost = field(raw, "cost");
  const unpriced = field(raw, "unpriced");
  const advisor = field(raw, "advisor");
  const declared = field(raw, "declared");
  const failure = field(raw, "failure");
  if (
    typeof at !== "string" ||
    Number.isNaN(Date.parse(at)) ||
    (mode !== "shadow" && mode !== "decide") ||
    typeof cost !== "number" ||
    typeof unpriced !== "number" ||
    typeof advisor !== "number" ||
    !isStrings(field(raw, "tools")) ||
    !isStrings(field(raw, "models")) ||
    (declared !== null && !isStrings(declared)) ||
    (failure !== null && typeof failure !== "string")
  ) {
    return null;
  }
  return { at, mode, cost, unpriced, advisor };
}

export async function readKeptRuns(state: string): Promise<KeptRuns> {
  const dir = join(state, "judgements");
  let names: string[];
  try {
    names = (await readdir(dir)).filter((name) => name.endsWith(".json")).sort();
  } catch (error) {
    if (field(error, "code") === "ENOENT") return { runs: [], bad: [] };
    throw error;
  }
  const kept: KeptRuns = { runs: [], bad: [] };
  for (const name of names) {
    let run: KeptRun | null = null;
    try {
      run = keptRunOf(JSON.parse(await readFile(join(dir, name), "utf8")));
    } catch {}
    if (run === null) kept.bad.push(`${join(dir, name)} holds no time, mode, cost and tool counts`);
    else kept.runs.push(run);
  }
  return kept;
}

function costFloor(unpriced: number, advisor: number): string {
  const causes: string[] = [];
  if (unpriced > 0) causes.push(`${unpriced} model calls carried no price`);
  if (advisor > 0) causes.push(`an advisor ran (${advisor} events) and its calls carry no price`);
  return causes.length === 0 ? "" : `; ${causes.join(" and ")}, so the cost is a floor`;
}

export function modelCostLine(kept: KeptRuns, mode: GraphEntry["mode"], day: string): string {
  const head = `graph_items ${mode} model cost, ${day}:`;
  if (kept.bad.length > 0) {
    const more = kept.bad.length === 1 ? "" : `; ${kept.bad.length - 1} more`;
    return `${head} UNKNOWN (${kept.bad[0]}${more})`;
  }
  const runs = kept.runs.filter((r) => r.mode === mode && r.at.slice(0, 10) === day);
  const sum = (key: "cost" | "unpriced" | "advisor") => runs.reduce((n, r) => n + r[key], 0);
  return `${head} $${sum("cost").toFixed(2)} over ${runs.length} judge runs${costFloor(sum("unpriced"), sum("advisor"))}`;
}

export interface ActedOnDeps extends OutcomeDeps {
  metrics: MetricsGet;
}

export function actedOnCostLine(
  config: GraphConfig,
  day: string,
  wakes: readonly WakeRecord[],
  deps: ActedOnDeps
): Promise<string> {
  if (config.mode === "off") return Promise.resolve(`${COST_LINE} off (kinds.graph_items is off)`);
  const who = { person: config.person, github: config.ownerGithub, email: config.ownerEmail };
  return costLine(config.metricsProject, day, deps.metrics, async () => {
    const facts = datedFacts(deps.ctx, deps.get, deps.gh);
    return dayOutcomes(
      pathsOpenOn(wakes, day),
      day,
      deps.now().toISOString(),
      githubHistory(config.repository, deps.gh),
      (path, versions) => outcomeEvents(path, versions, who, facts)
    );
  });
}
