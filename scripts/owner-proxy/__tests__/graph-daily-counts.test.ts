import { expect, test } from "bun:test";
import {
  inDayRecord,
  modeLines,
  statusLine,
  unknownWrites,
  unknownWritesLine,
  verdictAgeAlerts,
  wakesLine,
} from "../../../skills/owner-proxy/scripts/kinds/graph-items/daily-counts.ts";
import type { GraphEntry } from "../../../skills/owner-proxy/scripts/kinds/graph-items/entry.ts";
import { sha256Hex } from "../../../skills/owner-proxy/scripts/kinds/graph-items/frontmatter.ts";
import type { WakeRecord } from "../../../skills/owner-proxy/scripts/kinds/graph-items/wakes.ts";
import { A, B, CLOSE, config, entry, HOUR_MS, NOW } from "./fixtures/graph-kind.ts";

const DAY = "2026-12-10";
const H1 = sha256Hex("after");
const ago = (ms: number) => new Date(NOW.getTime() - ms).toISOString();

function ask(reused: boolean): Partial<GraphEntry> {
  const act: GraphEntry["act"] = {
    type: "ask",
    ask_id: reused ? "a1" : null,
    project: "REC",
    reused,
    tracked_by: null,
    question: "Renew?\n\nOwner proxy graph item: questions/a.md",
    options: [],
    drafts: [],
  };
  return { state: "final", verdict: "ask", act, reason: "r" };
}

test("the status says graph_items is off when the config does not name it", () => {
  expect(statusLine(config({ mode: "off", declared: false }))).toBe(
    "graph_items: off (not in config)"
  );
  expect(statusLine(config({ mode: "off" }))).toBe("graph_items: off");
  expect(statusLine(config())).toBe("graph_items: shadow");
});

test("each mode's lines count the day's verdicts, writes, reversals and asks by act", () => {
  const entries = [
    entry({ id: "e0", state: "retry" }),
    entry({ id: "e1", ...CLOSE, state: "final", at: ago(2 * HOUR_MS) } as Partial<GraphEntry>),
    entry({ id: "e1", ...CLOSE, state: "final" } as Partial<GraphEntry>),
    entry({ id: "e2", item: B, ...ask(false) }),
    entry({ id: "e3", item: B, ...ask(true), mode: "decide", sha_after: H1 }),
    entry({ id: "e4", state: "reversed" }),
    entry({ id: "e5", ...CLOSE, state: "final", at: ago(24 * HOUR_MS) } as Partial<GraphEntry>),
  ];
  expect(modeLines(config(), entries, DAY)).toEqual([
    `graph_items shadow verdicts by act, ${DAY}: close 1, link 0, hand_on 0, ask 1`,
    `graph_items shadow writes by act, ${DAY}: close 0, link 0, hand_on 0, ask 0`,
    `graph_items shadow reversals, ${DAY}: 1`,
    `graph_items shadow asks, ${DAY}: made 1, reused 0`,
    `graph_items decide verdicts by act, ${DAY}: close 0, link 0, hand_on 0, ask 1`,
    `graph_items decide writes by act, ${DAY}: close 0, link 0, hand_on 0, ask 1`,
    `graph_items decide reversals, ${DAY}: 0`,
    `graph_items decide asks, ${DAY}: made 0, reused 1`,
  ]);
  expect(modeLines(config(), [], DAY)[0]).toBe(
    `graph_items shadow verdicts by act, ${DAY}: close 0, link 0, hand_on 0, ask 0`
  );
});

test("the wakes line counts the day's unreadable wakes and names the latest reason", () => {
  const unread = (at: string, reason: string): WakeRecord => ({
    at,
    source: "graph_items",
    ok: false,
    reason,
    dispatch_actor: null,
  });
  const read: WakeRecord = {
    at: ago(2 * HOUR_MS),
    source: "graph_items",
    ok: true,
    owner: [],
    waiting_on: [],
    items: 0,
    listed: [],
    running: 0,
    waiting: 0,
    dispatch_actor: null,
  };
  const wakes = [
    unread(ago(30 * HOUR_MS), "old"),
    read,
    unread(ago(HOUR_MS), "ctx open --owner exited 1"),
  ];
  expect(wakesLine(wakes, DAY)).toBe(
    `graph_items unreadable wakes, ${DAY}: 1 of 2; latest: ctx open --owner exited 1`
  );
});

test("an unknown write is named every day until an entry of its item settles it", () => {
  const unknown = entry({ id: "e1", state: "unknown", sha_expected: H1, at: ago(30 * HOUR_MS) });
  expect(unknownWritesLine([unknown])).toBe(
    "graph_items unknown writes: 1: questions/a.md (entry e1); settle each with bun <skill>/scripts/graph.ts settle-unknown --entry <id>"
  );
  expect(unknownWrites([unknown])).toEqual([{ item: A, entry: "e1", at: unknown.at }]);
  const settled = entry({
    id: "e1",
    ...CLOSE,
    state: "final",
    sha_after: H1,
    at: ago(HOUR_MS),
  } as Partial<GraphEntry>);
  expect(unknownWritesLine([unknown, settled])).toBeNull();
  expect(unknownWrites([unknown, settled])).toEqual([]);
});

