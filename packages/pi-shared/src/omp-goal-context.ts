import {
  branchPosition,
  isHandoffPrompt,
  isPerRequestMessage,
  leadingText,
  sideTurnStart,
  userTextMessage,
} from "./context-request";
import { GOAL_CONTEXT_HEADER, type GoalContext } from "./goal-context";

export interface GoalCardDetails {
  readonly goalWake: string;
}

interface GoalRequest {
  readonly sessionId: string;
  readonly visit?: number;
  readonly issue?: string;
  readonly branch: readonly unknown[];
  readonly compacting: boolean;
  readonly current: () => boolean;
  readonly read: () => Promise<GoalContext | undefined>;
}

function newestGoalCard(messages: readonly unknown[]): string | undefined {
  for (let i = messages.length - 1; i >= 0; i--) {
    const message = messages[i];
    if (
      typeof message === "object" &&
      message !== null &&
      "customType" in message &&
      message.customType === "envoy-message" &&
      "details" in message &&
      typeof message.details === "object" &&
      message.details !== null &&
      "goalWake" in message.details &&
      typeof message.details.goalWake === "string"
    )
      return message.details.goalWake;
  }
  return undefined;
}

export function createOmpGoalContext() {
  let memory:
    | {
        sessionId: string;
        visit: number | undefined;
        issue: string | undefined;
        cut: unknown;
        wake: string | undefined;
        snapshot: Promise<GoalContext | undefined>;
      }
    | undefined;
  return async (
    messages: readonly unknown[],
    options: GoalRequest
  ): Promise<unknown[] | undefined> => {
    if (!options.sessionId || !options.current()) return undefined;
    if (
      messages.some(
        (message) =>
          isPerRequestMessage(message) &&
          leadingText(message, "user")?.startsWith(GOAL_CONTEXT_HEADER)
      )
    )
      return undefined;
    const same =
      memory !== undefined &&
      memory.sessionId === options.sessionId &&
      memory.visit === options.visit &&
      memory.issue === options.issue;
    const side = sideTurnStart(messages);
    const handoff = isHandoffPrompt(messages);
    const requestEnds = side ?? (handoff ? messages.length - 1 : messages.length);
    if (side === undefined && !handoff) {
      // The host also calls context for the prefix of a compaction cut. Inserting a message in
      // that prefix would change how many messages the host keeps past the cut.
      let last = messages.length - 1;
      while (last >= 0 && isPerRequestMessage(messages[last])) last--;
      const ownMessages = last + 1 === messages.length ? messages : messages.slice(0, last + 1);
      if (branchPosition(ownMessages, options.branch).at === "before") return undefined;
      const compaction = options.branch.findLast(
        (entry) =>
          typeof entry === "object" &&
          entry !== null &&
          "type" in entry &&
          entry.type === "compaction"
      );
      const cut =
        typeof compaction === "object" && compaction !== null && "id" in compaction
          ? compaction.id
          : undefined;
      const wake = newestGoalCard(messages);
      // Speculative compaction shares this hook with a live request. The prefix is left
      // untouched above; a wake at the tip can carry context without shifting the cut.
      if (options.compacting && wake === undefined && (!same || memory?.cut === cut))
        return undefined;
      if (!same || memory?.cut !== cut || memory?.wake !== wake) {
        memory = {
          sessionId: options.sessionId,
          visit: options.visit,
          issue: options.issue,
          cut,
          wake,
          snapshot: options.read(),
        };
      }
    } else if (!same || options.compacting) {
      return undefined;
    }
    const selected = memory;
    const snapshot = await selected?.snapshot;
    if (snapshot === undefined || !options.current() || memory !== selected) {
      if (memory === selected && !options.current()) memory = undefined;
      return undefined;
    }
    const context = userTextMessage(snapshot.text);
    return requestEnds === messages.length
      ? [...messages, context]
      : [...messages.slice(0, requestEnds), context, ...messages.slice(requestEnds)];
  };
}
