/** The attempt owner's states, including compound states that distinguish a race's outcome. */
export const ATTEMPT_STATES = {
  reserved: "The handled marker and reservation are saved, with no accept open in this process.",
  "accept-open": "This process has an accept POST in flight.",
  accepted: "Dispatch holds this session's acceptance, with no confirmed native write.",
  written: "The native transcript write is confirmed.",
  answered: "A stored reply, host failure or withdrawal settled the attempt at Dispatch.",
  refused:
    "A definite refusal retired the reservation while the handled marker preserves the card boundary.",
  "frame-accept-open": "A frame holds the attempt owner while its accept is open.",
  "accept-open-then-lost": "The accept was open and then ended without a definite answer.",
  "stop-answer": "The Stop is waiting to answer with its recorded withdrawals.",
  "stop-withdrawals": "One Stop is saving its withdrawals together.",
  "pi-withdrawn-recorded": "Oh My Pi has saved the withdrawal of the Send.",
  "pi-handed-accepted": "Oh My Pi has already accepted the handed Send.",
  "frame-handoff-queued-or-writing": "A frame owns the handoff while queued or awaiting its write.",
  "frame-handoff": "A frame owns the attempt's handoff.",
  "pass-refusal-in-flight": "A recovery pass has a refusal post in flight.",
  "frame-refusal-in-flight": "A frame has a refusal post in flight.",
  "recovery-holds-owner": "A recovery step holds the attempt owner.",
  "reply-in-flight": "The attempt has a reply post in flight.",
  "withdrawn-reservation-held": "A saved withdrawal still has a held reservation.",
  "pi-queued": "Oh My Pi holds the Send in its own queue.",
  "accept-open-and-another-queued": "An accept is open while another Send is queued.",
  "withdrawn-during-accept": "A Stop withdrew the Send while its accept was held.",
  "accepted-queued-or-writing": "The accepted Send waits in the channel queue or for its write.",
  "claude-withdrawn-before-taken": "A Stop withdrew the Send before Claude Code took it.",
  withdrawn: "A Stop withdrew the Send and the session saved that fact.",
  "withdrawn-stop-answer-lost":
    "The withdrawal is saved but the Stop's answer never reached Dispatch.",
  "withdrawn-stop-answer-lost-live":
    "The live process saved the withdrawal but its Stop answer is missing.",
  "withdrawn-stop-answer-recorded": "Dispatch has recorded the Stop's answer naming this Send.",
  "withdrawn-before-accept": "The Send was withdrawn before its accept started.",
  "withdrawn-command": "A Stop withdrew a slash command before it ran.",
  "command-reply-in-flight": "A command reply is being posted.",
  "frame-refusal-failed-command-started":
    "The command is marked started but the frame's refusal post failed.",
  "withdrawn-unaccepted-path-stop-answer-lost":
    "This process took the withdrawn attempt's unaccepted path and still owes its Stop error.",
  "withdrawn-answer-finished": "The withdrawal's answer is finished.",
  "pi-written-saved": "Oh My Pi saved the Send's native write.",
  "claude-prompt-written": "Claude Code wrote the Send handed to its mod as a prompt.",
  "claude-prompt-unwritten": "The Claude mod holds the prompt but has not written it.",
  "codex-admission-wait": "A Codex handoff waits for admission readiness.",
  "reserved-withdrawn-stop-answer-lost":
    "The reserved attempt was withdrawn and its Stop answer was lost.",
  "pi-withdrawn-record-and-error-failed":
    "Oh My Pi withdrew the queued Send but saving the record and posting its first error both failed.",
  "restored-withdrawal-due": "A restored withdrawal is owed its error answer immediately.",
  "startup-not-restored": "The server has started but has not restored turn state.",
  "pi-written-pictures": "Oh My Pi saved a native write whose Send contains pictures.",
  "bridge-inbox-rejected": "The bridge inbox rejected the handed Send.",
  "pi-withdrawn-record-failed-error-posted":
    "Oh My Pi's withdrawal record write failed but its error reply posted.",
  "pi-withdrawn-record-and-error-write-failed":
    "Oh My Pi's withdrawal record and first error-reply write both failed.",
  "claude-held-or-confirmed":
    "Claude Code holds the Send unwritten or has written it with Dispatch's confirmation.",
  "accept-waiting-message-lock": "An accept started fresh and then waited for the message lock.",
  "pi-command-reply-pending-known":
    "Oh My Pi saved a reply-pending command body with a known ran or refused outcome.",
  "pi-command-reply-pending-unknown":
    "Oh My Pi saved a reply-pending command body without a known outcome.",
  "codex-frame-refusal-not-posted": "The Codex frame's refusal did not post.",
  "codex-command-queued-at-death": "Codex had a command queued when the process died.",
  "codex-command-started-at-death": "Codex had started the command when the process died.",
  absent: "The relay has not delivered the attempt's frame.",
  "command-started": "The host started the slash command and has not returned its result.",
  "command-result-held": "The host finished the command and its reply is held at Dispatch.",
  "command-not-started-at-restart": "A restart interrupted the frame before its command started.",
  "command-interrupted": "A restart interrupted a started command with no known result.",
  "restored-unwritten-no-live-hold":
    "The restored Send has no saved native write, command result or hold by the live host.",
  "restored-written-unsaved":
    "The host wrote the restored Send's tagged row into its transcript, and the process died before the plugin saved the write.",
  "codex-held-unwritten":
    "Codex already holds the queued Send, whose native write is still unconfirmed.",
  "handled-live-written-or-withdrawn":
    "A handled attempt has a saved live hold, native write or withdrawal.",
  "reserved-marker-pruned":
    "The reservation and saved native or host outcome remain after its bounded handled marker was pruned.",
  "pi-restored-withdrawal-pending-command":
    "Oh My Pi restored a native withdrawal beside an unfinished pending command receipt.",
  "pi-restored-withdrawal-spent-command":
    "Oh My Pi restored a native withdrawal beside an unfinished spent command receipt.",
  "command-result-stored": "Dispatch already stored the command's reply or terminal outcome.",
  "withdrawn-command-result-pending":
    "Dispatch recorded the withdrawal before a command result request committed.",
} as const;

/** Source events retain distinct keys even when several events have the same effect. */
export const ATTEMPT_EVENTS = {
  "accept-200": "accept answers 200",
  "accept-final-refusal": "accept refused, final",
  "accept-lost": "accept lost (timeout, landed with no answer, 401 after a possible commit)",
  "recovery-would-200": "recovery pass, `/recover` would answer 200",
  "recovery-no-acceptance": "recovery pass, `RECOVER_NO_ACCEPTANCE`",
  "recovery-pass": "recovery pass",
  "redelivered-frame": "redelivered frame",
  stop: "The person's Stop reaches the session.",
  "withdrawal-record-write": "the withdrawal's record write",
  "turn-state-write-fails": "the turn-state write fails",
  "no-stopped-answer": "no `stopped` answer goes out (abort fails, replies expire, shutdown)",
  "second-frame-recovery-with-stop": "a second frame recovers it while a Stop comes",
  "redelivered-frame-refusal": "redelivered frame's refusal",
  "second-frame-refusal": "a second frame's refusal",
  "frame-arrives": "a frame arrives",
  "second-recovery-pass": "a second recovery pass",
  "second-reply": "a second reply of the attempt",
  "thousand-withdrawals": "1,000 later withdrawals",
  "one-stop": "one Stop",
  "automatic-reference-list": "a later turn's automatic reference list",
  "process-death": "process death",
  "recover-no-acceptance-pass": "`/recover` answers `RECOVER_NO_ACCEPTANCE`, pass",
  "recover-no-acceptance-frame": "`/recover` answers `RECOVER_NO_ACCEPTANCE`, frame",
  "recover-200-unwritten": "`/recover` answers 200 unwritten",
  "recover-200-written-or-settled": "`/recover` answers 200 written or settled",
  "recover-already-accepted": "`/recover` answers `ACCEPT_ALREADY_ACCEPTED`",
  "recover-final-refusal":
    "`/recover` other final refusal (404 `MESSAGE_NOT_FOUND`, 403 `ACCEPT_FORBIDDEN`, eligibility 409s)",
  "recover-transient":
    "`/recover` transient (proxy page, 5xx, old server 404 `NOT_FOUND`, network)",
  heartbeat: "heartbeat",
  "heartbeat-path-not-taken": "heartbeat (path not taken here)",
  "heartbeat-path-taken": "heartbeat (path taken here)",
  "redelivered-frame-path-taken": "redelivered frame (path taken here)",
  "written-fails": "`/written` fails",
  "stop-withdraws": "a Stop withdraws it",
  "redelivered-frame-live-or-restart": "redelivered frame, in this process or after a restart",
  "stale-recovery-after-stop":
    "a second frame's `/recover` answer computed before a Stop, released after it",
  "second-recovery-unwritten-no-stop":
    "a second frame recovers it, `/recover` 200 unwritten, no Stop",
  "redelivered-frame-after-restart": "redelivered frame after a restart",
  "recovery-after-restart": "recovery pass after a restart",
  "recovery-around-stop-window": "recovery pass before and after the Stop's answer window",
  "frame-or-recovery-after-restart": "redelivered frame or recovery pass after a restart",
  "redelivery-accept-stale":
    "redelivered frame after a restart (the accept would answer `ACCEPT_STALE`)",
  "command-reply-pass-after-restart": "the command-reply pass after a restart",
  "other-reply-after-restart":
    "the attempt's other reply, after a restart (recovery against a returned frame)",
  "stop-record-fails": "a Stop whose record of the withdrawal cannot be written",
  "heartbeat-after-stop-window": "heartbeat after the Stop's answer window",
  "later-restart": "a later restart",
  "stale-recovery-after-write":
    "another frame's pending recovery answer arrives after the first frame writes",
  "other-event-stale-recovery-after-write":
    "another event id brings a pending recovery answer computed before that write",
  "another-frame-recovers": "another frame recovers the same attempt",
  "earlier-handoff-write-confirmed": "an earlier handoff's native write becomes confirmed",
  "recover-no-acceptance-late-old-accept":
    "recovery finds no acceptance, then the old process's accept commits after recovery",
  "recover-no-acceptance-final-accept-refusal":
    "recovery finds no acceptance and the ordinary accept is refused finally",
  "later-live-heartbeat": "a later heartbeat runs while the process lives",
  "same-withdrawal-record-fails": "recording the same withdrawal again fails",
  "relay-subscription-opens": "relay subscription opens",
  "stale-unwritten-recovery-with-pictures":
    "another frame's stale recovery answers the Send unwritten",
  "redelivered-same-attempt": "a redelivered frame of the same attempt",
  "heartbeats-disk-recovers": "later heartbeats once the disk takes the record",
  "heartbeat-disk-still-fails": "heartbeat while every record write still fails",
  "stale-recovery-picture-unavailable":
    "a second frame's stale recovery answer, with a picture previously unavailable",
  "post-lock-check-after-minute": "the post-lock check runs after the attempt's minute",
  "heartbeat-restart-or-frame": "heartbeat, restart, or returned frame",
  recovery: "recovery",
  "same-process-recovery": "a recovery pass in the same live process",
  frame: "The relay delivers the one frame to the live process.",
  accept:
    "Dispatch commits its first held accept; its answer remains held, even across sender death.",
  answer: "Dispatch releases a committed accept's answer to its sending process.",
  recover: "Dispatch releases the first held recover answer, computed at request arrival.",
  write: "The host attempts to write the Send it holds into its transcript.",
  "unsaved-write":
    "The host writes the Send it holds into its transcript, and the process dies before the plugin saves that write; a new process restores the same directory.",
  reply:
    "Dispatch commits one individually named reply or write-receipt request, leaving its answer held.",
  restart:
    "The process dies and a new process restores the same directory; Oh My Pi's new process then runs its startup recovery at once, and redelivery and each recovery pass are separate events.",
  redeliver:
    "The relay delivers a second frame of the same attempt, in the live or restored process.",
  "command-start":
    "The host starts a queued slash command at its real execution API, without writing a native transcript row.",
  "command-result":
    "The running command returns its result and the host posts it; Oh My Pi saves it first, while Claude Code saves only that the command started.",
  "handoff-complete":
    "The plain Send's first frame finishes its host handoff, which is separate from a native transcript row.",
  pass: "One independently identified call of the host's public recovery entry in this process.",
  "stop-answer": "Dispatch receives the stopped agent-stream answer before its window expires.",
  "reply-answer": "Dispatch releases one named reply or written-receipt HTTP answer.",
  "admission-unavailable-recovery": "Recovery finds the host admission path unavailable.",
  "admission-unavailable-frame": "A second frame finds the host admission path unavailable.",
  "malformed-frame": "A malformed frame still names this already-handled attempt.",
  "queue-bound": "A queue-bound refusal would act on this attempt.",
} as const;

export type AttemptState = keyof typeof ATTEMPT_STATES;
export type AttemptEvent = keyof typeof ATTEMPT_EVENTS;
export const ATTEMPT_HOSTS = ["claude", "codex", "pi"] as const;
export type AttemptHost = (typeof ATTEMPT_HOSTS)[number];
export const ATTEMPT_KINDS = ["plain", "command"] as const;
export type AttemptKind = (typeof ATTEMPT_KINDS)[number];
export const ATTEMPT_HANDOFF_MODES = ["bridge", "mod-prompt", "not-applicable"] as const;
export type AttemptHandoffMode = (typeof ATTEMPT_HANDOFF_MODES)[number];
/** Claude has two production handoff paths; the other hosts have one native path. The first
 *  is a host's default, so the list is never empty. */
