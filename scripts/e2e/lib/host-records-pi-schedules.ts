import { piAcceptedUpgrade } from "./host-records-pi-accepted-upgrade";
import { piLineStopsNothing } from "./host-records-line-stops-nothing";
import type { Schedule } from "./host-records-options";
import {
  cannotTellSaves,
  overAnOlderBuildInFiles,
  overAnOlderBuildOnTheDatabase,
} from "./host-records-pi-cannot-tell-saves";
import { shellCommand } from "./host-records-pi-commands";
import { piEnvoyOnlyStop } from "./host-records-pi-envoy-only-stop";
import {
  accessChanged,
  accessChangedRoleMoved,
  listenerOnlyTopic,
  roleClaimRefused,
  roleKept,
  roleMoved,
  roleReleased,
  roleWithoutHolder,
  sessionSwitch,
  switchedAfterAnUnavailableFollow,
} from "./host-records-pi-follows";
import {
  burstNextStep,
  databaseAnswersAgain,
  killAtTheRow,
  laterAttempts,
  manyRecords,
  messageKinds,
  sideQuestion,
  storeGivesNoAnswer,
  streamRestored,
  twoRoutes,
} from "./host-records-pi-handled";
import { killInTheSave } from "./host-records-pi-kill-in-save";
import { toldOnReturn } from "./host-records-pi-gap";
import { piBehindAPicture } from "./host-records-pi-behind-a-picture";
import { piCompactionMeetsAMessage } from "./host-records-pi-compaction";
import { piClearDropsACard, piEscapeMeetsACard, piStopMeetsACard, piStopMeetsACardBesideAJob, piStopMeetsACardThatWorksOn, piStopTakesACardBack, piStopWhileAJobRuns } from "./host-records-pi-card-at-a-stop";
import { piCorrectedThenStopped } from "./host-records-pi-corrected-stop";
import {
  piCorrectedWords,
  piKilledAtTheTake,
  piLateWhileDispatchIsAway,
  piOtherModeAfterTheUpgrade,
  piRetriedThenStopped,
  piRetryWithItsOwnKey,
  piSideQuestionWhileAway,
  piStoppedWhileAsking,
} from "./host-records-pi-later-copies";
import { piDelayedCommand } from "./host-records-command-delay-pi";
import { piTwoSessions } from "./host-records-pi-two-sessions";
import { piOldHostFence } from "./host-records-pi-old-host-fence";
import { piEarlyReturn, piEarlyReturnResumeOnly } from "./host-records-early-return";
import { piFork, piForkFresh, piForkUpgraded } from "./host-records-pi-fork";
import { piForkWrittenByMain } from "./host-records-pi-fork-written";
import { piChildRepeat, piChildSave, piEndedChild } from "./host-records-pi-child-save";
import { piDeadlineEdge } from "./host-records-pi-deadline-edge";
import { piAgentKeyAtSecondTakeover, piExternalSourceTakeover } from "./host-records-pi-takeover-regressions";
import { piOwnPictureReturnedCard, piOwnPictureStop } from "./host-records-pi-own-picture-stop";
import { piLateCommandKilledAfterRefusal, piLateCommandKilledAfterHandOver } from "./host-records-pi-late-card-cut";
import { receiptTime, reconnectLosses } from "./host-records-pi-receipt";
import { piPacedOnNative } from "./host-records-real-native-pace";
import { piLegionRoleStays } from "./host-records-pi-legion-role";
import { piRoleTaken } from "./host-records-pi-role-taken";
import { piRoleClaimCut } from "./host-records-pi-role-cut";
import {
  piRefusedStopAnswer,
  piRetryAfterAnUnsavedCard,
  piStoppedRetryKilled,
  piStoppedWhileRead,
} from "./host-records-pi-repair-batch";
import {
  killedAfterTheNote,
  killedBeforeTheNote,
  killedWhileAPictureLoads,
} from "./host-records-pi-repeat";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { waitingMail } from "./host-records-pi-startup";
import { stopTellsTheTruth } from "./host-records-pi-stop";
import { piUnsubscribedThenForked, piUnsubscribedThenOlder } from "./host-records-pi-unsubscribe";
import { commandCut, legacyTakeover, newOldNew, returned } from "./host-records-pi-upgrade";
import {
  piRetriedInTheOtherMode,
  piRetryKilledAtTheRow,
} from "./host-records-retry-in-the-other-mode";
import { piBeginsOnNative, piClearsAgainOnNative, piClearsOnNative, piClearsWhileItsRecordsAreSilent, piTellsHowManyWait, piClearsRegisteredLate, piKilledOnNative, piMovesToNative } from "./host-records-pi-real-native";
import { piGoesBackToTheRelay } from "./host-records-pi-way-back";
import { piKeepsItsOrder, piKeepsItsOrderAtACompaction, piKeepsItsOrderAtARefusal, piKeepsItsOrderAtASilentDispatch, piClearsAfterASecondProgram, piGoesBackOnTheRelay, piGoesBackToTheLeft, piMovesThreeTimes, piWritesToARole, piSavedOnTheRelay, piEndsWithUnreadMail, piGapsOnNative, piOriginOnNative, piLosesAProject, piLosesItsRecord, piMovesThereAndBack, piQuietCards, piStopsOnNative, piClearsTwice, piDeletes, piWorksAtTheStoreLoss, piIsStoppedAtTheStoreLoss, piNeverSeesAProject, piClearsInPlace, piPrintsWithUnreadMail, piWakesOnce } from "./host-records-pi-native-checks";
import { roleMessage } from "./host-records-role";

