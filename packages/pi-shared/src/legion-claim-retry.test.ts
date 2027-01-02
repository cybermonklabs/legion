import { afterEach, expect, jest, test } from "bun:test";
import { messageFor } from "@legion/envoy-client/errors";
import { RoleUnansweredError } from "@legion/envoy-client/host/native-registry";
import {
  EnvoyApiError,
  EnvoyCredentialError,
  EnvoyUnansweredError,
  EnvoyUnreachedError,
} from "@legion/envoy-client/transport";
import { turnsUntil } from "@legion/test-fixtures/fake-clock";
import { settled } from "@legion/test-fixtures/wait";
import { claimAnswered503, claimHost, claimToken } from "../test/legion-claim-host";
import {
  bootLegionClaim,
  claimRoleAgainOnBusy,
  claimStandsWithoutHandover,
  roleClaimWords,
} from "./legion-claim-core";
import type { RoleClaimRetry } from "./role-claim-bridge";

afterEach(() => {
  jest.useRealTimers();
});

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
const DID_NOT_LAND: readonly (readonly [string, () => Error])[] = [
  ["no answer of Envoy about the role", () => new RoleUnansweredError(claimToken)],
  ["a registration answered 503", () => claimAnswered503()],
  [
    "a refused connection that carries its cause",
    () => new EnvoyUnreachedError("the listener was not reached", { cause: refusedConnection() }),
  ],
  [
    "a request that timed out and carries its cause",
    () => new EnvoyUnansweredError("the listener did not answer", { cause: timedOutRequest() }),
  ],
];

for (const [cause, failureOf] of DID_NOT_LAND) {
  test(`a claim that met ${cause}, itself or as the cause of its failure, is made again after 1, 2, 4, 8, 16 and then 30 s, each failed try on one line with its reason`, async () => {
    jest.useFakeTimers();
    const failure = failureOf();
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

test("a claim is made outright once, and each later try asks only for a role that no other session took", async () => {
  const retries: RoleClaimRetry[] = [];
  const refused = new Error(`role ${claimToken} is held by session ses_other`);
  await expect(
    claimRoleAgainOnBusy(
      async (retry) => {
        retries.push(retry);
        if (retries.length < 3) throw new RoleUnansweredError(claimToken);
        throw refused;
      },
      roleClaimWords(claimToken),
      { log: () => undefined, firstDelayMs: 1 }
    )
  ).rejects.toBe(refused);
  expect(retries).toEqual([{ conditioned: false }, { conditioned: true }, { conditioned: true }]);
});

const brokerRefusal = new Error("the secrets broker refused this session");
for (const [where, refused] of [
  [
    "beside a pi-envoy that names the failure as an unanswered request",
    new EnvoyUnansweredError(messageFor(brokerRefusal), { cause: brokerRefusal }),
  ],
  [
    "where that refusal is the cause of a connection failure",
    new EnvoyUnreachedError("the listener was not reached", {
      cause: new EnvoyCredentialError(messageFor(brokerRefusal), { cause: brokerRefusal }),
    }),
  ],
] as const) {
  test(`a claim whose credential the broker refuses ends at its first try ${where}`, async () => {
    let tries = 0;
    await claimRoleAgainOnBusy(
      async () => {
        if (++tries === 1) throw refused;
      },
      roleClaimWords(claimToken),
      { log: () => {}, firstDelayMs: 1 }
    ).catch((error: unknown) => expect(error).toBe(refused));
    expect(tries).toBe(1);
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
