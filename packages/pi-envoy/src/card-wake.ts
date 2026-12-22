import { randomUUID } from "node:crypto";
import { jsonLineRecord } from "@legion/envoy-client/json-line-record";
import { ENVOY_MESSAGE } from "@legion/pi-shared/envoy-notice";
import { type EnvoyPluginInterface, LOCAL_ENVOY_NOTICE } from "@legion/pi-shared/interface";
import type {
  HistoryFence,
  PiApi,
  SessionContext,
  SessionReducer,
} from "@legion/pi-shared/pi-types";
import type { HistoryManager } from "@legion/pi-shared/session-history";
import type { ReducerManager } from "@legion/pi-shared/session-reducers";
import { shorterInterval } from "@legion/pi-shared/shorter-interval";
import {
  DROPPED_SLICES_FORMAT,
  type DroppedSlice,
  isDroppedSlices,
  mayHaveDroppedIn,
  sliceHorizon,
  withDroppedSlices,
} from "./dropped-slices";
import { findRow, pushRow, rowAt } from "./keyed-rows";
import { entryTime } from "./session-records";

/**
 * How an Envoy card is delivered, and the wake for a card the host folds into the context with no
 * turn.
 *
 * Every card goes as an aside with `triggerTurn`, busy host or idle, outside the startup phase
 * (below). The host takes every queued aside at its next step boundary (`IrcBridge.drainPending`),
 * and an idle host starts a turn for a `triggerTurn` aside, in plan mode too, whatever interrupt
 * came before or after the send (`agent-session.ts` `#dispatchCustomMessage`'s `turnRequested`);
 * one that turned busy in the meantime queues it behind that run as an aside. A steer
 * would join the host's one steering queue, the one a person's typed message waits in, which the
 * agent loop releases one message per step boundary: cards that arrive faster than the session
 * takes steps then wait without end, and every card ahead of a person's message holds it back a
 * step. A steer handed to a host seen idle is no exception: the host reads `isIdle` here, at the
 * hand-off, and checks `isStreaming` only after its own awaits, so of several cards handed
 * together to an idle host the first starts the run and the rest join the steering queue.
 *
 * The host starts the turn that an aside left over when a run settles (one taken after the run's
 * last step, during its post-run maintenance or auto-compaction) asks for with `triggerTurn`,
 * whatever interrupt came before or after the send (`agent-session.ts` `#resumeStrandedIrcAsides`
 * and `#strandedRecordWakes`). An interrupt or a failure that ends that turn's setup still folds
 * the aside into the context with no turn (`#runIrcWake`), as it does for an idle aside's own turn
 * (`#dispatchCustomMessage`), emitting the record's `message_end` and persisting it, and a card
 * folded that way would sit unread.
 * So a card's `message_end` arms one check on the host's managed timer, and the check sends one
 * wake when the host is idle, no run started since the card's, and no assistant message follows
 * the card in the branch. The branch's order decides rather than the
 * events', because the host dispatches the extension `agent_end` without awaiting it
 * (`agent-session.ts` 8985-8987). A fold's `message_end` can reach this module before or after it.
 * A card a run read has the model's reply after it, and one not yet in the
 * branch has nothing after it, since the host persists every `message_end` in one first-in,
 * first-out chain (`#queueMessageEndPersistence`).
 *
 * The wake goes as `nextTurn` with `triggerTurn`: on an idle host that starts a turn with no latch
 * or plan-mode check, and on a host that turned busy since the check it waits in the hidden
 * next-turn queue, never in the steering queue ahead of a person's Send. It carries
 * `LOCAL_ENVOY_NOTICE`, so it is no card itself and Legion's phase-stall check does not count it
 * as a second inbound event.
 *
 * An interrupt holds no card back: a card the host folds after one gets its wake as any other
 * does, and a person who wants the session to stay stopped interrupts again.
 *
 * A card sent while the host is busy but this module tracks no run (a prompt's setup, from the
 * prompt's start, `agent-session.ts` `#promptWithMessage` 14231 at the pinned tag, to its run's
 * `agent_start`, or the settle after a run) is not a candidate for a fold wake. If the prompt or a
 * continuation starts a run, its loop can read the queued aside at a work or stop boundary after a
 * model response (`agent-loop.ts` 2762-2768, 2791-2798); if none does, the host starts the turn
 * the aside's `triggerTurn` asks for once it settles (`#resumeStrandedIrcAsides`), whatever user
 * interrupt came after its send (`#strandedRecordWakes`).
 * The host can also drop a run with no
 * `agent_end` for extensions: a switch to a new or resumed session (`agent-session.ts` `newSession`,
 * 18243-18245; `switchSession`, 20377-20378) and a manual or extension compaction
 * (`session-maintenance.ts` 1659-1660) disconnect from the agent before they abort it. So a run also
 * ends for this module once the host is seen idle: by a card or a check, or at a
 * `session_switch`, `session_compact` or typed input that finds the host idle.
 * The `input` event comes before the prompt in these three cases: an RPC prompt, a terminal Enter
 * and `sendUserInput` (`rpc-mode.ts` 2112-2113, `input-controller.ts` 1089,
 * `send-user-input-handler.ts` 139, at the pinned tag). The abort before a switch or a manual
 * compaction waits for the agent and resets the host's in-flight count (`agent-session.ts`
 * 18145-18171), so the host can be idle at its event. Automatic compaction can run between a
 * run's steps (`session-maintenance.ts` 3281-3295, called from `agent-session.ts` 3959), in a
 * prompt's setup (14231, 14506-14508), or in post-run maintenance (6514-6521, 7955-7960,
 * 14612-14617). At these boundaries, compaction is part of the existing prompt.
 *
 * On the normal end path the host completes post-run maintenance and runs the `session_stop`
 * pass before it publishes the extension `agent_end` (`agent-session.ts` 7562-7597, 7953-8006,
 * 9029-9030, 8963-8987). A card handed over while this module still tracks the run as active can
 * get a fold wake. The first end for an async wait comes before its deferred stop pass
 * (9014-9030, 9093-9118). If a taken stop continuation starts no run, the host can publish a
 * terminal end from a post-prompt task without a second pass (9072-9089). Each `agent_end` ends
 * the run this module tracks (`#runActive`) and arms another check if startup cards remain. A
 * check that finds the host busy with a run keeps only startup cards for a later check; one that
 * finds it busy with no run keeps every card and looks again `BUSY_CHECK_POLL_MS` later.
 *
 * The startup phase. Oh My Pi starts the sends an extension makes from `session_start` and
 * startup discovery only once that discovery is done (`runtime-init.ts` `initializeExtensions`
 * runs both inside `runner.sends.withHeld`, 559-567 at the pinned tag), then, unless its caller
 * passes `drainSends: false`, awaits every send it tracks, those started while it waits included
 * (`runner.sends.drain()`, 572 at the pinned tag; `send-queue.ts` `drain`), before it returns. An
 * idle card sent with `triggerTurn` is a send that lasts as long as the run it starts. On 18.12.2,
 * the pin this phase was written against (#2278), RPC mode drained and read no input until
 * `initializeExtensions` had returned, so a card that reached pi-envoy in that window, as it opens
 * its agent subject in `session_start`, ran a whole turn inside the drain, and the host answered
 * no RPC command (`get_state`, `prompt`) until it ended. 18.16.0 passed `drainSends: false`, and
 * held every RPC frame but an extension dialog's answer and `set_ask_dialog` until its startup
 * was over. The pinned build (18.18.6-sami.20261221-233719, `rpc-mode.ts` `runRpcMode`) passes
 * `drainSends: false` too and reads input while its startup runs: it answers `get_state` and every
 * other command that starts no turn at once, and holds one that starts a turn or changes the
 * session (`waitsForStartup`, `STARTUP_HELD_TYPES`: `prompt`, `steer`, `follow_up`,
 * `abort_and_prompt`, the session changes, `compact`, `handoff`, the live types, and every `goal`
 * op but `get`) until `initializeExtensions` has returned, after `session_start` and startup
 * discovery, and its goal controller has reconciled (`startupSettled`). The host gives extensions
 * no event once the drain is over. Without the start-turn mark (below) the phase needs `ctx.mode`
 * "rpc", the mode that on 18.12.2 read nothing until the drain returned. ACP initialises
 * extensions with "rpc" too (`acp-agent.ts` 3488 at the pinned tag), so the phase holds there as
 * well. ACP's bridge can defer an agent-initiated turn to hidden next-turn context
 * (`agent-session.ts` 16233-16238 for a `nextTurn` wake, 16295-16298 for an idle aside).
 * Print and JSON mode prompt right after their own awaits that follow it (`print-mode.ts`, MCP
 * readiness and tool refresh, 451-457; `session.prompt`, 518-531), and that prompt can throw
 * `AgentBusyError` (`agent-session.ts` 13016-13024, 13129-13135) if a wake claims the turn first.
 * A terminal subscribes to the agent before its startup hooks run, and runs
 * its whole init, the hooks, its mode, its plan-mode default and the draft included, inside
 * `sends.withHeld` (`interactive-mode.ts` 2502, 2894-2897 and 2956 at the pinned tag): every
 * extension send of its startup, an idle card's own `triggerTurn` included, starts only once init
 * has subscribed and settled the mode, and the terminal tracks and drains no send
 * (`extension-ui-controller.ts` 1766 at the pinned tag), so that turn holds none of its startup
 * back. In those modes, and on a context with no `mode`, an idle card is therefore an aside with
 * `triggerTurn` from the start unless the start-turn mark holds.
 *
 * So with mode "rpc", or in any mode while the start-turn mark holds, a card that finds the host
 * idle while the phase holds goes as a `followUp` with no `triggerTurn`. If the host is still idle
 * after the send's image normalization, it appends the card, persists it and emits `message_end`
 * without starting a turn (`agent-session.ts` 16185-16186, 16359-16384 at the pinned tag). A held
 * send does not start until the hold settles (`send-queue.ts` 40-67 at the pinned tag), so its
 * `message_end` follows the hold. That event arms a check on the host's timer, a macrotask
 * (`managed-timers.ts` 35-47 at the pinned tag). Once the tracked sends settle, the drain and the
 * rest of `initializeExtensions` return in microtasks (`send-queue.ts` 69-83, `runtime-init.ts`
 * 572 at the pinned tag). A send that reaches turn setup makes the host busy before the setup's
 * first await (`agent-session.ts` 15757-15803 at the pinned tag). So an idle check normally finds
 * the drain already over, if the caller enabled it, and the wake starts outside the drain. An
 * idle host can still have another extension's startup send pending before turn setup, while it
 * loads pictures or waits for deferred extensions (`agent-session.ts` 16185-16186, 6004-6008 at
 * the pinned tag). RPC skips the drain, so the check does not wait for its goal reconciliation.
 * The first check that finds no unseen startup card still within its wait, an idle host and no
 * hold from the start-turn mark ends the phase.
 *
 * A startup card is unseen from its send to its `message_end`. While one is younger than
 * `STARTUP_CARD_CAP_MS`, the check waits for it. An older unseen card no longer holds the
 * check back, whether its send failed or the event has not arrived. A seen startup card is in the
 * context: a running turn reads it, so a busy check keeps it and the run's `agent_end` checks
 * again, and an idle check wakes for it whatever the run.
 *
 * The start turn. A session whose first turn is a start sent after Oh My Pi's startup, the Legion
 * controller's start message, is named in the plugin interface's start-turn mark
 * (`EnvoyPluginInterface.startupTurn`, which `@sjawhar/pi-legion` sets and clears): `session`,
 * and `sentAt` once the start was sent, undefined while it is due and unsent. The operator's
 * controller is marked unsent at its `session_start`, and `/legion-controller-start`, which Oh My
 * Pi runs after its startup, sends the start and marks it sent; the daemon's controller in RPC
 * mode is marked sent right before it reports ready, which is when the daemon writes the start
 * prompt, read only once the drain has returned. That start must be the session's first turn,
 * however slowly the pod starts, and every startup card still gets a turn after it. Without the
 * mark, a terminal's idle card starts a turn that runs ahead of the start command, and an RPC
 * card's wake fires once the host is idle after the drain, which can be before the daemon's prompt
 * arrives. So while the mark names this session (the instance's own and the host's live one),
 * with its start unsent however long ago, or sent less than `STARTUP_TURN_CAP_MS` ago, the phase
 * holds whatever `ctx.mode` is: an idle card in any mode goes as a startup card. No clock ends an
 * unsent mark's hold: only the mark going does, and the Legion entry clears it on a fact. The
 * session's first `agent_start` clears it (the start turn's, or an operator's turn typed before
 * the start command ran), and so does the session's shutdown. So does each fact that says the
 * start is not coming: the start claim refused before the send (`/legion-controller-start`'s or
 * `/legion-claim-controller`'s), the start's send failing, and the session changing before the
 * send. A sent mark goes on those facts too, and holds nothing once `STARTUP_TURN_CAP_MS` has
 * passed since its send (that cap's own doc says why it stays). Every daemon-launched controller
 * marks its start due at `session_start`, before claiming the role, then marks it sent before
 * ready. If the claim fails, the daemon relaunches it. An operator's controller whose claim never
 * answers, or whose start command never runs, holds its
 * startup cards until the operator's own first turn: the person at that terminal is the one who
 * can act on either. An idle check while the mark holds keeps the phase and the seen startup
 * cards, sends no wake and reads the mark again `STARTUP_TURN_POLL_MS` later, or at a sent mark's
 * cap if that comes sooner. A busy check is as before. The run whose
 * `agent_start` cleared the mark checks again at its `agent_end`: that check ends the phase and
 * sends one wake. A startup card seen while the mark held, at its `message_end` or at a check, is
 * owed that wake unless a turn after the start turn read it, since the start turn's replies after
 * it ran the start procedure rather than reading it (`unreadCards`); every other card is counted
 * as before. A mark
 * naming another session (a `task` subagent's, or a session switched away from) changes nothing,
 * and nor does a mark whose start was sent `STARTUP_TURN_CAP_MS` ago or more.
 */

