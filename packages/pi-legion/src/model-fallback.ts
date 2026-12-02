import { existsSync, type FSWatcher, readFileSync, watch } from "node:fs";
import { basename, dirname } from "node:path";
import { messageFor } from "@legion/envoy-client/errors";
import { jsonLineRecord } from "@legion/envoy-client/json-line-record";
import {
  type FallbackChainContext,
  type FallbackChainLog,
  modelSelector,
} from "@legion/pi-shared/fallback-chain";
import {
  type FallbackCooldownInput,
  type FallbackCooldownLimits,
  type FallbackCooldownState,
  inCooldown,
  restoreDue,
  stepFallbackCooldown,
  upgradeRecordedArming,
} from "@legion/pi-shared/fallback-cooldown";
import type {
  AgentEndEvent,
  HostModel,
  ModelChangeEntry,
  RetryFallbackAppliedEvent,
  SessionContext,
  ThinkingLevelChangeEntry,
} from "@legion/pi-shared/pi-types";
import {
  classifyProviderError,
  classifyTurnEnd,
  lastAssistantMessage,
} from "@legion/pi-shared/provider-refusal";
import { createRunEnds, turnGoesOn } from "./turn-end";

/**
 * The session's model across a failed turn (INFRA-956 R1): a content filter that refuses a Legion
 * role's turn sends the next request to the next model of Oh My Pi's fallback chain, in the same
 * session, as the host's own walk does for a refusal or an error, and the session comes back to
 * its own model, at the thinking level it ran at before the fallback, after a cooldown that grows
 * each time that model fails again. The cooldown is the same whatever failed the turn and
 * whichever model the session moved to, and only its time ends it
 * (dispatch://LINUX-2296/comment/7ff463a6-225f-4e14-9e4b-3f213e7eff98).
 *
 * A host that keeps each model's cooldown itself (`ctx.models.cooldownUntil`, LINUX-2309's Oh My
 * Pi member; the pinned host has none) owns the clock and the return. For a fallback that host
 * applies, this runner doubles no wait and makes no return: it records when that host's cooldown
 * of the model the session goes back to ends, and the host returns the session at its first prompt
 * after that (its `retry.fallbackRevertPolicy: cooldown-expiry`, which is that host's default; a
 * deployment that sets it to `never` must drop that setting when `.omp-pin` moves to such a host).
 * Its own step down the chain, for a content filter that host did not walk, leaves the host no
 * fallback to return from and no cooldown, so this runner makes that return, after the base wait
 * and never a doubled one. Every return this runner makes waits until the host no longer holds the
 * model it goes back to (`held`), and every step down the chain passes over a model the host holds.
 *
 * A relaunch loses the host's record of its fallback and of its cooldowns. A relaunched worker
 * that its launch put back on its own model stays there. One still on the fallback goes back at
 * the due time the transcript's record holds, which is the end of the host's cooldown when the
 * fallback happened, never later unless the host holds that model again; a fallback the record
 * does not hold goes back one base wait after the first step of its walk.
 *
 * Every collaborator is a field of `ModelFallbackDeps`, the shape
 * `packages/pi-shared/src/phase-reminder.ts` has: this module imports nothing of Oh My Pi, so a
 * unit test drives it with no host, and `packages/pi-legion/extensions/legion.ts` is the only
 * file that knows what `pi` is. The waits are decided by the cooldown machine
 * (`@legion/pi-shared/fallback-cooldown`); this runner owns the host's events and the switch.
 *
 * Nothing here throws out of a host event handler: every failure is one `log.warn` and a return.
 */

/** The slice of the host's session context this runner reads; a `SessionContext`
 * (`@legion/pi-shared/pi-types`) is one, and a unit test builds one by hand. */
export interface ModelFallbackContext {
  readonly sessionManager: {
    readonly getBranch?: () => readonly unknown[];
    /** The session the context is on now: read on each side of a switch of the model, so a pane
     * that moved to another session in between is named. */
    readonly getSessionId?: () => string;
  };
  readonly models?: SessionContext["models"];
  readonly modelRegistry?: SessionContext["modelRegistry"];
  /** The host's `ctx.isIdle()`: false while a turn runs. The timer's return waits for it. */
  readonly isIdle?: () => boolean;
  /** The host's `ctx.hasPendingMessages()`: true while the host holds a message to steer or follow
   * the turn, which a continuation then reads its model for. The timer counts a pane that holds
   * one as busy even when it runs no turn, so it makes no return while the message is held. */
  readonly hasPendingMessages?: () => boolean;
}

export interface ModelFallbackDeps {
  /** `pi.setModel`: switches the session's model as `/model` does, and answers false when no
   * credential of this session serves it. */
  readonly setModel: (model: HostModel) => Promise<boolean>;
  /** `pi.setThinkingLevel`: sets the session's thinking level as `/thinking` does. `setModel`
   * keeps the level the session runs at, the fallback model's, for a model that names no default
   * level of its own (`#reapplyThinkingLevel`, `session/model-controls.ts:347-349` at tag
   * `v18.18.6-sami.20261130-161159`), so the return sets the level after the model. */
  readonly setThinkingLevel: (level: string) => void;
  /** Persists the state where a relaunch of this worker reads it again (the Oh My Pi transcript
   * entry `LEGION_FALLBACK_ENTRY`), on every change of it. */
  readonly saveState: (state: FallbackCooldownState) => void;
  /** Epoch ms. The cooldown machine reads no clock of its own, so every input carries this. */
  readonly now: () => number;
  readonly limits: FallbackCooldownLimits;
  /** `nextFallbackModel` (`@legion/pi-shared/fallback-chain`): the model below this one in the
   * deployment's own `retry.fallbackChains`. */
  readonly nextModel: (
    ctx: FallbackChainContext,
    model: HostModel,
    passOver: (candidate: HostModel) => boolean
  ) => Promise<HostModel | undefined>;
  readonly log: FallbackChainLog;
  /** The host's own timer for the pane (`SessionContext.setTimeout`): runs `callback` once,
   * `delayMs` from now, and answers whether it set the timer. This repository's `SessionContext`
   * slice keeps no handle to clear it by, so a callback that is no longer the current arming's
   * finds that out itself. */
  readonly armTimer: (callback: () => Promise<void>, delayMs: number) => boolean;
  /** The context of the pane a timer's return goes into, read when the timer fires: the
   * session the pane is on, or undefined when it is on none, or on one that is no Legion role's.
   * The runner itself checks that it is the session whose fallback state it holds. */
  readonly paneContext: () => Promise<ModelFallbackContext | undefined>;
  /** Tests only: told of each check of an arming, whichever trigger of the return made it
   *  (`ModelFallback.maybeRestore`: a run's `before_agent_start`, a request's `context`, the timer
   *  on an idle pane), with the moment it read (`now`), the due time it read it against and
   *  whether that made it due, so a test reads the program's own record of the checks that waited
   *  and the one that came back (`fallbackCheckRecord`). Unset in production. */
  readonly recordRestoreCheck?: ((check: RestoreCheck) => void) | undefined;
}

