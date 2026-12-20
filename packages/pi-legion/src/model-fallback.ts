import { messageFor } from "@legion/envoy-client/errors";
import type {
  AgentEndEvent,
  AgentEndMessage,
  HostModel,
  SessionContext,
} from "@legion/pi-shared/pi-types";
import {
  classifyProviderTurn,
  classifyTurnEnd,
  lastAssistantMessage,
  type ProviderTurnOutcome,
} from "@legion/pi-shared/provider-refusal";
import { createRunEnds, turnGoesOn } from "./turn-end";

/**
 * A content filter's refusal of a Legion role's turn (INFRA-956 R1) that Oh My Pi left where it
 * is, recorded with Oh My Pi as a failure of the model that served the turn.
 *
 * Oh My Pi's router chooses the route each run of the session serves on, and keeps every cooldown
 * (LINUX-2309's member): when a model fails a turn, the turn goes on in the same session on the
 * next model of the chain that is not cooling, the failed model cools for a fixed time, and the
 * first turn after that cooldown ends serves on the session's own model again: the run on the
 * fallback ends before that turn's request, as one the host goes on from, and the task goes on in
 * a new run on the session's own model (`#returnToRequestedModel`). Oh My Pi does not classify
 * one failure: a content filter that ends a reply after the model sent text. A reply that holds
 * shown text cannot be sent again, so Oh My Pi ends the turn there and cools nothing
 * (`#hasReplayUnsafeOutput`, `session/turn-recovery.ts`). A refusal Oh My Pi does read goes on in
 * a new run, so its end is not settled (`turnGoesOn`); a content filter that ends a settled turn
 * is one Oh My Pi left where it is, or one whose walk found no route to go on to. This runner
 * records each with Oh My Pi (`ctx.models.recordFailure`) and does nothing else: Oh My Pi cools the
 * model's route for the backoff the reason reads as, and never shortens a later cooldown the route
 * already has, and its router chooses the route of the session's next run. The runner keeps no
 * clock and no deadline, writes nothing into the transcript, sets no model and makes no return (R4
 * of dispatch://LINUX-2309/spec).
 *
 * It records no OpenAI `cyber_policy` refusal (`recordable`). That refusal is about the content
 * of the one request OpenAI refused, not about the route: Oh My Pi cools no route for it and keeps
 * nothing of it past that request (`RefusalWalk`, `packages/ai/src/refusal-walk.ts` at the pinned
 * tag), and a record would cool the route for every call of the process, the role's task
 * subagents included.
 *
 * Every collaborator is a field of `ModelFallbackDeps`, the shape
 * `packages/pi-shared/src/phase-reminder.ts` has: this module imports nothing of Oh My Pi, so a
 * unit test drives it with no host, and `packages/pi-legion/extensions/legion.ts` is the only
 * file that knows what `pi` is.
 *
 * Nothing here throws out of a host event handler: every failure is one `log.warn` and a return.
 */

/** The slice of the host's session context this runner reads; a `SessionContext`
 * (`@legion/pi-shared/pi-types`) is one, and a unit test builds one by hand. */
export interface ModelFallbackContext {
  readonly models?: SessionContext["models"];
}

export interface ModelFallbackDeps {
  /** Where a failure of the runner's own goes (`logger` from `@oh-my-pi/pi-utils` in production). */
  readonly log: {
    readonly warn: (message: string, context?: Record<string, unknown>) => void;
  };
}

export interface ModelFallback {
  /** The host's `agent_start` of one of this pane's own runs. The host drops a deferred end when a
   * run starts, so no end after it repeats an end before it (`createRunEnds` in `./turn-end`). */
  readonly runStarted: () => void;
  /** The host's `assistant_message`: a reply the provider's stream ended, while the run that
   * produced it still runs on its route (`AssistantMessageEvent`, `@legion/pi-shared/pi-types`).
   * A reply a content filter ended keeps that route, `ctx.models.current()` then, for the end
   * that settles its turn. */
  readonly replyFinalized: (reply: AgentEndMessage, ctx: ModelFallbackContext) => void;
  /** The host's `session_stop` pass tells whether the run produced a reply of its own. */
  readonly stopPassed: (lastAssistantMessage: unknown) => void;
  /** The host's `agent_end`: a turn that has settled, which the provider ended cleanly, with a
   * content filter, or with some other failure. That is every end but one the host goes on from
   * itself, which is the host's own: it sends the turn again or a hook continues it. An end that
   * waits only on a background job's result has settled. An end the host publishes again
   * (`createRunEnds`) is not read when the end it repeats was read: that would record the same
   * refusal twice. It is read when the end it repeats went on, as when the host drops the retry it
   * had scheduled: it is then the run's first settled end. A run with no reply of its own
   * (`createRunEnds`) records nothing. */
  readonly turnSettled: (event: AgentEndEvent, ctx: ModelFallbackContext) => void;
}

