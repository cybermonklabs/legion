import { AGENT_STREAM_LIMITS, capAgentStreamText } from "@legion/contracts";
import {
  type AgentStreamBackgroundJob,
  type AgentStreamEventKind,
  readAgentStreamBackgroundJob,
} from "@legion/contracts/agent-stream";
import type { AgentStreamEvent } from "@legion/pi-shared/agent-stream";
import {
  keepStoredFacts,
  readOnce,
  STORED_SOURCE,
  storedFacts,
  storedTag,
} from "@legion/pi-shared/read-once";
import { CONTROLLER_START_TAG } from "@legion/pi-shared/startup-turn";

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
  | { readonly type: "image"; readonly data?: string; readonly mimeType?: string };
type ConversationContent = string | ConversationPart[] | undefined;

function text(value: unknown): string | undefined {
  return typeof value === "string" && value !== "" ? value : undefined;
}

function partText(words: string): string {
  const cut = capAgentStreamText(words, AGENT_STREAM_LIMITS.partChars);
  return cut === words ? words : Buffer.from(cut, "utf16le").toString("utf16le");
}

function sender(details: unknown, unnamed: string): string {
  const from = text(fields(details)?.from);
  return from === undefined ? unnamed : partText(from);
}

function addText(parts: ConversationPart[], value: unknown): void {
  const words = text(value);
  if (words !== undefined) parts.push({ type: "text", text: words });
}

function imagePart(value: unknown): ConversationPart | undefined {
  const part = fields(value);
  if (part?.type !== "image") return undefined;
  const { data } = part;
  return typeof data === "string" && data !== ""
    ? (part as unknown as ConversationPart)
    : { type: "image" };
}

function addImages(parts: ConversationPart[], value: unknown): void {
  if (!Array.isArray(value)) return;
  for (const raw of value) {
    const part = imagePart(raw);
    if (part !== undefined) parts.push(part);
  }
}

const typedSkillParts = new WeakMap<object, { command: string; parts: ConversationPart[] }>();

function typedSkillContent(content: readonly unknown[], command: string): ConversationPart[] {
  const kept = typedSkillParts.get(content);
  if (kept?.command === command) return kept.parts;
  const parts: ConversationPart[] = [{ type: "text", text: command }];
  addImages(parts, content);
  typedSkillParts.set(content, { command, parts });
  return parts;
}

