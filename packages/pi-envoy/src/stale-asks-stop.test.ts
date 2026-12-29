import { expect, mock, test } from "bun:test";
import { getEventListeners } from "node:events";
import type { OpenAsk, OpenAsksResponse } from "@legion/contracts";
import type { PiApi, SessionContext, SessionReducer } from "@legion/pi-shared/pi-types";
import { foldReducer } from "@legion/pi-shared/session-reducers";
import {
  hostSessionHistoryErrorMock,
  TestSessionHistoryNotLoadedError,
} from "@legion/pi-shared/test/host-registry";
import {
  clearUpdateAnswered,
  hasUpdateAnswered,
  markUpdateAnswered,
} from "@legion/pi-shared/update-answered";
import { STALE_ASKS_PROMPTED_ENTRY } from "./stale-ask-ledgers";
import type { StaleAsksRead, StaleAsksStopDeps } from "./stale-asks-stop";

mock.module(
  "@oh-my-pi/pi-coding-agent/session/session-history-error",
  () => hostSessionHistoryErrorMock
);
const { registerStaleAsksStop } = await import("./stale-asks-stop");

const HOUR_SECONDS = 3_600;
const T = "2026-12-01T12:00:00.000Z";
const T_MS = Date.parse(T);
const ASK_ID = "00000000-0000-4000-8000-000000000001";

function at(seconds: number): string {
  return new Date(T_MS + seconds * 1000).toISOString();
}

function ask(ageSeconds: number): OpenAsk {
  return {
    id: ASK_ID,
    ref: `/issues/ACME-1/asks/${ASK_ID}`,
    question: "Which window should the deploy use?",
    kind: "question",
    urgency: "med",
    created_at: new Date(T_MS - ageSeconds * 1000).toISOString(),
    age_seconds: ageSeconds,
    priority: null,
    priority_from: null,
    resolved_priority: null,
    owner: { issue: { key: "ACME-1", title: "The deploy", assignee: null } },
    human_replied: false,
    last_reply: null,
    waiting_on: "human",
    waiting_on_person: "person@example.org",
  };
}

function snapshot(asOf: string, ageSeconds: number): StaleAsksRead {
  const answer: OpenAsksResponse = {
    as_of: asOf,
    asks: [ask(ageSeconds)],
    count: 1,
    opened_since: false,
    session_id: "",
    waiting_on_agent: 0,
    waiting_on_human: 1,
  };
  return { snapshot: answer, linkBase: "https://dispatch.example.org" };
}

type Handler = (event: unknown, context: SessionContext) => Promise<unknown>;

interface HeldRead {
  readonly sessionID: string;
  readonly signal: AbortSignal;
  readonly answer: PromiseWithResolvers<StaleAsksRead | null>;
}

interface HostOptions {
  readonly copies?: number;
  readonly env?: Readonly<Record<string, string | undefined>>;
  readonly shuttingDown?: () => boolean;
  readonly respond?: (sessionID: string) => StaleAsksRead | null | Error | undefined;
  readonly hasUI?: boolean;
  readonly agent?: SessionContext["agent"];
  readonly branchOnly?: boolean;
  readonly resumed?: boolean;
}

