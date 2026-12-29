import { afterEach, describe, expect, jest, test } from "bun:test";
import { BUS_UNANSWERED_PREFIX, ROLE_TOPIC_PREFIX } from "@legion/contracts";
import { messageFor } from "@legion/envoy-client/errors";
import type { RegistrationVisit } from "@legion/envoy-client/registration-lane";
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer";
import {
  EnvoyApiError,
  type EnvoyClient,
  type Interest,
  type RoleInfo,
  type SetRoleInput,
  type SetRoleResult,
  type SubscribeInput,
  type SubscribeResult,
  type UnsubscribeInput,
} from "@legion/envoy-client/transport";
import {
  createRegistrationState,
  type DialLimit,
  type RegistrationInput,
  type RegistrationState,
  type RoleClaimOutcome,
} from "./registration-state";
import { createFixtureRoleTopics as createRoleTopicFollows, roleFixtureOf } from "../test/role-owner-fixture";
import { type RoleTopicFollows, readRoleTopics } from "./role-topics";
import type { RoleAuthorityEvent } from "./role-authority";
import type { SessionInbound } from "./session-inbound";
import { taskWasAbandoned } from "./task-queue";

afterEach(() => {
  jest.useRealTimers();
});

const expectAbandoned = async (running: Promise<unknown>): Promise<void> => {
  await running.then(
    () => {
      throw new Error("the task settled instead of being abandoned at its deadline");
    },
    (error: unknown) => {
      expect(taskWasAbandoned(error)).toBe(true);
    }
  );
};

const ALPHA = `${ROLE_TOPIC_PREFIX}alpha`;
const BETA = `${ROLE_TOPIC_PREFIX}beta`;
const CONTROLLER_NOTICE = "notifications.legion.ACME.controller";

const interestFor = (sessionID: string): Interest => ({
  session_id: sessionID,
  machine_id: "machine-1",
  dir: "/w",
  topics: [],
});

const grantFor = (sessionID: string, warnings: readonly string[] = []): SetRoleResult => ({
  claimed: true,
  interest: interestFor(sessionID),
  warnings,
});

const subscribeResultFor = (sessionID: string): SubscribeResult => ({
  ...interestFor(sessionID),
  delivery: consumerDelivery(sessionID),
});

const registrationFor = (sessionID: string): RegistrationInput => ({
  sessionID,
  directory: "/w",
  topics: [`agent.${sessionID}`],
  port: 0,
  title: "a pane",
  driving: false,
  selfSubscribed: true,
  plugin: { name: "@sjawhar/pi-envoy", version: "13.9.0" },
  delivery: { consumer: true, epoch: "epoch-1" },
});

const notUsed = (name: string) => (): never => {
  throw new Error(`the fake listener client has no ${name}`);
};

interface RoleClaimRecord {
  readonly role: string;
  readonly sessionID: string;
  readonly clientInstanceID: string;
}

const apiError = (status: number, body: Record<string, unknown> = {}): EnvoyApiError =>
  new EnvoyApiError({
    method: "GET",
    url: "/v1/roles/alpha",
    status,
    responseBody: JSON.stringify({ error: "no live holder", ...body }),
  });

const busOutageAnswer = (status: number): EnvoyApiError =>
  new EnvoyApiError({
    method: "POST",
    url: "/v1/interests/unsubscribe",
    status,
    responseBody: JSON.stringify({
      error: `${BUS_UNANSWERED_PREFIX}: set the filter of ses_a's session consumer: bus: NATS is reconnecting`,
    }),
  });

interface HarnessControl {
  open: string;
  deadlineMs: number;
  subscribe: (input: SubscribeInput) => Promise<SubscribeResult>;
  setRole: (input: SetRoleInput) => Promise<SetRoleResult>;
  getRole: (role: string) => Promise<RoleInfo>;
  getInterest: (sessionID: string) => Promise<Interest>;
  unsubscribe: (input: UnsubscribeInput) => Promise<void>;
  dial: (limit?: DialLimit) => Promise<SessionInbound>;
  connect: (dial: () => Promise<SessionInbound>) => Promise<SessionInbound>;
  subscribeTopic: (topic: string, connect: () => Promise<SessionInbound>) => Promise<boolean>;
}

interface Harness {
  readonly state: RegistrationState;
  readonly control: HarnessControl;
  readonly notices: { readonly message: string; readonly level: string }[];
  readonly warnings: { readonly message: string; readonly context: unknown }[];
  readonly closedSubjects: string[];
  readonly closedConnections: string[];
  readonly roleEntries: RoleClaimRecord[];
  readonly subscribedTopics: string[];
  readonly registrations: SubscribeInput[];
  readonly handBacks: string[];
  readonly releases: UnsubscribeInput[];
  readonly deregistrations: {
    readonly sessionID: string;
    readonly clientInstanceID: string | undefined;
    readonly timeoutMs?: number;
  }[];
  readonly claims: SetRoleInput[];
  readonly fakeConnection: (name: string) => SessionInbound;
  readonly oweCleanup: () => void;
  readonly finishCleanup: () => void;
  readonly hold: (role: string, id: string) => Promise<RoleClaimOutcome | undefined>;
}

function createHarness(
  roleTopics: RoleTopicFollows = createRoleTopicFollows({
    roleTopics: readRoleTopics(undefined),
    follow: () => [],
    owns: () => false,
  })
): Harness {
  const notices: { readonly message: string; readonly level: string }[] = [];
  const warnings: { readonly message: string; readonly context: unknown }[] = [];
  const closedSubjects: string[] = [];
  const closedConnections: string[] = [];
  const roleEntries: RoleClaimRecord[] = [];
  const subscribedTopics: string[] = [];
  const registrations: SubscribeInput[] = [];
  const handBacks: string[] = [];
  const releases: UnsubscribeInput[] = [];
  const deregistrations: {
    readonly sessionID: string;
    readonly clientInstanceID: string | undefined;
    readonly timeoutMs?: number;
  }[] = [];
  const claims: SetRoleInput[] = [];

  const fakeConnection = (name: string): SessionInbound =>
    ({
      close: async (): Promise<void> => {
        closedConnections.push(name);
      },
    }) as unknown as SessionInbound;

  let visit: RegistrationVisit = { session: "" };
  const control: HarnessControl = {
    get open() {
      return visit.session;
    },
    set open(session: string) {
      if (visit.session !== session) {
        visit = { session };
        fixture.transition({ kind: "arrival", session });
      }
    },
    deadlineMs: 60_000,
    subscribe: async (input) => subscribeResultFor(input.sessionID),
    setRole: async () => grantFor("ses_a"),
    getRole: async (role) => ({ role, holder: "", last_seen: 1, state: "gone" }),
    getInterest: async (sessionID) => interestFor(sessionID),
    unsubscribe: async () => {},
    dial: async () => fakeConnection("one"),
    connect: (dial) => dial(),
    subscribeTopic: async () => true,
  };

  const client: EnvoyClient = {
    subscribe: async (input) => {
      registrations.push(input);
      return control.subscribe(input);
    },
    unsubscribe: async (input) => {
      releases.push(input);
      for (const topic of input.topics) handBacks.push(`${topic}@${input.sessionID}`);
      await control.unsubscribe(input);
    },
    getInterest: async (sessionID) => control.getInterest(sessionID),
    send: notUsed("send"),
    publish: notUsed("publish"),
    unregisterSession: async (input) => {
      deregistrations.push({
        sessionID: input.sessionID,
        clientInstanceID: input.clientInstanceID,
        ...(input.timeoutMs === undefined ? {} : { timeoutMs: input.timeoutMs }),
      });
    },
    setRole: async (input) => {
      claims.push(input);
      return control.setRole(input);
    },
    getRole: async (role) => control.getRole(role),
    listSessions: notUsed("listSessions"),
  };
  const fixture = roleFixtureOf(roleTopics);
  const transition = (event: RoleAuthorityEvent) => fixture.transition(event);
  fixture.observeEffects((effects, event) => {
    for (const effect of effects)
      if (effect.kind === "unfollow" && event.kind !== "arrival") closedSubjects.push(effect.subject);
    state.applyEffects(effects);
  });

  const state = createRegistrationState({
    owner: () => fixture.owner,
    transition,
    client: () => client,
    sessionOpen: (id) => id === control.open,
    visit: () => visit,
    stopping: () => false,
    deadlineMs: () => control.deadlineMs,
    notify: (message, level) => notices.push({ message, level }),
    log: { warn: (message, context) => warnings.push({ message, context }) },
    appendRoleClaimEntry: (claim) => roleEntries.push(claim),
    dial: (limit) => control.dial(limit),
    connect: (dial) => control.connect(dial),
    subscribeTopic: (topic, connect) => {
      subscribedTopics.push(topic);
      return control.subscribeTopic(topic, connect);
    },
    closeSubjects: (session, subjects) => { transition({ kind: "noticeEnded", session, subjects }); },
    taskAbandoned: (_queue, actor) => { transition({ kind: "deadline", actor }); },
    taskEnded: (_queue, actor, session) => { transition({ kind: "taskEnd", actor, session }); },
    roleTopics,
  });
  fixture.observeNotices(() => {
    const owner = state.pluginRoleOwner();
    return owner === undefined ? {} : { [owner]: state.pluginRoleSubjects() };
  });
  const endUnwantedRole = state.endUnwantedRole;
  const continues = state.holdContinues;
  const contextFor = (session: string, role: string | null | undefined, lineage: readonly string[]) => {
    fixture.lineage.set(session, lineage);
    transition({ kind: "transcript", session, role });
  };
  const modelState: RegistrationState = {
    ...state,
    endUnwantedRole: (session, role, lineage) => {
      contextFor(session, role, lineage);
      endUnwantedRole(session, role, lineage);
    },
    holdContinues: (session, role, lineage) => {
      contextFor(session, role, lineage);
      return continues(session, role, lineage);
    },
  };

  return {
    state: modelState,
    control,
    notices,
    warnings,
    closedSubjects,
    closedConnections,
    roleEntries,
    subscribedTopics,
    registrations,
    handBacks,
    releases,
    deregistrations,
    claims,
    fakeConnection,
    oweCleanup: () => fixture.oweCleanup(control.open || "ses_a"),
    finishCleanup: () => fixture.finishCleanup(control.open || "ses_a"),
    hold: async (role, id) => {
      control.open = id;
      return state.roleMoves.run(async (handle) => {
        handle.actFor(id);
        return handle.claimRole(role);
      });
    },
  };
}

