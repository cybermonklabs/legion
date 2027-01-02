import { randomBytes } from "node:crypto";
import {
  AGENT_STREAM_EVENT_ID_PREFIX,
  AGENT_STREAM_HISTORY_PROBE,
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_PROTOCOL,
  AGENT_STREAM_SOURCE_HEADING_SUFFIX,
  AGENT_STREAM_TRANSCRIPT_SEQ,
  AGENT_STREAM_TRUNCATION_SUFFIX,
  AGENT_STREAM_WATCH_TTL_MS,
  AGENT_STREAM_WORK_LIMITS,
  type AgentStreamCommand,
  type AgentStreamConversationFrame,
  type AgentStreamDeliveredMessage,
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
  type AgentStreamPart,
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
  blockPlaceholder,
  capAgentStreamText,
  formatAgentStreamDeliveredMessage,
  formatAgentStreamPiCardText,
  isAgentStreamHistoryCursor,
  isTypableCommandName,
  type TranscriptSources,
} from "@legion/contracts";
import { actorName } from "@legion/contracts/actor-label";
import {
  type AgentStreamBackgroundJob,
  type AgentStreamEventKind,
  type AgentStreamFailure,
  readAgentStreamEventKind,
  readAgentStreamFailure,
} from "@legion/contracts/agent-stream";
import {
  AGENT_STREAM_TOOL_LIMITS,
  type AgentStreamToolChild,
  readAgentStreamToolEnd,
} from "@legion/contracts/agent-stream-tools";
import { cutText } from "@legion/contracts/text-cut";
import { readInboundCard } from "@legion/envoy-client/inbound-card";
import type { ContextUsage } from "@legion/pi-shared/pi-types";
import {
  type AgentStreamHistoryRead,
  type AgentStreamHistorySource,
  agentStreamFrameWithFailure,
  agentStreamFrameWithoutTools,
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
  splitAgentStreamFailure,
  type TranscriptEntry,
  TranscriptRows,
  type UncountedRows,
} from "./agent-stream-history";
import {
  countedImages,
  describeImages,
  heldImageData,
  type ImagePlace,
  imageCursor,
  imageData,
  imagePiece,
  isImageCursor,
  type ListedImages,
  listEventImages,
  listImages,
  listRowImages,
  type MintImageCursor,
  readImageCursor,
  rowImages,
  withoutCardPictures,
  withoutMadePictures,
} from "./agent-stream-images";
import { toolCallTitle } from "./agent-stream-tool-title";
import {
  type AgentStreamHostJob,
  type AgentStreamToolDescriber,
  type AgentStreamToolFrames,
  type AgentStreamToolOutcome,
  type AgentStreamWork,
  type AgentStreamWorkCall,
  type AgentStreamWorkEnd,
  describedCall,
  describedResult,
  noteWork,
  noteWorkEnd,
  resultChildren,
  TOOL_STARTS_KEPT,
  toolCallIds,
  WAITING_RESULTS_KEPT,
  waitedWork,
  workState,
} from "./agent-stream-tools";
import { contentText } from "./card-content";
import { LoopSlice } from "./loop-slice";
import { storedFacts, storedTag, stringField } from "./read-once";

export type { AgentStreamHistoryRead, AgentStreamHistorySource } from "./agent-stream-history";
export { conversationPlace } from "./agent-stream-history";
export { type SizedImage, sizedImage } from "./agent-stream-images";

