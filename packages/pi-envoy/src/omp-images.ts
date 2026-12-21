// The pictures an Oh My Pi message holds inline, as the live view lists them and answers their
// bytes: each named by its message, its place in it, and the child whose own file holds it.
import type { AgentStreamHostImage } from "@legion/pi-shared/agent-stream";
import { fields, text } from "./omp-tool-kinds";
import { isTime } from "./omp-turn-rules";

/** Oh My Pi's prefix for an image its session file keeps in its blob store, not inline. */
const BLOB_REFERENCE = "blob:";

/** The key an image's cursor names its message by: a tool result by its call, any other message
 *  by its role and time. */
function imageOwner(message: Record<string, unknown>): string | undefined {
  if (message.role === "toolResult") {
    const toolCallId = text(message.toolCallId);
    return toolCallId === undefined ? undefined : `r:${toolCallId}`;
  }
  return typeof message.role === "string" && isTime(message.timestamp)
    ? `m:${message.role}:${message.timestamp}`
    : undefined;
}

/** The inline base64 bytes of an image part, and its type. */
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

/** A message's inline images, `content` its parts, in its order, each named by its message and
 *  place, and by `child`, the child whose own file holds it ("" for the session's own), for the
 *  publisher to list and answer. */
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

/** The inline image at `part` of the newest message `owner` names in `branch`. */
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
