import { describe, expect, spyOn, test } from "bun:test";
import {
  IDEMPOTENCY_ANSWER_NOT_KEPT,
  IDEMPOTENCY_KEY_COMMITTED,
  IDEMPOTENCY_KEY_HEADER,
  NO_ROUTE_RETRY_DELAYS_MS,
} from "@legion/contracts";
import { bearerCredential } from "@legion/envoy-client/bearer";
import { type DispatchDelivery, renderInbound } from "@legion/envoy-client/delivery";
import {
  DispatchClient,
  DispatchServiceError,
  DispatchWriteLandedError,
} from "@legion/envoy-client/dispatch-http";
import { settled } from "@legion/test-fixtures/wait";
import { commentFrame } from "../test/comment-frames";
import {
  ACCEPT_WITHDRAWN,
  type AcceptedUserTurnDelivery,
  acceptUserTurn,
  type RetainedUserTurnRequest,
  USER_TURN_ACCEPT_TIMEOUT_MS,
  type UserTurnAcceptFrame,
  type UserTurnRefusal,
} from "./accept-user-turn";

const SESSION = "ses_pi";
const DIRECT = `notifications.agent.${SESSION}`;
const MESSAGE = "44444444-4444-4444-8444-444444444444";

function personSends(
  body: string,
  overrides: {
    readonly mode?: "aside" | "steer" | "btw";
    readonly attempt?: number;
    readonly issueKey?: string;
  } = {}
): string {
  const issueKey = overrides.issueKey ?? null;
  return JSON.stringify({
    dedupe_key: `agent.${SESSION}.${MESSAGE}:${overrides.mode ?? "steer"}`,
    event_id: "evt-send",
    issued_at: 1_760_000_000_000,
    payload: JSON.stringify({
      delivery: { attempt: overrides.attempt ?? 1, mode: overrides.mode ?? "steer" },
      event: {
        actor: { id: "alice", kind: "user" },
        issue_key: issueKey,
        payload: {
          author: { id: "alice", kind: "user" },
          body,
          created_at: "2026-09-30T00:00:00Z",
          deliveries: [],
          id: MESSAGE,
          in_reply_to: null,
          issue_key: issueKey,
          target: `session:${SESSION}`,
        },
        type: "message.created",
      },
    }),
    payload_summary: body,
    source: "dispatch",
    source_event_id: "src-send",
    topic: DIRECT,
  });
}

function personPosts(
  body: string,
  overrides: {
    readonly mode?: "aside" | "steer" | "btw";
    readonly broadcastId?: string;
    readonly author?: { readonly id: string; readonly kind: string };
    readonly target?: string;
    readonly issueKey?: string;
  } = {}
): string {
  const { issueKey, ...rest } = overrides;
  return commentFrame({
    session: SESSION,
    id: MESSAGE,
    body,
    ...rest,
    ...(issueKey === undefined
      ? {}
      : { owner: { direct_session_id: null, issue_key: issueKey, artifact_id: null } }),
  });
}

type AcceptArgs = Parameters<DispatchClient["acceptMessageDelivery"]>;
type TakeArgs = Parameters<DispatchClient["acceptCommentDelivery"]>;