export function handoffModesFor(
  host: AttemptHost
): readonly [AttemptHandoffMode, ...AttemptHandoffMode[]] {
  return host === "claude" ? ["bridge", "mod-prompt"] : ["not-applicable"];
}
/**
 * A test that exercises a cell: its file, relative to the repository's root, and its title exactly
 * as that file writes it. A template keeps each `${…}` as written and a `test.each` title its
 * `%s`; a test a `for…of` declares is titled by the string the loop's literal list hands it. A Go
 * witness is its `Test…` function.
 */
export interface AttemptWitness {
  readonly file: string;
  readonly title: string;
}
export interface AttemptCell {
  readonly key: string;
  readonly state: AttemptState;
  readonly event: AttemptEvent;
  readonly hosts: readonly AttemptHost[];
  readonly outcome: string;
  readonly codePaths: readonly string[];
  /** A source or recovery cell's witnesses. An `/order` cell names none: its witness is a
   *  cell-cover order of each host it lists. */
  readonly tests: readonly AttemptWitness[];
}
type SourceRow = readonly [
  AttemptState,
  AttemptEvent,
  readonly AttemptHost[],
  string,
  readonly string[],
  readonly AttemptWitness[],
];
const all = ATTEMPT_HOSTS;
const claude = ["claude"] as const;
const codex = ["codex"] as const;
const pi = ["pi"] as const;

// The test files the witnesses below are in.
const acceptTests = "packages/pi-shared/src/accept-user-turn.test.ts";
const orderTests = "packages/pi-shared/test/attempt-orders.test.ts";
const claudeRouterTests = "packages/claude-envoy/tests/user-turn-router.test.ts";
const claudeStateTests = "packages/claude-envoy/tests/user-turn-state.test.ts";
const claudeStopTests = "packages/claude-envoy/tests/claude-stop.test.ts";
const claudeOrderTests = "packages/claude-envoy/tests/attempt-orders-claude.test.ts";
const claudeRestoreTests = "packages/claude-envoy/tests/restored-native-writes.test.ts";
const channelTests = "packages/claude-envoy/tests/envoy-channel-server.test.ts";
const codexTests = "packages/claude-envoy/tests/codex-session.test.ts";
const piTests = "packages/pi-envoy/extensions/envoy.test.ts";
const piOrderTests = "packages/pi-envoy/extensions/attempt-orders-pi.test.ts";
const piReceiptTests = "packages/pi-envoy/src/native-write-receipts.test.ts";
const acceptGoTests = "packages/envoy/internal/dispatch/api/message_accept_test.go";
const stopOrderGoTests = "packages/envoy/internal/dispatch/api/message_reply_stop_order_test.go";

