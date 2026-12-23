import { lastCustomEntry } from "./custom-entry";
import { LOCAL_ENVOY_NOTICE } from "./envoy-notice";

/**
 * The phase-stall check (LEGION-208 Stage 4b, task 4b.15; made endless by INFRA-220). A phase
 * worker whose turn ends with work it owes still undone, without the `legion` tool's
 * `handoff_complete` having succeeded, would otherwise sit idle while nothing wakes anyone: in
 * Stage 3 at 1ee62d31 the round-2 implementer wrote its final `legion handoff complete` as text
 * instead of a tool call, so it never ran, and two trees later waited six hours each on a worker
 * that had had its one follow-up. So the worker is reminded at the end of every turn for as long
 * as the daemon answers that its claim owes work (`POST /legion/v1/claims/owed`), except in the
 * one state the daemon itself ends: the wait a `ready_for_update` answer creates
 * (`awaiting-update`), where the daemon is what wakes the worker rather than a reminder.
 * `extensions/legion.ts` feeds this state machine from the session's own hooks and
 * `src/phase-reminder.ts` delivers each reminder: the first of a run from `session_stop`, Oh My
 * Pi's hook for a top-level run about to settle, which the host turns into one more turn in the
 * same session, and every one after it from a timer, so the run settles and the daemon sees the
 * turn end. When `LEGION_STALL_ARCHITECT_AFTER` reminders in a row change nothing, the session
 * tells the architect over Envoy.
 *
 * The machine keeps the reminder's rhythm and nothing of the issue's phase: whether
 * a settle is reminded at all is the daemon's answer alone, asked at that settle. A process that
 * restarts, or a pod that is replaced, therefore changes nothing about whether a role is
 * reminded: it holds no state a restart could reset, and an inbound message moves the rhythm and
 * nothing else, so the daemon's own update message reaching a role whose phase has finished
 * reminds it of nothing (dispatch://INFRA-2746).
 */

/** Where the reminder's rhythm stands:
 * - `active`: a turn that settles now earns a reminder, if the daemon answers that the claim
 *   owes work;
 * - `waiting`: the worker's turn ended with background work of its own still running, which buys
 *   a quiet wait of the reminder's own interval (`LEGION_STALL_REMINDER_MS`) before the next
 *   reminder, unless that work's result starts a turn first;
 * - `awaiting-update`: the worker has answered the daemon's update message (`ready_for_update`),
 *   so it is to start nothing until the daemon comes back to it. This wait earns no reminder and
 *   no wait of any length, because the daemon is what wakes the worker: a round, once opened,
 *   ends only by replacing its pod or because that pod is gone, so the process is replaced and the
 *   session comes back on the new pod with the task the round held behind it (`endPodUpdate` in
 *   `packages/daemon/internal/supervise/table.go`). That task arrives as the daemon's own prompt,
 *   which is an inbound message and makes the rhythm `active` again. A reminder steered into
 *   this wait would instead start a turn of work the replacement throws away, and before the
 *   round's bound a turn in progress holds that replacement back (INFRA-484).
 * The reminding never stops where a reminder is the worker's only wake: one that changes nothing
 * is followed by another, for as long as the daemon answers that the work is owed. */
export type PhaseStall = "active" | "waiting" | "awaiting-update";

/** The state and how many reminders the worker has done nothing about: `count` climbs by one on
 * every reminder the host actually put in front of the worker and drops to 0 as soon as the worker,
 * or the daemon, does anything at all. */
export interface PhaseStallState {
  readonly state: PhaseStall;
  readonly count: number;
}

