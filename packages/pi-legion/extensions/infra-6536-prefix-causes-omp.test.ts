import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { cp, readFile, rm, writeFile } from "node:fs/promises";
import * as path from "node:path";
import { roleTopic } from "@legion/contracts";
import { daemonContract } from "@legion/contracts/daemon-contract";
import {
  type Cleanup,
  describeDifference,
  firstRequestDifference,
  isSelfCheck,
  isSummarization,
  type LegionPane,
  type LegionPaneOptions,
  legionPaneClaimToken,
  ompNatsGuard,
  type PaneStep,
  type Request,
  runLegionPane,
  type StandinProvider,
} from "@legion/pi-shared/test/omp-harness";
import { ompScratch } from "@legion/pi-shared/test/test-paths";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { until } from "@legion/test-fixtures/wait";
import {
  conversation,
  HOOK_EXTENSION,
  MODEL,
  roleLaneCards,
  streamed,
} from "../test/infra-6536-rows";

// Claim bootstrap can outlast Oh My Pi's session_start budget, while a card starts the first run.
// The legion tool must already be present: adding it after bootstrap would invalidate the
// provider's cached prefix. The row compares two requests of the same real session, before and
// after registration, using a reasoning Claude model and the worker's prompt-hook shape.
//
// LEGION_TEST_OMP names the binary (the repository's .omp-pin) and LEGION_TEST_NATS_URL a
// JetStream NATS server, which a pane's Envoy registration and every card need. A run without both
// skips, except on GitHub Actions (`ompNatsGuard`).
const { skip, setup } = ompNatsGuard();

// Cold startup includes the host's 30-second session_start budget. The row and its cleanup need
// the same guard, rather than Bun's five-second default.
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

/** What a settled prefix pane left, beside every pane's own record. */
interface PrefixPane extends LegionPane {
  /** The main requests the gateway served, in order. */
  readonly main: () => Request[];
}

