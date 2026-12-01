import { describe, expect, test } from "bun:test";
import type {
  CompactionPreparation,
  HostModel,
  SessionBeforeCompactEvent,
} from "@legion/pi-shared/pi-types";
import {
  CYBER_POLICY_CONTINUE,
  CYBER_POLICY_RETRY_ENTRY,
  type CyberPolicyLadderContext,
  type CyberPolicyLadderSettings,
  createCyberPolicyLadder,
  cyberPolicyLadderSettings,
  DEFAULT_CYBER_POLICY_MESSAGE,
  LONGEST_RUNG_WAIT_MS,
  summarizeThrough,
} from "./cyber-policy-ladder";

/**
 * The ladder against fake deps: no Oh My Pi. The host's classifiers are the two predicates the
 * fixture writes, read from the refused message's own text as the host reads it: a refusal names
 * `cyber_policy`, and a call the host's hold held starts with the hold's own words
 * (`cyberPolicyHoldMessage`, `session/cyber-policy-closure.ts:13-19` at the pinned tag).
 */

const HOLD_PREFIX = "OpenAI refused content of this session (cyber_policy); no request goes to ";

const refused = (errorMessage = "cyber_policy: flagged for possible cybersecurity risk") => ({
  role: "assistant",
  stopReason: "error",
  errorMessage,
  content: [],
});
const held = () => refused(`${HOLD_PREFIX}standin/gpt-5.5 or another OpenAI route.`);
const otherError = () => refused("529 Overloaded");

const SETTINGS: CyberPolicyLadderSettings = {
  waitsMs: { retry: 15_000, message: 25_000, compact: 25_000, "weaker-model": 25_000 },
  message: DEFAULT_CYBER_POLICY_MESSAGE,
};

const WEAKER: HostModel = { provider: "openai", id: "gpt-5.4-mini", identity: { class: "openai" } };

type Ctx = CyberPolicyLadderContext;

/** An error of the name Oh My Pi's own rejection of a compaction carries. */
function named(name: string, message: string): Error {
  const error = new Error(message);
  error.name = name;
  return error;
}

/** What a case does inside the ladder's collaborators, set after the rig is made. */
interface Hooks {
  /** Runs inside the host's classifier of a refusal, and is awaited before it answers. */
  onRefusalCheck?: () => void | Promise<void>;
  /** Runs inside the host's classifier of OpenAI's own refusal, before it answers. */
  onRecordableCheck?: () => void;
  /** Runs inside `sameFamilyFallback`, before it answers. */
  onFallback?: () => void;
  /** Runs inside `wait`, before it answers. */
  onWait?: () => void;
  /** Runs inside `stepDownTo` once it has begun the switch, before it answers. */
  onStep?: () => void;
  /** What `stepDownTo` answers; true by default. */
  stepAnswer?: boolean;
}

