import type { AgentEndEvent, AgentEndMessage } from "@legion/pi-shared/pi-types";

export function assistantResponseID(reply: unknown): string | undefined {
  if (typeof reply !== "object" || reply === null) return undefined;
  if ("responseId" in reply && typeof reply.responseId === "string" && reply.responseId !== "") {
    return `response:${reply.responseId}`;
  }
  if (
    "timestamp" in reply &&
    typeof reply.timestamp === "number" &&
    Number.isFinite(reply.timestamp)
  ) {
    return `timestamp:${reply.timestamp}`;
  }
  return undefined;
}

export function turnGoesOn(event: AgentEndEvent): boolean {
  return event.willContinue === true && event.awaitingAsyncWork !== true;
}

export type RunEnd = "republished" | "own" | "no-reply";

export function createRunEnds() {
  let continuingLast: AgentEndMessage | undefined;
  let continuingKind: "job" | "hook" | undefined;
  const knownReplies = new WeakSet<object>();
  let passSeen = false;
  let passHadNoReply = false;

  return {
    started(): void {
      continuingLast = undefined;
      continuingKind = undefined;
      passSeen = false;
      passHadNoReply = false;
    },
    stopPassed(lastAssistantMessage: unknown): void {
      passSeen = true;
      passHadNoReply = lastAssistantMessage === undefined;
    },
    ended(event: AgentEndEvent): RunEnd {
      const last = event.messages?.at(-1);
      const reply = event.messages?.findLast((message) => message.role === "assistant");
      const repeats = last !== undefined && last === continuingLast;
      const droppedHook = continuingKind === "hook" && !passSeen && event.willContinue !== true;
      const noReply = passSeen
        ? passHadNoReply
        : !turnGoesOn(event) && reply !== undefined && knownReplies.has(reply);
      const republished = repeats && (!noReply || continuingKind === "job" || droppedHook);
      continuingKind = undefined;
      if (event.willContinue === true) {
        if (event.awaitingAsyncWork === true) continuingKind = "job";
        else if (passSeen && !passHadNoReply) continuingKind = "hook";
      }
      passSeen = false;
      passHadNoReply = false;
      for (const message of event.messages ?? []) {
        if (message.role === "assistant") knownReplies.add(message);
      }
      continuingLast = event.willContinue === true ? last : undefined;
      return republished ? "republished" : noReply ? "no-reply" : "own";
    },
  };
}
