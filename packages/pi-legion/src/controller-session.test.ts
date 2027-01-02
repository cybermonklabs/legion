import { afterEach, expect, jest, mock, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { LAUNCHER_SOCKET_VARIABLE } from "@legion/contracts/launcher";
import {
  createEnvoyClient,
  EnvoyUnreachedError,
  type RoleClaimRetryState,
} from "@legion/envoy-client/transport";
import { createLegionDaemonClient } from "@legion/pi-shared/daemon-client";
import {
  publishEnvoyPluginInterface,
  readEnvoyPluginInterface,
  resetEnvoyPluginInterfaceForTests,
} from "@legion/pi-shared/interface";
import type { CommandContext, PiApi, SessionContext } from "@legion/pi-shared/pi-types";
import { legionRoleClaimBridge } from "@legion/pi-shared/role-claim-bridge";
import { RoleClaimStoppingError } from "@legion/pi-shared/role-claim-stopping";
import { hostAgentRegistryMock } from "@legion/pi-shared/test/host-registry";
import { restoreEnvironment } from "@legion/test-fixtures/environment";
import { turn } from "@legion/test-fixtures/fake-clock";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { settled } from "@legion/test-fixtures/wait";
import { logger } from "@oh-my-pi/pi-utils";
import { settledInRealTime } from "../test/settled-in-real-time";
import type { ControllerSession } from "./controller-session";
import { HOST_STOP_GRACE_MS } from "./host-stop";

mock.module("@oh-my-pi/pi-coding-agent/registry/agent-registry", () => hostAgentRegistryMock);

const { CONTROLLER_CLAIM_BUSY_ATTEMPTS, createControllerSession } = await import(
  "./controller-session"
);

restoreEnvironment([
  "LEGION_CONTROLLER",
  "LEGION_TREE",
  "LEGION_BOOT_TOKEN",
  "LEGION_BOOT_TOKEN_FILE",
  "LEGION_PROJECT",
  "LEGION_DAEMON_URL",
  "LEGION_CONTROLLER_START_MESSAGE",
  "LEGION_CONTROLLER_SECRET",
  "LEGION_CONTROLLER_SECRET_FILE",
  "LEGION_ROLE_CLAIM_RETRY_FIRST_DELAY_MS",
  LAUNCHER_SOCKET_VARIABLE,
]);
afterEach(() => {
  jest.useRealTimers();
  resetEnvoyPluginInterfaceForTests();
});

const CONTROLLER_SESSION = "ses_controller_stopping";
const TRANSCRIPT = "/sessions/-legion-default/2026-08-30T03-47-40-329Z_controller.jsonl";

function daemonFixture(name: string): string {
  return readFileSync(
    path.resolve(import.meta.dir, "../../contracts/fixtures/daemon-api", name),
    "utf8"
  );
}

class ListenerAskedToClaimAgain extends Error {
  override readonly name = "EnvoyApiError";
  readonly details = { status: 503 };
}

type EnvoyStep = (retryState?: RoleClaimRetryState) => Promise<void>;

interface Told {
  readonly message: { readonly customType?: string; readonly content?: unknown };
  readonly options: unknown;
}

interface DaemonAnswers {
  readonly claims?: readonly EnvoyStep[];
  readonly subscribe?: (topic: string, sessionID: string) => Promise<void>;
  readonly ready?: () => Response;
  readonly register?: () => Response | Promise<Response>;
  readonly hostStop?: () => Promise<void> | undefined;
  readonly steps?: string[];
  readonly firstDelayMs?: number;
}

function daemonLaunchedController(answers: DaemonAnswers) {
  process.env.LEGION_CONTROLLER = "1";
  delete process.env.LEGION_TREE;
  delete process.env.LEGION_BOOT_TOKEN_FILE;
  delete process.env.LEGION_CONTROLLER_START_MESSAGE;
  process.env.LEGION_BOOT_TOKEN = fixtureSecret("boot");
  process.env.LEGION_PROJECT = "legion";
  process.env.LEGION_DAEMON_URL = "http://daemon.test";
  if (answers.firstDelayMs === undefined) delete process.env.LEGION_ROLE_CLAIM_RETRY_FIRST_DELAY_MS;
  else process.env.LEGION_ROLE_CLAIM_RETRY_FIRST_DELAY_MS = String(answers.firstDelayMs);
  const posted: string[] = [];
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
    claim: async (_sessionID, role, _context, _replaces, retryState) => {
      claims.push(role);
      await (answers.claims?.[claims.length - 1] ?? (async () => undefined))(retryState);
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
  });
  const context = {
    sessionManager: { getSessionId: () => CONTROLLER_SESSION },
    ui: { notify: () => undefined, setWidget: () => undefined },
  } as unknown as SessionContext;
  const lines: { readonly level: string; readonly message: string }[] = [];
  const retryLogged = Promise.withResolvers<void>();
  const stopSink = logger.registerLogSink((entry) => {
    lines.push({ level: entry.level, message: entry.message });
    if (entry.message.includes("was answered 503")) retryLogged.resolve();
  });
  return {
    controller,
    context,
    claims,
    subscriptions,
    exits,
    exited: exited.promise,
    retryLogged: retryLogged.promise,
    lines,
    posted,
    told,
    stopSink,
  };
}

