import { appendFile } from "node:fs/promises";
import { join } from "node:path";
import { AgentRegistry, type ExtensionAPI } from "@oh-my-pi/pi-coding-agent";

export default function liveConversation(pi: ExtensionAPI): void {
  const session = (id: string) => {
    const live = AgentRegistry.global()
      .list()
      .find((ref) => ref.session?.sessionManager.getSessionId() === id)?.session;
    if (!live) throw new Error("No live conversation fixture session");
    return live;
  };
  pi.registerCommand("conversation-python", {
    description: "Run the native terminal Python path in this RPC session",
    handler: async (_args, ctx) => {
      await session(ctx.sessionManager.getSessionId()).executePython(
        'print("CONVERSATION-PYTHON-PRIVATE")',
        undefined,
        { excludeFromContext: false }
      );
      await ctx.sessionManager.ensureOnDisk();
    },
  });
  pi.registerCommand("conversation-developer", {
    description: "Queue a native synthetic developer follow-up",
    handler: async (_args, ctx) => {
      await session(ctx.sessionManager.getSessionId()).followUp(
        "CONVERSATION-DEVELOPER-PRIVATE. Reply with CONVERSATION-DEVELOPER-ACK only.",
        undefined,
        { synthetic: true }
      );
    },
  });
  pi.registerCommand("conversation-context", {
    description: "Send this local test's model context through the host extension API",
    handler: async (marker, ctx) => {
      for (const [customType, display, suffix] of [
        ["conversation-fixture", true, "VISIBLE"],
        ["conversation-fixture", false, "HIDDEN"],
        ["envoy-message", false, "ENVOY-HIDDEN"],
        ["legion-workspace-recreated", true, "WORKSPACE-NOTICE"],
        ["dispatch-ask-reminder", false, "ASK-REMINDER"],
      ] as const) {
        pi.sendMessage(
          { content: `${marker}-${suffix}`, customType, details: { localNotice: true }, display },
          { deliverAs: "nextTurn", triggerTurn: false }
        );
      }
      pi.appendEntry("experimental_context_notes", { text: `${marker}-NOTE`, version: 1 });
      // The file mention is resolved by the host from its isolated working directory.
      await Bun.write(join(ctx.cwd, "conversation-mention.txt"), `${marker}-FILE`);
    },
  });
  pi.registerTool({
    defaultInactive: true,
    description: "An inert tool used only to change the active roster",
    execute: async () => ({
      content: [{ text: "Unused fixture tool", type: "text" }],
      details: {},
    }),
    label: "Conversation extra",
    name: "conversation_extra",
    parameters: pi.zod.object({}),
  });
  pi.registerCommand("conversation-roster", {
    description: "Use the native active-tool roster update",
    handler: async (_args, ctx) => {
      await session(ctx.sessionManager.getSessionId()).setActiveToolPresentation(
        ["bash", "conversation_extra"],
        []
      );
    },
  });
  let request = 0;
  pi.on("context", async (event, ctx) => {
    // Synthetic Dispatch context has timestamp zero. Correlate what this request saw to
    // the host's own current input timestamp, without saving either message's content.
    request++;
    const input = event.messages.findLast(
      (message) => message.role === "user" && message.timestamp > 0
    );
    if (
      input?.role !== "user" ||
      !Array.isArray(input.content) ||
      !input.content.some(
        (part) => part.type === "text" && part.text.includes("@./conversation-mention.txt")
      ) ||
      !event.messages.some(
        (message) =>
          message.role === "user" &&
          Array.isArray(message.content) &&
          message.content.some(
            (part) => part.type === "text" && part.text.startsWith("<dispatch-first-skill>")
          )
      )
    ) {
      return;
    }
    const session = ctx.sessionManager.getSessionId();
    await appendFile(
      join(ctx.cwd, "conversation-dispatch-seen"),
      `${JSON.stringify({ request, session, turn: input.timestamp })}\n`,
      { mode: 0o600 }
    );
  });
}
