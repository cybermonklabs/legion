import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { readFile } from "node:fs/promises";
import * as path from "node:path";
import { ROLE_TOPIC_PREFIX } from "@legion/contracts";
import {
  type Block,
  type Cleanup,
  call,
  deleteRelayCapturingStreams,
  describeDifference,
  firstRequestDifference,
  isSelfCheck,
  isSummarization,
  type LegionPane,
  type LegionPaneOptions,
  messageStream,
  ompNatsGuard,
  type PaneStep,
  type Request,
  refusalStream,
  roleLaneEnvelope,
  runLegionPane,
  type StandinProvider,
  sendRelayFrame,
} from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { until } from "@legion/test-fixtures/wait";
import { connect, headers, StringCodec } from "nats";
import { SYSTEM_PROMPT_HOOK_BLOCK } from "../test/system-prompt-block-hook";

// The inventory of R2 for the causes INFRA-6536's K1 names in pi-legion's reach
// (dispatch://INFRA-6536/artifact/k1-causes-md): each row drives one cause's input through two main
// requests of one session on the real Oh My Pi and asserts that the later request repeats the
// earlier one up to the end of its last message (`firstRequestDifference`, in the provider's cache
// order: the tools, the system blocks, the messages), so the prompt cache reads all of it again.
//
// Each pane is a Legion pane as the daemon launches one: the pinned binary in RPC mode with
// pi-envoy and pi-legion from this checkout (`runLegionPane`), and in front of them
// `test/system-prompt-block-hook.ts`, a synthetic extension with `@bopstack/pi-codegraph`'s
// `before_agent_start` hook, as the worker image loads pi-codegraph. The model is `claude-opus-5-5`
// under a stand-in provider whose rows reason (`StandinProvider.reasoning`): Oh My Pi's catalog rule
// for that id binds its thinking to the prompt prefix, as it does for the deployment's model. Every
// reply but a refusal says it read and wrote the prompt cache (`messageStream`'s `cache`), so Oh My
// Pi holds a live five-minute entry, as a session on the gateway does.
//
// The rows, the cause each holds and the fix that makes it pass:
// - `K1 C1` and `K1 C2` (FX1): Oh My Pi `18.18.6-sami.20261127-055727` runs `before_agent_start`
//   only for a run a prompt starts (`AgentSession.#prepareAgentStart`), so the hook's block is in
//   a prompt-started run's requests and not in a card-started run's, and both rows fail on that
//   pin, naming a system block. They pass on a cut that carries FX1's member.
// - `K1 C4` (FX3): pi-legion registered the `legion` tool only once the claim had booted, which can
//   outlast Oh My Pi's 30-second `session_start` budget, so the row fails naming the tools until
//   FX3's change to `extensions/legion.ts`.
// - `K1 T1` (FX8): a regression row, which passes since pi-legion 3cfa5068e made the model
//   fallback's return set the thinking level the session ran at before the fallback.
//
// LEGION_TEST_OMP names the binary (the repository's .omp-pin) and LEGION_TEST_NATS_URL a
// JetStream NATS server, which a pane's Envoy registration and every card need. A run without both
// skips, except on GitHub Actions (`ompNatsGuard`).
const { skip, setup } = ompNatsGuard();

// Each row starts a cold Oh My Pi pane, and the C4 row waits out Oh My Pi's 30-second
// `session_start` budget, so each needs more than Bun's 5000 ms default in every mode: the row takes
// `useRowGuard` for the shared wait's deadline and the same value as `test`'s third argument for
// Bun's row kill, and the afterEach, whose cleanup kills a real Oh My Pi, takes it as its hook
// timeout, as the rows of `legion-model-fallback-omp.test.ts` do.
const COLD_PANE_GUARD_MS = 300_000;

const cleanup: Cleanup = [];
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
}, COLD_PANE_GUARD_MS);

/** The pane's claim: a root architect's, the role whose cache writes K1 measured, and the one role
 *  the phase reminder leaves alone, so only a row's own cards and prompts start a run. */
