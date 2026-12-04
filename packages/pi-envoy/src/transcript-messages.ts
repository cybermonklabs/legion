import type { SessionContext } from "@legion/pi-shared/pi-types";

type HistorySessionManager = SessionContext["sessionManager"] & {
  readonly getLeafId?: () => string | null;
  readonly getEntry?: (id: string) => unknown;
};

function entryField(entry: unknown, field: string): unknown {
  return typeof entry === "object" && entry !== null ? Reflect.get(entry, field) : undefined;
}

export const AGENT_STREAM_BRANCH_ENTRY = "envoy-stream-branch";

/** A `/clear` cuts the current branch even when a later compaction points farther back. */
export function transcriptHistoryStart(branch: readonly unknown[]): number {
  return branch.findLastIndex((entry) => entryField(entry, "type") === "reset_boundary") + 1;
}

export function transcriptResetId(branch: readonly unknown[], start: number): string | undefined {
  const id = entryField(branch[start - 1], "id");
  return typeof id === "string" ? `reset:${id}` : undefined;
}

/** Read only extension metadata after the latest reset; a marker before it is abandoned. */
export function transcriptBranchId(branch: readonly unknown[], start: number): string | undefined {
  for (let index = branch.length - 1; index >= start; index -= 1) {
    const entry = branch[index];
    if (
      entryField(entry, "type") !== "custom" ||
      entryField(entry, "customType") !== AGENT_STREAM_BRANCH_ENTRY
    ) {
      continue;
    }
    const id = entryField(entryField(entry, "data"), "id");
    if (typeof id === "string") return `branch:${id}`;
  }
  return undefined;
}

/** Identify a compaction's hidden records without reading cold message bodies. */
export function transcriptMayHaveHistory(
  branch: readonly unknown[],
  start: number,
  end: number
): boolean {
  for (let index = start; index < end; index += 1) {
    const type = entryField(branch[index], "type");
    if (type === "message" || type === "custom_message") return true;
  }
  return false;
}

export function transcriptLeaf(manager: HistorySessionManager): string | null | undefined {
  return manager.getEntry === undefined ? undefined : manager.getLeafId?.();
}

/** Inspect only entries appended since the last observation. `/clear` emits no session event;
 *  tree navigation can move the leaf before its session event reaches the extension. */
export function transcriptContinues(
  manager: HistorySessionManager,
  previous: string | null,
  leaf: string | null
): boolean {
  for (let id = leaf; id !== previous; ) {
    if (id === null) return false;
    const entry = manager.getEntry?.(id);
    if (entryField(entry, "type") === "reset_boundary") return false;
    const parent = entryField(entry, "parentId");
    if (typeof parent !== "string" && parent !== null) return false;
    id = parent;
  }
  return true;
}

/**
 * A session branch's own messages, oldest first. A restore starts at the live context's cut;
 * a history page can walk behind compaction, but never behind the latest `/clear`.
 *
 * A `message` entry holds that message itself, the host's own object, which `restore` copies for
 * each message it keeps. A `custom_message` entry is how the host writes a custom message, an
 * Envoy card among them, and is read back as the host's own `customMessageEntryMessage` rebuilds
 * it (`packages/tui/src/chat/transcript-entry.ts` at the pinned tag): `role: "custom"`, its type,
 * content, display, details and tag, stamped with the entry's time, which the host writes from the
 * message's own (`appendCustomMessageEntry`). Its content and details are read from the entry when
 * the stream asks for them, and only then: a card's details for its slot, its content for the
 * slot of a card that names no id, and both when `restore` copies a card it keeps. Any other entry
 * (a compaction, a branch summary, a model change, an extension's record) holds no message
 * `message_end` is handed, and is passed over.
 */
export function* transcriptMessages(branch: readonly unknown[], start = 0): Iterable<unknown> {
  for (let index = start; index < branch.length; index += 1) {
    const entry = branch[index];
    if (typeof entry !== "object" || entry === null || !("type" in entry)) continue;
    if (entry.type === "message") {
      if ("message" in entry) yield entry.message;
      continue;
    }
    if (entry.type !== "custom_message") continue;
    const timestamp =
      "timestamp" in entry && typeof entry.timestamp === "string"
        ? Date.parse(entry.timestamp)
        : Number.NaN;
    if (!Number.isFinite(timestamp)) continue;
    yield {
      customType: "customType" in entry ? entry.customType : undefined,
      display: "display" in entry ? entry.display : undefined,
      role: "custom",
      timestamp,
      ...("tag" in entry && typeof entry.tag === "string" && { tag: entry.tag }),
      get content(): unknown {
        return Reflect.get(entry, "content");
      },
      get details(): unknown {
        return Reflect.get(entry, "details");
      },
    };
  }
}
