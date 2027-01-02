import { expect, test } from "bun:test";
import {
  DELIVERY_DUPLICATE_WINDOW_MS,
  IDEMPOTENCY_ANSWER_NOT_KEPT,
  IDEMPOTENCY_KEY_COMMITTED,
  IDEMPOTENCY_KEY_REUSED,
} from "@legion/contracts";
import { bearerCredential } from "@legion/envoy-client/bearer";
import { type DispatchDelivery, renderInbound } from "@legion/envoy-client/delivery";
import {
  DispatchClient,
  DispatchNoRouteError,
  DispatchServiceError,
  DispatchWriteLandedError,
} from "@legion/envoy-client/dispatch-http";
import type { HandledIdentity } from "@legion/envoy-client/host/identity";
import {
  type HostRecord,
  projectRecords,
  type RecordView,
} from "@legion/envoy-client/host/records";
import { commentFrame } from "../test/comment-frames";
import { asCommentItem } from "../test/recorded-dispatch";
import { TakeUnansweredError, type UserTurnRefusal } from "./accept-user-turn";
import {
  acceptOrResume,
  acceptUnlessStopped,
  CLAUDE_STOP_NOT_KNOWN,
  isBeforeStop,
  OMP_STOP_NOT_KNOWN,
  readAttempt,
  readStopOutcome,
  returnsLog,
  STOP_NOT_SAVED,
  STOP_NOT_SAVED_COMMAND,
  STOP_WITHDREW,
  type StopOutcome,
  StopUnreadError,
  stopOutcome,
  tellUnmarkedWithdrawn,
  untoldStops,
  untoldWithdrawals,
} from "./stop-told";

const SESSION = "ses_told";
const MESSAGE = "44444444-4444-4444-8444-444444444444";
const AT = "2026-12-01T00:00:00Z";
const attempt = { resource: "message", id: MESSAGE, attempt: 1, mode: "steer" } as const;

interface ShownDelivery {
  readonly attempt?: number;
  readonly session_id?: string;
  readonly state?: string;
  readonly error?: string;
  readonly accepted_at?: string;
  readonly reply_id?: string;
  readonly withdrawn_at?: string;
}

const thread = (
  delivery: ShownDelivery,
  body = "Ship it?",
  retries: readonly ShownDelivery[] = []
) => ({
  message: {
    id: MESSAGE,
    body,
    deliveries: [delivery, ...retries].map((sent, index) => ({
      attempt: index + 1,
      session_id: SESSION,
      state: "sent",
      error: null,
      accepted_at: null,
      reply_id: null,
      ...sent,
    })),
  },
  replies: null,
});

const postThread = (delivery: ShownDelivery, body?: string) => {
  const { message, replies } = thread(delivery, body);
  return { comment: message, replies };
};

function service(
  read: () => unknown,
  accept: (key: string | undefined) => unknown = () => undefined
) {
  const asked: string[] = [];
  const client = {
    getMessageThread: async (id: string, session: string) => {
      asked.push(`read ${id} as ${session}`);
      return read();
    },
    acceptMessageDelivery: async (
      ...[id, number, , , , key]: Parameters<DispatchClient["acceptMessageDelivery"]>
    ) => {
      asked.push(`accept ${id}#${number}`);
      return accept(key);
    },
    getComment: async (id: string, _read: unknown, _delivery: unknown, session: string) => {
      asked.push(`read comment ${id} as ${session}`);
      return read();
    },
    acceptCommentDelivery: async (
      ...[id, number, , , , key]: Parameters<DispatchClient["acceptCommentDelivery"]>
    ) => {
      asked.push(`accept comment ${id}#${number}`);
      return accept(key);
    },
  } as unknown as DispatchClient;
  return { asked, dispatch: async () => client };
}

const kindOf = async (delivery: ShownDelivery) =>
  (await readStopOutcome(service(() => thread(delivery)).dispatch, SESSION, attempt))?.kind;

test("reads a withdrawal, and an attempt that this session failed, as a Stop's", async () => {
  expect(await kindOf({ withdrawn_at: AT })).toBe("withdrawn");
  expect(await kindOf({ withdrawn_at: AT, state: "failed", accepted_at: AT })).toBe("withdrawn");
  expect(await kindOf({ state: "failed", accepted_at: AT, error: STOP_WITHDREW })).toBe(
    "withdrawn"
  );
  expect(await kindOf({ state: "failed", accepted_at: AT, error: "any words" })).toBe(
    "stop-not-known"
  );
  for (const error of [
    OMP_STOP_NOT_KNOWN,
    CLAUDE_STOP_NOT_KNOWN,
    STOP_NOT_SAVED,
    STOP_NOT_SAVED_COMMAND,
  ]) {
    expect(await kindOf({ state: "failed", error })).toBe("stop-not-known");
  }
});

test("reads nothing of a Stop in another failure, another attempt or another session", async () => {
  expect(await kindOf({})).toBeUndefined();
  expect(await kindOf({ accepted_at: AT })).toBeUndefined();
  expect(await kindOf({ state: "failed", error: "the listener did not answer" })).toBeUndefined();
  expect(await kindOf({ attempt: 2, withdrawn_at: AT })).toBeUndefined();
  expect(await kindOf({ session_id: "ses_other", withdrawn_at: AT })).toBeUndefined();
});

