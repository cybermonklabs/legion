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
 * A run that ends before it appends any message carries the last message object of the end
 * before it, because the host publishes the whole context (`:6178, 6190, 7218`): a
 * `beforeModelCall` stop such as the cost cap (`:4031, 4719-4724`), or an expired deadline
 * (`agent/src/agent-loop.ts:1340-1344, 1526-1561`). Its last assistant message is the run before
 * it's, too. The host tells such a run apart: it takes the route `no-assistant-message`
 * (`:6199-6207`) and runs its `session_stop` pass with no `last_assistant_message` (`:6186,
 * 7367`) before it publishes its end (`:7258-7268`), so the pane hears that pass first
 * (`stopPassed`). That end is the run's own, with no reply of its own (`"no-reply"`), also when a
 * retry's start reached the pane before the end it retries (`:6420-6422`), where no start comes
 * between the two ends. One case is the republication all the same: a run with no reply that the
 * host deferred while it waited on a background job, whose first end it published with
 * `awaitingAsyncWork` and no pass, and whose deferred pass has no reply either (`:7241-7257,
 * 7296-7324`); a run with no reply goes on from its end in no other way. An end with no pass
 * before it keeps the reading by message identity.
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
  /** The `session_stop` pass before the next end carried no reply of its run's own. */
  let passHadNoReply = false;

  return {
    /** `agent_start`: no end after it republishes one before it, and a pass that no end followed
     * (a deferred pass the host published no end for) belongs to no run after it. */
    started(): void {
      continuingLast = undefined;
      passHadNoReply = false;
    },
    /** `session_stop`: whether the run whose end comes next appended a reply of its own. */
    stopPassed(lastAssistantMessage: unknown): void {
      passHadNoReply = lastAssistantMessage === undefined;
    },
    /** `agent_end`: what this end is, which the pass before it decides where it had no reply. */
    ended(event: AgentEndEvent): RunEnd {
      const last = event.messages?.at(-1);
      const repeats = last !== undefined && last === continuingLast;
      const noReply = passHadNoReply;
      passHadNoReply = false;
      const end: RunEnd =
        repeats && (!noReply || continuingAwaitsJob) ? "republished" : noReply ? "no-reply" : "own";
      continuingLast = event.willContinue === true ? last : undefined;
      continuingAwaitsJob = event.willContinue === true && event.awaitingAsyncWork === true;
      return end;
    },
  };
}
