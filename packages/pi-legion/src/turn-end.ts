import type { AgentEndEvent, AgentEndMessage } from "@legion/pi-shared/pi-types";

/**
 * Whether Oh My Pi goes on with the turn an `agent_end` ended, itself, so the turn has not
 * settled: the host has already scheduled a retry, the next model of its fallback chain or a
 * hook's continuation (`willContinue`). An end that waits only on a background job's result
 * (`awaitingAsyncWork`) has settled: the job's result starts the next run, or, when the wait ends
 * with no wake, the host runs the turn's deferred `session_stop` pass and can publish the same
 * run's `agent_end` again (`session/agent-session.ts:7262-7282, 7330-7355` at the
 * pinned tag). `createRunEnds` identifies this republished end. A steered run's non-terminal
 * end sets neither flag (`AgentEndEvent`), so it reads as settled here.
 *
 * Both readers of a settled turn ask this one question, so they never disagree about what a turn
 * is: the model fallback, which would record a refusal Oh My Pi goes on from
 * (`./model-fallback`), and the turn-outcome report, which would count each refused step of a
 * fallback walk as one more refused turn (`./turn-outcome`).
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
 * (`session/agent-session.ts:7274-7298, 7425-7438` at the pinned tag). A saved end's array holds the
 * same message objects as the first publication (`:7239, 7296, 7326, 7352, 7426`). A matching last
 * message can mark a republication only until a run starts, which clears the saved end (`:5774-5777`).
 *
 * When a stop pass carries a reply and the host takes its continuation, the pass precedes the
 * `willContinue` end, which has no `awaitingAsyncWork` (`:7274-7282, 7341-7352, 7389-7400`).
 * A run started by the hidden prompt has a new custom message (`:7425-7439, 11635, 12730-12744`).
 * If it starts no run, the host republishes the saved end as terminal without another pass
 * (`:12701-12716, 7310-7327`). With no intervening pass or start, the same last message identifies
 * that republication even if the reply is known.
 * A retry's start can precede the end it retries (`:6437-6439`). A start clears any earlier pass,
 * so such an end does not count as a taken hook continuation on the strength of that pass.
 *
 * A run that appends no reply ends on whatever the context last held (`:6195, 7239`), an earlier
 * run's reply, which a reader must not take for its own (`"no-reply"`). The cost cap stops such a
 * run before its model call (`:4038, 4735-4740`), and so does an expired deadline
 * (`agent/src/agent-loop.ts:1342-1346, 1528-1563`). The host takes the route
 * `no-assistant-message` for it (`:6203, 6216-6224`) and runs its `session_stop` pass with no
 * `last_assistant_message` (`:7393`) before its end (`:7279-7282`), so the pass tells such an
 * end apart (`stopPassed`), also where the retry's start reached the pane before the end it
 * retries (`:6437-6439`).
 *
 * The host publishes an end it defers on a background job before that run's pass (`:7262-7278`).
 * When a settled end has no pass before it and is not the terminal republication of a hook
 * continuation (`:7310-7327`), its run appended no reply if an earlier end carried
 * its last assistant message. Only an end makes a reply count as seen: `message_end` carries a
 * detached copy (`extensibility/extensions/lifecycle-mirror.ts:73-81, 142-151` via
 * `session/agent-session.ts:7458-7461`), while `agent_end` carries the context's own objects
 * (`:7239`). The replies of every end count as seen, because the host can take a failed reply
 * out of the context before its retry (`session/turn-recovery.ts:4494-4496` and
 * `agent/src/agent.ts:1641-1646`), and the retry's end then ends on an older reply than the end
 * before it. An end the host goes on from without a background job always has a reply of its
 * own, even if its retry's start reached the pane first.
 *
 * Without a pass, a settled end reads a reply as its own when no earlier end that the plugin
 * recorded for its claim carried it. That can be the last reply of a restored transcript, a reply
 * from a run whose end never came, or a reply an end carried before the claim registered.
 *
 * The deferred pass of a run with no reply comes before the same end published again
 * (`:7330-7355`); that end stays a republication, since a run with no reply goes on from its end
 * in no other way.
 *
 * It counts no starts against ends, because the two need not pair: a manual compaction of a
 * running run takes the session off the agent's events before it aborts that run, so that run's
 * end never comes (`session/session-maintenance.ts:1477-1479`).
 */
export function createRunEnds() {
  /** The last message of the newest end, while the host went on from that end and no run started
   * after it: an end it does not go on from, and a run's start, clear it. */
  let continuingLast: AgentEndMessage | undefined;
  /** Whether the saved end waited on a job or took a hook continuation
   * (`session/agent-session.ts:7274-7282, 7425-7438` at the pinned tag). */
  let continuingKind: "job" | "hook" | undefined;
  /** This set holds the assistant messages carried by earlier ends that the plugin recorded for
   * its claim. */
  const knownReplies = new WeakSet<object>();
  /** A `session_stop` pass came since the last end, and whether it carried no reply of its run's
   * own. */
  let passSeen = false;
  let passHadNoReply = false;

  return {
    /** `agent_start` drops the saved end, as the host does (`session/agent-session.ts:5774-5777`
     * at the pinned tag).
     * A job's result can start a run after an async-wait end (`:7262-7278`). If the cost cap stops
     * that run before its model call (`:4735-4740`), its pass has no reply (`:7393`) and its end
     * carries the same last message. Without the clear, that end reads as a republication.
     * A start also clears any pass that no end followed: the host publishes no end after a
     * deferred pass during which a wake came (`:7347-7353`), so that pass is no later run's. */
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
