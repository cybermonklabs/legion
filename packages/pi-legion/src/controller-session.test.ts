import { afterEach, expect, jest, mock, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { slackMentionTopic } from "@legion/contracts";
import { createLegionDaemonClient, type DaemonRestartRetry } from "@legion/pi-shared/daemon-client";
import { resetEnvoyPluginInterfaceForTests } from "@legion/pi-shared/interface";
import type { CommandContext, PiApi, SessionContext } from "@legion/pi-shared/pi-types";
import { legionRoleClaimBridge } from "@legion/pi-shared/role-claim-bridge";
import { RoleClaimStoppingError } from "@legion/pi-shared/role-claim-stopping";
import { hostAgentRegistryMock } from "@legion/pi-shared/test/host-registry";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { restoreEnvironment } from "@legion/test-fixtures/environment";
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { logger } from "@oh-my-pi/pi-utils";
import type { ControllerSession } from "./controller-session";
import { HOST_STOP_GRACE_MS } from "./host-stop";

// The module reaches the Oh My Pi host through `@legion/pi-shared/subagent-session`, which only
// the binary resolves; the import below must come after the mock.
mock.module("@oh-my-pi/pi-coding-agent", () => ({
  copyToClipboard: async () => undefined,
  ...hostAgentRegistryMock,
}));

const { createControllerSession } = await import("./controller-session");

restoreEnvironment([
  "LEGION_CONTROLLER",
  "LEGION_TREE",
  "LEGION_BOOT_TOKEN",
  "LEGION_BOOT_TOKEN_FILE",
  "LEGION_PROJECT",
  "LEGION_SLACK_CHANNELS",
  "LEGION_DAEMON_URL",
  "LEGION_CONTROLLER_START_MESSAGE",
  "LEGION_CONTROLLER_SECRET",
  "LEGION_CONTROLLER_SECRET_FILE",
  "LEGION_ROLE_CLAIM_RETRY_FIRST_DELAY_MS",
]);
afterEach(() => {
  // A fake-clock row that its guard ended leaves no fake clock to the rows after it.
  jest.useRealTimers();
  resetEnvoyPluginInterfaceForTests();
});

const CONTROLLER_SESSION = "ses_controller_stopping";
const TRANSCRIPT = "/sessions/-legion-default/2026-08-30T03-47-40-329Z_controller.jsonl";

/** The daemon's own answers (`packages/daemon/internal/api`'s golden test): its project is
 * `legion`, and it registers this controller as `legion-legion-controller`. */
function daemonFixture(name: string): string {
  return readFileSync(
    path.resolve(import.meta.dir, "../../contracts/fixtures/daemon-api", name),
    "utf8"
  );
}

/** The listener's 503 to a role claim, read by name and status (`listenerAskedToClaimAgain`), as
 * pi-envoy's own copy of envoy-client throws it behind the bridge. */
class ListenerAskedToClaimAgain extends Error {
  override readonly name = "EnvoyApiError";
  readonly details = { status: 503 };
}

/** What Envoy's one bound instance does with each role claim the controller asks for, in order. */
type EnvoyStep = () => Promise<void>;

/** One message the controller's process handed its session (`pi.sendMessage`), with its options. */
interface Told {
  readonly message: { readonly customType?: string; readonly content?: unknown };
  readonly options: unknown;
}

/** What `daemonLaunchedController`'s daemon and Envoy answer, each optional. */
interface DaemonAnswers {
  readonly claims?: readonly EnvoyStep[];
  readonly subscribe?: (topic: string, sessionID: string) => Promise<void>;
  readonly slackChannels?: string;
  readonly ready?: () => Response;
  readonly register?: () => Response | Promise<Response>;
  readonly health?: () => Response | Promise<Response>;
  readonly restart?: DaemonRestartRetry;
  readonly onHostStop?: (stop: () => void) => () => void;
  readonly hostStop?: () => Promise<void> | undefined;
  readonly steps?: string[];
  readonly request?: (path: string, init?: RequestInit) => void;
  /** The session's LEGION_ROLE_CLAIM_RETRY_FIRST_DELAY_MS, the first wait after a 503 to its
   *  role claim; unset by default, so the claim waits the 1 s every deployment runs on. */
  readonly firstDelayMs?: number;
}

/**
 * The controller the daemon launched (`LEGION_CONTROLLER=1` and a boot token, and
 * `answers.slackChannels` as its LEGION_SLACK_CHANNELS, none by default), against a daemon that
 * answers its health, its registration and its ready, the last with `answers.ready` (a 204 by
 * default). Envoy's one bound instance answers each role claim with the next of `claims` and each
 * subscription with `subscribe` of its topic and the session it names (both default to landing),
 * recording each. The host's stop is `answers.hostStop`; by default none has begun. Every exit is
 * recorded, in `exits` and as `exit <code>` on `answers.steps`, and `exited` settles at the first.
 * `answers.firstDelayMs` is the session's first wait after a 503 (unset by default).
 * The session takes each message the process hands it. Every line the Oh My Pi log takes, every
 * message the session took (`told`), every daemon route (`posted`), role claim and subscription is
 * recorded too.
 */
function daemonLaunchedController(answers: DaemonAnswers) {
  process.env.LEGION_CONTROLLER = "1";
  delete process.env.LEGION_TREE;
  delete process.env.LEGION_BOOT_TOKEN_FILE;
  delete process.env.LEGION_CONTROLLER_START_MESSAGE;
  process.env.LEGION_BOOT_TOKEN = fixtureSecret("boot");
  process.env.LEGION_PROJECT = "legion";
  process.env.LEGION_SLACK_CHANNELS = answers.slackChannels ?? "";
  process.env.LEGION_DAEMON_URL = "http://daemon.test";
  if (answers.firstDelayMs === undefined) delete process.env.LEGION_ROLE_CLAIM_RETRY_FIRST_DELAY_MS;
  else process.env.LEGION_ROLE_CLAIM_RETRY_FIRST_DELAY_MS = String(answers.firstDelayMs);
  const posted: string[] = [];
  const daemon = createLegionDaemonClient("http://daemon.test", {
    pluginContract: 60,
    fetch: (async (input, init) => {
      const route = new URL(input.toString()).pathname;
      posted.push(route);
      answers.request?.(route, init);
      if (route === "/healthz") {
        if (answers.health !== undefined) return answers.health();
        return new Response(daemonFixture("health.json"), {
          headers: { "content-type": "application/json" },
        });
      }
      if (route === "/legion/v1/claims/register") {
        if (answers.register !== undefined) return answers.register();
        return new Response(daemonFixture("register-controller.json"), {
          headers: { "content-type": "application/json" },
        });
      }
      if (route === "/legion/v1/claims/ready" && answers.ready !== undefined)
        return answers.ready();
      return new Response(null, { status: 204 });
    }) as typeof fetch,
  });
  const claims: string[] = [];
  const subscriptions: string[] = [];
  legionRoleClaimBridge().instances.push({
    claim: async (_sessionID, role) => {
      claims.push(role);
      await (answers.claims?.[claims.length - 1] ?? (async () => undefined))();
    },
    subscribe: async (sessionID, topic) => {
      subscriptions.push(topic);
      await answers.subscribe?.(topic, sessionID);
    },
    sessionID: () => CONTROLLER_SESSION,
  });
  const exits: number[] = [];
  const exited = Promise.withResolvers<void>();
  const told: Told[] = [];
  const controller = createControllerSession({
    daemon: () => daemon,
    persistedTranscript: async () => ({ sessionFile: TRANSCRIPT, agentId: CONTROLLER_SESSION }),
    pi: {
      sendMessage: (message: Told["message"], options: unknown) => {
        told.push({ message, options });
      },
    } as unknown as PiApi,
    exitProcess: (code) => {
      exits.push(code);
      answers.steps?.push(`exit ${code}`);
      exited.resolve();
      return undefined as never;
    },
    hostStop: answers.hostStop ?? (() => undefined),
    restart: answers.restart,
    onHostStop: answers.onHostStop,
  });
  const context = {
    sessionManager: { getSessionId: () => CONTROLLER_SESSION },
    ui: { notify: () => undefined, setWidget: () => undefined },
  } as unknown as SessionContext;
  const lines: { readonly level: string; readonly message: string }[] = [];
  const stopSink = logger.registerLogSink((entry) => {
    lines.push({ level: entry.level, message: entry.message });
  });
  return {
    controller,
    context,
    claims,
    subscriptions,
    exits,
    exited: exited.promise,
    lines,
    posted,
    told,
    stopSink,
  };
}

/** Lets every callback already queued run. */
function settled(): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  setImmediate(resolve);
  return promise;
}

