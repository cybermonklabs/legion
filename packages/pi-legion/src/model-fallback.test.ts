import { describe, expect, test } from "bun:test";
import type { AgentEndEvent, HostModel } from "@legion/pi-shared/pi-types";
import { createModelFallback, type ModelFallbackContext } from "./model-fallback";

const OPUS = "anthropic/claude-opus-5-5";
const SONNET = "anthropic/claude-sonnet-5";
const MINUTE = 60_000;
const HOUR = 60 * MINUTE;

function model(selector: string): HostModel {
  const [provider, id] = selector.split("/");
  return { provider: provider ?? "", id: id ?? "" };
}

const REFUSAL_TEXT = "Refusal (reasoning_extraction): no";
function routeOf(route: string): { readonly provider: string; readonly model: string } {
  const served = model(route);
  return { provider: served.provider, model: served.id };
}
const REFUSED = {
  messages: [
    { role: "assistant", ...routeOf(OPUS), stopReason: "error", errorMessage: REFUSAL_TEXT },
  ],
} as const;
function refusedAgain(route = OPUS): AgentEndEvent {
  return { messages: REFUSED.messages.map((message) => ({ ...message, ...routeOf(route) })) };
}
const CLEAN = { messages: [{ role: "assistant", stopReason: "stop" }] } as const;
const OVERLOADED = {
  messages: [{ role: "assistant", stopReason: "error", errorMessage: "529 Overloaded" }],
} as const;

interface Recorded {
  readonly model: string;
  readonly failure: unknown;
}

const ROUTER_COOLDOWN_MS = 5 * MINUTE;

function fixture(
  startOn = OPUS,
  { router = true, throws = false }: { readonly router?: boolean; readonly throws?: boolean } = {}
) {
  const warnings: string[] = [];
  const recorded: Recorded[] = [];
  const calls: string[] = [];
  const live: { now: number; serving: string | undefined; route?: HostModel } = {
    now: 1_000_000_000,
    serving: startOn,
  };
  const failed: HostModel[] = [];

  const ctx: ModelFallbackContext = {
    models: {
      list: () => {
        calls.push("list");
        return [];
      },
      current: () => {
        calls.push("current");
        if (live.route !== undefined) return live.route;
        return live.serving === undefined ? undefined : model(live.serving);
      },
      resolve: (spec) => {
        calls.push("resolve");
        return model(spec);
      },
      ...(router
        ? {
            recordFailure: (route: HostModel, failure: unknown) => {
              calls.push("recordFailure");
              if (throws) throw new Error("the router's registry is gone");
              failed.push(route);
              recorded.push({ model: `${route.provider}/${route.id}`, failure });
              return live.now + ROUTER_COOLDOWN_MS;
            },
          }
        : {}),
    },
  };

  const runner = createModelFallback({
    log: { warn: (message) => void warnings.push(message) },
  });

  const finalized = <Event extends AgentEndEvent>(event: Event): Event => {
    const reply = event.messages?.findLast((message) => message.role === "assistant");
    if (reply !== undefined) runner.replyFinalized(reply, ctx);
    return event;
  };

  return { warnings, recorded, failed, calls, live, ctx, runner, finalized };
}

