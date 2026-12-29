import { expect, test } from "bun:test";
import {
  agreementLine,
  recordOutcomes,
} from "../../../skills/owner-proxy/scripts/kinds/graph-items/daily-agreement.ts";
import { DAY_MS } from "../../../skills/owner-proxy/scripts/kinds/graph-items/day.ts";
import type { GraphEntry } from "../../../skills/owner-proxy/scripts/kinds/graph-items/entry.ts";
import type {
  Outcome,
  RecordOutcomes,
} from "../../../skills/owner-proxy/scripts/kinds/graph-items/outcome.ts";
import { Unreadable } from "../../../skills/owner-proxy/scripts/lib/commands.ts";
import { A, B, CLOSE, config, entry, graphCtx, LINK, NOW } from "./fixtures/graph-kind.ts";
import { C, recordHistory } from "./fixtures/record-history.ts";

const D = "questions/d.md";
const LATE = "questions/late.md";
const ago = (days: number) => new Date(NOW.getTime() - days * DAY_MS).toISOString();

const HAND_ON = {
  verdict: "hand_on",
  act: {
    type: "hand_on",
    via: "issue",
    url: "https://dispatch.example/issues/ACME-9",
    to: "legion",
    tracked_by: "",
  },
  evidence: [],
  reason: "r",
} as Partial<GraphEntry>;

function verdict(item: string, days: number, shape: object): GraphEntry {
  const id = `e-${item.replace(/\W/g, "-")}-${days}`;
  return entry({ id, item, at: ago(days), state: "final", ...shape } as Partial<GraphEntry>);
}

function event(path: string, outcome: Outcome, days: number): RecordOutcomes["events"][number] {
  return { path, outcome, from: ago(20), cut: ago(days), at: ago(days), commit: "c", evidence: [] };
}

function stub(read: string[], over: Record<string, RecordOutcomes | Error> = {}) {
  const outcomes: Record<string, RecordOutcomes | Error> = {
    [A]: { events: [event(A, "close", 9)], undated: [] },
    [B]: { events: [event(B, "hand_on", 8)], undated: [] },
    [C]: { events: [], undated: [] },
    [D]: {
      events: [],
      undated: [{ path: D, from: ago(20), at: ago(7.5), commit: "d", evidence: [] }],
    },
    ...over,
  };
  return async (path: string): Promise<RecordOutcomes> => {
    read.push(path);
    const got = outcomes[path] ?? { events: [], undated: [] };
    if (got instanceof Error) throw got;
    return got;
  };
}

const ENTRIES = [
  verdict(A, 10, CLOSE),
  verdict(B, 9, LINK),
  verdict(C, 8, HAND_ON),
  verdict(D, 8, HAND_ON),
  verdict(LATE, 6, CLOSE),
  verdict(LATE, 15, CLOSE),
  entry({ item: LATE, at: ago(10) }),
];

test("the agreement line tallies shadow verdicts of 7 to 14 days ago against each record's outcome", async () => {
  const read: string[] = [];
  expect(await agreementLine(ENTRIES, stub(read), NOW)).toBe(
    "graph_items shadow, outcome within 7 days: 1 of 2 agree (close 1/1, link 0/1, hand_on 0/0, ask 0/0); 1 with no outcome; 1 with an outcome of no date"
  );
  expect(read).toEqual([A, B, C, D]);
});

test("an agreement row that cannot be read makes the whole line unreadable", async () => {
  const read: string[] = [];
  const line = await agreementLine(
    ENTRIES,
    stub(read, { [B]: new Unreadable("git log exited 128") }),
    NOW
  );
  expect(line).toBe("graph_items shadow, outcome within 7 days: unreadable: git log exited 128");
  await expect(agreementLine(ENTRIES, stub([], { [B]: new Error("bug") }), NOW)).rejects.toThrow(
    "bug"
  );
});

test("a record's outcomes come from its GitHub history from the first commit to now, read once", async () => {
  const calls: string[] = [];
  const get = async () => ({ status: 404, body: {} });
  const deps = { ctx: graphCtx({}, calls), get, gh: recordHistory(calls), now: () => NOW };
  const entries = [verdict(A, 7.1, CLOSE), verdict(A, 7.2, CLOSE), verdict(B, 7.5, LINK)];
  expect(await agreementLine(entries, recordOutcomes(config(), deps), NOW)).toBe(
    "graph_items shadow, outcome within 7 days: 2 of 3 agree (close 2/2, link 0/1, hand_on 0/0, ask 0/0); 0 with no outcome"
  );
  const listed = calls
    .filter((c) => c.startsWith("gh repos/acme/graph/commits"))
    .map((c) => new URLSearchParams(c.split("?")[1]))
    .map((q) => `${q.get("path")} ${q.get("since")} ${q.get("until")}`);
  expect(listed).toEqual([
    `${A} 1970-01-01T00:00:00Z 2026-12-10T12:00:00Z`,
    `${B} 1970-01-01T00:00:00Z 2026-12-10T12:00:00Z`,
  ]);
});