const answered503: EnvoyStep = async () => {
  throw new ListenerAskedToClaimAgain("envoy: the role's claim met a conflict at every try");
};
const refusedForStop: EnvoyStep = async () => {
  throw new RoleClaimStoppingError("legion-legion-controller");
};

// What the stop rows below hold the controller to: any other refusal of its claim still exits Oh
// My Pi, so the daemon launches it again, and says why in the log.
test("a daemon-launched controller whose role claim Envoy refuses for another reason exits, saying why", async () => {
  const run = daemonLaunchedController({
    claims: [
      async () => {
        throw new Error("Envoy role legion-legion-controller is held by live session ses_other");
      },
    ],
  });
  try {
    await run.controller.handleSessionStart(run.context);

    expect(run.exits).toEqual([1]);
    expect(run.lines.filter(({ level }) => level === "error")).toHaveLength(1);
  } finally {
    run.stopSink();
  }
});

// The daemon-launched controller runs in RPC mode, where a SIGTERM stops Envoy's session with no
// `session_shutdown` (R24 of dispatch://INFRA-3589). Its role claim is answered 503, and the stop
// begins while it waits to claim again: the next claim is refused naming the stop
// (`RoleClaimStoppingError`). The controller exits nothing and writes no line from then on, so the
// stop's role release and DELETE run to their end. The session sets its first wait to 10 ms
// (LEGION_ROLE_CLAIM_RETRY_FIRST_DELAY_MS), and the wait's line names it, so a claim that ignored
// the setting, and waited the deployment's 1 s, fails here.
test("a daemon-launched controller whose claim, answered 503, is refused naming the stop exits nothing and writes no line", async () => {
  const run = daemonLaunchedController({ claims: [answered503, refusedForStop], firstDelayMs: 10 });
  try {
    await run.controller.handleSessionStart(run.context);
    await settled();

    expect(run.claims).toEqual(["legion-legion-controller", "legion-legion-controller"]);
    expect(run.exits).toEqual([]);
    // The one line is the wait after the 503, written before the stop began.
    expect(run.lines.map(({ message }) => message)).toEqual([
      expect.stringContaining("was answered 503 at attempt 1; claiming it again in 10 ms"),
    ]);
    // The row "… ready the daemon refuses with no stop begun exits at once" shows it posted.
    expect(run.posted).not.toContain("/legion/v1/claims/ready");
  } finally {
    run.stopSink();
  }
});