test("an attempt was accepted where Dispatch shows when, on a message and on a direct post", async () => {
  const accepted = async (read: () => unknown, post: Parameters<typeof readAttempt>[2] = attempt) =>
    (await readAttempt(service(read).dispatch, SESSION, post))?.accepted;
  expect(await accepted(() => thread({ accepted_at: AT }))).toEqual([1]);
  expect(await accepted(() => thread({}))).toEqual([]);
  const post = (sent: object) => () => ({
    comment: {
      id: MESSAGE,
      body: "Ship it?",
      deliveries: [{ attempt: 1, session_id: SESSION, state: "sent", error: null, ...sent }],
    },
    replies: null,
  });
  const asComment = { ...attempt, resource: "comment" } as const;
  expect(await accepted(post({ accepted_at: AT }), asComment)).toEqual([1]);
  expect(await accepted(post({}), asComment)).toEqual([]);
});

test.each([false, true])(
  "a direct post's attempt reads the same whichever form its comment has (attempts in their delivery: %p)",
  async (isItem) => {
    const post = { ...attempt, resource: "comment" } as const;
    const own = { attempt: 1, session_id: SESSION, state: "sent", target: `session:${SESSION}` };
    const shown = async (...sent: readonly (typeof own & ShownDelivery)[]) => {
      const flat = { id: MESSAGE, body: "Ship it?", deliveries: sent };
      const comment = isItem ? asCommentItem(flat) : { ...flat, mentions: [], resolved: false };
      const client = new DispatchClient(
        "https://dispatch.test",
        bearerCredential("token"),
        Object.assign(async () => Response.json({ comment, replies: [] }), {
          preconnect: fetch.preconnect,
        })
      );
      const read = await readAttempt(async () => client, SESSION, post);
      return read && { ...read, stopped: stopOutcome(read, SESSION, post)?.kind };
    };
    expect(await shown({ ...own, accepted_at: AT })).toMatchObject({
      body: "Ship it?",
      accepted: [1],
      isRetried: false,
      stopped: undefined,
    });
    expect(await shown({ ...own, withdrawn_at: AT })).toMatchObject({ stopped: "withdrawn" });
    expect(await shown({ ...own, state: "failed", accepted_at: AT })).toMatchObject({
      stopped: "stop-not-known",
    });
    const toTheRole = { ...own, attempt: 2, session_id: "ses_other", target: "role:reviewer" };
    expect(await shown(own, toTheRole)).toMatchObject({ accepted: [], isRetried: true });
    expect(await shown({ ...own, session_id: "ses_other" })).toBeUndefined();
  }
);

test("a read that Dispatch refuses or does not answer is an error, which says which of the two it was", async () => {
  for (const [refused, error] of [
    [true, new DispatchServiceError("FORBIDDEN", 403, "this session may not read the message")],
    [true, new DispatchServiceError("MESSAGE_NOT_FOUND", 404, "message not found")],
    [false, new DispatchServiceError("UNAUTHORIZED", 401, "no token")],
    [false, new DispatchServiceError("UNAVAILABLE", 503, "later")],
    [false, new DispatchNoRouteError()],
    [false, new Error("fetch failed")],
  ] as const) {
    const read = readStopOutcome(
      service(() => {
        throw error;
      }).dispatch,
      SESSION,
      attempt
    );
    await expect(read).rejects.toMatchObject({ name: "StopUnreadError", refused });
  }
});

test("messages that go back leave one line for each session and cause", () => {
  const lines: string[] = [];
  const wentBack = returnsLog((line) => lines.push(line));
  const signIn = (id: string) => new DispatchServiceError("UNAUTHENTICATED", 401, `refused ${id}`);
  wentBack(SESSION, new StopUnreadError(signIn("one")));
  wentBack(SESSION, new StopUnreadError(signIn("two")));
  wentBack(SESSION, new TakeUnansweredError(signIn("three")));
  expect(lines).toHaveLength(1);
  const atWork = new RangeError("the starter still works on it");
  wentBack(SESSION, atWork);
  wentBack(SESSION, atWork);
  expect(lines).toHaveLength(2);
  expect(lines[1]).toContain(`since ${atWork.message}`);
  wentBack("ses_other", new StopUnreadError(signIn("four")));
  wentBack(SESSION, new StopUnreadError(new DispatchServiceError("UNAVAILABLE", 503, "later")));
  expect(lines).toHaveLength(4);
});

test("a 404 of Dispatch's router is no refusal of the read, and a 404 for the message is one", async () => {
  for (const [refused, code, error] of [
    [false, "NOT_FOUND", `no route for GET /api/v1/messages/${MESSAGE}`],
    [false, "NO_ROUTE", `no route for GET /api/v2/messages/${MESSAGE}`],
    [true, "MESSAGE_NOT_FOUND", "message not found"],
  ] as const) {
    const client = new DispatchClient(
      "https://dispatch.test",
      bearerCredential("token"),
      Object.assign(async () => Response.json({ code, error }, { status: 404 }), {
        preconnect: fetch.preconnect,
      }),
      { sleep: async () => undefined }
    );
    const read = readStopOutcome(async () => client, SESSION, attempt);
    await expect(read).rejects.toMatchObject({ name: "StopUnreadError", refused });
  }
});

test("an accept that hides a Stop is neither a turn nor a card where Dispatch refuses the read", async () => {
  const refusals: UserTurnRefusal["reason"][] = [];
  const { dispatch } = service(() => {
    throw new DispatchServiceError("FORBIDDEN", 403, "this session may not read the message");
  }, refusing("ACCEPT_FAILED"));
  const accepted = acceptUnlessStopped({
    rendered,
    frame: undefined,
    actorId: SESSION,
    checkRecipient: () => undefined,
    dispatch,
    handled: () => false,
    handle: () => undefined,
    stoppedAt: () => undefined,
    warn: ({ reason }) => refusals.push(reason),
  });
  await expect(accepted).rejects.toMatchObject({ name: "StopUnreadError", refused: true });
  expect(refusals).toEqual([]);
});

