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
const DETAIL_IMAGE_SLOTS = 2 * AGENT_STREAM_LIMITS.images;
export const PICTURE_HOLD_COUNT = 2 * AGENT_STREAM_LIMITS.images;
export const PICTURE_HOLD_BYTES = 12 * AGENT_STREAM_LIMITS.historyBytes;
const PICTURE_NORMALIZE_CHARS = (PICTURE_HOLD_BYTES / 3) * 4;
const PICTURE_ENTRY_BYTES = 512;
const PICTURE_OWNER_BYTES = 64;
const OMITTED_IMAGE = Symbol();

export interface ImagePlace {
  readonly tie: string;
  readonly part: number;
  readonly digest: string;
  readonly offset: number;
}

export type MintImageCursor = (tie: string, part: number, digest: string) => string;

export interface ListedImages {
  readonly images?: readonly AgentStreamImage[];
  readonly imagesOmitted?: number;
}

export interface PictureRef {
  readonly bytes: number;
  readonly digest: string;
  readonly mimeType: string;
  readonly part: number;
  readonly framePart?: number;
}

export interface PlannedPicture {
  readonly i: number;
  readonly digest: string;
  readonly data: string;
  readonly decoded: number;
}

export interface RenderedPictures {
  readonly images?: readonly PictureRef[];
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

function canonicalBase64Bytes(data: string): number | undefined {
  if (data.length === 0 || data.length % 4 !== 0 || !/^[A-Za-z0-9+/]+={0,2}$/u.test(data)) {
    return undefined;
  }
  const bytes = (data.length / 4) * 3;
  if (data.endsWith("==")) {
    return "AQgw".includes(data.charAt(data.length - 3)) ? bytes - 2 : undefined;
  }
  if (data.endsWith("=")) {
    return "AEIMQUYcgkosw048".includes(data.charAt(data.length - 2)) ? bytes - 1 : undefined;
  }
  return bytes;
}

function paddedBase64(data: string): { data: string; bytes: number } | undefined {
  const bytes = canonicalBase64Bytes(data);
  if (bytes !== undefined) return { data, bytes };
  if (data.length > PICTURE_NORMALIZE_CHARS) {
    let encodedChars = 0;
    for (const char of data) {
      if (!/\s/u.test(char) && ++encodedChars > PICTURE_NORMALIZE_CHARS) return undefined;
    }
  }
  const compact = data.replace(/\s/gu, "");
  const padded = Buffer.from(compact, "base64").toString("base64");
  if (padded === "" || padded.replace(/=+$/u, "") !== compact.replace(/=+$/u, "")) {
    return undefined;
  }
  const padding = padded.endsWith("==") ? 2 : padded.endsWith("=") ? 1 : 0;
  return { data: padded, bytes: (padded.length / 4) * 3 - padding };
}

interface ImageInput {
  readonly type?: unknown;
  readonly data?: unknown;
  readonly mimeType?: unknown;
}

interface InlineImage {
  readonly bytes: number;
  readonly data: string;
  readonly mimeType: string;
}

function inlineImage(
  raw: unknown,
  payload: boolean,
  list: boolean
): InlineImage | typeof OMITTED_IMAGE | undefined {
  if (typeof raw !== "object" || raw === null) return undefined;
  const part = raw as ImageInput;
  const typed = part.type === "image";
  if (!typed && !payload) return undefined;
  const { data } = part;
  if (typeof data !== "string" || data === "") return undefined;
  if (typed && !list) return OMITTED_IMAGE;
  const { mimeType } = part;
  if (typeof mimeType !== "string") return typed ? OMITTED_IMAGE : undefined;
  if (
    !list ||
    mimeType === "" ||
    mimeType.length > AGENT_STREAM_LIMITS.imageTypeChars ||
    data.startsWith(BLOB_REFERENCE)
  ) {
    return OMITTED_IMAGE;
  }
  const normalized = paddedBase64(data);
  return normalized === undefined
    ? OMITTED_IMAGE
    : { bytes: normalized.bytes, data: normalized.data, mimeType };
}

function listedImages(details: unknown): readonly unknown[] | undefined {
  if (typeof details !== "object" || details === null || !("images" in details)) return undefined;
  const listed = details.images;
  return Array.isArray(listed) && listed.length > 0 ? listed : undefined;
}

function detailImages(details: unknown): readonly unknown[] | undefined {
  const direct = listedImages(details);
  if (direct !== undefined) return direct;
  if (typeof details !== "object" || details === null || !("xdev" in details)) return undefined;
  const device = details.xdev;
  return typeof device === "object" && device !== null && "inner" in device
    ? listedImages(device.inner)
    : undefined;
}

export interface ScannedPictures extends RenderedPictures {
  readonly omittedParts: readonly number[];
}

export function scanPictures(
  content: unknown,
  details: unknown,
  picked?: (picture: PlannedPicture) => void,
  contentLimit = Infinity
): ScannedPictures {
  const images: PictureRef[] = [];
  const omittedParts: number[] = [];
  let omitted = 0;
  const scan = (parts: readonly unknown[], end: number, base: number, payload: boolean) => {
    for (let index = 0; index < end; index += 1) {
      const inline = inlineImage(parts[index], payload, images.length < AGENT_STREAM_LIMITS.images);
      if (inline === undefined) continue;
      if (inline === OMITTED_IMAGE) {
        omitted += 1;
        omittedParts.push(base + index);
        continue;
      }
      const picture: PictureRef = {
        bytes: inline.bytes,
        digest: imageDigest(inline.data),
        mimeType: Buffer.from(inline.mimeType, "utf16le").toString("utf16le"),
        part: base + index,
      };
      images.push(picture);
      picked?.({
        i: images.length - 1,
        digest: picture.digest,
        data: inline.data,
        decoded: inline.bytes,
      });
    }
  };
  const parts: readonly unknown[] | undefined = Array.isArray(content) ? content : undefined;
  const contentLength = parts?.length ?? 0;
  if (parts !== undefined) scan(parts, Math.min(contentLength, contentLimit), 0, false);
  const payload = detailImages(details);
  if (payload !== undefined) {
    const length = payload.length;
    const end = Math.min(length, DETAIL_IMAGE_SLOTS);
    scan(payload, end, contentLength, true);
    omitted += length - end;
  }
  return {
    ...(images.length > 0 && { images }),
    ...(omitted > 0 && { imagesOmitted: omitted }),
    omittedParts,
  };
}

export function retainedPictures(
  { images, omittedParts }: ScannedPictures,
  shown: (part: number) => boolean
): RenderedPictures {
  const listed = images?.filter(({ part }) => shown(part)) ?? [];
  const omitted = omittedParts.filter(shown).length;
  return {
    ...(listed.length > 0 && { images: listed }),
    ...(omitted > 0 && { imagesOmitted: omitted }),
  };
}

export function countedImages(listed: ListedImages): ListedImages {
  const counted = (listed.images?.length ?? 0) + (listed.imagesOmitted ?? 0);
  return counted === 0 ? {} : { imagesOmitted: counted };
}

export function mintPictures(
  { images, imagesOmitted }: RenderedPictures,
  tie: string,
  mint: MintImageCursor | undefined
): ListedImages {
  if (mint === undefined) {
    const count = (images?.length ?? 0) + (imagesOmitted ?? 0);
    return count === 0 ? {} : { imagesOmitted: count };
  }
  const listed: AgentStreamImage[] = [];
  for (const { bytes, digest, mimeType, part } of images ?? []) {
    listed.push({ bytes, cursor: mint(tie, part, digest), mimeType });
  }
  return {
    ...(images !== undefined && { images: listed }),
    ...(imagesOmitted !== undefined && { imagesOmitted }),
  };
}

function dataOf(raw: unknown, payload: boolean, digest: string): string | undefined {
  const inline = inlineImage(raw, payload, true);
  return inline !== undefined && inline !== OMITTED_IMAGE && imageDigest(inline.data) === digest
    ? inline.data
    : undefined;
}

function movedImageData(
  parts: readonly unknown[] | undefined,
  payload: boolean,
  part: number,
  digest: string
): string | undefined {
  if (parts === undefined) return undefined;
  const length = parts.length;
  for (let index = 0; index < length; index += 1) {
    if (index === part) continue;
    const moved = dataOf(parts[index], payload, digest);
    if (moved !== undefined) return moved;
  }
  return undefined;
}

export function rowImageData(
  host: object,
  { digest, part }: Pick<ImagePlace, "digest" | "part">
): string | undefined {
  const content = "content" in host ? host.content : undefined;
  const parts: readonly unknown[] | undefined = Array.isArray(content) ? content : undefined;
  const contentLength = parts?.length ?? 0;
  if (parts !== undefined && part >= 0 && part < contentLength) {
    const placed = dataOf(parts[part], false, digest);
    if (placed !== undefined) return placed;
  }
  const payload =
    "role" in host && host.role === "toolResult" && "details" in host
      ? detailImages(host.details)
      : undefined;
  const detailPart = part - contentLength;
  if (payload !== undefined && detailPart >= 0 && detailPart < payload.length) {
    const placed = dataOf(payload[detailPart], true, digest);
    if (placed !== undefined) return placed;
  }
  return (
    movedImageData(parts, false, part, digest) ?? movedImageData(payload, true, detailPart, digest)
  );
}

interface HeldPicture {
  readonly data: Buffer;
  readonly owners: Set<object>;
}

export class PictureHold {
  readonly #pictures = new Map<string, HeldPicture>();
  readonly #maxEntries: number;
  readonly #maxBytes: number;
  #bytes = 0;

