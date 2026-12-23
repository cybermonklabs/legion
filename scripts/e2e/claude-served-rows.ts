#!/usr/bin/env bun
// The driver of scripts/e2e/claude-served-rows.sh, which builds and starts the stack and runs
// this with its stack.json. It serves the Messages stand-in and the store proxy, opens Chromium,
// and runs each selected row under each pin, each row on sessions of its own. It writes the run's
// record (proof.jsonl), each row's evidence under rows/<row>-<pin>/, and report.json and
// report.md, each row's verdict with the values it was judged on.
//
//   bun scripts/e2e/claude-served-rows.ts --list-rows
//   bun scripts/e2e/claude-served-rows.ts --check-rows [--rows <row>[,<row>…]]
//   bun scripts/e2e/claude-served-rows.ts --control-rows <control>
//   bun scripts/e2e/claude-served-rows.ts --main-stack-rows
//   bun scripts/e2e/claude-served-rows.ts --stack <stack.json> --pins <pin>[,<pin>] [--rows <row>[,<row>…]]
//       [--no-dispatch-proxy]
import { writeFileSync } from "node:fs";
import { createRequire } from "node:module";
import { join } from "node:path";
import type { BrowserType } from "../../packages/dispatch/node_modules/@playwright/test";
import {
  answerIdless,
  answerRepaired,
  answerResumeOverlap,
  answerResumeOverlapOpen,
  answerResumePlain,
} from "./lib/served-rows-answer";
import {
  bound8MiBCapture,
  bound8MiBOutput,
  bound8MiBPlain,
  clock,
  holds,
  holdsCaptureOff,
  holdsLocal,
  holdsLocalStore,
  holdsStall,
  idleControls,
  idleUndecided,
  sendToHandoff,
  sendToHandoffRecords,
  transcriptSurvives,
  viewBeforeRow,
} from "./lib/served-rows-durability";
import {
  heldChain,
  heldEvent,
  heldExitCount,
  heldOpenHang,
  heldOutputCount,
  heldRecordUnsaved,
  heldStartedNoBound,
  heldTakenNoLine,
  heldUndecidedBehind,
} from "./lib/served-rows-held";
import {
  codedGone,
  codedLaterOutcome,
  heldResend,
  heldWriter,
  mergedRow,
  watch65,
} from "./lib/served-rows-held-reply";
import {
  heldCutFinal,
  heldDrainKeeps,
  legacyUnknown,
  stopFault,
  stopFrozenRestart,
  stopOwed,
  stopPending,
  stopStartedCrash,
  stopTakenRepair,
  stopTakenTool,
  unreadAbsent,
  unreadWritten,
} from "./lib/served-rows-held-restart";
import {
  heldStale,
  heldStaleRestart,
  heldStopUndecided,
  heldUnlisted,
  stopAgentBehind,
  stopAgentQueued,
  stopBeforeRead,
  stopBeforeReadStart,
  stopCheck,
  stopKillResponse,
  stopKillWithdrawal,
  stopQueuedCancel,
  stopStallAhead,
  stopStartedFrame,
  twoSendsStop,
  twoSendsStopRecords,
} from "./lib/served-rows-held-stop";
import { loadNeverWritten, loadStream } from "./lib/served-rows-load";
import {
  goneNeverHanded,
  goneReplied,
  goneTakenUnsaved,
  goneUndecided,
  handoffMainDispatch,
  inboxNeverOpens,
  takenIncomplete,
  undecidedLive,
} from "./lib/served-rows-notlost";
import { givenUpView, stopWaitView } from "./lib/served-rows-notlost-view";
import { Provider } from "./lib/served-rows-provider";
import {
  unrecordedLocalStop,
  unrecordedOutageKnown,
  unrecordedRefused,
  unrecordedStopped,
} from "./lib/served-rows-refusals";
import { RowContext } from "./lib/served-rows-run";
import { rewriteSyncDisplay, transcriptSyncDisplay } from "./lib/served-rows-seams";
import {
  missingScreenshots,
  PERSON,
  pgUrl,
  RowFailure,
  RunRecord,
  readStack,
  rowDirectory,
  type ShownState,
  seedTokens,
} from "./lib/served-rows-stack";
import {
  stopBoundDurable,
  stopBoundDurableIntent,
  stopFrozen,
  stopPastUndecided,
  stopRestart,
  stopRestartBeforeAnswer,
  stopRewrite,
  stopStall,
  stopWritable,
} from "./lib/served-rows-stop";
import { StoreProxy } from "./lib/served-rows-store";
import { Dispatch } from "./lib/served-rows-view";

interface Row {
  name: string;
  check: string;
  // The row of the check's procedure that the row runs.
  procedure: string;
  // Whether the timing of Claude Code's hooks matters to the row's claim. The stack runs no
  // daemon, so claude-envoy offers no legion_phase_hook tool and the role plugin's
  // UserPromptSubmit and Stop hooks fail at once (non-blocking), where a pod's hooks take as long
  // as the daemon's answer.
  hooks: string;
  // The states a person sees that the row keeps a screenshot of, beside its facts, for a person to
  // see before the change that draws them ships.
  shows?: readonly ShownState[];
  run: (ctx: RowContext) => Promise<void>;
}

