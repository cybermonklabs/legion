import type { AgentEndEvent, AgentEndMessage } from "./pi-types";

export type ProviderTurnOutcome =
  | { kind: "clean" }
  | { kind: "content-filter"; category?: string }
  | { kind: "provider-error" };

const ANTHROPIC_REFUSAL = /^Refusal(?: \(([^)]{0,200})\))?(?::|$)/;

const OPENAI_FILTER_TEXTS = [
  "Provider finish_reason: content_filter",
  "incomplete: content_filter",
];

const OPENAI_CYBER_POLICY =
  /\bcyber_policy\b|trusted access for cyber|\bflagged for possible cybersecurity risk\b/i;

const GOOGLE_FILTER_REASONS: Record<string, true> = {
  SAFETY: true,
  PROHIBITED_CONTENT: true,
  BLOCKLIST: true,
  SPII: true,
  RECITATION: true,
};

const GOOGLE_FINISH_REASON = /Generation failed with finish reason: ([A-Z_]{1,64})/;

const GOOGLE_PROMPT_BLOCKED = /Request blocked by Google \(([^)]{0,200})\)/;
const GOOGLE_FILTERS_BLOCKED = /Generation was blocked by content filters \(([^)]{0,200})\)/;

const BEDROCK_FILTER_TEXTS = [
  "Response filtered by Amazon Bedrock content filters",
  "Response blocked by Amazon Bedrock guardrail",
];

const REQUEST_FAILED = /^Request failed: /;

export function classifyProviderTurn(message: unknown): ProviderTurnOutcome {
  if (typeof message !== "object" || message === null) return { kind: "clean" };
  if (!("stopReason" in message) || message.stopReason !== "error") return { kind: "clean" };
  if ("heldByModelCallGuard" in message && message.heldByModelCallGuard === true)
    return { kind: "provider-error" };
  const fromDetails = filterFromStopDetails(message);
  return fromDetails ?? classifyProviderError(errorText(message));
}

export function lastAssistantMessage(event: AgentEndEvent): AgentEndMessage | undefined {
  return event.messages?.findLast((message) => message.role === "assistant");
}

export function classifyTurnEnd(event: AgentEndEvent): ProviderTurnOutcome {
  return classifyProviderTurn(lastAssistantMessage(event));
}

export function classifyProviderError(text: string): ProviderTurnOutcome {
  return filterFromText(text.replace(REQUEST_FAILED, "").trim()) ?? { kind: "provider-error" };
}

function filterFromStopDetails(message: object): ProviderTurnOutcome | undefined {
  if (!("stopDetails" in message)) return undefined;
  const details = message.stopDetails;
  if (typeof details !== "object" || details === null || !("type" in details)) return undefined;
  if (
    details.type !== "refusal" &&
    details.type !== "sensitive" &&
    details.type !== "content_filter"
  )
    return undefined;
  const category =
    "category" in details && typeof details.category === "string" && details.category.length > 0
      ? details.category
      : undefined;
  return category === undefined ? { kind: "content-filter" } : { kind: "content-filter", category };
}

function errorText(message: object): string {
  if (!("errorMessage" in message) || typeof message.errorMessage !== "string") return "";
  return message.errorMessage.trim();
}

function filterFromText(text: string): ProviderTurnOutcome | undefined {
  const anthropic = ANTHROPIC_REFUSAL.exec(text);
  if (anthropic !== null) {
    const category = anthropic[1];
    return category === undefined || category.length === 0
      ? { kind: "content-filter" }
      : { kind: "content-filter", category };
  }
  if (OPENAI_FILTER_TEXTS.some((phrase) => text.includes(phrase)))
    return { kind: "content-filter" };
  const google = googleFilter(text);
  if (google !== undefined) return google;
  if (GOOGLE_FINISH_REASON.test(text)) return undefined;
  if (BEDROCK_FILTER_TEXTS.some((phrase) => text.includes(phrase)))
    return { kind: "content-filter" };
  if (OPENAI_CYBER_POLICY.test(text)) return { kind: "content-filter", category: "cyber_policy" };
  return undefined;
}

function googleFilter(text: string): ProviderTurnOutcome | undefined {
  const finish = GOOGLE_FINISH_REASON.exec(text);
  if (finish !== null) {
    const reason = finish[1];
    if (reason === undefined || !(GOOGLE_FILTER_REASONS[reason] || reason.startsWith("IMAGE_")))
      return undefined;
    return { kind: "content-filter", category: reason };
  }
  const blocked = GOOGLE_PROMPT_BLOCKED.exec(text) ?? GOOGLE_FILTERS_BLOCKED.exec(text);
  if (blocked === null) return undefined;
  const reason = blocked[1];
  return reason === undefined || reason.length === 0
    ? { kind: "content-filter" }
    : { kind: "content-filter", category: reason };
}

export function assistantText(message: unknown): string {
  if (typeof message !== "object" || message === null) return "";
  if (!("role" in message) || message.role !== "assistant" || !("content" in message)) return "";
  if (!Array.isArray(message.content)) return "";
  return message.content
    .map((block: unknown) =>
      typeof block === "object" &&
      block !== null &&
      "type" in block &&
      block.type === "text" &&
      "text" in block &&
      typeof block.text === "string"
        ? block.text
        : ""
    )
    .join("\n");
}

export function assistantRanTool(message: unknown): boolean {
  if (typeof message !== "object" || message === null) return false;
  if (!("role" in message) || message.role !== "assistant" || !("content" in message)) return false;
  if (!Array.isArray(message.content)) return false;
  return message.content.some(
    (block: unknown) =>
      typeof block === "object" &&
      block !== null &&
      "type" in block &&
      (block.type === "toolCall" || block.type === "tool_use")
  );
}

export function assistantRefusal(message: unknown): string | undefined {
  if (typeof message !== "object" || message === null) return undefined;
  if (!("stopReason" in message) || message.stopReason !== "error") return undefined;
  const worded =
    "errorMessage" in message && typeof message.errorMessage === "string"
      ? message.errorMessage
      : "";
  return worded === "" ? "error" : worded;
}
