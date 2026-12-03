import { beforeEach, describe, expect, test } from "bun:test";
import type { AgentEndEvent, HostModel } from "@legion/pi-shared/pi-types";
import { createModelFallback, type ModelFallbackContext } from "./model-fallback";

/**
 * The model fallback runner against fake deps and a fake session context: no Oh My Pi, no pane.
 * The host's own behaviour the runner leans on is written into the fixture — `pi.setModel`
 * appends an ordinary `model_change`, the host's walk appends a fallback claim, and the host's
 * `ctx.models.recordFallback` cools the model it is told about, which `ctx.models.cooldownUntil`
 * then names — so a test reads as the sequence the pane would see. The host stub makes no return
 * of its own and no test makes one for it, so a return only the runner could make shows as a
 * `setModel` call; the host's own return is the member's to test.
 */

const OPUS = "anthropic/claude-opus-5-5";
const SONNET = "anthropic/claude-sonnet-5";
const GPT = "openai/gpt-5.5";
const MINUTE = 60_000;
const HOUR = 60 * MINUTE;

function model(selector: string): HostModel {
  const [provider, id] = selector.split("/");
  return { provider: provider ?? "", id: id ?? "" };
}

/** Anthropic's own refusal text, as the provider ends a turn with it. */
const REFUSAL_TEXT = "Refusal (reasoning_extraction): no";
/** A turn the provider ended with that refusal. */
const REFUSED = {
  messages: [{ role: "assistant", stopReason: "error", errorMessage: REFUSAL_TEXT }],
} as const;
/** The same refusal ending another run: a new message object, as each run's own reply is. A run
 * whose end carries the run before's reply object appended none (`createRunEnds`). */
function refusedAgain(): AgentEndEvent {
  return { messages: REFUSED.messages.map((message) => ({ ...message })) };
}
/** A clean end. */
const CLEAN = { messages: [{ role: "assistant", stopReason: "stop" }] } as const;
/** A clean end of a reply `selector`'s model served, which the reply names as the host's
 * `AssistantMessage` does (`provider`, `model`). */
function cleanOn(selector: string): AgentEndEvent {
  const served = model(selector);
  return {
    messages: [
      { role: "assistant", stopReason: "stop", provider: served.provider, model: served.id },
    ],
  };
}
const OVERLOADED = {
  messages: [{ role: "assistant", stopReason: "error", errorMessage: "529 Overloaded" }],
} as const;

let entries = 0;

/** The cooldown the host stub's `recordFallback` gives a model when it is given no time. */
const HOST_COOLDOWN_MS = 5 * MINUTE;

/**
 * A pane on `startOn`. Its host is LINUX-2309's Oh My Pi member, with `ctx.models.recordFallback`
 * and `ctx.models.cooldownUntil`, unless `router` is false: an older build that has neither.
 */
