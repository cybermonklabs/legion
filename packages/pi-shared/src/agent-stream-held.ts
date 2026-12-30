import {
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_TRUNCATION_SUFFIX,
  type AgentStreamPart,
  blockPlaceholder,
  capAgentStreamText,
} from "@legion/contracts";
import type { AgentStreamBackgroundJob } from "@legion/contracts/agent-stream";
import { JSON_ARRAY_BYTES, jsonBytes } from "./agent-stream-history";
import type { HeldPictures } from "./agent-stream-images";
import { toolCallTitle } from "./agent-stream-tool-title";
import type {
  AgentStreamToolCall,
  AgentStreamToolCallFields,
  AgentStreamToolResultFields,
} from "./agent-stream-tools";

export const AGENT_STREAM_RING_BYTES = 8 * AGENT_STREAM_LIMITS.historyBytes;

export const ITEM_BYTES = 128;
const CHAR_BYTES = 2;
const PAST_CAP_CHARS = AGENT_STREAM_LIMITS.toolChars + AGENT_STREAM_TRUNCATION_SUFFIX.length + 1;

interface HeldBase {
  readonly bytes: number;
  readonly pictures: HeldPictures;
  readonly source: WeakRef<object> | undefined;
}

export interface HeldConversation extends HeldBase {
  readonly kind: "conversation";
  readonly described: boolean;
  readonly model: string | undefined;
  readonly parts: readonly AgentStreamPart[];
  readonly role: "assistant" | "user";
}

export interface HeldEvent extends HeldBase {
  readonly kind: "event";
  readonly readBackgroundJobs: (() => readonly AgentStreamBackgroundJob[]) | undefined;
  readonly texts: readonly string[];
}

export interface HeldTexts extends HeldBase {
  readonly kind: "texts";
  readonly cardMessageId: string | undefined;
  readonly sender: string | undefined;
  readonly texts: readonly string[];
}

export interface HeldToolResult extends HeldBase {
  readonly kind: "tool-result";
  readonly described: AgentStreamToolResultFields;
  readonly isError: boolean;
  readonly output: string;
  readonly toolCallId: string;
  readonly toolName: string;
}

export type HeldRow = HeldConversation | HeldEvent | HeldTexts | HeldToolResult;

export function copied(text: string): string {
  return text === "" ? "" : Buffer.from(text, "utf16le").toString("utf16le");
}

export function textBytes(text: string | undefined): number {
  return text === undefined ? 0 : ITEM_BYTES + CHAR_BYTES * text.length;
}

export function textsBytes(texts: readonly string[]): number {
  let bytes = ITEM_BYTES;
  for (const text of texts) bytes += textBytes(text);
  return bytes;
}

export function treeBytes(value: object): number {
  return Object.keys(value).length === 0 ? 0 : ITEM_BYTES + 2 * CHAR_BYTES * jsonBytes(value);
}

export function copiedTree<T extends object>(value: T): T {
  return Object.keys(value).length === 0 ? value : (JSON.parse(JSON.stringify(value)) as T);
}

export function partsBytes(parts: readonly AgentStreamPart[]): number {
  let bytes = ITEM_BYTES;
  for (const part of parts) {
    if (part.type !== "tool-call") {
      bytes += textBytes(part.text);
      continue;
    }
    const { argsText, kind, status, title, toolCallId, toolName, view } = part;
    bytes +=
      ITEM_BYTES +
      textBytes(argsText) +
      textBytes(toolCallId) +
      textBytes(toolName) +
      textBytes(title) +
      textBytes(kind) +
      textBytes(status) +
      (view === undefined ? 0 : treeBytes(view));
  }
  return bytes;
}

export const TEXT_PART_BYTES = jsonBytes({ text: "", type: "text" });

function jsonCharacterBytes(code: number): number {
  if (code > 0xffff) return 4;
  if (code >= 0xd800 && code <= 0xdfff) return 6;
  if (code >= 0x800) return 3;
  if (code >= 0x80) return 2;
  if (code === 0x22 || code === 0x5c) return 2;
  if (code >= 0x20) return 1;
  return code === 8 || code === 9 || code === 10 || code === 12 || code === 13 ? 2 : 6;
}

