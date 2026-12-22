import { afterEach, describe, expect, jest, test } from "bun:test";
import { BUS_UNANSWERED_PREFIX, ROLE_TOPIC_PREFIX } from "@legion/contracts";
import { messageFor } from "@legion/envoy-client/errors";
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
import { captureEnvironment } from "@legion/test-fixtures/environment";
import {
  createRegistrationState,
  type DialLimit,
  type RegistrationInput,
  type RegistrationState,
  type RoleClaimOutcome,
} from "./registration-state";
import { createRoleTopicFollows, type RoleTopicFollows, readRoleTopics } from "./role-topics";
import type { SessionInbound } from "./session-inbound";
import { taskWasAbandoned } from "./task-queue";

// A row that runs on Bun's fake clock (`jest.useFakeTimers`) gives the real clock back in its own
// `finally`, and this hook gives it back too, so a row aborted at Bun's own timeout cannot leave
// the fake clock on for the next.
afterEach(() => {
  jest.useRealTimers();
});

/** The deadline rejection the queue answers with, which the module names through its predicate:
 *  the error class itself is private to it. */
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

/** The listener's grant of a claim for `sessionID`, with the warnings it answered it with. */
const grantFor = (sessionID: string, warnings: readonly string[] = []): SetRoleResult => ({
  claimed: true,
  interest: interestFor(sessionID),
  warnings,
});

// Every registration a listener accepts answers the session's own consumer: this module carries
// the answer through untouched, and no test here reads it.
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

/** The durable record of a claim the module hands its transcript writer. */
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

/** The listener's bus-outage error, answered with `status`: under 503 it is the answer the
 *  listener gives when its message bus did not answer (here a filter update that met a NATS
 *  reconnect, after the record was written), and under any other status it is not. */
const busOutageAnswer = (status: number): EnvoyApiError =>
  new EnvoyApiError({
    method: "POST",
    url: "/v1/interests/unsubscribe",
    status,
    responseBody: JSON.stringify({
      error: `${BUS_UNANSWERED_PREFIX}: set the filter of ses_a's session consumer: bus: NATS is reconnecting`,
    }),
  });

/** What a test moves while a task is parked: the open session, the deadline, each listener call. */
interface HarnessControl {
  /** The one session open here, which the module's `sessionOpen` answers for. */
  open: string;
  deadlineMs: number;
  subscribe: (input: SubscribeInput) => Promise<SubscribeResult>;
  setRole: (input: SetRoleInput) => Promise<SetRoleResult>;
  getRole: (role: string) => Promise<RoleInfo>;
  getInterest: (sessionID: string) => Promise<Interest>;
  unsubscribe: (input: UnsubscribeInput) => Promise<void>;
  dial: (limit?: DialLimit) => Promise<SessionInbound>;
  /** The session's connection, as the extension's `ensureConnection` answers it: it dials when
   *  the session has none, and can wait again after the dial. */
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
  /** Each claim the module recorded in the transcript, as it handed it to its writer. */
  readonly roleEntries: RoleClaimRecord[];
  readonly subscribedTopics: string[];
  readonly registrations: SubscribeInput[];
  /** Each hand-back asked of the listener, as `<topic>@<the session it was held under>`. */
  readonly handBacks: string[];
  /** Each hand-back's whole request, which names the process asking for it. */
  readonly releases: UnsubscribeInput[];
  readonly deregistrations: {
    readonly sessionID: string;
    readonly clientInstanceID: string | undefined;
    readonly timeoutMs?: number;
  }[];
  readonly claims: SetRoleInput[];
  readonly fakeConnection: (name: string) => SessionInbound;
  /** Claims `role` for `id` through a settled role move, as a healthy pass does. */
  readonly hold: (role: string, id: string) => Promise<RoleClaimOutcome | undefined>;
}

