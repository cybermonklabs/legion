import {
  afterAll,
  afterEach,
  beforeAll,
  beforeEach,
  expect,
  jest,
  mock,
  setSystemTime,
  spyOn,
} from "bun:test";
import { createHash } from "node:crypto";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { Socket, type TcpSocketConnectOpts } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { forgetBrokerClients } from "@legion/envoy-client/broker-credential";
import type {
  DeliveryLedgerHost,
  DeliveryLedgerOptions,
} from "@legion/envoy-client/delivery-ledger";
import type { ExecFn } from "@legion/envoy-client/dispatch-cwd";
import type { TmuxPlaceReading } from "@legion/envoy-client/tmux-place";
import { resetEnvoyPluginInterfaceForTests } from "@legion/pi-shared/interface";
import { testAgentRoster } from "@legion/pi-shared/test/host-registry";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { realTimeDeadline } from "@legion/test-fixtures/deadline";
import { captureEnvironment, restoreEnvironment } from "@legion/test-fixtures/environment";
import { turnsUntil } from "@legion/test-fixtures/fake-clock";
import { holdRefusedPort, type RefusedPort } from "@legion/test-fixtures/refused-port";
import { settled, until } from "@legion/test-fixtures/wait";
import type { UserInputBuiltinCommand } from "@oh-my-pi/pi-coding-agent/extensibility/extensions/send-user-input-handler";
import { logger, procmgr } from "@oh-my-pi/pi-utils";
import type { z } from "zod";
import type * as EnvoyEntry from "../extensions/envoy";
import { resetEnvoySessionsForTests } from "../src/envoy-session";
import { RecordLoopSlice } from "../src/host-records";
import { plainTimers } from "../src/session-timers";
import { contextTimeout } from "./context-timer";
import {
  advanceRowGeneration,
  fromEndedRow,
  natsStandIn,
  originalFetch,
  resetNatsStandIn,
  responseWithRegistration,
  rowCheck,
  stillOn,
} from "./listener-stand-in";
import {
  createStandInHost,
  type EventHandler,
  type RegisteredTool,
  type SessionContext,
} from "./stand-in-host";

const clipboardState = {
  copiedSessionIDs: [] as string[],
  error: undefined as Error | undefined,
};

mock.module("@oh-my-pi/pi-coding-agent/utils/clipboard", () => ({
  copyToClipboard: async (text: string) => {
    if (clipboardState.error !== undefined) throw clipboardState.error;
    clipboardState.copiedSessionIDs.push(text);
  },
}));
export const hostBuiltins: UserInputBuiltinCommand[] = [];
mock.module("@oh-my-pi/pi-coding-agent/extensibility/extensions/send-user-input-handler", () => ({
  listUserInputBuiltinCommands: () => hostBuiltins,
}));
const refusedPlace = (): TmuxPlaceReading => ({ kind: "refused" });
export const tmuxPlaceState = {
  calls: [] as { readonly env: Record<string, string | undefined> }[],
  reading: refusedPlace as (
    env: Record<string, string | undefined>,
    exec: ExecFn
  ) => TmuxPlaceReading | Promise<TmuxPlaceReading>,
};
export const { readTmuxPlace: realReadTmuxPlace } = await import("@legion/envoy-client/tmux-place");
mock.module("@legion/envoy-client/tmux-place", () => ({
  readTmuxPlace: async (env: Record<string, string | undefined>, exec: ExecFn) => {
    tmuxPlaceState.calls.push({ env });
    return tmuxPlaceState.reading(env, exec);
  },
}));
const realDeliveryLedger = await import("@legion/envoy-client/delivery-ledger");
const realCreateDeliveryLedger = realDeliveryLedger.createDeliveryLedger;
export const ledgerSeam: { beforeFailureNotice?: (addressed: string) => Promise<void> } = {};
mock.module("@legion/envoy-client/delivery-ledger", () => ({
  ...realDeliveryLedger,
  createDeliveryLedger: (options: DeliveryLedgerOptions) => {
    const host: DeliveryLedgerHost = {
      ...options.host,
      showFailureNotice: async (addressed, notice) => {
        await ledgerSeam.beforeFailureNotice?.(addressed);
        const outcome = await options.host.showFailureNotice(addressed, notice);
        return outcome === "queued" ? "queued" : "shown";
      },
    };
    return realCreateDeliveryLedger({ ...options, host });
  },
}));

const originalAbortTimeout = AbortSignal.timeout;
const originalGlobalSetTimeout = globalThis.setTimeout;
const originalConsoleWarn = console.warn;

const originalStartCwd = process.cwd();

