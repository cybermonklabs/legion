import { describe, expect, spyOn, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { DEFAULT_HEARTBEAT_MS } from "@legion/envoy-client/envoy-settings";
import { relayPosition } from "@legion/envoy-client/host/saved-follows";
import {
  mockScheduledFileSystem,
  mockScheduledTimers,
  type Scheduler,
  VIRTUAL_EPOCH,
} from "@legion/envoy-client/test/harness-scheduler";
import {
  type Arrival,
  createListenerModel,
  type ListenerModel,
} from "@legion/envoy-client/test/listener-model";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { EnvoyModule } from "../test/envoy-module";
import { useExtensionHarness } from "../test/extension-harness";
import {
  act,
  acted,
  booted,
  dispatchRemoval,
  mail,
  opened,
  type PiHost,
  type SimProcesses,
  savedIn,
  takeDueTimers,
  takeFrame,
  useSimProcesses,
} from "../test/process-scope";
import { recordEntry } from "../test/stored-records";

mockScheduledFileSystem();
mockScheduledTimers();
const entry: EnvoyModule = await import("./envoy.ts?harness-rows");

useExtensionHarness();

const scratch = temporaryDirectories("harness-rows");

const removes =
  (topic: string) =>
  ({ op, topics }: Arrival): boolean =>
    op === "unsubscribe" && topics.includes(topic);

const registered = (listener: ListenerModel, sessionID: string, topic: string): boolean =>
  listener.row(sessionID)?.topics.includes(topic) ?? false;

const savedFollowing = (sessionID: string, topics: readonly string[]) =>
  recordEntry(sessionID, "follow-change", { operation: "replace", topics });

async function onItsClock<T>(
  scheduler: Scheduler,
  { process }: PiHost,
  what: string,
  pending: Promise<T>
): Promise<T> {
  return await scheduler.drive(
    `${process.name}'s ${what}`,
    pending,
    (choice) =>
      choice.kind === "advance" || (choice.kind === "timer" && choice.process === process.name)
  );
}

async function failedUnfollow(
  { scheduler }: SimProcesses,
  listener: ListenerModel,
  host: PiHost,
  topic: string
): Promise<string> {
  const failing = listener.holdNext(removes(topic), "before-apply");
  const { pending } = await act(scheduler, host, "unfollow", () =>
    host.tool("envoy_unsubscribe", { topics: [topic] })
  );
  await failing.reached;
  failing.fail(400);
  const { details } = await scheduler.settled("the failed unfollow", pending);
  return String(details.registration_error ?? "");
}

describe("what a Pi session follows, at the listener and across a restart", () => {
  const BASE = "notifications.dispatch.issue.INFRA-41";
  const WILDCARD = `${BASE}.>`;

  const staleWildcardRemoval = async (
    processes: SimProcesses,
    listener: ListenerModel,
    sessionID: string,
    entries: unknown[]
  ): Promise<PiHost> => {
    const { scheduler } = processes;
    const followedAt = VIRTUAL_EPOCH + 1_000 - 10 * 60_000;
    entries.push(
      savedFollowing(sessionID, [BASE, WILDCARD]),
      recordEntry(
        sessionID,
        "relay-position",
        relayPosition({ follows: { [BASE]: followedAt, [WILDCARD]: followedAt } })
      )
    );
    listener.seedRow(sessionID, [`notifications.agent.${sessionID}`, BASE, WILDCARD]);
    const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries,
    });
    await acted(scheduler, host, "unfollow-base", () =>
      host.tool("envoy_unsubscribe", { topics: [BASE] })
    );
    await acted(scheduler, host, "follow-base", () =>
      host.tool("envoy_subscribe", { topics: [BASE] })
    );
    await scheduler.inject("p1:stale-removal", () =>
      dispatchRemoval(host, "rows-stale-wildcard", 9, followedAt + 60_000, [WILDCARD])
    );
    await takeFrame(scheduler, host);
    return host;
  };

  test("a Dispatch removal of a wildcard, stored before its base topic was followed again, removes only the wildcard, here and at the listener", async () => {
    const sessionID = "ses_rows_stale_wildcard";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 43 });
    const { scheduler } = processes;
    const host = await staleWildcardRemoval(processes, listener, sessionID, []);
    try {
      const followed = await scheduler.settled("p1's followed topics", host.followed());

      expect({
        followed: [BASE, WILDCARD].map((topic) => followed.includes(topic)),
        registered: [BASE, WILDCARD].map((topic) => registered(listener, sessionID, topic)),
      }).toEqual({ followed: [true, false], registered: [true, false] });
    } finally {
      await scheduler.settled("p1's shutdown", host.shutdown());
    }
  });

  test("a person's removal that is older than a restored follow leaves it, where the listener's row holds the topic in both spellings", async () => {
    const sessionID = "ses_rows_restored_in_both_spellings";
    const legacy = "notifications.dispatch.issue.INFRA-77";
    const qualified = "notifications.dispatch.issue.INFRA.INFRA-77";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 301 });
    const { scheduler } = processes;
    const followedAt = VIRTUAL_EPOCH - 10 * 60_000;
    listener.seedRow(sessionID, [`notifications.agent.${sessionID}`, legacy, qualified]);
    const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries: [
        savedFollowing(sessionID, [legacy]),
        recordEntry(
          sessionID,
          "relay-position",
          relayPosition({ follows: { [legacy]: followedAt } })
        ),
      ],
    });
    try {
      await scheduler.inject("p1:removal", () =>
        dispatchRemoval(host, "rows-older-removal", 9, followedAt - 60_000, [legacy])
      );
      await takeFrame(scheduler, host);
      await scheduler.settle();
      const followed = await scheduler.settled("p1's followed topics", host.followed());
      const held = (topics: readonly string[] = []) =>
        topics.some((topic) => topic === legacy || topic === qualified);

      expect({ followed: held(followed), row: held(listener.row(sessionID)?.topics) }).toEqual({
        followed: true,
        row: true,
      });
    } finally {
      await scheduler.settled("p1's shutdown", host.shutdown());
    }
  });

  test("a crash while the listener holds a Dispatch removal of a wildcard, stored before its base topic was followed again, leaves the base followed after the restart", async () => {
    const sessionID = "ses_rows_stale_wildcard_crash";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 43 });
    const { scheduler } = processes;
    scheduler.hold(removes(WILDCARD), "before-apply");
    const entries: unknown[] = [];
    const host = await staleWildcardRemoval(processes, listener, sessionID, entries);
    const heldAtTheCrash = listener.log().some((call) => removes(WILDCARD)(call) && call.held);
    processes.kill(host.process);
    const { host: restarted, started } = await booted(
      processes,
      processes.start("p2", { offset: 2_000 }),
      { sessionID, entries }
    );
    try {
      await scheduler.drive("p2's session start", started, ({ id }) =>
        /^call:p2:\d+:release$/.test(id)
      );
      const followed = await scheduler.settled("p2's followed topics", restarted.followed());

      expect(heldAtTheCrash).toBeTrue();
      expect({
        followed: [BASE, WILDCARD].map((topic) => followed.includes(topic)),
        registered: [BASE, WILDCARD].map((topic) => registered(listener, sessionID, topic)),
      }).toEqual({ followed: [true, false], registered: [true, false] });
    } finally {
      await scheduler.settled("p2's shutdown", restarted.shutdown());
    }
  });

  test("a topic followed again after its unfollow failed stays followed after a restart, though the registration of that follow was cut off", async () => {
    const sessionID = "ses_rows_followed_again";
    const topic = "notifications.team.rows-followed-again";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 48 });
    const { scheduler } = processes;
    const entries: unknown[] = [];
    const first = await opened(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries,
    });
    await acted(scheduler, first, "follow", () =>
      first.tool("envoy_subscribe", { topics: [topic] })
    );
    const failed = await failedUnfollow(processes, listener, first, topic);
    const cutOff = listener.holdNext(
      ({ op, topics }) => op === "subscribe" && topics.includes(topic),
      "before-apply"
    );
    await act(scheduler, first, "follow-again", () =>
      first.tool("envoy_subscribe", { topics: [topic] })
    );
    await cutOff.reached;
    cutOff.drop();
    await scheduler.settle();
    const beforeTheStop = await scheduler.settled("p1's followed topics", first.followed());
    await onItsClock(scheduler, first, "stop", first.shutdown());
    const second = await opened(processes, processes.start("p2", { offset: 2_000 }), {
      sessionID,
      entries,
    });
    try {
      const followed = await scheduler.settled("p2's followed topics", second.followed());

      expect({ failed, followed: beforeTheStop.includes(topic) }).toEqual({
        failed: expect.stringContaining("failed this call with status 400"),
        followed: true,
      });
      expect({
        followed: followed.includes(topic),
        registered: registered(listener, sessionID, topic),
      }).toEqual({ followed: true, registered: true });
    } finally {
      await scheduler.settled("p2's shutdown", second.shutdown());
    }
  });

  test("an unfollow that failed is sent again by the process that restarts after a crash, so the listener's row loses the topic", async () => {
    const sessionID = "ses_rows_owed_at_restart";
    const topic = "notifications.team.rows-owed-at-restart";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 49 });
    const { scheduler } = processes;
    const entries: unknown[] = [];
    const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries,
    });
    await acted(scheduler, host, "follow", () => host.tool("envoy_subscribe", { topics: [topic] }));
    const failed = await failedUnfollow(processes, listener, host, topic);
    const registeredAtTheCrash = registered(listener, sessionID, topic);
    processes.kill(host.process);
    const restarted = await opened(processes, processes.start("p2", { offset: 2_000 }), {
      sessionID,
      entries,
    });
    try {
      const followed = await scheduler.settled("p2's followed topics", restarted.followed());

      expect({ failed, registeredAtTheCrash }).toEqual({
        failed: expect.stringContaining("failed this call with status 400"),
        registeredAtTheCrash: true,
      });
      expect({
        followed: followed.includes(topic),
        registered: registered(listener, sessionID, topic),
      }).toEqual({ followed: false, registered: false });
    } finally {
      await scheduler.settled("p2's shutdown", restarted.shutdown());
    }
  });

  test("a topic that the user unfollows while its wildcard stays followed stays gone, here and at the listener, before and after a restart", async () => {
    const sessionID = "ses_rows_wildcard_only";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 50 });
    const { scheduler } = processes;
    const entries: unknown[] = [];
    const seen = (topics: readonly string[] = []) =>
      topics.filter((topic) => topic === BASE || topic === WILDCARD);
    const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries,
    });
    await acted(scheduler, host, "follow", () =>
      host.tool("envoy_subscribe", { topics: [WILDCARD] })
    );
    await acted(scheduler, host, "unfollow-base", () =>
      host.tool("envoy_unsubscribe", { topics: [BASE] })
    );
    await scheduler.advance(DEFAULT_HEARTBEAT_MS);
    await takeDueTimers(scheduler, "p1");
    const beforeTheRestart = {
      followed: seen(await scheduler.settled("p1's followed topics", host.followed())),
      registered: seen(listener.row(sessionID)?.topics),
    };
    await onItsClock(scheduler, host, "stop", host.shutdown());
    const restarted = await opened(processes, processes.start("p2", { offset: 2_000 }), {
      sessionID,
      entries,
    });
    try {
      const afterTheRestart = {
        followed: seen(await scheduler.settled("p2's followed topics", restarted.followed())),
        registered: seen(listener.row(sessionID)?.topics),
      };

      expect({ beforeTheRestart, afterTheRestart }).toEqual({
        beforeTheRestart: { followed: [WILDCARD], registered: [WILDCARD] },
        afterTheRestart: { followed: [WILDCARD], registered: [WILDCARD] },
      });
    } finally {
      await scheduler.settled("p2's shutdown", restarted.shutdown());
    }
  });

  test("an unfollow of a Dispatch topic in one spelling ends a follow in the other one, here and at the listener", async () => {
    const sessionID = "ses_rows_two_spellings";
    const qualified = "notifications.dispatch.issue.INFRA.INFRA-41";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 51 });
    const { scheduler } = processes;
    const seen = (topics: readonly string[] = []) =>
      topics.filter((topic) => topic === BASE || topic === qualified);
    const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries: [],
    });
    try {
      await acted(scheduler, host, "follow", () =>
        host.tool("envoy_subscribe", { topics: [BASE, qualified] })
      );
      await acted(scheduler, host, "unfollow", () =>
        host.tool("envoy_unsubscribe", { topics: [qualified] })
      );
      await scheduler.advance(DEFAULT_HEARTBEAT_MS);
      await takeDueTimers(scheduler, "p1");

      expect({
        followed: seen(await scheduler.settled("p1's followed topics", host.followed())),
        registered: seen(listener.row(sessionID)?.topics),
      }).toEqual({ followed: [], registered: [] });
    } finally {
      await scheduler.settled("p1's shutdown", host.shutdown());
    }
  });

  test("a follow that the listener applies after the user unfollowed the topic does not put the topic back on the listener's row", async () => {
    const sessionID = "ses_rows_late_follow";
    const topic = "notifications.team.rows-late-follow";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 53 });
    const { scheduler } = processes;
    const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries: [],
    });
    const held = listener.holdNext(
      ({ op, topics }) => op === "subscribe" && topics.includes(topic),
      "before-apply"
    );
    try {
      const { pending: following } = await act(scheduler, host, "follow", () =>
        host.tool("envoy_subscribe", { topics: [topic] })
      );
      await held.reached;
      const { pending: removing } = await act(scheduler, host, "unfollow", () =>
        host.tool("envoy_unsubscribe", { topics: [topic] })
      );
      held.release();
      await scheduler.settled("p1's calls", Promise.all([following, removing]));
      await scheduler.advance(DEFAULT_HEARTBEAT_MS);
      await takeDueTimers(scheduler, "p1");
      const followed = await scheduler.settled("p1's followed topics", host.followed());

      expect({
        followed: followed.includes(topic),
        registered: registered(listener, sessionID, topic),
      }).toEqual({ followed: false, registered: false });
    } finally {
      await scheduler.settled("p1's shutdown", host.shutdown());
    }
  });

  test("a topic followed again while two unfollows of it are open stays followed, here and at the listener", async () => {
    const sessionID = "ses_rows_two_unfollows";
    const topic = "notifications.team.rows-two-unfollows";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 55 });
    const { scheduler } = processes;
    const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries: [],
    });
    const unfollow = () => host.tool("envoy_unsubscribe", { topics: [topic] });
    const held = listener.holdNext(removes(topic), "before-apply");
    try {
      await acted(scheduler, host, "follow", () =>
        host.tool("envoy_subscribe", { topics: [topic] })
      );
      const { pending: first } = await act(scheduler, host, "unfollow", unfollow);
      await held.reached;
      const { pending: second } = await act(scheduler, host, "unfollow-again", unfollow);
      const { pending: following } = await act(scheduler, host, "follow-again", () =>
        host.tool("envoy_subscribe", { topics: [topic] })
      );
      held.release();
      await scheduler.settled("p1's calls", Promise.all([first, second, following]));
      await scheduler.advance(DEFAULT_HEARTBEAT_MS);
      await takeDueTimers(scheduler, "p1");
      const followed = await scheduler.settled("p1's followed topics", host.followed());

      expect({
        followed: followed.includes(topic),
        registered: registered(listener, sessionID, topic),
      }).toEqual({ followed: true, registered: true });
    } finally {
      await scheduler.settled("p1's shutdown", host.shutdown());
    }
  });

  test("a follow that still waits behind another one does not bring a topic back that was unfollowed after it", async () => {
    const sessionID = "ses_rows_waiting_follow";
    const topic = "notifications.team.rows-waiting-follow";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 71 });
    const { scheduler } = processes;
    const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries: [],
    });
    const follow = () => host.tool("envoy_subscribe", { topics: [topic] });
    const held = listener.holdNext(
      ({ op, topics }) => op === "subscribe" && topics.includes(topic),
      "before-apply"
    );
    try {
      const { pending: first } = await act(scheduler, host, "follow", follow);
      await held.reached;
      const { pending: waiting } = await act(scheduler, host, "follow-again", follow);
      const { pending: removing } = await act(scheduler, host, "unfollow", () =>
        host.tool("envoy_unsubscribe", { topics: [topic] })
      );
      held.release();
      const [, late, removal] = await scheduler.settled(
        "p1's calls",
        Promise.all([first, waiting, removing])
      );
      await scheduler.advance(DEFAULT_HEARTBEAT_MS);
      await takeDueTimers(scheduler, "p1");
      const followed = await scheduler.settled("p1's followed topics", host.followed());

      expect({ late: late.details, removal: removal.details }).toEqual({
        late: { added: [], already: [], warnings: [expect.stringContaining(topic)] },
        removal: { removed: [topic] },
      });
      expect({
        followed: followed.includes(topic),
        registered: registered(listener, sessionID, topic),
      }).toEqual({ followed: false, registered: false });
    } finally {
      await scheduler.settled("p1's shutdown", host.shutdown());
    }
  });

  test("an unfollow that is answered while a second one of the same topic waits leaves no debt in the records", async () => {
    const sessionID = "ses_rows_settled_debt";
    const topic = "notifications.team.rows-settled-debt";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 72 });
    const { scheduler } = processes;
    const entries: unknown[] = [];
    const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries,
    });
    const unfollow = () => host.tool("envoy_unsubscribe", { topics: [topic] });
    try {
      await acted(scheduler, host, "follow", () =>
        host.tool("envoy_subscribe", { topics: [topic] })
      );
      const held = listener.holdNext(removes(topic), "before-apply");
      const { pending: first } = await act(scheduler, host, "unfollow", unfollow);
      await held.reached;
      const owed = savedIn(entries).state?.unfollowed;
      const { pending: second } = await act(scheduler, host, "unfollow-again", unfollow);
      held.release();
      await scheduler.settled("p1's calls", Promise.all([first, second]));

      expect({ owed, after: savedIn(entries).state?.unfollowed }).toEqual({
        owed: [topic],
        after: undefined,
      });
    } finally {
      await scheduler.settled("p1's shutdown", host.shutdown());
    }
  });

  test("an unfollow whose answer came only after the session was left is asked for again at the return, so its debt ends though the row no longer has the topic", async () => {
    const sessionID = "ses_rows_answer_away";
    const topic = "notifications.team.rows-answer-away";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 74 });
    const { scheduler } = processes;
    const entries: unknown[] = [];
    const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries,
    });
    try {
      await acted(scheduler, host, "follow", () =>
        host.tool("envoy_subscribe", { topics: [topic] })
      );
      const unanswered = listener.holdNext(removes(topic), "after-apply");
      const { pending: removing } = await act(scheduler, host, "unfollow", () =>
        host.tool("envoy_unsubscribe", { topics: [topic] })
      );
      await unanswered.reached;
      const { pending: leaving } = await act(scheduler, host, "leave", () =>
        host.visit(`${sessionID}_b`, "new")
      );
      await onItsClock(scheduler, host, "leave", leaving);
      const owed = savedIn(entries).state?.unfollowed;
      unanswered.release();
      await scheduler.settled("the unfollow", removing);
      await acted(scheduler, host, "return", () => host.visit(sessionID, "resume"));
      await scheduler.advance(DEFAULT_HEARTBEAT_MS);
      await takeDueTimers(scheduler, "p1");

      expect({ owed, after: savedIn(entries).state?.unfollowed }).toEqual({
        owed: [topic],
        after: undefined,
      });
    } finally {
      await scheduler.settled("p1's shutdown", host.shutdown());
    }
  });

  test("a topic that a killed process's late registration puts back on the row, after the next process took it out, is taken out again at that process's heartbeat", async () => {
    const sessionID = "ses_rows_late_registration";
    const topic = "notifications.team.rows-late-registration";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 75 });
    const { scheduler } = processes;
    const entries: unknown[] = [];
    const first = await opened(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries,
    });
    const follow = () => first.tool("envoy_subscribe", { topics: [topic] });
    await acted(scheduler, first, "follow", follow);
    const late = listener.holdNext(({ op }) => op === "subscribe", "before-apply");
    await act(scheduler, first, "follow-again", follow);
    await late.reached;
    await act(scheduler, first, "unfollow", () =>
      first.tool("envoy_unsubscribe", { topics: [topic] })
    );
    processes.kill(first.process);
    const next = await opened(processes, processes.start("p2", { offset: 2_000 }), {
      sessionID,
      entries,
    });
    const onTheRow = [registered(listener, sessionID, topic)];
    late.release();
    await scheduler.settle();
    onTheRow.push(registered(listener, sessionID, topic));
    try {
      await scheduler.advance(DEFAULT_HEARTBEAT_MS);
      await takeDueTimers(scheduler, "p2");
      onTheRow.push(registered(listener, sessionID, topic));
      const followed = await scheduler.settled("p2's followed topics", next.followed());

      expect({ onTheRow, followed: followed.includes(topic) }).toEqual({
        onTheRow: [false, true, false],
        followed: false,
      });
    } finally {
      await scheduler.settled("p2's shutdown", next.shutdown());
    }
  });

  test("a follow made while the unfollow before it has no answer starts anew, so a message stored between the two does not reach the agent", async () => {
    const sessionID = "ses_rows_anew";
    const topic = "notifications.team.rows-anew";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 73 });
    const { scheduler } = processes;
    const entries: unknown[] = [];
    const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries,
    });
    try {
      await acted(scheduler, host, "follow", () =>
        host.tool("envoy_subscribe", { topics: [topic] })
      );
      const unanswered = listener.holdNext(removes(topic), "after-apply");
      const { pending: removing } = await act(scheduler, host, "unfollow", () =>
        host.tool("envoy_unsubscribe", { topics: [topic] })
      );
      await unanswered.reached;
      const between = host.process.now();
      await scheduler.advance(4_000);
      const followedAt = host.process.now();
      const { pending: following } = await act(scheduler, host, "follow-again", () =>
        host.tool("envoy_subscribe", { topics: [topic] })
      );
      unanswered.release();
      await scheduler.settled("p1's calls", Promise.all([removing, following]));
      mail(host, "rows-anew-between", 1, between, topic);
      await takeFrame(scheduler, host);
      mail(host, "rows-anew-after", 2, followedAt, topic);
      await takeFrame(scheduler, host);
      const shown = (label: string): boolean =>
        host.fixture.deliveries.some((delivery) => JSON.stringify(delivery).includes(label));

      expect({
        saved: (savedIn(entries).position?.follows[topic] ?? 0) >= followedAt,
        between: shown("rows-anew-between"),
        after: shown("rows-anew-after"),
      }).toEqual({ saved: true, between: false, after: true });
    } finally {
      await scheduler.settled("p1's shutdown", host.shutdown());
    }
  });

  test("an unfollow made while the session opens is saved before its call, so a crash does not forget it", async () => {
    const sessionID = "ses_rows_opening";
    const topic = "notifications.team.rows-opening";
    const listener = createListenerModel();
    listener.seedRow(sessionID, [`notifications.agent.${sessionID}`, topic]);
    const processes = useSimProcesses(listener, entry, { seed: 45 });
    const { scheduler } = processes;
    const opening = listener.holdNext(({ op }) => op === "read", "before-apply");
    scheduler.hold(
      (arrival) => arrival.process === "p1" && removes(topic)(arrival),
      "before-apply"
    );
    const entries: unknown[] = [savedFollowing(sessionID, [topic])];
    const { host } = await booted(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries,
      controller: true,
    });
    await opening.reached;
    await act(scheduler, host, "unfollow", () =>
      host.tool("envoy_unsubscribe", { topics: [topic] })
    );
    const saved = savedIn(entries).state?.unfollowed?.includes(topic) ?? false;
    processes.kill(host.process);
    const restarted = await opened(processes, processes.start("p2", { offset: 2_000 }), {
      sessionID,
      entries,
      controller: true,
    });
    try {
      const followed = await scheduler.settled("p2's followed topics", restarted.followed());

      expect({
        saved,
        followed: followed.includes(topic),
        registered: registered(listener, sessionID, topic),
      }).toEqual({ saved: true, followed: false, registered: false });
    } finally {
      await scheduler.settled("p2's shutdown", restarted.shutdown());
    }
  });

  test("an unfollow that the listener applies after the client gave it up and the topic was followed again takes the topic off the row only until the next heartbeat", async () => {
    const sessionID = "ses_rows_late_unfollow";
    const topic = "notifications.team.rows-late-unfollow";
    const listener = createListenerModel({ age: "older" });
    const processes = useSimProcesses(listener, entry, { seed: 56 });
    const { scheduler } = processes;
    let toHold = 1;
    scheduler.hold((arrival) => removes(topic)(arrival) && toHold-- > 0, "before-apply");
    const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries: [],
    });
    try {
      await acted(scheduler, host, "follow", () =>
        host.tool("envoy_subscribe", { topics: [topic] })
      );
      const { pending } = await act(scheduler, host, "unfollow", () =>
        host.tool("envoy_unsubscribe", { topics: [topic] })
      );
      const { details } = await onItsClock(scheduler, host, "unfollow", pending);
      await acted(scheduler, host, "follow-again", () =>
        host.tool("envoy_subscribe", { topics: [topic] })
      );
      const onTheRow = [registered(listener, sessionID, topic)];
      const late = scheduler.choices().find(({ id }) => id.endsWith(":release"));
      if (late !== undefined) await scheduler.take(late.id);
      onTheRow.push(registered(listener, sessionID, topic));
      await scheduler.advance(DEFAULT_HEARTBEAT_MS);
      await takeDueTimers(scheduler, "p1");
      onTheRow.push(registered(listener, sessionID, topic));
      const followed = await scheduler.settled("p1's followed topics", host.followed());

      expect({
        removed: details.removed,
        ends: listener
          .log()
          .filter(removes(topic))
          .map(({ end }) => end),
      }).toEqual({ removed: [topic], ends: ["aborted", "answered"] });
      expect({ onTheRow, followed: followed.includes(topic) }).toEqual({
        onTheRow: [true, false, true],
        followed: true,
      });
    } finally {
      await scheduler.settled("p1's shutdown", host.shutdown());
    }
  });

  const mailInsideAFailedRemoval = async (
    sessionID: string,
    prepare: (host: PiHost) => void = () => undefined
  ) => {
    const topic = "notifications.team.rows-mail-inside-removal";
    const label = `${sessionID}-mail`;
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 54 });
    const { scheduler } = processes;
    const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries: [],
    });
    prepare(host);
    try {
      await acted(scheduler, host, "follow", () =>
        host.tool("envoy_subscribe", { topics: [topic] })
      );
      const failing = listener.holdNext(removes(topic), "before-apply");
      const { pending } = await act(scheduler, host, "unfollow", () =>
        host.tool("envoy_unsubscribe", { topics: [topic] })
      );
      await failing.reached;
      const storedAt = host.process.now();
      mail(host, label, 1, storedAt, topic);
      await takeFrame(scheduler, host);
      failing.fail(400);
      const { details } = await scheduler.settled("the failed unfollow", pending);
      mail(host, label, 1, storedAt, topic);
      await takeFrame(scheduler, host);
      return {
        failed: details.registration_error,
        answered: host.process.nats.published.some(
          ({ subject, data }) =>
            subject === `_INBOX.${label}` && (data === "received" || data === "done")
        ),
        shown: host.fixture.deliveries.filter((delivery) =>
          JSON.stringify(delivery).includes(label)
        ).length,
      };
    } finally {
      await scheduler.settled("p1's shutdown", host.shutdown());
    }
  };

  test("a message that arrives while the listener holds an unfollow of its topic reaches the agent exactly once, though the unfollow then fails and the message comes again", async () => {
    expect(await mailInsideAFailedRemoval("ses_rows_mail_inside_removal")).toEqual({
      failed: expect.stringContaining("failed this call with status 400"),
      answered: true,
      shown: 1,
    });
  });

  test("the same message counts as answered and never shown when the host drops what the plugin gives it to show", async () => {
    const dropped: unknown[] = [];
    const seen = await mailInsideAFailedRemoval("ses_rows_mail_dropped", ({ pi }) => {
      spyOn(pi, "sendMessage").mockImplementation((message) => {
        dropped.push(message);
      });
    });

    expect({ ...seen, dropped: dropped.length > 0 }).toEqual({
      failed: expect.stringContaining("failed this call with status 400"),
      answered: true,
      shown: 0,
      dropped: true,
    });
  });
});

