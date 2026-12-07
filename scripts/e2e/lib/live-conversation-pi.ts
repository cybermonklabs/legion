import { appendFileSync } from "node:fs";
import { appendFile } from "node:fs/promises";
import { join } from "node:path";
import { type AgentRef, AgentRegistry } from "@oh-my-pi/pi-coding-agent";
import type { PiApi } from "../../../packages/pi-shared/src/pi-types";
import { claimEnvoyRole } from "../../../packages/pi-shared/src/role-claim-bridge";
import { CONTROLLER_START_TAG } from "../../../packages/pi-shared/src/startup-turn";
import {
  blocks,
  digest,
  fields,
  isPiModeKind,
  piCollabSender,
  piCustomKinds,
  piCustomWords,
  piInstructionMarker,
  piIrcSender,
  piModeEntry,
  piModeLog,
  piModePrefixChars,
  piModePrompts,
  piRawMarker,
  text,
  textContent,
} from "./live-conversation-runtime";

type FixtureSession = NonNullable<AgentRef["session"]> & {
  executePython(
    code: string,
    onChunk: ((chunk: string) => void) | undefined,
    options: { excludeFromContext: boolean }
  ): Promise<unknown>;
  followUp(prompt: string, images: undefined, options: { synthetic: boolean }): Promise<void>;
  getEnabledToolNames(): string[];
  getMountedXdevToolNames(): string[];
  setActiveToolPresentation(tools: string[], mounted: string[]): Promise<void>;
  setVibeModeState(state: { enabled: true } | undefined): void;
  subscribe(listener: (event: { type: string; message?: unknown }) => void): () => void;
};

export default function liveConversation(pi: PiApi): void {
  const session = (id: string) => {
    const live = AgentRegistry.global()
      .list()
      .find((ref) => ref.session?.sessionManager.getSessionId() === id)?.session;
    if (!live) throw new Error("No live conversation fixture session");
    return live as FixtureSession;
  };
  const modeBodies = new Map<string, string>();
  const modePrompts = new Set<string>(Object.values(piModePrompts));
  pi.on("session_start", async (_event, ctx) => {
    const id = ctx.sessionManager.getSessionId();
    const live = session(id);
    const log = join(ctx.cwd, piModeLog);
    live.subscribe((event) => {
      if (event.type !== "message_end" || live.sessionManager.getSessionId() !== id) return;
      const message = fields(event.message);
      const kind = message.role === "custom" ? message.customType : message.role;
      if (kind !== "user" && !isPiModeKind(kind)) return;
      const body = textContent(message.content);
      if (kind === "user" && !modePrompts.has(body)) return;
      const bodyDigest = digest(body);
      if (isPiModeKind(kind) && body !== "") modeBodies.set(body.trim(), bodyDigest);
      // This callback records host order before the journal's asynchronous writes.
      appendFileSync(
        log,
        `${JSON.stringify({
          bodyDigest,
          bodyLength: body.length,
          kind,
          prefixDigest: isPiModeKind(kind) ? digest(body.slice(0, piModePrefixChars)) : undefined,
          session: id,
          timestamp: message.timestamp,
        })}\n`,
        { mode: 0o600 }
      );
    });
  });
  pi.registerCommand("conversation-vibe", {
    description: "Set the native Vibe state of this isolated RPC session",
    handler: async (args, ctx) => {
      const mode = args.trim();
      if (mode !== "on" && mode !== "off") throw new Error("Expected Vibe on or off");
      session(ctx.sessionManager.getSessionId()).setVibeModeState(
        mode === "on" ? { enabled: true } : undefined
      );
    },
  });
  let modeTools: { live: FixtureSession; enabled: string[]; mounted: string[] } | undefined;
  pi.registerCommand("conversation-mode-tools", {
    description: "Pause or restore tools around the fixture's native mode prompts",
    handler: async (args, ctx) => {
      const live = session(ctx.sessionManager.getSessionId());
      const action = args.trim();
      if (action === "off" && modeTools === undefined) {
        const saved = {
          live,
          enabled: live.getEnabledToolNames(),
          mounted: live.getMountedXdevToolNames(),
        };
        // Prewalk asks the model to continue after each tool turn until it hands off.
        await live.setActiveToolPresentation([], []);
        modeTools = saved;
      } else if (action === "restore" && modeTools?.live === live) {
        await live.setActiveToolPresentation(modeTools.enabled, modeTools.mounted);
        modeTools = undefined;
      } else {
        throw new Error("Expected off, then restore, in the same fixture session");
      }
    },
  });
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
        await pi.sendMessage(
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
        await pi.sendMessage(message, { deliverAs: "nextTurn", triggerTurn: false });
      }
      await pi.sendMessage(
        {
          content: piInstructionMarker,
          customType: "instruction-section-notice",
          display: false,
        },
        { deliverAs: "nextTurn", triggerTurn: false }
      );
    },
  });
  pi.registerCommand("conversation-history-cards", {
    description: "Show visible Envoy cards through the native custom-message API, with no turn",
    handler: async (args, ctx) => {
      const [count, marker] = args.trim().split(/\s+/);
      const cards = Number(count);
      if (!Number.isSafeInteger(cards) || cards < 1 || !marker) {
        throw new Error("Expected a card count and a marker");
      }
      const { sessionManager } = ctx;
      const held = (content: string) => {
        const branch = sessionManager.getBranch?.();
        if (!branch) throw new Error("The host names no branch to find the cards in");
        return branch.some((entry) => {
          const card = fields(entry);
          return card.type === "custom_message" && card.content === content;
        });
      };
      for (let index = 1; index <= cards; index++) {
        const content = `${marker}-${index}`;
        // The card Envoy shows a delivery as, steered into the idle session without a turn. The
        // host can hand the send back before its branch holds the card.
        await pi.sendMessage(
          { content, customType: "envoy-message", display: true },
          { deliverAs: "steer", triggerTurn: false }
        );
        const deadline = Date.now() + 15000;
        while (!held(content)) {
          if (Date.now() > deadline) throw new Error(`The session did not hold card ${index}`);
          await Bun.sleep(10);
        }
      }
      await sessionManager.ensureOnDisk();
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
    if (input && textContent(input.content) === piModePrompts.disabled) {
      const bodyMatches = new Set<string>();
      let modeInputs = 0;
      let displayMetadataInputs = 0;
      for (const message of messages) {
        if (isPiModeKind(message.customType)) modeInputs++;
        if (message.customType === piModeEntry) displayMetadataInputs++;
        const body = textContent(message.content) || text(fields(message.data).text);
        for (const [admitted, bodyDigest] of modeBodies) {
          if (body.includes(admitted)) bodyMatches.add(bodyDigest);
        }
      }
      await appendFile(
        join(ctx.cwd, piModeLog),
        `${JSON.stringify({
          bodyMatches: [...bodyMatches],
          displayMetadataInputs,
          kind: "provider context",
          modeInputs,
          promptDigest: digest(piModePrompts.disabled),
          request,
          session: ctx.sessionManager.getSessionId(),
          timestamp: input.timestamp,
        })}\n`,
        { mode: 0o600 }
      );
    }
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
