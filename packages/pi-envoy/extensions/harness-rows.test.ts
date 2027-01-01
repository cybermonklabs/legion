import { describe, expect, spyOn, test } from "bun:test";
import { mkdirSync, readFileSync, renameSync, rmdirSync, utimesSync, writeFileSync } from "node:fs";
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
import { claimEnvoyRole, subscribeLegionNotice } from "@legion/pi-shared/role-claim-bridge";
import { restoreEnvironment } from "@legion/test-fixtures/environment";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { BORROWED_FOLLOWS_ENTRY } from "../src/borrowed-follows";
import { RecordLoopSlice } from "../src/host-records";
import type { EnvoyModule } from "../test/envoy-module";
import { rowLogSink, useExtensionHarness } from "../test/extension-harness";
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
  savedListsIn,
  takeDueTimers,
  takeEveryFrame,
  takeFrame,
  useSimProcesses,
} from "../test/process-scope";
import { recordEntry } from "../test/stored-records";

mockScheduledFileSystem();
mockScheduledTimers();
const entry: EnvoyModule = await import("./envoy.ts?harness-rows");

useExtensionHarness();
restoreEnvironment(["ENVOY_ROLE_TOPICS", "ENVOY_ASKED_FILE"]);

const scratch = temporaryDirectories("harness-rows");

const removes =
  (topic: string) =>
  ({ op, topics }: Arrival): boolean =>
    op === "unsubscribe" && topics.includes(topic);

const registered = (listener: ListenerModel, sessionID: string, topic: string): boolean =>
  listener.row(sessionID)?.topics.includes(topic) ?? false;

const savedFollowing = (sessionID: string, topics: readonly string[]) =>
  recordEntry(sessionID, "follow-change", { operation: "replace", topics });

const seenOf = async (
  { scheduler }: SimProcesses,
  listener: ListenerModel,
  host: PiHost,
  entries: readonly unknown[],
  topics: readonly string[]
) => {
  await scheduler.advance(DEFAULT_HEARTBEAT_MS);
  await takeDueTimers(scheduler, host.process.name);
  const followed = await scheduler.settled("the followed topics", host.followed());
  const sessionID = host.context.sessionManager.getSessionId();
  const saved = savedIn(entries).state?.topics ?? [];
  return Object.fromEntries(
    topics.map((topic) => [
      topic,
      [followed.includes(topic), registered(listener, sessionID, topic), saved.includes(topic)],
    ])
  );
};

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

async function followedBefore(
  scheduler: Scheduler,
  listener: ListenerModel,
  host: PiHost,
  topics: readonly string[]
): Promise<number> {
  const [first] = topics;
  const follow = (named: readonly string[]) => () =>
    host.tool("envoy_subscribe", { topics: named });
  const calls: Promise<unknown>[] = [];
  const held =
    first === undefined || topics.length === 1
      ? undefined
      : listener.holdNext(
          (arrival) => arrival.op === "subscribe" && arrival.topics.includes(first),
          "before-apply"
        );
  if (first !== undefined && held !== undefined) {
    calls.push((await act(scheduler, host, "open-follow", follow([first]))).pending);
    await scheduler.settled("the open follow", held.reached);
  }
  calls.push((await act(scheduler, host, "follow-again", follow(topics))).pending);
  await scheduler.advance(3_000);
  const at = host.process.now();
  await scheduler.advance(3_000);
  held?.release();
  await scheduler.settled("the follows", Promise.all(calls));
  return at;
}

describe("a follow made while the process is on its way through another session", () => {
  test("it is the other session's: that session follows the topic, and the first one does not", async () => {
    const sessionID = "ses_rows_away";
    const away = `${sessionID}_away`;
    const topic = "notifications.github.acme.widgets.issue.95.>";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 83 });
    const { scheduler } = processes;
    const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries: [],
    });
    const reading = listener.holdNext(({ op }) => op === "read", "before-apply");
    try {
      const { pending: visiting } = await act(scheduler, host, "visit", async () => {
        await host.visit(away, "new");
        await host.visit(sessionID, "resume");
      });
      const arrival = await reading.reached;
      const madeIn = host.session();
      const { pending: following } = await act(scheduler, host, "follow", () =>
        host.tool("envoy_subscribe", { topics: [topic] })
      );
      reading.release();
      const { details } = await scheduler.settled("the follow", following);
      const atTheFollow = registered(listener, away, topic);
      await scheduler.settled("the visit", visiting);
      await scheduler.advance(DEFAULT_HEARTBEAT_MS);
      await takeDueTimers(scheduler, "p1");
      const followed = await scheduler.settled("the followed topics", host.followed());

      expect({
        heldFor: arrival.session,
        madeIn,
        answer: details.added,
        atTheFollow,
        backIn: host.session(),
        followedBack: followed.includes(topic),
        rows: {
          away: registered(listener, away, topic),
          first: registered(listener, sessionID, topic),
        },
      }).toEqual({
        heldFor: away,
        madeIn: away,
        answer: expect.arrayContaining([topic]),
        atTheFollow: true,
        backIn: sessionID,
        followedBack: false,
        rows: { away: true, first: false },
      });
    } finally {
      await scheduler.settled("p1's shutdown", host.shutdown());
    }
  });
});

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
        late: { added: [], already: [], refused: [], warnings: [expect.stringContaining(topic)] },
        removal: { removed: [topic], kept: [] },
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

  test.each([
    ["still runs", false],
    ["is killed", true],
  ])(
    "a topic that one process left and another one followed again stays on the row through two heartbeats of the first, where the other one %s",
    async (_end, isKilled) => {
      const sessionID = "ses_rows_followed_elsewhere";
      const topic = "notifications.team.rows-followed-elsewhere";
      const listener = createListenerModel();
      const processes = useSimProcesses(listener, entry, { seed: 91 });
      const { scheduler } = processes;
      const entries: unknown[] = [];
      const first = await opened(processes, processes.start("p1", { offset: 1_000 }), {
        sessionID,
        entries,
      });
      const follow = (host: PiHost) =>
        acted(scheduler, host, "follow", () => host.tool("envoy_subscribe", { topics: [topic] }));
      await follow(first);
      const second = await opened(processes, processes.start("p2", { offset: 2_000 }), {
        sessionID,
        entries,
      });
      await acted(scheduler, first, "unfollow", () =>
        first.tool("envoy_unsubscribe", { topics: [topic] })
      );
      const onTheRow = [registered(listener, sessionID, topic)];
      await follow(second);
      onTheRow.push(registered(listener, sessionID, topic));
      if (isKilled) processes.kill(second.process);
      try {
        for (let beat = 0; beat < 2; beat += 1) {
          await scheduler.advance(DEFAULT_HEARTBEAT_MS);
          await takeDueTimers(scheduler, "p1");
          onTheRow.push(registered(listener, sessionID, topic));
        }

        expect(onTheRow).toEqual([false, true, true, true]);
      } finally {
        await scheduler.settled("p1's shutdown", first.shutdown());
        if (!isKilled) await scheduler.settled("p2's shutdown", second.shutdown());
      }
    }
  );

  test.each([
    ["the agent unsubscribes its wide form through the other one", "stays", false, true],
    ["a person removes its wide form through the other one", "stays", true, true],
    ["the agent unsubscribes both of its forms through the other one", "ends", false, false],
  ])(
    "a topic that one process was asked for by its name, where %s, %s for the next start",
    async (_what, _end, isRemoval, stays) => {
      const sessionID = "ses_rows_named_elsewhere";
      const topic = "notifications.dispatch.issue.INFRA-92";
      const wide = `${topic}.>`;
      const listener = createListenerModel();
      const processes = useSimProcesses(listener, entry, { seed: 92 });
      const { scheduler } = processes;
      const entries: unknown[] = [];
      const open = (name: string) =>
        opened(processes, processes.start(name, { offset: 1_000 }), { sessionID, entries });
      const ask = (host: PiHost, tool: string, topics: readonly string[]) =>
        acted(scheduler, host, `${tool} ${topics}`, () => host.tool(tool, { topics }));
      const first = await open("p1");
      await ask(first, "envoy_subscribe", [wide]);
      const second = await open("p2");
      await ask(second, "envoy_subscribe", [topic]);
      await scheduler.advance(10_000);
      if (isRemoval) {
        await scheduler.inject("p1:removal", () =>
          dispatchRemoval(first, "rows-named-elsewhere", 9, first.process.now(), [wide])
        );
        await takeEveryFrame(scheduler, first);
        await scheduler.settle();
      } else await ask(first, "envoy_unsubscribe", stays ? [wide] : [wide, topic]);
      for (const { process } of [first, second]) {
        await scheduler.settle();
        processes.kill(process);
      }
      await scheduler.settle();
      const third = await open("p3");
      try {
        const followed = await scheduler.settled("p3's followed topics", third.followed());
        const saved = savedIn(entries);
        expect({
          saved: [topic, wide].filter((each) => saved.state?.topics.includes(each)),
          owed: saved.state?.unfollowed,
          followed: [topic, wide].filter((each) => followed.includes(each)),
          row: [topic, wide].filter((each) => registered(listener, sessionID, each)),
        }).toEqual({
          saved: stays ? [topic] : [],
          owed: undefined,
          followed: stays ? [topic] : [],
          row: stays ? [topic] : [],
        });
      } finally {
        await scheduler.settled("p3's shutdown", third.shutdown());
      }
    }
  );

  test("a topic that a person took off through one process and another one followed again before it was killed stays on the row, and the first sends no second unsubscribe", async () => {
    const sessionID = "ses_rows_followed_after_removal";
    const topic = "notifications.dispatch.issue.INFRA-93";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 93 });
    const { scheduler } = processes;
    const saved = { sessionID, entries: [] };
    const follower = await opened(processes, processes.start("p1", { offset: 1_000 }), saved);
    const follow = (label: string) =>
      acted(scheduler, follower, label, () =>
        follower.tool("envoy_subscribe", { topics: [topic] })
      );
    await follow("follow");
    const remover = await opened(processes, processes.start("p2", { offset: 2_000 }), saved);
    try {
      await scheduler.inject("p2:removal", () =>
        dispatchRemoval(remover, "rows-followed-after-removal", 9, remover.process.now(), [topic])
      );
      await takeEveryFrame(scheduler, remover);
      await scheduler.settle();
      const onTheRow = [registered(listener, sessionID, topic)];
      await follow("follow-again");
      onTheRow.push(registered(listener, sessionID, topic));
      processes.kill(follower.process);
      for (let beat = 0; beat < 2; beat += 1) {
        await scheduler.advance(DEFAULT_HEARTBEAT_MS);
        await takeDueTimers(scheduler, "p2");
        onTheRow.push(registered(listener, sessionID, topic));
      }

      expect({
        onTheRow,
        unsubscribes: listener.log().filter(({ op }) => op === "unsubscribe").length,
      }).toEqual({ onTheRow: [false, true, true, true], unsubscribes: 1 });
    } finally {
      await scheduler.settled("p2's shutdown", remover.shutdown());
    }
  });

  describe("a removal by Dispatch that comes late, while one of two processes is asked again for a topic that both follow", () => {
    const FIRST = 0;
    const SECOND = 1;
    const removedLate = async (
      wasAskedFirst: boolean,
      reaches: readonly number[],
      reachesNextStart = false
    ) => {
      const sessionID = `ses_rows_late_${wasAskedFirst}_${reaches.join("_")}`;
      const topic = "notifications.dispatch.issue.INFRA-94";
      const label = `${sessionID}-mail`;
      const listener = createListenerModel();
      const processes = useSimProcesses(listener, entry, { seed: 94 });
      const { scheduler } = processes;
      const entries: unknown[] = [];
      const saved = { sessionID, entries };
      const follow = (host: PiHost) =>
        acted(scheduler, host, "follow", () => host.tool("envoy_subscribe", { topics: [topic] }));
      const first = await opened(processes, processes.start("p1", { offset: 1_000 }), saved);
      await follow(first);
      const second = await opened(processes, processes.start("p2", { offset: 2_000 }), saved);
      const hosts = [first, second];
      await scheduler.advance(10_000);
      if (wasAskedFirst) await follow(second);
      await scheduler.advance(10_000);
      const removedAt = first.process.now();
      await scheduler.advance(10_000);
      if (!wasAskedFirst) await follow(second);
      await scheduler.advance(10_000);
      const remove = async (host: PiHost) => {
        await scheduler.inject(`${host.process.name}:removal`, () =>
          dispatchRemoval(host, "rows-late-removal", 9, removedAt, [topic])
        );
        await takeEveryFrame(scheduler, host);
        await scheduler.settle();
      };
      for (const each of reaches) await remove(hosts[each] as PiHost);
      for (const { process } of hosts) {
        await scheduler.settle();
        processes.kill(process);
      }
      const third = await opened(processes, processes.start("p3", { offset: 1_000 }), saved);
      try {
        if (reachesNextStart) await remove(third);
        const seen = await seenOf(processes, listener, third, entries, [topic]);
        mail(third, label, 10, third.process.now(), topic);
        await takeEveryFrame(scheduler, third);
        const shown = third.fixture.deliveries.filter((delivery) =>
          JSON.stringify(delivery).includes(label)
        ).length;
        return { seen: seen[topic], shown };
      } finally {
        await scheduler.settled("p3's shutdown", third.shutdown());
      }
    };
    const ORDERS = [
      ["the other one and then this one", [FIRST, SECOND]],
      ["this one and then the other one", [SECOND, FIRST]],
      ["the other one alone", [FIRST]],
    ] as const;

    test.each(ORDERS)(
      "leaves the topic at the next start where it was asked for before that, and reaches %s",
      async (_, reaches) => {
        expect(await removedLate(false, reaches)).toEqual({ seen: [true, true, true], shown: 1 });
      }
    );

    test.each(ORDERS)(
      "ends the topic at the next start where it was asked for after that, and reaches %s",
      async (_, reaches) => {
        expect(await removedLate(true, reaches)).toEqual({ seen: [false, false, false], shown: 0 });
      }
    );

    test.each([
      ["leaves the topic where it was asked for before that", false, [true, true, true], 1],
      ["ends the topic where it was asked for after that", true, [false, false, false], 0],
    ] as const)("%s, and reaches only the next start", async (_, wasAskedFirst, seen, shown) => {
      expect(await removedLate(wasAskedFirst, [], true)).toEqual({ seen: [...seen], shown });
    });
  });

  test("a topic that the lost first try of a follow puts back on the row, after its second try was answered and the topic was unfollowed, is taken out again", async () => {
    const sessionID = "ses_rows_lost_try";
    const topic = "notifications.team.rows-lost-try";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 92 });
    const { scheduler } = processes;
    const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries: [],
    });
    const firstTry = listener.holdNext(
      ({ op, topics }) => op === "subscribe" && topics.includes(topic),
      "before-apply"
    );
    try {
      const { pending } = await act(scheduler, host, "follow", () =>
        host.tool("envoy_subscribe", { topics: [topic] })
      );
      const { topics } = await firstTry.reached;
      firstTry.drop();
      const { details } = await onItsClock(scheduler, host, "follow", pending);
      await acted(scheduler, host, "unfollow", () =>
        host.tool("envoy_unsubscribe", { topics: [topic] })
      );
      const onTheRow = [registered(listener, sessionID, topic)];
      await listener.fetchFor("p1")("http://listener/v1/interests/subscribe", {
        method: "POST",
        body: JSON.stringify({ session_id: sessionID, topics }),
      });
      onTheRow.push(registered(listener, sessionID, topic));
      await scheduler.advance(DEFAULT_HEARTBEAT_MS);
      await takeDueTimers(scheduler, "p1");
      onTheRow.push(registered(listener, sessionID, topic));

      expect({ added: details.added, onTheRow }).toEqual({
        added: [topic],
        onTheRow: [false, true, false],
      });
    } finally {
      await scheduler.settled("p1's shutdown", host.shutdown());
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

  test.each([
    ["a switch", "is accepted", "session_before_switch", undefined],
    ["a branch", "is accepted", "session_before_branch", undefined],
    ["a switch", "fails until the next heartbeat", "session_before_switch", 400],
    ["a branch", "fails until the next heartbeat", "session_before_branch", 400],
  ] as const)(
    "a topic whose follow is on its way when another extension cancels %s stays followed after a restart, where its registration %s",
    async (_move, _registration, event, status) => {
      const sessionID = `ses_rows_${event}_${status ?? 200}`;
      const saved = "notifications.team.rows-saved";
      const topic = "notifications.team.rows-cancelled-move";
      const listener = createListenerModel();
      const processes = useSimProcesses(listener, entry, { seed: 74 });
      const { scheduler } = processes;
      const entries: unknown[] = [];
      const first = await opened(processes, processes.start("p1", { offset: 1_000 }), {
        sessionID,
        entries,
      });
      await acted(scheduler, first, "follow", () =>
        first.tool("envoy_subscribe", { topics: [saved] })
      );
      const held = listener.holdNext(
        ({ op, topics }) => op === "subscribe" && topics.includes(topic),
        "before-apply"
      );
      const { pending: following } = await act(scheduler, first, "follow-second", () =>
        first.tool("envoy_subscribe", { topics: [topic] })
      );
      await held.reached;
      await acted(scheduler, first, "cancelled-move", () =>
        first.handle(event, { reason: "resume" })
      );
      if (status === undefined) held.release();
      else held.fail(status);
      const { details } = await scheduler.settled("p1's follow", following);
      if (status !== undefined) {
        await scheduler.advance(DEFAULT_HEARTBEAT_MS);
        await takeDueTimers(scheduler, "p1");
      }
      const beforeTheStop = await scheduler.settled("p1's followed topics", first.followed());
      expect(details.added, "setup: the tool's answer names the topic as followed").toEqual([
        topic,
      ]);
      expect(beforeTheStop, "setup: the session follows the topic before the stop").toContain(
        topic
      );
      expect(savedIn(entries).state?.rowTaken, "setup: the saved list has its mark").toBeTrue();
      expect(
        listener.row(sessionID)?.topics,
        "setup: the listener's row holds the topic before the stop"
      ).toContain(topic);
      await onItsClock(scheduler, first, "stop", first.shutdown());
      const second = await opened(processes, processes.start("p2", { offset: 2_000 }), {
        sessionID,
        entries,
      });
      try {
        const followed = await scheduler.settled("p2's followed topics", second.followed());

        expect({
          followed: followed.includes(topic),
          registered: registered(listener, sessionID, topic),
        }).toEqual({ followed: true, registered: true });
      } finally {
        await scheduler.settled("p2's shutdown", second.shutdown());
      }
    }
  );
});

