import { expect, test } from "bun:test";
import {
  actedOn,
  COST_LINE,
  costLine,
  dayCost,
  dayOutcomes,
  type MetricPoint,
  type MetricsGet,
  monitoringGet,
  monitoringToken,
} from "../graph/cost.ts";
import type {
  OutcomeEvent,
  RecordOutcomes,
  RecordVersion,
  UndatedOutcome,
} from "../graph/outcome.ts";
import { Unreadable } from "../graph/source.ts";

const DAY = "2026-12-09";
const PROJECT = "acme-metrics";

function point(end: string, mean: number, count: number): MetricPoint {
  return { start: new Date(Date.parse(end) - 60_000).toISOString(), end, mean, count };
}

/** Points of the day, of the day before, and one that ends on the boundary, so belongs before. */
const POINTS = [
  point("2026-12-08T12:00:00Z", 3, 2),
  point("2026-12-09T00:00:00Z", 1, 1),
  point("2026-12-09T06:00:00Z", 1.5, 4),
  point("2026-12-09T18:00:00Z", 0.5, 4),
];

function event(path: string, at: string): OutcomeEvent {
  return { path, outcome: "close", from: at, cut: at, at, commit: "c0ffee", evidence: [] };
}

const EVENTS = [
  event("questions/a.md", "2026-12-09T03:00:00Z"),
  event("questions/a.md", "2026-12-09T20:00:00Z"),
  event("questions/b.md", "2026-12-09T10:00:00Z"),
  event("questions/c.md", "2026-12-08T23:59:59Z"),
];

function metrics(points: MetricPoint[]): { get: MetricsGet; asked: string[][] } {
  const asked: string[][] = [];
  return {
    asked,
    get: async (project, filter, start, end) => {
      asked.push([project, filter, start, end]);
      return { points };
    },
  };
}

function never(): Promise<RecordOutcomes> {
  throw new Error("the items acted on were read although the cost is not known");
}

function dated(events: OutcomeEvent[]): () => Promise<RecordOutcomes> {
  return async () => ({ events, undated: [] });
}

function noDate(path: string, at: string): UndatedOutcome {
  return { path, from: at, at, commit: "c0ffee", evidence: ["slack:C1/9"] };
}

test("the cost line divides the day's cost by the items acted on", async () => {
  const m = metrics(POINTS);
  expect(await costLine(PROJECT, DAY, m.get, dated(EVENTS))).toBe(
    "graph_items cost per acted-on item: $4.00 (8.00 over 2 items, 2026-12-09)"
  );
  expect(m.asked).toEqual([
    [
      PROJECT,
      'metric.type="logging.googleapis.com/user/ctx-agent-cost-usd"',
      "2026-12-09T00:00:00.000Z",
      "2026-12-10T00:00:00.000Z",
    ],
  ]);
  // Control: the day before has its own points and its own item, so another figure.
  expect(await costLine(PROJECT, "2026-12-08", m.get, dated(EVENTS))).toBe(
    "graph_items cost per acted-on item: $7.00 (7.00 over 1 items, 2026-12-08)"
  );
});

test("a day with no metric point reads UNKNOWN, not $0", async () => {
  const outside = [point("2026-12-08T12:00:00Z", 3, 2), point("2026-12-09T00:00:00Z", 1, 1)];
  expect(await dayCost(metrics([]).get, PROJECT, DAY)).toBeNull();
  expect(await dayCost(metrics(outside).get, PROJECT, DAY)).toBeNull();
  expect(await costLine(PROJECT, DAY, metrics(outside).get, never)).toBe(
    "graph_items cost per acted-on item: UNKNOWN (no ctx-agent-cost-usd point for 2026-12-09)"
  );
});

test("a point that cost nothing is a point, so its day costs $0.00 and is not UNKNOWN", async () => {
  expect(await dayCost(metrics([point("2026-12-09T06:00:00Z", 0, 3)]).get, PROJECT, DAY)).toBe(0);
});