const answered503: EnvoyStep = async () => {
  throw new ListenerAskedToClaimAgain("envoy: the role's claim met a conflict at every try");
};
const refusedForStop: EnvoyStep = async () => {
  throw new RoleClaimStoppingError("legion-legion-controller");
};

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

const unregistered: EnvoyStep = async () => {
  throw new Error("this session is not registered", {
    cause: new EnvoyUnreachedError("POST http://listener.test got no answer: ECONNREFUSED"),
  });
};

function listenerHoldingTheRole() {
  const asked: string[] = [];
  const named: unknown[] = [];
  let holder: string | undefined;
  const client = createEnvoyClient({
    baseUrl: "http://listener.test",
    fetch: async (input, init) => {
      const { pathname } = new URL(input.toString());
      const claim = JSON.parse(String(init?.body));
      asked.push(pathname);
      named.push(claim.previous_session_id);
      if (
        pathname === "/v1/roles/set-if-holder" &&
        holder !== undefined &&
        holder !== claim.session_id &&
        holder !== claim.previous_session_id
      ) {
        return Response.json(
          { error: "the role is held", role: claim.role, holder },
          { status: 409 }
        );
      }
      holder = claim.session_id;
      return Response.json({
        session_id: claim.session_id,
        machine_id: "test",
        dir: "/work",
        topics: [`notifications.role.${claim.role}`],
      });
    },
  });
  return {
    asked,
    named,
    holder: () => holder,
    takeRole: (sessionID: string) => {
      holder = sessionID;
    },
    claim: async (
      sessionID: string,
      replaces: string | undefined,
      retryState: RoleClaimRetryState | undefined
    ): Promise<void> => {
      const role = "legion-legion-controller";
      const result = await client.setRole({
        sessionID,
        role,
        ...(replaces === undefined ? {} : { previousSessionID: replaces }),
        ...(retryState === undefined ? {} : { retryUnansweredConditionally: true, retryState }),
      });
      if (!result.claimed) throw new Error(`role ${role} is held by session ${result.holder}`);
    },
  };
}

test("a daemon-launched controller whose registration failed leaves its role with a session that took it meanwhile, and exits", async () => {
  const listener = listenerHoldingTheRole();
  const claimAtListener: EnvoyStep = (retryState) =>
    listener.claim(CONTROLLER_SESSION, undefined, retryState);
  const takenMeanwhile: EnvoyStep = async () => {
    listener.takeRole("ses_other");
    await unregistered();
  };
  const run = daemonLaunchedController({
    claims: [takenMeanwhile, claimAtListener],
    firstDelayMs: 1,
  });
  try {
    await run.controller.handleSessionStart(run.context);

    expect(listener.asked).toEqual(["/v1/roles/set-if-holder"]);
    expect(listener.holder()).toBe("ses_other");
    expect(run.exits).toEqual([1]);
    expect(run.posted).not.toContain("/legion/v1/claims/ready");
  } finally {
    run.stopSink();
  }
});

test("a daemon-launched controller whose claims cannot register claims past a typed claim's bound, then reports ready", async () => {
  const run = daemonLaunchedController({
    claims: Array.from({ length: CONTROLLER_CLAIM_BUSY_ATTEMPTS + 1 }, () => unregistered),
    firstDelayMs: 1,
  });
  try {
    await run.controller.handleSessionStart(run.context);

    expect(run.claims).toHaveLength(CONTROLLER_CLAIM_BUSY_ATTEMPTS + 2);
    expect(run.exits).toEqual([]);
    expect(run.posted).toContain("/legion/v1/claims/ready");
  } finally {
    run.stopSink();
  }
});

