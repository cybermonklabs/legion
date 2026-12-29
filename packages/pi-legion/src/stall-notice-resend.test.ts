import { expect, test } from "bun:test";
import { generateKeyPairSync } from "node:crypto";
import { writeFileSync } from "node:fs";
import path from "node:path";
import { bearerCredential, type RequestCredential } from "@legion/envoy-client/bearer";
import { brokerCredential, forgetBrokerClients } from "@legion/envoy-client/broker-credential";
import {
  createEnvoyClient,
  EnvoyApiError,
  type PublishInput,
} from "@legion/envoy-client/transport";
import { turn } from "@legion/test-fixtures/fake-clock";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { until } from "@legion/test-fixtures/wait";
import { brokerStandIns } from "../../envoy-client/src/__tests__/broker-stand-ins";
import {
  claimOf,
  evidenceOf,
  listenerAnswered,
  MINUTE,
  observerWith,
  SECOND,
  START,
  senderRateLimited,
  type TellerRig,
  tellerRig,
} from "../test/stall-fixtures";
import { createStallPublisher } from "./stall-evidence";

const brokerFixtures = brokerStandIns("stall-notice-resend-");

const UNREACHABLE = "Unable to connect. Is the computer able to access the url?";
const BROKER_DOWN = "the secrets broker cannot be reached; try again in a minute";
const CAPPED = "legion: the stall notice is not sent again, because its re-sends reached their cap";

function byHandRig(options: Parameters<typeof tellerRig>[0] = {}): TellerRig {
  return tellerRig({ sleep: "by-hand", ...options });
}

test("a notice whose claim ends or changes before a re-send is not re-sent under the old claim", async () => {
  for (const { claim, warning } of [
    { claim: undefined, warning: "legion: this session's claim ended before its owner was told" },
    {
      claim: claimOf({ issue: "INFRA-1275" }),
      warning: "legion: this session's claim changed before its owner was told",
    },
  ]) {
    const rig = byHandRig();
    rig.nextAnswers.push(listenerAnswered(503, { error: BROKER_DOWN }));
    expect(await rig.teller.tellOverdue(evidenceOf())).toEqual({
      evidenceWritten: true,
      ownerTold: false,
    });
    await turn();
    expect(rig.waits).toEqual([1_000]);
    rig.claim = claim;
    rig.endWait(0);
    await turn();

    expect(rig.published).toHaveLength(1);
    expect(rig.waits).toHaveLength(1);
    expect(rig.warnings).toContainEqual({
      message: warning,
      context: expect.objectContaining({ key: "legion-stall:toolu_stuck", attempts: 1 }),
    });
  }
});

test("a publish no rule decides is sent again under its one key until the listener stores it", async () => {
  const rig = byHandRig();
  rig.nextAnswers.push(
    listenerAnswered(504, {
      error: "no forward the stream stored for the holder",
      reason: "delivery_failed",
    }),
    new DOMException("The operation timed out.", "TimeoutError")
  );
  expect(await rig.teller.tellOverdue(evidenceOf())).toEqual({
    evidenceWritten: true,
    ownerTold: false,
  });
  expect(rig.published).toHaveLength(1);
  await turn();
  expect(rig.waits).toEqual([1_000]);

  rig.endWait(0);
  await turn();
  expect(rig.published).toHaveLength(2);
  expect(rig.waits).toEqual([1_000, 2_000]);

  rig.endWait(1);
  await turn();
  expect(rig.published).toHaveLength(3);
  expect(rig.waits).toHaveLength(2);
  expect(rig.published[1]).toEqual(rig.published[0] as PublishInput);
  expect(rig.published[2]).toEqual(rig.published[0] as PublishInput);
  expect(rig.published[0]?.idempotencyKey).toBe("legion-stall:toolu_stuck");
  const failed = rig.warnings.filter(
    (line) => line.message === "legion: the stall notice was not stored, so it is sent again"
  );
  expect(failed.map((line) => line.context?.attempt)).toEqual([1, 2]);
  expect(failed[0]?.context?.error).toContain("no forward the stream stored for the holder");
  expect(failed[1]?.context?.error).toContain("timed out");
  expect(rig.infos).toEqual([
    {
      message: "legion: the owner was told late about this session's stuck tool call",
      context: expect.objectContaining({
        attempt: 3,
        toolCallId: "toolu_stuck",
        topic: "notifications.role.legion-legion-infra-1274-architect",
      }),
    },
  ]);
});

