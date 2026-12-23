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
  agentStreamPiCardId,
  blockPlaceholder,
  capAgentStreamText,
  formatAgentStreamDeliveredMessage,
  formatAgentStreamPiCardText,
  readAgentStreamEventKind,
  readAgentStreamSubagentIds,
} from "@legion/contracts";
import { actorName } from "@legion/contracts/actor-label";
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

export interface Slot {
  readonly key: string;
  readonly message: ReadableMessage;
  readonly place?: number;
}

export function readSlot(raw: unknown, place: number | undefined): Slot | null {
  const message = readMessage(raw, place);
  const key = message === null ? null : keyFor(message);
  return message === null || key === null ? null : { key, message };
}

export function agentStreamKey(raw: unknown): string | null {
  return readSlot(raw, undefined)?.key ?? null;
}

/** Oh My Pi's marks of an abort on a reply's `errorMessage` (`tui/src/chat/messages.ts:88`, `:101`,
 *  `:113`) and in its `errorId` (`packages/ai/src/error/flags.ts:39-41`), at the pinned tag. */
const SILENT_ABORT_MARKER = "__omp.silent_abort__";
const USER_INTERRUPT_LABEL = "Interrupted by user";
const GENERIC_ABORT_SENTINEL = "Request was aborted";
const SILENT_ABORT_FLAG = 0x0200_0000;
const USER_INTERRUPT_FLAG = 0x0400_0000;
const ABORT_FLAG = 0x0800_0000;

function flagged(errorId: unknown, flag: number): boolean {
  return typeof errorId === "number" && (errorId & flag) !== 0;
}

/** How Oh My Pi recorded a reply's stop. */
type ReplyStop = Pick<
  HostMessage,
  "errorDisplayMessage" | "errorId" | "errorMessage" | "stopReason"
>;

const replyStops = new WeakMap<object, ReplyStop>();
const recordedStops = new WeakMap<object, Partial<ReplyStop>>();

/**
 * A reply's stop, read once per process: an older reply keeps these fields behind accessors that
 * parse its stored record on each read. The first read fixes the value, since the release rewrites
 * a reply's `errorMessage` and `errorId` on the object its entry holds after it appended the entry
 * (`session/turn-recovery.ts:2011-2012` at the retry cap; `:2388`, `:2431` and `:2591` as it
 * classifies a failed reply at the run's end, and `AIError.classifyMessage`,
 * `packages/ai/src/error/flags.ts:1317`, which `session/turn-recovery.ts:2376` and
 * `session/agent-session.ts:7650` reach), which no record of the session's file follows, so a
 * reload reads the reply as appended. The live view fixes it from the copy of the reply the release
 * handed `message_end`, which holds it as appended, where the ring still holds that copy as the
 * journal or a walk of it reaches the reply (`keepHeardStop`). Where it no longer does, past the
 * ring's bound or after a move or a reset cleared the ring, and on a child's page read through the
 * child's binding, the first read of the entry's own object fixes it, a rewrite made before that
 * read included.
 */
function replyStop(value: object): ReplyStop {
  let stop = replyStops.get(value);
  if (stop === undefined) {
    const { errorDisplayMessage, errorId, errorMessage, stopReason } = value as HostMessage;
    stop = { errorDisplayMessage, errorId, errorMessage, stopReason };
    replyStops.set(value, stop);
  }
  return stop;
}

/** Fixes the stop of the reply `raw` at the one `heard`, the ring's entry of the same reply, holds,
 *  under what a later record says of it (`keepRecordedStop`). */
export function keepHeardStop(raw: unknown, heard: RingEntry): void {
  const { message } = heard;
  if (typeof raw !== "object" || raw === null || heard.streaming) return;
  if (message.role === "assistant" && message.host !== raw) {
    replyStops.set(raw, { ...replyStop(message.host), ...recordedStops.get(raw) });
  }
}

/** Fixes what a later record of the release says of the stop of `reply`, in place of the reply's
 *  own, whichever copy of the reply its stop is then taken from. */
