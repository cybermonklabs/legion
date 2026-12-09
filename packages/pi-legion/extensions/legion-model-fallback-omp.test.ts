import { afterEach, expect, test } from "bun:test";
import { readdir, readFile, writeFile } from "node:fs/promises";
import * as path from "node:path";
import {
  type Block,
  type Cleanup,
  call,
  type LegionPane,
  messageStream,
  ompNatsGuard,
  type Refusal,
  type Request,
  type Rpc,
  refusalStream,
  runLegionPane,
  type StandinProvider,
  toolResultsIn,
  transcriptRecordsIn,
} from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { until } from "@legion/test-fixtures/wait";

// The model fallback on the real Oh My Pi (src/model-fallback.ts): only the real binary shows
// which model each request went to across a provider's refusal. Oh My Pi's router (LINUX-2309's
// member) chooses the route of each run and keeps every cooldown: a refusal it reads it sends again
// and serves on the chain's next route itself, and a refusal after streamed text, which it leaves
// where it is, the plugin records with it (`ctx.models.recordFailure`), so the router passes over
// that route at its next choice. The plugin sets no model and keeps no deadline, so the session's
// requested model, the one its `model_change` entries record, never moves; each case reads which
// failures the plugin recorded from the router's own `model-cooldown` entries.
// LEGION_TEST_OMP names the binary: the fork pin in the repository's .omp-pin, which
// CI's pi-legion job installs; on the devbox, `mise where <pin>`/bin/omp. LEGION_TEST_NATS_URL
// names the NATS server the pane's Envoy extension connects to: a session is given no consumer
// without one, and its claim boot then ends the session (INFRA-771). A run without both skips,
// except on GitHub Actions, where a skip would hide the only run of the check on the host that
// ships it (`ompNatsGuard`).
const { skip, setup } = ompNatsGuard();

/** The pane's own models: the one every model role names, the one its chain steps to, and the
 * one in between, for the case whose chain has two steps. */
const STRONG = "standin/strong-model";
const MIDDLE = "standin/middle-model";
const WEAK = "standin/weak-model";

/** One stand-in serves them all, so a case tells them apart by the `model` of the request it
 * answers. The first model of the first provider is what every model role runs on
 * (`writeStandinProfile`), so the stronger model stays first. */
const PROVIDERS: readonly StandinProvider[] = [
  { provider: "standin", models: ["strong-model", "weak-model", "middle-model"] },
];

/**
 * The pane's overlay, in the shape INFRA's own operator overlay carries
 * (deploy/kubernetes/operator-route/overlay.yml, docs/kubernetes.md "Operator configuration"):
 * the model fallback on and the chain the case runs under.
 */
function overlay(chains: readonly string[]): readonly string[] {
  return ["retry:", "  modelFallback: true", "  fallbackChains:", ...chains];
}

/** One step: the chain every case but the two-refusal walk runs under. */
const ONE_STEP: readonly string[] = [`    ${STRONG}: [${WEAK}]`];

/** Two steps, each model keyed on its own, so the middle model has a list of its own too. */
const TWO_STEPS: readonly string[] = [
  `    ${STRONG}: [${MIDDLE}, ${WEAK}]`,
  `    ${MIDDLE}: [${WEAK}]`,
];

/** An aggregator's routed selection as the session's own model: the stronger model through
 * OpenRouter on the OpenAI API, pinned to one upstream (`@cerebras`) by `--model`, which Oh My Pi
 * resolves to a model whose id names no upstream, its compat routing holding the pin, and keys its
 * route by `openrouter/strong-model@cerebras` (`config/model-resolver.ts`,
 * `formatModelStringWithRouting`). A model role cannot name it: a configured role resolves within
 * `enabledModels` to the model of its provider and id. The chain, keyed by the model's provider
 * and id, steps to the stand-in's weaker model. */
const ROUTED_PROVIDERS: readonly StandinProvider[] = [
  { provider: "openrouter", models: ["strong-model"], api: "openai-completions" },
  { provider: "standin", models: ["weak-model"] },
];
const ROUTED = "openrouter/strong-model@cerebras";
const ROUTED_STEP: readonly string[] = [`    openrouter/strong-model: [${WEAK}]`];

