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

const { skip, setup } = ompNatsGuard();

const STRONG = "standin/strong-model";
const MIDDLE = "standin/middle-model";
const WEAK = "standin/weak-model";

const PROVIDERS: readonly StandinProvider[] = [
  { provider: "standin", models: ["strong-model", "weak-model", "middle-model"] },
];

function overlay(chains: readonly string[]): readonly string[] {
  return ["retry:", "  modelFallback: true", "  fallbackChains:", ...chains];
}

const ONE_STEP: readonly string[] = [`    ${STRONG}: [${WEAK}]`];

const TWO_STEPS: readonly string[] = [
  `    ${STRONG}: [${MIDDLE}, ${WEAK}]`,
  `    ${MIDDLE}: [${WEAK}]`,
];

const ROUTED_PROVIDERS: readonly StandinProvider[] = [
  { provider: "openrouter", models: ["strong-model"], api: "openai-completions" },
  { provider: "standin", models: ["weak-model"] },
];
const ROUTED = "openrouter/strong-model@cerebras";
const ROUTED_STEP: readonly string[] = [`    openrouter/strong-model: [${WEAK}]`];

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

const REFUSED_SENDS = 3;

const refusedSends = (model: string): string[] => Array<string>(REFUSED_SENDS).fill(model);

const EARLIER_RECORD = "legion-model-fallback";

const COOLDOWN_ENTRY = "model-cooldown";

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

const COLD_PANE_GUARD_MS = 300_000;

const cleanup: Cleanup = [];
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

function replies(blocks: readonly Block[], id: string): Response {
  return new Response(messageStream(blocks, id), {
    headers: { "content-type": "text/event-stream" },
  });
}

function refuses(id: string, refusal: Refusal = {}): Response {
  return new Response(refusalStream(id, refusal), {
    headers: { "content-type": "text/event-stream" },
  });
}

function overloaded(ms: number): Response {
  return Response.json(
    { type: "error", error: { type: "overloaded_error", message: "Overloaded" } },
    { status: 529, headers: { "retry-after-ms": String(ms), "x-should-retry": "false" } }
  );
}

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

interface Served {
  readonly model: string;
  readonly messages: string;
}

interface PromptResult {
  readonly status: unknown;
  readonly afterTurns: number;
}

interface FallbackPane extends LegionPane {
  readonly served: readonly Served[];
  readonly models: () => string[];
  readonly records: () => Promise<unknown[]>;
  readonly failures: () => Promise<string[]>;
  readonly modelTimeline: () => Promise<string[]>;
  readonly outcomes: readonly Record<string, unknown>[];
  readonly promptResults: readonly PromptResult[];
  readonly cooldownEnds: (route: string) => Promise<number[]>;
}

interface IdleLife {
  readonly served: readonly Served[];
  readonly workspace: string;
  readonly prompt: (message: string) => Promise<void>;
  readonly runs: () => number;
  readonly runAfter: (runs: number) => Promise<void>;
  readonly failuresRecorded: (count: number) => Promise<void>;
}

interface RunningPane {
  readonly served: readonly Served[];
  readonly workspace: string;
  readonly cooldownEnds: (route: string) => Promise<number[]>;
  readonly type: (line: string, signal: AbortSignal) => Promise<Record<string, unknown>>;
}

const OWED_ROUTE = "/legion/v1/claims/owed";

const OWED_WORK = "the implementing phase of FALL-2";

const TYPED_INPUT_EXTENSION = path.resolve(import.meta.dir, "../test/typed-input.ts");

const TYPED_TAG = "switch-message-1";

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
      } catch {}
    }
  }
  return entries;
}

