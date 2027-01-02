import { describe, expect, test } from "bun:test";
import { IDEMPOTENCY_KEY_HEADER } from "@legion/contracts";
import { bearerCredential } from "@legion/envoy-client/bearer";
import { DispatchClient, DispatchServiceError } from "@legion/envoy-client/dispatch-http";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import {
  createWriteReceipts,
  promiseFileStore,
  sessionEntryStore,
  sessionReceiptMarks,
  WRITE_RECEIPT_ENTRY,
  type WritePromise,
  type WriteReceiptStore,
} from "./write-receipts";

const scratch = temporaryDirectories("legion-write-receipts");

const SESSION = "ses_a";
const OTHER = "ses_b";
const POST = "comment-1";

const promised = (attempt = 1, sessionId = SESSION): WritePromise => ({
  sessionId,
  commentId: POST,
  attempt,
});

interface Process {
  serving: string | undefined;
}

type Place = (process: Process) => WriteReceiptStore;

const PLACES: readonly (readonly [string, () => Place])[] = [
  [
    "a file for each promise",
    () => {
      const turns = scratch();
      return () => promiseFileStore(turns, () => undefined);
    },
  ],
  [
    "marks in the session file",
    () => {
      const entries: unknown[] = [];
      return (process) =>
        sessionEntryStore({
          sessionId: () => process.serving,
          entries: () => entries,
          append: (customType, data) => entries.push({ type: "custom", customType, data }),
        });
    },
  ],
];

function fakeClock() {
  let at = 0;
  const timers: { readonly at: number; readonly run: () => void }[] = [];
  return {
    now: () => at,
    later: (run: () => void, ms: number) => {
      timers.push({ at: at + ms, run });
    },
    waiting: () => timers.length,
    pass(ms: number) {
      at += ms;
      for (const timer of timers.filter((each) => each.at <= at)) {
        timers.splice(timers.indexOf(timer), 1);
        timer.run();
      }
    },
  };
}

function standIn(answers: (() => never)[] = []) {
  const sent: unknown[] = [];
  const client = {
    recordCommentWritten: async (id: string, attempt: number, input: object) => {
      sent.push({ id, attempt, ...input });
      answers.shift()?.();
      return {};
    },
  } as unknown as DispatchClient;
  let asked = 0;
  const dispatch = async () => {
    asked += 1;
    return client;
  };
  return { sent, dispatch, client, asked: () => asked };
}

function ledger(
  store: WriteReceiptStore,
  process: Process,
  dispatch: (timeoutMs: number) => Promise<DispatchClient | undefined>,
  clock = fakeClock()
) {
  const warnings: string[] = [];
  const receipts = createWriteReceipts({
    store,
    serving: () => process.serving,
    dispatch,
    warn: (text) => warnings.push(text),
    now: clock.now,
    later: clock.later,
  });
  return { receipts, warnings, clock };
}

const outage = (): never => {
  throw new DispatchServiceError("UNAVAILABLE", 503, "Dispatch is down");
};

const rolledBack = (): never => {
  throw new DispatchServiceError("STATE_INVALID", 400, "state must be one of accepted, saved");
};

const unaccepted = (): never => {
  throw new DispatchServiceError("WRITE_RECEIPT_UNACCEPTED", 409, "no receipt is owed");
};

const SENT = { id: POST, attempt: 1, actor: { id: SESSION, kind: "session" } };