test("a graph item without a verdict raises the age alert at due.graph_item, not at 30 minutes", () => {
  const first = (at: string) => entry({ id: "e1", item: B, at });
  expect(verdictAgeAlerts(config(), [first(ago(31 * 60_000))], [], NOW)).toEqual([]);
  expect(verdictAgeAlerts(config(), [first(ago(25 * HOUR_MS))], [], NOW)).toEqual([
    { item: B, entry: "e1", since: ago(25 * HOUR_MS) },
  ]);
  const retried = [
    first(ago(25 * HOUR_MS)),
    entry({ id: "e1", item: B, state: "retry", at: ago(HOUR_MS) }),
  ];
  expect(verdictAgeAlerts(config(), retried, [], NOW)).toHaveLength(1);
  const judged = [
    ...retried,
    entry({ id: "e1", item: B, ...CLOSE, state: "final", at: ago(60_000) } as Partial<GraphEntry>),
  ];
  expect(verdictAgeAlerts(config(), judged, [], NOW)).toEqual([]);
  expect(verdictAgeAlerts(config({ mode: "off" }), [first(ago(25 * HOUR_MS))], [], NOW)).toEqual(
    []
  );
});

test("the age alert clears once the latest readable wake no longer lists the item", () => {
  const retried = [entry({ id: "e1", item: B, state: "retry", at: ago(25 * HOUR_MS) })];
  const listed = (waiting: string[], at: string): WakeRecord => ({
    at,
    source: "graph_items",
    ok: true,
    owner: [],
    waiting_on: waiting,
    items: waiting.length,
    listed: [],
    running: 0,
    waiting: 0,
    dispatch_actor: null,
  });
  const gone: WakeRecord = {
    at: ago(60_000),
    source: "graph_items",
    ok: false,
    reason: "x",
    dispatch_actor: null,
  };
  expect(verdictAgeAlerts(config(), retried, [listed([B], ago(2 * HOUR_MS))], NOW)).toHaveLength(1);
  expect(
    verdictAgeAlerts(
      config(),
      retried,
      [listed([B], ago(2 * HOUR_MS)), listed([A], ago(HOUR_MS)), gone],
      NOW
    )
  ).toEqual([]);
});

test("an entry that holds an act Dispatch already took keeps its alert when the item leaves", () => {
  const act = {
    type: "hand_on",
    via: "issue",
    url: "https://dispatch.example/issues/ACME-9",
    to: "legion",
    tracked_by: "https://dispatch.example/issues/ACME-9",
  } as const;
  const held = [
    entry({
      id: "e1",
      item: B,
      state: "in_progress",
      verdict: "hand_on",
      act,
      at: ago(25 * HOUR_MS),
    }),
  ];
  const wake: WakeRecord = {
    at: ago(HOUR_MS),
    source: "graph_items",
    ok: true,
    owner: [],
    waiting_on: [A],
    items: 1,
    listed: [],
    running: 0,
    waiting: 0,
    dispatch_actor: null,
  };
  expect(verdictAgeAlerts(config(), held, [wake], NOW)).toHaveLength(1);
  expect(
    verdictAgeAlerts(config(), [entry({ id: "e2", item: B, at: ago(25 * HOUR_MS) })], [wake], NOW)
  ).toEqual([]);
});

test("an entry whose act asked Dispatch for nothing loses its alert when its item leaves", () => {
  const closed = [
    entry({
      id: "e3",
      item: B,
      state: "retry",
      ...CLOSE,
      at: ago(25 * HOUR_MS),
    } as Partial<GraphEntry>),
  ];
  const wake: WakeRecord = {
    at: ago(HOUR_MS),
    source: "graph_items",
    ok: true,
    owner: [],
    waiting_on: [A],
    items: 1,
    listed: [],
    running: 0,
    waiting: 0,
    dispatch_actor: null,
  };
  expect(verdictAgeAlerts(config(), closed, [wake], NOW)).toEqual([]);
});

test("an in_progress entry stays out of the day's record unless it carries an act", () => {
  expect(inDayRecord(entry())).toBe(false);
  const act = {
    type: "hand_on",
    via: "issue",
    url: "https://dispatch.example/issues/ACME-9",
    to: "legion",
    tracked_by: "",
  } as const;
  expect(inDayRecord(entry({ verdict: "hand_on", act }))).toBe(true);
  expect(inDayRecord(entry({ state: "retry" }))).toBe(true);
  expect(inDayRecord(entry({ ...CLOSE, state: "final" } as Partial<GraphEntry>))).toBe(true);
});