function fixture(startOn = OPUS, { router = true }: { readonly router?: boolean } = {}) {
  const branch: unknown[] = [];
  const setModelCalls: string[] = [];
  const warnings: string[] = [];
  /** Each selector's own list in this deployment's chain: the models below it, in order, or the
   * one model below it. */
  const chain = new Map<string, string | readonly string[]>();
  /** The host's cooldown end of each model (`provider/id`), epoch ms, which
   * `ctx.models.cooldownUntil` reads. */
  const hostCooldowns = new Map<string, number>();
  /** Each `ctx.models.recordFallback` call the host was given, in order. */
  const recordedFallbacks: { from: string; untilMs?: number; reason?: string }[] = [];
  /** The selector each model the context handed out was resolved from, which a switch to that
   * model writes. */
  const selectors = new WeakMap<HostModel, string>();
  const resolved = (spec: string): HostModel => {
    const found = model(spec);
    selectors.set(found, spec);
    return found;
  };
  const live = {
    now: 1_000_000_000,
    current: startOn,
    setModelAnswers: true,
  };

  /** One `model_change` as the host appends it, and its id. */
  const append = (to: string, role: string, fallback: boolean): string => {
    entries += 1;
    const id = `entry-${entries}`;
    branch.push({
      type: "model_change",
      id,
      timestamp: new Date(live.now).toISOString(),
      model: to,
      role,
      resolvedModelIsFallback: fallback,
    });
    live.current = to;
    return id;
  };

  const ctx: ModelFallbackContext = {
    sessionManager: { getBranch: () => branch },
    models: {
      list: () => [],
      current: () => resolved(live.current),
      resolve: (spec) => resolved(spec),
      ...(router
        ? {
            cooldownUntil: (held: HostModel) => hostCooldowns.get(`${held.provider}/${held.id}`),
            recordFallback: (
              from: HostModel,
              options?: { readonly untilMs?: number; readonly reason?: string }
            ) => {
              const key = `${from.provider}/${from.id}`;
              recordedFallbacks.push({ from: key, ...options });
              hostCooldowns.set(key, options?.untilMs ?? live.now + HOST_COOLDOWN_MS);
            },
          }
        : {}),
    },
    modelRegistry: {
      // The chain walk itself is the `nextModel` dep here, so the lookup is never consulted; it
      // is present because the runner refuses to walk a host that exposes no registry.
      find: () => undefined,
      hasProvider: () => true,
    },
  };

  const runner = createModelFallback({
    setModel: async (next) => {
      const selector = selectors.get(next) ?? `${next.provider}/${next.id}`;
      setModelCalls.push(selector);
      if (!live.setModelAnswers) return false;
      // `pi.setModel` clears the active retry fallback and appends an ordinary `model_change`
      // (`session/model-controls.ts:327-331` at the pinned tag), never a fallback claim.
      append(selector, "default", false);
      return true;
    },
    now: () => live.now,
    // The host's walk of one list: each entry after the model, in order, the first one the runner
    // does not pass over.
    nextModel: async (_chain, current, passOver) => {
      const below = chain.get(`${current.provider}/${current.id}`) ?? [];
      for (const selector of typeof below === "string" ? [below] : below) {
        const candidate = model(selector);
        if (!passOver(candidate)) return candidate;
      }
      return undefined;
    },
    log: { warn: (message) => void warnings.push(message) },
  });

  return {
    branch,
    setModelCalls,
    hostCooldowns,
    recordedFallbacks,
    warnings,
    chain,
    live,
    ctx,
    runner,
    /** The `model_change` the host's own fallback walk appends before it emits its event. */
    hostFallback: (to: string) => append(to, "fallback", true),
    /** Any other model change: the operator's `/model`, the host's own restore. */
    modelChange: (to: string) => append(to, "default", false),
  };
}

/** The reason the host names on the event when a content filter refused the turn it walked for:
 * what the live pane proof measured (dispatch://INFRA-956 R1). */
const REFUSAL_REASON = "Request failed: Refusal (cyber): Declined";
/** A reason that is no content filter: the busy model the host's own retry handles. */
const BUSY_REASON = "Request failed: 529 Overloaded";

/** The `retry_fallback_applied` payload the host emits for a session's own walk. `reason` is the
 * host's own wording of the error it walked for; a build that names none sends the event with no
 * such field at all. */
function applied(from: string, to: string, role = "default", reason?: string) {
  return { from, to, role, ...(reason === undefined ? {} : { reason }) };
}

beforeEach(() => {
  entries = 0;
});