export function jsonTextPrefix(text: string, room: number): { end: number; bytes: number } {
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

function pastEnd(text: string, end: number): number {
  let past = Math.min(text.length, end + 2);
  const code = text.charCodeAt(past - 1);
  if (past < text.length && code >= 0xd800 && code <= 0xdbff) past += 1;
  return past;
}

export function shownTexts(texts: Iterable<string>, room: number): string[] {
  const kept: string[] = [];
  for (const text of texts) {
    const overhead = TEXT_PART_BYTES + (kept.length === 0 ? 0 : 1);
    const { end, bytes } = jsonTextPrefix(text, room - overhead);
    if (room >= overhead && end === text.length) {
      kept.push(copied(text));
      room -= overhead + bytes;
      continue;
    }
    kept.push(copied(text.slice(0, pastEnd(text, end))));
    break;
  }
  return kept;
}

export function renderArguments(value: unknown): string {
  if (value === undefined || value === null) return "";
  const { toolChars } = AGENT_STREAM_LIMITS;
  let written = 0;
  try {
    return (
      JSON.stringify(
        value,
        function (this: unknown, key: string, raw: unknown) {
          if (written >= PAST_CAP_CHARS) return undefined;
          const shown = typeof raw === "string" ? capAgentStreamText(raw, toolChars) : raw;
          if (shown !== undefined && typeof shown !== "function" && typeof shown !== "symbol") {
            const keyChars = Array.isArray(this) ? 0 : key.length;
            written += keyChars + (typeof shown === "string" ? shown.length + 2 : 1);
          }
          return shown;
        },
        2
      ) ?? ""
    );
  } catch {
    return "[unserialisable arguments]";
  }
}

interface HostPart {
  readonly type?: unknown;
  readonly text?: unknown;
  readonly thinking?: unknown;
  readonly id?: unknown;
  readonly name?: unknown;
  readonly arguments?: unknown;
}

export type CallDescriber = (
  stored: object,
  call: AgentStreamToolCall
) => AgentStreamToolCallFields;

interface RenderedPart {
  readonly part: AgentStreamPart;
  readonly raw: HostPart;
}

function renderPart(raw: unknown): RenderedPart | undefined {
  if (typeof raw !== "object" || raw === null) return undefined;
  const { partChars, toolChars } = AGENT_STREAM_LIMITS;
  const part = raw as HostPart;
  if (part.type === "text" && typeof part.text === "string") {
    return { part: { text: capAgentStreamText(part.text, partChars), type: "text" }, raw: part };
  }
  if (part.type === "thinking" && typeof part.thinking === "string") {
    return {
      part: { text: capAgentStreamText(part.thinking, partChars), type: "reasoning" },
      raw: part,
    };
  }
  if (part.type === "toolCall" && typeof part.id === "string") {
    const title = toolCallTitle(part.arguments);
    return {
      part: {
        argsText: capAgentStreamText(renderArguments(part.arguments), toolChars),
        toolCallId: part.id,
        toolName: typeof part.name === "string" ? part.name : "tool",
        type: "tool-call",
        ...(title === undefined ? {} : { title }),
      },
      raw: part,
    };
  }
  return typeof part.type === "string"
    ? { part: { text: blockPlaceholder(part.type), type: "text" }, raw: part }
    : undefined;
}

function* renderedSources(content: unknown): Generator<RenderedPart> {
  if (typeof content === "string") {
    if (content !== "") {
      const text = capAgentStreamText(content, AGENT_STREAM_LIMITS.partChars);
      yield { part: { text, type: "text" }, raw: {} };
    }
    return;
  }
  if (!Array.isArray(content)) return;
  for (const raw of content) {
    const rendered = renderPart(raw);
    if (rendered !== undefined) yield rendered;
  }
}

function describedPart(
  { part, raw }: RenderedPart,
  describe: CallDescriber | undefined
): AgentStreamPart {
  if (describe === undefined || part.type !== "tool-call") return part;
  return {
    ...part,
    ...describe(raw, { arguments: raw.arguments, id: part.toolCallId, name: part.toolName }),
  };
}

export function* renderedParts(
  content: unknown,
  describe?: CallDescriber
): Generator<AgentStreamPart> {
  for (const rendered of renderedSources(content)) yield describedPart(rendered, describe);
}

function copiedPart(part: AgentStreamPart): AgentStreamPart {
  if (part.type !== "tool-call") return { text: copied(part.text), type: part.type };
  const { argsText, kind, status, title, toolCallId, toolName, view } = part;
  return {
    argsText: copied(argsText),
    toolCallId: copied(toolCallId),
    toolName: copied(toolName),
    type: "tool-call",
    ...(title === undefined ? {} : { title: copied(title) }),
    ...(kind === undefined ? {} : { kind }),
    ...(status === undefined ? {} : { status }),
    ...(view === undefined ? {} : { view: copiedTree(view) }),
  };
}

export function shownParts(
  content: unknown,
  emptyBytes: number,
  describe?: CallDescriber
): { readonly parts: AgentStreamPart[]; readonly whole: boolean } {
  const limit = AGENT_STREAM_LIMITS.historyBytes - emptyBytes;
  const marker = { text: AGENT_STREAM_TRUNCATION_SUFFIX, type: "text" } as const;
  const kept: RenderedPart[] = [];
  let whole = JSON_ARRAY_BYTES;
  let marked = JSON_ARRAY_BYTES + jsonBytes(marker);
  let prefix: number | undefined;
  for (const rendered of renderedSources(content)) {
    const bytes = jsonBytes(rendered.part);
    if (prefix === undefined) {
      if (marked + 1 + bytes > limit) prefix = kept.length;
      else marked += 1 + bytes;
    }
    const separator = kept.length === 0 ? 0 : 1;
    if (whole + separator + bytes > limit) {
      const parts = kept.slice(0, prefix ?? kept.length).map(({ part }) => copiedPart(part));
      parts.push(marker);
      return { parts, whole: false };
    }
    whole += separator + bytes;
    kept.push(rendered);
  }
  return {
    parts: kept.map((rendered) => copiedPart(describedPart(rendered, describe))),
    whole: true,
  };
}

export function shownOutput(content: unknown): string {
  const { toolChars } = AGENT_STREAM_LIMITS;
  if (typeof content === "string") return copied(capAgentStreamText(content, toolChars));
  if (!Array.isArray(content)) return "";
  const pieces: string[] = [];
  let length = 0;
  for (const raw of content) {
    if (length >= PAST_CAP_CHARS) break;
    if (typeof raw !== "object" || raw === null) continue;
    const text: unknown = "text" in raw ? raw.text : undefined;
    const type: unknown = "type" in raw ? raw.type : undefined;
    const piece =
      typeof text === "string"
        ? text
        : typeof type === "string"
          ? blockPlaceholder(type)
          : undefined;
    if (piece === undefined) continue;
    const kept = piece.length > PAST_CAP_CHARS ? piece.slice(0, PAST_CAP_CHARS) : piece;
    length += (pieces.length === 0 ? 0 : 1) + kept.length;
    pieces.push(kept);
  }
  return copied(capAgentStreamText(pieces.join("\n"), toolChars));
}
