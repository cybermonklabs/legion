import { messageFor } from "@legion/envoy-client/errors";
import {
  type FallbackChainContext,
  type FallbackChainLog,
  modelSelector,
} from "@legion/pi-shared/fallback-chain";
import type {
  AgentEndEvent,
  HostModel,
  ModelChangeEntry,
  RetryFallbackAppliedEvent,
  SessionContext,
} from "@legion/pi-shared/pi-types";
import { classifyTurnEnd, lastAssistantMessage } from "@legion/pi-shared/provider-refusal";
import { createRunEnds, turnGoesOn } from "./turn-end";

/**
 * The session's model after a content filter refused a Legion role's turn (INFRA-956 R1): the
 * next request goes to the next model of Oh My Pi's fallback chain, in the same session.
 *
 * Oh My Pi's router keeps every cooldown and makes every return (LINUX-2309's member,
 * `ctx.models.recordFallback` and `ctx.models.cooldownUntil`): the model that failed cools for a
 * fixed time, and the first turn after that cooldown ends goes back to the session's own model
 * (dispatch://LINUX-2296/comment/7ff463a6-225f-4e14-9e4b-3f213e7eff98). This runner keeps no
 * clock, no deadline, no record and no return. It takes one step of its own, for a content filter
 * the host left where it is (a refusal after the model sent text): it passes over each model the
 * host says is cooling (`cooldownUntil`), sets the next one, and tells the host which model it
 * left (`recordFallback`), which the host cools and later returns to. A fallback the host applies
 * itself is the host's alone; its event only tells a settled turn that the host already walked.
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
  readonly sessionManager: {
    readonly getBranch?: () => readonly unknown[];
  };
  readonly models?: SessionContext["models"];
  readonly modelRegistry?: SessionContext["modelRegistry"];
}

export interface ModelFallbackDeps {
  /** `pi.setModel`: switches the session's model as `/model` does, and answers false when no
   * credential of this session serves it. */
  readonly setModel: (model: HostModel) => Promise<boolean>;
  /** Epoch ms, which a cooldown end the host names (`cooldownUntil`) is read against. */
  readonly now: () => number;
  /** `nextFallbackModel` (`@legion/pi-shared/fallback-chain`): the first model of this one's list
   * in the deployment's own `retry.fallbackChains` that `passOver` does not pass over. */
  readonly nextModel: (
    ctx: FallbackChainContext,
    model: HostModel,
    passOver: (candidate: HostModel) => boolean
  ) => Promise<HostModel | undefined>;
  readonly log: FallbackChainLog;
}

export interface ModelFallback {
  /** The host's `retry_fallback_applied`: the host walked the chain itself, for a refusal or an
   * error, and keeps that fallback's cooldown and return. The event only tells a settled turn that
   * the host walked, so the runner does not step down a second time for the same refusal. */
  readonly hostWalked: (event: RetryFallbackAppliedEvent, ctx: ModelFallbackContext) => void;
  /** The host's `agent_start` of one of this pane's own runs. The host drops a deferred end when a
   * run starts, so no end after it repeats an end before it (`createRunEnds` in `./turn-end`). */
  readonly runStarted: () => void;
  /** The host's `session_stop` pass tells whether the run produced a reply of its own. */
  readonly stopPassed: (lastAssistantMessage: unknown) => void;
  /** The host's `agent_end`: a turn that has settled, which the provider ended cleanly, with a
   * content filter, or with some other failure. That is every end but one the host goes on from
   * itself; an end that waits only on a background job's result has settled. An end the pinned
   * host publishes again (`createRunEnds`) is not read when the end it repeats was read: that
   * would step the session down a second time for the same refusal. It is read when the end it
   * repeats went on, as when the host drops the retry it had scheduled for a refusal: it is then
   * the run's first settled end. If the host already walked for that refusal, the plugin keeps
   * that step and does not take another. A run with no reply of its own (`createRunEnds`) does
   * not walk the fallback chain. */
  readonly turnSettled: (event: AgentEndEvent, ctx: ModelFallbackContext) => Promise<void>;
}

/** The newest `model_change` on the branch and the one before it. The entry before says which
 * model a fallback left. */
interface NewestChange {
  readonly entry: ModelChangeEntry;
  readonly previous: ModelChangeEntry | undefined;
}