describe.each(PLACES)("write receipts kept as %s", (_name, open) => {
  test("keep one promise for each take at once, send its receipt once its row is written, then drop it", async () => {
    const process = { serving: SESSION };
    const store = open()(process);
    const dispatch = standIn();
    const { receipts } = ledger(store, process, dispatch.dispatch);
    await receipts.serve(SESSION);

    receipts.promise(promised());
    receipts.promise(promised());
    await receipts.idle();
    expect(await store.load(SESSION)).toEqual([promised()]);
    expect(receipts.owed(SESSION)).toEqual([promised()]);
    expect(dispatch.sent).toEqual([]);

    receipts.written(promised());
    receipts.written(promised());
    await receipts.idle();
    expect(dispatch.sent).toEqual([SENT]);
    expect(await store.load(SESSION)).toEqual([]);
    expect(receipts.owed(SESSION)).toEqual([]);
  });

  test("a row of an attempt that nobody promised, or of another session, sends nothing", async () => {
    const process = { serving: SESSION };
    const store = open()(process);
    const dispatch = standIn();
    const { receipts } = ledger(store, process, dispatch.dispatch);
    await receipts.serve(SESSION);

    receipts.promise(promised(2));
    receipts.written(promised(1));
    receipts.written(promised(2, OTHER));
    await receipts.idle();

    expect(dispatch.sent).toEqual([]);
    expect(await store.load(SESSION)).toEqual([promised(2)]);
  });

  test("the process that serves the session next finds the kept promise and sends it; a process serving another session never does", async () => {
    const place = open();
    const first = { serving: SESSION };
    const firstDispatch = standIn();
    const earlier = ledger(place(first), first, firstDispatch.dispatch);
    await earlier.receipts.serve(SESSION);
    earlier.receipts.promise(promised());
    await earlier.receipts.idle();

    first.serving = OTHER;
    earlier.receipts.written(promised());
    await earlier.receipts.idle();
    expect(firstDispatch.sent).toEqual([]);
    expect(firstDispatch.asked()).toBe(0);

    const second = { serving: SESSION };
    const secondDispatch = standIn();
    const later = ledger(place(second), second, secondDispatch.dispatch);
    await later.receipts.serve(SESSION);
    expect(later.receipts.owed(SESSION)).toEqual([promised()]);
    later.receipts.written(promised());
    await later.receipts.idle();

    expect(secondDispatch.sent).toEqual([SENT]);
    expect(firstDispatch.sent).toEqual([]);
    expect(await place(second).load(SESSION)).toEqual([]);
  });

  test("a receipt that fails, also where a server without receipts refuses it, is sent again after 1 s, then 2 s, and a final refusal ends the promise", async () => {
    const process = { serving: SESSION };
    const store = open()(process);
    const dispatch = standIn([outage, rolledBack, unaccepted]);
    const { receipts, warnings, clock } = ledger(store, process, dispatch.dispatch);
    await receipts.serve(SESSION);
    receipts.promise(promised());
    receipts.written(promised());
    await receipts.idle();
    expect(dispatch.sent).toHaveLength(1);

    clock.pass(999);
    await receipts.idle();
    expect(dispatch.sent).toHaveLength(1);
    clock.pass(1);
    await receipts.idle();
    expect(dispatch.sent).toHaveLength(2);
    clock.pass(1_999);
    await receipts.idle();
    expect(dispatch.sent).toHaveLength(2);
    clock.pass(1);
    await receipts.idle();
    expect(dispatch.sent).toHaveLength(3);

    clock.pass(60_000);
    await receipts.idle();
    expect(dispatch.sent).toHaveLength(3);
    expect(await store.load(SESSION)).toEqual([]);
    expect(warnings.at(-1)).toContain("so it is not sent again");
  });

  test("the session is checked when the receipt leaves, not when its row was found", async () => {
    const process = { serving: SESSION };
    const store = open()(process);
    const dispatch = standIn();
    const gate = Promise.withResolvers<DispatchClient>();
    const { receipts } = ledger(store, process, () => gate.promise);
    await receipts.serve(SESSION);
    receipts.promise(promised());
    receipts.written(promised());

    process.serving = OTHER;
    gate.resolve(dispatch.client);
    await receipts.idle();
    expect(dispatch.sent).toEqual([]);

    process.serving = SESSION;
    await receipts.serve(SESSION);
    await receipts.idle();
    expect(dispatch.sent).toEqual([SENT]);
  });

  test("a promise the store could not keep is kept at the next try", async () => {
    const process = { serving: SESSION };
    const store = open()(process);
    let refusals = 1;
    const refusing: WriteReceiptStore = {
      ...store,
      keep: async (promise) => {
        refusals -= 1;
        if (refusals >= 0) throw new Error("no room left on the disk");
        await store.keep(promise);
      },
    };
    const { receipts, warnings, clock } = ledger(refusing, process, standIn().dispatch);
    await receipts.serve(SESSION);
    receipts.promise(promised());
    await receipts.idle();
    expect(await store.load(SESSION)).toEqual([]);
    expect(warnings).toEqual([expect.stringContaining("no room left on the disk")]);

    clock.pass(1_000);
    await receipts.idle();
    expect(await store.load(SESSION)).toEqual([promised()]);
  });

  test("settle sends a written receipt of the served session before it ends, and stops at its signal", async () => {
    const process = { serving: SESSION };
    const store = open()(process);
    const dispatch = standIn([outage]);
    const { receipts, clock } = ledger(store, process, dispatch.dispatch);
    await receipts.serve(SESSION);
    receipts.promise(promised());
    receipts.written(promised());
    await receipts.idle();

    const settling = receipts.settle(new AbortController().signal);
    await until("settle to wait for the retry", () => clock.waiting() >= 2);
    clock.pass(1_000);
    await settled("settle after the receipt was sent", settling);
    expect(dispatch.sent).toEqual([SENT, SENT]);
    expect(await store.load(SESSION)).toEqual([]);

    const failing = standIn(Array.from({ length: 10 }, () => outage));
    const stuck = ledger(store, process, failing.dispatch);
    await stuck.receipts.serve(SESSION);
    stuck.receipts.promise(promised(2));
    stuck.receipts.written(promised(2));
    const ending = new AbortController();
    const waiting = stuck.receipts.settle(ending.signal);
    await until("settle to wait for the retry", () => stuck.clock.waiting() >= 2);
    ending.abort();
    await settled("settle at its signal", waiting);
    expect(await store.load(SESSION)).toEqual([promised(2)]);
  });
});