test("a 4xx refusal is final, and only a failure no rule decides is sent again", async () => {
  for (const body of [
    { status: 400, error: "payload must be a JSON string" },
    { status: 403, error: "this session's capability does not reach that topic" },
    { status: 404, error: "no session holds the role", reason: "unclaimed" },
    {
      status: 404,
      error: "role legion-legion-infra-1274-architect holder ses_former lapsed; claim retained",
      reason: "holder_lapsed",
      holder: "ses_former",
      holder_state: "gone",
    },
    {
      status: 404,
      error: "role legion-legion-infra-1274-architect holder ses_former lapsed; claim retained",
      reason: "holder_lapsed",
      holder: "ses_former",
      holder_state: "unresponsive",
    },
    { status: 413, error: "the message is larger than the listener takes" },
    {
      status: 409,
      error:
        "envoy: the message bus stream refused the message, and refuses it however often it is " +
        "sent: nats: API error: code=400 err_code=10054 description=message size exceeds maximum allowed",
    },
  ]) {
    const rig = byHandRig();
    rig.nextAnswers.push(listenerAnswered(body.status, body));
    expect(await rig.teller.tellOverdue(evidenceOf())).toEqual({
      evidenceWritten: true,
      ownerTold: false,
    });
    await turn();
    expect(rig.published).toHaveLength(1);
    expect(rig.waits).toEqual([]);
    expect(rig.warnings).toContainEqual({
      message: "legion: the owner was not told about this session's stuck tool call",
      context: expect.objectContaining({ attempt: 1, error: expect.stringContaining(body.error) }),
    });
  }

  for (const failure of [
    listenerAnswered(500, { error: "internal error" }),
    listenerAnswered(503, { error: BROKER_DOWN }),
    listenerAnswered(504, { error: "no forward the stream stored", reason: "delivery_failed" }),
    listenerAnswered(408, { error: "request timeout" }),
    listenerAnswered(429, { error: "too many access tokens checked from this address" }),
    new DOMException("The operation timed out.", "TimeoutError"),
    new Error(UNREACHABLE),
    new Error('listener returned 404 Not Found: {"reason":"unclaimed"}'),
  ]) {
    const rig = byHandRig();
    rig.nextAnswers.push(failure);
    await rig.teller.tellOverdue(evidenceOf());
    await turn();
    expect(rig.waits).toEqual([1_000]);
    rig.endWait(0);
    await turn();
    expect(rig.published).toHaveLength(2);
    expect(rig.waits).toHaveLength(1);
  }
});

test("a second telling of a call whose notice is being sent again starts no second run", async () => {
  const rig = byHandRig();
  rig.nextAnswers.push(
    ...Array.from({ length: 8 }, () => listenerAnswered(503, { error: BROKER_DOWN }))
  );
  await rig.teller.tellOverdue(evidenceOf());
  await turn();
  expect(rig.waits).toHaveLength(1);

  expect(await rig.teller.tellOverdue(evidenceOf())).toEqual({
    evidenceWritten: true,
    ownerTold: false,
  });
  await turn();
  expect(rig.published).toHaveLength(1);
  expect(rig.waits).toHaveLength(1);
  expect(rig.entries).toHaveLength(1);

  for (let wait = 0; wait < 8; wait += 1) {
    rig.endWait(wait);
    await turn();
  }
  expect(rig.waits).toEqual([1_000, 2_000, 4_000, 8_000, 16_000, 32_000, 60_000, 60_000]);
  expect(rig.published).toHaveLength(9);
  expect(rig.published.map((notice) => notice.idempotencyKey)).toEqual(
    Array.from({ length: 9 }, () => "legion-stall:toolu_stuck")
  );
  expect(rig.infos).toHaveLength(1);

  await rig.teller.tellOverdue(evidenceOf());
  await turn();
  expect(rig.published).toHaveLength(9);
  expect(rig.waits).toHaveLength(8);
});

test("a notice the listener keeps failing is sent again for four minutes at most, then given up with one warning", async () => {
  const capMessage =
    "legion: the stall notice is not sent again, because its re-sends reached their cap";
  let clock = START;
  const rig = byHandRig({ now: () => clock });
  rig.nextAnswers.push(
    ...Array.from({ length: 20 }, () => listenerAnswered(503, { error: BROKER_DOWN }))
  );
  await rig.teller.tellOverdue(evidenceOf());
  await turn();
  for (let wait = 0; wait < 20; wait += 1) {
    const next = rig.waits[wait];
    if (next === undefined) break;
    clock += next;
    rig.endWait(wait);
    await turn();
  }
  expect(rig.waits).toEqual([1_000, 2_000, 4_000, 8_000, 16_000, 32_000, 60_000, 60_000]);
  expect(rig.published).toHaveLength(9);
  expect(rig.warnings.filter((line) => line.message === capMessage)).toEqual([
    {
      message: capMessage,
      context: expect.objectContaining({
        key: "legion-stall:toolu_stuck",
        attempts: 9,
        sentForMs: 183_000,
        capMs: 4 * MINUTE,
        error: expect.stringContaining(BROKER_DOWN),
      }),
    },
  ]);
  expect(
    rig.warnings
      .filter(
        (line) => line.message === "legion: the stall notice was not stored, so it is sent again"
      )
      .map((line) => line.context?.attempt)
  ).toEqual([1, 2, 3, 4, 5, 6, 7, 8]);
  expect(rig.infos).toEqual([]);

  await turn();
  expect(rig.published).toHaveLength(9);
  expect(rig.waits).toHaveLength(8);
});