describe("a fallback the host applied", () => {
  // The host walked the chain and keeps that fallback's cooldown and return
  // (dispatch://LINUX-2296/comment/7ff463a6-225f-4e14-9e4b-3f213e7eff98): the runner sets no
  // model and tells the host nothing, whatever the walk was for.
  test("is the host's alone: the runner sets no model and records nothing", async () => {
    for (const reason of [undefined, REFUSAL_REASON, BUSY_REASON]) {
      const pane = fixture();
      pane.hostFallback(SONNET);
      pane.hostCooldowns.set(OPUS, pane.live.now + HOST_COOLDOWN_MS);

      pane.runner.hostWalked(applied(OPUS, SONNET, "default", reason), pane.ctx);
      // The host's own replay of that turn answered.
      await pane.runner.turnSettled(cleanOn(SONNET), pane.ctx);
      pane.live.now += 8 * HOUR;
      pane.runner.runStarted();
      await pane.runner.turnSettled(cleanOn(SONNET), pane.ctx);

      expect({
        reason,
        setModelCalls: pane.setModelCalls,
        recordedFallbacks: pane.recordedFallbacks,
        warnings: pane.warnings,
      }).toEqual({ reason, setModelCalls: [], recordedFallbacks: [], warnings: [] });
    }
  });

  // The host republishes the original refusal if the retry it scheduled after a fallback drops
  // (`session/agent-session.ts:6667-6684, 7291-7298, 7341-7352` at the pinned tag).
  test("does not step down again when the host walked for a refusal and dropped its retry", async () => {
    const pane = fixture();
    pane.chain.set(SONNET, GPT);
    pane.runner.runStarted();
    pane.hostFallback(SONNET);
    pane.runner.hostWalked(applied(OPUS, SONNET, "default", REFUSAL_REASON), pane.ctx);

    await pane.runner.turnSettled({ ...REFUSED, willContinue: true }, pane.ctx);
    expect(pane.setModelCalls).toEqual([]);

    pane.runner.stopPassed(REFUSED.messages[0]);
    await pane.runner.turnSettled({ messages: [...REFUSED.messages] }, pane.ctx);
    expect(pane.setModelCalls).toEqual([]);
    expect(pane.recordedFallbacks).toEqual([]);
  });

  // The reviewer's own case (dispatch://INFRA-956 R1, round 1): `opus-5-5` refused before any
  // text, which the host walked itself, and then the fallback model refused after text, which the
  // host leaves where it is. Both refusals land in one turn, and the session must end up one step
  // further down the chain, with the host told which model refused the second time.
  test("is stepped down again when the fallback model refuses too, and the host is told the model the runner left", async () => {
    for (const reason of [REFUSAL_REASON, BUSY_REASON]) {
      const pane = fixture();
      pane.chain.set(SONNET, GPT);
      pane.hostFallback(SONNET);
      pane.runner.hostWalked(applied(OPUS, SONNET, "default", reason), pane.ctx);

      await pane.runner.turnSettled(REFUSED, pane.ctx);

      expect({
        reason,
        setModelCalls: pane.setModelCalls,
        recordedFallbacks: pane.recordedFallbacks,
      }).toEqual({
        reason,
        setModelCalls: [GPT],
        recordedFallbacks: [{ from: SONNET, reason: REFUSAL_TEXT }],
      });
    }
  });

  test("is not walked twice when the turn settles on a content filter the host walked for with no reason", async () => {
    const pane = fixture();
    pane.chain.set(OPUS, GPT);
    pane.chain.set(GPT, SONNET);
    pane.hostFallback(GPT);
    pane.runner.hostWalked(applied(OPUS, GPT), pane.ctx);

    await pane.runner.turnSettled(REFUSED, pane.ctx);

    expect(pane.setModelCalls).toEqual([]);
    expect(pane.recordedFallbacks).toEqual([]);
  });

  test("an advisor's own fallback, which writes no entry, tells a settled turn nothing", async () => {
    const pane = fixture();
    pane.chain.set(SONNET, GPT);
    pane.hostFallback(SONNET);
    pane.runner.hostWalked(applied(OPUS, SONNET, "default", REFUSAL_REASON), pane.ctx);
    // An advisor's failover appends no entry of its own, so the newest model change is the one
    // the session's own walk already claimed, and its event, which names no reason, is dropped.
    pane.runner.hostWalked(applied(OPUS, SONNET), pane.ctx);
    pane.runner.hostWalked(applied(GPT, SONNET), pane.ctx);

    // The fallback model's refusal is still the session's second one, which the runner walks.
    await pane.runner.turnSettled(REFUSED, pane.ctx);

    expect(pane.setModelCalls).toEqual([GPT]);
  });
});

