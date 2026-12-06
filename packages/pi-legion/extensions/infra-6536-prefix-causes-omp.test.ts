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
// first request. O14 is a background job's result that reaches the session while a client's
// handoff writes its document: the run it starts sends the conversation the handoff commits, which
// the session's next relaunch continues. L7 is the recreated-workspace notice saved after a turn
// that stopped empty at its `length`, which Oh My Pi's recovery of that stop used to take off
// the branch, across the session's next relaunch. O7a–O7c are Anthropic `tool_choice` handling:
// a forced choice that falls back to `auto` on a model that takes no forced choices
// (`claude-opus-5-5`), a no-tools turn with no provider-run tool attached, which runs no tool
// call its reply makes and continues once with `tool_choice: none`, and a caller's forced choice
// on a model that takes forced choices (`claude-opus-5`). O13a is a handoff right after a run
// with no provider-run tool attached: the first handoff request keeps the run's system prompt
// and thinking settings and sends no `tool_choice`.
//
// The pane is a Legion pane as the daemon launches one: the pinned binary in RPC mode with
// pi-envoy and pi-legion from this checkout (`runLegionPane`), and in front of them
// `test/system-prompt-block-hook.ts`, a fixture with `@bopstack/pi-codegraph`'s
// `before_agent_start` hook, as the worker image loads pi-codegraph. The model is
// `claude-opus-5-5` under a stand-in provider whose rows reason (`StandinProvider.reasoning`):
// Oh My Pi's catalog rule for that id binds its thinking to the prompt prefix, as it does for the
// deployment's model. O7a–O7c and O13a key the stand-in provider `anthropic`, as a deployment's
// models.yml keys its gateway (`gatewayProvider`), and O7c runs on `claude-opus-5`, whose thinking
// is bound to no prefix (`UNBOUND_MODEL`). Every reply says it read and wrote the prompt cache
// (`messageStream`'s `cache`), so Oh My Pi holds a live five-minute entry, as a session on the
// gateway does.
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
 * The provider of O7a–O7c and O13a: the stand-in under the key `anthropic`, as a deployment's
 * models.yml names its gateway. Oh My Pi's catalog gives a Claude model per-message effort only
 * under that provider (`supports-per-message-effort` in the `on "anthropic"
 * "cloudflare-ai-gateway"` rules, packages/catalog/src/compat/rules/classes/anthropic.kdl), so a
 * changed effort goes out as a control at its place among the messages, and the top-level effort
 * stays.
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

/** O7c's model: an id that by its catalog rule takes a caller's forced tool choice, which
 *  `claude-opus-5-5` (`MODEL`, O7a) does not, and binds its thinking to no prompt prefix (only
 *  Opus 5.5 is bound). */
const UNBOUND_MODEL = "claude-opus-5";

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
    // notice at `session_start`, after the stopped turn. The first prompt's recovery drops the
    // stopped turn and keeps the rows saved after it on the branch, as the live context keeps
    // them, so the notice stays after the task it was saved behind and is not sent again.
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
    // Each request carries the notice once, where `session_start` saved it: after the stopped task.
    expect({
      firstDifference: describeDifference(firstRequestDifference(lastBefore.body, firstAfter.body)),
      noticeBefore: noticePlaces(lastBefore),
      noticeAfter: noticePlaces(firstAfter),
    }).toEqual({
      firstDifference: undefined,
      noticeBefore: [LENGTH_STOPPED_TASK],
      noticeAfter: [LENGTH_STOPPED_TASK],
    });
  },
  COLD_PANE_GUARD_MS
);

/** The hidden reminder Oh My Pi appends to a warm Anthropic turn that takes no tool call when
 *  no provider-run tool is attached (`toolFreeTurnPrompt`, packages/agent/src/agent-loop.ts). */
const NO_TOOL_REMINDER = "Tools disabled for this reply";

/** What Anthropic keys the cached messages on besides the tools, system blocks and messages:
 *  `tool_choice`, `thinking` and `output_config`. */
function messagesCacheSettings(request: Request): {
  readonly tool_choice: unknown;
  readonly thinking: unknown;
  readonly output_config: unknown;
} {
  return {
    tool_choice: request.body.tool_choice,
    thinking: request.body.thinking,
    output_config: request.body.output_config,
  };
}

/** `request`'s body with only its `tools` and `system` parts, for checking that a request kept
 *  the cached tools and system prompt bytes (`firstRequestDifference`). */
