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
 * The turn-end stale-ask check of an Oh My Pi session: when a main agent's turn settles normally
 * (its last reply's `stopReason` is `stop`, so no refusal, error, truncation, abort or tool call
 * ended it), its `session_stop` pass reads the asks the session authored that are still open in
 * Dispatch and, where one is at least the threshold old (24 hours, or `ENVOY_STALE_ASK_HOURS` in
 * hours, `0` turning the check off) and no reminder named it within that span, continues the turn
 * once with the reminder `@legion/envoy-client/stale-asks` writes: every open ask with its age,
 * and what to do with each due one. That module decides; this one reads the asks and the ledger,
 * hands the host the continuation and records which asks it named.
 *
 * The ledger is stamped only once the continuation runs. The pass leaves a pending commit; the
 * `agent_end` after it marks the commit taken where it says the host goes on (`willContinue`); and
 * the continuation run's `agent_start` writes it. On a route where the host must stop after a
 * normal reply (a trailing reply after a successful yield, blocked compaction, failed maintenance)
 * it runs every handler and drops every answer, so a stamp made in the pass would silence asks the
 * agent never saw, for a whole span. (A reply ending on a tool call never reaches the read.) Even
 * an end that goes on is no proof: where the hidden turn's prompt starts no run, the host drops
 * the continuation and publishes the same end again without `willContinue`, so a stamp made at the
 * first end would silence them too. An end that does not go on therefore drops the commit, taken
 * or not, and a run's start drops one no end took. Nor is a taken commit proof: the host can still
 * cancel the continuation before its run starts, and then publishes no further end, so the next
 * run's start would stamp a reminder the agent never saw. Esc, `/new`, a switch to another
 * session, a session reset and `/btw` cancel it by aborting the signal the host handed the pass,
 * so that abort drops the commit, while the commit is still that pass's. A move along the session
 * tree aborts nothing and keeps the session id: it raises the host's prompt generation, so the
 * continuation's setup gives up and the host clears the hidden end without publishing it again,
 * and its `session_tree` drops the commit instead. A `/fork` and a branch into a new session give
 * up the setup without the abort too, but they move to a new session id: only a run of the old id
 * writes the old id's commit, and the way back to that id is a session switch, which aborts first.
 * The stamp is a transcript entry (`STALE_ASKS_PROMPTED_ENTRY`) naming the session it was made
 * for, read from every branch of the session file, so a resume and a move along the session tree
 * keep it, while a `/fork`, which mints a new session id, inherits none of it.
 *
 * A pane can load two copies of this plugin (a checkout's and an installed one), and the host
 * hands each copy's handler the same event object in turn. The copies agree through one record
 * on `globalThis` (`STATE_KEY`, looked up at each use, since each copy bundles this module): the
 * first copy to see a stop claims it, so one stop makes one read and at most one continuation;
 * the pending commit is kept there, so whichever copy sees the continuation's start first writes
 * it once; and the cooldown of each session is kept there too, so a stamp whose `appendEntry`
 * failed still keeps both copies quiet in this process.
 *
 * Legion's sessions run it too, since Legion's agents leave an ask open as easily as any other
 * session. A session that answered the daemon's `ready_for_update` is about to be replaced, so
 * whatever a continued turn did would go with it, and the daemon would see no turn end: such a
 * session gets no continuation until its next run starts (`@legion/pi-shared/update-answered`).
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

/** The ledger a reminder the host was handed will leave, and whether an `agent_end` has said the
 *  host goes on with it (`taken`), which the continuation run's `agent_start` then writes. */
interface PendingCommit {
  readonly prompted: Prompted;
  readonly taken: boolean;
  /** Takes off the listener that drops this commit when its pass's signal aborts. The host hands
   *  every pass the same signal until it cancels one, so a commit written or dropped some other
   *  way must not leave its listener there. */
  readonly release: () => void;
}

/** What every loaded copy of this plugin shares in this process. A change to its shape changes
 *  `STATE_KEY`, so a copy of another release never reads it. */
interface SharedState {
  /** The `session_stop` events a copy has claimed. */
  readonly claimed: WeakSet<object>;
  /** The commit each session's last reminder waits on, by session id, until a run's start writes
   *  or drops it, or an end that does not go on, a move along the session tree or its pass's
   *  aborted signal drops it. */
  readonly pending: Map<string, PendingCommit>;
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

/** Removes the commit `sessionID` waits on, and its pass's listener with it. */
function settlePending(state: SharedState, sessionID: string): PendingCommit | undefined {
  const pending = state.pending.get(sessionID);
  if (pending === undefined) return undefined;
  state.pending.delete(sessionID);
  pending.release();
  return pending;
}

/** Whether the stop's last assistant message ended a normal turn. The host types the message as
 *  unknown, and a pass with no reply of its own carries none. */
function settledNormally(message: unknown): message is { readonly stopReason: "stop" } {
  return (
    typeof message === "object" &&
    message !== null &&
    "stopReason" in message &&
    message.stopReason === "stop"
  );
}

/** Registers the check's four handlers on `pi`: `session_stop`, `agent_end`, `session_tree` and
 *  `agent_start`. */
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
    // Only a turn that settled normally (`stopReason: "stop"`) is continued, as the run-end
    // self-check nudges only a run that settled normally and Claude Code runs no `Stop` hook on an
    // API error. A provider refusal (an OpenAI `cyber_policy` refusal, which pi-legion's ladder
    // continues on this same stop), an error, a truncation, an abort or a reply ending on a tool
    // call ends no normal turn; and where both answer one stop, the host joins the reminder onto
    // the ladder's rung in one hidden message, which the ladder's match of its own continuation
    // then misses, so its hold never ends. The asks stay due, and the next normal stop names them.
    if (!settledNormally(event.last_assistant_message)) return undefined;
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
    // A commit an earlier pass left that nothing settled is replaced, so its listener goes too.
    settlePending(state, sessionID);
    const prompted = evaluation.nextLedger.prompted;
    const { signal } = event;
    // Esc, `/new`, a switch to another session, a session reset and `/btw` cancel the
    // continuation before its run starts by aborting this pass's signal, and the host then
    // publishes no further end, so that abort drops the commit. A move along the session tree
    // cancels it without the abort, and `session_tree` below drops the commit then. The
    // continuation's run starting and a new prompt abort nothing. The abort drops only this pass's
    // commit, known by its `prompted`, since an end that goes on replaces the entry object but
    // keeps its `prompted`, and a later pass's commit is not this abort's to drop.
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
    // An end that waits on a background job comes before its turn's stop pass, so the commit the
    // pass may leave is not this end's to decide.
    if (event.awaitingAsyncWork === true || context.agent?.kind === "sub") return;
    const sessionID = context.sessionManager.getSessionId();
    const state = sharedState();
    const pending = state.pending.get(sessionID);
    if (pending === undefined) return;
    // An end that goes on only marks the commit taken: the host can still drop the continuation
    // after it, and then publishes the same end again without `willContinue`. An end that does not
    // go on, that republished one included, drops the commit, taken or not, so its asks stay due.
    if (event.willContinue === true) {
      state.pending.set(sessionID, { ...pending, taken: true });
    } else {
      settlePending(state, sessionID);
    }
  });

  // A move along the session tree raises the host's prompt generation, so a continuation whose
  // run has not started gives up in its setup and the host clears its hidden end without
  // publishing it again. The move aborts no signal and keeps the session id, so the next run's
  // start would write the commit that end took for a reminder the agent never saw: the move drops
  // the commit, taken or not, and its asks stay due. A move after the continuation's run started
  // finds nothing to drop, since that start settled the commit.
  pi.on("session_tree", async (_event, context) => {
    if (context.agent?.kind === "sub") return;
    settlePending(sharedState(), context.sessionManager.getSessionId());
  });

  // A run's start is where a commit an end took is written, since this run carries the
  // continuation: a cancellation of the continuation before its run starts has dropped the commit
  // first, through the pass's aborted signal or `session_tree`, except a `/fork` or a branch into a
  // new session, which leaves it under the old session id, where no run of the new id looks. A
  // run's start is also where a commit no end took, handed to the host and never settled, is
  // dropped unstamped, and where a session that answered `ready_for_update` is free to be
  // continued again.
  pi.on("agent_start", async (_event, context) => {
    if (context.agent?.kind === "sub") return;
    const sessionID = context.sessionManager.getSessionId();
    clearUpdateAnswered(sessionID);
    const state = sharedState();
    const pending = settlePending(state, sessionID);
    if (pending === undefined || !pending.taken) return;
    state.fallback.set(sessionID, pending.prompted);
    // A stopping session writes no entry (the write gate of `./stop-gates`).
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
