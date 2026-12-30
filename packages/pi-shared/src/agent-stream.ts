import { randomBytes } from "node:crypto";
import {
  AGENT_STREAM_EVENT_ID_PREFIX,
  AGENT_STREAM_HISTORY_PROBE,
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_PROTOCOL,
  AGENT_STREAM_REPLAY_WAIT_MS,
  AGENT_STREAM_REPLY_MAX_BYTES,
  AGENT_STREAM_TRANSCRIPT_SEQ,
  AGENT_STREAM_WATCH_TTL_MS,
  AGENT_STREAM_WORK_LIMITS,
  type AgentStreamCommand,
  type AgentStreamConversationFrame,
  type AgentStreamDeliveredMessage,
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
  type AgentStreamPlanEntry,
  type AgentStreamPlanFrame,
  type AgentStreamReplay,
  type AgentStreamReplayNeededFrame,
  type AgentStreamSettings,
  type AgentStreamSettingsReported,
  type AgentStreamSettingsUnreported,
  type AgentStreamSubagent,
  type AgentStreamSubagentsFrame,
  type AgentStreamTurnFrame,
  agentStreamFramesSubject,
  agentStreamPiCardId,
  agentStreamSubagentEnded,
  capAgentStreamText,
  isAgentStreamHistoryCursor,
  isTypableCommandName,
  type TranscriptSources,
} from "@legion/contracts";
import type { AgentStreamBackgroundJob } from "@legion/contracts/agent-stream";
import type { ContextUsage } from "@legion/pi-shared/pi-types";
import {
  type AgentStreamHistoryRead,
  type AgentStreamHistorySource,
  buildHistoryPage,
  ConversationOrder,
  type ConversationRow,
  compareHistory,
  type HistoryBoundary,
  historyCursor,
  historyTie,
  JSON_ARRAY_BYTES,
  jsonBytes,
  type OrderedHistoryEntry,
  placedLast,
  readHistoryCursor,
  selectHistoryPage,
  selectRestoreTail,
  type TranscriptEntry,
  TranscriptRows,
  type UncountedRows,
} from "./agent-stream-history";
import {
  type ImagePlace,
  imageCursor,
  imageDigest,
  imagePiece,
  isImageCursor,
  type MintImageCursor,
  PictureHold,
  readImageCursor,
  rowImageData,
} from "./agent-stream-images";
import {
  bodyCallsTool,
  copied,
  DESCRIBED_LIMIT,
  frameOf,
  type FramePresentation,
  type FrameResult,
  type HostMessage,
  type ReadableMessage,
  type RenderFailure,
  type RenderedBody,
  renderBody,
  type RowFacts,
  type Serialized,
  stamped,
  storedMessageFacts,
  storedPictures,
} from "./agent-stream-render";
import {
  type AgentStreamToolDescriber,
  type AgentStreamToolFrames,
  callsTool,
  TOOL_STARTS_KEPT,
} from "./agent-stream-tools";
import { LoopSlice } from "./loop-slice";
import { storedFacts, storedTag, stringField } from "./read-once";

export { agentStreamCard, type AgentStreamCard } from "./agent-stream-render";

export type { AgentStreamHistoryRead, AgentStreamHistorySource } from "./agent-stream-history";
export { conversationPlace } from "./agent-stream-history";

export interface AgentStreamEvent {
  readonly role: "event";
  readonly id: string;
  readonly timestamp: number | undefined;
  readonly origin: string;
  readonly readBackgroundJobs?: () => Iterable<AgentStreamBackgroundJob>;
  readonly hiddenWhenEmpty?: true;
  readonly note?: true;
  readonly sourceEntryId?: string;
  readonly content?: unknown;
}

export interface AgentStreamPosition {
  readonly at: number;
}

export interface PositionedAgentStreamEvent {
  readonly event: AgentStreamEvent;
  readonly position: AgentStreamPosition;
}

interface LiveRow {
  readonly message: ReadableMessage;
  readonly dispatchMessageId?: string | undefined;
  readonly supersedes?: readonly string[] | undefined;
}

interface RingEntry extends OrderedHistoryEntry {
  readonly historyTie: string;
  readonly body: RenderedBody | undefined;
  readonly live?: LiveRow | undefined;
  readonly committed: boolean;
  readonly role: string;
  readonly seq: number;
  readonly timestamp: number;
  readonly written: boolean;
  readonly settled: boolean;
  readonly publishedAt?: number | undefined;
  readonly startDue?: string | undefined;
  readonly readable: boolean;
  readonly charge: number;
}

export const AGENT_STREAM_RING_BYTES = 4 * AGENT_STREAM_LIMITS.historyBytes;
export const ROW_FIXED_BYTES = 384;
const TOOL_ID_MAX_CHARS = 256;
const MAX_DEFERRED_REPLIES = 8;

function bodyBytes(body: RenderedBody | undefined): number {
  return body === undefined ? 0 : body.plain.byteLength + (body.described?.byteLength ?? 0) + (body.pictures?.byteLength ?? 0);
}

export function storedAgentStreamRow(row: Omit<RingEntry, "historyTie" | "charge">): RingEntry {
  const key = copied(row.key);
  const tie = copied(historyTie(row));
  const { body, live } = row;
  const liveId = live?.dispatchMessageId?.length ?? 0;
  const liveIds = live?.supersedes?.reduce((size, id) => size + id.length, 0) ?? 0;
  const charge = ROW_FIXED_BYTES +
    2 * (key.length + tie.length + (body?.noteSource?.length ?? 0) + liveId + liveIds) +
    bodyBytes(body) + 8 * (body?.markers?.texts.length ?? 0);
  return { ...row, key, historyTie: tie, charge };
}

interface DeferredReplay {
  readonly sessionID: string;
  readonly deadline: number;
  readonly resolve: (reply: AgentStreamReplay) => void;
  ready: boolean;
}

export interface AgentStreamPublisherDeps {
  readonly publish: (subject: string, payload: string) => void;
  readonly now: () => number;
  readonly transcriptSources: () => TranscriptSources;
  readonly journalOrder?: boolean;
  readonly failed?: (error: unknown, work: "ordering" | "starts" | RenderFailure) => void;
  readonly ringBytes?: number;
  readonly describeTools?: AgentStreamToolDescriber;
  readonly schedule?: (run: () => void, ms: number) => void;
}

const ORDER_UNSLICED_MESSAGES = 1_024;

interface ImageRead {
  readonly data: string | undefined;
  readonly transcriptSources?: TranscriptSources;
}

interface AttachedHistory {
  readonly framesSubject: string;
  readonly sessionID: string;
  readonly readPage: (boundary: HistoryBoundary) => Promise<AgentStreamHistoryPage | undefined>;
  readonly readImage: (place: ImagePlace) => Promise<ImageRead | undefined>;
  readonly hasEarlier: () => boolean;
  readonly resolvesCommitted: boolean;
  readonly secret: Uint8Array;
  readonly cursorPrefix: string;
  unwatchedThrough: number;
  announcedUnwatchedThrough: number | undefined;
}

interface TranscriptWalk {
  readonly order: ConversationOrder;
  readonly walked: Map<string, number>;
  readonly priorTo: number;
  readonly restartAt: string | undefined;
}

function transcriptWalk(priorTo = Number.POSITIVE_INFINITY, restartAt?: string): TranscriptWalk {
  return { order: new ConversationOrder(), priorTo, restartAt, walked: new Map() };
}

interface PageIndex {
  readonly history: AttachedHistory;
  readonly source: WeakRef<readonly unknown[]>;
  readonly generation: number;
  readonly walk: TranscriptWalk;
  readonly rows: TranscriptRows;
  read: number;
}

const ENVOY_CARD = "envoy-message";

export interface DispatchMessageCardDetails {
  readonly dispatchMessageId: string;
}

type TurnStateOf<Frame> = Frame extends AgentStreamTurnFrame
  ? Omit<Frame, "v" | "kind" | "seq">
  : never;

export type AgentStreamTurnState = TurnStateOf<AgentStreamTurnFrame>;

export type AgentStreamSettingsState =
  | Omit<AgentStreamSettingsReported, "v" | "kind" | "seq">
  | Omit<AgentStreamSettingsUnreported, "v" | "kind" | "seq">;

export type AgentStreamContextState = Omit<
  Extract<AgentStreamFrame, { kind: "context" }>,
  "v" | "kind" | "seq"
>;

export type AgentStreamContextTiming = Required<
  Pick<AgentStreamContextState, "interval" | "at" | "readAt">
>;

type AgentStreamContextSlot =
  | Omit<Extract<AgentStreamFrame, { kind: "context" }>, "v" | "seq">
  | Omit<Extract<AgentStreamFrame, { kind: "context-cleared" }>, "v" | "seq">;

const encoder = new TextEncoder();

type AgentStreamStateFrame = Exclude<
  AgentStreamFrame,
  { kind: "conversation-cleared" | "message" | "tool-result" }
>;
type ConversationCleared = Extract<AgentStreamFrame, { kind: "conversation-cleared" }>;

const EMPTY_COMMANDS: readonly AgentStreamCommand[] = [];

interface ListedCommands {
  readonly commands: readonly AgentStreamCommand[];
  readonly commandJson: readonly string[];
  readonly prefixBytes: readonly number[];
}

const SEQ_PER_MS = 1_000;

export function modelReference(provider: unknown, id: unknown): string | undefined {
  if (typeof id !== "string" || id === "") return undefined;
  if (typeof provider !== "string" || provider === "") return undefined;
  return `${provider}/${id}`;
}

