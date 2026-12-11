/** The text of `message`'s first content block when `message` has `role` and that block has text:
 *  where `withDispatchFirst` and `withSessionAnswers` each look for a copy of their own, and how
 *  `withSessionAnswers` reads the host's own prompts. */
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

/** A context message as matching reads it: its role and timestamp, and a tool result's call id,
 *  since the tool results of one round can share a timestamp. `withSessionAnswers` finds by it
 *  the message each answers message sent follows, and `newInputMessages` the `pi.sendUserMessage`
 *  turn a recorded take names (`MessageTaken.message_key`). */
export function messageKey(message: unknown): string {
  if (typeof message !== "object" || message === null) return "";
  const role = "role" in message ? String(message.role) : "";
  const timestamp = "timestamp" in message ? String(message.timestamp) : "";
  const call = "toolCallId" in message ? `#${String(message.toolCallId)}` : "";
  return `${role}@${timestamp}${call}`;
}

/** A user message of one text block for `first` and one for each of `rest`, in order, stamped 0,
 *  as `withDispatchFirst` adds its skill (one block) and `withSessionAnswers` adds or rebuilds an
 *  answers message: a list and the sentence saying it replaces every earlier one, or the failure
 *  line alone. A message carries at least one block. */
export function userTextMessage(first: string, ...rest: readonly string[]): unknown {
  return {
    role: "user",
    content: [first, ...rest].map((text) => ({ type: "text", text })),
    timestamp: 0,
  };
}