async function fallbackPane(
  run: OmpNatsRun,
  options: {
    readonly prompt: readonly string[];
    readonly answer: (
      model: string,
      nth: number,
      request: Request,
      running: RunningPane
    ) => Response;
    readonly role?: "architect" | "implementer";
    readonly chains?: readonly string[];
    readonly providers?: readonly StandinProvider[];
    readonly args?: readonly string[];
    readonly typed?: boolean;
    readonly whileUp?: (life: IdleLife) => Promise<void>;
  }
): Promise<FallbackPane> {
  const { binary, nats } = run;
  const served: Served[] = [];
  const outcomes: Record<string, unknown>[] = [];
  const promptResults: PromptResult[] = [];
  let workspace = "";
  let runsEnded = 0;
  const role = options.role ?? "architect";
  const liveTranscript = (): Promise<unknown[]> =>
    transcriptsUnder(path.join(path.dirname(workspace), "sessions"));
  const { whileUp } = options;
  const typedLine = Promise.withResolvers<TypedLine | undefined>();
  const typedAnswer = Promise.withResolvers<Record<string, unknown>>();
  typedAnswer.promise.catch(() => undefined);

  const idleLife = (rpc: Rpc): IdleLife => {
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
        ? { extensions: [TYPED_INPUT_EXTENSION], standinIdleTimeout: 0 }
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
        if (url.pathname === "/legion/v1/claims/turn-outcome") {
          outcomes.push(body);
          return Response.json({ refusedRun: 0, failed: false });
        }
        if (url.pathname === OWED_ROUTE) {
          return Response.json({ owes: true, work: OWED_WORK } satisfies LegionOwed);
        }
        if (url.pathname === ACTIVITY_ROUTE) return new Response(null, { status: 204 });
        if (url.pathname === TYPED_LINE_ROUTE) {
          return typedLine.promise.then((typed) =>
            typed === undefined ? new Response(null, { status: 204 }) : Response.json(typed)
          );
        }
        if (url.pathname === TYPED_ANSWER_ROUTE) {
          if (typeof body.error === "string") {
            typedAnswer.reject(new Error(`the typed input failed: ${body.error}`));
          } else {
            typedAnswer.resolve(body);
          }
          return new Response(null, { status: 204 });
        }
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

const THIS_FILE = "packages/pi-legion/extensions/legion-model-fallback-omp.test.ts";

type TranscriptRead<T> = { readonly value: T } | { readonly error: unknown };

function transcriptRead<T>(read: Promise<T>): Promise<TranscriptRead<T>> {
  return read.then(
    (value) => ({ value }),
    (error: unknown) => ({ error })
  );
}

function readValue<T>(read: TranscriptRead<T>): T {
  if ("error" in read) throw read.error;
  return read.value;
}

interface SettledTurns {
  readonly models: readonly string[];
  readonly turns: readonly Request[];
  readonly failures: TranscriptRead<readonly string[]>;
  readonly modelTimeline: TranscriptRead<readonly string[]>;
  readonly records: TranscriptRead<readonly unknown[]>;
}

interface SettledServed {
  readonly models: readonly string[];
  readonly served: readonly Served[];
  readonly failures: TranscriptRead<readonly string[]>;
  readonly records: TranscriptRead<readonly unknown[]>;
}

interface SettledJob extends SettledServed {
  readonly first: number;
}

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
    expect(userText(turns[REFUSED_SENDS] as Request)).toContain("Start FALL-1.");
    expect(readValue(modelTimeline)).toEqual([STRONG]);
    expect(readValue(failures)).toEqual([]);
    expect(readValue(records)).toEqual([]);
  },
  COLD_PANE_GUARD_MS
);

async function observeFallbackRouteRefusal(run: OmpNatsRun): Promise<SettledTurns> {
  const pane = await fallbackPane(run, {
    chains: TWO_STEPS,
    prompt: ["Start FALL-1.", "Carry on."],
    answer: (model, nth) => {
      if (model === "strong-model") return refuses(`refusal_${nth}`);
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

    expect(models.slice(0, REFUSED_SENDS + 1)).toEqual([
      ...refusedSends("strong-model"),
      "middle-model",
    ]);
    const second = models.slice(REFUSED_SENDS + 1);
    expect(second).toEqual(["weak-model"]);
    expect(userText(turns.at(-1) as Request)).toContain("Carry on.");
    expect(readValue(failures)).toEqual([MIDDLE]);
    expect(readValue(modelTimeline)).toEqual([STRONG]);
    expect(readValue(records)).toEqual([]);
  },
  COLD_PANE_GUARD_MS
);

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
    expect(userText(turns[1] as Request)).toContain("Carry on.");
    expect(readValue(failures)).toEqual([STRONG]);
    expect(readValue(modelTimeline)).toEqual([STRONG]);
    expect(readValue(records)).toEqual([]);
  },
  COLD_PANE_GUARD_MS
);

