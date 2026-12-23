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
// Evaluate the entry after Bun installs the host-only module double.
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
  "LEGION_SLACK_CHANNELS",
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
    setLegionBootstrapExitForTests((code) => process.exit(code));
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
  process.env.LEGION_SLACK_CHANNELS = "";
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
  const requestOutputs: unknown[][] = [];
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
    type Hook = (
      event: unknown,
      context: SessionContext
    ) => { messages?: unknown[] } | undefined | Promise<{ messages?: unknown[] } | undefined>;
    const hooks = new Map<string, Hook>();
    legion({
      zod: z,
      on: (name: string, hook: Hook) => hooks.set(name, hook),
      registerCommand: () => undefined,
      registerTool: () => undefined,
      getActiveTools: () => ["legion"],
      setSessionName: () => undefined,
      appendEntry: (name: string) => appended.push(name),
    } as unknown as PiApi);
    return hooks;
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
    setTimeout: () => undefined,
    setInterval: () => undefined,
  } as unknown as SessionContext;
  const live = { sessionManager: context.sessionManager, isCompacting: false };
  roster.splice(0, roster.length, { id: "main", kind: "main", session: live, sessionFile: null });
  let hooks = bind();
  const run = async (name: string, event: unknown = {}) => {
    const hook = hooks.get(name);
    if (hook === undefined) throw new Error(`Missing host hook: ${name}`);
    return hook(event, context);
  };
  const request = async () => {
    const messages = [message];
    requestOutputs.push((await run("context", { messages }))?.messages ?? messages);
  };

  await run("session_start");
  await request();
  await run("session_shutdown");
  hooks = bind();
  await run("session_start");
  await request();
  session = "ses_no_reread_new";
  branch = [branchMessage];
  await run("session_switch");
  await request();
  live.isCompacting = true;
  await request();
  live.isCompacting = false;
  branch = [compaction, branchMessage];
  await request();
  await run("session_shutdown");

  expect(claims).toEqual(["ses_no_reread", "ses_no_reread", "ses_no_reread_new"]);
  expect({ requestOutputs, dispatchReads, appended }).toEqual({
    requestOutputs: [[message], [message], [message], [message], [message]],
    dispatchReads: [],
    appended: [],
  });
});
