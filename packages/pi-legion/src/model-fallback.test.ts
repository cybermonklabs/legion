import { describe, expect, test } from "bun:test";
import type { AgentEndEvent, HostModel } from "@legion/pi-shared/pi-types";
import { createModelFallback, type ModelFallbackContext } from "./model-fallback";

/**
 * The model fallback runner against a fake session context: no Oh My Pi, no pane. The host is Oh
 * My Pi's router (LINUX-2309's member): each refused reply names the provider and model of the
 * route that produced it, as Oh My Pi's `AssistantMessage` does, and `ctx.models.recordFailure`
 * records a failure the plugin classified, which the router cools and chooses the next run's route
 * around. The host finalizes each reply in an `assistant_message` the agent loop awaits while the
 * reply's run still runs on its route, so `ctx.models.current()` there is that route
 * (`replyFinalized`); at the run's `agent_end` it names the route serving the session when the
 * runner reads it, which can be the next run's already. The fixture logs every call the runner
 * makes on `ctx.models`, so a row reads both what the runner recorded and that it did nothing
 * else: it reads no cooldown, sets no model and names no deadline (R4 of
 * dispatch://LINUX-2309/spec). A route the router moves the session to is written into the fixture
 * by the row, as the router's own choice, never by the runner.
 */

const OPUS = "anthropic/claude-opus-5-5";
const SONNET = "anthropic/claude-sonnet-5";
const MINUTE = 60_000;
const HOUR = 60 * MINUTE;

function model(selector: string): HostModel {
  const [provider, id] = selector.split("/");
  return { provider: provider ?? "", id: id ?? "" };
}

/** Anthropic's own refusal text, as the provider ends a turn with it. */
const REFUSAL_TEXT = "Refusal (reasoning_extraction): no";
/** The provider and model fields of a reply that `route` produced. */
function routeOf(route: string): { readonly provider: string; readonly model: string } {
  const served = model(route);
  return { provider: served.provider, model: served.id };
}
/** A turn the provider ended with that refusal, on Opus 5.5. */
const REFUSED = {
  messages: [
    { role: "assistant", ...routeOf(OPUS), stopReason: "error", errorMessage: REFUSAL_TEXT },
  ],
} as const;
/** The same refusal ending another run, by `route`: a new message object, as each run's own reply
 * is. A run whose end carries the run before's reply object appended none (`createRunEnds`). */
function refusedAgain(route = OPUS): AgentEndEvent {
  return { messages: REFUSED.messages.map((message) => ({ ...message, ...routeOf(route) })) };
}
/** A clean end. */
const CLEAN = { messages: [{ role: "assistant", stopReason: "stop" }] } as const;
/** An overloaded provider: an error, and no content filter. */
const OVERLOADED = {
  messages: [{ role: "assistant", stopReason: "error", errorMessage: "529 Overloaded" }],
} as const;

/** One `ctx.models.recordFailure` call, as the router was given it. */
interface Recorded {
  readonly model: string;
  readonly failure: unknown;
}

/** The end the router's stub gives every cooldown it records: five minutes from the fixture's
 * clock, as the router reads a reason that names no known limit. */
const ROUTER_COOLDOWN_MS = 5 * MINUTE;

/**
 * A pane whose session the router serves on `startOn`. `router: false` is a host with no
 * `recordFailure`, and `throws` one whose `recordFailure` throws.
 */