/** A `model_change` as `getBranch()` hands it back (`ModelChangeEntry`, `src/pi-types.ts`). The
 * branch is read as `unknown`, field by field, as `provider-refusal.ts` reads its message: a host
 * whose entry shape differs leaves the fallback unclaimed rather than throwing in a handler. */
function isModelChange(entry: unknown): entry is ModelChangeEntry {
  return (
    typeof entry === "object" &&
    entry !== null &&
    "type" in entry &&
    entry.type === "model_change" &&
    "id" in entry &&
    typeof entry.id === "string" &&
    entry.id !== ""
  );
}

/** A step of a walk down the chain, as against every other `model_change`. Before a walk of the
 * session's own the host appends an entry naming the new model with `role: "fallback"` and
 * `resolvedModelIsFallback: true`; its own restore appends `role: "fallback"` with
 * `resolvedModelIsFallback: false`, and the operator's `/model`, the plugin's own `setModel` and
 * an advisor's failover are none of the three. */
function isLiveFallback(entry: ModelChangeEntry): boolean {
  return entry.role === "fallback" && entry.resolvedModelIsFallback === true;
}

/** The index of the newest `model_change` before `end`, or -1 when the branch holds none. */
function modelChangeBefore(branch: readonly unknown[], end: number): number {
  for (let index = Math.min(end, branch.length) - 1; index >= 0; index -= 1) {
    if (isModelChange(branch[index])) return index;
  }
  return -1;
}

function sameModel(a: HostModel | undefined, b: HostModel | undefined): boolean {
  return a !== undefined && b !== undefined && a.provider === b.provider && a.id === b.id;
}

/** Whether the host cools `model` past `now` (`ctx.models.cooldownUntil`); never on a host that
 * names no cooldown. */
function hostCools(ctx: ModelFallbackContext, model: HostModel, now: number): boolean {
  const until = ctx.models?.cooldownUntil?.(model);
  return until !== undefined && Number.isFinite(until) && until > now;
}

/** The newest `model_change` the branch holds with the one before it, or undefined when it holds
 * none this build reads. */
function newestModelChange(ctx: ModelFallbackContext): NewestChange | undefined {
  const branch = ctx.sessionManager.getBranch?.() ?? [];
  const at = modelChangeBefore(branch, branch.length);
  if (at < 0) return undefined;
  const entry = branch[at];
  if (!isModelChange(entry)) return undefined;
  const before = branch[modelChangeBefore(branch, at)];
  return { entry, previous: isModelChange(before) ? before : undefined };
}

