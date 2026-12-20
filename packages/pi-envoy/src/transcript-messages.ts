import { AGENT_STREAM_LIMITS, capAgentStreamText } from "@legion/contracts";
import {
  type AgentStreamEvent,
  failedReplyEvent,
  failedReplyEventId,
} from "@legion/pi-shared/agent-stream";
import type { SessionContext } from "@legion/pi-shared/pi-types";
import { CONTROLLER_START_TAG } from "@legion/pi-shared/startup-turn";
import { ANSWERS_SENT_ENTRY, isAnswersSent } from "./session-answers-context";

/** The branch record of the Dispatch instructions inserted in the main conversation. */
export const DISPATCH_FIRST_ENTRY = "envoy-dispatch-first";

/** Transcript-only metadata for the two inputs that Oh My Pi does not journal as messages. */
export const RUNTIME_CONTEXT_ENTRY = "envoy-runtime-context";

const SYSTEM_PROMPT_CHANGE = "system-prompt-change";

type RuntimeContextKind = "prewalk-plan" | "vibe-mode-context";

interface RuntimeContextRecord {
  readonly kind: RuntimeContextKind;
  readonly text: string;
  /** The preceding host message's fingerprint, only when its journal write is still pending. */
  readonly after?: string;
}

export const USER_TURN_ORIGIN_ENTRY = "envoy-user-turn-origin";
export type LegionTurnOrigin = "legion-controller" | "legion-daemon";
export type UserTurnOrigin = LegionTurnOrigin | "interactive" | "dispatch" | "rpc" | "ordinary";

export interface UserTurnOriginRecord {
  readonly message_entry_id: string;
  readonly origin: UserTurnOrigin;
}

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

function runtimeContextKind(kind: unknown): kind is RuntimeContextKind {
  return kind === "prewalk-plan" || kind === "vibe-mode-context";
}

export function nativeRuntimeContext(raw: unknown): RuntimeContextRecord | undefined {
  const message = fields(raw);
  if (
    message?.role !== "custom" ||
    !runtimeContextKind(message.customType) ||
    message.attribution !== "agent" ||
    message.display !== false ||
    typeof message.content !== "string" ||
    message.content === ""
  ) {
    return undefined;
  }
  return {
    kind: message.customType,
    text: capAgentStreamText(message.content, AGENT_STREAM_LIMITS.partChars),
  };
}

function runtimeContextRecord(entry: Record<string, unknown>): RuntimeContextRecord | undefined {
  if (entry.type !== "custom" || entry.customType !== RUNTIME_CONTEXT_ENTRY) return undefined;
  const data = fields(entry.data);
  if (
    data === undefined ||
    !runtimeContextKind(data.kind) ||
    typeof data.text !== "string" ||
    data.text === ""
  ) {
    return undefined;
  }
  const { after, kind, text } = data;
  return { kind, text, ...(typeof after === "string" && { after }) };
}

/** Join a native notification to its host journal entry without recording the message's data.
 * Use the host's timestamp as identity, not as order. Custom entries store that same timestamp
 * in ISO form. Assistant content can differ on the display and persistence paths. */
export function nativeMessageFingerprint(raw: unknown): string | undefined {
  const message = fields(raw);
  if (message === undefined) return undefined;
  return messageFingerprint(message, message.role, message.timestamp);
}

function messageFingerprint(
  message: Record<string, unknown>,
  role: unknown,
  timestamp: unknown
): string | undefined {
  if (!Number.isFinite(timestamp)) return undefined;
  let identity: unknown[];
  switch (role) {
    case "assistant":
      identity = [message.provider, message.model, message.responseId, message.stopReason];
      break;
    case "toolResult":
      identity = [message.toolCallId, message.toolName];
      break;
    case "custom":
    case "hookMessage": {
      const { customType, tag } = message;
      // The prompt change notice is matched without reading the prompt it quotes.
      const content = customType === SYSTEM_PROMPT_CHANGE ? undefined : message.content;
      identity = [customType, content, tag];
      break;
    }
    case "user":
    case "developer":
      identity = [message.attribution ?? "user", message.content, message.tag];
      break;
    case "fileMention":
      identity = [];
      break;
    default:
      return undefined;
  }
  return Bun.hash(
    JSON.stringify([role === "hookMessage" ? "custom" : role, timestamp, ...identity])
  ).toString(16);
}