// The same wait, and the session's `session_shutdown` stops the controller session
// (`ControllerSession.stop`): the wait ends at once, no claim is made after it, and nothing exits
// or is written.
test("a daemon-launched controller whose session stops while its claim waits after a 503 claims no more, exits nothing and writes no line", async () => {
  const run = daemonLaunchedController({ claims: [answered503] });
  try {
    const claiming = run.controller.handleSessionStart(run.context);
    while (run.lines.length === 0) await settled();
    run.controller.stop();
    await claiming;
    await settled();

    expect(run.claims).toEqual(["legion-legion-controller"]);
    expect(run.exits).toEqual([]);
    expect(run.lines.map(({ message }) => message)).toEqual([
      expect.stringContaining("was answered 503 at attempt 1"),
    ]);
  } finally {
    run.stopSink();
  }
});

// The role claim landed, and the stop begins before the controller topic's subscription: Envoy
// refuses that subscription naming the stop. The controller exits nothing, writes no line, and
// reports no ready.
test("a daemon-launched controller whose controller-topic subscription is refused naming the stop exits nothing, writes no line and reports no ready", async () => {
  const run = daemonLaunchedController({
    subscribe: (topic) =>
      topic === "notifications.legion.legion.controller" ? refusedForStop() : Promise.resolve(),
  });
  try {
    await run.controller.handleSessionStart(run.context);
    await settled();

    expect(run.claims).toEqual(["legion-legion-controller"]);
    expect(run.subscriptions).toEqual(["notifications.legion.legion.controller"]);
    expect(run.exits).toEqual([]);
    expect(run.lines).toEqual([]);
    // The row "… ready the daemon refuses with no stop begun exits at once" shows it posted.
    expect(run.posted).not.toContain("/legion/v1/claims/ready");
  } finally {
    run.stopSink();
  }
});

