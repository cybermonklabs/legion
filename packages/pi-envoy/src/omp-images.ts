import type { AgentStreamHostImage } from "@legion/pi-shared/agent-stream";
import { fields, text } from "./omp-tool-kinds";
import { isTime } from "./omp-turn-rules";

const BLOB_REFERENCE = "blob:";

function imageOwner(message: Record<string, unknown>): string | undefined {
  if (message.role === "toolResult") {
    const toolCallId = text(message.toolCallId);
    return toolCallId === undefined ? undefined : `r:${toolCallId}`;
  }
  return typeof message.role === "string" && isTime(message.timestamp)
    ? `m:${message.role}:${message.timestamp}`
    : undefined;
}

function inlineImage(
  raw: unknown
): { readonly data: string; readonly mimeType: string } | undefined {
  const part = fields(raw);
  if (part?.type !== "image") return undefined;
  const data = text(part.data);
  const mimeType = text(part.mimeType);
  return data === undefined || mimeType === undefined || data.startsWith(BLOB_REFERENCE)
    ? undefined
    : { data, mimeType };
}

export function messageImages(
  message: Record<string, unknown>,
  content: unknown,
  child: string
): AgentStreamHostImage[] | undefined {
  const owner = imageOwner(message);
  if (!Array.isArray(content) || owner === undefined) return undefined;
  const images: AgentStreamHostImage[] = [];
  for (let part = 0; part < content.length; part += 1) {
    const image = inlineImage(content[part]);
    if (image === undefined) continue;
    images.push({
      bytes: Buffer.byteLength(image.data, "base64"),
      locator: JSON.stringify([child, owner, part]),
      mimeType: image.mimeType,
    });
  }
  return images.length === 0 ? undefined : images;
}

export function imageIn(
  branch: readonly unknown[],
  owner: string,
  part: number
): { readonly data: string; readonly mimeType: string } | undefined {
  for (let index = branch.length - 1; index >= 0; index -= 1) {
    const entry = fields(branch[index]);
    const message = entry?.type === "message" ? fields(entry.message) : undefined;
    if (message === undefined || imageOwner(message) !== owner) continue;
    return Array.isArray(message.content) ? inlineImage(message.content[part]) : undefined;
  }
  return undefined;
}