test("a re-send whose wait ends past four minutes is not made, whatever the wait was set for", async () => {
  const capMessage =
    "legion: the stall notice is not sent again, because its re-sends reached their cap";
  for (const late of [false, true]) {
    let clock = START;
    const rig = byHandRig({ now: () => clock });
    rig.nextAnswers.push(listenerAnswered(503, { error: BROKER_DOWN }));
    await rig.teller.tellOverdue(evidenceOf());
    await turn();
    expect(rig.waits).toEqual([1_000]);

    clock += late ? 4 * MINUTE + 1 : 1_000;
    rig.endWait(0);
    await turn();
    expect(rig.published).toHaveLength(late ? 1 : 2);
    expect(rig.warnings.filter((line) => line.message === capMessage)).toHaveLength(late ? 1 : 0);
  }

  const seconds = [2, 3, 5, 7, 11];
  let now = START;
  const limited = byHandRig({ now: () => now });
  limited.nextAnswers.push(...seconds.map(senderRateLimited));
  await limited.teller.tellOverdue(evidenceOf());
  await turn();
  for (let wait = 0; wait < 4; wait += 1) {
    const next = limited.waits[wait];
    if (next === undefined) break;
    now += next;
    limited.endWait(wait);
    await turn();
  }
  now += 4 * MINUTE + 1;
  limited.endWait(4);
  await turn();
  expect(limited.warnings.filter((line) => line.message === capMessage)).toEqual([
    { message: capMessage, context: expect.objectContaining({ attempts: 5 }) },
  ]);
  expect(limited.published).toHaveLength(5);
  expect(limited.waits.map((ms) => ms / SECOND)).toEqual(seconds);
  const longWaitRig = byHandRig({ now: () => START });
  longWaitRig.nextAnswers.push(
    new EnvoyApiError(
      {
        method: "POST",
        url: "http://listener.test/v1/messages/publish",
        status: 429,
        responseBody: JSON.stringify({
          error: "too many access tokens checked from this address",
        }),
      },
      { retryAfterHeader: "250" }
    )
  );
  await longWaitRig.teller.tellOverdue(evidenceOf());
  await turn();
  expect(longWaitRig.published).toHaveLength(1);
  expect(longWaitRig.waits).toEqual([]);
  expect(longWaitRig.warnings.filter((line) => line.message === capMessage)).toHaveLength(1);
  await turn();
  expect(limited.published).toHaveLength(5);
  expect(limited.waits).toHaveLength(5);
});

test("a re-send that tells the owner after a failure no rule decides corrects the teller's record", async () => {
  const rig = byHandRig();
  rig.nextAnswers.push(listenerAnswered(503, { error: BROKER_DOWN }));
  expect(await rig.teller.tellOverdue(evidenceOf())).toEqual({
    evidenceWritten: true,
    ownerTold: false,
  });
  await turn();
  expect(rig.waits).toEqual([1_000]);

  rig.endWait(0);
  await turn();
  expect(rig.published).toHaveLength(2);
  expect(await rig.teller.tellOverdue(evidenceOf())).toEqual({
    evidenceWritten: true,
    ownerTold: true,
  });
  expect(rig.published).toHaveLength(2);
  expect(rig.infos).toEqual([
    {
      message: "legion: the owner was told late about this session's stuck tool call",
      context: expect.objectContaining({ attempt: 2, toolCallId: "toolu_stuck" }),
    },
  ]);
});

test("a stall notice rate limited 4 times is sent again under its key and stored on the fifth send", async () => {
  const rig = tellerRig();
  const seconds = [2, 3, 5, 7];
  rig.nextAnswers.push(...seconds.map(senderRateLimited));
  expect(await rig.teller.tellOverdue(evidenceOf())).toEqual({
    evidenceWritten: true,
    ownerTold: false,
  });
  await turn();

  expect(rig.published).toHaveLength(5);
  for (const input of rig.published) expect(input).toEqual(rig.published[0] as PublishInput);
  expect(rig.published[0]?.idempotencyKey).toBe("legion-stall:toolu_stuck");
  expect(rig.waits.map((ms) => ms / SECOND)).toEqual(seconds);
  expect(
    rig.warnings
      .filter((line) => line.message.includes("the wait the listener named"))
      .map((line) => [line.context?.sends, line.context?.retryAfterSeconds])
  ).toEqual([
    [1, 2],
    [2, 3],
    [3, 5],
    [4, 7],
  ]);
  expect(rig.warnings.at(-1)).toEqual({
    message: expect.stringContaining("its owner was told"),
    context: expect.objectContaining({ sends: 5 }),
  });
  expect(await rig.teller.tellOverdue(evidenceOf())).toEqual({
    evidenceWritten: true,
    ownerTold: true,
  });
  await turn();
  expect(rig.published).toHaveLength(5);
  expect(rig.waits).toHaveLength(4);
});