/** How many refused replies' routes the runner keeps for ends it has not read. A refusal the host
 * goes on from itself is never read at an end, so the oldest route goes first. */
const KEPT_REFUSED_ROUTES = 16;

/** One reply: the provider and model it names, and when the host made it. */
const replyKey = (reply: AgentEndMessage): string =>
  `${reply.provider}/${reply.model}@${reply.timestamp}`;

/** Whether this runner records a turn that ended so: a content filter, but OpenAI's
 * `cyber_policy` refusal. A type guard, so a caller reads the filter's `category` after it. */
const recordable = (
  outcome: ProviderTurnOutcome
): outcome is Extract<ProviderTurnOutcome, { kind: "content-filter" }> =>
  outcome.kind === "content-filter" && outcome.category !== "cyber_policy";

export function createModelFallback(deps: ModelFallbackDeps): ModelFallback {
  /** The pane's runs' ends, which tell an end the host publishes again (`./turn-end`). */
  const runEnds = createRunEnds();
  /** Whether the last end read was a settled one, which this runner read; the host's republish
   * of that end is then not read again. */
  let lastEndSettled = false;
  /** The route that produced each refused reply whose end has not been read, by `replyKey`,
   * oldest first. */
  const refusedRoutes = new Map<string, HostModel>();

  /**
   * A settled end: a content filter that ended it is recorded as a failure of the route that
   * produced the refused reply, the whole route, its `@upstream` included, as the host showed it
   * when it finalized that reply (`replyFinalized`). Neither `ctx.models.current()` now nor a model
   * rebuilt from the reply's provider and id is that route: the host emits `agent_end` to
   * extensions without awaiting them (`AgentSession.#settleAgentEnd`), so by the time this
   * handler runs the next run may serve on another route, and an `@upstream` selection is a model
   * whose id names no upstream, so a lookup by provider and id finds the route without it. The
   * record counts from the first run whose route the router chooses after it.
   */
  const settled = (event: AgentEndEvent, ctx: ModelFallbackContext): void => {
    const outcome = classifyTurnEnd(event);
    if (!recordable(outcome)) return;
    const reply = lastAssistantMessage(event);
    const key = reply === undefined ? undefined : replyKey(reply);
    const route = key === undefined ? undefined : refusedRoutes.get(key);
    if (key !== undefined) refusedRoutes.delete(key);
    const models = ctx.models;
    if (models?.recordFailure === undefined) {
      deps.log.warn("legion: a content filter refused this turn and this host records no failure");
      return;
    }
    if (route === undefined) {
      deps.log.warn("legion: a content filter refused this turn and the host showed no route");
      return;
    }
    // A refusal whose reply carries no error text is recorded under the filter's category.
    const text = reply?.errorMessage?.trim();
    const category = outcome.category === undefined ? "" : ` (${outcome.category})`;
    models.recordFailure(route, {
      reason: text === undefined || text === "" ? `content filter${category}` : text,
    });
  };

  return {
    runStarted: runEnds.started,
    replyFinalized: (reply, ctx) => {
      if (ctx.models?.recordFailure === undefined) return;
      if (!recordable(classifyProviderTurn(reply))) return;
      const route = ctx.models.current();
      if (route === undefined) return;
      refusedRoutes.set(replyKey(reply), route);
      const oldest = refusedRoutes.keys().next().value;
      if (refusedRoutes.size > KEPT_REFUSED_ROUTES && oldest !== undefined) {
        refusedRoutes.delete(oldest);
      }
    },
    stopPassed: runEnds.stopPassed,
    turnSettled: (event, ctx) => {
      const end = runEnds.ended(event);
      if (end === "republished" && lastEndSettled) return;
      const goesOn = turnGoesOn(event);
      lastEndSettled = !goesOn;
      if (goesOn || end === "no-reply") return;
      try {
        settled(event, ctx);
      } catch (error) {
        deps.log.warn("legion: the model fallback runner failed to record a refusal", {
          error: messageFor(error),
        });
      }
    },
  };
}