describe("a content filter Oh My Pi left where it is", () => {
  test("a refusal that ends a settled turn is recorded with Oh My Pi as one failure of the route that served it, with no deadline, and nothing else is called", () => {
    const pane = fixture();

    pane.runner.turnSettled(pane.finalized(REFUSED), pane.ctx);

    expect(pane.recorded).toEqual([{ model: OPUS, failure: { reason: REFUSAL_TEXT } }]);
    expect(pane.calls).toEqual(["current", "recordFailure"]);
    expect(pane.warnings).toEqual([]);
  });

  test("a refusal of the route the router moved the session to is recorded as that route's failure", () => {
    const pane = fixture(OPUS);
    pane.runner.turnSettled(pane.finalized(REFUSED), pane.ctx);

    pane.live.serving = SONNET;
    pane.runner.runStarted();
    pane.runner.turnSettled(pane.finalized(refusedAgain(SONNET)), pane.ctx);

    expect(pane.recorded.map((each) => each.model)).toEqual([OPUS, SONNET]);
  });

  test("a refusal whose end is handled after the next run installed STRONG is MIDDLE's failure, and STRONG's none", async () => {
    const STRONG = OPUS;
    const MIDDLE = SONNET;
    const pane = fixture(MIDDLE);
    pane.live.now += 10 * MINUTE;
    const earlierHandler = Promise.withResolvers<void>();
    const end = pane.finalized(refusedAgain(MIDDLE));
    const handled = earlierHandler.promise.then(() => pane.runner.turnSettled(end, pane.ctx));
    pane.live.serving = STRONG;
    earlierHandler.resolve();
    await handled;

    expect(pane.recorded).toEqual([{ model: MIDDLE, failure: { reason: REFUSAL_TEXT } }]);
    expect(pane.recorded.filter((each) => each.model === STRONG)).toEqual([]);
    expect(pane.calls).toEqual(["current", "recordFailure"]);
  });

  test("a refusal of an @upstream route is recorded against that route, the host's model the reply's run served on", () => {
    const ROUTED = {
      provider: "openrouter",
      id: "z-ai/glm-4.7",
      compat: { openRouterRouting: { only: ["cerebras"] } },
    };
    const pane = fixture("openrouter/z-ai");
    pane.live.route = ROUTED;

    const reply = {
      role: "assistant",
      provider: ROUTED.provider,
      model: ROUTED.id,
      stopReason: "error",
      errorMessage: REFUSAL_TEXT,
      timestamp: pane.live.now,
    };
    pane.runner.turnSettled(pane.finalized({ messages: [reply] }), pane.ctx);

    expect(pane.failed).toHaveLength(1);
    expect(pane.failed[0]).toBe(ROUTED);
    expect(pane.calls).toEqual(["current", "recordFailure"]);
  });

  test("each refused reply keeps its own run's route, by its provider, model and time", () => {
    const pane = fixture(OPUS);
    const reply = (route: string, timestamp: number) => ({
      messages: [{ ...REFUSED.messages[0], ...routeOf(route), timestamp }],
    });
    const first = pane.finalized(reply(OPUS, 1));
    const second = pane.finalized(reply(OPUS, 2));
    pane.live.serving = SONNET;
    const third = pane.finalized(reply(SONNET, 3));
    pane.live.serving = OPUS;

    pane.runner.turnSettled(third, pane.ctx);
    pane.runner.runStarted();
    pane.runner.turnSettled(first, pane.ctx);
    pane.runner.runStarted();
    pane.runner.turnSettled(second, pane.ctx);

    expect(pane.recorded.map((each) => each.model)).toEqual([SONNET, OPUS, OPUS]);
    expect(pane.warnings).toEqual([]);
  });

  test("a refusal whose reply names no error text is recorded with the filter's category", () => {
    const pane = fixture();

    pane.runner.turnSettled(
      pane.finalized({
        messages: [
          {
            role: "assistant",
            ...routeOf(OPUS),
            stopReason: "error",
            stopDetails: { type: "refusal", category: "cyber" },
          },
        ],
      }),
      pane.ctx
    );
    pane.runner.runStarted();
    pane.runner.turnSettled(
      pane.finalized({
        messages: [
          {
            role: "assistant",
            ...routeOf(OPUS),
            stopReason: "error",
            stopDetails: { type: "refusal" },
          },
        ],
      }),
      pane.ctx
    );

    expect(pane.recorded).toEqual([
      { model: OPUS, failure: { reason: "content filter (cyber)" } },
      { model: OPUS, failure: { reason: "content filter" } },
    ]);
  });

  test("a clean end and a provider error are not recorded; a refusal after them is", () => {
    const pane = fixture();

    pane.runner.turnSettled(pane.finalized(CLEAN), pane.ctx);
    pane.runner.runStarted();
    pane.runner.turnSettled(pane.finalized(OVERLOADED), pane.ctx);
    expect(pane.calls).toEqual([]);

    pane.runner.runStarted();
    pane.runner.turnSettled(pane.finalized(refusedAgain()), pane.ctx);
    expect(pane.recorded).toEqual([{ model: OPUS, failure: { reason: REFUSAL_TEXT } }]);
  });

  test("a refusal Oh My Pi goes on from itself is its own and is not recorded; the end its retry settles on is", () => {
    const pane = fixture();
    pane.runner.runStarted();

    pane.runner.turnSettled({ ...REFUSED, willContinue: true }, pane.ctx);
    expect(pane.calls).toEqual([]);

    pane.live.serving = SONNET;
    pane.runner.runStarted();
    pane.runner.turnSettled(pane.finalized(refusedAgain(SONNET)), pane.ctx);
    expect(pane.recorded).toEqual([{ model: SONNET, failure: { reason: REFUSAL_TEXT } }]);
  });

  test("a refusal that ends a turn waiting on a background job's result has settled and is recorded", () => {
    const pane = fixture();

    pane.runner.turnSettled(
      pane.finalized({ ...REFUSED, willContinue: true, awaitingAsyncWork: true }),
      pane.ctx
    );

    expect(pane.recorded).toEqual([{ model: OPUS, failure: { reason: REFUSAL_TEXT } }]);
  });

  test("a republished async-wait refusal is recorded once", () => {
    const pane = fixture();
    pane.runner.runStarted();

    pane.runner.turnSettled(
      pane.finalized({ ...REFUSED, willContinue: true, awaitingAsyncWork: true }),
      pane.ctx
    );
    pane.runner.stopPassed(REFUSED.messages[0]);
    pane.runner.turnSettled(REFUSED, pane.ctx);

    expect(pane.recorded).toHaveLength(1);
  });

  test("a republished async-wait refusal is recorded once after a run with no end", () => {
    const pane = fixture();
    pane.runner.runStarted();
    pane.runner.runStarted();

    pane.runner.turnSettled(
      pane.finalized({ ...REFUSED, willContinue: true, awaitingAsyncWork: true }),
      pane.ctx
    );
    pane.runner.stopPassed(REFUSED.messages[0]);
    pane.runner.turnSettled({ messages: [...REFUSED.messages] }, pane.ctx);

    expect(pane.recorded).toHaveLength(1);
  });

  test("a refusal whose scheduled retry drops is recorded only at the terminal end", () => {
    const pane = fixture();
    pane.runner.runStarted();

    pane.runner.turnSettled(pane.finalized({ ...REFUSED, willContinue: true }), pane.ctx);
    expect(pane.recorded).toEqual([]);

    pane.runner.stopPassed(REFUSED.messages[0]);
    pane.runner.turnSettled({ messages: [...REFUSED.messages] }, pane.ctx);
    expect(pane.recorded).toEqual([{ model: OPUS, failure: { reason: REFUSAL_TEXT } }]);
  });

  test("a refusal in a new run after an async wait is recorded again", () => {
    const pane = fixture();
    pane.runner.runStarted();

    pane.runner.turnSettled(
      pane.finalized({ ...REFUSED, willContinue: true, awaitingAsyncWork: true }),
      pane.ctx
    );
    pane.live.serving = SONNET;
    pane.runner.runStarted();
    const reply = { ...REFUSED.messages[0], ...routeOf(SONNET) };
    pane.runner.replyFinalized(reply, pane.ctx);
    pane.runner.stopPassed(reply);
    pane.runner.turnSettled({ messages: [...REFUSED.messages, reply] }, pane.ctx);

    expect(pane.recorded.map((each) => each.model)).toEqual([OPUS, SONNET]);
  });

  test("a refusal of a run whose start reached the plugin before the end it continues is recorded", () => {
    const pane = fixture();

    pane.runner.runStarted();
    pane.runner.runStarted();
    pane.runner.turnSettled({ ...CLEAN, willContinue: true }, pane.ctx);
    pane.runner.turnSettled(pane.finalized(REFUSED), pane.ctx);

    expect(pane.recorded).toEqual([{ model: OPUS, failure: { reason: REFUSAL_TEXT } }]);
  });

  test("a run stopped before replying records nothing for the refusal before it", () => {
    const pane = fixture();
    pane.runner.runStarted();
    pane.runner.stopPassed(REFUSED.messages[0]);
    pane.runner.turnSettled(pane.finalized(REFUSED), pane.ctx);

    pane.runner.runStarted();
    pane.runner.stopPassed(undefined);
    pane.runner.turnSettled({ messages: [...REFUSED.messages] }, pane.ctx);

    expect(pane.recorded).toHaveLength(1);
  });

  test("a deferred retry with no reply does not record the refusal before the reply the host removed", () => {
    const pane = fixture();
    const retryable = { role: "assistant", stopReason: "error", errorMessage: "529 Overloaded" };
    pane.runner.runStarted();
    pane.runner.stopPassed(REFUSED.messages[0]);
    pane.runner.turnSettled(pane.finalized(REFUSED), pane.ctx);

    pane.runner.runStarted();
    pane.runner.turnSettled(
      { messages: [...REFUSED.messages, retryable], willContinue: true },
      pane.ctx
    );
    pane.runner.runStarted();
    pane.runner.turnSettled(
      { messages: [...REFUSED.messages], willContinue: true, awaitingAsyncWork: true },
      pane.ctx
    );

    expect(pane.recorded).toHaveLength(1);
  });

  test("a stop pass with no reply prevents a record of a restored refusal", () => {
    const pane = fixture();
    pane.runner.runStarted();
    pane.runner.stopPassed(undefined);
    pane.runner.turnSettled(REFUSED, pane.ctx);
    expect(pane.recorded).toEqual([]);

    pane.runner.runStarted();
    pane.runner.turnSettled(pane.finalized(refusedAgain()), pane.ctx);
    expect(pane.recorded).toEqual([{ model: OPUS, failure: { reason: REFUSAL_TEXT } }]);
  });

  test("a refused reply whose route the host never showed records nothing, with one warning, and reads no live route", () => {
    const pane = fixture(OPUS);

    pane.runner.turnSettled(REFUSED, pane.ctx);

    expect(pane.recorded).toEqual([]);
    expect(pane.calls).toEqual([]);
    expect(pane.warnings).toEqual([
      "legion: a content filter refused this turn and the host showed no route",
    ]);
  });

  test("a host without the router records nothing, with one warning, and nothing else is called", () => {
    const pane = fixture(OPUS, { router: false });

    pane.runner.turnSettled(pane.finalized(REFUSED), pane.ctx);

    expect(pane.calls).toEqual([]);
    expect(pane.warnings).toEqual([
      "legion: a content filter refused this turn and this host records no failure",
    ]);
  });

  test("a record that throws is one warning, out of the host's event", () => {
    const pane = fixture(OPUS, { throws: true });

    expect(() => pane.runner.turnSettled(pane.finalized(REFUSED), pane.ctx)).not.toThrow();

    expect(pane.warnings).toEqual(["legion: the model fallback runner failed to record a refusal"]);
  });
});

