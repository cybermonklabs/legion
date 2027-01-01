import type { OpenAsksResponse } from "@legion/contracts";
import { messageFor } from "@legion/envoy-client/errors";
import {
  evaluateStaleAsks,
  type StaleAskLedger,
  staleAskLedgerOf,
  staleAskThresholdSeconds,
} from "@legion/envoy-client/stale-asks";
import { customEntries } from "@legion/pi-shared/custom-entry";
import type { PiApi, SessionContext, SessionStopEventResult } from "@legion/pi-shared/pi-types";
import { clearUpdateAnswered, hasUpdateAnswered } from "@legion/pi-shared/update-answered";

export const STALE_ASKS_PROMPTED_ENTRY = "envoy-stale-asks-prompted";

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

interface Reminder {
  readonly prompt: string;
  readonly prompted: Prompted;
}

type TurnReadOutcome = { readonly read: StaleAsksRead | null } | { readonly error: unknown };

interface TurnRead {
  readonly sessionID: string;
  readonly controller: AbortController;
  outcome: TurnReadOutcome | undefined;
}

interface SharedState {
  readonly claimed: WeakSet<object>;
  readonly pending: Map<string, PendingCommit>;
  readonly fallback: Map<string, Prompted>;
  turnReads?: WeakMap<object, TurnRead>;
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

function turnReadsOf(state: SharedState): WeakMap<object, TurnRead> {
  state.turnReads ??= new WeakMap();
  return state.turnReads;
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

  const warnUnread = (sessionID: string, error: unknown): void => {
    if (warnedSessionIDs.has(sessionID)) return;
    warnedSessionIDs.add(sessionID);
    deps.logger.warn(
      "envoy: the turn-end stale-ask check could not read the session's open asks; no reminder was sent",
      { sessionID, error: messageFor(error) }
    );
  };

  const startTurnRead = (event: unknown, context: SessionContext, sessionID: string): void => {
    const state = sharedState();
    if (typeof event === "object" && event !== null) {
      if (state.claimed.has(event)) return;
      state.claimed.add(event);
    }
    if (
      !context.hasUI ||
      deps.shuttingDown() ||
      sessionID === "" ||
      staleAskThresholdSeconds(deps.env) === 0
    ) {
      return;
    }
    const turnReads = turnReadsOf(state);
    const current = turnReads.get(context.sessionManager);
    if (current?.sessionID === sessionID && current.outcome === undefined) return;
    current?.controller.abort();
    const turnRead: TurnRead = { sessionID, controller: new AbortController(), outcome: undefined };
    turnReads.set(context.sessionManager, turnRead);
    void (async () => {
      try {
        turnRead.outcome = { read: await deps.readOpenAsks(sessionID, turnRead.controller.signal) };
      } catch (error) {
        turnRead.outcome = { error };
      }
    })();
  };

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
    const due = (read: StaleAsksRead | null): Reminder | undefined => {
      if (read === null) return undefined;
      warnedSessionIDs.delete(sessionID);
      if (!(read.snapshot.asks ?? []).some((ask) => ask.age_seconds >= thresholdSeconds)) {
        return undefined;
      }
      const { prompt, nextLedger } = evaluateStaleAsks(
        read.snapshot,
        ledgerOf(context, sessionID, state.fallback.get(sessionID)),
        { thresholdSeconds, linkBase: read.linkBase, nowMs: deps.now(), host: "omp" }
      );
      return prompt === null ? undefined : { prompt, prompted: nextLedger.prompted };
    };
    const turnRead = state.turnReads?.get(context.sessionManager);
    if (turnRead?.sessionID !== sessionID || turnRead.outcome === undefined) return undefined;
    if ("error" in turnRead.outcome) {
      warnUnread(sessionID, turnRead.outcome.error);
      return undefined;
    }
    if (due(turnRead.outcome.read) === undefined) return undefined;
    let read: StaleAsksRead | null;
    try {
      read = await deps.readOpenAsks(sessionID, event.signal);
    } catch (error) {
      if (!event.signal.aborted) warnUnread(sessionID, error);
      return undefined;
    }
    if (
      context.sessionManager.getSessionId() !== sessionID ||
      deps.shuttingDown() ||
      event.signal.aborted
    ) {
      return undefined;
    }
    const reminder = due(read);
    if (reminder === undefined) return undefined;
    settlePending(state, sessionID);
    const { prompted } = reminder;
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
    return { continue: true, additionalContext: reminder.prompt };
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

  const dropTurnRead = async (_event: unknown, context: SessionContext): Promise<void> => {
    if (context.agent?.kind === "sub") return;
    const turnReads = sharedState().turnReads;
    turnReads?.get(context.sessionManager)?.controller.abort();
    turnReads?.delete(context.sessionManager);
  };
  pi.on("session_switch", dropTurnRead);
  pi.on("session_branch", dropTurnRead);
  pi.on("session_shutdown", dropTurnRead);

  pi.on("agent_start", async (event, context) => {
    if (context.agent?.kind === "sub") return;
    const sessionID = context.sessionManager.getSessionId();
    clearUpdateAnswered(sessionID);
    startTurnRead(event, context, sessionID);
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

function ledgerOf(
  context: SessionContext,
  sessionID: string,
  fallback: Prompted | undefined
): StaleAskLedger {
  const manager = context.sessionManager;
  const entries =
    typeof manager.getEntries === "function" ? manager.getEntries() : (manager.getBranch?.() ?? []);
  let recorded: Prompted = {};
  for (const data of customEntries(entries, STALE_ASKS_PROMPTED_ENTRY)) {
    if (
      typeof data !== "object" ||
      data === null ||
      !("session_id" in data) ||
      data.session_id !== sessionID
    ) {
      continue;
    }
    const ledger = staleAskLedgerOf(data);
    if (ledger !== undefined) recorded = ledger.prompted;
  }
  const merged = new Map(Object.entries(recorded));
  for (const [id, stamp] of Object.entries(fallback ?? {})) {
    const kept = merged.get(id);
    const keptMs = kept === undefined ? Number.NaN : Date.parse(kept);
    if (!Number.isFinite(keptMs) || Date.parse(stamp) > keptMs) merged.set(id, stamp);
  }
  return { prompted: Object.fromEntries(merged) };
}