describe("a refusal the host did not walk", () => {
  test("steps down the chain and tells the host the model it left", async () => {
    const pane = fixture();
    pane.chain.set(OPUS, SONNET);

    await pane.runner.turnSettled(REFUSED, pane.ctx);

    expect(pane.setModelCalls).toEqual([SONNET]);
    expect(pane.live.current).toBe(SONNET);
    expect(pane.recordedFallbacks).toEqual([{ from: OPUS, reason: REFUSAL_TEXT }]);
  });

  // GPT-6.2 Astra's review of #6849, finding 2: a chain that leads back to a model that failed
  // earlier (Sol's to Opus 5.5 and Opus 5.5's to Sol) put the session back on that model before
  // its cooldown was over.
  test("passes over each model the host cools, and stays where it is when every next model is cooling", async () => {
    const pane = fixture();
    pane.chain.set(OPUS, GPT);
    pane.chain.set(GPT, OPUS);
    const start = pane.live.now;
    await pane.runner.turnSettled(REFUSED, pane.ctx);
    expect(pane.setModelCalls).toEqual([GPT]);

    // The fallback model refuses too, and the chain's next model is the one the host still cools.
    pane.runner.runStarted();
    await pane.runner.turnSettled(refusedAgain(), pane.ctx);
    expect(pane.setModelCalls).toEqual([GPT]);
    expect(pane.warnings).toEqual([
      "legion: a content filter refused this turn and every next model of the chain is in its cooldown",
    ]);

    // With a third model after the cooling one in the refusing model's own list, the step goes
    // past it.
    pane.chain.set(GPT, [OPUS, SONNET]);
    pane.runner.runStarted();
    await pane.runner.turnSettled(refusedAgain(), pane.ctx);
    expect(pane.setModelCalls).toEqual([GPT, SONNET]);

    // Once the host's cooldown of the first model has ended, a step may take it again.
    pane.chain.set(SONNET, OPUS);
    pane.live.now = start + HOST_COOLDOWN_MS;
    pane.runner.runStarted();
    await pane.runner.turnSettled(refusedAgain(), pane.ctx);
    expect(pane.setModelCalls).toEqual([GPT, SONNET, OPUS]);
    expect(pane.recordedFallbacks.map((record) => record.from)).toEqual([OPUS, GPT, SONNET]);
  });

  // GPT-6.2 Astra's second review of #6849: the step that passed over a cooling model took the
  // first entry of that model's own list, a model the refusing model's list may never name.
  test("walks the refusing model's own list past a cooling entry, never the cooling entry's list", async () => {
    const pane = fixture();
    pane.chain.set(OPUS, [GPT, SONNET]);
    pane.chain.set(GPT, ["openai/gpt-5.4"]);
    pane.hostCooldowns.set(GPT, pane.live.now + HOUR);

    await pane.runner.turnSettled(REFUSED, pane.ctx);

    expect(pane.setModelCalls).toEqual([SONNET]);
  });

  // A run that appended no reply ends on the run before's refusal; the fallback walked for that
  // refusal already, so it takes no step.
  test("a run stopped before replying leaves the model unchanged", async () => {
    const pane = fixture();
    pane.chain.set(OPUS, SONNET);
    pane.chain.set(SONNET, GPT);
    pane.runner.runStarted();
    pane.runner.stopPassed(REFUSED.messages[0]);
    await pane.runner.turnSettled(REFUSED, pane.ctx);
    expect(pane.setModelCalls).toEqual([SONNET]);

    pane.runner.runStarted();
    pane.runner.stopPassed(undefined);
    await pane.runner.turnSettled({ messages: [...REFUSED.messages] }, pane.ctx);
    expect(pane.setModelCalls).toEqual([SONNET]);
    expect(pane.recordedFallbacks).toHaveLength(1);
  });

  // The host removes the reply it retries. The retry appends no reply and waits on a background
  // job, so its first end carries an older refusal before any stop pass.
  test("a deferred retry with no reply does not step down for the refusal before the reply the host removed", async () => {
    const pane = fixture();
    pane.chain.set(OPUS, SONNET);
    pane.chain.set(SONNET, GPT);
    const retryable = { role: "assistant", stopReason: "error", errorMessage: "529 Overloaded" };
    pane.runner.runStarted();
    pane.runner.stopPassed(REFUSED.messages[0]);
    await pane.runner.turnSettled(REFUSED, pane.ctx);
    expect(pane.setModelCalls).toEqual([SONNET]);

    pane.runner.runStarted();
    await pane.runner.turnSettled(
      { messages: [...REFUSED.messages, retryable], willContinue: true },
      pane.ctx
    );

    pane.runner.runStarted();
    await pane.runner.turnSettled(
      { messages: [...REFUSED.messages], willContinue: true, awaitingAsyncWork: true },
      pane.ctx
    );
    expect(pane.setModelCalls).toEqual([SONNET]);
  });

  // The first run after restoring a session stops before making a model call. The fallback has
  // not seen the restored refusal before, so only the stop pass says no new refusal occurred.
  test("a stop pass with no reply prevents a step for a restored refusal", async () => {
    const pane = fixture();
    pane.chain.set(OPUS, SONNET);
    pane.runner.runStarted();
    pane.runner.stopPassed(undefined);
    await pane.runner.turnSettled(REFUSED, pane.ctx);

    expect(pane.setModelCalls).toEqual([]);
    expect(pane.recordedFallbacks).toEqual([]);
  });

  test("leaves the session where it is when the chain names no next model", async () => {
    const pane = fixture();

    await pane.runner.turnSettled(REFUSED, pane.ctx);

    expect(pane.setModelCalls).toEqual([]);
    expect(pane.recordedFallbacks).toEqual([]);
    expect(pane.warnings).toEqual([
      "legion: a content filter refused this turn and the chain has no next model",
    ]);
  });

  test("tells the host nothing when the host refuses the switch", async () => {
    const pane = fixture();
    pane.chain.set(OPUS, SONNET);
    pane.live.setModelAnswers = false;

    await pane.runner.turnSettled(REFUSED, pane.ctx);

    expect(pane.setModelCalls).toEqual([SONNET]);
    expect(pane.recordedFallbacks).toEqual([]);
    expect(pane.warnings).toEqual([
      "legion: the next model of the chain could not be set; staying on this one",
    ]);
  });

  test("is left alone while the host is about to retry the turn itself", async () => {
    const pane = fixture();
    pane.chain.set(OPUS, SONNET);

    await pane.runner.turnSettled({ ...REFUSED, willContinue: true }, pane.ctx);

    expect(pane.setModelCalls).toEqual([]);
    expect(pane.recordedFallbacks).toEqual([]);
  });

  test("a dropped hook continuation takes no step for an overload or a clean turn", async () => {
    const pane = fixture();
    pane.chain.set(OPUS, SONNET);

    pane.runner.runStarted();
    pane.runner.stopPassed(OVERLOADED.messages[0]);
    await pane.runner.turnSettled({ ...OVERLOADED, willContinue: true }, pane.ctx);
    await pane.runner.turnSettled({ messages: [...OVERLOADED.messages] }, pane.ctx);

    pane.runner.runStarted();
    const clean = cleanOn(OPUS);
    pane.runner.stopPassed(clean.messages?.[0]);
    await pane.runner.turnSettled({ ...clean, willContinue: true }, pane.ctx);
    await pane.runner.turnSettled({ messages: [...(clean.messages ?? [])] }, pane.ctx);

    expect(pane.setModelCalls).toEqual([]);
    expect(pane.recordedFallbacks).toEqual([]);
    // The runner writes nothing for a clean turn, so it has nothing to fail at either.
    expect(pane.warnings).toEqual([]);
  });

  test("steps down when the turn it refused ends waiting on a background job's result", async () => {
    const pane = fixture();
    pane.chain.set(OPUS, SONNET);

    // The host ends a turn whose only resume is a background job's result with `willContinue`
    // and `awaitingAsyncWork` both set. It retries nothing then, so the refused turn has settled,
    // and the job's result starts the next turn on whatever model the session is left on.
    await pane.runner.turnSettled(
      { ...REFUSED, willContinue: true, awaitingAsyncWork: true },
      pane.ctx
    );

    expect(pane.setModelCalls).toEqual([SONNET]);
    expect(pane.recordedFallbacks).toEqual([{ from: OPUS, reason: REFUSAL_TEXT }]);
  });

  // When the wait ends with no wake, the pinned host publishes the same run's end again, terminal
  // (docs/rpc.md, "agent_end", at v18.18.6-sami.20261130-161159): it is no second refusal.
  test("a republished async-wait refusal steps the model down only once", async () => {
    const pane = fixture();
    pane.chain.set(OPUS, SONNET);
    pane.chain.set(SONNET, GPT);
    pane.runner.runStarted();

    await pane.runner.turnSettled(
      { ...REFUSED, willContinue: true, awaitingAsyncWork: true },
      pane.ctx
    );
    expect(pane.setModelCalls).toEqual([SONNET]);

    pane.runner.stopPassed(REFUSED.messages[0]);
    await pane.runner.turnSettled(REFUSED, pane.ctx);
    expect(pane.setModelCalls).toEqual([SONNET]);
  });

  // The host can abort the first run for manual compaction without publishing its end.
  test("a republished async-wait refusal steps down once after a run with no end", async () => {
    const pane = fixture();
    pane.chain.set(OPUS, SONNET);
    pane.chain.set(SONNET, GPT);
    pane.runner.runStarted();
    pane.runner.runStarted();

    await pane.runner.turnSettled(
      { ...REFUSED, willContinue: true, awaitingAsyncWork: true },
      pane.ctx
    );
    expect(pane.setModelCalls).toEqual([SONNET]);

    pane.runner.stopPassed(REFUSED.messages[0]);
    await pane.runner.turnSettled({ messages: [...REFUSED.messages] }, pane.ctx);
    expect(pane.setModelCalls).toEqual([SONNET]);
  });

  // A scheduled retry that drops before it starts leaves the original refusal as the terminal end.
  test("a refusal whose scheduled retry drops steps down only at the terminal end", async () => {
    const pane = fixture();
    pane.chain.set(OPUS, SONNET);
    pane.runner.runStarted();

    await pane.runner.turnSettled({ ...REFUSED, willContinue: true }, pane.ctx);
    expect(pane.setModelCalls).toEqual([]);

    pane.runner.stopPassed(REFUSED.messages[0]);
    await pane.runner.turnSettled({ messages: [...REFUSED.messages] }, pane.ctx);
    expect(pane.setModelCalls).toEqual([SONNET]);
  });

  // A job's result that wakes the session starts a run of its own, whose refusal is a new one.
  test("a refusal in a new run after an async wait can step down again", async () => {
    const pane = fixture();
    pane.chain.set(OPUS, SONNET);
    pane.chain.set(SONNET, GPT);
    pane.runner.runStarted();

    await pane.runner.turnSettled(
      { ...REFUSED, willContinue: true, awaitingAsyncWork: true },
      pane.ctx
    );
    expect(pane.setModelCalls).toEqual([SONNET]);

    pane.runner.runStarted();
    const reply = { ...REFUSED.messages[0] };
    pane.runner.stopPassed(reply);
    await pane.runner.turnSettled({ messages: [...REFUSED.messages, reply] }, pane.ctx);
    expect(pane.setModelCalls).toEqual([SONNET, GPT]);
  });

  // The host can start a continuation's run before the end it continues reaches the plugin: its
  // retry of an empty stop is scheduled before that end is published, so the retry's `agent_start`
  // comes first (seen in RPC mode at v18.18.6-sami.20261128-225428). The retried end goes on, so
  // the retry's refusal is the first settled end of its run, and it steps the session down.
  test("a refusal of a run whose start reached the plugin before the end it continues steps down", async () => {
    const pane = fixture();
    pane.chain.set(OPUS, SONNET);

    // The run a background job's result started, then the host's retry of its empty stop.
    pane.runner.runStarted();
    pane.runner.runStarted();
    // The retried end, which the host goes on from, reaches the plugin after the retry started.
    await pane.runner.turnSettled({ ...CLEAN, willContinue: true }, pane.ctx);
    // The retry is refused, and the host does not continue it.
    await pane.runner.turnSettled(REFUSED, pane.ctx);

    expect(pane.setModelCalls).toEqual([SONNET]);
  });
});

