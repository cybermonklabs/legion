import { createHmac, timingSafeEqual } from "node:crypto";
import {
  AGENT_STREAM_HISTORY_CURSOR_BYTES,
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_PROTOCOL,
  type AgentStreamImage,
  type AgentStreamImagePiece,
} from "@legion/contracts";

const IMAGE_CURSOR_MARK = "~";
const BLOB_REFERENCE = "blob:";
const PIECE_SLACK_BYTES = 1024;
const IMAGE_PIECE_CHARS =
  Math.floor((AGENT_STREAM_LIMITS.historyBytes - PIECE_SLACK_BYTES) / 4) * 4;
const encoder = new TextEncoder();

export interface ImagePlace {
  readonly key: string;
  readonly part: number;
  readonly offset: number;
}

export type MintImageCursor = (key: string, part: number, chars: number) => string | undefined;

export interface ListedImages {
  readonly images?: readonly AgentStreamImage[];
  readonly imagesOmitted?: number;
}

function sign(secret: Uint8Array, body: string): string {
  return createHmac("sha256", secret).update(body).digest("base64url");
}

function cursorBody({ key, offset, part }: ImagePlace): string {
  return `${IMAGE_CURSOR_MARK}${offset}:${JSON.stringify([key, part])}`;
}

export function imageCursor(
  secret: Uint8Array,
  place: ImagePlace,
  chars: number
): string | undefined {
  const widest = cursorBody({ ...place, offset: chars });
  if (
    encoder.encode(`${widest}.${sign(secret, widest)}`).length > AGENT_STREAM_HISTORY_CURSOR_BYTES
  ) {
    return undefined;
  }
  const body = cursorBody(place);
  return `${body}.${sign(secret, body)}`;
}

export function isImageCursor(before: string): boolean {
  return before.startsWith(IMAGE_CURSOR_MARK);
}

export function readImageCursor(secret: Uint8Array, before: string): ImagePlace | undefined {
  const end = before.lastIndexOf(".");
  const separator = before.indexOf(":");
  if (!isImageCursor(before) || end === -1 || separator === -1 || separator > end) return undefined;
  const body = before.slice(0, end);
  const expected = Buffer.from(sign(secret, body));
  const received = Buffer.from(before.slice(end + 1));
  if (expected.length !== received.length || !timingSafeEqual(expected, received)) return undefined;
  const offset = Number(body.slice(IMAGE_CURSOR_MARK.length, separator));
  const place: unknown = JSON.parse(body.slice(separator + 1));
  if (!Array.isArray(place)) return undefined;
  const [key, part]: unknown[] = place;
  return typeof key === "string" && Number.isSafeInteger(part) && typeof part === "number"
    ? { key, offset, part }
    : undefined;
}

function isImagePart(raw: unknown): raw is { readonly type: "image" } {
  return typeof raw === "object" && raw !== null && "type" in raw && raw.type === "image";
}

function inlineImage(raw: unknown): { readonly data: string; readonly mimeType: string } | null {
  if (!isImagePart(raw) || !("data" in raw) || !("mimeType" in raw)) return null;
  const { data, mimeType } = raw;
  return typeof data === "string" &&
    typeof mimeType === "string" &&
    mimeType !== "" &&
    !data.startsWith(BLOB_REFERENCE)
    ? { data, mimeType }
    : null;
}

export function imageData(content: unknown, part: number): string | undefined {
  return Array.isArray(content) ? inlineImage(content[part])?.data : undefined;
}

export function listImages(
  content: unknown,
  key: string,
  mint: MintImageCursor | undefined
): ListedImages {
  if (!Array.isArray(content)) return {};
  const images: AgentStreamImage[] = [];
  let omitted = 0;
  content.forEach((raw: unknown, part) => {
    if (!isImagePart(raw)) return;
    const inline = inlineImage(raw);
    const cursor =
      inline === null || images.length === AGENT_STREAM_LIMITS.images
        ? undefined
        : mint?.(key, part, inline.data.length);
    if (inline === null || cursor === undefined) {
      omitted += 1;
      return;
    }
    images.push({
      bytes: Buffer.byteLength(inline.data, "base64"),
      cursor,
      mimeType: inline.mimeType,
    });
  });
  return {
    ...(images.length > 0 && { images }),
    ...(omitted > 0 && { imagesOmitted: omitted }),
  };
}

export function imagePiece(
  sessionID: string,
  data: string,
  { offset }: ImagePlace,
  mintNext: (offset: number) => string | undefined
): AgentStreamImagePiece | undefined {
  if (!Number.isSafeInteger(offset) || offset < 0 || offset > data.length || offset % 4 !== 0) {
    return undefined;
  }
  const end = Math.min(data.length, offset + IMAGE_PIECE_CHARS);
  const next = end < data.length ? mintNext(end) : undefined;
  if (end < data.length && next === undefined) return undefined;
  return {
    frames: [],
    image: { data: data.slice(offset, end), ...(next !== undefined && { next }) },
    kind: "history",
    session_id: sessionID,
    v: AGENT_STREAM_PROTOCOL,
  };
}