const MADE_AT = 1_760_000_000_000;
const rendered = renderInbound(
  JSON.stringify({
    event_id: "evt-send",
    issued_at: MADE_AT,
    payload: JSON.stringify({
      delivery: { attempt: 1, mode: "steer" },
      event: {
        actor: { id: "alice", kind: "user" },
        issue_key: null,
        payload: {
          author: { id: "alice", kind: "user" },
          body: "Ship it?",
          created_at: AT,
          deliveries: [],
          id: MESSAGE,
          in_reply_to: null,
          issue_key: null,
          target: `session:${SESSION}`,
        },
        type: "message.created",
      },
    }),
    payload_summary: "Ship it?",
    source: "dispatch",
    source_event_id: "src-send",
    topic: `notifications.agent.${SESSION}`,
  }),
  SESSION,
  `notifications.agent.${SESSION}`
);

const renderedPost = renderInbound(
  commentFrame({ session: SESSION, id: MESSAGE, body: "Ship it?" }),
  SESSION
);

const acceptOptions = (frame: typeof rendered, late: boolean | undefined, stoppedAt?: number) => ({
  rendered: frame,
  actorId: SESSION,
  checkRecipient: () => undefined,
  handled: () => false,
  handle: () => undefined,
  frame: late === undefined ? undefined : { storedAt: AT, receivedAtMonotonicMs: 0, late },
  stoppedAt: () => stoppedAt,
});

async function accepting(
  accept: () => unknown,
  shown: ShownDelivery,
  frame = rendered,
  late?: boolean,
  stoppedAt?: number
) {
  const read = frame === rendered ? thread : postThread;
  const { asked, dispatch } = service(() => read(shown), accept);
  const refusals: UserTurnRefusal["reason"][] = [];
  const accepted = await acceptUnlessStopped({
    ...acceptOptions(frame, late, stoppedAt),
    dispatch,
    warn: ({ reason }) => refusals.push(reason),
  });
  return { accepted, asked, refusals };
}

const refusing = (code: string) => () => {
  throw new DispatchServiceError(code, 409, "refused");
};
const told: ShownDelivery = { state: "failed", error: STOP_NOT_SAVED };

test("an accepted attempt is a turn, and Dispatch is not read", async () => {
  const { accepted, asked, refusals } = await accepting(
    () => ({ body: "Ship it.", delivery: "steer", message_id: MESSAGE }),
    told
  );
  expect(accepted).toMatchObject({ turn: { body: "Ship it.", messageId: MESSAGE } });
  expect(asked).toEqual([`accept ${MESSAGE}#1`]);
  expect(refusals).toEqual([]);
});

test("a refusal that a Stop's notice can stand behind is read, and the read decides", async () => {
  for (const code of ["ACCEPT_FAILED", "ACCEPT_SUPERSEDED", "ACCEPT_ALREADY_ACCEPTED"]) {
    const stopped = await accepting(refusing(code), told);
    expect(stopped.accepted).toMatchObject({ stopped: { kind: "stop-not-known" } });
    expect(stopped.asked).toEqual([`accept ${MESSAGE}#1`, `read ${MESSAGE} as ${SESSION}`]);
    expect(stopped.refusals).toEqual([]);

    const other = await accepting(refusing(code), { state: "failed", error: "another error" });
    expect(other.accepted).toBeUndefined();
    expect(other.refusals).toEqual(["failed"]);
  }
});

test.each([
  { says: "took", accepted_at: AT, turn: { body: "Ship it?", messageId: MESSAGE, mode: "steer" } },
  { says: "did not take", accepted_at: undefined, turn: undefined },
])(
  "an attempt that Dispatch says this session $says before is its turn only where the host resumes a take",
  async ({ accepted_at, turn }) => {
    const shown = accepted_at === undefined ? {} : { accepted_at };
    const takes = [true, false].map(async (resumesTake) => {
      const { dispatch } = service(() => thread(shown), refusing("ACCEPT_ALREADY_ACCEPTED"));
      const refusals: UserTurnRefusal["reason"][] = [];
      const accepted = await acceptUnlessStopped({
        ...acceptOptions(rendered, undefined),
        resumesTake: async () => resumesTake,
        dispatch,
        warn: ({ reason }) => refusals.push(reason),
      });
      return { turn: accepted && "turn" in accepted ? accepted.turn : accepted, refusals };
    });
    expect(await Promise.all(takes)).toEqual([
      { turn, refusals: turn === undefined ? ["failed"] : [] },
      { turn: undefined, refusals: ["failed"] },
    ]);
  }
);

test("an answer that says the attempt was accepted before is read, and the read decides", async () => {
  for (const [frame, id, read] of [
    [rendered, "message_id", `read ${MESSAGE} as ${SESSION}`],
    [renderedPost, "comment_id", `read comment ${MESSAGE} as ${SESSION}`],
  ] as const) {
    const again = () => ({
      body: "Ship it.",
      delivery: "steer",
      [id]: MESSAGE,
      already_accepted: true,
    });
    const stopped = await accepting(again, told, frame);
    expect(stopped.accepted).toMatchObject({ stopped: { kind: "stop-not-known" } });
    expect(stopped.asked.at(-1)).toBe(read);
    expect(stopped.refusals).toEqual([]);

    const other = await accepting(again, { accepted_at: AT }, frame);
    expect(other.accepted).toBeUndefined();
    expect(other.refusals).toEqual(["already-accepted"]);
  }
});

const SAVED_KEY = "0b9d9d5e-6a58-4c0b-a0a5-3a5d8a7f9c11";