function rig(options: { weaker?: HostModel; compact?: "ok" | "fails" | "absent" } = {}) {
  const calls: string[] = [];
  const waits: number[] = [];
  const warnings: string[] = [];
  const hooks: Hooks = {};
  /** The handlers the ladder registered on `session_before_compact`. */
  const beforeCompact: Array<(event: SessionBeforeCompactEvent) => void> = [];
  /** The settle budgets the ladder asked for, each a controller the case can abort. */
  const budgets: Array<{ readonly ms: number; readonly controller: AbortController }> = [];
  let failCompaction: ((error: Error) => void) | undefined;
  let finishCompaction: (() => void) | undefined;
  const ctx: Ctx =
    options.compact === "absent"
      ? {}
      : {
          compact: (compactOptions) => {
            calls.push(`compact ${compactOptions.origin} ${compactOptions.mode}`);
            const { promise, resolve, reject } = Promise.withResolvers<void>();
            finishCompaction = resolve;
            failCompaction = reject;
            return promise;
          },
        };
  const ladder = createCyberPolicyLadder<Ctx>({
    settings: SETTINGS,
    cyberPolicyRefusal: async (message) => {
      await hooks.onRefusalCheck?.();
      return (
        typeof message === "object" &&
        message !== null &&
        "errorMessage" in message &&
        String(message.errorMessage).includes("cyber_policy")
      );
    },
    recordableRefusal: async (message) => {
      hooks.onRecordableCheck?.();
      return (
        typeof message === "object" &&
        message !== null &&
        "errorMessage" in message &&
        String(message.errorMessage).includes("cyber_policy") &&
        !String(message.errorMessage).startsWith(HOLD_PREFIX)
      );
    },
    sendMessage: (message, options) => {
      expect(message).toMatchObject({ customType: CYBER_POLICY_RETRY_ENTRY, display: false });
      calls.push(`${options?.origin ?? "inside"} ${options?.triggerTurn}`);
    },
    sameFamilyFallback: async () => {
      hooks.onFallback?.();
      return options.weaker;
    },
    stepDownTo: async (_ctx, model) => {
      calls.push(`step ${model.provider}/${model.id}`);
      hooks.onStep?.();
      return hooks.stepAnswer ?? true;
    },
    wait: async (ms, signal) => {
      waits.push(ms);
      hooks.onWait?.();
      return signal?.aborted !== true;
    },
    timeout: (ms) => {
      const controller = new AbortController();
      budgets.push({ ms, controller });
      return controller.signal;
    },
    registerBeforeCompact: (handler) => void beforeCompact.push(handler),
    log: { debug: () => undefined, warn: (message) => void warnings.push(message) },
  });
  const signal = new AbortController().signal;
  return {
    ladder,
    ctx,
    calls,
    waits,
    warnings,
    hooks,
    budgets,
    beforeCompact,
    stop: (message: unknown, stopSignal: AbortSignal = signal) =>
      ladder.settle({ last_assistant_message: message, signal: stopSignal }, ctx),
    /** The first request of the continuation the host took for a rung: the host starts that turn
     * with its hidden continuation, the rung's text, as the newest input. */
    continues: (text: string = CYBER_POLICY_CONTINUE) =>
      ladder.request(
        [
          {
            role: "custom",
            customType: "session-stop-continuation",
            content: text,
            display: false,
          },
        ],
        ctx
      ),
    failCompaction: (error: Error) => failCompaction?.(error),
    finishCompaction: () => finishCompaction?.(),
  };
}

/** Lets the promise callbacks a settled compaction queued run. */
const settle = () => new Promise<void>((resolve) => setImmediate(resolve));

describe("the ladder's settings", () => {
  test("default to 15 s, then 25 s for each later rung, and the default message", () => {
    expect(cyberPolicyLadderSettings({}, { warn: () => undefined })).toEqual(SETTINGS);
  });

  test("are read from the worker's environment", () => {
    const warnings: string[] = [];
    expect(
      cyberPolicyLadderSettings(
        {
          LEGION_CYBER_POLICY_RETRY_WAIT_MS: "0",
          LEGION_CYBER_POLICY_MESSAGE_WAIT_MS: "100",
          LEGION_CYBER_POLICY_COMPACT_WAIT_MS: "200",
          LEGION_CYBER_POLICY_FALLBACK_WAIT_MS: "300",
          LEGION_CYBER_POLICY_RETRY_MESSAGE: "Describe it instead.",
        },
        { warn: (message) => void warnings.push(message) }
      )
    ).toEqual({
      waitsMs: { retry: 0, message: 100, compact: 200, "weaker-model": 300 },
      message: "Describe it instead.",
    });
    expect(warnings).toEqual([]);
  });

  test("cut a wait above the handler's room to the longest, and refuse what is no wait", () => {
    const warnings: string[] = [];
    const settings = cyberPolicyLadderSettings(
      {
        LEGION_CYBER_POLICY_RETRY_WAIT_MS: "60000",
        LEGION_CYBER_POLICY_MESSAGE_WAIT_MS: "soon",
        LEGION_CYBER_POLICY_RETRY_MESSAGE: "  ",
      },
      { warn: (message) => void warnings.push(message) }
    );
    expect(settings.waitsMs.retry).toBe(LONGEST_RUNG_WAIT_MS);
    expect(settings.waitsMs.message).toBe(25_000);
    expect(settings.message).toBe(DEFAULT_CYBER_POLICY_MESSAGE);
    expect(warnings).toEqual([
      "legion: LEGION_CYBER_POLICY_RETRY_WAIT_MS is above 25000, the longest wait Oh My Pi's 30 s bound on a session_stop handler leaves room for; using 25000",
      "legion: LEGION_CYBER_POLICY_MESSAGE_WAIT_MS is not an integer of 0 or more; using 25000",
      "legion: LEGION_CYBER_POLICY_RETRY_MESSAGE is empty; using the default message",
    ]);
  });
});