function fixture(
  startOn = OPUS,
  { router = true, throws = false }: { readonly router?: boolean; readonly throws?: boolean } = {}
) {
  const warnings: string[] = [];
  /** Each `ctx.models.recordFailure` call, in order. */
  const recorded: Recorded[] = [];
  /** Each method of `ctx.models` the runner called, in order. */
  const calls: string[] = [];
  /** `serving` names the route serving the session; `route`, when set, is the host's own model
   * of it, such as an `@upstream` selection whose id names no upstream. */
  const live: { now: number; serving: string | undefined; route?: HostModel } = {
    now: 1_000_000_000,
    serving: startOn,
  };
  /** Each model `recordFailure` was given, the object itself. */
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

  /** The host's `assistant_message` of the last reply `event` carries, while the route serving
   * the session is still that reply's run's; `event` itself, for the end that settles it. */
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
    // The route is read once, when the host finalized the refused reply, and recorded once.
    expect(pane.calls).toEqual(["current", "recordFailure"]);
    expect(pane.warnings).toEqual([]);
  });

  test("a refusal of the route the router moved the session to is recorded as that route's failure", () => {
    const pane = fixture(OPUS);
    pane.runner.turnSettled(pane.finalized(REFUSED), pane.ctx);

    // The router chose Sonnet for the next run; Sonnet refuses after text too.
    pane.live.serving = SONNET;
    pane.runner.runStarted();
    pane.runner.turnSettled(pane.finalized(refusedAgain(SONNET)), pane.ctx);

    expect(pane.recorded.map((each) => each.model)).toEqual([OPUS, SONNET]);
  });

  // The host emits `agent_end` to extensions without awaiting them, so an earlier extension's
  // handler can hold this one while the next run starts and its route hook installs another route
  // (Sol's finding 2 on cybermonklabs/legion#6963 at 3482048d, dispatch://LINUX-2309/comment/ed6e9bbe-c658-44f8-81b9-ac2552bb1dc4).
  test("a refusal whose end is handled after the next run installed STRONG is MIDDLE's failure, and STRONG's none", async () => {
    const STRONG = OPUS;
    const MIDDLE = SONNET;
    // STRONG cooled earlier; the router serves this run on MIDDLE, past STRONG's cooldown.
    const pane = fixture(MIDDLE);
    pane.live.now += 10 * MINUTE;
    const earlierHandler = Promise.withResolvers<void>();
    // MIDDLE's run ends refused after text: the host finalized the reply while MIDDLE served
    // it, and an earlier `agent_end` handler holds this one.
    const end = pane.finalized(refusedAgain(MIDDLE));
    const handled = earlierHandler.promise.then(() => pane.runner.turnSettled(end, pane.ctx));
    // The host goes on meanwhile: the next run's route hook installs STRONG again.
    pane.live.serving = STRONG;
    earlierHandler.resolve();
    await handled;

    expect(pane.recorded).toEqual([{ model: MIDDLE, failure: { reason: REFUSAL_TEXT } }]);
    expect(pane.recorded.filter((each) => each.model === STRONG)).toEqual([]);
    // The one read of the live route came before STRONG was installed.
    expect(pane.calls).toEqual(["current", "recordFailure"]);
  });

  // An `@upstream` selection is a host model whose id names no upstream: its compat routing pins
  // the upstream, and the router keys its cooldown by `provider/id@upstream`. A lookup by the
  // reply's provider and id finds the catalog's model, the route without the pin (Sol's blocking
  // finding on cybermonklabs/legion#6963 at caa2282a,
  // dispatch://LINUX-2309/comment/3905b34d-00b5-4fe0-80fe-7972e8144ff5).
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
    // Two refusals of Opus 5.5 finalized before either end is read, then one of Sonnet.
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

    // Oh My Pi sends the refused turn again, or its router serves it on the next route.
    pane.runner.turnSettled({ ...REFUSED, willContinue: true }, pane.ctx);
    expect(pane.calls).toEqual([]);

    // The retry is refused after text, on the route the router chose, and the turn settles.
    pane.live.serving = SONNET;
    pane.runner.runStarted();
    pane.runner.turnSettled(pane.finalized(refusedAgain(SONNET)), pane.ctx);
    expect(pane.recorded).toEqual([{ model: SONNET, failure: { reason: REFUSAL_TEXT } }]);
  });

  test("a refusal that ends a turn waiting on a background job's result has settled and is recorded", () => {
    const pane = fixture();

    // The host ends a turn whose only resume is a background job's result with `willContinue`
    // and `awaitingAsyncWork` both set. It sends nothing again then, so the refused turn has
    // settled, and the router chooses the route of the run the job's result starts.
    pane.runner.turnSettled(
      pane.finalized({ ...REFUSED, willContinue: true, awaitingAsyncWork: true }),
      pane.ctx
    );

    expect(pane.recorded).toEqual([{ model: OPUS, failure: { reason: REFUSAL_TEXT } }]);
  });

  // When the wait ends with no wake, the host publishes the same run's end again, terminal
  // (docs/rpc.md, "agent_end"): it is no second refusal.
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

  // The host can abort the first run for manual compaction without publishing its end.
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

  // A scheduled retry that drops before it starts leaves the original refusal as the terminal
  // end: nothing of the host's answered it, and the turn ended on it.
  test("a refusal whose scheduled retry drops is recorded only at the terminal end", () => {
    const pane = fixture();
    pane.runner.runStarted();

    pane.runner.turnSettled(pane.finalized({ ...REFUSED, willContinue: true }), pane.ctx);
    expect(pane.recorded).toEqual([]);

    pane.runner.stopPassed(REFUSED.messages[0]);
    pane.runner.turnSettled({ messages: [...REFUSED.messages] }, pane.ctx);
    expect(pane.recorded).toEqual([{ model: OPUS, failure: { reason: REFUSAL_TEXT } }]);
  });

  // A job's result that wakes the session starts a run of its own, whose refusal is a new one.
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

  // The host can start a continuation's run before the end it continues reaches the plugin: its
  // retry of an empty stop is scheduled before that end is published, so the retry's
  // `agent_start` comes first. The retried end goes on, so the retry's refusal is the first
  // settled end of its run.
  test("a refusal of a run whose start reached the plugin before the end it continues is recorded", () => {
    const pane = fixture();

    pane.runner.runStarted();
    pane.runner.runStarted();
    pane.runner.turnSettled({ ...CLEAN, willContinue: true }, pane.ctx);
    pane.runner.turnSettled(pane.finalized(REFUSED), pane.ctx);

    expect(pane.recorded).toEqual([{ model: OPUS, failure: { reason: REFUSAL_TEXT } }]);
  });

  // A run that appended no reply ends on the run before's refusal, which was recorded already.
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

  // The host removes the reply it retries. The retry appends no reply and waits on a background
  // job, so its first end carries an older refusal before any stop pass.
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

  // The first run after restoring a session stops before making a model call: only the stop pass
  // says no new refusal occurred. The next run's own refusal is recorded.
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

  // A reply the host never finalized in this process, such as one a resumed transcript holds,
  // has no route the host showed: a lookup by its provider and id could name another route.
  test("a refused reply whose route the host never showed records nothing, with one warning, and reads no live route", () => {
    const pane = fixture(OPUS);

    pane.runner.turnSettled(REFUSED, pane.ctx);

    expect(pane.recorded).toEqual([]);
    expect(pane.calls).toEqual([]);
    expect(pane.warnings).toEqual([
      "legion: a content filter refused this turn and the host showed no route",
    ]);
  });

  // No path of the plugin's own stands in for the router: a host without `recordFailure` is
  // told nothing and moved nowhere (dispatch://LINUX-2309/comment/1c83628b-2580-4c12-be8a-b0eec4d644d3).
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