/** LINUX's implementer chain (`openai/gpt-6.2-sol: [anthropic/claude-opus-5-5]`), and the other
 * direction: a role on Opus 5.5 whose chain goes on to Sol. */
const SOL = "openai/gpt-6.2-sol";
/** OpenAI's refusal as Oh My Pi writes it into the message (LINUX-2216 entry `e0ac4216`,
 * dispatch://LINUX-2309/artifact/refused-turns-md, part 2). */
const CYBER_POLICY_REFUSAL =
  "cyber_policy: This content was flagged for possible cybersecurity risk. If this seems wrong, try rephrasing your request. Otherwise, confirm that the access_programs.cyber parameter is set to the appropriate tier, and note that some cybersecurity requests are still limited, even when Daybreak is on.";
/** The error of a call the host's hold held (`cyberPolicyHoldMessage`,
 * `session/cyber-policy-closure.ts` at Oh My Pi `7d9fff6d`). */
const CYBER_POLICY_HOLD =
  "OpenAI refused content of this session (cyber_policy); no request goes to openai/gpt-6.2-sol or another OpenAI route until the root session's next input from outside it.";
/** The host's reason for its switch off a held route before a call (`session/turn-recovery.ts`,
 * `applyCyberPolicyFallback`, at Oh My Pi `7d9fff6d`). */
