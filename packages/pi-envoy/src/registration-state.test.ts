import { afterEach, describe, expect, jest, test } from "bun:test";
import { BUS_UNANSWERED_PREFIX, ROLE_TOPIC_PREFIX } from "@legion/contracts";
import { messageFor } from "@legion/envoy-client/errors";
import type { RegistrationVisit } from "@legion/envoy-client/registration-lane";
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer";
import {
  EnvoyApiError,
  type EnvoyClient,
  EnvoyUnansweredError,
  EnvoyUnreachedError,
  type Interest,
  type RoleInfo,
  roleClaimMayLand,
  type SetRoleInput,
  type SetRoleResult,
  type SubscribeInput,
  type SubscribeResult,
  type UnsubscribeInput,
} from "@legion/envoy-client/transport";
import { claimAgainReason } from "@legion/pi-shared/legion-claim-core";
import { turn } from "@legion/test-fixtures/fake-clock";
import {
  createRegistrationState,
  type DialLimit,
  type RegistrationInput,
  type RegistrationState,
  type RoleClaimOutcome,
  type TaskHandle,
} from "./registration-state";
import { createRoleTopicFollows, type RoleTopicFollows, readRoleTopics } from "./role-topics";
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
  transcriptSources: { kind: "none" },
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
  continued: readonly string[];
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
  readonly hold: (role: string, id: string) => Promise<RoleClaimOutcome | undefined>;
}

