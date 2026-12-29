import { createHash } from "node:crypto";
import {
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_PROTOCOL,
  type AgentStreamImage,
  type AgentStreamImagePiece,
} from "@legion/contracts";
import { signedCursor, signedCursorBody } from "./agent-stream-history";

const IMAGE_CURSOR_MARK = "~";
const BLOB_REFERENCE = "blob:";
const PIECE_SLACK_BYTES = 1024;
const IMAGE_PIECE_CHARS =
  Math.floor((AGENT_STREAM_LIMITS.historyBytes - PIECE_SLACK_BYTES) / 4) * 4;

export interface ImagePlace {
  readonly tie: string;
  readonly part: number;
  readonly digest: string;
  readonly offset: number;
}

export type MintImageCursor = (tie: string, part: number, digest: string) => string;

interface CheckedData {
  readonly data: string;
  digest?: string;
}

interface ImageCheck {
  readonly source: string;
  readonly checked: CheckedData | undefined;
}

const checks = new WeakMap<object, ImageCheck>();

export interface ListedImages {
  readonly images?: readonly AgentStreamImage[];
  readonly imagesOmitted?: number;
}

export function imageDigest(data: string): string {
  return createHash("sha256").update(data).digest("base64url");
}

function cursorBody({ digest, offset, part, tie }: ImagePlace): string {
  return `${IMAGE_CURSOR_MARK}${offset}:${JSON.stringify([tie, part, digest])}`;
}

export function imageCursor(secret: Uint8Array, place: ImagePlace): string {
  return signedCursor(secret, cursorBody(place));
}

export function isImageCursor(before: string): boolean {
  return before.startsWith(IMAGE_CURSOR_MARK);
}

export function readImageCursor(secret: Uint8Array, before: string): ImagePlace | undefined {
  if (!isImageCursor(before)) return undefined;
  const body = signedCursorBody(secret, before);
  const separator = body?.indexOf(":") ?? -1;
  if (body === undefined || separator === -1) return undefined;
  const offset = Number(body.slice(IMAGE_CURSOR_MARK.length, separator));
  const place: unknown = JSON.parse(body.slice(separator + 1));
  if (!Array.isArray(place)) return undefined;
  const [tie, part, digest]: unknown[] = place;
  return typeof tie === "string" &&
    typeof digest === "string" &&
    typeof part === "number" &&
    Number.isSafeInteger(part)
    ? { digest, offset, part, tie }
    : undefined;
}

function isImagePart(raw: unknown): raw is { readonly type: "image"; readonly data: string } {
  return (
    typeof raw === "object" &&
    raw !== null &&
    "type" in raw &&
    raw.type === "image" &&
    "data" in raw &&
    typeof raw.data === "string" &&
    raw.data !== ""
  );
}

function paddedBase64(data: string): string | undefined {
  const padded = Buffer.from(data, "base64").toString("base64");
  if (padded === data) return data;
  return padded !== "" &&
    padded.replace(/=+$/u, "") === data.replace(/\s/gu, "").replace(/=+$/u, "")
    ? padded
    : undefined;
}

function checkedData(raw: { readonly data: string }): CheckedData | undefined {
  const known = checks.get(raw);
  if (known?.source === raw.data) return known.checked;
  const data = paddedBase64(raw.data);
  const checked = data === undefined ? undefined : { data };
  checks.set(raw, { checked, source: raw.data });
  return checked;
}

function digestOf(checked: CheckedData): string {
  checked.digest ??= imageDigest(checked.data);
  return checked.digest;
}

function inlineImage(
  raw: unknown
): { readonly checked: CheckedData; readonly mimeType: string } | null {
  if (!isImagePart(raw) || !("mimeType" in raw)) return null;
  const { mimeType } = raw;
  if (
    typeof mimeType !== "string" ||
    mimeType === "" ||
    mimeType.length > AGENT_STREAM_LIMITS.imageTypeChars ||
    raw.data.startsWith(BLOB_REFERENCE)
  ) {
    return null;
  }
  const checked = checkedData(raw);
  return checked === undefined ? null : { checked, mimeType };
}