export function createModelFallback(deps: ModelFallbackDeps): ModelFallback {
  /** Every `model_change` entry an event has already claimed, so a second event — an advisor's
   * that follows the session's own onto the same model — does not claim it again. */
  const claimed = new Set<string>();
  /** The fallback the host applied since the last settled turn: the `model_change` entry its walk
   * wrote, and whether the event said what it walked for. An event that named a reason has
   * already answered the refusal it walked, so a filter that settles after it is another one,
   * unless the end is the host's republication of the original refusal. */
  let appliedThisTurn: { readonly entryId: string; readonly reasoned: boolean } | undefined;
  /** The pane's runs' ends, which tell an end the host publishes again (`./turn-end`). */
  const runEnds = createRunEnds();
  /** Whether the last end read was a settled one, which this runner read; the host's republish
   * of that end is then not read again. */
  let lastEndSettled = false;

  /**
   * The event's own fallback, or undefined when it is not this session's.
   *
   * Ported from the reference extension (sjawhar/dotfiles `omp/extensions/fallback-event.ts`),
   * whose reasoning holds here. Oh My Pi emits `retry_fallback_applied` from two places: its turn
   * recovery, when it moves the session's own model down `retry.fallbackChains`, and its advisor
   * runtime, when an advisor's own model fails over. The payloads look the same, and an advisor's
   * step leaves the session's model alone. Before the first kind the host appends a
   * `model_change` naming the new model with `role: "fallback"` and `resolvedModelIsFallback:
   * true`; the advisor path appends nothing, and the host's own restore appends `role: "fallback"`
   * with `resolvedModelIsFallback: false`. So an event is the session's own when the newest
   * `model_change` on the branch is such an entry, resolves to the event's `to`, has not been
   * claimed by an earlier event, and follows a `model_change` naming the event's `from`. The last
   * two close two holes: an advisor event that follows a session fallback onto the same model
   * finds the entry claimed, and one that lands between the host appending the entry and emitting
   * the session's event names the wrong `from`.
   */
  const ownFallback = (
    event: RetryFallbackAppliedEvent,
    ctx: ModelFallbackContext
  ): NewestChange | undefined => {
    const resolve = ctx.models?.resolve;
    if (resolve === undefined) return undefined;
    const change = newestModelChange(ctx);
    if (change === undefined) return undefined;
    const { entry, previous } = change;
    if (entry.model === undefined) return undefined;
    if (!isLiveFallback(entry)) return undefined;
    if (claimed.has(entry.id)) return undefined;
    if (!sameModel(resolve(event.to), resolve(entry.model))) return undefined;
    const beforeModel = previous?.model === undefined ? undefined : resolve(previous.model);
    const fromModel = resolve(event.from);
    // Lenient when either side resolves to nothing: a missed fallback costs more than this race.
    if (beforeModel !== undefined && fromModel !== undefined && !sameModel(beforeModel, fromModel))
      return undefined;
    claimed.add(entry.id);
    return change;
  };

  /**
   * The chain walk's context, or undefined when this host exposes no registry to walk with. The
   * host's own `ModelRegistry` methods read its private state, so each is called on the registry
   * rather than handed over detached.
   */
  const chainContext = (ctx: ModelFallbackContext): FallbackChainContext | undefined => {
    const registry = ctx.modelRegistry;
    const models = ctx.models;
    if (models === undefined) return undefined;
    if (registry?.find === undefined || registry.hasProvider === undefined) return undefined;
    return {
      modelRegistry: {
        find: (provider, id) => registry.find?.(provider, id),
        hasProvider: (provider) => registry.hasProvider?.(provider) === true,
      },
      models,
      log: deps.log,
    };
  };

  /**
   * The plugin's own step down the chain, for a content filter the host did not walk: the host
   * leaves a refusal that lands after the model has already sent text where it is
   * (`turn-recovery.ts:2177-2211` and `:3605-3615` at tag `v18.18.6-sami.20261130-161159`).
   *
   * The step walks the list of the model that refused, and passes over every model of it the host
   * cools (`cooldownUntil`): a chain that leads back to a model that failed earlier, such as Sol's
   * to Opus and Opus's to Sol, would otherwise put the session back on that model before its
   * cooldown is over. A model passed over hands the step to the next entry of the same list, never
   * to that model's own list (`nextFallbackModel`). Where every model of the list is cooling, the
   * session stays where it is. After the switch the host is told which model failed
   * (`recordFallback`, with the provider's error text): it cools that model and makes the return.
   */
  const walkChain = async (
    ctx: ModelFallbackContext,
    current: HostModel,
    reason: string | undefined
  ): Promise<void> => {
    const selector = modelSelector(current);
    const chain = chainContext(ctx);
    if (chain === undefined) {
      deps.log.warn(
        "legion: a content filter refused this turn and this host exposes no model registry",
        { model: selector }
      );
      return;
    }
    const now = deps.now();
    const cooling: string[] = [];
    const next = await deps.nextModel(chain, current, (candidate) => {
      if (sameModel(candidate, current)) return true;
      const cools = hostCools(ctx, candidate, now);
      if (cools) cooling.push(modelSelector(candidate));
      return cools;
    });
    if (next === undefined) {
      deps.log.warn(
        cooling.length === 0
          ? "legion: a content filter refused this turn and the chain has no next model"
          : "legion: a content filter refused this turn and every next model of the chain is in its cooldown",
        { model: selector, inCooldown: cooling }
      );
      return;
    }
    if (!(await deps.setModel(next))) {
      deps.log.warn("legion: the next model of the chain could not be set; staying on this one", {
        model: selector,
        next: modelSelector(next),
      });
      return;
    }
    ctx.models?.recordFallback?.(current, reason === undefined ? undefined : { reason });
  };

  const settled = async (
    event: AgentEndEvent,
    ctx: ModelFallbackContext,
    republished: boolean
  ): Promise<void> => {
    // The host is about to go on with this turn itself (`turnGoesOn`), so it has not settled;
    // acting on it would step the session down twice (`session/agent-session.ts:6487-6495` at the
    // pinned tag). An end that waits only on a background job's result has settled, and the job's
    // result starts the next turn on the model this end leaves the session on.
    //
    // One window stays open there. The host does not wait for this handler (it fires the
    // extensions' `agent_end` without awaiting them, `session/agent-session.ts:7239` at the pinned
    // tag), and it picks each request's model before that request's `context` hook runs
    // (`agent/src/agent-loop.ts:2092-2095`). What a request does wait for is a switch already under
    // way: `pi.setModel` runs the switch inside `trackModelSwitch`
    // (`session/model-controls.ts:329-351`), and each main request waits for it before the host
    // reads its model (`settleModelSwitch`, `session/session-tools.ts:2406-2417`, a hook that
    // `agent-session.ts:4007` registers and `agent-loop.ts:1471` runs before each model call). So a
    // request of a run a job's result starts goes to the model that refused only when the host
    // selects it before the switch has started: while the walk below still awaits the chain's next
    // model, the model's key or its metadata (`refreshSelectedModelMetadata`,
    // `model-controls.ts:325`, which for a local backend can wait on the network), every request
    // selected meanwhile takes the old model, so there is no bound of one request; a request
    // selected once the tracked switch has started waits for it and takes the new one. Measured on
    // 2026-11-21 on Oh My Pi 18.18.6-sami.20261119-162325, a build whose requests did not wait for
    // a switch, with a job that had already ended when the refused turn ended, the result's first
    // request went to the next model in 5 of 5 runs. What would close the window is in the host:
    // awaiting the extensions' `agent_end` handlers before it starts the run a background job's
    // result asks for.
    if (turnGoesOn(event)) return;
    const applied = appliedThisTurn;
    appliedThisTurn = undefined;
    if (classifyTurnEnd(event).kind !== "content-filter") return;
    // A host build whose `retry_fallback_applied` carried no reason: the walk already happened
    // for this filter, and the host keeps its cooldown, so the session steps down no further.
    if (applied?.reasoned === false) return;
    // A dropped retry republishes the original end, not a reply from the fallback model
    // (`session/agent-session.ts:7291-7298, 7341-7352` at the pinned tag). When the host already
    // walked for this refusal, it needs no second step.
    if (republished && applied !== undefined) return;
    // Every other filter that ended a settling turn is one no fallback was applied **for**, and
    // the plugin steps the session down itself. A refusal of the fallback model after the host
    // walked an earlier one in the same turn is one of those: the host's own event said what that
    // walk was for, so this message is the session's second refusal, on the model it just moved
    // to, and leaving it alone would send the next request to the model that had refused it.
    const current = ctx.models?.current?.();
    if (current === undefined) {
      deps.log.warn("legion: a content filter refused this turn and this host names no model");
      return;
    }
    await walkChain(ctx, current, lastAssistantMessage(event)?.errorMessage);
  };

  /** What a handler does with a failure of its own: one warning, and the host's event is over. */
  const contained = (what: string, error: unknown): void => {
    deps.log.warn(`legion: the model fallback runner failed to ${what}`, {
      error: messageFor(error),
    });
  };

  return {
    hostWalked: (event, ctx) => {
      try {
        const own = ownFallback(event, ctx);
        if (own === undefined) return;
        // Reading the event is what tells a settled turn that the host walked: after an event
        // that named its reason, a filter that ends the turn is a second refusal and `settled`
        // steps the session down for it, unless the host republishes the original refusal after
        // dropping the retry.
        appliedThisTurn = { entryId: own.entry.id, reasoned: event.reason !== undefined };
      } catch (error) {
        contained("read a fallback the host applied", error);
      }
    },
    runStarted: runEnds.started,
    stopPassed: runEnds.stopPassed,
    turnSettled: async (event, ctx) => {
      const end = runEnds.ended(event);
      const republished = end === "republished";
      if (republished && lastEndSettled) return;
      lastEndSettled = !turnGoesOn(event);
      if (end === "no-reply") {
        appliedThisTurn = undefined;
        return;
      }
      try {
        await settled(event, ctx, republished);
      } catch (error) {
        contained("read how the provider ended this turn", error);
      }
    },
  };
}