/** One check of an arming, for `ModelFallbackDeps.recordRestoreCheck`. */
export interface RestoreCheck {
  readonly at: number;
  readonly dueAt: number;
  readonly due: boolean;
}

/** Tests only: the file `fallbackCheckRecord` appends each `RestoreCheck` to, one JSON line each.
 *  Unset, as every deployment runs, nothing is written. */
export const FALLBACK_CHECK_RECORD_FILE = "LEGION_FALLBACK_CHECK_RECORD_FILE";

/** The `recordRestoreCheck` the file `env` names takes, or undefined where it names none. */
export function fallbackCheckRecord(
  env: Record<string, string | undefined>
): ((check: RestoreCheck) => void) | undefined {
  return jsonLineRecord<RestoreCheck>(env, FALLBACK_CHECK_RECORD_FILE);
}

/** Tests only: the file whose reading, epoch ms, is the model fallback's clock where it names one
 *  (`fallbackClock`). Unset, as every deployment runs, the fallback reads `Date.now()` and arms
 *  the pane's own host timer. */
export const FALLBACK_CLOCK_FILE = "LEGION_FALLBACK_CLOCK_FILE";

/** A clock a test holds from outside the pane's process (`fallbackClock`). */
export interface FallbackClock {
  /** The clock's reading now. */
  readonly now: () => number;
  /** Runs `due` once the reading is `delayMs` past the reading now: at once where that is now, and
   *  otherwise at the test's write that reaches it, or, once the clock has fallen back to the wall
   *  clock, on a timer of the process for what is left. */
  readonly arm: (due: () => void, delayMs: number) => void;
}

/**
 * The fallback clock the file `env` names, or undefined where it names none. Its reading is the
 * file's content, epoch ms, and it holds until the test that owns the file writes another, as a
 * new file renamed over it, so that no read meets half a reading; each such write runs every timer
 * the new reading has reached. So the test, and not the time a loaded machine takes, decides when
 * a return's wait is over (`ModelFallbackDeps.now` and `armTimer`). The watch on the file's
 * directory holds no process open, and ends once the test has removed the file.
 *
 * A clock that cannot run never takes the pane down: a directory that cannot be watched (one that
 * does not exist, say) gives no clock, so the pane reads `Date.now()` and arms its host's timer as
 * every deployment does; a read of the file that fails, or that holds no reading, turns the clock
 * into the wall clock for good, each timer still armed and every later one running on a timer of
 * the process for what is left of it. Either writes one warning to `log`.
 */
export function fallbackClock(
  env: Record<string, string | undefined>,
  log: FallbackChainLog
): FallbackClock | undefined {
  const file = env[FALLBACK_CLOCK_FILE];
  if (file === undefined || file === "") return undefined;
  const armed = new Set<{ readonly at: number; readonly due: () => void }>();
  /** Whether a read of the file has failed: the clock is the wall clock from then on. */
  let wall = false;
  const toWall = (cause: string): number => {
    if (!wall) {
      wall = true;
      log.warn(
        "legion: the model fallback's held clock could not be read; it reads the wall clock from now on",
        { file, cause }
      );
      for (const timer of armed) setTimeout(timer.due, Math.max(0, timer.at - Date.now()));
      armed.clear();
    }
    return Date.now();
  };
  const now = (): number => {
    if (wall) return Date.now();
    let text: string;
    try {
      text = readFileSync(file, "utf8");
    } catch (error) {
      return toWall(messageFor(error));
    }
    const reading = Number(text.trim());
    return Number.isFinite(reading) ? reading : toWall(`${file} holds no clock reading`);
  };
  const runReached = (reading: number): void => {
    for (const timer of [...armed]) {
      if (timer.at > reading) continue;
      armed.delete(timer);
      timer.due();
    }
  };
  const name = basename(file);
  let watcher: FSWatcher;
  try {
    watcher = watch(dirname(file), (_event, changed) => {
      if (changed !== name) return;
      if (!existsSync(file)) {
        watcher.close();
        return;
      }
      runReached(now());
    });
  } catch (error) {
    log.warn(
      "legion: the model fallback's held clock cannot be watched; the fallback reads the wall clock",
      { file, cause: messageFor(error) }
    );
    return undefined;
  }
  watcher.unref();
  return {
    now,
    arm: (due, delayMs) => {
      const reading = now();
      if (wall) {
        setTimeout(due, delayMs);
        return;
      }
      armed.add({ at: reading + delayMs, due });
      runReached(reading);
    },
  };
}

