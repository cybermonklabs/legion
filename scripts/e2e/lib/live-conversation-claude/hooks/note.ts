/// <reference path="../../../../../packages/claude-envoy/hooks/claude-mod.d.ts" />
import type { On } from "claude-code";

export function register(on: On): void {
  on("turn.start", async ($, event, next) => {
    if (!event.agentId && event.text.startsWith("CONVERSATION-CLAUDE-NOTE-PROBE")) {
      await $.session.append({
        message: {
          content: [{ text: "CONVERSATION-CLAUDE-PLUGIN-NOTE", type: "text" }],
          type: "user",
        },
      });
    }
    return await next(event);
  });
}
