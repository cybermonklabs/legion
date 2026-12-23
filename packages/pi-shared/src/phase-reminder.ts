import { randomUUID } from "node:crypto";
import { roleToken, roleTopic } from "@legion/contracts";
import type { LegionClaimTask, LegionOwed, LegionWaitNews } from "@legion/contracts/legion-api";
import { messageFor } from "@legion/envoy-client/errors";
import {
  EnvoyApiError,
  type KeyTakenResult,
  type PublishInput,
  type PublishResult,
} from "@legion/envoy-client/transport";
import {
  createFailureLogGate,
  type OwedInput,
  type TaskInput,
  type WaitNewsInput,
  withBound,
} from "./daemon-client";
import type { ClaimCapability } from "./legion-phase-ops";
import {
  LAST_MESSAGE_LIMIT,
  type PhaseStallEntry,
  type PhaseStallInput,
  type PhaseStallState,
  quietReminderText,
  recordedPhaseStall,
  recordedTaskText,
  reminderText,
  stepPhaseStall,
  type TurnEnd,
  type WaitNewsReport,
} from "./phase-stall";
import type { PiApi } from "./pi-types";
import type { SessionActivityPhase } from "./session-activity";
import type { StallLimits } from "./stall-limits";

/**
 * The endless phase reminder (INFRA-220): it owns the phase-stall machine (`src/phase-stall.ts`)
 * for one session, decides how each reminder reaches the worker, and tells the architect when a
 * run of reminders changes nothing. It imports nothing of Oh My Pi — every collaborator is a
 * field, so a unit test drives it without a host, and `extensions/legion.ts` is the only place
 * that knows what `pi` and the daemon client are.
 *
 * Whether a reminder goes out at all is the daemon's answer (`POST /legion/v1/claims/owed`),
 * asked as each one is due: the reminder keeps no model of the issue's phase, so a process the
 * daemon restarts or a pod it replaces asks again and reads the same answer. A check that cannot
 * read that answer reminds no one then and asks again at the reminder's interval
 * (`UNREAD_CHECK`), and a timer whose check decides that nothing is owed sends nothing and asks
 * again at that interval with no wake reported (`askAgain`). A timer whose check reminds asks the
 * daemon for the task it records for the claim's step (`POST /legion/v1/claims/task`) and sends
 * that task where there is one, which recovers a task delivery the worker never received. An
 * architect's timer takes the same path (`dueChoice`): it works no phase of its own, so its check
 * reads only the wait it declared, and its timer sends the task alone, uncounted: an open
 * acceptance's owner step, when it owes one, and asks again where it owes none yet
 * (dispatch://INFRA-3570, plan task p-plugin-resend).
 *
 * The first reminder of a run is the `session_stop` continuation, which the host turns into one
 * more turn of the same session, and it is the only one of that run: every one after it is a
 * timer, so the run settles and the daemon sees the turn end, can deliver a queued task and can
 * land a held suspension. A turn the provider refused earns no continuation, since the worker
 * never read the last reminder and the next turn would be refused the same way; it earns one
 * timer instead, so a single transient refusal cannot leave the worker idle. The host's timer
 * cannot be cancelled (`SessionContext.setTimeout` returns void and there is no clearTimeout), so
 * a monotonic generation, bumped by everything that makes an armed timer stale, is the whole
 * defence against two timers sending two reminders.
 */

/**
 * Publishes one Envoy message (`EnvoyClient.publish`), typed as the part of the listener's answer
 * this reminder reads: `kept` and `keptUntil`. The notice sends no `keep` field, so a listener
 * keeps it for an architect role no live session holds and answers 202 kept, which tells no
 * architect (`tellArchitect`). `keptUntil` says whether the next attempt may send the same key
 * again: a listener that names it answers a repeat with the copy it still holds, or keeps a new
 * copy once that copy has been forwarded or its hour has ended. A listener of an earlier release
 * names none, and answers a repeat inside its stream's 72-hour duplicate window as the first copy,
 * which it may already have dropped. A key another sender's message already holds is answered as
 * taken ({@link KeyTakenResult}): nothing was delivered, and the next attempt mints a new key.
 */
export type EnvoyPublish = (
  input: PublishInput
) => Promise<Pick<PublishResult, "kept" | "keptUntil"> | KeyTakenResult>;

export interface PhaseReminderLog {
  readonly debug: (message: string, context?: Record<string, unknown>) => void;
  readonly warn: (message: string, context?: Record<string, unknown>) => void;
}

export interface PhaseReminderDeps {
  /** Puts one reminder in front of the worker and starts a turn on it (`pi.sendMessage` with the
   * `legion-phase-reminder` custom type, steered, triggering a turn). A host whose delivery can
   * fail at once, so that nothing of the text is left with it — the Claude Code host writes the
   * reminder over the bridge's inbox — returns a promise that rejects then: no turn starts on it,
   * so no settle will arm the next one, and the runner uncounts it, names a pending delivery back
   * to the daemon to forget, and arms the next itself. A host that learns of a failure only later
   * calls `failed` with it: Oh My Pi's sender (`ompReminderSender`) returns nothing, since its
   * `pi.sendMessage` settles only once the turn it starts ends and the runner awaits what this
   * returns before it tells the architect. Such a late failure says the host retained the card,
   * recorded with no turn of its own: the runner keeps the daemon's hold on the task (it names
   * nothing back), and asks again at the reminder's interval, since no later turn may come for
   * that card. `deliveryId` is the pending delivery the text is, where the daemon's answer named
   * one: the Claude Code host names it on its inbox line, so the bridge's turn-outcome report of
   * the turn that line starts names it as carried; Oh My Pi's sender has no use for it, since its
   * own report reads the turn's carried delivery from the runner (`turnCarried`). */
  readonly sendReminder: (
    reminder: string,
    failed: (error: unknown) => void,
    deliveryId: string | undefined
  ) => void | Promise<void>;
  /** Whether the host is preparing a turn now: Oh My Pi's `!ctx.isIdle()` or a message it holds
   * queued (`ctx.hasPendingMessages()`). A due timer reads and sends nothing then, since the turn
   * the host starts settles and arms its own (`dueChoice`). Unset, no turn is ever pending. */
  readonly turnPending?: () => boolean;
  /** Whether the host can keep a sent card with no turn of its own: Oh My Pi records a steered
   * card it cannot start a turn on and may start none for it, resolving or rejecting the send
   * either way. Then every send arms the post-send timer, which asks again where no turn started
   * with the card (`send`); otherwise only a pending delivery's send arms it. Unset, the host
   * starts a turn on every line it takes (the Claude Code inbox). */
  readonly retainsCards?: boolean;
  /** The host's managed one-shot timer (`SessionContext.setTimeout`): it cannot be cancelled, so
   * every callback guards itself on the generation it was armed at. */
  readonly armTimer: (callback: () => void | Promise<void>, delayMs: number) => void;
  /** Persists the record where this host's relaunch reads it again — the Oh My Pi transcript
   * entry, the Claude Code state file — on every change of it. */
  readonly saveEntry: (entry: PhaseStallEntry) => void;
  /** This session's own claim, or undefined before it has registered one. */
  readonly claim: () => ClaimCapability | undefined;
  /** What this session's claim owes now (`LegionDaemonClient.owed`): the one answer that decides
   * whether a phase worker's due reminder goes out, the name of the work the reminder and the
   * architect notice give, the architect that owns the claim, which the architect notice goes to,
   * and the wait the claim declared while it stands, for either role. `signal` is
   * aborted once `OWED_READ_BOUND_MS` passes without an answer, and the request is to abort with
   * it, so a daemon that hangs is left no open request. An answer that does not arrive is
   * `UNREAD_CHECK`'s to decide, and no host decides it again. */
  readonly readOwed: (input: OwedInput, signal: AbortSignal) => Promise<LegionOwed>;
  /** The task the daemon records for this session's claim's step (`LegionDaemonClient.task`,
   * `POST /legion/v1/claims/task`), empty when there is nothing to start. A due timer asks it of a
   * phase worker whose owed check reminds and is not quiet, and of an architect with no declared
   * wait standing, and never at a settle: a settle is a hook the host awaits, and a worker that
   * has just ended a turn has had its task. `signal` is aborted once `TASK_READ_BOUND_MS` passes
   * without an answer, and the request is to abort with it. */
  readonly readTask: (input: TaskInput, signal: AbortSignal) => Promise<LegionClaimTask>;
  readonly reportNews: (input: WaitNewsInput, signal: AbortSignal) => Promise<LegionWaitNews>;
  /** Reports the session's activity to the daemon as the host's own rules let it
   * (`src/session-activity.ts`). The runner calls it when a timer changed the reminder wake and
   * started no turn whose settle would carry the change to the daemon: its check cleared the wake,
   * or found nothing owed and armed the next timer with no wake reported, so `phaseWake` answers
   * `nextReminderAt: null`, or its read failed and it armed the next timer, whose wake
   * `phaseWake` then answers. Oh My Pi wires it to its
   * `reportActivity` (`packages/pi-legion/extensions/legion.ts`), which sends the change at once
   * unless a report between turns is still open: then it sends nothing, and the first 5 s reading
   * after that report ends sends the change, unless a turn's end has reported it first. Claude
   * Code wires it to its `sendActivity`, which otherwise reports only at `Stop`; it sends the report
   * at once, with what its launch last read of its own background work (`readingOf`,
   * `packages/claude-envoy/src/legion-phase-hook.ts`). */
  readonly wakeChanged: () => void;
  /** The Envoy listener the architect notice goes to, or undefined when Envoy is off for this
   * session. Built lazily and once by the caller. */
  readonly publisher: () => Promise<EnvoyPublish | undefined>;
  /** `LEGION_PROJECT`: the project token every role topic carries. */
  readonly project: string | undefined;
  readonly limits: StallLimits;
  readonly log: PhaseReminderLog;
  /** The bound on the owed read; `OWED_READ_BOUND_MS` when it is left out. Only a test, whose
   * daemon hangs on purpose, passes one. */
  readonly owedBoundMs?: number;
  /** The bound on the task read; `TASK_READ_BOUND_MS` when it is left out. Only a test, whose
   * daemon hangs on purpose, passes one. */
  readonly taskBoundMs?: number;
  /** The clock the runner reads, for the wake it reports and for the hour of its log of failed
   * reads; `Date.now` when it is left out. Only a test, which moves the hour on, passes one. */
  readonly now?: () => number;
}