/** The OpenAI Chat Completions stream of one turn a content filter ended after `text`: a chunk
 * of the text, then one whose `finish_reason` is `content_filter`, which the host reads as an
 * `error` stop with `Provider finish_reason: content_filter`
 * (`packages/ai/src/providers/openai-completions.ts:3047-3048` at the pinned tag), a content
 * filter to `classifyProviderTurn`. */
function filteredChat(id: string, text: string): Response {
  const chunk = (delta: object, finishReason: string | null): string =>
    `data: ${JSON.stringify({
      id,
      object: "chat.completion.chunk",
      created: 0,
      model: "strong-model",
      choices: [{ index: 0, delta, finish_reason: finishReason }],
    })}\n\n`;
  const streamed = chunk({ role: "assistant", content: text }, null);
  const body = `${streamed}${chunk({}, "content_filter")}data: [DONE]\n\n`;
  return new Response(body, { headers: { "content-type": "text/event-stream" } });
}

/** How many requests the host sends the model a classifier refused before any output, before its
 * router serves the turn on the chain's next route: the refused one and the
 * `CLASSIFIER_REFUSAL_SAME_MODEL_RETRIES` it sends again at once (two,
 * `session/refusal-retries.ts`). A refusal after streamed text is not sent again. */
const REFUSED_SENDS = 3;

/** The models of the first `REFUSED_SENDS` requests a pre-output refusal of `model` takes. */
const refusedSends = (model: string): string[] => Array<string>(REFUSED_SENDS).fill(model);

/** The custom entry type an earlier build of this plugin wrote its cooldown record under, which
 * no case's transcript may hold. */
const EARLIER_RECORD = "legion-model-fallback";

/** The custom entry Oh My Pi's router writes into the session's transcript for each cooldown it
 * records (`model-cooldown`, `session/agent-session.ts` of LINUX-2309's member): the route, the
 * cooldown's end and its cause, which reads `extension: <reason>` for a failure an extension
 * recorded with `ctx.models.recordFailure`. */
const COOLDOWN_ENTRY = "model-cooldown";

/** The routes the plugin recorded a failure of, in order: the routes of the `COOLDOWN_ENTRY`
 * entries among `entries` whose cause is an extension's. */
function pluginFailures(entries: readonly unknown[]): string[] {
  return transcriptRecordsIn(entries, COOLDOWN_ENTRY).flatMap(({ data }) =>
    typeof data === "object" &&
    data !== null &&
    "cause" in data &&
    typeof data.cause === "string" &&
    data.cause.startsWith("extension") &&
    "route" in data &&
    typeof data.route === "string"
      ? [data.route]
      : []
  );
}

// Each case starts a cold Oh My Pi pane (a pinned binary spawning and registering over NATS, which
// reads 5-6 s), so it needs more than Bun's 5000 ms default in every mode: `bun run test`'s workers
// declare 300000 ms (`test-timeout-preload.ts`), but a run of this file alone takes no worker and
// keeps 5000 ms. Each case therefore takes a guard of its own, as the cases of
// `legion-stall-watchdog-omp.test.ts` do: the case calls `useRowGuard` for the shared wait's
// deadline, which every wait of the pane's and of the case's own ends at, and passes the same
// value as `test`'s third argument for Bun's row kill, and the afterEach, whose cleanup kills a
// real Oh My Pi, passes it as its own hook timeout.
const COLD_PANE_GUARD_MS = 300_000;

const cleanup: Cleanup = [];
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
}, COLD_PANE_GUARD_MS);

/** The gateway's answer to one turn: the blocks, as an Anthropic event stream. */
function replies(blocks: readonly Block[], id: string): Response {
  return new Response(messageStream(blocks, id), {
    headers: { "content-type": "text/event-stream" },
  });
}

/** The gateway's answer to one turn: a content filter's refusal, after `refusal.text` when it
 * names any. */
