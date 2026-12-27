import type { Json } from "./server.ts";

/** A tool call as the conversation's store holds it. */
export interface StoredCall {
  readonly id: string;
  readonly name: string;
  readonly args: unknown;
}

/** One message of a conversation as its own store holds it. */
export interface StoredEntry {
  readonly role: string;
  readonly text: string;
  readonly calls: readonly StoredCall[];
  /** The call that a tool result answers, and whether the result is an error. */
  readonly answers: string | null;
  readonly isError: boolean;
}

/** Reads one stored message; Oh My Pi and Pi Durable store the same message shape. */
export function storedEntry(message: Json): StoredEntry {
  const content = message["content"];
  const blocks =
    typeof content === "string" ? [{ type: "text", text: content }] : ((content ?? []) as Json[]);
  return {
    role: String(message["role"]),
    text: blocks
      .filter((block) => block["type"] === "text")
      .map((block) => String(block["text"]))
      .join("\n"),
    calls: blocks
      .filter((block) => block["type"] === "toolCall")
      .map((block) => ({
        id: String(block["id"]),
        name: String(block["name"]),
        args: block["arguments"],
      })),
    answers: (message["toolCallId"] as string | undefined) ?? null,
    isError: message["isError"] === true,
  };
}

/** Reads the messages of an Oh My Pi journal, one JSON entry on each line. */
export function journalEntries(journal: string): StoredEntry[] {
  return journal
    .split("\n")
    .filter((line) => line.startsWith("{"))
    .map((line) => JSON.parse(line) as Json)
    .filter((entry) => entry["type"] === "message")
    .map((entry) => storedEntry(entry["message"] as Json));
}
