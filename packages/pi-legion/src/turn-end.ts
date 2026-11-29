import type { AgentEndEvent, AgentEndMessage } from "@legion/pi-shared/pi-types";

/**
 * Whether Oh My Pi goes on with the turn an `agent_end` ended, itself, so the turn has not
 * settled: the host has already scheduled a retry, the next model of its fallback chain or a
 * hook's continuation (`willContinue`). An end that waits only on a background job's result
 * (`awaitingAsyncWork`) has settled: the job's result starts the next run, or, when the wait ends
 * with no wake, the host runs the turn's deferred `session_stop` pass and can publish the same
 * run's `agent_end` again (`session/agent-session.ts:7241-7268, 7296-7324` at the
 * pinned tag). `createRunEnds` identifies this republished end. A steered run's non-terminal
 * end sets neither flag (`AgentEndEvent`), so it reads as settled here.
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
 * Tells the host's republished `agent_end` from a run's own end, for one pane. The host saves for
 * a second publication only an end it goes on from (`willContinue`, `awaitingAsyncWork` among
 * them, `session/agent-session.ts:7253-7257, 7272-7284` at the pinned tag), and it publishes the
 * saved end with a copy of its array that holds the same message objects (`:7218, 7282, 7321`).
 * A run that appends a message ends on a new last message. An end is thus a republication when
 * the end before it set `willContinue` and both carry the same last message object, unless a run
 * started between them: the host drops its saved end when a run starts (`:5756-5761`).
 *
 * A run that appends no reply ends on whatever the context last held (`:6178, 7218`), an earlier
 * run's reply, which a reader must not take for its own (`"no-reply"`). The cost cap stops such a
 * run before its model call (`:4031, 4719-4724`), and so does an expired deadline
 * (`agent/src/agent-loop.ts:1340-1344, 1526-1561`). The host takes the route
 * `no-assistant-message` for it (`:6186, 6199-6207`) and runs its `session_stop` pass with no
 * `last_assistant_message` (`:7367`) before its end (`:7258-7268`), so the pass tells such an
 * end apart (`stopPassed`), also where the retry's start reached the pane before the end it
 * retries (`:6420-6422`).
 *
 * The host publishes an end it defers on a background job before that run's pass (`:7241-7257`).
 * Such an end, like any end with no pass before it that the host does not go on from, is read by
 * the run's own replies: `message_end` delivers each reply a run appends before that run's end
 * (`replied`), and a reply is a new message object. So where the end's last assistant message is
 * one the pane saw before (in an earlier end, or at a `message_end` before the latest start) and
 * no `message_end` delivered it since that start, the run appended no reply. The replies of every
 * end count as seen, because the host can take a failed reply out of the context before its retry
 * (`session/turn-recovery.ts:4494-4496` and `agent/src/agent.ts:1641-1646`), and the retry's end
 * then ends on an older reply than the end before it. An end the host goes on from without a
 * background job always has a reply of its own, and its retry's start can reach the pane before
 * it, so it is read as its own.
 *
 * The deferred pass of a run with no reply comes before the same end published again
 * (`:7296-7324`); that end stays a republication, since a run with no reply goes on from its end
 * in no other way.
 *
 * It counts no starts against ends, because the two need not pair: a manual compaction of a
 * running run takes the session off the agent's events before it aborts that run, so that run's
 * end never comes (`session/session-maintenance.ts:1442-1444`).
 */
export function createRunEnds() {
  /** The last message of the newest end the host went on from, while no run started after it. */
  let continuingLast: AgentEndMessage | undefined;
  /** Whether that end was one the host published while it waits on a background job. */
  let continuingAwaitsJob = false;
  /** Every assistant message this pane has seen, in an end or at a `message_end`. */
  const knownReplies = new WeakSet<object>();
  /** The replies `message_end` delivered since the latest `agent_start`: the running run's own. */
  let runReplies = new WeakSet<object>();
  /** A `session_stop` pass came since the last end, and whether it carried no reply of its run's
   * own. */
  let passSeen = false;
  let passHadNoReply = false;

  return {
    /** `agent_start`: a new run, with no replies of its own yet. The saved end is dropped as the
     * host drops its own (no order of the host's needs that alone, now that the pass and the
     * replies decide), and so is a pass that no end followed: the host publishes no end after a
     * deferred pass during which a wake came (`:7316-7322`), and that pass is no later run's. */
    started(): void {
      continuingLast = undefined;
      runReplies = new WeakSet<object>();
      passSeen = false;
      passHadNoReply = false;
    },
    /** `message_end` of an assistant message of this pane's own session: a reply of the running
     * run. */
    replied(message: object): void {
      knownReplies.add(message);
      runReplies.add(message);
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
      const noReply = passSeen
        ? passHadNoReply
        : !turnGoesOn(event) &&
          reply !== undefined &&
          knownReplies.has(reply) &&
          !runReplies.has(reply);
      passSeen = false;
      passHadNoReply = false;
      const end: RunEnd =
        repeats && (!noReply || continuingAwaitsJob) ? "republished" : noReply ? "no-reply" : "own";
      for (const message of event.messages ?? []) {
        if (message.role === "assistant") knownReplies.add(message);
      }
      continuingLast = event.willContinue === true ? last : undefined;
      continuingAwaitsJob = event.willContinue === true && event.awaitingAsyncWork === true;
      return end;
    },
  };
}