const ROWS: Row[] = [
  {
    name: "send-to-handoff",
    check: "c-output-durability",
    procedure: "Send to handoff",
    hooks:
      "the witness only: Claude Code's echo comes after its UserPromptSubmit hooks, so a slower hook raises the echo's bound, never the bridge's write; a pass stands",
    run: sendToHandoff,
  },
  {
    name: "idle-controls",
    check: "c-output-durability",
    procedure: "Idle controls",
    hooks: "no: every claim is judged after the turn's end, which the bridge's turns watch reports",
    run: idleControls,
  },
  {
    name: "idle-undecided",
    check: "c-output-durability",
    procedure: "Idle controls: Sends held behind an undecided input, from its 30 s bound",
    hooks: "no: Claude Code is frozen through every claim",
    run: idleUndecided,
  },
  {
    name: "clock",
    check: "c-output-durability",
    procedure: "Clock",
    hooks:
      "no: the clock runs from the provider's handoff to the draw, after the hooks of the prompt",
    run: clock,
  },
  {
    name: "holds",
    check: "c-output-durability",
    procedure: "Holds",
    hooks: "no: the hold is the capture's, on the answer's way from the provider to Claude Code",
    run: holds,
  },
  {
    name: "held-undecided-behind",
    check: "c-held-status-view",
    procedure: "L0 to L4, L-reason, L-count",
    hooks: "no: Claude Code is frozen through every held claim",
    shows: ["undecided-held-line"],
    run: heldUndecidedBehind,
  },
  {
    name: "held-chain",
    check: "c-held-status-view",
    procedure:
      "L0 to L4's chain: three frozen lines ahead; the fourth Send's held line within 30 s, kept until it goes",
    hooks: "no: Claude Code is frozen through every held claim",
    run: heldChain,
  },
  {
    name: "held-taken-no-line",
    check: "c-held-status-view",
    procedure:
      "L0 to L4's companion: a Send behind an earlier line taken within 20 s shows no held line",
    hooks: "no: F's answer is stalled at the stand-in while G waits",
    run: heldTakenNoLine,
  },
  {
    name: "unrecorded-refused",
    check: "c-unrecorded-refusals",
    procedure: "refused frame_unrecorded, held, no notice, once after the store returns",
    hooks: "no: the refusals are the bridge's, before any handoff",
    run: unrecordedRefused,
  },
  {
    name: "unrecorded-stopped",
    check: "c-unrecorded-refusals",
    procedure: "a Stop withdraws the Send refused unrecorded",
    hooks:
      "no: the Send is refused before any handoff, and the Stop is pressed while the answer is held",
    run: unrecordedStopped,
  },
  {
    name: "gone-undecided",
    check: "c-not-lost-local",
    procedure: "(13) the no-resume kill before take evidence",
    hooks: "no: Claude Code is frozen from before the handoff to the kill",
    run: goneUndecided,
  },
  {
    name: "gone-never-handed",
    check: "c-not-lost-local",
    procedure: "(13) the no-resume G row",
    hooks: "no: G waits in the bridge behind F's stalled answer until the kill",
    shows: ["session-gone"],
    run: goneNeverHanded,
  },
  {
    name: "handoff-main-dispatch",
    check: "c-not-lost-local",
    procedure:
      "the rollout's other order: this checkout's plugin and bridge behind main's Dispatch, which serves no handoff route; the Sends go once, in order, none held for its handoff, the fallback logged once",
    hooks: "no: the claims are of each Send's handoff and its one turn, which no hook holds",
    run: handoffMainDispatch,
  },
  {
    name: "undecided-live",
    check: "c-not-lost-local",
    procedure:
      "(12) L2 and Layout: undecided at its bound, its cannot-be-told reply under the held line with no Failed: headline, through a reload and past the deadline",
    hooks: "no: Claude Code is frozen through every claim",
    shows: ["cannot-tell"],
    run: undecidedLive,
  },
  {
    name: "stop-wait-view",
    check: "c-not-lost-local",
    procedure:
      "row Stop-wait, the browser part: a Stop with no result by its bound gives F back; F is never shown withdrawn, goes again only once claude-envoy acknowledged its new row (also held past the bound while claude-envoy's saves fail, until it is restarted), runs once in its order, and is drawn once, linked to its card from the first draw, also after a restart",
    hooks:
      "no: Claude Code is frozen from the press to past the Stop's bound, and F's claims follow its give-back",
    run: stopWaitView,
  },
  {
    name: "given-up-view",
    check: "c-not-lost-local",
    procedure:
      "the given-up group, the live-view part: a Send a hook blocks, or Claude Code refuses at its prompt check, at every offer, a mixed history, a failed first post owed and posted again while the session lives and at the next start, a card given up, and a card held back legacy_unknown",
    hooks:
      "yes, by design: the row's own UserPromptSubmit hook blocks or holds each offer, beside the role plugin's, which fails at once",
    run: givenUpView,
  },
  {
    name: "answer-idless",
    check: "c-recovery-answer-live",
    procedure: "L1",
    hooks:
      "no: the claims are of what the page and Dispatch's history show once the answer is written",
    run: answerIdless,
  },
  {
    name: "answer-resume-plain",
    check: "c-recovery-answer-live",
    procedure: "L1's comparison: the resume with no fixture",
    hooks: "no: as L1",
    run: answerResumePlain,
  },
  {
    name: "answer-resume-overlap",
    check: "c-recovery-answer-live",
    procedure:
      "L1's comparison: the resume of a bridge killed alone, the old Claude Code still ending",
    hooks: "no: as L1",
    run: answerResumeOverlap,
  },
  {
    name: "answer-resume-overlap-open",
    check: "c-recovery-answer-live",
    procedure: "L1's comparison: as the overlap row, with the page kept open across the restart",
    hooks: "no: as L1",
    run: answerResumeOverlapOpen,
  },
  {
    name: "transcript-sync-display",
    check: "c-output-durability",
    procedure: "Transcript-sync: what the Send shows when every sync of the transcript fails",
    hooks: "no: what F shows follows the bridge's syncs and its take evidence",
    run: transcriptSyncDisplay,
  },
  {
    name: "unrecorded-local-stop",
    check: "c-unrecorded-refusals",
    procedure:
      "rows 5 and 6: the record in the local file alone, a Stop, a restart with the store down",
    hooks:
      "no: the Send is refused before any handoff, and the Stop is pressed while the answer is held",
    run: unrecordedLocalStop,
  },
  {
    name: "unrecorded-outage-known",
    check: "c-unrecorded-refusals",
    procedure:
      "rows 5 and 6 with the outage known before the Send: no record in the local file, a Stop naming it at once, a restart with the store down",
    hooks:
      "no: the Send is refused before any handoff, and the Stop is pressed while the answer is held",
    run: unrecordedOutageKnown,
  },
  {
    name: "load-stream",
    check: "c-output-durability",
    procedure:
      "Load (b): Sends past F's 30 s bound while every read fails, then 200 Sends taken by their echo while only the read that decides F fails",
    hooks: "no: the sizes are the journal's, sampled at its rewrites and every 10 s",
    run: loadStream,
  },
  {
    name: "load-never-written",
    check: "c-output-durability",
    procedure:
      "Load (b), never-written variant: a take whose row is never written, across rewrites and a restart",
    hooks: "no: the records are the journal's, read at each rewrite",
    run: loadNeverWritten,
  },
  {
    name: "holds-stall",
    check: "c-output-durability",
    procedure: "Holds: the store blocked",
    hooks: "no: the hold is the capture's, on the answer's way from the provider to Claude Code",
    run: holdsStall,
  },
  {
    name: "holds-local",
    check: "c-output-durability",
    procedure: "Holds: a local sync failure (seam bridge, journal seam)",
    hooks: "no: as holds",
    run: holdsLocal,
  },
  {
    name: "holds-local-store",
    check: "c-output-durability",
    procedure: "Holds: both local and store (seam bridge, journal seam, beside the store stopped)",
    hooks: "no: as holds",
    run: holdsLocalStore,
  },
  {
    name: "holds-capture-off",
    check: "c-output-durability",
    procedure: "Holds: the capture off, the store stopped",
    hooks: "no: the claims are of the session line, which follows the bridge's records",
    run: holdsCaptureOff,
  },
  {
    name: "bound-8mib-output",
    check: "c-output-durability",
    procedure:
      "8 MiB: a turn writes more than 8 MiB of lines while the store is stopped, and its answer is drawn live, after a reload and in history",
    hooks: "no: the bound is the bridge's reader's, during the turn",
    run: bound8MiBOutput,
  },
  {
    name: "bound-8mib-capture",
    check: "c-output-durability",
    procedure: "8 MiB: a model response over 8 MiB held at the capture",
    hooks: "no: the hold is the capture's",
    run: bound8MiBCapture,
  },
  {
    name: "bound-8mib-plain",
    check: "c-output-durability",
    procedure:
      "8 MiB plain: an answer over 8 MiB with no fault, drawn live, after a reload and in history",
    hooks: "no: no fault",
    run: bound8MiBPlain,
  },
  {
    name: "stop-writable",
    check: "c-output-durability",
    procedure: "Stop: a Send queued in Claude Code, the journal writable",
    hooks:
      "yes, by design: a project Stop hook of 8 s keeps Claude Code from reading input, as a pod's Stop hooks waiting on the daemon do",
    run: stopWritable,
  },
  {
    name: "stop-stall",
    check: "c-output-durability",
    procedure: "Stop: the stall variant, the store blocked at the press",
    hooks: "yes, by design: as stop-writable",
    run: stopStall,
  },
  {
    name: "stop-rewrite",
    check: "c-output-durability",
    procedure:
      "Stop: the rewrite variant, a journal rewrite in progress at the press (seam bridge, rewrite seam)",
    hooks: "yes, by design: as stop-writable",
    run: stopRewrite,
  },
  {
    name: "stop-restart",
    check: "c-output-durability",
    procedure:
      "Stop: the restart variant, the bridge killed once it has answered the Stop, after its cancel",
    hooks: "yes, by design: as stop-writable",
    run: stopRestart,
  },
  {
    name: "stop-restart-before-answer",
    check: "c-output-durability",
    procedure:
      "Stop: the restart variant's other timing, the bridge killed between the Stop's cancel and its answer (seam bridge, answer seam)",
    hooks: "yes, by design: as stop-writable",
    run: stopRestartBeforeAnswer,
  },
  {
    name: "stop-frozen",
    check: "c-held-status-view",
    procedure: "S6: a Stop of a Claude Code frozen past the Stop's bound",
    hooks: "no: Claude Code is frozen from before the handoff to past the Stop's bound",
    shows: ["stop-could-not-stop"],
    run: stopFrozen,
  },
  {
    name: "stop-past-undecided",
    check: "c-held-status-view",
    procedure:
      "S1 to S4 past F's bound: a Stop at about F+32 s, F undecided and G handed over past it, both unstarted, with a cancel for each, Claude Code continued 0.5 s after the press",
    hooks: "no: Claude Code is frozen from before F's handoff to 0.5 s after the press",
    run: stopPastUndecided,
  },
  {
    name: "stop-bound-durable",
    check: "c-legacy-stop-withdrawal",
    procedure:
      "Bound-durable-view on S6's set-up: F undecided, G and H queued behind it, a Stop with no result by its bound; a kill once its released record is durable, and a whole-session crash before its outcome, which no view shows as a Stop that took: on the current plugin it shows the session's no-answer words, as the clause's plugin timer is 7.3.0's path, and F is withdrawn late, never run (the give-back of lines saved behind an undecided input is the bridge's unit rows')",
    hooks:
      "no: Claude Code is frozen from before F's handoff to past the Stop's bound, and on to the kill or the crash",
    run: stopBoundDurable,
  },
  {
    name: "stop-bound-durable-intent",
    check: "c-legacy-stop-withdrawal",
    procedure:
      "Bound-durable-view's intent path: G queued in Claude Code, its intent given back at the Stop's bound across a kill, and after a whole-session crash before the Stop's outcome, which the view shows with the session's no-answer words (the clause's plugin timer is 7.3.0's path), withdrawn late and never run",
    hooks:
      "yes, by design: a project Stop hook of 8 s keeps G in Claude Code's own queue, as in stop-writable; Claude Code is then frozen from the press to the kill or the crash",
    run: stopBoundDurableIntent,
  },
  {
    name: "transcript-survives",
    check: "c-output-durability",
    procedure:
      "Transcript: a loss while the store is down, and a bridge restart whose journal has a store",
    hooks: "no: the claims are of the transcript and the restart's decision",
    run: transcriptSurvives,
  },
  {
    name: "rewrite-sync-display",
    check: "c-output-durability",
    procedure:
      "Rewrite-sync: what the Send shows when every transcript sync fails across rewrites (seam bridge)",
    hooks: "no: as transcript-sync-display",
    run: rewriteSyncDisplay,
  },
  {
    name: "view-before-row",
    check: "c-output-durability",
    procedure: "View-before-row: the step drawn, its row lost, a kill, the next start's repair",
    hooks: "no: the claims are of the transcript, the repair and the page after the restart",
    run: viewBeforeRow,
  },
  {
    name: "held-started-no-bound",
    check: "c-held-status-view",
    procedure: "Z1: a started frame whose answer is held 40 s",
    hooks: "no: the frame is started and its answer held",
    run: heldStartedNoBound,
  },
  {
    name: "held-record-unsaved",
    check: "c-held-status-view",
    procedure: "A, with M3's clear after the durable take",
    hooks: "no: the Send is refused before any handoff",
    run: heldRecordUnsaved,
  },
  {
    name: "held-exit-count",
    check: "c-held-status-view",
    procedure: "M3: the bridge's exit sets the count to 0 and keeps the attempt's hold",
    hooks: "no: as held-record-unsaved",
    run: heldExitCount,
  },
  {
    name: "held-output-count",
    check: "c-held-status-view",
    procedure: "T, U and B: output held, beside a held message, and the drain",
    hooks: "no: the hold is the capture's and the bridge's records'",
    run: heldOutputCount,
  },
  {
    name: "held-event",
    check: "c-held-status-view",
    procedure: "Event: the session line by Dispatch's event with the agents poll paused",
    hooks: "no: as held-record-unsaved",
    run: heldEvent,
  },
  {
    name: "gone-replied",
    check: "c-not-lost-local",
    procedure: "(13) and Reply-gone: an undecided Send with its coded reply past the gone deadline",
    hooks: "no: Claude Code is frozen from before the handoff to the kill",
    run: goneReplied,
  },
  {
    name: "gone-taken-unsaved",
    check: "c-not-lost-local",
    procedure: "(13) the second no-resume kill: durable take evidence and no native row",
    hooks: "no: the claims follow the take's record and Dispatch's taken state",
    run: goneTakenUnsaved,
  },
  {
    name: "held-open-hang",
    check: "c-not-lost-local",
    procedure:
      "Held-open-hang: the store down at the bridge's start, then the rewrite seam held and the store back before the open is tried again, so the retried open hangs in its sync of the journal's temp file past its 20 s bound; S shows its record-unsaved held line within 30 s, with no Retry, no Delivered and the session count, and is never written while the open hangs; the seam released, S written once and M3's clear. The rewrite seam, since the open opens that temp file O_EXCL, which the seam bridge files under that seam, and a hung store fails at its 10 s call bound, before the open's 20 s bound",
    hooks: "no: as held-record-unsaved",
    run: heldOpenHang,
  },
  {
    name: "answer-repaired",
    check: "c-recovery-answer-live",
    procedure:
      "R through the served consumers: Q, A, LOST, REPAIRED and LATER on the live page, a reload, earlier history and Dispatch's transcript read",
    hooks: "no: the claims are of the transcript and the page once each turn has ended",
    run: answerRepaired,
  },
  {
    name: "held-stop-undecided",
    check: "c-held-status-view",
    procedure:
      "S1 to S4: a Stop while F is undecided and G and H wait behind it, Claude Code continued 0.5 s after the press (the press before F's 30 s bound, where G and H are plain queued lines)",
    hooks:
      "no: Claude Code is frozen from before F's handoff to 0.5 s after the press, and the claims are of the bridge's Stop and what the view shows of it",
    run: heldStopUndecided,
  },
  {
    name: "held-unlisted",
    check: "c-held-status-view",
    procedure:
      "Unlisted, and L-reason's card: F undecided, G handed over past it and H held behind G; the session stopped cleanly, suspended, and only unlisted, past the gone deadline and a quick resume",
    hooks: "no: Claude Code is frozen through every held claim, and the resume's is the bridge's",
    shows: ["send-once-after-resume"],
    run: heldUnlisted,
  },
  {
    name: "held-stale",
    check: "c-held-status-view",
    procedure: "Stale: G re-reported awaiting_take within 30 s of F's take, before G's decision",
    hooks: "no: F's answer is held at the stand-in while G's claims are read",
    run: heldStale,
  },
  {
    name: "held-stale-restart",
    check: "c-held-status-view",
    procedure:
      "Stale-restart: a restored held frame, behind an input the restart left owed, reported awaiting_take until its take",
    hooks: "no: the claims are of the restart's reports, with H's answer held at the stand-in",
    run: heldStaleRestart,
  },
  {
    name: "stop-queued-cancel",
    check: "c-held-status-view",
    procedure:
      "S5a: F queued behind Claude Code's own background-task turn and G in the bridge's queue, cancelled before the interrupt; repeated behind a person's turn",
    hooks:
      "its repeat, by design: a project Stop hook of 8 s keeps F in Claude Code's queue behind a person's turn; the first part's turn is Claude Code's own",
    run: stopQueuedCancel,
  },
  {
    name: "stop-stall-ahead",
    check: "c-held-status-view",
    procedure:
      "S5a-stall: no G, the store stalled 2 s at the press, Claude Code's own turn ahead of F: real, stall first and capture off (the stand-in arrangement is the bridge's unit row)",
    hooks: "no: F waits behind Claude Code's own background-task turn",
    run: stopStallAhead,
  },
  {
    name: "stop-started-frame",
    check: "c-held-status-view",
    procedure: "S5b: a frame already started when the Stop comes gets no cancel",
    hooks: "no: F's answer is held at the stand-in, so its turn runs through the press",
    run: stopStartedFrame,
  },
  {
    name: "stop-agent-queued",
    check: "c-held-status-view",
    procedure: "S5c: a queued agent's message gets no cancel",
    hooks:
      "yes, by design: a project Stop hook of 8 s keeps the agent's message in Claude Code's queue, as in stop-writable",
    run: stopAgentQueued,
  },
  {
    name: "stop-before-read",
    check: "c-held-status-view",
    procedure:
      "S5d: the Stop lands before Claude Code reads F's line, its cancel answers false, and Claude Code drops F at dequeue",
    hooks: "no: Claude Code is frozen from before F's handoff to 0.5 s after the press",
    run: stopBeforeRead,
  },
  {
    name: "stop-before-read-start",
    check: "c-held-status-view",
    procedure:
      "S5d-start: F started when the Stop comes, and the bridge dies before F's take is durable",
    hooks: "no: F's answer is held at the stand-in, and Claude Code is frozen across the press",
    run: stopBeforeReadStart,
  },
  {
    name: "stop-kill-withdrawal",
    check: "c-held-status-view",
    procedure:
      "S5e: kills before and after F's withdrawal record is durable, and one with the restart's read failing (the saved line G's part is the bridge's unit row)",
    hooks: "no: F waits behind Claude Code's own background-task turn, held at the stand-in",
    run: stopKillWithdrawal,
  },
  {
    name: "stop-kill-response",
    check: "c-held-status-view",
    procedure:
      "S5e-response: S5e's first kill with Claude Code's own turn's model response begun before the Stop",
    hooks: "no: F waits behind Claude Code's own background-task turn, its answer stalled",
    run: stopKillResponse,
  },
  {
    name: "stop-agent-behind",
    check: "c-held-status-view",
    procedure:
      "S5f: an agent's message behind a queued F; and the coalesced part, F queued beside Claude Code's own task notice",
    hooks:
      "no: both parts wait behind Claude Code's own background-task turn, held at the stand-in, and the coalesced part's notice is a second task's",
    run: stopAgentBehind,
  },
  {
    name: "stop-check",
    check: "c-held-status-view",
    procedure:
      "Stop-check: a prompt_check result naming the Send with a Stop pending, and repeated with none",
    hooks:
      "yes, by design: the person's UserPromptSubmit hook holds F's prompt check, beside the role plugin's, which fails at once",
    run: stopCheck,
  },
  {
    name: "coded-gone",
    check: "c-held-status-view",
    procedure:
      "Coded-gone and Inbox-thread: a Send never handed over (the bridge's first read of the transcript failed) with its coded reply, in the Inbox thread of a message an agent sent for the person, past Dispatch's gone deadline",
    hooks: "no: the Send is never handed over, and the session is killed before the deadline",
    run: codedGone,
  },
  {
    name: "coded-later-outcome",
    check: "c-held-status-view",
    procedure:
      "Coded-written's and Coded-reply's cards, Reply-gone's replacement and M3's host refusal: a written receipt, and the prompt hook's block, after the coded reply",
    hooks:
      "no: the row's own UserPromptSubmit hook blocks the second Send at its turn's start, whatever the role plugin's hooks do",
    run: codedLaterOutcome,
  },
  {
    name: "merged-row",
    check: "c-held-status-view",
    procedure:
      "Merged-row: a Send Claude Code took into a later row that names it in mergedSendUuids, written once by the restarted claude-envoy",
    hooks: "no: the claims follow the fold's row, the bridge's take and claude-envoy's restore",
    run: mergedRow,
  },
  {
    name: "held-resend",
    check: "c-held-status-view",
    procedure:
      "Resend: the hold, clear and session-count reports refused, then unanswered, then taken (the session's Dispatch proxy); a Stop during the outage",
    hooks:
      "no: the claims follow the bridge's held reports and Dispatch's answer to the Stop of the daemon's turn",
    run: heldResend,
  },
  {
    name: "watch-65",
    check: "c-held-status-view",
    procedure:
      "Watch-65: 65 Sends answered transcript_unread, watched at once, each written after a restart of claude-envoy",
    hooks:
      "no: Claude Code is frozen until every Send is answered, and the claims are of the written receipts after",
    run: watch65,
  },
  {
    name: "held-writer",
    check: "c-held-status-view",
    procedure:
      "M4: every held report, this row's and each earlier row's on the pin, sent by the bridge's own process (the Dispatch proxy's trace)",
    hooks: "no: the claim is of which process sent each held report",
    run: heldWriter,
  },
  {
    name: "stop-taken-repair",
    check: "c-held-status-view",
    procedure:
      "S5g's taken variant and its agent-message variant: a Stop before the model answers, a crash, the transcript restored without the stopped turn's rows; the start writes the frame's row and the interrupt row, nothing is replayed",
    hooks:
      "no: the frame is taken from its echo at the Stop's abort, and the claims are of the restart's repair and decision",
    run: stopTakenRepair,
  },
  {
    name: "stop-taken-tool",
    check: "c-held-status-view",
    procedure:
      "S5g's tool variant, its no-replay assertion: a Stop during the turn's tool call, a crash, the transcript restored; taken, never replayed",
    hooks: "no: the Stop comes while the turn's tool runs, and the claims are of the restart",
    run: stopTakenTool,
  },
  {
    name: "stop-fault",
    check: "c-held-status-view",
    procedure:
      "S5g's fault variant: a crash before the Stop's records are durable, the journal not writable and the store stalled; stopped within its bound, replayed once at most",
    hooks:
      "no: the Stop comes while the turn's model answer is held, and the claims are of its answer and the restart",
    run: stopFault,
  },
  {
    name: "stop-started-crash",
    check: "c-held-status-view",
    procedure:
      "S5g-started and its no-take companion, with the companion's capture-off and agent-message variants: a crash before the Stop's bound with no take recorded",
    hooks: "no: Claude Code is stopped (SIGSTOP) from before the press to the crash",
    run: stopStartedCrash,
  },
  {
    name: "stop-frozen-restart",
    check: "c-held-status-view",
    procedure:
      "S6-agent: a Stop of a frozen Claude Code answered not_taken, then a restart: an agent's message, a notice, a person's Send by C1 and on a failed read, and the undecided repeat",
    hooks: "no: Claude Code is frozen from before the handoff to the restart",
    run: stopFrozenRestart,
  },
  {
    name: "stop-owed",
    check: "c-held-status-view",
    procedure:
      "Stop-owed: a failed-read restart leaves F owed, a Stop during G's turn records an intent for F, F is withdrawn late at the first good read; the plugin-restart, kill, subagent, stopRecording and deferred repeats",
    hooks: "no: the Stop comes while G's model answer, tools or handover record hold its turn",
    run: stopOwed,
  },
  {
    name: "stop-pending",
    check: "c-held-status-view",
    procedure:
      "Stop-pending: as Stop-owed, the store stalled past the Stop's 1 s wait, so a good read decides F before its intent is durable",
    hooks: "no: as stop-owed",
    run: stopPending,
  },
  {
    name: "unread-written",
    check: "c-held-status-view",
    procedure:
      "Unread-written: a Send answered transcript_unread, taken by a restart's replay and by a later read, with the plugin-restart and kill repeats, and its later withdrawal by a Stop with its kill repeats",
    hooks: "no: the claims follow the bridge's receipts lines and the plugin's posts",
    run: unreadWritten,
  },
  {
    name: "unread-absent",
    check: "c-held-status-view",
    procedure:
      "Unread-absent: a Send answered transcript_unread whose good read finds no row stays owed, then C1 replays it once at the restart; a Stop's cancel drop withdraws it, with its kill repeats",
    hooks:
      "no: Claude Code is stopped until the cancel drop, and the claims follow the bridge's records",
    run: unreadAbsent,
  },
  {
    name: "legacy-unknown",
    check: "c-held-status-view",
    procedure:
      "Legacy-unknown: a line answered legacy_unknown beside an earlier release's line (a stand-in through claude-envoy's own inbox notifier), and a Send queued before the first snapshot",
    hooks: "no: Claude Code is stopped, or the bridge never writes the Send",
    run: legacyUnknown,
  },
  {
    name: "held-cut-final",
    check: "c-held-status-view",
    procedure:
      "E: the store cut after the final response's record, so the take cannot be recorded; held line and session line, written only once the take is in the store",
    hooks: "no: the take is the echo's, after the model's answer",
    run: heldCutFinal,
  },
  {
    name: "held-drain-keeps",
    check: "c-held-status-view",
    procedure:
      "H: output held and drained while an owed Send's undecided hold stays, with its line",
    hooks: "no: the holds are the capture's and the restart's",
    run: heldDrainKeeps,
  },
  {
    name: "taken-incomplete",
    check: "c-crash-context-recovery",
    procedure:
      "(c-take) and C3 on the served stack: a durable take killed within its 30 s sync bound, its turn cut mid-answer (stopped) or ended by its own result after a Bash call (ended); the transcript unwritable from before F through the restart, a storage fault that outlasts it, since otherwise the start's lost-row repair writes F's turn back and the restart takes F whole; the repair stays owed, nothing replays, the plugin posts the restart's turn_incomplete report once, and F's card, live row and Inbox thread read its words",
    hooks:
      "no: the kill waits for the take and, in the ended part, for the turn's own result, which the hooks only move later",
    shows: ["take-record-not-saved"],
    run: takenIncomplete,
  },
  {
    name: "two-sends-stop",
    check: "c-held-status-view",
    procedure:
      "a Stop of two Sends of distinct words beside a bridge that takes receipts: F started, its answer held, and G behind it; the Stop removes G alone, which never runs, and F gets one take and one receipt",
    hooks: "no: F's answer is held at the stand-in through the press, and G waits behind F",
    run: twoSendsStop,
  },
  {
    name: "two-sends-stop-records",
    check: "c-held-status-view",
    procedure:
      "two-sends-stop in a session whose plugin keeps records: its receiptBridge false and no take_receipts on the bridge's lines, then the same Stop and the same claims",
    hooks: "no: as two-sends-stop",
    run: twoSendsStopRecords,
  },
  {
    name: "inbox-never-opens",
    check: "c-not-lost-local",
    procedure:
      "a pane whose inbox connection never opens while the session reads live: over at least two offers, each failing at the plugin's connect, the Send's stored attempt waits and its card shows the waiting line",
    hooks: "no: the Send never reaches Claude Code",
    run: inboxNeverOpens,
  },
  {
    name: "send-to-handoff-records",
    check: "c-output-durability",
    procedure:
      "Send to handoff in a session whose plugin keeps records, which records each Send's handoff in Dispatch itself before the bridge has its line: the p90 with that record, and the record's own time",
    hooks:
      "the witness only: Claude Code's echo comes after its UserPromptSubmit hooks, so a slower hook raises the echo's bound, never the bridge's write; a pass stands",
    run: sendToHandoffRecords,
  },
];

