import { afterEach, expect, test } from "bun:test";
import { readdir, readFile, writeFile } from "node:fs/promises";
import * as path from "node:path";
import type { LegionOwed } from "@legion/contracts/legion-api";
import { PHASE_STALL_ENTRY } from "@legion/pi-shared/phase-stall";
import { DEFAULT_STALL_LIMITS } from "@legion/pi-shared/stall-limits";
import {
  type Block,
  type Cleanup,
  call,
  type LegionPane,
  messageStream,
  type OmpNatsRun,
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
import { observeAction } from "@legion/test-fixtures/action-observation";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { settled, until } from "@legion/test-fixtures/wait";
import { ACTIVITY_ROUTE, wakeReportsAfter } from "../test/activity-wakes";
import { TYPED_ANSWER_ROUTE, TYPED_LINE_ROUTE, type TypedLine } from "../test/typed-input";

// The model fallback on the real Oh My Pi (src/model-fallback.ts): only the real binary shows
// which model each request went to across a provider's refusal. Oh My Pi's router (LINUX-2309's
// member) chooses the route of each run and keeps every cooldown: a refusal it reads it sends again
// and serves on the chain's next route itself, and a refusal after streamed text, which it leaves
// where it is, the plugin records with it (`ctx.models.recordFailure`), so the router passes over
// that route at its next choice. The plugin sets no model and keeps no deadline, so the session's
// requested model, the one its `model_change` entries record, never moves; each case reads which
// failures the plugin recorded from the router's own `model-cooldown` entries.
// LEGION_TEST_OMP names the binary: the fork pin in the repository's .omp-pin, which ci.yaml's
// test-x86_64 leg installs; on the devbox, `mise where <pin>`/bin/omp. LEGION_TEST_NATS_URL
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
 * (`packages/ai/src/providers/openai-completions.ts:3049-3050` at the pinned tag), a content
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

/** The end (epoch ms) of each cooldown of `route` the router recorded among `entries`, in order:
 * its `COOLDOWN_ENTRY` entries' `untilMs`. */
function cooldownEndsIn(entries: readonly unknown[], route: string): number[] {
  return transcriptRecordsIn(entries, COOLDOWN_ENTRY).flatMap(({ data }) =>
    typeof data === "object" &&
    data !== null &&
    "route" in data &&
    data.route === route &&
    "untilMs" in data &&
    typeof data.untilMs === "number"
      ? [data.untilMs]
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
// Every step runs, the last registered first, whichever step failed before it: the barrier's
// teardown (`startBarrier`) throws a failure of its release, and the steps after it kill the real
// Oh My Pi, stop the stand-in and remove the pane's files. The failures are thrown once every step
// has run: one as it is, several together.
afterEach(async () => {
  const failures: unknown[] = [];
  for (const step of cleanup.splice(0).reverse()) {
    try {
      await step();
    } catch (error) {
      failures.push(error);
    }
  }
  if (failures.length === 1) throw failures[0];
  if (failures.length > 1) {
    throw new AggregateError(failures, `${failures.length} cleanup steps failed`);
  }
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

/** One turn the gateway served: the model it was sent to, and its request's messages as JSON. Its
 * place in `served` is the order the turns arrived in, which is all a case reads of when they
 * came. */
interface Served {
  readonly model: string;
  readonly messages: string;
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

/** What a case's `answer` can read of its pane while the pane runs. */
interface RunningPane {
  /** Every turn the gateway served so far, in order, the one being answered last. */
  readonly served: readonly Served[];
  /** The session's working directory, where its shell commands run. */
  readonly workspace: string;
  /** The end (epoch ms) of each cooldown of `route` the router has recorded so far, in order, read
   * from the transcript as the host writes it (`cooldownEndsIn`). */
  readonly cooldownEnds: (route: string) => Promise<number[]>;
  /** Types `line` into the session as pi-envoy types a person's Send (`test/typed-input.ts`), and
   * resolves with the host's answer (`UserInputResult`) once the host has run it, through the
   * shared wait. `signal` stops that wait at teardown. Only a pane started with `typed` loads the
   * extension that types it; in any other pane it rejects at once. */
  readonly type: (line: string, signal: AbortSignal) => Promise<Record<string, unknown>>;
}

/** `POST /legion/v1/claims/owed`: what a phase worker's claim owes, which its phase reminder asks
 * the daemon as each reminder is due (`owedCheck` in pi-shared's phase-reminder.ts). */
const OWED_ROUTE = "/legion/v1/claims/owed";

/** The stand-in daemon's name for what an implementer's claim owes: its phase, as the daemon
 * names it while FALL-2 stands in implementing (`owedBy`, packages/daemon/internal/api/owed.go),
 * which the reminder that answer earns quotes. */
const OWED_WORK = "the implementing phase of FALL-2";

/** The extension a `typed` pane loads, which types a line as pi-envoy types a person's Send. */
const TYPED_INPUT_EXTENSION = path.resolve(import.meta.dir, "../test/typed-input.ts");

/** The tag the typed line carries, where pi-envoy puts the Dispatch message's id. */
const TYPED_TAG = "switch-message-1";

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
 * Runs one Legion pane on the real Oh My Pi (`runLegionPane`) under the chain overlay, its gateway
 * answering each turn from `answer`, until every assignment's run has settled. Its claim, which is
 * all the model fallback gates on, is a root architect's unless `role` names an implementer's. A
 * root architect is the one role the phase reminder leaves alone, so nothing but the case's own
 * assignments starts a turn. An implementer's phase reminder runs, and the stand-in daemon answers
 * its every read that the claim owes its phase (`OWED_WORK`). `whileUp` runs in the first life once
 * those runs have settled, before it ends.
 */
async function fallbackPane(
  run: OmpNatsRun,
  options: {
    readonly prompt: readonly string[];
    /** Answers the turn the gateway was sent: `model` is the request's own model id, `nth` counts
     * the turns of the whole pane from 1, and `running` is what the case can read of the pane while
     * it runs. */
    readonly answer: (
      model: string,
      nth: number,
      request: Request,
      running: RunningPane
    ) => Response;
    /** The claim's role: the root architect of FALL-1 by default, or the implementer of FALL-2, an
     * issue of the FALL-1 tree, whose pane carries the project token the daemon puts on every pane
     * (`LEGION_PROJECT`), which its activity report names (`sessionActivityRequest`). */
    readonly role?: "architect" | "implementer";
    /** The `fallbackChains` lines of the pane's overlay; `ONE_STEP` by default. */
    readonly chains?: readonly string[];
    /** The providers of the pane's profile; `PROVIDERS` by default. */
    readonly providers?: readonly StandinProvider[];
    /** Words on omp's command line in the pane's first life (`LegionPaneOptions.args`). */
    readonly args?: readonly string[];
    /** Loads the extension that types a line as a person's Send (`RunningPane.type`). */
    readonly typed?: boolean;
    readonly whileUp?: (life: IdleLife) => Promise<void>;
  }
): Promise<FallbackPane> {
  const { binary, nats } = run;
  const served: Served[] = [];
  const outcomes: Record<string, unknown>[] = [];
  const promptResults: PromptResult[] = [];
  let workspace = "";
  /** How many runs have ended. */
  let runsEnded = 0;
  const role = options.role ?? "architect";
  /** Every entry of the pane's transcripts so far, which sit beside its workspace (`ompRoot` in
   * the harness). */
  const liveTranscript = (): Promise<unknown[]> =>
    transcriptsUnder(path.join(path.dirname(workspace), "sessions"));
  const { whileUp } = options;
  /** The line the case types (`RunningPane.type`), which answers the typed-input extension's held
   * read, and the host's answer to it, which the extension posts. */
  const typedLine = Promise.withResolvers<TypedLine | undefined>();
  const typedAnswer = Promise.withResolvers<Record<string, unknown>>();
  // The extension can fail before the cooldown ends and `type` starts awaiting its answer.
  typedAnswer.promise.catch(() => undefined);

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
          async () => pluginFailures(await liveTranscript()).length >= count
        ),
    };
  };

  const pane = await runLegionPane(
    binary,
    [],
    {
      name: "fallback",
      role,
      tree: "FALL-1",
      issue: role === "architect" ? "FALL-1" : "FALL-2",
      nats,
      prompt: options.prompt,
      config: overlay(options.chains ?? ONE_STEP),
      providers: options.providers ?? PROVIDERS,
      ...(role === "architect" ? {} : { env: { LEGION_PROJECT: "fallback" } }),
      ...(options.args === undefined ? {} : { args: options.args }),
      ...(options.typed === true
        ? // The extension's read is held until the case types its line, longer than the
          // stand-in's default 10 s idle bound may allow on a slow start.
          { extensions: [TYPED_INPUT_EXTENSION], standinIdleTimeout: 0 }
        : {}),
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
        // What the claim owes, which an implementer's phase reminder asks as each reminder is
        // due: its phase. An architect's reminder asks nothing (`owedCheck`).
        if (url.pathname === OWED_ROUTE) {
          return Response.json({ owes: true, work: OWED_WORK } satisfies LegionOwed);
        }
        // The session's report of what it is doing, acknowledged as the daemon acknowledges it
        // (`acknowledge` in pi-shared's daemon-client.ts): a refused report would clear the
        // plugin's last report and have its interval send the same report again.
        if (url.pathname === ACTIVITY_ROUTE) return new Response(null, { status: 204 });
        // The extension's held read is released by the case's line, or by the pane's finally
        // before shared cleanup starts, even if this request arrived late.
        if (url.pathname === TYPED_LINE_ROUTE) {
          return typedLine.promise.then((typed) =>
            typed === undefined ? new Response(null, { status: 204 }) : Response.json(typed)
          );
        }
        // The extension's post of the host's answer, or of the failure that stopped its input.
        if (url.pathname === TYPED_ANSWER_ROUTE) {
          if (typeof body.error === "string") {
            typedAnswer.reject(new Error(`the typed input failed: ${body.error}`));
          } else {
            typedAnswer.resolve(body);
          }
          return new Response(null, { status: 204 });
        }
        // A turn of the pane: Anthropic Messages, or OpenAI Chat Completions for a provider of
        // the OpenAI API (`StandinProvider.api`).
        const { pathname } = url;
        if (pathname !== "/anthropic/v1/messages" && pathname !== "/openai/chat/completions") {
          return undefined;
        }
        const model = String(body.model ?? "");
        served.push({ model, messages: JSON.stringify(body.messages ?? null) });
        return options.answer(
          model,
          served.length,
          { path: url.pathname, body },
          {
            served,
            workspace,
            cooldownEnds: async (route) => cooldownEndsIn(await liveTranscript(), route),
            type: async (line, signal) => {
              if (options.typed !== true) {
                throw new Error("the pane loads no typed-input extension: start it with `typed`");
              }
              signal.throwIfAborted();
              const cancelled = Promise.withResolvers<never>();
              const cancel = (): void => cancelled.reject(signal.reason);
              signal.addEventListener("abort", cancel, { once: true });
              try {
                typedLine.resolve({ line, tag: TYPED_TAG });
                return await settled(
                  "the host's answer to the typed line",
                  Promise.race([typedAnswer.promise, cancelled.promise])
                );
              } finally {
                signal.removeEventListener("abort", cancel);
              }
            },
          }
        );
      },
    },
    cleanup
  ).finally(() => typedLine.resolve(undefined));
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
    cooldownEnds: async (route) => cooldownEndsIn(await pane.transcript(), route),
  };
}

/** This file as a timing driver names its rows, from the repository's root. Each case hands
 * `observeAction` its own title, the full name the driver selects it by, and asserts on what the
 * action returned once the action's time is recorded. */
const THIS_FILE = "packages/pi-legion/extensions/legion-model-fallback-omp.test.ts";

/**
 * One read of a settled pane's transcript (`FallbackPane`'s `failures`, `modelTimeline` and
 * `records`): what it gave, or the error it threw. A transcript the host left a defect in throws
 * (`LegionPane.transcript`), and a case names that defect where it reads the transcript, after
 * what it asserts before that read, so the error is part of what the pane left rather than an end
 * of the action.
 */
type TranscriptRead<T> = { readonly value: T } | { readonly error: unknown };

/** Reads `read` to its outcome, its value or the error it threw, and throws nothing itself. */
function transcriptRead<T>(read: Promise<T>): Promise<TranscriptRead<T>> {
  return read.then(
    (value) => ({ value }),
    (error: unknown) => ({ error })
  );
}

/** What `read` gave; the error it threw is thrown here, where the case reads it. */
function readValue<T>(read: TranscriptRead<T>): T {
  if ("error" in read) throw read.error;
  return read.value;
}

/** What a case that reads its pane's turns took of the settled pane, each part read once the
 * pane settled, in the order the case reads it: what the case asserts on, and all it asserts on. */
interface SettledTurns {
  /** The model of every turn the gateway served, in order (`FallbackPane.models`). */
  readonly models: readonly string[];
  /** The Messages requests that were turns of the conversation, in order (`LegionPane.turns`). */
  readonly turns: readonly Request[];
  /** The routes the plugin recorded a failure of with Oh My Pi (`FallbackPane.failures`). */
  readonly failures: TranscriptRead<readonly string[]>;
  /** The session's requested model at each `model_change` (`FallbackPane.modelTimeline`). */
  readonly modelTimeline: TranscriptRead<readonly string[]>;
  /** The records an earlier build of this plugin would have written (`FallbackPane.records`). */
  readonly records: TranscriptRead<readonly unknown[]>;
}

/** What a case that reads the messages of the turns the gateway served took of the settled pane,
 * each part read once the pane settled, in the order the case reads it: what the case asserts on,
 * and all it asserts on. */
interface SettledServed {
  /** The model of every turn the gateway served, in order (`FallbackPane.models`). */
  readonly models: readonly string[];
  /** Every turn the gateway served, in order (`FallbackPane.served`). */
  readonly served: readonly Served[];
  /** The routes the plugin recorded a failure of with Oh My Pi (`FallbackPane.failures`). */
  readonly failures: TranscriptRead<readonly string[]>;
  /** The records an earlier build of this plugin would have written (`FallbackPane.records`). */
  readonly records: TranscriptRead<readonly unknown[]>;
}

/** What the case whose refused turn ends waiting on a background job took of its pane. */
interface SettledJob extends SettledServed {
  /** How many turns the gateway had served once the plugin had recorded the refusal, read in the
   * pane's first life (`whileUp`): the place in `served` of the turn the job's result started. */
  readonly first: number;
}

/**
 * The whole action of the case below: runs its pane, whose gateway refuses the first
 * `REFUSED_SENDS` turns before any output and answers the next, until its assignment's run has
 * settled, then reads the models served, the turns, the session's model timeline, the failures the
 * plugin recorded and the earlier build's records. It asserts nothing.
 */
async function observePreOutputRefusal(run: OmpNatsRun): Promise<SettledTurns> {
  const pane = await fallbackPane(run, {
    prompt: ["Start FALL-1."],
    answer: (_model, nth) =>
      nth <= REFUSED_SENDS
        ? refuses(`refusal_${nth}`)
        : replies([{ type: "text", text: "Done." }], `msg_${nth}`),
  });
  return {
    models: pane.models(),
    turns: pane.turns(),
    modelTimeline: await transcriptRead(pane.modelTimeline()),
    failures: await transcriptRead(pane.failures()),
    records: await transcriptRead(pane.records()),
  };
}

test.skipIf(skip)(
  "a refusal before any output is Oh My Pi's own: it serves the turn again on the chain's next model, and the plugin records nothing",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const { models, turns, modelTimeline, failures, records } = await observeAction(
      {
        file: THIS_FILE,
        name: "a refusal before any output is Oh My Pi's own: it serves the turn again on the chain's next model, and the plugin records nothing",
      },
      () => observePreOutputRefusal(run)
    );

    expect(models).toEqual([...refusedSends("strong-model"), "weak-model"]);
    // One assignment, and every request of it the same turn: the host sent the refused turn to
    // the stronger model again and then served it on the weaker one itself, which it may do
    // because nothing of it had been committed.
    expect(userText(turns[REFUSED_SENDS] as Request)).toContain("Start FALL-1.");
    // The router's route is no change of the session's model, and the plugin recorded nothing
    // and wrote nothing of its own.
    expect(readValue(modelTimeline)).toEqual([STRONG]);
    expect(readValue(failures)).toEqual([]);
    expect(readValue(records)).toEqual([]);
  },
  COLD_PANE_GUARD_MS
);

