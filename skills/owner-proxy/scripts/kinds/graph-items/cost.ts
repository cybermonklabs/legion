import { Unreadable } from "../../lib/commands.ts";
import { DAY_MS } from "./day.ts";
import type { MetricsGet } from "./metrics.ts";
import type {
  OutcomeEvent,
  RecordHistory,
  RecordOutcomes,
  RecordVersion,
  UndatedOutcome,
} from "./outcome.ts";

const COST_METRIC = "ctx-agent-cost-usd";
export const COST_LINE = "graph_items cost per acted-on item:";
const EPOCH = new Date(0).toISOString();
const HISTORY_READS = 8;
export async function dayOutcomes(
  paths: readonly string[],
  day: string,
  until: string,
  history: RecordHistory,
  classify: (path: string, versions: readonly RecordVersion[]) => Promise<RecordOutcomes>
): Promise<RecordOutcomes> {
  const since = new Date(`${day}T00:00:00Z`).toISOString();
  const queue = [...paths];
  const found: RecordOutcomes = { events: [], undated: [] };
  const reader = async () => {
    for (let path = queue.shift(); path !== undefined; path = queue.shift()) {
      if ((await history(path, since, until)).length === 0) continue;
      const { events, undated } = await classify(path, await history(path, EPOCH, until));
      found.events.push(...events);
      found.undated.push(...undated);
    }
  };
  await Promise.all(Array.from({ length: Math.min(HISTORY_READS, queue.length) }, reader));
  return found;
}

export async function dayCost(
  get: MetricsGet,
  project: string,
  day: string
): Promise<number | null> {
  const start = Date.parse(`${day}T00:00:00Z`);
  const end = start + DAY_MS;
  const read = await get(
    project,
    `metric.type="logging.googleapis.com/user/${COST_METRIC}"`,
    new Date(start).toISOString(),
    new Date(end).toISOString()
  );
  const points = read.points.filter((p) => {
    const at = Date.parse(p.end);
    return at > start && at <= end;
  });
  return points.length === 0 ? null : points.reduce((sum, p) => sum + p.mean * p.count, 0);
}

function onDay(at: string, day: string): boolean {
  return new Date(at).toISOString().slice(0, 10) === day;
}

export function actedOn(events: readonly OutcomeEvent[], day: string): number {
  return new Set(events.filter((e) => onDay(e.at, day)).map((e) => e.path)).size;
}

function undatedOn(
  undated: readonly UndatedOutcome[],
  events: readonly OutcomeEvent[],
  day: string
): number {
  const counted = new Set(events.filter((e) => onDay(e.at, day)).map((e) => e.path));
  return new Set(undated.filter((u) => onDay(u.at, day) && !counted.has(u.path)).map((u) => u.path))
    .size;
}

export async function costLine(
  project: string,
  day: string,
  get: MetricsGet,
  outcomes: () => Promise<RecordOutcomes>
): Promise<string> {
  if (project === "") return `${COST_LINE} off (graph.metrics_project not set)`;
  let cost: number | null;
  try {
    cost = await dayCost(get, project, day);
  } catch (error) {
    if (!(error instanceof Unreadable)) throw error;
    return `${COST_LINE} UNKNOWN (the ${COST_METRIC} series of ${project} cannot be read: ${error.message})`;
  }
  if (cost === null) return `${COST_LINE} UNKNOWN (no ${COST_METRIC} point for ${day})`;
  let n: number;
  let more: number;
  try {
    const { events, undated } = await outcomes();
    n = actedOn(events, day);
    more = undatedOn(undated, events, day);
  } catch (error) {
    if (!(error instanceof Unreadable)) throw error;
    return `${COST_LINE} UNKNOWN (the items acted on ${day} cannot be read: ${error.message})`;
  }
  const records = more === 1 ? "record" : "records";
  if (n === 0 && more > 0) {
    return `${COST_LINE} UNKNOWN (0 dated items acted on, but ${more} ${records} had an outcome that day with no date; $${cost.toFixed(2)}, ${day})`;
  }
  if (n === 0) return `${COST_LINE} n/a (0 items acted on, $${cost.toFixed(2)}, ${day})`;
  if (more > 0) {
    return `${COST_LINE} at most $${(cost / n).toFixed(2)} (${cost.toFixed(2)} over at least ${n} items, ${day}; ${more} more ${records} had an outcome that day with no date)`;
  }
  return `${COST_LINE} $${(cost / n).toFixed(2)} (${cost.toFixed(2)} over ${n} items, ${day})`;
}
