import { describe, expect, test } from "bun:test";
import { DEFAULT_HEARTBEAT_MS } from "@legion/envoy-client/envoy-settings";
import {
  mockScheduledFileSystem,
  mockScheduledTimers,
  type Scheduler,
} from "@legion/envoy-client/test/harness-scheduler";
import {
  type Arrival,
  createListenerModel,
  type ListenerModel,
} from "@legion/envoy-client/test/listener-model";
import type { EnvoyModule } from "../test/envoy-module";
import { useExtensionHarness } from "../test/extension-harness";
import {
  act,
  acted,
  dispatchRemoval,
  opened,
  type PiHost,
  type SimProcesses,
  savedIn,
  takeDueTimers,
  takeFrame,
  useSimProcesses,
} from "../test/process-scope";

mockScheduledFileSystem();
mockScheduledTimers();
const entry: EnvoyModule = await import("./envoy.ts?tester-five");

useExtensionHarness();

const SUBSCRIBE = "http://listener/v1/interests/subscribe";
const UNSUBSCRIBE = "http://listener/v1/interests/unsubscribe";
const T = "notifications.dispatch.issue.INFRA.INFRA-81";
const TEAM = "notifications.team.tester-five";
const OTHER = "notifications.team.tester-five-other";

const names =
  (op: Arrival["op"], topic: string) =>
  (arrival: Arrival): boolean =>
    arrival.op === op && arrival.topics.includes(topic);
const givesBack = ({ op, topics }: Arrival): boolean =>
  op === "unsubscribe" && topics.some((topic) => topic.startsWith("notifications.role."));
const onRow = (listener: ListenerModel, sessionID: string, topic: string): boolean =>
  listener.row(sessionID)?.topics.includes(topic) ?? false;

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

async function beat({ scheduler }: SimProcesses, process: string): Promise<void> {
  await scheduler.advance(DEFAULT_HEARTBEAT_MS);
  await takeDueTimers(scheduler, process);
}

function recordedListener() {
  const model = createListenerModel();
  const handBacks: string[] = [];
  const listener: ListenerModel = {
    ...model,
    fetchFor: (process) => {
      const inner = model.fetchFor(process);
      return Object.assign(
        (...[input, init]: Parameters<typeof fetch>) => {
          const body = typeof init?.body === "string" ? init.body : "";
          if (String(input).endsWith("/unsubscribe") && body.includes("notifications.role."))
            handBacks.push(body);
          return inner(input, init);
        },
        { preconnect: fetch.preconnect }
      );
    },
  };
  return { listener, handBacks };
}

const post = (listener: ListenerModel, url: string, body: string) =>
  listener.fetchFor("late")(url, { method: "POST", body });

const claimOn = (scheduler: Scheduler, host: PiHost) => {
  let claims = 0;
  return async (role: string) => {
    claims += 1;
    const { pending } = await act(scheduler, host, `claim-${claims}-${role}`, () =>
      host.tool("envoy_role_set", { role })
    );
    return await onItsClock(
      scheduler,
      host,
      `claim of ${role}`,
      pending.then(
        ({ isError }) => isError !== true,
        () => false
      )
    );
  };
};