/**
 * The whole action of the case below: runs its pane under the two-step chain, whose gateway
 * refuses the stronger model before any output and the middle one after text, until both
 * assignments' runs have settled, then reads the models served, the turns, the failures the plugin
 * recorded, the session's model timeline and the earlier build's records. It asserts nothing.
 */
async function observeFallbackRouteRefusal(run: OmpNatsRun): Promise<SettledTurns> {
  const pane = await fallbackPane(run, {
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
  return {
    models: pane.models(),
    turns: pane.turns(),
    failures: await transcriptRead(pane.failures()),
    modelTimeline: await transcriptRead(pane.modelTimeline()),
    records: await transcriptRead(pane.records()),
  };
}

test.skipIf(skip)(
  "a refusal of the fallback route after Oh My Pi's own walk is recorded with Oh My Pi, and the next assignment goes to the one route that is not cooling",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const { models, turns, failures, modelTimeline, records } = await observeAction(
      {
        file: THIS_FILE,
        name: "a refusal of the fallback route after Oh My Pi's own walk is recorded with Oh My Pi, and the next assignment goes to the one route that is not cooling",
      },
      () => observeFallbackRouteRefusal(run)
    );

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
    expect(userText(turns.at(-1) as Request)).toContain("Carry on.");
    expect(readValue(failures)).toEqual([MIDDLE]);
    expect(readValue(modelTimeline)).toEqual([STRONG]);
    expect(readValue(records)).toEqual([]);
  },
  COLD_PANE_GUARD_MS
);

/**
 * The whole action of the case below: runs its pane, whose gateway refuses the first turn after
 * text and answers the rest, until both assignments' runs have settled, then reads the models
 * served, the turns, the failures the plugin recorded, the session's model timeline and the
 * earlier build's records. It asserts nothing.
 */
async function observeStreamedRefusal(run: OmpNatsRun): Promise<SettledTurns> {
  const pane = await fallbackPane(run, {
    prompt: ["Start FALL-1.", "Carry on."],
    answer: (_model, nth) =>
      nth === 1
        ? refuses("refusal_1", { text: "Looking at it." })
        : replies([{ type: "text", text: "Done." }], `msg_${nth}`),
  });
  return {
    models: pane.models(),
    turns: pane.turns(),
    failures: await transcriptRead(pane.failures()),
    modelTimeline: await transcriptRead(pane.modelTimeline()),
    records: await transcriptRead(pane.records()),
  };
}

test.skipIf(skip)(
  "a refusal after streamed text, which the host leaves where it is, is recorded with Oh My Pi, and the next turn goes to the chain's next model",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const { models, turns, failures, modelTimeline, records } = await observeAction(
      {
        file: THIS_FILE,
        name: "a refusal after streamed text, which the host leaves where it is, is recorded with Oh My Pi, and the next turn goes to the chain's next model",
      },
      () => observeStreamedRefusal(run)
    );

    expect(models).toEqual(["strong-model", "weak-model"]);
    // The refused turn was sent again by nobody — committed text makes it unsafe to replay, so
    // the host ends the run there — and the next request is the next assignment's, on the route
    // the router chose with the stronger model cooling.
    expect(userText(turns[1] as Request)).toContain("Carry on.");
    expect(readValue(failures)).toEqual([STRONG]);
    expect(readValue(modelTimeline)).toEqual([STRONG]);
    expect(readValue(records)).toEqual([]);
  },
  COLD_PANE_GUARD_MS
);