// The tester's red test (R24 of dispatch://INFRA-3589, round 11): the session's stop begins while
// the controller's `claims/register` is on the wire, and the daemon then refuses the registration.
// A claim the stop overtook says nothing and exits nothing (`extensions/legion.ts`'s
// `session_shutdown`), so the refusal writes no line either. The control row below is the same
// refusal with no stop begun: it is logged and exits, so this row's absence can fail.
const registerRefused = (): Response =>
  Response.json({ error: "this boot token names no controller" }, { status: 409 });

test("a daemon-launched controller whose session stops while claims/register is on the wire, and whose registration the daemon then refuses, exits nothing and writes no line", async () => {
  const asked = Promise.withResolvers<void>();
  const held = Promise.withResolvers<Response>();
  const run = daemonLaunchedController({
    register: () => {
      asked.resolve();
      return held.promise;
    },
  });
  try {
    const claiming = run.controller.handleSessionStart(run.context);
    await asked.promise;
    run.controller.stop();
    held.resolve(registerRefused());
    await claiming;
    await settled();

    expect(run.exits).toEqual([]);
    expect(run.lines).toEqual([]);
  } finally {
    run.stopSink();
  }
});

test("a daemon-launched controller whose registration the daemon refuses with no stop begun logs it and exits", async () => {
  const run = daemonLaunchedController({ register: registerRefused });
  try {
    await run.controller.handleSessionStart(run.context);
    await settled();

    expect(run.exits).toEqual([1]);
    expect(run.lines.map(({ message }) => message)).toContainEqual(
      expect.stringContaining("claims/register for the controller failed (409)")
    );
  } finally {
    run.stopSink();
  }
});

/** The daemon refuses the controller's ready: its registration deadline retired the controller's
 * process and stopped it (`registrationDeadline`, `packages/daemon/internal/supervise/table.go`).
 * A 4xx is a refusal that no retry changes. */
const readyRefused = (): Response =>
  Response.json({ error: "this claim's process was retired" }, { status: 409 });

/** The host's stop, begun before the daemon's refusal comes: pi-envoy's role release, and then,
 * when the row calls `end`, its DELETE, which ends the stop. Each step is recorded on `steps`.
 * `asked` settles when the controller's exit asks for the stop, which is when its wait begins. */
function hostStopRunning(steps: string[]) {
  steps.push("release");
  const ended = Promise.withResolvers<void>();
  const asked = Promise.withResolvers<void>();
  return {
    hostStop: () => {
      asked.resolve();
      return ended.promise;
    },
    asked: asked.promise,
    end: () => {
      steps.push("delete");
      ended.resolve();
    },
  };
}

// R16 of dispatch://INFRA-3589: the daemon's registration deadline retired the daemon-launched
// controller and stopped its process. In RPC mode the SIGTERM runs pi-envoy's stop (its role
// release, then its DELETE) and emits no `session_shutdown`, so the controller has not heard of the
// stop when the daemon refuses its `claims/ready`. The exit that the refusal makes waits for the
// host's stop to end, at most its bound, and keeps its status. With no stop begun, it exits at
// once.
test("a daemon-launched controller whose ready the daemon refuses while the host's stop runs exits only after the stop's DELETE, with status 1", async () => {
  const steps: string[] = [];
  const stop = hostStopRunning(steps);
  const run = daemonLaunchedController({ ready: readyRefused, hostStop: stop.hostStop, steps });
  try {
    const claiming = run.controller.handleSessionStart(run.context);
    await Promise.race([stop.asked, run.exited]);
    stop.end();
    await claiming;
    await run.exited;

    expect(steps).toEqual(["release", "delete", "exit 1"]);
    expect(run.lines.filter(({ level }) => level === "error")).toHaveLength(1);
  } finally {
    run.stopSink();
  }
});

// The control of the `claims/ready` absence in the stop rows above: a controller whose claim and
// subscription land, with no stop begun, posts its ready.
test("a daemon-launched controller whose ready the daemon refuses with no stop begun exits at once", async () => {
  const steps: string[] = [];
  const run = daemonLaunchedController({ ready: readyRefused, steps });
  try {
    await run.controller.handleSessionStart(run.context);

    expect(run.posted).toContain("/legion/v1/claims/ready");
    expect(steps).toEqual(["exit 1"]);
    expect(run.lines.filter(({ level }) => level === "error")).toHaveLength(1);
  } finally {
    run.stopSink();
  }
});

