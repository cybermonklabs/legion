// How a retry saga's stamps revise the notice of each failed attempt they name: read from the
// record the saga appends, as the live view hears it and as each walk of the branch passes it.
import {
  type AgentStreamEvent,
  failedReplyEvent,
  failedReplyEventId,
} from "@legion/pi-shared/agent-stream";
import { readOnce } from "@legion/pi-shared/read-once";
import { fields, text } from "./omp-tool-kinds";

/** `customType` of the record a stamp of entries Oh My Pi already wrote appends
 *  (`ENTRY_PATCH_CUSTOM_TYPE`, `packages/utils/src/entry-patches.ts:37`, at the pinned tag). */
const ENTRY_PATCH = "entry_patch";

/** The entry `id` names, or undefined where none can be read: the host refuses to read one behind
 *  the newest compaction's cut while that part of the session is not loaded (`getEntry`,
 *  `session/session-manager.ts:11133-11137`), and the live view then leaves its row as it stands. */
export function readEntry(
  entryOf: ((id: string) => unknown) | undefined,
  id: string
): Record<string, unknown> | undefined {
  try {
    return fields(entryOf?.(id));
  } catch {
    return undefined;
  }
}

/** A failed reply whose retry a record settled, with the notice its failure shows now. */
export interface RetriedReplyEvent {
  /** The notice's id (`failedReplyEventId`). */
  readonly id: string;
  /** Undefined where Oh My Pi now shows no line for the attempt. */
  readonly event: AgentStreamEvent | undefined;
}

/** Whether `raw` is the record a retry saga writes as it stamps the attempts it settled
 *  (`retryStamps`), read from its type alone. */
export function stampsReplies(raw: unknown): boolean {
  const entry = fields(raw);
  return entry?.type === "custom" && entry.customType === ENTRY_PATCH;
}

/** An entry a retry saga stamped, and the stamp it set on the entry's message. */
export interface RetryStamp {
  readonly entryId: string;
  readonly retryRecovery: unknown;
}

/** A stamp record's stamps, read once per process: the release keeps the record's data in its
 *  store, so each read parses the stored record, and every walk of the whole branch reads them. */
const retryStampsOnce = readOnce((value: object): readonly RetryStamp[] | undefined => {
  const patches = fields(fields(value)?.data)?.patches;
  if (!Array.isArray(patches)) return undefined;
  return patches.flatMap((item) => {
    const patch = fields(item);
    const retryRecovery = fields(patch?.message)?.retryRecovery;
    const entryId = text(patch?.entryId);
    return retryRecovery === undefined || entryId === undefined ? [] : [{ entryId, retryRecovery }];
  });
});

/**
 * The stamps a retry saga set at `raw`, where `raw` is the record the saga writes as it stamps
 * each attempt it retried, recovered or superseded (`#markPendingRetryErrors` and
 * `#writeRecoveryStamps`, `session/turn-recovery.ts:1839-1898`, `:1955-1960`; `patchEntries`,
 * `session/session-manager.ts:10921-10990`, at the pinned tag).
 */
export function retryStamps(raw: unknown): readonly RetryStamp[] {
  const entry = fields(raw);
  return entry !== undefined && stampsReplies(entry) ? (retryStampsOnce(entry) ?? []) : [];
}

/** The notice of `reply`'s failure under the stamp `retryRecovery`, read from the fields that
 *  name the reply's row and say how it ended (`failedReplyEvent`) alone: an older reply keeps its
 *  words and details behind accessors that parse its stored record. */
export function retriedReplyEvent(
  reply: unknown,
  retryRecovery: unknown
): AgentStreamEvent | undefined {
  const message = fields(reply);
  if (message === undefined) return undefined;
  const { errorDisplayMessage, errorId, errorMessage, role, stopReason, streamId, timestamp } =
    message;
  return failedReplyEvent({
    errorDisplayMessage,
    errorId,
    errorMessage,
    retryRecovery,
    role,
    stopReason,
    streamId,
    timestamp,
  });
}

/**
 * Each failed reply a retry saga settled at `raw` (`retryStamps`). The live view revises each
 * notice by it (`AgentStreamPublisher.reviseEvent`), as the terminal draws each attempt again when
 * the saga ends (`event-controller.ts:3168-3179`). This record, not the saga's `auto_retry_end`,
 * is the signal: `patchEntries` appends it as it sets the stamp, before the saga emits that event
 * (`turn-recovery.ts:1697-1708`), and it is the one a later read of the session finds too. A
 * replay reads the stamp on the reply's own entry, where the release sets it.
 */
export function retriedReplyEvents(
  raw: unknown,
  entryOf: (id: string) => unknown
): RetriedReplyEvent[] {
  return retryStamps(raw).flatMap(({ entryId, retryRecovery }) => {
    const target = readEntry(entryOf, entryId);
    const message = target?.type === "message" ? target.message : undefined;
    const id = failedReplyEventId(message);
    return id === undefined ? [] : [{ event: retriedReplyEvent(message, retryRecovery), id }];
  });
}