// Each control is a patch under claude-served-rows/controls/ that the shell applies to the
// checkout before it builds the stack, and the rows it must fail.
const CONTROLS: Record<string, string[]> = {
  "handoff-delay": ["send-to-handoff"],
  "undecided-unreasoned": ["held-undecided-behind"],
  "count-leaves-undecided": ["held-undecided-behind"],
  "stop-keeps-what-it-took": ["stop-bound-durable", "stop-bound-durable-intent"],
  "stop-cancels-only-one": ["stop-past-undecided"],
  "stop-targets-nothing": ["stop-bound-durable", "stop-bound-durable-intent"],
  "not-taken-withdraws-queue": ["stop-bound-durable", "stop-bound-durable-intent", "stop-frozen"],
  "released-ignored-at-restart": [
    "stop-bound-durable",
    "stop-bound-durable-intent",
    "stop-frozen-restart",
  ],
  "restart-drops-stop-intent": ["stop-bound-durable", "stop-bound-durable-intent"],
  "no-answer-told-stopped": ["stop-bound-durable", "stop-bound-durable-intent"],
  "no-answer-never-ends": ["stop-bound-durable", "stop-bound-durable-intent"],
  "behind-line-missing": ["held-undecided-behind", "held-chain"],
  "behind-line-everywhere": ["held-taken-no-line"],
  "relay-counts-unrecorded": ["unrecorded-refused"],
  "stop-skips-unrecorded": ["unrecorded-stopped"],
  "no-handoff-record": ["gone-undecided"],
  "gone-unwritten-not-delivered": ["gone-undecided"],
  "gone-expires-recorded-handoff": ["gone-undecided"],
  "handoff-before-queue": ["gone-never-handed"],
  "handoff-held-on-no-route": ["handoff-main-dispatch"],
  "layout-waiting-beside": ["undecided-live"],
  "rehand-written-before-ack": ["stop-wait-view"],
  "given-up-posts-nothing": ["given-up-view"],
  "given-up-first-drop": ["given-up-view"],
  "given-up-owed-warns": ["given-up-view"],
  "card-given-up-posts-nothing": ["given-up-view"],
  "card-cannot-tell-posts-nothing": ["given-up-view"],
  "card-cannot-tell-waiting-line": ["given-up-view"],
  "idless-rejected": ["answer-idless"],
  "idless-new-identity": ["answer-idless"],
  "recovery-active-leaf": ["answer-idless"],
  "repair-skipped": ["answer-repaired", "view-before-row"],
  "idle-stop-offered": ["idle-controls", "idle-undecided"],
  "ended-turn-press-stops": ["idle-controls", "idle-undecided"],
  "capture-delay": ["clock"],
  "capture-never-holds": [
    "holds",
    "holds-stall",
    "holds-local",
    "holds-local-store",
    "bound-8mib-capture",
  ],
  "capture-holds-later": ["holds", "bound-8mib-output"],
  "mod-posts-whole-step": ["bound-8mib-output", "bound-8mib-plain"],
  "sync-error-ignored": ["transcript-sync-display", "rewrite-sync-display"],
  "stop-names-before-durable": ["unrecorded-local-stop"],
  "journal-writes-past-unconfirmed": ["unrecorded-outage-known"],
  "rewrite-keeps-all": ["load-stream"],
  "restored-rows-hold": ["load-stream"],
  "rows-hold-every-take": ["load-never-written"],
  "stop-interrupt-before-records": ["stop-writable", "stop-restart"],
  "stop-no-press-bound": ["stop-stall", "stop-rewrite", "stop-fault"],
  "rewrite-not-started": ["stop-rewrite"],
  "restart-forgets-stop": ["stop-restart-before-answer"],
  "recovery-reads-nothing": ["transcript-survives"],
  "started-frame-bounded": ["held-started-no-bound"],
  "record-line-missing": ["held-record-unsaved", "held-cut-final"],
  "exit-keeps-count": ["held-exit-count"],
  "output-line-drops-count": ["held-output-count"],
  "held-event-ignored": ["held-event"],
  "gone-ends-unread": ["gone-replied"],
  "gone-ends-taken": ["gone-taken-unsaved"],
  "open-unbounded": ["held-open-hang"],
  "stop-plain-interrupt": [
    "held-stop-undecided",
    "stop-queued-cancel",
    "stop-stall-ahead",
    "stop-before-read",
    "stop-agent-behind",
  ],
  "unlisted-not-delivered": ["held-unlisted"],
  "stale-keeps-behind": ["held-stale"],
  "restored-behind-undecided": ["held-stale-restart"],
  "own-turn-result-ends-step": ["stop-stall-ahead"],
  "hands-over-behind-queued": ["stop-agent-behind"],
  "names-on-cancel-false": ["stop-started-frame"],
  "cancels-agent-message": ["stop-agent-queued"],
  "ignores-cancelled-state": ["stop-before-read"],
  "intent-is-withdrawal": ["stop-before-read-start", "stop-kill-withdrawal"],
  "names-before-withdrawal-record": ["stop-kill-withdrawal"],
  "restart-withdraws-despite-response": ["stop-kill-response"],
  "stop-check-not-taken": ["stop-check"],
  "coded-reply-settled": ["coded-gone", "coded-later-outcome"],
  "expiry-above-coded-reply": ["coded-gone"],
  "thread-no-unknown-status": ["coded-gone"],
  "merged-row-uuid-alone": ["merged-row"],
  "held-report-not-resent": ["held-resend"],
  "watch-cap-64": ["watch-65"],
  "plugin-held-writer": ["held-writer"],
  "taken-stop-replayed": ["stop-taken-repair"],
  "taken-tool-replayed": ["stop-taken-tool"],
  "repair-frame-row-only": ["stop-taken-repair"],
  "stop-intent-cancelled-only": ["stop-started-crash"],
  "stop-target-owed-forever": ["stop-started-crash"],
  "withdraw-on-absence": ["stop-started-crash"],
  "withdraw-agent-frame": ["stop-started-crash"],
  "stop-withdraws-every-target": ["stop-frozen-restart"],
  "stop-no-owed-intent": ["stop-owed"],
  "owed-decided-at-restart-only": ["stop-owed"],
  "watch-in-memory": ["stop-owed", "unread-written"],
  "recording-stop-no-intent": ["stop-owed"],
  "deferred-stop-intent": ["stop-owed"],
  "subagent-rows-all-count": ["stop-owed"],
  "intent-learned-when-durable": ["stop-pending"],
  "unread-no-settled-line": ["unread-written"],
  "reads-skip-owed-send": ["unread-written"],
  "ack-before-save": ["unread-written"],
  "refused-line-never-took": ["unread-written"],
  "decide-late-refuses-absent": ["unread-absent"],
  "cancel-drop-no-withdrawal": ["unread-absent"],
  // The reason line it removes also names a Stop's unknown mark (leftUnknownByStop), so it applies
  // only to a tree whose receipt reply names that mark.
  "coded-reply-no-reason": ["legacy-unknown"],
  "drain-clears-holds": ["held-drain-keeps"],
  "thread-taken-no-status": ["taken-incomplete"],
  "taken-ended-reads-stopped": ["taken-incomplete"],
  "taken-incomplete-reads-unsaved": ["taken-incomplete"],
  "taken-incomplete-unposted": ["taken-incomplete"],
  "taken-stall-in-block": ["taken-incomplete"],
  "restart-holds-rowless-take": ["taken-incomplete"],
  "stop-names-every-send": ["two-sends-stop", "two-sends-stop-records"],
  "stop-runs-started-again": ["two-sends-stop", "two-sends-stop-records"],
  "pending-shows-no-line": ["inbox-never-opens"],
  "connect-error-settles": ["inbox-never-opens"],
  "records-handoff-unrecorded": ["send-to-handoff-records"],
};

