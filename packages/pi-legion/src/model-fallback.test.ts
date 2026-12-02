import { beforeEach, describe, expect, setSystemTime, test } from "bun:test";
import { renameSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import {
  type FallbackCooldownState,
  LEGION_FALLBACK_ENTRY,
  recordedFallbackCooldown,
} from "@legion/pi-shared/fallback-cooldown";
import type { AgentEndEvent, HostModel } from "@legion/pi-shared/pi-types";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import {
  createModelFallback,
  FALLBACK_CLOCK_FILE,
  fallbackClock,
  type ModelFallbackContext,
} from "./model-fallback";

/**
 * The model fallback runner against fake deps and a fake session context: no Oh My Pi, no pane.
 * The host's own behaviour the runner leans on is written into the fixture — `pi.setModel`
 * appends an ordinary `model_change` and the host's walk appends a fallback claim — so a test
 * reads as the sequence the pane would see.
 */

const OPUS = "anthropic/claude-opus-5-5";
const SONNET = "anthropic/claude-sonnet-5";
const GPT = "openai/gpt-5.5";
const HOUR = 3_600_000;

function model(selector: string): HostModel {
  const [provider, id] = selector.split("/");
  return { provider: provider ?? "", id: id ?? "" };
}

/** A turn the provider ended with Anthropic's own refusal text. */
const REFUSED = {
  messages: [
    { role: "assistant", stopReason: "error", errorMessage: "Refusal (reasoning_extraction): no" },
  ],
} as const;
/** The same refusal ending another run: a new message object, as each run's own reply is. A run
 * whose end carries the run before's reply object appended none (`createRunEnds`). */
function refusedAgain(): AgentEndEvent {
  return { messages: REFUSED.messages.map((message) => ({ ...message })) };
}
const CLEAN = { messages: [{ role: "assistant", stopReason: "stop" }] } as const;
const OVERLOADED = {
  messages: [{ role: "assistant", stopReason: "error", errorMessage: "529 Overloaded" }],
} as const;

let entries = 0;

/** The longest delay a Bun timer holds: one past it runs after 1 ms, which the fixture's timer
 * does too, so a test sees what a timer the runner asks for does on the real runtime. */
const BUN_LONGEST_TIMER_MS = 2_147_483_647;

function fixture(startOn = OPUS, limits = { baseMs: HOUR, maxMs: 8 * HOUR }) {
  const branch: unknown[] = [];
  const setModelCalls: string[] = [];
  const setThinkingLevelCalls: string[] = [];
  const saved: FallbackCooldownState[] = [];
  const warnings: string[] = [];
  /** The model below each selector in this deployment's chain. */
  const chain = new Map<string, string>();
  /** Selectors the host itself holds suppressed. */
  const suppressed = new Set<string>();
  /** Selectors this session can use no model for. */
  const unresolvable = new Set<string>();
  /** Every model below a selector in this deployment's chain, in order, where a case names more
   * than the one `chain` holds. */
  const chainList = new Map<string, string[]>();
  /** The family the host's catalog gives each selector; a selector absent here names none. */
  const families = new Map<string, string>();
  /** The default thinking level a selector's model names (`thinking.defaultLevel`); a selector
   * absent here names none. */
  const defaultLevels = new Map<string, string>();
  const hostModel = (selector: string): HostModel => {
    const family = families.get(selector);
    return family === undefined
      ? model(selector)
      : { ...model(selector), identity: { class: family } };
  };
  const live = {
    now: 1_000_000_000,
    current: startOn,
    /** The session's thinking level, as the newest `thinking_level_change` names it. */
    thinkingLevel: undefined as string | undefined,
    setModelAnswers: true,
    /** Whether the pane is on this session when a timer fires. */
    onPane: true,
    /** The session the context is on, which `getSessionId` reads live. */
    sessionId: "session-a",
    /** Whether the pane runs no turn now, which `isIdle` reads live. */
    idle: true,
    /** Whether a message waits to steer or follow the turn, which `hasPendingMessages` reads. */
    pending: false,
    /** A switch of the model calls this once it has started, then waits for `setModelHeld`, when
     * either is set. */
    onSetModel: undefined as (() => void) | undefined,
    setModelHeld: undefined as Promise<void> | undefined,
  };
  /** Every callback the runner handed the host's timer, with the delay it asked for and the
   * moment the timer runs, in order. */
  const timers: {
    readonly callback: () => Promise<void>;
    readonly delayMs: number;
    readonly at: number;
  }[] = [];

  /** One `model_change` as the host appends it, and its id. Every entry carries the time it was
   * written, as the host stamps them all (`SessionEntryBase`, `session/session-entries.ts` at
   * the pinned tag). */
  const append = (to: string, role: string, fallback: boolean): string => {
    entries += 1;
    const id = `entry-${entries}`;
    branch.push({
      type: "model_change",
      id,
      timestamp: new Date(live.now).toISOString(),
      model: to,
      role,
      resolvedModelIsFallback: fallback,
    });
    live.current = to;
    return id;
  };

  /** One `thinking_level_change` as the host appends it (`setThinkingLevel`,
   * `session/model-controls.ts` at the pinned tag): the level a turn runs at, and the one
   * the session chose, which is `auto` while the host picks the level each turn. */
  const appendLevel = (level: string, configured = level): void => {
    entries += 1;
    branch.push({
      type: "thinking_level_change",
      id: `entry-${entries}`,
      timestamp: new Date(live.now).toISOString(),
      thinkingLevel: level,
      configured,
    });
    live.thinkingLevel = configured;
  };

  const ctx: ModelFallbackContext = {
    sessionManager: { getBranch: () => branch, getSessionId: () => live.sessionId },
    isIdle: () => live.idle,
    hasPendingMessages: () => live.pending,
    models: {
      list: () => [],
      current: () => hostModel(live.current),
      resolve: (spec) => (unresolvable.has(spec) ? undefined : hostModel(spec)),
    },
    modelRegistry: {
      // The chain walk itself is the `nextModel` dep here, so the lookup is never consulted; it
      // is present because the runner refuses to walk a host that exposes no registry.
      find: () => undefined,
      hasProvider: () => true,
      isSelectorSuppressed: (selector) => suppressed.has(selector),
    },
  };

  const runner = createModelFallback({
    setModel: async (next) => {
      setModelCalls.push(`${next.provider}/${next.id}`);
      live.onSetModel?.();
      await live.setModelHeld;
      if (!live.setModelAnswers) return false;
      // `pi.setModel` clears the active retry fallback and appends an ordinary `model_change`
      // (`ModelControls.setModel` in `session/model-controls.ts` at the pinned tag), never a
      // fallback claim.
      append(`${next.provider}/${next.id}`, "default", false);
      // It sets the level the model names as its default, and otherwise keeps the level the
      // session runs at; it writes a `thinking_level_change` only for a level that changes
      // (`ModelControls.setModel` in `session/model-controls.ts`).
      const defaultLevel = defaultLevels.get(`${next.provider}/${next.id}`);
      if (defaultLevel !== undefined && defaultLevel !== live.thinkingLevel)
        appendLevel(defaultLevel);
      return true;
    },
    setThinkingLevel: (level) => {
      setThinkingLevelCalls.push(level);
      // The host writes an entry only for a level that changes (`ModelControls.setThinkingLevel`
      // in `model-controls.ts`).
      if (level !== live.thinkingLevel) appendLevel(level);
    },
    // `pi.appendEntry` writes the record as a custom entry on the branch (`extensions/legion.ts`).
    saveState: (state) => {
      saved.push(state);
      branch.push({
        type: "custom",
        id: `record-${saved.length}`,
        customType: LEGION_FALLBACK_ENTRY,
        data: recordedFallbackCooldown(state),
      });
    },
    now: () => live.now,
    limits,
    nextModel: async (_chain, current) => {
      const next = chain.get(`${current.provider}/${current.id}`);
      return next === undefined ? undefined : model(next);
    },
    fallbackModels: async (_chain, current) => {
      const selector = `${current.provider}/${current.id}`;
      const below = chainList.get(selector) ?? [chain.get(selector)].flatMap((next) => next ?? []);
      return below.filter((next) => !unresolvable.has(next)).map(hostModel);
    },
    log: { warn: (message) => void warnings.push(message) },
    // The host's timer, which a test runs when it chooses (`fireTimers`), with no clock involved:
    // as Bun runs a timer, a delay past the longest one it holds runs after 1 ms.
    armTimer: (callback, delayMs) => {
      timers.push({
        callback,
        delayMs,
        at: live.now + (delayMs > BUN_LONGEST_TIMER_MS ? 1 : delayMs),
      });
      return true;
    },
    paneContext: async () => (live.onPane ? ctx : undefined),
  });
  // The pane's session_start: the runner reads the session's state, an empty one here, and the
  // session it is, as the entry restores every claimed session before anything arms it.
  runner.restore(undefined, ctx);

  return {
    branch,
    setModelCalls,
    setThinkingLevelCalls,
    saved,
    warnings,
    chain,
    chainList,
    families,
    defaultLevels,
    suppressed,
    unresolvable,
    live,
    ctx,
    runner,
    /** The `model_change` the host's own fallback walk appends before it emits its event. */
    hostFallback: (to: string) => append(to, "fallback", true),
    /** Any other model change: the operator's `/model`, the host's own restore. */
    modelChange: (to: string) => append(to, "default", false),
    /** A change of the session's thinking level: the host's walk to a model whose selector names
     * one, or the operator's `/thinking`. */
    thinkingLevel: appendLevel,
    /** The state the last save recorded. */
    last: () => saved[saved.length - 1],
    timers,
    /** Runs, in order, every timer due by now, as the host does when its clock reaches them, and
     * answers how many ran. */
    fireTimers: async (): Promise<number> => {
      const due = timers.filter((timer) => timer.at <= live.now);
      for (const timer of due) timers.splice(timers.indexOf(timer), 1);
      for (const timer of due) await timer.callback();
      return due.length;
    },
  };
}

/** The reason the host names on the event when a content filter refused the turn it walked for:
 * what the live pane proof measured (dispatch://INFRA-956 R1). */
const REFUSAL_REASON = "Request failed: Refusal (cyber): Declined";
/** A reason that is no content filter: the busy model the host's own retry handles. */
const BUSY_REASON = "Request failed: 529 Overloaded";

/** The `retry_fallback_applied` payload the host emits for a session's own walk. `reason` is the
 * host's own wording of the error it walked for; a build that names none sends the event with no
 * such field at all. */
function applied(from: string, to: string, role = "default", reason?: string) {
  return { from, to, role, ...(reason === undefined ? {} : { reason }) };
}

beforeEach(() => {
  entries = 0;
});

describe("a fallback the host applied", () => {
  test("names no reason, so it is armed without a cooldown until the turn's end calls it one", () => {
    const pane = fixture();
    const entry = pane.hostFallback(SONNET);

    pane.runner.armFromEvent(applied(OPUS, SONNET), pane.ctx);

    expect(pane.last()?.arming).toEqual({
      restoreTo: OPUS,
      entryId: entry,
      armedAt: pane.live.now,
      dueAt: pane.live.now,
      cause: "other",
      thinkingLevel: "auto",
      fallbackLevel: "auto",
    });
    // Nothing is refused yet, so no selector's wait has doubled.
    expect(pane.last()?.levels).toEqual({});
  });

  test("whose reason names a content filter is armed as a refusal, which waits out its wait", async () => {
    const pane = fixture();
    const entry = pane.hostFallback(SONNET);

    pane.runner.armFromEvent(applied(OPUS, SONNET, "default", REFUSAL_REASON), pane.ctx);

    expect(pane.last()?.arming).toEqual({
      restoreTo: OPUS,
      entryId: entry,
      armedAt: pane.live.now,
      dueAt: pane.live.now + HOUR,
      cause: "refusal",
      thinkingLevel: "auto",
      fallbackLevel: "auto",
    });
    // The level rises as it does for the plugin's own walk: the next refusal waits twice as long.
    expect(pane.last()?.levels).toEqual({ [OPUS]: 2 });

    // The host's own replay of that turn succeeded, so the settled turn reads clean and the
    // arming the event made is the whole of it.
    const saves = pane.saved.length;
    await pane.runner.turnSettled(CLEAN, pane.ctx);
    expect(pane.saved.length).toBe(saves);

    // The host suppresses nothing for a refusal it walked for, so an `other` arming would be
    // handed back at the very next request. This one goes back only once its wait is over.
    await pane.runner.maybeRestore(pane.ctx);
    expect(pane.setModelCalls).toEqual([]);
    pane.live.now += HOUR;
    await pane.runner.maybeRestore(pane.ctx);
    expect(pane.setModelCalls).toEqual([OPUS]);
  });

  // The host republishes the original refusal if the retry it scheduled after a fallback drops
  // (`#processAgentEvent`, `#settleContinuingAgentEnd`, and `#maybeFinishDeferredAgentEnd` in
  // `session/agent-session.ts` at the pinned tag).
  test("does not step down again when the host walked for a refusal and dropped its retry", async () => {
    const pane = fixture();
    pane.chain.set(SONNET, GPT);
    pane.runner.runStarted();
    pane.hostFallback(SONNET);
    pane.runner.armFromEvent(applied(OPUS, SONNET, "default", REFUSAL_REASON), pane.ctx);

    await pane.runner.turnSettled({ ...REFUSED, willContinue: true }, pane.ctx);
    expect(pane.setModelCalls).toEqual([]);

    pane.runner.stopPassed(REFUSED.messages[0]);
    await pane.runner.turnSettled({ messages: [...REFUSED.messages] }, pane.ctx);
    expect(pane.setModelCalls).toEqual([]);
  });

  // The reviewer's own case (dispatch://INFRA-956 R1, round 1): `opus-5-5` refused before any
  // text, which the host walked itself, and then `opus-5` refused after text, which the host
  // leaves where it is. Both refusals land in one turn, and the session must end up one step
  // further down the chain with its return still pointing at the model it started on.
  test("is stepped down again when the fallback model refuses too, and still returns to the model the session started on", async () => {
    const pane = fixture();
    pane.chain.set(SONNET, GPT);
    pane.hostFallback(SONNET);
    pane.runner.armFromEvent(applied(OPUS, SONNET, "default", REFUSAL_REASON), pane.ctx);

    // The host's replay of the turn was refused too, after the model had sent text: a second
    // refusal, of the model the host had just moved the session to, which no fallback was
    // applied for.
    await pane.runner.turnSettled(REFUSED, pane.ctx);

    expect(pane.setModelCalls).toEqual([GPT]);
    expect(pane.last()?.arming).toEqual({
      restoreTo: OPUS,
      entryId: `entry-${entries}`,
      armedAt: pane.live.now,
      dueAt: pane.live.now + 2 * HOUR,
      cause: "refusal",
      thinkingLevel: "auto",
      fallbackLevel: "auto",
    });
    // The walk continued the host's own, so the level that rose is the one of the model the
    // session comes back to, and its wait had already doubled once.
    expect(pane.last()?.levels).toEqual({ [OPUS]: 3 });

    pane.live.now += 2 * HOUR;
    await pane.runner.maybeRestore(pane.ctx);
    expect(pane.setModelCalls).toEqual([GPT, OPUS]);
  });

  test("whose reason names no content filter is armed as any other fallback is", () => {
    const pane = fixture();
    const entry = pane.hostFallback(SONNET);

    pane.runner.armFromEvent(applied(OPUS, SONNET, "default", BUSY_REASON), pane.ctx);

    expect(pane.last()?.arming).toEqual({
      restoreTo: OPUS,
      entryId: entry,
      armedAt: pane.live.now,
      dueAt: pane.live.now,
      cause: "other",
      thinkingLevel: "auto",
      fallbackLevel: "auto",
    });
    expect(pane.last()?.levels).toEqual({});
  });

  test("whose reason names a busy model is stepped down when a filter then ends the turn", async () => {
    const pane = fixture();
    pane.chain.set(SONNET, GPT);
    pane.hostFallback(SONNET);
    pane.runner.armFromEvent(applied(OPUS, SONNET, "default", BUSY_REASON), pane.ctx);

    // The host walked for the overload, not for a filter, so the filter that ends this turn is
    // the fallback model's own refusal and no fallback was applied for it.
    await pane.runner.turnSettled(REFUSED, pane.ctx);

    expect(pane.setModelCalls).toEqual([GPT]);
    expect(pane.last()?.arming).toEqual({
      restoreTo: OPUS,
      entryId: `entry-${entries}`,
      armedAt: pane.live.now,
      dueAt: pane.live.now + HOUR,
      cause: "refusal",
      thinkingLevel: "auto",
      fallbackLevel: "auto",
    });
    expect(pane.last()?.levels).toEqual({ [OPUS]: 2 });
  });

  test("becomes a refusal's when the turn settles on a content filter, and is not walked twice", async () => {
    const pane = fixture();
    const entry = pane.hostFallback(SONNET);
    pane.chain.set(SONNET, GPT);
    pane.runner.armFromEvent(applied(OPUS, SONNET), pane.ctx);

    await pane.runner.turnSettled(REFUSED, pane.ctx);

    // The host walked the chain for this refusal, so the plugin only re-reads the arming.
    expect(pane.setModelCalls).toEqual([]);
    expect(pane.last()?.arming).toEqual({
      restoreTo: OPUS,
      entryId: entry,
      armedAt: pane.live.now,
      dueAt: pane.live.now + HOUR,
      cause: "refusal",
      thinkingLevel: "auto",
      fallbackLevel: "auto",
    });
    // The next refusal of that model waits twice as long.
    expect(pane.last()?.levels).toEqual({ [OPUS]: 2 });
  });

  test("keeps the model the session started on when a second step continues the same walk", () => {
    const pane = fixture();
    pane.hostFallback(SONNET);
    pane.runner.armFromEvent(applied(OPUS, SONNET), pane.ctx);
    const second = pane.hostFallback(GPT);

    pane.runner.armFromEvent(applied(SONNET, GPT), pane.ctx);

    expect(pane.last()?.arming).toEqual({
      restoreTo: OPUS,
      entryId: second,
      armedAt: pane.live.now,
      dueAt: pane.live.now,
      cause: "other",
      thinkingLevel: "auto",
      fallbackLevel: "auto",
    });
  });

  test("is dropped for the Fireworks Fast degrade and for an advisor's own fallback", () => {
    const pane = fixture();
    pane.hostFallback(SONNET);

    // The host keeps the model and drops only the tier, so restoring it would fail again.
    pane.runner.armFromEvent(applied(OPUS, SONNET, "fireworks-fast"), pane.ctx);
    expect(pane.saved).toEqual([]);

    // An advisor's failover appends no entry of its own, so the newest model change is the one
    // the session's own walk already claimed.
    pane.runner.armFromEvent(applied(OPUS, SONNET), pane.ctx);
    expect(pane.saved.length).toBe(1);
    pane.runner.armFromEvent(applied(GPT, SONNET), pane.ctx);
    expect(pane.saved.length).toBe(1);
  });
});

describe("a refusal the host did not walk", () => {
  test("steps down the chain and arms the return on the entry that switch wrote", async () => {
    const pane = fixture();
    pane.chain.set(OPUS, SONNET);

    await pane.runner.turnSettled(REFUSED, pane.ctx);

    expect(pane.setModelCalls).toEqual([SONNET]);
    expect(pane.last()?.arming).toEqual({
      restoreTo: OPUS,
      entryId: `entry-${entries}`,
      armedAt: pane.live.now,
      dueAt: pane.live.now + HOUR,
      cause: "refusal",
      thinkingLevel: "auto",
      fallbackLevel: "auto",
    });
    expect(pane.last()?.levels).toEqual({ [OPUS]: 2 });
  });

  test("walked a second time keeps the model the session started on and raises that model's wait", async () => {
    const pane = fixture();
    pane.chain.set(OPUS, SONNET);
    pane.chain.set(SONNET, GPT);
    await pane.runner.turnSettled(REFUSED, pane.ctx);

    // The next turn, on the model the first walk moved the session to, is refused as well.
    pane.runner.runStarted();
    await pane.runner.turnSettled(refusedAgain(), pane.ctx);

    expect(pane.setModelCalls).toEqual([SONNET, GPT]);
    expect(pane.last()?.arming).toEqual({
      restoreTo: OPUS,
      entryId: `entry-${entries}`,
      armedAt: pane.live.now,
      dueAt: pane.live.now + 2 * HOUR,
      cause: "refusal",
      thinkingLevel: "auto",
      fallbackLevel: "auto",
    });
    expect(pane.last()?.levels).toEqual({ [OPUS]: 3 });
  });

  // A run that appended no reply ends on the run before's refusal; the fallback walked for that
  // refusal already, so it takes no step and leaves the cooldown as it was.
  test("a run stopped before replying leaves the model and cooldown unchanged", async () => {
    const pane = fixture();
    pane.chain.set(OPUS, SONNET);
    pane.chain.set(SONNET, GPT);
    pane.runner.restore({ levels: { [SONNET]: 2 } }, pane.ctx);
    pane.runner.runStarted();
    pane.runner.stopPassed(REFUSED.messages[0]);
    await pane.runner.turnSettled(REFUSED, pane.ctx);
    expect(pane.setModelCalls).toEqual([SONNET]);
    expect(pane.last()?.levels[SONNET]).toBe(2);
    const saves = [...pane.saved];

    pane.runner.runStarted();
    pane.runner.stopPassed(undefined);
    await pane.runner.turnSettled({ messages: [...REFUSED.messages] }, pane.ctx);
    expect({ modelSwitches: pane.setModelCalls, saves: pane.saved }).toEqual({
      modelSwitches: [SONNET],
      saves,
    });
  });

  // The host removes the reply it retries. The retry appends no reply and waits on a background
  // job, so its first end carries an older refusal before any stop pass.
  test("a deferred retry with no reply does not step down for the refusal before the reply the host removed", async () => {
    const pane = fixture();
    pane.chain.set(OPUS, SONNET);
    pane.chain.set(SONNET, GPT);
    const retryable = { role: "assistant", stopReason: "error", errorMessage: "529 Overloaded" };
    pane.runner.runStarted();
    pane.runner.stopPassed(REFUSED.messages[0]);
    await pane.runner.turnSettled(REFUSED, pane.ctx);
    expect(pane.setModelCalls).toEqual([SONNET]);
    const saves = [...pane.saved];

    pane.runner.runStarted();
    await pane.runner.turnSettled(
      { messages: [...REFUSED.messages, retryable], willContinue: true },
      pane.ctx
    );

    pane.runner.runStarted();
    await pane.runner.turnSettled(
      { messages: [...REFUSED.messages], willContinue: true, awaitingAsyncWork: true },
      pane.ctx
    );
    expect({ modelSwitches: pane.setModelCalls, saves: pane.saved }).toEqual({
      modelSwitches: [SONNET],
      saves,
    });
  });

  // The first run after restoring a session stops before making a model call. The fallback has
  // not seen the restored refusal before, so only the stop pass says no new refusal occurred.
  test("a stop pass with no reply prevents a step for a restored refusal", async () => {
    const pane = fixture();
    pane.chain.set(OPUS, SONNET);
    pane.runner.runStarted();
    pane.runner.stopPassed(undefined);
    await pane.runner.turnSettled(REFUSED, pane.ctx);

    expect(pane.setModelCalls).toEqual([]);
    expect(pane.saved).toEqual([]);
  });

  test("walked after another model change arms a fresh return on the model it leaves", async () => {
    const pane = fixture();
    pane.chain.set(OPUS, SONNET);
    pane.chain.set(GPT, SONNET);
    await pane.runner.turnSettled(REFUSED, pane.ctx);
    // The operator's own `/model` onto a third model, which is then refused: the walk that
    // follows continues no walk of this plugin's, so it arms on the model it leaves.
    pane.modelChange(GPT);
    pane.runner.runStarted();
    await pane.runner.turnSettled(refusedAgain(), pane.ctx);

    expect(pane.setModelCalls).toEqual([SONNET, SONNET]);
    expect(pane.last()?.arming).toEqual({
      restoreTo: GPT,
      entryId: `entry-${entries}`,
      armedAt: pane.live.now,
      dueAt: pane.live.now + HOUR,
      cause: "refusal",
      thinkingLevel: "auto",
      fallbackLevel: "auto",
    });
    expect(pane.last()?.levels).toEqual({ [OPUS]: 2, [GPT]: 2 });
  });

  test("leaves the session where it is when the chain names no next model", async () => {
    const pane = fixture();

    await pane.runner.turnSettled(REFUSED, pane.ctx);

    expect(pane.setModelCalls).toEqual([]);
    expect(pane.saved).toEqual([]);
    expect(pane.warnings).toEqual([
      "legion: a content filter refused this turn and the chain has no next model",
    ]);
  });

  test("arms nothing when the host refuses the switch", async () => {
    const pane = fixture();
    pane.chain.set(OPUS, SONNET);
    pane.live.setModelAnswers = false;

    await pane.runner.turnSettled(REFUSED, pane.ctx);

    expect(pane.setModelCalls).toEqual([SONNET]);
    expect(pane.saved).toEqual([]);
    expect(pane.warnings).toEqual([
      "legion: the next model of the chain could not be set; staying on this one",
    ]);
  });

  test("is left alone while the host is about to retry the turn itself", async () => {
    const pane = fixture();
    pane.chain.set(OPUS, SONNET);

    await pane.runner.turnSettled({ ...REFUSED, willContinue: true }, pane.ctx);

    expect(pane.setModelCalls).toEqual([]);
    expect(pane.saved).toEqual([]);
  });

  test("a dropped hook continuation records a clean turn once and takes no step for overload", async () => {
    const pane = fixture();
    pane.chain.set(OPUS, SONNET);
    pane.runner.restore({ levels: { [OPUS]: 2 } }, pane.ctx);

    pane.runner.runStarted();
    pane.runner.stopPassed(OVERLOADED.messages[0]);
    await pane.runner.turnSettled({ ...OVERLOADED, willContinue: true }, pane.ctx);
    await pane.runner.turnSettled({ messages: [...OVERLOADED.messages] }, pane.ctx);
    expect(pane.setModelCalls).toEqual([]);
    expect(pane.saved).toEqual([]);

    pane.runner.runStarted();
    pane.runner.stopPassed(CLEAN.messages[0]);
    await pane.runner.turnSettled({ ...CLEAN, willContinue: true }, pane.ctx);
    expect(pane.saved).toEqual([]);
    await pane.runner.turnSettled({ messages: [...CLEAN.messages] }, pane.ctx);
    expect(pane.setModelCalls).toEqual([]);
    expect(pane.saved).toEqual([{ levels: { [OPUS]: 1 } }]);
  });

  test("steps down when the turn it refused ends waiting on a background job's result", async () => {
    const pane = fixture();
    pane.chain.set(OPUS, SONNET);

    // The host ends a turn whose only resume is a background job's result with `willContinue`
    // and `awaitingAsyncWork` both set. It retries nothing then, so the refused turn has settled,
    // and the job's result starts the next turn on whatever model the session is left on.
    await pane.runner.turnSettled(
      { ...REFUSED, willContinue: true, awaitingAsyncWork: true },
      pane.ctx
    );

    expect(pane.setModelCalls).toEqual([SONNET]);
    expect(pane.last()?.arming).toEqual({
      restoreTo: OPUS,
      entryId: `entry-${entries}`,
      armedAt: pane.live.now,
      dueAt: pane.live.now + HOUR,
      cause: "refusal",
      thinkingLevel: "auto",
      fallbackLevel: "auto",
    });
    expect(pane.last()?.levels).toEqual({ [OPUS]: 2 });
  });

  // When the wait ends with no wake, the pinned host publishes the same run's end again, terminal
  // (docs/rpc.md, "agent_end", at v18.18.6-sami.20261130-161159): it is no second refusal.
  test("a republished async-wait refusal steps the model down only once", async () => {
    const pane = fixture();
    pane.chain.set(OPUS, SONNET);
    pane.chain.set(SONNET, GPT);
    pane.runner.runStarted();

    await pane.runner.turnSettled(
      { ...REFUSED, willContinue: true, awaitingAsyncWork: true },
      pane.ctx
    );
    expect(pane.setModelCalls).toEqual([SONNET]);

    pane.runner.stopPassed(REFUSED.messages[0]);
    await pane.runner.turnSettled(REFUSED, pane.ctx);
    expect(pane.setModelCalls).toEqual([SONNET]);
  });

  // The host can abort the first run for manual compaction without publishing its end.
  test("a republished async-wait refusal steps down once after a run with no end", async () => {
    const pane = fixture();
    pane.chain.set(OPUS, SONNET);
    pane.chain.set(SONNET, GPT);
    pane.runner.runStarted();
    pane.runner.runStarted();

    await pane.runner.turnSettled(
      { ...REFUSED, willContinue: true, awaitingAsyncWork: true },
      pane.ctx
    );
    expect(pane.setModelCalls).toEqual([SONNET]);

    pane.runner.stopPassed(REFUSED.messages[0]);
    await pane.runner.turnSettled({ messages: [...REFUSED.messages] }, pane.ctx);
    expect(pane.setModelCalls).toEqual([SONNET]);
  });

  // A scheduled retry that drops before it starts leaves the original refusal as the terminal end.
  test("a refusal whose scheduled retry drops steps down only at the terminal end", async () => {
    const pane = fixture();
    pane.chain.set(OPUS, SONNET);
    pane.runner.runStarted();

    await pane.runner.turnSettled({ ...REFUSED, willContinue: true }, pane.ctx);
    expect(pane.setModelCalls).toEqual([]);

    pane.runner.stopPassed(REFUSED.messages[0]);
    await pane.runner.turnSettled({ messages: [...REFUSED.messages] }, pane.ctx);
    expect(pane.setModelCalls).toEqual([SONNET]);
  });

  // A job's result that wakes the session starts a run of its own, whose refusal is a new one.
  test("a refusal in a new run after an async wait can step down again", async () => {
    const pane = fixture();
    pane.chain.set(OPUS, SONNET);
    pane.chain.set(SONNET, GPT);
    pane.runner.runStarted();

    await pane.runner.turnSettled(
      { ...REFUSED, willContinue: true, awaitingAsyncWork: true },
      pane.ctx
    );
    expect(pane.setModelCalls).toEqual([SONNET]);

    pane.runner.runStarted();
    const reply = { ...REFUSED.messages[0] };
    pane.runner.stopPassed(reply);
    await pane.runner.turnSettled({ messages: [...REFUSED.messages, reply] }, pane.ctx);
    expect(pane.setModelCalls).toEqual([SONNET, GPT]);
  });

  // The host can start a continuation's run before the end it continues reaches the plugin: its
  // retry of an empty stop is scheduled before that end is published, so the retry's `agent_start`
  // comes first (seen in RPC mode at v18.18.6-sami.20261128-225428). The retried end goes on, so
  // the retry's refusal is the first settled end of its run, and it steps the session down.
  test("a refusal of a run whose start reached the plugin before the end it continues steps down", async () => {
    const pane = fixture();
    pane.chain.set(OPUS, SONNET);

    // The run a background job's result started, then the host's retry of its empty stop.
    pane.runner.runStarted();
    pane.runner.runStarted();
    // The retried end, which the host goes on from, reaches the plugin after the retry started.
    await pane.runner.turnSettled({ ...CLEAN, willContinue: true }, pane.ctx);
    // The retry is refused, and the host does not continue it.
    await pane.runner.turnSettled(REFUSED, pane.ctx);

    expect(pane.setModelCalls).toEqual([SONNET]);
  });
});

describe("a turn that no content filter ended", () => {
  test("puts a clean turn's model back to the base wait", async () => {
    const pane = fixture();
    pane.chain.set(OPUS, SONNET);
    await pane.runner.turnSettled(REFUSED, pane.ctx);
    pane.modelChange(OPUS);
    pane.runner.runStarted();
    await pane.runner.turnSettled(CLEAN, pane.ctx);

    expect(pane.last()?.levels).toEqual({ [OPUS]: 1 });
  });

  // The host starts its retry of an empty stop before publishing the retried end. The cost cap
  // ends the retry before its first model call, so its pass has no reply and its end still carries
  // the original empty reply. The retry did not earn a reset of the cooldown.
  test("a retry stopped before its first model call does not reset the cooldown", async () => {
    const pane = fixture();
    pane.runner.restore({ levels: { [OPUS]: 2 } }, pane.ctx);
    const saves = [...pane.saved];

    pane.runner.runStarted();
    pane.runner.runStarted();
    await pane.runner.turnSettled({ ...CLEAN, willContinue: true }, pane.ctx);
    pane.runner.stopPassed(undefined);
    await pane.runner.turnSettled({ messages: [...CLEAN.messages] }, pane.ctx);

    expect(pane.saved).toEqual(saves);
  });

  test("leaves the level alone after a provider error that is no content filter", async () => {
    const pane = fixture();
    pane.chain.set(OPUS, SONNET);
    await pane.runner.turnSettled(REFUSED, pane.ctx);
    pane.modelChange(OPUS);
    const saves = pane.saved.length;

    pane.runner.runStarted();
    await pane.runner.turnSettled(OVERLOADED, pane.ctx);

    expect(pane.saved.length).toBe(saves);
    expect(pane.last()?.levels).toEqual({ [OPUS]: 2 });
  });
});

describe("the return to the session's own model", () => {
  test("waits out a refusal's cooldown and then switches back", async () => {
    const pane = fixture();
    pane.chain.set(OPUS, SONNET);
    await pane.runner.turnSettled(REFUSED, pane.ctx);

    pane.live.now += HOUR - 1;
    await pane.runner.maybeRestore(pane.ctx);
    expect(pane.setModelCalls).toEqual([SONNET]);

    pane.live.now += 1;
    await pane.runner.maybeRestore(pane.ctx);
    expect(pane.setModelCalls).toEqual([SONNET, OPUS]);
    expect(pane.last()?.arming).toBeUndefined();
    expect(pane.last()?.levels).toEqual({ [OPUS]: 2 });
  });

  test("is made when a refusal's wait ends, with no request to make it at", async () => {
    const pane = fixture();
    pane.chain.set(OPUS, SONNET);
    await pane.runner.turnSettled(REFUSED, pane.ctx);
    // One timer, at the due time the arming records.
    const dueAt = pane.last()?.arming?.dueAt;
    expect(dueAt).toBe(pane.live.now + HOUR);
    expect(pane.timers.map((timer) => timer.at)).toEqual([pane.live.now + HOUR]);

    // The pane sits idle: no request runs a hook, and the host runs the timer when it is due.
    pane.live.now += HOUR;
    await pane.fireTimers();
    expect(pane.setModelCalls).toEqual([SONNET, OPUS]);
    expect(pane.last()).toEqual({ levels: { [OPUS]: 2 } });
    // The return wrote no arming, so it set no timer of its own.
    expect(pane.timers).toEqual([]);
  });

  test("is set again by a timer the host ran before the due time", async () => {
    const pane = fixture();
    pane.chain.set(OPUS, SONNET);
    await pane.runner.turnSettled(REFUSED, pane.ctx);
    const dueAt = pane.last()?.arming?.dueAt ?? 0;

    // The host's clock ran it one millisecond before this runner's says the wait is over.
    pane.live.now = dueAt - 1;
    for (const timer of pane.timers.splice(0)) await timer.callback();
    expect(pane.setModelCalls).toEqual([SONNET]);
    expect(pane.timers.map((timer) => timer.at)).toEqual([dueAt]);

    pane.live.now = dueAt;
    await pane.fireTimers();
    expect(pane.setModelCalls).toEqual([SONNET, OPUS]);
  });

  test("sets no timer for a fallback that waits on the host's suppression, not on a time", async () => {
    const pane = fixture();
    pane.hostFallback(SONNET);
    pane.runner.armFromEvent(applied(OPUS, SONNET), pane.ctx);
    expect(pane.last()?.arming?.cause).toBe("other");
    expect(pane.timers).toEqual([]);
  });

  test("leaves a timer whose arming a newer one replaced, and makes the newer one's return at its own time", async () => {
    const pane = fixture();
    pane.chain.set(OPUS, SONNET);
    pane.chain.set(SONNET, GPT);
    await pane.runner.turnSettled(REFUSED, pane.ctx);
    // The fallback model is refused too: the walk goes one step further and the wait doubles.
    pane.live.now += 1_000;
    pane.runner.runStarted();
    await pane.runner.turnSettled(refusedAgain(), pane.ctx);
    const dueAt = pane.last()?.arming?.dueAt ?? 0;
    expect(pane.timers).toHaveLength(2);

    // The first timer is due; it belongs to an arming that is no longer the session's.
    pane.live.now = (pane.timers[0]?.at ?? 0) + 1;
    await pane.fireTimers();
    expect(pane.setModelCalls).toEqual([SONNET, GPT]);
    // The pane comes back onto the same arming, as a session switch back does: the timer that
    // arming has is still the one set, so no second one is.
    pane.runner.restore(pane.last(), pane.ctx);
    expect(pane.timers).toHaveLength(1);

    pane.live.now = dueAt;
    await pane.fireTimers();
    expect(pane.setModelCalls).toEqual([SONNET, GPT, OPUS]);
  });

  test("waits out a cooldown longer than one timer holds with one timer for each piece of it", async () => {
    // Thirty days: past the 2^31 - 1 ms a timer holds, which the cooldown settings allow.
    const pane = fixture(OPUS, { baseMs: 30 * 24 * HOUR, maxMs: 60 * 24 * HOUR });
    pane.chain.set(OPUS, SONNET);
    await pane.runner.turnSettled(REFUSED, pane.ctx);
    const dueAt = pane.last()?.arming?.dueAt ?? 0;
    expect(pane.timers.map((timer) => timer.delayMs)).toEqual([BUN_LONGEST_TIMER_MS]);

    // The host runs each timer at its own time; every one that runs while the clock is short of
    // the due time is counted. The wait is longer than one timer by less than one more, so one
    // runs early and is set again for what is left. A timer whose delay a timer cannot hold runs
    // after 1 ms and is set again at once, every millisecond of the thirty days, which the bound
    // on the count stops.
    let early = 0;
    while (early <= 10) {
      const next = pane.timers[0];
      if (next === undefined || next.at >= dueAt) break;
      pane.live.now = next.at;
      early += await pane.fireTimers();
    }
    expect(early).toBe(1);
    expect(pane.setModelCalls).toEqual([SONNET]);
    expect(pane.timers.map((timer) => timer.at)).toEqual([dueAt]);

    pane.live.now = dueAt;
    await pane.fireTimers();
    expect(pane.setModelCalls).toEqual([SONNET, OPUS]);
  });

  test("records no return into a session the pane moved to while the switch back was awaited", async () => {
    const pane = fixture();
    pane.chain.set(OPUS, SONNET);
    await pane.runner.turnSettled(REFUSED, pane.ctx);
    pane.live.now += HOUR;
    const started = Promise.withResolvers<void>();
    const held = Promise.withResolvers<void>();
    pane.live.onSetModel = started.resolve;
    pane.live.setModelHeld = held.promise;

    const returning = pane.fireTimers();
    await started.promise;
    // The switch back is under way when the pane moves to another session, whose own state
    // `restore` reads: a fallback of its own, its wait not over.
    pane.runner.restore(
      {
        arming: {
          restoreTo: GPT,
          entryId: "entry-other",
          dueAt: pane.live.now + HOUR,
          cause: "refusal",
        },
        levels: { [GPT]: 2 },
      },
      pane.ctx
    );
    const saves = pane.saved.length;
    held.resolve();
    await returning;

    // The first session's `restored` is not written over the other session's arming.
    expect(pane.saved.length).toBe(saves);
  });

  test("goes into no session when the pane is on none that is a Legion role's", async () => {
    const pane = fixture();
    pane.chain.set(OPUS, SONNET);
    await pane.runner.turnSettled(REFUSED, pane.ctx);
    pane.live.onPane = false;

    pane.live.now += HOUR;
    await pane.fireTimers();
    expect(pane.setModelCalls).toEqual([SONNET]);
    // The next request of a session that is one still makes the return.
    await pane.runner.maybeRestore(pane.ctx);
    expect(pane.setModelCalls).toEqual([SONNET, OPUS]);
  });

  test("sets the timer of the arming a session is restored with, and the timer makes its return", async () => {
    // A relaunched worker: the transcript records an arming due in an hour, on the fallback the
    // branch's newest model change made.
    const pane = fixture();
    const entryId = pane.hostFallback(SONNET);
    const dueAt = pane.live.now + HOUR;
    pane.runner.restore(
      { arming: { restoreTo: OPUS, entryId, dueAt, cause: "refusal" }, levels: { [OPUS]: 2 } },
      pane.ctx
    );
    expect(pane.timers.map((timer) => timer.at)).toEqual([dueAt]);

    // No request runs a hook: the timer alone makes the return.
    pane.live.now = dueAt;
    await pane.fireTimers();
    expect(pane.setModelCalls).toEqual([OPUS]);
  });

  test("switches no model while a turn runs, and leaves the return to that turn's next request", async () => {
    const pane = fixture();
    pane.chain.set(OPUS, SONNET);
    await pane.runner.turnSettled(REFUSED, pane.ctx);

    // The wait ends while a turn streams: a switch now could drop that response. The timer looks
    // again a moment later.
    pane.live.now += HOUR;
    pane.live.idle = false;
    await pane.fireTimers();
    expect(pane.setModelCalls).toEqual([SONNET]);
    expect(pane.timers.map((timer) => timer.delayMs)).toEqual([250]);

    // The turn's next request runs the `context` hook, which makes the return.
    await pane.runner.maybeRestore(pane.ctx);
    expect(pane.setModelCalls).toEqual([SONNET, OPUS]);
  });

  test("makes the return at the first idle firing after a turn that ended waiting on a background job", async () => {
    const pane = fixture();
    pane.chain.set(OPUS, SONNET);
    await pane.runner.turnSettled(REFUSED, pane.ctx);
    pane.live.now += HOUR;
    pane.live.idle = false;
    await pane.fireTimers();
    expect(pane.setModelCalls).toEqual([SONNET]);

    // The turn ends waiting on a background job, as the host settles it, and sends no request
    // after the timer, so no hook makes the return.
    pane.runner.runStarted();
    await pane.runner.turnSettled(
      { ...CLEAN, willContinue: true, awaitingAsyncWork: true },
      pane.ctx
    );
    pane.live.idle = true;
    expect(pane.setModelCalls).toEqual([SONNET]);

    // The pane is idle while the job runs: the timer's next firing makes the return, so the
    // job's result starts its run on the model the session fell back from.
    pane.live.now += 250;
    await pane.fireTimers();
    expect(pane.setModelCalls).toEqual([SONNET, OPUS]);
    expect(pane.live.current).toBe(OPUS);
    expect(pane.timers).toEqual([]);
  });

  test("switches no model while a message waits to steer the turn's continuation", async () => {
    const pane = fixture();
    pane.chain.set(OPUS, SONNET);
    await pane.runner.turnSettled(REFUSED, pane.ctx);

    // The turn has ended and a steering message waits: the continuation is about to read its
    // model, so the timer leaves it alone.
    pane.live.now += HOUR;
    pane.live.pending = true;
    await pane.fireTimers();
    expect(pane.setModelCalls).toEqual([SONNET]);

    // The continuation streams: still no switch.
    pane.live.pending = false;
    pane.live.idle = false;
    pane.live.now += 250;
    await pane.fireTimers();
    expect(pane.setModelCalls).toEqual([SONNET]);

    // Its next request's `context` hook makes the return.
    await pane.runner.maybeRestore(pane.ctx);
    expect(pane.setModelCalls).toEqual([SONNET, OPUS]);
  });

  test("stops looking again once a hook has made the return, and leaves no timer", async () => {
    const pane = fixture();
    pane.chain.set(OPUS, SONNET);
    await pane.runner.turnSettled(REFUSED, pane.ctx);
    pane.live.now += HOUR;
    pane.live.idle = false;
    await pane.fireTimers();
    expect(pane.timers).toHaveLength(1);

    // The turn's `context` hook makes the return while the pane is still busy.
    await pane.runner.maybeRestore(pane.ctx);
    expect(pane.setModelCalls).toEqual([SONNET, OPUS]);

    pane.live.now += 250;
    await pane.fireTimers();
    expect(pane.timers).toEqual([]);
    expect(pane.setModelCalls).toEqual([SONNET, OPUS]);
  });

  test("names a move to another session made while the model it fell back from was set again, and records nothing there", async () => {
    const pane = fixture();
    pane.chain.set(OPUS, SONNET);
    await pane.runner.turnSettled(REFUSED, pane.ctx);
    pane.live.now += HOUR;
    pane.live.onSetModel = () => {
      pane.live.sessionId = "session-b";
    };
    const saves = pane.saved.length;

    await pane.fireTimers();
    expect(pane.setModelCalls).toEqual([SONNET, OPUS]);
    expect(pane.warnings).toContain(
      "legion: the pane moved to another session while the model it fell back from was set again"
    );
    // Session B gets no `restored` record of session A's arming.
    expect(pane.saved.length).toBe(saves);
  });

  test("waits for the host's own suppression to end when the fallback was no refusal", async () => {
    const pane = fixture();
    pane.hostFallback(SONNET);
    pane.runner.armFromEvent(applied(OPUS, SONNET), pane.ctx);
    pane.suppressed.add(OPUS);

    await pane.runner.maybeRestore(pane.ctx);
    expect(pane.setModelCalls).toEqual([]);

    pane.suppressed.delete(OPUS);
    await pane.runner.maybeRestore(pane.ctx);
    expect(pane.setModelCalls).toEqual([OPUS]);
    expect(pane.last()?.arming).toBeUndefined();
  });

  test("is dropped when another model change superseded the fallback", async () => {
    const pane = fixture();
    pane.hostFallback(SONNET);
    pane.runner.armFromEvent(applied(OPUS, SONNET), pane.ctx);
    // The operator's own `/model`, the host's restore, another session.
    pane.modelChange(GPT);

    await pane.runner.maybeRestore(pane.ctx);

    expect(pane.setModelCalls).toEqual([]);
    expect(pane.last()?.arming).toBeUndefined();
  });

  test("is dropped when the model it would go back to no longer resolves", async () => {
    const pane = fixture();
    pane.hostFallback(SONNET);
    pane.runner.armFromEvent(applied(OPUS, SONNET), pane.ctx);
    pane.unresolvable.add(OPUS);

    await pane.runner.maybeRestore(pane.ctx);

    expect(pane.setModelCalls).toEqual([]);
    expect(pane.last()?.arming).toBeUndefined();
  });

  test("comes back from the transcript with its due time and its doubling level", async () => {
    const pane = fixture(SONNET);
    const entry = pane.hostFallback(SONNET);
    pane.runner.restore(
      {
        arming: {
          restoreTo: OPUS,
          entryId: entry,
          dueAt: pane.live.now + 1_000,
          cause: "refusal",
        },
        levels: { [OPUS]: 3 },
      },
      pane.ctx
    );

    await pane.runner.maybeRestore(pane.ctx);
    expect(pane.setModelCalls).toEqual([]);

    pane.live.now += 1_000;
    await pane.runner.maybeRestore(pane.ctx);
    expect(pane.setModelCalls).toEqual([OPUS]);

    // The level the record carried is the one the next refusal of that model waits on: the base
    // doubled twice, and the level climbs again.
    pane.chain.set(OPUS, SONNET);
    await pane.runner.turnSettled(REFUSED, pane.ctx);
    expect(pane.last()?.arming?.dueAt).toBe(pane.live.now + 4 * HOUR);
    expect(pane.last()?.levels).toEqual({ [OPUS]: 4 });
  });
});

// `pi.setModel` keeps the level the session runs at for a model that names no default level of
// its own, so a return that sets the model alone leaves the session at the fallback model's level.
// LINUX-1916's implementer ran on GPT-6.2 Sol at `xhigh`, fell back to Kimi K3.1 Pro at `max`, and
// ran 244 Sol turns at `max` after the return (dispatch://LINUX-12, comment f016da39).
describe("the thinking level the return sets", () => {
  const SOL = "openai/gpt-6.2-sol";
  const KIMI = "model-gateway/kimi-k3.1-pro";
  /** What the host names for Sol's 400 after a compaction (dispatch://INFRA-5778): no content
   * filter, so the host suppresses Sol and the return waits for that to end. */
  const SOL_400 = "Request failed: 400 Unknown parameter: 'input[12].created_by'";

  test("is the level the session ran at before the host's walk, not the fallback model's", async () => {
    const pane = fixture(SOL);
    pane.modelChange(SOL);
    pane.thinkingLevel("xhigh");
    // The host's walk writes the fallback's `model_change`, then the level its selector names
    // (`TurnRecovery.applyRetryFallbackCandidate` in `session/turn-recovery.ts` at the pinned tag).
    pane.hostFallback(KIMI);
    pane.thinkingLevel("max");
    pane.suppressed.add(SOL);
    pane.runner.armFromEvent(applied(SOL, KIMI, "default", SOL_400), pane.ctx);

    pane.suppressed.delete(SOL);
    await pane.runner.maybeRestore(pane.ctx);

    expect(pane.setModelCalls).toEqual([SOL]);
    expect(pane.live.thinkingLevel).toBe("xhigh");
    expect(pane.setThinkingLevelCalls).toEqual(["xhigh"]);
    expect(pane.last()?.arming).toBeUndefined();
  });

  // A session that starts on `auto` writes no level entry until a turn resolves it
  // (`createAgentSession` in `sdk.ts` at the pinned tag), and a session on any other level writes
  // one at once.
  test("is `auto` for a session that started on auto and wrote no level before the walk", async () => {
    const pane = fixture(SOL);
    pane.modelChange(SOL);
    pane.hostFallback(KIMI);
    pane.thinkingLevel("max");
    pane.runner.armFromEvent(applied(SOL, KIMI, "default", REFUSAL_REASON), pane.ctx);
    expect(pane.last()?.arming?.thinkingLevel).toBe("auto");

    pane.live.now += HOUR;
    await pane.runner.maybeRestore(pane.ctx);

    expect(pane.setModelCalls).toEqual([SOL]);
    expect(pane.setThinkingLevelCalls).toEqual(["auto"]);
  });

  test("is the level before the plugin's own walk, not the fallback model's default", async () => {
    const pane = fixture(OPUS);
    pane.thinkingLevel("high");
    pane.chain.set(OPUS, SONNET);
    // The fallback model names a default level, which `pi.setModel` sets with it.
    pane.defaultLevels.set(SONNET, "low");
    await pane.runner.turnSettled(REFUSED, pane.ctx);
    expect(pane.live.thinkingLevel).toBe("low");
    expect(pane.last()?.arming?.thinkingLevel).toBe("high");

    pane.live.now += HOUR;
    await pane.runner.maybeRestore(pane.ctx);

    expect(pane.setModelCalls).toEqual([SONNET, OPUS]);
    expect(pane.live.thinkingLevel).toBe("high");
  });

  // The return undoes the fallback's own move and nothing after it: a level changed since the
  // fallback's switch is not that move, as a model changed since is not.
  test("leaves a level a person set during the fallback", async () => {
    const pane = fixture(SOL);
    pane.modelChange(SOL);
    pane.thinkingLevel("xhigh");
    pane.hostFallback(KIMI);
    pane.thinkingLevel("max");
    pane.runner.armFromEvent(applied(SOL, KIMI, "default", REFUSAL_REASON), pane.ctx);
    // A person's `/thinking` on the fallback model.
    pane.thinkingLevel("high");

    pane.live.now += HOUR;
    await pane.runner.maybeRestore(pane.ctx);

    expect(pane.setModelCalls).toEqual([SOL]);
    expect(pane.setThinkingLevelCalls).toEqual([]);
    expect(pane.live.thinkingLevel).toBe("high");
    expect(pane.last()?.arming).toBeUndefined();
  });

  // An entry between a switch's `model_change` and the level it sets changes nothing: the return
  // compares levels, not entries.
  test("is set when an entry no turn wrote stands between the fallback's switch and its level", async () => {
    const pane = fixture(SOL);
    pane.modelChange(SOL);
    pane.thinkingLevel("xhigh");
    pane.hostFallback(KIMI);
    pane.branch.push({ type: "custom", id: "record-1", customType: "legion-model-fallback" });
    pane.thinkingLevel("max");
    pane.runner.armFromEvent(applied(SOL, KIMI, "default", REFUSAL_REASON), pane.ctx);

    pane.live.now += HOUR;
    await pane.runner.maybeRestore(pane.ctx);

    expect(pane.setModelCalls).toEqual([SOL]);
    expect(pane.live.thinkingLevel).toBe("xhigh");
  });

  test("leaves a level set after a turn on a fallback whose switch set none", async () => {
    const pane = fixture(SOL);
    pane.modelChange(SOL);
    pane.thinkingLevel("xhigh");
    // The fallback's selector names no level, so the switch keeps `xhigh` and writes no entry.
    pane.hostFallback(KIMI);
    pane.runner.armFromEvent(applied(SOL, KIMI, "default", REFUSAL_REASON), pane.ctx);
    pane.branch.push({ type: "message", id: "turn-1", message: { role: "assistant" } });
    // A person's `/thinking` after that turn: the first level entry after the switch, and no
    // entry of the switch's own.
    pane.thinkingLevel("high");

    pane.live.now += HOUR;
    await pane.runner.maybeRestore(pane.ctx);

    expect(pane.setModelCalls).toEqual([SOL]);
    expect(pane.setThinkingLevelCalls).toEqual([]);
    expect(pane.live.thinkingLevel).toBe("high");
  });

  test("is kept when the turn's end makes a fallback with no reason a refusal's", async () => {
    const pane = fixture();
    pane.modelChange(OPUS);
    pane.thinkingLevel("high");
    pane.hostFallback(SONNET);
    pane.thinkingLevel("max");
    pane.chain.set(SONNET, GPT);
    pane.runner.armFromEvent(applied(OPUS, SONNET), pane.ctx);
    // The settled filter re-arms the same fallback as a refusal's (`settled`), level and all.
    await pane.runner.turnSettled(REFUSED, pane.ctx);
    expect(pane.last()?.arming?.cause).toBe("refusal");
    expect(pane.last()?.arming?.thinkingLevel).toBe("high");

    pane.live.now += HOUR;
    await pane.runner.maybeRestore(pane.ctx);

    expect(pane.setModelCalls).toEqual([OPUS]);
    expect(pane.live.thinkingLevel).toBe("high");
  });

  test("leaves a level a person set before any turn after the plugin's walk to a model with no default", async () => {
    const pane = fixture(OPUS);
    pane.thinkingLevel("high");
    pane.chain.set(OPUS, SONNET);
    // The switch keeps `high` and writes no level entry.
    await pane.runner.turnSettled(REFUSED, pane.ctx);
    // A person's `/thinking` in the idle pane, before any turn on the fallback model.
    pane.thinkingLevel("low");

    pane.live.now += HOUR;
    await pane.runner.maybeRestore(pane.ctx);

    expect(pane.setModelCalls).toEqual([SONNET, OPUS]);
    expect(pane.setThinkingLevelCalls).toEqual([]);
    expect(pane.live.thinkingLevel).toBe("low");
  });

  test("stays the first arming's level when the plugin walks a second step itself", async () => {
    const pane = fixture(OPUS);
    pane.thinkingLevel("high");
    pane.chain.set(OPUS, SONNET);
    pane.chain.set(SONNET, GPT);
    // The first step's model names a default level, so the branch before the second step names
    // that level and not the one the walk started at.
    pane.defaultLevels.set(SONNET, "low");
    await pane.runner.turnSettled(REFUSED, pane.ctx);
    pane.runner.runStarted();
    await pane.runner.turnSettled(refusedAgain(), pane.ctx);
    expect(pane.setModelCalls).toEqual([SONNET, GPT]);
    expect(pane.last()?.arming?.thinkingLevel).toBe("high");

    pane.live.now += 2 * HOUR;
    await pane.runner.maybeRestore(pane.ctx);

    expect(pane.live.thinkingLevel).toBe("high");
  });

  test("stays the level before the first step when a second step continues the walk", async () => {
    const pane = fixture();
    pane.modelChange(OPUS);
    pane.thinkingLevel("high");
    pane.chain.set(SONNET, GPT);
    pane.hostFallback(SONNET);
    pane.thinkingLevel("max");
    pane.runner.armFromEvent(applied(OPUS, SONNET, "default", REFUSAL_REASON), pane.ctx);
    // The fallback model refuses too, and the plugin walks one step further from it.
    await pane.runner.turnSettled(REFUSED, pane.ctx);
    expect(pane.setModelCalls).toEqual([GPT]);
    expect(pane.last()?.arming?.thinkingLevel).toBe("high");

    pane.live.now += 2 * HOUR;
    await pane.runner.maybeRestore(pane.ctx);

    expect(pane.setModelCalls).toEqual([GPT, OPUS]);
    expect(pane.live.thinkingLevel).toBe("high");
  });

  test("is read from the branch of a relaunched worker, and keeps `auto`", async () => {
    const pane = fixture();
    pane.modelChange(OPUS);
    // A session on `auto`: each entry names the level one turn ran at and the `auto` it chose.
    pane.thinkingLevel("medium", "auto");
    pane.hostFallback(SONNET);
    pane.thinkingLevel("max");

    pane.runner.restore(undefined, pane.ctx);
    expect(pane.last()?.arming?.thinkingLevel).toBe("auto");

    pane.live.now += HOUR;
    await pane.runner.maybeRestore(pane.ctx);

    expect(pane.setModelCalls).toEqual([OPUS]);
    expect(pane.setThinkingLevelCalls).toEqual(["auto"]);
  });

  test("comes back from the transcript's record, and a record with none sets the model alone", async () => {
    /** A relaunched worker on the fallback model at its level, with the arming its record holds,
     * due now. */
    const relaunched = (thinkingLevel?: string) => {
      const pane = fixture(SONNET);
      const entryId = pane.hostFallback(SONNET);
      pane.thinkingLevel("max");
      const due = { restoreTo: OPUS, entryId, dueAt: pane.live.now, cause: "refusal" as const };
      pane.runner.restore(
        {
          arming:
            thinkingLevel === undefined ? due : { ...due, thinkingLevel, fallbackLevel: "max" },
          levels: {},
        },
        pane.ctx
      );
      return pane;
    };

    const recorded = relaunched("xhigh");
    await recorded.runner.maybeRestore(recorded.ctx);
    expect(recorded.setModelCalls).toEqual([OPUS]);
    expect(recorded.live.thinkingLevel).toBe("xhigh");

    // A record an older build wrote names no level.
    const older = relaunched();
    await older.runner.maybeRestore(older.ctx);
    expect(older.setModelCalls).toEqual([OPUS]);
    expect(older.setThinkingLevelCalls).toEqual([]);
  });

  test("is not set when the model could not be set again", async () => {
    const pane = fixture(OPUS);
    pane.thinkingLevel("high");
    pane.chain.set(OPUS, SONNET);
    await pane.runner.turnSettled(REFUSED, pane.ctx);
    pane.live.setModelAnswers = false;

    pane.live.now += HOUR;
    await pane.runner.maybeRestore(pane.ctx);

    expect(pane.setModelCalls).toEqual([SONNET, OPUS]);
    expect(pane.setThinkingLevelCalls).toEqual([]);
    expect(pane.last()?.arming?.thinkingLevel).toBe("high");
  });
});

// A launch that names its model (`--model @default`) puts the session on that model and writes
// no `model_change` entry, so the arming's own entry is still the newest one the branch holds. A
// deployment that raised a role's model while the arming waited must keep the newer model: the
// return undoes the fallback's own move, and only while the session still runs the model that
// move put it on (dispatch://INFRA-3747 R1).
describe("a return that falls due after a launch moved the session to another model", () => {
  const ROLE = "anthropic/claude-opus-5";
  const FALLBACK = "anthropic/claude-opus-4-8";
  const LAUNCHED = "anthropic/claude-opus-5-5";

  /** A session the host walked from the role's model to the fallback for a refusal, armed from
   * the host's own event: its return falls due an hour later. */
  const armed = () => {
    const pane = fixture(ROLE);
    pane.modelChange(ROLE);
    pane.hostFallback(FALLBACK);
    pane.runner.armFromEvent(applied(ROLE, FALLBACK, "default", REFUSAL_REASON), pane.ctx);
    return pane;
  };

  test("goes back at its due time while the session still runs the fallback model", async () => {
    const pane = armed();

    pane.live.now += HOUR;
    await pane.runner.maybeRestore(pane.ctx);

    expect(pane.setModelCalls).toEqual([ROLE]);
    expect(pane.last()?.arming).toBeUndefined();
  });

  test("sets no model and steps superseded when the session runs a third model no model_change names", async () => {
    const pane = armed();
    // The launch's own `--model`: the session's model moves and the branch records nothing.
    pane.live.current = LAUNCHED;

    pane.live.now += HOUR;
    await pane.runner.maybeRestore(pane.ctx);

    expect(pane.setModelCalls).toEqual([]);
    expect(pane.live.current).toBe(LAUNCHED);
    expect(pane.last()?.arming).toBeUndefined();
    expect(pane.last()?.levels).toEqual({ [ROLE]: 2 });
  });

  test("read back from the transcript by a worker relaunched on a newer model sets no model", async () => {
    const before = armed();
    // The relaunch: a new process on the model its launch named, with the branch the old one
    // wrote and the arming that branch records.
    const after = fixture(LAUNCHED);
    after.branch.push(...before.branch);
    after.runner.restore(before.last(), after.ctx);

    after.live.now += HOUR;
    await after.runner.maybeRestore(after.ctx);

    expect(after.setModelCalls).toEqual([]);
    expect(after.last()?.arming).toBeUndefined();
    expect(after.last()?.levels).toEqual({ [ROLE]: 2 });
  });

  test("armed from the branch of a worker relaunched on a newer model sets no model", async () => {
    // The relaunch finds no arming of this plugin's, and the newest model change on its branch is
    // the host's walk to the fallback, so the session is armed from that entry's own time.
    const pane = fixture(LAUNCHED);
    pane.branch.push(
      { type: "model_change", id: "entry-role", model: ROLE, role: "default" },
      {
        type: "model_change",
        id: "entry-walk",
        timestamp: new Date(pane.live.now - 2 * HOUR).toISOString(),
        model: FALLBACK,
        role: "fallback",
        resolvedModelIsFallback: true,
      }
    );
    pane.runner.restore(undefined, pane.ctx);
    expect(pane.last()?.arming?.entryId).toBe("entry-walk");

    await pane.runner.maybeRestore(pane.ctx);

    expect(pane.setModelCalls).toEqual([]);
    expect(pane.last()?.arming).toBeUndefined();
  });

  test("sets no model when the host names no model the session runs", async () => {
    const pane = armed();
    const unnamed: ModelFallbackContext = {
      ...pane.ctx,
      models: { list: () => [], current: () => undefined, resolve: (spec) => model(spec) },
    };

    pane.live.now += HOUR;
    await pane.runner.maybeRestore(unnamed);

    expect(pane.setModelCalls).toEqual([]);
    expect(pane.last()?.arming).toBeUndefined();
  });
});

// Plan answer 5 (dispatch://INFRA-956 R1): a session already sitting on a fallback when this
// build starts — one applied before the plugin shipped, or a host walk `ownFallback` did not
// claim — has no record of its own to restore, and nothing else would ever bring it back.
describe("a session this runner finds already on a fallback", () => {
  test("is armed from that entry's own time, on the model the change before it names", async () => {
    const pane = fixture();
    // The branch of a session the host walked down the chain: the model it ran on, then the
    // fallback claim the walk wrote.
    pane.modelChange(OPUS);
    const entry = pane.hostFallback(SONNET);
    const walkedAt = pane.live.now;
    // The relaunch: half an hour after the walk, with nothing of this plugin's in the branch.
    pane.live.now += HOUR / 2;

    pane.runner.restore(undefined, pane.ctx);

    expect(pane.last()?.arming).toEqual({
      restoreTo: OPUS,
      entryId: entry,
      armedAt: walkedAt,
      dueAt: walkedAt + HOUR,
      cause: "refusal",
      thinkingLevel: "auto",
      fallbackLevel: "auto",
    });
    expect(pane.last()?.levels).toEqual({ [OPUS]: 2 });

    // The rest of the wait runs from the walk, not from the restore.
    await pane.runner.maybeRestore(pane.ctx);
    expect(pane.setModelCalls).toEqual([]);
    pane.live.now += HOUR / 2;
    await pane.runner.maybeRestore(pane.ctx);
    expect(pane.setModelCalls).toEqual([OPUS]);
  });

  // The reviewer's round-4 case (dispatch://INFRA-956 R4): two steps of one walk, neither of them
  // this plugin's, so the branch is the only record of where that walk started. The middle of the
  // chain is a model the session was handed by a refusal, and coming back to it is coming back to
  // no model of the role's.
  test("two steps down one walk comes back to the model that walk started on", async () => {
    const pane = fixture();
    pane.modelChange(OPUS);
    pane.hostFallback(SONNET);
    const entry = pane.hostFallback(GPT);
    const walkedAt = pane.live.now;

    pane.runner.restore(undefined, pane.ctx);

    expect(pane.last()?.arming).toEqual({
      restoreTo: OPUS,
      entryId: entry,
      armedAt: walkedAt,
      dueAt: walkedAt + HOUR,
      cause: "refusal",
      thinkingLevel: "auto",
      fallbackLevel: "auto",
    });
    expect(pane.last()?.levels).toEqual({ [OPUS]: 2 });

    pane.live.now += HOUR;
    await pane.runner.maybeRestore(pane.ctx);
    expect(pane.setModelCalls).toEqual([OPUS]);
  });

  test("keeps the levels a record carried and arms on top of them", () => {
    const pane = fixture();
    pane.modelChange(OPUS);
    const entry = pane.hostFallback(SONNET);

    pane.runner.restore({ levels: { [OPUS]: 3 } }, pane.ctx);

    expect(pane.last()?.arming).toEqual({
      restoreTo: OPUS,
      entryId: entry,
      armedAt: pane.live.now,
      dueAt: pane.live.now + 4 * HOUR,
      cause: "refusal",
      thinkingLevel: "auto",
      fallbackLevel: "auto",
    });
    expect(pane.last()?.levels).toEqual({ [OPUS]: 4 });
  });

  test("whose entry carries no readable time waits the base cooldown from the restore", () => {
    const pane = fixture();
    pane.modelChange(OPUS);
    // An entry a build that stamped none wrote, or one whose stamp is no date.
    pane.branch.push({
      type: "model_change",
      id: "entry-unstamped",
      model: SONNET,
      role: "fallback",
      resolvedModelIsFallback: true,
    });

    pane.runner.restore(undefined, pane.ctx);

    expect(pane.last()?.arming).toEqual({
      restoreTo: OPUS,
      entryId: "entry-unstamped",
      armedAt: pane.live.now,
      dueAt: pane.live.now + HOUR,
      cause: "refusal",
      thinkingLevel: "auto",
      fallbackLevel: "auto",
    });
  });

  test("is left alone when the record already holds an arming, and when no fallback is live", () => {
    const armed = fixture();
    armed.modelChange(OPUS);
    const entry = armed.hostFallback(SONNET);
    const own = {
      arming: { restoreTo: GPT, entryId: entry, dueAt: armed.live.now + 5, cause: "refusal" },
      levels: {},
    } as const;
    armed.runner.restore(own, armed.ctx);
    expect(armed.saved).toEqual([]);

    // A session whose newest model change is the operator's own, or the host's own restore, is
    // on nobody's fallback.
    const ordinary = fixture();
    ordinary.modelChange(OPUS);
    ordinary.modelChange(SONNET);
    ordinary.runner.restore(undefined, ordinary.ctx);
    expect(ordinary.saved).toEqual([]);
  });

  test("names the model it cannot come back to when the branch records no earlier change", () => {
    const pane = fixture();
    pane.hostFallback(SONNET);

    pane.runner.restore(undefined, pane.ctx);

    expect(pane.saved).toEqual([]);
    expect(pane.warnings).toEqual([
      "legion: this session runs on a fallback model and its branch does not say which model it came from",
    ]);
  });

  test("takes the new session's own record when the pane is left on another session", async () => {
    const pane = fixture(SONNET);
    const entry = pane.hostFallback(SONNET);
    pane.runner.restore(
      {
        arming: { restoreTo: OPUS, entryId: entry, dueAt: pane.live.now, cause: "refusal" },
        levels: { [OPUS]: 2 },
      },
      pane.ctx
    );

    // The pane is switched to a session that never fell back: nothing of the old session's is
    // armed on it, and the model it runs on is its own business.
    const switched = fixture();
    switched.modelChange(OPUS);
    pane.runner.restore(undefined, switched.ctx);

    await pane.runner.maybeRestore(switched.ctx);
    expect(switched.setModelCalls).toEqual([]);
    expect(pane.setModelCalls).toEqual([]);
  });
});

describe("the cyber_policy ladder's weaker model of the same family", () => {
  const WEAKER_GPT = "openai/gpt-5.4-mini";

  test("is the first model below in the chain whose family is the session model's own", async () => {
    const pane = fixture(GPT);
    pane.families.set(GPT, "openai");
    pane.families.set(SONNET, "anthropic");
    pane.families.set(WEAKER_GPT, "openai");
    pane.chainList.set(GPT, [SONNET, WEAKER_GPT]);

    // Sonnet is first in the chain and of another family: passed over.
    expect(await pane.runner.sameFamilyFallback(pane.ctx)).toMatchObject(model(WEAKER_GPT));
  });

  test("is none when the chain holds only models of another family", async () => {
    const pane = fixture(GPT);
    pane.families.set(GPT, "openai");
    pane.families.set(SONNET, "anthropic");
    pane.chainList.set(GPT, [SONNET]);

    expect(await pane.runner.sameFamilyFallback(pane.ctx)).toBeUndefined();
  });

  test("is none, with a warning, for a model whose family the catalog cannot tell", async () => {
    const pane = fixture(GPT);
    pane.families.set(GPT, "unknown");
    pane.families.set(WEAKER_GPT, "unknown");
    pane.chainList.set(GPT, [WEAKER_GPT]);

    expect(await pane.runner.sameFamilyFallback(pane.ctx)).toBeUndefined();
    expect(pane.warnings).toEqual([
      "legion: the session's model names no family the catalog knows, so no weaker model of its family is chosen",
    ]);
  });

  test("a step to it sets the model and arms the return to the model the walk left", async () => {
    const pane = fixture(GPT);
    pane.modelChange(GPT);

    expect(await pane.runner.stepDownTo(pane.ctx, model(WEAKER_GPT))).toBe(true);

    expect(pane.setModelCalls).toEqual([WEAKER_GPT]);
    expect(pane.last()?.arming).toMatchObject({
      restoreTo: GPT,
      cause: "refusal",
      dueAt: pane.live.now + HOUR,
    });
  });

  test("a step the host refuses leaves the model and arms nothing", async () => {
    const pane = fixture(GPT);
    pane.modelChange(GPT);
    pane.live.setModelAnswers = false;

    expect(await pane.runner.stepDownTo(pane.ctx, model(WEAKER_GPT))).toBe(false);
    expect(pane.saved).toEqual([]);
  });
});

// The tests' clock of the return (`fallbackClock`), which the real-pane cases hold from outside
// the pane's process: what they read of when a wait ended is the time this clock gave.
describe("a clock a test holds (fallbackClock)", () => {
  const directory = temporaryDirectory("fallback-clock");
  /** Writes `at` as the clock's reading, a new file renamed over the old one, as a test does. */
  const set = (file: string, at: number): void => {
    writeFileSync(`${file}.next`, String(at));
    renameSync(`${file}.next`, file);
  };
  /** A log that keeps each warning's message, as Oh My Pi's logger would write it. */
  const warningsLog = () => {
    const warnings: string[] = [];
    return { warnings, log: { warn: (message: string) => void warnings.push(message) } };
  };

  test("is absent where no file is named, as in every deployment", () => {
    const { warnings, log } = warningsLog();
    expect(fallbackClock({}, log)).toBeUndefined();
    expect(fallbackClock({ [FALLBACK_CLOCK_FILE]: "" }, log)).toBeUndefined();
    expect(warnings).toEqual([]);
  });

  test("reads its file, runs a timer the reading has reached at once, and a later one at the write that reaches it", async () => {
    const file = join(directory, "clock");
    set(file, 1_000);
    const { warnings, log } = warningsLog();
    const clock = fallbackClock({ [FALLBACK_CLOCK_FILE]: file }, log);
    if (clock === undefined) throw new Error("a named file gave no clock");
    expect(clock.now()).toBe(1_000);
    const ran: string[] = [];
    clock.arm(() => ran.push(`now at ${clock.now()}`), 0);
    expect(ran).toEqual(["now at 1000"]);

    clock.arm(() => ran.push(`499 at ${clock.now()}`), 499);
    clock.arm(() => ran.push(`500 at ${clock.now()}`), 500);
    // One reading reaches the first timer and not the second: both are read in the same pass, so
    // once the first has run the second's absence is decided.
    set(file, 1_499);
    await until("the timer the reading 1499 reaches to run", () => ran.length === 2);
    expect(ran).toEqual(["now at 1000", "499 at 1499"]);
    set(file, 1_500);
    await until("the timer the reading 1500 reaches to run", () => ran.length === 3);
    expect(ran).toEqual(["now at 1000", "499 at 1499", "500 at 1500"]);
    expect(warnings).toEqual([]);
  });

  // A pane that inherited the variable from somewhere it does not hold, as no deployment sets it:
  // the plugin still loads, and the fallback reads the wall clock and the host's timers.
  test("names a file in a directory that does not exist: the plugin loads with no clock and one warning, so the return reads the wall clock", () => {
    const { warnings, log } = warningsLog();
    expect(
      fallbackClock({ [FALLBACK_CLOCK_FILE]: join(directory, "missing", "clock") }, log)
    ).toBeUndefined();
    expect(warnings).toEqual([expect.stringContaining("cannot be watched")]);
  });

  // The wall clock here is the test's own (`setSystemTime`), so what the clock reads is a number
  // this row set, not a reading of the machine's clock.
  test("whose file can no longer be read reads the wall clock for good, with one warning, and runs its timers on the process's own", async () => {
    const wallAt = 1_234_567;
    setSystemTime(new Date(wallAt));
    try {
      const file = join(directory, "removed");
      set(file, 1_000);
      const { warnings, log } = warningsLog();
      const clock = fallbackClock({ [FALLBACK_CLOCK_FILE]: file }, log);
      if (clock === undefined) throw new Error("a named file gave no clock");
      const ran: string[] = [];
      clock.arm(() => ran.push("armed before"), 500);
      expect(ran).toEqual([]);
      rmSync(file);
      expect(clock.now()).toBe(wallAt);
      expect(clock.now()).toBe(wallAt);
      expect(warnings).toEqual([expect.stringContaining("could not be read")]);
      // The timer armed on the held clock was due at 1500, which the wall clock is past.
      await until("the timer armed before the read failed to run", () => ran.length === 1);
      clock.arm(() => ran.push("armed after"), 0);
      await until("the timer armed on the wall clock to run", () => ran.length === 2);
      expect(ran).toEqual(["armed before", "armed after"]);
      expect(warnings).toHaveLength(1);

      // A file that holds no reading is the same failure.
      const garbled = join(directory, "garbled");
      writeFileSync(garbled, "not a time");
      const garbledLog = warningsLog();
      expect(fallbackClock({ [FALLBACK_CLOCK_FILE]: garbled }, garbledLog.log)?.now()).toBe(wallAt);
      expect(garbledLog.warnings).toEqual([expect.stringContaining("could not be read")]);
    } finally {
      setSystemTime();
    }
  });
});
