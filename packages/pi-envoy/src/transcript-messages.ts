import {
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_TOOL_LIMITS,
  capAgentStreamLine,
  capAgentStreamList,
  capAgentStreamText,
} from "@legion/contracts";
import {
  type AgentStreamEvent,
  failedReplyEvent,
  failedReplyEventId,
} from "@legion/pi-shared/agent-stream";
import { readOnce, STORED_SOURCE, storedFacts, storedTag } from "@legion/pi-shared/read-once";
import { CONTROLLER_START_TAG } from "@legion/pi-shared/startup-turn";
import type { ReplyIndex } from "./omp-call-records";
import { asyncResultChildren } from "./omp-jobs";
import {
  ANSWERS_SENT_ENTRY,
  answersSentRecord,
  isAnswersSentRecord,
} from "./session-answers-context";

export const DISPATCH_FIRST_ENTRY = "envoy-dispatch-first";

export const RUNTIME_CONTEXT_ENTRY = "envoy-runtime-context";

const SYSTEM_PROMPT_CHANGE = "system-prompt-change";

type RuntimeContextKind = "prewalk-plan" | "vibe-mode-context";

interface RuntimeContextRecord {
  readonly kind: RuntimeContextKind;
  readonly text: string;
  readonly after?: string;
}

export const USER_TURN_ORIGIN_ENTRY = "envoy-user-turn-origin";
export type LegionTurnOrigin = "legion-controller" | "legion-daemon";
export type UserTurnOrigin = LegionTurnOrigin | "interactive" | "dispatch" | "rpc" | "ordinary";

export interface UserTurnOriginRecord {
  readonly message_entry_id: string;
  readonly origin: UserTurnOrigin;
}

export function fields(value: unknown): Record<string, unknown> | undefined {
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

const runtimeContextRecordOnce = readOnce((value: object) => {
  const entry = fields(value);
  return entry === undefined ? undefined : runtimeContextRecord(entry);
});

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
    const after = entry === undefined ? undefined : runtimeContextRecordOnce(entry)?.after;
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

/** What a session's branch gained since the newest entry its live view drew (`transcriptGain`). */
export type TranscriptGain =
  | { readonly kind: "replace"; readonly branch: readonly unknown[] }
  | {
      readonly kind: "fill";
      readonly branch: readonly unknown[];
      /** The place on `branch` past the newest entry the view may draw now. */
      readonly end: number;
    }
  | {
      readonly kind: "append";
      readonly branch: readonly unknown[];
      readonly end: number;
      /** The entries that follow the view's newest, up to `end`, in the order the runtime wrote
       *  them. */
      readonly entries: readonly unknown[];
    };

/**
 * What `branch` gained since `previous`, the id of the newest entry the live view drew: nothing;
 * a branch that replaces the view's conversation, one a move or a reset gave (`replace`); a branch
 * the view holds none of (`fill`); or the entries that follow its newest, in the order the runtime
 * wrote them, where `settled` says the branch grows no more (`runtimeTranscriptOrder`). The
 * release takes a reply it retries off the branch after this reader may have read it, with a
 * marker from the reply's parent (`discardedEntryId`): the reader goes on from that parent, the
 * marker drawing the reply where it was.
 */
export function transcriptGain(
  branch: readonly unknown[],
  previous: string | undefined,
  settled: boolean
): TranscriptGain | undefined {
  if (transcriptEntryId(branch.at(-1)) === previous) return undefined;
  const read =
    previous === undefined
      ? -1
      : branch.findLastIndex((entry) => transcriptEntryId(entry) === previous);
  const dropped =
    read === -1 && previous !== undefined
      ? branch.findLastIndex((entry) => discardedEntryId(entry) === previous)
      : -1;
  const from = dropped === -1 ? read : dropped - 1;
  let replace = previous !== undefined && from === -1;
  for (let index = from + 1; !replace && index < branch.length; index += 1) {
    replace = fields(branch[index])?.type === "reset_boundary";
  }
  if (replace) return { branch, kind: "replace" };
  const order = runtimeTranscriptOrder(branch, from + 1, settled);
  const end = order?.end ?? branch.length;
  if (from === -1) return { branch, end, kind: "fill" };
  const entries: unknown[] = [];
  for (let index = from + 1; index < end; index += 1) {
    entries.push(order === undefined ? branch[index] : order.entries[index - from - 1]);
  }
  return { branch, end, entries, kind: "append" };
}

function isDisplayedEnvoyCard(message: Record<string, unknown>): boolean {
  return message.customType === "envoy-message" && message.display === true;
}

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
  readonly timestamp?: unknown;
  readonly content: unknown;
  readonly tag?: string;
}