export interface ModelFallback {
  /** `session_start`, and every session change after it: the state the branch holds
   * (`restoreFallbackCooldown`), or undefined when this session has never fallen back. A
   * relaunched worker comes back with its due time and its doubling levels, and a session already
   * sitting on a fallback the record does not hold is armed from the branch itself. Every return
   * the state holds is this runner's to make from then on, on a host that keeps the cooldown
   * itself too: that host's own record of its fallback does not outlive the process. */
  readonly restore: (state: FallbackCooldownState | undefined, ctx: ModelFallbackContext) => void;
  /** The host's `retry_fallback_applied`: the host walked the chain itself, for a refusal or an
   * error, and the return waits out the cooldown whichever it was. On a host that keeps the
   * cooldown itself, the arming is only the record a relaunch reads: that host makes the return. */
  readonly armFromEvent: (event: RetryFallbackAppliedEvent, ctx: ModelFallbackContext) => void;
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
   * that step and does not take another. A run with no reply of its own (`createRunEnds`)
   * neither walks the fallback chain nor resets a cooldown. It makes no return: a return the
   * timer found the pane too busy for is made at the timer's first firing on an idle pane
   * (`maybeRestore`). */
  readonly turnSettled: (event: AgentEndEvent, ctx: ModelFallbackContext) => Promise<void>;
  /**
   * The return to the model the session fell back from, at the thinking level the session ran at
   * before the fallback (`FallbackArming.thinkingLevel`) unless that level changed since the
   * fallback's switch, which this runner makes in one place: one check of whether the arming is
   * due, with these triggers.
   *
   * - The host's `before_agent_start`: it runs before the first request of a run a prompt starts.
   * - The host's `context`: it runs before every request, but after the host has read that
   *   request's model, so a return made there is the model of the next request.
   * - A timer at the due time (`armTimer`): it is what puts back a run no prompt starts, an Envoy
   *   card's or a background job's result's, which neither hook reaches before that run's first
   *   request. The timer switches the model only on an idle pane: one that runs no turn and holds
   *   no queued message. A switch in the middle of a stream drops an OpenAI or Codex response,
   *   and a queued message is a steered continuation about to read its model. A timer that finds
   *   the pane busy fires again `BUSY_RECHECK_MS` later, and so on until a firing finds it idle,
   *   or until a hook has made the return; a busy turn's next `context` hook makes it one request
   *   on the fallback model later. A run that an agent-initiated wake starts before the first
   *   idle firing begins on the fallback model and comes back at its second request. A message
   *   the host holds on a pane that runs no turn keeps the timer firing four times a second and
   *   making no return until a hook runs: the run that message starts comes back as on main, at
   *   its `before_agent_start` when it is a prompt and at its second request otherwise.
   *
   * Each trigger only asks whether the cooldown is over. A prompt, the daemon's or a person's,
   * makes no return of its own before that: its run starts on the fallback model. On a host that
   * keeps the cooldown itself, no trigger makes the return from a fallback that host applied in
   * this process, and a return of this runner's that falls due while that host still holds the
   * model waits for the end of that host's cooldown (`held`).
   */
  readonly maybeRestore: (ctx: ModelFallbackContext) => Promise<void>;
}

/** The newest `model_change` on the branch, the one before it, and the one the walk ending there
 * started from. The entry before says which model a fallback left, and whether a new step
 * continues the walk a live arming began. */