async function resuming(
  read: () => unknown,
  accept: (key: string | undefined) => unknown,
  frame = rendered,
  signedIn = true
) {
  const keys: (string | undefined)[] = [];
  const { asked, dispatch } = service(read, (key) => {
    keys.push(key);
    return accept(key);
  });
  const forgotten: string[] = [];
  const refusals: UserTurnRefusal["reason"][] = [];
  let calls = 0;
  const accepted = await acceptOrResume({
    ...acceptOptions(frame, undefined),
    handled: () => true,
    dispatch: async () => {
      calls += 1;
      return signedIn || calls === 1 ? await dispatch() : undefined;
    },
    retained: {
      request: async () => ({ key: SAVED_KEY }),
      forget: async ({ id, attempt: number }) => void forgotten.push(`${id}#${number}`),
    },
    warn: ({ reason }) => refusals.push(reason),
  }).catch((error: unknown) => error);
  return { accepted, asked, forgotten, keys, refusals };
}

const landed = (code: typeof IDEMPOTENCY_KEY_COMMITTED | typeof IDEMPOTENCY_ANSWER_NOT_KEPT) =>
  new DispatchWriteLandedError(code, 409, "PUT", "https://dispatch.test");
const KEYS_WITHOUT_ANSWER = [
  [
    "another address holds its key",
    new DispatchServiceError(IDEMPOTENCY_KEY_REUSED, 422, "reused"),
  ],
  ["the server lost its answer", landed(IDEMPOTENCY_KEY_COMMITTED)],
  ["the server kept no answer", landed(IDEMPOTENCY_ANSWER_NOT_KEPT)],
] as const;

for (const [why, lost] of KEYS_WITHOUT_ANSWER) {
  const card = lost instanceof DispatchWriteLandedError ? "landed" : "failed";
  const cases: readonly {
    readonly of: string;
    readonly shown: ShownDelivery;
    readonly retry?: ShownDelivery;
    readonly ends: "turn" | "withdrawn" | "card";
  }[] = [
    { of: "this session took is the turn", shown: { accepted_at: AT }, ends: "turn" },
    {
      of: "another session took is a card",
      shown: { accepted_at: AT, session_id: "ses_other" },
      ends: "card",
    },
    {
      of: "this session took in a later attempt alone is a card",
      shown: {},
      retry: { accepted_at: AT },
      ends: "card",
    },
    { of: "nobody took is a card", shown: {}, ends: "card" },
    {
      of: "this session took and then failed is a card",
      shown: { accepted_at: AT, state: "failed", error: "any words" },
      ends: "card",
    },
    {
      of: "a Stop withdrew is dropped",
      shown: { accepted_at: AT, withdrawn_at: AT },
      ends: "withdrawn",
    },
  ];
  for (const [kind, frame] of [
    ["message", rendered],
    ["direct post", renderedPost],
  ] as const) {
    test.each([...cases])(
      `a saved take of a ${kind} that $of, where ${why}`,
      async ({ shown, retry, ends }) => {
        const { message, replies } = thread(shown, "Ship it.", retry === undefined ? [] : [retry]);
        const read = frame === rendered ? { message, replies } : { comment: message, replies };
        const { accepted, forgotten, keys, refusals } = await resuming(
          () => read,
          throwing(lost),
          frame
        );
        expect(keys).toEqual([SAVED_KEY]);
        expect(forgotten).toEqual(ends === "turn" ? [] : [`${MESSAGE}#1`]);
        expect(refusals).toEqual(ends === "turn" ? [] : [ends === "card" ? card : ends]);
        if (ends === "turn") {
          const turn = { body: "Ship it.", messageId: MESSAGE, mode: "steer" };
          expect(accepted).toMatchObject({ turn });
        } else expect(accepted).toBe(ends === "card" ? undefined : ends);
      }
    );
  }

  test(`a saved take waits while Dispatch does not say what became of it, where ${why}`, async () => {
    const unread = await resuming(
      throwing(new DispatchServiceError("UNAVAILABLE", 503, "later")),
      throwing(lost)
    );
    const signedOut = await resuming(() => thread({}), throwing(lost), rendered, false);
    for (const { accepted, forgotten, keys, refusals } of [unread, signedOut]) {
      expect(accepted).toMatchObject({ name: "StopUnreadError", refused: false });
      expect({ forgotten, keys, refusals }).toEqual({
        forgotten: [],
        keys: [SAVED_KEY],
        refusals: [],
      });
    }
  });

  test(`a saved take whose message this session may no longer read is a card, where ${why}`, async () => {
    const { accepted, forgotten, refusals } = await resuming(
      throwing(new DispatchServiceError("MESSAGE_NOT_FOUND", 404, "message not found")),
      throwing(lost)
    );
    expect(accepted).toBeUndefined();
    expect(forgotten).toEqual([`${MESSAGE}#1`]);
    expect(refusals).toEqual([card]);
  });
}

test("a saved take that Dispatch stored nothing of goes again under its own key, and nothing is read", async () => {
  const taken = {
    message_id: MESSAGE,
    session_id: SESSION,
    attempt: 1,
    accepted_at: AT,
    accepted_as: "user_turn",
    body: "Ship it.",
    delivery: "steer",
  };
  for (const [answer, ends] of [
    [throwing(new DispatchServiceError("UNAVAILABLE", 503, "later")), "TakeUnansweredError"],
    [throwing(new DispatchNoRouteError()), "TakeUnansweredError"],
    [() => taken, undefined],
  ] as const) {
    const { accepted, asked, forgotten, keys } = await resuming(() => thread({}), answer);
    expect(accepted).toMatchObject(
      ends === undefined
        ? { turn: { body: "Ship it.", messageId: MESSAGE, mode: "steer" } }
        : { name: ends }
    );
    expect(asked).toEqual([`accept ${MESSAGE}#1`]);
    expect({ forgotten, keys }).toEqual({ forgotten: [], keys: [SAVED_KEY] });
  }
});

