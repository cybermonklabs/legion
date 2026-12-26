import {
  type AgentStreamEvent,
  failedReplyEvent,
  failedReplyEventId,
  keepRecordedStop,
} from "@legion/pi-shared/agent-stream";
import { readOnce } from "@legion/pi-shared/read-once";
import { fields, text } from "./omp-tool-kinds";

const DISCARDED_ENTRY_MARKER = "discarded-entry-branch";

const ENTRY_PATCH = "entry_patch";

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

function discardMarker(raw: unknown): Record<string, unknown> | undefined {
  const entry = fields(raw);
  const details = entry?.type === "branch_summary" ? fields(entry.details) : undefined;
  return details?.kind === DISCARDED_ENTRY_MARKER ? details : undefined;
}

export function discardedEntryId(raw: unknown): string | undefined {
  return text(discardMarker(raw)?.discardedEntryId);
}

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

export interface RetriedReplyEvent {
  readonly id: string;
  readonly event: AgentStreamEvent | undefined;
}

export function stampsReplies(raw: unknown): boolean {
  const entry = fields(raw);
  return entry?.type === "custom" && entry.customType === ENTRY_PATCH;
}

export interface RetryStamp {
  readonly entryId: string;
  readonly retryRecovery: unknown;
}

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

export function retryStamps(raw: unknown): readonly RetryStamp[] {
  const entry = fields(raw);
  return entry !== undefined && stampsReplies(entry) ? (retryStampsOnce(entry) ?? []) : [];
}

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