/** How long a card sent in the startup phase may go without its `message_end` before the wake's
 *  check stops waiting for it: one older than this is a send the host failed. */
export const STARTUP_CARD_CAP_MS = 30_000;

/** How long a sent start-turn mark holds the startup wake back, from its start's send
 *  (`startupTurn.sentAt`): a mark sent this long ago or more holds nothing, a start the host or
 *  the daemon failed. Only a sent mark has a cap; an unsent one holds until a fact clears it.
 *
 *  The cap stays for the daemon's own controller. Its Legion entry marks the start sent right
 *  before it reports ready (`packages/pi-legion/src/controller-session.ts`, before `client.ready`),
 *  and the daemon hands the controller its start at that ready, but a delivery that fails there
 *  is only logged (`packages/daemon/internal/daemon/controller.go`, `ready`): nothing retries it,
 *  and nothing tells this process. With no cap, that mark would hold the controller's startup
 *  cards, its wakes, until some other run started. The mark does not say which path set it, so the
 *  operator's sent mark, whose failed send the Legion entry clears itself, is capped too. Piece C
 *  of INFRA-3149 removes this cap, in the same commit as the daemon's retry of a failed start
 *  delivery and its relaunch of the controller claim after those retries. Every deployment runs on
 *  this cap; a test whose daemon stand-in never delivers the start may set a shorter one
 *  (`startupTurnCap`, `CardWakeDeps.startupTurnCapMs`). */
