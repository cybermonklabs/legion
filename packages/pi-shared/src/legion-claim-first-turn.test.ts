import { afterEach, expect, jest, test } from "bun:test";
import {
  claimAnswered503,
  claimHost,
  claimToken,
  daemonFixture,
  readyBody,
  registered,
  registration,
  settledOnFakeClock,
} from "../test/legion-claim-host";
import { claimFirstTurnBoundMs, DEFAULT_CLAIM_FIRST_TURN_BOUND_MS } from "./claim-first-turn-bound";
import { bootLegionClaim, type ClaimStep } from "./legion-claim-core";

afterEach(() => {
  jest.useRealTimers();
}, 210_000);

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
