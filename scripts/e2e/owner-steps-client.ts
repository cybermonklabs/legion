import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { z } from "zod";
import type { StepCopy } from "../../packages/pi-shared/src/handoff-record";

interface Request {
  readonly daemon: string;
  readonly claim: Record<string, unknown>;
  readonly call: string;
  readonly args: Record<string, unknown>;
  readonly report?: Record<string, unknown>;
  readonly state?: string;
}

const raw = process.env.OWNER_STEPS_CLIENT_REQUEST;
if (raw === undefined || raw === "") {
  console.error("owner-steps-client: OWNER_STEPS_CLIENT_REQUEST is unset");
  process.exit(2);
}
const request = JSON.parse(raw) as Request;
const root = resolve(process.env.OWNER_STEPS_CLIENT_ROOT || resolve(import.meta.dir, "../.."));
const { daemonContract } = await import(resolve(root, "packages/contracts/src/daemon-contract.ts"));
const clientModule = await import(resolve(root, "packages/pi-shared/src/daemon-client.ts"));
const phaseOps = await import(resolve(root, "packages/pi-shared/src/legion-phase-ops.ts"));
const handoffModule = await import(resolve(root, "packages/pi-shared/src/handoff-record.ts"));
const manifest = await import(resolve(root, "packages/pi-legion/package.json"), {
  with: { type: "json" },
});
const claim = request.claim;
const args = request.args;
const reader = {
  claimToken: String(args.readClaimToken ?? claim.claimToken),
  secret: String(args.readSecret ?? claim.secret),
};
let contract = 0;
const paths: string[] = [];
const observing: typeof fetch = Object.assign(
  (input: RequestInfo | URL, init?: RequestInit) => {
    const path = new URL(input instanceof Request ? input.url : String(input)).pathname;
    const headers = new Headers(init?.headers);
    const stateRead =
      path === "/legion/v1/state" || /^\/legion\/v1\/issues\/[^/]+\/record$/.test(path);
    contract = Number(headers.get("Legion-Plugin-Contract"));
    paths.push(path);
    if (stateRead) {
      if (
        reader.claimToken === "" ||
        reader.secret === "" ||
        headers.get("Legion-Claim") !== reader.claimToken ||
        headers.get("Authorization") !== `Bearer ${reader.secret}`
      ) {
        throw new Error("the daemon client did not send both expected state read headers");
      }
      if (args.bare === true) {
        headers.delete("Authorization");
        headers.delete("Legion-Claim");
      }
    }
    return fetch(input, { ...init, headers });
  },
  { preconnect: fetch.preconnect }
);
const client = clientModule.createLegionDaemonClient(request.daemon, {
  pluginContract: daemonContract(manifest.default, resolve(root, "packages/pi-legion")),
  fetch: observing,
});
const methods = Object.keys(client).sort();
const told: unknown[] = [];

const log = {
  debug: () => undefined,
  warn: (message: string, context?: Record<string, unknown>) =>
    console.error(
      `owner-steps-client: ${message}${context === undefined ? "" : ` ${JSON.stringify(context)}`}`
    ),
};

function stateDirectory(): string {
  if (request.state === undefined || request.state === "") {
    throw new Error(`owner-steps-client: ${request.call} needs the request's state directory`);
  }
  mkdirSync(request.state, { recursive: true });
  return request.state;
}

async function reportNews(input: unknown, signal: AbortSignal): Promise<unknown> {
  const answer = await client.waitNews(input, { signal });
  told.push(answer);
  return answer;
}