/**
 * The whole action of the case below: runs its pane, whose second assignment starts a background
 * job and whose next turn is refused after text, and in the pane's first life prompts that
 * assignment, waits for the plugin to record the refusal, reads how many turns the gateway has
 * served, ends the job and waits for the run its result starts to end; then reads the models
 * served, the turns served, the failures the plugin recorded and the earlier build's records. It
 * asserts nothing.
 */
async function observeRefusalBeforeJobResult(run: OmpNatsRun): Promise<SettledJob> {
  /** The file whose existence ends the background job, which the case makes once the plugin has
   * recorded the refusal, so the job's result cannot start its run before that. */
  const release = ".release-job";
  let first = 0;
  const pane = await fallbackPane(run, {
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
  return {
    first,
    models: pane.models(),
    served: [...pane.served],
    failures: await transcriptRead(pane.failures()),
    records: await transcriptRead(pane.records()),
  };
}

test.skipIf(skip)(
  "a refusal after streamed text that ends a turn waiting on a background job is recorded before the job's result starts its run, which goes to the chain's next model",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const { first, models, served, failures, records } = await observeAction(
      {
        file: THIS_FILE,
        name: "a refusal after streamed text that ends a turn waiting on a background job is recorded before the job's result starts its run, which goes to the chain's next model",
      },
      () => observeRefusalBeforeJobResult(run)
    );

    // The job's result starts its run on the route the router chose with the stronger model
    // cooling: the refused turn settled when it ended waiting on the job, since the host sends
    // nothing again then.
    expect(models).toEqual(["strong-model", "strong-model", "strong-model", "weak-model"]);
    expect(served[first]?.messages).toContain("released");
    expect(readValue(failures)).toEqual([STRONG]);
    expect(readValue(records)).toEqual([]);
  },
  COLD_PANE_GUARD_MS
);

/**
 * The whole action of the case below: runs its pane on the routed model, whose gateway ends that
 * model's turns with a content filter after text and answers the rest, until both assignments'
 * runs have settled, then reads the models served, the turns served, the failures the plugin
 * recorded and the earlier build's records. It asserts nothing.
 */
async function observeUpstreamRouteRefusal(run: OmpNatsRun): Promise<SettledServed> {
  const pane = await fallbackPane(run, {
    providers: ROUTED_PROVIDERS,
    args: ["--model", ROUTED],
    chains: ROUTED_STEP,
    prompt: ["Start FALL-1.", "Carry on."],
    answer: (model, nth) =>
      model === "strong-model"
        ? filteredChat(`chatcmpl_${nth}`, "Looking at it.")
        : replies([{ type: "text", text: "Done." }], `msg_${nth}`),
  });
  return {
    models: pane.models(),
    served: [...pane.served],
    failures: await transcriptRead(pane.failures()),
    records: await transcriptRead(pane.records()),
  };
}

// Sol's blocking finding on cybermonklabs/legion#6963 at caa2282a
// (dispatch://LINUX-2309/comment/3905b34d-00b5-4fe0-80fe-7972e8144ff5): the plugin must record the
// whole route of the run that produced the refused reply, its `@upstream` included, or the route
// that refused stays open and serves the next assignment again.
test.skipIf(skip)(
  "a refusal after streamed text on an @upstream route is recorded against that whole route, and the next assignment goes to the chain's next model",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const { models, served, failures, records } = await observeAction(
      {
        file: THIS_FILE,
        name: "a refusal after streamed text on an @upstream route is recorded against that whole route, and the next assignment goes to the chain's next model",
      },
      () => observeUpstreamRouteRefusal(run)
    );

    // The first assignment on the routed model, refused after text; the second on the chain's
    // next model, since the routed route cools from the plugin's record.
    expect(models).toEqual(["strong-model", "weak-model"]);
    expect(served[1]?.messages).toContain("Carry on.");
    expect(readValue(failures)).toEqual([ROUTED]);
    expect(readValue(records)).toEqual([]);
  },
  COLD_PANE_GUARD_MS
);

