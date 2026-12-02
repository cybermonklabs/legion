import type { AgentEndEvent, AgentEndMessage } from "@legion/pi-shared/pi-types";

/**
 * Whether Oh My Pi goes on with the turn an `agent_end` ended, itself, so the turn has not
 * settled: the host has already scheduled a retry, the next model of its fallback chain or a
 * hook's continuation (`willContinue`). An end that waits only on a background job's result
 * (`awaitingAsyncWork`) has settled: the job's result starts the next run, or, when the wait ends
 * with no wake, the host runs the turn's deferred `session_stop` pass and can publish the same
 * run's `agent_end` again (`#settleStoppedAgentEnd` and `#maybeFinishDeferredAgentEnd` in
 * `session/agent-session.ts` at the pinned tag). `createRunEnds` identifies this republished end.
 * A steered run's non-terminal end sets neither flag (`AgentEndEvent`), so it reads as settled
 * here.
 *
 * Both readers of a settled turn ask this one question, so they never disagree about what a turn
 * is: the model fallback, which would step the session down twice (`./model-fallback`), and the
 * turn-outcome report, which would count each refused step of a fallback walk as one more refused
 * turn (`./turn-outcome`).
 */
export function turnGoesOn(event: AgentEndEvent): boolean {
  return event.willContinue === true && event.awaitingAsyncWork !== true;
}

/** What one `agent_end` is to a reader: the host's second publication of the end before it, a
 * run's own end, or the own end of a run that appended no reply (`createRunEnds`). */
export type RunEnd = "republished" | "own" | "no-reply";

/**
 * Tells the host's republished `agent_end` from a run's own end, for one pane. The host saves
 * ends it goes on from, including waits on background jobs and taken `session_stop` continuations
 * (`#settleContinuingAgentEnd` and `#emitSessionStopEvent` in `session/agent-session.ts` at the
 * pinned tag). A saved end's array holds the same message objects as the first publication
 * (`#settleAgentEnd`, `#settleContinuingAgentEnd`, `#maybeFinishDeferredAgentEnd`, and
 * `#emitSessionStopEvent` in `session/agent-session.ts`). A matching last message can mark a
 * republication only until a run starts, which clears the saved end (`#processAgentEvent` in
 * `session/agent-session.ts`).
 *
 * When a stop pass carries a reply and the host takes its continuation, the pass precedes the
 * `willContinue` end, which has no `awaitingAsyncWork` (`#settleStoppedAgentEnd`,
 * `#maybeFinishDeferredAgentEnd`, and `#emitSessionStopEvent` in `session/agent-session.ts`).
 * A run started by the hidden prompt has a new custom message (`#emitSessionStopEvent` and
 * `#promptQueuedHiddenNextTurnMessages` in `session/agent-session.ts`).
 * If it starts no run, the host republishes the saved end as terminal without another pass
 * (`#queueHiddenNextTurnMessage` and `#maybeFinishDeferredAgentEnd` in `session/agent-session.ts`).
 * With no intervening pass or start, the same last message identifies that republication even
 * if the reply is known.
 * A retry's start can precede the end it retries (`#processAgentEvent` in
 * `session/agent-session.ts`). A start clears any earlier pass,
 * so such an end does not count as a taken hook continuation on the strength of that pass.
 *
 * A run that appends no reply ends on whatever the context last held (`#processAgentEvent` and
 * `#settleAgentEnd` in `session/agent-session.ts`), an earlier run's reply, which a reader must
 * not take for its own (`"no-reply"`). The cost cap stops such a run before its model call
 * (`AgentSession.#refuseOverCostCap` in `session/agent-session.ts`), and so does an expired
 * deadline (`runLoopBody` in `agent/src/agent-loop.ts`). The host takes the route
 * `no-assistant-message` for it (`#processAgentEvent` in `session/agent-session.ts`) and runs its
 * `session_stop` pass with no `last_assistant_message` (`#emitSessionStopEvent` in
 * `session/agent-session.ts`) before its end (`#settleStoppedAgentEnd` in
 * `session/agent-session.ts`), so the pass tells such an end apart (`stopPassed`), also where
 * the retry's start reached the pane before the end it retries (`#processAgentEvent` in
 * `session/agent-session.ts`).
 *
 * The host publishes an end it defers on a background job before that run's pass
 * (`#settleStoppedAgentEnd` in `session/agent-session.ts`). When a settled end has no pass before
 * it and is not the terminal republication of a hook continuation (`#maybeFinishDeferredAgentEnd`
 * in `session/agent-session.ts`), its run appended no reply if an earlier end carried its last
 * assistant message. Only an end makes a reply count as seen: `message_end` carries a detached
 * copy (`extensionEventFromSessionEvent` in `extensibility/extensions/lifecycle-mirror.ts` via
 * `#emitExtensionEvent` in `session/agent-session.ts`), while `agent_end` carries the context's
 * own objects (`#settleAgentEnd` in `session/agent-session.ts`). The replies of every end count
 * as seen, because the host can take a failed reply out of the context before its retry
 * (`#applyRetryPolicy` in `session/turn-recovery.ts` and `Agent.replaceMessages` in
 * `agent/src/agent.ts`), and the retry's end then ends on an older reply than the end
 * before it. An end the host goes on from without a background job always has a reply of its
 * own, even if its retry's start reached the pane first.
 *
 * Without a pass, a settled end reads a reply as its own when no earlier end that the plugin
 * recorded for its claim carried it. That can be the last reply of a restored transcript, a reply
 * from a run whose end never came, or a reply an end carried before the claim registered.
 *
 * The deferred pass of a run with no reply comes before the same end published again
 * (`#maybeFinishDeferredAgentEnd` in `session/agent-session.ts`); that end stays a republication,
 * since a run with no reply goes on from its end in no other way.
 *
 * It counts no starts against ends, because the two need not pair: a manual compaction of a
 * running run takes the session off the agent's events before it aborts that run, so that run's
 * end never comes (`SessionMaintenance.compact` in `session/session-maintenance.ts`).
 */
