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
import type { AgentStreamBackgroundJob } from "@legion/contracts/agent-stream";
import { readInboundCard } from "@legion/envoy-client/inbound-card";
import type { ContextUsage } from "@legion/pi-shared/pi-types";
import {
  AGENT_STREAM_RING_BYTES,
  type CallDescriber,
  copied,
  copiedTree,
  type HeldRow,
  ITEM_BYTES,
  jsonTextPrefix,
  partsBytes,
  renderedParts,
  shownOutput,
  shownParts,
  shownTexts,
  TEXT_PART_BYTES,
  textBytes,
  textsBytes,
  treeBytes,
} from "./agent-stream-held";
import {
  type AgentStreamHistoryRead,
  type AgentStreamHistorySource,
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
  type TranscriptEntry,
  TranscriptRows,
  type UncountedRows,
} from "./agent-stream-history";
import {
  countedImages,
  type HeldPictures,
  heldPictures,
  heldPicturesBytes,
  type ImagePlace,
  imageCursor,
  imageData,
  imagePiece,
  isImageCursor,
  type ListedImages,
  listHeldPictures,
  listImages,
  listRowImages,
  type MintImageCursor,
  readImageCursor,
  recordsPictures,
  rowImageData,
  rowImages,
} from "./agent-stream-images";
import {
  type AgentStreamToolDescriber,
  type AgentStreamToolFrames,
  type AgentStreamToolResultFields,
  callsTool,
  describedCall,
  describedCallOnce,
  describedProgress,
  describedResult,
  TOOL_STARTS_KEPT,
} from "./agent-stream-tools";
import { LoopSlice } from "./loop-slice";
import { storedFacts, storedTag, stringField } from "./read-once";

export type { AgentStreamHistoryRead, AgentStreamHistorySource } from "./agent-stream-history";
export { conversationPlace } from "./agent-stream-history";

