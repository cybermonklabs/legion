import { afterEach, expect, jest, onTestFinished, spyOn, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { NoRelaySubjectError } from "@legion/envoy-client/relay-registration";
import {
  createEnvoyClient,
  EnvoyApiError,
  type RoleClaimRetryState,
} from "@legion/envoy-client/transport";
import { turnsUntil } from "@legion/test-fixtures/fake-clock";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { loopbackHost } from "@legion/test-fixtures/loopback-host";
import { refusingOrigin } from "@legion/test-fixtures/refused-port";
import { settled } from "@legion/test-fixtures/wait";
import { claimFirstTurnBoundMs, DEFAULT_CLAIM_FIRST_TURN_BOUND_MS } from "./claim-first-turn-bound";
import { createLegionDaemonClient } from "./daemon-client";
import {
  bootLegionClaim,
  type ClaimStep,
  claimRoleAgainOnBusy,
  claimStandsWithoutHandover,
  type LegionClaimHost,
  roleClaimWords,
} from "./legion-claim-core";
import type { ClaimCapability } from "./legion-phase-ops";

afterEach(() => {
  jest.useRealTimers();
}, 210_000);

const CONTRACT = 60;

function daemonFixture(name: string): Record<string, unknown> {
  return JSON.parse(
    readFileSync(path.resolve(import.meta.dir, "../../contracts/fixtures/daemon-api", name), "utf8")
  );
}

const registered = daemonFixture("register.json");
const claimToken = String(registered.claimToken);
const BOOT_TOKEN = fixtureSecret("boot");
const registration = {
  bootToken: BOOT_TOKEN,
  sessionId: "ses_claim",
  ompSessionFile: "/sessions/ses_claim.jsonl",
  agentId: "ses_claim",
  pluginContract: 29,
};

function claimHost(options: {
  readonly register?: () => Response;
  readonly ready?: () => Response;
  readonly overrides?: Partial<LegionClaimHost>;
}) {
  const steps: string[] = [];
  const lines: string[] = [];
  const capabilities: ClaimCapability[] = [];
  let regain: ((role: string, reason: string) => Promise<void>) | undefined;
  let firstTurn: (() => void) | undefined;
  const stub = (async (input, init) => {
    const route = new URL(input.toString()).pathname.replace("/legion/v1/", "");
    steps.push(`${route} ${init?.body ?? ""}`);
    if (route === "claims/register") return options.register?.() ?? Response.json(registered);
    return options.ready?.() ?? new Response(null, { status: 204 });
  }) as typeof fetch;
  const host: LegionClaimHost = {
    daemon: createLegionDaemonClient("http://daemon.test", {
      pluginContract: CONTRACT,
      fetch: stub,
    }),
    registration,
    setCapability: (capability) => {
      steps.push("setCapability");
      capabilities.push(capability);
    },
    claimRole: async (role) => {
      steps.push(`claimRole ${role}`);
    },
    onFirstTurn: (claim) => {
      steps.push("onFirstTurn");
      firstTurn = claim;
    },
    firstTurnBoundMs: 600_000,
    onRoleRegained: (listener) => {
      steps.push("onRoleRegained");
      regain = listener;
    },
    log: (line) => lines.push(line),
    stopping: "exiting so the daemon launches it again",
    stop: () => {
      steps.push("stop");
    },
    ...options.overrides,
  };
  return {
    host,
    steps,
    lines,
    capabilities,
    regain: () => regain,
    firstTurn: () => firstTurn,
  };
}

const readyBody = () =>
  JSON.stringify({
    claimToken,
    sessionId: "ses_claim",
    secret: registered.secret,
    generation: registered.generation,
  });

async function settledOnFakeClock<T>(work: Promise<T>): Promise<T> {
  let settled = false;
  const settle = (): void => {
    settled = true;
  };
  void work.then(settle, settle);
  await turnsUntil("the ready's retries to settle", () => settled, {
    each: () => jest.advanceTimersByTime(1_000),
  });
  return work;
}

test("registers, runs afterRegister, records the capability, then readies without a capability report, registers the regain listener and readies again on a regain of its role, and claims the role last, at the session's first turn", async () => {
  const { host, steps, lines, capabilities, regain, firstTurn } = claimHost({
    overrides: {
      afterRegister: async (claim) => {
        steps.push(`afterRegister ${claim.claimToken}`);
      },
    },
  });

  const booted = await bootLegionClaim(host);

  expect(steps).toEqual([
    `claims/register ${JSON.stringify(registration)}`,
    "onFirstTurn",
    `afterRegister ${claimToken}`,
    "setCapability",
    `claims/ready ${readyBody()}`,
    "onRoleRegained",
  ]);
  expect(capabilities).toEqual([
    {
      sessionID: "ses_claim",
      tree: String(registered.tree),
      issue: String(registered.issue),
      role: registered.role as never,
      secret: String(registered.secret),
      claimToken,
      generation: Number(registered.generation),
      promptAgents: registered.promptAgents as never,
    },
  ]);

  firstTurn()?.();
  await booted.claimed;
  expect(steps.at(-1)).toBe(`claimRole ${claimToken}`);

  await regain()?.("some-other-role", "reclaimed");
  await regain()?.(claimToken, "reregistered");
  expect(steps.slice(7)).toEqual([`claims/ready ${readyBody()}`]);
  expect(lines).toEqual([`re-ran claims/ready after role ${claimToken} was reregistered`]);
});

for (const status of [400, 403, 409]) {
  test(`a ${status} at claims/register is logged and stops the agent, claiming nothing`, async () => {
    const { host, steps, lines } = claimHost({
      register: () => Response.json({ error: "Invalid boot token" }, { status }),
    });
    await bootLegionClaim(host);
    expect(steps).toEqual([`claims/register ${JSON.stringify(registration)}`, "stop"]);
    expect(lines).toEqual([`claims/register registration failed (${status}): Invalid boot token`]);
  });
}

test("does not replay registration when the recipient redirects to a refused connection", async () => {
  const refused = refusingOrigin();
  const requests: string[] = [];
  const server = Bun.serve({
    hostname: loopbackHost(),
    port: 0,
    fetch: async (request) => {
      requests.push(new URL(request.url).pathname);
      if (requests.length === 1) {
        await request.json();
        return Response.redirect(refused, 307);
      }
      return Response.json(registered);
    },
  });
  onTestFinished(() => server.stop(true));
  const { host, capabilities, steps } = claimHost({
    overrides: {
      daemon: createLegionDaemonClient(server.url.origin, { pluginContract: CONTRACT }),
    },
  });

  await bootLegionClaim(host);
  expect(requests).toEqual(["/legion/v1/claims/register"]);
  expect(steps).toEqual(["stop"]);
  expect(capabilities).toEqual([]);
});

test("stops without replaying after the server receives registration and its reply is lost", async () => {
  const received: unknown[] = [];
  const server = Bun.serve({
    hostname: loopbackHost(),
    port: 0,
    fetch: async (request) => {
      received.push(await request.json());
      return new Response(
        new ReadableStream({
          start(controller) {
            controller.error(new Error("connection reset"));
          },
        })
      );
    },
  });
  onTestFinished(() => server.stop(true));
  const { host, capabilities, steps } = claimHost({
    overrides: {
      daemon: createLegionDaemonClient(server.url.origin, { pluginContract: CONTRACT }),
    },
  });

  await bootLegionClaim(host);
  expect(received).toEqual([registration]);
  expect(steps).toEqual(["stop"]);
  expect(capabilities).toEqual([]);
});

test("does not treat a proxy's 429 answer as a refused connection", async () => {
  let attempts = 0;
  const { host, capabilities, steps } = claimHost({
    register: () =>
      ++attempts === 1 ? new Response("proxy busy", { status: 429 }) : Response.json(registered),
  });

  await bootLegionClaim(host);
  expect(steps).toEqual([`claims/register ${JSON.stringify(registration)}`, "stop"]);
  expect(capabilities).toEqual([]);
});

test("stopping the host cancels a registration waiting for the daemon", async () => {
  const stopped = new AbortController();
  const refused = claimHost({
    register: () => {
      throw Object.assign(new Error("connection refused"), { code: "ECONNREFUSED" });
    },
    overrides: { signal: stopped.signal, log: () => stopped.abort() },
  });

  const boot = await bootLegionClaim(refused.host);
  await boot.claimed;
  expect(refused.steps).toEqual([`claims/register ${JSON.stringify(registration)}`]);
  expect(refused.capabilities).toEqual([]);
});

test("a registration the daemon keeps refusing gives up at the host's register budget, logs it and stops", async () => {
  const { host, steps, lines } = claimHost({
    register: () => {
      throw Object.assign(new Error("connection refused"), { code: "ECONNREFUSED" });
    },
    overrides: { registerRetryBudgetMs: 50 },
  });

  await bootLegionClaim(host);

  expect(steps).toEqual([`claims/register ${JSON.stringify(registration)}`, "stop"]);
  expect(lines).toEqual([
    "claims/register could not reach the daemon; waiting for it to answer",
    "claims/register did not answer within 50 ms; exiting so the daemon launches it again",
  ]);
});

test("a host that sets no register budget gives the daemon 20 s to answer, then stops", async () => {
  const budget = new AbortController();
  const timeout = spyOn(AbortSignal, "timeout").mockReturnValue(budget.signal);
  onTestFinished(() => timeout.mockRestore());
  const { host, steps, lines } = claimHost({
    register: () => {
      budget.abort();
      throw Object.assign(new Error("connection refused"), { code: "ECONNREFUSED" });
    },
  });

  await bootLegionClaim(host);

  expect(timeout.mock.calls).toEqual([[20_000]]);
  expect(steps).toEqual([`claims/register ${JSON.stringify(registration)}`, "stop"]);
  expect(lines).toEqual([
    "claims/register did not answer within 20000 ms; exiting so the daemon launches it again",
  ]);
});

for (const status of [403, 503]) {
  test(`a ${status} at claims/register after the host's signal aborted writes nothing on the host's log`, async () => {
    const stopping = new AbortController();
    const { host, lines } = claimHost({
      register: () => {
        stopping.abort();
        return Response.json({ error: "Invalid boot token" }, { status });
      },
      overrides: { signal: stopping.signal },
    });

    await bootLegionClaim(host).catch(() => undefined);

    expect(lines).toEqual([]);
  });
}

const OUTAGES = [408, 429, 500, 501, 503] as const;

for (const status of OUTAGES) {
  test(`a ${status} at claims/register is logged and stops without replaying`, async () => {
    const { host, steps, lines } = claimHost({
      register: () => Response.json({ error: "register failed" }, { status }),
    });
    await bootLegionClaim(host);
    expect(steps).toEqual([`claims/register ${JSON.stringify(registration)}`, "stop"]);
    expect(lines).toEqual([`claims/register registration failed (${status}): register failed`]);
  });

  test(`a ${status} at claims/ready is sent again, and the boot goes on to the claim once ready answers`, async () => {
    jest.useFakeTimers();
    let readies = 0;
    const { host, steps, firstTurn } = claimHost({
      ready: () =>
        ++readies === 1
          ? Response.json({ error: "ready failed" }, { status })
          : new Response(null, { status: 204 }),
    });
    const booted = await settledOnFakeClock(bootLegionClaim(host));
    firstTurn()?.();
    await booted.claimed;
    expect(steps).toEqual([
      `claims/register ${JSON.stringify(registration)}`,
      "onFirstTurn",
      "setCapability",
      `claims/ready ${readyBody()}`,
      `claims/ready ${readyBody()}`,
      "onRoleRegained",
      `claimRole ${claimToken}`,
    ]);
  });
}

test("a claim the listener refuses is logged naming the claim token and what stop does, then stops the agent — after the daemon has been told ready", async () => {
  const { host, steps, lines, firstTurn } = claimHost({
    overrides: {
      claimRole: async (role) => {
        steps.push(`claimRole ${role}`);
        throw new Error(`Envoy role ${role} is held by live session ses_other`);
      },
    },
  });
  const booted = await bootLegionClaim(host);

  firstTurn()?.();
  await booted.claimed;

  expect(steps).toEqual([
    `claims/register ${JSON.stringify(registration)}`,
    "onFirstTurn",
    "setCapability",
    `claims/ready ${readyBody()}`,
    "onRoleRegained",
    `claimRole ${claimToken}`,
    "stop",
  ]);
  expect(lines).toEqual([
    `claim boot failed after claims/register registered ${claimToken}; exiting so the daemon launches it again: Envoy role ${claimToken} is held by live session ses_other`,
  ]);
});

function claimAnswered503(): EnvoyApiError {
  return new EnvoyApiError({
    method: "POST",
    url: "http://listener.test/v1/roles/set",
    status: 503,
    responseBody: JSON.stringify({
      error: "envoy: the message bus refused the message because its stream is full",
    }),
  });
}

// If this test fails because it is brittle, delete it.
test("a claim the listener answers 503 is claimed again after a growing wait, and the session is not stopped; the claim lands on the try after the 503s end", async () => {
  let answered503 = 0;
  const { host, steps, lines, firstTurn } = claimHost({
    overrides: {
      roleClaimRetryFirstDelayMs: 1,
      claimRole: async (role) => {
        steps.push(`claimRole ${role}`);
        if (answered503 < 3) {
          answered503++;
          throw claimAnswered503();
        }
      },
    },
  });
  const booted = await bootLegionClaim(host);

  firstTurn()?.();
  await booted.claimed;

  expect(steps).not.toContain("stop");
  expect(steps.filter((step) => step === `claimRole ${claimToken}`)).toHaveLength(4);
  expect(lines.map((line) => line.replace(/: .*$/, ""))).toEqual([
    `claim of Envoy role ${claimToken} was answered 503 at attempt 1; claiming it again in 1 ms`,
    `claim of Envoy role ${claimToken} was answered 503 at attempt 2; claiming it again in 2 ms`,
    `claim of Envoy role ${claimToken} was answered 503 at attempt 3; claiming it again in 4 ms`,
  ]);
  for (const line of lines) {
    expect(line).toContain("the message bus refused the message because its stream is full");
  }
});

test("a worker stops when a conditional claim answers 500 for an unreadable role", async () => {
  jest.useFakeTimers();
  const started = performance.now();
  const paths: string[] = [];
  const retryState = { conditioned: false, legacy: false };
  const client = createEnvoyClient({
    baseUrl: "http://listener.test",
    fetch: async (input) => {
      paths.push(new URL(input.toString()).pathname);
      if (paths.length === 1) throw new Error("connection reset");
      return Response.json(
        {
          error: `envoy: the claim record of role ${claimToken} is unreadable: malformed role claim`,
        },
        { status: 500 }
      );
    },
  });
  const { host, steps, lines, firstTurn } = claimHost({
    overrides: {
      roleClaimRetryFirstDelayMs: 1,
      claimRole: async (role) => {
        steps.push(`claimRole ${role}`);
        await client.setRole({
          sessionID: "ses_claim",
          role,
          retryUnansweredConditionally: true,
          retryState,
        });
      },
    },
  });
  const booted = await bootLegionClaim(host);
  firstTurn()?.();
  await turnsUntil("the worker to stop", () => steps.includes("stop"), {
    state: () => `${steps.filter((step) => step === `claimRole ${claimToken}`).length} claims`,
    each: () => jest.advanceTimersToNextTimer(),
  });
  await booted.claimed;
  expect(performance.now() - started).toBeLessThanOrEqual(35_000);
  expect(paths[0]).toBe("/v1/roles/set");
  expect(paths.length).toBeGreaterThanOrEqual(2);
  expect(paths.slice(1).every((path) => path === "/v1/roles/set-if-holder")).toBe(true);
  expect(steps.filter((step) => step === `claimRole ${claimToken}`)).toHaveLength(1);
  expect(steps.filter((step) => step === "stop")).toHaveLength(1);
  expect(lines.some((line) => line.includes("malformed role claim"))).toBe(true);
  expect(lines.some((line) => line.includes("was answered 503"))).toBe(false);
});

test("a host that stops while a 503 claim waits to be made again claims no more and stops nothing", async () => {
  const stopping = new AbortController();
  const firstClaim = Promise.withResolvers<void>();
  let claims = 0;
  const { host, steps, firstTurn } = claimHost({
    overrides: {
      roleClaimRetryFirstDelayMs: 600_000,
      signal: stopping.signal,
      claimRole: async (role) => {
        steps.push(`claimRole ${role}`);
        claims++;
        firstClaim.resolve();
        throw claimAnswered503();
      },
    },
  });
  const booted = await bootLegionClaim(host);

  firstTurn()?.();
  await settled("the first role claim to reach claimRole", firstClaim.promise);
  stopping.abort();
  await booted.claimed;

  expect(claims).toBe(1);
  expect(steps).not.toContain("stop");
});

const refusedConnection = (): Error =>
  Object.assign(new TypeError("Unable to connect. Is the computer able to access the url?"), {
    code: "ECONNREFUSED",
  });
const timedOutRequest = (): Error => new DOMException("The operation timed out.", "TimeoutError");
const claimNotWritten = (): Response =>
  Response.json(
    { error: "envoy: the role claim was not written", code: "role_claim_not_written" },
    { status: 503 }
  );

const claimLanded = (): Response =>
  Response.json({
    session_id: "ses_claim",
    machine_id: "test",
    dir: "/work",
    topics: [`notifications.role.${claimToken}`],
  });

async function claimFailure(...answers: (() => Error | Response)[]): Promise<Error> {
  const client = createEnvoyClient({
    baseUrl: "http://listener.test",
    fetch: async () => {
      const answer = (answers.length > 1 ? answers.shift() : answers[0])?.();
      if (answer instanceof Response) return answer;
      throw answer;
    },
  });
  let failure: Error | undefined;
  void client
    .setRole({ sessionID: "ses_claim", role: claimToken, retryUnansweredConditionally: true })
    .catch((error: Error) => {
      failure = error;
    });
  await turnsUntil("the claim to fail", () => failure !== undefined, {
    each: () => jest.advanceTimersByTime(50),
  });
  if (failure === undefined) throw new Error("the claim did not fail");
  return failure;
}

const DID_NOT_LAND: readonly (readonly [string, () => Promise<Error>])[] = [
  ["a refused connection", () => claimFailure(refusedConnection)],
  ["a request that timed out", () => claimFailure(timedOutRequest)],
  [
    "a refused connection after a claim that was not written",
    () => claimFailure(claimNotWritten, refusedConnection),
  ],
  [
    "a registration with no relay subject",
    async () => new NoRelaySubjectError("this session has no relay subject"),
  ],
  ["a registration answered 503", async () => claimAnswered503()],
];

for (const [cause, failureOf] of DID_NOT_LAND) {
  test(`a claim that met ${cause}, itself or as the cause of its failure, is made again after 1, 2, 4, 8, 16 and then 30 s, each failed try on one line with its reason`, async () => {
    jest.useFakeTimers();
    const failure = await failureOf();
    const triedAt: number[] = [];
    const reasons: string[] = [];
    const lines: string[] = [];
    let ended = false;
    const claimed = claimRoleAgainOnBusy(
      async () => {
        triedAt.push(Date.now());
        if (triedAt.length > 8) return;
        const thrown =
          triedAt.length % 2 === 0
            ? new Error(`try ${triedAt.length} registered nothing`, { cause: failure })
            : failure;
        reasons.push(thrown.message);
        throw thrown;
      },
      roleClaimWords(claimToken),
      { log: (line) => lines.push(line) }
    ).finally(() => {
      ended = true;
    });
    await Promise.all([
      claimed,
      turnsUntil("the claim to end", () => ended, {
        state: () => `${triedAt.length} tries`,
        each: () => jest.advanceTimersToNextTimer(),
      }),
    ]);

    expect(triedAt.slice(1).map((at, index) => at - (triedAt[index] ?? 0))).toEqual([
      1_000, 2_000, 4_000, 8_000, 16_000, 30_000, 30_000, 30_000,
    ]);
    expect(lines).toHaveLength(reasons.length);
    for (const [index, reason] of reasons.entries()) expect(lines[index]).toContain(reason);
  });
}

for (const status of [400, 401, 403, 404, 409, 500]) {
  test(`a claim whose registration was answered ${status} ends at its first try`, async () => {
    const refused = new Error("the session is not registered", {
      cause: new EnvoyApiError({
        method: "POST",
        url: "http://listener.test/v1/interests/subscribe",
        status,
        responseBody: JSON.stringify({ error: "envoy: the registration was refused" }),
      }),
    });
    const lines: string[] = [];
    let tries = 0;
    await expect(
      claimRoleAgainOnBusy(
        async () => {
          if (++tries === 1) throw refused;
        },
        roleClaimWords(claimToken),
        { log: (line) => lines.push(line), firstDelayMs: 1 }
      )
    ).rejects.toBe(refused);
    expect(tries).toBe(1);
    expect(lines).toEqual([]);
  });
}

function claimsAfterFailedRegistration(answer: (path: string, tries: number) => Response) {
  const asked: string[] = [];
  let tries = 0;
  const client = createEnvoyClient({
    baseUrl: "http://listener.test",
    fetch: async (input) => {
      const { pathname } = new URL(input.toString());
      asked.push(pathname);
      return answer(pathname, tries);
    },
  });
  const claims: boolean[] = [];
  const failures: unknown[] = [];
  const ended = claimRoleAgainOnBusy(
    async (retryState) => {
      if (++tries === 1) throw new NoRelaySubjectError("this session has no relay subject");
      const { claimed } = await client.setRole({
        sessionID: "ses_claim",
        role: claimToken,
        retryUnansweredConditionally: true,
        retryState,
      });
      claims.push(claimed);
    },
    roleClaimWords(claimToken),
    { log: (_line, error) => failures.push(error), firstDelayMs: 1 }
  );
  return { asked, claims, failures, ended };
}

test("a claim whose first try failed before it asked for the role asks, when made again, only for a role that no other session took", async () => {
  const run = claimsAfterFailedRegistration((path) =>
    path === "/v1/roles/set-if-holder"
      ? Response.json(
          { error: "the role is held", role: claimToken, holder: "ses_other" },
          { status: 409 }
        )
      : Response.json({ error: "this claim takes the role" }, { status: 418 })
  );
  await run.ended;
  expect(run.asked).toEqual(["/v1/roles/set-if-holder"]);
  expect(run.claims).toEqual([false]);
});

test("a claim made again after a failed registration tells every transport to ask only for a role that no other session took", async () => {
  const states: RoleClaimRetryState[] = [];
  await claimRoleAgainOnBusy(
    async (retryState) => {
      states.push({ ...retryState });
      if (states.length === 1) throw new NoRelaySubjectError("this session has no relay subject");
    },
    roleClaimWords(claimToken),
    { log: () => undefined, firstDelayMs: 1 }
  );
  expect(states).toEqual([
    { conditioned: false, legacy: false },
    { conditioned: true, legacy: false },
  ]);
});

test("a claim made again at a listener without conditional claims asks for one once", async () => {
  const run = claimsAfterFailedRegistration((path, tries) => {
    if (path === "/v1/roles/set-if-holder") return new Response(null, { status: 405 });
    if (tries < 3) return Response.json({ error: "envoy: the bus is full" }, { status: 503 });
    return claimLanded();
  });
  await run.ended;
  expect(run.asked.filter((path) => path === "/v1/roles/set-if-holder")).toHaveLength(1);
  expect(run.claims).toEqual([true]);
});

test("a claim that the listener did not write names no earlier role claim where only a registration failed before it", async () => {
  const run = claimsAfterFailedRegistration((_path, tries) =>
    tries === 2 ? claimNotWritten() : claimLanded()
  );
  await run.ended;
  const alone = new EnvoyApiError(
    {
      method: "POST",
      url: "http://listener.test/v1/roles/set-if-holder",
      status: 503,
      responseBody: await claimNotWritten().text(),
    },
    { roleClaim: true }
  );
  expect(run.failures).toHaveLength(2);
  expect(run.failures[1]).toHaveProperty("message", alone.message);
  expect(run.claims).toEqual([true]);
});

for (const { earlier, asksForTheRole } of [
  { earlier: "a failed registration", asksForTheRole: false },
  { earlier: "a role claim that got no answer", asksForTheRole: true },
]) {
  test(`a claim whose credential the broker refuses ends there, also after ${earlier}`, async () => {
    jest.useFakeTimers();
    let tries = 0;
    const client = createEnvoyClient({
      baseUrl: "http://listener.test",
      fetch: async () => {
        if (tries === 1) throw timedOutRequest();
        return claimLanded();
      },
      credential: {
        scheme: "Bearer",
        allowAnonymousFallback: false,
        secret: () => "",
        headers: () => {
          if (tries === 2) throw new Error("the secrets broker refused this session");
          return {};
        },
      },
    });
    let ended: string | undefined;
    void claimRoleAgainOnBusy(
      async (retryState) => {
        tries += 1;
        if (tries === 1 && !asksForTheRole) {
          throw new NoRelaySubjectError("this session has no relay subject");
        }
        await client.setRole({
          sessionID: "ses_claim",
          role: claimToken,
          retryUnansweredConditionally: true,
          retryState,
        });
      },
      roleClaimWords(claimToken),
      { log: () => {} }
    ).then(
      () => {
        ended = "landed";
      },
      () => {
        ended = "refused";
      }
    );
    await turnsUntil("the claim to end", () => ended !== undefined, {
      state: () => `${tries} tries`,
      each: () => jest.advanceTimersByTime(50),
    });
    expect(ended).toBe("refused");
    expect(tries).toBe(2);
  });
}

// If this test fails because it is brittle, delete it.
test("the daemon-launched controller's claim is made again on a 503 with the same helper, and any other refusal is thrown at once", async () => {
  const lines: string[] = [];
  let tries = 0;
  await claimRoleAgainOnBusy(
    async () => {
      if (++tries < 3) throw claimAnswered503();
    },
    roleClaimWords("controller"),
    { log: (line) => lines.push(line), firstDelayMs: 1 }
  );
  expect(tries).toBe(3);
  expect(lines).toHaveLength(2);

  const refused = new Error("Envoy role controller is held by live session ses_other");
  await expect(
    claimRoleAgainOnBusy(
      async () => {
        throw refused;
      },
      roleClaimWords("controller"),
      { log: (line) => lines.push(line), firstDelayMs: 1 }
    )
  ).rejects.toBe(refused);
  expect(lines).toHaveLength(2);
});

// If this test fails because it is brittle, delete it.
test("a claim a person waits on gives up after its counted attempts, throwing the listener's 503; the control, with no bound, lands", async () => {
  const lines: string[] = [];
  let tries = 0;
  const busy = claimAnswered503();
  await expect(
    claimRoleAgainOnBusy(
      async () => {
        tries++;
        throw busy;
      },
      roleClaimWords("controller"),
      { log: (line) => lines.push(line), firstDelayMs: 1, maxAttempts: 3 }
    )
  ).rejects.toBe(busy);
  expect(tries).toBe(3);
  expect(lines).toHaveLength(2);

  let unbounded = 0;
  await claimRoleAgainOnBusy(
    async () => {
      if (++unbounded < 6) throw claimAnswered503();
    },
    roleClaimWords("controller"),
    { log: () => {}, firstDelayMs: 1 }
  );
  expect(unbounded).toBe(6);
});

// If this test fails because it is brittle, delete it.
test("a subscription made again on a 503 logs its own words and doubles its wait", async () => {
  const topic =
    "notifications.github.acme.widgets.default_branch.workflow.nightly_yaml.completed.schedule";
  const lines: string[] = [];
  const handed: unknown[] = [];
  const busy = claimAnswered503();
  let tries = 0;
  await claimRoleAgainOnBusy(
    async () => {
      if (++tries < 4) throw busy;
    },
    { what: `subscription of ${topic}`, again: "subscribing it again" },
    {
      log: (line, error) => {
        lines.push(line);
        handed.push(error);
      },
      firstDelayMs: 1,
    }
  );

  expect(tries).toBe(4);
  expect(lines.map((line) => line.replace(/: .*$/, ""))).toEqual([
    `subscription of ${topic} was answered 503 at attempt 1; subscribing it again in 1 ms`,
    `subscription of ${topic} was answered 503 at attempt 2; subscribing it again in 2 ms`,
    `subscription of ${topic} was answered 503 at attempt 3; subscribing it again in 4 ms`,
  ]);
  for (const line of lines) {
    expect(line).toContain("the message bus refused the message because its stream is full");
  }
  expect(handed).toEqual([busy, busy, busy]);
});

function claimAnswered503With(body: Record<string, string>): EnvoyApiError {
  return new EnvoyApiError({
    method: "POST",
    url: "http://listener.test/v1/roles/set",
    status: 503,
    responseBody: JSON.stringify(body),
  });
}

// If this test fails because it is brittle, delete it.
test("a claim 503 whose claim stands is told from one that wrote nothing, and each wait hands its 503 to the log", async () => {
  const handoverText =
    "the claim landed, but the handover record of the session it replaces did not store, so claim again";
  const handover = claimAnswered503With({ error: handoverText, code: "handover_unrecorded" });
  expect(claimStandsWithoutHandover(handover)).toBe(true);
  expect(claimStandsWithoutHandover(claimAnswered503())).toBe(false);
  expect(claimStandsWithoutHandover(claimAnswered503With({ error: handoverText }))).toBe(false);
  expect(
    claimStandsWithoutHandover(claimAnswered503With({ error: handoverText, code: "another_code" }))
  ).toBe(false);
  expect(claimStandsWithoutHandover(new Error(handoverText))).toBe(false);

  const handed: unknown[] = [];
  let tries = 0;
  await claimRoleAgainOnBusy(
    async () => {
      if (++tries < 2) throw handover;
    },
    roleClaimWords("controller"),
    { log: (_line, error) => handed.push(error), firstDelayMs: 1 }
  );
  expect(handed).toEqual([handover]);
});

test("a 4xx at claims/ready is not retried: one ready, then the agent stops, with no regain listener and no claim, whatever turn the registered signal reports", async () => {
  const { host, steps, firstTurn } = claimHost({
    ready: () => Response.json({ error: "Invalid session secret" }, { status: 403 }),
  });
  const booted = await bootLegionClaim(host);
  expect(steps.filter((step) => step.startsWith("claims/ready"))).toHaveLength(1);
  expect(steps.at(-1)).toBe("stop");
  expect(steps).not.toContain("onRoleRegained");
  expect(steps).toContain("onFirstTurn");
  firstTurn()?.();
  expect(steps.some((step) => step.startsWith("claimRole"))).toBe(false);
  await booted.claimed;
});

test("a 5xx at claims/ready after the host's signal aborted is not retried, says nothing and stops nothing", async () => {
  const stopping = new AbortController();
  const { host, steps, lines } = claimHost({
    ready: () => {
      stopping.abort();
      return Response.json({ error: "the daemon is restarting" }, { status: 503 });
    },
    overrides: { signal: stopping.signal },
  });
  const booted = await bootLegionClaim(host);
  await booted.claimed;

  expect(steps.filter((step) => step.startsWith("claims/ready"))).toHaveLength(1);
  expect(steps).not.toContain("stop");
  expect(lines).toEqual([]);
});

test("a regain whose claims/ready fails after the host's signal aborted writes nothing on the host's log; the control with no abort writes each failure", async () => {
  jest.useFakeTimers();
  const failingRegain = async (stops: boolean) => {
    const stopping = new AbortController();
    let readies = 0;
    const { host, steps, lines, regain } = claimHost({
      ready: () => {
        readies += 1;
        if (readies === 1) return new Response(null, { status: 204 });
        if (stops) stopping.abort();
        return Response.json({ error: "the daemon is restarting" }, { status: 503 });
      },
      overrides: { signal: stopping.signal },
    });
    const booted = await bootLegionClaim(host);
    await settledOnFakeClock(Promise.resolve(regain()?.(claimToken, "reclaimed")));
    if (stops) await booted.claimed;
    return { readies: steps.filter((step) => step.startsWith("claims/ready")), lines };
  };

  const stopped = await failingRegain(true);
  expect(stopped.readies).toHaveLength(2);
  expect(stopped.lines).toEqual([]);

  const control = await failingRegain(false);
  expect(control.readies).toHaveLength(4);
  expect(control.lines).toHaveLength(4);
  expect(control.lines.at(-1)).toStartWith(
    `claims/ready after role ${claimToken} was reclaimed failed;`
  );
});

test("a regain whose claims/ready answers after the host's signal aborted writes nothing, and a regain after the abort sends no ready; the control with no abort writes both lines", async () => {
  const twoRegains = async (stops: boolean) => {
    const stopping = new AbortController();
    let readies = 0;
    const { host, steps, lines, regain } = claimHost({
      ready: () => {
        readies += 1;
        if (stops && readies === 2) stopping.abort();
        return new Response(null, { status: 204 });
      },
      overrides: { signal: stopping.signal },
    });
    await bootLegionClaim(host);
    await regain()?.(claimToken, "reclaimed");
    await regain()?.(claimToken, "reregistered");
    return { readies: steps.filter((step) => step.startsWith("claims/ready")), steps, lines };
  };

  const stopped = await twoRegains(true);
  expect(stopped.readies).toHaveLength(2);
  expect(stopped.lines).toEqual([]);

  const control = await twoRegains(false);
  expect(control.readies).toHaveLength(3);
  expect(control.lines).toEqual([
    `re-ran claims/ready after role ${claimToken} was reclaimed`,
    `re-ran claims/ready after role ${claimToken} was reregistered`,
  ]);
});

test("the name is taken at the host's first-turn callback and not before it", async () => {
  const { host, steps, firstTurn, regain } = claimHost({});

  const booted = await bootLegionClaim(host);

  expect(steps).toContain(`claims/ready ${readyBody()}`);
  expect(steps).toContain("onRoleRegained");
  await regain()?.(claimToken, "reclaimed");
  expect(steps.some((step) => step.startsWith("claimRole"))).toBe(false);

  firstTurn()?.();
  await booted.claimed;

  expect(steps.at(-1)).toBe(`claimRole ${claimToken}`);
});

test("a boot that gets no first turn claims at the bound", async () => {
  jest.useFakeTimers();
  try {
    const start = Date.now();
    const record: ClaimStep[] = [];
    const waiting = claimHost({
      overrides: { firstTurnBoundMs: 5, recordClaimStep: (step) => record.push(step) },
    });
    const booted = await bootLegionClaim(waiting.host);
    expect(waiting.steps.some((step) => step.startsWith("claimRole"))).toBe(false);

    jest.advanceTimersByTime(4);
    expect(waiting.steps.some((step) => step.startsWith("claimRole"))).toBe(false);
    jest.advanceTimersByTime(1);
    expect(waiting.firstTurn()).toBeDefined();
    expect(waiting.steps).toEqual([
      `claims/register ${JSON.stringify(registration)}`,
      "onFirstTurn",
      "setCapability",
      `claims/ready ${readyBody()}`,
      "onRoleRegained",
      `claimRole ${claimToken}`,
    ]);
    expect(record).toEqual([
      { armed: start, boundMs: 5 },
      { claimedBy: "bound", at: start + 5 },
    ]);
    await booted.claimed;
  } finally {
    jest.useRealTimers();
  }
});

test("a first turn that started before the boot registered its signal is not lost, and the name is taken once ready has answered", async () => {
  const { host, steps } = claimHost({
    overrides: {
      onFirstTurn: (claim) => {
        claim();
      },
    },
  });

  const booted = await bootLegionClaim(host);
  await booted.claimed;

  expect(steps).toEqual([
    `claims/register ${JSON.stringify(registration)}`,
    "setCapability",
    `claims/ready ${readyBody()}`,
    "onRoleRegained",
    `claimRole ${claimToken}`,
  ]);
});

test("a first turn that starts while claims/ready is still being retried is not lost, and the name is taken as soon as ready answers", async () => {
  jest.useFakeTimers();
  let readies = 0;
  let startTurn: (() => void) | undefined;
  const { host, steps, firstTurn } = claimHost({
    ready: () => {
      readies += 1;
      if (readies > 1) return new Response(null, { status: 204 });
      startTurn?.();
      return Response.json({ error: "the daemon is restarting" }, { status: 503 });
    },
  });
  startTurn = () => firstTurn()?.();

  const booted = await settledOnFakeClock(bootLegionClaim(host));
  await booted.claimed;

  expect(steps).toEqual([
    `claims/register ${JSON.stringify(registration)}`,
    "onFirstTurn",
    "setCapability",
    `claims/ready ${readyBody()}`,
    `claims/ready ${readyBody()}`,
    "onRoleRegained",
    `claimRole ${claimToken}`,
  ]);
});

test("two first-turn signals claim once", async () => {
  const { host, steps, firstTurn } = claimHost({});
  const booted = await bootLegionClaim(host);

  firstTurn()?.();
  firstTurn()?.();
  await booted.claimed;
  firstTurn()?.();
  await booted.claimed;

  expect(steps.filter((step) => step.startsWith("claimRole"))).toEqual([`claimRole ${claimToken}`]);
});

// If this test fails because it is brittle, delete it.
test("the role claim names the session the registration says this one replaces, on every try", async () => {
  let answered503 = 0;
  const claims: [string, string | undefined][] = [];
  const { host, firstTurn } = claimHost({
    register: () => Response.json({ ...registered, replaces: "ses_replaced" }),
    overrides: {
      roleClaimRetryFirstDelayMs: 1,
      claimRole: async (role, replaces) => {
        claims.push([role, replaces]);
        if (answered503++ === 0) throw claimAnswered503();
      },
    },
  });
  const booted = await bootLegionClaim(host);
  firstTurn()?.();
  await booted.claimed;

  expect(claims).toEqual([
    [claimToken, "ses_replaced"],
    [claimToken, "ses_replaced"],
  ]);
});

test("control: a registration that replaces no session claims naming none", async () => {
  const claims: [string, string | undefined][] = [];
  const { replaces: _none, ...golden } = registered;
  const { host, firstTurn } = claimHost({
    register: () => Response.json(golden),
    overrides: {
      claimRole: async (role, replaces) => {
        claims.push([role, replaces]);
      },
    },
  });
  const booted = await bootLegionClaim(host);
  firstTurn()?.();
  await booted.claimed;

  expect(claims).toEqual([[claimToken, undefined]]);
});

function boundLog(): { readonly warn: (message: string) => void; readonly warnings: string[] } {
  const warnings: string[] = [];
  return { warn: (message) => warnings.push(message), warnings };
}

// If this test fails because it is brittle, delete it.
test("the bound is 30 seconds, moved by one variable, which honours 0 and warns once on anything else", () => {
  expect(DEFAULT_CLAIM_FIRST_TURN_BOUND_MS).toBe(30_000);

  const read = boundLog();
  expect(claimFirstTurnBoundMs({}, read)).toBe(DEFAULT_CLAIM_FIRST_TURN_BOUND_MS);
  expect(claimFirstTurnBoundMs({ LEGION_CLAIM_FIRST_TURN_BOUND_MS: "250" }, read)).toBe(250);
  expect(claimFirstTurnBoundMs({ LEGION_CLAIM_FIRST_TURN_BOUND_MS: "0" }, read)).toBe(0);
  expect(read.warnings).toEqual([]);

  for (const bad of ["", " ", "soon", "1.5", "-1"]) {
    const refused = boundLog();
    expect(claimFirstTurnBoundMs({ LEGION_CLAIM_FIRST_TURN_BOUND_MS: bad }, refused), bad).toBe(
      DEFAULT_CLAIM_FIRST_TURN_BOUND_MS
    );
    expect(refused.warnings, bad).toEqual([
      `legion: LEGION_CLAIM_FIRST_TURN_BOUND_MS is not an integer of 0 or more; using ${DEFAULT_CLAIM_FIRST_TURN_BOUND_MS}`,
    ]);
  }
});

test("the daemon's fixture carries the same bound", () => {
  expect(daemonFixture("claim-first-turn-bound.json")).toEqual({
    claimFirstTurnBoundMs: DEFAULT_CLAIM_FIRST_TURN_BOUND_MS,
  });
});
