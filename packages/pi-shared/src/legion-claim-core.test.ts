import { afterEach, expect, jest, onTestFinished, spyOn, test } from "bun:test";
import { execFileSync } from "node:child_process";
import {
  appendFileSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { createEnvoyClient, EnvoyApiError } from "@legion/envoy-client/transport";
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
  observedWorkspaceHead,
  roleClaimWords,
  startObservationOf,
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

test("registers with the workspace head it observed once before the first attempt, and the retry after a refused connection sends the same head", async () => {
  const head = "4".repeat(40);
  let observations = 0;
  let attempts = 0;
  const { host, steps } = claimHost({
    register: () => {
      attempts += 1;
      if (attempts === 1) throw Object.assign(new Error("refused"), { code: "ECONNREFUSED" });
      return Response.json(registered);
    },
    overrides: {
      observeWorkspaceHead: async () => {
        observations += 1;
        return observations === 1 ? head : "5".repeat(40);
      },
    },
  });

  await bootLegionClaim(host);

  const sent = `claims/register ${JSON.stringify({ ...registration, workspaceHead: head })}`;
  expect(observations).toBe(1);
  expect(steps.filter((step) => step.startsWith("claims/register"))).toEqual([sent, sent]);
});

test("registers with no workspace head where it observed none", async () => {
  const { host, steps } = claimHost({ overrides: { observeWorkspaceHead: async () => undefined } });

  await bootLegionClaim(host);

  expect(steps[0]).toBe(`claims/register ${JSON.stringify(registration)}`);
});

test("observes the commit a reused workspace diverged to, the commit a fresh workspace holds, and nothing without a workspace", async () => {
  const root = mkdtempSync(path.join(tmpdir(), "legion-workspace-head-"));
  onTestFinished(() => rmSync(root, { recursive: true, force: true }));
  const git = (cwd: string, ...args: string[]): string =>
    execFileSync(
      "git",
      ["-c", "user.name=Legion", "-c", "user.email=legion@example.com", ...args],
      {
        cwd,
        encoding: "utf8",
      }
    ).trim();
  const origin = path.join(root, "origin");
  git(root, "init", "--quiet", origin);
  git(origin, "commit", "--quiet", "--allow-empty", "-m", "handed over");
  const handed = git(origin, "rev-parse", "HEAD");
  const fresh = path.join(root, "fresh");
  const reused = path.join(root, "reused");
  git(root, "clone", "--quiet", origin, fresh);
  git(root, "clone", "--quiet", origin, reused);
  git(reused, "commit", "--quiet", "--allow-empty", "-m", "left from an earlier run");
  const diverged = git(reused, "rev-parse", "HEAD");

  expect(diverged).not.toBe(handed);
  expect(await observedWorkspaceHead({ LEGION_WORKSPACE: reused })).toBe(diverged);
  expect(await observedWorkspaceHead({ LEGION_WORKSPACE: fresh })).toBe(handed);
  expect(await observedWorkspaceHead({})).toBeUndefined();
  expect(
    await observedWorkspaceHead({ LEGION_WORKSPACE: path.join(root, "missing") })
  ).toBeUndefined();
});

function paneEnv(root: string, issue: string): Record<string, string | undefined> {
  return { LEGION_STATE_DIR: root, LEGION_ISSUE: issue, LEGION_ROLE: "implementer" };
}

function paneFile(root: string, issue: string): string {
  return path.join(root, "start-observations", `${issue}.implementer.jsonl`);
}

test("a completion reads every start the claim's working copies kept in its pane file, an earlier run's beside its own, once, whatever its session", async () => {
  const root = mkdtempSync(path.join(tmpdir(), "legion-start-observation-"));
  onTestFinished(() => rmSync(root, { recursive: true, force: true }));
  const earlier = {
    branch: "legion/LEGION-1/a",
    head: "1".repeat(40),
    observedAt: "2026-12-27T06:00:00Z",
  };
  const own = { ...earlier, head: "4".repeat(40), observedAt: "2026-12-27T07:00:00Z" };
  mkdirSync(path.dirname(paneFile(root, "LEGION-1")), { recursive: true });
  writeFileSync(
    paneFile(root, "LEGION-1"),
    `${JSON.stringify(earlier)}\n${JSON.stringify(own)}\nnot json\n`
  );

  expect(await startObservationOf(paneEnv(root, "LEGION-1"))).toEqual({
    startObservations: [earlier, own],
  });
  appendFileSync(
    paneFile(root, "LEGION-1"),
    `${JSON.stringify({ ...own, head: "5".repeat(40), observedAt: "2026-12-27T08:00:00Z" })}\n`
  );
  expect(await startObservationOf(paneEnv(root, "LEGION-1"))).toEqual({
    startObservations: [earlier, own],
  });
});

test("a completion of a claim whose working copies kept no start sends none, and reads no file that appears later", async () => {
  const root = mkdtempSync(path.join(tmpdir(), "legion-no-start-observation-"));
  onTestFinished(() => rmSync(root, { recursive: true, force: true }));

  expect(await startObservationOf(paneEnv(root, "LEGION-2"))).toEqual({});
  mkdirSync(path.dirname(paneFile(root, "LEGION-2")), { recursive: true });
  writeFileSync(
    paneFile(root, "LEGION-2"),
    `${JSON.stringify({ branch: "legion/LEGION-2/a", head: "4".repeat(40), observedAt: "2026-12-27T07:00:00Z" })}\n`
  );
  expect(await startObservationOf(paneEnv(root, "LEGION-2"))).toEqual({});
  expect(await startObservationOf({})).toEqual({});
  expect(await startObservationOf({ ...paneEnv(root, "LEGION-2"), LEGION_ISSUE: "../x" })).toEqual(
    {}
  );
});
