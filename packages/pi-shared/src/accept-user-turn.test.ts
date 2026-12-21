/**
 * The accept step both Envoy plugins take before a frame becomes a person's own turn
 * (INFRA-1026): what it asks Dispatch, in what order it records the attempt, and every frame it
 * leaves as the card it was.
 */
import { afterEach, expect, spyOn, test } from "bun:test";
import {
  DELIVERY_DUPLICATE_WINDOW_MS,
  IDEMPOTENCY_ANSWER_NOT_KEPT,
  IDEMPOTENCY_KEY_COMMITTED,
  MOVED_ACCEPTED_SEND_REPLY,
} from "@legion/contracts";
import { type DispatchDelivery, renderInbound } from "@legion/envoy-client/delivery";
import type * as DispatchHttp from "@legion/envoy-client/dispatch-http";
import {
  type DispatchClient,
  DispatchProxyRefusalError,
  DispatchServiceError,
  DispatchWriteLandedError,
  DispatchWriteUnsettledError,
} from "@legion/envoy-client/dispatch-http";
import { turn } from "@legion/test-fixtures/fake-clock";
import { moduleCopy } from "@legion/test-fixtures/module-copy";
import {
  acceptUserTurn,
  actOnAttempt,
  type HandledSendRecovery,
  type HandledSendWords,
  type LateAcceptReason,
  type QueuedRecovery,
  recoverReservations,
  resetUserTurnAcceptsForTests,
  UserTurnAcceptanceUnresolvedError,
  type UserTurnRefusal,
  type UserTurnReservations,
  UserTurnUndecidedError,
  type UserTurnWithdrawals,
} from "./accept-user-turn";

const SESSION = "ses_pi";
const DIRECT = `notifications.agent.${SESSION}`;
const MESSAGE = "44444444-4444-4444-8444-444444444444";

// The accept step's records of open accepts and settled unaccepted paths are this process's, and
// `bun test` runs every row in one process: each row starts as a fresh process does.
afterEach(resetUserTurnAcceptsForTests);

/** One of a person's direct messages to this session, as the listener publishes it: MESSAGE
 *  unless the row names another. `cut` marks the body as the first part of a longer one, which
 *  Dispatch's event cut. */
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

type AcceptArgs = Parameters<DispatchClient["acceptMessageDelivery"]>;

/** A host as thin as the step allows: the record of handled attempts, the accept route's answer,
 *  and what it was asked, in the order it happened. It holds no reservation a frame could
 *  recover, and retires none. Its frames end once the row calls `endFrame`, which ends their
 *  claims on their attempts' handoffs. */
function host(
  input: {
    readonly accept?: (...args: AcceptArgs) => unknown;
    readonly dispatch?: () => Promise<DispatchClient | undefined>;
    readonly handledAlready?: readonly string[];
  } = {}
) {
  const handled = new Set<string>(input.handledAlready ?? []);
  /** What a host writing its record from the delivery would write (the Oh My Pi extension's
   *  transcript entry), so the step is pinned to hand over the attempt it is about to spend. */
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

// The attempt is recorded before Dispatch is asked: a frame forged inside the accept's minute
// finds the attempt spent, whatever the accept answers.
test("records the attempt before it asks Dispatch, and injects the stored body", async () => {
  const session = host();
  const accepted = await acceptUserTurn({
    rendered: renderInbound(personSends("The frame's own words"), SESSION, DIRECT),
    ...session,
  });

  expect(accepted?.turn).toEqual({ body: "Ship it.", messageId: MESSAGE, mode: "steer" });
  expect(accepted?.delivery.attempt).toBe(1);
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
        return session.dispatch();
      },
    });
    expect(accepted?.turn).toEqual({ body: "Ship it.", messageId: MESSAGE, mode: "steer" });
  } finally {
    now.mockRestore();
  }
});

/** The host's wall clock and monotonic clock as a held frame's accept reads them. */
const ACCEPT_AT = 1_800_000_000_000;
const ACCEPT_AT_MONOTONIC = 900_000;

