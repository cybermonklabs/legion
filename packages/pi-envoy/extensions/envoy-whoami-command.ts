import type { CommandContext, PiApi } from "@legion/pi-shared/pi-types";

export function registerEnvoyWhoamiCommand(
  api: Pick<PiApi, "registerCommand">,
  replyAddress: (context: CommandContext, liveSessionID: string) => Promise<string>
): void {
  api.registerCommand("whoami", {
    description: "Copy session ID",
    handler: async (_args, context: CommandContext) => {
      const sessionID = await replyAddress(context, context.sessionManager.getSessionId());
      if (sessionID === "") {
        context.ui.notify("No active session", "warning");
        return;
      }
      const copied = await copySessionID(sessionID);
      context.ui.notify(
        copied ? `Session ID copied: ${sessionID}` : `Could not copy session ID: ${sessionID}`,
        copied ? "info" : "warning"
      );
    },
  });
}

// Load the host's clipboard module only when copying, without evaluating the package index.
// Import failures count as failed copies too, so the command still shows the session ID.
// Oh My Pi's loader requires a string-literal specifier.
async function copySessionID(sessionID: string): Promise<boolean> {
  try {
    const { copyToClipboard } = await import("@oh-my-pi/pi-coding-agent/utils/clipboard");
    await copyToClipboard(sessionID);
    return true;
  } catch {
    return false;
  }
}