// One tuple per source row: its state, event, hosts, outcome, code paths and witnesses.
const sourceRows = [
  [
    "accept-open",
    "accept-200",
    all,
    "accepted; the turn is handed to the host",
    ["acceptUserTurn (`frameAccept`)"],
    [
      {
        file: claudeRouterTests,
        title:
          "a recovery pass while a Send's accept is in flight keeps its reservation and confirms its write",
      },
    ],
  ],
  [
    "accept-open",
    "accept-final-refusal",
    all,
    "refused; the frame is the card",
    ["acceptUserTurn (`frameAccept`)", 'isFinalUserTurnRefusal(…, "accept")'],
    [
      {
        file: acceptTests,
        title: "a final accept refusal drops only its reservation and a forged repeat stays a card",
      },
    ],
  ],
  [
    "accept-open",
    "accept-lost",
    all,
    "reserved; the frame waits for redelivery, no card",
    ["acceptUserTurn (`frameAccept`)", "UserTurnAcceptanceUnresolvedError"],
    [
      {
        file: acceptTests,
        title: "keeps the record and rejects the handoff when acceptance fails unresolved",
      },
      {
        file: acceptTests,
        title: "an accept that landed with no answer defers the frame under its own reason",
      },
      {
        file: acceptTests,
        title:
          "only a definite initial token refusal keeps a card, never uncertain writes or failed recovery",
      },
    ],
  ],
  [
    "frame-accept-open",
    "recovery-would-200",
    all,
    "the pass's step queues behind the accept, then leaves the attempt to the frame; the frame settles it once (Codex: one refusal reply)",
    ["recoverReservations → recoverOnAttempt", "recoveryStep (`frameHandoffs`)"],
    [
      {
        file: codexTests,
        title:
          "a Codex / Send a recovery pass recovers while its frame's accept is open is refused once",
      },
      {
        file: acceptTests,
        title: `a recovery pass while a frame's accept is open waits for it and leaves the accepted attempt to that frame (/recover would answer \${recovered})`,
      },
      {
        file: claudeRouterTests,
        title:
          "a recovery pass while a Claude Send's accept is open posts nothing and writes nothing, and the frame writes the Send once",
      },
      {
        file: piReceiptTests,
        title:
          "a recovery pass while a frame's accept of its attempt is open posts nothing and writes nothing, and the frame settles the attempt once",
      },
    ],
  ],
  [
    "accept-open",
    "recovery-no-acceptance",
    all,
    "the step queues behind the accept and makes no accept of its own",
    ["recoveryStep"],
    [
      {
        file: acceptTests,
        title: `a recovery pass while a frame's accept is open waits for it and leaves the accepted attempt to that frame (/recover would answer \${recovered})`,
      },
      {
        file: claudeRouterTests,
        title:
          "a recovery pass while a Send's accept is in flight keeps its reservation and confirms its write",
      },
    ],
  ],
  [
    "accept-open-then-lost",
    "recovery-pass",
    all,
    "the step runs after the accept ends, and recovers the attempt only through `/recover`",
    ["recoveryStep"],
    [
      {
        file: acceptTests,
        title:
          "an ambiguous accept 404 stays recoverable until the recovery route proves the message missing",
      },
      {
        file: claudeRouterTests,
        title: "only Dispatch's own refusal discards a Claude native receipt after failed recovery",
      },
      {
        file: codexTests,
        title: "only Dispatch's own final refusal ends a Codex receipt recovery",
      },
    ],
  ],
  [
    "accept-open",
    "redelivered-frame",
    all,
    "the second frame waits for the first accept, then leaves the attempt to the first frame (unresolved, no card, no warning)",
    ["acceptUserTurn → actOnAttempt", "frameHandoffs"],
    [
      {
        file: acceptTests,
        title:
          "a frame of an attempt whose accept is open in this process waits for that accept and leaves the accepted attempt to its frame",
      },
    ],
  ],
  [
    "accept-open",
    "stop",
    ["claude", "pi"],
    "withdrawn at once in the session's record; the accept's 200 or its loss writes nothing, also after a restart",
    [
      "envoy-channel-server.ts finish (`recordWithdrawal`)",
      "Pi withdrawHeldSends",
      "NativeWriteReceipts.withdraw",
    ],
    [
      {
        file: claudeRouterTests,
        title: `a Stop while a Send's accept is open records its withdrawal at once, and the Send is never written once the accept answers \${answer}, nor after a restart`,
      },
      {
        file: piTests,
        title:
          "a Stop while a Send's accept is held withdraws it at once, and it never reaches the session once the accept answers %s",
      },
    ],
  ],
  [
    "stop-answer",
    "withdrawal-record-write",
    ["claude", "pi"],
    "the Stop answers only once the record is on disk, and names only Sends whose record is",
    [
      "claude-stop.ts StopQueueMark.finish resolves to the recorded ids",
      "Pi NativeWriteReceipts.withdraw",
    ],
    [
      {
        file: claudeStopTests,
        title:
          "a Stop's answer waits until its withdrawal is on disk, however slow the record's write",
      },
      {
        file: piReceiptTests,
        title:
          "a withdrawal is on disk before it counts, and one whose record cannot be written withdraws nothing",
      },
    ],
  ],
  [
    "stop-withdrawals",
    "turn-state-write-fails",
    claude,
    "one write for the Stop's withdrawals; a failed write takes each back, the Stop's answer leaves them out, and each gets an error reply",
    ["user-turn-state.ts withdrawalWrite", "envoy-channel-server.ts finish"],
    [
      {
        file: claudeStateTests,
        title:
          "the withdrawals made before a write share it, and a write that fails takes each of them back",
      },
      {
        file: claudeStopTests,
        title:
          "a Stop whose withdrawal record could not be written leaves the Send out of its answer and answers it with an error reply",
      },
    ],
  ],
  [
    "pi-withdrawn-recorded",
    "no-stopped-answer",
    pi,
    "each recorded Send gets an error reply on its attempt",
    ["Pi extensions/envoy.ts (the Stop's withdrawn deliveries)"],
    [
      {
        file: piTests,
        title:
          "a Send a Stop withdrew that no stopped answer names is answered with an error reply when %s",
      },
    ],
  ],
  [
    "pi-handed-accepted",
    "second-frame-recovery-with-stop",
    pi,
    "not withdrawn: the live host already holds this Send; restored recoverable Sends with no saved outcome, command receipt or live host hold remain withdrawable until a new handoff",
    ["Pi acceptForHandoff (`canWithdrawSend`, `openUserTurnAccepts`)"],
    [
      {
        file: piTests,
        title:
          "a Stop while a second frame recovers a Send Oh My Pi already has leaves it alone, and its write receipt posts",
      },
    ],
  ],
  [
    "frame-handoff-queued-or-writing",
    "recovery-pass",
    ["claude", "codex"],
    "the step leaves the attempt to the frame; nothing is recovered or posted",
    ["recoveryStep (`frameHandoffs`)"],
    [
      {
        file: claudeRouterTests,
        title: `a recovery pass while a frame owns its Send's handoff, \${held}, asks Dispatch nothing and leaves the Send to that frame`,
      },
      {
        file: codexTests,
        title: `\${second} while a Codex frame's queue call is in flight asks Dispatch nothing meanwhile and queues nothing`,
      },
    ],
  ],
  [
    "frame-handoff",
    "redelivered-frame",
    ["claude", "codex"],
    "unresolved, no card; the first frame hands the Send over once",
    ["acceptUserTurn (`frameHandoffs`)"],
    [
      {
        file: claudeRouterTests,
        title:
          "a frame of a Send that comes back while its first frame owns the handoff asks Dispatch nothing and leaves the Send to that frame",
      },
      {
        file: codexTests,
        title: `\${second} while a Codex frame's queue call is in flight asks Dispatch nothing meanwhile and queues nothing`,
      },
    ],
  ],
  [
    "frame-handoff",
    "stop",
    claude,
    "withdrawn: the record is on disk before the Stop settles the frame, and the handoff writes nothing",
    ["finish", "inject reads the withdrawal under the owner"],
    [
      {
        file: claudeRouterTests,
        title: `a Send a Stop withdrew \${held} is recorded before its frame settles and is not written by a frame redelivered after a restart`,
      },
    ],
  ],
  [
    "pass-refusal-in-flight",
    "redelivered-frame-refusal",
    codex,
    "one refusal post",
    ["Codex refuse under the owner (`receiptConfirmed`)"],
    [
      {
        file: codexTests,
        title:
          "a resumed Codex Send its recovery pass refuses while its redelivered frame arrives is refused once",
      },
    ],
  ],
  [
    "frame-refusal-in-flight",
    "recovery-pass",
    codex,
    "one refusal post",
    ["the same"],
    [
      {
        file: codexTests,
        title:
          "a resumed Codex Send its redelivered frame refuses while a recovery pass comes is refused once",
      },
    ],
  ],
  [
    "frame-refusal-in-flight",
    "second-frame-refusal",
    codex,
    "one refusal post",
    ["the same"],
    [
      {
        file: codexTests,
        title:
          "a Codex Send whose second frame comes while the first frame's refusal is on its way is refused once",
      },
    ],
  ],
  [
    "recovery-holds-owner",
    "frame-arrives",
    all,
    "the frame waits for the step, then recovers the attempt from the state the step left",
    ["acceptUserTurn → actOnAttempt"],
    [
      {
        file: acceptTests,
        title:
          "a frame that arrives while a recovery pass's step holds its attempt waits for the step, then recovers the attempt",
      },
    ],
  ],
  [
    "recovery-holds-owner",
    "second-recovery-pass",
    all,
    "the second step queues and reads the state the first left; the host's public recovery entry coalesces a pass that overlaps a pass still running the step it started at once",
    [
      "recoverReservations → recoverOnAttempt",
      "Claude and Codex `recover` (`recovering`)",
      "Pi NativeWriteReceipts.flush (`sending`)",
    ],
    [
      {
        file: acceptTests,
        title:
          "a recovery pass that overlaps another queues on the attempt and reads the state the earlier step left",
      },
    ],
  ],
  [
    "reply-in-flight",
    "second-reply",
    all,
    "the second waits, then posts as a follow-up",
    ["user-turn-router.ts post under the owner"],
    [
      {
        file: claudeRouterTests,
        title:
          "an answer ready while an earlier answer to its attempt is on its way waits for it and asks for a follow-up",
      },
    ],
  ],
  [
    "withdrawn-reservation-held",
    "thousand-withdrawals",
    claude,
    "the record stays, also after a restart",
    ["user-turn-state.ts (withdrawals bounded by held reservations)"],
    [
      {
        file: claudeStateTests,
        title:
          "a withdrawal whose reservation is still held outlives a thousand later withdrawals, also after a restart",
      },
    ],
  ],
  [
    "pi-queued",
    "second-frame-recovery-with-stop",
    pi,
    "withdrawn from Oh My Pi's queue by #7258's mechanism alone, named once in the Stop's answer",
    ["Pi extensions/envoy.ts (`withdrawForStop`)"],
    [
      {
        file: piTests,
        title:
          "a Stop while a second frame recovers a Send in Oh My Pi's queue withdraws it from that queue alone",
      },
    ],
  ],
  [
    "accept-open-and-another-queued",
    "one-stop",
    pi,
    "both withdrawn, both named in one answer; when the abort fails, the held Send stays withdrawn with its error reply and the queued input is released",
    ["Pi interruptAgentStreamTurn (`withdrawHeldSends`, then `withdrawForStop`)"],
    [
      {
        file: piTests,
        title:
          "one Stop withdraws a queued input and a Send whose accept is open when the abort %s",
      },
    ],
  ],
  [
    "withdrawn-during-accept",
    "automatic-reference-list",
    pi,
    "the withdrawn text is left out",
    [
      "Pi withdrawHeldSends writes envoy-stop-withdrawn",
      "session-answers-context.ts (`withdrawnMessages`)",
    ],
    [
      {
        file: piTests,
        title:
          "a later request's automatic reference list leaves out a Send a Stop withdrew while its accept was held",
      },
    ],
  ],
  [
    "accept-open",
    "process-death",
    all,
    "reserved, in the next process",
    ["the records are module state; handle wrote the reservation first"],
    [
      {
        file: claudeRouterTests,
        title:
          "a Send whose accept never reached Dispatch before the process died still reaches the resumed session",
      },
    ],
  ],
  [
    "reserved",
    "recover-no-acceptance-pass",
    all,
    "one ordinary accept: 200 → accepted (Codex queues the turn; native-only hosts wait for the frame); final refusal → refused; unknown → reserved",
    ["recoverAttempt"],
    [
      {
        file: acceptTests,
        title:
          "with no accept of its attempt open, a pass makes one ordinary accept and settles its 200 as a recovery's",
      },
      {
        file: acceptTests,
        title:
          "a final refusal of that accept retires the reservation for good; any other failure leaves it to the next pass's recovery",
      },
      {
        file: codexTests,
        title:
          "a Codex reservation whose accept never reached Dispatch is accepted and queued once, by recovery alone",
      },
    ],
  ],
  [
    "reserved",
    "recover-no-acceptance-frame",
    all,
    "one ordinary accept: 200 → the turn; final refusal → the card; 401 or unknown → unresolved",
    ["acceptUserTurn (`frameAccept`)"],
    [
      {
        file: acceptTests,
        title:
          "a frame recovering an attempt Dispatch holds no acceptance of, with none open here, makes one ordinary accept",
      },
      {
        file: claudeRouterTests,
        title:
          "a Send whose accept never reached Dispatch before the process died still reaches the resumed session",
      },
      {
        file: codexTests,
        title:
          "a Codex frame whose accept after no acceptance Dispatch refuses for good is the card",
      },
      {
        file: piTests,
        title:
          "is the user's turn once, through one accept, when a reservation from before its accept finds no acceptance after a restart",
      },
    ],
  ],
  [
    "reserved",
    "recover-200-unwritten",
    all,
    "accepted; frame path injects the turn, Codex queues it",
    ["recoverReservations → acceptedDelivery", "frame acceptUserTurn (`frameAccept`)"],
    [
      {
        file: acceptTests,
        title:
          "a handled reservation recovers only an existing accept and checks native rows separately",
      },
      {
        file: piTests,
        title:
          "recovers an acceptance committed with its answer lost after restart without delivering it twice",
      },
    ],
  ],
  [
    "reserved",
    "recover-200-written-or-settled",
    all,
    "written or answered",
    ["recoverReservations → confirmReceipt"],
    [
      {
        file: acceptTests,
        title: "a positive server receipt or stored reply prevents another native handoff",
      },
      {
        file: acceptTests,
        title: "settled server outcomes outrank receipt evidence even for legacy accepts",
      },
    ],
  ],
  [
    "reserved",
    "recover-already-accepted",
    all,
    "refused; no accept; the frame is the card",
    ["isFinalUserTurnRefusal (both operations)"],
    [
      {
        file: acceptTests,
        title:
          "Dispatch's word that another attempt of the message was accepted retires a reservation in both entry points, with no accept",
      },
      {
        file: claudeRouterTests,
        title:
          "Dispatch's word that another attempt was accepted retires a died process's reservation, and its frame stays a card",
      },
    ],
  ],
  [
    "reserved",
    "recover-final-refusal",
    all,
    "refused",
    ['isFinalUserTurnRefusal(…, "recover")'],
    [
      {
        file: acceptTests,
        title:
          "an ambiguous accept 404 stays recoverable until the recovery route proves the message missing",
      },
      {
        file: acceptTests,
        title:
          "a confirmation refusal preserves its native reservation while a final recovery refusal retires only its own",
      },
    ],
  ],
  [
    "reserved",
    "recover-transient",
    all,
    "reserved",
    ["recoverReservations warns and keeps"],
    [
      {
        file: acceptTests,
        title:
          "an ambiguous accept 404 stays recoverable until the recovery route proves the message missing",
      },
      {
        file: acceptTests,
        title:
          "configuration, persistence and handoff failures cannot masquerade as final recovery refusals",
      },
      {
        file: piTests,
        title:
          "direct message acceptance and repeated recovery defer without a card, let a later Send arrive and recover once",
      },
    ],
  ],
  [
    "reserved",
    "process-death",
    all,
    "reserved, in the next process",
    ["persisted state; empty records at start"],
    [
      {
        file: claudeRouterTests,
        title:
          "a Send whose accept never reached Dispatch before the process died still reaches the resumed session",
      },
      {
        file: codexTests,
        title:
          "a Codex reservation whose accept never reached Dispatch is accepted and queued once, by recovery alone",
      },
      {
        file: piTests,
        title:
          "is the user's turn once, through one accept, when a reservation from before its accept finds no acceptance after a restart",
      },
    ],
  ],
  [
    "reserved",
    "heartbeat",
    all,
    "at most one `/recover` before the unaccepted path settles, none after",
    ["recoverReservations", "unacceptedPathsTaken"],
    [
      {
        file: acceptTests,
        title:
          "once its unaccepted path is settled, neither heartbeat passes nor a frame ask Dispatch to recover the attempt again",
      },
    ],
  ],
  [
    "accepted",
    "heartbeat-path-not-taken",
    all,
    "`/recover` 200 → native evidence settles, else handoff (Codex) or nothing (native-only)",
    ["recoverReservations"],
    [
      {
        file: acceptTests,
        title:
          "native-only recovery checks server outcomes but never hands an unwritten turn to the host",
      },
    ],
  ],
  [
    "accepted",
    "heartbeat-path-taken",
    all,
    "no `/recover`; native evidence → `/written` directly, retried on failure",
    ["recoverReservations (`unacceptedPathsTaken`)"],
    [
      {
        file: acceptTests,
        title:
          "a settled unaccepted path still confirms its native write, retrying a failed confirmation with no recovery read",
      },
    ],
  ],
  [
    "accepted",
    "redelivered-frame-path-taken",
    all,
    "ordinary accept 200 (idempotent) → the turn; Codex does not queue it again",
    ["acceptUserTurn (`frameAccept`)"],
    [
      {
        file: acceptTests,
        title:
          "once its unaccepted path is settled, neither heartbeat passes nor a frame ask Dispatch to recover the attempt again",
      },
      {
        file: codexTests,
        title:
          "a Codex reservation whose accept never reached Dispatch is accepted and queued once, by recovery alone",
      },
    ],
  ],
  [
    "accepted",
    "process-death",
    all,
    "reserved state on disk; next process `/recover` 200",
    ["—"],
    [
      {
        file: piTests,
        title:
          "recovers an acceptance committed with its answer lost after restart without delivering it twice",
      },
    ],
  ],
  [
    "written",
    "heartbeat",
    all,
    "confirmed reservations are not listed, so nothing",
    ["receiptAttempts"],
    [
      {
        file: acceptTests,
        title:
          "a reservation is not a native write and only the host's positive receipt confirms it",
      },
    ],
  ],
  [
    "written",
    "written-fails",
    all,
    "written stays unconfirmed; next pass posts again",
    ["settleNativeWrite"],
    [
      {
        file: acceptTests,
        title:
          "a confirmation refusal preserves its native reservation while a final recovery refusal retires only its own",
      },
      {
        file: acceptTests,
        title:
          "a settled unaccepted path still confirms its native write, retrying a failed confirmation with no recovery read",
      },
    ],
  ],
  [
    "answered",
    "redelivered-frame",
    all,
    "handoff only, no turn",
    ["host prepare (`settled`)"],
    [
      {
        file: acceptTests,
        title: "a positive server receipt or stored reply prevents another native handoff",
      },
    ],
  ],
  [
    "refused",
    "redelivered-frame",
    all,
    "the card (`handled`)",
    ["acceptUserTurn (`handled` refusal)"],
    [
      {
        file: acceptTests,
        title: "a final accept refusal drops only its reservation and a forged repeat stays a card",
      },
      {
        file: claudeRouterTests,
        title:
          "Dispatch's word that another attempt was accepted retires a died process's reservation, and its frame stays a card",
      },
    ],
  ],
  [
    "refused",
    "heartbeat",
    all,
    "nothing: the reservation is retired",
    ["receiptAttempts"],
    [
      {
        file: acceptTests,
        title:
          "a final refusal of that accept retires the reservation for good; any other failure leaves it to the next pass's recovery",
      },
    ],
  ],
  [
    "accepted-queued-or-writing",
    "stop-withdraws",
    claude,
    "withdrawn: the record is written before the Stop settles the frame",
    [
      "packages/claude-envoy/src/envoy-channel-server.ts finish (`recordWithdrawal`)",
      "the bridge's withdrawal in prepare's plain handoff",
    ],
    [
      {
        file: claudeRouterTests,
        title: `a Send a Stop withdrew \${held} is recorded before its frame settles and is not written by a frame redelivered after a restart`,
      },
      {
        file: claudeRouterTests,
        title: `a Send a Stop withdrew is never written again by a recovery pass or a redelivered frame, before or after a restart, while Dispatch holds \${dispatchHolds}`,
      },
    ],
  ],
  [
    "claude-withdrawn-before-taken",
    "recovery-pass",
    claude,
    "nothing written: Dispatch's withdrawal or the withdrawal's refusal settles the reservation (`settled`); before Dispatch holds either, the native-only pass hands nothing over",
    ["recoverReservations", "settleReservation"],
    [
      {
        file: claudeRouterTests,
        title: `a Send a Stop withdrew is never written again by a recovery pass or a redelivered frame, before or after a restart, while Dispatch holds \${dispatchHolds}`,
      },
    ],
  ],
  [
    "withdrawn",
    "redelivered-frame-live-or-restart",
    claude,
    "nothing written; the withdrawal is answered again until Dispatch holds it, and a bridge's withdrawal posts its reason as the refusal",
    [
      "packages/claude-envoy/src/user-turn-router.ts prepare (`state.withdrawal`, persisted in the turn file)",
    ],
    [
      {
        file: claudeRouterTests,
        title: `a Send a Stop withdrew is never written again by a recovery pass or a redelivered frame, before or after a restart, while Dispatch holds \${dispatchHolds}`,
      },
      {
        file: claudeRouterTests,
        title: `a Send a Stop withdrew \${held} is recorded before its frame settles and is not written by a frame redelivered after a restart`,
      },
    ],
  ],
  [
    "pi-queued",
    "stale-recovery-after-stop",
    pi,
    "nothing handed: #7258's Stop records the withdrawal (`withdrawHanded`), and the handoff reads it under the owner",
    ["Pi finishStopWithdrawal", "handDelivery"],
    [
      {
        file: piTests,
        title:
          "a recovery answer Dispatch computed before a Stop withdrew the Send from Oh My Pi's queue hands Oh My Pi nothing again",
      },
    ],
  ],
  [
    "pi-queued",
    "second-recovery-unwritten-no-stop",
    pi,
    "nothing handed again while Oh My Pi holds the first frame's turn",
    ["Pi handDelivery (`UnwrittenFrames.holdsTurn`)"],
    [
      {
        file: piTests,
        title:
          "a second frame of a Send waiting in Oh My Pi's queue, with no Stop, hands Oh My Pi nothing again when its recovery answers the Send unwritten",
      },
    ],
  ],
  [
    "withdrawn-stop-answer-lost",
    "redelivered-frame-after-restart",
    ["claude", "pi"],
    "the Stop's error reply once, no write",
    ["finishWithdrawal (owed at once for an earlier process's record)"],
    [
      {
        file: claudeRouterTests,
        title: `a Send a Stop withdrew whose answer \${stopAnswer} gets \${dispatchHolds ? "no reply" : "the Stop's error reply once"} from \${after} after a restart, and is never written`,
      },
      {
        file: piTests,
        title: `a Send a Stop withdrew whose stopped answer \${stopAnswer} gets \${dispatchHolds ? "no reply" : "the Stop's error reply once"} from a frame and a heartbeat after a restart, and never reaches Oh My Pi`,
      },
    ],
  ],
  [
    "withdrawn-stop-answer-lost",
    "recovery-after-restart",
    ["claude", "pi"],
    "the Stop's error reply once",
    ["recoveryStep → finishWithdrawal"],
    [
      {
        file: claudeRouterTests,
        title: `a Send a Stop withdrew whose answer \${stopAnswer} gets \${dispatchHolds ? "no reply" : "the Stop's error reply once"} from \${after} after a restart, and is never written`,
      },
      {
        file: piTests,
        title: `a Send a Stop withdrew whose stopped answer \${stopAnswer} gets \${dispatchHolds ? "no reply" : "the Stop's error reply once"} from a frame and a heartbeat after a restart, and never reaches Oh My Pi`,
      },
    ],
  ],
  [
    "withdrawn-stop-answer-lost-live",
    "recovery-around-stop-window",
    ["claude", "pi"],
    "nothing before the window; the Stop's error reply once after it",
    ["stopAnswerOwed (`STOP_ANSWER_WINDOW_MS`)"],
    [
      {
        file: claudeRouterTests,
        title:
          "a Send a Stop withdrew whose answer never reached Dispatch gets the Stop's error reply once from a recovery pass of the live process after the Stop's answer window, and none before it",
      },
      {
        file: piTests,
        title:
          "a Send a Stop withdrew whose stopped answer never reached Dispatch gets the Stop's error reply once from a heartbeat of the live process after the Stop's answer window, and none before it",
      },
    ],
  ],
  [
    "withdrawn-stop-answer-recorded",
    "frame-or-recovery-after-restart",
    ["claude", "pi"],
    "no reply, nothing written: the frame or pass, or Oh My Pi's startup recovery, asks /recover, whose answer shows the recorded withdrawal; the row keeps Not run",
    ["finishWithdrawal (Dispatch's answer settled or withdrawn)"],
    [
      {
        file: claudeRouterTests,
        title: `a Send a Stop withdrew whose answer \${stopAnswer} gets \${dispatchHolds ? "no reply" : "the Stop's error reply once"} from \${after} after a restart, and is never written`,
      },
      {
        file: piTests,
        title: `a Send a Stop withdrew whose stopped answer \${stopAnswer} gets \${dispatchHolds ? "no reply" : "the Stop's error reply once"} from a frame and a heartbeat after a restart, and never reaches Oh My Pi`,
      },
    ],
  ],
  [
    "withdrawn-before-accept",
    "redelivery-accept-stale",
    claude,
    "withdrawn: no accept, no card, no write",
    ["withdrawalCandidate", "frameAccept"],
    [
      {
        file: claudeRouterTests,
        title:
          "a Send a Stop withdrew while its prepare waited behind an earlier Send's open accept settles as withdrawn after a restart, with no accept, no write and no card",
      },
    ],
  ],
  [
    "withdrawn-command",
    "command-reply-pass-after-restart",
    claude,
    "no `MOVED_COMMAND_REFUSAL`; the Stop's error reply once when the answer was lost, nothing when it was recorded",
    ["settleCommand", "finishWithdrawal"],
    [
      {
        file: claudeRouterTests,
        title:
          "after a restart the recovery of command replies posts nothing for a command a Stop withdrew",
      },
      {
        file: claudeRouterTests,
        title:
          "after a restart a command a Stop withdrew whose answer never reached Dispatch gets the Stop's error reply once and no command reply",
      },
    ],
  ],
  [
    "command-reply-in-flight",
    "other-reply-after-restart",
    claude,
    "one reply",
    ["recoverCommandReplies", "settleReturnedCommand, each on the owner"],
    [
      {
        file: claudeRouterTests,
        title: `after a restart, a command is answered once where \${held}`,
      },
    ],
  ],
  [
    "frame-refusal-failed-command-started",
    "recovery-pass",
    codex,
    "the refusal once; no `/recover` for the attempt after it",
    ["Codex recovery handoff (`queueCommand` unless `answered`)"],
    [
      {
        file: codexTests,
        title: `a Codex / Send whose frame's refusal failed with \${failure} is refused once by the next recovery pass, and no later pass recovers it`,
      },
    ],
  ],
  [
    "pi-queued",
    "stop-record-fails",
    pi,
    "the Send is left out of the Stop's answer and gets the Stop's error reply once; no frame hands it again, and the next flush writes the record",
    ["Pi finishStopWithdrawal (`withdrawHanded` → `HandedWithdrawal`, `answerWithdrawnSend`)"],
    [
      {
        file: piTests,
        title:
          "a Stop that cannot record its withdrawal of a Send from Oh My Pi's queue leaves the Send out of its answer and answers it with its error reply once, and a recovery answer Dispatch computed before it hands Oh My Pi nothing again",
      },
    ],
  ],
  [
    "withdrawn-unaccepted-path-stop-answer-lost",
    "heartbeat-after-stop-window",
    pi,
    "that path's accept again, then the Stop's error reply once",
    ["recoveryStep (the unaccepted path, `stopAnswerOwed`)"],
    [
      {
        file: piReceiptTests,
        title:
          "a flush answers once the owed withdrawal of an attempt whose unaccepted path this process took",
      },
    ],
  ],
  [
    "withdrawn-answer-finished",
    "later-restart",
    pi,
    "no `/recover` of the attempt",
    ["Pi NativeWriteReceipts.restore (`answered`)"],
    [
      {
        file: piReceiptTests,
        title: "a withdrawal a restart finished is asked of Dispatch by no later restart",
      },
    ],
  ],
  [
    "pi-written-saved",
    "stale-recovery-after-write",
    pi,
    "no second handoff, whether the write receipt is posting or confirmed",
    ["handDelivery → savedSendOutcome under the attempt owner"],
    [
      {
        file: piTests,
        title: `a second frame of a Send Oh My Pi wrote while the frame's recovery was open, with no Stop, hands Oh My Pi nothing again when its recovery answers the Send unwritten and the write receipt after recovery is \${receipt === "confirmed" ? "confirmed" : "still on its way"}`,
      },
    ],
  ],
  [
    "claude-prompt-written",
    "other-event-stale-recovery-after-write",
    claude,
    "no second mod delivery",
    ["inject.begin → savedSendOutcome"],
    [
      {
        file: claudeRouterTests,
        title: `a second frame of a Send the mod took as a prompt hands the mod nothing again when its recovery answers the Send unwritten \${writtenFirst ? "after Claude Code wrote the prompt" : "while Claude Code has not yet written the prompt"}`,
      },
    ],
  ],
  [
    "claude-prompt-unwritten",
    "another-frame-recovers",
    claude,
    "the awaited prompt remains the only handoff",
    ["inject.begin", "exact-attempt AwaitedRow.key"],
    [
      {
        file: claudeRouterTests,
        title: `a second frame of a Send the mod took as a prompt hands the mod nothing again when its recovery answers the Send unwritten \${writtenFirst ? "after Claude Code wrote the prompt" : "while Claude Code has not yet written the prompt"}`,
      },
    ],
  ],
  [
    "codex-admission-wait",
    "earlier-handoff-write-confirmed",
    codex,
    "no second queue and no refusal of the written Send",
    ["Codex handoff", "saved-outcome read after unavailable"],
    [
      {
        file: codexTests,
        title:
          "a redelivered Codex frame whose handoff waits for the admission check while the Send's native write is recorded and confirmed queues nothing again",
      },
    ],
  ],
  [
    "reserved-withdrawn-stop-answer-lost",
    "recover-no-acceptance-late-old-accept",
    ["claude", "pi"],
    "session-idempotent accept, one Stop error reply, no native turn or card. The later old accept leaves the reply final.",
    ["recoverAttempt → finishWithdrawal"],
    [
      {
        file: claudeRouterTests,
        title: `a Send a Stop withdrew while its accept was open, whose answer never reached Dispatch, gets \${dispatchWill === "accepts" ? "the Stop's error reply once" : "no reply"} from \${after} after a restart when Dispatch finds no acceptance of it and \${dispatchWill === "accepts" ? "the dead process's accept commits after the recovery" : "refuses it for good"}`,
      },
      {
        file: piTests,
        title: `a Send a Stop withdrew whose stopped answer never reached Dispatch gets \${dispatchWill === "accepts" ? "the Stop's error reply once" : "no reply"} from \${after} after a restart when Dispatch finds no acceptance of it and \${dispatchWill === "accepts" ? "the dead process's accept commits after the recovery" : "refuses it for good"}, and never reaches Oh My Pi`,
      },
    ],
  ],
  [
    "reserved-withdrawn-stop-answer-lost",
    "recover-no-acceptance-final-accept-refusal",
    ["claude", "pi"],
    "no reply, native turn or card",
    ["recoverAttempt", "final refusal"],
    [
      {
        file: claudeRouterTests,
        title: `a Send a Stop withdrew while its accept was open, whose answer never reached Dispatch, gets \${dispatchWill === "accepts" ? "the Stop's error reply once" : "no reply"} from \${after} after a restart when Dispatch finds no acceptance of it and \${dispatchWill === "accepts" ? "the dead process's accept commits after the recovery" : "refuses it for good"}`,
      },
      {
        file: piTests,
        title: `a Send a Stop withdrew whose stopped answer never reached Dispatch gets \${dispatchWill === "accepts" ? "the Stop's error reply once" : "no reply"} from \${after} after a restart when Dispatch finds no acceptance of it and \${dispatchWill === "accepts" ? "the dead process's accept commits after the recovery" : "refuses it for good"}, and never reaches Oh My Pi`,
      },
    ],
  ],
  [
    "pi-withdrawn-record-and-error-failed",
    "later-live-heartbeat",
    pi,
    "persist the withdrawal and store one Stop error reply, with no later duplicate",
    ["withdrawHanded", "StopAnswerDue", "recoverWithdrawal"],
    [
      {
        file: piTests,
        title:
          "a Stop whose record of its withdrawal of a Send from Oh My Pi's queue and whose error reply both fail posts that error reply once from a later heartbeat of the live process while the disk %s",
      },
    ],
  ],
  [
    "restored-withdrawal-due",
    "same-withdrawal-record-fails",
    claude,
    "restore both the earlier reason and its original due state",
    ["Claude userTurnState.withdraw, one withdrawal map"],
    [
      {
        file: claudeStateTests,
        title:
          "a withdrawal read back from the file and made again with a write that fails is still owed its answer at once",
      },
    ],
  ],
  [
    "startup-not-restored",
    "relay-subscription-opens",
    ["claude", "codex"],
    "restore the router first, so a Send cannot enter the card path without acceptance",
    ["runEnvoyChannelServer: restoreTurns before restoreDelivery"],
    [
      {
        file: codexTests,
        title:
          "the Codex server's lost-accept deferral keeps native identity and recovers without a second Send",
      },
    ],
  ],
  [
    "pi-written-pictures",
    "stale-unwritten-recovery-with-pictures",
    pi,
    "settle before the picture load, so no picture is read again",
    ["handDelivery: owner read of savedSendOutcome before withDeliveredPictures"],
    [
      {
        file: piTests,
        title: `a second frame of a Send Oh My Pi wrote while the frame's recovery was open, with no Stop, hands Oh My Pi nothing again when its recovery answers the Send unwritten and the write receipt after recovery is \${receipt === "confirmed" ? "confirmed" : "still on its way"}`,
      },
    ],
  ],
  [
    "bridge-inbox-rejected",
    "redelivered-same-attempt",
    claude,
    "drop the expected row, so the frame hands the Send to the inbox again and it is written once",
    ["inject inbox branch: forgetRow on rejection"],
    [
      {
        file: claudeRouterTests,
        title:
          "in a Legion pane a Send the inbox rejected is handed to the inbox again by a redelivered frame of its attempt",
      },
    ],
  ],
  [
    "pi-withdrawn-record-failed-error-posted",
    "heartbeats-disk-recovers",
    pi,
    "record the withdrawal answered, with no `/recover` call",
    ["answerWithdrawnSend → withdrawalAnswered"],
    [
      {
        file: piTests,
        title:
          "a Stop whose record of its withdrawal of a Send from Oh My Pi's queue fails but whose error reply posts asks Dispatch nothing more of the attempt once the disk takes the record again",
      },
    ],
  ],
  [
    "pi-withdrawn-record-and-error-write-failed",
    "heartbeat-disk-still-fails",
    pi,
    "recover the owed withdrawal and store one Stop error reply, with no later duplicate",
    ["NativeWriteReceipts.send → recoverWithdrawal, despite a warned persist failure"],
    [
      {
        file: piTests,
        title:
          "a Stop whose record of its withdrawal of a Send from Oh My Pi's queue and whose error reply both fail posts that error reply once from a later heartbeat of the live process while the disk %s",
      },
    ],
  ],
  [
    "claude-held-or-confirmed",
    "stale-recovery-picture-unavailable",
    claude,
    "settle before the picture read, with no second native handoff",
    ["inject: early owner read → settleSaved"],
    [
      {
        file: claudeRouterTests,
        title: `a second frame whose stale answer meets a Send the session \${saved === "held" ? "holds unwritten" : "wrote and Dispatch confirmed"} settles with no picture read`,
      },
    ],
  ],
  [
    "accept-waiting-message-lock",
    "post-lock-check-after-minute",
    all,
    "409 `ACCEPT_STALE`, no stored acceptance and no accepted event",
    ["acceptFresh uses the post-lock statement's timestamp"],
    [
      {
        file: acceptGoTests,
        title: "TestAcceptThatWaitedForTheMessageLockPastTheMinuteIsRefusedAsStale",
      },
    ],
  ],
  [
    "pi-command-reply-pending-known",
    "heartbeat-restart-or-frame",
    pi,
    "posts that body and outcome once, without rerunning the input",
    ["savedCommandOutcome", "recoverInterruptedCommands", "answerCommand"],
    [
      {
        file: piTests,
        title: `recovers the actual slash \${name} and its outcome after its reply post fails without rerunning the input`,
      },
    ],
  ],
  [
    "pi-command-reply-pending-unknown",
    "recovery",
    pi,
    "posts the body without inventing an outcome",
    ["the same paths and optional receipt field"],
    [
      {
        file: piTests,
        title: "recovers the body of an earlier build's failed slash reply, with no outcome",
      },
    ],
  ],
  [
    "codex-frame-refusal-not-posted",
    "same-process-recovery",
    codex,
    "posts `refused` with the accepting session, once",
    ["recover", "options.reply", "postDispatchReply"],
    [
      {
        file: codexTests,
        title: `a Codex / Send whose frame's refusal failed with \${failure} is refused once by the next recovery pass, and no later pass recovers it`,
      },
    ],
  ],
  [
    "codex-command-queued-at-death",
    "restart",
    codex,
    "posts the fixed refusal with `command_outcome: refused` and never executes the command",
    ["recoverCommandReplies", "commandRecoveryAnswer"],
    [
      {
        file: codexTests,
        title: `a Codex / Send whose command was \${status} when its process died is refused once after the restart, as every Codex refusal is`,
      },
      {
        file: channelTests,
        title: `a \${host} restart settles a \${savedStatus} slash command without running or showing it`,
      },
    ],
  ],
  [
    "codex-command-started-at-death",
    "restart",
    codex,
    "posts the fixed refusal with `command_outcome: refused` and never executes the command again",
    ["the same paths"],
    [
      {
        file: codexTests,
        title: `a Codex / Send whose command was \${status} when its process died is refused once after the restart, as every Codex refusal is`,
      },
    ],
  ],
] as const satisfies readonly SourceRow[];

