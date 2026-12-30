// Drives this checkout's Legion client for TestOwnerStepsClientLive
// (packages/daemon/internal/daemon/owner_steps_client_live_test.go), which
// scripts/e2e/owner-steps-client.sh runs. The test passes one call in
// OWNER_STEPS_CLIENT_REQUEST, and the driver prints one JSON line with the
// client's answer or its refusal. It has no task stop: an owner cancels a
// task by registering a plan version with a `cancellations` entry. The pinned
// historical client runs its own driver from its own tree instead of this one.
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { z } from "zod";
import {
  createPhaseHookEndpoint,
  phaseStallFile,
} from "../../packages/claude-envoy/src/legion-phase-hook";
import { answerLegionTool } from "../../packages/claude-envoy/src/legion-tool";
import { daemonContract } from "../../packages/contracts/src/daemon-contract";
import { DispatchClient } from "../../packages/envoy-client/src/dispatch-http";
import {
  DPOP_KEY_FILE_VAR,
  fileTokenCredential,
  TOKEN_FILE_VAR,
} from "../../packages/envoy-client/src/file-token-credential";
import manifest from "../../packages/pi-legion/package.json" with { type: "json" };
import { createLegionTool } from "../../packages/pi-legion/src/tools";
import { createLegionDaemonClient } from "../../packages/pi-shared/src/daemon-client";
import {
  findPushedBranchHead,
  paneHandoffReport,
  type StepCopy,
} from "../../packages/pi-shared/src/handoff-record";
import {
  executePhaseOp,
  mintClaimGrant,
  pluginBuildOf,
} from "../../packages/pi-shared/src/legion-phase-ops";
import { createPhaseReminder } from "../../packages/pi-shared/src/phase-reminder";
import { phaseStallEntryFrom } from "../../packages/pi-shared/src/phase-stall";
import { DEFAULT_STALL_LIMITS } from "../../packages/pi-shared/src/stall-limits";

// biome-ignore lint/suspicious/noExplicitAny: the test hands the client untyped JSON, as a model does.
type Loose = any;

interface Request {
  readonly daemon: string;
  readonly claim: Loose;
  readonly call: string;
  readonly args: Loose;
  readonly state?: string;
}

const raw = process.env.OWNER_STEPS_CLIENT_REQUEST;
if (raw === undefined || raw === "") {
  console.error("owner-client: OWNER_STEPS_CLIENT_REQUEST is unset");
  process.exit(2);
}
const request = JSON.parse(raw) as Request;
const pluginDir = resolve(import.meta.dir, "../../packages/pi-legion");
const claim = request.claim;
const args = request.args;
const reader = { claimToken: String(claim.claimToken), secret: String(claim.secret) };
const presenting: typeof fetch = Object.assign(
  (input: RequestInfo | URL, init?: RequestInit) => {
    const path = new URL(input instanceof Request ? input.url : String(input)).pathname;
    const headers = new Headers(init?.headers);
    const stateRead =
      path === "/legion/v1/state" || /^\/legion\/v1\/issues\/[^/]+\/record$/.test(path);
    if (stateRead && args.bare !== true && !headers.has("Authorization")) {
      headers.set("Authorization", `Bearer ${reader.secret}`);
      headers.set("Legion-Claim", reader.claimToken);
    }
    return fetch(input, { ...init, headers });
  },
  { preconnect: fetch.preconnect }
);
const client = createLegionDaemonClient(request.daemon, {
  pluginContract: daemonContract(manifest, pluginDir),
  fetch: presenting,
});
const methods = Object.keys(client).sort();
const told: unknown[] = [];

const log = {
  debug: () => undefined,
  warn: (message: string, context?: Record<string, unknown>) =>
    console.error(
      `owner-client: ${message}${context === undefined ? "" : ` ${JSON.stringify(context)}`}`
    ),
};

// The session's own Dispatch credential: the DPoP token and key the test
// minted for this claim's session, as a pane's broker hands them over.
async function dispatch(): Promise<DispatchClient | undefined> {
  const url = process.env.DISPATCH_URL;
  const tokenFile = process.env[TOKEN_FILE_VAR];
  const keyFile = process.env[DPOP_KEY_FILE_VAR];
  if (url === undefined || tokenFile === undefined || keyFile === undefined) return undefined;
  return new DispatchClient(url, fileTokenCredential({ tokenFile, keyFile }, url));
}

function stateDirectory(): string {
  if (request.state === undefined || request.state === "") {
    throw new Error(`owner-client: ${request.call} needs the request's state directory`);
  }
  mkdirSync(request.state, { recursive: true });
  return request.state;
}

async function reportNews(input: Loose, signal: AbortSignal): Promise<Loose> {
  const answer = await client.waitNews(input, { signal });
  told.push(answer);
  return answer;
}