test("a daemon-launched controller whose ready the daemon refuses while the host's stop runs exits at the bound where the stop does not end", async () => {
  const steps: string[] = [];
  const stop = hostStopRunning(steps);
  const run = daemonLaunchedController({ ready: readyRefused, hostStop: stop.hostStop, steps });
  jest.useFakeTimers();
  try {
    const claiming = run.controller.handleSessionStart(run.context);
    await Promise.race([stop.asked, run.exited]);
    jest.advanceTimersByTime(HOST_STOP_GRACE_MS - 1);
    await Promise.resolve();
    expect(steps).toEqual(["release"]);
    jest.advanceTimersByTime(1);
    await claiming;

    expect(steps).toEqual(["release", "exit 1"]);
  } finally {
    jest.useRealTimers();
    run.stopSink();
  }
});

test.each([false, true])(
  "a controller follows no watched workflow, including an older registration: %s",
  async (older) => {
    const registration = JSON.parse(daemonFixture("register-controller.json")) as Record<
      string,
      unknown
    >;
    registration.watchedWorkflows = older
      ? [
          {
            owner: "acme",
            repo: "widgets",
            workflow: "nightly.yaml",
            events: ["schedule", "workflow_dispatch"],
          },
        ]
      : [];
    const channel = "C00000000";
    const run = daemonLaunchedController({
      slackChannels: channel,
      register: () => Response.json(registration),
    });
    try {
      await run.controller.handleSessionStart(run.context);
      await settled();
      expect(run.subscriptions).toEqual([
        "notifications.legion.legion.controller",
        slackMentionTopic(channel),
      ]);
      expect(run.posted).toContain("/legion/v1/claims/ready");
      expect(run.told).toEqual([]);
      expect(run.exits).toEqual([]);
    } finally {
      run.stopSink();
    }
  }
);

/**
 * The controller `legion controller start` launched for the operator (`LEGION_CONTROLLER=1` and a
 * controller capability, no boot token), against a daemon that answers its health and answers its
 * registration with `answers.register`. Every notice, every widget line and every line the Oh My
 * Pi log takes is recorded. Its process exit is a stand-in that does nothing: a claim of this
 * controller never exits the process, whatever refuses it (`claimOnce`).
 */
function operatorLaunchedController(answers: {
  readonly register: () => Response | Promise<Response>;
}) {
  process.env.LEGION_CONTROLLER = "1";
  delete process.env.LEGION_TREE;
  delete process.env.LEGION_BOOT_TOKEN;
  delete process.env.LEGION_BOOT_TOKEN_FILE;
  delete process.env.LEGION_CONTROLLER_SECRET_FILE;
  process.env.LEGION_CONTROLLER_SECRET = fixtureSecret("ctl");
  process.env.LEGION_CONTROLLER_START_MESSAGE = "Run the controller's start procedure.";
  process.env.LEGION_PROJECT = "legion";
  process.env.LEGION_DAEMON_URL = "http://daemon.test";
  const posted: string[] = [];
  const sent: string[] = [];
  const daemon = createLegionDaemonClient("http://daemon.test", {
    pluginContract: 60,
    fetch: (async (input) => {
      const route = new URL(input.toString()).pathname;
      posted.push(route);
      if (route === "/healthz") {
        return new Response(daemonFixture("health.json"), {
          headers: { "content-type": "application/json" },
        });
      }
      if (route === "/legion/v1/claims/register") return answers.register();
      return new Response(null, { status: 204 });
    }) as typeof fetch,
  });
  const controller = createControllerSession({
    daemon: () => daemon,
    persistedTranscript: async () => ({ sessionFile: TRANSCRIPT, agentId: CONTROLLER_SESSION }),
    pi: {
      sendUserMessage: (text: string) => {
        sent.push(text);
      },
    } as unknown as PiApi,
    exitProcess: () => undefined as never,
    hostStop: () => undefined,
  });
  const shown: string[] = [];
  const context = {
    sessionManager: {
      getSessionId: () => CONTROLLER_SESSION,
      getSessionFile: () => TRANSCRIPT,
    },
    ui: {
      notify: (message: string) => shown.push(message),
      setWidget: (_key: string, lines: readonly string[] | undefined) => {
        if (lines !== undefined) shown.push(...lines);
      },
    },
  } as unknown as SessionContext & CommandContext;
  const lines: string[] = [];
  const stopSink = logger.registerLogSink((entry) => {
    lines.push(entry.message);
  });
  return { controller, context, shown, lines, posted, sent, stopSink };
}

