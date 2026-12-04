import { appendFile } from "node:fs/promises";
import { join } from "node:path";
import { type AgentRef, AgentRegistry } from "@oh-my-pi/pi-coding-agent";
import type { PiApi } from "../../../packages/pi-shared/src/pi-types";
import { claimEnvoyRole } from "../../../packages/pi-shared/src/role-claim-bridge";
import { CONTROLLER_START_TAG } from "../../../packages/pi-shared/src/startup-turn";
import {
  blocks,
  fields,
  piCollabSender,
  piCustomKinds,
  piCustomWords,
  piInstructionMarker,
  piIrcSender,
  piRawMarker,
  text,
} from "./live-conversation-runtime";

type FixtureSession = NonNullable<AgentRef["session"]> & {
  executePython(
    code: string,
    onChunk: ((chunk: string) => void) | undefined,
    options: { excludeFromContext: boolean }
  ): Promise<unknown>;
  followUp(prompt: string, images: undefined, options: { synthetic: boolean }): Promise<void>;
  setActiveToolPresentation(tools: string[], mounted: string[]): Promise<void>;
};

export default function liveConversation(pi: PiApi): void {
  const session = (id: string) => {
    const live = AgentRegistry.global()
      .list()
      .find((ref) => ref.session?.sessionManager.getSessionId() === id)?.session;
    if (!live) throw new Error("No live conversation fixture session");
    return live as FixtureSession;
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
  pi.registerCommand("conversation-claim", {
    description: "Make this fixture session Legion-managed through Envoy's role claim",
    handler: async (_args, ctx) => {
      await claimEnvoyRole(ctx.sessionManager.getSessionId(), "conversation-fixture");
      await ctx.sessionManager.ensureOnDisk();
    },
  });
  pi.registerCommand("conversation-typed", {
    description: "Submit a person prompt through the native typed-input API",
    handler: async (prompt) => {
      const result = await pi.sendUserInput?.(prompt, { origin: "outside" });
      if (result?.handled !== "prompt") throw new Error("Pi did not run the typed fixture prompt");
    },
  });
  pi.registerCommand("conversation-controller-start", {
    description: "Submit a tagged controller turn through the native typed-input API",
    handler: async (prompt) => {
      const result = await pi.sendUserInput?.(prompt, { tag: CONTROLLER_START_TAG });
      if (result?.handled !== "prompt")
        throw new Error("Pi did not run the tagged controller turn");
    },
  });
  pi.registerCommand("conversation-custom-events", {
    description: "Send the fixture's recorded kinds through the native custom-message API",
    handler: async () => {
      for (const customType of piCustomKinds) {
        const words = piCustomWords(customType);
        const rawFixture = `${piRawMarker}${customType}`;
        const message = {
          attribution: customType === "collab-prompt" ? ("user" as const) : ("agent" as const),
          content:
            customType === "irc:incoming"
              ? `<irc>\nIncoming IRC message from agent \`${piIrcSender}\`:\n\n${words[0]}\n</irc>`
              : words.map((text) => ({ text, type: "text" as const })),
          customType,
          details:
            customType === "irc:incoming"
              ? { from: piIrcSender, message: words[0], id: rawFixture }
              : customType === "collab-prompt"
                ? { from: piCollabSender, rawFixture }
                : { rawFixture },
          display: customType === "irc:incoming" || customType === "collab-prompt",
        };
        pi.sendMessage(message, { deliverAs: "nextTurn", triggerTurn: false });
      }
      pi.sendMessage(
        {
          content: piInstructionMarker,
          customType: "instruction-section-notice",
          display: false,
        },
        { deliverAs: "nextTurn", triggerTurn: false }
      );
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
    const messages = event.messages.map(fields);
    const input = messages.findLast(
      (message) =>
        message.role === "user" && typeof message.timestamp === "number" && message.timestamp > 0
    );
    if (
      !input ||
      !blocks(input.content).some(
        (part) => part.type === "text" && text(part.text).includes("@./conversation-mention.txt")
      )
    ) {
      return;
    }
    const context = messages
      .filter((message) => message.role === "user" && message.timestamp === 0)
      .flatMap((message) => blocks(message.content))
      .find((part) => part.type === "text" && text(part.text).startsWith("<dispatch-first-skill>"));
    if (!context) return;
    const bodyDigest = new Bun.CryptoHasher("sha256").update(text(context.text)).digest("hex");
    const session = ctx.sessionManager.getSessionId();
    await appendFile(
      join(ctx.cwd, "conversation-dispatch-seen"),
      `${JSON.stringify({ bodyDigest, request, session, turn: input.timestamp })}\n`,
      { mode: 0o600 }
    );
  });
}
