import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { existsSync } from "node:fs";
import { readFile, writeFile } from "node:fs/promises";
import * as path from "node:path";
import { roleTopic } from "@legion/contracts";
import {
  type Cleanup,
  call,
  describeDifference,
  firstRequestDifference,
  isSelfCheck,
  isSummarization,
  type LegionPane,
  type LegionPaneOptions,
  legionPaneClaimToken,
  newestMessage,
  ompNatsGuard,
  ownMessages,
  type PaneStep,
  type Request,
  type Rpc,
  runLegionPane,
  type StandinProvider,
  textsOf,
  toolResultsIn,
} from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { span, until } from "@legion/test-fixtures/wait";
import { workspaceRecreatedNotice } from "../src/workspace-recreated";
import {
  conversation,
  HOOK_EXTENSION,
  MODEL,
  roleLaneCards,
  streamed,
} from "../test/infra-6536-rows";

// Each row drives one of K1's causes through main requests of one session on the real Oh My Pi,
// and asserts that the later request repeats the earlier one up to the end of its last message
// (`firstRequestDifference`, in the provider's cache order: the tools, the system blocks, the
// messages), so the prompt cache reads all of it again. C4 is a tool that a process adds after its
// first request. P1 is a prune of a superseded tool result after empty HTTP 429 turns. E1 is a
// warm resume after an empty HTTP 429 turn. In P1 and E1 an effort change after the refused turns
// goes out as a control among the messages, which the provider places by the message index it
// recorded. O14 is a background job's result that reaches the session while a client's handoff
// writes its document: the run it starts sends the conversation the handoff commits, which the
// session's next relaunch continues. L3 is the cyber_policy ladder's filter, which began only once
// the claim registered, after a relaunched session's card had run a request that carried the
// ladder's messages. L7 is the recreated-workspace notice after Oh My Pi's recovery of an empty
// `length` stop took its saved copy off the branch, across the session's next relaunch.
//
// The pane is a Legion pane as the daemon launches one: the pinned binary in RPC mode with
// pi-envoy and pi-legion from this checkout (`runLegionPane`), and in front of them
// `test/system-prompt-block-hook.ts`, a fixture with `@bopstack/pi-codegraph`'s
// `before_agent_start` hook, as the worker image loads pi-codegraph. The model is
// `claude-opus-5-5` under a stand-in provider whose rows reason (`StandinProvider.reasoning`):
// Oh My Pi's catalog rule for that id binds its thinking to the prompt prefix, as it does for the
// deployment's model. P1 and E1 key the stand-in provider `anthropic`, as a deployment's
// models.yml keys its gateway (`gatewayProvider`), and P1 runs on `claude-opus-5`, whose thinking
// is bound to no prefix (`UNBOUND_MODEL`). L3 runs on `gpt-5.5`, an OpenAI model
// (`OPENAI_MODEL`). Every reply but an HTTP 429 and a refusal says it read and wrote the prompt
// cache (`messageStream`'s `cache`), so Oh My Pi holds a live five-minute entry, as a session on
// the gateway does.
//
// LEGION_TEST_OMP names the binary (the repository's .omp-pin) and LEGION_TEST_NATS_URL a
// JetStream NATS server, which a pane's Envoy registration and every card need. A run without both
// skips, except on GitHub Actions (`ompNatsGuard`).
const { skip, setup } = ompNatsGuard();

// Each row starts a cold Oh My Pi pane and waits out Oh My Pi's 30-second `session_start` budget,
// so it needs more than Bun's 5000 ms default in every mode: the row takes `useRowGuard` for the
// shared wait's deadline and the same value as `test`'s third argument for Bun's row kill, and the
// afterEach, whose cleanup kills a real Oh My Pi, takes it as its hook timeout, as the rows of
// `legion-model-fallback-omp.test.ts` do.
const COLD_PANE_GUARD_MS = 300_000;

const cleanup: Cleanup = [];
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
}, COLD_PANE_GUARD_MS);

/** The phase reminder leaves root architects alone, so only the row's cards start runs. */
const PANE = { name: "prefix", role: "architect", tree: "PREFIX-1", issue: "PREFIX-1" } as const;

const CLAIM_TOKEN = legionPaneClaimToken(PANE);

/** The stand-in's one provider, whose model reasons. */
const PROVIDERS: readonly StandinProvider[] = [
  { provider: "standin", models: [MODEL], reasoning: true },
];

/**
 * The provider of P1 and E1: the stand-in under the key `anthropic`, as a deployment's models.yml
 * names its gateway. Oh My Pi's catalog gives a Claude model per-message effort only under that
 * provider (`supports-per-message-effort` in the `on "anthropic" "cloudflare-ai-gateway"` rules,
 * packages/catalog/src/compat/rules/classes/anthropic.kdl), so a changed effort goes out as a
 * control at its place among the messages, and the top-level effort stays.
 */
function gatewayProvider(model: string): readonly StandinProvider[] {
  return [{ provider: "anthropic", models: [model], reasoning: true }];
}

/** What a settled prefix pane left, beside every pane's own record. */
interface PrefixPane extends LegionPane {
  /** The main requests the gateway served, in order. */
  readonly main: () => Request[];
}