function isTypedSkill(message: Record<string, unknown>): boolean {
  return message.customType === "skill-prompt" && message.attribution === "user";
}

export function nativeUserTurn(message: unknown): message is NativeUserTurn {
  const value = fields(message);
  return (
    (value?.role === "user" && ordinaryStreamMessage(value)) ||
    (value?.role === "custom" && isTypedSkill(value))
  );
}

export function isControllerStartTurn(turn: NativeUserTurn): boolean {
  return turn.role === "user" && storedTag(turn) === CONTROLLER_START_TAG;
}

const typedSkillTurn = readOnce((value: object): NativeUserTurn | undefined => {
  const entry = fields(value);
  if (entry === undefined) return undefined;
  const timestamp = entryTime(entry);
  if (!Number.isFinite(timestamp)) return undefined;
  const { tag } = storedFacts(entry);
  const turn = {
    role: "custom" as const,
    timestamp,
    get content(): unknown {
      return entry.content;
    },
    ...(tag !== undefined && { tag }),
  };
  Object.defineProperty(turn, STORED_SOURCE, { value: entry });
  return turn;
});

export function journalUserTurn(raw: unknown): NativeUserTurn | undefined {
  const entry = fields(raw);
  if (entry?.type === "message" && nativeUserTurn(entry.message)) return entry.message;
  if (entry?.type !== "custom_message" || !isTypedSkill(entry)) return undefined;
  return typedSkillTurn(entry);
}

function userTurnKey(message: NativeUserTurn): string {
  return `${message.role}:${String(message.timestamp)}:${storedTag(message) ?? ""}`;
}

export class UserTurnOrigins {
  readonly #written = new Map<string, UserTurnOrigin>();
  readonly #observed = new Map<string, { origin: UserTurnOrigin; bound: boolean }>();
  #historicalTerminalTurns: Set<string> | undefined;

  restore(entries: readonly unknown[], managedTerminal: boolean): void {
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
      return undefined;
    case "async-result":
      return "Oh My Pi background result";
    case "legion-workspace-recreated":
      return "Legion workspace notice";
    case "tool-roster-notice":
      return "Oh My Pi tool roster notice";
    case "envoy-message":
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
  if (customType === "irc:incoming") {
    const words = text(fields(message.details)?.message);
    if (words !== undefined) return words;
  }
  return conversationContent(message.content);
}

function typedSkillMessage(entry: Record<string, unknown>, message: Record<string, unknown>) {
  if (!isTypedSkill(message)) return undefined;
  const id = transcriptEntryId(entry);
  const timestamp = entryTime(entry);
  if (id === undefined || !Number.isFinite(timestamp)) return undefined;

  const { details, tag } = storedFacts(message);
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
    ...(tag !== undefined && { tag }),
    get content(): ConversationContent {
      const content = message.content;
      if (!Array.isArray(content)) return command;
      const parts: ConversationPart[] = [{ type: "text", text: command }];
      addImages(parts, content);
      return parts;
    },
  };
}