/** How long the stronger model's overload asks the session to wait: the cooldown the router
 * records for that model when it serves the turn on the weaker one. The rows below wait it out
 * (`startBarrier`), so it is short; it must still outlast the time from the overload to the
 * weaker model's first request, which came 50 to 130 ms after the overload in a loaded pod
 * (2026-12-12), or the router could serve that request on the stronger model again and no
 * fallback run would start. One second is more than seven times that. */
const OVERLOAD_COOLDOWN_MS = 1_000;

/** The file in the session's working directory that the weaker model's one tool call waits on.
 * The case makes it only once the router's recorded cooldown of the stronger model is over, so
 * the turn boundary that call's result reaches is the first one at which the router would choose
 * the stronger model again. */
const COOLDOWN_OVER = ".cooldown-over";

/** What the barrier's release found: the end of the stronger model's cooldown it waited out, and
 * how many turns the gateway had served when it made `COOLDOWN_OVER`. */
interface Barrier {
  readonly cooledUntil: number;
  readonly served: number;
}

/** How a task the case started ended: its value, or the error it failed with. */
type Outcome<T> =
  | { readonly ok: true; readonly value: T }
  | { readonly ok: false; readonly error: unknown };

/**
 * Starts the row's barrier at the weaker model's first turn and owns it to the end of the row. The
 * release waits, through the shared wait, for the router's cooldown of the stronger model in the
 * transcript and for that cooldown's end, runs `beforeRelease` when the case gives one, then makes
 * `COOLDOWN_OVER` in the session's working directory. Failure releases the tool too, so the pane
 * can settle and the case can read the failure without waiting for its deadline. Its outcome is
 * read at once, so its failure is never a detached rejection. Its teardown is registered after
 * the pane's own, so it runs first (`cleanup` runs the last step registered first): it stops the
 * release's waits, and `beforeRelease` with the signal it was given, and joins the release before
 * the pane's files are removed. It throws a failure of the release that its own stop did not cause.
 */