export function createRunEnds() {
  /** The last message of the newest end, while the host went on from that end and no run started
   * after it: an end it does not go on from, and a run's start, clear it. */
  let continuingLast: AgentEndMessage | undefined;
  /** Whether the saved end waited on a job or took a hook continuation
   * (`#settleStoppedAgentEnd` and `#emitSessionStopEvent` in `session/agent-session.ts` at the
   * pinned tag). */
  let continuingKind: "job" | "hook" | undefined;
  /** This set holds the assistant messages carried by earlier ends that the plugin recorded for
   * its claim. */
  const knownReplies = new WeakSet<object>();
  /** A `session_stop` pass came since the last end, and whether it carried no reply of its run's
   * own. */
  let passSeen = false;
  let passHadNoReply = false;

  return {
    /** `agent_start` drops the saved end, as the host does (`#processAgentEvent` in
     * `session/agent-session.ts` at the pinned tag).
     * A job's result can start a run after an async-wait end (`#settleStoppedAgentEnd` in
     * `session/agent-session.ts`). If the cost cap stops that run before its model call
     * (`#refuseOverCostCap` in `session/agent-session.ts`), its pass has no reply
     * (`#emitSessionStopEvent` in `session/agent-session.ts`) and its end carries the same last
     * message. Without the clear, that end reads as a republication.
     * A start also clears any pass that no end followed: the host publishes no end after a
     * deferred pass during which a wake came (`#maybeFinishDeferredAgentEnd` in
     * `session/agent-session.ts`), so that pass is no later run's. */
    started(): void {
      continuingLast = undefined;
      continuingKind = undefined;
      passSeen = false;
      passHadNoReply = false;
    },
    /** `session_stop`: whether the run whose end comes next appended a reply of its own. */
    stopPassed(lastAssistantMessage: unknown): void {
      passSeen = true;
      passHadNoReply = lastAssistantMessage === undefined;
    },
    /** `agent_end`: what this end is, read before its messages count as seen. */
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