function toolsAndSystem(request: Request): Record<string, unknown> {
  return { tools: request.body.tools, system: request.body.system };
}

/** The wire names of the tools sent in `request`. */
function toolNamesIn(request: Request): string[] {
  const tools: unknown[] = Array.isArray(request.body.tools) ? request.body.tools : [];
  return tools.flatMap((tool) =>
    typeof tool === "object" && tool !== null && "name" in tool && typeof tool.name === "string"
      ? [tool.name]
      : []
  );
}

/** The wire name of `name` in `request`'s tool list: `name` itself, or its escaped form
 *  (`<prefix>_<name>`) on a provider whose compat escapes built-in tool names (`umans`). */
function wireToolName(request: Request, name: string): string {
  const names = toolNamesIn(request);
  const found = names.find((wire) => wire === name || wire.endsWith(`_${name}`));
  if (found === undefined) {
    throw new Error(`the request carries no tool named ${name}: [${names.join(", ")}]`);
  }
  return found;
}

/** O7's file, which O7b, O7c and O7d read, and a line of it that proves the forced `read` ran. */
const O7_FILE = "o7-notes.md";
const O7_LINE = "The line O7 reads from disk.";
const O7_NEXT_PROMPT = "Go on after the O7 step.";

// Proves that `/force:read` on a model that does not take forced tool choices (`claude-opus-5-5`)
// falls back to omitting `tool_choice` instead of sending an explicit `{type: "auto"}`, and that
// the next request keeps the prefix and cache settings. No text reply is treated as the forced
// tool's success. Fails at the release base because `buildParams` rewrites the unsupported forced
// choice to `tool_choice: {type: "auto"}` on the forced request (and sends `tool_choice: {type:
// "none"}` on the following request).
test.skipIf(skip)(
  "K1 O7a: a forced tool choice that falls back to auto sends no tool_choice, and the next request keeps the prefix",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const frames: object[] = [];
    const { pane } = await prefixPane({
      providers: gatewayProvider(MODEL),
      onFrame: (frame) => frames.push(frame),
      prompt: () => [],
      whileUp: async (rpc) => {
        await setThinkingLevel(rpc, frames, "high");
        await promptThenSettle(rpc, frames, "Answer the first O7a task.");
        await promptThenSettle(rpc, frames, `/force:read Read ${O7_FILE}.`);
        await promptThenSettle(rpc, frames, O7_NEXT_PROMPT);
      },
      reply: (_request, nth) => streamed([{ type: "text", text: `Noted ${nth}.` }], `msg_${nth}`),
    });

    const main = pane.main();
    expect(main).toHaveLength(3);
    const [before, forced, next] = main as [Request, Request, Request];
    expect(before.body.tool_choice).toBeUndefined();
    expect({
      forced: {
        firstDifference: describeDifference(firstRequestDifference(before.body, forced.body)),
        settings: messagesCacheSettings(forced),
      },
      next: {
        firstDifference: describeDifference(firstRequestDifference(forced.body, next.body)),
        settings: messagesCacheSettings(next),
      },
    }).toEqual({
      forced: {
        firstDifference: undefined,
        settings: messagesCacheSettings(before),
      },
      next: {
        firstDifference: undefined,
        settings: messagesCacheSettings(before),
      },
    });
  },
  COLD_PANE_GUARD_MS
);