function startBarrier(
  running: RunningPane,
  beforeRelease?: (signal: AbortSignal) => Promise<void>
): Promise<Outcome<Barrier>> {
  const stopped = new Error("the row ended before the barrier came down");
  const stop = new AbortController();
  const live = (): void => {
    if (stop.signal.aborted) throw stopped;
  };
  const file = path.join(running.workspace, COOLDOWN_OVER);
  const outcome = (async (): Promise<Barrier> => {
    try {
      const cooledUntil = await until(
        "the router to record the stronger model's cooldown",
        async () => {
          live();
          return (await running.cooldownEnds(STRONG))[0];
        }
      );
      await until("the stronger model's recorded cooldown to end", () => {
        live();
        return Date.now() > cooledUntil;
      });
      live();
      if (beforeRelease !== undefined) await beforeRelease(stop.signal);
      live();
      return { cooledUntil, served: running.served.length };
    } finally {
      await writeFile(file, "");
    }
  })().then(
    (value): Outcome<Barrier> => ({ ok: true, value }),
    (error: unknown): Outcome<Barrier> => ({ ok: false, error })
  );
  cleanup.push(async () => {
    stop.abort(stopped);
    const ended = await outcome;
    if (!ended.ok && ended.error !== stopped) throw ended.error;
  });
  return outcome;
}