describe("one pass of the ladder", () => {
  test("climbs retry, message, compact and the weaker model, each after its wait, then settles", async () => {
    const pane = rig({ weaker: WEAKER });

    expect(await pane.stop(refused())).toEqual({
      continue: true,
      additionalContext: CYBER_POLICY_CONTINUE,
    });
    await pane.continues();
    expect(await pane.stop(refused())).toEqual({
      continue: true,
      additionalContext: DEFAULT_CYBER_POLICY_MESSAGE,
    });
    await pane.continues(DEFAULT_CYBER_POLICY_MESSAGE);
    expect(await pane.stop(refused())).toEqual({
      continue: true,
      additionalContext: CYBER_POLICY_CONTINUE,
    });
    // The compacted rung's request ends the hold and starts the compaction, from outside the
    // session.
    await pane.continues();
    pane.finishCompaction();
    expect(await pane.stop(refused())).toEqual({
      continue: true,
      additionalContext: CYBER_POLICY_CONTINUE,
    });
    await pane.continues();
    // The last rung refused too: the turn settles and the refusal goes to the daemon.
    expect(await pane.stop(refused())).toBeUndefined();

    expect(pane.waits).toEqual([15_000, 25_000, 25_000, 25_000]);
    expect(pane.calls).toEqual([
      "outside false",
      "outside false",
      "outside false",
      "compact outside soft",
      "step openai/gpt-5.4-mini",
      "outside false",
    ]);
  });

  test("a refusal with a trailing tool call ends the pass without climbing", async () => {
    const pane = rig({ weaker: WEAKER, compact: "absent" });
    const plain = refused();

    // Only the weaker-model rung is left. The host cannot continue a trailing-tool-call stop.
    await pane.stop(plain);
    await pane.stop(plain);
    pane.waits.length = 0;
    pane.calls.length = 0;

    const result = await pane.stop({ ...plain, content: [{ type: "toolCall" }] });
    expect({ result, waits: pane.waits, calls: pane.calls }).toEqual({
      result: undefined,
      waits: [],
      calls: [],
    });

    // A refusal with no tool call can start a fresh pass at the first rung.
    expect(await pane.stop(plain)).toEqual({
      continue: true,
      additionalContext: CYBER_POLICY_CONTINUE,
    });
    await pane.continues();
    expect(pane.waits).toEqual([15_000]);
    expect(pane.calls).toEqual(["outside false"]);
  });

  test.each([
    { willContinue: undefined, notTaken: true, nextContext: CYBER_POLICY_CONTINUE },
    { willContinue: true, notTaken: false, nextContext: DEFAULT_CYBER_POLICY_MESSAGE },
  ])("ends the pass only if the host takes no rung ($willContinue)", async (row) => {
    const pane = rig();
    const reply = refused();
    expect(await pane.stop(reply)).toEqual({
      continue: true,
      additionalContext: CYBER_POLICY_CONTINUE,
    });

    const end =
      row.willContinue === undefined
        ? { messages: [reply] }
        : { messages: [reply], willContinue: row.willContinue };
    const notTaken = pane.ladder.runEnded(end);

    expect({
      notTaken,
      next: await pane.stop(refused()),
    }).toEqual({
      notTaken: row.notTaken ? reply : undefined,
      next: { continue: true, additionalContext: row.nextContext },
    });
    if (row.notTaken) expect(notTaken).toBe(reply);
  });

  // On a route that refuses a continuation the host runs the handler and then takes no rung. The
  // hold must stay on: no request of that rung comes, and a later run on the same route would
  // otherwise send its request to OpenAI.
  test("a rung the host does not take ends no hold", async () => {
    const pane = rig();
    const reply = refused();
    expect(await pane.stop(reply)).toMatchObject({ continue: true });
    expect(pane.ladder.runEnded({ messages: [reply] })).toBe(reply);
    await pane.continues();
    expect(pane.calls).toEqual([]);
  });

  test("a republished taken rung settles the refusal without ending the hold", async () => {
    const advanced = rig();
    const reply = refused();
    const messages = [reply];
    await advanced.stop(reply);
    expect(advanced.ladder.runEnded({ messages, willContinue: true })).toBeUndefined();
    expect(
      advanced.ladder.runEnded({ messages: [...messages, { role: "custom" }] })
    ).toBeUndefined();
    expect(advanced.ladder.runEnded({ messages })).toBeUndefined();

    const pane = rig();
    expect(await pane.stop(reply)).toEqual({
      continue: true,
      additionalContext: CYBER_POLICY_CONTINUE,
    });
    expect(pane.ladder.runEnded({ messages, willContinue: true })).toBeUndefined();
    const dropped = pane.ladder.runEnded({ messages: [...messages] });
    await pane.continues();
    expect(pane.calls).toEqual([]);
    expect(await pane.stop(refused())).toEqual({
      continue: true,
      additionalContext: CYBER_POLICY_CONTINUE,
    });
    expect(dropped).toBe(reply);
  });

  test("only the request of the rung's continuation ends the hold and starts the compaction", async () => {
    const pane = rig();
    const user = { role: "user", content: [{ type: "text", text: "Do the task." }] };
    const continuation = {
      role: "custom",
      customType: "session-stop-continuation",
      content: CYBER_POLICY_CONTINUE,
    };
    await pane.stop(refused());
    await pane.continues();
    await pane.stop(refused());
    await pane.continues(DEFAULT_CYBER_POLICY_MESSAGE);
    await pane.stop(refused());
    expect(pane.calls).toEqual(["outside false", "outside false"]);
    // A request with no continuation, one whose continuation an assistant reply already answered,
    // and one that carries another rung's text are not the compacted rung's request.
    await pane.ladder.request([user], pane.ctx);
    await pane.ladder.request([continuation, { role: "assistant", stopReason: "stop" }], pane.ctx);
    await pane.continues(DEFAULT_CYBER_POLICY_MESSAGE);
    expect(pane.calls).toEqual(["outside false", "outside false"]);
    await pane.continues();
    expect(pane.calls).toEqual([
      "outside false",
      "outside false",
      "outside false",
      "compact outside soft",
    ]);
    // The hold is ended once for the rung.
    await pane.continues();
    expect(pane.calls).toHaveLength(4);
  });

  // The pinned host publishes an end that waits on a background job as yielded, its refusal in the
  // prompt's result, and runs the turn's `session_stop` pass only once the wait ends with no wake.
  test("a deferred stop after a yielded run ends the pass without climbing", async () => {
    const pane = rig({ weaker: WEAKER, compact: "absent" });
    const plain = refused();

    // Only the weaker-model rung is left when the host publishes the yielded end.
    await pane.stop(plain);
    await pane.stop(plain);
    pane.waits.length = 0;
    pane.calls.length = 0;
    const yielded = refused();
    pane.ladder.runEnded({ willContinue: true, awaitingAsyncWork: true, messages: [yielded] });

    const result = await pane.stop(yielded);
    expect({ result, waits: pane.waits, calls: pane.calls }).toEqual({
      result: undefined,
      waits: [],
      calls: [],
    });

    expect(await pane.stop(plain)).toEqual({
      continue: true,
      additionalContext: CYBER_POLICY_CONTINUE,
    });
    await pane.continues();
    expect(pane.waits).toEqual([15_000]);
    expect(pane.calls).toEqual(["outside false"]);
  });

  // A job's result starts a run with a new reply. Identical refusal text does not make its
  // stop pass the deferred pass of the yielded run.
  test("a new reply after a yielded refusal can climb even with identical text", async () => {
    const pane = rig();
    const yielded = refused();
    pane.ladder.runEnded({ willContinue: true, awaitingAsyncWork: true, messages: [yielded] });

    expect(await pane.stop({ ...yielded })).toEqual({
      continue: true,
      additionalContext: CYBER_POLICY_CONTINUE,
    });
    expect(pane.waits).toEqual([15_000]);
  });

  test("a call the hold held keeps the pass climbing, but never starts one", async () => {
    const pane = rig();
    expect(await pane.stop(held())).toBeUndefined();
    expect(pane.calls).toEqual([]);

    expect(await pane.stop(refused())).toMatchObject({ continue: true });
    // The retry's own send was held: the pass goes on to its next rung.
    expect(await pane.stop(held())).toMatchObject({
      additionalContext: DEFAULT_CYBER_POLICY_MESSAGE,
    });
  });

  test("a spent pass leaves every later refusal to settle until the provider answers", async () => {
    const pane = rig();
    for (let rung = 0; rung < 3; rung += 1) await pane.stop(refused());
    await pane.continues();
    pane.finishCompaction();
    // No weaker model of the family: the pass is spent at its last rung.
    expect(await pane.stop(refused())).toBeUndefined();
    expect(await pane.stop(refused())).toBeUndefined();
    expect(await pane.stop(held())).toBeUndefined();

    pane.ladder.turnEnded({ role: "assistant", stopReason: "stop" });
    expect(await pane.stop(refused())).toMatchObject({ additionalContext: CYBER_POLICY_CONTINUE });
  });

  test("a reply the provider gave ends the pass, so the next refusal starts again at the retry", async () => {
    const pane = rig();
    await pane.stop(refused());
    await pane.stop(refused());
    pane.ladder.turnEnded({ role: "assistant", stopReason: "toolUse" });
    expect(await pane.stop(refused())).toMatchObject({ additionalContext: CYBER_POLICY_CONTINUE });
    expect(pane.waits).toEqual([15_000, 25_000, 15_000]);
  });

  test("the compaction aborts its turn with no turn_end, so the resumed turn's refusal climbs on", async () => {
    const pane = rig();
    for (let rung = 0; rung < 3; rung += 1) await pane.stop(refused());
    // Oh My Pi disconnects before its compaction aborts the turn: no `turn_end` reaches the plugin.
    await pane.continues();
    pane.finishCompaction();
    await settle();
    // The resumed turn's refusal climbs the next rung, and with none left the pass is spent.
    expect(await pane.stop(refused())).toBeUndefined();
    expect(pane.waits).toEqual([15_000, 25_000, 25_000]);
  });

  test("an abort ends the pass, so the next refusal starts again at the retry", async () => {
    const pane = rig();
    await pane.stop(refused());
    pane.ladder.turnEnded({ role: "assistant", stopReason: "aborted" });
    expect(await pane.stop(refused())).toMatchObject({ additionalContext: CYBER_POLICY_CONTINUE });
    expect(pane.waits).toEqual([15_000, 15_000]);
  });

  test("an abort after the compacted rung's compaction ends the pass too", async () => {
    const pane = rig({ weaker: WEAKER });
    for (let rung = 0; rung < 3; rung += 1) await pane.stop(refused());
    await pane.continues();
    pane.finishCompaction();
    await settle();
    // A person or the daemon interrupts the resumed turn.
    pane.ladder.turnEnded({ role: "assistant", stopReason: "aborted" });
    expect(await pane.stop(refused())).toMatchObject({ additionalContext: CYBER_POLICY_CONTINUE });
    expect(pane.waits.at(-1)).toBe(15_000);
    expect(pane.calls).not.toContain("step openai/gpt-5.4-mini");
  });

  test("another provider error and a clean end are no refusal and climb nothing", async () => {
    const pane = rig();
    expect(await pane.stop(otherError())).toBeUndefined();
    expect(await pane.stop({ role: "assistant", stopReason: "stop" })).toBeUndefined();
    expect(pane.calls).toEqual([]);
  });

  test("a settle pass aborted while it waits climbs nothing", async () => {
    const pane = rig();
    const aborted = new AbortController();
    aborted.abort();
    expect(
      await pane.ladder.settle(
        { last_assistant_message: refused(), signal: aborted.signal },
        pane.ctx
      )
    ).toBeUndefined();
    expect(pane.calls).toEqual([]);
  });

  test("a settle pass aborted while its model switch runs lets the switch complete and ends no hold", async () => {
    const interrupt = new AbortController();
    const pane = rig({ weaker: WEAKER, compact: "absent" });
    pane.hooks.onStep = () => interrupt.abort();
    await pane.stop(refused(), interrupt.signal);
    await pane.continues();
    await pane.stop(refused(), interrupt.signal);
    await pane.continues(DEFAULT_CYBER_POLICY_MESSAGE);
    // The weaker model's rung: the switch had begun when the pass was aborted, and nothing is sent.
    expect(await pane.stop(refused(), interrupt.signal)).toBeUndefined();
    expect(pane.calls).toEqual(["outside false", "outside false", "step openai/gpt-5.4-mini"]);
  });

  test("a rung whose 28 s budget, counted from the handler's start, runs out moves no model and ends no hold", async () => {
    const pane = rig({ weaker: WEAKER, compact: "absent" });
    await pane.stop(refused());
    await pane.continues();
    await pane.stop(refused());
    await pane.continues(DEFAULT_CYBER_POLICY_MESSAGE);
    // The weaker model's rung: its budget runs out while the refusal is classed, before the wait.
    pane.hooks.onRefusalCheck = () => pane.budgets.at(-1)?.controller.abort();
    expect(await pane.stop(refused())).toBeUndefined();
    expect(pane.budgets.map((budget) => budget.ms)).toEqual([28_000, 28_000, 28_000]);
    expect(pane.calls).toEqual(["outside false", "outside false"]);
  });

  test("a session change during the model switch leaves the new session's ladder whole", async () => {
    const pane = rig({ weaker: WEAKER, compact: "absent" });
    await pane.stop(refused());
    await pane.stop(refused());
    // The switch fails, and the pane moved to another session meanwhile.
    pane.hooks.stepAnswer = false;
    pane.hooks.onStep = () => pane.ladder.reset();
    expect(await pane.stop(refused())).toBeUndefined();
    pane.hooks.onStep = undefined;
    // The new session's first refusal still gets a pass, from the retry.
    expect(await pane.stop(refused())).toMatchObject({ additionalContext: CYBER_POLICY_CONTINUE });
    expect(pane.waits.at(-1)).toBe(15_000);
  });

  test("an old session's turn classed across a session change ends nothing of the new session's pass", async () => {
    const pane = rig();
    // The old session's last turn ended in another provider error, and is still being classed.
    const gate = Promise.withResolvers<void>();
    pane.hooks.onRefusalCheck = () => gate.promise;
    const oldTurn = pane.stop(otherError());
    pane.hooks.onRefusalCheck = undefined;
    pane.ladder.reset();
    // The new session climbs to its compacted rung.
    for (let rung = 0; rung < 3; rung += 1) await pane.stop(refused());
    await pane.continues();
    gate.resolve();
    expect(await oldTurn).toBeUndefined();
    // The new session's compaction is still its pass's: its failure starts the ladder's turn.
    pane.failCompaction(new Error("cyber_policy: the summary was refused"));
    await settle();
    expect(pane.calls.at(-1)).toBe("inside true");
  });

  test("a session change while OpenAI's own refusal is classed starts the new session at the retry", async () => {
    const pane = rig();
    pane.hooks.onRecordableCheck = () => pane.ladder.reset();
    // That refusal was the old session's: it climbs nothing.
    expect(await pane.stop(refused())).toBeUndefined();
    pane.hooks.onRecordableCheck = undefined;
    expect(await pane.stop(refused())).toMatchObject({ additionalContext: CYBER_POLICY_CONTINUE });
    expect(pane.waits).toEqual([15_000]);
  });

  test("a session change while the weaker model is looked for leaves the new session's ladder whole", async () => {
    const pane = rig({ compact: "absent" });
    await pane.stop(refused());
    await pane.stop(refused());
    // No weaker model of the family, and the pane moved to another session meanwhile.
    pane.hooks.onFallback = () => pane.ladder.reset();
    expect(await pane.stop(refused())).toBeUndefined();
    pane.hooks.onFallback = undefined;
    expect(await pane.stop(refused())).toMatchObject({ additionalContext: CYBER_POLICY_CONTINUE });
  });

  test("a session change during a rung's wait ends no hold and climbs nothing", async () => {
    const pane = rig();
    pane.hooks.onWait = () => pane.ladder.reset();
    expect(await pane.stop(refused())).toBeUndefined();
    expect(pane.calls).toEqual([]);
    pane.hooks.onWait = undefined;
    expect(await pane.stop(refused())).toMatchObject({ additionalContext: CYBER_POLICY_CONTINUE });
  });

  test("a host with no compaction for extensions passes over the compacted rung", async () => {
    const pane = rig({ weaker: WEAKER, compact: "absent" });
    await pane.stop(refused());
    await pane.stop(refused());
    expect(await pane.stop(refused())).toMatchObject({ additionalContext: CYBER_POLICY_CONTINUE });
    expect(pane.calls).toContain("step openai/gpt-5.4-mini");
  });
});