export interface PhaseReminder {
  /** `session_start`: the record this host persisted, or undefined when it holds none yet. */
  readonly restore: (entry: PhaseStallEntry | undefined) => void;
  /** `session_start`, once the claim bootstrap has returned: the resume reminder, armed at the boot
   * of every claim the reminder runs for, a phase worker's or an architect's, for a claim that owes
   * work nothing else will wake it for. The daemon's answer when it is due decides whether it goes
   * out. */
  readonly armResumeReminder: () => Promise<void>;
  /** Message storage can happen without a run, so only actual work invalidates armed timers. */
  readonly turnStarted: () => void;
  /** An input the session's hooks classified; `settle`, `refused` and `reminded` are this
   * module's own — the first two arrive through `settle` and `settleClosed`. */
  readonly apply: (
    input: Exclude<PhaseStallInput, { kind: "settle" | "refused" | "reminded" }>
  ) => void;
  readonly news: (deliveryKey?: string) => Promise<void>;
  readonly waitDeclared: (id: string) => void;
  /** The host saw an input of this session's own start or join a turn: Oh My Pi's
   * `message_start` of a `legion-phase-reminder` card, Claude Code's `UserPromptSubmit` of the line
   * this endpoint wrote. Where `text` is the text of a task the daemon answered with its delivery
   * id and this runner sent, the daemon is told that the turn carries that delivery (`carried`),
   * once: the one word on which it confirms an answered delivery. Any other text says nothing. */
  readonly inputStarted: (text: string) => Promise<void>;
  /** Takes the delivery id of the answered task a turn carried since it was last taken
   * (`inputStarted`, `turnStarted` for a card seen while no turn ran), and clears it, or answers
   * undefined. A retried or fallback run of the same turn starts again without clearing it, so a
   * host's turn-outcome reporter takes it once, at the turn's settled end, and its report names
   * it: a refusal of that turn alone takes the task back at the daemon. A session change clears
   * it. */
  readonly turnCarried: () => string | undefined;
  /** `session_stop`: the turn's end as the session's hooks classified it (`turnEndOf`), and the
   * continuation text to return to the host, or undefined. A host that cannot turn this settle
   * into one more turn of the same session gets undefined whatever it asked: a refused turn earns
   * no continuation — its reminder comes from the timer this arms instead — and Claude Code's
   * `StopFailure`, the one settle it ignores the answer of, is exactly a refused turn. A settle
   * whose `backgroundWork` is set is a turn ending with the session's own background job still
   * running, which buys a quiet wait of `reminderMs` before the next reminder. */
  readonly settle: (turn: TurnEnd) => Promise<string | undefined>;
  /** Terminal `agent_end`: retry a `session_stop` continuation that started no turn. The host
   * takes no continuation on a route that refuses one (`AgentSession.#emitSessionStopEvent`).
   * It publishes the run's end with no `willContinue`. If it takes the continuation but
   * starts no hidden turn, `#maybeFinishDeferredAgentEnd` publishes the saved end. Prompt
   * setup can decline at the usage preflight or cost cap (`#promptWithMessage`). Returns true
   * if the continuation was still current and this armed its
   * replacement timer. */
  readonly continuationDropped: () => boolean;
  /** The `agent_end` of a turn that no `session_stop` pass reported (`endClosedTurn` in
   * `packages/pi-legion/extensions/legion.ts`, whose map of which end reports which turn, beside
   * `reportingStopPasses`, says at which ends): `settle`'s every outcome but one, and whether
   * that one, the run's first reminder, was due. No pass can hand that reminder to the host as
   * the run's continuation, so a timer at the reminder's interval carries it instead, whose check
   * decides it again when it is due (p-plugin-resend P3, dispatch://INFRA-3570). It is not
   * counted until that timer puts it in front of the worker, since the count moves only on a
   * reminder put in front of the worker (`stepPhaseStall`); and the run is not marked as
   * continued, so the next run's first settle still continues that run. The activity report that
   * follows names the timer's wake. */
  readonly settleClosed: (turn: TurnEnd) => Promise<boolean>;
  /** `session_switch`, `session_branch`, `session_tree`. */
  readonly sessionChanged: () => void;
  /** The phase half of the session's activity report (`src/session-activity.ts`): when the
   * reminder this session armed last is due. This is the one statement of that moment — the
   * delay each arming picks comes from the limits here, so nothing outside recomputes it.
   * `nextReminderAt` is null when no armed timer is still live: none was armed, something has
   * happened since that made it stale, which is the same generation guard the armed callback
   * applies to itself, or its timer fired and its check decided not to remind (`armReminder`). */
  readonly phaseWake: () => SessionActivityPhase;
}

/**
 * How long a due reminder waits for the daemon's answer of what this claim owes
 * (`POST /legion/v1/claims/owed`) before it reads that answer as unread (`UNREAD_CHECK`).
 * `createLegionDaemonClient` puts no deadline on its fetch, and `session_stop` is a hook the host
 * awaits, so the check bounds the read itself and aborts it at the bound. It is a constant, with
 * no setting and no switch: a value nobody measures is worse than a line somebody edits, so the
 * measurement it was sized against is written here.
 *
 * Measured on 2026-11-12. The INFRA daemon answered a cheap route (`GET /healthz`) in 4.4 ms to
 * 6.7 ms, with one first connection at 1.0 s, while its `GET /legion/v1/state` answered in 9.2 s
 * to 9.6 s (4,121,439 bytes), which is why the check reads no whole state. The owed route reads
 * the asking claim, its issue's record and its tree root's, and that issue's own phase, pull
 * request and check rows (`claimOwed` in `packages/daemon/internal/api/owed.go`, `handoffPosition`
 * in `handoff.go`), each by key, so its time does not grow with the deployment: through the real
 * handler over the test PostgreSQL, with 2,300 issues and 300 live claims seeded, 600 requests
 * answered at a median of 1.9 ms to 2.0 ms and a maximum of 9.7 ms to 25.8 ms over two runs. The
 * route has since also come to read, for the architect that owns the claim, the issues of the
 * claim's tree and their architect claims (`owningArchitect` in `owed.go`), which grow with the
 * tree and not with the deployment; that read was not part of the measurement.
 *
 * The worst answer those numbers predict is about 1.03 s: a first connection of 1.0 s, INFRA's
 * network of about 5 ms, and the route's own 26 ms. 3 s is about three times that, which leaves
 * room for a daemon whose database is busy with many turns ending at once, while a daemon that is
 * really down costs a worker's turn end 3 s, not 5 s, and stays well inside the 30 s Claude Code
 * gives the `Stop` hook that awaits it (`packages/claude-envoy/scripts/build.ts`).
 */
export const OWED_READ_BOUND_MS = 3_000;

