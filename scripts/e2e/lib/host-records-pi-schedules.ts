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
} from "./host-records-pi-follows";
import { toldOnReturn } from "./host-records-pi-gap";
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
import { receiptTime, reconnectLosses } from "./host-records-pi-receipt";
import {
  killedAfterTheNote,
  killedBeforeTheNote,
  killedWhileAPictureLoads,
} from "./host-records-pi-repeat";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { waitingMail } from "./host-records-pi-startup";
import { stopTellsTheTruth } from "./host-records-pi-stop";
import { commandCut, legacyTakeover, returned } from "./host-records-pi-upgrade";
import {
  piRetriedInTheOtherMode,
  piRetryKilledAtTheRow,
} from "./host-records-retry-in-the-other-mode";
import { roleMessage } from "./host-records-role";

export type PiSchedule = Schedule & { readonly host: "pi" };
type Run = (scenarios: PiScenarios, dir: string) => Promise<void>;

const table: readonly (Omit<PiSchedule, "host"> & { readonly run?: Run })[] = [
  { case: "startup", name: "waiting-mail", run: waitingMail },
  { case: "conformance", name: "store-unavailable" },
  { case: "conformance", name: "read-failure" },
  { case: "conformance", name: "effect-before-record" },
  { case: "handled", name: "effect-before-record" },
  { case: "handled", name: "record-before-answer" },
  { case: "handled", name: "after-answer" },
  { case: "handled", name: "before-effect" },
  { case: "handled", name: "message-kinds", run: messageKinds },
  { case: "handled", name: "side-question", run: sideQuestion },
  { case: "handled", name: "shell-command", run: shellCommand },
  { case: "handled", name: "answer-not-taken" },
  { case: "handled", name: "answer-waits" },
  { case: "handled", name: "answer-behind-a-proxy" },
  { case: "handled", name: "kill-at-the-row", run: killAtTheRow },
  { case: "handled", name: "burst-admission", run: burstNextStep },
  { case: "handled", name: "over-20000-records", run: manyRecords },
  { case: "handled", name: "source-collisions" },
  { case: "handled", name: "two-routes", run: twoRoutes },
  { case: "handled", name: "later-attempts", run: laterAttempts },
  {
    case: "handled",
    name: "retry-in-the-other-mode",
    run: piRetriedInTheOtherMode,
  },
  {
    case: "handled",
    name: "retry-killed-at-the-row",
    run: piRetryKilledAtTheRow,
  },
  { case: "handled", name: "nats-restore", run: streamRestored },
  { case: "handled", name: "outage-line" },
  { case: "handled", name: "cannot-tell-saves", run: cannotTellSaves },
  { case: "repeat", name: "killed-after-the-note", run: killedAfterTheNote },
  {
    case: "repeat",
    name: "killed-before-the-note",
    run: killedBeforeTheNote,
  },
  {
    case: "repeat",
    name: "killed-while-a-picture-loads",
    run: killedWhileAPictureLoads,
  },
  { case: "outage", name: "before-admission" },
  { case: "outage", name: "after-exposure" },
  { case: "outage", name: "records-silent", run: storeGivesNoAnswer },
  { case: "outage", name: "killed-in-the-save", run: killInTheSave },
  {
    case: "outage",
    name: "database-answers-again",
    run: databaseAnswersAgain,
  },
  { case: "outage", name: "line-stops-nothing", run: piLineStopsNothing },
  {
    case: "upgrade",
    name: "legacy-takeover",
    base: true,
    run: legacyTakeover,
  },
  { case: "upgrade", name: "return-and-back", base: true, run: returned },
  {
    case: "upgrade",
    name: "over-an-older-build",
    base: true,
    run: overAnOlderBuildInFiles,
  },
  {
    case: "upgrade",
    name: "over-an-older-build-on-the-database",
    base: true,
    run: overAnOlderBuildOnTheDatabase,
  },
  { case: "upgrade", name: "cut-command", base: true, run: commandCut },
  { case: "follows", name: "restart-backlog" },
  {
    case: "follows",
    name: "new-session",
    run: async (scenarios, dir) => {
      const host = scenarios.pi(dir);
      await host.start();
      await scenarios.follows(host, true);
    },
  },
  { case: "follows", name: "session-switch", run: sessionSwitch },
  {
    case: "follows",
    name: "listener-only-topic",
    run: listenerOnlyTopic,
  },
  { case: "follows", name: "role-kept", run: roleKept },
  {
    case: "follows",
    name: "role-message",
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
  { case: "follows", name: "role-moved", run: roleMoved },
  { case: "follows", name: "role-released", run: roleReleased },
  { case: "follows", name: "role-without-holder", run: roleWithoutHolder },
  { case: "follows", name: "role-claim-refused", run: roleClaimRefused },
  { case: "follows", name: "access-changed", run: accessChanged },
  {
    case: "follows",
    name: "access-changed-role-moved",
    run: accessChangedRoleMoved,
  },
  { case: "origin", name: "session-dispatch-collision" },
  { case: "stop", name: "stop-not-known-retry", run: stopTellsTheTruth },
  { case: "stop", name: "still-in-envoy", run: piEnvoyOnlyStop },
  { case: "gap", name: "told-on-return", base: true, run: toldOnReturn },
  { case: "expiry", name: "two-losses-quiet-control" },
  { case: "expiry", name: "reconnect-losses", run: reconnectLosses },
  { case: "expiry", name: "unread-losses" },
  { case: "receipt-time", name: "requested-save", run: receiptTime },
  { case: "event-restore", name: "database-restore" },
];

export const piSchedules: readonly PiSchedule[] = table.map(({ run: _run, ...row }) => ({
  host: "pi",
  ...row,
}));
export const ownPiSchedules: Readonly<Record<string, Run | undefined>> = Object.fromEntries(
  table.map((row) => [`${row.case}/${row.name}`, row.run])
);