describe("a compaction that fails", () => {
  test("counts as refused: a turn from inside the session is held, and its settle climbs the weaker model", async () => {
    const pane = rig({ weaker: WEAKER });
    for (let rung = 0; rung < 3; rung += 1) await pane.stop(refused());
    await pane.continues();
    pane.failCompaction(new Error("cyber_policy: the summary was refused"));
    await settle();

    expect(pane.calls.at(-1)).toBe("inside true");
    // The hold holds that turn's call, and its settle climbs the last rung from outside the session.
    expect(await pane.stop(held())).toEqual({
      continue: true,
      additionalContext: CYBER_POLICY_CONTINUE,
    });
    expect(pane.waits.at(-1)).toBe(25_000);
    await pane.continues();
    expect(pane.calls.slice(-2)).toEqual(["step openai/gpt-5.4-mini", "outside false"]);
    // That rung's own refusal spends the pass.
    expect(await pane.stop(refused())).toBeUndefined();
  });

  test("with no rung left starts a turn the hold refuses, so the refusal reaches the daemon", async () => {
    const pane = rig();
    for (let rung = 0; rung < 3; rung += 1) await pane.stop(refused());
    await pane.continues();
    pane.failCompaction(new Error("cyber_policy: the summary was refused"));
    await settle();

    expect(pane.calls.at(-1)).toBe("inside true");
    // The held call of that turn settles: the pass is spent.
    expect(await pane.stop(held())).toBeUndefined();
  });

  test("after the pane moved to another session answers nothing of the new one's", async () => {
    const pane = rig({ weaker: WEAKER });
    for (let rung = 0; rung < 3; rung += 1) await pane.stop(refused());
    await pane.continues();
    pane.ladder.reset();
    pane.failCompaction(new Error("cyber_policy: the summary was refused"));
    await settle();

    // No turn is started for the old session's pass, and the new session's first refusal starts
    // its own pass at the retry.
    expect(pane.calls.at(-1)).toBe("compact outside soft");
    expect(await pane.stop(refused())).toMatchObject({ additionalContext: CYBER_POLICY_CONTINUE });
    expect(pane.waits.at(-1)).toBe(15_000);
  });

  test("with nothing to compact starts no turn: the turn Oh My Pi resumes is the rung's request", async () => {
    const pane = rig({ weaker: WEAKER });
    for (let rung = 0; rung < 3; rung += 1) await pane.stop(refused());
    await pane.continues();
    pane.failCompaction(
      named("ManualCompactionNoOpError", "Nothing to compact (session too small)")
    );
    await settle();

    expect(pane.calls.at(-1)).toBe("compact outside soft");
    // The resumed turn is refused: the pass goes on to its last rung, and only once.
    expect(await pane.stop(refused())).toMatchObject({ additionalContext: CYBER_POLICY_CONTINUE });
    await pane.continues();
    expect(pane.calls.slice(-2)).toEqual(["step openai/gpt-5.4-mini", "outside false"]);
    expect(await pane.stop(refused())).toBeUndefined();
    expect(pane.calls.filter((call) => call.startsWith("inside"))).toEqual([]);
  });

  test("that someone stopped ends the pass and starts no turn", async () => {
    const pane = rig({ weaker: WEAKER });
    for (let rung = 0; rung < 3; rung += 1) await pane.stop(refused());
    await pane.continues();
    pane.failCompaction(named("CompactionCancelledError", "Compaction cancelled"));
    await settle();

    expect(pane.calls.at(-1)).toBe("compact outside soft");
    // The pass is over: the next refusal starts a new one at the retry.
    expect(await pane.stop(refused())).toMatchObject({ additionalContext: CYBER_POLICY_CONTINUE });
    expect(pane.waits.at(-1)).toBe(15_000);
  });
});

