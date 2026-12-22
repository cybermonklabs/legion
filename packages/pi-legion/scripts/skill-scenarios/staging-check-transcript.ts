import { SessionEntry, sessionId } from "./transcript-entry";

export type BashCall = {
  command: string;
  at: string;
  session: string;
  exit: number;
  output: string;
};

// Match an actual tool result to its assistant tool call. Assistant prose, failed tools and
// shell snippets only printed by a tool cannot stand for an invoked command.
export function readBashCalls(body: string, expectedSession: string): BashCall[] {
  const text = body.trim();
  const values: unknown[] = text.startsWith("[")
    ? JSON.parse(text)
    : text
        .split("\n")
        .filter((line) => line.trim())
        .map((line) => JSON.parse(line));
  const entries = values.map((value) => SessionEntry.parse(value));
  if (sessionId(entries) !== expectedSession)
    throw new Error("transcript-session-does-not-match-step");
  const pending = new Map<string, { command: string; at: string }>();
  const calls: BashCall[] = [];
  for (const entry of entries) {
    const message = entry.message;
    if (message?.role === "assistant" && entry.timestamp) {
      for (const part of message.content ?? []) {
        if (
          part.type !== "toolCall" ||
          (part.name !== "bash" && part.name !== "functions.bash") ||
          !part.id
        )
          continue;
        const { arguments: args } = part;
        if (
          args !== null &&
          typeof args === "object" &&
          "command" in args &&
          typeof args.command === "string"
        )
          pending.set(part.id, { command: args.command, at: entry.timestamp });
      }
    }
    if (message?.role !== "toolResult" || !message.toolCallId) continue;
    const call = pending.get(message.toolCallId);
    if (!call) continue;
    pending.delete(message.toolCallId);
    const { details } = message;
    if (
      details === null ||
      typeof details !== "object" ||
      !("exitCode" in details) ||
      typeof details.exitCode !== "number"
    )
      continue;
    calls.push({
      ...call,
      session: expectedSession,
      exit: details.exitCode,
      output: (message.content ?? [])
        .flatMap((part) => (part.type === "text" && part.text ? [part.text] : []))
        .join("\n"),
    });
  }
  return calls;
}