/**
 * The module over stand-ins of its dependencies. `roleTopics` is the deployment's role topics as
 * the module reads them; by default no role has any, and the rows that drive them pass their own.
 */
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

  const control: HarnessControl = {
    open: "",
    deadlineMs: 60_000,
    subscribe: async (input) => subscribeResultFor(input.sessionID),
    setRole: async () => grantFor("ses_a"),
    getRole: async (role) => ({ role, holder: "", last_seen: 1, state: "gone" }),
    getInterest: async (sessionID) => interestFor(sessionID),
    unsubscribe: async () => {},
    dial: async () => fakeConnection("one"),
    // The extension's own `ensureConnection` keeps one connection per session; a test that cares
    // about the wait after the dial replaces this.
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

  const state = createRegistrationState({
    client: () => client,
    sessionOpen: (id) => id === control.open,
    // No row here stops the session: the extension's rows drive a stop
    // (`extensions/stopping-registration.test.ts`).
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
    // No session of this task's own is open: an unbound task is fenced by its deadline alone.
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
    // The role whose closed notices this pass would report, held and then ended.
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
    // On the fake clock from before the run, given back at the row's end: the deadline is read
    // from it as the task is queued, and nothing moves it until the row does, so the deadline is
    // the task's 200 ms from the run's call to the millisecond, however loaded the machine.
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
    // The adapter opens the topic only once it has a connection, as the extension's own
    // `subscribe` does, and it takes that connection through the step the handle hands it.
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

  // The acquisition of the session's connection waits past its own dial: the extension closes a
  // dial another caller's connection beat and answers with that connection instead. A task
  // refused during that wait must act on neither.
  test("a session that moves while the connection is acquired opens no subject", async () => {
    const { state, control, closedConnections } = createHarness();
    control.open = "ses_a";
    const acquiring = Promise.withResolvers<void>();
    const release = Promise.withResolvers<void>();
    const opened: string[] = [];
    control.connect = async (dial) => {
      const dialled = await dial();
      acquiring.resolve();
      // The extension's own wait on the connection another caller won the race with.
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
    // The connection is the session's, not this task's: a refusal leaves it open.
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
        // What the extension does with the connection: replace the agent stream's control
        // subscription. A task the acquisition outran never reaches it.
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
      // The step the move refuses, caught as `settleRole`'s catch-all catches whatever a step
      // threw.
      try {
        handle.markInboundOpen("ses_a");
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
    // The host switches back: the task is still the one the move replaced.
    control.open = "ses_a";
    reopened.resolve();
    expect(await running).toBeUndefined();
    expect(stepped).toBe(false);
    expect(state.inboundOpenSession()).toBe("");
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

  // The listener answers a bus outage after it wrote the record, when only the filter update met
  // a NATS reconnect, so the warning that says the topics stayed registered is for every other
  // failure: another 503, the same words under a 500, and no answer at all.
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
      holder: { known: true, holder: "ses_a" },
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

  // The listener's 404 for a session its registry holds no key for: a session the reap took after
  // its grace, or a fork's parent this process left. That is a known answer, the session having no
  // row, not a read that could not be made: reading it as the latter would leave every pass for
  // that lineage undecided and re-reading it at each heartbeat.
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

  // The listener's 404 for a role no live session holds names a lapsed holder where it knows one
  // (unresponsive, or gone and not reaped). That is a known answer naming that session: it was
  // shown what the stream stored for the role, so a resumed session must not read it again.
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
  test("includes the launch of a Legion-managed process in its registration", async () => {
    const restore = captureEnvironment(["LEGION_GENERATION"]);
    try {
      process.env["LEGION_GENERATION"] = "37";
      const { state, registrations } = createHarness();
      await state.refreshRegistration(registrationFor("ses_a"));
      expect(registrations[0]?.legionLaunch).toBe(37);
    } finally {
      restore();
    }
  });

  test("carries the client instance id, takes this session's abandoned holds back, and times the registration", async () => {
    const harness = createHarness();
    const { state, control, registrations, handBacks } = harness;
    // A hold whose hand-back the listener refused is abandoned under ses_a.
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

    // The abandoned hold is this process's own again, so the next settle hands it back.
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
  test("sends the deregistration carrying the client instance id", async () => {
    const { state, deregistrations } = createHarness();
    await state.deregister("ses_a");
    expect(deregistrations).toEqual([
      { sessionID: "ses_a", clientInstanceID: state.clientInstanceID },
    ]);
  });

  test("a deregistration with a shutdown's remaining time hands that time to the call", async () => {
    // A shutdown has 1 s for its DELETE (`SHUTDOWN_DEADLINE_MS`); the call gets what is left, so
    // its credential waits on that less the request's reserve and the DELETE goes in time.
    const { state, deregistrations } = createHarness();
    await state.deregister("ses_a", 750);
    expect(deregistrations).toEqual([
      { sessionID: "ses_a", clientInstanceID: state.clientInstanceID, timeoutMs: 750 },
    ]);
  });
});

describe("handBackAllHolds", () => {
  // The stop's own lines for a hand-back that failed (`HandBackLedger.handBackAll`).
  const STOP_NOT_HANDED_BACK = "envoy: the stop did not hand back a role this process held";
  const STOP_HAND_BACK_UNANSWERED =
    "envoy: the listener's message bus did not answer the stop's hand-back of a role this process held. The listener may already have freed the claim. The registry may already be without the role's topic.";
  /** The stop's own writer, which the host hands the hand-back: the host's logger, with no
   *  tell gate. */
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
    // A move to beta whose hand-back of alpha the listener refused: alpha under ses_a is
    // abandoned.
    control.unsubscribe = async () => {
      throw new Error("listener failed");
    };
    await state.adoptClaimAfterSessionMoved(BETA, "ses_b", ALPHA, "ses_a");
    // A claim the listener granted after its task's deadline: gamma under ses_c is pending.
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
    // Nothing runs after a stop, so nothing is recorded either.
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
    // Both are on the wire while the second is still unanswered.
    await Promise.resolve();
    expect(releases.map((release) => release.sessionID).sort()).toEqual(["ses_a", "ses_b"]);
    held.resolve();
    await handingBack;

    // The stop's own words, on the stop's own writer: none goes to the module's log, which the
    // host's tell gate drops once the stop has begun.
    expect(stop.lines).toEqual([
      {
        message: STOP_NOT_HANDED_BACK,
        context: { topic: ALPHA, sessionID: "ses_a", error: "listener failed" },
      },
    ]);
    expect(warnings).toEqual([]);
  });

  // Before it answers, the listener frees the claim and takes the role's topic out of the
  // registry, and its bus can fail to answer after either, so that outage is not warned as a
  // role not handed back. Every other failure is: another 503, the same words under a 500, and
  // no answer at all.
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

    // The hand-backs go side by side, so the warnings come in no set order.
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

    // A `/new`: the host is on ses_b, whose records name no role and which continues nothing.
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
    // A fork: ses_b continues ses_a, whose hold the fork carries.
    state.endUnwantedRole("ses_b", undefined, ["ses_b", "ses_a"]);
    expect(state.heldRole()).toBe("alpha");
    // Records that name the same role keep it.
    state.endUnwantedRole("ses_b", "alpha", ["ses_b"]);
    expect(state.heldRole()).toBe("alpha");
    // A hold under the host session itself is carried.
    state.endUnwantedRole("ses_a", undefined, ["ses_a"]);
    expect(state.heldRole()).toBe("alpha");
    // A recorded release ends it.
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

// The deployment's role topics (`ENVOY_ROLE_TOPICS`), driven through each hook of the module: a
// claim and a restored hold open them, a registration that carries them clears what is owed,
// `isRoleBound` holds only what the role alone wants, and the role's end closes those.
describe("the deployment's role topics", () => {
  const ALERTS = "notifications.slack.*.C0ALERTS.message";
  const OWN = "notifications.slack.*.C0OWN.message";

  /** A harness whose `alpha` role names ALERTS and OWN, over a session that already follows
   *  `already` itself. */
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
    // The session followed OWN itself before the claim, so the ledger keeps recording it.
    expect(harness.state.isRoleBound(OWN)).toBe(false);
    // No plugin owns them, so `envoy_role_set` may still move the role.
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
    // A resumed session opened alpha's topics before a claim that decided nothing.
    topics.open("alpha", "ses_a");
    await harness.hold("beta", "ses_a");
    expect(harness.closedSubjects).toEqual([ALERTS]);
    expect(topics.role()).toEqual({ role: "beta", sessionID: "ses_a" });
    expect(topics.subjects()).toEqual([BUILDS]);
  });

  test("a refusal naming this session's own id latches none, and one naming another holder latches it", async () => {
    const { harness, topics } = harnessWith();
    harness.control.open = "ses_a";
    // Opened before the claim, as a resumed session's are.
    topics.open("alpha", "ses_a");

    // The standing claim of another process under this same id: nothing ends, nothing closes.
    harness.control.setRole = async () => ({ claimed: false, holder: "ses_a" });
    await harness.state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.claimRole("alpha", { soft: true });
    });
    // Nothing ended and no refusal was latched, so the topics the resume opened stay open for
    // the next pass's claim. The pass closes them by the role it decided, which `settleRole`
    // hands back; an own-id refusal leaves that role unsettled, so the next pass claims again.
    expect(harness.closedSubjects).toEqual([]);
    expect(topics.subjects()).toEqual([ALERTS, OWN]);
    expect(harness.state.refusalFor("ses_a")).toBeUndefined();

    // Another session holds it: the refusal is latched and the role's end closes them here, so
    // the pass's own rule has nothing left to close for this host.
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
    // One already marked is not marked twice, so a later failure unmarks nothing it did not add.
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
      // Said once per role the plugin opened notices for: the second call finds it reported.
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
  test("leaves the hold the listener granted for the next pass to hand back", async () => {
    const { state, control, handBacks } = createHarness();
    control.open = "ses_a";
    state.recordClaimAfterDeadline(ALPHA, "ses_a");
    expect(state.heldRole()).toBeUndefined();
    await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.settleEndedHolds(undefined);
    });
    expect(handBacks).toEqual([`${ALPHA}@ses_a`]);
  });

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
    // What the caller tells the model: the claim landed, and the next pass carries it or hands
    // it back.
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
    // Nothing was claimed, so that is what the caller says.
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

  test("establishedFor, inboundOpenSession and roleSettledSession follow what a pass recorded", async () => {
    const { state, control } = createHarness();
    control.open = "ses_a";
    expect(state.establishedFor()).toBe("");
    expect(state.inboundOpenSession()).toBe("");
    expect(state.roleSettledSession()).toBe("");
    await state.passes.run(async (handle) => {
      handle.actFor("ses_a");
      handle.markAgentSessionOpen("ses_a");
      handle.markInboundOpen("ses_a");
      handle.markEstablished("ses_a");
      handle.markRoleSettled("ses_a");
      return true;
    });
    expect(state.establishedFor()).toBe("ses_a");
    expect(state.inboundOpenSession()).toBe("ses_a");
    expect(state.roleSettledSession()).toBe("ses_a");
  });

  test("forgetOtherAgentSessions answers the sessions whose agent subject the pass must close", async () => {
    const { state, control } = createHarness();
    control.open = "ses_a";
    await state.passes.run(async (handle) => {
      handle.actFor("ses_a");
      handle.markAgentSessionOpen("ses_a");
      handle.markAgentSessionOpen("ses_old");
      handle.markInboundOpen("ses_old");
      expect(handle.forgetOtherAgentSessions("ses_a")).toEqual(["ses_old"]);
      // The inbound record followed the session it was opened for.
      expect(state.inboundOpenSession()).toBe("");
      // Nothing is left to forget on a second pass.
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
    // The release of alpha was beaten by this very holder's renewal under each of the conditional
    // deletes it sends, so the route failed rather than reporting a release it did not make.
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
    // The claim of beta landed, so it supersedes the hold of alpha: the claim stands whatever
    // became of that hold's release, and the hold it left behind is abandoned, not forgotten.
    expect(await harness.hold("beta", "ses_a")).toEqual({ claimed: true, warnings: [] });
    expect(state.heldRole()).toBe("beta");
    expect(handBacks).toEqual([`${ALPHA}@ses_a`]);
    expect(warnings).toEqual([
      {
        message: "envoy: a role this process gave up was not handed back",
        context: { topic: ALPHA, sessionID: "ses_a", error: messageFor(beaten) },
      },
    ]);

    // The next heartbeat registers this very session — the registration that would otherwise go
    // on renewing the claim of alpha the refused release left standing — so the hold is this
    // process's own again and the pass behind it sends the release, which names this process.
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

    // The role this session holds is untouched, and nothing is left pending or abandoned, so no
    // later pass asks again.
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
    // A hold of alpha under ses_old that the listener refused to take back.
    control.unsubscribe = async () => {
      throw new Error("the listener refused the hand-back");
    };
    state.recordClaimAfterDeadline(ALPHA, "ses_old");
    await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.settleEndedHolds(undefined);
    });
    warnings.length = 0;

    // ses_old is still the holder the listener names, so the refused claim reads its `last_seen`;
    // the move is abandoned at its deadline with that read in flight.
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
    // A hold of the same role this process gave up earlier.
    state.recordClaimAfterDeadline(ALPHA, "ses_a");
    control.setRole = async () => grantFor("ses_a");
    await state.roleMoves.run(async (handle) => {
      handle.actFor("ses_a");
      return handle.claimRole("alpha", { soft: true });
    });
    expect(state.refusalFor("ses_a")).toBeUndefined();
    expect(state.holdIsUnconfirmed()).toBe(false);
    // The listener names this session for the role now, so the pending hold is gone rather than
    // handed back: handing it back would end the new hold.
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

  // A claim that names the session it replaces can land and still hand over none of that
  // session's messages; the listener says so in a warning. Every caller of `claimRole` (a pass, the
  // Legion plugin's claim, `envoy_role_set`) gets it logged here, and the tool repeats what this
  // answers to the agent.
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

  // dispatch://INFRA-783: a second process that resumed this session's id can hold the role
  // under this very session id, and the lookup says so by naming another client instance. The
  // Claude Code channel server weighs both (`reassertRole` in envoy-channel-server.ts, which
  // confirms the role only when the holder is this session AND this process); this side must
  // too, or a lane whose role a continuation took reads "holder is me" for ever, never claims
  // again and never renews the claim, which is the state the incident left behind.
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

  // The other half of the same rule: the listener refuses that claim while the other process
  // still renews it, and the refusal names this session's own id. That says nothing about
  // another session taking the role, so the role stays here and the next heartbeat asks again.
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

  // dispatch://INFRA-783: a client built before a release named its process hands a role back
  // without naming one, so the listener cannot free the live holder's claim and marks it
  // instead. Nothing renews a marked claim, so the holder would lose the role one live window
  // later while believing it held it. Reading the mark is what keeps that bounded: the very
  // next heartbeat sees no hold, claims again, and the listener grants a claim from the process
  // its claim names, which clears the mark.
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

  // The refusal this session's own id carries latches nothing: a latched refusal makes the next
  // pass want no role and hand this one back, which is the opposite of keeping it.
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
    // 404 is the listener's answer for "no live holder", not a failure.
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
    // A session event ends the role while the read is in flight.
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
    // The listener names no live holder of the role this process holds, so the heartbeat's
    // re-assertion claims it again.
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
    // The release names this process too, so the listener frees this process's claim alone.
    expect(releases).toEqual([
      { sessionID: "ses_a", topics: [ALPHA], clientInstanceID: state.clientInstanceID },
    ]);
  });
});

describe("a claim the listener refuses", () => {
  /** Has the listener refuse this session's soft claim of alpha, naming `holder`. */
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
    // The standing claim of another process under this session's id, which the listener grants
    // the moment that process stops renewing it: the rule `reassertRole` keeps for the same
    // state, so nothing is recorded and the pane and the log hear nothing.
    await refuseClaim(harness, "ses_a");
    expect(harness.state.refusalFor("ses_a")).toBeUndefined();
    expect(harness.warnings).toEqual([]);
    expect(harness.notices).toEqual([]);
    // That process stops renewing, and the very next claim is granted without a session event.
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
    // Unconfirmed: nothing has checked it at the listener since.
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
    // Abandoned, so the next settle finds nothing: only a registration takes it back.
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

    // The hold the loop stopped before is still pending for the move that replaces this one.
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

  test("a hand-back the listener's release could not make is abandoned, and the next registration's pass sends it again", async () => {
    const harness = createHarness();
    const { state, control, handBacks, releases, warnings } = harness;
    await harness.hold("alpha", "ses_a");
    // The release's conditional delete was beaten by this very holder's renewal under each of
    // the three deletes it sends, so the route failed rather than reporting a release it did
    // not make.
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

    // The next heartbeat registers this very session — the registration that would otherwise go
    // on renewing the claim this release left standing — so the hold is this process's own
    // again and the pass behind it sends the release, which names this process.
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

    // Nothing is left pending or abandoned, so no later pass asks again.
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