function conversationContent(content: unknown): ConversationContent {
  if (!Array.isArray(content)) return text(content);
  const parts: ConversationPart[] = [];
  for (const raw of content) {
    const part = fields(raw);
    if (part?.type === "text") addText(parts, part.text);
    else if (part?.type === "image") parts.push(imagePart(part) ?? { type: "image" });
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
      const image = imagePart(file.image);
      if (image !== undefined) parts.push(image);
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

interface RuntimeNoteFact {
  readonly shown: boolean;
  readonly after?: string;
}

const noteFacts = new WeakMap<object, RuntimeNoteFact>();

export function seedRuntimeNote(raw: unknown, fact: RuntimeNoteFact): void {
  const entry = fields(raw);
  if (entry?.type !== "custom" || entry.customType !== RUNTIME_CONTEXT_ENTRY) return;
  noteFacts.set(entry, {
    shown: fact.shown,
    ...(fact.after === undefined
      ? {}
      : { after: Buffer.from(fact.after, "utf16le").toString("utf16le") }),
  });
}

function noteFact(entry: Record<string, unknown>): RuntimeNoteFact | undefined {
  if (entry.type !== "custom" || entry.customType !== RUNTIME_CONTEXT_ENTRY) return undefined;
  const known = noteFacts.get(entry);
  if (known !== undefined) return known;
  const record = runtimeContextRecord(entry);
  seedRuntimeNote(entry, {
    shown: record !== undefined,
    ...(record?.after === undefined ? {} : { after: record.after }),
  });
  return noteFacts.get(entry);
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

function contextNotesText(entry: Record<string, unknown>): string | undefined {
  const data = fields(entry.data);
  return data?.version === 1 ? text(data.text) : undefined;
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
const journalFingerprints = new WeakMap<object, string | null>();
const journalFingerprint = readOnce((raw) => {
  const entry = fields(raw);
  if (entry?.type === "message") return nativeMessageFingerprint(entry.message);
  if (entry?.type !== "custom_message") return undefined;
  return messageFingerprint(entry, "custom", entryTime(entry));
}, journalFingerprints);

export function journalMessageFingerprint(raw: unknown): string | undefined {
  const entry = fields(raw);
  return entry === undefined ? undefined : journalFingerprint(entry);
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
    const after = entry === undefined ? undefined : noteFact(entry)?.after;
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
      return sender(message.details, "Oh My Pi IRC message");
    case "collab-prompt":
      return sender(message.details, "Oh My Pi collaborator");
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
    case "tool-command-mount-notice":
      return "Oh My Pi tool command mount notice";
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
    let words = "";
    for (const tool of tools) {
      const name = text(fields(tool)?.name);
      if (name === undefined) continue;
      words = words === "" ? `Added tools: ${name}` : `${words}, ${name}`;
      if (words.length > AGENT_STREAM_LIMITS.historyBytes) return words;
    }
    return words === "" ? undefined : `${words}.`;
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
  const command = partText(words);
  return {
    role: "user" as const,
    streamId: `u:omp:${id}`,
    timestamp,
    ...(tag !== undefined && { tag }),
    get content(): ConversationContent {
      const content = message.content;
      return Array.isArray(content) ? typedSkillContent(content, command) : command;
    },
  };
}

function* asyncResultJobs(stored: object): Generator<AgentStreamBackgroundJob> {
  const entry = fields(stored);
  const custom = entry?.type === "message" ? fields(entry.message) : entry;
  const jobs = fields(custom?.details)?.jobs;
  if (!Array.isArray(jobs)) return;
  for (const value of jobs) {
    const raw = fields(value);
    if (raw === undefined) continue;
    const job = readAgentStreamBackgroundJob({
      durationMs: raw.durationMs,
      jobId: raw.jobId,
      status: raw.status,
      toolName: raw.type,
    });
    if (job !== undefined) yield job;
  }
}

const CARD_CUSTOM_TYPES = new Set([
  "advisor",
  "async-result",
  "collab-prompt",
  "irc:incoming",
  "live-delegation",
]);

function transcriptEvent(
  entry: Record<string, unknown>,
  message: Record<string, unknown> | undefined
): AgentStreamEvent | undefined {
  let origin: string;
  let readContent: () => ConversationContent;
  let hiddenWhenEmpty: true | undefined;
  let note: true | undefined;
  let eventKind: AgentStreamEventKind | undefined = "notice";
  switch (entry.type) {
    case "message": {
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
          if (CARD_CUSTOM_TYPES.has(String(message.customType))) eventKind = undefined;
          break;
        }
        case "user":
          origin = "Oh My Pi generated input";
          readContent = () => conversationContent(message.content);
          eventKind = undefined;
          break;
        case "bashExecution":
        case "pythonExecution":
          if (message.excludeFromContext) return undefined;
          origin =
            message.role === "bashExecution"
              ? "Oh My Pi shell execution"
              : "Oh My Pi Python execution";
          readContent = () => executionContent(message);
          eventKind = undefined;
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
      if (CARD_CUSTOM_TYPES.has(String(entry.customType))) eventKind = undefined;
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
      eventKind = "compaction";
      break;
    case "custom":
      switch (entry.customType) {
        case DISPATCH_FIRST_ENTRY:
          origin = "Envoy Dispatch instructions";
          note = true;
          readContent = () => text(fields(entry.data)?.content);
          break;
        case RUNTIME_CONTEXT_ENTRY: {
          origin = "Oh My Pi runtime";
          note = true;
          hiddenWhenEmpty = true;
          readContent = () => {
            const record = runtimeContextRecord(entry);
            return record === undefined
              ? ""
              : capAgentStreamText(record.text, AGENT_STREAM_LIMITS.partChars);
          };
          break;
        }
        case "date-cwd-reminder":
          origin = "Oh My Pi date and directory reminder";
          note = true;
          readContent = () => text(fields(entry.data)?.reminder);
          break;
        case "experimental_context_notes":
          origin = "Oh My Pi context notes";
          note = true;
          hiddenWhenEmpty = true;
          readContent = () => contextNotesText(entry) ?? "";
          break;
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
    ...(eventKind !== undefined && { eventKind }),
  } as const;
  const custom =
    entry.type === "custom_message" ? entry : message?.role === "custom" ? message : undefined;
  return {
    ...event,
    ...(custom?.customType === "async-result" && {
      readBackgroundJobs: () => asyncResultJobs(entry),
    }),
    ...(hiddenWhenEmpty && { hiddenWhenEmpty }),
    ...(entry.customType === RUNTIME_CONTEXT_ENTRY && {
      knownHidden: () => noteFacts.get(entry)?.shown === false,
    }),
    ...(note && { note, sourceEntryId: id }),
    get content(): ConversationContent {
      return readContent();
    },
  };
}

const projections = new WeakMap<
  object,
  { readonly origin: LegionTurnOrigin | undefined; readonly message: unknown }
>();

export function transcriptMessage(raw: unknown, legionOrigin?: LegionTurnOrigin): unknown {
  const entry = fields(raw);
  if (entry === undefined) return undefined;
  const message = entry.type === "message" ? fields(entry.message) : undefined;
  if (ordinaryStreamMessage(message) && (legionOrigin === undefined || !nativeUserTurn(message))) {
    return message;
  }
  const kept = projections.get(entry);
  if (kept !== undefined && kept.origin === legionOrigin) return kept.message;
  const projected = projectEntry(entry, message, legionOrigin);
  if (projected !== undefined) projections.set(entry, { origin: legionOrigin, message: projected });
  return projected;
}

const STUB_FIELDS = ["streamId", "toolCallId", "id", "origin", "customType", "display"] as const;

function keyStub(projected: unknown): object | undefined {
  const message = fields(projected);
  if (message === undefined) return undefined;
  const stub: Record<string, unknown> = { role: message.role, timestamp: message.timestamp };
  for (const field of STUB_FIELDS) {
    const value = message[field];
    if (typeof value === "string" || typeof value === "boolean") stub[field] = value;
  }
  if (typeof message.tag === "string" && message.role !== "user" && message.role !== "custom") {
    stub.tag = message.tag;
  }
  keepStoredFacts(stub, message);
  return stub;
}

export interface KeptTranscriptEntry {
  readonly entry: Record<string, unknown>;
  readonly message: object | undefined;
}

export function keptTranscriptEntry(raw: Record<string, unknown>): KeptTranscriptEntry {
  const { customType, id, parentId, type } = raw;
  const named =
    type === "custom" &&
    (customType === DISPATCH_FIRST_ENTRY || customType === RUNTIME_CONTEXT_ENTRY);
  const entry: Record<string, unknown> = {
    id,
    parentId,
    type,
    ...(named && { customType }),
    ...(named && customType === DISPATCH_FIRST_ENTRY && { timestamp: raw.timestamp }),
  };
  const note = noteFact(raw);
  if (note !== undefined) noteFacts.set(entry, note);
  journalFingerprints.set(entry, journalFingerprint(raw) ?? null);
  const message = keyStub(transcriptMessage(raw));
  projections.set(entry, { origin: undefined, message });
  return { entry, message };
}

function projectEntry(
  entry: Record<string, unknown>,
  message: unknown,
  legionOrigin: LegionTurnOrigin | undefined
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
    const { tag } = storedFacts(entry);
    const card = {
      customType: entry.customType,
      display: true,
      role: "custom",
      timestamp,
      ...(tag !== undefined && { tag }),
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
  return transcriptEvent(entry, fields(message));
}

export function placedByWholeBranch(entry: unknown): boolean {
  const value = fields(entry);
  return value !== undefined && noteFact(value)?.after !== undefined;
}

export interface TranscriptProjection {
  readonly hasDispatchFirst: boolean;
  readonly placedByWholeBranch: boolean;
}

export function* transcriptMessageStream(
  branch: readonly unknown[],
  live: readonly unknown[],
  legionOriginOf?: (entry: unknown) => LegionTurnOrigin | undefined
): Generator<unknown, TranscriptProjection, undefined> {
  let hasDispatchFirst = false;
  for (let index = branch.length - 1; index >= 0; index -= 1) {
    const entry = fields(branch[index]);
    if (entry?.type === "reset_boundary") break;
    if (entry?.type !== "custom" || entry.customType !== DISPATCH_FIRST_ENTRY) continue;
    const marker = transcriptEvent(entry, undefined);
    if (marker === undefined) continue;
    if (index < branch.length - live.length) yield marker;
    hasDispatchFirst = true;
    break;
  }
  const ordered = runtimeTranscriptOrder(live, 0, true);
  let wholeBranch = false;
  for (const entry of ordered?.entries ?? live) {
    if (!wholeBranch && placedByWholeBranch(entry)) wholeBranch = true;
    const message = transcriptMessage(entry, legionOriginOf?.(entry));
    if (message !== undefined) yield message;
  }
  return { hasDispatchFirst, placedByWholeBranch: wholeBranch };
}

export function transcriptMessages(
  branch: readonly unknown[],
  live: readonly unknown[],
  legionOriginOf?: (entry: unknown) => LegionTurnOrigin | undefined
): TranscriptProjection & { readonly messages: unknown[] } {
  const messages: unknown[] = [];
  const stream = transcriptMessageStream(branch, live, legionOriginOf);
  for (;;) {
    const step = stream.next();
    if (step.done === true) return { ...step.value, messages };
    messages.push(step.value);
  }
}

export interface KeptBranchProjection {
  readonly read: (
    branch: readonly unknown[],
    start: number,
    legionOriginOf: (entry: unknown) => LegionTurnOrigin | undefined
  ) => Iterable<unknown>;
  readonly messages: (
    branch: readonly unknown[],
    start: number,
    legionOriginOf: (entry: unknown) => LegionTurnOrigin | undefined
  ) => readonly unknown[];
}

function grownFrom(handed: unknown[], projected: readonly unknown[]): unknown[] | undefined {
  if (projected.length < handed.length) return undefined;
  for (let index = 0; index < handed.length; index += 1) {
    if (projected[index] !== handed[index]) return undefined;
  }
  for (let index = handed.length; index < projected.length; index += 1) {
    handed.push(projected[index]);
  }
  return handed;
}

export function keptBranchProjection(
  noteDispatchFirst: (hasDispatchFirst: boolean) => void
): KeptBranchProjection {
  let kept:
    | { length: number; tip: unknown; readonly start: number; readonly messages: unknown[] }
    | undefined;
  let handed: unknown[] | undefined;
  function* projectAgain(
    branch: readonly unknown[],
    start: number,
    legionOriginOf: (entry: unknown) => LegionTurnOrigin | undefined
  ): Generator<unknown, unknown[], undefined> {
    const messages: unknown[] = [];
    const stream = transcriptMessageStream(branch, branch.slice(start), legionOriginOf);
    for (;;) {
      const step = stream.next();
      if (step.done === true) {
        noteDispatchFirst(step.value.hasDispatchFirst);
        const projected = (handed && grownFrom(handed, messages)) ?? messages;
        handed = projected;
        if (!step.value.placedByWholeBranch) {
          kept = { length: branch.length, messages: projected, start, tip: branch.at(-1) };
        }
        return projected;
      }
      messages.push(step.value);
      yield step.value;
    }
  }
  const read = (
    branch: readonly unknown[],
    start: number,
    legionOriginOf: (entry: unknown) => LegionTurnOrigin | undefined
  ): unknown[] | Generator<unknown, unknown[], undefined> => {
    const held = kept;
    if (
      held !== undefined &&
      held.start === start &&
      branch.length >= held.length &&
      branch[held.length - 1] === held.tip
    ) {
      const added = branch.slice(held.length);
      if (!added.some(placedByWholeBranch)) {
        const grown = transcriptMessages(added, added, legionOriginOf);
        if (grown.hasDispatchFirst) noteDispatchFirst(true);
        for (const message of grown.messages) held.messages.push(message);
        held.length = branch.length;
        held.tip = branch.at(-1);
        return held.messages;
      }
    }
    kept = undefined;
    return projectAgain(branch, start, legionOriginOf);
  };
  return {
    read,
    messages: (branch, start, legionOriginOf) => {
      const projection = read(branch, start, legionOriginOf);
      if (Array.isArray(projection)) return projection;
      for (;;) {
        const step = projection.next();
        if (step.done === true) return step.value;
      }
    },
  };
}
