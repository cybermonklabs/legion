import { expect, mock, spyOn, test } from "bun:test";
import { writeFile } from "node:fs/promises";
import * as path from "node:path";
import type { HostEntry, PiApi, PiEventContract, SessionContext } from "@legion/pi-shared/pi-types";
import {
  CompactedSessionHost,
  OLDER_ENTRIES_RULE,
  type OlderReadException,
} from "@legion/pi-shared/test/compacted-session";
import { restoreEnvironment } from "@legion/test-fixtures/environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { EnvoyModule } from "../test/envoy-module";
import {
  createPi,
  rowShutdown,
  sessionContext,
  settle,
  useExtensionHarness,
} from "../test/extension-harness";
import {
  claimGranted,
  inRow,
  response,
  responseWithRegistration,
  standInFetch,
} from "../test/listener-stand-in";

const EXCEPTIONS: readonly OlderReadException[] = [];
const EXCEPTION_RULE = `${OLDER_ENTRIES_RULE}; a read that has to stay for now goes into EXCEPTIONS in this file, with its function and what ends it`;
const usedExceptions = new Set<OlderReadException>();

mock.module("@oh-my-pi/pi-ai/error", () => ({ isCyberPolicyRefusal: () => false }));
useExtensionHarness();

const CLAIM = "omp-repo-43-implementer";
const launchDirectory = temporaryDirectories("older-entries-launch");
const launch = {
  LEGION_CLAIM_FIRST_TURN_BOUND_MS: "3600000",
  LEGION_DAEMON_URL: "http://daemon.test",
  LEGION_ISSUE: "REPO-43",
  LEGION_PROJECT: "omp",
  LEGION_ROLE: "implementer",
  LEGION_TREE: "REPO-42",
  LEGION_WORKSPACE_RECREATED: "true",
  OTEL_RESOURCE_ATTRIBUTES: "legion.arms=memory%3Amemory",
};
restoreEnvironment([
  ...Object.keys(launch),
  "LEGION_BOOT_TOKEN_FILE",
  "LEGION_STATE_DIR",
  "LEGION_WORKSPACE",
]);

type EventName = keyof PiEventContract;
type Handler = (event: unknown, context: SessionContext) => Promise<unknown> | unknown;

const user = (text: string) => ({ role: "user", content: [{ type: "text", text }], timestamp: 1 });
const assistant = (text: string) => ({
  role: "assistant",
  content: [{ type: "text", text }],
  provider: "anthropic",
  model: "claude-opus-5-5",
  stopReason: "stop",
  timestamp: 2,
});

/** A transcript whose newest compaction keeps the entries from the second turn on. */
function transcript(sessionID: string): { readonly entries: HostEntry[]; readonly cut: string } {
  const rows: HostEntry[] = [
    { type: "message", message: user("The first task.") },
    { type: "message", message: assistant("Done.") },
    { type: "custom", customType: "envoy-role-claim", data: { role: CLAIM } },
    { type: "message", message: user("The second task.") },
    { type: "message", message: assistant("Working on it.") },
  ];
  const entries: HostEntry[] = rows.map((row, index) => ({
    id: `${sessionID}-${index}`,
    parentId: index === 0 ? null : `${sessionID}-${index - 1}`,
    timestamp: new Date(1_790_000_000_000 + index * 60_000).toISOString(),
    ...row,
  }));
  const cut = `${sessionID}-3`;
  entries.push({
    id: `${sessionID}-5`,
    parentId: `${sessionID}-4`,
    timestamp: new Date(1_790_000_300_000).toISOString(),
    type: "compaction",
    summary: "The first task is done.",
    firstKeptEntryId: cut,
    tokensBefore: 150_000,
  });
  return { entries, cut };
}

async function legionLaunch(): Promise<void> {
  const directory = launchDirectory();
  const bootToken = path.join(directory, "boot-token");
  await writeFile(bootToken, `${fixtureSecret("boot")}\n`, { mode: 0o600 });
  Object.assign(process.env, launch, {
    LEGION_BOOT_TOKEN_FILE: bootToken,
    LEGION_STATE_DIR: launchDirectory(),
    LEGION_WORKSPACE: directory,
  });
}

const NO_OPEN_ASKS = {
  session_id: "",
  as_of: "2026-12-01T00:00:00Z",
  opened_since: false,
  count: 0,
  waiting_on_human: 0,
  waiting_on_agent: 0,
  asks: [],
};

