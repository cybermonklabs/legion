import { AGENT_STREAM_LIMITS } from "../../../packages/contracts/src/agent-stream";

export const nativeClaudePin = "2.1.311";
export type NativeAttachmentProfile = "plan" | "normal" | "mentions";

export const nativeStartupPrompt = "Reply CONVERSATION-CLAUDE-READY and call no tools.";
export const nativeStartupReply = "CONVERSATION-CLAUDE-READY";
export const nativeMarkers = {
  fitFirst: "CONVERSATION-NATIVE-NESTED-FIT-FIRST",
  fitTail: "CONVERSATION-NATIVE-NESTED-FIT-TAIL",
  longFirst: "CONVERSATION-NATIVE-NESTED-LONG-FIRST",
  longTail: "CONVERSATION-NATIVE-NESTED-LONG-TAIL",
  block: "CONVERSATION-NATIVE-HOOK-STDERR",
  async: "CONVERSATION-NATIVE-HOOK-ADDITIONAL-CONTEXT",
  diagnostic: "CONVERSATION-NATIVE-DIAGNOSTIC",
  memory: "CONVERSATION-NATIVE-SELECTED-MEMORY",
  todo: "CONVERSATION-NATIVE-UNFINISHED-TODO",
} as const;
export const nativeBash = {
  block: "printf CONVERSATION-NATIVE-BASH-BLOCK",
  async: "printf CONVERSATION-NATIVE-BASH-ASYNC",
} as const;
export const nativeMemoryQuery = "What is the synthetic rehearsal color configuration?";
export const nativeMemoryFile = "rehearsal-color.md";

export const normalNativeTurns = [
  "begin",
  "read-fit",
  "read-long",
  "block",
  "async",
  "write-diagnostic",
  "admit-diagnostic",
  "recall-memory",
  "end",
] as const;
export const planNativeTurns = [
  "begin",
  "write-todo",
  // Claude does not remind the model until it has taken ten steps without another TodoWrite.
  ...Array.from({ length: 12 }, (_, index) => `todo-step-${index + 1}`),
  "end",
];

export function nativePrompt(turn: string): string {
  return turn === "recall-memory" ? nativeMemoryQuery : `Native attachment fixture: ${turn}.`;
}

export function nativeReply(turn: string): string {
  return `CONVERSATION-NATIVE-ACK-${turn.toUpperCase()}`;
}

export const nativeMentionNames = {
  fit: "fit.txt",
  long: "../outside/long.txt",
  directory: "../outside/listing",
  image: "pixel.png",
} as const;
export const nativeMentionMarkers = {
  fitFirst: "CONVERSATION-MENTION-FIT-FIRST",
  fitTail: "CONVERSATION-MENTION-FIT-TAIL",
  longFirst: "CONVERSATION-MENTION-LONG-FIRST",
  longTail: "CONVERSATION-MENTION-LONG-TAIL",
} as const;

function mentionWords(first: string, tail: string, chars: number): string {
  const start = `${first}. `;
  const end = ` End ${tail}.`;
  const fill = "Synthetic public mention words. ";
  const remaining = chars - start.length - end.length;
  return start + fill.repeat(Math.ceil(remaining / fill.length)).slice(0, remaining) + end;
}

// No trailing newline: the authored words, not a renderer wrapper, meet the public boundary.
export const nativeMentionWords = {
  fit: mentionWords(
    nativeMentionMarkers.fitFirst,
    nativeMentionMarkers.fitTail,
    AGENT_STREAM_LIMITS.partChars - nativeMentionNames.fit.length - 1
  ),
  long: mentionWords(
    nativeMentionMarkers.longFirst,
    nativeMentionMarkers.longTail,
    AGENT_STREAM_LIMITS.partChars + 1024
  ),
} as const;
export const nativeMentionEntries = Array.from(
  { length: 32 },
  (_, index) =>
    `mention-entry-${String(index + 1).padStart(2, "0")}-recognizable-public-listing.txt`
);
export const nativeMentionReply = "CONVERSATION-NATIVE-MENTIONS-ACK";
export const nativeMentionControlReply = (turn: "before" | "after") =>
  nativeReply(`mentions-${turn}`);
export const nativeMentionControlPrompt = (id: string, turn: "before" | "after") =>
  `Native mention control ${id}: ${turn}.`;
export const nativeMentionPrompt = (id: string) =>
  `Native mention fixture ${id}: ${Object.values(nativeMentionNames)
    .map((name) => `@${name}`)
    .join(" ")} Please review these four mentions.`;

export type NativeMentionAdmission = {
  session: string;
  requests: number;
  fitText: boolean;
  longText: boolean;
  directory: boolean;
  directoryEntries: number;
  image: boolean;
  imageBlocks: number;
  accepted: boolean;
};