function refuses(id: string, refusal: Refusal = {}): Response {
  return new Response(refusalStream(id, refusal), {
    headers: { "content-type": "text/event-stream" },
  });
}

/** The gateway's answer to one turn: an Anthropic overload (HTTP 529) that asks for a wait of
 * `ms` (`retry-after-ms`) and no retry by the client (`x-should-retry: false`), so the provider
 * hands it to the session at once rather than sending it again itself
 * (`isProviderRetryableError`, `packages/ai/src/error/retryable.ts` of Oh My Pi). The session's
 * router serves the turn on the chain's next model and cools this one for `ms`
 * (`ModelRouter.recordFailure`, which takes `retryAfterMs` as the cooldown). */
function overloaded(ms: number): Response {
  return Response.json(
    { type: "error", error: { type: "overloaded_error", message: "Overloaded" } },
    { status: 529, headers: { "retry-after-ms": String(ms), "x-should-retry": "false" } }
  );
}

/** The text of every user message in a Messages request, joined: which assignment the turn that
 * carried it was started by. */
function userText(request: Request): string {
  const messages: unknown[] = Array.isArray(request.body.messages) ? request.body.messages : [];
  return messages
    .flatMap((message) => {
      if (typeof message !== "object" || message === null) return [];
      if (!("role" in message) || message.role !== "user") return [];
      if (!("content" in message)) return [];
      return [JSON.stringify(message.content)];
    })
    .join("\n");
}

/** One turn the gateway served: the model it was sent to, its request's messages as JSON, and when
 * it arrived (epoch ms, by this process's clock, which is the host's own). Its place in `served`
 * is the order the turns arrived in. */
interface Served {
  readonly model: string;
  readonly messages: string;
  readonly at: number;
}

/** One `prompt_result` frame omp printed: its status, and how many turns the gateway had served
 * when it came. */
interface PromptResult {
  readonly status: unknown;
  readonly afterTurns: number;
}

/** What a settled fallback pane left behind, beside every pane's own record. */
interface FallbackPane extends LegionPane {
  /** Every turn the gateway served, in order. */
  readonly served: readonly Served[];
  /** The model of every turn the gateway served, in order. */
  readonly models: () => string[];
  /** The records an earlier build of this plugin would have written into the transcript. */
  readonly records: () => Promise<unknown[]>;
  /** The routes the plugin recorded a failure of with Oh My Pi, in order (`pluginFailures`). */
  readonly failures: () => Promise<string[]>;
  /** Each model each `model_change` of the transcript records (`standin/...`), in order: the
   * session's requested model, which no route the router chooses changes. */
  readonly modelTimeline: () => Promise<string[]>;
  /** The body of every turn-outcome report the pane sent the daemon, in order
   * (`src/turn-outcome.ts`), each answered as the daemon answers one. */
  readonly outcomes: readonly Record<string, unknown>[];
  /** Every `prompt_result` frame omp printed, in order: the result the daemon reads of the
   * prompt it sent, which ends that prompt's task for it. */
  readonly promptResults: readonly PromptResult[];
  /** The end (epoch ms) of each cooldown of `route` the router recorded, in order: its
   * `COOLDOWN_ENTRY` entries' `untilMs`. */
  readonly cooldownEnds: (route: string) => Promise<number[]>;
}

/**
 * What a case can do with its pane's first life once every prompt's run has settled and before
 * that life ends (`fallbackPane`'s `whileUp`): the pane is up and idle, so a run can be started
 * by something other than a prompt, a background job's result.
 */
interface IdleLife {
  /** Every turn the gateway served so far, in order. */
  readonly served: readonly Served[];
  /** The session's working directory, where its shell commands run. */
  readonly workspace: string;
  /** Writes `message` as one RPC `prompt` and resolves once the run it started has ended, with an
   * `agent_end` the host marks terminal or not: a run that leaves a background job going ends
   * with one marked not terminal, since the job's result continues it. */
  readonly prompt: (message: string) => Promise<void>;
  /** How many runs of the session have ended so far. */
  readonly runs: () => number;
  /** Resolves once more than `runs` runs of the session have ended. */
  readonly runAfter: (runs: number) => Promise<void>;
  /** Resolves once the transcript holds `count` failures the plugin recorded with Oh My Pi,
   * through the shared wait: a pane that never records them fails at the row's deadline, naming
   * the records it waited for. */
  readonly failuresRecorded: (count: number) => Promise<void>;
}