describe("the serial queues", () => {
  test("runs queued tasks one at a time, in the order they were queued", async () => {
    const { state, control } = createHarness();
    control.open = "ses_a";
    const order: string[] = [];
    const started = Promise.withResolvers<void>();
    const release = Promise.withResolvers<void>();
    const queued = [
      state.passes.run(async () => {
        order.push("first in");
        started.resolve();
        await release.promise;
        order.push("first out");
        return 1;
      }),
      state.passes.run(async () => {
        order.push("second in");
        return 2;
      }),
    ];
    await started.promise;
    expect(order).toEqual(["first in"]);
    release.resolve();
    expect(await Promise.all(queued)).toEqual([1, 2]);
    expect(order).toEqual(["first in", "first out", "second in"]);
  });

  test("a task that failed does not stop the ones after it", async () => {
    const { state } = createHarness();
    const failing = state.passes.run(async () => {
      throw new Error("the listener said no");
    });
    const after = state.passes.run(async () => "settled");
    await expect(failing).rejects.toThrow("the listener said no");
    expect(await after).toBe("settled");
    await state.passes.settled();
  });

  test("a task names the session it acts for once", async () => {
    const { state, control } = createHarness();
    control.open = "ses_a";
    await expect(
      state.passes.run(async (handle) => {
        handle.actFor("ses_a");
        handle.actFor("ses_b");
        return true;
      })
    ).rejects.toThrow("already acts for session ses_a");
  });

  test("a step of a task past its deadline changes nothing", async () => {
    const { state, control } = createHarness();
    control.open = "ses_a";
    control.deadlineMs = 0;
    const release = Promise.withResolvers<void>();
    const finished = Promise.withResolvers<void>();
    let stepped = false;
    const running = state.passes.run(async (handle) => {
      handle.actFor("ses_a");
      try {
        await release.promise;
        handle.markEstablished("ses_a");
        stepped = true;
        return true;
      } finally {
        finished.resolve();
      }
    });
    await expectAbandoned(running);
    release.resolve();
    await finished.promise;
    expect(stepped).toBe(false);
    expect(state.establishedFor()).toBe("");
  });

  test("a step of a session task whose session is no longer open changes nothing", async () => {
    const { state, control } = createHarness();
    control.open = "ses_a";
    const release = Promise.withResolvers<void>();
    let stepped = false;
    const running = state.passes.run(async (handle) => {
      handle.actFor("ses_a");
      await release.promise;
      handle.markRoleSettled("ses_a");
      stepped = true;
      return true;
    });
    control.open = "ses_b";
    release.resolve();
    expect(await running).toBeUndefined();
    expect(stepped).toBe(false);
    expect(state.roleSettledSession()).toBe("");
  });

  test("a step of a no-session task runs until the deadline", async () => {
    const { state, control } = createHarness();
    control.open = "ses_elsewhere";
    const ran = await state.passes.run(async (handle) => {
      await Promise.resolve();
      handle.markEstablished("ses_unbound");
      return true;
    });
    expect(ran).toBe(true);
    expect(state.establishedFor()).toBe("ses_unbound");

    control.deadlineMs = 0;
    const release = Promise.withResolvers<void>();
    const finished = Promise.withResolvers<void>();
    let stepped = false;
    const running = state.passes.run(async (handle) => {
      try {
        await release.promise;
        handle.markEstablished("ses_late");
        stepped = true;
        return true;
      } finally {
        finished.resolve();
      }
    });
    await expectAbandoned(running);
    release.resolve();
    await finished.promise;
    expect(stepped).toBe(false);
    expect(state.establishedFor()).toBe("ses_unbound");
  });

  test("a pass the host leaves mid-pass decides nothing, with no new warning", async () => {
    const harness = createHarness();
    const { state, control, notices } = harness;
    await harness.hold("alpha", "ses_a");
    state.markRoleBoundSubjects([CONTROLLER_NOTICE], "alpha");
    state.endUnwantedRole("ses_a", null, ["ses_a"]);
    notices.length = 0;

    const release = Promise.withResolvers<void>();
    const running = state.passes.run(async (handle) => {
      handle.actFor("ses_a");
      await release.promise;
      handle.noteNoticesClosed("alpha");
      handle.markRoleSettled("ses_a");
      return true;
    });
    control.open = "ses_b";
    release.resolve();
    const decided = (await running) ?? false;
    expect(decided).toBe(false);
    expect(notices).toEqual([]);
    expect(state.roleSettledSession()).toBe("");
  });

  test("a dial a task made for a connection its session outran is closed", async () => {
    const { state, control, closedConnections, fakeConnection } = createHarness();
    control.open = "ses_a";
    const dialling = Promise.withResolvers<void>();
    const release = Promise.withResolvers<void>();
    control.dial = async () => {
      dialling.resolve();
      await release.promise;
      return fakeConnection("left-behind");
    };
    const running = state.passes.run(async (handle) => {
      handle.actFor("ses_a");
      await handle.connect();
      return true;
    });
    await dialling.promise;
    control.open = "ses_b";
    release.resolve();
    expect(await running).toBeUndefined();
    expect(closedConnections).toEqual(["left-behind"]);
  });

  test("a dial a task made for a connection its deadline outran is closed", async () => {
    const { state, control, closedConnections, fakeConnection } = createHarness();
    control.open = "ses_a";
    control.deadlineMs = 0;
    const dialling = Promise.withResolvers<void>();
    const release = Promise.withResolvers<void>();
    const finished = Promise.withResolvers<void>();
    control.dial = async () => {
      dialling.resolve();
      await release.promise;
      return fakeConnection("abandoned");
    };
    const running = state.passes.run(async (handle) => {
      handle.actFor("ses_a");
      try {
        await handle.connect();
        return true;
      } finally {
        finished.resolve();
      }
    });
    await dialling.promise;
    await expectAbandoned(running);
    release.resolve();
    await finished.promise;
    expect(closedConnections).toEqual(["abandoned"]);
  });

  test("a queued task's dial is given the task's deadline, and is told it stopped once the task was abandoned", async () => {
    const { state, control, fakeConnection } = createHarness();
    control.open = "ses_a";
    control.deadlineMs = 200;
    const given = Promise.withResolvers<DialLimit | undefined>();
    const release = Promise.withResolvers<void>();
    control.dial = async (limit) => {
      given.resolve(limit);
      await release.promise;
      return fakeConnection("limited");
    };
    jest.useFakeTimers();
    try {
      const started = performance.now();
      const running = state.passes.run(async (handle) => {
        handle.actFor("ses_a");
        await handle.connect().catch(() => undefined);
        return true;
      });
      const limit = await given.promise;
      if (limit === undefined) throw new Error("the task's dial was given no limit");
      expect(limit.deadlineAt).toBe(started + 200);
      expect(limit.stopped()).toBe(false);
      jest.advanceTimersByTime(200);
      await expectAbandoned(running);
      expect(limit.stopped()).toBe(true);
    } finally {
      jest.useRealTimers();
      release.resolve();
    }
  });

  test("a subscribe whose dial its task's session outran closes that dial and opens nothing", async () => {
    const { state, control, closedConnections, fakeConnection } = createHarness();
    control.open = "ses_a";
    const dialling = Promise.withResolvers<void>();
    const release = Promise.withResolvers<void>();
    const opened: string[] = [];
    control.dial = async () => {
      dialling.resolve();
      await release.promise;
      return fakeConnection("subscribe-dial");
    };
    control.subscribeTopic = async (topic, connect) => {
      await connect();
      opened.push(topic);
      return true;
    };
    const running = state.passes.run(async (handle) => {
      handle.actFor("ses_a");
      return await handle.subscribe("notifications.dispatch.issue.A-1");
    });
    await dialling.promise;
    control.open = "ses_b";
    release.resolve();
    expect(await running).toBeUndefined();
    expect(opened).toEqual([]);
    expect(closedConnections).toEqual(["subscribe-dial"]);
  });

  test("a session that moves while the connection is acquired opens no subject", async () => {
    const { state, control, closedConnections } = createHarness();
    control.open = "ses_a";
    const acquiring = Promise.withResolvers<void>();
    const release = Promise.withResolvers<void>();
    const opened: string[] = [];
    control.connect = async (dial) => {
      const dialled = await dial();
      acquiring.resolve();
      await release.promise;
      return dialled;
    };
    control.subscribeTopic = async (topic, connect) => {
      await connect();
      opened.push(topic);
      return true;
    };
    const running = state.passes.run(async (handle) => {
      handle.actFor("ses_a");
      return await handle.subscribe("notifications.dispatch.issue.A-1");
    });
    await acquiring.promise;
    control.open = "ses_b";
    release.resolve();
    expect(await running).toBeUndefined();
    expect(opened).toEqual([]);
    expect(closedConnections).toEqual([]);
  });

  test("a deadline that fires while the connection is acquired answers the task no connection", async () => {
    const { state, control } = createHarness();
    control.open = "ses_a";
    control.deadlineMs = 0;
    const acquiring = Promise.withResolvers<void>();
    const release = Promise.withResolvers<void>();
    const finished = Promise.withResolvers<void>();
    let watched = false;
    control.connect = async (dial) => {
      const dialled = await dial();
      acquiring.resolve();
      await release.promise;
      return dialled;
    };
    const running = state.passes.run(async (handle) => {
      handle.actFor("ses_a");
      try {
        await handle.connect();
        watched = true;
        return true;
      } finally {
        finished.resolve();
      }
    });
    await acquiring.promise;
    await expectAbandoned(running);
    release.resolve();
    await finished.promise;
    expect(watched).toBe(false);
  });

  test("a refusal latches: the session opening again does not revive the task", async () => {
    const { state, control } = createHarness();
    control.open = "ses_a";
    const refused = Promise.withResolvers<void>();
    const reopened = Promise.withResolvers<void>();
    let stepped = false;
    const running = state.passes.run(async (handle) => {
      handle.actFor("ses_a");
      await Promise.resolve();
      try {
        handle.markInboundOpen({ session: "ses_a" });
      } catch {
        refused.resolve();
      }
      await reopened.promise;
      handle.markRoleSettled("ses_a");
      stepped = true;
      return true;
    });
    control.open = "ses_b";
    await refused.promise;
    control.open = "ses_a";
    reopened.resolve();
    expect(await running).toBeUndefined();
    expect(stepped).toBe(false);
    expect(state.inboundOpenVisit()).toBeUndefined();
    expect(state.roleSettledSession()).toBe("");
  });

  test("the recovery's unregister is refused once its task is", async () => {
    const { state, control, handBacks } = createHarness();
    control.open = "ses_a";
    const read = Promise.withResolvers<void>();
    const release = Promise.withResolvers<void>();
    control.getInterest = async (sessionID) => {
      read.resolve();
      await release.promise;
      return interestFor(sessionID);
    };
    const running = state.passes.run(async (handle) => {
      handle.actFor("ses_a");
      await handle.readInterest("ses_a");
      await handle.unregisterTopics("ses_a", ["notifications.slack.channel.C1"], {
        failed: "envoy: nope",
        busUnanswered: "envoy: nope",
      });
      return true;
    });
    await read.promise;
    control.open = "ses_b";
    release.resolve();
    expect(await running).toBeUndefined();
    expect(handBacks).toEqual([]);
  });

  test("the handle unregisters a session's topics, and a failure warns in its caller's own words rather than failing the task", async () => {
    const { state, control, handBacks, warnings } = createHarness();
    control.open = "ses_a";
    const unregistered = await state.passes.run(async (handle) => {
      handle.actFor("ses_a");
      await handle.unregisterTopics("ses_a", ["notifications.slack.channel.C1"], {
        failed: "envoy: could not unregister a resumed controller's retired Slack topics",
        busUnanswered: "envoy: the bus did not answer",
      });
      control.unsubscribe = async () => {
        throw apiError(503);
      };
      await handle.unregisterTopics("ses_a", ["notifications.slack.channel.C2"], {
        failed: "envoy: could not unregister a resumed controller's retired Slack topics",
        busUnanswered: "envoy: the bus did not answer",
      });
      return true;
    });
    expect(unregistered).toBe(true);
    expect(handBacks).toEqual([
      "notifications.slack.channel.C1@ses_a",
      "notifications.slack.channel.C2@ses_a",
    ]);
    expect(warnings).toEqual([
      {
        message: "envoy: could not unregister a resumed controller's retired Slack topics",
        context: {
          sessionID: "ses_a",
          topics: ["notifications.slack.channel.C2"],
          error: messageFor(apiError(503)),
        },
      },
    ]);
  });

  test("an unregister the listener's message bus did not answer warns in the caller's words for that outage, and any other failure in its words for a failure", async () => {
    const { state, control, warnings } = createHarness();
    control.open = "ses_a";
    const words = {
      failed: "envoy: the topics were not unregistered",
      busUnanswered: "envoy: the bus did not answer the unregister",
    };
    const unanswered = busOutageAnswer(503);
    const starting = apiError(503);
    const broken = busOutageAnswer(500);
    const unreachable = new TypeError("fetch failed");
    await state.passes.run(async (handle) => {
      handle.actFor("ses_a");
      for (const [topic, error] of [
        ["notifications.slack.channel.C1", unanswered],
        ["notifications.slack.channel.C2", starting],
        ["notifications.slack.channel.C3", broken],
        ["notifications.slack.channel.C4", unreachable],
      ] as const) {
        control.unsubscribe = async () => {
          throw error;
        };
        await handle.unregisterTopics("ses_a", [topic], words);
      }
      return true;
    });

    expect(warnings).toEqual([
      {
        message: words.busUnanswered,
        context: {
          sessionID: "ses_a",
          topics: ["notifications.slack.channel.C1"],
          error: messageFor(unanswered),
        },
      },
      {
        message: words.failed,
        context: {
          sessionID: "ses_a",
          topics: ["notifications.slack.channel.C2"],
          error: messageFor(starting),
        },
      },
      {
        message: words.failed,
        context: {
          sessionID: "ses_a",
          topics: ["notifications.slack.channel.C3"],
          error: messageFor(broken),
        },
      },
      {
        message: words.failed,
        context: {
          sessionID: "ses_a",
          topics: ["notifications.slack.channel.C4"],
          error: messageFor(unreachable),
        },
      },
    ]);
  });

  test("the handle's listener reads and subscribes answer a task that still decides", async () => {
    const { state, control, subscribedTopics } = createHarness();
    control.open = "ses_a";
    control.getRole = async (role) => ({ role, holder: "ses_a", last_seen: 3, state: "live" });
    const read = await state.passes.run(async (handle) => {
      handle.actFor("ses_a");
      return {
        opened: await handle.subscribe("notifications.dispatch.issue.A-1"),
        interest: await handle.readInterest("ses_a"),
        holder: await handle.readRoleHolder("alpha"),
      };
    });
    expect(read).toEqual({
      opened: true,
      interest: {
        known: true,
        row: { session_id: "ses_a", machine_id: "machine-1", dir: "/w", topics: [] },
      },
      holder: {
        known: true,
        holder: "ses_a",
        info: { role: "alpha", holder: "ses_a", last_seen: 3, state: "live" },
      },
    });
    expect(subscribedTopics).toEqual(["notifications.dispatch.issue.A-1"]);
  });

  test("a failed listener read answers that it knows nothing rather than failing the task", async () => {
    const { state, control } = createHarness();
    control.open = "ses_a";
    control.getRole = async () => {
      throw apiError(503);
    };
    control.getInterest = async () => {
      throw apiError(503);
    };
    const read = await state.passes.run(async (handle) => {
      handle.actFor("ses_a");
      return {
        holder: await handle.readRoleHolder("alpha"),
        interest: await handle.readInterest("ses_a"),
      };
    });
    expect(read).toEqual({ holder: { known: false }, interest: { known: false } });
  });

  test("the 404 of a session with no registry row is a known answer, and any other failure is not", async () => {
    const { state, control } = createHarness();
    control.open = "ses_a";
    control.getInterest = async () => {
      throw apiError(404);
    };
    const absent = await state.passes.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.readInterest("ses_gone");
    });
    expect(absent).toEqual({ known: true, row: undefined });

    control.getInterest = async () => {
      throw apiError(503);
    };
    const unread = await state.passes.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.readInterest("ses_gone");
    });
    expect(unread).toEqual({ known: false });
  });

  test("the 404 of a lapsed holder is a known answer naming it, and one naming none answers nobody", async () => {
    const { state, control } = createHarness();
    control.open = "ses_a";
    control.getRole = async () => {
      throw apiError(404, { holder: "ses_lapsed" });
    };
    const lapsed = await state.passes.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.readRoleHolder("alpha");
    });
    expect(lapsed).toEqual({ known: true, holder: "ses_lapsed" });

    control.getRole = async () => {
      throw apiError(404);
    };
    const nobody = await state.passes.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.readRoleHolder("alpha");
    });
    expect(nobody).toEqual({ known: true, holder: undefined });
  });
});

describe("refreshRegistration", () => {
  test("carries the client instance id, takes this session's abandoned holds back, and times the registration", async () => {
    const harness = createHarness();
    const { state, control, registrations, handBacks } = harness;
    await harness.hold("alpha", "ses_a");
    state.endUnwantedRole("ses_b", null, ["ses_b"]);
    control.unsubscribe = async () => {
      throw new Error("the listener refused the hand-back");
    };
    await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.settleEndedHolds(undefined);
    });
    expect(handBacks).toEqual([`${ALPHA}@ses_a`]);
    control.unsubscribe = async () => {};

    const result = await state.refreshRegistration(registrationFor("ses_a"));
    expect(result.session_id).toBe("ses_a");
    expect(registrations).toHaveLength(1);
    expect(registrations[0]?.clientInstanceID).toBe(state.clientInstanceID);
    expect(state.clientInstanceID).toMatch(/^[0-9a-f]{32}$/);
    expect(state.registrationFresherThan("ses_a", 60_000)).toBe(true);

    await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.settleEndedHolds(undefined);
    });
    expect(handBacks).toEqual([`${ALPHA}@ses_a`, `${ALPHA}@ses_a`]);
  });

  test("leaves another session's abandoned hold where it is", async () => {
    const harness = createHarness();
    const { state, control, handBacks } = harness;
    await harness.hold("alpha", "ses_a");
    state.endUnwantedRole("ses_b", null, ["ses_b"]);
    control.unsubscribe = async () => {
      throw new Error("the listener refused the hand-back");
    };
    await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.settleEndedHolds(undefined);
    });
    control.unsubscribe = async () => {};
    handBacks.length = 0;

    await state.refreshRegistration(registrationFor("ses_other"));
    await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.settleEndedHolds(undefined);
    });
    expect(handBacks).toEqual([]);
  });

  test("a registration the listener refused is timed as no registration at all", async () => {
    const { state, control } = createHarness();
    control.subscribe = async () => {
      throw apiError(503);
    };
    await expect(state.refreshRegistration(registrationFor("ses_a"))).rejects.toBeInstanceOf(
      EnvoyApiError
    );
    expect(state.registrationFresherThan("ses_a", 60_000)).toBe(false);
  });
});

describe("registrationFresherThan", () => {
  test("answers only for the session the listener accepted, and only inside the age", async () => {
    const { state } = createHarness();
    expect(state.registrationFresherThan("ses_a", 60_000)).toBe(false);
    await state.refreshRegistration(registrationFor("ses_a"));
    expect(state.registrationFresherThan("ses_a", 60_000)).toBe(true);
    expect(state.registrationFresherThan("ses_b", 60_000)).toBe(false);
    expect(state.registrationFresherThan("ses_a", 0)).toBe(false);
  });
});