const originalNatsUrl = process.env.ENVOY_NATS_URL;
const originalEnvoyUrl = process.env.ENVOY_URL;
const originalHome = process.env.HOME;
const originalPath = process.env.PATH;
const originalDispatchUrl = process.env.DISPATCH_URL;
const originalDispatchToken = process.env.DISPATCH_TOKEN;
const originalDispatchTokenFile = process.env.DISPATCH_TOKEN_FILE;
const originalMachineID = process.env.ENVOY_MACHINE_ID;
const originalAgentboxHost = process.env.AGENTBOX_HOST;
const originalTmux = process.env.TMUX;
const originalTmuxPane = process.env.TMUX_PANE;
const originalDispatchSessionId = process.env.DISPATCH_SESSION_ID;
const originalDispatchHost = process.env.DISPATCH_HOST;
const originalDispatchStateDir = process.env.DISPATCH_STATE_DIR;
const originalXdgStateHome = process.env.XDG_STATE_HOME;
const configVariables = [
  "ENVOY_CONFIG_FILE",
  "OMP_PROFILE",
  "PI_CODING_AGENT_DIR",
  "XDG_CONFIG_HOME",
  "ENVOY_TOKEN",
  "ENVOY_TOKEN_FILE",
  "ENVOY_NATIVE_NATS_URL",
  "NATS_NKEY_SEED",
  "NATS_NKEY_SEED_FILE",
  "NATS_AUTH",
  "AGENT_SECRETS_URL",
  "AGENT_SECRETS_MACHINE_IDENTITY",
  "AGENT_SECRETS_MACHINE_TOKEN_FILE",
  "AGENT_SECRETS_SIGNIN_DIR",
  "AGENT_SECRETS_PERSON",
  "PERSON_SIGNIN_TRADE",
  "AGENT_SECRETS_SIGNIN_ISSUER",
  "AGENT_SECRETS_SIGNIN_CLIENT_ID",
  "AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE",
  "DISPATCH_TOKEN_BROKER",
  "DISPATCH_TOKEN_BROKER_READ",
  "DISPATCH_TOKEN_BROKER_AS_OF",
] as const;
const originalConfigVariables = configVariables.map((name) => [name, process.env[name]] as const);
const rowSetVariables = [
  "ENVOY_CONTEXT_FRAME_INTERVAL_MS",
  "ENVOY_RESUBSCRIBE_DELAY_MS",
  "ENVOY_SUBSCRIBE_FLUSH_TIMEOUT_MS",
  "ENVOY_SHELL_COMMAND_LIMIT_MS",
  "ENVOY_TMUX_PLACE_CACHE_MS",
  "ENVOY_HEARTBEAT_MS",
  "ENVOY_PASS_DEADLINE_MS",
  "ENVOY_SELF_CHECK_TIMEOUT_MS",
  "SLACK_POST_API_URL",
] as const;
const EMPTY_ENVOY_JSON = "{}\n";
export let configDirectory = "";

const restoreEntryLoad = captureEnvironment(["PATH", "DISPATCH_HOST", "ENVOY_CONFIG_FILE"]);
const natsStandInEntry = "../extensions/envoy.ts?nats-stand-in";
const {
  resetListenerRetryDelayForTests,
  resetNatsConnectForTests,
  resetSessionRoleLoggedForTests,
  setListenerRetryDelayForTests,
  setNatsConnectForTests: setNatsConnect,
} = (await import(natsStandInEntry)) as typeof EnvoyEntry;
restoreEntryLoad();

export function setNatsConnectForTests(...dialing: Parameters<typeof setNatsConnect>): void {
  if (fromEndedRow()) return;
  setNatsConnect(...dialing);
}

export function useListenerRetryDelay(delayMs: number): void {
  beforeAll(() => setListenerRetryDelayForTests(delayMs));
  afterAll(() => resetListenerRetryDelayForTests());
}

function setUpRow(): void {
  advanceRowGeneration();
  jest.useRealTimers();
  holdPlainTimers();
  contextTimers.length = 0;
  listedEntries.clear();
  resetFileState();
  resetEnvoyPluginInterfaceForTests();
  resetEnvoySessionsForTests();
  testAgentRoster().splice(0);
  process.env.ENVOY_NATS_URL = "nats://nats-under-test:4222";
  process.env.ENVOY_URL = "http://envoy.test";
  globalThis.fetch = (async (input, init) =>
    responseWithRegistration(input, init, [])) as typeof fetch;
  delete process.env.DISPATCH_URL;
  delete process.env.DISPATCH_TOKEN;
  delete process.env.DISPATCH_TOKEN_FILE;
  delete process.env.ENVOY_MACHINE_ID;
  delete process.env.ENVOY_MACHINE_LABEL;
  delete process.env.LEGION_ROLE_PROFILE;
  delete process.env.ENVOY_SESSION_ROLE;
  delete process.env.ENVOY_SESSION_ROLE_SESSION;
  resetSessionRoleLoggedForTests();
  process.env.HOME = "/nonexistent-home-for-envoy-tests";
  Object.assign(process.env, bunCacheOff);
  delete process.env.TMUX;
  delete process.env.TMUX_PANE;
  process.env.ENVOY_TMUX_PLACE_CACHE_MS = "2147483647";
  process.env.DISPATCH_STATE_DIR = mkdtempSync(join(tmpdir(), "envoy-dispatch-state-"));
  delete process.env.DISPATCH_SESSION_ID;
  for (const name of configVariables) delete process.env[name];
  configDirectory = mkdtempSync(join(tmpdir(), "envoy-config-"));
  process.env.ENVOY_CONFIG_FILE = join(configDirectory, "envoy.json");
  writeFileSync(process.env.ENVOY_CONFIG_FILE, EMPTY_ENVOY_JSON);
}

