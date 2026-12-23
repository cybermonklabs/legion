import { DISPATCH_FIRST_MARKER } from "@legion/envoy-client/dispatch-first";
import {
  isPerRequestMessage,
  leadingText,
  userTextMessage,
} from "@legion/pi-shared/context-request";

export function withDispatchFirst(
  messages: readonly unknown[],
  context: string
): unknown[] | undefined {
  const index = dispatchFirstPosition(messages);
  if (leadingText(messages[index], "user")?.startsWith(DISPATCH_FIRST_MARKER) === true) {
    return undefined;
  }
  return [...messages.slice(0, index), userTextMessage(context), ...messages.slice(index)];
}

export function withoutDispatchFirst(messages: readonly unknown[]): unknown[] | undefined {
  const index = dispatchFirstPosition(messages);
  let end = index;
  while (
    isPerRequestMessage(messages[end]) &&
    leadingText(messages[end], "user")?.startsWith(DISPATCH_FIRST_MARKER) === true
  ) {
    end += 1;
  }
  return end === index ? undefined : [...messages.slice(0, index), ...messages.slice(end)];
}

function dispatchFirstPosition(messages: readonly unknown[]): number {
  let index = 0;
  for (const message of messages) {
    const summary =
      typeof message === "object" &&
      message !== null &&
      "role" in message &&
      message.role === "compactionSummary";
    if (!summary) break;
    index += 1;
  }
  return index;
}
