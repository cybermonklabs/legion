import { afterEach, beforeEach, expect, jest, test } from "bun:test";
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { createLegionDaemonClient } from "./daemon-client";
import { startWakeContextConsumer, type WakeContext } from "./wake-context";

const capability = {
  claimToken: "legion-legion-legion-208-reviewer",
  sessionID: "ses_reviewer_208",
  secret: fixtureSecret("claim"),
};
const credentials = {
  claimToken: capability.claimToken,
  sessionId: capability.sessionID,
  secret: capability.secret,
};
const first: WakeContext = {
  id: "2",
  content: "The original message may be unavailable. Review entry: entry-208.",
  wakeKind: "role_message",
  eventId: "event-208",
};
const second: WakeContext = {
  id: "10",
  content: "The pod resumed after a followed topic.",
  wakeKind: "followed_topic",
};
const controllers: AbortController[] = [];

beforeEach(() => {
  jest.useFakeTimers();
});
afterEach(() => {
  for (const controller of controllers.splice(0)) controller.abort();
  jest.useRealTimers();
});

function consumer(
  respond: (
    body: Record<string, unknown>,
    signal: AbortSignal | null | undefined
  ) => Response | Promise<Response>,
  save: (context: WakeContext) => Promise<void>,
  claim = capability
) {
  const stopping = new AbortController();
  controllers.push(stopping);
  const requests: Record<string, unknown>[] = [];
  const lines: string[] = [];
  const daemon = createLegionDaemonClient("http://daemon.test", {
    pluginContract: 60,
    fetch: (async (_input, init) => {
      const body = JSON.parse(String(init?.body)) as Record<string, unknown>;
      requests.push(body);
      return respond(body, init?.signal);
    }) as typeof fetch,
  });
  let ended = false;
  const done = startWakeContextConsumer({
    daemon,
    capability: claim,
    save,
    signal: stopping.signal,
    log: (line) => lines.push(line),
  }).finally(() => {
    ended = true;
  });
  return { stopping, requests, lines, done, ended: () => ended };
}

test("wake context saves each ordered row durably before acknowledging its ID", async () => {
  const journal = new Map<string, WakeContext>();
  const writing = Promise.withResolvers<void>();
  const started: string[] = [];
  const run = consumer(
    (body) => Response.json({ contexts: body.saved === undefined ? [first, second] : [] }),
    async (context) => {
      started.push(context.id);
      if (context.id === "2") await writing.promise;
      journal.set(context.id, context);
    }
  );
  try {
    await turnsUntil("the first durable append starts", () => started.length === 1);
    expect(run.requests).toEqual([credentials]);
    expect([...journal]).toEqual([]);
    writing.resolve();
    await turnsUntil("the saved rows are acknowledged", () => run.requests.length === 2);
    expect([...journal.values()]).toEqual([first, second]);
    expect(started).toEqual(["2", "10"]);
    expect(run.requests).toEqual([credentials, { ...credentials, saved: ["2", "10"] }]);
  } finally {
    writing.resolve();
    run.stopping.abort();
    await run.done;
  }
});

test("wake context retries a failed journal write without acknowledging the unsaved row", async () => {
  const journal = new Map<string, WakeContext>();
  let attempts = 0;
  const run = consumer(
    (body) => Response.json({ contexts: body.saved === undefined ? [first] : [] }),
    async (context) => {
      if (++attempts === 1) throw new Error("durable append failed");
      journal.set(context.id, context);
    }
  );
  try {
    await turnsUntil("the failed append is reported", () => run.lines.length === 1);
    expect(run.requests).toEqual([credentials]);
    expect([...journal]).toEqual([]);
    jest.advanceTimersByTime(5_000);
    await turnsUntil("the successful retry is acknowledged", () => run.requests.length === 3);
    expect(run.requests).toEqual([credentials, credentials, { ...credentials, saved: ["2"] }]);
    expect([...journal.values()]).toEqual([first]);
  } finally {
    run.stopping.abort();
    await run.done;
  }
});

test("wake context acknowledges only the durable prefix when a later append fails", async () => {
  const saved: string[] = [];
  let failed = false;
  const run = consumer(
    (body) =>
      Response.json({
        contexts:
          body.saved === undefined
            ? [first, second]
            : (body.saved as string[]).includes("10")
              ? []
              : [second],
      }),
    async (context) => {
      if (context.id === "10" && !failed) {
        failed = true;
        throw new Error("second append failed");
      }
      saved.push(context.id);
    }
  );
  try {
    await turnsUntil("the durable prefix is acknowledged", () => run.requests.length >= 2);
    expect(run.requests[1]).toEqual({ ...credentials, saved: ["2"] });
    expect(saved[0]).toBe("2");
    run.stopping.abort();
  } finally {
    run.stopping.abort();
    await run.done;
  }
});