/**
 * How long a due timer waits for the daemon's answer of the task it records for this claim
 * (`POST /legion/v1/claims/task`) before it reads that answer as failed: a worker's timer then
 * sends the owed reminder it would have sent without the task, and an architect's asks again at
 * the reminder's interval. It is a constant of its own and not `OWED_READ_BOUND_MS`, whose 3 s is
 * sized for the hooks the host awaits (`session_stop`, Claude Code's `Stop`): the task is read only
 * in a timer's callback, which no hook awaits, so a slow answer costs the worker no turn end, only
 * a later reminder, and the bound is there so that a daemon that hangs is left no open request.
 *
 * Nobody has measured the route yet. It builds the task the daemon would send for the claim's step
 * from the plan, the phase rows and the pull requests, each read by key (`Engine.ResumeTask` in
 * `packages/daemon/internal/workflow/effects_tasks.go`), so it costs more than the owed read and
 * does not grow with the deployment. The slowest read the measurement above found was the whole
 * state's, 9.2 s to 9.6 s, a far larger read than this one. 30 s is about three times that, and a
 * tenth of the default reminder interval (`reminderMs`, 5 minutes), so a read the bound cuts off
 * still leaves the next reminder most of its interval.
 */
export const TASK_READ_BOUND_MS = 30_000;

/**
 * The listener's "no live session holds that role, and nothing was kept": a 404 whose body names
 * `unclaimed` or `holder_lapsed` (`packages/envoy/cmd/listener/api.go`). Nobody was told, so
 * `reported` stays false and the next delivered reminder publishes the same notice again, under
 * the same idempotency key, until a session holding the role takes it.
 *
 * The notice sends no `keep` field, so a listener keeps it for a role no live session holds and
 * answers 202 kept rather than this (`tellArchitect`). This 404 comes when the listener's keep
 * failed, and from a listener of an earlier release for a holder that is not live, which such a
 * listener keeps nothing for.
 *
 * It stays a debug line rather than a warning because an architect that is away is not this
 * worker's doing, and the retry is already in hand.
 */
function roleUnheld(error: unknown): boolean {
  if (!(error instanceof EnvoyApiError) || error.details.status !== 404) return false;
  let body: unknown;
  try {
    body = JSON.parse(error.details.responseBody);
  } catch {
    return false;
  }
  if (typeof body !== "object" || body === null || !("reason" in body)) return false;
  return body.reason === "unclaimed" || body.reason === "holder_lapsed";
}

/** What `claim` owes, asked through `readOwed` with the claim's own credential and bounded by
 * `ms` (`withBound` in `src/daemon-client.ts`, which also bounds the turn-end activity report).
 * The phase reminder's owed check and the stall watch's notice
 * (`pi-legion/src/stall-evidence.ts`) both ask it this way, so the two ask the same question.
 * Each catches its own failure and logs its own line, because a read that fails means something
 * different to each: the reminder reminds no one, and the notice goes to the tree's architect. */
export function readOwedWithin(
  readOwed: PhaseReminderDeps["readOwed"],
  claim: ClaimCapability,
  ms: number
): Promise<LegionOwed> {
  return withBound(
    (signal) =>
      readOwed(
        { claimToken: claim.claimToken, sessionId: claim.sessionID, secret: claim.secret },
        signal
      ),
    ms
  );
}

/** What the owed check decided, for the reminder and the architect notice that may follow it: the
 * same reminder never asks the daemon twice. `reminds` is whether a due timer goes on to send: a
 * phase worker the daemon answered owes work, and an architect, which owes no phase's work and is
 * sent the task the daemon records for it. `work` is the daemon's name for what a phase worker
 * owes; an architect's check names none, and no architect's send renders one. `quiet` is a
 * declared wait that stands (`waitStands`). `unread` tells the check that could not read the
 * daemon's answer (`UNREAD_CHECK`) from an answer that nothing is owed. */
type OwedCheck =
  | { readonly reminds: false; readonly unread: boolean }
  | { readonly reminds: true; readonly work: string; readonly quiet: boolean };

/** An owed check that lets a due timer go on to send. */
type RemindingCheck = Extract<OwedCheck, { reminds: true }>;

/**
 * The owed check's decision when the daemon's answer of what this claim owes could not be read:
 * the session holds no claim yet, or the read failed — the daemon unreachable, a refusal, an
 * answer the contract does not describe, or no answer inside `OWED_READ_BOUND_MS`. This is the
 * one place that choice is made. Both hosts build their reminder here (`createPhaseReminder`: Oh
 * My Pi in `packages/pi-legion/extensions/legion.ts`, Claude Code in
 * `packages/claude-envoy/src/legion-phase-hook.ts`), and neither decides it again.
 *
 * It reminds no one now. A reminder sent on a read that failed goes to a role that may owe nothing:
 * on INFRA the whole-state read the reminder made before this route ran past its bound at every
 * turn end, so every finished role was reminded at every turn end (dispatch://INFRA-2746, the
 * spec's Problem). Nor does it give up: a timer whose check ends here arms the next timer at the
 * reminder's interval and asks the host to report that wake (`armReminder`), and a settle whose
 * check ends here, with the run's first reminder due, arms one too (`settleTurn`), so the claim is
 * asked again until the daemon answers. The plugin asks, and the daemon sends no task on its own
 * because an agent is silent (R42 of dispatch://INFRA-3570, plan task p-plugin-resend; the
 * person's word that this belongs in the plugin is
 * dispatch://INFRA-3570/comment/bd41aa7e-cf76-4fb4-9906-51d384fd6c50). This replaces D3 of
 * dispatch://INFRA-2746/artifact/plan-md, which armed nothing here and left a silent worker to the
 * daemon's silence sweep (`tellSilentPhaseWorkers`, `packages/daemon/internal/daemon/silence.go`),
 * which R42 removes. Its cost is that a wake reported while the daemon cannot answer holds the
 * issue's pod from its idle release while the record says the claim owes its phase
 * (`IdleHoldReminder`, `packages/daemon/internal/workflow/idle.go`), which is what D3 avoided. The
 * check logs the cause once per claim per hour (`FAILURE_LOG_INTERVAL_MS` in
 * `src/daemon-client.ts`). A failed read counts no reminder toward the architect notice.
 */
const UNREAD_CHECK: OwedCheck = { reminds: false, unread: true };

/**
 * What a due timer does once its reads are in (`dueChoice` in `createPhaseReminder`), for either
 * role: clear the wake, read again at the reminder's interval after a read that failed (`retry`),
 * ask again at that interval after an empty answer (`ask`), or send `text`. A send carries the
 * owed check that decided it only where it is counted: a phase worker's reminder, which the stall
 * count holds and the architect notice may follow. An architect's send carries none.
 */
type DueChoice =
  | { readonly kind: "clear" }
  | { readonly kind: "retry" }
  | { readonly kind: "ask" }
  | {
      readonly kind: "send";
      readonly text: string;
      readonly counted: RemindingCheck | undefined;
      /** The pending delivery the sent task is, where the daemon's answer named one. */
      readonly deliveryId?: string | undefined;
    }
  /** A phase worker in a standing wait: the next timer at the wait's wake (`waitWake`). */
  | { readonly kind: "wake"; readonly delayMs: number };

const CLEAR: DueChoice = { kind: "clear" };
const RETRY: DueChoice = { kind: "retry" };
const ASK: DueChoice = { kind: "ask" };

/**
 * `PhaseReminderDeps.sendReminder` on Oh My Pi: one `legion-phase-reminder` custom message,
 * steered, starting a turn, and nothing returned. Oh My Pi's `pi.sendMessage` resolves only once
 * the turn it starts ends, and rejects where the host could not start that turn
 * (`extensibility/extensions/types.ts:2271-2290` and `extensions/loader.ts:408-415` of Oh My Pi
 * at `v18.18.6-sami.20261212-024039`); the card may stay recorded in the session with no turn of
 * its own. The runner awaits what the sender returns before it tells the architect, so a sender
 * that handed that promise on would hold the notice at the threshold until the reminder's own
 * turn had reset the count: the sender hands a rejection to `failed` instead, whenever it comes,
 * and the runner uncounts the send and asks again at the reminder's interval. A throw at the call
 * is the runner's at once.
 */
export function ompReminderSender(
  pi: Pick<PiApi, "sendMessage">
): (reminder: string, failed: (error: unknown) => void) => void {
  return (reminder, failed) => {
    const sent = pi.sendMessage(
      { customType: "legion-phase-reminder", content: reminder, display: true },
      { deliverAs: "steer", triggerTurn: true }
    );
    Promise.resolve(sent).catch(failed);
  };
}