test("a notice refused for the send rate with a 503 among the refusals keeps its one key and named waits, and is stored after them", async () => {
  const rig = tellerRig();
  const seconds = [2, 3, 5, 7];
  rig.nextAnswers.push(
    listenerAnswered(503, { error: BROKER_DOWN }),
    ...seconds.map(senderRateLimited)
  );
  expect(await rig.teller.tellOverdue(evidenceOf())).toEqual({
    evidenceWritten: true,
    ownerTold: false,
  });
  await turn();

  expect(rig.published).toHaveLength(6);
  for (const input of rig.published) expect(input).toEqual(rig.published[0] as PublishInput);
  expect(rig.published[0]?.idempotencyKey).toBe("legion-stall:toolu_stuck");
  expect(rig.waits.map((ms) => ms / SECOND)).toEqual([1, ...seconds]);
  expect(
    rig.warnings
      .filter((line) => line.message.includes("the wait the listener named"))
      .map((line) => line.context?.sends)
  ).toEqual([2, 3, 4, 5]);
  expect(rig.warnings.at(-1)).toEqual({
    message: expect.stringContaining("its owner was told"),
    context: expect.objectContaining({ sends: 6 }),
  });
  expect(await rig.teller.tellOverdue(evidenceOf())).toEqual({
    evidenceWritten: true,
    ownerTold: true,
  });
});

test("a notice with any HTTP 429 is sent again after its named wait and then stored", async () => {
  const httpDate = new Date(START + 12 * SECOND).toUTCString();
  for (const scenario of [
    {
      name: "token-check 429 with delay-seconds header",
      response: () =>
        Response.json(
          { error: "too many access tokens checked from this address" },
          { status: 429, headers: { "Retry-After": "5" } }
        ),
      wantWaitMs: 5 * SECOND,
    },
    {
      name: "other 429 with missing header uses backoff",
      response: () =>
        Response.json({ error: "too many requests", reason: "rate_limited" }, { status: 429 }),
      wantWaitMs: 1 * SECOND,
    },
    {
      name: "other 429 with HTTP-date header",
      response: () =>
        Response.json(
          { error: "too many requests" },
          { status: 429, headers: { "Retry-After": httpDate } }
        ),
      wantWaitMs: 12 * SECOND,
    },
    {
      name: "body-only sender_rate_limited stays compatible",
      response: () =>
        Response.json(
          { error: "rate limited", reason: "sender_rate_limited", retry_after_seconds: 3 },
          { status: 429 }
        ),
      wantWaitMs: 3 * SECOND,
    },
    {
      name: "sender_rate_limited honors longer HTTP Retry-After header",
      response: () =>
        Response.json(
          { error: "rate limited", reason: "sender_rate_limited", retry_after_seconds: 2 },
          { status: 429, headers: { "Retry-After": "10" } }
        ),
      wantWaitMs: 10 * SECOND,
    },
    {
      name: "cut 429 body with usable Retry-After header",
      response: () => unreadableResponse(429, { "Retry-After": "7" }),
      wantWaitMs: 7 * SECOND,
    },
  ]) {
    let clock = START;
    const requests: { readonly topic: string; readonly idempotency_key: string }[] = [];
    const rig = byHandRig({
      now: () => clock,
      publisher: async (beforeSend) =>
        createEnvoyClient({
          baseUrl: "http://listener.test",
          retry: false,
          fetch: async (_input, init) => {
            beforeSend();
            const req = JSON.parse(String(init?.body)) as (typeof requests)[number];
            requests.push(req);
            if (requests.length === 1) return scenario.response();
            return Response.json(storedAnswer(req.topic));
          },
        }).publish,
    });
    expect(await rig.teller.tellOverdue(evidenceOf()), scenario.name).toEqual({
      evidenceWritten: true,
      ownerTold: false,
    });
    await turn();
    expect(requests, scenario.name).toHaveLength(1);
    expect(rig.waits, scenario.name).toEqual([scenario.wantWaitMs]);

    clock += scenario.wantWaitMs;
    rig.endWait(0);
    await turn();
    expect(requests, scenario.name).toHaveLength(2);
    expect(requests[1], scenario.name).toEqual(requests[0]);
    expect(await rig.teller.tellOverdue(evidenceOf()), scenario.name).toEqual({
      evidenceWritten: true,
      ownerTold: true,
    });
  }

  {
    const requests: unknown[] = [];
    const rig = byHandRig({
      now: () => START,
      publisher: async (beforeSend) =>
        createEnvoyClient({
          baseUrl: "http://listener.test",
          retry: false,
          fetch: async (_input, init) => {
            beforeSend();
            requests.push(JSON.parse(String(init?.body)));
            return Response.json(
              { error: "too many access tokens checked from this address" },
              { status: 429, headers: { "Retry-After": "250" } }
            );
          },
        }).publish,
    });
    await rig.teller.tellOverdue(evidenceOf());
    await turn();
    expect(requests).toHaveLength(1);
    expect(rig.waits).toEqual([]);
    expect(rig.warnings.map((w) => w.message)).toContain(
      "legion: the stall notice is not sent again, because its re-sends reached their cap"
    );
  }

  {
    let open = true;
    let clock = START;
    const requests: unknown[] = [];
    const rig = byHandRig({
      now: () => clock,
      publisher: async (beforeSend) =>
        createEnvoyClient({
          baseUrl: "http://listener.test",
          retry: false,
          fetch: async (_input, init) => {
            beforeSend();
            requests.push(JSON.parse(String(init?.body)));
            return Response.json(
              { error: "too many access tokens checked from this address" },
              { status: 429, headers: { "Retry-After": "5" } }
            );
          },
        }).publish,
    });
    await rig.teller.tellOverdue(evidenceOf(), () => open);
    await turn();
    expect(rig.waits).toEqual([5 * SECOND]);
    open = false;
    clock += 5 * SECOND;
    rig.endWait(0);
    await turn();
    expect(requests).toHaveLength(1);
    expect(rig.infos.map((i) => i.message)).toContain(
      "legion: the stall notice is not sent again, because its tool call has ended"
    );
  }
});

