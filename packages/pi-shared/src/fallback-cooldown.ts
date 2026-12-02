import { lastCustomEntry } from "./custom-entry";
import { integerSetting, type StallLimitsLog } from "./stall-limits";

/**
 * The cooldown a worker's model fallback runs on (INFRA-956 R1): how long a session stays on the
 * next model of its chain after its own model failed a turn, and when it goes back.
 *
 * Pure, in the shape of `phase-stall.ts`: it imports nothing of Oh My Pi and reads no clock, so
 * every input carries the time it happened at and a test names that time. The runner that drives
 * it owns the host's events and the model switch; this module decides nothing but the waits.
 *
 * One rule holds for every fallback, whatever failed the turn and whichever model the session
 * moved to (dispatch://LINUX-2296/comment/7ff463a6-225f-4e14-9e4b-3f213e7eff98): the model that
 * failed waits out a cooldown that doubles each time that model fails again, one hour, then two,
 * four, and eight hours at most; the session's next step down the chain passes over every model
 * still in its cooldown; and once the cooldown of the session's own model is over, the session
 * goes back to it. Nothing else ends a cooldown: no message, no prompt of the daemon's, no input.
 * A clean turn on a model puts its next wait back to one hour; a turn that ended in a provider
 * error which is no content filter is no input at all. Before, a fallback the host applied for
 * any reason but a content filter was armed due at once and waited only for the host's own
 * suppression of the model, which can end at the next request: LINUX-2216 went back to the model
 * that failed 32 times in one turn, each within 233 ms of its switch.
 *
 * On a host that keeps each model's cooldown itself (`ctx.models.cooldownUntil`, LINUX-2309's Oh
 * My Pi member), the host owns the clock and the return, and this machine doubles nothing: an
 * arming of a fallback that host applied (`host-cooldown`) records the due time that host's
 * cooldown gives, as the deadline of the model it goes back to, and raises no level
 * (`FallbackArming.hostCooldown`).
 */

/** Why the session fell back: its turn was refused by a content filter, or anything else the host
 * steps down the chain for (a rate limit, an overload, a spent quota window). The record of each
 * arming names it; both wait out the same cooldown. */
export type FallbackCause = "refusal" | "other";

export interface FallbackArming {
  /** The selector the fallback moved the session off (`provider/id`, as the host's
   * `retry_fallback_applied.from` writes it). */
  readonly restoreTo: string;
  /** The `model_change` entry this arming is tied to; a newer model change supersedes it. */
  readonly entryId: string;
  /** Epoch ms: the moment the wait counts from, the record of when it was armed. `dueAt` is this
   * and the wait the fallback bought. Absent from an arming an older build recorded; nothing
   * decides on it. */
  readonly armedAt?: number;
  /** Epoch ms: the earliest time to put the session back. */
  readonly dueAt: number;
  /** Why the session fell back, as a record: it decides nothing. */
  readonly cause: FallbackCause;
  /** The thinking level the session ran at before the fallback's first step (`xhigh`, `auto`, as
   * the session's `thinking_level_change` entry names it), which the return sets again with the
   * model while the session still runs at `fallbackLevel`. Absent when the branch records no level
   * before the fallback, and in a record an older build wrote: the return then sets the model
   * alone. */
  readonly thinkingLevel?: string;
  /** The level the fallback's switch left the session at, as the branch named it when the arming
   * was made. A different level at the return was set since, and the return leaves it. Absent
   * when the branch named none. */
  readonly fallbackLevel?: string;
  /** Set on the arming of a fallback a host that keeps each model's cooldown itself
   * (`ctx.models.cooldownUntil`) applied: `dueAt` is the end of that host's cooldown of the model it
   * goes back to, as the runner read it when the arming was made, or the deadline an earlier step
   * of the same walk recorded where that is later (`packages/pi-legion/src/model-fallback.ts` says
   * how), and no level of this machine's rose for it. Absent from every arming this machine's own
   * cooldown decided, and from a record an older build wrote. */
  readonly hostCooldown?: true;
}

export interface FallbackCooldownState {
  readonly arming?: FallbackArming;
  /** How long the next cooldown of each model waits, as a doubling level (1 = the base wait),
   * keyed by the model's `provider/id` (`modelSelector`). */
  readonly levels: Readonly<Record<string, number>>;
  /** Epoch ms: the end of the cooldown of each model that failed a turn, keyed as `levels` is. A
   * model is in its cooldown until that time (`inCooldown`), and the session's next step down the
   * chain passes it over. Absent when no model is in one, and from a record an older build wrote. */
  readonly cooldowns?: Readonly<Record<string, number>>;
}

