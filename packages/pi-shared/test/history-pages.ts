import { expect } from "bun:test";
import {
  AGENT_STREAM_LIMITS,
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
} from "@legion/contracts";
import { type AgentStreamHistoryRead, AgentStreamPublisher } from "../src/agent-stream";

export const SESSION = "session";
const { historyBytes, historyMessages } = AGENT_STREAM_LIMITS;
const encoder = new TextEncoder();

export interface AssistantMetadata {
  readonly role: "assistant";
  readonly timestamp: number;
}

export interface AssistantMessage extends AssistantMetadata {
  readonly content: readonly { readonly text: string; readonly type: "text" }[];
}

export const assistant = (timestamp: number, text: string): AssistantMessage => ({
  content: [{ text, type: "text" }],
  role: "assistant",
  timestamp,
});

export function materializedHistory<M>(messages: readonly M[]): AgentStreamHistoryRead<M> {
  return { messages, withMessageBodies: (use) => use(async (message) => message) };
}

export const ids = (frames: readonly AgentStreamFrame[]): string[] =>
  frames.flatMap((frame) => (frame.kind === "message" ? [frame.message.id] : []));

export function publisher(): AgentStreamPublisher {
  return new AgentStreamPublisher({ now: () => 1_000, publish: () => undefined });
}

export const messagesOf = (frames: readonly AgentStreamFrame[]) =>
  frames.flatMap((frame) => (frame.kind === "message" ? [frame.message] : []));

/** The page of `stream`'s history before `before`, checked against the page's bounds. */
export async function older(
  stream: AgentStreamPublisher,
  before: string | null | undefined
): Promise<AgentStreamHistoryPage> {
  if (typeof before !== "string") throw new Error("Expected an earlier cursor");
  const page = await stream.history(SESSION, before);
  if (page === undefined) throw new Error("Expected a history page");
  expect(page.kind).toBe("history");
  expect(page.session_id).toBe(SESSION);
  expect(page.v).toBe(1);
  expect(encoder.encode(JSON.stringify(page.frames)).length).toBeLessThanOrEqual(historyBytes);
  expect(page.frames.length).toBeLessThanOrEqual(historyMessages);
  return page;
}