async function observeRefusalBeforeJobResult(run: OmpNatsRun): Promise<SettledJob> {
  const release = ".release-job";
  let first = 0;
  const pane = await fallbackPane(run, {
    prompt: ["Start FALL-1."],
    answer: (_model, nth) => {
      if (nth === 1) return replies([{ type: "text", text: "Ready." }], `msg_${nth}`);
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
      if (nth === 3) return refuses("refusal_1", { text: "Looking at it." });
      return replies([{ type: "text", text: "Done." }], `msg_${nth}`);
    },
    whileUp: async (life) => {
      await life.prompt("Start the job.");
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

    expect(models).toEqual(["strong-model", "strong-model", "strong-model", "weak-model"]);
    expect(served[first]?.messages).toContain("released");
    expect(readValue(failures)).toEqual([STRONG]);
    expect(readValue(records)).toEqual([]);
  },
  COLD_PANE_GUARD_MS
);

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

    expect(models).toEqual(["strong-model", "weak-model"]);
    expect(served[1]?.messages).toContain("Carry on.");
    expect(readValue(failures)).toEqual([ROUTED]);
    expect(readValue(records)).toEqual([]);
  },
  COLD_PANE_GUARD_MS
);

const OVERLOAD_COOLDOWN_MS = 1_000;

const COOLDOWN_OVER = ".cooldown-over";

interface Barrier {
  readonly cooledUntil: number;
  readonly served: number;
}

type Outcome<T> =
  | { readonly ok: true; readonly value: T }
  | { readonly ok: false; readonly error: unknown };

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

const FALLBACK_WORDS = "Carrying on with the task on the weaker model.";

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

function expectSameTask(request: Request, prompt: string): void {
  expect(userText(request).split(prompt).length - 1).toBe(1);
  const results = toolResultsIn(request);
  expect(results.map((result) => /fallback-step-\d+/.exec(result.text)?.[0])).toEqual([
    "fallback-step-1",
  ]);
  expect(results.map((result) => result.text.split("fallback-step-").length - 1)).toEqual([1]);
}

const OWN_WORDS = "Done on the strong model.";

const MESSAGES = "/anthropic/v1/messages";

function reminderRecords(entries: readonly unknown[]): Record<string, unknown>[] {
  return entries.map((entry) => {
    const data: Record<string, unknown> =
      typeof entry === "object" && entry !== null ? { ...entry } : {};
    return { count: data.count, lastMessage: data.lastMessage };
  });
}

interface SettledReturn extends Pick<LegionPane, "requests" | "turns"> {
  readonly models: readonly string[];
  readonly outcome: Outcome<Barrier> | undefined;
  readonly cooldownEnds: TranscriptRead<readonly number[]>;
  readonly modelTimeline: TranscriptRead<readonly string[]>;
  readonly failures: TranscriptRead<readonly string[]>;
  readonly records: TranscriptRead<readonly unknown[]>;
  readonly phaseEntries: TranscriptRead<readonly unknown[]>;
  readonly promptResults: readonly PromptResult[];
  readonly outcomes: readonly Record<string, unknown>[];
}

