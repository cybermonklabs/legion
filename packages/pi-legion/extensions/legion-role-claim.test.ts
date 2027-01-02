import "../../cipher-client/test/no-outside-services-preload";
import { afterAll, afterEach, beforeAll, beforeEach, expect, mock, test } from "bun:test";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import path, { join } from "node:path";
import { legacyAgentSubject, roleToken, SESSION_HEARTBEAT_MS } from "@legion/contracts";
import {
  HEARTBEAT_RETRY_MAX_MS,
  HEARTBEAT_RETRY_MIN_MS,
} from "@legion/envoy-client/envoy-settings";
import type { ZodNumberProperty, ZodStringProperty } from "@legion/pi-shared/pi-types";
import { DEFAULT_STALL_LIMITS } from "@legion/pi-shared/stall-limits";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { captureEnvironment, type EnvironmentRestore } from "@legion/test-fixtures/environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";
import type envoyEntryDefault from "../../pi-envoy/extensions/envoy";
import type { resetNatsConnectForTests as ResetNatsConnectForTests } from "../../pi-envoy/extensions/envoy";
import { plainTimers } from "../../pi-envoy/src/session-timers";
import {
  holdPlainTimers,
  letPlainTimersRun,
  plainIntervals,
} from "../../pi-envoy/test/plain-timers";
import { STALL_NOTICE_SWEEP_MS } from "../src/stall-evidence";
import type legionEntryDefault from "./legion";

const registered: Record<string, unknown> = JSON.parse(
  readFileSync(
    path.resolve(import.meta.dir, "../../contracts/fixtures/daemon-api/register.json"),
    "utf8"
  )
);

const natsStandInConnect = async () => ({
  isClosed: () => false,
  closed: () => new Promise<void>(() => undefined),
  status: () => ({
    [Symbol.asyncIterator]: () => ({ next: () => new Promise<never>(() => undefined) }),
  }),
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

import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer";
import { hostAgentRegistryMock } from "@legion/pi-shared/test/host-registry";

mock.module("@oh-my-pi/pi-coding-agent/registry/agent-registry", () => hostAgentRegistryMock);
const envoyConfigDirectory = temporaryDirectory("legion-role-claim-envoy-config");
const envoyConfigFile = join(envoyConfigDirectory, "envoy.json");

const paneDirectory = temporaryDirectories("legion-role-claim-pane");

let envoyExtension: typeof envoyEntryDefault;
let legionExtension: typeof legionEntryDefault;
let resetNatsConnectForTests: typeof ResetNatsConnectForTests | undefined;
let restoreEntryEnvironment: EnvironmentRestore | undefined;

beforeAll(async () => {
  writeFileSync(envoyConfigFile, "{}\n");
  restoreEntryEnvironment = captureEnvironment([
    "ENVOY_CONFIG_FILE",
    "OMP_PROFILE",
    "PI_CODING_AGENT_DIR",
    "PATH",
    "DISPATCH_HOST",
    "DISPATCH_SESSION_ID",
  ]);
  process.env.ENVOY_CONFIG_FILE = envoyConfigFile;
  delete process.env.OMP_PROFILE;
  delete process.env.PI_CODING_AGENT_DIR;
  const envoyEntry = await import("../../pi-envoy/extensions/envoy.ts?envoy-entry");
  envoyExtension = envoyEntry.default;
  resetNatsConnectForTests = envoyEntry.resetNatsConnectForTests;
  envoyEntry.setNatsConnectForTests(natsStandInConnect);
  const legionEntry = await import("./legion.ts?legion-entry");
  legionExtension = legionEntry.default;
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
    namesIn: async () => [],
    kindOf: async () => undefined,
    run: async () => ({ code: 1, stdout: "", stderr: "no command runs in this test" }),
  }));
});

