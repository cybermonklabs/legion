import { AGENT_STREAM_LIMITS, capAgentStreamText } from "@legion/contracts";
import type { AgentStreamEvent } from "@legion/pi-shared/agent-stream";
import { liveContext, transcriptPictures } from "@legion/pi-shared/delivery-pictures";
import {
  DROPPED_KEYS_FORMAT,
  isDroppedKeys,
  mayHaveDropped,
  withDropped,
} from "@legion/pi-shared/dropped-keys";
import type {
  HistoryFence,
  HostEntry,
  SessionContext,
  SessionReducer,
} from "@legion/pi-shared/pi-types";
import { CONTROLLER_START_TAG } from "@legion/pi-shared/startup-turn";
import { pushRow, rowAt } from "./keyed-rows";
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

/** The origins a record can hold. A controller start has none: its tag is already durable. */
function isTurnOrigin(value: unknown): value is UserTurnOrigin {
  return (
    value === "legion-daemon" ||
    value === "interactive" ||
    value === "dispatch" ||
    value === "rpc" ||
    value === "ordinary"
  );
}

/** The origin record (`USER_TURN_ORIGIN_ENTRY`) a turn's projection wrote, if `raw` is one. */
function originRecord(raw: unknown): UserTurnOriginRecord | undefined {
  const entry = fields(raw);
  if (entry?.type !== "custom" || entry.customType !== USER_TURN_ORIGIN_ENTRY) return undefined;
  const data = fields(entry.data);
  const origin = data?.origin;
  return typeof data?.message_entry_id === "string" && isTurnOrigin(origin)
    ? { message_entry_id: data.message_entry_id, origin }
    : undefined;
}

/** What the session's journal records of one user turn: its place among the journal's user
 *  turns, in the order they were written, and the origin recorded for it. */
export interface TurnOrigin {
  readonly place?: number;
  readonly origin?: UserTurnOrigin;
}

/** What the session's journal records of the user turns a read names (`userTurnOriginsReducer`):
 *  how many user turns it holds, and each named turn's `TurnOrigin`. */
export interface TurnOrigins {
  readonly turns: number;
  readonly of: ReadonlyMap<string, TurnOrigin>;
}

/** The ids of the journal user turns among `entries`, which an origins read names. */
export function journalUserTurnIds(entries: readonly unknown[]): string[] {
  return entries.flatMap((entry) => {
    const id = journalUserTurn(entry) === undefined ? undefined : transcriptEntryId(entry);
    return id === undefined ? [] : [id];
  });
}

/** Join notifications to committed records by the host's message timestamp and optional tag.
 * The durable key is the entry id, which survives branch moves and detached notifications. What
 * the journal recorded of a turn is learned before the turn is projected (`restore`, `learn`). */
export class UserTurnOrigins {
  readonly #written = new Map<string, UserTurnOrigin>();
  readonly #places = new Map<string, number>();
  readonly #observed = new Map<string, { origin: UserTurnOrigin; bound: boolean }>();
  /** How many user turns the journal held at the first restore of a managed terminal session:
   *  a turn at that place or later was written after it. */
  #historicalTerminalTurns: number | undefined;

  restore(origins: TurnOrigins, managedTerminal: boolean): void {
    // The watcher can see a new terminal turn before its notifications arrive. Treat it as
    // interactive by default, but leave the origin of already loaded turns as recorded.
    if (managedTerminal) this.#historicalTerminalTurns ??= origins.turns;
    this.#written.clear();
    this.learn(origins);
  }