function host(sessionID: string, options: HostOptions = {}) {
  const entries: unknown[] = [];
  const appended: { readonly customType: string; readonly data: unknown }[] = [];
  const warnings: { readonly message: string; readonly fields?: Record<string, unknown> }[] = [];
  const reads: HeldRead[] = [];
  let appendFails = false;
  let live = sessionID;
  let loaded = false;
  let loads = 0;
  const loadStarted = Promise.withResolvers<void>();
  const loadFinished = Promise.withResolvers<void>();
  const deps: StaleAsksStopDeps = {
    readOpenAsks: (session, signal) => {
      const answer = Promise.withResolvers<StaleAsksRead | null>();
      reads.push({ sessionID: session, signal, answer });
      const given = options.respond?.(session);
      if (given instanceof Error) answer.reject(given);
      else if (given !== undefined) answer.resolve(given);
      return answer.promise;
    },
    shuttingDown: options.shuttingDown ?? (() => false),
    env: options.env ?? {},
    now: () => T_MS,
    logger: { warn: (message, fields) => warnings.push({ message, fields }) },
  };
  const copies: Map<string, Handler>[] = [];
  for (let copy = 0; copy < (options.copies ?? 1); copy += 1) {
    const handlers = new Map<string, Handler>();
    const pi = {
      on: (event: string, handler: Handler) => handlers.set(event, handler),
      appendEntry: (customType: string, data: unknown) => {
        if (appendFails) throw new Error("the session file is not writable");
        appended.push({ customType, data });
        entries.push({ type: "custom", customType, data });
      },
    } as unknown as PiApi;
    registerStaleAsksStop(pi, deps);
    copies.push(handlers);
  }
  const sessionManager =
    options.branchOnly === true
      ? { getSessionId: () => live, getBranch: () => entries }
      : options.resumed === true
        ? {
            getSessionId: () => live,
            getEntries: () => {
              if (!loaded) throw new TestSessionHistoryNotLoadedError("list every entry");
              return entries;
            },
            isHistoryLoaded: () => loaded,
            loadHistory: async () => {
              loads += 1;
              loadStarted.resolve();
              await loadFinished.promise;
              loaded = true;
            },
            readReducer: <State, Answer, Query>(
              reducer: SessionReducer<State, Answer, Query>,
              query: Query
            ): Answer => {
              if (!loaded) {
                throw new TestSessionHistoryNotLoadedError(
                  "read a resume record after its rules or clock changed"
                );
              }
              const state = foldReducer(
                reducer as SessionReducer<State, unknown, never>,
                entries,
                entries
              );
              return reducer.read(state, T_MS, query);
            },
          }
        : { getSessionId: () => live, getEntries: () => entries };
  const context = {
    hasUI: options.hasUI ?? true,
    agent: options.agent ?? { kind: "main" },
    sessionManager,
  } as unknown as SessionContext;
  const emit = async (name: string, event: object): Promise<unknown[]> => {
    const results: unknown[] = [];
    for (const handlers of copies) {
      const handler = handlers.get(name);
      if (handler === undefined) throw new Error(`a copy registered no ${name} handler`);
      results.push(await handler(event, context));
    }
    return results.filter((result) => result !== undefined);
  };
  return {
    appended,
    entries,
    reads,
    warnings,
    moveTo: (next: string) => {
      live = next;
    },
    failAppends: () => {
      appendFails = true;
    },
    loadStarted: loadStarted.promise,
    finishLoad: () => loadFinished.resolve(),
    loads: () => loads,
    stop: (fields: Record<string, unknown> = {}) =>
      emit("session_stop", {
        signal: new AbortController().signal,
        last_assistant_message: { role: "assistant", stopReason: "stop" },
        ...fields,
      }),
    end: (fields: Record<string, unknown> = {}) => emit("agent_end", fields),
    start: () => emit("agent_start", {}),
    tree: () => emit("session_tree", {}),
  };
}

function reminder(answers: readonly unknown[]): string {
  expect(answers).toHaveLength(1);
  const [answer] = answers;
  expect(answer).toMatchObject({ continue: true });
  const text =
    typeof answer === "object" && answer !== null && "additionalContext" in answer
      ? answer.additionalContext
      : undefined;
  if (typeof text !== "string") throw new Error(`the continuation carries no text: ${answer}`);
  return text;
}

