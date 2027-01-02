import { imageBlocks, type ToolImage } from "@legion/envoy-client/dispatch-pictures";
import { messageFor } from "@legion/envoy-client/errors";
import type { ToolResult } from "./pi-types";

export function toolSuccess(
  text: string,
  details: Readonly<Record<string, unknown>> = {},
  images: readonly ToolImage[] = []
): ToolResult {
  return { content: [{ type: "text", text }, ...imageBlocks(images)], details };
}

export function toolFailure(error: unknown): ToolResult {
  return { content: [{ type: "text", text: messageFor(error) }], details: {}, isError: true };
}