const PANE = { name: "prefix", role: "architect", tree: "PREFIX-1", issue: "PREFIX-1" } as const;

/** The claim token `runLegionPane` names the pane's claim with (`legion-<name>-<issue>-<role>`):
 *  the claim's Envoy role, whose lane a card arrives on. */
const CLAIM_TOKEN = `legion-${PANE.name}-${PANE.issue.toLowerCase()}-${PANE.role}`;

/** The model of every row: an id whose catalog rule binds thinking to the prompt prefix. */
const MODEL = "claude-opus-5-5";

/** The stand-in's one provider, whose model reasons. */
const PROVIDERS: readonly StandinProvider[] = [
  { provider: "standin", models: [MODEL], reasoning: true },
];

/** The extension with pi-codegraph's hook, loaded before pi-envoy and pi-legion. */
const HOOK_EXTENSION = path.resolve(import.meta.dir, "../test/system-prompt-block-hook.ts");

/** What each reply says it did with the prompt cache: any read or write leaves a live entry. */
const CACHE_USE = { read: 4096, write: 256 } as const;

/** The gateway's answer to one main request: `blocks`, with the cache use every reply reports. */
function streamed(blocks: readonly Block[], id: string): Response {
  return new Response(messageStream(blocks, id, 5, { cache: CACHE_USE }), {
    headers: { "content-type": "text/event-stream" },
  });
}

/** The text of every message of a request, as JSON: where a card's summary or a prompt is found. */
function conversation(request: Request): string {
  return JSON.stringify(request.body.messages ?? null);
}

/** How many times the hook's block is in a request's system prompt. */
function hookBlocks(request: Request): number {
  const system = request.body.system;
  const blocks: unknown[] =
    typeof system === "string" ? [system] : Array.isArray(system) ? system : [];
  return blocks
    .map((block) =>
      typeof block === "string"
        ? block
        : typeof block === "object" && block !== null && "text" in block
          ? String(block.text)
          : ""
    )
    .reduce((count, text) => count + text.split(SYSTEM_PROMPT_HOOK_BLOCK).length - 1, 0);
}

/** A request's thinking setting: its `thinking` block and its `output_config`'s effort, which is
 *  where the Anthropic provider puts the session's thinking level for an adaptive model. */
function thinkingOf(request: Request): { readonly thinking: unknown; readonly effort: unknown } {
  const output = request.body.output_config;
  return {
    thinking: request.body.thinking ?? null,
    effort:
      typeof output === "object" && output !== null && "effort" in output ? output.effort : null,
  };
}

/** Where `next` first stops repeating `previous`, as a failing row prints it; undefined when it
 *  repeats all of it. */
function differenceOf(previous: Request, next: Request): string | undefined {
  const difference = firstRequestDifference(previous.body, next.body);
  return difference === undefined ? undefined : describeDifference(difference);
}

/** What a settled prefix pane left, beside every pane's own record. */
interface PrefixPane extends LegionPane {
  /** The main requests the gateway served, both lives', in order. */
  readonly main: () => Request[];
}

/**
 * Runs one Legion pane (`runLegionPane`) as this file's rows need it: the hook's extension loaded,
 * the reasoning `claude-opus-5-5`, and a gateway that answers each main request with `reply`
 * (`nth` counts them from 1, both lives) and every reply with cache use. `answer` is tried first
 * for every other request. `prompt` gets the case's card step (`card`): a step that hands the
 * session one Envoy card carrying `summary` on its claim's role lane, relayed on the session's own
 * subject as the listener relays it, once the session has registered with the listener; the run
 * the card starts is the step's run.
 */