export type PhaseStallInput =
  /** A message arrived from outside the session (`isInbound`): the daemon's task, an Envoy
   * delivery, a person's direct message. It says nothing of what the claim owes, which is the
   * daemon's answer at the next settle; it is something happening, so the count starts again. */
  | { readonly kind: "inbound" }
  /** The `legion` tool's `ready_for_update` returned without throwing: the worker has pushed
   * what it wants kept and answered the daemon's update message on its pod (INFRA-484). */
  | { readonly kind: "update-answered" }
  /** The settling assistant message ran at least one real tool call (`assistantRanTool`). */
  | { readonly kind: "tool-call" }
  | {
      readonly kind: "settle";
      readonly lastAssistantText: string;
      /**
       * The session ends this turn with background work of its own still running, which will wake
       * it when it finishes. Only a host whose turn can end that way sets it: Oh My
       * Pi holds `session_stop` back until its own async jobs are idle, so its settle never has
       * any, while Claude Code's `Stop` hook fires with the running tasks in its payload
       * (`background_tasks`, measured on 2.1.310).
       */
      readonly backgroundWork?: boolean | undefined;
    }
  /** The turn ended because the provider refused it, not because the worker had finished saying
   * something: `message` is the provider's own words for the refusal (Oh My Pi's `errorMessage`
   * beside an `error` stop, Claude Code's `StopFailure` error text). The worker never read the
   * last reminder, so this earns no reminder of its own: the runner waits out its delay and
   * reminds once (`src/phase-reminder.ts`). */
  | { readonly kind: "refused"; readonly message: string }
  /** The host has just delivered a reminder to the worker. */
  | { readonly kind: "reminded" };

/** How one turn ended, which is the whole of what the host classifies for `PhaseReminder.settle`:
 * the worker's own settling words, or the provider's refusal of the turn. */
export type TurnEnd = Extract<PhaseStallInput, { kind: "settle" | "refused" }>;

export interface PhaseStallStep {
  readonly state: PhaseStallState;
  /** The settle has earned a reminder now, which goes out if the daemon answers that the claim
   * owes work (`src/phase-reminder.ts`). */
  readonly remind?: true;
}

/** The custom transcript entry (`pi.appendEntry`) holding the state after each change, so a worker
 * the daemon relaunches with `--resume` restores it from its branch. */
export const PHASE_STALL_ENTRY = "legion-phase-stall";

/** The opening of a tool call written as text in the Anthropic invoke markup, with or without a
 * namespace prefix: the shape the Stage 3 model emitted in place of a `tool_use` block. */
const TOOL_CALL_SHAPED = /<(?:[\w-]+:)?(?:function_calls\b|invoke\s+name\s*=|parameter\s+name\s*=)/;