const rowStops = new Set<() => unknown>();

function runRowStops(): Promise<unknown> {
  const left = [...rowStops];
  rowStops.clear();
  return Promise.all(left.map((stop) => stop()));
}

export function rowLogSink(sink: logger.LogSink): () => void {
  stillOn(rowCheck(), "registering a log sink");
  const stop = logger.registerLogSink(sink);
  rowStops.add(stop);
  return stop;
}

export function rowShutdown(shutdown: () => unknown): () => Promise<unknown> {
  stillOn(rowCheck(), "registering the end of something the row started that must end with it");
  let running: Promise<unknown> | undefined;
  const stop = () => {
    running ??= Promise.resolve(shutdown());
    return running;
  };
  rowStops.add(stop);
  return stop;
}

export function rowSessionShutdown(
  fixture: { readonly handlers: ReadonlyMap<string, EventHandler> },
  context: SessionContext | (() => SessionContext)
): () => Promise<unknown> {
  const shutdown = fixture.handlers.get("session_shutdown");
  if (shutdown === undefined) throw new Error("session_shutdown handler was not registered");
  return rowShutdown(async () => shutdown({}, typeof context === "function" ? context() : context));
}

function resetFileState(): void {
  process.chdir(originalStartCwd);
  if (originalNatsUrl === undefined) delete process.env.ENVOY_NATS_URL;
  else process.env.ENVOY_NATS_URL = originalNatsUrl;
  if (originalEnvoyUrl === undefined) delete process.env.ENVOY_URL;
  else process.env.ENVOY_URL = originalEnvoyUrl;
  globalThis.fetch = originalFetch;
  forgetBrokerClients();
  AbortSignal.timeout = originalAbortTimeout;
  globalThis.setTimeout = originalGlobalSetTimeout;
  console.warn = originalConsoleWarn;
  setSystemTime();
  setNatsConnectForTests(natsStandIn);
  if (originalDispatchUrl === undefined) delete process.env.DISPATCH_URL;
  else process.env.DISPATCH_URL = originalDispatchUrl;
  if (originalDispatchToken === undefined) delete process.env.DISPATCH_TOKEN;
  else process.env.DISPATCH_TOKEN = originalDispatchToken;
  if (originalDispatchTokenFile === undefined) delete process.env.DISPATCH_TOKEN_FILE;
  else process.env.DISPATCH_TOKEN_FILE = originalDispatchTokenFile;
  if (originalMachineID === undefined) delete process.env.ENVOY_MACHINE_ID;
  else process.env.ENVOY_MACHINE_ID = originalMachineID;
  if (originalHome === undefined) delete process.env.HOME;
  else process.env.HOME = originalHome;
  if (originalPath === undefined) delete process.env.PATH;
  else process.env.PATH = originalPath;
  if (originalTmux === undefined) delete process.env.TMUX;
  else process.env.TMUX = originalTmux;
  if (originalTmuxPane === undefined) delete process.env.TMUX_PANE;
  else process.env.TMUX_PANE = originalTmuxPane;
  if (
    process.env.DISPATCH_STATE_DIR !== undefined &&
    process.env.DISPATCH_STATE_DIR !== originalDispatchStateDir
  ) {
    rmSync(process.env.DISPATCH_STATE_DIR, { recursive: true, force: true });
  }
  for (const [name, value] of [
    ["DISPATCH_SESSION_ID", originalDispatchSessionId],
    ["DISPATCH_HOST", originalDispatchHost],
    ["DISPATCH_STATE_DIR", originalDispatchStateDir],
    ["AGENTBOX_HOST", originalAgentboxHost],
    ["XDG_STATE_HOME", originalXdgStateHome],
  ] as const) {
    if (value === undefined) delete process.env[name];
    else process.env[name] = value;
  }
  for (const [name, value] of originalConfigVariables) {
    if (value === undefined) delete process.env[name];
    else process.env[name] = value;
  }
  if (configDirectory !== "") rmSync(configDirectory, { recursive: true, force: true });
  procmgr.__resetShellConfigCacheForTests();
  clipboardState.copiedSessionIDs.length = 0;
  clipboardState.error = undefined;
  void runRowStops();
  tmuxPlaceState.calls.length = 0;
  tmuxPlaceState.reading = refusedPlace;
  for (const name of rowSetVariables) delete process.env[name];
  resetNatsStandIn();
  hostBuiltins.length = 0;
  ledgerSeam.beforeFailureNotice = undefined;
}