export function createPhaseReminder(deps: PhaseReminderDeps): PhaseReminder {
  const boundMs = deps.owedBoundMs ?? OWED_READ_BOUND_MS;
  const taskBoundMs = deps.taskBoundMs ?? TASK_READ_BOUND_MS;
  const now = deps.now ?? Date.now;
  let stall: PhaseStallState = { state: "active", count: 0 };
  let reported = false;
  let reportKey: string | undefined;
  /** Bumped by everything that makes an armed timer stale. */
  let generation = 0;
  let turnRunning = false;
  /** The task this runner sent with the daemon's delivery id, until a turn carries it, the daemon
   * is told to forget it, or its send fails at once. `seen` where the host showed the card's text
   * while no turn ran (`inputStarted`), so the next turn to start carries it. */
  let carrying: { readonly id: string; readonly text: string; readonly seen: boolean } | undefined;
  /** The delivery the running turn, or the last one to start, carries (`turnCarried`). */
  let turnCarries: string | undefined;
  /** The wait the daemon's newest owed answer named: its id, and its wake where the answer gave a
   * time that reads as one. */
  let standingWake: { readonly id: string; readonly at?: number } | undefined;
  /** Whether this run already gave the host a continuation. The count cannot say so: the worker
   * is being told to call a tool in the continuation's own turn, so a `tool-call` or an `inbound`
   * puts the count back to 0 mid-run. At most one continuation per run: the run then settles,
   * the daemon sees the turn end, and the next reminder comes from the timer with its delay. */
  let continued = false;
  /** The state on each side of counting the continuation, in case the host starts no turn on it. */
  let pendingContinuation:
    | {
        readonly generation: number;
        readonly lastText: string;
        readonly uncounted: PhaseStallState;
        readonly counted: PhaseStallState;
      }
    | undefined;
  /** The head of what the worker said as its last turn settled: the architect notice quotes it,
   * and it rides the record, so a notice the resume reminder of a relaunched worker earns still
   * names what the worker said before the relaunch. */
  let lastMessage = "";
  /** The entry last saved or restored, so only a change of the recorded value is saved. */
  let recorded = "";
  /** The wake the last `armReminder` set: the moment its timer is due, and the generation it was
   * armed at, so a stale one is reported as no wake at all. The host's timer cannot be cancelled,
   * so this is dropped by the same guard the callback is. */
  let armed: { readonly at: number; readonly generation: number } | undefined;
  /** The architect claim the newest owed answer that named one says owns this claim
   * (`LegionOwed.architect`), which the architect notice goes to; undefined until an answer has
   * named one, when the notice goes to the tree's architect. */
  let owner: string | undefined;
  let standing: string | undefined;
  let unsent: readonly WaitNewsReport[] = [];
  let declarations = 0;
  let sendingNews: Promise<void> | undefined;
  const answered = new Set<string>();
  /** Whether the owed check may log a failed read now, by the claim token it was about; `""` keys
   * a check that found no claim. One line per claim per hour: a worker ends many turns in an
   * hour, and each turn end can read (`createFailureLogGate`, `src/daemon-client.ts`). */
  const mayLogUnread = createFailureLogGate(now);
  /** The same gate, for a failed read of the task the daemon records for the claim. */
  const mayLogTaskUnread = createFailureLogGate(now);

  const entryOf = (): PhaseStallEntry => ({
    // The machine's own wait that the record does not hold (`recordedPhaseStall`): a session
    // restores a record only after a relaunch, which is the round that wait belonged to ending.
    state: recordedPhaseStall(stall.state),
    count: stall.count,
    reported,
    ...(reportKey === undefined ? {} : { reportKey }),
    ...(lastMessage === "" ? {} : { lastMessage }),
    ...(standing === undefined ? {} : { waitId: standing }),
    ...(unsent.length === 0 ? {} : { unsentNews: unsent }),
  });

  const writeEntry = (): void => {
    const entry = entryOf();
    const written = JSON.stringify(entry);
    if (written === recorded) return;
    recorded = written;
    deps.saveEntry(entry);
  };
  recorded = JSON.stringify(entryOf());

  const advance = (input: PhaseStallInput): boolean => {
    const step = stepPhaseStall(stall, input);
    stall = step.state;
    // A count back at zero is a worker that has done something: the next run of reminders reports
    // afresh, under a key of its own.
    if (stall.count === 0) {
      reported = false;
      reportKey = undefined;
    }
    writeEntry();
    return step.remind === true;
  };

  const sendUnsent = async (): Promise<void> => {
    const claim = deps.claim();
    if (claim === undefined) return;
    while (unsent.length > 0) {
      const report = unsent[0];
      if (report === undefined) return;
      try {
        const result = await withBound(
          (signal) =>
            deps.reportNews(
              {
                claimToken: claim.claimToken,
                sessionId: claim.sessionID,
                secret: claim.secret,
                waitId: report.waitId,
                ...(report.deliveryKey === undefined ? {} : { deliveryKey: report.deliveryKey }),
              },
              signal
            ),
          boundMs
        );
        unsent = unsent.filter((pending) => pending !== report);
        if (!result.updateAsk) {
          answered.add(report.waitId);
          unsent = unsent.filter((pending) => pending.waitId !== report.waitId);
          if (standing === report.waitId) standing = undefined;
        }
        writeEntry();
      } catch (error) {
        deps.log.warn("legion: the wait news report is kept for the next turn or relaunch", {
          waitId: report.waitId,
          error: messageFor(error),
        });
        return;
      }
    }
  };

  const sendNews = (): Promise<void> => {
    sendingNews ??= sendUnsent().finally(() => {
      sendingNews = undefined;
    });
    return sendingNews;
  };

  /** One warn line for a failed read of `claim`'s answer, naming `cause`, unless such a line was
   * written for the same claim less than `FAILURE_LOG_INTERVAL_MS` ago. */
  const logUnread = (claim: ClaimCapability | undefined, cause: string): void => {
    if (!mayLogUnread(claim?.claimToken ?? "")) return;
    deps.log.warn(
      "legion: the daemon did not say what this claim owes; no reminder is sent",
      claim === undefined ? { cause } : { claimToken: claim.claimToken, issue: claim.issue, cause }
    );
  };

  /** Whether a wait this session declared stands unanswered: the daemon's newest owed answer, or
   * the session's own declaration, names it, and no news of it has been answered or is kept to
   * send. While it stands no reminder asks the worker for its completion, and no task is read for
   * any role (p-plugin-resend P5): the daemon ends the wait with a task of its own when its time
   * comes or new work arrives. That task is a plain prompt, which the host reads as an inbound
   * message and not as news of the wait, so only the daemon's owed answer says the wait has ended:
   * the owed check reads that answer before it asks this, for either role. */
  const waitStands = (): boolean =>
    standing !== undefined &&
    !answered.has(standing) &&
    !unsent.some((report) => report.waitId === standing);

  /**
   * The daemon's answer of the task it records for `claim`'s step (`POST /legion/v1/claims/task`),
   * asked with the claim's own credential and bounded by `TASK_READ_BOUND_MS`, or undefined when
   * the read failed, whose cause goes to the log once per claim per hour. An empty task is the
   * daemon's word that there is nothing to start; a `deliveryId` says the task is the claim's
   * pending delivery, whose turn the daemon takes the session's next turn for.
   */
  const readTaskOf = async (claim: ClaimCapability): Promise<LegionClaimTask | undefined> => {
    try {
      return await withBound(
        (signal) =>
          deps.readTask(
            { claimToken: claim.claimToken, sessionId: claim.sessionID, secret: claim.secret },
            signal
          ),
        taskBoundMs
      );
    } catch (error) {
      if (mayLogTaskUnread(claim.claimToken)) {
        deps.log.warn("legion: the daemon did not say what task it records for this claim", {
          claimToken: claim.claimToken,
          issue: claim.issue,
          cause: messageFor(error),
        });
      }
      return undefined;
    }
  };

  /**
   * Tells the daemon what became of the answer naming `deliveryId` (`POST /legion/v1/claims/task`,
   * which then asks for no task): `carried`, the host saw its text start or join a turn, which
   * confirms the delivery by that turn, the only way a turn no prompt of the daemon's started is
   * taken for an answered task; `forget`, its text did not reach the agent, so the daemon ends the
   * answer's mark and its own sends of the task go on. `forget` is bounded as a task read. `carried`
   * is said from the host's turn start, which may wait on it, so it has the owed check's short
   * bound, and is said once more where the first try failed: a turn the daemon never hears named
   * confirms nothing, and the task is then sent again by the daemon once that turn ends. A failure
   * goes to the log.
   */
  const tellAnswer = async (word: "carried" | "forget", deliveryId: string): Promise<void> => {
    const claim = deps.claim();
    if (claim === undefined) return;
    const tries = word === "carried" ? 2 : 1;
    for (let attempt = 1; attempt <= tries; attempt += 1) {
      try {
        await withBound(
          (signal) =>
            deps.readTask(
              {
                claimToken: claim.claimToken,
                sessionId: claim.sessionID,
                secret: claim.secret,
                [word]: deliveryId,
              },
              signal
            ),
          word === "carried" ? boundMs : taskBoundMs
        );
        return;
      } catch (error) {
        if (attempt < tries) continue;
        deps.log.warn(
          word === "carried"
            ? "legion: the daemon was not told that this agent's turn carries the task it answered"
            : "legion: the daemon was not told that the task it answered did not reach this agent",
          { claimToken: claim.claimToken, issue: claim.issue, deliveryId, cause: messageFor(error) }
        );
      }
    }
  };

  /** The longest delay a host timer takes: a longer one fires at once (the platform's 32-bit
   * timer), so a wake further ahead is armed at this delay, and its timer reads the answer again. */
  const MAX_TIMER_DELAY_MS = 2_147_483_647;

  /** The delay to the wake of the standing wait the daemon's owed answer named (`wakeAt`), at most
   * the longest delay a host timer takes; "passed" where that wake has passed and the daemon still
   * names the wait; undefined where no answer named the wait that stands. */
  const waitWake = (): number | "passed" | undefined => {
    if (standing === undefined || standingWake?.id !== standing || standingWake.at === undefined) {
      return undefined;
    }
    const delay = standingWake.at - now();
    return delay > 0 ? Math.min(delay, MAX_TIMER_DELAY_MS) : "passed";
  };

  /** A phase worker in a standing wait whose wake the daemon named: the next timer at that wake,
   * its wake reported, while the wake is still ahead. The daemon ends the wait then with a prompt
   * of its own; where that prompt is lost, this timer reads the daemon's answer again. Past the
   * wake, while the daemon still names the wait, the plugin asks again at the reminder's interval
   * with no wake reported (`askAgain`), so a settle, the resume arm and a refused settle in such a
   * wait keep asking. An architect's wait arms nothing, nor does a wait whose wake is unknown. */
  const armForWait = (lastText: string): void => {
    if (deps.claim()?.role === "architect") return;
    const wake = waitWake();
    if (typeof wake === "number") armReminder(lastText, wake);
    else if (wake === "passed") askAgain(lastText);
  };

  /** A pending delivery's task read by the timer armed at `armedAt`: sent where nothing happened
   * meanwhile. A turn that started or ended during the read, on either host, overtook the answer:
   * the daemon's mark holds only until the next turn that names nothing ends, and the host may
   * start the text's turn after that, so the answer is named back to the daemon to forget and
   * nothing is sent; the daemon's own send of the task goes on. */
  const pendingChoice = async (
    task: string,
    deliveryId: string,
    counted: RemindingCheck | undefined,
    armedAt: number
  ): Promise<DueChoice | undefined> => {
    if (generation !== armedAt || turnRunning) {
      await tellAnswer("forget", deliveryId);
      return undefined;
    }
    return { kind: "send", text: recordedTaskText(task), counted, deliveryId };
  };

  /**
   * What this session's claim owes, asked of the daemon and bounded. The reminder is dropped when
   * the daemon answers that the claim owes nothing — a worker whose phase has finished, whether
   * through the tool, from the shell, or by a move of the issue it did not make. It is dropped too
   * for a claim the daemon has failed or retired: its recorded session is told that it owes
   * nothing (`claimOwed` in `packages/daemon/internal/api/owed.go`), so no reminder is sent. A
   * claim the daemon failed runs no further turn in this process — its retry relaunches this
   * session in a new process, or starts a new session once the daemon's `forgetSession` has
   * dropped this one — and a reminder written now reaches nobody who can act on it. That ends
   * the reminding of a session whose provider refuses a turn with a status that cannot clear; a
   * refusal that can clear fails no claim, so its reminders keep their pace.
   *
   * An architect's claim owes no phase's work, since it works no phase of its own, so no answer
   * of the daemon's ends its reminding: its check goes on (`reminds`, naming no work) to the task
   * the daemon records for it, unless a wait it declared stands (`quiet`). It asks the daemon only
   * while it knows a wait, whose owed answer (`claimOwed` in
   * `packages/daemon/internal/api/owed.go`) names the wait while it stands; with no wait known it
   * asks nothing. Every answer read keeps what it names of the claim: the architect that owns a
   * phase worker (`owner`), and the wait that stands, unless the session declared another while
   * the read was out. An answer that could not be read is `UNREAD_CHECK`: it reminds no one now,
   * its caller arms the next timer, and its cause goes to the log (`logUnread`). The cause of a
   * read past the bound is `withBound`'s, `no answer within 3000ms`.
   */
  const owedCheck = async (): Promise<OwedCheck> => {
    await sendNews();
    const askedAt = declarations;
    const claim = deps.claim();
    if (claim === undefined) {
      logUnread(undefined, "no claim yet");
      return UNREAD_CHECK;
    }
    const architect = claim.role === "architect";
    if (architect && standing === undefined) return { reminds: true, work: "", quiet: false };
    let answer: LegionOwed;
    try {
      answer = await readOwedWithin(deps.readOwed, claim, boundMs);
    } catch (error) {
      logUnread(claim, messageFor(error));
      return UNREAD_CHECK;
    }
    // The architect the daemon names as the claim's owner is kept from every answer that names
    // one, owed or not, so the notice a later reminder earns reaches it even when that
    // reminder's own answer names none.
    if (answer.architect !== undefined) owner = answer.architect;
    if (askedAt === declarations) {
      standing = answer.wait?.id;
      const wakeAt =
        answer.wait?.wakeAt === undefined ? Number.NaN : Date.parse(answer.wait.wakeAt);
      standingWake =
        answer.wait === undefined
          ? undefined
          : { id: answer.wait.id, ...(Number.isFinite(wakeAt) ? { at: wakeAt } : {}) };
      writeEntry();
    }
    if (architect) return { reminds: true, work: "", quiet: waitStands() };
    if (!answer.owes) {
      deps.log.debug("legion: the daemon says this claim owes nothing; no reminder is sent", {
        issue: claim.issue,
        role: claim.role,
      });
      return { reminds: false, unread: false };
    }
    return { reminds: true, work: answer.work, quiet: waitStands() };
  };

  /** Whether the run has reached the threshold and its architect has not been told yet. */
  const architectDue = (): boolean => !reported && stall.count >= deps.limits.architectAfter;

  /**
   * D6: one Envoy message to the architect that owns this worker, when a delivered reminder
   * brought the count to the threshold. It names the work the daemon answered was owed, as the
   * reminder did: only a check that read that answer delivers a reminder (`UNREAD_CHECK`), so
   * every reminder the count holds named work. `reportKey` is minted at the first attempt of a
   * run of reminders and kept until the count resets, so a publish that timed out after the
   * listener accepted it is not delivered twice, and a failure leaves `reported` false for the
   * next reminder to try again. A kept answer from a listener that names no `keptUntil` clears it
   * early, so the next attempt mints a new one (below). The key also names the run an acceptance
   * belongs to: one that lands after the run ended acknowledges nothing.
   */
  const tellArchitect = async (work: string, textCall: boolean): Promise<void> => {
    // A run whose claim has ended builds no publisher: its first build can run Envoy's token
    // command, which would trade a broker token for a notice that is not sent.
    if (deps.claim() === undefined) return;
    // The worker's own turn may end the run, or its claim may end, while the publisher is built.
    // What is read after it is the run as it stands, which may need no notice any more.
    const publish = await deps.publisher();
    if (!architectDue()) return;
    const claim = deps.claim();
    if (claim === undefined) return;
    if (publish === undefined) {
      deps.log.debug("legion: Envoy is off for this session; the architect is not told", {
        issue: claim.issue,
        reminders: stall.count,
      });
      return;
    }
    reportKey ??= randomUUID();
    const key = reportKey;
    writeEntry();
    const reminders = stall.count;
    try {
      // The architect the daemon named as this claim's owner in its newest owed answer that named
      // one: the issue's own architect while its claim holds its role, else the nearest one above
      // it, else the tree root's. Before any answer has named one, the tree's architect, named
      // from the claim's tree and LEGION_PROJECT as the daemon names that role.
      const topic = roleTopic(owner ?? roleToken(deps.project ?? "", claim.tree, "architect"));
      const answer = await publish({
        topic,
        message: textCall
          ? `The ${claim.role} of ${claim.issue} received ${reminders} reminders because its tool calls written as text did not run. What it last said was: ${lastMessage}`
          : `The ${claim.role} of ${claim.issue} has let ${reminders} reminders go unanswered: ` +
            `its turns keep ending with ${work} still owed, and nothing it does clears the ` +
            `reminder. What it last said was: ${lastMessage}`,
        // The listener refuses an object here: the facts travel as a JSON string.
        payload: JSON.stringify({
          issue: claim.issue,
          role: claim.role,
          work,
          reminders,
          lastMessage,
          ...(textCall ? { cause: "tool calls written as text did not run" } : {}),
        }),
        idempotencyKey: key,
        sourceSessionID: claim.sessionID,
      });
      // The publish has no deadline of its own, so the worker's own turn may have reset the count
      // while it was in flight, and a later run may have begun. That run has a key of its own, or
      // none yet: this acceptance is not its notice.
      if (reportKey !== key) return;
      // Another sender's message already holds the key, so the listener stored nothing and told
      // no architect: the key is cleared, so the next attempt mints a new one.
      if ("keyTaken" in answer) {
        reportKey = undefined;
        writeEntry();
        deps.log.warn(
          "legion: another sender's message holds the architect notice's key; telling it again later",
          {
            issue: claim.issue,
            reminders,
            event_id: answer.keyTaken.eventId,
          }
        );
        return;
      }
      // A kept answer (202, `PublishResult.kept`) means that no live session holds the architect
      // role: the listener kept the notice on the role's kept lane for the next session that holds
      // the role live, and its wake report can bring a released architect back. That has told no
      // architect yet, and a copy no session takes in its hour is dropped, so the run's next
      // reminder publishes the notice again. A listener that names `keptUntil` answers a repeat of
      // the key with the copy it still holds, or keeps a new copy once the first one has been
      // forwarded or its hour has ended, so the key stays. A listener of an earlier release names
      // no time and answers a repeat inside its stream's duplicate window as the first copy, which
      // it may have dropped already: the key is cleared, so the next attempt mints a new one.
      if (answer.kept === true) {
        if (answer.keptUntil === undefined) {
          reportKey = undefined;
          writeEntry();
        }
        deps.log.debug("legion: the listener kept the architect notice; telling it again later", {
          issue: claim.issue,
          reminders,
        });
        return;
      }
      reported = true;
      writeEntry();
    } catch (error) {
      if (roleUnheld(error)) {
        deps.log.debug("legion: no session holds the architect role; telling it again later", {
          issue: claim.issue,
          reminders,
        });
        return;
      }
      // Any other failure — a 5xx, a 400 or 403, a timeout — leaves `reported` false too, and the
      // next delivered reminder of this run publishes again under the same key. This departs from
      // the spec's "logged and dropped" on purpose: the one key makes the retry safe against a
      // publish the listener did accept, and a listener that is failing is exactly when the
      // architect most needs telling.
      deps.log.warn("legion: the architect was not told its worker is stalled", {
        issue: claim.issue,
        reminders,
        error: messageFor(error),
      });
    }
  };

  /** A reminder that started no turn counts for nothing, unless the state already moved on.
   * If hidden prompt setup throws, `AgentSession.#promptQueuedHiddenNextTurnMessages` restores
   * its queue. `#maybeFinishDeferredAgentEnd` clears the `session-stop-continuation` entries
   * before it publishes the terminal end of a dropped continuation. */
  const uncountReminder = (counted: PhaseStallState, uncounted: PhaseStallState): void => {
    if (stall !== counted) return;
    stall = uncounted;
    writeEntry();
  };

  /** Puts `text` in front of the agent. A send that carries the owed check that decided it
   * (`counted`), a phase worker's, is counted, and the architect is told when the count reaches the
   * threshold, whatever the text: the owed reminder, the correction of a tool call written as
   * text, or the task the daemon records for the claim's step. An architect's send carries none:
   * it is not counted and tells no architect, since the count and the notice are a phase worker's.
   * A send that fails at once (`lost`) is uncounted, names a pending delivery back to the daemon to
   * forget, since nothing of its text is left with the host, and arms the next timer at the
   * reminder's interval unless a turn started meanwhile. A send the host took has one retry
   * decision of its own (`reasked`), which the host's later failure (`failed`) and the post-send
   * timer share, whichever comes first: no turn started with the card, so the plugin asks again
   * once at the reminder's interval, and names nothing back, since the host may still hold the
   * card. */
  const send = async (
    text: string,
    counted: RemindingCheck | undefined,
    lastText: string,
    deliveryId: string | undefined
  ): Promise<void> => {
    // Counted before it is sent, so a reminder the worker was given is never uncounted: a host
    // whose turn starts inside `sendReminder` saves the count before the turn can move it.
    const before = stall;
    if (counted !== undefined) advance({ kind: "reminded" });
    const after = stall;
    generation += 1;
    const sentAt = generation;
    // The host's failure of this send at once, by a throw or a rejected promise (the Claude Code
    // host, whose inbox write failed): nothing of the text is left with the host, so no turn can
    // start on it, and no settle arms the next timer; this does, under the usual guard. A pending
    // delivery's task is named back to the daemon to forget, so its own sends go on.
    const lost = async (error: unknown): Promise<void> => {
      deps.log.warn(
        deps.claim()?.role === "architect"
          ? "legion: the task Legion records for this architect did not reach it; it comes again later"
          : "legion: a phase reminder did not reach this worker; it comes again later",
        { error: messageFor(error) }
      );
      uncountReminder(after, before);
      if (carrying?.text === text) carrying = undefined;
      if (deliveryId !== undefined) await tellAnswer("forget", deliveryId);
      if (generation === sentAt) armReminder(lastText, deps.limits.reminderMs);
    };
    if (deliveryId !== undefined) carrying = { id: deliveryId, text, seen: false };
    // The one retry decision of a send the host took, shared by its later failure and the
    // post-send timer: whichever comes first asks again, and the other does nothing, so one
    // send starts at most one retry chain.
    let reasked = false;
    try {
      // A failure the host reports later (`failed`, Oh My Pi's rejected `sendMessage`): the
      // pinned host may have recorded the card with no turn of its own, and no later turn may
      // come for it. The send is uncounted, as one lost at once is, and the plugin asks again at
      // the reminder's interval: a card the host still queues makes that due ask nothing
      // (`turnPending`); otherwise the daemon answers the same delivery and it is sent again, at
      // worst told twice, the lesser fault (table.go's own rule). Nothing is named back to the
      // daemon: a forget would let it send a second copy while the first is still held.
      await deps.sendReminder(
        text,
        (error) => {
          deps.log.warn(
            "legion: the host reports a sent card failed; it may keep the card for a later turn, and the plugin asks again",
            { error: messageFor(error) }
          );
          uncountReminder(after, before);
          if (reasked || generation !== sentAt) return;
          reasked = true;
          armReminder(lastText, deps.limits.reminderMs);
        },
        deliveryId
      );
    } catch (error) {
      await lost(error);
      return;
    }
    // The post-send timer, armed for a pending delivery's task on every host, and for every send
    // on a host that can keep a card with no turn (`retainsCards`, Oh My Pi): where no turn has
    // started with the card by the reminder's interval, whether the host stored it or dropped it,
    // the plugin asks again while idle (`askAgain`) and keeps `carrying`, so a turn that takes the
    // card later still names it as carried. Nothing is named back to the daemon: its hold stands
    // until a turn that names nothing ends. A turn that starts makes this timer stale.
    if (generation === sentAt && (deliveryId !== undefined || deps.retainsCards === true)) {
      deps.armTimer(() => {
        if (generation !== sentAt || turnRunning || reasked) return;
        if (deliveryId !== undefined && carrying?.id !== deliveryId) return;
        reasked = true;
        askAgain(lastText);
      }, deps.limits.reminderMs);
    }
    if (counted === undefined || !architectDue()) return;
    await tellArchitect(counted.work, counted.quiet);
  };

  /**
   * D4: what a due timer armed at `armedAt` does, for a phase worker and an architect alike, or
   * undefined where a turn has started or the generation has moved since: whatever happened
   * meanwhile owns the wake now. Every read awaits the daemon, so that guard is read again after
   * each. The role decides two things: what its owed check reads (`owedCheck`), and whether its
   * send is counted, with the architect notice that may follow (`counted`, a phase worker's).
   *
   * The owed check comes first, and with it the wait the daemon names as standing. A check whose
   * read failed (`UNREAD_CHECK`) retries (P2): the plugin keeps asking until the daemon answers,
   * where D3 of dispatch://INFRA-2746/artifact/plan-md cleared the wake and left the worker to the
   * daemon's silence sweep. A check that answers that a phase worker owes nothing asks again
   * (`ask`): a worker a merge forward holds owes nothing until the merge lands, and the landing
   * reaches it only as a message that may reach no turn. While a declared wait stands (P5) a
   * phase worker is sent only the correction of a tool call written as text (`quietReminderText`);
   * otherwise, and always for an architect, the wake clears, since the daemon ends the wait with a
   * prompt of its own. Else the timer reads the task the daemon records for the claim (`POST
   * /legion/v1/claims/task`, p-plugin-resend P1 and P4) and sends it after one lead line
   * (`recordedTaskText`): a worker that never received its task, or whose session lost it, is
   * given it again from the daemon's record, with no new attempt started, and an architect is
   * given an open acceptance's owner step, which the daemon's silence sweep told it again
   * (`ownerSilent` in `packages/daemon/internal/workflow/owner_acceptance.go`). Where the daemon
   * records no task, or the read fails, a phase worker is sent the owed reminder it was
   * (`reminderText`), counted, so the architect notice comes at the threshold as it did; an
   * architect asks again where no task is recorded, as one whose acceptance has not opened yet,
   * and retries where the read failed. So an empty answer never ends the asking while the agent
   * is between turns (R42 of dispatch://INFRA-3570).
   *
   * A phase worker the daemon says owes nothing still asks the task route, unless a declared wait
   * stands (P5: then it asks again later and reads nothing): a later delivery dropped to a
   * long-lived session leaves the claim behind the entry that delivery raised, which the owed
   * route reads as nothing owed while the claim holds the delivery unconfirmed, and the task route
   * answers such a pending delivery with its id (D3 of `claimTask` in
   * `packages/daemon/internal/api/claim_task.go`). That task is sent uncounted, since the owed
   * answer named no work; any other answer asks again.
   */
  const dueChoice = async (lastText: string, armedAt: number): Promise<DueChoice | undefined> => {
    // A turn the host prepares settles and arms its own timer, and a task sent now would reach
    // it a second time: nothing is read, and the plugin asks again later.
    if (deps.turnPending?.() === true) return ASK;
    const claim = deps.claim();
    const check = await owedCheck();
    if (generation !== armedAt || turnRunning) return undefined;
    if (claim === undefined || (!check.reminds && check.unread)) return RETRY;
    const counted = check.reminds && claim.role !== "architect" ? check : undefined;
    // No task is read while a declared wait stands (P5), whatever the owed answer: the daemon ends
    // the wait with a prompt of its own. A worker that owes its phase is sent only the correction
    // of a tool call written as text, and its timer is armed at the wait's wake; a wake that has
    // passed while the daemon still names the wait asks again, as its prompt may have been lost.
    if (waitStands()) {
      if (!check.reminds) return ASK;
      const correction = counted === undefined ? undefined : quietReminderText(lastText);
      if (correction !== undefined) return { kind: "send", text: correction, counted };
      const wake = counted === undefined ? undefined : waitWake();
      if (wake === undefined) return CLEAR;
      return wake === "passed" ? ASK : { kind: "wake", delayMs: wake };
    }
    // The one task read, for every role and owed answer. A pending delivery's task is handled
    // once, by `pendingChoice`, and the turn that carries its text names it to the daemon
    // (`inputStarted`).
    const answer = await readTaskOf(claim);
    if (answer?.deliveryId !== undefined) {
      return pendingChoice(answer.task, answer.deliveryId, counted, armedAt);
    }
    if (generation !== armedAt || turnRunning) return undefined;
    // A worker the daemon says owes nothing is sent only a pending delivery: it asks again.
    if (!check.reminds) return ASK;
    if (answer !== undefined && answer.task !== "") {
      return { kind: "send", text: recordedTaskText(answer.task), counted };
    }
    if (counted !== undefined) {
      return { kind: "send", text: reminderText(lastText, counted.work), counted };
    }
    return answer === undefined ? RETRY : ASK;
  };

  /**
   * D4: the one guard, and the one due path. A timer fires only while nothing has happened since
   * it was armed and no turn is running, and does what its role's reads decide (`dueChoice`).
   * `lastText` is what the agent said as the turn that armed it settled, which decides whether a
   * phase worker's reminder leads with the tool call written as text.
   *
   * A choice to clear sends nothing and arms nothing, and it clears the wake: it bumps
   * `generation`, so `phaseWake` answers `nextReminderAt: null`, and it asks the host to report
   * that (`wakeChanged`), as the host's own rules let it, since no turn starts whose settle would.
   * A choice to ask again sends nothing and arms the next timer at the reminder's interval with no
   * wake reported (`askAgain`), and asks the host to report that. A choice to retry sends nothing
   * either, but arms the next timer at the reminder's interval and asks the host to report that
   * wake. A choice to send is `send`'s. When a timer is armed does not change: a wake armed before
   * any answer was read stands until its timer fires and reads one.
   */
  const armReminder = (lastText: string, delayMs: number): void => {
    pendingContinuation = undefined;
    const armedAt = generation;
    armed = { at: now() + delayMs, generation: armedAt };
    deps.armTimer(async () => {
      if (generation !== armedAt || turnRunning) return;
      const choice = await dueChoice(lastText, armedAt);
      if (choice === undefined) return;
      if (choice.kind === "send") {
        await send(choice.text, choice.counted, lastText, choice.deliveryId);
        return;
      }
      if (choice.kind === "retry") armReminder(lastText, deps.limits.reminderMs);
      else if (choice.kind === "ask") askAgain(lastText);
      else if (choice.kind === "wake") armReminder(lastText, choice.delayMs);
      else generation += 1;
      deps.wakeChanged();
    }, delayMs);
  };

  /**
   * After an empty answer — a phase worker the daemon says owes nothing, an architect whose task
   * the daemon records none of — arms the next timer at the reminder's interval, so the plugin
   * keeps asking while its agent is between turns, and reports no wake (`phaseWake` answers
   * `nextReminderAt: null`). The timer is an ask, not a reminder due: a reported wake would
   * explain the agent's quiet to the daemon (`ReportExplainsQuiet` in
   * `packages/daemon/internal/workflow/effects.go`), so a worker nothing would remind, or an
   * architect owing no step yet, would drop from the silence rule that names a phase worker to the
   * controller's tick and tells a silent owner its step again (`SilentPhaseWorker`,
   * `tellSilentPhaseWorkers` in `packages/daemon/internal/daemon/silence.go`). With no wake the
   * daemon reads the claim as it read one whose timer cleared, and no idle release holds a pod for
   * it (`IdleHoldReminder` holds only a past-due wake).
   */
  const askAgain = (lastText: string): void => {
    armReminder(lastText, deps.limits.reminderMs);
    armed = undefined;
  };

  /**
   * The settle `settle` and `settleClosed` share: every outcome of a turn's end but the run's
   * first reminder is decided here in full, and that one is answered, as the text the owed check
   * found due, for the caller to give or to drop. Nothing here counts it, marks the run as
   * continued or arms a timer for it: `settle` does the first two once it hands the reminder to
   * the host, and `settleClosed`, which cannot hand it to anyone, arms a timer for it instead.
   */
  const settleTurn = async (turn: TurnEnd): Promise<string | undefined> => {
    turnRunning = false;
    pendingContinuation = undefined;
    generation += 1;
    if (turn.kind === "refused") {
      // The provider refused this turn, so the worker read nothing and said nothing: the state
      // stands, and this settle returns no continuation, because the host would turn it into
      // one more turn at once and the provider would refuse that one too. One timer is armed
      // all the same: the task the refused turn carried ended with it, and nothing else would
      // wake this worker, so a single transient refusal would leave its issue idle. What ends
      // the reminders is the daemon failing the claim, after which the owed check the timer
      // runs reads that the claim owes nothing and drops the reminder: the daemon judges a
      // reminder's own turn, which no prompt of its ran, from its turn-outcome report, as it
      // judges a prompt's turn from that prompt's result (dispatch://INFRA-4508), so a refusal
      // whose status cannot clear (a 4xx other than 401, 403, 408 and 429), and whose report
      // carries no `code: "cyber_policy"` (the daemon takes any other code as none), fails the
      // claim at once, and the next reminder is dropped. Any other refusal fails nothing, so the
      // reminders keep this pace for as long as the provider refuses. Among those is a report
      // that carries `code: "cyber_policy"` (Oh My Pi's own class for OpenAI's cyber-policy
      // refusal), whatever its status (`classifyProviderError` in the daemon's
      // `internal/supervise/providererror.go`): Oh My Pi keeps nothing of that refusal past the
      // request it answers (`RefusalWalk`, `packages/ai/src/refusal-walk.ts` at the pinned tag).
      // So is a report that carries no status and no code. The daemon sends the `provider-errors`
      // notice once when the worker's turns that ended in a provider error, reminders' and
      // prompts' alike, reach six in a row (`providerErrorRunReached` in the daemon says to whom).
      advance(turn);
      continued = false;
      if (stall.state !== "awaiting-update") {
        // The timer's own read decides a reminder, so this settle reads only a wait it knows:
        // that copy may name a wait the daemon has ended, as the prompt that a wait's time came
        // ends it, and this refused turn is then all that would have armed the next reminder.
        const check = standing === undefined ? undefined : await owedCheck();
        if (!check?.reminds || !check.quiet) armReminder("", deps.limits.reminderMs);
        else armForWait("");
      }
      return undefined;
    }
    // p-plugin-resend P4: an architect earns no continuation, since it owes no phase's work, and
    // each of its settles arms its timer, whose due path asks the daemon for the task it records
    // for the architect (`dueChoice`). The wait a `ready_for_update` answer created arms nothing,
    // as a phase worker's does. A refused turn's timer is the one the branch above armed.
    if (deps.claim()?.role === "architect") {
      continued = false;
      if (stall.state !== "awaiting-update") {
        armReminder(turn.lastAssistantText, deps.limits.reminderMs);
      }
      return undefined;
    }
    const text = turn.lastAssistantText;
    lastMessage = text.slice(0, LAST_MESSAGE_LIMIT);
    const before = stall.count;
    let remind = advance(turn);
    // Every outcome but the continuation ends the run here, so the next one may continue again.

    if (stall.state === "awaiting-update") return undefined;
    // Read only for a reminder due now or a known declaration. A delayed reminder checks when
    // its timer fires, so arming one neither duplicates that read nor delays the activity report.
    const check =
      standing === undefined && (!remind || before !== 0 || continued)
        ? undefined
        : await owedCheck();
    if (check?.reminds && check.quiet) {
      if (quietReminderText(text) === undefined) {
        continued = false;
        armForWait(text);
        return undefined;
      }
      remind = true;
    }
    // Neither wait earns a reminder now. The wait a `ready_for_update` answer created is the
    // daemon's to end, so nothing is armed in it: the round replaces the pod, and the task it
    // held behind the round reaches the worker in the process that comes back on the new pod,
    // while a reminder steered in meanwhile starts a turn of work the replacement throws away,
    // and before the round's bound a running turn holds that replacement back (`awaiting-update`
    // in `./phase-stall`). The machine sends no reminder into a quiet wait either, so the timer
    // carries the one this settling message earned, for when the wait has been long enough.
    if (!remind) {
      continued = false;
      if (stall.state === "waiting") armReminder(text, deps.limits.reminderMs);
      return undefined;
    }
    // The continuation is the first reminder of a run and the only one of it: the worker has
    // been reminded already (`before`) or has had this run's continuation (`continued`), and
    // the reminder comes from a timer instead. The run then settles, the daemon sees the turn
    // end, and the next reminder comes with its delay.
    if (before !== 0 || continued) {
      continued = false;
      armReminder(text, deps.limits.reminderMs);
      return undefined;
    }
    // The same owed read decides the reminder text and the architect notice's cause. A read that
    // failed decided nothing, so the reminder it would have given comes from a timer at the
    // reminder's interval, whose own read decides it again (p-plugin-resend P2). An answer that
    // the claim owes nothing sends nothing now, and its timer asks again (`askAgain`), as a due
    // timer's does.
    if (check === undefined || !check.reminds) {
      continued = false;
      if (check?.unread) armReminder(text, deps.limits.reminderMs);
      else askAgain(text);
      return undefined;
    }
    return check.quiet ? quietReminderText(text) : reminderText(text, check.work);
  };

  return {
    restore: (entry) => {
      stall =
        entry === undefined
          ? { state: "active", count: 0 }
          : { state: entry.state, count: entry.count };
      // The run of reminders the restored count belongs to keeps its notice: a relaunch mid-run
      // neither repeats one the listener accepted nor mints a second key for one it refused. No
      // record holds `awaiting-update` (`recordedPhaseStall`): the relaunch this session resumed
      // on is the update round ending, so a restored `waiting` is a quiet wait the reminder ends.
      reported = entry?.reported ?? false;
      reportKey = entry?.reportKey;
      lastMessage = entry?.lastMessage ?? "";
      standing = entry?.waitId;
      unsent = entry?.unsentNews ?? [];
      recorded = JSON.stringify(entryOf());
    },
    armResumeReminder: async () => {
      const startedAt = generation;
      // A wait this process restored or declared is its copy of the daemon's, which may have
      // ended while the process was away, so only the daemon's answer keeps the timer off. With
      // no wait known, the timer's own read is the only one, and any kept news goes now: where
      // that read names a standing wait the process holds no copy of, a declaration whose answer
      // was lost, the timer sends nothing into it (`quietReminderText` of no reply is none).
      let quiet = false;
      if (standing === undefined) await sendNews();
      else {
        const check = await owedCheck();
        quiet = check.reminds && check.quiet;
      }
      if (startedAt !== generation || turnRunning) return;
      if (quiet) {
        armForWait("");
        return;
      }
      armReminder("", deps.limits.resumeMs);
    },
    turnStarted: () => {
      generation += 1;
      turnRunning = true;
      // A card the host showed while no turn ran is taken by the turn that starts now.
      if (carrying?.seen === true) {
        const id = carrying.id;
        carrying = undefined;
        turnCarries = id;
        void tellAnswer("carried", id);
      }
    },
    apply: (input) => {
      advance(input);
    },
    news: async (deliveryKey) => {
      advance({ kind: "inbound" });
      const waitId = standing;
      if (waitId === undefined || answered.has(waitId)) return;
      if (
        !unsent.some((report) => report.waitId === waitId && report.deliveryKey === deliveryKey)
      ) {
        unsent = [...unsent, { waitId, ...(deliveryKey === undefined ? {} : { deliveryKey }) }];
        writeEntry();
      }
      await sendNews();
    },
    waitDeclared: (id) => {
      declarations += 1;
      standing = id;
      answered.clear();
      unsent = unsent.filter((report) => report.waitId === id);
      generation += 1;
      writeEntry();
    },
    inputStarted: async (text) => {
      if (carrying === undefined || carrying.text !== text) return;
      // The card's text with no turn running: the host kept it for a later turn, whose start
      // names it (`turnStarted`); nothing is said now, since no turn may ever start with it.
      if (!turnRunning) {
        carrying = { ...carrying, seen: true };
        return;
      }
      const id = carrying.id;
      carrying = undefined;
      turnCarries = id;
      await tellAnswer("carried", id);
    },
    turnCarried: () => {
      const taken = turnCarries;
      turnCarries = undefined;
      return taken;
    },
    settle: async (turn) => {
      const reminder = await settleTurn(turn);
      if (reminder === undefined) return undefined;
      const uncounted = stall;
      advance({ kind: "reminded" });
      generation += 1;
      continued = true;
      // `settleTurn` answers a reminder only for a turn that is not refused.
      const lastText = turn.kind === "refused" ? "" : turn.lastAssistantText;
      pendingContinuation = { generation, lastText, uncounted, counted: stall };
      return reminder;
    },
    continuationDropped: () => {
      const pending = pendingContinuation;
      pendingContinuation = undefined;
      if (pending === undefined || pending.generation !== generation) return false;
      uncountReminder(pending.counted, pending.uncounted);
      continued = false;
      armReminder(pending.lastText, deps.limits.reminderMs);
      return true;
    },
    settleClosed: async (turn) => {
      if ((await settleTurn(turn)) === undefined) return false;
      // `settleTurn` answers a reminder only for a turn that is not refused.
      armReminder(turn.kind === "refused" ? "" : turn.lastAssistantText, deps.limits.reminderMs);
      return true;
    },
    sessionChanged: () => {
      generation += 1;
      // A card the old session held goes into no turn of the new one.
      carrying = undefined;
      turnCarries = undefined;
    },
    phaseWake: () => {
      if (armed === undefined || armed.generation !== generation) {
        return { nextReminderAt: null };
      }
      return { nextReminderAt: new Date(armed.at).toISOString() };
    },
  };
}
