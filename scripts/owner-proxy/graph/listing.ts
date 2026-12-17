import type { GraphConfig } from "./config.ts";
import { type GraphEntry, latestEntries, type Role } from "./entry.ts";
import type { AskState, GraphOpenItem } from "./source.ts";

export interface GraphWorkItem {
  kind: "graph_items";
  /** The id every entry of this judgement carries: a fresh one, or the resumed entry's. */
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

/** Graph judges running at once; the other judge slots stay free for kinds with a short goal. */
const GRAPH_MAX_RUNNING = 2;
/** How long one judge may run before its judgement is taken up again. */
export const GRAPH_JUDGE_LIMIT_MS = 20 * 60 * 1000;
/**
 * After this many retries of one judgement, the item is listed again only when its record changed
 * or `GRAPH_RETRY_BACKOFF_MS` has passed since its last entry: a judge that cannot settle an item
 * settles it no sooner by being asked every wake, and each judgement costs a model call and two
 * entries in the day's record.
 */
const GRAPH_RETRY_STREAK = 3;
const GRAPH_RETRY_BACKOFF_MS = 6 * 60 * 60 * 1000;

const ORDER: Record<GraphWorkItem["reason"], number> = {
  resume: 0,
  answered: 1,
  changed: 2,
  new: 3,
};

/** Oldest first; an item with no opening date after every dated one. */
function byOpened(a: string | null, b: string | null): number {
  if (a === b) return 0;
  if (a === null) return 1;
  if (b === null) return -1;
  return a < b ? -1 : 1;
}

/**
 * The graph items this wake starts judging. An item is listed when it has no entry, when its
 * record changed since its last verdict (the proxy's own write is not a change), when the ask its
 * last verdict made was answered, or when its judgement stopped (a retry, or a judge past its
 * limit). An unknown write is never listed: the item waits until a later entry settles it.
 */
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
  const retried = (entry: GraphEntry | null) => (entry === null ? 0 : (retries.get(entry.id) ?? 0));
  const rank = (c: { reason: GraphWorkItem["reason"]; entry: GraphEntry | null }) =>
    c.reason === "resume" && retried(c.entry) >= GRAPH_RETRY_STREAK
      ? ORDER.new + 1
      : ORDER[c.reason];
  /** A judgement that keeps retrying waits for a changed record or the back-off. */
  const heldBack = (entry: GraphEntry, item: GraphOpenItem) =>
    retried(entry) >= GRAPH_RETRY_STREAK &&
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