describe("a role that a Pi session holds", () => {
  const ROLE = "reviewer";
  const ROLE_TOPIC = `notifications.role.${ROLE}`;

  test("a role whose hand-back failed at a move to another session is handed back at the stop, which frees the claim", async () => {
    const sessionID = "ses_rows_role_hand_back";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 52 });
    const { scheduler } = processes;
    const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries: [],
    });
    await acted(scheduler, host, "claim", () => host.tool("envoy_role_set", { role: ROLE }));
    const holder = listener.roleClaim(ROLE)?.holder;
    const failing = listener.holdNext(removes(ROLE_TOPIC), "before-apply");
    const { pending: visiting } = await act(scheduler, host, "visit", () =>
      host.visit(`${sessionID}_b`, "new")
    );
    await failing.reached;
    failing.fail(400);
    await scheduler.settled("p1's visit", visiting);
    const heldAfterTheMove = listener.roleClaim(ROLE) !== undefined;
    await onItsClock(scheduler, host, "stop", host.shutdown());

    expect({ holder, heldAfterTheMove, afterTheStop: listener.roleClaim(ROLE) }).toEqual({
      holder: sessionID,
      heldAfterTheMove: true,
      afterTheStop: undefined,
    });
  });

  test("a stop frees the role at once, though the listener still holds an unfollow and answers nothing to it", async () => {
    const topic = "notifications.team.rows-stop-behind-unfollow";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 57 });
    const { scheduler } = processes;
    scheduler.hold(removes(topic), "before-apply");
    const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID: "ses_rows_stop_behind_unfollow",
      entries: [],
    });
    await acted(scheduler, host, "follow", () => host.tool("envoy_subscribe", { topics: [topic] }));
    await acted(scheduler, host, "claim", () => host.tool("envoy_role_set", { role: ROLE }));
    const claimed = listener.roleClaim(ROLE) !== undefined;
    await act(scheduler, host, "unfollow", () =>
      host.tool("envoy_unsubscribe", { topics: [topic] })
    );
    const stoppedAt = scheduler.now();
    const { pending: stopping } = await act(scheduler, host, "stop", host.shutdown);
    while (listener.roleClaim(ROLE) !== undefined) {
      const next = scheduler.choices().find(({ kind }) => kind === "timer" || kind === "advance");
      await scheduler.take(next?.id ?? "nothing left that could free the role");
    }
    const freedAfterMs = scheduler.now() - stoppedAt;
    await onItsClock(scheduler, host, "stop", stopping);

    expect({ claimed, freedAfterMs }).toEqual({ claimed: true, freedAfterMs: 0 });
  });

  const leftWithoutAnswer = async (sessionID: string, seed: number, silences: number) => {
    let silent = silences;
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed });
    const { scheduler } = processes;
    scheduler.hold((arrival) => removes(ROLE_TOPIC)(arrival) && silent-- > 0, "before-apply");
    const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries: [],
    });
    await acted(scheduler, host, "claim", () => host.tool("envoy_role_set", { role: ROLE }));
    const { pending: leaving } = await act(scheduler, host, "leave", () =>
      host.visit(`${sessionID}_b`, "new")
    );
    await onItsClock(scheduler, host, "leave", leaving);
    return {
      listener,
      processes,
      host,
      comeBack: () => act(scheduler, host, "return", () => host.visit(sessionID, "resume")),
      roleCalls: () =>
        listener
          .log()
          .filter((arrival) => arrival.op === "claim" || removes(ROLE_TOPIC)(arrival))
          .map(
            ({ process, op, appliedAt, status }) =>
              `${process} ${op === "claim" ? "claim" : "hand-back"} ${appliedAt === undefined ? (status ?? "open") : "applied"}`
          ),
    };
  };

  const letIn = async (scheduler: Scheduler, wanted: number): Promise<number> => {
    const late = scheduler
      .choices()
      .filter(({ id }) => /^call:p1:\d+:release$/.test(id))
      .slice(0, wanted);
    for (const { id } of late) await scheduler.take(id);
    return late.length;
  };

  test("a hand-back that the listener applies after the client gave it up leaves the claim that the same session made since", async () => {
    const sessionID = "ses_rows_late_hand_back";
    const { listener, processes, host, comeBack, roleCalls } = await leftWithoutAnswer(
      sessionID,
      61,
      2
    );
    const { scheduler } = processes;
    const { pending: returning } = await comeBack();
    await onItsClock(scheduler, host, "return", returning);
    const before = roleCalls();
    const cameLate = await letIn(scheduler, 2);

    expect({ before, cameLate, holder: listener.roleClaim(ROLE)?.holder }).toEqual({
      before: [
        "p1 claim applied",
        "p1 hand-back open",
        "p1 hand-back open",
        "p1 hand-back applied",
        "p1 claim applied",
      ],
      cameLate: 2,
      holder: sessionID,
    });
  });

  test("a role whose repeated hand-back gets no answer is not claimed, until the next heartbeat's repeat is answered", async () => {
    const sessionID = "ses_rows_repeat_unanswered";
    const { listener, processes, host, comeBack, roleCalls } = await leftWithoutAnswer(
      sessionID,
      62,
      4
    );
    const { scheduler } = processes;
    const { pending: returning } = await comeBack();
    await onItsClock(scheduler, host, "return", returning);
    const silent = roleCalls();
    await scheduler.advance(DEFAULT_HEARTBEAT_MS);
    await takeDueTimers(scheduler, "p1");

    expect({
      silent,
      afterTheHeartbeat: roleCalls().slice(silent.length),
      holder: listener.roleClaim(ROLE)?.holder,
    }).toEqual({
      silent: ["p1 claim applied", ...Array(4).fill("p1 hand-back open")],
      afterTheHeartbeat: ["p1 hand-back applied", "p1 claim applied"],
      holder: sessionID,
    });
  });

  test("a session that takes the role between the repeated hand-back and the next claim keeps it, also after the late hand-backs and the other one's stop", async () => {
    const sessionID = "ses_rows_role_gap";
    const other = `${sessionID}_other`;
    const { listener, processes, host, comeBack, roleCalls } = await leftWithoutAnswer(
      sessionID,
      63,
      2
    );
    const { scheduler } = processes;
    const claimsAgain = listener.holdNext(({ op }) => op === "claim", "before-apply");
    const { pending: returning } = await comeBack();
    await claimsAgain.reached;
    await opened(processes, processes.start("p2", { offset: 1_000 }), {
      sessionID: other,
      entries: [{ type: "custom", customType: "envoy-role-claim", data: { role: ROLE } }],
    });
    claimsAgain.release();
    await onItsClock(scheduler, host, "return", returning);
    const calls = roleCalls();
    const cameLate = await letIn(scheduler, 2);
    const afterLate = listener.roleClaim(ROLE)?.holder;
    await onItsClock(scheduler, host, "stop", host.shutdown());

    expect({ calls, cameLate, afterLate, afterStop: listener.roleClaim(ROLE)?.holder }).toEqual({
      calls: [
        "p1 claim applied",
        "p1 hand-back open",
        "p1 hand-back open",
        "p1 hand-back applied",
        "p1 claim 409",
        "p2 claim applied",
      ],
      cameLate: 2,
      afterLate: other,
      afterStop: other,
    });
  });

  test("a stop sends a role's hand-back again that is still on its way, so the role is free though the first one never arrives", async () => {
    const sessionID = "ses_rows_stop_in_hand_back";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 64 });
    const { scheduler } = processes;
    const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries: [],
    });
    await acted(scheduler, host, "claim", () => host.tool("envoy_role_set", { role: ROLE }));
    const lost = listener.holdNext(removes(ROLE_TOPIC), "before-apply");
    await act(scheduler, host, "leave", () => host.visit(`${sessionID}_b`, "new"));
    await lost.reached;
    const heldBeforeTheStop = listener.roleClaim(ROLE)?.holder;
    const { pending: stopping } = await act(scheduler, host, "stop", host.shutdown);
    await onItsClock(scheduler, host, "stop", stopping);

    expect({ heldBeforeTheStop, afterTheStop: listener.roleClaim(ROLE) }).toEqual({
      heldBeforeTheStop: sessionID,
      afterTheStop: undefined,
    });
  });
});

