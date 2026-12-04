import type { OpenAsksResponse } from "@legion/contracts";
import { messageFor } from "@legion/envoy-client/errors";
import {
  evaluateStaleAsks,
  type StaleAskLedger,
  staleAskLedgerOf,
  staleAskThresholdSeconds,
} from "@legion/envoy-client/stale-asks";
import type { PiApi, SessionContext, SessionStopEventResult } from "@legion/pi-shared/pi-types";
import { clearUpdateAnswered, hasUpdateAnswered } from "@legion/pi-shared/update-answered";
import { customEntries } from "./custom-entries";

/**
 * The turn-end stale-ask check of an Oh My Pi session: when a main agent's turn settles, its
 * `session_stop` pass reads the asks the session authored that are still open in Dispatch and,
 * where one is at least the threshold old (24 hours, or `ENVOY_STALE_ASK_HOURS` in hours, `0`
 * turning the check off) and no reminder named it within that span, continues the turn once with
 * the reminder `@legion/envoy-client/stale-asks` writes: every open ask with its age, and what to
 * do with each due one. That module decides; this one reads the asks and the ledger, hands the
 * host the continuation and records which asks it named.
 *
 * The ledger is stamped only once the host has taken the continuation: the `agent_end` after the
 * pass says so with `willContinue`. On a route where the host must stop (a successful yield, a
 * reply ending on a tool call) it runs every handler and drops every answer, so a stamp made in
 * the pass would silence asks the agent never saw, for a whole span. The stamp is a transcript
 * entry (`STALE_ASKS_PROMPTED_ENTRY`) naming the session it was made for, read from every branch
 * of the session file, so a resume and a move along the session tree keep it, while a `/fork`,
 * which mints a new session id, inherits none of it.
 *
 * A pane can load two copies of this plugin (a checkout's and an installed one), and the host
 * hands each copy's handler the same event object in turn. The copies agree through one record
 * on `globalThis` (`STATE_KEY`, looked up at each use, since each copy bundles this module): the
 * first copy to see a stop claims it, so one stop makes one read and at most one continuation;
 * the commit waiting for `agent_end` is kept there, so whichever copy sees that end first makes
 * it once; and the cooldown of each session is kept there too, so a stamp whose `appendEntry`
 * failed still keeps both copies quiet in this process.
 *
 * Legion's sessions run it too: of the 19 open asks of the INFRA project that were older than a
 * day when this was written, 9 had been opened by Legion's agents, which leave an ask open as
 * easily as anyone. A session that answered the daemon's `ready_for_update` is about to be
 * replaced, so whatever a continued turn did would go with it, and the daemon would see no turn
 * end: such a session gets no continuation until its next run starts
 * (`@legion/pi-shared/update-answered`).
 */

/** The transcript entry that records a reminder the host took: `{ session_id, prompted }`, where
 *  `prompted` maps each ask id to the time (ISO-8601) a reminder last named it. */
export const STALE_ASKS_PROMPTED_ENTRY = "envoy-stale-asks-prompted";

/** The open asks a session authored, as Dispatch answered them, and the base each link of the
 *  reminder is built on (`linkBaseOf`), or undefined to print `dispatch://` references. */
export interface StaleAsksRead {
  readonly snapshot: OpenAsksResponse;
  readonly linkBase: string | undefined;
}

/** What the check needs from the extension that registers it. */
export interface StaleAsksStopDeps {
  /** Reads the open asks `sessionID` authored, as that session, ending with `signal`: null where
   *  the session has no Dispatch, and a rejection where the read failed. */
  readonly readOpenAsks: (sessionID: string, signal: AbortSignal) => Promise<StaleAsksRead | null>;
  /** Whether this extension instance's stop has begun. */
  readonly shuttingDown: () => boolean;
  /** Where `ENVOY_STALE_ASK_HOURS` is read, at each stop. */
  readonly env: Readonly<Record<string, string | undefined>>;
  /** The host's clock (epoch ms), read only where a snapshot's `as_of` is unreadable. */
  readonly now: () => number;
  readonly logger: { readonly warn: (message: string, fields?: Record<string, unknown>) => void };
}

/** One ask id to the time a reminder last named it. */
type Prompted = Readonly<Record<string, string>>;

/** What every loaded copy of this plugin shares in this process. A change to its shape changes
 *  `STATE_KEY`, so a copy of another release never reads it. */
interface SharedState {
  /** The `session_stop` events a copy has claimed. */
  readonly claimed: WeakSet<object>;
  /** The ledger a reminder the host was handed will leave, by session id, until its `agent_end`. */
  readonly pending: Map<string, Prompted>;
  /** The ledger of each session's last reminder the host took, by session id: what a session
   *  keeps in this process where its transcript entry could not be written. */
  readonly fallback: Map<string, Prompted>;
}

const STATE_KEY = Symbol.for("legion.pi-envoy.stale-asks-stop.v1");

interface GlobalStaleAsksStore {
  [key: symbol]: SharedState | undefined;
}

