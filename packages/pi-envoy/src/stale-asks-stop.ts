import type { OpenAsksResponse } from "@legion/contracts";
import { messageFor } from "@legion/envoy-client/errors";
import {
  evaluateStaleAsks,
  type StaleAskLedger,
  staleAskThresholdSeconds,
} from "@legion/envoy-client/stale-asks";
import type { PiApi, SessionStopEventResult } from "@legion/pi-shared/pi-types";
import { HISTORY_MOVED, readHistory } from "@legion/pi-shared/session-history";
import { readReducer } from "@legion/pi-shared/session-reducers";
import { clearUpdateAnswered, hasUpdateAnswered } from "@legion/pi-shared/update-answered";
import { STALE_ASK_LEDGERS, STALE_ASKS_PROMPTED_ENTRY } from "./stale-ask-ledgers";

export interface StaleAsksRead {
  readonly snapshot: OpenAsksResponse;
  readonly linkBase: string | undefined;
}

export interface StaleAsksStopDeps {
  readonly readOpenAsks: (sessionID: string, signal: AbortSignal) => Promise<StaleAsksRead | null>;
  readonly shuttingDown: () => boolean;
  readonly env: Readonly<Record<string, string | undefined>>;
  readonly now: () => number;
  readonly logger: { readonly warn: (message: string, fields?: Record<string, unknown>) => void };
}

type Prompted = Readonly<Record<string, string>>;

interface PendingCommit {
  readonly prompted: Prompted;
  readonly taken: boolean;
  readonly release: () => void;
}

interface SharedState {
  readonly claimed: WeakSet<object>;
  readonly pending: Map<string, PendingCommit>;
  readonly fallback: Map<string, Prompted>;
}

const STATE_KEY = Symbol.for("legion.pi-envoy.stale-asks-stop.v1");

interface GlobalStaleAsksStore {
  [key: symbol]: SharedState | undefined;
}

function sharedState(): SharedState {
  const store = globalThis as typeof globalThis & GlobalStaleAsksStore;
  let state = store[STATE_KEY];
  if (state === undefined) {
    state = { claimed: new WeakSet(), pending: new Map(), fallback: new Map() };
    store[STATE_KEY] = state;
  }
  return state;
}

function settlePending(state: SharedState, sessionID: string): PendingCommit | undefined {
  const pending = state.pending.get(sessionID);
  if (pending === undefined) return undefined;
  state.pending.delete(sessionID);
  pending.release();
  return pending;
}

function settledNormally(message: unknown): message is { readonly stopReason: "stop" } {
  return (
    typeof message === "object" &&
    message !== null &&
    "stopReason" in message &&
    message.stopReason === "stop"
  );
}