export const STARTUP_TURN_CAP_MS = 30_000;

/** How long after an idle check the start-turn mark held the check reads the mark again, or
 *  sooner, at a sent mark's cap (`CardWakeDeps.startupTurnCapMs`, `STARTUP_TURN_CAP_MS` unless a
 *  test sets another). This is a re-read, never a cap of its own: an unsent mark's hold ends only
 *  once the mark is gone, and a sent one's then or at its cap. It polls because no event tells
 *  this module that the Legion entry cleared the mark on a fact with no run of this session behind
 *  it (a start claim refused before the send, a failed send, a session change before the send).
 *  The facts that start a run need no poll, since that run's `agent_end` checks again. An event
 *  for the clearing would be a hook on the plugin interface, which every reader of it would have
 *  to take at a new interface version. */
export const STARTUP_TURN_POLL_MS = 1_000;

/** How long after a check that found the host busy with no run the check looks again. The host is
 *  setting a prompt up or settling after a run, and no event tells this module when that ends
 *  with no run, as a prompt's setup the person interrupted does. */
const BUSY_CHECK_POLL_MS = 1_000;

/** What every card carries in its `details`, which the host keeps on the record and its persisted
 *  entry: an id no other card in the process shares, and what the card's `message_end` arms, decided
 *  when it is sent: `startup` for a card sent in the startup phase, `fold` for one the wake covers
 *  if the host folds it, and nothing for one it never covers. The session's own notices carry
 *  `LOCAL_ENVOY_NOTICE` instead. This is what a record written before the hand-over state below
 *  was added carries too, so it is all the entry parser reads. A type rather than an interface, so
 *  it is the host's `Record<string, unknown>` `details`. */