async function tearDownRow(): Promise<void> {
  advanceRowGeneration();
  jest.useRealTimers();
  try {
    await Promise.all(contextTimers.splice(0));
  } finally {
    try {
      await runRowStops();
    } finally {
      letPlainTimersRun();
      resetFileState();
    }
  }
}

export function useExtensionHarness(): void {
  restoreEnvironment([
    "LEGION_ROLE_PROFILE",
    ...rowSetVariables,
    "ENVOY_MACHINE_ID",
    "ENVOY_MACHINE_LABEL",
    "AGENTBOX_HOST",
    "ENVOY_SESSION_ROLE",
    "ENVOY_SESSION_ROLE_SESSION",
    "BUN_RUNTIME_TRANSPILER_CACHE_PATH",
  ]);
  afterAll(() => resetNatsConnectForTests());
  beforeEach(() => {
    Object.defineProperty(RecordLoopSlice.prototype, "spent", {
      configurable: true,
      get: () => false,
    });
  });
  beforeEach(setUpRow);
  afterEach(tearDownRow);
  afterEach(() => {
    Reflect.deleteProperty(RecordLoopSlice.prototype, "spent");
  });
}

export async function withPacedReads(
  next: (() => Promise<void>) | undefined,
  run: () => Promise<void>
): Promise<void> {
  const spent = Object.getOwnPropertyDescriptor(RecordLoopSlice.prototype, "spent");
  if (spent === undefined) throw new Error("the harness gave a record slice no spent time");
  Object.defineProperty(RecordLoopSlice.prototype, "spent", { configurable: true, get: () => true });
  if (next !== undefined) {
    Object.defineProperty(RecordLoopSlice.prototype, "next", { configurable: true, value: next });
  }
  try {
    await run();
  } finally {
    Object.defineProperty(RecordLoopSlice.prototype, "spent", spent);
    Reflect.deleteProperty(RecordLoopSlice.prototype, "next");
  }
}

export type PiFixture = ReturnType<typeof createPi>;

export function createPi(
  options: { readonly clipboardError?: Error; readonly zod?: typeof z } = {}
) {
  clipboardState.error = options.clipboardError;
  const host = createStandInHost({ zod: options.zod });
  let manager: SessionContext["sessionManager"] | undefined;
  const lines: object[] = [];
  const write = (entry: object): void => {
    lines.push(listEntry(manager?.getSessionId() ?? "", entry));
  };
  const pi: typeof host.pi = {
    ...host.pi,
    on: (event, handler) =>
      host.pi.on(event, async (data, context) => {
        manager = context?.sessionManager ?? manager;
        if ((event as string) === "message_end") write(writtenLine(data));
        return await handler(data, context);
      }),
    appendEntry: (customType, data) => {
      host.pi.appendEntry(customType, data);
      write({ type: "custom", customType, data });
    },
  };
  return { ...host, lines, pi, copiedSessionIDs: clipboardState.copiedSessionIDs };
}

const listedEntries = new Map<string, object[]>();

function listEntry(session: string, entry: object): object {
  const entries = listedEntries.get(session) ?? [];
  listedEntries.set(session, entries);
  const timestamp = new Date().toISOString();
  const line = { id: `line-${session}-${entries.length}`, timestamp, ...entry };
  entries.push(line);
  return line;
}

function writtenLine(event: unknown): object {
  const { message } = event as { readonly message: Readonly<Record<string, unknown>> };
  const { role, ...card } = message;
  return role === "custom" ? { ...card, type: "custom_message" } : { type: "message", message };
}

export const contextTimers: Promise<void>[] = [];

export const TIMER_HORIZON_MS = 1_000;

export const topLevelSession = {
  getSessionFile: (): string | undefined => undefined,
  ensureOnDisk: async (): Promise<void> => undefined,
  getEntries(this: { readonly getSessionId?: () => string }): readonly unknown[] {
    return listedEntries.get(this.getSessionId?.() ?? "") ?? [];
  },
};

export function sessionContext(
  sessionID = "ses_omp",
  hasUI = true
): SessionContext & { readonly hasUI: boolean } {
  return {
    cwd: "/tmp/envoy-omp-test",
    hasUI,
    sessionManager: { ...topLevelSession, getSessionId: () => sessionID },
    setInterval: () => undefined,
    setTimeout: contextTimeout(TIMER_HORIZON_MS, contextTimers),
    ui: {
      notify: () => undefined,
      onTerminalInput: () => () => undefined,
      getEditorText: () => "",
    },
  };
}

export function withSessionAbort(
  context: SessionContext,
  abort: SessionContext["abort"]
): SessionContext {
  if (abort !== undefined) Object.setPrototypeOf(context, { abort });
  return context;
}