afterAll(() => {
  restoreEntryEnvironment?.();
  resetNatsConnectForTests?.();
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
const originalFetch = globalThis.fetch;
const originalEnvironment = {
  ENVOY_NATS_URL: process.env.ENVOY_NATS_URL,
  ENVOY_HEARTBEAT_MS: process.env.ENVOY_HEARTBEAT_MS,
  ENVOY_URL: process.env.ENVOY_URL,
  LEGION_BOOT_TOKEN: process.env.LEGION_BOOT_TOKEN,
  LEGION_DAEMON_URL: process.env.LEGION_DAEMON_URL,
  LEGION_GENERATION: process.env.LEGION_GENERATION,
  LEGION_ISSUE: process.env.LEGION_ISSUE,
  LEGION_ROLE: process.env.LEGION_ROLE,
  LEGION_TREE: process.env.LEGION_TREE,
  LEGION_STATE_DIR: process.env.LEGION_STATE_DIR,
  HOME: process.env.HOME,
  BUN_RUNTIME_TRANSPILER_CACHE_PATH: process.env.BUN_RUNTIME_TRANSPILER_CACHE_PATH,
  DISPATCH_URL: process.env.DISPATCH_URL,
  DISPATCH_TOKEN: process.env.DISPATCH_TOKEN,
  DISPATCH_STATE_DIR: process.env.DISPATCH_STATE_DIR,
} as const;
let dispatchState = "";
beforeEach(() => {
  holdPlainTimers();
  process.env.HOME = "/nonexistent-home-for-legion-tests";
  Object.assign(process.env, bunCacheOff);
  delete process.env.DISPATCH_URL;
  delete process.env.DISPATCH_TOKEN;
  dispatchState = mkdtempSync(join(tmpdir(), "legion-role-claim-dispatch-"));
  process.env.DISPATCH_STATE_DIR = dispatchState;
});
afterEach(() => {
  letPlainTimersRun();
  rmSync(dispatchState, { recursive: true, force: true });
  globalThis.fetch = originalFetch;
  for (const [key, value] of Object.entries(originalEnvironment)) {
    if (value === undefined) delete process.env[key];
    else process.env[key] = value;
  }
});
// If this test fails because it is brittle, delete it.
test("keeps a Legion role claimant fresh regardless of extension initialization order", async () => {
  const handlers = new Map<string, Handler[]>();
  const intervals: { readonly callback: () => void; readonly delayMs: number }[] = [];
  const retries: { readonly callback: () => void | Promise<void>; readonly delayMs: number }[] = [];
  const retryScheduled = Promise.withResolvers<void>();
  const heartbeatWarnings: string[] = [];
  const registrations: { readonly session_id: string; readonly topics: readonly string[] }[] = [];
  const heartbeatRegistration = Promise.withResolvers<void>();
  const roleClaimed = Promise.withResolvers<void>();
  const tree = "REPO-42";
  const sessionID = "ses_legion_root";
  const role = roleToken("omp", tree, "architect");
  const bootToken = fixtureSecret("boot");
  const registrationSecret = fixtureSecret("reg");
  process.env.ENVOY_NATS_URL = "nats://nats-under-test:4222";
  process.env.ENVOY_HEARTBEAT_MS = String(SESSION_HEARTBEAT_MS);
  process.env.ENVOY_URL = "http://envoy.test";
  process.env.LEGION_DAEMON_URL = "http://daemon.test";
  process.env.LEGION_BOOT_TOKEN = bootToken;
  process.env.LEGION_STATE_DIR = paneDirectory("state");
  process.env.LEGION_TREE = tree;
  process.env.LEGION_ROLE = "architect";
  process.env.LEGION_ISSUE = tree;
  globalThis.fetch = (async (input, init) => {
    const url = new URL(input.toString());
    if (url.pathname === "/legion/v1/claims/register") {
      return Response.json({
        ...registered,
        claimToken: role,
        tree,
        issue: tree,
        role: "architect",
        generation: 3,
        secret: registrationSecret,
      });
    }
    if (url.pathname === "/legion/v1/claims/ready") return new Response(null, { status: 204 });
    if (url.pathname === "/v1/interests/subscribe") {
      const body = JSON.parse(init?.body?.toString() ?? "{}") as {
        readonly session_id: string;
        readonly topics: readonly string[];
      };
      registrations.push(body);
      if (registrations.length === 2) roleClaimed.resolve();
      if (registrations.length === 3) heartbeatRegistration.resolve();
      return Response.json({
        session_id: body.session_id,
        machine_id: "test",
        dir: "/tmp",
        topics: body.topics,
        delivery: consumerDelivery(body.session_id, { streamID: "legion-role-claim-stream" }),
      });
    }
    return Response.json({ session_id: sessionID, machine_id: "test", dir: "/tmp", topics: [] });
  }) as typeof fetch;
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
  const createPi = () => ({
    zod: {
      object: (shape: Record<string, unknown>) =>
        Object.defineProperty({ ...shape }, "optional", { value: property }),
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
      const eventHandlers = handlers.get(event);
      if (eventHandlers === undefined) handlers.set(event, [handler]);
      else eventHandlers.push(handler);
    },
    registerTool: () => undefined,
    registerCommand: () => undefined,
    registerMessageRenderer: () => undefined,
  });
  const envoyPi = createPi();
  const legionPi = createPi();
  const context: Context = {
    cwd: paneDirectory("workspace"),
    sessionManager: {
      getSessionId: () => sessionID,
      getSessionFile: () => "/tmp/legion-root.jsonl",
      ensureOnDisk: async () => undefined,
      getEntries: () => [],
    },
    setInterval: (callback, delayMs) => intervals.push({ callback, delayMs }),
    setTimeout: (callback, delayMs) => {
      retries.push({ callback, delayMs });
      if (registrations.length >= 3) retryScheduled.resolve();
    },
    ui: {
      notify: (message) => {
        if (message.includes("registry heartbeat failed")) heartbeatWarnings.push(message);
      },
      onTerminalInput: () => () => undefined,
      getEditorText: () => "",
    },
  };

  legionExtension(legionPi as never);
  await envoyExtension(envoyPi as never);
  const sessionStart = handlers.get("session_start")?.[0];
  if (sessionStart === undefined) {
    throw new Error("Legion lifecycle handlers were not registered");
  }
  await sessionStart({}, context);

  expect(registrations).toHaveLength(0);
  // A root architect's pane sweeps its tool calls for stalls, as a phase worker's does.
  expect(intervals.map(({ delayMs }) => delayMs)).toContain(STALL_NOTICE_SWEEP_MS);
  expect(intervals).toHaveLength(3);
  const beforeClaim = intervals.length;
  expect(retries.map((retry) => retry.delayMs)).toEqual([DEFAULT_STALL_LIMITS.resumeMs]);
  const bootTimers = retries.length;

  const agentStart = handlers.get("agent_start")?.[0];
  if (agentStart === undefined) throw new Error("Legion's agent_start handler was not registered");
  await agentStart({}, context);
  await settled("the role claim's refreshed listener registration", roleClaimed.promise);

  expect(intervals).toHaveLength(beforeClaim);
  expect(registrations).toHaveLength(2);
  expect(plainTimers.setInterval).toHaveBeenLastCalledWith(
    expect.any(Function),
    SESSION_HEARTBEAT_MS
  );
  const [heartbeat = expect.unreachable()] = plainIntervals();
  heartbeat();
  await settled("the heartbeat's listener registration", heartbeatRegistration.promise);
  expect(registrations).toHaveLength(3);
  expect(registrations[2]).toMatchObject({
    session_id: sessionID,
    topics: [legacyAgentSubject(sessionID)],
  });
  await settled("the failed heartbeat's retry", retryScheduled.promise);
  expect(heartbeatWarnings).toEqual([]);
  const heartbeatRetries = retries.slice(bootTimers);
  expect(heartbeatRetries).toHaveLength(1);
  expect(heartbeatRetries[0]?.delayMs).toBeGreaterThanOrEqual(HEARTBEAT_RETRY_MIN_MS);
  expect(heartbeatRetries[0]?.delayMs).toBeLessThanOrEqual(HEARTBEAT_RETRY_MAX_MS);
});
