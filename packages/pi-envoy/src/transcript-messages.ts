import { liveContext, transcriptPictures } from "@legion/pi-shared/delivery-pictures";
import type { HistoryFence, HostEntry, SessionReducer } from "@legion/pi-shared/pi-types";

/**
 * The messages of a session's live context (`liveContext` in
 * `@legion/pi-shared/delivery-pictures`: the branch from its latest compaction's kept entry, or
 * after a later `/clear`), oldest first, each as Oh My Pi handed it to the extensions'
 * `message_end` when the session ran it: what the agent stream keeps of a session a process takes
 * up (`AgentStreamPublisher.restore`). The rule that no body before that cut is read rests on the
 * caller passing the live context alone: on a whole branch, `restore` would read every message's
 * slot, and each card's details.
 *
 * A `message` entry holds that message itself, the host's own object, which `restore` copies for
 * each message it keeps. A `custom_message` entry is how the host writes a custom message, an
 * Envoy card among them, and is read back as the host's own `customMessageEntryMessage` rebuilds
 * it (`packages/tui/src/chat/transcript-entry.ts` at the pinned tag): `role: "custom"`, its type,
 * content, display, details and tag (and `startedTurn` on one that started a turn, which the
 * stream does not read), stamped with the entry's time, which the host writes from the
 * message's own (`appendCustomMessageEntry`). Its content and details are read from the entry when
 * the stream asks for them, and only then: a card's details for its slot, its content for the
 * slot of a card that names no id, and both when `restore` copies a card it keeps. Any other entry
 * (a compaction, a branch summary, a model change, an extension's record) holds no message
 * `message_end` is handed, and is passed over.
 */
export function transcriptMessages(live: readonly unknown[]): unknown[] {
  const messages: unknown[] = [];
  for (const entry of live) {
    if (typeof entry !== "object" || entry === null || !("type" in entry)) continue;
    if (entry.type === "message") {
      if ("message" in entry) messages.push(entry.message);
      continue;
    }
    if (entry.type !== "custom_message") continue;
    const timestamp =
      "timestamp" in entry && typeof entry.timestamp === "string"
        ? Date.parse(entry.timestamp)
        : Number.NaN;
    if (!Number.isFinite(timestamp)) continue;
    messages.push({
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
    });
  }
  return messages;
}

interface LiveState {
  entries: HostEntry[];
  bounded: boolean;
}

/** The host's current transcript context, shared by stream and picture restoration. */
export interface LiveContext {
  readonly messages: readonly unknown[];
  readonly pictures: readonly string[];
}

/** Reads only live bodies. A record stores no pre-cut bodies: its cut and compaction are in the
 *  host's loaded tail. A later compaction asking for an older body raises the fence; one whose
 *  `firstKeptEntryId` is empty keeps no entry, and `liveContext` starts at it. */
export function liveContextReducer(fence: HistoryFence): SessionReducer<LiveState, LiveContext> {
  return {
    id: "pi-envoy.live-context",
    version: 1,
    scope: "path",
    retains:
      "live transcript context from the host's compaction cut or reset boundary; no pre-cut bodies",
    init: () => ({ entries: [], bounded: false }),
    step(state, entry) {
      state.entries.push(entry);
    },
    bound: () => ({ entries: [], bounded: true }),
    read(state) {
      if (state.bounded) {
        let found = false;
        for (let index = state.entries.length - 1; index >= 0; index--) {
          const entry = state.entries[index];
          if (entry?.type === "reset_boundary") {
            found = true;
            break;
          }
          if (entry?.type !== "compaction") continue;
          const kept = entry.firstKeptEntryId;
          if (
            typeof kept === "string" &&
            kept !== "" &&
            kept !== entry.id &&
            !state.entries.slice(0, index).some((candidate) => candidate.id === kept)
          ) {
            throw fence(
              "read pi-envoy.live-context (a compaction keeping entries before the loaded cut)"
            );
          }
          found = true;
          break;
        }
        if (!found) throw fence("read pi-envoy.live-context (no loaded context boundary)");
      }
      const live = liveContext(state.entries);
      return { messages: transcriptMessages(live), pictures: transcriptPictures(live) };
    },
    validate: (state): state is LiveState =>
      typeof state === "object" &&
      state !== null &&
      "entries" in state &&
      Array.isArray(state.entries) &&
      state.entries.every((entry: unknown) => typeof entry === "object" && entry !== null) &&
      "bounded" in state &&
      typeof state.bounded === "boolean",
  };
}