function host(
  input: {
    readonly accept?: (...args: AcceptArgs) => unknown;
    readonly take?: (...args: TakeArgs) => unknown;
    readonly dispatch?: () => Promise<DispatchClient | undefined>;
    readonly handledAlready?: readonly string[];
  } = {}
) {
  const handled = new Set<string>(input.handledAlready ?? []);
  const entries: { readonly attempt: number; readonly message_id: string }[] = [];
  const order: string[] = [];
  const refusals: UserTurnRefusal[] = [];
  return {
    actorId: SESSION,
    checkRecipient: () => undefined,
    dispatch:
      input.dispatch ??
      (async () =>
        ({
          acceptMessageDelivery: async (...args: AcceptArgs) => {
            const [id, attempt] = args;
            order.push(`accept:${id}#${attempt}`);
            if (input.accept === undefined) {
              return { body: "Ship it.", delivery: "steer", message_id: id };
            }
            return input.accept(...args);
          },
          acceptCommentDelivery: async (...args: TakeArgs) => {
            const [id, attempt] = args;
            order.push(`take:${id}#${attempt}`);
            if (input.take === undefined) {
              return { body: "Ship it.", delivery: "steer", comment_id: id };
            }
            return input.take(...args);
          },
        }) as unknown as DispatchClient),
    entries,
    handle: (key: string, delivery: DispatchDelivery) => {
      order.push(`handle:${key}`);
      entries.push({ attempt: delivery.attempt, message_id: delivery.id });
      handled.add(key);
    },
    handled: (key: string) => handled.has(key),
    order,
    recorded: handled,
    refusals,
    warn: (refusal: UserTurnRefusal) => {
      refusals.push(refusal);
      order.push(`warn:${refusal.reason}`);
    },
  };
}

/** What a take accepted, failing the test where Dispatch refused it as withdrawn. */
function taken(
  result: AcceptedUserTurnDelivery | "withdrawn" | undefined
): AcceptedUserTurnDelivery | undefined {
  if (result === "withdrawn") throw new Error("the take was refused as withdrawn");
  return result;
}

test("records the attempt before it asks Dispatch, and injects the stored body", async () => {
  const session = host();
  const accepted = await acceptUserTurn({
    rendered: renderInbound(personSends("The frame's own words"), SESSION, DIRECT),
    ...session,
  });

  expect(taken(accepted)?.turn).toEqual({ body: "Ship it.", messageId: MESSAGE, mode: "steer" });
  expect(taken(accepted)?.delivery.attempt).toBe(1);
  expect(session.order).toEqual([`handle:${MESSAGE}#1`, `accept:${MESSAGE}#1`]);
  expect(session.entries).toEqual([{ attempt: 1, message_id: MESSAGE }]);
  expect(session.refusals).toEqual([]);
});

test("measures receipt to accept after the handled write and Dispatch setup", async () => {
  const storedAt = "2026-12-03T04:05:06.123456789Z";
  const session = host({
    accept: (id, attempt, input, _beforeFirstSend, timing) => {
      expect(attempt).toBe(1);
      expect(input).toEqual({ actor: { id: SESSION, kind: "session" } });
      expect(timing).toEqual({
        envoy_stored_at: storedAt,
        plugin_receipt_to_accept_ms: 37.5,
      });
      return { body: "Ship it.", delivery: "steer", message_id: id };
    },
  });
  let monotonicMs = 10;
  const now = spyOn(performance, "now").mockImplementation(() => monotonicMs);
  try {
    const frame = { storedAt, receivedAtMonotonicMs: performance.now() };
    monotonicMs = 20;
    const accepted = await acceptUserTurn({
      ...session,
      rendered: renderInbound(personSends("Ship it?"), SESSION, DIRECT),
      frame,
      async handle(key, delivery) {
        await Promise.resolve();
        session.handle(key, delivery);
        monotonicMs = 30;
      },
      async dispatch() {
        expect(monotonicMs).toBe(30);
        await Promise.resolve();
        monotonicMs = 47.5;
        return session.dispatch();
      },
    });
    expect(taken(accepted)?.turn).toEqual({ body: "Ship it.", messageId: MESSAGE, mode: "steer" });
  } finally {
    now.mockRestore();
  }
});

test("does not ask Dispatch to accept when the recipient moves during configuration", async () => {
  const configuring = Promise.withResolvers<void>();
  const configured = Promise.withResolvers<void>();
  const client = host();
  const session = host({
    dispatch: async () => {
      configuring.resolve();
      await configured.promise;
      return client.dispatch();
    },
  });
  let open = true;
  const accepted = acceptUserTurn({
    rendered: renderInbound(personSends("Ship it?"), SESSION, DIRECT),
    ...session,
    checkRecipient: () => {
      if (!open) throw new Error("the recipient moved");
    },
  });

  await settled("acceptUserTurn to reach its Dispatch configuration", configuring.promise);
  open = false;
  configured.resolve();

  expect(await accepted).toBeUndefined();
  expect(session.order).toEqual([`handle:${MESSAGE}#1`, "warn:failed"]);
  expect(client.order).toEqual([]);
});

