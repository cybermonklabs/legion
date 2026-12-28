/// <reference path="./markdown.d.ts" />
import { DISPATCH_FIRST_MARKER, dispatchFirstContext } from "@legion/envoy-client/dispatch-first";
import { leadingText, userTextMessage } from "@legion/pi-shared/context-request";
import dispatchFirstSkill from "../../../skills/dispatch-first/SKILL.md" with { type: "text" };

export const DISPATCH_FIRST_CONTEXT = dispatchFirstContext(dispatchFirstSkill);

export function withDispatchFirst(
  messages: readonly unknown[],
  context: string
): unknown[] | undefined {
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
  if (leadingText(messages[index], "user")?.startsWith(DISPATCH_FIRST_MARKER) === true) {
    return undefined;
  }
  return [...messages.slice(0, index), userTextMessage(context), ...messages.slice(index)];
}