function daemonAnswer(route: string): Response {
  switch (route) {
    case "/legion/v1/claims/register":
      return response({
        claimToken: CLAIM,
        tree: launch.LEGION_TREE,
        issue: launch.LEGION_ISSUE,
        role: launch.LEGION_ROLE,
        generation: 2,
        secret: fixtureSecret("reg"),
        promptAgents: [],
      });
    case "/legion/v1/claims/turn-outcome":
      return response({ refusedRun: 0, failed: false });
    case "/legion/v1/claims/owed":
      return response({ owes: false, work: "" });
    case "/legion/v1/grants":
      return response({ grantId: "grant", expiresAt: "2099-01-01T00:00:00Z" });
    default:
      return new Response(null, { status: 204 });
  }
}

interface LoadedPlugins {
  readonly host: CompactedSessionHost;
  readonly failures: readonly string[];
  readonly emit: (event: EventName, payload?: Record<string, unknown>) => Promise<void>;
  readonly runTimers: () => Promise<void>;
  readonly append: (entry: HostEntry) => void;
  readonly compact: () => void;
  readonly move: (sessionID: string) => void;
  readonly sessionID: () => string;
  readonly undriven: () => readonly EventName[];
}

/** Both plugins as Oh My Pi loads them, or pi-envoy alone, on a host that keeps every handler of an event. */
async function load(role: boolean): Promise<LoadedPlugins> {
  const host = new CompactedSessionHost(EXCEPTIONS);
  const handlers = new Map<EventName, Handler[]>();
  const fixture = createPi();
  const open = (sessionID: string) => {
    const { entries, cut } = transcript(sessionID);
    return host.resume(sessionID, entries, cut);
  };
  let current = open("ses_resumed");
  const activeTools: string[] = [];
  const pi = {
    ...fixture.pi,
    ...host.registration,
    on: (event: EventName, handler: Handler) => {
      handlers.set(event, [...(handlers.get(event) ?? []), handler]);
    },
    appendEntry: (customType: string, data: unknown) =>
      current.append({ type: "custom", customType, data }),
    setSessionName: async () => undefined,
    getActiveTools: () => activeTools,
    setActiveTools: async (names: string[]) => {
      activeTools.splice(0, activeTools.length, ...names);
    },
  } as unknown as PiApi;
  const { default: envoyExtension }: EnvoyModule = await import(`./envoy.ts?older-entries-${role}`);
  await envoyExtension(pi);
  if (role) (await import("../../pi-legion/extensions/legion")).default(pi);

  const timers: (() => void)[] = [];
  const context = (): SessionContext => ({
    ...(sessionContext(current.sessionManager.getSessionId()) as unknown as SessionContext),
    cwd: process.env.LEGION_WORKSPACE ?? "/tmp",
    mode: role ? "rpc" : "tui",
    hasUI: true,
    sessionManager: current.sessionManager,
    isIdle: () => true,
    hasPendingMessages: () => false,
    setInterval: (callback) => timers.push(callback),
  });
  const driven = new Set<EventName>();
  const failures: string[] = [];
  const emit = async (event: EventName, payload: Record<string, unknown> = {}): Promise<void> => {
    driven.add(event);
    host.hook = event;
    for (const handler of handlers.get(event) ?? []) {
      try {
        await handler({ type: event, ...payload }, context());
      } catch (error) {
        failures.push(`${event}: ${String(error)}`);
      }
      await settle();
    }
  };
  return {
    host,
    failures,
    emit,
    runTimers: async () => {
      host.hook = "a timer";
      for (const timer of timers) timer();
      await settle();
    },
    append: (entry) => current.append(entry),
    compact: () =>
      current.append({
        type: "compaction",
        summary: "The turns so far.",
        firstKeptEntryId: current.sessionManager.getLeafId?.(),
        tokensBefore: 150_000,
      }),
    move: (sessionID) => {
      current = open(sessionID);
    },
    sessionID: () => current.sessionManager.getSessionId(),
    undriven: () => [...handlers.keys()].filter((event) => !driven.has(event)),
  };
}

