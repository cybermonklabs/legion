import { expect, mock, onTestFinished, test } from "bun:test";
import path from "node:path";
import {
  publishEnvoyPluginInterface,
  resetEnvoyPluginInterfaceForTests,
} from "@legion/pi-shared/interface";
import type { PiApi, SessionContext } from "@legion/pi-shared/pi-types";
import { hostAgentRegistryMock, testAgentRoster } from "@legion/pi-shared/test/host-registry";
import { restoreEnvironment } from "@legion/test-fixtures/environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { logger } from "@oh-my-pi/pi-utils";
import { z } from "zod";

mock.module("@oh-my-pi/pi-coding-agent", () => ({
  copyToClipboard: async () => undefined,
  ...hostAgentRegistryMock,
}));
const { default: legion, setLegionBootstrapExitForTests } = await import("../extensions/legion");

const directories = temporaryDirectories("controller-no-reread");
restoreEnvironment([
  "DISPATCH_STATE_DIR",
  "DISPATCH_TOKEN",
  "DISPATCH_TOKEN_BROKER",
  "DISPATCH_TOKEN_FILE",
  "DISPATCH_URL",
  "ENVOY_CONFIG_FILE",
  "LEGION_BOOT_TOKEN",
  "LEGION_BOOT_TOKEN_FILE",
  "LEGION_CONTROLLER",
  "LEGION_DAEMON_URL",
  "LEGION_PROJECT",
  "LEGION_STATE_DIR",
  "LEGION_TREE",
]);