test("a claim typed in a daemon-launched controller that cannot register fails after the counted tries, and the process stays", async () => {
  const run = daemonLaunchedController({
    claims: Array.from({ length: CONTROLLER_CLAIM_BUSY_ATTEMPTS + 1 }, () => unregistered),
    firstDelayMs: 1,
  });
  try {
    await expect(run.controller.claim(run.context)).rejects.toThrow(
      "this session is not registered"
    );
    expect(run.claims).toHaveLength(CONTROLLER_CLAIM_BUSY_ATTEMPTS);
    expect(run.exits).toEqual([]);
  } finally {
    run.stopSink();
  }
});

test("a daemon-launched controller whose claim, answered 503, is refused naming the stop exits nothing and writes no line", async () => {
  const run = daemonLaunchedController({ claims: [answered503, refusedForStop], firstDelayMs: 10 });
  jest.useFakeTimers();
  try {
    const claiming = run.controller.handleSessionStart(run.context);
    await Promise.race([run.retryLogged, claiming]);
    jest.advanceTimersByTime(9);
    await turn();
    expect(run.claims).toEqual(["legion-legion-controller"]);
    jest.advanceTimersByTime(1);
    await turn();
    expect(run.claims).toHaveLength(2);
    await claiming;
    await turn();

    expect(run.claims).toEqual(["legion-legion-controller", "legion-legion-controller"]);
    expect(run.exits).toEqual([]);
    expect(run.lines.map(({ message }) => message)).toEqual([
      expect.stringContaining("was answered 503 at attempt 1; claiming it again in 10 ms"),
    ]);
    expect(run.posted).not.toContain("/legion/v1/claims/ready");
  } finally {
    jest.useRealTimers();
    run.stopSink();
  }
});

test("a daemon-launched controller whose session stops while its claim waits after a 503 claims no more, exits nothing and writes no line", async () => {
  const run = daemonLaunchedController({ claims: [answered503] });
  jest.useFakeTimers();
  try {
    const claiming = run.controller.handleSessionStart(run.context);
    await settledInRealTime(
      "the log line of the claim answered 503, or the claim's end",
      Promise.race([run.retryLogged, claiming])
    );
    expect(run.lines).toHaveLength(1);
    run.controller.stop();
    await claiming;
    await turn();

    expect(run.claims).toEqual(["legion-legion-controller"]);
    expect(run.exits).toEqual([]);
    expect(run.lines.map(({ message }) => message)).toEqual([
      expect.stringContaining("was answered 503 at attempt 1"),
    ]);
  } finally {
    jest.useRealTimers();
    run.stopSink();
  }
});

test("a daemon-launched controller whose controller-topic subscription is refused naming the stop exits nothing, writes no line and reports no ready", async () => {
  const run = daemonLaunchedController({
    subscribe: (topic) =>
      topic === "notifications.legion.legion.controller" ? refusedForStop() : Promise.resolve(),
  });
  try {
    await run.controller.handleSessionStart(run.context);
    await turn();

    expect(run.claims).toEqual(["legion-legion-controller"]);
    expect(run.subscriptions).toEqual(["notifications.legion.legion.controller"]);
    expect(run.exits).toEqual([]);
    expect(run.lines).toEqual([]);
    expect(run.posted).not.toContain("/legion/v1/claims/ready");
  } finally {
    run.stopSink();
  }
});

function startTurnMark(): unknown {
  const reading = readEnvoyPluginInterface();
  return reading.kind === "present" ? reading.iface.startupTurn : reading.kind;
}

function marksAtSubscriptionAndReady() {
  publishEnvoyPluginInterface("pi-envoy stand-in");
  const marks: { readonly step: string; readonly mark: unknown }[] = [];
  const readied = Promise.withResolvers<void>();
  const run = daemonLaunchedController({
    subscribe: async () => {
      marks.push({ step: "subscribe", mark: startTurnMark() });
    },
    ready: () => {
      marks.push({ step: "ready", mark: startTurnMark() });
      readied.resolve();
      return new Response(null, { status: 204 });
    },
  });
  return { run, marks, readied: readied.promise };
}

const HOLDS_CARDS = { session: CONTROLLER_SESSION, sentAt: undefined };

