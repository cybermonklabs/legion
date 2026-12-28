import { afterEach, describe, expect, jest, spyOn, test } from "bun:test";
import {
  DELIVERY_DUPLICATE_WINDOW_MS,
  IDEMPOTENCY_ANSWER_NOT_KEPT,
  IDEMPOTENCY_KEY_COMMITTED,
  IDEMPOTENCY_KEY_HEADER,
  MOVED_ACCEPTED_SEND_REPLY,
} from "@legion/contracts";
import { bearerCredential } from "@legion/envoy-client/bearer";
import { type DispatchDelivery, renderInbound } from "@legion/envoy-client/delivery";
import type * as DispatchHttp from "@legion/envoy-client/dispatch-http";
import {
  DISPATCH_WRITE_RETRY,
  DispatchClient,
  DispatchNoRouteError,
  DispatchProxyRefusalError,
  DispatchServiceError,
  DispatchWriteLandedError,
  DispatchWriteUnsettledError,
} from "@legion/envoy-client/dispatch-http";
import { settledInRealTime, turn, turnsUntil } from "@legion/test-fixtures/fake-clock";
import { moduleCopy } from "@legion/test-fixtures/module-copy";
import { settled } from "@legion/test-fixtures/wait";
import { type CommentOwner, commentFrame } from "../test/comment-frames";
import {
  ACCEPT_WITHDRAWN,
  type AcceptedUserTurnDelivery,
  acceptUserTurn,
  actOnAttempt,
  type HandledSendRecovery,
  type HandledSendWords,
  type LateAcceptReason,
  type QueuedRecovery,
  recoverReservations,
  type RetainedUserTurnRequest,
  resetUserTurnAcceptsForTests,
  USER_TURN_ACCEPT_TIMEOUT_MS,
  type UserTurnAcceptFrame,
  UserTurnAcceptanceUnresolvedError,
  type UserTurnRefusal,
  type UserTurnReservations,
  UserTurnUndecidedError,
  type UserTurnWithdrawals,
} from "./accept-user-turn";

const SESSION = "ses_pi";
const DIRECT = `notifications.agent.${SESSION}`;
const MESSAGE = "44444444-4444-4444-8444-444444444444";

afterEach(resetUserTurnAcceptsForTests);

