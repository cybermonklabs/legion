import { afterEach, expect, jest, onTestFinished, spyOn, test } from "bun:test";
import { loopbackHost } from "@legion/test-fixtures/loopback-host";
import { refusingOrigin } from "@legion/test-fixtures/refused-port";
import {
  CONTRACT,
  claimHost,
  claimToken,
  readyBody,
  registered,
  registration,
  settledOnFakeClock,
} from "../test/legion-claim-host";
import { createLegionDaemonClient } from "./daemon-client";
import { bootLegionClaim } from "./legion-claim-core";

afterEach(() => {
  jest.useRealTimers();
}, 210_000);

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