const CYBER_POLICY_SWITCH = "OpenAI refused this turn's content (cyber_policy)";

/** A session on Sol whose chain goes on to Opus 5.5. */
function solPane() {
  const pane = fixture(SOL);
  pane.modelChange(SOL);
  pane.chain.set(SOL, OPUS);
  return pane;
}

describe("OpenAI's cyber_policy refusal", () => {
  test("a settled cyber_policy refusal the host did not walk steps down, and the host is told Sol refused", async () => {
    const pane = solPane();

    await pane.runner.turnSettled(
      {
        messages: [{ role: "assistant", stopReason: "error", errorMessage: CYBER_POLICY_REFUSAL }],
      },
      pane.ctx
    );

    expect(pane.setModelCalls).toEqual([OPUS]);
    expect(pane.recordedFallbacks).toEqual([{ from: SOL, reason: CYBER_POLICY_REFUSAL }]);
  });

  test("a settled held call steps down, and the host is told Sol refused", async () => {
    const pane = solPane();

    await pane.runner.turnSettled(
      { messages: [{ role: "assistant", stopReason: "error", errorMessage: CYBER_POLICY_HOLD }] },
      pane.ctx
    );

    expect(pane.setModelCalls).toEqual([OPUS]);
    expect(pane.recordedFallbacks).toEqual([{ from: SOL, reason: CYBER_POLICY_HOLD }]);
  });

  test("a turn the host walked for ends with no step of the plugin's", async () => {
    const pane = solPane();
    pane.chain.set(OPUS, SONNET);
    pane.hostFallback(OPUS);
    pane.runner.hostWalked(applied(SOL, OPUS, "default", CYBER_POLICY_SWITCH), pane.ctx);

    // The host's retry on Opus 5.5 answered.
    await pane.runner.turnSettled(CLEAN, pane.ctx);

    expect(pane.setModelCalls).toEqual([]);
    expect(pane.recordedFallbacks).toEqual([]);
  });
});