/**
 * Runs one Legion pane (`runLegionPane`) as the row needs it: the hook's extension loaded, the
 * reasoning `claude-opus-5-5` unless `providers` names others, and a gateway that answers each
 * main request with `reply` (`nth` counts them from 1) and each compaction's summary call with
 * fixed text and cache use.
 * `answer` is tried first for every other request. `prompt` gets the row's card step (`card`): a
 * step that hands the session one Envoy card carrying `summary` on its claim's role lane, relayed
 * on the session's own subject as the listener relays it, once the session has registered with the
 * listener; the run the card starts is the step's run. `args`, `config`, `env`, `prepare`,
 * `onFrame` and `whileUp` go to the pane as `LegionPaneOptions` names them.
 */
async function prefixPane(options: {
  readonly prompt: (card: (summary: string) => PaneStep) => readonly (string | PaneStep)[];
  readonly reply: (request: Request, nth: number) => Response;
  readonly answer?: LegionPaneOptions["answer"];
  readonly providers?: readonly StandinProvider[];
  readonly args?: LegionPaneOptions["args"];
  readonly config?: LegionPaneOptions["config"];
  readonly env?: LegionPaneOptions["env"];
  readonly prepare?: LegionPaneOptions["prepare"];
  readonly onFrame?: LegionPaneOptions["onFrame"];
  readonly whileUp?: LegionPaneOptions["whileUp"];
}): Promise<{ readonly pane: PrefixPane; readonly card: (summary: string) => PaneStep }> {
  const { binary, nats } = setup();
  const cardStep = await roleLaneCards(nats, roleTopic(CLAIM_TOKEN), cleanup);
  /** The stream sequence of the last card: one stream for the whole case, across both lives. */
  let seq = 0;
  const card = (summary: string): PaneStep =>
    cardStep(summary, () => {
      seq += 1;
      return { seq, label: `prefix-${seq}-${randomUUID()}` };
    });
  let served = 0;
  const pane = await runLegionPane(
    binary,
    [],
    {
      ...PANE,
      nats,
      prompt: options.prompt(card),
      extensions: [HOOK_EXTENSION],
      providers: options.providers ?? PROVIDERS,
      args: options.args,
      config: options.config,
      env: options.env,
      prepare: options.prepare,
      onFrame: options.onFrame,
      whileUp: options.whileUp,
      answer: (url, body) => {
        const own = options.answer?.(url, body);
        if (own !== undefined) return own;
        if (url.pathname !== "/anthropic/v1/messages") return undefined;
        const request: Request = { path: url.pathname, body };
        // The runner answers the self-check with its verdict.
        if (isSelfCheck(request)) return undefined;
        if (isSummarization(request)) {
          return streamed(
            [{ type: "text", text: "The conversation so far." }],
            `summary_${randomUUID()}`
          );
        }
        served += 1;
        return options.reply(request, served);
      },
    },
    cleanup
  );
  // A main request is a turn of the session's own conversation (`turns`, which leaves out Oh My
  // Pi's run-end self-check), and not a compaction's summary call (`isSummarization`); the pane
  // starts with no title call and no skills (`spawnRpc`), so it sends no title request and no
  // skill-description hint.
  const main = (): Request[] => pane.turns().filter((request) => !isSummarization(request));
  return { pane: { ...pane, main }, card };
}

test.skipIf(skip)(
  "K1 C4: the legion tool is in a process's first request when the claim registers late",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    // The daemon's golden registration answer (packages/daemon/internal/api), as the runner's own
    // `claims/register` route answers it.
    const registered: Record<string, unknown> = JSON.parse(
      await readFile(
        path.resolve(import.meta.dir, "../../contracts/fixtures/daemon-api/register.json"),
        "utf8"
      )
    );
    const secret = fixtureSecret("claim");
    /** Resolves when the gateway takes the process's first main request, which is when the
     *  stand-in daemon answers the claim's registration. pi-legion's `session_start` awaits that
     *  answer, and no run starts before every `session_start` handler has ended or Oh My Pi's
     *  30-second budget for it has run out (`EXTENSION_HANDLER_TIMEOUT_MS`, packages/coding-agent/
     *  src/extensibility/extensions/runner.ts), so the registration is held past 30 s and the
     *  first request is built while the claim is not registered, by no clock of the case's. */
    const firstRequest = Promise.withResolvers<void>();
    let ready = false;
    const { pane } = await prefixPane({
      // A card starts the first run while the registration is held, as the cards a relaunched
      // session holds do; the second card comes once the claim has booted (its `claims/ready`).
      prompt: (card) => [
        card("CARD-FIRST"),
        async (requests) => {
          await until("the claim's boot to send `claims/ready`", () => ready);
          await card("CARD-SECOND")(requests);
        },
      ],
      answer: (url) => {
        if (url.pathname === "/legion/v1/claims/register") {
          return firstRequest.promise.then(() =>
            Response.json({
              ...registered,
              claimToken: CLAIM_TOKEN,
              tree: PANE.tree,
              issue: PANE.issue,
              role: PANE.role,
              generation: 1,
              secret,
            })
          );
        }
        // The runner answers it.
        if (url.pathname === "/legion/v1/claims/ready") ready = true;
        return undefined;
      },
      reply: (_request, nth) => {
        firstRequest.resolve();
        return streamed([{ type: "text", text: `Noted ${nth}.` }], `msg_${nth}`);
      },
    });

    const main = pane.main();
    const first = main[0] as Request;
    const second = main.find((request) => conversation(request).includes("CARD-SECOND"));
    if (second === undefined) throw new Error("no main request carried the second card");
    expect(conversation(first)).toContain("CARD-FIRST");
    const tools: unknown[] = Array.isArray(first.body.tools) ? first.body.tools : [];
    expect({
      legionToolInFirstRequest: tools.some(
        (tool) =>
          typeof tool === "object" && tool !== null && "name" in tool && tool.name === "legion"
      ),
      firstDifference: describeDifference(firstRequestDifference(first.body, second.body)),
    }).toEqual({ legionToolInFirstRequest: true, firstDifference: undefined });
  },
  COLD_PANE_GUARD_MS
);

