import { randomBytes } from "node:crypto";
import {
  AGENT_STREAM_EVENT_ID_PREFIX,
  AGENT_STREAM_HISTORY_PROBE,
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_PROTOCOL,
  AGENT_STREAM_REPLAY_WAIT_MS,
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
import type {
  AgentStreamBackgroundJob,
  AgentStreamEventKind,
} from "@legion/contracts/agent-stream";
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
  sealAgentStreamReply,
  selectHistoryPage,
  type TranscriptEntry,
  TranscriptRows,
  transcriptIndexKey,
  type UncountedRows,
} from "./agent-stream-history";
import {
  type ImagePlace,
  imageCursor,
  imageDigest,
  imagePiece,
  isImageCursor,
  type MintImageCursor,
  PICTURE_HOLD_BYTES,
  PICTURE_HOLD_COUNT,
  PictureHold,
  type PlannedPicture,
  readImageCursor,
  rowImageData,
} from "./agent-stream-images";
import {
  bodyCallsTool,
  copied,
  DESCRIBED_LIMIT,
  type FramePresentation,
  type FrameResult,
  frameOf,
  type HostMessage,
  hiddenMessage,
  type ReadableMessage,
  type RenderedBody,
  type RenderFailure,
  type RowFacts,
  renderBody,
  renderPageFrame,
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

export type { AgentStreamHistoryRead, AgentStreamHistorySource } from "./agent-stream-history";
export { conversationPlace } from "./agent-stream-history";
export { type AgentStreamCard, agentStreamCard, copied } from "./agent-stream-render";

export interface AgentStreamEvent {
  readonly role: "event";
  readonly id: string;
  readonly timestamp: number | undefined;
  readonly origin: string;
  readonly readBackgroundJobs?: () => Iterable<AgentStreamBackgroundJob>;
  readonly hiddenWhenEmpty?: true;
  readonly note?: true;
  readonly knownHidden?: () => boolean;
  readonly sourceEntryId?: string;
  readonly content?: unknown;
  readonly eventKind?: AgentStreamEventKind;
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
  readonly token: object;
  readonly pictures?: RowPictures | undefined;
  readonly charge: number;
}

interface RowPictures {
  readonly state: Uint8Array;
  verifiedIn: number;
  readonly sourceIn?: number | undefined;
  readonly positioned?: true | undefined;
}

interface PictureTarget {
  readonly key: string;
  readonly token: object;
  readonly index: number;
  readonly place: ImagePlace;
}

function pictureState(
  body: RenderedBody | undefined,
  sourceIn?: number,
  positioned = false
): RowPictures | undefined {
  const count = storedPictures(body).images?.length ?? 0;
  if (count === 0) return undefined;
  const state = new Uint8Array(count);
  if (sourceIn !== undefined) state.fill(2);
  return { state, verifiedIn: -1, sourceIn, ...(positioned && { positioned: true }) };
}

function recutPictures(row: RingEntry, body: RenderedBody | undefined): RowPictures | undefined {
  const pictures = row.pictures;
  if (pictures === undefined || body?.pictures === row.body?.pictures) return pictures;
  const count = storedPictures(body).images?.length ?? 0;
  if (count === 0) return undefined;
  return count === pictures.state.length
    ? pictures
    : { ...pictures, state: pictures.state.slice(0, count) };
}

class RestorePicturePlans {
  readonly #planned = new Map<string, PlannedPicture>();
  readonly #rows = new Map<object, PlannedPicture[]>();
  readonly #hold: PictureHold;
  #count: number;
  #bytes: number;

  constructor(hold: PictureHold) {
    const { entries, bytes } = hold.retained();
    this.#hold = hold;
    this.#count = entries;
    this.#bytes = bytes;
  }

  add(row: RingEntry, pictures: readonly PlannedPicture[]): void {
    for (const picture of pictures) {
      let planned = this.#planned.get(picture.digest);
      if (planned === undefined) {
        if (!this.#hold.holds(picture.digest)) {
          if (
            this.#count >= PICTURE_HOLD_COUNT ||
            this.#bytes + picture.decoded > PICTURE_HOLD_BYTES
          )
            continue;
          this.#count += 1;
          this.#bytes += picture.decoded;
        }
        this.#planned.set(picture.digest, picture);
        planned = picture;
      }
      const entries = this.#rows.get(row.token);
      if (entries === undefined) this.#rows.set(row.token, [planned]);
      else entries.push(planned);
    }
  }

  forRow(row: RingEntry): readonly PlannedPicture[] {
    return this.#rows.get(row.token) ?? [];
  }
}

export const AGENT_STREAM_RING_BYTES = 4 * AGENT_STREAM_LIMITS.historyBytes;
export const ROW_FIXED_BYTES = 448;
export const ROW_ARRAY_BYTES = 96;
export const ROW_PICTURE_STATE_BYTES = 144;
const TOOL_ID_ENTRY_BYTES = 72;
const COVERAGE_ENTRY_BYTES = 512;
const TOOL_ID_MAX_CHARS = 256;
const MAX_DEFERRED_REPLIES = 8;

function bodyBytes(body: RenderedBody | undefined): number {
  return body === undefined
    ? 0
    : body.plain.byteLength + (body.described?.byteLength ?? 0) + (body.pictures?.byteLength ?? 0);
}

export function storedAgentStreamRow(
  row: Omit<RingEntry, "historyTie" | "charge" | "token"> & { readonly token?: object | undefined }
): RingEntry {
  const key = copied(row.key);
  const tie = copied(historyTie(row));
  const { body, live } = row;
  const liveId = live?.dispatchMessageId?.length ?? 0;
  const liveIds = live?.supersedes?.reduce((size, id) => size + id.length, 0) ?? 0;
  const charge =
    ROW_FIXED_BYTES +
    2 * (key.length + tie.length + (body?.noteSource?.length ?? 0) + liveId + liveIds) +
    bodyBytes(body) +
    ROW_ARRAY_BYTES *
      ((body?.described === undefined ? 0 : 1) + (body?.pictures === undefined ? 0 : 1)) +
    8 * (body?.markers?.texts.length ?? 0) +
    (row.pictures === undefined ? 0 : ROW_PICTURE_STATE_BYTES + row.pictures.state.byteLength);
  return { ...row, key, historyTie: tie, charge, token: row.token ?? {} };
}

interface DeferredReplay {
  readonly sessionID: string;
  readonly deadline: number;
  readonly resolve: (reply: string | undefined) => void;
}

interface ReplayReadiness {
  readonly ready: Promise<unknown>;
  readonly generation: number;
}

export interface AgentStreamPublisherDeps {
  readonly publish: (subject: string, payload: string) => void;
  readonly now: () => number;
  readonly monotonic?: () => number;
  readonly transcriptSources: () => TranscriptSources;
  readonly journalOrder?: boolean;
  readonly failed?: (error: unknown, work: "ordering" | "starts" | RenderFailure) => void;
  readonly ringBytes?: number;
  readonly describeTools?: AgentStreamToolDescriber;
  readonly schedule?: (run: () => void, ms: number) => void;
  readonly replyBytes?: number;
}

const ORDER_UNSLICED_MESSAGES = 1_024;

interface ImageRead {
  readonly data: string | undefined;
  readonly transcriptSources?: TranscriptSources;
}

type SourceCoverage = (row: OrderedHistoryEntry, raw?: unknown) => boolean;

interface AttachedHistory {
  readonly framesSubject: string;
  readonly sessionID: string;
  readonly readPage: (boundary: HistoryBoundary) => Promise<AgentStreamHistoryPage | undefined>;
  readonly readImage: (place: ImagePlace, watch?: boolean) => Promise<ImageRead | undefined>;
  readonly covers: (row: OrderedHistoryEntry, raw?: unknown) => boolean;
  readonly coversAsync: (row: OrderedHistoryEntry) => boolean | Promise<boolean>;
  readonly pageable: () => SourceCoverage | undefined;
  readonly coverageForTests: () => AgentStreamCoverageCheck | undefined;
  readonly hasEarlier: () => boolean;
  readonly generation: number;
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

interface CoverageWalk {
  readonly walk: TranscriptWalk;
  readonly found: Map<string, { readonly at: number | undefined; last: number }>;
  readonly borrowed: Set<string>;
  read: number;
}

interface KeptCoverage extends CoverageWalk {
  readonly source: WeakRef<readonly unknown[]>;
  stale: boolean;
}

export interface AgentStreamCoverageAnswers {
  readonly held: readonly (readonly [string, boolean])[];
  readonly walk: readonly (readonly [
    string,
    { readonly at: number | undefined; readonly last: number },
  ])[];
}

export interface AgentStreamCoverageCheck {
  readonly kept: AgentStreamCoverageAnswers;
  readonly fresh: AgentStreamCoverageAnswers;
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
  readonly #picturesToVerify = new Map<string, object>();
  #verifyingPictures = false;
  #historyGeneration = 0;
  readonly #budget: number;
  #ringBytes = 0;
  #liveKey: string | undefined;
  #generation = 0;
  #historyRevision = 0;
  #ready: ReplayReadiness | undefined;
  readonly #deferred = new Set<DeferredReplay>();
  #replayTimer: ReturnType<typeof setTimeout> | undefined;
  #owesRecovery = false;
  #startsScheduled = false;
  #historySource: AttachedHistory | undefined;
  #historyEvicted = false;
  #floor: { at: number; tie: string } | undefined;
  #cutProofs: { revision: number; pending: number; withheld: boolean } | undefined;
  #order = new ConversationOrder();
  #pendingOrder: (() => Iterable<unknown> | undefined) | undefined;
  #ordering: Generator<undefined, boolean> | undefined;
  #armWhenReady = false;
  #pendingWatch = false;
  #observedThrough = 0;
  #pageIndex: PageIndex | undefined;
  #coverage: KeptCoverage | undefined;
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
    if (!Number.isSafeInteger(this.#budget) || this.#budget <= 0)
      throw new RangeError("Invalid agent stream ring budget");
    this.#seq = Math.trunc(deps.now()) * SEQ_PER_MS;
    this.#tools = {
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
    let toolBytes = 0;
    for (const id of [...this.#toolStarts.keys(), ...this.#toolEnds])
      toolBytes += 2 * id.length + TOOL_ID_ENTRY_BYTES;
    let coverageBytes = 0;
    for (const key of this.#coverage?.found.keys() ?? [])
      coverageBytes += 2 * key.length + COVERAGE_ENTRY_BYTES;
    return {
      rows: { count: this.#history.size, bytes: this.#ringBytes },
      pictures: this.#pictures.retained(),
      toolIds: { count: this.#toolStarts.size + this.#toolEnds.size, bytes: toolBytes },
      pageIndex: this.#pageIndex?.rows.retained() ?? { rows: 0, bytes: 0 },
      coverage: { rows: this.#coverage?.found.size ?? 0, bytes: coverageBytes },
    };
  }

  coverageForTests(): AgentStreamCoverageCheck | undefined {
    return this.#historySource?.coverageForTests();
  }

  get generation(): number {
    return this.#generation;
  }

  trackReady(ready: Promise<unknown>): void {
    if (this.#ready?.ready === ready) return;
    const operation = { ready, generation: this.#generation };
    this.#ready = operation;
    const settle = () => {
      if (this.#ready !== operation || operation.generation !== this.#generation) return;
      this.#ready = undefined;
      this.#transition();
    };
    void ready.then(settle, settle);
  }

  #waiting(): boolean {
    return this.#pendingOrder !== undefined || this.#ready !== undefined;
  }

  #queueArm(): void {
    this.#armWhenReady = true;
    if (this.#pendingOrder !== undefined && this.#ordering === undefined) {
      this.#continueOrdering(false);
    }
  }

  noteViewer(): void {
    this.#pendingWatch = true;
    this.#queueArm();
    if (this.#pendingOrder !== undefined) return;
    if (this.#owesRecovery && !this.#waiting()) this.#transition();
    else this.#arm();
  }

  requestReplay(sessionID: string): string | undefined | Promise<string | undefined> {
    this.#queueArm();
    if (!this.#waiting()) {
      if (this.#owesRecovery) this.#transition();
      else this.#arm();
      return this.#replayReply(sessionID);
    }
    if (this.#deferred.size >= MAX_DEFERRED_REPLIES) {
      return this.#timedOutReplay(sessionID);
    }
    const { promise, resolve } = Promise.withResolvers<string | undefined>();
    this.#deferred.add({
      sessionID,
      resolve,
      deadline: this.#monotonic() + AGENT_STREAM_REPLAY_WAIT_MS,
    });
    this.#scheduleReplayDeadline();
    return promise;
  }

  #monotonic(): number {
    return this.#deps.monotonic?.() ?? performance.now();
  }

  #emptyReplay(sessionID: string): AgentStreamReplay {
    return {
      frames: [],
      session_id: sessionID,
      transcriptSources: this.#deps.transcriptSources(),
      v: AGENT_STREAM_PROTOCOL,
    };
  }

  #timedOutReplay(sessionID: string): string | undefined {
    const answer = this.#sealReply(this.#emptyReplay(sessionID));
    this.#owesRecovery ||= answer !== undefined;
    return answer;
  }

  #scheduleReplayDeadline(): void {
    if (this.#replayTimer !== undefined) clearTimeout(this.#replayTimer);
    this.#replayTimer = undefined;
    const first = this.#deferred.values().next().value;
    if (first === undefined) return;
    this.#replayTimer = setTimeout(
      () => this.#transition(),
      Math.max(0, Math.ceil(first.deadline - this.#monotonic()))
    );
  }

  #transition(reset = false, announce = true): boolean {
    if (reset) {
      for (const entry of this.#deferred) entry.resolve(undefined);
      this.#deferred.clear();
      this.#ready = undefined;
      this.#armWhenReady = false;
      this.#owesRecovery = false;
      this.#scheduleReplayDeadline();
      return false;
    }

    const now = this.#monotonic();
    for (const entry of this.#deferred) {
      if (entry.deadline > now) break;
      this.#deferred.delete(entry);
      entry.resolve(this.#timedOutReplay(entry.sessionID));
    }
    if (this.#waiting()) {
      this.#scheduleReplayDeadline();
      return false;
    }

    const history = this.#attachedHistory();
    const wasWatched = this.watched;
    if (this.#armWhenReady || this.#deferred.size > 0) this.#arm();
    const recovery = this.#owesRecovery && history !== undefined;
    if (recovery) {
      history.unwatchedThrough = ++this.#seq;
      this.#owesRecovery = false;
    }
    for (const entry of this.#deferred) entry.resolve(this.#replayReply(entry.sessionID));
    this.#deferred.clear();
    this.#scheduleReplayDeadline();

    if (history === undefined || !(recovery || (announce && !wasWatched && this.watched))) {
      return false;
    }
    this.publishState(history.framesSubject);
    this.publishReplacement(history.framesSubject);
    return true;
  }

  #arm(): void {
    if (!this.watched) this.#pageIndex = undefined;
    this.#watchedUntil = this.#deps.now() + AGENT_STREAM_WATCH_TTL_MS;
    this.#observedThrough = this.#seq;
    this.#armWhenReady = false;
    this.#pendingWatch = false;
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
    const readNow = (): AgentStreamHistoryRead<M, Body> | undefined => {
      const transcript = source.read();
      if (!(transcript instanceof Promise)) return transcript;
      void transcript.catch(() => undefined);
      return undefined;
    };
    const history: AttachedHistory = {
      framesSubject: agentStreamFramesSubject(sessionID),
      hasEarlier,
      generation: ++this.#historyGeneration,
      covers: (row, raw) => {
        try {
          const transcript = readNow();
          return (
            transcript !== undefined &&
            this.#covered(this.#keptWalk(transcript), transcript.messages)(row, raw)
          );
        } catch {
          return false;
        }
      },
      coversAsync: (row) => {
        const proved = (read: AgentStreamHistoryRead<M, Body>): number | undefined => {
          const walk = this.#walkCoverage(read.messages, read.positionOf, undefined, (key) =>
            this.#heldAfterCut(key, row)
          );
          return this.#covered(walk, read.messages)(row)
            ? walk.found.get(row.key)?.last
            : undefined;
        };
        try {
          const transcript = source.read();
          if (!(transcript instanceof Promise))
            return transcript !== undefined && proved(transcript) !== undefined;
          return transcript
            .then(async (read) => {
              const last = read === undefined ? undefined : proved(read);
              const raw = last === undefined ? undefined : read?.messages[last];
              if (read === undefined || raw === undefined) return false;
              const supplied = await read.withMessageBodies(
                async (materialize) => readSlot(await materialize(raw), row.at)?.key === row.key
              );
              return supplied === true;
            })
            .catch(() => false);
        } catch {
          return false;
        }
      },
      pageable: () => {
        try {
          const transcript = readNow();
          return transcript === undefined
            ? undefined
            : this.#covered(this.#keptWalk(transcript), transcript.messages);
        } catch {
          return undefined;
        }
      },
      coverageForTests: () => {
        const transcript = readNow();
        if (transcript === undefined) return undefined;
        const answers = (walk: CoverageWalk): AgentStreamCoverageAnswers => {
          const covered = this.#covered(walk, transcript.messages);
          return {
            held: Array.from(this.#history.values(), (row) => [row.key, covered(row)] as const),
            walk: [...walk.found],
          };
        };
        return {
          kept: answers(this.#keptWalk(transcript)),
          fresh: answers(this.#walkCoverage(transcript.messages, transcript.positionOf)),
        };
      },
      readPage: async (boundary) => {
        const revision = this.#historyRevision;
        const transcript = await source.read();
        if (
          transcript === undefined ||
          revision !== this.#historyRevision ||
          this.#attachedHistory() !== history ||
          !this.watched
        ) {
          return undefined;
        }
        const page = await this.#transcriptPage(history, boundary, transcript);
        if (page === undefined || transcript.transcriptSources === undefined) return page;
        return { ...page, transcriptSources: transcript.transcriptSources() };
      },
      readImage: async (place, watch = true) => {
        const transcript = await source.read();
        if (
          transcript === undefined ||
          this.#attachedHistory() !== history ||
          (watch && !this.watched)
        ) {
          return undefined;
        }
        const data = await this.#transcriptImage(history, place, transcript, watch);
        if (data === undefined || transcript.transcriptSources === undefined) return { data };
        return { data, transcriptSources: transcript.transcriptSources() };
      },
      cursorPrefix,
      secret,
      sessionID,
      unwatchedThrough: this.#seq,
      announcedUnwatchedThrough: undefined,
    };
    this.#historyRevision += 1;
    this.#historySource = history;
    this.#pageIndex = undefined;
    this.#coverage = undefined;
    if (this.#ordering !== undefined) {
      this.#ordering = undefined;
      this.#pendingOrder = undefined;
      const revision = this.#historyRevision;
      queueMicrotask(() => {
        if (this.#historyRevision === revision) this.#transition();
      });
    }
    for (const row of this.#history.values()) {
      if (row.committed || row.pictures?.positioned === true)
        this.#queuePictureVerification(row.key);
    }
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

  resetConversation(preserveRecovery = false): void {
    this.#forgetConversation(preserveRecovery);
    this.#historySource = undefined;
    this.#historyGeneration += 1;
    this.#historyEvicted = false;
    this.#conversation = undefined;
    this.#cleared = undefined;
  }

  reset(): void {
    this.#pendingWatch = false;
    this.resetConversation();
    this.#watchedUntil = 0;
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
    const history = this.#attachedHistory();
    this.#forgetConversation(history === undefined || history.framesSubject === subject);
    this.#cleared = { kind: "conversation-cleared", seq: ++this.#seq, v: AGENT_STREAM_PROTOCOL };
    this.#fitCommands(subject);
    const announced = messages !== undefined && this.restore(messages, dispatchMessageIdOf);
    if (publish && !announced && !(this.#owesRecovery && !this.#waiting() && this.#transition())) {
      this.publishReplacement(subject);
    }
  }

  #forgetConversation(preserveRecovery: boolean): void {
    const owesRecovery = preserveRecovery && this.#owesRecovery;
    this.#generation += 1;
    this.#historyRevision += 1;
    this.#transition(true);
    this.#owesRecovery = owesRecovery;
    this.#armWhenReady = owesRecovery || this.#pendingWatch;
    for (const key of this.#history.keys()) this.#drop(key);
    this.#pictures.clear();
    this.#picturesToVerify.clear();
    this.#toolStarts.clear();
    this.#toolEnds.clear();
    this.#order.reset();
    this.#pendingOrder = undefined;
    this.#ordering = undefined;
    this.#pageIndex = undefined;
    this.#coverage = undefined;
    this.#historyEvicted = false;
    this.#floor = undefined;
    this.#cutProofs = undefined;
  }

  publishReplacement(subject: string): void {
    if (this.#cleared !== undefined) this.#publishHistory(subject, 0);
  }

  backfill(subject: string, rows: readonly PositionedAgentStreamEvent[]): void {
    if (rows.length === 0) return;
    const before = this.#seq;
    let skipped = false;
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
        this.#raiseFloor({ at: position.at, key });
        skipped = true;
        continue;
      }
      const body = this.#render(slot.message, key, undefined, [], false);
      if (body === undefined) continue;
      const row = this.#fitRow(
        storedAgentStreamRow({
          at: position.at,
          key,
          body,
          committed: false,
          role: "event",
          seq: ++this.#seq,
          timestamp: slot.message.timestamp,
          written: true,
          settled: true,
        })
      );
      if (row === undefined) this.#refuseRow({ at: position.at, key }, true);
      if (row !== undefined) this.#put(row);
    }
    this.#publishHistory(subject, before);
    const history = this.#attachedHistory(subject);
    if (skipped && this.watched && history !== undefined) {
      history.unwatchedThrough = ++this.#seq;
      this.publishState(subject);
    }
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

  setPlan(subject: string, entries: readonly AgentStreamPlanEntry[], kept = false): void {
    const listed = entries.slice(0, AGENT_STREAM_WORK_LIMITS.planEntries).map(workEntry);
    const omitted = entries.length - listed.length;
    const json = JSON.stringify([listed, omitted]);
    if (json === this.#planJson) return;
    this.#planJson = json;
    this.#seq += 1;
    this.#plan = {
      entries: listed,
      kind: "plan",
      ...(omitted > 0 && { omitted }),
      ...(kept && { kept }),
      seq: this.#seq,
      v: AGENT_STREAM_PROTOCOL,
    };
    if (this.watched) this.#publishState(subject, this.#plan);
  }

  setSubagents(subject: string, subagents: readonly AgentStreamSubagent[], kept = false): void {
    const listed = keptSubagents(subagents).map(workSubagent);
    const omitted = subagents.length - listed.length;
    const json = JSON.stringify([listed, omitted]);
    if (json === this.#subagentsJson) return;
    this.#subagentsJson = json;
    this.#seq += 1;
    this.#subagents = {
      kind: "subagents",
      ...(omitted > 0 && { omitted }),
      ...(kept && { kept }),
      seq: this.#seq,
      subagents: listed,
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
    return this.#record(subject, raw, streaming, dispatchMessageId, source, written);
  }

  #record(
    subject: string,
    raw: unknown,
    streaming: boolean,
    dispatchMessageId: string | undefined,
    source: "journal" | "update" | AgentStreamPosition | undefined,
    written: boolean,
    batchAt?: number
  ): boolean {
    if (this.#pageIndex !== undefined && !this.watched) this.#pageIndex = undefined;
    const committed = source === "journal";
    const position = typeof source === "object" ? source.at : undefined;
    const kind = this.#kindOf(written, committed);
    const slot =
      batchAt !== undefined
        ? readSlot(raw, batchAt)
        : position === undefined
          ? this.#slot(raw, kind)
          : readSlot(raw, position);
    if (slot === null) return false;
    const { key, message } = slot;
    const previous = this.#history.get(key);
    const live = message.role === "assistant" && streaming;
    const noteSource = message.host.sourceEntryId;
    const newNote = typeof noteSource === "string" && noteSource !== previous?.body?.noteSource;
    if (previous?.settled && (live || (message.role === "event" && !newNote))) return false;
    if (source === "update" && this.#cleared !== undefined && previous === undefined) return false;
    const current = previous?.live ?? storedMessageFacts(previous?.body);
    if (
      previous?.committed === true &&
      previous.live === undefined &&
      !newNote &&
      (dispatchMessageId === undefined || dispatchMessageId === current.dispatchMessageId)
    )
      return false;
    if (live && this.#liveKey !== undefined && this.#liveKey !== key) this.finishLive(subject);
    const firstCommit = committed && previous?.committed !== true;
    const at = batchAt ?? this.#position(slot, kind, position, previous, firstCommit, subject);
    const publishOnly =
      !live &&
      previous === undefined &&
      written &&
      (committed || position !== undefined) &&
      this.#wouldDrop(key, at);
    if (message.role === "toolResult") this.#noteEnd(message.toolCallId);
    if (publishOnly) {
      this.#raiseFloor({ at, key });
      if (!this.watched) return false;
    }
    const dispatchId = dispatchMessageId ?? current.dispatchMessageId;
    const supersedes = current.supersedes ?? [];
    const sameId = dispatchId === current.dispatchMessageId;
    const keepFinished =
      !newNote && previous?.body !== undefined && (committed || previous.committed);
    let body: RenderedBody | undefined;
    const planned: PlannedPicture[] = [];
    let pictures = keepFinished ? previous.pictures : undefined;
    if (!live) {
      if (keepFinished) {
        body =
          sameId || previous.body?.idFrom !== "entry"
            ? previous.body
            : this.#replaceBody(previous, dispatchId, supersedes);
        pictures = recutPictures(previous, body);
      } else {
        body = this.#render(message, key, dispatchId, supersedes, publishOnly ? false : planned);
        const history = this.#attachedHistory(subject);
        const fromSource =
          body?.pictures !== undefined &&
          (committed || position !== undefined) &&
          history?.covers({ key, at }, raw) === true
            ? history.generation
            : undefined;
        if (fromSource !== undefined) planned.length = 0;
        pictures = pictureState(body, fromSource, written && position !== undefined);
      }
      if (body === undefined) {
        this.#drop(key);
        if (keepFinished)
          this.#cutWithProof(previous, previous.committed || previous.written, false);
        return false;
      }
    }
    const publish =
      !firstCommit ||
      previous === undefined ||
      position !== undefined ||
      previous.live !== undefined ||
      at !== previous.at ||
      !sameId ||
      newNote;
    const row = storedAgentStreamRow({
      at,
      body,
      committed: committed || previous?.committed === true,
      key,
      ...(live && {
        live: {
          message,
          ...(dispatchId !== undefined && { dispatchMessageId: copied(dispatchId) }),
          ...(supersedes.length > 0 && { supersedes }),
        },
      }),
      publishedAt: previous?.publishedAt,
      pictures,
      token: keepFinished ? previous.token : undefined,
      role: message.role,
      seq: publish || previous === undefined ? ++this.#seq : previous.seq,
      settled: !live,
      timestamp: keepFinished && previous !== undefined ? previous.timestamp : message.timestamp,
      written,
    });
    if (publishOnly) {
      this.#show(subject, row);
      return true;
    }
    const entry = this.#fitRow(row);
    if (entry === undefined) {
      this.#refuseRow(row);
      this.#drop(key);
      return false;
    }
    if (!this.#put(entry)) return false;
    this.#admitPictures(entry, planned, batchAt === undefined);
    if (entry.committed || entry.pictures?.positioned === true)
      this.#queuePictureVerification(entry.key);
    if (!publish) return false;
    this.#show(subject, entry, live);
    return true;
  }

  #position(
    slot: Slot,
    kind: ConversationRow,
    position: number | undefined,
    previous: Pick<RingEntry, "at"> | undefined,
    firstCommit: boolean,
    subject: string,
    onMove?: (row: RingEntry) => void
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
        if (onMove === undefined) this.#show(subject, moved);
        else onMove(moved);
      }
    }
    return at;
  }

  #facts(key: string, dispatchMessageId?: string, supersedes: readonly string[] = []): RowFacts {
    return {
      key,
      dispatchMessageId,
      supersedes,
      cursorPrefix: this.#attachedHistory()?.cursorPrefix ?? "",
      tools: this.#tools,
    };
  }

  #fail(work: RenderFailure, key: string): void {
    this.#deps.failed?.(new Error(`Agent stream ${work} for ${key.slice(0, 80)}`), work);
  }

  #render(
    message: ReadableMessage,
    key: string,
    id: string | undefined,
    supersedes: readonly string[],
    planned: PlannedPicture[] | false
  ): RenderedBody | undefined {
    const result = renderBody(
      { kind: "message", message },
      this.#facts(key, id, supersedes),
      planned === false ? {} : { picked: (picture) => planned.push(picture) }
    );
    if (result.kind === "unshowable") {
      this.#historyEvicted = true;
      this.#fail(result.reason, key);
    }
    return result.kind === "body" ? result.body : undefined;
  }

  #replaceBody(
    previous: RingEntry,
    id: string | undefined,
    supersedes: readonly string[]
  ): RenderedBody | undefined {
    if (previous.body === undefined) return undefined;
    const result = renderBody(
      { kind: "stored", body: previous.body },
      this.#facts(previous.key, id, supersedes)
    );
    if (result.kind === "unshowable") {
      this.#historyEvicted = true;
      this.#fail(result.reason, previous.key);
    }
    return result.kind === "body" ? result.body : undefined;
  }

  #admitPictures(row: RingEntry, planned: readonly PlannedPicture[], evict = true): void {
    for (const { digest, data, decoded } of planned) {
      this.#pictures.admit(row.token, digest, data, decoded, evict);
    }
  }

  #queuePictureVerification(key: string): void {
    const row = this.#history.get(key);
    const history = this.#attachedHistory();
    if (history === undefined || row?.pictures === undefined) return;
    const { state, sourceIn } = row.pictures;
    if (sourceIn === history.generation && state.every((value) => value === 2)) return;
    this.#picturesToVerify.set(row.key, row.token);
    if (this.#verifyingPictures) return;
    this.#verifyingPictures = true;
    queueMicrotask(() => void this.#verifyPictures());
  }

  #picturesToRead(key: string, history: AttachedHistory): PictureTarget[] {
    const row = this.#history.get(key);
    if (row?.pictures === undefined || (!row.committed && row.pictures.positioned !== true))
      return [];
    const { state, verifiedIn } = row.pictures;
    return (storedPictures(row.body).images ?? []).flatMap(({ digest, part }, index) =>
      (state[index] === 2 && row.pictures?.sourceIn === history.generation) ||
      (verifiedIn === history.generation && state[index] === 1)
        ? []
        : [
            {
              key,
              token: row.token,
              index,
              place: { digest, part, offset: 0, tie: row.historyTie },
            },
          ]
    );
  }

  async #verifyPictures(): Promise<void> {
    try {
      for (const [key, token] of this.#picturesToVerify) {
        this.#picturesToVerify.delete(key);
        if (this.#history.get(key)?.token !== token) continue;
        const history = this.#attachedHistory();
        if (history === undefined) continue;
        const generation = this.#generation;
        for (const target of this.#picturesToRead(key, history)) {
          if (
            generation !== this.#generation ||
            history !== this.#attachedHistory() ||
            this.#history.get(key)?.token !== target.token
          )
            break;
          try {
            const read = await history.readImage(target.place, false);
            if (generation === this.#generation && history === this.#attachedHistory()) {
              this.#confirmPicture(history, target, read?.data);
            }
          } catch {}
        }
      }
    } finally {
      this.#verifyingPictures = false;
    }
  }

  #confirmPicture(
    history: AttachedHistory,
    target: PictureTarget,
    data: string | undefined
  ): boolean {
    const row = this.#history.get(target.key);
    if (row?.token !== target.token || row.pictures === undefined) return false;
    const { state, verifiedIn } = row.pictures;
    const images = storedPictures(row.body).images;
    if (images?.[target.index]?.digest !== target.place.digest) return false;
    if (data !== undefined && imageDigest(data) === target.place.digest) {
      if (verifiedIn !== history.generation) {
        for (let index = 0; index < state.length; index++) {
          if (state[index] === 1) state[index] = 0;
        }
        row.pictures.verifiedIn = history.generation;
      }
      this.#pictures.release(row.token, target.place.digest);
      for (const [index, image] of images.entries()) {
        if (image.digest === target.place.digest) state[index] = 1;
      }
    }
    return true;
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
      const planned: PlannedPicture[] = [];
      const body = this.#render(
        message,
        previous.key,
        dispatchMessageId,
        supersedes ?? [],
        planned
      );
      if (body === undefined) return;
      const row = this.#fitRow(
        storedAgentStreamRow({
          ...previous,
          body,
          live: undefined,
          seq: ++this.#seq,
          settled: true,
          pictures: pictureState(body),
          token: undefined,
        })
      );
      if (row !== undefined && this.#put(row)) {
        this.#admitPictures(row, planned);
        this.#show(subject, row);
      } else if (row === undefined) {
        this.#refuseRow(previous);
      }
    } catch (error) {
      this.#deps.failed?.(error, "frame-size");
    }
  }

  #noteEnd(id: string | undefined): void {
    if (id === undefined || !this.#toolStarts.has(id)) return;
    this.#toolEnds.add(copied(id));
    if (this.#toolEnds.size > TOOL_STARTS_KEPT)
      this.#toolEnds.delete(this.#toolEnds.values().next().value ?? id);
  }

  toolStarted(subject: string, toolCallId: string): void {
    if (
      this.#deps.describeTools === undefined ||
      toolCallId.length > TOOL_ID_MAX_CHARS ||
      this.#toolStarts.has(toolCallId)
    )
      return;
    const live = this.#liveKey === undefined ? undefined : this.#history.get(this.#liveKey);
    const row =
      live?.live !== undefined && callsTool(live.live.message.host.content, toolCallId)
        ? live
        : [...this.#history.values()].findLast(({ body }) => bodyCallsTool(body, toolCallId));
    if (row === undefined) return;
    this.#toolStarts.set(copied(toolCallId), this.#deps.now());
    if (this.#toolStarts.size > TOOL_STARTS_KEPT)
      this.#toolStarts.delete(this.#toolStarts.keys().next().value ?? toolCallId);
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
    if (this.#kindOf(previous.written, previous.committed) === "counted")
      this.#order.count({ at: position.at, key });
    const entry = { ...previous, at: position.at, seq: ++this.#seq };
    if (
      previous.live === undefined &&
      this.#floor !== undefined &&
      compareHistory(entry, this.#floor) <= 0
    ) {
      this.#drop(key);
    } else this.#put(entry);
    this.#show(subject, entry);
  }

  supersede(subject: string, key: string, superseded: string): void {
    const previous = this.#history.get(key);
    if (previous === undefined || key === superseded || !this.#history.has(superseded)) return;
    this.#drop(superseded);
    const current = previous.live ?? storedMessageFacts(previous.body);
    const supersedes = [...(current.supersedes ?? []), copied(superseded.slice(2))].slice(
      -AGENT_STREAM_LIMITS.historyMessages
    );
    const body = this.#replaceBody(previous, current.dispatchMessageId, supersedes);
    if (body === undefined && previous.live === undefined) {
      this.#drop(key, true);
      return;
    }
    const entry = this.#fitRow(
      storedAgentStreamRow({
        ...previous,
        body,
        pictures: recutPictures(previous, body),
        seq: ++this.#seq,
        ...(previous.live !== undefined && { live: { ...previous.live, supersedes } }),
      })
    );
    if (entry === undefined) {
      this.#refuseRow(previous);
      this.#drop(key);
    } else if (this.#put(entry)) this.#show(subject, entry);
  }

  #fitRow(
    entry: RingEntry,
    room = this.#budget - this.#liveChargeExcept(entry.key)
  ): RingEntry | undefined {
    if (entry.charge <= room) return entry;
    if (entry.body?.described === undefined) return undefined;
    const stripped = storedAgentStreamRow({
      ...entry,
      body: { ...entry.body, described: undefined, overlayDelta: 0 },
    });
    return stripped.charge <= room ? stripped : undefined;
  }

  #refuseRow(
    entry: OrderedHistoryEntry & { committed?: boolean; written?: boolean },
    written = entry.committed || entry.written
  ): boolean {
    return this.#cutWithProof(entry, written === true, true);
  }

  #cutWithProof(entry: OrderedHistoryEntry, pageable: boolean, report: boolean): boolean {
    const history = this.#attachedHistory();
    if (history === undefined || !pageable) {
      if (report) this.#fail("row-over-budget", entry.key);
      return false;
    }
    const row = { at: entry.at, key: copied(entry.key) };
    const covers = history.coversAsync(row);
    if (covers === true) {
      this.#cutBefore(row);
      return true;
    }
    if (covers === false) {
      if (report) this.#fail("row-over-budget", row.key);
      return false;
    }
    const revision = this.#historyRevision;
    if (this.#cutProofs?.revision !== revision)
      this.#cutProofs = { revision, pending: 0, withheld: false };
    const proofs = this.#cutProofs;
    proofs.pending += 1;
    void covers.then((covered) => {
      proofs.pending -= 1;
      if (revision !== this.#historyRevision || history !== this.#attachedHistory()) return;
      const held = this.#history.has(row.key);
      const cut = covered && !held;
      if (cut) this.#cutBefore(row);
      else if (!covered && !held && report) this.#fail("row-over-budget", row.key);
      if (!cut && !proofs.withheld) return;
      proofs.withheld = false;
      history.unwatchedThrough = ++this.#seq;
      this.publishState(history.framesSubject);
    });
    return false;
  }

  #raiseFloor(entry: OrderedHistoryEntry): void {
    this.#historyEvicted = true;
    if (this.#historySource === undefined) return;
    if (this.#floor === undefined || compareHistory(entry, this.#floor) > 0)
      this.#floor = { at: entry.at, tie: historyTie(entry) };
  }

  #cutBefore(entry: OrderedHistoryEntry): void {
    this.#raiseFloor(entry);
    for (const row of this.#history.values()) {
      if (!this.#keptByCut(row, entry)) this.#drop(row.key);
    }
  }

  #keptByCut(row: RingEntry, entry: OrderedHistoryEntry): boolean {
    return row.live !== undefined || (row.key !== entry.key && compareHistory(row, entry) > 0);
  }

  #heldAfterCut(key: string, entry: OrderedHistoryEntry): number | undefined {
    const row = this.#history.get(key);
    return row !== undefined && this.#keptByCut(row, entry) ? row.at : undefined;
  }

  #liveChargeExcept(key: string): number {
    if (this.#liveKey === undefined || this.#liveKey === key) return 0;
    return this.#history.get(this.#liveKey)?.charge ?? 0;
  }

  #put(entry: RingEntry, evict = true): boolean {
    const previous = this.#history.get(entry.key);
    if (previous !== undefined) {
      if (previous.token !== entry.token) this.#pictures.release(previous.token);
      else if (previous.body?.pictures !== entry.body?.pictures) {
        const kept = new Set(storedPictures(entry.body).images?.map(({ digest }) => digest));
        for (const { digest } of storedPictures(previous.body).images ?? []) {
          if (!kept.has(digest)) this.#pictures.release(entry.token, digest);
        }
      }
    }
    this.#ringBytes += entry.charge - (previous?.charge ?? 0);
    this.#history.set(entry.key, entry);
    const kept = this.#coverage;
    const walked = kept?.found.get(entry.key);
    if (kept !== undefined && walked !== undefined && walked.at !== entry.at) kept.stale = true;
    if (entry.live !== undefined) this.#liveKey = entry.key;
    else if (this.#liveKey === entry.key) this.#liveKey = undefined;
    if (evict) this.#evict();
    return this.#history.get(entry.key) === entry;
  }

  #drop(key: string, evicted = false): void {
    const entry = this.#history.get(key);
    if (entry === undefined) return;
    this.#pageIndex?.rows.move(transcriptIndexKey(key), entry.at);
    const kept = this.#coverage;
    if (kept?.borrowed.has(key)) kept.stale = true;
    this.#ringBytes -= entry.charge;
    this.#history.delete(key);
    this.#pictures.release(entry.token);
    this.#picturesToVerify.delete(key);
    if (this.#liveKey === key) this.#liveKey = undefined;
    if (evicted) this.#raiseFloor(entry);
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
    if (this.#floor !== undefined && compareHistory({ at, key }, this.#floor) <= 0) return true;
    if (
      this.#ringBytes < this.#budget &&
      this.#history.size - Number(this.#liveKey !== undefined) < AGENT_STREAM_LIMITS.historyMessages
    )
      return false;
    const oldest = this.#oldest();
    return oldest !== undefined && compareHistory({ at, key }, oldest) < 0;
  }

  #evict(): void {
    while (
      this.#ringBytes > this.#budget ||
      this.#history.size - Number(this.#liveKey !== undefined) > AGENT_STREAM_LIMITS.historyMessages
    ) {
      const oldest = this.#oldest();
      if (oldest === undefined) break;
      this.#drop(oldest.key, true);
    }
  }

  #frame(
    entry: RingEntry,
    history: AttachedHistory | undefined,
    options: FramePresentation = {}
  ): FrameResult {
    const live = entry.live;
    const body =
      live === undefined
        ? entry.body
        : this.#render(
            live.message,
            entry.key,
            live.dispatchMessageId,
            live.supersedes ?? [],
            false
          );
    if (body === undefined) return { kind: "hidden" };
    return frameOf(
      { ...entry, body, streaming: live !== undefined },
      {
        ...options,
        cleared: this.#cleared,
        hasHistory: history !== undefined,
        images: this.#images(history),
        tools: this.#tools,
        pictureAvailable:
          options.pictureAvailable ??
          ((digest, index) => {
            const state = entry.pictures?.state[index];
            return (
              live !== undefined ||
              this.#pictures.owns(entry.token, digest) ||
              (state === 2 && entry.pictures?.sourceIn === history?.generation) ||
              (state === 1 && entry.pictures?.verifiedIn === history?.generation)
            );
          }),
      }
    );
  }

  #show(subject: string, entry: RingEntry, snapshot = false): void {
    if (!this.watched) {
      const history = this.#attachedHistory(subject);
      if (history !== undefined) history.unwatchedThrough = entry.seq;
      return;
    }
    this.#observedThrough = entry.seq;
    const now = this.#deps.now();
    if (
      snapshot &&
      entry.publishedAt !== undefined &&
      now - entry.publishedAt < AGENT_STREAM_LIMITS.snapshotIntervalMs
    )
      return;
    if (this.#history.get(entry.key) === entry) this.#put({ ...entry, publishedAt: now });
    const history = this.#attachedHistory(subject);
    const result = this.#frame(entry, history, { publishedAt: now });
    if (result.kind !== "frame") return;
    const described = result.described?.serialize();
    let shown = stamped(described ?? result.plain, now);
    if (shown.bytes > DESCRIBED_LIMIT) shown = stamped(result.plain, now);
    if (shown.bytes > DESCRIBED_LIMIT) shown = result.plain;
    if (shown.bytes > DESCRIBED_LIMIT) {
      const withoutPictures = this.#frame(entry, history, {
        publishedAt: now,
        pictureAvailable: () => false,
      });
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
    this.#historyRevision += 1;
    const walk = transcriptWalk();
    const inBranch = new Set<string>();
    const latest = this.#placedForRestore(messages, walk, undefined, inBranch);
    this.#order.adopt(walk.order);
    const rows: RingEntry[] = [];
    const pictures = new RestorePicturePlans(this.#pictures);
    let room = this.#budget - this.#liveChargeExcept("");
    const covered = this.#passCoverage();
    for (let index = latest.length - 1; index >= 0; index -= 1) {
      const slot = latest[index];
      if (slot === undefined) continue;
      if (this.#history.get(slot.key)?.live !== undefined) continue;
      if (this.#floor !== undefined && compareHistory(slot, this.#floor) <= 0) break;
      if (rows.length >= AGENT_STREAM_LIMITS.historyMessages || room <= ROW_FIXED_BYTES) {
        if (!this.#cutWithProof(slot, true, false) && this.#historySource === undefined)
          this.#historyEvicted = true;
        break;
      }
      const planned: PlannedPicture[] = [];
      const row = this.#restoredRow(slot, dispatchMessageIdOf, planned, covered);
      if (row === undefined) {
        this.#drop(slot.key);
        continue;
      }
      const fit = this.#fitRow(row, room);
      if (fit === undefined) {
        this.#refuseRow(row);
        break;
      }
      room -= fit.charge;
      rows.push(fit);
      pictures.add(fit, planned);
    }
    if (whole === undefined) this.#removeDeparted(inBranch, rows.at(-1)?.at);
    this.#installRestore(rows, pictures);
    this.#pendingOrder = this.#attachedHistory() === undefined ? undefined : whole;
    this.#ordering = undefined;
    if (!this.watched && !this.#armWhenReady) return false;
    if (this.#pendingOrder === undefined) {
      if (this.watched) this.#observedThrough = this.#seq;
      return this.#transition();
    }
    this.#armWhenReady = true;
    return this.#continueOrdering(true);
  }

  async restoreHistory<M, Body>(
    transcript: AgentStreamHistoryRead<M, Body>,
    priorTo: number,
    isCurrent: () => boolean
  ): Promise<boolean> {
    const history = this.#attachedHistory();
    if (history === undefined || !isCurrent()) return false;
    const revision = ++this.#historyRevision;
    const current = () =>
      this.#historyRevision === revision && isCurrent() && this.#attachedHistory() === history;
    const walk = transcriptWalk(priorTo);
    const inBranch = new Set<string>();
    const latest = this.#placedForRestore(
      transcript.messages,
      walk,
      transcript.positionOf,
      inBranch
    );
    const rows: RingEntry[] = [];
    const observed = new Map<string, RingEntry | undefined>();
    const hidden = new Map<string, RingEntry>();
    let skipped: OrderedHistoryEntry | undefined;
    let room = this.#budget - this.#liveChargeExcept("");
    const collected = await transcript.withMessageBodies(async (materialize) => {
      for (let index = latest.length - 1; index >= 0; index -= 1) {
        const slot = latest[index];
        if (slot === undefined) continue;
        if (!current()) return false;
        const prior = this.#history.get(slot.key);
        if (prior?.live !== undefined) continue;
        if (this.#floor !== undefined && compareHistory(slot, this.#floor) <= 0) break;
        if (rows.length >= AGENT_STREAM_LIMITS.historyMessages || room <= ROW_FIXED_BYTES) {
          skipped = { at: slot.at, key: slot.key };
          break;
        }
        let row: RingEntry | undefined;
        if (prior?.body !== undefined && prior.body.noteSource === undefined) {
          row = this.#restoredFrom({ ...prior, at: slot.at });
        } else {
          const raw = await materialize(slot.raw);
          if (!current()) return false;
          row = this.#restoredRow(
            { ...slot, raw },
            transcript.dispatchMessageIdOf,
            false,
            () => true
          );
        }
        if (row === undefined) {
          if (prior !== undefined) hidden.set(slot.key, prior);
          continue;
        }
        const fit = this.#fitRow(row, room);
        if (fit === undefined) {
          skipped = { at: row.at, key: row.key };
          break;
        }
        room -= fit.charge;
        rows.push(fit);
        observed.set(fit.key, prior);
      }
      return true;
    });
    if (collected !== true || !current()) return false;
    this.#order.adopt(walk.order);
    const unchanged = rows.filter((row) => this.#history.get(row.key) === observed.get(row.key));
    if (skipped !== undefined) this.#cutBefore(skipped);
    for (const [key, prior] of hidden) {
      if (this.#history.get(key) === prior) this.#drop(key);
    }
    if (!Number.isFinite(priorTo)) this.#removeDeparted(inBranch, rows.at(-1)?.at);
    const floor = this.#floor;
    this.#installRestore(
      unchanged.filter((row) => floor === undefined || compareHistory(row, floor) > 0)
    );
    return true;
  }

  #removeDeparted(inBranch: ReadonlySet<string>, oldest = -Infinity): void {
    for (const row of this.#history.values()) {
      if (row.at >= oldest && row.committed && row.live === undefined && !inBranch.has(row.key))
        this.#drop(row.key);
    }
  }

  #walkCoverage<M>(
    messages: readonly M[],
    positionOf: ((message: M) => { readonly at: number } | undefined) | undefined,
    state: CoverageWalk = {
      borrowed: new Set(),
      found: new Map(),
      read: 0,
      walk: transcriptWalk(),
    },
    heldAt?: (key: string) => number | undefined
  ): CoverageWalk {
    const borrowed = (key: string) => state.borrowed.add(key);
    for (let index = state.read; index < messages.length; index += 1) {
      const candidate = messages[index];
      if (candidate === undefined) continue;
      let at: number | undefined;
      let key: string | undefined;
      if (positionOf === undefined) {
        const entry = this.#placeNext(
          state.walk,
          candidate,
          undefined,
          undefined,
          heldAt,
          borrowed
        );
        at = entry?.at;
        key = entry?.key;
      } else {
        at = positionOf(candidate)?.at;
        key = readSlot(candidate, at)?.key;
      }
      if (key === undefined) continue;
      const seen = state.found.get(key);
      if (seen === undefined) state.found.set(key, { at, last: index });
      else seen.last = index;
    }
    state.read = messages.length;
    return state;
  }

  #covered<M>(state: CoverageWalk, messages: readonly M[]): SourceCoverage {
    return (row, raw) => {
      const seen = state.found.get(row.key);
      return (
        seen !== undefined &&
        seen.at === row.at &&
        (raw === undefined || messages[seen.last] === raw)
      );
    };
  }

  #keptWalk<M, Body>(transcript: AgentStreamHistoryRead<M, Body>): CoverageWalk {
    const { messages, positionOf } = transcript;
    let kept = this.#coverage;
    if (
      kept === undefined ||
      kept.stale ||
      kept.source.deref() !== messages ||
      messages.length < kept.read
    ) {
      kept = {
        borrowed: new Set(),
        found: new Map(),
        read: 0,
        source: new WeakRef(messages),
        stale: false,
        walk: transcriptWalk(),
      };
      this.#coverage = kept;
    }
    this.#walkCoverage(messages, positionOf, kept);
    return kept;
  }

  #passCoverage(): SourceCoverage {
    let lookup: SourceCoverage | undefined;
    return (row, raw) => {
      if (lookup === undefined) lookup = this.#attachedHistory()?.pageable() ?? (() => false);
      return lookup(row, raw);
    };
  }

  #restoredRow<M>(
    { at, key, raw }: TranscriptEntry<M>,
    dispatchMessageIdOf?: (message: M) => string | undefined,
    planned: PlannedPicture[] | false = false,
    covered: SourceCoverage = (row, given) => this.#attachedHistory()?.covers(row, given) === true
  ): RingEntry | undefined {
    const previous = this.#history.get(key);
    if (previous?.body !== undefined && previous.body.noteSource === undefined) {
      return this.#restoredFrom({ ...previous, at });
    }
    const message = readMessage(raw, at);
    if (message === null) return undefined;
    const facts = storedMessageFacts(previous?.body);
    const id = dispatchMessageIdOf?.(raw) ?? facts.dispatchMessageId;
    const body = this.#render(message, key, id, facts.supersedes ?? [], planned);
    if (body === undefined) return undefined;
    const history = this.#attachedHistory();
    const sourceIn =
      body.pictures !== undefined && history !== undefined && covered({ key, at }, raw)
        ? history.generation
        : undefined;
    if (sourceIn !== undefined && planned !== false) planned.length = 0;
    return storedAgentStreamRow({
      at,
      key,
      body,
      committed: this.#deps.journalOrder === true,
      role: message.role,
      seq: 0,
      timestamp: message.timestamp,
      written: true,
      settled: true,
      pictures: pictureState(body, sourceIn, this.#deps.journalOrder !== true),
    });
  }

  #restoredFrom(row: RingEntry): RingEntry {
    if (this.#deps.journalOrder === true || row.committed) return { ...row, committed: true };
    return row.pictures === undefined
      ? row
      : { ...row, pictures: { ...row.pictures, positioned: true } };
  }

  #installRestore(rows: RingEntry[], plans?: RestorePicturePlans): void {
    const remaining =
      this.#attachedHistory() === undefined ? new Set(this.#history.keys()) : undefined;
    for (const row of rows.reverse()) {
      if (this.#history.get(row.key)?.live !== undefined) continue;
      if (remaining?.has(row.key) && !this.#deps.journalOrder && row.body?.noteSource === undefined)
        continue;
      this.#put(row.seq === 0 ? { ...row, seq: ++this.#seq } : row, false);
      if (remaining?.delete(row.key)) this.#keepLast(row.key);
    }
    for (const key of remaining ?? []) this.#keepLast(key);
    this.#evict();
    this.#admitRestoredPictures(rows, plans);
  }

  #keepLast(key: string): void {
    const row = this.#history.get(key);
    if (row === undefined) return;
    this.#history.delete(key);
    this.#history.set(key, row);
  }

  #admitRestoredPictures(rows: readonly RingEntry[], plans?: RestorePicturePlans): void {
    for (let index = rows.length - 1; index >= 0; index--) {
      const row = rows[index];
      if (row === undefined || this.#history.get(row.key)?.token !== row.token) continue;
      if (plans !== undefined) this.#admitPictures(row, plans.forRow(row), false);
      if (row.pictures?.state.includes(0)) this.#queuePictureVerification(row.key);
    }
  }

  commitBatch<M>(
    subject: string,
    messages: Iterable<M>,
    dispatchIdOf: (message: M) => string | undefined,
    positionOf?: (message: M) => AgentStreamPosition | undefined
  ): void {
    const candidates = new Map<
      string,
      TranscriptEntry<M> & {
        readonly id: string | undefined;
        readonly noteSource: string | undefined;
      }
    >();
    const moved: RingEntry[] = [];
    for (const raw of messages) {
      const id = dispatchIdOf(raw);
      const position = positionOf?.(raw)?.at;
      const slot = position === undefined ? this.#slot(raw, "counted") : readSlot(raw, position);
      if (slot === null) continue;
      const candidate = candidates.get(slot.key);
      const held = this.#history.get(slot.key);
      const priorId =
        candidate?.id ??
        held?.live?.dispatchMessageId ??
        storedMessageFacts(held?.body).dispatchMessageId;
      const noteSource = stringField(slot.message.host, "sourceEntryId");
      const previousNote = candidate?.noteSource ?? held?.body?.noteSource;
      const firstCommit = candidate === undefined && held?.committed !== true;
      if (
        !firstCommit &&
        (id === undefined || id === priorId) &&
        (noteSource === undefined || noteSource === previousNote)
      )
        continue;
      if (slot.message.role === "toolResult") this.#noteEnd(slot.message.toolCallId);
      const at = this.#position(
        slot,
        "counted",
        position,
        candidate ?? held,
        firstCommit,
        subject,
        (row) => moved.push(row)
      );
      const sameSource =
        candidate !== undefined && (noteSource === undefined || noteSource === previousNote);
      candidates.set(
        slot.key,
        sameSource
          ? { ...candidate, id: id ?? priorId }
          : { at, key: slot.key, raw, id: id ?? priorId, noteSource }
      );
    }
    for (const row of moved) this.#show(subject, row);

    const history = this.#attachedHistory(subject);
    for (const [key, { raw, at, id }] of candidates) {
      if (!this.#history.has(key)) continue;
      this.#record(subject, raw, false, id, "journal", true, at);
      candidates.delete(key);
    }
    const latest = [...candidates.values()];
    if (history !== undefined) latest.sort(compareHistory);
    let first = latest.length;
    let refused: RingEntry | undefined;
    const rows: RingEntry[] = [];
    const pictures = new RestorePicturePlans(this.#pictures);
    let room = this.#budget - this.#liveChargeExcept("");
    const covered = this.#passCoverage();
    for (let index = latest.length - 1; index >= 0; index--) {
      const slot = latest[index];
      if (slot === undefined) continue;
      if (
        rows.length >= AGENT_STREAM_LIMITS.historyMessages ||
        room <= ROW_FIXED_BYTES ||
        this.#wouldDrop(slot.key, slot.at)
      )
        break;
      const planned: PlannedPicture[] = [];
      const row = this.#restoredRow(slot, () => slot.id, planned, covered);
      if (row !== undefined) {
        const fit = this.#fitRow(row, room);
        if (fit === undefined) {
          refused = row;
          break;
        }
        room -= fit.charge;
        rows.push(fit);
        pictures.add(fit, planned);
      }
      first = index;
    }
    let witnessed = false;
    if (first > 0) {
      const skipped = latest[first - 1];
      if (history !== undefined && refused !== undefined) witnessed = this.#refuseRow(refused);
      else if (history !== undefined && skipped !== undefined)
        witnessed = this.#cutWithProof(skipped, true, false);
      if (this.watched) {
        const pageable = witnessed ? history?.pageable() : undefined;
        for (const slot of latest.slice(0, first)) {
          if (pageable?.(slot) === true) continue;
          const row =
            refused?.key === slot.key
              ? refused
              : this.#restoredRow(slot, () => slot.id, false, pageable ?? covered);
          if (row !== undefined) this.#show(subject, { ...row, seq: ++this.#seq });
        }
      }
    }
    const installed: RingEntry[] = [];
    for (const row of rows.reverse()) {
      const entry = { ...row, seq: ++this.#seq };
      if (this.#put(entry)) installed.push(entry);
    }
    this.#admitRestoredPictures(installed, pictures);
    for (const entry of installed) {
      this.#show(subject, entry);
    }
    if (witnessed && this.watched && history !== undefined) {
      history.unwatchedThrough = ++this.#seq;
      this.publishState(subject);
    }
  }

  #continueOrdering(announce: boolean): boolean {
    const pending = this.#pendingOrder;
    if (pending === undefined) return false;
    this.#ordering ??= this.#orderWalk(pending);
    const walk = this.#ordering;
    const revision = this.#historyRevision;
    const slice = new LoopSlice();
    try {
      for (;;) {
        const step = walk.next();
        if (step.done === true) return this.#ordered(step.value, announce);
        if (slice.spent) break;
      }
    } catch (error) {
      return this.#ordered(false, announce, error);
    }
    this.#watchedUntil = 0;
    setTimeout(() => {
      if (this.#ordering !== walk || this.#historyRevision !== revision) return;
      this.#continueOrdering(true);
    }, 0);
    return false;
  }

  #ordered(ready: boolean, announce: boolean, error?: unknown): boolean {
    this.#ordering = undefined;
    this.#pendingOrder = undefined;
    if (!ready)
      this.#deps.failed?.(
        error ?? new Error("Agent stream ordering source unavailable"),
        "ordering"
      );
    return this.#transition(false, announce);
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
      else if (
        (pagesOnly === undefined || compareHistory(entry, pagesOnly) > 0) &&
        !hiddenMessage(message)
      )
        pagesOnly = entry;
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
    if (pagesOnly !== undefined) this.#cutBefore(pagesOnly);
    this.#order = order;
    for (const draft of moved) {
      if (this.#history.get(draft.key) === draft) this.#show(history.framesSubject, draft);
    }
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

  #placedForRestore<M>(
    messages: Iterable<M>,
    walk: TranscriptWalk,
    positionOf: ((message: M) => AgentStreamPosition | undefined) | undefined,
    inBranch: Set<string>
  ): TranscriptEntry<M>[] {
    const rows = new Map<string, TranscriptEntry<M>>();
    for (const entry of this.#placed(messages, walk, positionOf, inBranch))
      rows.set(entry.key, entry);
    const entries = [...rows.values()];
    return this.#attachedHistory() === undefined ? entries : entries.sort(compareHistory);
  }

  #placeNext<M>(
    walk: TranscriptWalk,
    raw: M,
    positionOf: ((message: M) => { readonly at: number } | undefined) | undefined,
    indexed?: TranscriptRows,
    heldAt?: (key: string) => number | undefined,
    borrowed?: (key: string) => void
  ): TranscriptEntry<M> | undefined {
    const { order, walked } = walk;
    const position = positionOf?.(raw);
    const slot = readSlot(raw, position?.at ?? order.next(undefined));
    if (slot === null) return undefined;
    const { key, message } = slot;
    if ((position?.at ?? message.timestamp) >= walk.priorTo) return undefined;
    if (key === walk.restartAt) order.reset();
    const indexKey = indexed === undefined ? undefined : transcriptIndexKey(key);
    const first = indexKey === undefined ? walked.get(key) : indexed?.rowOf(indexKey)?.at;
    const held = heldAt === undefined ? this.#history.get(key)?.at : heldAt(key);
    const own = first ?? position?.at;
    const at = held ?? own ?? order.next(message.timestamp, key);
    if (
      borrowed !== undefined &&
      held !== undefined &&
      held !== (own ?? order.next(message.timestamp, key))
    )
      borrowed(key);
    order.count({ at, key });
    if (first === undefined && indexKey === undefined) walked.set(key, at);
    return { at, key, raw, indexKey };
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
    const { transcriptSources, ...replay } = this.#replay(sessionID, history);
    return {
      ...replay,
      seq: this.#seq,
      ...(transcriptSources !== undefined && { transcriptSources }),
    };
  }

  #replayReply(sessionID: string): string | undefined {
    const history = this.#attachedHistory(agentStreamFramesSubject(sessionID));
    return this.#sealReply(this.replay(sessionID), history);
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
    let used =
      JSON_ARRAY_BYTES +
      clear +
      tail.reduce((bytes, frame, index) => bytes + jsonBytes(frame) + Number(index > 0), 0);
    const byteLimit = AGENT_STREAM_LIMITS.historyBytes - used - Number(tail.length > 0);
    const kept: {
      row: RingEntry;
      shown: Serialized;
      described: Extract<FrameResult, { kind: "frame" }>["described"];
    }[] = [];
    let cut = false;
    for (let index = ordered.length - 1; index >= 0; index -= 1) {
      const entry = ordered[index];
      if (entry === undefined) continue;
      const separator = Number(kept.length > 0 || tail.length > 0);
      const available = AGENT_STREAM_LIMITS.historyBytes - used - separator;
      const result = this.#frame(entry, history, {
        after: after ?? 0,
        byteLimit,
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
      if (describe === undefined || used + describe.maxGrowth > AGENT_STREAM_LIMITS.historyBytes)
        continue;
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
      const proofs =
        this.#cutProofs?.revision === this.#historyRevision ? this.#cutProofs : undefined;
      const paged = history !== undefined && (cut || this.#needsTranscript(history));
      if (paged && proofs !== undefined && proofs.pending > 0) proofs.withheld = true;
      const floor = this.#floor;
      const boundary =
        floor === undefined
          ? kept[0]?.row
          : kept.find(({ row }) => compareHistory(row, floor) > 0)?.row;
      const earlier =
        history === undefined
          ? undefined
          : paged && proofs?.withheld !== true
            ? historyCursor(history.secret, boundary)
            : null;
      return {
        frames,
        session_id: sessionID,
        v: AGENT_STREAM_PROTOCOL,
        ...(this.#conversation === undefined ? {} : { conversation: this.#conversation }),
        ...(earlier === undefined ? {} : { earlier }),
        ...(history === undefined ? {} : { unwatchedThrough: history.unwatchedThrough }),
        transcriptSources,
      };
    };
    const response = reply();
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

  async historyReply(sessionID: string, before: string): Promise<string | undefined> {
    const generation = this.#generation;
    const history = this.#attachedHistory(agentStreamFramesSubject(sessionID));
    if (history === undefined) return undefined;
    const page = await this.history(sessionID, before);
    if (
      page === undefined ||
      this.#generation !== generation ||
      this.#attachedHistory() !== history
    )
      return undefined;
    const answer =
      page.earlier === undefined || history.cursorPrefix === ""
        ? page
        : {
            ...page,
            earlier: `${history.cursorPrefix}${page.earlier}`,
          };
    return this.#sealReply(answer, history, before);
  }

  #sealReply(
    answer: AgentStreamHistoryPage | AgentStreamReplay,
    history?: AttachedHistory,
    before?: string
  ): string | undefined {
    const rowFrame = (frame: AgentStreamFrame) =>
      frame.kind === "message" || frame.kind === "tool-result";
    const frames = [...answer.frames];
    const json = sealAgentStreamReply(
      answer,
      (keepLast) => {
        const index = frames.findIndex(rowFrame);
        if (index === -1) return undefined;
        if ((keepLast || "kind" in answer) && !frames.slice(index + 1).some(rowFrame))
          return undefined;
        frames.splice(index, 1);
        if (history === undefined) return { ...answer, frames };
        const oldest = frames.find(rowFrame);
        let boundary = before ?? historyCursor(history.secret, undefined);
        if (oldest?.kind === "message" && oldest.message.historyTie !== undefined) {
          boundary = historyCursor(history.secret, {
            at: oldest.message.at,
            tie: oldest.message.historyTie,
          });
        } else if (oldest?.kind === "tool-result") {
          boundary = historyCursor(history.secret, {
            at: oldest.result.at,
            key: `t:${oldest.result.toolCallId}`,
          });
        }
        return { ...answer, frames, earlier: `${history.cursorPrefix}${boundary}` };
      },
      this.#deps.replyBytes
    );
    if (json === undefined) this.#fail("reply-envelope", answer.session_id);
    return json;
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
    positionOf: ((message: M) => { readonly at: number } | undefined) | undefined,
    watch = true
  ): Promise<PageIndex | undefined> {
    let index = this.#pageIndex;
    const generation = this.#historyRevision;
    if (
      index === undefined ||
      index.history !== history ||
      index.source.deref() !== messages ||
      messages.length < index.read ||
      index.generation !== generation
    ) {
      index = {
        generation,
        history,
        source: new WeakRef(messages),
        read: 0,
        rows: new TranscriptRows(),
        walk: transcriptWalk(Number.POSITIVE_INFINITY, this.#order.first),
      };
      this.#pageIndex = index;
    }
    const slice = new LoopSlice();
    while (index.read < messages.length) {
      const position = index.read;
      const raw = messages[position];
      const entry =
        raw === undefined ? undefined : this.#placeNext(index.walk, raw, positionOf, index.rows);
      if (entry?.indexKey !== undefined) index.rows.add(entry.indexKey, entry.at, position);
      index.read = position + 1;
      if (!slice.spent) continue;
      await slice.next();
      if (
        this.#historyRevision !== generation ||
        this.#attachedHistory() !== history ||
        (watch && !this.watched)
      )
        return undefined;
    }
    return index;
  }

  async #transcriptPage<M, Body>(
    history: AttachedHistory,
    boundary: HistoryBoundary,
    transcript: AgentStreamHistoryRead<M, Body>
  ): Promise<AgentStreamHistoryPage | undefined> {
    const generation = this.#generation;
    const revision = this.#historyRevision;
    const current = () =>
      generation === this.#generation &&
      revision === this.#historyRevision &&
      this.#attachedHistory() === history &&
      this.watched;
    const messages = transcript.messages;
    const index = await this.#indexed(history, messages, transcript.positionOf);
    if (index === undefined || !current()) return undefined;
    const images = this.#images(history);
    const supersedes: readonly string[] = [];
    for (let attempt = 0; attempt < 3; attempt += 1) {
      const rows = Array.from(this.#history.values(), ({ key, at, historyTie }) => ({
        key,
        at,
        historyTie,
      }));
      const kept = new Set(rows.map(({ key }) => transcriptIndexKey(key)));
      const indexed = index.rows.page(boundary, kept);
      const selection = selectHistoryPage([...rows, ...indexed], boundary);
      if (selection === undefined) return undefined;
      const candidates: M[] = [];
      for (const entry of selection.candidates) {
        if (!("position" in entry)) continue;
        const message = messages[entry.position];
        if (message !== undefined) candidates.push(message);
      }
      let moved = false;
      const page = await transcript.withMessageBodies(
        (materialize) =>
          buildHistoryPage(
            history.sessionID,
            history.secret,
            selection,
            (entry, remainingBytes) => {
              if (!current()) return undefined;
              const presentation = { page: "earlier" as const, remainingBytes };
              if (!("position" in entry)) {
                const row = this.#history.get(entry.key);
                if (row?.at === entry.at && row.historyTie === entry.historyTie)
                  return this.#frame(row, history, presentation);
                moved = true;
                return undefined;
              }
              const raw = messages[entry.position];
              if (raw === undefined) return undefined;
              return materialize(raw).then((data) => {
                if (!current()) return undefined;
                const indexedRow = index.rows.rowOf(entry.indexKey);
                if (
                  messages[entry.position] !== raw ||
                  indexedRow?.at !== entry.at ||
                  indexedRow.position !== entry.position
                ) {
                  moved = true;
                  return undefined;
                }
                const slot = readSlot(data, entry.at);
                if (slot === null) return { kind: "hidden" } as const;
                if (transcriptIndexKey(slot.key) !== entry.indexKey) return undefined;
                const frame = renderPageFrame(
                  slot.message,
                  this.#facts(slot.key, transcript.dispatchMessageIdOf?.(data), supersedes),
                  {
                    at: entry.at,
                    seq: AGENT_STREAM_TRANSCRIPT_SEQ,
                    streaming: false,
                    historyTie: entry.tie,
                  },
                  {
                    ...presentation,
                    cleared: this.#cleared,
                    hasHistory: true,
                    images,
                    tools: this.#tools,
                  }
                );
                if (frame.kind !== "unshowable") return frame;
                this.#historyEvicted = true;
                this.#fail(frame.reason, slot.key);
                return { kind: "hidden" } as const;
              });
            }
          ),
        candidates
      );
      if (!current()) return undefined;
      if (!moved) return page;
    }
    return undefined;
  }

  #images(history: AttachedHistory | undefined): MintImageCursor | undefined {
    if (history === undefined) return undefined;
    return (tie, part, digest) =>
      `${history.cursorPrefix}${imageCursor(history.secret, { digest, offset: 0, part, tie })}`;
  }

  #heldByTie(tie: string): RingEntry | undefined {
    for (const entry of this.#history.values()) {
      if (entry.historyTie === tie) return entry;
    }
    return undefined;
  }

  #pictureReadStart(place: ImagePlace): {
    readonly heldOrLive: string | undefined;
    readonly target: PictureTarget | undefined;
  } {
    const row = this.#heldByTie(place.tie);
    const host = row?.live?.message.host;
    const heldOrLive =
      row?.committed === true || row?.pictures?.positioned === true
        ? undefined
        : ((host === undefined ? undefined : rowImageData(host, place)) ??
          (row !== undefined && this.#pictures.owns(row.token, place.digest)
            ? this.#pictures.read(place.digest)
            : undefined));
    const index =
      storedPictures(row?.body).images?.findIndex(({ digest }) => digest === place.digest) ?? -1;
    return {
      heldOrLive,
      target:
        row === undefined || index < 0
          ? undefined
          : { key: row.key, token: row.token, index, place },
    };
  }

  async #imagePiece(
    history: AttachedHistory,
    before: string
  ): Promise<AgentStreamHistoryPage | undefined> {
    const place = readImageCursor(history.secret, before);
    if (place === undefined) return undefined;
    const generation = this.#generation;
    const { heldOrLive, target } = this.#pictureReadStart(place);
    let read: ImageRead | undefined;
    if (heldOrLive !== undefined) {
      read = { data: heldOrLive };
    } else {
      try {
        read = await history.readImage(place);
      } catch {
        read = undefined;
      }
      if (generation !== this.#generation || this.#attachedHistory() !== history || !this.watched)
        return undefined;
      if (target !== undefined) {
        const current = this.#confirmPicture(history, target, read?.data);
        if (
          current &&
          read?.data === undefined &&
          this.#pictures.owns(target.token, place.digest)
        ) {
          read = { data: this.#pictures.read(place.digest) };
        }
      }
    }
    if (read?.data === undefined) return undefined;
    const piece = imagePiece(
      history.sessionID,
      read.data,
      place,
      (offset) => `${history.cursorPrefix}${imageCursor(history.secret, { ...place, offset })}`
    );
    return (
      piece && {
        ...piece,
        transcriptSources: read.transcriptSources ?? this.#deps.transcriptSources(),
      }
    );
  }

  async #transcriptImage<M, Body>(
    history: AttachedHistory,
    place: ImagePlace,
    transcript: AgentStreamHistoryRead<M, Body>,
    watch: boolean
  ): Promise<string | undefined> {
    const generation = this.#historyRevision;
    const index = await this.#indexed(history, transcript.messages, transcript.positionOf, watch);
    if (index === undefined || generation !== this.#historyRevision) return undefined;
    const current = () =>
      generation === this.#historyRevision &&
      this.#attachedHistory() === history &&
      (!watch || this.watched);
    const position = await index.rows.positionOfTie(place.tie, current);
    if (!current()) return undefined;
    const raw = position === undefined ? undefined : transcript.messages[position];
    if (raw === undefined) return undefined;
    return transcript.withMessageBodies(async (materialize) => {
      const body: unknown = await materialize(raw);
      if (
        generation !== this.#historyRevision ||
        this.#attachedHistory() !== history ||
        (watch && !this.watched)
      )
        return undefined;
      return typeof body === "object" && body !== null ? rowImageData(body, place) : undefined;
    });
  }
}
