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

/**
 * Tells the host's republished `agent_end` from a run's own end, for one pane. The host saves for
 * a second publication only an end it goes on from (`willContinue`, `awaitingAsyncWork` among
 * them, `session/agent-session.ts:7253-7257, 7272-7284` at the pinned tag), and it publishes the
 * saved end with a copy of its array that holds the same message objects (`:7218, 7282, 7321`).
 * A run that appends a message ends on a new last message. A run that ends before it appends a
 * message carries the previous end's last message object (`:6178, 6190, 7218`). An expired
 * deadline or a `beforeModelCall` stop can end a run this way (`agent/src/agent-loop.ts:1340-1344,
 * 1526-1561`), as when the cost cap stops the first model call (`session/agent-session.ts:4031,
 * 4719-4724`).
 *
 * When the end before it set `willContinue` and both carry the same last message object, only
 * an `agent_start` between those ends tells a new run from a republication. The host drops its
 * saved end when a run starts (`:5756-5761`).
 *
 * A retry's start can reach the pane before the end it retries (`:6420-6422, 7212-7229`). No
 * start then comes between those ends, so a retry that a gate stops before it appends a message
 * reads as a republication. The reporter posts no outcome for the retry if it posted one for
 * the retried end (`./turn-outcome`). This is a known limit: counting starts against ends would
 * miss every republication after a start whose end never comes. A manual compaction of a running
 * run takes the session off the agent's events before it aborts that run, so that run's end never
 * comes (`session/session-maintenance.ts:1442-1444`).
 */
export function createRunEnds() {
  /** The last message of the newest end the host went on from, while no run started after it. */
  let continuingLast: AgentEndMessage | undefined;

  return {
    /** Clears the saved message on `agent_start` so a run that appends no message is not read
     * as a republication of the end before it. */
    started(): void {
      continuingLast = undefined;
    },
    /** `agent_end`: whether this end is the host's republication of the end before it. */
    ended(event: AgentEndEvent): boolean {
      const last = event.messages?.at(-1);
      const republished = last !== undefined && last === continuingLast;
      continuingLast = event.willContinue === true ? last : undefined;
      return republished;
    },
  };
}