export function forwardedRoleEnvelope(role: string, summary: string, label: string) {
  const minted = createHash("sha256").update(label).digest("hex").slice(0, 32);
  return JSON.stringify({
    event_id: `evt-${label}`,
    source: "envoy",
    source_event_id: `source-${label}`,
    topic: `notifications.role.${role}`,
    dedupe_key: `envoy.role.forward.publish.${minted}`,
    issued_at: 1,
    payload_summary: summary,
    trace_id: `trace-${label}`,
  });
}

export function targetedDispatchEnvelope(
  mode: "aside" | "btw" | "steer",
  dedupeKey: string,
  frame: {
    readonly attempt?: number;
    readonly bodyTruncated?: boolean;
    readonly messageID?: string;
  } = {}
): string {
  return JSON.stringify({
    dedupe_key: dedupeKey,
    event_id: `dispatch-${dedupeKey}`,
    issued_at: 1,
    payload: JSON.stringify({
      event: {
        actor: { id: "alice", kind: "user" },
        issue_key: "CORE-1",
        payload: {
          author: { id: "alice", kind: "user" },
          body: `Delivery ${mode} ${dedupeKey}`,
          ...(frame.bodyTruncated === true ? { body_truncated: true } : {}),
          created_at: "2026-09-12T00:00:00Z",
          deliveries: [],
          id: frame.messageID ?? "11111111-1111-4111-8111-111111111111",
          in_reply_to: null,
          issue_key: "CORE-1",
          target: "session:ses_delivery",
        },
        type: "message.created",
      },
      delivery: { attempt: frame.attempt ?? 1, mode },
    }),
    payload_summary: `Delivery ${mode} ${dedupeKey}`,
    source: "dispatch",
    source_event_id: "1",
    topic: "notifications.agent.ses_delivery",
    trace_id: dedupeKey,
  });
}

export const ANY_CLIENT_INSTANCE = expect.stringMatching(/^[0-9a-f]{32}$/);

export async function settle(): Promise<void> {
  for (let turn = 0; turn < 25; turn += 1) {
    const { promise, resolve } = Promise.withResolvers<void>();
    setImmediate(resolve);
    await promise;
  }
}

export async function settleUntil(
  done: () => boolean,
  step: () => Promise<void> = settle
): Promise<void> {
  for (let steps = 0; steps < 1_000 && !done(); steps += 1) await step();
}

export function rowProbe<T>(condition: () => T): () => T {
  const ownRow = rowCheck();
  return () => {
    stillOn(ownRow, "waiting");
    return condition();
  };
}

interface HeldPlainTimer {
  readonly run: () => void;
  readonly delayMs: number;
  stopped: boolean;
  routed?: unknown;
}

/** A host's own interval controls, which a row's plain intervals can run on instead of waiting. */
export interface PlainIntervalRoute {
  readonly setInterval: (run: () => void, delayMs: number) => unknown;
  readonly clearTimer: (handle: never) => void;
}

const heldPlainIntervals: HeldPlainTimer[] = [];
let heldPlainTimeouts: HeldPlainTimer[] | undefined;
let plainIntervalRoute: PlainIntervalRoute | undefined;
const plainTimerSpies: { mockRestore(): void }[] = [];

// The plugin's plain timers (src/session-timers.ts) run only when a row ticks them or routes them
// to its own clock, as the stand-in context's own `setInterval` never runs its callback. Plain
// timeouts run for real unless a row holds them with `holdPlainTimeouts`.
function holdPlainTimers(): void {
  letPlainTimersRun();
  plainTimerSpies.push(
    spyOn(plainTimers, "setInterval").mockImplementation((run, delayMs) => {
      const held: HeldPlainTimer = { run, delayMs, stopped: false };
      heldPlainIntervals.push(held);
      held.routed = plainIntervalRoute?.setInterval(() => {
        if (!held.stopped) run();
      }, delayMs);
      return held as unknown as Timer;
    }),
    spyOn(plainTimers, "clearInterval").mockImplementation((handle) => {
      const held = handle as unknown as HeldPlainTimer;
      held.stopped = true;
      if (held.routed !== undefined) plainIntervalRoute?.clearTimer(held.routed as never);
    }),
    spyOn(plainTimers, "setTimeout").mockImplementation((run, delayMs) => {
      if (heldPlainTimeouts === undefined) return setTimeout(run, delayMs);
      const held: HeldPlainTimer = { run, delayMs, stopped: false };
      heldPlainTimeouts.push(held);
      return held as unknown as Timer;
    })
  );
}

/**
 * Stops holding the plugin's plain timers for the rest of the row, so they run on whatever clock the
 * row installed, such as a simulated process's.
 */
export function letPlainTimersRun(): void {
  for (const spy of plainTimerSpies.splice(0)) spy.mockRestore();
  heldPlainIntervals.length = 0;
  heldPlainTimeouts = undefined;
  plainIntervalRoute = undefined;
}