/** Every entry of the transcripts under `sessions`, each line parsed whole; a line that does not
 * parse is one the host is still writing, and is left for the next read. */
async function transcriptsUnder(sessions: string): Promise<unknown[]> {
  const entries: unknown[] = [];
  const files = (await readdir(sessions, { recursive: true }))
    .filter((file) => file.endsWith(".jsonl"))
    .sort();
  for (const file of files) {
    for (const line of (await readFile(path.join(sessions, file), "utf8")).split("\n")) {
      if (line === "") continue;
      try {
        entries.push(JSON.parse(line));
      } catch {
        // The host's write of this line has not ended yet.
      }
    }
  }
  return entries;
}

/**
 * Runs one root architect's pane on the real Oh My Pi (`runLegionPane`) under the chain overlay,
 * its gateway answering each turn from `answer`, until every assignment's run has settled. A root
 * architect holds a Legion claim, which is all the model fallback gates on, and is the one role
 * the phase reminder leaves alone, so nothing but the case's own assignments starts a turn.
 * `whileUp` runs in the first life once those runs have settled, before it ends.
 */
async function fallbackPane(options: {
  readonly prompt: readonly string[];
  /** Answers the turn the gateway was sent: `model` is the request's own model id, and `nth`
   * counts the turns of the whole pane from 1. */
  readonly answer: (model: string, nth: number, request: Request) => Response;
  /** The `fallbackChains` lines of the pane's overlay; `ONE_STEP` by default. */
  readonly chains?: readonly string[];
  /** The providers of the pane's profile; `PROVIDERS` by default. */
  readonly providers?: readonly StandinProvider[];
  /** Words on omp's command line in the pane's first life (`LegionPaneOptions.args`). */
  readonly args?: readonly string[];
  readonly whileUp?: (life: IdleLife) => Promise<void>;
}): Promise<FallbackPane> {
  const { binary, nats } = setup();
  const served: Served[] = [];
  const outcomes: Record<string, unknown>[] = [];
  const promptResults: PromptResult[] = [];
  let workspace = "";
  /** How many runs have ended. */
  let runsEnded = 0;
  const { whileUp } = options;

  /** The case's view of the life `rpc` belongs to. */
  const idleLife = (rpc: Rpc): IdleLife => {
    /** Resolves once `holds` does, through the shared wait, which ends at the row's deadline
     * naming `what`; rejects, with omp's stderr, once omp has closed its RPC stream. */
    const whileLive = async (
      what: string,
      holds: () => boolean | Promise<boolean>
    ): Promise<void> => {
      await Promise.race([until(what, holds), rpc.closed]);
    };
    // The pane's transcripts sit beside its workspace (`ompRoot` in the harness).
    const sessions = path.join(path.dirname(workspace), "sessions");
    return {
      served,
      workspace,
      prompt: async (message) => {
        const ended = runsEnded;
        rpc.send({ type: "prompt", message });
        await whileLive("the run the prompt started to end", () => runsEnded > ended);
      },
      runs: () => runsEnded,
      runAfter: async (runs) => {
        await whileLive(`a run after the ${runs}th to end`, () => runsEnded > runs);
      },
      failuresRecorded: (count) =>
        whileLive(
          `the plugin to record ${count} failures with Oh My Pi`,
          async () => pluginFailures(await transcriptsUnder(sessions)).length >= count
        ),
    };
  };

  const pane = await runLegionPane(
    binary,
    [],
    {
      name: "fallback",
      role: "architect",
      tree: "FALL-1",
      issue: "FALL-1",
      nats,
      prompt: options.prompt,
      config: overlay(options.chains ?? ONE_STEP),
      providers: options.providers ?? PROVIDERS,
      ...(options.args === undefined ? {} : { args: options.args }),
      prepare: async (paths) => {
        workspace = paths.workspace;
      },
      onFrame: (frame) => {
        if ("type" in frame && frame.type === "agent_end") runsEnded += 1;
        if ("type" in frame && frame.type === "prompt_result") {
          promptResults.push({
            status: "status" in frame ? frame.status : undefined,
            afterTurns: served.length,
          });
        }
      },
      ...(whileUp === undefined
        ? {}
        : { whileUp: async (rpc: Rpc) => await whileUp(idleLife(rpc)) }),
      answer: (url, body) => {
        // The daemon's record of each turn's end, answered as the daemon answers it when the
        // claim's run of refused turns is none (`LegionTurnOutcomeResponse`).
        if (url.pathname === "/legion/v1/claims/turn-outcome") {
          outcomes.push(body);
          return Response.json({ refusedRun: 0, failed: false });
        }
        // A turn of the pane: Anthropic Messages, or OpenAI Chat Completions for a provider of
        // the OpenAI API (`StandinProvider.api`).
        const { pathname } = url;
        if (pathname !== "/anthropic/v1/messages" && pathname !== "/openai/chat/completions") {
          return undefined;
        }
        const model = String(body.model ?? "");
        served.push({ model, messages: JSON.stringify(body.messages ?? null), at: Date.now() });
        return options.answer(model, served.length, { path: url.pathname, body });
      },
    },
    cleanup
  );
  return {
    ...pane,
    served,
    outcomes,
    promptResults,
    models: () => served.map((turn) => turn.model),
    records: () => pane.transcriptEntries(EARLIER_RECORD),
    failures: async () => pluginFailures(await pane.transcript()),
    modelTimeline: async () =>
      (await pane.transcript()).flatMap((entry) =>
        typeof entry === "object" &&
        entry !== null &&
        "type" in entry &&
        entry.type === "model_change" &&
        "model" in entry &&
        typeof entry.model === "string"
          ? [entry.model]
          : []
      ),
    cooldownEnds: async (route) =>
      (await pane.transcriptEntries(COOLDOWN_ENTRY)).flatMap((data) =>
        typeof data === "object" &&
        data !== null &&
        "route" in data &&
        data.route === route &&
        "untilMs" in data &&
        typeof data.untilMs === "number"
          ? [data.untilMs]
          : []
      ),
  };
}