export function keepRecordedStop(reply: object, recorded: Partial<ReplyStop>): void {
  recordedStops.set(reply, recorded);
  replyStops.set(reply, { ...replyStop(reply), ...recorded });
}

/**
 * The line Oh My Pi's terminal draws under a reply for how it ended, or undefined where it draws
 * none (`resolveAssistantErrorPresentation`, `tui/src/chat/transcript-render-helpers.ts:385-408`,
 * drawn at `tui/src/chat/assistant-message.ts:2150-2172`, at the pinned tag): the note of a retry
 * that recovered the attempt; nothing for an attempt a later one superseded, a person's interrupt
 * or a silent abort; another abort's reason, or `Operation aborted` for one with none
 * (`resolveAbortLabel`, `tui/src/chat/messages.ts:129-141`); else `Error: ` and the error as Oh My
 * Pi shows it (`errorDisplayText`, `packages/ai/src/error/error-text.ts:21-23`; `#appendErrorBlock`,
 * `assistant-message.ts:1731-1743`).
 */
function replyEnding(host: HostMessage, retryRecovery = host.retryRecovery): string | undefined {
  const { errorDisplayMessage, errorId, errorMessage, stopReason } = replyStop(host);
  const recovery =
    typeof retryRecovery === "object" && retryRecovery !== null
      ? (retryRecovery as { readonly status?: unknown; readonly note?: unknown })
      : undefined;
  if (recovery?.status === "superseded") return undefined;
  if (recovery?.status === "recovered") {
    // The terminal cuts the note to 80 columns (`sanitizeRecoveredRetryNote`,
    // `transcript-render-helpers.ts:374-377`), which the release's note of at most three short
    // phrases never reaches (`#retryRecoveryNote`, `session/turn-recovery.ts:1789-1805`).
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

/** A runtime event an adapter hands the publisher, in `AgentStreamEvent`'s shape (`./agent-stream`). */
export interface FailedReplyEvent {
  readonly role: "event";
  readonly id: string;
  readonly origin: string;
  readonly timestamp: number;
  readonly content: string;
}

/** The id of the notice of how the Oh My Pi reply `raw` ended (`failedReplyEvent`), named after the
 *  reply's own slot (`keyFor`), so the reply's live record, its journal record and a retry's later
 *  stamp of it name one row; undefined for a message that is no timed reply. */
export function failedReplyEventId(raw: unknown): string | undefined {
  const message = readMessage(raw);
  const key = message?.role === "assistant" ? keyFor(message) : null;
  return key === null ? undefined : `omp:failed:${key.slice(2)}`;
}

/**
 * The notice of how the Oh My Pi reply `raw` ended, where Oh My Pi's terminal draws a line for that
 * under the reply (`replyEnding`): an `Oh My Pi:` event that says it, at the reply's own time, so
 * it stands right after the reply; undefined for any other message. The reply's words and calls
 * stay in its own row before it. The notice follows a reply with calls too, where the terminal
 * draws the error on each call's card instead (`assistant-message.ts:2155`), since such a call's
 * result holds Oh My Pi's words, not the provider's (`createSyntheticToolResultMessage`,
 * `packages/agent/src/agent-loop.ts:5207-5233`). `retryRecovery`, where given, is a retry saga's
 * stamp of the reply read from the record the saga appends, in place of the reply's own: a reply
 * read from the session's file keeps the stamp in that record alone.
 */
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
  return {
    role: host.role,
    id: host.id,
    origin: host.origin,
    timestamp: host.timestamp,
    content: kept,
    eventKind: host.eventKind,
    subagentIds: host.subagentIds,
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
      parts.push({
        argsText: capAgentStreamText(renderArguments(part.arguments), toolChars),
        toolCallId: part.id,
        toolName,
        type: "tool-call",
        ...describe?.({ arguments: part.arguments, id: part.id, name: toolName, part: raw }),
      });
    } else if (typeof part.type === "string") {
      parts.push({ text: blockPlaceholder(part.type), type: "text" });
    }
  }
  return parts;
}