/** Runs the plain intervals the plugin starts from now to the row's end on `route` as well. */
export function routePlainIntervals(route: PlainIntervalRoute): void {
  plainIntervalRoute = route;
}

/** The callbacks of the plugin's plain repeating timers that this row started and has not stopped. */
export function plainIntervals(): (() => void)[] {
  return heldPlainIntervals.filter((held) => !held.stopped).map((held) => held.run);
}

/** Holds the plugin's plain one-shot timers for the rest of the row; `elapse` runs the held ones. */
export function holdPlainTimeouts() {
  const timeouts: HeldPlainTimer[] = [];
  heldPlainTimeouts = timeouts;
  return {
    timeouts,
    elapse: async (): Promise<void> => {
      for (const { run } of timeouts.splice(0)) await run();
    },
  };
}

/**
 * Ticks the session's registry heartbeat: by default the plain one the row holds, or the first of
 * the given host intervals.
 */
export function heartbeatTicks(intervals: readonly (() => void)[] | undefined = undefined) {
  const beat = (): void => (intervals ?? plainIntervals())[0]?.();
  let registrations = 0;
  let told: (() => void) | undefined;
  return {
    accept: (): void => {
      registrations += 1;
      told?.();
    },
    registrations: (): number => registrations,
    registered: async (): Promise<number> => {
      const ownRow = rowCheck();
      stillOn(ownRow, "waiting for a tick's registration");
      const accepted = Promise.withResolvers<void>();
      told = accepted.resolve;
      try {
        beat();
        await settled("the tick's registration", accepted.promise);
      } finally {
        told = undefined;
      }
      stillOn(ownRow, "waiting for a tick's registration");
      return registrations;
    },
    refreshed: (): Promise<number> => {
      const ownRow = rowCheck();
      const seen = registrations;
      return until("a tick's refresh of the registration", () => {
        stillOn(ownRow, "ticking for a refresh");
        if (registrations !== seen) return registrations;
        beat();
        return undefined;
      });
    },
  };
}

export const NATS_DEFAULT_PORT = 4222;

const LOOPBACK_HOSTS = new Set([undefined, "127.0.0.1", "localhost"]);

export function countLoopbackDials(port: number): { readonly dialed: () => number } {
  const connect = Socket.prototype.connect;
  let refused: RefusedPort | undefined;
  afterEach(() => {
    Socket.prototype.connect = connect;
    refused?.release();
  });
  refused = holdRefusedPort();
  const refusedPort = refused.port;
  let dialed = 0;
  Socket.prototype.connect = function (this: Socket, ...args: unknown[]): Socket {
    const [first, ...rest] = Array.isArray(args[0]) ? args[0] : args;
    const options: TcpSocketConnectOpts =
      typeof first === "object" && first !== null
        ? (first as TcpSocketConnectOpts)
        : { port: Number(first), host: typeof rest[0] === "string" ? rest[0] : undefined };
    if (Number(options.port) !== port || !LOOPBACK_HOSTS.has(options.host)) {
      return Reflect.apply(connect, this, args);
    }
    dialed += 1;
    const listener = rest.find((each) => typeof each === "function");
    return Reflect.apply(connect, this, [
      { ...options, host: "127.0.0.1", port: refusedPort },
      listener,
    ]);
  } as typeof connect;
  return { dialed: () => dialed };
}

const realSetImmediate = globalThis.setImmediate;
const realTurn = () => new Promise<void>((resolve) => realSetImmediate(() => resolve()));

async function heldUntil(
  caller: string,
  what: string,
  done: () => boolean,
  turn: (deadlineReached: Promise<void>) => Promise<unknown>
): Promise<void> {
  const deadline = realTimeDeadline(`${caller} for ${what}`);
  while (!done()) {
    if (deadline.passed()) {
      throw new Error(
        `${what} did not come by the row's deadline, ${deadline.source}, with the test's clock held`
      );
    }
    await turn(deadline.reached);
  }
}

export async function onFakeTimers<T>(body: () => Promise<T>): Promise<T> {
  const ownRow = rowCheck();
  stillOn(ownRow, "starting the test's clock");
  jest.useFakeTimers();
  try {
    return await body();
  } finally {
    if (ownRow()) jest.useRealTimers();
  }
}

function watchSettled<T>(pending: Promise<T> | T): {
  readonly promise: Promise<T>;
  readonly settled: () => boolean;
} {
  let settled = false;
  const promise = Promise.resolve(pending).finally(() => {
    settled = true;
  });
  promise.catch(() => undefined);
  return { promise, settled: () => settled };
}

export async function settledOnEitherClock<T>(what: string, pending: Promise<T>): Promise<T> {
  const ownRow = rowCheck();
  const watch = watchSettled(pending);
  await heldUntil(
    "settledOnEitherClock's wait",
    what,
    () => {
      if (watch.settled()) return true;
      stillOn(ownRow, `waiting for ${what}`);
      return false;
    },
    realTurn
  );
  return await watch.promise;
}