async function prefixPane(options: {
  readonly prompt: (card: (summary: string) => PaneStep) => readonly (string | PaneStep)[];
  readonly reply: (request: Request, nth: number) => Response;
  readonly answer?: LegionPaneOptions["answer"];
  readonly providers?: readonly StandinProvider[];
  readonly config?: readonly string[];
  readonly env?: Readonly<Record<string, string>>;
}): Promise<{ readonly pane: PrefixPane; readonly card: (summary: string) => PaneStep }> {
  const { binary, nats } = setup();
  const connection = await connect({ servers: nats });
  cleanup.push(() => connection.close());
  // No stream another suite left on this server may answer the frames
  // (`deleteRelayCapturingStreams`).
  await deleteRelayCapturingStreams(connection);
  const codec = StringCodec();
  /** The stream sequence of the last card: one stream for the whole case, across both lives. */
  let seq = 0;
  const card =
    (summary: string): PaneStep =>
    async (requests) => {
      // The newest registration's session: the one the listener relays to.
      const sessionID = await until("the pane to register with the Envoy listener", () =>
        requests
          .filter((request) => request.path === "/v1/interests/subscribe")
          .map((request) => request.body.session_id)
          .filter((id): id is string => typeof id === "string" && id !== "")
          .at(-1)
      );
      seq += 1;
      await sendRelayFrame({
        connection,
        newHeaders: headers,
        sessionID,
        subject: `notifications.agent.${sessionID}`,
        seq,
        payload: codec.encode(
          roleLaneEnvelope(
            `${ROLE_TOPIC_PREFIX}${CLAIM_TOKEN}`,
            summary,
            `prefix-${seq}-${randomUUID()}`
          )
        ),
      });
    };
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
      config: options.config,
      env: options.env,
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
  // A main request is a Messages request that is a turn of the session's own conversation. Oh My
  // Pi's side requests are left out: the run-end self-check (`isSelfCheck`) and a compaction's
  // summary calls (`isSummarization`); the pane starts with no title call and no skills
  // (`spawnRpc`), so it sends no title request and no skill-description hint.
  const main = (): Request[] =>
    pane.requests.filter(
      (request) =>
        request.path === "/anthropic/v1/messages" &&
        !isSelfCheck(request) &&
        !isSummarization(request)
    );
  return { pane: { ...pane, main }, card };
}

test.skipIf(skip)(
  "K1 C1: a card-started first run and the next prompt-started run keep the request prefix",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const summary = `CARD-${randomUUID().slice(0, 8)}`;
    const task = "Legion task: read the card, then plan PREFIX-1.";
    const { pane } = await prefixPane({
      // The process's first run is the card's, as a relaunched architect's first run is the wake
      // of what waited for it; the daemon's task, a prompt, starts the next run.
      prompt: (card) => [card(summary), task],
      reply: (_request, nth) => streamed([{ type: "text", text: `Noted ${nth}.` }], `msg_${nth}`),
    });

    const main = pane.main();
    const prompted = main.findIndex((request) => conversation(request).includes(task));
    expect(prompted).toBeGreaterThan(0);
    const cardLast = main[prompted - 1] as Request;
    const promptFirst = main[prompted] as Request;
    // The request before the prompt's is the card run's: no request carried the task before it.
    expect(conversation(cardLast)).toContain(summary);
    expect({
      firstDifference: differenceOf(cardLast, promptFirst),
      hookBlocks: { cardRun: hookBlocks(cardLast), promptRun: hookBlocks(promptFirst) },
    }).toEqual({ firstDifference: undefined, hookBlocks: { cardRun: 1, promptRun: 1 } });
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "K1 C2: the first card-started request after a resume continues the last request before it",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const summary = `CARD-${randomUUID().slice(0, 8)}`;
    const { pane, card } = await prefixPane({
      // The first process's run is a prompt's, so its requests carry the hook's block.
      prompt: () => ["Legion task: plan PREFIX-1."],
      reply: (_request, nth) => streamed([{ type: "text", text: `Noted ${nth}.` }], `msg_${nth}`),
    });
    const before = pane.main();
    const lastBefore = before.at(-1) as Request;
    expect(hookBlocks(lastBefore)).toBe(1);

    // The process is gone; the daemon relaunches it on the same session (`--resume`) against the
    // same stand-in, whose URL is part of the prompt cache's key, well inside the entry's five
    // minutes. Its first run is a card's.
    await pane.resume([], [card(summary)]);
    const firstAfter = pane.main()[before.length] as Request;
    expect(conversation(firstAfter)).toContain(summary);
    expect({
      firstDifference: differenceOf(lastBefore, firstAfter),
      hookBlocks: { beforeResume: hookBlocks(lastBefore), afterResume: hookBlocks(firstAfter) },
    }).toEqual({ firstDifference: undefined, hookBlocks: { beforeResume: 1, afterResume: 1 } });
  },
  COLD_PANE_GUARD_MS
);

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
      firstDifference: differenceOf(first, second),
    }).toEqual({ legionToolInFirstRequest: true, firstDifference: undefined });
  },
  COLD_PANE_GUARD_MS
);

