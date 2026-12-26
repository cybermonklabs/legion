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

export interface AgentStreamHostCall {
  readonly id: string;
  readonly name: string;
  readonly arguments: unknown;
  readonly part: unknown;
}

export type AgentStreamToolCallFields = Partial<
  Pick<
    Extract<AgentStreamPart, { type: "tool-call" }>,
    "kind" | "title" | "status" | "startedAt" | "view"
  >
>;

export interface AgentStreamHostImage {
  readonly mimeType: string;
  readonly bytes: number;
  readonly locator: string;
}

export type AgentStreamToolResultFields = Partial<
  Pick<AgentStreamToolResult, "status" | "endedAt" | "view">
> & { readonly images?: readonly AgentStreamHostImage[] };

export interface AgentStreamToolDescriber {
  readonly call: (
    call: AgentStreamHostCall,
    message: unknown,
    streaming: boolean,
    turnEnded: boolean
  ) => AgentStreamToolCallFields | undefined;
  readonly result: (message: unknown, content: unknown) => AgentStreamToolResultFields | undefined;
  readonly images?: (
    message: unknown,
    content: unknown
  ) => readonly AgentStreamHostImage[] | undefined;
}

type ListedImages = Pick<AgentStreamToolResult, "images" | "imagesOmitted">;

type CheckedResultFields = Partial<Pick<AgentStreamToolResult, "status" | "endedAt" | "view">> &
  ListedImages;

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