function dataOf(raw: unknown, digest: string): string | undefined {
  const checked = inlineImage(raw)?.checked;
  return checked !== undefined && digestOf(checked) === digest ? checked.data : undefined;
}

const detailParts = new WeakMap<readonly unknown[], readonly unknown[]>();
const rowParts = new WeakMap<object, readonly unknown[] | undefined>();

function payloadPart(raw: unknown): unknown {
  if (isImagePart(raw) || typeof raw !== "object" || raw === null) return raw;
  const { data, mimeType } = raw as { readonly data?: unknown; readonly mimeType?: unknown };
  return typeof data === "string" && typeof mimeType === "string"
    ? { data, mimeType, type: "image" }
    : raw;
}

function listedImages(details: unknown): readonly unknown[] | undefined {
  if (typeof details !== "object" || details === null || !("images" in details)) return undefined;
  const listed: unknown = details.images;
  return Array.isArray(listed) && listed.length > 0 ? listed : undefined;
}

function dispatchedDetails(details: unknown): unknown {
  if (typeof details !== "object" || details === null || !("xdev" in details)) return undefined;
  const device: unknown = details.xdev;
  return typeof device === "object" && device !== null && "inner" in device
    ? device.inner
    : undefined;
}

function detailImages(details: unknown): readonly unknown[] | undefined {
  const listed = listedImages(details) ?? listedImages(dispatchedDetails(details));
  if (listed === undefined) return undefined;
  let parts = detailParts.get(listed);
  if (parts === undefined) {
    parts = listed.map(payloadPart);
    detailParts.set(listed, parts);
  }
  return parts;
}

function madeImages(host: object): readonly unknown[] | undefined {
  if (rowParts.has(host)) return rowParts.get(host);
  const made = detailImages("details" in host ? host.details : undefined);
  rowParts.set(host, made);
  return made;
}

export function rowImages(host: unknown, content: unknown): unknown {
  if (typeof host !== "object" || host === null) return content;
  const made = madeImages(host);
  if (made === undefined) return content;
  return Array.isArray(content) ? [...content, ...made] : [...made];
}

export function imageData(
  content: unknown,
  { digest, part }: Pick<ImagePlace, "digest" | "part">
): string | undefined {
  if (!Array.isArray(content)) return undefined;
  const placed = dataOf(content[part], digest);
  if (placed !== undefined) return placed;
  for (const [index, raw] of content.entries()) {
    const moved = index === part ? undefined : dataOf(raw, digest);
    if (moved !== undefined) return moved;
  }
  return undefined;
}

export function listImages(
  content: unknown,
  tie: string,
  mint: MintImageCursor | undefined
): ListedImages {
  if (!Array.isArray(content)) return {};
  const images: AgentStreamImage[] = [];
  let omitted = 0;
  content.forEach((raw: unknown, part) => {
    if (!isImagePart(raw)) return;
    const inline = images.length === AGENT_STREAM_LIMITS.images ? null : inlineImage(raw);
    const cursor = inline === null ? undefined : mint?.(tie, part, digestOf(inline.checked));
    if (inline === null || cursor === undefined) {
      omitted += 1;
      return;
    }
    images.push({
      bytes: Buffer.byteLength(inline.checked.data, "base64"),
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
  mintNext: (offset: number) => string
): AgentStreamImagePiece | undefined {
  if (!Number.isSafeInteger(offset) || offset < 0 || offset > data.length || offset % 4 !== 0) {
    return undefined;
  }
  const end = Math.min(data.length, offset + IMAGE_PIECE_CHARS);
  const next = end < data.length ? mintNext(end) : undefined;
  return {
    frames: [],
    image: { data: data.slice(offset, end), ...(next !== undefined && { next }) },
    kind: "history",
    session_id: sessionID,
    v: AGENT_STREAM_PROTOCOL,
  };
}