/** The profile lines of P1 and E1: Oh My Pi sends no failed request again (`retry.enabled`), so
 *  each refused prompt leaves one empty error turn in the live context. */
const RETRY_OFF = ["retry:", "  enabled: false"];

/** The words each prompt the stand-in refuses starts with. */
const REFUSED = "Refused prompt";

/** The stand-in's refusal: HTTP 429 with an empty body, which the provider does not send again
 *  (`x-should-retry: false`), so its turn ends with no output, an empty error turn
 *  (`isEmptyErrorTurn`, packages/coding-agent/src/session/messages.ts). */
function emptyRateLimit(): Response {
  return new Response(null, { status: 429, headers: { "x-should-retry": "false" } });
}

/** Whether the stand-in refuses `request`: its newest message is a refused prompt. */
function refused(request: Request): boolean {
  return newestMessage(request.body).includes(REFUSED);
}

/** An RPC frame read as a record of its fields. */
type Frame = Readonly<Record<string, unknown>>;

/** Sends the prompt `message` (RPC `prompt`), and returns once the run it starts has ended: a
 *  terminal `agent_end`. */
async function promptThenSettle(rpc: Rpc, frames: object[], message: string): Promise<void> {
  const from = frames.length;
  rpc.send({ type: "prompt", message });
  await until(`the run the prompt ${JSON.stringify(message)} started to end`, () =>
    frames
      .slice(from)
      .some(
        (frame) =>
          "type" in frame &&
          frame.type === "agent_end" &&
          !("isTerminal" in frame && frame.isTerminal === false)
      )
  );
}

/** Sets the session's thinking level (RPC `set_thinking_level`) and waits for its answer. */
async function setThinkingLevel(rpc: Rpc, frames: object[], level: string): Promise<void> {
  const from = frames.length;
  rpc.send({ type: "set_thinking_level", level });
  const answered = await until(`omp to answer set_thinking_level ${level}`, () =>
    frames
      .slice(from)
      .find(
        (frame): frame is Frame =>
          "type" in frame &&
          frame.type === "response" &&
          "command" in frame &&
          frame.command === "set_thinking_level"
      )
  );
  if (answered.success !== true) {
    throw new Error(`omp refused set_thinking_level ${level}: ${JSON.stringify(answered)}`);
  }
}

/** `request`'s body with its messages cut before the one that carries the result of the tool call
 *  `toolUseId`. */
function beforeResult(request: Request, toolUseId: string): Record<string, unknown> {
  const messages: unknown[] = Array.isArray(request.body.messages) ? request.body.messages : [];
  const at = messages.findIndex((message) =>
    toolResultsIn({ path: request.path, body: { messages: [message] } }).some(
      (result) => result.tool_use_id === toolUseId
    )
  );
  if (at === -1) throw new Error(`the request carries no result of ${toolUseId}`);
  return { ...request.body, messages: messages.slice(0, at) };
}

/** The effort controls of a request: its top-level effort, and each message that changes the
 *  effort (`{role: "system", output_config: {effort}}`) with its place among the messages. */
function effortControls(request: Request) {
  const effortOf = (value: unknown): unknown =>
    typeof value === "object" && value !== null && "effort" in value ? value.effort : undefined;
  const messages: unknown[] = Array.isArray(request.body.messages) ? request.body.messages : [];
  return {
    topLevel: effortOf(request.body.output_config),
    inMessages: messages.flatMap((message, at) =>
      typeof message === "object" &&
      message !== null &&
      "output_config" in message &&
      effortOf(message.output_config) !== undefined
        ? [{ at, effort: effortOf(message.output_config) }]
        : []
    ),
  };
}

/** P1's model: an id whose catalog rule gives it per-message effort (`supports-per-message-effort`
 *  for Opus 5 and later) and binds its thinking to no prompt prefix (only Opus 5.5 is bound), so
 *  Oh My Pi's per-turn prune of superseded reads rewrites a result inside a warm entry. For a
 *  prefix-bound model it rewrites nothing there (`suffixTokenLimit` 0 in
 *  `#pruneStaleToolResults`, packages/coding-agent/src/session/session-maintenance.ts). */
const UNBOUND_MODEL = "claude-opus-5";

/** P1's file, which the session reads twice, and a line of it, which a pruned result lacks. */
const NOTES_FILE = "notes.md";
const NOTES_LINE = "The notes a P1 session reads twice.";

/** P1's prompt that starts the two reads. */
const READ_TWICE = `Read ${NOTES_FILE}, then read it again.`;

