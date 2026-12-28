import type { Schedule } from "./host-records-options";
import { shellCommand } from "./host-records-pi-commands";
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
import {
  burstNextStep,
  laterAttempts,
  manyRecords,
  messageKinds,
  modelWaitsForLine,
  sideQuestion,
  streamRestored,
  twoRoutes,
} from "./host-records-pi-handled";
import { receiptTime, reconnectLosses } from "./host-records-pi-receipt";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { waitingMail } from "./host-records-pi-startup";
import { stopTellsTheTruth } from "./host-records-pi-stop";
import { legacyTakeover, newOldNew } from "./host-records-pi-upgrade";
import { chaos, copies } from "./host-records-tester";
import { roleMessage } from "./host-records-role";

export type PiSchedule = Schedule & { readonly host: "pi" };
type Run = (scenarios: PiScenarios, dir: string) => Promise<void>;

const table: readonly (Omit<PiSchedule, "host"> & { readonly run?: Run })[] = [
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
  { case: "handled", name: "burst-admission", placement: ["local"], run: burstNextStep },
  { case: "handled", name: "over-20000-records", placement: ["local"], run: manyRecords },
  { case: "handled", name: "source-collisions", placement: ["local"] },
  { case: "handled", name: "two-routes", placement: ["local"], run: twoRoutes },
  { case: "handled", name: "later-attempts", placement: ["local"], run: laterAttempts },
  { case: "handled", name: "nats-restore", placement: ["local"], run: streamRestored },
  { case: "handled", name: "outage-line", placement: ["local"] },
  {
    case: "handled",
    name: "tester-chaos",
    placement: ["local"],
    run: async (scenarios, dir) => {
      const host = scenarios.pi(dir);
      await host.start();
      const probe = scenarios.probe(host);
      probe.topic = `notifications.team.host-records-chaos-${crypto.randomUUID()}`;
      await scenarios.follow(host, probe.topic);
      await chaos(probe, 9, ["session", "topic", "steer", "aside"]);
    },
  },
  {
    case: "handled",
    name: "tester-copies",
    placement: ["local"],
    run: async (scenarios, dir) => {
      const host = scenarios.pi(dir);
      await host.start();
      const watched = scenarios.relay.watchTurns(host.id);
      try {
        await copies(scenarios.probe(host), async () => {
          const { busy } = await scenarios.busyTurn(host);
          return () => scenarios.model.release(busy);
        });
      } finally {
        watched();
      }
    },
  },
  { case: "outage", name: "before-admission", placement: ["local"] },
  { case: "outage", name: "after-exposure", placement: ["local"] },
  { case: "outage", name: "database-stall", placement: ["local"], run: modelWaitsForLine },
  {
    case: "upgrade",
    name: "legacy-takeover",
    placement: ["local"],
    base: true,
    run: legacyTakeover,
  },
  { case: "follows", name: "restart-backlog", placement: ["local", "pod"] },
  { case: "follows", name: "new-session", placement: ["local", "pod"] },
  { case: "follows", name: "session-switch", placement: ["local", "pod"], run: sessionSwitch },
  {
    case: "follows",
    name: "listener-only-topic",
    placement: ["local", "pod"],
    run: listenerOnlyTopic,
  },
  { case: "follows", name: "role-kept", placement: ["local", "pod"], run: roleKept },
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
  { case: "stop", name: "stop-not-known-retry", placement: ["local"], run: stopTellsTheTruth },
  { case: "expiry", name: "two-losses-quiet-control", placement: ["local"] },
  { case: "expiry", name: "reconnect-losses", placement: ["local"], run: reconnectLosses },
  { case: "expiry", name: "unread-losses", placement: ["local"] },
  { case: "receipt-time", name: "requested-save", placement: ["local", "pod"], run: receiptTime },
  { case: "event-restore", name: "database-restore", placement: ["local"] },
  { case: "rollback", name: "new-old-new", placement: ["pod"], run: newOldNew },
];

export const piSchedules: readonly PiSchedule[] = table.map(({ case: group, name, placement }) => ({
  host: "pi",
  case: group,
  name,
  placement,
}));
export const ownPiSchedules: Readonly<Record<string, Run | undefined>> = Object.fromEntries(
  table.map((row) => [`${row.case}/${row.name}`, row.run])
);