/** A frame's wait before its first accept, each time in milliseconds before that accept: Envoy's
 *  stream stored it `stored` before, this host received it `received` before, on its `delivered`th
 *  delivery, and the host's bridge held this session's lines unanswered without a break from
 *  `held.since` before, until `held.until` before or still at the accept, or held none (`held`
 *  undefined). */
interface HeldWait {
  readonly stored: number;
  readonly received: number;
  readonly delivered: number;
  readonly held: { readonly since: number; readonly until?: number } | undefined;
}

/**
 * The first accept of a frame that waited `wait`, as a Dispatch that refuses it stale answers: an
 * accept that states why it is late is taken, any other refused `ACCEPT_STALE`, as the attempt was
 * opened as Envoy stored the frame, past the minute. Answers what the step returned and the
 * statement each accept carried ("none" for none).
 */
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

// A person's Send the listener kept back behind the session's window of frames, which lines the
// bridge held unanswered filled from before Envoy stored the Send, reaches the host on its first
// delivery after Dispatch's minute: its accept states that it waited behind the bridge's hold, so
// Dispatch takes it, and it becomes the person's own turn. The hold need run only to the frame's
// receipt. The same frame with no hold of the bridge's states nothing and keeps its card, as
// Dispatch refuses it stale.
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

// A frame the host received inside Dispatch's minute and held behind the bridge's hold from then
// until its accept past that minute states the hold too, on any delivery.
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