function readModel(message: HostMessage): string | undefined {
  const model = modelReference(message.provider, message.model);
  return model === undefined
    ? undefined
    : capAgentStreamText(model, AGENT_STREAM_LIMITS.modelChars);
}

function readDelivered(value: unknown): AgentStreamDeliveredMessage | undefined {
  if (typeof value !== "object" || value === null) return undefined;
  const { body, notes, sender } = value as Record<string, unknown>;
  return typeof sender === "string" &&
    sender !== "" &&
    typeof body === "string" &&
    Array.isArray(notes) &&
    notes.every((note) => typeof note === "string")
    ? { body, notes, sender }
    : undefined;
}

function readMessage(raw: unknown, untimed?: number): ReadableMessage | null {
  if (typeof raw !== "object" || raw === null) return null;
  const message = raw as HostMessage;
  const timestamp =
    typeof message.timestamp === "number" && Number.isFinite(message.timestamp)
      ? message.timestamp
      : untimed;
  if (typeof message.role !== "string" || timestamp === undefined) return null;
  return {
    delivered: message.role === "user" ? readDelivered(message.delivered) : undefined,
    host: message,
    isError: message.isError === true,
    model: readModel(message),
    role: message.role,
    timestamp,
    toolCallId: typeof message.toolCallId === "string" ? message.toolCallId : undefined,
    toolName: typeof message.toolName === "string" ? message.toolName : undefined,
    tag: readTag(message),
  };
}

function readTag(message: HostMessage): string | undefined {
  if (message.role === "user" || message.role === "custom") return storedTag(message);
  return typeof message.tag === "string" ? message.tag : undefined;
}

function streamedCard(host: HostMessage): boolean {
  if (host.customType !== ENVOY_CARD || host.display !== true) return false;
  const { details } = storedFacts(host);
  return (
    stringField(details, "dispatchMessageId") === undefined || details?.["localNotice"] !== true
  );
}

function keyFor(message: ReadableMessage): string | null {
  if (message.role === "toolResult") {
    return message.toolCallId === undefined ? null : `t:${message.toolCallId}`;
  }
  const id = stringField(message.host, "streamId");
  if ((message.role === "user" || message.role === "assistant") && id !== undefined) {
    return `m:${id}`;
  }
  if (message.role === "assistant") return `m:a${message.timestamp}`;
  if (message.role === "event") {
    const { id, origin } = message.host;
    return typeof id === "string" && id !== "" && typeof origin === "string" && origin !== ""
      ? `m:${AGENT_STREAM_EVENT_ID_PREFIX}${id}`
      : null;
  }
  if (message.role === "custom") {
    if (!streamedCard(message.host)) return null;
    const { cardKey } = storedFacts(message.host);
    return cardKey === undefined ? null : `m:${agentStreamPiCardId(message.timestamp, cardKey)}`;
  }
  if (message.role !== "user") return null;
  return message.tag === undefined
    ? `m:u${message.timestamp}`
    : `m:u${message.timestamp}:${message.tag}`;
}

interface Slot {
  readonly key: string;
  readonly message: ReadableMessage;
  readonly place?: number;
}

function readSlot(raw: unknown, place: number | undefined): Slot | null {
  const message = readMessage(raw, place);
  const key = message === null ? null : keyFor(message);
  return message === null || key === null ? null : { key, message };
}

export function agentStreamKey(raw: unknown): string | null {
  return readSlot(raw, undefined)?.key ?? null;
}

function workText(text: string): string {
  return capAgentStreamText(text, AGENT_STREAM_WORK_LIMITS.textChars);
}

function workEntry({
  blocker,
  content,
  phase,
  status,
}: AgentStreamPlanEntry): AgentStreamPlanEntry {
  return {
    content: workText(content),
    status,
    ...(phase !== undefined && { phase: workText(phase) }),
    ...(blocker !== undefined && { blocker: workText(blocker) }),
  };
}

function workSubagent(subagent: AgentStreamSubagent): AgentStreamSubagent {
  const { activity, agent, endedAt, startedAt, toolCount, transcriptCursor } = subagent;
  return {
    id: workText(subagent.id),
    title: workText(subagent.title),
    state: subagent.state,
    ...(agent !== undefined && { agent: workText(agent) }),
    ...(activity !== undefined && { activity: workText(activity) }),
    ...(startedAt !== undefined && { startedAt }),
    ...(endedAt !== undefined && { endedAt }),
    ...(toolCount !== undefined && { toolCount }),
    ...(isAgentStreamHistoryCursor(transcriptCursor) && { transcriptCursor }),
  };
}

function keptSubagents(subagents: readonly AgentStreamSubagent[]): AgentStreamSubagent[] {
  const active = subagents.filter((subagent) => !agentStreamSubagentEnded(subagent));
  const ended = subagents
    .filter(agentStreamSubagentEnded)
    .sort((left, right) => (right.endedAt ?? 0) - (left.endedAt ?? 0));
  const kept = new Set([...active, ...ended].slice(0, AGENT_STREAM_WORK_LIMITS.subagents));
  return subagents.filter((subagent) => kept.has(subagent));
}

export class AgentStreamPublisher {
  readonly #deps: AgentStreamPublisherDeps;
  readonly #history = new Map<string, RingEntry>();
  readonly #pictures = new PictureHold();
  readonly #budget: number;
  #ringBytes = 0;
  #liveKey: string | undefined;
  #generation = 0;
  readonly #deferred = new Set<DeferredReplay>();
  #replayTimer: ReturnType<typeof setTimeout> | undefined;
  #owesRecovery = false;
  #startsScheduled = false;
  #historySource: AttachedHistory | undefined;
  #historyEvicted = false;
  #order = new ConversationOrder();
  #pendingOrder: (() => Iterable<unknown> | undefined) | undefined;
  #ordering: Generator<undefined, boolean> | undefined;
  #armWhenOrdered = false;
  #observedThrough = 0;
  #pageIndex: PageIndex | undefined;
  #conversation: AgentStreamConversationFrame | undefined;
  #seq: number;
  #cleared: ConversationCleared | undefined;
  #watchedUntil = 0;
  #listedCommands: ListedCommands | undefined;
  #commands: readonly AgentStreamCommand[] | undefined;
  #commandsSeq = 0;
  #fitListed: ListedCommands | undefined;
  #turn: AgentStreamTurnFrame | undefined;
  #turnJson: string | undefined;
  #settings: AgentStreamSettingsState | undefined;
  #settingsSeq = 0;
  #settingsJson: string | undefined;
  #context: AgentStreamContextSlot | undefined;
  #contextSeq = 0;
  #contextJson: string | undefined;
  #plan: AgentStreamPlanFrame | undefined;
  #planJson: string | undefined;
  #subagents: AgentStreamSubagentsFrame | undefined;
  #subagentsJson: string | undefined;
  readonly #toolStarts = new Map<string, number>();
  readonly #toolEnds = new Set<string>();
  readonly #tools: AgentStreamToolFrames;