export type FallbackCooldownInput =
  /** The host moved the session off `failedModel`, writing the `model_change` entry `entryId`; the
   * session goes back to `restoreTo`. */
  | {
      readonly kind: "fallback-applied";
      readonly restoreTo: string;
      /** The `provider/id` of the model `restoreTo` names, which keys its cooldown. */
      readonly restoreModel: string;
      /** The `provider/id` of the model that failed the turn: the one whose cooldown starts, and
       * whose level rises. It is `restoreModel` when the session fell back off its own model, and
       * a model further down the chain when a fallback model failed too. */
      readonly failedModel: string;
      /** The thinking level the session ran at before the fallback, and the level the switch left
       * (`FallbackArming`), each undefined when none is known. Required, so no caller drops one
       * by leaving it out. */
      readonly thinkingLevel: string | undefined;
      readonly fallbackLevel: string | undefined;
      readonly entryId: string;
      readonly cause: FallbackCause;
      readonly now: number;
    }
  /** On a host that keeps each model's cooldown itself, a fallback that host applied: the session
   * moved off its model, writing the `model_change` entry `entryId`, and goes back to `restoreTo`
   * at `dueAt`, the end of that host's cooldown of `restoreModel` (its `provider/id`). That time is
   * kept as `restoreModel`'s deadline; no level rises and no other cooldown starts. */
  | {
      readonly kind: "host-cooldown";
      readonly restoreTo: string;
      readonly restoreModel: string;
      readonly dueAt: number;
      readonly thinkingLevel: string | undefined;
      readonly fallbackLevel: string | undefined;
      readonly entryId: string;
      readonly cause: FallbackCause;
      readonly now: number;
    }
  /** The host that keeps each model's cooldown itself still holds the model the arming goes back
   * to, until `until`: the return waits for it. */
  | { readonly kind: "held"; readonly until: number }
  /** The session is back on the arming's `restoreTo`. */
  | { readonly kind: "restored"; readonly now: number }
  /** A model change that is not this arming's: the operator's `/model`, the host's own restore,
   * another session, or a launch that started the session on another model and wrote no
   * `model_change`. Nothing the fallback did is undone. */
  | { readonly kind: "superseded"; readonly now: number }
  /** A turn the model `selector` names (`provider/id`) served, which ended with no provider error.
   * A turn that ended in a provider error which is no content filter is no input: it changes
   * nothing here. */
  | { readonly kind: "clean-turn"; readonly selector: string };

/** How long a fallback off a selector at `level` waits: the base doubled `level - 1` times, at
 * most the cap. */
function waitMs(limits: FallbackCooldownLimits, level: number): number {
  return Math.min(limits.baseMs * 2 ** (level - 1), limits.maxMs);
}

/** The doubling level one selector stands at: 1 for a selector no fallback has left yet, and for a
 * level a record of another build left unusable. */
function levelOf(state: FallbackCooldownState, selector: string): number {
  const level = state.levels[selector];
  return Number.isInteger(level) && level >= 1 ? level : 1;
}

/** The cooldowns still running at `now`, with `keep`'s whatever its time: a state's record holds
 * no cooldown that is over, so it stays as small as the chain. */
function runningCooldowns(
  cooldowns: Readonly<Record<string, number>> | undefined,
  now: number,
  keep?: string
): Record<string, number> {
  const running: Record<string, number> = {};
  for (const [model, until] of Object.entries(cooldowns ?? {})) {
    if (until > now || model === keep) running[model] = until;
  }
  return running;
}

/** `levels` and `cooldowns` as a state holds them: no `cooldowns` key when none runs. */
function withCooldowns(
  levels: Readonly<Record<string, number>>,
  cooldowns: Readonly<Record<string, number>>
): FallbackCooldownState {
  return Object.keys(cooldowns).length === 0 ? { levels } : { levels, cooldowns };
}

/** Whether `model` (`provider/id`) is in its cooldown at `now`: a step down the chain passes it
 * over. */