/** The ids of the tool calls `content` holds, as `conversationParts` reads them. */
export function toolCallIds(content: unknown): string[] {
  if (!Array.isArray(content)) return [];
  return content.flatMap((raw) => {
    if (typeof raw !== "object" || raw === null) return [];
    const part = raw as HostPart;
    return part.type === "toolCall" && typeof part.id === "string" ? [part.id] : [];
  });
}

/** What settles a call with no result in a frame (`settledCallStatus`): the place its owner's
 *  newest recorded turn boundary stands at (`AgentStreamPublisher.turnEnded`), undefined for none,
 *  and whether a result among the frames the call goes out with answers it. */
export interface CallSettling {
  readonly through: number | undefined;
  readonly answered: (toolCallId: string) => boolean;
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

function* contentTexts(content: unknown): Iterable<string> {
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

function* eventTexts(host: HostMessage): Iterable<string> {
  yield `${host.origin}${AGENT_STREAM_SOURCE_HEADING_SUFFIX}`;
  yield* contentTexts(host.content);
}

/** Whether the event `message` brings words to `previous`, a settled event of its row that went out
 *  with none: a host can send its own copy of a row, without the words it keeps private, before
 *  the record that holds the row's public words. */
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

function fillEventParts(parts: EventTextPart[], texts: Iterable<string>, room: number): boolean {
  for (const text of texts) {
    const overhead = TEXT_PART_BYTES + (parts.length === 0 ? 0 : 1);
    const { end, bytes } = jsonTextPrefix(text, room - overhead);
    if (room >= overhead && end === text.length) {
      parts.push({ text, type: "text" });
      room -= overhead + bytes;
      continue;
    }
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

/** The frame a ring entry becomes (`frameMaker`): `cleared` is the conversation's clearing frame,
 *  whose `seq` a live frame carries; `replayFrameBytes` the room a replay leaves the row;
 *  `hasHistory` whether the session pages, so the frame carries its tie (`historyTie`); `settling`
 *  what settles a call with no result. */
export type FrameOf = (
  entry: RingEntry,
  cleared: ConversationCleared | undefined,
  replayFrameBytes: number | undefined,
  hasHistory: boolean,
  settling: CallSettling
) => Extract<AgentStreamFrame, { kind: "message" | "tool-result" }> | undefined;

export function frameMaker(describe: FrameDescriber | undefined): FrameOf {
  return (entry, cleared, replayFrameBytes, hasHistory, settling) => {
    const conversationSeq = entry.seq === AGENT_STREAM_TRANSCRIPT_SEQ ? undefined : cleared?.seq;
    const superseding = entry.supersedes === undefined ? {} : { supersedes: entry.supersedes };
    const { dispatchMessageId, message } = entry;
    if (message.role === "toolResult" && message.toolCallId !== undefined) {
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
      const subagentIds =
        message.role === "event" ? readAgentStreamSubagentIds(message.host.subagentIds) : undefined;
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
      const budget =
        replayFrameBytes ??
        AGENT_STREAM_LIMITS.historyBytes -
          JSON_ARRAY_BYTES -
          (cleared === undefined ? 0 : jsonBytes(cleared) + 1);
      const room = budget - jsonBytes(frame);
      if (room < 0) return undefined;
      let texts: Iterable<string>;
      if (message.role === "event") {
        texts = eventTexts(message.host);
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
      describe === undefined
        ? undefined
        : (call) => {
            const turnEnded = reached && !settling.answered(call.id);
            const fields = describe.call(call, message.host, entry.streaming, turnEnded);
            const status = settledCallStatus(fields.status, turnEnded);
            return status === undefined || status === fields.status
              ? fields
              : { ...fields, status };
          }
    );
    // Oh My Pi's terminal draws a reply that ended in an error or an abort before any word or call
    // as no row of its own, only the line of its ending where it draws one
    // (`assistant-message.ts:2150-2172` at the pinned tag), which a notice carries here
    // (`failedReplyEvent`), so the row names no model to draw a line for.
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
        // A row an adapter says delivered a message it could not read (`readDelivered` refused it)
        // is no person's own turn, so it carries no tag a viewer would draw a stored message for.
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
