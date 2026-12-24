import type { AgentWorkEnd } from "@legion/pi-shared/agent-work";
import { fields, text } from "./omp-tool-kinds";

export const SESSION_EXIT = "session_exit";

export const TOOL_EXECUTION_START = "tool_execution_start";

export const ASYNC_RESULT = "async-result";

const REPLY_ENDS: Readonly<Record<string, AgentWorkEnd>> = {
  aborted: "incomplete",
  error: "failed",
};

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

export interface CallEnd {
  readonly toolCallId: string;
  readonly isError: boolean;
  readonly at: number | undefined;
}

export interface CallResult extends CallEnd {
  readonly toolName: string;
  readonly details: unknown;
}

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

export function callResult(raw: unknown): CallResult | undefined {
  const end = callEnd(raw);
  if (end === undefined) return undefined;
  const { message, ...ended } = end;
  return { ...ended, details: message.details, toolName: text(message.toolName) ?? "" };
}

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

export function entryTime(raw: unknown): number | undefined {
  const at = Date.parse(String(fields(raw)?.timestamp));
  return Number.isFinite(at) ? at : undefined;
}

export function turnInput(raw: unknown): boolean {
  const entry = fields(raw);
  if (entry?.type === "custom_message") return entry.startedTurn === true;
  return entry?.type === "message" && startsTurnMessage(entry.message);
}