describe("a role that a session gives up", () => {
  test.each(["moves to another role", "stops"] as const)(
    "is free at the listener when the session %s after its second claim landed without an answer",
    async (end) => {
      const sessionID = `ses_five_number_${end.length}`;
      const { listener } = recordedListener();
      const processes = useSimProcesses(listener, entry, { seed: 501 });
      const { scheduler } = processes;
      const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
        sessionID,
        entries: [],
      });
      const claim = claimOn(scheduler, host);
      expect(await claim("alpha")).toBe(true);
      const first = listener.roleClaim("alpha");
      await post(
        listener,
        UNSUBSCRIBE,
        JSON.stringify({
          session_id: sessionID,
          client_instance_id: first?.clientInstanceID,
          topics: listener.row(sessionID)?.topics.filter((topic) => topic.includes("role.")),
        })
      );
      expect(listener.roleClaim("alpha")).toBeUndefined();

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
      for (let each = 0; each < 3 && lost === 0; each += 1) await beat(processes, "p1");
      await scheduler.advance(30_000);
      await takeDueTimers(scheduler, "p1");
      isLosing = false;
      await beat(processes, "p1");
      await beat(processes, "p1");
      const again = listener.roleClaim("alpha")?.holder;

      if (end === "stops") await onItsClock(scheduler, host, "shutdown", host.shutdown());
      else expect(await claim("writer")).toBe(true);
      await scheduler.settle();
      const left = listener.roleClaim("alpha")?.holder;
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
    "is held by the session that took it back, when its old hand-back lands late and the repeat ended with %s",
    async (_, status) => {
      const sessionID = `ses_five_repeat_${status}`;
      const { listener, handBacks } = recordedListener();
      const processes = useSimProcesses(listener, entry, { seed: 502 });
      const { scheduler } = processes;
      const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
        sessionID,
        entries: [],
      });
      const claim = claimOn(scheduler, host);
      let answer: "none" | "status" | "real" = "none";
      let tries = 0;
      listener.holdEvery(givesBack, "before-apply", (hold) => {
        if (answer === "real") return hold.release();
        tries += 1;
        if (answer === "none" || (status === 429 && tries === 1)) return hold.drop();
        hold.fail(status);
      });
      try {
        expect(await claim("alpha")).toBe(true);
        expect(await claim("writer")).toBe(true);
        await scheduler.settle();
        const old = handBacks.length;
        answer = "status";
        tries = 0;
        const isClaimedWhileOpen = await claim("alpha");
        const open = handBacks.slice();
        for (const body of open) await post(listener, UNSUBSCRIBE, body);
        answer = "real";
        if (!isClaimedWhileOpen) expect(await claim("alpha")).toBe(true);
        for (const body of open) await post(listener, UNSUBSCRIBE, body);

        expect({
          hadHandBack: old > 0,
          hadRepeat: open.length > old,
          isClaimedWhileOpen,
          holder: listener.roleClaim("alpha")?.holder,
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

describe("what a session follows", () => {
  test.each([
    ["is left for another session", true],
    ["runs", false],
  ] as const)(
    "a person's removal behind a follow that waits, where the host %s",
    async (_, isLeft) => {
      const sessionID = `ses_five_waiting_${isLeft}`;
      const { listener } = recordedListener();
      const processes = useSimProcesses(listener, entry, { seed: 503 });
      const { scheduler } = processes;
      const entries: unknown[] = [];
      const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
        sessionID,
        entries,
      });
      try {
        await acted(scheduler, host, "follow", () => host.tool("envoy_subscribe", { topics: [T] }));
        const held = listener.holdNext(names("subscribe", TEAM), "before-apply");
        const { pending: first } = await act(scheduler, host, "first", () =>
          host.tool("envoy_subscribe", { topics: [TEAM] })
        );
        await held.reached;
        const askedAt = host.process.now();
        await scheduler.advance(3_000);
        const { pending: second } = await act(scheduler, host, "second", () =>
          host.tool("envoy_subscribe", { topics: [TEAM, T] })
        );
        const ended = Promise.allSettled([first, second]);
        await scheduler.inject("p1:request", () =>
          dispatchRemoval(host, "tester-five-removal", 9, askedAt, [T])
        );
        await takeFrame(scheduler, host);
        const away = isLeft
          ? (await act(scheduler, host, "visit", () => host.visit(`${sessionID}_b`, "new"))).pending
          : undefined;
        held.release();
        await onItsClock(scheduler, host, "calls", Promise.all([ended, away]));
        if (isLeft) await acted(scheduler, host, "back", () => host.visit(sessionID, "resume"));
        await beat(processes, "p1");
        const followed = await scheduler.settled("the followed topics", host.followed());

        expect({
          followed: followed.includes(T),
          row: onRow(listener, sessionID, T),
          saved: savedIn(entries).state?.topics.includes(T) ?? false,
        }).toEqual({ followed: !isLeft, row: !isLeft, saved: !isLeft });
      } finally {
        await onItsClock(scheduler, host, "shutdown", host.shutdown());
      }
    }
  );

  test("a topic unfollowed beside a repeated follow of it stays gone after a restart, though the listener refused the unfollow", async () => {
    const sessionID = "ses_five_beside";
    const { listener } = recordedListener();
    const processes = useSimProcesses(listener, entry, { seed: 504 });
    const { scheduler } = processes;
    const entries: unknown[] = [];
    const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries,
    });
    await acted(scheduler, host, "follow", () => host.tool("envoy_subscribe", { topics: [TEAM] }));
    const held = listener.holdNext(names("subscribe", OTHER), "before-apply");
    const failing = listener.holdNext(names("unsubscribe", TEAM), "before-apply");
    const { pending } = await act(scheduler, host, "both", () =>
      Promise.all([
        host.tool("envoy_subscribe", { topics: [TEAM, OTHER] }),
        host.tool("envoy_unsubscribe", { topics: [TEAM] }),
      ])
    );
    await held.reached;
    await scheduler.settle();
    held.release();
    await failing.reached;
    failing.fail(400);
    await onItsClock(scheduler, host, "both calls", pending);
    await onItsClock(scheduler, host, "shutdown", host.shutdown());
    const next = await opened(processes, processes.start("p2", { offset: 2_000 }), {
      sessionID,
      entries,
    });
    try {
      await beat(processes, "p2");
      const followed = await scheduler.settled("the followed topics", next.followed());

      expect({
        team: followed.includes(TEAM),
        row: onRow(listener, sessionID, TEAM),
        other: followed.includes(OTHER),
      }).toEqual({ team: false, row: false, other: true });
    } finally {
      await onItsClock(scheduler, next, "shutdown", next.shutdown());
    }
  });

  async function unfollowedAfterALostTry(
    processes: SimProcesses,
    listener: ListenerModel,
    a: string
  ) {
    const { scheduler } = processes;
    const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID: a,
      entries: [],
    });
    const firstTry = listener.holdNext(names("subscribe", TEAM), "before-apply");
    const { pending } = await act(scheduler, host, "follow", () =>
      host.tool("envoy_subscribe", { topics: [TEAM] })
    );
    const { topics } = await firstTry.reached;
    firstTry.drop();
    await onItsClock(scheduler, host, "follow", pending);
    await acted(scheduler, host, "unfollow", () =>
      host.tool("envoy_unsubscribe", { topics: [TEAM] })
    );
    return { host, late: JSON.stringify({ session_id: a, topics }) };
  }

  test("a try without an answer in one session takes no topic off the row of the next one", async () => {
    const [a, b] = ["ses_five_mark_a", "ses_five_mark_b"];
    const { listener } = recordedListener();
    const processes = useSimProcesses(listener, entry, { seed: 505 });
    const { scheduler } = processes;
    const { host } = await unfollowedAfterALostTry(processes, listener, a);
    await acted(scheduler, host, "visit", () => host.visit(b, "new"));
    const other = await opened(processes, processes.start("p2", { offset: 2_000 }), {
      sessionID: b,
      entries: [],
    });
    try {
      await acted(scheduler, other, "follow", () =>
        other.tool("envoy_subscribe", { topics: [TEAM] })
      );
      const row = [onRow(listener, b, TEAM)];
      await scheduler.advance(21_000);
      await acted(scheduler, host, "another follow", () =>
        host.tool("envoy_subscribe", { topics: [OTHER] })
      );
      await scheduler.settle();
      row.push(onRow(listener, b, TEAM));
      expect(row).toEqual([true, true]);
    } finally {
      await onItsClock(scheduler, host, "shutdown", host.shutdown());
      await onItsClock(scheduler, other, "shutdown", other.shutdown());
    }
  });

  test("a try without an answer still counts when the host comes back to the session that made it", async () => {
    const [a, b] = ["ses_five_back_a", "ses_five_back_b"];
    const { listener } = recordedListener();
    const processes = useSimProcesses(listener, entry, { seed: 506 });
    const { scheduler } = processes;
    const { host, late } = await unfollowedAfterALostTry(processes, listener, a);
    try {
      await acted(scheduler, host, "visit", () => host.visit(b, "new"));
      await acted(scheduler, host, "back", () => host.visit(a, "resume"));
      const row = [onRow(listener, a, TEAM)];
      await post(listener, SUBSCRIBE, late);
      row.push(onRow(listener, a, TEAM));
      await scheduler.advance(21_000);
      await acted(scheduler, host, "another follow", () =>
        host.tool("envoy_subscribe", { topics: [OTHER] })
      );
      await scheduler.settle();
      await beat(processes, "p1");
      row.push(onRow(listener, a, TEAM));
      expect(row).toEqual([false, true, false]);
    } finally {
      await onItsClock(scheduler, host, "shutdown", host.shutdown());
    }
  });
});