describe("every request", () => {
  const user = { role: "user", content: [{ type: "text", text: "Do the task." }] };
  const holdEnd = { role: "custom", customType: CYBER_POLICY_RETRY_ENTRY, content: "note" };
  const plain = {
    role: "custom",
    customType: "session-stop-continuation",
    content: CYBER_POLICY_CONTINUE,
  };
  const guidance = {
    role: "custom",
    customType: "session-stop-continuation",
    content: DEFAULT_CYBER_POLICY_MESSAGE,
  };

  test("leaves out the ladder's own messages and the refused replies", async () => {
    const pane = rig();
    expect(
      await pane.ladder.request(
        [user, refused(), holdEnd, plain, refused(), holdEnd, guidance],
        pane.ctx
      )
    ).toEqual([user, guidance]);
  });

  test("on a prefix-bound openai-responses session each request's messages begin with the messages the request before it kept", async () => {
    const pane = rig();
    const ctx = {
      ...pane.ctx,
      model: {
        id: "gpt-6.2",
        api: "openai-responses",
        reasoning: true,
        thinking: { prefixBinding: true },
        compat: { supportsDeveloperRole: true },
      },
    };
    const history: unknown[] = [user];
    let previous: readonly unknown[] = [];
    const request = async (expected: readonly unknown[]) => {
      const messages = [...history];
      const kept = (await pane.ladder.request(messages, ctx)) ?? messages;
      expect<readonly unknown[]>(kept.slice(0, previous.length)).toEqual(previous);
      expect(kept).toEqual(expected);
      previous = kept;
    };

    await request([user]);
    const firstRefusal = refused();
    expect(await pane.stop(firstRefusal)).toEqual({
      continue: true,
      additionalContext: plain.content,
    });
    history.push(firstRefusal, holdEnd, plain);
    await request([user]);

    const retryRefusal = refused();
    expect(await pane.stop(retryRefusal)).toEqual({
      continue: true,
      additionalContext: guidance.content,
    });
    history.push(retryRefusal, holdEnd, guidance);
    await request([user, guidance]);

    const reply = {
      role: "assistant",
      stopReason: "stop",
      content: [{ type: "text", text: "The task is done." }],
    };
    pane.ladder.turnEnded(reply);
    const nextTurn = { role: "user", content: [{ type: "text", text: "Review the result." }] };
    history.push(reply, nextTurn);
    await request([user, guidance, reply, nextTurn]);
  });

  test("keeps a refused reply that carries a tool call, and another provider's error", async () => {
    const pane = rig();
    const withCall = { ...refused(), content: [{ type: "toolCall", id: "call-1" }] };
    // Claude Code's name for the same block.
    const withToolUse = { ...refused(), content: [{ type: "tool_use", id: "call-2" }] };
    expect(
      await pane.ladder.request([user, withCall, withToolUse, otherError()], pane.ctx)
    ).toBeUndefined();
  });
});