  learn(origins: TurnOrigins): void {
    for (const [id, { place, origin }] of origins.of) {
      if (origin !== undefined) this.#written.set(id, origin);
      if (place !== undefined) this.#places.set(id, place);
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

  /** `newestFirst` is the branch read back from its leaf: no entry written before the turn's
   *  own stamp is its record, so the read stops at the first one. */
  bindIfCommitted(
    message: NativeUserTurn,
    newestFirst: Iterable<unknown>,
    write: (data: UserTurnOriginRecord) => void
  ): boolean {
    const key = userTurnKey(message);
    const observed = this.#observed.get(key);
    if (observed === undefined || observed.bound) return true;
    const stamped = typeof message.timestamp === "number" ? message.timestamp : undefined;
    let entry: unknown;
    for (const raw of newestFirst) {
      const turn = journalUserTurn(raw);
      if (turn !== undefined && userTurnKey(turn) === key) {
        entry = raw;
        break;
      }
      const written = fields(raw);
      if (stamped !== undefined && written !== undefined && entryTime(written) < stamped) break;
    }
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
    const place = this.#places.get(id);
    const newTerminalTurn =
      this.#historicalTerminalTurns !== undefined &&
      (place === undefined || place >= this.#historicalTerminalTurns);
    if (observed === undefined && !newTerminalTurn) return dispatch ? "dispatch" : undefined;
    const origin = dispatch ? "dispatch" : (observed?.origin ?? "interactive");
    write({ message_entry_id: id, origin });
    this.#written.set(id, origin);
    return origin;
  }
}

/** User turns whose place and origin a record's state keeps. */
const TURNS_KEPT = 256;

type TurnRow = [id: string, place: number | null, origin: UserTurnOrigin | null];

interface TurnOriginsState {
  turns: number;
  rows: TurnRow[];
  dropped: string;
}

const turnOf = (row: TurnRow) => row[0];

/**
 * Of each user turn a read names, on every branch, its place among the journal's user turns and
 * the origin recorded for it, and how many user turns the journal holds: what `UserTurnOrigins`
 * learns before a turn is projected. A record's state keeps the newest `TURNS_KEPT` turns and a
 * filter of the older turns' ids: a read of a turn it holds nothing of, and may have dropped,
 * throws the fence.
 */
export function userTurnOriginsReducer(
  fence: HistoryFence
): SessionReducer<TurnOriginsState, TurnOrigins, readonly string[]> {
  return {
    id: "pi-envoy.user-turn-origins",
    version: 1,
    scope: "file",
    retains: `the count of the user turns of every branch, the place and recorded origin of the newest ${TURNS_KEPT}, and ${DROPPED_KEYS_FORMAT} of the older turns' entry ids`,
    init: () => ({ turns: 0, rows: [], dropped: "" }),
    step(state, entry) {
      const record = originRecord(entry);
      if (record !== undefined) {
        const at = rowAt(state.rows, turnOf, record.message_entry_id);
        const row = at === undefined ? undefined : state.rows[at];
        if (row === undefined) pushRow(state.rows, [record.message_entry_id, null, record.origin]);
        else row[2] = record.origin;
        return;
      }
      const id = journalUserTurn(entry) === undefined ? undefined : transcriptEntryId(entry);
      if (id === undefined) return;
      if (rowAt(state.rows, turnOf, id) === undefined) pushRow(state.rows, [id, state.turns, null]);
      state.turns += 1;
    },
    bound: (state) => ({
      turns: state.turns,
      rows: state.rows.slice(-TURNS_KEPT),
      dropped: withDropped(state.dropped, state.rows.slice(0, -TURNS_KEPT).map(turnOf)),
    }),
    read(state, _now, ids) {
      const of = new Map<string, TurnOrigin>();
      for (const id of ids) {
        const at = rowAt(state.rows, turnOf, id);
        const row = at === undefined ? undefined : state.rows[at];
        if (row !== undefined) {
          const [, place, origin] = row;
          of.set(id, {
            ...(place !== null && { place }),
            ...(origin !== null && { origin }),
          });
        } else if (mayHaveDropped(state.dropped, id)) {
          throw fence(
            `read pi-envoy.user-turn-origins (user turn ${id}, older than the newest ${TURNS_KEPT})`
          );
        }
      }
      return { turns: state.turns, of };
    },
    validate: (state): state is TurnOriginsState =>
      typeof state === "object" &&
      state !== null &&
      "turns" in state &&
      typeof state.turns === "number" &&
      Number.isSafeInteger(state.turns) &&
      "rows" in state &&
      Array.isArray(state.rows) &&
      state.rows.every(
        (row: unknown) =>
          Array.isArray(row) &&
          typeof row[0] === "string" &&
          (row[1] === null || (typeof row[1] === "number" && Number.isSafeInteger(row[1]))) &&
          (row[2] === null || isTurnOrigin(row[2]))
      ) &&
      "dropped" in state &&
      isDroppedKeys(state.dropped),
  };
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
  } as const;
  return {
    ...event,
    get content(): ConversationContent {
      return readContent();
    },
  };
}

/** Project one journal record, sharing the ordinary message keys with live notifications. */
export function transcriptMessage(raw: unknown, legionOrigin?: LegionTurnOrigin): unknown {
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
  return transcriptEvent(entry);
}

/** Project the retained branch oldest first. Compaction may cut off the instructions marker,
 *  but it does not start a new conversation. Read only marker metadata before the cut. */
export function transcriptMessages(
  branch: readonly unknown[],
  live: readonly unknown[],
  legionOriginOf?: (entry: unknown) => LegionTurnOrigin | undefined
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
  const ordered = runtimeTranscriptOrder(live, 0, true);
  for (const entry of ordered?.entries ?? live) {
    const message = transcriptMessage(entry, legionOriginOf?.(entry));
    if (message !== undefined) messages.push(message);
  }
  return { hasDispatchFirst, messages };
}

type SessionManager = SessionContext["sessionManager"];

export interface TranscriptBranchPosition {
  leaf: string | null | undefined;
  readonly historyStart: number;
  readonly resetId: string | undefined;
}

/**
 * What a stream restore reads of the branch the session is on, from entry metadata alone: its
 * last entry (`transcriptBranchLeaf`), where its latest `/clear` leaves it and that `/clear`'s id,
 * the marker the latest navigation after that `/clear` wrote (`transcriptBranchId`), whether a
 * message lies between that `/clear` and the live context (`transcriptMayHaveHistory`), the live
 * context's entries from that `/clear` on, the host's own objects, whose bodies nothing here
 * reads, and the newest Dispatch instructions entry after that `/clear` and before the live
 * context, which `transcriptMessages` places first (`transcriptViewBranch`).
 * `liveContextReducer` answers it from a resumed session's loaded tail and what the resume
 * record kept of the entries before its cut; `transcriptBranchView` from a whole branch.
 */
export interface TranscriptBranchView {
  readonly leaf: string | null | undefined;
  readonly historyStart: number;
  readonly resetId: string | undefined;
  readonly branchId: string | undefined;
  readonly hasEarlier: boolean;
  readonly live: readonly unknown[];
  readonly dispatchFirst: HostEntry | undefined;
}

export interface TranscriptBranchRebuild {
  readonly kind: "initial" | "reset" | "navigation";
  readonly view: TranscriptBranchView;
  readonly position: TranscriptBranchPosition;
}

export type TranscriptBranchDecision =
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

/**
 * The entries of the branch the session is on, newest first: read back from its leaf through each
 * entry's parent (`getEntry`), so a reader that stops early reads no older entry, and a read that
 * reaches an entry the session has not loaded ends there. An older host without ancestry reads its
 * whole branch, which it always holds.
 */
export function* branchNewestFirst(manager: SessionManager): Generator<unknown, void> {
  const leaf = manager.getLeafId?.();
  if (leaf === undefined || manager.getEntry === undefined) {
    const branch = manager.getBranch?.() ?? [];
    for (let index = branch.length - 1; index >= 0; index -= 1) yield branch[index];
    return;
  }
  for (let id = leaf; id !== null; ) {
    const entry = fields(manager.getEntry(id));
    if (entry === undefined) return;
    yield entry;
    const parent = entry.parentId;
    if (typeof parent !== "string") return;
    id = parent;
  }
}

/** The entries of the branch after the one `since` names, oldest first (`branchNewestFirst`), or
 *  undefined where `since` is not on the branch. */
export function branchAfter(manager: SessionManager, since: string): unknown[] | undefined {
  const after: unknown[] = [];
  for (const entry of branchNewestFirst(manager)) {
    if (transcriptEntryId(entry) === since) return after.reverse();
    after.push(entry);
  }
  return undefined;
}

/** The tags of the messages `entries` hold, the Dispatch messages a projection of them can name. */
export function transcriptTags(entries: readonly unknown[]): string[] {
  return entries.flatMap((raw) => {
    const entry = fields(raw);
    const tag = entry?.type === "message" ? fields(entry.message)?.tag : entry?.tag;
    return typeof tag === "string" ? [tag] : [];
  });
}

/** Classify the branch without touching message bodies or changing the observed position.
 * Undefined means the leaf did not move. A tree hook can revisit an existing descendant, so
 * ancestry alone does not establish continuation for that hook. `readView` reads the branch's
 * view, once no cheaper check settles the move: a resumed session reads it through its reducers
 * (`liveContextReducer`), so neither the decision nor its view walks the branch to its root. An
 * older host without ancestry shows its leaf and a continuation through its branch alone. */
export function transcriptBranchDecision(
  manager: SessionManager,
  previous: TranscriptBranchPosition | undefined,
  readView: () => TranscriptBranchView,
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
  if (previous !== undefined && !hasAncestry) {
    const branch = manager.getBranch?.() ?? [];
    const branchLeaf = nativeLeaf === undefined ? transcriptBranchLeaf(branch) : nativeLeaf;
    if (branchLeaf !== undefined && branchLeaf === previousLeaf) return undefined;
    if (!navigated && previousLeaf !== undefined && branchContinues(branch, previousLeaf)) {
      return { kind: "continued", leaf: branchLeaf };
    }
  }

  const view = readView();
  const leaf = nativeLeaf === undefined ? view.leaf : nativeLeaf;
  const { historyStart, resetId } = view;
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
  return { kind, position: { historyStart, leaf, resetId }, view };
}

/**
 * What a compaction's resume record keeps of the branch's entries before its cut for the stream's
 * branch view (`TranscriptBranchView`): how many lie on the branch, where the latest `/clear`
 * among them leaves it and that `/clear`'s id, the marker the latest navigation after that
 * `/clear` wrote, whether a message follows that `/clear`, and the newest Dispatch instructions
 * entry after it: two numbers, two ids, a flag and one entry, however long the session, with no
 * message body and no entry's ancestry. An absent id or entry is `null`, which the record's JSON
 * keeps.
 */
interface BranchPrefix {
  readonly length: number;
  readonly historyStart: number;
  readonly resetId: string | null;
  readonly branchId: string | null;
  readonly hasMessages: boolean;
  readonly dispatchFirst: HostEntry | null;
}

/** No entry before the ones read: a fold from the branch's root. */
const NO_PREFIX: BranchPrefix = {
  length: 0,
  historyStart: 0,
  resetId: null,
  branchId: null,
  hasMessages: false,
  dispatchFirst: null,
};

function isBranchPrefix(value: unknown): value is BranchPrefix {
  if (typeof value !== "object" || value === null) return false;
  const length: unknown = Reflect.get(value, "length");
  const historyStart: unknown = Reflect.get(value, "historyStart");
  const resetId: unknown = Reflect.get(value, "resetId");
  const branchId: unknown = Reflect.get(value, "branchId");
  const dispatchFirst: unknown = Reflect.get(value, "dispatchFirst");
  return (
    typeof length === "number" &&
    typeof historyStart === "number" &&
    Number.isSafeInteger(length) &&
    Number.isSafeInteger(historyStart) &&
    historyStart >= 0 &&
    historyStart <= length &&
    (resetId === null || typeof resetId === "string") &&
    (branchId === null || typeof branchId === "string") &&
    typeof Reflect.get(value, "hasMessages") === "boolean" &&
    (dispatchFirst === null || (typeof dispatchFirst === "object" && dispatchFirst !== null))
  );
}

/** The newest Dispatch instructions entry of `entries` from `start` up to `end`, if any. */
function newestDispatchFirst(
  entries: readonly unknown[],
  start: number,
  end: number
): HostEntry | undefined {
  for (let index = end - 1; index >= start; index -= 1) {
    const entry = fields(entries[index]);
    if (entry?.type === "custom" && entry.customType === DISPATCH_FIRST_ENTRY) return entry;
  }
  return undefined;
}

/** `prefix` followed by `entries`, the next entries of the branch: what a record whose cut
 *  follows them keeps. A `/clear` among `entries` starts the view over at it; `start` is where
 *  the latest one leaves them (`transcriptHistoryStart`), for a caller that already has it. */
function branchPrefix(
  prefix: BranchPrefix,
  entries: readonly unknown[],
  start = transcriptHistoryStart(entries)
): BranchPrefix {
  const cleared = start > 0;
  return {
    length: prefix.length + entries.length,
    historyStart: cleared ? prefix.length + start : prefix.historyStart,
    resetId: cleared ? (transcriptResetId(entries, start) ?? null) : prefix.resetId,
    branchId: transcriptBranchId(entries, start) ?? (cleared ? null : prefix.branchId),
    hasMessages:
      transcriptMayHaveHistory(entries, start, entries.length) || (!cleared && prefix.hasMessages),
    dispatchFirst:
      newestDispatchFirst(entries, start, entries.length) ??
      (cleared ? null : prefix.dispatchFirst),
  };
}

/** The view of the branch `prefix` and then `entries` make, whose live context is `live`, a
 *  suffix of `entries` (`liveContext`). */
function branchView(
  prefix: BranchPrefix,
  entries: readonly unknown[],
  live: readonly unknown[]
): TranscriptBranchView {
  const start = transcriptHistoryStart(entries);
  const liveStart = Math.max(start, entries.length - live.length);
  const through = branchPrefix(prefix, entries, start);
  return {
    leaf: transcriptBranchLeaf(entries),
    historyStart: through.historyStart,
    resetId: through.resetId ?? undefined,
    branchId: through.branchId ?? undefined,
    hasEarlier:
      (start === 0 && prefix.hasMessages) || transcriptMayHaveHistory(entries, start, liveStart),
    live: entries.slice(liveStart),
    dispatchFirst:
      newestDispatchFirst(entries, start, liveStart) ??
      (start === 0 ? (prefix.dispatchFirst ?? undefined) : undefined),
  };
}

/** The view of `branch`, a whole branch, root first: the reading `liveContextReducer` answers
 *  from a resumed session's record and loaded tail. */
export function transcriptBranchView(branch: readonly unknown[]): TranscriptBranchView {
  return branchView(NO_PREFIX, branch, liveContext(branch));
}

/** The entries of the branch `transcriptMessages` reads to project `view`: its Dispatch
 *  instructions entry before the live context, if any, then the live context. */
export function transcriptViewBranch(view: TranscriptBranchView): readonly unknown[] {
  return view.dispatchFirst === undefined ? view.live : [view.dispatchFirst, ...view.live];
}

interface LiveState {
  entries: HostEntry[];
  bounded: boolean;
  /** What the bound kept of the entries before the loaded cut (`BranchPrefix`). */
  before: BranchPrefix;
}

/** The pictures of the host's current transcript context, shared by stream and picture
 *  restoration, and the branch view the stream's ring restores from and observes moves against.
 *  `pictures` reads the live bodies when it is first read, and only then, so a reader of the
 *  branch alone reads no body; a reader of the pictures reads them inside its `readHistory`
 *  read, where a fence on a body loads the older entries before any effect. */
export interface LiveContext {
  readonly pictures: readonly string[];
  readonly branch: TranscriptBranchView;
}

/** Reads only live bodies. A record stores no pre-cut bodies: its cut and compaction are in the
 *  host's loaded tail. A later compaction asking for an older body raises the fence; one whose
 *  `firstKeptEntryId` is empty keeps no entry, and `liveContext` starts at it. The branch view's
 *  marker, `/clear` and Dispatch instructions entry survive the cut as the record's
 *  `BranchPrefix`. */
export function liveContextReducer(fence: HistoryFence): SessionReducer<LiveState, LiveContext> {
  return {
    id: "pi-envoy.live-context",
    version: 3,
    scope: "path",
    retains:
      "live transcript context from the host's compaction cut or reset boundary; no pre-cut bodies; of the entries before the cut, their count, the latest reset's place and id, the agent stream branch marker after it, whether a message follows it and the newest Dispatch instructions entry after it",
    init: () => ({ entries: [], bounded: false, before: { ...NO_PREFIX } }),
    step(state, entry) {
      state.entries.push(entry);
    },
    bound: (state) => ({
      entries: [],
      bounded: true,
      before: branchPrefix(state.before, state.entries),
    }),
    read(state) {
      if (state.bounded) {
        let found = false;
        for (let index = state.entries.length - 1; index >= 0; index--) {
          const entry = state.entries[index];
          if (entry?.type === "reset_boundary") {
            found = true;
            break;
          }
          if (entry?.type !== "compaction") continue;
          const kept = entry.firstKeptEntryId;
          if (
            typeof kept === "string" &&
            kept !== "" &&
            kept !== entry.id &&
            !state.entries.slice(0, index).some((candidate) => candidate.id === kept)
          ) {
            throw fence(
              "read pi-envoy.live-context (a compaction keeping entries before the loaded cut)"
            );
          }
          found = true;
          break;
        }
        // The tail from a record's cut holds the record's own compaction, so a tail without a
        // boundary is entries that do not match the record, not a read the bound planned for.
        if (!found) throw fence("read pi-envoy.live-context (no loaded context boundary)", false);
      }
      const live = liveContext(state.entries);
      let pictures: readonly string[] | undefined;
      return {
        get pictures() {
          pictures ??= transcriptPictures(live);
          return pictures;
        },
        branch: branchView(state.before, state.entries, live),
      };
    },
    validate: (state): state is LiveState =>
      typeof state === "object" &&
      state !== null &&
      "entries" in state &&
      Array.isArray(state.entries) &&
      state.entries.every((entry: unknown) => typeof entry === "object" && entry !== null) &&
      "bounded" in state &&
      typeof state.bounded === "boolean" &&
      "before" in state &&
      isBranchPrefix(state.before),
  };
}