// If this test fails because it is brittle, delete it.
test("a 25-hour ask continues the stop once, listing its age, and the continuation's start stamps the live session", async () => {
  const session = host("ses-stamp", { respond: () => snapshot(T, 25 * HOUR_SECONDS) });

  const text = reminder(await session.stop());
  expect(text).toContain("1d 1h");
  expect(text).toContain("ACME-1");
  expect(text).toContain("The deploy");
  expect(text).toContain(`ask ${ASK_ID}`);
  expect(session.reads.map((read) => read.sessionID)).toEqual(["ses-stamp"]);
  expect(session.appended).toEqual([]);

  await session.end({ willContinue: true });
  await session.start();
  expect(session.appended).toEqual([
    {
      customType: STALE_ASKS_PROMPTED_ENTRY,
      data: { session_id: "ses-stamp", prompted: { [ASK_ID]: T } },
    },
  ]);
});

test("an end that goes on writes nothing, and the continuation's start writes exactly one entry for the live session", async () => {
  let asOf = T;
  const session = host("ses-taken", { respond: () => snapshot(asOf, 25 * HOUR_SECONDS) });

  reminder(await session.stop());
  await session.end({ willContinue: true });
  expect(session.appended).toEqual([]);

  await session.start();
  expect(session.appended).toEqual([
    {
      customType: STALE_ASKS_PROMPTED_ENTRY,
      data: { session_id: "ses-taken", prompted: { [ASK_ID]: T } },
    },
  ]);
  await session.end({});
  asOf = at(HOUR_SECONDS);
  await session.start();
  expect(await session.stop()).toEqual([]);
  expect(session.appended).toHaveLength(1);
});

test("an end that goes on, then the same end again without willContinue and no run's start, stamps nothing and the next stop prompts again", async () => {
  const session = host("ses-republished", { respond: () => snapshot(T, 25 * HOUR_SECONDS) });

  reminder(await session.stop());
  await session.end({ willContinue: true });
  await session.end({});
  expect(session.appended).toEqual([]);

  reminder(await session.stop());
  expect(session.appended).toEqual([]);
});

test("an ask a second short of the threshold continues nothing and stamps nothing", async () => {
  const session = host("ses-young", { respond: () => snapshot(T, 24 * HOUR_SECONDS - 1) });

  expect(await session.stop()).toEqual([]);
  await session.end({});
  expect(session.reads).toHaveLength(1);
  expect(session.appended).toEqual([]);
});

test("a stamped ask is quiet until one span after its stamp, then due again", async () => {
  let asOf = T;
  let age = 25 * HOUR_SECONDS;
  const session = host("ses-span", { respond: () => snapshot(asOf, age) });
  reminder(await session.stop());
  await session.end({ willContinue: true });
  await session.start();
  await session.end({});

  asOf = at(24 * HOUR_SECONDS - 1);
  age = 49 * HOUR_SECONDS - 1;
  await session.start();
  expect(await session.stop()).toEqual([]);
  await session.end({});

  asOf = at(24 * HOUR_SECONDS);
  age = 49 * HOUR_SECONDS;
  await session.start();
  expect(reminder(await session.stop())).toContain("2d 1h · question");
  await session.end({ willContinue: true });
  await session.start();
  expect(session.appended.map((entry) => entry.data)).toEqual([
    { session_id: "ses-span", prompted: { [ASK_ID]: T } },
    { session_id: "ses-span", prompted: { [ASK_ID]: at(24 * HOUR_SECONDS) } },
  ]);
});

test("a mandatory stop, whose end does not continue, stamps nothing and the next stop prompts again", async () => {
  const session = host("ses-mandatory", { respond: () => snapshot(T, 25 * HOUR_SECONDS) });

  reminder(await session.stop());
  await session.end({});
  expect(session.appended).toEqual([]);

  await session.start();
  reminder(await session.stop());
  await session.end({ willContinue: true });
  await session.start();
  expect(session.appended).toHaveLength(1);
});

test("an end that waits on background work leaves the commit to the end after the stop pass", async () => {
  const session = host("ses-async", { respond: () => snapshot(T, 25 * HOUR_SECONDS) });

  reminder(await session.stop());
  await session.end({ willContinue: true, awaitingAsyncWork: true });
  expect(session.appended).toEqual([]);
  await session.end({ willContinue: true });
  await session.start();
  expect(session.appended).toHaveLength(1);
});

