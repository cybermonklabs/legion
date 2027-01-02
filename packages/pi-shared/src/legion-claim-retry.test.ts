import { afterEach, expect, jest, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { messageFor } from "@legion/envoy-client/errors";
import { NoRelaySubjectError } from "@legion/envoy-client/relay-registration";
import {
  createEnvoyClient,
  EnvoyApiError,
  EnvoyCredentialError,
  EnvoyUnansweredError,
  EnvoyUnreachedError,
  type RoleClaimRetryState,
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

function claimAnsweredStreamRefused(): EnvoyApiError {
  const { response } = JSON.parse(
    readFileSync(
      path.resolve(
        import.meta.dir,
        "../../daemon/internal/notify/testdata/publish/409-stream-refused.json"
      ),
      "utf8"
    )
  ) as { response: { status: number; body: string } };
  return new EnvoyApiError({
    method: "POST",
    url: "http://listener.test/v1/roles/set",
    status: response.status,
    responseBody: response.body,
  });
}

test("a claim whose write the message bus stream refused (409) is claimed again on the 503's growing wait, and the session is not stopped", async () => {
  let refused = 0;
  const { host, steps, lines, firstTurn } = claimHost({
    overrides: {
      roleClaimRetryFirstDelayMs: 1,
      claimRole: async (role) => {
        steps.push(`claimRole ${role}`);
        if (refused < 2) {
          refused++;
          throw claimAnsweredStreamRefused();
        }
      },
    },
  });
  const booted = await bootLegionClaim(host);

  firstTurn()?.();
  await booted.claimed;

  expect(steps).not.toContain("stop");
  expect(steps.filter((step) => step === `claimRole ${claimToken}`)).toHaveLength(3);
  expect(lines.map((line) => line.replace(/: .*$/, ""))).toEqual([
    `claim of Envoy role ${claimToken} was answered 409 at attempt 1; claiming it again in 1 ms`,
    `claim of Envoy role ${claimToken} was answered 409 at attempt 2; claiming it again in 2 ms`,
  ]);
  for (const line of lines) expect(line).toContain("invalid operation on sealed stream");
});

test("control: a 409 carrying the stream's refusal words with no code still stops the session at once", async () => {
  let claims = 0;
  const { host, steps, lines, firstTurn } = claimHost({
    overrides: {
      roleClaimRetryFirstDelayMs: 1,
      claimRole: async (role) => {
        steps.push(`claimRole ${role}`);
        claims++;
        if (claims > 1) return;
        throw new EnvoyApiError({
          method: "POST",
          url: "http://listener.test/v1/roles/set",
          status: 409,
          responseBody: JSON.stringify({
            error:
              "envoy: the message bus stream refused the message, and refuses it however often it is sent: nats: invalid operation on sealed stream",
          }),
        });
      },
    },
  });
  const booted = await bootLegionClaim(host);

  firstTurn()?.();
  await booted.claimed;

  expect(steps.slice(-2)).toEqual([`claimRole ${claimToken}`, "stop"]);
  expect(lines).toHaveLength(1);
  expect(claims).toBe(1);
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
  [
    "a refused connection that carries its cause",
    async () =>
      new EnvoyUnreachedError("the listener was not reached", { cause: refusedConnection() }),
  ],
  [
    "a request that timed out and carries its cause",
    async () =>
      new EnvoyUnansweredError("the listener did not answer", { cause: timedOutRequest() }),
  ],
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
  expect(run.failures).toHaveLength(2);
  expect(run.failures[1]).toHaveProperty("notSent", true);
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