type EnvoyCardEntryMarker = {
  readonly envoyCard: string;
  readonly wake?: "startup" | "fold";
};

/** The host state at the hand-over, which the card's `details` carry onto the record and the entry
 *  the host persists, so a later reading of the stored transcripts can say which state held a
 *  waiting card:
 *  - `startup`: the host was idle in the startup phase, so the card goes as a follow-up that
 *    starts no turn and waits for the wake;
 *  - `run-active`: a run was going as this module sees it, so the run reads the card;
 *  - `prompt-setup`: the host was busy with no run, setting a prompt up or settling after one, so
 *    the card is never woken;
 *  - `idle`: the host was idle with the startup phase over, so the card starts its own turn;
 *  - `inert`: an inert card (a replayed BTW, or a failure notice naming one), which the extension
 *    hands a settled host as a steer rather than through this module;
 *  - `unknown`: the host's context reports no idle state, so no state of it can be read. */
export type CardHandOver = "startup" | "run-active" | "prompt-setup" | "idle" | "inert" | "unknown";

/** What a card this module hands over carries in its `details`: the marker above, and the host
 *  state at the hand-over, which every card handed over since that state was added has. */
export type EnvoyCardMarker = EnvoyCardEntryMarker & { readonly handOver: CardHandOver };

/** The card marker a host message's or a branch entry's `details` carries; undefined for none. A
 *  record written before the hand-over state was added carries no `handOver`, so this reads none:
 *  `unreadCards` and `messageEnd`, its only readers, need no more than the fields every record
 *  has. */
function envoyCardMarker(details: unknown): EnvoyCardEntryMarker | undefined {
  if (typeof details !== "object" || details === null || !("envoyCard" in details)) {
    return undefined;
  }
  const { envoyCard } = details;
  if (typeof envoyCard !== "string") return undefined;
  const wake = "wake" in details ? details.wake : undefined;
  return wake === "startup" || wake === "fold" ? { envoyCard, wake } : { envoyCard };
}

/** What of the host's context the wake reads: the session pi-envoy delivers into. */
export interface CardWakeContext {
  readonly isIdle?: SessionContext["isIdle"];
  readonly mode?: SessionContext["mode"];
  readonly setTimeout: SessionContext["setTimeout"];
  readonly sessionManager: ReducerManager & HistoryManager;
}

/** How one card goes to the host: `pi.sendMessage`'s options, and the marker for its `details`. */
export interface CardDelivery {
  readonly deliverAs: "aside" | "followUp";
  readonly triggerTurn: boolean;
  readonly details: EnvoyCardMarker;
}

export interface CardWakeDeps {
  /** The host's `pi.sendMessage`, which the wake goes through. */
  readonly sendMessage: PiApi["sendMessage"];
  readonly now: () => number;
  /** The start-turn mark (`EnvoyPluginInterface.startupTurn`) as it stands now; undefined where
   *  there is none, or no interface at this build's version was published. */
  readonly startupTurn: () => EnvoyPluginInterface["startupTurn"];
  /** Whether `session` is the session the cards go into: this instance's own, and the host's
   *  live one. */
  readonly isOwnSession: (session: string) => boolean;
  /** How long a sent start-turn mark holds the startup wake back, from its start's send
   *  (`startupTurnCap`); undefined, as every deployment runs, leaves `STARTUP_TURN_CAP_MS`. An
   *  unsent mark has no cap and never reads it. */
  readonly startupTurnCapMs?: number | undefined;
  /** The tests' record of the startup phase's hold and wake (`cardWakeRecord`); unset in
   *  production. */
  readonly record?: ((step: CardWakeStep) => void) | undefined;
  /** How many of `cards` the session's branch holds unread (`unreadCards`'s answer), or a promise
   *  settled once the session's older entries that answer needs are loaded. */
  readonly unreadCards: (
    context: CardWakeContext,
    cards: ReadonlySet<string>,
    owed: ReadonlySet<string>
  ) => number | Promise<number>;
}

/** One step of the startup phase, for `CardWakeDeps.record`, in this process's `Date.now()`: a
 *  check the start-turn mark held, with the delay it reads the mark again after (a poll, or a
 *  sent mark's time to its cap if that is sooner) and the moment the hold's decision read (`at`);
 *  a check an unseen startup card held back, with the delay to that card's cap, the moment the
 *  decision read and the card's send (`sentAt`); and the wake a check sent, with how many cards it
 *  named. Every number is the one the decision itself used. */