// The operator-launched controller claims from its start command (`/legion-controller-start`) and
// from a session change's re-claim, and each shows its failure to the operator. A claim the
// session's stop overtook says nothing there either (R24 of dispatch://INFRA-3589): the stop
// begins while `claims/register` is on the wire, and the daemon then refuses the registration. The
// control rows are the same refusals with no stop begun, which the operator is shown.
for (const { name, run, failed } of [
  {
    name: "start command",
    run: (controller: ControllerSession, context: SessionContext & CommandContext) =>
      controller.startCommand(context),
    failed: "legion: the controller claim failed: ",
  },
  {
    name: "re-claim after a session change",
    run: (controller: ControllerSession, context: SessionContext & CommandContext) =>
      controller.reclaimAfterSessionChange(context),
    failed: "legion: re-claiming the controller for this session failed (",
  },
] as const) {
  test(`an operator-launched controller's ${name} whose session stops while claims/register is on the wire, and whose registration the daemon then refuses, logs and shows nothing`, async () => {
    const asked = Promise.withResolvers<void>();
    const held = Promise.withResolvers<Response>();
    const operator = operatorLaunchedController({
      register: () => {
        asked.resolve();
        return held.promise;
      },
    });
    try {
      const claiming = run(operator.controller, operator.context);
      await asked.promise;
      operator.controller.stop();
      held.resolve(registerRefused());
      await claiming;
      await settled();

      expect(operator.shown).toEqual([]);
      expect(operator.lines).toEqual([]);
    } finally {
      operator.stopSink();
    }
  });

  test(`control: an operator-launched controller's ${name} whose registration the daemon refuses with no stop begun shows the failure`, async () => {
    const operator = operatorLaunchedController({ register: registerRefused });
    try {
      await run(operator.controller, operator.context);
      await settled();

      expect(operator.shown).toHaveLength(1);
      expect(operator.shown[0]).toStartWith(failed);
      expect(operator.lines).toContainEqual(
        expect.stringContaining("claims/register for the controller failed (409)")
      );
    } finally {
      operator.stopSink();
    }
  });
}

test.each(["health", "register", "ready"] as const)(
  "R1 controller start waits beyond an hour at %s and exposes returned ready separately",
  async (route) => {
    let time = 0;
    let attempts = 0;
    const answer = () => {
      if (++attempts === 1) return new Response("proxy restarting", { status: 503 });
      return route === "ready"
        ? new Response(null, { status: 204 })
        : new Response(
            daemonFixture(route === "health" ? "health.json" : "register-controller.json")
          );
    };
    const run = daemonLaunchedController({
      [route]: answer,
      restart: {
        now: () => time,
        sleep: async () => {
          time += 61 * 60_000;
        },
      },
    });
    try {
      expect(run.controller.supervisedReady(CONTROLLER_SESSION)).toBeUndefined();
      await run.controller.handleSessionStart(run.context);
      expect(time).toBe(61 * 60_000);
      expect(attempts).toBe(2);
      expect(run.controller.supervisedReady(CONTROLLER_SESSION)).toMatchObject({
        sessionID: CONTROLLER_SESSION,
        claimToken: "legion-legion-controller",
      });
      expect(run.posted.at(-1)).toBe("/legion/v1/claims/ready");
      expect(run.exits).toEqual([]);
    } finally {
      run.controller.stop();
      run.stopSink();
    }
  }
);

test("R1 controller start cancels unanswered health at actual host stop", async () => {
  const host: { stop?: () => void; signal?: AbortSignal | null } = {};
  const asked = Promise.withResolvers<void>();
  const run = daemonLaunchedController({
    request: (_path, init) => {
      host.signal = init?.signal;
    },
    health: () => {
      asked.resolve();
      return new Promise<Response>(() => undefined);
    },
    onHostStop: (stop) => {
      host.stop = stop;
      return () => undefined;
    },
  });
  try {
    const boot = run.controller.handleSessionStart(run.context);
    await asked.promise;
    host.stop?.();
    await boot;
    expect(run.controller.supervisedReady(CONTROLLER_SESSION)).toBeUndefined();
    expect(run.posted).toEqual(["/healthz"]);
    expect(host.signal?.aborted).toBe(true);
    expect(run.exits).toEqual([]);
  } finally {
    run.controller.stop();
    run.stopSink();
  }
});

