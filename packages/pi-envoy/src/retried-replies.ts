// How Oh My Pi's retries change a failed reply it already wrote: it takes a held reply off the
// branch as it retries the call on another route, and a retry saga stamps each attempt it settled.
// Both are read from the records the release writes for them, as the live view hears them and as
// each walk of the branch passes them.
import {
  type AgentStreamEvent,
  failedReplyEvent,
  failedReplyEventId,
  keepRecordedStop,
} from "@legion/pi-shared/agent-stream";
import { readOnce } from "@legion/pi-shared/read-once";
import { fields, text } from "./omp-tool-kinds";

/** `details.kind` of the empty `branch_summary` Oh My Pi writes where it moves the branch past an
 *  entry it drops (`DISCARDED_ENTRY_BRANCH_MARKER`, `session/session-manager.ts:300` at the pinned
 *  tag). */
const DISCARDED_ENTRY_MARKER = "discarded-entry-branch";

/** `customType` of the record a stamp of entries Oh My Pi already wrote appends
 *  (`ENTRY_PATCH_CUSTOM_TYPE`, `packages/utils/src/entry-patches.ts:37`, at the pinned tag). */
const ENTRY_PATCH = "entry_patch";

/** The entry `id` names, or undefined where none can be read: the host refuses to read one behind
 *  the newest compaction's cut while that part of the session is not loaded (`getEntry`,
 *  `session/session-manager.ts:11135-11144`), and the live view then leaves its row as it stands. */
function readEntry(
  entryOf: ((id: string) => unknown) | undefined,
  id: string
): Record<string, unknown> | undefined {
  try {
    return fields(entryOf?.(id));
  } catch {
    return undefined;
  }
}

/** The `details` of `raw` where `raw` is the marker the release writes as it takes an entry off
 *  the branch: an empty `branch_summary` from that entry's own parent whose `details` name it
 *  (`discardEntryDurably`, `session/session-manager.ts:11458-11497`, its marker
 *  `branchWithSummary`, `:11545`, at the pinned tag). */
function discardMarker(raw: unknown): Record<string, unknown> | undefined {
  const entry = fields(raw);
  const details = entry?.type === "branch_summary" ? fields(entry.details) : undefined;
  return details?.kind === DISCARDED_ENTRY_MARKER ? details : undefined;
}

/** The entry the release took off the branch at `raw`, where `raw` is the marker it writes for
 *  that (`discardMarker`). */
export function discardedEntryId(raw: unknown): string | undefined {
  return text(discardMarker(raw)?.discardedEntryId);
}

/**
 * The failed reply Oh My Pi took off the branch at `entry`, where `entry` is the marker it writes
 * for that (`discardMarker`), and the reply's entry stays in the session's storage. The release
 * does so to a held call it retries on another route (`#dropRefusedTurn`,
 * `session/turn-recovery.ts:3273-3305`), sends no event of it, and its terminal keeps the reply
 * and its `Error:` line in the session that ran it: the line, pinned in a banner at the reply's
 * end, goes back inline as the retry starts, and the retry takes out only the calls' synthetic
 * cards (`modes/controllers/event-controller.ts:2215-2236`, `:1414-1422`, `:3089-3104`). So the
 * view keeps the reply, read from the entry the marker names, where the live view showed it. It
 * also drops a reply at its cap of empty-stop retries, whose `errorMessage` it set on the reply's
 * object after the entry's line was written: the marker records that one
 * (`session/session-manager.ts:11471-11493`), and the reply's stop reads it in place of its own,
 * live and after a reload alike.
 */
export function droppedReply(
  entry: Record<string, unknown>,
  entryOf: ((id: string) => unknown) | undefined
): unknown {
  const marker = discardMarker(entry);
  const id = text(marker?.discardedEntryId);
  const dropped = id === undefined ? undefined : readEntry(entryOf, id);
  const reply = dropped?.type === "message" ? fields(dropped.message) : undefined;
  if (reply === undefined || dropped?.parentId !== entry.parentId) return undefined;
  const errorMessage = marker?.errorMessage;
  if (errorMessage !== undefined) keepRecordedStop(reply, { errorMessage });
  return failedReplyEvent(reply) === undefined ? undefined : reply;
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
    const event = failedReplyEvent(message, retryRecovery);
    const id = event?.id ?? failedReplyEventId(message);
    return id === undefined ? [] : [{ event, id }];
  });
}