/** The shared record, made by the first copy that asks for it. */
function sharedState(): SharedState {
  const store = globalThis as typeof globalThis & GlobalStaleAsksStore;
  let state = store[STATE_KEY];
  if (state === undefined) {
    state = { claimed: new WeakSet(), pending: new Map(), fallback: new Map() };
    store[STATE_KEY] = state;
  }
  return state;
}

/** Registers the check's three handlers on `pi`: `session_stop`, `agent_end` and `agent_start`. */
export function registerStaleAsksStop(pi: PiApi, deps: StaleAsksStopDeps): void {
  // The sessions whose failed read this instance has logged since their last read that answered,
  // so a Dispatch that stays down is logged once per session, as the self-check's is.
  const warnedSessionIDs = new Set<string>();

  pi.on("session_stop", async (event, context): Promise<SessionStopEventResult | undefined> => {
    const state = sharedState();
    if (state.claimed.has(event)) return undefined;
    state.claimed.add(event);
    // A run with no UI is disposed when it ends, so nothing would read the continuation; the host
    // sends a `task` subagent no stop, which this repeats; a stop already begun, or a pass already
    // aborted, continues nothing; and a continuation is never continued again.
    if (
      !context.hasUI ||
      context.agent?.kind === "sub" ||
      deps.shuttingDown() ||
      event.signal.aborted ||
      event.stop_hook_active === true
    ) {
      return undefined;
    }
    const sessionID = context.sessionManager.getSessionId();
    if (sessionID === "" || hasUpdateAnswered(sessionID)) return undefined;
    const thresholdSeconds = staleAskThresholdSeconds(deps.env);
    if (thresholdSeconds === 0) return undefined;
    let read: StaleAsksRead | null;
    try {
      read = await deps.readOpenAsks(sessionID, event.signal);
    } catch (error) {
      // A read the pass's own abort ended is no failure of Dispatch.
      if (!event.signal.aborted && !warnedSessionIDs.has(sessionID)) {
        warnedSessionIDs.add(sessionID);
        deps.logger.warn(
          "envoy: the turn-end stale-ask check could not read the session's open asks; no reminder was sent",
          { sessionID, error: messageFor(error) }
        );
      }
      return undefined;
    }
    // The host can move to another session, stop or abort the pass while Dispatch answers: what
    // was read for this session reaches no other.
    if (
      read === null ||
      context.sessionManager.getSessionId() !== sessionID ||
      deps.shuttingDown() ||
      event.signal.aborted
    ) {
      return undefined;
    }
    warnedSessionIDs.delete(sessionID);
    // No ask old enough means no due ask can exist, and Oh My Pi ignores `nextLedger` without a
    // prompt, so return before walking the session transcript.
    if (!(read.snapshot.asks ?? []).some((ask) => ask.age_seconds >= thresholdSeconds)) {
      return undefined;
    }
    const evaluation = evaluateStaleAsks(
      read.snapshot,
      ledgerOf(context, sessionID, state.fallback.get(sessionID)),
      { thresholdSeconds, linkBase: read.linkBase, nowMs: deps.now(), host: "omp" }
    );
    if (evaluation.prompt === null) return undefined;
    state.pending.set(sessionID, evaluation.nextLedger.prompted);
    return { continue: true, additionalContext: evaluation.prompt };
  });

  pi.on("agent_end", async (event, context) => {
    // An end that waits on a background job comes before its turn's stop pass, so the commit the
    // pass may leave is not this end's to decide.
    if (event.awaitingAsyncWork === true || context.agent?.kind === "sub") return;
    const sessionID = context.sessionManager.getSessionId();
    const state = sharedState();
    const prompted = state.pending.get(sessionID);
    if (prompted === undefined) return;
    state.pending.delete(sessionID);
    // The host goes on only with a continuation it took; without one, the reminder was dropped and
    // its asks stay due.
    if (event.willContinue !== true) return;
    state.fallback.set(sessionID, prompted);
    // A stopping session writes no entry (the write gate of `./stop-gates`).
    if (deps.shuttingDown()) return;
    try {
      pi.appendEntry(STALE_ASKS_PROMPTED_ENTRY, { session_id: sessionID, prompted });
    } catch (error) {
      deps.logger.warn(
        "envoy: the turn-end stale-ask check could not record its reminder in the transcript; this process still keeps the cooldown",
        { sessionID, error: messageFor(error) }
      );
    }
  });

  // A run's start is where a reminder handed to the host and never settled by an `agent_end` is
  // dropped unstamped, and where a session that answered `ready_for_update` is free to be
  // continued again.
  pi.on("agent_start", async (_event, context) => {
    if (context.agent?.kind === "sub") return;
    const sessionID = context.sessionManager.getSessionId();
    clearUpdateAnswered(sessionID);
    sharedState().pending.delete(sessionID);
  });
}

/**
 * The ledger of `sessionID`: the newest stamp entry made for that session among every entry of
 * the session file (the active branch where the host lists no other), merged with what this
 * process keeps for it (`fallback`), the later time winning for each ask.
 */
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
