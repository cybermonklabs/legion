import { expect, test } from "bun:test";
import { getEventListeners } from "node:events";
import type { OpenAsk, OpenAsksResponse } from "@legion/contracts";
import type { PiApi, SessionContext } from "@legion/pi-shared/pi-types";
import {
  clearUpdateAnswered,
  hasUpdateAnswered,
  markUpdateAnswered,
} from "@legion/pi-shared/update-answered";
import {
  registerStaleAsksStop,
  STALE_ASKS_PROMPTED_ENTRY,
  type StaleAsksRead,
  type StaleAsksStopDeps,
} from "./stale-asks-stop";

// The turn-end stale-ask check against a host of this file's own: the cases a real Oh My Pi cannot
// be brought to on demand (a session that moves while the read is held at a chosen moment, an
// `appendEntry` that throws, each guard on its own) and the rule each real-host row of
// `extensions/stale-asks-omp.test.ts` rests on. The process-wide record the copies share lives on
// `globalThis`, so every case names sessions of its own.

const HOUR_SECONDS = 3_600;
const T = "2026-12-01T12:00:00.000Z";
const T_MS = Date.parse(T);
const ASK_ID = "00000000-0000-4000-8000-000000000001";

/** `T` moved by `seconds`. */
function at(seconds: number): string {
  return new Date(T_MS + seconds * 1000).toISOString();
}

/** One open question of the session, `ageSeconds` old. */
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

/** Dispatch's answer at `asOf`: the one ask, `ageSeconds` old then. */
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

/** A read the case answers by hand: the session and signal it was made with. */
interface HeldRead {
  readonly sessionID: string;
  readonly signal: AbortSignal;
  readonly answer: PromiseWithResolvers<StaleAsksRead | null>;
}

/** How a case's host differs from one copy, with a UI, on a main agent's session: `respond`
 *  answers a read at once, and where it gives undefined the read is held until the case answers
 *  it; `branchOnly` is a host whose session manager lists the active branch alone. */
interface HostOptions {
  readonly copies?: number;
  readonly env?: Readonly<Record<string, string | undefined>>;
  readonly shuttingDown?: () => boolean;
  readonly respond?: (sessionID: string) => StaleAsksRead | null | Error | undefined;
  readonly hasUI?: boolean;
  readonly agent?: SessionContext["agent"];
  readonly branchOnly?: boolean;
}

/**
 * A host of `copies` loaded copies of the check over one session file: every copy's handlers in
 * load order, the entries `appendEntry` wrote, which `getEntries` hands back, and each read the
 * copies made.
 */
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
      : { getSessionId: () => live, getEntries: () => entries };
  const context = {
    hasUI: options.hasUI ?? true,
    agent: options.agent ?? { kind: "main" },
    sessionManager,
  } as unknown as SessionContext;
  /** Runs `event` through every copy's handler of `name`, in load order, with the one event. */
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
    /** A stop pass's answers, from every copy, the undefined ones left out. The pass settles a
     *  turn normally unless `fields` hands it another `last_assistant_message`. */
    stop: (fields: Record<string, unknown> = {}) =>
      emit("session_stop", {
        signal: new AbortController().signal,
        last_assistant_message: { role: "assistant", stopReason: "stop" },
        ...fields,
      }),
    end: (fields: Record<string, unknown> = {}) => emit("agent_end", fields),
    start: () => emit("agent_start", {}),
    /** A move along the session tree, which keeps the session id. */
    tree: () => emit("session_tree", {}),
  };
}

/** The reminder text of the one continuation `answers` holds. */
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

test("a 25-hour ask continues the stop once, listing its age, and the continuation's start stamps the live session", async () => {
  const session = host("ses-stamp", { respond: () => snapshot(T, 25 * HOUR_SECONDS) });

  const text = reminder(await session.stop());
  expect(text).toContain("- [QUESTION] 1d 1h · question · waiting on human · ACME-1: The deploy");
  expect(text).toContain(`ask ${ASK_ID}`);
  expect(session.reads.map((read) => read.sessionID)).toEqual(["ses-stamp"]);
  // Nothing is written until the continuation runs.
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
  // The continuation's own end, the next run's start and its quiet stop write nothing more.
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
  // The hidden turn's prompt started no run: the host dropped the continuation and publishes the
  // end it had announced again, with no `willContinue`.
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
  // The continuation runs and ends.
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

  // The host runs every handler on such a route and drops their answers.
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
  // Esc, `/new`, a session reset or `/btw` in the hidden turn's setup: the host aborts the signal
  // it handed the pass, drops the continuation and publishes no further end.
  pass.abort(new Error("the user pressed Esc"));
  // The user's next run.
  await session.start();
  expect(session.appended).toEqual([]);

  reminder(await session.stop());
});