test("beside the launcher, a daemon-launched controller holds Envoy cards back while its claim runs and lets them go before it reports ready", async () => {
  const { run, marks, readied } = marksAtSubscriptionAndReady();
  process.env[LAUNCHER_SOCKET_VARIABLE] = "/run/legion-launcher/agent.sock";
  try {
    await run.controller.handleSessionStart(run.context);
    await settled("the controller's claims/ready", readied);

    expect(marks).toEqual([
      { step: "subscribe", mark: HOLDS_CARDS },
      { step: "ready", mark: undefined },
    ]);
    expect(startTurnMark()).toBeUndefined();
    expect(run.exits).toEqual([]);
  } finally {
    run.stopSink();
  }
});

function envoyAgentBesideTheLauncher() {
  process.env[LAUNCHER_SOCKET_VARIABLE] = "/run/legion-launcher/agent.sock";
  const conversation = Promise.withResolvers<void>();
  let open = false;
  const inTheConversation = async (): Promise<void> => {
    await Promise.race([conversation.promise, turn()]);
    if (!open) throw new Error("the agent has no conversation yet");
  };
  return {
    takeRole: inTheConversation,
    subscribe: inTheConversation,
    openConversation: () => {
      open = true;
      conversation.resolve();
    },
  };
}

test("beside the launcher, a daemon-launched controller's session start ends before its Envoy claim, which waits for the conversation that Oh My Pi opens after session start", async () => {
  const envoyAgent = envoyAgentBesideTheLauncher();
  const readied = Promise.withResolvers<void>();
  const run = daemonLaunchedController({
    claims: [envoyAgent.takeRole],
    subscribe: envoyAgent.subscribe,
    ready: () => {
      readied.resolve();
      return new Response(null, { status: 204 });
    },
  });
  try {
    await run.controller.handleSessionStart(run.context);

    expect(run.exits).toEqual([]);
    expect(run.posted).not.toContain("/legion/v1/claims/ready");

    envoyAgent.openConversation();
    await settled("the controller's claims/ready", readied.promise);

    expect(run.claims).toEqual(["legion-legion-controller"]);
    expect(run.subscriptions).toEqual(["notifications.legion.legion.controller"]);
    expect(run.exits).toEqual([]);
    expect(run.lines.filter(({ level }) => level === "error")).toEqual([]);
  } finally {
    run.stopSink();
  }
});

test("beside the launcher, a daemon-launched controller whose Envoy claim fails after its session start ended exits, saying why", async () => {
  process.env[LAUNCHER_SOCKET_VARIABLE] = "/run/legion-launcher/agent.sock";
  const run = daemonLaunchedController({
    claims: [
      async () => {
        throw new Error("Envoy role legion-legion-controller is held by live session ses_other");
      },
    ],
  });
  try {
    await run.controller.handleSessionStart(run.context);
    await settled("the controller's exit", run.exited);

    expect(run.exits).toEqual([1]);
    expect(run.lines.filter(({ level }) => level === "error")).toHaveLength(1);
  } finally {
    run.stopSink();
  }
});

test("beside the launcher, a daemon-launched controller that Oh My Pi reopens leaves the claim of its session_switch, which comes before its first session start, to that session start", async () => {
  const envoyAgent = envoyAgentBesideTheLauncher();
  const readied = Promise.withResolvers<void>();
  const run = daemonLaunchedController({
    claims: [envoyAgent.takeRole],
    subscribe: envoyAgent.subscribe,
    ready: () => {
      readied.resolve();
      return new Response(null, { status: 204 });
    },
  });
  try {
    await run.controller.reclaimAfterSessionChange(run.context);

    expect(run.posted).toEqual([]);
    expect(run.exits).toEqual([]);

    await run.controller.handleSessionStart(run.context);
    envoyAgent.openConversation();
    await settled("the controller's claims/ready", readied.promise);

    expect(run.claims).toEqual(["legion-legion-controller"]);
    expect(run.subscriptions).toEqual(["notifications.legion.legion.controller"]);
    expect(run.exits).toEqual([]);
    expect(run.lines.filter(({ level }) => level === "error")).toEqual([]);
  } finally {
    run.stopSink();
  }
});