export function inCooldown(state: FallbackCooldownState, model: string, now: number): boolean {
  const until = state.cooldowns?.[model];
  return until !== undefined && until > now;
}

/** The thinking levels an arming records: no key for a level that is unknown, as a state with no
 * arming records no `arming` key (`recordedFallbackCooldown`). */
function thinkingOf(
  thinkingLevel: string | undefined,
  fallbackLevel: string | undefined
): { readonly thinkingLevel?: string; readonly fallbackLevel?: string } {
  return {
    ...(thinkingLevel === undefined ? {} : { thinkingLevel }),
    ...(fallbackLevel === undefined ? {} : { fallbackLevel }),
  };
}

/**
 * The state after one input.
 *
 * A fallback starts the cooldown of the model that failed, `waitMs` from now, and raises that
 * model's level, because the **next** cooldown of the same model must last longer. The level
 * stops climbing once its wait has reached the cap: a higher level would buy nothing and could
 * only overflow. A model further down the chain that fails raises its own level, never the level
 * of the model the session goes back to. The return is due when the cooldown of the model it goes
 * back to ends: the new one when that model is the one that failed, and the one that model is
 * already in otherwise. A return to a model with no cooldown on record waits the failed model's,
 * and that wait is recorded as the deadline of the model it goes back to, so every arming this
 * machine makes holds one (`upgradeRecordedArming`). The cause does not change the wait.
 *
 * An arming of a fallback a host that keeps each model's cooldown itself applied (`host-cooldown`)
 * takes the due time it is given, as the deadline of the model it goes back to, and changes no
 * level; `held` moves a due time later, never sooner.
 */
export function stepFallbackCooldown(
  state: FallbackCooldownState,
  input: FallbackCooldownInput,
  limits: FallbackCooldownLimits
): FallbackCooldownState {
  switch (input.kind) {
    case "fallback-applied": {
      const { restoreTo, restoreModel, failedModel, entryId, cause, now } = input;
      const level = levelOf(state, failedModel);
      const wait = waitMs(limits, level);
      const cooldowns: Record<string, number> = {
        ...runningCooldowns(state.cooldowns, now, restoreModel),
        [failedModel]: now + wait,
      };
      const dueAt = cooldowns[restoreModel] ?? now + wait;
      cooldowns[restoreModel] = dueAt;
      return {
        arming: {
          restoreTo,
          entryId,
          armedAt: now,
          dueAt,
          cause,
          ...thinkingOf(input.thinkingLevel, input.fallbackLevel),
        },
        ...withCooldowns(
          { ...state.levels, [failedModel]: wait < limits.maxMs ? level + 1 : level },
          cooldowns
        ),
      };
    }
    case "host-cooldown": {
      const { restoreTo, restoreModel, dueAt, entryId, cause, now } = input;
      return {
        arming: {
          restoreTo,
          entryId,
          armedAt: now,
          dueAt,
          cause,
          ...thinkingOf(input.thinkingLevel, input.fallbackLevel),
          hostCooldown: true,
        },
        ...withCooldowns(state.levels, {
          ...runningCooldowns(state.cooldowns, now),
          [restoreModel]: dueAt,
        }),
      };
    }
    case "held": {
      const arming = state.arming;
      return arming === undefined || input.until <= arming.dueAt
        ? state
        : { ...state, arming: { ...arming, dueAt: input.until } };
    }
    case "restored":
    case "superseded":
      return withCooldowns(state.levels, runningCooldowns(state.cooldowns, input.now));
    case "clean-turn":
      return levelOf(state, input.selector) === 1
        ? state
        : { ...state, levels: { ...state.levels, [input.selector]: 1 } };
  }
}

/**
 * The arming to act on now, or undefined: every arming waits for its own due time and for nothing
 * else.
 *
 * This is the one place the due time is decided, and the only thing the runner's `context` hook
 * asks before it reads the session's branch at all, so the requests that wait read the clock alone
 * (`packages/pi-legion/src/model-fallback.ts`).
 */
export function restoreDue(state: FallbackCooldownState, now: number): FallbackArming | undefined {
  const arming = state.arming;
  if (arming === undefined) return undefined;
  return now >= arming.dueAt ? arming : undefined;
}

