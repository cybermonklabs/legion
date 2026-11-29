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
 * Match ends to starts for one pane. Oh My Pi can start an empty-stop retry before it publishes
 * the retried run's end (`session/agent-session.ts:6420-6422,7212-7229` at
 * v18.18.6-sami.20261128-225428). Count every start whose end has not arrived yet.
 *
 * An end republishes the previous one only if:
 * - No run is open. A new run clears the deferred end (`:5756-5761`).
 * - The previous end set `willContinue`. Only that path saves an end for republication,
 *   including when it sets `awaitingAsyncWork` (`:7253-7257,7272-7284`).
 * - Both ends have the same last message object. The host copies only the array, not its
 *   messages (`:7218,7282,7321`). A new last message identifies a new run even if its start
 *   has not arrived yet.
 */
export function createRunEnds() {
  let open = 0;
  let previousContinued = false;
  let previousLast: AgentEndMessage | undefined;

  return {
    started(): void {
      open += 1;
    },
    ended(event: AgentEndEvent): { republished: boolean; runUnderWay: boolean } {
      const last = event.messages?.at(-1);
      const republished =
        open === 0 && previousContinued && last !== undefined && last === previousLast;
      if (open > 0) open -= 1;
      previousContinued = event.willContinue === true;
      previousLast = last;
      return { republished, runUnderWay: open > 0 };
    },
  };
}