test("a run that starts before any end settled the reminder drops it unstamped", async () => {
  const session = host("ses-dropped", { respond: () => snapshot(T, 25 * HOUR_SECONDS) });

  reminder(await session.stop());
  await session.start();
  await session.end({ willContinue: true });
  await session.start();
  expect(session.appended).toEqual([]);
});

test("a continuation the host cancels before its run starts aborts the pass's signal, which drops the commit unstamped, and the next stop prompts again", async () => {
  const session = host("ses-cancelled", { respond: () => snapshot(T, 25 * HOUR_SECONDS) });
  const pass = new AbortController();

  reminder(await session.stop({ signal: pass.signal }));
  await session.end({ willContinue: true });
  pass.abort(new Error("the user pressed Esc"));
  await session.start();
  expect(session.appended).toEqual([]);

  reminder(await session.stop());
});

test("a move along the session tree before the continuation's run starts drops the commit an end took unstamped, and the next stop prompts again", async () => {
  const session = host("ses-tree", { respond: () => snapshot(T, 25 * HOUR_SECONDS) });
  const pass = new AbortController();

  reminder(await session.stop({ signal: pass.signal }));
  await session.end({ willContinue: true });
  await session.tree();
  expect(getEventListeners(pass.signal, "abort")).toEqual([]);
  await session.start();
  expect(session.appended).toEqual([]);

  reminder(await session.stop());
});

test("an end that does not go on and the continuation's start leave no listener on the pass's signal, and an abort after the start changes nothing", async () => {
  let asOf = T;
  const session = host("ses-uncancelled", { respond: () => snapshot(asOf, 25 * HOUR_SECONDS) });
  const pass = new AbortController();

  reminder(await session.stop({ signal: pass.signal }));
  await session.end({});
  expect(getEventListeners(pass.signal, "abort")).toEqual([]);

  reminder(await session.stop({ signal: pass.signal }));
  await session.end({ willContinue: true });
  await session.start();
  expect(session.appended).toEqual([
    {
      customType: STALE_ASKS_PROMPTED_ENTRY,
      data: { session_id: "ses-uncancelled", prompted: { [ASK_ID]: T } },
    },
  ]);
  expect(getEventListeners(pass.signal, "abort")).toEqual([]);

  pass.abort(new Error("the user pressed Esc"));
  await session.end({});
  asOf = at(HOUR_SECONDS);
  await session.start();
  expect(await session.stop()).toEqual([]);
  expect(session.appended).toHaveLength(1);
});

test("a session switch while the read is held reaches neither session", async () => {
  const session = host("ses-switch-a");
  const pass = session.stop();
  const [held] = session.reads;
  if (held === undefined) throw new Error("the stop made no read");
  expect(held.sessionID).toBe("ses-switch-a");

  session.moveTo("ses-switch-b");
  held.answer.resolve(snapshot(T, 25 * HOUR_SECONDS));
  expect(await pass).toEqual([]);
  await session.end({ willContinue: true });
  await session.start();
  session.moveTo("ses-switch-a");
  await session.end({ willContinue: true });
  await session.start();
  expect(session.appended).toEqual([]);
});

test("two loaded copies make one read and one continuation, and share the cooldown", async () => {
  let asOf = T;
  const session = host("ses-copies", {
    copies: 2,
    respond: () => snapshot(asOf, 25 * HOUR_SECONDS),
  });

  reminder(await session.stop());
  expect(session.reads).toHaveLength(1);
  await session.end({ willContinue: true });
  await session.start();
  expect(session.appended).toHaveLength(1);

  await session.end({});
  asOf = at(HOUR_SECONDS);
  await session.start();
  expect(await session.stop()).toEqual([]);
  expect(session.reads).toHaveLength(2);
});

