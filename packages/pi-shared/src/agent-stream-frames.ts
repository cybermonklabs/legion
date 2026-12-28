import {
  AGENT_STREAM_EVENT_ID_PREFIX,
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_PROTOCOL,
  AGENT_STREAM_SOURCE_HEADING_SUFFIX,
  AGENT_STREAM_TRANSCRIPT_SEQ,
  AGENT_STREAM_TRUNCATION_SUFFIX,
  type AgentStreamDeliveredMessage,
  type AgentStreamFrame,
  type AgentStreamPart,
  type AgentStreamToolApproval,
  agentStreamPiCardId,
  blockPlaceholder,
  capAgentStreamText,
  formatAgentStreamDeliveredMessage,
  formatAgentStreamPiCardText,
  readAgentStreamEventKind,
  readAgentStreamSubagentIds,
} from "@legion/contracts";
import { actorName } from "@legion/contracts/actor-label";
import type { AgentStreamBackgroundJob } from "@legion/contracts/agent-stream";
import { readInboundCard } from "@legion/envoy-client/inbound-card";
import type {
  AgentStreamHostCall,
  AgentStreamToolCallFields,
  FrameDescriber,
} from "./agent-stream-describer";
import {
  historyTie,
  JSON_ARRAY_BYTES,
  jsonBytes,
  type OrderedHistoryEntry,
} from "./agent-stream-history";
import { settledCallStatus } from "./call-status";
import { contentText } from "./card-content";
import { storedFacts, storedTag, stringField } from "./read-once";

export interface HostMessage {
  readonly role?: unknown;
  readonly content?: unknown;
  readonly timestamp?: unknown;
  readonly toolCallId?: unknown;
  readonly toolResultIndex?: unknown;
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
  readonly readBackgroundJobs?: () => readonly AgentStreamBackgroundJob[];
  readonly delivered?: unknown;
  readonly eventKind?: unknown;
  readonly subagentIds?: unknown;
  readonly stopReason?: unknown;
  readonly errorMessage?: unknown;
  readonly errorDisplayMessage?: unknown;
  readonly errorId?: unknown;
  readonly retryRecovery?: unknown;
}

interface HostPart {
  readonly type?: unknown;
  readonly text?: unknown;
  readonly thinking?: unknown;
  readonly id?: unknown;
  readonly name?: unknown;
  readonly arguments?: unknown;
}