// A copy delivered before, received past the minute, may have reached a host already, and a wait
// with a gap in the bridge's hold may have waited for another cause: neither states the hold, and
// each keeps its card, as Dispatch refuses it stale.
test("a late copy, or a wait the bridge's hold does not cover, states nothing and keeps its card", async () => {
  for (const wait of [
    // Delivered before, and received past the minute.
    { stored: 115_000, received: 1_000, delivered: 2, held: { since: 125_000 } },
    // The hold began after Envoy stored the frame.
    { stored: 115_000, received: 1_000, delivered: 1, held: { since: 100_000 } },
    // The hold began after the host received the frame.
    { stored: 115_000, received: 1_000, delivered: 1, held: { since: 500 } },
    // The hold ended before the host received the frame.
    { stored: 115_000, received: 1_000, delivered: 1, held: { since: 125_000, until: 2_000 } },
    // Received within the minute, and the hold began after that receipt.
    { stored: 75_000, received: 70_000, delivered: 2, held: { since: 60_000 } },
    // Received within the minute, and the hold ended before the accept.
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

  await configuring.promise;
  open = false;
  configured.resolve();

  expect(await accepted).toBeUndefined();
  expect(session.order).toEqual([`handle:${MESSAGE}#1`, "warn:failed"]);
  expect(client.order).toEqual([]);
});

// The route answers 404 for a transient database error too, so forgetting the attempt would let
// a later forged frame spend it: the record stands whatever the accept answers.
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

// The accept's answer is JSON off the network: one without the stored body injects nothing, and
// the frame's own text is never the turn.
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

// An accept Dispatch recorded and gave no copy of its answer for is no failure: the accept was
// made, and only the stored body a turn is made of is missing. Its reason says so, so the host
// says the accept was recorded and why no turn follows, never that Dispatch did not accept it.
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

// A BTW is a side turn, never the session's own, so no attempt of one is ever spent.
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

// An issue message's flow replies on its issue, so it keeps its envelope: no attempt of one is
// spent, and Dispatch is never asked to accept it. It is the one kind of message its author can
// edit or delete, so no turn this step makes is ever the text of a post its author withdrew.
test("a person's message on an issue is never recorded or accepted, and keeps its card", async () => {
  const session = host();
  const rendered = renderInbound(personSends("Ship it?", { issueKey: "INFRA-7" }), SESSION, DIRECT);
  // The frame is the delivery a direct Send is, a person's steer, in all but its issue key.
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

// Dispatch not being configured is no refusal: there is nothing to accept with. The attempt is
// recorded all the same, since this session has handled it as a card.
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
  expect(accepted?.turn.body).toBe("stored text");
  expect(accepted?.receipt).toBe("unwritten");
  if (accepted?.receipt === "unwritten") await accepted.confirmWrite();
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
  expect(accepted?.receipt).toBe("unwritten");
  expect(session.entries).toEqual([]);
});

test("a positive server receipt or stored reply prevents another native handoff", async () => {
  for (const outcome of [
    { write_receipt: "written", written_at: "2026-12-05T00:00:00Z" },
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
    expect(accepted?.receipt).toBe(outcome.write_receipt === "written" ? "written" : "settled");
    // The host settles such an attempt and hands nothing over, and its frame ends, which ends
    // the frame's claim.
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

// Under Oh My Pi, the client that asks for the accept can be another copy of `dispatch-http.ts` than
// the one this module imports: the extension's import of it carries the loader's `?mtime=` query,
// and this package's import does not (`moduleCopy`). Its firm refusal still keeps the card: the
// accept answers no turn and leaves nothing unresolved, which the host would send back to the
// listener as a nak.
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
  // A pass that comes while this process's accept of the attempt is open waits for it, asking
  // Dispatch nothing, and its step reads the reservation once that accept has ended.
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
    expect(accepted?.receipt).toBe("settled");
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

// A server without write receipts leaves no receipt to recover, so its answer retires the
// reservation: a failure to record that is this session's own, and leaves the frame unresolved.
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
  expect(accepted?.turn.body).toBe("stored");
  expect(accepted?.receipt).toBe("unwritten");
  expect(session.entries).toEqual([{ attempt: 1, message_id: MESSAGE }]);
});

/** Dispatch's answer to a recovery when this session holds no acceptance of the attempt. */
function noAcceptance(): DispatchServiceError {
  return new DispatchServiceError(
    "RECOVER_NO_ACCEPTANCE",
    409,
    "this session has no acceptance of this attempt"
  );
}

/** An accept's 200 for `message`: its stored body, unwritten unless `outcome` says more. */
function acceptedAnswer(message: string, outcome: Record<string, unknown> = {}) {
  return {
    message_id: message,
    body: "stored",
    delivery: "steer",
    write_receipt: "pending",
    ...outcome,
  };
}

/** A host's reservations in memory: a key stays in `reserved` until a receipt confirms it
 *  (`confirmed`), or a final refusal or a legacy answer retires it (`retired`). No row that uses
 *  it has native evidence. */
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

/**
 * A session that reserved attempt 1 of `message` before a restart, so no accept of it is open in
 * this process, against a Dispatch whose recovery and accept answer as the row says (a throw is
 * the refusal). `recover` runs a recovery pass and `frame` takes a redelivered frame of the
 * attempt; `calls` holds each request either made, in order, and `acceptedWith` what each accept
 * asked as and the receipt it asked for.
 */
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

// A recovery pass that comes while this process's accept of the attempt is open waits behind it
// on the attempt's owner and asks Dispatch nothing meanwhile, whatever `/recover` would answer:
// Dispatch's 200 once the accept committed, or its "no acceptance" before. Once the accept has
// answered, the step finds the attempt accepted for its frame and leaves it: no `/recover`, no
// accept and no handoff of its own.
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
      // The pass returned with its step still waiting, and asked Dispatch nothing.
      expect(waited).toHaveLength(1);
      expect(calls).toEqual(["accept"]);
    } finally {
      answered.resolve();
    }
    const accepted = await fresh;
    await Promise.all(waited);
    expect(accepted?.turn.body).toBe("stored");
    expect(calls).toEqual(["accept"]);
    expect(handoffs).toEqual([]);
    expect([...reservations.reserved]).toEqual([key]);
    expect(warnings).toEqual([]);
    session.endFrame();
  });
}