test("a day with no item acted on reads n/a", async () => {
  expect(
    await costLine(PROJECT, DAY, metrics(POINTS).get, dated([EVENTS[3] as OutcomeEvent]))
  ).toBe("graph_items cost per acted-on item: n/a (0 items acted on, $8.00, 2026-12-09)");
});

test("an outcome with no date on the day makes the count a floor and the figure a ceiling", async () => {
  const events = async (): Promise<RecordOutcomes> => ({
    events: EVENTS,
    // questions/a.md is counted already; questions/e.md is one more record; the 8th is another day.
    undated: [
      noDate("questions/a.md", "2026-12-09T05:00:00Z"),
      noDate("questions/e.md", "2026-12-09T07:00:00Z"),
      noDate("questions/f.md", "2026-12-08T07:00:00Z"),
    ],
  });
  expect(await costLine(PROJECT, DAY, metrics(POINTS).get, events)).toBe(
    "graph_items cost per acted-on item: at most $4.00 (8.00 over at least 2 items, 2026-12-09; 1 more record had an outcome that day with no date)"
  );
  const only = async (): Promise<RecordOutcomes> => ({
    events: [],
    undated: [noDate("questions/e.md", "2026-12-09T07:00:00Z")],
  });
  expect(await costLine(PROJECT, DAY, metrics(POINTS).get, only)).toBe(
    "graph_items cost per acted-on item: UNKNOWN (0 dated items acted on, but 1 record had an outcome that day with no date; $8.00, 2026-12-09)"
  );
  // Control: an outcome with no date on another day leaves the line as it was.
  const other = async (): Promise<RecordOutcomes> => ({
    events: EVENTS,
    undated: [noDate("questions/f.md", "2026-12-08T07:00:00Z")],
  });
  expect(await costLine(PROJECT, DAY, metrics(POINTS).get, other)).toBe(
    "graph_items cost per acted-on item: $4.00 (8.00 over 2 items, 2026-12-09)"
  );
});

test("an unreadable series reads UNKNOWN", async () => {
  const why = "Cloud Monitoring answered 403 PERMISSION_DENIED: no access";
  const get: MetricsGet = async () => {
    throw new Unreadable(why);
  };
  const line = await costLine(PROJECT, DAY, get, never);
  // The series, its project and why its read failed, in words of the line's own.
  expect(line).toStartWith(`${COST_LINE} UNKNOWN (`);
  expect(line).toContain("ctx-agent-cost-usd");
  expect(line).toContain(PROJECT);
  expect(line).toContain(why);
});

test("items acted on that cannot be read make the line UNKNOWN, never n/a", async () => {
  const why = "the history of questions/a.md cannot be read";
  const unreadable = async (): Promise<RecordOutcomes> => {
    throw new Unreadable(why);
  };
  const line = await costLine(PROJECT, DAY, metrics(POINTS).get, unreadable);
  // The day and why its items' read failed, in words of the line's own.
  expect(line).toStartWith(`${COST_LINE} UNKNOWN (`);
  expect(line).toContain(DAY);
  expect(line).toContain(why);
});

test("graph.metrics_project absent reads off", async () => {
  const get: MetricsGet = async () => {
    throw new Error("the metric was read with no project");
  };
  expect(await costLine("", DAY, get, never)).toBe(
    "graph_items cost per acted-on item: off (graph.metrics_project not set)"
  );
});

test("actedOn counts distinct paths by the UTC day of each event", () => {
  expect(actedOn(EVENTS, DAY)).toBe(2);
  expect(actedOn(EVENTS, "2026-12-08")).toBe(1);
  // 23:30 at UTC-5 is 04:30 the next UTC day.
  expect(actedOn([event("questions/d.md", "2026-12-09T23:30:00-05:00")], "2026-12-10")).toBe(1);
  expect(actedOn([event("questions/d.md", "2026-12-09T23:30:00-05:00")], DAY)).toBe(0);
});

