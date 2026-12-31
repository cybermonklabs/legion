import { types } from "node:util";
import {
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_PROTOCOL,
  AGENT_STREAM_SOURCE_HEADING_SUFFIX,
  AGENT_STREAM_TRANSCRIPT_SEQ,
  AGENT_STREAM_TRUNCATION_SUFFIX,
  type AgentStreamDeliveredMessage,
  type AgentStreamFrame,
  type AgentStreamPart,
  agentStreamDeliveredHeading,
  blockPlaceholder,
  capAgentStreamText,
  formatAgentStreamPiCardText,
} from "@legion/contracts";
import { actorName } from "@legion/contracts/actor-label";
import {
  type AgentStreamBackgroundJob,
  type AgentStreamEventKind,
  readAgentStreamEventKind,
} from "@legion/contracts/agent-stream";
import { CARD_HEAD_CAP, readInboundCardHead } from "@legion/envoy-client/inbound-card";
import { historyTie, JSON_ARRAY_BYTES, jsonBytes } from "./agent-stream-history";
import {
  countedImages,
  imageCursor,
  type ListedImages,
  type MintImageCursor,
  mintPictures,
  type PictureRef,
  type PlannedPicture,
  type RenderedPictures,
  retainedPictures,
  type ScannedPictures,
  scanPictures,
} from "./agent-stream-images";
import { toolCallTitle } from "./agent-stream-tool-title";
import {
  type AgentStreamToolCallDescription,
  type AgentStreamToolFrames,
  type AgentStreamToolResultFields,
  describeCall,
  describedProgress,
  describedResult,
} from "./agent-stream-tools";
import { contentPieces } from "./card-content";
import { storedFacts } from "./read-once";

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
  readonly readBackgroundJobs?: () => Iterable<AgentStreamBackgroundJob>;
  readonly eventKind?: unknown;
  readonly hiddenWhenEmpty?: unknown;
  readonly knownHidden?: () => boolean;
  readonly sourceEntryId?: unknown;
  readonly delivered?: unknown;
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

export type ConversationCleared = Extract<AgentStreamFrame, { kind: "conversation-cleared" }>;
type RowFrame = Extract<AgentStreamFrame, { kind: "message" | "tool-result" }>;

export interface Serialized {
  readonly frame: RowFrame;
  readonly json: string;
  readonly bytes: number;
}

export interface DescribedFrame {
  readonly maxGrowth: number;
  readonly serialize: () => Serialized;
}

export type FrameResult =
  | { readonly kind: "frame"; readonly plain: Serialized; readonly described?: DescribedFrame }
  | { readonly kind: "hidden" }
  | { readonly kind: "cut" };

export interface FramePresentation {
  readonly cleared?: ConversationCleared | undefined;
  readonly byteLimit?: number | undefined;
  readonly tools?: AgentStreamToolFrames | undefined;
  readonly remainingBytes?: number | undefined;
  readonly hasHistory?: boolean;
  readonly after?: number;
  readonly publishedAt?: number | undefined;
  readonly page?: "replay" | "earlier" | undefined;
  readonly images?: MintImageCursor | undefined;
  readonly pictureAvailable?: (digest: string, index: number) => boolean;
  readonly onFailure?: (reason: RenderFailure) => void;
}

export interface AgentStreamCard {
  readonly from: string | undefined;
  readonly words: string | undefined;
  readonly message: AgentStreamDeliveredMessage | undefined;
}