test("an unread refusal body does not finish a stall notice", async () => {
  for (const status of [404, 429, 409]) {
    for (const unread of [true, false]) {
      const requests: { readonly topic: string; readonly idempotency_key: string }[] = [];
      const rig = byHandRig({
        publisher: async (beforeSend) =>
          createEnvoyClient({
            baseUrl: "http://listener.test",
            retry: false,
            fetch: async (_input, init) => {
              beforeSend();
              const request = JSON.parse(String(init?.body)) as (typeof requests)[number];
              requests.push(request);
              if (requests.length > 1) return Response.json(storedAnswer(request.topic));
              if (!unread) {
                return Response.json(
                  {
                    error: "the notice was refused",
                    ...(status === 409 ? { code: "stream_refused" } : {}),
                  },
                  { status }
                );
              }
              return unreadableResponse(status);
            },
          }).publish,
      });
      expect(await rig.teller.tellOverdue(evidenceOf())).toEqual({
        evidenceWritten: true,
        ownerTold: false,
      });
      expect(requests).toHaveLength(1);
      const shouldRetry = unread || status === 429;
      expect({ status, waits: rig.waits }).toEqual({
        status,
        waits: shouldRetry ? [1_000] : [],
      });
      if (!shouldRetry) {
        expect(rig.warnings.map((line) => line.message)).toContain(
          "legion: the owner was not told about this session's stuck tool call"
        );
        continue;
      }
      rig.endWait(0);
      await until(`the accepted notice after the unread ${status} body`, () =>
        rig.infos.some((line) => line.message.includes("the owner was told late"))
      );
      expect(requests).toHaveLength(2);
      expect(requests[1]).toEqual(requests[0]);
      expect(rig.waits).toHaveLength(1);
      expect(await rig.teller.tellOverdue(evidenceOf())).toEqual({
        evidenceWritten: true,
        ownerTold: true,
      });
      expect(requests).toHaveLength(2);
    }
  }
});