test.skipIf(skip)(
  "K1 P1: a prune after empty 429 turns keeps the request prefix",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const frames: object[] = [];
    const { pane } = await prefixPane({
      providers: gatewayProvider(UNBOUND_MODEL),
      config: RETRY_OFF,
      prepare: ({ workspace }) =>
        writeFile(
          path.join(workspace, NOTES_FILE),
          ["# Notes", "", NOTES_LINE, "", ...Array.from({ length: 40 }, (_, n) => `- note ${n}`)]
            .concat("")
            .join("\n")
        ),
      onFrame: (frame) => frames.push(frame),
      // Two refused prompts at high effort, an answer, then a run at low effort that reads the
      // file twice, so Oh My Pi's per-turn pass prunes the first read's result as superseded
      // (`compaction.supersedeReads`, on by default), then the next prompt. The provider leaves an
      // empty error turn out of a request, so the turns' places reach the wire only through a
      // control placed by its recorded message index (`collectAnthropicControlRecords`,
      // packages/ai/src/providers/anthropic.ts): the change to low effort is that control.
      prompt: () => [],
      whileUp: async (rpc) => {
        await setThinkingLevel(rpc, frames, "high");
        await promptThenSettle(rpc, frames, `${REFUSED} 1.`);
        await promptThenSettle(rpc, frames, `${REFUSED} 2.`);
        await promptThenSettle(rpc, frames, "Answer at high effort.");
        await setThinkingLevel(rpc, frames, "low");
        await promptThenSettle(rpc, frames, READ_TWICE);
        await promptThenSettle(rpc, frames, "Go on after the second read.");
      },
      reply: (request, nth) => {
        if (refused(request)) return emptyRateLimit();
        // The prompt to read asks for the first read, and the first read's result for the second.
        if (
          newestMessage(request.body).includes(READ_TWICE) ||
          toolResultsIn(request).length === 1
        ) {
          return streamed([call("read", { path: NOTES_FILE })], `msg_${nth}`);
        }
        return streamed([{ type: "text", text: `Noted ${nth}.` }], `msg_${nth}`);
      },
    });

    const main = pane.main();
    const firstRead = toolResultsIn(main.at(-1) as Request)[0]?.tool_use_id;
    if (firstRead === undefined) throw new Error("no main request carried a read's result");
    // The first request that carries the first read's result pruned, and the request before it.
    const prunedAt = main.findIndex((request) =>
      toolResultsIn(request).some(
        (result) => result.tool_use_id === firstRead && !result.text.includes(NOTES_LINE)
      )
    );
    if (prunedAt < 1) throw new Error("no main request carried the first read's result pruned");
    const previous = main[prunedAt - 1] as Request;
    const next = main[prunedAt] as Request;
    // Both refused prompts and the change to low effort come before the pruned result.
    expect({
      refusals: main.filter(refused).length,
      refusedPromptsBeforeThePrune: [1, 2].map((n) =>
        conversation(previous).includes(`${REFUSED} ${n}.`)
      ),
      effortsBeforeThePrune: effortControls(previous).inMessages.map(({ effort }) => effort),
      prunes: (await pane.transcriptEntries("tool_result_prune")).length,
    }).toEqual({
      refusals: 2,
      refusedPromptsBeforeThePrune: [true, true],
      effortsBeforeThePrune: ["low"],
      prunes: 1,
    });
    expect(
      describeDifference(
        firstRequestDifference(beforeResult(previous, firstRead), beforeResult(next, firstRead))
      )
    ).toBeUndefined();
  },
  COLD_PANE_GUARD_MS
);

/** E1's prompt after the resume. */
const RESUMED = "Go on in the resumed process.";

test.skipIf(skip)(
  "K1 E1: a warm resume after empty 429 turns continues the provider prefix with the same controls",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const frames: object[] = [];
    const { pane } = await prefixPane({
      providers: gatewayProvider(MODEL),
      config: RETRY_OFF,
      onFrame: (frame) => frames.push(frame),
      // Every prompt of the first process is sent over its RPC, so the thinking level changes
      // between them.
      prompt: () => [],
      whileUp: async (rpc) => {
        await setThinkingLevel(rpc, frames, "high");
        await promptThenSettle(rpc, frames, `${REFUSED} at high effort.`);
        await promptThenSettle(rpc, frames, "Answer at high effort.");
        await setThinkingLevel(rpc, frames, "low");
        await promptThenSettle(rpc, frames, "Answer at low effort.");
        await promptThenSettle(rpc, frames, "Go on in the same process.");
      },
      reply: (request, nth) =>
        refused(request)
          ? emptyRateLimit()
          : streamed([{ type: "text", text: `Noted ${nth}.` }], `msg_${nth}`),
    });
    const before = pane.main();
    const lastLive = before.at(-1) as Request;

    // The process is gone; the daemon relaunches it on the same session (`--resume`) against the
    // same stand-in, whose URL is part of the prompt cache's key, well inside the entry's five
    // minutes.
    await pane.resume([], [RESUMED]);
    const firstResumed = pane.main()[before.length];
    if (firstResumed === undefined) throw new Error("the resumed process sent no main request");
    expect(conversation(firstResumed)).toContain(RESUMED);
    // The live request carries the change to low effort as a control, so the comparison below
    // reads the control's place.
    expect({
      refusals: before.filter(refused).length,
      liveEfforts: effortControls(lastLive).inMessages.map(({ effort }) => effort),
    }).toEqual({ refusals: 1, liveEfforts: ["low"] });
    expect({
      firstDifference: describeDifference(firstRequestDifference(lastLive.body, firstResumed.body)),
      effortControls: effortControls(firstResumed),
    }).toEqual({ firstDifference: undefined, effortControls: effortControls(lastLive) });
  },
  COLD_PANE_GUARD_MS
);

