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
  onTestFinished,
  setSystemTime,
  spyOn,
  test,
} from "bun:test";
import {
  chmodSync,
  mkdirSync,
  readdirSync,
  realpathSync,
  renameSync,
  statSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { cp, mkdir, mkdtemp, readFile, rm, symlink, writeFile } from "node:fs/promises";
import * as os from "node:os";
import * as path from "node:path";
import {
  githubDefaultBranchWorkflowSubject,
  type IssueKey,
  isGithubDefaultBranchWorkflowSubject,
  LEGION_ROLES,
  type LegionRole,
  type LegionStepRole,
  LISTENER_CALL_ATTEMPTS,
  LISTENER_CALL_RETRY_DELAY_MS,
  roleToken,
} from "@legion/contracts";
import { daemonContract } from "@legion/contracts/daemon-contract";
import {
  LegionCapabilityReport,
  type LegionCapabilityReportBody,
} from "@legion/contracts/legion-api";
import { deliverSubject } from "@legion/envoy-client/consumer-delivery";
import { sessionDirectory } from "@legion/envoy-client/dispatch-session-directory";
import { readSessionTitle } from "@legion/envoy-client/dispatch-session-state";
import { noteInjectedUserTurn, noteTypedUserTurn } from "@legion/pi-shared/injected-user-turns";
import {
  ENVOY_PLUGIN_INTERFACE_KEY,
  ENVOY_PLUGIN_INTERFACE_VERSION,
  type EnvoyPluginInterface,
  envoyPluginInterface,
  LEGACY_LEGION_LOADED_KEY,
  LOCAL_ENVOY_NOTICE,
  resetEnvoyPluginInterfaceForTests,
} from "@legion/pi-shared/interface";
import { OWED_READ_BOUND_MS } from "@legion/pi-shared/phase-reminder";
import {
  owedReminder,
  PHASE_STALL_ENTRY,
  reminderText,
  restorePhaseStallEntry,
} from "@legion/pi-shared/phase-stall";
import type {
  AsyncJobSnapshot,
  CommandContext,
  HostEntry,
  HostModel,
  PiApi,
  RegisteredTool,
  SessionContext,
  ZodNumberProperty,
  ZodStringProperty,
} from "@legion/pi-shared/pi-types";
import { everyRowSkills, roleSkills } from "@legion/pi-shared/role-skills";
import { ACTIVITY_REPORT_BOUND_MS } from "@legion/pi-shared/session-activity";
import { foldReducer } from "@legion/pi-shared/session-reducers";
import { DEFAULT_STALL_LIMITS } from "@legion/pi-shared/stall-limits";
import {
  STALL_EXIT_CODE,
  type StallCall,
  type StallProcessTree,
  type StallWatchdogProcesses,
} from "@legion/pi-shared/stall-watchdog";
import { answersNever } from "@legion/pi-shared/test/daemon-state";
import {
  hostAgentRegistryMock,
  hostSessionHistoryErrorMock,
  TestSessionHistoryNotLoadedError,
  testAgentRoster,
} from "@legion/pi-shared/test/host-registry";
import { inventory, type Registrations } from "@legion/pi-shared/test/inventory";
import { builtByImporting, usedBy } from "@legion/pi-shared/test/lazy-schema-checks";
import { deliveryFor } from "@legion/pi-shared/test/omp-harness";
import { stageSkills } from "@legion/pi-shared/test/skills-guard";
import { clearUpdateAnswered, hasUpdateAnswered } from "@legion/pi-shared/update-answered";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { restoreEnvironment } from "@legion/test-fixtures/environment";
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { skipWithout } from "@legion/test-fixtures/host-tools";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import { temporaryTmpdir } from "@legion/test-fixtures/temporary-tmpdir";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { jjBinary, runTool } from "@legion/test-fixtures/version-control-tools";
import { settled, until } from "@legion/test-fixtures/wait";
import type { ConnectionOptions, NatsConnection } from "@nats-io/nats-core";
import { logger } from "@oh-my-pi/pi-utils";
import type envoyEntryDefault from "../../pi-envoy/extensions/envoy";
import type { resetNatsConnectForTests as ResetNatsConnectForTests } from "../../pi-envoy/extensions/envoy";
import pkg from "../package.json";
import { TrialPromptLineage, trialLineageFor } from "../src/arm-prompt-exposure";
import { type TrialStatus, createVendorBaseTrial } from "../src/vendor-base-trial";
import {
  type CapabilityHost,
  ENVOY_TOOL_NAMES,
  LIVE_CAPABILITIES,
  type SearchQueryResult,
} from "../src/capability-report";
import {
  CAPABILITY_ATTEMPTS,
  CAPABILITY_FIRST_DUE_TICK,
  CAPABILITY_RETRY_TICKS,
  CAPABILITY_TICK_MS,
} from "../src/capability-schedule";
import { classifySession } from "../src/classify";
import { STALL_RESTART_MESSAGE } from "../src/stall-abort";
import {
  STALL_WATCH_ENTRY,
  type StallEvidenceRecord,
  type StallStepTranscript,
  type StallWatchRecord,
} from "../src/stall-evidence";
import { stallExitsFile } from "../src/stall-exits";
import { settledInRealTime } from "../test/settled-in-real-time";
import type legionEntryDefault from "./legion";
import type {
  setLegionBootstrapExitForTests as SetLegionBootstrapExitForTests,
  setLegionCapabilityBudgetsForTests as SetLegionCapabilityBudgetsForTests,
  setLegionCapabilityHostForTests as SetLegionCapabilityHostForTests,
  setLegionCapabilitySendTimeoutForTests as SetLegionCapabilitySendTimeoutForTests,
  setLegionStallProcessesForTests as SetLegionStallProcessesForTests,
} from "./legion";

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
mock.module(
  "@oh-my-pi/pi-coding-agent/session/session-history-error",
  () => hostSessionHistoryErrorMock
);

const CYBER_POLICY_REFUSAL = "cyber_policy: flagged for possible cybersecurity risk";
const isTestCyberPolicyRefusal = (message: unknown): boolean =>
  typeof message === "object" &&
  message !== null &&
  "errorMessage" in message &&
  message.errorMessage === CYBER_POLICY_REFUSAL;
mock.module("@oh-my-pi/pi-ai/error", () => ({
  isCyberPolicyRefusal: isTestCyberPolicyRefusal,
}));

const environmentKeys = [
  "ENVOY_NATS_URL",
  "ENVOY_URL",
  "LEGION_CONTROLLER",
  "LEGION_CONTROLLER_START_MESSAGE",
  "LEGION_CONTROLLER_SECRET",
  "LEGION_DAEMON_URL",
  "LEGION_BOOT_TOKEN",
  "LEGION_TREE",
  "LEGION_PROJECT",
  "LEGION_ROLE",
  "LEGION_ROLE_PROFILE",
  "LEGION_ROLE_TYPE",
  "LEGION_ISSUE",
  "LEGION_WORKSPACE",
  "LEGION_STATE_DIR",
  "LEGION_SYSTEM_PROMPT_ARMS_FILE",
  "LEGION_VENDOR_BASE_TRIAL",
  "LEGION_STALL_REMINDER_MS",
  "LEGION_STALL_RESUME_MS",
  "LEGION_STALL_ARCHITECT_AFTER",
  "LEGION_STALL_CALL_GRACE_MS",
  "LEGION_STALL_CALL_BOUND_MS",
  "LEGION_STALL_STEP_MS",
  "LEGION_SESSION_ACTIVITY_PERIOD_MS",
  "HOME",
  "BUN_RUNTIME_TRANSPILER_CACHE_PATH",
  "DISPATCH_URL",
  "DISPATCH_TOKEN",
  "DISPATCH_TOKEN_BROKER",
  "LEGION_BOOT_TOKEN_FILE",
  "LEGION_CONTROLLER_SECRET_FILE",
  "DISPATCH_TOKEN_FILE",
  "LEGION_WORKSPACE_RECREATED",
  "DISPATCH_STATE_DIR",
  "ENVOY_CONFIG_FILE",
  "OMP_PROFILE",
  "PI_CODING_AGENT_DIR",
  "AGENT_SECRETS_URL",
  "AGENT_SECRETS_MACHINE_IDENTITY",
] as const;

const entryEnvironmentKeys = ["PATH", "DISPATCH_HOST", "DISPATCH_SESSION_ID"] as const;
restoreEnvironment([...environmentKeys, ...entryEnvironmentKeys]);

const envoyConfigDirectory = temporaryDirectory("legion-envoy-config");
const envoyConfigFile = path.join(envoyConfigDirectory, "envoy.json");

let envoyExtension: typeof envoyEntryDefault;
let legionExtension: typeof legionEntryDefault;
let resetNatsConnectForTests: typeof ResetNatsConnectForTests | undefined;
let setLegionBootstrapExitForTests: typeof SetLegionBootstrapExitForTests;
let setLegionCapabilityBudgetsForTests: typeof SetLegionCapabilityBudgetsForTests;
let setLegionCapabilityHostForTests: typeof SetLegionCapabilityHostForTests;
let setLegionCapabilitySendTimeoutForTests: typeof SetLegionCapabilitySendTimeoutForTests;
let setLegionStallProcessesForTests: typeof SetLegionStallProcessesForTests;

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
  setLegionCapabilityBudgetsForTests = legionEntry.setLegionCapabilityBudgetsForTests;
  setLegionCapabilityHostForTests = legionEntry.setLegionCapabilityHostForTests;
  setLegionCapabilitySendTimeoutForTests = legionEntry.setLegionCapabilitySendTimeoutForTests;
  setLegionStallProcessesForTests = legionEntry.setLegionStallProcessesForTests;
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
  readonly agents?: PiApi["agents"];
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

const jjHomeDirectory = temporaryDirectory("legion-jj-home");

let jjTemplate = "";
const jjWorkspaceRoot = memoryRoot();

let jjProgram = "";

const jjBinDirectory = temporaryDirectory("legion-jj-bin");

const skip = skipWithout("jj");

beforeAll(async () => {
  if (skip) return;
  jjProgram = await jjBinary(jjHomeDirectory);
  await symlink(jjProgram, path.join(jjBinDirectory, "jj"));
  jjTemplate = await mkdtemp(path.join(jjWorkspaceRoot, "legion-omp-extension-template-"));
  await runTool(
    jjProgram,
    jjHomeDirectory,
    { PATH: process.env.PATH ?? "", ...versionControlEnvironment(jjHomeDirectory) },
    ["git", "init", jjTemplate]
  );
}, COLD_LOAD_GUARD_MS);
beforeEach(() => {
  if (skip) return;
  process.env.PATH = `${jjBinDirectory}:${process.env.PATH ?? ""}`;
});

afterAll(async () => {
  if (jjTemplate !== "") await rm(jjTemplate, { force: true, recursive: true });
  resetNatsConnectForTests?.();
});

beforeEach(async () => {
  for (const key of environmentKeys) delete process.env[key];
  const dispatchState = await mkdtemp(path.join(os.tmpdir(), "legion-dispatch-state-"));
  temporaryPaths.push(dispatchState);
  process.env.DISPATCH_STATE_DIR = dispatchState;
  process.env.ENVOY_CONFIG_FILE = envoyConfigFile;
});

afterEach(async () => {
  jest.useRealTimers();
  setSystemTime();
  globalThis.fetch = originalFetch;
  resetEnvoyPluginInterfaceForTests();
  natsConnections.splice(0);
  natsSubscribeObserver = undefined;
  natsConnectGates.clear();
  scheduledTimeouts.splice(0);
  widgetCalls.splice(0);
  setLegionBootstrapExitForTests();
  setLegionCapabilityBudgetsForTests(undefined);
  setLegionCapabilitySendTimeoutForTests(undefined);
  setLegionStallProcessesForTests(undefined);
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
    readonly agentsExposed?: boolean;
    readonly envoyEntry?: typeof envoyExtension;
    readonly sendUserMessage?: () => Promise<void>;
    readonly setSessionName?: () => Promise<void>;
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
      await options.setSessionName?.();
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
    ...(options.agentsExposed === true
      ? {
          agents: {
            list: () => [],
            get: () => undefined,
            ensureLive: async () => {
              throw new Error("no test pane runs a task agent");
            },
            prompt: async () => undefined,
          },
        }
      : {}),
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
async function createJjWorkspace(): Promise<string> {
  const directory = await mkdtemp(path.join(jjWorkspaceRoot, "legion-omp-extension-"));
  temporaryPaths.push(directory);
  await cp(jjTemplate, directory, { recursive: true });
  return directory;
}

async function jjRepoConfig(directory: string, key: string): Promise<string> {
  const listed = await runTool(jjProgram, directory, undefined, [
    "config",
    "list",
    "--repo",
    "--include-overridden",
    "-R",
    directory,
    key,
  ]);
  return listed.replace(/^# /, "");
}

async function setJjRepoConfig(directory: string, key: string, value: string): Promise<void> {
  await runTool(jjProgram, directory, undefined, [
    "config",
    "set",
    "--repo",
    "-R",
    directory,
    key,
    JSON.stringify(value),
  ]);
}

interface DaemonRequest {
  readonly path: string;
  readonly body: unknown;
}

function fakeCapabilityHost(overrides: Partial<CapabilityHost> = {}): CapabilityHost {
  return {
    discoverAgents: async () => ({ agents: [{ name: "oracle" }, { name: "deep-worker" }] }),
    disabledAgents: async () => [],
    runSearchQuery: async () => ({
      content: [{ type: "text", text: "[1] Jujutsu" }],
      details: { response: { provider: "stub" } },
    }),
    loadMCPConfigs: async () => ({ configs: {}, sources: {} }),
    discoverMCPServers: async () => {
      throw new Error("no MCP server is configured in a test pane");
    },
    discoverExtensionPaths: async () => [],
    loadSkills: async () => ({ skills: [] }),
    namesIn: async () => [],
    kindOf: async () => undefined,
    run: async (command) =>
      command === "gh"
        ? { code: 0, stdout: "legion-reviewer[bot]\n", stderr: "" }
        : { code: 0, stdout: "REPO-43\n", stderr: "" },
    ...overrides,
  };
}

function recordingCapabilityHost(
  calls: string[],
  overrides?: Partial<CapabilityHost>
): CapabilityHost {
  const host = fakeCapabilityHost(overrides);
  return Object.fromEntries(
    Object.entries(host).map(([name, member]) => [
      name,
      (...args: never[]) => {
        calls.push(name);
        return (member as (...rest: never[]) => unknown)(...args);
      },
    ])
  ) as unknown as CapabilityHost;
}

interface ClaimPane {
  readonly claimToken: string;
  readonly stateDir: string;
  readonly registration: {
    readonly claimToken: string;
    readonly tree: IssueKey;
    readonly issue: IssueKey;
    readonly role: LegionStepRole;
    readonly generation: number;
    readonly secret: string;
    readonly promptAgents: readonly string[];
  };
  readonly bootToken: string;
  readonly requests: DaemonRequest[];
  readonly exits: number[];
  readonly errors: string[];
  readonly intervals: (() => void)[];
  readonly intervalPeriods: number[];
  readonly timers: {
    readonly callback: () => void | Promise<void>;
    readonly delayMs: number;
  }[];
  readonly tools: RegisteredTool[];
  readonly commands: RegisteredCommand[];
  readonly activeTools: string[];
  readonly entries: AppendedEntry[];
  readonly sentMessages: SentMessage[];
  readonly sentMessageOptions: unknown[];
  readonly title: HostTitle;
  readonly models: HostModels;
  readonly handlers: Map<string, Handler>;
  readonly handlersFor: (event: string) => readonly Handler[];
  readonly context: SessionContext;
  readonly pi: TestPi;
  readonly start: () => Promise<unknown>;
}

async function claimPane(options: {
  readonly role: LegionStepRole;
  readonly tree?: IssueKey;
  readonly issue?: IssueKey;
  readonly claimToken?: string;
  readonly sessionId?: string;
  readonly sessionFile?: string;
  readonly workspace?: string;
  readonly promptAgents?: readonly string[];
  readonly capabilityHost?: () => CapabilityHost;
  readonly agentsExposed?: boolean;
  readonly idle?: () => boolean;
  readonly abort?: () => void | Promise<void>;
  readonly register?: () => Response | Promise<Response>;
  readonly ready?: (attempt: number) => Response | Promise<Response>;
  readonly readyPosted?: () => void;
  readonly roleHolder?: () => string | undefined;
  readonly extraRoutes?: (
    url: URL,
    body: unknown,
    init: RequestInit | undefined
  ) => Response | Promise<Response> | undefined;
  readonly ensureOnDisk?: () => Promise<void>;
  readonly branch?: readonly unknown[];
  readonly title?: { readonly name: string; readonly source: "auto" | "user" };
  readonly bindEnvoy?: boolean;
  readonly envoyEntry?: typeof envoyExtension;
  readonly order?: "envoy.ts" | "legion.ts";
  readonly asyncJobs?: () => AsyncJobSnapshot | null;
  readonly setSessionName?: () => Promise<void>;
}): Promise<ClaimPane> {
  resetEnvoyPluginInterfaceForTests();
  const tree = options.tree ?? "REPO-42";
  const issue = options.issue ?? "REPO-43";
  const sessionId = options.sessionId ?? `ses_${options.role}`;
  const workspace = options.workspace ?? paneWorkspaceDirectory();
  const claimToken = options.claimToken ?? roleToken("omp", issue, options.role);
  const registration = {
    claimToken,
    tree,
    issue,
    role: options.role,
    generation: 2,
    secret: fixtureSecret("reg"),
    promptAgents: options.promptAgents ?? [],
  };
  const bootToken = `boot-${crypto.randomUUID()}`;
  const stateDir = paneStateDirectory();
  const secretsDir = path.join(stateDir, "secrets");
  await mkdir(secretsDir, { mode: 0o700 });
  const bootTokenFile = path.join(secretsDir, claimToken);
  await writeFile(bootTokenFile, `${bootToken}\n`, { mode: 0o600 });
  process.env.ENVOY_URL = "http://envoy.test";
  process.env.LEGION_DAEMON_URL = "http://daemon.test";
  process.env.LEGION_BOOT_TOKEN_FILE = bootTokenFile;
  process.env.LEGION_PROJECT = "omp";
  process.env.LEGION_TREE = tree;
  process.env.LEGION_ISSUE = issue;
  process.env.LEGION_ROLE = options.role;
  process.env.LEGION_WORKSPACE = workspace;
  process.env.LEGION_STATE_DIR = stateDir;
  process.env.LEGION_CLAIM_FIRST_TURN_BOUND_MS = "3600000";

  const requests: DaemonRequest[] = [];
  let readyAttempts = 0;
  let grants = 0;
  globalThis.fetch = (async (input, init) => {
    const url = new URL(input.toString());
    const body = init?.body == null ? undefined : JSON.parse(init.body.toString());
    requests.push({ path: url.pathname, body });
    const extra = options.extraRoutes?.(url, body, init);
    if (extra !== undefined) return extra;
    if (url.pathname === "/legion/v1/claims/register") {
      return (await options.register?.()) ?? Response.json(registration);
    }
    if (url.pathname === "/legion/v1/claims/ready") {
      readyAttempts += 1;
      options.readyPosted?.();
      return (await options.ready?.(readyAttempts)) ?? new Response(null, { status: 204 });
    }
    if (url.pathname === "/legion/v1/claims/turn-outcome") {
      return Response.json({ refusedRun: 0, failed: false });
    }
    if (url.pathname === "/legion/v1/grants") {
      grants += 1;
      return Response.json({ grantId: `grant-${grants}`, expiresAt: "2099-01-01T00:00:00Z" });
    }
    if (url.pathname.startsWith("/legion/")) {
      return Response.json({ error: "no route" }, { status: 404 });
    }
    if (url.pathname === `/v1/roles/${claimToken}`) {
      const holder = options.roleHolder?.() ?? sessionId;
      if (holder === "") {
        return Response.json({ error: `no holder for role ${claimToken}` }, { status: 404 });
      }
      return Response.json({ role: claimToken, holder, last_seen: 1 });
    }
    return Response.json({
      session_id: sessionId,
      machine_id: "machine",
      dir: workspace,
      topics: [claimToken],
      ...deliveryFor(url.pathname, body, sessionId),
    });
  }) as typeof fetch;

  const exits: number[] = [];
  setLegionBootstrapExitForTests((code) => {
    exits.push(code);
    throw new Error("process would exit");
  });
  setLegionCapabilityHostForTests(options.capabilityHost ?? (() => fakeCapabilityHost()));
  const intervals: (() => void)[] = [];
  const intervalPeriods: number[] = [];
  const timers: { readonly callback: () => void | Promise<void>; readonly delayMs: number }[] = [];
  const fixture = await createPi({
    bindEnvoy: options.order === "legion.ts" ? false : options.bindEnvoy,
    agentsExposed: options.agentsExposed,
    envoyEntry: options.envoyEntry,
    setSessionName: options.setSessionName,
  });
  if (options.title !== undefined) {
    fixture.title.name = options.title.name;
    fixture.title.source = options.title.source;
  }
  legionExtension(fixture.pi);
  if (options.order === "legion.ts" && options.bindEnvoy !== false)
    await (options.envoyEntry ?? envoyExtension)(fixture.pi as never);
  const sessionStart = fixture.handlers.get("session_start");
  if (sessionStart === undefined) throw new Error("the pane's session_start was not registered");
  const base = sessionContext(
    sessionId,
    options.sessionFile ?? `/tmp/${sessionId}.jsonl`,
    options.ensureOnDisk,
    fixture.title,
    workspace
  );
  const context: SessionContext = {
    ...base,
    sessionManager: {
      ...base.sessionManager,
      getBranch: () => [...(options.branch ?? [])],
    },
    models: routerModels(fixture.models),
    setInterval: (callback, intervalMs) => {
      intervals.push(callback);
      intervalPeriods.push(intervalMs);
    },
    ...(options.asyncJobs === undefined ? {} : { getAsyncJobSnapshot: options.asyncJobs }),
    ...(options.idle === undefined ? {} : { isIdle: options.idle }),
    ...(options.abort === undefined ? {} : { abort: options.abort }),
    setTimeout: (callback, delayMs) => {
      timers.push({ callback, delayMs });
    },
  };
  const errors: string[] = [];
  return {
    claimToken,
    stateDir,
    registration,
    bootToken,
    requests,
    exits,
    errors,
    intervals,
    intervalPeriods,
    timers,
    tools: fixture.tools,
    commands: fixture.commands,
    activeTools: fixture.activeTools,
    entries: fixture.entries,
    sentMessages: fixture.sentMessages,
    sentMessageOptions: fixture.sentMessageOptions,
    title: fixture.title,
    models: fixture.models,
    handlers: fixture.handlers,
    handlersFor: fixture.handlersFor,
    context,
    pi: fixture.pi,
    start: async () => {
      const errorLog = spyOn(console, "error").mockImplementation((...args: unknown[]) => {
        errors.push(args.map(String).join(" "));
      });
      try {
        return await sessionStart({}, context);
      } finally {
        errorLog.mockRestore();
      }
    },
  };
}

async function bootPane(options: Parameters<typeof claimPane>[0]): Promise<ClaimPane> {
  const pane = await claimPane(options);
  await pane.start();
  return pane;
}

describe("live arm launch", () => {
  const prompt = "Role instructions.";
  const passage = "Trial instructions.";
  const activeClaim = "Live instruction trial claim is active.";
  const request = { payload: { instructions: passage } };
  const promptPath = (pane: ClaimPane, owner = pane.claimToken) =>
    path.join(pane.stateDir, "secrets", `${owner}-system-prompt.md`);
  const experimentEntries = (pane: Pick<ClaimPane, "entries">) =>
    pane.entries.filter((entry) => entry.customType === "experiments");
  const preparation = (systemPrompt = [prompt]) => ({
    type: "before_agent_start",
    reason: "prompt",
    prompt: "Read the repository.",
    systemPrompt,
  });

  async function writeArmManifest(
    pane: ClaimPane,
    file: string,
    override?: { claim?: string; generation?: number; issue?: IssueKey },
    arms = [{ experiment: "trial", arm: "new", text: passage }]
  ): Promise<void> {
    await writeFile(file, prompt);
    await writeFile(
      `${file}.arms.json`,
      JSON.stringify({
        claim: pane.claimToken,
        generation: pane.registration.generation,
        issue: pane.registration.issue,
        ...override,
        arms,
      })
    );
  }

  async function authenticatedRoot(): Promise<ClaimPane> {
    const pane = await claimPane({
      role: "implementer",
      issue: "REPO-43",
      sessionId: "ses_trial_claim",
      register: async () => {
        await writeArmManifest(pane, file);
        return Response.json(pane.registration);
      },
    });
    const nativeBootDir = path.join(pane.stateDir, `g${pane.registration.generation}`);
    await mkdir(nativeBootDir, { mode: 0o700 });
    const nativeBootToken = path.join(nativeBootDir, "LEGION_BOOT_TOKEN");
    await cp(path.join(pane.stateDir, "secrets", pane.claimToken), nativeBootToken);
    const file = path.join(nativeBootDir, "system-prompt.md");
    process.env.LEGION_BOOT_TOKEN_FILE = nativeBootToken;
    process.env.LEGION_SYSTEM_PROMPT_ARMS_FILE = `${file}.arms.json`;
    process.env.LEGION_ISSUE = "REPO-99";
    await pane.start();
    return pane;
  }

  async function taskChildTrial(options: {
    readonly arm: string;
    readonly passage: string;
    readonly verified: boolean;
    readonly branch?: (child: Pick<ClaimPane, "entries">) => readonly unknown[];
  }) {
    const roster = testAgentRoster();
    const registry = { list: () => roster };
    const globalRegistry = spyOn(hostAgentRegistryMock.AgentRegistry, "global").mockReturnValue(
      registry
    );
    onTestFinished(() => {
      globalRegistry.mockRestore();
    });

    const rootSessionId = "ses_task_trial_worker";
    const worker = await claimPane({
      role: "implementer",
      issue: "REPO-43",
      sessionId: rootSessionId,
    });
    const child = await createPi({ bindEnvoy: false });
    legionExtension(child.pi);
    const base = sessionContext("ses_task_trial_child", path.join(worker.stateDir, "child.jsonl"));
    const { branch } = options;
    const childContext: SessionContext = {
      ...base,
      ...(branch === undefined
        ? {}
        : { sessionManager: { ...base.sessionManager, getBranch: () => branch(child) } }),
      agent: { kind: "sub", id: "task-child" },
      taskDepth: 1,
    };
    roster.push(
      {
        id: "worker",
        kind: "main",
        session: worker.context,
        sessionFile: worker.context.sessionManager.getSessionFile() ?? null,
      },
      {
        id: "task-child",
        kind: "sub" as const,
        parentId: options.verified ? "worker" : "missing-parent",
        session: childContext,
        sessionFile: childContext.sessionManager.getSessionFile() ?? null,
      }
    );

    const file = promptPath(worker);
    await writeArmManifest(worker, file, undefined, [
      { experiment: "trial", arm: options.arm, text: options.passage },
    ]);
    process.env.LEGION_SYSTEM_PROMPT_ARMS_FILE = `${file}.arms.json`;
    await worker.start();
    await hook(child.handlers, "session_start")({}, childContext);
    return { worker, child, childContext, rootSessionId };
  }

  const storedBranch = (
    reads: Map<string, number>,
    walks = new Map<string, number>()
  ): readonly unknown[] => {
    const typed = (id: string, type: string, fields: Record<string, unknown>) =>
      Object.defineProperty({ ...fields, id }, "type", {
        enumerable: true,
        get: () => {
          walks.set(id, (walks.get(id) ?? 0) + 1);
          return type;
        },
      });
    const journal = (id: string, data: unknown) => {
      const record = JSON.stringify(data);
      return Object.defineProperty(typed(id, "custom", { customType: "experiments" }), "data", {
        enumerable: true,
        get: () => {
          reads.set(id, (reads.get(id) ?? 0) + 1);
          return JSON.parse(record);
        },
      });
    };
    const reply = (id: string) =>
      typed(id, "message", {
        message: { role: "assistant", content: [{ type: "text", text: "Done." }] },
      });
    return [
      reply("m0"),
      journal("j1", { v: 1, live: { issueKey: null, ancestry: "unverified" } }),
      reply("m2"),
      journal("j3", {
        v: 1,
        live: {
          experiment: "earlier",
          issueKey: "REPO-7",
          arm: "current",
          intendedArm: "rewrite",
          intendedText: "Earlier trial instructions.",
          surface: "system_prompt",
        },
      }),
      reply("m4"),
    ];
  };

  test("prepares a separate trial block and journals intent for the authenticated native root", async () => {
    const pane = await authenticatedRoot();
    expect(experimentEntries(pane)).toEqual([]);

    const beforeAgentStart = hook(pane.handlers, "before_agent_start");
    let rewound = false;
    const liveContext = {
      ...pane.context,
      sessionManager: {
        ...pane.context.sessionManager,
        getBranch: () => (rewound ? [] : pane.entries),
      },
    };
    await beforeAgentStart(preparation(), sessionContext("ses_trial_other"));
    expect(experimentEntries(pane)).toEqual([]);

    expect(await beforeAgentStart(preparation(), liveContext)).toEqual({
      systemPrompt: ["Role instructions.", "Trial instructions.", activeClaim],
      replaceSystemPromptPrefix: true,
    });
    const withoutWireHook = experimentEntries(pane);
    const providerRequest = hook(pane.handlers, "before_provider_request");
    await providerRequest({ payload: { instructions: "Role instructions only." } }, pane.context);
    expect(withoutWireHook).toEqual([
      {
        type: "custom",
        customType: "experiments",
        data: {
          v: 1,
          live: {
            experiment: "trial",
            issueKey: "REPO-43",
            arm: "new",
            intendedText: "Trial instructions.",
            surface: "system_prompt",
          },
        },
      },
    ]);

    expect(experimentEntries(pane)).toEqual(withoutWireHook);
    await providerRequest(request, pane.context);
    await beforeAgentStart(preparation(), liveContext);
    expect(experimentEntries(pane)).toEqual(withoutWireHook);
    rewound = true;
    await beforeAgentStart(preparation(), liveContext);
    expect(experimentEntries(pane)).toEqual([...withoutWireHook, ...withoutWireHook]);
  });

  test("prepares ordinary /new without a trial append and preserves the repository's quotation", async () => {
    const launchId = "ses_trial_before_new";
    const replacementId = "ses_trial_after_new";
    const pane = await claimPane({ role: "implementer", sessionId: launchId });
    const file = promptPath(pane);
    await writeArmManifest(pane, file);
    process.env.LEGION_SYSTEM_PROMPT_ARMS_FILE = `${file}.arms.json`;

    let currentId = launchId;
    const context: SessionContext = {
      ...pane.context,
      sessionManager: {
        ...pane.context.sessionManager,
        getSessionId: () => currentId,
        getSessionFile: () => path.join(pane.stateDir, `${currentId}.jsonl`),
      },
    };
    await hook(pane.handlers, "session_start")({ type: "session_start" }, context);
    await hook(pane.handlers, "before_agent_start")(preparation(), context);
    const beforeNew = experimentEntries(pane);
    const previousSessionFile = context.sessionManager.getSessionFile();
    const beforeSwitch = (await pane.handlers.get("session_before_switch")?.(
      { type: "session_before_switch", reason: "new" },
      context
    )) as { cancel?: boolean } | undefined;
    expect(beforeSwitch?.cancel ?? false).toBe(false);
    currentId = replacementId;
    await hook(pane.handlers, "session_switch")(
      { type: "session_switch", reason: "new", previousSessionFile },
      context
    );

    const ordinary = [
      "Host policy.",
      `<project-context>\nRepository policy quotes the trial:\n\n${passage}\n</project-context>\n\n${prompt}`,
      "Runtime policy is independent.",
    ];
    const prepared = (await hook(pane.handlers, "before_agent_start")(
      preparation(ordinary),
      context
    )) as { systemPrompt?: readonly string[]; replaceSystemPromptPrefix?: boolean } | undefined;
    expect(experimentEntries(pane)).toEqual(beforeNew);
    expect(prepared?.systemPrompt ?? ordinary).toEqual([
      "Host policy.",
      "<project-context>\nRepository policy quotes the trial:\n\nTrial instructions.\n</project-context>\n\nRole instructions.",
      "Runtime policy is independent.",
    ]);
    expect(prepared?.replaceSystemPromptPrefix).toBe(true);
  });

  test.each(["main", "sub"] as const)(
    "clears an old trial prefix when a %s transcript reopens without a trial binding",
    async (kind) => {
      const fixture = await createPi({ bindEnvoy: false });
      legionExtension(fixture.pi);
      const base = ["Ordinary system policy."];
      const ordinary = sessionContext(`ses_reopened_${kind}`);
      const context: SessionContext = {
        ...ordinary,
        agent: { kind },
        sessionManager: {
          ...ordinary.sessionManager,
          getBranch: () => [
            {
              type: "custom",
              customType: "experiments",
              data: {
                v: 1,
                live: {
                  experiment: "trial",
                  issueKey: "REPO-43",
                  arm: "rewrite",
                  intendedText: passage,
                  surface: "system_prompt",
                },
              },
            },
          ],
        },
      };
      const result = await hook(fixture.handlers, "before_agent_start")(preparation(base), context);
      expect(result).toEqual({ systemPrompt: base, replaceSystemPromptPrefix: true });
      expect(experimentEntries(fixture)).toEqual([]);
    }
  );

  test("does not open the arm manifest if the daemon refuses the boot token", async () => {
    const pane = await claimPane({
      role: "implementer",
      register: () => Response.json({ error: "invalid boot token" }, { status: 403 }),
    });
    await writeFile(promptPath(pane), prompt);
    const manifest = `${promptPath(pane)}.arms.json`;
    await writeFile(manifest, "not JSON");
    process.env.LEGION_SYSTEM_PROMPT_ARMS_FILE = manifest;

    const { warnings } = await loggedWarnings(async () => {
      await expect(pane.start()).rejects.toThrow("process would exit");
    });
    expect(warnings.filter((warning) => warning.message.includes("arm manifest"))).toEqual([]);
    expect(experimentEntries(pane)).toEqual([]);
  });

  test("does not open the arm manifest if the session changes during registration", async () => {
    let sessionId = "ses_trial_registering";
    const pane = await claimPane({
      role: "implementer",
      sessionId,
      register: () => {
        sessionId = "ses_trial_replacement";
        return Response.json(pane.registration);
      },
    });
    await writeFile(promptPath(pane), prompt);
    const manifest = `${promptPath(pane)}.arms.json`;
    await writeFile(manifest, "not JSON");
    process.env.LEGION_SYSTEM_PROMPT_ARMS_FILE = manifest;
    const context = {
      ...pane.context,
      sessionManager: { ...pane.context.sessionManager, getSessionId: () => sessionId },
    };

    const { warnings } = await loggedWarnings(async () =>
      hook(pane.handlers, "session_start")({}, context)
    );
    expect(sessionId).toBe("ses_trial_replacement");
    expect(warnings.filter((warning) => warning.message.includes("arm manifest"))).toEqual([]);
    expect(experimentEntries(pane)).toEqual([]);
  });

  test("rejects an otherwise valid arm manifest at another claim's path", async () => {
    const pane = await claimPane({ role: "implementer", sessionId: "ses_trial_wrong_owner" });
    const other = promptPath(pane, roleToken("omp", "REPO-44", "implementer"));
    await writeArmManifest(pane, other);
    process.env.LEGION_SYSTEM_PROMPT_ARMS_FILE = `${other}.arms.json`;
    await pane.start();

    await hook(pane.handlers, "before_agent_start")(preparation(), pane.context);
    await hook(pane.handlers, "before_provider_request")(request, pane.context);
    expect(experimentEntries(pane)).toEqual([]);
  });

  test.each([
    ["claim", { claim: roleToken("omp", "REPO-43", "reviewer") }],
    ["generation", { generation: 1 }],
    ["issue", { issue: "REPO-44" }],
  ] as const)(
    "rejects a manifest with a different %s at the authenticated claim's path",
    async (_field, override) => {
      const pane = await claimPane({
        role: "implementer",
        issue: "REPO-43",
        sessionId: "ses_trial_wrong_binding",
      });
      const file = promptPath(pane);
      await writeArmManifest(pane, file, override);
      process.env.LEGION_SYSTEM_PROMPT_ARMS_FILE = `${file}.arms.json`;
      await pane.start();

      await hook(pane.handlers, "before_agent_start")(preparation(), pane.context);
      await hook(pane.handlers, "before_provider_request")(request, pane.context);
      expect(experimentEntries(pane)).toEqual([]);
    }
  );

  test.each([
    ["current", "current", "Read the current passage.", true],
    ["rewrite", "rewrite", "Read the rewritten passage.", true],
    ["fileless rewrite", "rewrite", "", true],
    ["unverified ancestry", "rewrite", "Read the rewritten passage.", false],
  ] as const)(
    "prepares and journals the Task child for %s",
    async (_case, arm, passage, verified) => {
      const { worker, child, childContext, rootSessionId } = await taskChildTrial({
        arm,
        passage,
        verified,
      });

      const ordinaryPrompt = ["Task child instructions."];
      const beforeAgentStart = hook(child.handlers, "before_agent_start");
      const prepared = (await beforeAgentStart(
        { prompt: "Read the repository.", systemPrompt: ordinaryPrompt },
        childContext
      )) as { systemPrompt: readonly string[]; replaceSystemPromptPrefix?: boolean } | undefined;
      const providerPrompt = prepared?.systemPrompt ?? ordinaryPrompt;
      expect(prepared).toEqual(
        verified
          ? {
              systemPrompt: [
                "Task child instructions.",
                ...(passage ? [passage] : []),
                "Live instruction trial claim is active.",
              ],
              replaceSystemPromptPrefix: true,
            }
          : undefined
      );
      expect(ordinaryPrompt).toEqual(["Task child instructions."]);
      expect(experimentEntries(child)).toEqual([]);

      await hook(child.handlers, "before_provider_request")(
        { payload: { instructions: providerPrompt.join("\n\n") } },
        childContext
      );
      expect(experimentEntries(worker)).toEqual([]);
      expect(experimentEntries(child)).toEqual([
        {
          type: "custom",
          customType: "experiments",
          data: {
            v: 1,
            live: verified
              ? {
                  ancestry: "verified",
                  rootSessionId,
                  issueKey: "REPO-43",
                  experiment: "trial",
                  arm,
                  intendedText: passage,
                  surface: "system_prompt",
                }
              : { ancestry: "unverified", rootSessionId, issueKey: null },
          },
        },
      ]);
      if (verified) {
        const accepted = experimentEntries(child);
        const rewound = {
          ...childContext,
          sessionManager: { ...childContext.sessionManager, getBranch: () => [] },
        };
        await beforeAgentStart(
          { prompt: "Try another branch.", systemPrompt: ordinaryPrompt },
          rewound
        );
        await hook(child.handlers, "before_provider_request")({}, rewound);
        expect(experimentEntries(child)).toEqual([...accepted, ...accepted]);
      }
    }
  );

  test.each([
    ["verified", true],
    ["unverified", false],
  ] as const)(
    "a Task child with %s ancestry whose host moves to another session while its trial lineage resolves prepares, reads and journals nothing",
    async (_case, verified) => {
      const { worker, child, childContext } = await taskChildTrial({
        arm: "rewrite",
        passage: "Read the rewritten passage.",
        verified,
      });
      let moved = false;
      const resolveChild = TrialPromptLineage.prototype.resolveChild;
      const resolving = spyOn(TrialPromptLineage.prototype, "resolveChild").mockImplementation(
        async function (this: TrialPromptLineage, ...args) {
          const answer = await resolveChild.apply(this, args);
          moved = true;
          return answer;
        }
      );
      onTestFinished(() => {
        resolving.mockRestore();
      });
      const readOnMoved: string[] = [];
      const read =
        (member: string): (() => unknown[]) =>
        () => {
          if (moved) readOnMoved.push(member);
          return [];
        };
      const childID = childContext.sessionManager.getSessionId();
      const context: SessionContext = {
        ...childContext,
        sessionManager: {
          ...childContext.sessionManager,
          getSessionId: () => (moved ? "ses_task_trial_moved_to" : childID),
          getEntries: read("getEntries"),
          getBranch: read("getBranch"),
        },
      };

      const prepared = await hook(child.handlers, "before_agent_start")(
        { prompt: "Read the repository.", systemPrompt: ["Task child instructions."] },
        context
      );
      expect(prepared).toBeUndefined();
      expect(readOnMoved).toEqual([]);
      await hook(child.handlers, "before_provider_request")({}, childContext);
      expect(experimentEntries(child)).toEqual([]);
      expect(experimentEntries(worker)).toEqual([]);
    }
  );

  const journaled = (data: unknown): AppendedEntry => ({
    type: "custom",
    customType: "experiments",
    data,
  });
  const rootIntent = {
    v: 1,
    live: {
      experiment: "trial",
      issueKey: "REPO-43",
      arm: "new",
      intendedText: passage,
      surface: "system_prompt",
    },
  };

  function resumedFromCut(
    manager: SessionContext["sessionManager"],
    history: readonly HostEntry[],
    appended: () => readonly HostEntry[]
  ): { readonly sessionManager: SessionContext["sessionManager"]; readonly loads: () => number } {
    let loads = 0;
    const whole = () => [...history, ...appended()];
    const behindCut = () => {
      if (loads === 0) {
        throw new TestSessionHistoryNotLoadedError("read the entries before the cut");
      }
      return whole();
    };
    return {
      loads: () => loads,
      sessionManager: {
        ...manager,
        getBranch: behindCut,
        getEntries: behindCut,
        isHistoryLoaded: () => loads > 0,
        loadHistory: async () => {
          loads += 1;
        },
        readReducer: (reducer, query) => {
          if (loads > 0) {
            return reducer.read(foldReducer(reducer, whole(), whole()), Date.now(), query);
          }
          const folded = foldReducer(reducer, history, history);
          const state: unknown = JSON.parse(
            JSON.stringify(reducer.bound?.(folded, Date.now()) ?? folded)
          );
          if (!reducer.validate(state)) throw new Error(`${reducer.id} refused its record`);
          for (const entry of appended()) reducer.step(state, entry, { onPath: true });
          return reducer.read(state, Date.now(), query);
        },
      },
    };
  }

  test.each(["main", "sub"] as const)(
    "a %s session resumed from its newest compaction finds a trial policy prepared before the cut, as a full read does",
    async (kind) => {
      const fixture = await createPi({ bindEnvoy: false });
      legionExtension(fixture.pi);
      const beforeAgentStart = hook(fixture.handlers, "before_agent_start");
      const base = ["Ordinary system policy."];
      const unverified = journaled({ v: 1, live: { issueKey: null, ancestry: "unverified" } });
      for (const [history, expected] of [
        [
          [journaled(rootIntent), unverified],
          { systemPrompt: base, replaceSystemPromptPrefix: true },
        ],
        [[unverified], undefined],
      ] as const) {
        const reopened = sessionContext(`ses_compacted_${kind}`);
        const full: SessionContext = {
          ...reopened,
          agent: { kind },
          sessionManager: { ...reopened.sessionManager, getBranch: () => [...history] },
        };
        const partial: SessionContext = {
          ...reopened,
          agent: { kind },
          sessionManager: resumedFromCut(reopened.sessionManager, history, () => fixture.entries)
            .sessionManager,
        };
        await expect(beforeAgentStart(preparation(base), full)).resolves.toEqual(expected);
        await expect(beforeAgentStart(preparation(base), partial)).resolves.toEqual(expected);
      }
      expect(experimentEntries(fixture)).toEqual([]);
    }
  );

  test("an authenticated root resumed from its newest compaction journals its intent as a full read does, loading the older entries for an intent the window displaced", async () => {
    const pane = await claimPane({
      role: "implementer",
      issue: "REPO-43",
      sessionId: "ses_trial_compacted",
    });
    const file = promptPath(pane);
    await writeArmManifest(pane, file);
    process.env.LEGION_SYSTEM_PROMPT_ARMS_FILE = `${file}.arms.json`;
    await pane.start();
    const beforeAgentStart = hook(pane.handlers, "before_agent_start");
    const prepared = {
      systemPrompt: [prompt, passage, activeClaim],
      replaceSystemPromptPrefix: true,
    };
    const children = Array.from({ length: 16 }, (_, index) =>
      journaled({
        v: 1,
        live: { issueKey: null, ancestry: "unverified", rootSessionId: `ses_child_${index}` },
      })
    );
    const reorderedIntent = {
      live: {
        surface: "system_prompt",
        intendedText: passage,
        arm: "new",
        issueKey: "REPO-43",
        experiment: "trial",
      },
      v: 1,
    };
    for (const { history, appends, loads } of [
      { history: [journaled(reorderedIntent)], appends: 0, loads: 0 },
      { history: [journaled(rootIntent), ...children], appends: 0, loads: 1 },
      { history: children, appends: 1, loads: 0 },
    ]) {
      for (const read of ["full", "partial"] as const) {
        const mark = pane.entries.length;
        const appended = () => pane.entries.slice(mark);
        const resumed = resumedFromCut(pane.context.sessionManager, history, appended);
        const context: SessionContext = {
          ...pane.context,
          sessionManager:
            read === "full"
              ? {
                  ...pane.context.sessionManager,
                  getBranch: () => [...history, ...appended()],
                }
              : resumed.sessionManager,
        };
        await expect(beforeAgentStart(preparation(), context)).resolves.toEqual(prepared);
        await expect(beforeAgentStart(preparation(), context)).resolves.toEqual(prepared);
        expect(appended()).toEqual(Array.from({ length: appends }, () => journaled(rootIntent)));
        if (read === "partial") expect(resumed.loads()).toBe(loads);
      }
    }
  });

  test("an authenticated root whose host moves to another session while its intent's older entries load prepares no prompt and journals nothing into the session it moved to", async () => {
    const pane = await claimPane({
      role: "implementer",
      issue: "REPO-43",
      sessionId: "ses_trial_compacted_moved",
    });
    const file = promptPath(pane);
    await writeArmManifest(pane, file);
    process.env.LEGION_SYSTEM_PROMPT_ARMS_FILE = `${file}.arms.json`;
    await pane.start();
    const beforeAgentStart = hook(pane.handlers, "before_agent_start");
    const children = Array.from({ length: 16 }, (_, index) =>
      journaled({
        v: 1,
        live: { issueKey: null, ancestry: "unverified", rootSessionId: `ses_child_${index}` },
      })
    );
    const mark = pane.entries.length;
    const appended = () => pane.entries.slice(mark);
    const resumed = resumedFromCut(
      pane.context.sessionManager,
      [journaled(rootIntent), ...children],
      appended
    );
    let moved = false;
    const asked = resumed.sessionManager;
    const readAsked = asked.readReducer;
    if (readAsked === undefined) throw new Error("the resumed stand-in reads no reducer");
    const context: SessionContext = {
      ...pane.context,
      sessionManager: {
        ...asked,
        getSessionId: () => (moved ? "ses_trial_moved_to" : asked.getSessionId()),
        loadHistory: async (reason) => {
          await asked.loadHistory?.(reason);
          moved = true;
        },
        readReducer: (reducer, query) =>
          moved
            ? reducer.read(foldReducer(reducer, [], []), Date.now(), query)
            : readAsked(reducer, query),
      },
    };
    await expect(beforeAgentStart(preparation(), context)).resolves.toBeUndefined();
    expect(resumed.loads()).toBe(1);
    expect(appended()).toEqual([]);
  });

  test("an authenticated root whose host moves to another session after its intent's older entries load, before its journal resumes, prepares no prompt and journals nothing into the session it moved to", async () => {
    const pane = await claimPane({
      role: "implementer",
      issue: "REPO-43",
      sessionId: "ses_trial_compacted_left",
    });
    const file = promptPath(pane);
    await writeArmManifest(pane, file);
    process.env.LEGION_SYSTEM_PROMPT_ARMS_FILE = `${file}.arms.json`;
    await pane.start();
    const beforeAgentStart = hook(pane.handlers, "before_agent_start");
    const children = Array.from({ length: 16 }, (_, index) =>
      journaled({
        v: 1,
        live: { issueKey: null, ancestry: "unverified", rootSessionId: `ses_child_${index}` },
      })
    );
    const mark = pane.entries.length;
    const appended = () => pane.entries.slice(mark);
    const resumed = resumedFromCut(
      pane.context.sessionManager,
      [journaled(rootIntent), ...children],
      appended
    );
    let moved = false;
    const asked = resumed.sessionManager;
    const readAsked = asked.readReducer;
    if (readAsked === undefined) throw new Error("the resumed stand-in reads no reducer");
    const context: SessionContext = {
      ...pane.context,
      sessionManager: {
        ...asked,
        getSessionId: () => (moved ? "ses_trial_left_for" : asked.getSessionId()),
        readReducer: (reducer, query) => {
          if (resumed.loads() === 0) return readAsked(reducer, query);
          if (reducer.id === "pi-legion.trial-journal") {
            queueMicrotask(() => {
              moved = true;
            });
          }
          return reducer.read(foldReducer(reducer, [], []), Date.now(), query);
        },
      },
    };
    await expect(beforeAgentStart(preparation(), context)).resolves.toBeUndefined();
    expect(resumed.loads()).toBe(1);
    expect(appended()).toEqual([]);
  });

  test("a Task child resumed from its newest compaction journals its trial record as a full read does", async () => {
    const roster = testAgentRoster();
    const registry = { list: () => roster };
    const globalRegistry = spyOn(hostAgentRegistryMock.AgentRegistry, "global").mockReturnValue(
      registry
    );
    onTestFinished(() => {
      globalRegistry.mockRestore();
    });
    const rootSessionId = "ses_compacted_trial_worker";
    const worker = await claimPane({
      role: "implementer",
      issue: "REPO-43",
      sessionId: rootSessionId,
    });
    const child = await createPi({ bindEnvoy: false });
    legionExtension(child.pi);
    const childContext: SessionContext = {
      ...sessionContext("ses_compacted_trial_child", path.join(worker.stateDir, "child.jsonl")),
      agent: { kind: "sub", id: "task-child" },
      taskDepth: 1,
    };
    roster.push(
      {
        id: "worker",
        kind: "main",
        session: worker.context,
        sessionFile: worker.context.sessionManager.getSessionFile() ?? null,
      },
      {
        id: "task-child",
        kind: "sub",
        parentId: "worker",
        session: childContext,
        sessionFile: childContext.sessionManager.getSessionFile() ?? null,
      }
    );
    const file = promptPath(worker);
    await writeArmManifest(worker, file);
    process.env.LEGION_SYSTEM_PROMPT_ARMS_FILE = `${file}.arms.json`;
    await worker.start();
    await hook(child.handlers, "session_start")({}, childContext);

    const record = { v: 1, live: { ...rootIntent.live, rootSessionId, ancestry: "verified" } };
    const childPrompt = ["Task child instructions."];
    const prepared = {
      systemPrompt: [...childPrompt, passage, activeClaim],
      replaceSystemPromptPrefix: true,
    };
    for (const { history, appends } of [
      {
        history: [
          journaled({ live: { ancestry: "verified", rootSessionId, ...rootIntent.live }, v: 1 }),
        ],
        appends: 0,
      },
      { history: [journaled(rootIntent)], appends: 1 },
    ]) {
      for (const read of ["full", "partial"] as const) {
        const mark = child.entries.length;
        const appended = () => child.entries.slice(mark);
        const context: SessionContext = {
          ...childContext,
          sessionManager:
            read === "full"
              ? { ...childContext.sessionManager, getBranch: () => [...history, ...appended()] }
              : resumedFromCut(childContext.sessionManager, history, appended).sessionManager,
        };
        await expect(
          hook(child.handlers, "before_agent_start")(
            { prompt: "Read the repository.", systemPrompt: childPrompt },
            context
          )
        ).resolves.toEqual(prepared);
        const providerRequest = hook(child.handlers, "before_provider_request");
        await expect(
          providerRequest(
            { payload: { instructions: prepared.systemPrompt.join("\n\n") } },
            context
          )
        ).resolves.toBeUndefined();
        await expect(providerRequest({}, context)).resolves.toBeUndefined();
        expect(appended()).toEqual(Array.from({ length: appends }, () => journaled(record)));
      }
    }
    expect(experimentEntries(worker)).toEqual([]);
  });

  test("a Task child's model requests read each journal entry's data once, also after the branch moves, and walk only what the branch gained", async () => {
    const reads = new Map<string, number>();
    const walks = new Map<string, number>();
    const stored = storedBranch(reads, walks);
    let moved: unknown[] = [];
    const { child, childContext } = await taskChildTrial({
      arm: "rewrite",
      passage: "Read the rewritten passage.",
      verified: true,
      branch: (pane) => [...stored, ...moved, ...pane.entries],
    });
    await hook(child.handlers, "before_agent_start")(
      { prompt: "Read the repository.", systemPrompt: ["Task child instructions."] },
      childContext
    );
    const providerRequest = hook(child.handlers, "before_provider_request");
    await providerRequest(request, childContext);
    const walked = new Map(walks);
    await providerRequest(request, childContext);

    expect(walks).toEqual(walked);
    moved = [
      {
        type: "message",
        id: "m5",
        message: { role: "assistant", content: [{ type: "text", text: "Another branch." }] },
      },
    ];
    await providerRequest(request, childContext);

    expect(experimentEntries(child)).toHaveLength(1);
    expect(reads).toEqual(
      new Map([
        ["j1", 1],
        ["j3", 1],
      ])
    );
  });

  test("an authenticated root's turn starts read each journal entry's data once and walk only what the branch gained", async () => {
    const reads = new Map<string, number>();
    const walks = new Map<string, number>();
    const stored = storedBranch(reads, walks);
    const pane = await authenticatedRoot();
    const context = {
      ...pane.context,
      sessionManager: {
        ...pane.context.sessionManager,
        getBranch: () => [...stored, ...pane.entries],
      },
    };
    const beforeAgentStart = hook(pane.handlers, "before_agent_start");
    await beforeAgentStart(preparation(), context);
    const walked = new Map(walks);
    await beforeAgentStart(preparation(), context);

    expect(walks).toEqual(walked);
    expect(experimentEntries(pane)).toHaveLength(1);
    expect(reads).toEqual(
      new Map([
        ["j1", 1],
        ["j3", 1],
      ])
    );
  });

  test("a session with no trial reads each journal entry's data once across its turn starts, and walks only what the branch gained", async () => {
    const reads = new Map<string, number>();
    const walks = new Map<string, number>();
    const stored = storedBranch(reads, walks);
    const fixture = await createPi({ bindEnvoy: false });
    legionExtension(fixture.pi);
    const base = sessionContext("ses_no_trial_turns");
    const context: SessionContext = {
      ...base,
      sessionManager: { ...base.sessionManager, getBranch: () => [...stored] },
    };
    const beforeAgentStart = hook(fixture.handlers, "before_agent_start");
    expect(await beforeAgentStart(preparation(), context)).toBeUndefined();
    const walked = new Map(walks);
    expect(await beforeAgentStart(preparation(), context)).toBeUndefined();

    expect(walks).toEqual(walked);
    expect(reads).toEqual(
      new Map([
        ["j1", 1],
        ["j3", 1],
      ])
    );
  });
});

const isRoleSetPath = (path: string): boolean =>
  path === "/v1/roles/set" || path === "/v1/roles/set-if-holder";

async function firstTurn(pane: ClaimPane): Promise<void> {
  const agentStart = pane.handlersFor("agent_start").at(-1);
  if (agentStart === undefined) throw new Error("the entry registered no agent_start handler");
  await agentStart({}, pane.context);
  const claimed = (): boolean =>
    pane.requests.some(
      (request) =>
        isRoleSetPath(request.path) &&
        typeof request.body === "object" &&
        request.body !== null &&
        "role" in request.body &&
        request.body.role === pane.claimToken
    );
  await until("the session's first turn to claim its Envoy role", claimed);
}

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

describe.skipIf(skip)("Legion OMP extension", () => {
  // If this test fails because it is brittle, delete it.
  test("classifies controllers, root architects, sub-architects, phase workers, and ordinary sessions", () => {
    expect(
      classifySession({
        LEGION_ROLE: "architect",
        LEGION_TREE: "REPO-42",
        LEGION_ISSUE: "REPO-42",
      })
    ).toEqual({ kind: "root-architect", tree: "REPO-42" });
    expect(
      classifySession({
        LEGION_ROLE: "architect",
        LEGION_TREE: "REPO-42",
        LEGION_ISSUE: "REPO-43",
      })
    ).toEqual({
      kind: "phase-worker",
      role: "architect",
      tree: "REPO-42",
      issue: "REPO-43",
    });
    expect(classifySession({ LEGION_CONTROLLER: "1" })).toEqual({
      kind: "controller",
    });
    expect(
      classifySession({
        LEGION_ROLE: "reviewer",
        LEGION_TREE: "REPO-42",
        LEGION_ISSUE: "REPO-43",
      })
    ).toEqual({
      kind: "phase-worker",
      role: "reviewer",
      tree: "REPO-42",
      issue: "REPO-43",
    });
    const checker = classifySession({
      LEGION_ROLE: "checker",
      LEGION_TREE: "REPO-42",
      LEGION_ISSUE: "REPO-43",
    });
    expect(checker).toEqual({
      kind: "phase-worker",
      role: "checker",
      tree: "REPO-42",
      issue: "REPO-43",
    });
    expect(classifySession({})).toEqual({ kind: "not-legion" });
  });
  // If this test fails because it is brittle, delete it.
  test("rejects a LEGION_ROLE outside the issue-role grammar", () => {
    expect(() => classifySession({ LEGION_ROLE: "Explorer", LEGION_TREE: "REPO-42" })).toThrow(
      'LEGION_ROLE "Explorer" is not an issue role'
    );
    expect(() => classifySession({ LEGION_ROLE: "invalid_role", LEGION_TREE: "REPO-42" })).toThrow(
      'LEGION_ROLE "invalid_role" is not an issue role'
    );
  });
  test("rejects a session launched with both controller and tree markers", () => {
    expect(() =>
      classifySession({
        LEGION_CONTROLLER: "1",
        LEGION_CONTROLLER_SECRET: CONTROLLER_SECRET,
        LEGION_TREE: "REPO-42",
      })
    ).toThrow("both controller and tree launch markers");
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
      sessionReducers: new Map(),
      roleClaim: {
        instances: [],
        managedSessions: new Set(),
        regained: undefined,
        controllerProcess: false,
      },
      injectedUserTurns: new Map(),
      bootstrappedSession: { file: undefined },
      startupTurn: undefined,
    });

    test("a worker whose process has no Envoy plugin logs one line naming @sjawhar/pi-envoy, the version it needs and none, exits, and claims nothing", async () => {
      const pane = await claimPane({ role: "implementer", bindEnvoy: false });

      const lines = await errorsLogged(() =>
        expect(pane.start()).rejects.toThrow("process would exit")
      );

      expect(pane.exits).toEqual([1]);
      expect(lines).toHaveLength(1);
      expect(lines[0]).toContain("@sjawhar/pi-envoy");
      expect(lines[0]).toContain(`interface version ${ENVOY_PLUGIN_INTERFACE_VERSION}`);
      expect(lines[0]).toContain("found none");
      expect(daemonRequests(pane.requests)).toEqual([]);
      expect(pane.tools.find((tool) => tool.name === "legion")).toBeUndefined();
    });

    test("a worker beside an Envoy plugin at another interface version logs one line naming both versions and exits", async () => {
      const pane = await claimPane({ role: "implementer", bindEnvoy: false });
      const other = ENVOY_PLUGIN_INTERFACE_VERSION + 1;
      store[ENVOY_PLUGIN_INTERFACE_KEY] = foreignInterface(
        other,
        "file:///plugins/pi-envoy-next/dist/envoy.js"
      );

      const lines = await errorsLogged(() =>
        expect(pane.start()).rejects.toThrow("process would exit")
      );

      expect(pane.exits).toEqual([1]);
      expect(lines).toHaveLength(1);
      expect(lines[0]).toContain("@sjawhar/pi-envoy");
      expect(lines[0]).toContain(`interface version ${ENVOY_PLUGIN_INTERFACE_VERSION}`);
      expect(lines[0]).toContain(`found version ${other}`);
      expect(lines[0]).toContain("file:///plugins/pi-envoy-next/dist/envoy.js");
      expect(daemonRequests(pane.requests)).toEqual([]);
    });

    test("a worker refuses deployed v10 without a reducer map before claiming or exposing its tool", async () => {
      const pane = await claimPane({ role: "implementer", bindEnvoy: false });
      const from = "file:///plugins/pi-envoy-v10/dist/envoy.js";
      const foreign = { ...foreignInterface(10, from) };
      Reflect.deleteProperty(foreign, "sessionReducers");
      store[ENVOY_PLUGIN_INTERFACE_KEY] = foreign;

      const lines = await errorsLogged(() =>
        expect(pane.start()).rejects.toThrow("process would exit")
      );

      expect(pane.exits).toEqual([1]);
      expect(lines).toHaveLength(1);
      expect(lines[0]).toContain(`interface version ${ENVOY_PLUGIN_INTERFACE_VERSION}`);
      expect(lines[0]).toContain("found version 10");
      expect(lines[0]).toContain(from);
      expect(daemonRequests(pane.requests)).toEqual([]);
      expect(pane.tools.find((tool) => tool.name === "legion")).toBeUndefined();
      expect(store[ENVOY_PLUGIN_INTERFACE_KEY]).toBe(foreign);
      expect(Object.hasOwn(foreign, "sessionReducers")).toBe(false);
    });

    test("a worker beside the pre-split @sjawhar/pi-legion-envoy logs one line naming both entries and the uninstall, and exits", async () => {
      const pane = await claimPane({ role: "implementer" });
      store[LEGACY_LEGION_LOADED_KEY] = "file:///plugins/pi-legion-envoy/dist/legion.js";

      const lines = await errorsLogged(() =>
        expect(pane.start()).rejects.toThrow("process would exit")
      );

      expect(pane.exits).toEqual([1]);
      expect(lines).toHaveLength(1);
      expect(lines[0]).toContain("file:///plugins/pi-legion-envoy/dist/legion.js");
      expect(lines[0]).toContain("uninstall @sjawhar/pi-legion-envoy");
      expect(lines[0]).toContain(import.meta.dir);
      expect(daemonRequests(pane.requests)).toEqual([]);
    });

    test("the launched controller is checked too", async () => {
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
  test("/legion-claim-controller in a phase worker's pane calls no daemon route and does not exit", async () => {
    const goldenState = JSON.parse(
      await readFile(
        path.join(import.meta.dir, "../../contracts/fixtures/daemon-api/state.json"),
        "utf8"
      )
    );
    const pane = await bootPane({
      role: "implementer",
      sessionId: "ses_worker",
      extraRoutes: (url) =>
        url.pathname === "/legion/v1/state"
          ? Response.json({ ...goldenState, daemon: { ...goldenState.daemon, project: "OMP" } })
          : undefined,
    });
    expect(pane.exits).toEqual([]);
    const booted = pane.requests.length;
    const claimCommand = pane.commands.find(
      (command) => command.name === "legion-claim-controller"
    );
    if (claimCommand === undefined) throw new Error("controller claim command was not registered");

    const refusal = await claimCommand.handler("", commandContext(pane.context)).then(
      () => undefined,
      (error: unknown) => error
    );
    expect(daemonRequests(pane.requests.slice(booted))).toEqual([]);
    expect(pane.exits).toEqual([]);
    expect(String(refusal)).toContain(
      "LEGION_CONTROLLER_SECRET or LEGION_CONTROLLER_SECRET_FILE is required to claim the controller."
    );
  });
  test("a claim registers, reports ready, measures nothing, and takes its Envoy role at the session's first turn", async () => {
    const calls: string[] = [];
    const pane = await bootPane({
      role: "tester",
      sessionId: "ses_worker",
      promptAgents: ["deep-worker", "oracle"],
      agentsExposed: true,
      capabilityHost: () => recordingCapabilityHost(calls),
    });

    expect(daemonRequests(pane.requests)).toEqual([
      {
        path: "/legion/v1/claims/register",
        body: {
          bootToken: pane.bootToken,
          sessionId: "ses_worker",
          ompSessionFile: "/tmp/ses_worker.jsonl",
          agentId: "ses_worker",
          pluginContract: PLUGIN_CONTRACT,
        },
      },
      {
        path: "/legion/v1/claims/ready",
        body: {
          claimToken: pane.claimToken,
          sessionId: "ses_worker",
          secret: pane.registration.secret,
          generation: pane.registration.generation,
        },
      },
    ]);
    expect(pane.requests.some((request) => isRoleSetPath(request.path))).toBe(false);

    await firstTurn(pane);

    const roleClaimBody = {
      session_id: "ses_worker",
      role: pane.claimToken,
      client_instance_id: registeredClientInstance(pane.requests, "ses_worker"),
    };
    const paths = pane.requests.map((request) => request.path);
    const roleClaim = pane.requests.findIndex(
      (request) =>
        request.path === "/v1/roles/set" &&
        JSON.stringify(request.body) === JSON.stringify(roleClaimBody)
    );
    expect(roleClaim).toBeGreaterThan(paths.indexOf("/legion/v1/claims/register"));
    expect(roleClaim).toBeGreaterThan(paths.indexOf("/legion/v1/claims/ready"));
    expect(pane.exits).toEqual([]);
    expect(calls).toEqual([]);
  });

  test("a claim whose registration replaces a session names it as the role claim's previous_session_id", async () => {
    let answer: Record<string, unknown> = {};
    const pane = await claimPane({
      role: "tester",
      sessionId: "ses_worker_after",
      register: () => Response.json(answer),
    });
    answer = { ...pane.registration, replaces: "ses_worker_before" };
    await pane.start();
    await firstTurn(pane);

    const roleClaims = pane.requests.filter((request) => request.path === "/v1/roles/set");
    expect(roleClaims.map((request) => request.body)).toEqual([
      {
        session_id: "ses_worker_after",
        role: pane.claimToken,
        previous_session_id: "ses_worker_before",
        client_instance_id: registeredClientInstance(pane.requests, "ses_worker_after"),
      },
    ]);
    expect(pane.exits).toEqual([]);
  });

  // If this test fails because it is brittle, delete it.
  test("every daemon request of a pane states this build's own daemon API contract", async () => {
    const stated: { readonly path: string; readonly contract: string | null }[] = [];
    const pane = await bootPane({
      role: "tester",
      sessionId: "ses_worker",
      extraRoutes: (url, _body, init) => {
        if (url.pathname.startsWith("/legion/")) {
          stated.push({
            path: url.pathname,
            contract: new Headers(init?.headers).get("Legion-Plugin-Contract"),
          });
        }
        return undefined;
      },
    });

    expect(pane.exits).toEqual([]);
    expect(stated.length).toBeGreaterThan(0);
    expect(stated.map((request) => request.contract)).toEqual(
      stated.map(() => String(PLUGIN_CONTRACT))
    );
  });
  test("does nothing for a session with no Legion environment markers", async () => {
    const requests: { readonly path: string }[] = [];
    process.env.ENVOY_URL = "http://envoy.test";
    delete process.env.LEGION_TREE;
    delete process.env.LEGION_ROLE;
    delete process.env.LEGION_CONTROLLER;
    delete process.env.LEGION_DAEMON_URL;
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
    const fixture = await createPi();
    legionExtension(fixture.pi);
    const sessionStart = fixture.handlers.get("session_start");
    if (sessionStart === undefined) throw new Error("session_start handler was not registered");

    await sessionStart({}, sessionContext("ses_plain"));

    expect(requests.some((request) => request.path.startsWith("/legion/"))).toBe(false);
    expect(requests.some((request) => isRoleSetPath(request.path))).toBe(false);
    expect(fixture.tools.find((tool) => tool.name === "legion")).toBeUndefined();
    expect(fixture.title.set).toEqual([]);
  });
  for (const [kind, role, issue] of [
    ["root-architect", "architect", "REPO-42"],
    ["phase-worker", "implementer", "REPO-43"],
  ] as const) {
    test(`never bootstraps, claims a role, or exits for a subagent session, even with ${kind} environment`, async () => {
      const { childFile } = await createSubagentTranscriptPaths();
      const pane = await claimPane({
        role,
        issue,
        sessionId: `ses_sub_${role}`,
        sessionFile: childFile,
      });

      await pane.start();

      expect(daemonRequests(pane.requests)).toEqual([]);
      expect(pane.requests.some((request) => isRoleSetPath(request.path))).toBe(false);
      expect(pane.exits).toEqual([]);
      expect(pane.tools.find((tool) => tool.name === "legion")).toBeUndefined();
      expect(pane.title.set).toEqual([]);
    });
  }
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

    const root = await bootPane({
      role: "architect",
      issue: "REPO-42",
      sessionId: "ses_root_sql",
      sessionFile: rootFile,
    });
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
    const pane = await claimPane({
      role: "implementer",
      sessionId: "ses_sub_lock",
      sessionFile: childFile,
      bindEnvoy: false,
      ensureOnDisk: async () => {
        publishes++;
        if (publishes === 1) throw lockError;
      },
    });
    const navigates = () => hook(pane.handlers, "session_tree")({}, pane.context);
    const warnings: string[] = [];
    const stopSink = logger.registerLogSink((entry) => {
      if (entry.level === "warn") warnings.push(JSON.stringify(entry));
    });
    let outcomes: HookOutcome[];
    try {
      outcomes = await hookOutcomes([() => pane.start(), navigates, navigates]);
    } finally {
      stopSink();
    }

    expect(outcomes).toEqual([{ value: undefined }, { value: undefined }, { value: undefined }]);
    expect(daemonRequests(pane.requests)).toEqual([]);
    expect(pane.exits).toEqual([]);
    expect(pane.tools.find((tool) => tool.name === "legion")).toBeUndefined();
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
    const pane = await claimPane({
      role: "architect",
      issue: "REPO-42",
      sessionId: "ses_roster_sub",
      sessionFile: childFile,
      ensureOnDisk: async () => {
        publishes++;
        throw sessionLockError(childFile);
      },
    });

    const outcomes = await hookOutcomes([() => pane.start()]);

    expect(outcomes).toEqual([{ value: undefined }]);
    expect(daemonRequests(pane.requests)).toEqual([]);
    expect(pane.exits).toEqual([]);
    expect(pane.tools.find((tool) => tool.name === "legion")).toBeUndefined();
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
    const pane = await bootPane({
      role: "architect",
      issue: "REPO-42",
      sessionId: "ses_roster_main",
      sessionFile: childFile,
    });

    expect(daemonRequests(pane.requests).map((request) => request.path)).toContain(
      "/legion/v1/claims/register"
    );
    expect(pane.tools.find((tool) => tool.name === "legion")).toBeDefined();
    expect(pane.exits).toEqual([]);
  });
  // If this test fails because it is brittle, delete it.
  test("throws naming the missing variable when a phase worker boots without LEGION_BOOT_TOKEN", async () => {
    const pane = await claimPane({ role: "tester" });
    delete process.env.LEGION_BOOT_TOKEN_FILE;

    await expect(pane.start()).rejects.toThrow("LEGION_BOOT_TOKEN is required for Legion");
  });
  test("boots a phase worker with the boot token read from LEGION_BOOT_TOKEN_FILE, ignoring LEGION_BOOT_TOKEN", async () => {
    const pane = await claimPane({ role: "tester" });
    process.env.LEGION_BOOT_TOKEN = "decoy";
    await pane.start();

    expect(daemonRequests(pane.requests)[0]).toMatchObject({
      path: "/legion/v1/claims/register",
      body: { bootToken: pane.bootToken },
    });
  });
  test("exits the phase worker naming LEGION_BOOT_TOKEN_FILE, never its path, when the file is unreadable, never falling back to LEGION_BOOT_TOKEN", async () => {
    const pane = await claimPane({ role: "tester" });
    process.env.LEGION_BOOT_TOKEN = "decoy";
    process.env.LEGION_BOOT_TOKEN_FILE = "/nonexistent/legion-secrets/tester";

    const refusal = await pane.start().then(
      () => undefined,
      (error: unknown) => error
    );
    expect(refusal).toBeInstanceOf(Error);
    expect((refusal as Error).message).toContain(
      "LEGION_BOOT_TOKEN_FILE names a file that could not be read (ENOENT)"
    );
    expect(Bun.inspect(refusal)).not.toContain("/nonexistent/legion-secrets/tester");
    expect(daemonRequests(pane.requests)).toEqual([]);
  });
  // If this test fails because it is brittle, delete it.
  test("a sub-architect's session start activates the legion tool and adds no other tool", async () => {
    const pane = await claimPane({ role: "architect" });
    const toolsBeforeBoot = pane.tools.length;

    await pane.start();

    expect(pane.tools.slice(toolsBeforeBoot).map((tool) => tool.name)).toEqual(["legion"]);
    expect(pane.activeTools).toContain("legion");
  });
  test("leaves the repository-scoped jj config untouched at worker boot: identity is the pane's environment, not config", async () => {
    const workspace = await createJjWorkspace();
    await setJjRepoConfig(workspace, "user.name", "Sentinel Before Boot");

    await bootPane({ role: "implementer", workspace });

    expect(await jjRepoConfig(workspace, "user.name")).toBe('user.name = "Sentinel Before Boot"');
    expect(await jjRepoConfig(workspace, "user.email")).toBe("");
  });
  // If this test fails because it is brittle, delete it.
  test("its tool_call hook refuses nothing and mints nothing for a call, in any role", async () => {
    const call = {
      toolName: "bash",
      toolCallId: "toolu_pane",
      input: { command: "jj undo", timeout: 120 },
    };
    const worker = await bootPane({ role: "implementer", sessionId: "ses_implementer_hook" });
    expect(await hook(worker.handlers, "tool_call")(call, worker.context)).toBeUndefined();
    const root = await bootPane({
      role: "architect",
      issue: "REPO-42",
      sessionId: "ses_root_hook",
    });
    expect(await hook(root.handlers, "tool_call")(call, root.context)).toBeUndefined();
    expect(daemonRequests(root.requests).map((request) => request.path)).not.toContain(
      "/legion/v1/grants"
    );
  });
  test("materializes the session transcript before the boot handshake", async () => {
    const order: string[] = [];
    const pane = await claimPane({
      role: "architect",
      issue: "REPO-42",
      sessionId: "ses_ensure_on_disk",
      ensureOnDisk: async () => {
        order.push("ensureOnDisk");
      },
      extraRoutes: (url) => {
        order.push(`fetch:${url.pathname}`);
        return undefined;
      },
    });
    await pane.start();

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

  test("an active legion tool cannot act while the worker's registration is pending", async () => {
    const registering = Promise.withResolvers<void>();
    const answer = Promise.withResolvers<Response>();
    const pane = await claimPane({
      role: "implementer",
      register: () => {
        registering.resolve();
        return answer.promise;
      },
    });
    const boot = pane.start();
    try {
      await settled("the worker's registration request", registering.promise);
      expect(pane.activeTools).toContain("legion");
      const tool = pane.tools.find((candidate) => candidate.name === "legion");
      await expect(
        tool?.execute(
          "call-unregistered",
          { op: "read_record" },
          undefined,
          undefined,
          pane.context
        )
      ).resolves.toMatchObject({
        isError: true,
        content: [
          { type: "text", text: "legion is available only to this session's registered claim" },
        ],
      });
      expect(daemonRequests(pane.requests).map((request) => request.path)).toEqual([
        "/legion/v1/claims/register",
      ]);
    } finally {
      answer.resolve(Response.json(pane.registration));
      await boot;
    }
  });

  describe("a phase worker left idle with its phase open", () => {
    const assignment = {
      message: {
        role: "user",
        attribution: "user",
        content: [{ type: "text", text: "Implement REPO-43." }],
      },
    };
    const envoyEvent = {
      message: {
        role: "custom",
        customType: "envoy-message",
        display: true,
        content: "envoy:\n  notice: CI finished",
      },
    };
    const settlingOn = (text: string, signal = new AbortController().signal) => ({
      messages: [],
      turn_id: 0,
      last_assistant_message: saying(text),
      session_id: "ses_stall",
      stop_hook_active: false,
      signal,
    });
    const refusedBy = (message: string, signal = new AbortController().signal) => ({
      messages: [],
      turn_id: 0,
      last_assistant_message: {
        role: "assistant",
        content: [],
        stopReason: "error",
        errorMessage: message,
      },
      session_id: "ses_stall",
      stop_hook_active: false,
      signal,
    });
    const ranTool = {
      message: {
        role: "assistant",
        content: [
          { type: "text", text: "Reading the file." },
          { type: "toolCall", id: "toolu_1", name: "read", arguments: { file_path: "main.py" } },
        ],
      },
    };
    const session = (handlers: Map<string, Handler>, context: SessionContext) => ({
      arrives: (message: unknown) => hook(handlers, "message_start")(message, context),
      settles: (text: string, signal?: AbortSignal) =>
        hook(handlers, "session_stop")(settlingOn(text, signal), context),
      refuses: (message: string) => hook(handlers, "session_stop")(refusedBy(message), context),
      ends: (event: unknown) => hook(handlers, "agent_end")(event, context),
      prompted: (text: string) => hook(handlers, "input")({ text, source: "rpc" }, context),
      starts: () => hook(handlers, "agent_start")({}, context),
    });
    const ROOT_COMMIT = "0000000000000000000000000000000000000000";
    const STALL_WORK = "the retro phase of REPO-43";
    const STALL_REMINDER = owedReminder(STALL_WORK);
    const owesWork = () => Response.json({ owes: true, work: STALL_WORK });
    const owesNothing = () => Response.json({ owes: false, work: "" });
    const bootStalling = async (options: {
      readonly role?: LegionRole;
      readonly issue?: IssueKey;
      readonly claimToken?: string;
      readonly phase?: string;
      readonly branch?: readonly unknown[];
      readonly complete?: () => Response;
      readonly owed?: (init: RequestInit | undefined) => Response | Promise<Response>;
      readonly task?: (init: RequestInit | undefined) => Response | Promise<Response>;
      readonly activity?: (init: RequestInit | undefined) => Response | Promise<Response>;
      readonly asyncJobs?: () => AsyncJobSnapshot | null;
      readonly order?: "envoy.ts" | "legion.ts";
      readonly ensureOnDisk?: () => Promise<void>;
    }) => {
      let owed = options.owed ?? owesWork;
      process.env.LEGION_STALL_ARCHITECT_AFTER = "99";
      const workspace = await createJjWorkspace();
      const state = {
        daemon: {
          project: "OMP",
          schemaVersion: 1,
          boots: 1,
          firstBootAt: "2026-09-18T14:03:27Z",
          startedAt: "2026-09-22T09:15:02Z",
        },
        admission: { cap: 1, active: ["REPO-42"], waiting: [], trees: ["REPO-42"], blocked: [] },
        issues: {
          "REPO-43": {
            key: "REPO-43",
            generation: 2,
            phase: options.phase ?? "retro",
            status: "in_progress",
            repo: "acme/widgets",
            defaultBranch: "main",
            workers: {},
          },
        },
        pendingStatusWrites: [],
        heldOutboxRows: [],
        wakesWaiting: [],
        capabilities: [],
        repositories: {
          live: [{ repo: "acme/widgets", apps: { implement: true, review: true } }],
          withoutWebhookApp: [],
          caches: [],
        },
        settings: { review_round_cap: 3, worker_boot_timeout_seconds: 120 },
        consumers: [],
      };
      const booted = await bootPane({
        role: options.role ?? "implementer",
        issue: options.issue,
        claimToken: options.claimToken,
        sessionId: "ses_stall",
        workspace,
        branch: options.branch,
        asyncJobs: options.asyncJobs,
        order: options.order,
        ensureOnDisk: options.ensureOnDisk,
        extraRoutes: (url, _body, init) => {
          if (url.pathname === "/legion/v1/issues/REPO-43/record") {
            const headers = new Headers(init?.headers);
            if (
              headers.get("Authorization") !== `Bearer ${booted.registration.secret}` ||
              headers.get("Legion-Claim") !== booted.claimToken
            ) {
              return Response.json({ error: "Invalid state read credential" }, { status: 403 });
            }
            const claimed =
              url.searchParams.has("claim") && (options.role ?? "implementer") === "implementer"
                ? { completionPhase: "retro", completionRetroReport: false }
                : {};
            return Response.json({ ...state.issues["REPO-43"], ...claimed });
          }
          if (url.pathname === "/legion/v1/claims/owed") return owed(init);
          if (url.pathname === "/legion/v1/claims/task") {
            return options.task?.(init) ?? Response.json({ task: "" });
          }
          if (url.pathname === "/legion/v1/grants") {
            return Response.json({ grantId: "grant-stall", expiresAt: "2099-01-01T00:00:00Z" });
          }
          if (url.pathname === "/legion/v1/handoff/complete") {
            return options.complete?.() ?? Response.json({});
          }
          if (url.pathname === "/legion/v1/phase/backward") return Response.json({});
          if (url.pathname === "/legion/v1/claims/activity") {
            return options.activity?.(init) ?? new Response(null, { status: 204 });
          }
          if (url.pathname === "/legion/v1/claims/ready-for-update") {
            return new Response(null, { status: 204 });
          }
          return undefined;
        },
      });
      const legionTool = booted.tools.find((tool) => tool.name === "legion");
      if (legionTool === undefined) throw new Error("the worker has no legion tool");
      return {
        ...booted,
        ...session(booted.handlers, booted.context),
        legionTool,
        answersOwed: (answer: () => Response) => {
          owed = answer;
        },
        completes: async () => {
          const before = booted.requests.length;
          const result = await legionTool.execute(
            "call-complete",
            { op: "handoff_complete", summary: "Done." },
            undefined,
            undefined,
            booted.context
          );
          return { result, calls: daemonRequests(booted.requests.slice(before)) };
        },
      };
    };
    const followUp = (text: string) => ({
      continue: true,
      additionalContext: expect.stringContaining(text),
    });
    const steered = (pane: {
      readonly sentMessages: SentMessage[];
      readonly sentMessageOptions: unknown[];
    }) =>
      pane.sentMessages.flatMap((message, i) =>
        "customType" in message && message.customType === "legion-phase-reminder"
          ? [{ message, options: pane.sentMessageOptions[i] }]
          : []
      );
    const steeredReminder = (reminder: string) => ({
      message: { customType: "legion-phase-reminder", content: reminder, display: true },
      options: { deliverAs: "steer", triggerTurn: true },
    });
    const fires = async (pane: ClaimPane) => {
      const timer = pane.timers.at(-1);
      if (timer === undefined) throw new Error("the pane armed no reminder timer");
      await timer.callback();
    };
    const recorded = (pane: ClaimPane) =>
      pane.entries
        .filter((entry) => entry.customType === PHASE_STALL_ENTRY)
        .map((entry) => entry.data);
    const branchAt = (data: unknown) => [{ type: "custom", customType: PHASE_STALL_ENTRY, data }];
    const activityReports = (pane: ClaimPane) =>
      pane.requests
        .filter((request) => request.path === "/legion/v1/claims/activity")
        .map((request) => request.body);
    const turnOutcomes = (pane: ClaimPane) =>
      daemonRequests(pane.requests)
        .filter((request) => request.path === "/legion/v1/claims/turn-outcome")
        .map((request) => request.body);
    const ticks = async (pane: ClaimPane) => {
      for (const tick of pane.intervals) await tick();
    };

    test("every settle reports what this session is doing, and a tick reports only a change", async () => {
      let jobs: AsyncJobSnapshot | null = {
        running: [
          { id: "bg_1", type: "bash", status: "running", label: "sleep 8", startTime: 1 },
          { id: "t_1", type: "task", status: "running", label: "deep-worker", startTime: 2 },
        ],
        recent: [],
        delivery: { queued: 0, delivering: false, pendingJobIds: [] },
      };
      const worker = await bootStalling({ asyncJobs: () => jobs });
      await worker.arrives(assignment);

      await worker.settles("Pushed.");

      expect(activityReports(worker)).toEqual([
        {
          claimToken: worker.claimToken,
          sessionId: "ses_stall",
          secret: worker.registration.secret,
          activity: {
            at: expect.any(String),
            backgroundWork: { running: true, kinds: ["async-job", "subagent"] },
            phase: { nextReminderAt: null },
          },
        },
      ]);

      await ticks(worker);
      expect(activityReports(worker)).toHaveLength(1);

      jobs = {
        running: [],
        recent: [],
        delivery: { queued: 0, delivering: false, pendingJobIds: [] },
      };
      await ticks(worker);
      await ticks(worker);
      expect(activityReports(worker)).toHaveLength(2);
      expect(activityReports(worker).at(-1)).toMatchObject({
        activity: { backgroundWork: { running: false, kinds: [] } },
      });

      const settledAt = Date.UTC(2026, 10, 14, 9, 30);
      setSystemTime(new Date(settledAt));
      try {
        await worker.settles("Still pushing.");
      } finally {
        setSystemTime();
      }
      expect(activityReports(worker)).toHaveLength(3);
      const wake = activityReports(worker).at(-1) as {
        activity: { phase: { nextReminderAt: string | null } };
      };
      expect(wake.activity.phase.nextReminderAt).toBe(
        new Date(settledAt + DEFAULT_STALL_LIMITS.reminderMs).toISOString()
      );
    });

    test("an agent-named worker reports activity under its registered claim", async () => {
      const worker = await bootStalling({ claimToken: "legion-omp-repo-43-implementer-2" });
      await worker.arrives(assignment);
      delete process.env.LEGION_PROJECT;

      await worker.settles("Pushed.");

      expect(activityReports(worker)).toEqual([
        expect.objectContaining({
          claimToken: "legion-omp-repo-43-implementer-2",
          sessionId: "ses_stall",
          secret: worker.registration.secret,
        }),
      ]);
    });

    test("a session with no claim sends no activity report", async () => {
      const pane = await claimPane({ role: "implementer" });
      const context = pane.context;
      const stop = pane.handlers.get("session_stop");
      if (stop === undefined) throw new Error("the pane registered no session_stop");

      await stop(settlingOn("Pushed."), context);

      expect(pane.requests).toEqual([]);
      expect(pane.intervals).toEqual([]);
    });

    const endedOn = (
      text: string,
      goesOn: { readonly willContinue?: true; readonly awaitingAsyncWork?: true } = {}
    ) => ({
      ...goesOn,
      messages: [saying(text)],
    });
    const reportOf = (pane: ClaimPane, nextReminderAt: string | null) => ({
      claimToken: pane.claimToken,
      sessionId: "ses_stall",
      secret: pane.registration.secret,
      activity: {
        at: expect.any(String),
        backgroundWork: { running: false, kinds: [] },
        phase: { nextReminderAt },
      },
    });
    const armedWake = expect.any(String) as unknown as string;

    test("a turn the host closes with no session_stop pass is reported once, at its agent_end", async () => {
      const architect = await bootStalling({ role: "architect", issue: "REPO-43" });
      await architect.starts();
      await architect.arrives(assignment);

      await architect.ends(endedOn("Spec posted."));

      expect(activityReports(architect)).toEqual([reportOf(architect, armedWake)]);
    });

    test("a turn its session_stop pass reported is not reported again at its agent_end, and the next turn is judged on its own", async () => {
      const architect = await bootStalling({ role: "architect", issue: "REPO-43" });
      await architect.starts();
      await architect.arrives(assignment);

      await architect.settles("Spec posted.");
      await architect.ends(endedOn("Spec posted."));
      expect(activityReports(architect)).toEqual([reportOf(architect, armedWake)]);

      await architect.starts();
      await architect.ends(endedOn("Waves released."));
      expect(activityReports(architect)).toEqual([
        reportOf(architect, armedWake),
        reportOf(architect, armedWake),
      ]);
    });

    test("the mark of a pass whose run gets no agent_end is that run's, so a turn closed with no pass after it is reported", async () => {
      const architect = await bootStalling({ role: "architect", issue: "REPO-43" });
      await architect.starts();
      await architect.arrives(assignment);

      await architect.ends(
        endedOn("Waiting on the job.", { willContinue: true, awaitingAsyncWork: true })
      );
      expect(activityReports(architect)).toEqual([]);
      await architect.settles("Waiting on the job.");
      expect(activityReports(architect)).toEqual([reportOf(architect, armedWake)]);

      await architect.starts();
      await architect.ends(endedOn("Read the job's result."));
      expect(activityReports(architect)).toEqual([
        reportOf(architect, armedWake),
        reportOf(architect, armedWake),
      ]);
    });

    const losingPublish = () => {
      const taken = Promise.withResolvers<void>();
      const publish: { hold: Promise<void> | undefined; readonly taken: Promise<void> } = {
        hold: undefined,
        taken: taken.promise,
      };
      const ensureOnDisk = async () => {
        if (new Error().stack?.includes("persistedTranscript") === true) return;
        const held = publish.hold;
        publish.hold = undefined;
        if (held !== undefined) taken.resolve();
        await held;
        throw Object.assign(
          new Error(
            "Session publish lock unavailable for /tmp/ses_stall.jsonl: another writer holds the publish lock."
          ),
          { name: "SessionLockError" }
        );
      };
      return { publish, ensureOnDisk };
    };

    test("a session_stop pass the runner stopped waiting for reports nothing, and the next turn closed with no pass is reported once", async () => {
      const { publish, ensureOnDisk } = losingPublish();
      const architect = await bootStalling({ role: "architect", issue: "REPO-43", ensureOnDisk });
      envoyPluginInterface().bootstrappedSession.file = undefined;
      await architect.starts();
      await architect.arrives(assignment);

      const published = Promise.withResolvers<void>();
      publish.hold = published.promise;
      const interrupted = new AbortController();
      const stop = settlingOn("Spec posted.", interrupted.signal);
      const pass = hook(architect.handlers, "session_stop")(stop, architect.context);
      await settled("the session_stop pass to take the publish hold", publish.taken);

      await architect.ends({ messages: [stop.last_assistant_message] });
      expect(activityReports(architect)).toEqual([reportOf(architect, armedWake)]);
      await architect.starts();

      interrupted.abort();
      published.resolve();
      expect(await pass).toBeUndefined();
      expect(activityReports(architect)).toEqual([reportOf(architect, armedWake)]);

      await architect.ends(endedOn("Read the review."));
      expect(activityReports(architect)).toEqual([
        reportOf(architect, armedWake),
        reportOf(architect, armedWake),
      ]);
    });

    test("a session_stop pass the runner stopped waiting for at its timeout reports nothing once its await returns, and the next turn closed with no pass is reported once", async () => {
      const { publish, ensureOnDisk } = losingPublish();
      const architect = await bootStalling({ role: "architect", issue: "REPO-43", ensureOnDisk });
      envoyPluginInterface().bootstrappedSession.file = undefined;
      await architect.starts();
      await architect.arrives(assignment);

      const published = Promise.withResolvers<void>();
      publish.hold = published.promise;
      const stop = settlingOn("Spec posted.");
      const pass = hook(architect.handlers, "session_stop")(stop, architect.context);
      await settled("the session_stop pass to take the publish hold", publish.taken);

      await architect.ends({ messages: [stop.last_assistant_message] });
      expect(activityReports(architect)).toEqual([reportOf(architect, armedWake)]);

      published.resolve();
      expect(await pass).toBeUndefined();
      expect(activityReports(architect)).toEqual([reportOf(architect, armedWake)]);

      await architect.starts();
      await architect.ends(endedOn("Read the review."));
      expect(activityReports(architect)).toEqual([
        reportOf(architect, armedWake),
        reportOf(architect, armedWake),
      ]);
    });

    test("a turn whose session_stop pass was aborted is reported at its agent_end", async () => {
      const architect = await bootStalling({ role: "architect", issue: "REPO-43" });
      await architect.starts();
      const interrupted = new AbortController();
      interrupted.abort();

      expect(await architect.settles("Spec posted.", interrupted.signal)).toBeUndefined();
      expect(activityReports(architect)).toEqual([]);
      await architect.ends(endedOn("Spec posted."));

      expect(activityReports(architect)).toEqual([reportOf(architect, armedWake)]);
    });

    // If this test fails because it is brittle, delete it.
    test("an end the host goes on from, and a subagent's run, send no activity report", async () => {
      const architect = await bootStalling({ role: "architect", issue: "REPO-43" });
      await architect.starts();

      await architect.ends(endedOn("Retrying.", { willContinue: true }));
      await architect.ends(
        endedOn("Waiting on the job.", { willContinue: true, awaitingAsyncWork: true })
      );
      await hook(architect.handlers, "agent_end")(endedOn("Found the file."), {
        ...architect.context,
        agent: { kind: "sub" },
      });

      expect(activityReports(architect)).toEqual([]);
    });

    test("an end at which the host holds a message to go on with sends no activity report", async () => {
      const worker = await bootStalling({});
      await worker.starts();
      await worker.arrives(assignment);

      const { warnings } = await loggedWarnings(async () => {
        await hook(worker.handlers, "agent_end")(endedOn("Reading the steer."), {
          ...worker.context,
          hasPendingMessages: () => true,
        });
      });
      expect(warnings).toEqual([]);
      expect(activityReports(worker)).toEqual([]);

      await worker.starts();
      expect(await worker.settles("Answered the steer.")).toEqual(followUp("handoff_complete"));
      await worker.ends({ ...endedOn("Answered the steer."), willContinue: true });
      expect(activityReports(worker)).toEqual([reportOf(worker, null)]);
    });

    test("an end whose held message the host takes once the entry's first agent_end handler yields sends no activity report", async () => {
      const worker = await bootStalling({ order: "legion.ts" });
      await worker.starts();
      await worker.arrives(assignment);

      const { warnings } = await loggedWarnings(async () => {
        let held = true;
        const ending = hook(worker.handlers, "agent_end")(endedOn("Reading the steer."), {
          ...worker.context,
          hasPendingMessages: () => held,
        });
        held = false;
        await ending;
      });
      expect(warnings).toEqual([]);
      expect(activityReports(worker)).toEqual([]);
    });

    // If this test fails because it is brittle, delete it.
    test("a phase worker's turn the host closes with no session_stop pass settles at its agent_end, and its report carries the wake that settle armed", async () => {
      const worker = await bootStalling({});
      await worker.starts();
      await worker.arrives(assignment);
      expect(await worker.settles("Pushed.")).toEqual(followUp("handoff_complete"));
      await worker.ends(endedOn("Pushed.", { willContinue: true }));
      await worker.starts();

      const settledAt = Date.UTC(2026, 10, 28, 9, 30);
      setSystemTime(new Date(settledAt));
      try {
        await worker.ends(endedOn("Still pushing."));
      } finally {
        setSystemTime();
      }

      expect(worker.timers.map((timer) => timer.delayMs)).toEqual([
        DEFAULT_STALL_LIMITS.resumeMs,
        DEFAULT_STALL_LIMITS.reminderMs,
      ]);
      expect(activityReports(worker).at(-1)).toEqual(
        reportOf(worker, new Date(settledAt + DEFAULT_STALL_LIMITS.reminderMs).toISOString())
      );
    });

    test("a phase worker's turn closed with no session_stop pass that added no reply of its own is settled on no reply, not on an earlier run's", async () => {
      const worker = await bootStalling({});
      await worker.starts();
      await worker.arrives(assignment);
      const said = "Pushed.";
      const reply = saying(said);
      expect(await worker.settles(said)).toEqual(followUp("handoff_complete"));
      await worker.ends({ messages: [reply], willContinue: true });

      await worker.starts();
      await worker.arrives(envoyEvent);
      await worker.ends({ messages: [reply, envoyEvent.message] });

      expect(recorded(worker).at(-1)).not.toHaveProperty("lastMessage");
      expect(worker.timers.map((timer) => timer.delayMs)).toEqual([
        DEFAULT_STALL_LIMITS.resumeMs,
        DEFAULT_STALL_LIMITS.reminderMs,
      ]);
    });

    test("the reminder that would continue a phase worker's turn closed with no session_stop pass comes from a timer, whose wake the report names", async () => {
      const worker = await bootStalling({});
      await worker.starts();
      await worker.arrives(assignment);

      const { warnings } = await loggedWarnings(async () => {
        await worker.ends(endedOn("Pushed."));
      });

      expect(steered(worker)).toEqual([]);
      expect(worker.timers.map((timer) => timer.delayMs)).toEqual([
        DEFAULT_STALL_LIMITS.resumeMs,
        DEFAULT_STALL_LIMITS.reminderMs,
      ]);
      expect(warnings).toEqual([
        { message: expect.stringContaining("no session_stop pass"), context: { issue: "REPO-43" } },
      ]);
      expect(activityReports(worker)).toEqual([
        reportOf(worker, expect.any(String) as unknown as string),
      ]);

      await fires(worker);
      expect(steered(worker)).toEqual([steeredReminder(STALL_REMINDER)]);
    });

    test("the reminder a phase worker's turn closed with no session_stop pass did not send is not counted, and the next run's first settle is answered by its continuation", async () => {
      const worker = await bootStalling({});
      await worker.starts();
      await worker.arrives(assignment);

      const { warnings } = await loggedWarnings(async () => {
        await worker.ends(endedOn("Pushed."));
      });
      expect(warnings).toEqual([
        { message: expect.stringContaining("no session_stop pass"), context: { issue: "REPO-43" } },
      ]);
      expect(recorded(worker)).toEqual([
        { state: "active", count: 0, reported: false, lastMessage: "Pushed." },
      ]);

      await worker.starts();
      await worker.arrives(envoyEvent);
      const said = "Read the CI notice.";
      expect(await worker.settles(said)).toEqual(followUp("handoff_complete"));

      expect(worker.timers.map((timer) => timer.delayMs)).toEqual([
        DEFAULT_STALL_LIMITS.resumeMs,
        DEFAULT_STALL_LIMITS.reminderMs,
      ]);
      expect(recorded(worker).at(-1)).toEqual({
        state: "active",
        count: 1,
        reported: false,
        lastMessage: said,
      });
    });

    // If this test fails because it is brittle, delete it.
    test("the first settle after the assignment is answered by the run's own continuation: name the work the daemon gave, run the legion tool's handoff_complete, or declare the wait", async () => {
      const worker = await bootStalling({});
      await worker.arrives(assignment);

      const result = await worker.settles("I pushed the change and CI is green.");

      expect(result).toEqual(followUp(`Your turn ended with ${STALL_WORK} still owed`));
      expect(result).toEqual(followUp("handoff_complete"));
      expect(result).toEqual(followUp("declare_wait"));
      expect(result).toEqual(followUp("repeats at the end of every turn"));
      expect(result).not.toEqual(followUp("written as text"));
      expect(steered(worker)).toEqual([]);
      expect(worker.timers.map((timer) => timer.delayMs)).toEqual([DEFAULT_STALL_LIMITS.resumeMs]);
      const said = "I pushed the change and CI is green.";
      expect(recorded(worker)).toEqual([
        { state: "active", count: 0, reported: false, lastMessage: said },
        { state: "active", count: 1, reported: false, lastMessage: said },
      ]);
    });

    test("a dropped phase reminder continuation reports one wake and one turn outcome", async () => {
      const worker = await bootStalling({});
      await worker.arrives(assignment);
      await worker.starts();
      const text = "I pushed the change.";
      const messages = [settlingOn(text).last_assistant_message];
      const settledAt = Date.UTC(2026, 10, 30, 12);
      setSystemTime(new Date(settledAt));
      try {
        expect(await worker.settles(text)).toEqual(followUp(STALL_REMINDER));
        expect(activityReports(worker)).toHaveLength(1);
        expect(activityReports(worker).at(-1)).toMatchObject({
          activity: { phase: { nextReminderAt: null } },
        });

        await worker.ends({ messages, willContinue: true });
        expect(activityReports(worker)).toHaveLength(1);

        await worker.ends({ messages });
      } finally {
        setSystemTime();
      }

      expect(activityReports(worker)).toHaveLength(2);
      expect(activityReports(worker).at(-1)).toMatchObject({
        activity: {
          phase: {
            nextReminderAt: new Date(settledAt + DEFAULT_STALL_LIMITS.reminderMs).toISOString(),
          },
        },
      });
      expect(turnOutcomes(worker)).toHaveLength(1);
      expect(recorded(worker).at(-1)).toMatchObject({ state: "active", count: 0 });
    });

    test("a phase reminder continuation the host refuses arms one timer and reports its wake", async () => {
      const worker = await bootStalling({});
      await worker.arrives(assignment);
      await worker.starts();
      const text = "I called yield.";
      const messages = [settlingOn(text).last_assistant_message];
      const settledAt = Date.UTC(2026, 11, 1, 2);
      setSystemTime(new Date(settledAt));
      try {
        expect(await worker.settles(text)).toEqual(followUp(STALL_REMINDER));
        expect(activityReports(worker)).toHaveLength(1);
        expect(activityReports(worker).at(-1)).toMatchObject({
          activity: { phase: { nextReminderAt: null } },
        });

        await worker.ends({ messages });
      } finally {
        setSystemTime();
      }

      expect(activityReports(worker)).toHaveLength(2);
      expect(activityReports(worker).at(-1)).toMatchObject({
        activity: {
          phase: {
            nextReminderAt: new Date(settledAt + DEFAULT_STALL_LIMITS.reminderMs).toISOString(),
          },
        },
      });
      expect(turnOutcomes(worker)).toHaveLength(1);
      expect(recorded(worker).at(-1)).toMatchObject({ state: "active", count: 0 });
      expect(worker.timers.map((timer) => timer.delayMs)).toEqual([
        DEFAULT_STALL_LIMITS.resumeMs,
        DEFAULT_STALL_LIMITS.reminderMs,
      ]);
    });

    test("a phase reminder continuation that starts its turn reports no extra wake", async () => {
      const worker = await bootStalling({});
      await worker.arrives(assignment);
      await worker.starts();
      const text = "I pushed the change.";
      const messages = [settlingOn(text).last_assistant_message];
      expect(await worker.settles(text)).toEqual(followUp(STALL_REMINDER));

      await worker.ends({ messages, willContinue: true });
      await worker.starts();
      await worker.arrives({
        message: {
          role: "custom",
          customType: "session-stop-continuation",
          content: STALL_REMINDER,
          display: false,
          attribution: "agent",
        },
      });
      const hiddenReply = "CI is still running on the pull request.";
      const settledAt = Date.UTC(2026, 11, 1, 6);
      setSystemTime(new Date(settledAt));
      try {
        expect(await worker.settles(hiddenReply)).toBeUndefined();
        await worker.ends({ messages: [settlingOn(hiddenReply).last_assistant_message] });
      } finally {
        setSystemTime();
      }

      expect(activityReports(worker)).toHaveLength(2);
      expect(activityReports(worker).at(-1)).toMatchObject({
        activity: {
          phase: {
            nextReminderAt: new Date(settledAt + DEFAULT_STALL_LIMITS.reminderMs).toISOString(),
          },
        },
      });
      expect(worker.timers.map((timer) => timer.delayMs)).toEqual([
        DEFAULT_STALL_LIMITS.resumeMs,
        DEFAULT_STALL_LIMITS.reminderMs,
      ]);
    });

    test("a turn the provider refused earns no continuation and no record, and is woken by one timer", async () => {
      const worker = await bootStalling({});
      await worker.arrives(assignment);
      expect(await worker.settles("Pushed.")).toEqual(followUp("handoff_complete"));
      const before = recorded(worker);

      expect(await worker.refuses("Overloaded: the model is busy")).toBeUndefined();

      expect(steered(worker)).toEqual([]);
      expect(recorded(worker)).toEqual(before);
      expect(worker.timers.map((timer) => timer.delayMs)).toEqual([
        DEFAULT_STALL_LIMITS.resumeMs,
        DEFAULT_STALL_LIMITS.reminderMs,
      ]);

      await fires(worker);
      expect(steered(worker)).toEqual([steeredReminder(STALL_REMINDER)]);
    });

    test("every turn's end reports its outcome to the daemon, in sequence", async () => {
      const worker = await bootStalling({});
      await worker.prompted("Continue the task.");
      await worker.starts();
      await worker.ends({ messages: [{ role: "assistant", stopReason: "stop" }] });
      await worker.starts();
      await worker.ends({
        messages: [
          {
            role: "assistant",
            stopReason: "error",
            errorMessage: "Overloaded: the model is busy",
            errorStatus: 529,
          },
        ],
      });

      expect(turnOutcomes(worker)).toEqual([
        {
          claimToken: worker.claimToken,
          sessionId: "ses_stall",
          secret: worker.registration.secret,
          generation: 2,
          sequence: 1,
          outcome: "clean",
        },
        {
          claimToken: worker.claimToken,
          sessionId: "ses_stall",
          secret: worker.registration.secret,
          generation: 2,
          sequence: 2,
          outcome: "refused",
          message: "Overloaded: the model is busy",
          httpStatus: 529,
          unprompted: true,
        },
      ]);
    });

    test("a stop pass with no reply reports refused with no request, and clean after one, despite a restored refusal", async () => {
      const worker = await bootStalling({});
      const reply = { ...refusedBy(CYBER_POLICY_REFUSAL).last_assistant_message, errorStatus: 503 };
      const noReply = { ...settlingOn(""), last_assistant_message: undefined };
      await worker.starts();
      await hook(worker.handlers, "session_stop")(noReply, worker.context);
      await worker.ends({ messages: [reply, { role: "user" }] });
      expect(turnOutcomes(worker)).toHaveLength(1);
      expect(turnOutcomes(worker)[0]).toMatchObject({
        sequence: 1,
        outcome: "refused",
        message: "Oh My Pi ended this run with no reply and sent no provider request for it",
        unprompted: true,
      });
      expect(turnOutcomes(worker)[0]).not.toHaveProperty("httpStatus");
      expect(turnOutcomes(worker)[0]).not.toHaveProperty("code");

      await worker.starts();
      await hook(worker.handlers, "before_provider_request")({ payload: {} }, worker.context);
      await hook(worker.handlers, "session_stop")(noReply, worker.context);
      await worker.ends({ messages: [reply] });
      const outcomes = turnOutcomes(worker);
      expect(outcomes).toHaveLength(2);
      expect(outcomes[1]).toMatchObject({ sequence: 2, outcome: "clean", unprompted: true });
      expect(outcomes[1]).not.toHaveProperty("message");
    });

    test("a run a waiting message starts after a prompt's settled end is reported unprompted", async () => {
      const worker = await bootStalling({});
      await worker.prompted("Continue the task.");
      await worker.starts();
      await hook(worker.handlers, "agent_end")(
        { messages: [{ role: "assistant", stopReason: "stop" }] },
        { ...worker.context, hasPendingMessages: () => true }
      );
      await worker.starts();
      await worker.ends({
        messages: [
          {
            role: "assistant",
            stopReason: "error",
            errorMessage: "400 invalid_request_error",
            errorStatus: 400,
          },
        ],
      });

      const outcomes = turnOutcomes(worker);
      expect(outcomes[0]).toMatchObject({ sequence: 1, outcome: "clean" });
      expect(outcomes[0]).not.toHaveProperty("unprompted");
      expect(outcomes[1]).toMatchObject({
        sequence: 2,
        outcome: "refused",
        httpStatus: 400,
        unprompted: true,
      });
    });

    // If this test fails because it is brittle, delete it.
    test("a turn that ends on a tool call written as text is told the call did not run", async () => {
      const worker = await bootStalling({});
      await worker.arrives(assignment);

      const result = await worker.settles(
        'court\n<invoke name="legion">\n<parameter name="op">handoff_complete</parameter>\n<parameter name="summary">Round 2 done.</parameter>\n</invoke>'
      );

      expect(result).toEqual(followUp("written as text"));
      expect(result).toEqual(followUp("handoff_complete"));
    });

    test("the settle after the continuation arms a timer, and firing it steers one reminder that starts a turn", async () => {
      const worker = await bootStalling({});
      await worker.arrives(assignment);
      expect(await worker.settles("Pushed.")).toEqual(followUp("handoff_complete"));

      expect(await worker.settles("Still pushing.")).toBeUndefined();

      expect(worker.timers.map((timer) => timer.delayMs)).toEqual([
        DEFAULT_STALL_LIMITS.resumeMs,
        DEFAULT_STALL_LIMITS.reminderMs,
      ]);
      expect(steered(worker)).toEqual([]);
      await fires(worker);
      expect(steered(worker)).toEqual([steeredReminder(STALL_REMINDER)]);
      expect(recorded(worker).at(-1)).toEqual({
        state: "active",
        count: 2,
        reported: false,
        lastMessage: "Still pushing.",
      });
    });

    test("a tool call in the continuation's own turn earns no second continuation: one per run", async () => {
      const worker = await bootStalling({});
      await worker.arrives(assignment);
      expect(await worker.settles("Pushed.")).toEqual(followUp("handoff_complete"));

      await hook(worker.handlers, "message_end")(ranTool, worker.context);
      expect(recorded(worker).at(-1)).toEqual({
        state: "active",
        count: 0,
        reported: false,
        lastMessage: "Pushed.",
      });

      expect(await worker.settles("Read the file.")).toBeUndefined();
      expect(worker.timers.map((timer) => timer.delayMs)).toEqual([
        DEFAULT_STALL_LIMITS.resumeMs,
        DEFAULT_STALL_LIMITS.reminderMs,
      ]);
      expect(steered(worker)).toEqual([]);
    });

    test("the reminding never stops: with nothing arriving from outside, every settle earns the next reminder", async () => {
      const worker = await bootStalling({});
      await worker.arrives(assignment);

      expect(await worker.settles("Thinking about it.")).toEqual(followUp("handoff_complete"));
      for (const text of ["Still thinking about it.", "Nearly there."]) {
        expect(await worker.settles(text)).toBeUndefined();
        await fires(worker);
      }

      expect(steered(worker)).toEqual([
        steeredReminder(STALL_REMINDER),
        steeredReminder(STALL_REMINDER),
      ]);
      expect(recorded(worker)).toEqual([
        { state: "active", count: 0, reported: false, lastMessage: "Thinking about it." },
        { state: "active", count: 1, reported: false, lastMessage: "Thinking about it." },
        { state: "active", count: 1, reported: false, lastMessage: "Still thinking about it." },
        { state: "active", count: 2, reported: false, lastMessage: "Still thinking about it." },
        { state: "active", count: 2, reported: false, lastMessage: "Nearly there." },
        { state: "active", count: 3, reported: false, lastMessage: "Nearly there." },
      ]);
    });

    // If this test fails because it is brittle, delete it.
    test("a reminder for a message holding a tool call written as text leads with that sentence", async () => {
      const worker = await bootStalling({});
      await worker.arrives(assignment);
      const textCall =
        'court\n<invoke name="legion">\n<parameter name="op">handoff_complete</parameter>\n<parameter name="summary">Round 1 reviewed.</parameter>\n</invoke>';

      expect(await worker.settles(textCall)).toEqual(followUp("written as text"));
      expect(await worker.settles(textCall)).toBeUndefined();
      await fires(worker);
      expect(await worker.settles("I think I already completed.")).toBeUndefined();
      await fires(worker);

      expect(steered(worker)).toEqual([
        steeredReminder(reminderText(textCall, STALL_WORK)),
        steeredReminder(STALL_REMINDER),
      ]);
      expect(reminderText(textCall, STALL_WORK)).toContain("written as text");
    });

    for (const [doing, event, message] of [
      ["a settling assistant message that ran a real tool call", "message_end", ranTool],
      ["the daemon's assignment", "message_start", assignment],
      ["an Envoy delivery", "message_start", envoyEvent],
    ] as const) {
      test(`the count starts again at zero after ${doing}`, async () => {
        const worker = await bootStalling({});
        await worker.arrives(assignment);
        expect(await worker.settles("Pushed.")).toEqual(followUp("handoff_complete"));
        expect(await worker.settles("Still pushing.")).toBeUndefined();

        await hook(worker.handlers, event)(message, worker.context);

        expect(recorded(worker).at(-1)).toEqual({
          state: "active",
          count: 0,
          reported: false,
          lastMessage: "Still pushing.",
        });
        expect(await worker.settles("Back at it.")).toEqual(followUp("handoff_complete"));
      });
    }

    test("a WAITING reply buys no quiet wait: the run's first reminder goes as its continuation", async () => {
      const worker = await bootStalling({});
      await worker.arrives(assignment);

      expect(await worker.settles("Pushed.\nWAITING: CI on the pull request")).toEqual(
        followUp("handoff_complete")
      );
      expect(worker.timers.map((timer) => timer.delayMs)).toEqual([DEFAULT_STALL_LIMITS.resumeMs]);
    });

    test("a resumed worker whose standing wait only the daemon names is steered nothing by its resume timer", async () => {
      const resumed = await bootStalling({
        branch: branchAt({ state: "active", count: 0, reported: false }),
        owed: () =>
          Response.json({
            owes: true,
            work: STALL_WORK,
            wait: {
              id: "wait-43",
              waitingOn: "CI on the pull request",
              wakeAt: "2099-01-01T00:00:00Z",
            },
          }),
      });

      expect(resumed.timers.map((timer) => timer.delayMs)).toEqual([DEFAULT_STALL_LIMITS.resumeMs]);
      await fires(resumed);

      expect(
        daemonRequests(resumed.requests).filter(
          (request) => request.path === "/legion/v1/claims/owed"
        )
      ).toHaveLength(1);
      expect(steered(resumed)).toEqual([]);
    });

    test("a resumed worker the daemon says owes work is reminded by a timer, carrying the count it restored", async () => {
      const resumed = await bootStalling({
        branch: branchAt({ state: "open", count: 2, reported: false }),
      });

      expect(resumed.timers.map((timer) => timer.delayMs)).toEqual([DEFAULT_STALL_LIMITS.resumeMs]);
      await fires(resumed);

      expect(steered(resumed)).toEqual([steeredReminder(STALL_REMINDER)]);
      expect(recorded(resumed)).toEqual([{ state: "active", count: 3, reported: false }]);
    });

    test("a worker whose task never arrived is steered the task the daemon records for its step by its resume timer", async () => {
      const recordedTask =
        "Working copy: /workspace/REPO-43\n\nWrite the retro of REPO-43. Resume the existing phase work.";
      const worker = await bootStalling({ task: () => Response.json({ task: recordedTask }) });

      expect(worker.timers.map((timer) => timer.delayMs)).toEqual([DEFAULT_STALL_LIMITS.resumeMs]);
      await fires(worker);

      expect(steered(worker)).toEqual([
        steeredReminder(
          `You are between turns. This is the task Legion holds for your current step. Do it now:\n\n${recordedTask}`
        ),
      ]);
      expect(
        daemonRequests(worker.requests).filter(
          (request) => request.path === "/legion/v1/claims/task"
        )
      ).toEqual([
        {
          path: "/legion/v1/claims/task",
          body: {
            claimToken: worker.claimToken,
            sessionId: "ses_stall",
            secret: worker.registration.secret,
          },
        },
      ]);
      expect(recorded(worker)).toEqual([{ state: "active", count: 1, reported: false }]);
    });

    test("the card that carries a steered task names its delivery to the daemon once a run holds it, and no other message does", async () => {
      const recordedTask =
        "Working copy: /workspace/REPO-43\n\nWrite the retro of REPO-43. Resume the existing phase work.";
      const worker = await bootStalling({
        task: () => Response.json({ task: recordedTask, deliveryId: "outbox:42" }),
      });
      await fires(worker);
      const text = `You are between turns. This is the task Legion holds for your current step. Do it now:\n\n${recordedTask}`;
      expect(steered(worker)).toEqual([steeredReminder(text)]);
      const carried = () =>
        daemonRequests(worker.requests).flatMap((request) =>
          request.path === "/legion/v1/claims/task" &&
          typeof request.body === "object" &&
          request.body !== null &&
          "carried" in request.body
            ? [request.body.carried]
            : []
        );
      const card = (content: string) => ({
        role: "custom",
        customType: "legion-phase-reminder",
        content,
        display: true,
        timestamp: Date.now(),
      });

      await worker.arrives({ message: card("Another reminder.") });
      expect(carried()).toEqual([]);
      await worker.arrives({ message: card(text) });
      expect(carried()).toEqual([]);
      await worker.starts();
      await turnsUntil("the run's start to name the card", () => carried().length === 1);
      expect(carried()).toEqual(["outbox:42"]);
    });

    test.each(["legion-workspace-recreated", "other-context-note"])(
      "an idle context-only %s message preserves the owed resume reminder",
      async (customType) => {
        const resumed = await bootStalling({
          branch: branchAt({ state: "active", count: 2, reported: false }),
        });
        expect(resumed.timers.map((timer) => timer.delayMs)).toEqual([
          DEFAULT_STALL_LIMITS.resumeMs,
        ]);
        const message = {
          role: "custom",
          customType,
          content: "Context for the next run.",
          display: true,
          timestamp: Date.now(),
        };

        await resumed.arrives({ message });
        await hook(resumed.handlers, "message_end")(
          { message: structuredClone(message) },
          resumed.context
        );
        await fires(resumed);

        expect(steered(resumed)).toHaveLength(1);
        expect(steered(resumed)[0]?.options).toEqual({ deliverAs: "steer", triggerTurn: true });
        expect(recorded(resumed)).toEqual([{ state: "active", count: 3, reported: false }]);
        expect(turnOutcomes(resumed)).toEqual([]);
        expect(
          daemonRequests(resumed.requests).filter(
            (request) => request.path === "/legion/v1/claims/owed"
          )
        ).toEqual([
          {
            path: "/legion/v1/claims/owed",
            body: {
              claimToken: resumed.claimToken,
              sessionId: "ses_stall",
              secret: resumed.registration.secret,
            },
          },
        ]);

        await fires(resumed);
        expect(steered(resumed)).toHaveLength(1);
      }
    );

    test("a resumed worker's record carries what it last said before the relaunch", async () => {
      const resumed = await bootStalling({
        branch: branchAt({
          state: "active",
          count: 2,
          reported: false,
          lastMessage: "Still pushing the change.",
        }),
      });

      await fires(resumed);

      expect(recorded(resumed)).toEqual([
        { state: "active", count: 3, reported: false, lastMessage: "Still pushing the change." },
      ]);
    });

    test("a resume whose turn started before its timer fired is reminded by nothing", async () => {
      const resumed = await bootStalling({
        branch: branchAt({ state: "active", count: 2, reported: false }),
      });

      await resumed.starts();
      await hook(resumed.handlers, "turn_start")({}, resumed.context);
      await fires(resumed);

      expect(steered(resumed)).toEqual([]);
      expect(recorded(resumed)).toEqual([]);
    });

    test("a start whose host moves to another session while it titles the session restores none of the stall state it read", async () => {
      const asked = "ses_stall_asked";
      let current = asked;
      const stalled = branchAt({
        state: "active",
        count: 7,
        reported: false,
        lastMessage: "Still pushing the asked session's change.",
        waitId: "wait-asked",
      });
      const titling = Promise.withResolvers<void>();
      const titled = Promise.withResolvers<void>();
      const pane = await claimPane({
        role: "implementer",
        sessionId: asked,
        roleHolder: () => current,
        setSessionName: async () => {
          titling.resolve();
          await titled.promise;
        },
        extraRoutes: (url) => {
          if (url.pathname === "/legion/v1/claims/owed") return owesWork();
          if (url.pathname === "/legion/v1/claims/task") return Response.json({ task: "" });
          return undefined;
        },
      });
      const context: SessionContext = {
        ...pane.context,
        sessionManager: {
          ...pane.context.sessionManager,
          getSessionId: () => current,
          getSessionFile: () => `/tmp/${current}.jsonl`,
          getBranch: () => (current === asked ? stalled : []),
        },
      };

      const started = hook(pane.handlers, "session_start")({}, context);
      await settled("the start's title", titling.promise);
      current = "ses_stall_moved_to";
      await hook(pane.handlers, "session_switch")({ reason: "new" }, context);
      titled.resolve();
      await started;
      await fires(pane);

      expect(recorded(pane)).toEqual([{ state: "active", count: 1, reported: false }]);
    });

    for (const deployed of ["quiet", "text-call"]) {
      test(`a resume on the ${deployed} state an earlier build wrote stands active with nothing counted`, async () => {
        const branch = branchAt({ state: deployed });
        expect(restorePhaseStallEntry(branch)).toEqual({
          state: "active",
          count: 0,
          reported: false,
        });

        const resumed = await bootStalling({ branch });

        expect(resumed.timers.map((timer) => timer.delayMs)).toEqual([
          DEFAULT_STALL_LIMITS.resumeMs,
        ]);
        expect(await resumed.settles("Picking it up again.")).toEqual(followUp("handoff_complete"));
      });
    }

    test("a daemon that answers the claim owes nothing silences the reminder", async () => {
      const worker = await bootStalling({ owed: owesNothing });
      await worker.arrives(assignment);

      expect(await worker.settles("I think I already completed.")).toBeUndefined();
      expect(steered(worker)).toEqual([]);
      expect(worker.timers.map((timer) => timer.delayMs)).toEqual([
        DEFAULT_STALL_LIMITS.resumeMs,
        DEFAULT_STALL_LIMITS.reminderMs,
      ]);
      expect(recorded(worker).at(-1)).toEqual({
        state: "active",
        count: 0,
        reported: false,
        lastMessage: "I think I already completed.",
      });
      expect(
        daemonRequests(worker.requests).filter((r) => r.path === "/legion/v1/claims/owed")
      ).toEqual([
        {
          path: "/legion/v1/claims/owed",
          body: {
            claimToken: worker.claimToken,
            sessionId: "ses_stall",
            secret: worker.registration.secret,
          },
        },
      ]);
    });

    test("a retired claim's owed answer writes no warning, unlike a live claim's 403", async () => {
      for (const [status, answer, wantWarning] of [
        [200, { owes: false, work: "" }, false],
        [403, { error: "Invalid session secret" }, true],
      ] as const) {
        const worker = await bootStalling({ owed: () => Response.json(answer, { status }) });
        await worker.arrives(assignment);
        const { warnings } = await loggedWarnings(async () => worker.settles("Pushed."));
        const unread = warnings.filter(
          (warning) =>
            warning.message ===
            "legion: the daemon did not say what this claim owes; no reminder is sent"
        );
        expect(unread.length).toBe(wantWarning ? 1 : 0);
      }
    });

    test("a daemon that does not answer what the claim owes sends no reminder, and the timer whose read fails arms the next and reports its wake", async () => {
      const failing = () => Response.json({ error: "the daemon is restarting" }, { status: 503 });
      const worker = await bootStalling({ owed: failing });
      await worker.arrives(assignment);

      expect(await worker.settles("Pushed.")).toBeUndefined();
      expect(recorded(worker).at(-1)).toEqual({
        state: "active",
        count: 0,
        reported: false,
        lastMessage: "Pushed.",
      });
      expect(worker.timers.map((timer) => timer.delayMs)).toEqual([
        DEFAULT_STALL_LIMITS.resumeMs,
        DEFAULT_STALL_LIMITS.reminderMs,
      ]);
      expect(activityReports(worker).at(-1)).toMatchObject({
        activity: { phase: { nextReminderAt: expect.any(String) } },
      });

      const restored = await bootStalling({
        owed: failing,
        branch: branchAt({ state: "active", count: 1, reported: false }),
      });
      const settledAt = Date.UTC(2026, 11, 22, 1);
      const firedAt = settledAt + 60_000;
      const reportsBefore = activityReports(restored).length;
      try {
        setSystemTime(new Date(settledAt));
        expect(await restored.settles("Still pushing.")).toBeUndefined();
        expect(activityReports(restored).at(-1)).toMatchObject({
          activity: {
            phase: {
              nextReminderAt: new Date(settledAt + DEFAULT_STALL_LIMITS.reminderMs).toISOString(),
            },
          },
        });

        setSystemTime(new Date(firedAt));
        const armed = restored.timers.length;
        await fires(restored);
        const reported = Promise.withResolvers<void>();
        setImmediate(reported.resolve);
        await reported.promise;
        expect(steered(restored)).toEqual([]);
        expect(restored.timers).toHaveLength(armed + 1);
        expect(restored.timers.at(-1)?.delayMs).toBe(DEFAULT_STALL_LIMITS.reminderMs);
        expect(activityReports(restored)).toHaveLength(reportsBefore + 2);
        expect(activityReports(restored).at(-1)).toMatchObject({
          activity: {
            phase: {
              nextReminderAt: new Date(firedAt + DEFAULT_STALL_LIMITS.reminderMs).toISOString(),
            },
          },
        });
      } finally {
        setSystemTime();
      }

      restored.answersOwed(owesWork);
      await fires(restored);
      expect(steered(restored)).toEqual([steeredReminder(STALL_REMINDER)]);
    });

    for (const phase of ["accepting", "retro"] as const) {
      test(`an architect whose own issue stands in ${phase} reports the time of its next reminder`, async () => {
        const architect = await bootStalling({ role: "architect", phase });

        expect(await architect.settles("Waiting on the children of REPO-43.")).toBeUndefined();
        expect(steered(architect)).toEqual([]);
        expect(architect.timers.at(-1)?.delayMs).toBe(DEFAULT_STALL_LIMITS.reminderMs);
        expect(activityReports(architect).at(-1)).toMatchObject({
          activity: { phase: { nextReminderAt: expect.any(String) } },
        });
      });
    }

    test("an architect's timer steers in the task the daemon records for it, and never asks what it owes", async () => {
      const ownerTask = "Accept REPO-43: read its record and sign off or send it back.";
      const architect = await bootStalling({
        role: "architect",
        phase: "accepting",
        task: () => Response.json({ task: ownerTask }),
      });
      expect(architect.timers.map((timer) => timer.delayMs)).toEqual([
        DEFAULT_STALL_LIMITS.resumeMs,
      ]);

      await fires(architect);

      expect(steered(architect)).toEqual([
        steeredReminder(
          `You are between turns. This is the task Legion holds for your current step. Do it now:\n\n${ownerTask}`
        ),
      ]);
      expect(
        daemonRequests(architect.requests).filter(
          (request) => request.path === "/legion/v1/claims/owed"
        )
      ).toEqual([]);
      expect(recorded(architect)).toEqual([]);
    });

    const stopRowGuardMs = OWED_READ_BOUND_MS + ACTIVITY_REPORT_BOUND_MS + 10_000;
    // If this test fails because it is brittle, delete it.
    test(
      "a phase worker's session_stop finishes inside its bound when the daemon answers no route",
      async () => {
        useRowGuard(stopRowGuardMs);
        const owed = answersNever();
        const activity = answersNever();
        const worker = await bootStalling({ owed: owed.route, activity: activity.route });
        await worker.arrives(assignment);

        const ended: {
          settled?: { readonly value: unknown; readonly warnings: LoggedWarning[] };
          error?: unknown;
        } = {};
        const isEnded = () => ended.settled !== undefined || ended.error !== undefined;
        let elapsed: number;
        jest.useFakeTimers();
        try {
          const started = performance.now();
          void loggedWarnings(async () => worker.settles("Pushed.")).then(
            (settled) => {
              ended.settled = settled;
            },
            (error: unknown) => {
              ended.error = error;
            }
          );
          await turnsUntil("the owed read to reach the daemon", () => owed.signals.length > 0);
          jest.advanceTimersByTime(OWED_READ_BOUND_MS - 1);
          await turn();
          expect(owed.signals[0]?.aborted).toBe(false);
          expect(activity.signals).toEqual([]);
          jest.advanceTimersByTime(1);
          await turnsUntil(
            "the activity report to reach the daemon",
            () => activity.signals.length > 0 || isEnded()
          );
          expect(owed.signals[0]?.aborted).toBe(true);
          jest.advanceTimersByTime(ACTIVITY_REPORT_BOUND_MS - 1);
          await turn();
          expect(activity.signals[0]?.aborted).toBe(false);
          expect(isEnded()).toBe(false);
          jest.advanceTimersByTime(1);
          await turnsUntil("the turn end to settle", isEnded);
          elapsed = performance.now() - started;
        } finally {
          jest.useRealTimers();
        }
        if (ended.settled === undefined) throw ended.error;
        const { value: result, warnings } = ended.settled;

        expect(elapsed).toBeLessThan(7_000);
        expect(result).toBeUndefined();
        expect(owed.signals).toHaveLength(1);
        expect(owed.signals[0]?.aborted).toBe(true);
        expect(activity.signals).toHaveLength(1);
        expect(activity.signals[0]?.aborted).toBe(true);
        expect(
          warnings
            .filter(
              (warning) =>
                warning.message ===
                "legion: the daemon did not say what this claim owes; no reminder is sent"
            )
            .map((warning) => warning.context?.cause)
        ).toEqual([`no answer within ${OWED_READ_BOUND_MS}ms`]);
        expect(
          warnings
            .filter(
              (warning) =>
                warning.message ===
                "legion: this session's activity report did not reach the daemon"
            )
            .map((warning) => warning.context?.error)
        ).toEqual([`no answer within ${ACTIVITY_REPORT_BOUND_MS}ms`]);
      },
      stopRowGuardMs
    );

    test(
      "a phase worker's report between turns is not cut off at the turn-end bound, and no second one is sent while it is open",
      async () => {
        const jobsRunning = (...types: string[]): AsyncJobSnapshot => ({
          running: types.map((type, i) => ({
            id: `job_${i}`,
            type,
            status: "running",
            label: type,
            startTime: i,
          })),
          recent: [],
          delivery: { queued: 0, delivering: false, pendingJobIds: [] },
        });
        let jobs = jobsRunning();
        const signals: (AbortSignal | undefined)[] = [];
        let holding = false;
        let release: ((answer: Response) => void) | undefined;
        const activity = (init: RequestInit | undefined): Response | Promise<Response> => {
          const signal = init?.signal ?? undefined;
          signals.push(signal);
          if (!holding) return new Response(null, { status: 204 });
          const answer = Promise.withResolvers<Response>();
          signal?.addEventListener("abort", () => answer.reject(signal.reason), { once: true });
          release = answer.resolve;
          return answer.promise;
        };
        const worker = await bootStalling({ activity, asyncJobs: () => jobs });
        await worker.arrives(assignment);
        const answered = async (): Promise<void> => {
          const drained = Promise.withResolvers<void>();
          setImmediate(drained.resolve);
          await drained.promise;
        };

        const { warnings } = await loggedWarnings(async () => {
          await worker.settles("Pushed.");
          expect(activityReports(worker)).toHaveLength(1);

          jest.useFakeTimers();
          try {
            holding = true;
            jobs = jobsRunning("bash");
            await ticks(worker);
            expect(activityReports(worker)).toHaveLength(2);

            jest.advanceTimersByTime(ACTIVITY_REPORT_BOUND_MS + 300);
            await turn();
            expect(signals).toHaveLength(2);
            expect(signals[1]?.aborted).toBe(false);
            jobs = jobsRunning("bash", "task");
            await ticks(worker);
            expect(activityReports(worker)).toHaveLength(2);

            holding = false;
            release?.(new Response(null, { status: 204 }));
            await answered();
            await ticks(worker);
            expect(activityReports(worker)).toHaveLength(3);
            expect(activityReports(worker).at(-1)).toMatchObject({
              activity: { backgroundWork: { running: true, kinds: ["async-job", "subagent"] } },
            });
          } finally {
            jest.useRealTimers();
          }
        });

        expect(
          warnings.filter(
            (warning) =>
              warning.message === "legion: this session's activity report did not reach the daemon"
          )
        ).toEqual([]);
      },
      ACTIVITY_REPORT_BOUND_MS + 10_000
    );

    test("a phase worker's turn-end report of a retired claim writes no warning", async () => {
      const worker = await bootStalling({
        activity: () =>
          Response.json({ code: "CLAIM_RETIRED", error: "the claim is retired" }, { status: 409 }),
      });
      await worker.arrives(assignment);
      const { warnings } = await loggedWarnings(async () => worker.settles("Pushed."));
      expect(activityReports(worker)).toHaveLength(1);
      expect(
        warnings.filter(
          (warning) =>
            warning.message === "legion: this session's activity report did not reach the daemon"
        )
      ).toEqual([]);
    });

    test("a phase worker's failed activity reports write one warn line per claim per hour", async () => {
      const worker = await bootStalling({ activity: () => new Response("down", { status: 503 }) });
      await worker.arrives(assignment);
      const failedReports = async (): Promise<number> => {
        const { warnings } = await loggedWarnings(async () => worker.settles("Pushed."));
        return warnings.filter(
          (warning) =>
            warning.message === "legion: this session's activity report did not reach the daemon"
        ).length;
      };
      try {
        expect(await failedReports()).toBe(1);
        expect(await failedReports()).toBe(0);
        setSystemTime(new Date(Date.now() + 59 * 60_000));
        expect(await failedReports()).toBe(0);
        setSystemTime(new Date(Date.now() + 2 * 60_000));
        expect(await failedReports()).toBe(1);
      } finally {
        setSystemTime();
      }
    });

    test("each turn that ends in a moved session warns and sends no activity report", async () => {
      const worker = await bootStalling({});
      await worker.arrives(assignment);
      const moved: SessionContext = {
        ...worker.context,
        sessionManager: { ...worker.context.sessionManager, getSessionId: () => "ses_after_new" },
      };
      await hook(worker.handlers, "session_switch")(
        { type: "session_switch", reason: "new" },
        moved
      );
      const unsent = async (run: () => Promise<unknown>) => {
        const { warnings } = await loggedWarnings(run);
        return warnings
          .map((warning) => warning.context)
          .filter((context) => context?.claimSession === "ses_stall");
      };
      const movedSession = session(worker.handlers, moved);
      expect(await unsent(() => ticks(worker))).toEqual([]);
      for (const turnID of [1, 2]) {
        await movedSession.starts();
        const warnings = await unsent(async () => {
          await hook(worker.handlers, "session_stop")(
            { ...settlingOn("Pushed."), session_id: "ses_after_new", turn_id: turnID },
            moved
          );
          await movedSession.ends({ willContinue: false, messages: [] });
        });
        expect(warnings).toEqual([
          expect.objectContaining({ session: "ses_after_new", claimSession: "ses_stall" }),
        ]);
      }
      expect(activityReports(worker)).toEqual([]);
    });

    test("the reminder's owed check asks the owed route and never for the project", async () => {
      const worker = await bootStalling({});
      const before = worker.requests.length;
      await worker.arrives(assignment);

      expect(await worker.settles("Pushed.")).toEqual(followUp("handoff_complete"));

      const paths = worker.requests.slice(before).map((request) => request.path);
      expect(paths).toContain("/legion/v1/claims/owed");
      expect(paths).not.toContain("/legion/v1/state");
    });

    test("a request_backward_move closes nothing of its own: the daemon's answer after it decides the next settle", async () => {
      const worker = await bootStalling({});
      await worker.arrives(assignment);

      const result = await worker.legionTool.execute(
        "call-backward",
        {
          op: "request_backward_move",
          to: "implementing",
          reason: "the plan named the wrong file",
        },
        undefined,
        undefined,
        worker.context
      );

      expect(result).toEqual({ content: [{ type: "text", text: "{}" }], details: {} });
      worker.answersOwed(owesNothing);
      expect(await worker.settles("Asked for the move.")).toBeUndefined();
      expect(steered(worker)).toEqual([]);
      expect(worker.timers.map((timer) => timer.delayMs)).toEqual([
        DEFAULT_STALL_LIMITS.resumeMs,
        DEFAULT_STALL_LIMITS.reminderMs,
      ]);
    });

    test("a ready_for_update answer earns no continuation: the answering turn ends, and no timer is armed in the wait", async () => {
      onTestFinished(() => clearUpdateAnswered("ses_stall"));
      const worker = await bootStalling({});
      await worker.arrives(assignment);

      expect(hasUpdateAnswered("ses_stall")).toBe(false);
      const before = worker.requests.length;
      const result = await worker.legionTool.execute(
        "call-update",
        { op: "ready_for_update", round: "pod:9d3f0c7a-2b41-4a39-9f6b-6c1d0a7e5b22" },
        undefined,
        undefined,
        worker.context
      );

      expect(result).toEqual({ content: [{ type: "text", text: "{}" }], details: {} });
      expect(hasUpdateAnswered("ses_stall")).toBe(true);
      expect(daemonRequests(worker.requests.slice(before)).map((call) => call.path)).toEqual([
        "/legion/v1/issues/REPO-43/record",
        "/legion/v1/claims/ready-for-update",
      ]);
      expect(recorded(worker).at(-1)).toEqual({ state: "waiting", count: 0, reported: false });

      await hook(worker.handlers, "message_end")(ranTool, worker.context);
      const answered = "Pushed everything and answered; waiting for the new pod.";

      expect(await worker.settles(answered)).toBeUndefined();
      expect(steered(worker)).toEqual([]);
      expect(worker.timers.map((timer) => timer.delayMs)).toEqual([DEFAULT_STALL_LIMITS.resumeMs]);
      expect(recorded(worker).at(-1)).toEqual({
        state: "waiting",
        count: 0,
        reported: false,
        lastMessage: answered,
      });

      expect(await worker.settles("Still waiting for the pod.")).toBeUndefined();
      expect(worker.timers.map((timer) => timer.delayMs)).toEqual([DEFAULT_STALL_LIMITS.resumeMs]);
      expect(steered(worker)).toEqual([]);
    });

    test("a turn that ends with no ready_for_update leaves no update mark, and pi-legion's stop answer is one the runner joins with another extension's continuation", async () => {
      type StopAnswer = {
        readonly decision?: string;
        readonly continue?: boolean;
        readonly additionalContext?: string;
        readonly reason?: string;
      };
      const joinedStopAnswers = (answers: readonly unknown[]): StopAnswer | undefined => {
        let joined: StopAnswer | undefined;
        for (const answer of answers as readonly (StopAnswer | undefined)[]) {
          if (!answer) continue;
          if (answer.decision === "block") return answer;
          const text = answer.additionalContext || answer.reason;
          if (answer.continue === true && text) {
            joined =
              joined === undefined
                ? answer
                : {
                    continue: true,
                    additionalContext: `${joined.additionalContext || joined.reason}\n\n${text}`,
                  };
          }
        }
        return joined;
      };
      const staleAsks = { continue: true, additionalContext: "STALE-ASKS" };
      const worker = await bootStalling({});
      await worker.arrives(assignment);

      const reminded = await worker.settles("Pushed.");
      expect(reminded).toEqual(followUp("handoff_complete"));
      expect(reminded).not.toHaveProperty("decision");
      expect(hasUpdateAnswered("ses_stall")).toBe(false);
      const reminder = (reminded as StopAnswer).additionalContext;
      expect(joinedStopAnswers([reminded, staleAsks])).toEqual({
        continue: true,
        additionalContext: `${reminder}\n\nSTALE-ASKS`,
      });
      expect(joinedStopAnswers([staleAsks, reminded])).toEqual({
        continue: true,
        additionalContext: `STALE-ASKS\n\n${reminder}`,
      });
      const blocked = { decision: "block", reason: "BLOCKED" };
      expect(joinedStopAnswers([blocked, reminded])).toBe(blocked);

      worker.answersOwed(owesNothing);
      const quiet = await worker.settles("Answered the reviewer.");
      expect(quiet).toBeUndefined();
      expect(hasUpdateAnswered("ses_stall")).toBe(false);
      expect(joinedStopAnswers([quiet, staleAsks])).toBe(staleAsks);
    });

    // If this test fails because it is brittle, delete it.
    test("a successful handoff_complete posts the completion with a fresh grant and the commit found in the pane; once the daemon answers nothing is owed, no inbound message reminds, the daemon's update message included", async () => {
      const worker = await bootStalling({});
      await worker.arrives(assignment);

      const { result, calls } = await worker.completes();
      expect(result).toEqual({ content: [{ type: "text", text: "{}" }], details: {} });
      expect(calls).toEqual([
        { path: "/legion/v1/issues/REPO-43/record", body: undefined },
        {
          path: "/legion/v1/grants",
          body: {
            sessionId: "ses_stall",
            secret: worker.registration.secret,
            tree: "REPO-42",
            issue: "REPO-43",
          },
        },
        {
          path: "/legion/v1/handoff/complete",
          body: {
            grantId: "grant-stall",
            summary: "Done.",
            verdict: "",
            commit: ROOT_COMMIT,
          },
        },
      ]);
      worker.answersOwed(owesNothing);
      expect(await worker.settles("Reported.")).toBeUndefined();
      expect(steered(worker)).toEqual([]);
      expect(worker.timers.map((timer) => timer.delayMs)).toEqual([
        DEFAULT_STALL_LIMITS.resumeMs,
        DEFAULT_STALL_LIMITS.reminderMs,
      ]);

      await worker.arrives(envoyEvent);
      expect(await worker.settles("Answered the reviewer.")).toBeUndefined();

      await worker.arrives({
        message: {
          role: "user",
          content: [{ type: "text", text: "Your pod is being updated: push what you keep." }],
        },
      });
      expect(await worker.settles("Nothing of mine to push.")).toBeUndefined();
      expect(await worker.settles("Still nothing.")).toBeUndefined();
      for (const timer of [...worker.timers]) await timer.callback();
      expect(steered(worker)).toEqual([]);

      worker.answersOwed(owesWork);
      await worker.arrives(assignment);
      expect(await worker.settles("Round 2 pushed.")).toEqual(followUp(STALL_WORK));
    });

    const personsMessage = {
      message: {
        role: "user",
        attribution: "user",
        content: [{ type: "text", text: "Where is the dashboard?" }],
        timestamp: 1,
      },
    };

    test("a person's direct message to a role that owes nothing reminds of nothing; the daemon's answer, not the message, decides", async () => {
      const worker = await bootStalling({ owed: owesNothing });
      noteInjectedUserTurn("ses_stall", "Where is the dashboard?", "m-1");
      await worker.arrives(personsMessage);
      expect(await worker.settles("It is at /dash.")).toBeUndefined();

      worker.answersOwed(owesWork);
      await worker.arrives(assignment);
      expect(await worker.settles("Pushed.")).toEqual(followUp("handoff_complete"));
    });

    test("a person's direct message starts the count of reminders again, as its card did", async () => {
      const worker = await bootStalling({});
      await worker.arrives(assignment);
      expect(await worker.settles("Pushed.")).toEqual(followUp("handoff_complete"));
      expect(await worker.settles("Still pushing.")).toBeUndefined();

      noteInjectedUserTurn("ses_stall", "Where is the dashboard?", "m-1");
      await worker.arrives(personsMessage);
      expect(await worker.settles("It is at /dash.")).toEqual(followUp("handoff_complete"));
    });

    test("a person's /skill: starts the count of reminders again, as their Send does", async () => {
      const worker = await bootStalling({});
      await worker.arrives(assignment);
      expect(await worker.settles("Pushed.")).toEqual(followUp("handoff_complete"));
      expect(await worker.settles("Still pushing.")).toBeUndefined();

      noteTypedUserTurn("ses_stall", "m-1");
      await worker.arrives({
        message: {
          attribution: "user",
          content: "Run the review skill on src.",
          customType: "skill-prompt",
          display: true,
          role: "custom",
          tag: "m-1",
          timestamp: 3,
        },
      });
      expect(await worker.settles("Reviewed.")).toEqual(followUp("handoff_complete"));
    });

    test("a handoff_complete the daemon refuses is an error result naming its code, and the daemon still answers the work is owed", async () => {
      const worker = await bootStalling({
        complete: () =>
          Response.json(
            {
              error:
                "this completion of implementing at the same commit carried another report; send it again with the report it first carried",
              code: "HANDOFF_RETRY_CHANGED",
            },
            { status: 409 }
          ),
      });
      await worker.arrives(assignment);

      const { result, calls } = await worker.completes();
      expect(result).toMatchObject({
        content: [
          {
            type: "text",
            text: expect.stringContaining(
              "POST /legion/v1/handoff/complete failed with 409 HANDOFF_RETRY_CHANGED: this completion of implementing at the same commit carried another report"
            ),
          },
        ],
        isError: true,
      });
      expect(calls.map((call) => call.path)).toEqual([
        "/legion/v1/issues/REPO-43/record",
        "/legion/v1/grants",
        "/legion/v1/handoff/complete",
      ]);
      expect(await worker.settles("Reported.")).toEqual(followUp("handoff_complete"));
    });

    test("the Envoy extension's own notice (its session-id-changed notice) counts for nothing", async () => {
      const worker = await bootStalling({});
      await worker.arrives(assignment);
      expect(await worker.settles("Done, I think.")).toEqual(followUp("handoff_complete"));

      await worker.arrives({
        message: {
          ...envoyEvent.message,
          content: "envoy:\n  notice: session id changed",
          details: LOCAL_ENVOY_NOTICE,
        },
      });
      expect(await worker.settles("Noted the new session id.")).toBeUndefined();
      expect(recorded(worker).at(-1)).toEqual({
        state: "active",
        count: 1,
        reported: false,
        lastMessage: "Noted the new session id.",
      });

      await worker.arrives(envoyEvent);
      expect(await worker.settles("Read the answer.")).toEqual(followUp("handoff_complete"));
    });

    // If this test fails because it is brittle, delete it.
    test("a phase worker is refused the architect operations", async () => {
      const worker = await bootStalling({});
      await expect(
        worker.legionTool.execute(
          "call-release",
          { op: "release_children", issues: ["REPO-44"] },
          undefined,
          undefined,
          worker.context
        )
      ).resolves.toMatchObject({
        isError: true,
        content: [
          { type: "text", text: "release_children is not available to a phase-worker session" },
        ],
      });
    });

    test("a process made afresh reports nothing while the daemon answers that the claim owes nothing", async () => {
      const worker = await bootStalling({ owed: owesNothing });

      await fires(worker);
      expect(await worker.settles("Booted.")).toBeUndefined();
      await worker.arrives(envoyEvent);
      expect(await worker.settles("Read the notice.")).toBeUndefined();
      expect(steered(worker)).toEqual([]);
      expect(worker.timers.map((timer) => timer.delayMs)).toEqual([
        DEFAULT_STALL_LIMITS.resumeMs,
        DEFAULT_STALL_LIMITS.reminderMs,
        DEFAULT_STALL_LIMITS.reminderMs,
        DEFAULT_STALL_LIMITS.reminderMs,
      ]);

      const owing = await bootStalling({});
      await fires(owing);
      expect(steered(owing)).toEqual([steeredReminder(STALL_REMINDER)]);
    });

    test("a settle the host aborted sends nothing and leaves the stall unanswered", async () => {
      const worker = await bootStalling({});
      await worker.arrives(assignment);
      const aborted = new AbortController();
      aborted.abort();

      expect(await worker.settles("Interrupted.", aborted.signal)).toBeUndefined();
      expect(worker.timers.map((timer) => timer.delayMs)).toEqual([DEFAULT_STALL_LIMITS.resumeMs]);
      expect(await worker.settles("Done.")).toEqual(followUp("handoff_complete"));
    });

    // If this test fails because it is brittle, delete it.
    test("a resumed worker restores its reminder's rhythm from the transcript entries it wrote, and the daemon says what it owes", async () => {
      const waiting = await bootStalling({});
      await waiting.arrives(assignment);
      await waiting.settles("Waiting on CI.");
      const resumedOpen = await bootStalling({ branch: waiting.entries });
      await resumedOpen.arrives(envoyEvent);
      expect(await resumedOpen.settles("CI passed.")).toEqual(followUp("handoff_complete"));

      const completed = await bootStalling({});
      await completed.arrives(assignment);
      await completed.completes();
      const resumedClosed = await bootStalling({ branch: completed.entries, owed: owesNothing });
      await resumedClosed.arrives(envoyEvent);
      expect(await resumedClosed.settles("Answered the question.")).toBeUndefined();

      const afterReminder = await bootStalling({});
      await afterReminder.arrives(assignment);
      await afterReminder.settles("Pushed.");
      const resumedCounting = await bootStalling({ branch: afterReminder.entries });
      expect(await resumedCounting.settles("Still pushing.")).toBeUndefined();
      expect(resumedCounting.timers.map((timer) => timer.delayMs)).toEqual([
        DEFAULT_STALL_LIMITS.resumeMs,
        DEFAULT_STALL_LIMITS.reminderMs,
      ]);

      await fires(resumedCounting);
      expect(steered(resumedCounting)).toEqual([steeredReminder(STALL_REMINDER)]);
    });

    test("a sub-architect gets no continuation, and its timer steers nothing while the daemon records no task for it", async () => {
      const subArchitect = await bootStalling({ role: "architect", issue: "REPO-43" });
      await subArchitect.arrives(assignment);

      expect(await subArchitect.settles("Waves released.")).toBeUndefined();
      expect(subArchitect.timers.map((timer) => timer.delayMs)).toEqual([
        DEFAULT_STALL_LIMITS.resumeMs,
        DEFAULT_STALL_LIMITS.reminderMs,
      ]);
      await fires(subArchitect);
      expect(steered(subArchitect)).toEqual([]);
    });

    test("a root architect gets no continuation, and its settle arms its timer", async () => {
      const pane = await bootPane({
        role: "architect",
        issue: "REPO-42",
        sessionId: "ses_stall",
        extraRoutes: (url) =>
          url.pathname === "/legion/v1/issues/REPO-42/record"
            ? Response.json({
                key: "REPO-42",
                generation: 1,
                phase: "planning",
                status: "in_progress",
                repo: "acme/widgets",
                defaultBranch: "main",
                workers: {},
                completionPhase: "planning",
                completionRetroReport: false,
              })
            : undefined,
      });
      const root = session(pane.handlers, pane.context);
      await root.arrives(assignment);

      expect(await root.settles("Spec posted.")).toBeUndefined();
      expect(steered(pane)).toEqual([]);
      expect(pane.timers.map((timer) => timer.delayMs)).toEqual([
        DEFAULT_STALL_LIMITS.resumeMs,
        DEFAULT_STALL_LIMITS.reminderMs,
      ]);
      const legionTool = pane.tools.find((tool) => tool.name === "legion");
      await expect(
        legionTool?.execute(
          "call-root-complete",
          { op: "handoff_complete", summary: "Done." },
          undefined,
          undefined,
          pane.context
        )
      ).resolves.toMatchObject({
        isError: true,
        content: [
          {
            type: "text",
            text: "handoff_complete is not available to a root architect session but for the retro it does as the owner of a task that merges with no implementation step: its completion of the phase retro, where the daemon's record names that phase for this claim, or its report of a retro the record says this claim serves, sent with no check_opened_at",
          },
        ],
      });
    });

    test("the controller is never reminded", async () => {
      const controller = await launchedController({ sessionId: "ses_controller_nudge" });
      const context = controller.context("ses_controller_nudge");
      await hook(controller.handlers, "session_start")({}, context);
      const pane = session(controller.handlers, context);
      await pane.arrives(assignment);

      expect(await pane.settles("Admitted REPO-43.")).toBeUndefined();
      expect(steered(controller)).toEqual([]);
    });

    const listenerOnly = (sessionId: string): { readonly path: string }[] => {
      const requests: { readonly path: string }[] = [];
      process.env.ENVOY_URL = "http://envoy.test";
      globalThis.fetch = (async (input, init) => {
        const url = new URL(input.toString());
        requests.push({ path: url.pathname });
        const body = init?.body == null ? undefined : JSON.parse(init.body.toString());
        return Response.json({
          session_id: sessionId,
          machine_id: "machine",
          dir: "/tmp/legion-workspace",
          topics: [],
          ...deliveryFor(url.pathname, body, sessionId),
        });
      }) as typeof fetch;
      return requests;
    };

    test("a session with no Legion environment is never reminded", async () => {
      const requests = listenerOnly("ses_plain");
      const fixture = await createPi();
      legionExtension(fixture.pi);
      const context = sessionContext("ses_plain");
      await hook(fixture.handlers, "session_start")({}, context);
      const plain = session(fixture.handlers, context);
      await plain.arrives(assignment);

      expect(await plain.settles("Here is the answer.")).toBeUndefined();
      expect(steered(fixture)).toEqual([]);
      expect(fixture.entries.filter((entry) => entry.customType.startsWith("legion"))).toEqual([]);
      expect(requests.filter((request) => request.path.startsWith("/legion/"))).toEqual([]);
    });

    test("a task subagent of a phase worker is never reminded", async () => {
      const { childFile } = await createSubagentTranscriptPaths();
      const pane = await claimPane({
        role: "implementer",
        sessionId: "ses_subagent",
        sessionFile: childFile,
      });
      await pane.start();
      const subagent = session(pane.handlers, pane.context);
      await subagent.arrives(assignment);

      expect(await subagent.settles("Found the file.")).toBeUndefined();
      expect(steered(pane)).toEqual([]);
      expect(pane.timers).toEqual([]);
      expect(daemonRequests(pane.requests)).toEqual([]);
    });
  });

  // If this test fails because it is brittle, delete it.
  test("register_gate names the lookup and the reference when Dispatch cannot be reached", async () => {
    const pane = await bootPane({ role: "architect", issue: "REPO-42", sessionId: "ses_gate" });
    process.env.DISPATCH_URL = "http://dispatch.unreachable.test";
    process.env.DISPATCH_TOKEN = fixtureSecret("dsp");
    const paneFetch = globalThis.fetch;
    globalThis.fetch = (async (input, init) => {
      if (new URL(input.toString()).host === "dispatch.unreachable.test") {
        throw new TypeError("Unable to connect. Is the computer able to access the url?");
      }
      return paneFetch(input, init);
    }) as typeof fetch;
    const legion = pane.tools.find((tool) => tool.name === "legion");
    if (legion === undefined) throw new Error("the legion tool was not registered");

    await expect(
      legion.execute(
        "register-gate",
        { op: "register_gate", issue: "REPO-42", artifactId: "spec", version: 2 },
        undefined,
        undefined,
        pane.context
      )
    ).resolves.toMatchObject({
      isError: true,
      content: [
        {
          type: "text",
          text: 'register_gate could not look up document "spec" on REPO-42 in Dispatch: Dispatch at http://dispatch.unreachable.test is unreachable: TypeError (message withheld). If the Dispatch URL changed, restart this agent process so it picks up the new configuration.',
        },
      ],
    });
    expect(pane.requests.some((request) => request.path === "/legion/v1/gates/register")).toBe(
      false
    );
  });

  test("register_gate's document lookup names pi-legion and its release to Dispatch", async () => {
    const pane = await bootPane({ role: "architect", issue: "REPO-42", sessionId: "ses_gate_ua" });
    process.env.DISPATCH_URL = "http://dispatch.named.test";
    process.env.DISPATCH_TOKEN = fixtureSecret("dsp");
    const sent: { readonly path: string; readonly userAgent: string | null }[] = [];
    const paneFetch = globalThis.fetch;
    globalThis.fetch = (async (input, init) => {
      const url = new URL(input.toString());
      if (url.host === "dispatch.named.test") {
        sent.push({ path: url.pathname, userAgent: new Headers(init?.headers).get("user-agent") });
        throw new TypeError("Unable to connect. Is the computer able to access the url?");
      }
      return paneFetch(input, init);
    }) as typeof fetch;
    const legion = pane.tools.find((tool) => tool.name === "legion");
    if (legion === undefined) throw new Error("the legion tool was not registered");

    await legion.execute(
      "register-gate",
      { op: "register_gate", issue: "REPO-42", artifactId: "spec", version: 2 },
      undefined,
      undefined,
      pane.context
    );

    expect(sent.length).toBeGreaterThan(0);
    for (const request of sent) {
      expect(request.path).toStartWith("/api/v1/");
      expect(request.userAgent).toBe(`pi-legion/${pkg.version}`);
    }
  });

  test("register_gate looks the document up in the Dispatch of the envoy.json the Envoy entry chose", async () => {
    const profile = await mkdtemp(path.join(os.tmpdir(), "legion-profile-"));
    temporaryPaths.push(profile);
    const fileToken = fixtureSecret("file");
    const dispatchFile = (serverUrl: string) =>
      JSON.stringify({ dispatch: { enabled: true, serverUrl, token: fileToken } });
    await writeFile(
      path.join(profile, "envoy.json"),
      dispatchFile("https://profile.dispatch.example")
    );
    const handed = path.join(profile, "handed.json");
    await writeFile(handed, dispatchFile("https://handed.dispatch.example"));
    process.env.OMP_PROFILE = "work";
    process.env.PI_CODING_AGENT_DIR = profile;
    process.env.ENVOY_CONFIG_FILE = handed;
    const freshEntry = "../../pi-envoy/extensions/envoy.ts?profile";
    const { default: profileEnvoy }: { default: typeof envoyExtension } = await import(freshEntry);
    expect(process.env.ENVOY_CONFIG_FILE).toBe(path.join(profile, "envoy.json"));
    const pane = await bootPane({
      role: "architect",
      issue: "REPO-42",
      sessionId: "ses_gate_profile",
      envoyEntry: profileEnvoy,
    });
    const dispatchHosts: string[] = [];
    const paneFetch = globalThis.fetch;
    globalThis.fetch = (async (input, init) => {
      const host = new URL(input.toString()).host;
      if (host.endsWith("dispatch.example")) {
        dispatchHosts.push(host);
        throw Object.assign(new TypeError("Unable to connect"), { code: "ECONNREFUSED" });
      }
      return paneFetch(input, init);
    }) as typeof fetch;
    const legion = pane.tools.find((tool) => tool.name === "legion");
    if (legion === undefined) throw new Error("the legion tool was not registered");

    await legion.execute(
      "register-gate",
      { op: "register_gate", issue: "REPO-42", artifactId: "spec", version: 2 },
      undefined,
      undefined,
      pane.context
    );

    expect(dispatchHosts).toEqual(["profile.dispatch.example"]);
  });

  test("subscribes no claim to an issue's notice topic", async () => {
    await bootPane({ role: "architect", sessionId: "ses_notice_architect" });
    await bootPane({ role: "implementer", sessionId: "ses_notice_worker" });

    const subjects = natsConnections.flatMap((connection) => connection.subjects);
    expect(
      subjects.filter((subject) => subject.startsWith("notifications.legion.omp.REPO-"))
    ).toEqual([]);
  });

  for (const [status, sentence] of [
    [400, 'invalid request body: json: unknown field "pluginVersion"'],
    [403, "Invalid boot token"],
    [404, "no route"],
    [409, "Worker respawn must resume the same agent session"],
  ] as const) {
    // If this test fails because it is brittle, delete it.
    test(`a ${status} at claims/register exits the process with one line naming the route, status, and sentence`, async () => {
      const pane = await claimPane({
        role: "implementer",
        sessionId: `ses_refused_${status}`,
        register: () => Response.json({ error: sentence }, { status }),
      });

      await expect(pane.start()).rejects.toThrow("process would exit");
      expect(pane.exits).toEqual([1]);
      expect(pane.errors).toEqual([
        `[legion] claims/register registration failed (${status}): ${sentence}`,
      ]);
      expect(daemonRequests(pane.requests).map((request) => request.path)).toEqual([
        "/legion/v1/claims/register",
      ]);
      expect(pane.requests.some((request) => isRoleSetPath(request.path))).toBe(false);
    });
  }

  for (const status of [500, 503]) {
    // If this test fails because it is brittle, delete it.
    test(`a ${status} at claims/register stops the worker without replaying`, async () => {
      const pane = await claimPane({
        role: "implementer",
        sessionId: `ses_daemon_${status}`,
        register: () => Response.json({ error: "register failed" }, { status }),
      });

      await expect(pane.start()).rejects.toThrow("process would exit");
      expect(pane.exits).toEqual([1]);
      expect(daemonRequests(pane.requests).map((request) => request.path)).toEqual([
        "/legion/v1/claims/register",
      ]);
      expect(pane.errors).toEqual([
        `[legion] claims/register registration failed (${status}): register failed`,
      ]);
    });
  }

  test("a registration with an unknown transport outcome stops the worker without replaying", async () => {
    const pane = await claimPane({
      role: "implementer",
      sessionId: "ses_unreachable",
      register: () => {
        throw new TypeError("fetch failed");
      },
    });

    await expect(pane.start()).rejects.toThrow("process would exit");
    expect(pane.exits).toEqual([1]);
    expect(pane.errors).toEqual(["[legion] claims/register registration failed: fetch failed"]);
    expect(daemonRequests(pane.requests).map((request) => request.path)).toEqual([
      "/legion/v1/claims/register",
    ]);
  });

  test("claims/ready is retried on a 5xx and on a transport failure, three attempts a second apart", async () => {
    const posted = [1, 2, 3].map(() => Promise.withResolvers<void>());
    const recovered = await claimPane({
      role: "implementer",
      sessionId: "ses_ready_recovers",
      ready: (attempt) => {
        posted[attempt - 1]?.resolve();
        if (attempt === 1) return Response.json({ error: "daemon unavailable" }, { status: 503 });
        if (attempt === 2) throw new TypeError("fetch failed");
        return new Response(null, { status: 204 });
      },
    });
    const readyPosts = () =>
      daemonRequests(recovered.requests).filter((r) => r.path === "/legion/v1/claims/ready").length;
    jest.useFakeTimers();
    try {
      const booting = recovered.start();
      for (const failed of [1, 2]) {
        await settledInRealTime(
          `claims/ready attempt ${failed} to reach the daemon`,
          posted[failed - 1]?.promise
        );
        await turn();
        jest.advanceTimersByTime(999);
        await turn();
        expect(readyPosts()).toBe(failed);
        jest.advanceTimersByTime(1);
        await turn();
        expect(readyPosts()).toBe(failed + 1);
      }
      await booting;
    } finally {
      jest.useRealTimers();
    }
    expect(readyPosts()).toBe(3);
    expect(recovered.exits).toEqual([]);
  });

  test("claims/ready failing transiently three times ends the boot and exits once", async () => {
    const posted = [1, 2, 3].map(() => Promise.withResolvers<void>());
    const exhausted = await claimPane({
      role: "implementer",
      sessionId: "ses_ready_exhausted",
      ready: (attempt) => {
        posted[attempt - 1]?.resolve();
        return Response.json({ error: "daemon unavailable" }, { status: 503 });
      },
    });
    const readyPosts = () =>
      daemonRequests(exhausted.requests).filter((r) => r.path === "/legion/v1/claims/ready").length;
    jest.useFakeTimers();
    try {
      const booting = exhausted.start();
      void booting.catch(() => undefined);
      for (const failed of [1, 2]) {
        await settledInRealTime(
          `claims/ready attempt ${failed} to reach the daemon`,
          posted[failed - 1]?.promise
        );
        await turn();
        jest.advanceTimersByTime(999);
        await turn();
        expect(readyPosts()).toBe(failed);
        jest.advanceTimersByTime(1);
        await turn();
        expect(readyPosts()).toBe(failed + 1);
      }
      await expect(booting).rejects.toThrow("process would exit");
    } finally {
      jest.useRealTimers();
    }
    expect(
      daemonRequests(exhausted.requests).filter((r) => r.path === "/legion/v1/claims/ready")
    ).toHaveLength(3);
    expect(exhausted.exits).toEqual([1]);
  });

  test("a 4xx at claims/ready is not retried: the boot ends and the process exits once", async () => {
    const pane = await claimPane({
      role: "implementer",
      sessionId: "ses_ready_refused",
      ready: () => Response.json({ error: "Invalid session secret" }, { status: 403 }),
    });

    await expect(pane.start()).rejects.toThrow("process would exit");
    expect(
      daemonRequests(pane.requests).filter((r) => r.path === "/legion/v1/claims/ready")
    ).toHaveLength(1);
    expect(pane.exits).toEqual([1]);
  });

  test("a claim that regains its Envoy role reports ready again", async () => {
    let holder: string | undefined = "ses_regain";
    const secondReady = Promise.withResolvers<void>();
    let readies = 0;
    const pane = await claimPane({
      role: "implementer",
      sessionId: "ses_regain",
      roleHolder: () => holder,
      readyPosted: () => {
        readies += 1;
        if (readies === 2) secondReady.resolve();
      },
    });
    await pane.start();
    await firstTurn(pane);

    holder = "";
    pane.intervals[0]?.();
    await settled("the regained role's second claims/ready", secondReady.promise);

    const readyBodies = daemonRequests(pane.requests).filter(
      (request) => request.path === "/legion/v1/claims/ready"
    );
    expect(readyBodies).toHaveLength(2);
    expect(readyBodies[0]).toEqual({
      path: "/legion/v1/claims/ready",
      body: {
        claimToken: pane.claimToken,
        sessionId: "ses_regain",
        secret: pane.registration.secret,
        generation: pane.registration.generation,
      },
    });
    expect(readyBodies[1]).toEqual(readyBodies[0]);
    expect(readyBodies[0]?.body).not.toHaveProperty("capabilities");
    expect(readyBodies[1]?.body).not.toHaveProperty("capabilities");
  });

  describe("the capability report a session measures on its interval", () => {
    const MEASURED_TOOLS = ["web_search", ...ENVOY_TOOL_NAMES];
    const IMPLEMENTER_DUE_TICK = CAPABILITY_FIRST_DUE_TICK + LEGION_ROLES.indexOf("implementer");
    const searchAnswer: SearchQueryResult = {
      content: [{ type: "text", text: "[1] Jujutsu" }],
      details: { response: { provider: "stub" } },
    };

    const capabilityReport = (body: unknown): LegionCapabilityReportBody | undefined =>
      typeof body === "object" && body !== null && "capabilities" in body
        ? LegionCapabilityReport.parse(body.capabilities)
        : undefined;

    const measurements = (calls: readonly string[]): number =>
      calls.filter((name) => name === "loadMCPConfigs").length;

    const ticks = async (pane: ClaimPane, count: number): Promise<void> => {
      for (let reading = 0; reading < count; reading += 1) {
        for (const tick of pane.intervals) await tick();
      }
    };

    const drain = async (): Promise<void> => {
      for (let pass = 0; pass < 3; pass += 1) await turn();
    };

    interface CapabilitySession {
      readonly pane: ClaimPane;
      readonly calls: string[];
      readonly reports: LegionCapabilityReportBody[];
      readonly readySignals: (AbortSignal | undefined)[];
      readonly reported: (nth: number) => Promise<void>;
    }

    interface ReportGate {
      readonly promise: Promise<void>;
      readonly resolve: () => void;
    }

    const capabilitySession = async (
      options: {
        readonly role?: LegionStepRole;
        readonly sessionId?: string;
        readonly idle?: () => boolean;
        readonly host?: Partial<CapabilityHost>;
        readonly ready?: (attempt: number) => Response | Promise<Response>;
        readonly promptAgents?: readonly string[];
        readonly agentsExposed?: boolean;
        readonly capabilityHost?: (calls: string[]) => CapabilityHost;
        readonly workspace?: string;
      } = {}
    ): Promise<CapabilitySession> => {
      const calls: string[] = [];
      const reports: LegionCapabilityReportBody[] = [];
      const readySignals: (AbortSignal | undefined)[] = [];
      const gates = new Map<number, ReportGate>();
      const pane = await claimPane({
        role: options.role ?? "implementer",
        sessionId: options.sessionId ?? `ses_capability_${options.role ?? "implementer"}`,
        agentsExposed: options.agentsExposed ?? true,
        promptAgents: options.promptAgents,
        capabilityHost: () =>
          options.capabilityHost?.(calls) ?? recordingCapabilityHost(calls, options.host),
        idle: options.idle,
        ready: options.ready,
        workspace: options.workspace,
        extraRoutes: (url, body, init) => {
          if (url.pathname === "/legion/v1/claims/activity") {
            return new Response(null, { status: 204 });
          }
          if (url.pathname === "/legion/v1/claims/ready") {
            const report = capabilityReport(body);
            if (report !== undefined) {
              reports.push(report);
              readySignals.push(init?.signal ?? undefined);
              gates.get(reports.length)?.resolve();
            }
          }
          return undefined;
        },
      });
      pane.activeTools.push(...MEASURED_TOOLS);
      await pane.start();
      return {
        pane,
        calls,
        reports,
        readySignals,
        reported: (nth) => {
          const gate = gates.get(nth) ?? Promise.withResolvers<void>();
          gates.set(nth, gate);
          if (reports.length >= nth) gate.resolve();
          return settled(`the session's report ${nth} to reach the daemon`, gate.promise);
        },
      };
    };

    test("a session whose context answers nothing about its idleness measures at its due tick, and at no tick before it", async () => {
      const session = await capabilitySession({ sessionId: "ses_capability_due" });
      expect(session.pane.context.isIdle).toBeUndefined();

      await ticks(session.pane, IMPLEMENTER_DUE_TICK - 1);
      await drain();
      expect(measurements(session.calls)).toBe(0);
      expect(session.reports).toEqual([]);

      await ticks(session.pane, 1);
      await session.reported(1);
      await drain();

      expect(measurements(session.calls)).toBe(1);
      const report = session.reports[0];
      expect(report?.rows.map((row) => row.name)).toEqual([...LIVE_CAPABILITIES]);
      expect(report?.rows.every((row) => row.ok)).toBe(true);
      expect(
        daemonRequests(session.pane.requests).filter(
          (request) => request.path === "/legion/v1/claims/ready"
        )
      ).toEqual([
        {
          path: "/legion/v1/claims/ready",
          body: {
            claimToken: session.pane.claimToken,
            sessionId: "ses_capability_due",
            secret: session.pane.registration.secret,
            generation: session.pane.registration.generation,
          },
        },
        {
          path: "/legion/v1/claims/ready",
          body: {
            claimToken: session.pane.claimToken,
            sessionId: "ses_capability_due",
            secret: session.pane.registration.secret,
            generation: session.pane.registration.generation,
            capabilities: report,
          },
        },
      ]);
    });

    test("a tick whose idle answer reads false starts no measurement, and the next idle tick measures", async () => {
      let idle = false;
      const session = await capabilitySession({
        sessionId: "ses_capability_busy",
        idle: () => idle,
      });

      await ticks(session.pane, IMPLEMENTER_DUE_TICK + 2);
      await drain();
      expect(measurements(session.calls)).toBe(0);
      expect(session.reports).toEqual([]);

      idle = true;
      await ticks(session.pane, 1);
      await session.reported(1);

      expect(measurements(session.calls)).toBe(1);
      expect(session.reports[0]?.rows.every((row) => row.ok)).toBe(true);
    });

    test("a tick that finds this session's measurement still running starts no second one", async () => {
      const searching = Promise.withResolvers<void>();
      const answer = Promise.withResolvers<SearchQueryResult>();
      const session = await capabilitySession({
        sessionId: "ses_capability_running",
        host: {
          runSearchQuery: () => {
            searching.resolve();
            return answer.promise;
          },
        },
      });

      await ticks(session.pane, IMPLEMENTER_DUE_TICK);
      await settled("the measurement's search to start", searching.promise);
      expect(measurements(session.calls)).toBe(1);

      await ticks(session.pane, 1);
      await drain();
      expect(measurements(session.calls)).toBe(1);
      expect(session.reports).toEqual([]);

      answer.resolve(searchAnswer);
      await session.reported(1);

      expect(measurements(session.calls)).toBe(1);
      expect(session.reports).toHaveLength(1);
      expect(session.reports[0]?.rows.every((row) => row.ok)).toBe(true);
    });

    // If this test fails because it is brittle, delete it.
    test("the six roles of a pod come due one tick apart: the architect at the sixth tick, the merger at the eleventh", async () => {
      expect(CAPABILITY_FIRST_DUE_TICK).toBe(6);
      expect(CAPABILITY_FIRST_DUE_TICK + LEGION_ROLES.length - 1).toBe(11);
      for (const [index, role] of LEGION_ROLES.entries()) {
        const session = await capabilitySession({ role, sessionId: `ses_capability_${role}` });
        const due = CAPABILITY_FIRST_DUE_TICK + index;

        await ticks(session.pane, due - 1);
        await drain();
        expect(measurements(session.calls), `the ${role} measures before tick ${due}`).toBe(0);

        await ticks(session.pane, 1);
        await session.reported(1);
        expect(measurements(session.calls), `the ${role} measures at tick ${due}`).toBe(1);
      }
    });

    test("the schedule ticks on a 5 s interval of its own, whatever period the session's activity readings run on", async () => {
      const periodMs = 250;
      process.env.LEGION_SESSION_ACTIVITY_PERIOD_MS = String(periodMs);
      const session = await capabilitySession({ sessionId: "ses_capability_period" });
      const { intervals, intervalPeriods } = session.pane;
      const armedAt = (ms: number) => intervals.filter((_, index) => intervalPeriods[index] === ms);
      const readings = armedAt(periodMs);
      expect(readings).toHaveLength(1);
      expect(armedAt(CAPABILITY_TICK_MS).length).toBeGreaterThan(0);

      for (let reading = 0; reading < 2 * IMPLEMENTER_DUE_TICK; reading += 1) readings[0]?.();
      await drain();
      expect(measurements(session.calls)).toBe(0);
      expect(
        session.pane.requests.filter((request) => request.path === "/legion/v1/claims/activity")
      ).toHaveLength(1);

      for (let tick = 1; tick < IMPLEMENTER_DUE_TICK; tick += 1) {
        for (const scheduled of armedAt(CAPABILITY_TICK_MS)) scheduled();
      }
      await drain();
      expect(measurements(session.calls)).toBe(0);
      for (const scheduled of armedAt(CAPABILITY_TICK_MS)) scheduled();
      await session.reported(1);
      expect(measurements(session.calls)).toBe(1);
    });

    test("a role of an issue's plan comes due after the six, at the twelfth tick", async () => {
      const due = CAPABILITY_FIRST_DUE_TICK + LEGION_ROLES.length;
      expect(due).toBe(12);
      const session = await capabilitySession({
        role: "checker",
        sessionId: "ses_capability_checker",
      });

      await ticks(session.pane, due - 1);
      await drain();
      expect(measurements(session.calls), `the checker measures before tick ${due}`).toBe(0);

      await ticks(session.pane, 1);
      await session.reported(1);
      expect(measurements(session.calls), `the checker measures at tick ${due}`).toBe(1);
    });

    test("a row that failed on its budget is measured again, and the second report is a measurement of its own", async () => {
      const budgets = { checkMs: 250, reportMs: 2000 };
      setLegionCapabilityBudgetsForTests(budgets);
      const measuredFrom = Date.UTC(2026, 10, 14, 9, 30);
      const workspace = paneWorkspaceDirectory();
      const skills = path.join(workspace, ".omp", "skills");
      const skill = path.join(skills, "probe", "SKILL.md");
      const skillsAsked = Promise.withResolvers<void>();
      let searches = 0;
      const session = await capabilitySession({
        sessionId: "ses_capability_afresh",
        workspace,
        host: {
          runSearchQuery: () => {
            searches += 1;
            return searches === 1
              ? Promise.withResolvers<SearchQueryResult>().promise
              : Promise.resolve(searchAnswer);
          },
          namesIn: async (directory) => (directory === skills ? ["probe"] : []),
          kindOf: async (file) => (file === skill ? "file" : undefined),
          loadSkills: async () => {
            skillsAsked.resolve();
            return { skills: [{ filePath: skill }] };
          },
        },
      });

      await ticks(session.pane, IMPLEMENTER_DUE_TICK - 1);
      const skillsRead = settled(
        "the first measurement's repository-extensions row to ask for the skills",
        skillsAsked.promise
      );
      jest.useFakeTimers({ now: measuredFrom });
      try {
        await ticks(session.pane, 1);
        await skillsRead;
        await turn();
        jest.advanceTimersByTime(budgets.checkMs);
        await turn();
      } finally {
        jest.useRealTimers();
      }
      await session.reported(1);
      await drain();
      const first = session.reports[0];
      expect(first?.rows.find((row) => row.name === "web-search")).toEqual({
        name: "web-search",
        ok: false,
        detail: "did not finish within 250 ms",
      });
      expect(first?.rows.filter((row) => row.ok)).toHaveLength(5);
      expect(first?.measuredAt).toBe(new Date(measuredFrom).toISOString());
      expect(first?.elapsedMs).toBe(budgets.checkMs);

      await ticks(session.pane, CAPABILITY_RETRY_TICKS - 1);
      await drain();
      expect(measurements(session.calls)).toBe(1);

      const secondReported = session.reported(2);
      jest.useFakeTimers({ now: measuredFrom + budgets.checkMs });
      try {
        await ticks(session.pane, 1);
        await secondReported;
      } finally {
        jest.useRealTimers();
      }
      await drain();

      const second = session.reports[1];
      expect(second?.rows.map((row) => row.name)).toEqual([...LIVE_CAPABILITIES]);
      expect(second?.rows.every((row) => row.ok)).toBe(true);
      expect(second?.measuredAt).toBe(new Date(measuredFrom + budgets.checkMs).toISOString());
      expect(measurements(session.calls)).toBe(2);
      expect(session.calls.filter((name) => name === "discoverAgents")).toHaveLength(2);
      expect(session.calls.filter((name) => name === "disabledAgents")).toHaveLength(2);
      expect(session.calls.filter((name) => name === "runSearchQuery")).toHaveLength(2);
      expect(session.calls.filter((name) => name === "loadSkills")).toHaveLength(2);
      expect(session.calls.filter((name) => name === "run")).toHaveLength(4);
    });

    test("a measurement that keeps failing a row is spent three times in all, and no later tick measures again", async () => {
      setLegionCapabilityBudgetsForTests({ checkMs: 20, reportMs: 500 });
      const session = await capabilitySession({
        sessionId: "ses_capability_attempts",
        host: { runSearchQuery: () => Promise.withResolvers<SearchQueryResult>().promise },
      });

      await ticks(session.pane, IMPLEMENTER_DUE_TICK);
      await session.reported(1);
      await drain();
      for (const attempt of [2, 3]) {
        await ticks(session.pane, CAPABILITY_RETRY_TICKS);
        await session.reported(attempt);
        await drain();
      }
      expect(CAPABILITY_ATTEMPTS).toBe(3);
      expect(measurements(session.calls)).toBe(CAPABILITY_ATTEMPTS);
      expect(session.reports).toHaveLength(CAPABILITY_ATTEMPTS);

      await ticks(session.pane, CAPABILITY_RETRY_TICKS * 4);
      await drain();

      expect(measurements(session.calls)).toBe(3);
      expect(session.reports).toHaveLength(3);
      expect(
        session.reports.every((report) =>
          report.rows.some((row) => row.name === "web-search" && !row.ok)
        )
      ).toBe(true);
    });

    test("a first report the daemon takes with every row present is the only one the session sends", async () => {
      const session = await capabilitySession({ sessionId: "ses_capability_settled" });

      await ticks(session.pane, IMPLEMENTER_DUE_TICK);
      await session.reported(1);
      await drain();
      expect(session.reports[0]?.rows.every((row) => row.ok)).toBe(true);

      await ticks(session.pane, CAPABILITY_RETRY_TICKS * 4);
      await drain();

      expect(measurements(session.calls)).toBe(1);
      expect(session.reports).toHaveLength(1);
    });

    test("a turn that starts while the measurement runs holds its report until an idle tick", async () => {
      let idle = true;
      const searching = Promise.withResolvers<void>();
      const answer = Promise.withResolvers<SearchQueryResult>();
      const session = await capabilitySession({
        sessionId: "ses_capability_held",
        idle: () => idle,
        host: {
          runSearchQuery: () => {
            searching.resolve();
            return answer.promise;
          },
        },
      });

      await ticks(session.pane, IMPLEMENTER_DUE_TICK);
      await settled("the measurement's search to start", searching.promise);
      idle = false;
      answer.resolve(searchAnswer);
      await drain();
      expect(measurements(session.calls)).toBe(1);
      expect(session.reports).toEqual([]);

      await ticks(session.pane, 1);
      await drain();
      expect(session.reports).toEqual([]);
      expect(measurements(session.calls)).toBe(1);

      idle = true;
      await ticks(session.pane, 1);
      await session.reported(1);

      expect(session.reports).toHaveLength(1);
      expect(session.reports[0]?.rows.every((row) => row.ok)).toBe(true);
      expect(measurements(session.calls)).toBe(1);
    });

    // If this test fails because it is brittle, delete it.
    test("a report the daemon refuses and one lost in transport each cost one log line, and the session measures again at its next due tick", async () => {
      const session = await capabilitySession({
        sessionId: "ses_capability_refused",
        ready: (attempt) => {
          if (attempt === 2) return Response.json({ error: "claim is suspended" }, { status: 409 });
          if (attempt === 3) throw new Error("connection refused");
          return new Response(null, { status: 204 });
        },
      });

      const { warnings } = await loggedWarnings(async () => {
        await ticks(session.pane, IMPLEMENTER_DUE_TICK);
        await session.reported(1);
        await drain();
        await ticks(session.pane, CAPABILITY_RETRY_TICKS);
        await session.reported(2);
        await drain();
        await ticks(session.pane, CAPABILITY_RETRY_TICKS);
        await session.reported(3);
        await drain();
      });

      expect(session.pane.exits).toEqual([]);
      expect(measurements(session.calls)).toBe(3);
      expect(session.reports).toHaveLength(3);
      const failures = warnings.filter(
        (warning) =>
          warning.message === "legion: this session's capability report did not reach the daemon"
      );
      expect(failures).toHaveLength(2);
      expect(failures.map((warning) => warning.context?.issue)).toEqual(["REPO-43", "REPO-43"]);
      expect(String(failures[0]?.context?.error)).toContain("409: claim is suspended");
      expect(String(failures[1]?.context?.error)).toContain("connection refused");
      expect(warnings.filter((warning) => warning.message.includes("activity report"))).toEqual([]);
    });

    test("the measurement reads the registration's promptAgents against the task tool's agents", async () => {
      const session = await capabilitySession({
        sessionId: "ses_capability_prompt_agents",
        promptAgents: ["oracle", "plan-reviewer"],
        host: { disabledAgents: async () => ["oracle"] },
      });

      await ticks(session.pane, IMPLEMENTER_DUE_TICK);
      await session.reported(1);
      await drain();

      expect(session.reports[0]?.rows[0]).toEqual({
        name: "subagents",
        ok: false,
        detail:
          "agents the prompts dispatch that the task tool does not resolve: plan-reviewer; disabled by task.disabledAgents: oracle",
      });
      expect(session.pane.exits).toEqual([]);
    });

    // If this test fails because it is brittle, delete it.
    test("a session whose host exposes no pi.agents measures a subagents row that says so", async () => {
      const session = await capabilitySession({
        sessionId: "ses_capability_no_agents",
        agentsExposed: false,
      });

      await ticks(session.pane, IMPLEMENTER_DUE_TICK);
      await session.reported(1);
      await drain();

      expect(session.reports[0]?.rows[0]).toEqual({
        name: "subagents",
        ok: false,
        detail: "pi.agents is not exposed",
      });
      expect(session.pane.exits).toEqual([]);
    });

    test("a measurement that fails outright costs the report alone: one log line, no report, and the next due tick measures again", async () => {
      let hosts = 0;
      const session = await capabilitySession({
        sessionId: "ses_capability_no_host",
        capabilityHost: (calls) => {
          hosts += 1;
          if (hosts === 1) throw new Error("no capability host in this pane");
          return recordingCapabilityHost(calls);
        },
      });

      const { warnings } = await loggedWarnings(async () => {
        await ticks(session.pane, IMPLEMENTER_DUE_TICK);
        await drain();
        expect(measurements(session.calls)).toBe(0);
        expect(session.reports).toEqual([]);

        await ticks(session.pane, CAPABILITY_RETRY_TICKS - 1);
        await drain();
        expect(measurements(session.calls)).toBe(0);

        await ticks(session.pane, 1);
        await session.reported(1);
        await drain();
      });

      const failures = warnings.filter(
        (warning) => warning.message === "legion: this session's capability measurement failed"
      );
      expect(failures).toHaveLength(1);
      expect(failures[0]?.context?.claim).toBe(session.pane.claimToken);
      expect(failures[0]?.context?.issue).toBe("REPO-43");
      expect(String(failures[0]?.context?.error)).toContain("no capability host in this pane");
      expect(hosts).toBe(2);
      expect(measurements(session.calls)).toBe(1);
      expect(session.reports).toHaveLength(1);
      expect(session.reports[0]?.rows.every((row) => row.ok)).toBe(true);
      expect(session.pane.exits).toEqual([]);
    });

    test("a measurement that fails outright at every attempt is spent three times in all, and no later tick measures again", async () => {
      let hosts = 0;
      const session = await capabilitySession({
        sessionId: "ses_capability_no_host_ever",
        capabilityHost: () => {
          hosts += 1;
          throw new Error("no capability host in this pane");
        },
      });

      const { warnings } = await loggedWarnings(async () => {
        await ticks(
          session.pane,
          IMPLEMENTER_DUE_TICK + CAPABILITY_ATTEMPTS * CAPABILITY_RETRY_TICKS
        );
        await drain();
      });

      expect(hosts).toBe(CAPABILITY_ATTEMPTS);
      expect(
        warnings.filter(
          (warning) => warning.message === "legion: this session's capability measurement failed"
        )
      ).toHaveLength(CAPABILITY_ATTEMPTS);
      expect(session.reports).toEqual([]);
      expect(session.pane.exits).toEqual([]);
    });

    test("a send the daemon takes and never answers is bounded: the request is aborted, the tick ends, the failure costs one log line, and the session measures again at its next due tick", async () => {
      setLegionCapabilitySendTimeoutForTests(50);
      const session = await capabilitySession({
        sessionId: "ses_capability_hung",
        ready: (attempt) =>
          attempt === 2
            ? Promise.withResolvers<Response>().promise
            : new Response(null, { status: 204 }),
      });
      const bounded = Promise.withResolvers<void>();

      const armedTimers = spyOn(globalThis, "setTimeout");
      const clearedTimers = spyOn(globalThis, "clearTimeout");
      let secondBounds: NodeJS.Timeout[] = [];
      let cleared: unknown[] = [];
      const { warnings } = await loggedWarnings(async () => {
        const stopSink = logger.registerLogSink((entry) => {
          if (entry.message.includes("capability report did not reach the daemon")) {
            bounded.resolve();
          }
        });
        try {
          await ticks(session.pane, IMPLEMENTER_DUE_TICK);
          await session.reported(1);
          await settled("the log line that the send's bound passed", bounded.promise);
          await drain();
          armedTimers.mockClear();
          clearedTimers.mockClear();
          await ticks(session.pane, CAPABILITY_RETRY_TICKS);
          await session.reported(2);
          await drain();
          secondBounds = armedTimers.mock.calls.flatMap((call, index) =>
            call[1] === 50 ? [armedTimers.mock.results[index]?.value as NodeJS.Timeout] : []
          );
          cleared = clearedTimers.mock.calls.map(([handle]) => handle);
        } finally {
          stopSink();
          armedTimers.mockRestore();
          clearedTimers.mockRestore();
        }
      });

      expect(measurements(session.calls)).toBe(2);
      expect(session.reports).toHaveLength(2);
      expect(session.reports[1]?.rows.every((row) => row.ok)).toBe(true);
      expect(session.pane.exits).toEqual([]);
      const failures = warnings.filter(
        (warning) =>
          warning.message === "legion: this session's capability report did not reach the daemon"
      );
      expect(failures).toHaveLength(1);
      expect(failures[0]?.context?.issue).toBe("REPO-43");
      expect(String(failures[0]?.context?.error)).toContain("claims/ready did not answer within");
      const hung = session.readySignals[0];
      expect(hung?.aborted).toBe(true);
      expect(String((hung?.reason as Error | undefined)?.message)).toContain(
        "claims/ready did not answer within 50 ms"
      );
      expect(session.readySignals[1]?.aborted).toBe(false);
      expect(secondBounds).toHaveLength(1);
      expect(cleared).toContain(secondBounds[0]);
    });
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
  readonly commands: RegisteredCommand[];
  readonly title: HostTitle;
  readonly models: HostModels;
  readonly handlers: Map<string, Handler>;
  readonly context: (sessionId: string, sessionFile?: string) => SessionContext;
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
  readonly grant?: () => Response;
  readonly startMessage?: string;
  readonly stateFixture?: string;
  readonly onRequest?: (path: string) => void;
  readonly answer?: (
    path: string,
    body: Record<string, unknown> | undefined
  ) => Response | undefined;
  readonly roleClaim?: () => Response | undefined | Promise<Response | undefined>;
  readonly sendUserMessage?: () => Promise<void>;
  readonly daemonContract?: number;
}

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
    options.onRequest?.(url.pathname);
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
    if (url.pathname === "/legion/v1/issues/status") return Response.json({});
    if (url.pathname === "/legion/v1/claims/ready") return new Response(null, { status: 204 });
    if (url.pathname.startsWith("/legion/")) {
      return Response.json({ error: "no route" }, { status: 404 });
    }
    if (url.pathname === "/v1/roles/set") {
      const refused = body?.role === token ? await options.roleClaim?.() : undefined;
      if (refused !== undefined) return refused;
      if (
        body?.soft === true &&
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
    bindEnvoy: options.order !== "legion.ts",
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
    commands: fixture.commands,
    title: fixture.title,
    models: fixture.models,
    handlers: fixture.handlers,
    context: (sessionId, sessionFile = `/tmp/${sessionId}.jsonl`) =>
      sessionContext(sessionId, sessionFile, undefined, fixture.title),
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
  "legion: re-claiming the controller for this session failed (POST /legion/v1/claims/register failed with 403: capability revoked). Until a re-claim succeeds, controller wakes and merges will not reach this session, and the `legion` tool's set_status and its other operations that call the daemon have no controller grant to mint and fail.";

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

describe.skipIf(skip)("the operator-launched controller (LEGION_CONTROLLER=1)", () => {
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
        "start-turn-status",
        { op: "set_status", issue: "REPO-42", status: "todo", sequence: 17 },
        undefined,
        undefined,
        context
      )
    ).resolves.toEqual({ content: [{ type: "text", text: "{}" }], details: {} });
    expect(daemonRequests(controller.requests.slice(requestsBeforeTool))).toEqual([
      { path: "/legion/v1/state", body: undefined },
      {
        path: "/legion/v1/grants",
        body: { sessionId: "ses_controller_role_refused", secret: controller.registration.secret },
      },
      {
        path: "/legion/v1/issues/status",
        body: {
          grantId: "controller-grant-1",
          issue: "REPO-42",
          status: "todo",
          expectedSequence: 17,
        },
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
          "legion: re-claiming the controller for this session failed (role claims are closed). The session keeps its controller registration, so the `legion` tool's set_status still works, but until a re-claim succeeds controller wakes and merges will not reach this session.",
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

  test("a phase worker marks no unsent start turn at session_start", async () => {
    const pane = await claimPane({ role: "implementer", sessionId: "ses_worker_no_mark" });
    process.env.LEGION_CONTROLLER_START_MESSAGE = "Legion controller start: inherited";

    await pane.start();

    expect(pane.exits).toEqual([]);
    expect(pane.requests.map((request) => request.path)).toContain("/legion/v1/claims/ready");
    expect(envoyPluginInterface().startupTurn).toBeUndefined();
  });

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
    expect(claims).toBe(5 * LISTENER_CALL_ATTEMPTS);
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
      1_000 + 2_000 + 4_000 + 8_000 + CONTROLLER_CLAIM_BUSY_ATTEMPTS * BUSY_CLAIM_TRANSPORT_WAITS_MS
    );
    expect(claims).toBe(CONTROLLER_CLAIM_BUSY_ATTEMPTS * LISTENER_CALL_ATTEMPTS);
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
  test("set_status fails naming the daemon's refusal when it refuses the controller grant", async () => {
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
        { op: "set_status", issue: "REPO-42", status: "icebox", sequence: 17 },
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
      "/legion/v1/issues/status"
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
      expect(paneTicks).toHaveLength(2);
      const reasserted = controller.nextSoftClaim();
      for (const tick of paneTicks) tick();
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

  test("the controller's legion tool reads the whole state without a grant and sets a status with a grant minted from its registration secret", async () => {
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
    const requestsBeforeStatus = controller.requests.length;
    for (const parameters of [
      { op: "set_status", issue: "REPO-42", status: "todo" },
      { op: "set_status", issue: "REPO-42", status: "todo", sequence: 0 },
    ]) {
      await expect(
        legion.execute("controller-status-unfenced", parameters, undefined, undefined, context)
      ).resolves.toEqual({
        content: [
          {
            type: "text",
            text: "set_status requires sequence, the last_seq of your newest reading of the issue",
          },
        ],
        details: {},
        isError: true,
      });
    }
    expect(daemonRequests(controller.requests.slice(requestsBeforeStatus))).toEqual([]);
    await expect(
      legion.execute(
        "controller-status",
        { op: "set_status", issue: "REPO-42", status: "todo", sequence: 17 },
        undefined,
        undefined,
        context
      )
    ).resolves.toEqual({ content: [{ type: "text", text: "{}" }], details: {} });
    expect(daemonRequests(controller.requests.slice(requestsAfterClaim))).toEqual([
      { path: "/legion/v1/state", body: undefined },
      {
        path: "/legion/v1/grants",
        body: { sessionId: "ses_controller_tool", secret: controller.registration.secret },
      },
      {
        path: "/legion/v1/issues/status",
        body: {
          grantId: "controller-grant-1",
          issue: "REPO-42",
          status: "todo",
          expectedSequence: 17,
        },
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

    for (const tick of ticks) tick();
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
    for (const tick of ticks) tick();
    await settled("the notice that this session no longer holds the role", refused.promise);
    connectGate.resolve();
    await starting;
    await new Promise<void>((resolve) => setImmediate(resolve));

    expect(await followedTopics(first, firstContext)).not.toContain(topic);
    expect(unregisteredTopics(first.requests, "ses_controller_first")).toEqual([[topic]]);
    const requestsBefore = first.requests.length;
    for (const tick of ticks) tick();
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
      for (const tick of ticks) tick();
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
      for (const tick of ticks) tick();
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
      for (const tick of ticks) tick();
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
      for (const tick of ticks) tick();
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

describe.skipIf(skip)("a Legion session's title", () => {
  test("a phase worker is titled by its role and issue before its role claim registers it with Envoy", async () => {
    const worker = await bootPane({ role: "implementer" });
    await firstTurn(worker);

    expect(worker.title.set).toEqual(["Legion implementer · REPO-43"]);
    expect(registrationBeforeClaim(worker.requests, worker.claimToken)).toMatchObject({
      title: "Legion implementer · REPO-43",
    });
  });

  test("the session's title file holds the Legion title for the pane's first dispatch command", async () => {
    const worker = await bootPane({ role: "implementer", sessionId: "ses_title_file" });

    expect(worker.title.set).toEqual(["Legion implementer · REPO-43"]);
    expect(readSessionTitle(sessionDirectory(process.env, "ses_title_file"))).toBe(
      "Legion implementer · REPO-43"
    );
  });

  test("a root architect is titled by its tree's issue", async () => {
    const pane = await bootPane({
      role: "architect",
      issue: "REPO-42",
      sessionId: "ses_root_title",
    });
    await firstTurn(pane);

    expect(pane.title.set).toEqual(["Legion architect · REPO-42"]);
    expect(registrationBeforeClaim(pane.requests, pane.claimToken)).toMatchObject({
      title: "Legion architect · REPO-42",
    });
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
    const worker = await bootPane({
      role: "reviewer",
      title: { name: "Reviewing the flaky e2e", source: "user" },
    });
    await firstTurn(worker);

    expect(worker.title.set).toEqual([]);
    expect(registrationBeforeClaim(worker.requests, worker.claimToken)).toMatchObject({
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

describe.skipIf(skip)("the recreated-workspace notice", () => {
  const notices = (pane: ClaimPane) =>
    pane.sentMessages.flatMap((message, i) =>
      "customType" in message && message.customType === "legion-workspace-recreated"
        ? [{ message, options: pane.sentMessageOptions[i] }]
        : []
    );
  // If this test fails because it is brittle, delete it.
  test("a resume told LEGION_WORKSPACE_RECREATED=true saves one notice ahead of its next turn", async () => {
    process.env.LEGION_WORKSPACE_RECREATED = "true";
    const history = [
      { type: "message", message: { role: "user", content: [{ type: "text", text: "TURN-1" }] } },
      {
        type: "message",
        message: { role: "assistant", content: [{ type: "text", text: "reply 1" }] },
      },
      { type: "message", message: { role: "user", content: [{ type: "text", text: "TURN-2" }] } },
      {
        type: "message",
        message: { role: "assistant", content: [{ type: "text", text: "reply 2" }] },
      },
    ];
    const pane = await bootPane({ role: "implementer", issue: "REPO-43", branch: history });
    expect(notices(pane)).toEqual([
      {
        message: {
          customType: "legion-workspace-recreated",
          content: expect.stringContaining("legion/REPO-43"),
          display: true,
          details: { id: expect.any(String) },
        },
        options: { deliverAs: "steer", triggerTurn: false },
      },
    ]);
    expect(JSON.stringify(notices(pane))).not.toMatch(/\bmain\b/);
    expect(JSON.stringify(notices(pane))).toContain(
      "dispatch handoff-read --issue REPO-43 --phase <phase>"
    );
  });

  test("a resume told false, or nothing, saves no notice", async () => {
    for (const value of ["false", undefined]) {
      if (value === undefined) delete process.env.LEGION_WORKSPACE_RECREATED;
      else process.env.LEGION_WORKSPACE_RECREATED = value;
      const pane = await bootPane({ role: "implementer", sessionId: `ses_recreated_${value}` });
      expect(notices(pane)).toEqual([]);
      expect(
        await pane.handlers.get("before_agent_start")?.({ prompt: "task" }, pane.context)
      ).toBeUndefined();
    }
  });

  test("a session that is no Legion session saves no notice", async () => {
    process.env.LEGION_WORKSPACE_RECREATED = "true";
    const fixture = await createPi({ bindEnvoy: false });
    legionExtension(fixture.pi);
    await fixture.handlers.get("session_start")?.({}, sessionContext("ses_person"));
    expect(fixture.sentMessages).toEqual([]);
    expect(
      await fixture.handlers.get("before_agent_start")?.(
        { prompt: "task" },
        sessionContext("ses_person")
      )
    ).toBeUndefined();
  });

  const recoveryPane = async (branch: () => readonly unknown[]) => {
    process.env.LEGION_WORKSPACE_RECREATED = "true";
    const pane = await bootPane({ role: "implementer", issue: "REPO-43" });
    const sent = notices(pane)[0]?.message;
    const id =
      sent !== undefined && "details" in sent && typeof sent.details?.id === "string"
        ? sent.details.id
        : undefined;
    const beforeAgentStart = pane.handlers.get("before_agent_start");
    const requestOf = pane.handlers.get("context");
    if (id === undefined || beforeAgentStart === undefined || requestOf === undefined) {
      throw new Error("the pane sent no notice, or registered no before_agent_start or context");
    }
    const context = {
      ...pane.context,
      sessionManager: { ...pane.context.sessionManager, getBranch: branch },
    };
    return { pane, id, beforeAgentStart, requestOf, context };
  };
  const entry = (id: string) => ({
    type: "custom_message",
    customType: "legion-workspace-recreated",
    content: "Your workspace was recreated since your last turn: …",
    display: true,
    details: { id },
  });
  const copy = (id: string) => ({
    role: "custom",
    customType: "legion-workspace-recreated",
    content: "…",
    details: { id },
  });
  const task = { role: "user", content: [{ type: "text", text: "TURN-2" }] };
  const turn = (role: "user" | "assistant", text: string) => ({
    type: "message",
    message: { role, content: [{ type: "text", text }] },
  });

  test("a prompt whose recovery dropped the saved notice carries it again, once", async () => {
    let branch: readonly unknown[] = [];
    const { id, pane, beforeAgentStart, requestOf, context } = await recoveryPane(() => branch);
    branch = [
      turn("user", "TURN-1"),
      { type: "message", message: { role: "assistant", content: [], stopReason: "length" } },
      entry(id),
    ];

    expect(await beforeAgentStart({ prompt: "task" }, context)).toBeUndefined();
    expect(await requestOf({ messages: [copy(id), task, copy(id)] }, context)).toBeUndefined();
    branch = branch.slice(0, 1);
    expect(await beforeAgentStart({ prompt: "task" }, context)).toEqual({
      message: {
        customType: "legion-workspace-recreated",
        content: expect.stringContaining("from what was pushed to legion/REPO-43"),
        display: true,
        details: { id },
      },
    });
    await pane.handlers.get("agent_start")?.({}, context);
    expect(await beforeAgentStart({ prompt: "task" }, context)).toBeUndefined();
    expect(await requestOf({ messages: [copy(id), task, copy(id)] }, context)).toEqual({
      messages: [copy(id), task],
    });
    expect(await requestOf({ messages: [copy(id), task] }, context)).toBeUndefined();
  });

  test("a second request with another copy of the notice keeps the first request as its prefix", async () => {
    let branch: readonly unknown[] = [];
    const { id, beforeAgentStart, requestOf, context } = await recoveryPane(() => branch);
    branch = [entry(id)];
    const ctx = {
      ...context,
      model: {
        id: "gpt-6.2",
        api: "openai-responses",
        reasoning: true,
        thinking: { prefixBinding: true },
        compat: { supportsDeveloperRole: true },
      },
    };
    expect(await beforeAgentStart({ prompt: "task" }, ctx)).toBeUndefined();
    const notice = copy(id);
    const first = [notice, task];
    const firstResult = await requestOf({ messages: first }, ctx);
    expect(firstResult ?? { messages: first }).toEqual({ messages: [notice, task] });

    branch = [];
    expect(await beforeAgentStart({ prompt: "retry task" }, ctx)).toEqual({
      message: expect.objectContaining({ details: { id } }),
    });
    const duplicate = { ...notice, content: "The same notice sent again." };
    const nextTask = turn("user", "TURN-3").message;
    const second = [...first, duplicate, nextTask];
    expect(await requestOf({ messages: second }, ctx)).toEqual({
      messages: [...first, nextTask],
    });
  });

  test("a notice an earlier recreation saved does not stand in for this process's", async () => {
    let branch: readonly unknown[] = [];
    const { id, beforeAgentStart, requestOf, context } = await recoveryPane(() => branch);
    const earlier = "an-earlier-process";
    for (const recovered of [
      [turn("user", "TURN-1"), entry(earlier), turn("user", "X"), turn("assistant", "reply X")],
      [turn("user", "TURN-1"), turn("assistant", "reply 1"), entry(earlier), turn("user", "X")],
    ]) {
      branch = recovered;
      expect(await beforeAgentStart({ prompt: "task" }, context)).toEqual({
        message: expect.objectContaining({ details: { id } }),
      });
    }
    expect(
      await requestOf({ messages: [copy(earlier), copy(id), task, copy(id)] }, context)
    ).toEqual({ messages: [copy(earlier), copy(id), task] });
  });

  test("a prompt whose host moves to another session after the notice check's older entries load, before the check resumes, carries no notice", async () => {
    const { pane, beforeAgentStart } = await recoveryPane(() => []);
    const asked = pane.context.sessionManager.getSessionId();
    let moved = false;
    let loaded = false;
    const context: SessionContext = {
      ...pane.context,
      sessionManager: {
        ...pane.context.sessionManager,
        getSessionId: () => (moved ? "ses_notice_left_for" : asked),
        isHistoryLoaded: () => loaded,
        loadHistory: async () => {
          loaded = true;
        },
        readReducer: (reducer, query) => {
          if (reducer.id === "pi-legion.workspace-notices") {
            if (!loaded) {
              throw new TestSessionHistoryNotLoadedError("read the notices before the cut");
            }
            queueMicrotask(() => {
              moved = true;
            });
          }
          return reducer.read(foldReducer(reducer, [], []), Date.now(), query);
        },
      },
    };

    expect(await beforeAgentStart({ prompt: "task" }, context)).toBeUndefined();
    expect(loaded).toBe(true);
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
  const runHooks = async (
    pane: { readonly handlers: Map<string, Handler> },
    context: SessionContext
  ): Promise<void> => {
    await pane.handlers.get("before_agent_start")?.({ prompt: "task" }, context);
    await pane.handlers.get("context")?.({ messages: [] }, context);
  };

  test("an architect's settled refusal is one failure recorded with Oh My Pi, and the entry sets no model and writes nothing", async () => {
    const pane = await bootPane({ role: "architect", issue: "REPO-42" });

    await refusedRun(pane, pane.context);
    await runHooks(pane, pane.context);

    expect(pane.models.failures).toEqual([failureOf(OPUS)]);
    expect(pane.models.set).toEqual([]);
    expect(records(pane)).toEqual([]);
  });

  test("a refusal of the route the router moved the session to is that route's failure, and a clean turn records nothing", async () => {
    const pane = await bootPane({ role: "implementer", issue: "REPO-43" });
    pane.models.current = SONNET;

    await refusedRun(pane, pane.context, SONNET);
    await hook(pane.handlers, "agent_end")(
      { messages: [{ role: "assistant", stopReason: "stop" }] },
      pane.context
    );

    expect(pane.models.failures).toEqual([failureOf(SONNET)]);
    expect(pane.models.set).toEqual([]);
  });

  const recorded = {
    type: "custom",
    customType: EARLIER_RECORD,
    data: {
      arming: { restoreTo: OPUS, entryId: "mc-fallback", dueAt: 1, cause: "refusal" },
      levels: { [OPUS]: 3 },
    },
  };

  test("a relaunched worker takes no return from a record an earlier build wrote, and records its own refusal with Oh My Pi", async () => {
    const pane = await bootPane({ role: "implementer", issue: "REPO-43", branch: [recorded] });
    pane.models.current = SONNET;

    await runHooks(pane, pane.context);
    expect(pane.models.set).toEqual([]);

    await refusedRun(pane, pane.context, SONNET);
    expect(pane.models.failures).toEqual([failureOf(SONNET)]);
    expect(records(pane)).toEqual([]);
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
    const pane = await bootPane({ role: "implementer", issue: "REPO-43" });
    pane.models.current = SONNET;
    const landed: SessionContext = {
      ...pane.context,
      sessionManager: { ...pane.context.sessionManager, getBranch: () => earlierFallback },
    };

    await pane.handlers.get("session_switch")?.({ reason: "switch" }, landed);
    await runHooks(pane, landed);
    await refusedRun(pane, landed, SONNET);

    expect(pane.models.set).toEqual([]);
    expect(pane.models.failures).toEqual([failureOf(SONNET)]);
    expect(records(pane)).toEqual([]);
  });

  test("a session that holds no Legion claim records nothing, and a claimed one records its refusal", async () => {
    const unclaimed = await claimPane({ role: "implementer", issue: "REPO-43" });
    await refusedRun(unclaimed, unclaimed.context);
    expect(unclaimed.models.failures).toEqual([]);
    expect(unclaimed.models.set).toEqual([]);
    expect(unclaimed.entries).toEqual([]);

    const claimed = await bootPane({ role: "implementer", issue: "REPO-44" });
    await refusedRun(claimed, claimed.context);
    expect(claimed.models.failures).toEqual([failureOf(OPUS)]);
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
    await runHooks(controller, session);
    await refusedRun(controller, session, SONNET);

    expect(controller.models.failures).toEqual([failureOf(SONNET)]);
    expect(records(controller)).toEqual([]);
    expect(controller.models.set).toEqual([]);
  });
});

describe("the stall watch the plugin's entry arms", () => {
  const CODE = "while True:\n    pass\n";
  const stuckCall = {
    toolName: "eval",
    toolCallId: "toolu_stuck",
    input: { code: CODE },
  };

  const shortLimits = (): void => {
    process.env.LEGION_STALL_CALL_BOUND_MS = "1";
    process.env.LEGION_STALL_CALL_GRACE_MS = "0";
    process.env.LEGION_STALL_STEP_MS = "0";
  };

  const tree: StallProcessTree = {
    read: true,
    processes: [
      { pid: 11, command: "omp --mode rpc", startedAt: 1, state: "S", cpuMs: 10 },
      {
        pid: 12,
        command: "/usr/bin/python3 -u /tmp/omp-python-runner-1.py",
        startedAt: 2,
        state: "R",
        cpuMs: 20,
        toolCallId: stuckCall.toolCallId,
      },
    ],
  };

  const fakeProcesses = (ended: StallCall[]): StallWatchdogProcesses => ({
    tree: () => tree,
    endCall: (call) => {
      ended.push(call);
      return 1;
    },
  });

  const records = (entries: readonly AppendedEntry[]): StallWatchRecord[] =>
    entries
      .filter((entry) => entry.customType === STALL_WATCH_ENTRY)
      .map((entry) => entry.data as StallWatchRecord);

  const sweeps = async (
    intervals: readonly (() => void)[],
    entries: readonly AppendedEntry[],
    wanted: number
  ): Promise<StallWatchRecord[]> => {
    if (intervals.length === 0) throw new Error("this session armed no interval to sweep on");
    for (const tick of intervals) tick();
    return until(`the stall watch to have written ${wanted} records`, () => {
      const written = records(entries);
      return written.length >= wanted && written;
    }).catch((error: unknown) => {
      throw new Error(`${(error as Error).message}: it wrote ${JSON.stringify(records(entries))}`, {
        cause: error,
      });
    });
  };

  const anHourPasses = (): void => {
    setSystemTime(new Date(Date.now() + 3_600_000));
  };
  afterEach(() => {
    setSystemTime();
  });

  const callStarts = async (pane: ClaimPane, context = pane.context): Promise<void> => {
    await hook(pane.handlers, "tool_call")(stuckCall, context);
    await hook(pane.handlers, "tool_execution_start")(stuckCall, context);
    anHourPasses();
  };

  // If this test fails because it is brittle, delete it.
  test("the tool_call handler records the call's arguments and returns at once: it awaits nothing, blocks nothing and revises nothing", async () => {
    shortLimits();
    setLegionStallProcessesForTests(() => fakeProcesses([]));
    const pane = await bootPane({
      role: "implementer",
      sessionId: "ses_stall_tool_call",
    });

    const toolCall = pane.handlersFor("tool_call").at(-1);
    if (toolCall === undefined) throw new Error("the entry registered no tool_call handler");
    const answer = toolCall(stuckCall, pane.context);
    await hook(pane.handlers, "tool_execution_start")(
      { toolName: "eval", toolCallId: stuckCall.toolCallId, args: {} },
      pane.context
    );
    expect(await answer).toBeUndefined();
    anHourPasses();

    const { value: written } = await loggedWarnings(() => sweeps(pane.intervals, pane.entries, 1));
    const evidence = written[0] as StallEvidenceRecord;
    expect(evidence.kind).toBe("evidence");
    expect(evidence.tool).toBe("eval");
    expect(evidence.arguments).toContain('code="while True:');
  });

  test("a worker's session carries a stuck call up the whole ladder: the evidence, its own processes, the turn, then this process", async () => {
    shortLimits();
    const ended: StallCall[] = [];
    setLegionStallProcessesForTests(() => fakeProcesses(ended));
    let aborts = 0;
    const pane = await bootPane({
      role: "implementer",
      sessionId: "ses_stall_ladder",
      abort: () => {
        aborts += 1;
      },
    });
    await callStarts(pane);

    const { value: ladder } = await loggedWarnings(async () => {
      const first = await sweeps(pane.intervals, pane.entries, 2);
      expect(first.map((record) => record.kind)).toEqual(["evidence", "step"]);
      expect(ended.map((call) => call.toolCallId)).toEqual([stuckCall.toolCallId]);
      await sweeps(pane.intervals, pane.entries, 3);
      expect(aborts).toBe(1);
      return sweeps(pane.intervals, pane.entries, 4);
    });

    expect(ladder.slice(1).map((record) => (record as StallStepTranscript).step)).toEqual([
      "end-processes",
      "abort-turn",
      "exit-process",
    ]);
    const restart = pane.sentMessages.filter(
      (message) => "customType" in message && message.customType === STALL_RESTART_MESSAGE
    );
    expect(restart).toHaveLength(1);
    expect(restart[0]).toMatchObject({ content: expect.stringContaining(stuckCall.toolCallId) });
    expect(pane.exits).toEqual([STALL_EXIT_CODE]);
    const session = classifySession(process.env);
    if (session.kind !== "phase-worker") throw new Error("expected a phase worker");
    expect(
      JSON.parse(await readFile(stallExitsFile(pane.stateDir, session), "utf8"))
    ).toMatchObject({ exits: 1, who: "repo-43-implementer" });
  });

  test("a root architect's session sweeps on the same interval", async () => {
    shortLimits();
    const ended: StallCall[] = [];
    setLegionStallProcessesForTests(() => fakeProcesses(ended));
    const pane = await bootPane({
      role: "architect",
      issue: "REPO-42",
      sessionId: "ses_stall_architect",
    });
    await callStarts(pane);

    const { value: written } = await loggedWarnings(() => sweeps(pane.intervals, pane.entries, 2));

    expect(written.map((record) => record.kind)).toEqual(["evidence", "step"]);
    expect((written[0] as StallEvidenceRecord).session).toBe("root-architect");
    expect(ended.map((call) => call.toolCallId)).toEqual([stuckCall.toolCallId]);
  });

  test.each(["loads its stall state's older entries", "titles the session"] as const)(
    "a start whose host moves to another session while it %s still registers the legion tool and arms the stall watch",
    async (moving) => {
      shortLimits();
      const ended: StallCall[] = [];
      setLegionStallProcessesForTests(() => fakeProcesses(ended));
      let current = "ses_stall_start_asked";
      const moves = () => {
        current = "ses_stall_start_moved_to";
      };
      let loaded = moving === "titles the session";
      const pane = await claimPane({
        role: "implementer",
        sessionId: current,
        order: "legion.ts",
        roleHolder: () => current,
        setSessionName: async () => {
          if (moving === "titles the session") moves();
        },
      });
      const context: SessionContext = {
        ...pane.context,
        sessionManager: {
          ...pane.context.sessionManager,
          getSessionId: () => current,
          getSessionFile: () => `/tmp/${current}.jsonl`,
          getBranch: () => {
            if (!loaded) {
              throw new TestSessionHistoryNotLoadedError("read the stall state before the cut");
            }
            return [];
          },
          isHistoryLoaded: () => loaded,
          loadHistory: async () => {
            loaded = true;
            moves();
          },
        },
      };

      await hook(pane.handlers, "session_start")({}, context);

      expect(current).toBe("ses_stall_start_moved_to");
      expect(pane.tools.map((tool) => tool.name)).toContain("legion");
      expect(pane.activeTools).toContain("legion");
      await callStarts(pane, context);
      const { value: written } = await loggedWarnings(() =>
        sweeps(pane.intervals, pane.entries, 2)
      );
      expect(written.map((record) => record.kind)).toEqual(["evidence", "step"]);
      expect(ended.map((call) => call.toolCallId)).toEqual([stuckCall.toolCallId]);
    }
  );

  test("the controller stops escalating at abort even if the host has not ended the call", async () => {
    shortLimits();
    const ended: StallCall[] = [];
    setLegionStallProcessesForTests(() => fakeProcesses(ended));
    const controller = await launchedController({ sessionId: "ses_stall_controller" });
    const intervals: (() => void)[] = [];
    let aborts = 0;
    const context: SessionContext = {
      ...controller.context("ses_stall_controller"),
      abort: () => {
        aborts += 1;
      },
      setInterval: (callback) => {
        intervals.push(callback);
      },
    };
    await hook(controller.handlers, "session_start")({}, context);

    await hook(controller.handlers, "tool_call")(stuckCall, context);
    await hook(controller.handlers, "tool_execution_start")(stuckCall, context);
    anHourPasses();
    const { value: written } = await loggedWarnings(() => sweeps(intervals, controller.entries, 2));

    expect(written.map((record) => record.kind)).toEqual(["evidence", "step"]);
    expect((written[0] as StallEvidenceRecord).session).toBe("controller");
    expect(ended.map((call) => call.toolCallId)).toEqual([stuckCall.toolCallId]);

    await sweeps(intervals, controller.entries, 3);
    expect(aborts).toBe(1);
    const restartIndex = controller.sentMessages.findIndex(
      (message) => "customType" in message && message.customType === STALL_RESTART_MESSAGE
    );
    expect(restartIndex).toBeGreaterThanOrEqual(0);
    expect(controller.sentMessageOptions[restartIndex]).toMatchObject({ triggerTurn: true });

    const otherCall = { ...stuckCall, toolCallId: "toolu_other" };
    await hook(controller.handlers, "tool_execution_start")(otherCall, context);
    anHourPasses();
    for (const tick of intervals) tick();
    await until("the sweep to reach the next call", () =>
      records(controller.entries).find((record) => record.toolCallId === otherCall.toolCallId)
    );
    expect(controller.exits).toEqual([]);
    expect(
      records(controller.entries)
        .filter((record) => record.kind === "step" && record.toolCallId === stuckCall.toolCallId)
        .map((record) => (record as StallStepTranscript).step)
    ).toEqual(["end-processes", "abort-turn"]);
  });

  test("a `task` subagent's session arms no sweep and records nothing: its last step would end the worker with it", async () => {
    shortLimits();
    setLegionStallProcessesForTests(() => fakeProcesses([]));
    const { childFile } = await createSubagentTranscriptPaths();
    const pane = await bootPane({
      role: "implementer",
      sessionId: "ses_stall_subagent",
      sessionFile: childFile,
    });

    await callStarts(pane);

    expect(pane.intervals).toEqual([]);
    expect(records(pane.entries)).toEqual([]);
  });

  test("a subagent's own call never reaches the worker's watch, whichever instance the host hands it to", async () => {
    shortLimits();
    const ended: StallCall[] = [];
    setLegionStallProcessesForTests(() => fakeProcesses(ended));
    const pane = await bootPane({ role: "implementer", sessionId: "ses_stall_parent" });
    const subagent: SessionContext = { ...pane.context, agent: { kind: "sub" } };

    await callStarts(pane, subagent);
    for (const tick of pane.intervals) tick();
    expect(records(pane.entries)).toEqual([]);

    await hook(pane.handlers, "tool_call")(
      { toolName: "task", toolCallId: "toolu_task", input: { prompt: "do the work" } },
      pane.context
    );
    await hook(pane.handlers, "tool_execution_start")(
      { toolName: "task", toolCallId: "toolu_task", args: {} },
      pane.context
    );
    await hook(pane.handlers, "turn_end")(
      { message: { role: "assistant", stopReason: "stop" } },
      subagent
    );
    anHourPasses();
    const { value: written } = await loggedWarnings(() => sweeps(pane.intervals, pane.entries, 2));

    expect(written.map((record) => record.kind)).toEqual(["evidence", "step"]);
    expect((written[0] as StallEvidenceRecord).tool).toBe("task");
    expect(ended.map((call) => call.toolCallId)).toEqual(["toolu_task"]);
  });

  test("a subagent's run settling closes none of the worker's calls, so its stuck one is still judged", async () => {
    shortLimits();
    const ended: StallCall[] = [];
    setLegionStallProcessesForTests(() => fakeProcesses(ended));
    const pane = await bootPane({ role: "implementer", sessionId: "ses_stall_sub_agent_end" });
    const subagent: SessionContext = { ...pane.context, agent: { kind: "sub" } };
    await callStarts(pane);

    await hook(pane.handlers, "agent_end")(
      { messages: [{ role: "assistant", stopReason: "stop" }] },
      subagent
    );

    const { value: written } = await loggedWarnings(() => sweeps(pane.intervals, pane.entries, 2));

    expect(written.map((record) => [record.kind, record.toolCallId])).toEqual([
      ["evidence", stuckCall.toolCallId],
      ["step", stuckCall.toolCallId],
    ]);
    expect(ended.map((call) => call.toolCallId)).toEqual([stuckCall.toolCallId]);
  });

  test("a subagent's run cancelled on its own closes none of the worker's calls, so its stuck one is still judged", async () => {
    shortLimits();
    const ended: StallCall[] = [];
    setLegionStallProcessesForTests(() => fakeProcesses(ended));
    const pane = await bootPane({ role: "implementer", sessionId: "ses_stall_sub_message_end" });
    const subagent: SessionContext = { ...pane.context, agent: { kind: "sub" } };
    await callStarts(pane);

    await hook(pane.handlers, "message_end")(
      { message: { role: "assistant", stopReason: "aborted" } },
      subagent
    );

    const { value: written } = await loggedWarnings(() => sweeps(pane.intervals, pane.entries, 2));

    expect(written.map((record) => [record.kind, record.toolCallId])).toEqual([
      ["evidence", stuckCall.toolCallId],
      ["step", stuckCall.toolCallId],
    ]);
    expect(ended.map((call) => call.toolCallId)).toEqual([stuckCall.toolCallId]);
  });

  test("a subagent's `tool_call` is kept out of the worker's open calls, which the first rung counts", async () => {
    shortLimits();
    const ended: StallCall[] = [];
    let openCalls: () => readonly StallCall[] = () => {
      throw new Error("the entry armed no watch, so it built no process host");
    };
    setLegionStallProcessesForTests((deps) => {
      openCalls = deps.openCalls;
      return fakeProcesses(ended);
    });
    const pane = await bootPane({ role: "implementer", sessionId: "ses_stall_open_calls" });
    const subagent: SessionContext = { ...pane.context, agent: { kind: "sub" } };
    const openIds = (): string[] => openCalls().map((call) => call.toolCallId);

    await callStarts(pane);
    expect(openIds()).toEqual([stuckCall.toolCallId]);

    const subagentCall = { toolName: "eval", toolCallId: "toolu_sub", input: { code: "1 + 1" } };
    await hook(pane.handlers, "tool_call")(subagentCall, subagent);
    expect(openIds()).toEqual([stuckCall.toolCallId]);

    await hook(pane.handlers, "tool_execution_start")(subagentCall, subagent);
    await hook(pane.handlers, "tool_execution_end")({ toolCallId: "toolu_sub" }, subagent);
    await hook(pane.handlers, "tool_result")(
      { toolName: "eval", toolCallId: "toolu_sub", input: {}, details: {}, isError: false },
      subagent
    );
    expect(openIds()).toEqual([stuckCall.toolCallId]);
  });

  test("a subagent's call ending closes none of the worker's, though a provider can give the two the same id", async () => {
    shortLimits();
    const ended: StallCall[] = [];
    setLegionStallProcessesForTests(() => fakeProcesses(ended));
    const pane = await bootPane({ role: "implementer", sessionId: "ses_stall_sub_close" });
    const subagent: SessionContext = { ...pane.context, agent: { kind: "sub" } };
    await callStarts(pane);

    await hook(pane.handlers, "tool_execution_end")({ toolCallId: stuckCall.toolCallId }, subagent);
    await hook(pane.handlers, "tool_result")(
      { ...stuckCall, input: {}, details: {}, isError: false },
      subagent
    );

    const { value: written } = await loggedWarnings(() => sweeps(pane.intervals, pane.entries, 2));

    expect(written.map((record) => [record.kind, record.toolCallId])).toEqual([
      ["evidence", stuckCall.toolCallId],
      ["step", stuckCall.toolCallId],
    ]);
    expect(ended.map((call) => call.toolCallId)).toEqual([stuckCall.toolCallId]);
  });

  // If this test fails because it is brittle, delete it.
  test("no step runs while the host reports the session idle, and a call that ended before the sweep is left alone", async () => {
    shortLimits();
    const ended: StallCall[] = [];
    setLegionStallProcessesForTests(() => fakeProcesses(ended));
    const idle = { answer: true };
    const pane = await bootPane({
      role: "implementer",
      sessionId: "ses_stall_quiet",
      idle: () => idle.answer,
    });
    await callStarts(pane);

    for (const tick of pane.intervals) tick();
    expect(records(pane.entries)).toEqual([]);

    idle.answer = false;
    await hook(pane.handlers, "tool_execution_end")(
      { toolCallId: stuckCall.toolCallId },
      pane.context
    );
    for (const tick of pane.intervals) tick();
    expect(records(pane.entries)).toEqual([]);
    expect(ended).toEqual([]);
  });

  test("the turn's end closes every call it held open, so a later sweep judges none of them", async () => {
    shortLimits();
    const ended: StallCall[] = [];
    setLegionStallProcessesForTests(() => fakeProcesses(ended));
    const pane = await bootPane({
      role: "implementer",
      sessionId: "ses_stall_turn_end",
    });
    await callStarts(pane);

    await hook(pane.handlers, "turn_end")(
      { message: { role: "assistant", stopReason: "aborted" } },
      pane.context
    );
    for (const tick of pane.intervals) tick();

    expect(records(pane.entries)).toEqual([]);
    expect(ended).toEqual([]);
  });

  const openCallWaitingToBeSwept = async (pane: ClaimPane): Promise<void> => {
    const open = { toolName: "eval", toolCallId: "toolu_open", input: { code: CODE } };
    await hook(pane.handlers, "tool_call")(open, pane.context);
    await hook(pane.handlers, "tool_execution_start")(open, pane.context);
    anHourPasses();
  };

  test("a turn that merely ended closes the calls it held open, so the next sweep judges none of them", async () => {
    shortLimits();
    const ended: StallCall[] = [];
    setLegionStallProcessesForTests(() => fakeProcesses(ended));
    const pane = await bootPane({
      role: "implementer",
      sessionId: "ses_stall_turn_stop",
    });
    await callStarts(pane);

    await hook(pane.handlers, "turn_end")(
      { message: { role: "assistant", stopReason: "stop" } },
      pane.context
    );
    await openCallWaitingToBeSwept(pane);

    const { value: written } = await loggedWarnings(() => sweeps(pane.intervals, pane.entries, 2));

    expect(written.map((record) => [record.kind, record.toolCallId])).toEqual([
      ["evidence", "toolu_open"],
      ["step", "toolu_open"],
    ]);
    expect(ended.map((call) => call.toolCallId)).toEqual(["toolu_open"]);
  });

  test("a run that settled with no turn end of its own closes them at `agent_end`", async () => {
    shortLimits();
    const ended: StallCall[] = [];
    setLegionStallProcessesForTests(() => fakeProcesses(ended));
    const pane = await bootPane({
      role: "implementer",
      sessionId: "ses_stall_agent_end",
    });
    await callStarts(pane);

    await hook(pane.handlers, "agent_end")(
      { messages: [{ role: "assistant", stopReason: "stop" }] },
      pane.context
    );
    await openCallWaitingToBeSwept(pane);

    const { value: written } = await loggedWarnings(() => sweeps(pane.intervals, pane.entries, 2));

    expect(written.map((record) => [record.kind, record.toolCallId])).toEqual([
      ["evidence", "toolu_open"],
      ["step", "toolu_open"],
    ]);
    expect(ended.map((call) => call.toolCallId)).toEqual(["toolu_open"]);
  });

  test("a run that ends with the host going on closes them too, so no step is taken against the turn after it", async () => {
    shortLimits();
    const ended: StallCall[] = [];
    setLegionStallProcessesForTests(() => fakeProcesses(ended));
    const pane = await bootPane({
      role: "implementer",
      sessionId: "ses_stall_run_continues",
    });
    await callStarts(pane);

    await hook(pane.handlers, "agent_end")(
      { willContinue: true, messages: [{ role: "assistant", stopReason: "stop" }] },
      pane.context
    );
    await openCallWaitingToBeSwept(pane);

    const { value: written } = await loggedWarnings(() => sweeps(pane.intervals, pane.entries, 2));

    expect(written.map((record) => [record.kind, record.toolCallId])).toEqual([
      ["evidence", "toolu_open"],
      ["step", "toolu_open"],
    ]);
    expect(ended.map((call) => call.toolCallId)).toEqual(["toolu_open"]);
  });

  test("a call that ends while its turn goes on leaves the book at its execution's end, so the sweep that follows judges it not at all", async () => {
    shortLimits();
    const ended: StallCall[] = [];
    setLegionStallProcessesForTests(() => fakeProcesses(ended));
    const pane = await bootPane({
      role: "implementer",
      sessionId: "ses_stall_execution_end",
    });
    await callStarts(pane);

    await hook(pane.handlers, "tool_execution_end")(
      { toolCallId: stuckCall.toolCallId },
      pane.context
    );
    await openCallWaitingToBeSwept(pane);

    const { value: written } = await loggedWarnings(() => sweeps(pane.intervals, pane.entries, 2));

    expect(written.map((record) => [record.kind, record.toolCallId])).toEqual([
      ["evidence", "toolu_open"],
      ["step", "toolu_open"],
    ]);
    expect(ended.map((call) => call.toolCallId)).toEqual(["toolu_open"]);
  });

  test("a call whose result is delivered without an execution end leaves the book at that result", async () => {
    shortLimits();
    const ended: StallCall[] = [];
    setLegionStallProcessesForTests(() => fakeProcesses(ended));
    const pane = await bootPane({
      role: "implementer",
      sessionId: "ses_stall_tool_result",
    });
    await callStarts(pane);

    await hook(pane.handlers, "tool_result")(
      { ...stuckCall, input: {}, details: {}, isError: false },
      pane.context
    );
    await openCallWaitingToBeSwept(pane);

    const { value: written } = await loggedWarnings(() => sweeps(pane.intervals, pane.entries, 2));

    expect(written.map((record) => [record.kind, record.toolCallId])).toEqual([
      ["evidence", "toolu_open"],
      ["step", "toolu_open"],
    ]);
    expect(ended.map((call) => call.toolCallId)).toEqual(["toolu_open"]);
  });

  test("an assistant message that ended aborted closes the calls of the turn it ended", async () => {
    shortLimits();
    const ended: StallCall[] = [];
    setLegionStallProcessesForTests(() => fakeProcesses(ended));
    const pane = await bootPane({
      role: "implementer",
      sessionId: "ses_stall_aborted_message",
    });
    await callStarts(pane);

    await hook(pane.handlers, "message_end")(
      { message: { role: "assistant", stopReason: "aborted" } },
      pane.context
    );
    await openCallWaitingToBeSwept(pane);

    const { value: written } = await loggedWarnings(() => sweeps(pane.intervals, pane.entries, 2));

    expect(written.map((record) => [record.kind, record.toolCallId])).toEqual([
      ["evidence", "toolu_open"],
      ["step", "toolu_open"],
    ]);
    expect(ended.map((call) => call.toolCallId)).toEqual(["toolu_open"]);
  });

  test("the session's shutdown closes the calls it had open, so nothing of it is judged after it", async () => {
    shortLimits();
    const ended: StallCall[] = [];
    setLegionStallProcessesForTests(() => fakeProcesses(ended));
    const pane = await bootPane({
      role: "implementer",
      sessionId: "ses_stall_shutdown",
    });
    await callStarts(pane);

    await hook(pane.handlers, "session_shutdown")({}, pane.context);
    await openCallWaitingToBeSwept(pane);

    const { value: written } = await loggedWarnings(() => sweeps(pane.intervals, pane.entries, 2));

    expect(written.map((record) => [record.kind, record.toolCallId])).toEqual([
      ["evidence", "toolu_open"],
      ["step", "toolu_open"],
    ]);
    expect(ended.map((call) => call.toolCallId)).toEqual(["toolu_open"]);
  });

  test("a session switch closes the calls the session it left had open", async () => {
    shortLimits();
    const ended: StallCall[] = [];
    setLegionStallProcessesForTests(() => fakeProcesses(ended));
    const pane = await bootPane({
      role: "implementer",
      sessionId: "ses_stall_switch",
    });
    await callStarts(pane);

    await hook(pane.handlers, "session_switch")({}, pane.context);
    await openCallWaitingToBeSwept(pane);

    const { value: written } = await loggedWarnings(() => sweeps(pane.intervals, pane.entries, 2));

    expect(written.map((record) => [record.kind, record.toolCallId])).toEqual([
      ["evidence", "toolu_open"],
      ["step", "toolu_open"],
    ]);
    expect(ended.map((call) => call.toolCallId)).toEqual(["toolu_open"]);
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
      agent_end: 5,
      agent_start: 1,
      assistant_message: 1,
      before_agent_start: 3,
      before_provider_request: 2,
      context: 1,
      input: 1,
      message_end: 1,
      message_start: 1,
      resources_discover: 1,
      session_branch: 1,
      session_shutdown: 1,
      session_start: 1,
      session_stop: 1,
      session_switch: 1,
      session_tree: 1,
      tool_call: 1,
      tool_execution_end: 1,
      tool_execution_start: 1,
      tool_result: 1,
      turn_end: 1,
    },
    skills: [
      "legion-fast-feedback",
      "legion-goal-check",
      "legion-plan-review",
      "legion-retro",
      "legion-stalled-work",
    ],
  };

  test("a phase worker's pane whose claim booted registers every tool, command, renderer and event handler of the inventory, and the package stages every skill of it", async () => {
    const { pane, calls } = await recordedPane(() =>
      claimPane({ role: "implementer", sessionId: "ses_inventory_worker" })
    );
    await pane.start();

    expect(inventory(calls, skills)).toEqual(LEGION_INVENTORY);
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

describe("the lazy schemas a Legion pane's start uses", () => {
  test("importing the entry builds no lazy schema", async () => {
    const built = await builtByImporting(path.join(import.meta.dir, "legion.ts"));
    expect(built).toEqual([]);
  });

  const usedByStart = async (role: LegionRole, issue: IssueKey): Promise<readonly string[]> => {
    const sessionId = `ses_lazy_start_${role}`;
    const { used } = await usedBy(async () => {
      const pane = await claimPane({
        role,
        issue,
        sessionId,
        agentsExposed: true,
        extraRoutes: (url) => {
          if (url.pathname === "/legion/v1/claims/activity") {
            return new Response(null, { status: 204 });
          }
          if (url.pathname === "/legion/v1/claims/owed") {
            return Response.json({ owes: true, work: `the implement phase of ${issue}` });
          }
          return undefined;
        },
      });
      pane.activeTools.push("web_search", ...ENVOY_TOOL_NAMES);
      await pane.start();
      expect(pane.tools.map((tool) => tool.name)).toContain("legion");

      for (
        let tick = 0;
        tick <= CAPABILITY_FIRST_DUE_TICK + LEGION_ROLES.indexOf(role);
        tick += 1
      ) {
        for (const callback of pane.intervals) await callback();
      }
      const reported = () =>
        pane.requests.some(
          (request) =>
            request.path === "/legion/v1/claims/ready" &&
            typeof request.body === "object" &&
            request.body !== null &&
            "capabilities" in request.body
        );
      await until("the claim's capability report", reported);

      const prompt = { role: "user", content: [{ type: "text", text: `Work ${issue}.` }] };
      const reply = saying("Worked.");
      await hook(pane.handlers, "input")({ text: `Work ${issue}.`, source: "rpc" }, pane.context);
      await hook(pane.handlers, "before_agent_start")({ prompt: `Work ${issue}.` }, pane.context);
      await hook(pane.handlers, "agent_start")({}, pane.context);
      await until("the session's first turn to claim its Envoy role", () =>
        pane.requests.some(
          (request) =>
            request.path === "/v1/roles/set" &&
            typeof request.body === "object" &&
            request.body !== null &&
            "role" in request.body &&
            request.body.role === pane.claimToken
        )
      );
      await hook(pane.handlers, "message_start")({ message: prompt }, pane.context);
      await hook(pane.handlers, "message_end")({ message: prompt }, pane.context);
      await hook(pane.handlers, "context")({ messages: [prompt] }, pane.context);
      await hook(pane.handlers, "before_provider_request")({ payload: {} }, pane.context);
      await hook(pane.handlers, "message_start")({ message: reply }, pane.context);
      await hook(pane.handlers, "assistant_message")({ message: reply }, pane.context);
      await hook(pane.handlers, "message_end")({ message: reply }, pane.context);
      await hook(pane.handlers, "turn_end")({ message: reply, toolResults: [] }, pane.context);
      await hook(pane.handlers, "session_stop")(
        {
          messages: [prompt, reply],
          turn_id: 0,
          last_assistant_message: reply,
          session_id: sessionId,
          stop_hook_active: false,
          signal: new AbortController().signal,
        },
        pane.context
      );
      await hook(pane.handlers, "agent_end")({ messages: [prompt, reply] }, pane.context);

      const paths = daemonRequests(pane.requests).map((request) => request.path);
      expect(paths).toContain("/legion/v1/claims/register");
      expect(paths).toContain("/legion/v1/claims/turn-outcome");
      if (role !== "architect") expect(paths).toContain("/legion/v1/claims/owed");
    });
    return used;
  };

  test("a phase worker's claim boot and its first turn, to the turn's end, use no lazy schema", async () => {
    expect(await usedByStart("implementer", "REPO-43")).toEqual([]);
  });

  test("an architect's claim boot and its first turn, to the turn's end, use no lazy schema", async () => {
    expect(await usedByStart("architect", "REPO-42")).toEqual([]);
  });
});

describe("the register requests an architect's call builds at its first use", () => {
  const firstCall = async (
    operation: "register_gate" | "register_plan",
    parameters: Record<string, unknown>,
    route: string,
    golden: string
  ) => {
    const answer = JSON.parse(
      await readFile(
        path.join(import.meta.dir, "../../contracts/fixtures/daemon-api", golden),
        "utf8"
      )
    ) as Record<string, unknown>;
    const { value: pane, used: atStart } = await usedBy(() =>
      bootPane({
        role: "architect",
        issue: "REPO-42",
        sessionId: `ses_first_use_${operation}`,
        extraRoutes: (url) => (url.pathname === route ? Response.json(answer) : undefined),
      })
    );
    const legion = pane.tools.find((tool) => tool.name === "legion");
    if (legion === undefined) throw new Error("the legion tool was not registered");
    const { value: result, used: atCall } = await usedBy(() =>
      legion.execute(
        operation,
        { op: operation, ...parameters },
        undefined,
        undefined,
        pane.context
      )
    );
    const sent = pane.requests
      .filter((request) => request.path === route)
      .map((request) => request.body);
    return { answer, atStart, atCall, result, sent };
  };

  test("register_gate uses its request at its first call, which the architect's start never used, and registers the document", async () => {
    const artifactId = "d2f1c6b4-8e07-4a53-9c1d-6b8f2e5a7093";
    const { answer, atStart, atCall, result, sent } = await firstCall(
      "register_gate",
      { issue: "REPO-42", artifactId, version: 2 },
      "/legion/v1/gates/register",
      "gate-register.json"
    );

    expect(atStart).not.toContain("LegionGateRegisterRequest");
    expect(atStart).not.toContain("LegionPlanRegisterRequest");
    expect(atCall).toContain("LegionGateRegisterRequest");
    expect(atCall).not.toContain("LegionPlanRegisterRequest");
    expect(sent).toEqual([
      { grantId: expect.any(String), issue: "REPO-42", artifactId, version: 2 },
    ]);
    expect(result).toEqual({
      content: [{ type: "text", text: JSON.stringify(answer) }],
      details: answer,
    });
  });

  test("register_plan uses its request at its first call, which the architect's start never used, and answers the plan Legion took", async () => {
    const artifactId = "8f14e45f-ceea-467f-a0e6-1d8b2f8c9d11";
    const { answer, atStart, atCall, result, sent } = await firstCall(
      "register_plan",
      { issue: "REPO-43", artifactId, version: 4 },
      "/legion/v1/plans/register",
      "plan-register.json"
    );

    expect(atStart).not.toContain("LegionGateRegisterRequest");
    expect(atStart).not.toContain("LegionPlanRegisterRequest");
    expect(atCall).toContain("LegionPlanRegisterRequest");
    expect(atCall).not.toContain("LegionGateRegisterRequest");
    expect(sent).toEqual([
      { grantId: expect.any(String), issue: "REPO-43", artifactId, version: 4 },
    ]);
    expect(result).toEqual({
      content: [{ type: "text", text: JSON.stringify(answer) }],
      details: answer,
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
  test("a tester discovers the tester's row: ce-dogfood, and no brainstorming", async () => {
    delete process.env.LEGION_ROLE_PROFILE;
    process.env.LEGION_ROLE = "tester";
    process.env.LEGION_TREE = "OMP-1";
    process.env.LEGION_ISSUE = "OMP-2";
    const found = entries(await discovered("ses_tester_skills"));
    expect(found).toEqual(Object.values(roleSkills("tester")).flat().sort());
    expect(found).toContain("ce-dogfood");
    expect(found).not.toContain("brainstorming");
  });

  // If this test fails because it is brittle, delete it.
  test("a root architect discovers the architect's row, brainstorming among it", async () => {
    process.env.LEGION_ROLE_PROFILE = "legacy";
    process.env.LEGION_ROLE = "architect";
    process.env.LEGION_TREE = "OMP-1";
    process.env.LEGION_ISSUE = "OMP-1";
    const found = entries(await discovered("ses_architect_skills"));
    expect(found).toEqual(Object.values(roleSkills("architect")).flat().sort());
    expect(found).toContain("brainstorming");
  });

  test("a role of a plan of type testing discovers the tester's row, and no brainstorming", async () => {
    process.env.LEGION_ROLE = "prober";
    process.env.LEGION_ROLE_TYPE = "testing";
    process.env.LEGION_TREE = "OMP-1";
    process.env.LEGION_ISSUE = "OMP-2";
    const found = entries(await discovered("ses_prober_skills"));
    expect(found).toEqual(Object.values(roleSkills("tester")).flat().sort());
    expect(found).toContain("systematic-debugging");
    expect(found).not.toContain("brainstorming");
  });

  // If this test fails because it is brittle, delete it.
  test("a person's own session discovers Legion's own skills and no community skill", async () => {
    expect(entries(await discovered("ses_person_skills"))).toEqual([...everyRowSkills().legion]);
  });
});

describe("the vendor base trial", () => {
  test("a Task child of a claimed root takes the root's issue key and vendor arm in both hooks", async () => {
    const dir = await mkdtemp(path.join(bunModuleRoot(), "vendor-base-trial-"));
    temporaryPaths.push(dir);
    await writeFile(
      path.join(dir, "vendor-base.ts"),
      'export const VERSION = "v-test";\n' +
        'export function vendorBase(blocks) { return ["VENDOR", ...blocks.slice(1)]; }\n' +
        'export function vendorBasePayload(payload) { return { ...payload, system: "VENDOR" }; }\n'
    );
    await writeFile(
      path.join(dir, "trial.json"),
      JSON.stringify({
        experiment: "vendor-base-hook-4",
        startsAt: "2026-01-01T00:00:00Z",
        endsAt: "2099-01-01T00:00:00Z",
        arms: [
          { name: "current", weight: 1 },
          { name: "vendor", weight: 1 },
        ],
        vendorArm: "vendor",
        assignee: "person@example.com",
        module: "vendor-base.ts",
      })
    );
    process.env.LEGION_VENDOR_BASE_TRIAL = path.join(dir, "trial.json");
    const roster = testAgentRoster();
    const registry = { list: () => roster };
    const globalRegistry = spyOn(hostAgentRegistryMock.AgentRegistry, "global").mockReturnValue(
      registry
    );
    onTestFinished(() => {
      trialLineageFor(registry).forget("ses_vendor_root");
      globalRegistry.mockRestore();
    });
    const worker = await claimPane({
      role: "implementer",
      issue: "REPO-43",
      sessionId: "ses_vendor_root",
    });
    process.env.DISPATCH_URL = "http://dispatch.trial.test";
    process.env.DISPATCH_TOKEN = fixtureSecret("dsp");
    const issueReads: string[] = [];
    const paneFetch = globalThis.fetch;
    globalThis.fetch = (async (input, init) => {
      const url = new URL(input.toString());
      if (url.host === "dispatch.trial.test") {
        issueReads.push(url.pathname);
        return url.pathname === "/api/v1/issues/REPO-43"
          ? Response.json({ key: "REPO-43", assignee: "person@example.com" })
          : new Response(null, { status: 404 });
      }
      return paneFetch(input, init);
    }) as typeof fetch;
    const child = await createPi({ bindEnvoy: false });
    legionExtension(child.pi);
    const childBase = sessionContext("ses_vendor_child", path.join(worker.stateDir, "child.jsonl"));
    const childContext: SessionContext = {
      ...childBase,
      sessionManager: { ...childBase.sessionManager, getBranch: () => child.entries },
      agent: { kind: "sub", id: "task-child" },
      taskDepth: 1,
    };
    roster.push(
      { id: "worker", kind: "main", session: worker.context, sessionFile: null },
      {
        id: "task-child",
        kind: "sub" as const,
        parentId: "worker",
        session: childContext,
        sessionFile: null,
      }
    );
    await worker.start();
    const rootStart = await hook(worker.handlers, "before_agent_start")(
      { prompt: "Work.", systemPrompt: ["base", "context"] },
      worker.context
    );
    await hook(child.handlers, "session_start")({}, childContext);
    const childStart = await hook(child.handlers, "before_agent_start")(
      { prompt: "Work.", systemPrompt: ["base", "context"] },
      childContext
    );
    const childRequest = await hook(child.handlers, "before_provider_request")(
      { payload: { system: "base", messages: [] } },
      childContext
    );
    const vendorRecords = (entries: readonly AppendedEntry[]) =>
      entries
        .filter((entry) => entry.customType === "experiments")
        .map((entry) => Reflect.get(Object(entry.data), "live"))
        .filter((live) => Reflect.get(Object(live), "transform") === "vendor-base");
    for (const entries of [worker.entries, child.entries]) {
      expect(vendorRecords(entries)).toEqual([
        expect.objectContaining({
          experiment: "vendor-base-hook-4",
          arm: "vendor",
          issueKey: "REPO-43",
          status: "applied",
          version: "v-test",
        }),
      ]);
    }
    expect(Reflect.get(Object(rootStart), "systemPrompt")).toContain("VENDOR");
    expect(Reflect.get(Object(childStart), "systemPrompt")).toContain("VENDOR");
    expect(childRequest).toEqual({ system: "VENDOR", messages: [] });
    expect(issueReads.filter((path) => path === "/api/v1/issues/REPO-43").length).toBe(1);
    expect(
      await trialLineageFor(hostAgentRegistryMock.AgentRegistry.global()).assigneeOf("REPO-43")
    ).toBe("person@example.com");

    const [record] = child.entries.filter((entry) => entry.customType === "experiments");
    const data = record?.data;
    let reads = 0;
    Object.defineProperty(record, "data", {
      get: () => {
        reads += 1;
        return data;
      },
    });
    for (let turn = 0; turn < 3; turn++) {
      await hook(child.handlers, "before_agent_start")(
        { prompt: "Again.", systemPrompt: ["base", "context"] },
        childContext
      );
    }
    expect(reads).toBe(1);
    expect(vendorRecords(child.entries)).toHaveLength(1);
  });

  const vendorModule =
    'export const VERSION = "v-test";\n' +
    'export function vendorBase(blocks) { return ["VENDOR", ...blocks.slice(1)]; }\n' +
    'export function vendorBasePayload(payload) { return { ...payload, system: "VENDOR" }; }\n';
  const trialConfig = (dir: string) =>
    JSON.stringify({
      experiment: "vendor-base-hook-4",
      startsAt: "2026-01-01T00:00:00Z",
      endsAt: "2099-01-01T00:00:00Z",
      arms: [
        { name: "current", weight: 1 },
        { name: "vendor", weight: 1 },
      ],
      vendorArm: "vendor",
      assignee: "person@example.com",
      module: "vendor-base.ts",
    });
  const vendorRecords = (entries: readonly AppendedEntry[]) =>
    entries
      .filter((entry) => entry.customType === "experiments")
      .map((entry) => Reflect.get(Object(entry.data), "live"))
      .filter((live) => Reflect.get(Object(live), "transform") === "vendor-base");
  const trialDir = async () => {
    const dir = await mkdtemp(path.join(bunModuleRoot(), "vendor-base-trial-"));
    temporaryPaths.push(dir);
    await writeFile(path.join(dir, "vendor-base.ts"), vendorModule);
    await writeFile(path.join(dir, "trial.json"), trialConfig(dir));
    return dir;
  };

  test("two lookups completing in reverse order: the older failure does not erase the newer answer", async () => {
    const dir = await trialDir();
    const trialConfigPath = path.join(dir, "trial.json");
    const now = Date.parse("2026-01-15T00:00:00Z");
    const issueKey = "REPO-43";
    const latch = Promise.withResolvers<string | undefined>();
    let calls = 0;
    const assignees = new Map([
      [issueKey, { value: "old@example.invalid" as string | undefined, at: now - 660_000 }],
    ]);
    const concurrent = createVendorBaseTrial({
      assignees,
      configPath: trialConfigPath,
      now: () => now,
      assigneeOf: async () => {
        calls += 1;
        if (calls === 1) return latch.promise;
        return "person@example.com";
      },
      importModule: async (modulePath) => await import(modulePath),
    });
    const older = concurrent.blocks({ blocks: ["base"], subagent: false, issueKey });
    const newer = await concurrent.blocks({ blocks: ["base"], subagent: false, issueKey });
    expect(newer.exposure.status).toBe("applied");
    latch.reject(new Error("dispatch temporarily down"));
    const late = await older;
    expect(late.exposure.status).toBe("applied");
    expect(assignees.get(issueKey)?.value).toBe("person@example.com");
    expect(calls).toBe(2);
    const after = await concurrent.blocks({ blocks: ["base"], subagent: false, issueKey });
    expect(after.exposure.status).toBe("applied");
  });

  test("two successful lookups completing in reverse order: the older value does not erase the newer cache", async () => {
    const dir = await trialDir();
    const trialConfigPath = path.join(dir, "trial.json");
    const now = Date.parse("2026-01-15T00:00:00Z");
    const issueKey = "REPO-43";
    const latch = Promise.withResolvers<string | undefined>();
    let calls = 0;
    const registered: Array<[string, string | undefined]> = [];
    const assignees = new Map([
      [issueKey, { value: "old@example.invalid" as string | undefined, at: now - 660_000 }],
    ]);
    const concurrent = createVendorBaseTrial({
      assignees,
      configPath: trialConfigPath,
      now: () => now,
      assigneeOf: async () => {
        calls += 1;
        if (calls === 1) return latch.promise;
        return "person@example.com";
      },
      onAssigned: (key, value) => registered.push([key, value]),
      importModule: async (modulePath) => await import(modulePath),
    });
    const older = concurrent.blocks({ blocks: ["base"], subagent: false, issueKey });
    const newer = await concurrent.blocks({ blocks: ["base"], subagent: false, issueKey });
    expect(newer.exposure.status).toBe("applied");
    latch.resolve("old@example.invalid");
    const late = await older;
    expect(late.exposure.status).toBe("applied");
    expect(assignees.get(issueKey)?.value).toBe("person@example.com");
    expect(calls).toBe(2);
    expect(registered).toEqual([[issueKey, "person@example.com"]]);
    const after = await concurrent.blocks({ blocks: ["base"], subagent: false, issueKey });
    expect(after.exposure.status).toBe("applied");
  });

  test("a failed lookup returns a concurrent success value instead of the stale cache", async () => {
    const dir = await trialDir();
    const trialConfigPath = path.join(dir, "trial.json");
    const now = Date.parse("2026-01-15T00:00:00Z");
    const issueKey = "REPO-43";
    const latch = Promise.withResolvers<string | undefined>();
    let calls = 0;
    const assignees = new Map([
      [issueKey, { value: "old@example.invalid" as string | undefined, at: now - 660_000 }],
    ]);
    const concurrent = createVendorBaseTrial({
      assignees,
      configPath: trialConfigPath,
      now: () => now,
      assigneeOf: async () => {
        calls += 1;
        if (calls === 1) return latch.promise;
        return "person@example.com";
      },
      importModule: async (modulePath) => await import(modulePath),
    });
    const older = concurrent.blocks({ blocks: ["base"], subagent: false, issueKey });
    await concurrent.blocks({ blocks: ["base"], subagent: false, issueKey });
    latch.reject(new Error("dispatch temporarily down"));
    const late = await older;
    expect(late.exposure.status).toBe("applied");
  });

  test.skipIf(process.getuid?.() === 0)(
    "a transient read failure with the same file stamp does not prevent recovery",
    async () => {
      const dir = await trialDir();
      const trialConfigPath = path.join(dir, "trial.json");
      const issueKey = "REPO-43";
      const instance = createVendorBaseTrial({
        assignees: new Map(),
        configPath: trialConfigPath,
        now: () => Date.parse("2026-01-15T00:00:00Z"),
        assigneeOf: async () => "person@example.com",
        importModule: async (modulePath) => await import(modulePath),
      });
      const before = statSync(trialConfigPath);
      chmodSync(trialConfigPath, 0);
      let unavailable;
      try {
        unavailable = await instance.blocks({ blocks: ["base"], subagent: false, issueKey });
      } finally {
        chmodSync(trialConfigPath, 0o600);
      }
      expect(unavailable.exposure.status).toBe("failed");
      const after = statSync(trialConfigPath);
      expect(after.ino).toBe(before.ino);
      expect(after.mtimeMs).toBe(before.mtimeMs);
      const recovered = await instance.blocks({ blocks: ["base"], subagent: false, issueKey });
      expect(recovered.exposure.status).toBe("applied");
    }
  );

  test("the host assignee is preserved when Dispatch is unavailable", async () => {
    const dir = await trialDir();
    process.env.LEGION_VENDOR_BASE_TRIAL = path.join(dir, "trial.json");
    const roster = testAgentRoster();
    const registry = { list: () => roster };
    const globalRegistry = spyOn(hostAgentRegistryMock.AgentRegistry, "global").mockReturnValue(
      registry
    );
    const issueKey = "REPO-46";
    trialLineageFor(registry).registerAssignee(issueKey, "person@example.com");
    onTestFinished(() => {
      trialLineageFor(registry).forget("ses_off");
      globalRegistry.mockRestore();
    });
    const worker = await claimPane({
      role: "implementer",
      issue: issueKey,
      sessionId: "ses_off",
    });
    roster.push({ id: "worker", kind: "main", session: worker.context, sessionFile: null });
    await worker.start();
    const result = await hook(worker.handlers, "before_agent_start")(
      { prompt: "Work.", systemPrompt: ["base", "context"] },
      worker.context
    );
    expect(vendorRecords(worker.entries)).toContainEqual(
      expect.objectContaining({ status: "applied", issueKey })
    );
    expect(Reflect.get(Object(result), "systemPrompt")).toContain("VENDOR");
    expect(await trialLineageFor(registry).assigneeOf(issueKey)).toBe("person@example.com");
  });

  test("a Dispatch response with no assignee legitimately removes the known assignee", async () => {
    const dir = await trialDir();
    process.env.LEGION_VENDOR_BASE_TRIAL = path.join(dir, "trial.json");
    const roster = testAgentRoster();
    const registry = { list: () => roster };
    const globalRegistry = spyOn(hostAgentRegistryMock.AgentRegistry, "global").mockReturnValue(
      registry
    );
    const issueKey = "REPO-51";
    trialLineageFor(registry).registerAssignee(issueKey, "person@example.com");
    onTestFinished(() => {
      trialLineageFor(registry).forget("ses_removal");
      globalRegistry.mockRestore();
    });
    const worker = await claimPane({
      role: "implementer",
      issue: issueKey,
      sessionId: "ses_removal",
    });
    process.env.DISPATCH_URL = "http://dispatch.trial.test";
    process.env.DISPATCH_TOKEN = fixtureSecret("dsp");
    let dispatchCalls = 0;
    const paneFetch = globalThis.fetch;
    globalThis.fetch = (async (input, init) => {
      const url = new URL(input.toString());
      if (url.host === "dispatch.trial.test") {
        dispatchCalls += 1;
        return Response.json({ key: issueKey });
      }
      return paneFetch(input, init);
    }) as typeof fetch;
    roster.push({ id: "worker", kind: "main", session: worker.context, sessionFile: null });
    await worker.start();
    expect(await trialLineageFor(registry).assigneeOf(issueKey)).toBe("person@example.com");
    await hook(worker.handlers, "before_agent_start")(
      { prompt: "Work.", systemPrompt: ["base", "context"] },
      worker.context
    );
    expect(dispatchCalls).toBeGreaterThan(0);
    expect(await trialLineageFor(registry).assigneeOf(issueKey)).toBeNull();
    expect(vendorRecords(worker.entries)).toContainEqual(
      expect.objectContaining({ status: "excluded", issueKey })
    );
  });

  test("a session switch during either hook discards the trial result and writes nothing", async () => {
    const dir = await trialDir();
    process.env.LEGION_VENDOR_BASE_TRIAL = path.join(dir, "trial.json");
    const roster = testAgentRoster();
    const registry = { list: () => roster };
    const globalRegistry = spyOn(hostAgentRegistryMock.AgentRegistry, "global").mockReturnValue(
      registry
    );
    const issueKey = "REPO-52";
    onTestFinished(() => {
      trialLineageFor(registry).forget("ses_switch_start");
      setSystemTime();
      globalRegistry.mockRestore();
    });
    let currentSessionId = "ses_switch_start";
    let switchCount = 0;
    const worker = await claimPane({
      role: "implementer",
      issue: issueKey,
      sessionId: "ses_switch_start",
    });
    process.env.DISPATCH_URL = "http://dispatch.trial.test";
    process.env.DISPATCH_TOKEN = fixtureSecret("dsp");
    const paneFetch = globalThis.fetch;
    globalThis.fetch = (async (input, init) => {
      const url = new URL(input.toString());
      if (url.host === "dispatch.trial.test") {
        switchCount += 1;
        currentSessionId = "ses_switch_next";
        return Response.json({ key: issueKey, assignee: "person@example.com" });
      }
      return paneFetch(input, init);
    }) as typeof fetch;
    roster.push({ id: "worker", kind: "main", session: worker.context, sessionFile: null });
    await worker.start();
    const switchContext = {
      ...worker.context,
      sessionManager: {
        ...worker.context.sessionManager,
        getSessionId: () => currentSessionId,
      },
    };

    currentSessionId = "ses_switch_start";
    switchCount = 0;
    const entriesBefore = worker.entries.length;
    const startResult = await hook(worker.handlers, "before_agent_start")(
      { prompt: "Work.", systemPrompt: ["base", "context"] },
      switchContext
    );
    expect(switchCount).toBeGreaterThan(0);
    const prompts = Array.isArray(Reflect.get(Object(startResult), "systemPrompt"))
      ? (Reflect.get(Object(startResult), "systemPrompt") as string[])
      : [];
    expect(prompts).not.toContain("VENDOR");
    expect(vendorRecords(worker.entries.slice(entriesBefore))).toHaveLength(0);

    setSystemTime(new Date(Date.now() + 11 * 60_000));
    currentSessionId = "ses_switch_start";
    switchCount = 0;
    const entriesBeforePayload = worker.entries.length;
    const payloadResult = await hook(worker.handlers, "before_provider_request")(
      { payload: { system: "base", messages: [] } },
      switchContext
    );
    expect(switchCount).toBeGreaterThan(0);
    expect(payloadResult).toBeUndefined();
    expect(vendorRecords(worker.entries.slice(entriesBeforePayload))).toHaveLength(0);
  });

  test("a provider failure during a session switch does not journal to the new session", async () => {
    const dir = await trialDir();
    await writeFile(
      path.join(dir, "vendor-base.ts"),
      'export const VERSION = "v-test";\n' +
        'export function vendorBase(blocks) { return ["VENDOR", ...blocks.slice(1)]; }\n' +
        'export function vendorBasePayload() { throw new Error("simulated vendor failure"); }\n'
    );
    process.env.LEGION_VENDOR_BASE_TRIAL = path.join(dir, "trial.json");
    const roster = testAgentRoster();
    const registry = { list: () => roster };
    const globalRegistry = spyOn(hostAgentRegistryMock.AgentRegistry, "global").mockReturnValue(
      registry
    );
    const issueKey = "REPO-53";
    onTestFinished(() => {
      trialLineageFor(registry).forget("ses_prov_switch");
      globalRegistry.mockRestore();
    });
    let currentSessionId = "ses_prov_switch";
    let switchCount = 0;
    const worker = await claimPane({
      role: "implementer",
      issue: issueKey,
      sessionId: "ses_prov_switch",
    });
    process.env.DISPATCH_URL = "http://dispatch.trial.test";
    process.env.DISPATCH_TOKEN = fixtureSecret("dsp");
    const paneFetch = globalThis.fetch;
    globalThis.fetch = (async (input, init) => {
      const url = new URL(input.toString());
      if (url.host === "dispatch.trial.test") {
        switchCount += 1;
        currentSessionId = "ses_prov_switch_next";
        return Response.json({ key: issueKey, assignee: "person@example.com" });
      }
      return paneFetch(input, init);
    }) as typeof fetch;
    roster.push({ id: "worker", kind: "main", session: worker.context, sessionFile: null });
    await worker.start();
    const switchContext = {
      ...worker.context,
      sessionManager: {
        ...worker.context.sessionManager,
        getSessionId: () => currentSessionId,
      },
    };

    const normalResult = await hook(worker.handlers, "before_agent_start")(
      { prompt: "Work.", systemPrompt: ["base", "context"] },
      worker.context
    );
    expect(Reflect.get(Object(normalResult), "systemPrompt")).toContain("VENDOR");

    setSystemTime(new Date(Date.now() + 11 * 60_000));
    currentSessionId = "ses_prov_switch";
    switchCount = 0;
    const entriesBeforePayload = worker.entries.length;
    const payloadResult = await hook(worker.handlers, "before_provider_request")(
      { payload: { system: "base", messages: [] } },
      switchContext
    );
    expect(switchCount).toBeGreaterThan(0);
    expect(payloadResult).toBeUndefined();
    expect(vendorRecords(worker.entries.slice(entriesBeforePayload))).toHaveLength(0);
  });

  test("overlapping lookups: late caller uses freshest cache value across all orderings", async () => {
    const dir = await trialDir();
    const trialConfigPath = path.join(dir, "trial.json");
    const now = Date.parse("2026-01-15T00:00:00Z");
    const owner = "person@example.com";
    const old = "old@example.invalid";

    type Scenario = {
      name: string;
      cold: boolean;
      firstResolve: "old-success" | "old-failure" | "owner" | "removal";
      secondResolve: "owner" | "removal" | "old-success" | "old-failure";
      expectedFirst: TrialStatus;
      expectedSecond: TrialStatus;
      expectedAfter: TrialStatus;
      expectedLineage: Array<string | undefined>;
    };

    const scenarios: Scenario[] = [
      {
        name: "old-success-first",
        cold: false,
        firstResolve: "old-success",
        secondResolve: "owner",
        expectedFirst: "excluded",
        expectedSecond: "applied",
        expectedAfter: "applied",
        expectedLineage: [owner],
      },
      {
        name: "old-failure-first",
        cold: false,
        firstResolve: "old-failure",
        secondResolve: "owner",
        expectedFirst: "excluded",
        expectedSecond: "applied",
        expectedAfter: "applied",
        expectedLineage: [owner],
      },
      {
        name: "cold-late-failure",
        cold: true,
        firstResolve: "owner",
        secondResolve: "old-failure",
        expectedFirst: "applied",
        expectedSecond: "applied",
        expectedAfter: "applied",
        expectedLineage: [owner],
      },
      {
        name: "late-removal",
        cold: false,
        firstResolve: "owner",
        secondResolve: "removal",
        expectedFirst: "applied",
        expectedSecond: "applied",
        expectedAfter: "applied",
        expectedLineage: [owner],
      },
      {
        name: "late-old-after-removal",
        cold: false,
        firstResolve: "removal",
        secondResolve: "old-success",
        expectedFirst: "excluded",
        expectedSecond: "excluded",
        expectedAfter: "excluded",
        expectedLineage: [undefined],
      },
      {
        name: "cold-both-fail",
        cold: true,
        firstResolve: "old-failure",
        secondResolve: "old-failure",
        expectedFirst: "excluded",
        expectedSecond: "excluded",
        expectedAfter: "excluded",
        expectedLineage: [],
      },
    ];

    for (const s of scenarios) {
      const issueKey = `ORDERED-${s.name}`;
      const assignees = new Map(
        s.cold ? [] : [[issueKey, { value: old as string | undefined, at: now - 660_000 }]]
      );
      const lineage: Array<string | undefined> = [];
      const a = Promise.withResolvers<string | undefined>();
      const b = Promise.withResolvers<string | undefined>();
      let n = 0;
      const concurrent = createVendorBaseTrial({
        assignees,
        configPath: trialConfigPath,
        now: () => now,
        onAssigned: (_k, v) => lineage.push(v),
        assigneeOf: async () => (++n === 1 ? a.promise : b.promise),
        importModule: async (modulePath) => await import(modulePath),
      });
      const olderP = concurrent.blocks({ blocks: ["base"], subagent: false, issueKey });
      const newerP = concurrent.blocks({ blocks: ["base"], subagent: false, issueKey });
      expect(n).toBe(2);

      const resolve = (
        which: string,
        r: { resolve: (v: string | undefined) => void; reject: (e: Error) => void }
      ) => {
        if (which === "old-success") r.resolve(old);
        else if (which === "old-failure") r.reject(new Error("dispatch down"));
        else if (which === "owner") r.resolve(owner);
        else r.resolve(undefined);
      };

      const firstIsOlder = ["old-success", "old-failure"].includes(s.firstResolve);
      resolve(s.firstResolve, firstIsOlder ? a : b);
      const first = firstIsOlder ? await olderP : await newerP;

      resolve(s.secondResolve, firstIsOlder ? b : a);
      const second = firstIsOlder ? await newerP : await olderP;

      const after = await concurrent.blocks({ blocks: ["base"], subagent: false, issueKey });

      expect(first.exposure.status).toBe(s.expectedFirst);
      expect(second.exposure.status).toBe(s.expectedSecond);
      expect(after.exposure.status).toBe(s.expectedAfter);
      expect(lineage).toEqual(s.expectedLineage);
    }
  });

  test("module reloads after Kubernetes-style volume rotation via symlinks", async () => {
    const dir = await mkdtemp(path.join(bunModuleRoot(), "vendor-symlink-"));
    temporaryPaths.push(dir);

    const beforeDir = path.join(dir, "..before");
    const afterDir = path.join(dir, "..after");
    mkdirSync(beforeDir);
    mkdirSync(afterDir);
    writeFileSync(
      path.join(beforeDir, "vendor-base.ts"),
      'export const VERSION = "v1";\n' +
        "export function vendorBase(blocks) { return ['V1']; }\n" +
        "export function vendorBasePayload(payload) { return { ...payload, max_tokens: 128000 }; }\n"
    );
    writeFileSync(
      path.join(afterDir, "vendor-base.ts"),
      'export const VERSION = "v2";\n' +
        "export function vendorBase(blocks) { return ['V2']; }\n" +
        "export function vendorBasePayload(payload) { return { ...payload, max_tokens: 32000 }; }\n"
    );

    symlinkSync("..before", path.join(dir, "..data"));
    symlinkSync("..data/vendor-base.ts", path.join(dir, "vendor-base.ts"));
    const modulePath = path.join(dir, "vendor-base.ts");
    const issueKey = "SYM-3";

    const configPath = path.join(dir, "trial.json");
    writeFileSync(
      configPath,
      JSON.stringify({
        experiment: "reload-test",
        startsAt: "2026-01-01T00:00:00Z",
        endsAt: "2099-01-01T00:00:00Z",
        arms: [
          { name: "current", weight: 1 },
          { name: "vendor", weight: 1 },
        ],
        vendorArm: "vendor",
        assignee: "sym@example.com",
        module: modulePath,
      })
    );

    const trial = createVendorBaseTrial({
      assignees: new Map(),
      configPath,
      now: () => Date.parse("2026-06-01T00:00:00Z"),
      assigneeOf: async () => "sym@example.com",
      importModule: async (p) => await import(p),
    });

    const r1 = await trial.blocks({ blocks: ["base"], subagent: false, issueKey });
    expect(r1.exposure.status).toBe("applied");
    expect(r1.blocks).toEqual(["V1"]);
    const p1 = await trial.payload({
      payload: { max_tokens: 0, messages: [] },
      subagent: false,
      issueKey,
    });
    expect(p1.payload?.max_tokens).toBe(128000);

    symlinkSync("..after", path.join(dir, "..swap"));
    renameSync(path.join(dir, "..swap"), path.join(dir, "..data"));
    expect(realpathSync(modulePath)).toContain("..after");

    const r2 = await trial.blocks({ blocks: ["base"], subagent: false, issueKey });
    expect(r2.exposure.status).toBe("applied");
    expect(r2.blocks).toEqual(["V2"]);
    const p2 = await trial.payload({
      payload: { max_tokens: 128000, messages: [] },
      subagent: false,
      issueKey,
    });
    expect(p2.payload?.max_tokens).toBe(32000);
  });

  test("module reloads after regular file replacement", async () => {
    const dir = await trialDir();
    const issueKey = "REG-5";
    const modulePath = path.join(dir, "vendor-base.ts");
    const configPath = path.join(dir, "trial.json");

    const trial = createVendorBaseTrial({
      assignees: new Map(),
      configPath,
      now: () => Date.parse("2026-06-01T00:00:00Z"),
      assigneeOf: async () => "person@example.com",
      importModule: async (p) => await import(p),
    });

    const r1 = await trial.blocks({ blocks: ["base", "context"], subagent: false, issueKey });
    expect(r1.exposure.status).toBe("applied");
    expect(r1.blocks).toEqual(["VENDOR", "context"]);

    writeFileSync(
      modulePath,
      'export const VERSION = "v2";\n' +
        "export function vendorBase(blocks) { return ['REPLACED']; }\n" +
        "export function vendorBasePayload(payload) { return { ...payload, replaced: true }; }\n"
    );

    const r2 = await trial.blocks({ blocks: ["base", "context"], subagent: false, issueKey });
    expect(r2.exposure.status).toBe("applied");
    expect(r2.blocks).toEqual(["REPLACED"]);
    const p2 = await trial.payload({
      payload: { messages: [] } as { messages: unknown[]; replaced?: boolean },
      subagent: false,
      issueKey,
    });
    expect(p2.payload?.replaced).toBe(true);
  });

  test("two readers sharing the default cache: a newer removal sticks even when the older reader resolves the owner later", async () => {
    const dir = await trialDir();
    const trialConfigPath = path.join(dir, "trial.json");
    const now = Date.parse("2026-01-15T00:00:00Z");
    const issueKey = "CROSS-4";
    const owner = "person@example.com";
    const a = Promise.withResolvers<string | undefined>();
    const b = Promise.withResolvers<string | undefined>();
    let n = 0;
    const lineage: Array<string | undefined> = [];
    const baseDeps = {
      configPath: trialConfigPath,
      now: () => now,
      onAssigned: (_k: string, v: string | undefined) => lineage.push(v),
      assigneeOf: async () => (++n === 1 ? a.promise : b.promise),
      importModule: async (p: string) => await import(p),
    };
    const first = createVendorBaseTrial(baseDeps);
    const second = createVendorBaseTrial(baseDeps);
    const signal = { blocks: ["base"], subagent: false, issueKey } as const;
    const olderP = first.blocks(signal);
    const newerP = second.blocks(signal);
    expect(n).toBe(2);
    b.resolve(undefined);
    const fresh = await newerP;
    expect(fresh.exposure.status).toBe("excluded");
    a.resolve(owner);
    const late = await olderP;
    expect(late.exposure.status).toBe("excluded");
    const after = await second.blocks(signal);
    expect(after.exposure.status).toBe("excluded");
    expect(after.exposure.detail).toBe("another assignee");
    expect(lineage).toEqual([undefined]);
  });

  test("two readers with independent caches: generations do not interfere across caches", async () => {
    const dir = await trialDir();
    const trialConfigPath = path.join(dir, "trial.json");
    const now = Date.parse("2026-01-15T00:00:00Z");
    const owner = "person@example.com";
    const lineageA: Array<string | undefined> = [];
    const lineageB: Array<string | undefined> = [];
    const readerA = createVendorBaseTrial({
      assignees: new Map(),
      configPath: trialConfigPath,
      now: () => now,
      onAssigned: (_k, v) => lineageA.push(v),
      assigneeOf: async () => owner,
      importModule: async (p) => await import(p),
    });
    const readerB = createVendorBaseTrial({
      assignees: new Map(),
      configPath: trialConfigPath,
      now: () => now,
      onAssigned: (_k, v) => lineageB.push(v),
      assigneeOf: async () => undefined,
      importModule: async (p) => await import(p),
    });
    const issueA = "INDEP-3";
    const issueB = "INDEP-5";
    const rA = await readerA.blocks({ blocks: ["base"], subagent: false, issueKey: issueA });
    const rB = await readerB.blocks({ blocks: ["base"], subagent: false, issueKey: issueB });
    expect(rA.exposure.status).toBe("applied");
    expect(rB.exposure.status).toBe("excluded");
    expect(lineageA).toEqual([owner]);
    expect(lineageB).toEqual([undefined]);
  });

  test("both production hooks pass tools, maxTokens, api and subagent to the vendor module; changing values and absent fields", async () => {
    const dir = await mkdtemp(path.join(bunModuleRoot(), "vendor-base-trial-fields-"));
    temporaryPaths.push(dir);
    await writeFile(
      path.join(dir, "vendor-base.ts"),
      "globalThis.__trialFieldsCalls = [];\n" +
        'export const VERSION = "v-fields";\n' +
        "export function vendorBase(blocks, model, options) {\n" +
        '  globalThis.__trialFieldsCalls.push({ hook: "begin", model: model ? { ...model } : model, options: { ...options } });\n' +
        '  return ["VENDOR", ...blocks.slice(1)];\n' +
        "}\n" +
        "export function vendorBasePayload(payload, model, options) {\n" +
        '  globalThis.__trialFieldsCalls.push({ hook: "request", model: model ? { ...model } : model, options: { ...options } });\n' +
        '  return { ...payload, system: "VENDOR" };\n' +
        "}\n"
    );
    await writeFile(path.join(dir, "trial.json"), trialConfig(dir));
    process.env.LEGION_VENDOR_BASE_TRIAL = path.join(dir, "trial.json");
    const roster = testAgentRoster();
    const registry = { list: () => roster };
    const globalRegistry = spyOn(hostAgentRegistryMock.AgentRegistry, "global").mockReturnValue(
      registry
    );
    onTestFinished(() => {
      trialLineageFor(registry).forget("ses_fields_root");
      globalRegistry.mockRestore();
      delete (globalThis as Record<string, unknown>).__trialFieldsCalls;
    });
    const worker = await claimPane({
      role: "implementer",
      issue: "REPO-43",
      sessionId: "ses_fields_root",
    });
    process.env.DISPATCH_URL = "http://dispatch.fields.test";
    process.env.DISPATCH_TOKEN = fixtureSecret("dsp");
    const paneFetch = globalThis.fetch;
    globalThis.fetch = (async (input, init) => {
      const url = new URL(input.toString());
      if (url.host === "dispatch.fields.test") {
        return url.pathname === "/api/v1/issues/REPO-43"
          ? Response.json({ key: "REPO-43", assignee: "person@example.com" })
          : new Response(null, { status: 404 });
      }
      return paneFetch(input, init);
    }) as typeof fetch;
    roster.push({ id: "worker", kind: "main", session: worker.context, sessionFile: null });
    await worker.start();

    worker.activeTools.splice(0, worker.activeTools.length, "read", "eval", "bash", "task");
    const richModel: HostModel = {
      provider: "anthropic",
      id: "claude-opus-5-5",
      api: "anthropic-messages",
      maxTokens: 8192,
    };
    const richContext: SessionContext = {
      ...worker.context,
      models: {
        ...worker.context.models!,
        current: () => richModel,
      },
    };
    await hook(worker.handlers, "before_agent_start")(
      { prompt: "Work.", systemPrompt: ["base", "context"] },
      richContext
    );
    await hook(worker.handlers, "before_provider_request")(
      { payload: { system: "base", messages: [] } },
      richContext
    );
    const calls = (globalThis as Record<string, unknown>).__trialFieldsCalls as {
      hook: string;
      model: Record<string, unknown>;
      options: Record<string, unknown>;
    }[];
    expect(calls).toHaveLength(2);
    for (const call of calls) {
      expect(call.model).toEqual({
        provider: "anthropic",
        id: "claude-opus-5-5",
        api: "anthropic-messages",
        maxTokens: 8192,
      });
      expect(call.options).toHaveProperty("tools");
      expect(call.options.tools).toEqual(["read", "eval", "bash", "task"]);
    }
    expect(calls[0].hook).toBe("begin");
    expect(calls[0].options.subagent).toBe(false);
    expect(calls[1].hook).toBe("request");

    calls.length = 0;
    worker.activeTools.splice(0, worker.activeTools.length, "read");
    const switchedModel: HostModel = {
      provider: "anthropic",
      id: "claude-opus-5-5",
      maxTokens: 64000,
    };
    const switchedContext: SessionContext = {
      ...worker.context,
      models: {
        ...worker.context.models!,
        current: () => switchedModel,
      },
    };
    await hook(worker.handlers, "before_agent_start")(
      { prompt: "Again.", systemPrompt: ["base", "context"] },
      switchedContext
    );
    await hook(worker.handlers, "before_provider_request")(
      { payload: { system: "base", messages: [] } },
      switchedContext
    );
    expect(calls).toHaveLength(2);
    for (const call of calls) {
      expect(call.model).toEqual({
        provider: "anthropic",
        id: "claude-opus-5-5",
        maxTokens: 64000,
      });
      expect(call.model).not.toHaveProperty("api");
      expect(call.options.tools).toEqual(["read"]);
    }

    calls.length = 0;
    const child = await createPi({ bindEnvoy: false });
    legionExtension(child.pi);
    const childBase = sessionContext("ses_fields_child", path.join(worker.stateDir, "child.jsonl"));
    const childCtx: SessionContext = {
      ...childBase,
      sessionManager: { ...childBase.sessionManager, getBranch: () => child.entries },
      agent: { kind: "sub", id: "task-child-fields" },
      taskDepth: 1,
      models: {
        ...worker.context.models!,
        current: () => richModel,
      },
    };
    roster.push({
      id: "task-child-fields",
      kind: "sub" as const,
      parentId: "worker",
      session: childCtx,
      sessionFile: null,
    });
    await hook(child.handlers, "session_start")({}, childCtx);
    await hook(child.handlers, "before_agent_start")(
      { prompt: "Sub.", systemPrompt: ["base", "context"] },
      childCtx
    );
    expect(calls).toHaveLength(1);
    expect(calls[0].options.subagent).toBe(true);
    expect(calls[0].model).toEqual({
      provider: "anthropic",
      id: "claude-opus-5-5",
      api: "anthropic-messages",
      maxTokens: 8192,
    });

    calls.length = 0;
    const bareModel: HostModel = { provider: "anthropic", id: "claude-opus-5-5" };
    const bareContext: SessionContext = {
      ...worker.context,
      models: {
        ...worker.context.models!,
        current: () => bareModel,
      },
    };
    worker.activeTools.splice(0, worker.activeTools.length);
    await hook(worker.handlers, "before_agent_start")(
      { prompt: "Bare.", systemPrompt: ["base", "context"] },
      bareContext
    );
    await hook(worker.handlers, "before_provider_request")(
      { payload: { system: "base", messages: [] } },
      bareContext
    );
    expect(calls).toHaveLength(2);
    for (const call of calls) {
      expect(call.model).toEqual({ provider: "anthropic", id: "claude-opus-5-5" });
      expect(call.model).not.toHaveProperty("maxTokens");
      expect(call.model).not.toHaveProperty("api");
      expect(call.options.tools).toEqual([]);
    }
  });

  test("when getActiveTools throws, neither hook passes tools to the vendor module", async () => {
    const dir = await mkdtemp(path.join(bunModuleRoot(), "vendor-base-trial-ntools-"));
    temporaryPaths.push(dir);
    await writeFile(
      path.join(dir, "vendor-base.ts"),
      "globalThis.__trialNoToolsCalls = [];\n" +
        'export const VERSION = "v-ntools";\n' +
        "export function vendorBase(blocks, model, options) {\n" +
        '  globalThis.__trialNoToolsCalls.push({ hook: "begin", options: { ...options } });\n' +
        '  return ["VENDOR", ...blocks.slice(1)];\n' +
        "}\n" +
        "export function vendorBasePayload(payload, model, options) {\n" +
        '  globalThis.__trialNoToolsCalls.push({ hook: "request", options: { ...options } });\n' +
        '  return { ...payload, system: "VENDOR" };\n' +
        "}\n"
    );
    await writeFile(path.join(dir, "trial.json"), trialConfig(dir));
    process.env.LEGION_VENDOR_BASE_TRIAL = path.join(dir, "trial.json");
    const roster = testAgentRoster();
    const registry = { list: () => roster };
    const globalRegistry = spyOn(hostAgentRegistryMock.AgentRegistry, "global").mockReturnValue(
      registry
    );
    onTestFinished(() => {
      trialLineageFor(registry).forget("ses_ntools");
      globalRegistry.mockRestore();
      delete (globalThis as Record<string, unknown>).__trialNoToolsCalls;
    });
    const worker = await claimPane({
      role: "implementer",
      issue: "REPO-43",
      sessionId: "ses_ntools",
    });
    process.env.DISPATCH_URL = "http://dispatch.ntools.test";
    process.env.DISPATCH_TOKEN = fixtureSecret("dsp");
    const paneFetch = globalThis.fetch;
    globalThis.fetch = (async (input, init) => {
      const url = new URL(input.toString());
      if (url.host === "dispatch.ntools.test") {
        return url.pathname === "/api/v1/issues/REPO-43"
          ? Response.json({ key: "REPO-43", assignee: "person@example.com" })
          : new Response(null, { status: 404 });
      }
      return paneFetch(input, init);
    }) as typeof fetch;
    roster.push({ id: "worker", kind: "main", session: worker.context, sessionFile: null });
    await worker.start();

    const getActiveToolsSpy = spyOn(worker.pi, "getActiveTools" as never).mockImplementation(
      (() => {
        throw new Error("no session");
      }) as never
    );
    onTestFinished(() => getActiveToolsSpy.mockRestore());

    await hook(worker.handlers, "before_agent_start")(
      { prompt: "Throw.", systemPrompt: ["base", "context"] },
      worker.context
    );
    await hook(worker.handlers, "before_provider_request")(
      { payload: { system: "base", messages: [] } },
      worker.context
    );
    const ntCalls = (globalThis as Record<string, unknown>).__trialNoToolsCalls as {
      hook: string;
      options: Record<string, unknown>;
    }[];
    expect(ntCalls).toHaveLength(2);
    for (const call of ntCalls) {
      expect(call.options).not.toHaveProperty("tools");
      expect(call.options.subagent).toBe(false);
    }
  });

  test("control arm sessions never call the vendor module regardless of tools or maxTokens", async () => {
    const dir = await mkdtemp(path.join(bunModuleRoot(), "vendor-base-trial-ctrl-"));
    temporaryPaths.push(dir);
    await writeFile(
      path.join(dir, "vendor-base.ts"),
      "globalThis.__trialCtrlCalls = [];\n" +
        'export const VERSION = "v-ctrl";\n' +
        "export function vendorBase(blocks, model, options) {\n" +
        '  globalThis.__trialCtrlCalls.push("called");\n' +
        '  return ["VENDOR", ...blocks.slice(1)];\n' +
        "}\n" +
        "export function vendorBasePayload(payload, model, options) {\n" +
        '  globalThis.__trialCtrlCalls.push("called");\n' +
        '  return { ...payload, system: "VENDOR" };\n' +
        "}\n"
    );
    const ctrlConfig = JSON.stringify({
      experiment: "vendor-base-hook-4",
      startsAt: "2026-01-01T00:00:00Z",
      endsAt: "2099-01-01T00:00:00Z",
      arms: [
        { name: "current", weight: 1 },
        { name: "vendor", weight: 1 },
      ],
      vendorArm: "vendor",
      assignee: "person@example.com",
      module: "vendor-base.ts",
    });
    await writeFile(path.join(dir, "trial.json"), ctrlConfig);
    process.env.LEGION_VENDOR_BASE_TRIAL = path.join(dir, "trial.json");
    const roster = testAgentRoster();
    const registry = { list: () => roster };
    const globalRegistry = spyOn(hostAgentRegistryMock.AgentRegistry, "global").mockReturnValue(
      registry
    );
    onTestFinished(() => {
      trialLineageFor(registry).forget("ses_ctrl_check");
      globalRegistry.mockRestore();
      delete (globalThis as Record<string, unknown>).__trialCtrlCalls;
    });
    const worker = await claimPane({
      role: "implementer",
      issue: "REPO-44",
      sessionId: "ses_ctrl_check",
    });
    process.env.DISPATCH_URL = "http://dispatch.ctrl.test";
    process.env.DISPATCH_TOKEN = fixtureSecret("dsp");
    const paneFetch = globalThis.fetch;
    globalThis.fetch = (async (input, init) => {
      const url = new URL(input.toString());
      if (url.host === "dispatch.ctrl.test") {
        return url.pathname === "/api/v1/issues/REPO-44"
          ? Response.json({ key: "REPO-44", assignee: "person@example.com" })
          : new Response(null, { status: 404 });
      }
      return paneFetch(input, init);
    }) as typeof fetch;
    roster.push({ id: "worker", kind: "main", session: worker.context, sessionFile: null });
    await worker.start();
    const richModel: HostModel = {
      provider: "anthropic",
      id: "claude-opus-5-5",
      maxTokens: 8192,
      api: "anthropic-messages",
    };
    const richCtx: SessionContext = {
      ...worker.context,
      models: { ...worker.context.models!, current: () => richModel },
    };
    const startResult = await hook(worker.handlers, "before_agent_start")(
      { prompt: "Control.", systemPrompt: ["base", "context"] },
      richCtx
    );
    const payloadResult = await hook(worker.handlers, "before_provider_request")(
      { payload: { system: "base", messages: [] } },
      richCtx
    );
    const ctrlCalls = (globalThis as Record<string, unknown>).__trialCtrlCalls as
      | string[]
      | undefined;
    expect(ctrlCalls ?? []).toHaveLength(0);
    expect(startResult).toBeUndefined();
    expect(payloadResult).toBeUndefined();
    expect(vendorRecords(worker.entries)).toContainEqual(
      expect.objectContaining({ status: "control", issueKey: "REPO-44" })
    );
  });
});
