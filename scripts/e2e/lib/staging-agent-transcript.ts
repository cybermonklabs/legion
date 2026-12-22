import { z } from "zod";

const Part = z.object({
  type: z.string(),
  id: z.string().optional(),
  text: z.string().optional(),
  name: z.string().optional(),
  arguments: z.record(z.string(), z.unknown()).optional(),
});
const Message = z.object({
  role: z.string(),
  content: z.union([z.string(), z.array(Part)]).optional(),
  toolCallId: z.string().optional(),
  isError: z.boolean().optional(),
});
const Entry = z.object({
  message: Message.optional(),
  type: z.string().optional(),
  customType: z.string().optional(),
  content: z.union([z.string(), z.array(Part)]).optional(),
});
const Entries = z.array(Entry).nonempty();
const Transcript = z.union([
  Entries,
  z.object({ entries: Entries }).transform(({ entries }) => entries),
]);

export function stagingTranscript(source: unknown): z.infer<typeof Entries> {
  return Transcript.parse(source);
}

export function messageParts(message: z.infer<typeof Message>): z.infer<typeof Part>[] {
  return typeof message.content === "string"
    ? [{ type: "text", text: message.content }]
    : (message.content ?? []);
}
