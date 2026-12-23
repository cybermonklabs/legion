import { MOVED_SESSION_REASON } from "@legion/contracts/agent-stream";
import type { UserInputResult } from "@legion/pi-shared/pi-types";

export interface AcceptedUserTurn {
  readonly messageId: string;
  readonly body: string;
  readonly mode: "aside" | "steer";
}

export const MOVED_BTW_REFUSAL = `The message was not sent: ${MOVED_SESSION_REASON}`;

export const MOVED_COMMAND_REFUSAL =
  "The message was not sent: this session closed before the command ran.";

export const HANDLED_ATTEMPT_ENTRY = "envoy-dispatch-handled-attempt";

export function handledAttemptKey(messageId: string, attempt: number): string {
  return `${messageId}#${attempt}`;
}

function handledRecords(
  entries: readonly unknown[]
): { readonly messageId: string; readonly attempt: number }[] {
  const records: { readonly messageId: string; readonly attempt: number }[] = [];
  for (const entry of entries) {
    if (typeof entry !== "object" || entry === null) continue;
    if (!("type" in entry) || entry.type !== "custom") continue;
    if (!("customType" in entry) || entry.customType !== HANDLED_ATTEMPT_ENTRY) continue;
    if (!("data" in entry) || typeof entry.data !== "object" || entry.data === null) continue;
    const { data } = entry;
    if (!("message_id" in data) || typeof data.message_id !== "string") continue;
    if (!("attempt" in data) || typeof data.attempt !== "number") continue;
    records.push({ attempt: data.attempt, messageId: data.message_id });
  }
  return records;
}

export function handledAttempts(entries: readonly unknown[]): Set<string> {
  return new Set(
    handledRecords(entries).map(({ attempt, messageId }) => handledAttemptKey(messageId, attempt))
  );
}

export function handledMessages(entries: readonly unknown[]): Set<string> {
  return new Set(handledRecords(entries).map(({ messageId }) => messageId));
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