test("a move along the session tree before the continuation's run starts drops the commit an end took unstamped, and the next stop prompts again", async () => {
  const session = host("ses-tree", { respond: () => snapshot(T, 25 * HOUR_SECONDS) });
  const pass = new AbortController();

  reminder(await session.stop({ signal: pass.signal }));
  await session.end({ willContinue: true });
  // The move raises the host's prompt generation, so the hidden turn's setup gives up and the host
  // clears the end it took without publishing it again. It aborts nothing and keeps the session id.
  await session.tree();
  expect(getEventListeners(pass.signal, "abort")).toEqual([]);
  // The user's next run, under the same session id.
  await session.start();
  expect(session.appended).toEqual([]);

  reminder(await session.stop());
});

test("an end that does not go on and the continuation's start leave no listener on the pass's signal, and an abort after the start changes nothing", async () => {
  let asOf = T;
  const session = host("ses-uncancelled", { respond: () => snapshot(asOf, 25 * HOUR_SECONDS) });
  // The host hands every pass the same signal until it cancels one.
  const pass = new AbortController();

  // A mandatory stop: its end does not go on and drops the commit.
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

  // Esc during the continuation's run, after its start wrote the stamp.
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
  // B's run settles as the host goes on with it: nothing of A's is written under either id.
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

  // The continuation's end, then the next run.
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

  // The next stop, whichever copy claims it, reads the cooldown this process kept.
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
  // The stamp an earlier branch left, then the branch the session moved to.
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

test("a fork, under a new session id, inherits none of its parent's stamps", async () => {
  const session = host("ses-fork-child", {
    respond: () => snapshot(at(HOUR_SECONDS), 26 * HOUR_SECONDS),
  });
  // What the fork copied from its parent's file.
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

  // Dispatch is back: one span after the stamp the ledger held, the ask is due again.
  answer = snapshot(asOf, 25 * HOUR_SECONDS);
  asOf = at(24 * HOUR_SECONDS - HOUR_SECONDS - 1);
  expect(await session.stop()).toEqual([]);
  asOf = at(24 * HOUR_SECONDS - HOUR_SECONDS);
  reminder(await session.stop());
});

test("each guard ends the stop before any Dispatch read", async () => {
  const old = () => snapshot(T, 25 * HOUR_SECONDS);
  const aborted = new AbortController();
  aborted.abort(new Error("the pass was interrupted"));
  const cases: readonly {
    readonly name: string;
    readonly sessionID: string;
    readonly options?: HostOptions;
    readonly fields?: Record<string, unknown>;
  }[] = [
    { name: "no UI", sessionID: "ses-guard-ui", options: { hasUI: false } },
    { name: "stop_hook_active", sessionID: "ses-guard-hook", fields: { stop_hook_active: true } },
    {
      name: "ENVOY_STALE_ASK_HOURS=0",
      sessionID: "ses-guard-off",
      options: { env: { ENVOY_STALE_ASK_HOURS: "0" } },
    },
    { name: "shutting down", sessionID: "ses-guard-stop", options: { shuttingDown: () => true } },
    { name: "an aborted pass", sessionID: "ses-guard-abort", fields: { signal: aborted.signal } },
    { name: "a subagent", sessionID: "ses-guard-sub", options: { agent: { kind: "sub" } } },
    { name: "no session id yet", sessionID: "" },
  ];
  for (const { name, sessionID, options, fields } of cases) {
    const session = host(sessionID, { respond: old, ...options });
    expect({ name, answers: await session.stop(fields) }).toEqual({ name, answers: [] });
    expect({ name, reads: session.reads.length }).toEqual({ name, reads: 0 });
  }
});

// A provider refusal (the `error` row: pi-legion's `cyber_policy` ladder continues that same
// stop), a truncation, an abort, a reply ending on a tool call and a pass with no reply of its own
// end no normal turn, so the check reads and continues none of them, and their asks stay due.
test("a stop whose turn did not settle normally makes no read and stamps nothing, and the next normal stop prompts", async () => {
  const cases: readonly { readonly name: string; readonly last: unknown }[] = [
    {
      name: "error",
      last: {
        role: "assistant",
        stopReason: "error",
        errorMessage: "cyber_policy: flagged for possible cybersecurity risk",
      },
    },
    { name: "length", last: { role: "assistant", stopReason: "length" } },
    {
      name: "aborted",
      last: { role: "assistant", stopReason: "aborted", errorMessage: "Interrupted by user" },
    },
    { name: "toolUse", last: { role: "assistant", stopReason: "toolUse" } },
    { name: "no-reply", last: undefined },
  ];
  for (const { name, last } of cases) {
    const session = host(`ses-unsettled-${name}`, {
      respond: () => snapshot(T, 25 * HOUR_SECONDS),
    });
    expect({ name, answers: await session.stop({ last_assistant_message: last }) }).toEqual({
      name,
      answers: [],
    });
    expect({ name, reads: session.reads.length }).toEqual({ name, reads: 0 });
    // The run ends without going on, and the next run settles normally: the ask stayed due.
    await session.end({});
    await session.start();
    expect({ name, appended: session.appended }).toEqual({ name, appended: [] });
    expect(reminder(await session.stop())).toContain(`ask ${ASK_ID}`);
    expect({ name, reads: session.reads.length }).toEqual({ name, reads: 1 });
  }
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