test("two loaded copies whose appendEntry fails still prompt once and keep the cooldown in this process", async () => {
  let asOf = T;
  const session = host("ses-copies-unwritten", {
    copies: 2,
    respond: () => snapshot(asOf, 25 * HOUR_SECONDS),
  });
  session.failAppends();

  reminder(await session.stop());
  await session.end({ willContinue: true });
  await session.start();
  expect(session.appended).toEqual([]);
  expect(session.warnings).toEqual([
    expect.objectContaining({
      message: expect.stringContaining("could not record its reminder in the transcript"),
    }),
  ]);

  await session.end({});
  asOf = at(HOUR_SECONDS);
  await session.start();
  expect(await session.stop()).toEqual([]);
  expect(session.reads).toHaveLength(2);
});

test("a stamp on another branch of the session file still holds", async () => {
  const session = host("ses-branches", {
    respond: () => snapshot(at(HOUR_SECONDS), 26 * HOUR_SECONDS),
  });
  session.entries.push(
    {
      type: "custom",
      customType: STALE_ASKS_PROMPTED_ENTRY,
      data: { session_id: "ses-branches", prompted: { [ASK_ID]: T } },
    },
    { type: "message", message: { role: "user", content: "Second question." } }
  );
  expect(await session.stop()).toEqual([]);
});

test("a host with no getEntries is read on its branch", async () => {
  const session = host("ses-branch-only", {
    branchOnly: true,
    respond: () => snapshot(at(HOUR_SECONDS), 26 * HOUR_SECONDS),
  });
  session.entries.push({
    type: "custom",
    customType: STALE_ASKS_PROMPTED_ENTRY,
    data: { session_id: "ses-branch-only", prompted: { [ASK_ID]: T } },
  });
  expect(await session.stop()).toEqual([]);
});

test("a resumed session whose record cannot answer loads its older entries once and keeps the stamp they hold", async () => {
  const session = host("ses-resumed", {
    resumed: true,
    respond: () => snapshot(at(HOUR_SECONDS), 26 * HOUR_SECONDS),
  });
  session.entries.push({
    type: "custom",
    customType: STALE_ASKS_PROMPTED_ENTRY,
    data: { session_id: "ses-resumed", prompted: { [ASK_ID]: T } },
  });
  const pass = session.stop();
  await session.loadStarted;
  session.finishLoad();
  expect(await pass).toEqual([]);
  expect(session.loads()).toBe(1);
});

test("a resumed session with no stamp whose record cannot answer loads its older entries and still continues the stop: an empty ledger is no move", async () => {
  const session = host("ses-resumed-unstamped", {
    resumed: true,
    respond: () => snapshot(T, 25 * HOUR_SECONDS),
  });
  const pass = session.stop();
  await session.loadStarted;
  session.finishLoad();
  expect(reminder(await pass)).toContain(`ask ${ASK_ID}`);
  expect(session.loads()).toBe(1);
});

test("a session switch while the stop loads the older entries reaches neither session", async () => {
  const session = host("ses-load-a", {
    resumed: true,
    respond: () => snapshot(T, 25 * HOUR_SECONDS),
  });
  const pass = session.stop();
  await session.loadStarted;
  session.moveTo("ses-load-b");
  session.finishLoad();
  expect(await pass).toEqual([]);
  await session.end({ willContinue: true });
  await session.start();
  session.moveTo("ses-load-a");
  await session.end({ willContinue: true });
  await session.start();
  expect(session.appended).toEqual([]);
});

test("a fork, under a new session id, inherits none of its parent's stamps", async () => {
  const session = host("ses-fork-child", {
    respond: () => snapshot(at(HOUR_SECONDS), 26 * HOUR_SECONDS),
  });
  session.entries.push({
    type: "custom",
    customType: STALE_ASKS_PROMPTED_ENTRY,
    data: { session_id: "ses-fork-parent", prompted: { [ASK_ID]: T } },
  });

  reminder(await session.stop());
  await session.end({ willContinue: true });
  await session.start();
  expect(session.appended.map((entry) => entry.data)).toEqual([
    { session_id: "ses-fork-child", prompted: { [ASK_ID]: at(HOUR_SECONDS) } },
  ]);
});

