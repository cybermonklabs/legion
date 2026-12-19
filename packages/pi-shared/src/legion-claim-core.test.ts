import { afterEach, expect, jest, spyOn, test } from "bun:test";
import { readFileSync } from "node:fs";
import { mkdtemp, readFile, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import { createEnvoyClient, EnvoyApiError } from "@legion/envoy-client/transport";
import { turn } from "@legion/test-fixtures/fake-clock";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { claimFirstTurnBoundMs, DEFAULT_CLAIM_FIRST_TURN_BOUND_MS } from "./claim-first-turn-bound";
import { createLegionDaemonClient } from "./daemon-client";
import {
  bootLegionClaim,
  CLAIM_RECORD_FILE,
  type ClaimStep,
  claimRoleAgainOnBusy,
  claimStandsWithoutHandover,
  claimStepRecord,
  type LegionClaimHost,
  roleClaimWords,
} from "./legion-claim-core";
import type { ClaimCapability } from "./legion-phase-ops";

// A row that holds Bun's fake clock and is ended by the command's guard never reaches its own
// `finally`, so the real clock comes back here too, before the next row.
afterEach(() => {
  jest.useRealTimers();
});

/** A contract the test's client states on every request. */
const CONTRACT = 60;

/** A response the daemon's own golden test wrote (`packages/daemon/internal/api`). */
function daemonFixture(name: string): Record<string, unknown> {
  return JSON.parse(
    readFileSync(path.resolve(import.meta.dir, "../../contracts/fixtures/daemon-api", name), "utf8")
  );
}

const registered = daemonFixture("register.json");
const claimToken = String(registered.claimToken);
/** The boot token the pane hands a registering session. */
const BOOT_TOKEN = fixtureSecret("boot");
const registration = {
  bootToken: BOOT_TOKEN,
  sessionId: "ses_claim",
  ompSessionFile: "/sessions/ses_claim.jsonl",
  agentId: "ses_claim",
  pluginContract: 29,
};

/** A host over a stub daemon whose `register` and `ready` answer as given, recording every step
 * it is asked for, in order, beside the daemon's requests. The first-turn callback is installed
 * before registration; each case decides when its real turn starts. */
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
    // Long enough that no case reaches it by waiting: the cases that drive the bound set their
    // own, and every other one fires the signal, which disarms it.
    firstTurnBoundMs: 600_000,
    onRoleRegained: (listener) => {
      steps.push("onRoleRegained");
      regain = listener;
    },
    log: (line) => lines.push(line),
    stopping: "exiting so the daemon launches it again",
    stop: () => steps.push("stop"),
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

async function readyBoot(host: LegionClaimHost) {
  const boot = await bootLegionClaim(host);
  expect(boot.kind).toBe("ready");
  if (boot.kind !== "ready") throw new Error("ready did not answer");
  return boot;
}

const readyBody = () =>
  JSON.stringify({
    claimToken,
    sessionId: "ses_claim",
    secret: registered.secret,
    generation: registered.generation,
  });

test("R1 worker registration remembers a real turn before the retry answers beyond an hour", async () => {
  let clock = 0;
  let attempts = 0;
  const r = claimHost({
    register: () => {
      if (++attempts === 1) return new Response("proxy restarting", { status: 503 });
      return Response.json(registered);
    },
    overrides: {
      restart: {
        now: () => clock,
        sleep: async () => {
          r.firstTurn()?.();
          clock += 72 * 60_000;
        },
      },
    },
  });
  const boot = await bootLegionClaim(r.host);
  expect(boot.kind).toBe("ready");
  if (boot.kind !== "ready") throw new Error("ready did not answer");
  await boot.claimed;
  expect(attempts).toBe(2);
  expect(r.steps.filter((step) => step.startsWith("claimRole"))).toEqual([
    `claimRole ${claimToken}`,
  ]);
  expect(r.steps).not.toContain("stop");
});

test("R1 initial and regained ready use separate startup waits beyond the client hour", async () => {
  let clock = 0;
  let readies = 0;
  const r = claimHost({
    ready: () =>
      ++readies % 2 === 1
        ? new Response("proxy restarting", { status: 503 })
        : new Response(null, { status: 204 }),
    overrides: {
      restart: {
        now: () => clock,
        sleep: async () => {
          clock += 72 * 60_000;
        },
      },
    },
  });
  const boot = await bootLegionClaim(r.host);
  expect(boot.kind).toBe("ready");
  if (boot.kind !== "ready") throw new Error("ready did not answer");
  r.firstTurn()?.();
  await boot.claimed;
  await r.regain()?.(claimToken, "reclaimed");
  expect(readies).toBe(4);
  expect(clock).toBe(144 * 60_000);
});

test("R1 worker registration stopped during an unanswered request returns stopped", async () => {
  const stop = new AbortController();
  const entered = Promise.withResolvers<void>();
  let requestSignal: AbortSignal | undefined;
  const r = claimHost({ overrides: { signal: stop.signal } });
  const daemon = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: (async (_input, init) => {
      requestSignal = init?.signal ?? undefined;
      entered.resolve();
      return Promise.withResolvers<Response>().promise;
    }) as typeof fetch,
  });
  const pending = bootLegionClaim({ ...r.host, daemon });
  await entered.promise;
  stop.abort();
  await turn();
  expect(await pending).toEqual({ kind: "stopped" });
  expect(requestSignal?.aborted).toBe(true);
  expect(r.capabilities).toEqual([]);
  expect(r.steps).not.toContain("stop");
});