/** A role-lane card can wake the pane while its claim registration is held. */
async function prefixPane(options: {
  readonly prompt: (card: (summary: string) => PaneStep) => readonly (string | PaneStep)[];
  readonly reply: (request: Request, nth: number) => Response;
  readonly answer?: LegionPaneOptions["answer"];
}): Promise<{ readonly pane: PrefixPane }> {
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
      providers: PROVIDERS,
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
  return { pane: { ...pane, main } };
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

/**
 * A copy of this plugin in the layout a worker image carries it: the root's manifest, whose one
 * extension is the bundle at `dist/legion.js` that the package's `build` script makes (the same
 * `--external` host packages), with the daemon contract this checkout speaks written into it as
 * a pack writes it (`daemonContract`: a bundle outside a checkout reads its contract from its
 * manifest), and the root's `agents/`. Returns the root, which a pane loads, and the bundle,
 * which a relaunch onto another build rewrites.
 */
async function legionPluginCopy(): Promise<{ readonly root: string; readonly bundle: string }> {
  const packageRoot = path.resolve(import.meta.dir, "..");
  const manifestPath = path.join(packageRoot, "package.json");
  const manifest = await Bun.file(manifestPath).json();
  const packed = {
    ...manifest,
    omp: { ...manifest.omp, extensions: ["dist/legion.js"] },
    legion: { ...manifest.legion, daemonApiVersion: daemonContract(manifest, packageRoot) },
  };
  const external = [...String(manifest.scripts.build).matchAll(/--external (\S+)/g)].map(
    ([, name]) => name as string
  );
  const root = ompScratch("legion-plugin-copy-");
  cleanup.push(() => rm(root, { recursive: true, force: true }));
  const built = await Bun.build({
    entrypoints: [path.join(import.meta.dir, "legion.ts")],
    outdir: path.join(root, "dist"),
    target: "bun",
    format: "esm",
    external,
    // The modules that import the manifest inline the packed one, as the pack's bundle does.
    plugins: [
      {
        name: "packed-manifest",
        setup(build) {
          build.onLoad({ filter: /\/pi-legion\/package\.json$/ }, (args) => {
            if (args.path !== manifestPath) throw new Error(`another manifest: ${args.path}`);
            return { contents: JSON.stringify(packed), loader: "json" };
          });
        },
      },
    ],
  });
  if (!built.success) throw new AggregateError(built.logs, "the plugin copy did not build");
  await writeFile(path.join(root, "package.json"), JSON.stringify(packed));
  await cp(path.join(packageRoot, "agents"), path.join(root, "agents"), { recursive: true });
  return { root, bundle: path.join(root, "dist", "legion.js") };
}

/** The phrase this case puts in front of the `legion` tool's description in the next build. */
const NEXT_BUILD = "LEGION-TOOL-DESCRIPTION-OF-THE-NEXT-BUILD. ";

/** The stand-in's one provider for a case that reads the tool definitions a session sent: Oh My
 *  Pi records them only for a provider that keeps the request's tool declaration
 *  (`supports-mid-conversation-tool-changes` in its catalog), which it sets for Anthropic's own
 *  provider key, the key the deployment's models.yml gives its gateway. */
const ANTHROPIC: readonly StandinProvider[] = [
  { provider: "anthropic", models: [MODEL], reasoning: true },
];

// A relaunch onto a plugin build whose `legion` tool description differs (a pod update,
// `replace_pod`, an image move) would change the tools, which come first in every request, and the
// provider would write the whole prompt cache again. The tool keeps the description the session's
// requests carried, which Oh My Pi records (`tool-definitions`), and the new one goes once after
// the last message (`@legion/pi-shared/sent-tool-definitions`). Both lives load one packed copy of
// the plugin, whose bundle the relaunch changes in that description alone.
test.skipIf(skip)(
  "K1 T legion: a relaunch onto a plugin build whose legion tool description differs keeps the request prefix and gets the new description once at the tail",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const { binary, nats } = setup();
    const copy = await legionPluginCopy();
    const pane = await runLegionPane(
      binary,
      [[{ type: "text", text: "Noted 1." }]],
      {
        name: "tdesc",
        role: "architect",
        tree: "TDESC-1",
        issue: "TDESC-1",
        nats,
        prompt: "First task.",
        providers: ANTHROPIC,
        legionPlugin: copy.root,
      },
      cleanup
    );
    const bundle = await readFile(copy.bundle, "utf8");
    // The tool's description in the bundle: the call that builds it, found by its code, so the
    // next build's description is this one with the phrase in front.
    const call = "description: legionToolDescription(";
    expect(bundle.split(call)).toHaveLength(2);
    await writeFile(
      copy.bundle,
      bundle.replace(call, `description: ${JSON.stringify(NEXT_BUILD)} + legionToolDescription(`)
    );
    await pane.resume(
      [[{ type: "text", text: "Noted 2." }], [{ type: "text", text: "Noted 3." }]],
      ["Second task.", "Third task."]
    );

    const [before, after, next, ...rest] = pane.turns() as [Request, Request, Request];
    expect(rest).toEqual([]);
    const tools: unknown[] = Array.isArray(before.body.tools) ? before.body.tools : [];
    const stored = await pane.transcriptEntries("tool-definitions");
    const sent = before.body.messages;
    const resumed = after.body.messages;
    if (!Array.isArray(sent) || !Array.isArray(resumed)) {
      throw new Error("a request has no list of messages");
    }
    const count = (text: string): number => text.split(NEXT_BUILD).length - 1;
    expect({
      legionToolInFirstRequest: tools.some(
        (tool) =>
          typeof tool === "object" && tool !== null && "name" in tool && tool.name === "legion"
      ),
      legionDefinitionRecorded: JSON.stringify(stored).includes('"name":"legion"'),
      firstDifference: describeDifference(firstRequestDifference(before.body, after.body)),
      newDescriptionAtTail: count(JSON.stringify(resumed.slice(sent.length))),
      newDescriptionInRequest: count(JSON.stringify(after.body)),
      // The new description goes once: the next request repeats this one, the description
      // where it went.
      nextDifference: describeDifference(firstRequestDifference(after.body, next.body)),
      newDescriptionInNext: count(JSON.stringify(next.body)),
    }).toEqual({
      legionToolInFirstRequest: true,
      legionDefinitionRecorded: true,
      firstDifference: undefined,
      newDescriptionAtTail: 1,
      newDescriptionInRequest: 1,
      nextDifference: undefined,
      newDescriptionInNext: 1,
    });
  },
  COLD_PANE_GUARD_MS
);