/** LINUX's implementer chain (`openai/gpt-6.2-sol: [anthropic/claude-opus-5-5]`), and the other
 * direction: a role on Opus 5.5 whose chain goes on to Sol. */
const SOL = "openai/gpt-6.2-sol";
/** OpenAI's refusal as Oh My Pi writes it into the message (LINUX-2216 entry `e0ac4216`,
 * dispatch://LINUX-2309/artifact/refused-turns-md, part 2). */
const CYBER_POLICY_REFUSAL =
  "cyber_policy: This content was flagged for possible cybersecurity risk. If this seems wrong, try rephrasing your request. Otherwise, confirm that the access_programs.cyber parameter is set to the appropriate tier, and note that some cybersecurity requests are still limited, even when Daybreak is on.";
/** OpenAI's refusal of a turn Sol served. */
const solRefusal = () => ({
  role: "assistant",
  ...routeOf(SOL),
  stopReason: "error",
  errorMessage: CYBER_POLICY_REFUSAL,
});
/** OpenAI's own content filter ending a turn Sol served
 * (`packages/ai/src/providers/openai-completions.ts:3052-3053` at the pinned tag). */
const SOL_FILTER_TEXT = "Provider finish_reason: content_filter";
const solFilter = () => ({ ...solRefusal(), errorMessage: SOL_FILTER_TEXT });

// A cyber_policy refusal is about the content of the one request OpenAI refused, not about the
// route: Oh My Pi cools no route for it and keeps nothing of it past that request, and neither
// does this runner.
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

    // A later refusal of Opus 5.5 after text is this runner's to record.
    pane.runner.runStarted();
    pane.runner.turnSettled(pane.finalized(refusedAgain()), pane.ctx);
    expect(pane.recorded).toEqual([{ model: OPUS, failure: { reason: REFUSAL_TEXT } }]);
  });
});

/** The reply of a call the host's cooldown guard held, its cause naming the refusal the route
 * cools for (`modelCooldownHoldMessage`,
 * `packages/coding-agent/src/session/model-cooldown-guard.ts:5-10` at the pinned tag): no request
 * went out, and the host marks the reply (`heldByModelCallGuard`, `packages/ai/src/types.ts:1629`
 * there). */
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

    // The control: the same route's content filter from the provider itself is recorded.
    pane.runner.runStarted();
    pane.runner.turnSettled(pane.finalized({ messages: [solFilter()] }), pane.ctx);
    expect(pane.recorded).toEqual([{ model: SOL, failure: { reason: SOL_FILTER_TEXT } }]);
  });
});

// One rule for every fallback, in every direction
// (dispatch://LINUX-2296/comment/7ff463a6-225f-4e14-9e4b-3f213e7eff98): the router keeps every
// cooldown, chooses every route and makes every return, and the runner does none of it (R4 of
// dispatch://LINUX-2309/spec).
describe("the runner makes no switch and keeps no cooldown", () => {
  test("Sol to Opus 5.5 and Opus 5.5 to Sol: each refusal is one record of the route that served it, and the router's choice is the only move", () => {
    const pane = fixture(SOL);

    pane.runner.turnSettled(pane.finalized({ messages: [solFilter()] }), pane.ctx);
    // The router serves the next run on Opus 5.5; Opus 5.5 refuses after text.
    pane.live.now += 30 * MINUTE;
    pane.live.serving = OPUS;
    pane.runner.runStarted();
    pane.runner.turnSettled(pane.finalized(refusedAgain()), pane.ctx);
    // After the hour the router serves Sol again, the session's own model; Sol answers.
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