const occurrences = new Map<string, number>();
/** The eighty source rows, with suffixes only for repeated state/event pairs. */
export const SOURCE_ATTEMPT_CELLS: readonly AttemptCell[] = sourceRows.map(
  ([state, event, hosts, outcome, codePaths, tests]) => {
    const pair = `${state}/${event}`;
    const occurrence = (occurrences.get(pair) ?? 0) + 1;
    occurrences.set(pair, occurrence);
    return {
      key: occurrence === 1 ? pair : `${pair}/${occurrence}`,
      state,
      event,
      hosts,
      outcome,
      codePaths,
      tests,
    };
  }
);

/**
 * Occurrence bounds for one attempt, not impossibility claims. Outside-bound
 * schedules remain covered by the hosts' separate pair/repetition tests.
 * Settlement is a deterministic continuation, not another enumerated order.
 */
export const ORDER_BOUNDS = {
  initialFrames: 1,
  redeliveriesPerGeneration: [1, 1],
  recoveryPassesPerGeneration: [1, 2],
  stops: 1,
  restarts: 1,
  nativeWriteGates: 1,
  commandStarts: 1,
  commandResults: 1,
  handoffCompletionsPerGeneration: [1, 1],
  commitsPerRequest: 1,
  answersPerRequest: 1,
  relayAckDelivery: "held-at-broker-through-prefix",
} as const;
export const ORDER_EVENTS = [
  "frame",
  "redeliver",
  "pass",
  "restart",
  "stop",
  "stop-answer",
  "write",
  "unsaved-write",
  "handoff-complete",
  "command-start",
  "command-result",
  "accept",
  "answer",
  "recover",
  "reply",
  "reply-answer",
] as const satisfies readonly AttemptEvent[];
export type OrderEvent = (typeof ORDER_EVENTS)[number];
export type OrderGeneration = 0 | 1;
export type OrderRequestRoute = "accept" | "recover" | "written" | "reply";
/** A request identity names its sender and route ordinal, never the current process. */
export interface OrderRequestID {
  readonly generation: OrderGeneration;
  readonly route: OrderRequestRoute;
  readonly ordinal: number;
}
export interface OrderStep {
  readonly event: OrderEvent;
  readonly generation: OrderGeneration;
  readonly occurrence: number;
  readonly request?: OrderRequestID;
}
export type AttemptOrder = readonly OrderStep[];
export interface OrderVariant {
  readonly host: AttemptHost;
  readonly kind: AttemptKind;
  readonly mode: AttemptHandoffMode;
}
type CommandState = "none" | "queued" | "running" | "ran" | "not-sent" | "unknown" | "refused";
type StoredOutcome =
  | "none"
  | "withdrawn"
  | "stop-error"
  | "ran"
  | "not-sent"
  | "unknown"
  | "refused";