/** What the weaker model says beside its tool call: the words a settle of the fallback run's end
 * would write into the phase reminder's record as the worker's last message. */
const FALLBACK_WORDS = "Carrying on with the task on the weaker model.";

/** The weaker model's first turn: its words and one tool call, which runs until the barrier comes
 * down (`COOLDOWN_OVER`). */
function fallbackStep(nth: number): Response {
  return replies(
    [
      { type: "text", text: FALLBACK_WORDS },
      call("bash", {
        command: `until [ -e ${COOLDOWN_OVER} ]; do sleep 0.2; done; echo fallback-step-1`,
      }),
    ],
    `msg_${nth}`
  );
}

/** `request`, the first after the barrier, goes on with the same task: it carries `prompt` once
 * and the result of the weaker model's one tool call once, and that result names its step once. */
function expectSameTask(request: Request, prompt: string): void {
  expect(userText(request).split(prompt).length - 1).toBe(1);
  const results = toolResultsIn(request);
  expect(results.map((result) => /fallback-step-\d+/.exec(result.text)?.[0])).toEqual([
    "fallback-step-1",
  ]);
  expect(results.map((result) => result.text.split("fallback-step-").length - 1)).toEqual([1]);
}

/** What the session's own model answers each turn it serves after the overload. */
const OWN_WORDS = "Done on the strong model.";

/** The stand-in gateway's Anthropic Messages route, which every turn of these panes goes to. */
const MESSAGES = "/anthropic/v1/messages";

/** The reminder count and the worker's last message each phase reminder record holds
 * (`PhaseStallEntry`), in order. */
function reminderRecords(entries: readonly unknown[]): Record<string, unknown>[] {
  return entries.map((entry) => {
    const data: Record<string, unknown> =
      typeof entry === "object" && entry !== null ? { ...entry } : {};
    return { count: data.count, lastMessage: data.lastMessage };
  });
}

/** What the case of the return at a turn took of its settled pane, each part read once the pane
 * settled, in the order the case reads it: what the case asserts on, and all it asserts on. Its
 * `requests` and `turns` are the stand-in's, copied then, which the case reads the order of the
 * pane's requests and its wake reports from (`wakeReportsAfter`). */
interface SettledReturn extends Pick<LegionPane, "requests" | "turns"> {
  /** The model of every turn the gateway served, in order (`FallbackPane.models`). */
  readonly models: readonly string[];
  /** The barrier's outcome (`startBarrier`), or none where the weaker model served no turn. */
  readonly outcome: Outcome<Barrier> | undefined;
  /** The end of each cooldown of the stronger model the router recorded, in order
   * (`FallbackPane.cooldownEnds`). */
  readonly cooldownEnds: TranscriptRead<readonly number[]>;
  /** The session's requested model at each `model_change` (`FallbackPane.modelTimeline`). */
  readonly modelTimeline: TranscriptRead<readonly string[]>;
  /** The routes the plugin recorded a failure of with Oh My Pi (`FallbackPane.failures`). */
  readonly failures: TranscriptRead<readonly string[]>;
  /** The records an earlier build of this plugin would have written (`FallbackPane.records`). */
  readonly records: TranscriptRead<readonly unknown[]>;
  /** The transcript's phase reminder records (`PHASE_STALL_ENTRY`), in order. */
  readonly phaseEntries: TranscriptRead<readonly unknown[]>;
  /** Every `prompt_result` frame omp printed, in order (`FallbackPane.promptResults`). */
  readonly promptResults: readonly PromptResult[];
  /** The body of every turn-outcome report the pane sent, in order (`FallbackPane.outcomes`). */
  readonly outcomes: readonly Record<string, unknown>[];
}

/**
 * The whole action of the case below: runs its implementer pane, whose gateway overloads the
 * session's own model once and has the weaker model's first turn call one tool that waits on the
 * barrier (`startBarrier`), until its assignment's run has settled, then reads the models served,
 * the barrier's outcome, the router's cooldowns of the stronger model, the turns, the session's
 * model timeline, the failures the plugin recorded, the earlier build's records, every request the
 * stand-in served, the phase reminder's records, the prompt's results and the turn-outcome
 * reports. It asserts nothing: the barrier's failure is part of its outcome, which the case reads.
 */
async function observeReturnToOwnModel(run: OmpNatsRun): Promise<SettledReturn> {
  let overloads = 0;
  /** The barrier's outcome (`startBarrier`), started at the weaker model's first turn. */
  let release: Promise<Outcome<Barrier>> | undefined;
  const pane = await fallbackPane(run, {
    role: "implementer",
    prompt: ["Start FALL-2."],
    answer: (model, nth, _request, running) => {
      // The session's own model: overloaded once, which moves the task to the weaker model,
      // and answering every turn after that.
      if (model === "strong-model") {
        if (overloads === 0) {
          overloads += 1;
          return overloaded(OVERLOAD_COOLDOWN_MS);
        }
        return replies([{ type: "text", text: OWN_WORDS }], `msg_${nth}`);
      }
      // The weaker model's every turn after its first answers with text, so a build that never
      // returns ends the task's run on the weaker model one turn after the barrier.
      if (release !== undefined) {
        return replies([{ type: "text", text: "Done on the weak model." }], `msg_${nth}`);
      }
      release = startBarrier(running);
      return fallbackStep(nth);
    },
  });
  const turns = pane.turns();
  return {
    models: pane.models(),
    outcome: await release,
    cooldownEnds: await transcriptRead(pane.cooldownEnds(STRONG)),
    turns: () => turns,
    modelTimeline: await transcriptRead(pane.modelTimeline()),
    failures: await transcriptRead(pane.failures()),
    records: await transcriptRead(pane.records()),
    requests: [...pane.requests],
    phaseEntries: await transcriptRead(pane.transcriptEntries(PHASE_STALL_ENTRY)),
    promptResults: [...pane.promptResults],
    outcomes: [...pane.outcomes],
  };
}