/** What a worker whose turn ended with `work` owed is told, `work` being the daemon's own name for
 * it (`LegionOwed.work`: "the testing phase of LEGION-208", "the production check of
 * LEGION-208", "the retro after the close of LEGION-208"). It is sent only to a role whose answer
 * says that it owes `work` (`src/phase-reminder.ts`): an answer that the claim owes nothing, and a
 * read that fails (`UNREAD_CHECK`), send no reminder. So every sentence of it is true of a role
 * that owes work.
 *
 * Each kind of work is finished by the `legion` tool's `handoff_complete`, and the four sentences
 * on a refusal cover a phase and a check. A phase's completion is refused
 * `HANDOFF_NOT_CURRENT_PHASE` when the role no longer works that phase
 * (`packages/daemon/internal/api/handoff.go`), and `HANDOFF_NOT_CURRENT_STEP` when it is not of
 * its task's own current run at the step the task stands at (the workflow core's rule 9a,
 * `packages/daemon/internal/core/workflow/doc.go`). Neither moves anything, and the daemon sends
 * any next task itself, so the role does nothing more for that work.
 *
 * A report on a production check is refused `CHECK_NOT_OPEN` with one of two answers, and neither
 * moves anything. The route gives them (`checkReport`, `packages/daemon/internal/api/handoff.go`),
 * and so does the engine when the check changes between the route's read and the fact's
 * transaction (`checkReported`, `packages/daemon/internal/workflow/check.go`). The two word each
 * answer differently, so the reminder keys each instruction on what the answer means, not on its
 * words. The first answer says that the issue has no open production check: no check is left to
 * report on. The second names an open check that opened at another time than the report's
 * `check_opened_at` (a check that a later merge opened, or a time no check opened at), and names
 * that check's current look. That check still takes a report made from the task of its current
 * look.
 *
 * A report is refused `CHECK_LOOK_NOT_OPEN` when the look id it gives is not the id of the check's
 * current look (`checkReport` and `namesCurrentLook`, `packages/daemon/internal/api/handoff.go`):
 * a later look, or the check of a later merge, replaced the look of that id, the boot gave the look
 * a new id and a new task, or no look has that id, as with a mistyped id, while the check is still
 * open. How the look ended is no cause: a report of a look whose bound ended still counts until a
 * later look replaces it (`checkReported`, `packages/daemon/internal/workflow/check.go`).
 * The refusal moves nothing, and its answer names the current look. A task of that look whose
 * look id is the one the report gave is one the boot replaced, so only a task of that look with
 * another id can make the report count.
 *
 * The report of the retro Legion runs after a close is refused `RETRO_NOT_OPEN` once its bound or
 * a todo has ended that retro (`retroReport`, `packages/daemon/internal/api/handoff.go`), and the
 * owed answer then says that the claim owes nothing (`owedBy`), so no reminder comes after that
 * refusal.
 *
 * `HANDOFF_ALREADY_RECORDED` answers a completion or a report under a key the daemon has already
 * processed (`if result.Duplicate`, `packages/daemon/internal/api/handoff.go`). For a phase's
 * completion, the daemon keeps one the workflow refused marked as processed (`ApplyFact`,
 * `packages/daemon/internal/intake/facts.go`), except a refusal of a kind `Result.Unspent` names,
 * which leaves the key unmarked so that a retry is judged again. So a retry of any other refusal
 * under the same key gets this answer while no completion is recorded and the phase stays owed.
 * The reminder comes only while the daemon's record holds the work owed, so in a reminded turn
 * this answer to a phase's completion always means that case, and doing nothing more would leave
 * the phase owed for ever. `ApplyFact` forgets a refused report on a production check (its
 * `(report && result.Refusal != nil) || result.Unspent` line), so for a check's report this answer
 * means that the report on that look was taken. A taken report ends the look (`checkReported`,
 * `packages/daemon/internal/workflow/check.go`), and the owed answer then says that the claim owes
 * nothing (`owedBy`, `packages/daemon/internal/api/owed.go`), so "while this reminder still comes"
 * does not occur for a check. Nor does it for the report of the retro after a close: a refusal of
 * it keeps nothing under its key (`retroReport`, and the workflow's `retroReported` leaves its
 * event unspent), and a taken one ends the retro, after which the owed answer says that the claim
 * owes nothing.
 *
 * A completion's key holds the phase entry, the commit and the verdict (`eventID` in
 * `answerCompletion`) and no report, so a completion sent again at the same commit is the same
 * key whatever report it carries. Where the daemon took that completion, Dispatch keeps the first
 * report under the key, another report is refused `HANDOFF_RETRY_CHANGED` and the same report is
 * answered `HANDOFF_ALREADY_RECORDED`. Where it refused the completion and spent the key, no record
 * holds the key, so any report is answered `HANDOFF_ALREADY_RECORDED` (daemon API contract entry
 * `20261220094954`). No new report makes a new key, so the reminder's last instruction tells
 * every role to tell its architect. A call that carries no report has a commit in its key too
 * (retro, the merger), a look
 * and its verdict (a check's report, `eventID` in `checkReport`), or the issue and its run (the
 * report of the retro after a close). That instruction rests on the key and on the cases above,
 * not on a kept refusal of a check's report: for a step's completion it follows a kept refusal of
 * that completion, and for a check's report and the retro after a close the case does not occur
 * (dispatch://INFRA-2746 R4).
 *
 * The opening names the work, and the last sentence is the needle the live proof matches
 * (`scripts/e2e/lib/claude-transcript.sh`): keep both word for word. A worker that waits declares
 * its wait once with `declare_wait`, which quiets this reminder while the wait stands
 * (`src/phase-reminder.ts`). This is the one copy, read by both hosts: the Claude Code
 * bridge kept its own (`packages/daemon/internal/claudebridge/stall.go`, deleted with INFRA-220)
 * until the bridge became pure transport. */
