import { grownFold } from "./grown-fold";
import { readOnce } from "./read-once";

export const SIDE_TURN_NOTICE = "Ephemeral side-channel turn; reuses current conversation context.";

export const HANDOFF_PROMPT =
  "<critical>\nWrite a handoff document for another instance of yourself.";

export function leadingText(message: unknown, role: string): string | undefined {
  if (
    typeof message !== "object" ||
    message === null ||
    !("role" in message) ||
    message.role !== role ||
    !("content" in message) ||
    !Array.isArray(message.content)
  ) {
    return undefined;
  }
  const [first]: unknown[] = message.content;
  if (
    typeof first === "object" &&
    first !== null &&
    "text" in first &&
    typeof first.text === "string"
  ) {
    return first.text;
  }
  return undefined;
}

export function userTextMessage(first: string, ...rest: readonly string[]): unknown {
  return {
    role: "user",
    content: [first, ...rest].map((text) => ({ type: "text", text })),
    timestamp: 0,
  };
}

export function isPerRequestMessage(message: unknown): boolean {
  return (
    typeof message === "object" &&
    message !== null &&
    "timestamp" in message &&
    message.timestamp === 0
  );
}

export function hostText(message: unknown, role: string): string | undefined {
  return typeof message === "object" &&
    message !== null &&
    "attribution" in message &&
    message.attribution === "agent"
    ? leadingText(message, role)
    : undefined;
}

export function messageKey(message: unknown): string {
  if (typeof message !== "object" || message === null) return "";
  const role = "role" in message ? String(message.role) : "";
  const timestamp = "timestamp" in message ? String(message.timestamp) : "";
  const call = "toolCallId" in message ? `#${String(message.toolCallId)}` : "";
  return `${role}@${timestamp}${call}`;
}

export function sideTurnStart(messages: readonly unknown[]): number | undefined {
  let prompt = messages.length - 1;
  while (prompt >= 0 && isPerRequestMessage(messages[prompt])) prompt -= 1;
  if (hostText(messages[prompt], "user") === undefined) return undefined;
  for (let index = prompt - 1; index >= 0; index -= 1) {
    const message = messages[index];
    const role =
      typeof message === "object" && message !== null && "role" in message
        ? message.role
        : undefined;
    if (hostText(message, "developer")?.includes(SIDE_TURN_NOTICE) === true) return index;
    if (
      role === "user" ||
      role === "assistant" ||
      isPerRequestMessage(message) ||
      (role === "custom" &&
        typeof message === "object" &&
        message !== null &&
        "customType" in message &&
        message.customType === "image-attachment-description")
    ) {
      continue;
    }
    return undefined;
  }
  return undefined;
}

export function isSideTurn(messages: readonly unknown[]): boolean {
  return sideTurnStart(messages) !== undefined;
}

export function isHandoffPrompt(messages: readonly unknown[]): boolean {
  return hostText(messages.at(-1), "user")?.startsWith(HANDOFF_PROMPT) === true;
}

function entryMessage(entry: unknown):
  | {
      readonly role?: unknown;
      readonly timestamp?: unknown;
      readonly stopReason?: unknown;
      readonly content?: unknown;
      readonly toolCallId?: unknown;
    }
  | undefined {
  if (typeof entry !== "object" || entry === null || !("type" in entry)) return undefined;
  if (entry.type === "message") {
    return "message" in entry && typeof entry.message === "object" && entry.message !== null
      ? entry.message
      : undefined;
  }
  const role =
    entry.type === "custom_message"
      ? "custom"
      : entry.type === "branch_summary"
        ? "branchSummary"
        : undefined;
  if (role === undefined) return undefined;
  const timestamp =
    "timestamp" in entry && typeof entry.timestamp === "string"
      ? new Date(entry.timestamp).getTime()
      : undefined;
  return { role, timestamp };
}

export type BranchPosition =
  | { readonly at: "before" }
  | { readonly at: "last"; readonly tip: string }
  | { readonly at: "absent" };

function failedCalls(message: {
  readonly role?: unknown;
  readonly stopReason?: unknown;
  readonly content?: unknown;
}): string[] {
  if (
    message.role !== "assistant" ||
    (message.stopReason !== "error" && message.stopReason !== "aborted")
  ) {
    return [];
  }
  return replyCallsOnce(message) ?? [];
}

const replyCallsOnce = readOnce((message: object) => {
  const content = "content" in message ? message.content : undefined;
  return (Array.isArray(content) ? content : []).flatMap((block: unknown) =>
    typeof block === "object" &&
    block !== null &&
    "type" in block &&
    block.type === "toolCall" &&
    "id" in block
      ? [String(block.id)]
      : []
  );
});

interface Positions {
  readonly places: Map<unknown, Map<unknown, number>>;
  readonly dropped: Set<string>;
  walked: number;
  counted: number;
  tip: string | undefined;
}

const positions = grownFold<Positions>(
  () => ({ places: new Map(), dropped: new Set(), walked: 0, counted: -1, tip: undefined }),
  (state, entry) => {
    const index = state.walked;
    state.walked += 1;
    const message = entryMessage(entry);
    if (message === undefined) return;
    state.tip =
      typeof entry === "object" && entry !== null && "id" in entry ? String(entry.id) : "";
    let byTime = state.places.get(message.role);
    if (byTime === undefined) {
      byTime = new Map();
      state.places.set(message.role, byTime);
    }
    byTime.set(message.timestamp, index);
    for (const call of failedCalls(message)) state.dropped.add(call);
    const failed =
      (message.role === "assistant" &&
        (message.stopReason === "error" || message.stopReason === "aborted")) ||
      (message.role === "toolResult" && state.dropped.has(String(message.toolCallId)));
    if (!failed) state.counted = index;
  }
);

export function readPositionAhead(entries: readonly unknown[]): Promise<void> {
  return positions.advance(entries);
}

export function branchPosition(
  messages: readonly unknown[],
  entries: readonly unknown[]
): BranchPosition {
  const last = messages.at(-1);
  if (typeof last !== "object" || last === null || !("timestamp" in last) || !("role" in last)) {
    return { at: "absent" };
  }
  const { places, counted, tip } = positions(entries);
  const at = Number.isNaN(last.timestamp) ? undefined : places.get(last.role)?.get(last.timestamp);
  if (at === undefined) return { at: "absent" };
  return counted > at ? { at: "before" } : { at: "last", tip: tip ?? "" };
}
