import type { CommandResult } from "./commands.ts";
import { DAY_MS } from "./day.ts";
import { asObject, field, listField, stringField } from "./json.ts";
import type {
  OutcomeEvent,
  RecordHistory,
  RecordOutcomes,
  RecordVersion,
  UndatedOutcome,
} from "./outcome.ts";
import { Unreadable } from "./source.ts";

/** One point of a distribution series: the values logged in `(start, end]`. */
export interface MetricPoint {
  start: string;
  end: string;
  mean: number;
  count: number;
}

/** A Cloud Monitoring `timeSeries` list; it throws `Unreadable`, saying why, for a failed read. */
export type MetricsGet = (
  project: string,
  filter: string,
  start: string,
  end: string
) => Promise<{ points: MetricPoint[] }>;

const COST_METRIC = "ctx-agent-cost-usd";
export const COST_LINE = "graph_items cost per acted-on item:";
const EPOCH = new Date(0).toISOString();
/** How many record histories are read at once. */
const HISTORY_READS = 8;
const METADATA_TOKEN_URL =
  "http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token";
const METADATA_TIMEOUT_MS = 2_000;
const GCLOUD_TIMEOUT_MS = 30_000;
const MONITORING_TIMEOUT_MS = 60_000;

/**
 * The outcomes, dated and with no date, of the records in `paths` that changed since `day` began.
 * An outcome is never shown after the version that records it, so a record with no version since
 * then has no outcome that day and needs no whole-history read. `until` reaches past the day,
 * because the graph records an act some time after it happened.
 */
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

/**
 * The cost the ctx agents logged over the UTC day, each point's `mean × count`, or null when the
 * day has no point. A delta point holds what was logged in `(start, end]`, so a point ending at
 * midnight belongs to the day before.
 */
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

/** The distinct record paths with an outcome event dated that UTC day: the items acted on. */
export function actedOn(events: readonly OutcomeEvent[], day: string): number {
  return new Set(events.filter((e) => onDay(e.at, day)).map((e) => e.path)).size;
}

/** The distinct records, none of them among `events`' that day, with an outcome that day with no date. */
function undatedOn(
  undated: readonly UndatedOutcome[],
  events: readonly OutcomeEvent[],
  day: string
): number {
  const counted = new Set(events.filter((e) => onDay(e.at, day)).map((e) => e.path));
  return new Set(undated.filter((u) => onDay(u.at, day) && !counted.has(u.path)).map((u) => u.path))
    .size;
}

/**
 * The report's cost line. The items acted on are read only once the day's cost is known, since
 * reading them costs a history read per record. A record with an outcome that day that has no date
 * may be one more item acted on, so with one the count is a floor and the figure a ceiling.
 */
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

/**
 * An access token for Cloud Monitoring: the metadata server's default account where it answers
 * (a pod's Workload Identity principal, a VM's account), else the active gcloud account.
 */
export async function monitoringToken(
  fetcher: typeof fetch,
  capture: (cmd: string[], options: { timeoutMs: number }) => Promise<CommandResult>
): Promise<string> {
  let metadata: string;
  try {
    const answer = await fetcher(METADATA_TOKEN_URL, {
      headers: { "Metadata-Flavor": "Google" },
      signal: AbortSignal.timeout(METADATA_TIMEOUT_MS),
    });
    const token = stringField(await answer.json().catch(() => null), "access_token");
    if (answer.ok && token !== "") return token;
    metadata = `the metadata server answered ${answer.status} with no token`;
  } catch (error) {
    metadata = `no metadata server answered: ${error instanceof Error ? error.message : String(error)}`;
  }
  const r = await capture(["gcloud", "auth", "print-access-token"], {
    timeoutMs: GCLOUD_TIMEOUT_MS,
  });
  const token = r.code === 0 ? r.stdout.trim() : "";
  if (token !== "") return token;
  const why = r.timedOut
    ? `ran past ${GCLOUD_TIMEOUT_MS / 1000} s`
    : (r.stderr || r.stdout).trim().split("\n")[0] || `exited ${r.code}`;
  throw new Unreadable(
    `no token for Cloud Monitoring: ${metadata}; gcloud auth print-access-token ${why}`
  );
}

function countOf(value: unknown): number | null {
  if (value === undefined) return 0;
  const n = typeof value === "string" && /^\d+$/.test(value) ? Number(value) : value;
  return typeof n === "number" && Number.isFinite(n) && n >= 0 ? n : null;
}

/** A point of a distribution series; the JSON form leaves out a zero mean and a zero count. */
function pointOf(raw: unknown, where: string): MetricPoint {
  const interval = field(raw, "interval");
  const distribution = asObject(field(field(raw, "value"), "distributionValue"));
  const end = stringField(interval, "endTime");
  const mean = field(distribution, "mean") ?? 0;
  const count = countOf(field(distribution, "count"));
  if (distribution === null || end === "" || typeof mean !== "number" || count === null) {
    throw new Unreadable(
      `${where} gave a point that is not a distribution: ${JSON.stringify(raw)}`
    );
  }
  return { start: stringField(interval, "startTime"), end, mean, count };
}

/** The Cloud Monitoring API's `projects/<project>/timeSeries` list, every page of it. */
export function monitoringGet(token: () => Promise<string>, fetcher: typeof fetch): MetricsGet {
  return async (project, filter, start, end) => {
    const where = `projects/${project}/timeSeries`;
    const authorization = `Bearer ${await token()}`;
    const points: MetricPoint[] = [];
    let page = "";
    do {
      const query = new URLSearchParams({
        filter,
        "interval.startTime": start,
        "interval.endTime": end,
        pageSize: "1000",
      });
      if (page !== "") query.set("pageToken", page);
      let answer: Response;
      let body: unknown;
      try {
        answer = await fetcher(
          `https://monitoring.googleapis.com/v3/projects/${encodeURIComponent(project)}/timeSeries?${query}`,
          {
            headers: { Authorization: authorization },
            signal: AbortSignal.timeout(MONITORING_TIMEOUT_MS),
          }
        );
        body = await answer.json().catch(() => null);
      } catch (error) {
        throw new Unreadable(
          `Cloud Monitoring did not answer for ${where}: ${error instanceof Error ? error.message : String(error)}`
        );
      }
      if (!answer.ok) {
        const error = field(body, "error");
        const status = stringField(error, "status");
        throw new Unreadable(
          `Cloud Monitoring answered ${answer.status}${status === "" ? "" : ` ${status}`} for ${where}: ${stringField(error, "message") || "no message"}`
        );
      }
      for (const series of listField(body, "timeSeries")) {
        for (const raw of listField(series, "points")) points.push(pointOf(raw, where));
      }
      page = stringField(body, "nextPageToken");
    } while (page !== "");
    return { points };
  };
}