  constructor(deps: AgentStreamPublisherDeps) {
    this.#deps = deps;
    this.#budget = deps.ringBytes ?? AGENT_STREAM_RING_BYTES;
    if (!Number.isSafeInteger(this.#budget) || this.#budget <= 0) throw new RangeError("Invalid agent stream ring budget");
    this.#seq = Math.trunc(deps.now()) * SEQ_PER_MS;
    this.#tools = {
      calls: new WeakMap(),
      describer: deps.describeTools,
      ended: this.#toolEnds,
      started: this.#toolStarts,
    };
  }

  get retainedBytes(): number {
    return this.#ringBytes + this.#pictures.retained().bytes;
  }

  *retainedRows(): Generator<{ key: string; bytes: number; charge: number }> {
    for (const { key, body, charge } of this.#history.values()) {
      yield { key, bytes: bodyBytes(body), charge };
    }
  }

  retained() {
    const ids = new Set([...this.#toolStarts.keys(), ...this.#toolEnds]);
    let toolBytes = 0;
    for (const id of ids) toolBytes += id.length * 2;
    return {
      rows: { count: this.#history.size, bytes: this.#ringBytes },
      pictures: this.#pictures.retained(),
      toolIds: { count: ids.size, bytes: toolBytes },
      pageIndex: this.#pageIndex?.rows.retained() ?? { rows: 0, bytes: 0 },
    };
  }

  noteViewer(): void {
    if (this.#pendingOrder === undefined) {
      this.#arm();
      return;
    }
    this.#armWhenOrdered = true;
    if (this.#ordering === undefined) this.#continueOrdering(false);
  }

  requestReplay(sessionID: string, ready?: Promise<unknown>): AgentStreamReplay | Promise<AgentStreamReplay> {
    this.noteViewer();
    if (ready === undefined && this.#pendingOrder === undefined && this.watched) return this.replay(sessionID);
    if (this.#deferred.size >= MAX_DEFERRED_REPLIES) {
      this.#owesRecovery = true;
      return this.#emptyReplay(sessionID);
    }
    return new Promise((resolve) => {
      const entry = { sessionID, resolve, deadline: performance.now() + AGENT_STREAM_REPLAY_WAIT_MS, ready: ready === undefined };
      this.#deferred.add(entry);
      this.#scheduleReplayDeadline();
      if (ready !== undefined) {
        const restored = () => {
          entry.ready = true;
          if (!this.#deferred.has(entry) && !this.#owesRecovery) return;
          this.noteViewer();
          if (this.watched && this.#pendingOrder === undefined) {
            this.#recoveryNotice();
            this.#resolveReplays();
          }
        };
        void ready.then(restored, restored);
      }
    });
  }

  #emptyReplay(sessionID: string): AgentStreamReplay {
    return { frames: [], session_id: sessionID, transcriptSources: this.#deps.transcriptSources(), v: AGENT_STREAM_PROTOCOL };
  }

  #scheduleReplayDeadline(): void {
    if (this.#replayTimer !== undefined) clearTimeout(this.#replayTimer);
    this.#replayTimer = undefined;
    const first = this.#deferred.values().next().value;
    if (first === undefined) return;
    this.#replayTimer = setTimeout(() => {
      const at = performance.now();
      for (const entry of this.#deferred) {
        if (entry.deadline > at) break;
        this.#deferred.delete(entry);
        this.#owesRecovery = true;
        entry.resolve(this.#emptyReplay(entry.sessionID));
      }
      this.#scheduleReplayDeadline();
    }, Math.max(0, Math.ceil(first.deadline - performance.now())));
  }

  #resolveReplays(reset = false): void {
    for (const entry of this.#deferred) {
      if (!reset && !entry.ready) continue;
      this.#deferred.delete(entry);
      if (reset) this.#owesRecovery = true;
      entry.resolve(reset ? this.#emptyReplay(entry.sessionID) : this.replay(entry.sessionID));
    }
    this.#scheduleReplayDeadline();
  }

  #recoveryNotice(publish = true): void {
    if (!this.#owesRecovery || this.#historySource === undefined) return;
    this.#historySource.unwatchedThrough = ++this.#seq;
    this.#owesRecovery = false;
    if (publish) this.publishState(this.#historySource.framesSubject);
  }

  #arm(): void {
    if (!this.watched) this.#pageIndex = undefined;
    this.#watchedUntil = this.#deps.now() + AGENT_STREAM_WATCH_TTL_MS;
    this.#observedThrough = this.#seq;
    this.#armWhenOrdered = false;
  }

  publishState(subject: string): void {
    this.#announce(subject, true);
  }

  publishSources(subject: string): void {
    this.#announce(subject, false);
  }

  #announce(subject: string, work: boolean): void {
    if (!this.watched) return;
    if (this.#conversation !== undefined) {
      this.#publishState(subject, this.#conversation);
    }
    if (this.#turn !== undefined) {
      this.#publishState(subject, this.#turn);
    }
    if (this.#settings !== undefined) {
      this.#publishState(subject, this.#settingsFrame(this.#settings));
    }
    if (this.#context !== undefined) {
      this.#publishState(subject, this.#contextFrame(this.#context));
    }
    if (this.#commands !== undefined) {
      this.#publishState(subject, this.#commandsFrame(this.#commands));
    }
    if (work) this.publishWork(subject);
    const history = this.#attachedHistory(subject);
    if (history === undefined) return;
    const seq = history.unwatchedThrough;
    if (seq === history.announcedUnwatchedThrough) return;
    const notice: AgentStreamReplayNeededFrame = {
      kind: "replay-needed",
      seq,
      v: AGENT_STREAM_PROTOCOL,
    };
    this.#publishState(subject, notice);
    history.announcedUnwatchedThrough = seq;
  }

  #publishState(
    subject: string,
    frame: AgentStreamStateFrame | AgentStreamReplayNeededFrame
  ): void {
    this.#deps.publish(
      subject,
      JSON.stringify({ ...frame, transcriptSources: this.#deps.transcriptSources() })
    );
  }

  publishWork(subject: string): void {
    if (!this.watched) return;
    for (const frame of [this.#plan, this.#subagents]) {
      if (frame !== undefined) this.#publishState(subject, frame);
    }
  }

  get watched(): boolean {
    return this.#deps.now() < this.#watchedUntil;
  }

  attachHistory<M, Body>(
    sessionID: string,
    source: AgentStreamHistorySource<M, Body>,
    hasEarlier: () => boolean = () => false,
    secret: Uint8Array = randomBytes(32),
    cursorPrefix = ""
  ): void {
    this.#seq += 1;
    const history: AttachedHistory = {
      framesSubject: agentStreamFramesSubject(sessionID),
      hasEarlier,
      resolvesCommitted: source.resolvesCommitted === true,
      readPage: async (boundary) => {
        const generation = this.#generation;
        const transcript = await source.read();
        if (transcript === undefined || generation !== this.#generation || this.#attachedHistory() !== history || !this.watched) {
          return undefined;
        }
        const page = await this.#transcriptPage(history, boundary, transcript);
        if (page === undefined || transcript.transcriptSources === undefined) return page;
        return { ...page, transcriptSources: transcript.transcriptSources() };
      },
      readImage: async (place) => {
        const generation = this.#generation;
        const transcript = await source.read();
        if (transcript === undefined || generation !== this.#generation || this.#attachedHistory() !== history || !this.watched) {
          return undefined;
        }
        const data = await this.#transcriptImage(history, place, transcript);
        if (data === undefined || transcript.transcriptSources === undefined) return { data };
        return { data, transcriptSources: transcript.transcriptSources() };
      },
      cursorPrefix,
      secret,
      sessionID,
      unwatchedThrough: this.#seq,
      announcedUnwatchedThrough: undefined,
    };
    this.#generation += 1;
    this.#historySource = history;
    this.#pageIndex = undefined;
  }

  #attachedHistory(framesSubject?: string): AttachedHistory | undefined {
    const history = this.#historySource;
    return framesSubject === undefined || history?.framesSubject === framesSubject
      ? history
      : undefined;
  }

  #needsTranscript(history: AttachedHistory): boolean {
    return this.#historyEvicted || history.hasEarlier();
  }

  setConversation(subject: string, id: string, changed = false): void {
    if (this.#conversation?.id === id) return;
    this.#seq += 1;
    this.#conversation = {
      id,
      kind: "conversation",
      seq: this.#seq,
      v: AGENT_STREAM_PROTOCOL,
      ...(changed && { changed: true as const }),
    };
    if (changed && this.watched) this.#publishState(subject, this.#conversation);
  }

  resetConversation(): void {
    this.#forgetConversation();
    this.#historySource = undefined;
    this.#historyEvicted = false;
    this.#conversation = undefined;
    this.#cleared = undefined;
  }

  reset(): void {
    this.resetConversation();
    this.#watchedUntil = 0;
    this.#armWhenOrdered = false;
    this.#listedCommands = undefined;
    this.#commands = undefined;
    this.#fitListed = undefined;
    this.#turn = undefined;
    this.#turnJson = undefined;
    this.#settings = undefined;
    this.#settingsJson = undefined;
    this.#context = undefined;
    this.#contextJson = undefined;
    this.#plan = undefined;
    this.#planJson = undefined;
    this.#subagents = undefined;
    this.#subagentsJson = undefined;
  }

  replaceConversation(
    subject: string,
    messages?: readonly unknown[],
    dispatchMessageIdOf?: (message: unknown) => string | undefined,
    publish = true
  ): void {
    this.#forgetConversation();
    this.#cleared = { kind: "conversation-cleared", seq: ++this.#seq, v: AGENT_STREAM_PROTOCOL };
    this.#fitCommands(subject);
    const announced = messages !== undefined && this.restore(messages, dispatchMessageIdOf);
    if (publish && !announced) this.publishReplacement(subject);
  }

  #forgetConversation(): void {
    this.#generation += 1;
    for (const key of this.#history.keys()) this.#drop(key);
    this.#pictures.clear();
    this.#toolStarts.clear();
    this.#toolEnds.clear();
    this.#resolveReplays(true);
    this.#order.reset();
    this.#pendingOrder = undefined;
    this.#ordering = undefined;
    this.#pageIndex = undefined;
    this.#historyEvicted = false;
  }

  publishReplacement(subject: string): void {
    if (this.#cleared !== undefined) this.#publishHistory(subject, 0);
  }

  backfill(subject: string, rows: readonly PositionedAgentStreamEvent[]): void {
    if (rows.length === 0) return;
    const before = this.#seq;
    for (const { event, position } of rows) {
      const slot = readSlot(event, position.at);
      if (slot === null) continue;
      const { key } = slot;
      const previous = this.#history.get(key);
      if (previous !== undefined) {
        if (previous.publishedAt === undefined) this.#put({ ...previous, seq: ++this.#seq });
        continue;
      }
      this.#order.count({ at: position.at, key });
      if (this.#wouldDrop(key, position.at)) {
        this.#historyEvicted = true;
        continue;
      }
      const body = this.#render(slot.message, key, undefined, [], false);
      if (body === undefined) continue;
      const row = this.#fitRow(storedAgentStreamRow({
        at: position.at, key, body, committed: false, role: "event", seq: ++this.#seq,
        timestamp: slot.message.timestamp, written: true, settled: true, readable: true,
      }));
      if (row !== undefined) this.#put(row);
    }
    this.#publishHistory(subject, before);
  }

  #publishHistory(subject: string, after: number): void {
    if (!this.watched) return;
    const sent = new Set<number>();
    const jsonBySeq = new Map<number, string>();
    for (const frame of this.#replay("", this.#attachedHistory(subject), after, jsonBySeq).frames) {
      if (frame.seq <= after) continue;
      if (frame.kind === "conversation-cleared") this.#deps.publish(subject, JSON.stringify(frame));
      else if (frame.kind === "message" || frame.kind === "tool-result") {
        const json = jsonBySeq.get(frame.seq);
        if (json === undefined) continue;
        this.#deps.publish(subject, json);
        sent.add(frame.seq);
      }
    }
    const now = this.#deps.now();
    for (const entry of this.#history.values()) {
      if (sent.has(entry.seq)) this.#put({ ...entry, publishedAt: now });
    }
  }

  setTurn(subject: string, state: AgentStreamTurnState): void {
    const json = JSON.stringify(
      Object.fromEntries(Object.entries(state).sort(([left], [right]) => left.localeCompare(right)))
    );
    if (json === this.#turnJson) return;
    this.#turnJson = json;
    this.#seq += 1;
    this.#turn = { ...state, kind: "turn", seq: this.#seq, v: AGENT_STREAM_PROTOCOL };
    if (this.watched) this.#publishState(subject, this.#turn);
    this.#fitCommands(subject);
  }

  setCommands(subject: string, commands: readonly AgentStreamCommand[]): void {
    const seen = new Set<string>();
    const listed: AgentStreamCommand[] = [];
    const commandJson: string[] = [];
    const prefixBytes = [0];
    let bytes = 0;
    for (const command of commands) {
      if (listed.length >= AGENT_STREAM_LIMITS.commands) break;
      const name = command.name;
      if (name.length > AGENT_STREAM_LIMITS.commandNameChars) continue;
      if (!isTypableCommandName(name) || seen.has(name)) continue;
      seen.add(name);
      const normalized: AgentStreamCommand = {
        name,
        source: command.source,
        ...(command.description !== undefined && {
          description: capAgentStreamText(
            command.description,
            AGENT_STREAM_LIMITS.commandDescriptionChars
          ),
        }),
        ...(command.terminalOnly === true && { terminalOnly: true as const }),
      };
      const json = JSON.stringify(normalized);
      bytes += encoder.encode(json).length + (listed.length === 0 ? 0 : 1);
      commandJson.push(json);
      prefixBytes.push(bytes);
      listed.push(normalized);
    }
    this.#listedCommands = { commandJson, commands: listed, prefixBytes };
    this.#fitCommands(subject);
  }

  setSettings(subject: string, settings: AgentStreamSettingsState): void {
    const kept: AgentStreamSettingsState = settings.reported
      ? {
          ...(settings.model !== undefined && { model: settings.model }),
          models: [...settings.models],
          reported: true,
          thinking:
            settings.thinking === null
              ? null
              : { level: settings.thinking.level, levels: [...settings.thinking.levels] },
        }
      : { reported: false };
    const json = JSON.stringify(kept);
    if (json === this.#settingsJson) return;
    this.#settings = kept;
    this.#settingsJson = json;
    this.#seq += 1;
    this.#settingsSeq = this.#seq;
    if (this.watched) this.#publishState(subject, this.#settingsFrame(kept));
    this.#fitCommands(subject);
  }

  setContext(
    subject: string,
    usage: ContextUsage | undefined,
    timing?: AgentStreamContextTiming
  ): void {
    if (usage === undefined || !(usage.contextWindow > 0)) {
      if (this.#context?.kind === "context-cleared") return;
      this.#context = { kind: "context-cleared", ...timing };
      this.#contextJson = undefined;
    } else {
      if (typeof usage.percent !== "number" && !(usage.tokens > 0)) return;
      const figures = { contextWindow: usage.contextWindow, tokens: usage.tokens };
      const json = JSON.stringify(figures);
      if (json === this.#contextJson) return;
      this.#context = { kind: "context", ...figures, ...timing };
      this.#contextJson = json;
    }
    this.#seq += 1;
    this.#contextSeq = this.#seq;
    if (this.watched) {
      this.#publishState(subject, this.#contextFrame(this.#context));
    }
    this.#fitCommands(subject);
  }

  setPlan(subject: string, entries: readonly AgentStreamPlanEntry[]): void {
    const kept = entries.slice(0, AGENT_STREAM_WORK_LIMITS.planEntries).map(workEntry);
    const omitted = entries.length - kept.length;
    const json = JSON.stringify([kept, omitted]);
    if (json === this.#planJson) return;
    this.#planJson = json;
    this.#seq += 1;
    this.#plan = {
      entries: kept,
      kind: "plan",
      ...(omitted > 0 && { omitted }),
      seq: this.#seq,
      v: AGENT_STREAM_PROTOCOL,
    };
    if (this.watched) this.#publishState(subject, this.#plan);
  }

  setSubagents(subject: string, subagents: readonly AgentStreamSubagent[]): void {
    const kept = keptSubagents(subagents).map(workSubagent);
    const omitted = subagents.length - kept.length;
    const json = JSON.stringify([kept, omitted]);
    if (json === this.#subagentsJson) return;
    this.#subagentsJson = json;
    this.#seq += 1;
    this.#subagents = {
      kind: "subagents",
      ...(omitted > 0 && { omitted }),
      seq: this.#seq,
      subagents: kept,
      v: AGENT_STREAM_PROTOCOL,
    };
    if (this.watched) this.#publishState(subject, this.#subagents);
  }

  #fitCommands(subject: string): void {
    const listed = this.#listedCommands;
    if (listed === undefined) return;
    const turn = this.#turn === undefined ? 0 : jsonBytes(this.#turn) + 1;
    const settings =
      this.#settings === undefined ? 0 : jsonBytes(this.#settingsFrame(this.#settings)) + 1;
    const context =
      this.#context === undefined ? 0 : jsonBytes(this.#contextFrame(this.#context)) + 1;
    const clear = this.#cleared === undefined ? 0 : jsonBytes(this.#cleared) + 1;
    const emptyBytes = jsonBytes(this.#commandsFrame(EMPTY_COMMANDS, this.#seq + 1));
    const limit =
      AGENT_STREAM_LIMITS.historyBytes -
      JSON_ARRAY_BYTES -
      clear -
      turn -
      settings -
      context -
      emptyBytes;
    const { commandJson, commands, prefixBytes } = listed;
    const previous = this.#commands;
    const previousList = this.#fitListed;
    const sameList = listed === previousList;
    let count = sameList ? (previous?.length ?? 0) : commands.length;
    while (count > 0 && (prefixBytes[count] ?? Infinity) > limit) count -= 1;
    while (count < commands.length && (prefixBytes[count + 1] ?? Infinity) <= limit) count += 1;
    this.#fitListed = listed;
    if (
      previous?.length === count &&
      (sameList ||
        previous.every((_, index) => previousList?.commandJson[index] === commandJson[index]))
    ) {
      return;
    }
    const kept = count === commands.length ? commands : commands.slice(0, count);
    this.#commands = kept;
    this.#seq += 1;
    this.#commandsSeq = this.#seq;
    if (this.watched) this.#publishState(subject, this.#commandsFrame(kept));
  }

  #commandsFrame(
    commands: readonly AgentStreamCommand[],
    seq = this.#commandsSeq
  ): AgentStreamStateFrame {
    return { commands, kind: "commands", seq, v: AGENT_STREAM_PROTOCOL };
  }

  #settingsFrame(settings: AgentStreamSettingsState): AgentStreamSettings {
    return { ...settings, kind: "settings", seq: this.#settingsSeq, v: AGENT_STREAM_PROTOCOL };
  }

  #contextFrame(context: AgentStreamContextSlot): AgentStreamStateFrame {
    return { ...context, seq: this.#contextSeq, v: AGENT_STREAM_PROTOCOL };
  }

  record(
    subject: string,
    raw: unknown,
    streaming: boolean,
    dispatchMessageId?: string,
    source?: "journal" | "update" | AgentStreamPosition,
    written = true
  ): boolean {
    if (this.#pageIndex !== undefined && !this.watched) this.#pageIndex = undefined;
    const committed = source === "journal";
    const position = typeof source === "object" ? source.at : undefined;
    const kind = this.#kindOf(written, committed);
    const slot = position === undefined ? this.#slot(raw, kind) : readSlot(raw, position);
    if (slot === null) return false;
    const { key, message } = slot;
    const previous = this.#history.get(key);
    const live = message.role === "assistant" && streaming;
    const noteSource = message.host.sourceEntryId;
    const newNote = typeof noteSource === "string" && noteSource !== previous?.body?.noteSource;
    if (previous?.settled && (live || (message.role === "event" && !newNote))) return false;
    if (source === "update" && this.#cleared !== undefined && previous === undefined) return false;
    const current = previous?.live ?? storedMessageFacts(previous?.body);
    if (previous?.committed === true && previous.live === undefined && !newNote &&
      (dispatchMessageId === undefined || dispatchMessageId === current.dispatchMessageId)) return false;
    if (live && this.#liveKey !== undefined && this.#liveKey !== key) this.finishLive(subject);
    const firstCommit = committed && previous?.committed !== true;
    const at = this.#position(slot, kind, position, previous, firstCommit, subject);
    if (!live && previous === undefined && (committed || position !== undefined) && this.#wouldDrop(key, at)) {
      this.#historyEvicted = true;
      return false;
    }
    const dispatchId = dispatchMessageId ?? current.dispatchMessageId;
    const supersedes = current.supersedes ?? [];
    const sameId = dispatchId === current.dispatchMessageId;
    const keepFinished = !newNote && previous?.body !== undefined && (committed || previous.committed);
    let body: RenderedBody | undefined;
    let readable = previous?.readable ?? false;
    if (!live) {
      if (keepFinished) {
        body = sameId || previous.body?.idFrom !== "entry"
          ? previous.body
          : this.#replaceBody(previous, dispatchId, supersedes);
      } else {
        if (previous !== undefined) this.#pictures.release(previous.key);
        readable = written && (committed || position !== undefined);
        body = this.#render(message, key, dispatchId, supersedes, !readable);
      }
      if (body === undefined) {
        this.#drop(key);
        this.#pictures.release(key);
        return false;
      }
      if (committed && previous !== undefined && keepFinished) {
        readable = this.#commitPictures(previous, message) || readable;
      }
    }
    const publish = !firstCommit || previous === undefined || position !== undefined ||
      previous.live !== undefined || at !== previous.at || !sameId || newNote;
    const entry = this.#fitRow(storedAgentStreamRow({
      at,
      body,
      committed: committed || previous?.committed === true,
      key,
      ...(live && { live: {
        message,
        ...(dispatchId !== undefined && { dispatchMessageId: copied(dispatchId) }),
        ...(supersedes.length > 0 && { supersedes }),
      } }),
      publishedAt: previous?.publishedAt,
      readable,
      role: message.role,
      seq: publish || previous === undefined ? ++this.#seq : previous.seq,
      settled: !live,
      timestamp: keepFinished && previous !== undefined ? previous.timestamp : message.timestamp,
      written,
    }));
    if (entry === undefined) {
      this.#drop(key, true);
      this.#pictures.release(key);
      return false;
    }
    if (!this.#put(entry)) return false;
    if (message.role === "toolResult") this.#noteEnd(message.toolCallId);
    if (!publish) return false;
    this.#show(subject, entry);
    return true;
  }

  #position(
    slot: Slot,
    kind: ConversationRow,
    position: number | undefined,
    previous: RingEntry | undefined,
    firstCommit: boolean,
    subject: string
  ): number {
    const { key, message } = slot;
    if (position !== undefined) {
      if (kind === "counted") this.#order.count({ at: position, key });
      return position;
    }
    if (previous !== undefined && !(firstCommit && this.#deps.journalOrder)) return previous.at;
    const uncounted = this.#uncounted();
    const at = slot.place ?? this.#order.place(kind, message.timestamp, key, uncounted);
    if (kind === "counted") {
      for (const { at: place, draft } of this.#order.take({ at, key }, uncounted.drafts)) {
        const moved = { ...draft, at: place, seq: ++this.#seq };
        this.#put(moved);
        this.#show(subject, moved);
      }
    }
    return at;
  }

  #facts(key: string, dispatchMessageId?: string, supersedes: readonly string[] = []): RowFacts {
    return { key, dispatchMessageId, supersedes, cursorPrefix: this.#attachedHistory()?.cursorPrefix ?? "", tools: this.#tools };
  }

  #fail(work: RenderFailure, key: string): void {
    this.#deps.failed?.(new Error(`Agent stream ${work} for ${key.slice(0, 80)}`), work);
  }

  #render(
    message: ReadableMessage,
    key: string,
    id: string | undefined,
    supersedes: readonly string[],
    hold: boolean
  ): RenderedBody | undefined {
    const result = renderBody(
      { kind: "message", message },
      this.#facts(key, id, supersedes),
      hold ? { picked: ({ digest }, data) => { this.#pictures.admit(key, digest, data); } } : {}
    );
    if (result.kind === "unshowable") {
      this.#historyEvicted = true;
      this.#fail(result.reason, key);
    }
    return result.kind === "body" ? result.body : undefined;
  }

  #replaceBody(previous: RingEntry, id: string | undefined, supersedes: readonly string[]): RenderedBody | undefined {
    if (previous.body === undefined) return undefined;
    const result = renderBody({ kind: "stored", body: previous.body }, this.#facts(previous.key, id, supersedes));
    if (result.kind === "unshowable") {
      this.#historyEvicted = true;
      this.#fail(result.reason, previous.key);
    }
    return result.kind === "body" ? result.body : undefined;
  }

  #commitPictures(previous: RingEntry, message: ReadableMessage): boolean {
    if (this.#historySource?.resolvesCommitted !== true) return false;
    const pictures = storedPictures(previous.body).images;
    if (pictures === undefined) return true;
    const host = {
      role: message.role,
      content: message.host.content,
      details: message.role === "toolResult" ? message.host.details : undefined,
    };
    let readable = true;
    for (const picture of pictures) {
      if (rowImageData(host, picture) === undefined) readable = false;
      else this.#pictures.release(previous.key, picture.digest);
    }
    return readable;
  }

  discardLive(): void {
    if (this.#liveKey !== undefined) this.#drop(this.#liveKey);
  }

  finishLive(subject: string): void {
    const key = this.#liveKey;
    const previous = key === undefined ? undefined : this.#history.get(key);
    if (previous?.live === undefined) return;
    this.#drop(previous.key);
    try {
      const { message, dispatchMessageId, supersedes } = previous.live;
      const body = this.#render(message, previous.key, dispatchMessageId, supersedes ?? [], true);
      if (body === undefined) return;
      const row = this.#fitRow(storedAgentStreamRow({
        ...previous, body, live: undefined, seq: ++this.#seq, settled: true,
      }));
      if (row !== undefined && this.#put(row)) this.#show(subject, row);
    } catch (error) {
      this.#deps.failed?.(error, "frame-size");
    } finally {
      if (!this.#history.has(previous.key)) this.#pictures.release(previous.key);
    }
  }

  #noteEnd(id: string | undefined): void {
    if (id === undefined || !this.#toolStarts.has(id)) return;
    this.#toolEnds.add(copied(id));
    if (this.#toolEnds.size > TOOL_STARTS_KEPT) this.#toolEnds.delete(this.#toolEnds.values().next().value ?? id);
  }

  toolStarted(subject: string, toolCallId: string): void {
    if (this.#deps.describeTools === undefined || toolCallId.length > TOOL_ID_MAX_CHARS || this.#toolStarts.has(toolCallId)) return;
    const live = this.#liveKey === undefined ? undefined : this.#history.get(this.#liveKey);
    const row = live?.live !== undefined && callsTool(live.live.message.host.content, toolCallId)
      ? live
      : [...this.#history.values()].findLast(({ body }) => bodyCallsTool(body, toolCallId));
    if (row === undefined) return;
    this.#toolStarts.set(copied(toolCallId), this.#deps.now());
    if (this.#toolStarts.size > TOOL_STARTS_KEPT) this.#toolStarts.delete(this.#toolStarts.keys().next().value ?? toolCallId);
    if (row.live !== undefined) return;
    this.#put({ ...row, startDue: subject });
    if (this.#startsScheduled) return;
    this.#startsScheduled = true;
    (this.#deps.schedule ?? setTimeout)(() => {
      this.#startsScheduled = false;
      try {
        for (const previous of this.#history.values()) {
          const { startDue } = previous;
          if (startDue === undefined || previous.live !== undefined) continue;
          const entry = { ...previous, startDue: undefined, seq: ++this.#seq };
          this.#put(entry);
          this.#show(startDue, entry);
        }
      } catch (error) {
        this.#deps.failed?.(error, "starts");
      }
    }, AGENT_STREAM_LIMITS.snapshotIntervalMs);
  }

  reposition(subject: string, key: string, position: AgentStreamPosition): void {
    const previous = this.#history.get(key);
    if (previous === undefined || previous.at === position.at) return;
    if (this.#kindOf(previous.written, previous.committed) === "counted") this.#order.count({ at: position.at, key });
    const entry = { ...previous, at: position.at, seq: ++this.#seq };
    this.#put(entry);
    this.#show(subject, entry);
  }

  supersede(subject: string, key: string, superseded: string): void {
    const previous = this.#history.get(key);
    if (previous === undefined || key === superseded || !this.#history.has(superseded)) return;
    this.#drop(superseded);
    const current = previous.live ?? storedMessageFacts(previous.body);
    const supersedes = [...(current.supersedes ?? []), copied(superseded.slice(2))].slice(-AGENT_STREAM_LIMITS.historyMessages);
    const body = this.#replaceBody(previous, current.dispatchMessageId, supersedes);
    if (body === undefined && previous.live === undefined) {
      this.#drop(key, true);
      return;
    }
    const entry = this.#fitRow(storedAgentStreamRow({
      ...previous, body, seq: ++this.#seq,
      ...(previous.live !== undefined && { live: { ...previous.live, supersedes } }),
    }));
    if (entry === undefined) this.#drop(key, true);
    else if (this.#put(entry)) this.#show(subject, entry);
  }

  #fitRow(entry: RingEntry, room = this.#budget - this.#liveChargeExcept(entry.key)): RingEntry | undefined {
    if (entry.charge <= room) return entry;
    if (entry.body?.described !== undefined) {
      const stripped = storedAgentStreamRow({
        ...entry, body: { ...entry.body, described: undefined, overlayDelta: 0 },
      });
      if (stripped.charge <= room) return stripped;
    }
    this.#historyEvicted = true;
    if (!entry.written) this.#fail("row-over-budget", entry.key);
    return undefined;
  }

  #liveChargeExcept(key: string): number {
    if (this.#liveKey === undefined || this.#liveKey === key) return 0;
    return this.#history.get(this.#liveKey)?.charge ?? 0;
  }

  #put(entry: RingEntry, evict = true): boolean {
    const previous = this.#history.get(entry.key);
    this.#ringBytes += entry.charge - (previous?.charge ?? 0);
    this.#history.set(entry.key, entry);
    if (entry.live !== undefined) this.#liveKey = entry.key;
    else if (this.#liveKey === entry.key) this.#liveKey = undefined;
    if (evict) this.#evict();
    return this.#history.get(entry.key) === entry;
  }

  #drop(key: string, evicted = false): void {
    const entry = this.#history.get(key);
    if (entry === undefined) return;
    this.#pageIndex?.rows.move(entry.historyTie, entry.at);
    this.#ringBytes -= entry.charge;
    this.#history.delete(key);
    this.#pictures.release(key);
    if (this.#liveKey === key) this.#liveKey = undefined;
    this.#historyEvicted ||= evicted;
  }

  #oldest(): RingEntry | undefined {
    let oldest: RingEntry | undefined;
    for (const entry of this.#history.values()) {
      if (entry.live !== undefined) continue;
      if (this.#historySource === undefined) return entry;
      if (oldest === undefined || compareHistory(entry, oldest) < 0) oldest = entry;
    }
    return oldest;
  }

  #wouldDrop(key: string, at: number): boolean {
    if (this.#historySource === undefined) return false;
    if (this.#ringBytes < this.#budget &&
        this.#history.size - Number(this.#liveKey !== undefined) < AGENT_STREAM_LIMITS.historyMessages) return false;
    const oldest = this.#oldest();
    return oldest !== undefined && compareHistory({ at, key }, oldest) < 0;
  }

  #evict(): void {
    while (this.#ringBytes > this.#budget ||
      this.#history.size - Number(this.#liveKey !== undefined) > AGENT_STREAM_LIMITS.historyMessages) {
      const oldest = this.#oldest();
      if (oldest === undefined) break;
      this.#drop(oldest.key, true);
    }
  }

  #frame(entry: RingEntry, history: AttachedHistory | undefined, options: FramePresentation = {}): FrameResult {
    const live = entry.live;
    const body = live === undefined ? entry.body : this.#render(live.message, entry.key, live.dispatchMessageId, live.supersedes ?? [], false);
    if (body === undefined) return { kind: "hidden" };
    return frameOf({ ...entry, body, streaming: live !== undefined }, {
      ...options, cleared: this.#cleared,
      hasHistory: history !== undefined, images: this.#images(history), tools: this.#tools,
      pictureAvailable: options.pictureAvailable ?? ((digest) => live !== undefined || entry.readable || this.#pictures.has(digest)),
    });
  }

  #show(subject: string, entry: RingEntry): void {
    if (!this.watched) {
      const history = this.#attachedHistory(subject);
      if (history !== undefined) history.unwatchedThrough = entry.seq;
      return;
    }
    this.#observedThrough = entry.seq;
    const now = this.#deps.now();
    if (entry.live !== undefined && entry.publishedAt !== undefined &&
        now - entry.publishedAt < AGENT_STREAM_LIMITS.snapshotIntervalMs) return;
    if (this.#history.get(entry.key) === entry) this.#put({ ...entry, publishedAt: now });
    const history = this.#attachedHistory(subject);
    const result = this.#frame(entry, history, { publishedAt: now });
    if (result.kind !== "frame") return;
    const described = result.described?.serialize();
    let shown = stamped(described ?? result.plain, now);
    if (shown.bytes > DESCRIBED_LIMIT) shown = stamped(result.plain, now);
    if (shown.bytes > DESCRIBED_LIMIT) shown = result.plain;
    if (shown.bytes > DESCRIBED_LIMIT) {
      const withoutPictures = this.#frame(entry, history, { publishedAt: now, pictureAvailable: () => false });
      if (withoutPictures.kind === "frame") shown = withoutPictures.plain;
    }
    if (shown.bytes > DESCRIBED_LIMIT) this.#fail("frame-size", entry.key);
    else this.#deps.publish(subject, shown.json);
  }

  restore<M>(
    messages: Iterable<M>,
    dispatchMessageIdOf?: (message: M) => string | undefined,
    whole?: () => Iterable<M> | undefined
  ): boolean {
    this.#generation += 1;
    const walk = transcriptWalk();
    const inBranch = new Set<string>();
    const placed = this.#placed(messages, walk, undefined, inBranch);
    const { evicted, latest } = selectRestoreTail(placed);
    this.#historyEvicted ||= evicted;
    this.#order.adopt(walk.order);
    if (whole === undefined) this.#removeDeparted(inBranch, latest[0]?.at);
    const rows: RingEntry[] = [];
    let room = this.#budget - this.#liveChargeExcept("");
    for (let index = latest.length - 1; index >= 0; index -= 1) {
      const slot = latest[index];
      if (slot === undefined) continue;
      if (this.#history.get(slot.key)?.live !== undefined) continue;
      if (room <= ROW_FIXED_BYTES) {
        this.#historyEvicted = true;
        break;
      }
      const row = this.#restoredRow(slot, dispatchMessageIdOf);
      if (row === undefined) continue;
      const fit = this.#fitRow(row, room);
      if (fit === undefined) break;
      room -= fit.charge;
      rows.push(fit);
    }
    this.#installRestore(rows);
    if (whole !== undefined && this.#attachedHistory() !== undefined) this.#pendingOrder = whole;
    this.#ordering = undefined;
    if (!this.watched && !this.#armWhenOrdered) return false;
    if (this.#pendingOrder === undefined) {
      if (!this.watched) return this.#ordered(true, true);
      this.#observedThrough = this.#seq;
      return false;
    }
    this.#armWhenOrdered = true;
    return this.#continueOrdering(true);
  }

  async restoreHistory<M, Body>(
    transcript: AgentStreamHistoryRead<M, Body>,
    priorTo: number,
    isCurrent: () => boolean
  ): Promise<boolean> {
    const history = this.#attachedHistory();
    if (history === undefined || !isCurrent()) return false;
    const generation = ++this.#generation;
    const current = () => this.#generation === generation && isCurrent() && this.#attachedHistory() === history;
    const walk = transcriptWalk(priorTo);
    const inBranch = new Set<string>();
    const { evicted, latest } = selectRestoreTail(this.#placed(transcript.messages, walk, transcript.positionOf, inBranch));
    const rows: RingEntry[] = [];
    let skipped = evicted;
    let room = this.#budget - this.#liveChargeExcept("");
    const collected = await transcript.withMessageBodies(async (materialize) => {
      for (let index = latest.length - 1; index >= 0; index -= 1) {
        const slot = latest[index];
        if (slot === undefined) continue;
        if (!current()) return false;
        const prior = this.#history.get(slot.key);
        if (prior?.live !== undefined) continue;
        if (room <= ROW_FIXED_BYTES) {
          skipped = true;
          break;
        }
        let row: RingEntry | undefined;
        if (prior?.body !== undefined && prior.body.noteSource === undefined) {
          row = { ...prior, at: slot.at, committed: true, readable: true };
        } else {
          const raw = await materialize(slot.raw);
          if (!current()) return false;
          row = this.#restoredRow({ ...slot, raw }, transcript.dispatchMessageIdOf);
        }
        if (row === undefined) continue;
        const fit = this.#fitRow(row, room);
        if (fit === undefined) {
          skipped = true;
          break;
        }
        room -= fit.charge;
        rows.push(fit);
      }
      return true;
    });
    if (collected !== true || !current()) return false;
    this.#order.adopt(walk.order);
    this.#historyEvicted ||= skipped;
    if (!Number.isFinite(priorTo)) this.#removeDeparted(inBranch, latest[0]?.at);
    this.#installRestore(rows);
    return true;
  }

  #removeDeparted(inBranch: ReadonlySet<string>, oldest = -Infinity): void {
    for (const row of this.#history.values()) {
      if (row.at >= oldest && row.committed && row.live === undefined && !inBranch.has(row.key)) this.#drop(row.key);
    }
  }

  #restoredRow<M>(
    { at, key, raw }: TranscriptEntry<M>,
    dispatchMessageIdOf?: (message: M) => string | undefined
  ): RingEntry | undefined {
    const previous = this.#history.get(key);
    if (previous?.body !== undefined && previous.body.noteSource === undefined) {
      if (!previous.committed) {
        const message = storedPictures(previous.body).images === undefined ? null : readMessage(raw, at);
        const readable = message === null || this.#commitPictures(previous, message);
        return { ...previous, at, committed: true, readable: readable || previous.readable };
      }
      return { ...previous, at };
    }
    const message = readMessage(raw, at);
    if (message === null) return undefined;
    const facts = storedMessageFacts(previous?.body);
    const id = dispatchMessageIdOf?.(raw) ?? facts.dispatchMessageId;
    const body = this.#render(message, key, id, facts.supersedes ?? [], false);
    if (body === undefined) {
      this.#drop(key);
      return undefined;
    }
    return storedAgentStreamRow({
      at, key, body, committed: true, role: message.role, seq: 0,
      timestamp: message.timestamp, written: true, settled: true, readable: true,
    });
  }

  #installRestore(rows: RingEntry[]): void {
    for (const row of rows.reverse()) {
      if (this.#history.get(row.key)?.live !== undefined) continue;
      this.#put(row.seq === 0 ? { ...row, seq: ++this.#seq } : row, false);
    }
    this.#evict();
  }

  commitBatch<M>(subject: string, messages: Iterable<M>, dispatchIdOf: (message: M) => string | undefined): void {
    const publisher = this;
    const candidates = (function* () {
      for (const raw of messages) {
        const id = dispatchIdOf(raw);
        const slot = publisher.#slot(raw, "counted");
        if (slot === null) continue;
        if (publisher.#history.has(slot.key)) {
          publisher.record(subject, raw, false, id, "journal");
          continue;
        }
        const at = publisher.#position(slot, "counted", undefined, undefined, true, subject);
        yield { ...slot, at, raw, id };
      }
    })();
    const { evicted, latest } = selectRestoreTail(candidates);
    let skipped = evicted;
    const rows: RingEntry[] = [];
    let room = this.#budget - this.#liveChargeExcept("");
    for (let index = latest.length - 1; index >= 0; index -= 1) {
      const slot = latest[index];
      if (slot === undefined) continue;
      if (room <= ROW_FIXED_BYTES || this.#wouldDrop(slot.key, slot.at)) {
        skipped = true;
        break;
      }
      const row = this.#restoredRow(slot, () => slot.id);
      if (row === undefined) continue;
      const fit = this.#fitRow(row, room);
      if (fit === undefined) {
        skipped = true;
        break;
      }
      room -= fit.charge;
      rows.push(fit);
    }
    this.#historyEvicted ||= skipped;
    for (const row of rows.reverse()) {
      const entry = { ...row, seq: ++this.#seq };
      if (this.#put(entry)) this.#show(subject, entry);
    }
    if (skipped && this.watched && this.#historySource !== undefined) {
      this.#historySource.unwatchedThrough = ++this.#seq;
      this.publishState(subject);
    }
  }

  #continueOrdering(announce: boolean): boolean {
    const pending = this.#pendingOrder;
    if (pending === undefined) return false;
    this.#ordering ??= this.#orderWalk(pending);
    const walk = this.#ordering;
    const slice = new LoopSlice();
    try {
      for (;;) {
        const step = walk.next();
        if (step.done === true) return this.#ordered(step.value, announce);
        if (slice.spent) break;
      }
    } catch (error) {
      this.#ordered(false, announce);
      throw error;
    }
    this.#watchedUntil = 0;
    setTimeout(() => {
      if (this.#ordering !== walk) return;
      try {
        this.#continueOrdering(true);
      } catch (error) {
        this.#deps.failed?.(error, "ordering");
      }
    }, 0);
    return false;
  }

  #ordered(ready: boolean, announce: boolean): boolean {
    this.#ordering = undefined;
    if (!ready) this.#pendingOrder = undefined;
    const wasWatched = this.watched;
    this.#arm();
    const recovery = this.#owesRecovery;
    this.#recoveryNotice(false);
    this.#resolveReplays();
    const history = this.#attachedHistory();
    if ((!announce || wasWatched) && !recovery || history === undefined) return false;
    this.publishState(history.framesSubject);
    this.publishReplacement(history.framesSubject);
    return true;
  }

  *#orderWalk(pending: () => Iterable<unknown> | undefined): Generator<undefined, boolean> {
    const history = this.#attachedHistory();
    const messages = pending();
    if (history === undefined || messages === undefined) return false;
    const sliced = !Array.isArray(messages) || messages.length > ORDER_UNSLICED_MESSAGES;
    const order = new ConversationOrder();
    const drafts = new Map<string, OrderedHistoryEntry>();
    const reports: OrderedHistoryEntry[] = [];
    for (const { at, committed, key, seq, written } of this.#history.values()) {
      if (seq > this.#observedThrough) continue;
      const kind = this.#kindOf(written, committed);
      if (kind === "draft") drafts.set(key, { at, key });
      else if (kind === "report") reports.push({ at, key });
    }
    const placed = new Map<string, number>();
    const take = (entry: OrderedHistoryEntry): void => {
      for (const { at, draft } of order.take(entry, [...drafts.values()])) {
        drafts.set(draft.key, { at, key: draft.key });
        placed.set(draft.key, at);
      }
    };
    const inTranscript = new Set<string>();
    let pagesOnly: OrderedHistoryEntry | undefined;
    for (const raw of messages) {
      if (sliced) yield;
      const slot = readSlot(raw, order.next(undefined));
      if (slot === null) continue;
      const { key, message } = slot;
      inTranscript.add(key);
      drafts.delete(key);
      const held = this.#history.get(key);
      if (held !== undefined && held.seq <= this.#observedThrough) {
        order.count({ at: placed.get(key) ?? held.at, key });
        continue;
      }
      const entry = { at: order.next(message.timestamp, key), key };
      take(entry);
      if (held !== undefined) placed.set(key, entry.at);
      else if (pagesOnly === undefined || compareHistory(entry, pagesOnly) > 0) pagesOnly = entry;
    }
    for (const { at, committed, key, seq, timestamp, written } of this.#history.values()) {
      if (inTranscript.has(key)) continue;
      const kind = this.#kindOf(written, committed);
      if (seq <= this.#observedThrough) {
        if (kind === "counted") order.count({ at: placed.get(key) ?? at, key });
        continue;
      }
      const place = order.place(kind, timestamp, key, {
        drafts: [...drafts.values()],
        reports,
      });
      if (kind === "counted") take({ at: place, key });
      else if (kind === "draft") drafts.set(key, { at: place, key });
      else reports.push({ at: place, key });
      placed.set(key, place);
    }
    this.#pendingOrder = undefined;
    const moved: RingEntry[] = [];
    for (const [key, at] of placed) {
      const entry = this.#history.get(key);
      if (entry === undefined) continue;
      if (entry.seq > this.#observedThrough) {
        this.#put({ ...entry, at }, false);
        continue;
      }
      const draft = { ...entry, at, seq: ++this.#seq };
      this.#put(draft, false);
      moved.push(draft);
    }
    for (const entry of [...this.#history.values()]) {
      if (pagesOnly === undefined || !inTranscript.has(entry.key)) continue;
      if (compareHistory(entry, pagesOnly) > 0) continue;
      this.#drop(entry.key, true);
    }
    this.#order = order;
    for (const draft of moved) this.#show(history.framesSubject, draft);
    return true;
  }

  *#placed<M>(
    messages: Iterable<M>,
    walk: TranscriptWalk,
    positionOf?: (message: M) => { readonly at: number } | undefined,
    inBranch?: Set<string>
  ): Generator<TranscriptEntry<M>> {
    for (const raw of messages) {
      const entry = this.#placeNext(walk, raw, positionOf);
      if (entry !== undefined) {
        inBranch?.add(entry.key);
        yield entry;
      }
    }
  }

  #placeNext<M>(
    walk: TranscriptWalk,
    raw: M,
    positionOf: ((message: M) => { readonly at: number } | undefined) | undefined,
    indexed?: TranscriptRows
  ): TranscriptEntry<M> | undefined {
    const { order, walked } = walk;
    const position = positionOf?.(raw);
    const slot = readSlot(raw, position?.at ?? order.next(undefined));
    if (slot === null) return undefined;
    const { key, message } = slot;
    if ((position?.at ?? message.timestamp) >= walk.priorTo) return undefined;
    if (key === walk.restartAt) order.reset();
    const tie = indexed === undefined ? undefined : historyTie({ key, at: 0 });
    const first = tie === undefined ? walked.get(key) : indexed?.atOfTie(tie);
    const at =
      this.#history.get(key)?.at ?? first ?? position?.at ?? order.next(message.timestamp, key);
    order.count({ at, key });
    if (first === undefined && tie === undefined) walked.set(key, at);
    return { at, key, raw, ...(tie !== undefined && { historyTie: tie }) };
  }

  #kindOf(written: boolean, committed: boolean): ConversationRow {
    if (!written) return "report";
    return committed || this.#deps.journalOrder !== true ? "counted" : "draft";
  }

  #uncounted(): UncountedRows<RingEntry> {
    const drafts: RingEntry[] = [];
    const reports: RingEntry[] = [];
    for (const entry of this.#history.values()) {
      const kind = this.#kindOf(entry.written, entry.committed);
      if (kind === "draft") drafts.push(entry);
      else if (kind === "report") reports.push(entry);
    }
    return { drafts, reports };
  }

  #slot(raw: unknown, kind: ConversationRow): Slot | null {
    const timed = readSlot(raw, undefined);
    if (timed !== null) return timed;
    const uncounted = this.#uncounted();
    if (kind !== "counted") {
      const last = placedLast(kind === "draft" ? uncounted.drafts : uncounted.reports);
      if (last !== undefined) {
        const again = readSlot(raw, last.at);
        if (again?.key === last.key) return again;
      }
    }
    const place = this.#order.place(kind, undefined, undefined, uncounted);
    const slot = readSlot(raw, place);
    return slot === null ? null : { ...slot, place };
  }

  replay(sessionID: string): AgentStreamReplay {
    if (!this.watched) return this.#emptyReplay(sessionID);
    const history = this.#attachedHistory(agentStreamFramesSubject(sessionID));
    return this.#replay(sessionID, history);
  }

  #replay(
    sessionID: string,
    history: AttachedHistory | undefined,
    after?: number,
    jsonBySeq?: Map<number, string>
  ): AgentStreamReplay {
    const ordered = [...this.#history.values()].sort(
      history === undefined ? (left, right) => left.at - right.at : compareHistory
    );
    const tail: AgentStreamFrame[] = [];
    const clear = this.#cleared === undefined ? 0 : jsonBytes(this.#cleared) + 1;
    if (this.#turn !== undefined) tail.push(this.#turn);
    if (this.#settings !== undefined) tail.push(this.#settingsFrame(this.#settings));
    if (this.#context !== undefined) tail.push(this.#contextFrame(this.#context));
    if (this.#commands !== undefined) tail.push(this.#commandsFrame(this.#commands));
    let used = JSON_ARRAY_BYTES + clear + tail.reduce((bytes, frame, index) => bytes + jsonBytes(frame) + Number(index > 0), 0);
    const byteLimit = AGENT_STREAM_LIMITS.historyBytes - used - Number(tail.length > 0);
    const kept: { row: RingEntry; shown: Serialized; described: Extract<FrameResult, { kind: "frame" }>["described"] }[] = [];
    let cut = false;
    for (let index = ordered.length - 1; index >= 0; index -= 1) {
      const entry = ordered[index];
      if (entry === undefined) continue;
      const separator = Number(kept.length > 0 || tail.length > 0);
      const available = AGENT_STREAM_LIMITS.historyBytes - used - separator;
      const result = this.#frame(entry, history, {
        after: after ?? 0, byteLimit,
        page: history !== undefined && after === undefined ? "replay" : undefined,
        remainingBytes: kept.length === 0 ? undefined : available,
      });
      if (result.kind === "hidden") continue;
      if (result.kind === "cut" || result.plain.bytes > available) {
        cut = true;
        break;
      }
      kept.push({ row: entry, shown: result.plain, described: result.described });
      used += result.plain.bytes + separator;
    }
    for (const entry of kept) {
      const describe = entry.described;
      if (describe === undefined || used + describe.maxGrowth > AGENT_STREAM_LIMITS.historyBytes) continue;
      const shown = describe.serialize();
      const growth = shown.bytes - entry.shown.bytes;
      if (used + growth > AGENT_STREAM_LIMITS.historyBytes) continue;
      entry.shown = shown;
      used += growth;
    }
    kept.reverse();
    const transcriptSources = this.#deps.transcriptSources();
    const reply = (): AgentStreamReplay => {
      const frames: AgentStreamFrame[] = kept.map(({ shown }) => shown.frame);
      if (this.#cleared !== undefined) frames.unshift(this.#cleared);
      frames.push(...tail);
      const earlier = history === undefined ? undefined : (cut || this.#needsTranscript(history))
        ? historyCursor(history.secret, kept[0]?.row) : null;
      return {
        frames, session_id: sessionID, v: AGENT_STREAM_PROTOCOL,
        ...(this.#conversation === undefined ? {} : { conversation: this.#conversation }),
        ...(earlier === undefined ? {} : { earlier }),
        ...(history === undefined ? {} : { unwatchedThrough: history.unwatchedThrough }),
        transcriptSources,
      };
    };
    let response = reply();
    if (jsonBytes(response) > AGENT_STREAM_REPLY_MAX_BYTES) {
      this.#fail("reply-size", sessionID);
      while (kept.length > 0 && jsonBytes(response) > AGENT_STREAM_REPLY_MAX_BYTES) {
        kept.shift();
        cut = true;
        response = reply();
      }
      if (jsonBytes(response) > AGENT_STREAM_REPLY_MAX_BYTES)
        return { frames: [], session_id: sessionID, v: AGENT_STREAM_PROTOCOL };
    }
    for (const { shown } of kept) jsonBySeq?.set(shown.frame.seq, shown.json);
    return response;
  }

  async history(sessionID: string, before: string): Promise<AgentStreamHistoryPage | undefined> {
    if (!this.watched) {
      this.#pageIndex = undefined;
      return undefined;
    }
    const history = this.#attachedHistory(agentStreamFramesSubject(sessionID));
    if (history === undefined) return undefined;
    if (before === AGENT_STREAM_HISTORY_PROBE) {
      return {
        kind: "history",
        session_id: sessionID,
        v: AGENT_STREAM_PROTOCOL,
        frames: [],
        transcriptSources: this.#deps.transcriptSources(),
      };
    }
    if (isImageCursor(before)) return this.#imagePiece(history, before);
    const boundary = readHistoryCursor(history.secret, before);
    if (boundary === undefined) return undefined;

    const page = this.#needsTranscript(history)
      ? await history.readPage(boundary)
      : await this.#ringPage(history, boundary);
    if (page === undefined || this.#attachedHistory() !== history || !this.watched) {
      return undefined;
    }
    return { transcriptSources: this.#deps.transcriptSources(), ...page };
  }

  #ringPage(
    history: AttachedHistory,
    boundary: HistoryBoundary
  ): Promise<AgentStreamHistoryPage | undefined> | undefined {
    const selection = selectHistoryPage(this.#history.values(), boundary);
    if (selection === undefined) return undefined;
    return buildHistoryPage(history.sessionID, history.secret, selection, (entry, remainingBytes) =>
      this.#frame(entry, history, { page: "earlier", remainingBytes })
    );
  }

  async #indexed<M>(
    history: AttachedHistory,
    messages: readonly M[],
    positionOf: ((message: M) => { readonly at: number } | undefined) | undefined
  ): Promise<PageIndex | undefined> {
    let index = this.#pageIndex;
    const generation = this.#generation;
    if (index === undefined || index.history !== history || index.source.deref() !== messages ||
        messages.length < index.read || index.generation !== generation) {
      index = {
        generation, history, source: new WeakRef(messages), read: 0, rows: new TranscriptRows(),
        walk: transcriptWalk(Number.POSITIVE_INFINITY, this.#order.first),
      };
      this.#pageIndex = index;
    }
    const slice = new LoopSlice();
    while (index.read < messages.length) {
      const position = index.read;
      const raw = messages[position];
      const entry = raw === undefined ? undefined : this.#placeNext(index.walk, raw, positionOf, index.rows);
      if (entry !== undefined) index.rows.add(historyTie(entry), entry.at, position);
      index.read = position + 1;
      if (!slice.spent) continue;
      await slice.next();
      if (this.#generation !== generation || this.#attachedHistory() !== history || !this.watched) return undefined;
    }
    return index;
  }

  async #transcriptPage<M, Body>(
    history: AttachedHistory,
    boundary: HistoryBoundary,
    transcript: AgentStreamHistoryRead<M, Body>
  ): Promise<AgentStreamHistoryPage | undefined> {
    const generation = this.#generation;
    const messages = transcript.messages;
    const index = await this.#indexed(history, messages, transcript.positionOf);
    if (index === undefined || generation !== this.#generation) return undefined;
    const rows = [...this.#history.values()];
    const kept = new Set(rows.map(({ historyTie: tie }) => tie));
    const selection = selectHistoryPage([...rows, ...index.rows.page(boundary, kept)], boundary);
    if (selection === undefined) return undefined;
    return transcript.withMessageBodies((materialize) =>
      buildHistoryPage(history.sessionID, history.secret, selection, (entry, remainingBytes) => {
        const presentation = { page: "earlier" as const, remainingBytes };
        if (!("position" in entry)) return this.#frame(entry, history, presentation);
        const raw = messages[entry.position];
        if (raw === undefined) return undefined;
        return materialize(raw).then((data) => {
          if (generation !== this.#generation || this.#attachedHistory() !== history || !this.watched) return undefined;
          const slot = readSlot(data, entry.at);
          if (slot === null) return { kind: "hidden" } as const;
          const body = this.#render(slot.message, slot.key, transcript.dispatchMessageIdOf?.(data), [], false);
          if (body === undefined) return { kind: "hidden" } as const;
          return frameOf({
            ...entry, body, seq: AGENT_STREAM_TRANSCRIPT_SEQ, streaming: false, historyTie: entry.tie,
          }, { ...presentation, cleared: this.#cleared, hasHistory: true, images: this.#images(history), tools: this.#tools });
        });
      })
    );
  }

  #images(history: AttachedHistory | undefined): MintImageCursor | undefined {
    if (history === undefined) return undefined;
    return (tie, part, digest) => `${history.cursorPrefix}${imageCursor(history.secret, { digest, offset: 0, part, tie })}`;
  }

  #heldByTie(tie: string): RingEntry | undefined {
    for (const entry of this.#history.values()) {
      if (entry.historyTie === tie) return entry;
    }
    return undefined;
  }

  async #imagePiece(history: AttachedHistory, before: string): Promise<AgentStreamHistoryPage | undefined> {
    const place = readImageCursor(history.secret, before);
    if (place === undefined) return undefined;
    const generation = this.#generation;
    const row = this.#heldByTie(place.tie);
    const current = () => generation === this.#generation && this.#attachedHistory() === history && this.watched;
    let read: ImageRead | undefined;
    const held = this.#pictures.read(place.digest);
    if (row?.committed === true && this.#pictures.heldDigest(row.key, place.digest)) {
      read = await history.readImage(place);
      if (!current()) return undefined;
      if (read?.data !== undefined && imageDigest(read.data) === place.digest) {
        this.#pictures.release(row.key, place.digest);
        const latest = this.#history.get(row.key);
        if (latest !== undefined) this.#put({ ...latest, readable: true });
      } else if (held !== undefined) read = { data: held };
    } else if (held !== undefined) {
      read = { data: held };
    } else {
      const host = row?.live?.message.host;
      const image = host === undefined ? undefined : rowImageData(host, place);
      read = image === undefined ? await history.readImage(place) : { data: image };
    }
    if (read?.data === undefined || !current()) return undefined;
    const piece = imagePiece(history.sessionID, read.data, place, (offset) =>
      `${history.cursorPrefix}${imageCursor(history.secret, { ...place, offset })}`
    );
    return piece && { ...piece, transcriptSources: read.transcriptSources ?? this.#deps.transcriptSources() };
  }

  async #transcriptImage<M, Body>(
    history: AttachedHistory,
    place: ImagePlace,
    transcript: AgentStreamHistoryRead<M, Body>
  ): Promise<string | undefined> {
    const generation = this.#generation;
    const index = await this.#indexed(history, transcript.messages, transcript.positionOf);
    if (index === undefined || generation !== this.#generation) return undefined;
    const position = index.rows.positionOfTie(place.tie);
    const raw = position === undefined ? undefined : transcript.messages[position];
    if (raw === undefined) return undefined;
    return transcript.withMessageBodies(async (materialize) => {
      const body: unknown = await materialize(raw);
      if (generation !== this.#generation || this.#attachedHistory() !== history || !this.watched) return undefined;
      return typeof body === "object" && body !== null ? rowImageData(body, place) : undefined;
    });
  }

}