describe("deregister", () => {
  test("a deregistration with a shutdown's remaining time hands that time to the call", async () => {
    const { state, deregistrations } = createHarness();
    await state.deregister("ses_a", 750);
    expect(deregistrations).toEqual([
      { sessionID: "ses_a", clientInstanceID: state.clientInstanceID, timeoutMs: 750 },
    ]);
  });
});

describe("handBackAllHolds", () => {
  const STOP_NOT_HANDED_BACK = "envoy: the stop did not hand back a role this process held";
  const STOP_HAND_BACK_UNANSWERED =
    "envoy: the listener's message bus did not answer the stop's hand-back of a role this process held. The listener may already have freed the claim. The registry may already be without the role's topic.";
  const stopLog = () => {
    const lines: { readonly message: string; readonly context: unknown }[] = [];
    return {
      lines,
      log: { warn: (message: string, context?: unknown) => void lines.push({ message, context }) },
    };
  };

  test("hands back the role held and every hold given up, each naming this process, and changes no state", async () => {
    const harness = createHarness();
    const { state, control, releases } = harness;
    await harness.hold("alpha", "ses_a");
    control.unsubscribe = async () => {
      throw new Error("listener failed");
    };
    await state.adoptClaimAfterSessionMoved(BETA, "ses_b", ALPHA, "ses_a");
    const gamma = `${ROLE_TOPIC_PREFIX}gamma`;
    state.recordClaimAfterDeadline(gamma, "ses_c");
    control.unsubscribe = async () => {};
    releases.length = 0;

    await state.handBackAllHolds(stopLog().log);

    expect(
      releases.map(({ sessionID, topics, clientInstanceID }) => ({
        sessionID,
        topics,
        clientInstanceID,
      }))
    ).toEqual(
      expect.arrayContaining([
        { sessionID: "ses_b", topics: [BETA], clientInstanceID: state.clientInstanceID },
        { sessionID: "ses_c", topics: [gamma], clientInstanceID: state.clientInstanceID },
        { sessionID: "ses_a", topics: [ALPHA], clientInstanceID: state.clientInstanceID },
      ])
    );
    expect(releases).toHaveLength(3);
    expect(state.heldRole()).toBe("beta");
    expect(state.holdSessionID()).toBe("ses_b");
  });

  test("sends the releases side by side, and one the listener refuses is warned about and stops none of the others", async () => {
    const harness = createHarness();
    const { state, control, releases, warnings } = harness;
    await harness.hold("alpha", "ses_a");
    state.recordClaimAfterDeadline(BETA, "ses_b");
    const held = Promise.withResolvers<void>();
    control.unsubscribe = async (input) => {
      if (input.sessionID === "ses_a") throw new Error("listener failed");
      await held.promise;
    };

    const stop = stopLog();
    const handingBack = state.handBackAllHolds(stop.log);
    await Promise.resolve();
    expect(releases.map((release) => release.sessionID).sort()).toEqual(["ses_a", "ses_b"]);
    held.resolve();
    await handingBack;

    expect(stop.lines).toEqual([
      {
        message: STOP_NOT_HANDED_BACK,
        context: { topic: ALPHA, sessionID: "ses_a", error: "listener failed" },
      },
    ]);
    expect(warnings).toEqual([]);
  });

  test("a hand-back the listener's message bus did not answer is warned as that outage, and any other failure as a role not handed back", async () => {
    const harness = createHarness();
    const { state, control, warnings } = harness;
    await harness.hold("alpha", "ses_a");
    const gamma = `${ROLE_TOPIC_PREFIX}gamma`;
    const delta = `${ROLE_TOPIC_PREFIX}delta`;
    state.recordClaimAfterDeadline(BETA, "ses_b");
    state.recordClaimAfterDeadline(gamma, "ses_c");
    state.recordClaimAfterDeadline(delta, "ses_d");
    const failures: Record<string, unknown> = {
      ses_a: busOutageAnswer(503),
      ses_b: apiError(503),
      ses_c: busOutageAnswer(500),
      ses_d: new TypeError("fetch failed"),
    };
    control.unsubscribe = async (input) => {
      throw failures[input.sessionID];
    };

    const stop = stopLog();
    await state.handBackAllHolds(stop.log);

    const notHandedBack = STOP_NOT_HANDED_BACK;
    expect(warnings).toEqual([]);
    expect(stop.lines).toHaveLength(4);
    expect(stop.lines).toEqual(
      expect.arrayContaining([
        {
          message: STOP_HAND_BACK_UNANSWERED,
          context: { topic: ALPHA, sessionID: "ses_a", error: messageFor(failures.ses_a) },
        },
        {
          message: notHandedBack,
          context: { topic: BETA, sessionID: "ses_b", error: messageFor(failures.ses_b) },
        },
        {
          message: notHandedBack,
          context: { topic: gamma, sessionID: "ses_c", error: messageFor(failures.ses_c) },
        },
        {
          message: notHandedBack,
          context: { topic: delta, sessionID: "ses_d", error: messageFor(failures.ses_d) },
        },
      ])
    );
  });

  test("sends nothing for a process that holds no role and owes no hand-back", async () => {
    const { state, releases } = createHarness();
    await state.handBackAllHolds(stopLog().log);
    expect(releases).toEqual([]);
  });
});

describe("clearRefusal", () => {
  test("forgets the role the listener refused to that session", async () => {
    const { state, control } = createHarness();
    control.open = "ses_a";
    control.setRole = async () => ({ claimed: false, holder: "ses_newer" });
    const claimed = await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.claimRole("alpha", { soft: true });
    });
    expect(claimed).toEqual({ claimed: false });
    expect(state.refusalFor("ses_a")).toBe("alpha");
    state.clearRefusal("ses_a");
    expect(state.refusalFor("ses_a")).toBeUndefined();
  });
});

describe("endUnwantedRole", () => {
  test("ends a role the host session's records rule out and leaves its hold pending", async () => {
    const harness = createHarness();
    const { state, control, handBacks } = harness;
    await harness.hold("alpha", "ses_a");
    expect(state.heldRole()).toBe("alpha");

    state.endUnwantedRole("ses_b", undefined, ["ses_b"]);
    expect(state.heldRole()).toBeUndefined();
    expect(state.roleEndCount()).toBe(1);

    control.open = "ses_b";
    const restored = await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_b");
      return handle.settleEndedHolds(undefined);
    });
    expect(restored).toBe(false);
    expect(handBacks).toEqual([`${ALPHA}@ses_a`]);
  });

  test("keeps a role the host session continues, and ends one its records released", async () => {
    const harness = createHarness();
    const { state } = harness;
    await harness.hold("alpha", "ses_a");
    state.endUnwantedRole("ses_b", undefined, ["ses_b", "ses_a"]);
    expect(state.heldRole()).toBe("alpha");
    state.endUnwantedRole("ses_b", "alpha", ["ses_b"]);
    expect(state.heldRole()).toBe("alpha");
    state.endUnwantedRole("ses_a", undefined, ["ses_a"]);
    expect(state.heldRole()).toBe("alpha");
    state.endUnwantedRole("ses_b", null, ["ses_b", "ses_a"]);
    expect(state.heldRole()).toBeUndefined();
  });

  test("closes the notice subjects a plugin opened for the role it ends", async () => {
    const harness = createHarness();
    const { state, closedSubjects } = harness;
    await harness.hold("alpha", "ses_a");
    state.markRoleBoundSubjects([CONTROLLER_NOTICE], "alpha");
    state.endUnwantedRole("ses_b", null, ["ses_b"]);
    expect(closedSubjects).toEqual([CONTROLLER_NOTICE]);
    expect(state.isRoleBound(CONTROLLER_NOTICE)).toBe(false);
  });
});

describe("the deployment's role topics", () => {
  const ALERTS = "notifications.slack.*.C0ALERTS.message";
  const OWN = "notifications.slack.*.C0OWN.message";

  const harnessWith = (...already: string[]) => {
    const followed = new Set(already);
    const topics = createRoleTopicFollows({
      followed,
      roleTopics: readRoleTopics(JSON.stringify({ alpha: [ALERTS, OWN] })),
      owns: (_session, subject) => already.includes(subject),
      follow: (topic) => {
        if (followed.has(topic)) return [];
        followed.add(topic);
        return [topic];
      },
    });
    return { harness: createHarness(topics), topics };
  };

  test("a claim opens them, and only what the role alone wants is role-bound", async () => {
    const { harness, topics } = harnessWith(OWN);
    await harness.hold("alpha", "ses_a");
    expect(topics.subjects()).toEqual([ALERTS, OWN]);
    expect(harness.state.isRoleBound(ALERTS)).toBe(true);
    expect(harness.state.isRoleBound(OWN)).toBe(false);
    expect(harness.state.pluginRoleSubjects()).toEqual([]);
  });

  test("what a claim opened is owed until a registration carries it", async () => {
    const { harness, topics } = harnessWith();
    await harness.hold("alpha", "ses_a");
    expect(topics.owed()).toBe(true);
    await harness.state.refreshRegistration(registrationFor("ses_a"));
    expect(topics.owed()).toBe(true);
    await harness.state.refreshRegistration({
      ...registrationFor("ses_a"),
      topics: [...registrationFor("ses_a").topics, ALERTS, OWN],
    });
    expect(topics.owed()).toBe(false);
  });

  test("a hold restored after a hand-back opens them too", async () => {
    const { harness, topics } = harnessWith();
    harness.control.open = "ses_a";
    harness.state.recordClaimAfterDeadline(ALPHA, "ses_a");
    expect(topics.subjects()).toEqual([]);
    const restored = await harness.state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.settleEndedHolds("alpha");
    });
    expect(restored).toBe(true);
    expect(topics.subjects()).toEqual([]);
    harness.finishCleanup();
    expect(topics.subjects()).toEqual([ALERTS, OWN]);
  });

  test("the role's end clears its configured opening", async () => {
    const { harness, topics } = harnessWith(OWN);
    await harness.hold("alpha", "ses_a");
    harness.state.endUnwantedRole("ses_b", null, ["ses_b"]);
    expect(topics.subjects()).toEqual([]);
    expect(topics.role()).toBeUndefined();
    expect(harness.state.isRoleBound(ALERTS)).toBe(false);
  });

  test("a hold of another role closes the topics opened for a role no hold landed for", async () => {
    const BUILDS = "notifications.slack.*.C0BUILDS.message";
    const followed = new Set<string>();
    const topics = createRoleTopicFollows({
      followed,
      roleTopics: readRoleTopics(JSON.stringify({ alpha: [ALERTS], beta: [BUILDS] })),
      owns: () => false,
      follow: (topic) => {
        if (followed.has(topic)) return [];
        followed.add(topic);
        return [topic];
      },
    });
    const harness = createHarness(topics);
    topics.open("alpha", "ses_a");
    await harness.hold("beta", "ses_a");
    expect(harness.closedSubjects).toEqual([ALERTS]);
    expect(topics.role()).toMatchObject({ role: "beta", sessionID: "ses_a" });
    expect(topics.subjects()).toEqual([BUILDS]);
  });

  test("a refusal naming this session's own id latches none, and one naming another holder latches it", async () => {
    const { harness, topics } = harnessWith();
    harness.control.open = "ses_a";
    topics.open("alpha", "ses_a");

    harness.control.setRole = async () => ({ claimed: false, holder: "ses_a" });
    await harness.state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.claimRole("alpha", { soft: true });
    });
    expect(harness.closedSubjects).toEqual([]);
    expect(topics.subjects()).toEqual([ALERTS, OWN]);
    expect(harness.state.refusalFor("ses_a")).toBeUndefined();

    harness.control.setRole = async () => ({ claimed: false, holder: "ses_newer" });
    await harness.state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.claimRole("alpha", { soft: true });
    });
    expect(harness.state.refusalFor("ses_a")).toBe("alpha");
    expect(harness.closedSubjects).toEqual([ALERTS, OWN]);
    expect(topics.role()).toBeUndefined();
  });
});

describe("markRoleBoundSubjects and unmarkRoleBoundSubjects", () => {
  test("mark the subjects a plugin takes while the role is held, and unmark the ones that never opened", () => {
    const { state } = createHarness();
    expect(state.markRoleBoundSubjects([CONTROLLER_NOTICE], "alpha")).toEqual([CONTROLLER_NOTICE]);
    expect(state.isRoleBound(CONTROLLER_NOTICE)).toBe(true);
    expect(state.pluginRoleSubjects()).toEqual([CONTROLLER_NOTICE]);
    expect(state.markRoleBoundSubjects([CONTROLLER_NOTICE], "alpha")).toEqual([]);
    state.unmarkRoleBoundSubjects([CONTROLLER_NOTICE]);
    expect(state.isRoleBound(CONTROLLER_NOTICE)).toBe(false);
    expect(state.pluginRoleSubjects()).toEqual([]);
  });

  test("the marked role is what a pass that claims it back reports closed, once", async () => {
    const harness = createHarness();
    const { state, control, notices } = harness;
    await harness.hold("alpha", "ses_a");
    state.markRoleBoundSubjects([CONTROLLER_NOTICE], "alpha");
    state.endUnwantedRole("ses_b", null, ["ses_b"]);
    control.open = "ses_a";
    await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      handle.noteNoticesClosed("alpha");
      handle.noteNoticesClosed("alpha");
      return true;
    });
    expect(notices).toHaveLength(1);
    expect(notices[0]?.message).toContain("role alpha is held again");
    expect(notices[0]?.level).toBe("warning");
  });

  test("closed role notices are reported across equivalent role spellings", async () => {
    const harness = createHarness();
    const { state, control, notices } = harness;
    await harness.hold("alpha", "ses_a");
    state.markRoleBoundSubjects([CONTROLLER_NOTICE], "_.alpha");
    state.endUnwantedRole("ses_b", null, ["ses_b"]);
    control.open = "ses_a";
    await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      handle.noteNoticesClosed("alpha");
    });
    expect(notices[0]?.message).toContain("role alpha is held again");
  });

  test("nothing is reported while the plugin's subjects are still open", async () => {
    const harness = createHarness();
    const { state, notices } = harness;
    await harness.hold("alpha", "ses_a");
    state.markRoleBoundSubjects([CONTROLLER_NOTICE], "alpha");
    await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      handle.noteNoticesClosed("alpha");
      return true;
    });
    expect(notices).toEqual([]);
  });
});

