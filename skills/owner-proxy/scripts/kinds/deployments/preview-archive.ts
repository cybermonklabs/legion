import { inflateRawSync } from "node:zlib";

const maxTextBytes = 2 * 1024 * 1024;
const maxArchiveBytes = maxTextBytes + 128 * 1024;
const endSignature = 0x06054b50;
const centralSignature = 0x02014b50;
const localSignature = 0x04034b50;
const descriptorSignature = 0x08074b50;

export class UnreadablePreviewText extends Error {
  constructor(options?: ErrorOptions) {
    super("preview is not readable text", options);
  }
}

function check(condition: unknown): asserts condition {
  if (!condition) throw new Error("preview artifact must be a single, intact ZIP text file");
}

function endOfDirectory(bytes: Buffer): number {
  for (let i = bytes.length - 22; i >= Math.max(0, bytes.length - 65557); i--) {
    if (
      bytes.readUInt32LE(i) === endSignature &&
      i + 22 + bytes.readUInt16LE(i + 20) === bytes.length
    )
      return i;
  }
  throw new Error("preview artifact has no ZIP directory");
}

export async function boundedPreviewArchive(response: Response): Promise<Buffer> {
  const reader = response.body?.getReader();
  if (!reader) throw new Error("preview artifact has no content");
  const chunks: Buffer[] = [];
  let size = 0;
  try {
    while (true) {
      const { done, value } = await reader.read();
      if (done) return Buffer.concat(chunks, size);
      size += value.length;
      if (size > maxArchiveBytes) {
        await reader.cancel();
        throw new Error("preview artifact exceeds the archive size limit");
      }
      chunks.push(Buffer.from(value));
    }
  } finally {
    reader.releaseLock();
  }
}

export function decodePreviewArchive(bytes: Buffer): string {
  check(bytes.length <= maxArchiveBytes);
  const end = endOfDirectory(bytes);
  check(
    bytes.readUInt32LE(end + 4) === 0 &&
      bytes.readUInt16LE(end + 8) === 1 &&
      bytes.readUInt16LE(end + 10) === 1
  );
  const entriesLength = bytes.readUInt32LE(end + 12);
  const directory = bytes.readUInt32LE(end + 16);
  check(directory >= 30 && directory + entriesLength === end && entriesLength >= 46);
  check(bytes.readUInt32LE(directory) === centralSignature);
  const flags = bytes.readUInt16LE(directory + 8);
  const method = bytes.readUInt16LE(directory + 10);
  const crc = bytes.readUInt32LE(directory + 16);
  const compressedSize = bytes.readUInt32LE(directory + 20);
  const size = bytes.readUInt32LE(directory + 24);
  const nameSize = bytes.readUInt16LE(directory + 28);
  const extraSize = bytes.readUInt16LE(directory + 30);
  const commentSize = bytes.readUInt16LE(directory + 32);
  const mode = bytes.readUInt32LE(directory + 38) >>> 16;
  check(
    !(flags & ~0x80e) &&
      (method === 0 || method === 8) &&
      compressedSize <= maxArchiveBytes &&
      size <= maxTextBytes
  );
  check(bytes.readUInt16LE(directory + 34) === 0 && bytes.readUInt32LE(directory + 42) === 0);
  check(nameSize > 0 && 46 + nameSize + extraSize + commentSize === entriesLength);
  const utf8 = new TextDecoder("utf-8", { fatal: true });
  const nameBytes = bytes.subarray(directory + 46, directory + 46 + nameSize);
  const name = utf8.decode(nameBytes);
  check(!(mode & 0xf000) || (mode & 0xf000) === 0x8000);
  check(!(bytes.readUInt8(directory + 38) & 0x10));
  for (const character of name) {
    const code = character.charCodeAt(0);
    check(code >= 32 && code !== 127 && character !== ":" && character !== "\\");
  }
  check(name.split("/").every((part) => part && part !== "." && part !== ".."));

  check(
    bytes.readUInt32LE(0) === localSignature &&
      bytes.readUInt16LE(6) === flags &&
      bytes.readUInt16LE(8) === method &&
      bytes.readUInt16LE(26) === nameSize
  );
  const data = 30 + nameSize + bytes.readUInt16LE(28);
  const dataEnd = data + compressedSize;
  check(dataEnd <= directory && bytes.subarray(30, 30 + nameSize).equals(nameBytes));
  if (flags & 8) {
    const descriptorSize = directory - dataEnd;
    check(descriptorSize === 12 || descriptorSize === 16);
    const descriptor = descriptorSize === 16 ? dataEnd + 4 : dataEnd;
    check(descriptorSize === 12 || bytes.readUInt32LE(dataEnd) === descriptorSignature);
    check(
      bytes.readUInt32LE(descriptor) === crc &&
        bytes.readUInt32LE(descriptor + 4) === compressedSize &&
        bytes.readUInt32LE(descriptor + 8) === size
    );
  } else {
    check(
      dataEnd === directory &&
        bytes.readUInt32LE(14) === crc &&
        bytes.readUInt32LE(18) === compressedSize &&
        bytes.readUInt32LE(22) === size
    );
  }
  const payload = bytes.subarray(data, dataEnd);
  const textBytes =
    method === 8 ? inflateRawSync(payload, { maxOutputLength: maxTextBytes }) : payload;
  check(textBytes.length === size && Bun.hash.crc32(textBytes) === crc);
  let text: string;
  try {
    text = utf8.decode(textBytes);
  } catch (cause) {
    throw new UnreadablePreviewText({ cause });
  }
  if (!text.trim()) throw new UnreadablePreviewText();
  for (const character of text) {
    const code = character.charCodeAt(0);
    if ((code < 32 && code !== 9 && code !== 10 && code !== 13) || code === 127)
      throw new UnreadablePreviewText();
  }
  return text;
}