// The rows a run on main's whole stack runs (claude-served-rows.sh --main-stack): past its anchor,
// each drives and reads only what main's stack serves too.
const MAIN_STACK_ROWS = ["bound-8mib-plain"];

function flag(args: string[], name: string): string | undefined {
  const at = args.indexOf(name);
  return at >= 0 ? args[at + 1] : undefined;
}

function selected(args: string[]): Row[] {
  const names = flag(args, "--rows")?.split(",") ?? ROWS.map((row) => row.name);
  const unknown = names.filter((name) => !ROWS.some((row) => row.name === name));
  if (unknown.length > 0)
    throw new Error(
      `no row ${unknown.join(", ")}; the rows are ${ROWS.map((row) => row.name).join(", ")}`
    );
  return ROWS.filter((row) => names.includes(row.name));
}

const args = process.argv.slice(2);
if (args.includes("--list-rows")) {
  for (const row of ROWS) console.log(`${row.name}\t${row.check}\t${row.procedure}`);
  process.exit(0);
}
if (args.includes("--check-rows")) {
  selected(args);
  process.exit(0);
}
const controlName = flag(args, "--control-rows");
if (controlName !== undefined) {
  const rows = CONTROLS[controlName];
  if (!rows) process.exit(1);
  console.log(rows.join(","));
  process.exit(0);
}
if (args.includes("--main-stack-rows")) {
  console.log(MAIN_STACK_ROWS.join(","));
  process.exit(0);
}