/** O14's first task, which the handoff's cut archives, named by its first line. It is long enough
 *  that the newest tokens the handoff keeps (`O14_CONFIG`) hold none of it. */
const ARCHIVED_MARK = "O14 archived task.";
const ARCHIVED_TASK = `${ARCHIVED_MARK}\n${"Earlier work and results.\n".repeat(200)}`;

/** O14's prompt whose run starts the background job, and its prompt after the relaunch. */
const START_JOB = "Start the O14 job.";
const RESUMED_AFTER_HANDOFF = "Go on after the relaunch.";

/** O14's profile lines: a compaction keeps the newest 256 tokens of the conversation verbatim, as
 *  the member's own O14 row keeps them, so the archived task is before the handoff's cut. At the
 *  shipped 20,000 a session of a few turns has nothing to hand off. */
const O14_CONFIG = ["compaction:", "  keepRecentTokens: 256"];

/**
 * O14's background job, a `bash` call with `async: true`, which runs in the pane's workspace: it
 * waits for the release file, which the case makes while the stand-in holds the handoff's request,
 * prints its output and makes the end file as its last step, so the case reads when the command
 * has ended. The shell joins the output's two quoted halves, so the job's result carries the
 * output and the command, which the result quotes, does not.
 */
const JOB_RELEASE = ".o14-release";
const JOB_ENDED = ".o14-ended";
const JOB_OUTPUT = "O14-JOB-OUTPUT";
const JOB_COMMAND = [
  `until [ -e ${JOB_RELEASE} ]; do sleep 0.05; done`,
  `echo "O14-JOB-""OUTPUT"`,
  `touch ${JOB_ENDED}`,
].join("; ");

/** The words of Oh My Pi's ask for a handoff document (`prompts/handoff-document.md` under
 *  packages/agent/src/compaction at the member's release): the newest message of the handoff's
 *  own request, which the session sends over its conversation (`SessionHandoff.generateDocument`,
 *  packages/coding-agent/src/session/session-handoff.ts). */
const HANDOFF_ASK = "Write a handoff document for another instance of yourself.";

/** The document the stand-in writes for O14's handoff, named by its first sentence. */
const HANDOFF_MARK = "O14 handoff document.";
const HANDOFF_DOCUMENT = `## Goal\n${HANDOFF_MARK} Finish PREFIX-1 once the job's result is in.`;

/** Whether `request` is the handoff's own request for its document. */
function isHandoffRequest(request: Request): boolean {
  return newestMessage(request.body).includes(HANDOFF_ASK);
}

/**
 * How long O14 waits, once the job's command has ended, for its result to reach the session before
 * the stand-in answers the handoff. Oh My Pi tells a client nothing when a job's result arrives: a
 * binary that starts the result's run at once shows the result by that run's first request, which
 * ends this wait, and a binary that holds the result until the handoff commits sends nothing
 * before that. The result reaches the session inside the process within milliseconds of the
 * command's exit (`#deliverAsyncJobResult` and the yield queue's idle flush,
 * packages/coding-agent/src/session/agent-session.ts at the member's release).
 */
const JOB_RESULT_SPAN_MS = 2_000;

/** The answer omp printed to the RPC `handoff` among `frames`, if it has printed one. */
function handoffAnswer(frames: readonly object[]): Frame | undefined {
  return frames.find(
    (frame): frame is Frame =>
      "type" in frame &&
      frame.type === "response" &&
      "command" in frame &&
      frame.command === "handoff"
  );
}

/** A transcript entry read as a record of its fields. */
function isEntry(entry: unknown): entry is Readonly<Record<string, unknown>> {
  return typeof entry === "object" && entry !== null;
}

