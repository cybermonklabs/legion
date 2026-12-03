import { afterEach, expect, test } from "bun:test";
import { writeFile } from "node:fs/promises";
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
} from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { until } from "@legion/test-fixtures/wait";

// The model fallback on the real Oh My Pi (src/model-fallback.ts, on the chain resolver of
// @legion/pi-shared): only the real binary shows which model each request went to across a
// provider's refusal — the refusals the host walks its own chain for, and the ones it leaves where
// they are, which the plugin steps down itself. The plugin keeps no cooldown and makes no return:
// Oh My Pi's router keeps every cooldown and makes every return (LINUX-2309), so no case here
// waits for one, and each reads that the plugin wrote no record of its own into the transcript.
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
 * the model fallback on and the chain the case runs under, with the host's own revert left at its
 * default. Every case here is a content filter's: the pinned host leaves a fallback it walked for
 * a refusal where it is whatever its revert policy, and the plugin's own step (`pi.setModel`)
 * leaves it no fallback to revert, so on the pinned host the session stays where the walk put it.
 */
function overlay(chains: readonly string[]): readonly string[] {
  return ["retry:", "  modelFallback: true", "  fallbackChains:", ...chains];
}

/** One step: the chain every case but the two-refusal walk runs under. */
const ONE_STEP: readonly string[] = [`    ${STRONG}: [${WEAK}]`];

/** Two steps, each model keyed on its own: the host's own chain resolution keys a walk by the
 * model the session runs now (`resolveRetryFallbackChainKey`, `session/retry-fallback-chains.ts`
 * at the pinned tag), so the middle model needs a key of its own to be walked from. */
const TWO_STEPS: readonly string[] = [
  `    ${STRONG}: [${MIDDLE}, ${WEAK}]`,
  `    ${MIDDLE}: [${WEAK}]`,
];

/** How many requests the host sends the model a classifier refused before any output, before it
 * walks its own chain: the refused one and the `CLASSIFIER_REFUSAL_SAME_MODEL_RETRIES` it sends
 * again at once (two, `session/refusal-retries.ts` at the pinned tag). A refusal after streamed
 * text is not sent again. */
const REFUSED_SENDS = 3;

/** The models of the first `REFUSED_SENDS` requests a pre-output refusal of `model` takes. */
const refusedSends = (model: string): string[] => Array<string>(REFUSED_SENDS).fill(model);

/** The custom entry type an earlier build of this plugin wrote its cooldown record under, which
 * no case's transcript may hold. */
const EARLIER_RECORD = "legion-model-fallback";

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

/** One turn the gateway served: the model it was sent to, and its request's messages as JSON. Its
 * place in `served` is the order the turns arrived in, which is all a case reads of when they
 * came. */
interface Served {
  readonly model: string;
  readonly messages: string;
}

/** What a settled fallback pane left behind, beside every pane's own record. */
interface FallbackPane extends LegionPane {
  /** Every turn the gateway served, in order. */
  readonly served: readonly Served[];
  /** The model of every turn the gateway served, in order. */
  readonly models: () => string[];
  /** The records an earlier build of this plugin would have written into the transcript. */
  readonly records: () => Promise<unknown[]>;
  /** Each model each change of the session's model the transcript records set (`standin/...`),
   * in order. */
  readonly modelTimeline: () => Promise<string[]>;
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
  /** Resolves once the host has reported `count` changes of the session's model since the
   * gateway had served `afterTurns` turns, through the shared wait: a pane that never makes them
   * fails at the row's deadline, naming the changes it waited for. A change counts by how many
   * turns the gateway had served when the case read its frame, which can be past a request omp
   * printed the change before, since omp's frames and the gateway's requests reach the case on
   * two streams, so a case counts from a turn that a run's end, or the refusal itself, puts after
   * every change it must leave out. */
  readonly modelChanges: (afterTurns: number, count: number) => Promise<void>;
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
  readonly whileUp?: (life: IdleLife) => Promise<void>;
}): Promise<FallbackPane> {
  const { binary, nats } = setup();
  const served: Served[] = [];
  let workspace = "";
  /** How many turns the gateway had served when each `model_changed` frame arrived, and how many
   * runs have ended. */
  const modelChanged: number[] = [];
  let runsEnded = 0;
  const { whileUp } = options;

  /** The case's view of the life `rpc` belongs to. */
  const idleLife = (rpc: Rpc): IdleLife => {
    /** Resolves once `holds` does, through the shared wait, which ends at the row's deadline
     * naming `what`; rejects, with omp's stderr, once omp has closed its RPC stream. */
    const whileLive = async (what: string, holds: () => boolean): Promise<void> => {
      await Promise.race([until(what, holds), rpc.closed]);
    };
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
      modelChanges: (afterTurns, count) =>
        whileLive(
          `the host to report ${count} changes of the session's model once the gateway had served ${afterTurns} turns`,
          () => modelChanged.filter((turns) => turns >= afterTurns).length >= count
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
      providers: PROVIDERS,
      prepare: async (paths) => {
        workspace = paths.workspace;
      },
      onFrame: (frame) => {
        if ("type" in frame && frame.type === "model_changed") modelChanged.push(served.length);
        if ("type" in frame && frame.type === "agent_end") runsEnded += 1;
      },
      ...(whileUp === undefined
        ? {}
        : { whileUp: async (rpc: Rpc) => await whileUp(idleLife(rpc)) }),
      answer: (url, body) => {
        if (url.pathname !== "/anthropic/v1/messages") return undefined;
        const model = String(body.model ?? "");
        served.push({ model, messages: JSON.stringify(body.messages ?? null) });
        return options.answer(model, served.length, { path: url.pathname, body });
      },
    },
    cleanup
  );
  return {
    ...pane,
    served,
    models: () => served.map((turn) => turn.model),
    records: () => pane.transcriptEntries(EARLIER_RECORD),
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
  };
}