test("a credential wait cannot start an expired or obsolete notice request", async () => {
  const rows = [
    {
      passMs: 4 * MINUTE + 1,
      open: true,
      claim: claimOf(),
      stop: "legion: the stall notice is not sent again, because its re-sends reached their cap",
      level: "warnings",
    },
    {
      passMs: 0,
      open: false,
      claim: claimOf(),
      stop: "legion: the stall notice is not sent again, because its tool call has ended",
      level: "infos",
    },
    {
      passMs: 0,
      open: true,
      claim: undefined,
      stop: "legion: this session's claim ended before its owner was told",
      level: "warnings",
    },
    {
      passMs: 0,
      open: true,
      claim: claimOf({ issue: "INFRA-1275" }),
      stop: "legion: this session's claim changed before its owner was told",
      level: "warnings",
    },
  ] as const;
  const stops: readonly string[] = rows.map((each) => each.stop);
  for (const row of rows) {
    let clock = START;
    let open = true;
    const requests: { readonly topic: string }[] = [];
    const asked = Promise.withResolvers<void>();
    const ready = Promise.withResolvers<Readonly<Record<string, string>>>();
    const credential: RequestCredential = {
      scheme: "DPoP",
      headers: () => {
        asked.resolve();
        return ready.promise;
      },
      secret: () => "live-token",
    };
    const rig = byHandRig({
      now: () => clock,
      publisher: async (beforeSend?: () => void) =>
        createEnvoyClient({
          baseUrl: "http://listener.test",
          credential,
          retry: false,
          fetch: async (_input, init) => {
            beforeSend?.();
            const request = JSON.parse(String(init?.body)) as { readonly topic: string };
            requests.push(request);
            return Response.json(storedAnswer(request.topic));
          },
        }).publish,
    });
    const telling = rig.teller.tellOverdue(evidenceOf(), () => open);
    await asked.promise;
    clock += row.passMs;
    open = row.open;
    rig.claim = row.claim;
    ready.resolve({ Authorization: "DPoP live-token", DPoP: "proof" });
    const told = await telling;

    expect(requests).toEqual([]);
    expect(told).toEqual({ evidenceWritten: true, ownerTold: false });
    await turn();
    expect(rig.waits).toEqual([]);
    const said = [...rig.warnings, ...rig.infos].map((line) => line.message);
    expect(said.filter((message) => stops.includes(message))).toEqual([row.stop]);
    expect(rig[row.level].map((line) => line.message)).toContain(row.stop);
  }
});

test("the production notice client checks its guard after credential acquisition", async () => {
  const events: string[] = [];
  let blockSend = false;
  let fetchCalls = 0;
  const credential: RequestCredential = {
    scheme: "DPoP",
    headers: async () => {
      events.push("credential");
      return { Authorization: "DPoP tok-1", DPoP: "proof-1" };
    },
    secret: () => "tok-1",
  };
  const factory = createStallPublisher({
    loadSettings: async () => ({
      enabled: true,
      url: "http://listener.test",
      credential,
    }),
    fetch: async () => {
      events.push("http");
      fetchCalls += 1;
      return Response.json({ error: "busy" }, { status: 503 });
    },
  });

  const publish = await factory(() => {
    events.push("beforeSend");
    if (blockSend) throw new Error("notice expired during credential wait");
  });
  if (publish === undefined) throw new Error("expected production stall publisher");
  await expect(
    publish({
      topic: "notifications.role.legion-architect",
      message: "stalled",
      payload: "{}",
      idempotencyKey: "k-factory-1",
      sourceSessionID: "ses_worker",
    })
  ).rejects.toBeInstanceOf(EnvoyApiError);
  expect(events).toEqual(["credential", "beforeSend", "http"]);
  expect(fetchCalls).toBe(1);

  events.length = 0;
  blockSend = true;
  await expect(
    publish({
      topic: "notifications.role.legion-architect",
      message: "stalled",
      payload: "{}",
      idempotencyKey: "k-factory-2",
      sourceSessionID: "ses_worker",
    })
  ).rejects.toThrow();
  expect(events).toEqual(["credential", "beforeSend"]);
  expect(fetchCalls).toBe(1);
});

test("a broker-backed stall notice recovers from an inactive token while fixed credentials stay final", async () => {
  const broker = brokerFixtures.stubBroker(600);
  const trades = broker.trades;
  try {
    const credential = brokerCredential(
      brokerFixtures.podEnvironment(broker.url, "http://listener.test"),
      "ses_worker"
    );
    const seenAuth: string[] = [];
    const seenKeys: string[] = [];
    const brokerRig = tellerRig({
      publisher: createStallPublisher({
        loadSettings: async () => ({ enabled: true, url: "http://listener.test", credential }),
        fetch: async (_input, init) => {
          const req = JSON.parse(String(init?.body)) as { topic: string; idempotency_key: string };
          seenAuth.push(new Headers(init?.headers).get("Authorization") ?? "");
          seenKeys.push(req.idempotency_key);
          if (seenAuth.length === 1) {
            return Response.json(
              { code: "BROKER_TOKEN_NOT_ACTIVE", error: "unauthorized" },
              { status: 401 }
            );
          }
          return Response.json(storedAnswer(req.topic));
        },
      }),
    });
    expect(await brokerRig.teller.tellOverdue(evidenceOf())).toEqual({
      evidenceWritten: true,
      ownerTold: false,
    });
    expect(brokerRig.waits).toEqual([SECOND]);
    await until(
      "the broker-backed notice is stored with a replacement token",
      async () => (await brokerRig.teller.tellOverdue(evidenceOf())).ownerTold
    );
    expect(seenAuth).toHaveLength(2);
    expect(trades).toHaveLength(2);
    expect(seenAuth[0] === `DPoP ${trades[0]?.token}`).toBe(true);
    expect(seenAuth[1] === `DPoP ${trades[1]?.token}`).toBe(true);
    expect(seenKeys[1]).toBe(seenKeys[0]);
    expect(await brokerRig.teller.tellOverdue(evidenceOf())).toEqual({
      evidenceWritten: true,
      ownerTold: true,
    });

    for (const row of [
      {
        name: "fixed bearer coded 401",
        cred: bearerCredential(fixtureSecret("fixed")),
        status: 401,
        body: { code: "BROKER_TOKEN_NOT_ACTIVE", error: "unauthorized" },
      },
      {
        name: "absent credential coded 401",
        cred: undefined,
        status: 401,
        body: { code: "BROKER_TOKEN_NOT_ACTIVE", error: "unauthorized" },
      },
      {
        name: "broker generic 401",
        cred: credential,
        status: 401,
        body: { error: "unauthorized" },
      },
      {
        name: "broker 403",
        cred: credential,
        status: 403,
        body: { error: "forbidden" },
      },
    ]) {
      let attempts = 0;
      const fixedRig = byHandRig({
        publisher: createStallPublisher({
          loadSettings: async () => ({
            enabled: true,
            url: "http://listener.test",
            credential: row.cred,
          }),
          fetch: async () => {
            attempts += 1;
            return Response.json(row.body, { status: row.status });
          },
        }),
      });
      await fixedRig.teller.tellOverdue(evidenceOf());
      await turn();
      expect(attempts, row.name).toBe(1);
      expect(fixedRig.waits, row.name).toEqual([]);
      expect(
        fixedRig.warnings.map((w) => w.message),
        row.name
      ).toContain("legion: the owner was not told about this session's stuck tool call");
    }
  } finally {
    forgetBrokerClients();
  }
});