describe("recordClaimAfterDeadline", () => {
  test("a claim the listener granted after the deadline is recorded, not adopted", async () => {
    const { state, control, handBacks, roleEntries } = createHarness();
    control.open = "ses_a";
    control.deadlineMs = 0;
    const claiming = Promise.withResolvers<void>();
    const release = Promise.withResolvers<void>();
    const finished = Promise.withResolvers<void>();
    control.setRole = async () => {
      claiming.resolve();
      await release.promise;
      return grantFor("ses_a");
    };
    const running = state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      try {
        return await handle.claimRole("alpha", { soft: true });
      } finally {
        finished.resolve();
      }
    });
    await claiming.promise;
    await expectAbandoned(running);
    release.resolve();
    await finished.promise;
    expect(state.heldRole()).toBeUndefined();
    expect(roleEntries).toEqual([]);

    control.deadlineMs = 60_000;
    await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.settleEndedHolds(undefined);
    });
    expect(handBacks).toEqual([`${ALPHA}@ses_a`]);
  });
});

describe("adoptClaimAfterSessionMoved", () => {
  test("records the new hold and hands the earlier role back at the listener", async () => {
    const harness = createHarness();
    const { state, handBacks } = harness;
    await harness.hold("alpha", "ses_a");
    await state.adoptClaimAfterSessionMoved(BETA, "ses_b", ALPHA, "ses_a");
    expect(state.heldRole()).toBe("beta");
    expect(state.holdsRoleTopic(BETA)).toBe(true);
    expect(state.holdSessionID()).toBe("ses_b");
    expect(state.roleEndCount()).toBe(1);
    expect(handBacks).toEqual([`${ALPHA}@ses_a`]);
  });

  test("a same-role owner transfer closes A's plugin notices without handing back B's role", async () => {
    const harness = createHarness();
    const { state, handBacks, closedSubjects } = harness;
    await harness.hold("alpha", "ses_a");
    state.markRoleBoundSubjects([CONTROLLER_NOTICE], "alpha");
    await state.adoptClaimAfterSessionMoved(ALPHA, "ses_b", ALPHA, "ses_a");
    expect(state.holdSessionID()).toBe("ses_b");
    expect(state.roleEndCount()).toBe(0);
    expect(closedSubjects).toEqual([CONTROLLER_NOTICE]);
    expect(state.pluginRoleSubjects()).toEqual([]);
    expect(handBacks).toEqual([]);
  });

  test("a claim that landed after the session moved is adopted under the id the listener names", async () => {
    const { state, control } = createHarness();
    control.open = "ses_a";
    const claiming = Promise.withResolvers<void>();
    const release = Promise.withResolvers<void>();
    control.setRole = async () => {
      claiming.resolve();
      await release.promise;
      return grantFor("ses_a");
    };
    const refusals: boolean[] = [];
    const running = state.roleMoves.run(
      async (handle) => {
        handle.actFor("ses_a");
        return handle.claimRole("alpha", { soft: true });
      },
      (refusal) => refusals.push(refusal.claimAdopted)
    );
    await claiming.promise;
    control.open = "ses_b";
    release.resolve();
    expect(await running).toBeUndefined();
    expect(state.heldRole()).toBe("alpha");
    expect(state.holdSessionID()).toBe("ses_a");
    expect(refusals).toEqual([true]);
  });

  test("a claim the listener refused while the session moved carries no adoption", async () => {
    const { state, control } = createHarness();
    control.open = "ses_a";
    const claiming = Promise.withResolvers<void>();
    const release = Promise.withResolvers<void>();
    control.setRole = async () => {
      claiming.resolve();
      await release.promise;
      return { claimed: false, holder: "ses_newer" };
    };
    const refusals: boolean[] = [];
    const running = state.roleMoves.run(
      async (handle) => {
        handle.actFor("ses_a");
        return handle.claimRole("alpha", { soft: true });
      },
      (refusal) => refusals.push(refusal.claimAdopted)
    );
    await claiming.promise;
    control.open = "ses_b";
    release.resolve();
    expect(await running).toBeUndefined();
    expect(state.heldRole()).toBeUndefined();
    expect(refusals).toEqual([false]);
  });

  test("a claim whose session moved before its turn carries no adoption and sends nothing", async () => {
    const { state, control, claims } = createHarness();
    control.open = "ses_b";
    const refusals: boolean[] = [];
    const running = state.roleMoves.run(
      async (handle) => {
        handle.actFor("ses_a");
        return handle.claimRole("alpha", { soft: true });
      },
      (refusal) => refusals.push(refusal.claimAdopted)
    );
    expect(await running).toBeUndefined();
    expect(claims).toEqual([]);
    expect(refusals).toEqual([false]);
  });
});

describe("the readers", () => {
  test("name the hold a claim landed, and forget it when the role ends", async () => {
    const harness = createHarness();
    const { state, roleEntries } = harness;
    expect(state.heldRole()).toBeUndefined();
    expect(state.holdSessionID()).toBeUndefined();
    expect(state.holdsRoleTopic(ALPHA)).toBe(false);
    expect(state.holdIsUnconfirmed()).toBe(false);

    await harness.hold("alpha", "ses_a");
    expect(state.heldRole()).toBe("alpha");
    expect(state.holdsRoleTopic(ALPHA)).toBe(true);
    expect(state.holdsRoleTopic(BETA)).toBe(false);
    expect(state.holdSessionID()).toBe("ses_a");
    expect(state.holdIsUnconfirmed()).toBe(false);
    expect(roleEntries).toEqual([
      { role: "alpha", sessionID: "ses_a", clientInstanceID: state.clientInstanceID },
    ]);

    state.endUnwantedRole("ses_b", null, ["ses_b"]);
    expect(state.heldRole()).toBeUndefined();
    expect(state.holdsRoleTopic(ALPHA)).toBe(false);
    expect(state.holdSessionID()).toBeUndefined();
  });

  test("forgetOtherAgentSessions answers the sessions whose agent subject the pass must close", async () => {
    const { state, control } = createHarness();
    control.open = "ses_a";
    await state.passes.run(async (handle) => {
      handle.actFor("ses_a");
      handle.markAgentSessionOpen("ses_a");
      handle.markAgentSessionOpen("ses_old");
      handle.markInboundOpen({ session: "ses_old" });
      expect(handle.forgetOtherAgentSessions("ses_a")).toEqual(["ses_old"]);
      expect(state.inboundOpenVisit()).toBeUndefined();
      expect(handle.forgetOtherAgentSessions("ses_a")).toEqual([]);
      return true;
    });
  });
});

describe("claimRole", () => {
  test("records the hold, writes the transcript entry and hands the earlier role back", async () => {
    const harness = createHarness();
    const { state, handBacks, roleEntries, claims } = harness;
    await harness.hold("alpha", "ses_a");
    await harness.hold("beta", "ses_a");
    expect(state.heldRole()).toBe("beta");
    expect(roleEntries).toEqual([
      { role: "alpha", sessionID: "ses_a", clientInstanceID: state.clientInstanceID },
      { role: "beta", sessionID: "ses_a", clientInstanceID: state.clientInstanceID },
    ]);
    expect(handBacks).toEqual([`${ALPHA}@ses_a`]);
    expect(state.roleEndCount()).toBe(1);
    expect(claims.map((claim) => claim.role)).toEqual(["alpha", "beta"]);
  });

  test("a hand-back of the role a landed claim superseded is abandoned, and the next registration's pass sends it again", async () => {
    const harness = createHarness();
    const { state, control, handBacks, releases, warnings } = harness;
    await harness.hold("alpha", "ses_a");
    const beaten = new EnvoyApiError({
      method: "POST",
      url: "/v1/interests/unsubscribe",
      status: 500,
      responseBody: JSON.stringify({
        error:
          "release role alpha's claim held by ses_a: the claim was renewed under each of this release's 3 conditional deletes and is left standing",
      }),
    });
    control.unsubscribe = async () => {
      throw beaten;
    };
    expect(await harness.hold("beta", "ses_a")).toEqual({ claimed: true, warnings: [] });
    expect(state.heldRole()).toBe("beta");
    expect(handBacks).toEqual([`${ALPHA}@ses_a`]);
    expect(warnings).toEqual([
      {
        message: "envoy: a role this process gave up was not handed back",
        context: { topic: ALPHA, sessionID: "ses_a", error: messageFor(beaten) },
      },
    ]);

    control.unsubscribe = async () => {};
    await state.refreshRegistration(registrationFor("ses_a"));
    await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.settleEndedHolds("beta");
    });
    expect(handBacks).toEqual([`${ALPHA}@ses_a`, `${ALPHA}@ses_a`]);
    expect(releases.at(-1)).toEqual({
      sessionID: "ses_a",
      topics: [ALPHA],
      clientInstanceID: state.clientInstanceID,
    });

    expect(state.heldRole()).toBe("beta");
    await state.refreshRegistration(registrationFor("ses_a"));
    await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.settleEndedHolds("beta");
    });
    expect(handBacks).toHaveLength(2);
  });

  test("a soft claim names the predecessor it continues", async () => {
    const { state, control, claims } = createHarness();
    control.open = "ses_b";
    await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_b");
      return handle.claimRole("alpha", { soft: true, previousSessionID: "ses_a" });
    });
    expect(claims).toEqual([
      {
        sessionID: "ses_b",
        role: "alpha",
        soft: true,
        previousSessionID: "ses_a",
        clientInstanceID: state.clientInstanceID,
      },
    ]);
  });

  test("a refused claim ends the role and records the refusal", async () => {
    const harness = createHarness();
    const { state, control, warnings } = harness;
    await harness.hold("alpha", "ses_a");
    control.setRole = async () => ({ claimed: false, holder: "ses_newer" });
    const claimed = await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.claimRole("alpha", { soft: true });
    });
    expect(claimed).toEqual({ claimed: false });
    expect(state.heldRole()).toBeUndefined();
    expect(state.refusalFor("ses_a")).toBe("alpha");
    expect(warnings.at(-1)?.message).toBe(
      "envoy: role held by another live session; not reclaimed"
    );
  });

  test("a claim the listener refused after the task's deadline records nothing at all", async () => {
    const { state, control, warnings } = createHarness();
    control.open = "ses_a";
    control.deadlineMs = 0;
    const claiming = Promise.withResolvers<void>();
    const release = Promise.withResolvers<void>();
    const finished = Promise.withResolvers<void>();
    control.setRole = async () => {
      claiming.resolve();
      await release.promise;
      return { claimed: false, holder: "ses_newer" };
    };
    const running = state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      try {
        return await handle.claimRole("alpha", { soft: true });
      } finally {
        finished.resolve();
      }
    });
    await claiming.promise;
    await expectAbandoned(running);
    release.resolve();
    await finished.promise;
    expect(state.refusalFor("ses_a")).toBeUndefined();
    expect(warnings).toEqual([]);
  });

  test("a refusal the task's deadline outran while the hold was read is not recorded, and the line says so", async () => {
    const { state, control, warnings } = createHarness();
    control.open = "ses_a";
    control.unsubscribe = async () => {
      throw new Error("the listener refused the hand-back");
    };
    state.recordClaimAfterDeadline(ALPHA, "ses_old");
    await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.settleEndedHolds(undefined);
    });
    warnings.length = 0;

    control.setRole = async () => ({ claimed: false, holder: "ses_old" });
    const reading = Promise.withResolvers<void>();
    const release = Promise.withResolvers<void>();
    const finished = Promise.withResolvers<void>();
    control.getRole = async (role) => {
      reading.resolve();
      await release.promise;
      return { role, holder: "ses_old", last_seen: 9, state: "live" };
    };
    control.deadlineMs = 0;
    const running = state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      try {
        return await handle.claimRole("alpha", { soft: true });
      } finally {
        finished.resolve();
      }
    });
    await reading.promise;
    await expectAbandoned(running);
    release.resolve();
    await finished.promise;
    expect(state.refusalFor("ses_a")).toBeUndefined();
    expect(warnings.at(-1)?.message).toBe(
      "envoy: role held by another live session; the move was abandoned at its deadline before the refusal was recorded"
    );
  });

  test("a claim that landed clears the refusal and the holds of that role", async () => {
    const { state, control, handBacks } = createHarness();
    control.open = "ses_a";
    control.setRole = async () => ({ claimed: false, holder: "ses_newer" });
    await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.claimRole("alpha", { soft: true });
    });
    expect(state.refusalFor("ses_a")).toBe("alpha");
    state.recordClaimAfterDeadline(ALPHA, "ses_a");
    control.setRole = async () => grantFor("ses_a");
    await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.claimRole("alpha", { soft: true });
    });
    expect(state.refusalFor("ses_a")).toBeUndefined();
    expect(state.holdIsUnconfirmed()).toBe(false);
    await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.settleEndedHolds(undefined);
    });
    expect(handBacks).toEqual([]);
  });

  test("a claim clears an ended hold of the same role in its other spelling", async () => {
    const { state, control, handBacks } = createHarness();
    control.open = "ses_a";
    state.recordClaimAfterDeadline(ALPHA, "ses_a");
    state.recordClaimAfterDeadline(`${ROLE_TOPIC_PREFIX}PRIV.alpha`, "ses_a");
    await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.claimRole("_.alpha");
    });
    await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.settleEndedHolds(undefined);
    });
    expect(handBacks).toEqual([`${ROLE_TOPIC_PREFIX}PRIV.alpha@ses_a`]);
  });

  test("an alias reclaim forgets an abandoned hand-back before registration retries it", async () => {
    const harness = createHarness();
    const { state, control, handBacks } = harness;
    await harness.hold("alpha", "ses_a");
    control.unsubscribe = async () => {
      throw new Error("hand-back failed");
    };
    await harness.hold("beta", "ses_a");
    control.unsubscribe = async () => {};
    await harness.hold("_.alpha", "ses_a");
    await state.refreshRegistration(registrationFor("ses_a"));
    await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.settleEndedHolds(undefined);
    });
    expect(handBacks).toEqual([`${ALPHA}@ses_a`, `${BETA}@ses_a`]);
  });

  test("an alias claim records the role spelling kept by the active hold", async () => {
    const harness = createHarness();
    await harness.hold("alpha", "ses_a");
    await harness.hold("_.alpha", "ses_a");
    harness.state.endUnwantedRole("ses_a", harness.roleEntries.at(-1)?.role, ["ses_a"]);
    expect(harness.state.heldRole()).toBe("alpha");
  });

  test("a task that named no session cannot claim", async () => {
    const { state, control } = createHarness();
    control.open = "ses_a";
    await expect(state.roleMoves.run(async (handle) => handle.claimRole("alpha"))).rejects.toThrow(
      "has not named the session it acts for"
    );
  });

  test("a claim that landed logs each of the listener's warnings with the role and the session, and answers them", async () => {
    const { state, control, warnings } = createHarness();
    const handover =
      "no message of ses_old is handed over to this session: the claim's credential and ses_old's last registration name different principals";
    const edge =
      "this edge listener hands over no messages: the unread messages of ses_old stay on its own subject, and a claim through a shared listener hands them to this session";
    control.open = "ses_a";
    control.setRole = async () => grantFor("ses_a", [handover, edge]);
    const claimed = await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.claimRole("alpha", { previousSessionID: "ses_old" });
    });
    expect(claimed).toEqual({ claimed: true, warnings: [handover, edge] });
    expect(warnings).toEqual([
      {
        message: "envoy: the listener warned about a role claim",
        context: { role: "alpha", sessionID: "ses_a", warning: handover },
      },
      {
        message: "envoy: the listener warned about a role claim",
        context: { role: "alpha", sessionID: "ses_a", warning: edge },
      },
    ]);
  });
});