test("wake context retains saved IDs across a failed acknowledgement and tolerates repeated rows", async () => {
  const journal = new Map<string, WakeContext>();
  let acknowledgements = 0;
  const run = consumer(
    (body) => {
      if (body.saved === undefined) return Response.json({ contexts: [first] });
      acknowledgements += 1;
      if (acknowledgements === 1) throw new TypeError("fetch failed");
      return Response.json({ contexts: acknowledgements === 2 ? [first] : [] });
    },
    async (context) => {
      journal.set(context.id, context);
    }
  );
  try {
    await turnsUntil("the lost acknowledgement is reported", () => run.lines.length === 1);
    expect(run.requests).toEqual([credentials, { ...credentials, saved: ["2"] }]);
    jest.advanceTimersByTime(5_000);
    await turnsUntil("the replayed row is acknowledged", () => run.requests.length === 4);
    expect(run.requests.slice(1)).toEqual([
      { ...credentials, saved: ["2"] },
      { ...credentials, saved: ["2"] },
      { ...credentials, saved: ["2"] },
    ]);
    expect([...journal.values()]).toEqual([first]);
  } finally {
    run.stopping.abort();
    await run.done;
  }
});

test("wake context retries failed reads without acknowledging anything", async () => {
  const run = consumer(
    () => Response.json({ error: "the daemon is restarting" }, { status: 503 }),
    async () => {
      throw new Error("a failed read must save nothing");
    }
  );
  try {
    await turnsUntil("the failed read is reported", () => run.lines.length === 1);
    jest.advanceTimersByTime(5_000);
    await turnsUntil("the read is retried", () => run.requests.length === 2);
    expect(run.requests).toEqual([credentials, credentials]);
    expect(run.lines).toHaveLength(1);
  } finally {
    run.stopping.abort();
    await run.done;
  }
});

test("an old daemon stops wake context quietly without any fallback", async () => {
  const run = consumer(
    () => Response.json({ error: "no route" }, { status: 404 }),
    async () => {
      throw new Error("unsupported route must save nothing");
    }
  );
  await run.done;
  jest.advanceTimersByTime(60_000);
  await turn();
  expect(run.requests).toEqual([credentials]);
  expect(run.lines).toEqual([]);
});

test("wake context abort cancels an in-flight fetch and sends no acknowledgement", async () => {
  let handed: AbortSignal | null | undefined;
  const run = consumer(
    (_body, signal) => {
      handed = signal;
      const waiting = Promise.withResolvers<Response>();
      signal?.addEventListener("abort", () => waiting.reject(signal?.reason), { once: true });
      return waiting.promise;
    },
    async () => {
      throw new Error("the stopped fetch must save nothing");
    }
  );
  await turnsUntil("the read is on the wire", () => handed !== undefined);
  run.stopping.abort();
  await run.done;
  expect(handed?.aborted).toBeTrue();
  expect(run.requests).toEqual([credentials]);
  expect(run.lines).toEqual([]);
});

test("wake context abort cancels a poll wait and an already stopped consumer fetches nothing", async () => {
  const run = consumer(() => Response.json({ contexts: [] }), async () => {});
  await turnsUntil("the empty read has settled", () => run.requests.length === 1);
  await turn();
  run.stopping.abort();
  await run.done;
  jest.advanceTimersByTime(60_000);
  await turn();
  expect(run.requests).toEqual([credentials]);
  expect(run.ended()).toBeTrue();
  let reads = 0;
  await startWakeContextConsumer({
    daemon: {
      context: async () => {
        reads += 1;
        return { contexts: [first] };
      },
    },
    capability,
    save: async () => {
      throw new Error("an already stopped consumer must save nothing");
    },
    signal: run.stopping.signal,
    log: () => {},
  });
  expect(reads).toBe(0);
});

test("wake context abort during an append neither acknowledges it nor saves the next row", async () => {
  const writing = Promise.withResolvers<void>();
  const saved: string[] = [];
  const run = consumer(
    () => Response.json({ contexts: [first, second] }),
    async (context) => {
      saved.push(context.id);
      await writing.promise;
    }
  );
  try {
    await turnsUntil("the append starts", () => saved.length === 1);
    run.stopping.abort();
    writing.resolve();
    await run.done;
    expect(saved).toEqual(["2"]);
    expect(run.requests).toEqual([credentials]);
  } finally {
    writing.resolve();
    run.stopping.abort();
    await run.done;
  }
});

test("concurrent context consumers acknowledge only their own claim's rows", async () => {
  const other = {
    claimToken: "legion-legion-legion-209-reviewer",
    sessionID: "ses_reviewer_209",
    secret: fixtureSecret("other-claim"),
  };
  const journal = new Map<string, WakeContext>();
  const run = consumer(
    (body) => Response.json({ contexts: body.saved === undefined ? [first] : [] }),
    async (context) => {
      journal.set(context.id, context);
    }
  );
  const another = consumer(
    (body) => Response.json({ contexts: body.saved === undefined ? [second] : [] }),
    async (context) => {
      journal.set(context.id, context);
    },
    other
  );
  try {
    await turnsUntil(
      "both claims acknowledge their durable rows",
      () => run.requests.length === 2 && another.requests.length === 2
    );
    expect(run.requests[1]).toEqual({ ...credentials, saved: ["2"] });
    expect(another.requests[1]).toEqual({
      claimToken: other.claimToken,
      sessionId: other.sessionID,
      secret: other.secret,
      saved: ["10"],
    });
    expect(journal.get("2")).toEqual(first);
    expect(journal.get("10")).toEqual(second);
  } finally {
    run.stopping.abort();
    another.stopping.abort();
    await Promise.all([run.done, another.done]);
  }
});
