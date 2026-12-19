import { readdir, readFile } from "node:fs/promises";
import { join } from "node:path";
import { type GraphConfig, GraphConfigError, graphConfigOf, parseDuration } from "./config.ts";
import { COST_LINE, costLine, dayOutcomes, type MetricsGet } from "./cost.ts";
import type { GhGet } from "./coverage.ts";
import type { RunCtx } from "./ctx.ts";
import { DAY_MS } from "./day.ts";
import { type GraphEntry, latestEntries } from "./entry.ts";
import { field, isStrings } from "./json.ts";
import { datedFacts, githubHistory, outcomeEvents } from "./outcome.ts";
import { missingFromRecord, recordDay, recordName } from "./record-doc.ts";
import { type DispatchGet, Unreadable } from "./source.ts";
import {
  absent,
  FullRecords,
  lastReadable,
  type ReadableWake,
  readStateEntries,
  readWakes,
  type WakeRecord,
} from "./state.ts";

/** What `report` reads besides the state directory, and where it prints. */
export interface ReportDeps {
  readConfig: (path: string) => Promise<Record<string, unknown>>;
  ctx: (server: string) => RunCtx;
  dispatchGet: DispatchGet;
  gh: GhGet;
  /** Cloud Monitoring's time series, which the report's cost line reads. */
  metrics: MetricsGet;
  now: () => Date;
  out: (line: string) => void;
}

/** Why the judge cost is a floor: model calls with no price, or an advisor whose calls no stream prices. */
function costFloor(unpriced: number, advisor: number): string {
  const causes: string[] = [];
  if (unpriced > 0) causes.push(`${unpriced} model calls carried no price`);
  if (advisor > 0) causes.push(`an advisor ran (${advisor} events) and its calls carry no price`);
  return causes.length === 0 ? "" : `; ${causes.join(" and ")}, so the cost is a floor`;
}

function actLine(entry: GraphEntry): string {
  const act = entry.act;
  switch (act?.type) {
    case "close":
      return `close (${act.status}) on ${act.evidence.source}`;
    case "link":
      return `link ${act.urls.join(", ")}`;
    case "hand_on":
      return `hand on to ${act.to} by ${act.via}${act.url === "" ? "" : ` on ${act.url}`}`;
    default:
      return entry.verdict ?? entry.state;
  }
}

/**
 * The records the owner owned or waited on through `day`: each readable wake of the state's
 * `wakes.jsonl` before the day ended. Without a wake from before the day began, a record that
 * closed early that day was never listed, so the set is not known.
 */
function pathsOpenOn(wakes: readonly WakeRecord[], day: string): string[] {
  const start = Date.parse(`${day}T00:00:00Z`);
  const readable = wakes.filter(
    (w): w is ReadableWake => w.ok && Date.parse(w.at) < start + DAY_MS
  );
  if (!readable.some((w) => Date.parse(w.at) <= start)) {
    throw new Unreadable(
      `no readable wake at or before ${day}T00:00:00Z, so the records open that day are not known`
    );
  }
  return [...new Set(readable.flatMap((w) => [...w.owner, ...w.waiting_on]))];
}

/**
 * The cost line of `day`: the day's ctx agent cost over the records whose history shows an
 * outcome that day, the records read from the state's wakes rather than a daily record. An outcome
 * with no date that day goes with them, so the line says when its count is a floor.
 */
async function costOf(
  configPath: string | undefined,
  day: string,
  wakes: readonly WakeRecord[],
  deps: ReportDeps
): Promise<string> {
  if (configPath === undefined) {
    return `${COST_LINE} UNKNOWN (no --config, so graph.metrics_project is not known)`;
  }
  let config: GraphConfig;
  try {
    config = graphConfigOf(await deps.readConfig(configPath), parseDuration);
  } catch (error) {
    const refused = error instanceof GraphConfigError ? "the config is refused: " : "";
    return `${COST_LINE} UNKNOWN (${refused}${error instanceof Error ? error.message : String(error)})`;
  }
  if (config.mode === "off") return `${COST_LINE} off (kinds.graph_items is off)`;
  const until = deps.now().toISOString();
  const who = { person: config.person, github: config.ownerGithub, email: config.ownerEmail };
  return costLine(config.metricsProject, day, deps.metrics, async () => {
    const facts = datedFacts(deps.ctx(config.server), deps.dispatchGet, deps.gh);
    return dayOutcomes(
      pathsOpenOn(wakes, day),
      day,
      until,
      githubHistory(config.repository, deps.gh),
      (path, versions) => outcomeEvents(path, versions, who, facts)
    );
  });
}

const RECORD_LINE = "graph_items entries not yet in the record:";

/**
 * How many entries of the log made on `day` or later their day's record document lacks. The next
 * wake adds those of the last two UTC days; one older than that is the audit's failure. `full`
 * names the days from `day` on whose document Dispatch refused as too large.
 */
async function recordLine(
  configPath: string | undefined,
  day: string,
  entries: readonly GraphEntry[],
  full: readonly string[],
  deps: ReportDeps
): Promise<string> {
  if (configPath === undefined) {
    return `${RECORD_LINE} UNKNOWN (no --config, so the records project is not known)`;
  }
  let project: string;
  try {
    project = graphConfigOf(await deps.readConfig(configPath), parseDuration).recordsProject;
  } catch (error) {
    const refused = error instanceof GraphConfigError ? "the config is refused: " : "";
    return `${RECORD_LINE} UNKNOWN (${refused}${error instanceof Error ? error.message : String(error)})`;
  }
  if (project === "") return `${RECORD_LINE} UNKNOWN (the config names no records project)`;
  try {
    const since = entries.filter((e) => recordDay(e.at) >= day);
    const missing = (await missingFromRecord(deps.dispatchGet, project, since)).length;
    const refused =
      full.length === 0
        ? ""
        : `; Dispatch refused ${full.map(recordName).join(", ")} as too large, so the runner sends ${full.length === 1 ? "it" : "them"} nothing more`;
    return `${RECORD_LINE} ${missing}${refused}`;
  } catch (error) {
    if (!(error instanceof Unreadable)) throw error;
    return `${RECORD_LINE} UNKNOWN (${error.message})`;
  }
}