describe("a follow of a topic that the process follows already", () => {
  const TOPIC = "notifications.dispatch.issue.INFRA.INFRA-80";
  const follow = (host: PiHost) => host.tool("envoy_subscribe", { topics: [TOPIC] });

  test("it is saved after another process of the session left the topic, so the next start keeps the topic and the time of its first follow", async () => {
    const sessionID = "ses_rows_second_process";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 161 });
    const { scheduler } = processes;
    const entries: unknown[] = [];
    const saved = { sessionID, entries };
    const first = await opened(processes, processes.start("p1", { offset: 1_000 }), saved);
    const removalAt = first.process.now();
    await scheduler.advance(60_000);
    const followedAt = first.process.now();
    await acted(scheduler, first, "follow", () => follow(first));
    const second = await opened(processes, processes.start("p2", { offset: 1_000 }), saved);
    await scheduler.advance(60_000);
    await acted(scheduler, first, "unfollow", () =>
      first.tool("envoy_unsubscribe", { topics: [TOPIC] })
    );
    const left = savedIn(entries).state?.topics.includes(TOPIC);
    await scheduler.advance(60_000);
    await acted(scheduler, second, "follow-again", () => follow(second));
    await scheduler.settle();
    const { state, position } = savedIn(entries);
    await scheduler.settled("p1's shutdown", first.shutdown());
    processes.kill(second.process);
    const third = await opened(processes, processes.start("p3", { offset: 1_000 }), saved);
    const seen = async () => ({
      followed: (await scheduler.settled("p3's followed topics", third.followed())).includes(TOPIC),
      row: registered(listener, sessionID, TOPIC),
    });
    try {
      const atStart = await seen();
      await scheduler.inject("p3:removal", () =>
        dispatchRemoval(third, "rows-second-process", 9, removalAt, [TOPIC])
      );
      await takeEveryFrame(scheduler, third);
      await scheduler.settle();

      expect({
        left,
        saved: [state?.topics.includes(TOPIC), state?.unfollowed, position?.follows[TOPIC]],
        atStart,
        afterOlderRemoval: await seen(),
      }).toEqual({
        left: false,
        saved: [true, undefined, followedAt],
        atStart: { followed: true, row: true },
        afterOlderRemoval: { followed: true, row: true },
      });
    } finally {
      await scheduler.settled("p3's shutdown", third.shutdown());
    }
  });

  test("an unfollow that comes between the two saves of a subscribe with a new topic stays saved, also where the listener refuses it", async () => {
    const sessionID = "ses_rows_between_saves";
    const added = "notifications.team.rows-between-saves";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 97 });
    const { scheduler } = processes;
    const entries: unknown[] = [];
    const saved = { sessionID, entries };
    const first = await opened(processes, processes.start("p1", { offset: 1_000 }), saved);
    await acted(scheduler, first, "follow", () => follow(first));
    const refusing = listener.holdNext(removes(TOPIC), "before-apply");
    const { pending } = await act(scheduler, first, "calls", () =>
      Promise.all([
        first.tool("envoy_subscribe", { topics: [TOPIC, added] }),
        first.tool("envoy_unsubscribe", { topics: [TOPIC] }),
      ])
    );
    await refusing.reached;
    refusing.fail(400);
    const [, removal] = await scheduler.settled("p1's calls", pending);
    await scheduler.settled("p1's shutdown", first.shutdown());
    const { state } = savedIn(entries);
    const second = await opened(processes, processes.start("p2", { offset: 2_000 }), saved);
    try {
      const followed = await scheduler.settled("the followed topics", second.followed());
      expect({
        refused: String(removal.details.registration_error).includes("400"),
        saved: [TOPIC, added].map((topic) => state?.topics.includes(topic)),
        owed: state?.unfollowed?.includes(TOPIC),
        followed: [TOPIC, added].map((topic) => followed.includes(topic)),
        row: [TOPIC, added].map((topic) => registered(listener, sessionID, topic)),
      }).toEqual({
        refused: true,
        saved: [false, true],
        owed: true,
        followed: [false, true],
        row: [false, true],
      });
    } finally {
      await scheduler.settled("p2's shutdown", second.shutdown());
    }
  });

  test("it leaves the saved follows and their times as they were, also after a restart", async () => {
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 162 });
    const { scheduler } = processes;
    const entries: unknown[] = [];
    const saved = { sessionID: "ses_rows_held_follow", entries };
    const host = await opened(processes, processes.start("p1", { offset: 1_000 }), saved);
    const kept = () => {
      const { state, position } = savedIn(entries);
      return {
        topics: state?.topics.toSorted(),
        owed: state?.unfollowed,
        times: position?.follows,
      };
    };
    await acted(scheduler, host, "follow", () => follow(host));
    const first = kept();
    await scheduler.advance(60_000);
    await acted(scheduler, host, "follow-again", () => follow(host));
    await scheduler.settle();
    const repeated = kept();
    processes.kill(host.process);
    const next = await opened(processes, processes.start("p2", { offset: 1_000 }), saved);
    try {
      await scheduler.settle();
      expect({ repeated, restarted: kept() }).toEqual({ repeated: first, restarted: first });
    } finally {
      await scheduler.settled("p2's shutdown", next.shutdown());
    }
  });

  test.each(["kill", "shutdown"] as const)(
    "it keeps the time of a topic that a role left behind, so the role's older mail is shown after a restart by %s",
    async (end) => {
      const sessionID = `ses_rows_repeat_beside_an_ended_role_${end}`;
      const bound = "notifications.team.rows-bound-to-a-role";
      const label = "rows-ended-role-mail";
      process.env.ENVOY_ROLE_TOPICS = JSON.stringify({ reviewer: [bound] });
      const listener = createListenerModel();
      const processes = useSimProcesses(listener, entry, { seed: 221 });
      const { scheduler } = processes;
      const entries: unknown[] = [];
      const saved = { sessionID, entries };
      const first = await opened(processes, processes.start("p1", { offset: 1_000 }), saved);
      const claim = (role: string) => () => first.tool("envoy_role_set", { role });
      await acted(scheduler, first, "claim", claim("reviewer"));
      await acted(scheduler, first, "follow", () => follow(first));
      await scheduler.advance(20_000);
      const sentAt = first.process.now();
      await scheduler.advance(20_000);
      await acted(scheduler, first, "move", claim("other"));
      await scheduler.advance(5_000);
      await acted(scheduler, first, "follow-again", () => follow(first));
      await scheduler.settle();
      const { position } = savedIn(entries);
      if (end === "kill") processes.kill(first.process);
      else await scheduler.settled("p1's shutdown", first.shutdown());
      await scheduler.advance(20_000);
      const next = await opened(processes, processes.start("p2", { offset: 1_000 }), saved);
      try {
        await scheduler.settle();
        mail(next, label, 1, sentAt, bound);
        await takeFrame(scheduler, next);
        await scheduler.settle();

        expect({
          followedAt: position?.follows[bound],
          endedAt: position?.ended?.[bound],
          shown: next.fixture.deliveries.filter((delivery) =>
            JSON.stringify(delivery).includes(label)
          ).length,
        }).toEqual({ followedAt: expect.any(Number), endedAt: expect.any(Number), shown: 1 });
      } finally {
        await scheduler.settled("p2's shutdown", next.shutdown());
      }
    }
  );

  test("a role's topic is not saved as a follow, and its older mail that comes after the repeat is shown once", async () => {
    const sessionID = "ses_rows_repeated_role";
    const topic = "notifications.role.rows-repeated";
    const label = "rows-repeated-role-mail";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 163 });
    const { scheduler } = processes;
    const entries: unknown[] = [];
    const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries,
    });
    const repeat = () => host.tool("envoy_subscribe", { topics: [topic] });
    try {
      await acted(scheduler, host, "follow", repeat);
      await scheduler.advance(60_000);
      const before = savedListsIn(entries).length;
      const sentAt = host.process.now();
      await scheduler.advance(10_000);
      await acted(scheduler, host, "follow-again", repeat);
      await scheduler.settle();
      const { state } = savedIn(entries);
      mail(host, label, 1, sentAt, topic);
      await takeFrame(scheduler, host);
      await scheduler.settle();

      expect({
        followed: (await scheduler.settled("p1's topics", host.followed())).includes(topic),
        written: savedListsIn(entries).length - before,
        saved: state?.topics.includes(topic) ?? false,
        shown: host.fixture.deliveries.filter((delivery) =>
          JSON.stringify(delivery).includes(label)
        ).length,
      }).toEqual({ followed: true, written: 0, saved: false, shown: 1 });
    } finally {
      await scheduler.settled("p1's shutdown", host.shutdown());
    }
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

  const claimingOn = (scheduler: Scheduler, host: PiHost) => {
    let claims = 0;
    return async (role: string): Promise<boolean> => {
      claims += 1;
      const { pending } = await act(scheduler, host, `claim-${claims}`, () =>
        host.tool("envoy_role_set", { role })
      );
      const isClaimed = pending.then(
        ({ isError }) => isError !== true,
        () => false
      );
      return await onItsClock(scheduler, host, `claim of ${role}`, isClaimed);
    };
  };

  const unsubscribeLate = (listener: ListenerModel, body: string) =>
    listener.fetchFor("late")("http://listener/v1/interests/unsubscribe", { method: "POST", body });

  test.each(["moves to another role", "stops"] as const)(
    "a role is free once the session %s, though the last claim of it landed without an answer",
    async (end) => {
      const sessionID = `ses_rows_unanswered_claim_${end.length}`;
      const listener = createListenerModel();
      const processes = useSimProcesses(listener, entry, { seed: 501 });
      const { scheduler } = processes;
      const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
        sessionID,
        entries: [],
      });
      const claim = claimingOn(scheduler, host);
      const beat = async (): Promise<void> => {
        await scheduler.advance(DEFAULT_HEARTBEAT_MS);
        await takeDueTimers(scheduler, "p1");
      };
      expect(await claim(ROLE)).toBe(true);
      await unsubscribeLate(
        listener,
        JSON.stringify({
          session_id: sessionID,
          client_instance_id: listener.roleClaim(ROLE)?.clientInstanceID,
          topics: [ROLE_TOPIC],
        })
      );
      expect(listener.roleClaim(ROLE)).toBeUndefined();

      let isLosing = true;
      let lost = 0;
      listener.holdEvery(
        ({ op }) => op === "claim",
        "after-apply",
        (hold) => {
          if (!isLosing) return hold.release();
          lost += 1;
          hold.drop();
        }
      );
      for (let each = 0; each < 3 && lost === 0; each += 1) await beat();
      await scheduler.advance(30_000);
      await takeDueTimers(scheduler, "p1");
      isLosing = false;
      await beat();
      await beat();
      const again = listener.roleClaim(ROLE)?.holder;

      if (end === "stops") await onItsClock(scheduler, host, "shutdown", host.shutdown());
      else expect(await claim("writer")).toBe(true);
      await scheduler.settle();
      const left = listener.roleClaim(ROLE)?.holder;
      if (end !== "stops") await onItsClock(scheduler, host, "shutdown", host.shutdown());

      expect({ isLost: lost > 0, again, left }).toEqual({
        isLost: true,
        again: sessionID,
        left: undefined,
      });
    }
  );

  test.each([
    ["a 408", 408],
    ["a 429 after a try without an answer", 429],
    ["a 503", 503],
  ] as const)(
    "a role that the session took back stays its own when the old hand-back lands late, where the repeat of that hand-back ended with %s",
    async (_, status) => {
      const sessionID = `ses_rows_repeat_${status}`;
      const model = createListenerModel();
      const handBacks: string[] = [];
      const listener: ListenerModel = {
        ...model,
        fetchFor: (process) => {
          const inner = model.fetchFor(process);
          return Object.assign(
            (...[input, init]: Parameters<typeof fetch>) => {
              const body = typeof init?.body === "string" ? init.body : "";
              if (String(input).endsWith("/unsubscribe") && body.includes("notifications.role.")) {
                handBacks.push(body);
              }
              return inner(input, init);
            },
            { preconnect: fetch.preconnect }
          );
        },
      };
      const processes = useSimProcesses(listener, entry, { seed: 502 });
      const { scheduler } = processes;
      const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
        sessionID,
        entries: [],
      });
      const claim = claimingOn(scheduler, host);
      let answer: "none" | "status" | "real" = "none";
      let tries = 0;
      listener.holdEvery(
        ({ op, topics }) =>
          op === "unsubscribe" && topics.some((topic) => topic.startsWith("notifications.role.")),
        "before-apply",
        (hold) => {
          if (answer === "real") return hold.release();
          tries += 1;
          if (answer === "none" || (status === 429 && tries === 1)) return hold.drop();
          hold.fail(status);
        }
      );
      try {
        expect(await claim(ROLE)).toBe(true);
        expect(await claim("writer")).toBe(true);
        await scheduler.settle();
        const old = handBacks.length;
        answer = "status";
        tries = 0;
        const isClaimedWhileOpen = await claim(ROLE);
        const open = handBacks.slice();
        for (const body of open) await unsubscribeLate(listener, body);
        answer = "real";
        if (!isClaimedWhileOpen) expect(await claim(ROLE)).toBe(true);
        for (const body of open) await unsubscribeLate(listener, body);

        expect({
          hadHandBack: old > 0,
          hadRepeat: open.length > old,
          isClaimedWhileOpen,
          holder: listener.roleClaim(ROLE)?.holder,
        }).toEqual({
          hadHandBack: true,
          hadRepeat: true,
          isClaimedWhileOpen: false,
          holder: sessionID,
        });
      } finally {
        answer = "real";
        await onItsClock(scheduler, host, "shutdown", host.shutdown());
      }
    }
  );
});