interface ModelRequest {
  id: OrderRequestID;
  committed: boolean;
  purpose: StoredOutcome | "written";
  snapshotAccepted: boolean;
  snapshotSettled: boolean;
  afterNoAcceptance: boolean;
  entry: "frame" | "pass" | "receipt" | "command";
}
/**
 * A finite reference state. Distinct prefixes may reach the same state, but the
 * iterator still emits BOTH prefixes and all of their suffixes. State sharing is
 * used only to count paths and check the complete finite graph without materializing
 * its potentially enormous path tree.
 */
export interface OrderModelState {
  generation: OrderGeneration;
  framed: boolean;
  redeliveries: [number, number];
  passes: [number, number];
  handoffs: [number, number];
  used: number;
  accepted: boolean;
  written: boolean;
  /** Dispatch committed a `/written`: a server fact the host learns only from an answer. */
  receipt: boolean;
  /** The host knows Dispatch holds the write receipt or the attempt's outcome. */
  confirmed: boolean;
  unacceptedPathTaken: boolean;
  ready: boolean;
  frameHolds: boolean;
  hostHandoffComplete: boolean;
  relayAckCommitted: boolean;
  withdrawn: boolean;
  stopGeneration: number;
  stopAnswerPending: boolean;
  stopDue: boolean;
  command: CommandState;
  restoredCommand: boolean;
  commandAnswered: boolean;
  commandRuns: 0 | 1;
  /** What Dispatch stored as the attempt's outcome, the Stop's answer's withdrawal among them: a
   *  server fact the host learns only from an answer (`confirmed`). */
  stored: StoredOutcome;
  replyPosts: number;
  owner: boolean;
  /**
   * A pass that started its step at once still runs it, so the host's public recovery entry
   * coalesces a later pass: Claude's and Codex's `recovering` promise, Oh My Pi's `sending`
   * receipt. A step that waited queued started after its pass returned, and holds nothing.
   */
  passHolds: boolean;
  queue: ("frame" | "pass" | "written")[];
  requests: ModelRequest[];
  ordinals: number[];
}
const gateBits = { stop: 1, write: 2, "command-start": 4, "command-result": 8 } as const;
export function initialOrderState(): OrderModelState {
  return {
    generation: 0,
    framed: false,
    redeliveries: [0, 0],
    passes: [0, 0],
    handoffs: [0, 0],
    used: 0,
    accepted: false,
    written: false,
    receipt: false,
    confirmed: false,
    unacceptedPathTaken: false,
    ready: false,
    frameHolds: false,
    hostHandoffComplete: false,
    relayAckCommitted: false,
    withdrawn: false,
    stopGeneration: -1,
    stopAnswerPending: false,
    stopDue: false,
    command: "none",
    restoredCommand: false,
    commandAnswered: false,
    commandRuns: 0,
    stored: "none",
    replyPosts: 0,
    owner: false,
    passHolds: false,
    queue: [],
    requests: [],
    ordinals: Array<number>(8).fill(0),
  };
}
const routes: readonly OrderRequestRoute[] = ["accept", "recover", "written", "reply"];
function addRequest(
  state: OrderModelState,
  route: OrderRequestRoute,
  entry: ModelRequest["entry"],
  purpose: ModelRequest["purpose"] = "none",
  afterNoAcceptance = false
): void {
  const slot = state.generation * routes.length + routes.indexOf(route);
  // Every slot starts at 0 (`initialOrderState`).
  const ordinal = (state.ordinals[slot] ?? 0) + 1;
  state.ordinals[slot] = ordinal;
  state.requests.push({
    id: { generation: state.generation, route, ordinal },
    committed: false,
    purpose,
    entry,
    afterNoAcceptance,
    snapshotAccepted: state.accepted,
    snapshotSettled: state.stored !== "none" || state.receipt,
  });
  if (route === "reply") state.replyPosts++;
  state.owner = true;
}
/**
 * What an Oh My Pi recovery pass walks, as its heartbeat and its startup recovery do
 * (`flushReceipts`, `recoverInterruptedCommands`): a withdrawal whose Stop answer is owed and not
 * yet finished, a saved native write not yet confirmed, and a restored command with no answer. A
 * clean accepted or reserved receipt, and a withdrawal whose answer is not owed yet, are not
 * walked.
 */
function piPassWalks(state: OrderModelState): boolean {
  return (
    (state.withdrawn && state.stopDue && !state.confirmed) ||
    (state.written && !state.confirmed) ||
    (state.restoredCommand &&
      state.command !== "none" &&
      !state.withdrawn &&
      !state.commandAnswered)
  );
}
/** Drain owner work only to a real external boundary; queued passes remain separate entries. */
function pump(state: OrderModelState, variant: OrderVariant): void {
  while (!state.owner && state.queue.length > 0) {
    const entry = state.queue.shift();
    if (entry === undefined) break;
    // Another queued action takes the owner, so the pass that held it has ended. A native
    // receipt a write queued leaves the flag: a pass coalesced meanwhile would find it confirmed.
    if (entry !== "written") state.passHolds = false;
    if (entry === "written") {
      // The host's own knowledge decides, never Dispatch's commit of a dead process's request.
      if (!state.confirmed) {
        addRequest(state, "written", "receipt", "written");
        return;
      }
      continue;
    }
    if (
      state.restoredCommand &&
      state.command !== "none" &&
      !state.withdrawn &&
      !state.commandAnswered
    ) {
      if (state.command === "queued") state.command = "not-sent";
      addRequest(state, "reply", "command", state.command as StoredOutcome);
      return;
    }
    // Only an answer tells the host what Dispatch holds (`confirmed`): its record of a Stop's
    // answer, which went out on the agent stream, is not host knowledge, so a frame or pass of a
    // withdrawn attempt asks Dispatch.
    if (state.frameHolds || state.commandAnswered || state.confirmed) continue;
    if (variant.host === "pi") {
      // Oh My Pi's frame reads its saved withdrawal before it asks anything: while the Stop's
      // answer is not owed, the frame settles with no request.
      if (entry === "frame" && state.withdrawn && !state.stopDue) continue;
      // Its pass reads the receipt when its turn comes: a saved write is confirmed directly, with
      // no recovery read, and only a withdrawal whose answer is owed is asked of Dispatch.
      if (entry === "pass") {
        if (state.written) {
          addRequest(state, "written", "receipt", "written");
          return;
        }
        if (!(state.withdrawn && state.stopDue)) continue;
      }
    }
    if (
      variant.kind === "command" &&
      state.command !== "none" &&
      !state.restoredCommand &&
      !state.withdrawn
    )
      continue;
    if (state.unacceptedPathTaken) {
      if (entry === "frame" || (state.withdrawn && state.stopDue))
        addRequest(state, "accept", entry, "none", true);
      continue;
    }
    const first = state.ordinals[0] === 0 && state.generation === 0;
    addRequest(state, first ? "accept" : "recover", entry);
  }
  if (!state.owner) state.passHolds = false;
}
function acceptAnswer(state: OrderModelState, request: ModelRequest, variant: OrderVariant): void {
  if (request.id.route === "accept" && request.afterNoAcceptance) state.unacceptedPathTaken = true;
  if (request.id.route === "recover" && !request.snapshotAccepted) {
    addRequest(state, "accept", request.entry, "none", true);
    return;
  }
  if (request.snapshotSettled) {
    state.confirmed = true;
    state.hostHandoffComplete = true;
    return;
  }
  if (state.withdrawn) {
    if (state.stopDue && state.stored === "none")
      addRequest(state, "reply", "receipt", "stop-error");
    else state.hostHandoffComplete = true;
    return;
  }
  if (state.written) {
    // The answer's snapshot shows the receipt pending, so the host confirms its saved write,
    // even where a dead process's `/written` has committed since: no answer told this one.
    // Recovery recreates that confirmation rather than wait for a second native row. The
    // recovering frame or pass posts it inside its own owned action, ahead of anything queued.
    addRequest(state, "written", "receipt", "written");
    return;
  }
  if (state.ready && state.hostHandoffComplete) {
    // Claude Code and Codex claim a recovering frame's handoff inside its owned action
    // (acceptUserTurn); recoveryStep then leaves the passes queued behind that frame alone.
    // Oh My Pi's frame has its own shorter claim and its heartbeat walks no clean reservation.
    if (request.entry === "frame" && variant.host !== "pi") state.frameHolds = true;
    return;
  }
  if (variant.kind === "command") {
    if (variant.host === "codex") {
      state.command = "refused";
      addRequest(state, "reply", "command", "refused");
    } else if (request.entry === "frame") {
      state.command = "queued";
      state.ready = true;
      state.frameHolds = true;
    }
  } else if (request.entry === "frame" || variant.host === "codex") {
    state.ready = true;
    state.frameHolds = request.entry === "frame";
    // A recovery handoff owns the attempt until its queue call returns.
    if (request.entry === "pass") state.owner = true;
  }
}
/**
 * One call of the host's public recovery entry. It is coalesced while an earlier pass still runs
 * the step it started at once, and `recoverOnAttempt` queues no second step while one waits for
 * the owner. A frame's recovery is the frame's own action and never coalesces with a pass. An
 * Oh My Pi pass adds nothing when its heartbeat would walk nothing (`piPassWalks`).
 */