export function onTestClock<T>(pending: () => Promise<T>, waiting: () => boolean): Promise<T> {
  const stepMs = 1_000;
  const steps = 60;
  const ownRow = rowCheck();
  return onFakeTimers(async () => {
    const watch = watchSettled(pending());
    const what = "the work to wait on the test's clock";
    await heldUntil(
      "onTestClock's wait",
      what,
      () => {
        if (watch.settled() || waiting()) return true;
        stillOn(ownRow, `waiting for ${what}`);
        return false;
      },
      realTurn
    );
    for (let step = 0; step < steps && !watch.settled(); step++) {
      for (let flush = 0; flush < 50 && !watch.settled(); flush++) await Promise.resolve();
      if (!watch.settled()) {
        stillOn(ownRow, "moving the test's clock");
        jest.advanceTimersByTime(stepMs);
      }
    }
    for (let flush = 0; flush < 50 && !watch.settled(); flush++) await Promise.resolve();
    if (!watch.settled()) {
      throw new Error(`did not settle within ${steps * stepMs} ms of the test's clock`);
    }
    return await watch.promise;
  });
}

export interface PassClock {
  readonly hold: (what: string, done: () => boolean) => Promise<void>;
  readonly turns: (count: number, why: string, done?: () => boolean) => Promise<void>;
  readonly run: <T>(what: string, pending: Promise<T> | T, turns?: number) => Promise<T>;
  readonly wait: (what: string, done: () => boolean) => Promise<void>;
  readonly waitOn: <T>(what: string, pending: Promise<T> | T) => Promise<T>;
  readonly armed: readonly number[];
  readonly realWork: <T>(pending: Promise<T>) => Promise<T>;
  readonly advance: (ms: number) => Promise<void>;
  readonly steps: (ms: number, stepMs?: number) => Promise<void>;
  readonly stepping: <T>(
    what: string,
    pending: Promise<T> | T,
    withinMs: number,
    stepMs?: number
  ) => Promise<T>;
  readonly steppingUntil: (
    what: string,
    done: () => boolean,
    withinMs: number,
    stepMs?: number
  ) => Promise<void>;
  readonly now: () => number;
}

export async function onPassClock<T>(body: (clock: PassClock) => Promise<T>): Promise<T> {
  const ownRow = rowCheck();
  const settleFor = async (what: string): Promise<void> => {
    await settle();
    stillOn(ownRow, what);
  };
  const timeout = AbortSignal.timeout;
  const armed: number[] = [];
  const holdFor = async (what: string, done: () => boolean, turns: number): Promise<void> => {
    stillOn(ownRow, what);
    for (let turn = 0; turn < turns && !done(); turn += 1) await settleFor(what);
  };
  const watchedTimeout = (ms: number) => {
    armed.push(ms);
    return timeout.call(AbortSignal, ms);
  };
  const working = new Set<Promise<unknown>>();
  const realWorkEnded = async (what: string): Promise<void> => {
    while (working.size > 0) {
      await heldUntil(
        "onPassClock's step",
        "the end of the row's real work",
        () => working.size === 0,
        () => settleFor(what)
      );
      await settleFor(what);
    }
  };
  const advanceFor = async (what: string, ms: number): Promise<void> => {
    stillOn(ownRow, what);
    await realWorkEnded(what);
    jest.advanceTimersByTime(ms);
    await settleFor(what);
    await realWorkEnded(what);
  };
  const clock: PassClock = {
    hold: async (what, done) => {
      const turns = 10_000;
      await holdFor(`waiting for ${what}`, done, turns);
      if (!done()) {
        throw new Error(`${what} did not come in ${turns} turns with the test's clock held`);
      }
    },
    turns: (count, why, done = () => false) =>
      holdFor(`holding the test's clock for ${why}`, done, count),
    run: async (what, pending, turns = 10_000) => {
      const watch = watchSettled(pending);
      await holdFor(`waiting for ${what}`, watch.settled, turns);
      if (!watch.settled()) throw new Error(`${what} did not settle with the test's clock held`);
      return await watch.promise;
    },
    wait: async (what, done) => {
      const at = `waiting for ${what}`;
      stillOn(ownRow, at);
      await heldUntil("onPassClock's wait", what, done, () => settleFor(at));
    },
    waitOn: async (what, pending) => {
      const at = `waiting for ${what}`;
      const watched = Promise.resolve(pending);
      let settled = false;
      const settling = watched.then(
        () => {
          settled = true;
        },
        () => {
          settled = true;
        }
      );
      stillOn(ownRow, at);
      await heldUntil(
        "onPassClock's waitOn",
        what,
        () => settled,
        (deadlineReached) => Promise.race([settling, deadlineReached])
      );
      await settleFor(at);
      return await watched;
    },
    armed,
    realWork: async (pending) => {
      working.add(pending);
      try {
        return await pending;
      } finally {
        working.delete(pending);
      }
    },
    advance: (ms) => advanceFor(`moving the test's clock ${ms} ms`, ms),
    steps: async (ms, stepMs = 10) => {
      const what = `stepping the test's clock ${ms} ms`;
      stillOn(ownRow, what);
      for (let moved = 0; moved < ms; moved += stepMs) await advanceFor(what, stepMs);
    },
    stepping: async (what, pending, withinMs, stepMs = 10) => {
      const at = `stepping the test's clock for ${what}`;
      const watch = watchSettled(pending);
      stillOn(ownRow, at);
      await settleFor(at);
      for (let moved = 0; !watch.settled() && moved < withinMs; moved += stepMs) {
        await advanceFor(at, stepMs);
      }
      if (!watch.settled()) {
        throw new Error(`${what} did not settle within ${withinMs} ms of the test's clock`);
      }
      return await watch.promise;
    },
    steppingUntil: async (what, done, withinMs, stepMs = 10) => {
      const at = `stepping the test's clock for ${what}`;
      stillOn(ownRow, at);
      await settleFor(at);
      let moved = 0;
      while (!done() && moved < withinMs) {
        await advanceFor(at, stepMs);
        moved += stepMs;
      }
      await turnsUntil(what, done, {
        state: () => `the test's clock stepped ${moved} ms, then stood still`,
        each: () => stillOn(ownRow, at),
      });
    },
    now: () => Date.now(),
  };
  const ofBody = "waiting for the body on the test's clock";
  const value = await onFakeTimers(async () => {
    AbortSignal.timeout = watchedTimeout;
    try {
      return await body(clock);
    } catch (error) {
      if (ownRow()) throw error;
      throw new Error(`stopped ${ofBody}: the row ended`, { cause: error });
    } finally {
      if (ownRow()) AbortSignal.timeout = timeout;
    }
  });
  stillOn(ownRow, ofBody);
  return value;
}

