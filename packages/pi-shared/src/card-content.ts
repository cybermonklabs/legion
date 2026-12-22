import { createHash } from "node:crypto";
import { blockPlaceholder } from "@legion/contracts";

/** Flattens a message's content parts to plain text, which is how a tool result reads. */
export function contentText(content: unknown): string {
  if (typeof content === "string") return content;
  if (!Array.isArray(content)) return "";
  const pieces: string[] = [];
  for (const raw of content) {
    if (typeof raw !== "object" || raw === null) continue;
    const text: unknown = "text" in raw ? raw.text : undefined;
    const type: unknown = "type" in raw ? raw.type : undefined;
    if (typeof text === "string") pieces.push(text);
    else if (typeof type === "string") pieces.push(blockPlaceholder(type));
  }
  return pieces.join("\n");
}

/** What keys a card no detail names: the first 16 hex digits of the SHA-256 of what it says. */
export function cardContentDigest(content: unknown): string {
  return createHash("sha256").update(contentText(content)).digest("hex").slice(0, 16);
}

/** A card's text: its text, or its text blocks joined, when it carries pictures. */
export function cardText(content: unknown): string {
  if (typeof content === "string") return content;
  if (!Array.isArray(content)) return "";
  const texts: string[] = [];
  for (const block of content) {
    if (typeof block !== "object" || block === null) continue;
    if (!("type" in block) || block.type !== "text" || !("text" in block)) continue;
    const text = block.text;
    if (typeof text !== "string" || text === "") continue;
    texts.push(text);
  }
  return texts.join("\n");
}

/**
 * The event a card's rendered text names: the `id` of the `envoy:` block `renderInbound` renders
 * a frame as, or the `event_id` of a failure notice's. A TOON value is bare, or quoted as JSON.
 */
export function cardEventID(text: string): string | undefined {
  const lines = text.split("\n");
  if (lines[0] !== "envoy:") return undefined;
  for (const line of lines.slice(1)) {
    const match = /^ {2}(id|event_id): (.+)$/.exec(line);
    const raw = match?.[2];
    if (raw === undefined) continue;
    let value: unknown = raw;
    if (raw.startsWith('"')) {
      try {
        value = JSON.parse(raw);
      } catch {
        return undefined;
      }
    }
    return typeof value === "string" && value !== "" && value !== "unknown" ? value : undefined;
  }
  return undefined;
}