test("control: with no launcher, a daemon-launched controller's session_switch before its first session start still claims", async () => {
  delete process.env[LAUNCHER_SOCKET_VARIABLE];
  const run = daemonLaunchedController({});
  try {
    await run.controller.reclaimAfterSessionChange(run.context);

    expect(run.claims).toEqual(["legion-legion-controller"]);
    expect(run.posted).toContain("/legion/v1/claims/ready");
    expect(run.exits).toEqual([]);
  } finally {
    run.stopSink();
  }
});

test("control: with no launcher, a daemon-launched controller still holds Envoy cards back after its claim, counting from the end of its subscription", async () => {
  const { run, marks } = marksAtSubscriptionAndReady();
  delete process.env[LAUNCHER_SOCKET_VARIABLE];
  const before = Date.now();
  try {
    await run.controller.handleSessionStart(run.context);

    const sent = { session: CONTROLLER_SESSION, sentAt: expect.any(Number) };
    expect(marks).toEqual([
      { step: "subscribe", mark: HOLDS_CARDS },
      { step: "ready", mark: sent },
    ]);
    expect(startTurnMark()).toEqual(sent);
    const { sentAt } = startTurnMark() as { readonly sentAt: number };
    expect(sentAt).toBeGreaterThanOrEqual(before);
    expect(run.exits).toEqual([]);
  } finally {
    run.stopSink();
  }
});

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
    await settled("the controller's claims/register to reach the daemon", asked.promise);
    run.controller.stop();
    held.resolve(registerRefused());
    await claiming;
    await turn();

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
    await turn();

    expect(run.exits).toEqual([1]);
    expect(run.lines.map(({ message }) => message)).toContainEqual(
      expect.stringContaining("claims/register for the controller failed (409)")
    );
  } finally {
    run.stopSink();
  }
});

const readyRefused = (): Response =>
  Response.json({ error: "this claim's process was retired" }, { status: 409 });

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

test("a daemon-launched controller whose ready the daemon refuses while the host's stop runs exits only after the stop's DELETE, with status 1", async () => {
  const steps: string[] = [];
  const stop = hostStopRunning(steps);
  const run = daemonLaunchedController({ ready: readyRefused, hostStop: stop.hostStop, steps });
  try {
    const claiming = run.controller.handleSessionStart(run.context);
    await settled(
      "the controller's exit to ask for the host's stop, or to exit",
      Promise.race([stop.asked, run.exited])
    );
    stop.end();
    await claiming;
    await settled("the controller's exit", run.exited);

    expect(steps).toEqual(["release", "delete", "exit 1"]);
    expect(run.lines.filter(({ level }) => level === "error")).toHaveLength(1);
  } finally {
    run.stopSink();
  }
});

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

// If this test fails because it is brittle, delete it.
test("a daemon-launched controller whose ready the daemon refuses while the host's stop runs exits at the bound where the stop does not end", async () => {
  const steps: string[] = [];
  const stop = hostStopRunning(steps);
  const run = daemonLaunchedController({ ready: readyRefused, hostStop: stop.hostStop, steps });
  jest.useFakeTimers();
  try {
    const claiming = run.controller.handleSessionStart(run.context);
    await settledInRealTime(
      "the controller's exit to ask for the host's stop, or to exit",
      Promise.race([stop.asked, run.exited])
    );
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
  const daemon = createLegionDaemonClient("http://daemon.test", {
    pluginContract: 60,
    fetch: (async (input) => {
      const route = new URL(input.toString()).pathname;
      if (route === "/healthz") {
        return new Response(daemonFixture("health.json"), {
          headers: { "content-type": "application/json" },
        });
      }
      if (route === "/legion/v1/claims/register") return answers.register();
      return new Response(null, { status: 204 });
    }) as typeof fetch,
  });
  const exits: number[] = [];
  const controller = createControllerSession({
    daemon: () => daemon,
    persistedTranscript: async () => ({ sessionFile: TRANSCRIPT, agentId: CONTROLLER_SESSION }),
    pi: { sendUserMessage: () => undefined } as unknown as PiApi,
    exitProcess: (code) => {
      exits.push(code);
      return undefined as never;
    },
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
  return { controller, context, exits, shown, lines, stopSink };
}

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
      await settled("the operator controller's claims/register to reach the daemon", asked.promise);
      operator.controller.stop();
      held.resolve(registerRefused());
      await claiming;
      await turn();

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
      await turn();

      expect(operator.shown).toHaveLength(1);
      expect(operator.shown[0]).toStartWith(failed);
      expect(operator.lines).toContainEqual(
        expect.stringContaining("claims/register for the controller failed (409)")
      );
    } finally {
      operator.stopSink();
    }
  });

  test(`an operator-launched controller's ${name} whose claims cannot register shows the failure after the counted tries, and the process stays`, async () => {
    process.env.LEGION_ROLE_CLAIM_RETRY_FIRST_DELAY_MS = "1";
    let claims = 0;
    legionRoleClaimBridge().instances.push({
      claim: async () => {
        claims += 1;
        await unregistered();
      },
      subscribe: async () => undefined,
      sessionID: () => CONTROLLER_SESSION,
    });
    const operator = operatorLaunchedController({
      register: () => Response.json(JSON.parse(daemonFixture("register-controller.json"))),
    });
    try {
      await run(operator.controller, operator.context);
      await turn();

      expect(claims).toBe(CONTROLLER_CLAIM_BUSY_ATTEMPTS);
      expect(operator.exits).toEqual([]);
      expect(operator.shown.at(-1)).toContain("this session is not registered");
    } finally {
      operator.stopSink();
    }
  });
}