const stackPath = flag(args, "--stack");
const pins = flag(args, "--pins")?.split(",");
if (!stackPath || !pins) throw new Error("--stack and --pins are required");
const rows = selected(args);
const viaDispatchProxy = !args.includes("--no-dispatch-proxy");
const stack = readStack(stackPath);
if (stack.tokenSeed) seedTokens(stack.tokenSeed);
const record = new RunRecord(join(stack.evidence, "proof.jsonl"));
const provider = new Provider(join(stack.evidence, "provider.jsonl"));
const storeUrl = pgUrl(stack.storeDsn);
const store = new StoreProxy(
  storeUrl.hostname === "localhost" ? "127.0.0.1" : storeUrl.hostname,
  Number(storeUrl.port || "5432"),
  join(stack.evidence, "store.jsonl")
);
const dispatch = new Dispatch(stack);
const require = createRequire(join(stack.root, "packages/dispatch/package.json"));
const { chromium }: { chromium: BrowserType } = require("@playwright/test");

interface Verdict {
  row: string;
  check: string;
  procedure: string;
  hooks: string;
  pin: string;
  verdict: "pass" | "fail";
  assertion?: string;
  error?: string;
  startedAt: number;
  endedAt: number;
  dir: string;
  facts: Record<string, unknown>;
}
const verdicts: Verdict[] = [];