describe("a follow that waits for its turn, and a topic that the agent asked for by its own name", () => {
  const FIRST = "notifications.team.rows-first";
  const TOPIC = "notifications.team.rows-named";
  const WIDE = `${TOPIC}.>`;

  const subscribe = (
    scheduler: Scheduler,
    host: PiHost,
    which: string,
    topics: readonly string[]
  ) => act(scheduler, host, `${which}-follow`, () => host.tool("envoy_subscribe", { topics }));

  const STAYS = [true, true, true];
  const GONE = [false, false, false];

  test.each([
    ["no request of a person came between them", "none"],
    ["a person's request between them ended the topic", "one"],
    ["a person ended the topic between them, and an older request arrives while it waits", "older"],
    ["a person ended the topic between them, and two older requests arrive while it waits", "two"],
  ] as const)(
    "a follow that waits behind an open follow of the same topic stays where %s",
    async (_what, requests) => {
      const sessionID = `ses_rows_request_${requests}`;
      const topic = "notifications.dispatch.issue.INFRA-77";
      const listener = createListenerModel();
      const processes = useSimProcesses(listener, entry, { seed: 91 });
      const { scheduler } = processes;
      const entries: unknown[] = [];
      const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
        sessionID,
        entries,
      });
      const request = async (label: string, seq: number, storedAt: number): Promise<void> => {
        await scheduler.inject(`p1:${label}`, () =>
          dispatchRemoval(host, `rows-${label}`, seq, storedAt, [topic])
        );
        await takeFrame(scheduler, host);
      };
      const held = listener.holdNext(
        ({ op, topics }) => op === "subscribe" && topics.includes(topic),
        "before-apply"
      );
      try {
        const { pending: first } = await subscribe(scheduler, host, "first", [topic]);
        await held.reached;
        await scheduler.advance(500);
        const between = host.process.now();
        if (requests !== "none") await request("request", 9, between);
        const isSaved = savedIn(entries).state?.topics.includes(topic) ?? false;
        await scheduler.advance(3_000);
        const { pending: second } = await subscribe(scheduler, host, "second", [topic]);
        for (let sent = 0; sent < { none: 0, one: 0, older: 1, two: 2 }[requests]; sent += 1) {
          await request(`older-request-${sent}`, 10 + sent, between + 100);
        }
        held.release();
        const [, late] = await scheduler.settled("p1's calls", Promise.all([first, second]));

        expect(isSaved, "setup: the first request ends the topic").toBe(requests === "none");
        expect(late.details.warnings).toEqual([expect.stringContaining("is the old form of")]);
        expect(await seenOf(processes, listener, host, entries, [topic])).toEqual({
          [topic]: STAYS,
        });
      } finally {
        await scheduler.settled("p1's shutdown", host.shutdown());
      }
    }
  );

  test("an unfollow of the wide form leaves a topic whose own follow still waits behind another one", async () => {
    const sessionID = "ses_rows_named_waiting";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 101 });
    const { scheduler } = processes;
    const entries: unknown[] = [];
    const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries,
    });
    const held = listener.holdNext(
      ({ op, topics }) => op === "subscribe" && topics.includes(WIDE),
      "before-apply"
    );
    try {
      const { pending: wide } = await subscribe(scheduler, host, "first", [WIDE]);
      await held.reached;
      const { pending: named } = await subscribe(scheduler, host, "second", [TOPIC]);
      const { pending: removing } = await act(scheduler, host, "unfollow-wide", () =>
        host.tool("envoy_unsubscribe", { topics: [WIDE] })
      );
      held.release();
      const [, late, removal] = await scheduler.settled(
        "p1's calls",
        Promise.all([wide, named, removing])
      );

      expect({ warnings: late.details.warnings, removal: removal.details }).toEqual({
        warnings: [],
        removal: { removed: [WIDE], kept: [] },
      });
      expect(await seenOf(processes, listener, host, entries, [TOPIC, WIDE])).toEqual({
        [TOPIC]: STAYS,
        [WIDE]: GONE,
      });
    } finally {
      await scheduler.settled("p1's shutdown", host.shutdown());
    }
  });

  const ISSUE = "notifications.dispatch.issue.INFRA.INFRA-81";
  const AGENTS_UNFOLLOW = "the agent's unfollow of the wide form";

  test.each(
    [
      ["a person's request", ISSUE],
      ["a person's request of the wide form", `${ISSUE}.>`],
      [AGENTS_UNFOLLOW, `${ISSUE}.>`],
    ].flatMap(([what, held]) =>
      (
        [
          "is stopped",
          "goes with its session",
          "goes with its session as it registers",
          "goes at the stop",
          "dies with the process",
          "runs",
        ] as const
      ).map((end) => [what, end, held] as [string, typeof end, string])
    )
  )(
    "%s ends a topic, though a newer follow of it waits, which then %s",
    async (what, end, held) => {
      const sessionID = `ses_rows_relied_${what.length}_${end.length}`;
      const listener = createListenerModel();
      const processes = useSimProcesses(listener, entry, { seed: 171 });
      const { scheduler } = processes;
      const entries: unknown[] = [];
      const saved = { sessionID, entries };
      let host = await opened(processes, processes.start("p1", { offset: 1_000 }), saved);
      try {
        await acted(scheduler, host, "follow", () =>
          host.tool("envoy_subscribe", { topics: [held] })
        );
        let opening = listener.holdNext(
          ({ op, topics }) => op === "subscribe" && topics.includes(FIRST),
          "before-apply"
        );
        const { pending: first } = await subscribe(scheduler, host, "first", [FIRST]);
        await opening.reached;
        const askedAt = host.process.now();
        await scheduler.advance(3_000);
        const stop = new AbortController();
        const { pending: newer } = await act(scheduler, host, "newer-follow", () =>
          host.tool("envoy_subscribe", { topics: [FIRST, ISSUE] }, stop.signal)
        );
        let unfollowing: Promise<unknown> | undefined;
        if (what === AGENTS_UNFOLLOW) {
          ({ pending: unfollowing } = await act(scheduler, host, "unfollow", () =>
            host.tool("envoy_unsubscribe", { topics: [held] })
          ));
        } else {
          await scheduler.inject("p1:request", () =>
            dispatchRemoval(host, "rows-relied", 9, askedAt, [held])
          );
          await takeFrame(scheduler, host);
        }
        const followed = await scheduler.settled("the followed topics", host.followed());
        if (end === "is stopped") stop.abort(new Error("stopped by the person"));
        if (end === "goes with its session as it registers") {
          const registering = listener.holdNext(
            ({ op, topics }) => op === "subscribe" && topics.includes(FIRST),
            "before-apply"
          );
          opening.release();
          await scheduler.settled("the newer follow's registration", registering.reached);
          opening = registering;
        }
        const move = () => host.visit(`${sessionID}_other`, "new");
        const leave = {
          "goes with its session": move,
          "goes with its session as it registers": move,
          "goes at the stop": host.shutdown,
          "dies with the process": undefined,
          "is stopped": undefined,
          runs: undefined,
        }[end];
        const leaving = leave && (await act(scheduler, host, "leave", leave)).pending;
        let added: unknown;
        if (end === "dies with the process") processes.kill(host.process);
        else {
          opening.release();
          await scheduler.settled("p1's calls", Promise.allSettled([first, unfollowing, leaving]));
          ({ added } = (await scheduler.settled("the newer follow", newer)).details);
        }
        if (leave === move) {
          await acted(scheduler, host, "return", () => host.visit(sessionID, "resume"));
        }
        if (end === "goes at the stop" || end === "dies with the process") {
          host = await opened(processes, processes.start("p2", { offset: 2_000 }), saved);
        }
        const after = await seenOf(processes, listener, host, entries, [ISSUE, `${ISSUE}.>`]);

        expect({
          whileItWaits: followed.includes(ISSUE),
          added,
          after,
        }).toEqual({
          whileItWaits: what === AGENTS_UNFOLLOW,
          added: {
            "is stopped": undefined,
            "goes with its session": [],
            "goes with its session as it registers": [],
            "goes at the stop": undefined,
            "dies with the process": undefined,
            runs: what === AGENTS_UNFOLLOW ? [] : [ISSUE],
          }[end],
          after: { [ISSUE]: end === "runs" ? STAYS : GONE, [`${ISSUE}.>`]: GONE },
        });
      } finally {
        await scheduler.settled("the last shutdown", host.shutdown());
      }
    }
  );

  test("a topic left to a follow that waits in one session stays followed in the session that the process goes back to", async () => {
    const sessionID = "ses_rows_left_elsewhere";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 173 });
    const { scheduler } = processes;
    const entries: unknown[] = [];
    const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries,
    });
    try {
      await acted(scheduler, host, "follow", () =>
        host.tool("envoy_subscribe", { topics: [ISSUE] })
      );
      await acted(scheduler, host, "leave", () => host.visit(`${sessionID}_other`, "new"));
      await acted(scheduler, host, "follow-there", () =>
        host.tool("envoy_subscribe", { topics: [`${ISSUE}.>`] })
      );
      const opening = listener.holdNext(
        ({ op, topics }) => op === "subscribe" && topics.includes(FIRST),
        "before-apply"
      );
      const { pending: first } = await subscribe(scheduler, host, "first", [FIRST]);
      await opening.reached;
      const { pending: named } = await subscribe(scheduler, host, "named", [FIRST, ISSUE]);
      const { pending: unfollowing } = await act(scheduler, host, "unfollow", () =>
        host.tool("envoy_unsubscribe", { topics: [`${ISSUE}.>`] })
      );
      const { pending: returning } = await act(scheduler, host, "return", () =>
        host.visit(sessionID, "resume")
      );
      opening.release();
      await onItsClock(
        scheduler,
        host,
        "calls",
        Promise.allSettled([first, named, unfollowing, returning])
      );
      expect(await seenOf(processes, listener, host, entries, [ISSUE])).toEqual({ [ISSUE]: STAYS });
    } finally {
      await onItsClock(scheduler, host, "stop", host.shutdown());
    }
  });

  type WaitingStep = readonly [what: "follow" | "unfollow" | "stop", call: string, topic: string];

  const afterWaiting = async (
    sessionID: string,
    followed: readonly string[],
    steps: readonly WaitingStep[]
  ) => {
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 174 });
    const { scheduler } = processes;
    const entries: unknown[] = [];
    const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries,
    });
    try {
      await acted(scheduler, host, "follow", () =>
        host.tool("envoy_subscribe", { topics: followed })
      );
      const opening = listener.holdNext(
        ({ op, topics }) => op === "subscribe" && topics.includes(FIRST),
        "before-apply"
      );
      const { pending: first } = await subscribe(scheduler, host, "first", [FIRST]);
      await opening.reached;
      const calls: Promise<unknown>[] = [first];
      const stops = new Map<string, AbortController>();
      for (const [at, [what, call, topic]] of steps.entries()) {
        if (what === "stop") {
          stops.get(call)?.abort(new Error("stopped by the person"));
          await scheduler.settle();
          continue;
        }
        const stop = new AbortController();
        stops.set(call, stop);
        const { pending } = await act(scheduler, host, `${what}-${at}`, () =>
          what === "follow"
            ? host.tool("envoy_subscribe", { topics: [FIRST, topic] }, stop.signal)
            : host.tool("envoy_unsubscribe", { topics: [topic] }, stop.signal)
        );
        calls.push(pending);
      }
      opening.release();
      await scheduler.settled("the calls", Promise.allSettled(calls));
      await scheduler.settle();
      return await seenOf(processes, listener, host, entries, [ISSUE, `${ISSUE}.>`]);
    } finally {
      await scheduler.settled("the shutdown", host.shutdown());
    }
  };

  test.each([
    [
      "stays with a wide follow from after that unfollow",
      [
        ["follow", "named", ISSUE],
        ["unfollow", "", `${ISSUE}.>`],
        ["follow", "wide", `${ISSUE}.>`],
        ["stop", "named", ""],
      ],
      STAYS,
    ],
    [
      "stays with the last of two wide follows from after it",
      [
        ["follow", "named", ISSUE],
        ["unfollow", "", `${ISSUE}.>`],
        ["follow", "wide", `${ISSUE}.>`],
        ["follow", "last", `${ISSUE}.>`],
        ["stop", "named", ""],
        ["stop", "wide", ""],
      ],
      STAYS,
    ],
    [
      "ends once a second unfollow came after each wide follow and each one that names it is stopped",
      [
        ["follow", "named", ISSUE],
        ["unfollow", "", `${ISSUE}.>`],
        ["follow", "wide", `${ISSUE}.>`],
        ["follow", "named-again", ISSUE],
        ["stop", "named", ""],
        ["follow", "last", `${ISSUE}.>`],
        ["unfollow", "", `${ISSUE}.>`],
        ["stop", "wide", ""],
        ["stop", "named-again", ""],
      ],
      GONE,
    ],
  ] as const)(
    "a topic that an unfollow of its wide form left to a follow which is stopped then %s",
    async (_what, steps, end) => {
      const seen = await afterWaiting(`ses_rows_heirs_${steps.length}`, [`${ISSUE}.>`], steps);
      expect(seen).toEqual({ [ISSUE]: end, [`${ISSUE}.>`]: end });
    }
  );

  test.each(["refuses", "takes"] as const)(
    "the log names a topic left to a stopped follow only where its removal failed: the listener %s it",
    async (answer) => {
      const sessionID = `ses_rows_cleanup_${answer}`;
      const listener = createListenerModel();
      const processes = useSimProcesses(listener, entry, { seed: 180 });
      const { scheduler } = processes;
      const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
        sessionID,
        entries: [],
      });
      const warnings: unknown[] = [];
      const stopSink = rowLogSink(({ level, message, context }) => {
        if (level === "warn") warnings.push({ message, ...context });
      });
      try {
        await acted(scheduler, host, "follow", () =>
          host.tool("envoy_subscribe", { topics: [`${ISSUE}.>`] })
        );
        const opening = listener.holdNext(
          ({ op, topics }) => op === "subscribe" && topics.includes(FIRST),
          "before-apply"
        );
        const { pending: first } = await subscribe(scheduler, host, "first", [FIRST]);
        await opening.reached;
        const stop = new AbortController();
        const { pending: named } = await act(scheduler, host, "named-follow", () =>
          host.tool("envoy_subscribe", { topics: [FIRST, ISSUE] }, stop.signal)
        );
        const { pending: wide } = await act(scheduler, host, "unfollow-wide", () =>
          host.tool("envoy_unsubscribe", { topics: [`${ISSUE}.>`] })
        );
        listener.holdEvery(removes(ISSUE), "before-apply", (hold) =>
          answer === "refuses" ? hold.fail(400) : hold.release()
        );
        stop.abort(new Error("stopped by the person"));
        await scheduler.settle();
        opening.release();
        await scheduler.settled("the calls", Promise.all([first, named, wide]));
        await scheduler.settle();
        expect(listener.log().filter(removes(ISSUE))).toHaveLength(1);
        expect(warnings).toEqual(
          answer === "takes"
            ? []
            : [
                {
                  message: "envoy: could not take out the topics of a follow that was stopped",
                  topics: [ISSUE, "notifications.dispatch.issue.INFRA-81"],
                  sessionID,
                  error: expect.stringContaining("status 400"),
                },
              ]
        );
      } finally {
        stopSink();
        await scheduler.settled("the shutdown", host.shutdown());
      }
    }
  );

  test("a topic that the agent asked for by name, and unfollowed in a call that waits, ends with the last unfollow of the wide form", async () => {
    const seen = await afterWaiting(
      "ses_rows_unasked",
      [ISSUE, `${ISSUE}.>`],
      [
        ["follow", "", `${ISSUE}.>`],
        ["unfollow", "", `${ISSUE}.>`],
        ["unfollow", "", ISSUE],
        ["follow", "wide", `${ISSUE}.>`],
        ["unfollow", "", `${ISSUE}.>`],
      ]
    );
    expect(seen).toEqual({ [ISSUE]: GONE, [`${ISSUE}.>`]: GONE });
  });

  const OTHER = "notifications.team.rows-other";
  const WIDE_ISSUE = `${ISSUE}.>`;

  type QueuedStep =
    | readonly [what: "follow" | "unfollow", call: string, topics?: readonly string[]]
    | readonly [what: "stop", call: string]
    | readonly [what: "answer"];

  const queuedCalls = async (
    sessionID: string,
    followed: readonly string[],
    isFollowFirst: boolean,
    steps: readonly QueuedStep[]
  ) => {
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 182 });
    const { scheduler } = processes;
    const entries: unknown[] = [];
    const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries,
    });
    const calls = new Map<string, Promise<unknown>>();
    const stops = new Map<string, AbortController>();
    const call = async (
      what: "follow" | "unfollow",
      name: string,
      topics?: readonly string[]
    ): Promise<void> => {
      const stop = new AbortController();
      stops.set(name, stop);
      const { pending } = await act(scheduler, host, name, () =>
        host.tool(
          what === "follow" ? "envoy_subscribe" : "envoy_unsubscribe",
          topics === undefined ? {} : { topics },
          stop.signal
        )
      );
      calls.set(name, pending);
    };
    try {
      await acted(scheduler, host, "follow", () =>
        host.tool("envoy_subscribe", { topics: followed })
      );
      const open = {
        follow: listener.holdNext(
          ({ op, topics }) => op === "subscribe" && topics.includes(FIRST),
          "before-apply"
        ),
        unfollow: listener.holdNext(removes(OTHER), "before-apply"),
      };
      const answers = isFollowFirst ? [open.follow, open.unfollow] : [open.unfollow, open.follow];
      const openings = [
        () => call("follow", "open-follow", [FIRST]),
        () => call("unfollow", "open-unfollow", [OTHER]),
      ];
      for (const opening of isFollowFirst ? openings : openings.reverse()) await opening();
      const answer = async (): Promise<void> => {
        const next = answers.shift();
        if (next === undefined) return;
        await scheduler.settled("the call that the listener holds", next.reached);
        next.release();
        await scheduler.settle();
      };
      const stopped: string[] = [];
      for (const step of steps) {
        await scheduler.advance(1_000);
        if (step[0] === "answer") await answer();
        else if (step[0] === "stop") {
          stopped.push(step[1]);
          stops.get(step[1])?.abort(new Error("stopped by the person"));
          await scheduler.settle();
        } else await call(...step);
      }
      while (answers.length > 0) await answer();
      const told = new Map<string, string>();
      for (const [name, pending] of calls) {
        told.set(name, JSON.stringify(await scheduler.settled(name, pending)));
      }
      await scheduler.settle();
      for (const name of stopped) {
        expect(told.get(name), `setup: ${name} is stopped before its turn`).toInclude(
          "it changed nothing"
        );
      }
      return {
        overtaken: [...told]
          .filter(([, text]) => text.includes("was unsubscribed while this subscribe waited"))
          .map(([name]) => name),
        ...(await seenOf(processes, listener, host, entries, [ISSUE, WIDE_ISSUE])),
      };
    } finally {
      await scheduler.settled("the shutdown", host.shutdown());
    }
  };

  const queuedRow = (
    what: string,
    row: {
      readonly followed?: readonly string[];
      readonly isFollowFirst?: boolean;
      readonly steps: readonly QueuedStep[];
      readonly topic: boolean;
      readonly wide?: boolean;
      readonly overtaken?: readonly string[];
    }
  ) => [what, row] as const;

  test.each([
    ...(
      [
        ["the topic", [OTHER, ISSUE], [FIRST, ISSUE], false],
        ["its wide form", [OTHER, WIDE_ISSUE], [FIRST, WIDE_ISSUE], true],
      ] as const
    ).map(([what, unfollowed, asked, wide]) =>
      queuedRow(`a follow that waits is carried out where a later unfollow of ${what} is stopped`, {
        steps: [
          ["follow", "waits", asked],
          ["unfollow", "stopped", unfollowed],
          ["stop", "stopped"],
        ],
        topic: true,
        wide,
      })
    ),
    queuedRow(
      "a follow that waits is carried out where a later unfollow of everything is stopped",
      {
        steps: [
          ["unfollow", "before", [OTHER, ISSUE]],
          ["follow", "waits", [FIRST, ISSUE]],
          ["unfollow", "stopped"],
          ["stop", "stopped"],
        ],
        topic: true,
      }
    ),
    queuedRow("a later unfollow ends a follow that has its turn first", {
      steps: [
        ["follow", "waits", [FIRST, ISSUE]],
        ["unfollow", "later", [OTHER, ISSUE]],
      ],
      topic: false,
    }),
    queuedRow("a later unfollow that has its turn first ends a follow that waits", {
      steps: [
        ["follow", "waits", [FIRST, ISSUE]],
        ["unfollow", "later", [ISSUE]],
      ],
      topic: false,
      overtaken: ["waits"],
    }),
    queuedRow(
      "a later unfollow of the wide form leaves the topic to a follow that waits and names it",
      {
        followed: [WIDE_ISSUE],
        steps: [
          ["follow", "waits", [FIRST, ISSUE]],
          ["unfollow", "later", [OTHER, WIDE_ISSUE]],
        ],
        topic: true,
      }
    ),
    queuedRow("both forms stay where that unfollow and that follow are stopped", {
      followed: [WIDE_ISSUE],
      steps: [
        ["follow", "waits", [FIRST, ISSUE]],
        ["unfollow", "stopped", [OTHER, WIDE_ISSUE]],
        ["stop", "stopped"],
        ["stop", "waits"],
      ],
      topic: true,
      wide: true,
    }),
    queuedRow("the last unfollow of the wide form ends a topic that was unfollowed before it", {
      followed: [ISSUE],
      steps: [
        ["unfollow", "named", [OTHER, ISSUE]],
        ["follow", "wide", [WIDE_ISSUE]],
        ["answer"],
        ["answer"],
        ["unfollow", "last", [WIDE_ISSUE]],
      ],
      topic: false,
    }),
    queuedRow("the last unfollow of the wide form leaves a topic that was followed by name again", {
      followed: [ISSUE, WIDE_ISSUE],
      steps: [
        ["unfollow", "named", [OTHER, ISSUE]],
        ["follow", "again", [ISSUE]],
        ["answer"],
        ["answer"],
        ["unfollow", "last", [WIDE_ISSUE]],
      ],
      topic: true,
    }),
    ...(["behind it", "after it"] as const).map((when) =>
      queuedRow(
        `a topic whose unfollow is stopped keeps its name for one of the wide form ${when}`,
        {
          followed: [ISSUE, WIDE_ISSUE],
          steps: [
            ["unfollow", "stopped", [OTHER, ISSUE]],
            ...(when === "behind it" ? ([["unfollow", "wide", [WIDE_ISSUE]]] as const) : []),
            ["stop", "stopped"],
            ["answer"],
            ["answer"],
            ...(when === "after it" ? ([["unfollow", "wide", [WIDE_ISSUE]]] as const) : []),
          ],
          topic: true,
        }
      )
    ),
    ...(
      [
        ["a follow carried out before a later unfollow of it is stopped stays", [], "stop"],
        ["a topic followed again before a later unfollow of it is stopped stays", [ISSUE], "stop"],
        ["an unfollow ends a follow from before it that is carried out first", [], "run"],
        ["an unfollow leaves a follow from after it that is carried out first", [], "again"],
      ] as const
    ).map(([what, followed, then]) =>
      queuedRow(what, {
        followed,
        isFollowFirst: true,
        steps: [
          ["follow", "waits", [FIRST, ISSUE]],
          ["unfollow", "later", [OTHER, ISSUE]],
          ["answer"],
          ...(then === "stop" ? ([["stop", "later"]] as const) : []),
          ...(then === "again" ? ([["follow", "again", [FIRST, ISSUE]]] as const) : []),
        ],
        topic: then !== "run",
      })
    ),
  ])(
    "where a follow and an unfollow wait for different calls: %s",
    async (what, {
      followed = [],
      isFollowFirst = false,
      steps,
      topic,
      wide = false,
      overtaken = [],
    }) => {
      const seen = await queuedCalls(
        `ses_rows_queued_${what.replaceAll(" ", "_")}`,
        [OTHER, ...followed],
        isFollowFirst,
        steps
      );
      expect(seen).toEqual({
        overtaken,
        [ISSUE]: topic ? STAYS : GONE,
        [WIDE_ISSUE]: wide ? STAYS : GONE,
      });
    }
  );

  test.each([
    ["ends where that follow is stopped", [["follow", ISSUE]], "stopped", GONE],
    ["ends where that follow is of the wide form", [["follow", `${ISSUE}.>`]], "stopped", GONE],
    [
      "ends where a newer unfollow of the wide form left it to that follow too",
      [
        ["follow", ISSUE],
        ["follow", `${ISSUE}.>`],
        ["unfollow", `${ISSUE}.>`],
      ],
      "stopped",
      GONE,
    ],
    ["stays where that follow is carried out", [["follow", ISSUE]], "carried out", STAYS],
  ] as const)(
    "a topic that an unfollow at its turn leaves to a newer follow which still waits %s",
    async (_what, steps, fate, end) => {
      const sessionID = `ses_rows_left_${steps.length}_${fate.length}_${steps[0][1].length}`;
      const listener = createListenerModel();
      const processes = useSimProcesses(listener, entry, { seed: 178 });
      const { scheduler } = processes;
      const entries: unknown[] = [];
      const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
        sessionID,
        entries,
      });
      const unfollow = (what: string, topic: string) =>
        act(scheduler, host, what, () => host.tool("envoy_unsubscribe", { topics: [topic] }));
      try {
        await acted(scheduler, host, "follow", () =>
          host.tool("envoy_subscribe", { topics: [ISSUE, `${ISSUE}.>`] })
        );
        const removing = listener.holdNext(({ op }) => op === "unsubscribe", "before-apply");
        const { pending: wide } = await unfollow("unfollow-wide", `${ISSUE}.>`);
        await removing.reached;
        const { pending: named } = await unfollow("unfollow-named", ISSUE);
        const registering = listener.holdNext(({ op }) => op === "subscribe", "before-apply");
        removing.release();
        await registering.reached;
        const opening = listener.holdNext(
          ({ op, topics }) => op === "subscribe" && topics.includes(FIRST),
          "before-apply"
        );
        const { pending: first } = await subscribe(scheduler, host, "first", [FIRST]);
        const calls: Promise<unknown>[] = [wide, named, first];
        const stop = new AbortController();
        for (const [at, [what, topic]] of steps.entries()) {
          const { pending } =
            what === "unfollow"
              ? await unfollow(`unfollow-${at}`, topic)
              : await act(scheduler, host, `follow-${at}`, () =>
                  host.tool(
                    "envoy_subscribe",
                    { topics: [FIRST, topic] },
                    at === 0 ? stop.signal : undefined
                  )
                );
          calls.push(pending);
        }
        registering.release();
        await opening.reached;
        await scheduler.settle();
        const savedMeanwhile = savedIn(entries).state?.topics.includes(ISSUE);
        if (fate === "stopped") stop.abort(new Error("stopped by the person"));
        await scheduler.settle();
        opening.release();
        await scheduler.settled("the calls", Promise.allSettled(calls));
        await scheduler.settle();
        expect({
          savedMeanwhile,
          ...(await seenOf(processes, listener, host, entries, [ISSUE, `${ISSUE}.>`])),
        }).toEqual({ savedMeanwhile: false, [ISSUE]: end, [`${ISSUE}.>`]: GONE });
      } finally {
        await scheduler.settled("the shutdown", host.shutdown());
      }
    }
  );

  test("a fork does not take along a topic that an unfollow left to a follow which still waited", async () => {
    const sessionID = "ses_rows_left_to_a_fork";
    const fork = `${sessionID}_fork`;
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 172 });
    const { scheduler } = processes;
    const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries: [],
    });
    await acted(scheduler, host, "follow", () =>
      host.tool("envoy_subscribe", { topics: [WIDE, FIRST] })
    );
    const opening = listener.holdNext(({ op }) => op === "subscribe", "before-apply");
    const { pending: first } = await subscribe(scheduler, host, "first", [FIRST]);
    await opening.reached;
    const { pending: named } = await subscribe(scheduler, host, "named", [FIRST, TOPIC]);
    const { pending: unfollowing } = await act(scheduler, host, "unfollow", () =>
      host.tool("envoy_unsubscribe", { topics: [WIDE] })
    );
    const { pending: forking } = await act(scheduler, host, "fork", () => host.visit(fork, "fork"));
    opening.release();
    await scheduler.settled("p1's calls", Promise.allSettled([first, named, unfollowing, forking]));
    try {
      const followed = await scheduler.settled("the fork's topics", host.followed());
      expect(
        [FIRST, TOPIC, WIDE].map((topic) => [
          followed.includes(topic),
          registered(listener, fork, topic),
        ])
      ).toEqual([
        [true, true],
        [false, false],
        [false, false],
      ]);
    } finally {
      await onItsClock(scheduler, host, "stop", host.shutdown());
    }
  });

  test.each([
    ["unfollowed after it", false],
    ["stopped before its turn", true],
  ])(
    "a removal that the listener confirmed leaves no debt, though a newer follow waited then and was %s",
    async (_what, isStopped) => {
      const sessionID = `ses_rows_paid_debt_${isStopped}`;
      const issue = "notifications.dispatch.issue.INFRA.INFRA-79";
      const listener = createListenerModel();
      const processes = useSimProcesses(listener, entry, { seed: 151 });
      const { scheduler } = processes;
      const entries: unknown[] = [];
      const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
        sessionID,
        entries,
      });
      try {
        await acted(scheduler, host, "follow", () =>
          host.tool("envoy_subscribe", { topics: [issue] })
        );
        const held = listener.holdNext(
          ({ op, topics }) => op === "subscribe" && topics.includes(issue),
          "before-apply"
        );
        const { pending: repeated } = await subscribe(scheduler, host, "repeated", [issue]);
        await held.reached;
        await scheduler.inject("p1:removal", () =>
          dispatchRemoval(host, "rows-paid-debt", 1, host.process.now(), [issue])
        );
        await takeFrame(scheduler, host);
        const stop = new AbortController();
        const { pending: newer } = await act(scheduler, host, "newer-follow", () =>
          host.tool("envoy_subscribe", { topics: [issue] }, stop.signal)
        );
        const removing = isStopped
          ? undefined
          : await act(scheduler, host, "unfollow", () =>
              host.tool("envoy_unsubscribe", { topics: [issue] })
            );
        if (isStopped) stop.abort(new Error("stopped by the person"));
        await scheduler.settle();
        held.release();
        const [, late] = await scheduler.settled(
          "p1's calls",
          Promise.all([repeated, newer, removing?.pending])
        );
        await scheduler.settle();

        expect({
          added: late.details.added,
          confirmed: listener.log().filter(removes(issue)).length,
          owed: savedIn(entries).state?.unfollowed,
          registered: registered(listener, sessionID, issue),
        }).toEqual({
          added: isStopped ? undefined : [issue],
          confirmed: isStopped ? 1 : 2,
          owed: undefined,
          registered: false,
        });
      } finally {
        await scheduler.settled("p1's shutdown", host.shutdown());
      }
    }
  );

  test("an unfollow of everything also ends a follow that still waits behind another one", async () => {
    const sessionID = "ses_rows_all_waiting";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 141 });
    const { scheduler } = processes;
    const entries: unknown[] = [];
    const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries,
    });
    const held = listener.holdNext(
      ({ op, topics }) => op === "subscribe" && topics.includes(FIRST),
      "before-apply"
    );
    try {
      const { pending: first } = await subscribe(scheduler, host, "first", [FIRST]);
      await held.reached;
      const { pending: second } = await subscribe(scheduler, host, "second", [FIRST, TOPIC]);
      const { pending: removing } = await act(scheduler, host, "unfollow-all", () =>
        host.tool("envoy_unsubscribe", {})
      );
      held.release();
      const [, late, removal] = await scheduler.settled(
        "p1's calls",
        Promise.all([first, second, removing])
      );

      expect({ added: late.details.added, removed: removal.details.removed }).toEqual({
        added: [],
        removed: [FIRST],
      });
      expect(await seenOf(processes, listener, host, entries, [FIRST, TOPIC])).toEqual({
        [FIRST]: GONE,
        [TOPIC]: GONE,
      });
    } finally {
      await scheduler.settled("p1's shutdown", host.shutdown());
    }
  });

  test("an unfollow of the wide form while the session opens leaves a topic that was saved by its own name, here and after a restart", async () => {
    const sessionID = "ses_rows_named_opening";
    const listener = createListenerModel();
    listener.seedRow(sessionID, [`notifications.agent.${sessionID}`, TOPIC, WIDE]);
    const processes = useSimProcesses(listener, entry, { seed: 102 });
    const { scheduler } = processes;
    const opening = listener.holdNext(({ op }) => op === "read", "before-apply");
    const entries: unknown[] = [
      recordEntry(sessionID, "follow-change", {
        operation: "replace",
        topics: [TOPIC, WIDE],
        asked: [TOPIC, WIDE],
      }),
    ];
    const { host, started } = await booted(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries,
      controller: true,
    });
    await opening.reached;
    const { pending: removing } = await act(scheduler, host, "unfollow-wide", () =>
      host.tool("envoy_unsubscribe", { topics: [WIDE] })
    );
    opening.release();
    await scheduler.settled("p1's session start", started);
    const removal = await scheduler.settled("p1's unfollow", removing);
    const seen = await seenOf(processes, listener, host, entries, [TOPIC, WIDE]);
    processes.kill(host.process);
    const restarted = await opened(processes, processes.start("p2", { offset: 2_000 }), {
      sessionID,
      entries,
      controller: true,
    });
    try {
      const expected = { [TOPIC]: STAYS, [WIDE]: GONE };
      expect(removal.details).toEqual({ removed: [WIDE], kept: [] });
      expect(seen).toEqual(expected);
      expect(await seenOf(processes, listener, restarted, entries, [TOPIC, WIDE])).toEqual(
        expected
      );
    } finally {
      await scheduler.settled("p2's shutdown", restarted.shutdown());
    }
  });

  test("a role's topic that the agent followed again after an unfollow that still waits stays the agent's when the role ends", async () => {
    const sessionID = "ses_rows_role_anew";
    const role = "reviewer";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 103 });
    const { scheduler } = processes;
    const entries: unknown[] = [];
    const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries,
    });
    const claim = (name: string) => () =>
      host.process.run(() => claimEnvoyRole(sessionID, name, host.context));
    try {
      await acted(scheduler, host, "claim", claim(role));
      await acted(scheduler, host, "bind", () =>
        host.process.run(() => subscribeLegionNotice(sessionID, TOPIC, host.context, role))
      );
      await acted(scheduler, host, "follow", () =>
        host.tool("envoy_subscribe", { topics: [FIRST, TOPIC] })
      );
      const held = listener.holdNext(removes(FIRST), "before-apply");
      const { pending: first } = await act(scheduler, host, "unfollow-first", () =>
        host.tool("envoy_unsubscribe", { topics: [FIRST] })
      );
      await held.reached;
      const { pending: older } = await act(scheduler, host, "unfollow-both", () =>
        host.tool("envoy_unsubscribe", { topics: [FIRST, TOPIC] })
      );
      const { pending: newer } = await subscribe(scheduler, host, "newer", [TOPIC]);
      held.release();
      await scheduler.settled("p1's calls", Promise.all([first, older, newer]));
      await acted(scheduler, host, "claim-another", claim("writer"));

      expect(await seenOf(processes, listener, host, entries, [TOPIC, FIRST])).toEqual({
        [TOPIC]: STAYS,
        [FIRST]: GONE,
      });
    } finally {
      await scheduler.settled("p1's shutdown", host.shutdown());
    }
  });

  test("a role that ends while the agent's own follow of its topic waits does not end that follow", async () => {
    const sessionID = "ses_rows_role_end_waiting";
    const role = "reviewer";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 104 });
    const { scheduler } = processes;
    const entries: unknown[] = [];
    const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries,
    });
    const claim = (name: string) => () =>
      host.process.run(() => claimEnvoyRole(sessionID, name, host.context));
    try {
      await acted(scheduler, host, "claim", claim(role));
      await acted(scheduler, host, "bind", () =>
        host.process.run(() => subscribeLegionNotice(sessionID, TOPIC, host.context, role))
      );
      const held = listener.holdNext(({ op }) => op === "subscribe", "before-apply");
      const { pending: first } = await subscribe(scheduler, host, "first", [FIRST]);
      await held.reached;
      const { pending: second } = await subscribe(scheduler, host, "second", [FIRST]);
      const { pending: moving } = await act(scheduler, host, "claim-another", claim("writer"));
      const { pending: third } = await subscribe(scheduler, host, "third", [FIRST, TOPIC]);
      held.release();
      const [, , late] = await scheduler.settled(
        "p1's calls",
        Promise.all([first, second, third, moving])
      );
      const seen = await seenOf(processes, listener, host, entries, [FIRST, TOPIC]);

      expect({ warnings: late.details.warnings, seen }).toEqual({
        warnings: [],
        seen: { [FIRST]: STAYS, [TOPIC]: STAYS },
      });
    } finally {
      await scheduler.settled("p1's shutdown", host.shutdown());
    }
  });

  test("an unfollow that waits for a start's own removal leaves a topic that was followed again in its other spelling before the start brought it back", async () => {
    const sessionID = "ses_rows_followed_opening";
    const [old, full] = [
      "notifications.dispatch.issue.INFRA-81",
      "notifications.dispatch.issue.INFRA.INFRA-81",
    ];
    const listener = createListenerModel();
    listener.seedRow(sessionID, [`notifications.agent.${sessionID}`, FIRST, old, full]);
    const processes = useSimProcesses(listener, entry, { seed: 185 });
    const { scheduler } = processes;
    const ending = listener.holdNext(removes(FIRST), "before-apply");
    const entries: unknown[] = [
      recordEntry(sessionID, "follow-change", {
        operation: "replace",
        topics: [old],
        asked: [old],
        rowTaken: true,
      }),
    ];
    const { host, started } = await booted(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries,
      controller: true,
    });
    await scheduler.settled("the start's removal", ending.reached);
    const { pending: removing } = await act(scheduler, host, "unfollow", () =>
      host.tool("envoy_unsubscribe", { topics: [FIRST, old] })
    );
    const { pending: following } = await act(scheduler, host, "follow", () =>
      host.tool("envoy_subscribe", { topics: [full] })
    );
    ending.release();
    try {
      await scheduler.settled("p1's calls", Promise.all([started, removing, following]));
      expect(await seenOf(processes, listener, host, entries, [full])).toEqual({ [full]: STAYS });
    } finally {
      await scheduler.settled("p1's shutdown", host.shutdown());
    }
  });

  test.each([
    ["is stopped", GONE],
    ["runs", STAYS],
  ] as const)(
    "a topic that is followed again while its unfollow saves goes by that follow, which waits and then %s",
    async (end, seen) => {
      const sessionID = `ses_rows_followed_while_saving_${end.length}`;
      const listener = createListenerModel();
      const processes = useSimProcesses(listener, entry, { seed: 186 });
      const { scheduler } = processes;
      const entries: unknown[] = [];
      const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
        sessionID,
        entries,
      });
      const stop = new AbortController();
      const follow = (topics: readonly string[], signal?: AbortSignal) =>
        host.tool("envoy_subscribe", { topics }, signal);
      try {
        await acted(scheduler, host, "follow", () => follow([TOPIC]));
        const held = listener.holdNext(
          ({ op, topics }) => op === "subscribe" && topics.includes(FIRST),
          "after-apply"
        );
        const { pending: first } = await act(scheduler, host, "first", () => follow([FIRST]));
        await scheduler.settled("the open follow", held.reached);
        const { pending: both } = await act(scheduler, host, "unfollow-and-follow", () =>
          Promise.all([
            host.tool("envoy_unsubscribe", { topics: [TOPIC] }),
            follow([FIRST, TOPIC], stop.signal),
          ])
        );
        if (end === "is stopped") stop.abort(new Error("stopped by the person"));
        await scheduler.settle();
        held.release();
        await scheduler.settled("p1's calls", Promise.all([first, both]));
        expect(await seenOf(processes, listener, host, entries, [TOPIC])).toEqual({
          [TOPIC]: seen,
        });
      } finally {
        await scheduler.settled("p1's shutdown", host.shutdown());
      }
    }
  );

  test("an unfollow that waits for a start's own removal ends a topic that the start brings back meanwhile", async () => {
    const sessionID = "ses_rows_unfollow_opening";
    const listener = createListenerModel();
    listener.seedRow(sessionID, [`notifications.agent.${sessionID}`, FIRST, TOPIC]);
    const processes = useSimProcesses(listener, entry, { seed: 183 });
    const { scheduler } = processes;
    const ending = listener.holdNext(removes(FIRST), "before-apply");
    const entries: unknown[] = [
      recordEntry(sessionID, "follow-change", {
        operation: "replace",
        topics: [TOPIC],
        asked: [TOPIC],
        rowTaken: true,
      }),
    ];
    const { host, started } = await booted(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries,
      controller: true,
    });
    await scheduler.settled("the start's removal", ending.reached);
    const { pending: removing } = await act(scheduler, host, "unfollow", () =>
      host.tool("envoy_unsubscribe", { topics: [FIRST, TOPIC] })
    );
    ending.release();
    try {
      await scheduler.settled("p1's calls", Promise.all([started, removing]));
      expect(await seenOf(processes, listener, host, entries, [TOPIC])).toEqual({ [TOPIC]: GONE });
    } finally {
      await scheduler.settled("p1's shutdown", host.shutdown());
    }
  });

  test.each([
    ["was given before that unfollow was asked for", false],
    ["is given while that unfollow waits", true],
  ] as const)(
    "the agent's unfollow of a topic that a role names stands once the role is gone, where the role %s",
    async (_, isLate) => {
      process.env.ENVOY_ROLE_TOPICS = JSON.stringify({ reviewer: [TOPIC] });
      const sessionID = `ses_rows_unfollow_beside_a_role_${isLate}`;
      const listener = createListenerModel();
      const processes = useSimProcesses(listener, entry, { seed: 184 });
      const { scheduler } = processes;
      const entries: unknown[] = [];
      const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
        sessionID,
        entries,
      });
      const claim = (role: string) => () => host.tool("envoy_role_set", { role });
      const unfollow = (topics: readonly string[]) => () =>
        host.tool("envoy_unsubscribe", { topics });
      try {
        await acted(scheduler, host, "follow", () =>
          host.tool("envoy_subscribe", { topics: [FIRST, TOPIC] })
        );
        if (!isLate) await acted(scheduler, host, "claim", claim("reviewer"));
        const held = listener.holdNext(removes(FIRST), "before-apply");
        const { pending: first } = await act(scheduler, host, "unfollow-first", unfollow([FIRST]));
        await scheduler.settled("the first unfollow", held.reached);
        const calls = [first];
        const both = await act(scheduler, host, "unfollow-both", unfollow([FIRST, TOPIC]));
        calls.push(both.pending);
        if (isLate) {
          calls.push((await act(scheduler, host, "claim", claim("reviewer"))).pending);
          await scheduler.settle();
        }
        held.release();
        await scheduler.settled("p1's calls", Promise.all(calls));
        const beside = await scheduler.settled("the topics beside the role", host.followed());
        await acted(scheduler, host, "claim-other", claim("other"));
        const { [TOPIC]: [isFollowed, , isSaved] = [] } = await seenOf(
          processes,
          listener,
          host,
          entries,
          [TOPIC]
        );
        expect({ isFollowedForRole: beside.includes(TOPIC), isFollowed, isSaved }).toEqual({
          isFollowedForRole: true,
          isFollowed: false,
          isSaved: false,
        });
      } finally {
        await scheduler.settled("p1's shutdown", host.shutdown());
      }
    }
  );

  test("a start that takes a wide form out of the listener's row leaves its base topic to a follow that waits", async () => {
    const sessionID = "ses_rows_gone_waiting";
    const listener = createListenerModel();
    listener.seedRow(sessionID, [`notifications.agent.${sessionID}`, TOPIC, WIDE]);
    const processes = useSimProcesses(listener, entry, { seed: 105 });
    const { scheduler } = processes;
    const opening = listener.holdNext(({ op }) => op === "read", "before-apply");
    const entries: unknown[] = [
      recordEntry(sessionID, "follow-change", {
        operation: "replace",
        topics: [`notifications.agent.${sessionID}`],
        rowTaken: true,
      }),
    ];
    const { host, started } = await booted(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries,
      controller: true,
    });
    await opening.reached;
    const held = listener.holdNext(
      ({ op, topics }) => op === "subscribe" && topics.includes(FIRST),
      "before-apply"
    );
    const { pending: first } = await subscribe(scheduler, host, "first", [FIRST]);
    const { pending: second } = await subscribe(scheduler, host, "second", [FIRST, TOPIC]);
    opening.release();
    await scheduler.settle();
    held.release();
    try {
      await scheduler.settled("p1's session start", started);
      const [, late] = await scheduler.settled("p1's calls", Promise.all([first, second]));
      const seen = await seenOf(processes, listener, host, entries, [FIRST, TOPIC, WIDE]);

      expect({ warnings: late.details.warnings, seen }).toEqual({
        warnings: [],
        seen: { [FIRST]: STAYS, [TOPIC]: STAYS, [WIDE]: GONE },
      });
    } finally {
      await scheduler.settled("p1's shutdown", host.shutdown());
    }
  });

  test("a start that ends the topic of a role which the session no longer holds leaves it to a follow that waits", async () => {
    const sessionID = "ses_rows_role_topic_waiting";
    process.env.ENVOY_ROLE_TOPICS = JSON.stringify({ reviewer: [TOPIC] });
    const listener = createListenerModel();
    listener.seedRow(sessionID, [`notifications.agent.${sessionID}`, TOPIC]);
    const processes = useSimProcesses(listener, entry, { seed: 106 });
    const { scheduler } = processes;
    const opening = listener.holdNext(({ op }) => op === "read", "before-apply");
    const entries: unknown[] = [
      recordEntry(sessionID, "follow-change", {
        operation: "replace",
        topics: [`notifications.agent.${sessionID}`],
        rowTaken: true,
      }),
    ];
    const { host, started } = await booted(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries,
      controller: true,
    });
    await opening.reached;
    const held = listener.holdNext(
      ({ op, topics }) => op === "subscribe" && topics.includes(FIRST),
      "before-apply"
    );
    const { pending: first } = await subscribe(scheduler, host, "first", [FIRST]);
    const { pending: second } = await subscribe(scheduler, host, "second", [FIRST]);
    const { pending: third } = await subscribe(scheduler, host, "third", [FIRST]);
    const { pending: fourth } = await subscribe(scheduler, host, "fourth", [FIRST, TOPIC]);
    opening.release();
    await scheduler.settle();
    held.release();
    try {
      await scheduler.settled("p1's session start", started);
      const calls = Promise.all([first, second, third, fourth]);
      const [, , , late] = await scheduler.settled("p1's calls", calls);
      const seen = await seenOf(processes, listener, host, entries, [FIRST, TOPIC]);

      expect({ warnings: late.details.warnings, seen }).toEqual({
        warnings: [],
        seen: { [FIRST]: STAYS, [TOPIC]: STAYS },
      });
    } finally {
      await scheduler.settled("p1's shutdown", host.shutdown());
    }
  });

  test("a follow asked for while the session's records are still read counts from its call, so a person's later removal ends it", async () => {
    const sessionID = "ses_rows_asked_while_read";
    const topic = "notifications.dispatch.issue.INFRA-78";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 131 });
    const { scheduler } = processes;
    const entries: unknown[] = [savedFollowing(sessionID, [FIRST]), savedFollowing(sessionID, [])];
    const read = Promise.withResolvers<void>();
    const slice = RecordLoopSlice.prototype;
    Object.defineProperty(slice, "spent", { configurable: true, get: () => true });
    const next = spyOn(slice, "next").mockImplementation(() => read.promise);
    try {
      const { host } = await booted(processes, processes.start("p1", { offset: 1_000 }), {
        sessionID,
        entries,
      });
      try {
        const { pending } = await subscribe(scheduler, host, "early", [topic]);
        await scheduler.advance(5_000);
        const removedAt = host.process.now();
        await scheduler.advance(5_000);
        expect(registered(listener, sessionID, topic), "setup: the follow still waits").toBeFalse();
        read.resolve();
        await onItsClock(scheduler, host, "early-follow", pending);
        expect(registered(listener, sessionID, topic), "setup: the follow is made").toBeTrue();
        await scheduler.inject("p1:removal", () =>
          dispatchRemoval(host, "rows-while-read", 9, removedAt, [topic])
        );
        await takeFrame(scheduler, host);

        expect(await seenOf(processes, listener, host, entries, [topic])).toEqual({
          [topic]: GONE,
        });
      } finally {
        await scheduler.settled("p1's shutdown", host.shutdown());
      }
    } finally {
      read.resolve();
      next.mockRestore();
    }
  });
});