describe("reassertRole", () => {
  const reassert = (harness: Harness, afterOutage: boolean): Promise<unknown> =>
    harness.state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.reassertRole("alpha", afterOutage);
    });

  test("a healthy tick the listener still names writes nothing and asks for no regain", async () => {
    const harness = createHarness();
    await harness.hold("alpha", "ses_a");
    harness.control.getRole = async (role) => ({
      role,
      holder: "ses_a",
      last_seen: 2,
      state: "live",
    });
    harness.claims.length = 0;
    expect(await reassert(harness, false)).toEqual({ decided: true });
    expect(harness.claims).toEqual([]);
    expect(harness.state.heldRole()).toBe("alpha");
  });

  test("a tick that names this session's own id under another process claims the role again", async () => {
    const harness = createHarness();
    await harness.hold("alpha", "ses_a");
    harness.control.getRole = async (role) => ({
      role,
      holder: "ses_a",
      client_instance_id: "another-process",
      last_seen: 2,
      state: "live",
    });
    harness.claims.length = 0;
    expect(await reassert(harness, false)).toEqual({ decided: true, regain: "reclaimed" });
    expect(harness.claims).toEqual([
      {
        sessionID: "ses_a",
        role: "alpha",
        soft: true,
        clientInstanceID: harness.state.clientInstanceID,
      },
    ]);
    expect(harness.state.heldRole()).toBe("alpha");
  });

  test("a re-assertion that landed logs each of the listener's warnings with the role and the session", async () => {
    const harness = createHarness();
    await harness.hold("alpha", "ses_a");
    const legacy = "alpha is the old form of ACME.alpha; claim ACME.alpha";
    harness.control.setRole = async () => grantFor("ses_a", [legacy]);
    harness.warnings.length = 0;
    expect(await reassert(harness, false)).toEqual({ decided: true, regain: "reclaimed" });
    expect(harness.warnings[0]).toEqual({
      message: "envoy: the listener warned about a role claim",
      context: { role: "alpha", sessionID: "ses_a", warning: legacy },
    });
  });

  test("a re-assertion refused by this session's own id keeps the role and tells the pane nothing", async () => {
    const harness = createHarness();
    await harness.hold("alpha", "ses_a");
    harness.control.getRole = async (role) => ({
      role,
      holder: "ses_a",
      client_instance_id: "another-process",
      last_seen: 2,
      state: "live",
    });
    harness.control.setRole = async () => ({ claimed: false, holder: "ses_a" });
    harness.notices.length = 0;
    expect(await reassert(harness, false)).toEqual({ decided: true });
    expect(harness.state.heldRole()).toBe("alpha");
    expect(harness.notices).toEqual([]);
  });

  test("a tick that names this session under this very process writes nothing", async () => {
    const harness = createHarness();
    await harness.hold("alpha", "ses_a");
    harness.control.getRole = async (role) => ({
      role,
      holder: "ses_a",
      client_instance_id: harness.state.clientInstanceID,
      last_seen: 2,
      state: "live",
    });
    harness.claims.length = 0;
    expect(await reassert(harness, false)).toEqual({ decided: true });
    expect(harness.claims).toEqual([]);
    expect(harness.state.heldRole()).toBe("alpha");
  });

  test("a tick whose own hold is marked handed back claims the role again and keeps it", async () => {
    const harness = createHarness();
    await harness.hold("alpha", "ses_a");
    harness.control.getRole = async (role) => ({
      role,
      holder: "ses_a",
      client_instance_id: harness.state.clientInstanceID,
      handed_back: true,
      last_seen: 2,
      state: "live",
    });
    harness.claims.length = 0;
    expect(await reassert(harness, false)).toEqual({ decided: true, regain: "reclaimed" });
    expect(harness.claims).toEqual([
      {
        sessionID: "ses_a",
        role: "alpha",
        soft: true,
        clientInstanceID: harness.state.clientInstanceID,
      },
    ]);
    expect(harness.state.heldRole()).toBe("alpha");
  });

  test("a re-assertion refused by this session's own id records no refusal", async () => {
    const harness = createHarness();
    await harness.hold("alpha", "ses_a");
    harness.control.getRole = async (role) => ({
      role,
      holder: "ses_a",
      client_instance_id: "another-process",
      last_seen: 2,
      state: "live",
    });
    harness.control.setRole = async () => ({ claimed: false, holder: "ses_a" });
    expect(await reassert(harness, false)).toEqual({ decided: true });
    expect(harness.state.refusalFor("ses_a")).toBeUndefined();
  });

  test("the first healthy tick after an outage asks for a reregistered regain", async () => {
    const harness = createHarness();
    await harness.hold("alpha", "ses_a");
    harness.control.getRole = async (role) => ({
      role,
      holder: "ses_a",
      last_seen: 2,
      state: "live",
    });
    expect(await reassert(harness, true)).toEqual({ decided: true, regain: "reregistered" });
  });

  test("a claim the listener lost is re-asserted and asks for a reclaimed regain", async () => {
    const harness = createHarness();
    await harness.hold("alpha", "ses_a");
    harness.control.getRole = async () => {
      throw apiError(404);
    };
    harness.claims.length = 0;
    expect(await reassert(harness, false)).toEqual({ decided: true, regain: "reclaimed" });
    expect(harness.claims).toEqual([
      {
        sessionID: "ses_a",
        role: "alpha",
        soft: true,
        clientInstanceID: harness.state.clientInstanceID,
      },
    ]);
    expect(harness.state.heldRole()).toBe("alpha");
  });

  test("a refused re-assertion ends the role, records it and tells the pane", async () => {
    const harness = createHarness();
    await harness.hold("alpha", "ses_a");
    harness.control.getRole = async (role) => ({
      role,
      holder: "ses_other",
      last_seen: 2,
      state: "live",
    });
    harness.control.setRole = async () => ({ claimed: false, holder: "ses_newer" });
    harness.notices.length = 0;
    expect(await reassert(harness, false)).toEqual({ decided: true });
    expect(harness.state.heldRole()).toBeUndefined();
    expect(harness.state.refusalFor("ses_a")).toBe("alpha");
    expect(harness.notices).toEqual([
      {
        message:
          "envoy: role alpha is now held by session ses_newer; this session no longer holds it",
        level: "warning",
      },
    ]);
  });

  test("a read that failed for any other reason reaches the caller", async () => {
    const harness = createHarness();
    await harness.hold("alpha", "ses_a");
    harness.control.getRole = async () => {
      throw apiError(503);
    };
    await expect(reassert(harness, false)).rejects.toBeInstanceOf(EnvoyApiError);
  });

  test("decides nothing when the hold moved off the role while the listener was read", async () => {
    const harness = createHarness();
    const { state, control } = harness;
    await harness.hold("alpha", "ses_a");
    const reading = Promise.withResolvers<void>();
    const release = Promise.withResolvers<void>();
    control.getRole = async (role) => {
      reading.resolve();
      await release.promise;
      return { role, holder: "ses_other", last_seen: 2, state: "live" };
    };
    const running = state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.reassertRole("alpha", false);
    });
    await reading.promise;
    state.endUnwantedRole("ses_a", null, ["ses_a"]);
    release.resolve();
    expect(await running).toEqual({ decided: false });
    expect(harness.claims.map((claim) => claim.role)).toEqual(["alpha"]);
  });
});

describe("the process a role move names", () => {
  test("the claim, the re-assertion and the release each state this process's instance", async () => {
    const harness = createHarness();
    const { state, control, claims, releases } = harness;
    await harness.hold("alpha", "ses_a");
    control.getRole = async (role) => ({ role, holder: "", last_seen: 1, state: "gone" });
    await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.reassertRole("alpha", false);
    });
    await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.handBackHeldRole(false);
    });
    expect(claims.map((claim) => claim.clientInstanceID)).toEqual([
      state.clientInstanceID,
      state.clientInstanceID,
    ]);
    expect(releases).toEqual([
      { sessionID: "ses_a", topics: [ALPHA], clientInstanceID: state.clientInstanceID },
    ]);
  });
});

describe("a claim the listener refuses", () => {
  const refuseClaim = async (harness: Harness, holder: string): Promise<void> => {
    harness.control.open = "ses_a";
    harness.control.setRole = async () => ({ claimed: false, holder });
    await harness.state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.claimRole("alpha", { soft: true });
    });
  };

  test("naming another live session is latched and said, so no role is asked for in a loop", async () => {
    const harness = createHarness();
    await refuseClaim(harness, "ses_newer");
    expect(harness.state.refusalFor("ses_a")).toBe("alpha");
    expect(harness.warnings).toEqual([
      {
        message: "envoy: role held by another live session; not reclaimed",
        context: { role: "alpha", sessionID: "ses_a", holder: "ses_newer" },
      },
    ]);
  });

  test("naming this session's own id is neither latched nor said, and the next pass claims again", async () => {
    const harness = createHarness();
    await refuseClaim(harness, "ses_a");
    expect(harness.state.refusalFor("ses_a")).toBeUndefined();
    expect(harness.warnings).toEqual([]);
    expect(harness.notices).toEqual([]);
    harness.control.setRole = async () => grantFor("ses_a");
    await harness.state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.claimRole("alpha", { soft: true });
    });
    expect(harness.state.heldRole()).toBe("alpha");
  });
});

describe("settleEndedHolds", () => {
  test("adopts the wanted hold under a session this process still registers", async () => {
    const { state, control, handBacks } = createHarness();
    control.open = "ses_a";
    state.recordClaimAfterDeadline(ALPHA, "ses_a");
    state.recordClaimAfterDeadline(BETA, "ses_a");
    const restored = await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.settleEndedHolds("alpha");
    });
    expect(restored).toBe(true);
    expect(state.heldRole()).toBe("alpha");
    expect(state.holdSessionID()).toBe("ses_a");
    expect(state.holdIsUnconfirmed()).toBe(true);
    expect(handBacks).toEqual([`${BETA}@ses_a`]);
  });

  test("never adopts a hold under a session this process has left", async () => {
    const { state, control, handBacks } = createHarness();
    control.open = "ses_b";
    state.recordClaimAfterDeadline(ALPHA, "ses_a");
    const restored = await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_b");
      return handle.settleEndedHolds("alpha");
    });
    expect(restored).toBe(false);
    expect(state.heldRole()).toBeUndefined();
    expect(handBacks).toEqual([`${ALPHA}@ses_a`]);
  });

  test("abandons a hold the listener refused to take back, until the session registers again", async () => {
    const { state, control, handBacks, warnings } = createHarness();
    control.open = "ses_a";
    control.unsubscribe = async () => {
      throw new Error("the listener refused the hand-back");
    };
    state.recordClaimAfterDeadline(ALPHA, "ses_a");
    await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.settleEndedHolds(undefined);
    });
    expect(warnings.at(-1)?.message).toBe("envoy: a role this process gave up was not handed back");
    control.unsubscribe = async () => {};
    handBacks.length = 0;
    await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.settleEndedHolds(undefined);
    });
    expect(handBacks).toEqual([]);
    await state.refreshRegistration(registrationFor("ses_a"));
    await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.settleEndedHolds(undefined);
    });
    expect(handBacks).toEqual([`${ALPHA}@ses_a`]);
  });

  test("a settle whose session moved mid-hand-back decides nothing and keeps what is left", async () => {
    const { state, control, handBacks } = createHarness();
    control.open = "ses_a";
    state.recordClaimAfterDeadline(ALPHA, "ses_a");
    state.recordClaimAfterDeadline(BETA, "ses_a");
    const handingBack = Promise.withResolvers<void>();
    const release = Promise.withResolvers<void>();
    let handedBack = 0;
    control.unsubscribe = async () => {
      handedBack += 1;
      if (handedBack > 1) return;
      handingBack.resolve();
      await release.promise;
    };
    const running = state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.settleEndedHolds(undefined);
    });
    await handingBack.promise;
    control.open = "ses_b";
    release.resolve();
    expect(await running).toBeUndefined();
    expect(handBacks).toEqual([`${ALPHA}@ses_a`]);

    control.open = "ses_a";
    await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.settleEndedHolds(undefined);
    });
    expect(handBacks).toEqual([`${ALPHA}@ses_a`, `${BETA}@ses_a`]);
  });

  const twoLateGrants = async () => {
    const harness = createHarness();
    const { state, control, claims, roleEntries, releases } = harness;
    jest.useFakeTimers();
    control.open = "ses_a";
    control.deadlineMs = 1_000;
    for (const role of ["alpha", "beta"]) {
      const arrived = Promise.withResolvers<void>();
      const answer = Promise.withResolvers<void>();
      const finished = Promise.withResolvers<void>();
      control.setRole = async () => {
        arrived.resolve();
        await answer.promise;
        return grantFor("ses_a");
      };
      const claiming = state.roleMoves.run(async (handle) => {
        handle.actFor("ses_a");
        try {
          return await handle.claimRole(role);
        } finally {
          finished.resolve();
        }
      });
      const abandoned = expectAbandoned(claiming);
      try {
        await arrived.promise;
        jest.advanceTimersByTime(1_000);
        await abandoned;
        expect(state.heldRole()).toBeUndefined();
        expect(releases).toEqual([]);
        answer.resolve();
        await finished.promise;
        expect(state.heldRole()).toBeUndefined();
        expect(roleEntries).toEqual([]);
      } finally {
        answer.resolve();
        await claiming.catch(() => undefined);
      }
    }
    expect(claims.map((claim) => claim.role)).toEqual(["alpha", "beta"]);
    control.deadlineMs = 60_000;
    return harness;
  };

  test("shutdown explicitly hands back a deferred late grant while another release awaits", async () => {
    const harness = await twoLateGrants();
    const { state, control, releases, deregistrations } = harness;
    harness.oweCleanup();
    const releasingQ = Promise.withResolvers<void>();
    const answerQ = Promise.withResolvers<void>();
    let qAnswered = false;
    let qStarted = false;
    control.unsubscribe = async ({ topics }) => {
      if (!topics.includes(BETA) || qStarted) return;
      qStarted = true;
      releasingQ.resolve();
      await answerQ.promise;
      qAnswered = true;
    };
    const settling = state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.settleEndedHolds("alpha");
    });
    try {
      await releasingQ.promise;
      expect(releases.map((release) => release.topics)).toEqual([[BETA]]);
      expect(state.heldRole()).toBeUndefined();
      expect(qAnswered).toBe(false);
      const beforeStop = releases.length;
      await state.handBackAllHolds({ warn: () => undefined });
      expect(qAnswered).toBe(false);
      expect(deregistrations).toEqual([]);
      expect(releases.slice(beforeStop)).toEqual([{
        sessionID: "ses_a",
        topics: [ALPHA, BETA],
        clientInstanceID: state.clientInstanceID,
      }]);
    } finally {
      answerQ.resolve();
      await settling;
    }
  });

  test.each([
    { wanted: "alpha", adopted: true, released: false },
    { wanted: undefined, adopted: false, released: true },
  ])("a deferred late grant stays owed until adoption or release: %p", async (row) => {
    const harness = await twoLateGrants();
    const { state, releases } = harness;
    harness.oweCleanup();
    expect(
      await state.roleMoves.run(async (handle) => {
        handle.actFor("ses_a");
        return handle.settleEndedHolds("alpha");
      })
    ).toBe(false);
    expect(state.heldRole()).toBeUndefined();
    expect(releases.map((release) => release.topics)).toEqual([[BETA]]);

    harness.finishCleanup();
    expect(
      await state.roleMoves.run(async (handle) => {
        handle.actFor("ses_a");
        return handle.settleEndedHolds(row.wanted);
      })
    ).toBe(row.adopted);
    expect(state.heldRole()).toBe(row.adopted ? "alpha" : undefined);
    expect(releases.some((release) => release.topics.includes(ALPHA))).toBe(row.released);
    if (row.adopted) {
      expect(state.holdSessionID()).toBe("ses_a");
      expect(state.holdIsUnconfirmed()).toBe(true);
    }
    releases.length = 0;
    await state.handBackAllHolds({ warn: () => undefined });
    expect(releases.map((release) => release.topics)).toEqual(row.adopted ? [[ALPHA]] : []);
  });
});