test("a direct post's refused accept is read at its comment, and the read decides", async () => {
  for (const code of ["ACCEPT_FAILED", "ACCEPT_SUPERSEDED", "ACCEPT_ALREADY_ACCEPTED"]) {
    for (const [shown, kind] of [
      [told, "stop-not-known"],
      [{ state: "failed", accepted_at: AT, error: "any words" }, "stop-not-known"],
      [{ withdrawn_at: AT }, "withdrawn"],
    ] as const) {
      const { accepted, asked } = await accepting(refusing(code), shown, renderedPost);
      expect(accepted).toMatchObject({ stopped: { kind } });
      if (kind === "stop-not-known") {
        expect(accepted).toMatchObject({ stopped: { answer: { resource: "comment" } } });
      }
      expect(asked).toEqual([
        `accept comment ${MESSAGE}#1`,
        `read comment ${MESSAGE} as ${SESSION}`,
      ]);
    }
  }
});

test("an accept that Dispatch refuses as withdrawn ends as the Stop's, and Dispatch is not read", async () => {
  for (const [frame, asks] of [
    [rendered, `accept ${MESSAGE}#1`],
    [renderedPost, `accept comment ${MESSAGE}#1`],
  ] as const) {
    const { accepted, asked } = await accepting(refusing("ACCEPT_WITHDRAWN"), {}, frame);
    expect(accepted).toMatchObject({ stopped: { kind: "withdrawn", shown: false } });
    expect(asked).toEqual([asks]);
  }
});

test("any other refusal is told as it is, and Dispatch is not read", async () => {
  const { accepted, asked, refusals } = await accepting(refusing("ACCEPT_STALE"), told);
  expect(accepted).toBeUndefined();
  expect(asked).toEqual([`accept ${MESSAGE}#1`]);
  expect(refusals).toEqual(["failed"]);
});

const NO_ANSWERS = [
  ["a 503", new DispatchServiceError("UNAVAILABLE", 503, "later")],
  ["no accepted sign-in", new DispatchServiceError("UNAUTHORIZED", 401, "no token")],
  ["no route", new DispatchNoRouteError()],
  ["no answer in time", new DOMException("timed out", "TimeoutError")],
] as const;
const throwing = (error: Error) => () => {
  throw error;
};

const PRESSED = 1_000_000;

test.each([
  ["without a Stop", PRESSED, undefined, false],
  ["without a send time or a Stop", undefined, undefined, false],
  ["without a send time, after a Stop", undefined, PRESSED, true],
  ["before the Stop", PRESSED - 1, PRESSED, true],
  ["at the Stop", PRESSED, PRESSED, true],
  ["at the clock margin", PRESSED + 2_000, PRESSED, true],
  ["after the clock margin", PRESSED + 2_001, PRESSED, false],
] as const)("a message made %s is compared with the Stop", (_, madeAt, stoppedAt, expected) => {
  expect(isBeforeStop(madeAt, stoppedAt)).toBe(expected);
});

test("a correction of an attempt that the session took is read only where a Stop came after it, and the read decides", async () => {
  const correction = async (issuedAt: number, shown: ShownDelivery, stoppedAt?: number) => {
    const { asked, dispatch } = service(() => postThread(shown), refusing("ACCEPT_STALE"));
    const refusals: UserTurnRefusal["reason"][] = [];
    const { envelope } = renderedPost;
    const accepted = await acceptUnlessStopped({
      ...acceptOptions(
        { ...renderedPost, envelope: envelope && { ...envelope, issued_at: issuedAt } },
        false,
        stoppedAt
      ),
      handled: () => true,
      dispatch,
      warn: ({ reason }) => refusals.push(reason),
    });
    return { accepted, asked, refusals };
  };
  const read = `read comment ${MESSAGE} as ${SESSION}`;

  expect(await correction(PRESSED - 1_000, { withdrawn_at: AT }, PRESSED)).toMatchObject({
    accepted: { stopped: { kind: "withdrawn" } },
    asked: [read],
    refusals: [],
  });
  expect(await correction(PRESSED - 1_000, { accepted_at: AT }, PRESSED)).toEqual({
    accepted: undefined,
    asked: [read],
    refusals: ["handled"],
  });
  for (const stoppedAt of [PRESSED, undefined]) {
    expect(await correction(PRESSED + 60_000, { withdrawn_at: AT }, stoppedAt)).toEqual({
      accepted: undefined,
      asked: [],
      refusals: ["handled"],
    });
  }
});

test.each(NO_ANSWERS)(
  "a message that comes back and whose accept gets %s is read, and the read decides",
  async (_, error) => {
    for (const late of [true, undefined]) {
      const stopped = await accepting(throwing(error), told, rendered, late);
      expect(stopped.accepted).toMatchObject({ stopped: { kind: "stop-not-known" } });
      expect(stopped.asked).toEqual([`accept ${MESSAGE}#1`, `read ${MESSAGE} as ${SESSION}`]);
      expect(stopped.refusals).toEqual([]);
    }

    const other = await accepting(throwing(error), {}, rendered, true);
    expect(other.accepted).toBeUndefined();
    expect(other.refusals).toEqual(["failed"]);
  }
);

test.each(NO_ANSWERS)(
  "a message that comes back stays open where its accept and the read both get %s",
  async (_, error) => {
    const { dispatch } = service(throwing(error), throwing(error));
    const refusals: UserTurnRefusal["reason"][] = [];
    const accepted = acceptUnlessStopped({
      ...acceptOptions(rendered, true),
      dispatch,
      warn: ({ reason }) => refusals.push(reason),
    });
    await expect(accepted).rejects.toMatchObject({ name: "StopUnreadError", refused: false });
    expect(refusals).toEqual([]);
  }
);

