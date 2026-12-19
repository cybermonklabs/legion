import { NoRelaySubjectError } from "@legion/envoy-client/relay-registration";
import { EnvoyApiError } from "@legion/envoy-client/transport";
import { taskWasAbandoned } from "./task-queue";

/** Why a registration the watchdog drove failed, as one value of a closed set. */
export type WatchdogFailureReason =
  | "abandoned"
  | "inbound"
  | `status-${number}`
  | "unreachable"
  | "other";

/** One transition of the watchdog, with the fields its action carries. */
export type WatchdogEvent =
  | {
      readonly action: "restarted";
      readonly sinceTickMs: number;
      /** Undefined where no registration of the session was ever accepted. */
      readonly sinceRegistrationMs: number | undefined;
      readonly windowMs: number;
    }
  | {
      readonly action: "registration-failed";
      readonly restarts: number;
      readonly reason: WatchdogFailureReason;
    }
  | { readonly action: "recovered"; readonly restarts: number; readonly episodeMs: number }
  | { readonly action: "stopped"; readonly restarts: number; readonly episodeMs: number };

/** A transition with the process it was written by. */
export type WatchdogTransition = WatchdogEvent & {
  readonly session: string;
  readonly pid: number;
  /** `LEGION_GENERATION` as the launch set it, whatever it holds. */
  readonly generation: string | undefined;
};

/**
 * The one line a transition is written as. Each field is named here, so nothing else a caller's
 * object carries reaches the line, and a generation that is not decimal digits is written as `-`.
 */
export function formatWatchdogTransition(transition: WatchdogTransition): string {
  const generation =
    transition.generation !== undefined && /^[0-9]+$/.test(transition.generation)
      ? transition.generation
      : "-";
  const head = `envoy-watchdog: ${transition.action} session=${transition.session} pid=${transition.pid} generation=${generation}`;
  switch (transition.action) {
    case "restarted":
      return `${head} since_tick_ms=${transition.sinceTickMs} since_registration_ms=${transition.sinceRegistrationMs ?? "none"} window_ms=${transition.windowMs}`;
    case "registration-failed":
      return `${head} restarts=${transition.restarts} reason=${transition.reason}`;
    case "recovered":
    case "stopped":
      return `${head} restarts=${transition.restarts} episode_ms=${transition.episodeMs}`;
  }
}

/** The reason of a registration that failed, read from what its pass rejected with. */
export function watchdogFailureReason(error: unknown): WatchdogFailureReason {
  if (taskWasAbandoned(error)) return "abandoned";
  if (error instanceof NoRelaySubjectError) return "inbound";
  if (error instanceof EnvoyApiError) return `status-${error.details.status}`;
  // The client's own error for a call nothing answered names the runtime's error by its class
  // alone, and carries it as no cause (`noAnswer` in `@legion/envoy-client/transport`).
  if (error instanceof Error && error.message.includes(" got no answer: ")) return "unreachable";
  return "other";
}
