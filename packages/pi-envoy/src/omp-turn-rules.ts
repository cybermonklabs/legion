// How Oh My Pi's records and events say where a session's runs and turns end and start, one rule
// for every reader of them: a run's live `agent_end`, a child's records, the session's turns and
// the calls a branch holds; with the names and stamps of the records those readers read.
import type { AgentWorkEnd } from "@legion/pi-shared/agent-work";
import { fields, text } from "./omp-tool-kinds";

/** The journal entry Oh My Pi appends when its process ends (`session_exit`). */
export const SESSION_EXIT = "session_exit";

/** The journal entry Oh My Pi appends as each call starts (`TOOL_EXECUTION_START_CUSTOM_TYPE`). */
export const TOOL_EXECUTION_START = "tool_execution_start";

/** The message Oh My Pi delivers a background job's end in (`ASYNC_RESULT_MESSAGE_TYPE`). */
export const ASYNC_RESULT = "async-result";

/** How a reply that failed or was aborted ended its run, whatever calls it holds: an abort cut
 *  it. */
const REPLY_ENDS: Readonly<Record<string, AgentWorkEnd>> = {
  aborted: "incomplete",
  error: "failed",
};

/** How the reply `message` ended its run, the one rule of a run's live `agent_end`, of a child's
 *  records and of the session's turns: a failed or aborted reply ended it whatever calls it holds
 *  (`packages/agent/src/agent-loop.ts:2454-2500`), and a reply with any other stop, `length` and
 *  `toolUse` among them, completed it where it holds no call, since the release goes on past a
 *  reply's calls (`:2527-2529`, `:2646-2658`) and ends the run at a reply with none. Undefined
 *  where the run goes on, and for a message that is no reply. */
export function replyEnd(message: unknown): AgentWorkEnd | undefined {
  const reply = fields(message);
  const stop = reply?.role === "assistant" ? text(reply.stopReason) : undefined;
  if (stop === undefined) return undefined;
  if (Object.hasOwn(REPLY_ENDS, stop)) return REPLY_ENDS[stop];
  const calls =
    Array.isArray(reply?.content) &&
    reply.content.some((part) => fields(part)?.type === "toolCall");
  return calls ? undefined : "completed";
}

/** How a call ended as its `toolResult` message gives it, in the session's journal or as the
 *  session's binding hears it end (`message_end`). */
export interface CallEnd {
  readonly toolCallId: string;
  readonly isError: boolean;
  /** When it was written, by the message's own stamp. */
  readonly at: number | undefined;
}

/** A call's result: how it ended, and its tool and details. */
export interface CallResult extends CallEnd {
  readonly toolName: string;
  readonly details: unknown;
}

/** How the call whose result is the message `raw` ended, read without the result's details, which
 *  the release keeps behind an accessor that parses its stored record, with the message's fields
 *  it read (`message`); undefined for any message that is no call's result. */
export function callEnd(
  raw: unknown
): (CallEnd & { readonly message: Record<string, unknown> }) | undefined {
  const message = fields(raw);
  const toolCallId = text(message?.toolCallId);
  if (message?.role !== "toolResult" || toolCallId === undefined) return undefined;
  return {
    at: isTime(message.timestamp) ? message.timestamp : undefined,
    isError: message.isError === true,
    message,
    toolCallId,
  };
}

/** The call result the message `raw` gives; undefined for any message that is no call's result. */
export function callResult(raw: unknown): CallResult | undefined {
  const end = callEnd(raw);
  if (end === undefined) return undefined;
  const { message, ...ended } = end;
  return { ...ended, details: message.details, toolName: text(message.toolName) ?? "" };
}

/** Whether `message` is the result of a `yield` that answers for the run, past which the release
 *  aborts the run, so the reply that called it ended the run `completed`, as the run's `agent_end`
 *  gives live (`replyEnd`): one that is no error and whose details are no incremental section's
 *  success (`session/agent-session.ts:18668-18680`, `:6458-6464`,
 *  `packages/agent/src/agent-loop.ts:2664-2666`). */
export function terminalYield(message: unknown): boolean {
  const result = callResult(message);
  if (result?.toolName !== "yield" || result.isError) return false;
  const details = fields(result.details);
  const sections = details?.type;
  return !(
    details?.status === "success" &&
    Array.isArray(sections) &&
    sections.length > 0 &&
    sections.every((section) => typeof section === "string")
  );
}

/** Whether `message`, as a binding hears it end or the journal keeps it, starts a turn of its
 *  session: a prompt, or a delivery, an `async-result` or an IRC message among them, that the
 *  session records as starting a turn (`startedTurn`, `session/session-entries.ts:499-500`, set
 *  as the message ends, before the extensions hear it, `session/agent-session.ts:6531-6537`,
 *  `:7166-7170`); one recorded without a turn, as an IRC message to an idle session in plan mode
 *  (`session/irc-bridge.ts:346-349`), runs nothing. */
export function startsTurnMessage(message: unknown): boolean {
  const heard = fields(message);
  return heard?.role === "user" || (heard?.role === "custom" && heard.startedTurn === true);
}

export function isTime(value: unknown): value is number {
  return typeof value === "number" && Number.isFinite(value);
}

export function isCount(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value >= 0;
}

/** When the journal wrote the entry `raw`, by its own stamp. */
export function entryTime(raw: unknown): number | undefined {
  const at = Date.parse(String(fields(raw)?.timestamp));
  return Number.isFinite(at) ? at : undefined;
}

/** Whether the journal entry `raw` is a message a run takes as its input (`startsTurnMessage`):
 *  a custom message entry is the record of a `custom` message. Only `startedTurn` is read of
 *  one: its `content` may stand before a compaction's cut, where a read goes to the store. */
export function turnInput(raw: unknown): boolean {
  const entry = fields(raw);
  if (entry?.type === "custom_message") return entry.startedTurn === true;
  return entry?.type === "message" && startsTurnMessage(entry.message);
}