test.skipIf(skip)(
  "a refusal before any output is Oh My Pi's own: it serves the turn again on the chain's next model, and the plugin records nothing",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const pane = await fallbackPane({
      prompt: ["Start FALL-1."],
      answer: (_model, nth) =>
        nth <= REFUSED_SENDS
          ? refuses(`refusal_${nth}`)
          : replies([{ type: "text", text: "Done." }], `msg_${nth}`),
    });

    expect(pane.models()).toEqual([...refusedSends("strong-model"), "weak-model"]);
    // One assignment, and every request of it the same turn: the host sent the refused turn to
    // the stronger model again and then served it on the weaker one itself, which it may do
    // because nothing of it had been committed.
    expect(userText(pane.turns()[REFUSED_SENDS] as Request)).toContain("Start FALL-1.");
    // The router's route is no change of the session's model, and the plugin recorded nothing
    // and wrote nothing of its own.
    expect(await pane.modelTimeline()).toEqual([STRONG]);
    expect(await pane.failures()).toEqual([]);
    expect(await pane.records()).toEqual([]);
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "a refusal of the fallback route after Oh My Pi's own walk is recorded with Oh My Pi, and the next assignment goes to the one route that is not cooling",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const pane = await fallbackPane({
      chains: TWO_STEPS,
      prompt: ["Start FALL-1.", "Carry on."],
      answer: (model, nth) => {
        // Refused before any output, each time: the host sends the turn to the stronger model
        // again, then its router serves it on the next route of the chain.
        if (model === "strong-model") return refuses(`refusal_${nth}`);
        // Refused after text, which the host leaves where it is: the plugin records it.
        if (model === "middle-model") return refuses(`refusal_${nth}`, { text: "Looking at it." });
        return replies([{ type: "text", text: "Done." }], `msg_${nth}`);
      },
    });

    const models = pane.models();
    // The first assignment: the stronger model's sends, then the host's replay on the middle one.
    expect(models.slice(0, REFUSED_SENDS + 1)).toEqual([
      ...refusedSends("strong-model"),
      "middle-model",
    ]);
    // The second assignment: a classifier refusal the router walked for cools its route for a
    // fixed 5 minutes (`ModelRouter.recordFailure`, cause `refusal`), so the stronger model is
    // still cooling, and the middle one cools from the plugin's record. The router serves the run
    // on the weaker one, the one route of the chain that is not cooling, and sends nothing else.
    const second = models.slice(REFUSED_SENDS + 1);
    expect(second).toEqual(["weak-model"]);
    expect(userText(pane.turns().at(-1) as Request)).toContain("Carry on.");
    expect(await pane.failures()).toEqual([MIDDLE]);
    expect(await pane.modelTimeline()).toEqual([STRONG]);
    expect(await pane.records()).toEqual([]);
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "a refusal after streamed text, which the host leaves where it is, is recorded with Oh My Pi, and the next turn goes to the chain's next model",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const pane = await fallbackPane({
      prompt: ["Start FALL-1.", "Carry on."],
      answer: (_model, nth) =>
        nth === 1
          ? refuses("refusal_1", { text: "Looking at it." })
          : replies([{ type: "text", text: "Done." }], `msg_${nth}`),
    });

    expect(pane.models()).toEqual(["strong-model", "weak-model"]);
    // The refused turn was sent again by nobody — committed text makes it unsafe to replay, so
    // the host ends the run there — and the next request is the next assignment's, on the route
    // the router chose with the stronger model cooling.
    expect(userText(pane.turns()[1] as Request)).toContain("Carry on.");
    expect(await pane.failures()).toEqual([STRONG]);
    expect(await pane.modelTimeline()).toEqual([STRONG]);
    expect(await pane.records()).toEqual([]);
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "a refusal after streamed text that ends a turn waiting on a background job is recorded before the job's result starts its run, which goes to the chain's next model",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    /** The file whose existence ends the background job, which the case makes once the plugin has
     * recorded the refusal, so the job's result cannot start its run before that. */
    const release = ".release-job";
    let first = 0;
    const pane = await fallbackPane({
      prompt: ["Start FALL-1."],
      answer: (_model, nth) => {
        // The first assignment's one turn, which only brings the pane up.
        if (nth === 1) return replies([{ type: "text", text: "Ready." }], `msg_${nth}`);
        // The second assignment starts a background job, which the host runs on after the run
        // has ended, and wakes the session with its result.
        if (nth === 2) {
          return replies(
            [
              call("bash", {
                command: `until [ -e ${release} ]; do sleep 0.2; done; echo released`,
                async: true,
              }),
            ],
            `msg_${nth}`
          );
        }
        // The turn after the job has started is refused after text, which the host leaves where
        // it is: the turn ends waiting on the job's result, with `willContinue` and
        // `awaitingAsyncWork` both set.
        if (nth === 3) return refuses("refusal_1", { text: "Looking at it." });
        return replies([{ type: "text", text: "Done." }], `msg_${nth}`);
      },
      whileUp: async (life) => {
        // The job's run ends with an `agent_end` the host marks as not terminal, so this prompt is
        // sent here.
        await life.prompt("Start the job.");
        // A plugin that reads that end as a retry records nothing, and this wait then fails at the
        // row's deadline, naming it.
        await life.failuresRecorded(1);
        first = life.served.length;
        const runs = life.runs();
        await writeFile(path.join(life.workspace, release), "");
        await life.runAfter(runs);
      },
    });

    // The job's result starts its run on the route the router chose with the stronger model
    // cooling: the refused turn settled when it ended waiting on the job, since the host sends
    // nothing again then.
    expect(pane.models()).toEqual(["strong-model", "strong-model", "strong-model", "weak-model"]);
    expect(pane.served[first]?.messages).toContain("released");
    expect(await pane.failures()).toEqual([STRONG]);
    expect(await pane.records()).toEqual([]);
  },
  COLD_PANE_GUARD_MS
);