export function registerStaleAsksStop(pi: PiApi, deps: StaleAsksStopDeps): void {
  const warnedSessionIDs = new Set<string>();

  pi.on("session_stop", async (event, context): Promise<SessionStopEventResult | undefined> => {
    const state = sharedState();
    if (state.claimed.has(event)) return undefined;
    state.claimed.add(event);
    if (
      !context.hasUI ||
      context.agent?.kind === "sub" ||
      deps.shuttingDown() ||
      event.signal.aborted ||
      event.stop_hook_active === true
    ) {
      return undefined;
    }
    if (!settledNormally(event.last_assistant_message)) return undefined;
    const sessionID = context.sessionManager.getSessionId();
    if (sessionID === "" || hasUpdateAnswered(sessionID)) return undefined;
    const thresholdSeconds = staleAskThresholdSeconds(deps.env);
    if (thresholdSeconds === 0) return undefined;
    let read: StaleAsksRead | null;
    try {
      read = await deps.readOpenAsks(sessionID, event.signal);
    } catch (error) {
      if (!event.signal.aborted && !warnedSessionIDs.has(sessionID)) {
        warnedSessionIDs.add(sessionID);
        deps.logger.warn(
          "envoy: the turn-end stale-ask check could not read the session's open asks; no reminder was sent",
          { sessionID, error: messageFor(error) }
        );
      }
      return undefined;
    }
    if (
      read === null ||
      context.sessionManager.getSessionId() !== sessionID ||
      deps.shuttingDown() ||
      event.signal.aborted
    ) {
      return undefined;
    }
    warnedSessionIDs.delete(sessionID);
    if (!(read.snapshot.asks ?? []).some((ask) => ask.age_seconds >= thresholdSeconds)) {
      return undefined;
    }
    const manager = context.sessionManager;
    const reading = readHistory(
      manager,
      () =>
        manager.getSessionId() === sessionID
          ? readReducer(manager, STALE_ASK_LEDGERS, sessionID)
          : undefined,
      "pi-envoy stale-ask check"
    );
    const recorded = reading instanceof Promise ? await reading : reading;
    if (
      recorded === HISTORY_MOVED ||
      manager.getSessionId() !== sessionID ||
      deps.shuttingDown() ||
      event.signal.aborted
    ) {
      return undefined;
    }
    const evaluation = evaluateStaleAsks(
      read.snapshot,
      ledgerOf(recorded, state.fallback.get(sessionID)),
      { thresholdSeconds, linkBase: read.linkBase, nowMs: deps.now(), host: "omp" }
    );
    if (evaluation.prompt === null) return undefined;
    settlePending(state, sessionID);
    const prompted = evaluation.nextLedger.prompted;
    const { signal } = event;
    const drop = (): void => {
      if (state.pending.get(sessionID)?.prompted === prompted) state.pending.delete(sessionID);
    };
    state.pending.set(sessionID, {
      prompted,
      taken: false,
      release: () => signal.removeEventListener("abort", drop),
    });
    signal.addEventListener("abort", drop, { once: true });
    return { continue: true, additionalContext: evaluation.prompt };
  });

  pi.on("agent_end", async (event, context) => {
    if (event.awaitingAsyncWork === true || context.agent?.kind === "sub") return;
    const sessionID = context.sessionManager.getSessionId();
    const state = sharedState();
    const pending = state.pending.get(sessionID);
    if (pending === undefined) return;
    if (event.willContinue === true) {
      state.pending.set(sessionID, { ...pending, taken: true });
    } else {
      settlePending(state, sessionID);
    }
  });

  pi.on("session_tree", async (_event, context) => {
    if (context.agent?.kind === "sub") return;
    settlePending(sharedState(), context.sessionManager.getSessionId());
  });

  pi.on("agent_start", async (_event, context) => {
    if (context.agent?.kind === "sub") return;
    const sessionID = context.sessionManager.getSessionId();
    clearUpdateAnswered(sessionID);
    const state = sharedState();
    const pending = settlePending(state, sessionID);
    if (pending === undefined || !pending.taken) return;
    state.fallback.set(sessionID, pending.prompted);
    if (deps.shuttingDown()) return;
    try {
      pi.appendEntry(STALE_ASKS_PROMPTED_ENTRY, {
        session_id: sessionID,
        prompted: pending.prompted,
      });
    } catch (error) {
      deps.logger.warn(
        "envoy: the turn-end stale-ask check could not record its reminder in the transcript; this process still keeps the cooldown",
        { sessionID, error: messageFor(error) }
      );
    }
  });
}

function ledgerOf(recorded: Prompted | undefined, fallback: Prompted | undefined): StaleAskLedger {
  const merged = new Map(Object.entries(recorded ?? {}));
  for (const [id, stamp] of Object.entries(fallback ?? {})) {
    const kept = merged.get(id);
    const keptMs = kept === undefined ? Number.NaN : Date.parse(kept);
    if (!Number.isFinite(keptMs) || Date.parse(stamp) > keptMs) merged.set(id, stamp);
  }
  return { prompted: Object.fromEntries(merged) };
}
