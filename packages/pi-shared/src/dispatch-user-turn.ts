import { MOVED_SESSION_REASON } from "@legion/contracts/agent-stream";
import type { DispatchDelivery } from "@legion/envoy-client/delivery";
import type { UserInputResult } from "@legion/pi-shared/pi-types";
import { customData } from "./custom-entry";
import { grownFold } from "./grown-fold";
import { storedTag } from "./read-once";

export interface AcceptedUserTurn {
  readonly messageId: string;
  readonly body: string;
  readonly mode: "aside" | "steer";
}

export function isTargetedPost(
  delivery: DispatchDelivery | undefined
): delivery is DispatchDelivery {
  return delivery?.resource === "message" || delivery?.direct === true;
}

export const MOVED_BTW_REFUSAL = `The message was not sent: ${MOVED_SESSION_REASON}`;

export const MOVED_COMMAND_REFUSAL =
  "The message was not sent: this session closed before the command ran.";

export const INTERRUPTED_COMMAND_REPLY =
  "The session ended before it confirmed this command's result. The result is unknown. The command was not run again.";

export const HANDLED_ATTEMPT_ENTRY = "envoy-dispatch-handled-attempt";
export const WRITE_RESERVATION_ENTRY = "envoy-dispatch-write-reservation";

export function requestedWriteReceipts(entries: readonly unknown[]): Set<string> {
  const requested = new Set<string>();
  for (const { messageId, attempt, data } of handledRecords(entries, WRITE_RESERVATION_ENTRY)) {
    if (!("requested" in data) || typeof data.requested !== "boolean") continue;
    const key = handledAttemptKey(messageId, attempt);
    if (data.requested) requested.add(key);
    else requested.delete(key);
  }
  return requested;
}

export function handledAttemptKey(messageId: string, attempt: number): string {
  return `${messageId}#${attempt}`;
}

export function parseAttemptKey(
  key: string
): { readonly messageId: string; readonly attempt: number } | undefined {
  const split = key.lastIndexOf("#");
  const attempt = Number(key.slice(split + 1));
  if (split < 1 || !Number.isSafeInteger(attempt) || attempt < 1) return undefined;
  return { messageId: key.slice(0, split), attempt };
}

function handledRecord(
  entry: unknown,
  customType = HANDLED_ATTEMPT_ENTRY
): { readonly messageId: string; readonly attempt: number; readonly data: object } | undefined {
  const data = customData(entry, customType);
  if (typeof data !== "object" || data === null) return undefined;
  if (!("message_id" in data) || typeof data.message_id !== "string") return undefined;
  if (!("attempt" in data) || typeof data.attempt !== "number") return undefined;
  return { attempt: data.attempt, messageId: data.message_id, data };
}

function handledRecords(
  entries: readonly unknown[],
  customType = HANDLED_ATTEMPT_ENTRY
): {
  readonly messageId: string;
  readonly attempt: number;
  readonly data: object;
  readonly index: number;
}[] {
  const records: {
    readonly messageId: string;
    readonly attempt: number;
    readonly data: object;
    readonly index: number;
  }[] = [];
  for (const [index, entry] of entries.entries()) {
    const record = handledRecord(entry, customType);
    if (record !== undefined) records.push({ ...record, index });
  }
  return records;
}

export function firstHandledPositions(entries: readonly unknown[]): Map<string, number> {
  const positions = new Map<string, number>();
  for (const { messageId, index } of handledRecords(entries)) {
    if (!positions.has(messageId)) positions.set(messageId, index);
  }
  return positions;
}

const handled = grownFold(
  () => ({ attempts: new Set<string>(), messages: new Set<string>() }),
  (state, entry) => {
    const record = handledRecord(entry);
    if (record === undefined) return;
    state.attempts.add(handledAttemptKey(record.messageId, record.attempt));
    state.messages.add(record.messageId);
  }
);

export function handledAttempts(entries: readonly unknown[]): Set<string> {
  return new Set(handled(entries).attempts);
}

export function handledMessages(entries: readonly unknown[]): ReadonlySet<string> {
  return handled(entries).messages;
}

export function userTurnMessageTag(entry: unknown): string | undefined {
  if (typeof entry !== "object" || entry === null || !("type" in entry) || entry.type !== "message")
    return undefined;
  if (!("message" in entry) || typeof entry.message !== "object" || entry.message === null)
    return undefined;
  const message = entry.message;
  if (!("role" in message) || (message.role !== "user" && message.role !== "custom"))
    return undefined;
  return storedTag(message);
}

export function writtenUserTurnAttempts(
  entries: readonly unknown[]
): { readonly messageId: string; readonly attempt: number }[] {
  const written = new Set<string>();
  for (const entry of entries) {
    const tag = userTurnMessageTag(entry);
    if (tag !== undefined) written.add(tag);
  }
  const attempts: { readonly messageId: string; readonly attempt: number }[] = [];
  for (const { messageId, attempt } of handledRecords(entries)) {
    if (written.has(messageId)) attempts.push({ messageId, attempt });
  }
  return attempts;
}

export type TypedInputOutcome =
  | UserInputResult
  | { readonly error: string }
  | { readonly hostVersion: string };

export function slashCommandFrom(text: string): string | undefined {
  return /^\/\S+/.exec(text)?.[0];
}

export function typedInputReply(text: string, outcome: TypedInputOutcome): string | undefined {
  const typed = slashCommandFrom(text);
  const command = typed ?? "This message";
  if ("error" in outcome) return `${command} was not run: ${outcome.error}`;
  if ("hostVersion" in outcome) {
    return typed === undefined
      ? undefined
      : `${typed} was not run: this session's agent, version ${outcome.hostVersion}, cannot run commands sent from Dispatch; nothing was sent.`;
  }
  if (outcome.handled === "withdrawn") return undefined;
  if (outcome.handled === "terminal-only") {
    return `${command} runs only in the session's own terminal; nothing was sent.`;
  }
  if (outcome.handled === "unavailable") {
    return `${command} was not run: this session's host cannot run typed input from Dispatch; nothing was sent.`;
  }
  return outcome.output?.trim() ? outcome.output : undefined;
}