/**
 * `state` with the deadline a record an older build wrote lacks: such a record holds no
 * `cooldowns` entry for the model its arming goes back to, which this build reads as a model in no
 * cooldown, while every arming this build's machine makes holds one (`stepFallbackCooldown`).
 *
 * - An arming that waited out a cooldown of its own, a content filter's or any due later than the
 *   moment it was armed: its due time is that model's deadline, past or not.
 * - Any other arming was due at once: every older build armed a fallback for anything but a
 *   content filter with `dueAt` the moment it was armed (`armedAt`, where it recorded one), its
 *   wait the host's own suppression. Read as it stands, it would put a resumed session back on the
 *   failed model at once, so it is made due a cooldown after that moment, as every fallback is
 *   now, on the model it goes back to (`restoreModel`, its `provider/id`), which such a record
 *   names as the one that failed.
 *
 * A state that holds the deadline is answered as it is, whatever its due time: a fallback model's
 * failure recorded after that deadline is due at once and charges no one.
 */
export function upgradeRecordedArming(
  state: FallbackCooldownState,
  restoreModel: string,
  limits: FallbackCooldownLimits
): FallbackCooldownState {
  const arming = state.arming;
  if (arming === undefined || state.cooldowns?.[restoreModel] !== undefined) return state;
  if (
    arming.cause === "refusal" ||
    (arming.armedAt !== undefined && arming.dueAt > arming.armedAt)
  ) {
    return { ...state, cooldowns: { ...state.cooldowns, [restoreModel]: arming.dueAt } };
  }
  return stepFallbackCooldown(
    state,
    {
      kind: "fallback-applied",
      restoreTo: arming.restoreTo,
      restoreModel,
      failedModel: restoreModel,
      thinkingLevel: arming.thinkingLevel,
      fallbackLevel: arming.fallbackLevel,
      entryId: arming.entryId,
      cause: arming.cause,
      now: arming.armedAt ?? arming.dueAt,
    },
    limits
  );
}

export interface FallbackCooldownLimits {
  /** How long the first fallback off a selector waits. */
  readonly baseMs: number;
  /** The longest wait the doubling reaches. */
  readonly maxMs: number;
}

/** The numbers a deployment that sets neither variable gets. */
export const DEFAULT_FALLBACK_COOLDOWN: FallbackCooldownLimits = {
  // 1 hour is the window Anthropic documents for its own post-refusal routing, and the window the
  // specification names.
  baseMs: 3_600_000,
  // 8 hours: a model that keeps failing the same context is tried three times a day rather than
  // every hour, and a worker's context rarely outlives that.
  maxMs: 28_800_000,
};

/** The least either variable may be set to. A live proof sets them to a few seconds; anything
 * under a second is a typo, and a base of 0 would restore the session inside its own turn. */
const LEAST_COOLDOWN_MS = 1_000;

/**
 * The cooldown this worker runs on, read from its own environment as `stallLimits` reads its four
 * (`src/stall-limits.ts`). No variable is required: a deployment that sets neither gets one hour
 * and eight hours, and a live proof sets both to a few seconds.
 */
export function fallbackCooldownLimits(
  env: Record<string, string | undefined>,
  log: StallLimitsLog
): FallbackCooldownLimits {
  return {
    baseMs: integerSetting(
      env,
      log,
      "LEGION_REFUSAL_COOLDOWN_MS",
      DEFAULT_FALLBACK_COOLDOWN.baseMs,
      LEAST_COOLDOWN_MS
    ),
    maxMs: integerSetting(
      env,
      log,
      "LEGION_REFUSAL_COOLDOWN_MAX_MS",
      DEFAULT_FALLBACK_COOLDOWN.maxMs,
      LEAST_COOLDOWN_MS
    ),
  };
}

/** The custom transcript entry (`pi.appendEntry`) holding the state after each change, so a worker
 * the daemon relaunches with `--resume` restores its due time and its levels from the branch. */
export const LEGION_FALLBACK_ENTRY = "legion-model-fallback";

/** The state as a record holds it, for the caller's `pi.appendEntry(LEGION_FALLBACK_ENTRY, …)`:
 * a state with no arming records none rather than an `arming` key a reader would find present and
 * undefined, and one with no cooldown records no `cooldowns` key. */
export function recordedFallbackCooldown(state: FallbackCooldownState): FallbackCooldownState {
  return {
    ...(state.arming === undefined ? {} : { arming: state.arming }),
    levels: state.levels,
    ...(state.cooldowns === undefined || Object.keys(state.cooldowns).length === 0
      ? {}
      : { cooldowns: state.cooldowns }),
  };
}

