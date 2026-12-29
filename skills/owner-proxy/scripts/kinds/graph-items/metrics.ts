import { type CommandResult, Unreadable } from "../../lib/commands.ts";
import { asObject, field, listField, stringField } from "../../lib/json.ts";

export interface MetricPoint {
  start: string;
  end: string;
  mean: number;
  count: number;
}

export type MetricsGet = (
  project: string,
  filter: string,
  start: string,
  end: string
) => Promise<{ points: MetricPoint[] }>;

const METADATA_TOKEN_URL =
  "http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token";
const METADATA_TIMEOUT_MS = 2_000;
const GCLOUD_TIMEOUT_MS = 30_000;
const MONITORING_TIMEOUT_MS = 60_000;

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

export function countOf(value: unknown): number | null {
  if (value === undefined) return 0;
  const n = typeof value === "string" && /^\d+$/.test(value) ? Number(value) : value;
  return typeof n === "number" && Number.isFinite(n) && n >= 0 ? n : null;
}

export function pointOf(raw: unknown, where: string): MetricPoint {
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