interface NewestChange {
  readonly entry: ModelChangeEntry;
  readonly previous: ModelChangeEntry | undefined;
  /** The newest entry before `entry` that is no step of a fallback walk, or undefined when the
   * branch holds none: the model the session was on before this walk down the chain, which is
   * what an arming returns to (`restoreTarget`). */
  readonly walkedFrom: ModelChangeEntry | undefined;
  /** The thinking level the session ran at before the first step of this walk (`levelBefore`), or
   * undefined when the branch records none: the level an arming sets again with the model. */
  readonly walkedFromLevel: string | undefined;
  /** The level the session runs at now, as the branch's newest `thinking_level_change` names it
   * (`levelBefore` at the branch's end): read when an arming is made, it is the level the switch
   * left (`FallbackArming.fallbackLevel`); read at the return, it is compared with that. */
  readonly currentLevel: string | undefined;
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

/** A `thinking_level_change` as `getBranch()` hands it back (`ThinkingLevelChangeEntry`,
 * `src/pi-types.ts`): its type and its id, read as `isModelChange` reads its own. */
function isThinkingLevelChange(entry: unknown): entry is ThinkingLevelChangeEntry {
  return (
    typeof entry === "object" &&
    entry !== null &&
    "type" in entry &&
    entry.type === "thinking_level_change" &&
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

/**
 * The thinking level the session ran at just before `end`: what the newest `thinking_level_change`
 * before that index names, undefined when that entry names no level (a model that does not
 * think), and `auto` when the branch holds no such entry there. The host writes the entry each
 * time the level changes (`setThinkingLevel`, `session/model-controls.ts:576-626` at tag
 * `v18.18.6-sami.20261130-161159`), and each switch of the model writes its `model_change` before
 * the level it sets (`:331` and `:349`, and `session/turn-recovery.ts:3153-3155` for the host's
 * own walk), so the newest entry before a walk's first step is the level the session ran at before
 * that walk. `configured` is read first: it keeps `auto`, which `thinkingLevel` names as the level
 * one turn resolved it to. A new session writes its level at once unless it starts on `auto`, which
 * writes nothing until a turn resolves it (`sdk.ts:5595-5599`), so a branch with no entry is one
 * still on `auto`.
 */
function levelBefore(branch: readonly unknown[], end: number): string | undefined {
  for (let index = Math.min(end, branch.length) - 1; index >= 0; index -= 1) {
    const entry = branch[index];
    if (!isThinkingLevelChange(entry)) continue;
    const level = entry.configured ?? entry.thinkingLevel;
    return typeof level === "string" && level !== "" ? level : undefined;
  }
  return "auto";
}

function sameModel(a: HostModel | undefined, b: HostModel | undefined): boolean {
  return a !== undefined && b !== undefined && a.provider === b.provider && a.id === b.id;
}

/** The `provider/id` of the model `selector` names for this session, which keys that model's
 * cooldown and its level (`FallbackCooldownState`), or the selector itself where this session
 * resolves it to no model. A selector can carry more than the model (a thinking level, an
 * upstream route); the cooldown is the model's. */
function modelKey(ctx: ModelFallbackContext, selector: string): string {
  const model = ctx.models?.resolve?.(selector);
  return model === undefined ? selector : modelSelector(model);
}

/** Whether this host keeps each model's cooldown itself and makes the return from every fallback
 * it applies (`ctx.models.cooldownUntil`): this runner then doubles no wait, and makes no return
 * from a fallback that host applied in this process. */
function hostKeepsCooldowns(ctx: ModelFallbackContext): boolean {
  return typeof ctx.models?.cooldownUntil === "function";
}

/** When the host's own cooldown of `model` ends, where this host keeps one and it runs past `now`;
 * undefined otherwise, and always on a host that keeps none. */
function hostCooldownEnd(
  ctx: ModelFallbackContext,
  model: HostModel | undefined,
  now: number
): number | undefined {
  const until = model === undefined ? undefined : ctx.models?.cooldownUntil?.(model);
  return until !== undefined && Number.isFinite(until) && until > now ? until : undefined;
}

/** The `provider/id` of the model that served the run's last reply, which can be another model
 * than the one the session is on by the time the run ends (a return made after the host chose the
 * model of that reply's request, say), or undefined where the reply names none. */
function servedBy(event: AgentEndEvent): string | undefined {
  const reply = lastAssistantMessage(event);
  const provider = reply?.provider;
  const id = reply?.model;
  return provider === undefined || provider === "" || id === undefined || id === ""
    ? undefined
    : `${provider}/${id}`;
}

/** The steps of the walk the branch's newest `model_change` ends, oldest first: that entry and the
 * run of fallback entries before it (`walkStart`), or none when that entry is no step of a walk. */
function walkSteps(branch: readonly unknown[]): ModelChangeEntry[] {
  const steps: ModelChangeEntry[] = [];
  let at = modelChangeBefore(branch, branch.length);
  while (at >= 0) {
    const entry = branch[at];
    if (!isModelChange(entry) || !isLiveFallback(entry)) break;
    steps.unshift(entry);
    at = modelChangeBefore(branch, at);
  }
  return steps;
}

/** The newest `model_change` the branch holds with the entries around it, or undefined when it
 * holds none this build reads. */
function newestModelChange(ctx: ModelFallbackContext): NewestChange | undefined {
  const branch = ctx.sessionManager.getBranch?.() ?? [];
  const at = modelChangeBefore(branch, branch.length);
  if (at < 0) return undefined;
  const entry = branch[at];
  if (!isModelChange(entry)) return undefined;
  const beforeAt = modelChangeBefore(branch, at);
  const before = beforeAt < 0 ? undefined : branch[beforeAt];
  const start = walkStart(branch, at);
  const fromAt = modelChangeBefore(branch, start);
  const from = fromAt < 0 ? undefined : branch[fromAt];
  return {
    entry,
    previous: isModelChange(before) ? before : undefined,
    walkedFrom: isModelChange(from) ? from : undefined,
    walkedFromLevel: levelBefore(branch, start),
    currentLevel: levelBefore(branch, branch.length),
  };
}

/** The index of the first step of the walk ending at `at`, as the branch records it: the steps of
 * one walk are the run of fallback entries before `at`, so this is the oldest of that run, or `at`
 * itself when the change before it is no step of a walk. The `model_change` before this index is
 * the model the walk started from — the operator's `/model`, the host's own restore, the model the
 * session was given to begin with. */
function walkStart(branch: readonly unknown[], at: number): number {
  let start = at;
  let index = modelChangeBefore(branch, at);
  while (index >= 0) {
    const entry = branch[index];
    if (!isModelChange(entry) || !isLiveFallback(entry)) break;
    start = index;
    index = modelChangeBefore(branch, index);
  }
  return start;
}

/** When the branch says an entry was written, or undefined when this build cannot read it: the
 * host stamps every entry with an ISO time (`SessionEntryBase`,
 * `session/session-entries.ts:99-117` at the pinned tag). */
function changedAt(entry: ModelChangeEntry): number | undefined {
  const at = entry.timestamp === undefined ? Number.NaN : Date.parse(entry.timestamp);
  return Number.isFinite(at) ? at : undefined;
}

/** The longest delay a timer of the host's runtime holds: Bun, like Node, runs a timer whose delay
 * is longer than 2^31 - 1 ms after 1 ms. A wait past it is set in pieces (`armReturn`), and the
 * cooldown settings put no upper bound on a wait. */
const LONGEST_TIMER_MS = 2_147_483_647;

/**
 * How long a timer that found the pane busy waits before it looks again. A run that a wake starts
 * before the first firing on the idle pane begins on the fallback model (and comes back at its
 * second request), so the interval is the longest idle gap after a turn's end that the return can
 * still miss. Measured on 2026-11-20 over the 2,844 Oh My Pi transcripts this dev box wrote in a
 * day, as the time from a run's last assistant message to the next run's first message:
 *
 * - a background job's result: 9.4% of 6,227 come within 5 ms (a job that ended during the turn,
 *   whose result continues it with no idle firing possible at any interval), 11.1% within 250 ms,
 *   11.9% within 1 s, 15.5% within 5 s;
 * - an Envoy card: 0.1% of 9,161 within 250 ms, 0.8% within 1 s, 6.1% within 5 s;
 * - an IRC message: 0.2% of 6,451 within 250 ms, 0.8% within 1 s, 5.6% within 5 s.
 *
 * At 250 ms the return misses 0.1-0.2% of cards and IRC wakes and 1.7% of job results beyond the
 * 9.4% no interval catches; at 5 s it would miss about 6% of cards and IRC wakes. A firing reads
 * the pane's context, the session's claim and two host flags, and the timer fires four times a
 * second for as long as the pane is busy: while a turn runs, and while the host holds a message on
 * a pane that runs no turn, until a hook runs. That is a small cost against a turn's own requests.
 */
const BUSY_RECHECK_MS = 250;

export function createModelFallback(deps: ModelFallbackDeps): ModelFallback {
  let state: FallbackCooldownState = { levels: {} };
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

  /** Keeps the state and persists it, and only when the step changed it: every unchanged step of
   * the machine answers the state it was given. */
  const save = (next: FallbackCooldownState): void => {
    if (next === state) return;
    state = next;
    deps.saveState(next);
    armReturn();
  };

  /** The due time the host's timer is set for, so a save that leaves the arming's due time
   * where it was sets no second timer. */
  let timerFor: number | undefined;

  /** The session whose fallback state this runner holds: the one `restore` last read. A session
   * change moves the pane before `restore` reads the new session's state (a controller's re-claim
   * runs in between), and a timer that fires then has no session to make its return into. */
  let session: string | undefined;

  /** The `model_change` entry of the fallback a host that keeps the cooldown itself applied in
   * this process (`armFromEvent`), whose return that host makes: no trigger of this runner's makes
   * it, and no timer is set for it. `restore` clears it, since the host's own record of that
   * fallback does not outlive the process, and the arming the transcript holds is this runner's
   * to make from then on. */
  let hostReturns: string | undefined;

  /**
   * The timer trigger of the return (`ModelFallback.maybeRestore` states the rule): the host's
   * timer for the due time of the arming, in pieces no longer than a timer can hold, and
   * `BUSY_RECHECK_MS` apart while it finds the pane busy. It reads the arming from the state each
   * time it sets a timer, so a re-arm stops by itself once the arming is gone (put back by a hook,
   * superseded, or another session's state now): it sets no timer for an arming the state does not
   * hold.
   */
  const armReturn = (delayMs?: number): void => {
    const arming = state.arming;
    if (arming === undefined || arming.entryId === hostReturns || arming.dueAt === timerFor) return;
    const set = deps.armTimer(
      async () => {
        // A newer arming set a timer of its own; this one belongs to none.
        if (timerFor !== arming.dueAt) return;
        timerFor = undefined;
        // A timer that ran before the due time by this runner's clock (the host's clock ahead of
        // it, or a wait longer than one timer can hold) is set again for what is left.
        if (deps.now() < arming.dueAt) {
          armReturn();
          return;
        }
        let busy = false;
        try {
          const ctx = await deps.paneContext();
          if (ctx === undefined || ctx.sessionManager.getSessionId?.() !== session) return;
          busy = ctx.isIdle?.() === false || ctx.hasPendingMessages?.() === true;
          if (!busy) await restoreIfDue(ctx);
        } catch (error) {
          contained(
            "put the session back on the model it fell back from when its wait ended",
            error
          );
        }
        // A busy pane is looked at again. A timer that found it idle and could not set the model
        // leaves the return to the next request's hook, rather than trying again at once.
        if (busy) armReturn(BUSY_RECHECK_MS);
      },
      delayMs ?? Math.min(LONGEST_TIMER_MS, Math.max(0, arming.dueAt - deps.now()))
    );
    if (set) timerFor = arming.dueAt;
  };

  /** One step of the cooldown machine against the state this runner holds. */
  const step = (
    input: FallbackCooldownInput,
    limits: FallbackCooldownLimits = deps.limits
  ): FallbackCooldownState => stepFallbackCooldown(state, input, limits);

  /** The waits of a fallback this runner arms that is no fallback the host applied: the
   * deployment's doubling cooldown, or, on a host that keeps each model's cooldown itself, the
   * base wait and never a doubled one: that host owns the clock, and this runner only stands in
   * for a fallback that host holds no cooldown for (its own step down the chain, a walk no record
   * holds). */
  const ownLimits = (ctx: ModelFallbackContext): FallbackCooldownLimits =>
    hostKeepsCooldowns(ctx)
      ? { baseMs: deps.limits.baseMs, maxMs: deps.limits.baseMs }
      : deps.limits;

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
   * The selector a new arming returns to, with the thinking level it returns at: the model the
   * session was on before the first step of the walk this step belongs to, never one the chain
   * handed it in the middle, and the level the session ran at before that first step, never the
   * level a step of the walk set.
   *
   * Two records say what that model is, and the live arming is read first. A step continues a
   * walk when the `model_change` it arms on follows the arming's own entry: nothing moved the
   * session's model in between, so this is the same chain walked one step further down and the
   * model to come back to is the one that arming already names — the rule the reference
   * extension states (sjawhar/dotfiles `omp/extensions/fallback-event.ts`). This is also the
   * only record left when the walk began on a model no `model_change` names, a session's first.
   *
   * The branch says it for every walk this process holds no arming for: a relaunch into a walk
   * an older build left, a host walk `ownFallback` did not claim. Its steps are the run of
   * fallback entries before this one (`walkStart`), and the entry before them names the model
   * the walk started on. A walk after any other model change — the operator's `/model`, the
   * host's own restore — finds that change there and arms on the model it is leaving, which is
   * the same one. The level is the newest the branch records before that run (`levelBefore`).
   *
   * The arming keeps the selector whole, with whatever it carries beyond the model: the return
   * sets the model that selector resolves to, an upstream route included (`restoreIfDue`). The
   * cooldown keys the model by its `provider/id` (`modelKey`). The model
   * whose cooldown starts and whose level rises is the one that failed, never this one unless it
   * failed (`FallbackCooldownInput`): a continued walk leaves the return due when this model's
   * own cooldown ends.
   */
  const restoreTarget = (
    ctx: ModelFallbackContext,
    change: NewestChange,
    leaving: string
  ): {
    readonly restoreTo: string;
    readonly restoreModel: string;
    readonly thinkingLevel: string | undefined;
  } => {
    const arming = state.arming;
    const target =
      arming !== undefined && change.previous?.id === arming.entryId
        ? { restoreTo: arming.restoreTo, thinkingLevel: arming.thinkingLevel }
        : { restoreTo: change.walkedFrom?.model ?? leaving, thinkingLevel: change.walkedFromLevel };
    return { ...target, restoreModel: modelKey(ctx, target.restoreTo) };
  };

  /**
   * The plugin's own step down the chain, for a content filter the host did not walk: the host
   * leaves a refusal that lands after the model has already sent text where it is
   * (`turn-recovery.ts:2177-2211` and `:3605-3615` at tag
   * `v18.18.6-sami.20261130-161159`).
   *
   * The arming names the `model_change` entry **this** call wrote, read back from `getBranch()`
   * after it. The host's own fallback claim would not do: `pi.setModel` clears the active retry
   * fallback and appends an ordinary `model_change` (`session/model-controls.ts:327-331` at the
   * pinned tag), so nothing on the branch would carry the host's claim at all.
   *
   * The step walks the list of the model that refused, and passes over every model of it still in
   * its cooldown: this runner's own (`inCooldown`), and, on a host that keeps each model's
   * cooldown itself, that host's (`hostCooldownEnd`). A chain that leads back to a model that
   * failed earlier, such as Sol's to Opus and Opus's to Sol, would otherwise put the session back
   * on that model before its cooldown is over. A model passed over hands the step to the next
   * entry of the same list, never to that model's own list (`nextFallbackModel`). Where every
   * model of the list is in its cooldown, the session stays where it is.
   */
  const walkChain = async (ctx: ModelFallbackContext, current: HostModel): Promise<void> => {
    const selector = modelSelector(current);
    const chain = chainContext(ctx);
    if (chain === undefined) {
      deps.log.warn(
        "legion: a content filter refused this turn and this host exposes no model registry",
        {
          model: selector,
        }
      );
      return;
    }
    const now = deps.now();
    const cooling: string[] = [];
    const next = await deps.nextModel(chain, current, (candidate) => {
      if (sameModel(candidate, current)) return true;
      const inItsCooldown =
        hostCooldownEnd(ctx, candidate, now) !== undefined ||
        inCooldown(state, modelSelector(candidate), now);
      if (inItsCooldown) cooling.push(modelSelector(candidate));
      return inItsCooldown;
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
    await applyStep(ctx, current, next);
  };

  /** Sets `next` as one step down the chain from `current` and arms the return on the
   * `model_change` entry the switch wrote; answers whether the arming was saved. */
  const applyStep = async (
    ctx: ModelFallbackContext,
    current: HostModel,
    next: HostModel
  ): Promise<boolean> => {
    const selector = modelSelector(current);
    if (!(await deps.setModel(next))) {
      deps.log.warn("legion: the next model of the chain could not be set; staying on this one", {
        model: selector,
        next: modelSelector(next),
      });
      return false;
    }
    const change = newestModelChange(ctx);
    if (change === undefined) {
      deps.log.warn("legion: the model switch left no model_change entry to arm the return on", {
        model: selector,
        next: modelSelector(next),
      });
      return false;
    }
    const target = restoreTarget(ctx, change, selector);
    const now = deps.now();
    // On a host that keeps each model's cooldown itself, that host made no switch here and holds
    // no fallback to return from, nor any cooldown for the refusal: this runner makes the return,
    // after a wait that is never doubled (`ownLimits`), and no sooner than that host's own cooldown
    // of the model it goes back to ends.
    const armed = step(
      {
        kind: "fallback-applied",
        ...target,
        failedModel: selector,
        fallbackLevel: change.currentLevel,
        entryId: change.entry.id,
        cause: "refusal",
        now,
      },
      ownLimits(ctx)
    );
    const held = hostCooldownEnd(ctx, ctx.models?.resolve?.(target.restoreTo), now);
    save(
      held === undefined
        ? armed
        : stepFallbackCooldown(armed, { kind: "held", until: held }, deps.limits)
    );
    return true;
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
    const outcome = classifyTurnEnd(event);
    const current = ctx.models?.current?.();
    if (outcome.kind === "content-filter") {
      // A host build whose `retry_fallback_applied` carried no reason: the walk already happened
      // for this filter, and its arming waits out the cooldown as every arming does, so the
      // session steps down no further.
      if (applied?.reasoned === false && state.arming?.entryId === applied.entryId) return;
      // A dropped retry republishes the original end, not a reply from the fallback model
      // (`session/agent-session.ts:7291-7298, 7341-7352` at the pinned tag). When the host
      // already walked for this refusal, it needs no second step.
      if (republished && applied !== undefined) return;
      // Every other filter that ended a settling turn is one no fallback was applied **for**,
      // and the plugin steps the session down itself. A refusal of the fallback model after the
      // host walked an earlier one in the same turn is one of those: the host's own event said
      // what that walk was for, so this message is the session's second refusal, on the model it
      // just moved to, and leaving it alone would send the next request to the model that had
      // refused it.
      if (current === undefined) {
        deps.log.warn("legion: a content filter refused this turn and this host names no model");
        return;
      }
      await walkChain(ctx, current);
      return;
    }
    // A provider error that is no content filter leaves every wait where it is: a rate limit is
    // not the model refusing. Only a clean turn puts the wait of the model that served it back to
    // the base, and the reply names that model (`servedBy`): a return made after the host chose
    // the model of the reply's request leaves the session on another one. A reply that names no
    // model resets no wait.
    if (outcome.kind === "provider-error") return;
    const served = servedBy(event);
    if (served !== undefined) save(step({ kind: "clean-turn", selector: served }));
  };

  const restoreIfDue = async (ctx: ModelFallbackContext): Promise<void> => {
    const arming = state.arming;
    if (arming === undefined) return;
    // Whether the arming is due at all is decided in one place, the cooldown machine's
    // `restoreDue`, and asked before anything else: the host runs this before every provider
    // request, and an arming waits an hour to eight hours. The reads below — the whole session
    // branch, the whole model catalogue — would answer nothing for every one of those requests.
    // The `superseded` and `restored` bookkeeping skipped while an arming waits moves no model:
    // it is read again at the first request after the wait is over.
    const now = deps.now();
    const due = restoreDue(state, now);
    deps.recordRestoreCheck?.({ at: now, dueAt: arming.dueAt, due: due !== undefined });
    if (due === undefined) return;
    const newest = newestModelChange(ctx);
    // Any model change since the fallback — the operator's `/model`, the host's own restore,
    // another session resumed in this process — is not this arming's to undo. One host restore
    // is: where the host walked on from a model this runner's own step put the session on, its
    // restore goes back to that model, and the walk this runner began is still this runner's to
    // return from.
    const hostRestoredOwnStep =
      newest !== undefined &&
      arming.entryId !== hostReturns &&
      newest.previous?.id === arming.entryId &&
      newest.entry.role === "fallback" &&
      newest.entry.resolvedModelIsFallback !== true;
    if (newest === undefined || (newest.entry.id !== arming.entryId && !hostRestoredOwnStep)) {
      save(step({ kind: "superseded", now }));
      return;
    }
    // A fallback that a host keeping each model's cooldown itself applied in this process is that
    // host's to return from (`hostReturns`): its own restore supersedes the arming, above, and
    // nothing here moves the model.
    if (arming.entryId === hostReturns) return;
    const resolve = ctx.models?.resolve;
    // The return undoes the fallback's own move and nothing after it. A launch that names its
    // model (`--model @default`) moves the session without a `model_change` entry, so the
    // arming's entry can still be the newest while the session runs a model its deployment chose
    // since: the session goes back only while it still runs the model that entry names. A host
    // that names no current model cannot show that, so the arming ends, as it does below for a
    // model gone from the roster, rather than reading the branch again at every request.
    const current = ctx.models?.current?.();
    const fallback = newest.entry.model === undefined ? undefined : resolve?.(newest.entry.model);
    if (!sameModel(current, fallback)) {
      save(step({ kind: "superseded", now }));
      return;
    }
    const target = resolve?.(arming.restoreTo);
    if (target === undefined) {
      // Gone from this session's roster (a credential lost, a catalog change): nothing to go back
      // to, so the arming ends rather than being tried at every request for the rest of the run.
      save(step({ kind: "superseded", now }));
      return;
    }
    // The fallback's own entry names the same model as the target only where the fallback kept
    // the model and changed what else its selector carries, an upstream route, say. That return
    // still sets the model the arming's selector resolves to, with what it carries; only an entry
    // that names the arming's selector itself has nothing to undo.
    if (sameModel(current, target) && newest.entry.model === arming.restoreTo) {
      save(step({ kind: "restored", now }));
      return;
    }
    // A host that keeps each model's cooldown itself and holds the target still: the return waits
    // for the end of that cooldown, and the timer is set for it.
    const held = hostCooldownEnd(ctx, target, now);
    if (held !== undefined) {
      save(step({ kind: "held", until: held }));
      return;
    }
    const sessionBefore = ctx.sessionManager.getSessionId?.();
    const switched = await deps.setModel(target);
    const sessionAfter = ctx.sessionManager.getSessionId?.();
    if (sessionAfter !== sessionBefore) {
      // The record goes into the session the pane is on now, which is not this arming's: the
      // arming stays recorded in its own session, whose newest model change is still the
      // fallback, so its next return switches it.
      deps.log.warn(
        "legion: the pane moved to another session while the model it fell back from was set again",
        { model: arming.restoreTo, from: sessionBefore, to: sessionAfter }
      );
      return;
    }
    if (!switched) {
      deps.log.warn("legion: the model this session fell back from could not be set again", {
        model: arming.restoreTo,
      });
      return;
    }
    // The return sets the level the session ran at before the fallback (`setModel` leaves the
    // fallback's level or sets the target's default, `ModelFallbackDeps.setThinkingLevel`) while
    // the branch's level, read before the switch, is still the one the fallback's switch left. A
    // level set since (a person's `/thinking`) is not the fallback's move, and the return leaves
    // it, as the host's own restore does (`session/turn-recovery.ts:3713-3721` at the pinned tag).
    if (arming.thinkingLevel !== undefined && newest.currentLevel === arming.fallbackLevel)
      deps.setThinkingLevel(arming.thinkingLevel);
    // `restore` can replace the state while the switch is awaited: this arming's return is not
    // that state's to record.
    if (state.arming !== arming) return;
    save(step({ kind: "restored", now }));
  };

  /** What a handler does with a failure of its own: one warning, and the host's event is over. */
  const contained = (what: string, error: unknown): void => {
    deps.log.warn(`legion: the model fallback runner failed to ${what}`, {
      error: messageFor(error),
    });
  };

  return {
    restore: (restored, ctx) => {
      try {
        state = restored ?? { levels: {} };
        session = ctx.sessionManager.getSessionId?.();
        // A fallback applied in a turn of the session this pane has just left is no fallback of
        // this one.
        appliedThisTurn = undefined;
        // The host's own record of a fallback it applied outlives neither the process nor a move
        // to another session: every arming the state holds is this runner's to make from now on.
        hostReturns = undefined;
        const recorded = state.arming;
        if (recorded !== undefined) {
          // A relaunched worker's arming: its return is due when the record says, whatever the
          // relaunch's boot cost, and the timer is set for that moment, or now when it is past.
          // A record an older build wrote holds no deadline for the model the arming goes back
          // to; it gets one (`upgradeRecordedArming`), and the record is written again.
          const upgraded = upgradeRecordedArming(
            state,
            modelKey(ctx, recorded.restoreTo),
            deps.limits
          );
          if (upgraded !== state) {
            save(upgraded);
            return;
          }
          armReturn();
          return;
        }
        // No record of an arming, and the session is sitting on a fallback: one written before
        // this build ran, or a host walk `ownFallback` did not claim. Nothing else will ever arm
        // it, so it is armed here from the entry's own time (dispatch://INFRA-956 R1, answer 5)
        // and the session comes back when the wait from that moment is over.
        const change = newestModelChange(ctx);
        if (change === undefined) return;
        const { entry, walkedFrom, walkedFromLevel } = change;
        if (!isLiveFallback(entry)) return;
        // Where that walk started, which `restoreTarget` reads for a live one: the branch is the
        // whole record here, since a session with no arming of its own holds no other. A walk of
        // two steps or more is why this is not the change before the entry: that one names a
        // model the chain handed the session in the middle of the same walk, and the role's own
        // model is the one before every step of it.
        if (walkedFrom?.model === undefined) {
          deps.log.warn(
            "legion: this session runs on a fallback model and its branch does not say which model it came from",
            { model: entry.model }
          );
          return;
        }
        // The entries say nothing about why the host stepped down, so each step is recorded as a
        // refusal's; the cooldown is the same for every cause. Each step charges the model it
        // left, at the time its own entry was written: the first the walk's own model, each one
        // after it the model the step before handed the session. An entry whose own time this
        // build cannot read is taken as written now, so its model waits the whole cooldown from
        // this moment: coming back late costs one wait, coming back early hands the session to a
        // model that may fail again. The return waits, too, while a host that keeps each model's
        // cooldown itself still holds the walk's own model.
        const steps = walkSteps(ctx.sessionManager.getBranch?.() ?? []);
        const limits = ownLimits(ctx);
        let next = state;
        for (const [index, taken] of steps.entries()) {
          const left = index === 0 ? walkedFrom.model : steps[index - 1]?.model;
          next = stepFallbackCooldown(
            next,
            {
              kind: "fallback-applied",
              restoreTo: walkedFrom.model,
              restoreModel: modelKey(ctx, walkedFrom.model),
              failedModel: modelKey(ctx, left ?? walkedFrom.model),
              thinkingLevel: walkedFromLevel,
              fallbackLevel: change.currentLevel,
              entryId: taken.id,
              cause: "refusal",
              now: changedAt(taken) ?? deps.now(),
            },
            limits
          );
          claimed.add(taken.id);
        }
        const held = hostCooldownEnd(ctx, ctx.models?.resolve?.(walkedFrom.model), deps.now());
        save(
          held === undefined
            ? next
            : stepFallbackCooldown(next, { kind: "held", until: held }, deps.limits)
        );
      } catch (error) {
        contained("read the fallback this session is already on", error);
      }
    },
    armFromEvent: (event, ctx) => {
      try {
        // A Fireworks Fast degrade moves the session from the model's `-fast` id to its base id;
        // its return waits out the same cooldown as every other fallback's, and sets the `-fast`
        // id again (`restoreIfDue`).
        const own = ownFallback(event, ctx);
        if (own === undefined) return;
        appliedThisTurn = { entryId: own.entry.id, reasoned: event.reason !== undefined };
        // What the host walked for, in the provider's own words: it names the reason as
        // `Request failed: ` and the error text of the message that failed
        // (`session/turn-recovery.ts` at tag `v18.18.6-sami.20261130-161159`), so
        // `Request failed: Refusal (cyber): Declined` reads as Anthropic's `cyber` filter, and
        // OpenAI's `cyber_policy` refusal reads the same way, as do the host's two reasons for it:
        // its walk after the refused call (`Request failed: cyber_policy: …`) and its switch off a
        // held route before a call (`OpenAI refused this turn's content (cyber_policy)`). The
        // arming records which it was (`cause`); every arming waits out the same cooldown.
        //
        // Reading the event is what covers a fallback that came before the model sent any text:
        // the host walks the chain itself and then replays the turn, which succeeds, so the
        // settled turn's last assistant message is clean and `settled` below never sees what
        // failed. `appliedThisTurn` carries whether the event named its reason: after one that
        // did, a filter that ends the turn is a second refusal and `settled` steps the session
        // down for it, unless the host republishes the original refusal after dropping the retry.
        const refusal =
          event.reason === undefined ? undefined : classifyProviderError(event.reason);
        const cause = refusal?.kind === "content-filter" ? "refusal" : "other";
        const target = restoreTarget(ctx, own, event.from);
        const now = deps.now();
        if (!hostKeepsCooldowns(ctx)) {
          save(
            step({
              kind: "fallback-applied",
              cause,
              ...target,
              failedModel: modelKey(ctx, event.from),
              fallbackLevel: own.currentLevel,
              entryId: own.entry.id,
              now,
            })
          );
          return;
        }
        // A host that keeps each model's cooldown itself doubles nothing here and makes the
        // return itself, at its first prompt after its cooldown of the model it goes back to
        // ends: the arming records that end, which is what a relaunch reads, and this runner
        // makes no return of its own. A step that continues a walk this runner began is the one
        // exception: the host's own record of the walk then starts at the model this runner
        // stepped down to, so the return to the walk's own model stays this runner's to make, no
        // sooner than the deadline that step recorded, and a restore of the host's to the model
        // this runner stepped down to leaves it (`restoreIfDue`).
        const arming = state.arming;
        const continuesOwn =
          arming !== undefined &&
          own.previous?.id === arming.entryId &&
          arming.entryId !== hostReturns;
        hostReturns = continuesOwn ? undefined : own.entry.id;
        const hostEnd = hostCooldownEnd(ctx, ctx.models?.resolve?.(target.restoreTo), now);
        save(
          step({
            kind: "host-cooldown",
            cause,
            ...target,
            dueAt: Math.max(hostEnd ?? now, state.cooldowns?.[target.restoreModel] ?? now),
            fallbackLevel: own.currentLevel,
            entryId: own.entry.id,
            now,
          })
        );
      } catch (error) {
        contained("arm the cooldown of a fallback the host applied", error);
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
    maybeRestore: async (ctx) => {
      try {
        await restoreIfDue(ctx);
      } catch (error) {
        contained("put the session back on the model it fell back from", error);
      }
    },
  };
}