export function owedReminder(work: string): string {
  return (
    `Your turn ended with ${work} still owed: the Legion daemon's record holds it open for your ` +
    "role. If that work is done, call the `legion` tool now with op `handoff_complete` and the " +
    "fields your role's instructions give. If you are waiting on something (CI, a review, a " +
    "person), call the `legion` tool once with op `declare_wait`, naming what you wait on in " +
    "`waiting_on` and when to look again in `wake_at`: the wait ends at that time or when new " +
    "work comes, and this reminder does not come while it stands. If the daemon refuses your " +
    "`handoff_complete` `HANDOFF_NOT_CURRENT_PHASE` or `HANDOFF_NOT_CURRENT_STEP`, do nothing more for that work: the daemon " +
    "sends you any next task itself. If it refuses your check report `CHECK_NOT_OPEN`, read its " +
    "answer: when the answer says that the issue has no open production check, do nothing more " +
    "for that report, and when the answer names an open check that opened at another time than " +
    "the `check_opened_at` you gave, report again with `check_opened_at` and `look_id` from your " +
    "newest task of that check's current look, which the answer names, or, if you hold no task " +
    "of that look, do nothing more for that report, since the daemon sends you any next task of " +
    "the check itself. If it refuses your " +
    "check report `CHECK_LOOK_NOT_OPEN`, the `look_id` you gave is not the id of the current " +
    "look: if your newest task of that check's current look, which the answer names, gives a " +
    "`look_id` other than the one you gave, report again with `check_opened_at` and `look_id` " +
    "from that task, and otherwise do nothing more for that report, since the daemon sends you " +
    "any next task of the check itself. If it answers `HANDOFF_ALREADY_RECORDED` while this " +
    "reminder still comes, it keeps the refusal of an earlier completion at the same commit and " +
    "took none: read your record with the `legion` tool's `read_record` and the refusal your " +
    "first completion got, and tell your architect. This reminder repeats at the end of every " +
    "turn for as long as the daemon's record holds that work open."
  );
}

const TEXT_TOOL_CALL =
  "Your last message holds a tool call written as text, so it did not run: make it a real tool call. ";

/** The reminder a settling message earns: `owedReminder` for the `work` the daemon answered the
 * claim owes, which is the only answer a reminder is sent on (`UNREAD_CHECK` in
 * `src/phase-reminder.ts`). It is led by `TEXT_TOOL_CALL` when that message holds a tool call
 * written as text, which is the step the worker failed to take. A reminder no settling message
 * decided (the resume timer's) passes `""` for the text. */
export function reminderText(lastAssistantText: string, work: string): string {
  const reminder = owedReminder(work);
  return TOOL_CALL_SHAPED.test(lastAssistantText) ? TEXT_TOOL_CALL + reminder : reminder;
}

/** A text-shaped call still needs correction during a declared wait, without a completion ask. */
export function quietReminderText(lastAssistantText: string): string | undefined {
  return TOOL_CALL_SHAPED.test(lastAssistantText) ? TEXT_TOOL_CALL.trimEnd() : undefined;
}

/**
 * The next state, and whether the settle has earned a reminder. The count moves only on
 * `reminded`, which the host applies once it has actually put the reminder in front of the worker,
 * so a reminder dropped because a task arrived first counts for nothing; `settle` never changes it.
 * `reminded` from either wait goes back to `active`, because the wait is over, and a settle in
 * either earns no reminder: the reminding is what ends one of them and the daemon the other.
 */
export function stepPhaseStall(state: PhaseStallState, input: PhaseStallInput): PhaseStallStep {
  switch (input.kind) {
    case "inbound":
      // A delivery may be what the worker waited on, and the daemon's task is what ends the
      // update wait: either way something happened, and the count starts again.
      return { state: { state: "active", count: 0 } };
    case "update-answered":
      // The worker has answered the update message and is to start nothing until the daemon comes
      // back to it, so a turn ending now has earned no reminder: a reminder here would continue
      // that turn in the same run, with work a replacement would throw away and no new turn for
      // the daemon to see. The wait this begins is the daemon's to end, never a timer's.
      return { state: { state: "awaiting-update", count: 0 } };
    case "tool-call":
      // The worker is working, whatever it is working on: nothing is unanswered any more.
      return { state: { state: state.state, count: 0 } };
    case "refused":
      // The provider, not the worker, ended this turn: nothing was read and nothing was said, so
      // the count stands where the last real turn left it and the settling itself earns no
      // reminder. Reminding such a session at once only buys another refusal, which is what left
      // the implementer of dispatch://INFRA-264 reminded for ever; the runner arms a delayed one
      // instead, and a claim the daemon has failed by then is reminded of nothing. The daemon
      // fails one at once for a refusal whose status cannot clear, of a prompt's turn or of a
      // reminder's own (which it judges from the turn-outcome report, since no prompt ran it),
      // unless Oh My Pi classes the refusal as OpenAI's `cyber_policy`, which fails nothing
      // whatever the status, since Oh My Pi keeps nothing of it past the request it answers
      // (`classifyProviderError` in the daemon's supervise package), and never for any other
      // refusal, however long the run: at six in a row the daemon sends the `provider-errors`
      // notice once (dispatch://INFRA-4508; `providerErrorRunReached` in the daemon says to whom).
      return { state };
    case "reminded":
      return { state: { state: "active", count: state.count + 1 } };
    case "settle": {
      // Either wait stands as it is until whatever ends that wait ends it.
      if (state.state !== "active") return { state };
      // A worker waiting on its own background job is not stalled: the job's own result starts
      // the next turn. Its quiet wait is bounded by the reminder's own interval, so a job that
      // never finishes meets a reminder rather than none.
      if (input.backgroundWork === true) {
        return { state: { state: "waiting", count: state.count } };
      }
      return { state, remind: true };
    }
  }
}