export function agentStreamCard(text: string, limit = Infinity): AgentStreamCard | undefined {
  const card = readInboundCardHead(text, limit);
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

export const PAST_CAP_CHARS =
  AGENT_STREAM_LIMITS.toolChars + AGENT_STREAM_TRUNCATION_SUFFIX.length + 1;
const NON_JSON = Symbol("non-JSON argument");

function fullArguments(value: unknown): string {
  const cap = AGENT_STREAM_LIMITS.toolChars;
  try {
    const json = JSON.stringify(
      value,
      (_key, item: unknown) => (typeof item === "string" ? capAgentStreamText(item, cap) : item),
      2
    );
    return capAgentStreamText(json ?? "", cap);
  } catch {
    return "[unserialisable arguments]";
  }
}

export function boundedArguments(raw: unknown): string {
  if (raw === undefined || raw === null) return "";
  const stack = new Set<object>();
  let text = "";
  let stopped = false;
  const room = () => PAST_CAP_CHARS - text.length;
  const append = (next: string) => {
    text += next.slice(0, room());
    if (room() === 0) stopped = true;
  };
  const quoted = (value: string) => append(JSON.stringify(value.slice(0, room() + 2)));
  const write = (value: unknown, indent: string) => {
    if (typeof value === "string") {
      quoted(capAgentStreamText(value, AGENT_STREAM_LIMITS.toolChars));
      return;
    }
    if (value === null || typeof value === "number" || typeof value === "boolean") {
      append(JSON.stringify(value));
      return;
    }
    if (typeof value !== "object" || types.isProxy(value)) throw NON_JSON;
    if (stack.has(value)) throw new TypeError("Circular arguments");
    stack.add(value);
    const array = Array.isArray(value);
    const prototype = Object.getPrototypeOf(value);
    if (
      (array
        ? prototype !== Array.prototype
        : prototype !== Object.prototype && prototype !== null) ||
      "toJSON" in value
    ) {
      throw NON_JSON;
    }
    append(array ? "[" : "{");
    const deeper = `${indent}  `;
    let first = true;
    if (!stopped) {
      const keys = array ? undefined : Object.keys(value);
      const length = array ? value.length : (keys?.length ?? 0);
      for (let index = 0; index < length && !stopped; index += 1) {
        const key = keys === undefined ? String(index) : keys[index];
        if (key === undefined) break;
        const property = Object.getOwnPropertyDescriptor(value, key);
        if (property === undefined ? key in value : !("value" in property)) throw NON_JSON;
        const child: unknown = property?.value;
        const omitted = child === undefined || typeof child === "symbol";
        if (typeof child === "function" || (omitted && !array)) throw NON_JSON;
        append(`${first ? "\n" : ",\n"}${deeper}`);
        first = false;
        if (!array && !stopped) {
          quoted(key);
          append(": ");
        }
        if (!stopped) write(omitted ? null : child, deeper);
      }
    }
    stack.delete(value);
    if (!stopped) append(`${first ? "" : `\n${indent}`}${array ? "]" : "}"}`);
  };
  try {
    write(raw, "");
    return capAgentStreamText(text, AGENT_STREAM_LIMITS.toolChars);
  } catch (error) {
    if (error === NON_JSON) return fullArguments(raw);
    return "[unserialisable arguments]";
  }
}

export function copied(text: string): string {
  return text === "" ? "" : Buffer.from(text, "utf16le").toString("utf16le");
}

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

type EventTextPart = Extract<AgentStreamPart, { type: "text" }>;
type CallPart = Extract<AgentStreamPart, { type: "tool-call" }>;

interface HostPart {
  readonly type?: unknown;
  readonly text?: unknown;
  readonly thinking?: unknown;
  readonly id?: unknown;
  readonly name?: unknown;
  readonly arguments?: unknown;
}

interface MessageData {
  readonly id: string;
  readonly dispatchMessageId?: string | undefined;
  readonly supersedes?: readonly string[] | undefined;
}

interface ConversationData extends MessageData {
  readonly role: "assistant" | "user";
  readonly parts: readonly AgentStreamPart[];
  readonly model?: string | undefined;
}

interface TextsData extends MessageData {
  readonly texts: readonly string[];
  readonly heading?: string | undefined;
  readonly sender?: string | undefined;
  readonly jobs?: readonly AgentStreamBackgroundJob[] | undefined;
  readonly jobsTruncated?: true | undefined;
  readonly eventKind?: AgentStreamEventKind | undefined;
}

interface ResultData extends AgentStreamToolResultFields {
  readonly toolCallId: string;
  readonly toolName: string;
  readonly isError: boolean;
  readonly output: string;
}

type BodyKind = "conversation" | "tool-result" | "event" | "texts";

export interface RenderedBody {
  readonly kind: BodyKind;
  readonly plain: Uint8Array;
  readonly described?: Uint8Array | undefined;
  readonly overlayDelta: number;
  readonly calls: number;
  readonly pictures?: Uint8Array | undefined;
  readonly markers?: { readonly part?: true; readonly texts: readonly number[] } | undefined;
  readonly idFrom: "entry" | "card" | "none";
  readonly noteSource?: string | undefined;
}

export interface RowView {
  readonly body: RenderedBody;
  readonly at: number;
  readonly seq: number;
  readonly historyTie: string;
  readonly streaming: boolean;
}

export interface RowFacts {
  readonly key: string;
  readonly historyTie?: string;
  readonly dispatchMessageId: string | undefined;
  readonly supersedes: readonly string[];
  readonly cursorPrefix: string;
  readonly tools: AgentStreamToolFrames | undefined;
}

export type RenderSource =
  | { readonly kind: "message"; readonly message: ReadableMessage }
  | { readonly kind: "stored"; readonly body: RenderedBody };

function conversationFrame(
  body: ConversationData,
  { at, historyTie, seq, streaming }: Omit<RowView, "body">,
  conversationSeq: number | undefined,
  parts: readonly AgentStreamPart[],
  hasHistory: boolean,
  images: ListedImages
): RowFrame {
  const { dispatchMessageId, id, model, role, supersedes } = body;
  return {
    kind: "message",
    message: {
      at,
      id,
      ...(hasHistory && { historyTie }),
      parts,
      role,
      streaming,
      ...(dispatchMessageId !== undefined && { dispatchMessageId }),
      ...(model !== undefined && { model }),
      ...images,
    },
    ...(conversationSeq !== undefined && { conversationSeq }),
    ...(supersedes !== undefined && { supersedes }),
    seq,
    v: AGENT_STREAM_PROTOCOL,
  };
}

function resultFrame(
  body: ResultData,
  { at, seq }: Omit<RowView, "body">,
  conversationSeq: number | undefined,
  images: ListedImages
): RowFrame {
  const { endedAt, isError, output, status, toolCallId, toolName, view } = body;
  return {
    kind: "tool-result",
    result: {
      at,
      ...(status !== undefined && { status }),
      ...(endedAt !== undefined && { endedAt }),
      ...(view !== undefined && { view }),
      isError,
      output,
      toolCallId,
      toolName,
      ...images,
    },
    seq,
    ...(conversationSeq !== undefined && { conversationSeq }),
    v: AGENT_STREAM_PROTOCOL,
  };
}

function textsFrame(
  body: TextsData,
  { at, historyTie, seq }: Omit<RowView, "body">,
  conversationSeq: number | undefined,
  parts: readonly EventTextPart[],
  hasHistory: boolean,
  images: ListedImages,
  jobs?: {
    readonly backgroundJobs: readonly AgentStreamBackgroundJob[];
    readonly backgroundJobsTruncated?: true;
  }
): RowFrame {
  const { dispatchMessageId, eventKind, id, sender, supersedes } = body;
  return {
    kind: "message",
    message: {
      at,
      id,
      ...(dispatchMessageId !== undefined && { dispatchMessageId }),
      ...(hasHistory && { historyTie }),
      parts,
      role: "user",
      ...(sender !== undefined && { sender }),
      ...(eventKind !== undefined && { eventKind }),
      streaming: false,
      ...images,
      ...jobs,
    },
    seq,
    ...(conversationSeq !== undefined && { conversationSeq }),
    ...(supersedes !== undefined && { supersedes }),
    v: AGENT_STREAM_PROTOCOL,
  };
}

const suffix = AGENT_STREAM_TRUNCATION_SUFFIX;
const marker = { type: "text", text: suffix } as const;
const TEXT_PART_BYTES = jsonBytes({ text: "", type: "text" });
const TRUNCATION_BYTES = jsonBytes(suffix) - 2;
const BACKGROUND_JOBS_BYTES = jsonBytes({ backgroundJobs: [] }) - 1;
const BACKGROUND_JOBS_TRUNCATED_BYTES = jsonBytes({ backgroundJobsTruncated: true }) - 1;

function* eventTexts(content: unknown, origins?: number[]): Generator<string> {
  if (typeof content === "string") {
    if (content === "") return;
    origins?.push(-1);
    yield content;
    return;
  }
  if (!Array.isArray(content)) return;
  for (let index = 0; index < content.length; index += 1) {
    const raw: unknown = content[index];
    if (typeof raw !== "object" || raw === null) continue;
    const { text: words, type } = raw as HostPart;
    const text =
      type === "text" && typeof words === "string"
        ? words
        : blockPlaceholder(type === "image" ? "image" : "unknown");
    if (text === "") continue;
    origins?.push(index);
    yield text;
  }
}

function reachedParts(texts: Iterable<string>, origins: readonly number[]): number {
  let room = FRAME_LIMIT;
  for (const text of texts) {
    const { end, bytes } = jsonTextPrefix(text, room - TEXT_PART_BYTES);
    room -= TEXT_PART_BYTES + bytes;
    if (end < text.length || room < 0) return (origins.at(-1) ?? -1) + 1;
  }
  return Number.POSITIVE_INFINITY;
}

class TextWalk {
  readonly #texts: Iterator<string>;
  readonly #origins: readonly number[];
  readonly #seen: string[] = [];
  #done = false;

  constructor(texts: Iterable<string>, origins: readonly number[]) {
    this.#texts = texts[Symbol.iterator]();
    this.#origins = origins;
  }

  get empty(): boolean {
    return !this.#has(0);
  }

  *read(into: number[]): Generator<string> {
    for (let index = 0; this.#has(index); index += 1) {
      into.push(this.#origins[index] ?? -1);
      yield this.#seen[index] as string;
    }
  }

  #has(index: number): boolean {
    while (!this.#done && this.#seen.length <= index) {
      const step = this.#texts.next();
      if (step.done === true) this.#done = true;
      else this.#seen.push(step.value);
    }
    return index < this.#seen.length;
  }
}

export function hiddenMessage(message: ReadableMessage): boolean {
  if (message.host.knownHidden?.() === true) return true;
  return (
    message.role === "event" &&
    message.host.hiddenWhenEmpty === true &&
    eventTexts(message.host.content).next().done === true
  );
}

function outputText(content: unknown): { readonly output: string; readonly parts: number } {
  const reached = { parts: 0 };
  let output = "";
  let first = true;
  for (const piece of contentPieces(content, reached)) {
    const newline = first ? "" : "\n";
    output += newline + piece.slice(0, PAST_CAP_CHARS - output.length - newline.length);
    first = false;
    if (output.length >= PAST_CAP_CHARS) break;
  }
  return {
    output: capAgentStreamText(output, AGENT_STREAM_LIMITS.toolChars),
    parts: reached.parts,
  };
}

function fillEventParts(
  parts: EventTextPart[],
  texts: Iterable<string>,
  room: number,
  clip = true,
  clippedText = -1
): "whole" | "clipped" | "full" {
  let index = 0;
  for (const text of texts) {
    const overhead = TEXT_PART_BYTES + (parts.length === 0 ? 0 : 1);
    const { end, bytes } = jsonTextPrefix(text, room - overhead);
    if (index++ !== clippedText && room >= overhead && end === text.length) {
      parts.push({ text, type: "text" });
      room -= overhead + bytes;
      continue;
    }
    if (!clip) return "full";
    let source = text;
    let available = room - overhead - TRUNCATION_BYTES;
    while (available < 0) {
      const retained = parts.pop();
      if (retained === undefined) return "full";
      room += jsonBytes(retained) + (parts.length === 0 ? 0 : 1);
      source = retained.text;
      available = room - TEXT_PART_BYTES - (parts.length === 0 ? 0 : 1) - TRUNCATION_BYTES;
    }
    const prefix = jsonTextPrefix(source, available);
    parts.push({ text: source.slice(0, prefix.end) + suffix, type: "text" });
    return "clipped";
  }
  return "whole";
}

interface BackgroundJobs {
  readonly backgroundJobs: readonly AgentStreamBackgroundJob[];
  readonly backgroundJobsTruncated?: true;
}

function fitBackgroundJobs(
  jobs: Iterable<AgentStreamBackgroundJob>,
  budget: number,
  previouslyTruncated = false
): BackgroundJobs {
  const kept: AgentStreamBackgroundJob[] = [];
  let room = budget - BACKGROUND_JOBS_BYTES;
  let truncated = previouslyTruncated;
  for (const job of jobs) {
    const cost = jsonBytes(job) + (kept.length === 0 ? 0 : 1);
    if (cost > room) {
      truncated = true;
      break;
    }
    kept.push(job);
    room -= cost;
  }
  if (!truncated) return { backgroundJobs: kept };
  while (room < BACKGROUND_JOBS_TRUNCATED_BYTES) {
    const last = kept.pop();
    if (last === undefined) break;
    room += jsonBytes(last) + (kept.length === 0 ? 0 : 1);
  }
  return { backgroundJobs: kept, backgroundJobsTruncated: true };
}

const WIDE = -2.2250738585072014e-308;
const CLEARED_MAX = jsonBytes({
  kind: "conversation-cleared",
  seq: WIDE,
  v: AGENT_STREAM_PROTOCOL,
});
const STAMP = jsonBytes({ publishedAt: WIDE }) - 1;
export const DESCRIBED_LIMIT = AGENT_STREAM_LIMITS.historyBytes - JSON_ARRAY_BYTES;
export const FRAME_LIMIT = DESCRIBED_LIMIT - CLEARED_MAX - 1;
const DYNAMIC_MAX = jsonBytes({ startedAt: WIDE, status: "in_progress" }) - 1;
const WIDTH_SECRET = new Uint8Array(32);
const encoder = new TextEncoder();
const decoder = new TextDecoder();

type Plain = ConversationData | TextsData | ResultData;
type Overlay =
  | { readonly calls: readonly (AgentStreamToolCallDescription | null)[] }
  | { readonly result: AgentStreamToolResultFields };

export type RenderFailure = "unshowable" | "frame-size" | "reply-envelope" | "row-over-budget";
export type Rendered<Body = RenderedBody> =
  | { readonly kind: "body"; readonly body: Body }
  | { readonly kind: "hidden" }
  | { readonly kind: "unshowable"; readonly reason: "unshowable" | "frame-size" };

interface FrameBody {
  readonly kind: BodyKind;
  readonly data: Plain;
  readonly pictures: RenderedPictures;
  readonly described: Overlay | Uint8Array | undefined;
  readonly overlayDelta: number;
  readonly calls: number;
}

interface PreparedBody extends FrameBody {
  readonly described: Overlay | undefined;
  readonly markers: RenderedBody["markers"];
  readonly idFrom: RenderedBody["idFrom"];
  readonly noteSource: string | undefined;
}

interface RenderOptions {
  readonly picked?: (picture: PlannedPicture) => void;
}

const noFrame = { kind: "hidden" } as const;
const doesNotFit = { kind: "cut" } as const;
const unshowable = { kind: "unshowable", reason: "unshowable" } as const;
const badSize = { kind: "unshowable", reason: "frame-size" } as const;

function encode(value: unknown): Uint8Array {
  return encoder.encode(JSON.stringify(value));
}

function readPlain(body: RenderedBody): Plain {
  return JSON.parse(decoder.decode(body.plain)) as Plain;
}

export function storedMessageFacts(body: RenderedBody | undefined): {
  readonly dispatchMessageId?: string | undefined;
  readonly supersedes?: readonly string[] | undefined;
} {
  if (body === undefined || body.kind === "tool-result") return {};
  const { dispatchMessageId, supersedes } = readPlain(body) as MessageData;
  return { dispatchMessageId, supersedes };
}

export function storedPictures(body: RenderedBody | undefined): RenderedPictures {
  if (body?.pictures === undefined) return {};
  const { listed, omitted } = JSON.parse(decoder.decode(body.pictures)) as {
    listed: readonly PictureRef[];
    omitted: number;
  };
  return {
    ...(listed.length > 0 && { images: listed }),
    ...(omitted > 0 && { imagesOmitted: omitted }),
  };
}

function wideEnvelope(facts: RowFacts): Omit<RowView, "body"> {
  return {
    at: WIDE,
    seq: WIDE,
    historyTie: facts.historyTie ?? historyTie({ key: facts.key, at: WIDE }),
    streaming: false,
  };
}

function pictureWidth(
  pictures: RenderedPictures,
  envelope: Omit<RowView, "body">,
  prefix: string
): ListedImages {
  return mintPictures(
    pictures,
    envelope.historyTie,
    (tie, part, digest) => `${prefix}${imageCursor(WIDTH_SECRET, { tie, part, digest, offset: 0 })}`
  );
}

function* textsFrom({ heading, texts }: TextsData): Generator<string> {
  if (heading !== undefined) yield heading;
  yield* texts;
}

function bodyJobs(body: TextsData): BackgroundJobs | undefined {
  return body.jobs === undefined
    ? undefined
    : {
        backgroundJobs: body.jobs,
        ...(body.jobsTruncated === true && { backgroundJobsTruncated: true }),
      };
}

function withJobs(body: TextsData, jobs: BackgroundJobs | undefined): TextsData {
  return { ...body, jobs: jobs?.backgroundJobs, jobsTruncated: jobs?.backgroundJobsTruncated };
}

function partsForTexts(body: TextsData): EventTextPart[] {
  return Array.from(textsFrom(body), (text) => ({ text, type: "text" }));
}

function plainFrame(
  kind: BodyKind,
  plain: Plain,
  row: Omit<RowView, "body">,
  conversationSeq: number | undefined,
  pictures: ListedImages,
  hasHistory: boolean
): RowFrame {
  if (kind === "conversation") {
    const data = plain as ConversationData;
    return conversationFrame(data, row, conversationSeq, data.parts, hasHistory, pictures);
  }
  if (kind === "tool-result")
    return resultFrame(plain as ResultData, row, conversationSeq, pictures);
  const data = plain as TextsData;
  return textsFrame(
    data,
    row,
    conversationSeq,
    partsForTexts(data),
    hasHistory,
    pictures,
    bodyJobs(data)
  );
}

function numberedDescriptions(
  parts: readonly AgentStreamPart[],
  calls: readonly (AgentStreamToolCallDescription | null)[],
  add: (part: CallPart, fields: AgentStreamToolCallDescription) => AgentStreamPart
): AgentStreamPart[] {
  let call = 0;
  return parts.map((part) => (part.type === "tool-call" ? add(part, calls[call++] ?? {}) : part));
}

function wideDescribed(frame: RowFrame, overlay: Overlay): RowFrame {
  if (frame.kind === "tool-result" && "result" in overlay) {
    return { ...frame, result: { ...frame.result, ...overlay.result } };
  }
  if (frame.kind !== "message" || !("calls" in overlay)) return frame;
  const parts = numberedDescriptions(frame.message.parts, overlay.calls, (part, fields) => ({
    ...part,
    ...fields,
    status: fields.status ?? "in_progress",
    startedAt: WIDE,
  }));
  return { ...frame, message: { ...frame.message, parts } };
}

function staticGrowth(frame: RowFrame, overlay: Overlay): number {
  if ("result" in overlay) return jsonBytes(overlay.result) - 1;
  if (frame.kind !== "message") return 0;
  let extra = 0;
  for (const fields of overlay.calls) {
    if (fields !== null && Object.keys(fields).length > 0) extra += jsonBytes(fields) - 1;
  }
  return extra;
}

function prepareBody(
  kind: BodyKind,
  data: Plain,
  overlay: Overlay | undefined,
  pictures: RenderedPictures,
  facts: RowFacts,
  idFrom: RenderedBody["idFrom"],
  markers?: RenderedBody["markers"],
  noteSource?: string
): Rendered<PreparedBody> {
  const row = wideEnvelope(facts);
  const frame = plainFrame(
    kind,
    data,
    row,
    WIDE,
    pictureWidth(pictures, row, facts.cursorPrefix),
    true
  );
  const width = jsonBytes(frame) + STAMP;
  if (width > FRAME_LIMIT) return badSize;
  const calls =
    kind === "conversation"
      ? (data as ConversationData).parts.filter((part) => part.type === "tool-call").length
      : 0;
  const described =
    overlay !== undefined && jsonBytes(wideDescribed(frame, overlay)) + STAMP <= DESCRIBED_LIMIT
      ? overlay
      : undefined;
  return {
    kind: "body",
    body: {
      kind,
      data,
      pictures,
      described,
      overlayDelta: described === undefined ? 0 : staticGrowth(frame, described),
      calls,
      markers,
      idFrom,
      noteSource,
    },
  };
}

function encodeBody(rendered: Rendered<PreparedBody>): Rendered {
  if (rendered.kind !== "body") return rendered;
  const { kind, data, pictures, described, overlayDelta, calls, markers, idFrom, noteSource } =
    rendered.body;
  return {
    kind: "body",
    body: {
      kind,
      plain: encode(data),
      ...(described !== undefined && { described: encode(described) }),
      overlayDelta,
      calls,
      ...(pictures.images !== undefined || pictures.imagesOmitted !== undefined
        ? {
            pictures: encode({
              listed: pictures.images ?? [],
              omitted: pictures.imagesOmitted ?? 0,
            }),
          }
        : {}),
      ...(markers !== undefined && { markers }),
      idFrom,
      ...(noteSource !== undefined && { noteSource: copied(noteSource) }),
    },
  };
}

function storeBody(...args: Parameters<typeof prepareBody>): Rendered {
  return encodeBody(prepareBody(...args));
}

function emptyRoom(
  kind: BodyKind,
  body: Plain,
  facts: RowFacts,
  pictures: RenderedPictures = {}
): number {
  const row = wideEnvelope(facts);
  const frame = plainFrame(
    kind,
    body,
    row,
    WIDE,
    pictureWidth(pictures, row, facts.cursorPrefix),
    true
  );
  return FRAME_LIMIT - STAMP - jsonBytes(frame);
}

interface PartCandidate {
  readonly part: AgentStreamPart;
  readonly describe?: (tools: AgentStreamToolFrames) => AgentStreamToolCallDescription;
  readonly sourcePart?: number;
}

function partCandidate(raw: unknown, room: number): PartCandidate | "cut" | undefined {
  if (typeof raw !== "object" || raw === null) return undefined;
  const part = raw as HostPart;
  if (part.type === "text" && typeof part.text === "string") {
    return {
      part: { text: capAgentStreamText(part.text, AGENT_STREAM_LIMITS.partChars), type: "text" },
    };
  }
  if (part.type === "thinking" && typeof part.thinking === "string") {
    return {
      part: {
        text: capAgentStreamText(part.thinking, AGENT_STREAM_LIMITS.partChars),
        type: "reasoning",
      },
    };
  }
  if (part.type === "toolCall" && typeof part.id === "string") {
    const name = typeof part.name === "string" ? part.name : "tool";
    const id = part.id;
    if (id.length + name.length > room) return "cut";
    const args = part.arguments;
    const title = toolCallTitle(args);
    const empty = {
      argsText: "",
      toolCallId: id,
      toolName: name,
      type: "tool-call",
      ...(title !== undefined && { title }),
    } as const;
    if (jsonBytes(empty) > room) return "cut";
    return {
      part: { ...empty, argsText: boundedArguments(args) },
      describe: (tools) => describeCall(tools, { arguments: args, id, name }),
    };
  }
  return typeof part.type === "string"
    ? { part: { text: blockPlaceholder(part.type), type: "text" } }
    : undefined;
}

const MARKER_BYTES = jsonBytes(marker);

function fitParts(candidates: PartCandidate[], room: number, cut: boolean): boolean {
  let remaining = room;
  let fit = 0;
  for (const { part } of candidates) {
    const cost = jsonBytes(part) + (fit === 0 ? 0 : 1);
    if (cost > remaining) {
      cut = true;
      break;
    }
    remaining -= cost;
    fit += 1;
  }
  candidates.length = fit;
  if (!cut) return true;
  while (remaining < MARKER_BYTES + (candidates.length === 0 ? 0 : 1)) {
    const popped = candidates.pop();
    if (popped === undefined) return false;
    remaining += jsonBytes(popped.part) + (candidates.length === 0 ? 0 : 1);
  }
  candidates.push({ part: marker });
  return true;
}

function callOverlay(
  candidates: readonly PartCandidate[],
  tools: AgentStreamToolFrames | undefined,
  room: number
): Overlay | undefined {
  if (tools?.describer === undefined) return undefined;
  const calls: AgentStreamToolCallDescription[] = [];
  for (const { part, describe } of candidates) {
    if (part.type !== "tool-call") continue;
    const fields = describe?.(tools) ?? {};
    room -=
      jsonBytes({ ...part, ...fields, status: fields.status ?? "in_progress", startedAt: WIDE }) -
      jsonBytes(part);
    if (room < 0) return undefined;
    calls.push(fields);
  }
  return calls.length === 0 ? undefined : { calls };
}

function renderConversation(
  message: ReadableMessage,
  facts: RowFacts,
  content: unknown,
  options: RenderOptions
): Rendered<PreparedBody> {
  const body: ConversationData = {
    id: facts.key.slice(2),
    role: message.role === "assistant" ? "assistant" : "user",
    parts: [],
    ...(message.role === "assistant" && message.model !== undefined && { model: message.model }),
    ...(facts.dispatchMessageId !== undefined && { dispatchMessageId: facts.dispatchMessageId }),
    ...(facts.supersedes.length > 0 && { supersedes: facts.supersedes }),
  };
  const room = emptyRoom("conversation", body, facts);
  if (room < 0) return unshowable;
  const candidates: PartCandidate[] = [];
  let visited = 0;
  let available = room;
  let cut = false;
  const parts: readonly unknown[] =
    typeof content === "string"
      ? content === ""
        ? []
        : [{ text: content, type: "text" }]
      : Array.isArray(content)
        ? content
        : [];
  for (const raw of parts) {
    visited += 1;
    const candidate = partCandidate(raw, available);
    if (candidate === undefined) continue;
    if (candidate === "cut") {
      cut = true;
      break;
    }
    const cost = jsonBytes(candidate.part) + (candidates.length === 0 ? 0 : 1);
    if (cost > available) {
      cut = true;
      break;
    }
    available -= cost;
    candidates.push({ ...candidate, sourcePart: visited - 1 });
  }
  const planned: PlannedPicture[] = [];
  const scanned = scanPictures(
    content,
    undefined,
    options.picked === undefined ? undefined : (picture) => planned.push(picture),
    visited
  );
  if (!fitParts(candidates, emptyRoom("conversation", body, facts, scanned), cut))
    return unshowable;
  const kept = candidates.map(({ part }) => part);
  const positions = new Map(candidates.map(({ sourcePart }, index) => [sourcePart, index]));
  const retained = retainedPictures(scanned, (part) => positions.has(part));
  const listed = retained.images?.flatMap((picture) => {
    const framePart = positions.get(picture.part);
    return framePart === undefined ? [] : [{ ...picture, framePart }];
  });
  const pictures = { ...retained, ...(listed !== undefined && { images: listed }) };
  if (options.picked !== undefined) {
    const digests = new Set(pictures.images?.map(({ digest }) => digest));
    for (const picture of planned) if (digests.has(picture.digest)) options.picked(picture);
  }
  const descriptionRoom =
    emptyRoom("conversation", { ...body, parts: kept }, facts, pictures) +
    DESCRIBED_LIMIT -
    FRAME_LIMIT;
  return prepareBody(
    "conversation",
    { ...body, parts: kept },
    callOverlay(candidates, facts.tools, descriptionRoom),
    pictures,
    facts,
    "entry",
    kept.at(-1) === marker ? { part: true, texts: [] } : undefined
  );
}

function fitOutput(output: string, room: number): { output: string; cut: boolean } {
  const whole = jsonTextPrefix(output, room);
  if (whole.end === output.length) return { output, cut: false };
  if (room < TRUNCATION_BYTES) return { output: "", cut: true };
  const prefix = jsonTextPrefix(output, room - TRUNCATION_BYTES);
  return { output: output.slice(0, prefix.end) + suffix, cut: true };
}

function renderResult(
  { host, isError, toolName = "tool" }: ReadableMessage,
  toolCallId: string,
  content: unknown,
  facts: RowFacts,
  options: RenderOptions
): Rendered<PreparedBody> {
  if (toolCallId.length + toolName.length > FRAME_LIMIT) return unshowable;
  const outcome = {
    toolCallId,
    toolName,
    isError,
    content,
    details: host.details,
    timestamp: host.timestamp,
  };
  const joined = outputText(content);
  const pictures = scanPictures(content, outcome.details, options.picked, joined.parts);
  const body: ResultData = { toolCallId, toolName, isError, output: "" };
  const room = emptyRoom("tool-result", body, facts, pictures);
  if (room < 0) return unshowable;
  const { output, cut } = fitOutput(joined.output, room);
  const result = describedResult(facts.tools, outcome);
  return prepareBody(
    "tool-result",
    { ...body, output },
    Object.keys(result).length === 0 ? undefined : { result },
    pictures,
    facts,
    "none",
    cut ? { texts: [0] } : undefined
  );
}

function fenced(text: string, room: number): string {
  const { end } = jsonTextPrefix(text, room);
  const shown = text.slice(0, Math.min(text.length, end + 2));
  let longest = 2;
  for (const run of shown.matchAll(/`+/gu)) longest = Math.max(longest, run[0].length);
  const fence = "`".repeat(longest + 1);
  return `${fence}\n${shown}\n${fence}`;
}

function cardBlocks(
  content: unknown,
  limit: number,
  origins: number[]
): {
  readonly head: string | undefined;
  readonly headPart: number;
  readonly rest: Iterable<string>;
} {
  if (typeof content === "string") return { head: content, headPart: -1, rest: [] };
  if (!Array.isArray(content)) return { head: undefined, headPart: -1, rest: [] };
  const leading: { readonly text: string; readonly part: number }[] = [];
  let head: string | undefined;
  let index = 0;
  let room = limit;
  for (; index < content.length && room >= 0; index += 1) {
    const raw: unknown = content[index];
    if (typeof raw !== "object" || raw === null) continue;
    const { text: words, type } = raw as HostPart;
    if (type === "text" && typeof words === "string") {
      head = words;
      index += 1;
      break;
    }
    if (typeof type !== "string") continue;
    const text = blockPlaceholder(type);
    leading.push({ text, part: index });
    room -= jsonBytes(text) + TEXT_PART_BYTES;
  }
  const headPart = head === undefined ? -1 : index - 1;
  return {
    head,
    headPart,
    rest: (function* () {
      for (const { text, part } of leading) {
        origins.push(part);
        yield text;
      }
      for (; index < content.length; index += 1) {
        const raw: unknown = content[index];
        if (typeof raw !== "object" || raw === null) continue;
        const { text, type } = raw as HostPart;
        if (type === "text" && typeof text === "string") {
          origins.push(index);
          yield text;
        } else if (typeof type === "string") {
          origins.push(index);
          yield blockPlaceholder(type);
        }
      }
    })(),
  };
}

function* deliveredTexts(
  message: AgentStreamDeliveredMessage,
  rest: Iterable<string> = []
): Generator<string> {
  yield agentStreamDeliveredHeading(message.sender);
  yield message.body;
  yield* message.notes;
  yield* rest;
}

function noticeBytes(body: TextsData): number {
  if (body.texts.length === 0) return 0;
  const first = body.texts[0] ?? "";
  const bytes =
    body.texts.length === 1 && first.length < TRUNCATION_BYTES
      ? Math.min(jsonBytes(first) - 2, TRUNCATION_BYTES)
      : TRUNCATION_BYTES;
  return TEXT_PART_BYTES + 1 + bytes;
}

function textsFromParts(body: TextsData, parts: readonly EventTextPart[]): TextsData {
  return {
    ...body,
    ...(body.heading !== undefined && { heading: parts[0]?.text }),
    texts: parts.slice(body.heading === undefined ? 0 : 1).map(({ text }) => text),
  };
}

interface TextsFit {
  readonly noteSource?: string | undefined;
  readonly previouslyTruncated?: boolean | undefined;
  readonly clippedText?: number | undefined;
  readonly retain?: ((kept: number) => RenderedPictures) | undefined;
}

function fittedTexts(
  kind: "event" | "texts",
  data: TextsData,
  texts: Iterable<string>,
  jobs: Iterable<AgentStreamBackgroundJob> | undefined,
  pictures: RenderedPictures,
  facts: RowFacts,
  idFrom: RenderedBody["idFrom"],
  { noteSource, previouslyTruncated = false, clippedText, retain }: TextsFit = {}
): Rendered<PreparedBody> {
  let room = emptyRoom(
    kind,
    { ...data, texts: [], heading: undefined, jobs: undefined, jobsTruncated: undefined },
    facts,
    pictures
  );
  if (room < 0) return unshowable;
  const iterator = texts[Symbol.iterator]();
  const title = data.heading === undefined ? undefined : iterator.next();
  const first = title === undefined || jobs === undefined ? undefined : iterator.next();
  const second =
    first?.done === false &&
    typeof first.value === "string" &&
    first.value.length < TRUNCATION_BYTES
      ? iterator.next()
      : undefined;
  const read = (function* () {
    try {
      for (const step of [title, first, second]) {
        if (step !== undefined && !step.done) yield step.value;
      }
      for (let step = iterator.next(); !step.done; step = iterator.next()) yield step.value;
    } finally {
      iterator.return?.();
    }
  })();
  const reserved = data.heading === undefined ? 0 : jsonBytes({ text: data.heading, type: "text" });
  const notice =
    first?.done === false
      ? TEXT_PART_BYTES +
        1 +
        (second?.done === true
          ? Math.min(TRUNCATION_BYTES, jsonBytes(first.value) - 2)
          : TRUNCATION_BYTES)
      : 0;
  const fittedJobs =
    jobs === undefined
      ? undefined
      : fitBackgroundJobs(jobs, room - reserved - notice, previouslyTruncated);
  if (fittedJobs !== undefined) room -= jsonBytes(fittedJobs) - 1;
  const parts: EventTextPart[] = [];
  const fit = fillEventParts(parts, read, room, true, clippedText);
  if (fit === "full") return unshowable;
  return prepareBody(
    kind,
    withJobs(textsFromParts(data, parts), fittedJobs),
    undefined,
    retain?.(parts.length) ?? pictures,
    facts,
    idFrom,
    fit === "clipped" ? { texts: [parts.length - 1] } : undefined,
    noteSource
  );
}

function renderTexts(
  message: ReadableMessage,
  content: unknown,
  facts: RowFacts,
  options: RenderOptions
): Rendered<PreparedBody> {
  const { host, role } = message;
  const base = {
    id: facts.key.slice(2),
    texts: [],
    ...(facts.supersedes.length > 0 && { supersedes: facts.supersedes }),
  };
  const planned: PlannedPicture[] = [];
  const scan = (limit?: number): ScannedPictures =>
    scanPictures(
      content,
      undefined,
      options.picked === undefined ? undefined : (picture) => planned.push(picture),
      limit
    );
  const picked = (kept: RenderedPictures): RenderedPictures => {
    if (options.picked !== undefined) {
      const digests = new Set(kept.images?.map(({ digest }) => digest));
      for (const picture of planned) if (digests.has(picture.digest)) options.picked(picture);
    }
    return kept;
  };
  const origins: number[] = [];
  const retaining =
    (pictures: ScannedPictures) =>
    (kept: number): RenderedPictures => {
      const shown = new Set(origins.slice(0, kept));
      return picked(retainedPictures(pictures, (part) => shown.has(part)));
    };
  const reached: number[] = [];
  if (role === "event") {
    const heading = `${host.origin}${AGENT_STREAM_SOURCE_HEADING_SUFFIX}`;
    const eventKind = readAgentStreamEventKind(host.eventKind);
    const order: number[] = [];
    const walk = new TextWalk(eventTexts(content, order), order);
    if (host.hiddenWhenEmpty === true && walk.empty) return noFrame;
    origins.push(-1);
    const texts = (function* () {
      yield heading;
      yield* walk.read(origins);
    })();
    const pictures = scan(reachedParts(walk.read(reached), reached));
    return fittedTexts(
      "event",
      { ...base, heading, ...(eventKind !== undefined && { eventKind }) },
      texts,
      host.readBackgroundJobs?.(),
      pictures,
      facts,
      "none",
      {
        noteSource: typeof host.sourceEntryId === "string" ? host.sourceEntryId : undefined,
        retain: retaining(pictures),
      }
    );
  }
  if (message.delivered !== undefined) {
    const delivered = message.delivered;
    const pictures = scan();
    return fittedTexts(
      "texts",
      {
        ...base,
        dispatchMessageId: facts.dispatchMessageId,
        sender: delivered.sender,
      },
      deliveredTexts(delivered),
      undefined,
      pictures,
      facts,
      "entry",
      { retain: () => picked(pictures) }
    );
  }
  const order: number[] = [];
  const { head, headPart, rest } = cardBlocks(content, FRAME_LIMIT, order);
  const card = head === undefined ? undefined : agentStreamCard(head, CARD_HEAD_CAP);
  const cardId =
    card?.message === undefined ? undefined : storedFacts(host).details?.dispatchMessageId;
  const cardMessage = cardId === undefined ? undefined : card?.message;
  const walk = new TextWalk(
    (function* () {
      if (cardMessage !== undefined) {
        for (const text of deliveredTexts(cardMessage)) {
          order.push(-1);
          yield text;
        }
      } else if (head !== undefined) {
        order.push(headPart);
        yield formatAgentStreamPiCardText(card?.from, card?.words ?? fenced(head, FRAME_LIMIT));
      }
      yield* rest;
    })(),
    order
  );
  const pictures = scan(reachedParts(walk.read(reached), reached));
  const retain = retaining(pictures);
  const texts = walk.read(origins);
  if (cardMessage !== undefined && cardId !== undefined) {
    return fittedTexts(
      "texts",
      {
        ...base,
        dispatchMessageId: cardId,
        sender: cardMessage.sender,
      },
      texts,
      undefined,
      pictures,
      facts,
      "card",
      { retain }
    );
  }
  return fittedTexts("texts", base, texts, undefined, pictures, facts, "none", { retain });
}

function updateBody(body: RenderedBody, facts: RowFacts): Rendered {
  if (body.kind === "tool-result") return { kind: "body", body };
  const plain = readPlain(body) as ConversationData | TextsData;
  let data = {
    ...plain,
    ...(body.idFrom === "entry" && { dispatchMessageId: facts.dispatchMessageId }),
    supersedes: facts.supersedes.length === 0 ? undefined : facts.supersedes,
  };
  let pictures = storedPictures(body);
  const overlay =
    body.described === undefined
      ? undefined
      : (JSON.parse(decoder.decode(body.described)) as Overlay);
  let updated = storeBody(
    body.kind,
    data,
    overlay,
    pictures,
    facts,
    body.idFrom,
    body.markers,
    body.noteSource
  );
  if (updated.kind === "body") return updated;
  if (data.supersedes !== undefined) {
    const ids = data.supersedes;
    data = { ...data, supersedes: undefined };
    let room = emptyRoom(body.kind, data, facts, pictures) - (jsonBytes({ supersedes: [] }) - 1);
    let start = ids.length;
    while (start > 0 && room > 0) {
      const id = ids[start - 1];
      if (id === undefined || id.length > room) break;
      const cost = jsonBytes(id) + Number(start < ids.length);
      if (cost > room) break;
      room -= cost;
      start -= 1;
    }
    if (start < ids.length) data = { ...data, supersedes: ids.slice(start) };
    updated = storeBody(
      body.kind,
      data,
      overlay,
      pictures,
      facts,
      body.idFrom,
      body.markers,
      body.noteSource
    );
    if (updated.kind === "body") return updated;
  }
  if (body.kind === "conversation") {
    const conversation = data as ConversationData;
    const source = body.markers?.part ? conversation.parts.slice(0, -1) : conversation.parts;
    const { images = [], ...omitted } = pictures;
    const listedBefore = (count: number) =>
      images.filter(({ framePart }) => framePart === undefined || framePart < count);
    const rooms = new Map<number, number>();
    const roomFor = (count: number): number => {
      const listed = listedBefore(count);
      const known = rooms.get(listed.length);
      if (known !== undefined) return known;
      const room = emptyRoom("conversation", { ...conversation, parts: [] }, facts, {
        ...omitted,
        ...(listed.length > 0 && { images: listed }),
      });
      rooms.set(listed.length, room);
      return room;
    };
    let used = MARKER_BYTES;
    if (used > roomFor(0)) return unshowable;
    let kept = 0;
    for (const part of source) {
      const next = used + jsonBytes(part) + 1;
      if (next > roomFor(kept + 1)) break;
      used = next;
      kept += 1;
    }
    const parts = [...source.slice(0, kept), marker];
    const listed = listedBefore(kept);
    pictures = { ...omitted, ...(listed.length > 0 && { images: listed }) };
    const count = parts.filter(({ type }) => type === "tool-call").length;
    const described =
      overlay !== undefined && "calls" in overlay
        ? { calls: overlay.calls.slice(0, count) }
        : undefined;
    return storeBody(
      "conversation",
      { ...conversation, parts },
      described,
      pictures,
      facts,
      body.idFrom,
      { part: true, texts: [] },
      body.noteSource
    );
  }
  const texts = data as TextsData;
  const original = Array.from(textsFrom(texts), (text, index) =>
    body.markers?.texts.includes(index) ? text.slice(0, -suffix.length) : text
  );
  return encodeBody(
    fittedTexts(body.kind, texts, original, texts.jobs, pictures, facts, body.idFrom, {
      noteSource: body.noteSource,
      previouslyTruncated: texts.jobsTruncated,
      clippedText: body.markers?.texts.at(-1),
    })
  );
}

export function renderBody(
  source: RenderSource,
  facts: RowFacts,
  options: RenderOptions = {}
): Rendered {
  if (source.kind === "message") return encodeBody(renderMessage(source.message, facts, options));
  if (facts.key.length + (facts.dispatchMessageId?.length ?? 0) > FRAME_LIMIT) return unshowable;
  return updateBody(source.body, facts);
}

function renderMessage(
  message: ReadableMessage,
  facts: RowFacts,
  options: RenderOptions
): Rendered<PreparedBody> {
  if (facts.key.length + (facts.dispatchMessageId?.length ?? 0) > FRAME_LIMIT) return unshowable;
  if (message.host.knownHidden?.() === true) return noFrame;
  const content = message.host.content;
  if (message.role === "toolResult" && message.toolCallId !== undefined)
    return renderResult(message, message.toolCallId, content, facts, options);
  if (message.role === "event" || message.role === "custom" || message.delivered !== undefined)
    return renderTexts(message, content, facts, options);
  return renderConversation(message, facts, content, options);
}

function serialized(frame: RowFrame): Serialized {
  const json = JSON.stringify(frame);
  return { frame, json, bytes: Buffer.byteLength(json) };
}

export function stamped(frame: Serialized, publishedAt: number): Serialized {
  const stamp = `,"publishedAt":${JSON.stringify(publishedAt)}}`;
  return {
    frame: { ...frame.frame, publishedAt },
    json: frame.json.slice(0, -1) + stamp,
    bytes: frame.bytes + Buffer.byteLength(stamp) - 1,
  };
}

function usablePictures(
  pictures: RenderedPictures,
  row: Omit<RowView, "body">,
  presentation: FramePresentation
): ListedImages {
  const available = presentation.pictureAvailable;
  if (available === undefined || pictures.images === undefined || presentation.images === undefined)
    return mintPictures(pictures, row.historyTie, presentation.images);
  const images: PictureRef[] = [];
  let imagesOmitted = pictures.imagesOmitted ?? 0;
  for (const [index, picture] of pictures.images.entries()) {
    if (available(picture.digest, index)) images.push(picture);
    else imagesOmitted += 1;
  }
  return mintPictures(
    {
      ...(images.length > 0 && { images }),
      ...(imagesOmitted > 0 && { imagesOmitted }),
    },
    row.historyTie,
    presentation.images
  );
}

function fittedTextFrame(
  data: TextsData,
  row: Omit<RowView, "body">,
  conversationSeq: number | undefined,
  images: ListedImages,
  presentation: FramePresentation
): RowFrame | "cut" | undefined {
  const {
    after = 0,
    cleared,
    hasHistory = false,
    page,
    byteLimit,
    remainingBytes,
    publishedAt,
  } = presentation;
  const jobs = row.seq > after ? bodyJobs(data) : undefined;
  const limit =
    byteLimit ??
    DESCRIBED_LIMIT -
      (cleared === undefined || (page === "earlier" && jobs !== undefined)
        ? 0
        : jsonBytes(cleared) + 1);
  const blank = textsFrame(data, row, conversationSeq, [], hasHistory, {});
  const size = jsonBytes(blank);
  let listed = images;
  if (size + imageListingBytes(listed) > limit) listed = countedImages(images);
  const base = size + imageListingBytes(listed);
  const parts = partsForTexts(data);
  if (jobs === undefined && base + partsSize(parts) <= limit) {
    return textsFrame(data, row, conversationSeq, parts, hasHistory, listed);
  }
  if (jobs !== undefined) {
    const emptyWithPictures = base;
    if (remainingBytes !== undefined && emptyWithPictures + partsSize(parts) > remainingBytes)
      return "cut";
    const preserveWhole =
      publishedAt !== undefined || (page === "replay" && limit < DESCRIBED_LIMIT);
    if (
      preserveWhole &&
      emptyWithPictures + (jsonBytes(jobs) - 1) + partsSize(parts) <= DESCRIBED_LIMIT
    )
      return textsFrame(data, row, conversationSeq, parts, hasHistory, listed, jobs);
    const stampBytes = publishedAt === undefined ? 0 : jsonBytes({ publishedAt }) - 1;
    const titleBytes =
      data.heading === undefined ? 0 : jsonBytes({ text: data.heading, type: "text" });
    const room = limit - emptyWithPictures - stampBytes - titleBytes - noticeBytes(data);
    if (byteLimit !== undefined && room < BACKGROUND_JOBS_BYTES) return "cut";
    const fitted = fitBackgroundJobs(jobs.backgroundJobs, room, jobs.backgroundJobsTruncated);
    const jobBytes = jsonBytes(fitted) - 1;
    if (byteLimit !== undefined && jobBytes > room) return "cut";
    const next: EventTextPart[] = [];
    if (
      fillEventParts(next, textsFrom(data), limit - emptyWithPictures - stampBytes - jobBytes) ===
      "full"
    )
      return undefined;
    return textsFrame(data, row, conversationSeq, next, hasHistory, listed, fitted);
  }
  const next: EventTextPart[] = [];
  if (fillEventParts(next, textsFrom(data), limit - base) === "full") return undefined;
  return textsFrame(data, row, conversationSeq, next, hasHistory, listed);
}

function partsSize(parts: readonly AgentStreamPart[]): number {
  return jsonBytes(parts) - JSON_ARRAY_BYTES;
}

function imageListingBytes(listed: ListedImages): number {
  return listed.images === undefined && listed.imagesOmitted === undefined
    ? 0
    : jsonBytes(listed) - 1;
}

export function frameOf(row: RowView, presentation: FramePresentation): FrameResult {
  const { body } = row;
  return frameFrom(
    {
      kind: body.kind,
      data: readPlain(body),
      pictures: storedPictures(body),
      described: body.described,
      overlayDelta: body.overlayDelta,
      calls: body.calls,
    },
    row,
    presentation
  );
}

export function renderPageFrame(
  message: ReadableMessage,
  facts: RowFacts,
  row: Omit<RowView, "body">,
  presentation: FramePresentation
): FrameResult | Extract<Rendered, { kind: "unshowable" }> {
  const rendered = renderMessage(message, { ...facts, historyTie: row.historyTie }, {});
  return rendered.kind === "body" ? frameFrom(rendered.body, row, presentation) : rendered;
}

function frameFrom(
  body: FrameBody,
  row: Omit<RowView, "body">,
  presentation: FramePresentation
): FrameResult {
  const { data } = body;
  const { cleared, hasHistory = false, tools } = presentation;
  const conversationSeq = row.seq === AGENT_STREAM_TRANSCRIPT_SEQ ? undefined : cleared?.seq;
  const images = usablePictures(body.pictures, row, presentation);
  if (body.kind === "event" || body.kind === "texts") {
    const frame = fittedTextFrame(data as TextsData, row, conversationSeq, images, presentation);
    return frame === undefined
      ? noFrame
      : frame === "cut"
        ? doesNotFit
        : { kind: "frame", plain: serialized(frame) };
  }
  const plain = serialized(plainFrame(body.kind, data, row, conversationSeq, images, hasHistory));
  const fields = body.described;
  if (fields === undefined) return { kind: "frame", plain };
  const described: DescribedFrame = {
    maxGrowth: body.overlayDelta + body.calls * DYNAMIC_MAX,
    serialize: () => {
      const overlay =
        fields instanceof Uint8Array ? (JSON.parse(decoder.decode(fields)) as Overlay) : fields;
      if (body.kind === "tool-result" && "result" in overlay) {
        return serialized(
          resultFrame({ ...(data as ResultData), ...overlay.result }, row, conversationSeq, images)
        );
      }
      if ("calls" in overlay) {
        const conversation = data as ConversationData;
        const parts = numberedDescriptions(conversation.parts, overlay.calls, (part, fields) => ({
          ...part,
          ...describedProgress(tools, part.toolCallId, fields),
        }));
        return serialized(
          conversationFrame(conversation, row, conversationSeq, parts, hasHistory, images)
        );
      }
      return plain;
    },
  };
  return { kind: "frame", plain, described };
}

export function bodyCallsTool(body: RenderedBody | undefined, id: string): boolean {
  if (body === undefined || body.calls === 0) return false;
  const bytes = Buffer.from(body.plain.buffer, body.plain.byteOffset, body.plain.byteLength);
  return bytes.includes(`,"toolCallId":${JSON.stringify(id)},"toolName":`);
}