test("a claimed controller does not read or replay Dispatch records in any model request", async () => {
  const directory = directories();
  const dispatchReads: string[] = [];
  const fetchBefore = globalThis.fetch;
  const roster = testAgentRoster();
  const rosterBefore = roster.slice();
  const failures: string[] = [];
  const stopLog = logger.registerLogSink((entry) => {
    if (entry.level === "error") failures.push(entry.message);
  });
  setLegionBootstrapExitForTests((code) => {
    throw new Error(`Controller bootstrap exited with code ${code}: ${failures.join("\n")}`);
  });
  onTestFinished(() => {
    stopLog();
    setLegionBootstrapExitForTests();
    globalThis.fetch = fetchBefore;
    roster.splice(0, roster.length, ...rosterBefore);
    resetEnvoyPluginInterfaceForTests();
  });
  process.env.DISPATCH_STATE_DIR = directory;
  process.env.DISPATCH_URL = "http://dispatch.test";
  process.env.DISPATCH_TOKEN = fixtureSecret("dispatch");
  delete process.env.DISPATCH_TOKEN_FILE;
  delete process.env.DISPATCH_TOKEN_BROKER;
  process.env.ENVOY_CONFIG_FILE = path.join(directory, "envoy.json");
  process.env.LEGION_CONTROLLER = "1";
  process.env.LEGION_PROJECT = "acme";
  process.env.LEGION_STATE_DIR = directory;
  process.env.LEGION_BOOT_TOKEN = fixtureSecret("boot");
  delete process.env.LEGION_BOOT_TOKEN_FILE;
  delete process.env.LEGION_TREE;
  process.env.LEGION_DAEMON_URL = "http://daemon.test";
  const now = Date.now();
  const closedAt = new Date(now - 30 * 60_000).toISOString();
  const readAt = new Date(now - 40 * 60_000).toISOString();
  globalThis.fetch = (async (input, init) => {
    const url = new URL(input instanceof Request ? input.url : String(input));
    if (url.hostname === "dispatch.test") {
      dispatchReads.push(`${init?.method ?? "GET"} ${url.pathname}${url.search}`);
      if (url.pathname === "/api/v1/issues/ACME-17/asks") {
        return Response.json([
          { id: "ask-17", state: "open", question: "Which tier should ship?" },
        ]);
      }
      if (url.pathname === "/api/v1/issues/ACME-18/messages") {
        return Response.json([
          { message: { body: "Published the release timeline.", created_at: closedAt } },
        ]);
      }
      if (url.pathname === "/api/v1/issues" && url.searchParams.has("closed_since")) {
        return Response.json([
          {
            key: "ACME-18",
            title: "Publish a release timeline",
            status: "done",
            closed_at: closedAt,
            labels: ["person-request"],
          },
        ]);
      }
      if (url.pathname === "/api/v1/issues" && url.searchParams.has("open")) {
        return Response.json([
          {
            key: "ACME-17",
            title: "Choose a release tier",
            status: "todo",
            labels: ["person-request"],
            last_seq: 17,
          },
        ]);
      }
      return Response.json([]);
    }
    switch (url.pathname) {
      case "/healthz":
        return Response.json({ status: "ok", project: "ACME" });
      case "/legion/v1/claims/register":
        return Response.json({
          role: "controller",
          claimToken: "legion-acme-controller",
          secret: fixtureSecret("reg"),
          generation: 1,
        });
      case "/legion/v1/claims/ready":
        return new Response(null, { status: 204 });
      default:
        throw new Error(`Unexpected request to ${url.pathname}`);
    }
  }) as typeof fetch;

  const message = {
    role: "user",
    content: [{ type: "text", text: "Check the priority of ACME-4." }],
    timestamp: 1,
  };
  const earlier = {
    type: "custom",
    customType: "legion-controller-records-reread",
    data: {
      after: "user@1",
      readAt,
      text: "Legion runtime: your job and your open records. Saved copy from the previous process.",
    },
  };
  const branchMessage = { type: "message", id: "turn", parentId: null, message };
  const compaction = {
    type: "compaction",
    id: "compact",
    parentId: "turn",
    firstKeptEntryId: "turn",
  };
  let branch: readonly unknown[] = [branchMessage, earlier];
  let session = "ses_no_reread";
  const claims: string[] = [];
  const appended: string[] = [];
  const sent: unknown[] = [];
  // Every value the plugin hands the host: hook results, appended entries and sent messages.
  const handedToHost: unknown[] = [];
  const requests: unknown[] = [];
  const registered = new Set<string>();
  const fired = new Set<string>();
  type Hook = (event: unknown, context: SessionContext) => unknown;
  // The host keeps every handler, in registration order, as Oh My Pi's runner does.
  let hooks = new Map<string, Hook[]>();
  const bind = () => {
    resetEnvoyPluginInterfaceForTests();
    const iface = publishEnvoyPluginInterface("file:///test/pi-envoy.js");
    if (iface === undefined) throw new Error("No Envoy interface");
    iface.roleClaim.instances.push({
      claim: async (id) => {
        claims.push(id);
      },
      subscribe: async () => undefined,
      sessionID: () => session,
    });
    const bound = new Map<string, Hook[]>();
    const send = async (content: unknown) => {
      sent.push(content);
      handedToHost.push(content);
    };
    legion({
      zod: z,
      on: (name: string, hook: Hook) => {
        registered.add(name);
        bound.set(name, [...(bound.get(name) ?? []), hook]);
      },
      registerCommand: () => undefined,
      registerTool: () => undefined,
      getActiveTools: () => ["legion"],
      setSessionName: () => undefined,
      appendEntry: (name: string, data: unknown) => {
        appended.push(name);
        handedToHost.push(data);
      },
      sendMessage: send,
      sendMessageConfirmed: send,
      sendUserMessage: send,
    } as unknown as PiApi);
    return bound;
  };

  // Session timers run on a fake clock and end with the session, as Oh My Pi's do.
  type Timer = { at: number; every: number | undefined; callback: () => unknown };
  let clock = 0;
  let timers: Timer[] = [];
  const schedule = (callback: () => unknown, ms: number | undefined, repeat: boolean) => {
    const delay = Math.max(1, ms ?? 0);
    const timer = { at: clock + delay, every: repeat ? delay : undefined, callback };
    timers.push(timer);
    return timer;
  };
  const advance = async (ms: number) => {
    const until = clock + ms;
    for (;;) {
      const due = timers.filter((timer) => timer.at <= until).sort((a, b) => a.at - b.at)[0];
      if (due === undefined) break;
      clock = due.at;
      if (due.every === undefined) timers = timers.filter((timer) => timer !== due);
      else due.at += due.every;
      await due.callback();
    }
    clock = until;
  };
  const context = {
    cwd: directory,
    sessionManager: {
      getSessionId: () => session,
      getSessionFile: () => path.join(directory, `${session}.jsonl`),
      ensureOnDisk: async () => undefined,
      getBranch: () => branch,
      getEntries: () => branch,
    },
    ui: { notify: () => undefined },
    setTimeout: (callback: () => unknown, ms?: number) => schedule(callback, ms, false),
    setInterval: (callback: () => unknown, ms?: number) => schedule(callback, ms, true),
    clearTimer: (timer: Timer) => {
      timers = timers.filter((each) => each !== timer);
    },
  } as unknown as SessionContext;
  const live = { sessionManager: context.sessionManager, isCompacting: false };
  roster.splice(0, roster.length, { id: "main", kind: "main", session: live, sessionFile: null });

  // Runs every handler for an event; `step` folds a result into the next handler's input.
  const chain = async <Value>(
    name: string,
    start: Value,
    event: (value: Value) => unknown,
    step: (value: Value, result: unknown) => Value = (value) => value
  ): Promise<Value> => {
    fired.add(name);
    let value = start;
    for (const hook of hooks.get(name) ?? []) {
      const result = await hook(event(value), context);
      if (result === undefined) continue;
      handedToHost.push(result);
      value = step(value, result);
    }
    return value;
  };
  const emit = (name: string, event: Record<string, unknown> = {}) =>
    chain(name, undefined, () => ({ type: name, ...event }));
  const field = (result: unknown, key: string): unknown =>
    typeof result === "object" && result !== null ? Reflect.get(result, key) : undefined;

  const prompt = "Check the priority of ACME-4.";
  const system = ["You are the Legion controller."];
  const assistant = {
    role: "assistant",
    content: [
      { type: "text", text: "Reading the board." },
      { type: "toolCall", id: "call-1", name: "read", arguments: { path: "BOARD.md" } },
    ],
    stopReason: "toolUse",
    timestamp: 2,
  };
  const toolCall = { toolCallId: "call-1", toolName: "read", input: { path: "BOARD.md" } };
  const turn = async () => {
    const text = await chain(
      "input",
      prompt,
      (current) => ({ type: "input", text: current, source: "interactive" }),
      (current, result) => {
        const replaced = field(result, "text");
        return typeof replaced === "string" ? replaced : current;
      }
    );
    const injected: unknown[] = [];
    const systemPrompt = await chain(
      "before_agent_start",
      system,
      (current) => ({
        type: "before_agent_start",
        reason: "prompt",
        prompt: text,
        systemPrompt: current,
      }),
      (current, result) => {
        const added = field(result, "message");
        if (added !== undefined) injected.push(added);
        const replaced = field(result, "systemPrompt");
        return Array.isArray(replaced) ? replaced : current;
      }
    );
    const user = { ...message, content: [{ type: "text", text }] };
    await emit("agent_start");
    await emit("message_start", { message: user });
    await emit("message_end", { message: user });
    const messages = await chain(
      "context",
      [...injected, user],
      (current) => ({ type: "context", messages: current }),
      (current, result) => {
        const replaced = field(result, "messages");
        return Array.isArray(replaced) ? replaced : current;
      }
    );
    requests.push(
      await chain(
        "before_provider_request",
        { system: systemPrompt, messages } as unknown,
        (payload) => ({ type: "before_provider_request", payload }),
        (_payload, result) => result
      )
    );
    await emit("message_start", { message: assistant });
    await emit("assistant_message", { message: assistant });
    await emit("message_end", { message: assistant });
    await emit("tool_call", toolCall);
    await emit("tool_execution_start", { ...toolCall, args: toolCall.input });
    const toolResult = { content: [{ type: "text", text: "Board read." }], isError: false };
    await emit("tool_execution_end", { ...toolCall, result: toolResult, isError: false });
    await emit("tool_result", { ...toolCall, ...toolResult });
    await emit("turn_end", { message: assistant, toolResults: [] });
    await emit("session_stop", {
      signal: new AbortController().signal,
      last_assistant_message: assistant,
    });
    await emit("agent_end", { messages: [user, assistant], willContinue: false });
    await advance(2 * 60 * 60_000);
  };
  const load = async () => {
    hooks = bind();
    await emit("resources_discover", { cwd: directory, reason: "startup" });
    await emit("session_start");
  };
  const shutdown = async () => {
    await emit("session_shutdown");
    timers = [];
  };

  await load();
  await turn();
  await shutdown();
  await load();
  await turn();
  session = "ses_no_reread_new";
  branch = [branchMessage];
  await emit("session_switch", { reason: "resume" });
  await turn();
  await emit("session_branch");
  await turn();
  await emit("session_tree");
  await turn();
  live.isCompacting = true;
  await turn();
  live.isCompacting = false;
  branch = [compaction, branchMessage];
  await turn();
  await shutdown();

  const records = [
    "ACME-17",
    "ACME-18",
    "Which tier should ship?",
    "Choose a release tier",
    "Publish a release timeline",
    "Published the release timeline",
    "Saved copy from the previous process",
  ];
  const request = { system, messages: [message] };
  expect(claims).toEqual(["ses_no_reread", "ses_no_reread", "ses_no_reread_new"]);
  expect({
    unfired: [...registered].filter((name) => !fired.has(name)),
    requests,
    dispatchReads,
    appended,
    sent,
    recordsHandedToHost: handedToHost
      .map((value) => JSON.stringify(value) ?? "")
      .filter((text) => records.some((record) => text.includes(record))),
  }).toEqual({
    unfired: [],
    requests: [request, request, request, request, request, request, request],
    dispatchReads: [],
    appended: [],
    sent: [],
    recordsHandedToHost: [],
  });
  expect(clock).toBe(7 * 2 * 60 * 60_000);
});