/** Whether an arriving message came from outside the session. The daemon delivers its task as the
 * RPC `prompt`, which Oh My Pi records as a user message; an Envoy delivery arrives as an
 * `envoy-message` custom message. A person's direct message from Dispatch that the Envoy extension
 * sent in as the user's own turn is a user message as well, or for a `/skill:` the host's
 * `skill-prompt` custom message, which `extensions/legion.ts` recognises before asking this
 * (`matchInjectedUserTurn`). Anything else (the host's own continuations, this check's reminder
 * among them, the Envoy extension's own notices and its wake for cards the host folded with no
 * turn, both carrying `LOCAL_ENVOY_NOTICE`, tool results, the model's replies) is not.
 * A reminder the plugin sends through `pi.sendMessage` carries its own custom type for that reason:
 * a `role: "user"` message or an `envoy-message` would make the reminder reset its own count. */
export function isInbound(message: unknown): boolean {
  if (typeof message !== "object" || message === null || !("role" in message)) return false;
  if (message.role === "user") return true;
  return (
    message.role === "custom" &&
    "customType" in message &&
    message.customType === "envoy-message" &&
    !(
      "details" in message &&
      typeof message.details === "object" &&
      message.details !== null &&
      "localNotice" in message.details &&
      message.details.localNotice === LOCAL_ENVOY_NOTICE.localNotice
    )
  );
}

/** The text blocks of an assistant message, joined; empty for anything else. A text block is
 * `{ type: "text", text }` on both hosts' shapes: Oh My Pi's own message model, which `message_end`
 * and `session_stop` hand the plugin (`packages/pi-shared/src/agent-stream.ts` reads it the same
 * way), and Claude Code's, whose `Stop` hook hands its host the last message as a string, so that
 * host never comes here. */
export function assistantText(message: unknown): string {
  if (typeof message !== "object" || message === null) return "";
  if (!("role" in message) || message.role !== "assistant" || !("content" in message)) return "";
  if (!Array.isArray(message.content)) return "";
  return message.content
    .map((block: unknown) =>
      typeof block === "object" &&
      block !== null &&
      "type" in block &&
      block.type === "text" &&
      "text" in block &&
      typeof block.text === "string"
        ? block.text
        : ""
    )
    .join("\n");
}

/** Whether a settled assistant message ran at least one real tool call: its `content` holds a
 * tool-call block. The plugin reads this from the host's `message_end`, which is where a settled
 * message is: the `tool_call` handler it registers for the stall watch (INFRA-1274) records one
 * call's arguments and returns, and says nothing about whether the turn that call belongs to
 * settled. Neither handler blocks or shapes a call the worker makes.
 *
 * Two block names are accepted because the hosts disagree on it: Oh My Pi's `message_end` hands a
 * `toolCall` block (`{ type: "toolCall", id, name, arguments }`, the shape
 * `packages/pi-shared/src/agent-stream.ts` reads), and Claude Code names the same thing `tool_use`
 * (its stream-json, which `packages/daemon/internal/claudebridge/bridge.go` reads). Matching only
 * `tool_use` once left a working Oh My Pi worker reported to its architect as stalled. */