test("registers, runs afterRegister, records the capability, then readies without a capability report, registers the regain listener and readies again on a regain of its role, and claims the role last, at the session's first turn", async () => {
  const { host, steps, lines, capabilities, regain, firstTurn } = claimHost({
    overrides: {
      afterRegister: async (claim) => {
        steps.push(`afterRegister ${claim.claimToken}`);
      },
    },
  });

  const booted = await readyBoot(host);

  expect(steps).toEqual([
    "onFirstTurn",
    `claims/register ${JSON.stringify(registration)}`,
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

  // Another role's regain sends nothing; this claim's sends the one ready the boot built.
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
    expect(await bootLegionClaim(host)).toEqual({ kind: "stopped" });
    expect(steps).toEqual([
      "onFirstTurn",
      `claims/register ${JSON.stringify(registration)}`,
      "stop",
    ]);
    expect(lines).toEqual([`claims/register registration failed (${status}): Invalid boot token`]);
  });
}

test("a terminal 5xx register answer rejects, while a nonnetwork local error keeps its identity", async () => {
  const failed = claimHost({
    register: () => Response.json({ error: "register failed" }, { status: 500 }),
  });
  await expect(bootLegionClaim(failed.host)).rejects.toThrow(
    "POST /legion/v1/claims/register failed with 500: register failed"
  );
  expect(failed.steps).not.toContain("stop");
  expect(failed.lines).toEqual(["claims/register registration failed (500): register failed"]);
  const failure = new Error("local boot error");
  const local = claimHost({
    register: () => {
      throw failure;
    },
  });
  expect(await bootLegionClaim(local.host).catch((error: unknown) => error)).toBe(failure);
  expect(local.steps).not.toContain("stop");
  expect(local.lines).toEqual([]);
});

// The host stops while its boot's `claims/register` is on the wire, and the daemon refuses it (R24
// of dispatch://INFRA-3589): the refusal writes nothing on the host's log, a 4xx as a 5xx. The
// host's stop ends the agent itself.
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

// An outage (`@legion/contracts/http-status`: a 5xx, a 408 or a 429) is no answer about the
// registration or the ready. The daemon writes no 408 and no 429, so a proxy between the session
// and the daemon sends either; the stand-in answers each as the daemon client's caller sees it.
const OUTAGES = [408, 429, 500, 501, 503] as const;

for (const status of OUTAGES) {
  test(`R1 worker registration retries a proxy ${status} and preserves its request`, async () => {
    let registers = 0;
    const r = claimHost({
      register: () =>
        ++registers === 1
          ? new Response("proxy unavailable", { status })
          : Response.json(registered),
      overrides: { restart: { sleep: async () => {} } },
    });
    const boot = await readyBoot(r.host);
    r.firstTurn()?.();
    await boot.claimed;
    expect(registers).toBe(2);
    expect(r.steps.filter((step) => step.startsWith("claims/register"))).toEqual([
      `claims/register ${JSON.stringify(registration)}`,
      `claims/register ${JSON.stringify(registration)}`,
    ]);
    expect(r.steps).not.toContain("stop");
  });

  test(`a ${status} at claims/ready is sent again, and the boot goes on to the claim once ready answers`, async () => {
    let readies = 0;
    const { host, steps, firstTurn } = claimHost({
      ready: () =>
        ++readies === 1
          ? Response.json({ error: "ready failed" }, { status })
          : new Response(null, { status: 204 }),
    });
    const booted = await readyBoot(host);
    firstTurn()?.();
    await booted.claimed;
    expect(steps).toEqual([
      "onFirstTurn",
      `claims/register ${JSON.stringify(registration)}`,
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
  const booted = await readyBoot(host);

  firstTurn()?.();
  await booted.claimed;

  // The refusal now comes after ready, so the daemon may already have delivered this claim's
  // task: the relaunch re-sends a delivery that is pending and unconfirmed, the path a death
  // inside a turn already takes. The failure itself is the one it always was.
  expect(steps).toEqual([
    "onFirstTurn",
    `claims/register ${JSON.stringify(registration)}`,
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

/** The listener's 503 to a role claim whose takeover record did not store, as envoy-client's
 * `setRole` rejects with it after its own two tries. */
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
  const booted = await readyBoot(host);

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

test("control: a claim the listener refuses with any other status still stops the session at once, with no retry", async () => {
  const { host, steps, lines, firstTurn } = claimHost({
    overrides: {
      roleClaimRetryFirstDelayMs: 1,
      claimRole: async (role) => {
        steps.push(`claimRole ${role}`);
        throw new EnvoyApiError({
          method: "POST",
          url: "http://listener.test/v1/roles/set",
          status: 500,
          responseBody: JSON.stringify({ error: "envoy: the role claim failed" }),
        });
      },
    },
  });
  const booted = await readyBoot(host);

  firstTurn()?.();
  await booted.claimed;

  expect(steps.slice(-2)).toEqual([`claimRole ${claimToken}`, "stop"]);
  expect(lines).toEqual([
    `claim boot failed after claims/register registered ${claimToken}; exiting so the daemon launches it again: envoy: the role claim failed`,
  ]);
});

test("a worker stops when a conditional claim answers 500 for an unreadable role", async () => {
  jest.useFakeTimers();
  const started = performance.now();
  const paths: string[] = [];
  const abort = new AbortController();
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
      signal: abort.signal,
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
  const booted = await readyBoot(host);
  firstTurn()?.();
  // Give the fetch and response promise jobs time to settle before advancing the retry clock.
  for (let i = 0; i < 100 && !steps.includes("stop"); i++) {
    for (let j = 0; j < 12; j++) await Promise.resolve();
    jest.advanceTimersByTime(500);
  }
  const stopped = steps.includes("stop");
  abort.abort();
  await booted.claimed;
  if (!stopped) {
    expect(steps.filter((step) => step === `claimRole ${claimToken}`).length).toBeGreaterThan(1);
  }
  expect(stopped).toBe(true);
  expect(performance.now() - started).toBeLessThanOrEqual(35_000);
  expect(paths[0]).toBe("/v1/roles/set");
  expect(paths.length).toBeGreaterThanOrEqual(2);
  expect(paths.slice(1).every((path) => path === "/v1/roles/set-if-holder")).toBe(true);
  expect(steps.filter((step) => step === `claimRole ${claimToken}`)).toHaveLength(1);
  expect(steps.filter((step) => step === "stop")).toHaveLength(1);
  expect(lines.some((line) => line.includes("malformed role claim"))).toBe(true);
  expect(lines.some((line) => line.includes("was answered 503"))).toBe(false);
}, 45_000);

test("a host that stops while a 503 claim waits to be made again claims no more and stops nothing", async () => {
  const stopping = new AbortController();
  const firstClaim = Promise.withResolvers<void>();
  let claims = 0;
  const { host, steps, firstTurn } = claimHost({
    overrides: {
      // A wait no run of this test reaches: the abort ends it.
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
  const booted = await readyBoot(host);

  firstTurn()?.();
  await firstClaim.promise;
  stopping.abort();
  await booted.claimed;

  expect(claims).toBe(1);
  expect(steps).not.toContain("stop");
});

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

// The same helper makes a subscription again on a 503: the controller's watched workflow topics
// (`packages/pi-legion/src/controller-session.ts`), which an edge listener answers 503
// `repositories_unknown` while it cannot read the project's repositories. Each wait's line names
// what the listener answered and what is made again in the caller's own words, not a role claim's,
// and the waits double as a role claim's do.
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

/** The listener's 503 to a role claim with `body`, as envoy-client's `setRole` rejects with it. */
function claimAnswered503With(body: Record<string, string>): EnvoyApiError {
  return new EnvoyApiError({
    method: "POST",
    url: "http://listener.test/v1/roles/set",
    status: 503,
    responseBody: JSON.stringify(body),
  });
}

// The one claim 503 that is no claim holding nothing: the claim landed and stands, and only the
// handover of the session it replaces is not recorded. The listener names it by its code alone:
// the same text with no code, or with another code, reads as a claim 503 that wrote nothing. Each
// wait's log line hands the caller the 503 to tell them apart.
test("a claim 503 whose claim stands is told from one that wrote nothing, and each wait hands its 503 to the log", async () => {
  const handoverText =
    "the claim landed, but the handover record of the session it replaces did not store, so claim again";
  const handover = claimAnswered503With({ error: handoverText, code: "handover_unrecorded" });
  expect(claimStandsWithoutHandover(handover)).toBe(true);
  expect(claimStandsWithoutHandover(claimAnswered503())).toBe(false);
  // The code names its 503 by itself: the handover's text with no code, or with any other code,
  // is not this one.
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
  // The signal was registered at the registration, before this ready, so the host has it; the
  // boot stopped before it ever handed it a step, and a turn that starts now claims nothing.
  expect(steps).toContain("onFirstTurn");
  firstTurn()?.();
  expect(steps.some((step) => step.startsWith("claimRole"))).toBe(false);
  expect(booted).toEqual({ kind: "stopped" });
});

// The host stops while its boot's `claims/ready` is on the wire, and the daemon answers 503 (R24
// of dispatch://INFRA-3589): the boot sends no ready again, says nothing, and stops nothing; the
// host's stop ends the agent itself.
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
  expect(booted).toEqual({ kind: "stopped" });

  expect(steps.filter((step) => step.startsWith("claims/ready"))).toHaveLength(1);
  expect(steps).not.toContain("stop");
  expect(lines).toEqual([]);
});

// The heartbeat regains the role, and the host stops while the regain's `claims/ready` is on the
// wire; the daemon answers 503 (R24 of dispatch://INFRA-3589). The regain sends no ready again
// and writes nothing on the host's log: the host's stop ends the agent itself. The control is the
// same regain with no abort: its ready is sent again, and each failure is written. A regain never
// stops the agent, so neither run asks for `stop`.
test("a regain whose claims/ready fails after the host's signal aborted writes nothing on the host's log; the control with no abort writes each failure", async () => {
  const failingRegain = async (stops: boolean) => {
    const stopping = new AbortController();
    let readies = 0;
    const { host, steps, lines, regain } = claimHost({
      ready: () => {
        readies += 1;
        if (readies === 1) return new Response(null, { status: 204 });
        if (stops) stopping.abort();
        return Response.json(
          { error: "ready publication unavailable", code: "READY_UNAVAILABLE" },
          { status: 503 }
        );
      },
      overrides: { signal: stopping.signal },
    });
    const booted = await readyBoot(host);
    await regain()?.(claimToken, "reclaimed");
    // The stop ends the claim step. With no stop, the step waits for a first turn that no run
    // starts.
    if (stops) await booted.claimed;
    return { readies: steps.filter((step) => step.startsWith("claims/ready")), lines };
  };

  const stopped = await failingRegain(true);
  expect(stopped.readies).toHaveLength(2);
  expect(stopped.lines).toEqual([]);

  // The boot's ready, then the regain's three attempts, a second apart.
  const control = await failingRegain(false);
  expect(control.readies).toHaveLength(4);
  expect(control.lines).toHaveLength(4);
  expect(control.lines.at(-1)).toStartWith(
    `claims/ready after role ${claimToken} was reclaimed failed;`
  );
});

// The heartbeat regains the role, and the host stops while the regain's `claims/ready` is on the
// wire; the daemon answers it 204 (R24 of dispatch://INFRA-3589). That regain writes no line, and
// the next regain, which starts after the stop, sends no ready. The control is the same two
// regains with no stop: each sends its ready and writes its line.
test("a regain whose claims/ready answers after the host's signal aborted writes nothing, and a regain after the abort sends no ready; the control with no abort writes both lines", async () => {
  const twoRegains = async (stops: boolean) => {
    const stopping = new AbortController();
    let readies = 0;
    const { host, steps, lines, regain } = claimHost({
      ready: () => {
        readies += 1;
        // The boot's ready is the first; the first regain's ready is the second.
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

  const booted = await readyBoot(host);

  // Ready has answered and the regain listener is registered, and the role is still unclaimed.
  // Nothing but the signal can claim it here: this host's bound is ten minutes away, and a
  // regain of the role — the one other thing that runs between the boot and the first turn —
  // re-runs ready and claims nothing.
  expect(steps).toContain(`claims/ready ${readyBody()}`);
  expect(steps).toContain("onRoleRegained");
  await regain()?.(claimToken, "reclaimed");
  expect(steps.some((step) => step.startsWith("claimRole"))).toBe(false);

  firstTurn()?.();
  await booted.claimed;

  expect(steps.at(-1)).toBe(`claimRole ${claimToken}`);
});

test("a boot that gets no first turn claims at the bound", async () => {
  // The bound is the boot's own timer, so the row holds its clock: a millisecond short of the
  // bound the name is not taken, and at the bound it is, and the boot's record holds the delay it
  // armed and that the bound's timer began the claim.
  jest.useFakeTimers();
  try {
    const start = Date.now();
    const record: ClaimStep[] = [];
    const waiting = claimHost({
      overrides: { firstTurnBoundMs: 5, recordClaimStep: (step) => record.push(step) },
    });
    const booted = await readyBoot(waiting.host);
    expect(waiting.steps.some((step) => step.startsWith("claimRole"))).toBe(false);

    // Nothing fires the signal: this session was given no task and started no turn, and the bound
    // is what takes its name anyway, so the lane the listener kept for it is handed over. The
    // bound's timer asks for the name in the step it fires in.
    jest.advanceTimersByTime(4);
    expect(waiting.steps.some((step) => step.startsWith("claimRole"))).toBe(false);
    jest.advanceTimersByTime(1);
    expect(waiting.firstTurn()).toBeDefined();
    expect(waiting.steps).toEqual([
      "onFirstTurn",
      `claims/register ${JSON.stringify(registration)}`,
      "setCapability",
      `claims/ready ${readyBody()}`,
      "onRoleRegained",
      `claimRole ${claimToken}`,
    ]);
    // The held clock has not moved but for the row's 5 ms, so the record's moments are exact.
    expect(record).toEqual([
      { armed: start, boundMs: 5 },
      { claimedBy: "bound", at: start + 5 },
    ]);
    await booted.claimed;
  } finally {
    jest.useRealTimers();
  }
});

// The record a test in another process is to read (`claimStepRecord`): one JSON line a step, in
// the file `LEGION_CLAIM_RECORD_FILE` names, and no record at all where it names none. No host
// builds it from its environment at this head: this row stands in for the pi-legion reader that
// comes later, and builds the record from a literal environment.
test("the claim record file holds the bound armed and the first turn that took the name", async () => {
  expect(claimStepRecord({})).toBeUndefined();
  expect(claimStepRecord({ [CLAIM_RECORD_FILE]: "" })).toBeUndefined();

  const dir = await mkdtemp(path.join(tmpdir(), "legion-claim-record-"));
  const file = path.join(dir, "claim-steps.jsonl");
  // The steps are stamped on `Date.now()`, held here so each is read exactly.
  jest.useFakeTimers();
  try {
    const start = Date.now();
    const { host, firstTurn } = claimHost({
      overrides: { recordClaimStep: claimStepRecord({ [CLAIM_RECORD_FILE]: file }) },
    });
    const booted = await readyBoot(host);
    firstTurn()?.();
    await booted.claimed;

    const lines = (await readFile(file, "utf8")).split("\n").filter(Boolean);
    expect(lines.map((line): unknown => JSON.parse(line))).toEqual([
      { armed: start, boundMs: 600_000 },
      { claimedBy: "first-turn", at: start },
    ]);
  } finally {
    jest.useRealTimers();
    await rm(dir, { recursive: true, force: true });
  }
});

test("a first turn that started before the boot registered its signal is not lost, and the name is taken once ready has answered", async () => {
  // The host's first turn is already running when the boot registers its signal, so the host
  // reports it inside that very call rather than keeping one nobody will fire again. The claim
  // still waits for `claims/ready`, which is what the order below says.
  const { host, steps } = claimHost({
    overrides: {
      onFirstTurn: (claim) => {
        claim();
      },
    },
  });

  const booted = await readyBoot(host);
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
  // The daemon took the first ready and its answer was lost, so the boot retries it — and the
  // daemon's task reaches this session meanwhile. The signal is registered at the registration,
  // before the first ready, so that turn is heard; the name is taken the moment the retry
  // answers, rather than at the bound ten minutes away (INFRA-1573).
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

  // The name is taken the instant ready answers: the boot's own promise is already past the
  // claim step when it settles, which is the whole of the gap this closes.
  const booted = await readyBoot(host);
  await booted.claimed;

  expect(steps).toEqual([
    "onFirstTurn",
    `claims/register ${JSON.stringify(registration)}`,
    "setCapability",
    `claims/ready ${readyBody()}`,
    `claims/ready ${readyBody()}`,
    "onRoleRegained",
    `claimRole ${claimToken}`,
  ]);
});

test("two first-turn signals claim once", async () => {
  const { host, steps, firstTurn } = claimHost({});
  const booted = await readyBoot(host);

  firstTurn()?.();
  firstTurn()?.();
  await booted.claimed;
  firstTurn()?.();
  await booted.claimed;

  expect(steps.filter((step) => step.startsWith("claimRole"))).toEqual([`claimRole ${claimToken}`]);
});

// Contract entry 20261125170509: the registration names the session this one replaces, the claim's session the
// daemon forgot, and the role claim carries it, so the listener hands that session's unread
// messages here. A claim the listener answered 503 is made again naming it again.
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
  const booted = await readyBoot(host);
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
  const booted = await readyBoot(host);
  firstTurn()?.();
  await booted.claimed;

  expect(claims).toEqual([[claimToken, undefined]]);
});

/** The log the bound's reader warns to, with the warnings it was given. */
function boundLog(): { readonly warn: (message: string) => void; readonly warnings: string[] } {
  const warnings: string[] = [];
  return { warn: (message) => warnings.push(message), warnings };
}

test("the bound is 30 seconds, moved by one variable, which honours 0 and warns once on anything else", () => {
  expect(DEFAULT_CLAIM_FIRST_TURN_BOUND_MS).toBe(30_000);

  const read = boundLog();
  expect(claimFirstTurnBoundMs({}, read)).toBe(DEFAULT_CLAIM_FIRST_TURN_BOUND_MS);
  expect(claimFirstTurnBoundMs({ LEGION_CLAIM_FIRST_TURN_BOUND_MS: "250" }, read)).toBe(250);
  // 0 is a value the reader honours: the name is taken as soon as ready has answered.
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

test("R1 wait records use launch identity before register and accepted identity for both ready paths", async () => {
  const records: Record<string, unknown>[] = [];
  const logging = spyOn(console, "error").mockImplementation((line: unknown) => {
    if (typeof line === "string" && line.startsWith("{")) records.push(JSON.parse(line));
  });
  const stop = new AbortController();
  let registers = 0;
  let readies = 0;
  let clock = 0;
  const r = claimHost({
    register: () =>
      ++registers === 1
        ? new Response("proxy unavailable", { status: 503 })
        : Response.json(registered),
    ready: () =>
      ++readies % 2 === 1
        ? new Response("proxy unavailable", { status: 503 })
        : new Response(null, { status: 204 }),
    overrides: {
      signal: stop.signal,
      restart: {
        identity: {
          claimToken,
          sessionId: "stale-caller-session",
          generation: Number(registered.generation),
        },
        now: () => clock,
        sleep: async (ms) => {
          clock += ms;
        },
      },
    },
  });
  try {
    const boot = await readyBoot(r.host);
    r.firstTurn()?.();
    await boot.claimed;
    await r.regain()?.(claimToken, "reregistered");
    expect(
      records.filter((record) => record.phase === "start").map((record) => record.operation)
    ).toEqual(["claims/register", "claims/ready", "claims/ready after role regain"]);
    expect(records).toHaveLength(6);
    for (const record of records) {
      expect(record).toMatchObject({
        claimToken,
        sessionId: registration.sessionId,
        generation: Number(registered.generation),
      });
    }
  } finally {
    stop.abort();
    logging.mockRestore();
  }
});