  constructor({ entries = PICTURE_HOLD_COUNT, bytes = PICTURE_HOLD_BYTES } = {}) {
    if (
      !Number.isSafeInteger(entries) ||
      entries < 0 ||
      !Number.isSafeInteger(bytes) ||
      bytes < 0
    ) {
      throw new RangeError("Invalid picture hold limits");
    }
    this.#maxEntries = entries;
    this.#maxBytes = bytes;
  }

  admit(
    owner: object,
    digest: string,
    data: string,
    bytes: number,
    evict = true
  ): "held" | "skipped" {
    if (this.#maxEntries === 0 || bytes > this.#maxBytes) return "skipped";

    const existing = this.#pictures.get(digest);
    if (existing !== undefined) {
      existing.owners.add(owner);
      return "held";
    }
    if (!evict && (this.#pictures.size >= this.#maxEntries || this.#bytes + bytes > this.#maxBytes))
      return "skipped";
    const victims: Array<[string, HeldPicture]> = [];
    let count = this.#pictures.size;
    let used = this.#bytes;
    for (const entry of this.#pictures) {
      if (count < this.#maxEntries && used + bytes <= this.#maxBytes) break;
      if (entry[1].owners.has(owner)) continue;
      victims.push(entry);
      count -= 1;
      used -= entry[1].data.length;
    }
    if (count >= this.#maxEntries || used + bytes > this.#maxBytes) return "skipped";
    for (const [oldDigest, picture] of victims) this.#drop(oldDigest, picture);
    const owned = Buffer.alloc(bytes);
    if (owned.write(data, "base64") !== bytes) return "skipped";
    this.#pictures.set(digest, { data: owned, owners: new Set([owner]) });
    this.#bytes += bytes;
    return "held";
  }

  release(owner: object, digest?: string): void {
    for (const [key, picture] of this.#pictures) {
      if (digest !== undefined && digest !== key) continue;
      if (picture.owners.delete(owner) && picture.owners.size === 0) this.#drop(key, picture);
    }
  }

  owns(owner: object, digest: string): boolean {
    return this.#pictures.get(digest)?.owners.has(owner) ?? false;
  }

  holds(digest: string): boolean {
    return this.#pictures.has(digest);
  }

  read(digest: string): string | undefined {
    return this.#pictures.get(digest)?.data.toString("base64");
  }

  clear(): void {
    this.#pictures.clear();
    this.#bytes = 0;
  }

  retained(): { entries: number; bytes: number; owners: number; charge: number } {
    const entries = this.#pictures.size;
    const bytes = this.#bytes;
    let owners = 0;
    for (const picture of this.#pictures.values()) owners += picture.owners.size;
    const charge = bytes + entries * PICTURE_ENTRY_BYTES + owners * PICTURE_OWNER_BYTES;
    return { entries, bytes, owners, charge };
  }

  #drop(digest: string, picture: HeldPicture): void {
    this.#pictures.delete(digest);
    this.#bytes -= picture.data.length;
  }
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