test("a message that comes back stays open where the session loses its Dispatch settings after the failed accept", async () => {
  const { asked, dispatch } = service(
    () => thread(told),
    throwing(new DispatchServiceError("UNAVAILABLE", 503, "later"))
  );
  const refusals: UserTurnRefusal["reason"][] = [];
  const accepted = acceptUnlessStopped({
    ...acceptOptions(rendered, true),
    dispatch: async () => (asked.length === 0 ? await dispatch() : undefined),
    warn: ({ reason }) => refusals.push(reason),
  });
  await expect(accepted).rejects.toMatchObject({ name: "StopUnreadError", refused: false });
  expect(asked).toEqual([`accept ${MESSAGE}#1`]);
  expect(refusals).toEqual([]);
});

test("a message that comes back to a session without Dispatch settings is a card", async () => {
  const refusals: UserTurnRefusal["reason"][] = [];
  const accepted = await acceptUnlessStopped({
    ...acceptOptions(rendered, true),
    dispatch: async () => undefined,
    warn: ({ reason }) => refusals.push(reason),
  });
  expect(accepted).toBeUndefined();
  expect(refusals).toEqual([]);
});

test.each(NO_ANSWERS)(
  "a first delivery whose accept gets %s is a card, and Dispatch is not read",
  async (_, error) => {
    const { accepted, asked, refusals } = await accepting(throwing(error), told, rendered, false);
    expect(accepted).toBeUndefined();
    expect(asked).toEqual([`accept ${MESSAGE}#1`]);
    expect(refusals).toEqual(["failed"]);
  }
);

test.each(NO_ANSWERS)(
  "a first delivery whose accept gets %s is read where the session was stopped after Dispatch made the message, and the read decides",
  async (_, error) => {
    for (const stoppedAt of [MADE_AT - 1_000, MADE_AT, MADE_AT + 60_000]) {
      for (const [shown, kind] of [
        [told, "stop-not-known"],
        [{ withdrawn_at: AT }, "withdrawn"],
      ] as const) {
        const stopped = await accepting(throwing(error), shown, rendered, false, stoppedAt);
        expect(stopped.accepted).toMatchObject({ stopped: { kind } });
        expect(stopped.asked).toEqual([`accept ${MESSAGE}#1`, `read ${MESSAGE} as ${SESSION}`]);
        expect(stopped.refusals).toEqual([]);
      }
      const untold = await accepting(throwing(error), {}, rendered, false, stoppedAt);
      expect(untold.accepted).toBeUndefined();
      expect(untold.refusals).toEqual(["failed"]);
    }
  }
);

test("a Stop that comes while the first accept waits counts, and the message stays open while Dispatch is silent", async () => {
  const silent = throwing(new DispatchServiceError("UNAVAILABLE", 503, "later"));
  let stoppedAt: number | undefined;
  const { dispatch } = service(silent, () => {
    stoppedAt = MADE_AT + 1_000;
    return silent();
  });
  const refusals: UserTurnRefusal["reason"][] = [];
  const accepted = acceptUnlessStopped({
    ...acceptOptions(rendered, false),
    dispatch,
    stoppedAt: () => stoppedAt,
    warn: ({ reason }) => refusals.push(reason),
  });
  await expect(accepted).rejects.toMatchObject({ name: "StopUnreadError", refused: false });
  expect(refusals).toEqual([]);
});

test.each(NO_ANSWERS)(
  "a message that Dispatch made after the last Stop is a card where its first accept gets %s",
  async (_, error) => {
    const { accepted, asked, refusals } = await accepting(
      throwing(error),
      told,
      rendered,
      false,
      MADE_AT - 3_000
    );
    expect(accepted).toBeUndefined();
    expect(asked).toEqual([`accept ${MESSAGE}#1`]);
    expect(refusals).toEqual(["failed"]);
  }
);

const NOW = Date.parse("2026-12-10T00:00:00Z");
const binding = { sessionId: SESSION, journalId: "journal" };

type Person = NonNullable<HandledIdentity["person"]>;

const person = (id = MESSAGE, post: Partial<Person> = {}): HandledIdentity => ({
  sessionId: SESSION,
  source: "dispatch",
  person: {
    resource: "message",
    id,
    attempt: 1,
    mode: "steer",
    target: `session:${SESSION}`,
    ...post,
  },
});

function completions(
  ...saved: readonly {
    readonly outcome: StopOutcome;
    readonly age?: number;
    readonly id?: string;
    readonly post?: Partial<Person>;
  }[]
): RecordView {
  const view = projectRecords(
    binding,
    saved.map(
      ({ outcome, age = 0, id, post }, index): HostRecord => ({
        format: 1,
        required: true,
        ...binding,
        id: `record-${index}`,
        recordedAt: NOW - age,
        kind: "completion",
        payload: { identity: person(id, post), confirmation: "confirmed", outcome },
      })
    )
  );
  if (view.kind !== "found") throw new Error("the records cannot be read");
  return view.value;
}

const withdrawn: StopOutcome = { kind: "withdrawn", shown: false, reason: "a Stop withdrew it" };
const notKnown: StopOutcome = {
  kind: "stop-not-known",
  shown: false,
  answer: {
    kind: "dispatch-answer",
    resource: "message",
    id: MESSAGE,
    attempt: 1,
    confirmedAt: NOW,
  },
};

function start(
  view: RecordView,
  read: () => unknown,
  tell: (delivery: DispatchDelivery) => Promise<void> = async () => undefined
) {
  const { asked, dispatch } = service(read);
  const notices: string[] = [];
  const saved: string[] = [];
  const failures: string[] = [];
  const settle = untoldWithdrawals(view, NOW, {
    sessionId: SESSION,
    dispatch,
    isCommand: (body) => body.startsWith("/"),
    tell: async (delivery, notice) => {
      notices.push(notice);
      await tell(delivery);
    },
    save: async (_identity, outcome) => {
      saved.push(outcome.kind);
    },
    failed: (id) => failures.push(id),
  });
  return { asked, failures, notices, saved, settle };
}

