import {
  type AgentStreamPart,
  type AgentStreamToolResult,
  capAgentStreamText,
} from "@legion/contracts";
import {
  AGENT_STREAM_TOOL_LIMITS,
  type AgentStreamImage,
  readAgentStreamToolCallView,
  readAgentStreamToolKind,
  readAgentStreamToolResultView,
  readAgentStreamToolStatus,
} from "@legion/contracts/agent-stream-tools";

/** A tool call as the host message holds it, for the adapter's table of kinds. */
export interface AgentStreamHostCall {
  readonly id: string;
  readonly name: string;
  readonly arguments: unknown;
  /** The host's own part, for a field the adapter's runtime keeps beside the arguments. */
  readonly part: unknown;
}

export type AgentStreamToolCallFields = Partial<
  Pick<
    Extract<AgentStreamPart, { type: "tool-call" }>,
    "kind" | "title" | "status" | "startedAt" | "view"
  >
>;

/** An image as the adapter lists it: the publisher mints the cursor a viewer asks for its bytes
 *  by, and answers each piece from `AgentStreamPublisherDeps.imageData`. */
export interface AgentStreamHostImage {
  readonly mimeType: string;
  /** Its decoded size in bytes. */
  readonly bytes: number;
  /** The adapter's own name for the image, which `imageData` reads its bytes by. */
  readonly locator: string;
}

export type AgentStreamToolResultFields = Partial<
  Pick<AgentStreamToolResult, "status" | "endedAt" | "view">
> & { readonly images?: readonly AgentStreamHostImage[] };

/**
 * What a runtime's adapter says of its tool calls, read from the runtime's own structured records
 * and never from text: each call's kind from the adapter's table of its tool names, its one-line
 * title, its status and start, and the view its arguments give; each result's status, end, and
 * the view and images only the result gives. The publisher caps the title, gives a call the
 * adapter titles not its tool's name as its title, reads each field as
 * `@legion/contracts/agent-stream-tools` does, so a field that does not check out goes out as no
 * field, and lists each message's or result's first `AGENT_STREAM_TOOL_LIMITS.images` images
 * with the count of the rest. A call whose turn ended with no result goes out `incomplete` where
 * the adapter gave it no end of its own (`turnEnded`).
 */
export interface AgentStreamToolDescriber {
  /** `streaming` says whether the call's message is still streaming its arguments, and
   *  `turnEnded` whether the call's turn ended with no result to it, which the publisher then
   *  sends `incomplete` where the fields give it an open status (`settledCallStatus`). */
  readonly call: (
    call: AgentStreamHostCall,
    message: unknown,
    streaming: boolean,
    turnEnded: boolean
  ) => AgentStreamToolCallFields | undefined;
  /** `content` is the result's content as the frame read it, as for `images`. */
  readonly result: (message: unknown, content: unknown) => AgentStreamToolResultFields | undefined;
  /** The images a user or assistant message holds, in its order. `content` is the message's
   *  content as the frame read it, so a body the host materializes on read is read once per
   *  frame. */
  readonly images?: (
    message: unknown,
    content: unknown
  ) => readonly AgentStreamHostImage[] | undefined;
}

/** A message's or a result's images as a frame lists them. */
type ListedImages = Pick<AgentStreamToolResult, "images" | "imagesOmitted">;

type CheckedResultFields = Partial<Pick<AgentStreamToolResult, "status" | "endedAt" | "view">> &
  ListedImages;

/** The adapter's table as a frame reads it: each field checked as the contract reads it, the
 *  title cut to one line's cap and the tool's name where the table gives none, and the images
 *  listed with cursors this publisher signed. */
export interface FrameDescriber {
  readonly call: (
    call: AgentStreamHostCall,
    message: unknown,
    streaming: boolean,
    turnEnded: boolean
  ) => AgentStreamToolCallFields;
  readonly result: (message: unknown, content: unknown) => CheckedResultFields;
  readonly images: (message: unknown, content: unknown) => ListedImages;
}

function isHostImage(value: unknown): value is AgentStreamHostImage {
  if (typeof value !== "object" || value === null) return false;
  const { bytes, locator, mimeType } = value as Record<string, unknown>;
  return (
    typeof mimeType === "string" &&
    mimeType !== "" &&
    typeof bytes === "number" &&
    Number.isSafeInteger(bytes) &&
    bytes >= 0 &&
    typeof locator === "string"
  );
}

/** The first `AGENT_STREAM_TOOL_LIMITS.images` of `images` that check out and whose cursor
 *  `cursorOf` mints, in their order, and the count of the rest. */
function listedImages(
  images: unknown,
  cursorOf: (locator: string) => string | undefined
): ListedImages {
  if (!Array.isArray(images)) return {};
  const listed: AgentStreamImage[] = [];
  let omitted = 0;
  for (const image of images) {
    if (listed.length < AGENT_STREAM_TOOL_LIMITS.images && isHostImage(image)) {
      const cursor = cursorOf(image.locator);
      if (cursor !== undefined) {
        listed.push({
          bytes: image.bytes,
          cursor,
          mimeType: capAgentStreamText(image.mimeType, AGENT_STREAM_TOOL_LIMITS.lineChars),
        });
        continue;
      }
    }
    omitted += 1;
  }
  return {
    ...(listed.length === 0 ? {} : { images: listed }),
    ...(omitted === 0 ? {} : { imagesOmitted: omitted }),
  };
}

/** The adapter's table `table` as frames read it, each image listed with the cursor `cursorOf`
 *  mints for it. */
export function frameDescriber(
  table: AgentStreamToolDescriber,
  cursorOf: (locator: string) => string | undefined
): FrameDescriber {
  return {
    call: (call, message, streaming, turnEnded) => {
      const fields = table.call(call, message, streaming, turnEnded);
      const kind = readAgentStreamToolKind(fields?.kind);
      const status = readAgentStreamToolStatus(fields?.status);
      const view = readAgentStreamToolCallView(fields?.view);
      const startedAt = fields?.startedAt;
      const title =
        typeof fields?.title === "string" && fields.title !== "" ? fields.title : call.name;
      return {
        ...(kind === undefined ? {} : { kind }),
        title: capAgentStreamText(title, AGENT_STREAM_TOOL_LIMITS.lineChars),
        ...(status === undefined ? {} : { status }),
        ...(typeof startedAt === "number" && Number.isFinite(startedAt) ? { startedAt } : {}),
        ...(view === undefined ? {} : { view }),
      };
    },
    images: (message, content) => listedImages(table.images?.(message, content), cursorOf),
    result: (message, content) => {
      const fields = table.result(message, content);
      const status = readAgentStreamToolStatus(fields?.status);
      const view = readAgentStreamToolResultView(fields?.view);
      const endedAt = fields?.endedAt;
      return {
        ...(status === undefined ? {} : { status }),
        ...(typeof endedAt === "number" && Number.isFinite(endedAt) ? { endedAt } : {}),
        ...(view === undefined ? {} : { view }),
        ...listedImages(fields?.images, cursorOf),
      };
    },
  };
}