test("keeps the record when the accept fails, and the frame keeps its card", async () => {
  const session = host({
    accept: () => {
      throw new Error("404 MESSAGE_NOT_FOUND");
    },
  });
  const accepted = await acceptUserTurn({
    rendered: renderInbound(personSends("Ship it?"), SESSION, DIRECT),
    ...session,
  });

  expect(accepted).toBeUndefined();
  expect([...session.recorded]).toEqual([`${MESSAGE}#1`]);
  expect(session.order).toEqual([`handle:${MESSAGE}#1`, `accept:${MESSAGE}#1`, "warn:failed"]);
  const refusal = session.refusals[0];
  expect(refusal?.reason).toBe("failed");
  expect(refusal?.reason === "failed" ? String(refusal.error) : "").toContain(
    "404 MESSAGE_NOT_FOUND"
  );
});

test("an attempt this session already handled is never accepted twice", async () => {
  const session = host({ handledAlready: [`${MESSAGE}#1`] });
  const accepted = await acceptUserTurn({
    rendered: renderInbound(personSends("Ship it?"), SESSION, DIRECT),
    ...session,
  });

  expect(accepted).toBeUndefined();
  expect(session.order).toEqual(["warn:handled"]);
  expect(session.refusals.map((refusal) => refusal.reason)).toEqual(["handled"]);
});

test("an accept answering without the stored body keeps the card", async () => {
  const session = host({ accept: () => ({ message_id: MESSAGE }) });
  const accepted = await acceptUserTurn({
    rendered: renderInbound(personSends("Ship it?"), SESSION, DIRECT),
    ...session,
  });

  expect(accepted).toBeUndefined();
  expect(session.order).toEqual([`handle:${MESSAGE}#1`, `accept:${MESSAGE}#1`, "warn:no-body"]);
});

test("an accept that landed with no answer keeps the card under its own reason", async () => {
  for (const landed of [
    new DispatchWriteLandedError(IDEMPOTENCY_KEY_COMMITTED, 409, "POST", "https://dispatch.test"),
    new DispatchWriteLandedError(IDEMPOTENCY_ANSWER_NOT_KEPT, 200, "POST", "https://dispatch.test"),
  ]) {
    const session = host({
      accept: () => {
        throw landed;
      },
    });
    const accepted = await acceptUserTurn({
      rendered: renderInbound(personSends("Ship it?"), SESSION, DIRECT),
      ...session,
    });

    expect(accepted).toBeUndefined();
    expect(session.order).toEqual([`handle:${MESSAGE}#1`, `accept:${MESSAGE}#1`, "warn:landed"]);
    const refusal = session.refusals[0];
    expect(refusal?.reason === "landed" ? refusal.error : undefined).toBe(landed);
  }
});

test("a take Dispatch refuses because a Stop of this session withdrew its attempt is withdrawn, not a card", async () => {
  for (const [frame, route] of [
    [personSends("Ship it?"), "accept"],
    [personPosts("Ship it?"), "take"],
  ] as const) {
    const refuse = () => {
      throw new DispatchServiceError(ACCEPT_WITHDRAWN, 409, "a Stop of this session withdrew it");
    };
    const session = host({ [route]: refuse });
    const accepted = await acceptUserTurn({
      rendered: renderInbound(frame, SESSION, DIRECT),
      ...session,
    });

    expect(accepted).toBe("withdrawn");
    expect(session.order).toEqual([
      `handle:${MESSAGE}#1`,
      `${route}:${MESSAGE}#1`,
      "warn:withdrawn",
    ]);
  }
});

