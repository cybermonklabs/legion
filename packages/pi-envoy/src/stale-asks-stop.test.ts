import { expect, test } from "bun:test";
import { getEventListeners } from "node:events";
import type { OpenAsk, OpenAsksResponse } from "@legion/contracts";
import type { PiApi, SessionContext } from "@legion/pi-shared/pi-types";
import {
  clearUpdateAnswered,
  hasUpdateAnswered,
  markUpdateAnswered,
} from "@legion/pi-shared/update-answered";
import { settled } from "@legion/test-fixtures/wait";
import {
  registerStaleAsksStop,
  STALE_ASKS_PROMPTED_ENTRY,
  type StaleAsksRead,
  type StaleAsksStopDeps,
} from "./stale-asks-stop";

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

function noAsks(asOf: string): StaleAsksRead {
  const answer: OpenAsksResponse = {
    as_of: asOf,
    asks: [],
    count: 0,
    opened_since: false,
    session_id: "",
    waiting_on_agent: 0,
    waiting_on_human: 0,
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
  readonly respond?: (sessionID: string, index: number) => StaleAsksRead | null | Error | undefined;
  readonly hasUI?: boolean;
  readonly agent?: SessionContext["agent"];
  readonly branchOnly?: boolean;
}

function host(sessionID: string, options: HostOptions = {}) {
  const entries: unknown[] = [];
  const appended: { readonly customType: string; readonly data: unknown }[] = [];
  const warnings: { readonly message: string; readonly fields?: Record<string, unknown> }[] = [];
  const reads: HeldRead[] = [];
  let appendFails = false;
  let live = sessionID;
  const deps: StaleAsksStopDeps = {
    readOpenAsks: (session, signal) => {
      const answer = Promise.withResolvers<StaleAsksRead | null>();
      const index = reads.length;
      reads.push({ sessionID: session, signal, answer });
      const given = options.respond?.(session, index);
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
    switchTo: async (next: string) => {
      live = next;
      for (const handlers of copies)
        await handlers.get("session_switch")?.({ reason: "new" }, context);
    },
    failAppends: () => {
      appendFails = true;
    },
    stop: (fields: Record<string, unknown> = {}) =>
      emit("session_stop", {
        signal: new AbortController().signal,
        last_assistant_message: { role: "assistant", stopReason: "stop" },
        ...fields,
      }),
    end: (fields: Record<string, unknown> = {}) => emit("agent_end", fields),
    start: () => emit("agent_start", {}),
    tree: () => emit("session_tree", {}),
    fire: (name: string) => emit(name, {}),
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
  await session.start();

  const text = reminder(await session.stop());
  expect(text).toContain("1d 1h");
  expect(text).toContain("ACME-1");
  expect(text).toContain("The deploy");
  expect(text).toContain(`ask ${ASK_ID}`);
  expect(session.reads.map((read) => read.sessionID)).toEqual(["ses-stamp", "ses-stamp"]);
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
  await session.start();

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
  await session.start();

  reminder(await session.stop());
  await session.end({ willContinue: true });
  await session.end({});
  expect(session.appended).toEqual([]);

  reminder(await session.stop());
  expect(session.appended).toEqual([]);
});

test("an ask a second short of the threshold continues nothing and stamps nothing", async () => {
  const session = host("ses-young", { respond: () => snapshot(T, 24 * HOUR_SECONDS - 1) });
  await session.start();

  expect(await session.stop()).toEqual([]);
  await session.end({});
  expect(session.reads).toHaveLength(1);
  expect(session.appended).toEqual([]);
});

test("a stamped ask is quiet until one span after its stamp, then due again", async () => {
  let asOf = T;
  let age = 25 * HOUR_SECONDS;
  const session = host("ses-span", { respond: () => snapshot(asOf, age) });
  await session.start();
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
  await session.start();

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
  await session.start();

  reminder(await session.stop());
  await session.end({ willContinue: true, awaitingAsyncWork: true });
  expect(session.appended).toEqual([]);
  await session.end({ willContinue: true });
  await session.start();
  expect(session.appended).toHaveLength(1);
});

test("a run that starts before any end settled the reminder drops it unstamped", async () => {
  const session = host("ses-dropped", { respond: () => snapshot(T, 25 * HOUR_SECONDS) });
  await session.start();

  reminder(await session.stop());
  await session.start();
  await session.end({ willContinue: true });
  await session.start();
  expect(session.appended).toEqual([]);
});

test("a continuation the host cancels before its run starts aborts the pass's signal, which drops the commit unstamped, and the next stop prompts again", async () => {
  const session = host("ses-cancelled", { respond: () => snapshot(T, 25 * HOUR_SECONDS) });
  const pass = new AbortController();
  await session.start();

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
  await session.start();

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
  await session.start();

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

test("a session switch while the stop's read is held reaches neither session", async () => {
  const session = host("ses-switch-a", {
    respond: (_, index) => (index === 0 ? snapshot(T, 25 * HOUR_SECONDS) : undefined),
  });
  await session.start();
  const pass = session.stop();
  const held = session.reads[1];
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
  await session.start();

  reminder(await session.stop());
  expect(session.reads).toHaveLength(2);
  await session.end({ willContinue: true });
  await session.start();
  expect(session.appended).toHaveLength(1);

  await session.end({});
  asOf = at(HOUR_SECONDS);
  await session.start();
  expect(await session.stop()).toEqual([]);
  expect(session.reads).toHaveLength(4);
});

test("two loaded copies whose appendEntry fails still prompt once and keep the cooldown in this process", async () => {
  let asOf = T;
  const session = host("ses-copies-unwritten", {
    copies: 2,
    respond: () => snapshot(asOf, 25 * HOUR_SECONDS),
  });
  session.failAppends();
  await session.start();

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
  expect(session.reads).toHaveLength(4);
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
  await session.start();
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
  await session.start();
  expect(await session.stop()).toEqual([]);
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
  await session.start();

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
  await session.start();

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
  await session.start();
  expect(await session.stop()).toEqual([]);
  asOf = at(24 * HOUR_SECONDS - HOUR_SECONDS);
  await session.start();
  reminder(await session.stop());
});

test("a stop whose fresh read fails continues nothing and is logged", async () => {
  const session = host("ses-fresh-failing", {
    respond: (_, index) =>
      index === 0 ? snapshot(T, 25 * HOUR_SECONDS) : new Error("503 Service Unavailable"),
  });
  await session.start();

  expect(await session.stop()).toEqual([]);
  expect(session.reads).toHaveLength(2);
  expect(session.warnings).toEqual([
    {
      message: expect.stringContaining("could not read the session's open asks"),
      fields: { sessionID: "ses-fresh-failing", error: expect.stringContaining("503") },
    },
  ]);
});

test.each([
  ["no UI", "ses-guard-ui", { hasUI: false }, undefined, 0],
  ["another active stop hook", "ses-guard-hook", undefined, { stop_hook_active: true }, 1],
  ["reminders disabled", "ses-guard-off", { env: { ENVOY_STALE_ASK_HOURS: "0" } }, undefined, 0],
  ["shutting down", "ses-guard-stop", { shuttingDown: () => true }, undefined, 0],
  ["an aborted pass", "ses-guard-abort", undefined, { signal: AbortSignal.abort() }, 1],
  ["a subagent", "ses-guard-sub", { agent: { kind: "sub" } }, undefined, 0],
  ["no session ID", "", undefined, undefined, 0],
] as const satisfies readonly (readonly [
  string,
  string,
  HostOptions | undefined,
  Record<string, unknown> | undefined,
  number,
])[])("skips the stop's Dispatch read: %s", async (_, sessionID, options, fields, startReads) => {
  const session = host(sessionID, { respond: () => snapshot(T, 25 * HOUR_SECONDS), ...options });
  await session.start();
  expect(session.reads).toHaveLength(startReads);
  expect(await session.stop(fields)).toEqual([]);
  expect(session.reads).toHaveLength(startReads);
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
  await session.start();
  expect(await session.stop({ last_assistant_message: last })).toEqual([]);
  expect(session.reads).toHaveLength(1);
  await session.end({});
  await session.start();
  expect(session.appended).toEqual([]);
  expect(reminder(await session.stop())).toContain(`ask ${ASK_ID}`);
  expect(session.reads).toHaveLength(3);
});

test("a session that answered ready_for_update makes no stop read and is not continued until its next run starts", async () => {
  const session = host("ses-update", { respond: () => snapshot(T, 25 * HOUR_SECONDS) });
  await session.start();
  markUpdateAnswered("ses-update");
  try {
    expect(await session.stop()).toEqual([]);
    expect(session.reads).toHaveLength(1);

    await session.start();
    expect(hasUpdateAnswered("ses-update")).toBe(false);
    reminder(await session.stop());
    expect(session.reads).toHaveLength(3);
  } finally {
    clearUpdateAnswered("ses-update");
  }
});

test("a run that starts while the last turn-start read is still out makes no second read and ends on that read's answer", async () => {
  const session = host("ses-still-out", {
    respond: (_, index) => (index === 0 ? undefined : snapshot(T, 25 * HOUR_SECONDS)),
  });
  await session.start();
  expect(await session.stop()).toEqual([]);
  await session.end({});

  await session.start();
  expect(session.reads).toHaveLength(1);
  const [first] = session.reads;
  first?.answer.resolve(snapshot(T, 25 * HOUR_SECONDS));
  await first?.answer.promise;
  reminder(await session.stop());
  expect(session.reads).toHaveLength(2);
});

test("a turn-start read that has not answered holds no stop: the stop ends with no reminder and no read of its own", async () => {
  const session = host("ses-unanswered");
  await session.start();

  const answers = await settled(
    "the stop to end while the turn-start read is unanswered",
    session.stop()
  );
  expect(answers).toEqual([]);
  expect(session.reads.map((read) => read.sessionID)).toEqual(["ses-unanswered"]);
});

test.each([
  ["no ask is due", "ses-none-due", undefined],
  ["the due ask is within its cooldown", "ses-cooled", { [ASK_ID]: at(-HOUR_SECONDS) }],
] as const)(
  "a turn-start read in which %s ends the stop with no read of its own",
  async (_, sessionID, prompted) => {
    const session = host(sessionID, {
      respond: () =>
        snapshot(T, prompted === undefined ? 24 * HOUR_SECONDS - 1 : 25 * HOUR_SECONDS),
    });
    if (prompted !== undefined) {
      session.entries.push({
        type: "custom",
        customType: STALE_ASKS_PROMPTED_ENTRY,
        data: { session_id: sessionID, prompted },
      });
    }
    await session.start();
    const atStart = session.reads.length;

    expect(await session.stop()).toEqual([]);
    expect(session.reads.slice(atStart)).toEqual([]);
    expect(atStart).toBe(1);
  }
);

test("a due ask in the turn-start read is read again at the stop, and the reminder holds the fresh answer", async () => {
  const session = host("ses-confirmed", {
    respond: (_, index) =>
      index === 0 ? snapshot(T, 25 * HOUR_SECONDS) : snapshot(at(HOUR_SECONDS), 26 * HOUR_SECONDS),
  });
  const pass = new AbortController();
  await session.start();

  const text = reminder(await session.stop({ signal: pass.signal }));
  expect(session.reads.map((read) => read.sessionID)).toEqual(["ses-confirmed", "ses-confirmed"]);
  expect(session.reads[1]?.signal).toBe(pass.signal);
  expect(text).toContain("1d 2h");
  expect(text).not.toContain("1d 1h");

  await session.end({ willContinue: true });
  await session.start();
  expect(session.appended.map((entry) => entry.data)).toEqual([
    { session_id: "ses-confirmed", prompted: { [ASK_ID]: at(HOUR_SECONDS) } },
  ]);
});

test("an ask answered during the turn gives no reminder: the stop's fresh read no longer lists it", async () => {
  const session = host("ses-answered", {
    respond: (_, index) => (index === 0 ? snapshot(T, 25 * HOUR_SECONDS) : noAsks(at(60))),
  });
  await session.start();

  expect(await session.stop()).toEqual([]);
  expect(session.reads).toHaveLength(2);
  await session.end({ willContinue: true });
  await session.start();
  expect(session.appended).toEqual([]);
});

test.each([
  ["answered before the switch", true],
  ["answered after the switch", false],
] as const)(
  "a session switch drops the turn-start read %s, in the new session and back in the old one",
  async (_, answeredFirst) => {
    const session = host("ses-switch-from", {
      respond: (sessionID, index) =>
        sessionID === "ses-switch-from" && index === 0 && !answeredFirst
          ? undefined
          : snapshot(T, 25 * HOUR_SECONDS),
    });
    await session.start();
    const held = [...session.reads];

    await session.switchTo("ses-switch-to");
    for (const read of held) read.answer.resolve(snapshot(T, 25 * HOUR_SECONDS));
    await Promise.all(held.map((read) => read.answer.promise));
    expect(await settled("the stop in the new session to end", session.stop())).toEqual([]);
    await session.switchTo("ses-switch-from");
    expect(await settled("the stop back in the old session to end", session.stop())).toEqual([]);
    expect(session.reads.map((read) => read.sessionID)).toEqual(["ses-switch-from"]);
  }
);

test("two sessions in one process keep their own turn-start reads: the second run's start neither aborts nor replaces the first's", async () => {
  const first = host("ses-process-a", {
    respond: (_, index) => (index === 0 ? undefined : snapshot(T, 25 * HOUR_SECONDS)),
  });
  const second = host("ses-process-b", { respond: () => snapshot(T, 25 * HOUR_SECONDS) });
  await first.start();
  await second.start();
  const [held] = first.reads;
  expect(held?.signal.aborted).toBe(false);
  held?.answer.resolve(snapshot(T, 25 * HOUR_SECONDS));
  await held?.answer.promise;

  reminder(await first.stop());
  reminder(await second.stop());
  expect(first.reads.map((read) => read.sessionID)).toEqual(["ses-process-a", "ses-process-a"]);
  expect(second.reads.map((read) => read.sessionID)).toEqual(["ses-process-b", "ses-process-b"]);
});

test.each(["session_branch", "session_shutdown"] as const)(
  "a %s aborts the held turn-start read, and its answer reminds no later stop",
  async (name) => {
    const session = host(`ses-dropped-${name}`, {
      respond: (_, index) => (index === 0 ? undefined : snapshot(T, 25 * HOUR_SECONDS)),
    });
    await session.start();
    const [held] = session.reads;

    await session.fire(name);
    expect(held?.signal.aborted).toBe(true);
    held?.answer.resolve(snapshot(T, 25 * HOUR_SECONDS));
    await held?.answer.promise;
    expect(await session.stop()).toEqual([]);
    expect(session.reads).toHaveLength(1);
  }
);