describe("a topic that a session and its task subagent both follow", () => {
  const bootedPair = async (processes: SimProcesses, sessionID: string) => {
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
    return { process, parent, child, entries, did };
  };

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
    const { process, parent, child, entries, did } = await bootedPair(processes, sessionID);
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

  test.each([
    ["was carried out at once", false],
    ["waited until after it", true],
  ] as const)(
    "a person's removal ends a topic that the subagent followed again before it, though the clock was set back before that follow, which %s",
    async (_, waits) => {
      const sessionID = `ses_rows_subagent_clock_back_${waits}`;
      const topic = "notifications.dispatch.issue.INFRA-95";
      const other = "notifications.team.rows-subagent-first";
      const listener = createListenerModel();
      const processes = useSimProcesses(listener, entry, { seed: 181 });
      const { scheduler } = processes;
      const { process, parent, child, did } = await bootedPair(processes, sessionID);
      const follow = () => child.tool("envoy_subscribe", { topics: [topic] });
      try {
        await did(parent, "start", () => parent.handle("session_start"));
        await did(child, "child-start", () => child.handle("session_start"));
        await did(child, "follow", follow);
        await scheduler.lag(process, -60_000);
        const removedAt = await followedBefore(
          scheduler,
          listener,
          child,
          waits ? [other, topic] : [topic]
        );
        await scheduler.inject("p1:removal", () =>
          dispatchRemoval(parent, "rows-subagent-clock-back", 9, removedAt, [topic])
        );
        await takeEveryFrame(scheduler, parent);
        await scheduler.settle();
        expect({
          told: child.fixture.deliveries.filter((delivery) =>
            JSON.stringify(delivery).includes(`ended your subscription to ${topic}`)
          ).length,
          row: registered(listener, sessionID, topic),
        }).toEqual({ told: 1, row: false });
      } finally {
        await scheduler.settled("the child's shutdown", child.shutdown());
        await scheduler.settled("the parent's shutdown", parent.shutdown());
      }
    }
  );

  test.each(["is stopped", "runs", "is on its way to the listener"] as const)(
    "a person's request ends a subagent's follow, unless a newer one is carried out: one that waits then, which %s",
    async (end) => {
      const sessionID = `ses_rows_subagent_waits_${end.length}`;
      const topic = "notifications.dispatch.issue.INFRA-94";
      const other = "notifications.team.rows-subagent-first";
      const listener = createListenerModel();
      const processes = useSimProcesses(listener, entry, { seed: 84 });
      const { scheduler } = processes;
      const { parent, child, did } = await bootedPair(processes, sessionID);
      const held = (named: string) =>
        listener.holdNext(
          ({ op, topics }) => op === "subscribe" && topics.includes(named),
          "before-apply"
        );
      try {
        await did(parent, "start", () => parent.handle("session_start"));
        await did(child, "child-start", () => child.handle("session_start"));
        await did(child, "follow", () => child.tool("envoy_subscribe", { topics: [topic] }));
        const opening = held(other);
        const { pending: first } = await act(scheduler, child, "first", () =>
          child.tool("envoy_subscribe", { topics: [other] })
        );
        await opening.reached;
        const askedAt = child.process.now();
        await scheduler.advance(3_000);
        const stop = new AbortController();
        const named = end === "is on its way to the listener" ? [topic] : [other, topic];
        const { pending: newer } = await act(scheduler, child, "newer", () =>
          child.tool("envoy_subscribe", { topics: named }, stop.signal)
        );
        await scheduler.inject("p1:request", () =>
          dispatchRemoval(parent, "rows-subagent-waits", 9, askedAt, [topic])
        );
        await takeFrame(scheduler, parent);
        const told = child.fixture.deliveries.filter((delivery) =>
          JSON.stringify(delivery).includes(`ended your subscription to ${topic}`)
        ).length;
        if (end === "is stopped") stop.abort(new Error("stopped by the person"));
        opening.release();
        const [{ details }] = await scheduler.settled("the follows", Promise.all([newer, first]));
        await scheduler.settle();
        const row = registered(listener, sessionID, topic);
        const { pending: leaving } = await act(scheduler, child, "unfollow", () =>
          child.tool("envoy_unsubscribe", { topics: [topic] })
        );
        const left = await scheduler.settled("the subagent's unfollow", leaving);

        expect({
          told,
          added: details.added,
          already: details.already,
          row,
          removed: left.details.removed,
        }).toEqual(
          {
            "is stopped": {
              told: 1,
              added: undefined,
              already: undefined,
              row: false,
              removed: [],
            },
            runs: { told: 1, added: [topic], already: [other], row: true, removed: [topic] },
            "is on its way to the listener": {
              told: 0,
              added: [],
              already: [topic],
              row: true,
              removed: [topic],
            },
          }[end]
        );
      } finally {
        await scheduler.settled("the child's shutdown", child.shutdown());
        await scheduler.settled("the parent's shutdown", parent.shutdown());
      }
    }
  );
});