test("with no accept of its attempt open, a pass makes one ordinary accept and settles its 200 as a recovery's", async () => {
  for (const [answer, recovery, settled] of [
    // A host that hands an unwritten turn off gets it once.
    [{}, "handoff", "handed off"],
    // A host that writes no turn itself waits for native evidence.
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

/** A host's record of a Stop's withdrawal of attempt 1 of `message`, reserved in `reservations`,
 *  whose answer is owed at once while `owed` says so and otherwise only after the Stop's window,
 *  until a posted reply confirms the reservation. `calls` hears each reply it posts. */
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

// A Stop withdrew attempt 1 and its answer never reached Dispatch, which finds no acceptance of
// the attempt. Dispatch refuses the unaccepted path's accept as stale (`ACCEPT_STALE`): no session
// holds the attempt accepted or ever can, and Dispatch shows the Send as it last did. The
// reservation stays, also while the withdrawal's answer is not owed yet, and once it is owed a
// pass or a frame posts the Stop's error reply on the attempt, once, and confirms the
// reservation. Dispatch's refusal for another attempt of the message (`ACCEPT_ALREADY_ACCEPTED`)
// names another owner: it retires the reservation, nothing is posted, and a frame reports the
// refusal once, as a failed accept.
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

// A frame of the attempt that comes back while this process's accept of it is open waits behind
// that accept on the attempt's owner, asking Dispatch nothing. Once the accept has answered, the
// attempt is the first frame's to hand over, and the second leaves it alone: it rejects as
// unresolved, so the listener sends it again, with no request and no warning of its own.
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
  expect(accepted?.turn.body).toBe("stored");
  expect(await again).toBeInstanceOf(UserTurnAcceptanceUnresolvedError);
  expect(calls).toEqual(["accept"]);
  expect(retired).toEqual([]);
  expect(session.refusals).toEqual([]);
  session.endFrame();
});

// A frame of a reserved attempt that arrives while a recovery pass's step holds the attempt waits
// for that step, asking Dispatch nothing, and recovers the attempt once the step has ended.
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

// A pass that runs while an earlier pass's step holds an attempt queues its own step behind it,
// and that step reads the state the earlier one left: an attempt it settled asks Dispatch nothing
// more.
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
      // A token refusal keeps a card only on a first try, and this accept is recovery's.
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

// Dispatch's final refusal is final whatever this session's record of it does: a reservation the
// session cannot retire changes neither the frame's card nor what a recovery pass reports.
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

// A server without write receipts leaves no receipt to recover, so a pass retires the reservation
// its legacy answer names, and that one alone, with no confirmation, handoff or reply for it. A
// retirement the host cannot save leaves the reservation in place and is reported, so the next
// pass asks again and retires it once the host can.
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
      // A host with a Stop that withdrew neither attempt: any reply here is one the pass made.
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
    // A transient failure settles nothing, so the pass after it asks for recovery again. The
    // settled path's reservation still waits for native evidence, and no later pass asks.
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
  // The redelivered frame writes the Send natively; its first confirmation is lost.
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

/** When Dispatch stored MESSAGE and opened its attempt 1, as its thread shows it. */
const CREATED_AT = "2026-12-15T12:11:10.405741Z";

/** Dispatch as a frame of an attempt this session already handled finds it after a release that
 *  asked for no write receipts accepted the attempt (`legacy`), after a release with write
 *  receipts accepted it (`receipt`), or with no acceptance at all (`none`). Recovery runs the
 *  request's recipient check before it asks (`beforeFirstSend`), and fails with `recoverFails`
 *  where the row gives one, or answers with `answer` over the acceptance's fields; an accept answers
 *  with that acceptance too where `acceptRepeats`, as Dispatch answers a repeat accept of this
 *  session's acceptance. Its thread of the message, stored and its attempt opened at `createdAt`,
 *  shows `attempt` and `replies`, or `deliveries` in place of the attempt, unless `threadFails`.
 *  `order` hears each request: the host's own list. */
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

/** The moved-Send reply a closing relay of this session posted on MESSAGE's attempt 1. */
const movedReply = {
  id: "moved-reply",
  author: { id: SESSION, kind: "session" },
  body: MOVED_ACCEPTED_SEND_REPLY,
  in_reply_to: MESSAGE,
};

/** The host's word that a release before write receipts handled MESSAGE's attempt 1, and no other
 *  attempt (`HandledSendRecovery.handledBeforeReceipts`). */
const handledBeforeReceipts = (key: string): boolean => key === `${MESSAGE}#1`;

/** The host's record of attempts handled before receipts, which no frame of a row that gives it
 *  writes (`HandledSendRecovery.recordBeforeReceipts`): Dispatch answers each such row's accept
 *  with no acceptance a release before write receipts made. */
const recordBeforeReceipts = async (key: string): Promise<void> => {
  throw new Error(`a frame recorded ${key} handled before receipts`);
};

/** The host's read that its record holds no row of the Send's words (`HandledSendRecovery.words`). */
const noRowOfWords = async (): Promise<HandledSendWords> => "absent";

/** Holds what a frame of MESSAGE's attempt 1 came to, `accepted`, and what its host did, `order`,
 *  to the rule for a handled attempt an earlier release accepted where the host's record of its
 *  words answered `words`: no row of them makes the person's turn, from recovery alone, and a row
 *  of them makes it one that cannot be told, with no turn and no card. */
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

// An earlier release, beside a bridge that kept no journal, records each attempt handled before
// it accepts, and posts the moved-Send reply for a frame its closing relay never handed over: the
// frame that comes back to the restarted session is of a Send that never reached the host. It is
// taken from Dispatch's existing acceptance, which recovery reads, and never from an accept. A
// later process of that release may have shown the frame as a card since, so the host's own
// record of the words decides too, from Dispatch's time of the message. A row of the words is
// tied to the Send by nothing but its words, so it can be another input that said the same: the
// Send is then one that cannot be told, and goes neither as the turn nor as the card.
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

// A frame can come back once the Send ran, as its turn or as its card: the host's record of the
// words then holds a row the host recorded delivered as the message, which more than the words ties
// to the Send. Whether Dispatch names this session's moved-Send reply or no answer, the frame is
// taken as it stands: no turn, no card, and nothing for the host to post.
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

// With no answer at all, the earlier process may have handed the Send over before it died, so the
// host's own record decides, from Dispatch's time of the message.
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

// Where the host's record of the words cannot be read, a card could show the Send a second time,
// since a later process of the earlier release may have shown it, or the process that accepted it
// handed it over before it died, and nothing yet tells whether it never reached the host.
// So the frame stays unresolved, with no card and no turn, and the listener brings it again. The
// first read that succeeds decides it: no row of the words makes the person's turn, from recovery
// alone, and a row of them makes it one that cannot be told.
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

// Dispatch's event cuts a long body to its first part, and an earlier release's card of it holds
// that part alone. The host's record is read for the whole body Dispatch stored, never the
// frame's cut one, and a row the host finds of it makes the Send one that cannot be told.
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

// The cannot-tell reply that answered an earlier frame of the attempt keeps its state at
// Dispatch, which stores only its reason: a later frame of the attempt cannot be told either,
// whatever the host's record holds, and goes neither as the turn nor as the card.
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

/** A frame of MESSAGE's attempt 1, which an earlier release recorded handled, on a fresh host
 *  whose Dispatch is `dispatch` over the host's request list, whose record of the Send's words
 *  answers `words`, and whose recipient check is `checkRecipient` where the row gives one. */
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

/** Dispatch holding this session's acceptance of MESSAGE's attempt 1 without a write receipt, as
 *  `input` changes what it answers (`handledDispatch`). */
const legacy =
  (input: Omit<Parameters<typeof handledDispatch>[1], "acceptance"> = {}) =>
  (order: string[]) =>
    handledDispatch(order, { acceptance: "legacy", ...input });

/** The host steps that hand the Send over or keep its card: an accept, or the note of a card. */
const handedOrCarded = (order: readonly string[]): string[] =>
  order.filter((step) => step.startsWith("accept:") || step === "warn:handled");

// Where Dispatch cannot be read, answers in a way that says nothing of this attempt, or the host's
// record of the words fails to answer, nothing tells whether the Send reached the host, and a card
// could show it a second time. The frame stays undecided, with no card and no turn, so the
// listener brings it again.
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

// Dispatch's refusal of the recovery tells what became of the Send where it names another attempt
// of the message accepted, which runs the Send on its own path, or a message that does not exist:
// the Send runs in no form here, and the refusal is said. A refusal of this session's recovery
// tells nothing of the Send, so the frame stays undecided.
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

// Dispatch's record shows the attempt's outcome already reached the person: a withdrawal or a
// failure told them the Send did not run, a reply answered it, or a release with write receipts
// accepted it, which may have written it. The Send runs in no form here, neither as the turn nor
// as a card, and nothing more is asked.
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

// A card is what runs where the Send is a card's to run: an acceptance Dispatch records as no user
// turn, a Send the host's record can match nothing of, and a session with no Dispatch, which has no
// read that could ever decide the frame.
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

/** A frame of MESSAGE's attempt 1 on `session`, whose record holds no attempt handled, as a new
 *  pod's whose record died with the old pod's disk: Dispatch answers its first accept with an
 *  earlier release's acceptance, made without a write receipt (`handledDispatch` over `input`, with
 *  `acceptRepeats`), the host's record of the attempts handled before receipts is `beforeReceipts`,
 *  which `session`'s order hears each record of, and its record of the Send's words answers
 *  `words`. */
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

/** A host's read of what reached it whose record of the attempts handled before receipts is
 *  `beforeReceipts`, saving each record in it and telling `order`, and whose record of the Send's
 *  words answers `words`. */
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

/** Dispatch's thread showing MESSAGE's attempt 1 answered by this session's moved-Send reply. */
const ownMovedReply = { attempt: { reply_id: movedReply.id }, replies: [movedReply] };

/** The person's turn of MESSAGE, from the body Dispatch stored, with no write receipt to post. */
const storedTurn = {
  receipt: "legacy",
  turn: { body: "stored words", messageId: MESSAGE, mode: "steer" },
};

// A pod replacement takes the host's record of handled attempts with the old pod's disk, so the new
// pod makes a first accept of a Send an earlier release accepted, and Dispatch answers it with that
// acceptance, which names this session's moved-Send reply. That reply says only that the relay
// closed before the host had the Send, so it settles nothing: the host records the attempt handled
// before receipts, and Dispatch's thread and the host's record of the words decide, as for a frame
// of an attempt that release handled.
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

// An answer the person has read, another session's moved-Send reply or this session's own reply,
// settles the attempt as the accept's answer says, and so does a reply on an acceptance with a
// write receipt, which a release with write receipts made and may have written: none runs again.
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

// A host that reads no record of what reached it has nothing to decide such a frame by: the
// accept's answer settles it, as it settles every answer that names a reply.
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

  expect(accepted?.receipt).toBe("settled");
  expect(session.order).toEqual([`handle:${MESSAGE}#1`, `accept:${MESSAGE}#1`]);
});

