import { afterEach, expect, jest, mock, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import {
  createEnvoyClient,
  EnvoyUnreachedError,
  type RoleClaimRetryState,
} from "@legion/envoy-client/transport";
import { createLegionDaemonClient } from "@legion/pi-shared/daemon-client";
import { resetEnvoyPluginInterfaceForTests } from "@legion/pi-shared/interface";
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

mock.module("@oh-my-pi/pi-coding-agent/registry/agent-registry", () => hostAgentRegistryMock);

const { CONTROLLER_CLAIM_BUSY_ATTEMPTS, createControllerSession } = await import(
  "./controller-session"
);

restoreEnvironment([
  "LEGION_CONTROLLER",
  "LEGION_PROJECT",
  "LEGION_DAEMON_URL",
  "LEGION_CONTROLLER_START_MESSAGE",
  "LEGION_CONTROLLER_SECRET",
  "LEGION_CONTROLLER_SECRET_FILE",
  "LEGION_ROLE_CLAIM_RETRY_FIRST_DELAY_MS",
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

interface EnvoyAnswers {
  readonly claims?: readonly EnvoyStep[];
  readonly subscribe?: (topic: string, sessionID: string) => Promise<void>;
  readonly firstDelayMs?: number;
}

function operatorControllerAnswered(answers: EnvoyAnswers) {
  if (answers.firstDelayMs === undefined) delete process.env.LEGION_ROLE_CLAIM_RETRY_FIRST_DELAY_MS;
  else process.env.LEGION_ROLE_CLAIM_RETRY_FIRST_DELAY_MS = String(answers.firstDelayMs);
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
  const operator = operatorLaunchedController({
    register: () => Response.json(JSON.parse(daemonFixture("register-controller.json"))),
  });
  const retryLogged = Promise.withResolvers<void>();
  const stopRetrySink = logger.registerLogSink((entry) => {
    if (entry.message.includes("was answered 503")) retryLogged.resolve();
  });
  return {
    ...operator,
    claims,
    subscriptions,
    retryLogged: retryLogged.promise,
    stopSink: () => {
      operator.stopSink();
      stopRetrySink();
    },
  };
}

const answered503: EnvoyStep = async () => {
  throw new ListenerAskedToClaimAgain("envoy: the role's claim met a conflict at every try");
};
const refusedForStop: EnvoyStep = async () => {
  throw new RoleClaimStoppingError("legion-legion-controller");
};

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

test("a start command whose registration with Envoy failed leaves its role with a session that took it meanwhile", async () => {
  const listener = listenerHoldingTheRole();
  const claimAtListener: EnvoyStep = (retryState) =>
    listener.claim(CONTROLLER_SESSION, undefined, retryState);
  const takenMeanwhile: EnvoyStep = async () => {
    listener.takeRole("ses_other");
    await unregistered();
  };
  const run = operatorControllerAnswered({
    claims: [takenMeanwhile, claimAtListener],
    firstDelayMs: 1,
  });
  try {
    await run.controller.startCommand(run.context);

    expect(listener.asked).toEqual(["/v1/roles/set-if-holder"]);
    expect(listener.holder()).toBe("ses_other");
    expect(run.shown.at(-1)).toContain("ses_other");
    expect(run.subscriptions).toEqual([]);
  } finally {
    run.stopSink();
  }
});

test("a typed claim that cannot register with Envoy fails after the counted tries", async () => {
  const run = operatorControllerAnswered({
    claims: Array.from({ length: CONTROLLER_CLAIM_BUSY_ATTEMPTS + 1 }, () => unregistered),
    firstDelayMs: 1,
  });
  try {
    await expect(run.controller.claim(run.context)).rejects.toThrow(
      "this session is not registered"
    );
    expect(run.claims).toHaveLength(CONTROLLER_CLAIM_BUSY_ATTEMPTS);
  } finally {
    run.stopSink();
  }
});

test("a start command whose claim, answered 503, is refused naming the stop writes and shows no more than the wait", async () => {
  const run = operatorControllerAnswered({
    claims: [answered503, refusedForStop],
    firstDelayMs: 10,
  });
  jest.useFakeTimers();
  try {
    const claiming = run.controller.startCommand(run.context);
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
    const wait = expect.stringContaining(
      "was answered 503 at attempt 1; claiming it again in 10 ms"
    );
    expect(run.lines).toEqual([wait]);
    expect(run.shown).toEqual([wait, wait]);
    expect(run.subscriptions).toEqual([]);
  } finally {
    jest.useRealTimers();
    run.stopSink();
  }
});

test("a start command whose session stops while its claim waits after a 503 claims no more, and writes and shows no more than the wait", async () => {
  const run = operatorControllerAnswered({ claims: [answered503] });
  jest.useFakeTimers();
  try {
    const claiming = run.controller.startCommand(run.context);
    await settledInRealTime(
      "the log line of the claim answered 503, or the claim's end",
      Promise.race([run.retryLogged, claiming])
    );
    expect(run.lines).toHaveLength(1);
    run.controller.stop();
    await claiming;
    await turn();

    expect(run.claims).toEqual(["legion-legion-controller"]);
    const wait = expect.stringContaining("was answered 503 at attempt 1");
    expect(run.lines).toEqual([wait]);
    expect(run.shown).toEqual([wait, wait]);
  } finally {
    jest.useRealTimers();
    run.stopSink();
  }
});

test("a start command whose controller-topic subscription is refused naming the stop writes and shows nothing", async () => {
  const run = operatorControllerAnswered({
    subscribe: (topic) =>
      topic === "notifications.legion.legion.controller" ? refusedForStop() : Promise.resolve(),
  });
  try {
    await run.controller.startCommand(run.context);
    await turn();

    expect(run.claims).toEqual(["legion-legion-controller"]);
    expect(run.subscriptions).toEqual(["notifications.legion.legion.controller"]);
    expect(run.lines).toEqual([]);
    expect(run.shown).toEqual([]);
  } finally {
    run.stopSink();
  }
});

const registerRefused = (): Response =>
  Response.json({ error: "this secret names no controller" }, { status: 409 });

function operatorLaunchedController(answers: {
  readonly register: () => Response | Promise<Response>;
}) {
  process.env.LEGION_CONTROLLER = "1";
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
  const controller = createControllerSession({
    daemon: () => daemon,
    persistedTranscript: async () => ({ sessionFile: TRANSCRIPT, agentId: CONTROLLER_SESSION }),
    pi: { sendUserMessage: () => undefined } as unknown as PiApi,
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
  return { controller, context, shown, lines, stopSink };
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

  test(`an operator-launched controller's ${name} whose claims cannot register shows the failure after the counted tries`, async () => {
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
      expect(operator.shown.at(-1)).toContain("this session is not registered");
    } finally {
      operator.stopSink();
    }
  });
}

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
  return { listener, tries, shown: operator.shown };
}

test("an operator-launched controller whose claim after a session change works at once names no session it replaces", async () => {
  const { listener } = await reclaimAfterChange(async () => undefined);

  expect(listener.asked).toEqual(["/v1/roles/set", "/v1/roles/set"]);
  expect(listener.named).toEqual([undefined, undefined]);
  expect(listener.holder()).toBe(CHANGED_TO);
});

test("an operator-launched controller whose claim after a session change first fails leaves its role with another session that took it meanwhile", async () => {
  const { listener, tries, shown } = await reclaimAfterChange(async (attempt, takeRole) => {
    if (attempt > 1) return;
    takeRole("ses_other");
    await unregistered();
  });

  expect(tries).toBe(2);
  expect(listener.holder()).toBe("ses_other");
  expect(shown.at(-1)).toContain("ses_other");
});