export function assistantRanTool(message: unknown): boolean {
  if (typeof message !== "object" || message === null) return false;
  if (!("role" in message) || message.role !== "assistant" || !("content" in message)) return false;
  if (!Array.isArray(message.content)) return false;
  return message.content.some(
    (block: unknown) =>
      typeof block === "object" &&
      block !== null &&
      "type" in block &&
      (block.type === "toolCall" || block.type === "tool_use")
  );
}

/** The provider's refusal of the turn an assistant message ended, or undefined when that message
 * is not one: Oh My Pi stops such a reply with `error` and words it in `errorMessage`
 * (`AssistantMessage` in `packages/ai/src/types.ts` of cybermonklabs/oh-my-pi). A refusal the
 * host could not word still has to read as a refusal, so the stop reason alone stands in for the
 * words. Claude Code never comes here: its own `StopFailure`
 * hook is what says a turn ended on an API error, and hands the error text with it. */
export function assistantRefusal(message: unknown): string | undefined {
  if (typeof message !== "object" || message === null) return undefined;
  if (!("stopReason" in message) || message.stopReason !== "error") return undefined;
  const worded =
    "errorMessage" in message && typeof message.errorMessage === "string"
      ? message.errorMessage
      : "";
  return worded === "" ? "error" : worded;
}

/** How the turn one Oh My Pi settling message ended, as the machine takes it: the provider's
 * refusal when it refused the turn, and otherwise what the worker said. One classification, so a
 * refused turn is an input of the machine rather than a check on its answer. */
export function turnEndOf(message: unknown): TurnEnd {
  const refusal = assistantRefusal(message);
  return refusal === undefined
    ? { kind: "settle", lastAssistantText: assistantText(message) }
    : { kind: "refused", message: refusal };
}

/** The states a record holds: the rhythm's, and nothing of the issue's phase, which is the
 * daemon's to answer. The wait a `ready_for_update` answer creates is not one of them: a record is
 * read only by the process a relaunch starts, and that relaunch is the round the wait belonged to
 * ending, so the wait is over before anything restores it. It is recorded as the `waiting` it is a
 * kind of, which a restored session times out as it always did. */
export type RecordedPhaseStall = Exclude<PhaseStall, "awaiting-update">;

/** The state as a record holds it (`RecordedPhaseStall`). */
export function recordedPhaseStall(state: PhaseStall): RecordedPhaseStall {
  return state === "awaiting-update" ? "waiting" : state;
}

/** The state one recorded entry holds, or undefined when it holds none this build understands.
 * `open` and `closed` are the release before INFRA-3136, which kept a model of the phase: both
 * read as the rhythm's `active` with their count, since whether anything is owed is the daemon's
 * answer now, and a `closed` record resumed on is reminded only if the daemon says the claim owes
 * work. `quiet` and `text-call` are the build before that: both mean nothing has been reminded
 * yet, so a session resumed on one is `active` with no reminders counted. */
function phaseStallFrom(
  data: object
): { readonly state: RecordedPhaseStall; readonly count: number } | undefined {
  if (!("state" in data) || typeof data.state !== "string") return undefined;
  const recorded = "count" in data ? data.count : undefined;
  const count =
    typeof recorded === "number" && Number.isInteger(recorded) && recorded >= 0 ? recorded : 0;
  switch (data.state) {
    case "active":
    case "waiting":
      return { state: data.state, count };
    case "open":
    case "closed":
      return { state: "active", count };
    case "quiet":
    case "text-call":
      return { state: "active", count: 0 };
    default:
      return undefined;
  }
}

/** The data of the branch's last entry this build understands, or undefined when it holds none:
 * the one place the restore reads, so the state and the plugin's own report fields come from one
 * entry rather than two scans that could disagree. */
function lastPhaseStallData(branch: readonly unknown[]): object | undefined {
  return lastCustomEntry(branch, PHASE_STALL_ENTRY, (data) =>
    phaseStallFrom(data) === undefined ? undefined : data
  );
}

/** The head of the worker's last message the architect notice quotes, and so all of it the record
 * keeps: a file and a transcript written on every settle hold no more than the notice can use. */
export const LAST_MESSAGE_LIMIT = 500;

export interface WaitNewsReport {
  readonly waitId: string;
  readonly deliveryKey?: string;
}