function recoveryPass(state: OrderModelState, variant: OrderVariant): void {
  if (state.passHolds || state.queue.includes("pass")) return;
  if (variant.host === "pi" && !piPassWalks(state)) return;
  const atOnce = !state.owner;
  state.queue.push("pass");
  pump(state, variant);
  if (atOnce && state.owner) state.passHolds = true;
}

/**
 * A causal exclusion of one next step. It reads the reference state the prefix
 * reached (`modelAfter(prefix)`), not the raw prefix: an order names individual
 * requests, so a rule over the state is the same rule over every prefix reaching it.
 */
export interface ImpossibleOrder {
  readonly key: string;
  readonly hosts: readonly AttemptHost[];
  readonly kinds: readonly AttemptKind[];
  readonly reason: string;
  readonly excludes: (before: OrderModelState, step: OrderStep, variant: OrderVariant) => boolean;
}
const requestEvents: readonly OrderEvent[] = [
  "accept",
  "answer",
  "recover",
  "reply",
  "reply-answer",
];
/**
 * These rules state external causality or a missing entry point, NEVER an occurrence
 * bound or a desired outcome. The first matching rule counts a rejected step.
 */
export const IMPOSSIBLE_ORDERS: readonly ImpossibleOrder[] = [
  {
    key: "frame-first",
    hosts: all,
    kinds: ATTEMPT_KINDS,
    reason: "Nothing of the attempt exists before its initial relay frame.",
    excludes: (before, step) => !before.framed && step.event !== "frame",
  },
  {
    key: "codex-has-no-stop-entrypoint",
    hosts: codex,
    kinds: ATTEMPT_KINDS,
    reason:
      "Codex has no entry point for a queued-Send-withdrawing Stop; a native interrupt is a different event.",
    excludes: (_before, step) => step.event === "stop" || step.event === "stop-answer",
  },
  {
    key: "plain-has-no-command-api",
    hosts: all,
    kinds: ["plain"],
    reason: "A plain Send has no command host API result to release.",
    excludes: (_before, step) => step.event === "command-start" || step.event === "command-result",
  },
  {
    key: "command-has-no-native-row",
    hosts: all,
    kinds: ["command"],
    reason: "A slash Send uses command start/result rather than a native user-row handoff.",
    excludes: (_before, step) =>
      step.event === "write" || step.event === "unsaved-write" || step.event === "handoff-complete",
  },
  {
    key: "unsaved-write-needs-a-held-send",
    hosts: all,
    kinds: ["plain"],
    reason:
      "A death can interrupt only the save of a write the host made, and the host writes only a Send it holds and no Stop withdrew.",
    excludes: (before, step) =>
      step.event === "unsaved-write" && (!before.ready || before.withdrawn),
  },
  {
    key: "codex-never-executes-slash",
    hosts: codex,
    kinds: ["command"],
    reason: "Codex refuses slash Sends and invokes no command execution API.",
    excludes: (_before, step) => step.event === "command-start" || step.event === "command-result",
  },
  {
    key: "request-needs-arrival",
    hosts: all,
    kinds: ATTEMPT_KINDS,
    reason: "A commit or answer must name a request that has arrived, with its sender generation.",
    excludes: (before, step) =>
      requestEvents.includes(step.event) &&
      !before.requests.some(
        (request) =>
          request.id.generation === step.request?.generation &&
          request.id.route === step.request.route &&
          request.id.ordinal === step.request.ordinal
      ),
  },
  {
    key: "handoff-needs-return",
    hosts: all,
    kinds: ATTEMPT_KINDS,
    reason:
      "A handoff return needs a live host call; the bridge's taken answer follows its native write and confirmation.",
    excludes: (before, step, variant) =>
      step.event === "handoff-complete" &&
      (!before.ready ||
        (variant.mode === "bridge" && !before.withdrawn && !(before.written && before.confirmed))),
  },
  {
    key: "result-needs-live-command",
    hosts: all,
    kinds: ATTEMPT_KINDS,
    reason: "Only a running command in this process has a host result to release.",
    excludes: (before, step) => step.event === "command-result" && before.command !== "running",
  },
];

export interface RejectedStep {
  readonly key: string;
  readonly reason: string;
  readonly step: OrderStep;
}
export interface OrderChoices {
  readonly steps: readonly OrderStep[];
  readonly excluded: readonly RejectedStep[];
}
/** All in-bound next controls. Bounds are separate from causal exclusions. */
export function nextOrderSteps(state: OrderModelState, variant: OrderVariant): OrderChoices {
  if (!state.framed)
    return { steps: [{ event: "frame", generation: 0, occurrence: 1 }], excluded: [] };
  const generation = state.generation;
  const candidates: OrderStep[] = [];
  if (generation === 0) candidates.push({ event: "restart", generation, occurrence: 1 });
  if (
    state.redeliveries[generation] < ORDER_BOUNDS.redeliveriesPerGeneration[generation] &&
    !state.relayAckCommitted
  )
    candidates.push({ event: "redeliver", generation, occurrence: 1 });
  if (state.passes[generation] < ORDER_BOUNDS.recoveryPassesPerGeneration[generation])
    candidates.push({ event: "pass", generation, occurrence: state.passes[generation] + 1 });
  for (const event of ["stop", "write", "command-start", "command-result"] as const) {
    if ((state.used & gateBits[event]) === 0) candidates.push({ event, generation, occurrence: 1 });
  }
  // A write the process's death interrupts before the plugin saves it is the generation's restart
  // and its native write together. It is enumerated where the restored process reads the write
  // back from the host's own transcript, by the Send's tagged row, before any Stop: Claude Code's
  // bridge writes the row with the Send's message id as its uuid, and Oh My Pi tags the message
  // with that id. A bound, not an impossibility claim: a Claude Code terminal prompt's row carries
  // Claude Code's own uuid and no tag, so nothing restored reads that write back, and Codex reads
  // its marked row by a rule of its own (`hostWrote`, `packages/claude-envoy/src/codex/`).
  if (
    generation === 0 &&
    (state.used & gateBits.write) === 0 &&
    (variant.host === "pi" || (variant.host === "claude" && variant.mode === "bridge"))
  )
    candidates.push({ event: "unsaved-write", generation, occurrence: 1 });
  if (state.handoffs[generation] < 1)
    candidates.push({ event: "handoff-complete", generation, occurrence: 1 });
  if (state.stopAnswerPending && state.stopGeneration === generation)
    candidates.push({ event: "stop-answer", generation, occurrence: 1 });
  for (const request of state.requests) {
    const event =
      request.id.route === "accept"
        ? request.committed
          ? "answer"
          : "accept"
        : request.id.route === "recover"
          ? "recover"
          : request.committed
            ? "reply-answer"
            : "reply";
    candidates.push({
      event,
      generation: request.id.generation,
      occurrence: 1,
      request: request.id,
    });
  }
  const steps: OrderStep[] = [];
  const excluded: RejectedStep[] = [];
  for (const step of candidates) {
    const rule = IMPOSSIBLE_ORDERS.find(
      (rule) =>
        rule.hosts.includes(variant.host) &&
        rule.kinds.includes(variant.kind) &&
        rule.excludes(state, step, variant)
    );
    if (rule === undefined) steps.push(step);
    else excluded.push({ key: rule.key, reason: rule.reason, step });
  }
  return { steps, excluded };
}

/** The process dies and a new one restores the same directory: dead owners and host gates are
 *  abandoned, and arrived HTTP requests are retained. */
function restartProcess(state: OrderModelState, variant: OrderVariant): void {
  state.generation = 1;
  state.queue = [];
  state.owner = false;
  state.passHolds = false;
  state.ready = false;
  state.frameHolds = false;
  state.unacceptedPathTaken = false;
  state.hostHandoffComplete = false;
  state.stopAnswerPending = false;
  if (state.withdrawn) state.stopDue = true;
  // Claude Code saves that a command started, never its result: its restart answers the
  // command as interrupted. The old process's result request can still commit first.
  if (
    state.command === "running" ||
    (variant.host === "claude" && state.command === "ran" && !state.commandAnswered)
  )
    state.command = "unknown";
  state.restoredCommand = state.command !== "none" && !state.commandAnswered;
  // Oh My Pi's `session_start` restores, then at once runs the work its heartbeat runs: one
  // pass's walk that is the restart's own effect, not one of the bounded passes.
  if (variant.host === "pi") recoveryPass(state, variant);
}

/** A pure transition; request snapshots are captured at arrival, not answer release. */
export function advanceOrderState(
  previous: OrderModelState,
  step: OrderStep,
  variant: OrderVariant
): OrderModelState {
  const state = structuredClone(previous);
  if (step.request !== undefined) {
    const index = state.requests.findIndex(
      (request) =>
        request.id.generation === step.request?.generation &&
        request.id.route === step.request?.route &&
        request.id.ordinal === step.request?.ordinal
    );
    const request = state.requests[index];
    if (request === undefined) throw new Error(`Request has not arrived: ${formatOrderStep(step)}`);
    if (step.event === "accept") {
      state.accepted = true;
      request.committed = true;
      request.snapshotAccepted = true;
      request.snapshotSettled = state.stored !== "none" || state.receipt;
      return state;
    }
    if (step.event === "reply") {
      request.committed = true;
      if (request.id.route === "written") state.receipt = true;
      else if (state.stored === "none") state.stored = request.purpose as StoredOutcome;
      return state;
    }
    state.requests.splice(index, 1);
    // The server's commit survives death; its answer must never resume a dead owner.
    if (request.id.generation !== state.generation) return state;
    state.owner = false;
    if (request.id.route === "written" || request.id.route === "reply") state.confirmed = true;
    if (step.event === "answer" || step.event === "recover") acceptAnswer(state, request, variant);
    else if (request.entry === "command") {
      state.commandAnswered = true;
      state.hostHandoffComplete = true;
    }
    pump(state, variant);
    // Oh My Pi does not await its typed input: a frame's claim on a plain Send's handoff ends when
    // its handoff work returns, within this step, with the Send left in the host's queue. A frame
    // that waited behind that work found the claim and asked nothing.
    if (variant.host === "pi" && variant.kind === "plain") state.frameHolds = false;
    // Reclaiming an already completed handoff lasts only through this answer's owned work.
    if (variant.host !== "pi" && state.hostHandoffComplete) state.frameHolds = false;
    return state;
  }
  switch (step.event) {
    case "frame":
      state.framed = true;
      state.queue.push("frame");
      break;
    case "redeliver":
      state.redeliveries[state.generation]++;
      state.queue.push("frame");
      break;
    case "pass":
      state.passes[state.generation]++;
      recoveryPass(state, variant);
      break;
    case "restart":
      restartProcess(state, variant);
      break;
    case "stop": {
      state.used |= gateBits.stop;
      state.stopGeneration = state.generation;
      // The router hands a plain Send to the Claude mod as a prompt right after the frame's
      // accept answer, and the mod's Stop withdraws no prompt in flight.
      const livePrompt =
        variant.host === "claude" &&
        variant.mode === "mod-prompt" &&
        variant.kind === "plain" &&
        state.ready;
      const unstarted = state.command === "none" || state.command === "queued";
      if (!state.written && unstarted && state.stored === "none" && !livePrompt) {
        state.withdrawn = true;
        state.hostHandoffComplete = true;
        state.frameHolds = false;
        // Claude's Stop settles frames still waiting for an earlier frame's preparation.
        // A frame already preparing behind a pass keeps its own recovery step.
        if (
          variant.host === "claude" &&
          state.requests.some(
            (request) =>
              request.id.generation === state.generation &&
              request.entry === "frame" &&
              (request.id.route === "accept" || request.id.route === "recover")
          )
        )
          state.queue = state.queue.filter((entry) => entry !== "frame");
      }
      state.stopAnswerPending = true;
      break;
    }
    case "stop-answer":
      if (state.withdrawn) state.stored = "withdrawn";
      state.stopAnswerPending = false;
      break;
    case "write":
      state.used |= gateBits.write;
      if (state.ready && !state.withdrawn && !state.written) {
        state.written = true;
        state.queue.push("written");
      }
      break;
    case "unsaved-write":
      state.used |= gateBits.write;
      // The host wrote the Send's tagged row, and neither the plugin's record of the write nor its
      // receipt outlived the process: no receipt is queued, and the restored process reads the
      // row back from the host's own transcript before anything else reads its saved state.
      if (state.ready && !state.withdrawn && !state.written) state.written = true;
      restartProcess(state, variant);
      break;
    case "handoff-complete":
      state.handoffs[state.generation]++;
      state.frameHolds = false;
      state.hostHandoffComplete = true;
      // A recovery handoff has no separate HTTP answer holding the owner.
      if (!state.requests.some((request) => request.id.generation === state.generation))
        state.owner = false;
      break;
    case "command-start":
      state.used |= gateBits["command-start"];
      if (state.ready && state.command === "queued" && !state.withdrawn && !state.restoredCommand) {
        state.command = "running";
        state.commandRuns = 1;
        state.frameHolds = false;
        state.hostHandoffComplete = true;
      }
      break;
    case "command-result":
      state.used |= gateBits["command-result"];
      state.command = "ran";
      addRequest(state, "reply", "command", "ran");
      break;
  }
  pump(state, variant);
  return state;
}