test("R1 controller start validates the project before registration", async () => {
  const run = daemonLaunchedController({
    health: () => Response.json({ status: "ok", project: "other" }),
  });
  try {
    await run.controller.handleSessionStart(run.context);
    expect(run.posted).toEqual(["/healthz"]);
    expect(run.exits).toEqual([1]);
    expect(run.controller.supervisedReady(CONTROLLER_SESSION)).toBeUndefined();
  } finally {
    run.controller.stop();
    run.stopSink();
  }
});

test("R1 an operator controller retains early authority without supervised ready", async () => {
  const run = operatorLaunchedController({
    register: () => new Response(daemonFixture("register-controller.json")),
  });
  legionRoleClaimBridge().instances.push({
    claim: async () => {
      expect(run.sent).toEqual(["Run the controller's start procedure."]);
      expect(run.controller.isClaimedSession(CONTROLLER_SESSION)).toBe(true);
      expect(run.controller.supervisedReady(CONTROLLER_SESSION)).toBeUndefined();
    },
    subscribe: async () => undefined,
    sessionID: () => CONTROLLER_SESSION,
  });
  try {
    await run.controller.startCommand(run.context);
    expect(run.posted).toEqual(["/healthz", "/legion/v1/claims/register"]);
    expect(run.controller.isClaimedSession(CONTROLLER_SESSION)).toBe(true);
    expect(run.controller.supervisedReady(CONTROLLER_SESSION)).toBeUndefined();
    expect(run.shown).toEqual([]);
  } finally {
    run.controller.stop();
    run.stopSink();
  }
});

