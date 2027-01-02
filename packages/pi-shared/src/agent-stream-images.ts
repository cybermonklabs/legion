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
const SIZE_DIGEST = "size:";
const PIECE_SLACK_BYTES = 1024;
const IMAGE_PIECE_CHARS =
  Math.floor((AGENT_STREAM_LIMITS.historyBytes - PIECE_SLACK_BYTES) / 4) * 4;
const OMITTED_IMAGE = { omitted: true, type: "image" } as const;
const NO_IMAGE = { type: "image" } as const;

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

function writesTheSameBytes(data: string, padded: string): boolean {
  let end = padded.length;
  while (padded[end - 1] === "=") end -= 1;
  let at = 0;
  for (let index = 0; index < data.length; index += 1) {
    const char = data.charAt(index);
    if (char === (at < end ? padded[at] : "=")) at += 1;
    else if (char.trim() !== "") return false;
  }
  return at >= end;
}

function paddedBase64(data: string): string | undefined {
  const padded = Buffer.from(data, "base64").toString("base64");
  if (padded === data) return data;
  return padded !== "" && writesTheSameBytes(data, padded) ? padded : undefined;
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

function byteCount(checked: CheckedData): number {
  return Buffer.byteLength(checked.data, "base64");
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

export type SizedImage =
  | { readonly type: "image"; readonly mimeType: string; readonly bytes: number }
  | typeof OMITTED_IMAGE
  | typeof NO_IMAGE;

export function sizedImage(raw: unknown): SizedImage {
  const inline = inlineImage(raw);
  const sized =
    inline === null
      ? recordedPicture(raw)
      : { bytes: byteCount(inline.checked), mimeType: inline.mimeType };
  if (sized === undefined) return pictureOf(raw, 0) === null ? OMITTED_IMAGE : NO_IMAGE;
  return { bytes: sized.bytes, mimeType: structuredClone(sized.mimeType), type: "image" };
}

function dataOf(raw: unknown, digest: string): string | undefined {
  const checked = inlineImage(raw)?.checked;
  if (checked === undefined) return undefined;
  const found = digest.startsWith(SIZE_DIGEST)
    ? `${SIZE_DIGEST}${byteCount(checked)}`
    : digestOf(checked);
  return found === digest ? checked.data : undefined;
}

interface Picture {
  readonly bytes: number;
  readonly digest: string;
  readonly mimeType: string;
}

function recordedPicture(raw: unknown): Picture | undefined {
  if (typeof raw !== "object" || raw === null || "data" in raw) return undefined;
  const { bytes, mimeType, type } = raw as {
    readonly bytes?: unknown;
    readonly mimeType?: unknown;
    readonly type?: unknown;
  };
  return type === "image" &&
    typeof bytes === "number" &&
    Number.isSafeInteger(bytes) &&
    bytes >= 0 &&
    typeof mimeType === "string" &&
    mimeType !== "" &&
    mimeType.length <= AGENT_STREAM_LIMITS.imageTypeChars
    ? { bytes, digest: `${SIZE_DIGEST}${bytes}`, mimeType }
    : undefined;
}

function isOmittedImage(raw: unknown): boolean {
  const { omitted, type } = (raw ?? {}) as { readonly omitted?: unknown; readonly type?: unknown };
  return type === "image" && omitted === true;
}

function pictureOf(raw: unknown, listed: number): Picture | null | undefined {
  const recorded = recordedPicture(raw);
  if (recorded === undefined && !isImagePart(raw) && !isOmittedImage(raw)) return undefined;
  if (listed === AGENT_STREAM_LIMITS.images) return null;
  if (recorded !== undefined) return recorded;
  const inline = inlineImage(raw);
  return inline === null
    ? null
    : {
        bytes: byteCount(inline.checked),
        digest: digestOf(inline.checked),
        mimeType: inline.mimeType,
      };
}

interface MadePicture extends Picture {
  readonly index: number;
}

interface MadePictures {
  readonly pictures: readonly MadePicture[];
  readonly omitted: number;
}

const detailParts = new WeakMap<readonly unknown[], readonly unknown[]>();
const madeRows = new WeakMap<object, MadePictures | undefined>();
const hostRows = new WeakMap<object, WeakRef<object>>();
const describedRows = new WeakMap<object, MadePictures>();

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
    const picture = pictureOf(raw, pictures.length);
    if (picture === undefined) return;
    if (picture === null) {
      omitted += 1;
      return;
    }
    pictures.push({ ...picture, index });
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

function withoutImages(details: unknown): unknown {
  if (typeof details !== "object" || details === null) return details;
  const { images, ...rest } = details as { readonly images?: unknown; readonly xdev?: object };
  const kept = listedImages(details) === undefined ? details : rest;
  const inner = dispatchedDetails(details);
  if (inner === undefined) return kept;
  return { ...kept, xdev: { ...rest.xdev, inner: withoutImages(inner) } };
}

function keptRow<Host extends object>(host: Host, field: string, value: unknown): Host {
  const kept: Record<string, unknown> = {};
  for (const name of Object.keys(host)) {
    kept[name] = name === field ? value : Reflect.get(host, name);
  }
  hostRows.set(kept, new WeakRef(host));
  return kept as Host;
}

export function withoutMadePictures<Host extends object>(host: Host): Host {
  const details: unknown = "details" in host ? host.details : undefined;
  const parts = detailImages(details);
  if (parts === undefined) return host;
  const kept = keptRow(host, "details", withoutImages(details));
  madeRows.set(kept, summarised(parts));
  return kept;
}

export function withoutCardPictures<Host extends object>(host: Host): Host {
  const content: unknown = "content" in host ? host.content : undefined;
  if (!Array.isArray(content) || !content.some(isImagePart)) return host;
  const kept = keptRow(
    host,
    "content",
    content.map((raw: unknown) => (isImagePart(raw) ? { type: "image" } : raw))
  );
  describeImages(kept, content);
  return kept;
}

export function describeImages(host: object, content: unknown): void {
  if (!Array.isArray(content)) return;
  const made = summarised(content);
  if (made.pictures.length > 0 || made.omitted > 0) describedRows.set(host, made);
}

export function rowImages(host: unknown, content: unknown): unknown {
  if (typeof host !== "object" || host === null) return content;
  const made = detailImages("details" in host ? host.details : undefined);
  if (made === undefined) return content;
  return Array.isArray(content) ? [...content, ...made] : [...made];
}

export function heldImageData(
  kept: object,
  place: Pick<ImagePlace, "digest" | "part">
): string | undefined {
  const host = hostRows.get(kept)?.deref() ?? kept;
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

export function listEventImages(
  host: unknown,
  content: unknown,
  tie: string,
  mint: MintImageCursor | undefined
): ListedImages {
  const row = typeof host === "object" && host !== null ? host : undefined;
  const described = row === undefined ? undefined : describedRows.get(row);
  return described === undefined
    ? listImages(content, tie, mint)
    : withMade(described, 0, tie, mint, {});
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
  if (placed !== undefined || digest.startsWith(SIZE_DIGEST)) return placed;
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
    const picture = pictureOf(raw, images.length);
    if (picture === undefined) return;
    const cursor = picture === null ? undefined : mint?.(tie, part, picture.digest);
    if (picture === null || cursor === undefined) {
      omitted += 1;
      return;
    }
    images.push({ bytes: picture.bytes, cursor, mimeType: picture.mimeType });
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