export type PiSchedule = Schedule & { readonly host: "pi" };
type Run = (scenarios: PiScenarios, dir: string) => Promise<void>;

const table: readonly (Omit<PiSchedule, "host"> & { readonly run?: Run })[] = [
  { case: "handled", name: "late-command-killed-after-refusal", placement: ["local"], run: piLateCommandKilledAfterRefusal },
  { case: "handled", name: "late-command-killed-after-handover", placement: ["local"], run: piLateCommandKilledAfterHandOver },
  { case: "upgrade", name: "accepted-before-note", placement: ["local"], base: true, run: (scenarios, dir) => piAcceptedUpgrade(scenarios, dir, "file", "plain") },
  { case: "upgrade", name: "accepted-before-note-on-the-database", placement: ["local"], base: true, run: (scenarios, dir) => piAcceptedUpgrade(scenarios, dir, "sql", "plain") },
  { case: "upgrade", name: "accepted-command-before-note", placement: ["local"], base: true, run: (scenarios, dir) => piAcceptedUpgrade(scenarios, dir, "file", "command") },
  { case: "upgrade", name: "accepted-command-before-note-on-the-database", placement: ["local"], base: true, run: (scenarios, dir) => piAcceptedUpgrade(scenarios, dir, "sql", "command") },
  { case: "stop", name: "own-picture-returned-card", placement: ["local"], run: piOwnPictureReturnedCard },
  { case: "stop", name: "own-picture-stop", placement: ["local"], run: piOwnPictureStop },
  { case: "upgrade", name: "github-source-takeover-file", placement: ["local"], base: true, run: (scenarios, dir) => piExternalSourceTakeover(scenarios, dir, "github", "file") },
  { case: "upgrade", name: "github-source-takeover-sql", placement: ["local"], base: true, run: (scenarios, dir) => piExternalSourceTakeover(scenarios, dir, "github", "sql") },
  { case: "upgrade", name: "slack-source-takeover-file", placement: ["local"], base: true, run: (scenarios, dir) => piExternalSourceTakeover(scenarios, dir, "slack", "file") },
  { case: "upgrade", name: "slack-source-takeover-sql", placement: ["local"], base: true, run: (scenarios, dir) => piExternalSourceTakeover(scenarios, dir, "slack", "sql") },
  { case: "upgrade", name: "agent-person-key-second-takeover-file", placement: ["local"], base: true, run: (scenarios, dir) => piAgentKeyAtSecondTakeover(scenarios, dir, "file") },
  { case: "upgrade", name: "agent-person-key-second-takeover-sql", placement: ["local"], base: true, run: (scenarios, dir) => piAgentKeyAtSecondTakeover(scenarios, dir, "sql") },
  { case: "handled", name: "command-deadline-hung", placement: ["local"], run: (scenarios, dir) => piDeadlineEdge(scenarios, dir, "hung") },
  { case: "handled", name: "command-deadline-slow-refusal", placement: ["local"], run: (scenarios, dir) => piDeadlineEdge(scenarios, dir, "slow-refusal") },
  { case: "lost-record", name: "pi-child-save", placement: ["local"], run: piChildSave },
  { case: "lost-record", name: "pi-ended-child", placement: ["local"], run: piEndedChild },
  { case: "lost-record", name: "pi-child-repeat", placement: ["local"], run: piChildRepeat },
  { case: "lost-record", name: "pi-fork", placement: ["local"], base: true, run: piFork },
  { case: "lost-record", name: "pi-fork-upgraded", placement: ["local"], base: true, run: piForkUpgraded },
  { case: "lost-record", name: "pi-fork-fresh", placement: ["local"], base: true, run: piForkFresh },
  {
    case: "lost-record",
    name: "pi-fork-written-by-main",
    placement: ["local"],
    base: true,
    run: piForkWrittenByMain,
  },
  { case: "startup", name: "waiting-mail", placement: ["local"], run: waitingMail },
  { case: "conformance", name: "store-unavailable", placement: ["local", "pod"] },
  { case: "conformance", name: "read-failure", placement: ["local", "pod"] },
  { case: "conformance", name: "effect-before-record", placement: ["local", "pod"] },
  { case: "handled", name: "effect-before-record", placement: ["local", "pod"] },
  { case: "handled", name: "record-before-answer", placement: ["local", "pod"] },
  { case: "handled", name: "after-answer", placement: ["local", "pod"] },
  { case: "handled", name: "before-effect", placement: ["local", "pod"] },
  { case: "handled", name: "message-kinds", placement: ["local", "pod"], run: messageKinds },
  { case: "handled", name: "side-question", placement: ["local", "pod"], run: sideQuestion },
  { case: "handled", name: "shell-command", placement: ["local", "pod"], run: shellCommand },
  { case: "handled", name: "answer-not-taken", placement: ["local"] },
  { case: "handled", name: "answer-waits", placement: ["local"] },
  { case: "handled", name: "answer-behind-a-proxy", placement: ["local", "pod"] },
  { case: "handled", name: "kill-at-the-row", placement: ["local"], run: killAtTheRow },
  { case: "handled", name: "burst-admission", placement: ["local"], run: burstNextStep },
  { case: "handled", name: "over-20000-records", placement: ["local"], run: manyRecords },
  { case: "handled", name: "source-collisions", placement: ["local"] },
  { case: "handled", name: "two-routes", placement: ["local"], run: twoRoutes },
  { case: "handled", name: "later-attempts", placement: ["local"], run: laterAttempts },
  {
    case: "handled",
    name: "retry-in-the-other-mode",
    placement: ["local"],
    run: piRetriedInTheOtherMode,
  },
  {
    case: "handled",
    name: "retry-killed-at-the-row",
    placement: ["local"],
    run: piRetryKilledAtTheRow,
  },
  {
    case: "handled",
    name: "corrected-words",
    placement: ["local"],
    run: piCorrectedWords,
  },
  {
    case: "handled",
    name: "late-while-dispatch-is-away",
    placement: ["local"],
    run: piLateWhileDispatchIsAway,
  },
  {
    case: "handled",
    name: "retry-with-its-own-key",
    placement: ["local"],
    run: piRetryWithItsOwnKey,
  },
  {
    case: "handled",
    name: "side-question-while-away",
    placement: ["local"],
    run: piSideQuestionWhileAway,
  },
  { case: "handled", name: "command-delay-restart", placement: ["local"], run: (scenarios, dir) => piDelayedCommand(scenarios, dir, "restart") },
  { case: "handled", name: "command-delay-store", placement: ["local"], run: (scenarios, dir) => piDelayedCommand(scenarios, dir, "store") },
  { case: "follows", name: "two-sessions", placement: ["local", "pod"], run: piTwoSessions },
  { case: "handled", name: "nats-restore", placement: ["local"], run: streamRestored },
  { case: "handled", name: "outage-line", placement: ["local"] },
  { case: "handled", name: "cannot-tell-saves", placement: ["local"], run: cannotTellSaves },
  { case: "repeat", name: "killed-after-the-note", placement: ["local"], run: killedAfterTheNote },
  {
    case: "repeat",
    name: "killed-before-the-note",
    placement: ["local"],
    run: killedBeforeTheNote,
  },
  {
    case: "repeat",
    name: "killed-while-a-picture-loads",
    placement: ["local"],
    run: killedWhileAPictureLoads,
  },
  { case: "outage", name: "before-admission", placement: ["local"] },
  { case: "outage", name: "after-exposure", placement: ["local"] },
  { case: "outage", name: "records-silent", placement: ["local"], run: storeGivesNoAnswer },
  { case: "outage", name: "old-host-fence", placement: ["local"], run: piOldHostFence },
  { case: "outage", name: "killed-in-the-save", placement: ["local"], run: killInTheSave },
  {
    case: "outage",
    name: "database-answers-again",
    placement: ["local"],
    run: databaseAnswersAgain,
  },
  { case: "outage", name: "line-stops-nothing", placement: ["local"], run: piLineStopsNothing },
  {
    case: "upgrade",
    name: "legacy-takeover",
    placement: ["local"],
    base: true,
    run: legacyTakeover,
  },
  { case: "upgrade", name: "return-and-back", placement: ["local"], base: true, run: returned },
  {
    case: "upgrade",
    name: "over-an-older-build",
    placement: ["local"],
    base: true,
    run: overAnOlderBuildInFiles,
  },
  {
    case: "upgrade",
    name: "over-an-older-build-on-the-database",
    placement: ["local"],
    base: true,
    run: overAnOlderBuildOnTheDatabase,
  },
  {
    case: "upgrade",
    name: "killed-at-the-take",
    placement: ["local"],
    base: true,
    run: piKilledAtTheTake,
  },
  {
    case: "upgrade",
    name: "other-mode-after-the-upgrade",
    placement: ["local"],
    base: true,
    run: piOtherModeAfterTheUpgrade,
  },
  { case: "upgrade", name: "early-return", placement: ["local"], base: true, run: piEarlyReturn },
  { case: "upgrade", name: "early-return-synthetic-resume-only", placement: ["local"], base: true, run: piEarlyReturnResumeOnly },
  { case: "upgrade", name: "cut-command", placement: ["local"], base: true, run: commandCut },
  { case: "follows", name: "restart-backlog", placement: ["local", "pod"] },
  {
    case: "follows",
    name: "new-session",
    placement: ["local", "pod"],
    run: async (scenarios, dir) => {
      const host = scenarios.pi(dir);
      await host.start();
      await scenarios.follows(host, true);
    },
  },
  { case: "follows", name: "session-switch", placement: ["local", "pod"], run: sessionSwitch },
  { case: "follows", name: "switched-after-an-unavailable-follow", placement: ["local"], run: switchedAfterAnUnavailableFollow },
  { case: "follows", name: "native-begins", placement: ["local"], run: piBeginsOnNative },
  { case: "follows", name: "native-moves", placement: ["local"], run: piMovesToNative },
  { case: "follows", name: "native-killed", placement: ["local"], run: piKilledOnNative },
  { case: "follows", name: "native-clears", placement: ["local"], run: piClearsOnNative },
  { case: "follows", name: "native-clears-again", placement: ["local"], run: piClearsAgainOnNative },
  { case: "follows", name: "clears-registered-late", placement: ["local"], run: piClearsRegisteredLate },
  { case: "follows", name: "native-gaps", placement: ["local"], run: piGapsOnNative },
  { case: "follows", name: "native-goes-back", placement: ["local"], run: piGoesBackToTheRelay },
  { case: "follows", name: "native-loses-a-project", placement: ["local"], run: piLosesAProject },
  { case: "follows", name: "native-deletes", placement: ["local"], run: piDeletes },
  { case: "follows", name: "native-how-many-wait", placement: ["local"], run: piTellsHowManyWait },
  { case: "follows", name: "native-store-loss-at-work", placement: ["local"], run: piWorksAtTheStoreLoss },
  { case: "follows", name: "native-store-loss-while-stopped", placement: ["local"], run: piIsStoppedAtTheStoreLoss },
  { case: "follows", name: "native-never-sees-a-project", placement: ["local"], run: piNeverSeesAProject },
  { case: "follows", name: "native-saved-stop-on-the-relay", placement: ["local"], run: piSavedOnTheRelay("stop") },
  { case: "follows", name: "native-saved-goes-on-on-the-relay", placement: ["local"], run: piSavedOnTheRelay("goes-on") },
  { case: "follows", name: "native-stop-after-the-way-back", placement: ["local"], run: piStopsOnNative(true, false) },
  { case: "follows", name: "native-stop-after-a-second-send", placement: ["local"], run: piStopsOnNative(false, true) },
  { case: "follows", name: "native-quiet-cards", placement: ["local"], run: piQuietCards("goes-on") },
  { case: "follows", name: "native-quiet-cards-after-a-kill", placement: ["local"], run: piQuietCards("dies") },
  { case: "follows", name: "native-quiet-cards-at-a-clear", placement: ["local"], run: piQuietCards("clears") },
  { case: "follows", name: "native-stop-after-both", placement: ["local"], run: piStopsOnNative(true, true) },
  { case: "follows", name: "native-stop-after-a-second-send-aside-first", placement: ["local"], run: piStopsOnNative(false, true, false, true) },
  { case: "follows", name: "native-stop-after-a-second-send-on-the-relay", placement: ["local"], run: piStopsOnNative(false, true, true) },
  { case: "follows", name: "native-stop-after-a-second-send-on-the-relay-aside-first", placement: ["local"], run: piStopsOnNative(false, true, true, true) },
  { case: "follows", name: "native-ends-unread", placement: ["local"], run: piEndsWithUnreadMail },
  { case: "follows", name: "native-wakes-once", placement: ["local"], run: piWakesOnce(false) },
  { case: "follows", name: "native-prints-with-unread-mail", placement: ["local"], run: piPrintsWithUnreadMail },
  { case: "follows", name: "native-clears-in-place", placement: ["local"], run: piClearsInPlace },
  { case: "follows", name: "native-clears-twice", placement: ["local"], run: piClearsTwice },
  { case: "follows", name: "native-order-when-the-mail-server-stops", placement: ["local"], run: piKeepsItsOrder("native", "mailboxes") },
  { case: "follows", name: "native-order-when-the-log-server-stops", placement: ["local"], run: piKeepsItsOrder("native", "log") },
  { case: "follows", name: "relay-order-when-the-log-server-stops", placement: ["local"], run: piKeepsItsOrder("relay", "log") },
  { case: "follows", name: "native-order-at-a-compaction", placement: ["local"], run: piKeepsItsOrderAtACompaction("native") },
  { case: "follows", name: "relay-order-at-a-compaction", placement: ["local"], run: piKeepsItsOrderAtACompaction("relay") },
  { case: "follows", name: "native-order-at-a-silent-dispatch", placement: ["local"], run: piKeepsItsOrderAtASilentDispatch("native") },
  { case: "follows", name: "relay-order-at-a-silent-dispatch", placement: ["local"], run: piKeepsItsOrderAtASilentDispatch("relay") },
  { case: "follows", name: "native-order-at-a-refusal", placement: ["local"], run: piKeepsItsOrderAtARefusal("native") },
  { case: "follows", name: "relay-order-at-a-refusal", placement: ["local"], run: piKeepsItsOrderAtARefusal("relay") },
  { case: "follows", name: "native-wakes-once-on-the-relay", placement: ["local"], run: piWakesOnce(true) },
  { case: "follows", name: "native-origin", placement: ["local"], run: piOriginOnNative },
  { case: "follows", name: "native-lost-record", placement: ["local"], run: piLosesItsRecord },
  { case: "follows", name: "native-there-and-back", placement: ["local"], run: piMovesThereAndBack },
  { case: "follows", name: "native-goes-back-to-the-left", placement: ["local"], run: piGoesBackToTheLeft("in one program") },
  { case: "follows", name: "native-goes-back-on-the-relay", placement: ["local"], run: piGoesBackOnTheRelay },
  { case: "follows", name: "native-goes-back-in-new-programs", placement: ["local"], run: piGoesBackToTheLeft("in a new program for each") },
  { case: "follows", name: "native-goes-back-in-a-new-program", placement: ["local"], run: piGoesBackToTheLeft("in a new program for the newer one") },
  { case: "follows", name: "native-clears-after-a-second-program", placement: ["local"], run: piClearsAfterASecondProgram },
  { case: "follows", name: "native-goes-back-once-answered", placement: ["local"], run: piGoesBackToTheLeft("in one program", true) },
  { case: "follows", name: "native-goes-back-once-answered-in-a-new-program", placement: ["local"], run: piGoesBackToTheLeft("in a new program for the newer one", true) },
  { case: "follows", name: "native-goes-back-once-answered-in-new-programs", placement: ["local"], run: piGoesBackToTheLeft("in a new program for each", true) },
  { case: "follows", name: "native-over-back-over", placement: ["local"], run: piMovesThreeTimes },
  { case: "follows", name: "native-writes-to-a-role", placement: ["local"], run: piWritesToARole },
  { case: "follows", name: "native-clears-silent", placement: ["local"], run: piClearsWhileItsRecordsAreSilent(false) },
  { case: "follows", name: "native-clears-silent-long", placement: ["local"], run: piClearsWhileItsRecordsAreSilent(true) },
  { case: "follows", name: "native-paced", placement: ["local"], run: piPacedOnNative },
  { case: "follows", name: "topics-asked-by-name", placement: ["local"] },
  { case: "follows", name: "asked-while-a-person-ends", placement: ["local"] },
  { case: "follows", name: "unsubscribed-by-a-person", placement: ["local"] },
  { case: "follows", name: "unsubscribed-in-the-other-spelling", placement: ["local"] },
  { case: "follows", name: "unsubscribed-while-it-follows", placement: ["local"] },
  { case: "follows", name: "unsubscribe-refused-at-the-kill", placement: ["local"] },
  {
    case: "follows",
    name: "unsubscribed-then-forked",
    placement: ["local"],
    run: piUnsubscribedThenForked,
  },
  {
    case: "upgrade",
    name: "unsubscribed-then-older",
    placement: ["local"],
    base: true,
    run: piUnsubscribedThenOlder,
  },
  {
    case: "follows",
    name: "listener-only-topic",
    placement: ["local", "pod"],
    run: listenerOnlyTopic,
  },
  { case: "follows", name: "role-kept", placement: ["local", "pod"], run: roleKept },
  { case: "follows", name: "role-claim-cut", placement: ["local"], run: piRoleClaimCut },
  { case: "follows", name: "legion-role-stays", placement: ["local"], run: piLegionRoleStays },
  { case: "follows", name: "role-taken", placement: ["local"], run: piRoleTaken },
  {
    case: "follows",
    name: "role-message",
    placement: ["local"],
    run: async (scenarios, dir) => {
      const host = scenarios.pi(dir);
      await host.start();
      await roleMessage(
        host,
        scenarios.relay,
        scenarios.rig.listener,
        () => host.start(true),
        (of, words) => scenarios.shown(of, words)
      );
    },
  },
  { case: "follows", name: "role-moved", placement: ["local", "pod"], run: roleMoved },
  { case: "follows", name: "role-released", placement: ["local", "pod"], run: roleReleased },
  { case: "follows", name: "role-without-holder", placement: ["local"], run: roleWithoutHolder },
  { case: "follows", name: "role-claim-refused", placement: ["local"], run: roleClaimRefused },
  { case: "follows", name: "access-changed", placement: ["local", "pod"], run: accessChanged },
  {
    case: "follows",
    name: "access-changed-role-moved",
    placement: ["local", "pod"],
    run: accessChangedRoleMoved,
  },
  { case: "origin", name: "session-dispatch-collision", placement: ["local"] },
  { case: "stop", name: "meets-a-card", placement: ["local"], run: piStopMeetsACard },
  { case: "stop", name: "meets-a-card-that-works-on", placement: ["local"], run: piStopMeetsACardThatWorksOn },
  { case: "stop", name: "takes-a-card-back", placement: ["local"], run: piStopTakesACardBack },
  { case: "stop", name: "an-escape-meets-a-card", placement: ["local"], run: piEscapeMeetsACard },
  { case: "stop", name: "a-clear-drops-a-card", placement: ["local"], run: piClearDropsACard },
  { case: "stop", name: "meets-a-card-beside-a-job", placement: ["local"], run: piStopMeetsACardBesideAJob },
  { case: "stop", name: "while-a-job-runs", placement: ["local"], run: piStopWhileAJobRuns },
  { case: "stop", name: "a-compaction-meets-a-message", placement: ["local"], run: piCompactionMeetsAMessage },
  {
    case: "stop",
    name: "corrected-then-stopped",
    placement: ["local"],
    run: piCorrectedThenStopped,
  },
  {
    case: "stop",
    name: "retried-then-stopped",
    placement: ["local"],
    run: piRetriedThenStopped,
  },
  {
    case: "stop",
    name: "behind-a-picture",
    placement: ["local"],
    run: piBehindAPicture,
  },
  {
    case: "stop",
    name: "stopped-while-asking",
    placement: ["local"],
    run: piStoppedWhileAsking,
  },
  { case: "stop", name: "stop-not-known-retry", placement: ["local"], run: stopTellsTheTruth },
  { case: "stop", name: "stopped-while-read", placement: ["local"], run: piStoppedWhileRead },
  { case: "stop", name: "refused-stop-answer", placement: ["local"], run: piRefusedStopAnswer },
  { case: "stop", name: "stopped-retry-killed", placement: ["local"], run: piStoppedRetryKilled },
  {
    case: "repeat",
    name: "retry-after-an-unsaved-card",
    placement: ["local"],
    run: piRetryAfterAnUnsavedCard,
  },
  { case: "stop", name: "still-in-envoy", placement: ["local", "pod"], run: piEnvoyOnlyStop },
  { case: "gap", name: "told-on-return", placement: ["local"], base: true, run: toldOnReturn },
  { case: "expiry", name: "two-losses-quiet-control", placement: ["local"] },
  { case: "expiry", name: "reconnect-losses", placement: ["local"], run: reconnectLosses },
  { case: "expiry", name: "unread-losses", placement: ["local"] },
  { case: "receipt-time", name: "requested-save", placement: ["local", "pod"], run: receiptTime },
  { case: "event-restore", name: "database-restore", placement: ["local"] },
  { case: "rollback", name: "new-old-new", placement: ["pod"], run: newOldNew },
];

export const piSchedules: readonly PiSchedule[] = table.map(({ run: _run, ...row }) => ({
  host: "pi",
  ...row,
}));
export const ownPiSchedules: Readonly<Record<string, Run | undefined>> = Object.fromEntries(
  table.map((row) => [`${row.case}/${row.name}`, row.run])
);