test("a take refused under any other code keeps the card", async () => {
  for (const refusal of [
    new DispatchServiceError("ACCEPT_SUPERSEDED", 409, "attempt 1 is not the latest"),
    new DispatchServiceError(ACCEPT_WITHDRAWN, 400, "not Dispatch's take refusal"),
  ]) {
    const session = host({
      accept: () => {
        throw refusal;
      },
    });
    const accepted = await acceptUserTurn({
      rendered: renderInbound(personSends("Ship it?"), SESSION, DIRECT),
      ...session,
    });

    expect(accepted).toBeUndefined();
    expect(session.order).toEqual([`handle:${MESSAGE}#1`, `accept:${MESSAGE}#1`, "warn:failed"]);
  }
});

test("a frame no person's direct Send or Aside could be is never recorded or accepted", async () => {
  const session = host();
  const accepted = await acceptUserTurn({
    rendered: renderInbound(personSends("Ship it?", { mode: "btw" }), SESSION, DIRECT),
    ...session,
  });

  expect(accepted).toBeUndefined();
  expect(session.order).toEqual([]);
  expect([...session.recorded]).toEqual([]);
});

test("a person's message on an issue is never recorded or accepted, and keeps its card", async () => {
  const session = host();
  const rendered = renderInbound(personSends("Ship it?", { issueKey: "INFRA-7" }), SESSION, DIRECT);
  expect(rendered.delivery).toMatchObject({
    resource: "message",
    id: MESSAGE,
    attempt: 1,
    mode: "steer",
    issueKey: "INFRA-7",
  });
  expect(rendered.dispatchActor?.kind).toBe("user");

  const accepted = await acceptUserTurn({ rendered, ...session });

  expect(accepted).toBeUndefined();
  expect(session.order).toEqual([]);
  expect([...session.recorded]).toEqual([]);
  expect(session.refusals).toEqual([]);
});

test("a session with no Dispatch records the attempt and keeps the card without a word", async () => {
  const session = host({ dispatch: async () => undefined });
  const accepted = await acceptUserTurn({
    rendered: renderInbound(personSends("Ship it?"), SESSION, DIRECT),
    ...session,
  });

  expect(accepted).toBeUndefined();
  expect(session.order).toEqual([`handle:${MESSAGE}#1`]);
  expect(session.refusals).toEqual([]);
});