/** The barrier once its release has come down (`startBarrier`): fails the row, naming why, when
 * the weaker model served no first turn to start it, and with the release's own failure. */
async function released(
  release: Outcome<Barrier> | Promise<Outcome<Barrier>> | undefined
): Promise<Barrier> {
  if (release === undefined) {
    throw new Error("the weaker model served no first turn, so no barrier started");
  }
  const outcome = await release;
  if (!outcome.ok) throw outcome.error;
  return outcome.value;
}

// The return at a turn: Oh My Pi's router chooses the route of a run once, so a session that fell
// back to the chain's next model stayed on it for the rest of that run, which is the rest of a
// Legion task. The pinned build ends a fallback run at its next turn's request once its router
// would choose the session's own model again, and goes on with the task in a new run on that
// model (`#returnToRequestedModel`, `session/agent-session.ts`). The host ends the fallback run as
// one it goes on from (`willContinue`) and runs no `session_stop` pass for it
// (`#settleContinuingAgentEnd`), so the plugin reads the handoff as a turn that goes on: it
// records no refusal, settles no phase reminder there, and the prompt's result, which ends the
// daemon's task, comes once the session's own model has answered. The pane is an implementer's,
// whose phase reminder the plugin settles at each turn end it settles, and the stand-in daemon
// answers that its claim owes its phase, so a settle at the handoff would show in the reminder.
test.skipIf(skip)(
  "a fallback run hands the task back to the session's own model at the first turn after that model's cooldown ends, with no new prompt, and the plugin reads the handoff as a turn that goes on, settling no phase reminder there",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const settled = await observeAction(
      {
        file: THIS_FILE,
        name: "a fallback run hands the task back to the session's own model at the first turn after that model's cooldown ends, with no new prompt, and the plugin reads the handoff as a turn that goes on, settling no phase reminder there",
      },
      () => observeReturnToOwnModel(run)
    );

    const { models } = settled;
    const barrier = await released(settled.outcome);
    // The barrier came down while the weaker model's one turn held its call: the overloaded
    // request and that turn were all the gateway had served.
    expect(barrier.served).toBe(2);
    // The overloaded request, the weaker model's one turn, the session's own model at the very
    // next request, the first after the cooldown's end, in the one task the one prompt started,
    // and the session's own model again for the phase reminder its answer earned (below). Red on
    // a build that never returns: the request after the barrier goes to the weaker model.
    expect(models).toEqual(["strong-model", "weak-model", "strong-model", "strong-model"]);
    // The router cooled the stronger model once, for the overload's wait, and that is the
    // cooldown the barrier waited out.
    expect(readValue(settled.cooldownEnds)).toEqual([barrier.cooledUntil]);
    const turns = settled.turns();
    expectSameTask(turns[2] as Request, "Start FALL-2.");
    // The return is no change of the session's model, and the plugin recorded nothing of it.
    expect(readValue(settled.modelTimeline)).toEqual([STRONG]);
    expect(readValue(settled.failures)).toEqual([]);
    expect(readValue(settled.records)).toEqual([]);
    // No phase reminder settled at the handoff. The plugin settles an implementer's reminder at
    // each turn end it settles (`endTurn` in `extensions/legion.ts`), and that settle asks the
    // daemon what the claim owes, which the stand-in answers is its phase: the one read came after
    // the session's own model answered, before the turn of the reminder it earned.
    expect(
      settled.requests.flatMap((request) =>
        request.path === OWED_ROUTE ? ["owed"] : request.path === MESSAGES ? ["turn"] : []
      )
    ).toEqual(["turn", "turn", "turn", "owed", "turn"]);
    // That reminder is the one the session was sent, after its own model's answer and not at the
    // handoff: the last turn is the only one that carries it.
    expect(turns.map((turn) => userText(turn).includes(OWED_WORK))).toEqual([
      false,
      false,
      false,
      true,
    ]);
    // The reminder's record changed only at that answer's end: it took the session's own model's
    // words, then counted the reminder, and never held the weaker model's words, which a settle of
    // the fallback run's end writes into it.
    expect(reminderRecords(readValue(settled.phaseEntries))).toEqual([
      { count: 0, lastMessage: OWN_WORDS },
      { count: 1, lastMessage: OWN_WORDS },
    ]);
    // And its wake: no activity report from the overloaded request to the return names one, and
    // the reports after the reminder's turn name the one wake that turn's settle armed, the next
    // reminder's (`reminderMs`).
    expect(wakeReportsAfter(settled, 1, 3).filter((wake) => wake !== null)).toEqual([]);
    const wakes = wakeReportsAfter(settled, 4).filter((wake) => wake !== null);
    expect(wakes).toHaveLength(1);
    expect(wakes[0]).toBeLessThanOrEqual(DEFAULT_STALL_LIMITS.reminderMs);
    expect(wakes[0]).toBeGreaterThan(DEFAULT_STALL_LIMITS.reminderMs - 60_000);
    // The daemon's task stays with the session: the prompt's one result comes after the last
    // turn, and the pane reported three turn ends, each clean and the prompt's own: the fallback
    // run's end, which answered and which the host goes on from, the end of the session's own
    // model's answer, which the reminder continues, and the end of the reminder's turn
    // (`src/turn-outcome.ts`). Red where the handoff's end reads as settled: the run on the
    // session's own model is then no prompt's, and its report says `unprompted`.
    expect(settled.promptResults).toEqual([{ status: "completed", afterTurns: models.length }]);
    expect(
      settled.outcomes.map((report) => ({
        sequence: report.sequence,
        outcome: report.outcome,
        unprompted: report.unprompted,
      }))
    ).toEqual([
      { sequence: 1, outcome: "clean", unprompted: undefined },
      { sequence: 2, outcome: "clean", unprompted: undefined },
      { sequence: 3, outcome: "clean", unprompted: undefined },
    ]);
  },
  COLD_PANE_GUARD_MS
);