test("the items acted on read the whole history only of a record changed since the day began", async () => {
  const until = "2026-12-10T06:00:00.000Z";
  const asked: string[] = [];
  const v = (commit: string, at: string): RecordVersion => ({
    commit,
    at,
    session: null,
    text: commit,
  });
  const history = async (path: string, since: string, to: string) => {
    asked.push(`${path} ${since} ${to}`);
    if (path !== "questions/a.md") return [];
    const all = [v("a1", "2026-11-01T00:00:00Z"), v("a2", "2026-12-09T09:00:00Z")];
    return all.filter((x) => x.at >= since);
  };
  const classified: string[] = [];
  const found = await dayOutcomes(
    ["questions/a.md", "questions/b.md"],
    DAY,
    until,
    history,
    async (path, versions) => {
      classified.push(`${path} ${versions.map((x) => x.commit).join(",")}`);
      return {
        events: [event(path, "2026-12-09T08:00:00Z")],
        undated: [noDate(path, "2026-12-09T09:00:00Z")],
      };
    }
  );
  expect(found).toEqual({
    events: [event("questions/a.md", "2026-12-09T08:00:00Z")],
    undated: [noDate("questions/a.md", "2026-12-09T09:00:00Z")],
  });
  expect(classified).toEqual(["questions/a.md a1,a2"]);
  expect(asked.sort()).toEqual([
    `questions/a.md 1970-01-01T00:00:00.000Z ${until}`,
    `questions/a.md 2026-12-09T00:00:00.000Z ${until}`,
    `questions/b.md 2026-12-09T00:00:00.000Z ${until}`,
  ]);
});

interface Asked {
  url: string;
  headers: Headers;
}

function answering(...bodies: [number, unknown][]): { fetch: typeof fetch; asked: Asked[] } {
  const asked: Asked[] = [];
  const fake = async (input: string | URL | Request, init?: RequestInit) => {
    asked.push({ url: String(input), headers: new Headers(init?.headers) });
    const next = bodies.shift();
    if (next === undefined) throw new Error("no more answers");
    return new Response(JSON.stringify(next[1]), { status: next[0] });
  };
  return { fetch: fake as typeof fetch, asked };
}

function series(...points: Record<string, unknown>[]): Record<string, unknown> {
  return {
    metric: { type: "logging.googleapis.com/user/ctx-agent-cost-usd" },
    metricKind: "DELTA",
    valueType: "DISTRIBUTION",
    points,
  };
}

function apiPoint(end: string, count: string, mean?: number): Record<string, unknown> {
  const start = new Date(Date.parse(end) - 60_000).toISOString();
  return {
    interval: { startTime: start, endTime: end },
    value: { distributionValue: mean === undefined ? { count } : { count, mean } },
  };
}

test("the reader asks the project the config names", async () => {
  const api = answering(
    [
      200,
      {
        timeSeries: [series(apiPoint("2026-12-09T06:01:00Z", "4", 1.5))],
        nextPageToken: "page-2",
      },
    ],
    [200, { timeSeries: [series(apiPoint("2026-12-09T18:01:00Z", "2"))] }]
  );
  const get = monitoringGet(async () => "token-1", api.fetch);
  const read = await get(
    PROJECT,
    'metric.type="x"',
    "2026-12-09T00:00:00Z",
    "2026-12-10T00:00:00Z"
  );
  const first = new URL(api.asked[0]?.url as string);
  expect(first.origin + first.pathname).toBe(
    "https://monitoring.googleapis.com/v3/projects/acme-metrics/timeSeries"
  );
  expect(first.searchParams.get("filter")).toBe('metric.type="x"');
  expect(first.searchParams.get("interval.startTime")).toBe("2026-12-09T00:00:00Z");
  expect(first.searchParams.get("interval.endTime")).toBe("2026-12-10T00:00:00Z");
  expect(api.asked[0]?.headers.get("authorization")).toBe("Bearer token-1");
  expect(new URL(api.asked[1]?.url as string).searchParams.get("pageToken")).toBe("page-2");
  // A distribution's count arrives as text, and a mean of zero is left out of the answer.
  expect(read.points).toEqual([
    { start: "2026-12-09T06:00:00.000Z", end: "2026-12-09T06:01:00Z", mean: 1.5, count: 4 },
    { start: "2026-12-09T18:00:00.000Z", end: "2026-12-09T18:01:00Z", mean: 0, count: 2 },
  ]);
});