describe("a person's direct post", () => {
  test("records the attempt before it asks Dispatch, and injects the stored body", async () => {
    const session = host();
    const accepted = await acceptUserTurn({
      rendered: renderInbound(personPosts("The frame's own words"), SESSION, DIRECT),
      ...session,
    });

    expect(taken(accepted)?.turn).toEqual({ body: "Ship it.", messageId: MESSAGE, mode: "steer" });
    expect(taken(accepted)?.delivery).toMatchObject({
      resource: "comment",
      id: MESSAGE,
      attempt: 1,
    });
    expect(session.order).toEqual([`handle:${MESSAGE}#1`, `take:${MESSAGE}#1`]);
    expect(session.entries).toEqual([{ attempt: 1, message_id: MESSAGE }]);
    expect(session.refusals).toEqual([]);
  });

  test("an attempt this session already handled is never accepted twice", async () => {
    const session = host({ handledAlready: [`${MESSAGE}#1`] });
    const accepted = await acceptUserTurn({
      rendered: renderInbound(personPosts("Ship it?"), SESSION, DIRECT),
      ...session,
    });

    expect(accepted).toBeUndefined();
    expect(session.order).toEqual(["warn:handled"]);
  });

  test("a frame no person's direct Send or Aside could be is never recorded or accepted", async () => {
    for (const frame of [
      personPosts("Ship it?", { mode: "btw" }),
      personPosts("Ship it?", { broadcastId: "66666666-6666-4666-8666-666666666666" }),
      personPosts("Ship it?", { issueKey: "INFRA-7" }),
      personPosts("Ship it?", { author: { id: "ses_other", kind: "session" } }),
      personPosts("Ship it?", { target: "role:controller" }),
    ]) {
      const session = host();
      const rendered = renderInbound(frame, SESSION, DIRECT);
      expect(rendered.delivery).toMatchObject({ resource: "comment", id: MESSAGE });

      expect(await acceptUserTurn({ rendered, ...session })).toBeUndefined();
      expect(session.order).toEqual([]);
    }
  });

  test("a take that gets no route is sent again after each wait, inside the host's accept timeout", async () => {
    const noRoute = () =>
      Response.json(
        {
          code: "NO_ROUTE",
          error: `no route for PUT /api/v2/comments/${MESSAGE}/deliveries/1/state`,
          hint: "GET /api/v2 lists every route",
        },
        { status: 404 }
      );
    const takes: string[] = [];
    const answers = [noRoute(), noRoute(), noRoute()];
    const fetchImpl = (async (input: string | URL | Request, init?: RequestInit) => {
      takes.push(`${init?.method} ${new URL(String(input)).pathname}`);
      return (
        answers.shift() ??
        Response.json({ body: "Ship it.", delivery: "aside", comment_id: MESSAGE, attempt: 1 })
      );
    }) as typeof fetch;
    const waits: number[] = [];
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl,
      {
        deadlineMs: USER_TURN_ACCEPT_TIMEOUT_MS,
        sleep: async (ms) => {
          waits.push(ms);
        },
      }
    );
    const session = host({ dispatch: async () => client });

    const accepted = await acceptUserTurn({
      rendered: renderInbound(personPosts("Ship it?", { mode: "aside" }), SESSION, DIRECT),
      ...session,
    });

    expect(taken(accepted)?.turn).toEqual({ body: "Ship it.", messageId: MESSAGE, mode: "aside" });
    expect(takes).toEqual(
      Array.from({ length: 4 }, () => `PUT /api/v2/comments/${MESSAGE}/deliveries/1/state`)
    );
    expect(waits).toHaveLength(NO_ROUTE_RETRY_DELAYS_MS.length);
    for (const [index, wait] of waits.entries()) {
      const delay = NO_ROUTE_RETRY_DELAYS_MS[index] ?? 0;
      expect(wait).toBeGreaterThanOrEqual(delay * 0.75);
      expect(wait).toBeLessThanOrEqual(delay * 1.25);
    }
    const longest = NO_ROUTE_RETRY_DELAYS_MS.reduce((total, delay) => total + delay * 1.25, 0);
    expect(USER_TURN_ACCEPT_TIMEOUT_MS - longest).toBeGreaterThanOrEqual(10_000);
  });

  async function takeOnTheWire(frame: UserTurnAcceptFrame) {
    const sent: { path: string; key: string | null; body: unknown }[] = [];
    const fetchImpl = (async (input: string | URL | Request, init?: RequestInit) => {
      sent.push({
        path: `${init?.method} ${new URL(String(input)).pathname}`,
        key: new Headers(init?.headers).get(IDEMPOTENCY_KEY_HEADER),
        body: JSON.parse(String(init?.body)),
      });
      return Response.json({
        body: "Ship it.",
        delivery: "steer",
        comment_id: MESSAGE,
        attempt: 1,
      });
    }) as typeof fetch;
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl
    );
    const accepted = await acceptUserTurn({
      ...host({ dispatch: async () => client }),
      rendered: renderInbound(personPosts("Ship it?"), SESSION, DIRECT),
      frame,
    });
    expect(taken(accepted)?.turn).toEqual({ body: "Ship it.", messageId: MESSAGE, mode: "steer" });
    return sent;
  }

  test("a late take, whose frame holds the listener's first-handling proof, sends its token under its key at /api/v2", async () => {
    const storedAt = "2026-12-03T04:05:06.123456789Z";
    const proof = { token: "ABCDEFGHIJKLMNOPQRSTUVWXYZ", key: crypto.randomUUID() };
    let claims = 0;

    const sent = await takeOnTheWire({
      storedAt,
      receivedAtMonotonicMs: performance.now(),
      claimFirstHandling: () => {
        claims += 1;
        return proof;
      },
    });

    expect(claims).toBe(1);
    expect(sent).toEqual([
      {
        path: `PUT /api/v2/comments/${MESSAGE}/deliveries/1/state`,
        key: proof.key,
        body: {
          state: "accepted",
          actor: { id: SESSION, kind: "session" },
          envoy_stored_at: storedAt,
          plugin_receipt_to_accept_ms: expect.any(Number),
          first_handling: proof.token,
        },
      },
    ]);
  });

  test("a take whose frame holds no first-handling proof sends no token and no key", async () => {
    const storedAt = "2026-12-03T04:05:06.123456789Z";
    for (const frame of [
      { storedAt, receivedAtMonotonicMs: performance.now() },
      { storedAt, receivedAtMonotonicMs: performance.now(), claimFirstHandling: () => undefined },
    ]) {
      const sent = await takeOnTheWire(frame);

      expect(sent).toEqual([
        {
          path: `PUT /api/v2/comments/${MESSAGE}/deliveries/1/state`,
          key: null,
          body: {
            state: "accepted",
            actor: { id: SESSION, kind: "session" },
            envoy_stored_at: storedAt,
            plugin_receipt_to_accept_ms: expect.any(Number),
          },
        },
      ]);
    }
  });

  test("retained recovery of a direct comment without a first-handling proof sends the retained key", async () => {
    const storedAt = "2026-12-03T04:05:06.123456789Z";
    const acceptedAt = "2026-12-03T04:05:07.000Z";
    const sent: { path: string; key: string | null; body: unknown }[] = [];
    let kept: RetainedUserTurnRequest | undefined;
    let forgotten = 0;
    const retained = {
      request: async (_delivery: DispatchDelivery, create?: () => RetainedUserTurnRequest) => {
        kept ??= create?.();
        return kept;
      },
      forget: async () => {
        forgotten += 1;
        kept = undefined;
      },
    };
    let failFirst = true;
    const fetchImpl = (async (input: string | URL | Request, init?: RequestInit) => {
      sent.push({
        path: `${init?.method} ${new URL(String(input)).pathname}`,
        key: new Headers(init?.headers).get(IDEMPOTENCY_KEY_HEADER),
        body: JSON.parse(String(init?.body)),
      });
      if (failFirst) {
        failFirst = false;
        throw new Error("connection lost after commit");
      }
      return Response.json({
        accepted_as: "user_turn",
        accepted_at: acceptedAt,
        attempt: 1,
        body: "Ship it.",
        comment_id: MESSAGE,
        delivery: "steer",
        session_id: SESSION,
      });
    }) as typeof fetch;
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl,
      { sleep: async () => undefined }
    );
    const frame = { storedAt, receivedAtMonotonicMs: performance.now() };
    const first = host({ dispatch: async () => client });

    await expect(
      acceptUserTurn({
        ...first,
        frame,
        rendered: renderInbound(personPosts("Ship it?"), SESSION, DIRECT),
        retained,
      })
    ).rejects.toThrow("connection lost after commit");
    expect(kept?.key).toEqual(expect.any(String));
    expect(kept?.proof).toBeUndefined();
    expect(forgotten).toBe(0);

    const recovered = host({
      dispatch: async () => client,
      handledAlready: [`${MESSAGE}#1`],
    });
    const accepted = await acceptUserTurn({
      ...recovered,
      frame: { storedAt, receivedAtMonotonicMs: performance.now() + 500 },
      rendered: renderInbound(personPosts("Ship it?"), SESSION, DIRECT),
      retained,
    });

    expect(taken(accepted)?.turn).toEqual({ body: "Ship it.", messageId: MESSAGE, mode: "steer" });
    expect(forgotten).toBe(0);
    expect(sent).toEqual([
      {
        path: `PUT /api/v2/comments/${MESSAGE}/deliveries/1/state`,
        key: kept?.key ?? null,
        body: {
          state: "accepted",
          actor: { id: SESSION, kind: "session" },
          ...kept?.timing,
        },
      },
      {
        path: `PUT /api/v2/comments/${MESSAGE}/deliveries/1/state`,
        key: kept?.key ?? null,
        body: {
          state: "accepted",
          actor: { id: SESSION, kind: "session" },
          ...kept?.timing,
        },
      },
    ]);
  });
});
