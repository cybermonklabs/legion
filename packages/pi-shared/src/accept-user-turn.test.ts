/**
 * The accept step both Envoy plugins take before a frame becomes a person's own turn
 * (INFRA-1026): what it asks Dispatch, in what order it records the attempt, and every frame it
 * leaves as the card it was.
 */
import { expect, test } from "bun:test";
import { IDEMPOTENCY_ANSWER_NOT_KEPT, IDEMPOTENCY_KEY_COMMITTED } from "@legion/contracts";
import { type DispatchDelivery, renderInbound } from "@legion/envoy-client/delivery";
import {
  type DispatchClient,
  DispatchProxyRefusalError,
  DispatchServiceError,
  DispatchWriteLandedError,
  DispatchWriteUnsettledError,
} from "@legion/envoy-client/dispatch-http";
import {
  acceptUserTurn,
  recoverReservations,
  UserTurnAcceptanceUnresolvedError,
  type UserTurnRefusal,
  type UserTurnReservations,
} from "./accept-user-turn";

const SESSION = "ses_pi";
const DIRECT = `notifications.agent.${SESSION}`;
const MESSAGE = "44444444-4444-4444-8444-444444444444";

/** One of a person's direct messages to this session, as the listener publishes it. */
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

/** A host as thin as the step allows: the record of handled attempts, the accept route's answer,
 *  and what it was asked, in the order it happened. */
function host(
  input: {
    readonly accept?: (id: string, attempt: number) => unknown;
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
  return {
    actorId: SESSION,
    checkRecipient: () => undefined,
    dispatch:
      input.dispatch ??
      (async () =>
        ({
          acceptMessageDelivery: async (id: string, attempt: number) => {
            order.push(`accept:${id}#${attempt}`);
            if (input.accept === undefined) {
              return { body: "Ship it.", delivery: "steer", message_id: id };
            }
            return input.accept(id, attempt);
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
    recoverHandled: true,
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
      recoverHandled: false,
      receiptMode: (key: string, supported: boolean) => {
        if (!supported) reservations.delete(key);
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

test("an ambiguous accept 404 stays recoverable until the recovery route proves the message missing", async () => {
  const key = `${MESSAGE}#1`;
  const reservations = new Set<string>();
  const session = host({
    accept: () => {
      throw new DispatchServiceError(
        "MESSAGE_NOT_FOUND",
        404,
        "could also be a backend read error"
      );
    },
  });
  const receiptMode = (attempt: string, supported: boolean) => {
    if (!supported) reservations.delete(attempt);
  };
  await expect(
    acceptUserTurn({
      ...session,
      rendered: renderInbound(personSends("frame"), SESSION, DIRECT),
      handle: (attempt, delivery) => {
        session.handle(attempt, delivery);
        reservations.add(attempt);
      },
      receiptMode,
    })
  ).rejects.toBeInstanceOf(UserTurnAcceptanceUnresolvedError);
  expect([...reservations]).toEqual([key]);
  let refusal: Error = new DispatchProxyRefusalError("MESSAGE_NOT_FOUND", 404, "proxy");
  let recoveries = 0;
  const state: UserTurnReservations = {
    receiptAttempts: () => [...reservations],
    receiptMode,
    nativeWritten: () => false,
    confirmReceipt: async () => {
      throw new Error("a refusal is not a positive write");
    },
    settleNativeWrite: async () => {
      throw new Error("a refusal has no native evidence");
    },
  };
  const recovery = {
    state,
    actorId: SESSION,
    dispatch: async () =>
      ({
        recoverMessageDelivery: async () => {
          recoveries++;
          throw refusal;
        },
      }) as unknown as DispatchClient,
    recovery: { kind: "native-only" as const },
    warn: () => undefined,
  };
  await recoverReservations(recovery);
  expect([...reservations]).toEqual([key]);
  refusal = new DispatchServiceError("NOT_FOUND", 404, "an old server has no recovery route");
  await recoverReservations(recovery);
  expect([...reservations]).toEqual([key]);
  refusal = new DispatchServiceError("MESSAGE_NOT_FOUND", 503, "a backend failure");
  await recoverReservations(recovery);
  expect([...reservations]).toEqual([key]);
  refusal = new DispatchServiceError(
    "ACCEPT_ALREADY_ACCEPTED",
    409,
    "an in-flight accept has no committed reservation yet"
  );
  await recoverReservations(recovery);
  expect([...reservations]).toEqual([key]);
  refusal = new DispatchServiceError("MESSAGE_NOT_FOUND", 404, "the recovery route proved absence");
  await recoverReservations(recovery);
  await recoverReservations(recovery);
  expect(recoveries).toBe(5);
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
    receiptMode: () => undefined,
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
      receiptMode: (attempt, supported) => {
        if (!supported) {
          retired.push(attempt);
          reservations.delete(attempt);
          native.delete(attempt);
        }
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
      receiptMode: (_attempt, supported) => {
        if (!supported) {
          retirements++;
          pending = false;
        }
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

test("local receipt persistence cannot turn an accepted or recovered turn into a final refusal", async () => {
  for (const recoverHandled of [false, true]) {
    const key = `${MESSAGE}#1`;
    const session = host({ handledAlready: recoverHandled ? [key] : [] });
    const rendered = renderInbound(personSends("frame"), SESSION, DIRECT);
    if (rendered.delivery === undefined) throw new Error("the fixture has no direct delivery");
    const failure = new DispatchServiceError("ACCEPT_NOT_DIRECT", 409, "local persistence failed");
    const modes: boolean[] = [];
    const answer = {
      message_id: MESSAGE,
      body: "stored",
      delivery: "steer",
      write_receipt: "pending",
    };
    const client = {
      acceptMessageDelivery: async () => answer,
      recoverMessageDelivery: async () => answer,
    } as unknown as DispatchClient;
    await expect(
      acceptUserTurn({
        ...session,
        rendered,
        recoverHandled,
        dispatch: async () => client,
        receiptMode: async (_attempt, supported) => {
          modes.push(supported);
          throw failure;
        },
      })
    ).rejects.toBeInstanceOf(UserTurnAcceptanceUnresolvedError);
    expect(modes).toEqual([true]);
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
  for (const [failure, recoverHandled, deferred] of [
    [token, false, false],
    [echoed, false, true],
    [laterToken, false, true],
    [token, true, true],
  ] as const) {
    const session = host({ handledAlready: recoverHandled ? [`${MESSAGE}#1`] : [] });
    const calls: string[] = [];
    const modes: boolean[] = [];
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
      recoverHandled,
      dispatch: async () => client,
      receiptMode: (_key: string, supported: boolean) => {
        modes.push(supported);
      },
    };
    const result = await acceptUserTurn(input).catch((error: unknown) => error);
    if (deferred) {
      expect(result).toBeInstanceOf(UserTurnAcceptanceUnresolvedError);
      expect((result as Error).cause).toBe(failure);
      expect(modes).toEqual([]);
    } else {
      expect(result).toBeUndefined();
      expect(modes).toEqual([false]);
      expect(await acceptUserTurn(input)).toBeUndefined();
    }
    expect(calls).toEqual([recoverHandled ? "recover" : "accept"]);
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
        recoverHandled: true,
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
    recoverHandled: true,
    rendered: renderInbound(personSends("untrusted frame"), SESSION, DIRECT),
  });
  expect(calls).toEqual(["recover"]);
  expect(accepted?.turn.body).toBe("stored");
  expect(accepted?.receipt).toBe("unwritten");
  expect(session.entries).toEqual([{ attempt: 1, message_id: MESSAGE }]);
});
