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
    "The host wrote the restored Send's own row into its transcript, and the process died before the plugin saved the write. Claude Code's guarded bridge writes that row under the attempt's exact UUID; Oh My Pi tags it.",
  "claude-write-unknown":
    "Claude Code's bridge evidence of the reserved Send cannot be tied to its attempt (`UserTurnState.writeUnknown`): a row or the answer `taken` under its message's legacy UUID alone, which Dispatch's thread has not shown to hold this one attempt, or a guarded bridge's hold of its line for an earlier release's row or line of the message, which proves no write.",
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
  "retried-turn":
    "The person's retry opened attempt 2 of the message, and Dispatch refused it nothing: it is the session's turn once no other attempt holds the message's acceptance.",
  "retried-card":
    "Dispatch refused attempt 2 for good (409 ACCEPT_ALREADY_ACCEPTED: attempt 1 holds the message's one acceptance), and the session shows its frame as a card.",
  "retried-restored-older":
    "The restored attempt 1 has no saved outcome or live hold, beside the person's retry, attempt 2.",
  "retried-after-withdrawal":
    "Dispatch holds the Stop's withdrawal of attempt 1, and the person's retry opened attempt 2.",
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
    "The relay delivers a second frame of the same attempt, a new delivery under an Envoy event id of its own, in the live or restored process; settlement's frames are the broker's redeliveries, each under the event id of the frame it sends again.",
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
  "thread-read":
    "Dispatch answers the session's read of the message's thread (`getMessageThread`), which waited outside the attempt's owner.",
  retry:
    "The person retries the Send as an Aside: Dispatch opens attempt 2 of the message to the same session, and the relay delivers attempt 2's one frame to the live process. It is an Aside because Dispatch keys a message's send by message and mode, the same for every attempt (the send's `key` in `deliverMessageResuming`, `packages/envoy/internal/dispatch/api/message_delivery.go`), so a retry in the Send's own mode repeats its dedupe key, which the stream and the host drop as a repeat inside the duplicate window (`DELIVERY_DUPLICATE_WINDOW_MS` in `packages/contracts/src/dispatch-api-limits.ts`).",
  "agent-reply":
    "The agent answers the Send with `dispatch message --in-reply-to`, whose post names attempt 1.",
  "restart-within-bound":
    "The process dies and a new process restores the same directory before the bound of any Send the dead one handed over has passed.",
  clock:
    "The host's clock moves past the bound of every Send handed over so far: each wait for a Send's bound ends.",
  "write-unanswered":
    "The host's write of the plain Send it was handed ends with no answer: the connection to the bridge ends before the bridge answers the line, or the mod's answer to the prompt is late and never comes; the host may still hold the Send.",
  "write-not-taken":
    "The released bridge writes the plain Send's line, and the step ends before Claude Code takes it: the bridge answers that Claude Code did not take the delivery, though the line may have been written and its row may still come.",
  "stop-save-fails":
    "The disk refuses every save of the session's turn file, and the person presses Stop: the save of the Stop's records fails, and goes again after a wait, as often as it takes, while the records stay in memory.",
  "saves-land":
    "The disk takes the turn file's saves again, and the next save of a Stop's records lands.",
  "restart-read-fails":
    "The process dies and a new process restores the same directory before any Send's bound has passed, and its read of Claude Code's transcript fails; the next read, which a recovery pass makes first, succeeds.",
  "line-unreached":
    "The bridge's line of the plain Send is out of a Stop's reach: still on its way to the bridge, or being taken by Claude Code as the cancel comes, so the next Stop's cancel withdraws nothing of it.",
  "request-not-sent":
    "The mod's write request of the plain Send it was handed never leaves the plugin's link, as where the mod is unbound past the request's timeout: the mod never saw it, so it wrote nothing.",
  "broker-redeliver":
    "The broker sends again the oldest frame of attempt 1 no ACK reached it for, under that frame's own Envoy event id, in the live process.",
  "redeliver-unnamed":
    "The relay delivers a frame of attempt 1 that carries no Envoy event id, in the live process.",
  "handed-save-held":
    "The disk holds every save of the session's turn file in flight, the hand-over's save of the Send's handed record first, until they land.",
  "handed-save-lands": "The saves of the session's turn file the disk held land.",
  "taken-row-unsaved":
    "The bridge that takes receipts answers the plain Send's line taken under a row id of its own, whose save this session cannot make, then sends its settled line, which saves that row.",
  "line-refused":
    "The bridge that takes receipts refuses the plain Send's line with no code, having written nothing of it.",
} as const;

export type AttemptState = keyof typeof ATTEMPT_STATES;
export type AttemptEvent = keyof typeof ATTEMPT_EVENTS;
export const ATTEMPT_HOSTS = ["claude", "codex", "pi"] as const;
export type AttemptHost = (typeof ATTEMPT_HOSTS)[number];
export const ATTEMPT_KINDS = ["plain", "command"] as const;
export type AttemptKind = (typeof ATTEMPT_KINDS)[number];
export const ATTEMPT_HANDOFF_MODES = [
  "bridge",
  "mod-prompt",
  "released",
  "receipts",
  "not-applicable",
] as const;
export type AttemptHandoffMode = (typeof ATTEMPT_HANDOFF_MODES)[number];
/** Each host's production handoff paths: Claude has two, and the other hosts one native path.
 *  The first is a host's default, so no list is empty. */
const HOST_HANDOFF_MODES = {
  claude: ["bridge", "mod-prompt"],
  codex: ["not-applicable"],
  pi: ["not-applicable"],
} as const satisfies Record<AttemptHost, readonly [AttemptHandoffMode, ...AttemptHandoffMode[]]>;
/** The handoff paths only named orders take (`labelledOrder`), which no cover enumerates: Claude
 *  Code's released bridge, which takes no receipts and writes each Send's row under an id of its
 *  own (`InboxRows` `message`), so only the row's words tie it to the Send; and the bridge that
 *  takes receipts, beside which the session keeps each reservation's receipt and no records. */
const NAMED_HANDOFF_MODES = {
  claude: ["released", "receipts"],
  codex: [],
  pi: [],
} as const satisfies Record<AttemptHost, readonly AttemptHandoffMode[]>;
/** Claude Code's panes, whose bridge holds a Send's line until Claude Code takes it. */
function inPane(variant: OrderVariant): boolean {
  return variant.mode === "bridge" || variant.mode === "released" || variant.mode === "receipts";
}
/** The handoffs that tie a Send's row to it by its words alone: the mod's, and the released
 *  bridge's. */
function byWords(variant: OrderVariant): boolean {
  return variant.mode === "mod-prompt" || variant.mode === "released";
}
/** A host's production handoff paths (`HOST_HANDOFF_MODES`), its default first. */
export function handoffModesFor(
  host: AttemptHost
): readonly [AttemptHandoffMode, ...AttemptHandoffMode[]] {
  return HOST_HANDOFF_MODES[host];
}
/** A variant a host runs, as `host/kind/mode`, its mode one of that host's own. */
type AttemptVariantKey = {
  [Host in AttemptHost]: `${Host}/${AttemptKind}/${(typeof HOST_HANDOFF_MODES)[Host][number]}`;
}[AttemptHost];
/** The key of the variant `host`, `kind`, `mode`, `mode` being one of the host's own
 *  (`handoffModesFor`). */