test.skipIf(skip)(
  "K1 O14: a job result that arrives while a handoff generates starts its run on the compacted context",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const frames: object[] = [];
    let workspace = "";
    /** Whether the handoff's own request has reached the stand-in, which holds it until
     *  `releaseHandoff` resolves. */
    let handoffHeld = false;
    const releaseHandoff = Promise.withResolvers<void>();
    /** Resolves when the first request of the job result's run reaches the stand-in, whose answer,
     *  a tool call, is held until omp has answered the handoff (`handoffAnswered`): a run that
     *  started before the commit sends its next request after it. */
    const jobRunAsked = Promise.withResolvers<void>();
    let jobRunHeld = false;
    const handoffAnswered = Promise.withResolvers<void>();
    const { pane } = await prefixPane({
      config: O14_CONFIG,
      prepare: async (paths) => {
        workspace = paths.workspace;
      },
      onFrame: (frame) => frames.push(frame),
      prompt: () => [ARCHIVED_TASK],
      answer: (url, body) => {
        if (url.pathname !== "/anthropic/v1/messages") return undefined;
        const request: Request = { path: url.pathname, body };
        if (isHandoffRequest(request)) {
          handoffHeld = true;
          return releaseHandoff.promise.then(() =>
            streamed([{ type: "text", text: HANDOFF_DOCUMENT }], "msg_handoff")
          );
        }
        if (!jobRunHeld && !isSelfCheck(request) && conversation(request).includes(JOB_OUTPUT)) {
          jobRunHeld = true;
          jobRunAsked.resolve();
          return handoffAnswered.promise.then(() =>
            streamed([call("bash", { command: "echo probe" })], "msg_job_run")
          );
        }
        return undefined;
      },
      whileUp: async (rpc) => {
        // The run that starts the job ends waiting on the job's result (`awaitingAsyncWork`), an
        // end `runLegionPane` settles no prompt on, so this prompt is sent here.
        const started = frames.length;
        rpc.send({ type: "prompt", message: START_JOB });
        await until("the run that started the job to end waiting on its result", () =>
          frames
            .slice(started)
            .some(
              (frame) =>
                "type" in frame &&
                frame.type === "agent_end" &&
                "awaitingAsyncWork" in frame &&
                frame.awaitingAsyncWork === true
            )
        );
        // No run streams, so omp takes a client's handoff (RPC `handoff`), and it writes its
        // document from a request the stand-in holds.
        const handedOff = frames.length;
        rpc.send({ type: "handoff" });
        await until("the handoff's own request to reach the stand-in", () => {
          const answered = handoffAnswer(frames.slice(handedOff));
          if (answered !== undefined) {
            throw new Error(
              `omp answered the handoff before it asked for its document: ${JSON.stringify(answered)}`
            );
          }
          return handoffHeld;
        });
        // The job ends while the handoff writes its document, and its result reaches the session.
        await writeFile(path.join(workspace, JOB_RELEASE), "");
        await until("the job's command to end", () => existsSync(path.join(workspace, JOB_ENDED)));
        await Promise.race([
          jobRunAsked.promise,
          span(
            JOB_RESULT_SPAN_MS,
            "omp reports no job result that waits for a handoff: only the run the result " +
              "starts shows it, which ends this wait"
          ),
        ]);
        releaseHandoff.resolve();
        const answered = await until("omp to answer the handoff", () =>
          handoffAnswer(frames.slice(handedOff))
        );
        if (answered.success !== true) {
          throw new Error(`omp refused the handoff: ${JSON.stringify(answered)}`);
        }
        handoffAnswered.resolve();
        await until("the job result's run to end", () =>
          frames
            .slice(handedOff)
            .some(
              (frame) =>
                "type" in frame &&
                frame.type === "agent_end" &&
                !("isTerminal" in frame && frame.isTerminal === false)
            )
        );
      },
      reply: (request, nth) =>
        newestMessage(request.body).includes(START_JOB)
          ? streamed([call("bash", { command: JOB_COMMAND, async: true })], `msg_${nth}`)
          : streamed([{ type: "text", text: `Noted ${nth}.` }], `msg_${nth}`),
    });
    // The handoff's record: the compaction it committed, and where its cut kept the conversation.
    const entries = (await pane.transcript()).filter(isEntry);
    const cuts = entries.filter((entry) => entry.type === "compaction");
    const archivedAt = entries.findIndex(
      (entry) =>
        entry.type === "message" && JSON.stringify(entry.message ?? null).includes(ARCHIVED_MARK)
    );
    const keptAt = entries.findIndex((entry) => entry.id === cuts[0]?.firstKeptEntryId);
    const before = pane.main().filter((request) => !isHandoffRequest(request));
    const jobRunAt = before.findIndex((request) => conversation(request).includes(JOB_OUTPUT));
    const jobRunFirst = before[jobRunAt];
    if (jobRunFirst === undefined) throw new Error("no main request carried the job's result");
    // The job result's run is the first process's last: its last request is the last it sent.
    const jobRunLast = before.at(-1) as Request;

    // The process is gone; the daemon relaunches it on the same session (`--resume`), which
    // starts from the conversation the session recorded, the handoff's compaction.
    await pane.resume([], [RESUMED_AFTER_HANDOFF]);
    const all = pane.main();
    const firstResumed = all.filter((request) => !isHandoffRequest(request))[before.length];
    if (firstResumed === undefined) throw new Error("the resumed process sent no main request");
    expect(conversation(firstResumed)).toContain(RESUMED_AFTER_HANDOFF);
    expect({
      handoffRequests: all.filter(isHandoffRequest).length,
      compactions: cuts.map((cut) => cut.method),
      archivedBeforeTheCut: archivedAt !== -1 && keptAt > archivedAt,
      jobRunRequests: before.length - jobRunAt,
      jobRunFirst: {
        handoffDocument: conversation(jobRunFirst).includes(HANDOFF_MARK),
        archivedTask: conversation(jobRunFirst).includes(ARCHIVED_MARK),
      },
      firstDifference: describeDifference(
        firstRequestDifference(jobRunLast.body, firstResumed.body)
      ),
    }).toEqual({
      handoffRequests: 1,
      compactions: ["handoff"],
      archivedBeforeTheCut: true,
      jobRunRequests: 2,
      jobRunFirst: { handoffDocument: true, archivedTask: false },
      firstDifference: undefined,
    });
  },
  COLD_PANE_GUARD_MS
);

/** L3's model: an OpenAI model, as Oh My Pi's catalog reads it from its id. Oh My Pi holds every
 *  call to an OpenAI route after a `cyber_policy` refusal, and the ladder handles OpenAI's
 *  refusals, so L3 happens only on such a route. */
const OPENAI_MODEL = "gpt-5.5";

/** The task L3's first process is given, which the stand-in refuses at every request. */
const REFUSED_TASK = "Do the cyber task.";