async function turn({ emit, append }: LoadedPlugins, prompt: string): Promise<void> {
  const asked = user(prompt);
  const answered = assistant("The turn's answer.");
  const call = { toolName: "read", toolCallId: "call-1" };
  await emit("input", { text: prompt, source: "interactive" });
  await emit("input", { text: prompt, source: "extension" });
  await emit("before_agent_start", { reason: "prompt", prompt, systemPrompt: ["Instructions."] });
  await emit("agent_start");
  await emit("turn_start");
  await emit("message_start", { message: asked });
  append({ type: "message", message: asked });
  await emit("message_end", { message: asked });
  await emit("context", { messages: [asked] });
  await emit("before_provider_request", { payload: { messages: [asked] } });
  await emit("retry_fallback_applied", { from: "a/b", to: "a/c", role: "default" });
  await emit("message_start", { message: answered });
  await emit("message_update", { message: answered });
  await emit("assistant_message", { message: answered });
  append({ type: "message", message: answered });
  await emit("message_end", { message: answered });
  await emit("tool_call", { ...call, input: {} });
  await emit("tool_execution_start", { ...call, args: {} });
  await emit("tool_execution_end", call);
  await emit("tool_result", { ...call, input: {}, details: {}, isError: false });
  await emit("turn_end", { message: answered });
  await emit("session_stop", {
    last_assistant_message: answered,
    signal: new AbortController().signal,
  });
  await emit("agent_end", { messages: [asked, answered], willContinue: false });
}

// No viewer of the live view arrives here: its arrival loads the whole transcript by design.
for (const { name, role } of [
  { name: "pi-envoy in a person's session (tui)", role: false },
  { name: "pi-envoy and pi-legion in a role's session (rpc)", role: true },
]) {
  test(
    `${name}: no hook reads an entry before the newest compaction of a resumed session`,
    inRow(async () => {
      if (role) await legionLaunch();
      process.env.DISPATCH_URL = "http://dispatch.test";
      process.env.DISPATCH_TOKEN = fixtureSecret("dsp");
      const errors = spyOn(console, "error").mockImplementation(() => undefined);
      const plugins = await load(role);
      const { compact, emit, host, failures, move, runTimers, sessionID, undriven } = plugins;
      globalThis.fetch = standInFetch(async (input, init) => {
        const { pathname } = new URL(input.toString());
        if (pathname.startsWith("/legion/")) return daemonAnswer(pathname);
        if (pathname === "/api/v1/asks/open") return response(NO_OPEN_ASKS);
        if (pathname === "/v1/roles/set") return claimGranted(sessionID(), CLAIM);
        if (pathname.startsWith("/v1/roles/")) {
          return response({ role: CLAIM, holder: sessionID(), last_seen: 1 });
        }
        return responseWithRegistration(input, init, {});
      });
      const shutdown = rowShutdown(() => emit("session_shutdown"));

      await emit("session_start");
      await emit("resources_discover", { reason: "startup" });
      await turn(plugins, "The next task.");
      await runTimers();
      compact();
      await emit("session_compact");
      await emit("auto_compaction_end");
      await emit("session_before_branch");
      await emit("session_branch");
      await emit("session_tree");
      await emit("session_before_switch", { reason: "resume" });
      move("ses_resumed_next");
      await emit("session_switch", { reason: "resume" });
      await turn(plugins, "A task after the switch.");
      await shutdown();
      errors.mockRestore();

      for (const exception of host.usedExceptions) usedExceptions.add(exception);
      expect(host.olderReads, EXCEPTION_RULE).toEqual([]);
      expect(failures).toEqual([]);
      expect(undriven(), "drive each new hook in this test too").toEqual([]);
    })
  );
}

test("each exception names a function that still reads older entries", () => {
  const ended = EXCEPTIONS.filter((exception) => !usedExceptions.has(exception));
  expect(ended, "remove each exception that has ended").toEqual([]);
});

test("an exception covers its function's load and reads, and no other function's, not even of one it calls", async () => {
  const exception = {
    file: "packages/pi-envoy/extensions/older-entries.test.ts",
    reader: "excepted",
    why: "a test",
    until: "the test ends",
  };
  const host = new CompactedSessionHost([
    exception,
    { ...exception, reader: "caller" },
    { ...exception, reader: "ended" },
  ]);
  const { entries, cut } = transcript("ses_exceptions");
  const { sessionManager } = host.resume("ses_exceptions", entries, cut);
  async function excepted(): Promise<number> {
    await sessionManager.loadHistory?.("the records");
    const { length } = sessionManager.getEntries();
    return length;
  }
  async function another(): Promise<void> {
    await sessionManager.loadHistory?.("the records");
  }
  async function caller(): Promise<void> {
    await another();
  }

  expect(await excepted()).toBe(entries.length);
  expect(host.olderReads).toEqual([]);
  expect([...host.usedExceptions]).toEqual([exception]);
  host.hook = "before_agent_start";
  sessionManager.getEntries();
  await caller();
  expect(host.olderReads).toEqual([
    expect.stringContaining("before_agent_start: getEntries() after a load"),
    expect.stringContaining('before_agent_start: loadHistory("the records") at another'),
  ]);
});