export function formatOrderStep(step: OrderStep): string {
  const request = step.request;
  return request === undefined
    ? `${step.event}@${step.generation}.${step.occurrence}`
    : `${step.event}(${request.generation}/${request.route}/${request.ordinal})`;
}
export function orderStateKey(state: OrderModelState): string {
  return JSON.stringify(state);
}
export function modelAfter(
  order: AttemptOrder,
  host: AttemptHost,
  kind: AttemptKind,
  mode: AttemptHandoffMode = handoffModesFor(host)[0]
): OrderModelState {
  const variant = { host, kind, mode };
  return order.reduce(
    (state, step) => advanceOrderState(state, step, variant),
    initialOrderState()
  );
}
/** Settlement's start: an unsent Stop answer is lost, and its answer window has passed. */
export function beginOrderSettlement(previous: OrderModelState): OrderModelState {
  const state = structuredClone(previous);
  state.stopAnswerPending = false;
  state.stopDue = state.withdrawn;
  return state;
}
export interface OrderSettlementStep {
  readonly state: OrderModelState;
  /** `state` is settlement's fixed point: nothing more reaches Dispatch or the host. */
  readonly settled: boolean;
}
/**
 * One step of settlement: the commit or answer of the first held HTTP request, in arrival
 * order; with none held, the restored command's reply, the host handoff's return, the next
 * host effect, or another relay frame or recovery pass.
 */
export function settleOrderStep(
  previous: OrderModelState,
  variant: OrderVariant
): OrderSettlementStep {
  const request = previous.requests[0];
  if (request !== undefined) {
    const event =
      request.id.route === "accept"
        ? request.committed
          ? "answer"
          : "accept"
        : request.id.route === "recover"
          ? "recover"
          : request.committed
            ? "reply-answer"
            : "reply";
    const step: OrderStep = {
      event,
      generation: request.id.generation,
      occurrence: 1,
      request: request.id,
    };
    return { state: advanceOrderState(previous, step, variant), settled: false };
  }
  if (previous.restoredCommand && !previous.commandAnswered && !previous.withdrawn) {
    const state = structuredClone(previous);
    state.owner = false;
    state.queue.push("pass");
    pump(state, variant);
    return { state, settled: false };
  }
  if (
    variant.kind === "plain" &&
    previous.ready &&
    !previous.hostHandoffComplete &&
    (variant.mode !== "bridge" || previous.withdrawn || (previous.written && previous.confirmed))
  ) {
    const step: OrderStep = {
      event: "handoff-complete",
      generation: previous.generation,
      occurrence: 1,
    };
    return { state: advanceOrderState(previous, step, variant), settled: false };
  }
  if (
    previous.stored !== "none" ||
    (variant.kind === "plain" && previous.written && previous.receipt)
  ) {
    const state = structuredClone(previous);
    state.hostHandoffComplete = true;
    state.relayAckCommitted = true;
    return { state, settled: true };
  }
  if (previous.ready && !previous.withdrawn) {
    const event =
      variant.kind === "plain"
        ? "write"
        : previous.command === "running"
          ? "command-result"
          : "command-start";
    const step: OrderStep = { event, generation: previous.generation, occurrence: 1 };
    return { state: advanceOrderState(previous, step, variant), settled: false };
  }
  // An unsettled relay frame and recovery continue during settling, outside the
  // enumerated prefix. Neither re-executes a saved command or native write.
  const state = structuredClone(previous);
  state.owner = false;
  state.frameHolds = false;
  state.queue.push(state.withdrawn || state.restoredCommand ? "pass" : "frame");
  pump(state, variant);
  return { state, settled: false };
}
/** Finish held HTTP in arrival order, lose an unsent Stop answer, and expire its answer window. */
export function settleOrderState(
  previous: OrderModelState,
  variant: OrderVariant
): OrderModelState {
  let state = beginOrderSettlement(previous);
  const seen = new Set<string>();
  for (;;) {
    const key = orderStateKey(state);
    if (seen.has(key))
      throw new Error(
        `Reference settlement made no progress for ${JSON.stringify(variant)}: ${key}`
      );
    seen.add(key);
    const next = settleOrderStep(state, variant);
    if (next.settled) return next.state;
    state = next.state;
  }
}
export function stateAfter(
  prefix: AttemptOrder,
  host: AttemptHost,
  kind: AttemptKind,
  mode: AttemptHandoffMode = handoffModesFor(host)[0]
): AttemptState {
  return modelStateName(modelAfter(prefix, host, kind, mode));
}
export function modelStateName(state: OrderModelState): AttemptState {
  if (!state.framed) return "absent";
  if (state.withdrawn)
    return state.stored === "withdrawn"
      ? "withdrawn-stop-answer-recorded"
      : state.stopDue
        ? "withdrawn-stop-answer-lost"
        : "withdrawn";
  if (state.stored !== "none") return "answered";
  if (state.written) return "written";
  if (state.command === "running") return "command-started";
  if (state.command === "unknown") return "command-interrupted";
  if (state.command === "not-sent") return "command-not-started-at-restart";
  if (state.command === "ran") return "command-result-held";
  if (state.ready) return "accepted";
  return state.generation === 1 ? "restored-unwritten-no-live-hold" : "accept-open";
}

/** State/event pairs reached by the bounded order machine, not an impossible Cartesian table. */
const modelStateEvents = {
  absent: ["frame"],
  "accept-open": [
    "accept",
    "answer",
    "command-start",
    "pass",
    "redeliver",
    "reply",
    "restart",
    "stop",
    "write",
  ],
  accepted: [
    "accept",
    "answer",
    "command-start",
    "handoff-complete",
    "pass",
    "recover",
    "redeliver",
    "restart",
    "stop-answer",
    "stop",
    "unsaved-write",
    "write",
  ],
  answered: [
    "accept",
    "answer",
    "command-start",
    "pass",
    "redeliver",
    "reply-answer",
    "reply",
    "restart",
    "stop-answer",
    "stop",
  ],
  "command-interrupted": ["pass", "redeliver", "reply", "stop-answer", "stop"],
  "command-not-started-at-restart": [
    "command-start",
    "pass",
    "redeliver",
    "reply",
    "stop-answer",
    "stop",
  ],
  "command-result-held": [
    "accept",
    "answer",
    "pass",
    "redeliver",
    "reply",
    "restart",
    "stop-answer",
    "stop",
  ],
  "command-started": [
    "accept",
    "answer",
    "command-result",
    "pass",
    "redeliver",
    "restart",
    "stop-answer",
    "stop",
  ],
  "restored-unwritten-no-live-hold": [
    "accept",
    "answer",
    "command-start",
    "pass",
    "recover",
    "redeliver",
    "reply",
    "stop",
    "write",
  ],
  "withdrawn-stop-answer-lost": [
    "accept",
    "answer",
    "command-start",
    "pass",
    "recover",
    "redeliver",
    "reply-answer",
    "reply",
    "write",
  ],
  "withdrawn-stop-answer-recorded": [
    "accept",
    "answer",
    "command-start",
    "handoff-complete",
    "pass",
    "recover",
    "redeliver",
    "restart",
    "write",
  ],
  withdrawn: [
    "accept",
    "answer",
    "command-start",
    "handoff-complete",
    "pass",
    "recover",
    "redeliver",
    "restart",
    "stop-answer",
    "write",
  ],
  written: [
    "accept",
    "answer",
    "handoff-complete",
    "pass",
    "recover",
    "redeliver",
    "reply-answer",
    "reply",
    "restart",
    "stop-answer",
    "stop",
  ],
} as const satisfies Partial<Record<AttemptState, readonly OrderEvent[]>>;
const effects: Record<OrderEvent, string> = {
  frame: "Reserve the initial frame before asking Dispatch for acceptance; show no card.",
  redeliver:
    "Route a distinct frame through the same attempt owner; do not duplicate a saved write, live hold, command or withdrawal. Oh My Pi's frame of a withdrawal whose answer is not owed asks nothing.",
  pass: "Run this independently identified recovery pass under the attempt owner, reading state only when its queued action runs; add no step while an earlier pass still runs the step it started at once, or while a pass's step waits queued. An Oh My Pi pass walks only what its heartbeat walks: an owed withdrawal, an unconfirmed saved write, or a restored command with no answer.",
  restart:
    "Start a new process from saved state; abandon dead owners and host gates while retaining arrived HTTP requests. Claude Code and Codex run no pass yet; Oh My Pi runs its startup recovery at once, one pass's walk that is not a bounded pass.",
  stop: "Withdraw a Send with no saved native write, started command, known result or nonwithdrawable live host hold; save the withdrawal before the Stop answer.",
  "stop-answer":
    "Record only the actual stopped agent-stream answer's named withdrawals, preserving Not run.",
  write:
    "Attempt native progress even after Stop; never write a withdrawn Send, and write every other plain Send once.",
  "unsaved-write":
    "Read the Send's tagged row back from the host's own transcript at the restore, before any Stop: the Send counts as written, no Stop withdraws or names it, no frame hands it over again, and recovery confirms its write.",
  "handoff-complete":
    "Finish the actual host handoff separately from native transcript evidence; the bridge's taken answer follows its write and confirmation. Oh My Pi's frame claim ended already, when its handoff work returned.",
  "command-start":
    "Attempt the real command API gate without inferring execution from acceptance; saved withdrawals and spent commands never execute.",
  "command-result":
    "Post the running command's known result, which Oh My Pi saves before the post; never turn a restarted unknown result into ran, and a Claude Code restart answers the command as interrupted.",
  accept:
    "Commit exactly this request's session-idempotent acceptance, even if its sender died, leaving its answer held.",
  answer: "Answer exactly the named committed accept; a dead generation's promise remains inert.",
  recover:
    "Release this recovery request's arrival-time snapshot, then re-read saved host evidence under the owner.",
  reply:
    "Commit exactly the named receipt or reply, preserving the first stored reply and any withdrawal.",
  "reply-answer":
    "Release only this named HTTP answer to its still-live sender; a commit need not have an answer.",
};
/**
 * The `/order` cells fewer hosts' variants reach than the rule below lists: a Codex refusal
 * reply before the Send is ready, the Stop answer of a Claude mod's live prompt, which the Stop
 * does not withdraw, and a write the process's death interrupts before the plugin saves it, which
 * the orders hold only for Claude Code's bridge and Oh My Pi (`nextOrderSteps`).
 */
