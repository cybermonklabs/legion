import { z } from "zod";

const ContentPart = z.looseObject({
  type: z.string(),
  text: z.string().optional(),
  id: z.string().optional(),
  name: z.string().optional(),
  arguments: z.unknown().optional(),
});
type ContentPart = z.infer<typeof ContentPart>;

/** One Oh My Pi session transcript entry. Tool results name the call they answer and carry its
 * details, including the exit code for a bash result. The first entry names the session. */
export const SessionEntry = z.looseObject({
  type: z.string().optional(),
  id: z.unknown().optional(),
  timestamp: z.string().optional(),
  customType: z.string().optional(),
  content: z.unknown().optional(),
  message: z
    .looseObject({
      role: z.string().optional(),
      toolName: z.string().optional(),
      toolCallId: z.string().optional(),
      isError: z.boolean().optional(),
      stopReason: z.string().optional(),
      errorMessage: z.string().optional(),
      details: z.unknown().optional(),
      content: z
        .union([
          z.array(ContentPart),
          z.string().transform((text): ContentPart[] => [{ type: "text", text }]),
        ])
        .optional(),
    })
    .optional(),
});
export type SessionEntry = z.infer<typeof SessionEntry>;

export function sessionId(entries: SessionEntry[]): string | undefined {
  const id = entries.find((entry) => entry.type === "session")?.id;
  return typeof id === "string" ? id : undefined;
}