const SOL = "openai/gpt-6.2-sol";
const CYBER_POLICY_REFUSAL =
  "cyber_policy: This content was flagged for possible cybersecurity risk. If this seems wrong, try rephrasing your request. Otherwise, confirm that the access_programs.cyber parameter is set to the appropriate tier, and note that some cybersecurity requests are still limited, even when Daybreak is on.";
const solRefusal = () => ({
  role: "assistant",
  ...routeOf(SOL),
  stopReason: "error",
  errorMessage: CYBER_POLICY_REFUSAL,
});
const SOL_FILTER_TEXT = "Provider finish_reason: content_filter";
const solFilter = () => ({ ...solRefusal(), errorMessage: SOL_FILTER_TEXT });

describe("OpenAI's cyber_policy refusal", () => {
  test("a settled cyber_policy refusal records nothing and reads no route", () => {
    const pane = fixture(SOL);

    pane.runner.turnSettled(pane.finalized({ messages: [solRefusal()] }), pane.ctx);
    pane.runner.runStarted();
    const coded = { ...solRefusal(), errorMessage: `${CYBER_POLICY_REFUSAL} (code=cyber_policy)` };
    pane.runner.turnSettled(pane.finalized({ messages: [coded] }), pane.ctx);

    expect(pane.recorded).toEqual([]);
    expect(pane.calls).toEqual([]);
    expect(pane.warnings).toEqual([]);
  });

  test("OpenAI's other content filter on the same route is still recorded", () => {
    const pane = fixture(SOL);

    pane.runner.turnSettled(pane.finalized({ messages: [solFilter()] }), pane.ctx);

    expect(pane.recorded).toEqual([{ model: SOL, failure: { reason: SOL_FILTER_TEXT } }]);
  });

  test("another provider's filter whose text names cyber_policy is still recorded", () => {
    const NEON = "google/gemini-4-neon";
    const text = "Request blocked by Google (SAFETY): flagged for possible cybersecurity risk";
    const pane = fixture(NEON);

    pane.runner.turnSettled(
      pane.finalized({
        messages: [
          { role: "assistant", ...routeOf(NEON), stopReason: "error", errorMessage: text },
        ],
      }),
      pane.ctx
    );

    expect(pane.recorded).toEqual([{ model: NEON, failure: { reason: text } }]);
  });

  test("a cyber_policy refusal Oh My Pi goes on from is its own; the turn its next route answers records nothing", () => {
    const pane = fixture(SOL);
    pane.runner.runStarted();

    pane.runner.turnSettled(
      {
        messages: [solRefusal()],
        willContinue: true,
      },
      pane.ctx
    );
    pane.live.serving = OPUS;
    pane.runner.runStarted();
    pane.runner.turnSettled(CLEAN, pane.ctx);
    expect(pane.calls).toEqual([]);

    pane.runner.runStarted();
    pane.runner.turnSettled(pane.finalized(refusedAgain()), pane.ctx);
    expect(pane.recorded).toEqual([{ model: OPUS, failure: { reason: REFUSAL_TEXT } }]);
  });
});