export interface AgentStreamEvent {
  readonly role: "event";
  readonly id: string;
  readonly timestamp: number | undefined;
  readonly origin: string;
  readonly readBackgroundJobs?: () => readonly AgentStreamBackgroundJob[];
  readonly readWorkEnds?: () => readonly AgentStreamWorkEnd[];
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

interface HostMessage {
  readonly role?: unknown;
  readonly content?: unknown;
  readonly timestamp?: unknown;
  readonly toolCallId?: unknown;
  readonly toolName?: unknown;
  readonly isError?: unknown;
  readonly model?: unknown;
  readonly provider?: unknown;
  readonly tag?: unknown;
  readonly streamId?: unknown;
  readonly customType?: unknown;
  readonly display?: unknown;
  readonly details?: unknown;
  readonly id?: unknown;
  readonly origin?: unknown;
  readonly readBackgroundJobs?: AgentStreamEvent["readBackgroundJobs"];
  readonly readWorkEnds?: AgentStreamEvent["readWorkEnds"];
  readonly eventKind?: unknown;
  readonly delivered?: unknown;
}

interface HostPart {
  readonly type?: unknown;
  readonly text?: unknown;
  readonly thinking?: unknown;
  readonly id?: unknown;
  readonly name?: unknown;
  readonly arguments?: unknown;
}

interface ReadableMessage {
  readonly role: string;
  readonly timestamp: number;
  readonly toolCallId: string | undefined;
  readonly toolName: string | undefined;
  readonly isError: boolean;
  readonly model: string | undefined;
  readonly tag: string | undefined;
  readonly delivered: AgentStreamDeliveredMessage | undefined;
  readonly host: HostMessage;
}

interface RingEntry extends OrderedHistoryEntry {
  readonly committed: boolean;
  readonly seq: number;
  readonly streaming: boolean;
  readonly message: ReadableMessage;
  readonly dispatchMessageId: string | undefined;
  readonly written: boolean;
  readonly supersedes?: readonly string[];
}

interface WaitingCall {
  entry: RingEntry;
  readonly work: AgentStreamWorkCall;
  state: string;
}

export type AgentStreamFailureDescriber = (reply: unknown) => AgentStreamFailure | undefined;

export interface AgentStreamPublisherDeps {
  readonly publish: (subject: string, payload: string) => void;
  readonly now: () => number;
  readonly transcriptSources: () => TranscriptSources;
  readonly journalOrder?: boolean;
  readonly failed?: (error: unknown, work: "ordering" | "starts") => void;
  readonly describeTools?: AgentStreamToolDescriber;
  readonly describeFailure?: AgentStreamFailureDescriber;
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
  readonly messages: readonly unknown[];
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

function retainedText(text: string, max: number): string {
  return text.length <= max ? text : Buffer.from(cutText(text, max), "utf16le").toString("utf16le");
}

function detachedEvent(host: HostMessage): HostMessage {
  const { content } = host;
  let room = AGENT_STREAM_LIMITS.historyBytes;
  let kept: unknown = typeof content === "string" ? retainedText(content, room) : undefined;
  if (Array.isArray(content)) {
    const parts: HostPart[] = [];
    for (const raw of content) {
      if (typeof raw !== "object" || raw === null) continue;
      const part = raw as HostPart;
      const text = part.type === "text" && typeof part.text === "string" ? part.text : undefined;
      if (text === "") continue;
      room -= TEXT_PART_BYTES + 1;
      if (room <= 0) break;
      if (text === undefined) {
        parts.push({ type: part.type === "image" ? "image" : "unknown" });
      } else {
        parts.push({ type: "text", text: retainedText(text, room) });
        room -= text.length;
        if (room <= 0) break;
      }
    }
    kept = parts;
  }
  const detachedHost = {
    role: host.role,
    id: host.id,
    origin: host.origin,
    timestamp: host.timestamp,
    readBackgroundJobs: host.readBackgroundJobs,
    readWorkEnds: host.readWorkEnds,
    content: kept,
    ...(host.eventKind !== undefined && { eventKind: host.eventKind }),
  };
  describeImages(detachedHost, content);
  return detachedHost;
}

function detached(raw: unknown): unknown {
  if (typeof raw !== "object" || raw === null) return raw;
  const { details, tag } = storedFacts(raw);
  const copy: Record<string, unknown> = {};
  for (const field of Object.keys(raw)) {
    if (field === "tag" && tag !== undefined) {
      copy[field] = tag;
      continue;
    }
    if (field === "details" && details !== undefined) {
      copy[field] = { ...details };
      continue;
    }
    const value: unknown = Reflect.get(raw, field);
    try {
      copy[field] = structuredClone(value);
      continue;
    } catch {}
    try {
      const json = JSON.stringify(value);
      if (json !== undefined) {
        copy[field] = JSON.parse(json);
        continue;
      }
    } catch {}
    copy[field] = String(value);
  }
  return copy;
}

function boundedStrings(_key: string, value: unknown): unknown {
  return typeof value === "string"
    ? capAgentStreamText(value, AGENT_STREAM_LIMITS.toolChars)
    : value;
}

function renderArguments(value: unknown): string {
  if (value === undefined || value === null) return "";
  try {
    return JSON.stringify(value, boundedStrings, 2) ?? "";
  } catch {
    return "[unserialisable arguments]";
  }
}

function conversationParts(
  content: unknown,
  tools?: AgentStreamToolFrames,
  unanswered?: (toolCallId: string) => boolean
): AgentStreamPart[] {
  const { partChars, toolChars } = AGENT_STREAM_LIMITS;
  if (typeof content === "string") {
    return content === "" ? [] : [{ text: capAgentStreamText(content, partChars), type: "text" }];
  }
  if (!Array.isArray(content)) return [];
  const parts: AgentStreamPart[] = [];
  for (const raw of content) {
    if (typeof raw !== "object" || raw === null) continue;
    const part = raw as HostPart;
    if (part.type === "text" && typeof part.text === "string") {
      parts.push({ text: capAgentStreamText(part.text, partChars), type: "text" });
    } else if (part.type === "thinking" && typeof part.thinking === "string") {
      parts.push({ text: capAgentStreamText(part.thinking, partChars), type: "reasoning" });
    } else if (part.type === "toolCall" && typeof part.id === "string") {
      const title = toolCallTitle(part.arguments);
      const name = typeof part.name === "string" ? part.name : "tool";
      parts.push({
        argsText: capAgentStreamText(renderArguments(part.arguments), toolChars),
        toolCallId: part.id,
        toolName: name,
        type: "tool-call",
        ...(title === undefined ? {} : { title }),
        ...describedCall(
          tools,
          part,
          { arguments: part.arguments, id: part.id, name },
          unanswered?.(part.id) === true
        ),
      });
    } else if (typeof part.type === "string") {
      parts.push({ text: blockPlaceholder(part.type), type: "text" });
    }
  }
  return parts;
}

function fenced(text: string): string {
  let longest = 2;
  for (const run of text.matchAll(/`+/g)) longest = Math.max(longest, run[0].length);
  const fence = "`".repeat(longest + 1);
  return `${fence}\n${text}\n${fence}`;
}

export interface AgentStreamCard {
  readonly from: string | undefined;
  readonly words: string | undefined;
  readonly message: AgentStreamDeliveredMessage | undefined;
}

export function agentStreamCard(text: string): AgentStreamCard | undefined {
  const card = readInboundCard(text);
  if (card === undefined) return undefined;
  const said = card.words?.text;
  const notes = [
    ...(card.note === undefined ? [] : [`note: ${card.note}`]),
    ...(card.bodyNote === undefined ? [] : [`body_note: ${card.bodyNote}`]),
  ];
  const author = card.dispatchActor === undefined ? undefined : actorName(card.dispatchActor);
  return {
    from: card.from || undefined,
    message:
      card.dispatch && said !== undefined && author !== undefined
        ? {
            body: said,
            notes,
            sender: card.dispatchOwner === undefined ? author : `${author} · ${card.dispatchOwner}`,
          }
        : undefined,
    words: card.dispatch || said === undefined ? undefined : [said, ...notes].join("\n\n"),
  };
}

function splitCardBlocks(content: unknown): {
  readonly first: string | undefined;
  readonly rest: string[];
} {
  if (typeof content === "string") return { first: content, rest: [] };
  let first: string | undefined;
  const rest: string[] = [];
  if (!Array.isArray(content)) return { first, rest };
  for (const raw of content) {
    if (typeof raw !== "object" || raw === null) continue;
    const part = raw as HostPart;
    if (part.type === "text" && typeof part.text === "string") {
      if (first === undefined) first = part.text;
      else rest.push(part.text);
    } else if (typeof part.type === "string") {
      rest.push(blockPlaceholder(part.type));
    }
  }
  return { first, rest };
}

function* contentTexts(content: unknown): Generator<string> {
  if (typeof content === "string") {
    if (content !== "") yield content;
  } else if (Array.isArray(content)) {
    for (const raw of content) {
      if (typeof raw !== "object" || raw === null) continue;
      const part = raw as HostPart;
      const text =
        part.type === "text" && typeof part.text === "string"
          ? part.text
          : blockPlaceholder(part.type === "image" ? "image" : "unknown");
      if (text !== "") yield text;
    }
  }
}

function* eventTexts(heading: string, readContent: () => unknown): Iterable<string> {
  yield heading;
  yield* contentTexts(readContent());
}

const TEXT_PART_BYTES = jsonBytes({ text: "", type: "text" });
const TRUNCATION_BYTES = jsonBytes(AGENT_STREAM_TRUNCATION_SUFFIX) - 2;

function listingBytes(listed: ListedImages): number {
  return listed.images === undefined && listed.imagesOmitted === undefined
    ? 0
    : jsonBytes(listed) - 1;
}

type EventTextPart = Extract<AgentStreamPart, { type: "text" }>;

function jsonCharacterBytes(code: number): number {
  if (code > 0xffff) return 4;
  if (code >= 0xd800 && code <= 0xdfff) return 6;
  if (code >= 0x800) return 3;
  if (code >= 0x80) return 2;
  if (code === 0x22 || code === 0x5c) return 2;
  if (code >= 0x20) return 1;
  return code === 8 || code === 9 || code === 10 || code === 12 || code === 13 ? 2 : 6;
}

function jsonTextPrefix(text: string, room: number): { end: number; bytes: number } {
  let end = 0;
  let bytes = 0;
  while (end < text.length) {
    const code = text.codePointAt(end) ?? 0;
    const cost = jsonCharacterBytes(code);
    if (bytes + cost > room) break;
    bytes += cost;
    end += code > 0xffff ? 2 : 1;
  }
  return { end, bytes };
}

function fillEventParts(
  parts: EventTextPart[],
  texts: Iterable<string>,
  room: number,
  clip = true
): boolean {
  for (const text of texts) {
    const overhead = TEXT_PART_BYTES + (parts.length === 0 ? 0 : 1);
    const { end, bytes } = jsonTextPrefix(text, room - overhead);
    if (room >= overhead && end === text.length) {
      parts.push({ text, type: "text" });
      room -= overhead + bytes;
      continue;
    }
    if (!clip) return false;
    let clipped = text;
    let available = room - overhead - TRUNCATION_BYTES;
    while (available < 0) {
      const previous = parts.pop();
      if (previous === undefined) return false;
      room += jsonBytes(previous) + (parts.length === 0 ? 0 : 1);
      clipped = previous.text;
      available = room - TEXT_PART_BYTES - (parts.length === 0 ? 0 : 1) - TRUNCATION_BYTES;
    }
    const prefix = jsonTextPrefix(clipped, available);
    parts.push({
      text: clipped.slice(0, prefix.end) + AGENT_STREAM_TRUNCATION_SUFFIX,
      type: "text",
    });
    return true;
  }
  return true;
}

const BACKGROUND_JOBS_BYTES = jsonBytes({ backgroundJobs: [] }) - 1;
const BACKGROUND_JOBS_TRUNCATED_BYTES = jsonBytes({ backgroundJobsTruncated: true }) - 1;

function fitBackgroundJobs(
  jobs: readonly AgentStreamBackgroundJob[],
  budget: number
): {
  readonly backgroundJobs: readonly AgentStreamBackgroundJob[];
  readonly backgroundJobsTruncated?: true;
} {
  const kept: AgentStreamBackgroundJob[] = [];
  let room = budget - BACKGROUND_JOBS_BYTES;
  for (const job of jobs) {
    const cost = jsonBytes(job) + (kept.length === 0 ? 0 : 1);
    if (cost > room) {
      while (room < BACKGROUND_JOBS_TRUNCATED_BYTES) {
        const last = kept.pop();
        if (last === undefined) break;
        room += jsonBytes(last) + (kept.length === 0 ? 0 : 1);
      }
      return { backgroundJobs: kept, backgroundJobsTruncated: true };
    }
    kept.push(job);
    room -= cost;
  }
  return { backgroundJobs: kept };
}

function describedFailure(
  describe: AgentStreamFailureDescriber | undefined,
  reply: unknown
): AgentStreamFailure | undefined {
  if (describe === undefined) return undefined;
  try {
    return readAgentStreamFailure(describe(reply));
  } catch {
    return undefined;
  }
}

function fitsHistory(frame: AgentStreamFrame): boolean {
  return jsonBytes(frame) + JSON_ARRAY_BYTES <= AGENT_STREAM_LIMITS.historyBytes;
}

interface CallEnds {
  readonly through: number;
  readonly answered: (toolCallId: string) => boolean;
}

interface FramePresentation {
  readonly byteLimit?: number;
  readonly tools?: AgentStreamToolFrames | undefined;
  readonly describeFailure?: AgentStreamFailureDescriber | undefined;
  readonly remainingBytes?: number | undefined;
  readonly hasHistory?: boolean;
  readonly after?: number;
  readonly publishedAt?: number | undefined;
  readonly page?: "replay" | "earlier" | undefined;
  readonly images?: MintImageCursor | undefined;
  readonly ended?: CallEnds | undefined;
}

function toolOutcome(message: ReadableMessage, toolCallId: string): AgentStreamToolOutcome {
  return {
    content: message.host.content,
    details: message.host.details,
    isError: message.isError,
    timestamp: message.host.timestamp,
    toolCallId,
    toolName: message.toolName ?? "tool",
  };
}

function frameFor(
  entry: RingEntry,
  cleared?: ConversationCleared,
  {
    byteLimit,
    tools,
    describeFailure,
    remainingBytes,
    hasHistory = false,
    after = 0,
    publishedAt,
    page,
    images,
    ended,
  }: FramePresentation = {}
): Extract<AgentStreamFrame, { kind: "message" | "tool-result" }> | null | undefined {
  const conversationSeq = entry.seq === AGENT_STREAM_TRANSCRIPT_SEQ ? undefined : cleared?.seq;
  const superseding = entry.supersedes === undefined ? {} : { supersedes: entry.supersedes };
  const { dispatchMessageId, message } = entry;
  if (message.role === "toolResult" && message.toolCallId !== undefined) {
    const content = message.host.content;
    const { toolCallId } = message;
    const children = resultChildren(tools, toolCallId);
    return {
      kind: "tool-result",
      result: {
        at: entry.at,
        ...describedResult(tools, message.host, () => toolOutcome(message, toolCallId)),
        ...(children !== undefined && { view: children }),
        isError: message.isError,
        output: capAgentStreamText(contentText(content), AGENT_STREAM_LIMITS.toolChars),
        toolCallId: message.toolCallId,
        toolName: message.toolName ?? "tool",
        ...listRowImages(message.host, content, historyTie(entry), images),
      },
      seq: entry.seq,
      ...(conversationSeq !== undefined && { conversationSeq }),
      v: AGENT_STREAM_PROTOCOL,
    };
  }
  let bodyRead: { value: unknown } | undefined;
  const eventContent = (): unknown => {
    bodyRead ??= { value: message.host.content };
    return bodyRead.value;
  };
  const blocks = message.role === "custom" ? splitCardBlocks(eventContent()) : undefined;
  const card = blocks?.first === undefined ? undefined : agentStreamCard(blocks.first);
  const cardMessageId =
    card?.message === undefined
      ? undefined
      : stringField(message.host.details, "dispatchMessageId");
  const delivered =
    message.delivered !== undefined
      ? { dispatchMessageId, message: message.delivered }
      : card?.message !== undefined && cardMessageId !== undefined
        ? {
            dispatchMessageId: cardMessageId,
            message: { ...card.message, notes: [...card.message.notes, ...(blocks?.rest ?? [])] },
          }
        : undefined;
  if (message.role === "custom" || message.role === "event" || delivered !== undefined) {
    if (entry.key.length > AGENT_STREAM_LIMITS.historyBytes) return undefined;
    const parts: EventTextPart[] = [];
    const eventKind =
      message.role === "event" ? readAgentStreamEventKind(message.host.eventKind) : undefined;
    const frame = {
      kind: "message",
      message: {
        at: entry.at,
        id: entry.key.slice(2),
        ...(delivered?.dispatchMessageId === undefined
          ? {}
          : { dispatchMessageId: delivered.dispatchMessageId }),
        ...(hasHistory && { historyTie: historyTie(entry) }),
        parts,
        role: "user",
        ...(delivered === undefined ? {} : { sender: delivered.message.sender }),
        ...(eventKind === undefined ? {} : { eventKind }),
        streaming: false,
      },
      seq: entry.seq,
      ...(conversationSeq !== undefined && { conversationSeq }),
      ...superseding,
      v: AGENT_STREAM_PROTOCOL,
    } as const satisfies AgentStreamFrame;
    const readJobs =
      message.role === "event" && entry.seq > after ? message.host.readBackgroundJobs : undefined;
    const historyLimit = AGENT_STREAM_LIMITS.historyBytes - JSON_ARRAY_BYTES;
    const budget =
      byteLimit ??
      historyLimit -
        (cleared === undefined || (page === "earlier" && readJobs !== undefined)
          ? 0
          : jsonBytes(cleared) + 1);
    const frameBytes = jsonBytes(frame);
    let room = budget - frameBytes;
    const preserveWhole =
      readJobs !== undefined &&
      (publishedAt !== undefined || (page === "replay" && budget < historyLimit));
    if (room < 0 && !preserveWhole) return undefined;
    const whole = listEventImages(message.host, eventContent(), historyTie(entry), images);
    const wholeBytes = listingBytes(whole);
    const listed = room - wholeBytes < 0 ? countedImages(whole) : whole;
    const listedBytes = listed === whole ? wholeBytes : listingBytes(listed);
    const shown = listed.images !== undefined || listed.imagesOmitted !== undefined;
    room -= listedBytes;
    const shownFrame = shown ? { ...frame, message: { ...frame.message, ...listed } } : frame;
    let texts: Iterable<string>;
    if (message.role === "event") {
      const heading = `${message.host.origin}${AGENT_STREAM_SOURCE_HEADING_SUFFIX}`;
      if (readJobs === undefined) {
        texts = eventTexts(heading, eventContent);
      } else {
        const content = eventContent();
        const readContent = () => content;
        if (
          remainingBytes !== undefined &&
          !fillEventParts(
            parts,
            eventTexts(heading, readContent),
            remainingBytes - frameBytes - listedBytes,
            false
          )
        ) {
          return null;
        }
        parts.length = 0;
        const sourceBytes = jsonBytes({ text: heading, type: "text" });
        const body = contentTexts(content);
        const firstText = body.next();
        let noticeBytes = 0;
        if (!firstText.done) {
          const textBytes =
            firstText.value.length < TRUNCATION_BYTES && body.next().done
              ? Math.min(jsonBytes(firstText.value) - 2, TRUNCATION_BYTES)
              : TRUNCATION_BYTES;
          noticeBytes = TEXT_PART_BYTES + 1 + textBytes;
        }
        const stampBytes = publishedAt === undefined ? 0 : jsonBytes({ publishedAt }) - 1;
        const readJobsAndEnds = () => {
          const work = tools?.work;
          if (work !== undefined) {
            for (const end of message.host.readWorkEnds?.() ?? []) noteWorkEnd(work, end);
          }
          return readJobs();
        };
        const jobs = preserveWhole ? readJobsAndEnds() : undefined;
        if (jobs !== undefined) {
          const standaloneRoom = historyLimit - frameBytes - listedBytes;
          const completeFacts = fitBackgroundJobs(jobs, standaloneRoom - sourceBytes - noticeBytes);
          if (
            !completeFacts.backgroundJobsTruncated &&
            fillEventParts(
              parts,
              eventTexts(heading, readContent),
              standaloneRoom - (jsonBytes(completeFacts) - 1),
              false
            )
          ) {
            return { ...shownFrame, message: { ...shownFrame.message, ...completeFacts } };
          }
          parts.length = 0;
          if (room < 0) return undefined;
        }
        const reserved = room - stampBytes - sourceBytes - noticeBytes;
        if (byteLimit !== undefined && reserved < BACKGROUND_JOBS_BYTES) return null;
        const facts = fitBackgroundJobs(jobs ?? readJobsAndEnds(), reserved);
        const factsBytes = jsonBytes(facts) - 1;
        if (byteLimit !== undefined && factsBytes > reserved) return null;
        if (
          !fillEventParts(parts, eventTexts(heading, readContent), room - stampBytes - factsBytes)
        ) {
          return undefined;
        }
        return { ...shownFrame, message: { ...shownFrame.message, ...facts } };
      }
    } else if (delivered !== undefined) {
      texts = formatAgentStreamDeliveredMessage(delivered.message);
    } else {
      const head = blocks?.first;
      texts = [
        ...(head === undefined
          ? []
          : [formatAgentStreamPiCardText(card?.from, card?.words ?? fenced(head))]),
        ...(blocks?.rest ?? []),
      ];
    }
    if (!fillEventParts(parts, texts, room)) return undefined;
    return shownFrame;
  }
  const content = message.host.content;
  const failure =
    message.role === "assistant" ? describedFailure(describeFailure, message.host) : undefined;
  return {
    kind: "message",
    message: {
      at: entry.at,
      id: entry.key.slice(2),
      ...(hasHistory && { historyTie: historyTie(entry) }),
      parts: conversationParts(
        content,
        tools,
        ended !== undefined && entry.at <= ended.through
          ? (toolCallId) => !ended.answered(toolCallId)
          : undefined
      ),
      role: message.role === "assistant" ? "assistant" : "user",
      streaming: entry.streaming,
      ...(dispatchMessageId === undefined ? {} : { dispatchMessageId }),
      ...(message.role === "assistant" && message.model !== undefined
        ? { model: message.model }
        : {}),
      ...listImages(content, historyTie(entry), images),
      ...(failure !== undefined && { failure }),
    },
    ...(conversationSeq !== undefined && { conversationSeq }),
    ...superseding,
    seq: entry.seq,
    v: AGENT_STREAM_PROTOCOL,
  };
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
  const { activity, agent, endedAt, startedAt, toolCallId, toolCount, transcriptCursor } = subagent;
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
    ...(toolCallId !== undefined && toolCallId !== "" && { toolCallId: workText(toolCallId) }),
  };
}

function toolChild(subagent: AgentStreamSubagent, seq: number): AgentStreamToolChild {
  const { agent, id, state, title, transcriptCursor } = workSubagent(subagent);
  return {
    id,
    seq,
    title,
    state,
    ...(agent !== undefined && { agent }),
    ...(transcriptCursor !== undefined && { transcriptCursor }),
  };
}

export function activeSubagentsFirst(
  subagents: readonly AgentStreamSubagent[]
): AgentStreamSubagent[] {
  const active = subagents.filter((subagent) => !agentStreamSubagentEnded(subagent));
  const ended = subagents
    .filter(agentStreamSubagentEnded)
    .sort((left, right) => (right.endedAt ?? 0) - (left.endedAt ?? 0));
  return [...active, ...ended];
}

function keptSubagents(subagents: readonly AgentStreamSubagent[]): AgentStreamSubagent[] {
  const kept = new Set(
    activeSubagentsFirst(subagents).slice(0, AGENT_STREAM_WORK_LIMITS.subagents)
  );
  return subagents.filter((subagent) => kept.has(subagent));
}

export class AgentStreamPublisher {
  readonly #deps: AgentStreamPublisherDeps;
  readonly #history = new Map<string, RingEntry>();
  #historySource: AttachedHistory | undefined;
  #historyEvicted = false;
  #order = new ConversationOrder();
  #pendingOrder: (() => Iterable<unknown> | undefined) | undefined;
  #ordering: Generator<undefined, boolean> | undefined;
  #armWhenOrdered = false;
  #observedThrough = 0;
  #pageIndex: PageIndex | undefined;
  #conversation: AgentStreamConversationFrame | undefined;
  readonly #settled = new Set<string>();
  readonly #publishedAt = new Map<string, number>();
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
  #endedThrough: number | undefined;
  readonly #children = new Map<
    string,
    { readonly listed: Map<string, AgentStreamToolChild>; omitted: number }
  >();
  readonly #childrenDue = new Set<string>();
  readonly #tools: AgentStreamToolFrames;
  readonly #startsDue = new Map<string, string>();
  readonly #work: AgentStreamWork = { calls: new WeakMap(), ends: new Map() };
  readonly #waiting = new Map<string, WaitingCall>();

  constructor(deps: AgentStreamPublisherDeps) {
    this.#deps = deps;
    this.#seq = Math.trunc(deps.now()) * SEQ_PER_MS;
    this.#tools = {
      calls: new WeakMap(),
      children: this.#children,
      describer: deps.describeTools,
      ended: this.#toolEnds,
      results: new WeakMap(),
      started: this.#toolStarts,
      work: this.#work,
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
      readPage: async (boundary) => {
        const transcript = await source.read();
        if (transcript === undefined || this.#attachedHistory() !== history || !this.watched) {
          return undefined;
        }
        const page = await this.#transcriptPage(history, boundary, transcript);
        if (page === undefined || transcript.transcriptSources === undefined) return page;
        return { ...page, transcriptSources: transcript.transcriptSources() };
      },
      readImage: async (place) => {
        const transcript = await source.read();
        if (transcript === undefined || this.#attachedHistory() !== history || !this.watched) {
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
    this.#children.clear();
    this.#childrenDue.clear();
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
    this.#history.clear();
    this.#settled.clear();
    this.#publishedAt.clear();
    this.#order.reset();
    this.#pendingOrder = undefined;
    this.#ordering = undefined;
    this.#pageIndex = undefined;
    this.#endedThrough = undefined;
    this.#waiting.clear();
  }

  publishReplacement(subject: string): void {
    if (this.#cleared !== undefined) this.#publishHistory(subject, 0);
  }

  backfill(subject: string, rows: readonly PositionedAgentStreamEvent[]): void {
    if (rows.length === 0) return;
    const before = this.#seq;
    const held = new Map(this.#history);
    this.#history.clear();
    for (const { event, position } of rows) {
      if (this.#keep(event, false, undefined, undefined, position).entry !== undefined) continue;
      const key = readSlot(event, position.at)?.key;
      const unsent = key === undefined ? undefined : held.get(key);
      if (unsent !== undefined && !this.#publishedAt.has(unsent.key)) {
        held.set(unsent.key, { ...unsent, seq: ++this.#seq });
      }
    }
    for (const [key, entry] of held) this.#history.set(key, entry);
    this.#evict();
    this.#publishHistory(subject, before);
    this.#resend(subject);
  }

  #publishHistory(subject: string, after: number): void {
    if (!this.watched) return;
    const sent = new Set<number>();
    for (const frame of this.#replay("", this.#attachedHistory(subject), after).frames) {
      if (
        frame.seq > after &&
        (frame.kind === "conversation-cleared" ||
          frame.kind === "message" ||
          frame.kind === "tool-result")
      ) {
        this.#deps.publish(subject, JSON.stringify(frame));
        sent.add(frame.seq);
      }
    }
    const now = this.#deps.now();
    for (const entry of this.#history.values()) {
      if (sent.has(entry.seq)) this.#publishedAt.set(entry.key, now);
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

  noteSubagents(subagents: readonly AgentStreamSubagent[]): void {
    const extra = new Map<string, number>();
    for (const subagent of subagents) {
      const { toolCallId } = subagent;
      if (toolCallId === undefined || toolCallId === "") continue;
      const child = toolChild(subagent, this.#seq + 1);
      let children = this.#children.get(toolCallId);
      const known = children?.listed.get(child.id);
      if (
        known !== undefined &&
        JSON.stringify(known) === JSON.stringify({ ...child, seq: known.seq })
      ) {
        continue;
      }
      if (children === undefined) {
        children = { listed: new Map(), omitted: 0 };
        this.#children.set(toolCallId, children);
        if (this.#children.size > TOOL_STARTS_KEPT) {
          const oldest = this.#children.keys().next().value ?? toolCallId;
          this.#children.delete(oldest);
          this.#childrenDue.delete(oldest);
        }
      }
      if (known === undefined && children.listed.size >= AGENT_STREAM_TOOL_LIMITS.tasks) {
        extra.set(toolCallId, (extra.get(toolCallId) ?? 0) + 1);
        continue;
      }
      this.#seq += 1;
      children.listed.set(child.id, child);
      this.#childrenDue.add(toolCallId);
    }
    for (const [toolCallId, count] of extra) {
      const children = this.#children.get(toolCallId);
      if (children === undefined || count <= children.omitted) continue;
      children.omitted = count;
      this.#childrenDue.add(toolCallId);
    }
  }

  subagentsEnded(subject: string, subagents: readonly AgentStreamSubagent[]): void {
    this.workEnded(
      subject,
      subagents.flatMap(({ endedAt, id, state }) => {
        const status = readAgentStreamToolEnd(state);
        return status === undefined || endedAt === undefined
          ? []
          : [{ at: endedAt, endedAt, id, status }];
      })
    );
  }

  setSubagents(subject: string, subagents: readonly AgentStreamSubagent[], kept = false): void {
    this.noteSubagents(subagents);
    this.subagentsEnded(subject, subagents);
    const listed = keptSubagents(subagents).map(workSubagent);
    const omitted = subagents.length - listed.length;
    const json = JSON.stringify([listed, omitted]);
    if (json !== this.#subagentsJson) {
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
    const due = [...this.#childrenDue];
    this.#childrenDue.clear();
    for (const toolCallId of due) {
      const key = `t:${toolCallId}`;
      const previous = this.#history.get(key);
      if (previous === undefined || previous.streaming) continue;
      const entry = { ...previous, seq: ++this.#seq };
      this.#history.set(key, entry);
      this.#show(subject, entry);
    }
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
    const { entry, moved } = this.#keep(
      raw,
      streaming,
      dispatchMessageId,
      typeof source === "string" ? source : undefined,
      typeof source === "object" ? source : undefined,
      undefined,
      written
    );
    for (const draft of moved) this.#show(subject, draft);
    if (entry === undefined) return false;
    this.#noteEnd(entry.message);
    if (entry.message.role === "toolResult" || entry.message.host.readWorkEnds !== undefined) {
      this.#resend(subject);
    }
    this.#show(subject, entry, entry.streaming);
    return true;
  }

  #noteEnd(message: ReadableMessage): void {
    if (this.#deps.describeTools === undefined || message.role !== "toolResult") return;
    if (message.toolCallId === undefined || !this.#toolStarts.has(message.toolCallId)) return;
    this.#toolEnds.add(message.toolCallId);
    if (this.#toolEnds.size > TOOL_STARTS_KEPT) {
      this.#toolEnds.delete(this.#toolEnds.values().next().value ?? message.toolCallId);
    }
  }

  toolStarted(subject: string, toolCallId: string): void {
    if (this.#deps.describeTools === undefined || this.#toolStarts.has(toolCallId)) return;
    const previous = [...this.#history.values()].findLast(
      ({ message }) =>
        message.role === "assistant" && toolCallIds(message.host.content).includes(toolCallId)
    );
    if (previous === undefined) return;
    this.#toolStarts.set(toolCallId, this.#deps.now());
    if (this.#toolStarts.size > TOOL_STARTS_KEPT) {
      this.#toolStarts.delete(this.#toolStarts.keys().next().value ?? toolCallId);
    }
    if (previous.streaming) return;
    const armed = this.#startsDue.size > 0;
    this.#startsDue.set(previous.key, subject);
    if (armed) return;
    (this.#deps.schedule ?? setTimeout)(() => {
      try {
        this.#sendStarts();
      } catch (error) {
        this.#deps.failed?.(error, "starts");
      }
    }, AGENT_STREAM_LIMITS.snapshotIntervalMs);
  }

  #sendStarts(): void {
    const due = [...this.#startsDue];
    this.#startsDue.clear();
    for (const [key, subject] of due) {
      const previous = this.#history.get(key);
      if (previous === undefined || previous.streaming) continue;
      const entry = { ...previous, seq: ++this.#seq };
      this.#history.set(key, entry);
      this.#show(subject, entry);
    }
  }

  turnEnded(subject: string, through = this.#newestPlace()): void {
    const before = this.#endedThrough;
    if (through === undefined || (before !== undefined && through <= before)) return;
    this.#endedThrough = through;
    if (this.#deps.describeTools === undefined) return;
    for (const previous of [...this.#history.values()]) {
      if (
        previous.streaming ||
        previous.message.role !== "assistant" ||
        previous.at > through ||
        (before !== undefined && previous.at <= before) ||
        toolCallIds(previous.message.host.content).every((id) => this.#answered(id))
      ) {
        continue;
      }
      const entry = { ...previous, seq: ++this.#seq };
      this.#history.set(previous.key, entry);
      this.#show(subject, entry);
    }
  }

  workEnded(subject: string, ends: Iterable<AgentStreamWorkEnd>): void {
    for (const end of ends) noteWorkEnd(this.#work, end);
    this.#resend(subject);
  }

  hostJobs(
    subject: string,
    read: () => readonly AgentStreamHostJob[],
    restore = false,
    at = this.#deps.now()
  ): void {
    const waited = new Set(
      [...this.#waiting.values()].flatMap(({ work }) => waitedWork(this.#work, work))
    );
    if (!restore && waited.size === 0) return;
    const jobs = read();
    if (restore) {
      this.#work.listed = { at, jobs };
    }
    this.workEnded(
      subject,
      jobs.flatMap(({ endedAt = at, id, startedAt, status }) =>
        status === "in_progress" || !(restore || waited.has(id))
          ? []
          : [{ at, endedAt, id, startedAt, status }]
      )
    );
  }

  endWork(subject: string): void {
    const at = this.#deps.now();
    this.workEnded(
      subject,
      [...this.#waiting.values()].flatMap(({ work }) =>
        waitedWork(this.#work, work).map((id) => ({
          at,
          endedAt: at,
          id,
          inferred: true as const,
          status: "incomplete" as const,
        }))
      )
    );
  }

  #noteFacts(entry: RingEntry): void {
    const { message } = entry;
    for (const end of message.host.readWorkEnds?.() ?? []) noteWorkEnd(this.#work, end);
    const { toolCallId } = message;
    const work =
      message.role === "toolResult" && toolCallId !== undefined
        ? noteWork(this.#tools, message.host, () => toolOutcome(message, toolCallId))
        : undefined;
    if (work === undefined) return;
    this.#waiting.delete(entry.key);
    this.#waiting.set(entry.key, { entry, state: workState(this.#work, work), work });
    if (this.#waiting.size <= WAITING_RESULTS_KEPT) return;
    const ended = [...this.#waiting].find(([, call]) => !call.state.startsWith("in_progress"));
    this.#waiting.delete(ended?.[0] ?? this.#waiting.keys().next().value ?? entry.key);
  }

  #resend(subject?: string): void {
    for (const [key, call] of this.#waiting) {
      const state = workState(this.#work, call.work);
      if (state === call.state) continue;
      call.state = state;
      if (subject === undefined) continue;
      call.entry = { ...(this.#history.get(key) ?? call.entry), seq: ++this.#seq };
      if (this.#history.has(key)) this.#history.set(key, call.entry);
      this.#show(subject, call.entry);
    }
  }

  #newestPlace(): number | undefined {
    let newest: number | undefined;
    for (const { at } of this.#history.values()) {
      if (newest === undefined || at > newest) newest = at;
    }
    return newest;
  }

  #answered(toolCallId: string, rows?: TranscriptRows): boolean {
    const key = `t:${toolCallId}`;
    return this.#history.has(key) || rows?.has(key) === true;
  }

  #callEnds(rows?: TranscriptRows): CallEnds | undefined {
    const through = this.#endedThrough;
    return through === undefined
      ? undefined
      : { answered: (toolCallId) => this.#answered(toolCallId, rows), through };
  }

  reposition(subject: string, key: string, position: AgentStreamPosition): void {
    const previous = this.#history.get(key);
    if (previous === undefined || previous.at === position.at) return;
    if (this.#kindOf(previous.written, previous.committed) === "counted") {
      this.#order.count({ at: position.at, key });
    }
    const entry = { ...previous, at: position.at, seq: ++this.#seq };
    this.#history.set(key, entry);
    this.#show(subject, entry);
  }

  supersede(subject: string, key: string, superseded: string): void {
    const previous = this.#history.get(key);
    if (previous === undefined || key === superseded || !this.#history.has(superseded)) return;
    this.#forget(superseded);
    const entry: RingEntry = {
      ...previous,
      seq: ++this.#seq,
      supersedes: [...(previous.supersedes ?? []), superseded.slice(2)],
    };
    this.#history.set(key, entry);
    this.#show(subject, entry);
  }

  #forget(key: string): void {
    const held = this.#history.get(key);
    if (held !== undefined) this.#pageIndex?.rows.move(key, held.at);
    this.#history.delete(key);
    this.#settled.delete(key);
    this.#publishedAt.delete(key);
  }

  #show(subject: string, entry: RingEntry, snapshot = false): void {
    if (!this.watched) {
      const history = this.#attachedHistory(subject);
      if (history !== undefined) history.unwatchedThrough = entry.seq;
      return;
    }
    this.#observedThrough = entry.seq;
    const now = this.#deps.now();
    const published = this.#publishedAt.get(entry.key);
    if (
      snapshot &&
      published !== undefined &&
      now - published < AGENT_STREAM_LIMITS.snapshotIntervalMs
    ) {
      return;
    }
    if (this.#history.has(entry.key)) this.#publishedAt.set(entry.key, now);
    const publishedAt =
      entry.message.role === "event" && entry.message.host.readBackgroundJobs !== undefined
        ? this.#deps.now()
        : undefined;
    const history = this.#attachedHistory(subject);
    const shown = frameFor(entry, this.#cleared, {
      describeFailure: this.#deps.describeFailure,
      ended: this.#callEnds(),
      hasHistory: history !== undefined,
      images: this.#images(history),
      tools: this.#tools,
      publishedAt,
    });
    if (shown === undefined || shown === null) return;
    const { failure, frame: described } = splitAgentStreamFailure(shown);
    const fitted =
      this.#tools.describer !== undefined && !fitsHistory(described)
        ? agentStreamFrameWithoutTools(described)
        : described;
    const stamp = { publishedAt: publishedAt ?? this.#deps.now() };
    const failed = failure === undefined ? undefined : agentStreamFrameWithFailure(fitted, failure);
    const frame = failed !== undefined && fitsHistory({ ...failed, ...stamp }) ? failed : fitted;
    const timed = JSON.stringify({ ...frame, ...stamp });
    const omitStamp =
      publishedAt !== undefined &&
      encoder.encode(timed).length + JSON_ARRAY_BYTES > AGENT_STREAM_LIMITS.historyBytes;
    this.#deps.publish(subject, omitStamp ? JSON.stringify(frame) : timed);
  }

  restore<M>(
    messages: Iterable<M>,
    dispatchMessageIdOf?: (message: M) => string | undefined,
    whole?: () => Iterable<M> | undefined
  ): boolean {
    const walk = transcriptWalk();
    const placed = this.#placed(messages, walk);
    const slots = new Map<string, TranscriptEntry<M>>();
    if (this.#attachedHistory() !== undefined) {
      const { evicted, latest } = selectRestoreTail(placed);
      for (const entry of latest) slots.set(entry.key, entry);
      this.#historyEvicted ||= evicted;
    } else {
      for (const entry of placed) {
        slots.set(entry.key, entry);
        if (slots.size <= AGENT_STREAM_LIMITS.historyMessages) continue;
        const oldest = slots.keys().next();
        if (oldest.done !== true) slots.delete(oldest.value);
        this.#historyEvicted = true;
      }
    }
    this.#order.adopt(walk.order);
    this.#restoreSlots(slots, dispatchMessageIdOf);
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
    const walk = transcriptWalk(priorTo);
    const { evicted, latest } = selectRestoreTail(
      this.#placed(transcript.messages, walk, transcript.positionOf)
    );
    const slots = new Map<string, { readonly at: number; readonly raw: Body }>();
    const collected = await transcript.withMessageBodies(async (materialize) => {
      for (const { at, key, raw } of latest) {
        if (!isCurrent() || this.#attachedHistory() !== history) return false;
        slots.set(key, { at, raw: await materialize(raw) });
      }
      return true;
    });
    if (collected !== true || !isCurrent() || this.#attachedHistory() !== history) return false;
    this.#historyEvicted ||= evicted;
    this.#order.adopt(walk.order);
    this.#restoreSlots(slots, transcript.dispatchMessageIdOf);
    return true;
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
    if (!ready) {
      this.#watchedUntil = 0;
      this.#armWhenOrdered = false;
      return false;
    }
    if (this.watched) {
      this.#observedThrough = this.#seq;
      this.#armWhenOrdered = false;
      return false;
    }
    this.#arm();
    const history = this.#attachedHistory();
    if (!announce || history === undefined) return false;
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
    for (const { at, committed, key, message, seq, written } of this.#history.values()) {
      if (inTranscript.has(key)) continue;
      const kind = this.#kindOf(written, committed);
      if (seq <= this.#observedThrough) {
        if (kind === "counted") order.count({ at: placed.get(key) ?? at, key });
        continue;
      }
      const place = order.place(kind, message.timestamp, key, {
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
        this.#history.set(key, { ...entry, at });
        continue;
      }
      const draft = { ...entry, at, seq: ++this.#seq };
      this.#history.set(key, draft);
      moved.push(draft);
    }
    for (const entry of [...this.#history.values()]) {
      if (pagesOnly === undefined || !inTranscript.has(entry.key)) continue;
      if (compareHistory(entry, pagesOnly) > 0) continue;
      this.#forget(entry.key);
      this.#historyEvicted = true;
    }
    this.#order = order;
    for (const draft of moved) this.#show(history.framesSubject, draft);
    return true;
  }

  *#placed<M>(
    messages: Iterable<M>,
    walk: TranscriptWalk,
    positionOf?: (message: M) => { readonly at: number } | undefined
  ): Generator<TranscriptEntry<M>> {
    for (const raw of messages) {
      const entry = this.#placeNext(walk, raw, positionOf);
      if (entry !== undefined) yield entry;
    }
  }

  #placeNext<M>(
    walk: TranscriptWalk,
    raw: M,
    positionOf: ((message: M) => { readonly at: number } | undefined) | undefined
  ): TranscriptEntry<M> | undefined {
    const { order, walked } = walk;
    const position = positionOf?.(raw);
    const slot = readSlot(raw, position?.at ?? order.next(undefined));
    if (slot === null) return undefined;
    const { key, message } = slot;
    if ((position?.at ?? message.timestamp) >= walk.priorTo) return undefined;
    if (key === walk.restartAt) order.reset();
    const first = walked.get(key);
    const at =
      this.#history.get(key)?.at ?? first ?? position?.at ?? order.next(message.timestamp, key);
    order.count({ at, key });
    if (first === undefined) walked.set(key, at);
    return { at, key, raw };
  }

  #restoreSlots<M>(
    slots: ReadonlyMap<string, { readonly at: number; readonly raw: M }>,
    dispatchMessageIdOf: ((message: M) => string | undefined) | undefined
  ): void {
    const held = new Map(this.#history);
    this.#history.clear();
    for (const [key, { at, raw }] of slots) {
      const previous = held.get(key);
      const message = readMessage(raw, at);
      if (message === null) continue;
      if (previous !== undefined) {
        if (!this.#deps.journalOrder) continue;
        held.delete(key);
        if (!previous.streaming) {
          this.#history.set(key, { ...previous, committed: true });
          continue;
        }
      }
      this.#keep(
        message.role === "event" ? raw : detached(raw),
        false,
        dispatchMessageIdOf?.(raw) ?? previous?.dispatchMessageId,
        this.#deps.journalOrder ? "journal" : undefined,
        undefined,
        at
      );
    }
    for (const [key, entry] of held) this.#history.set(key, entry);
    this.#evict();
    this.#resend();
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

  #keep(
    raw: unknown,
    streaming: boolean,
    dispatchMessageId: string | undefined,
    source?: "journal" | "update",
    position?: AgentStreamPosition,
    restoredAt?: number,
    written = true
  ): { readonly entry?: RingEntry; readonly moved: readonly RingEntry[] } {
    const committed = source === "journal";
    const kind = this.#kindOf(written, committed);
    const given = restoredAt ?? position?.at;
    const slot = given === undefined ? this.#slot(raw, kind) : readSlot(raw, given);
    if (slot === null) return { moved: [] };
    const { key, message } = slot;
    const stillStreaming = message.role === "assistant" && streaming;
    if ((stillStreaming || message.role === "event") && this.#settled.has(key)) {
      return { moved: [] };
    }
    const previous = this.#history.get(key);
    if (source === "update" && this.#cleared !== undefined && previous === undefined) {
      return { moved: [] };
    }
    const firstCommit = committed && previous?.committed !== true;
    if (
      previous?.committed &&
      !previous.streaming &&
      (dispatchMessageId === undefined || dispatchMessageId === previous.dispatchMessageId)
    ) {
      return { moved: [] };
    }
    const unplaced = given === undefined;
    let kept = message;
    if (firstCommit && previous !== undefined && !previous.streaming) kept = previous.message;
    else if (message.role === "event") kept = { ...message, host: detachedEvent(message.host) };
    else if (firstCommit && unplaced) kept = { ...message, host: detached(raw) as HostMessage };
    if (kept.role === "toolResult") kept = { ...kept, host: withoutMadePictures(kept.host) };
    else if (kept.role === "custom") kept = { ...kept, host: withoutCardPictures(kept.host) };
    let at: number;
    const moved: RingEntry[] = [];
    if (given !== undefined) {
      at = given;
      if (kind === "counted") this.#order.count({ at, key });
    } else if (previous !== undefined && !(firstCommit && this.#deps.journalOrder)) {
      at = previous.at;
    } else {
      const uncounted = this.#uncounted();
      at = slot.place ?? this.#order.place(kind, message.timestamp, key, uncounted);
      if (kind === "counted") {
        for (const { at: place, draft } of this.#order.take({ at, key }, uncounted.drafts)) {
          const entry = { ...draft, at: place, seq: ++this.#seq };
          this.#history.set(draft.key, entry);
          moved.push(entry);
        }
      }
    }
    if (firstCommit && previous !== undefined && unplaced) {
      this.#history.delete(key);
      if (
        at === previous.at &&
        !previous.streaming &&
        (dispatchMessageId === undefined || dispatchMessageId === previous.dispatchMessageId)
      ) {
        this.#history.set(key, { ...previous, committed: true });
        return { moved };
      }
    }
    this.#seq += 1;
    const entry: RingEntry = {
      at,
      committed: committed || previous?.committed === true,
      dispatchMessageId: dispatchMessageId ?? previous?.dispatchMessageId,
      key,
      message: kept,
      seq: this.#seq,
      streaming: stillStreaming,
      written,
      ...(previous?.supersedes !== undefined && { supersedes: previous.supersedes }),
    };
    this.#history.set(key, entry);
    if (!stillStreaming) this.#settled.add(key);
    this.#evict();
    this.#noteFacts(entry);
    return { entry, moved };
  }

  #evict(): void {
    while (this.#history.size > AGENT_STREAM_LIMITS.historyMessages) {
      let oldest = this.#history.values().next().value;
      if (oldest === undefined) break;
      if (this.#attachedHistory() !== undefined) {
        for (const entry of this.#history.values()) {
          if (compareHistory(entry, oldest) < 0) oldest = entry;
        }
      }
      this.#forget(oldest.key);
      this.#historyEvicted = true;
    }
  }

  replay(sessionID: string): AgentStreamReplay {
    const transcriptSources = this.#deps.transcriptSources();
    if (!this.watched) {
      return { frames: [], session_id: sessionID, transcriptSources, v: AGENT_STREAM_PROTOCOL };
    }
    const history = this.#attachedHistory(agentStreamFramesSubject(sessionID));
    return { ...this.#replay(sessionID, history), seq: this.#seq, transcriptSources };
  }

  #replay(
    sessionID: string,
    history: AttachedHistory | undefined,
    after?: number
  ): AgentStreamReplay {
    const ordered = [...this.#history.values()].sort(
      history === undefined ? (left, right) => left.at - right.at : compareHistory
    );
    const ended = this.#callEnds();
    const tail: AgentStreamFrame[] = [];
    const clear = this.#cleared === undefined ? 0 : jsonBytes(this.#cleared) + 1;
    if (this.#turn !== undefined) tail.push(this.#turn);
    if (this.#settings !== undefined) tail.push(this.#settingsFrame(this.#settings));
    if (this.#context !== undefined) tail.push(this.#contextFrame(this.#context));
    if (this.#commands !== undefined) tail.push(this.#commandsFrame(this.#commands));
    let used =
      JSON_ARRAY_BYTES +
      clear +
      tail.reduce((bytes, frame, index) => bytes + jsonBytes(frame) + (index === 0 ? 0 : 1), 0);
    const replayFrameBytes = AGENT_STREAM_LIMITS.historyBytes - used - (tail.length > 0 ? 1 : 0);
    const frames: AgentStreamFrame[] = [];
    const described: { at: number; frame: AgentStreamFrame; grow: number }[] = [];
    const failed: { at: number; failure: AgentStreamFailure }[] = [];
    let cut = false;
    let first: RingEntry | undefined;
    for (let index = ordered.length - 1; index >= 0; index -= 1) {
      const entry = ordered[index];
      if (entry === undefined) continue;
      const separator = frames.length > 0 || tail.length > 0 ? 1 : 0;
      const shown = frameFor(entry, this.#cleared, {
        after: after ?? 0,
        byteLimit: replayFrameBytes,
        describeFailure: this.#deps.describeFailure,
        ended,
        hasHistory: history !== undefined,
        images: this.#images(history),
        tools: this.#tools,
        page: history !== undefined && after === undefined ? "replay" : undefined,
        remainingBytes:
          first === undefined ? undefined : AGENT_STREAM_LIMITS.historyBytes - used - separator,
      });
      if (shown === undefined) continue;
      if (shown === null) {
        cut = true;
        break;
      }
      const { failure, frame } = splitAgentStreamFailure(shown);
      const plain = agentStreamFrameWithoutTools(frame);
      const cost = jsonBytes(plain) + separator;
      if (used + cost > AGENT_STREAM_LIMITS.historyBytes) {
        cut = true;
        break;
      }
      used += cost;
      first = entry;
      if (plain !== frame) {
        described.push({ at: frames.length, frame, grow: jsonBytes(frame) + separator - cost });
      }
      if (failure !== undefined) failed.push({ at: frames.length, failure });
      frames.push(plain);
    }
    for (const { at, frame, grow } of described) {
      if (used + grow > AGENT_STREAM_LIMITS.historyBytes) continue;
      used += grow;
      frames[at] = frame;
    }
    for (const { at, failure } of failed) {
      const held = frames[at];
      if (held === undefined) continue;
      const withFailure = agentStreamFrameWithFailure(held, failure);
      const grow = jsonBytes(withFailure) - jsonBytes(held);
      if (used + grow > AGENT_STREAM_LIMITS.historyBytes) continue;
      used += grow;
      frames[at] = withFailure;
    }
    frames.reverse();
    if (this.#cleared !== undefined) frames.unshift(this.#cleared);
    frames.push(...tail);
    const earlier =
      history === undefined
        ? undefined
        : cut || this.#needsTranscript(history)
          ? historyCursor(history.secret, first)
          : null;
    const unwatchedThrough = history?.unwatchedThrough;
    return {
      frames,
      session_id: sessionID,
      v: AGENT_STREAM_PROTOCOL,
      ...(this.#conversation === undefined ? {} : { conversation: this.#conversation }),
      ...(earlier === undefined ? {} : { earlier }),
      ...(unwatchedThrough === undefined ? {} : { unwatchedThrough }),
    };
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
      frameFor(entry, this.#cleared, {
        describeFailure: this.#deps.describeFailure,
        ended: this.#callEnds(),
        hasHistory: true,
        images: this.#images(history),
        page: "earlier",
        remainingBytes,
        tools: this.#tools,
      })
    );
  }

  async #indexed<M>(
    history: AttachedHistory,
    messages: readonly M[],
    positionOf: ((message: M) => { readonly at: number } | undefined) | undefined
  ): Promise<PageIndex | undefined> {
    let index = this.#pageIndex;
    if (
      index === undefined ||
      index.history !== history ||
      index.messages !== messages ||
      messages.length < index.read
    ) {
      index = {
        history,
        messages,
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
      const entry = raw === undefined ? undefined : this.#placeNext(index.walk, raw, positionOf);
      if (entry !== undefined) index.rows.add(entry.key, entry.at, position);
      index.read = position + 1;
      if (!slice.spent) continue;
      await slice.next();
      if (this.#attachedHistory() !== history || !this.watched) return undefined;
    }
    return index;
  }

  async #transcriptPage<M, Body>(
    history: AttachedHistory,
    boundary: HistoryBoundary,
    transcript: AgentStreamHistoryRead<M, Body>
  ): Promise<AgentStreamHistoryPage | undefined> {
    const messages = transcript.messages;
    const index = await this.#indexed(history, messages, transcript.positionOf);
    if (index === undefined) return undefined;
    const selection = selectHistoryPage(
      [...this.#history.values(), ...index.rows.page(boundary, this.#history)],
      boundary
    );
    if (selection === undefined) return undefined;
    return transcript.withMessageBodies((materialize) =>
      buildHistoryPage(history.sessionID, history.secret, selection, (entry, remainingBytes) => {
        const presentation = {
          describeFailure: this.#deps.describeFailure,
          ended: this.#callEnds(index.rows),
          hasHistory: true,
          images: this.#images(history),
          page: "earlier" as const,
          remainingBytes,
          tools: this.#tools,
        };
        if (!("position" in entry)) {
          return frameFor(entry, this.#cleared, presentation);
        }
        const raw = messages[entry.position];
        if (raw === undefined) return Promise.resolve(undefined);
        return materialize(raw).then((body) => {
          const message = readMessage(body, entry.at);
          if (message === null || this.#attachedHistory() !== history || !this.watched) {
            return undefined;
          }
          return frameFor(
            {
              ...entry,
              committed: true,
              dispatchMessageId: transcript.dispatchMessageIdOf?.(body),
              message,
              seq: AGENT_STREAM_TRANSCRIPT_SEQ,
              streaming: false,
              written: true,
            },
            this.#cleared,
            presentation
          );
        });
      })
    );
  }

  #images(history: AttachedHistory | undefined): MintImageCursor | undefined {
    if (history === undefined) return undefined;
    return (tie, part, digest) =>
      `${history.cursorPrefix}${imageCursor(history.secret, { digest, offset: 0, part, tie })}`;
  }

  #heldByTie(tie: string): RingEntry | undefined {
    for (const entry of this.#history.values()) {
      if (historyTie(entry) === tie) return entry;
    }
    return undefined;
  }

  async #imagePiece(
    history: AttachedHistory,
    before: string
  ): Promise<AgentStreamHistoryPage | undefined> {
    const place = readImageCursor(history.secret, before);
    if (place === undefined) return undefined;
    const held = this.#heldByTie(place.tie);
    const inRing = held === undefined ? undefined : heldImageData(held.message.host, place);
    const read: ImageRead | undefined =
      inRing === undefined ? await history.readImage(place) : { data: inRing };
    if (read?.data === undefined || this.#attachedHistory() !== history || !this.watched) {
      return undefined;
    }
    const piece = imagePiece(
      history.sessionID,
      read.data,
      place,
      (offset) =>
        `${history.cursorPrefix}${imageCursor(history.secret, { ...place, offset } satisfies ImagePlace)}`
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
    transcript: AgentStreamHistoryRead<M, Body>
  ): Promise<string | undefined> {
    const index = await this.#indexed(history, transcript.messages, transcript.positionOf);
    if (index === undefined) return undefined;
    const slice = new LoopSlice();
    while (index.rows.tieNext()) {
      if (!slice.spent) continue;
      await slice.next();
      if (this.#attachedHistory() !== history || !this.watched) return undefined;
    }
    const position = index.rows.positionOfTie(place.tie);
    const raw = position === undefined ? undefined : transcript.messages[position];
    if (raw === undefined) return undefined;
    return transcript.withMessageBodies(async (materialize) => {
      const body: unknown = await materialize(raw);
      return typeof body === "object" && body !== null && "content" in body
        ? imageData(rowImages(body, body.content), place)
        : undefined;
    });
  }
}