function createHarness(
  roleTopics: RoleTopicFollows = createRoleTopicFollows({
    roleTopics: readRoleTopics(undefined),
    follow: () => [],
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
      if (visit.session !== session) visit = { session };
    },
    continued: [],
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
    sendTask: notUsed("sendTask"),
    claimTask: notUsed("claimTask"),
    receiptTask: notUsed("receiptTask"),
    publish: notUsed("publish"),
    unregisterSession: async (input) => {
      deregistrations.push({
        sessionID: input.sessionID,
        clientInstanceID: input.clientInstanceID,
        ...(input.timeoutMs === undefined ? {} : { timeoutMs: input.timeoutMs }),
      });
    },
    setRole: async (input) => {
      const { signal: _signal, ...claim } = input;
      claims.push(claim);
      return control.setRole(input);
    },
    getRole: async (role) => control.getRole(role),
    listSessions: notUsed("listSessions"),
  };

  const state = createRegistrationState({
    client: () => client,
    subscribe: client.subscribe,
    sessionOpen: (id) => id === control.open,
    mayContinue: (id) => control.continued.includes(id),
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
    closeSubjects: (_sessionID, subjects) => closedSubjects.push(...subjects),
    roleTopics,
  });

  return {
    state,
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

  // If this test fails because it is brittle, delete it.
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

  test("a role claim whose move the queue abandoned is one to make again", async () => {
    const { state, control } = createHarness();
    control.open = "ses_a";
    control.deadlineMs = 200;
    const running = Promise.withResolvers<void>();
    const held = Promise.withResolvers<void>();
    jest.useFakeTimers();
    try {
      const abandoned = state.roleMoves
        .run(async () => {
          running.resolve();
          await held.promise;
          return true;
        })
        .then(
          () => undefined,
          (error: unknown) => error
        );
      await running.promise;
      jest.advanceTimersByTime(200);
      expect(claimAgainReason(await abandoned)).toBeDefined();
    } finally {
      jest.useRealTimers();
      held.resolve();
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
      holder: { known: true, holder: "ses_a" },
    });
    expect(subscribedTopics).toEqual(["notifications.dispatch.issue.A-1"]);
  });

  // If this test fails because it is brittle, delete it.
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
  // If this test fails because it is brittle, delete it.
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

  for (const [held, wanted] of [
    ["alpha", "_.alpha"],
    ["_.alpha", "alpha"],
  ] as const) {
    test(`keeps an ended hold of ${held} for a session that wants the same role as ${wanted}`, async () => {
      const { state, control, handBacks } = createHarness();
      control.open = "ses_a";
      state.recordClaimAfterDeadline(`${ROLE_TOPIC_PREFIX}${held}`, "ses_a");
      const restored = await state.roleMoves.run(async (handle) => {
        handle.actFor("ses_a");
        return handle.settleEndedHolds(wanted);
      });
      expect(restored).toBe(true);
      expect(state.heldRole()).toBe(held);
      expect(handBacks).toEqual([]);
    });
  }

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
  // If this test fails because it is brittle, delete it.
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

  // If this test fails because it is brittle, delete it.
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

  // If this test fails because it is brittle, delete it.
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
  // If this test fails because it is brittle, delete it.
  test("forgets the role the listener refused to that session", async () => {
    const { state, control } = createHarness();
    control.open = "ses_a";
    control.setRole = async () => ({ claimed: false, holder: "ses_newer" });
    const claimed = await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.claimRole("alpha", { soft: true });
    });
    expect(claimed).toEqual({ claimed: false, holder: "ses_newer" });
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

  // If this test fails because it is brittle, delete it.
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
      roleTopics: readRoleTopics(JSON.stringify({ alpha: [ALERTS, OWN] })),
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
    expect(topics.subjects()).toEqual([ALERTS, OWN]);
  });

  test("the role's end closes only what the role alone wanted", async () => {
    const { harness, topics } = harnessWith(OWN);
    await harness.hold("alpha", "ses_a");
    harness.state.endUnwantedRole("ses_b", null, ["ses_b"]);
    expect(harness.closedSubjects).toEqual([ALERTS]);
    expect(topics.subjects()).toEqual([]);
    expect(topics.role()).toBeUndefined();
    expect(harness.state.isRoleBound(ALERTS)).toBe(false);
  });

  test("a hold of another role closes the topics opened for a role no hold landed for", async () => {
    const BUILDS = "notifications.slack.*.C0BUILDS.message";
    const followed = new Set<string>();
    const topics = createRoleTopicFollows({
      roleTopics: readRoleTopics(JSON.stringify({ alpha: [ALERTS], beta: [BUILDS] })),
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
    expect(topics.role()).toEqual({ role: "beta", sessionID: "ses_a" });
    expect(topics.subjects()).toEqual([BUILDS]);
  });

  // If this test fails because it is brittle, delete it.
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
  const ALERTS = "notifications.slack.*.C0ALERTS.message";
  const OWN = "notifications.slack.*.C0OWN.message";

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

  test("a notice that the session follows itself is both its own and the role's, and stays when the role ends", async () => {
    const harness = createHarness();
    const { state } = harness;
    await harness.hold("alpha", "ses_a");
    const isFollowed = (subject: string) => subject === OWN;
    state.markRoleBoundSubjects([CONTROLLER_NOTICE, OWN, ALERTS], "alpha", isFollowed);
    expect(state.claimNotices(ALERTS)).toEqual([ALERTS]);
    expect(state.claimNotices(ALERTS)).toEqual([]);
    const subjects = [CONTROLLER_NOTICE, OWN, ALERTS];
    expect(state.pluginRoleSubjects()).toEqual(subjects);
    expect(subjects.map(state.isRoleBound)).toEqual([true, false, false]);
    expect([state.releaseNotice(ALERTS), state.releaseNotice(ALERTS)]).toEqual([true, false]);
    expect(subjects.map(state.isRoleBound)).toEqual([true, false, true]);
    state.endUnwantedRole("ses_b", null, ["ses_b"]);
    expect(harness.closedSubjects).toEqual([CONTROLLER_NOTICE, ALERTS]);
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

describe("a claim that the queue gives up at its deadline", () => {
  const givenUpClaim = async () => {
    const harness = createHarness();
    const { state, control } = harness;
    control.open = "ses_a";
    control.deadlineMs = 5_000;
    const events: string[] = [];
    const sent = Promise.withResolvers<AbortSignal | undefined>();
    const end = Promise.withResolvers<void>();
    control.setRole = async ({ signal }) => {
      events.push("sent");
      if (events.length > 1) return grantFor("ses_a");
      sent.resolve(signal);
      await end.promise;
      events.push("ended");
      throw new EnvoyUnansweredError("POST /v1/roles/set was cut off");
    };
    const claim = () =>
      state.roleMoves.run(async (handle) => {
        handle.actFor("ses_a");
        return handle.claimRole("alpha");
      });
    jest.useFakeTimers();
    const abandoned = expectAbandoned(claim());
    const signal = await sent.promise;
    jest.advanceTimersByTime(5_000);
    await abandoned;
    return { harness, claim, end: end.resolve, events, signal };
  };

  test("is cancelled there, and the next claim is sent only once it has ended", async () => {
    const { claim, end, events, signal } = await givenUpClaim();
    expect(signal?.aborted).toBe(true);
    const next = claim();
    await turn();
    expect(events).toEqual(["sent"]);
    end();
    expect(await next).toEqual({ claimed: true, warnings: [] });
    expect(events).toEqual(["sent", "ended", "sent"]);
  });

  test("holds back no other step of the queue", async () => {
    const { harness, end, events } = await givenUpClaim();
    let moved = false;
    const move = harness.state.roleMoves.run(async () => {
      moved = true;
    });
    await turn();
    expect(moved).toBe(true);
    expect(events).toEqual(["sent"]);
    end();
    await move;
  });

  test("may have landed, so a later pass that does not want its role hands it back", async () => {
    const { harness, end } = await givenUpClaim();
    end();
    await turn();
    await harness.state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.settleEndedHolds(undefined);
    });
    expect(harness.handBacks).toEqual([`${ALPHA}@ses_a`]);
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

  test("a claim of the role already held keeps that role's notice subjects", async () => {
    const harness = createHarness();
    const { state, handBacks, closedSubjects } = harness;
    await harness.hold("alpha", "ses_a");
    state.markRoleBoundSubjects([CONTROLLER_NOTICE], "alpha");
    await state.adoptClaimAfterSessionMoved(ALPHA, "ses_b", ALPHA, "ses_a");
    expect(state.holdSessionID()).toBe("ses_b");
    expect(state.roleEndCount()).toBe(0);
    expect(closedSubjects).toEqual([]);
    expect(handBacks).toEqual([]);
  });

  test.each([
    ["adopted under the id the listener names, where the open session continues it", true],
    ["given back, where the open session does not continue it", false],
  ])("a claim that landed after the session moved is %s", async (_what, isContinued) => {
    const { state, control, handBacks } = createHarness();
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
    control.continued = isContinued ? ["ses_a"] : [];
    release.resolve();
    expect(await running).toBeUndefined();
    expect(state.heldRole()).toBe(isContinued ? "alpha" : undefined);
    expect(state.holdSessionID()).toBe(isContinued ? "ses_a" : undefined);
    expect(refusals).toEqual([true]);
    await state.passes.run((handle) => handle.settleEndedHolds(undefined));
    expect(handBacks).toEqual(isContinued ? [] : [`${ALPHA}@ses_a`]);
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
  // If this test fails because it is brittle, delete it.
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

  // If this test fails because it is brittle, delete it.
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

  // If this test fails because it is brittle, delete it.
  test("a refused claim ends the role and records the refusal", async () => {
    const harness = createHarness();
    const { state, control, warnings } = harness;
    await harness.hold("alpha", "ses_a");
    control.setRole = async () => ({ claimed: false, holder: "ses_newer" });
    const claimed = await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.claimRole("alpha", { soft: true });
    });
    expect(claimed).toEqual({ claimed: false, holder: "ses_newer" });
    expect(state.heldRole()).toBeUndefined();
    expect(state.refusalFor("ses_a")).toBe("alpha");
    expect(warnings.at(-1)?.message).toBe(
      "envoy: role held by another live session; not reclaimed"
    );
  });

  test("a refused claim of a second role that keeps the held role leaves that role as it was", async () => {
    const harness = createHarness();
    const { state, control } = harness;
    await harness.hold("alpha", "ses_a");
    control.setRole = async () => ({ claimed: false, holder: "ses_newer" });
    const claimed = await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.claimRole("beta", { soft: true, keepsHeldRole: true });
    });
    expect(claimed).toEqual({ claimed: false, holder: "ses_newer" });
    expect(state.heldRole()).toBe("alpha");
    expect(state.refusalFor("ses_a")).toBeUndefined();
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

  // If this test fails because it is brittle, delete it.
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

  test.each([
    { named: "at the time 0", last_seen: 0, isOurs: true, isWaiting: true },
    { named: "at a later time and without a process", last_seen: 9, isWaiting: true },
    { named: "once given back", last_seen: 5, isOurs: true, isGiven: true, isWaiting: true },
    { named: "in a new process", last_seen: 5, isOurs: false, isWaiting: false },
  ])(
    "a role that a left session still holds after a failed hand-back is claimed again until another process has it: $named",
    async ({ last_seen, isOurs, isGiven, isWaiting }) => {
      const { state, control } = createHarness();
      control.open = "ses_a";
      control.unsubscribe = async () => {
        throw new Error("the listener refused the hand-back");
      };
      state.recordClaimAfterDeadline(ALPHA, "ses_old");
      await state.roleMoves.run(async (handle) => {
        handle.actFor("ses_a");
        return handle.settleEndedHolds(undefined);
      });
      control.setRole = async () => ({ claimed: false, holder: "ses_old" });
      const refusalWhere = async (seen: number, holding: string | undefined, given = false) => {
        control.getRole = async (role) => ({
          role,
          holder: "ses_old",
          last_seen: seen,
          state: "live",
          ...(holding === undefined ? {} : { client_instance_id: holding }),
          ...(given ? { handed_back: true } : {}),
        });
        await state.roleMoves.run(async (handle) => {
          handle.actFor("ses_a");
          return handle.claimRole("alpha", { soft: true });
        });
        return state.refusalFor("ses_a");
      };
      const own = state.clientInstanceID;
      const then = isOurs === undefined ? undefined : isOurs ? own : "another-process";
      expect([await refusalWhere(5, own), await refusalWhere(last_seen, then, isGiven)]).toEqual([
        undefined,
        isWaiting ? undefined : "alpha",
      ]);
    }
  );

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

// If this test fails because it is brittle, delete it.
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

  // If this test fails because it is brittle, delete it.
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

  // If this test fails because it is brittle, delete it.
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
    expect(await reassert(harness, false)).toEqual({ decided: true, lostTo: "ses_newer" });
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
  // If this test fails because it is brittle, delete it.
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

  // If this test fails because it is brittle, delete it.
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

  // If this test fails because it is brittle, delete it.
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

describe("a claim that the listener refuses naming another holder", () => {
  const refusedConnection = (path: string) =>
    new EnvoyUnreachedError(`POST ${path} got no answer: ECONNREFUSED`);

  const leftWithItsRole = async (role = "alpha") => {
    const harness = createHarness();
    const { state, control } = harness;
    const listener: {
      holder:
        | { readonly sessionID: string; readonly clientInstanceID: string | undefined }
        | undefined;
      takesHandBacks: boolean;
      answersClaims: boolean;
    } = { holder: undefined, takesHandBacks: true, answersClaims: true };
    control.setRole = async ({ sessionID, clientInstanceID, retryState }) => {
      const { holder } = listener;
      if (retryState?.conditioned === true && holder && holder.sessionID !== sessionID) {
        return { claimed: false, holder: holder.sessionID, conditioned: true };
      }
      listener.holder = { sessionID, clientInstanceID };
      if (!listener.answersClaims) throw new EnvoyUnansweredError("POST /v1/roles/set timed out");
      return grantFor(sessionID);
    };
    control.unsubscribe = async ({ sessionID, clientInstanceID }) => {
      if (!listener.takesHandBacks) throw refusedConnection("/v1/interests/unsubscribe");
      const { holder } = listener;
      if (holder?.sessionID === sessionID && holder.clientInstanceID === clientInstanceID) {
        listener.holder = undefined;
      }
    };
    await harness.hold(role, "ses_a");
    listener.takesHandBacks = false;
    await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.handBackHeldRole(false);
    });
    listener.takesHandBacks = true;
    harness.handBacks.length = 0;
    harness.claims.length = 0;
    control.open = "ses_b";
    const claimAgain = () =>
      state.roleMoves.run(async (handle) => {
        handle.actFor("ses_b");
        return handle.claimRole("alpha", {
          retryUnansweredConditionally: true,
          retryState: { conditioned: true, legacy: false },
        });
      });
    return { harness, listener, claimAgain };
  };

  const failureOf = (claiming: Promise<unknown>): Promise<unknown> =>
    claiming.then(
      () => undefined,
      (error: unknown) => error
    );

  test("hands the role of an earlier session of this process back again, asks once more and lands", async () => {
    const { harness, listener, claimAgain } = await leftWithItsRole();
    expect(await claimAgain()).toEqual({ claimed: true, warnings: [] });
    expect(listener.holder?.sessionID).toBe("ses_b");
    expect(harness.handBacks).toEqual([`${ALPHA}@ses_a`]);
    expect(harness.claims).toHaveLength(2);
    expect(harness.state.heldRole()).toBe("alpha");
    expect(harness.state.holdSessionID()).toBe("ses_b");
  });

  test("does so for an earlier session whose own claim landed without an answer", async () => {
    const { harness, listener, claimAgain } = await leftWithItsRole("beta");
    listener.answersClaims = false;
    expect(await failureOf(harness.hold("alpha", "ses_a"))).toBeInstanceOf(EnvoyUnansweredError);
    listener.answersClaims = true;
    harness.control.open = "ses_b";
    expect(await claimAgain()).toEqual({ claimed: true, warnings: [] });
    expect(listener.holder?.sessionID).toBe("ses_b");
  });

  test("ends where another process has resumed that earlier session, whose role stays with it", async () => {
    const { harness, listener, claimAgain } = await leftWithItsRole();
    listener.holder = { sessionID: "ses_a", clientInstanceID: "another-process" };
    const refused = await failureOf(claimAgain());
    expect(refused).toBeInstanceOf(Error);
    expect(claimAgainReason(refused)).toBeUndefined();
    expect(listener.holder).toEqual({
      sessionID: "ses_a",
      clientInstanceID: "another-process",
    });
    expect(harness.claims).toHaveLength(2);
  });

  test("ends at once, handing nothing back, where this process never asked for the role as that holder", async () => {
    const { harness, listener, claimAgain } = await leftWithItsRole();
    listener.holder = { sessionID: "ses_other", clientInstanceID: "another-process" };
    const refused = await failureOf(claimAgain());
    expect(refused).toBeInstanceOf(Error);
    expect(claimAgainReason(refused)).toBeUndefined();
    expect(listener.holder.sessionID).toBe("ses_other");
    expect(harness.handBacks).toEqual([]);
    expect(harness.claims).toHaveLength(1);
  });

  test("is one to make again while the role cannot be handed back, says who holds it, and lands once it can", async () => {
    const { harness, listener, claimAgain } = await leftWithItsRole();
    listener.takesHandBacks = false;
    const failed = await failureOf(claimAgain());
    expect(claimAgainReason(failed)).toBeDefined();
    expect(messageFor(failed)).toContain("ses_a");
    expect(messageFor(failed)).toContain("ECONNREFUSED");
    expect(harness.claims).toHaveLength(1);

    listener.takesHandBacks = true;
    expect(await claimAgain()).toEqual({ claimed: true, warnings: [] });
    expect(listener.holder?.sessionID).toBe("ses_b");
  });

  test("changes nothing for a session that is left while its earlier role is handed back", async () => {
    const { harness, listener, claimAgain } = await leftWithItsRole();
    const { control } = harness;
    const release = control.unsubscribe;
    control.unsubscribe = async (input) => {
      await release(input);
      control.open = "ses_c";
    };
    expect(await claimAgain()).toBeUndefined();
    expect(harness.claims).toHaveLength(1);
    expect(listener.holder).toBeUndefined();
    expect(harness.state.heldRole()).toBeUndefined();
  });
});

describe("the claim that a hand-back names", () => {
  const numberedListener = () => {
    const harness = createHarness();
    const { state, control } = harness;
    const granted = new Map<string, { readonly sessionID: string; readonly epoch: number }>();
    const late: (() => void)[] = [];
    const listener = { granted, late, answers: true };
    let grants = 0;
    control.setRole = async ({ role, sessionID }) => {
      const standing = granted.get(role);
      const isStanding = standing?.sessionID === sessionID;
      if (!isStanding) grants += 1;
      const claim = isStanding ? standing : { sessionID, epoch: grants };
      granted.set(role, claim);
      return {
        claimed: true,
        interest: interestFor(sessionID),
        warnings: [],
        holderEpoch: claim.epoch,
      };
    };
    control.getRole = async (role) => {
      const claim = granted.get(role);
      if (claim === undefined) throw apiError(404);
      return { role, holder: claim.sessionID, last_seen: 1, state: "live" };
    };
    control.unsubscribe = async ({ sessionID, topics, holderEpochs }) => {
      const role = topics[0]?.slice(ROLE_TOPIC_PREFIX.length) ?? "";
      const release = (): void => {
        const claim = granted.get(role);
        const stated = holderEpochs?.[role] ?? Number.POSITIVE_INFINITY;
        if (claim?.sessionID === sessionID && stated >= claim.epoch) granted.delete(role);
      };
      if (listener.answers) return release();
      late.push(release);
      throw new EnvoyUnansweredError("POST /v1/interests/unsubscribe timed out");
    };
    const as = <T>(session: string, run: (handle: TaskHandle) => Promise<T>) => {
      control.open = session;
      return state.roleMoves.run(async (handle) => {
        handle.actFor(session);
        return await run(handle);
      });
    };
    const named = () =>
      harness.releases.map(({ sessionID, holderEpochs }) => ({ sessionID, holderEpochs }));
    return { ...harness, listener, as, named };
  };
  type Numbered = ReturnType<typeof numberedListener>;
  const noLog = { warn: () => {} };
  const failureOf = (step: Promise<unknown>): Promise<unknown> =>
    step.then(
      () => undefined,
      (error: unknown) => error
    );
  const NAMED = { sessionID: "ses_a", holderEpochs: { alpha: 1 } };

  const unansweredAlpha = async () => {
    const f = numberedListener();
    await f.as("ses_a", (handle) => handle.claimRole("alpha"));
    f.listener.answers = false;
    await f.as("ses_a", (handle) => handle.handBackHeldRole(false));
    expect(f.named()).toEqual([NAMED]);
    return f;
  };

  const giveUps: readonly (readonly [string, (f: Numbered) => Promise<unknown>])[] = [
    ["at a move to another role", (f) => f.as("ses_a", (handle) => handle.claimRole("beta"))],
    ["at its end", (f) => f.as("ses_a", (handle) => handle.handBackHeldRole(false))],
    [
      "once its session's records do not want it",
      (f) => {
        f.state.endUnwantedRole("ses_a", null, ["ses_a"]);
        return f.as("ses_a", (handle) => handle.settleEndedHolds(undefined));
      },
    ],
    ["at a stop", (f) => f.state.handBackAllHolds(noLog)],
  ];
  test.each(giveUps)("is the last one that the listener granted, %s", async (_, giveUp) => {
    const f = numberedListener();
    await f.as("ses_a", (handle) => handle.claimRole("alpha"));
    f.listener.granted.clear();
    await f.as("ses_a", (handle) => handle.reassertRole("alpha", false));
    await giveUp(f);
    expect(f.named()).toEqual([{ sessionID: "ses_a", holderEpochs: { alpha: 2 } }]);
    expect(f.listener.granted.has("alpha")).toBe(false);
  });

  const landsUnanswered = async (
    f: Numbered,
    claim: (handle: TaskHandle) => Promise<unknown>,
    sessionID = "ses_a"
  ) => {
    const { control } = f;
    const grant = control.setRole;
    f.listener.granted.clear();
    control.setRole = async (input) => {
      await grant(input);
      throw new EnvoyUnansweredError("POST /v1/roles/set timed out");
    };
    expect(await failureOf(f.as(sessionID, claim))).toBeInstanceOf(EnvoyUnansweredError);
    control.setRole = grant;
    expect(f.listener.granted.get("alpha")).toEqual({ sessionID, epoch: 2 });
  };
  const UNNUMBERED = { sessionID: "ses_a", holderEpochs: undefined };

  test.each(giveUps)(
    "is left out where the heartbeat's new claim landed without an answer, %s",
    async (_, giveUp) => {
      const f = numberedListener();
      await f.as("ses_a", (handle) => handle.claimRole("alpha"));
      await landsUnanswered(f, (handle) => handle.reassertRole("alpha", false));
      const next = await f.as("ses_a", (handle) => handle.reassertRole("alpha", false));
      expect(next).toEqual({ decided: true });
      await giveUp(f);
      expect(f.named()).toEqual([UNNUMBERED]);
      expect(f.listener.granted.has("alpha")).toBe(false);
    }
  );

  test("is left out once, where the session moves to another role after a new claim without an answer", async () => {
    const f = numberedListener();
    await f.as("ses_a", (handle) => handle.claimRole("alpha"));
    await landsUnanswered(f, (handle) => handle.reassertRole("alpha", false));
    await f.as("ses_a", (handle) => handle.claimRole("beta"));
    await f.as("ses_a", (handle) => handle.settleEndedHolds("beta"));
    expect(f.named()).toEqual([UNNUMBERED]);
  });

  test("is left out of a hand-back that failed before a new claim landed without an answer", async () => {
    const f = numberedListener();
    const { control } = f;
    await f.as("ses_a", (handle) => handle.claimRole("alpha"));
    const release = control.unsubscribe;
    control.unsubscribe = async () => {
      throw new EnvoyUnreachedError("POST /v1/interests/unsubscribe got no answer: ECONNREFUSED");
    };
    await f.as("ses_a", (handle) => handle.handBackHeldRole(false));
    control.unsubscribe = release;
    await landsUnanswered(f, (handle) => handle.claimRole("alpha"));
    await f.state.refreshRegistration(registrationFor("ses_a"));
    await f.as("ses_a", (handle) => handle.settleEndedHolds(undefined));
    expect(f.named()).toEqual([NAMED, UNNUMBERED]);
    expect(f.listener.granted.has("alpha")).toBe(false);
  });

  test("is left out for an older claim that lands after the role was handed back", async () => {
    const f = numberedListener();
    const { control } = f;
    await f.as("ses_a", (handle) => handle.claimRole("alpha"));
    await f.as("ses_a", (handle) => handle.handBackHeldRole(false));
    f.listener.granted.set("alpha", { sessionID: "ses_a", epoch: 2 });
    const grant = control.setRole;
    control.setRole = async (input) => {
      const holder = f.listener.granted.get(input.role)?.sessionID ?? input.sessionID;
      return holder === input.sessionID ? await grant(input) : { claimed: false, holder };
    };
    const claimed = await f.as("ses_b", (handle) => handle.claimRole("alpha"));
    expect(claimed).toEqual({ claimed: true, warnings: [] });
    expect(f.named()).toEqual([NAMED, UNNUMBERED]);
  });

  test("is the one of the session that the heartbeat claimed the role for, where an earlier session of the lineage held it", async () => {
    const f = numberedListener();
    await f.as("ses_a", (handle) => handle.claimRole("alpha"));
    f.state.endUnwantedRole("ses_b", undefined, ["ses_b", "ses_a"]);
    f.listener.granted.clear();
    await f.as("ses_b", (handle) => handle.reassertRole("alpha", false));
    expect(f.listener.granted.get("alpha")).toEqual({ sessionID: "ses_b", epoch: 2 });
    await f.as("ses_b", (handle) => handle.handBackHeldRole(false));
    expect(f.named()).toEqual([{ sessionID: "ses_b", holderEpochs: { alpha: 2 } }]);
    expect(f.listener.granted.has("alpha")).toBe(false);
  });

  test("is not that of an earlier session of the lineage, where the claim for this one landed without an answer", async () => {
    const f = numberedListener();
    await f.as("ses_a", (handle) => handle.claimRole("alpha"));
    f.state.endUnwantedRole("ses_b", undefined, ["ses_b", "ses_a"]);
    await landsUnanswered(f, (handle) => handle.reassertRole("alpha", false), "ses_b");
    const next = await f.as("ses_b", (handle) => handle.reassertRole("alpha", false));
    expect(next).toEqual({ decided: true });
    await f.as("ses_b", (handle) => handle.handBackHeldRole(false));
    expect(f.named()).toEqual([{ sessionID: "ses_b", holderEpochs: undefined }]);
    expect(f.listener.granted.has("alpha")).toBe(false);
  });

  test("stays the new claim's over a heartbeat that finds the role held", async () => {
    const f = numberedListener();
    await f.as("ses_a", (handle) => handle.claimRole("alpha"));
    f.listener.granted.clear();
    await f.as("ses_a", (handle) => handle.reassertRole("alpha", false));
    await f.as("ses_a", (handle) => handle.reassertRole("alpha", false));
    expect(f.claims).toHaveLength(2);
    await f.as("ses_a", (handle) => handle.handBackHeldRole(false));
    expect(f.named()).toEqual([{ sessionID: "ses_a", holderEpochs: { alpha: 2 } }]);
    expect(f.listener.granted.has("alpha")).toBe(false);
  });

  test("is left out after a claim that got no answer, whose number nobody knows", async () => {
    const f = numberedListener();
    const { control } = f;
    const grant = control.setRole;
    control.deadlineMs = 20;
    control.setRole = async (input) => {
      await grant(input);
      return await new Promise<never>((_, reject) => {
        input.signal?.addEventListener("abort", () => reject(input.signal?.reason));
      });
    };
    const finished = Promise.withResolvers<void>();
    await expectAbandoned(
      f.as("ses_a", (handle) => handle.claimRole("alpha").finally(finished.resolve))
    );
    await finished.promise;
    control.deadlineMs = 60_000;
    await f.as("ses_a", (handle) => handle.settleEndedHolds(undefined));
    expect(f.named()).toEqual([{ sessionID: "ses_a", holderEpochs: undefined }]);
    expect(f.listener.granted.has("alpha")).toBe(false);
  });

  test("is named once more before the role is claimed again, so the late hand-back leaves the new claim", async () => {
    const f = await unansweredAlpha();
    f.listener.answers = true;
    await f.as("ses_a", (handle) => handle.claimRole("alpha"));
    expect(f.named()).toEqual([NAMED, NAMED]);
    for (const arrive of f.listener.late) arrive();
    expect(f.listener.granted.get("alpha")).toEqual({ sessionID: "ses_a", epoch: 2 });
    expect(f.state.heldRole()).toBe("alpha");
  });

  test("keeps the role unasked for while the repeat gets no answer, and the next try begins with the repeat", async () => {
    const f = await unansweredAlpha();
    const claimAgain = () => f.as("ses_a", (handle) => handle.claimRole("alpha"));
    const failed = await failureOf(claimAgain());
    expect(claimAgainReason(failed)).toBe("did not land");
    expect(roleClaimMayLand(failed)).toBe(false);
    expect(f.claims).toHaveLength(1);
    expect(f.state.heldRole()).toBeUndefined();

    f.listener.answers = true;
    await claimAgain();
    expect(f.named()).toEqual([NAMED, NAMED, NAMED]);
    expect(f.claims).toHaveLength(2);
    expect(f.state.heldRole()).toBe("alpha");
  });

  test.each([
    ["was refused", async (): Promise<SetRoleResult> => ({ claimed: false, holder: "ses_z" })],
    [
      "never reached the listener",
      async (): Promise<SetRoleResult> => {
        throw new EnvoyUnreachedError("POST /v1/roles/set got no answer: ECONNREFUSED");
      },
    ],
  ])("is none at a stop after a claim that %s", async (_, answer) => {
    const f = numberedListener();
    f.control.setRole = answer;
    expect(await failureOf(f.as("ses_a", (handle) => handle.claimRole("alpha")))).toBeDefined();
    await f.state.handBackAllHolds(noLog);
    expect(f.named()).toEqual([]);
  });

  test("is the one of the session that holds the role, where the claim of an earlier one got no answer", async () => {
    const f = numberedListener();
    const { control } = f;
    const grant = control.setRole;
    control.setRole = async (input) => {
      await grant(input);
      throw new EnvoyUnansweredError("POST /v1/roles/set timed out");
    };
    expect(await failureOf(f.as("ses_a", (handle) => handle.claimRole("alpha")))).toBeDefined();
    control.setRole = grant;
    await f.as("ses_b", (handle) => handle.claimRole("alpha"));
    await f.state.handBackAllHolds(noLog);
    expect(f.named()).toEqual([{ sessionID: "ses_b", holderEpochs: { alpha: 2 } }]);
  });

  test("is not taken back without a call after its hand-back got no answer", async () => {
    const f = await unansweredAlpha();
    f.listener.answers = true;
    await f.state.refreshRegistration(registrationFor("ses_a"));
    const isBack = await f.as("ses_a", (handle) => handle.settleEndedHolds("alpha"));
    expect(isBack).toBe(false);
    expect(f.state.heldRole()).toBeUndefined();
    expect(f.named()).toEqual([NAMED]);
    await f.as("ses_a", (handle) => handle.claimRole("alpha", { soft: true }));
    for (const arrive of f.listener.late) arrive();
    expect(f.named()).toEqual([NAMED, NAMED]);
    expect(f.listener.granted.get("alpha")).toEqual({ sessionID: "ses_a", epoch: 2 });
    expect(await f.as("ses_a", (handle) => handle.settleEndedHolds(undefined))).toBe(false);
    expect(f.state.heldRole()).toBe("alpha");
    expect(f.named()).toHaveLength(2);
  });

  test("goes with the give-back of a role that a killed process left, and with its repeat, which claims nothing", async () => {
    const f = numberedListener();
    const left = { role: "alpha", sessionID: "ses_a", leftBy: undefined, unanswered: false };
    f.listener.granted.set("alpha", { sessionID: "ses_a", epoch: 1 });
    f.listener.answers = false;
    expect(await f.as("ses_a", (handle) => handle.giveBackLeft(left))).toBe(false);
    expect(f.claims).toHaveLength(1);
    expect(await failureOf(f.as("ses_a", (handle) => handle.claimRole("alpha")))).toBeDefined();
    expect(f.claims).toHaveLength(1);
    expect(await f.as("ses_a", (handle) => handle.giveBackLeft(left))).toBe(false);
    f.listener.answers = true;
    expect(await f.as("ses_a", (handle) => handle.giveBackLeft(left))).toBe(true);
    expect(f.claims).toHaveLength(1);
    expect(new Set(f.named().map(({ holderEpochs }) => holderEpochs?.alpha))).toEqual(new Set([1]));
    expect(f.listener.granted.has("alpha")).toBe(false);
  });

  test("does not hold up a session that never had it", async () => {
    const f = await unansweredAlpha();
    await f.as("ses_b", (handle) => handle.claimRole("alpha"));
    expect(f.named()).toEqual([NAMED]);
    expect(f.state.holdSessionID()).toBe("ses_b");
  });

  test("goes to the session that the role moves to, and the older one owes nothing", async () => {
    const f = numberedListener();
    await f.as("ses_a", (handle) => handle.claimRole("alpha"));
    await f.as("ses_b", (handle) => handle.claimRole("alpha", { previousSessionID: "ses_a" }));
    expect(f.named()).toEqual([]);
    await f.state.handBackAllHolds(noLog);
    expect(f.named()).toEqual([{ sessionID: "ses_b", holderEpochs: { alpha: 2 } }]);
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