const orderCellHosts: Readonly<Partial<Record<string, readonly AttemptHost[]>>> = {
  "accept-open/reply": codex,
  "accepted/stop-answer": claude,
  "accepted/unsaved-write": ["claude", "pi"],
  "restored-unwritten-no-live-hold/reply": codex,
};
export const ORDER_ATTEMPT_CELLS: readonly AttemptCell[] = Object.entries(modelStateEvents).flatMap(
  ([key, events]) =>
    events.map((event) => {
      const state = key as keyof typeof modelStateEvents;
      const stopOrCommand =
        state.startsWith("command-") ||
        state.startsWith("withdrawn") ||
        event === "stop" ||
        event === "stop-answer" ||
        event === "command-start" ||
        event === "command-result";
      return {
        key: `${state}/${event}/order`,
        state,
        event,
        hosts:
          orderCellHosts[`${state}/${event}`] ??
          (stopOrCommand ? (["claude", "pi"] as const) : all),
        outcome: effects[event],
        codePaths: [],
        tests: [],
      };
    })
);
export const RECOVERY_ATTEMPT_CELLS = [
  {
    key: "reserved/recover/codex-command-refusal",
    state: "reserved",
    event: "recover",
    hosts: codex,
    outcome:
      "A recovered Codex slash Send is refused with command_outcome: refused, whether a frame or a recovery pass refuses it.",
    codePaths: ["recoverCommandReplies", "commandRecoveryAnswer"],
    tests: [
      {
        file: codexTests,
        title:
          "a Codex / Send a recovery pass recovers while its frame's accept is open is refused once",
      },
      {
        file: codexTests,
        title: `a Codex / Send whose frame's refusal failed with \${failure} is refused once by the next recovery pass, and no later pass recovers it`,
      },
      {
        file: codexTests,
        title: `a Codex / Send whose command was \${status} when its process died is refused once after the restart, as every Codex refusal is`,
      },
    ],
  },
  {
    key: "withdrawn-command/recovery/pi",
    state: "withdrawn-command",
    event: "recovery",
    hosts: pi,
    outcome:
      "Command recovery respects a saved withdrawal: no command reply or execution; keep the recorded Stop answer or post its error if lost.",
    codePaths: ["recoverInterruptedCommands", "recoverWithdrawal"],
    tests: [
      {
        file: piTests,
        title: `a restored withdrawn command leaves its Stop answer to withdrawal recovery through \${route}`,
      },
      {
        file: piTests,
        title:
          "a slash input a Stop withdrew while the host prepared it gets no recovered command reply",
      },
    ],
  },
  {
    key: "restored-unwritten-no-live-hold/stop",
    state: "restored-unwritten-no-live-hold",
    event: "stop",
    hosts: ["claude", "pi"],
    outcome:
      "A Stop withdraws a restored Send with no saved write, durable command start or result, or live host hold; its answer names the Send and Dispatch records Not run.",
    codePaths: [],
    tests: [
      {
        file: claudeOrderTests,
        title: `a Stop before any restarted frame withdraws the restored Send (\${variant.kind}/\${variant.mode})`,
      },
      {
        file: piOrderTests,
        title: `\${kind}: a Stop before any restarted frame withdraws the restored reservation`,
      },
      {
        file: piOrderTests,
        title: "a Stop before any restarted frame withdraws an accepted plain Send",
      },
      {
        file: piTests,
        title: "a restored unwritten Send is withdrawn while its recovery answer is held",
      },
      {
        file: piReceiptTests,
        title:
          "a restored Send never written stays a Stop candidate, and the scan reads no row older than its first handled record",
      },
      {
        file: orderTests,
        title:
          "Stop before a host effect stays schedulable, including before the restored process's first pass",
      },
    ],
  },
  {
    key: "restored-written-unsaved/stop",
    state: "restored-written-unsaved",
    event: "stop",
    hosts: ["claude", "pi"],
    outcome:
      "Claude Code's bridge and Oh My Pi read the restored Send's tagged row before Stop. The Send counts as written even if the plugin never saved its write: Stop neither withdraws nor names it, no frame hands it over again, and recovery confirms it. The bridge's row names no attempt, so Dispatch must authorize that attempt first. An unreadable transcript proves no Send unwritten. Codex keeps its own rule; a Claude Code terminal prompt has no tag.",
    codePaths: [
      "restoreTurns",
      "readClaudeNativeUserRows",
      "userTurnState",
      "NativeWriteReceipts.restore",
      "writtenUserTurnAttempts",
    ],
    tests: [
      {
        file: orderTests,
        title:
          "a write whose save the process's death interrupts counts as written after the restart: the Stop names it not, and recovery confirms it",
      },
      {
        file: claudeOrderTests,
        title:
          "a bridge write whose save death interrupts is restored before a Stop and confirmed by recovery",
      },
      {
        file: claudeRestoreTests,
        title: `restore reads native rows before routing and fails closed only for candidates (\${mode})`,
      },
      {
        file: piOrderTests,
        title:
          "a tagged write whose save death interrupts is restored before a Stop and confirmed at startup",
      },
      {
        file: piReceiptTests,
        title:
          "a restored Send whose tagged row stands before a compaction is no Stop candidate and is confirmed only through recovery",
      },
    ],
  },
  {
    key: "codex-held-unwritten/admission-unavailable-recovery",
    state: "codex-held-unwritten",
    event: "admission-unavailable-recovery",
    hosts: codex,
    outcome:
      "The saved Codex host hold wins over later admission unavailability: no refusal or second queue, and the eventual native write is confirmed.",
    codePaths: ["codex-user-turns.ts handoff"],
    tests: [
      {
        file: codexTests,
        title: `\${path} neither refuses nor queues again a Send Codex holds while its hook is unavailable, and its write receipt is posted once`,
      },
    ],
  },
  {
    key: "codex-held-unwritten/admission-unavailable-frame",
    state: "codex-held-unwritten",
    event: "admission-unavailable-frame",
    hosts: codex,
    outcome:
      "The second frame preserves Codex's saved unwritten hold despite unavailable admission: no refusal or second queue, and the native write is eventually confirmed.",
    codePaths: ["codex-user-turns.ts prepare"],
    tests: [
      {
        file: codexTests,
        title: `\${path} neither refuses nor queues again a Send Codex holds while its hook is unavailable, and its write receipt is posted once`,
      },
    ],
  },
  {
    key: "handled-live-written-or-withdrawn/malformed-frame",
    state: "handled-live-written-or-withdrawn",
    event: "malformed-frame",
    hosts: all,
    outcome:
      "A malformed frame naming an already-handled attempt does not replace its saved hold, native write or withdrawal with a malformed-input failure.",
    codePaths: ["envoy-channel-server.ts rejectedDelivery", "extensions/envoy.ts rejectedDelivery"],
    tests: [
      {
        file: claudeRouterTests,
        title: `a malformed frame reads \${evidence} evidence under the attempt owner before refusing`,
      },
      {
        file: piTests,
        title: `a malformed Pi frame reads \${evidence} evidence under the attempt owner before refusing`,
      },
    ],
  },
  {
    key: "reserved-marker-pruned/queue-bound",
    state: "reserved-marker-pruned",
    event: "queue-bound",
    hosts: claude,
    outcome:
      "The queue bound preserves the reservation's saved native, confirmed or held outcome even when its bounded handled marker was pruned.",
    codePaths: ["envoy-channel-server.ts refuseFull"],
    tests: [
      {
        file: claudeRouterTests,
        title: "queue-full admission recovers a saved write whose handled marker was pruned",
      },
    ],
  },
  {
    key: "accept-open/queue-bound",
    state: "accept-open",
    event: "queue-bound",
    hosts: claude,
    outcome:
      "A queue-bound refusal takes the attempt owner and re-reads saved outcomes; it cannot race the first accept outside that owner.",
    codePaths: ["envoy-channel-server.ts refuseFull"],
    tests: [
      {
        file: claudeRouterTests,
        title:
          "queue-full admission waits for the owner and reads the reservation an earlier action leaves",
      },
    ],
  },
  {
    key: "pi-restored-withdrawal-pending-command/recovery",
    state: "pi-restored-withdrawal-pending-command",
    event: "recovery",
    hosts: pi,
    outcome:
      "The restored native withdrawal wins over the unfinished pending command: withdrawal recovery posts the Stop error when owed, never a moved-command reply or execution.",
    codePaths: ["recoverInterruptedCommands", "handDelivery", "recoverWithdrawal"],
    tests: [
      {
        file: piTests,
        title: `a restored withdrawn command leaves its Stop answer to withdrawal recovery through \${route}`,
      },
      {
        file: piTests,
        title:
          "a restored pending shell command whose Send a saved Stop withdrawal names runs nothing when its launch waits behind that withdrawal's recovery",
      },
    ],
  },
  {
    key: "pi-restored-withdrawal-spent-command/recovery",
    state: "pi-restored-withdrawal-spent-command",
    event: "recovery",
    hosts: pi,
    outcome:
      "The restored native withdrawal wins over the unfinished spent command: withdrawal recovery posts the Stop error when owed, never an unknown-result command reply or execution.",
    codePaths: ["recoverInterruptedCommands", "handDelivery", "recoverWithdrawal"],
    tests: [
      {
        file: piTests,
        title: `a restored withdrawn command leaves its Stop answer to withdrawal recovery through \${route}`,
      },
    ],
  },
  {
    key: "command-result-stored/stop-answer",
    state: "command-result-stored",
    event: "stop-answer",
    hosts: ["claude", "pi"],
    outcome:
      "A started or result-bearing command is not an unstarted Send: the host omits it from withdrawn Send IDs, and Dispatch skips an attempt with a stored reply or command_outcome, preserving its reply and ran outcome.",
    codePaths: ["recordWithdrawals"],
    tests: [
      {
        file: stopOrderGoTests,
        title: "TestAStopAfterTheSessionsReplyLeavesTheReplyAndWithdrawsNothing",
      },
      {
        file: piTests,
        title: `Stop interrupts a command's queued prompt without withdrawing its \${posting} result`,
      },
      {
        file: orderTests,
        title:
          "queued, started and completed commands recover differently, and a started command is not an unstarted Stop candidate",
      },
    ],
  },
  {
    key: "withdrawn-command-result-pending/reply",
    state: "withdrawn-command-result-pending",
    event: "reply",
    hosts: ["claude", "pi"],
    outcome:
      "A recorded withdrawal is first: a later body reply or command_outcome stores nothing, so the withdrawal remains Not run with no later reply or outcome.",
    codePaths: ["answerMessageDelivery"],
    tests: [
      { file: stopOrderGoTests, title: "TestAReplyAfterAStopWithdrewTheAttemptStoresNothing" },
    ],
  },
] as const satisfies readonly AttemptCell[];
export const ATTEMPT_CELLS: readonly AttemptCell[] = [
  ...SOURCE_ATTEMPT_CELLS,
  ...ORDER_ATTEMPT_CELLS,
  ...RECOVERY_ATTEMPT_CELLS,
];
/** The native command fixture's output, fixed before any host posts or saves its reply. */
export const ORDER_COMMAND_OUTPUT = "the command's output";
export type AttemptSees =
  | "delivered"
  | "not-run"
  | "stop-failed"
  | "command-answered"
  | "refused"
  | "result-unknown";
export interface AttemptExpectation {
  readonly sees: AttemptSees;
  readonly dispatch: {
    readonly accepted: boolean;
    readonly writeReceipt: "written" | "none";
    readonly stored: "none" | "withdrawn" | "stop-error" | "reply" | "refusal";
    readonly commandOutcome: "ran" | "refused" | "not_sent" | null;
    readonly commandResult: string | null;
  };
  readonly written: 0 | 1;
  readonly cards: 0;
  readonly replyPosts: number;
  readonly commandRuns: 0 | 1;
}
export interface OrderOutcome {
  readonly key: string;
  readonly cells: readonly string[];
  readonly hosts: readonly AttemptHost[];
  readonly kinds: readonly AttemptKind[];
  readonly modes: readonly AttemptHandoffMode[];
  readonly when: (settled: OrderModelState) => boolean;
  readonly expect: AttemptExpectation;
}
export function modelExpectation(state: OrderModelState): AttemptExpectation {
  const stored = state.stored;
  let sees: AttemptSees = "delivered";
  if (stored === "withdrawn") sees = "not-run";
  else if (stored === "stop-error") sees = "stop-failed";
  else if (stored === "refused") sees = "refused";
  else if (stored === "unknown") sees = "result-unknown";
  else if (stored === "ran" || stored === "not-sent") sees = "command-answered";
  return {
    sees,
    dispatch: {
      accepted: state.accepted,
      writeReceipt: state.receipt ? "written" : "none",
      stored:
        stored === "ran" || stored === "not-sent" || stored === "unknown"
          ? "reply"
          : stored === "refused"
            ? "refusal"
            : stored,
      commandOutcome:
        stored === "ran"
          ? "ran"
          : stored === "refused"
            ? "refused"
            : stored === "not-sent"
              ? "not_sent"
              : null,
      commandResult: stored === "ran" ? ORDER_COMMAND_OUTPUT : null,
    },
    written: state.written ? 1 : 0,
    cards: 0,
    replyPosts: state.replyPosts,
    commandRuns: state.commandRuns,
  };
}
const outcomeCells: Record<StoredOutcome, readonly string[]> = {
  none: ["reserved/recover-200-unwritten", "written/heartbeat", "restored-written-unsaved/stop"],
  withdrawn: [
    "restored-unwritten-no-live-hold/stop",
    "withdrawn-stop-answer-recorded/frame-or-recovery-after-restart",
  ],
  "stop-error": [
    "withdrawn-stop-answer-lost/recovery-after-restart",
    "withdrawn-command/recovery/pi",
  ],
  refused: ["reserved/recover/codex-command-refusal"],
  ran: ["pi-command-reply-pending-known/heartbeat-restart-or-frame"],
  "not-sent": ["accepted/restart/order"],
  unknown: ["command-started/restart/order"],
};
/** One stored outcome and exact post count per row; no first-match/default escape hatch. */
export const ORDER_OUTCOMES: readonly OrderOutcome[] = ATTEMPT_HOSTS.flatMap((host) =>
  ATTEMPT_KINDS.flatMap((kind) =>
    handoffModesFor(host).flatMap((mode) =>
      (["none", "withdrawn", "stop-error", "ran", "not-sent", "unknown", "refused"] as const)
        .filter((stored) =>
          host === "codex"
            ? stored === (kind === "plain" ? "none" : "refused")
            : kind === "plain"
              ? ["none", "withdrawn", "stop-error"].includes(stored)
              : stored !== "none" && stored !== "refused"
        )
        .flatMap((stored) =>
          Array.from(
            { length: stored === "none" || stored === "withdrawn" ? 1 : 2 },
            (_, index) => {
              const replyPosts = stored === "none" || stored === "withdrawn" ? 0 : index + 1;
              const sample = initialOrderState();
              sample.accepted = true;
              sample.stored = stored;
              sample.written = kind === "plain" && stored === "none";
              sample.receipt = sample.written;
              sample.replyPosts = replyPosts;
              sample.commandRuns = stored === "ran" || stored === "unknown" ? 1 : 0;
              return {
                key: `${host}/${kind}/${mode}/${stored}/${replyPosts}`,
                cells: outcomeCells[stored],
                hosts: [host],
                kinds: [kind],
                modes: [mode],
                when: (final: OrderModelState) =>
                  final.stored === stored && final.replyPosts === replyPosts,
                expect: modelExpectation(sample),
              };
            }
          )
        )
    )
  )
);
export function expectedOutcome(
  order: AttemptOrder,
  host: AttemptHost,
  kind: AttemptKind,
  mode: AttemptHandoffMode = handoffModesFor(host)[0],
  reference: OrderModelState = modelAfter(order, host, kind, mode)
): Pick<OrderOutcome, "key" | "expect"> {
  const final = settleOrderState(reference, { host, kind, mode });
  const rows = ORDER_OUTCOMES.filter(
    (row) =>
      row.hosts.includes(host) &&
      row.kinds.includes(kind) &&
      row.modes.includes(mode) &&
      row.when(final)
  );
  const [row] = rows;
  if (row === undefined || rows.length !== 1)
    throw new Error(
      `${rows.length} outcomes for ${host}/${kind}/${mode}: ${order.map(formatOrderStep).join(" → ")}`
    );
  return { key: row.key, expect: row.expect };
}
export function cellBefore(
  prefix: AttemptOrder,
  step: OrderStep,
  host: AttemptHost,
  kind: AttemptKind,
  mode: AttemptHandoffMode = handoffModesFor(host)[0]
): AttemptCell {
  const state = stateAfter(prefix, host, kind, mode);
  const cell = ORDER_ATTEMPT_CELLS.find(
    (cell) => cell.state === state && cell.event === step.event
  );
  if (cell === undefined) throw new Error(`No cell for ${state}/${step.event}`);
  return cell;
}
