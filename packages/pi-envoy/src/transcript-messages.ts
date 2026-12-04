import type { AgentStreamEvent } from "@legion/pi-shared/agent-stream";
import { ANSWERS_SENT_ENTRY, isAnswersSent } from "./session-answers-context";

/** The branch record of the Dispatch instructions inserted in the main conversation. */
export const DISPATCH_FIRST_ENTRY = "envoy-dispatch-first";

function fields(value: unknown): Record<string, unknown> | undefined {
  return typeof value === "object" && value !== null
    ? (value as Record<string, unknown>)
    : undefined;
}

type ConversationPart =
  | { readonly type: "text"; readonly text: string }
  | { readonly type: "image" };
type ConversationContent = string | ConversationPart[] | undefined;

function text(value: unknown): string | undefined {
  return typeof value === "string" && value !== "" ? value : undefined;
}

function addText(parts: ConversationPart[], value: unknown): void {
  const words = text(value);
  if (words !== undefined) parts.push({ type: "text", text: words });
}

function addImages(parts: ConversationPart[], value: unknown): void {
  if (!Array.isArray(value)) return;
  for (const part of value) {
    if (fields(part)?.type === "image") parts.push({ type: "image" });
  }
}

/** Copy only conversation text and image placeholders, never the image data or other fields. */
function conversationContent(content: unknown): ConversationContent {
  if (!Array.isArray(content)) return text(content);
  const parts: ConversationPart[] = [];
  for (const raw of content) {
    const part = fields(raw);
    if (part?.type === "text") addText(parts, part.text);
    else if (part?.type === "image") parts.push({ type: "image" });
  }
  return parts;
}

function executionContent(message: Record<string, unknown>): ConversationPart[] {
  const parts: ConversationPart[] = [];
  const shell = message.role === "bashExecution";
  addText(parts, shell ? message.command : message.code);
  addText(parts, message.output);
  if (shell) addImages(parts, message.images);
  return parts;
}

function fileMentionContent(files: unknown): ConversationPart[] {
  const parts: ConversationPart[] = [];
  if (Array.isArray(files)) {
    for (const raw of files) {
      const file = fields(raw);
      if (file === undefined) continue;
      const path = text(file.path);
      if (path !== undefined) addText(parts, `@${path}`);
      addText(parts, file.content);
      if (fields(file.image)?.type === "image") parts.push({ type: "image" });
    }
  }
  if (parts.length === 0) addText(parts, "[file]");
  return parts;
}

export function transcriptEntryId(entry: unknown): string | undefined {
  return text(fields(entry)?.id);
}

function entryTime(entry: Record<string, unknown>): number {
  return typeof entry.timestamp === "string" ? Date.parse(entry.timestamp) : Number.NaN;
}

/** Visible Envoy cards use their existing sender and Dispatch message deduplication path. */
function isDisplayedEnvoyCard(message: Record<string, unknown>): boolean {
  return message.customType === "envoy-message" && message.display === true;
}

/** Host roles handled by the ordinary publisher, not the branch-event reader. */
export function ordinaryStreamMessage(raw: unknown): boolean {
  const message = fields(raw);
  if (message === undefined) return false;
  switch (message.role) {
    case "assistant":
    case "toolResult":
      return true;
    case "user":
      return message.attribution !== "agent" && message.synthetic !== true;
    case "custom":
      return isDisplayedEnvoyCard(message);
    default:
      return false;
  }
}

