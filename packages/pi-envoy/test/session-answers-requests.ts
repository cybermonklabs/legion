import type { SessionAnswer } from "@legion/contracts";
import { SESSION_ANSWERS_MARKER } from "@legion/envoy-client/session-answers";
import type { CarriedAnswers, SessionAnswersRequest } from "../src/session-answers-context";
import { NO_TAKES } from "../src/untaken-messages";

export const LIST = `${SESSION_ANSWERS_MARKER}\n\n2026-10-27T10:00:00.000Z · alice answered your ask\nShip it.`;
export const skill = {
  role: "user",
  content: [{ type: "text", text: "<dispatch-first-skill>\nSearch Dispatch first." }],
  timestamp: 0,
};
export const ask = {
  role: "user",
  content: [{ type: "text", text: "Fix the bug." }],
  timestamp: 1,
};
export const readCall = {
  role: "assistant",
  content: [{ type: "toolCall", id: "call-1", name: "read", arguments: { path: "x.ts" } }],
  timestamp: 2,
};
export const readResult = {
  role: "toolResult",
  toolCallId: "call-1",
  toolName: "read",
  content: [{ type: "text", text: LIST }],
  isError: false,
  timestamp: 3,
};
export const grepCall = {
  role: "assistant",
  content: [{ type: "toolCall", id: "call-2", name: "grep", arguments: { pattern: "bug" } }],
  timestamp: 5,
};
export const grepResult = {
  role: "toolResult",
  toolCallId: "call-2",
  toolName: "grep",
  content: [{ type: "text", text: "x.ts:3: the bug" }],
  isError: false,
  timestamp: 6,
};

export function branchOf(...items: readonly unknown[]): () => readonly unknown[] {
  return () =>
    items.map((item, index) =>
      typeof item === "object" && item !== null && "type" in item
        ? item
        : { type: "message", id: `e${index}`, message: item }
    );
}

export const noBranch = branchOf();

export const ITEM: SessionAnswer = {
  kind: "message",
  relation: "sent_you_a_message",
  id: "",
  at: "",
  author: { kind: "user", id: "person" },
  text: "",
  owner: null,
  ref: null,
  href: "/agents/ses/live",
};

const SESSION_ID = "ses_a";

const recorded = new WeakMap<object, Map<string, unknown[]>>();

export function recordedFor(session: object, id = SESSION_ID): readonly unknown[] {
  return recorded.get(session)?.get(id) ?? [];
}

export function answersSentEntry(data: unknown, id: string): unknown {
  return { type: "custom", customType: "envoy-answers-sent", id, data };
}

export function requestOf(
  read: () => Promise<CarriedAnswers | undefined>,
  branch: () => readonly unknown[],
  session: object = {},
  compacting = false,
  id = SESSION_ID
): SessionAnswersRequest {
  return {
    read,
    branch: () => [
      ...branch(),
      ...recordedFor(session, id).map((data, index) => answersSentEntry(data, `a${index}`)),
    ],
    session,
    id,
    compacting: () => compacting,
    takes: () => NO_TAKES,
    received: () => new Set(),
    legacySnapshot: async () => undefined,
    record: (entry) => {
      const sessions = recorded.get(session) ?? new Map<string, unknown[]>();
      recorded.set(session, sessions);
      const entries = sessions.get(id) ?? [];
      sessions.set(id, entries);
      entries.push(entry);
    },
    readFailed: () => undefined,
  };
}
