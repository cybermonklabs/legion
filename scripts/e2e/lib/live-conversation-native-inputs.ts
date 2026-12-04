export const nativeClaudePin = "2.1.311";
export type NativeAttachmentProfile = "plan" | "normal";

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