test("a withdrawal that Dispatch shows nothing of is told and saved, once", async () => {
  const run = start(completions({ outcome: withdrawn }), () => thread({ accepted_at: AT }));
  await Promise.all([run.settle(), run.settle()]);
  await run.settle();
  expect(run.asked).toEqual([`read ${MESSAGE} as ${SESSION}`]);
  expect(run.notices).toEqual([STOP_NOT_SAVED]);
  expect(run.saved).toEqual(["stop-not-known"]);

  const command = start(completions({ outcome: withdrawn }), () => thread({}, "/review"));
  await command.settle();
  expect(command.notices).toEqual([STOP_NOT_SAVED_COMMAND]);
});

test("a person who heard of the withdrawal is told nothing more", async () => {
  for (const [shown, saves] of [
    [{ withdrawn_at: AT }, []],
    [{ reply_id: "reply" }, []],
    [{ state: "failed", error: "another error" }, []],
    [{ state: "failed", accepted_at: AT, error: STOP_NOT_SAVED }, ["stop-not-known"]],
  ] as const) {
    const run = start(completions({ outcome: withdrawn }), () => thread(shown));
    await run.settle();
    expect(run.notices).toEqual([]);
    expect(run.saved).toEqual([...saves]);
  }
});

test("a withdrawn attempt that was sent again is told as withdrawn, whatever became of the Retry", async () => {
  for (const [shown, retry, body] of [
    [{}, { withdrawn_at: AT }, "Ship it?"],
    [{ accepted_at: AT }, { state: "failed", error: OMP_STOP_NOT_KNOWN }, "/review"],
    [{}, { reply_id: "reply" }, "Ship it?"],
    [{}, { session_id: "ses_other" }, "Ship it?"],
  ] as const) {
    const run = start(completions({ outcome: withdrawn }), () => thread(shown, body, [retry]));
    await run.settle();
    expect(run.notices).toEqual([STOP_WITHDREW]);
    expect(run.saved).toEqual([]);
  }
});

test("a withdrawn attempt that was sent again and has ended at Dispatch is told nothing more", async () => {
  for (const shown of [
    { state: "failed", accepted_at: AT, error: STOP_WITHDREW },
    { state: "failed", error: "another error" },
    { reply_id: "reply" },
  ]) {
    const run = start(completions({ outcome: withdrawn }), () => thread(shown, "Ship it?", [{}]));
    await run.settle();
    expect(run.notices).toEqual([]);
    expect(run.saved).toEqual([]);
  }
});

test("the look for untold withdrawals reads the names of only the recent withdrawals that Dispatch does not know of", () => {
  const view = completions(
    { outcome: withdrawn },
    {
      outcome: withdrawn,
      age: DELIVERY_DUPLICATE_WINDOW_MS,
      id: "55555555-5555-4555-8555-555555555555",
    },
    { outcome: notKnown, id: "66666666-6666-4666-8666-666666666666" },
    {
      outcome: { ...withdrawn, knownToDispatch: true },
      id: "77777777-7777-4777-8777-777777777777",
    }
  );
  const named = new Set<number>();
  const watched: RecordView = {
    ...view,
    completions: view.completions.map((saved, index) => ({
      ...saved,
      identity: new Proxy(saved.identity, {
        get(target, key, receiver) {
          if (key !== "person") named.add(index);
          return Reflect.get(target, key, receiver);
        },
      }),
    })),
  };
  start(watched, () => thread({}));
  expect([...named]).toEqual([0]);
});

test("a Stop tells each attempt that it withdrew and Dispatch does not mark, once, whatever Dispatch says of another", async () => {
  const sent = (id: string, number: number): DispatchDelivery => ({
    resource: "message",
    id,
    attempt: number,
    mode: "steer",
    body: "Ship it?",
    issueKey: null,
    replyFields: {},
  });
  const told: (readonly [string, number, string])[] = [];
  const failures: string[] = [];
  await tellUnmarkedWithdrawn(
    {
      tell: async ({ id, attempt: number }, notice) => {
        told.push([id, number, notice]);
        if (id === "a" && number === 1) {
          throw new DispatchServiceError("DELIVERY_ENDED", 409, "it has ended");
        }
      },
      failed: (id) => failures.push(id),
    },
    [sent("a", 1), sent("a", 3), sent("a", 2), sent("a", 2), sent("b", 1), sent("c", 1)],
    ["a", "b"]
  );
  expect(told).toEqual([
    ["a", 1, STOP_WITHDREW],
    ["a", 2, STOP_WITHDREW],
    ["c", 1, STOP_WITHDREW],
  ]);
  expect(failures).toEqual(["a"]);
});

test("only a withdrawal of the last 72 hours that nothing took the place of is read", async () => {
  const run = start(
    completions(
      { outcome: withdrawn, age: DELIVERY_DUPLICATE_WINDOW_MS, id: "old" },
      { outcome: withdrawn, age: DELIVERY_DUPLICATE_WINDOW_MS - 1, id: "recent" },
      { outcome: withdrawn },
      { outcome: notKnown }
    ),
    () => thread({ withdrawn_at: AT })
  );
  await run.settle();
  expect(run.asked).toEqual([`read recent as ${SESSION}`]);
});