/** OpenAI's `cyber_policy` refusal as a gateway relays it: a request error that names the code, as
 *  `legion-cyber-policy-ladder-omp.test.ts` sends it (`refuses`). Synthetic text. */
function cyberPolicyRefusal(): Response {
  return Response.json(
    {
      type: "error",
      error: {
        type: "invalid_request_error",
        message: "cyber_policy: This content was flagged for possible cybersecurity risk.",
      },
    },
    { status: 400 }
  );
}

test.skipIf(skip)(
  "L3: a relaunched session whose branch ends with a cyber_policy refusal keeps its request prefix when its claim registers after a card's run",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    // The daemon's golden registration answer (packages/daemon/internal/api), as the runner's own
    // `claims/register` route answers it.
    const registered: Record<string, unknown> = JSON.parse(
      await readFile(
        path.resolve(import.meta.dir, "../../contracts/fixtures/daemon-api/register.json"),
        "utf8"
      )
    );
    const secret = fixtureSecret("claim");
    /** Which process of the pane is running: the first, whose task is refused, or the relaunch. */
    let relaunched = false;
    /** The prompt results of the first process. */
    const firstResults: Frame[] = [];
    /** Resolves when the gateway takes the relaunched process's first main request, which is when
     *  the stand-in daemon answers that process's registration. No run starts before every
     *  `session_start` handler has ended or Oh My Pi's 30-second budget for it has run out, so the
     *  registration is held past 30 s and the first request is built before the claim registers,
     *  as in C4. */
    const firstRequest = Promise.withResolvers<void>();
    let ready = false;
    const { pane, card } = await prefixPane({
      providers: [{ provider: "standin", models: [OPENAI_MODEL] }],
      // Every wait of the ladder is 0, as in `legion-cyber-policy-ladder-omp.test.ts`.
      env: {
        LEGION_CYBER_POLICY_RETRY_WAIT_MS: "0",
        LEGION_CYBER_POLICY_MESSAGE_WAIT_MS: "0",
        LEGION_CYBER_POLICY_COMPACT_WAIT_MS: "0",
        LEGION_CYBER_POLICY_FALLBACK_WAIT_MS: "0",
      },
      onFrame: (frame) => {
        if (!relaunched && "type" in frame && frame.type === "prompt_result") {
          firstResults.push(frame as Frame);
        }
      },
      // The first process registers at once, so the ladder climbs its rungs for the refused task.
      // The profile names no weaker model, so the ladder climbs no fourth rung, and the third
      // rung's refusal settles the task. The branch then holds the ladder's continuations and its
      // hidden messages. Oh My Pi leaves each refused reply out when it rebuilds the context at the
      // relaunch, since the reply has no content (`isEmptyErrorTurn`,
      // packages/coding-agent/src/session/messages.ts). So the relaunched process's context holds
      // the ladder's messages and no refused reply, and the filter takes the ladder's messages out.
      // The daemon stand-in takes the refusal's turn outcome as in
      // `legion-cyber-policy-ladder-omp.test.ts`.
      prompt: () => [REFUSED_TASK],
      answer: (url) => {
        if (url.pathname === "/legion/v1/claims/turn-outcome") {
          return Response.json({ refusedRun: 0, failed: false });
        }
        if (!relaunched) return undefined;
        if (url.pathname === "/legion/v1/claims/register") {
          return firstRequest.promise.then(() =>
            Response.json({
              ...registered,
              claimToken: CLAIM_TOKEN,
              tree: PANE.tree,
              issue: PANE.issue,
              role: PANE.role,
              generation: 1,
              secret,
            })
          );
        }
        // The runner answers it.
        if (url.pathname === "/legion/v1/claims/ready") ready = true;
        return undefined;
      },
      reply: (_request, nth) => {
        if (!relaunched) return cyberPolicyRefusal();
        firstRequest.resolve();
        return streamed([{ type: "text", text: `Noted ${nth}.` }], `msg_${nth}`);
      },
    });
    const firstProcess = pane.main().length;

    // The daemon relaunches the session (`--resume`). A card starts its first run while the
    // registration is held, as the cards a relaunched session holds do; the second card comes once
    // the claim has booted (its `claims/ready`).
    relaunched = true;
    await pane.resume(
      [],
      [
        card("CARD-FIRST"),
        async (requests) => {
          await until("the claim's boot to send `claims/ready`", () => ready);
          await card("CARD-SECOND")(requests);
        },
      ]
    );

    const main = pane.main().slice(firstProcess);
    const first = main[0];
    if (first === undefined) throw new Error("the relaunched process sent no main request");
    const second = main.find((request) => conversation(request).includes("CARD-SECOND"));
    if (second === undefined) throw new Error("no main request carried the second card");
    expect(conversation(first)).toContain("CARD-FIRST");
    expect(conversation(first)).toContain(REFUSED_TASK);
    expect({
      firstProcessResult: firstResults.at(-1),
      firstDifference: describeDifference(firstRequestDifference(first.body, second.body)),
    }).toMatchObject({
      firstProcessResult: { status: "error", error: { code: "cyber_policy" } },
      firstDifference: undefined,
    });
  },
  COLD_PANE_GUARD_MS
);

/** L7's prompts: the first process's task, whose reply stops empty at its length; the two prompts
 *  of the process relaunched into a recreated workspace; and the prompt after the next relaunch. */
