// The wiring of the report of model requests (`src/model-requests.ts`) in this entry: a session's
// `session_shutdown` reaches the reporter's shutdown and waits for it. The reporter's own rows are
// `src/model-requests*.test.ts`; this file runs the entry's real handlers in one process, as
// `legion-role-claim.test.ts` does, and stays under 1,000 lines.
import { afterAll, afterEach, beforeAll, beforeEach, expect, mock, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import path, { join } from "node:path";
import { roleToken } from "@legion/contracts";
import type { ZodNumberProperty } from "@legion/pi-shared/pi-types";
import { hostAgentRegistryMock } from "@legion/pi-shared/test/host-registry";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { captureEnvironment, type EnvironmentRestore } from "@legion/test-fixtures/environment";
import { turn } from "@legion/test-fixtures/fake-clock";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { logger } from "@oh-my-pi/pi-utils";
import type envoyEntryDefault from "../../pi-envoy/extensions/envoy";
import type { resetNatsConnectForTests as ResetNatsConnectForTests } from "../../pi-envoy/extensions/envoy";
import { GOES_AGAIN } from "../src/model-requests-test-support";
import type legionEntryDefault from "./legion";

/** The daemon's golden registration answer (`packages/daemon/internal/api`), so a field the daemon
 * adds to it reaches the stub below. */
const registered: Record<string, unknown> = JSON.parse(
  readFileSync(
    path.resolve(import.meta.dir, "../../contracts/fixtures/daemon-api/register.json"),
    "utf8"
  )
);

// The dial the Envoy entry opens NATS with, handed to it once that entry is loaded below, and put
// back after this file (`resetNatsConnectForTests`), as `legion-role-claim.test.ts` does: the slot
// is the process's. No row here dials it: the pane's Envoy session never starts.
const natsStandInConnect = async () => ({
  isClosed: () => false,
  closed: () => new Promise<void>(() => undefined),
  close: async () => undefined,
  drain: async () => undefined,
  flush: async () => undefined,
  subscribe: () => ({
    unsubscribe: () => undefined,
    [Symbol.asyncIterator]: async function* () {
      await new Promise<never>(() => undefined);
    },
  }),
});

mock.module("@oh-my-pi/pi-coding-agent", () => ({
  copyToClipboard: async () => undefined,
  ...hostAgentRegistryMock,
}));

// An envoy.json that holds no section, so the pane takes Dispatch and Envoy from the variables the
// row sets; made, and both entries loaded, in the `beforeAll` below.
const envoyConfigDirectory = temporaryDirectory("legion-model-requests-envoy-config");
const envoyConfigFile = join(envoyConfigDirectory, "envoy.json");

/** The pane's state directory, its working directory and the `dispatch` command's state: the
 *  row's own, removed after it. */
const paneDirectory = temporaryDirectories("legion-model-requests-pane");

let envoyExtension: typeof envoyEntryDefault;
let legionExtension: typeof legionEntryDefault;
let resetNatsConnectForTests: typeof ResetNatsConnectForTests | undefined;
let restoreEnvironment: EnvironmentRestore | undefined;

beforeAll(async () => {
  writeFileSync(envoyConfigFile, "{}\n");
  // Every name the row or the entries write, put back when this file ends (`legion-role-claim.test.ts`
  // says why each is among them).
  restoreEnvironment = captureEnvironment([
    "ENVOY_CONFIG_FILE",
    "OMP_PROFILE",
    "PI_CODING_AGENT_DIR",
    "PATH",
    "DISPATCH_HOST",
    "DISPATCH_SESSION_ID",
    "DISPATCH_URL",
    "DISPATCH_TOKEN",
    "DISPATCH_STATE_DIR",
    "ENVOY_NATS_URL",
    "ENVOY_URL",
    "HOME",
    "BUN_RUNTIME_TRANSPILER_CACHE_PATH",
    "LEGION_BOOT_TOKEN",
    "LEGION_DAEMON_URL",
    "LEGION_GENERATION",
    "LEGION_ISSUE",
    "LEGION_ROLE",
    "LEGION_STATE_DIR",
    "LEGION_TREE",
  ]);
  process.env.ENVOY_CONFIG_FILE = envoyConfigFile;
  delete process.env.OMP_PROFILE;
  delete process.env.PI_CODING_AGENT_DIR;
  // Loaded here, not imported at the top: the entries must load after the mock above and the
  // environment just set. A module instance of their own (the query), so no other file of the
  // same `bun test` process shares this file's test seams.
  const envoyEntry = await import("../../pi-envoy/extensions/envoy.ts?model-requests-entry");
  envoyExtension = envoyEntry.default;
  resetNatsConnectForTests = envoyEntry.resetNatsConnectForTests;
  envoyEntry.setNatsConnectForTests(natsStandInConnect);
  const legionEntry = await import("./legion.ts?model-requests-entry");
  legionExtension = legionEntry.default;
  // A boot that fails throws here rather than ending the `bun test` process.
  legionEntry.setLegionBootstrapExitForTests((code: number) => {
    throw new Error(`the pane's boot exited ${code}`);
  });
  // The boot's capability report measures through this host, not the production one, which runs
  // the pane's `gh` and `dispatch`.
  legionEntry.setLegionCapabilityHostForTests(() => ({
    discoverAgents: async () => ({ agents: [] }),
    disabledAgents: async () => [],
    runSearchQuery: async () => ({ content: [], details: {} }),
    loadMCPConfigs: async () => ({ configs: {}, sources: {} }),
    discoverMCPServers: async () => {
      throw new Error("no MCP server is configured in this test");
    },
    discoverExtensionPaths: async () => [],
    loadSkills: async () => ({ skills: [] }),
    run: async () => ({ code: 1, stdout: "", stderr: "no command runs in this test" }),
  }));
});

afterAll(() => {
  restoreEnvironment?.();
  resetNatsConnectForTests?.();
});

const originalFetch = globalThis.fetch;
beforeEach(() => {
  process.env.HOME = "/nonexistent-home-for-legion-tests";
  Object.assign(process.env, bunCacheOff);
  delete process.env.DISPATCH_URL;
  delete process.env.DISPATCH_TOKEN;
  process.env.DISPATCH_STATE_DIR = paneDirectory("dispatch");
});
afterEach(() => {
  globalThis.fetch = originalFetch;
});

type Context = {
  readonly cwd: string;
  readonly sessionManager: {
    readonly getSessionId: () => string;
    readonly getSessionFile: () => string | undefined;
    readonly ensureOnDisk: () => Promise<void>;
    readonly getEntries: () => readonly unknown[];
  };
  readonly setInterval: (callback: () => void, intervalMs: number) => void;
  readonly setTimeout: (callback: () => void | Promise<void>, delayMs: number) => void;
  readonly ui: {
    readonly notify: (message: string, level: "info" | "warning") => void;
    readonly onTerminalInput: (handler: () => void) => () => void;
    readonly getEditorText: () => string;
  };
};
type Handler = (event: unknown, context: Context) => Promise<unknown>;

/** A host API that records each handler an entry registers, by event, in `handlers`. */
function createPi(handlers: Map<string, Handler[]>) {
  const activeTools = ["read", "task", "wait"];
  const property = (): ZodNumberProperty => ({
    optional: property,
    nullable: property,
    describe: property,
    int: property,
    min: property,
    max: property,
  });
  return {
    zod: {
      object: (shape: unknown) => shape,
      string: property,
      number: property,
      boolean: property,
      array: property,
      enum: property,
      unknown: property,
      discriminatedUnion: () => ({}),
    },
    sendMessage: () => undefined,
    appendEntry: () => undefined,
    setSessionName: async () => undefined,
    getActiveTools: () => activeTools,
    setActiveTools: async (tools: string[]) => {
      activeTools.splice(0, activeTools.length, ...tools);
    },
    on: (event: string, handler: Handler) => {
      handlers.set(event, [...(handlers.get(event) ?? []), handler]);
    },
    registerTool: () => undefined,
    registerCommand: () => undefined,
    registerMessageRenderer: () => undefined,
  };
}

// A root architect's pane, booted on a stand-in daemon, ends its session with a put-back request
// pending that waits for its owner's report of put-back requests on its way: request A's first
// report fails, a run's end sends A again in a report the daemon holds, and request B's first
// report fails, so B waits for A's report and no run's end would send it. The session's shutdown
// sends B at once, and the entry's handler returns only once the daemon has answered both reports.
// A handler that made a run's end's send (`turnEnded`) sends no B, and one that does not wait
// returns while the daemon holds them.
test("a session's shutdown sends the put-back request pending and waits for the daemon's answer", async () => {
  const tree = "REPO-77";
  const sessionID = "ses_model_requests_shutdown";
  process.env.ENVOY_NATS_URL = "nats://nats-under-test:4222";
  process.env.ENVOY_URL = "http://envoy.test";
  process.env.LEGION_DAEMON_URL = "http://daemon.test";
  process.env.LEGION_BOOT_TOKEN = fixtureSecret("boot");
  process.env.LEGION_STATE_DIR = paneDirectory("state");
  process.env.LEGION_TREE = tree;
  process.env.LEGION_ROLE = "architect";
  process.env.LEGION_ISSUE = tree;

  /** The ids of each report of model requests the daemon took, in the order it took them. */
  const reports: string[][] = [];
  const seen = new Set<string>();
  const released = Promise.withResolvers<void>();
  globalThis.fetch = (async (input, init) => {
    const route = new URL(input.toString()).pathname;
    if (route === "/legion/v1/claims/register") {
      return Response.json({
        ...registered,
        claimToken: roleToken("omp", tree, "architect"),
        tree,
        issue: tree,
        role: "architect",
        generation: 3,
        secret: fixtureSecret("reg"),
      });
    }
    if (route === "/legion/v1/claims/ready") return new Response(null, { status: 204 });
    if (route === "/legion/v1/claims/turn-outcome") {
      return Response.json({ refusedRun: 0, failed: false });
    }
    if (route === "/legion/v1/claims/model-requests") {
      const ids = (JSON.parse(String(init?.body)).requests as { id: string }[]).map(({ id }) => id);
      reports.push(ids);
      const again = ids.some((id) => seen.has(id));
      for (const id of ids) seen.add(id);
      // A request's first report fails; a report that carries one again is held until the row
      // releases it, and then kept.
      if (!again) return Response.json({ error: "the store is unavailable" }, { status: 503 });
      await released.promise;
      return Response.json({ kept: ids });
    }
    return Response.json({ session_id: sessionID, machine_id: "test", dir: "/tmp", topics: [] });
  }) as typeof fetch;

  const handlers = new Map<string, Handler[]>();
  legionExtension(createPi(handlers) as never);
  await envoyExtension(createPi(new Map()) as never);
  const sessionFile = join(paneDirectory("sessions"), "legion-model-requests.jsonl");
  const context: Context = {
    cwd: paneDirectory("workspace"),
    sessionManager: {
      getSessionId: () => sessionID,
      getSessionFile: () => sessionFile,
      ensureOnDisk: async () => undefined,
      getEntries: () => [],
    },
    setInterval: () => undefined,
    setTimeout: () => undefined,
    ui: {
      notify: () => undefined,
      onTerminalInput: () => () => undefined,
      getEditorText: () => "",
    },
  };
  /** Runs every handler the entry registered for `name`, in order, as the host does. */
  const run = async (name: string, event: unknown): Promise<void> => {
    const registeredHandlers = handlers.get(name) ?? [];
    if (registeredHandlers.length === 0) throw new Error(`no ${name} handler was registered`);
    for (const handler of registeredHandlers) await handler(event, context);
  };
  const requestEnds = (responseId: string) =>
    run("message_end", {
      message: {
        role: "assistant",
        model: "standin-model",
        responseId,
        stopReason: "stop",
        usage: { input: 11, output: 3, cacheRead: 100, cacheWrite: 7 },
        completedAt: Date.now(),
      },
    });
  const goesAgain: string[] = [];
  const stopSink = logger.registerLogSink((entry) => {
    if (entry.level === "warn" && entry.message === GOES_AGAIN) goesAgain.push(entry.message);
  });
  try {
    await run("session_start", {});

    // A's first report fails, and A is put back.
    await requestEnds("msg_a");
    await run("agent_end", { messages: [] });
    await until("the daemon's 503 put request A back", () => goesAgain.length === 1);
    // A run's end sends A again, in a report of put-back requests the daemon holds.
    await run("agent_end", { messages: [] });
    // B's first report fails, and B is put back behind A's report.
    await requestEnds("msg_b");
    await run("agent_end", { messages: [] });
    await until("the daemon's 503 put request B back", () => goesAgain.length === 2);
    const [a, b] = [reports[0] ?? [], reports[2] ?? []];
    expect(reports).toEqual([a, a, b]);

    let returned = false;
    const shutDown = run("session_shutdown", {}).then(() => {
      returned = true;
    });
    await turn();
    await turn();
    // The shutdown sent B, and waits while the daemon holds both reports.
    expect(reports).toEqual([a, a, b, b]);
    expect(returned).toBe(false);

    released.resolve();
    await settled("the session's shutdown handler returns", shutDown);
    expect(returned).toBe(true);
  } finally {
    released.resolve();
    stopSink();
  }
});