// Where Dispatch's thread or the host's record of the words cannot be read, nothing tells whether
// the Send reached the host: the frame stays undecided, with no card and no turn. The host holds
// the attempt handled before receipts and no reservation of it, also after a restart, so the next
// frame recovers Dispatch's acceptance and reads both again, and the first good read decides it.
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

    // A restarted process starts this module's records afresh, and keeps the host's.
    resetUserTurnAcceptsForTests();
    session.order.splice(0);
    const next = newPodFrame(ownMovedReply, noRowOfWords, session, beforeReceipts);
    expect((await next.frame) as unknown).toMatchObject(storedTurn);
    expect(session.order).toEqual([`recover:${MESSAGE}#1`, `thread:${MESSAGE}`]);
  }
);

/** A host's reservation of MESSAGE's attempt 1 whose accept never decided it, as an accept whose
 *  answer was lost leaves it, for a recovery pass: what the pass retires, confirms and settles as
 *  the host's native write (`settled`), and whether the host holds that write (`native`). */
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

/** A recovery pass over `state` as SESSION, beside Dispatch holding the earlier release's
 *  acceptance of MESSAGE's attempt 1 named by this session's moved-Send reply, with `options` over
 *  it. A failure of its step fails the row. */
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

// A reservation whose first accept never decided the Send, as an accept whose answer was lost
// leaves it, can reach a recovery pass before its frame comes back. Dispatch answers the pass with
// the earlier release's acceptance, which names this session's moved-Send reply, and no step hands
// a Send to the host as the person's turn: the pass records the attempt handled before receipts
// and retires the reservation, and the frame, when it comes back, makes the person's turn.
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

