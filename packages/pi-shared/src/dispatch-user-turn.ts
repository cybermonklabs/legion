import { MOVED_SESSION_REASON } from "@legion/contracts/agent-stream";
import type { UserInputResult } from "@legion/pi-shared/pi-types";
import { customData } from "./custom-entry";
import { grownFold } from "./grown-fold";
import { storedTag } from "./read-once";

/**
 * A person's direct message from Dispatch's Agents page, delivered as the session's own user turn
 * (LEGION-394): the message a person types at the terminal, not an Envoy card. The frame that says
 * a person wrote it is not proof of that: the listener takes an envelope's source from whoever
 * sends it, and every session holds that token. So the session takes the turn only once Dispatch
 * records that this session accepted that very attempt
 * (`POST /api/v1/messages/{id}/deliveries/{attempt}/accept`): only that accept's success makes a
 * turn, and it answers the body Dispatch stored, which is what the session injects. Those steps
 * and their order are `acceptUserTurn`'s (`./accept-user-turn`), written once for every host.
 *
 * What this file holds is what a host keeps of its own and hands to that step or says after it:
 * the attempts it already delivered, as a card or as a turn (`HANDLED_ATTEMPT_ENTRY`,
 * `handledAttemptKey`, `handledAttempts`), and what it answers a person on Dispatch for their
 * typed text (`typedInputReply`). A frame the accept does not make a turn keeps today's card,
 * which is the delivery.
 */

/** What an accepted attempt becomes: the body Dispatch stored, sent as Send (steer) or Aside,
 *  and the message it delivers, which tags its turn on the live stream. */
export interface AcceptedUserTurn {
  readonly messageId: string;
  readonly body: string;
  readonly mode: "aside" | "steer";
}

/** Refusal for a queued BTW that cannot start in the original session. */
export const MOVED_BTW_REFUSAL = `The message was not sent: ${MOVED_SESSION_REASON}`;

/** First reply for a confirmed slash command that did not reach the addressed session. */
export const MOVED_COMMAND_REFUSAL =
  "The message was not sent: this session closed before the command ran.";

/** A process stopped after handoff but before storing the command's result. */
export const INTERRUPTED_COMMAND_REPLY =
  "The session ended before it confirmed this command's result. The result is unknown. The command was not run again.";

/**
 * Transcript entry recording one attempt of a person's direct message this session delivered, as
 * a card or as a turn: `{ message_id, attempt }`. Written before the card or turn goes out and
 * read back from every entry of the session file, so a frame naming a delivered attempt - a
 * replay, or one forged inside the accept's minute - is a card with no accept call, even after a
 * restart or a switch to another branch of the tree.
 */
export const HANDLED_ATTEMPT_ENTRY = "envoy-dispatch-handled-attempt";
export const WRITE_RESERVATION_ENTRY = "envoy-dispatch-write-reservation";

/** New plugins record a requested receipt before accepting. A legacy answer cancels that intent. */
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

/** One attempt's key in the set of handled attempts: a message id and an attempt number. */
export function handledAttemptKey(messageId: string, attempt: number): string {
  return `${messageId}#${attempt}`;
}

/** Reads a key without treating a malformed or fractional attempt as a recoverable delivery. */
export function parseAttemptKey(
  key: string
): { readonly messageId: string; readonly attempt: number } | undefined {
  const split = key.lastIndexOf("#");
  const attempt = Number(key.slice(split + 1));
  if (split < 1 || !Number.isSafeInteger(attempt) || attempt < 1) return undefined;
  return { messageId: key.slice(0, split), attempt };
}

/** The `{ message_id, attempt }` record `entry` holds, with its data, when it is a `customType`
 *  entry (`HANDLED_ATTEMPT_ENTRY` unless a caller names another). */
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

/** Each `customType` record among a session's entries (`handledRecord`), in the order written,
 *  with its position among `entries`. */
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

/** Where among `entries` each message's first handled record stands (`HANDLED_ATTEMPT_ENTRY`).
 *  A host records the attempt handled before it hands the Send over, so no native row of the
 *  message stands before that position. */
export function firstHandledPositions(entries: readonly unknown[]): Map<string, number> {
  const positions = new Map<string, number>();
  for (const { messageId, index } of handledRecords(entries)) {
    if (!positions.has(messageId)) positions.set(messageId, index);
  }
  return positions;
}

/** What a session's entries record it handled (`handledRecord`), folded once as they grow: each
 *  attempt, by key, and each Dispatch message it is an attempt of. */
const handled = grownFold(
  () => ({ attempts: new Set<string>(), messages: new Set<string>() }),
  (state, entry) => {
    const record = handledRecord(entry);
    if (record === undefined) return;
    state.attempts.add(handledAttemptKey(record.messageId, record.attempt));
    state.messages.add(record.messageId);
  }
);

/** The attempts a session's entries record it handled (`HANDLED_ATTEMPT_ENTRY`), by key: a copy
 *  the caller may add to. */
export function handledAttempts(entries: readonly unknown[]): Set<string> {
  return new Set(handled(entries).attempts);
}

/** The Dispatch messages a session's entries record it handled an attempt of: among them, every
 *  message the session took as its typed turn, which the host tags with that message's id. */
export function handledMessages(entries: readonly unknown[]): ReadonlySet<string> {
  return handled(entries).messages;
}

/** Reads only a native message's role and Dispatch tag, never its content. Read the role first:
 *  Oh My Pi keeps it hot on cold entries, whereas reading a tag can materialize an old block, so
 *  the tag is read once per process (`storedTag`). */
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

/** Attempts whose native messages carry their exact Dispatch tag. A handled marker alone
 *  proves no write. Restores use this to repeat a positive receipt lost before process death. */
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

/** What became of a person's text sent to `pi.sendUserInput`: the host's answer, the error it
 *  failed with, or, on a host without the method, that host's version. A line the host is never
 *  handed - a `!command`, which the session runs itself - never reaches here: its report is the
 *  answer whole, and its caller posts it (`packages/pi-envoy/src/typed-shell.ts`). */
export type TypedInputOutcome =
  | UserInputResult
  | { readonly error: string }
  | { readonly hostVersion: string };

/** The command token at the start of the text, including its slash. */
export function slashCommandFrom(text: string): string | undefined {
  return /^\/\S+/.exec(text)?.[0];
}

/**
 * What the session answers on Dispatch for a person's text, or undefined when there is nothing to
 * say: a prompt, skill or command that printed nothing, and, on a host without `pi.sendUserInput`,
 * text that is not a command, which the caller sends as before. What a command printed is the
 * answer whether or not it then submitted a prompt (`/force:<tool> <prompt>` prints its
 * confirmation first). The attempt is already the session's user turn, so the answer is a reply
 * rather than an error, and the conversation shows it. The reply is written whole: Dispatch holds
 * it to its own bounds and refuses a longer one, and the caller posts that refusal.
 */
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
