import { createHash } from "node:crypto";
import { blockPlaceholder } from "@legion/contracts";

export function* contentPieces(content: unknown, reached?: { parts: number }): Generator<string> {
  if (typeof content === "string") {
    yield content;
    return;
  }
  if (!Array.isArray(content)) return;
  for (let index = 0; index < content.length; index += 1) {
    const raw: unknown = content[index];
    if (reached !== undefined) reached.parts = index + 1;
    if (typeof raw !== "object" || raw === null) continue;
    const text: unknown = "text" in raw ? raw.text : undefined;
    const type: unknown = "type" in raw ? raw.type : undefined;
    if (typeof text === "string") yield text;
    else if (typeof type === "string") yield blockPlaceholder(type);
  }
}

export function contentText(content: unknown): string {
  if (typeof content === "string") return content;
  return [...contentPieces(content)].join("\n");
}

export function cardContentDigest(content: unknown): string {
  const hash = createHash("sha256");
  let first = true;
  for (const piece of contentPieces(content)) {
    if (!first) hash.update("\n");
    first = false;
    let start = 0;
    while (start < piece.length) {
      let end = Math.min(piece.length, start + 64 * 1024);
      const before = piece.charCodeAt(end - 1);
      if (end < piece.length && before >= 0xd800 && before <= 0xdbff) end += 1;
      hash.update(piece.slice(start, end));
      start = end;
    }
  }
  return hash.digest("hex").slice(0, 16);
}

export function cardText(content: unknown, limit = Infinity): string {
  if (typeof content === "string") return content.slice(0, limit);
  if (!Array.isArray(content)) return "";
  const texts: string[] = [];
  let length = 0;
  for (const block of content) {
    if (typeof block !== "object" || block === null) continue;
    if (!("type" in block) || block.type !== "text" || !("text" in block)) continue;
    const text = block.text;
    if (typeof text !== "string" || text === "") continue;
    const separator = texts.length === 0 ? 0 : 1;
    const left = limit - length - separator;
    if (left < 0) break;
    const prefix = text.slice(0, left);
    texts.push(prefix);
    length += separator + prefix.length;
    if (length >= limit) break;
  }
  return texts.join("\n");
}