export type CardWakeStep =
  | { readonly heldFor: number; readonly at: number }
  | { readonly unseenFor: number; readonly at: number; readonly sentAt: number }
  | { readonly woke: number };

/** Tests only: the file `cardWakeRecord` appends each `CardWakeStep` to, one JSON line each, so a
 *  test across the process boundary reads the hold the module chose and the wake it sent rather
 *  than timing the card's turn. Unset, as every deployment runs, nothing is written. */
export const CARD_WAKE_RECORD_FILE = "ENVOY_CARD_WAKE_RECORD_FILE";

/** The `record` the file `env` names takes, or undefined where it names none. */
export function cardWakeRecord(
  env: Record<string, string | undefined>
): ((step: CardWakeStep) => void) | undefined {
  return jsonLineRecord<CardWakeStep>(env, CARD_WAKE_RECORD_FILE);
}

/** Tests only: the variable that shortens a sent start-turn mark's cap below `STARTUP_TURN_CAP_MS`.
 *  Where a test's daemon stand-in never delivers the controller's start (the skill scenarios'
 *  controller-p0 T36), the mark holds the startup card's wake for that whole cap, so the test sets
 *  a shorter one. Unset, as every deployment runs, the cap is `STARTUP_TURN_CAP_MS`. An unsent mark
 *  has no cap, so this changes nothing for it. */
const STARTUP_TURN_CAP_VARIABLE = "ENVOY_STARTUP_TURN_CAP_MS";

/** The `startupTurnCapMs` `env` sets (`STARTUP_TURN_CAP_VARIABLE`): its value where that is a
 *  whole number from 1 to `STARTUP_TURN_CAP_MS` written in digits alone, else
 *  `STARTUP_TURN_CAP_MS` (`shorterInterval`, `@legion/pi-shared/shorter-interval`). Any value other
 *  than none, 0 and one above the cap among them, leaves one `warn` naming the variable and the
 *  cap: no value holds a deployment's startup wake back longer. */
export function startupTurnCap(
  env: Readonly<Record<string, string | undefined>>,
  warn: (text: string) => void
): number {
  return shorterInterval(env, STARTUP_TURN_CAP_VARIABLE, STARTUP_TURN_CAP_MS, warn);
}

/** A card whose `message_end` was seen and that waits for the check: the run it came in, and
 *  whether it was sent in the startup phase. */
interface SeenCard {
  readonly id: string;
  readonly run: number;
  readonly startup: boolean;
}

/** Whether `message`, an assistant message, ends a model turn: the model stopped there rather than
 *  calling a tool, whose result the same turn goes on with. An errored one may be retried within
 *  the run (`auto_retry`), so it ends nothing. */
function endsModelTurn(message: object): boolean {
  if (!("stopReason" in message) || typeof message.stopReason !== "string") return false;
  return message.stopReason !== "toolUse" && message.stopReason !== "error";
}

const NO_CARDS: ReadonlySet<string> = new Set();

/**
 * How many of `cards` (card ids) are unread in `branch`, the session's active branch; one the
 * branch does not hold yet is unread. A card with the model's reply anywhere after it was read. A
 * card in `owed` (a startup card seen while the start-turn mark held) is ahead of the start turn,
 * whose replies ran the start procedure rather than reading it: it was read only by a reply after
 * the start turn ended, which is the first assistant message after the card that ends a model turn
 * (`endsModelTurn`). That later reply is a run of its own, or the start turn's run going on for an
 * aside, a steer or a follow-up the host took at the model's stop (`agent-loop.ts` 2791-2798 at
 * the pinned tag). Only the branch's order decides, as for every other card, so the order the host
 * emits its events in changes nothing. Walked from the end, stopping once every card is placed.
 */
export function unreadCards(
  branch: readonly unknown[],
  cards: ReadonlySet<string>,
  owed: ReadonlySet<string> = NO_CARDS
): number {
  const unplaced = new Set(cards);
  let unread = 0;
  // Whether an assistant message is after the entry the walk is at.
  let replied = false;
  // Whether an assistant message is after an assistant message, after that entry, that ends a turn.
  let repliedAfterTurn = false;
  for (let index = branch.length - 1; index >= 0 && unplaced.size > 0; index -= 1) {
    const entry = branch[index];
    if (typeof entry !== "object" || entry === null || !("type" in entry)) continue;
    if (entry.type === "message" && "message" in entry) {
      const { message } = entry;
      if (typeof message === "object" && message !== null && "role" in message) {
        if (message.role !== "assistant") continue;
        repliedAfterTurn ||= replied && endsModelTurn(message);
        replied = true;
      }
    } else if (entry.type === "custom_message" && "details" in entry) {
      const marker = envoyCardMarker(entry.details);
      if (marker === undefined || !unplaced.delete(marker.envoyCard)) continue;
      if (!(owed.has(marker.envoyCard) ? repliedAfterTurn : replied)) unread += 1;
    }
  }
  return unread + unplaced.size;
}

interface CardReadsState {
  order: number;
  assistant: number;
  ending: number;
  afterTurn: number;
  newest: number | null;
  cards: [id: string, order: number][];
  seen: [id: string, at: number | null][];
  slices: DroppedSlice[];
}

const cardIdOf = (row: CardReadsState["cards"][number]) => row[0];

/**
 * The newest card ids a record's state of `cardReadsReducer` keeps, and the most JSON bytes their
 * rows take. A check asks about the cards seen since the last one (`CardWake`'s pending set), and
 * the five replayed Legion sessions held at most 32 cards between two replies, 31 of them startup
 * cards: twice that leaves the largest such burst before a cut among the kept ids. The byte cap
 * holds 64 rows of card ids up to about 110 characters; the ids `deliveryFor` mints are 36.
 */