// The pass settles such an answer as any reply's where the host decides no frame by what reached
// it (no record of attempts handled before receipts), where the host holds the Send's own native
// write, so it reached the host, and where a Stop withdrew it, which never runs.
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

// A recipient check that fails proves the frame is no longer this session's to hand over: its
// relay closed, or the session moved to another id. The frame runs in no form here, the host is
// told why, and the check's own error goes back to the host, which returns the frame to whoever
// takes it next.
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

/** Dispatch after a release before write receipts recorded MESSAGE's attempt 1 handled and never
 *  accepted it, as a stop between the two leaves it: recovery finds no acceptance, and its thread
 *  shows the attempt this session's, never accepted and unanswered, but as `attempt` changes it,
 *  or `deliveries` in place of the attempt, with the stored body "stored words", stored at
 *  `createdAt`, except that `threadFails` says whether a read of it fails. An accept answers
 *  `accept`, or else the stored body with the write receipt pending; `accepts` hears each accept's
 *  options. `order` hears each request. */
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

// A release before write receipts records an attempt handled before it accepts it, so a stop
// between the two leaves a Send it never accepted and never showed, and the frame a restart brings
// back is of that Send. Where Dispatch shows the attempt this session's, never accepted and
// unanswered, and the host's record holds no row of its words, the frame makes the one accept such
// an attempt gets: the attempt is recorded again, which saves its reservation, and the accept asks
// for the write receipt and the handoff record and states that the earlier release recorded the
// attempt handled, so Dispatch takes it past its minute. Its turn is the stored body, the person's
// own. A row of its words, or a card's row naming its message, makes it one that cannot be told:
// nothing is accepted and nothing is handed over.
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