test("one that Dispatch does not answer for is asked for again, and one it refuses is not", async () => {
  let answer: () => unknown = () => {
    throw new Error("fetch failed");
  };
  const run = start(completions({ outcome: withdrawn }), () => answer());
  await run.settle();
  expect(run.failures).toEqual([MESSAGE]);
  expect(run.notices).toEqual([]);
  answer = () => thread({});
  await run.settle();
  expect(run.notices).toEqual([STOP_NOT_SAVED]);

  const deleted = start(
    completions({ outcome: withdrawn }),
    () => thread({}),
    async () => {
      throw new DispatchServiceError("MESSAGE_DELETED", 409, "the message is deleted");
    }
  );
  await deleted.settle();
  await deleted.settle();
  expect(deleted.notices).toHaveLength(1);
  expect(deleted.saved).toEqual([]);

  const unreadable = start(completions({ outcome: withdrawn }), () => {
    throw new DispatchServiceError("MESSAGE_NOT_FOUND", 404, "message not found");
  });
  await unreadable.settle();
  await unreadable.settle();
  expect(unreadable.asked).toHaveLength(1);
  expect(unreadable.notices).toEqual([]);
  expect(unreadable.saved).toEqual([]);
});

test("a direct post's withdrawal is told at its comment, and a mention's is not one to tell", async () => {
  const told: DispatchDelivery[] = [];
  const run = start(
    completions(
      { outcome: withdrawn, post: { resource: "comment", direct: true } },
      { outcome: withdrawn, id: "mention", post: { resource: "comment" } }
    ),
    () => postThread({}),
    async (delivery) => {
      told.push(delivery);
    }
  );
  await run.settle();
  expect(run.asked).toEqual([`read comment ${MESSAGE} as ${SESSION}`]);
  expect(run.notices).toEqual([STOP_NOT_SAVED]);
  expect(told).toEqual([
    {
      resource: "comment",
      direct: true,
      id: MESSAGE,
      attempt: 1,
      mode: "steer",
      body: "Ship it?",
      issueKey: null,
      replyFields: { target: `session:${SESSION}` },
    },
  ]);
  expect(run.saved).toEqual(["stop-not-known"]);
});

test("a withdrawal that Dispatch itself told of is not asked for at a later start", async () => {
  const refused = await accepting(refusing("ACCEPT_WITHDRAWN"), {});
  const read = await readStopOutcome(
    service(() => thread({ withdrawn_at: AT })).dispatch,
    SESSION,
    attempt
  );
  const outcomes = [
    refused.accepted !== undefined && "stopped" in refused.accepted
      ? refused.accepted.stopped
      : undefined,
    read,
  ];
  for (const outcome of outcomes) {
    if (outcome === undefined) throw new Error("the Stop's outcome is missing");
    const run = start(completions({ outcome }), () => thread({}));
    await run.settle();
    expect(run.asked).toEqual([]);
    expect(run.notices).toEqual([]);
  }
});

function startStops(
  view: () => Promise<RecordView>,
  read: () => unknown,
  unnamed: readonly string[] = []
) {
  const { asked, dispatch } = service(read);
  const notices: string[] = [];
  const saved: string[] = [];
  const settle = untoldStops({
    sessionId: SESSION,
    dispatch,
    isCommand: (body) => body.startsWith("/"),
    tell: async (_delivery, notice) => {
      notices.push(notice);
    },
    save: async (_identity, outcome) => {
      saved.push(outcome.kind);
    },
    failed: () => undefined,
    view,
    now: () => NOW,
    wasUnnamed: ({ id }) => unnamed.includes(id),
    notKnown: OMP_STOP_NOT_KNOWN,
  });
  return { asked, notices, saved, settle };
}

test("a Stop whose end is not known is told once where Dispatch shows no end, and nothing is saved again", async () => {
  const run = startStops(
    async () => completions({ outcome: notKnown }),
    () => thread({ accepted_at: AT })
  );
  await Promise.all([run.settle(), run.settle()]);
  await run.settle();
  expect(run.notices).toEqual([OMP_STOP_NOT_KNOWN]);
  expect(run.asked).toEqual([`read ${MESSAGE} as ${SESSION}`]);
  expect(run.saved).toEqual([]);
});

test("a person whom Dispatch shows an end of the stopped message is told nothing more", async () => {
  for (const shown of [
    { state: "failed", accepted_at: AT, error: OMP_STOP_NOT_KNOWN },
    { state: "failed", error: "another error" },
    { reply_id: "reply" },
    { withdrawn_at: AT },
  ]) {
    const run = startStops(
      async () => completions({ outcome: notKnown }),
      () => thread(shown)
    );
    await run.settle();
    expect(run.asked).toHaveLength(1);
    expect(run.notices).toEqual([]);
  }
});

test("a withdrawal from before the session's opening is told, and one that this run made is not", async () => {
  const run = startStops(
    async () => completions({ outcome: withdrawn, id: "now" }, { outcome: withdrawn, age: 1 }),
    () => thread({})
  );
  await run.settle();
  expect(run.asked).toEqual([`read ${MESSAGE} as ${SESSION}`]);
  expect(run.notices).toEqual([STOP_NOT_SAVED]);
  expect(run.saved).toEqual(["stop-not-known"]);
});

test("a withdrawal that was saved too late for the Stop's answer is told in this run too", async () => {
  const run = startStops(
    async () => completions({ outcome: withdrawn }),
    () => thread({}),
    [MESSAGE]
  );
  await run.settle();
  await run.settle();
  expect(run.notices).toEqual([STOP_NOT_SAVED]);
  expect(run.saved).toEqual(["stop-not-known"]);
});

test("a Stop that is saved after the opening is found at the next look", async () => {
  let view = async (): Promise<RecordView> => {
    throw new Error("the records cannot be read");
  };
  const run = startStops(
    () => view(),
    () => thread({})
  );
  await run.settle();
  expect(run.asked).toEqual([]);
  view = async () => completions({ outcome: notKnown });
  await run.settle();
  expect(run.notices).toEqual([OMP_STOP_NOT_KNOWN]);
});