test("a day the metric has no series is a read with no point", async () => {
  const get = monitoringGet(async () => "token-1", answering([200, {}]).fetch);
  expect(await get(PROJECT, "f", "s", "e")).toEqual({ points: [] });
});

test("a metric that does not exist yet is unreadable, with the answer's status and message", async () => {
  const notFound: [number, unknown] = [
    404,
    { error: { code: 404, status: "NOT_FOUND", message: "Cannot find the metric." } },
  ];
  const api = answering(notFound, notFound);
  const get = monitoringGet(async () => "token-1", api.fetch);
  const error = await get(PROJECT, "f", "s", "e").then(
    () => null,
    (e: unknown) => e
  );
  expect(error).toBeInstanceOf(Unreadable);
  const message = (error as Unreadable).message;
  for (const fact of [
    "404",
    "NOT_FOUND",
    "projects/acme-metrics/timeSeries",
    "Cannot find the metric.",
  ]) {
    expect(message).toContain(fact);
  }
  const line = await costLine(PROJECT, DAY, get, never);
  expect(line.startsWith(`${COST_LINE} UNKNOWN (`)).toBe(true);
  expect(line).toContain("ctx-agent-cost-usd");
  expect(line).toContain(message);
});

test("a point that is not a distribution is unreadable, never read as $0", async () => {
  const api = answering([
    200,
    {
      timeSeries: [
        {
          ...series(),
          points: [{ interval: { endTime: "2026-12-09T06:00:00Z" }, value: { int64Value: "3" } }],
        },
      ],
    },
  ]);
  await expect(monitoringGet(async () => "t", api.fetch)(PROJECT, "f", "s", "e")).rejects.toThrow(
    Unreadable
  );
});

test("a reader with no token is unreadable", async () => {
  const get = monitoringGet(async () => {
    throw new Unreadable("no token");
  }, answering().fetch);
  await expect(get(PROJECT, "f", "s", "e")).rejects.toThrow(new Unreadable("no token"));
});

test("the token comes from the metadata server where it answers, else from gcloud", async () => {
  const ran: string[][] = [];
  const gcloud = async (cmd: string[]) => {
    ran.push(cmd);
    return { code: 0, stdout: "gcloud-token\n", stderr: "", timedOut: false };
  };
  const metadata = answering([200, { access_token: "metadata-token", expires_in: 3599 }]);
  expect(await monitoringToken(metadata.fetch, gcloud)).toBe("metadata-token");
  expect(metadata.asked[0]?.url).toBe(
    "http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token"
  );
  expect(metadata.asked[0]?.headers.get("metadata-flavor")).toBe("Google");
  expect(ran).toEqual([]);

  const noServer = (async () => {
    throw new TypeError("fetch failed");
  }) as unknown as typeof fetch;
  expect(await monitoringToken(noServer, gcloud)).toBe("gcloud-token");
  expect(ran).toEqual([["gcloud", "auth", "print-access-token"]]);

  // A metadata server that answers with no token, as on a machine with no account attached.
  const noAccount = answering([404, { error: "not found" }]);
  expect(await monitoringToken(noAccount.fetch, gcloud)).toBe("gcloud-token");
});

test("no token from either source is unreadable and names both", async () => {
  const noServer = (async () => {
    throw new TypeError("fetch failed");
  }) as unknown as typeof fetch;
  const gcloud = async () => ({
    code: 1,
    stdout: "",
    stderr: "ERROR: no account\n",
    timedOut: false,
  });
  const error = await monitoringToken(noServer, gcloud).catch((e: unknown) => e);
  expect(error).toBeInstanceOf(Unreadable);
  expect((error as Error).message).toContain("fetch failed");
  expect((error as Error).message).toContain("ERROR: no account");
});