const KEPT_CARDS = 64;
const KEPT_CARD_BYTES = 8_192;

/** Branch-order card reading status. The newest card ids are stored with their places, and an
 *  older queried id raises the fence rather than being counted as absent and unread. A record also
 *  keeps a filter of every card id the branch showed, by its card's time (`./dropped-slices`,
 *  counted from `sliceHorizon`), not only of those its bound dropped: each step adds its card to
 *  `seen` and the next bound adds that to the filter once. So a card the bound dropped that comes
 *  again leaves the filter and the newest ids as a fold of every entry leaves them, and a state
 *  built on a bounded one is always the one built from every entry. No id is forgotten: a slice
 *  72 hours old goes into the slice of no time, since a read can ask about a card the branch
 *  showed that long ago, which a full read answers from its place. */
export function cardReadsReducer(
  fence: HistoryFence
): SessionReducer<
  CardReadsState,
  number,
  { readonly cards: ReadonlySet<string>; readonly owed: ReadonlySet<string> }
> {
  return {
    id: "pi-envoy.card-reads",
    version: 4,
    scope: "path",
    retains: `the branch's reading status, its newest message time, the newest ${KEPT_CARDS} card ids with their places within ${KEPT_CARD_BYTES} JSON bytes, and every card id shown by its card's time in ${DROPPED_SLICES_FORMAT}, a slice past that going into the slice of no time, ages counted from the earlier of the record's time and the newest message time before its cut`,
    init: () => ({
      order: 0,
      assistant: -1,
      ending: -1,
      afterTurn: -1,
      newest: null,
      cards: [],
      seen: [],
      slices: [],
    }),
    step(state, entry) {
      const order = state.order++;
      if (entry.type === "message" || entry.type === "custom_message") {
        const stamp = entryTime(entry);
        if (stamp !== null) state.newest = Math.max(state.newest ?? stamp, stamp);
      }
      if (
        entry.type === "message" &&
        typeof entry.message === "object" &&
        entry.message !== null &&
        "role" in entry.message &&
        entry.message.role === "assistant"
      ) {
        state.afterTurn = state.ending;
        state.assistant = order;
        if (endsModelTurn(entry.message)) state.ending = order;
      } else if (entry.type === "custom_message") {
        const marker = envoyCardMarker(entry.details);
        if (marker === undefined) return;
        state.seen.push([marker.envoyCard, entryTime(entry)]);
        const index = rowAt(state.cards, cardIdOf, marker.envoyCard);
        const row: CardReadsState["cards"][number] = [marker.envoyCard, order];
        if (index === undefined) pushRow(state.cards, row);
        else state.cards[index] = row;
      }
    },
    bound(state, builtAt) {
      const newestFirst = state.cards.toSorted((left, right) => right[1] - left[1]);
      const kept: CardReadsState["cards"] = [];
      let bytes = 0;
      for (const row of newestFirst) {
        // A place only grows when a card comes again, so the bytes of an id and its place never
        // shrink, and a bound built on a bounded state keeps what one built from every entry does.
        const size = Buffer.byteLength(JSON.stringify(row));
        if (kept.length === KEPT_CARDS || bytes + size > KEPT_CARD_BYTES) break;
        kept.push(row);
        bytes += size;
      }
      return {
        ...state,
        cards: kept.reverse(),
        seen: [],
        slices: withDroppedSlices(
          state.slices,
          state.seen.map(([id, at]) => ({ at, keys: [id] })),
          sliceHorizon(builtAt, state.newest),
          "keep"
        ),
      };
    },
    read(state, _now, query) {
      let unread = 0;
      for (const id of query.cards) {
        const position = findRow(state.cards, cardIdOf, id)?.[1];
        if (position === undefined && mayHaveDroppedIn(state.slices, [id])) {
          throw fence(`read pi-envoy.card-reads (card ${id} before its retained ids)`);
        }
        if (
          position === undefined ||
          position >= (query.owed.has(id) ? state.afterTurn : state.assistant)
        )
          unread++;
      }
      return unread;
    },
    validate: (state): state is CardReadsState =>
      typeof state === "object" &&
      state !== null &&
      "order" in state &&
      typeof state.order === "number" &&
      "assistant" in state &&
      typeof state.assistant === "number" &&
      "ending" in state &&
      typeof state.ending === "number" &&
      "afterTurn" in state &&
      typeof state.afterTurn === "number" &&
      "newest" in state &&
      (state.newest === null || Number.isFinite(state.newest)) &&
      "cards" in state &&
      Array.isArray(state.cards) &&
      state.cards.every(
        (row: unknown) =>
          Array.isArray(row) &&
          row.length === 2 &&
          typeof row[0] === "string" &&
          typeof row[1] === "number"
      ) &&
      "seen" in state &&
      Array.isArray(state.seen) &&
      state.seen.every(
        (row: unknown) =>
          Array.isArray(row) &&
          row.length === 2 &&
          typeof row[0] === "string" &&
          (row[1] === null || typeof row[1] === "number")
      ) &&
      "slices" in state &&
      isDroppedSlices(state.slices),
  };
}