/** The models a person's switch names in the rows below, each with the id its requests carry: the
 * session's own model, which the switch brings the task back to, and the middle model, which the
 * chain does not name, so that only the switch can put a turn on it. */
const SWITCH_TARGETS = [
  { selector: STRONG, id: "strong-model" },
  { selector: MIDDLE, id: "middle-model" },
] as const;

// A person's switch while a fallback run serves: pi-envoy types the person's `/model` Send into
// the running session (`runTypedInput`), and the host sets the session's requested model at once.
// The pinned build ends the run at its next turn's request once its router would choose the model
// the switch named, and goes on with the task in a new run on that model
// (`#returnToRequestedModel`, `session/agent-session.ts`). A build before
// `18.18.6-sami.20261211-212232` left a model chosen during a run to the next run, and the switch
// then held back the return too: the fallback run went on on the weaker model until it ended. The
// switch comes once the stronger model's cooldown has ended, while the weaker model's tool call
// holds the run, so the call's result reaches the first turn boundary after it. With no switch,
// that boundary hands the task back to the session's own model, so the row whose switch names the
// middle model is the one that shows the switch, not the return, chooses the next turn's model.
for (const target of SWITCH_TARGETS) {
  test.skipIf(skip)(
    `a person's /model ${target.selector}, typed while a fallback run serves, takes effect at that run's next turn, in the same task with no new prompt`,
    async () => {
      useRowGuard(COLD_PANE_GUARD_MS);
      let overloads = 0;
      /** The host's answer to the typed switch. */
      let switched: Record<string, unknown> | undefined;
      /** The barrier's outcome (`startBarrier`), started at the weaker model's first turn. */
      let release: Promise<Outcome<Barrier>> | undefined;
      const pane = await fallbackPane(setup(), {
        typed: true,
        prompt: ["Start FALL-1."],
        answer: (model, nth, _request, running) => {
          // The session's own model, overloaded once, which moves the task to the weaker model.
          if (model === "strong-model" && overloads === 0) {
            overloads += 1;
            return overloaded(OVERLOAD_COOLDOWN_MS);
          }
          // The weaker model's first turn calls one tool, which runs until the barrier comes down,
          // once the person has switched.
          if (model === "weak-model" && release === undefined) {
            release = startBarrier(running, async (signal) => {
              switched = await running.type(`/model ${target.selector}`, signal);
            });
            return fallbackStep(nth);
          }
          // Every other turn ends the task, so a build that leaves the switch to the next run ends
          // it on the weaker model one turn after the barrier.
          return replies([{ type: "text", text: `Done on ${model}.` }], `msg_${nth}`);
        },
      });

      const barrier = await released(release);
      // The host set the named model, a command, while the weaker model's one turn held its call:
      // the overloaded request and that turn were all the gateway had served when the barrier came
      // down, and the router had cooled the stronger model once, for the overload's wait. A
      // `/model` the host refuses answers `handled: "command"` too, with other words.
      expect(switched).toEqual({ handled: "command", output: `Model set to ${target.selector}.` });
      expect(barrier.served).toBe(2);
      expect(await pane.cooldownEnds(STRONG)).toEqual([barrier.cooledUntil]);
      // The overloaded request, the weaker model's one turn, and the switch's model at the very
      // next request, which ends the task. Red on a build that leaves the switch to the next run,
      // where the switch also holds back the return: the request after the barrier goes to the
      // weaker model. The return alone sends that request to the session's own model, so for the
      // row that names it the timeline below is what shows the switch was taken; for the middle
      // model's row this line decides it.
      expect(pane.models()).toEqual(["strong-model", "weak-model", target.id]);
      expectSameTask(pane.turns()[2] as Request, "Start FALL-1.");
      // The switch is the session's one change of model, and the plugin recorded nothing.
      expect(await pane.modelTimeline()).toEqual([STRONG, target.selector]);
      expect(await pane.failures()).toEqual([]);
      expect(await pane.records()).toEqual([]);
      // No new prompt: the daemon's one prompt has its one result, after the last turn.
      expect(pane.promptResults).toEqual([{ status: "completed", afterTurns: 3 }]);
    },
    COLD_PANE_GUARD_MS
  );
}