test("a session file's receipt marks: each attempt's last mark counts, and another session's marks are not read", () => {
  const mark = (session_id: string, attempt: number, state: string) => ({
    type: "custom",
    customType: WRITE_RECEIPT_ENTRY,
    data: { session_id, comment_id: POST, attempt, state },
  });
  const entries = [
    mark(SESSION, 1, "promised"),
    mark(SESSION, 2, "promised"),
    mark(SESSION, 1, "ended"),
    mark(OTHER, 3, "promised"),
    mark(SESSION, 2, "ended"),
    mark(SESSION, 2, "promised"),
    mark(SESSION, 4, "sent"),
  ];

  expect(sessionReceiptMarks(entries, SESSION)).toEqual({
    promised: [promised(2)],
    ended: new Map([[POST, 1]]),
  });
});

test("a session file's store keeps and loads a promise only while its session is the open one", async () => {
  const store = sessionEntryStore({
    sessionId: () => OTHER,
    entries: () => [],
    append: () => undefined,
  });

  await expect(store.keep(promised())).rejects.toThrow("is not the one open here");
  await expect(store.load(SESSION)).rejects.toThrow("is not the one open here");
});

test.each([
  {
    refusal: { status: 400, code: "STATE_INVALID" },
    after: "is sent again, also after a restart, and arrives once",
    puts: 2,
  },
  {
    refusal: { status: 409, code: "WRITE_RECEIPT_UNACCEPTED" },
    after: "is not sent again",
    puts: 1,
  },
])("a receipt that Dispatch refuses as $refusal.code $after", async ({ refusal, puts }) => {
  const answers = [refusal];
  const sent: string[] = [];
  const fetchImpl = (async (input: string | URL | Request, init?: RequestInit) => {
    const request =
      input instanceof Request ? new Request(input, init) : new Request(String(input), init);
    sent.push(`${request.method} ${new URL(request.url).pathname}`);
    const refused = answers.shift();
    if (refused !== undefined)
      return Response.json({ code: refused.code, error: "refused" }, { status: refused.status });
    const key = request.headers.get(IDEMPOTENCY_KEY_HEADER) ?? "";
    return Response.json(
      { comment_id: POST, body: "Ship it.", delivery: "steer", write_receipt: "written" },
      { headers: { [IDEMPOTENCY_KEY_HEADER]: key } }
    );
  }) as typeof fetch;
  const client = new DispatchClient("http://dispatch.test", bearerCredential("secret"), fetchImpl);
  const process = { serving: SESSION };
  const store = promiseFileStore(scratch(), () => undefined);

  const first = ledger(store, process, async () => client);
  await first.receipts.serve(SESSION);
  first.receipts.promise(promised());
  first.receipts.written(promised());
  await first.receipts.idle();

  const restarted = ledger(store, process, async () => client);
  await restarted.receipts.serve(SESSION);
  for (const promise of restarted.receipts.owed(SESSION)) restarted.receipts.written(promise);
  await restarted.receipts.idle();
  restarted.clock.pass(60_000);
  await restarted.receipts.idle();

  expect(sent).toEqual(Array(puts).fill("PUT /api/v2/comments/comment-1/deliveries/1/state"));
  expect(restarted.receipts.owed(SESSION)).toEqual([]);
  expect(await store.load(SESSION)).toEqual([]);
});