/** The arming one record's `arming` field holds, or undefined when it is not one this build can
 * read. An arming with no `armedAt` is one an older build recorded, and reads without it; a record
 * with no `thinkingLevel` (an older build's) is read with none, and one with no `hostCooldown`
 * reads as an arming this machine's own cooldown decided. */
function armingFrom(value: unknown): FallbackArming | undefined {
  if (typeof value !== "object" || value === null) return undefined;
  const restoreTo = "restoreTo" in value ? value.restoreTo : undefined;
  const entryId = "entryId" in value ? value.entryId : undefined;
  const armedAt = "armedAt" in value ? value.armedAt : undefined;
  const dueAt = "dueAt" in value ? value.dueAt : undefined;
  const cause = "cause" in value ? value.cause : undefined;
  const thinkingLevel = "thinkingLevel" in value ? value.thinkingLevel : undefined;
  const fallbackLevel = "fallbackLevel" in value ? value.fallbackLevel : undefined;
  const hostCooldown = "hostCooldown" in value ? value.hostCooldown : undefined;
  if (typeof restoreTo !== "string" || restoreTo === "") return undefined;
  if (typeof entryId !== "string" || entryId === "") return undefined;
  if (armedAt !== undefined && (typeof armedAt !== "number" || !Number.isFinite(armedAt))) {
    return undefined;
  }
  if (typeof dueAt !== "number" || !Number.isFinite(dueAt)) return undefined;
  if (cause !== "refusal" && cause !== "other") return undefined;
  for (const level of [thinkingLevel, fallbackLevel]) {
    if (level !== undefined && (typeof level !== "string" || level === "")) return undefined;
  }
  if (hostCooldown !== undefined && hostCooldown !== true) return undefined;
  return {
    restoreTo,
    entryId,
    ...(armedAt === undefined ? {} : { armedAt }),
    dueAt,
    cause,
    ...(typeof thinkingLevel === "string" ? { thinkingLevel } : {}),
    ...(typeof fallbackLevel === "string" ? { fallbackLevel } : {}),
    ...(hostCooldown === true ? { hostCooldown } : {}),
  };
}

/** The levels one record's `levels` field holds, or undefined when it holds anything that is not
 * a whole level of 1 or more. */
function levelsFrom(value: unknown): Record<string, number> | undefined {
  if (typeof value !== "object" || value === null) return undefined;
  const levels: Record<string, number> = {};
  for (const [selector, level] of Object.entries(value)) {
    if (!Number.isInteger(level) || level < 1) return undefined;
    levels[selector] = level;
  }
  return levels;
}

/** The cooldowns one record's `cooldowns` field holds: none for a record with no such field (an
 * older build's), and undefined when it holds anything that is not a finite time. */
function cooldownsFrom(value: unknown): Record<string, number> | undefined {
  if (value === undefined) return {};
  if (typeof value !== "object" || value === null) return undefined;
  const cooldowns: Record<string, number> = {};
  for (const [model, until] of Object.entries(value)) {
    if (typeof until !== "number" || !Number.isFinite(until)) return undefined;
    cooldowns[model] = until;
  }
  return cooldowns;
}

/** The state one entry's data holds, or undefined when it holds none this build understands: an
 * entry an older build wrote, or one with a field of the wrong type, is passed over rather than
 * read in part. */
function fallbackCooldownFrom(data: object): FallbackCooldownState | undefined {
  const levels = levelsFrom("levels" in data ? data.levels : undefined);
  if (levels === undefined) return undefined;
  const cooldowns = cooldownsFrom("cooldowns" in data ? data.cooldowns : undefined);
  if (cooldowns === undefined) return undefined;
  const counts = withCooldowns(levels, cooldowns);
  const recorded = "arming" in data ? data.arming : undefined;
  if (recorded === undefined) return counts;
  const arming = armingFrom(recorded);
  return arming === undefined ? undefined : { arming, ...counts };
}

/** The state the branch's newest readable fallback entry holds, or undefined when it holds none (a
 * session that has never fallen back). */
export function restoreFallbackCooldown(
  branch: readonly unknown[]
): FallbackCooldownState | undefined {
  return lastCustomEntry(branch, LEGION_FALLBACK_ENTRY, fallbackCooldownFrom);
}