function customEventOrigin(message: Record<string, unknown>): string | undefined {
  if (isDisplayedEnvoyCard(message)) return undefined;
  switch (message.customType) {
    case "async-result":
      return "Oh My Pi background result";
    case "legion-workspace-recreated":
      return "Legion workspace notice";
    case "tool-roster-notice":
      return "Oh My Pi tool roster notice";
    case "envoy-message":
      // Dispatch already draws a stored delivery or the report it produced.
      return text(fields(message.details)?.dispatchMessageId) === undefined
        ? "Envoy notice"
        : undefined;
    case "dispatch-ask-reminder":
      return "Envoy Dispatch ask reminder";
    case "continue-reminder":
      return "Oh My Pi continued-turn reminder";
    case "irc:incoming":
      return text(fields(message.details)?.from) ?? "Oh My Pi IRC message";
    case "mid-run-todo-nudge":
      return "Oh My Pi mid-run todo nudge";
    case "eval-state-context":
      return "Oh My Pi eval state context";
    case "launch-completion":
      return "Oh My Pi launch completion";
    case "lsp-late-diagnostic":
      return "Oh My Pi LSP diagnostic";
    case "session-stop-continuation":
      return "Oh My Pi session-stop continuation";
    case "tool-call-loop-redirect":
      return "Oh My Pi tool-call loop redirect";
    case "skill-notice":
      return "Oh My Pi skill notice";
    case "session-persistence-error":
      return "Oh My Pi session persistence error";
    case "skill-prompt":
      return "Oh My Pi skill prompt";
    case "advisor":
      return "Oh My Pi advisor";
    case "autoresearch-resume":
      return "Oh My Pi autoresearch";
    case "chillax-notice":
      return "Oh My Pi chillax keyword";
    case "gemini-tool-call-reminder":
      return "Oh My Pi Gemini stream guard";
    case "goal-continuation":
    case "goal-mode-context":
      return "Oh My Pi goal mode";
    case "image-attachment":
      return "Oh My Pi image attachment notice";
    case "live-delegation":
      return "Oh My Pi live voice delegation";
    case "memory-recall":
    case "memory-recall-changes":
      return "Oh My Pi memory";
    case "model-fallback-notice":
      return "Oh My Pi turn recovery";
    case "orchestrate-notice":
      return "Oh My Pi orchestrate keyword";
    case "resolve-reminder":
      return "Oh My Pi preview resolution";
    case "session-transfer":
      return "Oh My Pi session transfer";
    case "settings-notice":
      return "Oh My Pi settings notice";
    case "thinking-loop-redirect":
      return "Oh My Pi thinking-loop redirect";
    case "todo-error-reminder":
      return "Oh My Pi todo error reminder";
    case "ttsr-injection":
      return "Oh My Pi time-traveling stream rules";
    case "workflow-notice":
      return "Oh My Pi workflowz keyword";
    case "xdev-mount-notice":
      return "Oh My Pi xdev mount notice";
    case "legion-phase-reminder":
      return "Legion phase reminder";
    case "legion-cyber-policy-retry":
      return "Legion cyber policy retry";
    case "legion-stall-restart":
      return "Legion stall restart";
    default:
      return "Oh My Pi plug-in or hook context";
  }
}

function customMessageContent(message: Record<string, unknown>): ConversationContent {
  // The bridge stores the sender's words separately from the model's escaped IRC envelope.
  if (message.customType === "irc:incoming") {
    const words = text(fields(message.details)?.message);
    if (words !== undefined) return words;
  }
  return conversationContent(message.content);
}

/** The host marks direct /skill: invocations with attribution "user" and stores the typed
 * prompt separately from the expanded skill. Older records have only the name and arguments. */
function typedSkillMessage(entry: Record<string, unknown>, message: Record<string, unknown>) {
  if (message.customType !== "skill-prompt" || message.attribution !== "user") return undefined;
  const id = transcriptEntryId(entry);
  const timestamp = entryTime(entry);
  if (id === undefined || !Number.isFinite(timestamp)) return undefined;

  const details = fields(message.details);
  let words = text(details?.prompt);
  if (words === undefined) {
    const name = text(details?.name);
    if (name === undefined) return undefined;
    const args = text(details?.args);
    words = args === undefined ? `/skill:${name}` : `/skill:${name} ${args}`;
  }
  const command = words;
  return {
    role: "user",
    streamId: `u:omp:${id}`,
    timestamp,
    ...(typeof message.tag === "string" && { tag: message.tag }),
    get content(): ConversationContent {
      const content = message.content;
      if (!Array.isArray(content)) return command;
      const parts: ConversationPart[] = [{ type: "text", text: command }];
      addImages(parts, content);
      return parts;
    },
  };
}

/** A host transcript entry with no ordinary stream frame. Use the journal entry's id both live
 * and after a process restart. Read the message text only when the publisher takes the row. */