test("an overdue notice whose call returns while it is sent again is sent no more", async () => {
  let clock = START;
  const rig = byHandRig({ now: () => clock });
  const observer = observerWith(rig.teller, () => clock);
  rig.nextAnswers.push(
    ...Array.from({ length: 4 }, () => listenerAnswered(503, { error: BROKER_DOWN }))
  );
  observer.callRequested({ toolName: "eval", toolCallId: "toolu_stuck", input: { code: "1" } });
  observer.executionStarted({ toolName: "eval", toolCallId: "toolu_stuck", args: { code: "1" } });
  clock += 61 * MINUTE;
  await observer.sweep();
  await turn();
  expect(rig.published).toHaveLength(1);
  expect(rig.waits).toEqual([1_000]);

  rig.endWait(0);
  await turn();
  expect(rig.published).toHaveLength(2);
  expect(rig.waits).toHaveLength(2);

  observer.executionEnded({ toolCallId: "toolu_stuck" });
  rig.endWait(1);
  await turn();
  expect(rig.published).toHaveLength(2);
  expect(rig.waits).toHaveLength(2);
  expect(rig.infos).toEqual([
    {
      message: "legion: the stall notice is not sent again, because its tool call has ended",
      context: expect.objectContaining({
        toolCallId: "toolu_stuck",
        key: "legion-stall:toolu_stuck",
        attempts: 2,
      }),
    },
  ]);

  // Only a token-file identity refuses to send without its credential, so its
  // failure is the one before which beforeSend never runs; the check after the
  // wait is then all that sees that the call returned during it.
  const keyDir = brokerFixtures.tempDir();
  writeFileSync(
    path.join(keyDir, "key.pem"),
    generateKeyPairSync("ec", { namedCurve: "P-256" }).privateKey.export({
      type: "pkcs8",
      format: "pem",
    })
  );
  const unwritten = brokerCredential(
    {
      AGENT_SECRETS_MACHINE_IDENTITY: "token-file",
      AGENT_SECRETS_KEY_DIR: keyDir,
      AGENT_SECRETS_SESSION: "ses_worker",
      CIPHER_TOKEN_FILE: path.join(keyDir, "token"),
    },
    "ses_worker"
  );
  let sends = 0;
  let fileClock = START;
  const fileRig = byHandRig({
    now: () => fileClock,
    publisher: createStallPublisher({
      loadSettings: async () => ({
        enabled: true,
        url: "http://listener.test",
        credential: unwritten,
      }),
      fetch: async () => {
        sends += 1;
        return new Response(null, { status: 500 });
      },
    }),
  });
  const fileObserver = observerWith(fileRig.teller, () => fileClock);
  fileObserver.callRequested({ toolName: "eval", toolCallId: "toolu_stuck", input: { code: "1" } });
  fileObserver.executionStarted({
    toolName: "eval",
    toolCallId: "toolu_stuck",
    args: { code: "1" },
  });
  fileClock += 61 * MINUTE;
  await fileObserver.sweep();
  await until(
    "the unwritten credential's notice waits to be sent again",
    () => fileRig.waits.length === 1
  );
  expect(sends).toBe(0);

  fileObserver.executionEnded({ toolCallId: "toolu_stuck" });
  fileRig.endWait(0);
  await until(
    "the notice ends or is sent again",
    () => fileRig.infos.length > 0 || fileRig.waits.length > 1
  );
  expect(sends).toBe(0);
  expect(fileRig.waits).toHaveLength(1);
  expect(fileRig.infos).toEqual([
    {
      message: "legion: the stall notice is not sent again, because its tool call has ended",
      context: expect.objectContaining({
        toolCallId: "toolu_stuck",
        key: "legion-stall:toolu_stuck",
        attempts: 1,
      }),
    },
  ]);
});