async function hostReminder(host: string): Promise<{
  readonly waitDeclared: (id: string) => void;
  readonly news: (deliveryKey?: string) => Promise<void>;
}> {
  const dir = stateDirectory();
  const readOwed = (input: unknown, signal: AbortSignal) => client.owed(input, { signal });
  if (host === "omp") {
    const { createPhaseReminder } = await import(
      resolve(root, "packages/pi-shared/src/phase-reminder.ts")
    );
    const { phaseStallEntryFrom } = await import(
      resolve(root, "packages/pi-shared/src/phase-stall.ts")
    );
    const { DEFAULT_STALL_LIMITS } = await import(
      resolve(root, "packages/pi-shared/src/stall-limits.ts")
    );
    const entryFile = join(dir, "legion-phase-stall-entry.json");
    const reminder = createPhaseReminder({
      sendReminder: () => undefined,
      armTimer: () => undefined,
      saveEntry: (entry: unknown) => writeFileSync(entryFile, JSON.stringify(entry)),
      claim: () => claim,
      readOwed,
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
    const { createPhaseHookEndpoint, phaseStallFile } = await import(
      resolve(root, "packages/claude-envoy/src/legion-phase-hook.ts")
    );
    return createPhaseHookEndpoint({
      stateFile: phaseStallFile(dir, String(claim.sessionID)),
      claim: () => claim,
      booted: new Promise<void>(() => undefined),
      firstTurnStarted: () => undefined,
      sessionStateDirectory: () => dir,
      readOwed,
      reportNews,
      reportActivity: async () => undefined,
      inbox: async () => undefined,
      publish: undefined,
      env: process.env,
      log,
    });
  }
  throw new Error(`owner-steps-client: no host ${host}`);
}

async function hostTool(host: string, input: unknown): Promise<unknown> {
  const reminder = await hostReminder(host);
  const handoffReport = handoffModule.paneHandoffReport(process.env);
  const branchHead = (step: StepCopy) =>
    handoffModule.findPushedBranchHead({ env: process.env, step });
  if (host === "omp") {
    const { createLegionTool } = await import(resolve(root, "packages/pi-legion/src/tools.ts"));
    const tool = createLegionTool({
      pi: { zod: z },
      daemon: () => client,
      session: () => ({
        kind: claim.role === "architect" ? "architect" : "phase-worker",
        ...claim,
      }),
      controllerGrant: async () => {
        throw new Error("owner-steps-client: no controller grant");
      },
      onUpdateAnswered: () => undefined,
      onWaitDeclared: (_context: unknown, id: string) => reminder.waitDeclared(id),
      env: process.env,
      handoffReport,
      branchHead,
      dispatch: async () => undefined,
    });
    const result = await tool.execute("owner-steps-client", input, undefined, undefined, {});
    if (result.isError === true) throw new Error(result.content[0]?.text ?? "");
    return result.details;
  }
  const { answerLegionTool } = await import(
    resolve(root, "packages/claude-envoy/src/legion-tool.ts")
  );
  return answerLegionTool(
    { daemon: client, claim: () => claim, env: process.env, handoffReport, branchHead },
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
        grantId: await phaseOps.mintClaimGrant(client, claim),
        issue: args.issue,
        artifactId: args.artifactId,
        version: args.version,
      });
    case "rerun_child":
      return client.childRerun({
        grantId: await phaseOps.mintClaimGrant(client, claim),
        issue: args.issue,
      });
    case "stop_task":
      return client.taskStop({
        grantId: await phaseOps.mintClaimGrant(client, claim),
        issue: args.issue,
        task: args.task,
      });
    case "handoff_complete":
      return phaseOps.executePhaseOp(
        {
          daemon: client,
          claim,
          build: phaseOps.pluginBuildOf(manifest.default, resolve(root, "packages/pi-legion")),
          env: process.env,
          handoffReport: handoffModule.paneHandoffReport(process.env),
          branchHead: (step: StepCopy) =>
            handoffModule.findPushedBranchHead({ env: process.env, step }),
        },
        { op: "handoff_complete", ...args }
      );
    case "complete":
      return client.handoffComplete({
        grantId: args.grantId ?? (await phaseOps.mintClaimGrant(client, claim)),
        summary: args.summary,
        verdict: args.verdict ?? "",
        ...(request.report ?? {}),
      });
    case "register": {
      const registration = await client.register(args);
      return { role: registration.role, generation: registration.generation };
    }
    case "record":
      return client.record(String(args.issue), { reader });
    case "state": {
      const state = await client.state(reader);
      if (args.project === undefined) return state.issues[String(args.issue)];
      const issue = String(args.issue);
      const held = (state.admission?.held ?? []).filter(
        (row: { issue?: string }) => row.issue === issue
      );
      return {
        issue: state.issues[issue],
        held,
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
      throw new Error(`owner-steps-client: no call ${request.call}`);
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
  console.log(JSON.stringify({ ok: true, answer: answer ?? null, methods, told, contract, paths }));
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
      contract,
      paths,
      message,
      methods,
      told,
    })
  );
}