// Proves that a warm turn taking no tool call (the second turn of `/force:read`, whose queued
// directive is `"none"`), with no provider-run tool attached, omits `tool_choice` and asks for no
// tool call in its messages. Its reply calls `read` anyway: that call does not run (the host pairs
// it with a skipped result), and the turn makes its one continuation, which sends
// `tool_choice: {type: "none"}` with the first request's tools and system bytes. The next
// prompt's request keeps the prefix and cache settings of the turn that took no tool call. Fails
// at the release base because the no-tools turn sends `tool_choice: {type: "none"}` (and runs the
// streamed tool call).
test.skipIf(skip)(
  "K1 O7b: a turn that takes no tool call, with no provider-run tool attached, sends no tool_choice, runs no tool call its reply makes and continues once with tool_choice none, and the next request keeps the prefix",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const frames: object[] = [];
    const { pane } = await prefixPane({
      providers: gatewayProvider(MODEL),
      prepare: ({ workspace }) => writeFile(path.join(workspace, O7_FILE), `${O7_LINE}\n`),
      onFrame: (frame) => frames.push(frame),
      prompt: () => [],
      whileUp: async (rpc) => {
        await setThinkingLevel(rpc, frames, "high");
        await promptThenSettle(rpc, frames, "Answer the first O7b task.");
        await promptThenSettle(rpc, frames, `/force:read Read ${O7_FILE}.`);
        await promptThenSettle(rpc, frames, O7_NEXT_PROMPT);
      },
      reply: (request, nth) =>
        nth === 2 || nth === 3
          ? streamed([call(wireToolName(request, "read"), { path: O7_FILE })], `msg_${nth}`)
          : streamed([{ type: "text", text: `Noted ${nth}.` }], `msg_${nth}`),
    });

    // The run's five main requests: the warm prompt, the forced one, the turn that takes no tool
    // call, that turn's continuation, and the next prompt.
    const main = pane.main();
    const [warm, before, noTools, continuation, next] = main;
    if (
      warm === undefined ||
      before === undefined ||
      noTools === undefined ||
      continuation === undefined ||
      next === undefined
    ) {
      throw new Error(
        `expected warm, forced, no-tools, continuation and next requests; got ${main.length}`
      );
    }
    expect(warm.body.tool_choice).toBeUndefined();
    expect({
      requestCount: main.length,
      noTools: {
        hasReminder: newestMessage(noTools.body).includes(NO_TOOL_REMINDER),
        firstDifference: describeDifference(firstRequestDifference(before.body, noTools.body)),
        settings: messagesCacheSettings(noTools),
      },
      // The continuation sends a hard `none` with the first request's tools and system blocks byte
      // for byte: the first difference names the byte where they part, leaving out `cache_control`,
      // and the comparison of the two whole serializations covers those keys and any added block.
      continuation: {
        toolChoice: continuation.body.tool_choice,
        toolsAndSystemDifference: describeDifference(
          firstRequestDifference(toolsAndSystem(warm), toolsAndSystem(continuation))
        ),
        sameToolsAndSystemBytes:
          JSON.stringify(toolsAndSystem(continuation)) === JSON.stringify(toolsAndSystem(warm)),
        // The forced turn's `read` ran and its result carries the file's line; the `read` the
        // turn that takes no tool call streamed did not run, and its result is the host's error.
        toolResults: toolResultsIn(continuation).map((result) => ({
          isError: result.is_error,
          readTheFile: result.text.includes(O7_LINE),
        })),
      },
      next: {
        isNextPrompt: newestMessage(next.body).includes(O7_NEXT_PROMPT),
        firstDifference: describeDifference(firstRequestDifference(noTools.body, next.body)),
        settings: messagesCacheSettings(next),
      },
    }).toEqual({
      requestCount: 5,
      noTools: {
        hasReminder: true,
        firstDifference: undefined,
        settings: messagesCacheSettings(warm),
      },
      continuation: {
        toolChoice: { type: "none" },
        toolsAndSystemDifference: undefined,
        sameToolsAndSystemBytes: true,
        toolResults: [
          { isError: false, readTheFile: true },
          { isError: true, readTheFile: false },
        ],
      },
      next: {
        isNextPrompt: true,
        firstDifference: undefined,
        settings: messagesCacheSettings(warm),
      },
    });
  },
  COLD_PANE_GUARD_MS
);