test.each(["ready", "refused", "operator"] as const)(
  "P2 controller contact cadence requires supervised returned ready: %s",
  async (outcome) => {
    useRowGuard(5_000);
    process.env.LEGION_CONTROLLER = "1";
    process.env.LEGION_PROJECT = "legion";
    process.env.LEGION_SLACK_CHANNELS = "";
    delete process.env.LEGION_TREE;
    delete process.env.LEGION_BOOT_TOKEN_FILE;
    delete process.env.LEGION_CONTROLLER_SECRET_FILE;
    if (outcome === "operator") {
      delete process.env.LEGION_BOOT_TOKEN;
      process.env.LEGION_CONTROLLER_SECRET = fixtureSecret("ctl");
      process.env.LEGION_CONTROLLER_START_MESSAGE = "Run the controller's start procedure.";
    } else {
      process.env.LEGION_BOOT_TOKEN = fixtureSecret("boot");
      delete process.env.LEGION_CONTROLLER_SECRET;
      delete process.env.LEGION_CONTROLLER_START_MESSAGE;
    }
    const ready = Promise.withResolvers<Response>();
    let readyPending = false;
    const requests: { readonly path: string; readonly body: unknown; readonly at: number }[] = [];
    const server = Bun.serve({
      port: 0,
      hostname: "127.0.0.1",
      fetch: async (request) => {
        const route = new URL(request.url).pathname;
        const body = request.method === "GET" ? undefined : await request.json();
        requests.push({ path: route, body, at: Date.now() });
        if (route === "/healthz") return new Response(daemonFixture("health.json"));
        if (route === "/legion/v1/claims/register")
          return new Response(daemonFixture("register-controller.json"));
        if (route === "/legion/v1/claims/ready") {
          readyPending = true;
          return ready.promise;
        }
        if (route === "/legion/v1/claims/owed")
          return Response.json({ owes: true, work: "controller work" });
        return Response.json({ error: "unexpected route" }, { status: 404 });
      },
    });
    process.env.LEGION_DAEMON_URL = String(server.url);
    const rawDaemon = createLegionDaemonClient(String(server.url), { pluginContract: 60 });
    let settledOwed = 0;
    const daemon = {
      ...rawDaemon,
      owed: (...args: Parameters<typeof rawDaemon.owed>) =>
        rawDaemon.owed(...args).finally(() => {
          settledOwed += 1;
        }),
    };
    const told: unknown[] = [];
    const exits: number[] = [];
    const controller = createControllerSession({
      daemon: () => daemon,
      persistedTranscript: async () => ({ sessionFile: TRANSCRIPT, agentId: CONTROLLER_SESSION }),
      pi: {
        sendUserMessage: (message: string) => {
          told.push(message);
        },
        sendMessage: (message: unknown) => {
          told.push(message);
        },
      } as unknown as PiApi,
      exitProcess: (code) => {
        exits.push(code);
        return undefined as never;
      },
      hostStop: () => undefined,
    });
    legionRoleClaimBridge().instances.push({
      claim: async () => undefined,
      subscribe: async () => undefined,
      sessionID: () => CONTROLLER_SESSION,
    });
    const context = {
      sessionManager: { getSessionId: () => CONTROLLER_SESSION, getSessionFile: () => TRANSCRIPT },
      ui: { notify: () => undefined, setWidget: () => undefined },
    } as unknown as SessionContext & CommandContext;
    jest.useFakeTimers();
    let bootDone = false;
    let bootError: unknown;
    const boot =
      outcome === "operator"
        ? controller.startCommand(context)
        : controller.handleSessionStart(context);
    void boot.then(
      () => {
        bootDone = true;
      },
      (error: unknown) => {
        bootError = error;
        bootDone = true;
      }
    );
    const reads = () => requests.filter(({ path }) => path === "/legion/v1/claims/owed");
    try {
      await turnsUntil(
        "the controller's pending ready or operator boot",
        () => readyPending || bootDone
      );
      if (bootError !== undefined) throw bootError;
      expect(controller.isClaimedSession(CONTROLLER_SESSION)).toBe(true);
      expect(controller.supervisedReady(CONTROLLER_SESSION)).toBeUndefined();
      jest.advanceTimersByTime(60_000);
      await turn();
      expect(reads()).toEqual([]);
      if (outcome === "operator") {
        expect(bootDone).toBe(true);
        expect(requests.map(({ path }) => path)).toEqual([
          "/healthz",
          "/legion/v1/claims/register",
        ]);
        expect(told).toEqual(["Run the controller's start procedure."]);
        expect(exits).toEqual([]);
        return;
      }
      expect(readyPending).toBe(true);
      expect(bootDone).toBe(false);
      ready.resolve(outcome === "ready" ? new Response(null, { status: 204 }) : readyRefused());
      await turnsUntil("the supervised controller boot to return", () => bootDone);
      if (bootError !== undefined) throw bootError;
      const returnedAt = Date.now();
      expect(reads()).toEqual([]);
      expect(exits).toEqual(outcome === "ready" ? [] : [1]);
      jest.advanceTimersByTime(29_999);
      await turn();
      expect(reads()).toEqual([]);
      jest.advanceTimersByTime(1);
      if (outcome === "refused") {
        jest.advanceTimersByTime(60_000);
        await turn();
        expect(controller.supervisedReady(CONTROLLER_SESSION)).toBeUndefined();
        expect(reads()).toEqual([]);
        return;
      }
      expect(controller.supervisedReady(CONTROLLER_SESSION)).toMatchObject({
        claimToken: "legion-legion-controller",
      });
      await turnsUntil(
        "the supervised controller's first lease-marked owed request",
        () => reads().length > 0,
        {
          state: () => JSON.stringify(requests),
        }
      );
      const issued = JSON.parse(daemonFixture("register-controller.json")) as { secret: string };
      expect(reads()).toEqual([
        {
          path: "/legion/v1/claims/owed",
          at: returnedAt + 30_000,
          body: {
            claimToken: "legion-legion-controller",
            sessionId: CONTROLLER_SESSION,
            secret: issued.secret,
            lease: true,
          },
        },
      ]);
      await turnsUntil(
        "the supervised controller's first lease-marked owed read to settle",
        () => settledOwed >= 1
      );
      await turn();
      jest.advanceTimersByTime(30_000);
      await turnsUntil(
        "the supervised controller's second lease-marked owed request",
        () => reads().length > 1
      );
      expect(reads().map(({ at }) => at - returnedAt)).toEqual([30_000, 60_000]);
      expect(told).toEqual([]);
      controller.stop();
      jest.advanceTimersByTime(60_000);
      await turn();
      expect(reads()).toHaveLength(2);
    } finally {
      controller.stop();
      ready.resolve(new Response(null, { status: 204 }));
      await boot;
      jest.useRealTimers();
      server.stop(true);
    }
  },
  5_000
);