const heldReply = (route: string, cause: string) => ({
  role: "assistant",
  ...routeOf(route),
  stopReason: "error",
  errorMessage: `The route is cooling; no request goes to ${route} until 2026-12-19T17:00:00.000Z (${cause}).`,
  heldByModelCallGuard: true as const,
});

describe("a reply a model-call guard of the host held", () => {
  test("records nothing, whatever refusal its reason names; a refusal after it is recorded", () => {
    const pane = fixture(SOL);

    for (const cause of [CYBER_POLICY_REFUSAL, "Provider finish_reason: content_filter"]) {
      pane.runner.runStarted();
      pane.runner.turnSettled(pane.finalized({ messages: [heldReply(SOL, cause)] }), pane.ctx);
    }
    expect(pane.recorded).toEqual([]);
    expect(pane.calls).toEqual([]);

    pane.runner.runStarted();
    pane.runner.turnSettled(pane.finalized({ messages: [solFilter()] }), pane.ctx);
    expect(pane.recorded).toEqual([{ model: SOL, failure: { reason: SOL_FILTER_TEXT } }]);
  });
});

describe("the runner makes no switch and keeps no cooldown", () => {
  test("Sol to Opus 5.5 and Opus 5.5 to Sol: each refusal is one record of the route that served it, and the router's choice is the only move", () => {
    const pane = fixture(SOL);

    pane.runner.turnSettled(pane.finalized({ messages: [solFilter()] }), pane.ctx);
    pane.live.now += 30 * MINUTE;
    pane.live.serving = OPUS;
    pane.runner.runStarted();
    pane.runner.turnSettled(pane.finalized(refusedAgain()), pane.ctx);
    pane.live.now += HOUR;
    pane.live.serving = SOL;
    pane.runner.runStarted();
    pane.runner.turnSettled(pane.finalized(CLEAN), pane.ctx);

    expect(pane.recorded).toEqual([
      { model: SOL, failure: { reason: SOL_FILTER_TEXT } },
      { model: OPUS, failure: { reason: REFUSAL_TEXT } },
    ]);
    expect(pane.calls).toEqual(["current", "recordFailure", "current", "recordFailure"]);
  });

  test("it answers only a run's start, a finalized reply, a stop pass and a settled turn: no timer, no return, no deadline", () => {
    const pane = fixture();
    pane.runner.turnSettled(pane.finalized(REFUSED), pane.ctx);

    expect(Object.keys(pane.runner).sort()).toEqual([
      "replyFinalized",
      "runStarted",
      "stopPassed",
      "turnSettled",
    ]);
    for (const hours of [1, 8, 24]) {
      pane.live.now += hours * HOUR;
      pane.runner.runStarted();
      pane.runner.turnSettled(pane.finalized(CLEAN), pane.ctx);
      pane.runner.runStarted();
      pane.runner.turnSettled(pane.finalized(OVERLOADED), pane.ctx);
    }

    expect(pane.recorded).toEqual([{ model: OPUS, failure: { reason: REFUSAL_TEXT } }]);
    expect(pane.calls).toEqual(["current", "recordFailure"]);
  });
});