// A late first accept states why it comes late, and Dispatch can fail it without committing it, as
// a 503 does: the frame stays unresolved and keeps its reservation. The ordinary accept a retry
// makes once Dispatch holds no acceptance, from a redelivered frame or from a recovery pass, states
// the same reason, which the host saved with the reservation, so Dispatch takes it past its minute
// as it would have taken the first, and the Send becomes the person's turn, never a card.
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
      /** The host's reservations, each with the reason its first accept stated for coming late. */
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

// Where the host's record of the words cannot be read, whether the host has the Send stays
// undecided: the frame neither becomes the turn nor keeps its card, but stays unresolved, so the
// listener brings it again, and nothing is accepted. A redelivery reads again, and the first read
// that succeeds decides it: no row of the words makes the person's turn, a row of them makes it one
// that cannot be told.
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

// An attempt Dispatch's thread shows withdrawn, failed or answered reached the person's view: it
// runs in no form here. One Dispatch shows another session's is not this session's to run: it runs
// in no form either, and the host is told why. One the thread shows accepted since recovery asked,
// shows no attempt of, or gives no time, tells nothing yet: the frame stays undecided, and its next
// frame recovers again. A Send the host's record can match nothing of keeps its card, and one
// answered with the cannot-tell reason cannot be told, as a later frame of a Send that got that
// reply.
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

// The one accept a Send never accepted gets is made with the Dispatch client the frame's reads
// used: a second making of the client, which can fail where the reads did not, would keep a card
// of a Send that never reached the host.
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

// An accept Dispatch refuses because the attempt failed, another attempt of the message is
// accepted, or a newer attempt superseded it shows the Send's outcome lies elsewhere: the person
// was told it failed, or another attempt runs it. The Send runs in no form here, and the refusal
// is said. A refusal of another kind keeps the card, as a fresh accept's does.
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

// A read of Dispatch's thread that fails tells nothing of the attempt: the frame stays unresolved,
// with no card and no turn, and nothing is accepted. The redelivery reads the thread again, and the
// first read that succeeds decides the Send, once.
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

// A Dispatch older than the late accept's exemption refuses it as stale past the minute: the frame
// keeps its card, as any first accept Dispatch refuses for good does, and says that refusal, not
// that the attempt was delivered already.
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

// A host saves a reservation of each attempt it handles, then retires or settles it, or records
// one it refuses before any accept: a frame of such an attempt keeps its card, and Dispatch is
// asked nothing, even where Dispatch holds this session's acceptance of it with no write receipt.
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

// Envoy's stream keeps a frame for its duplicate window (`DELIVERY_DUPLICATE_WINDOW_MS`), and the
// host holds the Send to no bound of its own: a frame of an attempt Dispatch opened a minute short
// of that window before this host process started, long past the listener's gone horizon,
// becomes the person's turn, moved-Send reply or no answer alike, with nothing else asked.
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
