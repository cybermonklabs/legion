import "../../cipher-client/test/no-outside-services-preload";
import {
  afterAll,
  afterEach,
  beforeAll,
  beforeEach,
  describe,
  expect,
  jest,
  mock,
  setSystemTime,
  spyOn,
  test,
} from "bun:test";
import { readdirSync } from "node:fs";
import { mkdir, mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import * as os from "node:os";
import * as path from "node:path";
import {
  githubDefaultBranchWorkflowSubject,
  isGithubDefaultBranchWorkflowSubject,
  LISTENER_CALL_ATTEMPTS,
  LISTENER_CALL_RETRY_DELAY_MS,
  ROLE_TOPIC_PREFIX,
} from "@legion/contracts";
import { daemonContract } from "@legion/contracts/daemon-contract";
import { deliverSubject } from "@legion/envoy-client/consumer-delivery";
import { sessionDirectory } from "@legion/envoy-client/dispatch-session-directory";
import { readSessionTitle } from "@legion/envoy-client/dispatch-session-state";
import {
  ENVOY_PLUGIN_INTERFACE_KEY,
  ENVOY_PLUGIN_INTERFACE_VERSION,
  type EnvoyPluginInterface,
  envoyPluginInterface,
  LEGACY_LEGION_LOADED_KEY,
  resetEnvoyPluginInterfaceForTests,
} from "@legion/pi-shared/interface";
import type {
  CommandContext,
  HostModel,
  PiApi,
  RegisteredTool,
  SessionContext,
  ZodNumberProperty,
  ZodStringProperty,
} from "@legion/pi-shared/pi-types";
import { everyRowSkills, roleSkills } from "@legion/pi-shared/role-skills";
import { hostAgentRegistryMock, testAgentRoster } from "@legion/pi-shared/test/host-registry";
import { inventory, type Registrations } from "@legion/pi-shared/test/inventory";
import { usedBy } from "@legion/pi-shared/test/lazy-schema-checks";
import { deliveryFor } from "@legion/pi-shared/test/omp-harness";
import { stageSkills } from "@legion/pi-shared/test/skills-guard";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { restoreEnvironment } from "@legion/test-fixtures/environment";
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import { temporaryTmpdir } from "@legion/test-fixtures/temporary-tmpdir";
import { settled, until } from "@legion/test-fixtures/wait";
import type { ConnectionOptions, NatsConnection } from "@nats-io/nats-core";
import { logger } from "@oh-my-pi/pi-utils";
import type envoyEntryDefault from "../../pi-envoy/extensions/envoy";
import type { resetNatsConnectForTests as ResetNatsConnectForTests } from "../../pi-envoy/extensions/envoy";
import {
  holdPlainTimers,
  letPlainTimersRun,
  plainIntervals,
} from "../../pi-envoy/test/plain-timers";
import pkg from "../package.json";
import { classifySession } from "../src/classify";
import type legionEntryDefault from "./legion";
import type { setLegionBootstrapExitForTests as SetLegionBootstrapExitForTests } from "./legion";

const PLUGIN_CONTRACT = daemonContract(pkg, import.meta.dir);

const natsConnections: {
  readonly name: string;
  readonly subjects: string[];
  readonly unsubscribed: string[];
  closed: boolean;
  readonly drop: () => void;
}[] = [];
let natsSubscribeObserver: ((subject: string) => void) | undefined;
const natsConnectGates = new Map<string, () => Promise<void>>();
const scheduledTimeouts: (() => void | Promise<void>)[] = [];
async function runScheduledTimeouts(): Promise<void> {
  for (const callback of scheduledTimeouts.splice(0)) await callback();
}
const widgetCalls: { readonly key: string; readonly lines: string[] | undefined }[] = [];
function recordWidget(key: string, lines: string[] | undefined): void {
  widgetCalls.push({ key, lines });
}
const natsStandInConnect = async (options: ConnectionOptions = {}): Promise<NatsConnection> => {
  const name = options.name ?? "";
  await natsConnectGates.get(name)?.();
  const endings: (() => void)[] = [];
  const shut = Promise.withResolvers<void>();
  const connection = {
    name,
    subjects: [] as string[],
    unsubscribed: [] as string[],
    closed: false,
    drop: () => {
      connection.closed = true;
      shut.resolve();
      for (const end of endings.splice(0)) end();
    },
  };
  natsConnections.push(connection);
  return {
    close: async () => undefined,
    drain: async () => undefined,
    isClosed: () => connection.closed,
    closed: () => shut.promise,
    flush: async () => undefined,
    publish: () => undefined,
    subscribe: (subject: string) => {
      natsSubscribeObserver?.(subject);
      connection.subjects.push(subject);
      const ended = Promise.withResolvers<void>();
      endings.push(ended.resolve);
      return {
        unsubscribe: () => {
          connection.unsubscribed.push(subject);
        },
        [Symbol.asyncIterator]: () => ({
          next: async () => {
            await ended.promise;
            return { done: true, value: undefined };
          },
        }),
      };
    },
  } as unknown as NatsConnection;
};

mock.module("@oh-my-pi/pi-coding-agent/registry/agent-registry", () => hostAgentRegistryMock);

const environmentKeys = [
  "ENVOY_NATS_URL",
  "ENVOY_URL",
  "NATS_AUTH",
  "LEGION_CONTROLLER",
  "LEGION_CONTROLLER_START_MESSAGE",
  "LEGION_CONTROLLER_SECRET",
  "LEGION_DAEMON_URL",
  "LEGION_BOOT_TOKEN",
  "LEGION_TREE",
  "LEGION_PROJECT",
  "LEGION_ROLE",
  "LEGION_ISSUE",
  "LEGION_STATE_DIR",
  "HOME",
  "BUN_RUNTIME_TRANSPILER_CACHE_PATH",
  "DISPATCH_URL",
  "DISPATCH_TOKEN",
  "DISPATCH_TOKEN_BROKER",
  "LEGION_BOOT_TOKEN_FILE",
  "LEGION_CONTROLLER_SECRET_FILE",
  "DISPATCH_TOKEN_FILE",
  "DISPATCH_STATE_DIR",
  "ENVOY_CONFIG_FILE",
  "OMP_PROFILE",
  "PI_CODING_AGENT_DIR",
  "AGENT_SECRETS_URL",
  "AGENT_SECRETS_MACHINE_IDENTITY",
  "OTEL_RESOURCE_ATTRIBUTES",
] as const;

const entryEnvironmentKeys = ["PATH", "DISPATCH_HOST", "DISPATCH_SESSION_ID"] as const;
restoreEnvironment([...environmentKeys, ...entryEnvironmentKeys]);

const envoyConfigDirectory = temporaryDirectory("legion-envoy-config");
const envoyConfigFile = path.join(envoyConfigDirectory, "envoy.json");

let envoyExtension: typeof envoyEntryDefault;
let legionExtension: typeof legionEntryDefault;
let resetNatsConnectForTests: typeof ResetNatsConnectForTests | undefined;
let setLegionBootstrapExitForTests: typeof SetLegionBootstrapExitForTests;

const COLD_LOAD_GUARD_MS = 60_000;

beforeAll(async () => {
  await writeFile(envoyConfigFile, "{}\n");
  process.env.ENVOY_CONFIG_FILE = envoyConfigFile;
  delete process.env.OMP_PROFILE;
  delete process.env.PI_CODING_AGENT_DIR;
  const envoyEntry = await import("../../pi-envoy/extensions/envoy");
  envoyExtension = envoyEntry.default;
  resetNatsConnectForTests = envoyEntry.resetNatsConnectForTests;
  envoyEntry.setNatsConnectForTests(natsStandInConnect);
  const legionEntry = await import("./legion");
  legionExtension = legionEntry.default;
  setLegionBootstrapExitForTests = legionEntry.setLegionBootstrapExitForTests;
  for (const key of environmentKeys) {
    if (key !== "HOME") delete process.env[key];
  }
}, COLD_LOAD_GUARD_MS);

type RegisteredCommand = {
  readonly name: string;
  readonly description: string;
  readonly handler: (args: string, context: CommandContext) => Promise<void>;
};

type SentMessage = Parameters<PiApi["sendMessage"]>[0];

type TestPi = {
  readonly zod: PiApi["zod"] & {
    readonly discriminatedUnion: (key: string, options: readonly unknown[]) => unknown;
  };
  readonly sendMessage: PiApi["sendMessage"];
  readonly sendUserMessage: PiApi["sendUserMessage"];
  readonly appendEntry: PiApi["appendEntry"];
  readonly setSessionName: PiApi["setSessionName"];
  readonly setModel: (model: HostModel) => Promise<boolean>;
  readonly getActiveTools: () => readonly string[];
  readonly setActiveTools: (tools: string[]) => Promise<void>;
  readonly on: (
    event: string,
    handler: (event: unknown, context: SessionContext) => Promise<unknown> | unknown
  ) => void;
  readonly registerTool: (tool: RegisteredTool) => void;
  readonly registerCommand: (name: string, command: Omit<RegisteredCommand, "name">) => void;
  readonly registerMessageRenderer: PiApi["registerMessageRenderer"];
};

type Handler = (event: unknown, context: SessionContext) => Promise<unknown> | unknown;

const hook = (handlers: Map<string, Handler>, name: string): Handler => {
  const found = handlers.get(name);
  if (found === undefined) throw new Error(`the ${name} handler was not registered`);
  return found;
};

const CONTROLLER_SECRET = fixtureSecret("ctl");

const LAUNCH_BOOT_TOKEN = fixtureSecret("boot");

const originalFetch = globalThis.fetch;

const temporaryPaths: string[] = [];
const paneStateDirectory = temporaryDirectories("legion-pane-state");
const controllerStateDirectory = temporaryDirectories("legion-controller");
const paneWorkspaceDirectory = temporaryDirectories("legion-pane-workspace");

afterAll(() => {
  resetNatsConnectForTests?.();
});

beforeEach(async () => {
  holdPlainTimers();
  for (const key of environmentKeys) delete process.env[key];
  const dispatchState = await mkdtemp(path.join(os.tmpdir(), "legion-dispatch-state-"));
  temporaryPaths.push(dispatchState);
  process.env.DISPATCH_STATE_DIR = dispatchState;
  process.env.ENVOY_CONFIG_FILE = envoyConfigFile;
});

afterEach(async () => {
  jest.useRealTimers();
  letPlainTimersRun();
  setSystemTime();
  globalThis.fetch = originalFetch;
  resetEnvoyPluginInterfaceForTests();
  natsConnections.splice(0);
  natsSubscribeObserver = undefined;
  natsConnectGates.clear();
  scheduledTimeouts.splice(0);
  widgetCalls.splice(0);
  setLegionBootstrapExitForTests();
  delete (globalThis as Record<symbol, unknown>)[LEGACY_LEGION_LOADED_KEY];
  testAgentRoster().splice(0);
  await Promise.all(
    temporaryPaths.splice(0).map((directory) => rm(directory, { force: true, recursive: true }))
  );
});

type AppendedEntry = {
  readonly type: "custom";
  readonly customType: string;
  readonly data: unknown;
};

type HostTitle = { name?: string; source?: "auto" | "user"; readonly set: string[] };

type HostModels = {
  readonly set: HostModel[];
  current: string;
  readonly failures: { readonly model: string; readonly failure: unknown }[];
};

function hostModel(selector: string): HostModel {
  const [provider, id] = selector.split("/");
  return { provider: provider ?? "", id: id ?? "" };
}

function routerModels(models: HostModels): NonNullable<SessionContext["models"]> {
  return {
    list: () => [],
    current: () => hostModel(models.current),
    resolve: (spec) => hostModel(spec),
    recordFailure: (model, failure) => {
      models.failures.push({ model: `${model.provider}/${model.id}`, failure });
      return Date.now() + 300_000;
    },
  };
}

async function createPi(
  options: {
    readonly bindEnvoy?: boolean;
    readonly envoyEntry?: typeof envoyExtension;
    readonly sendUserMessage?: () => Promise<void>;
  } = {}
): Promise<{
  readonly commands: RegisteredCommand[];
  readonly handlers: Map<string, Handler>;
  readonly handlersFor: (event: string) => readonly Handler[];
  readonly tools: RegisteredTool[];
  readonly sentMessages: SentMessage[];
  readonly sentMessageOptions: unknown[];
  readonly sentUserMessages: string[];
  readonly sentUserMessageOptions: unknown[];
  readonly entries: AppendedEntry[];
  readonly activeTools: string[];
  readonly title: HostTitle;
  readonly models: HostModels;
  readonly pi: TestPi;
}> {
  const commands: RegisteredCommand[] = [];
  const handlers = new Map<string, Handler>();
  const registeredHandlers = new Map<string, Handler[]>();
  const tools: RegisteredTool[] = [];
  const sentMessages: SentMessage[] = [];
  const sentMessageOptions: unknown[] = [];
  const sentUserMessages: string[] = [];
  const sentUserMessageOptions: unknown[] = [];
  const entries: AppendedEntry[] = [];
  const models: HostModels = { set: [], current: "anthropic/claude-opus-5-5", failures: [] };
  const title: HostTitle = { set: [] };
  const activeTools = ["read", "task", "wait"];
  const property = (): ZodNumberProperty & ZodStringProperty => ({
    optional: property,
    nullable: property,
    describe: property,
    int: property,
    min: property,
    max: property,
    regex: property,
  });
  const optional = property;
  process.env.ENVOY_NATS_URL = "nats://nats-under-test:4222";
  process.env.LEGION_STATE_DIR ??= paneStateDirectory();
  process.env.HOME = "/nonexistent-home-for-legion-tests";
  Object.assign(process.env, bunCacheOff);
  const pi: TestPi = {
    zod: {
      object: (shape) => Object.defineProperty({ ...shape }, "optional", { value: property }),
      string: optional,
      number: optional,
      boolean: optional,
      array: () => optional(),
      enum: () => optional(),
      unknown: () => optional(),
      discriminatedUnion: () => ({}),
    },
    sendMessage: (message, sendOptions) => {
      sentMessages.push(message);
      sentMessageOptions.push(sendOptions);
    },
    sendUserMessage: (content, sendOptions) => {
      if (typeof content !== "string") {
        throw new Error(
          "createPi's sendUserMessage stub tracks string content only; no legion.test.ts fixture call sends ContentBlock[] (images)"
        );
      }
      sentUserMessages.push(content);
      sentUserMessageOptions.push(sendOptions);
      return options.sendUserMessage?.() ?? Promise.resolve();
    },
    appendEntry: (customType, data) => {
      entries.push({ type: "custom", customType, data });
    },
    setSessionName: async (name) => {
      title.set.push(name);
      title.name = name;
      title.source = "user";
    },
    setModel: async (model) => {
      models.set.push(model);
      return true;
    },
    on: (eventName, handler) => {
      const eventHandlers = registeredHandlers.get(eventName);
      if (eventHandlers === undefined) registeredHandlers.set(eventName, [handler]);
      else eventHandlers.push(handler);
      handlers.set(eventName, async (event, context) => {
        let result: unknown;
        for (const registeredHandler of registeredHandlers.get(eventName) ?? []) {
          const next = await registeredHandler(event, context);
          if (next !== undefined) result = next;
        }
        return result;
      });
    },
    registerTool: (tool) => tools.push(tool),
    getActiveTools: () => activeTools,
    setActiveTools: async (tools) => {
      activeTools.splice(0, activeTools.length, ...tools);
    },
    registerCommand: (name, command) => commands.push({ name, ...command }),
    registerMessageRenderer: () => undefined,
  };
  if (options.bindEnvoy !== false) await (options.envoyEntry ?? envoyExtension)(pi as never);
  return {
    commands,
    handlers,
    handlersFor: (event) => registeredHandlers.get(event) ?? [],
    tools,
    sentMessages,
    sentMessageOptions,
    sentUserMessages,
    sentUserMessageOptions,
    entries,
    activeTools,
    title,
    models,
    pi,
  };
}

function tickAll(counted: readonly (() => void)[]): void {
  for (const tick of [...counted, ...plainIntervals()]) tick();
}

function controllerPane(ticks: (() => void)[]): {
  readonly context: SessionContext;
  switchTo: (id: string, file: string) => void;
} {
  let liveSessionID = "ses_pane_first";
  let liveSessionFile = "/tmp/first.jsonl";
  return {
    context: {
      ...sessionContext(liveSessionID),
      sessionManager: {
        getSessionId: () => liveSessionID,
        getSessionFile: () => liveSessionFile,
        ensureOnDisk: async () => undefined,
        getEntries: () => [],
      },
      setInterval: (callback) => ticks.push(callback),
    },
    switchTo: (id, file) => {
      liveSessionID = id;
      liveSessionFile = file;
    },
  };
}

function sessionContext(
  sessionID: string,
  sessionFile = "/tmp/session.jsonl",
  ensureOnDisk: () => Promise<void> = async () => undefined,
  title?: HostTitle,
  cwd: string = paneWorkspaceDirectory()
): SessionContext {
  return {
    cwd,
    hasUI: true,
    taskDepth: 0,
    sessionManager: {
      getSessionId: () => sessionID,
      getSessionFile: () => sessionFile,
      ensureOnDisk,
      getEntries: () => [],
      ...(title === undefined ? {} : hostTitleReader(title)),
    },
    setInterval: () => undefined,
    setTimeout: (callback) => {
      scheduledTimeouts.push(callback);
    },
    ui: { notify: () => undefined, setWidget: recordWidget },
  };
}

function hostTitleReader(
  title: HostTitle
): Pick<SessionContext["sessionManager"], "getSessionName" | "getHeader"> {
  return {
    getSessionName: () => title.name,
    getHeader: () => ({
      ...(title.name === undefined ? {} : { title: title.name }),
      ...(title.source === undefined ? {} : { titleSource: title.source }),
    }),
  };
}

async function createSubagentTranscriptPaths(): Promise<{
  readonly parentFile: string;
  readonly childFile: string;
}> {
  const baseDirectory = await mkdtemp(path.join(os.tmpdir(), "legion-subagent-"));
  temporaryPaths.push(baseDirectory);
  const parentFile = path.join(baseDirectory, "parent.jsonl");
  await writeFile(parentFile, "");
  const childDirectory = path.join(baseDirectory, "parent");
  await mkdir(childDirectory, { recursive: true });
  const childFile = path.join(childDirectory, "child.jsonl");
  await writeFile(childFile, "");
  return { parentFile, childFile };
}
interface DaemonRequest {
  readonly path: string;
  readonly body: unknown;
}

const isRoleSetPath = (path: string): boolean =>
  path === "/v1/roles/set" || path === "/v1/roles/set-if-holder";

const daemonRequests = <T extends { readonly path: string }>(requests: readonly T[]) =>
  requests.filter((request) => request.path.startsWith("/legion/"));

const saying = (text: string) => ({
  role: "assistant",
  content: [{ type: "text", text }],
  stopReason: "stop",
});

function registeredClientInstance(requests: readonly DaemonRequest[], sessionID: string): string {
  const registration = requests.findLast(
    (request) =>
      request.path === "/v1/interests/subscribe" &&
      typeof request.body === "object" &&
      request.body !== null &&
      "session_id" in request.body &&
      request.body.session_id === sessionID
  );
  const body = registration?.body;
  const clientInstance =
    typeof body === "object" && body !== null && "client_instance_id" in body
      ? body.client_instance_id
      : undefined;
  if (typeof clientInstance !== "string") {
    throw new Error(`no registration of ${sessionID} carrying a client instance id`);
  }
  return clientInstance;
}

describe("Legion OMP extension", () => {
  // If this test fails because it is brittle, delete it.
  test("classifies a controller, and every other session as no Legion session, whatever role it names", () => {
    expect(classifySession({ LEGION_CONTROLLER: "1" })).toEqual({ kind: "controller" });
    expect(classifySession({})).toEqual({ kind: "not-legion" });
    expect(
      classifySession({
        LEGION_ROLE: "implementer",
        LEGION_TREE: "REPO-42",
        LEGION_ISSUE: "REPO-43",
      })
    ).toEqual({ kind: "not-legion" });
  });
  test("requires the controller capability in the interactive session environment", async () => {
    process.env.ENVOY_URL = "http://envoy.test";
    process.env.LEGION_DAEMON_URL = "http://daemon.test";
    delete process.env.LEGION_CONTROLLER;
    delete process.env.LEGION_CONTROLLER_SECRET;
    const fixture = await createPi();

    legionExtension(fixture.pi);
    const claimCommand = fixture.commands.find(
      (command) => command.name === "legion-claim-controller"
    );
    if (claimCommand === undefined) throw new Error("controller claim command was not registered");

    await expect(
      claimCommand.handler("", {
        cwd: paneWorkspaceDirectory(),
        sessionManager: {
          getSessionId: () => "ses_interactive",
          getSessionFile: () => "/tmp/session.jsonl",
          ensureOnDisk: async () => undefined,
        },
        ui: { notify: () => undefined },
        isIdle: () => true,
      })
    ).rejects.toThrow(
      "LEGION_CONTROLLER_SECRET or LEGION_CONTROLLER_SECRET_FILE is required to claim the controller. Launch OMP with one of them in its environment before running /legion-claim-controller."
    );
  });
  describe("the Envoy plugin the Legion entry claims through", () => {
    const store = globalThis as typeof globalThis & { [key: symbol]: unknown };
    const errorsLogged = async (run: () => unknown): Promise<string[]> => {
      const lines: string[] = [];
      const stopSink = logger.registerLogSink((entry) => {
        if (entry.level === "error") lines.push(entry.message);
      });
      try {
        await run();
      } finally {
        stopSink();
      }
      return lines;
    };
    const foreignInterface = (version: number, from: string): EnvoyPluginInterface => ({
      version,
      publishers: [from],
      roleClaim: {
        instances: [],
        managedSessions: new Set(),
        controllerProcess: false,
      },
      injectedUserTurns: new Map(),
      bootstrappedSession: { file: undefined },
      startupTurn: undefined,
    });

    test("a controller whose process has no Envoy plugin logs one line naming @sjawhar/pi-envoy, the version it needs and none, exits, and claims nothing", async () => {
      const controller = await daemonController("ses_controller_alone", { bindEnvoy: false });

      const lines = await errorsLogged(() =>
        expect(started(controller, "ses_controller_alone")).rejects.toThrow("process would exit")
      );

      expect(controller.exits).toEqual([1]);
      expect(lines).toHaveLength(1);
      expect(lines[0]).toContain("@sjawhar/pi-envoy");
      expect(lines[0]).toContain(`interface version ${ENVOY_PLUGIN_INTERFACE_VERSION}`);
      expect(lines[0]).toContain("found none");
      expect(daemonRequests(controller.requests)).toEqual([]);
      expect(controller.tools.find((tool) => tool.name === "legion")).toBeUndefined();
    });

    test("a controller beside an Envoy plugin at another interface version logs one line naming both versions and exits", async () => {
      const controller = await daemonController("ses_controller_other", { bindEnvoy: false });
      const other = ENVOY_PLUGIN_INTERFACE_VERSION + 1;
      store[ENVOY_PLUGIN_INTERFACE_KEY] = foreignInterface(
        other,
        "file:///plugins/pi-envoy-next/dist/envoy.js"
      );

      const lines = await errorsLogged(() =>
        expect(started(controller, "ses_controller_other")).rejects.toThrow("process would exit")
      );

      expect(controller.exits).toEqual([1]);
      expect(lines).toHaveLength(1);
      expect(lines[0]).toContain("@sjawhar/pi-envoy");
      expect(lines[0]).toContain(`interface version ${ENVOY_PLUGIN_INTERFACE_VERSION}`);
      expect(lines[0]).toContain(`found version ${other}`);
      expect(lines[0]).toContain("file:///plugins/pi-envoy-next/dist/envoy.js");
      expect(daemonRequests(controller.requests)).toEqual([]);
    });

    test("a controller beside the pre-split @sjawhar/pi-legion-envoy logs one line naming both entries and the uninstall, and exits", async () => {
      const controller = await daemonController("ses_controller_pre_split");
      store[LEGACY_LEGION_LOADED_KEY] = "file:///plugins/pi-legion-envoy/dist/legion.js";

      const lines = await errorsLogged(() =>
        expect(started(controller, "ses_controller_pre_split")).rejects.toThrow(
          "process would exit"
        )
      );

      expect(controller.exits).toEqual([1]);
      expect(lines).toHaveLength(1);
      expect(lines[0]).toContain("file:///plugins/pi-legion-envoy/dist/legion.js");
      expect(lines[0]).toContain("uninstall @sjawhar/pi-legion-envoy");
      expect(lines[0]).toContain(import.meta.dir);
      expect(daemonRequests(controller.requests)).toEqual([]);
    });

    test("the controller an operator launched is checked too", async () => {
      const controller = await launchedController({ sessionId: "ses_controller_alone" });
      resetEnvoyPluginInterfaceForTests();

      const lines = await errorsLogged(() =>
        expect(
          controller.handlers.get("session_start")?.({}, controller.context("ses_controller_alone"))
        ).rejects.toThrow("process would exit")
      );

      expect(controller.exits).toEqual([1]);
      expect(lines).toHaveLength(1);
      expect(lines[0]).toContain("@sjawhar/pi-envoy");
      expect(daemonRequests(controller.requests)).toEqual([]);
    });

    test("a person's own session is untouched: no Legion environment, no check, no exit", async () => {
      const fixture = await createPi({ bindEnvoy: false });
      const exits: number[] = [];
      setLegionBootstrapExitForTests((code) => {
        exits.push(code);
        throw new Error("process would exit");
      });
      legionExtension(fixture.pi);

      const lines = await errorsLogged(async () => {
        await expect(
          fixture.handlers.get("session_start")?.({}, sessionContext("ses_person"))
        ).resolves.toBeUndefined();
      });

      expect(exits).toEqual([]);
      expect(lines).toEqual([]);
    });

    // If this test fails because it is brittle, delete it.
    test("/legion-claim-controller without the Envoy plugin answers the sentence, claims nothing, and never exits", async () => {
      process.env.ENVOY_URL = "http://envoy.test";
      process.env.LEGION_DAEMON_URL = "http://daemon.test";
      process.env.LEGION_PROJECT = "omp";
      process.env.LEGION_CONTROLLER_SECRET = CONTROLLER_SECRET;
      const requests: string[] = [];
      globalThis.fetch = (async (input) => {
        requests.push(new URL(input.toString()).pathname);
        return Response.json({});
      }) as typeof fetch;
      const fixture = await createPi({ bindEnvoy: false });
      const exits: number[] = [];
      setLegionBootstrapExitForTests((code) => {
        exits.push(code);
        throw new Error("process would exit");
      });
      legionExtension(fixture.pi);
      const claimCommand = fixture.commands.find(
        (command) => command.name === "legion-claim-controller"
      );
      if (claimCommand === undefined)
        throw new Error("controller claim command was not registered");

      await expect(
        claimCommand.handler("", commandContext(sessionContext("ses_interactive")))
      ).rejects.toThrow(
        `needs @sjawhar/pi-envoy at interface version ${ENVOY_PLUGIN_INTERFACE_VERSION}, found none`
      );

      expect(exits).toEqual([]);
      expect(requests).toEqual([]);
    });
  });
  // If this test fails because it is brittle, delete it.
  test("every daemon request of a controller states this build's own daemon API contract", async () => {
    const stated: { readonly path: string; readonly contract: string | null }[] = [];
    const controller = await daemonController("ses_controller_contract", {
      onRequest: (path, headers) => {
        if (path.startsWith("/legion/")) {
          stated.push({ path, contract: headers.get("Legion-Plugin-Contract") });
        }
      },
    });
    await started(controller, "ses_controller_contract");

    expect(controller.exits).toEqual([]);
    expect(stated.length).toBeGreaterThan(0);
    expect(stated.map((request) => request.contract)).toEqual(
      stated.map(() => String(PLUGIN_CONTRACT))
    );
  });
  for (const [what, markers] of [
    ["no Legion environment markers", {}],
    [
      "the environment of a Legion role and no controller marker",
      {
        LEGION_ROLE: "implementer",
        LEGION_TREE: "REPO-42",
        LEGION_ISSUE: "REPO-43",
        LEGION_PROJECT: "omp",
        LEGION_DAEMON_URL: "http://daemon.test",
        LEGION_BOOT_TOKEN: LAUNCH_BOOT_TOKEN,
      },
    ],
  ] as const) {
    test(`does nothing for a session with ${what}`, async () => {
      const requests: { readonly path: string }[] = [];
      process.env.ENVOY_URL = "http://envoy.test";
      Object.assign(process.env, markers);
      globalThis.fetch = (async (input, init) => {
        const url = new URL(input.toString());
        requests.push({ path: url.pathname });
        const body = init?.body == null ? undefined : JSON.parse(init.body.toString());
        return Response.json({
          session_id: "ses_plain",
          machine_id: "machine",
          dir: "/tmp/legion-workspace",
          topics: [],
          ...deliveryFor(url.pathname, body, "ses_plain"),
        });
      }) as typeof fetch;
      const exits: number[] = [];
      setLegionBootstrapExitForTests((code) => {
        exits.push(code);
        throw new Error("process would exit");
      });
      const fixture = await createPi();
      legionExtension(fixture.pi);

      await hook(fixture.handlers, "session_start")({}, sessionContext("ses_plain"));

      expect(daemonRequests(requests)).toEqual([]);
      expect(requests.some((request) => isRoleSetPath(request.path))).toBe(false);
      expect(fixture.tools.find((tool) => tool.name === "legion")).toBeUndefined();
      expect(fixture.title.set).toEqual([]);
      expect(exits).toEqual([]);
    });
  }
  test("never bootstraps, claims a role, or exits for a subagent session, even with a controller's environment", async () => {
    const { childFile } = await createSubagentTranscriptPaths();
    const controller = await daemonController("ses_sub_controller");

    await hook(controller.handlers, "session_start")(
      {},
      controller.context("ses_sub_controller", childFile)
    );

    expect(daemonRequests(controller.requests)).toEqual([]);
    expect(controller.requests.some((request) => isRoleSetPath(request.path))).toBe(false);
    expect(controller.exits).toEqual([]);
    expect(controller.tools.find((tool) => tool.name === "legion")).toBeUndefined();
    expect(controller.title.set).toEqual([]);
  });
  test("recognises a subagent by the session this process already bootstrapped when no transcript is on disk", async () => {
    const baseDirectory = await mkdtemp(path.join(os.tmpdir(), "legion-sql-subagent-"));
    temporaryPaths.push(baseDirectory);
    const rootFile = path.join(baseDirectory, "sessions", "-repo", "2026_root.jsonl");
    const subagentFile = path.join(
      baseDirectory,
      "sessions",
      "-repo",
      "2026_root",
      "2026_task.jsonl"
    );

    const root = await daemonController("ses_root_sql");
    await hook(root.handlers, "session_start")({}, root.context("ses_root_sql", rootFile));
    expect(root.tools.find((tool) => tool.name === "legion")).toBeDefined();
    const requestsAfterRoot = root.requests.length;

    const subagent = await createPi();
    legionExtension(subagent.pi);
    const subagentStart = subagent.handlers.get("session_start");
    if (subagentStart === undefined) throw new Error("subagent handlers were not registered");
    const subagentContext = sessionContext("ses_root_sql_task", subagentFile);
    await subagentStart({}, subagentContext);

    const afterRoot = root.requests.slice(requestsAfterRoot).map((request) => request.path);
    expect(afterRoot.filter((requestPath) => requestPath !== "/v1/interests/subscribe")).toEqual(
      []
    );
    expect(root.exits).toEqual([]);
    expect(subagent.tools.find((tool) => tool.name === "legion")).toBeUndefined();
  });
  const sessionLockError = (sessionFile: string): Error => {
    const error = new Error(
      `Session publish lock unavailable for ${sessionFile}: another writer holds the publish lock. The staged rewrite was discarded without publishing.`
    );
    error.name = "SessionLockError";
    return error;
  };
  type HookOutcome = { readonly value: unknown } | { readonly error: string };
  const hookOutcomes = async (hooks: readonly (() => unknown)[]): Promise<HookOutcome[]> => {
    const outcomes: HookOutcome[] = [];
    for (const hook of hooks) {
      outcomes.push(
        await Promise.resolve()
          .then(hook)
          .then(
            (value) => ({ value }),
            (error: unknown) => ({ error: error instanceof Error ? error.message : String(error) })
          )
      );
    }
    return outcomes;
  };
  test("a subagent whose first transcript publish loses the session lock is still recognised at the next hook", async () => {
    const { childFile } = await createSubagentTranscriptPaths();
    const lockError = sessionLockError(childFile);
    let publishes = 0;
    const controller = await daemonController("ses_sub_lock", { bindEnvoy: false });
    const context = controller.context("ses_sub_lock", childFile, async () => {
      publishes++;
      if (publishes === 1) throw lockError;
    });
    const starts = () => hook(controller.handlers, "session_start")({}, context);
    const navigates = () => hook(controller.handlers, "session_tree")({}, context);
    const warnings: string[] = [];
    const stopSink = logger.registerLogSink((entry) => {
      if (entry.level === "warn") warnings.push(JSON.stringify(entry));
    });
    let outcomes: HookOutcome[];
    try {
      outcomes = await hookOutcomes([starts, navigates, navigates]);
    } finally {
      stopSink();
    }

    expect(outcomes).toEqual([{ value: undefined }, { value: undefined }, { value: undefined }]);
    expect(daemonRequests(controller.requests)).toEqual([]);
    expect(controller.exits).toEqual([]);
    expect(controller.tools.find((tool) => tool.name === "legion")).toBeUndefined();
    expect(publishes).toBe(2);
    expect(warnings.filter((warning) => warning.includes(lockError.message))).toHaveLength(1);
  });
  test("a subagent the host's roster names is recognised without publishing its transcript", async () => {
    const baseDirectory = await mkdtemp(path.join(os.tmpdir(), "legion-roster-subagent-"));
    temporaryPaths.push(baseDirectory);
    const childFile = path.join(baseDirectory, "omp-task-scout", "Scout.jsonl");
    testAgentRoster().push(
      {
        id: "Main",
        kind: "main",
        session: { sessionManager: { getSessionId: () => "ses_roster_parent" } },
        sessionFile: null,
      },
      {
        id: "Scout",
        kind: "sub",
        session: { sessionManager: { getSessionId: () => "ses_roster_sub" } },
        sessionFile: childFile,
      }
    );
    let publishes = 0;
    const controller = await daemonController("ses_roster_sub");
    const context = controller.context("ses_roster_sub", childFile, async () => {
      publishes++;
      throw sessionLockError(childFile);
    });

    const outcomes = await hookOutcomes([
      () => hook(controller.handlers, "session_start")({}, context),
    ]);

    expect(outcomes).toEqual([{ value: undefined }]);
    expect(daemonRequests(controller.requests)).toEqual([]);
    expect(controller.exits).toEqual([]);
    expect(controller.tools.find((tool) => tool.name === "legion")).toBeUndefined();
    expect(publishes).toBe(0);
  });
  test("a session the host's roster calls main boots as the top-level session even where its transcript sits like a subagent's", async () => {
    const { childFile } = await createSubagentTranscriptPaths();
    testAgentRoster().push({
      id: "Main",
      kind: "main",
      session: { sessionManager: { getSessionId: () => "ses_roster_main" } },
      sessionFile: childFile,
    });
    const controller = await daemonController("ses_roster_main");
    await hook(controller.handlers, "session_start")(
      {},
      controller.context("ses_roster_main", childFile)
    );

    expect(daemonRequests(controller.requests).map((request) => request.path)).toContain(
      "/legion/v1/claims/register"
    );
    expect(controller.tools.find((tool) => tool.name === "legion")).toBeDefined();
    expect(controller.exits).toEqual([]);
  });
  test("boots a controller with the boot token read from LEGION_BOOT_TOKEN_FILE, ignoring LEGION_BOOT_TOKEN", async () => {
    const controller = await daemonController("ses_controller_boot_file");
    process.env.LEGION_BOOT_TOKEN = "decoy";
    await started(controller, "ses_controller_boot_file");

    expect(daemonRequests(controller.requests)).toContainEqual({
      path: "/legion/v1/claims/register",
      body: expect.objectContaining({ bootToken: LAUNCH_BOOT_TOKEN }),
    });
  });
  test("exits the controller naming LEGION_BOOT_TOKEN_FILE, never its path, when the file is unreadable, never falling back to LEGION_BOOT_TOKEN", async () => {
    const controller = await daemonController("ses_controller_boot_unreadable");
    process.env.LEGION_BOOT_TOKEN = "decoy";
    process.env.LEGION_BOOT_TOKEN_FILE = "/nonexistent/legion-secrets/controller";

    const { errors } = await loggedErrors(() =>
      started(controller, "ses_controller_boot_unreadable").then(
        () => undefined,
        () => undefined
      )
    );
    expect(controller.exits).toEqual([1]);
    expect(errors.join("\n")).toContain(
      "LEGION_BOOT_TOKEN_FILE names a file that could not be read (ENOENT)"
    );
    expect(errors.join("\n")).not.toContain("/nonexistent/legion-secrets/controller");
    expect(controller.requests.map((request) => request.path)).not.toContain(
      "/legion/v1/claims/register"
    );
  });
  // If this test fails because it is brittle, delete it.
  test("a controller's session start activates the legion tool and adds no other tool", async () => {
    const controller = await daemonController("ses_controller_tools");
    const toolsBeforeBoot = controller.tools.length;

    await started(controller, "ses_controller_tools");

    expect(controller.tools.slice(toolsBeforeBoot).map((tool) => tool.name)).toEqual(["legion"]);
    expect(controller.activeTools).toContain("legion");
  });
  // If this test fails because it is brittle, delete it.
  test("its tool_call hook bounds a claimed controller's call, refuses nothing and mints nothing for it", async () => {
    const controller = await daemonController("ses_controller_hook");
    const context = controller.context("ses_controller_hook");
    const call = {
      toolName: "bash",
      toolCallId: "toolu_pane",
      input: { command: "jj undo", timeout: 120 },
    };
    expect(await hook(controller.handlers, "tool_call")(call, context)).toBeUndefined();
    await hook(controller.handlers, "session_start")({}, context);
    expect(await hook(controller.handlers, "tool_call")(call, context)).toEqual({
      deadlineMs: 3_600_000,
    });
    expect(daemonRequests(controller.requests).map((request) => request.path)).not.toContain(
      "/legion/v1/grants"
    );
  });
  test("materializes the session transcript before the boot handshake", async () => {
    const order: string[] = [];
    const controller = await daemonController("ses_ensure_on_disk", {
      onRequest: (path) => order.push(`fetch:${path}`),
    });
    await hook(controller.handlers, "session_start")(
      {},
      controller.context("ses_ensure_on_disk", undefined, async () => {
        order.push("ensureOnDisk");
      })
    );

    expect(order.indexOf("ensureOnDisk")).toBeGreaterThanOrEqual(0);
    expect(order.indexOf("ensureOnDisk")).toBeLessThan(
      order.indexOf("fetch:/legion/v1/claims/register")
    );
  });
  // If this test fails because it is brittle, delete it.
  test("registers no legion tool at extension factory time", async () => {
    const fixture = await createPi();

    legionExtension(fixture.pi);

    expect(fixture.tools.find((tool) => tool.name === "legion")).toBeUndefined();
  });

  test("an active legion tool cannot act while the controller's registration is pending", async () => {
    const registering = Promise.withResolvers<void>();
    const answer = Promise.withResolvers<undefined>();
    const sessionId = "ses_controller_registering";
    const controller = await daemonController(sessionId, {
      register: () => {
        registering.resolve();
        return answer.promise;
      },
    });
    const boot = started(controller, sessionId);
    try {
      await settled("the controller's registration request", registering.promise);
      expect(controller.activeTools).toContain("legion");
      const beforeCall = daemonRequests(controller.requests);
      const tool = controller.tools.find((candidate) => candidate.name === "legion");
      await expect(
        tool?.execute(
          "call-unregistered",
          { op: "read_state" },
          undefined,
          undefined,
          controller.context(sessionId)
        )
      ).resolves.toMatchObject({
        isError: true,
        content: [
          { type: "text", text: "legion is available only to this session's registered claim" },
        ],
      });
      expect(daemonRequests(controller.requests)).toEqual(beforeCall);
    } finally {
      answer.resolve(undefined);
      await boot;
    }
  });
});

interface LaunchedController {
  readonly token: string;
  readonly registration: Record<string, unknown>;
  readonly secretsDir: string;
  readonly requests: DaemonRequest[];
  readonly sentUserMessages: string[];
  readonly sentMessages: SentMessage[];
  readonly sentMessageOptions: unknown[];
  readonly sentUserMessageOptions: unknown[];
  readonly entries: AppendedEntry[];
  readonly exits: number[];
  readonly tools: RegisteredTool[];
  readonly activeTools: readonly string[];
  readonly commands: RegisteredCommand[];
  readonly title: HostTitle;
  readonly models: HostModels;
  readonly handlers: Map<string, Handler>;
  readonly context: (
    sessionId: string,
    sessionFile?: string,
    ensureOnDisk?: () => Promise<void>
  ) => SessionContext;
  readonly listener: { lost: boolean };
  readonly holder: () => string;
  readonly nextSoftClaim: () => Promise<void>;
}

interface LaunchedControllerOptions {
  readonly sessionId: string;
  readonly register?: (
    body: Record<string, unknown>
  ) => Response | undefined | Promise<Response | undefined>;
  readonly project?: string;
  readonly daemonProject?: string;
  readonly order?: "envoy.ts" | "legion.ts";
  readonly bindEnvoy?: false;
  readonly grant?: () => Response;
  readonly startMessage?: string;
  readonly stateFixture?: string;
  readonly onRequest?: (path: string, headers: Headers) => void;
  readonly answer?: (
    path: string,
    body: Record<string, unknown> | undefined
  ) => Response | undefined;
  readonly roleClaim?: () => Response | undefined | Promise<Response | undefined>;
  readonly freesRole?: true;
  readonly sendUserMessage?: () => Promise<void>;
  readonly daemonContract?: number;
}

const CONTROLLER_POD_UPDATE = {
  round: "pod:9d3f0c7a-2b41-4a39-9f6b-6c1d0a7e5b22",
  reasons: "the project's controller asked for the replacement of this pod",
  opened: true,
};

async function launchedController(options: LaunchedControllerOptions): Promise<LaunchedController> {
  const project = options.project ?? "omp";
  const token = `legion-${project}-controller`;
  const registration = {
    claimToken: token,
    role: "controller",
    generation: 2,
    secret: fixtureSecret("reg"),
  };
  const stateDir = controllerStateDirectory();
  const secretsDir = path.join(stateDir, "secrets");
  await mkdir(secretsDir, { mode: 0o700 });
  const capabilityFile = path.join(secretsDir, token);
  await writeFile(capabilityFile, `${CONTROLLER_SECRET}\n`, { mode: 0o600 });
  process.env.LEGION_CONTROLLER = "1";
  process.env.LEGION_ROLE = "controller";
  process.env.LEGION_CONTROLLER_SECRET_FILE = capabilityFile;
  process.env.LEGION_DAEMON_URL = "http://daemon.test";
  process.env.ENVOY_URL = "http://envoy.test";
  process.env.LEGION_PROJECT = project;
  process.env.LEGION_STATE_DIR = stateDir;
  process.env.LEGION_CONTROLLER_START_MESSAGE =
    options.startMessage ?? "Legion controller start: read your open records and the live state";

  const requests: DaemonRequest[] = [];
  const goldenState = JSON.parse(
    await readFile(
      path.join(
        import.meta.dir,
        "../../contracts/fixtures/daemon-api",
        options.stateFixture ?? "state.json"
      ),
      "utf8"
    )
  );
  const daemonState = {
    ...goldenState,
    daemon: { ...goldenState.daemon, project: options.daemonProject ?? project.toUpperCase() },
  };
  let grants = 0;
  let holder = options.sessionId;
  const listener = { lost: false };
  let softClaim = Promise.withResolvers<void>();
  const interests = new Map<string, Set<string>>();
  globalThis.fetch = (async (input, init) => {
    const url = new URL(input.toString());
    const body = init?.body == null ? undefined : JSON.parse(init.body.toString());
    requests.push({ path: url.pathname, body });
    options.onRequest?.(url.pathname, new Headers(init?.headers));
    const answered = options.answer?.(url.pathname, body);
    if (answered !== undefined) return answered;
    if (url.pathname === "/legion/v1/claims/register") {
      return (await options.register?.(body)) ?? Response.json(registration);
    }
    if (url.pathname === "/legion/v1/grants") {
      if (options.grant !== undefined) return options.grant();
      grants += 1;
      return Response.json({
        grantId: `controller-grant-${grants}`,
        expiresAt: "2099-01-01T00:00:00Z",
      });
    }
    if (url.pathname === "/legion/v1/state") return Response.json(daemonState);
    if (url.pathname === "/healthz") {
      return Response.json(
        { status: "ok", project: daemonState.daemon.project },
        options.daemonContract === undefined
          ? undefined
          : { headers: { "Legion-Daemon-Contract": String(options.daemonContract) } }
      );
    }
    if (url.pathname === "/legion/v1/issues/pod-update") {
      return Response.json(CONTROLLER_POD_UPDATE);
    }
    if (url.pathname === "/legion/v1/claims/ready") return new Response(null, { status: 204 });
    if (url.pathname.startsWith("/legion/")) {
      return Response.json({ error: "no route" }, { status: 404 });
    }
    if (isRoleSetPath(url.pathname)) {
      const refused = body?.role === token ? await options.roleClaim?.() : undefined;
      if (refused !== undefined) return refused;
      if (
        (body?.soft === true || url.pathname === "/v1/roles/set-if-holder") &&
        body.session_id !== holder &&
        body.previous_session_id !== holder &&
        !listener.lost
      ) {
        return Response.json(
          { error: `role ${token} is held by ${holder}`, role: token, holder },
          { status: 409 }
        );
      }
      holder = body?.session_id ?? holder;
      listener.lost = false;
      if (body?.soft === true) {
        softClaim.resolve();
        softClaim = Promise.withResolvers<void>();
      }
    }
    if (url.pathname === `/v1/roles/${token}`) {
      if (listener.lost) {
        return Response.json({ error: `no holder for role ${token}` }, { status: 404 });
      }
      return Response.json({ role: token, holder, last_seen: 1 });
    }
    if (url.pathname === "/v1/interests/subscribe") {
      const topics = interests.get(body.session_id) ?? new Set<string>();
      for (const topic of body.topics ?? []) topics.add(topic);
      interests.set(body.session_id, topics);
    }
    if (url.pathname === "/v1/interests/unsubscribe") {
      for (const topic of body.topics ?? []) interests.get(body.session_id)?.delete(topic);
      if (
        options.freesRole &&
        body.session_id === holder &&
        body.topics?.includes(`${ROLE_TOPIC_PREFIX}${token}`)
      ) {
        listener.lost = true;
      }
    }
    const read = /^\/v1\/interests\/(?!subscribe$|unsubscribe$)([^/]+)$/.exec(url.pathname);
    const session = read?.[1] ?? body?.session_id ?? options.sessionId;
    return Response.json({
      session_id: session,
      machine_id: "machine",
      dir: "/tmp/legion-workspace",
      topics: read === null ? [token] : [...(interests.get(session) ?? [])],
      ...deliveryFor(url.pathname, body, session),
    });
  }) as typeof fetch;

  const exits: number[] = [];
  setLegionBootstrapExitForTests((code) => {
    exits.push(code);
    throw new Error("process would exit");
  });
  const fixture = await createPi({
    bindEnvoy: options.bindEnvoy ?? options.order !== "legion.ts",
    sendUserMessage: options.sendUserMessage,
  });
  legionExtension(fixture.pi);
  if (options.order === "legion.ts") await envoyExtension(fixture.pi as never);
  return {
    token,
    registration,
    secretsDir,
    requests,
    sentUserMessages: fixture.sentUserMessages,
    sentMessages: fixture.sentMessages,
    sentMessageOptions: fixture.sentMessageOptions,
    sentUserMessageOptions: fixture.sentUserMessageOptions,
    entries: fixture.entries,
    exits,
    tools: fixture.tools,
    activeTools: fixture.activeTools,
    commands: fixture.commands,
    title: fixture.title,
    models: fixture.models,
    handlers: fixture.handlers,
    context: (sessionId, sessionFile = `/tmp/${sessionId}.jsonl`, ensureOnDisk) =>
      sessionContext(sessionId, sessionFile, ensureOnDisk, fixture.title),
    listener,
    holder: () => holder,
    nextSoftClaim: () => softClaim.promise,
  };
}

async function daemonController(
  sessionId: string,
  options: Omit<LaunchedControllerOptions, "sessionId" | "stateFixture"> = {}
): Promise<LaunchedController> {
  const secrets = await mkdtemp(path.join(os.tmpdir(), "legion-controller-boot-"));
  temporaryPaths.push(secrets);
  const bootFile = path.join(secrets, "LEGION_BOOT_TOKEN");
  await writeFile(bootFile, `${LAUNCH_BOOT_TOKEN}\n`, { mode: 0o600 });
  process.env.LEGION_BOOT_TOKEN_FILE = bootFile;
  const controller = await launchedController({
    ...options,
    sessionId,
    stateFixture: "state-controller-claim.json",
  });
  delete process.env.LEGION_CONTROLLER_SECRET_FILE;
  delete process.env.LEGION_CONTROLLER_START_MESSAGE;
  return controller;
}

const started = async (controller: LaunchedController, sessionId: string): Promise<unknown> =>
  hook(controller.handlers, "session_start")({}, controller.context(sessionId));

interface CommandNotice {
  readonly message: string;
  readonly level: "info" | "warning";
}

function commandContext(
  context: SessionContext,
  options: { readonly idle?: boolean; readonly notices?: CommandNotice[] } = {}
): CommandContext {
  const { idle = true, notices } = options;
  return {
    ...context,
    isIdle: () => idle,
    ...(notices === undefined
      ? {}
      : { ui: { notify: (message, level) => notices.push({ message, level }) } }),
  };
}

async function runStartCommand(
  fixture: { readonly commands: readonly RegisteredCommand[] },
  context: SessionContext,
  options: { readonly idle?: boolean } = {}
): Promise<CommandNotice[]> {
  const command = fixture.commands.find((entry) => entry.name === "legion-controller-start");
  if (command === undefined) throw new Error("controller start command was not registered");
  const notices: CommandNotice[] = [];
  await command.handler("", commandContext(context, { ...options, notices }));
  return notices;
}

async function startOperatorController(
  fixture: {
    readonly handlers: Map<string, Handler>;
    readonly commands: readonly RegisteredCommand[];
  },
  context: SessionContext,
  options: { readonly idle?: boolean } = {}
): Promise<CommandNotice[]> {
  await fixture.handlers.get("session_start")?.({}, context);
  return runStartCommand(fixture, context, options);
}

const NOTHING_TO_DO = {
  message: expect.stringContaining("legion: nothing to do"),
  level: "info",
} as const;

const claimRefused = (error: string): CommandNotice => ({
  message: `legion: the controller claim failed: ${error}. Run /legion-claim-controller to claim again; it sends the start message once the claim succeeds.`,
  level: "warning",
});

const claimRefusedAfterSend = (error: string): CommandNotice => ({
  message: `legion: the controller claim failed after the start message was sent: ${error}. The start turn has the controller's registration; run /legion-claim-controller to claim the controller role and its wakes again.`,
  level: "warning",
});

const REGISTRATION_REVOKED_WARNING =
  "legion: re-claiming the controller for this session failed (POST /legion/v1/claims/register failed with 403: capability revoked). Until a re-claim succeeds, controller wakes and merges will not reach this session, and the `legion` tool's operations that call the daemon have no controller grant to mint and fail.";

async function loggedErrors<T>(
  run: () => Promise<T>
): Promise<{ readonly value: T; readonly errors: string[] }> {
  const errors: string[] = [];
  const stopSink = logger.registerLogSink((entry) => {
    if (entry.level === "error") errors.push(entry.message);
  });
  try {
    return { value: await run(), errors };
  } finally {
    stopSink();
  }
}

interface LoggedWarning {
  readonly message: string;
  readonly context: Record<string, unknown> | undefined;
}

async function loggedWarnings<T>(
  run: () => Promise<T>
): Promise<{ readonly value: T; readonly warnings: LoggedWarning[] }> {
  const warnings: LoggedWarning[] = [];
  const stopSink = logger.registerLogSink((entry) => {
    if (entry.level === "warn") warnings.push({ message: entry.message, context: entry.context });
  });
  try {
    return { value: await run(), warnings };
  } finally {
    stopSink();
  }
}

async function onFakeClock<T>(
  what: string,
  work: () => Promise<T>
): Promise<{ readonly value: T; readonly elapsedMs: number }> {
  jest.useFakeTimers();
  try {
    const started = Date.now();
    const settled: { outcome?: { readonly value: T } | { readonly error: unknown } } = {};
    void work().then(
      (value) => {
        settled.outcome = { value };
      },
      (error: unknown) => {
        settled.outcome = { error };
      }
    );
    await turnsUntil(what, () => settled.outcome !== undefined, {
      each: () => jest.advanceTimersByTime(1),
    });
    const elapsedMs = Date.now() - started;
    const { outcome } = settled;
    if (outcome === undefined || "error" in outcome) throw outcome?.error;
    return { value: outcome.value, elapsedMs };
  } finally {
    jest.useRealTimers();
  }
}

async function startRefusedController(
  fixture: Parameters<typeof startOperatorController>[0],
  context: SessionContext
): Promise<{ readonly notices: CommandNotice[]; readonly errors: string[] }> {
  const { value, errors } = await loggedErrors(() => startOperatorController(fixture, context));
  return { notices: value, errors };
}

async function followedTopics(
  fixture: { readonly tools: readonly RegisteredTool[] },
  context: SessionContext
): Promise<readonly string[]> {
  const whoami = fixture.tools.find((tool) => tool.name === "envoy_whoami");
  if (whoami === undefined) throw new Error("envoy_whoami was not registered");
  const { details } = await whoami.execute("follows", {}, undefined, undefined, context);
  const { topics } = details;
  if (!Array.isArray(topics)) throw new Error("envoy_whoami reported no topics");
  return topics.filter((topic): topic is string => typeof topic === "string");
}

function interestTopics(
  requests: readonly DaemonRequest[],
  path: "/v1/interests/subscribe" | "/v1/interests/unsubscribe",
  sessionId?: string
): string[][] {
  const lists: string[][] = [];
  for (const request of requests) {
    if (request.path !== path) continue;
    const body = request.body as { readonly session_id?: unknown; readonly topics?: unknown };
    if (sessionId !== undefined && body?.session_id !== sessionId) continue;
    if (!Array.isArray(body?.topics)) continue;
    lists.push(body.topics.filter((topic): topic is string => typeof topic === "string"));
  }
  return lists;
}

function registeredTopics(
  requests: readonly DaemonRequest[],
  sessionId?: string
): readonly string[] {
  return interestTopics(requests, "/v1/interests/subscribe", sessionId).at(-1) ?? [];
}

function unregisteredTopics(
  requests: readonly DaemonRequest[],
  sessionId?: string
): readonly string[][] {
  return interestTopics(requests, "/v1/interests/unsubscribe", sessionId);
}

describe("the operator-launched controller (LEGION_CONTROLLER=1)", () => {
  let retryDraw: { mockRestore(): void } | undefined;
  beforeEach(() => {
    retryDraw = spyOn(Math, "random").mockReturnValue(1 - Number.EPSILON);
  });
  afterEach(() => {
    retryDraw?.mockRestore();
  });

  test("its startup makes no daemon call and claims no role; /legion-controller-start reads the daemon's project, registers on the claim route with its capability, then claims the controller role, and asks nothing else", async () => {
    const controller = await launchedController({ sessionId: "ses_controller" });
    await controller.handlers.get("session_start")?.({}, controller.context("ses_controller"));

    expect(daemonRequests(controller.requests)).toEqual([]);
    expect(controller.requests.map((request) => request.path)).not.toContain("/v1/roles/set");
    expect(controller.sentUserMessages).toEqual([]);
    expect(controller.tools.map((tool) => tool.name)).toContain("legion");

    expect(await runStartCommand(controller, controller.context("ses_controller"))).toEqual([]);

    expect(controller.requests.map((request) => request.path)).toContain("/healthz");
    expect(controller.requests.map((request) => request.path)).not.toContain("/legion/v1/state");
    expect(daemonRequests(controller.requests)).toEqual([
      {
        path: "/legion/v1/claims/register",
        body: {
          bootToken: CONTROLLER_SECRET,
          sessionId: "ses_controller",
          ompSessionFile: "/tmp/ses_controller.jsonl",
          agentId: "ses_controller",
          pluginContract: PLUGIN_CONTRACT,
        },
      },
    ]);
    const paths = controller.requests.map((request) => request.path);
    const roleClaimBody = {
      session_id: "ses_controller",
      role: controller.token,
      client_instance_id: registeredClientInstance(controller.requests, "ses_controller"),
    };
    const roleClaim = controller.requests.findIndex(
      (request) =>
        request.path === "/v1/roles/set" &&
        JSON.stringify(request.body) === JSON.stringify(roleClaimBody)
    );
    expect(roleClaim).toBeGreaterThan(paths.indexOf("/legion/v1/claims/register"));
    expect(controller.exits).toEqual([]);
  });

  test("/legion-controller-start whose registration replaces a session names it as the role claim's previous_session_id", async () => {
    let answer: Record<string, unknown> | undefined;
    const controller = await launchedController({
      sessionId: "ses_controller_after",
      register: () => (answer === undefined ? undefined : Response.json(answer)),
    });
    answer = { ...controller.registration, replaces: "ses_controller_before" };
    const context = controller.context("ses_controller_after");
    await controller.handlers.get("session_start")?.({}, context);
    expect(await runStartCommand(controller, context)).toEqual([]);

    const roleClaims = controller.requests.filter(
      (request) =>
        request.path === "/v1/roles/set" &&
        typeof request.body === "object" &&
        request.body !== null &&
        "role" in request.body &&
        request.body.role === controller.token
    );
    expect(roleClaims.map((request) => request.body)).toEqual([
      {
        session_id: "ses_controller_after",
        role: controller.token,
        previous_session_id: "ses_controller_before",
        client_instance_id: registeredClientInstance(controller.requests, "ses_controller_after"),
      },
    ]);
    expect(controller.exits).toEqual([]);
  });

  test("/legion-controller-start sends LEGION_CONTROLLER_START_MESSAGE once, after the registration and before the role claim and the controller topic's registration, marking the start turn sent before it", async () => {
    const topic = "notifications.legion.omp.controller";
    const message = "Legion controller start: read your open records and the live state";
    const sentAtRegister: string[][] = [];
    const sentAtRoleClaim: string[][] = [];
    const atTopicRegistration: { sent: string[]; mark: unknown }[] = [];
    const controller = await launchedController({
      sessionId: "ses_controller_start",
      startMessage: message,
      onRequest: (path) => {
        if (path === "/legion/v1/claims/register") {
          sentAtRegister.push([...controller.sentUserMessages]);
        }
        if (path === "/v1/roles/set") sentAtRoleClaim.push([...controller.sentUserMessages]);
        if (
          path === "/v1/interests/subscribe" &&
          registeredTopics(controller.requests).includes(topic)
        ) {
          atTopicRegistration.push({
            sent: [...controller.sentUserMessages],
            mark: envoyPluginInterface().startupTurn,
          });
        }
      },
    });
    const context = controller.context("ses_controller_start");
    await controller.handlers.get("session_start")?.({}, context);
    expect(controller.sentUserMessages).toEqual([]);
    expect(atTopicRegistration).toEqual([]);

    const sentAt = Date.UTC(2026, 10, 14, 9, 30);
    setSystemTime(new Date(sentAt));
    try {
      expect(await runStartCommand(controller, context)).toEqual([]);
    } finally {
      setSystemTime();
    }

    expect(sentAtRegister).toEqual([[]]);
    expect(sentAtRoleClaim).toEqual([[message]]);
    expect(atTopicRegistration).toEqual([
      { sent: [message], mark: { session: "ses_controller_start", sentAt: expect.any(Number) } },
    ]);
    expect(await followedTopics(controller, context)).toContain(topic);
    expect(registeredTopics(controller.requests, "ses_controller_start")).toContain(topic);
    expect(controller.sentUserMessages).toEqual([message]);
    expect(controller.sentUserMessageOptions).toEqual([undefined]);
    expect(envoyPluginInterface().startupTurn).toEqual({
      session: "ses_controller_start",
      sentAt,
    });

    const registrations = controller.requests.filter(
      (request) => request.path === "/legion/v1/claims/register"
    ).length;
    expect(await runStartCommand(controller, context)).toEqual([NOTHING_TO_DO]);
    expect(controller.sentUserMessages).toEqual([message]);
    expect(
      controller.requests.filter((request) => request.path === "/legion/v1/claims/register")
    ).toHaveLength(registrations);
  });

  test("/legion-controller-start run again while the start command's claim is in flight registers once and says nothing to do", async () => {
    const held = Promise.withResolvers<void>();
    const firstRegistration = Promise.withResolvers<void>();
    let registrations = 0;
    const controller = await launchedController({
      sessionId: "ses_controller_start_twice",
      register: async () => {
        registrations += 1;
        firstRegistration.resolve();
        await held.promise;
        return undefined;
      },
    });
    const context = controller.context("ses_controller_start_twice");
    await controller.handlers.get("session_start")?.({}, context);

    const first = runStartCommand(controller, context);
    await settled("the start command's claims/register", firstRegistration.promise);
    const second = runStartCommand(controller, context);
    held.resolve();

    expect(await first).toEqual([]);
    expect(await second).toEqual([
      {
        message: "legion: waiting for the controller claim already running to finish.",
        level: "info",
      },
      NOTHING_TO_DO,
    ]);
    expect(registrations).toBe(1);
    expect(controller.sentUserMessages).toEqual([
      "Legion controller start: read your open records and the live state",
    ]);
  });

  test("/legion-claim-controller typed during the start command's claim says it waits, and registers only after that claim ends", async () => {
    const held = Promise.withResolvers<void>();
    const firstRegistration = Promise.withResolvers<void>();
    let registrations = 0;
    let inFlight = 0;
    let mostInFlight = 0;
    const controller = await launchedController({
      sessionId: "ses_controller_claim_during_start",
      register: async () => {
        registrations += 1;
        inFlight += 1;
        mostInFlight = Math.max(mostInFlight, inFlight);
        firstRegistration.resolve();
        if (registrations === 1) await held.promise;
        inFlight -= 1;
        return undefined;
      },
    });
    const context = controller.context("ses_controller_claim_during_start");
    await controller.handlers.get("session_start")?.({}, context);
    const claimCommand = controller.commands.find(
      (command) => command.name === "legion-claim-controller"
    );
    if (claimCommand === undefined) throw new Error("controller claim command was not registered");

    const start = runStartCommand(controller, context);
    await settled("the start command's claims/register", firstRegistration.promise);
    const manualNotices: CommandNotice[] = [];
    const manual = claimCommand.handler("", commandContext(context, { notices: manualNotices }));
    const waiting: CommandNotice = {
      message: "legion: waiting for the controller claim already running to finish.",
      level: "info",
    };
    expect(manualNotices).toEqual([waiting]);
    for (let turn = 0; turn < 50; turn += 1) {
      const nextTurn = Promise.withResolvers<void>();
      setImmediate(nextTurn.resolve);
      await nextTurn.promise;
    }
    held.resolve();
    expect(await start).toEqual([]);
    await manual;
    expect(manualNotices).toEqual([waiting]);

    expect(registrations).toBe(2);
    expect(mostInFlight).toBe(1);
    expect(controller.sentUserMessages).toEqual([
      "Legion controller start: read your open records and the live state",
    ]);
  });

  // If this test fails because it is brittle, delete it.
  test("a launched claim with LEGION_CONTROLLER_START_MESSAGE unset warns and makes no /legion/v1/claims/register request", async () => {
    const controller = await launchedController({ sessionId: "ses_controller_no_start_message" });
    delete process.env.LEGION_CONTROLLER_START_MESSAGE;

    const { notices } = await startRefusedController(
      controller,
      controller.context("ses_controller_no_start_message")
    );

    expect(notices).toEqual([
      claimRefused("LEGION_CONTROLLER_START_MESSAGE is required for Legion"),
    ]);
    expect(
      controller.requests.filter((request) => request.path === "/legion/v1/claims/register")
    ).toEqual([]);
    expect(controller.sentUserMessages).toEqual([]);
  });

  // If this test fails because it is brittle, delete it.
  test("a refused registration warns naming the daemon's refusal and /legion-claim-controller, sends nothing, and /legion-claim-controller then claims and sends the start message once", async () => {
    let refuse = true;
    const controller = await launchedController({
      sessionId: "ses_controller_refused",
      register: () =>
        refuse ? Response.json({ error: "capability revoked" }, { status: 403 }) : undefined,
    });
    const { notices, errors } = await startRefusedController(
      controller,
      controller.context("ses_controller_refused")
    );

    expect(notices).toEqual([
      claimRefused("POST /legion/v1/claims/register failed with 403: capability revoked"),
    ]);
    expect(errors).toContain(
      "[legion] the controller claim failed: POST /legion/v1/claims/register failed with 403: capability revoked"
    );
    expect(controller.sentUserMessages).toEqual([]);
    expect(controller.requests.map((request) => request.path)).not.toContain("/v1/roles/set");
    expect(envoyPluginInterface().startupTurn).toBeUndefined();

    refuse = false;
    const claimCommand = controller.commands.find(
      (command) => command.name === "legion-claim-controller"
    );
    if (claimCommand === undefined) throw new Error("controller claim command was not registered");
    await claimCommand.handler("", commandContext(controller.context("ses_controller_refused")));
    await claimCommand.handler("", commandContext(controller.context("ses_controller_refused")));

    expect(controller.sentUserMessages).toEqual([
      "Legion controller start: read your open records and the live state",
    ]);
    expect(envoyPluginInterface().startupTurn).toEqual({
      session: "ses_controller_refused",
      sentAt: expect.any(Number),
    });
  });

  test("a start command whose controller-topic subscribe throws after the send warns that the start message was sent, and a retried claim registers the topic and sends one start message in total", async () => {
    const topic = "notifications.legion.omp.controller";
    let refused = false;
    const controller = await launchedController({
      sessionId: "ses_controller_subscribe_retry",
      answer: (path) => {
        if (refused || path !== "/v1/interests/subscribe") return;
        if (!registeredTopics(controller.requests).includes(topic)) return;
        refused = true;
        return Response.json({ error: "this registration was not requested" }, { status: 409 });
      },
    });

    const context = controller.context("ses_controller_subscribe_retry");
    const { notices } = await startRefusedController(controller, context);
    expect(notices).toEqual([claimRefusedAfterSend("this registration was not requested")]);
    expect(controller.sentUserMessages).toEqual([
      "Legion controller start: read your open records and the live state",
    ]);
    expect(envoyPluginInterface().startupTurn).toEqual({
      session: "ses_controller_subscribe_retry",
      sentAt: expect.any(Number),
    });
    expect(await followedTopics(controller, context)).not.toContain(topic);

    const claimCommand = controller.commands.find(
      (command) => command.name === "legion-claim-controller"
    );
    if (claimCommand === undefined) throw new Error("controller claim command was not registered");
    const requestsBeforeRetry = controller.requests.length;
    await claimCommand.handler("", commandContext(context));

    expect(await followedTopics(controller, context)).toContain(topic);
    expect(
      registeredTopics(
        controller.requests.slice(requestsBeforeRetry),
        "ses_controller_subscribe_retry"
      )
    ).toContain(topic);
    expect(controller.sentUserMessages).toEqual([
      "Legion controller start: read your open records and the live state",
    ]);
  });

  test("a role claim refused after the send leaves the start turn's legion tool minting with the registration's secret, warns that the start message was sent, and /legion-claim-controller claims again and sends nothing more", async () => {
    const roleClaimReached = Promise.withResolvers<void>();
    const roleClaimHeld = Promise.withResolvers<void>();
    let refuseRole = true;
    const controller = await launchedController({
      sessionId: "ses_controller_role_refused",
      roleClaim: async () => {
        if (!refuseRole) return undefined;
        roleClaimReached.resolve();
        await roleClaimHeld.promise;
        return Response.json({ error: "role claims are closed" }, { status: 403 });
      },
    });
    const context = controller.context("ses_controller_role_refused");
    const started = startRefusedController(controller, context);
    await settled("the controller's role claim to reach the listener", roleClaimReached.promise);
    expect(controller.sentUserMessages).toEqual([
      "Legion controller start: read your open records and the live state",
    ]);

    const legion = controller.tools.find((tool) => tool.name === "legion");
    if (legion === undefined) throw new Error("the controller's legion tool was not registered");
    const requestsBeforeTool = controller.requests.length;
    await expect(
      legion.execute("start-turn-state", { op: "read_state" }, undefined, undefined, context)
    ).resolves.toMatchObject({
      content: [{ type: "text", text: expect.stringContaining("project OMP") }],
    });
    await expect(
      legion.execute(
        "start-turn-replace-pod",
        { op: "replace_pod", issue: "REPO-42" },
        undefined,
        undefined,
        context
      )
    ).resolves.toEqual({
      content: [{ type: "text", text: JSON.stringify(CONTROLLER_POD_UPDATE) }],
      details: CONTROLLER_POD_UPDATE,
    });
    expect(daemonRequests(controller.requests.slice(requestsBeforeTool))).toEqual([
      { path: "/legion/v1/state", body: undefined },
      {
        path: "/legion/v1/grants",
        body: { sessionId: "ses_controller_role_refused", secret: controller.registration.secret },
      },
      {
        path: "/legion/v1/issues/pod-update",
        body: { grantId: "controller-grant-1", issue: "REPO-42" },
      },
    ]);

    roleClaimHeld.resolve();
    const { notices } = await started;
    expect(notices).toEqual([claimRefusedAfterSend("role claims are closed")]);
    await expect(
      legion.execute("after-refusal-state", { op: "read_state" }, undefined, undefined, context)
    ).resolves.toMatchObject({
      content: [{ type: "text", text: expect.stringContaining("project OMP") }],
    });

    const registrations = () =>
      controller.requests.filter((request) => request.path === "/legion/v1/claims/register");
    expect(registrations()).toHaveLength(1);
    expect(await runStartCommand(controller, context)).toEqual([
      {
        message:
          "legion: this process already sent the start message, but its controller claim did not finish; run /legion-claim-controller to claim the controller role and its wakes again.",
        level: "warning",
      },
    ]);
    expect(registrations()).toHaveLength(1);

    refuseRole = false;
    const claimCommand = controller.commands.find(
      (command) => command.name === "legion-claim-controller"
    );
    if (claimCommand === undefined) throw new Error("controller claim command was not registered");
    await claimCommand.handler("", commandContext(context));

    expect(registrations()).toHaveLength(2);
    expect(controller.holder()).toBe("ses_controller_role_refused");
    expect(await followedTopics(controller, context)).toContain(
      "notifications.legion.omp.controller"
    );
    expect(registeredTopics(controller.requests, "ses_controller_role_refused")).toContain(
      "notifications.legion.omp.controller"
    );
    expect(controller.sentUserMessages).toEqual([
      "Legion controller start: read your open records and the live state",
    ]);
    expect(await runStartCommand(controller, context)).toEqual([NOTHING_TO_DO]);
  });

  test("a hand-started takeover with no prior claim in this process sends no start message of its own", async () => {
    const controller = await launchedController({ sessionId: "ses_controller_takeover_only" });
    delete process.env.LEGION_CONTROLLER;
    delete process.env.LEGION_ROLE;
    delete process.env.LEGION_CONTROLLER_START_MESSAGE;
    const claimCommand = controller.commands.find(
      (command) => command.name === "legion-claim-controller"
    );
    if (claimCommand === undefined) throw new Error("controller claim command was not registered");
    await claimCommand.handler(
      "",
      commandContext(controller.context("ses_controller_takeover_only"))
    );

    expect(controller.sentUserMessages).toEqual([]);
    expect(
      await runStartCommand(controller, controller.context("ses_controller_takeover_only"))
    ).toEqual([NOTHING_TO_DO]);
    expect(controller.sentUserMessages).toEqual([]);
  });

  test("a hand-started takeover sends no start message of its own: the operator's own session speaks for itself", async () => {
    const controller = await launchedController({ sessionId: "ses_controller_takeover_pane" });
    await startOperatorController(controller, controller.context("ses_controller_takeover_pane"));
    delete process.env.LEGION_CONTROLLER;
    delete process.env.LEGION_ROLE;
    const claimCommand = controller.commands.find(
      (command) => command.name === "legion-claim-controller"
    );
    if (claimCommand === undefined) throw new Error("controller claim command was not registered");
    await claimCommand.handler(
      "",
      commandContext(controller.context("ses_controller_takeover_hand"))
    );
    expect(
      await runStartCommand(controller, controller.context("ses_controller_takeover_hand"))
    ).toEqual([NOTHING_TO_DO]);

    expect(controller.sentUserMessages).toEqual([
      "Legion controller start: read your open records and the live state",
    ]);
  });

  test("a session switch (/new, /resume) does not resend the start message: only a fresh process launch does", async () => {
    const controller = await launchedController({ sessionId: "ses_controller_switch_before" });
    await startOperatorController(controller, controller.context("ses_controller_switch_before"));
    await controller.handlers.get("session_switch")?.(
      {},
      controller.context("ses_controller_switch_after", "/tmp/ses_controller_switch_after.jsonl")
    );
    expect(
      await runStartCommand(controller, controller.context("ses_controller_switch_after"))
    ).toEqual([NOTHING_TO_DO]);

    expect(controller.sentUserMessages).toEqual([
      "Legion controller start: read your open records and the live state",
    ]);
  });

  // If this test fails because it is brittle, delete it.
  test("a re-claim after a session change refused at the role claim warns that the session keeps its registration, and the next navigation claims again", async () => {
    let refuseRole = false;
    const controller = await launchedController({
      sessionId: "ses_controller_reclaim_before",
      roleClaim: () =>
        refuseRole
          ? Response.json({ error: "role claims are closed" }, { status: 403 })
          : undefined,
    });
    await startOperatorController(controller, controller.context("ses_controller_reclaim_before"));
    const notices: CommandNotice[] = [];
    const after: SessionContext = {
      ...controller.context("ses_controller_reclaim_after"),
      ui: { notify: (message, level) => notices.push({ message, level }), setWidget: recordWidget },
    };
    const registrations = () =>
      controller.requests.filter((request) => request.path === "/legion/v1/claims/register");

    refuseRole = true;
    await controller.handlers.get("session_switch")?.({}, after);

    expect(widgetCalls).toEqual([
      {
        key: "legion-controller-claim",
        lines: [
          "legion: re-claiming the controller for this session failed (role claims are closed). The session keeps its controller registration, but until a re-claim succeeds controller wakes and merges will not reach this session.",
        ],
      },
    ]);
    expect(notices).toEqual([]);
    expect(scheduledTimeouts).toEqual([]);
    const legion = controller.tools.find((tool) => tool.name === "legion");
    if (legion === undefined) throw new Error("the controller's legion tool was not registered");
    await expect(
      legion.execute("after-switch-state", { op: "read_state" }, undefined, undefined, after)
    ).resolves.toMatchObject({
      content: [{ type: "text", text: expect.stringContaining("project OMP") }],
    });
    expect(registrations()).toHaveLength(2);

    refuseRole = false;
    await controller.handlers.get("session_tree")?.({}, after);

    expect(registrations()).toHaveLength(3);
    expect(controller.holder()).toBe("ses_controller_reclaim_after");
    expect(notices).toEqual([]);
    expect(widgetCalls.slice(1)).toEqual([{ key: "legion-controller-claim", lines: undefined }]);
    expect(controller.sentUserMessages).toEqual([
      "Legion controller start: read your open records and the live state",
    ]);
  });

  test("a re-claim refused at its registration warns without saying the session keeps its registration, even for the session last registered", async () => {
    let refuseRegister = false;
    const controller = await launchedController({
      sessionId: "ses_controller_reclaim_revoked",
      register: () =>
        refuseRegister
          ? Response.json({ error: "capability revoked" }, { status: 403 })
          : undefined,
    });
    await startOperatorController(controller, controller.context("ses_controller_reclaim_revoked"));
    const notices: CommandNotice[] = [];
    const moved: SessionContext = {
      ...controller.context("ses_controller_reclaim_revoked", "/tmp/moved/revoked.jsonl"),
      ui: { notify: (message, level) => notices.push({ message, level }), setWidget: recordWidget },
    };
    const roleClaims = () =>
      controller.requests.filter((request) => request.path === "/v1/roles/set").length;
    const roleClaimsBefore = roleClaims();

    refuseRegister = true;
    await controller.handlers.get("session_tree")?.({}, moved);

    expect(widgetCalls).toEqual([
      {
        key: "legion-controller-claim",
        lines: [REGISTRATION_REVOKED_WARNING],
      },
    ]);
    expect(notices).toEqual([]);
    expect(scheduledTimeouts).toEqual([]);
    expect(roleClaims()).toBe(roleClaimsBefore);
  });

  test("a re-claim widget shown for a new session comes down when the operator switches back to the registered session", async () => {
    let refuseRegister = false;
    const registered = "ses_controller_widget_resume";
    const controller = await launchedController({
      sessionId: registered,
      register: () =>
        refuseRegister
          ? Response.json({ error: "daemon unavailable" }, { status: 503 })
          : undefined,
    });
    await startOperatorController(controller, controller.context(registered));
    const fresh: SessionContext = {
      ...controller.context("ses_controller_widget_new", "/tmp/ses_controller_widget_new.jsonl"),
      ui: { notify: () => undefined, setWidget: recordWidget },
    };
    refuseRegister = true;
    await controller.handlers.get("session_switch")?.({ reason: "new" }, fresh);
    expect(widgetCalls).toHaveLength(1);
    expect(widgetCalls[0]?.lines?.[0]).toContain(
      "re-claiming the controller for this session failed"
    );

    const back: SessionContext = {
      ...controller.context(registered),
      ui: { notify: () => undefined, setWidget: recordWidget },
    };
    await controller.handlers.get("session_switch")?.({ reason: "resume" }, back);

    expect(widgetCalls.slice(1)).toEqual([{ key: "legion-controller-claim", lines: undefined }]);
  });

  test("a re-claim's widget comes down at the session's next run, not at its start turn's run or a subagent's", async () => {
    let refuseRegister = false;
    const session = "ses_controller_widget_cleared";
    const controller = await launchedController({
      sessionId: session,
      register: () =>
        refuseRegister
          ? Response.json({ error: "capability revoked" }, { status: 403 })
          : undefined,
    });
    await startOperatorController(controller, controller.context(session));
    refuseRegister = true;
    await controller.handlers.get("session_tree")?.(
      {},
      controller.context(session, "/tmp/moved/widget-cleared.jsonl")
    );
    expect(widgetCalls).toEqual([
      { key: "legion-controller-claim", lines: [REGISTRATION_REVOKED_WARNING] },
    ]);

    await controller.handlers.get("agent_start")?.({}, controller.context("ses_task_subagent"));
    await controller.handlers.get("agent_start")?.({}, controller.context(session));
    expect(widgetCalls).toHaveLength(1);

    await controller.handlers.get("agent_start")?.({}, controller.context(session));
    expect(widgetCalls.slice(1)).toEqual([{ key: "legion-controller-claim", lines: undefined }]);
    await controller.handlers.get("agent_start")?.({}, controller.context(session));
    expect(widgetCalls).toHaveLength(2);
  });

  // If this test fails because it is brittle, delete it.
  test("a host with no widget shows the re-claim's refusal from its timer once the handler has returned", async () => {
    let refuseRegister = false;
    const session = "ses_controller_reclaim_no_widget";
    const controller = await launchedController({
      sessionId: session,
      register: () =>
        refuseRegister
          ? Response.json({ error: "capability revoked" }, { status: 403 })
          : undefined,
    });
    await startOperatorController(controller, controller.context(session));
    const notices: CommandNotice[] = [];
    const moved: SessionContext = {
      ...controller.context(session, "/tmp/moved/no-widget.jsonl"),
      ui: { notify: (message, level) => notices.push({ message, level }) },
    };

    refuseRegister = true;
    await controller.handlers.get("session_tree")?.({}, moved);

    expect(notices).toEqual([]);
    await runScheduledTimeouts();
    expect(notices).toEqual([{ message: REGISTRATION_REVOKED_WARNING, level: "warning" }]);
    expect(widgetCalls).toEqual([]);
  });

  test("the start command run while the operator's own first turn runs queues the start message behind it as a follow-up and leaves no startup-turn mark", async () => {
    const controller = await launchedController({ sessionId: "ses_controller_typed_first" });
    const context = controller.context("ses_controller_typed_first");
    await controller.handlers.get("session_start")?.({}, context);
    const unsent = { session: "ses_controller_typed_first", sentAt: undefined };
    expect(envoyPluginInterface().startupTurn).toEqual(unsent);
    await controller.handlers.get("agent_start")?.({}, controller.context("ses_task_subagent"));
    expect(envoyPluginInterface().startupTurn).toEqual(unsent);
    await controller.handlers.get("agent_start")?.({}, context);
    expect(envoyPluginInterface().startupTurn).toBeUndefined();

    expect(await runStartCommand(controller, context, { idle: false })).toEqual([]);

    expect(controller.sentUserMessages).toEqual([
      "Legion controller start: read your open records and the live state",
    ]);
    expect(controller.sentUserMessageOptions).toEqual([{ deliverAs: "followUp" }]);
    expect(envoyPluginInterface().startupTurn).toBeUndefined();
  });

  test("a session switch behind a start claim held at its registration says at once that it waits for that claim", async () => {
    const before = "ses_controller_before_hung";
    const after = "ses_controller_after_hung";
    let current = before;
    const firstRegistration = Promise.withResolvers<void>();
    const held = Promise.withResolvers<void>();
    let registrations = 0;
    const controller = await launchedController({
      sessionId: before,
      register: async () => {
        registrations += 1;
        if (registrations === 1) {
          firstRegistration.resolve();
          await held.promise;
        }
        return undefined;
      },
    });
    const base = controller.context(before);
    const context: SessionContext = {
      ...base,
      sessionManager: { ...base.sessionManager, getSessionId: () => current },
    };
    await controller.handlers.get("session_start")?.({}, context);
    const started = loggedErrors(() => runStartCommand(controller, context));
    await settled("the start command's claims/register", firstRegistration.promise);

    current = after;
    const switchNotices: CommandNotice[] = [];
    const waited = Promise.withResolvers<void>();
    const switchContext: SessionContext = {
      ...controller.context(after),
      ui: {
        notify: (message, level) => {
          switchNotices.push({ message, level });
          waited.resolve();
        },
        setWidget: recordWidget,
      },
    };
    const switched = controller.handlers.get("session_switch")?.({}, switchContext);
    await settled("the re-claim's waiting notice", waited.promise);

    expect(switchNotices).toEqual([
      {
        message: "legion: waiting for the controller claim already running to finish.",
        level: "info",
      },
    ]);
    expect(registrations).toBe(1);
    expect(scheduledTimeouts).toEqual([]);
    expect(widgetCalls).toEqual([]);

    held.resolve();
    await started;
    await switched;
    expect(registrations).toBe(2);
  });

  test("a /new during the start command's claim sends nothing from that claim, and the session change's re-claim registers the new session, sends the one start message there, and says so where the /new's reset leaves it", async () => {
    const before = "ses_controller_before_new";
    const after = "ses_controller_after_new";
    const message = "Legion controller start: read your open records and the live state";
    let current = before;
    const firstRegistration = Promise.withResolvers<void>();
    const held = Promise.withResolvers<void>();
    const sentAtRegister: {
      session: string;
      sent: string[];
      mark: EnvoyPluginInterface["startupTurn"];
    }[] = [];
    const controller = await launchedController({
      sessionId: before,
      register: async (body) => {
        sentAtRegister.push({
          session: String(body.sessionId),
          sent: [...controller.sentUserMessages],
          mark: envoyPluginInterface().startupTurn,
        });
        if (sentAtRegister.length === 1) {
          firstRegistration.resolve();
          await held.promise;
        }
        return undefined;
      },
    });
    const base = controller.context(before);
    const context: SessionContext = {
      ...base,
      sessionManager: { ...base.sessionManager, getSessionId: () => current },
    };
    await controller.handlers.get("session_start")?.({}, context);

    const started = loggedErrors(() => runStartCommand(controller, context));
    await settled("the start command's claims/register", firstRegistration.promise);
    current = after;
    const switchNotices: CommandNotice[] = [];
    const waited = Promise.withResolvers<void>();
    const switchContext: SessionContext = {
      ...controller.context(after),
      ui: {
        notify: (notice, level) => {
          switchNotices.push({ message: notice, level });
          waited.resolve();
        },
        setWidget: recordWidget,
      },
    };
    const switched = controller.handlers.get("session_switch")?.({}, switchContext);
    await settled("the re-claim's waiting notice", waited.promise);
    held.resolve();
    const { value: notices, errors } = await started;
    await switched;

    expect(notices).toEqual([]);
    expect(errors).toEqual([]);
    expect(switchNotices).toEqual([
      {
        message: "legion: waiting for the controller claim already running to finish.",
        level: "info",
      },
    ]);
    expect(widgetCalls).toEqual([
      {
        key: "legion-controller-claim",
        lines: [
          "legion: the session changed while the controller claim ran; the claim for the new session follows and sends the start message there.",
        ],
      },
    ]);
    expect(scheduledTimeouts).toEqual([]);
    expect(sentAtRegister).toEqual([
      { session: before, sent: [], mark: { session: before, sentAt: undefined } },
      { session: after, sent: [], mark: undefined },
    ]);
    expect(controller.sentUserMessages).toEqual([message]);
    expect(envoyPluginInterface().startupTurn).toEqual({
      session: after,
      sentAt: expect.any(Number),
    });
    expect(controller.holder()).toBe(after);
    expect(await runStartCommand(controller, controller.context(after))).toEqual([NOTHING_TO_DO]);
    await controller.handlers.get("agent_start")?.({}, controller.context(after));
    expect(envoyPluginInterface().startupTurn).toBeUndefined();
    expect(widgetCalls).toHaveLength(1);
  });

  test("the session's first run clears the startup-turn mark; a run in another session (a task subagent) leaves it", async () => {
    const controller = await launchedController({ sessionId: "ses_controller_first_run" });
    await startOperatorController(controller, controller.context("ses_controller_first_run"));
    const sent = envoyPluginInterface().startupTurn;
    expect(sent?.session).toBe("ses_controller_first_run");

    await controller.handlers.get("agent_start")?.({}, controller.context("ses_task_subagent"));
    expect(envoyPluginInterface().startupTurn).toEqual(sent);

    await controller.handlers.get("agent_start")?.(
      {},
      controller.context("ses_controller_first_run")
    );
    expect(envoyPluginInterface().startupTurn).toBeUndefined();
  });

  test("the session's shutdown clears the startup-turn mark", async () => {
    const controller = await launchedController({ sessionId: "ses_controller_shutdown" });
    await startOperatorController(controller, controller.context("ses_controller_shutdown"));
    expect(envoyPluginInterface().startupTurn?.session).toBe("ses_controller_shutdown");

    await controller.handlers.get("session_shutdown")?.(
      {},
      controller.context("ses_controller_shutdown")
    );

    expect(envoyPluginInterface().startupTurn).toBeUndefined();
  });

  test("a start message whose send the host fails clears the startup-turn mark the send set", async () => {
    const failed = Promise.withResolvers<void>();
    const marksAtSend: EnvoyPluginInterface["startupTurn"][] = [];
    const controller = await launchedController({
      sessionId: "ses_controller_send_failed",
      sendUserMessage: () => {
        marksAtSend.push(envoyPluginInterface().startupTurn);
        failed.reject(new Error("the host dropped the prompt before dispatch"));
        return failed.promise;
      },
    });
    await startOperatorController(controller, controller.context("ses_controller_send_failed"));
    expect(controller.sentUserMessages).toEqual([
      "Legion controller start: read your open records and the live state",
    ]);
    expect(marksAtSend).toEqual([
      { session: "ses_controller_send_failed", sentAt: expect.any(Number) },
    ]);

    await failed.promise.catch(() => undefined);
    expect(envoyPluginInterface().startupTurn).toBeUndefined();
  });

  test("/legion-claim-controller refused before the send clears the unsent startup-turn mark", async () => {
    const controller = await launchedController({
      sessionId: "ses_controller_claim_refused",
      register: () => Response.json({ error: "capability revoked" }, { status: 403 }),
    });
    const context = controller.context("ses_controller_claim_refused");
    await controller.handlers.get("session_start")?.({}, context);
    expect(envoyPluginInterface().startupTurn).toEqual({
      session: "ses_controller_claim_refused",
      sentAt: undefined,
    });

    const claimCommand = controller.commands.find(
      (command) => command.name === "legion-claim-controller"
    );
    if (claimCommand === undefined) throw new Error("controller claim command was not registered");
    await loggedErrors(async () => {
      await expect(claimCommand.handler("", commandContext(context))).rejects.toThrow(
        "POST /legion/v1/claims/register failed with 403: capability revoked"
      );
    });

    expect(controller.sentUserMessages).toEqual([]);
    expect(envoyPluginInterface().startupTurn).toBeUndefined();
  });

  test("a claim refused before the send while another claim waits behind it leaves the unsent startup-turn mark for that claim's send", async () => {
    const session = "ses_controller_claim_queued";
    const firstRegistering = Promise.withResolvers<void>();
    const refuseFirst = Promise.withResolvers<void>();
    const marksAtRegister: EnvoyPluginInterface["startupTurn"][] = [];
    const controller = await launchedController({
      sessionId: session,
      register: async () => {
        marksAtRegister.push(envoyPluginInterface().startupTurn);
        if (marksAtRegister.length > 1) return undefined;
        firstRegistering.resolve();
        await refuseFirst.promise;
        return Response.json({ error: "capability revoked" }, { status: 403 });
      },
    });
    const context = controller.context(session);
    await controller.handlers.get("session_start")?.({}, context);

    const claimCommand = controller.commands.find(
      (command) => command.name === "legion-claim-controller"
    );
    if (claimCommand === undefined) throw new Error("controller claim command was not registered");
    await loggedErrors(async () => {
      const first = claimCommand.handler("", commandContext(context));
      await settled("the first claim's claims/register", firstRegistering.promise);
      const second = claimCommand.handler("", commandContext(context));
      refuseFirst.resolve();
      await expect(first).rejects.toThrow(
        "POST /legion/v1/claims/register failed with 403: capability revoked"
      );
      await second;
    });

    expect(marksAtRegister).toEqual([
      { session, sentAt: undefined },
      { session, sentAt: undefined },
    ]);
    expect(controller.sentUserMessages).toEqual([
      "Legion controller start: read your open records and the live state",
    ]);
    expect(envoyPluginInterface().startupTurn).toEqual({ session, sentAt: expect.any(Number) });
  });

  test("the operator's controller marks its start turn unsent at session_start and claims nothing, and the start command's send marks it sent", async () => {
    const marksAtRegister: EnvoyPluginInterface["startupTurn"][] = [];
    const controller = await launchedController({
      sessionId: "ses_controller_pending",
      onRequest: (path) => {
        if (path === "/legion/v1/claims/register") {
          marksAtRegister.push(envoyPluginInterface().startupTurn);
        }
      },
    });
    const context = controller.context("ses_controller_pending");
    await controller.handlers.get("session_start")?.({}, context);

    expect(envoyPluginInterface().startupTurn).toEqual({
      session: "ses_controller_pending",
      sentAt: undefined,
    });
    expect(daemonRequests(controller.requests)).toEqual([]);
    expect(controller.requests.map((request) => request.path)).not.toContain("/v1/roles/set");

    const sentAt = Date.UTC(2026, 10, 14, 9, 30);
    setSystemTime(new Date(sentAt));
    try {
      expect(await runStartCommand(controller, context)).toEqual([]);
    } finally {
      setSystemTime();
    }

    expect(marksAtRegister).toEqual([{ session: "ses_controller_pending", sentAt: undefined }]);
    expect(controller.sentUserMessages).toEqual([
      "Legion controller start: read your open records and the live state",
    ]);
    expect(envoyPluginInterface().startupTurn).toEqual({
      session: "ses_controller_pending",
      sentAt,
    });
  });

  for (const [name, arrange, marks] of [
    [
      "the daemon-launched controller",
      async (controller: LaunchedController) => {
        const bootFile = path.join(controller.secretsDir, "LEGION_BOOT_TOKEN");
        await writeFile(bootFile, `${LAUNCH_BOOT_TOKEN}\n`, { mode: 0o600 });
        delete process.env.LEGION_CONTROLLER_SECRET_FILE;
        process.env.LEGION_BOOT_TOKEN_FILE = bootFile;
      },
      [
        {
          path: "/legion/v1/claims/register",
          mark: { session: "ses_no_pending_mark", sentAt: undefined },
        },
        {
          path: "/legion/v1/claims/ready",
          mark: { session: "ses_no_pending_mark", sentAt: expect.any(Number) },
        },
      ],
    ],
    [
      "a controller session with no start message",
      async () => {
        delete process.env.LEGION_CONTROLLER_START_MESSAGE;
      },
      [],
    ],
    [
      "a hand-started takeover's session",
      async () => {
        delete process.env.LEGION_CONTROLLER;
        delete process.env.LEGION_ROLE;
      },
      [],
    ],
  ] as const) {
    // If this test fails because it is brittle, delete it.
    test(`${name} marks its startup turn according to its launch form`, async () => {
      const marksAtRequest: { path: string; mark: EnvoyPluginInterface["startupTurn"] }[] = [];
      const controller = await launchedController({
        sessionId: "ses_no_pending_mark",
        stateFixture: "state-controller-claim.json",
        onRequest: (path) => {
          if (path.startsWith("/legion/v1/claims/")) {
            marksAtRequest.push({ path, mark: envoyPluginInterface().startupTurn });
          }
        },
      });
      await arrange(controller);
      try {
        await controller.handlers.get("session_start")?.(
          {},
          controller.context("ses_no_pending_mark")
        );
      } finally {
        delete process.env.LEGION_BOOT_TOKEN_FILE;
      }

      expect(marksAtRequest).toEqual([...marks]);
      if (marks.length === 0) expect(envoyPluginInterface().startupTurn).toBeUndefined();
    });
  }

  test("a start command whose claim is refused before the send clears the unsent mark", async () => {
    const controller = await launchedController({
      sessionId: "ses_controller_pending_refused",
      register: () => Response.json({ error: "capability revoked" }, { status: 403 }),
    });
    const context = controller.context("ses_controller_pending_refused");
    await controller.handlers.get("session_start")?.({}, context);
    expect(envoyPluginInterface().startupTurn).toEqual({
      session: "ses_controller_pending_refused",
      sentAt: undefined,
    });

    const { value: notices } = await loggedErrors(() => runStartCommand(controller, context));

    expect(notices).toEqual([
      claimRefused("POST /legion/v1/claims/register failed with 403: capability revoked"),
    ]);
    expect(controller.sentUserMessages).toEqual([]);
    expect(envoyPluginInterface().startupTurn).toBeUndefined();
  });

  test("a controller the daemon launched registers with its boot token, then reports ready once it holds the role", async () => {
    const markAtReady: EnvoyPluginInterface["startupTurn"][] = [];
    const controller = await launchedController({
      sessionId: "ses_controller_pod",
      stateFixture: "state-controller-claim.json",
      onRequest: (path) => {
        if (path === "/legion/v1/claims/ready")
          markAtReady.push(envoyPluginInterface().startupTurn);
      },
    });
    const bootFile = path.join(controller.secretsDir, "LEGION_BOOT_TOKEN");
    await writeFile(bootFile, `${LAUNCH_BOOT_TOKEN}\n`, { mode: 0o600 });
    delete process.env.LEGION_CONTROLLER_SECRET_FILE;
    delete process.env.LEGION_CONTROLLER_START_MESSAGE;
    process.env.LEGION_BOOT_TOKEN_FILE = bootFile;
    const readyAt = Date.UTC(2026, 10, 14, 9, 30);
    setSystemTime(new Date(readyAt));
    let commandNotices: CommandNotice[];
    try {
      await controller.handlers.get("session_start")?.(
        {},
        controller.context("ses_controller_pod")
      );
      commandNotices = await runStartCommand(controller, controller.context("ses_controller_pod"));
    } finally {
      setSystemTime();
      delete process.env.LEGION_BOOT_TOKEN_FILE;
    }
    expect(daemonRequests(controller.requests)).toEqual([
      {
        path: "/legion/v1/claims/register",
        body: {
          bootToken: LAUNCH_BOOT_TOKEN,
          sessionId: "ses_controller_pod",
          ompSessionFile: "/tmp/ses_controller_pod.jsonl",
          agentId: "ses_controller_pod",
          pluginContract: PLUGIN_CONTRACT,
        },
      },
      {
        path: "/legion/v1/claims/ready",
        body: {
          claimToken: controller.token,
          sessionId: "ses_controller_pod",
          secret: controller.registration.secret,
          generation: controller.registration.generation,
        },
      },
    ]);
    const paths = controller.requests.map((request) => request.path);
    expect(paths.indexOf("/v1/roles/set")).toBeLessThan(paths.indexOf("/legion/v1/claims/ready"));
    expect(controller.sentUserMessages).toEqual([]);
    expect(markAtReady).toEqual([{ session: "ses_controller_pod", sentAt: readyAt }]);
    expect(commandNotices).toEqual([NOTHING_TO_DO]);
    expect(controller.sentUserMessages).toEqual([]);
    expect(controller.exits).toEqual([]);
  });

  test("a daemon-launched controller whose registration is refused exits", async () => {
    const controller = await launchedController({
      sessionId: "ses_controller_pod",
      register: () => Response.json({ error: "invalid boot token" }, { status: 403 }),
    });
    const staleBootToken = fixtureSecret("boot");
    const bootFile = path.join(controller.secretsDir, "LEGION_BOOT_TOKEN");
    await writeFile(bootFile, `${staleBootToken}\n`, { mode: 0o600 });
    delete process.env.LEGION_CONTROLLER_SECRET_FILE;
    process.env.LEGION_BOOT_TOKEN_FILE = bootFile;
    try {
      await controller.handlers.get("session_start")?.(
        {},
        controller.context("ses_controller_pod")
      );
    } catch {
    } finally {
      delete process.env.LEGION_BOOT_TOKEN_FILE;
    }
    expect(controller.exits).toEqual([1]);
    expect(controller.requests.map((request) => request.path)).not.toContain(
      "/legion/v1/claims/ready"
    );
  });

  const claimWaitsLogged = (warnings: readonly LoggedWarning[]): number[] =>
    warnings.flatMap((warning) => {
      const wait = /claiming it again in (\d+) ms/.exec(warning.message)?.[1];
      return wait === undefined ? [] : [Number(wait)];
    });
  const BUSY_CLAIM_TRANSPORT_WAITS_MS = (LISTENER_CALL_ATTEMPTS - 1) * LISTENER_CALL_RETRY_DELAY_MS;

  // If this test fails because it is brittle, delete it.
  test("a daemon-launched controller whose role claim is answered 503 logs each wait and shows it is waiting, then claims and reports ready", async () => {
    let claims = 0;
    const controller = await launchedController({
      sessionId: "ses_controller_busy",
      stateFixture: "state-controller-claim.json",
      roleClaim: () =>
        ++claims <= LISTENER_CALL_ATTEMPTS
          ? Response.json(
              { error: "envoy: the takeover record of the claim did not store" },
              { status: 503 }
            )
          : undefined,
    });
    const bootFile = path.join(controller.secretsDir, "LEGION_BOOT_TOKEN");
    await writeFile(bootFile, `${LAUNCH_BOOT_TOKEN}\n`, { mode: 0o600 });
    delete process.env.LEGION_CONTROLLER_SECRET_FILE;
    delete process.env.LEGION_CONTROLLER_START_MESSAGE;
    process.env.LEGION_BOOT_TOKEN_FILE = bootFile;
    let warnings: LoggedWarning[];
    let elapsedMs: number;
    try {
      ({
        value: { elapsedMs },
        warnings,
      } = await loggedWarnings(() =>
        onFakeClock("the controller's session_start to claim its role", async () => {
          await controller.handlers.get("session_start")?.(
            {},
            controller.context("ses_controller_busy")
          );
        })
      ));
    } finally {
      delete process.env.LEGION_BOOT_TOKEN_FILE;
    }
    expect(claimWaitsLogged(warnings)).toEqual([1_000]);
    expect(elapsedMs).toBeGreaterThanOrEqual(BUSY_CLAIM_TRANSPORT_WAITS_MS + 1_000);
    expect(claims).toBe(LISTENER_CALL_ATTEMPTS + 1);
    const waits = warnings.filter((warning) => warning.message.includes("was answered 503"));
    expect(waits).toHaveLength(1);
    expect(waits[0]?.message).toContain(
      `claim of Envoy role ${controller.token} was answered 503 at attempt 1; claiming it again in`
    );
    expect(waits[0]?.message).toContain("the takeover record of the claim did not store");
    const shown = widgetCalls.filter((call) => call.key === "legion-controller-claim");
    expect(shown.map((call) => call.lines?.length ?? 0)).toEqual([1, 0]);
    expect(shown[0]?.lines?.[0]).toStartWith(
      `legion: this controller holds no Envoy role yet: claim of Envoy role ${controller.token} was answered 503 at attempt 1`
    );
    expect(shown[1]?.lines).toBeUndefined();
    expect(controller.sentUserMessages).toEqual([]);
    expect(controller.exits).toEqual([]);
    expect(controller.requests.map((request) => request.path)).toContain("/legion/v1/claims/ready");
  });

  const handoverText =
    "the claim landed, but the handover record of the session it replaces did not store, so claim again";
  const holdsRole =
    "legion: this controller holds its Envoy role; the handover of the session it replaces is not recorded yet, so it claims again: ";
  const holdsNone = "legion: this controller holds no Envoy role yet: ";
  for (const [label, sessionId, body, waiting] of [
    [
      "the handover 503",
      "ses_controller_handover_coded",
      { error: handoverText, code: "handover_unrecorded" },
      holdsRole,
    ],
    [
      "a claim 503 that wrote nothing",
      "ses_controller_wrote_nothing",
      { error: "envoy: the takeover record of the claim did not store" },
      holdsNone,
    ],
  ] as const) {
    test(`a daemon-launched controller whose role claim meets ${label} shows what it holds while it claims again`, async () => {
      let claims = 0;
      const controller = await launchedController({
        sessionId,
        stateFixture: "state-controller-claim.json",
        roleClaim: () =>
          ++claims <= LISTENER_CALL_ATTEMPTS
            ? Response.json(body, { status: 503, headers: { "Retry-After": "1" } })
            : undefined,
      });
      const bootFile = path.join(controller.secretsDir, "LEGION_BOOT_TOKEN");
      await writeFile(bootFile, `${LAUNCH_BOOT_TOKEN}\n`, { mode: 0o600 });
      delete process.env.LEGION_CONTROLLER_SECRET_FILE;
      delete process.env.LEGION_CONTROLLER_START_MESSAGE;
      process.env.LEGION_BOOT_TOKEN_FILE = bootFile;
      let elapsedMs: number;
      let warnings: LoggedWarning[];
      try {
        ({
          value: { elapsedMs },
          warnings,
        } = await loggedWarnings(() =>
          onFakeClock("the controller's session_start to claim its role", async () => {
            await controller.handlers.get("session_start")?.({}, controller.context(sessionId));
          })
        ));
      } finally {
        delete process.env.LEGION_BOOT_TOKEN_FILE;
      }
      expect(claimWaitsLogged(warnings)).toEqual([1_000]);
      expect(elapsedMs).toBeGreaterThanOrEqual(BUSY_CLAIM_TRANSPORT_WAITS_MS + 1_000);
      expect(claims).toBe(LISTENER_CALL_ATTEMPTS + 1);
      const shown = widgetCalls.filter((call) => call.key === "legion-controller-claim");
      expect(shown.map((call) => call.lines?.length ?? 0)).toEqual([1, 0]);
      expect(shown[0]?.lines?.[0]).toStartWith(
        `${waiting}claim of Envoy role ${controller.token} was answered 503 at attempt 1`
      );
      expect(shown[0]?.lines?.[0]).toContain(body.error);
      expect(controller.exits).toEqual([]);
      expect(controller.requests.map((request) => request.path)).toContain(
        "/legion/v1/claims/ready"
      );
    });
  }

  test("a daemon-launched controller whose session changed is refused at registration (409), exits, and claims no role for the new session", async () => {
    let switched = false;
    let roleClaimsAfterSwitch = 0;
    const controller = await launchedController({
      sessionId: "ses_controller_switched",
      stateFixture: "state-controller-claim.json",
      register: (body) =>
        body.sessionId === "ses_controller_switched"
          ? undefined
          : Response.json(
              { error: "Worker respawn must resume the same agent session" },
              { status: 409 }
            ),
      roleClaim: () => {
        if (switched) roleClaimsAfterSwitch += 1;
        return undefined;
      },
    });
    const bootFile = path.join(controller.secretsDir, "LEGION_BOOT_TOKEN");
    await writeFile(bootFile, `${LAUNCH_BOOT_TOKEN}\n`, { mode: 0o600 });
    delete process.env.LEGION_CONTROLLER_SECRET_FILE;
    delete process.env.LEGION_CONTROLLER_START_MESSAGE;
    process.env.LEGION_BOOT_TOKEN_FILE = bootFile;
    try {
      await controller.handlers.get("session_start")?.(
        {},
        controller.context("ses_controller_switched")
      );
      expect(controller.exits).toEqual([]);
      switched = true;
      await loggedErrors(async () => {
        await controller.handlers.get("session_switch")?.(
          { reason: "new" },
          controller.context("ses_controller_switched_new")
        );
      });
    } finally {
      delete process.env.LEGION_BOOT_TOKEN_FILE;
    }
    const refused = controller.requests.filter(
      (request) =>
        request.path === "/legion/v1/claims/register" &&
        (request.body as { sessionId?: string } | undefined)?.sessionId ===
          "ses_controller_switched_new"
    );
    expect(refused).toHaveLength(1);
    expect(controller.exits).toEqual([1]);
    expect(roleClaimsAfterSwitch).toBe(0);
    expect(controller.holder()).toBe("ses_controller_switched");
  });

  // If this test fails because it is brittle, delete it.
  test("/legion-claim-controller typed in a daemon-launched controller whose claim the listener keeps answering 503 fails on screen after its counted tries, and the process stays", async () => {
    let busy = false;
    let claims = 0;
    const controller = await launchedController({
      sessionId: "ses_controller_typed_busy",
      stateFixture: "state-controller-claim.json",
      roleClaim: () => {
        if (!busy) return undefined;
        claims += 1;
        return Response.json(
          { error: "envoy: the takeover record of the claim did not store" },
          { status: 503 }
        );
      },
    });
    const bootFile = path.join(controller.secretsDir, "LEGION_BOOT_TOKEN");
    await writeFile(bootFile, `${LAUNCH_BOOT_TOKEN}\n`, { mode: 0o600 });
    delete process.env.LEGION_CONTROLLER_SECRET_FILE;
    delete process.env.LEGION_CONTROLLER_START_MESSAGE;
    process.env.LEGION_BOOT_TOKEN_FILE = bootFile;
    const notices: CommandNotice[] = [];
    let failure: unknown;
    try {
      await controller.handlers.get("session_start")?.(
        {},
        controller.context("ses_controller_typed_busy")
      );
      busy = true;
      const claimCommand = controller.commands.find(
        (command) => command.name === "legion-claim-controller"
      );
      if (claimCommand === undefined) {
        throw new Error("controller claim command was not registered");
      }
      const typed: SessionContext = {
        ...controller.context("ses_controller_typed_busy"),
        ui: {
          notify: (message, level) => notices.push({ message, level }),
          setWidget: recordWidget,
        },
      };
      await loggedWarnings(async () => {
        jest.useFakeTimers();
        try {
          let ended = false;
          void claimCommand.handler("", commandContext(typed)).then(
            () => {
              ended = true;
            },
            (error: unknown) => {
              failure = error;
              ended = true;
            }
          );
          await turnsUntil("the typed claim to give up after its counted tries", () => ended, {
            each: () => jest.advanceTimersByTime(1),
            state: () => `${claims} role claims answered 503, ${notices.length} notices`,
          });
        } finally {
          jest.useRealTimers();
        }
      });
    } finally {
      delete process.env.LEGION_BOOT_TOKEN_FILE;
    }
    expect(failure).toBeInstanceOf(Error);
    expect((failure as Error).name).toBe("EnvoyApiError");
    expect(claims).toBe(LISTENER_CALL_ATTEMPTS + 4);
    const waits = notices.filter((notice) => notice.message.includes("was answered 503"));
    expect(waits.map((notice) => notice.message.match(/at attempt (\d+)/)?.[1])).toEqual([
      "1",
      "2",
      "3",
      "4",
    ]);
    expect(controller.exits).toEqual([]);
    const shown = widgetCalls.filter((call) => call.key === "legion-controller-claim");
    expect(shown.some((call) => call.lines?.[0]?.includes("at attempt 4") === true)).toBe(true);
    expect(shown.at(-1)?.lines).toBeUndefined();
  });

  // If this test fails because it is brittle, delete it.
  test("/legion-claim-controller whose claim stands while its handover is never recorded fails saying it holds the role and only the handover is missing", async () => {
    const { CONTROLLER_CLAIM_BUSY_ATTEMPTS } = await import("../src/controller-session");
    let busy = false;
    let claims = 0;
    const controller = await launchedController({
      sessionId: "ses_controller_typed_handover",
      stateFixture: "state-controller-claim.json",
      roleClaim: () => {
        if (!busy) return undefined;
        claims += 1;
        return Response.json(
          { error: handoverText, code: "handover_unrecorded" },
          { status: 503, headers: { "Retry-After": "1" } }
        );
      },
    });
    const bootFile = path.join(controller.secretsDir, "LEGION_BOOT_TOKEN");
    await writeFile(bootFile, `${LAUNCH_BOOT_TOKEN}\n`, { mode: 0o600 });
    delete process.env.LEGION_CONTROLLER_SECRET_FILE;
    delete process.env.LEGION_CONTROLLER_START_MESSAGE;
    process.env.LEGION_BOOT_TOKEN_FILE = bootFile;
    let failure: unknown;
    let elapsedMs = 0;
    let warnings: LoggedWarning[] = [];
    try {
      await controller.handlers.get("session_start")?.(
        {},
        controller.context("ses_controller_typed_handover")
      );
      busy = true;
      const claimCommand = controller.commands.find(
        (command) => command.name === "legion-claim-controller"
      );
      if (claimCommand === undefined) {
        throw new Error("controller claim command was not registered");
      }
      const typed: SessionContext = {
        ...controller.context("ses_controller_typed_handover"),
        ui: { notify: () => undefined, setWidget: recordWidget },
      };
      ({
        value: { elapsedMs },
        warnings,
      } = await loggedWarnings(() =>
        onFakeClock("the typed claim to give up after its counted tries", async () => {
          failure = await claimCommand.handler("", commandContext(typed)).then(
            () => undefined,
            (error: unknown) => error
          );
        })
      ));
    } finally {
      delete process.env.LEGION_BOOT_TOKEN_FILE;
    }
    expect(claimWaitsLogged(warnings)).toEqual([1_000, 2_000, 4_000, 8_000]);
    expect(elapsedMs).toBeGreaterThanOrEqual(
      1_000 + 2_000 + 4_000 + 8_000 + BUSY_CLAIM_TRANSPORT_WAITS_MS
    );
    expect(claims).toBe(LISTENER_CALL_ATTEMPTS + CONTROLLER_CLAIM_BUSY_ATTEMPTS - 1);
    expect(failure).toBeInstanceOf(Error);
    expect((failure as Error).message).toBe(
      `this controller holds its Envoy role ${controller.token}; only the handover of the session it replaces is missing, still not recorded after ${CONTROLLER_CLAIM_BUSY_ATTEMPTS} claims: ${handoverText}`
    );
    expect(controller.exits).toEqual([]);
    const shown = widgetCalls.filter((call) => call.key === "legion-controller-claim");
    expect(shown.some((call) => call.lines?.[0]?.startsWith(holdsRole) === true)).toBe(true);
    expect(shown.some((call) => call.lines?.[0]?.startsWith(holdsNone) === true)).toBe(false);
    expect(shown.at(-1)?.lines).toBeUndefined();
  });

  test("an operator controller's re-claim that lands after a 503 shows none of its waits once it landed", async () => {
    let busy = false;
    let claims = 0;
    const controller = await launchedController({
      sessionId: "ses_controller_reclaim_lands",
      freesRole: true,
      roleClaim: () => {
        if (!busy || ++claims > LISTENER_CALL_ATTEMPTS) return undefined;
        return Response.json(
          { error: "envoy: the takeover record of the claim did not store" },
          { status: 503 }
        );
      },
    });
    await startOperatorController(controller, controller.context("ses_controller_reclaim_lands"));
    busy = true;
    const notices: CommandNotice[] = [];
    const fresh: SessionContext = {
      ...controller.context("ses_controller_reclaim_lands_new", "/tmp/reclaim-lands-new.jsonl"),
      ui: { notify: (message, level) => notices.push({ message, level }), setWidget: recordWidget },
    };
    const {
      value: { elapsedMs },
      warnings,
    } = await loggedWarnings(() =>
      onFakeClock("the session change's re-claim to land", async () => {
        await controller.handlers.get("session_switch")?.({ reason: "new" }, fresh);
      })
    );
    expect(claimWaitsLogged(warnings)).toEqual([1_000]);
    expect(elapsedMs).toBeGreaterThanOrEqual(BUSY_CLAIM_TRANSPORT_WAITS_MS + 1_000);
    expect(claims).toBe(LISTENER_CALL_ATTEMPTS + 1);
    expect(controller.holder()).toBe("ses_controller_reclaim_lands_new");
    expect(notices.filter((notice) => notice.message.includes("was answered 503"))).toEqual([]);
    const shown = widgetCalls.filter((call) => call.key === "legion-controller-claim");
    expect(shown.some((call) => call.lines?.[0]?.includes("at attempt 1") === true)).toBe(true);
    expect((shown.at(-1)?.lines ?? []).filter((line) => line.includes("was answered 503"))).toEqual(
      []
    );
  });

  test("/legion-claim-controller typed in a daemon-launched controller whose controller-topic subscription is answered 503 after the role landed exits", async () => {
    let typed = false;
    let landed = false;
    const controller = await launchedController({
      sessionId: "ses_controller_typed_topic",
      stateFixture: "state-controller-claim.json",
      roleClaim: () => {
        if (typed) landed = true;
        return undefined;
      },
      answer: (path) =>
        landed && path === "/v1/interests/subscribe"
          ? Response.json({ error: "envoy: session registry unavailable" }, { status: 503 })
          : undefined,
    });
    const bootFile = path.join(controller.secretsDir, "LEGION_BOOT_TOKEN");
    await writeFile(bootFile, `${LAUNCH_BOOT_TOKEN}\n`, { mode: 0o600 });
    delete process.env.LEGION_CONTROLLER_SECRET_FILE;
    delete process.env.LEGION_CONTROLLER_START_MESSAGE;
    process.env.LEGION_BOOT_TOKEN_FILE = bootFile;
    try {
      await controller.handlers.get("session_start")?.(
        {},
        controller.context("ses_controller_typed_topic")
      );
      typed = true;
      const claimCommand = controller.commands.find(
        (command) => command.name === "legion-claim-controller"
      );
      if (claimCommand === undefined)
        throw new Error("controller claim command was not registered");
      await loggedErrors(async () => {
        await claimCommand
          .handler("", commandContext(controller.context("ses_controller_typed_topic")))
          .catch(() => undefined);
      });
    } finally {
      delete process.env.LEGION_BOOT_TOKEN_FILE;
    }
    expect(landed).toBe(true);
    expect(controller.exits).toEqual([1]);
  });

  test("a typed controller claim that waited, landed and then failed at its controller topic leaves no waiting line", async () => {
    let typed = false;
    let claims = 0;
    let landed = false;
    const controller = await launchedController({
      sessionId: "ses_controller_landed_failed",
      roleClaim: () => {
        if (!typed) return undefined;
        if (++claims <= LISTENER_CALL_ATTEMPTS) {
          return Response.json(
            { error: "envoy: the takeover record of the claim did not store" },
            { status: 503 }
          );
        }
        landed = true;
        return undefined;
      },
      answer: (path) =>
        landed && path === "/v1/interests/subscribe"
          ? Response.json({ error: "envoy: session registry unavailable" }, { status: 503 })
          : undefined,
    });
    await startOperatorController(controller, controller.context("ses_controller_landed_failed"));
    typed = true;
    const claimCommand = controller.commands.find(
      (command) => command.name === "legion-claim-controller"
    );
    if (claimCommand === undefined) throw new Error("controller claim command was not registered");
    let failure: unknown;
    const {
      value: { elapsedMs },
      warnings,
    } = await loggedWarnings(() =>
      onFakeClock("the typed claim to fail at its controller topic", async () => {
        failure = await claimCommand
          .handler("", commandContext(controller.context("ses_controller_landed_failed")))
          .then(
            () => undefined,
            (error: unknown) => error
          );
      })
    );
    expect(claimWaitsLogged(warnings)).toEqual([1_000]);
    expect(elapsedMs).toBeGreaterThanOrEqual(2 * BUSY_CLAIM_TRANSPORT_WAITS_MS + 1_000);
    expect(landed).toBe(true);
    expect(failure).toBeInstanceOf(Error);
    const shown = widgetCalls.filter((call) => call.key === "legion-controller-claim");
    expect(shown.some((call) => call.lines?.[0]?.includes("at attempt 1") === true)).toBe(true);
    expect(shown.at(-1)?.lines).toBeUndefined();
  });

  test("claims with the capability LEGION_CONTROLLER_SECRET_FILE names over LEGION_CONTROLLER_SECRET, and /legion-claim-controller moves the role to a hand-started session", async () => {
    const controller = await launchedController({ sessionId: "ses_controller_pane" });
    process.env.LEGION_CONTROLLER_SECRET = "decoy";
    await startOperatorController(controller, controller.context("ses_controller_pane"));
    delete process.env.LEGION_CONTROLLER;
    delete process.env.LEGION_ROLE;
    const claimCommand = controller.commands.find(
      (command) => command.name === "legion-claim-controller"
    );
    if (claimCommand === undefined) throw new Error("controller claim command was not registered");
    await claimCommand.handler("", commandContext(controller.context("ses_controller_takeover")));

    expect(
      controller.requests
        .filter((request) => request.path === "/legion/v1/claims/register")
        .map((request) => request.body)
    ).toEqual([
      expect.objectContaining({
        bootToken: CONTROLLER_SECRET,
        sessionId: "ses_controller_pane",
      }),
      expect.objectContaining({
        bootToken: CONTROLLER_SECRET,
        sessionId: "ses_controller_takeover",
      }),
    ]);
    expect(controller.holder()).toBe("ses_controller_takeover");
  });

  // If this test fails because it is brittle, delete it.
  test("replace_pod reports the daemon's refusal to mint a controller grant", async () => {
    const controller = await launchedController({
      sessionId: "ses_controller_refused",
      grant: () => Response.json({ error: "Invalid controller capability" }, { status: 403 }),
    });
    const context = controller.context("ses_controller_refused");
    await startOperatorController(controller, context);
    const legion = controller.tools.find((tool) => tool.name === "legion");

    await expect(
      legion?.execute(
        "controller-refused",
        { op: "replace_pod", issue: "REPO-42" },
        undefined,
        undefined,
        context
      )
    ).resolves.toMatchObject({
      isError: true,
      content: [
        {
          type: "text",
          text: "POST /legion/v1/grants failed with 403: Invalid controller capability",
        },
      ],
    });
    expect(controller.requests.map((request) => request.path)).not.toContain(
      "/legion/v1/issues/pod-update"
    );
  });

  // If this test fails because it is brittle, delete it.
  test("a tree navigation that changes nothing and a task subagent's switch claim nothing; a tree navigation after the transcript moved under the same id claims again with the moved file", async () => {
    const controller = await launchedController({ sessionId: "ses_pane_first" });
    await startOperatorController(
      controller,
      controller.context("ses_pane_first", "/tmp/first.jsonl")
    );
    const registrations = () =>
      controller.requests.filter((request) => request.path === "/legion/v1/claims/register");

    await controller.handlers.get("session_tree")?.(
      { newLeafId: "leaf" },
      controller.context("ses_pane_first", "/tmp/first.jsonl")
    );
    const { childFile } = await createSubagentTranscriptPaths();
    const subagent = await createPi();
    legionExtension(subagent.pi);
    await subagent.handlers.get("session_switch")?.(
      { reason: "new" },
      sessionContext("ses_subagent", childFile)
    );
    expect(subagent.title.set).toEqual([]);
    expect(registrations()).toEqual([
      expect.objectContaining({
        body: expect.objectContaining({ ompSessionFile: "/tmp/first.jsonl" }),
      }),
    ]);
    expect(controller.holder()).toBe("ses_pane_first");

    await controller.handlers.get("session_tree")?.(
      { newLeafId: "leaf-2" },
      controller.context("ses_pane_first", "/tmp/elsewhere/first.jsonl")
    );
    expect(registrations()).toEqual([
      expect.objectContaining({
        body: expect.objectContaining({ ompSessionFile: "/tmp/first.jsonl" }),
      }),
      expect.objectContaining({
        body: expect.objectContaining({ ompSessionFile: "/tmp/elsewhere/first.jsonl" }),
      }),
    ]);
  });

  for (const order of ["envoy.ts", "legion.ts"] as const) {
    test(`after /new in a pane that ran a task subagent, the heartbeat re-asserts the controller for the pane's new session when ${order} handles the switch first`, async () => {
      const controller = await launchedController({ sessionId: "ses_pane_first", order });
      const paneTicks: (() => void)[] = [];
      const pane = controllerPane(paneTicks);
      await startOperatorController(controller, pane.context);
      expect(controller.holder()).toBe("ses_pane_first");

      const { childFile } = await createSubagentTranscriptPaths();
      const subagent = await createPi();
      legionExtension(subagent.pi);
      const subagentTicks: (() => void)[] = [];
      await subagent.handlers.get("session_start")?.(
        {},
        {
          ...sessionContext("ses_subagent", childFile),
          setInterval: (callback) => subagentTicks.push(callback),
        }
      );

      pane.switchTo("ses_pane_second", "/tmp/second.jsonl");
      await controller.handlers.get("session_switch")?.({ reason: "new" }, pane.context);
      expect(controller.holder()).toBe("ses_pane_second");

      expect(subagentTicks).toHaveLength(0);

      controller.listener.lost = true;
      const reasserted = controller.nextSoftClaim();
      tickAll(paneTicks);
      await settled("the listener to grant the pane's next soft claim", reasserted);
      const softClaims = controller.requests.filter(
        (request) =>
          request.path === "/v1/roles/set" &&
          typeof request.body === "object" &&
          request.body !== null &&
          "soft" in request.body
      );
      expect(softClaims.at(-1)).toEqual({
        path: "/v1/roles/set",
        body: {
          session_id: "ses_pane_second",
          role: controller.token,
          soft: true,
          client_instance_id: registeredClientInstance(controller.requests, "ses_pane_second"),
        },
      });
      expect(softClaims.map((request) => JSON.stringify(request.body))).not.toContainEqual(
        expect.stringContaining('"session_id":"ses_subagent"')
      );
      expect(controller.holder()).toBe("ses_pane_second");
    });
  }

  test("the controller reads state without a grant and requests pod replacement with a grant minted from its registration secret", async () => {
    const controller = await launchedController({ sessionId: "ses_controller_tool" });
    const context = controller.context("ses_controller_tool");
    expect(controller.tools.map((tool) => tool.name)).not.toContain("legion");

    await controller.handlers.get("session_start")?.({}, context);
    const legion = controller.tools.find((tool) => tool.name === "legion");
    if (legion === undefined) throw new Error("the controller's legion tool was not registered");
    await expect(
      legion.execute("controller-early", { op: "read_state" }, undefined, undefined, context)
    ).resolves.toMatchObject({
      isError: true,
      content: [
        { type: "text", text: "legion is available only to this session's registered claim" },
      ],
    });
    expect(await runStartCommand(controller, context)).toEqual([]);
    const requestsAfterClaim = controller.requests.length;

    await expect(
      legion.execute("controller-state", { op: "read_state" }, undefined, undefined, context)
    ).resolves.toMatchObject({
      content: [
        {
          type: "text",
          text: expect.stringMatching(/project OMP[\s\S]*\nissues [0-9]+\n/),
        },
      ],
    });
    const requestsBeforeReplacement = controller.requests.length;
    await expect(
      legion.execute(
        "controller-replace-no-issue",
        { op: "replace_pod" },
        undefined,
        undefined,
        context
      )
    ).resolves.toEqual({
      content: [{ type: "text", text: "replace_pod requires issue" }],
      details: {},
      isError: true,
    });
    expect(daemonRequests(controller.requests.slice(requestsBeforeReplacement))).toEqual([]);
    await expect(
      legion.execute(
        "controller-replace-pod",
        { op: "replace_pod", issue: "REPO-42" },
        undefined,
        undefined,
        context
      )
    ).resolves.toEqual({
      content: [{ type: "text", text: JSON.stringify(CONTROLLER_POD_UPDATE) }],
      details: CONTROLLER_POD_UPDATE,
    });
    expect(daemonRequests(controller.requests.slice(requestsAfterClaim))).toEqual([
      { path: "/legion/v1/state", body: undefined },
      {
        path: "/legion/v1/grants",
        body: { sessionId: "ses_controller_tool", secret: controller.registration.secret },
      },
      {
        path: "/legion/v1/issues/pod-update",
        body: { grantId: "controller-grant-1", issue: "REPO-42" },
      },
    ]);
    await expect(
      legion.execute(
        "controller-record",
        { op: "read_record", issue: "REPO-42" },
        undefined,
        undefined,
        context
      )
    ).resolves.toMatchObject({
      isError: true,
      content: [{ type: "text", text: "read_record is not available to a controller session" }],
    });
  });

  test("subscribes to its project's controller topic: it follows it and registers it with the listener", async () => {
    const topic = "notifications.legion.omp.controller";
    const controller = await launchedController({ sessionId: "ses_controller_notices" });
    const context = controller.context("ses_controller_notices");
    await startOperatorController(controller, context);

    expect(await followedTopics(controller, context)).toContain(topic);
    expect(registeredTopics(controller.requests, "ses_controller_notices")).toContain(topic);
  });

  test("closes its controller-topic subscription once a later controller takes the role: it unregisters the topic, and the later controller keeps its own", async () => {
    const topic = "notifications.legion.omp.controller";
    const first = await launchedController({ sessionId: "ses_controller_first" });
    const ticks: (() => void)[] = [];
    const refused = Promise.withResolvers<void>();
    const firstContext = first.context("ses_controller_first");
    await startOperatorController(first, {
      ...firstContext,
      setInterval: (callback) => ticks.push(callback),
      ui: {
        notify: (message) => {
          if (message.includes("this session no longer holds it")) refused.resolve();
        },
      },
    });
    expect(await followedTopics(first, firstContext)).toContain(topic);
    envoyPluginInterface().bootstrappedSession.file = undefined;
    const second = await createPi();
    legionExtension(second.pi);
    const secondContext = first.context("ses_controller_second");
    await startOperatorController(second, secondContext);

    tickAll(ticks);
    await settled("the notice that this session no longer holds the role", refused.promise);

    expect(unregisteredTopics(first.requests, "ses_controller_first")).toEqual([[topic]]);
    expect(await followedTopics(first, firstContext)).not.toContain(topic);
    expect(registeredTopics(first.requests, "ses_controller_second")).toContain(topic);
    expect(await followedTopics(second, secondContext)).toContain(topic);
    expect(unregisteredTopics(first.requests, "ses_controller_second")).toEqual([]);
  });

  test("a replaced controller that is resumed takes no controller wakes", async () => {
    const topic = "notifications.legion.omp.controller";
    let replaced = false;
    const first = await launchedController({
      sessionId: "ses_controller_first",
      register: (body) =>
        replaced && body.sessionId === "ses_controller_first"
          ? Response.json({ error: "Invalid boot token" }, { status: 403 })
          : undefined,
    });
    await startOperatorController(first, first.context("ses_controller_first"));
    envoyPluginInterface().bootstrappedSession.file = undefined;
    const second = await createPi();
    legionExtension(second.pi);
    await startOperatorController(second, first.context("ses_controller_second"));
    replaced = true;

    envoyPluginInterface().bootstrappedSession.file = undefined;
    const requestsBeforeResume = first.requests.length;
    const resumed = await createPi();
    legionExtension(resumed.pi);
    const context = first.context("ses_controller_first");
    const { notices } = await startRefusedController(resumed, {
      ...context,
      sessionManager: {
        ...context.sessionManager,
        getBranch: () => [
          { type: "custom", customType: "envoy-role-claim", data: { role: first.token } },
        ],
      },
    });
    expect(notices).toEqual([
      claimRefused("POST /legion/v1/claims/register failed with 403: Invalid boot token"),
    ]);

    expect(
      first.requests.filter(
        (request) =>
          request.path === "/v1/roles/set" &&
          JSON.stringify(request.body) ===
            JSON.stringify({
              session_id: "ses_controller_first",
              role: first.token,
              soft: true,
              client_instance_id: registeredClientInstance(first.requests, "ses_controller_first"),
            })
      )
    ).toHaveLength(1);
    const resumedRegistration = registeredTopics(
      first.requests.slice(requestsBeforeResume),
      "ses_controller_first"
    );
    expect(resumedRegistration).toContain("notifications.agent.ses_controller_first");
    expect(resumedRegistration).not.toContain(topic);
  });

  describe("watched workflows", () => {
    const lane = "notifications.legion.omp.controller";
    const scheduled = githubDefaultBranchWorkflowSubject(
      "acme",
      "widgets",
      "nightly.yaml",
      "completed",
      "schedule"
    );
    const dispatched = githubDefaultBranchWorkflowSubject(
      "acme",
      "widgets",
      "nightly.yaml",
      "completed",
      "workflow_dispatch"
    );
    const watchedAmong = (topics: readonly string[]) =>
      topics.filter((topic) => isGithubDefaultBranchWorkflowSubject(topic));

    test("watched workflows: a resumed controller drops legacy watched topics before it claims, even while the edge cannot read their repositories", async () => {
      const sessionId = "ses_controller_watched_resume";
      let resumed = false;
      let withheldAfterResume = 0;
      const controller = await daemonController(sessionId, {
        answer: (route, body) => {
          if (!resumed || route !== "/v1/interests/subscribe") return undefined;
          const topics = Array.isArray(body?.topics) ? body.topics : [];
          if (!topics.includes(scheduled) && !topics.includes(dispatched)) return undefined;
          withheldAfterResume += 1;
          return Response.json(
            {
              error: "the project's repositories could not be read",
              reason: "repositories_unknown",
            },
            { status: 503 }
          );
        },
      });
      await fetch("http://envoy.test/v1/interests/subscribe", {
        method: "POST",
        body: JSON.stringify({ session_id: sessionId, topics: [scheduled, dispatched] }),
      });
      resumed = true;
      const requestsBefore = controller.requests.length;
      const context = controller.context(sessionId);
      const resumedContext: SessionContext = {
        ...context,
        sessionManager: {
          ...context.sessionManager,
          getBranch: () => [
            { type: "custom", customType: "envoy-role-claim", data: { role: controller.token } },
          ],
        },
      };
      await controller.handlers.get("session_start")?.({}, resumedContext);

      const resumedRequests = controller.requests.slice(requestsBefore);
      const removal = resumedRequests.findIndex(
        (request) => request.path === "/v1/interests/unsubscribe"
      );
      expect(removal).toBeGreaterThanOrEqual(0);
      expect(
        resumedRequests.findIndex((request) => request.path === "/v1/roles/set")
      ).toBeGreaterThan(removal);
      expect(unregisteredTopics(resumedRequests, sessionId)).toEqual([[scheduled, dispatched]]);
      expect(withheldAfterResume).toBe(0);
      expect(controller.exits).toEqual([]);
      expect(controller.holder()).toBe(sessionId);
      const held = registeredTopics(resumedRequests, sessionId);
      expect(held).toContain(lane);
      expect(watchedAmong(held)).toEqual([]);
      const followed = await followedTopics(controller, resumedContext);
      expect(followed).toContain(lane);
      expect(watchedAmong(followed)).toEqual([]);
    });
  });

  test("a controller whose role ends while its topic subscription is opening hands the lane back, and no registration after it carries the lane", async () => {
    const topic = "notifications.legion.omp.controller";
    const ticks: (() => void)[] = [];
    const refused = Promise.withResolvers<void>();
    const connectGate = Promise.withResolvers<void>();
    const reconnecting = Promise.withResolvers<void>();
    const first = await launchedController({
      sessionId: "ses_controller_first",
      register: () => {
        const live = natsConnections.find(
          (candidate) => candidate.name === "omp-ses_controller_first"
        );
        if (live !== undefined) live.closed = true;
        natsConnectGates.set("omp-ses_controller_first", () => connectGate.promise);
        reconnecting.resolve();
        return undefined;
      },
    });
    const firstContext = first.context("ses_controller_first");
    const starting = startOperatorController(first, {
      ...firstContext,
      setInterval: (callback) => ticks.push(callback),
      ui: {
        notify: (message) => {
          if (message.includes("this session no longer holds it")) refused.resolve();
        },
      },
    });
    await settled("the registration that gates the redial", reconnecting.promise);
    envoyPluginInterface().bootstrappedSession.file = undefined;
    const second = await createPi();
    legionExtension(second.pi);
    await startOperatorController(second, first.context("ses_controller_second"));
    tickAll(ticks);
    await settled("the notice that this session no longer holds the role", refused.promise);
    connectGate.resolve();
    await starting;
    await new Promise<void>((resolve) => setImmediate(resolve));

    expect(await followedTopics(first, firstContext)).not.toContain(topic);
    expect(unregisteredTopics(first.requests, "ses_controller_first")).toEqual([[topic]]);
    const requestsBefore = first.requests.length;
    tickAll(ticks);
    await new Promise<void>((resolve) => setImmediate(resolve));
    const next = registeredTopics(first.requests.slice(requestsBefore), "ses_controller_first");
    expect(next).toContain("notifications.agent.ses_controller_first");
    expect(next).not.toContain(topic);
  });

  test("a controller whose role ended does not take its lane back when its dropped connection reconnects", async () => {
    const topic = "notifications.legion.omp.controller";
    process.env.ENVOY_RESUBSCRIBE_DELAY_MS = "1";
    try {
      const first = await launchedController({ sessionId: "ses_controller_first" });
      const ticks: (() => void)[] = [];
      const refused = Promise.withResolvers<void>();
      const firstContext = first.context("ses_controller_first");
      await startOperatorController(first, {
        ...firstContext,
        setInterval: (callback) => ticks.push(callback),
        ui: {
          notify: (message) => {
            if (message.includes("this session no longer holds it")) refused.resolve();
          },
        },
      });
      envoyPluginInterface().bootstrappedSession.file = undefined;
      const second = await createPi();
      legionExtension(second.pi);
      await startOperatorController(second, first.context("ses_controller_second"));
      tickAll(ticks);
      await settled("the notice that this session no longer holds the role", refused.promise);
      await new Promise<void>((resolve) => setImmediate(resolve));
      expect(unregisteredTopics(first.requests, "ses_controller_first")).toEqual([[topic]]);
      const requestsAfterEnd = first.requests.length;

      const relaySubject = deliverSubject("ses_controller_first");
      const reopened = Promise.withResolvers<void>();
      natsSubscribeObserver = (subject) => {
        if (subject === relaySubject) reopened.resolve();
      };
      natsConnections.find((candidate) => candidate.name === "omp-ses_controller_first")?.drop();
      await settled("the relay subject to be subscribed again", reopened.promise);
      tickAll(ticks);
      await new Promise<void>((resolve) => setImmediate(resolve));

      const openSubjects = natsConnections
        .filter((candidate) => candidate.name === "omp-ses_controller_first" && !candidate.closed)
        .flatMap((connection) =>
          connection.subjects.filter((subject) => !connection.unsubscribed.includes(subject))
        );
      expect(openSubjects).toContain(relaySubject);
      expect(await followedTopics(first, firstContext)).not.toContain(topic);
      const next = registeredTopics(first.requests.slice(requestsAfterEnd), "ses_controller_first");
      expect(next).toContain("notifications.agent.ses_controller_first");
      expect(next).not.toContain(topic);
    } finally {
      delete process.env.ENVOY_RESUBSCRIBE_DELAY_MS;
    }
  });

  test("a controller whose role ended keeps its lane out of every later retry's registration, and a resume does not get it back", async () => {
    const topic = "notifications.legion.omp.controller";
    process.env.ENVOY_RESUBSCRIBE_DELAY_MS = "1";
    try {
      let replaced = false;
      const first = await launchedController({
        sessionId: "ses_controller_first",
        register: (body) =>
          replaced && body.sessionId === "ses_controller_first"
            ? Response.json({ error: "Invalid boot token" }, { status: 403 })
            : undefined,
      });
      const ticks: (() => void)[] = [];
      const refused = Promise.withResolvers<void>();
      await startOperatorController(first, {
        ...first.context("ses_controller_first"),
        setInterval: (callback) => ticks.push(callback),
        ui: {
          notify: (message) => {
            if (message.includes("this session no longer holds it")) refused.resolve();
          },
        },
      });
      envoyPluginInterface().bootstrappedSession.file = undefined;
      const second = await createPi();
      legionExtension(second.pi);
      await startOperatorController(second, first.context("ses_controller_second"));
      replaced = true;
      tickAll(ticks);
      await settled("the notice that this session no longer holds the role", refused.promise);
      await new Promise<void>((resolve) => setImmediate(resolve));
      expect(unregisteredTopics(first.requests, "ses_controller_first")).toEqual([[topic]]);
      const requestsAfterEnd = first.requests.length;

      const failingConnect = Promise.withResolvers<void>();
      const reconnecting = Promise.withResolvers<void>();
      natsConnectGates.set("omp-ses_controller_first", () => {
        reconnecting.resolve();
        return failingConnect.promise;
      });
      natsConnections.find((candidate) => candidate.name === "omp-ses_controller_first")?.drop();
      await settled("the redial to reach its held connect", reconnecting.promise);
      await refused.promise;
      const relaySubject = deliverSubject("ses_controller_first");
      const reopened = Promise.withResolvers<void>();
      natsSubscribeObserver = (subject) => {
        if (subject === relaySubject) reopened.resolve();
      };
      jest.useFakeTimers();
      natsConnectGates.set("omp-ses_controller_first", async () => undefined);
      failingConnect.reject(new Error("nats: connection refused"));
      let reopenedYet = false;
      void reopened.promise.then(() => {
        reopenedYet = true;
      });
      await turnsUntil("the relay subject subscribed again", () => reopenedYet, {
        each: () => {
          if (jest.getTimerCount() > 0) jest.advanceTimersByTime(60_000);
        },
      });
      jest.useRealTimers();
      await turn();
      tickAll(ticks);
      await turn();

      const openSubjects = natsConnections
        .filter((candidate) => candidate.name === "omp-ses_controller_first" && !candidate.closed)
        .flatMap((connection) =>
          connection.subjects.filter((subject) => !connection.unsubscribed.includes(subject))
        );
      expect(openSubjects).toContain(relaySubject);
      const afterRetries = registeredTopics(
        first.requests.slice(requestsAfterEnd),
        "ses_controller_first"
      );
      expect(afterRetries).toContain("notifications.agent.ses_controller_first");
      expect(afterRetries).not.toContain(topic);

      envoyPluginInterface().bootstrappedSession.file = undefined;
      const requestsBeforeResume = first.requests.length;

      const resumed = await createPi();
      legionExtension(resumed.pi);
      const context = first.context("ses_controller_first");
      const { notices } = await startRefusedController(resumed, {
        ...context,
        sessionManager: {
          ...context.sessionManager,
          getBranch: () => [
            { type: "custom", customType: "envoy-role-claim", data: { role: first.token } },
          ],
        },
      });
      expect(notices).toEqual([
        claimRefused("POST /legion/v1/claims/register failed with 403: Invalid boot token"),
      ]);
      const resumedRegistration = registeredTopics(
        first.requests.slice(requestsBeforeResume),
        "ses_controller_first"
      );
      expect(resumedRegistration).toContain("notifications.agent.ses_controller_first");
      expect(resumedRegistration).not.toContain(topic);
    } finally {
      jest.useRealTimers();
      delete process.env.ENVOY_RESUBSCRIBE_DELAY_MS;
    }
  });

  test("a session switch in the controller registers the new session", async () => {
    const controller = await launchedController({ sessionId: "ses_controller_before" });
    await startOperatorController(controller, controller.context("ses_controller_before"));
    await controller.handlers.get("session_switch")?.(
      {},
      controller.context("ses_controller_after", "/tmp/ses_controller_after.jsonl")
    );

    const registrations = controller.requests.filter(
      (request) => request.path === "/legion/v1/claims/register"
    );
    expect(registrations.map((request) => JSON.stringify(request.body))).toEqual([
      expect.stringContaining('"sessionId":"ses_controller_before"'),
      expect.stringContaining('"sessionId":"ses_controller_after"'),
    ]);
    expect(daemonRequests(controller.requests).map((request) => request.path)).toEqual([
      "/legion/v1/claims/register",
      "/legion/v1/claims/register",
    ]);
  });

  for (const order of ["envoy.ts", "legion.ts"] as const) {
    test(`keeps its controller topic open across /new and /resume when ${order} handles the switch first`, async () => {
      const topic = "notifications.legion.omp.controller";
      const controller = await launchedController({ sessionId: "ses_controller_before", order });
      const before = controller.context("ses_controller_before");
      await startOperatorController(controller, before);
      const openFor = async (sessionId: string, context: SessionContext) => {
        expect(await followedTopics(controller, context)).toContain(topic);
        const registered = registeredTopics(controller.requests, sessionId);
        expect(registered).toContain(`notifications.agent.${sessionId}`);
        expect(registered).toContain(topic);
      };
      await openFor("ses_controller_before", before);

      for (const sessionId of ["ses_controller_new", "ses_controller_resumed"] as const) {
        const reason = sessionId === "ses_controller_new" ? "new" : "resume";
        const context = controller.context(sessionId, `/tmp/${sessionId}.jsonl`);
        await controller.handlers.get("session_switch")?.({ reason }, context);
        await openFor(sessionId, context);
      }
    });
  }

  test("refuses before it registers when LEGION_PROJECT is not the daemon's project", async () => {
    const controller = await launchedController({ sessionId: "ses_controller_other_project" });
    process.env.LEGION_PROJECT = "demo";

    const { notices } = await startRefusedController(
      controller,
      controller.context("ses_controller_other_project")
    );
    expect(notices).toEqual([
      claimRefused(
        "LEGION_PROJECT demo names controller role legion-demo-controller, but the daemon at http://daemon.test serves project OMP, whose controller role is legion-omp-controller"
      ),
    ]);
    expect(controller.requests.map((request) => request.path)).not.toContain(
      "/legion/v1/claims/register"
    );
    expect(controller.requests.map((request) => request.path)).not.toContain("/v1/roles/set");
    expect(natsConnections.flatMap((connection) => connection.subjects)).not.toContain(
      "notifications.legion.demo.controller"
    );
  });

  test("refuses before claiming the role when the registration names another controller role", async () => {
    const controller = await launchedController({
      sessionId: "ses_controller_other_role",
      daemonProject: "demo",
    });
    process.env.LEGION_PROJECT = "demo";

    const { notices } = await startRefusedController(
      controller,
      controller.context("ses_controller_other_role")
    );
    expect(notices).toEqual([
      claimRefused(
        "LEGION_PROJECT demo names controller role legion-demo-controller, but the daemon registered this controller as legion-omp-controller"
      ),
    ]);
    expect(controller.requests.map((request) => request.path)).not.toContain("/v1/roles/set");
    expect(natsConnections.flatMap((connection) => connection.subjects)).not.toContain(
      "notifications.legion.demo.controller"
    );
  });

  // If this test fails because it is brittle, delete it.
  test("a controller without LEGION_PROJECT refuses before it registers", async () => {
    const controller = await launchedController({ sessionId: "ses_controller_no_project" });
    delete process.env.LEGION_PROJECT;

    const { notices } = await startRefusedController(
      controller,
      controller.context("ses_controller_no_project")
    );
    expect(notices).toEqual([claimRefused("LEGION_PROJECT is required for Legion")]);
    expect(controller.requests.map((request) => request.path)).not.toContain(
      "/legion/v1/claims/register"
    );
  });

  test("a refused capability is logged and shown as one warning, and the operator's session is not ended", async () => {
    const controller = await launchedController({
      sessionId: "ses_controller_replaced",
      register: () => Response.json({ error: "Invalid boot token" }, { status: 403 }),
    });

    const { notices, errors } = await startRefusedController(
      controller,
      controller.context("ses_controller_replaced")
    );
    expect(notices).toEqual([
      claimRefused("POST /legion/v1/claims/register failed with 403: Invalid boot token"),
    ]);
    expect(controller.exits).toEqual([]);
    expect(errors).toContain(
      "[legion] claims/register for the controller failed (403): Invalid boot token"
    );
    expect(controller.requests.map((request) => request.path)).not.toContain("/v1/roles/set");
  });

  test("a refusal whose detail echoes the capability prints none of it", async () => {
    const controller = await launchedController({
      sessionId: "ses_controller_echo",
      register: () =>
        Response.json({ error: `Invalid boot token ${CONTROLLER_SECRET}` }, { status: 403 }),
    });

    const { notices, errors } = await startRefusedController(
      controller,
      controller.context("ses_controller_echo")
    );
    expect(errors).toContain(
      "[legion] claims/register for the controller failed (403): Invalid boot token <withheld>"
    );
    const lines = [...errors, ...notices.map((notice) => String(notice.message))];
    for (const line of lines) expect(line).not.toContain(CONTROLLER_SECRET.slice(4, 18));
  });
});

function registrationBeforeClaim(
  requests: readonly { readonly path: string; readonly body: unknown }[],
  role: string
): unknown {
  const claim = requests.findIndex(
    ({ path, body }) =>
      path === "/v1/roles/set" &&
      typeof body === "object" &&
      body !== null &&
      "role" in body &&
      body.role === role
  );
  if (claim === -1) throw new Error(`no role claim for ${role}`);
  const registration = requests
    .slice(0, claim)
    .findLast((request) => request.path === "/v1/interests/subscribe");
  if (registration === undefined) throw new Error(`no registration before the claim of ${role}`);
  return registration.body;
}

describe("a Legion session's title", () => {
  test("the session's title file holds the Legion title for the pane's first dispatch command", async () => {
    const controller = await daemonController("ses_title_file");
    await started(controller, "ses_title_file");

    expect(controller.title.set).toEqual(["Legion controller · OMP"]);
    expect(readSessionTitle(sessionDirectory(process.env, "ses_title_file"))).toBe(
      "Legion controller · OMP"
    );
  });

  test("a controller titles its lowercased project token with the canonical project spelling", async () => {
    const controller = await launchedController({
      sessionId: "ses_acme_controller_title",
      project: "acme",
    });
    await startOperatorController(controller, controller.context("ses_acme_controller_title"));

    expect(controller.title.set).toEqual(["Legion controller · ACME"]);
    expect(registrationBeforeClaim(controller.requests, controller.token)).toMatchObject({
      title: "Legion controller · ACME",
    });
  });

  test("the controller titles the session a /new leaves it on", async () => {
    const controller = await launchedController({ sessionId: "ses_controller_title" });
    await startOperatorController(controller, controller.context("ses_controller_title"));

    expect(controller.title.set).toEqual(["Legion controller · OMP"]);
    expect(registrationBeforeClaim(controller.requests, controller.token)).toMatchObject({
      title: "Legion controller · OMP",
    });

    delete controller.title.name;
    delete controller.title.source;
    controller.requests.splice(0);
    await controller.handlers.get("session_switch")?.(
      { reason: "new" },
      controller.context("ses_controller_title_new")
    );

    expect(controller.title.set).toEqual(["Legion controller · OMP", "Legion controller · OMP"]);
    expect(registrationBeforeClaim(controller.requests, controller.token)).toMatchObject({
      session_id: "ses_controller_title_new",
      title: "Legion controller · OMP",
    });
  });

  test("a title a person chose is kept, and Envoy lists the session under it", async () => {
    const controller = await daemonController("ses_title_chosen");
    controller.title.name = "Reviewing the flaky e2e";
    controller.title.source = "user";
    await started(controller, "ses_title_chosen");

    expect(controller.title.set).toEqual([]);
    expect(registrationBeforeClaim(controller.requests, controller.token)).toMatchObject({
      title: "Reviewing the flaky e2e",
    });
  });

  test("a title Oh My Pi generated from the first message gives way to the Legion title", async () => {
    const controller = await launchedController({ sessionId: "ses_controller_auto_title" });
    controller.title.name = "Legion Controller Start Procedure";
    controller.title.source = "auto";
    await startOperatorController(controller, controller.context("ses_controller_auto_title"));

    expect(controller.title.set).toEqual(["Legion controller · OMP"]);
    expect(registrationBeforeClaim(controller.requests, controller.token)).toMatchObject({
      title: "Legion controller · OMP",
    });
  });
});

describe("the model fallback", () => {
  const OPUS = "anthropic/claude-opus-5-5";
  const SONNET = "anthropic/claude-sonnet-5";
  const EARLIER_RECORD = "legion-model-fallback";
  const REFUSAL_TEXT = "Refusal (reasoning_extraction): no";
  const refused = (route = OPUS) => {
    const served = hostModel(route);
    return {
      messages: [
        {
          role: "assistant",
          provider: served.provider,
          model: served.id,
          content: [{ type: "text", text: "Looking at it." }],
          stopReason: "error",
          errorMessage: REFUSAL_TEXT,
        },
      ],
    };
  };
  const failureOf = (route: string) => ({ model: route, failure: { reason: REFUSAL_TEXT } });
  const refusedRun = async (
    pane: { readonly handlers: Map<string, Handler> },
    context: SessionContext,
    route = OPUS
  ): Promise<void> => {
    const end = refused(route);
    await hook(pane.handlers, "assistant_message")({ message: end.messages[0] }, context);
    await hook(pane.handlers, "agent_end")(end, context);
  };
  const records = (pane: { readonly entries: readonly AppendedEntry[] }) =>
    pane.entries.filter((saved) => saved.customType === EARLIER_RECORD);
  const controllerWithModels = async (
    sessionId: string,
    branch: readonly unknown[] = []
  ): Promise<{ readonly controller: LaunchedController; readonly session: SessionContext }> => {
    const controller = await daemonController(sessionId);
    const base = controller.context(sessionId);
    return {
      controller,
      session: {
        ...base,
        sessionManager: { ...base.sessionManager, getBranch: () => [...branch] },
        models: routerModels(controller.models),
      },
    };
  };

  test("a controller's settled refusal is one failure recorded with Oh My Pi, and the entry sets no model and writes nothing", async () => {
    const { controller, session } = await controllerWithModels("ses_fallback_settled");
    await hook(controller.handlers, "session_start")({}, session);

    await refusedRun(controller, session);

    expect(controller.models.failures).toEqual([failureOf(OPUS)]);
    expect(controller.models.set).toEqual([]);
    expect(records(controller)).toEqual([]);
  });

  test("a refusal of the route the router moved the session to is that route's failure, and a clean turn records nothing", async () => {
    const { controller, session } = await controllerWithModels("ses_fallback_moved");
    await hook(controller.handlers, "session_start")({}, session);
    controller.models.current = SONNET;

    await refusedRun(controller, session, SONNET);
    await hook(controller.handlers, "agent_end")(
      { messages: [{ role: "assistant", stopReason: "stop" }] },
      session
    );

    expect(controller.models.failures).toEqual([failureOf(SONNET)]);
    expect(controller.models.set).toEqual([]);
  });
  const earlierFallback = [
    {
      type: "model_change",
      id: "mc-opus",
      timestamp: new Date(Date.now() - 3 * 3_600_000).toISOString(),
      model: OPUS,
      role: "default",
      resolvedModelIsFallback: false,
    },
    {
      type: "model_change",
      id: "mc-fallback",
      timestamp: new Date(Date.now() - 2 * 3_600_000).toISOString(),
      model: SONNET,
      role: "fallback",
      resolvedModelIsFallback: true,
    },
  ];

  test("a session change onto a branch an earlier fallback left moves no model, and the session's refusal is recorded", async () => {
    const { controller, session } = await controllerWithModels("ses_fallback_landed");
    await hook(controller.handlers, "session_start")({}, session);
    controller.models.current = SONNET;
    const landed: SessionContext = {
      ...session,
      sessionManager: { ...session.sessionManager, getBranch: () => earlierFallback },
    };

    await hook(controller.handlers, "session_switch")({ reason: "switch" }, landed);
    await refusedRun(controller, landed, SONNET);

    expect(controller.models.set).toEqual([]);
    expect(controller.models.failures).toEqual([failureOf(SONNET)]);
    expect(records(controller)).toEqual([]);
  });

  test("a session that holds no Legion claim records nothing, and a claimed one records its refusal", async () => {
    const { controller, session } = await controllerWithModels("ses_fallback_unclaimed");
    await refusedRun(controller, session);
    expect(controller.models.failures).toEqual([]);
    expect(controller.models.set).toEqual([]);
    expect(records(controller)).toEqual([]);

    await hook(controller.handlers, "session_start")({}, session);
    await refusedRun(controller, session);
    expect(controller.models.failures).toEqual([failureOf(OPUS)]);
  });

  test("a controller's refusal is recorded with Oh My Pi once its start command claims it, and no model is set", async () => {
    const sessionId = "ses_controller_fallback";
    const controller = await launchedController({ sessionId });
    const base = controller.context(sessionId);
    const session: SessionContext = {
      ...base,
      sessionManager: { ...base.sessionManager, getBranch: () => earlierFallback },
      models: routerModels(controller.models),
    };
    controller.models.current = SONNET;
    await controller.handlers.get("session_start")?.({}, session);

    expect(await runStartCommand(controller, session)).toEqual([]);
    await refusedRun(controller, session, SONNET);

    expect(controller.models.failures).toEqual([failureOf(SONNET)]);
    expect(records(controller)).toEqual([]);
    expect(controller.models.set).toEqual([]);
  });
});

describe("the Legion plugin's inventory", () => {
  temporaryTmpdir("legion-inventory");

  let skills: readonly string[] = [];
  beforeAll(() => {
    skills = readdirSync(stageSkills("@sjawhar/pi-legion"));
  });

  const recordingHost = (host: PiApi, calls: Registrations): PiApi => ({
    ...host,
    registerTool: (tool) => {
      calls.tools.push(tool.name);
      host.registerTool(tool);
    },
    registerCommand: (name, command) => {
      calls.commands.push(name);
      host.registerCommand(name, command);
    },
    registerMessageRenderer: (customType, renderer) => {
      calls.renderers.push(customType);
      host.registerMessageRenderer(customType, renderer);
    },
    on: (event, handler) => {
      calls.events.push(event);
      host.on(event, handler);
    },
  });

  const recordedPane = async <T>(
    make: () => Promise<T>
  ): Promise<{ readonly pane: T; readonly calls: Registrations }> => {
    const calls: Registrations = { tools: [], commands: [], renderers: [], events: [] };
    const entry = legionExtension;
    legionExtension = (pi) => entry(recordingHost(pi, calls));
    try {
      return { pane: await make(), calls };
    } finally {
      legionExtension = entry;
    }
  };

  const LEGION_INVENTORY = {
    tools: ["legion"],
    commands: ["legion-claim-controller", "legion-controller-start"],
    renderers: [],
    events: {
      agent_end: 1,
      agent_start: 1,
      assistant_message: 1,
      resources_discover: 1,
      session_branch: 1,
      session_shutdown: 1,
      session_start: 1,
      session_stop: 1,
      session_switch: 1,
      session_tree: 1,
      tool_call: 1,
    },
    skills: [
      "legion-fast-feedback",
      "legion-goal-check",
      "legion-plan-review",
      "legion-retro",
      "legion-stalled-work",
      "thermonuclear-code-quality",
      "thermonuclear-deep-review",
    ],
  };

  test("a controller the daemon launched, once it claimed, registers every tool, command, renderer and event handler of the inventory, and the package stages every skill of it", async () => {
    const sessionId = "ses_inventory_daemon_controller";
    const { pane: controller, calls } = await recordedPane(() => daemonController(sessionId));
    await started(controller, sessionId);

    expect(inventory(calls, skills)).toEqual(LEGION_INVENTORY);
  });

  test("every tool of the inventory answers a call that still holds the host's intent as it answers the call without it", async () => {
    const controller = await daemonController("ses_intent");
    await started(controller, "ses_intent");
    const unknown = "no_such_field";

    const tools = controller.tools.filter(({ name }) => LEGION_INVENTORY.tools.includes(name));
    expect(tools).toHaveLength(LEGION_INVENTORY.tools.length);
    for (const tool of tools) {
      for (const op of ["read_state", "read_build"]) {
        const answer = (parameters: Record<string, unknown>) =>
          tool.execute(
            "call",
            { op, [unknown]: "x", ...parameters },
            undefined,
            undefined,
            controller.context("ses_intent")
          );
        const plain = await answer({});
        expect(JSON.stringify(plain.content)).toContain(unknown);
        expect(await answer({ i: "Trying the operation" })).toEqual(plain);
      }
    }
  });

  test("the operator's controller, started and claimed by /legion-controller-start, registers every tool, command, renderer and event handler of the inventory, and the package stages every skill of it", async () => {
    const sessionId = "ses_inventory_controller";
    const { pane: controller, calls } = await recordedPane(() => launchedController({ sessionId }));
    await startOperatorController(controller, controller.context(sessionId));

    expect(inventory(calls, skills)).toEqual(LEGION_INVENTORY);
  });

  test("a controller pane claimed by /legion-claim-controller registers every tool, command, renderer and event handler of the inventory, and the package stages every skill of it", async () => {
    const sessionId = "ses_inventory_claimed_controller";
    const { pane: controller, calls } = await recordedPane(() => launchedController({ sessionId }));
    delete process.env.LEGION_CONTROLLER;
    delete process.env.LEGION_ROLE;
    delete process.env.LEGION_CONTROLLER_START_MESSAGE;
    const context = controller.context(sessionId);
    await controller.handlers.get("session_start")?.({}, context);
    expect(calls.tools).not.toContain("legion");
    const claimCommand = controller.commands.find(
      (command) => command.name === "legion-claim-controller"
    );
    if (claimCommand === undefined) throw new Error("controller claim command was not registered");
    await claimCommand.handler("", commandContext(context));

    expect(inventory(calls, skills)).toEqual(LEGION_INVENTORY);
  });
});

describe("the lazy schemas a Legion pane uses", () => {
  test("a controller's claim boot and its first turn, to the turn's end, use none, and replace_pod uses its request at its first call", async () => {
    const sessionId = "ses_lazy_start_controller";
    const { value: controller, used: atStart } = await usedBy(async () => {
      const launched = await daemonController(sessionId);
      const context = launched.context(sessionId);
      await hook(launched.handlers, "session_start")({}, context);
      expect(launched.tools.map((tool) => tool.name)).toContain("legion");

      const prompt = { role: "user", content: [{ type: "text", text: "Work." }] };
      const reply = saying("Worked.");
      await hook(launched.handlers, "agent_start")({}, context);
      await hook(launched.handlers, "assistant_message")({ message: reply }, context);
      await hook(launched.handlers, "session_stop")(
        {
          messages: [prompt, reply],
          turn_id: 0,
          last_assistant_message: reply,
          session_id: sessionId,
          stop_hook_active: false,
          signal: new AbortController().signal,
        },
        context
      );
      await hook(launched.handlers, "agent_end")({ messages: [prompt, reply] }, context);

      expect(daemonRequests(launched.requests).map((request) => request.path)).toContain(
        "/legion/v1/claims/ready"
      );
      return launched;
    });
    const legion = controller.tools.find((tool) => tool.name === "legion");
    if (legion === undefined) throw new Error("the legion tool was not registered");
    const { value: result, used: atCall } = await usedBy(() =>
      legion.execute(
        "replace_pod",
        { op: "replace_pod", issue: "REPO-42" },
        undefined,
        undefined,
        controller.context(sessionId)
      )
    );

    expect(atStart).toEqual([]);
    expect(atCall).toContain("LegionPodUpdateRequest");
    expect(result).toEqual({
      content: [{ type: "text", text: JSON.stringify(CONTROLLER_POD_UPDATE) }],
      details: CONTROLLER_POD_UPDATE,
    });
  });
});

describe("the skills of the session's row", () => {
  const entries = (directory: unknown): string[] => {
    if (typeof directory !== "string") throw new Error(`no collection directory: ${directory}`);
    return readdirSync(directory).sort();
  };
  const discovered = async (sessionId: string): Promise<unknown> => {
    const fixture = await createPi({ bindEnvoy: false });
    legionExtension(fixture.pi);
    const result = await hook(fixture.handlers, "resources_discover")(
      { reason: "startup" },
      sessionContext(sessionId)
    );
    if (typeof result !== "object" || result === null || !("skillPaths" in result)) {
      throw new Error(`resources_discover answered no skillPaths: ${JSON.stringify(result)}`);
    }
    const paths = result.skillPaths;
    if (!Array.isArray(paths)) throw new Error(`skillPaths is no list: ${JSON.stringify(paths)}`);
    expect(paths).toHaveLength(1);
    return paths[0];
  };

  // If this test fails because it is brittle, delete it.
  test("a controller discovers the controller's row, and no brainstorming", async () => {
    process.env.LEGION_CONTROLLER = "1";
    const found = entries(await discovered("ses_controller_skills"));
    expect(found).toEqual(Object.values(roleSkills("controller")).flat().sort());
    expect(found).toContain("dispatching-parallel-agents");
    expect(found).not.toContain("brainstorming");
  });

  // If this test fails because it is brittle, delete it.
  test("a person's own session discovers Legion's own skills and no community skill", async () => {
    expect(entries(await discovered("ses_person_skills"))).toEqual([...everyRowSkills().legion]);
  });
});