test.skipIf(skip)(
  "a refusal before any output is retried on the chain's next model, which is the host's own walk",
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
    // the stronger model again and then replayed it on the weaker one itself, which it may do
    // because nothing of it had been committed, rather than the plugin moving a later turn.
    expect(userText(pane.turns()[REFUSED_SENDS] as Request)).toContain("Start FALL-1.");
    // The host's walk is the session's one change of model, and the plugin wrote nothing of its
    // own: no record, and no return.
    expect(await pane.modelTimeline()).toEqual([STRONG, WEAK]);
    expect(await pane.records()).toEqual([]);
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "a refusal of the fallback model after the host's own walk steps down again to the next model of the chain",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const pane = await fallbackPane({
      chains: TWO_STEPS,
      prompt: ["Start FALL-1.", "Carry on."],
      answer: (_model, nth) => {
        // Refused before any output: the host sends the turn to the stronger model again, then
        // walks its own chain to the middle model and replays the turn there.
        if (nth <= REFUSED_SENDS) return refuses(`refusal_${nth}`);
        // The replay is refused after text, which the host leaves where it is: the plugin's own
        // step takes the session from the middle model to the weaker one.
        if (nth === REFUSED_SENDS + 1) return refuses("refusal_middle", { text: "Looking at it." });
        return replies([{ type: "text", text: "Done." }], `msg_${nth}`);
      },
    });

    // The refused turn's sends, the host's replay of it on the middle model, and the next
    // assignment's turn on the weaker model. The second step continued the host's own walk down
    // the middle model's list, so no request went back to the stronger model or the middle one.
    expect(pane.models()).toEqual([...refusedSends("strong-model"), "middle-model", "weak-model"]);
    expect(userText(pane.turns()[REFUSED_SENDS + 1] as Request)).toContain("Carry on.");
    expect(await pane.modelTimeline()).toEqual([STRONG, MIDDLE, WEAK]);
    expect(await pane.records()).toEqual([]);
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "a refusal after streamed text, which the host leaves where it is, sends the next turn to the chain's next model",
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
    // The refused turn was replayed by nobody — committed text makes it unsafe to replay, so the
    // host ends the run there — and the next request is the next assignment's, on the model the
    // plugin's own walk moved the session to.
    expect(userText(pane.turns()[1] as Request)).toContain("Carry on.");
    expect(await pane.records()).toEqual([]);
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "a refusal after streamed text that ends a turn waiting on a background job moves the session down before the job's result starts its run",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    /** The file whose existence ends the background job, which the case makes once the walk has
     * set the model, so the job's result cannot start its run before that. */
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
        // The walk is the one model change the host reports once the gateway had served the
        // refusal, the pane's third turn; a plugin that reads that end as a retry makes none, and
        // this wait then fails at the row's deadline, naming it.
        await life.modelChanges(3, 1);
        first = life.served.length;
        const runs = life.runs();
        await writeFile(path.join(life.workspace, release), "");
        await life.runAfter(runs);
      },
    });

    // The job's result starts its run on the model the plugin's own walk moved the session to:
    // the refused turn settled when it ended waiting on the job, since the host retries nothing
    // then.
    expect(pane.models()).toEqual(["strong-model", "strong-model", "strong-model", "weak-model"]);
    expect(pane.served[first]?.messages).toContain("released");
    expect(await pane.records()).toEqual([]);
  },
  COLD_PANE_GUARD_MS
);