function personSends(
  body: string,
  overrides: {
    readonly mode?: "aside" | "steer" | "btw";
    readonly attempt?: number;
    readonly issueKey?: string;
    readonly messageId?: string;
    readonly cut?: true;
  } = {}
): string {
  const issueKey = overrides.issueKey ?? null;
  const id = overrides.messageId ?? MESSAGE;
  return JSON.stringify({
    dedupe_key: `agent.${SESSION}.${id}:${overrides.mode ?? "steer"}`,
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
          ...(overrides.cut === undefined ? {} : { body_truncated: true }),
          created_at: "2026-09-30T00:00:00Z",
          deliveries: [],
          id,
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
  const frame = Promise.withResolvers<void>();
  return {
    actorId: SESSION,
    canRecover: (_key: string) => false,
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
    endFrame: () => frame.resolve(),
    entries,
    handle: (key: string, delivery: DispatchDelivery) => {
      order.push(`handle:${key}`);
      entries.push({ attempt: delivery.attempt, message_id: delivery.id });
      handled.add(key);
    },
    handled: (key: string) => handled.has(key),
    handoffEnds: frame.promise,
    retireReservation: (_key: string) => undefined,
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
  result: AcceptedUserTurnDelivery | "withdrawn" | "taken" | "cannot-tell" | "settled" | undefined
): AcceptedUserTurnDelivery | undefined {
  if (typeof result === "string") throw new Error(`the take returned ${result}`);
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
    accept: (id, attempt, input, options) => {
      expect(attempt).toBe(1);
      expect(input).toEqual({ actor: { id: SESSION, kind: "session" } });
      expect(options?.timing).toEqual({
        envoy_stored_at: storedAt,
        plugin_receipt_to_accept_ms: 37.5,
      });
      return { body: "Ship it.", delivery: "steer", message_id: id };
    },
  });
  let monotonicMs = 10;
  const now = spyOn(performance, "now").mockImplementation(() => monotonicMs);
  try {
    const frame = {
      storedAt,
      storedAtMs: Date.parse(storedAt),
      delivered: 1,
      receivedAtMonotonicMs: performance.now(),
    };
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

const ACCEPT_AT = 1_800_000_000_000;
const ACCEPT_AT_MONOTONIC = 900_000;

interface HeldWait {
  readonly stored: number;
  readonly received: number;
  readonly delivered: number;
  readonly held: { readonly since: number; readonly until?: number } | undefined;
}

async function acceptAfterWait(wait: HeldWait) {
  const statements: string[] = [];
  const session = host({
    accept: (id, _attempt, _input, options) => {
      statements.push(options?.handled ?? "none");
      if (options?.handled === undefined) {
        throw new DispatchServiceError(
          "ACCEPT_STALE",
          409,
          "attempt 1 was requested more than a minute ago"
        );
      }
      return { body: "Ship it.", delivery: "steer", message_id: id, write_receipt: "pending" };
    },
  });
  const wall = spyOn(Date, "now").mockImplementation(() => ACCEPT_AT);
  const monotonic = spyOn(performance, "now").mockImplementation(() => ACCEPT_AT_MONOTONIC);
  try {
    const storedAtMs = ACCEPT_AT - wait.stored;
    const accepted = await acceptUserTurn({
      ...session,
      rendered: renderInbound(personSends("Ship it?"), SESSION, DIRECT),
      frame: {
        storedAt: new Date(storedAtMs).toISOString(),
        storedAtMs,
        delivered: wait.delivered,
        receivedAtMonotonicMs: ACCEPT_AT_MONOTONIC - wait.received,
      },
      bridgeHeld: (from, to) =>
        wait.held !== undefined &&
        ACCEPT_AT - wait.held.since <= from &&
        to <= ACCEPT_AT - (wait.held.until ?? 0),
    });
    return { accepted, statements, refusals: session.refusals.map((each) => each.reason) };
  } finally {
    wall.mockRestore();
    monotonic.mockRestore();
  }
}

test("a frame the listener kept back behind lines the bridge held from its store states the hold and becomes the person's turn", async () => {
  for (const held of [{ since: 125_000 }, { since: 125_000, until: 500 }]) {
    const kept = await acceptAfterWait({ stored: 115_000, received: 1_000, delivered: 1, held });
    expect({ held, statements: kept.statements }).toEqual({
      held,
      statements: ["behind_bridge_hold"],
    });
    expect(kept.accepted).toMatchObject({ turn: { body: "Ship it.", messageId: MESSAGE } });
    expect(kept.refusals).toEqual([]);
  }

  const unheld = await acceptAfterWait({
    stored: 115_000,
    received: 1_000,
    delivered: 1,
    held: undefined,
  });
  expect(unheld.statements).toEqual(["none"]);
  expect(unheld.accepted).toBeUndefined();
  expect(unheld.refusals).toEqual(["failed"]);
});

test("a frame received within the minute and held behind the bridge past it states the hold", async () => {
  const held = await acceptAfterWait({
    stored: 75_000,
    received: 70_000,
    delivered: 2,
    held: { since: 80_000 },
  });
  expect(held.statements).toEqual(["behind_bridge_hold"]);
  expect(held.accepted).toMatchObject({ turn: { body: "Ship it.", messageId: MESSAGE } });
});

test("a late copy, or a wait the bridge's hold does not cover, states nothing and keeps its card", async () => {
  for (const wait of [
    { stored: 115_000, received: 1_000, delivered: 2, held: { since: 125_000 } },
    { stored: 115_000, received: 1_000, delivered: 1, held: { since: 100_000 } },
    { stored: 115_000, received: 1_000, delivered: 1, held: { since: 500 } },
    { stored: 115_000, received: 1_000, delivered: 1, held: { since: 125_000, until: 2_000 } },
    { stored: 75_000, received: 70_000, delivered: 2, held: { since: 60_000 } },
    { stored: 75_000, received: 70_000, delivered: 2, held: { since: 80_000, until: 1_000 } },
  ]) {
    const late = await acceptAfterWait(wait);
    expect({ wait, statements: late.statements, accepted: late.accepted }).toEqual({
      wait,
      statements: ["none"],
      accepted: undefined,
    });
    expect(late.refusals).toEqual(["failed"]);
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

test("keeps the record and rejects the handoff when acceptance fails unresolved", async () => {
  const session = host({
    accept: () => {
      throw new Error("404 MESSAGE_NOT_FOUND");
    },
  });
  await expect(
    acceptUserTurn({
      rendered: renderInbound(personSends("Ship it?"), SESSION, DIRECT),
      ...session,
    })
  ).rejects.toBeInstanceOf(UserTurnAcceptanceUnresolvedError);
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

test("an accept answering without the stored body defers the frame instead of keeping a card", async () => {
  const session = host({ accept: () => ({ message_id: MESSAGE }) });
  await expect(
    acceptUserTurn({
      rendered: renderInbound(personSends("Ship it?"), SESSION, DIRECT),
      ...session,
    })
  ).rejects.toBeInstanceOf(UserTurnAcceptanceUnresolvedError);
  expect(session.order).toEqual([`handle:${MESSAGE}#1`, `accept:${MESSAGE}#1`, "warn:no-body"]);
});

test("an accept that landed with no answer defers the frame under its own reason", async () => {
  for (const landed of [
    new DispatchWriteLandedError(IDEMPOTENCY_KEY_COMMITTED, 409, "POST", "https://dispatch.test"),
    new DispatchWriteLandedError(IDEMPOTENCY_ANSWER_NOT_KEPT, 200, "POST", "https://dispatch.test"),
  ]) {
    const session = host({
      accept: () => {
        throw landed;
      },
    });
    const unresolved = await acceptUserTurn({
      rendered: renderInbound(personSends("Ship it?"), SESSION, DIRECT),
      ...session,
    }).catch((error: unknown) => error);
    expect(unresolved).toBeInstanceOf(UserTurnAcceptanceUnresolvedError);
    expect((unresolved as Error).cause).toBe(landed);
    expect(session.order).toEqual([`handle:${MESSAGE}#1`, `accept:${MESSAGE}#1`, "warn:landed"]);
    const refusal = session.refusals[0];
    expect(refusal?.reason === "landed" ? refusal.error : undefined).toBe(landed);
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
test("a different refusal never poses as a withdrawal, and an uncertain Send stays reserved", async () => {
  for (const refusal of [
    new DispatchServiceError("ACCEPT_SUPERSEDED", 409, "attempt 1 is not the latest"),
    new DispatchServiceError(ACCEPT_WITHDRAWN, 400, "not Dispatch's take refusal"),
  ]) {
    for (const [frame, route] of [
      [personSends("Ship it?"), "accept"],
      [personPosts("Ship it?"), "take"],
    ] as const) {
      const session = host({ [route]: () => { throw refusal; } });
      const accepted = await acceptUserTurn({
        rendered: renderInbound(frame, SESSION, DIRECT),
        ...session,
      }).catch((error: unknown) => error);
      if (route === "accept" && refusal.code === ACCEPT_WITHDRAWN) {
        expect(accepted).toBeInstanceOf(UserTurnAcceptanceUnresolvedError);
      } else {
        expect(accepted).toBeUndefined();
      }
      expect(session.order).toEqual([`handle:${MESSAGE}#1`, `${route}:${MESSAGE}#1`, "warn:failed"]);
    }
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

test("a reservation is not a native write and only the host's positive receipt confirms it", async () => {
  const calls: (string | undefined)[] = [];
  const session = host();
  const client = {
    acceptMessageDelivery: async (
      _id: string,
      _attempt: number,
      _actor: unknown,
      options: { writeReceipt?: string }
    ) => {
      calls.push(options.writeReceipt);
      return {
        body: "stored text",
        delivery: "steer",
        message_id: MESSAGE,
        write_receipt: "pending",
      };
    },
    confirmMessageDeliveryWritten: async () => {
      calls.push("written");
      return {
        message_id: MESSAGE,
        body: "stored text",
        delivery: "steer",
        write_receipt: "written",
      };
    },
  } as unknown as DispatchClient;
  const accepted = await acceptUserTurn({
    ...session,
    dispatch: async () => client,
    rendered: renderInbound(personSends("untrusted frame text"), SESSION, DIRECT),
  });
  expect(calls).toEqual(["required"]);
  const acceptedTurn = taken(accepted);
  expect(acceptedTurn?.turn.body).toBe("stored text");
  expect(acceptedTurn?.receipt).toBe("unwritten");
  if (acceptedTurn?.receipt === "unwritten") await acceptedTurn.confirmWrite();
  expect(calls).toEqual(["required", "written"]);
});

test("a handled reservation recovers only an existing accept and checks native rows separately", async () => {
  const calls: (string | undefined)[] = [];
  const session = host({ handledAlready: [`${MESSAGE}#1`] });
  const client = {
    recoverMessageDelivery: async () => {
      calls.push("recover");
      return { body: "stored", delivery: "steer", message_id: MESSAGE, write_receipt: "pending" };
    },
  } as unknown as DispatchClient;
  const accepted = await acceptUserTurn({
    ...session,
    dispatch: async () => client,
    canRecover: () => true,
    rendered: renderInbound(personSends("frame"), SESSION, DIRECT),
  });
  expect(calls).toEqual(["recover"]);
  expect(taken(accepted)?.receipt).toBe("unwritten");
  expect(session.entries).toEqual([]);
});

test("a positive server receipt or stored reply prevents another native handoff", async () => {
  for (const outcome of [
    { write_receipt: "written", written_at: "2026-12-05T00:00:00Z" },
    { write_receipt: "taken", taken: { reason: "row_unsaved" } },
    { write_receipt: "pending", answered: true },
    { write_receipt: "pending", reply_id: "stored-refusal" },
  ]) {
    const session = host();
    const client = {
      acceptMessageDelivery: async () => ({
        body: "stored",
        delivery: "steer",
        message_id: MESSAGE,
        ...outcome,
      }),
    } as unknown as DispatchClient;
    const accepted = await acceptUserTurn({
      ...session,
      dispatch: async () => client,
      rendered: renderInbound(personSends("frame"), SESSION, DIRECT),
    });
    expect(taken(accepted)?.receipt).toBe(outcome.write_receipt === "written" ? "written" : "settled");
    session.endFrame();
  }
});

test("a final accept refusal drops only its reservation and a forged repeat stays a card", async () => {
  for (const [code, status] of [
    ["ACCEPT_WRITTEN_BY_AGENT", 409],
    ["ACCEPT_NOT_DIRECT", 409],
    ["ACCEPT_FORBIDDEN", 403],
  ] as const) {
    let accepts = 0;
    const session = host({
      accept: () => {
        accepts++;
        throw new DispatchServiceError(code, status, "a permanent refusal");
      },
    });
    const reservations = new Set<string>();
    const input = {
      ...session,
      rendered: renderInbound(personSends("frame"), SESSION, DIRECT),
      handle: (key: string, delivery: DispatchDelivery) => {
        session.handle(key, delivery);
        reservations.add(key);
      },
      canRecover: (key: string) => reservations.has(key),
      retireReservation: (key: string) => {
        reservations.delete(key);
      },
    };
    expect(await acceptUserTurn(input)).toBeUndefined();
    expect(reservations.size).toBe(0);
    expect(session.recorded.has(`${MESSAGE}#1`)).toBe(true);
    expect(await acceptUserTurn(input)).toBeUndefined();
    expect(accepts).toBe(1);
    expect(session.refusals.at(-1)?.reason).toBe("handled");
  }
});

test("a final accept refusal made by another copy of the client's module keeps the card and leaves nothing unresolved", async () => {
  const other = await moduleCopy<typeof DispatchHttp>(
    Bun.resolveSync("@legion/envoy-client/dispatch-http", import.meta.dir),
    2
  );
  expect(other.DispatchServiceError).not.toBe(DispatchServiceError);
  for (const [code, status] of [
    ["ACCEPT_FORBIDDEN", 403],
    ["ACCEPT_WRITTEN_BY_AGENT", 409],
  ] as const) {
    let accepts = 0;
    const session = host({
      accept: () => {
        accepts++;
        throw new other.DispatchServiceError(code, status, "a permanent refusal");
      },
    });
    const reservations = new Set<string>();
    const accepted = await acceptUserTurn({
      ...session,
      rendered: renderInbound(personSends(`copy-${code}`), SESSION, DIRECT),
      handle: (key: string, delivery: DispatchDelivery) => {
        session.handle(key, delivery);
        reservations.add(key);
      },
      canRecover: (key: string) => reservations.has(key),
      retireReservation: (key: string) => {
        reservations.delete(key);
      },
    }).catch((error: unknown) => error);
    expect(accepted).toBeUndefined();
    expect(reservations.size).toBe(0);
    expect(accepts).toBe(1);
  }
});

test("an ambiguous accept 404 stays recoverable until the recovery route proves the message missing", async () => {
  const key = `${MESSAGE}#1`;
  const reservations = new Set<string>();
  const accepting = Promise.withResolvers<void>();
  const answered = Promise.withResolvers<void>();
  const session = host({
    accept: async () => {
      accepting.resolve();
      await answered.promise;
      throw new DispatchServiceError(
        "MESSAGE_NOT_FOUND",
        404,
        "could also be a backend read error"
      );
    },
  });
  const retireReservation = (attempt: string) => {
    reservations.delete(attempt);
  };
  const fresh = acceptUserTurn({
    ...session,
    rendered: renderInbound(personSends("frame"), SESSION, DIRECT),
    handle: (attempt, delivery) => {
      session.handle(attempt, delivery);
      reservations.add(attempt);
    },
    retireReservation,
  }).catch((error: unknown) => error);
  let refusal: Error = new DispatchProxyRefusalError("MESSAGE_NOT_FOUND", 404, "proxy");
  let recoveries = 0;
  let accepts = 0;
  const state: UserTurnReservations = {
    receiptAttempts: () => [...reservations],
    retireReservation,
    nativeWritten: () => false,
    confirmReceipt: async () => {
      throw new Error("a refusal is not a positive write");
    },
    settleNativeWrite: async () => {
      throw new Error("a refusal has no native evidence");
    },
  };
  const waited: Promise<void>[] = [];
  const recovery = {
    state,
    commandRunning: () => false,
    actorId: SESSION,
    dispatch: async () =>
      ({
        recoverMessageDelivery: async () => {
          recoveries++;
          throw refusal;
        },
        acceptMessageDelivery: async () => {
          accepts++;
          throw new Error("no refusal here may lead recovery to accept");
        },
      }) as unknown as DispatchClient,
    recovery: { kind: "native-only" as const },
    warn: () => undefined,
    queued: (step: QueuedRecovery) => waited.push(step.ended),
  };
  try {
    await accepting.promise;
    await recoverReservations(recovery);
    expect(waited).toHaveLength(1);
    expect(recoveries).toBe(0);
  } finally {
    answered.resolve();
  }
  expect(await fresh).toBeInstanceOf(UserTurnAcceptanceUnresolvedError);
  await Promise.all(waited);
  expect(recoveries).toBe(1);
  expect([...reservations]).toEqual([key]);
  refusal = new DispatchServiceError("NOT_FOUND", 404, "an old server has no recovery route");
  await recoverReservations(recovery);
  expect([...reservations]).toEqual([key]);
  refusal = new DispatchServiceError("MESSAGE_NOT_FOUND", 503, "a backend failure");
  await recoverReservations(recovery);
  expect([...reservations]).toEqual([key]);
  refusal = new DispatchServiceError("MESSAGE_NOT_FOUND", 404, "the recovery route proved absence");
  await recoverReservations(recovery);
  await recoverReservations(recovery);
  expect(recoveries).toBe(4);
  expect(accepts).toBe(0);
  expect(reservations.size).toBe(0);
  expect(session.recorded.has(key)).toBe(true);
});

test("native-only recovery checks server outcomes but never hands an unwritten turn to the host", async () => {
  const key = `${MESSAGE}#1`;
  let pending = true;
  let native = false;
  let written = 0;
  const state: UserTurnReservations = {
    receiptAttempts: () => (pending ? [key] : []),
    retireReservation: () => undefined,
    nativeWritten: () => native,
    confirmReceipt: async () => {
      pending = false;
    },
    settleNativeWrite: async (_key, confirm) => {
      await confirm();
      pending = false;
    },
  };
  const actors: string[] = [];
  let session = SESSION;
  const input = {
    state,
    commandRunning: () => false,
    actorId: session,
    dispatch: async () => {
      session = "another-session";
      return {
        recoverMessageDelivery: async (
          _id: string,
          _attempt: number,
          input: { actor: { id: string } }
        ) => {
          actors.push(input.actor.id);
          return {
            message_id: MESSAGE,
            body: "stored",
            delivery: "steer",
            write_receipt: "pending",
          };
        },
        confirmMessageDeliveryWritten: async (
          _id: string,
          _attempt: number,
          input: { actor: { id: string } }
        ) => {
          actors.push(input.actor.id);
          written++;
        },
      } as unknown as DispatchClient;
    },
    recovery: { kind: "native-only" as const },
    warn: (_id: string, error: unknown) => {
      throw error;
    },
  };
  await recoverReservations(input);
  expect(pending).toBe(true);
  expect(written).toBe(0);
  native = true;
  await recoverReservations(input);
  expect(pending).toBe(false);
  expect(written).toBe(1);
  expect(actors).toEqual([SESSION, SESSION, SESSION]);
});

test("settled server outcomes outrank receipt evidence even for legacy accepts", async () => {
  for (const outcome of [
    { answered: true },
    { reply_id: "legacy-reply" },
    { write_receipt: "written", answered: true },
    { write_receipt: "pending", answered: true },
    { write_receipt: "unconfirmed", reply_id: "stored-reply" },
  ]) {
    const session = host({
      accept: () => ({ message_id: MESSAGE, body: "stored", delivery: "steer", ...outcome }),
    });
    const accepted = await acceptUserTurn({
      ...session,
      rendered: renderInbound(personSends("frame"), SESSION, DIRECT),
    });
    expect(taken(accepted)?.receipt).toBe("settled");
    session.endFrame();
  }
});

test("a confirmation refusal preserves its native reservation while a final recovery refusal retires only its own", async () => {
  for (const [code, status] of [
    ["MESSAGE_NOT_FOUND", 404],
    ["ACCEPT_FORBIDDEN", 403],
    ["ACCEPT_ALREADY_ACCEPTED", 409],
  ] as const) {
    const key = `${MESSAGE}#1`;
    const missingMessage = "55555555-5555-4555-8555-555555555555";
    const missingKey = `${missingMessage}#1`;
    const reservations = new Set([key, missingKey]);
    const native = new Set([key]);
    const retired: string[] = [];
    const warnings: unknown[] = [];
    const recoveries: string[] = [];
    const refusal = new DispatchServiceError(code, status, "the confirmation failed");
    let failConfirmation = true;
    let confirmations = 0;
    let handoffs = 0;
    const state: UserTurnReservations = {
      receiptAttempts: () => [...reservations],
      retireReservation: (attempt) => {
        retired.push(attempt);
        reservations.delete(attempt);
        native.delete(attempt);
      },
      confirmReceipt: async (attempt) => {
        reservations.delete(attempt);
        native.delete(attempt);
      },
      nativeWritten: (attempt) => native.has(attempt),
      settleNativeWrite: async (attempt, confirm) => {
        await confirm();
        await state.confirmReceipt(attempt);
      },
    };
    const client = {
      recoverMessageDelivery: async (id: string) => {
        recoveries.push(id);
        if (id === missingMessage)
          throw new DispatchServiceError("MESSAGE_NOT_FOUND", 404, "the recovery proved absence");
        return { message_id: id, body: "stored", delivery: "steer", write_receipt: "pending" };
      },
      confirmMessageDeliveryWritten: async () => {
        confirmations++;
        if (failConfirmation) throw refusal;
      },
    } as unknown as DispatchClient;
    const input = {
      state,
      commandRunning: () => false,
      actorId: SESSION,
      dispatch: async () => client,
      recovery: {
        kind: "handoff" as const,
        handoff: async () => {
          handoffs++;
        },
      },
      warn: (id: string, error: unknown) => warnings.push([id, error]),
    };
    await recoverReservations(input);
    expect([...reservations]).toEqual([key]);
    expect(native.has(key)).toBe(true);
    expect(retired).toEqual([missingKey]);
    expect(warnings).toEqual([[MESSAGE, refusal]]);
    expect(confirmations).toBe(1);
    failConfirmation = false;
    await recoverReservations(input);
    await recoverReservations(input);
    expect([...reservations]).toEqual([]);
    expect(recoveries).toEqual([MESSAGE, missingMessage, MESSAGE]);
    expect(confirmations).toBe(2);
    expect(handoffs).toBe(0);
    expect(retired).toEqual([missingKey]);
  }
});

test("configuration, persistence and handoff failures cannot masquerade as final recovery refusals", async () => {
  for (const stage of ["configuration", "receipt persistence", "native persistence", "handoff"]) {
    const key = `${MESSAGE}#1`;
    const failure = new DispatchServiceError("ACCEPT_ALREADY_ACCEPTED", 409, stage);
    const warnings: unknown[] = [];
    let pending = true;
    let native = stage !== "handoff";
    let failing = true;
    let confirmed = false;
    let confirmations = 0;
    let handoffs = 0;
    let retirements = 0;
    const state: UserTurnReservations = {
      receiptAttempts: () => (pending ? [key] : []),
      retireReservation: () => {
        retirements++;
        pending = false;
      },
      confirmReceipt: async () => {
        if (stage === "receipt persistence" && failing) throw failure;
        pending = false;
      },
      nativeWritten: () => native,
      settleNativeWrite: async (attempt, confirm) => {
        if (stage === "native persistence" && failing) throw failure;
        await confirm();
        await state.confirmReceipt(attempt);
      },
    };
    const client = {
      recoverMessageDelivery: async () => ({
        message_id: MESSAGE,
        body: "stored",
        delivery: "steer",
        write_receipt: confirmed ? "written" : "pending",
      }),
      confirmMessageDeliveryWritten: async () => {
        confirmations++;
        confirmed = true;
      },
    } as unknown as DispatchClient;
    const input = {
      state,
      commandRunning: () => false,
      actorId: SESSION,
      dispatch: async () => {
        if (stage === "configuration" && failing) throw failure;
        return client;
      },
      recovery: {
        kind: "handoff" as const,
        handoff: async () => {
          handoffs++;
          native = true;
          throw failure;
        },
      },
      warn: (_id: string, error: unknown) => warnings.push(error),
    };
    await recoverReservations(input);
    expect(pending).toBe(true);
    expect(retirements).toBe(0);
    expect(warnings).toEqual([failure]);
    failing = false;
    await recoverReservations(input);
    await recoverReservations(input);
    expect(pending).toBe(false);
    expect(retirements).toBe(0);
    expect(confirmations).toBe(1);
    expect(handoffs).toBe(stage === "handoff" ? 1 : 0);
  }
});

for (const stage of ["no Dispatch", "configuration", "recipient", "token refusal"] as const) {
  test(`failed fallback reservation retirement defers the frame after ${stage}`, async () => {
    const failure = new Error("the reservation could not be retired");
    const session = host();
    const retiring = Promise.withResolvers<void>();
    const release = Promise.withResolvers<void>();
    const key = `${MESSAGE}#1`;
    const rendered = renderInbound(personSends("frame words"), SESSION, DIRECT);
    if (rendered.delivery === undefined) throw new Error("the fixture has no direct delivery");
    const fallback = acceptUserTurn({
      ...session,
      rendered,
      checkRecipient: () => {
        if (stage === "recipient") throw new Error("the recipient moved");
      },
      dispatch: async () => {
        if (stage === "configuration") throw new Error("configuration could not be read");
        if (stage === "no Dispatch") return undefined;
        return {
          acceptMessageDelivery: async () => {
            throw new DispatchServiceError("UNAUTHORIZED", 401, "the first token check refused");
          },
        } as unknown as DispatchClient;
      },
      retireReservation: async () => {
        retiring.resolve();
        await release.promise;
        throw failure;
      },
    }).catch((error: unknown) => error);
    await retiring.promise;
    let ownerReleased = false;
    const next = actOnAttempt(key, () => {
      ownerReleased = true;
    });
    try {
      expect(ownerReleased).toBe(false);
    } finally {
      release.resolve();
    }
    const outcome = await fallback;
    await next;
    expect(outcome).toBeInstanceOf(UserTurnAcceptanceUnresolvedError);
    expect((outcome as Error).cause).toBe(failure);
    expect(session.refusals).toEqual([
      {
        delivery: rendered.delivery,
        error: failure,
        reason: "failed",
      },
    ]);
    expect(session.recorded.has(key)).toBe(true);
    expect(ownerReleased).toBe(true);
  });
}

test("local receipt persistence cannot turn an accepted or recovered turn into a final refusal", async () => {
  for (const recovering of [false, true]) {
    const key = `${MESSAGE}#1`;
    const session = host({ handledAlready: recovering ? [key] : [] });
    const rendered = renderInbound(personSends("frame"), SESSION, DIRECT);
    if (rendered.delivery === undefined) throw new Error("the fixture has no direct delivery");
    const failure = new DispatchServiceError("ACCEPT_NOT_DIRECT", 409, "local persistence failed");
    const retiring: string[] = [];
    const answer = { message_id: MESSAGE, body: "stored", delivery: "steer" };
    const client = {
      acceptMessageDelivery: async () => answer,
      recoverMessageDelivery: async () => answer,
    } as unknown as DispatchClient;
    await expect(
      acceptUserTurn({
        ...session,
        rendered,
        canRecover: () => recovering,
        dispatch: async () => client,
        retireReservation: async (attempt) => {
          retiring.push(attempt);
          throw failure;
        },
      })
    ).rejects.toBeInstanceOf(UserTurnAcceptanceUnresolvedError);
    expect(retiring).toEqual([key]);
    expect(session.recorded.has(key)).toBe(true);
    expect(session.refusals).toEqual([
      {
        delivery: rendered.delivery,
        error: failure,
        reason: "failed",
      },
    ]);
  }
});

test("only a definite initial token refusal keeps a card, never uncertain writes or failed recovery", async () => {
  const token = new DispatchServiceError("UNAUTHORIZED", 401, "the token check refused");
  const echoed = new DispatchWriteUnsettledError(
    new DispatchServiceError("UNAUTHENTICATED", 401, "the handler could have committed"),
    1,
    "echoed-key"
  );
  const laterToken = new DispatchWriteUnsettledError(token, 2, "possibly-committed-key");
  for (const [failure, recovering, deferred] of [
    [token, false, false],
    [echoed, false, true],
    [laterToken, false, true],
    [token, true, true],
  ] as const) {
    const session = host({ handledAlready: recovering ? [`${MESSAGE}#1`] : [] });
    const calls: string[] = [];
    const retired: string[] = [];
    const client = {
      acceptMessageDelivery: async () => {
        calls.push("accept");
        throw failure;
      },
      recoverMessageDelivery: async () => {
        calls.push("recover");
        throw failure;
      },
    } as unknown as DispatchClient;
    const input = {
      ...session,
      rendered: renderInbound(personSends("frame"), SESSION, DIRECT),
      canRecover: () => recovering,
      dispatch: async () => client,
      retireReservation: (key: string) => {
        retired.push(key);
      },
    };
    const result = await acceptUserTurn(input).catch((error: unknown) => error);
    if (deferred) {
      expect(result).toBeInstanceOf(UserTurnAcceptanceUnresolvedError);
      expect((result as Error).cause).toBe(failure);
      expect(retired).toEqual([]);
    } else {
      expect(result).toBeUndefined();
      expect(retired).toEqual([`${MESSAGE}#1`]);
      expect(await acceptUserTurn(input)).toBeUndefined();
    }
    expect(calls).toEqual([recovering ? "recover" : "accept"]);
    expect(session.recorded.has(`${MESSAGE}#1`)).toBe(true);
  }
});

test("configuration and recipient failures during recovery defer without a fresh accept", async () => {
  const session = host({ handledAlready: [`${MESSAGE}#1`] });
  const failure = new Error("the original recipient is closed");
  for (const overrides of [
    { dispatch: async () => undefined },
    {
      dispatch: async () => {
        throw failure;
      },
    },
    {
      checkRecipient: () => {
        throw failure;
      },
    },
  ]) {
    await expect(
      acceptUserTurn({
        ...session,
        rendered: renderInbound(personSends("frame"), SESSION, DIRECT),
        canRecover: () => true,
        ...overrides,
      })
    ).rejects.toBeInstanceOf(UserTurnAcceptanceUnresolvedError);
  }
  expect(session.entries).toEqual([]);
  expect(session.order).toEqual(["warn:failed", "warn:failed", "warn:failed"]);
});

test("a reservation whose bounded handled marker was pruned still uses recovery, never a fresh accept", async () => {
  const calls: string[] = [];
  const session = host();
  const client = {
    acceptMessageDelivery: async () => {
      calls.push("accept");
      throw new Error("a reservation cannot authorize a fresh accept");
    },
    recoverMessageDelivery: async () => {
      calls.push("recover");
      expect(session.recorded.has(`${MESSAGE}#1`)).toBe(true);
      return { body: "stored", delivery: "steer", message_id: MESSAGE, write_receipt: "pending" };
    },
  } as unknown as DispatchClient;
  const accepted = await acceptUserTurn({
    ...session,
    dispatch: async () => client,
    canRecover: () => true,
    rendered: renderInbound(personSends("untrusted frame"), SESSION, DIRECT),
  });
  expect(calls).toEqual(["recover"]);
  expect(taken(accepted)?.turn.body).toBe("stored");
  expect(taken(accepted)?.receipt).toBe("unwritten");
  expect(session.entries).toEqual([{ attempt: 1, message_id: MESSAGE }]);
});

function noAcceptance(): DispatchServiceError {
  return new DispatchServiceError(
    "RECOVER_NO_ACCEPTANCE",
    409,
    "this session has no acceptance of this attempt"
  );
}

function acceptedAnswer(message: string, outcome: Record<string, unknown> = {}) {
  return {
    message_id: message,
    body: "stored",
    delivery: "steer",
    write_receipt: "pending",
    ...outcome,
  };
}

function memoryReservations(keys: readonly string[]) {
  const reserved = new Set(keys);
  const confirmed: string[] = [];
  const retired: string[] = [];
  const state: UserTurnReservations = {
    receiptAttempts: () => [...reserved],
    retireReservation: (key) => {
      if (reserved.delete(key)) retired.push(key);
    },
    confirmReceipt: async (key) => {
      if (reserved.delete(key)) confirmed.push(key);
    },
    nativeWritten: () => false,
    settleNativeWrite: async () => {
      throw new Error("no native write was made");
    },
  };
  return { confirmed, reserved, retired, state };
}

function reservedSession(input: {
  readonly message: string;
  readonly recover: () => unknown;
  readonly accept: () => unknown;
  readonly recovery?: "native-only" | "handoff";
}) {
  const key = `${input.message}#1`;
  const calls: string[] = [];
  const acceptedWith: unknown[] = [];
  const handoffs: string[] = [];
  const warnings: unknown[] = [];
  const reservations = memoryReservations([key]);
  const client = {
    recoverMessageDelivery: async () => {
      calls.push("recover");
      return input.recover();
    },
    acceptMessageDelivery: async (
      _id: string,
      _attempt: number,
      body: unknown,
      options: { readonly writeReceipt?: string }
    ) => {
      calls.push("accept");
      acceptedWith.push([body, options.writeReceipt]);
      return input.accept();
    },
  } as unknown as DispatchClient;
  const session = host({ dispatch: async () => client, handledAlready: [key] });
  return {
    ...reservations,
    acceptedWith,
    calls,
    handoffs,
    key,
    refusals: session.refusals,
    warnings,
    recover: () =>
      recoverReservations({
        state: reservations.state,
        commandRunning: () => false,
        actorId: SESSION,
        dispatch: async () => client,
        recovery:
          input.recovery === "handoff"
            ? {
                kind: "handoff",
                handoff: async (accepted) => {
                  handoffs.push(accepted.turn.body);
                },
              }
            : { kind: "native-only" },
        warn: (_id, error) => {
          warnings.push(error);
        },
      }),
    frame: () =>
      acceptUserTurn({
        ...session,
        rendered: renderInbound(
          personSends("frame words", { messageId: input.message }),
          SESSION,
          DIRECT
        ),
        canRecover: () => true,
        retireReservation: reservations.state.retireReservation,
      }),
  };
}

for (const recovered of ["200", "RECOVER_NO_ACCEPTANCE"] as const) {
  test(`a recovery pass while a frame's accept is open waits for it and leaves the accepted attempt to that frame (/recover would answer ${recovered})`, async () => {
    const key = `${MESSAGE}#1`;
    const accepting = Promise.withResolvers<void>();
    const answered = Promise.withResolvers<void>();
    const calls: string[] = [];
    const handoffs: string[] = [];
    const warnings: unknown[] = [];
    const waited: Promise<void>[] = [];
    const reservations = memoryReservations([]);
    const client = {
      acceptMessageDelivery: async () => {
        calls.push("accept");
        accepting.resolve();
        await answered.promise;
        return acceptedAnswer(MESSAGE);
      },
      recoverMessageDelivery: async () => {
        calls.push("recover");
        if (recovered === "200") return acceptedAnswer(MESSAGE);
        throw noAcceptance();
      },
    } as unknown as DispatchClient;
    const session = host({ dispatch: async () => client });
    const fresh = acceptUserTurn({
      ...session,
      rendered: renderInbound(personSends("frame words"), SESSION, DIRECT),
      handle: (attempt, delivery) => {
        session.handle(attempt, delivery);
        reservations.reserved.add(attempt);
      },
      retireReservation: reservations.state.retireReservation,
    });
    try {
      await accepting.promise;
      await recoverReservations({
        state: reservations.state,
        commandRunning: () => false,
        actorId: SESSION,
        dispatch: async () => client,
        recovery: {
          kind: "handoff",
          handoff: async (accepted) => {
            handoffs.push(accepted.turn.body);
          },
        },
        warn: (_id, error) => {
          warnings.push(error);
        },
        queued: (step) => {
          waited.push(step.ended);
        },
      });
      expect(waited).toHaveLength(1);
      expect(calls).toEqual(["accept"]);
    } finally {
      answered.resolve();
    }
    const accepted = await fresh;
    await Promise.all(waited);
    expect(taken(accepted)?.turn.body).toBe("stored");
    expect(calls).toEqual(["accept"]);
    expect(handoffs).toEqual([]);
    expect([...reservations.reserved]).toEqual([key]);
    expect(warnings).toEqual([]);
    session.endFrame();
  });
}

test("with no accept of its attempt open, a pass makes one ordinary accept and settles its 200 as a recovery's", async () => {
  for (const [answer, recovery, settled] of [
    [{}, "handoff", "handed off"],
    [{}, "native-only", "kept"],
    [{ write_receipt: "written" }, "native-only", "confirmed"],
    [{ answered: true }, "native-only", "confirmed"],
  ] as const) {
    const message = crypto.randomUUID();
    const session = reservedSession({
      message,
      recovery,
      recover: () => {
        throw noAcceptance();
      },
      accept: () => acceptedAnswer(message, answer),
    });
    await session.recover();
    expect(session.calls).toEqual(["recover", "accept"]);
    expect(session.acceptedWith).toEqual([
      [{ actor: { id: SESSION, kind: "session" } }, "required"],
    ]);
    expect(session.handoffs).toEqual(settled === "handed off" ? ["stored"] : []);
    expect(session.confirmed).toEqual(settled === "confirmed" ? [session.key] : []);
    expect([...session.reserved]).toEqual(settled === "confirmed" ? [] : [session.key]);
    expect(session.retired).toEqual([]);
    expect(session.warnings).toEqual([]);
  }
});

test("a final refusal of that accept retires the reservation for good; any other failure leaves it to the next pass's recovery", async () => {
  for (const [failure, final] of [
    [new DispatchServiceError("ACCEPT_STALE", 409, "the attempt is no longer the latest"), true],
    [new DispatchServiceError("ACCEPT_SUPERSEDED", 409, "a later attempt superseded it"), true],
    [new Error("the accept timed out"), false],
    [new DispatchProxyRefusalError("ACCEPT_STALE", 409, "a proxy's page"), false],
  ] as const) {
    const session = reservedSession({
      message: crypto.randomUUID(),
      recover: () => {
        throw noAcceptance();
      },
      accept: () => {
        throw failure;
      },
    });
    await session.recover();
    expect(session.calls).toEqual(["recover", "accept"]);
    expect(session.retired).toEqual(final ? [session.key] : []);
    expect(session.warnings).toEqual(final ? [] : [failure]);
    await session.recover();
    expect(session.calls).toEqual(
      final ? ["recover", "accept"] : ["recover", "accept", "recover", "accept"]
    );
    expect([...session.reserved]).toEqual(final ? [] : [session.key]);
  }
});

function withdrawalRecord(
  message: string,
  reservations: { readonly confirmed: readonly string[]; readonly state: UserTurnReservations },
  calls: string[],
  owed: () => boolean
): UserTurnWithdrawals {
  const key = `${message}#1`;
  return {
    withdrawn: (withdrawn) => withdrawn === key,
    now: () => 0,
    stopAnswerDue: (due) => {
      if (due !== key || reservations.confirmed.includes(key)) return undefined;
      return owed() ? { owed: "at-once" } : { owed: "after-window", recordedAt: 0 };
    },
    answer: async (delivery) => {
      calls.push(`reply ${delivery.id}#${delivery.attempt}`);
    },
    answered: (answered) => reservations.state.confirmReceipt(answered),
  };
}

test("a stale refusal of a withdrawn attempt's unaccepted-path accept keeps its reservation until the Stop's error reply posts, and a refusal naming another attempt retires it with no reply", async () => {
  for (const entry of ["pass", "frame"] as const) {
    for (const refusal of ["ACCEPT_STALE", "ACCEPT_ALREADY_ACCEPTED"] as const) {
      const message = crypto.randomUUID();
      const key = `${message}#1`;
      const calls: string[] = [];
      const warnings: unknown[] = [];
      let owed = false;
      const reservations = memoryReservations([key]);
      const client = {
        recoverMessageDelivery: async () => {
          calls.push("recover");
          throw noAcceptance();
        },
        acceptMessageDelivery: async () => {
          calls.push("accept");
          throw new DispatchServiceError(refusal, 409, "Dispatch refused the accept");
        },
      } as unknown as DispatchClient;
      const withdrawals = withdrawalRecord(message, reservations, calls, () => owed);
      const session = host({ dispatch: async () => client, handledAlready: [key] });
      const run = (): Promise<unknown> =>
        entry === "pass"
          ? recoverReservations({
              state: reservations.state,
              commandRunning: () => false,
              actorId: SESSION,
              dispatch: async () => client,
              recovery: { kind: "native-only" },
              withdrawals,
              warn: (_id, error) => {
                warnings.push(error);
              },
            })
          : acceptUserTurn({
              ...session,
              rendered: renderInbound(
                personSends("frame words", { messageId: message }),
                SESSION,
                DIRECT
              ),
              canRecover: (reserved) => reservations.reserved.has(reserved),
              receiptConfirmed: (confirmed) => reservations.confirmed.includes(confirmed),
              retireReservation: reservations.state.retireReservation,
              reservations: reservations.state,
              withdrawals,
            });
      const stale = refusal === "ACCEPT_STALE";

      const before = await run();
      expect(calls).toEqual(["recover", "accept"]);
      expect([...reservations.reserved]).toEqual(stale ? [key] : []);
      expect(reservations.retired).toEqual(stale ? [] : [key]);
      if (entry === "frame") expect(before).toBe("withdrawn");

      owed = true;
      await run();
      expect(calls).toEqual(
        stale ? ["recover", "accept", "accept", `reply ${key}`] : ["recover", "accept"]
      );
      expect(reservations.confirmed).toEqual(stale ? [key] : []);
      expect([...reservations.reserved]).toEqual([]);

      const later = await run();
      expect(calls).toEqual(
        stale ? ["recover", "accept", "accept", `reply ${key}`] : ["recover", "accept"]
      );
      if (entry === "frame") expect(later).toBe(stale ? "taken" : "withdrawn");
      expect(warnings).toEqual([]);
      if (entry === "frame") {
        expect(session.refusals.map(({ reason }) => reason)).toEqual(stale ? [] : ["failed"]);
      }
      session.endFrame();
    }
  }
});

test("a frame of an attempt whose accept is open in this process waits for that accept and leaves the accepted attempt to its frame", async () => {
  const accepting = Promise.withResolvers<void>();
  const answered = Promise.withResolvers<void>();
  const calls: string[] = [];
  const retired: string[] = [];
  const client = {
    acceptMessageDelivery: async () => {
      calls.push("accept");
      accepting.resolve();
      await answered.promise;
      return acceptedAnswer(MESSAGE);
    },
    recoverMessageDelivery: async () => {
      calls.push("recover");
      throw noAcceptance();
    },
  } as unknown as DispatchClient;
  const session = host({ dispatch: async () => client });
  const input = {
    ...session,
    rendered: renderInbound(personSends("frame words"), SESSION, DIRECT),
    retireReservation: (key: string) => {
      retired.push(key);
    },
  };
  const fresh = acceptUserTurn(input);
  let again: Promise<unknown> | undefined;
  try {
    await accepting.promise;
    again = acceptUserTurn({ ...input, canRecover: () => true }).catch((error: unknown) => error);
    await turn();
    expect(calls).toEqual(["accept"]);
  } finally {
    answered.resolve();
  }
  const accepted = await fresh;
  expect(taken(accepted)?.turn.body).toBe("stored");
  expect(await again).toBeInstanceOf(UserTurnAcceptanceUnresolvedError);
  expect(calls).toEqual(["accept"]);
  expect(retired).toEqual([]);
  expect(session.refusals).toEqual([]);
  session.endFrame();
});

test("a frame that arrives while a recovery pass's step holds its attempt waits for the step, then recovers the attempt", async () => {
  const message = crypto.randomUUID();
  const recovering = Promise.withResolvers<void>();
  const answered = Promise.withResolvers<void>();
  let recoveries = 0;
  const session = reservedSession({
    message,
    recover: async () => {
      recoveries++;
      if (recoveries === 1) {
        recovering.resolve();
        await answered.promise;
      }
      return acceptedAnswer(message);
    },
    accept: () => {
      throw new Error("a reserved attempt takes no fresh accept");
    },
  });
  const pass = session.recover();
  let frame: Promise<unknown> | undefined;
  try {
    await recovering.promise;
    frame = session.frame();
    await turn();
    expect(session.calls).toEqual(["recover"]);
  } finally {
    answered.resolve();
  }
  await pass;
  expect(await frame).toMatchObject({ receipt: "unwritten", turn: { body: "stored" } });
  expect(session.calls).toEqual(["recover", "recover"]);
  expect(session.warnings).toEqual([]);
});

test("a recovery pass that overlaps another queues on the attempt and reads the state the earlier step left", async () => {
  const message = crypto.randomUUID();
  const recovering = Promise.withResolvers<void>();
  const answered = Promise.withResolvers<void>();
  const session = reservedSession({
    message,
    recover: async () => {
      recovering.resolve();
      await answered.promise;
      return acceptedAnswer(message, { write_receipt: "written" });
    },
    accept: () => {
      throw new Error("a reserved attempt takes no accept");
    },
  });
  const first = session.recover();
  const waited: Promise<void>[] = [];
  try {
    await recovering.promise;
    await recoverReservations({
      state: session.state,
      commandRunning: () => false,
      actorId: SESSION,
      dispatch: async () => {
        throw new Error("a queued step asks only once its turn comes");
      },
      recovery: { kind: "native-only" },
      warn: (_id, error) => {
        session.warnings.push(error);
      },
      queued: (step) => {
        waited.push(step.ended);
      },
    });
    expect(waited).toHaveLength(1);
    expect(session.calls).toEqual(["recover"]);
  } finally {
    answered.resolve();
  }
  await first;
  await Promise.all(waited);
  expect(session.calls).toEqual(["recover"]);
  expect(session.confirmed).toEqual([session.key]);
  expect(session.warnings).toEqual([]);
});

test("a frame recovering an attempt Dispatch holds no acceptance of, with none open here, makes one ordinary accept", async () => {
  const stale = new DispatchServiceError("ACCEPT_STALE", 409, "the attempt is not the latest");
  const token = new DispatchServiceError("UNAUTHORIZED", 401, "the token check refused");
  for (const refusal of [undefined, stale, token]) {
    const message = crypto.randomUUID();
    const session = reservedSession({
      message,
      recover: () => {
        throw noAcceptance();
      },
      accept: () => {
        if (refusal !== undefined) throw refusal;
        return acceptedAnswer(message);
      },
    });
    const result = await session.frame().catch((error: unknown) => error);
    expect(session.calls).toEqual(["recover", "accept"]);
    if (refusal === undefined) {
      expect(result).toMatchObject({
        receipt: "unwritten",
        turn: { body: "stored", messageId: message },
      });
      expect([...session.reserved]).toEqual([session.key]);
    } else if (refusal === stale) {
      expect(result).toBeUndefined();
      expect(session.retired).toEqual([session.key]);
      expect(session.refusals.map(({ reason }) => reason)).toEqual(["failed"]);
    } else {
      expect(result).toBeInstanceOf(UserTurnAcceptanceUnresolvedError);
      expect((result as Error).cause).toBe(token);
      expect([...session.reserved]).toEqual([session.key]);
      expect(session.retired).toEqual([]);
    }
  }
});

test("Dispatch's word that another attempt of the message was accepted retires a reservation in both entry points, with no accept", async () => {
  const reserved = () =>
    reservedSession({
      message: crypto.randomUUID(),
      recover: () => {
        throw new DispatchServiceError(
          "ACCEPT_ALREADY_ACCEPTED",
          409,
          "another attempt of this message was accepted"
        );
      },
      accept: () => {
        throw new Error("no accept follows a final recovery refusal");
      },
    });
  const pass = reserved();
  await pass.recover();
  await pass.recover();
  expect(pass.calls).toEqual(["recover"]);
  expect(pass.retired).toEqual([pass.key]);
  expect(pass.warnings).toEqual([]);
  const redelivered = reserved();
  expect(await redelivered.frame()).toBeUndefined();
  expect(redelivered.calls).toEqual(["recover"]);
  expect(redelivered.retired).toEqual([redelivered.key]);
  expect(redelivered.refusals.map(({ reason }) => reason)).toEqual(["failed"]);
});

test("a final recovery refusal keeps the frame's card, and a pass reports it, when the reservation cannot be retired", async () => {
  const key = `${MESSAGE}#1`;
  const failure = new Error("the receipt file could not be written");
  const calls: string[] = [];
  const client = {
    recoverMessageDelivery: async () => {
      calls.push("recover");
      throw new DispatchServiceError(
        "ACCEPT_ALREADY_ACCEPTED",
        409,
        "another attempt of this message was accepted"
      );
    },
    acceptMessageDelivery: async () => {
      calls.push("accept");
      throw new Error("no accept follows a final recovery refusal");
    },
  } as unknown as DispatchClient;
  const retireReservation = () => {
    throw failure;
  };
  const session = host({ dispatch: async () => client, handledAlready: [key] });
  expect(
    await acceptUserTurn({
      ...session,
      rendered: renderInbound(personSends("frame words"), SESSION, DIRECT),
      canRecover: () => true,
      retireReservation,
    })
  ).toBeUndefined();
  expect(
    session.refusals.map((refusal) => [refusal.reason, "error" in refusal && refusal.error])
  ).toEqual([["failed", failure]]);
  const warnings: unknown[] = [];
  await recoverReservations({
    state: {
      receiptAttempts: () => [key],
      retireReservation,
      nativeWritten: () => false,
      confirmReceipt: async () => {
        throw new Error("a refusal is not a positive write");
      },
      settleNativeWrite: async () => {
        throw new Error("a refusal is not a native write");
      },
    },
    actorId: SESSION,
    commandRunning: () => false,
    dispatch: async () => client,
    recovery: { kind: "native-only" },
    warn: (_id, error) => {
      warnings.push(error);
    },
  });
  expect(warnings).toEqual([failure]);
  expect(calls).toEqual(["recover", "recover"]);
});

test("a recovery pass retires only a legacy answer's own reservation, and keeps it while the host cannot save the retirement", async () => {
  const legacy = crypto.randomUUID();
  const written = crypto.randomUUID();
  const legacyKey = `${legacy}#1`;
  const writtenKey = `${written}#1`;
  const reservations = memoryReservations([legacyKey, writtenKey]);
  const failure = new Error("the reservation file could not be written");
  let saving = false;
  const retiring: string[] = [];
  const calls: string[] = [];
  const handoffs: string[] = [];
  const warnings: unknown[] = [];
  const client = {
    recoverMessageDelivery: async (id: string) => {
      calls.push(`recover ${id}`);
      return id === legacy
        ? { message_id: id, body: "stored", delivery: "steer" }
        : acceptedAnswer(id, { write_receipt: "written" });
    },
    confirmMessageDeliveryWritten: async (id: string) => {
      calls.push(`written ${id}`);
    },
  } as unknown as DispatchClient;
  const pass = () =>
    recoverReservations({
      state: {
        ...reservations.state,
        retireReservation: (key) => {
          retiring.push(key);
          if (!saving) throw failure;
          return reservations.state.retireReservation(key);
        },
      },
      commandRunning: () => false,
      actorId: SESSION,
      dispatch: async () => client,
      recovery: {
        kind: "handoff",
        handoff: async (accepted) => {
          handoffs.push(accepted.turn.messageId);
        },
      },
      withdrawals: {
        withdrawn: () => false,
        now: () => 0,
        stopAnswerDue: () => undefined,
        answer: async (delivery) => {
          calls.push(`reply ${delivery.id}`);
        },
        answered: async (key) => {
          calls.push(`answered ${key}`);
        },
      },
      warn: (id, error) => {
        warnings.push([id, error]);
      },
    });
  await pass();
  expect(calls).toEqual([`recover ${legacy}`, `recover ${written}`]);
  expect(retiring).toEqual([legacyKey]);
  expect(warnings).toEqual([[legacy, failure]]);
  expect([...reservations.reserved]).toEqual([legacyKey]);
  expect(reservations.retired).toEqual([]);
  expect(reservations.confirmed).toEqual([writtenKey]);
  saving = true;
  await pass();
  expect(calls).toEqual([`recover ${legacy}`, `recover ${written}`, `recover ${legacy}`]);
  expect(retiring).toEqual([legacyKey, legacyKey]);
  expect(warnings).toEqual([[legacy, failure]]);
  expect([...reservations.reserved]).toEqual([]);
  expect(reservations.retired).toEqual([legacyKey]);
  expect(reservations.confirmed).toEqual([writtenKey]);
  expect(handoffs).toEqual([]);
});

test("once its unaccepted path is settled, neither heartbeat passes nor a frame ask Dispatch to recover the attempt again", async () => {
  for (const firstAcceptFails of [false, true]) {
    const message = crypto.randomUUID();
    let failing = firstAcceptFails;
    const session = reservedSession({
      message,
      recover: () => {
        throw noAcceptance();
      },
      accept: () => {
        if (!failing) return acceptedAnswer(message);
        failing = false;
        throw new Error("the accept timed out");
      },
    });
    for (let pass = 0; pass < 4; pass++) await session.recover();
    const settling = firstAcceptFails
      ? ["recover", "accept", "recover", "accept"]
      : ["recover", "accept"];
    expect(session.calls).toEqual(settling);
    expect([...session.reserved]).toEqual([session.key]);
    expect((await session.frame())?.turn.body).toBe("stored");
    await session.recover();
    expect(session.calls).toEqual([...settling, "accept"]);
  }
});

test("a settled unaccepted path still confirms its native write, retrying a failed confirmation with no recovery read", async () => {
  const message = crypto.randomUUID();
  const key = `${message}#1`;
  const calls: string[] = [];
  let native = false;
  let confirmationFails = true;
  const reserved = new Set([key]);
  const warnings: unknown[] = [];
  const state: UserTurnReservations = {
    receiptAttempts: () => [...reserved],
    retireReservation: (attempt) => {
      reserved.delete(attempt);
    },
    confirmReceipt: async (attempt) => {
      reserved.delete(attempt);
    },
    nativeWritten: () => native,
    settleNativeWrite: async (attempt, confirm) => {
      await confirm();
      reserved.delete(attempt);
    },
  };
  const client = {
    recoverMessageDelivery: async () => {
      calls.push("recover");
      throw noAcceptance();
    },
    acceptMessageDelivery: async () => {
      calls.push("accept");
      return acceptedAnswer(message);
    },
    confirmMessageDeliveryWritten: async () => {
      calls.push("written");
      if (confirmationFails) {
        confirmationFails = false;
        throw new Error("the written receipt timed out");
      }
      return acceptedAnswer(message, { write_receipt: "written" });
    },
  } as unknown as DispatchClient;
  const pass = () =>
    recoverReservations({
      state,
      commandRunning: () => false,
      actorId: SESSION,
      dispatch: async () => client,
      recovery: { kind: "native-only" },
      warn: (_id, error) => {
        warnings.push(error);
      },
    });
  await pass();
  expect(calls).toEqual(["recover", "accept"]);
  native = true;
  await pass();
  expect(calls).toEqual(["recover", "accept", "written"]);
  expect([...reserved]).toEqual([key]);
  expect(warnings).toHaveLength(1);
  await pass();
  await pass();
  expect(calls).toEqual(["recover", "accept", "written", "written"]);
  expect(reserved.size).toBe(0);
});

test("a queued recovery reads the required running-command predicate only under its owner", async () => {
  const key = `${MESSAGE}#1`;
  const reservations = memoryReservations([key]);
  const release = Promise.withResolvers<void>();
  let running = false;
  const reads: boolean[] = [];
  const ended: Promise<void>[] = [];
  const owner = actOnAttempt(key, () => release.promise);
  try {
    await recoverReservations({
      state: reservations.state,
      actorId: SESSION,
      dispatch: async () => {
        throw new Error("a running command must not recover");
      },
      recovery: { kind: "native-only" },
      commandRunning: () => {
        reads.push(running);
        return running;
      },
      queued: (step) => ended.push(step.ended),
      warn: (_id, error) => {
        throw error;
      },
    });
    expect(ended).toHaveLength(1);
    expect(reads).toEqual([]);
    running = true;
  } finally {
    release.resolve();
    await owner;
  }
  await Promise.all(ended);
  expect(reads).toEqual([true]);
  expect([...reservations.reserved]).toEqual([key]);
});

const CREATED_AT = "2026-12-15T12:11:10.405741Z";

function handledDispatch(
  order: string[],
  input: {
    readonly acceptance: "legacy" | "receipt" | "none";
    readonly recoverFails?: Error;
    readonly acceptRepeats?: true;
    readonly answer?: Record<string, unknown>;
    readonly attempt?: Record<string, unknown>;
    readonly deliveries?: readonly object[];
    readonly replies?: readonly object[];
    readonly createdAt?: string;
    readonly threadFails?: true;
  }
): () => Promise<DispatchClient> {
  const replyId = input.attempt?.["reply_id"] ?? null;
  const acceptance = (id: string, attempt: number) => ({
    accepted_as: "user_turn",
    attempt,
    body: "stored words",
    delivery: "steer",
    message_id: id,
    reply_id: replyId,
    ...(replyId === null ? {} : { answered: true }),
    ...(input.acceptance === "receipt" ? { write_receipt: "pending" } : {}),
    ...input.answer,
  });
  return async () =>
    ({
      acceptMessageDelivery: async (id: string, attempt: number) => {
        order.push(`accept:${id}#${attempt}`);
        if (input.acceptRepeats) return acceptance(id, attempt);
        return { body: "Ship it.", delivery: "steer", message_id: id };
      },
      recoverMessageDelivery: async (
        id: string,
        attempt: number,
        _body: unknown,
        options?: { readonly beforeFirstSend?: () => void }
      ) => {
        options?.beforeFirstSend?.();
        order.push(`recover:${id}#${attempt}`);
        if (input.recoverFails !== undefined) throw input.recoverFails;
        if (input.acceptance === "none") {
          throw new DispatchServiceError(
            "RECOVER_NO_ACCEPTANCE",
            409,
            "this session has no acceptance of this attempt to recover"
          );
        }
        return acceptance(id, attempt);
      },
      getMessageThread: async (id: string) => {
        order.push(`thread:${id}`);
        if (input.threadFails) {
          throw new DispatchServiceError("INTERNAL", 503, "Dispatch could not read the thread");
        }
        return {
          message: {
            id,
            created_at: input.createdAt ?? CREATED_AT,
            deliveries: input.deliveries ?? [
              {
                attempt: 1,
                state: "sent",
                reply_id: null,
                created_at: input.createdAt ?? CREATED_AT,
                ...input.attempt,
              },
            ],
          },
          replies: input.replies ?? [],
        };
      },
    }) as unknown as DispatchClient;
}

const movedReply = {
  id: "moved-reply",
  author: { id: SESSION, kind: "session" },
  body: MOVED_ACCEPTED_SEND_REPLY,
  in_reply_to: MESSAGE,
};

const handledBeforeReceipts = (key: string): boolean => key === `${MESSAGE}#1`;

const recordBeforeReceipts = async (key: string): Promise<void> => {
  throw new Error(`a frame recorded ${key} handled before receipts`);
};

const noRowOfWords = async (): Promise<HandledSendWords> => "absent";

function expectHandledOutcome(words: "absent" | "row", accepted: unknown, order: string[]): void {
  if (words === "absent") {
    expect(accepted).toMatchObject({
      receipt: "legacy",
      turn: { body: "stored words", messageId: MESSAGE, mode: "steer" },
    });
  } else {
    expect(accepted).toBe("cannot-tell");
  }
  expect(order).toEqual([`recover:${MESSAGE}#1`, `thread:${MESSAGE}`]);
}

const HANDLED_WORDS = ["absent", "row"] as const;

test("a handled attempt an earlier release accepted and answered only with this session's moved-Send reply becomes the person's turn, from recovery alone, where the host holds no row of its words, and cannot be told where a row holds them", async () => {
  for (const words of HANDLED_WORDS) {
    const asked: unknown[] = [];
    const session = host({ handledAlready: [`${MESSAGE}#1`] });
    const accepted = await acceptUserTurn({
      rendered: renderInbound(personSends("frame words"), SESSION, DIRECT),
      ...session,
      dispatch: handledDispatch(session.order, {
        acceptance: "legacy",
        attempt: { reply_id: movedReply.id },
        replies: [movedReply],
      }),
      handledSends: {
        handledBeforeReceipts,
        recordBeforeReceipts,
        words: async (...args) => {
          asked.push(args);
          return words;
        },
      },
    });

    expect(asked).toEqual([["stored words", Date.parse(CREATED_AT), MESSAGE]]);
    expectHandledOutcome(words, accepted, session.order);
  }
});

test("a handled attempt an earlier release accepted, answered only with this session's moved-Send reply or not at all, is taken as it stands where the host recorded its Send delivered", async () => {
  for (const answer of [{ attempt: { reply_id: movedReply.id }, replies: [movedReply] }, {}]) {
    const session = host({ handledAlready: [`${MESSAGE}#1`] });
    const accepted = await acceptUserTurn({
      rendered: renderInbound(personSends("frame words"), SESSION, DIRECT),
      ...session,
      dispatch: handledDispatch(session.order, { acceptance: "legacy", ...answer }),
      handledSends: {
        handledBeforeReceipts,
        recordBeforeReceipts,
        words: async (): Promise<HandledSendWords> => "delivered",
      },
    });

    expect(accepted).toBe("taken");
    expect(session.order).toEqual([`recover:${MESSAGE}#1`, `thread:${MESSAGE}`]);
    expect(session.refusals).toEqual([]);
  }
});

test("a handled attempt an earlier release accepted that Dispatch holds no answer of becomes the turn where the host holds no row of its words, and cannot be told where a row holds them", async () => {
  for (const words of HANDLED_WORDS) {
    const asked: unknown[] = [];
    const session = host({ handledAlready: [`${MESSAGE}#1`] });
    const accepted = await acceptUserTurn({
      rendered: renderInbound(personSends("frame words"), SESSION, DIRECT),
      ...session,
      dispatch: handledDispatch(session.order, { acceptance: "legacy" }),
      handledSends: {
        handledBeforeReceipts,
        recordBeforeReceipts,
        words: async (...args) => {
          asked.push(args);
          return words;
        },
      },
    });

    expect(asked).toEqual([["stored words", Date.parse(CREATED_AT), MESSAGE]]);
    expectHandledOutcome(words, accepted, session.order);
  }
});

test("a handled attempt an earlier release accepted and answered only with this session's moved-Send reply, or not at all, stays unresolved while the host cannot read its record of the words, and the first good read decides it", async () => {
  for (const answer of [
    { attempt: { reply_id: movedReply.id }, replies: [movedReply] },
    { attempt: {}, replies: [] },
  ]) {
    for (const decided of ["absent", "row"] as const) {
      const reads: HandledSendWords[] = ["unread", decided];
      const session = host({ handledAlready: [`${MESSAGE}#1`] });
      const frame = () =>
        acceptUserTurn({
          rendered: renderInbound(personSends("frame words"), SESSION, DIRECT),
          ...session,
          dispatch: handledDispatch(session.order, { acceptance: "legacy", ...answer }),
          handledSends: {
            handledBeforeReceipts,
            recordBeforeReceipts,
            words: async () => reads.shift() ?? "unread",
          },
        });

      const undecided = await frame().then(
        () => undefined,
        (error: unknown) => error
      );
      expect(undecided).toBeInstanceOf(UserTurnUndecidedError);
      expect((undecided as Error).message).toContain(
        "this session's record of the Send's words cannot be read"
      );
      expect(session.order).toEqual([`recover:${MESSAGE}#1`, `thread:${MESSAGE}`]);
      expect(session.refusals).toEqual([]);

      session.order.splice(0);
      expectHandledOutcome(decided, await frame(), session.order);
      expect(reads).toEqual([]);
    }
  }
});

test("a handled attempt whose frame carries a cut body is read in the host's record by the whole body Dispatch stored, and a row of it makes the Send one that cannot be told", async () => {
  const asked: unknown[] = [];
  const session = host({ handledAlready: [`${MESSAGE}#1`] });
  const accepted = await acceptUserTurn({
    rendered: renderInbound(personSends("stored wo", { cut: true }), SESSION, DIRECT),
    ...session,
    dispatch: handledDispatch(session.order, {
      acceptance: "legacy",
      attempt: { reply_id: movedReply.id },
      replies: [movedReply],
    }),
    handledSends: {
      handledBeforeReceipts,
      recordBeforeReceipts,
      words: async (...args) => {
        asked.push(args);
        return "row";
      },
    },
  });

  expect(asked).toEqual([["stored words", Date.parse(CREATED_AT), MESSAGE]]);
  expectHandledOutcome("row", accepted, session.order);
});

test("a handled attempt Dispatch holds answered with the cannot-tell reason cannot be told, and the host's record is not read", async () => {
  const asked: unknown[] = [];
  const session = host({ handledAlready: [`${MESSAGE}#1`] });
  const accepted = await acceptUserTurn({
    rendered: renderInbound(personSends("frame words"), SESSION, DIRECT),
    ...session,
    dispatch: handledDispatch(session.order, {
      acceptance: "legacy",
      attempt: { reply_reason: "transcript_unread" },
    }),
    handledSends: {
      handledBeforeReceipts,
      recordBeforeReceipts,
      words: async (...args) => {
        asked.push(args);
        return "absent";
      },
    },
  });

  expect(asked).toEqual([]);
  expectHandledOutcome("row", accepted, session.order);
});

function handledFrame(
  dispatch: (order: string[]) => () => Promise<DispatchClient | undefined>,
  options: {
    readonly words?: () => Promise<HandledSendWords>;
    readonly checkRecipient?: () => void;
  } = {}
) {
  const session = host({ handledAlready: [`${MESSAGE}#1`] });
  const frame = acceptUserTurn({
    rendered: renderInbound(personSends("frame words"), SESSION, DIRECT),
    ...session,
    ...(options.checkRecipient === undefined ? {} : { checkRecipient: options.checkRecipient }),
    dispatch: dispatch(session.order),
    handledSends: {
      handledBeforeReceipts,
      recordBeforeReceipts,
      words: options.words ?? noRowOfWords,
    },
  });
  return { frame, session };
}

const legacy =
  (input: Omit<Parameters<typeof handledDispatch>[1], "acceptance"> = {}) =>
  (order: string[]) =>
    handledDispatch(order, { acceptance: "legacy", ...input });

const handedOrCarded = (order: readonly string[]): string[] =>
  order.filter((step) => step.startsWith("accept:") || step === "warn:handled");

test.each([
  [
    "Dispatch's client cannot be made",
    () => async () => {
      throw new Error("the Dispatch config cannot be read");
    },
    noRowOfWords,
  ],
  [
    "recovery fails",
    legacy({
      recoverFails: new DispatchServiceError("INTERNAL", 503, "Dispatch could not recover it"),
    }),
    noRowOfWords,
  ],
  [
    "recovery answers without the stored body",
    legacy({ answer: { body: undefined } }),
    noRowOfWords,
  ],
  [
    "recovery answers for another message",
    legacy({ answer: { message_id: "55555555-5555-4555-8555-555555555555" } }),
    noRowOfWords,
  ],
  ["Dispatch's thread cannot be read", legacy({ threadFails: true }), noRowOfWords],
  ["Dispatch's thread shows no such attempt", legacy({ deliveries: [] }), noRowOfWords],
  [
    "Dispatch's thread gives the message no time",
    legacy({ createdAt: "not a time" }),
    noRowOfWords,
  ],
  [
    "Dispatch's thread lacks the reply the attempt names",
    legacy({ attempt: { reply_id: movedReply.id }, replies: [] }),
    noRowOfWords,
  ],
  [
    "the host's record of the words fails",
    legacy(),
    async (): Promise<HandledSendWords> => {
      throw new Error("the transcript reader failed");
    },
  ],
] as const)(
  "a handled attempt an earlier release accepted stays undecided, with no card and no turn, where %s",
  async (_name, dispatch, words) => {
    const { frame, session } = handledFrame(dispatch, { words });

    await expect(frame).rejects.toBeInstanceOf(UserTurnUndecidedError);
    expect(handedOrCarded(session.order)).toEqual([]);
    expect(session.refusals).toEqual([]);
  }
);

test.each([
  ["ACCEPT_ALREADY_ACCEPTED", 409, "settled"],
  ["MESSAGE_NOT_FOUND", 404, "settled"],
  ["ACCEPT_FORBIDDEN", 403, "undecided"],
] as const)(
  "a handled attempt whose recovery Dispatch refuses with %s comes to what that refusal shows",
  async (code, status, outcome) => {
    const { frame, session } = handledFrame(
      legacy({ recoverFails: new DispatchServiceError(code, status, `refused: ${code}`) })
    );

    if (outcome === "settled") {
      expect(await frame).toBe("settled");
      expect(session.order).toEqual([`recover:${MESSAGE}#1`, "warn:failed"]);
    } else {
      await expect(frame).rejects.toBeInstanceOf(UserTurnUndecidedError);
      expect(session.order).toEqual([`recover:${MESSAGE}#1`]);
    }
  }
);

test.each([
  ["a Stop withdrew it", legacy({ attempt: { withdrawn_at: "2026-12-15T12:11:12Z" } }), true],
  ["it failed", legacy({ attempt: { state: "failed", error: "the session never took it" } }), true],
  [
    "another session's moved-Send reply answered it",
    legacy({
      attempt: { reply_id: movedReply.id },
      replies: [{ ...movedReply, author: { id: "ses_other", kind: "session" } }],
    }),
    true,
  ],
  [
    "this session's own reply answered it",
    legacy({
      attempt: { reply_id: movedReply.id },
      replies: [{ ...movedReply, body: "Shipped." }],
    }),
    true,
  ],
  [
    "an error reply of another reason answered it",
    legacy({ attempt: { reply_reason: "another" } }),
    true,
  ],
  [
    "a release with write receipts accepted it",
    (order: string[]) => handledDispatch(order, { acceptance: "receipt" }),
    false,
  ],
] as const)(
  "a handled attempt an earlier release accepted runs in no form where %s",
  async (_name, dispatch, threadRead) => {
    const { frame, session } = handledFrame(dispatch);

    expect(await frame).toBe("settled");
    expect(session.order).toEqual(
      threadRead ? [`recover:${MESSAGE}#1`, `thread:${MESSAGE}`] : [`recover:${MESSAGE}#1`]
    );
  }
);

test.each([
  [
    "Dispatch's acceptance is no user turn",
    legacy({ answer: { accepted_as: null } }),
    [`recover:${MESSAGE}#1`, "warn:handled"],
    noRowOfWords,
  ],
  [
    "the host's record can match nothing of the Send",
    legacy(),
    [`recover:${MESSAGE}#1`, `thread:${MESSAGE}`, "warn:handled"],
    async (): Promise<HandledSendWords> => "unmatchable",
  ],
  ["the session has no Dispatch", () => async () => undefined, ["warn:handled"], noRowOfWords],
] as const)(
  "a handled attempt an earlier release accepted keeps its card where %s",
  async (_name, dispatch, order, words) => {
    const { frame, session } = handledFrame(dispatch, { words });

    expect(await frame).toBeUndefined();
    expect(session.order).toEqual([...order]);
  }
);

function newPodFrame(
  input: Omit<Parameters<typeof handledDispatch>[1], "acceptance" | "acceptRepeats"> & {
    readonly acceptance?: "legacy" | "receipt";
  },
  words: HandledSendRecovery["words"],
  session = host(),
  beforeReceipts = new Set<string>()
) {
  const frame = acceptUserTurn({
    rendered: renderInbound(personSends("frame words"), SESSION, DIRECT),
    ...session,
    dispatch: handledDispatch(session.order, {
      acceptance: "legacy",
      acceptRepeats: true,
      ...input,
    }),
    handledSends: recordedBeforeReceipts(session.order, beforeReceipts, words),
  });
  return { frame, session, beforeReceipts };
}

function recordedBeforeReceipts(
  order: string[],
  beforeReceipts: Set<string>,
  words: HandledSendRecovery["words"]
): HandledSendRecovery {
  return {
    handledBeforeReceipts: (key) => beforeReceipts.has(key),
    recordBeforeReceipts: async (key) => {
      order.push(`record:${key}`);
      beforeReceipts.add(key);
    },
    words,
  };
}

const ownMovedReply = { attempt: { reply_id: movedReply.id }, replies: [movedReply] };

const storedTurn = {
  receipt: "legacy",
  turn: { body: "stored words", messageId: MESSAGE, mode: "steer" },
};

test("a first accept Dispatch answers with an earlier release's acceptance naming this session's moved-Send reply makes the person's turn where the host holds no row of its words, and cannot be told where a row holds them", async () => {
  for (const words of HANDLED_WORDS) {
    const asked: unknown[] = [];
    const { frame, session, beforeReceipts } = newPodFrame(ownMovedReply, async (...args) => {
      asked.push(args);
      return words;
    });

    const accepted = await frame;
    if (words === "absent") expect(accepted).toMatchObject(storedTurn);
    else expect(accepted).toBe("cannot-tell");
    expect(asked).toEqual([["stored words", Date.parse(CREATED_AT), MESSAGE]]);
    expect(session.order).toEqual([
      `handle:${MESSAGE}#1`,
      `accept:${MESSAGE}#1`,
      `record:${MESSAGE}#1`,
      `thread:${MESSAGE}`,
    ]);
    expect([...beforeReceipts]).toEqual([`${MESSAGE}#1`]);
    expect(session.refusals).toEqual([]);
  }
});

test.each([
  [
    "another session's moved-Send reply answered it",
    {
      ...ownMovedReply,
      replies: [{ ...movedReply, author: { id: "ses_other", kind: "session" } }],
    },
    true,
  ],
  [
    "this session's own reply answered it",
    { ...ownMovedReply, replies: [{ ...movedReply, body: "Shipped." }] },
    true,
  ],
  [
    "a release with write receipts accepted it",
    { ...ownMovedReply, acceptance: "receipt" as const },
    false,
  ],
] as const)(
  "a first accept Dispatch answers with an earlier acceptance settles where %s",
  async (_name, input, earlier) => {
    const { frame, session } = newPodFrame(input, noRowOfWords);

    expect((await frame) as unknown).toMatchObject({ receipt: "settled" });
    expect(session.order).toEqual([
      `handle:${MESSAGE}#1`,
      `accept:${MESSAGE}#1`,
      ...(earlier ? [`record:${MESSAGE}#1`, `thread:${MESSAGE}`] : []),
    ]);
  }
);

test("a first accept Dispatch answers with an earlier release's acceptance naming this session's moved-Send reply settles where the host reads no record of what reached it", async () => {
  const session = host();
  const accepted = await acceptUserTurn({
    rendered: renderInbound(personSends("frame words"), SESSION, DIRECT),
    ...session,
    dispatch: handledDispatch(session.order, {
      acceptance: "legacy",
      acceptRepeats: true,
      ...ownMovedReply,
    }),
  });

  expect(taken(accepted)?.receipt).toBe("settled");
  expect(session.order).toEqual([`handle:${MESSAGE}#1`, `accept:${MESSAGE}#1`]);
});

test.each([
  ["Dispatch's thread cannot be read", { threadFails: true as const }, noRowOfWords],
  [
    "the host's record of the words cannot be read",
    {},
    async (): Promise<HandledSendWords> => "unread",
  ],
] as const)(
  "a first accept Dispatch answers with an earlier release's acceptance naming this session's moved-Send reply stays undecided where %s, and the next frame's good read decides it after a restart",
  async (_name, failing, words) => {
    const { frame, session, beforeReceipts } = newPodFrame({ ...ownMovedReply, ...failing }, words);

    await expect(frame).rejects.toBeInstanceOf(UserTurnUndecidedError);
    expect(session.order).toEqual([
      `handle:${MESSAGE}#1`,
      `accept:${MESSAGE}#1`,
      `record:${MESSAGE}#1`,
      `thread:${MESSAGE}`,
    ]);
    expect(session.refusals).toEqual([]);

    resetUserTurnAcceptsForTests();
    session.order.splice(0);
    const next = newPodFrame(ownMovedReply, noRowOfWords, session, beforeReceipts);
    expect((await next.frame) as unknown).toMatchObject(storedTurn);
    expect(session.order).toEqual([`recover:${MESSAGE}#1`, `thread:${MESSAGE}`]);
  }
);

function lostAcceptReservation(native = false) {
  const key = `${MESSAGE}#1`;
  const reserved = new Set([key]);
  const ended: string[] = [];
  const state: UserTurnReservations = {
    receiptAttempts: () => [...reserved],
    retireReservation: (attempt) => {
      reserved.delete(attempt);
      ended.push(`retired:${attempt}`);
    },
    nativeWritten: () => native,
    confirmReceipt: async (attempt) => {
      reserved.delete(attempt);
      ended.push(`confirmed:${attempt}`);
    },
    settleNativeWrite: async (attempt) => {
      reserved.delete(attempt);
      ended.push(`settled:${attempt}`);
    },
  };
  return { key, state, ended };
}

function passOverLostAccept(
  state: UserTurnReservations,
  order: string[],
  options: Partial<Parameters<typeof recoverReservations>[0]> = {}
): Promise<void> {
  return recoverReservations({
    state,
    actorId: SESSION,
    dispatch: handledDispatch(order, { acceptance: "legacy", ...ownMovedReply }),
    recovery: { kind: "native-only" },
    commandRunning: () => false,
    warn: (_id, error) => {
      throw error;
    },
    ...options,
  });
}

test("a recovery pass Dispatch answers with an earlier release's acceptance naming this session's moved-Send reply leaves the Send to its frame, which makes the person's turn", async () => {
  const { key, state, ended } = lostAcceptReservation();
  const session = host({ handledAlready: [key] });
  const beforeReceipts = new Set<string>();
  const recorded = recordedBeforeReceipts(session.order, beforeReceipts, noRowOfWords);

  await passOverLostAccept(state, session.order, {
    recordBeforeReceipts: recorded.recordBeforeReceipts,
  });
  expect(session.order).toEqual([`recover:${MESSAGE}#1`, `record:${key}`]);
  expect(ended).toEqual([`retired:${key}`]);

  session.order.splice(0);
  const accepted = await acceptUserTurn({
    rendered: renderInbound(personSends("frame words"), SESSION, DIRECT),
    ...session,
    dispatch: handledDispatch(session.order, { acceptance: "legacy", ...ownMovedReply }),
    handledSends: recorded,
  });
  expect(accepted as unknown).toMatchObject(storedTurn);
  expect(session.order).toEqual([`recover:${MESSAGE}#1`, `thread:${MESSAGE}`]);
});

test.each([
  ["the host records no attempt handled before receipts", false, false, "confirmed"],
  ["the host holds the Send's native write", true, true, "settled"],
  ["a Stop withdrew the Send", true, false, "confirmed"],
] as const)(
  "a recovery pass Dispatch answers with an earlier release's acceptance naming this session's moved-Send reply settles it where %s",
  async (name, records, native, end) => {
    const { key, state, ended } = lostAcceptReservation(native);
    const order: string[] = [];
    const withdrawn = name === "a Stop withdrew the Send";

    await passOverLostAccept(state, order, {
      ...(records
        ? {
            recordBeforeReceipts: async (attempt: string) => {
              order.push(`record:${attempt}`);
            },
          }
        : {}),
      ...(withdrawn
        ? {
            withdrawals: {
              withdrawn: () => true,
              now: () => 0,
              stopAnswerDue: () => undefined,
              answer: async () => {
                throw new Error("no Stop's answer is owed");
              },
              answered: async () => {
                throw new Error("no Stop's answer is owed");
              },
            },
          }
        : {}),
    });
    expect(order).toEqual([`recover:${MESSAGE}#1`]);
    expect(ended).toEqual([`${end}:${key}`]);
  }
);

test.each([
  ["before Dispatch is asked", 1, legacy()],
  ["once Dispatch's client is made", 2, legacy()],
  ["as recovery is about to ask", 3, legacy()],
  [
    "as the accept of a Send never accepted is about to be made",
    4,
    (order: string[]) => unacceptedDispatch(order),
  ],
] as const)(
  "a handled attempt whose recipient check fails %s runs in no form here, says why, and rejects with the check's error",
  async (_name, failsFrom, dispatch) => {
    const moved = new Error("the delivery names session ses_pi, and this process serves ses_new");
    let checks = 0;
    const { frame, session } = handledFrame(dispatch, {
      checkRecipient: () => {
        checks += 1;
        if (checks >= failsFrom) throw moved;
      },
    });

    await expect(frame).rejects.toBe(moved);
    expect(handedOrCarded(session.order)).toEqual([]);
    expect(session.refusals).toEqual([
      {
        delivery: expect.objectContaining({ id: MESSAGE, attempt: 1 }),
        error: moved,
        reason: "failed",
      },
    ]);
  }
);

function unacceptedDispatch(
  order: string[],
  input: {
    readonly attempt?: Record<string, unknown>;
    readonly deliveries?: readonly object[];
    readonly createdAt?: string;
    readonly accept?: () => unknown;
    readonly accepts?: unknown[];
    readonly threadFails?: () => boolean;
  } = {}
): () => Promise<DispatchClient> {
  return async () =>
    ({
      acceptMessageDelivery: async (...args: AcceptArgs) => {
        const [id, attempt, , options] = args;
        order.push(`accept:${id}#${attempt}`);
        input.accepts?.push(options);
        if (input.accept !== undefined) return input.accept();
        return {
          accepted_as: "user_turn",
          attempt,
          body: "stored words",
          delivery: "steer",
          message_id: id,
          write_receipt: "pending",
        };
      },
      recoverMessageDelivery: async (id: string, attempt: number) => {
        order.push(`recover:${id}#${attempt}`);
        throw new DispatchServiceError(
          "RECOVER_NO_ACCEPTANCE",
          409,
          "this session has no acceptance of this attempt to recover"
        );
      },
      getMessageThread: async (id: string) => {
        order.push(`thread:${id}`);
        if (input.threadFails?.() === true) {
          throw new DispatchServiceError("INTERNAL", 503, "Dispatch could not read the thread");
        }
        return {
          message: {
            id,
            body: "stored words",
            created_at: input.createdAt ?? CREATED_AT,
            deliveries: input.deliveries ?? [
              {
                attempt: 1,
                session_id: SESSION,
                state: "sent",
                reply_id: null,
                accepted_at: null,
                accepted_as: null,
                created_at: CREATED_AT,
                ...input.attempt,
              },
            ],
          },
          replies: [],
        };
      },
    }) as unknown as DispatchClient;
}

test("a handled attempt Dispatch holds never accepted and unanswered becomes the person's turn from one accept that states it was handled, where the host holds no row of its words, and cannot be told where a row holds them", async () => {
  for (const words of ["absent", "row"] as const) {
    const asked: unknown[] = [];
    const accepts: unknown[] = [];
    const session = host({ handledAlready: [`${MESSAGE}#1`] });
    const accepted = await acceptUserTurn({
      rendered: renderInbound(personSends("frame words"), SESSION, DIRECT),
      ...session,
      recordsHandoff: () => true,
      dispatch: unacceptedDispatch(session.order, { accepts }),
      handledSends: {
        handledBeforeReceipts,
        recordBeforeReceipts,
        words: async (...args) => {
          asked.push(args);
          return words;
        },
      },
    });

    expect(asked).toEqual([["stored words", Date.parse(CREATED_AT), MESSAGE]]);
    if (words === "row") {
      expect(accepted).toBe("cannot-tell");
      expect(session.order).toEqual([`recover:${MESSAGE}#1`, `thread:${MESSAGE}`]);
      expect(accepts).toEqual([]);
      continue;
    }
    expect(accepted).toMatchObject({
      receipt: "unwritten",
      turn: { body: "stored words", messageId: MESSAGE, mode: "steer" },
    });
    expect(session.order).toEqual([
      `recover:${MESSAGE}#1`,
      `thread:${MESSAGE}`,
      `handle:${MESSAGE}#1`,
      `accept:${MESSAGE}#1`,
    ]);
    expect(accepts).toEqual([
      expect.objectContaining({
        writeReceipt: "required",
        handoff: "required",
        handled: "before_receipts",
      }),
    ]);
  }
});

for (const reason of ["behind_bridge_hold", "before_receipts"] as const) {
  for (const retry of ["a redelivered frame", "a recovery pass"] as const) {
    test(`a late first accept stating ${reason} that Dispatch fails uncommitted states it again on ${retry}'s accept, and the Send becomes the person's turn`, async () => {
      const key = `${MESSAGE}#1`;
      const order: string[] = [];
      const accepts: { readonly handled?: string }[] = [];
      const dispatch = unacceptedDispatch(order, {
        accepts,
        accept: () => {
          if (accepts.length === 1) {
            throw new DispatchServiceError("INTERNAL", 503, "Dispatch could not take the accept");
          }
          if (accepts.at(-1)?.handled === undefined) {
            throw new DispatchServiceError(
              "ACCEPT_STALE",
              409,
              "attempt 1 was requested more than a minute ago"
            );
          }
          return acceptedAnswer(MESSAGE, { body: "stored words" });
        },
      });
      const session = host({ handledAlready: reason === "before_receipts" ? [key] : [] });
      const reserved = new Map<string, LateAcceptReason | undefined>();
      const reservations = {
        canRecover: (attempt: string) => reserved.has(attempt),
        handle: (attempt: string, delivery: DispatchDelivery, late?: LateAcceptReason) => {
          session.handle(attempt, delivery);
          reserved.set(attempt, late ?? reserved.get(attempt));
        },
        lateAccept: (attempt: string) => reserved.get(attempt),
        retireReservation: (attempt: string) => {
          reserved.delete(attempt);
        },
      };
      const storedAtMs = ACCEPT_AT - 115_000;
      const frame = (delivered: number, received: number) =>
        acceptUserTurn({
          ...session,
          ...reservations,
          dispatch,
          rendered: renderInbound(personSends("frame words"), SESSION, DIRECT),
          frame: {
            storedAt: new Date(storedAtMs).toISOString(),
            storedAtMs,
            delivered,
            receivedAtMonotonicMs: ACCEPT_AT_MONOTONIC - received,
          },
          bridgeHeld: (from, to) =>
            reason === "behind_bridge_hold" && ACCEPT_AT - 125_000 <= from && to <= ACCEPT_AT,
          handledSends: {
            handledBeforeReceipts: (attempt) =>
              reason === "before_receipts" && handledBeforeReceipts(attempt),
            recordBeforeReceipts,
            words: noRowOfWords,
          },
        });
      const wall = spyOn(Date, "now").mockImplementation(() => ACCEPT_AT);
      const monotonic = spyOn(performance, "now").mockImplementation(() => ACCEPT_AT_MONOTONIC);
      try {
        await expect(frame(1, 1_000)).rejects.toBeInstanceOf(UserTurnAcceptanceUnresolvedError);
        expect(reserved.has(key)).toBe(true);
        order.length = 0;
        if (retry === "a redelivered frame") {
          expect(await frame(2, 0)).toMatchObject({
            receipt: "unwritten",
            turn: { body: "stored words", messageId: MESSAGE, mode: "steer" },
          });
        } else {
          const handoffs: string[] = [];
          const warnings: unknown[] = [];
          await recoverReservations({
            state: {
              ...memoryReservations([]).state,
              receiptAttempts: () => [...reserved.keys()],
              retireReservation: reservations.retireReservation,
              lateAccept: reservations.lateAccept,
            },
            commandRunning: () => false,
            actorId: SESSION,
            dispatch,
            recovery: {
              kind: "handoff",
              handoff: async (accepted) => {
                handoffs.push(accepted.turn.body);
              },
            },
            warn: (_id, error) => {
              warnings.push(error);
            },
          });
          expect(warnings).toEqual([]);
          expect(handoffs).toEqual(["stored words"]);
        }
      } finally {
        wall.mockRestore();
        monotonic.mockRestore();
      }
      expect(order).toEqual([`recover:${MESSAGE}#1`, `accept:${MESSAGE}#1`]);
      expect(accepts).toEqual([
        expect.objectContaining({ handled: reason }),
        expect.objectContaining({ handled: reason }),
      ]);
      expect([...reserved.keys()]).toEqual([key]);
    });
  }
}

test("a handled attempt Dispatch holds never accepted stays unresolved while the host cannot read its record of the words, and the first good read decides it", async () => {
  for (const decided of ["absent", "row"] as const) {
    const reads: HandledSendWords[] = ["unread", decided];
    const session = host({ handledAlready: [`${MESSAGE}#1`] });
    const frame = () =>
      acceptUserTurn({
        rendered: renderInbound(personSends("frame words"), SESSION, DIRECT),
        ...session,
        dispatch: unacceptedDispatch(session.order),
        handledSends: {
          handledBeforeReceipts,
          recordBeforeReceipts,
          words: async () => reads.shift() ?? "unread",
        },
      });

    const undecided = await frame().then(
      () => undefined,
      (error: unknown) => error
    );
    expect(undecided).toBeInstanceOf(UserTurnAcceptanceUnresolvedError);
    expect((undecided as Error).message).toContain(
      "this session's record of the Send's words cannot be read"
    );
    expect(session.order).toEqual([`recover:${MESSAGE}#1`, `thread:${MESSAGE}`]);
    expect(session.refusals).toEqual([]);

    const again = await frame();
    if (decided === "row") {
      expect(again).toBe("cannot-tell");
      expect(session.order.filter((step) => step.startsWith("accept:"))).toEqual([]);
    } else {
      expect(again).toMatchObject({ receipt: "unwritten", turn: { body: "stored words" } });
      expect(session.order.filter((step) => step.startsWith("accept:"))).toEqual([
        `accept:${MESSAGE}#1`,
      ]);
    }
  }
});

test.each([
  ["the host's record can match nothing of the Send", {}, "card", true],
  [
    "Dispatch shows the attempt another session's",
    { attempt: { session_id: "ses_other" } },
    "elsewhere",
    false,
  ],
  [
    "Dispatch shows it accepted since recovery asked",
    { attempt: { accepted_at: CREATED_AT, accepted_as: "user_turn" } },
    "undecided",
    false,
  ],
  ["a Stop withdrew it", { attempt: { withdrawn_at: CREATED_AT } }, "settled", false],
  ["it failed", { attempt: { state: "failed" } }, "settled", false],
  ["a reply answered it", { attempt: { reply_id: "a-reply" } }, "settled", false],
  [
    "an error reply of another reason answered it",
    { attempt: { reply_reason: "another" } },
    "settled",
    false,
  ],
  [
    "its cannot-tell reply answered it",
    { attempt: { reply_reason: "transcript_unread" } },
    "cannot-tell",
    false,
  ],
  ["Dispatch's thread shows no such attempt", { deliveries: [] }, "undecided", false],
  ["Dispatch's thread gives the message no time", { createdAt: "not a time" }, "undecided", false],
] as const)(
  "a handled attempt Dispatch holds never accepted comes to what its record shows where %s",
  async (_name, input, outcome, readsWords) => {
    let read = false;
    const { frame, session } = handledFrame((order) => unacceptedDispatch(order, input), {
      words: async () => {
        read = true;
        return outcome === "card" ? "unmatchable" : "absent";
      },
    });
    const reads = [`recover:${MESSAGE}#1`, `thread:${MESSAGE}`];

    switch (outcome) {
      case "undecided":
        await expect(frame).rejects.toBeInstanceOf(UserTurnUndecidedError);
        expect(session.order).toEqual(reads);
        break;
      case "card":
        expect(await frame).toBeUndefined();
        expect(session.order).toEqual([...reads, "warn:handled"]);
        break;
      case "elsewhere":
        expect(await frame).toBe("settled");
        expect(session.order).toEqual([...reads, "warn:failed"]);
        break;
      default:
        expect(await frame).toBe(outcome);
        expect(session.order).toEqual(reads);
    }
    expect(read).toBe(readsWords);
  }
);

test("a handled attempt Dispatch holds never accepted is accepted with the client its reads used", async () => {
  let made = 0;
  const { frame } = handledFrame((order) => {
    const client = unacceptedDispatch(order);
    return async () => {
      made += 1;
      if (made > 1) throw new Error("the Dispatch config cannot be read");
      return client();
    };
  });

  expect(await frame).toMatchObject({ receipt: "unwritten", turn: { body: "stored words" } });
  expect(made).toBe(1);
});

test.each([
  ["ACCEPT_FAILED", "settled"],
  ["ACCEPT_ALREADY_ACCEPTED", "settled"],
  ["ACCEPT_SUPERSEDED", "settled"],
  ["ACCEPT_STALE", "card"],
] as const)(
  "a handled attempt Dispatch holds never accepted whose accept Dispatch refuses with %s comes to what that refusal shows",
  async (code, outcome) => {
    const { frame, session } = handledFrame((order) =>
      unacceptedDispatch(order, {
        accept: () => {
          throw new DispatchServiceError(code, 409, `Dispatch refused the accept: ${code}`);
        },
      })
    );

    expect(await frame).toBe(outcome === "settled" ? "settled" : undefined);
    expect(session.order).toEqual([
      `recover:${MESSAGE}#1`,
      `thread:${MESSAGE}`,
      `handle:${MESSAGE}#1`,
      `accept:${MESSAGE}#1`,
      "warn:failed",
    ]);
  }
);

test("a handled attempt Dispatch holds no acceptance of stays unresolved while its thread cannot be read, and the first good read decides it once", async () => {
  let threads = 0;
  const session = host({ handledAlready: [`${MESSAGE}#1`] });
  const frame = () =>
    acceptUserTurn({
      rendered: renderInbound(personSends("frame words"), SESSION, DIRECT),
      ...session,
      dispatch: unacceptedDispatch(session.order, { threadFails: () => ++threads === 1 }),
      handledSends: { handledBeforeReceipts, recordBeforeReceipts, words: noRowOfWords },
    });

  const undecided = await frame().then(
    () => undefined,
    (error: unknown) => error
  );
  expect(undecided).toBeInstanceOf(UserTurnAcceptanceUnresolvedError);
  expect((undecided as Error).message).toContain("Dispatch could not read the thread");
  expect(session.order).toEqual([`recover:${MESSAGE}#1`, `thread:${MESSAGE}`]);
  expect(session.refusals).toEqual([]);

  expect(await frame()).toMatchObject({ receipt: "unwritten", turn: { body: "stored words" } });
  expect(session.order.filter((step) => step.startsWith("accept:"))).toEqual([
    `accept:${MESSAGE}#1`,
  ]);
});

test("a handled attempt's accept that Dispatch refuses for good keeps the card and says the refusal", async () => {
  const session = host({ handledAlready: [`${MESSAGE}#1`] });
  const accepted = await acceptUserTurn({
    rendered: renderInbound(personSends("frame words"), SESSION, DIRECT),
    ...session,
    dispatch: unacceptedDispatch(session.order, {
      accept: () => {
        throw new DispatchServiceError(
          "ACCEPT_STALE",
          409,
          "attempt 1 was requested more than a minute ago"
        );
      },
    }),
    handledSends: { handledBeforeReceipts, recordBeforeReceipts, words: noRowOfWords },
  });

  expect(accepted).toBeUndefined();
  expect(session.order).toEqual([
    `recover:${MESSAGE}#1`,
    `thread:${MESSAGE}`,
    `handle:${MESSAGE}#1`,
    `accept:${MESSAGE}#1`,
    "warn:failed",
  ]);
});

test("a handled attempt no release before write receipts handled keeps its card and asks Dispatch nothing", async () => {
  const asked: string[] = [];
  const session = host({ handledAlready: [`${MESSAGE}#1`] });
  const accepted = await acceptUserTurn({
    rendered: renderInbound(personSends("frame words"), SESSION, DIRECT),
    ...session,
    dispatch: handledDispatch(session.order, {
      acceptance: "legacy",
      attempt: { reply_id: movedReply.id },
      replies: [movedReply],
    }),
    handledSends: {
      recordBeforeReceipts,
      handledBeforeReceipts: (key) => {
        asked.push(key);
        return false;
      },
      words: noRowOfWords,
    },
  });

  expect(accepted).toBeUndefined();
  expect(asked).toEqual([`${MESSAGE}#1`]);
  expect(session.order).toEqual(["warn:handled"]);
});

test("a handled attempt answered only with this session's moved-Send reply, or not at all, becomes the turn however long before this host started Dispatch opened it", async () => {
  const createdAt = new Date(
    performance.timeOrigin - DELIVERY_DUPLICATE_WINDOW_MS + 60_000
  ).toISOString();
  for (const answer of [
    { attempt: { reply_id: movedReply.id }, replies: [movedReply] },
    { attempt: {}, replies: [] },
  ]) {
    const session = host({ handledAlready: [`${MESSAGE}#1`] });
    const accepted = await acceptUserTurn({
      rendered: renderInbound(personSends("frame words"), SESSION, DIRECT),
      ...session,
      dispatch: handledDispatch(session.order, { acceptance: "legacy", createdAt, ...answer }),
      handledSends: { handledBeforeReceipts, recordBeforeReceipts, words: noRowOfWords },
    });

    expect(accepted).toMatchObject({ receipt: "legacy", turn: { body: "stored words" } });
    expect(session.order).toEqual([`recover:${MESSAGE}#1`, `thread:${MESSAGE}`]);
  }
});

for (const [name, frame, limitMs] of [
  ["a direct message's take", personSends("Ship it?"), 10_000],
  ["a direct post's take", personPosts("Ship it?"), 18_750],
] as const) {
  // If this test fails because it is brittle, delete it.
  test(`${name} that Dispatch never answers ends after ${limitMs} ms with the resource's outcome`, async () => {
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
      }).then(
        (value) => value,
        (error: unknown) => error
      ).finally(() => {
        endedAt = performance.now() - started;
      });
      await turnsUntil("the take to be sent", () => sent.length === 1);
      await turnsUntil("the take to end", () => endedAt !== undefined, {
        each: () => jest.advanceTimersByTime(250),
      });

      const outcome = await settledInRealTime("the take's end", accepting);
      if (limitMs === USER_TURN_ACCEPT_TIMEOUT_MS.message) {
        expect(outcome).toBeInstanceOf(UserTurnAcceptanceUnresolvedError);
      } else {
        expect(outcome).toBeUndefined();
      }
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

    await expect(frameComes(0)).rejects.toBeInstanceOf(DispatchWriteUnsettledError);
    const first = kept;
    expect(first).toEqual({
      key: expect.any(String),
      proof: undefined,
      timing: { envoy_stored_at: storedAt, plugin_receipt_to_accept_ms: expect.any(Number) },
    });

    answer = noRoute;
    await expect(frameComes(500)).rejects.toBeInstanceOf(DispatchNoRouteError);
    expect(kept).toBe(first);
    await expect(frameComes(700, host({ dispatch }))).rejects.toBeInstanceOf(DispatchNoRouteError);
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

for (const legacy of [false, true]) {
  for (const refusal of [false, true]) {
    test(`replays a ${legacy ? "legacy" : "receipt-aware"} retained Send on old Dispatch and ${refusal ? "keeps the card on a definite refusal" : "takes the proved turn"}`, async () => {
      const storedAt = "2026-12-03T04:05:06.123456789Z";
      const proof = { token: "ABCDEFGHIJKLMNOPQRSTUVWXYZ", key: crypto.randomUUID() };
      const originalTiming = { envoy_stored_at: storedAt, plugin_receipt_to_accept_ms: 75 };
      let kept: RetainedUserTurnRequest | undefined = legacy
        ? { key: proof.key, proof: proof.token, timing: originalTiming }
        : undefined;
      let unavailable = !legacy;
      let recoveries = 0;
      let lookups = 0;
      let firstHandling = 0;
      const sent: { method: string | undefined; path: string; key: string | null; body: string }[] = [];
      const retained = {
        request: async (_delivery: DispatchDelivery, create?: () => RetainedUserTurnRequest) => {
          lookups += 1;
          kept ??= create?.();
          return kept;
        },
        forget: async () => { kept = undefined; },
      };
      const dispatch = async (deadlineMs: number) => new DispatchClient(
        "http://dispatch.test",
        bearerCredential("secret"),
        (async (input: string | URL | Request, init?: RequestInit) => {
          const url = new URL(String(input));
          if (url.pathname.endsWith("/recover")) {
            recoveries += 1;
            return new Response(null, { status: 404 });
          }
          const key = new Headers(init?.headers).get(IDEMPOTENCY_KEY_HEADER);
          sent.push({ method: init?.method, path: url.pathname + url.search, key, body: String(init?.body) });
          if (unavailable) throw new TypeError("the accept response was lost");
          const response = refusal
            ? Response.json(
                { code: "ACCEPT_ALREADY_ACCEPTED", error: "this attempt was already accepted" },
                { status: 409 }
              )
            : Response.json({
                accepted_as: "user_turn",
                accepted_at: storedAt,
                attempt: 1,
                body: "stored Send",
                delivery: "steer",
                message_id: MESSAGE,
                session_id: SESSION,
                ...(legacy ? {} : { write_receipt: "pending", handoff: "pending" }),
              });
          if (key !== null) response.headers.set(IDEMPOTENCY_KEY_HEADER, key);
          return response;
        }) as typeof fetch,
        { deadlineMs, writeRetry: { ...DISPATCH_WRITE_RETRY, pause: async () => undefined } }
      );
      const session = host({ dispatch });
      const key = `${MESSAGE}#1`;
      const rendered = renderInbound(personSends("frame text"), SESSION, DIRECT);
      const frame = {
        storedAt,
        receivedAtMonotonicMs: performance.now() - 5,
        claimFirstHandling: () => {
          firstHandling += 1;
          return proof;
        },
      };
      if (!legacy) {
        await expect(acceptUserTurn({
          ...session,
          rendered,
          frame,
          retained,
          recordsHandoff: () => true,
        })).rejects.toBeInstanceOf(UserTurnAcceptanceUnresolvedError);
        unavailable = false;
        expect(kept?.send).toEqual({ handoff: "required" });
      }
      const original = kept;
      const sentBeforeRecovery = sent.length;
      const lookupsBeforeRecovery = lookups;
      await recoverReservations({
        actorId: SESSION,
        dispatch: () => dispatch(USER_TURN_ACCEPT_TIMEOUT_MS.message),
        state: {
          receiptAttempts: () => [key],
          retireReservation: () => { throw new Error("startup retired the retained Send"); },
          confirmReceipt: async () => undefined,
          nativeWritten: () => false,
          settleNativeWrite: async () => undefined,
        },
        retained,
        commandRunning: () => false,
        recovery: { kind: "native-only" },
        warn: (_id, error) => { throw error; },
      });
      expect(recoveries).toBe(1);
      expect(sent).toHaveLength(sentBeforeRecovery);
      expect(lookups).toBe(lookupsBeforeRecovery);

      const restored = host({ dispatch, handledAlready: [key] });
      const retired: string[] = [];
      const accepted = await acceptUserTurn({
        ...restored,
        rendered,
        frame,
        retained,
        recordsHandoff: () => true,
        canRecover: () => true,
        retireReservation: (key) => { retired.push(key); },
      });
      expect(recoveries).toBe(2);
      expect(sent).toHaveLength(sentBeforeRecovery + 1);
      expect(firstHandling).toBe(legacy ? 0 : 1);
      const expectedPath = `/api/v1/messages/${MESSAGE}/deliveries/1/accept` +
        (legacy ? "" : "?write_receipt=required&handoff=required");
      for (const request of sent) {
        expect(request).toEqual({
          method: "POST",
          path: expectedPath,
          key: proof.key,
          body: JSON.stringify({
            actor: { id: SESSION, kind: "session" },
            first_handling: proof.token,
            ...original?.timing,
          }),
        });
      }
      if (refusal) {
        expect(accepted).toBeUndefined();
        expect(kept).toBeUndefined();
        expect(retired).toEqual([key]);
      } else {
        expect(taken(accepted)).toMatchObject({
          turn: { body: "stored Send", messageId: MESSAGE, mode: "steer" },
          receipt: legacy ? "legacy" : "unwritten",
          ...(legacy ? {} : { handoffPending: true }),
        });
        expect(kept).toBe(original);
        expect(retired).toEqual(legacy ? [key] : []);
      }
    });
  }
}