describe("a topic that Legion's plugin follows for a role", () => {
  const LANE = {
    role: "legion-acme-controller",
    topic: "notifications.legion.acme.controller",
  };
  const ORDINARY = { role: "reviewer", topic: "notifications.team.rows-role-notices" };
  type Bound = typeof LANE;

  const claimed = (scheduler: Scheduler, host: PiHost, sessionID: string, role: string) =>
    acted(scheduler, host, "claim-for-legion", () =>
      host.process.run(() => claimEnvoyRole(sessionID, role, host.context))
    );

  const bound = async (
    scheduler: Scheduler,
    host: PiHost,
    sessionID: string,
    { role, topic }: Bound
  ): Promise<void> => {
    await claimed(scheduler, host, sessionID, role);
    await acted(scheduler, host, "follow-for-legion", () =>
      host.process.run(() => subscribeLegionNotice(sessionID, topic, host.context, role))
    );
  };

  const shownTimes = (host: PiHost, label: string): number =>
    host.fixture.deliveries.filter((delivery) => JSON.stringify(delivery).includes(label)).length;

  const noticed = async (
    scheduler: Scheduler,
    host: PiHost,
    label: string,
    seq: number,
    storedAt: number,
    topic: string
  ): Promise<number> => {
    mail(host, label, seq, storedAt, topic);
    await takeEveryFrame(scheduler, host);
    return shownTimes(host, label);
  };

  const leftBound = async (
    sessionID: string,
    seed: number,
    notice: Bound,
    end: "stop" | "kill"
  ) => {
    const saved = "notifications.team.rows-saved";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed });
    const { scheduler } = processes;
    const entries: unknown[] = [];
    const first = await opened(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries,
    });
    await acted(scheduler, first, "follow", () =>
      first.tool("envoy_subscribe", { topics: [saved] })
    );
    await bound(scheduler, first, sessionID, notice);
    const heldAt = first.process.now();
    const shown = await noticed(scheduler, first, "notice-while-held", 1, heldAt, notice.topic);
    if (end === "kill") processes.kill(first.process);
    else await onItsClock(scheduler, first, "stop", first.shutdown());
    expect(shown, "setup: a notice shows while the session holds the role").toBe(1);
    expect(savedIn(entries).state?.rowTaken, "setup: the saved list has its mark").toBeTrue();
    expect(savedIn(entries).state?.topics, "setup: the saved list leaves the topic out").toEqual([
      `notifications.agent.${sessionID}`,
      saved,
    ]);
    expect(
      listener.row(sessionID)?.topics,
      "setup: the listener's row holds the topic after the process ended"
    ).toContain(notice.topic);
    await scheduler.advance(10_000);
    const whileDown = scheduler.now();
    await scheduler.advance(10_000);
    return { listener, processes, scheduler, entries, whileDown };
  };

  test.each([
    ["the controller's notice lane", "was killed", LANE, "kill"],
    ["the controller's notice lane", "stopped", LANE, "stop"],
    ["an ordinary topic", "was killed", ORDINARY, "kill"],
    ["an ordinary topic", "stopped", ORDINARY, "stop"],
  ] as const)(
    "%s is off the listener's row after a restart of a process that %s and returns with the claim of its role, so only a notice from after the claim shows",
    async (_topic, _end, notice, end) => {
      const sessionID = `ses_rows_bound_${notice.role}_${end}`;
      const { listener, processes, scheduler, entries, whileDown } = await leftBound(
        sessionID,
        81,
        notice,
        end
      );
      const claiming = listener.holdNext(({ op }) => op === "claim", "before-apply");
      const { host, started } = await booted(processes, processes.start("p2", { offset: 2_000 }), {
        sessionID,
        entries,
      });
      await claiming.reached;
      try {
        const rowBeforeTheClaim = registered(listener, sessionID, notice.topic);
        await noticed(scheduler, host, "notice-while-down", 2, whileDown, notice.topic);
        const beforeTheClaim = host.process.now();
        await noticed(scheduler, host, "notice-before-claim", 3, beforeTheClaim, notice.topic);
        claiming.release();
        await scheduler.settled("p2's session start", started);
        await bound(scheduler, host, sessionID, notice);
        const afterTheClaim = host.process.now();
        await noticed(scheduler, host, "notice-after-claim", 4, afterTheClaim, notice.topic);
        const followed = await scheduler.settled("p2's followed topics", host.followed());

        expect({
          rowBeforeTheClaim,
          whileDown: shownTimes(host, "notice-while-down"),
          beforeTheClaim: shownTimes(host, "notice-before-claim"),
          afterTheClaim: shownTimes(host, "notice-after-claim"),
          followed: followed.includes(notice.topic),
          registered: registered(listener, sessionID, notice.topic),
        }).toEqual({
          rowBeforeTheClaim: false,
          whileDown: 0,
          beforeTheClaim: 0,
          afterTheClaim: 1,
          followed: true,
          registered: true,
        });
      } finally {
        await scheduler.settled("p2's shutdown", host.shutdown());
      }
    }
  );

  test.each([
    ["the controller's notice lane", LANE],
    ["an ordinary topic", ORDINARY],
  ] as const)(
    "%s leaves the listener's row and shows nothing more once another session holds the role at the restart",
    async (_topic, notice) => {
      const sessionID = `ses_rows_bound_refused_${notice.role}`;
      const other = `${sessionID}_other`;
      const { listener, processes, scheduler, entries } = await leftBound(
        sessionID,
        82,
        notice,
        "stop"
      );
      const holder = await opened(processes, processes.start("p2", { offset: 1_000 }), {
        sessionID: other,
        entries: [],
      });
      await claimed(scheduler, holder, other, notice.role);
      const host = await opened(processes, processes.start("p3", { offset: 2_000 }), {
        sessionID,
        entries,
      });
      try {
        await scheduler.advance(DEFAULT_HEARTBEAT_MS);
        await takeDueTimers(scheduler, "p3");
        const storedAt = host.process.now();
        const shown = await noticed(scheduler, host, "notice-refused", 2, storedAt, notice.topic);
        const followed = await scheduler.settled("p3's followed topics", host.followed());

        expect(listener.roleClaim(notice.role)?.holder, "setup: another session holds it").toBe(
          other
        );
        expect({
          shown,
          followed: followed.includes(notice.topic),
          registered: registered(listener, sessionID, notice.topic),
        }).toEqual({ shown: 0, followed: false, registered: false });
      } finally {
        await scheduler.settled("p3's shutdown", host.shutdown());
        await scheduler.settled("p2's shutdown", holder.shutdown());
      }
    }
  );
});