/** What one recorded entry carries. The machine never reads `reported`, `reportKey` and
 * `lastMessage`, and each host persists them its own way — the Oh My Pi transcript entry, the
 * Claude Code state file — but they ride the same record, so a relaunch mid-run neither repeats an
 * accepted notice, nor loses the key a refused one is retried under, nor sends one that has
 * forgotten what the worker last said. */
export interface PhaseStallEntry {
  readonly state: RecordedPhaseStall;
  readonly count: number;
  readonly reported: boolean;
  readonly reportKey?: string;
  /** Earliest epoch-millisecond timestamp at which `reportKey` may be published again after an
   * HTTP 429 `Retry-After` refusal. Belongs to `reportKey`; absent for other records and legacy
   * entries. */
  readonly reportNotBefore?: number;
  /** The head (`LAST_MESSAGE_LIMIT`) of what the worker said as its last turn settled; absent
   * while it has said nothing, and in a record an earlier build wrote. */
  readonly lastMessage?: string;
  readonly waitId?: string;
  readonly unsentNews?: readonly WaitNewsReport[];
}

/** Whether the architect has already been told about the run of reminders one record belongs to,
 * the idempotency key that notice was sent under, and any keyed not-before timestamp. */
function phaseStallReportFrom(data: object): {
  readonly reported: boolean;
  readonly reportKey: string | undefined;
  readonly reportNotBefore: number | undefined;
} {
  const reported = "reported" in data && data.reported === true;
  const key =
    "reportKey" in data && typeof data.reportKey === "string" ? data.reportKey : undefined;
  const rawNotBefore = "reportNotBefore" in data ? data.reportNotBefore : undefined;
  const reportNotBefore =
    key !== undefined &&
    typeof rawNotBefore === "number" &&
    Number.isFinite(rawNotBefore) &&
    rawNotBefore > 0
      ? rawNotBefore
      : undefined;
  return { reported, reportKey: key, reportNotBefore };
}

/** The record one entry's data holds, or undefined when it holds no state this build understands.
 * The one assembly of a restored record: the Oh My Pi transcript entry reaches it through
 * `restorePhaseStallEntry` and the Claude Code state file through `readPhaseStallRecord`
 * (`packages/claude-envoy/src/legion-phase-hook.ts`), so no host assembles its own. */
export function phaseStallEntryFrom(data: object | undefined): PhaseStallEntry | undefined {
  if (data === undefined) return undefined;
  const stall = phaseStallFrom(data);
  if (stall === undefined) return undefined;
  const report = phaseStallReportFrom(data);
  const lastMessage =
    "lastMessage" in data && typeof data.lastMessage === "string"
      ? data.lastMessage.slice(0, LAST_MESSAGE_LIMIT)
      : "";
  const waitId =
    "waitId" in data && typeof data.waitId === "string" && data.waitId !== ""
      ? data.waitId
      : undefined;
  const unsentNews: WaitNewsReport[] = [];
  if ("unsentNews" in data && Array.isArray(data.unsentNews)) {
    for (const report of data.unsentNews) {
      if (
        typeof report !== "object" ||
        report === null ||
        !("waitId" in report) ||
        typeof report.waitId !== "string" ||
        report.waitId === ""
      )
        continue;
      const deliveryKey =
        "deliveryKey" in report && typeof report.deliveryKey === "string"
          ? report.deliveryKey
          : undefined;
      unsentNews.push({
        waitId: report.waitId,
        ...(deliveryKey === undefined ? {} : { deliveryKey }),
      });
    }
  }
  return {
    state: stall.state,
    count: stall.count,
    reported: report.reported,
    ...(report.reportKey === undefined ? {} : { reportKey: report.reportKey }),
    ...(report.reportNotBefore === undefined ? {} : { reportNotBefore: report.reportNotBefore }),
    ...(lastMessage === "" ? {} : { lastMessage }),
    ...(waitId === undefined ? {} : { waitId }),
    ...(unsentNews.length === 0 ? {} : { unsentNews }),
  };
}

/** The record the branch's last phase-stall entry holds, or undefined when it holds none (a fresh
 * session, which starts `active` with no reminders counted). */
export function restorePhaseStallEntry(branch: readonly unknown[]): PhaseStallEntry | undefined {
  return phaseStallEntryFrom(lastPhaseStallData(branch));
}
