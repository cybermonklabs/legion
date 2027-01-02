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
