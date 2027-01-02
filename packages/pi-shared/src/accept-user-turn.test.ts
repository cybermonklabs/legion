import { describe, expect, jest, spyOn, test } from "bun:test";
import {
  IDEMPOTENCY_ANSWER_NOT_KEPT,
  IDEMPOTENCY_KEY_COMMITTED,
  IDEMPOTENCY_KEY_HEADER,
  USER_TURN_ACCEPT_TIMEOUT_MS,
} from "@legion/contracts";
import { bearerCredential } from "@legion/envoy-client/bearer";
import { renderInbound } from "@legion/envoy-client/delivery";
import {
  DISPATCH_WRITE_RETRY,
  DispatchClient,
  DispatchServiceError,
  DispatchWriteLandedError,
} from "@legion/envoy-client/dispatch-http";
import { settledInRealTime, turnsUntil } from "@legion/test-fixtures/fake-clock";
import { settled } from "@legion/test-fixtures/wait";
import { type CommentOwner, commentFrame } from "../test/comment-frames";
import {
  ACCEPT_WITHDRAWN,
  type AcceptedUserTurnDelivery,
  acceptUserTurn,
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
    readonly owner?: CommentOwner;
  } = {}
): string {
  return commentFrame({ session: SESSION, id: MESSAGE, body, ...overrides });
}

type AcceptArgs = Parameters<DispatchClient["acceptMessageDelivery"]>;
type TakeArgs = Parameters<DispatchClient["acceptCommentDelivery"]>;

function host(
  input: {
    readonly accept?: (...args: AcceptArgs) => unknown;
    readonly take?: (...args: TakeArgs) => unknown;
    readonly dispatch?: (timeoutMs: number) => Promise<DispatchClient | undefined>;
  } = {}
) {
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
    order,
    refusals,
    warn: (refusal: UserTurnRefusal) => {
      refusals.push(refusal);
      order.push(`warn:${refusal.reason}`);
    },
  };
}

function taken(
  result: AcceptedUserTurnDelivery | "withdrawn" | undefined
): AcceptedUserTurnDelivery | undefined {
  if (result === "withdrawn") throw new Error("the take was refused as withdrawn");
  return result;
}

test("asks Dispatch, and gives the stored body", async () => {
  const session = host();
  const accepted = await acceptUserTurn({
    rendered: renderInbound(personSends("The frame's own words"), SESSION, DIRECT),
    ...session,
  });

  expect(taken(accepted)?.turn).toEqual({ body: "Ship it.", messageId: MESSAGE, mode: "steer" });
  expect(taken(accepted)?.delivery.attempt).toBe(1);
  expect(session.order).toEqual([`accept:${MESSAGE}#1`]);
  expect(session.refusals).toEqual([]);
});

test("does not ask Dispatch to accept when the recipient moves during configuration", async () => {
  const configuring = Promise.withResolvers<void>();
  const configured = Promise.withResolvers<void>();
  const client = host();
  const session = host({
    dispatch: async () => {
      configuring.resolve();
      await configured.promise;
      return client.dispatch(USER_TURN_ACCEPT_TIMEOUT_MS.message);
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
  expect(session.order).toEqual(["warn:failed"]);
  expect(client.order).toEqual([]);
});

test("a message whose accept fails keeps its card", async () => {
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
  expect(session.order).toEqual([`accept:${MESSAGE}#1`, "warn:failed"]);
  const refusal = session.refusals[0];
  expect(refusal?.reason).toBe("failed");
  expect(refusal?.reason === "failed" ? String(refusal.error) : "").toContain(
    "404 MESSAGE_NOT_FOUND"
  );
});

test("an accept answering without the stored body keeps the card", async () => {
  const session = host({ accept: () => ({ message_id: MESSAGE }) });
  const accepted = await acceptUserTurn({
    rendered: renderInbound(personSends("Ship it?"), SESSION, DIRECT),
    ...session,
  });

  expect(accepted).toBeUndefined();
  expect(session.order).toEqual([`accept:${MESSAGE}#1`, "warn:no-body"]);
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
    expect(session.order).toEqual([`accept:${MESSAGE}#1`, "warn:landed"]);
    const refusal = session.refusals[0];
    expect(refusal?.reason === "landed" ? refusal.error : undefined).toBe(landed);
  }
});

test("a take that Dispatch accepts of an attempt that a Stop withdrew is withdrawn, not a turn", async () => {
  const withdrawn = {
    body: "Ship it.",
    delivery: "steer",
    withdrawn_at: "2026-09-30T00:00:01Z",
  } as const;
  for (const [frame, route, id] of [
    [personSends("Ship it?"), "accept", "message_id"],
    [personPosts("Ship it?"), "take", "comment_id"],
  ] as const) {
    const session = host({ [route]: () => ({ ...withdrawn, [id]: MESSAGE }) });
    const accepted = await acceptUserTurn({
      rendered: renderInbound(frame, SESSION, DIRECT),
      ...session,
    });
    expect(accepted).toBe("withdrawn");
    expect(session.order).toEqual([
      `${route}:${MESSAGE}#1`,
      "warn:withdrawn",
    ]);
  }
});

// If this test fails because it is brittle, delete it.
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
      `${route}:${MESSAGE}#1`,
      "warn:withdrawn",
    ]);
  }
});