export interface ReadableMessage {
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

export interface RingEntry extends OrderedHistoryEntry {
  readonly committed: boolean;
  readonly seq: number;
  readonly streaming: boolean;
  readonly message: ReadableMessage;
  readonly dispatchMessageId: string | undefined;
  readonly written: boolean;
  readonly turnId?: string;
  readonly supersedes?: readonly string[];
}

const ENVOY_CARD = "envoy-message";

export interface DispatchMessageCardDetails {
  readonly dispatchMessageId: string;
}

export type ConversationCleared = Extract<AgentStreamFrame, { kind: "conversation-cleared" }>;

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

export function readMessage(raw: unknown, untimed?: number): ReadableMessage | null {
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

export function keyFor(message: ReadableMessage): string | null {
  if (message.role === "toolResult") {
    // A model can reuse a call ID in a later turn. The native result's
    // timestamp is stable on redraw, even if journal ordering moves its slot.
    return message.toolCallId === undefined ? null : `t:${message.timestamp}:${message.toolCallId}`;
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

export interface Slot {
  readonly key: string;
  readonly message: ReadableMessage;
  readonly place?: number;
  readonly historyTie?: string;
}

export function readSlot(raw: unknown, place: number | undefined): Slot | null {
  const message = readMessage(raw, place);
  const key = message === null ? null : keyFor(message);
  if (message === null || key === null) return null;
  const index = message.host.toolResultIndex;
  if (message.role !== "toolResult" || typeof index !== "number" || !Number.isInteger(index) ||
      index < 0 || index > 0xffff_ffff) {
    return { key, message };
  }
  // Several results share one journal position. Retain native block order
  // across a cursor boundary, with the per-occurrence hash breaking ties.
  const tie = String(index).padStart(10, "0") + historyTie({ at: message.timestamp, key }).slice(10);
  return { key, message, historyTie: tie };
}

export function agentStreamKey(raw: unknown): string | null {
  return readSlot(raw, undefined)?.key ?? null;
}

const SILENT_ABORT_MARKER = "__omp.silent_abort__";
const USER_INTERRUPT_LABEL = "Interrupted by user";
const GENERIC_ABORT_SENTINEL = "Request was aborted";
const SILENT_ABORT_FLAG = 0x0200_0000;
const USER_INTERRUPT_FLAG = 0x0400_0000;
const ABORT_FLAG = 0x0800_0000;

function flagged(errorId: unknown, flag: number): boolean {
  return typeof errorId === "number" && (errorId & flag) !== 0;
}

type ReplyStop = Pick<
  HostMessage,
  "errorDisplayMessage" | "errorId" | "errorMessage" | "stopReason"
>;

const replyStops = new WeakMap<object, ReplyStop>();
const recordedStops = new WeakMap<object, Partial<ReplyStop>>();

function replyStop(value: object): ReplyStop {
  let stop = replyStops.get(value);
  if (stop === undefined) {
    const { errorDisplayMessage, errorId, errorMessage, stopReason } = value as HostMessage;
    stop = { errorDisplayMessage, errorId, errorMessage, stopReason };
    replyStops.set(value, stop);
  }
  return stop;
}

export function keepHeardStop(raw: unknown, heard: RingEntry): void {
  const { message } = heard;
  if (typeof raw !== "object" || raw === null || heard.streaming) return;
  if (message.role === "assistant" && message.host !== raw) {
    replyStops.set(raw, { ...replyStop(message.host), ...recordedStops.get(raw) });
  }
}

export function keepRecordedStop(reply: object, recorded: Partial<ReplyStop>): void {
  recordedStops.set(reply, recorded);
  replyStops.set(reply, { ...replyStop(reply), ...recorded });
}

function replyEnding(host: HostMessage, retryRecovery = host.retryRecovery): string | undefined {
  const { errorDisplayMessage, errorId, errorMessage, stopReason } = replyStop(host);
  const recovery =
    typeof retryRecovery === "object" && retryRecovery !== null
      ? (retryRecovery as { readonly status?: unknown; readonly note?: unknown })
      : undefined;
  if (recovery?.status === "superseded") return undefined;
  if (recovery?.status === "recovered") {
    const note = typeof recovery.note === "string" ? recovery.note.replace(/\s+/g, " ").trim() : "";
    return note === "" ? "retried" : note;
  }
  const quiet =
    flagged(errorId, SILENT_ABORT_FLAG) ||
    flagged(errorId, USER_INTERRUPT_FLAG) ||
    errorMessage === SILENT_ABORT_MARKER ||
    errorMessage === USER_INTERRUPT_LABEL;
  const said = typeof errorMessage === "string" && errorMessage !== "" ? errorMessage : undefined;
  if (stopReason === "aborted") {
    if (quiet) return undefined;
    return flagged(errorId, ABORT_FLAG) || said === undefined || said === GENERIC_ABORT_SENTINEL
      ? "Operation aborted"
      : said;
  }
  if (stopReason === "error") {
    const shown = typeof errorDisplayMessage === "string" ? errorDisplayMessage : said;
    return `Error: ${shown || "Error"}`;
  }
  return said === undefined || quiet ? undefined : `Error: ${said}`;
}

export interface FailedReplyEvent {
  readonly role: "event";
  readonly id: string;
  readonly origin: string;
  readonly timestamp: number;
  readonly content: string;
}

export function failedReplyEventId(raw: unknown): string | undefined {
  const message = readMessage(raw);
  const key = message?.role === "assistant" ? keyFor(message) : null;
  return key === null ? undefined : `omp:failed:${key.slice(2)}`;
}

export function failedReplyEvent(
  raw: unknown,
  retryRecovery?: unknown
): FailedReplyEvent | undefined {
  const message = readMessage(raw);
  if (message?.role !== "assistant") return undefined;
  const words = replyEnding(message.host, retryRecovery);
  const id = words === undefined ? undefined : failedReplyEventId(raw);
  return words === undefined || id === undefined
    ? undefined
    : { content: words, id, origin: "Oh My Pi", role: "event", timestamp: message.timestamp };
}

function retainedText(text: string, max: number): string {
  return text.length <= max ? text : Buffer.from(text.slice(0, max), "utf16le").toString("utf16le");
}

export function detachedEvent(host: HostMessage): HostMessage {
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
  const event = {
    role: host.role,
    id: host.id,
    origin: host.origin,
    timestamp: host.timestamp,
    content: kept,
    eventKind: host.eventKind,
  };
  const { readBackgroundJobs } = host;
  if (readBackgroundJobs === undefined) return { ...event, subagentIds: host.subagentIds };
  return {
    ...event,
    readBackgroundJobs,
    get subagentIds(): unknown {
      return host.subagentIds;
    },
  };
}

export function detached(raw: unknown): unknown {
  if (typeof raw !== "object" || raw === null) return raw;
  const { details, tag } = storedFacts(raw);
  const read: Record<string, unknown> = {
    ...((raw as HostMessage).role === "assistant" && replyStop(raw)),
    ...(tag !== undefined && { tag }),
    ...(details !== undefined && { details: { ...details } }),
  };
  const copy: Record<string, unknown> = {};
  for (const field of Object.keys(raw)) {
    if (Object.hasOwn(read, field)) {
      copy[field] = read[field];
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
  approvals: (callId: string) => readonly AgentStreamToolApproval[] | undefined,
  describe?: (call: AgentStreamHostCall) => AgentStreamToolCallFields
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
      const toolName = typeof part.name === "string" ? part.name : "tool";
      const requests = approvals(part.id);
      parts.push({
        argsText: capAgentStreamText(renderArguments(part.arguments), toolChars),
        toolCallId: part.id,
        toolName,
        type: "tool-call",
        ...describe?.({ arguments: part.arguments, id: part.id, name: toolName, part: raw }),
        ...(requests === undefined ? {} : { approvals: requests }),
      });
    } else if (typeof part.type === "string") {
      parts.push({ text: blockPlaceholder(part.type), type: "text" });
    }
  }
  return parts;
}

export function toolCallIds(content: unknown): string[] {
  if (!Array.isArray(content)) return [];
  return content.flatMap((raw) => {
    if (typeof raw !== "object" || raw === null) return [];
    const part = raw as HostPart;
    return part.type === "toolCall" && typeof part.id === "string" ? [part.id] : [];
  });
}

export interface CallSettling {
  readonly through: number | undefined;
  readonly answered: (toolCallId: string, callAt: number) => boolean;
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

export function bringsWords(previous: RingEntry | undefined, message: ReadableMessage): boolean {
  if (previous?.message.role !== "event" || message.role !== "event") return false;
  const [had] = contentTexts(previous.message.host.content);
  const [brings] = contentTexts(message.host.content);
  return had === undefined && brings !== undefined;
}

const TEXT_PART_BYTES = jsonBytes({ text: "", type: "text" });
const TRUNCATION_BYTES = jsonBytes(AGENT_STREAM_TRUNCATION_SUFFIX) - 2;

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

export interface FramePresentation {
  readonly byteLimit?: number;
  readonly remainingBytes?: number | undefined;
  readonly hasHistory?: boolean;
  readonly after?: number;
  readonly publishedAt?: number | undefined;
  readonly page?: "replay" | "earlier" | undefined;
}

export type FrameOf = (
  entry: RingEntry,
  cleared: ConversationCleared | undefined,
  settling: CallSettling,
  presentation?: FramePresentation
) => Extract<AgentStreamFrame, { kind: "message" | "tool-result" }> | null | undefined;

export function frameMaker(
  describe: FrameDescriber | undefined,
  approvals: (entry: RingEntry, callId: string) => readonly AgentStreamToolApproval[] | undefined = () => undefined
): FrameOf {
  return (
    entry,
    cleared,
    settling,
    { byteLimit, remainingBytes, hasHistory = false, after = 0, publishedAt, page } = {}
  ) => {
    const conversationSeq = entry.seq === AGENT_STREAM_TRANSCRIPT_SEQ ? undefined : cleared?.seq;
    const superseding = entry.supersedes === undefined ? {} : { supersedes: entry.supersedes };
    const { dispatchMessageId, message } = entry;
    if (message.role === "toolResult" && message.toolCallId !== undefined) {
      const requests = approvals(entry, message.toolCallId);
      const content = message.host.content;
      return {
        kind: "tool-result",
        result: {
          at: entry.at,
          isError: message.isError,
          output: capAgentStreamText(contentText(content), AGENT_STREAM_LIMITS.toolChars),
          toolCallId: message.toolCallId,
          toolName: message.toolName ?? "tool",
          ...describe?.result(message.host, content),
          ...(requests === undefined ? {} : { approvals: requests }),
        },
        seq: entry.seq,
        ...(conversationSeq !== undefined && { conversationSeq }),
        v: AGENT_STREAM_PROTOCOL,
      };
    }
    const blocks = message.role === "custom" ? splitCardBlocks(message.host.content) : undefined;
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
      const jobReader = message.role === "event" ? message.host.readBackgroundJobs : undefined;
      const readJobs = entry.seq > after ? jobReader : undefined;
      const subagentIds =
        message.role === "event" && jobReader === undefined
          ? readAgentStreamSubagentIds(message.host.subagentIds)
          : undefined;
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
          ...(subagentIds === undefined ? {} : { subagentIds }),
          streaming: false,
        },
        seq: entry.seq,
        ...(conversationSeq !== undefined && { conversationSeq }),
        ...superseding,
        v: AGENT_STREAM_PROTOCOL,
      } as const satisfies AgentStreamFrame;
      const historyLimit = AGENT_STREAM_LIMITS.historyBytes - JSON_ARRAY_BYTES;
      const budget =
        byteLimit ??
        historyLimit -
          (cleared === undefined || (page === "earlier" && readJobs !== undefined)
            ? 0
            : jsonBytes(cleared) + 1);
      const room = budget - jsonBytes(frame);
      if (message.role === "event" && readJobs !== undefined) {
        const heading = `${message.host.origin}${AGENT_STREAM_SOURCE_HEADING_SUFFIX}`;
        const content = message.host.content;
        const readContent = () => content;
        if (
          remainingBytes !== undefined &&
          !fillEventParts(
            parts,
            eventTexts(heading, readContent),
            remainingBytes - jsonBytes(frame),
            false
          )
        ) {
          return null;
        }
        parts.length = 0;
        const backgroundChildren = readAgentStreamSubagentIds(message.host.subagentIds);
        const notice =
          backgroundChildren === undefined
            ? frame
            : { ...frame, message: { ...frame.message, subagentIds: backgroundChildren } };
        const frameBytes = jsonBytes(notice);
        const noticeRoom = budget - frameBytes;
        const preserveWhole =
          publishedAt !== undefined || (page === "replay" && budget < historyLimit);
        if (noticeRoom < 0 && !preserveWhole) return undefined;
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
        const jobs = preserveWhole ? readJobs() : undefined;
        if (jobs !== undefined) {
          const standaloneRoom = historyLimit - frameBytes;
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
            return { ...notice, message: { ...notice.message, ...completeFacts } };
          }
          parts.length = 0;
          if (noticeRoom < 0) return undefined;
        }
        const reserved = noticeRoom - stampBytes - sourceBytes - noticeBytes;
        if (byteLimit !== undefined && reserved < BACKGROUND_JOBS_BYTES) return null;
        const facts = fitBackgroundJobs(jobs ?? readJobs(), reserved);
        const factsBytes = jsonBytes(facts) - 1;
        if (byteLimit !== undefined && factsBytes > reserved) return null;
        if (
          !fillEventParts(parts, eventTexts(heading, readContent), noticeRoom - stampBytes - factsBytes)
        ) {
          return undefined;
        }
        return { ...notice, message: { ...notice.message, ...facts } };
      }
      if (room < 0) return undefined;
      let texts: Iterable<string>;
      if (message.role === "event") {
        const heading = `${message.host.origin}${AGENT_STREAM_SOURCE_HEADING_SUFFIX}`;
        texts = eventTexts(heading, () => message.host.content);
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
      return fillEventParts(parts, texts, room) ? frame : undefined;
    }
    const content = message.host.content;
    const reached = settling.through !== undefined && entry.at <= settling.through;
    const parts = conversationParts(
      content,
      (callId) => approvals(entry, callId),
      describe === undefined
        ? undefined
        : (call) => {
            const turnEnded = reached && !settling.answered(call.id, entry.at);
            const fields = describe.call(call, message.host, entry.streaming, turnEnded);
            const status = settledCallStatus(fields.status, turnEnded);
            return status === undefined || status === fields.status
              ? fields
              : { ...fields, status };
          }
    );
    const unwritten =
      parts.length === 0 &&
      !entry.streaming &&
      (message.host.stopReason === "error" || message.host.stopReason === "aborted");
    return {
      kind: "message",
      message: {
        at: entry.at,
        id: entry.key.slice(2),
        ...(hasHistory && { historyTie: historyTie(entry) }),
        parts,
        role: message.role === "assistant" ? "assistant" : "user",
        streaming: entry.streaming,
        ...(dispatchMessageId === undefined || message.host.delivered !== undefined
          ? {}
          : { dispatchMessageId }),
        ...(message.role === "assistant" && message.model !== undefined && !unwritten
          ? { model: message.model }
          : {}),
        ...describe?.images(message.host, content),
      },
      ...(conversationSeq !== undefined && { conversationSeq }),
      ...superseding,
      seq: entry.seq,
      v: AGENT_STREAM_PROTOCOL,
    };
  };
}