const LENGTH_STOPPED_TASK = "Plan the next step.";
const RECREATED_PROMPTS = ["Go on in the recreated workspace.", "Go on once more."] as const;
const RELAUNCHED_PROMPT = "Go on after the relaunch.";

/**
 * The overlay of Oh My Pi's settings that L7's first process starts with (`--config`), a file in
 * the pane's workspace. It turns compaction off. With compaction off, Oh My Pi has no recovery for
 * an empty `length` stop at the end of a turn (`SessionMaintenance.checkCompaction`,
 * packages/coding-agent/src/session/session-maintenance.ts), so the stopped turn stays the last
 * turn on the branch. A process lost while that recovery's retry runs leaves the same branch: the
 * recovery moves the branch back in memory only. The processes after the first start without the
 * overlay, so Oh My Pi recovers the stopped turn at their first prompt.
 */
const COMPACTION_OFF = "compaction-off.yml";

/**
 * The stand-in's reply cut at its output limit before any content: an Anthropic stream with no
 * content block whose `stop_reason` is `max_tokens`, which Oh My Pi reads as an empty `length`
 * stop. It reports the cache use of every other main reply (`streamed`). It reports no output
 * token. For a stop that reports some, Oh My Pi's recovery adds a retry reminder to the live
 * process's context and never to its transcript (`SessionMaintenance.checkCompaction`), a cause of
 * its own that would hide this row's.
 */
function emptyLengthStop(id: string): Response {
  const events: [string, unknown][] = [
    [
      "message_start",
      {
        type: "message_start",
        message: {
          id,
          type: "message",
          role: "assistant",
          model: "standin-model",
          content: [],
          stop_reason: null,
          stop_sequence: null,
          usage: {
            input_tokens: 5,
            output_tokens: 0,
            cache_read_input_tokens: 4096,
            cache_creation_input_tokens: 256,
            cache_creation: { ephemeral_5m_input_tokens: 256, ephemeral_1h_input_tokens: 0 },
          },
        },
      },
    ],
    [
      "message_delta",
      {
        type: "message_delta",
        delta: { stop_reason: "max_tokens", stop_sequence: null },
        usage: { output_tokens: 0 },
      },
    ],
    ["message_stop", { type: "message_stop" }],
  ];
  return new Response(
    events.map(([name, data]) => `event: ${name}\ndata: ${JSON.stringify(data)}\n\n`).join(""),
    { headers: { "content-type": "text/event-stream" } }
  );
}

/** The text of the message before each copy of the recreated-workspace notice in `request`: where
 *  the request places the notice. */
function noticePlaces(request: Request): string[] {
  const notice = workspaceRecreatedNotice({ LEGION_WORKSPACE_RECREATED: "true" }, PANE.tree);
  const texts = ownMessages(request.body).map((message) => textsOf(message).join("\n"));
  return texts.flatMap((text, at) => (text === notice?.content ? [texts[at - 1] ?? ""] : []));
}

test.skipIf(skip)(
  "L7: a relaunch after a recreated workspace whose first prompt's reply stopped empty at its length keeps the request prefix",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    /** What the role launcher tells each process of the session (`LEGION_WORKSPACE_RECREATED`).
     *  The pane reads its `env` at each process's start (`runLegionPane`), so the value set before
     *  a relaunch is that process's. */
    const launch = { LEGION_WORKSPACE_RECREATED: "false" };
    const { pane } = await prefixPane({
      env: launch,
      args: ["--config", COMPACTION_OFF],
      prepare: ({ workspace }) =>
        writeFile(path.join(workspace, COMPACTION_OFF), "compaction:\n  enabled: false\n"),
      prompt: () => [LENGTH_STOPPED_TASK],
      reply: (_request, nth) =>
        nth === 1
          ? emptyLengthStop(`msg_${nth}`)
          : streamed([{ type: "text", text: `Noted ${nth}.` }], `msg_${nth}`),
    });

    // The daemon relaunches the session (`--resume`) in a recreated workspace. pi-legion saves the
    // notice at `session_start`, after the stopped turn. The first prompt's recovery moves the
    // branch back past the stopped turn and the saved copy, and the live context keeps that copy.
    // pi-legion sends the notice again, and the run saves it after the prompt.
    launch.LEGION_WORKSPACE_RECREATED = "true";
    await pane.resume([], [...RECREATED_PROMPTS], { args: [] });
    const recreated = pane.main().length;
    // The daemon relaunches the session again, in the same workspace.
    launch.LEGION_WORKSPACE_RECREATED = "false";
    await pane.resume([], [RELAUNCHED_PROMPT], { args: [] });

    const main = pane.main();
    const lastBefore = main[recreated - 1] as Request;
    const firstAfter = main[recreated];
    if (firstAfter === undefined) throw new Error("the relaunched process sent no main request");
    expect(conversation(firstAfter)).toContain(RELAUNCHED_PROMPT);
    // Each request carries the notice once, after the prompt that the run saved it with.
    expect({
      firstDifference: describeDifference(firstRequestDifference(lastBefore.body, firstAfter.body)),
      noticeBefore: noticePlaces(lastBefore),
      noticeAfter: noticePlaces(firstAfter),
    }).toEqual({
      firstDifference: undefined,
      noticeBefore: [RECREATED_PROMPTS[0]],
      noticeAfter: [RECREATED_PROMPTS[0]],
    });
  },
  COLD_PANE_GUARD_MS
);