export interface AgentStreamEvent {
  readonly role: "event";
  readonly id: string;
  readonly timestamp: number | undefined;
  readonly origin: string;
  readonly readBackgroundJobs?: () => readonly AgentStreamBackgroundJob[];
  readonly requiresText?: true;
  readonly content?: unknown;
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
  readonly requiresText?: unknown;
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

function heldAtOnce({ role }: ReadableMessage, details: () => unknown): boolean {
  return (
    role === "event" ||
    role === "custom" ||
    (role === "toolResult" && recordsPictures({ details: details() }))
  );
}

interface LiveBody {
  readonly kind: "live";
  readonly message: ReadableMessage;
}

type RowBody = LiveBody | HeldRow;

interface RingEntry extends OrderedHistoryEntry {
  readonly body: RowBody;
  readonly committed: boolean;
  readonly dispatchMessageId: string | undefined;
  readonly seq: number;
  readonly streaming: boolean;
  readonly supersedes?: readonly string[];
  readonly timestamp: number;
  readonly written: boolean;
}

export interface AgentStreamPublisherDeps {
  readonly publish: (subject: string, payload: string) => void;
  readonly now: () => number;
  readonly transcriptSources: () => TranscriptSources;
  readonly journalOrder?: boolean;
  readonly failed?: (error: unknown, work: "ordering" | "starts") => void;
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

interface CardBlocks {
  readonly first: string | undefined;
  readonly rest: readonly string[];
}

function splitCardBlocks(content: unknown): CardBlocks {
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

interface DeliveredTexts {
  readonly dispatchMessageId: string | undefined;
  readonly sender: string;
}

type MintedImages = (tie: string, mint: MintImageCursor | undefined) => ListedImages;

interface ToolResultView {
  readonly kind: "tool-result";
  readonly described: () => AgentStreamToolResultFields;
  readonly images: MintedImages;
  readonly isError: boolean;
  readonly output: string;
  readonly toolCallId: string;
  readonly toolName: string;
}

interface ConversationView {
  readonly kind: "conversation";
  readonly images: MintedImages;
  readonly model: string | undefined;
  readonly parts: readonly AgentStreamPart[];
  readonly role: "assistant" | "user";
}

interface TextsView {
  readonly kind: "texts";
  readonly content: () => unknown;
  readonly delivered: DeliveredTexts | undefined;
  readonly images: MintedImages;
  readonly texts: Iterable<string>;
}

interface EventView {
  readonly kind: "event";
  readonly body: () => Iterator<string>;
  readonly heading: string;
  readonly images: MintedImages;
  readonly readBackgroundJobs: AgentStreamEvent["readBackgroundJobs"];
  readonly requiresText: boolean;
  readonly texts: () => Iterable<string>;
}

type RowView = ConversationView | EventView | TextsView | ToolResultView;

function memo<T>(read: () => T): () => T {
  let kept: { readonly value: T } | undefined;
  return () => {
    kept ??= { value: read() };
    return kept.value;
  };
}

function readOnceFrom(host: HostMessage): () => unknown {
  return memo(() => host.content);
}

function cardTexts(content: unknown, details: () => unknown): TextsView {
  const { first, rest } = splitCardBlocks(content);
  const card = first === undefined ? undefined : agentStreamCard(first);
  const dispatchMessageId =
    card?.message === undefined ? undefined : stringField(details(), "dispatchMessageId");
  const shared = {
    content: () => content,
    images: (tie: string, mint: MintImageCursor | undefined) => listImages(content, tie, mint),
    kind: "texts",
  } as const;
  if (card?.message !== undefined && dispatchMessageId !== undefined) {
    return {
      ...shared,
      delivered: { dispatchMessageId, sender: card.message.sender },
      texts: formatAgentStreamDeliveredMessage({
        ...card.message,
        notes: [...card.message.notes, ...rest],
      }),
    };
  }
  return {
    ...shared,
    delivered: undefined,
    texts: [
      ...(first === undefined
        ? []
        : [formatAgentStreamPiCardText(card?.from, card?.words ?? fenced(first))]),
      ...rest,
    ],
  };
}

function textsView(
  message: ReadableMessage,
  dispatchMessageId: string | undefined
): TextsView | undefined {
  if (message.role === "custom") {
    const { host } = message;
    return cardTexts(host.content, () => host.details);
  }
  if (message.delivered === undefined) return undefined;
  const content = readOnceFrom(message.host);
  return {
    content,
    delivered: { dispatchMessageId, sender: message.delivered.sender },
    images: (tie, mint) => listImages(content(), tie, mint),
    kind: "texts",
    texts: formatAgentStreamDeliveredMessage(message.delivered),
  };
}

function eventHeading(host: HostMessage): string {
  return `${host.origin}${AGENT_STREAM_SOURCE_HEADING_SUFFIX}`;
}

function liveEvent(host: HostMessage): EventView {
  const readContent = readOnceFrom(host);
  const heading = eventHeading(host);
  return {
    body: () => contentTexts(readContent()),
    heading,
    images: (tie, mint) => listImages(readContent(), tie, mint),
    kind: "event",
    readBackgroundJobs: host.readBackgroundJobs,
    requiresText: host.requiresText === true,
    texts: () => eventTexts(heading, readContent),
  };
}

function liveDescriber(tools: AgentStreamToolFrames | undefined): CallDescriber | undefined {
  return tools?.describer === undefined
    ? undefined
    : (stored, call) => describedCall(tools, stored, call);
}

function heldDescriber(tools: AgentStreamToolFrames | undefined): CallDescriber | undefined {
  return tools?.describer === undefined
    ? undefined
    : (stored, call) => describedCallOnce(tools, stored, call);
}

function resultDescription(
  tools: AgentStreamToolFrames | undefined,
  message: ReadableMessage,
  toolCallId: string,
  content: () => unknown,
  details: () => unknown
): AgentStreamToolResultFields {
  return describedResult(tools, message.host, () => ({
    content: content(),
    details: details(),
    isError: message.isError,
    timestamp: message.host.timestamp,
    toolCallId,
    toolName: message.toolName ?? "tool",
  }));
}

function liveView(
  message: ReadableMessage,
  dispatchMessageId: string | undefined,
  tools: AgentStreamToolFrames | undefined
): RowView {
  const { host, role } = message;
  if (role === "toolResult" && message.toolCallId !== undefined) {
    const { toolCallId } = message;
    const content = host.content;
    return {
      described: () =>
        resultDescription(
          tools,
          message,
          toolCallId,
          () => host.content,
          () => host.details
        ),
      images: (tie, mint) => listRowImages(host, content, tie, mint),
      isError: message.isError,
      kind: "tool-result",
      output: shownOutput(content),
      toolCallId,
      toolName: message.toolName ?? "tool",
    };
  }
  if (role === "event") return liveEvent(host);
  const texts = textsView(message, dispatchMessageId);
  if (texts !== undefined) return texts;
  const content = host.content;
  return {
    images: (tie, mint) => listImages(content, tie, mint),
    kind: "conversation",
    model: role === "assistant" ? message.model : undefined,
    parts: Array.from(renderedParts(content, liveDescriber(tools))),
    role: role === "assistant" ? "assistant" : "user",
  };
}

function progressedPart(
  part: AgentStreamPart,
  tools: AgentStreamToolFrames | undefined
): AgentStreamPart {
  if (part.type !== "tool-call") return part;
  const { kind, status, view, ...bare } = part;
  return {
    ...bare,
    ...describedProgress(tools, part.toolCallId, {
      ...(kind !== undefined && { kind }),
      ...(status !== undefined && { status }),
      ...(view !== undefined && { view }),
    }),
  };
}

function heldView(
  row: HeldRow,
  dispatchMessageId: string | undefined,
  tools: AgentStreamToolFrames | undefined
): RowView {
  const images: MintedImages = (tie, mint) => listHeldPictures(row.pictures, tie, mint);
  switch (row.kind) {
    case "tool-result":
      return {
        described: () => row.described,
        images,
        isError: row.isError,
        kind: "tool-result",
        output: row.output,
        toolCallId: row.toolCallId,
        toolName: row.toolName,
      };
    case "conversation":
      return {
        images,
        kind: "conversation",
        model: row.model,
        parts: row.described ? row.parts.map((part) => progressedPart(part, tools)) : row.parts,
        role: row.role,
      };
    case "texts":
      return {
        content: () => undefined,
        delivered:
          row.sender === undefined
            ? undefined
            : { dispatchMessageId: row.cardMessageId ?? dispatchMessageId, sender: row.sender },
        images,
        kind: "texts",
        texts: row.texts,
      };
    case "event":
      return {
        body: () => row.texts.slice(1).values(),
        heading: row.texts[0] ?? "",
        images,
        kind: "event",
        readBackgroundJobs: row.readBackgroundJobs,
        requiresText: false,
        texts: () => row.texts,
      };
  }
}

function rowView(
  { body, dispatchMessageId }: RingEntry,
  tools: AgentStreamToolFrames | undefined
): RowView {
  return body.kind === "live"
    ? liveView(body.message, dispatchMessageId, tools)
    : heldView(body, dispatchMessageId, tools);
}

function emptyFrameBytes(id: string, role: "assistant" | "user", extras: object): number {
  return jsonBytes({
    kind: "message",
    message: { at: 0, id, parts: [], role, streaming: false, ...extras },
    seq: 0,
    v: AGENT_STREAM_PROTOCOL,
  });
}

function copiedId(id: string | undefined): string | undefined {
  return id === undefined ? undefined : copied(id);
}

function pictured(host: HostMessage, pictures: HeldPictures) {
  return {
    pictures,
    source: pictures.shown.length === 0 ? undefined : new WeakRef<object>(host),
  };
}

function picturedBytes(pictures: HeldPictures): number {
  return heldPicturesBytes(pictures) + (pictures.shown.length === 0 ? 0 : ITEM_BYTES);
}

function heldEvent(host: HostMessage, id: string): HeldRow | undefined {
  const content = host.content;
  if (host.requiresText === true && contentTexts(content).next().done) return undefined;
  const texts = shownTexts(
    eventTexts(eventHeading(host), () => content),
    AGENT_STREAM_LIMITS.historyBytes - emptyFrameBytes(id, "user", {})
  );
  const pictures = heldPictures(content);
  return {
    bytes: ITEM_BYTES + textsBytes(texts) + picturedBytes(pictures),
    kind: "event",
    readBackgroundJobs: host.readBackgroundJobs,
    texts,
    ...pictured(host, pictures),
  };
}

function heldTexts(view: TextsView, host: HostMessage, id: string): HeldRow {
  const { delivered } = view;
  const extras =
    delivered === undefined
      ? {}
      : {
          ...(delivered.dispatchMessageId === undefined
            ? {}
            : { dispatchMessageId: delivered.dispatchMessageId }),
          sender: delivered.sender,
        };
  const shown = shownTexts(
    view.texts,
    AGENT_STREAM_LIMITS.historyBytes - emptyFrameBytes(id, "user", extras)
  );
  const cardMessageId = copiedId(delivered?.dispatchMessageId);
  const sender = copiedId(delivered?.sender);
  const pictures = heldPictures(view.content());
  return {
    bytes:
      ITEM_BYTES +
      textsBytes(shown) +
      textBytes(cardMessageId) +
      textBytes(sender) +
      picturedBytes(pictures),
    cardMessageId,
    kind: "texts",
    sender,
    texts: shown,
    ...pictured(host, pictures),
  };
}

function heldRow(
  message: ReadableMessage,
  id: string,
  tools: AgentStreamToolFrames | undefined,
  readDetails: () => unknown = () => message.host.details
): HeldRow | undefined {
  const { host, role } = message;
  if (role === "toolResult" && message.toolCallId !== undefined) {
    const content = host.content;
    const details = readDetails();
    const output = shownOutput(content);
    const pictures = heldPictures(rowImages({ details }, content));
    const toolCallId = copied(message.toolCallId);
    const toolName = copied(message.toolName ?? "tool");
    const described = copiedTree(
      resultDescription(
        tools,
        message,
        message.toolCallId,
        () => content,
        () => details
      )
    );
    return {
      bytes:
        ITEM_BYTES +
        textBytes(output) +
        textBytes(toolCallId) +
        textBytes(toolName) +
        treeBytes(described) +
        picturedBytes(pictures),
      described,
      isError: message.isError,
      kind: "tool-result",
      output,
      toolCallId,
      toolName,
      ...pictured(host, pictures),
    };
  }
  if (role === "event") return heldEvent(host, id);
  const texts = textsView(message, undefined);
  if (texts !== undefined) return heldTexts(texts, host, id);
  const content = host.content;
  const shownRole = role === "assistant" ? "assistant" : "user";
  const model = shownRole === "assistant" ? copiedId(message.model) : undefined;
  const describe = heldDescriber(tools);
  const { parts, whole } = shownParts(
    content,
    emptyFrameBytes(id, shownRole, model === undefined ? {} : { model }),
    describe
  );
  const pictures = heldPictures(content);
  return {
    bytes: ITEM_BYTES + partsBytes(parts) + textBytes(model) + picturedBytes(pictures),
    described: describe !== undefined && whole,
    kind: "conversation",
    model,
    parts,
    role: shownRole,
    ...pictured(host, pictures),
  };
}

function heldBody(
  body: RowBody,
  id: string,
  tools: AgentStreamToolFrames | undefined
): HeldRow | undefined {
  return body.kind === "live" ? heldRow(body.message, id, tools) : body;
}

function entryBytes({ body, dispatchMessageId, key, supersedes }: RingEntry): number {
  return (
    ITEM_BYTES +
    textBytes(key) +
    textBytes(dispatchMessageId) +
    (supersedes === undefined ? 0 : textsBytes(supersedes)) +
    (body.kind === "live" ? 0 : body.bytes)
  );
}

function backgroundJobsOf(body: RowBody): AgentStreamEvent["readBackgroundJobs"] {
  if (body.kind === "event") return body.readBackgroundJobs;
  return body.kind === "live" && body.message.role === "event"
    ? body.message.host.readBackgroundJobs
    : undefined;
}

function ringPictureData(body: RowBody, place: ImagePlace): string | undefined {
  const host = body.kind === "live" ? body.message.host : body.source?.deref();
  return host === undefined ? undefined : rowImageData(host, place);
}

function rowCallsTool(body: RowBody, toolCallId: string): boolean {
  if (body.kind === "live") {
    return body.message.role === "assistant" && callsTool(body.message.host.content, toolCallId);
  }
  return (
    body.kind === "conversation" &&
    body.role === "assistant" &&
    body.parts.some((part) => part.type === "tool-call" && part.toolCallId === toolCallId)
  );
}

function endedCallOf(body: RowBody): string | undefined {
  if (body.kind === "tool-result") return body.toolCallId;
  return body.kind === "live" && body.message.role === "toolResult"
    ? body.message.toolCallId
    : undefined;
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

const TRUNCATION_BYTES = jsonBytes(AGENT_STREAM_TRUNCATION_SUFFIX) - 2;

function listingBytes(listed: ListedImages): number {
  return listed.images === undefined && listed.imagesOmitted === undefined
    ? 0
    : jsonBytes(listed) - 1;
}

type EventTextPart = Extract<AgentStreamPart, { type: "text" }>;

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

interface FramePresentation {
  readonly byteLimit?: number;
  readonly tools?: AgentStreamToolFrames | undefined;
  readonly remainingBytes?: number | undefined;
  readonly hasHistory?: boolean;
  readonly after?: number;
  readonly publishedAt?: number | undefined;
  readonly page?: "replay" | "earlier" | undefined;
  readonly images?: MintImageCursor | undefined;
}

function frameFor(
  entry: RingEntry,
  cleared?: ConversationCleared,
  {
    byteLimit,
    tools,
    remainingBytes,
    hasHistory = false,
    after = 0,
    publishedAt,
    page,
    images,
  }: FramePresentation = {}
): Extract<AgentStreamFrame, { kind: "message" | "tool-result" }> | false | null | undefined {
  const conversationSeq = entry.seq === AGENT_STREAM_TRANSCRIPT_SEQ ? undefined : cleared?.seq;
  const superseding = entry.supersedes === undefined ? {} : { supersedes: entry.supersedes };
  const view = rowView(entry, tools);
  if (view.kind === "tool-result") {
    return {
      kind: "tool-result",
      result: {
        at: entry.at,
        ...view.described(),
        isError: view.isError,
        output: view.output,
        toolCallId: view.toolCallId,
        toolName: view.toolName,
        ...view.images(historyTie(entry), images),
      },
      seq: entry.seq,
      ...(conversationSeq !== undefined && { conversationSeq }),
      v: AGENT_STREAM_PROTOCOL,
    };
  }
  if (view.kind === "conversation") {
    const { dispatchMessageId } = entry;
    return {
      kind: "message",
      message: {
        at: entry.at,
        id: entry.key.slice(2),
        ...(hasHistory && { historyTie: historyTie(entry) }),
        parts: view.parts,
        role: view.role,
        streaming: entry.streaming,
        ...(dispatchMessageId === undefined ? {} : { dispatchMessageId }),
        ...(view.model === undefined ? {} : { model: view.model }),
        ...view.images(historyTie(entry), images),
      },
      ...(conversationSeq !== undefined && { conversationSeq }),
      ...superseding,
      seq: entry.seq,
      v: AGENT_STREAM_PROTOCOL,
    };
  }
  if (view.kind === "event" && view.requiresText && view.body().next().done) return false;
  if (entry.key.length > AGENT_STREAM_LIMITS.historyBytes) return undefined;
  const delivered = view.kind === "texts" ? view.delivered : undefined;
  const parts: EventTextPart[] = [];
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
      ...(delivered === undefined ? {} : { sender: delivered.sender }),
      streaming: false,
    },
    seq: entry.seq,
    ...(conversationSeq !== undefined && { conversationSeq }),
    ...superseding,
    v: AGENT_STREAM_PROTOCOL,
  } as const satisfies AgentStreamFrame;
  const readJobs = view.kind === "event" && entry.seq > after ? view.readBackgroundJobs : undefined;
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
  const whole = view.images(historyTie(entry), images);
  const wholeBytes = listingBytes(whole);
  const listed = room - wholeBytes < 0 ? countedImages(whole) : whole;
  const listedBytes = listed === whole ? wholeBytes : listingBytes(listed);
  const shown = listed.images !== undefined || listed.imagesOmitted !== undefined;
  room -= listedBytes;
  const shownFrame = shown ? { ...frame, message: { ...frame.message, ...listed } } : frame;
  let texts: Iterable<string>;
  if (view.kind === "event") {
    if (readJobs === undefined) {
      texts = view.texts();
    } else {
      if (
        remainingBytes !== undefined &&
        !fillEventParts(parts, view.texts(), remainingBytes - frameBytes - listedBytes, false)
      ) {
        return null;
      }
      parts.length = 0;
      const sourceBytes = jsonBytes({ text: view.heading, type: "text" });
      const body = view.body();
      const firstText = body.next();
      let noticeBytes = 0;
      if (!firstText.done) {
        const noticeTextBytes =
          firstText.value.length < TRUNCATION_BYTES && body.next().done
            ? Math.min(jsonBytes(firstText.value) - 2, TRUNCATION_BYTES)
            : TRUNCATION_BYTES;
        noticeBytes = TEXT_PART_BYTES + 1 + noticeTextBytes;
      }
      const stampBytes = publishedAt === undefined ? 0 : jsonBytes({ publishedAt }) - 1;
      const jobs = preserveWhole ? readJobs() : undefined;
      if (jobs !== undefined) {
        const standaloneRoom = historyLimit - frameBytes - listedBytes;
        const completeFacts = fitBackgroundJobs(jobs, standaloneRoom - sourceBytes - noticeBytes);
        if (
          !completeFacts.backgroundJobsTruncated &&
          fillEventParts(
            parts,
            view.texts(),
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
      const facts = fitBackgroundJobs(jobs ?? readJobs(), reserved);
      const factsBytes = jsonBytes(facts) - 1;
      if (byteLimit !== undefined && factsBytes > reserved) return null;
      if (!fillEventParts(parts, view.texts(), room - stampBytes - factsBytes)) {
        return undefined;
      }
      return { ...shownFrame, message: { ...shownFrame.message, ...facts } };
    }
  } else {
    texts = view.texts;
  }
  if (!fillEventParts(parts, texts, room)) return undefined;
  return shownFrame;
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
  readonly #tools: AgentStreamToolFrames;
  readonly #startsDue = new Map<string, string>();

  constructor(deps: AgentStreamPublisherDeps) {
    this.#deps = deps;
    this.#seq = Math.trunc(deps.now()) * SEQ_PER_MS;
    this.#tools = {
      calls: new WeakMap(),
      describer: deps.describeTools,
      ended: this.#toolEnds,
      results: new WeakMap(),
      started: this.#toolStarts,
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
    this.#noteEnd(entry.body);
    this.#show(subject, entry, entry.streaming);
    return true;
  }

  #noteEnd(body: RowBody): void {
    if (this.#deps.describeTools === undefined) return;
    const toolCallId = endedCallOf(body);
    if (toolCallId === undefined || !this.#toolStarts.has(toolCallId)) return;
    this.#toolEnds.add(toolCallId);
    if (this.#toolEnds.size > TOOL_STARTS_KEPT) {
      this.#toolEnds.delete(this.#toolEnds.values().next().value ?? toolCallId);
    }
  }

  toolStarted(subject: string, toolCallId: string): void {
    if (this.#deps.describeTools === undefined || this.#toolStarts.has(toolCallId)) return;
    const previous = [...this.#history.values()].findLast(({ body }) =>
      rowCallsTool(body, toolCallId)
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
    const publishedAt = backgroundJobsOf(entry.body) !== undefined ? this.#deps.now() : undefined;
    const history = this.#attachedHistory(subject);
    const described = frameFor(entry, this.#cleared, {
      hasHistory: history !== undefined,
      images: this.#images(history),
      tools: this.#tools,
      publishedAt,
    });
    if (described === undefined || described === null || described === false) return;
    const frame =
      this.#tools.describer !== undefined &&
      jsonBytes(described) + JSON_ARRAY_BYTES > AGENT_STREAM_LIMITS.historyBytes
        ? agentStreamFrameWithoutTools(described)
        : described;
    const timed = JSON.stringify({ ...frame, publishedAt: publishedAt ?? this.#deps.now() });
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
      if (readMessage(raw, at) === null) continue;
      if (previous !== undefined) {
        if (!this.#deps.journalOrder) continue;
        held.delete(key);
        if (!previous.streaming) {
          const body = heldBody(previous.body, key.slice(2), this.#tools);
          if (body !== undefined) {
            this.#history.set(key, {
              ...previous,
              body,
              committed: true,
              dispatchMessageId: copiedId(previous.dispatchMessageId),
            });
          }
          continue;
        }
      }
      this.#keep(
        raw,
        false,
        dispatchMessageIdOf?.(raw) ?? previous?.dispatchMessageId,
        this.#deps.journalOrder ? "journal" : undefined,
        undefined,
        at
      );
    }
    for (const [key, entry] of held) this.#history.set(key, entry);
    this.#evict();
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
    const finished =
      firstCommit && previous !== undefined && !previous.streaming ? previous : undefined;
    const details = memo(() => message.host.details);
    const body: RowBody | undefined =
      finished !== undefined
        ? heldBody(finished.body, key.slice(2), this.#tools)
        : heldAtOnce(message, details) || (firstCommit && unplaced) || restoredAt !== undefined
          ? heldRow(message, key.slice(2), this.#tools, details)
          : { kind: "live", message };
    if (body === undefined) return { moved: [] };
    const keptId = dispatchMessageId ?? previous?.dispatchMessageId;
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
        this.#history.set(key, {
          ...previous,
          body,
          committed: true,
          dispatchMessageId: copiedId(previous.dispatchMessageId),
        });
        this.#evict();
        return { moved };
      }
    }
    this.#seq += 1;
    const entry: RingEntry = {
      at,
      body,
      committed: committed || previous?.committed === true,
      dispatchMessageId: body.kind === "live" ? keptId : copiedId(keptId),
      key,
      seq: this.#seq,
      streaming: stillStreaming,
      timestamp: finished?.timestamp ?? message.timestamp,
      written,
      ...(previous?.supersedes !== undefined && { supersedes: previous.supersedes }),
    };
    this.#history.set(key, entry);
    if (!stillStreaming) this.#settled.add(key);
    this.#evict();
    return { entry, moved };
  }

  #evict(): void {
    let bytes = 0;
    for (const entry of this.#history.values()) bytes += entryBytes(entry);
    while (
      this.#history.size > AGENT_STREAM_LIMITS.historyMessages ||
      bytes > AGENT_STREAM_RING_BYTES
    ) {
      let oldest = this.#history.values().next().value;
      if (oldest === undefined) break;
      if (this.#attachedHistory() !== undefined) {
        for (const entry of this.#history.values()) {
          if (compareHistory(entry, oldest) < 0) oldest = entry;
        }
      }
      bytes -= entryBytes(oldest);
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
    return { ...this.#replay(sessionID, history), transcriptSources };
  }

  #replay(
    sessionID: string,
    history: AttachedHistory | undefined,
    after?: number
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
      tail.reduce((bytes, frame, index) => bytes + jsonBytes(frame) + (index === 0 ? 0 : 1), 0);
    const replayFrameBytes = AGENT_STREAM_LIMITS.historyBytes - used - (tail.length > 0 ? 1 : 0);
    const frames: AgentStreamFrame[] = [];
    const described: { at: number; frame: AgentStreamFrame; grow: number }[] = [];
    let cut = false;
    let first: RingEntry | undefined;
    for (let index = ordered.length - 1; index >= 0; index -= 1) {
      const entry = ordered[index];
      if (entry === undefined) continue;
      const separator = frames.length > 0 || tail.length > 0 ? 1 : 0;
      const frame = frameFor(entry, this.#cleared, {
        after: after ?? 0,
        byteLimit: replayFrameBytes,
        hasHistory: history !== undefined,
        images: this.#images(history),
        tools: this.#tools,
        page: history !== undefined && after === undefined ? "replay" : undefined,
        remainingBytes:
          first === undefined ? undefined : AGENT_STREAM_LIMITS.historyBytes - used - separator,
      });
      if (frame === undefined || frame === false) continue;
      if (frame === null) {
        cut = true;
        break;
      }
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
      frames.push(plain);
    }
    for (const { at, frame, grow } of described) {
      if (used + grow > AGENT_STREAM_LIMITS.historyBytes) continue;
      used += grow;
      frames[at] = frame;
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
              body: { kind: "live", message },
              committed: true,
              dispatchMessageId: transcript.dispatchMessageIdOf?.(body),
              seq: AGENT_STREAM_TRANSCRIPT_SEQ,
              streaming: false,
              timestamp: message.timestamp,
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
    const body = this.#heldByTie(place.tie)?.body;
    const inRing = body === undefined ? undefined : ringPictureData(body, place);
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