test("beside the launcher, a re-claim whose registration the daemon refuses shows a failure that names no legion tool", async () => {
  const legionTool = /legion[`]* tool/;
  const shown = async (launcher: boolean) => {
    if (launcher) process.env[LAUNCHER_SOCKET_VARIABLE] = "/run/legion-launcher/agent.sock";
    else delete process.env[LAUNCHER_SOCKET_VARIABLE];
    const operator = operatorLaunchedController({ register: registerRefused });
    try {
      await operator.controller.reclaimAfterSessionChange(operator.context);
      await turn();
      expect(operator.shown).toHaveLength(1);
      return operator.shown[0] ?? "";
    } finally {
      operator.stopSink();
      delete process.env[LAUNCHER_SOCKET_VARIABLE];
    }
  };
  expect(await shown(false)).toMatch(legionTool);
  const launcher = await shown(true);
  expect(launcher).toStartWith("legion: re-claiming the controller for this session failed (");
  expect(launcher).toEndWith(
    "Until a re-claim succeeds, controller wakes and merges will not reach this session."
  );
  expect(launcher).not.toMatch(legionTool);
});

const CHANGED_TO = "ses_controller_after_change";

async function reclaimAfterChange(
  beforeTry: (
    attempt: number,
    takeRole: ReturnType<typeof listenerHoldingTheRole>["takeRole"]
  ) => Promise<void>
) {
  process.env.LEGION_ROLE_CLAIM_RETRY_FIRST_DELAY_MS = "1";
  const listener = listenerHoldingTheRole();
  let tries = 0;
  legionRoleClaimBridge().instances.push({
    claim: async (sessionID, _role, _context, replaces, retryState) => {
      if (sessionID === CHANGED_TO) await beforeTry(++tries, listener.takeRole);
      await listener.claim(sessionID, replaces, retryState);
    },
    subscribe: async () => undefined,
    sessionID: () => CONTROLLER_SESSION,
  });
  const operator = operatorLaunchedController({
    register: () => Response.json(JSON.parse(daemonFixture("register-controller.json"))),
  });
  try {
    await operator.controller.startCommand(operator.context);
    expect(listener.holder()).toBe(CONTROLLER_SESSION);
    await operator.controller.reclaimAfterSessionChange({
      ...operator.context,
      sessionManager: { ...operator.context.sessionManager, getSessionId: () => CHANGED_TO },
    });
  } finally {
    operator.stopSink();
  }
  return { listener, tries, exits: operator.exits, shown: operator.shown };
}

test("an operator-launched controller whose claim after a session change works at once names no session it replaces", async () => {
  const { listener } = await reclaimAfterChange(async () => undefined);

  expect(listener.asked).toEqual(["/v1/roles/set", "/v1/roles/set"]);
  expect(listener.named).toEqual([undefined, undefined]);
  expect(listener.holder()).toBe(CHANGED_TO);
});

test("an operator-launched controller whose claim after a session change first fails leaves its role with another session that took it meanwhile", async () => {
  const { listener, tries, exits, shown } = await reclaimAfterChange(async (attempt, takeRole) => {
    if (attempt > 1) return;
    takeRole("ses_other");
    await unregistered();
  });

  expect(tries).toBe(2);
  expect(listener.holder()).toBe("ses_other");
  expect(shown.at(-1)).toContain("ses_other");
  expect(exits).toEqual([]);
});