// Proves the kept setting for a caller's forced tool choice (`/force:read`) on a thinking model
// that takes forced choices (`claude-opus-5`): the forced request goes out with the named
// `tool_choice` and thinking off, keeps the cached tools and system bytes, and its tool runs;
// the request after it (the second turn of `/force:read`, whose directive is `"none"`) continues
// the request before the forced one with its original cache settings. Fails at the release base
// on the request after the forced one (which sends `tool_choice: {type: "none"}`), not on the
// forced request.
test.skipIf(skip)(
  "K1 O7c: after a caller's forced tool choice, the forced request keeps the tools and system bytes and its tool runs, and the request after it continues the request before the forced one",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const frames: object[] = [];
    const { pane } = await prefixPane({
      providers: gatewayProvider(UNBOUND_MODEL),
      prepare: ({ workspace }) => writeFile(path.join(workspace, O7_FILE), `${O7_LINE}\n`),
      onFrame: (frame) => frames.push(frame),
      prompt: () => [],
      whileUp: async (rpc) => {
        await setThinkingLevel(rpc, frames, "high");
        await promptThenSettle(rpc, frames, "Answer the first O7c task.");
        await promptThenSettle(rpc, frames, `/force:read Read ${O7_FILE}.`);
      },
      reply: (request, nth) =>
        nth === 2
          ? streamed([call(wireToolName(request, "read"), { path: O7_FILE })], `msg_${nth}`)
          : streamed([{ type: "text", text: `Noted ${nth}.` }], `msg_${nth}`),
    });

    const main = pane.main();
    expect(main).toHaveLength(3);
    const [before, forced, after] = main as [Request, Request, Request];
    // Precondition: the request before the forced one thinks and sends no tool_choice.
    expect(before.body.tool_choice).toBeUndefined();
    expect(before.body.output_config).toEqual({ effort: "high" });
    const forcedReadResult = toolResultsIn(after)[0];
    // The forced request keeps tools and system bytes, sends the named tool_choice with thinking
    // off, and its `read` ran (its result carries the file's line on the next request).
    expect({
      toolsAndSystemDifference: describeDifference(
        firstRequestDifference(toolsAndSystem(before), toolsAndSystem(forced))
      ),
      settings: messagesCacheSettings(forced),
      forcedReadRan:
        forcedReadResult !== undefined &&
        !forcedReadResult.is_error &&
        forcedReadResult.text.includes(O7_LINE),
    }).toEqual({
      toolsAndSystemDifference: undefined,
      settings: {
        tool_choice: { type: "tool", name: "read" },
        thinking: undefined,
        output_config: { effort: "low" },
      },
      forcedReadRan: true,
    });
    // The request after the forced one continues the request before the forced one with the same
    // cache settings (no tool_choice, thinking back on at high effort).
    expect({
      firstDifference: describeDifference(firstRequestDifference(before.body, after.body)),
      settings: messagesCacheSettings(after),
    }).toEqual({
      firstDifference: undefined,
      settings: messagesCacheSettings(before),
    });
  },
  COLD_PANE_GUARD_MS
);

// Proves O13's fixed first handoff request when no provider-run tool is attached: right after a
// run, the outgoing first handoff request keeps the run's tools, system prompt, messages prefix
// and thinking settings, and sends no `tool_choice`. Fails at the release base naming the first
// differing byte in the system prompt (and sending `tool_choice: {type: "none"}`).
test.skipIf(skip)(
  "K1 O13a: a handoff right after a run, with no provider-run tool attached, sends the run's system prompt, thinking settings and no tool_choice",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const frames: object[] = [];
    const { pane } = await prefixPane({
      providers: gatewayProvider(MODEL),
      config: O14_CONFIG,
      onFrame: (frame) => frames.push(frame),
      prompt: () => [],
      answer: (url, body) => {
        if (url.pathname !== "/anthropic/v1/messages") return undefined;
        const request: Request = { path: url.pathname, body };
        if (isHandoffRequest(request)) {
          return streamed([{ type: "text", text: HANDOFF_DOCUMENT }], "msg_handoff");
        }
        return undefined;
      },
      whileUp: async (rpc) => {
        await setThinkingLevel(rpc, frames, "high");
        await promptThenSettle(rpc, frames, ARCHIVED_TASK);
        const handedOff = frames.length;
        rpc.send({ type: "handoff" });
        const answered = await until("omp to answer the handoff", () =>
          handoffAnswer(frames.slice(handedOff))
        );
        if (answered.success !== true) {
          throw new Error(`omp refused the handoff: ${JSON.stringify(answered)}`);
        }
      },
      reply: (_request, nth) => streamed([{ type: "text", text: `Noted ${nth}.` }], `msg_${nth}`),
    });

    const main = pane.main();
    const handoffRequests = main.filter(isHandoffRequest);
    const before = main.filter((request) => !isHandoffRequest(request)).at(-1);
    const firstHandoff = handoffRequests[0];
    if (before === undefined || firstHandoff === undefined) {
      throw new Error(`expected a live request and a handoff request; got ${main.length}`);
    }
    // Precondition: the run's last request thinks at high effort and sends no tool_choice.
    expect(before.body.tool_choice).toBeUndefined();
    expect(before.body.output_config).toEqual({ effort: "high" });
    expect({
      handoffRequests: handoffRequests.length,
      firstDifference: describeDifference(firstRequestDifference(before.body, firstHandoff.body)),
      settings: messagesCacheSettings(firstHandoff),
    }).toEqual({
      handoffRequests: 1,
      firstDifference: undefined,
      settings: messagesCacheSettings(before),
    });
  },
  COLD_PANE_GUARD_MS
);