async function hostReminder(host: string): Promise<{
  readonly waitDeclared: (id: string) => void;
  readonly news: (deliveryKey?: string) => Promise<void>;
}> {
  const dir = stateDirectory();
  const readOwed = (input: Loose, signal: AbortSignal) => client.owed(input, { signal });
  const readTask = (input: Loose, signal: AbortSignal) => client.task(input, { signal });
  if (host === "omp") {
    const entryFile = join(dir, "legion-phase-stall-entry.json");
    const reminder = createPhaseReminder({
      sendReminder: () => undefined,
      armTimer: () => undefined,
      saveEntry: (entry: Loose) => writeFileSync(entryFile, JSON.stringify(entry)),
      claim: () => claim,
      readOwed,
      readTask,
      reportNews,
      wakeChanged: () => undefined,
      publisher: async () => undefined,
      project: process.env.LEGION_PROJECT,
      limits: DEFAULT_STALL_LIMITS,
      log,
    });
    reminder.restore(
      existsSync(entryFile)
        ? phaseStallEntryFrom(JSON.parse(readFileSync(entryFile, "utf8")))
        : undefined
    );
    return reminder;
  }
  if (host === "claude") {
    return createPhaseHookEndpoint({
      stateFile: phaseStallFile(dir, String(claim.sessionID)),
      claim: () => claim,
      booted: new Promise<void>(() => undefined),
      firstTurnStarted: () => undefined,
      sessionStateDirectory: () => dir,
      readOwed,
      readTask,
      reportNews,
      reportActivity: async () => undefined,
      inbox: async () => undefined,
      publish: undefined,
      env: process.env,
      log,
    });
  }
  throw new Error(`owner-client: no host ${host}`);
}

async function hostTool(host: string, input: unknown): Promise<unknown> {
  const reminder = await hostReminder(host);
  const handoffReport = paneHandoffReport(process.env);
  const branchHead = (step: StepCopy) => findPushedBranchHead({ env: process.env, step });
  if (host === "omp") {
    const tool = createLegionTool({
      pi: { zod: z },
      daemon: () => client,
      session: () => ({
        kind: claim.role === "architect" ? "architect" : "phase-worker",
        ...claim,
      }),
      controllerGrant: async () => {
        throw new Error("owner-client: no controller grant");
      },
      onUpdateAnswered: () => undefined,
      onWaitDeclared: (_context: Loose, id: string) => reminder.waitDeclared(id),
      env: process.env,
      handoffReport,
      branchHead,
      dispatch,
    });
    const result = await tool.execute("owner-client", input, undefined, undefined, {} as Loose);
    if (result.isError === true) throw new Error(result.content[0]?.text ?? "");
    return result.details;
  }
  return answerLegionTool(
    { daemon: client, claim: () => claim, env: process.env, handoffReport, branchHead, dispatch },
    input,
    {
      updateAnswered: () => undefined,
      sessionStateDirectory: stateDirectory,
      warn: (line: string) => console.error(line),
      waitDeclared: (id: string) => reminder.waitDeclared(id),
    }
  );
}

async function call(): Promise<unknown> {
  switch (request.call) {
    case "register_plan":
      return client.planRegister({
        grantId: await mintClaimGrant(client, claim),
        issue: args.issue,
        artifactId: args.artifactId,
        version: args.version,
        ...(args.cancellations === undefined ? {} : { cancellations: args.cancellations }),
      });
    case "handoff_complete":
      return executePhaseOp(
        {
          daemon: client,
          claim,
          build: pluginBuildOf(manifest, pluginDir),
          env: process.env,
          handoffReport: paneHandoffReport(process.env),
          branchHead: (step: StepCopy) => findPushedBranchHead({ env: process.env, step }),
          dispatch,
        },
        { op: "handoff_complete", ...args }
      );
    case "state": {
      const state = await client.state(reader);
      const issue = String(args.issue);
      return {
        issue: state.issues[issue],
        settings: state.settings?.projects?.[String(args.project)],
      };
    }
    case "tool":
      return hostTool(String(args.host), args.input);
    case "news": {
      const reminder = await hostReminder(String(args.host));
      await reminder.news(typeof args.deliveryKey === "string" ? args.deliveryKey : undefined);
      return null;
    }
    default:
      throw new Error(`owner-client: no call ${request.call}`);
  }
}

function refusalOf(message: string): { status: number | null; code: string | null } {
  const named = /failed with (\d{3})(?: ([A-Z][A-Z0-9_]*))?:/.exec(message);
  return named === null
    ? { status: null, code: null }
    : { status: Number(named[1]), code: named[2] ?? null };
}

try {
  const answer = await call();
  console.log(JSON.stringify({ ok: true, answer: answer ?? null, methods, told }));
} catch (error) {
  const e = error as {
    name?: string;
    status?: number;
    code?: string;
    message?: string;
  };
  const message = e?.message ?? String(error);
  const named = refusalOf(message);
  console.log(
    JSON.stringify({
      ok: false,
      error: e?.name ?? typeof error,
      status: e?.status ?? named.status,
      code: e?.code ?? named.code,
      message,
      methods,
      told,
    })
  );
}