describe("handBackHeldRole", () => {
  test("ends the role, hands its hold back and answers what it ended", async () => {
    const harness = createHarness();
    const { state, handBacks, closedSubjects } = harness;
    await harness.hold("alpha", "ses_a");
    state.markRoleBoundSubjects([CONTROLLER_NOTICE], "alpha");
    const ended = await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.handBackHeldRole(false);
    });
    expect(ended).toEqual({ role: "alpha", pluginHeld: true });
    expect(state.heldRole()).toBeUndefined();
    expect(closedSubjects).toEqual([CONTROLLER_NOTICE]);
    expect(handBacks).toEqual([`${ALPHA}@ses_a`]);
    expect(harness.notices).toEqual([]);
  });

  test("tells the pane when the end followed a move no session event announced", async () => {
    const harness = createHarness();
    const { state, notices } = harness;
    await harness.hold("alpha", "ses_a");
    await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.handBackHeldRole(true);
    });
    expect(notices).toHaveLength(1);
    expect(notices[0]?.message).toContain("envoy: role alpha ended");
    expect(notices[0]?.message).toContain("run envoy_role_set");
  });

  test("answers nothing when this process holds no role", async () => {
    const { state, control, handBacks } = createHarness();
    control.open = "ses_a";
    const ended = await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.handBackHeldRole(true);
    });
    expect(ended).toBeUndefined();
    expect(handBacks).toEqual([]);
  });

  test("a hand-back the listener's release could not make is abandoned, and the next registration's pass sends it again", async () => {
    const harness = createHarness();
    const { state, control, handBacks, releases, warnings } = harness;
    await harness.hold("alpha", "ses_a");
    const beaten = new EnvoyApiError({
      method: "POST",
      url: "/v1/interests/unsubscribe",
      status: 500,
      responseBody: JSON.stringify({
        error:
          "release role alpha's claim held by ses_a: the claim was renewed under each of this release's 3 conditional deletes and is left standing",
      }),
    });
    control.unsubscribe = async () => {
      throw beaten;
    };
    await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.handBackHeldRole(false);
    });
    expect(state.heldRole()).toBeUndefined();
    expect(handBacks).toEqual([`${ALPHA}@ses_a`]);
    expect(warnings).toEqual([
      {
        message: "envoy: a role this process gave up was not handed back",
        context: { role: "alpha", sessionID: "ses_a", error: messageFor(beaten) },
      },
    ]);

    control.unsubscribe = async () => {};
    await state.refreshRegistration(registrationFor("ses_a"));
    await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.settleEndedHolds(undefined);
    });
    expect(handBacks).toEqual([`${ALPHA}@ses_a`, `${ALPHA}@ses_a`]);
    expect(releases.at(-1)).toEqual({
      sessionID: "ses_a",
      topics: [ALPHA],
      clientInstanceID: state.clientInstanceID,
    });

    await state.refreshRegistration(registrationFor("ses_a"));
    await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.settleEndedHolds(undefined);
    });
    expect(handBacks).toHaveLength(2);
  });
});

describe("the handle's register step", () => {
  test("registers through the same operation, so the registration clock is one", async () => {
    const { state, control, registrations } = createHarness();
    control.open = "ses_a";
    const interest = await state.passes.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.register(registrationFor("ses_a"));
    });
    expect(interest?.session_id).toBe("ses_a");
    expect(registrations[0]?.clientInstanceID).toBe(state.clientInstanceID);
    expect(state.registrationFresherThan("ses_a", 60_000)).toBe(true);
  });

  test("a registration a refused task asked for is never sent", async () => {
    const { state, control, registrations } = createHarness();
    control.open = "ses_a";
    const release = Promise.withResolvers<void>();
    const running = state.passes.run(async (handle) => {
      handle.actFor("ses_a");
      await release.promise;
      return handle.register(registrationFor("ses_a"));
    });
    control.open = "ses_b";
    release.resolve();
    expect(await running).toBeUndefined();
    expect(registrations).toEqual([]);
    expect(state.registrationFresherThan("ses_a", 60_000)).toBe(false);
  });
});