export class CardWake {
  readonly #deps: CardWakeDeps;
  /** Bumped at every `agent_start`: a card seen in an earlier run than the current one was that
   *  later run's to read. */
  #run = 0;
  /** Whether a run is active as this extension sees it: from its `agent_start` to its `agent_end`,
   *  or to the host being seen idle (a card, a check, `noteIfIdle`), which ends one the host
   *  dropped unseen too. A host busy with none is setting a prompt up, or settling after one. */
  #runActive = false;
  #startupPhase = true;
  /** Startup cards sent and not yet seen, with when each was sent. */
  readonly #unseenStartup = new Map<string, number>();
  #seen: SeenCard[] = [];
  /** Startup cards seen while the start-turn mark held, which only a reply after that turn reads:
   *  the start turn's replies after them ran the start procedure (`unreadCards`). */
  readonly #owed = new Set<string>();
  /** When the armed check runs, if one is armed: a sooner one replaces it, a later one waits. */
  #checkDue: number | undefined;
  // A check that a sooner one replaced, or a cancel dropped, is skipped by its generation when it
  // fires. The host's `setTimeout` returns a handle its `clearTimer` takes, but clearing it would
  // mean keeping the handle and the context that armed it, which `cancel` is not handed, for
  // nothing: a stale check that fires into a no-op costs nothing.
  #checkGeneration = 0;

  constructor(deps: CardWakeDeps) {
    this.#deps = deps;
  }

  /**
   * How to send a card that is a targeted Aside or not, given the context of the session it goes
   * into. A startup card is recorded unseen here, before the host has it: a send that throws
   * leaves an entry, which `STARTUP_CARD_CAP_MS` clears.
   */
  deliveryFor(targetedAside: boolean, context: CardWakeContext | undefined): CardDelivery {
    const idle = context?.isIdle?.();
    // An idle host has no run, whatever end of it no extension was told of.
    if (idle === true) this.#runActive = false;
    // In the startup phase, an idle card waits for the start turn: it goes as a follow-up with no
    // turn, owed a wake.
    const held =
      this.#startupPhase &&
      idle === true &&
      (context?.mode === "rpc" || this.#startTurnHold() !== undefined);
    const handOver = this.#handOverOf(idle, held);
    // A card sent while the host sets a prompt up is never woken: the prompt's run reads it, or the
    // host starts the turn its `triggerTurn` asks for (the module's doc says when). Under main
    // every targeted Aside went as an aside, which the host folds with no turn in plan mode, so a
    // wake for one would start a turn main never started. A startup targeted Aside does get one:
    // in the startup phase every idle card goes as a follow-up with no turn, where main's idle
    // aside started a turn outside plan mode. Plan mode at startup is the one case where that wake
    // starts a turn main did not.
    const setup = handOver === "prompt-setup";
    const wake = held ? "startup" : setup || targetedAside ? undefined : "fold";
    const details: EnvoyCardMarker = {
      envoyCard: randomUUID(),
      handOver,
      ...(wake !== undefined && { wake }),
    };
    if (held) {
      this.#unseenStartup.set(details.envoyCard, this.#deps.now());
      return { deliverAs: "followUp", triggerTurn: false, details };
    }
    return { deliverAs: "aside", triggerTurn: true, details };
  }

  /**
   * The host state at a hand-over, read in the order the delivery itself is decided, so the
   * record says what this module acted on: a context with no idle state says nothing, a held card
   * is the startup phase's whatever else holds, and `deliveryFor`'s clear of the run means an idle
   * host has no active run, so `idle` wins over `run-active`. What is left is a busy host with no
   * run, which is setting a prompt up or settling after one, the `setup` the wake reads.
   */
  #handOverOf(idle: boolean | undefined, held: boolean): CardHandOver {
    if (typeof idle !== "boolean") return "unknown";
    if (held) return "startup";
    if (idle) return "idle";
    return this.#runActive ? "run-active" : "prompt-setup";
  }