test("a failed read continues nothing, is logged once, and leaves the ledger as it was", async () => {
  let answer: StaleAsksRead | Error = new Error("503 Service Unavailable");
  let asOf = T;
  const session = host("ses-failing", {
    respond: () => (answer instanceof Error ? answer : snapshot(asOf, 25 * HOUR_SECONDS)),
  });
  session.entries.push({
    type: "custom",
    customType: STALE_ASKS_PROMPTED_ENTRY,
    data: { session_id: "ses-failing", prompted: { [ASK_ID]: at(-HOUR_SECONDS) } },
  });

  expect(await session.stop()).toEqual([]);
  expect(await session.stop()).toEqual([]);
  await session.end({ willContinue: true });
  await session.start();
  expect(session.appended).toEqual([]);
  expect(session.warnings).toEqual([
    {
      message: expect.stringContaining("could not read the session's open asks"),
      fields: { sessionID: "ses-failing", error: expect.stringContaining("503") },
    },
  ]);

  answer = snapshot(asOf, 25 * HOUR_SECONDS);
  asOf = at(24 * HOUR_SECONDS - HOUR_SECONDS - 1);
  expect(await session.stop()).toEqual([]);
  asOf = at(24 * HOUR_SECONDS - HOUR_SECONDS);
  reminder(await session.stop());
});

test.each([
  ["no UI", "ses-guard-ui", { hasUI: false }, undefined],
  ["another active stop hook", "ses-guard-hook", undefined, { stop_hook_active: true }],
  ["reminders disabled", "ses-guard-off", { env: { ENVOY_STALE_ASK_HOURS: "0" } }, undefined],
  ["shutting down", "ses-guard-stop", { shuttingDown: () => true }, undefined],
  ["an aborted pass", "ses-guard-abort", undefined, { signal: AbortSignal.abort() }],
  ["a subagent", "ses-guard-sub", { agent: { kind: "sub" } }, undefined],
  ["no session ID", "", undefined, undefined],
] as const satisfies readonly (readonly [
  string,
  string,
  HostOptions | undefined,
  Record<string, unknown> | undefined,
])[])("skips the Dispatch read: %s", async (_, sessionID, options, fields) => {
  const session = host(sessionID, { respond: () => snapshot(T, 25 * HOUR_SECONDS), ...options });
  expect(await session.stop(fields)).toEqual([]);
  expect(session.reads).toEqual([]);
  expect(session.appended).toEqual([]);
});

test.each([
  ["a provider error", { role: "assistant", stopReason: "error", errorMessage: "provider failed" }],
  ["truncation", { role: "assistant", stopReason: "length" }],
  ["cancellation", { role: "assistant", stopReason: "aborted" }],
  ["a tool call", { role: "assistant", stopReason: "toolUse" }],
  ["no reply", undefined],
] as const)("leaves the ask due after a turn that ends with %s", async (_, last) => {
  const session = host(`ses-unsettled-${last?.stopReason ?? "no-reply"}`, {
    respond: () => snapshot(T, 25 * HOUR_SECONDS),
  });
  expect(await session.stop({ last_assistant_message: last })).toEqual([]);
  expect(session.reads).toEqual([]);
  await session.end({});
  await session.start();
  expect(session.appended).toEqual([]);
  expect(reminder(await session.stop())).toContain(`ask ${ASK_ID}`);
  expect(session.reads).toHaveLength(1);
});

test("a session that answered ready_for_update is not read or continued until its next run starts", async () => {
  const session = host("ses-update", { respond: () => snapshot(T, 25 * HOUR_SECONDS) });
  markUpdateAnswered("ses-update");
  try {
    expect(await session.stop()).toEqual([]);
    expect(session.reads).toEqual([]);

    await session.start();
    expect(hasUpdateAnswered("ses-update")).toBe(false);
    reminder(await session.stop());
    expect(session.reads).toHaveLength(1);
  } finally {
    clearUpdateAnswered("ses-update");
  }
});