describe("local role convergence", () => {
  const ALERTS = "notifications.slack.*.C0ALERTS.message";
  const BUILDS = "notifications.slack.*.C0BUILDS.message";

  const withRoleSubjects = (...already: string[]) => {
    const followed = new Set(already);
    const topics = createRoleTopicFollows({
      followed,
      roleTopics: readRoleTopics(JSON.stringify({ alpha: [ALERTS], "ACME.alpha": [BUILDS] })),
      owns: (_session, subject) => already.includes(subject),
      follow: (topic) => {
        if (followed.has(topic)) return [];
        followed.add(topic);
        return [topic];
      },
    });
    return { ...createHarness(topics), topics, followed };
  };

  const expireClaim = async (harness: Harness, role: string, sessionID = "ses_a") => {
    const { state, control } = harness;
    const arrived = Promise.withResolvers<void>();
    const answer = Promise.withResolvers<void>();
    const finished = Promise.withResolvers<void>();
    let answered = false;
    control.open = sessionID;
    control.deadlineMs = 1_000;
    control.setRole = async () => {
      arrived.resolve();
      await answer.promise;
      answered = true;
      return grantFor(sessionID);
    };
    const claiming = state.roleMoves.run(async (handle) => {
      handle.actFor(sessionID);
      try {
        return await handle.claimRole(role);
      } finally {
        finished.resolve();
      }
    });
    const abandoned = expectAbandoned(claiming);
    try {
      await arrived.promise;
      jest.advanceTimersByTime(1_000);
      await abandoned;
    } catch (error) {
      answer.resolve();
      await finished.promise;
      throw error;
    }
    return {
      answered: () => answered,
      finish: async () => {
        answer.resolve();
        await finished.promise;
      },
    };
  };

  test("local owner mask: a temporary same-role projection cannot reopen the actual holder's refusal", async () => {
    const harness = withRoleSubjects();
    const { state, control, topics, followed, claims, registrations, closedSubjects, releases } =
      harness;
    expect(await harness.hold("alpha", "ses_a")).toEqual({ claimed: true, warnings: [] });
    expect(state.heldRole()).toBe("alpha");
    expect(state.holdSessionID()).toBe("ses_a");
    expect(state.holdIsUnconfirmed()).toBe(false);
    expect(topics.subjects()).toEqual([ALERTS]);
    expect([...followed]).toEqual([ALERTS]);
    topics.registered([ALERTS]);
    topics.refuse("alpha", "ses_a", [ALERTS]);
    followed.delete(ALERTS);
    expect(topics.subjects()).toEqual([]);
    expect([...followed]).toEqual([]);

    control.open = "ses_b";
    const temporary = topics.prepare("_.alpha", "ses_b");
    expect(temporary.current()).toBe(true);
    expect(temporary.commit()).toBe(true);
    expect(topics.role()).toMatchObject({ role: "_.alpha", sessionID: "ses_b" });
    expect(topics.subjects()).toEqual([ALERTS]);
    expect([...followed]).toEqual([ALERTS]);
    expect(
      await state.refreshRegistration({
        ...registrationFor("ses_b"),
        topics: ["agent.ses_b", ...followed],
      })
    ).toEqual(subscribeResultFor("ses_b"));
    expect(state.holdSessionID()).toBe("ses_a");
    expect(state.holdIsUnconfirmed()).toBe(false);
    expect(state.roleEndCount()).toBe(0);
    expect(claims.map(({ role, sessionID }) => ({ role, sessionID }))).toEqual([
      { role: "alpha", sessionID: "ses_a" },
    ]);
    expect(closedSubjects).toEqual([]);
    expect(releases).toEqual([]);

    control.open = "ses_a";
    expect(state.holdContinues("ses_a", "_.alpha", ["ses_a"])).toBe(true);
    state.endUnwantedRole("ses_a", "_.alpha", ["ses_a"]);
    const recovery = topics.prepare("alpha", "ses_a");
    expect(recovery.current()).toBe(true);
    expect(recovery.commit()).toBe(true);
    for (const subject of recovery.dropped) followed.delete(subject);
    expect(topics.subjects()).toEqual([]);
    expect([...followed]).toEqual([]);
    expect(topics.role()).toMatchObject({ role: "alpha", sessionID: "ses_a" });
    expect(state.heldRole()).toBe("alpha");
    expect(state.holdSessionID()).toBe("ses_a");
    expect(state.roleEndCount()).toBe(0);
    expect(
      await state.refreshRegistration({
        ...registrationFor("ses_a"),
        topics: ["agent.ses_a", ...followed],
      })
    ).toEqual(subscribeResultFor("ses_a"));
    expect(registrations.map(({ sessionID, topics }) => ({ sessionID, topics }))).toEqual([
      { sessionID: "ses_b", topics: ["agent.ses_b", ALERTS] },
      { sessionID: "ses_a", topics: ["agent.ses_a"] },
    ]);
    expect(claims.map(({ role, sessionID }) => ({ role, sessionID }))).toEqual([
      { role: "alpha", sessionID: "ses_a" },
    ]);
    await state.handBackAllHolds({ warn: () => undefined });
    expect(releases).toEqual([
      {
        sessionID: "ses_a",
        topics: ["notifications.role.alpha"],
        clientInstanceID: state.clientInstanceID,
      },
    ]);
  });

  test("local owner mask: a confirmed same-role transfer opens the new owner's topics without its projection", async () => {
    const harness = withRoleSubjects(BUILDS);
    const {
      state,
      control,
      topics,
      followed,
      claims,
      registrations,
      roleEntries,
      closedSubjects,
      releases,
    } = harness;
    expect(await harness.hold("alpha", "ses_a")).toEqual({ claimed: true, warnings: [] });
    expect(topics.subjects()).toEqual([ALERTS]);
    expect([...followed].sort()).toEqual([ALERTS, BUILDS]);
    expect(topics.roleOnly(ALERTS)).toBe(true);
    expect(topics.roleOnly(BUILDS)).toBe(false);
    state.markRoleBoundSubjects([CONTROLLER_NOTICE], "alpha");
    topics.registered(["agent.ses_a", ...followed]);
    topics.refuse("alpha", "ses_a", [ALERTS]);
    followed.delete(ALERTS);
    expect(topics.subjects()).toEqual([]);
    expect([...followed]).toEqual([BUILDS]);
    expect(topics.role()).toMatchObject({ role: "alpha", sessionID: "ses_a" });
    expect(state.heldRole()).toBe("alpha");
    expect(state.holdSessionID()).toBe("ses_a");
    expect(state.holdIsUnconfirmed()).toBe(false);
    expect(releases).toEqual([]);

    const warnings = ["alpha transferred to this session"];
    control.setRole = async ({ sessionID }) => grantFor(sessionID, warnings);
    expect(await harness.hold("_.alpha", "ses_b")).toEqual({ claimed: true, warnings });
    expect(state.heldRole()).toBe("alpha");
    expect(state.holdSessionID()).toBe("ses_b");
    expect(state.holdIsUnconfirmed()).toBe(false);
    expect(state.refusalFor("ses_b")).toBeUndefined();
    expect(state.isRoleBound(CONTROLLER_NOTICE)).toBe(false);
    expect(claims.map(({ role, sessionID }) => ({ role, sessionID }))).toEqual([
      { role: "alpha", sessionID: "ses_a" },
      { role: "_.alpha", sessionID: "ses_b" },
    ]);
    expect(roleEntries.map(({ role, sessionID }) => ({ role, sessionID }))).toEqual([
      { role: "alpha", sessionID: "ses_a" },
      { role: "alpha", sessionID: "ses_b" },
    ]);
    expect(closedSubjects).toEqual([CONTROLLER_NOTICE]);
    expect(releases).toEqual([]);
    expect(topics.role()).toMatchObject({ role: "alpha", sessionID: "ses_b" });
    expect(topics.subjects()).toEqual([ALERTS]);
    expect([...followed].sort()).toEqual([ALERTS, BUILDS]);
    expect(topics.roleOnly(ALERTS)).toBe(true);
    expect(topics.roleOnly(BUILDS)).toBe(false);
    expect(
      await state.refreshRegistration({
        ...registrationFor("ses_b"),
        topics: ["agent.ses_b", ...followed],
      })
    ).toEqual(subscribeResultFor("ses_b"));
    expect(registrations[0]?.topics.slice().sort()).toEqual(["agent.ses_b", ALERTS, BUILDS]);

    expect(
      await state.roleMoves.run(async (handle) => {
        handle.actFor("ses_b");
        return handle.handBackHeldRole(false);
      })
    ).toEqual({ role: "alpha", pluginHeld: false });
    expect(state.heldRole()).toBeUndefined();
    expect(state.holdSessionID()).toBeUndefined();
    expect(closedSubjects).toEqual([CONTROLLER_NOTICE, ALERTS]);
    for (const subject of closedSubjects) followed.delete(subject);
    expect([...followed]).toEqual([BUILDS]);
    expect(releases).toEqual([
      {
        sessionID: "ses_b",
        topics: ["notifications.role.alpha"],
        clientInstanceID: state.clientInstanceID,
      },
    ]);
  });

  test.each([
    { claimed: "alpha", recorded: "_.alpha", wire: "notifications.role.alpha" },
    { claimed: "_.alpha", recorded: "alpha", wire: "notifications.role._.alpha" },
  ])(
    "local role convergence: a held alias preserves replay refusal without a grant: %p",
    async (row) => {
      const harness = withRoleSubjects();
      const { state, topics, followed, claims, closedSubjects, releases } = harness;
      expect(await harness.hold(row.claimed, "ses_a")).toEqual({ claimed: true, warnings: [] });
      expect(state.heldRole()).toBe(row.claimed);
      expect(state.holdIsUnconfirmed()).toBe(false);
      expect(topics.subjects()).toEqual([ALERTS]);
      expect([...followed]).toEqual([ALERTS]);
      state.markRoleBoundSubjects([CONTROLLER_NOTICE], row.claimed);
      topics.refuse(row.claimed, "ses_a", [ALERTS]);
      followed.delete(ALERTS);
      expect(topics.subjects()).toEqual([]);
      expect([...followed]).toEqual([]);
      expect(claims.map((claim) => claim.role)).toEqual([row.claimed]);

      const continues = state.holdContinues("ses_a", row.recorded, ["ses_a"]);
      state.endUnwantedRole("ses_a", row.recorded, ["ses_a"]);
      expect(state.heldRole()).toBe(row.claimed);
      expect(continues).toBe(true);
      expect(state.holdSessionID()).toBe("ses_a");
      expect(state.roleEndCount()).toBe(0);
      expect(state.isRoleBound(CONTROLLER_NOTICE)).toBe(true);
      expect(closedSubjects).toEqual([]);
      expect(releases).toEqual([]);
      expect(topics.prepare(row.recorded, "ses_a").commit()).toBe(true);
      expect(topics.subjects()).toEqual([]);
      expect([...followed]).toEqual([]);
      expect(claims.map((claim) => claim.role)).toEqual([row.claimed]);

      await state.handBackAllHolds({ warn: () => undefined });
      expect(releases).toEqual([
        {
          sessionID: "ses_a",
          topics: [row.wire],
          clientInstanceID: state.clientInstanceID,
        },
      ]);
      expect(closedSubjects).toEqual([]);
    }
  );

  test.each([
    { claimed: "alpha", wanted: "_.alpha", wire: "notifications.role.alpha" },
    { claimed: "_.alpha", wanted: "alpha", wire: "notifications.role._.alpha" },
  ])(
    "local role convergence: an alias settles a late grant without clearing replay refusal: %p",
    async (row) => {
      jest.useFakeTimers();
      const harness = withRoleSubjects();
      const { state, control, topics, followed, roleEntries, releases } = harness;
      topics.open(row.claimed, "ses_a");
      topics.refuse(row.claimed, "ses_a", [ALERTS]);
      followed.delete(ALERTS);
      const late = await expireClaim(harness, row.claimed);
      expect(late.answered()).toBe(false);
      expect(state.heldRole()).toBeUndefined();
      await late.finish();
      expect(state.heldRole()).toBeUndefined();
      expect(roleEntries).toEqual([]);
      expect(topics.subjects()).toEqual([]);
      expect(releases).toEqual([]);
      control.deadlineMs = 60_000;

      const adopted = await state.roleMoves.run(async (handle) => {
        handle.actFor("ses_a");
        return handle.settleEndedHolds(row.wanted);
      });
      expect(adopted).toBe(true);
      expect(state.heldRole()).toBe(row.claimed);
      expect(state.holdSessionID()).toBe("ses_a");
      expect(state.holdIsUnconfirmed()).toBe(true);
      expect(topics.subjects()).toEqual([]);
      expect([...followed]).toEqual([]);
      expect(releases).toEqual([]);
      await state.handBackAllHolds({ warn: () => undefined });
      expect(releases.map((release) => release.topics)).toEqual([[row.wire]]);
    }
  );

  test("local role convergence: an alias owner transfer closes outgoing notices and keeps B's role", async () => {
    const harness = withRoleSubjects();
    const { state, control, topics, closedSubjects, releases } = harness;
    await harness.hold("alpha", "ses_a");
    state.markRoleBoundSubjects([CONTROLLER_NOTICE], "alpha");
    expect(state.heldRole()).toBe("alpha");
    expect(topics.subjects()).toEqual([ALERTS]);
    control.open = "ses_b";

    await state.adoptClaimAfterSessionMoved(
      "notifications.role._.alpha",
      "ses_b",
      "notifications.role.alpha",
      "ses_a"
    );
    expect(state.roleEndCount()).toBe(0);
    expect(state.heldRole()).toBe("_.alpha");
    expect(state.holdSessionID()).toBe("ses_b");
    expect(state.isRoleBound(CONTROLLER_NOTICE)).toBe(false);
    expect(topics.subjects()).toEqual([ALERTS]);
    expect(closedSubjects).toContain(CONTROLLER_NOTICE);
    expect(releases).toEqual([]);
    await state.handBackAllHolds({ warn: () => undefined });
    expect(releases).toEqual([
      {
        sessionID: "ses_b",
        topics: ["notifications.role._.alpha"],
        clientInstanceID: state.clientInstanceID,
      },
    ]);
  });

  test.each(["independent", "child"] as const)(
    "local role convergence: an alias transfer preserves B's %s notice delivery",
    async (right) => {
      const harness = withRoleSubjects();
      const { state, control, topics, followed, releases } = harness;
      const fixture = roleFixtureOf(topics);
      await harness.hold("alpha", "ses_a");
      state.markRoleBoundSubjects([CONTROLLER_NOTICE], "alpha");
      control.open = "ses_b";
      if (right === "independent") fixture.own("ses_b", CONTROLLER_NOTICE, true);
      else fixture.children.add(CONTROLLER_NOTICE);
      followed.add(CONTROLLER_NOTICE);
      const from = fixture.effects.length;
      await state.adoptClaimAfterSessionMoved(
        "notifications.role._.alpha", "ses_b", ALPHA, "ses_a"
      );
      const effects = fixture.effects.slice(from);
      expect(state.holdSessionID()).toBe("ses_b");
      expect(state.isRoleBound(CONTROLLER_NOTICE)).toBe(false);
      expect(followed.has(CONTROLLER_NOTICE)).toBe(right === "independent");
      expect(fixture.children.has(CONTROLLER_NOTICE)).toBe(right === "child");
      expect(followed.has(ALERTS)).toBe(true);
      expect(effects).toContainEqual({
        kind: "ended", role: "alpha", session: "ses_a", reason: "transfer",
      });
      expect(effects.filter((effect) => effect.kind === "remove" &&
        effect.removal.session === "ses_b")).toEqual([]);
      expect(releases).toEqual([]);
    }
  );

  test("local role convergence: a continuing fork establishes B's notice binding before A closes", async () => {
    const harness = withRoleSubjects();
    const { state, control, topics, followed, releases } = harness;
    const fixture = roleFixtureOf(topics);
    await harness.hold("alpha", "ses_a");
    state.markRoleBoundSubjects([CONTROLLER_NOTICE], "alpha");
    followed.add(CONTROLLER_NOTICE);
    fixture.lineage.set("ses_b", ["ses_a"]);
    control.open = "ses_b";
    followed.add(CONTROLLER_NOTICE);
    const from = fixture.effects.length;
    await state.adoptClaimAfterSessionMoved(
      "notifications.role._.alpha", "ses_b", ALPHA, "ses_a"
    );
    expect(state.pluginRoleOwner()).toBe("ses_b");
    expect(state.pluginRoleSubjects()).toEqual([CONTROLLER_NOTICE]);
    expect(followed.has(CONTROLLER_NOTICE)).toBe(true);
    fixture.transition({ kind: "noticeEnded", session: "ses_a", subjects: [CONTROLLER_NOTICE] });
    expect(state.pluginRoleOwner()).toBe("ses_b");
    expect(followed.has(CONTROLLER_NOTICE)).toBe(true);
    expect(fixture.effects.slice(from).filter((effect) =>
      effect.kind === "remove" && effect.removal.session === "ses_b")).toEqual([]);
    expect(releases).toEqual([]);
  });

  test.each([
    {
      decision: "continuing hold",
      holder: "ses_a",
      granted: false,
      result: { decided: true },
      held: "alpha",
      refusal: undefined,
      claims: ["alpha"],
      subjects: [],
      closed: [],
      releases: [["notifications.role.alpha"]],
    },
    {
      decision: "superseding refusal",
      holder: "ses_other",
      granted: false,
      result: { decided: true },
      held: undefined,
      refusal: "_.alpha",
      claims: ["alpha", "_.alpha"],
      subjects: [],
      closed: [CONTROLLER_NOTICE],
      releases: [],
    },
    {
      decision: "confirmed new grant",
      holder: "ses_other",
      granted: true,
      result: { decided: true, regain: "reclaimed" },
      held: "_.alpha",
      refusal: undefined,
      claims: ["alpha", "_.alpha"],
      subjects: [ALERTS],
      closed: [],
      releases: [["notifications.role._.alpha"]],
    },
  ])("local role convergence: alias reassertion applies the listener decision: %p", async (row) => {
    const harness = withRoleSubjects();
    const { state, control, topics, followed, claims, closedSubjects, releases } = harness;
    await harness.hold("alpha", "ses_a");
    expect(state.heldRole()).toBe("alpha");
    expect(topics.subjects()).toEqual([ALERTS]);
    state.markRoleBoundSubjects([CONTROLLER_NOTICE], "alpha");
    topics.refuse("alpha", "ses_a", [ALERTS]);
    followed.delete(ALERTS);
    expect(topics.subjects()).toEqual([]);
    expect(claims.map((claim) => claim.role)).toEqual(["alpha"]);
    control.getRole = async (role) => ({
      role,
      holder: row.holder,
      client_instance_id: state.clientInstanceID,
      last_seen: 2,
      state: "live",
    });
    control.setRole = async () =>
      row.granted ? grantFor("ses_a") : { claimed: false, holder: "ses_other" };

    const result = await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.reassertRole("_.alpha", false);
    });
    expect(result).toEqual(row.result);
    expect(state.heldRole()).toBe(row.held);
    expect(state.refusalFor("ses_a")).toBe(row.refusal);
    expect<readonly string[]>(claims.map((claim) => claim.role)).toEqual(row.claims);
    expect(topics.subjects()).toEqual(row.subjects);
    expect<readonly string[]>([...followed]).toEqual(row.subjects);
    expect<readonly string[]>(closedSubjects).toEqual(row.closed);
    await state.handBackAllHolds({ warn: () => undefined });
    expect<readonly (readonly string[])[]>(releases.map((release) => release.topics)).toEqual(
      row.releases
    );
  });

  test("local role convergence: a different project ends the hold and opens only its own subjects", async () => {
    const harness = withRoleSubjects();
    const { state, topics, followed, closedSubjects, releases } = harness;
    await harness.hold("alpha", "ses_a");
    expect(topics.subjects()).toEqual([ALERTS]);
    state.markRoleBoundSubjects([CONTROLLER_NOTICE], "alpha");
    topics.refuse("alpha", "ses_a", [ALERTS]);
    followed.delete(ALERTS);
    expect(state.holdContinues("ses_a", "ACME.alpha", ["ses_a"])).toBe(false);
    state.endUnwantedRole("ses_a", "ACME.alpha", ["ses_a"]);
    expect(state.heldRole()).toBeUndefined();
    expect(state.roleEndCount()).toBe(1);
    expect(closedSubjects).toEqual([CONTROLLER_NOTICE]);
    expect(
      await state.roleMoves.run(async (handle) => {
        handle.actFor("ses_a");
        return handle.settleEndedHolds("ACME.alpha");
      })
    ).toBe(false);
    expect(releases.map((release) => release.topics)).toEqual([["notifications.role.alpha"]]);
    await harness.hold("ACME.alpha", "ses_a");
    expect(state.heldRole()).toBe("ACME.alpha");
    expect(topics.subjects()).toEqual([BUILDS]);
    expect([...followed]).toEqual([BUILDS]);
    await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.handBackHeldRole(false);
    });
    expect(closedSubjects).toEqual([CONTROLLER_NOTICE, BUILDS]);
    expect(releases.map((release) => release.topics)).toEqual([
      ["notifications.role.alpha"],
      ["notifications.role.ACME.alpha"],
    ]);
  });

  test("local role convergence: an alias refusal observes the abandoned hold without rewriting its release topic", async () => {
    const harness = createHarness();
    const { state, control, claims, releases } = harness;
    await harness.hold("alpha", "ses_a");
    control.unsubscribe = async () => {
      throw new Error("release failed");
    };
    await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.handBackHeldRole(false);
    });
    expect(state.heldRole()).toBeUndefined();
    expect(releases.map((release) => release.topics)).toEqual([["notifications.role.alpha"]]);
    const reads: string[] = [];
    control.getRole = async (role) => {
      reads.push(role);
      return { role, holder: "ses_a", last_seen: 2, state: "live" };
    };
    control.open = "ses_b";
    control.setRole = async () => ({ claimed: false, holder: "ses_a" });
    const refused = await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_b");
      return handle.claimRole("_.alpha", { soft: true });
    });
    expect(refused).toEqual({ claimed: false });
    expect(claims.map((claim) => claim.role)).toEqual(["alpha", "_.alpha"]);
    expect(reads).toEqual(["_.alpha"]);
    expect(state.refusalFor("ses_b")).toBeUndefined();
    control.unsubscribe = async () => {};
    await state.handBackAllHolds({ warn: () => undefined });
    expect(releases.map((release) => release.topics)).toEqual([
      ["notifications.role.alpha"],
      ["notifications.role.alpha"],
    ]);
    expect(releases.at(-1)?.sessionID).toBe("ses_a");
  });

  test.each([
    {
      second: "alpha",
      claims: ["alpha", "alpha", "beta"],
      releases: [
        ["notifications.role.alpha"],
        ["notifications.role.beta"],
        ["notifications.role.alpha"],
      ],
    },
    {
      second: "_.alpha",
      claims: ["alpha", "_.alpha", "beta"],
      releases: [
        ["notifications.role.alpha"],
        ["notifications.role.beta"],
        ["notifications.role._.alpha"],
      ],
    },
  ])(
    "local role convergence: registration cannot revive an accounted late hold: %p",
    async (row) => {
      jest.useFakeTimers();
      const harness = withRoleSubjects();
      const { state, control, topics, followed, claims, roleEntries, releases, warnings } = harness;
      const old = await expireClaim(harness, "alpha");
      await old.finish();
      const second = await expireClaim(harness, row.second);
      const releasingQ = Promise.withResolvers<void>();
      const answerQ = Promise.withResolvers<void>();
      let settling: Promise<boolean | undefined> | undefined;
      let qAnswered = false;
      let sAttempts = 0;
      try {
        const q = await expireClaim(harness, "beta");
        await q.finish();
        expect(second.answered()).toBe(false);
        expect<readonly string[]>(claims.map((claim) => claim.role)).toEqual(row.claims);
        expect(state.heldRole()).toBeUndefined();
        expect(roleEntries).toEqual([]);
        expect(releases).toEqual([]);
        expect(topics.subjects()).toEqual([]);
        expect([...followed]).toEqual([]);
        control.deadlineMs = 60_000;
        control.unsubscribe = async ({ topics: releasing }) => {
          if (releasing.includes(BETA)) {
            releasingQ.resolve();
            await answerQ.promise;
            qAnswered = true;
            return;
          }
          sAttempts += 1;
          if (sAttempts === 1) throw new Error("old release failed");
        };
        settling = state.roleMoves.run(async (handle) => {
          handle.actFor("ses_a");
          return handle.settleEndedHolds(undefined);
        });
        await releasingQ.promise;
        expect(releases.map((release) => release.topics)).toEqual([
          ["notifications.role.alpha"],
          ["notifications.role.beta"],
        ]);
        expect(warnings.map((warning) => warning.context)).toEqual([
          {
            topic: "notifications.role.alpha",
            sessionID: "ses_a",
            error: "old release failed",
          },
        ]);
        expect(qAnswered).toBe(false);
        await second.finish();
        expect(second.answered()).toBe(true);
        expect(qAnswered).toBe(false);
        expect(releases).toHaveLength(2);
        expect<readonly string[]>(claims.map((claim) => claim.role)).toEqual(row.claims);
        expect(state.heldRole()).toBeUndefined();
        answerQ.resolve();
        expect(await settling).toBe(false);
        expect(qAnswered).toBe(true);
        expect(sAttempts).toBe(2);
        expect<readonly (readonly string[])[]>(releases.map((release) => release.topics)).toEqual(
          row.releases
        );
        expect(roleEntries).toEqual([]);
        expect(topics.subjects()).toEqual([]);

        await state.refreshRegistration(registrationFor("ses_a"));
        const adopted = await state.roleMoves.run(async (handle) => {
          handle.actFor("ses_a");
          return handle.settleEndedHolds("alpha");
        });
        expect(adopted).toBe(false);
        expect(state.heldRole()).toBeUndefined();
        expect(topics.subjects()).toEqual([]);
        expect([...followed]).toEqual([]);
        expect<readonly (readonly string[])[]>(releases.map((release) => release.topics)).toEqual(
          row.releases
        );
        const beforeStop = releases.length;
        await state.handBackAllHolds({ warn: () => undefined });
        expect(releases.slice(beforeStop)).toEqual([]);
      } finally {
        await second.finish();
        answerQ.resolve();
        await settling;
      }
    }
  );

  test("local role convergence: a genuinely new pending alias survives registration with its exact release topic", async () => {
    jest.useFakeTimers();
    const harness = withRoleSubjects();
    const { state, control, topics, followed, releases } = harness;
    const old = await expireClaim(harness, "alpha");
    await old.finish();
    control.deadlineMs = 60_000;
    control.unsubscribe = async () => {
      throw new Error("old release failed");
    };
    expect(
      await state.roleMoves.run(async (handle) => {
        handle.actFor("ses_a");
        return handle.settleEndedHolds(undefined);
      })
    ).toBe(false);
    expect(releases.map((release) => release.topics)).toEqual([["notifications.role.alpha"]]);
    const fresh = await expireClaim(harness, "_.alpha");
    await fresh.finish();
    expect(state.heldRole()).toBeUndefined();
    expect(topics.subjects()).toEqual([]);
    control.unsubscribe = async () => {};
    await state.refreshRegistration(registrationFor("ses_a"));
    expect(state.heldRole()).toBeUndefined();
    expect([...followed]).toEqual([]);
    const beforeStop = releases.length;
    await state.handBackAllHolds({ warn: () => undefined });
    expect(releases.slice(beforeStop)).toEqual([
      {
        sessionID: "ses_a",
        topics: ["notifications.role._.alpha"],
        clientInstanceID: state.clientInstanceID,
      },
    ]);
  });

  test("local role convergence: a late failed release cannot resurrect a hold forgotten by a new grant", async () => {
    const harness = createHarness();
    const { state, control, releases } = harness;
    await harness.hold("alpha", "ses_a");
    jest.useFakeTimers();
    const releasing = Promise.withResolvers<void>();
    const answer = Promise.withResolvers<void>();
    const finished = Promise.withResolvers<void>();
    control.deadlineMs = 1_000;
    control.unsubscribe = async () => {
      releasing.resolve();
      await answer.promise;
      throw new Error("late release failed");
    };
    const ending = state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      try {
        return await handle.handBackHeldRole(false);
      } finally {
        finished.resolve();
      }
    });
    const abandoned = expectAbandoned(ending);
    try {
      await releasing.promise;
      expect(state.heldRole()).toBeUndefined();
      jest.advanceTimersByTime(1_000);
      await abandoned;
      control.deadlineMs = 60_000;
      control.unsubscribe = async () => {};
      await harness.hold("_.alpha", "ses_a");
      expect(state.heldRole()).toBe("_.alpha");
      expect(state.holdIsUnconfirmed()).toBe(false);
      answer.resolve();
      await finished.promise;
      state.endUnwantedRole("ses_a", null, ["ses_a"]);
      await state.roleMoves.run(async (handle) => {
        handle.actFor("ses_a");
        return handle.settleEndedHolds(undefined);
      });
      expect(releases.map((release) => release.topics)).toEqual([
        ["notifications.role.alpha"],
        ["notifications.role._.alpha"],
      ]);
      await state.refreshRegistration(registrationFor("ses_a"));
      expect(
        await state.roleMoves.run(async (handle) => {
          handle.actFor("ses_a");
          return handle.settleEndedHolds("_.alpha");
        })
      ).toBe(false);
      expect(state.heldRole()).toBeUndefined();
      const beforeStop = releases.length;
      await state.handBackAllHolds({ warn: () => undefined });
      expect(releases.slice(beforeStop)).toEqual([]);
    } finally {
      answer.resolve();
      await finished.promise;
    }
  });

  test("local authority model: a delayed old claim obligation defers rather than retiring a newer authorized owner", async () => {
    jest.useFakeTimers();
    const harness = withRoleSubjects();
    const { state, control, topics, followed, releases } = harness;
    const late = await expireClaim(harness, "alpha", "ses_b");
    try {
      control.deadlineMs = 60_000;
      control.setRole = async ({ sessionID }) => grantFor(sessionID);
      expect(await harness.hold("alpha", "ses_a")).toEqual({ claimed: true, warnings: [] });
      topics.refuse("alpha", "ses_a", [ALERTS]);
      followed.delete(ALERTS);

      expect(late.answered()).toBe(false);
      expect(state.heldRole()).toBe("alpha");
      expect(state.holdSessionID()).toBe("ses_a");
      expect(state.holdIsUnconfirmed()).toBe(false);
      expect(state.holdTopicsAuthorized("ses_a", "alpha")).toBe(true);
      expect(topics.prepare("alpha", "ses_a", "continuing").subjects).toEqual([]);
      expect(releases).toEqual([]);

      await late.finish();
      expect(late.answered()).toBe(true);

      control.open = "ses_b";
      const adopted = await state.roleMoves.run(async (handle) => {
        handle.actFor("ses_b");
        return handle.settleEndedHolds("alpha");
      });

      expect(adopted).toBe(false);
      expect(state.heldRole()).toBe("alpha");
      expect(state.holdSessionID()).toBe("ses_a");
      expect(state.holdIsUnconfirmed()).toBe(false);
      expect(state.holdTopicsAuthorized("ses_a", "alpha")).toBe(true);
      expect(topics.prepare("alpha", "ses_a", "continuing").subjects).toEqual([]);
      expect(releases).toEqual([]);

      await state.handBackAllHolds({ warn: () => undefined });
      expect(releases).toHaveLength(2);
      expect(releases).toEqual(
        expect.arrayContaining([
          {
            sessionID: "ses_a",
            topics: ["notifications.role.alpha"],
            clientInstanceID: state.clientInstanceID,
          },
          {
            sessionID: "ses_b",
            topics: ["notifications.role.alpha"],
            clientInstanceID: state.clientInstanceID,
          },
        ])
      );
    } finally {
      await late.finish();
    }
  });

  test("local authority model: a delayed duplicate obligation for the same held owner drops without downgrading authority", async () => {
    jest.useFakeTimers();
    const harness = withRoleSubjects();
    const { state, control, topics, followed, releases } = harness;
    const late = await expireClaim(harness, "alpha", "ses_a");
    try {
      control.deadlineMs = 60_000;
      control.setRole = async ({ sessionID }) => grantFor(sessionID);
      expect(await harness.hold("alpha", "ses_a")).toEqual({ claimed: true, warnings: [] });
      topics.refuse("alpha", "ses_a", [ALERTS]);
      followed.delete(ALERTS);

      expect(late.answered()).toBe(false);
      expect(state.heldRole()).toBe("alpha");
      expect(state.holdSessionID()).toBe("ses_a");
      expect(state.holdIsUnconfirmed()).toBe(false);
      expect(state.holdTopicsAuthorized("ses_a", "alpha")).toBe(true);
      expect(topics.prepare("alpha", "ses_a", "continuing").subjects).toEqual([]);
      expect(releases).toEqual([]);

      await late.finish();
      expect(late.answered()).toBe(true);

      const adopted = await state.roleMoves.run(async (handle) => {
        handle.actFor("ses_a");
        return handle.settleEndedHolds("alpha");
      });

      expect(adopted).toBe(false);
      expect(state.heldRole()).toBe("alpha");
      expect(state.holdSessionID()).toBe("ses_a");
      expect(state.holdIsUnconfirmed()).toBe(false);
      expect(state.holdTopicsAuthorized("ses_a", "alpha")).toBe(true);
      expect(topics.prepare("alpha", "ses_a", "continuing").subjects).toEqual([]);
      expect(releases).toEqual([]);

      await state.handBackAllHolds({ warn: () => undefined });
      expect(releases).toEqual([
        {
          sessionID: "ses_a",
          topics: ["notifications.role.alpha"],
          clientInstanceID: state.clientInstanceID,
        },
      ]);
    } finally {
      await late.finish();
    }
  });

  test("addressed authority lifetime: F2 a closed owner's duplicate cannot release its genuinely continued hold", async () => {
    jest.useFakeTimers();
    const harness = withRoleSubjects();
    const { state, control, topics, releases } = harness;
    const late = await expireClaim(harness, "alpha", "ses_a");
    try {
      control.deadlineMs = 60_000;
      control.setRole = async ({ sessionID }) => grantFor(sessionID);
      expect(await harness.hold("alpha", "ses_a")).toEqual({ claimed: true, warnings: [] });
      expect(late.answered()).toBe(false);
      await late.finish();
      expect(late.answered()).toBe(true);
      control.open = "ses_b";
      expect(state.holdContinues("ses_b", "_.alpha", ["ses_b"])).toBe(true);
      state.endUnwantedRole("ses_b", "_.alpha", ["ses_b"]);
      expect(state.holdSessionID()).toBe("ses_a");
      expect(state.holdTopicsAuthorized("ses_a", "alpha")).toBe(true);
      expect(releases).toEqual([]);

      const adopted = await state.roleMoves.run(async (handle) => {
        handle.actFor("ses_b");
        return handle.settleEndedHolds("_.alpha");
      });

      expect(releases).toEqual([]);
      expect(adopted).toBe(false);
      expect(state.holdSessionID()).toBe("ses_a");
      expect(state.holdIsUnconfirmed()).toBe(false);
      expect(topics.subjects()).toEqual([ALERTS]);
      await state.handBackAllHolds({ warn: () => undefined });
      expect(releases).toEqual([
        {
          sessionID: "ses_a",
          topics: ["notifications.role.alpha"],
          clientInstanceID: state.clientInstanceID,
        },
      ]);
    } finally {
      await late.finish();
    }
  });

  test("addressed authority lifetime: F7 a missing-holder heartbeat waits before reclaiming an unready confirmed hold", async () => {
    const harness = withRoleSubjects();
    const { state, control, topics, claims, notices, releases } = harness;
    harness.oweCleanup();
    expect(await harness.hold("alpha", "ses_a")).toEqual({ claimed: true, warnings: [] });
    expect(state.holdSessionID()).toBe("ses_a");
    expect(state.holdIsUnconfirmed()).toBe(false);
    expect(state.holdTopicsAuthorized("ses_a", "alpha")).toBe(true);
    expect(topics.role()).toBeUndefined();
    claims.length = 0;
    notices.length = 0;
    let holderReads = 0;
    control.getRole = async () => {
      holderReads += 1;
      throw apiError(404);
    };

    const result = await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.reassertRole("_.alpha", false);
    });

    expect(holderReads).toBe(1);
    expect(claims).toEqual([]);
    expect(result).toEqual({ decided: false });
    expect(state.holdSessionID()).toBe("ses_a");
    expect(state.holdIsUnconfirmed()).toBe(false);
    expect(topics.role()).toBeUndefined();
    expect(notices).toEqual([]);
    expect(releases).toEqual([]);

    harness.finishCleanup();
    expect(
      await state.roleMoves.run(async (handle) => {
        handle.actFor("ses_a");
        return handle.reassertRole("_.alpha", false);
      })
    ).toEqual({ decided: true, regain: "reclaimed" });
    expect(claims).toEqual([
      {
        sessionID: "ses_a",
        role: "_.alpha",
        soft: true,
        clientInstanceID: state.clientInstanceID,
      },
    ]);
    expect(topics.subjects()).toEqual([ALERTS]);
    await state.handBackAllHolds({ warn: () => undefined });
    expect(releases.map(({ sessionID, topics }) => ({ sessionID, topics }))).toEqual([
      { sessionID: "ses_a", topics: ["notifications.role._.alpha"] },
    ]);
  });

  test("local authority model: a non-soft explicit refusal retires addressed proof only when another session holds the role", async () => {
    const harness = withRoleSubjects();
    const { state, control, topics, followed } = harness;
    control.open = "ses_a";
    topics.open("alpha", "ses_a");
    topics.refuse("alpha", "ses_a", [ALERTS]);
    followed.delete(ALERTS);

    expect(topics.prepare("alpha", "ses_a", "continuing").subjects).toEqual([]);

    control.setRole = async () => ({ claimed: false, holder: "ses_a" });
    await expect(
      state.roleMoves.run(async (handle) => {
        handle.actFor("ses_a");
        return handle.claimRole("alpha", { soft: false });
      })
    ).rejects.toThrow();
    expect(topics.prepare("alpha", "ses_a", "continuing").subjects).toEqual([]);

    control.setRole = async () => ({ claimed: false, holder: "ses_b" });
    await expect(
      state.roleMoves.run(async (handle) => {
        handle.actFor("ses_a");
        return handle.claimRole("alpha", { soft: false });
      })
    ).rejects.toThrow();
    expect(topics.prepare("alpha", "ses_a", "continuing").subjects).toEqual([ALERTS]);
  });
});