function transcriptEvent(entry: Record<string, unknown>): AgentStreamEvent | undefined {
  let origin: string;
  let readContent: () => ConversationContent;
  switch (entry.type) {
    case "message": {
      const message = fields(entry.message);
      if (message === undefined) return undefined;
      switch (message.role) {
        case "developer":
          origin = "Oh My Pi developer context";
          readContent = () => conversationContent(message.content);
          break;
        case "hookMessage":
          origin = "Oh My Pi hook context";
          readContent = () => conversationContent(message.content);
          break;
        case "custom": {
          // Native migration keeps the entry id but changes the nested hook role to `custom`.
          const source = customEventOrigin(message);
          if (source === undefined) return undefined;
          origin = source;
          readContent = () => customMessageContent(message);
          break;
        }
        case "user":
          origin = "Oh My Pi generated input";
          readContent = () => conversationContent(message.content);
          break;
        case "bashExecution":
        case "pythonExecution":
          if (message.excludeFromContext) return undefined;
          origin =
            message.role === "bashExecution"
              ? "Oh My Pi shell execution"
              : "Oh My Pi Python execution";
          readContent = () => executionContent(message);
          break;
        case "fileMention":
          origin = "Oh My Pi file mention";
          readContent = () => fileMentionContent(message.files);
          break;
        default:
          return undefined;
      }
      break;
    }
    case "custom_message": {
      const source = customEventOrigin(entry);
      if (source === undefined) return undefined;
      origin = source;
      readContent = () => customMessageContent(entry);
      break;
    }
    case "branch_summary":
      if (typeof entry.summary !== "string" || entry.summary === "") return undefined;
      origin = "Oh My Pi branch summary";
      readContent = () => text(entry.summary);
      break;
    case "compaction":
      origin = "Oh My Pi compaction summary";
      readContent = () => text(entry.summary);
      break;
    case "custom":
      switch (entry.customType) {
        case DISPATCH_FIRST_ENTRY:
          origin = "Envoy Dispatch instructions";
          readContent = () => text(fields(entry.data)?.content);
          break;
        case ANSWERS_SENT_ENTRY: {
          const data = entry.data;
          if (!isAnswersSent(data)) return undefined;
          origin = "Envoy Dispatch answers context";
          readContent = () => data.blocks.join("\n\n");
          break;
        }
        case "date-cwd-reminder":
          origin = "Oh My Pi date and directory reminder";
          readContent = () => text(fields(entry.data)?.reminder);
          break;
        case "experimental_context_notes": {
          const data = fields(entry.data);
          if (data?.version !== 1 || typeof data.text !== "string" || data.text === "") {
            return undefined;
          }
          origin = "Oh My Pi context notes";
          readContent = () => text(data.text);
          break;
        }
        default:
          return undefined;
      }
      break;
    default:
      return undefined;
  }
  const id = transcriptEntryId(entry);
  // A queued execution can finish in one turn and enter the transcript in a later turn.
  const timestamp = entryTime(entry);
  if (id === undefined || !Number.isFinite(timestamp)) {
    return undefined;
  }
  // Dispatch-first has one wire row per conversation. The host still supplies its journal
  // identity and time, just as it does for other event rows.
  const event = {
    id:
      entry.type === "custom" && entry.customType === DISPATCH_FIRST_ENTRY
        ? "omp:dispatch-first"
        : `omp:${id}`,
    origin,
    role: "event",
    timestamp,
  } as const;
  return {
    ...event,
    get content(): ConversationContent {
      return readContent();
    },
  };
}

/** Project one journal record, sharing the ordinary message keys with live notifications. */
export function transcriptMessage(raw: unknown): unknown {
  const entry = fields(raw);
  if (entry === undefined) return undefined;
  const message = entry.type === "message" ? entry.message : undefined;
  if (ordinaryStreamMessage(message)) return message;
  const custom = entry.type === "custom_message" ? entry : fields(message);
  if (custom !== undefined && (entry.type === "custom_message" || custom.role === "custom")) {
    const typed = typedSkillMessage(entry, custom);
    if (typed !== undefined) return typed;
  }
  if (entry.type === "custom_message" && isDisplayedEnvoyCard(entry)) {
    const timestamp = entryTime(entry);
    if (!Number.isFinite(timestamp)) return undefined;
    return {
      customType: entry.customType,
      display: true,
      role: "custom",
      timestamp,
      ...(typeof entry.tag === "string" && { tag: entry.tag }),
      get content(): unknown {
        return entry.content;
      },
      get details(): unknown {
        return entry.details;
      },
    };
  }
  return transcriptEvent(entry);
}

/** Project the retained branch oldest first. Compaction may cut off the instructions marker,
 *  but it does not start a new conversation. Read only marker metadata before the cut. */
export function transcriptMessages(
  branch: readonly unknown[],
  live: readonly unknown[]
): { readonly messages: unknown[]; readonly hasDispatchFirst: boolean } {
  const messages: unknown[] = [];
  let hasDispatchFirst = false;
  for (let index = branch.length - 1; index >= 0; index -= 1) {
    const entry = fields(branch[index]);
    if (entry?.type === "reset_boundary") break;
    if (entry?.type !== "custom" || entry.customType !== DISPATCH_FIRST_ENTRY) continue;
    const marker = transcriptEvent(entry);
    if (marker === undefined) continue;
    if (index < branch.length - live.length) messages.push(marker);
    hasDispatchFirst = true;
    break;
  }
  for (const entry of live) {
    const message = transcriptMessage(entry);
    if (message !== undefined) messages.push(message);
  }
  return { hasDispatchFirst, messages };
}