  /** A host `message_end`: a card the host appended arms the check that wakes for it. */
  messageEnd(message: unknown, context: CardWakeContext): void {
    if (typeof message !== "object" || message === null || !("role" in message)) return;
    if (
      message.role !== "custom" ||
      !("customType" in message) ||
      message.customType !== ENVOY_MESSAGE ||
      !("details" in message)
    ) {
      return;
    }
    const marker = envoyCardMarker(message.details);
    if (marker?.wake === undefined) return;
    if (marker.wake === "startup") {
      this.#unseenStartup.delete(marker.envoyCard);
      if (this.#startTurnHold() !== undefined) this.#owed.add(marker.envoyCard);
    }
    this.#seen.push({ id: marker.envoyCard, run: this.#run, startup: marker.wake === "startup" });
    this.#arm(context);
  }

  /** A run started: the cards seen from here on are its own. */
  agentStart(): void {
    this.#run += 1;
    this.#runActive = true;
  }

  /** A run ended: a startup card a busy check kept, or one not yet seen, is checked again. */
  agentEnd(context: CardWakeContext): void {
    this.#runActive = false;
    if (this.#unseenStartup.size > 0 || this.#seen.some((card) => card.startup)) {
      this.#arm(context);
    }
  }

  /** The host may be idle: at a `session_switch` (a switch to a new or resumed session aborted any
   *  run unseen, `agent-session.ts` 18243-18245, 20377-20378), a `session_compact` (so did a
   *  manual or extension compaction, `session-maintenance.ts` 1659-1660), or a typed input.
   *  If it is, no run is active. A busy host there runs a live run (a fork, an automatic
   *  compaction), sets a prompt up or settles, which changes nothing. */
  noteIfIdle(context: Pick<CardWakeContext, "isIdle">): void {
    if (context.isIdle?.() === true) this.#runActive = false;
  }

  /** The session the cards went into is gone (a switch, a branch or tree move, shutdown): drop the
   *  armed check and every card it was armed for. */
  cancel(): void {
    this.#checkGeneration += 1;
    this.#checkDue = undefined;
    this.#seen = [];
    this.#unseenStartup.clear();
    this.#owed.clear();
  }

  /**
   * How long from `now` the start-turn mark holds the startup wake back before the check reads it
   * again: undefined when it does not hold (no mark, a mark naming another session, or one whose
   * start was sent its cap ago or more: `CardWakeDeps.startupTurnCapMs`, `STARTUP_TURN_CAP_MS` in
   * every deployment), `STARTUP_TURN_POLL_MS` for a mark whose start is unsent however long ago,
   * which only the mark going ends, and for a sent one the poll or its time to the cap, whichever
   * is sooner.
   */
  #startTurnHold(now = this.#deps.now()): number | undefined {
    const mark = this.#deps.startupTurn();
    if (mark === undefined || !this.#deps.isOwnSession(mark.session)) return undefined;
    if (mark.sentAt === undefined) return STARTUP_TURN_POLL_MS;
    const left = mark.sentAt + (this.#deps.startupTurnCapMs ?? STARTUP_TURN_CAP_MS) - now;
    return left > 0 ? Math.min(left, STARTUP_TURN_POLL_MS) : undefined;
  }

  #arm(context: CardWakeContext, delayMs = 0): void {
    const due = this.#deps.now() + delayMs;
    if (this.#checkDue !== undefined && this.#checkDue <= due) return;
    this.#checkGeneration += 1;
    this.#checkDue = due;
    const generation = this.#checkGeneration;
    context.setTimeout(async () => {
      if (generation !== this.#checkGeneration) return;
      this.#checkDue = undefined;
      await this.#check(context);
    }, delayMs);
  }

  async #check(context: CardWakeContext): Promise<void> {
    // The soonest an unseen startup card stops holding the check back, if one still does.
    let wait: { readonly ms: number; readonly sentAt: number } | undefined;
    const now = this.#deps.now();
    for (const [id, sentAt] of this.#unseenStartup) {
      const left = sentAt + STARTUP_CARD_CAP_MS - now;
      if (left <= 0) this.#unseenStartup.delete(id);
      else if (wait === undefined || left < wait.ms) wait = { ms: left, sentAt };
    }
    if (wait !== undefined) {
      this.#deps.record?.({ unseenFor: wait.ms, at: now, sentAt: wait.sentAt });
      this.#arm(context, wait.ms);
      return;
    }
    const idle = context.isIdle?.();
    if (idle !== true) {
      // A host busy at the check with a run going runs a turn, which reads the cards; a startup
      // card stays for the run's `agent_end` to check again. One busy with no run sets a prompt up
      // or settles after a run, and nothing tells this module when that ends with no run (the
      // person interrupted the prompt's setup): the check looks again a poll later, when a run
      // that started meanwhile has the cards to read, and an idle host with none wakes for them.
      if (idle === false && !this.#runActive && this.#seen.length > 0) {
        this.#arm(context, BUSY_CHECK_POLL_MS);
        return;
      }
      this.#seen = this.#seen.filter((card) => card.startup);
      return;
    }
    // An idle host has no run, whatever end of it no extension was told of.
    this.#runActive = false;
    // The start turn is still to come: the seen startup cards wait for it, owed their wake after
    // it, and the phase goes on. No event tells this module of a mark the Legion entry cleared on
    // a fact that starts no run, so the check reads the mark again a poll later, or at a sent
    // mark's cap.
    const held = this.#startTurnHold(now);
    if (held !== undefined) {
      for (const card of this.#seen) {
        if (card.startup) this.#owed.add(card.id);
      }
      if (this.#seen.length > 0) {
        this.#deps.record?.({ heldFor: held, at: now });
        this.#arm(context, held);
      }
      return;
    }
    // A card fed to a run that has since started is that run's to read; a startup card is not.
    // The branch decides which are unread, an owed card's start-turn replies not counting as its
    // reading.
    const pending = new Set(
      this.#seen.filter((card) => card.startup || card.run === this.#run).map((card) => card.id)
    );
    const unread = pending.size === 0 ? 0 : this.#deps.unreadCards(context, pending, this.#owed);
    if (unread instanceof Promise) {
      // The answer needed the session's older entries. Their load let the host start a run or
      // hand over more cards, so nothing here acts on what this check read before it: a check
      // armed now reads everything again with the entries loaded, unless one is armed already.
      const generation = this.#checkGeneration;
      await unread;
      if (generation === this.#checkGeneration) this.#arm(context);
      return;
    }
    this.#seen = [];
    this.#owed.clear();
    this.#startupPhase = false;
    if (unread === 0) return;
    this.#deps.record?.({ woke: unread });
    // Worded for a session that has had no turn yet too: a startup card's wake may be its first.
    this.#deps.sendMessage(
      {
        customType: ENVOY_MESSAGE,
        content:
          unread === 1
            ? "1 Envoy message above arrived with no turn to read it: read it and act on it."
            : `${unread} Envoy messages above arrived with no turn to read them: read them and act on them.`,
        display: false,
        details: LOCAL_ENVOY_NOTICE,
      },
      { deliverAs: "nextTurn", triggerTurn: true }
    );
  }
}
