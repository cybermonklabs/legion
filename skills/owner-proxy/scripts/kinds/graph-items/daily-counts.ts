import type { GraphConfig } from "../../lib/graph-config.ts";
import { isDispatchAct } from "./act.ts";
import { type GraphEntry, type GraphVerdict, latestEntries } from "./entry.ts";
import { lastReadable, type WakeRecord } from "./wakes.ts";

const VERDICTS: readonly GraphVerdict[] = ["close", "link", "hand_on", "ask"];
const MODES: readonly GraphEntry["mode"][] = ["shadow", "decide"];
const HAS_VERDICT: readonly GraphEntry["state"][] = ["final", "reversed", "unknown"];

export function statusLine(config: GraphConfig): string {
  if (!config.declared) return "graph_items: off (not in config)";
  return `graph_items: ${config.mode}`;
}

function onDay(at: string, day: string): boolean {
  return at.slice(0, 10) === day;
}

function byAct(entries: readonly GraphEntry[]): string {
  return VERDICTS.map((v) => `${v} ${entries.filter((e) => e.verdict === v).length}`).join(", ");
}

export function modesOfDay(
  config: GraphConfig,
  entries: readonly GraphEntry[],
  day: string
): GraphEntry["mode"][] {
  return MODES.filter(
    (m) => m === config.mode || entries.some((e) => e.mode === m && onDay(e.at, day))
  );
}

export function modeLines(
  config: GraphConfig,
  entries: readonly GraphEntry[],
  day: string
): string[] {
  const ofDay = entries.filter((e) => onDay(e.at, day));
  return modesOfDay(config, entries, day).flatMap((mode) => {
    const byId = new Map(
      ofDay.filter((e) => e.mode === mode && e.state === "final").map((e) => [e.id, e])
    );
    const finals = [...byId.values()];
    const asks = finals.flatMap((e) => (e.act?.type === "ask" ? [e.act] : []));
    const reversed = ofDay.filter((e) => e.mode === mode && e.state === "reversed");
    const head = `graph_items ${mode}`;
    return [
      `${head} verdicts by act, ${day}: ${byAct(finals)}`,
      `${head} writes by act, ${day}: ${byAct(finals.filter((e) => e.sha_after !== null))}`,
      `${head} reversals, ${day}: ${reversed.length}`,
      `${head} asks, ${day}: made ${asks.filter((a) => !a.reused).length}, reused ${asks.filter((a) => a.reused).length}`,
    ];
  });
}

export function wakesLine(wakes: readonly WakeRecord[], day: string): string {
  const ofDay = wakes.filter((w) => onDay(w.at, day));
  const unreadable = ofDay.flatMap((w) => (w.ok ? [] : [w.reason]));
  const latest = unreadable.length === 0 ? "" : `; latest: ${unreadable.at(-1)}`;
  return `graph_items unreadable wakes, ${day}: ${unreadable.length} of ${ofDay.length}${latest}`;
}

export interface UnknownWrite {
  item: string;
  entry: string;
  at: string;
}

export function unknownWrites(entries: readonly GraphEntry[]): UnknownWrite[] {
  return [...latestEntries(entries).values()]
    .filter((e) => e.state === "unknown" || (e.state === "in_progress" && e.sha_expected !== null))
    .map((e) => ({ item: e.item, entry: e.id, at: e.at }))
    .sort((a, b) => (a.at < b.at ? -1 : a.at > b.at ? 1 : 0));
}

export function unknownWritesLine(entries: readonly GraphEntry[]): string | null {
  const unknown = unknownWrites(entries);
  if (unknown.length === 0) return null;
  const named = unknown.map((u) => `${u.item} (entry ${u.entry})`).join(", ");
  return `graph_items unknown writes: ${unknown.length}: ${named}; settle each with bun <skill>/scripts/graph.ts settle-unknown --entry <id>`;
}

export interface VerdictAgeAlert {
  item: string;
  entry: string;
  since: string;
}

export function verdictAgeAlerts(
  config: GraphConfig,
  entries: readonly GraphEntry[],
  wakes: readonly WakeRecord[],
  now: Date
): VerdictAgeAlert[] {
  if (config.mode === "off") return [];
  const last = lastReadable(wakes);
  const listed = last === undefined ? null : new Set([...last.owner, ...last.waiting_on]);
  const alerts: VerdictAgeAlert[] = [];
  for (const latest of latestEntries(entries).values()) {
    if (HAS_VERDICT.includes(latest.state)) continue;
    if (listed !== null && !isDispatchAct(latest.act) && !listed.has(latest.item)) continue;
    const since = entries
      .filter((e) => e.id === latest.id)
      .map((e) => e.at)
      .sort()[0] as string;
    if (now.getTime() - Date.parse(since) >= config.verdictDueMs) {
      alerts.push({ item: latest.item, entry: latest.id, since });
    }
  }
  return alerts;
}

export function inDayRecord(entry: GraphEntry): boolean {
  return entry.state !== "in_progress" || entry.act !== null;
}