export function journalMessageFingerprint(raw: unknown): string | undefined {
  const entry = fields(raw);
  if (entry?.type === "message") return nativeMessageFingerprint(entry.message);
  if (entry?.type !== "custom_message") return undefined;
  return messageFingerprint(entry, "custom", entryTime(entry));
}

/** The host commits ordinary message ends on its own queue. If a runtime note was appended before
 * its predecessor committed, project it just after that predecessor. For a growing branch, do not
 * expose the unsettled suffix before its predecessor arrives. Replay uses the physical position if
 * the host never wrote the predecessor, for example a dropped error response. The returned end
 * is the first uninspected physical index, regardless of the visible order. */
export function runtimeTranscriptOrder(
  branch: readonly unknown[],
  start: number,
  settled: boolean
): { readonly entries: readonly unknown[]; readonly end: number } | undefined {
  let first = -1;
  let waiting: Map<string, number[]> | undefined;
  let placements: Map<number, number[]> | undefined;
  let moved: Set<number> | undefined;
  for (let index = start; index < branch.length; index += 1) {
    const raw = branch[index];
    const entry = fields(raw);
    const after = entry === undefined ? undefined : runtimeContextRecord(entry)?.after;
    if (after !== undefined) {
      if (first === -1) first = index;
      waiting ??= new Map();
      const notes = waiting.get(after);
      if (notes === undefined) waiting.set(after, [index]);
      else notes.push(index);
    } else if (waiting !== undefined && waiting.size > 0) {
      const key = journalMessageFingerprint(raw);
      if (key === undefined) continue;
      const notes = waiting.get(key);
      if (notes === undefined) continue;
      waiting.delete(key);
      placements ??= new Map();
      placements.set(index, notes);
      moved ??= new Set();
      for (const note of notes) moved.add(note);
    }
  }
  if (first === -1) return undefined;
  if (!settled && waiting !== undefined && waiting.size > 0) {
    return { entries: branch.slice(start, first), end: first };
  }
  if (placements === undefined) return undefined;
  const entries = branch.slice(start, first);
  for (let index = first; index < branch.length; index += 1) {
    if (!moved?.has(index)) entries.push(branch[index]);
    const notes = placements.get(index);
    if (notes !== undefined) {
      for (const note of notes) entries.push(branch[note]);
    }
  }
  return { entries, end: branch.length };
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

export interface NativeUserTurn {
  readonly role: "user" | "custom";
  /** The host's stamp; a turn with none stands a millisecond after the row before it. */
  readonly timestamp?: unknown;
  readonly content: unknown;
  readonly tag?: string;
}

function isTypedSkill(message: Record<string, unknown>): boolean {
  return message.customType === "skill-prompt" && message.attribution === "user";
}

/** An actual user message, not the host's synthetic or agent-attributed context. */
export function nativeUserTurn(message: unknown): message is NativeUserTurn {
  const value = fields(message);
  return (
    (value?.role === "user" && ordinaryStreamMessage(value)) ||
    (value?.role === "custom" && isTypedSkill(value))
  );
}

export function isControllerStartTurn(turn: NativeUserTurn): boolean {
  return turn.role === "user" && turn.tag === CONTROLLER_START_TAG;
}

export function journalUserTurn(raw: unknown): NativeUserTurn | undefined {
  const entry = fields(raw);
  if (entry?.type === "message" && nativeUserTurn(entry.message)) return entry.message;
  if (entry?.type !== "custom_message" || !isTypedSkill(entry)) return undefined;
  const timestamp = entryTime(entry);
  if (!Number.isFinite(timestamp)) return undefined;
  return {
    role: "custom",
    timestamp,
    content: entry.content,
    ...(typeof entry.tag === "string" && { tag: entry.tag }),
  };
}

function userTurnKey(message: NativeUserTurn): string {
  const tag = typeof message.tag === "string" ? message.tag : "";
  return `${message.role}:${String(message.timestamp)}:${tag}`;
}

/** Join notifications to committed records by the host's message timestamp and optional tag.
 * The durable key is the entry id, which survives branch moves and detached notifications. */
export class UserTurnOrigins {
  readonly #written = new Map<string, UserTurnOrigin>();
  readonly #observed = new Map<string, { origin: UserTurnOrigin; bound: boolean }>();
  #historicalTerminalTurns: Set<string> | undefined;

  restore(entries: readonly unknown[], managedTerminal: boolean): void {
    // The watcher can see a new terminal turn before its notifications arrive. Treat it as
    // interactive by default, but leave the origin of already loaded turns as recorded.
    const historical =
      managedTerminal && this.#historicalTerminalTurns === undefined
        ? new Set<string>()
        : undefined;
    this.#historicalTerminalTurns ??= historical;
    this.#written.clear();
    for (const raw of entries) {
      const entry = fields(raw);
      if (historical !== undefined && journalUserTurn(entry) !== undefined) {
        const id = transcriptEntryId(entry);
        if (id !== undefined) historical.add(id);
      }
      if (entry?.type !== "custom" || entry.customType !== USER_TURN_ORIGIN_ENTRY) continue;
      const data = fields(entry.data);
      const origin = data?.origin;
      if (
        typeof data?.message_entry_id === "string" &&
        (origin === "legion-daemon" ||
          origin === "interactive" ||
          origin === "dispatch" ||
          origin === "rpc" ||
          origin === "ordinary")
      ) {
        this.#written.set(data.message_entry_id, origin);
      }
    }
  }

  observe(message: NativeUserTurn, origin: UserTurnOrigin): void {
    const key = userTurnKey(message);
    const previous = this.#observed.get(key);
    if (previous === undefined) this.#observed.set(key, { origin, bound: false });
    else if (origin === "dispatch") previous.origin = origin;
  }

  finish(message: NativeUserTurn): void {
    this.#observed.delete(userTurnKey(message));
  }

  bindIfCommitted(
    message: NativeUserTurn,
    readBranch: () => readonly unknown[],
    write: (data: UserTurnOriginRecord) => void
  ): boolean {
    const key = userTurnKey(message);
    const observed = this.#observed.get(key);
    if (observed === undefined || observed.bound) return true;
    const entry = readBranch().findLast((raw) => {
      const turn = journalUserTurn(raw);
      return turn !== undefined && userTurnKey(turn) === key;
    });
    if (entry === undefined) return false;
    this.originOf(entry, message, write, observed.origin === "dispatch");
    return true;
  }

  originOf(
    entry: unknown,
    message: NativeUserTurn,
    write: (data: UserTurnOriginRecord) => void,
    dispatch: boolean
  ): UserTurnOrigin | undefined {
    const id = transcriptEntryId(entry);
    if (id === undefined) return dispatch ? "dispatch" : undefined;
    const observed =
      this.#observed.size === 0 ? undefined : this.#observed.get(userTurnKey(message));
    if (observed !== undefined) observed.bound = true;
    const existing = this.#written.get(id);
    // The controller tag is already durable; it needs no second journal record.
    if (!dispatch && existing !== "dispatch" && isControllerStartTurn(message)) {
      return "legion-controller";
    }
    if (existing !== undefined) return dispatch ? "dispatch" : existing;
    const newTerminalTurn =
      this.#historicalTerminalTurns !== undefined && !this.#historicalTerminalTurns.has(id);
    if (observed === undefined && !newTerminalTurn) return dispatch ? "dispatch" : undefined;
    const origin = dispatch ? "dispatch" : (observed?.origin ?? "interactive");
    write({ message_entry_id: id, origin });
    this.#written.set(id, origin);
    return origin;
  }
}

function legionTurn(
  entry: unknown,
  message: NativeUserTurn,
  origin: LegionTurnOrigin
): AgentStreamEvent | undefined {
  const id = transcriptEntryId(entry);
  if (id === undefined) return undefined;
  return {
    id: `omp:${id}`,
    origin: origin === "legion-controller" ? "Legion controller" : "Legion daemon",
    role: "event",
    timestamp: typeof message.timestamp === "number" ? message.timestamp : undefined,
    get content(): ConversationContent {
      return conversationContent(message.content);
    },
  };
}

function customEventOrigin(message: Record<string, unknown>): string | undefined {
  if (isDisplayedEnvoyCard(message)) return undefined;
  switch (message.customType) {
    case "instruction-section-notice":
      // The host copies changed sections of its base system prompt into this notice.
      return undefined;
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
    case "collab-prompt":
      return text(fields(message.details)?.from) ?? "Oh My Pi collaborator";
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
    case "legion-watched-workflows":
      return "Legion watched workflows";
    case "additional-tools":
    case "anthropic-usage-wrap-up":
    case "autolearn-nudge":
    case "background-tan-dispatch":
    case "checkpoint-active-reminder":
    case "collab-entry-too-large":
    case "eager-task-prelude":
    case "eager-todo-prelude":
    case "eval-prelude-notice":
    case "experimental-context-notes-reminder":
    case "goal-budget-limit":
    case "image-attachment-description":
    case "interrupted-thinking":
    case "per-call-model-notice":
    case "plan-mode-context":
    case "plan-mode-reference":
    case "plan-yolo-handoff":
    case "prewalk-checklist":
    case "prewalk-continue":
    case "prewalk-plan":
    case "session-agent-notice":
    case "skillful-notice":
    case "streaming-edit-recovery":
    case SYSTEM_PROMPT_CHANGE:
    case "task-agent-notice":
    case "unavailable-custom-tools":
    case "vibe-mode-context":
    case "video-attachment":
      return "Oh My Pi runtime";
    default:
      return "Oh My Pi plug-in or hook context";
  }
}

function customMessageContent(message: Record<string, unknown>): ConversationContent {
  const { customType } = message;
  if (customType === SYSTEM_PROMPT_CHANGE) return "The system prompt changed.";
  if (customType === "additional-tools") {
    const tools = fields(message.details)?.tools;
    if (!Array.isArray(tools)) return undefined;
    const names: string[] = [];
    for (const tool of tools) {
      const name = text(fields(tool)?.name);
      if (name !== undefined) names.push(name);
    }
    return names.length === 0 ? undefined : `Added tools: ${names.join(", ")}.`;
  }
  // The bridge stores the sender's words separately from the model's escaped IRC envelope.
  if (customType === "irc:incoming") {
    const words = text(fields(message.details)?.message);
    if (words !== undefined) return words;
  }
  return conversationContent(message.content);
}

/** The host marks direct /skill: invocations with attribution "user" and stores the typed
 * prompt separately from the expanded skill. Older records have only the name and arguments. */
function typedSkillMessage(entry: Record<string, unknown>, message: Record<string, unknown>) {
  if (!isTypedSkill(message)) return undefined;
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
    role: "user" as const,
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
        case RUNTIME_CONTEXT_ENTRY: {
          const data = runtimeContextRecord(entry);
          if (data === undefined) return undefined;
          origin = "Oh My Pi runtime";
          readContent = () => capAgentStreamText(data.text, AGENT_STREAM_LIMITS.partChars);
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
    ...(entry.type === "compaction" && { eventKind: "compaction" as const }),
  } as const;
  return {
    ...event,
    get content(): ConversationContent {
      return readContent();
    },
  };
}

/** `details.kind` of the empty `branch_summary` Oh My Pi writes where it moves the branch past an
 *  entry it drops (`DISCARDED_ENTRY_BRANCH_MARKER`, `session/session-manager.ts:300` at the pinned
 *  tag), and `customType` of the record a stamp of entries it already wrote appends
 *  (`ENTRY_PATCH_CUSTOM_TYPE`, `packages/utils/src/entry-patches.ts:37`). */
const DISCARDED_ENTRY_MARKER = "discarded-entry-branch";
const ENTRY_PATCH = "entry_patch";

/** The entry `id` names, or undefined where none can be read: the host refuses to read one behind
 *  the newest compaction's cut while that part of the session is not loaded (`getEntry`,
 *  `session/session-manager.ts:11133-11137`), and the live view then leaves its row as it stands. */
function readEntry(
  entryOf: ((id: string) => unknown) | undefined,
  id: string
): Record<string, unknown> | undefined {
  try {
    return fields(entryOf?.(id));
  } catch {
    return undefined;
  }
}

/** The entry the release took off the branch at `raw`, where `raw` is the marker it writes for
 *  that: an empty `branch_summary` from that entry's own parent whose `details` name it
 *  (`discardEntryDurably`, `session/session-manager.ts:11434-11457`, its marker
 *  `branchWithSummary`, `:11501-11518`, at the pinned tag). */
export function discardedEntryId(raw: unknown): string | undefined {
  const entry = fields(raw);
  const details = fields(entry?.details);
  return entry?.type === "branch_summary" && details?.kind === DISCARDED_ENTRY_MARKER
    ? text(details.discardedEntryId)
    : undefined;
}

/**
 * The failed reply Oh My Pi took off the branch at `entry`, where `entry` is the marker it writes
 * for that (`discardedEntryId`), and the reply's entry stays in the session's storage. The release
 * does so to a held call it retries on another route (`#dropRefusedTurn`,
 * `session/turn-recovery.ts:3270-3301`), sends no event of it, and its terminal keeps the reply
 * and its `Error:` line in the session that ran it: the line, pinned in a banner at the reply's
 * end, goes back inline as the retry starts, and the retry takes out only the calls' synthetic
 * cards (`modes/controllers/event-controller.ts:2215-2236`, `:1414-1422`, `:3089-3104`). So the
 * view keeps the reply, read from the entry the marker names, where the live view showed it.
 */
function droppedReply(
  entry: Record<string, unknown>,
  entryOf: ((id: string) => unknown) | undefined
): unknown {
  const id = discardedEntryId(entry);
  const dropped = id === undefined ? undefined : readEntry(entryOf, id);
  if (dropped?.type !== "message" || dropped.parentId !== entry.parentId) return undefined;
  return failedReplyEvent(dropped.message) === undefined ? undefined : dropped.message;
}

/** A failed reply whose retry a record settled, with the notice its failure shows now. */
export interface RetriedReplyEvent {
  /** The notice's id (`failedReplyEventId`). */
  readonly id: string;
  /** Undefined where Oh My Pi now shows no line for the attempt. */
  readonly event: AgentStreamEvent | undefined;
}

/**
 * Each failed reply a retry saga settled at `entry`, where `entry` is the record the saga writes as
 * it stamps each attempt it retried, recovered or superseded (`#markPendingRetryErrors` and
 * `#writeRecoveryStamps`, `session/turn-recovery.ts:1839-1898`, `:1955-1960`; `patchEntries`,
 * `session/session-manager.ts:10921-10990`, at the pinned tag). The live view revises each notice by
 * it (`AgentStreamPublisher.reviseEvent`), as the terminal draws each attempt again when the saga
 * ends (`event-controller.ts:3168-3179`). This record, not the saga's `auto_retry_end`, is the
 * signal: `patchEntries` appends it as it sets the stamp, before the saga emits that event
 * (`turn-recovery.ts:1697-1708`), and it is the one a later read of the session finds too. A replay
 * reads the stamp on the reply's own entry, where the release sets it.
 */
export function retriedReplyEvents(
  raw: unknown,
  entryOf: (id: string) => unknown
): RetriedReplyEvent[] {
  const entry = fields(raw);
  const patches =
    entry?.type === "custom" && entry.customType === ENTRY_PATCH
      ? fields(entry.data)?.patches
      : undefined;
  if (!Array.isArray(patches)) return [];
  return patches.flatMap((item) => {
    const patch = fields(item);
    const retryRecovery = fields(patch?.message)?.retryRecovery;
    const entryId = text(patch?.entryId);
    const target =
      retryRecovery === undefined || entryId === undefined
        ? undefined
        : readEntry(entryOf, entryId);
    const message = target?.type === "message" ? fields(target.message) : undefined;
    const id = failedReplyEventId(message);
    return message === undefined || id === undefined
      ? []
      : [{ event: failedReplyEvent({ ...message, retryRecovery }), id }];
  });
}
/** Project one journal record, sharing the ordinary message keys with live notifications.
 *  `entryOf` reads any entry of the session, one off the branch included. */
export function transcriptMessage(
  raw: unknown,
  legionOrigin?: LegionTurnOrigin,
  entryOf?: (id: string) => unknown
): unknown {
  const entry = fields(raw);
  if (entry === undefined) return undefined;
  const message = entry.type === "message" ? entry.message : undefined;
  if (ordinaryStreamMessage(message)) {
    return legionOrigin !== undefined && nativeUserTurn(message)
      ? legionTurn(entry, message, legionOrigin)
      : message;
  }
  const custom = entry.type === "custom_message" ? entry : fields(message);
  if (custom !== undefined && (entry.type === "custom_message" || custom.role === "custom")) {
    const typed = typedSkillMessage(entry, custom);
    if (typed !== undefined) {
      return legionOrigin === undefined ? typed : legionTurn(entry, typed, legionOrigin);
    }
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
  return droppedReply(entry, entryOf) ?? transcriptEvent(entry);
}

/** Project the retained branch oldest first, each failed reply followed by the notice of its
 *  failure (`failedReplyEvent`), as the live view records it, in the words the newest retry stamp
 *  of the reply gives where `entryOf` is given (`retriedReplyEvents`): a transcript read from the
 *  storage, as a subagent's own page reads it, holds that stamp only in its record, where a loaded
 *  session holds it on the reply too. Compaction may cut off the instructions marker, but it does
 *  not start a new conversation. Read only marker metadata before the cut. `entryOf` reads any
 *  entry of the session (`transcriptMessage`). */
export function transcriptMessages(
  branch: readonly unknown[],
  live: readonly unknown[],
  legionOriginOf?: (entry: unknown) => LegionTurnOrigin | undefined,
  entryOf?: (id: string) => unknown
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
  const ordered = runtimeTranscriptOrder(live, 0, true)?.entries ?? live;
  const retried = new Map<string, AgentStreamEvent | undefined>();
  if (entryOf !== undefined) {
    for (const entry of ordered) {
      for (const { event, id } of retriedReplyEvents(entry, entryOf)) retried.set(id, event);
    }
  }
  for (const entry of ordered) {
    const message = transcriptMessage(entry, legionOriginOf?.(entry), entryOf);
    if (message === undefined) continue;
    messages.push(message);
    const id = retried.size === 0 ? undefined : failedReplyEventId(message);
    const ending =
      id !== undefined && retried.has(id) ? retried.get(id) : failedReplyEvent(message);
    if (ending !== undefined) messages.push(ending);
  }
  return { hasDispatchFirst, messages };
}

type SessionManager = SessionContext["sessionManager"];

export interface TranscriptBranchPosition {
  leaf: string | null | undefined;
  readonly historyStart: number;
  readonly resetId: string | undefined;
}

export interface TranscriptBranchRebuild {
  readonly kind: "initial" | "reset" | "navigation";
  readonly branch: readonly unknown[];
  readonly position: TranscriptBranchPosition;
}

type TranscriptBranchDecision =
  | TranscriptBranchRebuild
  | { readonly kind: "continued"; readonly leaf: TranscriptBranchPosition["leaf"] }
  | undefined;

export const AGENT_STREAM_BRANCH_ENTRY = "envoy-stream-branch";

/** A `/clear` cuts the current branch even when a later compaction points farther back. */
export function transcriptHistoryStart(branch: readonly unknown[]): number {
  return branch.findLastIndex((entry) => fields(entry)?.type === "reset_boundary") + 1;
}

function transcriptResetId(branch: readonly unknown[], start: number): string | undefined {
  const id = transcriptEntryId(branch[start - 1]);
  return id === undefined ? undefined : `reset:${id}`;
}

/** Read only extension metadata after the latest reset; a marker before it is abandoned. */
export function transcriptBranchId(branch: readonly unknown[], start: number): string | undefined {
  for (let index = branch.length - 1; index >= start; index -= 1) {
    const entry = fields(branch[index]);
    if (entry?.type !== "custom" || entry.customType !== AGENT_STREAM_BRANCH_ENTRY) continue;
    const id = fields(entry.data)?.id;
    if (typeof id === "string") return `branch:${id}`;
  }
  return undefined;
}

/** Identify a compaction's hidden records without reading cold message bodies. */
export function transcriptMayHaveHistory(
  branch: readonly unknown[],
  start: number,
  end: number
): boolean {
  for (let index = start; index < end; index += 1) {
    const entry = fields(branch[index]);
    if (
      entry?.type === "message" ||
      entry?.type === "custom_message" ||
      entry?.type === "compaction" ||
      entry?.type === "branch_summary"
    )
      return true;
    if (
      entry?.type === "custom" &&
      (entry.customType === RUNTIME_CONTEXT_ENTRY ||
        entry.customType === DISPATCH_FIRST_ENTRY ||
        entry.customType === ANSWERS_SENT_ENTRY ||
        entry.customType === "date-cwd-reminder" ||
        entry.customType === "experimental_context_notes")
    ) {
      return true;
    }
  }
  return false;
}

export function transcriptBranchLeaf(branch: readonly unknown[]): string | null | undefined {
  if (branch.length === 0) return null;
  return transcriptEntryId(branch.at(-1));
}

/** Inspect only entries appended since the last observation. */
function transcriptContinues(
  manager: SessionManager,
  previous: string | null,
  leaf: string | null
): boolean {
  for (let id = leaf; id !== previous; ) {
    if (id === null) return false;
    const entry = fields(manager.getEntry?.(id));
    if (entry?.type === "reset_boundary") return false;
    const parent = entry?.parentId;
    if (typeof parent !== "string" && parent !== null) return false;
    id = parent;
  }
  return true;
}

/** Older hosts expose only the branch. Walk its metadata backward to the old leaf or a reset. */
function branchContinues(branch: readonly unknown[], previous: string | null): boolean {
  for (let index = branch.length - 1; index >= 0; index -= 1) {
    const entry = fields(branch[index]);
    if (entry?.id === previous) return true;
    if (entry?.type === "reset_boundary") return false;
  }
  return previous === null;
}

/** Classify the branch without touching message bodies or changing the observed position. */
export function transcriptBranchDecision(
  manager: SessionManager,
  previous: TranscriptBranchPosition | undefined,
  knownBranch?: readonly unknown[],
  navigated = false
): TranscriptBranchDecision {
  const nativeLeaf = manager.getLeafId?.();
  const previousLeaf = previous?.leaf;
  const hasAncestry =
    nativeLeaf !== undefined && previousLeaf !== undefined && manager.getEntry !== undefined;
  if (nativeLeaf !== undefined && nativeLeaf === previousLeaf) return undefined;
  if (!navigated && hasAncestry && transcriptContinues(manager, previousLeaf, nativeLeaf)) {
    return { kind: "continued", leaf: nativeLeaf };
  }
  const branch = knownBranch ?? manager.getBranch?.() ?? [];
  const leaf = nativeLeaf === undefined ? transcriptBranchLeaf(branch) : nativeLeaf;
  if (previous !== undefined) {
    if (leaf !== undefined && leaf === previousLeaf) return undefined;
    if (
      !navigated &&
      !hasAncestry &&
      previousLeaf !== undefined &&
      branchContinues(branch, previousLeaf)
    )
      return { kind: "continued", leaf };
  }
  const historyStart = transcriptHistoryStart(branch);
  const resetId = transcriptResetId(branch, historyStart);
  if (
    previous !== undefined &&
    !navigated &&
    historyStart === previous.historyStart &&
    resetId === previous.resetId &&
    (leaf === undefined || previousLeaf === undefined)
  ) {
    return { kind: "continued", leaf };
  }
  const kind =
    previous === undefined
      ? "initial"
      : !navigated && resetId !== undefined && resetId !== previous.resetId
        ? "reset"
        : "navigation";
  return { branch, kind, position: { historyStart, leaf, resetId } };
}