function transcriptEvent(entry: Record<string, unknown>): AgentStreamEvent | undefined {
  let origin: string;
  let readContent: () => ConversationContent;
  let reports: Record<string, unknown> | undefined;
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
          const source = customEventOrigin(message);
          if (source === undefined) return undefined;
          origin = source;
          readContent = () => customMessageContent(message);
          reports = message;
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
      reports = entry;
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
          if (!isAnswersSentRecord(entry)) return undefined;
          origin = "Envoy Dispatch answers context";
          readContent = () => answersSentRecord(entry)?.blocks.join("\n\n") ?? "";
          break;
        }
        case RUNTIME_CONTEXT_ENTRY: {
          const data = runtimeContextRecordOnce(entry);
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
  const timestamp = entryTime(entry);
  if (id === undefined || !Number.isFinite(timestamp)) {
    return undefined;
  }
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
    get subagentIds(): readonly string[] | undefined {
      const ids = reports === undefined ? [] : asyncResultChildren(reports);
      if (ids.length === 0) return undefined;
      return capAgentStreamList(ids, AGENT_STREAM_TOOL_LIMITS.subagents).items.map(
        capAgentStreamLine
      );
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
  if (entry?.type !== "branch_summary") return undefined;
  const details = fields(entry.details);
  return details?.kind === DISCARDED_ENTRY_MARKER ? text(details.discardedEntryId) : undefined;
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

/** Whether `raw` is the record a retry saga writes as it stamps the attempts it settled
 *  (`retryStamps`), read from its type alone. */
export function stampsReplies(raw: unknown): boolean {
  const entry = fields(raw);
  return entry?.type === "custom" && entry.customType === ENTRY_PATCH;
}

/** An entry a retry saga stamped, and the stamp it set on the entry's message. */
interface RetryStamp {
  readonly entryId: string;
  readonly retryRecovery: unknown;
}

/** A stamp record's stamps, read once per process: the release keeps the record's data in its
 *  store, so each read parses the stored record, and every walk of the whole branch reads them. */
const retryStampsOnce = readOnce((value: object): readonly RetryStamp[] | undefined => {
  const patches = fields(fields(value)?.data)?.patches;
  if (!Array.isArray(patches)) return undefined;
  return patches.flatMap((item) => {
    const patch = fields(item);
    const retryRecovery = fields(patch?.message)?.retryRecovery;
    const entryId = text(patch?.entryId);
    return retryRecovery === undefined || entryId === undefined ? [] : [{ entryId, retryRecovery }];
  });
});

/**
 * The stamps a retry saga set at `raw`, where `raw` is the record the saga writes as it stamps
 * each attempt it retried, recovered or superseded (`#markPendingRetryErrors` and
 * `#writeRecoveryStamps`, `session/turn-recovery.ts:1839-1898`, `:1955-1960`; `patchEntries`,
 * `session/session-manager.ts:10921-10990`, at the pinned tag).
 */
function retryStamps(raw: unknown): readonly RetryStamp[] {
  const entry = fields(raw);
  return entry !== undefined && stampsReplies(entry) ? (retryStampsOnce(entry) ?? []) : [];
}

/** The notice of `reply`'s failure under the stamp `retryRecovery`, read from the fields that
 *  name the reply's row and say how it ended (`failedReplyEvent`) alone: an older reply keeps its
 *  words and details behind accessors that parse its stored record. */
function retriedReplyEvent(reply: unknown, retryRecovery: unknown): AgentStreamEvent | undefined {
  const message = fields(reply);
  if (message === undefined) return undefined;
  const { errorDisplayMessage, errorId, errorMessage, role, stopReason, streamId, timestamp } =
    message;
  return failedReplyEvent({
    errorDisplayMessage,
    errorId,
    errorMessage,
    retryRecovery,
    role,
    stopReason,
    streamId,
    timestamp,
  });
}

/**
 * Each failed reply a retry saga settled at `raw` (`retryStamps`). The live view revises each
 * notice by it (`AgentStreamPublisher.reviseEvent`), as the terminal draws each attempt again when
 * the saga ends (`event-controller.ts:3168-3179`). This record, not the saga's `auto_retry_end`,
 * is the signal: `patchEntries` appends it as it sets the stamp, before the saga emits that event
 * (`turn-recovery.ts:1697-1708`), and it is the one a later read of the session finds too. A
 * replay reads the stamp on the reply's own entry, where the release sets it.
 */
export function retriedReplyEvents(
  raw: unknown,
  entryOf: (id: string) => unknown
): RetriedReplyEvent[] {
  return retryStamps(raw).flatMap(({ entryId, retryRecovery }) => {
    const target = readEntry(entryOf, entryId);
    const message = target?.type === "message" ? target.message : undefined;
    const id = failedReplyEventId(message);
    return id === undefined ? [] : [{ event: retriedReplyEvent(message, retryRecovery), id }];
  });
}

const projections = new WeakMap<
  object,
  { readonly origin: LegionTurnOrigin | undefined; readonly message: unknown }
>();

export function transcriptMessage(
  raw: unknown,
  legionOrigin?: LegionTurnOrigin,
  entryOf?: (id: string) => unknown
): unknown {
  const entry = fields(raw);
  if (entry === undefined) return undefined;
  const message = entry.type === "message" ? entry.message : undefined;
  if (ordinaryStreamMessage(message) && (legionOrigin === undefined || !nativeUserTurn(message))) {
    return message;
  }
  const kept = projections.get(entry);
  if (kept !== undefined && kept.origin === legionOrigin) return kept.message;
  const projected = projectEntry(entry, message, legionOrigin, entryOf);
  if (projected !== undefined) projections.set(entry, { origin: legionOrigin, message: projected });
  return projected;
}

function projectEntry(
  entry: Record<string, unknown>,
  message: unknown,
  legionOrigin: LegionTurnOrigin | undefined,
  entryOf: ((id: string) => unknown) | undefined
): unknown {
  if (legionOrigin !== undefined && ordinaryStreamMessage(message) && nativeUserTurn(message)) {
    return legionTurn(entry, message, legionOrigin);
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
    const card = {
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
    Object.defineProperty(card, STORED_SOURCE, { value: entry });
    return card;
  }
  return droppedReply(entry, entryOf) ?? transcriptEvent(entry);
}

export function placedByWholeBranch(entry: unknown): boolean {
  const value = fields(entry);
  return value !== undefined && runtimeContextRecordOnce(value)?.after !== undefined;
}

export interface TranscriptProjection {
  readonly hasDispatchFirst: boolean;
  readonly placedByWholeBranch: boolean;
}

/** Each failed reply is followed by the notice of its failure (`failedReplyEvent`), in the words
 *  the newest retry stamp of the reply gives: a transcript read from the storage, as a subagent's
 *  own page reads it, holds that stamp only in its record. `replies` indexes each reply's call
 *  entries as the walk passes them. */
export function* transcriptMessageStream(
  branch: readonly unknown[],
  live: readonly unknown[],
  legionOriginOf?: (entry: unknown) => LegionTurnOrigin | undefined,
  entryOf?: (id: string) => unknown,
  replies?: ReplyIndex
): Generator<unknown, TranscriptProjection, undefined> {
  let hasDispatchFirst = false;
  for (let index = branch.length - 1; index >= 0; index -= 1) {
    const entry = fields(branch[index]);
    if (entry?.type === "reset_boundary") break;
    if (entry?.type !== "custom" || entry.customType !== DISPATCH_FIRST_ENTRY) continue;
    const marker = transcriptEvent(entry);
    if (marker === undefined) continue;
    if (index < branch.length - live.length) yield marker;
    hasDispatchFirst = true;
    break;
  }
  const ordered = runtimeTranscriptOrder(live, 0, true)?.entries ?? live;
  const stamped = new Map<string, unknown>();
  for (const entry of ordered) {
    for (const { entryId, retryRecovery } of retryStamps(entry)) {
      stamped.set(entryId, retryRecovery);
    }
  }
  let wholeBranch = false;
  for (const entry of ordered) {
    replies?.add(entry);
    if (!wholeBranch && placedByWholeBranch(entry)) wholeBranch = true;
    const message = transcriptMessage(entry, legionOriginOf?.(entry), entryOf);
    if (message === undefined) continue;
    yield message;
    const id = stamped.size === 0 ? undefined : text(fields(entry)?.id);
    const ending =
      id !== undefined && stamped.has(id)
        ? retriedReplyEvent(message, stamped.get(id))
        : failedReplyEvent(message);
    if (ending !== undefined) yield ending;
  }
  return { hasDispatchFirst, placedByWholeBranch: wholeBranch };
}

export function transcriptMessages(
  branch: readonly unknown[],
  live: readonly unknown[],
  legionOriginOf?: (entry: unknown) => LegionTurnOrigin | undefined,
  entryOf?: (id: string) => unknown,
  replies?: ReplyIndex
): TranscriptProjection & { readonly messages: unknown[] } {
  const messages: unknown[] = [];
  const stream = transcriptMessageStream(branch, live, legionOriginOf, entryOf, replies);
  for (;;) {
    const step = stream.next();
    if (step.done === true) return { ...step.value, messages };
    messages.push(step.value);
  }
}