// Sol's blocking finding on cybermonklabs/legion#6963 at caa2282a
// (dispatch://LINUX-2309/comment/3905b34d-00b5-4fe0-80fe-7972e8144ff5): the plugin must record the
// whole route of the run that produced the refused reply, its `@upstream` included, or the route
// that refused stays open and serves the next assignment again.
test.skipIf(skip)(
  "a refusal after streamed text on an @upstream route is recorded against that whole route, and the next assignment goes to the chain's next model",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const pane = await fallbackPane({
      providers: ROUTED_PROVIDERS,
      args: ["--model", ROUTED],
      chains: ROUTED_STEP,
      prompt: ["Start FALL-1.", "Carry on."],
      answer: (model, nth) =>
        model === "strong-model"
          ? filteredChat(`chatcmpl_${nth}`, "Looking at it.")
          : replies([{ type: "text", text: "Done." }], `msg_${nth}`),
    });

    // The first assignment on the routed model, refused after text; the second on the chain's
    // next model, since the routed route cools from the plugin's record.
    expect(pane.models()).toEqual(["strong-model", "weak-model"]);
    expect(pane.served[1]?.messages).toContain("Carry on.");
    expect(await pane.failures()).toEqual([ROUTED]);
    expect(await pane.records()).toEqual([]);
  },
  COLD_PANE_GUARD_MS
);

