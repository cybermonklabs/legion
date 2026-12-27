import { type Dirent, readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import type { Json } from "./host-records-runtime";

export type HistoryBase = {
  thread_id: string;
  end_ordinal_exclusive: number;
  end_byte_offset: number;
};
export type RolloutRow = { row: Json; start: number; end: number };
export type Rollout = {
  path: string;
  /** The thread that the file's own first row names. */
  thread: string;
  /** The id by which a later file's `history_base` names this file. */
  rolloutId: string;
  order: string;
  size: number;
  meta: Json;
  base?: HistoryBase;
  rows: RolloutRow[];
};
export type ShownRow = RolloutRow & { rollout: Rollout; route: "user" | "hook"; text: string };

const NAME =
  /^rollout-(\d{4}-\d\d-\d\dT\d\d-\d\d-\d\d)-([0-9a-f-]{36})(?:_([0-9a-f-]{36}))?\.jsonl$/;

/** Reads the complete rows of one rollout file with the byte range of each. */
export function readRows(path: string, from = 0): RolloutRow[] {
  const bytes = readFileSync(path);
  const rows: RolloutRow[] = [];
  for (
    let start = from, end = bytes.indexOf(10, start);
    end >= 0;
    start = end + 1, end = bytes.indexOf(10, start)
  ) {
    const line = bytes.subarray(start, end).toString("utf8");
    if (line.trim() !== "") rows.push({ row: JSON.parse(line), start, end: end + 1 });
  }
  return rows;
}

/** Every rollout of a Codex home, or of one thread of it, oldest first. */
export function readRollouts(codexHome: string, thread?: string): Rollout[] {
  const found: Rollout[] = [];
  const visit = (directory: string): void => {
    let entries: Dirent[];
    try {
      entries = readdirSync(directory, { withFileTypes: true });
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code === "ENOENT") return;
      throw error;
    }
    for (const entry of entries) {
      const path = join(directory, entry.name);
      if (entry.isDirectory()) {
        visit(path);
        continue;
      }
      const name = NAME.exec(entry.name);
      if (!name || (thread !== undefined && name[2] !== thread)) continue;
      const rows = readRows(path);
      const meta = rows[0]?.row;
      if (meta?.type !== "session_meta") continue;
      found.push({
        path,
        rows,
        meta: meta.payload,
        thread: meta.payload.id,
        rolloutId: name[3] ?? name[2]!,
        order: `${name[1]}_${name[3] ?? ""}`,
        size: rows.at(-1)!.end,
        ...(meta.payload.history_base ? { base: meta.payload.history_base as HistoryBase } : {}),
      });
    }
  };
  for (const directory of ["sessions", "archived_sessions"]) visit(join(codexHome, directory));
  return found.sort((left, right) =>
    left.order < right.order ? -1 : left.order > right.order ? 1 : 0
  );
}

const REFERENCE_LIST =
  "[Dispatch: what people wrote to this session in the last 72 hours, newest first, word for word. Reference, not a new request.]";

function shown(rollout: Rollout, each: RolloutRow): ShownRow | undefined {
  const { payload, type } = each.row;
  if (type !== "response_item" || payload?.type !== "message") return undefined;
  const kinds: unknown = payload.internal_chat_message_metadata_passthrough?.content_item_kinds;
  if (!Array.isArray(kinds)) return undefined;
  const route =
    payload.role === "user" && kinds.includes("user.text")
      ? "user"
      : payload.role === "developer" && kinds.includes("hooks.additional_context")
        ? "hook"
        : undefined;
  if (route === undefined) return undefined;
  const parts: string[] = (payload.content ?? []).map((part: Json) => part.text ?? "");
  return {
    ...each,
    rollout,
    route,
    text: parts.filter((part) => route === "user" || !part.startsWith(REFERENCE_LIST)).join("\n"),
  };
}

/** The rows by which the model was shown `words`: a user message, or a hook's own context. */
export function shownRows(rollouts: readonly Rollout[], words: string): ShownRow[] {
  return rollouts.flatMap((rollout) =>
    rollout.rows.flatMap((each) => {
      const row = shown(rollout, each);
      return row?.text.includes(words) ? [row] : [];
    })
  );
}

/** The companion rows that name the client id under which Codex got a user message. */
export function companionRows(
  rollouts: readonly Rollout[],
  words: string
): (RolloutRow & { rollout: Rollout; clientId?: string })[] {
  return rollouts.flatMap((rollout) =>
    rollout.rows.flatMap((each) => {
      const item = each.row.payload?.item;
      if (each.row.payload?.type !== "item_completed" || item?.type !== "UserMessage") return [];
      return (item.content ?? []).some((part: Json) => part.text?.includes(words))
        ? [{ ...each, rollout, clientId: item.client_id }]
        : [];
    })
  );
}

/** The user messages of the conversation as it stands, read along `history_base` from the newest file. */
export function conversation(all: readonly Rollout[], thread: string): ShownRow[] {
  const parts: ShownRow[][] = [];
  let file = all.filter((rollout) => rollout.thread === thread).at(-1);
  let end = Number.POSITIVE_INFINITY;
  while (file) {
    const current: Rollout = file;
    parts.unshift(
      current.rows
        .filter((each) => each.end <= end)
        .flatMap((each) => {
          const row = shown(current, each);
          return row?.route === "user" ? [row] : [];
        })
    );
    const { base } = current;
    if (base === undefined) break;
    end = base.end_byte_offset;
    file = all.find((rollout) => rollout.rolloutId === base.thread_id);
    if (!file)
      throw new Error(
        `No rollout file has the id ${base.thread_id} that ${current.path} continues`
      );
  }
  return parts.flat();
}

/** True where the thread's last turn has ended. */
export function turnEnded(rollouts: readonly Rollout[], thread: string): boolean {
  const newest = rollouts.filter((rollout) => rollout.thread === thread).at(-1);
  const last = newest?.rows.findLast(
    ({ row }) =>
      row.type === "event_msg" &&
      ["task_started", "task_complete", "turn_aborted"].includes(row.payload?.type)
  );
  return newest !== undefined && last?.row.payload.type !== "task_started";
}

/** The time in a version-7 id, with or without Codex's `msg_` prefix. */
export function v7Time(id: string | undefined): number | undefined {
  const bare = id?.replace(/^msg_/, "");
  if (bare === undefined || !/^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-/i.test(bare)) return undefined;
  return Number.parseInt(`${bare.slice(0, 8)}${bare.slice(9, 13)}`, 16);
}