describe("a follow that is still open when its session is left", () => {
  test("it is taken off the listener's row after a kill and a restart, though its registration lands after them", async () => {
    const sessionID = "ses_rows_open_follow_left";
    const topic = "notifications.team.rows-open-follow-left";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 94 });
    const { scheduler } = processes;
    const entries: unknown[] = [];
    const first = await opened(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries,
    });
    const holding = listener.holdNext(
      ({ op, topics }) => op === "subscribe" && topics.includes(topic),
      "before-apply"
    );
    await act(scheduler, first, "follow", () => first.tool("envoy_subscribe", { topics: [topic] }));
    await holding.reached;
    await act(scheduler, first, "leave", () => first.visit(`${sessionID}_other`, "new"));
    const saved = savedIn(entries).state?.topics.includes(topic);
    processes.kill(first.process);
    const host = await opened(processes, processes.start("p2", { offset: 2_000 }), {
      sessionID,
      entries,
    });
    try {
      holding.release();
      await scheduler.settle();
      const landed = registered(listener, sessionID, topic);
      for (let beat = 0; beat < 2; beat += 1) {
        await scheduler.advance(DEFAULT_HEARTBEAT_MS);
        await takeDueTimers(scheduler, "p2");
      }
      const followed = await scheduler.settled("p2's followed topics", host.followed());

      expect({
        saved,
        landed,
        followed: followed.includes(topic),
        row: registered(listener, sessionID, topic),
      }).toEqual({ saved: false, landed: true, followed: false, row: false });
    } finally {
      await scheduler.settled("p2's shutdown", host.shutdown());
    }
  });

  test("a topic that was followed before stays followed after a kill and a restart, though a second follow of it is open", async () => {
    const sessionID = "ses_rows_second_follow_left";
    const topic = "notifications.team.rows-second-follow-left";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 97 });
    const { scheduler } = processes;
    const entries: unknown[] = [];
    const first = await opened(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries,
    });
    const follow = () => first.tool("envoy_subscribe", { topics: [topic] });
    await acted(scheduler, first, "follow", follow);
    const holding = listener.holdNext(
      ({ op, topics }) => op === "subscribe" && topics.includes(topic),
      "before-apply"
    );
    await act(scheduler, first, "follow-again", follow);
    await holding.reached;
    await act(scheduler, first, "leave", () => first.visit(`${sessionID}_other`, "new"));
    const left = savedIn(entries).state;
    processes.kill(first.process);
    const host = await opened(processes, processes.start("p2", { offset: 2_000 }), {
      sessionID,
      entries,
    });
    try {
      holding.release();
      await scheduler.advance(DEFAULT_HEARTBEAT_MS);
      await takeDueTimers(scheduler, "p2");
      const followed = await scheduler.settled("p2's followed topics", host.followed());

      expect({
        saved: left?.topics.includes(topic),
        owed: left?.unfollowed,
        followed: followed.includes(topic),
        row: registered(listener, sessionID, topic),
      }).toEqual({ saved: true, owed: undefined, followed: true, row: true });
    } finally {
      await scheduler.settled("p2's shutdown", host.shutdown());
    }
  });

  test.each([
    ["a switch", "is accepted", "session_before_switch", undefined],
    ["a branch", "is accepted", "session_before_branch", undefined],
    ["a switch", "fails", "session_before_switch", 400],
    ["a branch", "fails", "session_before_branch", 400],
  ] as const)(
    "its topic stays followed when %s is cancelled and its registration %s, also after a kill and a restart",
    async (_move, _registration, event, status) => {
      const sessionID = `ses_rows_cancelled_${event}_${status ?? 200}`;
      const topic = "notifications.team.rows-cancelled-open-follow";
      const listener = createListenerModel();
      const processes = useSimProcesses(listener, entry, { seed: 98 });
      const { scheduler } = processes;
      const entries: unknown[] = [];
      const first = await opened(processes, processes.start("p1", { offset: 1_000 }), {
        sessionID,
        entries,
      });
      const held = listener.holdNext(
        ({ op, topics }) => op === "subscribe" && topics.includes(topic),
        "before-apply"
      );
      const { pending: following } = await act(scheduler, first, "follow", () =>
        first.tool("envoy_subscribe", { topics: [topic] })
      );
      await held.reached;
      await acted(scheduler, first, "cancelled-move", () =>
        first.handle(event, { reason: "resume" })
      );
      const owedMeanwhile = savedIn(entries).state?.unfollowed;
      if (status === undefined) held.release();
      else held.fail(status);
      const { details } = await scheduler.settled("p1's follow", following);
      const answered = savedIn(entries).state;
      processes.kill(first.process);
      const second = await opened(processes, processes.start("p2", { offset: 2_000 }), {
        sessionID,
        entries,
      });
      try {
        const followed = await scheduler.settled("p2's followed topics", second.followed());

        expect({
          owedMeanwhile,
          added: details.added,
          saved: answered?.topics.includes(topic),
          owed: answered?.unfollowed,
          followed: followed.includes(topic),
          row: registered(listener, sessionID, topic),
        }).toEqual({
          owedMeanwhile: [topic],
          added: [topic],
          saved: true,
          owed: undefined,
          followed: true,
          row: true,
        });
      } finally {
        await scheduler.settled("p2's shutdown", second.shutdown());
      }
    }
  );

  test("a role's topic that the agent follows itself is not saved as owed", async () => {
    const sessionID = "ses_rows_role_open_follow_left";
    const topic = "notifications.team.rows-role-open-follow";
    const own = "notifications.team.rows-own-open-follow";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 99 });
    const { scheduler } = processes;
    const entries: unknown[] = [];
    const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries,
    });
    try {
      await acted(scheduler, host, "claim", () =>
        host.process.run(() => claimEnvoyRole(sessionID, "reviewer", host.context))
      );
      await acted(scheduler, host, "bind", () =>
        host.process.run(() => subscribeLegionNotice(sessionID, topic, host.context, "reviewer"))
      );
      const holding = listener.holdNext(
        ({ op, topics }) => op === "subscribe" && topics.includes(own),
        "before-apply"
      );
      const { pending } = await act(scheduler, host, "follow", () =>
        host.tool("envoy_subscribe", { topics: [topic, own] })
      );
      await holding.reached;
      await acted(scheduler, host, "cancelled-move", () =>
        host.handle("session_before_switch", { reason: "resume" })
      );
      const owed = savedIn(entries).state?.unfollowed;
      holding.release();
      await scheduler.settled("p1's follow", pending);

      expect(owed).toEqual([own]);
    } finally {
      await scheduler.settled("p1's shutdown", host.shutdown());
    }
  });
});