/** How long the stronger model's overload asks the session to wait: the cooldown the router
 * records for that model when it serves the turn on the weaker one. */
const OVERLOAD_COOLDOWN_MS = 3_000;

/** How long each tool call the weaker model makes runs, in seconds: the time between two of its
 * requests, which is longer than `RETURN_SLACK_MS`, so a turn that the weaker model served after
 * the cooldown had ended shows as a request that far past the end. */
const STEP_SECONDS = 2;

/** How long after the cooldown's end the weaker model's last request may arrive: the time between
 * the host's check of the route at the turn boundary, made while the cooldown still ran, and the
 * request reaching the stand-in. */
const RETURN_SLACK_MS = 1_000;

/** How many turns the weaker model calls a tool in before it answers with text: their calls run
 * four times the cooldown, so a build that never returns serves each of them on the weaker model. */
const FALLBACK_STEPS = 6;

/** The stand-in gateway's Anthropic Messages route, which every turn of these panes goes to. */
const MESSAGES = "/anthropic/v1/messages";

/** The daemon's record of the pane's issue, which an architect's plugin reads at each turn it
 * settles (`readOwnerAccepting` in `extensions/legion.ts`). */
const ISSUE_RECORD = "/legion/v1/issues/FALL-1/record";

// dispatch://INFRA-1824 (its check c-legion): Oh My Pi's router chooses the route of a run once,
// so a session that fell back to the chain's next model stayed on it for the rest of that run,
// which is the rest of a Legion task. The pinned build ends a fallback run at its next turn's
// request once its router would choose the session's own model again, and goes on with the task
// in a new run on that model (`#returnToRequestedModel`, `session/agent-session.ts`). The host
// ends the fallback run as one it goes on from (`willContinue`), so the plugin reads the handoff
// as a turn that goes on: it records no refusal, settles no turn there, and the prompt's result,
// which ends the daemon's task, comes once the session's own model has answered.
test.skipIf(skip)(
  "a fallback run hands the task back to the session's own model at the first turn after that model's cooldown ends, with no new prompt, and the plugin reads the handoff as a turn that goes on",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    let overloads = 0;
    let steps = 0;
    const pane = await fallbackPane({
      prompt: ["Start FALL-1."],
      answer: (model, nth) => {
        // The session's own model: overloaded once, which moves the task to the weaker model,
        // and answering once the task comes back to it.
        if (model === "strong-model") {
          if (overloads === 0) {
            overloads += 1;
            return overloaded(OVERLOAD_COOLDOWN_MS);
          }
          return replies([{ type: "text", text: "Done on the strong model." }], `msg_${nth}`);
        }
        // The weaker model keeps the task going with a tool call in each turn.
        steps += 1;
        return steps <= FALLBACK_STEPS
          ? replies(
              [call("bash", { command: `sleep ${STEP_SECONDS} && echo fallback-step-${steps}` })],
              `msg_${nth}`
            )
          : replies([{ type: "text", text: "Done on the weak model." }], `msg_${nth}`);
      },
    });

    const models = pane.models();
    // The overloaded request, the weaker model's turns, then the session's own model again, in
    // the one task the one prompt started. Red on a build that never returns: every turn after
    // the overload goes to the weaker model.
    const fallback = models.slice(1, -1);
    expect(models).toEqual([
      "strong-model",
      ...Array<string>(fallback.length).fill("weak-model"),
      "strong-model",
    ]);
    expect(fallback.length).toBeGreaterThanOrEqual(2);
    // At the first turn after the cooldown ended: the router cooled the stronger model for the
    // overload's wait, the request that went back to it came after that wait was over, and the
    // weaker model's last request came before it, within the slack of the host's check. A turn
    // boundary the return missed would put that request a whole tool call past the end.
    const [cooledUntil, ...laterCooldowns] = await pane.cooldownEnds(STRONG);
    expect(cooledUntil).toBeNumber();
    expect(laterCooldowns).toEqual([]);
    const returned = pane.served.at(-1) as Served;
    const lastFallback = pane.served.at(-2) as Served;
    expect(returned.at).toBeGreaterThanOrEqual(cooledUntil as number);
    expect(lastFallback.at).toBeLessThan((cooledUntil as number) + RETURN_SLACK_MS);
    // The same task: the request that went back carries the one prompt once and the result of
    // each tool call the weaker model made, each once.
    const back = pane.turns().at(-1) as Request;
    expect(userText(back).split("Start FALL-1.").length - 1).toBe(1);
    const results = toolResultsIn(back);
    expect(results.map((result) => /fallback-step-\d+/.exec(result.text)?.[0])).toEqual(
      fallback.map((_, index) => `fallback-step-${index + 1}`)
    );
    expect(new Set(results.map((result) => result.tool_use_id)).size).toBe(results.length);
    expect(results.map((result) => result.text.split("fallback-step-").length - 1)).toEqual(
      results.map(() => 1)
    );
    // The return is no change of the session's model, and the plugin recorded nothing of it.
    expect(await pane.modelTimeline()).toEqual([STRONG]);
    expect(await pane.failures()).toEqual([]);
    expect(await pane.records()).toEqual([]);
    // No turn settled at the handoff: the plugin's settle of a turn's end (`endTurn` in
    // `extensions/legion.ts`), which settles a phase worker's phase reminder and which in an
    // architect first reads the daemon's record of its issue (`ISSUE_RECORD`), ran once, after the
    // session's own model answered, as the host runs no `session_stop` pass for an end it goes on
    // from.
    expect(
      pane.requests.flatMap((request) =>
        request.path === ISSUE_RECORD ? ["settle"] : request.path === MESSAGES ? ["turn"] : []
      )
    ).toEqual([...models.map(() => "turn"), "settle"]);
    // The daemon's task stays with the session: the prompt's one result comes once the session's
    // own model has answered, and the pane reported two turn ends, each clean and the prompt's
    // own: the fallback run's end, which answered and which the host goes on from, and the end of
    // the run on the session's own model (`src/turn-outcome.ts`). Red where the handoff's end
    // reads as settled: the run on the session's own model is then no prompt's, and its report
    // says `unprompted`.
    expect(pane.promptResults).toEqual([{ status: "completed", afterTurns: models.length }]);
    expect(
      pane.outcomes.map((report) => ({
        sequence: report.sequence,
        outcome: report.outcome,
        unprompted: report.unprompted,
      }))
    ).toEqual([
      { sequence: 1, outcome: "clean", unprompted: undefined },
      { sequence: 2, outcome: "clean", unprompted: undefined },
    ]);
  },
  COLD_PANE_GUARD_MS
);