test("a stall notice rate limited until its re-sends reach their cap is given up, and a second telling answers that its owner was not told", async () => {
  let clock = START;
  const rig = tellerRig({
    now: () => clock,
    sleep: async (ms) => {
      clock += ms;
    },
  });
  rig.nextAnswers = [50, 70, 90, 110].map(senderRateLimited);

  expect(await rig.teller.tellOverdue(evidenceOf())).toEqual({
    evidenceWritten: true,
    ownerTold: false,
  });
  await until("the re-sends' last line, that they reached their cap", () =>
    rig.warnings.find((line) => line.message === CAPPED)
  );

  expect(rig.published).toHaveLength(4);
  for (const input of rig.published) expect(input).toEqual(rig.published[0] as PublishInput);
  expect(rig.waits).toEqual([50 * SECOND, 70 * SECOND, 90 * SECOND]);
  expect(rig.warnings.filter((line) => line.message === CAPPED)).toEqual([
    {
      message: CAPPED,
      context: expect.objectContaining({
        key: "legion-stall:toolu_stuck",
        attempts: 4,
        sentForMs: 210 * SECOND,
        capMs: 4 * MINUTE,
      }),
    },
  ]);
  expect(rig.warnings.at(-1)?.message).toBe(CAPPED);
  expect(await rig.teller.tellOverdue(evidenceOf())).toEqual({
    evidenceWritten: true,
    ownerTold: false,
  });
  expect(rig.published).toHaveLength(4);
});

test("a 429's re-send waits the later of its Retry-After and the teller's ladder step", async () => {
  for (const row of [
    { retryAfter: "1", wantSecondWaitMs: 2 * SECOND },
    { retryAfter: "3", wantSecondWaitMs: 3 * SECOND },
  ]) {
    let clock = START;
    const keys: string[] = [];
    const rig = byHandRig({
      now: () => clock,
      publisher: createStallPublisher({
        loadSettings: async () => ({ enabled: true, url: "http://listener.test" }),
        fetch: async (_input, init) => {
          keys.push(JSON.parse(String(init?.body)).idempotency_key);
          if (keys.length === 1) {
            return Response.json(
              { error: "the secrets broker cannot be reached; try again in a minute" },
              { status: 503 }
            );
          }
          if (keys.length === 2) {
            return Response.json(
              { error: "too many access tokens checked from this address" },
              { status: 429, headers: { "Retry-After": row.retryAfter } }
            );
          }
          return Response.json(
            storedAnswer("notifications.role.legion-legion-infra-1274-architect")
          );
        },
      }),
    });

    expect(await rig.teller.tellOverdue(evidenceOf())).toEqual({
      evidenceWritten: true,
      ownerTold: false,
    });
    await until("the wait after the 503", () => rig.waits.length === 1);
    expect(rig.waits).toEqual([1 * SECOND]);

    clock += 1 * SECOND;
    rig.endWait(0);
    await until("the wait after the 429", () => rig.waits.length === 2);
    expect(keys).toHaveLength(2);
    expect(rig.waits, `Retry-After: ${row.retryAfter}`).toEqual([1 * SECOND, row.wantSecondWaitMs]);

    clock += row.wantSecondWaitMs;
    rig.endWait(1);
    await until(
      "the owner told on the third send",
      async () => (await rig.teller.tellOverdue(evidenceOf())).ownerTold
    );
    expect(keys).toEqual(Array(3).fill("legion-stall:toolu_stuck"));
    expect(rig.waits).toHaveLength(2);
  }
});

function storedAnswer(topic: string): Record<string, unknown> {
  return {
    event_id: "event-stored",
    source: "agent",
    source_event_id: "agent.ses_worker.event-stored",
    source_session: "ses_worker",
    topic,
    dedupe_key: "agent.ses_worker.event-stored",
    issued_at: 1,
    payload_summary: "a tool call of this session has not returned",
    trace_id: "trace-stored",
    holder: "ses_architect",
  };
}

function unreadableResponse(status: number, headers?: Record<string, string>): Response {
  return new Response(
    new ReadableStream({
      pull(controller) {
        controller.error(new TypeError("body lost"));
      },
    }),
    headers === undefined ? { status } : { status, headers }
  );
}