/** The model the host's chain steps to: a second reasoning model under the same stand-in. */
const FALLBACK_MODEL = "weak-model";

test.skipIf(skip)(
  "K1 T1: a fallback return keeps the thinking level of the requests before the fallback",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    /** Whether the host has walked its chain: a request has gone to the fallback model. */
    let fellBack = false;
    const { pane } = await prefixPane({
      // One assignment, one run, as the first row of `legion-model-fallback-omp.test.ts` runs it:
      // the model refuses before any output until the host walks its chain, the run then asks the
      // fallback model again each second, and it ends at its first request back on the model it
      // fell back from, whenever the return comes.
      prompt: () => ["Legion task: plan PREFIX-1."],
      providers: [{ provider: "standin", models: [MODEL, FALLBACK_MODEL], reasoning: true }],
      // INFRA's operator overlay's shape (`overlay` in `legion-model-fallback-omp.test.ts`): the
      // fallback on and no revert of the host's own, so the return is pi-legion's. The session runs
      // at `high`, and the chain's step names `low`, so the walk moves the level as a step to a
      // model run at another level does; `claude-opus-5-5` names no default level, so a return that
      // sets the model alone keeps `low` (`#reapplyThinkingLevel`, session/model-controls.ts).
      config: [
        "defaultThinkingLevel: high",
        "retry:",
        "  modelFallback: true",
        "  fallbackRevertPolicy: never",
        "  fallbackChains:",
        `    standin/${MODEL}: [standin/${FALLBACK_MODEL}:low]`,
      ],
      // A wait of seconds rather than a deployment's hour, under a cap well above it.
      env: { LEGION_REFUSAL_COOLDOWN_MS: "4000", LEGION_REFUSAL_COOLDOWN_MAX_MS: "600000" },
      reply: (request, nth) => {
        if (request.body.model === FALLBACK_MODEL) {
          fellBack = true;
          return streamed([call("bash", { command: "sleep 1" })], `ping_${nth}`);
        }
        if (!fellBack) {
          return new Response(refusalStream(`refusal_${nth}`), {
            headers: { "content-type": "text/event-stream" },
          });
        }
        return streamed([{ type: "text", text: "Done." }], `msg_${nth}`);
      },
    });

    const main = pane.main();
    const models = main.map((request) => request.body.model);
    const fellBackAt = models.indexOf(FALLBACK_MODEL);
    const returnedAt = models.findIndex((model, index) => index > fellBackAt && model === MODEL);
    expect(fellBackAt).toBeGreaterThan(0);
    expect(returnedAt).toBeGreaterThan(fellBackAt);
    const lastBefore = main[fellBackAt - 1] as Request;
    // The walk did move the level: the fallback's requests ran at the step's own effort.
    expect(thinkingOf(main[fellBackAt] as Request).effort).not.toEqual(
      thinkingOf(lastBefore).effort
    );
    expect(thinkingOf(main[returnedAt] as Request)).toEqual(thinkingOf(lastBefore));
  },
  COLD_PANE_GUARD_MS
);