describe("the saved time of a follow", () => {
  const topic = "notifications.dispatch.issue.INFRA-97";
  const other = "notifications.team.rows-waiting-time";

  test("a follow whose registration waits behind another one's is saved with the time it was asked for, so an older removal does not end it after a kill and a restart", async () => {
    const sessionID = "ses_rows_waiting_time";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 92 });
    const { scheduler } = processes;
    const entries: unknown[] = [];
    const first = await opened(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries,
    });
    const removalAt = first.process.now();
    await scheduler.advance(30_000);
    const holding = listener.holdNext(
      ({ op, topics }) => op === "subscribe" && topics.includes(other),
      "before-apply"
    );
    const follow = (what: string, named: string) =>
      act(scheduler, first, what, () => first.tool("envoy_subscribe", { topics: [named] }));
    await follow("follow-other", other);
    await holding.reached;
    const askedAt = first.process.now();
    await follow("follow", topic);
    const { state, position } = savedIn(entries);
    processes.kill(first.process);
    const host = await opened(processes, processes.start("p2", { offset: 1_000 }), {
      sessionID,
      entries,
    });
    try {
      const restored = await scheduler.settled("p2's restored topics", host.followed());
      await scheduler.inject("p2:removal", () =>
        dispatchRemoval(host, "rows-older-removal", 9, removalAt, [topic])
      );
      await takeEveryFrame(scheduler, host);
      await scheduler.advance(DEFAULT_HEARTBEAT_MS);
      await takeDueTimers(scheduler, "p2");
      const followed = await scheduler.settled("p2's followed topics", host.followed());

      expect({
        saved: [state?.topics.includes(topic), position?.follows[topic]],
        restored: restored.includes(topic),
        followed: followed.includes(topic),
        row: registered(listener, sessionID, topic),
      }).toEqual({ saved: [true, askedAt], restored: true, followed: true, row: true });
    } finally {
      await scheduler.settled("p2's shutdown", host.shutdown());
    }
  });

  test.each([
    ["was carried out at once", false],
    ["waited until after it", true],
  ] as const)(
    "a person's removal ends a topic that the agent followed again before it, though the clock was set back before that follow, which %s",
    async (_, waits) => {
      const sessionID = `ses_rows_clock_back_${waits}`;
      const listener = createListenerModel();
      const processes = useSimProcesses(listener, entry, { seed: 175 });
      const { scheduler } = processes;
      const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
        sessionID,
        entries: [],
      });
      try {
        await acted(scheduler, host, "follow", () =>
          host.tool("envoy_subscribe", { topics: [topic] })
        );
        await scheduler.lag(host.process, -60_000);
        const removedAt = await followedBefore(
          scheduler,
          listener,
          host,
          waits ? [other, topic] : [topic]
        );
        await scheduler.inject("p1:removal", () =>
          dispatchRemoval(host, "rows-clock-back", 9, removedAt, [topic])
        );
        await takeEveryFrame(scheduler, host);
        await scheduler.settle();
        const followed = await scheduler.settled("p1's followed topics", host.followed());
        expect({
          followed: followed.includes(topic),
          row: registered(listener, sessionID, topic),
        }).toEqual({ followed: false, row: false });
      } finally {
        await scheduler.settled("p1's shutdown", host.shutdown());
      }
    }
  );

  test.each([
    ["clearly older", -3_000, true],
    ["clearly newer", 3_000, false],
  ] as const)(
    "a topic that a process with a clock a little ahead saved and this one follows again stands against an older removal and not against a newer one: %s",
    async (_what, after, stays) => {
      const sessionID = `ses_rows_clock_ahead_${stays}`;
      const listener = createListenerModel();
      const processes = useSimProcesses(listener, entry, { seed: 176 });
      const { scheduler } = processes;
      const entries: unknown[] = [];
      const ahead = await opened(processes, processes.start("p1", { offset: 1_500 }), {
        sessionID,
        entries,
      });
      await acted(scheduler, ahead, "follow", () =>
        ahead.tool("envoy_subscribe", { topics: [topic] })
      );
      processes.kill(ahead.process);
      const host = await opened(processes, processes.start("p2", { offset: 1_000 }), {
        sessionID,
        entries,
      });
      try {
        await acted(scheduler, host, "follow-again", () =>
          host.tool("envoy_subscribe", { topics: [topic] })
        );
        const removalAt = host.process.now() + after;
        await scheduler.advance(Math.max(after, 0));
        await scheduler.inject("p2:removal", () =>
          dispatchRemoval(host, "rows-clock-ahead", 9, removalAt, [topic])
        );
        await takeEveryFrame(scheduler, host);
        await scheduler.settle();
        const followed = await scheduler.settled("p2's followed topics", host.followed());
        expect({
          followed: followed.includes(topic),
          row: registered(listener, sessionID, topic),
        }).toEqual({ followed: stays, row: stays });
      } finally {
        await scheduler.settled("p2's shutdown", host.shutdown());
      }
    }
  );

  test("a follow keeps its own saved time when the process comes back to its session, so an older removal does not end it", async () => {
    const sessionID = "ses_rows_returned_time";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 93 });
    const { scheduler } = processes;
    const entries: unknown[] = [];
    const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries,
    });
    try {
      const removalAt = host.process.now();
      await scheduler.advance(30_000);
      const askedAt = host.process.now();
      await acted(scheduler, host, "follow", () =>
        host.tool("envoy_subscribe", { topics: [topic] })
      );
      for (const [what, id, reason] of [
        ["leave", `${sessionID}_other`, "new"],
        ["return", sessionID, "resume"],
      ] as const) {
        await scheduler.advance(30_000);
        const { pending } = await act(scheduler, host, what, () => host.visit(id, reason));
        await onItsClock(scheduler, host, what, pending);
      }
      await scheduler.inject("p1:removal", () =>
        dispatchRemoval(host, "rows-older-removal", 9, removalAt, [topic])
      );
      await takeEveryFrame(scheduler, host);
      await scheduler.advance(DEFAULT_HEARTBEAT_MS);
      await takeDueTimers(scheduler, "p1");
      const followed = await scheduler.settled("p1's followed topics", host.followed());

      expect({
        saved: savedIn(entries).position?.follows[topic],
        followed: followed.includes(topic),
        row: registered(listener, sessionID, topic),
      }).toEqual({ saved: askedAt, followed: true, row: true });
    } finally {
      await scheduler.settled("p1's shutdown", host.shutdown());
    }
  });
});

describe("a topic that is asked for again after a person asked to remove it", () => {
  const topic = "notifications.dispatch.issue.INFRA-99";

  test("the topic stays where the removal arrives only after a restart, and the agent is shown the removal", async () => {
    const sessionID = "ses_rows_asked_again";
    const label = "rows-asked-again-removal";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 96 });
    const { scheduler } = processes;
    const entries: unknown[] = [];
    const first = await opened(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries,
    });
    const follow = (what: string) =>
      acted(scheduler, first, what, () => first.tool("envoy_subscribe", { topics: [topic] }));
    await follow("follow");
    await scheduler.advance(120_000);
    const removalAt = first.process.now();
    await scheduler.advance(60_000);
    await follow("follow-again");
    processes.kill(first.process);
    const second = await opened(processes, processes.start("p2", { offset: 1_000 }), {
      sessionID,
      entries,
    });
    try {
      const restored = (await scheduler.settled("p2's topics", second.followed())).includes(topic);
      await scheduler.inject("p2:removal", () =>
        dispatchRemoval(second, label, 9, removalAt, [topic])
      );
      await takeEveryFrame(scheduler, second);
      await scheduler.advance(DEFAULT_HEARTBEAT_MS);
      await takeDueTimers(scheduler, "p2");
      const followed = await scheduler.settled("p2's followed topics", second.followed());

      expect({
        restored,
        followed: followed.includes(topic),
        row: registered(listener, sessionID, topic),
        shown: second.fixture.deliveries.filter((delivery) =>
          JSON.stringify(delivery).includes(label)
        ).length,
      }).toEqual({ restored: true, followed: true, row: true, shown: 1 });
    } finally {
      await scheduler.settled("p2's shutdown", second.shutdown());
    }
  });

  test.each([
    ["came before the follow and waited for the session's start", "waits"],
    ["came after a follow of a topic that it followed already", "already"],
    ["came after a follow of a new topic", "added"],
  ] as const)(
    "the agent is shown the removal after the answer to a follow that it ends, where the removal %s",
    async (_what, when) => {
      const sessionID = `ses_rows_told_${when}`;
      const label = "rows-told-removal";
      const listener = createListenerModel();
      const processes = useSimProcesses(listener, entry, { seed: 177 });
      const { scheduler } = processes;
      const entries: unknown[] = [];
      const first = await opened(processes, processes.start("p1", { offset: 1_000 }), {
        sessionID,
        entries,
      });
      await acted(scheduler, first, "follow", () =>
        first.tool("envoy_subscribe", { topics: [when === "added" ? `${topic}0` : topic] })
      );
      processes.kill(first.process);
      await scheduler.advance(60_000);
      const opening = listener.holdNext(({ op }) => op === "read", "before-apply");
      const { host, started } = await booted(processes, processes.start("p2", { offset: 1_000 }), {
        sessionID,
        entries,
      });
      await opening.reached;
      const shown = () =>
        host.fixture.deliveries.filter((delivery) => JSON.stringify(delivery).includes(label))
          .length;
      const removalAt = host.process.now();
      const remove = async () => {
        await scheduler.inject("p2:removal", () =>
          dispatchRemoval(host, label, 9, removalAt, [topic])
        );
        await takeEveryFrame(scheduler, host);
      };
      const start = async () => {
        opening.release();
        await scheduler.settled("p2's session start", started);
      };
      try {
        if (when === "waits") await remove();
        else await start();
        await scheduler.advance(1_000);
        const { pending } = await act(scheduler, host, "follow-again", () =>
          host
            .tool("envoy_subscribe", { topics: [topic] })
            .then(({ details }) => ({ details, shown: shown() }))
        );
        if (when === "waits") await start();
        const answer = await scheduler.settled("p2's follow", pending);
        if (when !== "waits") await remove();
        await scheduler.settle();
        const followed = await scheduler.settled("p2's followed topics", host.followed());
        expect({
          answer: [answer.details.added, answer.details.already, answer.shown],
          followed: followed.includes(topic),
          row: registered(listener, sessionID, topic),
          shown: shown(),
        }).toEqual({
          answer: when === "already" ? [[], [topic], 0] : [[topic], [], 0],
          followed: false,
          row: false,
          shown: 1,
        });
      } finally {
        await scheduler.settled("p2's shutdown", host.shutdown());
      }
    }
  );
});

describe("a follow after a move to another session and back", () => {
  test.each([
    ["the other session never followed it", false],
    ["the other session followed it later", true],
  ] as const)(
    "a removal ends an older follow after a move away and back, %s",
    async (_n, inOther) => {
      const sessionID = `ses_rev_a_${inOther}`;
      const other = `ses_rev_b_${inOther}`;
      const topic = "notifications.dispatch.issue.INFRA-41";
      const listener = createListenerModel();
      const processes = useSimProcesses(listener, entry, { seed: 91 });
      const { scheduler } = processes;
      const entries: unknown[] = [];
      const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
        sessionID,
        entries,
      });
      const move = async (what: string, id: string, reason: "new" | "resume") => {
        const { pending } = await act(scheduler, host, what, () => host.visit(id, reason));
        await onItsClock(scheduler, host, what, pending);
      };
      const sub = () => host.tool("envoy_subscribe", { topics: [topic] });
      try {
        await acted(scheduler, host, "f1", sub);
        await scheduler.advance(120_000);
        const askedAt = host.process.now();
        await scheduler.advance(120_000);
        await move("leave", other, "new");
        if (inOther) await acted(scheduler, host, "f2", sub);
        await scheduler.advance(120_000);
        await move("return", sessionID, "resume");
        const before = await scheduler.settled("followed", host.followed());
        expect(before.includes(topic), "setup: followed after the return").toBe(true);
        await scheduler.inject("p1:removal", () =>
          dispatchRemoval(host, "rev-removal", 9, askedAt, [topic])
        );
        await takeFrame(scheduler, host);
        await scheduler.advance(DEFAULT_HEARTBEAT_MS);
        await takeDueTimers(scheduler, "p1");
        await scheduler.settle();
        const followed = await scheduler.settled("followed", host.followed());
        expect({
          followed: followed.includes(topic),
          row: registered(listener, sessionID, topic),
        }).toEqual({ followed: false, row: false });
      } finally {
        await scheduler.settled("shutdown", host.shutdown());
      }
    }
  );
});

describe("a topic that a role names, though this session followed it on its own", () => {
  const TOPIC = "notifications.dispatch.issue.INFRA-82";
  const OTHER = "notifications.team.rows-own-of-role";
  const follow = (host: PiHost, topic: string) => host.tool("envoy_subscribe", { topics: [topic] });
  const unfollow = (host: PiHost, topic: string) =>
    host.tool("envoy_unsubscribe", { topics: [topic] });

  const ofNoRole = async (sessionID: string) => {
    process.env.ENVOY_ROLE_TOPICS = JSON.stringify({ "release-captain": [TOPIC] });
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 94 });
    const saved = { sessionID, entries: [] as unknown[] };
    const host = await opened(processes, processes.start("p1", { offset: 1_000 }), saved);
    return { listener, processes, scheduler: processes.scheduler, saved, host };
  };

  test.each(
    (["the agent's unfollow", "a person's request", "the move itself"] as const).flatMap((end) =>
      (["a follow", "an unfollow"] as const).flatMap((open) =>
        (["answers", "fails"] as const).map((read) => [end, open, read] as const)
      )
    )
  )(
    "stays off the row after a move away and back where %s ended it behind %s without an answer, and the read of the row %s",
    async (end, open, read) => {
      const sessionID = `ses_rows_own_${end.length}_${open.length}_${read}`;
      const { listener, processes, scheduler, saved, host } = await ofNoRole(sessionID);
      try {
        if (open === "an unfollow")
          await acted(scheduler, host, "other", () => follow(host, OTHER));
        if (end !== "the move itself")
          await acted(scheduler, host, "follow", () => follow(host, TOPIC));
        const [op, where, call] =
          open === "a follow"
            ? (["subscribe", "before-apply", follow] as const)
            : (["unsubscribe", "after-apply", unfollow] as const);
        const held = listener.holdNext((call) => call.op === op, where);
        const { pending: first } = await act(scheduler, host, "open-call", () => call(host, OTHER));
        await held.reached;
        let ending: Promise<unknown> | undefined;
        if (end === "a person's request") {
          await scheduler.inject("p1:request", () =>
            dispatchRemoval(host, "rows-own", 9, host.process.now(), [TOPIC])
          );
          await takeFrame(scheduler, host);
        } else {
          const ends = end === "the move itself" ? follow : unfollow;
          ({ pending: ending } = await act(scheduler, host, "end", () => ends(host, TOPIC)));
        }
        const { pending: leaving } = await act(scheduler, host, "leave", () =>
          host.visit(`${sessionID}_other`, "new")
        );
        held.release();
        await onItsClock(scheduler, host, "calls", Promise.allSettled([first, ending, leaving]));
        let isReadFailing = read === "fails";
        listener.holdEvery(
          (call) => isReadFailing && call.op === "read" && call.session === sessionID,
          "before-apply",
          ({ fail }) => fail(500)
        );
        const { pending: returning } = await act(scheduler, host, "return", () =>
          host.visit(sessionID, "resume")
        );
        await onItsClock(scheduler, host, "return", returning);
        isReadFailing = false;
        expect(await seenOf(processes, listener, host, saved.entries, [TOPIC])).toEqual({
          [TOPIC]: [false, false, false],
        });
      } finally {
        await onItsClock(scheduler, host, "stop", host.shutdown());
      }
    }
  );

  test.each([
    "a move away and back",
    "the start of a second process",
    "a kill and a restart",
  ] as const)("stays off the row where the listener never had it, after %s", async (then) => {
    const sessionID = `ses_rows_never_had_${then.length}`;
    const { listener, processes, scheduler, saved, host } = await ofNoRole(sessionID);
    const hosts = [host];
    const start = async () => {
      hosts.push(await opened(processes, processes.start("p2", { offset: 2_000 }), saved));
    };
    await acted(scheduler, host, "other", () => follow(host, OTHER));
    const held = listener.holdNext(removes(OTHER), "before-apply");
    const { pending: first } = await act(scheduler, host, "open-call", () => unfollow(host, OTHER));
    await held.reached;
    const { pending: following } = await act(scheduler, host, "follow", () => follow(host, TOPIC));
    const { pending: ending } = await act(scheduler, host, "end", () => unfollow(host, TOPIC));
    if (then === "a kill and a restart") {
      processes.kill(host.process);
      hosts.shift();
      await start();
    } else {
      if (then === "the start of a second process") await start();
      const { pending: moving } = await act(scheduler, host, "move", async () => {
        if (then !== "a move away and back") return;
        await host.visit(`${sessionID}_other`, "new");
        await host.visit(sessionID, "resume");
      });
      held.release();
      const calls = Promise.allSettled([first, following, ending, moving]);
      await onItsClock(scheduler, host, "calls", calls);
    }
    try {
      for (const each of hosts) {
        expect(await seenOf(processes, listener, each, saved.entries, [TOPIC])).toEqual({
          [TOPIC]: [false, false, false],
        });
      }
    } finally {
      for (const each of hosts) await onItsClock(scheduler, each, "stop", each.shutdown());
    }
  });
});