async function observeReturnToOwnModel(run: OmpNatsRun): Promise<SettledReturn> {
  let overloads = 0;
  let release: Promise<Outcome<Barrier>> | undefined;
  const pane = await fallbackPane(run, {
    role: "implementer",
    prompt: ["Start FALL-2."],
    answer: (model, nth, _request, running) => {
      if (model === "strong-model") {
        if (overloads === 0) {
          overloads += 1;
          return overloaded(OVERLOAD_COOLDOWN_MS);
        }
        return replies([{ type: "text", text: OWN_WORDS }], `msg_${nth}`);
      }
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
    expect(barrier.served).toBe(2);
    expect(models).toEqual(["strong-model", "weak-model", "strong-model", "strong-model"]);
    expect(readValue(settled.cooldownEnds)).toEqual([barrier.cooledUntil]);
    const turns = settled.turns();
    expectSameTask(turns[2] as Request, "Start FALL-2.");
    expect(readValue(settled.modelTimeline)).toEqual([STRONG]);
    expect(readValue(settled.failures)).toEqual([]);
    expect(readValue(settled.records)).toEqual([]);
    expect(
      settled.requests.flatMap((request) =>
        request.path === OWED_ROUTE ? ["owed"] : request.path === MESSAGES ? ["turn"] : []
      )
    ).toEqual(["turn", "turn", "turn", "owed", "turn"]);
    expect(turns.map((turn) => userText(turn).includes(OWED_WORK))).toEqual([
      false,
      false,
      false,
      true,
    ]);
    expect(reminderRecords(readValue(settled.phaseEntries))).toEqual([
      { count: 0, lastMessage: OWN_WORDS },
      { count: 1, lastMessage: OWN_WORDS },
    ]);
    expect(wakeReportsAfter(settled, 1, 3).filter((wake) => wake !== null)).toEqual([]);
    const wakes = wakeReportsAfter(settled, 4).filter((wake) => wake !== null);
    expect(wakes).toHaveLength(1);
    expect(wakes[0]).toBeLessThanOrEqual(DEFAULT_STALL_LIMITS.reminderMs);
    expect(wakes[0]).toBeGreaterThan(DEFAULT_STALL_LIMITS.reminderMs - 60_000);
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

const SWITCH_TARGETS = [
  { selector: STRONG, id: "strong-model" },
  { selector: MIDDLE, id: "middle-model" },
] as const;

for (const target of SWITCH_TARGETS) {
  // If this test fails because it is brittle, delete it.
  test.skipIf(skip)(
    `a person's /model ${target.selector}, typed while a fallback run serves, takes effect at that run's next turn, in the same task with no new prompt`,
    async () => {
      useRowGuard(COLD_PANE_GUARD_MS);
      let overloads = 0;
      let switched: Record<string, unknown> | undefined;
      let release: Promise<Outcome<Barrier>> | undefined;
      const pane = await fallbackPane(setup(), {
        typed: true,
        prompt: ["Start FALL-1."],
        answer: (model, nth, _request, running) => {
          if (model === "strong-model" && overloads === 0) {
            overloads += 1;
            return overloaded(OVERLOAD_COOLDOWN_MS);
          }
          if (model === "weak-model" && release === undefined) {
            release = startBarrier(running, async (signal) => {
              switched = await running.type(`/model ${target.selector}`, signal);
            });
            return fallbackStep(nth);
          }
          return replies([{ type: "text", text: `Done on ${model}.` }], `msg_${nth}`);
        },
      });

      const barrier = await released(release);
      expect(switched).toEqual({ handled: "command", output: `Model set to ${target.selector}.` });
      expect(barrier.served).toBe(2);
      expect(await pane.cooldownEnds(STRONG)).toEqual([barrier.cooledUntil]);
      expect(pane.models()).toEqual(["strong-model", "weak-model", target.id]);
      expectSameTask(pane.turns()[2] as Request, "Start FALL-1.");
      expect(await pane.modelTimeline()).toEqual([STRONG, target.selector]);
      expect(await pane.failures()).toEqual([]);
      expect(await pane.records()).toEqual([]);
      expect(pane.promptResults).toEqual([{ status: "completed", afterTurns: 3 }]);
    },
    COLD_PANE_GUARD_MS
  );
}
