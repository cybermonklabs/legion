import { createHash } from "node:crypto";
import {
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_PROTOCOL,
  type AgentStreamImage,
  type AgentStreamImagePiece,
} from "@legion/contracts";
import { copied, ITEM_BYTES, textBytes } from "./agent-stream-held";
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

interface MadePicture {
  readonly bytes: number;
  readonly digest: string;
  readonly index: number;
  readonly mimeType: string;
}

interface MadePictures {
  readonly pictures: readonly MadePicture[];
  readonly omitted: number;
}

const detailParts = new WeakMap<readonly unknown[], readonly unknown[]>();
const madeRows = new WeakMap<object, MadePictures | undefined>();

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

function summarised(parts: readonly unknown[]): MadePictures {
  const pictures: MadePicture[] = [];
  let omitted = 0;
  parts.forEach((raw, index) => {
    if (!isImagePart(raw)) return;
    const inline = pictures.length === AGENT_STREAM_LIMITS.images ? null : inlineImage(raw);
    if (inline === null) {
      omitted += 1;
      return;
    }
    pictures.push({
      bytes: Buffer.byteLength(inline.checked.data, "base64"),
      digest: digestOf(inline.checked),
      index,
      mimeType: inline.mimeType,
    });
  });
  return { omitted, pictures };
}

function madePictures(host: object): MadePictures | undefined {
  if (madeRows.has(host)) return madeRows.get(host);
  const parts = detailImages("details" in host ? host.details : undefined);
  const made = parts === undefined ? undefined : summarised(parts);
  madeRows.set(host, made);
  return made;
}

export function recordsPictures(host: object): boolean {
  return detailImages("details" in host ? host.details : undefined) !== undefined;
}

export function rowImages(host: unknown, content: unknown): unknown {
  if (typeof host !== "object" || host === null) return content;
  const made = detailImages("details" in host ? host.details : undefined);
  if (made === undefined) return content;
  return Array.isArray(content) ? [...content, ...made] : [...made];
}

export function rowImageData(
  host: object,
  place: Pick<ImagePlace, "digest" | "part">
): string | undefined {
  return imageData(rowImages(host, "content" in host ? host.content : undefined), place);
}

function withMade(
  made: MadePictures,
  base: number,
  tie: string,
  mint: MintImageCursor | undefined,
  listed: ListedImages
): ListedImages {
  const images: AgentStreamImage[] = [...(listed.images ?? [])];
  let omitted = (listed.imagesOmitted ?? 0) + made.omitted;
  for (const picture of made.pictures) {
    const cursor =
      images.length === AGENT_STREAM_LIMITS.images
        ? undefined
        : mint?.(tie, base + picture.index, picture.digest);
    if (cursor === undefined) {
      omitted += 1;
      continue;
    }
    images.push({ bytes: picture.bytes, cursor, mimeType: picture.mimeType });
  }
  return {
    ...(images.length > 0 && { images }),
    ...(omitted > 0 && { imagesOmitted: omitted }),
  };
}

export function countedImages(listed: ListedImages): ListedImages {
  const counted = (listed.images?.length ?? 0) + (listed.imagesOmitted ?? 0);
  return counted === 0 ? {} : { imagesOmitted: counted };
}

export function listRowImages(
  host: unknown,
  content: unknown,
  tie: string,
  mint: MintImageCursor | undefined
): ListedImages {
  const listed = listImages(content, tie, mint);
  const row = typeof host === "object" && host !== null ? host : undefined;
  const made = row === undefined ? undefined : madePictures(row);
  if (made === undefined) return listed;
  return withMade(made, Array.isArray(content) ? content.length : 0, tie, mint, listed);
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

export interface HeldPicture {
  readonly bytes: number;
  readonly digest: string;
  readonly mimeType: string;
  readonly part: number;
}

export interface HeldPictures {
  readonly others: number;
  readonly shown: readonly HeldPicture[];
}

const NO_PICTURES: HeldPictures = { others: 0, shown: [] };

export function heldPictures(content: unknown): HeldPictures {
  if (!Array.isArray(content)) return NO_PICTURES;
  const shown: HeldPicture[] = [];
  let others = 0;
  content.forEach((raw: unknown, part) => {
    if (!isImagePart(raw)) return;
    const inline = shown.length === AGENT_STREAM_LIMITS.images ? null : inlineImage(raw);
    if (inline === null) {
      others += 1;
      return;
    }
    shown.push({
      bytes: Buffer.byteLength(inline.checked.data, "base64"),
      digest: digestOf(inline.checked),
      mimeType: copied(inline.mimeType),
      part,
    });
  });
  return shown.length === 0 && others === 0 ? NO_PICTURES : { others, shown };
}

export function heldPicturesBytes({ shown }: HeldPictures): number {
  let bytes = shown.length === 0 ? 0 : ITEM_BYTES;
  for (const { digest, mimeType } of shown) bytes += textBytes(digest) + textBytes(mimeType);
  return bytes;
}

export function listHeldPictures(
  { others, shown }: HeldPictures,
  tie: string,
  mint: MintImageCursor | undefined
): ListedImages {
  if (mint === undefined) {
    const omitted = shown.length + others;
    return omitted > 0 ? { imagesOmitted: omitted } : {};
  }
  const images = shown.map(({ bytes, digest, mimeType, part }) => ({
    bytes,
    cursor: mint(tie, part, digest),
    mimeType,
  }));
  return {
    ...(images.length > 0 && { images }),
    ...(others > 0 && { imagesOmitted: others }),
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