export async function withEnvoyTimings<T>(
  timings: {
    readonly heartbeatMs?: number;
    readonly passDeadlineMs?: number;
    readonly tmuxPlaceCacheMs?: number;
  },
  body: () => Promise<T>
): Promise<T> {
  const ownRow = rowCheck();
  stillOn(ownRow, "setting the Envoy timings");
  const restore = captureEnvironment([
    "ENVOY_HEARTBEAT_MS",
    "ENVOY_PASS_DEADLINE_MS",
    "ENVOY_TMUX_PLACE_CACHE_MS",
  ]);
  if (timings.heartbeatMs !== undefined) {
    process.env.ENVOY_HEARTBEAT_MS = String(timings.heartbeatMs);
  }
  if (timings.passDeadlineMs !== undefined) {
    process.env.ENVOY_PASS_DEADLINE_MS = String(timings.passDeadlineMs);
  }
  if (timings.tmuxPlaceCacheMs !== undefined) {
    process.env.ENVOY_TMUX_PLACE_CACHE_MS = String(timings.tmuxPlaceCacheMs);
  }
  try {
    return await body();
  } finally {
    if (ownRow()) restore();
  }
}

export function capAttemptTimeout(ms: number): void {
  AbortSignal.timeout = (requested: number) =>
    originalAbortTimeout.call(AbortSignal, Math.min(requested, ms));
}

export const UNRACED_PASS_DEADLINE_MS = 3_600_000;

export function holdPassDeadline(): () => void {
  stillOn(rowCheck(), "holding the deadline of passes and role moves");
  process.env.ENVOY_PASS_DEADLINE_MS = String(UNRACED_PASS_DEADLINE_MS);
  const arm = globalThis.setTimeout;
  let newest: (() => void) | undefined;
  globalThis.setTimeout = ((run: () => void, ms?: number, ...rest: []) => {
    if (ms === UNRACED_PASS_DEADLINE_MS) newest = run;
    return arm(run, ms, ...rest);
  }) as unknown as typeof setTimeout;
  return () => {
    if (newest === undefined) throw new Error("no pass or role move has begun");
    newest();
  };
}

export function sessionRoleLines(): { readonly lines: string[]; readonly stop: () => void } {
  const lines: string[] = [];
  const stop = rowLogSink((entry) => {
    if (entry.level === "warn" && entry.message.startsWith("envoy: ENVOY_SESSION_ROLE ")) {
      lines.push(entry.message);
    }
  });
  return { lines, stop };
}

export async function followedTopics(
  tools: readonly RegisteredTool[],
  context: SessionContext
): Promise<readonly string[]> {
  const whoami = tools.find((tool) => tool.name === "envoy_whoami");
  if (whoami === undefined) throw new Error("envoy_whoami was not registered");
  const { details } = await whoami.execute("follows", {}, undefined, undefined, context);
  const topics = details.topics;
  if (!Array.isArray(topics)) throw new Error("envoy_whoami reported no topics");
  return topics.filter((topic): topic is string => typeof topic === "string");
}