provider.start();
await store.start();
const browser = await chromium.launch(stack.chromium ? { executablePath: stack.chromium } : {});
const context = await browser.newContext({
  extraHTTPHeaders: { "X-Dispatch-User": PERSON },
  viewport: { width: 1280, height: 1000 },
});
record.emit({
  kind: "run-start",
  head: stack.head,
  stack: stack.stackCommit,
  mainStack: stack.mainStack,
  tokenSeed: stack.tokenSeed || null,
  control: stack.control,
  pins,
  rows: rows.map((row) => ({ name: row.name, hooks: row.hooks })),
  departures: [
    "no daemon: claude-envoy offers no legion_phase_hook tool, so the role plugin's UserPromptSubmit and Stop hooks fail at once with 'Unsupported Envoy tool: legion_phase_hook' (exit 1, non-blocking); each row's hooks field says whether that timing matters to its claim",
    viaDispatchProxy
      ? "each session's bridge and claude-envoy server reach Dispatch through a Dispatch proxy of the session's own (served-rows-dispatch-proxy.ts), which DISPATCH_URL names"
      : "--no-dispatch-proxy: each session reaches Dispatch directly",
    ...(stack.mainStack
      ? [
          `main's stack: every part of it is built at ${stack.stackCommit}${stack.launchHelper.copy === "head" ? ` but the launch builder's helper, the head's from ${stack.launchHelper.commit}, run in the merge base's tree` : ""}; the driver is at ${stack.head}; an anchor waits for no write receipt, since main's Dispatch keeps none`,
        ]
      : []),
  ],
  dispatchProxy: viaDispatchProxy,
  provider: provider.url,
  store: store.port,
});
try {
  for (const pin of pins) {
    for (const row of rows) {
      const dir = rowDirectory(stack, pin, row.name);
      const ctx = new RowContext(
        stack,
        pin,
        row.name,
        dir,
        record,
        provider,
        store,
        dispatch,
        context,
        viaDispatchProxy
      );
      const startedAt = Date.now();
      record.emit({ kind: "row-start", row: row.name, pin });
      let verdict: Verdict["verdict"] = "pass";
      let assertion: string | undefined;
      let error: string | undefined;
      try {
        await row.run(ctx);
      } catch (thrown) {
        verdict = "fail";
        if (thrown instanceof RowFailure) {
          assertion = thrown.assertion;
          ctx.facts.failed = thrown.detail;
        } else {
          error = thrown instanceof Error ? (thrown.stack ?? thrown.message) : String(thrown);
        }
      }
      const missing = missingScreenshots(ctx.screenshots, row.shows ?? []);
      if (missing !== undefined && verdict === "pass") {
        verdict = "fail";
        error = missing;
      }
      await ctx
        .finish()
        .catch((finishError: unknown) =>
          record.emit({ kind: "row-finish-failed", row: row.name, pin, error: String(finishError) })
        );
      const result: Verdict = {
        row: row.name,
        check: row.check,
        procedure: row.procedure,
        hooks: row.hooks,
        pin,
        verdict,
        assertion,
        error,
        startedAt,
        endedAt: Date.now(),
        dir,
        facts: ctx.facts,
      };
      verdicts.push(result);
      // A failed row's values, cut short, so the run's log alone says what it was judged on.
      const detail = verdict === "fail" ? JSON.stringify(ctx.facts).slice(0, 4000) : undefined;
      record.emit({ kind: "row-end", row: row.name, pin, verdict, assertion, error, detail });
    }
  }
} finally {
  await context.close().catch(() => {});
  await browser.close().catch(() => {});
  provider.stop();
  store.stop();
}

writeFileSync(
  join(stack.evidence, "report.json"),
  `${JSON.stringify({ head: stack.head, stack: stack.stackCommit, mainStack: stack.mainStack, tokenSeed: stack.tokenSeed || null, control: stack.control, dispatchProxy: viaDispatchProxy, verdicts }, null, 2)}\n`
);
const lines = [
  `# Served rows at ${stack.head}${stack.mainStack ? `, on main's stack at ${stack.stackCommit}` : ""}${stack.control ? `, control ${stack.control}` : ""}${viaDispatchProxy ? "" : ", no Dispatch proxy"}`,
  "",
  "| row | check | procedure | pin | verdict | failed on | seconds | hook timing matters |",
  "| :--- | :--- | :--- | :--- | :--- | :--- | ---: | :--- |",
  ...verdicts.map(
    (v) =>
      `| ${v.row} | ${v.check} | ${v.procedure} | ${v.pin} | ${v.verdict} | ${(v.assertion ?? v.error?.split("\n")[0] ?? "").replaceAll("|", "/")} | ${Math.round((v.endedAt - v.startedAt) / 1000)} | ${v.hooks} |`
  ),
];
writeFileSync(join(stack.evidence, "report.md"), `${lines.join("\n")}\n`);
console.log(lines.join("\n"));
for (const v of verdicts)
  console.log(
    `served row ${v.row} on ${v.pin}: ${v.verdict.toUpperCase()}${v.assertion ? ` (${v.assertion})` : v.error ? ` (${v.error.split("\n")[0]})` : ""}`
  );
process.exit(verdicts.every((v) => v.verdict === "pass") ? 0 : 1);
