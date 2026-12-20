import { beforeEach, expect, test } from "bun:test";
import { readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { MetricsGet } from "../graph/cost.ts";
import type { GraphEntry } from "../graph/entry.ts";
import { main } from "../graph/shadow.ts";
import { Unreadable } from "../graph/source.ts";
import {
  A,
  ASK,
  B,
  CLOSE,
  CONFIG,
  fenced,
  harness,
  openItem,
  RECORD,
  RECORD_NAME,
  REFUSED,
  readEntries,
  recordText,
} from "./fixtures/shadow-harness.ts";

const scratch = temporaryDirectories("graph-report");
let state: string;
beforeEach(() => {
  state = scratch();
});

function entries(): GraphEntry[] {
  return readEntries(state);
}

test("the report counts the entries of its day and later that the day documents lack", async () => {
  const h = harness({
    owner: [openItem(A, "2026-11-01")],
    waiting: [],
    answers: { [A]: [() => ({ text: fenced(CLOSE) })] },
  });
  const edit = h.deps.dispatchDocEdit;
  h.deps.dispatchDocEdit = async () => REFUSED;
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  const line = async (argv: string[]) => {
    h.output.length = 0;
    expect(await main(["report", "--state", state, ...argv], h.deps)).toBe(0);
    return h.output.find((l) => l.startsWith("graph_items entries not yet in the record:"));
  };
  // The final entry; the in_progress entry before it is the log's alone.
  expect(await line(["--config", "c.yaml"])).toBe("graph_items entries not yet in the record: 1");
  // Entries of the days before the report's day are not its count.
  expect(await line(["--config", "c.yaml", "--day", "2026-12-11"])).toBe(
    "graph_items entries not yet in the record: 0"
  );
  // UNKNOWN, never a count, naming what it could not know from; its wording is the report's own.
  const unknown = "graph_items entries not yet in the record: UNKNOWN (";
  const noConfig = await line([]);
  expect(noConfig).toStartWith(unknown);
  expect(noConfig).toContain("--config");
  const get = h.deps.dispatchGet;
  h.deps.dispatchGet = async (path) =>
    path.includes("/artifacts/")
      ? { status: 500, body: { error: "OVERLOADED: the server had no room for the request" } }
      : get(path);
  const unread = await line(["--config", "c.yaml"]);
  const path = `/api/v1/projects/REC/artifacts/${RECORD}`;
  expect(unread).toStartWith(unknown);
  // The document, its project apart from the path read, the path, and what Dispatch answered.
  expect(unread).toContain(RECORD_NAME);
  expect(unread?.replace(path, "")).toContain("REC");
  expect(unread).toContain(path);
  expect(unread).toContain("500");
  expect(unread).toContain("OVERLOADED: the server had no room for the request");
  h.deps.dispatchGet = get;
  h.deps.dispatchDocEdit = edit;
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  expect(await line(["--config", "c.yaml"])).toBe("graph_items entries not yet in the record: 0");
});

test("the report lists the latest wake, the verdicts and what the kind would ask the owner", async () => {
  const h = harness({
    answers: { [A]: [() => ({ text: fenced(CLOSE) })], [B]: [() => ({ text: fenced(ASK) })] },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  h.output.length = 0;
  expect(await main(["report", "--state", state], h.deps)).toBe(0);
  const report = h.output.join("\n");
  expect(report).toContain("owner 1, waiting_on 3, 3 items; listed 2, running 0, waiting 1");
  expect(report).toContain("2 items judged: close 1, link 0, hand_on 0, ask 1; retry 0");
  expect(report).toContain("Judge runs 2: tool calls 0, tools offered 0, advisor events 0");
  expect(report).toContain("Judge cost: $0.20 over 2 judge runs");
  expect(report).toContain("Judge models: test-model");
  expect(report).toContain("## Would ask the owner (1)");
  expect(report).toContain(B);
  expect(report).toContain("Do you renew the contract?");
});

test("the report stops on a judge run it cannot count, never counts it as no tool", async () => {
  const h = harness({
    answers: { [A]: [() => ({ text: fenced(CLOSE) })], [B]: [() => ({ text: fenced(CLOSE) })] },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  const dir = join(state, "judgements");
  writeFileSync(join(dir, readdirSync(dir)[0] as string), JSON.stringify({ item: A, round: 1 }));
  await expect(main(["report", "--state", state], h.deps)).rejects.toThrow(
    "holds no tools, offered tools, advisor, cost and models"
  );
});

test("the report does not count an obsolete verdict while its changed record is in progress", async () => {
  const h = harness({
    owner: [openItem(A, "2026-11-01")],
    waiting: [],
    answers: { [A]: [() => ({ text: fenced(ASK) })] },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  const latest = entries().at(-1) as GraphEntry;
  writeFileSync(
    join(state, "entries.jsonl"),
    `${readFileSync(join(state, "entries.jsonl"), "utf8")}${JSON.stringify({
      ...latest,
      id: "changed",
      at: "2026-12-10T12:01:00.000Z",
      revision: "f".repeat(64),
      state: "in_progress",
      verdict: null,
      act: null,
    })}\n`
  );
  h.output.length = 0;
  await main(["report", "--state", state], h.deps);
  expect(h.output.join("\n")).toContain("0 items judged:");
  expect(h.output.join("\n")).toContain("in progress 1");
  expect(h.output.join("\n")).toContain("## Would ask the owner (0)");
});

test("a report with a forbidden judge tool does not claim that no judge wrote", async () => {
  const h = harness({
    owner: [openItem(A, "2026-11-01")],
    waiting: [],
    answers: { [A]: [() => ({ text: fenced(CLOSE), tools: ["write"] })] },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  h.output.length = 0;
  await main(["report", "--state", state], h.deps);
  expect(h.output.join("\n")).toContain("Writes: UNKNOWN");
  expect(h.output.join("\n")).not.toContain("Writes: only the day's record document");
});

test("the report says the cost is a floor when a model call carried no price", async () => {
  const h = harness({
    owner: [openItem(A, "2026-11-01")],
    waiting: [],
    answers: { [A]: [() => ({ text: fenced(CLOSE), unpriced: 1 })] },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  h.output.length = 0;
  await main(["report", "--state", state], h.deps);
  expect(h.output.join("\n")).toContain("1 model calls carried no price, so the cost is a floor");
});

const COST_CONFIG = { ...CONFIG, graph: { ...CONFIG.graph, metrics_project: "acme-metrics" } };

/** A metric reader that answers `points` and records each project and window it is asked. */
function costPoints(
  points: { end: string; mean: number; count: number }[],
  asked: string[]
): MetricsGet {
  return async (project, _filter, start, end) => {
    asked.push(`${project} ${start} ${end}`);
    return { points: points.map((p) => ({ ...p, start: p.end })) };
  };
}

function wakeRecord(at: string, paths: string[]): string {
  const wake = {
    at,
    source: "graph_items",
    ok: true,
    owner: [],
    waiting_on: paths,
    items: paths.length,
    listed: [],
    running: 0,
    waiting: 0,
  };
  return `${JSON.stringify(wake)}\n`;
}

function lineAfterJudgeCost(output: string[]): string | undefined {
  return output[output.findIndex((line) => line.startsWith("Judge cost:")) + 1];
}

test("the report's cost line is off when graph.metrics_project is not set, beside the judge cost", async () => {
  const h = harness();
  expect(await main(["report", "--state", state, "--config", "c.yaml"], h.deps)).toBe(0);
  expect(lineAfterJudgeCost(h.output)).toBe(
    "graph_items cost per acted-on item: off (graph.metrics_project not set)"
  );
  expect(h.calls).toEqual([]);
});

test("the report's cost line reads UNKNOWN when the cost metric cannot be read", async () => {
  const h = harness({ config: COST_CONFIG });
  const asked: string[] = [];
  h.deps.metrics = async (project, _filter, start, end) => {
    asked.push(`${project} ${start} ${end}`);
    throw new Unreadable(
      "Cloud Monitoring answered 404 NOT_FOUND for projects/acme-metrics/timeSeries: Cannot find the metric."
    );
  };
  writeFileSync(join(state, "wakes.jsonl"), wakeRecord("2026-12-08T23:00:00.000Z", [A]));
  expect(await main(["report", "--state", state, "--config", "c.yaml"], h.deps)).toBe(0);
  expect(lineAfterJudgeCost(h.output)).toBe(
    "graph_items cost per acted-on item: UNKNOWN (the ctx-agent-cost-usd series of acme-metrics cannot be read: Cloud Monitoring answered 404 NOT_FOUND for projects/acme-metrics/timeSeries: Cannot find the metric.)"
  );
  // The day before the report's own clock, and no record history read for a cost not known.
  expect(asked).toEqual(["acme-metrics 2026-12-09T00:00:00.000Z 2026-12-10T00:00:00.000Z"]);
  expect(h.calls).toEqual([]);
});

test("the report's cost line reads UNKNOWN when no wake read the graph before the day began", async () => {
  const h = harness({ config: COST_CONFIG });
  h.deps.metrics = costPoints([{ end: "2026-12-09T06:00:00Z", mean: 2, count: 3 }], []);
  writeFileSync(join(state, "wakes.jsonl"), wakeRecord("2026-12-09T12:00:00.000Z", [A]));
  expect(await main(["report", "--state", state, "--config", "c.yaml"], h.deps)).toBe(0);
  expect(lineAfterJudgeCost(h.output)).toBe(
    "graph_items cost per acted-on item: UNKNOWN (the items acted on 2026-12-09 cannot be read: no readable wake at or before 2026-12-09T00:00:00Z, so the records open that day are not known)"
  );
});

test("the report's cost line divides the day's cost by the records whose history shows an outcome that day", async () => {
  const h = harness({ config: COST_CONFIG });
  const asked: string[] = [];
  h.deps.metrics = costPoints(
    [
      { end: "2026-12-09T06:00:00Z", mean: 2, count: 2 },
      { end: "2026-12-09T18:00:00Z", mean: 1, count: 2 },
    ],
    asked
  );
  const C = "questions/c.md";
  const closed = (path: string) =>
    recordText(path)
      .replace("status: open", "status: answered")
      .replace(
        "    tier: 1\n",
        '    tier: 1\n  - quote: "Done."\n    source: slack:C1/2\n    tier: 1\n'
      );
  // Each record opened on 2026-12-01; A and B closed on the day, citing another person's message,
  // and C changed only before it.
  const commits: Record<string, { sha: string; at: string; text: string }[]> = {
    [A]: [
      { sha: "a1", at: "2026-12-01T00:00:00Z", text: recordText(A) },
      { sha: "a2", at: "2026-12-09T10:00:00Z", text: closed(A) },
    ],
    [B]: [
      { sha: "b1", at: "2026-12-01T00:00:00Z", text: recordText(B) },
      { sha: "b2", at: "2026-12-09T15:00:00Z", text: closed(B) },
    ],
    [C]: [
      { sha: "c1", at: "2026-12-01T00:00:00Z", text: recordText(C) },
      { sha: "c2", at: "2026-12-08T09:00:00Z", text: closed(C) },
    ],
  };
  h.deps.gh = async (route) => {
    h.calls.push(`gh ${route}`);
    const [base, query] = route.split("?") as [string, string];
    const q = new URLSearchParams(query);
    if (base === "repos/acme/graph/commits") {
      const since = Date.parse(q.get("since") as string);
      const until = Date.parse(q.get("until") as string);
      const body = (commits[q.get("path") as string] ?? [])
        .filter((c) => Date.parse(c.at) >= since && Date.parse(c.at) <= until)
        .reverse()
        .map((c) => ({ sha: c.sha, commit: { committer: { date: c.at }, message: "ingest" } }));
      return { status: 200, body };
    }
    const version = Object.values(commits)
      .flat()
      .find((c) => base.endsWith(".md") && q.get("ref") === c.sha);
    return version === undefined
      ? { status: 404, body: {} }
      : {
          status: 200,
          body: { content: Buffer.from(version.text).toString("base64"), encoding: "base64" },
        };
  };
  writeFileSync(join(state, "wakes.jsonl"), wakeRecord("2026-12-08T23:00:00.000Z", [A, B, C]));
  expect(
    await main(["report", "--state", state, "--config", "c.yaml", "--day", "2026-12-09"], h.deps)
  ).toBe(0);
  expect(lineAfterJudgeCost(h.output)).toBe(
    "graph_items cost per acted-on item: $3.00 (6.00 over 2 items, 2026-12-09)"
  );
  expect(asked).toEqual(["acme-metrics 2026-12-09T00:00:00.000Z 2026-12-10T00:00:00.000Z"]);
  // C had no version since the day began, so its whole history was never read.
  expect(h.calls.filter((c) => c.includes("ref=c"))).toEqual([]);

  // Control: the day before has its own cost and its own closed record, so another figure.
  h.output.length = 0;
  h.deps.metrics = costPoints([{ end: "2026-12-08T06:00:00Z", mean: 5, count: 1 }], []);
  writeFileSync(join(state, "wakes.jsonl"), wakeRecord("2026-12-07T23:00:00.000Z", [A, B, C]));
  await main(["report", "--state", state, "--config", "c.yaml", "--day", "2026-12-08"], h.deps);
  expect(lineAfterJudgeCost(h.output)).toBe(
    "graph_items cost per acted-on item: $5.00 (5.00 over 1 items, 2026-12-08)"
  );
});

test("a report day that is not a date is refused", async () => {
  const h = harness();
  expect(await main(["report", "--state", state, "--day", "2026-13-40"], h.deps)).toBe(2);
  expect(h.output.join("\n")).toContain("usage:");
});