export async function report(
  state: string,
  deps: ReportDeps,
  configPath: string | undefined,
  day: string
): Promise<number> {
  const entries = await readStateEntries(state);
  const wakes = await readWakes(state);
  const latest = latestEntries(entries);
  const tools: string[] = [];
  const offered: string[] = [];
  const models = new Set<string>();
  let advisor = 0;
  let unpriced = 0;
  let cost = 0;
  let runs = 0;
  const dir = join(state, "judgements");
  let names: string[] = [];
  try {
    names = (await readdir(dir)).sort();
  } catch (error) {
    if (!absent(error)) throw error;
  }
  let failedEarly = 0;
  for (const name of names) {
    const judgement: unknown = JSON.parse(await readFile(join(dir, name), "utf8"));
    const called = field(judgement, "tools");
    const declared = field(judgement, "declared");
    const spent = field(judgement, "cost");
    const advised = field(judgement, "advisor");
    const unpricedCalls = field(judgement, "unpriced");
    const answered = field(judgement, "models");
    const failure = field(judgement, "failure");
    // These counts are the report's evidence that no judge could write: an uncountable run stops it.
    if (
      !isStrings(called) ||
      (declared !== null && !isStrings(declared)) ||
      typeof spent !== "number" ||
      typeof advised !== "number" ||
      typeof unpricedCalls !== "number" ||
      !isStrings(answered) ||
      (failure !== null && typeof failure !== "string")
    ) {
      throw new Error(`${join(dir, name)} holds no tools, offered tools, advisor, cost and models`);
    }
    runs += 1;
    cost += spent;
    // A run that failed before any model call offered nothing and answered nothing: it is a
    // failed run, not a judge whose tools are unknown.
    if (
      failure !== null &&
      declared === null &&
      called.length === 0 &&
      advised === 0 &&
      answered.length === 0
    ) {
      failedEarly += 1;
      continue;
    }
    tools.push(...called);
    if (declared === null) offered.push("(unknown)");
    else offered.push(...declared);
    advisor += advised;
    unpriced += unpricedCalls;
    for (const model of answered) models.add(model);
  }
  const costText = await costOf(configPath, day, wakes, deps);
  const full = (await FullRecords.read(state)).since(day);
  const recordText = await recordLine(configPath, day, entries, full, deps);

  const finals = [...latest.values()].filter((e) => e.state === "final");
  const retries = [...latest.values()].filter((e) => e.state === "retry");
  const inProgress = [...latest.values()].filter((e) => e.state === "in_progress");
  const count = (verdict: string) => finals.filter((e) => e.verdict === verdict).length;
  const lastOk = lastReadable(wakes);
  const lines = [`graph_items shadow log: ${state}`];
  if (lastOk === undefined) lines.push("No readable wake yet.");
  else {
    lines.push(
      `Latest readable wake ${lastOk.at}: owner ${lastOk.owner.length}, waiting_on ${lastOk.waiting_on.length}, ${lastOk.items} items; listed ${lastOk.listed.length}, running ${lastOk.running}, waiting ${lastOk.waiting}`
    );
  }
  const isolated = tools.length === 0 && offered.length === 0 && advisor === 0;
  lines.push(
    `Wakes: ${wakes.length}, unreadable ${wakes.filter((w) => !w.ok).length}`,
    `${finals.length} items judged: close ${count("close")}, link ${count("link")}, hand_on ${count("hand_on")}, ask ${count("ask")}; retry ${retries.length}`,
    `Judgements in progress ${inProgress.length}`,
    `Judge runs ${runs}: tool calls ${tools.length}, tools offered ${offered.length}, advisor events ${advisor}; failed before a model call ${failedEarly}`,
    `Judge cost: $${cost.toFixed(2)} over ${runs} judge runs${costFloor(unpriced, advisor)}`,
    costText,
    recordText,
    `Judge models: ${[...models].sort().join(", ") || "none"}`,
    isolated
      ? "Writes: only the day's record document: the kind's own section, and the document's heading when it makes the document. No ask, comment, issue or graph write, and no judge had a tool."
      : "Writes: UNKNOWN. A judge called or was offered a tool, or an advisor ran beside it.",
    ""
  );
  const asks = finals.filter((e) => e.act?.type === "ask");
  lines.push(`## Would ask the owner (${asks.length})`, "");
  for (const entry of asks) {
    if (entry.act?.type !== "ask") continue;
    const options = entry.act.options.map((o) => o.label).join(" | ");
    lines.push(
      `- \`${entry.item}\` (${entry.roles.join(", ")}): ${entry.act.question.split("\n")[0]}`
    );
    lines.push(`  Options: ${options || "none"}. ${entry.reason}`);
  }
  const settled = finals.filter((e) => e.act?.type !== "ask");
  lines.push("", `## Settled without the owner (${settled.length})`, "");
  for (const entry of settled)
    lines.push(
      `- \`${entry.item}\` (${entry.roles.join(", ")}): ${actLine(entry)}. ${entry.reason}`
    );
  lines.push("", `## Judged again on a later wake (${retries.length})`, "");
  for (const entry of retries) lines.push(`- \`${entry.item}\`: ${entry.reason}`);
  for (const line of lines) deps.out(line);
  return 0;
}