function attemptVariantKey(
  host: AttemptHost,
  kind: AttemptKind,
  mode: AttemptHandoffMode
): AttemptVariantKey {
  return `${host}/${kind}/${mode}` as AttemptVariantKey;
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
const claudeAttemptRowTests = "packages/claude-envoy/tests/restored-attempt-rows.test.ts";
const claudeInboxTests = "packages/claude-envoy/tests/legion-inbox.test.ts";
const channelTests = "packages/claude-envoy/tests/envoy-channel-server.test.ts";
const codexTests = "packages/claude-envoy/tests/codex-session.test.ts";
const codexOrderTests = "packages/claude-envoy/tests/attempt-orders-codex.test.ts";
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
    "one save for the Stop's withdrawals, covers and marks; a save that fails keeps each in memory and goes again until one lands; the Stop's answer names each only then, with no error reply, and where they land only past the Stop's switch point no answer goes out and each withdrawn Send gets the Stop's error reply",
    ["user-turn-state.ts stopRecordsSave", "envoy-channel-server.ts finish"],
    [
      {
        file: claudeStateTests,
        title:
          "the withdrawals made before a save share it, and a save that fails keeps each of them and goes again until one lands",
      },
      {
        file: claudeStopTests,
        title:
          "a Stop whose save of its withdrawal of a waiting Send fails names the Send once a later save lands, with no error reply",
      },
      {
        file: claudeStopTests,
        title: `a Stop whose save of its cover fails answers once a later save lands, and the covered Send is handed over no more after a session restart, its cannot-tell reply at its bound (\${receiptBridge ? "beside a bridge that takes receipts" : "where records are kept"})`,
      },
      {
        file: claudeStopTests,
        title:
          "a Stop whose records are on disk only past its switch point sends no answer, and each Send it withdrew gets the Stop's error reply once, the covered Send none",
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
    "withdrawn from Oh My Pi's queue by the Stop alone, named once in the Stop's answer",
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
    "nothing handed: the Stop records the withdrawal (`withdrawHanded`), and the handoff reads it under the owner",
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
    [
      "finishWithdrawal (Claude Code keeps the saved Stop-answer window; Oh My Pi owes the error at restore)",
    ],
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
    "in a session that keeps records, keep the withdrawal as it was, its reason and its due state, while its save goes again until it lands",
    ["Claude recordTurnState withdraw, stopRecordsSave"],
    [
      {
        file: claudeStateTests,
        title:
          "a withdrawal read back from the file and made again with a save that fails is still owed its answer at once, also once the save lands",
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
    "drop the expected row, so the frame hands the Send to the inbox again and it is written once; a guarded bridge's hold of the line (`legacy_unknown`, `superseded`) is no such rejection: it wrote nothing and proves no write, and no frame hands that Send over again (`claude-write-unknown/stop`)",
    [
      "inject inbox branch: forgetRow on rejection",
      "inject inbox branch: InboxLegacyConflictError → UserTurnState.legacyConflict",
    ],
    [
      {
        file: claudeRouterTests,
        title:
          "in a Legion pane a Send the inbox rejected is handed to the inbox again by a redelivered frame of its attempt",
      },
      {
        file: claudeInboxTests,
        title: `a guarded bridge's \${code} answer rejects with its code, apart from a refusal`,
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
 * Occurrence bounds every host's orders share, not impossibility claims; each host's driver
 * declares the bounds of the events an order repeats (`ORDER_DRIVERS`). Outside-bound
 * schedules remain covered by the hosts' separate pair/repetition tests.
 * Settlement is a deterministic continuation, not another enumerated order.
 * The person's one retry opens a second attempt of the same message to the same session, as an
 * Aside: Dispatch keys a message's send by message and mode (the send's `key` in
 * `deliverMessageResuming`, `message_delivery.go`), so
 * a retry in the first attempt's mode repeats that frame's dedupe key and never reaches the
 * session inside the duplicate window (`DELIVERY_DUPLICATE_WINDOW_MS`), while a mode change is a
 * frame of its own. Its
 * requests, and the agent's own reply, commit and answer at arrival, in arrival order, inside the
 * step that sent them, so only the first attempt's requests interleave with the other events:
 * the retry's own HTTP races are the first attempt's races on another key, and the rules across
 * attempts are judged at commit. Restart, passes and the native gates are shared and keep their
 * bounds, since Dispatch accepts one attempt of a message; the model counts Stops, which each
 * driver bounds (`OrderDriver.stops`).
 */
export const ORDER_BOUNDS = {
  initialFrames: 1,
  restarts: 1,
  nativeWriteGates: 1,
  commandStarts: 1,
  commandResults: 1,
  commitsPerRequest: 1,
  answersPerRequest: 1,
  relayAckDelivery: "held-at-broker-through-prefix",
  retries: 1,
  retrySession: "same",
  retryMode: "aside",
  retryFrames: 1,
  retryRequests: "answered-at-arrival",
  agentReplies: 1,
} as const;
/** Every event of an order. Each host's orders take only the events its driver declares. */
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
  "retry",
  "agent-reply",
  "restart-within-bound",
  "clock",
  "write-unanswered",
  "write-not-taken",
  "stop-save-fails",
  "saves-land",
  "restart-read-fails",
  "line-unreached",
  "request-not-sent",
  "broker-redeliver",
  "redeliver-unnamed",
  "handed-save-held",
  "handed-save-lands",
  "taken-row-unsaved",
  "line-refused",
] as const satisfies readonly AttemptEvent[];
export type OrderEvent = (typeof ORDER_EVENTS)[number];
/**
 * What one host's order driver drives: the events the enumeration offers its orders, and the
 * bounds of the events an order repeats (`nextOrderSteps`). Each driver lists its own events, so
 * an event or a bound one driver gains leaves every other host's orders as they are, while the
 * transitions stay one reference model for every host. An event a driver lists whose host has no
 * entry point for it, as Codex's Stop, stays a causal exclusion (`IMPOSSIBLE_ORDERS`), which
 * counts each step it refuses.
 */
export interface OrderDriver<Mode extends AttemptHandoffMode = AttemptHandoffMode> {
  readonly events: readonly OrderEvent[];
  /**
   * The events the driver drives in a named order (`labelledOrder`) that the enumeration never
   * offers, so no cover, shard or seeded order takes them: each is a step of a head class the
   * named orders pin, whose transitions the reference holds for those orders' paths.
   */
  readonly namedEvents: readonly OrderEvent[];
  /** How many Stops an order presses. */
  readonly stops: number;
  readonly redeliveriesPerGeneration: readonly [number, number];
  readonly recoveryPassesPerGeneration: readonly [number, number];
  readonly handoffCompletionsPerGeneration: readonly [number, number];
  /**
   * The modes whose orders take `unsaved-write`: a write the process's death interrupts before
   * the plugin saves it, the generation's restart and its native write together. A mode takes it
   * only where the restored process reads the write back from the host's own transcript, by the
   * Send's own row, before any Stop. A bound, not an impossibility claim. A mode its driver does
   * not list takes none, so a new mode takes none until its driver adds it here.
   */
  readonly unsavedWriteModes: readonly Mode[];
}
export const ORDER_DRIVERS = {
  claude: {
    events: [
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
      "retry",
      "agent-reply",
    ],
    namedEvents: [
      "restart-within-bound",
      "clock",
      "write-unanswered",
      "write-not-taken",
      "stop-save-fails",
      "saves-land",
      "restart-read-fails",
      "line-unreached",
      "request-not-sent",
      "broker-redeliver",
      "redeliver-unnamed",
      "handed-save-held",
      "handed-save-lands",
      "taken-row-unsaved",
      "line-refused",
    ],
    stops: 1,
    redeliveriesPerGeneration: [1, 1],
    recoveryPassesPerGeneration: [1, 2],
    handoffCompletionsPerGeneration: [1, 1],
    // The guarded bridge writes the Send's row under the attempt's exact UUID
    // (`inboxAttemptUUID`), which proves that attempt's write alone. A terminal prompt's row
    // carries Claude Code's own uuid and no tag, so nothing restored reads that write back from
    // the transcript, only from the turn file's link of a row held before the mod's answer, which
    // a death before its save loses too (`restartAttempt`).
    unsavedWriteModes: ["bridge"],
  },
  codex: {
    events: [
      "frame",
      "redeliver",
      "pass",
      "restart",
      "stop",
      "stop-answer",
      "write",
      "handoff-complete",
      "command-start",
      "command-result",
      "accept",
      "answer",
      "recover",
      "reply",
      "reply-answer",
      "retry",
      "agent-reply",
    ],
    namedEvents: [],
    stops: 1,
    redeliveriesPerGeneration: [1, 1],
    recoveryPassesPerGeneration: [1, 2],
    handoffCompletionsPerGeneration: [1, 1],
    // Codex reads its marked row back by a rule of its own (`hostWrote`,
    // `packages/claude-envoy/src/codex/`), not by the Send's own row before any Stop, so its
    // events hold no `unsaved-write` either.
    unsavedWriteModes: [],
  },
  pi: {
    events: [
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
      "retry",
      "agent-reply",
    ],
    namedEvents: [],
    stops: 1,
    redeliveriesPerGeneration: [1, 1],
    recoveryPassesPerGeneration: [1, 2],
    handoffCompletionsPerGeneration: [1, 1],
    // Oh My Pi tags the message with its message id.
    unsavedWriteModes: ["not-applicable"],
  },
} as const satisfies {
  readonly [Host in AttemptHost]: OrderDriver<(typeof HOST_HANDOFF_MODES)[Host][number]>;
};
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
  | "refused"
  | "answered"
  | "cannot-tell";
interface ModelRequest {
  id: OrderRequestID;
  committed: boolean;
  /** `taken`: a write receipt that reports the Send taken while its row is not yet saved. */
  purpose: StoredOutcome | "written" | "taken";
  snapshotAccepted: boolean;
  snapshotSettled: boolean;
  afterNoAcceptance: boolean;
  entry: "frame" | "pass" | "receipt" | "command";
  /** A request of the retry's attempt, which Dispatch answers at arrival (`ORDER_BOUNDS`). */
  retry?: true;
  /**
   * Dispatch refuses the request for good: another attempt holds the message's one acceptance
   * (409 ACCEPT_ALREADY_ACCEPTED), or a later attempt supersedes this one (409
   * ACCEPT_SUPERSEDED). A `/recover` is judged at its arrival and an accept at its commit.
   */
  refused?: true;
}
/** One attempt's own facts: what Dispatch stored of it, and what this session holds of it. */
export interface AttemptModel {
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
  withdrawn: boolean;
  stopDue: boolean;
  command: CommandState;
  restoredCommand: boolean;
  commandAnswered: boolean;
  /** What Dispatch stored as the attempt's outcome, the Stop's answer's withdrawal among them: a
   *  server fact the host learns only from an answer (`confirmed`). */
  stored: StoredOutcome;
  owner: boolean;
  /**
   * A pass that started its step at once still runs it, so the host's public recovery entry
   * coalesces a later pass: Claude's and Codex's `recovering` promise, Oh My Pi's `sending`
   * receipt. A step that waited queued started after its pass returned, and holds nothing.
   */
  passHolds: boolean;
  queue: ("frame" | "pass" | "written")[];
  /** Dispatch refused the attempt for good and the host retired its reservation: each later
   *  frame of it is a card, unless a Stop withdrew it, and no pass asks about it again. Oh My Pi
   *  retires no withdrawn reservation (`NativeWriteReceipts.retire`): while the withdrawal's
   *  answer is owed, its frames and passes still recover it (`piWithdrawalOwed`). */
  refused: boolean;
  /** Every host prepares one frame at a time, in arrival order (Claude Code's and Codex's
   *  channel, `createChannelDelivery`'s `preparing`; Oh My Pi's relay, `createConsumerDelivery`):
   *  a frame's preparation holds this attempt's owner. */
  frameOwns: boolean;
  /** The attempt's first queued frame has begun its preparation, holding the channel, and waits
   *  for the attempt's owner another action holds. */
  frameWaits: boolean;
  /** Oh My Pi: the attempt's frame, accepted as a slash command, awaits the session file's flush
   *  (`ensureOnDisk`) before its handler returns, so the relay hands over no later frame until
   *  the command starts, a Stop withdraws the attempt or the process dies. Its preparation
   *  (`frameOwns`) lasts as long, with the attempt's owner free. */
  frameFlushes: boolean;
  /** The session showed a frame of the attempt as a card. */
  card: boolean;
  /** Claude Code's mod-prompt: the Send's row came before the mod's answer to its write, and the
   *  router holds it, linked in the turn file to the Send by its words, until that answer
   *  (`takeByWords`), which posts the write receipt. */
  rowHeld: boolean;
  /** A restart found the held row's link (`rowHeld`): whether Claude Code has the Send cannot be
   *  told, so a frame of it posts the cannot-tell reply in place of the write receipt and hands
   *  nothing over, and a pass confirms nothing. */
  cannotTell: boolean;
  /**
   * Claude Code: the Send was handed over to its host with no answer to its write, so the host may
   * still hold it, and the plugin reads that write as unknown: a restart cut the write short, or
   * the write ended unanswered (`write-unanswered`). Before the Send's bound
   * (`OrderModelState.boundPassed`) a frame may hand it over again: beside the bridge, which keeps
   * the line under the attempt's own id, any frame (`restored`); beside the mod, which writes an
   * Envoy event once (`writeOnce`), only one under the event id of the frame that handed it over,
   * the broker's redelivery of that frame (`covered`), while a new delivery of the attempt
   * (`redeliver`), under an id of its own, asks nothing until the bound (`waitingDeliveries`). The
   * first frame's answer decides it, and `none` follows. Beside the released bridge, which guards
   * nothing, no frame hands it over again, and each asks nothing until the bound (`unguarded`).
   * Past the bound no frame hands it over again (`pastBoundAfterUnseenWrite`): a frame of it asks
   * nothing, beside the mod a frame under that event id first sets the wait for a row of the Send's
   * words, and a pass posts its cannot-tell reply (`untold`); beside the mod a new delivery, and
   * beside the released bridge any frame, posts that reply at its recovery's answer
   * (`new-delivery`). A Stop before a frame decides it withdraws nothing: it leaves the Send
   * unknown, and from then on a frame of it asks nothing and hands nothing over (`marked`). The
   * mark's reply waits for the Send's bound, and where a row ties to the Send by its words also for
   * the end of the wait for a row of them, which a pass ends as it starts, so there no action begun
   * before that pass posts it; once it may post (`due`), a pass posts it.
   */
  restoredHanding:
    | "none"
    | "covered"
    | "restored"
    | "unguarded"
    | "untold"
    | "new-delivery"
    | "marked"
    | "due";
  /** Beside the mod, the frames of new deliveries queued while the Send is `covered`, each of which
   *  asks nothing at its turn. */
  waitingDeliveries: number;
  /** A Stop covered the Send while its host still held it unanswered, so its cancel withdrew
   *  nothing (`coverHanded`): its write's answer decides it, and a restart before that answer
   *  leaves it unknown (`marked`). */
  stopCovered: boolean;
  /** The Send is handed over again after an earlier offer whose write may have run unseen, so an
   *  answer that says only this offer wrote nothing does not say nothing was written. */
  earlierOfferUnknown: boolean;
  /** A Stop's bridge removed the line of the Send while its cannot-tell reply was on its way to
   *  Dispatch: the bridge's late withdrawal reply follows once that post's answer comes back. */
  withdrawnLateOwed: boolean;
  /** The frame is handing the Send over, and its save of the handed record has not landed: no host
   *  has the Send yet, so a Stop meanwhile withdraws it (`stopMayWithdraw`). */
  handSaving: boolean;
  /** Dispatch holds the host's report that it took the Send, whose written receipt has not come. */
  takenReported: boolean;
}
/** The person's one retry: attempt 2 of the message, an Aside to the same session. */
export interface RetryModel extends AttemptModel {
  /** Its frame has begun its preparation, so the session has handled the attempt. */
  asked: boolean;
  /** Claude Code and Codex: the frames of attempt 1 whose preparation the retry's frame waits
   *  behind. */
  behind: number;
  /** Claude Code and Codex: the pass walks the retry's attempt once its step on attempt 1, which
   *  started at once, ends (`recoverReservations` awaits such a step). */
  walkPending: boolean;
  /**
   * How many requests of each generation and route the retry's attempt has sent, as `ordinals`
   * counts attempt 1's. Dispatch answers them at arrival, so no step names one and nothing after
   * reads the count but the arrivals a runner compares: the graph's identity of a state leaves it
   * out (`orderStateKey`).
   */
  arrivals: number[];
}
/**
 * A finite reference state. Distinct prefixes may reach the same state, but the
 * iterator still emits BOTH prefixes and all of their suffixes. State sharing is
 * used only to count paths and check the complete finite graph without materializing
 * its potentially enormous path tree. Attempt 1's own facts are the state's own fields
 * (`AttemptModel`); the retry's are `retry`'s.
 *
 * The reference has no rule for Claude Code's pane whose released bridge names lines by their
 * message (the unguarded pane), for a group of Sends of the same words, for the bound of a lone
 * Send's wait for its row, which it keeps no clock for, or for a second Stop's withdrawal of a Send
 * whose first withdrawal's reply is owed (R19 of the record design). So the orders test none of
 * rulings 357, 360-363, 369, 370 and 376 (a): the attempt table's cells and the router's and the
 * pane's rows hold them.
 */
export interface OrderModelState extends AttemptModel {
  generation: OrderGeneration;
  framed: boolean;
  redeliveries: [number, number];
  passes: [number, number];
  handoffs: [number, number];
  used: number;
  relayAckCommitted: boolean;
  /** The generation of each Stop the person pressed, within the host driver's bound
   *  (`OrderDriver.stops`). */
  stops: OrderGeneration[];
  stopGeneration: number;
  stopAnswerPending: boolean;
  /** The bound of each Send handed over before now has passed: a restart moves the host's clock
   *  past it unless it comes within it, and so does the clock step. */
  boundPassed: boolean;
  /** The writes of attempt 1 that ended unanswered (`write-unanswered`). */
  unansweredWrites: number;
  /** The disk refuses the turn file's saves (`stop-save-fails`): the Stop answers only once a save
   *  of its records lands (`saves-land`). */
  savesRefused: boolean;
  /** The disk holds the turn file's saves in flight (`handed-save-held`) until they land
   *  (`handed-save-lands`). */
  savesHeld: boolean;
  /** Claude Code's bridge: the restore's read of the transcript failed (`restart-read-fails`), so a
   *  frame of a restored Send waits for a later read, which a recovery pass makes first. */
  restoreReadPending: boolean;
  /** Claude Code's bridge: the line of attempt 1 is out of a Stop's reach (`line-unreached`). */
  lineUnreached: boolean;
  /** The broker's redeliveries of attempt 1's frame in the live process (`broker-redeliver`). */
  brokerRedeliveries: number;
  commandRuns: 0 | 1;
  replyPosts: number;
  requests: ModelRequest[];
  ordinals: number[];
  retry: RetryModel | null;
  /** The generation whose process the agent's reply came from, once it came. */
  agentReply: OrderGeneration | null;
}
const gateBits = { write: 2, "command-start": 4, "command-result": 8 } as const;
function initialAttempt(): AttemptModel {
  return {
    accepted: false,
    written: false,
    receipt: false,
    confirmed: false,
    unacceptedPathTaken: false,
    ready: false,
    frameHolds: false,
    hostHandoffComplete: false,
    withdrawn: false,
    stopDue: false,
    command: "none",
    restoredCommand: false,
    commandAnswered: false,
    stored: "none",
    owner: false,
    passHolds: false,
    queue: [],
    refused: false,
    frameOwns: false,
    frameWaits: false,
    frameFlushes: false,
    card: false,
    rowHeld: false,
    cannotTell: false,
    restoredHanding: "none",
    waitingDeliveries: 0,
    stopCovered: false,
    earlierOfferUnknown: false,
    withdrawnLateOwed: false,
    handSaving: false,
    takenReported: false,
  };
}
export function initialOrderState(): OrderModelState {
  return {
    generation: 0,
    framed: false,
    redeliveries: [0, 0],
    passes: [0, 0],
    handoffs: [0, 0],
    used: 0,
    stops: [],
    relayAckCommitted: false,
    stopGeneration: -1,
    stopAnswerPending: false,
    boundPassed: false,
    unansweredWrites: 0,
    savesRefused: false,
    savesHeld: false,
    restoreReadPending: false,
    lineUnreached: false,
    brokerRedeliveries: 0,
    commandRuns: 0,
    replyPosts: 0,
    requests: [],
    ordinals: Array<number>(8).fill(0),
    ...initialAttempt(),
    retry: null,
    agentReply: null,
  };
}
const routes: readonly OrderRequestRoute[] = ["accept", "recover", "written", "reply"];
/** The attempts the order has opened: the person's Send, then their retry. */
function attemptsOf(state: OrderModelState): AttemptModel[] {
  return state.retry === null ? [state] : [state, state.retry];
}
function attemptOf(state: OrderModelState, request: ModelRequest): AttemptModel {
  if (request.retry === undefined) return state;
  if (state.retry === null) throw new Error("A request of the retry's attempt came before it");
  return state.retry;
}
/** The attempt the native host holds or may take: the retry once it alone was handed over, else
 *  attempt 1. Dispatch accepts one attempt of a message, so only one is ever handed over. */
function heldAttempt(state: OrderModelState): AttemptModel {
  return state.retry?.ready === true && !state.ready ? state.retry : state;
}
function addRequest(
  state: OrderModelState,
  attempt: AttemptModel,
  route: OrderRequestRoute,
  entry: ModelRequest["entry"],
  purpose: ModelRequest["purpose"] = "none",
  afterNoAcceptance = false
): void {
  const retry = attempt !== state;
  const counts = retry ? (attempt as RetryModel).arrivals : state.ordinals;
  const slot = state.generation * routes.length + routes.indexOf(route);
  // Every slot starts at 0 (`initialOrderState`, `openRetry`).
  const ordinal = (counts[slot] ?? 0) + 1;
  counts[slot] = ordinal;
  const request: ModelRequest = {
    id: { generation: state.generation, route, ordinal },
    committed: false,
    purpose,
    entry,
    afterNoAcceptance,
    snapshotAccepted: attempt.accepted,
    snapshotSettled: attempt.stored !== "none" || attempt.receipt,
  };
  if (retry) request.retry = true;
  // A `/recover` reads at arrival, and another accepted attempt refuses it.
  const otherAccepted = retry ? state.accepted : state.retry?.accepted === true;
  if (route === "recover" && !attempt.accepted && otherAccepted) request.refused = true;
  state.requests.push(request);
  if (route === "reply") state.replyPosts++;
  attempt.owner = true;
}
/**
 * What an Oh My Pi recovery pass walks, as its heartbeat and its startup recovery do
 * (`flushReceipts`, `recoverInterruptedCommands`): a withdrawal whose Stop answer is owed and not
 * yet finished, a saved native write not yet confirmed, and a restored command with no answer. A
 * clean accepted or reserved receipt, a withdrawal whose answer is not owed yet, and an attempt
 * Dispatch refused for good, but for an owed withdrawal (`piWithdrawalOwed`), are not walked.
 */
function piPassWalks(attempt: AttemptModel): boolean {
  return (
    piWithdrawalOwed(attempt) ||
    (!attempt.refused &&
      ((attempt.withdrawn && attempt.stopDue && !attempt.confirmed) ||
        (attempt.written && !attempt.confirmed) ||
        (attempt.restoredCommand &&
          attempt.command !== "none" &&
          !attempt.withdrawn &&
          !attempt.commandAnswered)))
  );
}
/**
 * Oh My Pi keeps a withdrawn receipt withdrawn when Dispatch refuses the attempt for good
 * (`NativeWriteReceipts.retire` retires no withdrawn reservation), so the withdrawal's answer
 * stays owed: a frame of the attempt recovers it (`frameAccept`'s `canRecover`, which
 * `NativeWriteReceipts.recoverable` grants an owed withdrawal), and so does a pass
 * (`NativeWriteReceipts.recoverWithdrawal`), whose own final refusal finishes the withdrawal.
 */
function piWithdrawalOwed(attempt: AttemptModel): boolean {
  return attempt.refused && attempt.withdrawn && attempt.stopDue && !attempt.confirmed;
}
/**
 * The channel both hosts run ends a frame of an attempt whose command it recorded, and no Stop
 * withdrew, at its turn without the router or the attempt's owner (`createChannelDelivery`, "a
 * different event can name a live queued command"), and settles it after, so such a frame holds
 * the channel for no time. Codex records its refused slash Send's command too (`queueCommand`,
 * `packages/claude-envoy/src/codex/codex-user-turns.ts`). Claude Code's router sends back a frame
 * of a Send a Stop left unknown at once, before it takes the attempt's owner, until that Send's
 * cannot-tell reply is recorded (`prepare`'s `wait`). Oh My Pi's handler lets the relay's next
 * frame go without the attempt's owner where the attempt has a command record (a resumed command,
 * a Stop's withdrawal of one included) or a withdrawal whose answer is not owed: it goes straight
 * to the ordered handoff (`deliver`).
 */
function returnedFrame(attempt: AttemptModel, variant: OrderVariant): boolean {
  if (variant.host === "pi")
    return attempt.command !== "none" || (attempt.withdrawn && !attempt.stopDue);
  const unknown =
    attempt.restoredHanding === "unguarded" ||
    attempt.restoredHanding === "untold" ||
    attempt.restoredHanding === "marked" ||
    attempt.restoredHanding === "due";
  return (attempt.command !== "none" && !attempt.withdrawn) || (unknown && !attempt.confirmed);
}
/**
 * Every host prepares one frame at a time, in the order the frames came: the retry's frame waits
 * for the frames of attempt 1 ahead of it, and attempt 1's later frames wait for it. A frame's
 * turn is decided when it reaches the channel's head: one the channel returns holds nothing
 * (`returnedFrame`), and any other prepares, holding the channel until it ends, also while it
 * waits for its attempt's owner (`frameWaits`), and on Oh My Pi while it awaits the flush of its
 * slash command (`frameFlushes`).
 */
function waitsToPrepare(
  state: OrderModelState,
  retry: RetryModel | null,
  variant: OrderVariant
): boolean {
  if (retry !== null) {
    if (retry.asked || retry.behind === 0) return false;
    if (state.frameOwns || state.frameWaits) return true;
    return !returnedFrame(state, variant);
  }
  const waiting = state.retry;
  return (
    !returnedFrame(state, variant) &&
    waiting !== null &&
    !waiting.asked &&
    waiting.behind === 0 &&
    waiting.queue[0] === "frame"
  );
}
/** A frame's preparation has ended: the retry's frame, where it waits, has one frame less ahead. */
function frameEnded(state: OrderModelState, attempt: AttemptModel): void {
  attempt.frameOwns = false;
  const waiting = state.retry;
  if (attempt === state && waiting !== null && !waiting.asked && waiting.behind > 0)
    waiting.behind--;
}
/** One queued frame's or pass's action on `attempt`; true where it took the attempt's owner with
 *  a request, which ends the action only at that request's answer. */
function act(
  state: OrderModelState,
  attempt: AttemptModel,
  entry: "frame" | "pass",
  fresh: boolean,
  variant: OrderVariant
): boolean {
  // Dispatch refused the attempt for good and the host retired it: a frame of it is a card,
  // unless a Stop withdrew it, and a pass asks nothing (`frameAccept`'s handled branch). Oh My Pi
  // still recovers a withdrawal whose answer is owed (`piWithdrawalOwed`).
  if (attempt.refused && !(variant.host === "pi" && piWithdrawalOwed(attempt))) {
    if (entry === "frame" && !attempt.withdrawn) attempt.card = true;
    return false;
  }
  if (
    attempt.restoredCommand &&
    attempt.command !== "none" &&
    !attempt.withdrawn &&
    !attempt.commandAnswered
  ) {
    if (attempt.command === "queued") attempt.command = "not-sent";
    addRequest(state, attempt, "reply", "command", attempt.command as StoredOutcome);
    return true;
  }
  // Only an answer tells the host what Dispatch holds (`confirmed`): its record of a Stop's
  // answer, which went out on the agent stream, is not host knowledge, so a frame or pass of a
  // withdrawn attempt asks Dispatch.
  if (attempt.frameHolds || attempt.commandAnswered || attempt.confirmed) return false;
  // A frame of a restored Send whose record its own row would decide hands nothing over and asks
  // nothing until a read of the transcript succeeds (`decide`'s `restoreReadPending`).
  if (
    entry === "frame" &&
    state.restoreReadPending &&
    attempt === state &&
    !attempt.withdrawn &&
    !attempt.written &&
    !attempt.refused
  )
    return false;
  // Claude Code's pass refuses a retry a Stop withdrew before its frame's prepare, which it never
  // handled and holds no reservation of, once the withdrawal's answer is owed: the window of the
  // Stop's answer naming it has passed (`beginOrderSettlement`), which no restart shortens.
  // Under the attempt's owner it reads the message's thread (`getMessageThread`), which shows the
  // attempt as Dispatch holds it. An attempt Dispatch holds an outcome of, its record of that
  // answer's withdrawal or any reply or error, confirms the refusal with no post; one it holds
  // none of gets the Stop's error reply, then the record of the refusal. It asks Dispatch to
  // recover or accept nothing of that attempt, so Dispatch never holds it accepted
  // (`createUserTurnRouter`'s `recover`).
  if (
    variant.host === "claude" &&
    entry === "pass" &&
    attempt !== state &&
    !(attempt as RetryModel).asked &&
    attempt.withdrawn &&
    attempt.stopDue
  ) {
    if (attempt.stored !== "none") {
      attempt.confirmed = true;
      return false;
    }
    addRequest(state, attempt, "reply", "receipt", "stop-error");
    return true;
  }
  // A Codex pass asks nothing of a plain Send this process queued to Codex while Codex has not
  // written it: its native row confirms it (`recoverReservations`' `hostHolds`). A written Send
  // is asked of still, and a restarted process holds nothing it queued (`restartAttempt`).
  if (variant.host === "codex" && entry === "pass" && attempt.ready && !attempt.written)
    return false;
  if (variant.host === "pi") {
    // Oh My Pi's frame reads its saved withdrawal before it asks anything: while the Stop's
    // answer is not owed, the frame settles with no request.
    if (entry === "frame" && attempt.withdrawn && !attempt.stopDue) return false;
    // Its pass reads the receipt when its turn comes: a saved write is confirmed directly, with
    // no recovery read, and only a withdrawal whose answer is owed is asked of Dispatch.
    if (entry === "pass") {
      if (attempt.written) {
        addRequest(state, attempt, "written", "receipt", "written");
        return true;
      }
      if (!(attempt.withdrawn && attempt.stopDue)) return false;
    }
  }
  if (
    variant.kind === "command" &&
    attempt.command !== "none" &&
    !attempt.restoredCommand &&
    !attempt.withdrawn
  )
    return false;
  if (attempt.unacceptedPathTaken) {
    if (entry === "frame" || (attempt.withdrawn && attempt.stopDue)) {
      addRequest(state, attempt, "accept", entry, "none", true);
      return true;
    }
    return false;
  }
  // A new delivery of a Send the mod may write under the event id that handed it over asks nothing
  // until the bound, since the mod would write it as an event it never saw.
  if (entry === "frame" && attempt.restoredHanding === "covered" && attempt.waitingDeliveries > 0) {
    attempt.waitingDeliveries--;
    return false;
  }
  // Beside the released bridge no frame hands such a Send over again before its bound.
  if (entry === "frame" && attempt.restoredHanding === "unguarded") return false;
  if (
    entry === "frame" &&
    (attempt.restoredHanding === "untold" ||
      attempt.restoredHanding === "marked" ||
      attempt.restoredHanding === "due")
  ) {
    if (attempt.restoredHanding === "untold" && variant.mode === "mod-prompt")
      attempt.restoredHanding = "marked";
    return false;
  }
  addRequest(state, attempt, fresh ? "accept" : "recover", entry);
  return true;
}
/** Drain owner work only to a real external boundary; queued passes remain separate entries.
 *  True where it took an entry off the queue. */
function pump(state: OrderModelState, attempt: AttemptModel, variant: OrderVariant): boolean {
  const retry = attempt === state ? null : (attempt as RetryModel);
  let progress = false;
  // No frame reaches the channel's head while an Oh My Pi frame awaits its command's flush.
  const flushing = attemptsOf(state).some((each) => each.frameFlushes);
  // Attempt 1's first queued frame reaches the channel's head while another action holds its
  // owner: unless the channel returns it, it begins its preparation and waits for the owner.
  if (
    retry === null &&
    !flushing &&
    attempt.owner &&
    attempt.queue[0] === "frame" &&
    !attempt.frameOwns &&
    !returnedFrame(attempt, variant) &&
    !waitsToPrepare(state, null, variant)
  )
    attempt.frameWaits = true;
  while (!attempt.owner && attempt.queue.length > 0) {
    const entry = attempt.queue[0];
    if (entry === "frame" && (flushing || waitsToPrepare(state, retry, variant))) break;
    attempt.queue.shift();
    progress = true;
    if (entry === undefined) break;
    // Another queued action takes the owner, so the pass that held it has ended. A native
    // receipt a write queued leaves the flag: a pass coalesced meanwhile would find it confirmed.
    if (entry !== "written") attempt.passHolds = false;
    if (entry === "written") {
      // The host's own knowledge decides, never Dispatch's commit of a dead process's request.
      if (!attempt.confirmed) {
        addRequest(state, attempt, "written", "receipt", "written");
        return true;
      }
      continue;
    }
    // A frame's first accept of its attempt: attempt 1's initial frame, or the retry's first. A
    // pass asks Dispatch to recover first.
    const fresh =
      entry === "frame" &&
      (retry === null ? state.ordinals[0] === 0 && state.generation === 0 : !retry.asked);
    if (entry === "frame" && retry !== null) retry.asked = true;
    // A frame the channel returns, decided at its turn, prepares nothing.
    const prepares = entry === "frame" && (attempt.frameWaits || !returnedFrame(attempt, variant));
    if (entry === "frame") attempt.frameWaits = false;
    if (act(state, attempt, entry, fresh, variant)) {
      if (prepares) attempt.frameOwns = true;
      return true;
    }
    if (entry === "frame") frameEnded(state, attempt);
  }
  if (!attempt.owner) attempt.passHolds = false;
  return progress;
}
/** Codex's frame ends its preparation once Dispatch answered its accept or recovery: a write
 *  receipt or command refusal it posts after goes out under the attempt's owner alone, so the
 *  retry's frame waiting behind it is prepared meanwhile. */
function codexPreparationEnds(
  state: OrderModelState,
  attempt: AttemptModel,
  request: ModelRequest,
  variant: OrderVariant
): void {
  if (variant.host === "codex" && request.entry === "frame" && attempt.frameOwns)
    frameEnded(state, attempt);
}
function acceptAnswer(
  state: OrderModelState,
  attempt: AttemptModel,
  request: ModelRequest,
  variant: OrderVariant
): void {
  if (request.id.route === "accept" && request.afterNoAcceptance)
    attempt.unacceptedPathTaken = true;
  // Dispatch's final refusal retires the reservation (`keptCard`, `retiredAfter`). A frame that
  // was refused keeps its card, unless a Stop withdrew the attempt; a pass shows nothing. Oh My
  // Pi's pass of a withdrawal whose answer is owed finishes it on that refusal
  // (`NativeWriteReceipts.recoverWithdrawal` retires it as answered); a frame's refusal leaves
  // the withdrawal as it was (`NativeWriteReceipts.retire`).
  if (request.refused) {
    attempt.refused = true;
    if (request.entry === "frame" && !attempt.withdrawn) attempt.card = true;
    if (variant.host === "pi" && request.entry === "pass" && attempt.withdrawn)
      attempt.confirmed = true;
    return;
  }
  if (request.id.route === "recover" && !request.snapshotAccepted) {
    addRequest(state, attempt, "accept", request.entry, "none", true);
    return;
  }
  if (request.snapshotSettled) {
    // A written Send that Dispatch holds an answer of still gets its write receipt
    // (`settleReservation`): the agent's reply settles a turn the host wrote. One whose write
    // cannot be told holds no write to confirm.
    if (attempt.written && !attempt.cannotTell && !attempt.receipt && attempt.stored !== "none") {
      addRequest(state, attempt, "written", "receipt", "written");
      codexPreparationEnds(state, attempt, request, variant);
      return;
    }
    attempt.confirmed = true;
    attempt.hostHandoffComplete = true;
    return;
  }
  if (attempt.withdrawn) {
    if (attempt.stopDue && attempt.stored === "none")
      addRequest(state, attempt, "reply", "receipt", "stop-error");
    else attempt.hostHandoffComplete = true;
    return;
  }
  if (attempt.restoredHanding === "marked") return;
  if (request.entry === "frame" && attempt.restoredHanding !== "none") {
    const handing = attempt.restoredHanding;
    if (handing === "due" || handing === "untold") return;
    attempt.restoredHanding = "none";
    if (handing === "covered" || handing === "restored") attempt.earlierOfferUnknown = true;
  }
  // Once a frame or a pass posts the cannot-tell reply of a Send no frame may hand over again, its
  // record holds that answer, so a later frame of it waits for no answer and asks nothing.
  if (attempt.cannotTell && attempt.restoredHanding === "new-delivery")
    attempt.restoredHanding = "untold";
  if (attempt.cannotTell) {
    // Claude Code's record of the attempt holds the held row's link, which `decide` answers
    // cannot-tell for its frame and for a pass alike, since its frame may never come back: either
    // posts the cannot-tell reply inside its own owned action and hands nothing over.
    addRequest(state, attempt, "reply", "receipt", "cannot-tell");
    return;
  }
  if (attempt.written) {
    // The answer's snapshot shows the receipt pending, so the host confirms its saved write,
    // even where a dead process's `/written` has committed since: no answer told this one.
    // Recovery recreates that confirmation rather than wait for a second native row. The
    // recovering frame or pass posts it inside its own owned action, ahead of anything queued.
    addRequest(state, attempt, "written", "receipt", "written");
    codexPreparationEnds(state, attempt, request, variant);
    return;
  }
  if (attempt.ready && attempt.hostHandoffComplete) {
    // Claude Code and Codex claim a recovering frame's handoff inside its owned action
    // (acceptUserTurn); recoveryStep then leaves the passes queued behind that frame alone.
    // Oh My Pi's frame has its own shorter claim and its heartbeat walks no clean reservation.
    if (request.entry === "frame" && variant.host !== "pi") attempt.frameHolds = true;
    return;
  }
  if (variant.kind === "command") {
    if (variant.host === "codex") {
      attempt.command = "refused";
      addRequest(state, attempt, "reply", "command", "refused");
      codexPreparationEnds(state, attempt, request, variant);
    } else if (request.entry === "frame") {
      attempt.command = "queued";
      attempt.ready = true;
      attempt.frameHolds = true;
    }
  } else if (request.entry === "frame" || variant.host === "codex") {
    attempt.ready = true;
    attempt.frameHolds = request.entry === "frame";
    // A recovery handoff owns the attempt until its queue call returns.
    if (request.entry === "pass") attempt.owner = true;
    if (state.savesHeld && attempt === state && request.entry === "frame") {
      attempt.ready = false;
      attempt.handSaving = true;
    }
  }
}
/** One attempt's step of a pass: none while an earlier pass's step waits queued on it
 *  (`recoverOnAttempt`'s `queuedRecoveries`). Claude Code and Codex take a frame onto its
 *  attempt's owner only when the channel prepares it (`createChannelDelivery`'s `preparing`), so
 *  the step goes ahead of the attempt's frames that still wait in the channel: behind a frame
 *  preparing, or behind the retry's frame. */
function walkStep(state: OrderModelState, attempt: AttemptModel, variant: OrderVariant): void {
  if (attempt.queue.includes("pass")) return;
  const atOnce = !attempt.owner;
  const retry = attempt === state ? null : (attempt as RetryModel);
  const inChannel =
    attemptsOf(state).some((each) => each.frameOwns || each.frameWaits) ||
    waitsToPrepare(state, retry, variant);
  // A frame that already prepares and waits for the owner is on it; the frames after it are not.
  const from = attempt.frameWaits ? attempt.queue.indexOf("frame") + 1 : 0;
  const frame = inChannel ? attempt.queue.indexOf("frame", from) : -1;
  if (frame >= 0) attempt.queue.splice(frame, 0, "pass");
  else attempt.queue.push("pass");
  pump(state, attempt, variant);
  if (atOnce && attempt.owner) attempt.passHolds = true;
}
/**
 * One call of the host's public recovery entry. It is coalesced while an earlier pass still runs
 * the step it started at once, and `recoverOnAttempt` queues no second step while one waits for
 * the owner. A frame's recovery is the frame's own action and never coalesces with a pass. An
 * Oh My Pi pass adds nothing when its heartbeat would walk nothing (`piPassWalks`), and walks each
 * attempt's receipt on its own (`NativeWriteReceipts.flush`). Claude Code and Codex walk the
 * attempts in order and await a step that started at once (`recoverReservations`), so the retry's
 * attempt waits for that step on attempt 1. Claude Code's pass also walks a retry a Stop withdrew
 * before its frame's prepare once the withdrawal's answer is owed: it reads the message's thread
 * under that attempt's owner and refuses the attempt, with the Stop's error reply only where
 * Dispatch holds no outcome of it, and accepts nothing of it (`act`, `createUserTurnRouter`'s
 * `recover`).
 */
function recoveryPass(state: OrderModelState, variant: OrderVariant): void {
  const retry = state.retry;
  if (variant.host === "pi") {
    // A receipt of the retry exists once its frame began its preparation (`handle`).
    for (const attempt of retry?.asked === true ? [state, retry] : [state]) {
      if (attempt.passHolds || attempt.queue.includes("pass") || !piPassWalks(attempt)) continue;
      walkStep(state, attempt, variant);
    }
    return;
  }
  const walked =
    retry !== null &&
    !retry.refused &&
    (retry.asked || (variant.host === "claude" && retry.withdrawn && retry.stopDue));
  if (state.passHolds || retry?.passHolds === true || retry?.walkPending === true) return;
  // The pass reads the transcript again first where the restore's read failed; the read finds no
  // row of the Send, since no order writes one before it.
  state.restoreReadPending = false;
  // A pass that starts ends the wait for a row of the words of a Send left unknown, once its bound
  // has passed, so the mark's reply is due, at this pass's step or at one an earlier pass left
  // queued.
  for (const attempt of attemptsOf(state)) {
    if (attempt.restoredHanding === "marked" && state.boundPassed) attempt.restoredHanding = "due";
  }
  walkStep(state, state, variant);
  if (!walked) return;
  if (state.passHolds) retry.walkPending = true;
  else walkStep(state, retry, variant);
}
/** The pass's step on attempt 1 that it awaited has ended: it walks the retry's attempt now. */
function continueWalk(state: OrderModelState, variant: OrderVariant): boolean {
  const retry = state.retry;
  if (retry === null || !retry.walkPending || state.passHolds) return false;
  retry.walkPending = false;
  walkStep(state, retry, variant);
  return true;
}
/** The commit of a held accept or of a reply or receipt: Dispatch's own decision, which no answer
 *  has told the host yet. Dispatch accepts one attempt of a message, and only its latest one
 *  (`acceptDeliveryAs`); a repeat of the accepted attempt's accept answers 200. */
function commitRequest(state: OrderModelState, request: ModelRequest): void {
  const attempt = attemptOf(state, request);
  request.committed = true;
  if (request.id.route === "accept") {
    const other = attempt === state ? state.retry : state;
    if (!attempt.accepted && (other?.accepted === true || (attempt === state && other !== null))) {
      request.refused = true;
      return;
    }
    attempt.accepted = true;
    request.snapshotAccepted = true;
    request.snapshotSettled = attempt.stored !== "none" || attempt.receipt;
    return;
  }
  if (request.id.route === "written") {
    if (request.purpose === "taken") attempt.takenReported = true;
    else attempt.receipt = true;
  } else if (attempt.stored === "none") attempt.stored = request.purpose as StoredOutcome;
}
/** The release of a request's answer to its sender: inert for a dead process's request. */
function answerRequest(
  state: OrderModelState,
  index: number,
  event: "answer" | "recover" | "reply-answer",
  variant: OrderVariant
): void {
  const [request] = state.requests.splice(index, 1);
  if (request === undefined) throw new Error(`No request at ${index}`);
  // The server's commit survives death; its answer must never resume a dead owner.
  if (request.id.generation !== state.generation) return;
  const attempt = attemptOf(state, request);
  attempt.owner = false;
  if (request.id.route === "written" || request.id.route === "reply") attempt.confirmed = true;
  if (event === "answer" || event === "recover") acceptAnswer(state, attempt, request, variant);
  else if (request.entry === "command") {
    attempt.commandAnswered = true;
    attempt.hostHandoffComplete = true;
  }
  if (attempt.frameOwns && !attempt.owner) {
    // Oh My Pi's frame of a slash Send it was handed as the turn awaits the session file's flush
    // before its handler returns and the relay hands over the next frame (`deliver`'s
    // `ensureOnDisk`).
    if (
      variant.host === "pi" &&
      request.entry === "frame" &&
      attempt.command === "queued" &&
      attempt.ready &&
      !attempt.withdrawn
    )
      attempt.frameFlushes = true;
    else frameEnded(state, attempt);
  }
  pump(state, attempt, variant);
  // Oh My Pi does not await its typed input: a frame's claim on a plain Send's handoff ends when
  // its handoff work returns, within this step, with the Send left in the host's queue. A frame
  // that waited behind that work found the claim and asked nothing.
  if (variant.host === "pi" && variant.kind === "plain") attempt.frameHolds = false;
  // Reclaiming an already completed handoff lasts only through this answer's owned work.
  if (variant.host !== "pi" && attempt.hostHandoffComplete) attempt.frameHolds = false;
  if (request.purpose === "cannot-tell" && attempt.withdrawnLateOwed) {
    attempt.withdrawnLateOwed = false;
    addRequest(state, attempt, "reply", "receipt", "stop-error");
  }
}
/** A request of the retry's attempt, which Dispatch answers inside the step that sent it. */
export interface RetryArrival {
  readonly route: OrderRequestRoute;
  readonly generation: OrderGeneration;
  readonly purpose: StoredOutcome | "written" | "taken";
}
let retryArrivalObserver: ((arrival: RetryArrival) => void) | undefined;
/**
 * Test seam: runs `run` with `observe` hearing each request of the retry's attempt as the
 * reference sends it. No step names such a request, so a stand-in host that does what the
 * reference does learns of it here, and posts it.
 */
export function observeRetryArrivals<T>(observe: (arrival: RetryArrival) => void, run: () => T): T {
  const outer = retryArrivalObserver;
  retryArrivalObserver = observe;
  try {
    return run();
  } finally {
    retryArrivalObserver = outer;
  }
}
/** Dispatch answers the retry's requests as they arrive, in arrival order (`ORDER_BOUNDS`). */
function settleAtArrival(state: OrderModelState, variant: OrderVariant): boolean {
  const request = state.requests.find((held) => held.retry === true);
  if (request === undefined) return false;
  retryArrivalObserver?.({
    route: request.id.route,
    generation: request.id.generation,
    purpose: request.purpose,
  });
  if (request.id.route !== "recover") commitRequest(state, request);
  const event =
    request.id.route === "accept"
      ? "answer"
      : request.id.route === "recover"
        ? "recover"
        : "reply-answer";
  answerRequest(state, state.requests.indexOf(request), event, variant);
  return true;
}
/** Every attempt's queued work to its next external boundary, the retry's requests answered. */
function pumpAll(state: OrderModelState, variant: OrderVariant): void {
  for (let progress = true; progress; ) {
    progress = pump(state, state, variant);
    if (state.retry !== null) progress = pump(state, state.retry, variant) || progress;
    progress = settleAtArrival(state, variant) || progress;
    progress = continueWalk(state, variant) || progress;
  }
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
      step.event === "unsaved-write" &&
      !attemptsOf(before).some((attempt) => attempt.ready && !attempt.withdrawn),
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
          request.retry === undefined &&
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
    excludes: (before, step, variant) => {
      if (step.event !== "handoff-complete") return false;
      const held = heldAttempt(before);
      return (
        !held.ready || (inPane(variant) && !held.withdrawn && !(held.written && held.confirmed))
      );
    },
  },
  {
    key: "result-needs-live-command",
    hosts: all,
    kinds: ATTEMPT_KINDS,
    reason: "Only a running command in this process has a host result to release.",
    excludes: (before, step) =>
      step.event === "command-result" &&
      !attemptsOf(before).some((attempt) => attempt.command === "running"),
  },
  {
    key: "agent-reply-needs-a-read",
    hosts: all,
    kinds: ["plain"],
    reason:
      "The agent answers only a Send it has read: a native row of the message, or a frame of it the session showed as a card.",
    excludes: (before, step) =>
      step.event === "agent-reply" &&
      !before.written &&
      before.retry?.written !== true &&
      !before.card &&
      before.retry?.card !== true,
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
/**
 * All in-bound next controls: the events the variant's host driver declares, within its bounds
 * (`ORDER_DRIVERS`), and for a named order (`named`) the events it drives in named orders alone
 * (`OrderDriver.namedEvents`). Bounds are separate from causal exclusions.
 */
export function nextOrderSteps(
  state: OrderModelState,
  variant: OrderVariant,
  named = false
): OrderChoices {
  if (!state.framed)
    return { steps: [{ event: "frame", generation: 0, occurrence: 1 }], excluded: [] };
  const driver: OrderDriver = ORDER_DRIVERS[variant.host];
  const generation = state.generation;
  const candidates: OrderStep[] = [];
  // A process that dies while its disk refuses saves leaves no turn file to restore.
  if (generation === 0 && !state.savesRefused) {
    candidates.push({ event: "restart", generation, occurrence: 1 });
    candidates.push({ event: "restart-within-bound", generation, occurrence: 1 });
    // Only the bridge's restore reads the transcript.
    if (variant.host === "claude" && variant.mode === "bridge" && state.retry === null)
      candidates.push({ event: "restart-read-fails", generation, occurrence: 1 });
  }
  // Only a Send handed over has a bound to pass.
  if (!state.boundPassed && (state.ready || state.restoredHanding !== "none"))
    candidates.push({ event: "clock", generation, occurrence: 1 });
  if (
    variant.host === "claude" &&
    variant.kind === "plain" &&
    heldAttempt(state) === state &&
    state.ready &&
    state.frameHolds &&
    !state.written &&
    !state.withdrawn &&
    !state.hostHandoffComplete &&
    !state.stops.includes(generation)
  ) {
    candidates.push({
      event: "write-unanswered",
      generation,
      occurrence: state.unansweredWrites + 1,
    });
    if (variant.mode === "mod-prompt" && state.restoredHanding === "none")
      candidates.push({ event: "request-not-sent", generation, occurrence: 1 });
    if (variant.mode === "receipts") {
      candidates.push({ event: "taken-row-unsaved", generation, occurrence: 1 });
      candidates.push({ event: "line-refused", generation, occurrence: 1 });
    }
    if (variant.mode === "released")
      candidates.push({
        event: "write-not-taken",
        generation,
        occurrence: state.unansweredWrites + 1,
      });
  }
  // A Stop's cover leaves the Send's write request open, so it may still go unsent.
  if (
    variant.mode === "mod-prompt" &&
    variant.kind === "plain" &&
    state.stopCovered &&
    state.restoredHanding === "none"
  )
    candidates.push({ event: "request-not-sent", generation, occurrence: 1 });
  if (
    state.redeliveries[generation] < driver.redeliveriesPerGeneration[generation] &&
    !state.relayAckCommitted
  )
    candidates.push({ event: "redeliver", generation, occurrence: 1 });
  // A frame with no event id names no offer, as a new delivery does not; beside the mod after a
  // restart it is the frame that cannot say it is the one that handed the Send over.
  if (
    variant.mode === "mod-prompt" &&
    variant.kind === "plain" &&
    generation === 1 &&
    state.redeliveries[generation] < driver.redeliveriesPerGeneration[generation] &&
    !state.relayAckCommitted
  )
    candidates.push({ event: "redeliver-unnamed", generation, occurrence: 1 });
  if (state.passes[generation] < driver.recoveryPassesPerGeneration[generation])
    candidates.push({ event: "pass", generation, occurrence: state.passes[generation] + 1 });
  if (state.stops.length < driver.stops) {
    candidates.push({ event: "stop", generation, occurrence: state.stops.length + 1 });
    candidates.push({ event: "stop-save-fails", generation, occurrence: state.stops.length + 1 });
  } else if (named && secondStopReaches(state, variant))
    candidates.push({ event: "stop", generation, occurrence: 2 });
  if (state.savesRefused) candidates.push({ event: "saves-land", generation, occurrence: 1 });
  if (
    variant.host === "claude" &&
    variant.kind === "plain" &&
    (variant.mode === "bridge" || variant.mode === "mod-prompt") &&
    generation === 0 &&
    !state.savesHeld &&
    !state.savesRefused &&
    state.stops.length === 0 &&
    !state.ready &&
    state.requests.some(
      (request) =>
        attemptOf(state, request) === state && request.id.route === "accept" && request.committed
    )
  )
    candidates.push({ event: "handed-save-held", generation, occurrence: 1 });
  if (state.savesHeld) candidates.push({ event: "handed-save-lands", generation, occurrence: 1 });
  if (state.framed && !state.relayAckCommitted && state.brokerRedeliveries === 0)
    candidates.push({ event: "broker-redeliver", generation, occurrence: 1 });
  if (
    variant.host === "claude" &&
    inPane(variant) &&
    variant.kind === "plain" &&
    heldAttempt(state) === state &&
    state.ready &&
    state.frameHolds &&
    !state.written &&
    !state.withdrawn &&
    !state.lineUnreached &&
    !state.stops.includes(generation)
  )
    candidates.push({ event: "line-unreached", generation, occurrence: 1 });
  for (const event of ["write", "command-start", "command-result"] as const) {
    if ((state.used & gateBits[event]) === 0) candidates.push({ event, generation, occurrence: 1 });
  }
  if (
    generation === 0 &&
    (state.used & gateBits.write) === 0 &&
    driver.unsavedWriteModes.includes(variant.mode)
  )
    candidates.push({ event: "unsaved-write", generation, occurrence: 1 });
  if (state.handoffs[generation] < driver.handoffCompletionsPerGeneration[generation])
    candidates.push({ event: "handoff-complete", generation, occurrence: 1 });
  if (
    state.stopAnswerPending &&
    state.stopGeneration === generation &&
    !state.savesRefused &&
    !state.savesHeld
  )
    candidates.push({ event: "stop-answer", generation, occurrence: 1 });
  // Dispatch takes the person's retry at any point after the first frame: `retryMessageDelivery`
  // refuses only a deleted message. The agent's own reply is a bound: a plain Send's, once
  // Dispatch holds attempt 1 withdrawn, where the reply naming it lands on the retry.
  if (state.retry === null) candidates.push({ event: "retry", generation, occurrence: 1 });
  if (
    variant.kind === "plain" &&
    state.retry !== null &&
    state.agentReply === null &&
    state.stored === "withdrawn"
  )
    candidates.push({ event: "agent-reply", generation, occurrence: 1 });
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
    if (!driver.events.includes(step.event) && !(named && driver.namedEvents.includes(step.event)))
      continue;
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

/** One attempt's part of a restart: its dead owner and host gates are abandoned. */
function restartAttempt(attempt: AttemptModel, variant: OrderVariant, withinBound: boolean): void {
  // A restart after the mod took the frame as a prompt, before any row, cannot tell whether
  // Claude Code has it: the turn file saved that the mod took it, and no row of its own exists.
  const promptWithoutRow =
    variant.host === "claude" &&
    variant.mode === "mod-prompt" &&
    variant.kind === "plain" &&
    attempt.hostHandoffComplete &&
    !attempt.card &&
    !attempt.written &&
    !attempt.withdrawn &&
    !attempt.confirmed &&
    !attempt.refused &&
    attempt.stored === "none";
  // A record a write that ended unanswered left handed stays so; beside the bridge that takes
  // receipts, that bridge keeps the line queued, and its own Stop withdraws it.
  const handedUnanswered =
    variant.host === "claude" &&
    variant.kind === "plain" &&
    (attempt.ready ||
      (variant.mode !== "receipts" &&
        (attempt.restoredHanding === "restored" ||
          attempt.restoredHanding === "covered" ||
          attempt.restoredHanding === "unguarded"))) &&
    !attempt.hostHandoffComplete &&
    !attempt.written &&
    !attempt.withdrawn &&
    !attempt.confirmed &&
    !attempt.refused &&
    attempt.stored === "none";
  // A restart passes the bound unless it comes within it.
  attempt.restoredHanding = !handedUnanswered
    ? "none"
    : unknownHanding(attempt, variant, withinBound);
  if (["untold", "new-delivery", "marked"].includes(attempt.restoredHanding))
    attempt.cannotTell = true;
  attempt.stopCovered = false;
  attempt.queue = [];
  attempt.waitingDeliveries = 0;
  attempt.owner = false;
  attempt.passHolds = false;
  attempt.ready = false;
  attempt.frameHolds = false;
  attempt.unacceptedPathTaken = false;
  attempt.hostHandoffComplete = false;
  attempt.frameOwns = false;
  attempt.frameWaits = false;
  attempt.frameFlushes = false;
  // Claude Code's turn file kept the held row's link in the attempt's record, which the restored
  // process decides from (`decide`); the remaining window, a death before that link's save, is
  // the terminal prompt's unsaved write that `nextOrderSteps` bounds.
  if (attempt.rowHeld || promptWithoutRow) attempt.cannotTell = true;
  attempt.rowHeld = false;
  // A withdrawal's Stop answer is owed once Dispatch can no longer record that answer. Claude Code
  // saves when it recorded each withdrawal its Stop's answer names (`withdrawn_recorded_at`), and
  // each withdrawal a Stop makes here is named, so a restarted process waits out that same window
  // (`beginOrderSettlement`): its restart leaves `stopDue` as it was. Oh My Pi owes the answer of a
  // withdrawal it restores at once.
  if (attempt.withdrawn && variant.host !== "claude") attempt.stopDue = true;
  // Claude Code saves that a command started, never its result: its restart answers the
  // command as interrupted. The old process's result request can still commit first.
  if (
    attempt.command === "running" ||
    (variant.host === "claude" && attempt.command === "ran" && !attempt.commandAnswered)
  )
    attempt.command = "unknown";
  attempt.restoredCommand = attempt.command !== "none" && !attempt.commandAnswered;
}
/** How a Send handed over with its write unknown stands: a Stop's cover of it leaves it unknown
 *  (`marked`); within its bound a frame may hand it over again where the host guards a second
 *  write (`covered`, `restored`), and beside the released bridge none does (`unguarded`); past it
 *  it gets the cannot-tell, at its recovery's answer beside the released bridge (`new-delivery`).
 *  `withinBound` says whether its bound is still to pass. */
function unknownHanding(
  attempt: AttemptModel,
  variant: OrderVariant,
  withinBound: boolean
): AttemptModel["restoredHanding"] {
  if (attempt.stopCovered) return "marked";
  if (variant.mode === "released") return withinBound ? "unguarded" : "new-delivery";
  if (!withinBound) return "untold";
  return variant.mode === "mod-prompt" ? "covered" : "restored";
}
/** The host's clock passes the bound of every Send handed over so far: a Send handed over with its
 *  write unknown that no frame has decided gets the cannot-tell (`untold`, or `new-delivery` where
 *  a new delivery's frame waits queued), and beside the bridge a Stop's mark of one may post its
 *  reply at once (`due`). */
function passBound(state: OrderModelState, variant: OrderVariant): void {
  state.boundPassed = true;
  for (const attempt of attemptsOf(state)) {
    if (
      attempt.restoredHanding === "covered" ||
      attempt.restoredHanding === "restored" ||
      attempt.restoredHanding === "unguarded"
    ) {
      // A new delivery's frame still queued asks Dispatch, and posts the reply at its answer.
      attempt.restoredHanding =
        attempt.waitingDeliveries > 0 || attempt.restoredHanding === "unguarded"
          ? "new-delivery"
          : "untold";
      attempt.waitingDeliveries = 0;
      attempt.cannotTell = true;
    } else if (attempt.restoredHanding === "marked" && !byWords(variant))
      attempt.restoredHanding = "due";
  }
}
/** The process dies and a new one restores the same directory: dead owners and host gates are
 *  abandoned, and arrived HTTP requests are retained. */
function restartProcess(state: OrderModelState, variant: OrderVariant, withinBound = false): void {
  state.generation = 1;
  state.stopAnswerPending = false;
  state.boundPassed = !withinBound;
  state.restoreReadPending = false;
  state.lineUnreached = false;
  for (const attempt of attemptsOf(state)) restartAttempt(attempt, variant, withinBound);
  if (state.retry !== null) {
    state.retry.behind = 0;
    state.retry.walkPending = false;
  }
  // Oh My Pi's `session_start` restores, then at once runs the work its heartbeat runs: one
  // pass's walk that is the restart's own effect, not one of the bounded passes.
  if (variant.host === "pi") recoveryPass(state, variant);
}
/**
 * The person's Stop: it withdraws each Send the session holds with no saved native write, started
 * command, known result or nonwithdrawable live host hold, attempt by attempt, and its answer
 * names each withdrawn attempt (`withdrawn_attempts`).
 */
/** In a pane, a Stop left unknown a Send whose line its cancel could not reach, and its answer has
 *  gone: only named orders press a second Stop, whose cancel reaches that line. */
function secondStopReaches(state: OrderModelState, variant: OrderVariant): boolean {
  return (
    variant.host === "claude" &&
    variant.mode === "bridge" &&
    variant.kind === "plain" &&
    state.stops.length === 1 &&
    (state.restoredHanding === "marked" ||
      state.restoredHanding === "due" ||
      cannotTellStored(state)) &&
    state.lineUnreached &&
    !state.stopAnswerPending &&
    !state.savesRefused
  );
}
function cannotTellPosting(state: OrderModelState, attempt: AttemptModel): boolean {
  return state.requests.some(
    (request) => attemptOf(state, request) === attempt && request.purpose === "cannot-tell"
  );
}
function cannotTellStored(attempt: AttemptModel): boolean {
  return attempt.stored === "cannot-tell";
}
/** The bridge removes untaken the line of a Send a Stop left unknown, which withdraws it: the Stop's
 *  answer names it, or, once its cannot-tell reply is on its way or stands, which that naming would
 *  overwrite, the plugin posts the bridge's late withdrawal reply over it instead, after that post's
 *  answer. */
function removedMarkWithdrawn(state: OrderModelState): void {
  state.hostHandoffComplete = true;
  state.frameHolds = false;
  if (cannotTellPosting(state, state)) {
    state.withdrawnLateOwed = true;
    return;
  }
  if (cannotTellStored(state)) {
    addRequest(state, state, "reply", "receipt", "stop-error");
    return;
  }
  state.restoredHanding = "none";
  state.cannotTell = false;
  state.withdrawn = true;
}
function stopSession(state: OrderModelState, variant: OrderVariant): void {
  state.stops.push(state.generation);
  state.stopGeneration = state.generation;
  // Claude's Stop settles frames still waiting for an earlier frame's preparation. A frame already
  // preparing behind a pass keeps its own recovery step.
  const preparing =
    variant.host === "claude" &&
    state.requests.some(
      (request) =>
        request.retry === undefined &&
        request.id.generation === state.generation &&
        request.entry === "frame" &&
        (request.id.route === "accept" || request.id.route === "recover")
    );
  for (const attempt of attemptsOf(state)) {
    const retry = attempt === state ? null : (attempt as RetryModel);
    // The retry is the session's to withdraw once its frame came: prepared, or, in Claude Code's
    // channel, waiting its turn there. Oh My Pi's Stop withdraws a Send only once its accept is
    // open (`openUserTurnAccepts`), so a frame still waiting in its relay is not withdrawn.
    const held =
      retry === null || retry.asked || (variant.host !== "pi" && retry.queue.includes("frame"));
    // The router hands a plain Send to the Claude mod as a prompt right after the frame's
    // accept answer, and the mod's Stop withdraws no prompt in flight.
    const livePrompt =
      variant.host === "claude" &&
      variant.mode === "mod-prompt" &&
      variant.kind === "plain" &&
      attempt.ready;
    // The bridge's line out of the cancel's reach is withdrawn by nothing either.
    const liveLine = inPane(variant) && attempt === state && state.lineUnreached;
    if (
      (livePrompt || liveLine) &&
      attempt.ready &&
      !attempt.written &&
      !attempt.withdrawn &&
      !attempt.hostHandoffComplete
    )
      attempt.stopCovered = true;
    // A Send handed over before a restart within its bound that no frame has decided since may
    // have been written: the Stop leaves it unknown (`coverHanded`) and withdraws nothing.
    if (
      attempt.restoredHanding === "covered" ||
      attempt.restoredHanding === "restored" ||
      attempt.restoredHanding === "unguarded"
    ) {
      attempt.restoredHanding = "marked";
      attempt.cannotTell = true;
      continue;
    }
    const unstarted = attempt.command === "none" || attempt.command === "queued";
    if (
      held &&
      !attempt.refused &&
      !attempt.written &&
      // A Send whose write cannot be told may be Claude Code's: no Stop withdraws it.
      !attempt.cannotTell &&
      unstarted &&
      attempt.stored === "none" &&
      !livePrompt &&
      !liveLine
    ) {
      attempt.withdrawn = true;
      attempt.hostHandoffComplete = true;
      attempt.frameHolds = false;
      if (retry === null ? preparing : !retry.asked)
        attempt.queue = attempt.queue.filter((entry) => entry !== "frame");
      // Oh My Pi's Stop settles the claim of the input it withdrew (`withdrawUnhanded`), so the
      // relay hands over the next frame while the withdrawn one still awaits its flush.
      if (attempt.frameFlushes) {
        attempt.frameFlushes = false;
        frameEnded(state, attempt);
      }
    }
  }
  state.stopAnswerPending = true;
}
/** Dispatch opens attempt 2, an Aside to the same session, and the relay delivers its frame. */
function openRetry(state: OrderModelState): void {
  state.retry = {
    ...initialAttempt(),
    queue: ["frame"],
    asked: false,
    behind: (state.frameOwns ? 1 : 0) + state.queue.filter((entry) => entry === "frame").length,
    walkPending: false,
    arrivals: Array<number>(2 * routes.length).fill(0),
  };
}
/**
 * The agent's reply, which names attempt 1 (the CLI's own fallback, `messageCommand`). It comes
 * only once Dispatch holds attempt 1 withdrawn (`nextOrderSteps`), so Dispatch stores it on the
 * session's later attempt (`answerMessageDelivery`); a withdrawn retry stores nothing, and a
 * reply stores over an error report, the cannot-tell reply among them, of which Dispatch keeps
 * the reason alone and lets a later reply decide the attempt.
 */
function agentReply(state: OrderModelState): void {
  state.agentReply = state.generation;
  state.replyPosts++;
  const target = state.retry;
  if (target === null) throw new Error("The agent's reply came before the retry");
  if (target.stored === "none" || target.stored === "stop-error" || target.stored === "cannot-tell")
    target.stored = "answered";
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
        request.retry === undefined &&
        request.id.generation === step.request?.generation &&
        request.id.route === step.request?.route &&
        request.id.ordinal === step.request?.ordinal
    );
    const request = state.requests[index];
    if (request === undefined) throw new Error(`Request has not arrived: ${formatOrderStep(step)}`);
    if (step.event === "accept" || step.event === "reply") {
      commitRequest(state, request);
      return state;
    }
    if (step.event !== "answer" && step.event !== "recover" && step.event !== "reply-answer")
      throw new Error(`${formatOrderStep(step)} names a request but releases no answer`);
    answerRequest(state, index, step.event, variant);
    pumpAll(state, variant);
    return state;
  }
  switch (step.event) {
    case "frame":
      state.framed = true;
      state.queue.push("frame");
      break;
    case "redeliver-unnamed":
    case "redeliver":
      state.redeliveries[state.generation]++;
      state.queue.push("frame");
      if (state.restoredHanding === "covered") state.waitingDeliveries++;
      // A new delivery of a Send whose cannot-tell reply was asked already finds that answer in
      // its record, and waits for no answer as every frame of it does.
      if (
        state.restoredHanding === "untold" &&
        variant.mode === "mod-prompt" &&
        !state.confirmed &&
        !state.requests.some(
          (request) => attemptOf(state, request) === state && request.purpose === "cannot-tell"
        )
      )
        state.restoredHanding = "new-delivery";
      break;
    case "pass":
      state.passes[state.generation]++;
      recoveryPass(state, variant);
      break;
    case "restart":
      restartProcess(state, variant);
      break;
    case "restart-within-bound":
      restartProcess(state, variant, true);
      break;
    case "restart-read-fails":
      restartProcess(state, variant, true);
      state.restoreReadPending = true;
      break;
    case "line-unreached":
      state.lineUnreached = true;
      break;
    case "request-not-sent":
      // A refusal that wrote nothing: the plugin clears the Send's handoff record and takes its
      // hand-over back, and the frame that handed it over fails, so the next frame hands it over
      // again. After an earlier offer whose write may have run unseen nothing says nothing was
      // written, so the record stays handed with its write unknown, and its handoff record stays.
      state.ready = false;
      state.frameHolds = false;
      if (state.earlierOfferUnknown) {
        state.restoredHanding = unknownHanding(state, variant, !state.boundPassed);
        if (state.restoredHanding !== "covered") state.cannotTell = true;
        state.stopCovered = false;
      } else if (state.stopCovered && state.savesRefused) {
        // The disk refuses the save of the refusal, which leaves the record as the Stop's cover
        // made it, unknown: no frame hands the Send over again, and it gets the cannot-tell reply
        // at its bound, as a Stop's mark does.
        state.restoredHanding = "marked";
        state.cannotTell = true;
        state.stopCovered = false;
      } else if (state.stopCovered) {
        // The Stop's answer has gone out and named nothing of the covered Send, so its refusal
        // comes after that answer: the Send settles failed once and is handed over no more.
        state.stopCovered = false;
        addRequest(state, state, "reply", "frame", "stop-error");
      }
      break;
    case "taken-row-unsaved": {
      state.used |= gateBits.write;
      // Claude Code took the line: the take stands though its row did not save, and the plugin
      // reports it taken; the settled line saves the row within the same step, and the written
      // receipt goes out beside that report.
      const held = heldAttempt(state);
      if (held.ready && !held.withdrawn && !held.written) {
        held.written = true;
        held.stopCovered = false;
        addRequest(state, held, "written", "receipt", "taken");
        addRequest(state, held, "written", "receipt", "written");
      }
      break;
    }
    case "line-refused":
      // The bridge wrote nothing of the line, so the plugin takes its hand-over back, and the frame
      // that handed it over fails, so the next frame hands it over again.
      state.ready = false;
      state.frameHolds = false;
      break;
    case "broker-redeliver":
      state.brokerRedeliveries++;
      state.queue.push("frame");
      break;
    case "clock":
      passBound(state, variant);
      break;
    // The released bridge's not-taken answer, given after it may have written the line, tells as
    // little as no answer.
    case "write-not-taken":
    case "write-unanswered":
      // The plugin saves the record handed with its write unknown, and the frame that handed it
      // over fails, so no ACK of it reaches the broker.
      state.unansweredWrites++;
      state.ready = false;
      state.frameHolds = false;
      state.restoredHanding = unknownHanding(state, variant, !state.boundPassed);
      if (state.restoredHanding === "untold" || state.restoredHanding === "new-delivery")
        state.cannotTell = true;
      break;
    case "stop":
      // By a second Stop the line the first one's cancel could not reach has come to the bridge.
      if (state.stops.length === 1 && secondStopReaches(state, variant)) {
        state.lineUnreached = false;
        removedMarkWithdrawn(state);
      }
      stopSession(state, variant);
      break;
    case "stop-save-fails":
      // The records are in memory at once, where every frame and pass reads them; only the
      // Stop's answer waits for their save.
      stopSession(state, variant);
      state.savesRefused = true;
      break;
    case "saves-land":
      state.savesRefused = false;
      break;
    case "handed-save-held":
      state.savesHeld = true;
      break;
    case "handed-save-lands":
      state.savesHeld = false;
      if (state.handSaving) {
        state.handSaving = false;
        // The frame reads the record again once its save lands, and hands over no Send a Stop
        // withdrew meanwhile.
        if (!state.withdrawn) state.ready = true;
      }
      break;
    case "stop-answer":
      // Dispatch withdraws each attempt the answer names, skipping one the session answered with a
      // reply or a command outcome (`recordWithdrawals`).
      for (const attempt of attemptsOf(state)) {
        if (attempt.withdrawn && (attempt.stored === "none" || attempt.stored === "stop-error"))
          attempt.stored = "withdrawn";
      }
      state.stopAnswerPending = false;
      break;
    case "write": {
      state.used |= gateBits.write;
      const held = heldAttempt(state);
      if (held.ready && !held.withdrawn && !held.written) {
        held.written = true;
        held.stopCovered = false;
        // Claude Code's router holds a prompt's row that comes before the mod answers the write,
        // and its receipt posts only at the answer "prompt" (`handoff-complete`). A row of the words
        // of a Send whose write cannot be told is no row of that Send alone, so it posts none.
        if (variant.host === "claude" && variant.mode === "mod-prompt" && !held.hostHandoffComplete)
          held.rowHeld = true;
        else if (!held.cannotTell) held.queue.push("written");
      }
      break;
    }
    case "unsaved-write": {
      state.used |= gateBits.write;
      // The host wrote the Send's tagged row, and neither the plugin's record of the write nor its
      // receipt outlived the process: no receipt is queued, and the restored process reads the
      // row back from the host's own transcript before anything else reads its saved state.
      const held = heldAttempt(state);
      if (held.ready && !held.withdrawn && !held.written) held.written = true;
      restartProcess(state, variant);
      break;
    }
    case "handoff-complete": {
      state.handoffs[state.generation]++;
      const held = heldAttempt(state);
      held.frameHolds = false;
      held.hostHandoffComplete = true;
      held.stopCovered = false;
      if (held.rowHeld) {
        held.rowHeld = false;
        held.queue.push("written");
      }
      // A recovery handoff has no separate HTTP answer holding the owner.
      if (
        !state.requests.some(
          (request) =>
            request.id.generation === state.generation && attemptOf(state, request) === held
        )
      )
        held.owner = false;
      break;
    }
    case "command-start": {
      state.used |= gateBits["command-start"];
      const held = heldAttempt(state);
      if (held.ready && held.command === "queued" && !held.withdrawn && !held.restoredCommand) {
        held.command = "running";
        state.commandRuns = 1;
        held.frameHolds = false;
        held.hostHandoffComplete = true;
      }
      // The flush Oh My Pi's frame awaited ends, and its handler returns.
      for (const attempt of attemptsOf(state)) {
        if (!attempt.frameFlushes) continue;
        attempt.frameFlushes = false;
        frameEnded(state, attempt);
      }
      break;
    }
    case "command-result": {
      state.used |= gateBits["command-result"];
      const running =
        attemptsOf(state).find((attempt) => attempt.command === "running") ?? heldAttempt(state);
      running.command = "ran";
      addRequest(state, running, "reply", "command", "ran");
      break;
    }
    case "retry":
      openRetry(state);
      break;
    case "agent-reply":
      agentReply(state);
      break;
  }
  pumpAll(state, variant);
  return state;
}

export function formatOrderStep(step: OrderStep): string {
  const request = step.request;
  return request === undefined
    ? `${step.event}@${step.generation}.${step.occurrence}`
    : `${step.event}(${request.generation}/${request.route}/${request.ordinal})`;
}
/** The graph's identity of a state: all of it but the retry's arrival counts, which nothing after
 *  reads but a runner's comparison of arrivals (`RetryModel.arrivals`). */
export function orderStateKey(state: OrderModelState): string {
  const retry = state.retry;
  if (retry === null) return JSON.stringify(state);
  const { arrivals: _arrivals, ...rest } = retry;
  return JSON.stringify({ ...state, retry: rest });
}
/**
 * Each operation the reference has made arrive at Dispatch, as generation/route/ordinal: every
 * request either attempt has sent (the retry's routes marked `#2`), the agent's reply, and the
 * Stop's answer, which goes out on the agent stream at the Stop.
 */
export function orderArrivals(state: OrderModelState): string[] {
  const arrived: string[] = [];
  const counted = [
    [state.ordinals, ""],
    [state.retry?.arrivals ?? [], "#2"],
  ] as const;
  for (const [counts, attempt] of counted) {
    for (const [slot, count] of counts.entries()) {
      const generation = Math.floor(slot / routes.length);
      const route = routes[slot % routes.length];
      for (let ordinal = 1; ordinal <= count; ordinal++)
        arrived.push(`${generation}/${route}${attempt}/${ordinal}`);
    }
  }
  if (state.agentReply !== null) arrived.push(`${state.agentReply}/agent-reply/1`);
  for (const generation of [0, 1] as const) {
    const pressed = state.stops.filter((stop) => stop === generation).length;
    // The latest Stop answers only once a save of its records lands.
    const answered =
      (state.savesRefused || state.savesHeld) && generation === state.stopGeneration
        ? pressed - 1
        : pressed;
    for (let ordinal = 1; ordinal <= answered; ordinal++)
      arrived.push(`${generation}/stop-answer/${ordinal}`);
  }
  return arrived.sort();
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
export function beginOrderSettlement(
  previous: OrderModelState,
  variant: OrderVariant
): OrderModelState {
  const state = structuredClone(previous);
  state.stopAnswerPending = false;
  for (const attempt of attemptsOf(state)) attempt.stopDue = attempt.withdrawn;
  // The window a withdrawal's answer waits out is longer than a Send's bound, so its end passes
  // every bound too.
  if (attemptsOf(state).some((attempt) => attempt.withdrawn)) passBound(state, variant);
  return state;
}
export interface OrderSettlementStep {
  readonly state: OrderModelState;
  /** `state` is settlement's fixed point: nothing more reaches Dispatch or the host. */
  readonly settled: boolean;
}
/** Whether settlement has nothing left to do for `attempt`: Dispatch refused it for good, holds
 *  the write receipt of a plain Send the host wrote and can tell it wrote, or holds the outcome of
 *  any other. */
function attemptSettled(attempt: AttemptModel, variant: OrderVariant): boolean {
  if (attempt.refused) return true;
  return variant.kind === "plain" && attempt.written && !attempt.cannotTell
    ? attempt.receipt
    : attempt.stored !== "none";
}
/** Whether settlement leaves nothing for `attempt` (`attemptSettled`), and the host's heartbeat
 *  nothing either. Claude Code's walks a retry a Stop withdrew before its frame's prepare, whose
 *  answer is owed, until it confirms its refusal: by the answer to its error reply, or by the
 *  thread that shows Dispatch holds an outcome of the attempt (`recoveryPass`). Oh My Pi's walks
 *  a refused attempt's owed withdrawal until its own refusal finishes it (`piWithdrawalOwed`). */
function settledFor(state: OrderModelState, attempt: AttemptModel, variant: OrderVariant): boolean {
  const retry = state.retry;
  const walked =
    (variant.host === "claude" &&
      attempt === retry &&
      !retry.asked &&
      retry.withdrawn &&
      retry.stopDue &&
      !retry.confirmed &&
      !retry.refused) ||
    (variant.host === "pi" && piWithdrawalOwed(attempt));
  // A Stop's mark whose bound no step passes waits for it past the order's end, with nothing more
  // for the host to do.
  const waitsForBound =
    (attempt.restoredHanding === "marked" || attempt.restoredHanding === "unguarded") &&
    !state.boundPassed;
  return !walked && (waitsForBound || attemptSettled(attempt, variant));
}
/**
 * One step of settlement: the commit or answer of the first held HTTP request, in arrival
 * order; with none held, a restored command's reply, the host handoff's return, the next
 * host effect, or another relay frame or recovery pass of the first unsettled attempt.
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
  const restored = attemptsOf(previous).findIndex(
    (attempt) => attempt.restoredCommand && !attempt.commandAnswered && !attempt.withdrawn
  );
  if (restored >= 0) {
    const state = structuredClone(previous);
    const attempt = attemptsOf(state)[restored] as AttemptModel;
    attempt.owner = false;
    attempt.queue.push("pass");
    pumpAll(state, variant);
    return { state, settled: false };
  }
  const held = heldAttempt(previous);
  if (
    variant.kind === "plain" &&
    held.ready &&
    !held.hostHandoffComplete &&
    (!inPane(variant) || held.withdrawn || (held.written && held.confirmed))
  ) {
    const step: OrderStep = {
      event: "handoff-complete",
      generation: previous.generation,
      occurrence: 1,
    };
    return { state: advanceOrderState(previous, step, variant), settled: false };
  }
  if (attemptsOf(previous).every((attempt) => settledFor(previous, attempt, variant))) {
    const state = structuredClone(previous);
    for (const attempt of attemptsOf(state)) {
      attempt.hostHandoffComplete = true;
      // The relay sends a frame again that no live ACK reached, and the session shows each frame
      // of an attempt Dispatch refused, and no Stop withdrew, as a card.
      if (attempt.refused && !attempt.withdrawn) attempt.card = true;
    }
    state.relayAckCommitted = true;
    return { state, settled: true };
  }
  if (
    held.ready &&
    !held.withdrawn &&
    (variant.kind === "plain" ? !held.written : !attemptSettled(held, variant))
  ) {
    const event =
      variant.kind === "plain"
        ? "write"
        : held.command === "running"
          ? "command-result"
          : "command-start";
    const step: OrderStep = { event, generation: previous.generation, occurrence: 1 };
    return { state: advanceOrderState(previous, step, variant), settled: false };
  }
  // An unsettled relay frame and recovery continue during settling, outside the
  // enumerated prefix. Neither re-executes a saved command or native write.
  const state = structuredClone(previous);
  const attempt = attemptsOf(state).find((open) => !settledFor(state, open, variant));
  if (attempt === undefined) throw new Error("Settlement found no unsettled attempt");
  attempt.owner = false;
  attempt.frameHolds = false;
  // A Send left unknown asks nothing at a frame of it, and settlement's heartbeat pass posts its
  // reply.
  const unknown =
    attempt.restoredHanding === "unguarded" ||
    attempt.restoredHanding === "untold" ||
    attempt.restoredHanding === "marked" ||
    attempt.restoredHanding === "due";
  if (attempt.restoredHanding === "marked" && state.boundPassed) attempt.restoredHanding = "due";
  attempt.queue.push(
    attempt.withdrawn || attempt.restoredCommand || unknown || state.restoreReadPending
      ? "pass"
      : "frame"
  );
  pumpAll(state, variant);
  return { state, settled: false };
}
/** Finish held HTTP in arrival order, lose an unsent Stop answer, and expire its answer window. */
export function settleOrderState(
  previous: OrderModelState,
  variant: OrderVariant
): OrderModelState {
  let state = beginOrderSettlement(previous, variant);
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
  if (state.retry !== null) {
    if (state.stored === "withdrawn") return "retried-after-withdrawal";
    if (
      state.generation === 1 &&
      !state.withdrawn &&
      !state.refused &&
      state.stored === "none" &&
      !state.written &&
      !state.ready &&
      state.command === "none"
    )
      return "retried-restored-older";
    return state.retry.refused ? "retried-card" : "retried-turn";
  }
  if (state.withdrawn) {
    if (state.stored === "withdrawn") return "withdrawn-stop-answer-recorded";
    if (state.stopGeneration < state.generation) return "withdrawn-stop-answer-lost";
    return state.accepted ? "withdrawn" : "withdrawn-during-accept";
  }
  if (state.stored !== "none") return "answered";
  if (state.written) return "written";
  if (state.command === "running") return "command-started";
  if (state.command === "unknown") return "command-interrupted";
  if (state.command === "not-sent") return "command-not-started-at-restart";
  if (state.command === "ran") return "command-result-held";
  // A live Send whose refusal the disk refused to save stays accepted and undecided.
  if (state.ready || (state.generation === 0 && state.restoredHanding === "marked"))
    return "accepted";
  return state.generation === 1 ? "restored-unwritten-no-live-hold" : "accept-open";
}

/**
 * State/event pairs reached by the bounded order machine, not an impossible Cartesian table.
 * `retried-turn/agent-reply` and `retried-card/agent-reply` are outside the bound: a reply naming
 * attempt 1 that no Stop withdrew stays on it, even with a same-session retry. The Go reply-route
 * test `TestAReplyNamingAnAttemptNoStopWithdrewStaysOnItAfterARetry` in
 * `packages/envoy/internal/dispatch/api/message_reply_stop_order_test.go` holds that rule for
 * both API versions. The orders take the withdrawn branch (`retried-after-withdrawal/agent-reply`).
 */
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
    "retry",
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
    "retry",
    "stop",
    "stop-answer",
    "unsaved-write",
    "write",
  ],
  answered: [
    "accept",
    "answer",
    "command-start",
    "pass",
    "recover",
    "redeliver",
    "reply",
    "reply-answer",
    "restart",
    "retry",
    "stop",
    "stop-answer",
    "write",
  ],
  "command-interrupted": ["pass", "redeliver", "reply", "retry", "stop", "stop-answer"],
  "command-not-started-at-restart": [
    "command-start",
    "pass",
    "redeliver",
    "reply",
    "retry",
    "stop",
    "stop-answer",
  ],
  "command-result-held": [
    "accept",
    "answer",
    "pass",
    "redeliver",
    "reply",
    "restart",
    "retry",
    "stop",
    "stop-answer",
  ],
  "command-started": [
    "accept",
    "answer",
    "command-result",
    "pass",
    "redeliver",
    "restart",
    "retry",
    "stop",
    "stop-answer",
  ],
  "restored-unwritten-no-live-hold": [
    "accept",
    "answer",
    "command-start",
    "pass",
    "recover",
    "redeliver",
    "reply",
    "retry",
    "stop",
    "stop-answer",
    "write",
  ],
  "retried-after-withdrawal": [
    "accept",
    "agent-reply",
    "answer",
    "command-result",
    "command-start",
    "handoff-complete",
    "pass",
    "recover",
    "redeliver",
    "restart",
    "unsaved-write",
    "write",
  ],
  "retried-card": [
    "accept",
    "answer",
    "command-result",
    "command-start",
    "handoff-complete",
    "pass",
    "recover",
    "redeliver",
    "reply",
    "reply-answer",
    "restart",
    "stop",
    "stop-answer",
    "unsaved-write",
    "write",
  ],
  "retried-restored-older": [
    "accept",
    "answer",
    "command-result",
    "command-start",
    "handoff-complete",
    "pass",
    "recover",
    "reply",
    "redeliver",
    "stop",
    "stop-answer",
    "write",
  ],
  "retried-turn": [
    "accept",
    "answer",
    "command-result",
    "command-start",
    "handoff-complete",
    "pass",
    "recover",
    "redeliver",
    "reply",
    "reply-answer",
    "restart",
    "stop",
    "stop-answer",
    "unsaved-write",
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
    "retry",
    "stop-answer",
    "write",
  ],
  "withdrawn-during-accept": [
    "accept",
    "command-start",
    "pass",
    "recover",
    "redeliver",
    "restart",
    "retry",
    "stop-answer",
    "write",
  ],
  "withdrawn-stop-answer-lost": [
    "accept",
    "answer",
    "command-start",
    "pass",
    "recover",
    "redeliver",
    "reply",
    "reply-answer",
    "retry",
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
    "retry",
    "write",
  ],
  written: [
    "accept",
    "answer",
    "handoff-complete",
    "pass",
    "recover",
    "redeliver",
    "reply",
    "reply-answer",
    "restart",
    "retry",
    "stop",
    "stop-answer",
  ],
} as const satisfies Partial<Record<AttemptState, readonly OrderEvent[]>>;
const effects: Record<OrderEvent, string> = {
  frame: "Reserve the initial frame before asking Dispatch for acceptance; show no card.",
  redeliver:
    "Route a distinct frame through the same attempt owner; do not duplicate a saved write, live hold, command or withdrawal. Oh My Pi's frame of a withdrawal whose answer is not owed asks nothing.",
  pass: "Run this independently identified recovery pass under the attempt owner, reading state only when its queued action runs; add no step while an earlier pass still runs the step it started at once, or while a pass's step waits queued. An Oh My Pi pass walks only what its heartbeat walks: an owed withdrawal, an unconfirmed saved write, or a restored command with no answer. A Codex pass asks nothing of a Send this process queued to Codex until Codex writes it.",
  restart:
    "Start a new process from saved state; abandon dead owners and host gates while retaining arrived HTTP requests. Claude Code and Codex run no pass yet; Oh My Pi runs its startup recovery at once, one pass's walk that is not a bounded pass. A Claude Code terminal Send whose row its router held for the mod's answer is one whose write cannot be told: its frame, or a pass, posts the cannot-tell reply and hands nothing over, and no Stop withdraws it. One its host holds with no answer to its write is handed over again by a frame, beside the mod only by one under the event id of the frame that handed it over, which the mod writes once, a new delivery of it posting the cannot-tell reply and handing nothing over; and a Stop before a frame decides it withdraws nothing and leaves it unknown, and a pass posts its cannot-tell reply, beside the mod one that starts after that Stop.",
  stop: "Withdraw a Send with no saved native write, started command, known result or nonwithdrawable live host hold; save the withdrawal before the Stop answer.",
  "stop-answer":
    "Record only the actual stopped agent-stream answer's named withdrawals, preserving Not run.",
  write:
    "Attempt native progress even after Stop; never write a withdrawn Send, and write every other plain Send once. A Claude Code terminal prompt's row that comes before the mod's answer is held, and its write receipt posts at that answer.",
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
  retry:
    "Open attempt 2, an Aside to the same session, and deliver its frame. Its accept answers 200 where no attempt of the message holds the acceptance, making the retry the session's turn, and 409 ACCEPT_ALREADY_ACCEPTED where attempt 1 holds it, making its frame a card; attempt 1's accept or recovery after the retry is refused for good (409 ACCEPT_SUPERSEDED or ACCEPT_ALREADY_ACCEPTED), a live frame of it becoming a card. Attempt 1's saved outcome does not change.",
  "agent-reply":
    "Post the agent's reply, which names attempt 1, which Dispatch holds withdrawn: Dispatch stores it on attempt 2; a withdrawal or a reply stored first stays.",
  "restart-within-bound":
    "Start a new process from saved state before the bound of any Send the dead one handed over has passed: a Send its host holds with no answer to its write is handed over again by a frame, beside the mod only by one under the event id of the frame that handed it over, and a Stop before a frame decides it leaves it unknown.",
  clock:
    "Pass the bound of every Send handed over: no frame hands a Send whose write may have run unseen over again, and it gets the cannot-tell reply.",
  "write-unanswered":
    "Save the record handed with its write unknown, and fail the frame that handed it over; hand the Send over again only within its bound, beside the mod only under the event id that handed it over, and past the bound post the cannot-tell reply.",
  "write-not-taken":
    "Read the released bridge's not-taken answer as no answer: save the record handed with its write unknown, fail the frame that handed it over, hand the Send over no second time, and past the bound post the cannot-tell reply.",
  "stop-save-fails":
    "Keep the Stop's records in memory, where every frame and pass reads them, while their save fails and goes again, and send the Stop's answer only once a save lands.",
  "saves-land": "Land the next save of the Stop's records, and send the Stop's answer then.",
  "restart-read-fails":
    "Start a new process from saved state within the bound, keeping the failed read of the transcript to make again: a frame of a restored Send asks nothing and hands nothing over until a recovery pass reads the transcript first, and a Stop withdraws by record only a reservation no write of which may have run.",
  "line-unreached":
    "Withdraw nothing of a line the Stop's cancel cannot reach, and cover its Send: the line's answer decides it, and a restart before that answer leaves it unknown.",
  "request-not-sent":
    "Take the hand-over back from a write request that never reached the mod, which wrote nothing, and clear the Send's handoff record before that is saved, and the next frame records it again and hands it over; after an earlier offer that may have written, keep the record handed with its write unknown, and its handoff record.",
  "broker-redeliver":
    "Route the broker's redelivery under the event id of the frame it sends again: beside the mod, one that handed a Send over may hand it over again, which the mod writes once.",
  "redeliver-unnamed":
    "Read a frame with no event id as a new delivery: beside the mod it hands a Send handed over before a restart over no second time, and past the bound posts the cannot-tell reply.",
  "handed-save-held":
    "Hold the frame's hand-over until its save of the handed record lands, and a Stop's answer until its records' save lands after it.",
  "handed-save-lands":
    "Land the held saves: the frame reads the record again and hands the Send over only if it is still handed, so a Stop that withdrew it during the save leaves it unwritten.",
  "taken-row-unsaved":
    "Keep the take of a Send whose row save failed, so no Stop withdraws it, and report it taken with its row unsaved; the settled line then saves the row, and its written receipt follows.",
  "line-refused":
    "Take the hand-over back from a line the bridge refused having written nothing, and fail the frame that handed it over, so the next frame hands the Send over again.",
};
/** An `/order` cell's state and event, `state/event`, as `modelStateEvents` pairs them. */
type OrderCellKey = {
  [State in keyof typeof modelStateEvents]: `${State}/${(typeof modelStateEvents)[State][number]}`;
}[keyof typeof modelStateEvents];
/** The outcomes of the cells where a retried or withdrawn attempt meets another attempt of its
 *  message, in place of their event's own effect. A key names an `/order` cell, so a misspelt one
 *  is a type error, and the check below `ORDER_ATTEMPT_CELLS` throws for one that reaches it
 *  anyway. */
const orderCellOutcomes: Readonly<Partial<Record<OrderCellKey, string>>> = {
  "retried-restored-older/stop":
    "Withdraw the restored attempt 1 and name it with its attempt (`withdrawn_attempts`), attempt 2 too only where this process withdrew it: Dispatch withdraws exactly the named attempts (`recordWithdrawals`), so attempt 1 reads Not run and attempt 2 keeps its turn, its write or its card.",
  "retried-after-withdrawal/agent-reply":
    "The agent's reply names attempt 1, which Dispatch holds withdrawn: Dispatch stores it on attempt 2, the session's later attempt (`answerMessageDelivery`), and attempt 1 stays Not run.",
  "withdrawn-during-accept/stop-answer":
    "Record the withdrawal of an attempt Dispatch holds no acceptance of: the answers list reads a slash Send not_sent at once (`itemRows`' taken attempt), and still does once the late accept commits.",
};
/**
 * The `/order` cells fewer hosts' variants reach than the rule below lists: a Codex refusal
 * reply before the Send is ready, the Stop answer of a Claude mod's live prompt, which the Stop
 * does not withdraw, a write the process's death interrupts before the plugin saves it, which
 * the orders hold only for Claude Code's bridge and Oh My Pi (`nextOrderSteps`), and the Stop's
 * error reply of a withdrawal a process before the restart made, which only Oh My Pi owes at once:
 * Claude Code's saved window keeps it out of every step of an order (`restartAttempt`), and only
 * settlement posts it, which the Claude Code model suite checks of its cell cover instead.
 */
const orderCellHosts: Readonly<Partial<Record<OrderCellKey, readonly AttemptHost[]>>> = {
  "accept-open/reply": codex,
  "accepted/stop-answer": claude,
  "accepted/unsaved-write": ["claude", "pi"],
  "answered/recover": claude,
  "answered/write": claude,
  "restored-unwritten-no-live-hold/reply": ["claude", "codex"],
  "restored-unwritten-no-live-hold/stop-answer": claude,
  "retried-card/unsaved-write": ["claude", "pi"],
  "retried-restored-older/reply": claude,
  "retried-restored-older/stop-answer": claude,
  "retried-turn/unsaved-write": ["claude", "pi"],
  "withdrawn-stop-answer-lost/reply": pi,
  "withdrawn-stop-answer-lost/reply-answer": pi,
};
export const ORDER_ATTEMPT_CELLS: readonly AttemptCell[] = Object.entries(modelStateEvents).flatMap(
  ([key, events]) =>
    events.map((event) => {
      const state = key as keyof typeof modelStateEvents;
      const stopOrCommand =
        state.startsWith("command-") ||
        state.startsWith("withdrawn") ||
        state === "retried-after-withdrawal" ||
        event === "stop" ||
        event === "stop-answer" ||
        event === "command-start" ||
        event === "command-result";
      // Built from the pair `modelStateEvents` holds, which is what `OrderCellKey` spells.
      const cell = `${state}/${event}` as OrderCellKey;
      return {
        key: `${state}/${event}/order`,
        state,
        event,
        hosts: orderCellHosts[cell] ?? (stopOrCommand ? (["claude", "pi"] as const) : all),
        outcome: orderCellOutcomes[cell] ?? effects[event],
        codePaths: [],
        tests: [],
      };
    })
);
// An outcome whose key names no `/order` cell would check nothing.
for (const key of Object.keys(orderCellOutcomes)) {
  if (!ORDER_ATTEMPT_CELLS.some((cell) => cell.key === `${key}/order`))
    throw new Error(`orderCellOutcomes names ${key}, which is no /order cell`);
}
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
        file: claudeAttemptRowTests,
        title:
          "two histories that leave one turn file are told apart by the row the bridge wrote: Z/1's own Send row counts Z/1 written, and the retry card's row does not, so a Stop withdraws Z/1",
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
      "In Claude Code's bridge mode and in Oh My Pi, the restored process reads the Send's own row back before any Stop. The Send counts as written even if the plugin never saved its write: Stop neither withdraws nor names it, no frame hands it over again, and recovery confirms it once Dispatch authorizes that attempt. Claude Code's guarded bridge writes that row under the attempt's exact UUID (`inboxAttemptUUID`: the message's legacy UUID with its low 31 bits XORed with the attempt), read at the restore or appended live, and the live view maps such a row to its message. An exact row proves its own attempt's write only: another attempt's row, a retry's card included, proves nothing of this one. A row under the message's legacy UUID alone counts no attempt written (`claude-write-unknown/stop`). An unreadable transcript proves no Send unwritten. Codex keeps its own rule; a Claude Code terminal prompt has no tag.",
    codePaths: [
      "restoreTurns",
      "readClaudeNativeUserRows",
      "restoredNativeCandidates",
      "userTurnState",
      "inboxAttemptUUID",
      "UserTurnState.nativeRow",
      "UserTurnState.messageOf",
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
        file: claudeRestoreTests,
        title:
          "a restored Send of a file with no records whose own row the bridge writes after the restore's cannot-tell reply gets one written receipt and one take, and nothing is handed over again",
      },
      {
        file: claudeStateTests,
        title:
          "a live user row under a restored reservation's own row id counts it written at once, and leaves a withdrawal alone",
      },
      {
        file: claudeAttemptRowTests,
        title:
          "two histories that leave one turn file are told apart by the row the bridge wrote: Z/1's own Send row counts Z/1 written, and the retry card's row does not, so a Stop withdraws Z/1",
      },
      {
        file: claudeAttemptRowTests,
        title:
          "a redelivered frame of the refused Send is handed to the bridge under its own attempt's id, which the retry card's row does not answer as taken",
      },
      {
        file: claudeInboxTests,
        title:
          "on a guarded bridge a native Send and a card of its own attempt carry one UUID despite different envelope ids and text, another attempt's card carries its own, and each names its message's tag",
      },
      {
        file: claudeInboxTests,
        title:
          "a guarded line's row id is its message's tag with the low 31 bits XORed with the attempt, for attempts 1 to 2,147,483,647, and no other attempt is written",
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
    key: "claude-write-unknown/stop",
    state: "claude-write-unknown",
    event: "stop",
    hosts: claude,
    outcome:
      "The Stop neither withdraws nor names the attempt, with its attempt or with `null`: the Send may have run, and a withdrawal would show it Not run and keep Dispatch from storing its real reply. Where the bridge withdrew a line of that message, stderr says so and the Stop goes on, unlike a bridge withdrawal of an attempt the session cannot identify, which refuses the Stop. A row under the message's legacy UUID alone, which an earlier release or a bridge without the guard writes, or that bridge's answer `taken`, counts no attempt as written, and neither does a guarded bridge's hold of the line. No frame hands the Send to Claude Code or shows it as a card: each returns to the listener, and a miss on the attempt's exact UUID beside such a row writes nothing. Dispatch's thread can settle a legacy row or answer (`claude-write-unknown/thread-read`); otherwise recovery answers the attempt (`claude-write-unknown/recovery`).",
    codePaths: [
      "envoy-channel-server.ts markWaitingPersonMessages finish (`canWithdraw`, `writeUnknown`, and `transcriptUnread` beside another attempt of the message → `stopLeftUnknown`)",
      "user-turn-router.ts prepare and inject (`nativeUnknown`, `nativeUnknownReason`)",
      "withdrawalCandidate (`nativeUnknown`)",
      "UserTurnState.nativeRow and readNativeWrites (a legacy row → `legacyUnknown`)",
      "ReceiptTurnState.legacyAnswer",
      "inject inbox branch: InboxLegacyConflictError → UserTurnState.legacyConflict",
      "createInboxNotifier (`InboxRows`)",
    ],
    tests: [
      {
        file: claudeAttemptRowTests,
        title:
          "on a guarded bridge a Send behind an earlier release's queued line of its message is held back unwritten: it counts no write even where the thread holds that one attempt, no Stop withdraws it, recovery answers it with an error, and the message is written once",
      },
      {
        file: claudeAttemptRowTests,
        title:
          "a superseded answer to a Send's line holds the Send unknown on a bridge without the guard too: no write, no second handoff, and recovery's error reply",
      },
      {
        file: claudeStateTests,
        title:
          "a row under a message's tag alone counts no restored attempt written and leaves each unknown until Dispatch's thread or its own row settles it",
      },
      {
        file: claudeStateTests,
        title:
          "a guarded bridge's hold leaves an attempt unknown that no thread settles until a row of its message's tag appears, and a taken answer under the tag is message-scoped evidence",
      },
      {
        file: claudeInboxTests,
        title:
          "a line carries its attempt's own row id beside its message's tag only where the guard variable names this inbox, and the message's tag alone otherwise",
      },
      {
        file: claudeInboxTests,
        title: `a guarded bridge's \${code} answer rejects with its code, apart from a refusal`,
      },
    ],
  },
  {
    key: "claude-write-unknown/recovery",
    state: "claude-write-unknown",
    event: "recovery",
    hosts: claude,
    outcome:
      "A recovery pass walks the attempt apart from the other reservations (`recoverUnknownWrites`), after Dispatch's thread had its chance to settle a legacy row or answer (`claude-write-unknown/thread-read`): Claude Code gets nothing, and no write receipt is posted. Where Dispatch answers the attempt accepted and unsettled, the pass posts one error reply under the attempt's owner, which says that whether the Send reached the session cannot be told (`NATIVE_WRITE_UNKNOWN_REPLY`), and then records it; Dispatch's final refusal retires the reservation with no reply. An error sets no reply, so where the Send did run, Dispatch still stores the session's later real reply as the attempt's reply, and the attempt reads sent.",
    codePaths: [
      "recover → recoverUnknownWrites → recoverReservations (`writeUnknown` attempts only)",
      "answerUnknownWrite → postHeld (`NATIVE_WRITE_UNKNOWN_REPLY`)",
      "message_delivery.go answerMessageDelivery (a later body reply clears the error and reads sent)",
    ],
    tests: [
      {
        file: claudeAttemptRowTests,
        title:
          "on a guarded bridge a Send behind an earlier release's queued line of its message is held back unwritten: it counts no write even where the thread holds that one attempt, no Stop withdraws it, recovery answers it with an error, and the message is written once",
      },
      {
        file: claudeAttemptRowTests,
        title:
          "a superseded answer to a Send's line holds the Send unknown on a bridge without the guard too: no write, no second handoff, and recovery's error reply",
      },
    ],
  },
  {
    key: "claude-write-unknown/thread-read",
    state: "claude-write-unknown",
    event: "thread-read",
    hosts: claude,
    outcome:
      "Beside a bridge that takes receipts, and only there (367, 368), Dispatch's thread decides only message-scoped evidence (`legacyUnknown`): a row under the message's legacy UUID alone, or the answer `taken` of a bridge without the guard, becomes the attempt's write only where the thread holds this attempt and no other (`threadHoldsOnly`). Under the attempt's owner (`acceptThreadProof`), the session checks again that its id has not moved, that no Stop withdrew the attempt and that the legacy evidence still stands; only then does it count that evidence as the attempt's write, in memory (`acceptLegacyRow`). Recovery then confirms the write once Dispatch authorizes the attempt, or the live answer's write records and confirms it, and nothing is handed to Claude Code. A thread that holds another attempt or two attempts, or cannot be read, proves nothing, and an answer that arrives after the attempt settled under its owner, or after the session moved, confirms nothing. A guarded bridge's hold of the line proves no write even where the thread holds that one attempt: the thread can settle that attempt only after Claude Code appends a row of the message's legacy UUID. Neither does a Stop's unknown mark (`stopLeftUnknown`) with no row or answer under that UUID beside it: recovery's error is then the attempt's only answer.",
    codePaths: [
      "recoverUnknownWritesByReceipts, beside a bridge that takes receipts only (367, 368) → threadProves (`getMessageThread`, `threadHoldsOnly`) → acceptThreadProof (`actOnAttempt`) → ReceiptTurnState.acceptLegacyRow",
      "inject → messageTagWrite (a bridge that takes receipts and names lines by the message's tag: `ReceiptTurnState.legacyAnswer`) → threadProves → acceptThreadProof → write",
      "UserTurnState.legacyConflict (no write proof)",
    ],
    tests: [
      {
        file: claudeAttemptRowTests,
        title:
          "on a guarded bridge a Send behind an earlier release's queued line of its message is held back unwritten: it counts no write even where the thread holds that one attempt, no Stop withdraws it, recovery answers it with an error, and the message is written once",
      },
      {
        file: claudeStateTests,
        title:
          "a row under a message's tag alone counts no restored attempt written and leaves each unknown until Dispatch's thread or its own row settles it",
      },
      {
        file: claudeStateTests,
        title:
          "a guarded bridge's hold leaves an attempt unknown that no thread settles until a row of its message's tag appears, and a taken answer under the tag is message-scoped evidence",
      },
    ],
  },
  {
    key: "accepted-queued-or-writing/write/claude-pane-row",
    state: "accepted-queued-or-writing",
    event: "write",
    hosts: claude,
    outcome:
      "In a Legion pane the awaited row carries the UUID the inbox line used (`AwaitedRow.uuid`): only that row tags the row as the Send's message and runs its write callback. On a guarded bridge it is the attempt's exact UUID and proves that attempt's write; beside an older bridge that takes receipts it is the message's legacy tag, so the callback still requires Dispatch's singleton-thread proof before recording or confirming a write. A row of any other UUID, another attempt's or another message's with the same words, neither consumes the awaited entry nor proves the write, and the live view tags it by the session's own record (`messageOf`). Two Sends take a row by its words instead: in a terminal session, a mod prompt row, which carries no such UUID; and in a pane whose released bridge takes no receipts and names lines by their message (`paneWordsTake`), which writes each row under an id of its own (367, 368), a row of a Send the bridge answered taken.",
    codePaths: [
      "createUserTurnRouter observe (`AwaitedRow.uuid`)",
      "inject → expectRow (`inboxLineRows`)",
      "UserTurnState.messageOf",
    ],
    tests: [
      {
        file: claudeAttemptRowTests,
        title:
          "a pending guarded Send ignores another attempt's same-text native row until its own row arrives",
      },
      {
        file: claudeAttemptRowTests,
        title:
          "a pending guarded Send ignores another message's same-text row, which the live view shows as that message's, until its own row arrives",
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
    key: "codex-held-unwritten/heartbeat",
    state: "codex-held-unwritten",
    event: "heartbeat",
    hosts: codex,
    outcome:
      "A heartbeat while Codex holds the Send this server queued, unwritten, asks Dispatch nothing, also after a redelivered frame recovered the attempt: no `/recover`, second queue or reply. The Send's native row queues its one write receipt on the attempt's owner before the row's record is saved, so a heartbeat during that save waits behind the receipt and asks nothing; a heartbeat after that receipt failed recovers the written Send and posts it again. A restarted server queued nothing, so its first pass recovers a Send a live Codex claimed and expects its row.",
    codePaths: [
      "recoverReservations (`hostHolds`)",
      "codex-user-turns.ts recover",
      "codex-user-turns.ts handoff (`confirmWrite`)",
    ],
    tests: [
      {
        file: codexOrderTests,
        title:
          "a heartbeat after a restarted process's pass queued the Send and its redelivered frame recovered it asks Dispatch nothing before the native row, which posts the one write receipt",
      },
      {
        file: codexTests,
        title:
          "a heartbeat asks Dispatch nothing of a Send this Codex server queued until Codex writes it, and recovers it once when the write's receipt fails",
      },
      {
        file: codexTests,
        title:
          "a heartbeat while a Codex Send's native row is being saved waits behind its write receipt and asks Dispatch nothing",
      },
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
  | "result-unknown"
  | "answered";
/** The command outcome a session's answers list reads for a slash Send (`itemRows`). */
export type SessionAnswerCommand = "ran" | "refused" | "not_sent" | "not_known";
export interface AttemptDispatchExpectation {
  readonly accepted: boolean;
  readonly writeReceipt: "written" | "taken" | "none";
  readonly stored: "none" | "withdrawn" | "stop-error" | "reply" | "refusal";
  readonly commandOutcome: "ran" | "refused" | "not_sent" | null;
  readonly commandResult: string | null;
}
/** What the person sees of one attempt, and what Dispatch holds of it. */
export interface AttemptOutcomeExpectation {
  readonly sees: AttemptSees;
  readonly dispatch: AttemptDispatchExpectation;
}
export interface AttemptExpectation extends AttemptOutcomeExpectation {
  readonly written: 0 | 1;
  /** The attempts of the message the session showed a frame of as a card. */
  readonly cards: number;
  readonly replyPosts: number;
  readonly commandRuns: 0 | 1;
  /** The person's retry, attempt 2, where the order holds one. */
  readonly retry: AttemptOutcomeExpectation | null;
  /** What the session's answers list reads of a slash Send; null for a plain one. */
  readonly answers: SessionAnswerCommand | null;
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
function attemptOutcome(attempt: AttemptModel): AttemptOutcomeExpectation {
  const stored = attempt.stored;
  let sees: AttemptSees = "delivered";
  if (stored === "withdrawn") sees = "not-run";
  // Dispatch keeps the cannot-tell reply as the attempt's error, as it keeps the Stop's, and the
  // runner reads every error it holds alike (`runOrder`'s `seen`).
  else if (stored === "stop-error" || stored === "cannot-tell") sees = "stop-failed";
  else if (stored === "refused") sees = "refused";
  else if (stored === "unknown") sees = "result-unknown";
  else if (stored === "ran" || stored === "not-sent") sees = "command-answered";
  else if (stored === "answered") sees = "answered";
  return {
    sees,
    dispatch: {
      accepted: attempt.accepted,
      writeReceipt: attempt.receipt ? "written" : attempt.takenReported ? "taken" : "none",
      stored:
        stored === "ran" || stored === "not-sent" || stored === "unknown" || stored === "answered"
          ? "reply"
          : stored === "refused"
            ? "refusal"
            : stored === "cannot-tell"
              ? "stop-error"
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
  };
}
/**
 * The command outcome a session's answers list reads for a slash Send (`itemRows` in
 * `sessionanswers.go`): the accepted attempt's recorded outcome, else not sent where a Stop
 * withdrew it before any reply, else what its reply's words show, which no host reply of the
 * orders classifies (`legacyReplyOutcome`), so not known. With no accepted attempt, the latest
 * attempt the session took reads not sent where a Stop withdrew it, else not known.
 */
export function answersOutcome(
  state: OrderModelState,
  kind: AttemptKind
): SessionAnswerCommand | null {
  if (kind !== "command") return null;
  const accepted = attemptsOf(state).find((attempt) => attempt.accepted);
  if (accepted === undefined)
    return (state.retry ?? state).stored === "withdrawn" ? "not_sent" : "not_known";
  switch (accepted.stored) {
    case "ran":
      return "ran";
    case "refused":
      return "refused";
    case "not-sent":
    case "withdrawn":
      return "not_sent";
    default:
      return "not_known";
  }
}
export function modelExpectation(state: OrderModelState, kind: AttemptKind): AttemptExpectation {
  return {
    ...attemptOutcome(state),
    written: state.written || state.retry?.written === true ? 1 : 0,
    cards: attemptsOf(state).filter((attempt) => attempt.card).length,
    replyPosts: state.replyPosts,
    commandRuns: state.commandRuns,
    retry: state.retry === null ? null : attemptOutcome(state.retry),
    answers: answersOutcome(state, kind),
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
  answered: ["retried-after-withdrawal/agent-reply/order"],
  "cannot-tell": ["written/restart/order"],
};
/** One settled attempt of a retried order: what Dispatch stored, whether it accepted it, and
 *  `cannot-tell` where its write cannot be told (`cannotTell`) and another answer settled it. */
type SettledAttempt = readonly [StoredOutcome, boolean, "cannot-tell"?];
/** A retried order's settled outcomes: attempt 1, attempt 2, and each pair of the number of
 *  attempts shown as a card and of reply posts the orders settle with beside them. */
type RetryOutcomes = readonly [
  SettledAttempt,
  SettledAttempt,
  readonly (readonly [number, number])[],
];
/** Each variant's settled outcomes of the orders that hold a retry (`ORDER_OUTCOMES`). */
const RETRY_OUTCOMES: Readonly<Record<AttemptVariantKey, readonly RetryOutcomes[]>> = {
  "claude/plain/bridge": [
    [
      ["none", false],
      ["none", true],
      [
        [0, 0],
        [1, 0],
      ],
    ],
    [
      ["none", false],
      ["stop-error", false],
      [
        [0, 1],
        [1, 1],
      ],
    ],
    [
      ["none", false],
      ["stop-error", true],
      [
        [0, 1],
        [1, 1],
      ],
    ],
    [["none", false], ["withdrawn", true], [[1, 0]]],
    [
      ["none", true],
      ["none", false],
      [
        [0, 0],
        [1, 0],
      ],
    ],
    [["none", true], ["stop-error", false], [[0, 1]]],
    [["none", true], ["withdrawn", false], [[0, 0]]],
    [
      ["stop-error", true],
      ["none", false],
      [
        [0, 1],
        [1, 1],
      ],
    ],
    [["stop-error", true], ["stop-error", false], [[0, 2]]],
    [["withdrawn", false], ["answered", true], [[0, 1]]],
    [["withdrawn", false], ["none", true], [[0, 0]]],
    [["withdrawn", false], ["stop-error", true], [[0, 1]]],
    [["withdrawn", false], ["withdrawn", false], [[0, 0]]],
    [["withdrawn", false], ["withdrawn", true], [[0, 0]]],
    [["withdrawn", true], ["answered", false], [[1, 1]]],
    [["withdrawn", true], ["none", false], [[1, 0]]],
    [["withdrawn", true], ["withdrawn", false], [[0, 0]]],
  ],
  "claude/plain/mod-prompt": [
    [["cannot-tell", true], ["none", false], [[1, 1]]],
    [["cannot-tell", true], ["stop-error", false], [[0, 2]]],
    [["cannot-tell", true], ["withdrawn", false], [[0, 1]]],
    [
      ["none", false],
      ["cannot-tell", true],
      [
        [0, 1],
        [1, 1],
      ],
    ],
    [
      ["none", false],
      ["none", true],
      [
        [0, 0],
        [1, 0],
      ],
    ],
    [
      ["none", false],
      ["stop-error", false],
      [
        [0, 1],
        [1, 1],
      ],
    ],
    [
      ["none", false],
      ["stop-error", true],
      [
        [0, 1],
        [1, 1],
      ],
    ],
    [["none", false], ["withdrawn", true], [[1, 0]]],
    [
      ["none", true],
      ["none", false],
      [
        [0, 0],
        [1, 0],
      ],
    ],
    [["none", true], ["stop-error", false], [[0, 1]]],
    [["none", true], ["withdrawn", false], [[0, 0]]],
    [
      ["stop-error", true],
      ["none", false],
      [
        [0, 1],
        [1, 1],
      ],
    ],
    [["stop-error", true], ["stop-error", false], [[0, 2]]],
    [["stop-error", true], ["withdrawn", false], [[0, 1]]],
    [["withdrawn", false], ["answered", true], [[0, 1]]],
    [
      ["withdrawn", false],
      ["answered", true, "cannot-tell"],
      // Two posts: attempt 2's one cannot-tell reply, from its frame or a pass, and then the
      // agent's reply, which `nextOrderSteps` allows once attempt 1 is withdrawn and which
      // Dispatch stores over that reply (`agentReply`).
      [
        [0, 1],
        [0, 2],
      ],
    ],
    [["withdrawn", false], ["cannot-tell", true], [[0, 1]]],
    [["withdrawn", false], ["none", true], [[0, 0]]],
    [["withdrawn", false], ["stop-error", true], [[0, 1]]],
    [["withdrawn", false], ["withdrawn", false], [[0, 0]]],
    [["withdrawn", false], ["withdrawn", true], [[0, 0]]],
    [["withdrawn", true], ["answered", false], [[1, 1]]],
    [["withdrawn", true], ["none", false], [[1, 0]]],
    [["withdrawn", true], ["withdrawn", false], [[0, 0]]],
  ],
  "claude/command/bridge": [
    [
      ["none", false],
      ["not-sent", true],
      [
        [0, 1],
        [1, 1],
      ],
    ],
    [
      ["none", false],
      ["ran", true],
      [
        [0, 1],
        [1, 1],
      ],
    ],
    [
      ["none", false],
      ["stop-error", false],
      [
        [0, 1],
        [1, 1],
      ],
    ],
    [
      ["none", false],
      ["stop-error", true],
      [
        [0, 1],
        [1, 1],
      ],
    ],
    [
      ["none", false],
      ["unknown", true],
      [
        [0, 1],
        [1, 1],
      ],
    ],
    [["none", false], ["withdrawn", true], [[1, 0]]],
    [["not-sent", true], ["none", false], [[1, 1]]],
    [
      ["ran", true],
      ["none", false],
      [
        [1, 1],
        [1, 2],
      ],
    ],
    [
      ["stop-error", true],
      ["none", false],
      [
        [0, 1],
        [1, 1],
      ],
    ],
    [["stop-error", true], ["stop-error", false], [[0, 2]]],
    [
      ["unknown", true],
      ["none", false],
      [
        [1, 1],
        [1, 2],
      ],
    ],
    [["withdrawn", false], ["not-sent", true], [[0, 1]]],
    [["withdrawn", false], ["ran", true], [[0, 1]]],
    [["withdrawn", false], ["unknown", true], [[0, 1]]],
    [["withdrawn", false], ["withdrawn", false], [[0, 0]]],
    [["withdrawn", false], ["withdrawn", true], [[0, 0]]],
    [["withdrawn", true], ["none", false], [[1, 0]]],
    [["withdrawn", true], ["withdrawn", false], [[0, 0]]],
  ],
  "claude/command/mod-prompt": [
    [
      ["none", false],
      ["not-sent", true],
      [
        [0, 1],
        [1, 1],
      ],
    ],
    [
      ["none", false],
      ["ran", true],
      [
        [0, 1],
        [1, 1],
      ],
    ],
    [
      ["none", false],
      ["stop-error", false],
      [
        [0, 1],
        [1, 1],
      ],
    ],
    [
      ["none", false],
      ["stop-error", true],
      [
        [0, 1],
        [1, 1],
      ],
    ],
    [
      ["none", false],
      ["unknown", true],
      [
        [0, 1],
        [1, 1],
      ],
    ],
    [["none", false], ["withdrawn", true], [[1, 0]]],
    [["not-sent", true], ["none", false], [[1, 1]]],
    [
      ["ran", true],
      ["none", false],
      [
        [1, 1],
        [1, 2],
      ],
    ],
    [
      ["stop-error", true],
      ["none", false],
      [
        [0, 1],
        [1, 1],
      ],
    ],
    [["stop-error", true], ["stop-error", false], [[0, 2]]],
    [
      ["unknown", true],
      ["none", false],
      [
        [1, 1],
        [1, 2],
      ],
    ],
    [["withdrawn", false], ["not-sent", true], [[0, 1]]],
    [["withdrawn", false], ["ran", true], [[0, 1]]],
    [["withdrawn", false], ["unknown", true], [[0, 1]]],
    [["withdrawn", false], ["withdrawn", false], [[0, 0]]],
    [["withdrawn", false], ["withdrawn", true], [[0, 0]]],
    [["withdrawn", true], ["none", false], [[1, 0]]],
    [["withdrawn", true], ["withdrawn", false], [[0, 0]]],
  ],
  "codex/plain/not-applicable": [
    [["none", false], ["none", true], [[1, 0]]],
    [["none", true], ["none", false], [[1, 0]]],
  ],
  "codex/command/not-applicable": [
    [["none", false], ["refused", true], [[1, 1]]],
    [
      ["refused", true],
      ["none", false],
      [
        [1, 1],
        [1, 2],
      ],
    ],
  ],
  "pi/plain/not-applicable": [
    [
      ["none", false],
      ["none", true],
      [
        [0, 0],
        [1, 0],
      ],
    ],
    [
      ["none", false],
      ["stop-error", true],
      [
        [0, 1],
        [1, 1],
      ],
    ],
    [["none", false], ["withdrawn", true], [[1, 0]]],
    [["none", true], ["none", false], [[1, 0]]],
    [["stop-error", true], ["none", false], [[1, 1]]],
    [["withdrawn", false], ["answered", true], [[0, 1]]],
    [["withdrawn", false], ["none", true], [[0, 0]]],
    [["withdrawn", false], ["withdrawn", true], [[0, 0]]],
    [["withdrawn", true], ["answered", false], [[1, 1]]],
    [["withdrawn", true], ["none", false], [[1, 0]]],
  ],
  "pi/command/not-applicable": [
    [
      ["none", false],
      ["not-sent", true],
      [
        [0, 1],
        [1, 1],
      ],
    ],
    [
      ["none", false],
      ["ran", true],
      [
        [0, 1],
        [1, 1],
      ],
    ],
    [
      ["none", false],
      ["stop-error", true],
      [
        [0, 1],
        [1, 1],
      ],
    ],
    [
      ["none", false],
      ["unknown", true],
      [
        [0, 1],
        [1, 1],
      ],
    ],
    [["none", false], ["withdrawn", true], [[1, 0]]],
    [["not-sent", true], ["none", false], [[1, 1]]],
    [
      ["ran", true],
      ["none", false],
      [
        [1, 1],
        [1, 2],
      ],
    ],
    [["stop-error", true], ["none", false], [[1, 1]]],
    [["unknown", true], ["none", false], [[1, 1]]],
    [["withdrawn", false], ["not-sent", true], [[0, 1]]],
    [["withdrawn", false], ["ran", true], [[0, 1]]],
    [["withdrawn", false], ["unknown", true], [[0, 1]]],
    [["withdrawn", false], ["withdrawn", true], [[0, 0]]],
    [["withdrawn", true], ["none", false], [[1, 0]]],
  ],
};
/** A settled sample of `stored`, `accepted` for a variant's attempt, for an outcome row's
 *  expectation: an accepted plain attempt with no withdrawal or error is written, and so is one
 *  whose write cannot be told, whose write receipt never posts. */
function settledSample(
  attempt: AttemptModel,
  kind: AttemptKind,
  [stored, accepted, untold]: SettledAttempt
): void {
  attempt.accepted = accepted;
  attempt.stored = stored;
  attempt.cannotTell = stored === "cannot-tell" || untold === "cannot-tell";
  attempt.written =
    kind === "plain" &&
    accepted &&
    (stored === "none" || stored === "answered" || stored === "cannot-tell");
  attempt.receipt = attempt.written && !attempt.cannotTell;
}
/** What an outcome row reads of a settled attempt. The model keeps no reply reason, so it cannot
 *  tell a cannot-tell reply, which Dispatch holds open with reason `transcript_unread`, from a
 *  Stop's error, which fails the attempt: a cannot-tell of which no row was ever written is read in
 *  the stop-error rows, whose cells for Claude Code's mod-prompt variant hold the cannot-tell cells
 *  too, and a cannot-tell with a write keeps its own row. */
function settledOutcome(attempt: Pick<AttemptModel, "stored" | "written" | "cannotTell">): {
  readonly stored: StoredOutcome;
  readonly cannotTell: boolean;
} {
  return attempt.stored === "cannot-tell" && !attempt.written
    ? { stored: "stop-error", cannotTell: false }
    : { stored: attempt.stored, cannotTell: attempt.cannotTell };
}
/** One stored outcome and exact post count per row; no first-match/default escape hatch. */
export const ORDER_OUTCOMES: readonly OrderOutcome[] = ATTEMPT_HOSTS.flatMap((host) =>
  ATTEMPT_KINDS.flatMap((kind) =>
    [...handoffModesFor(host), ...NAMED_HANDOFF_MODES[host]].flatMap((mode) => [
      ...(
        [
          "none",
          "withdrawn",
          "stop-error",
          "ran",
          "not-sent",
          "unknown",
          "refused",
          "cannot-tell",
        ] as const
      )
        .filter((stored) =>
          host === "codex"
            ? stored === (kind === "plain" ? "none" : "refused")
            : kind === "plain"
              ? ["none", "withdrawn", "stop-error"].includes(stored) ||
                (stored === "cannot-tell" &&
                  host === "claude" &&
                  (mode === "mod-prompt" || mode === "released"))
              : !["none", "refused", "cannot-tell"].includes(stored)
        )
        .flatMap((stored) =>
          Array.from(
            { length: stored === "none" || stored === "withdrawn" ? 1 : 2 },
            (_, index) => {
              const replyPosts = stored === "none" || stored === "withdrawn" ? 0 : index + 1;
              const sample = initialOrderState();
              settledSample(sample, kind, [stored, true]);
              sample.replyPosts = replyPosts;
              sample.commandRuns = stored === "ran" || stored === "unknown" ? 1 : 0;
              return {
                key: `${host}/${kind}/${mode}/${stored}/${replyPosts}`,
                cells:
                  stored === "stop-error" &&
                  host === "claude" &&
                  (mode === "mod-prompt" || mode === "released")
                    ? [...outcomeCells[stored], ...outcomeCells["cannot-tell"]]
                    : outcomeCells[stored],
                hosts: [host],
                kinds: [kind],
                modes: [mode],
                when: (final: OrderModelState) =>
                  final.retry === null &&
                  settledOutcome(final).stored === stored &&
                  final.replyPosts === replyPosts,
                expect: modelExpectation(sample, kind),
              };
            }
          )
        ),
      ...(handoffModesFor(host).includes(mode)
        ? RETRY_OUTCOMES[attemptVariantKey(host, kind, mode)]
        : []
      ).flatMap(([first, second, counts]) =>
        counts.map(([cards, replyPosts]) => {
          const sample = initialOrderState();
          settledSample(sample, kind, first);
          sample.retry = {
            ...initialAttempt(),
            asked: true,
            behind: 0,
            walkPending: false,
            arrivals: [],
          };
          settledSample(sample.retry, kind, second);
          // Only the count is the outcome's, so the sample shows its cards in attempt order.
          sample.card = cards > 0;
          sample.retry.card = cards > 1;
          sample.replyPosts = replyPosts;
          sample.commandRuns = [first[0], second[0]].some(
            (stored) => stored === "ran" || stored === "unknown"
          )
            ? 1
            : 0;
          const untold = [sample.cannotTell, sample.retry.cannotTell] as const;
          return {
            key: `${host}/${kind}/${mode}/retry/${first.join("-")}/${second.join("-")}/${cards}/${replyPosts}`,
            cells: [...outcomeCells[first[0]], ...outcomeCells[second[0]]],
            hosts: [host],
            kinds: [kind],
            modes: [mode],
            when: (final: OrderModelState) => {
              if (final.retry === null) return false;
              const settled = [settledOutcome(final), settledOutcome(final.retry)] as const;
              return (
                settled[0].stored === first[0] &&
                final.accepted === first[1] &&
                settled[0].cannotTell === untold[0] &&
                settled[1].stored === second[0] &&
                final.retry.accepted === second[1] &&
                settled[1].cannotTell === untold[1] &&
                [final.card, final.retry.card].filter(Boolean).length === cards &&
                final.replyPosts === replyPosts
              );
            },
            expect: modelExpectation(sample, kind),
          };
        })
      ),
    ])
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