describe("the ladder's compaction", () => {
  const preparation = (): CompactionPreparation => ({
    firstKeptEntryId: "e3",
    messagesToSummarize: ["m1"],
    turnPrefixMessages: ["m2"],
    recentMessages: ["m3", "m4", "refused"],
    recentEntryIds: ["e3", "e4", "leaf"],
    isSplitTurn: true,
  });

  test("summarizes the newest turn group and keeps only the leaf", () => {
    const prepared = preparation();
    summarizeThrough(prepared, "leaf");
    expect(prepared).toEqual({
      firstKeptEntryId: "leaf",
      messagesToSummarize: ["m1", "m2", "m3", "m4"],
      turnPrefixMessages: [],
      recentMessages: ["refused"],
      recentEntryIds: ["leaf"],
      isSplitTurn: false,
    });
  });

  test("registers its session_before_compact handler at its first compaction, and once", async () => {
    const pane = rig();
    // Until the ladder compacts, no handler is registered: Oh My Pi's background compaction runs.
    for (let rung = 0; rung < 3; rung += 1) await pane.stop(refused());
    expect(pane.beforeCompact).toHaveLength(0);
    await pane.continues();
    expect(pane.beforeCompact).toHaveLength(1);

    pane.failCompaction(named("CompactionCancelledError", "Compaction cancelled"));
    await settle();
    for (let rung = 0; rung < 3; rung += 1) await pane.stop(refused());
    await pane.continues();
    expect(pane.beforeCompact).toHaveLength(1);
  });

  test("widens only a compaction the ladder started", async () => {
    const pane = rig();
    for (let rung = 0; rung < 3; rung += 1) await pane.stop(refused());
    await pane.continues();
    const widen = (event: SessionBeforeCompactEvent) => {
      for (const handler of pane.beforeCompact) handler(event);
    };
    const widened = preparation();
    widen({ preparation: widened, branchEntries: [{ id: "leaf" }] });
    expect(widened.firstKeptEntryId).toBe("leaf");
    expect(widened.recentMessages).toEqual(["refused"]);

    // Once the ladder's compaction is over, the host's own compactions are left as prepared.
    pane.finishCompaction();
    await settle();
    const untouched = preparation();
    widen({ preparation: untouched, branchEntries: [{ id: "leaf" }] });
    expect(untouched).toEqual(preparation());
  });
});
