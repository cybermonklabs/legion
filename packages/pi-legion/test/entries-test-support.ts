/**
 * What the test files that run the Envoy and Legion entries' real handlers in their own process
 * share: `extensions/legion-role-claim.test.ts`, the role claim across the two entries, and
 * `extensions/legion-model-requests.test.ts`, the report of model requests at a session's shutdown.
 * The daemon's golden registration answer (`registered`), the host API an entry registers its
 * handlers on (`createPi`, `Context`, `Handler`), and the boot of both entries (`bootEntries`). A
 * new entry seam, member of the capability host or name of the environment is written here once.
 * It holds no test, so `bun test` runs none of it. It stands in test/ rather than beside those
 * files: it loads the Envoy plugin's entry by path, which no file of the extensions/ and src/ that
 * the plugin ships may do (`src/no-cross-import.test.ts`).
 */
import { afterAll, afterEach, beforeAll, beforeEach, mock } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import path, { join } from "node:path";
import { resetEnvoyPluginInterfaceForTests } from "@legion/pi-shared/interface";
import type { ZodNumberProperty } from "@legion/pi-shared/pi-types";
import { hostAgentRegistryMock } from "@legion/pi-shared/test/host-registry";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import {
  captureEnvironment,
  type EnvironmentRestore,
  restoreEnvironment,
} from "@legion/test-fixtures/environment";
import {
  type TemporaryDirectoryMaker,
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import type { NatsConnection } from "nats";
import type * as EnvoyEntry from "../../pi-envoy/extensions/envoy";
import type * as LegionEntry from "../extensions/legion";

/** The daemon's golden registration answer (`packages/daemon/internal/api`), so a field the daemon
 * adds to it reaches each row's stand-in daemon. */
export const registered: Record<string, unknown> = JSON.parse(
  readFileSync(
    path.resolve(import.meta.dir, "../../contracts/fixtures/daemon-api/register.json"),
    "utf8"
  )
);

// The dial the Envoy entry opens NATS with, handed to it through `setNatsConnectForTests` once
// that entry is loaded. The `nats` module itself stays as it is, so
// `@legion/envoy-client/nats-connection` resolves the NATS credential with the real nkey exports,
// and every other file in the same `bun test` process reads the real module. The connection has
// only the members the entry calls here, so it is cast to the whole one.
const natsStandInConnect = async (): Promise<NatsConnection> =>
  ({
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
  }) as unknown as NatsConnection;

/**
 * The names the entries write, or the boot writes for them, once for the whole file. They are
 * captured in the `beforeAll` above the import that loads the Envoy entry, so what goes back when
 * the file ends is what the caller had rather than what the entry wrote, and never between rows,
 * which all read what the load wrote. They go back rather than being deleted: the baseline is "not
 * a Legion pane", and a process with no `PATH` finds none of the programs these tests run.
 */
const ENTRY_ENVIRONMENT = [
  // The file's envoy.json, which the boot names and the Envoy entry settles on as it loads.
  "ENVOY_CONFIG_FILE",
  // Deleted by the boot, so no profile of the caller's picks another envoy.json.
  "OMP_PROFILE",
  "PI_CODING_AGENT_DIR",
  // The Envoy entry puts its own `bin/` first on it as it loads.
  "PATH",
  // The Envoy entry writes it as it loads.
  "DISPATCH_HOST",
] as const;

/** The names a row sets or deletes, or the `beforeEach` of `bootEntries` does for it, put back after
 *  each row and once more when the file ends (`restoreEnvironment`). */
const ROW_ENVIRONMENT = [
  // A home that does not exist, so nothing under the caller's own home reaches the pane.
  "HOME",
  // Bun's transpiler cache turned off (`bunCacheOff`), for a Bun started under that home.
  "BUN_RUNTIME_TRANSPILER_CACHE_PATH",
  // Deleted, so no Dispatch of the caller's reaches the pane: it takes the row's.
  "DISPATCH_URL",
  "DISPATCH_TOKEN",
  // The `dispatch` command's state (the session title file legion.ts writes): a row's directory.
  "DISPATCH_STATE_DIR",
  // The pane's Envoy, which each row names.
  "ENVOY_NATS_URL",
  "ENVOY_URL",
  // The pane's Legion boot, which each row gives: the daemon, the boot token, the state directory
  // (where the boot writes the jj overlay), and the tree, role and issue it claims.
  "LEGION_DAEMON_URL",
  "LEGION_BOOT_TOKEN",
  "LEGION_STATE_DIR",
  "LEGION_TREE",
  "LEGION_ROLE",
  "LEGION_ISSUE",
  // The Envoy entry writes it when a row's pane binds its session, not as it loads, so each row's
  // binding goes back after the row.
  "DISPATCH_SESSION_ID",
] as const;

/** The context the host hands a handler, as much of it as the entries read here. */
export type Context = {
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
export type Handler = (event: unknown, context: Context) => Promise<unknown>;

/**
 * A host API that records each handler an entry registers, by event, in `handlers`. `activeTools`
 * is the host's list of active tools, which the entry reads and sets: a row that gives both entries
 * one host passes one list to both, and each call that passes none gets a list of its own.
 */
export function createPi(
  handlers: Map<string, Handler[]>,
  activeTools: string[] = ["read", "task", "wait"]
) {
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

/** The two entries a file's `beforeAll` loads. */
export interface LoadedEntries {
  readonly envoyExtension: typeof EnvoyEntry.default;
  readonly legionExtension: typeof LegionEntry.default;
}

/** What `bootEntries` gives the file that called it. */
export interface BootedEntries {
  /** Both entries, once the file's `beforeAll` has loaded them: call it from a row. */
  readonly entries: () => LoadedEntries;
  /** The file's directory maker: a directory a row or a `beforeEach` makes is removed after it. */
  readonly paneDirectory: TemporaryDirectoryMaker;
}

/**
 * Boots both entries for the test file that calls it. Call it once, at the file's module scope:
 * it registers its hooks where it is called, as `temporaryDirectories` does, and this module's own
 * body registers none. A plain `bun test` runs a package's files in one process and evaluates this
 * module once there, so a hook, a `mock.module` or a capture of the environment in its body would
 * serve only the first file that imported it. (The package's `test` script passes `--parallel`,
 * which implies `--isolate`: each file then gets a fresh global and module registry, and this
 * module loads again for it.)
 *
 * `label` names the file. Its temporary directories carry it (`<label>-envoy-config-*`,
 * `<label>-pane-*`), and its entries load under it as a query (`envoy.ts?<label>`,
 * `legion.ts?<label>`): a module instance of each entry that is the file's own, so no other file
 * of the same process shares its test seams.
 */
export function bootEntries(label: string): BootedEntries {
  mock.module("@oh-my-pi/pi-coding-agent", () => ({
    copyToClipboard: async () => undefined,
    ...hostAgentRegistryMock,
  }));

  // The Envoy entry picks its envoy.json when its module loads, and both entries read it on each
  // use: a file that holds no section, so the panes take Dispatch and Envoy from the variables the
  // rows set, never from the caller's own envoy.json or Oh My Pi profile. The path is reserved
  // here, and the directory made, the file written and both entries loaded in the `beforeAll`
  // hooks below: a `bun test -t <pattern>` that selects no row of the file runs no hook of it, and
  // everything done at module scope would outlive the run.
  const envoyConfigFile = join(temporaryDirectory(`${label}-envoy-config`), "envoy.json");

  /** The pane's state directory, its working directory and the `dispatch` command's state: each
   *  the row's own, removed after it, never a fixed path another run writes. */
  const paneDirectory = temporaryDirectories(`${label}-pane`);

  restoreEnvironment(ROW_ENVIRONMENT);

  let loaded: LoadedEntries | undefined;
  let resetNatsConnectForTests: typeof EnvoyEntry.resetNatsConnectForTests | undefined;
  let restoreEntryEnvironment: EnvironmentRestore | undefined;

  beforeAll(async () => {
    writeFileSync(envoyConfigFile, "{}\n");
    restoreEntryEnvironment = captureEnvironment(ENTRY_ENVIRONMENT);
    process.env.ENVOY_CONFIG_FILE = envoyConfigFile;
    delete process.env.OMP_PROFILE;
    delete process.env.PI_CODING_AGENT_DIR;
    // Loaded here rather than imported at the top: the entries must load after the mock above and
    // the environment just set, and under the file's label, which a static import cannot name. The
    // Envoy entry is the sibling plugin's, reached by path. Its NATS dial is the stand-in above,
    // handed over as soon as the entry is loaded and before any pane starts a session. The slot
    // that dial goes in is the process's, not one entry instance's, so the set here and the reset
    // in the `afterAll` below are one pair of hooks: a run that selects no row of the file does
    // neither, where a set at module scope would leave the next file of the same run dialling this
    // stand-in.
    const envoyEntry: typeof EnvoyEntry = await import(
      `../../pi-envoy/extensions/envoy.ts?${label}`
    );
    resetNatsConnectForTests = envoyEntry.resetNatsConnectForTests;
    envoyEntry.setNatsConnectForTests(natsStandInConnect);
    const legionEntry: typeof LegionEntry = await import(`../extensions/legion.ts?${label}`);
    // A boot that fails throws in its row rather than ending the `bun test` process.
    legionEntry.setLegionBootstrapExitForTests((code: number) => {
      throw new Error(`the pane's boot exited ${code}`);
    });
    // The boot's capability report measures through this host rather than the production one,
    // which reaches Oh My Pi's own modules and runs the pane's `gh` and `dispatch`; what the report
    // says is `legion.test.ts`'s to pin.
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
    loaded = { envoyExtension: envoyEntry.default, legionExtension: legionEntry.default };
  });

  afterAll(() => {
    restoreEntryEnvironment?.();
    // The next file of this `bun test` run gets nats.js's own `connect` back.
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
    // A row's pane leaves its session on the interface the two entries meet on, which is the
    // process's (`@legion/pi-shared/interface`): its Envoy instance on the role-claim bridge, and
    // the transcript of the session it bootstrapped, after which every session whose transcript
    // differs reads as a subagent's and boots nothing. The interface goes with the row, as
    // `legion.test.ts` clears it, so the next row, or the next file of a plain `bun test`, starts
    // on a fresh one.
    resetEnvoyPluginInterfaceForTests();
  });

  return {
    entries: () => {
      if (loaded === undefined) {
        throw new Error(`${label}: the entries were read before the beforeAll that loads them`);
      }
      return loaded;
    },
    paneDirectory,
  };
}