// If this test fails because it is brittle, delete it.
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
    expect(session.order).toEqual([`accept:${MESSAGE}#1`, "warn:failed"]);
  }
});

test("a frame no person's direct Send or Aside could be is never accepted", async () => {
  const session = host();
  const accepted = await acceptUserTurn({
    rendered: renderInbound(personSends("Ship it?", { mode: "btw" }), SESSION, DIRECT),
    ...session,
  });

  expect(accepted).toBeUndefined();
  expect(session.order).toEqual([]);
});

test("a person's message on an issue is never accepted, and keeps its card", async () => {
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
  expect(session.refusals).toEqual([]);
});

test("a session with no Dispatch keeps the card without a word", async () => {
  const session = host({ dispatch: async () => undefined });
  const accepted = await acceptUserTurn({
    rendered: renderInbound(personSends("Ship it?"), SESSION, DIRECT),
    ...session,
  });

  expect(accepted).toBeUndefined();
  expect(session.order).toEqual([]);
  expect(session.refusals).toEqual([]);
});

for (const [name, frame, limitMs] of [
  ["a direct message's take", personSends("Ship it?"), 10_000],
  ["a direct post's take", personPosts("Ship it?"), 18_750],
] as const) {
  // If this test fails because it is brittle, delete it.
  test(`${name} that Dispatch never answers ends after ${limitMs} ms, and the frame keeps its card`, async () => {
    jest.useFakeTimers();
    try {
      const sent: string[] = [];
      const silent = ((input: string | URL | Request, init?: RequestInit) => {
        sent.push(String(input));
        const { promise, reject } = Promise.withResolvers<Response>();
        init?.signal?.addEventListener("abort", () => reject(init.signal?.reason));
        return promise;
      }) as typeof fetch;
      const session = host({
        dispatch: async (deadlineMs) =>
          new DispatchClient("http://dispatch.test", bearerCredential("secret"), silent, {
            deadlineMs,
          }),
      });
      const started = performance.now();
      let endedAt: number | undefined;
      const accepting = acceptUserTurn({
        rendered: renderInbound(frame, SESSION, DIRECT),
        ...session,
      }).finally(() => {
        endedAt = performance.now() - started;
      });
      await turnsUntil("the take to be sent", () => sent.length === 1);
      await turnsUntil("the take to end", () => endedAt !== undefined, {
        each: () => jest.advanceTimersByTime(250),
      });

      expect(await settledInRealTime("the take's end", accepting)).toBeUndefined();
      expect(endedAt).toBe(limitMs);
      expect(session.refusals.map(({ reason }) => reason)).toEqual(["failed"]);
    } finally {
      jest.useRealTimers();
    }
  });
}