describe("a topic that a session and its task subagent both follow", () => {
  test.each([
    [
      "a removal ends the parent's follow from before it, not the subagent's later one",
      "parent",
      1,
    ],
    ["a removal ends the subagent's follow from before it, not the parent's later one", "child", 1],
    ["a second removal of the same minute leaves the subagent's later follow", "parent", 2],
    ["a second removal of the same minute leaves the parent's later follow", "child", 2],
    ["a removal leaves a topic that the subagent asked for again after it", "again", 1],
  ] as const)("%s", async (_, earlier, removals) => {
    const sessionID = `ses_rows_${earlier}_first_${removals}`;
    const topic = "notifications.dispatch.issue.INFRA-93";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 83 });
    const { scheduler } = processes;
    const process = processes.start("p1", { offset: 1_000 });
    const sessionFile = join(scratch(), `2026-09-23T00-00-00-000Z_${sessionID}.jsonl`);
    const childDirectory = sessionFile.slice(0, -".jsonl".length);
    const childFile = join(childDirectory, "Scout.jsonl");
    mkdirSync(childDirectory);
    writeFileSync(sessionFile, "");
    writeFileSync(childFile, "");
    const entries: unknown[] = [];
    const parent = await processes.boot(process, { sessionID, sessionFile, entries });
    const child = await processes.boot(process, {
      sessionID: `${sessionID}_child`,
      sessionFile: childFile,
      entries: [],
    });
    const did = async (host: PiHost, what: string, work: () => Promise<unknown>) => {
      const { pending } = await act(scheduler, host, what, work);
      await onItsClock(scheduler, host, what, pending);
    };
    const first = earlier === "parent" ? parent : child;
    const second = earlier === "child" ? parent : child;
    const follow = (host: PiHost) => host.tool("envoy_subscribe", { topics: [topic] });
    const shownTo = ({ fixture }: PiHost, label: string) =>
      fixture.deliveries.some((delivery) => JSON.stringify(delivery).includes(label));
    try {
      await did(parent, "start", () => parent.handle("session_start"));
      await did(child, "child-start", () => child.handle("session_start"));
      await did(first, "follow", () => follow(first));
      expect(
        registered(listener, sessionID, topic),
        "setup: the first follow is on the row"
      ).toBeTrue();
      await scheduler.advance(60_000);
      const askedAt = process.now();
      await scheduler.advance(60_000);
      await did(second, "second-follow", () => follow(second));
      for (let removal = 1; removal <= removals; removal += 1) {
        await scheduler.inject(`p1:removal-${removal}`, () =>
          dispatchRemoval(parent, `rows-removal-${removal}`, 8 + removal, askedAt, [topic])
        );
        await takeFrame(scheduler, parent);
      }
      await scheduler.advance(DEFAULT_HEARTBEAT_MS);
      await takeDueTimers(scheduler, "p1");
      mail(parent, "rows-mail-after", 20, process.now(), topic);
      await takeFrame(scheduler, parent);
      await scheduler.settle();

      expect({
        parentSaved: savedIn(entries).state?.topics.includes(topic),
        parentShown: shownTo(parent, "rows-mail-after"),
        childShown: shownTo(child, "rows-mail-after"),
        registered: registered(listener, sessionID, topic),
      }).toEqual({
        parentSaved: earlier === "child",
        parentShown: earlier === "child",
        childShown: earlier !== "child",
        registered: true,
      });
    } finally {
      await scheduler.settled("the child's shutdown", child.shutdown());
      await scheduler.settled("the parent's shutdown", parent.shutdown());
    }
  });
});
