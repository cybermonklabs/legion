import { SESSION_LIVE_WINDOW_MS } from "@legion/contracts";
import type { WatchdogEvent, WatchdogFailureReason } from "./registration-watchdog-log";

const MIN_INTERVAL_MS = 25;
const MAX_INTERVAL_MS = 2_147_483_647;

function resolvedInterval(raw: string | undefined): number | undefined {
  const parsed = Number(raw);
  return Number.isFinite(parsed) && parsed > 0
    ? Math.min(Math.max(parsed, MIN_INTERVAL_MS), MAX_INTERVAL_MS)
    : undefined;
}

export function registrationWatchdogWindowMs(raw: string | undefined): number {
  return resolvedInterval(raw) ?? SESSION_LIVE_WINDOW_MS;
}

export function heartbeatStopAfterMs(raw: string | undefined): number | undefined {
  return resolvedInterval(raw);
}

const MAX_BACKOFF_MS = 60_000;

export interface RegistrationWatchdogDeps {
  readonly now: () => number;
  readonly windowMs: number;
  /** When the listener last accepted a registration of the session running now. */
  readonly registeredAt: () => number | undefined;
  /** When the heartbeat running now was armed; undefined while none is. */
  readonly armedAt: () => number | undefined;
  /** When that heartbeat's own interval last ticked; undefined while it has not. */
  readonly tickedAt: () => number | undefined;
  /** Arms a heartbeat of the process's own in place of the one running now, and ticks it. */
  readonly takeOver: () => void;
  /** Ticks the heartbeat running now, as the watchdog's retry. */
  readonly retry: () => void;
  readonly transition: (event: WatchdogEvent) => void;
  /** A reading that threw: it took nothing over, and the next reading goes on. */
  readonly failed: (error: unknown) => void;
}

/**
 * When to take over a heartbeat that stopped, when to try again, and when to read next. It sets
 * no timer: its caller reads it again after the delay `check` answers.
 *
 * A heartbeat is taken over once a whole window has passed with neither an accepted registration
 * nor a tick of its own interval; one that was armed and never ticked counts from its arming. A
 * heartbeat that ticks is left alone however long the listener refuses: its own extra call after
 * a failed tick is the retry, and a second caller would make every session of a fleet ask again
 * at once through one outage. While a takeover's registration is not accepted, the watchdog tries
 * again at explicit due times, one reading interval after the takeover and then twice the delay
 * before, up to `MAX_BACKOFF_MS`; a tick of the heartbeat running now or an accepted registration
 * starts the delays again from the first. A try ticks the heartbeat the takeover armed, and only
 * one that has gone a whole window without a tick is replaced.
 */
export class RegistrationWatchdog {
  readonly #deps: RegistrationWatchdogDeps;
  readonly #readingMs: number;
  /** Open from the first takeover until a registration is accepted or the session stops. */
  #episode: { readonly startedAt: number; takeovers: number; failed: boolean } | undefined;
  #backoffMs = 0;
  #retryAt: number | undefined;
  #actedAt: number | undefined;
  #stopped: { readonly at: number; readonly armed: boolean } | undefined;
  #said = false;

  constructor(deps: RegistrationWatchdogDeps) {
    this.#deps = deps;
    this.#readingMs = Math.max(1, Math.min(Math.floor(deps.windowMs / 10), 30_000));
  }

  /** One reading, which may take over or try again; answers the delay until the next. */
  check(): number {
    if (this.#stopped !== undefined) return this.#readingMs;
    try {
      return this.#read();
    } catch (error) {
      this.#deps.failed(error);
      return this.#readingMs;
    }
  }

  #read(): number {
    const armed = this.#deps.armedAt();
    if (armed === undefined) return this.#readingMs;
    const at = this.#deps.now();
    const registered = this.#deps.registeredAt();
    const ticked = this.#deps.tickedAt();
    const episode = this.#episode;
    if (episode !== undefined && registered !== undefined && registered >= episode.startedAt) {
      this.#episode = undefined;
      this.#rest();
      this.#deps.transition({
        action: "recovered",
        restarts: episode.takeovers,
        episodeMs: registered - episode.startedAt,
      });
    }
    if (ticked !== undefined && this.#actedAt !== undefined && ticked >= this.#actedAt) {
      this.#rest();
    }
    const stale = at - Math.max(ticked ?? armed, registered ?? -Infinity) >= this.#deps.windowMs;
    if (this.#retryAt !== undefined) {
      if (at < this.#retryAt) return Math.min(this.#readingMs, this.#retryAt - at);
      this.#act(at, stale, ticked ?? armed, registered);
    } else if (stale) {
      this.#act(at, true, ticked ?? armed, registered);
    }
    return this.#retryAt === undefined
      ? this.#readingMs
      : Math.min(this.#readingMs, this.#retryAt - at);
  }

  #act(at: number, takeOver: boolean, sign: number, registered: number | undefined): void {
    this.#backoffMs =
      this.#backoffMs === 0 ? this.#readingMs : Math.min(this.#backoffMs * 2, MAX_BACKOFF_MS);
    this.#retryAt = at + this.#backoffMs;
    this.#actedAt = at;
    if (!takeOver) {
      this.#deps.retry();
      return;
    }
    if (this.#episode === undefined) {
      this.#episode = { startedAt: at, takeovers: 1, failed: false };
      this.#deps.transition({
        action: "restarted",
        sinceTickMs: at - sign,
        sinceRegistrationMs: registered === undefined ? undefined : at - registered,
        windowMs: this.#deps.windowMs,
      });
    } else {
      this.#episode.takeovers += 1;
    }
    this.#deps.takeOver();
  }

  #rest(): void {
    this.#backoffMs = 0;
    this.#retryAt = undefined;
  }

  /** A registration of the session failed: the first failure of an episode is said. */
  registrationFailed(reason: WatchdogFailureReason): void {
    const episode = this.#episode;
    if (this.#stopped !== undefined || episode === undefined || episode.failed) return;
    episode.failed = true;
    this.#deps.transition({ action: "registration-failed", restarts: episode.takeovers, reason });
  }

  /** The session's stop began: nothing is taken over or tried again from here on. */
  stop(): void {
    if (this.#stopped !== undefined) return;
    this.#stopped = { at: this.#deps.now(), armed: this.#deps.armedAt() !== undefined };
    this.#rest();
  }

  /**
   * The session's stop has run: says it once, where a heartbeat was armed. An episode still open
   * ran until the stop began.
   */
  stopped(): void {
    this.stop();
    const stopped = this.#stopped;
    if (this.#said || stopped === undefined || !stopped.armed) return;
    this.#said = true;
    const episode = this.#episode;
    this.#deps.transition(
      episode === undefined
        ? { action: "stopped", restarts: 0, episodeMs: 0 }
        : {
            action: "stopped",
            restarts: episode.takeovers,
            episodeMs: stopped.at - episode.startedAt,
          }
    );
  }
}
