import type { GraphConfig } from "../../../skills/owner-proxy/scripts/lib/graph-config.ts";
import { type GraphEntry, latestEntries, type Role } from "./entry.ts";
import type { GraphOpenItem } from "./source.ts";

export interface AskState {
  id: string;
  open: boolean;
  state: string;
  selected: string[];
  text: string | null;
}

export interface GraphWorkItem {
  kind: "graph_items";
  entry_id: string;
  item: string;
  reason: "new" | "changed" | "resume" | "answered";
  revision: string;
  roles: Role[];
  mode: "shadow" | "decide";
  title: string;
  opened: string | null;
  previous: GraphEntry | null;
  answer: AskState | null;
}

const GRAPH_MAX_RUNNING = 2;
export const GRAPH_JUDGE_LIMIT_MS = 20 * 60 * 1000;
const GRAPH_RETRY_STREAK = 3;
const GRAPH_RETRY_BACKOFF_MS = 6 * 60 * 60 * 1000;

const ORDER: Record<GraphWorkItem["reason"], number> = {
  resume: 0,
  answered: 1,
  changed: 2,
  new: 3,
};

function byOpened(a: string | null, b: string | null): number {
  if (a === b) return 0;
  if (a === null) return 1;
  if (b === null) return -1;
  return a < b ? -1 : 1;
}

export function listGraphWork(input: {
  config: GraphConfig;
  items: readonly GraphOpenItem[];
  entries: readonly GraphEntry[];
  asks: ReadonlyMap<string, AskState>;
  now: Date;
  newId: () => string;
}): { work: GraphWorkItem[]; running: number; waiting: number } {
  const { config, now } = input;
  if (config.mode === "off") return { work: [], running: 0, waiting: 0 };
  const mode = config.mode;
  const latest = latestEntries(input.entries);
  const pastLimit = (entry: GraphEntry) =>
    now.getTime() - Date.parse(entry.at) >= GRAPH_JUDGE_LIMIT_MS;

  let running = 0;
  for (const entry of latest.values()) {
    if (entry.state === "in_progress" && !pastLimit(entry)) running += 1;
  }
  const retries = new Map<string, number>();
  for (const entry of input.entries) {
    if (entry.state === "retry") retries.set(entry.id, (retries.get(entry.id) ?? 0) + 1);
  }
  const streaked = (entry: GraphEntry | null) =>
    entry !== null && (retries.get(entry.id) ?? 0) >= GRAPH_RETRY_STREAK;
  const rank = (c: { reason: GraphWorkItem["reason"]; entry: GraphEntry | null }) =>
    c.reason === "resume" && streaked(c.entry) ? ORDER.new + 1 : ORDER[c.reason];
  const heldBack = (entry: GraphEntry, item: GraphOpenItem) =>
    streaked(entry) &&
    item.sha256 === entry.revision &&
    now.getTime() - Date.parse(entry.at) < GRAPH_RETRY_BACKOFF_MS;

  const candidates: {
    item: GraphOpenItem;
    reason: GraphWorkItem["reason"];
    entry: GraphEntry | null;
    answer: AskState | null;
  }[] = [];
  for (const item of input.items) {
    const entry = latest.get(item.path) ?? null;
    if (entry === null) {
      candidates.push({ item, reason: "new", entry, answer: null });
      continue;
    }
    switch (entry.state) {
      case "in_progress":
        if (pastLimit(entry)) candidates.push({ item, reason: "resume", entry, answer: null });
        break;
      case "retry":
        if (!heldBack(entry, item))
          candidates.push({ item, reason: "resume", entry, answer: null });
        break;
      case "final":
      case "reversed": {
        if (item.sha256 !== (entry.sha_after ?? entry.revision)) {
          candidates.push({ item, reason: "changed", entry, answer: null });
          break;
        }
        const askId = entry.act?.type === "ask" ? entry.act.ask_id : null;
        const answer = askId === null ? undefined : input.asks.get(askId);
        if (answer !== undefined && !answer.open) {
          candidates.push({ item, reason: "answered", entry, answer });
        }
        break;
      }
    }
  }

  candidates.sort(
    (a, b) =>
      rank(a) - rank(b) ||
      byOpened(a.item.opened, b.item.opened) ||
      (a.item.path < b.item.path ? -1 : a.item.path > b.item.path ? 1 : 0)
  );

  const room = Math.max(0, GRAPH_MAX_RUNNING - running);
  const work = candidates.slice(0, room).map(
    ({ item, reason, entry, answer }): GraphWorkItem => ({
      kind: "graph_items",
      entry_id: reason === "resume" && entry !== null ? entry.id : input.newId(),
      item: item.path,
      reason,
      revision: item.sha256,
      roles: item.roles,
      mode,
      title: item.title,
      opened: item.opened,
      previous: entry,
      answer,
    })
  );
  return { work, running, waiting: candidates.length - work.length };
}