describe("a late call of a session that the process left", () => {
  const topic = "notifications.team.rows-late-call";
  const another = "notifications.team.rows-late-call-other";
  const names = ({ op, topics }: Arrival): boolean => op === "subscribe" && topics.includes(topic);
  const follow = (host: PiHost, named: string) => host.tool("envoy_subscribe", { topics: [named] });

  test("takes no follow of another process off the row of the session that the process is in now", async () => {
    const [left, now] = ["ses_rows_late_left", "ses_rows_late_now"];
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 92 });
    const { scheduler } = processes;
    const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID: left,
      entries: [],
    });
    const lost = listener.holdNext(names, "before-apply");
    const { pending } = await act(scheduler, host, "follow", () => follow(host, topic));
    await lost.reached;
    lost.drop();
    await onItsClock(scheduler, host, "follow", pending);
    await acted(scheduler, host, "unfollow", () =>
      host.tool("envoy_unsubscribe", { topics: [topic] })
    );
    await acted(scheduler, host, "leave", () => host.visit(now, "new"));
    const other = await opened(processes, processes.start("p2", { offset: 2_000 }), {
      sessionID: now,
      entries: [],
    });
    try {
      await acted(scheduler, other, "follow", () => follow(other, topic));
      const before = registered(listener, now, topic);
      await scheduler.advance(21_000);
      await acted(scheduler, host, "another-follow", () => follow(host, another));
      await scheduler.settle();
      expect({
        before,
        after: registered(listener, now, topic),
        another: registered(listener, now, another),
      }).toEqual({ before: true, after: true, another: true });
    } finally {
      await scheduler.settled("p1's shutdown", host.shutdown());
      await scheduler.settled("p2's shutdown", other.shutdown());
    }
  });

  test.each([
    ["never followed it", false],
    ["followed it", true],
  ] as const)(
    "goes off the row again once the process is back, where it %s in the session between",
    async (_case, inOther) => {
      const left = `ses_rows_late_back_${inOther}`;
      const listener = createListenerModel();
      const processes = useSimProcesses(listener, entry, { seed: 93 });
      const { scheduler } = processes;
      const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
        sessionID: left,
        entries: [],
      });
      const move = async (what: string, id: string, reason: "new" | "resume") => {
        const { pending } = await act(scheduler, host, what, () => host.visit(id, reason));
        await onItsClock(scheduler, host, what, pending);
      };
      try {
        const late = listener.holdNext(names, "before-apply");
        const { pending } = await act(scheduler, host, "follow", () => follow(host, topic));
        await late.reached;
        late.drop();
        await onItsClock(scheduler, host, "follow", pending);
        await acted(scheduler, host, "unfollow", () =>
          host.tool("envoy_unsubscribe", { topics: [topic] })
        );
        await move("leave", `${left}_between`, "new");
        if (inOther) await acted(scheduler, host, "follow-there", () => follow(host, topic));
        await move("return", left, "resume");
        const row = [registered(listener, left, topic)];
        listener.seedRow(left, [...(listener.row(left)?.topics ?? []), topic]);
        row.push(registered(listener, left, topic));
        await scheduler.advance(DEFAULT_HEARTBEAT_MS);
        await takeDueTimers(scheduler, "p1");
        await scheduler.settle();
        row.push(registered(listener, left, topic));
        expect(row).toEqual([false, true, false]);
      } finally {
        await scheduler.settled("p1's shutdown", host.shutdown());
      }
    }
  );
});

describe("a session whose messages envoy-agent brought before, and whose plugin brings them again", () => {
  const KEPT = "notifications.team.rows-way-kept";
  const LEFT = "notifications.team.rows-way-left";
  const NEW = "notifications.team.rows-way-new";
  const ALL = [KEPT, LEFT, NEW];
  const STAYS = [true, true, true];
  const GONE = [false, false, false];

  const returning = (
    sessionID: string,
    seed: number,
    asked: Record<string, unknown> | string,
    row: readonly string[]
  ) => {
    const inbox = `notifications.agent.${sessionID}`;
    const file = join(scratch(), "envoy-asked.json");
    writeFileSync(file, typeof asked === "string" ? asked : JSON.stringify(asked));
    process.env.ENVOY_ASKED_FILE = file;
    const listener = createListenerModel();
    listener.seedRow(sessionID, [inbox, ...row]);
    const entries: unknown[] = [
      recordEntry(sessionID, "follow-change", {
        operation: "replace",
        topics: [inbox, KEPT, LEFT],
        asked: [KEPT, LEFT],
        rowTaken: true,
      }),
    ];
    const processes = useSimProcesses(listener, entry, { seed });
    return {
      listener,
      entries,
      processes,
      scheduler: processes.scheduler,
      file,
      fileNow: () => JSON.parse(readFileSync(file, "utf8")) as unknown,
      start: (name: string, offset: number) =>
        booted(processes, processes.start(name, { offset }), { sessionID, entries }),
    };
  };

  test("what another process is asked for while the plugin makes its list new counts at the next start, also for a topic that the agent left there", async () => {
    const sessionID = "ses_rows_way_beside";
    const AGAIN = "notifications.team.rows-way-again";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 145 });
    const { scheduler } = processes;
    const entries: unknown[] = [];
    let asks = 0;
    const ask = (host: PiHost, tool: string, topic: string) => {
      asks += 1;
      return acted(scheduler, host, `${tool} ${asks}`, () => host.tool(tool, { topics: [topic] }));
    };
    const start = (name: string, offset: number) =>
      booted(processes, processes.start(name, { offset }), { sessionID, entries });
    const { host: first, started } = await start("p1", 1_000);
    await scheduler.settled("p1's session start", started);
    for (const topic of [KEPT, LEFT, AGAIN]) await ask(first, "envoy_subscribe", topic);
    await scheduler.advance(10_000);
    const file = join(scratch(), "envoy-asked.json");
    writeFileSync(file, JSON.stringify({ topics: [], leaving: [AGAIN] }));
    utimesSync(file, first.process.now() / 1_000, first.process.now() / 1_000);
    process.env.ENVOY_ASKED_FILE = file;
    await scheduler.advance(10_000);
    const reading = listener.holdNext(
      ({ process, op }) => process === "p2" && op === "read",
      "before-apply"
    );
    const { host: second, started: making } = await start("p2", 2_000);
    await reading.reached;
    for (const topic of [NEW, AGAIN]) await ask(first, "envoy_subscribe", topic);
    await ask(first, "envoy_unsubscribe", LEFT);
    reading.release();
    await scheduler.settled("p2's session start", making);
    for (const { process } of [first, second]) {
      await scheduler.settle();
      processes.kill(process);
    }
    await scheduler.settle();
    const { host: third, started: again } = await start("p3", 3_000);
    await scheduler.settled("p3's session start", again);
    try {
      expect(await seenOf(processes, listener, third, entries, [...ALL, AGAIN])).toEqual({
        [KEPT]: STAYS,
        [LEFT]: GONE,
        [NEW]: STAYS,
        [AGAIN]: STAYS,
      });
    } finally {
      await scheduler.settled("p3's shutdown", third.shutdown());
    }
  });

  test("a topic that the agent left there does not come back, one that it followed there stays and its mail shows, and a later start keeps what the agent did since", async () => {
    const sessionID = "ses_rows_way_back";
    const { listener, entries, processes, scheduler, fileNow, start } = returning(
      sessionID,
      141,
      { topics: [NEW], role: "reviewer", instance: "instance-1" },
      [KEPT, NEW]
    );
    const { host: first, started } = await start("p1", 1_000);
    await scheduler.settled("p1's session start", started);
    const atFirst = await seenOf(processes, listener, first, entries, ALL);
    mail(first, "rows-way-mail", 7, first.process.now(), NEW);
    await takeEveryFrame(scheduler, first);
    const shown = first.fixture.deliveries.filter((delivery) =>
      JSON.stringify(delivery).includes("rows-way-mail")
    ).length;
    const marked = fileNow();
    await acted(scheduler, first, "unfollow", () =>
      first.tool("envoy_unsubscribe", { topics: [NEW] })
    );
    await acted(scheduler, first, "follow", () =>
      first.tool("envoy_subscribe", { topics: [LEFT] })
    );
    processes.kill(first.process);

    const { host: second, started: again } = await start("p2", 2_000);
    await scheduler.settled("p2's session start", again);
    try {
      const atSecond = await seenOf(processes, listener, second, entries, ALL);

      expect({ atFirst, shown, marked, atSecond }).toEqual({
        atFirst: { [KEPT]: STAYS, [LEFT]: GONE, [NEW]: STAYS },
        shown: 1,
        marked: { role: "reviewer", instance: "instance-1", taken_over: true },
        atSecond: { [KEPT]: STAYS, [LEFT]: STAYS, [NEW]: GONE },
      });
    } finally {
      await scheduler.settled("p2's shutdown", second.shutdown());
    }
  });

  test("a topic that the agent was leaving there, and that the listener still has, is taken off the listener's row", async () => {
    const sessionID = "ses_rows_way_leaving";
    const { listener, entries, processes, scheduler, start } = returning(
      sessionID,
      142,
      { topics: [NEW], leaving: [LEFT] },
      ALL
    );
    const { host, started } = await start("p1", 1_000);
    await scheduler.settled("p1's session start", started);
    try {
      expect(await seenOf(processes, listener, host, entries, ALL)).toEqual({
        [KEPT]: STAYS,
        [LEFT]: GONE,
        [NEW]: STAYS,
      });
    } finally {
      await scheduler.settled("p1's shutdown", host.shutdown());
    }
  });

  test.each([
    ["ses_rows_way_borrowed", "", { topics: [NEW] }],
    ["ses_rows_way_damaged", ", also where the words of the file are damaged", '{"topics":["'],
  ])(
    "%s: a topic that was there only for a role, and that the agent followed by itself there, stays at the next start and in the row after the stop%s",
    async (sessionID, _, asked) => {
      const { listener, entries, processes, scheduler, start } = returning(sessionID, 144, asked, [
        KEPT,
        NEW,
      ]);
      entries.push({
        type: "custom",
        customType: BORROWED_FOLLOWS_ENTRY,
        data: { sessionID, bySubagents: [], byRole: [NEW] },
      });
      const { host, started } = await start("p1", 1_000);
      await scheduler.settled("p1's session start", started);
      const seen = await seenOf(processes, listener, host, entries, ALL).finally(() =>
        scheduler.settled("p1's shutdown", host.shutdown())
      );

      expect({ seen, row: listener.row(sessionID)?.topics.includes(NEW) }).toEqual({
        seen: { [KEPT]: STAYS, [LEFT]: GONE, [NEW]: STAYS },
        row: true,
      });
    }
  );

  test("where the listener does not answer, the saved list and the file stay as they are, and a later try does it", async () => {
    const sessionID = "ses_rows_way_no_answer";
    const asked = { topics: [NEW] };
    const { listener, entries, processes, scheduler, fileNow, start } = returning(
      sessionID,
      143,
      asked,
      [KEPT, NEW]
    );
    let isDown = true;
    listener.holdEvery(
      ({ op }) => op === "read" && isDown,
      "before-apply",
      (hold) => hold.fail(503)
    );
    const { host, started } = await start("p1", 1_000);
    await scheduler.settled("p1's session start", started);
    await scheduler.advance(DEFAULT_HEARTBEAT_MS);
    await takeDueTimers(scheduler, "p1");
    const saved = savedIn(entries).state?.topics ?? [];
    const meanwhile = { saved: ALL.map((topic) => saved.includes(topic)), file: fileNow() };
    const tooEarly = await acted(scheduler, host, "early unfollow", () =>
      host.tool("envoy_unsubscribe", { topics: [NEW] }).then(JSON.stringify, String)
    );
    isDown = false;
    try {
      const seen = await seenOf(processes, listener, host, entries, ALL);

      expect(tooEarly).toContain("nothing changed; try again in a minute");
      expect({ meanwhile, seen, file: fileNow() }).toEqual({
        meanwhile: { saved: [true, true, false], file: asked },
        seen: { [KEPT]: STAYS, [LEFT]: GONE, [NEW]: STAYS },
        file: { taken_over: true },
      });
    } finally {
      await scheduler.settled("p1's shutdown", host.shutdown());
    }
  });

  test("where the listener answers only a later try, a follow in this process waits for its list, and what another process was asked for before that counts at the next start", async () => {
    const sessionID = "ses_rows_way_own_words";
    const OWN = "notifications.team.rows-way-own";
    const { listener, entries, processes, scheduler, start } = returning(
      sessionID,
      147,
      { topics: [] },
      [KEPT]
    );
    const file = process.env.ENVOY_ASKED_FILE;
    process.env.ENVOY_ASKED_FILE = undefined;
    const { host: first, started } = await start("p1", 1_000);
    await scheduler.settled("p1's session start", started);
    process.env.ENVOY_ASKED_FILE = file;
    let isDown = true;
    listener.holdEvery(
      ({ process, op }) => process === "p2" && op === "read" && isDown,
      "before-apply",
      (hold) => hold.fail(503)
    );
    const { host: second, started: making } = await start("p2", 2_000);
    await scheduler.settled("p2's session start", making);
    await acted(scheduler, first, "follow", () => first.tool("envoy_subscribe", { topics: [NEW] }));
    const { pending: own } = await act(scheduler, second, "own follow", () =>
      second.tool("envoy_subscribe", { topics: [OWN] })
    );
    await scheduler.settle();
    const meanwhile = savedIn(entries).state?.topics.includes(OWN);
    isDown = false;
    await onItsClock(scheduler, second, "own follow", own);
    for (const { process } of [first, second]) {
      await scheduler.settle();
      processes.kill(process);
    }
    await scheduler.settle();
    const { host: third, started: again } = await start("p3", 3_000);
    await scheduler.settled("p3's session start", again);
    try {
      const seen = await seenOf(processes, listener, third, entries, [KEPT, NEW, OWN]);
      expect({ meanwhile, seen }).toEqual({
        meanwhile: false,
        seen: { [KEPT]: STAYS, [NEW]: STAYS, [OWN]: STAYS },
      });
    } finally {
      await scheduler.settled("p3's shutdown", third.shutdown());
    }
  });

  test("where the file cannot be read, an unfollow is refused until a later try has made the list", async () => {
    const sessionID = "ses_rows_way_unreadable";
    const { listener, entries, processes, scheduler, file, start } = returning(
      sessionID,
      146,
      { topics: [NEW] },
      [KEPT, NEW]
    );
    renameSync(file, `${file}.aside`);
    mkdirSync(file);
    const { host, started } = await start("p1", 1_000);
    await scheduler.settled("p1's session start", started);
    const tooEarly = await acted(scheduler, host, "early unfollow", () =>
      host.tool("envoy_unsubscribe", { topics: [NEW] }).then(JSON.stringify, String)
    );
    rmdirSync(file);
    renameSync(`${file}.aside`, file);
    const seen = await seenOf(processes, listener, host, entries, ALL).finally(() =>
      scheduler.settled("p1's shutdown", host.shutdown())
    );

    expect(tooEarly).toContain("nothing changed; try again in a minute");
    expect(seen).toEqual({ [KEPT]: STAYS, [LEFT]: GONE, [NEW]: STAYS });
  });
});
