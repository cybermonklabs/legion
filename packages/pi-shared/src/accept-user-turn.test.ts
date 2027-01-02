import { describe, expect, jest, spyOn, test } from "bun:test";
import {
  IDEMPOTENCY_ANSWER_NOT_KEPT,
  IDEMPOTENCY_KEY_COMMITTED,
  IDEMPOTENCY_KEY_HEADER,
  IDEMPOTENCY_KEY_IN_FLIGHT,
  IDEMPOTENCY_KEY_REUSED,
  USER_TURN_ACCEPT_TIMEOUT_MS,
} from "@legion/contracts";
import { bearerCredential } from "@legion/envoy-client/bearer";
import { type DispatchDelivery, renderInbound } from "@legion/envoy-client/delivery";
import {
  DISPATCH_WRITE_RETRY,
  DispatchClient,
  DispatchNoRouteError,
  DispatchServiceError,
  DispatchWriteLandedError,
  DispatchWriteUnsettledError,
} from "@legion/envoy-client/dispatch-http";
import { settledInRealTime, turnsUntil } from "@legion/test-fixtures/fake-clock";
import { settled } from "@legion/test-fixtures/wait";
import { type CommentOwner, commentFrame } from "../test/comment-frames";
import { RecordedDispatch } from "../test/recorded-dispatch";
import {
  ACCEPT_WITHDRAWN,
  type AcceptedUserTurnDelivery,
  acceptUserTurn,
  type RetainedUserTurnRequest,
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
        return session.dispatch(USER_TURN_ACCEPT_TIMEOUT_MS.message);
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

test.each([
  { code: "ACCEPT_ALREADY_ACCEPTED", status: 409, keeps: false },
  { code: "INTERNAL", status: 500, keeps: true },
])("a kept request that Dispatch answers with $code is kept: $keeps", async (refused) => {
  const session = host({
    accept: () => {
      throw new DispatchServiceError(refused.code, refused.status, "attempt 1 was refused");
    },
  });
  const forgotten: string[] = [];
  const accepting = acceptUserTurn({
    rendered: renderInbound(personSends("Ship it?"), SESSION, DIRECT),
    retained: {
      forget: async ({ id, attempt }) => {
        forgotten.push(`${id}#${attempt}`);
      },
      request: async (_delivery, create) => create?.(),
    },
    ...session,
  });

  if (refused.keeps) {
    await expect(accepting).rejects.toThrow("attempt 1 was refused");
    expect(session.refusals).toEqual([]);
  } else {
    expect(await accepting).toBeUndefined();
    expect(session.refusals.map(({ reason }) => reason)).toEqual(["failed"]);
  }
  expect(forgotten).toEqual(refused.keeps ? [] : [`${MESSAGE}#1`]);
});

const ACCEPTED = {
  body: "Ship it.",
  delivery: "steer",
  session_id: SESSION,
  attempt: 1,
  accepted_at: "2026-09-30T00:00:01Z",
  accepted_as: "user_turn",
} as const;

const SAVED: RetainedUserTurnRequest = {
  key: "0b9d9d5e-6a58-4c0b-a0a5-3a5d8a7f9c11",
  proof: "ABCDEFGHIJKLMNOPQRSTUVWXYZ",
  timing: undefined,
};

function savedTake() {
  const forgotten: string[] = [];
  return {
    forgotten,
    retained: {
      request: async () => SAVED,
      forget: async ({ id, attempt }: DispatchDelivery) => {
        forgotten.push(`${id}#${attempt}`);
      },
    },
  };
}

for (const [kind, frame, route, id] of [
  ["message", personSends("Ship it?"), "accept", "message_id"],
  ["post", personPosts("Ship it?"), "take", "comment_id"],
] as const) {
  const acceptedBefore = () => ({ ...ACCEPTED, [id]: MESSAGE, already_accepted: true });

  test.each([false, true])(
    `a new take of a ${kind} that Dispatch accepted before is no turn, where the session retains its requests: %p`,
    async (retains) => {
      const session = host({ [route]: acceptedBefore });
      const forgotten: string[] = [];
      const accepted = await acceptUserTurn({
        rendered: renderInbound(frame, SESSION, DIRECT),
        ...(retains
          ? {
              retained: {
                request: async (_delivery, create) => create?.(),
                forget: async (delivery) => {
                  forgotten.push(delivery.id);
                },
              },
            }
          : {}),
        ...session,
      });

      expect(accepted).toBeUndefined();
      expect(session.order).toEqual([
        `handle:${MESSAGE}#1`,
        `${route}:${MESSAGE}#1`,
        "warn:already-accepted",
      ]);
      expect(forgotten).toEqual(retains ? [MESSAGE] : []);
    }
  );

  test(`a saved take of a ${kind} that Dispatch accepted before is the turn`, async () => {
    const session = host({ [route]: acceptedBefore, handledAlready: [`${MESSAGE}#1`] });
    const { forgotten, retained } = savedTake();
    const accepted = await acceptUserTurn({
      rendered: renderInbound(frame, SESSION, DIRECT),
      retained,
      ...session,
    });

    expect(taken(accepted)?.turn).toEqual({ body: "Ship it.", messageId: MESSAGE, mode: "steer" });
    expect(session.refusals).toEqual([]);
    expect(forgotten).toEqual([]);
  });
}

test.each([
  [
    "another address holds its key",
    new DispatchServiceError(IDEMPOTENCY_KEY_REUSED, 422, "reused"),
  ],
  [
    "the server lost its answer",
    new DispatchWriteLandedError(IDEMPOTENCY_KEY_COMMITTED, 409, "PUT", "https://dispatch.test"),
  ],
  [
    "the answer was not kept",
    new DispatchWriteLandedError(IDEMPOTENCY_ANSWER_NOT_KEPT, 200, "PUT", "https://dispatch.test"),
  ],
] as const)(
  "a saved take goes out once, under its own key, and stays saved for the host to decide, where %s",
  async (_, refusal) => {
    const sent: (string | undefined)[] = [];
    const session = host({
      handledAlready: [`${MESSAGE}#1`],
      accept: (...[, , , , , key]) => {
        sent.push(key);
        throw refusal;
      },
    });
    const { forgotten, retained } = savedTake();
    const accepting = acceptUserTurn({
      rendered: renderInbound(personSends("Ship it?"), SESSION, DIRECT),
      retained,
      ...session,
    });

    await expect(accepting).rejects.toBe(refusal);
    expect(sent).toEqual([SAVED.key]);
    expect(session.refusals).toEqual([]);
    expect(forgotten).toEqual([]);
  }
);

for (const [kind, frame] of [
  ["message", personSends("!make deploy")],
  ["post", personPosts("!make deploy")],
] as const) {
  test.each([
    { ending: "is the turn when its kept request is sent again", isKept: true },
    { ending: "is a card, and no turn, once that request is gone", isKept: false },
  ])(`a ${kind} whose take lost its answer $ending`, async ({ isKept }) => {
    const stored = new RecordedDispatch();
    stored.stores(frame);
    let losesAnswers = true;
    const fetchImpl = (async (input: string | URL | Request, init?: RequestInit) => {
      const answer = await stored.answer(new URL(String(input)), init);
      if (answer === undefined) throw new Error(`no route for ${String(input)}`);
      if (losesAnswers) throw new TypeError("The socket connection was closed unexpectedly");
      return answer;
    }) as typeof fetch;
    const dispatch = async (deadlineMs: number) =>
      new DispatchClient("http://dispatch.test", bearerCredential("secret"), fetchImpl, {
        deadlineMs,
        writeRetry: { ...DISPATCH_WRITE_RETRY, pause: async () => undefined },
      });
    let kept: RetainedUserTurnRequest | undefined;
    const frameComes = (session: ReturnType<typeof host>) =>
      acceptUserTurn({
        ...session,
        rendered: renderInbound(frame, SESSION, DIRECT),
        retained: {
          request: async (_delivery, create) => {
            kept ??= create?.();
            return kept;
          },
          forget: async () => {
            kept = undefined;
          },
        },
      });

    const first = host({ dispatch });
    await expect(frameComes(first)).rejects.toMatchObject({
      name: "TakeUnansweredError",
      cause: expect.any(DispatchWriteUnsettledError),
    });
    losesAnswers = false;
    if (!isKept) kept = undefined;
    const takes = stored.accepts.length;
    const back = host({ dispatch, handledAlready: isKept ? [...first.recorded] : [] });
    const accepted = taken(await frameComes(back));

    expect(stored.accepts).toHaveLength(takes + 1);
    expect(accepted?.turn).toEqual(
      isKept ? { body: "!make deploy", messageId: MESSAGE, mode: "steer" } : undefined
    );
    const refused = kind === "message" ? "already-accepted" : "failed";
    expect(back.refusals.map(({ reason }) => reason)).toEqual(isKept ? [] : [refused]);
    expect(kept === undefined).toBe(!isKept);
  });
}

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

test("a take that Dispatch accepts of an attempt that a Stop withdrew is withdrawn, not a turn, and its request is forgotten", async () => {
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
      `handle:${MESSAGE}#1`,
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
      `handle:${MESSAGE}#1`,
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

  // If this test fails because it is brittle, delete it.
  test("an attempt this session already handled is never accepted twice", async () => {
    const session = host({ handledAlready: [`${MESSAGE}#1`] });
    const accepted = await acceptUserTurn({
      rendered: renderInbound(personPosts("Ship it?"), SESSION, DIRECT),
      ...session,
    });

    expect(accepted).toBeUndefined();
    expect(session.order).toEqual(["warn:handled"]);
  });

  // If this test fails because it is brittle, delete it.
  test("a frame no person's direct Send or Aside could be is never recorded or accepted", async () => {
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
  test("a take that never gets a route keeps the card after its fourth send, for a session that retains its request too", async () => {
    for (const retains of [false, true]) {
      const forgotten: string[] = [];
      const { dispatch, sent } = wire(noRoute);
      const session = host({ dispatch });
      const accepted = await acceptUserTurn({
        rendered: renderInbound(personPosts("Ship it?"), SESSION, DIRECT),
        ...session,
        ...(retains
          ? {
              retained: {
                request: async (_delivery, create) => create?.(),
                forget: async (delivery) => {
                  forgotten.push(delivery.id);
                },
              },
            }
          : {}),
      });

      expect(accepted).toBeUndefined();
      expect(sent).toHaveLength(4);
      expect(session.order).toEqual([`handle:${MESSAGE}#1`, "warn:failed"]);
      expect(forgotten).toEqual(retains ? [MESSAGE] : []);
    }
  });

  async function takeOnTheWire(frame: UserTurnAcceptFrame) {
    const { dispatch, sent } = wire(() =>
      Response.json({ body: "Ship it.", delivery: "steer", comment_id: MESSAGE, attempt: 1 })
    );
    const accepted = await acceptUserTurn({
      ...host({ dispatch }),
      rendered: renderInbound(personPosts("Ship it?"), SESSION, DIRECT),
      frame,
    });
    expect(taken(accepted)?.turn).toEqual({ body: "Ship it.", messageId: MESSAGE, mode: "steer" });
    return sent;
  }

  // If this test fails because it is brittle, delete it.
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

  // If this test fails because it is brittle, delete it.
  test("a late take whose first answer is lost is the turn whenever Dispatch accepts it, up to the end that the take names", async () => {
    const travelMs = 20;
    for (const [frame, id, limitMs] of [
      [personSends("Ship it?"), "message_id", USER_TURN_ACCEPT_TIMEOUT_MS.message],
      [personPosts("Ship it?"), "comment_id", USER_TURN_ACCEPT_TIMEOUT_MS.comment],
    ] as const) {
      const lostTimes = [limitMs - 2_000 - 4 * travelMs];
      for (let lostAt = 0; lostAt < limitMs - 1_000; lostAt += 250) lostTimes.push(lostAt);
      for (const lostAt of lostTimes) {
        let at = 0;
        let prefer: string | undefined;
        let acceptedAt = 0;
        const now = spyOn(performance, "now").mockImplementation(() => at);
        const fetchImpl = (async (_input: string | URL | Request, init?: RequestInit) => {
          at += travelMs;
          if (prefer === undefined) {
            prefer = new Headers(init?.headers).get("Prefer") ?? "";
            acceptedAt = at + Number(prefer.slice("wait=".length)) * 1_000 - 1_000;
            at = Math.max(at, lostAt);
            return connectionLost();
          }
          const response =
            at < acceptedAt
              ? Response.json(
                  { code: IDEMPOTENCY_KEY_IN_FLIGHT, error: "still running" },
                  { status: 409, headers: { "Retry-After": "1" } }
                )
              : Response.json({ body: "Ship it.", delivery: "steer", [id]: MESSAGE, attempt: 1 });
          response.headers.set(
            IDEMPOTENCY_KEY_HEADER,
            new Headers(init?.headers).get(IDEMPOTENCY_KEY_HEADER) ?? ""
          );
          at += travelMs;
          return response;
        }) as typeof fetch;
        const session = host({
          dispatch: async (deadlineMs) =>
            new DispatchClient("http://dispatch.test", bearerCredential("secret"), fetchImpl, {
              deadlineMs,
              writeRetry: {
                ...DISPATCH_WRITE_RETRY,
                pause: async (ms) => {
                  at += ms;
                  if (at >= limitMs) throw new DOMException("timed out", "TimeoutError");
                },
              },
            }),
        });
        try {
          const accepted = await acceptUserTurn({
            ...session,
            rendered: renderInbound(frame, SESSION, DIRECT),
            frame: {
              storedAt: "2026-12-03T04:05:06.123456789Z",
              receivedAtMonotonicMs: 0,
              claimFirstHandling: () => ({
                token: "ABCDEFGHIJKLMNOPQRSTUVWXYZ",
                key: crypto.randomUUID(),
              }),
            },
          });
          expect({ lostAt, prefer, turn: taken(accepted)?.turn.messageId }).toEqual({
            lostAt,
            prefer: expect.stringMatching(/^wait=\d+$/),
            turn: MESSAGE,
          });
          expect(at).toBeLessThan(limitMs);
        } finally {
          now.mockRestore();
        }
      }
    }
  });

  // If this test fails because it is brittle, delete it.
  test("a take whose frame holds no first-handling proof sends no token, under a key of its own", async () => {
    const storedAt = "2026-12-03T04:05:06.123456789Z";
    for (const frame of [
      { storedAt, receivedAtMonotonicMs: performance.now() },
      { storedAt, receivedAtMonotonicMs: performance.now(), claimFirstHandling: () => undefined },
    ]) {
      const sent = await takeOnTheWire(frame);

      expect(sent).toEqual([
        {
          path: `PUT /api/v2/comments/${MESSAGE}/deliveries/1/state`,
          key: expect.any(String),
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

  // If this test fails because it is brittle, delete it.
  test("a retained take that lost its answer stays pending when the frame comes again and finds no route, though the session forgot the attempt, and is the turn once the route answers", async () => {
    const storedAt = "2026-12-03T04:05:06.123456789Z";
    const unanswered = (
      cause: typeof DispatchWriteUnsettledError | typeof DispatchNoRouteError
    ) => ({
      name: "TakeUnansweredError",
      cause: expect.any(cause),
    });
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
    let answer: () => Response = connectionLost;
    const { dispatch, sent } = wire(() => answer());
    const session = host({ dispatch });
    const frameComes = (elapsedMs: number, taker = session) =>
      acceptUserTurn({
        ...taker,
        frame: { storedAt, receivedAtMonotonicMs: performance.now() - elapsedMs },
        rendered: renderInbound(personPosts("Ship it?"), SESSION, DIRECT),
        retained,
      });

    await expect(frameComes(0)).rejects.toMatchObject(unanswered(DispatchWriteUnsettledError));
    const first = kept;
    expect(first).toEqual({
      key: expect.any(String),
      proof: undefined,
      timing: { envoy_stored_at: storedAt, plugin_receipt_to_accept_ms: expect.any(Number) },
    });

    answer = noRoute;
    await expect(frameComes(500)).rejects.toMatchObject(unanswered(DispatchNoRouteError));
    expect(kept).toBe(first);
    await expect(frameComes(700, host({ dispatch }))).rejects.toMatchObject(
      unanswered(DispatchNoRouteError)
    );
    expect(kept).toBe(first);

    answer = () =>
      Response.json({
        accepted_as: "user_turn",
        accepted_at: "2026-12-03T04:05:07.000Z",
        attempt: 1,
        body: "Ship it.",
        comment_id: MESSAGE,
        delivery: "steer",
        session_id: SESSION,
      });
    expect(taken(await frameComes(1_000))?.turn).toEqual({
      body: "Ship it.",
      messageId: MESSAGE,
      mode: "steer",
    });

    expect(forgotten).toBe(0);
    expect(session.refusals).toEqual([]);
    for (const request of sent) {
      expect(request).toEqual({
        path: `PUT /api/v2/comments/${MESSAGE}/deliveries/1/state`,
        key: first?.key ?? null,
        body: {
          state: "accepted",
          actor: { id: SESSION, kind: "session" },
          ...first?.timing,
        },
      });
    }
  });
});