describe("a person's direct post", () => {
  // If this test fails because it is brittle, delete it.
  test("asks Dispatch, and gives the stored body", async () => {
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
    expect(session.order).toEqual([`take:${MESSAGE}#1`]);
      expect(session.refusals).toEqual([]);
  });

  // If this test fails because it is brittle, delete it.
  test("a frame no person's direct Send or Aside could be is never accepted", async () => {
    for (const frame of [
      personPosts("Ship it?", { mode: "btw" }),
      personPosts("Ship it?", { broadcastId: "66666666-6666-4666-8666-666666666666" }),
      personPosts("Ship it?", {
        owner: { direct_session_id: null, issue_key: "INFRA-7", artifact_id: null },
      }),
      personPosts("Ship it?", {
        owner: {
          direct_session_id: null,
          issue_key: null,
          artifact_id: "77777777-7777-4777-8777-777777777777",
        },
      }),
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

  const NO_ROUTE_FOR_THE_TAKE = {
    code: "NO_ROUTE",
    error: `no route for PUT /api/v2/comments/${MESSAGE}/deliveries/1/state`,
    hint: "GET /api/v2 lists every route",
  };

  function wire(answer: (sent: number) => Response) {
    const sent: { path: string; key: string | null; body: unknown }[] = [];
    const waits: number[] = [];
    const fetchImpl = (async (input: string | URL | Request, init?: RequestInit) => {
      const key = new Headers(init?.headers).get(IDEMPOTENCY_KEY_HEADER);
      sent.push({
        path: `${init?.method} ${new URL(String(input)).pathname}`,
        key,
        body: JSON.parse(String(init?.body)),
      });
      const response = answer(sent.length);
      if (key !== null && response.ok) response.headers.set(IDEMPOTENCY_KEY_HEADER, key);
      return response;
    }) as typeof fetch;
    const dispatch = async (deadlineMs: number) =>
      new DispatchClient("http://dispatch.test", bearerCredential("secret"), fetchImpl, {
        deadlineMs,
        sleep: async (ms) => {
          waits.push(ms);
        },
        writeRetry: { ...DISPATCH_WRITE_RETRY, pause: async () => undefined },
      });
    return { dispatch, sent, waits };
  }

  const noRoute = () => Response.json(NO_ROUTE_FOR_THE_TAKE, { status: 404 });

  const connectionLost = (): never => {
    throw new TypeError("The socket connection was closed unexpectedly");
  };

  for (const [lost, firstAnswer] of [
    ["a connection reset", connectionLost],
    [
      "a 502 gateway page",
      () =>
        new Response("<h1>502 Bad Gateway</h1>", {
          status: 502,
          headers: { "Content-Type": "text/html" },
        }),
    ],
    [
      "a 503 DATABASE_BUSY",
      () =>
        Response.json({ code: "DATABASE_BUSY", error: "the database is busy" }, { status: 503 }),
    ],
  ] as const) {
    // If this test fails because it is brittle, delete it.
    test(`a take first answered with ${lost} is sent again under its key and ends as the turn, as a message's is`, async () => {
      for (const [frame, id] of [
        [personSends("Ship it?"), "message_id"],
        [personPosts("Ship it?"), "comment_id"],
      ] as const) {
        const { dispatch, sent } = wire((count) =>
          count === 1
            ? firstAnswer()
            : Response.json({ body: "Ship it.", delivery: "steer", [id]: MESSAGE, attempt: 1 })
        );
        const session = host({ dispatch });

        const accepted = await acceptUserTurn({
          rendered: renderInbound(frame, SESSION, DIRECT),
          ...session,
        });

        expect(taken(accepted)?.turn).toEqual({
          body: "Ship it.",
          messageId: MESSAGE,
          mode: "steer",
        });
        expect(session.refusals).toEqual([]);
        expect(sent).toHaveLength(2);
        expect(sent[0]?.key).toEqual(expect.any(String));
        expect(sent[1]).toEqual(sent[0] as (typeof sent)[number]);
      }
    });
  }

  // If this test fails because it is brittle, delete it.
  test("a take that gets no route is sent again after each wait, and the longest waits leave its limit 10 s", async () => {
    const { dispatch, sent, waits } = wire((count) =>
      count <= 3
        ? noRoute()
        : Response.json({ body: "Ship it.", delivery: "aside", comment_id: MESSAGE, attempt: 1 })
    );
    const session = host({ dispatch });
    const random = spyOn(Math, "random").mockReturnValue(1);
    try {
      const accepted = await acceptUserTurn({
        rendered: renderInbound(personPosts("Ship it?", { mode: "aside" }), SESSION, DIRECT),
        ...session,
      });
      expect(taken(accepted)?.turn).toEqual({
        body: "Ship it.",
        messageId: MESSAGE,
        mode: "aside",
      });
    } finally {
      random.mockRestore();
    }

    expect(sent.map(({ path }) => path)).toEqual(
      Array.from({ length: 4 }, () => `PUT /api/v2/comments/${MESSAGE}/deliveries/1/state`)
    );
    expect(waits).toEqual([1_250, 2_500, 5_000]);
    expect(USER_TURN_ACCEPT_TIMEOUT_MS).toEqual({ message: 10_000, comment: 18_750 });
  });

  // If this test fails because it is brittle, delete it.
  test("a take that never gets a route keeps the card after its fourth send", async () => {
    const { dispatch, sent } = wire(noRoute);
    const session = host({ dispatch });
    const accepted = await acceptUserTurn({
      rendered: renderInbound(personPosts("Ship it?"), SESSION, DIRECT),
      ...session,
    });

    expect(accepted).toBeUndefined();
    expect(sent).toHaveLength(4);
    expect(session.order).toEqual(["warn:failed"]);
  });
});