// One rule for every fallback, in every direction
// (dispatch://LINUX-2296/comment/7ff463a6-225f-4e14-9e4b-3f213e7eff98): the host keeps every
// cooldown and makes every return, and the runner keeps neither (LINUX-2309, R4).
describe("the runner keeps no cooldown and makes no return", () => {
  test("Sol to Opus 5.5 and Opus 5.5 to Sol: each step reads the host's cooldowns and is recorded with the host", async () => {
    const pane = solPane();
    pane.chain.set(OPUS, SOL);
    const start = pane.live.now;

    // Sol refuses with cyber_policy after text: the runner steps to Opus 5.5 and tells the host,
    // which cools every OpenAI route for its hour.
    await pane.runner.turnSettled(
      {
        messages: [{ role: "assistant", stopReason: "error", errorMessage: CYBER_POLICY_REFUSAL }],
      },
      pane.ctx
    );
    pane.hostCooldowns.set(SOL, start + HOUR);
    expect(pane.setModelCalls).toEqual([OPUS]);

    // Opus 5.5 refuses inside that hour: Sol is cooling, so the session stays on Opus 5.5.
    pane.live.now = start + 30 * MINUTE;
    pane.runner.runStarted();
    await pane.runner.turnSettled(refusedAgain(), pane.ctx);
    expect(pane.setModelCalls).toEqual([OPUS]);

    // After the hour, an Opus 5.5 refusal steps to Sol, and the host is told Opus 5.5 refused.
    pane.live.now = start + HOUR;
    pane.runner.runStarted();
    await pane.runner.turnSettled(refusedAgain(), pane.ctx);
    expect(pane.setModelCalls).toEqual([OPUS, SOL]);
    expect(pane.recordedFallbacks).toEqual([
      { from: SOL, reason: CYBER_POLICY_REFUSAL },
      { from: OPUS, reason: REFUSAL_TEXT },
    ]);
  });

  test("after its own step it moves the session back at no time: no hook, clean turn or error does", async () => {
    const pane = fixture();
    pane.chain.set(OPUS, SONNET);
    const start = pane.live.now;
    await pane.runner.turnSettled(REFUSED, pane.ctx);
    expect(pane.setModelCalls).toEqual([SONNET]);

    // The runner answers only the host's walk, a run's start, a stop pass and a settled turn: it
    // has no restore of a record, no timer and no return of its own to call.
    expect(Object.keys(pane.runner).sort()).toEqual([
      "hostWalked",
      "runStarted",
      "stopPassed",
      "turnSettled",
    ]);
    for (const at of [start + HOST_COOLDOWN_MS, start + HOUR, start + 8 * HOUR]) {
      pane.live.now = at;
      pane.runner.runStarted();
      await pane.runner.turnSettled(cleanOn(SONNET), pane.ctx);
      pane.runner.runStarted();
      await pane.runner.turnSettled(OVERLOADED, pane.ctx);
    }
    expect(pane.setModelCalls).toEqual([SONNET]);
    expect(pane.recordedFallbacks).toEqual([{ from: OPUS, reason: REFUSAL_TEXT }]);
    // Nothing of the runner's own is written into the session's transcript: the branch holds the
    // switch's `model_change` and nothing else.
    expect(pane.branch).toEqual([expect.objectContaining({ type: "model_change", model: SONNET })]);
  });

  // An Oh My Pi build without `recordFallback` and `cooldownUntil`, which an operator's own
  // `omp_invocation` can still name after `.omp-pin` moves (docs/kubernetes.md, "Starting fresh
  // when a session is lost or wedged"): the step still sets the next model, and the runner keeps
  // no cooldown there either.
  test("on a build without the router's methods the step still sets the next model, and nothing is kept", async () => {
    const pane = fixture(OPUS, { router: false });
    pane.chain.set(OPUS, SONNET);
    pane.chain.set(SONNET, OPUS);

    await pane.runner.turnSettled(REFUSED, pane.ctx);
    pane.runner.runStarted();
    await pane.runner.turnSettled(refusedAgain(), pane.ctx);

    // No cooldown of the runner's own passes Opus over on the way back.
    expect(pane.setModelCalls).toEqual([SONNET, OPUS]);
    expect(pane.warnings).toEqual([]);
  });
});
