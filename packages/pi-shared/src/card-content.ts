import { createHash } from "node:crypto";
import { blockPlaceholder } from "@legion/contracts";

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

export function cardContentDigest(content: unknown): string {
  return createHash("sha256").update(contentText(content)).digest("hex").slice(0, 16);
}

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

