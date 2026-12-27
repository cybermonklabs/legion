import { mkdirSync } from "node:fs";
import { daemonContract } from "../../packages/contracts/src/daemon-contract";
import manifest from "../../packages/pi-legion/package.json";
import { createLegionDaemonClient } from "../../packages/pi-shared/src/daemon-client";
import {
  findPushedBranchHead,
  paneHandoffReport,
  type StepCopy,
} from "../../packages/pi-shared/src/handoff-record";
import {
  type ClaimCapability,
  executePhaseOp,
  mintClaimGrant,
  pluginBuildOf,
} from "../../packages/pi-shared/src/legion-phase-ops";

type Client = ReturnType<typeof createLegionDaemonClient>;

interface Request {
  readonly daemon: string;
  readonly claim: ClaimCapability;
  readonly call: string;
  readonly args: Record<string, unknown>;
  readonly report?: Record<string, unknown>;
  readonly state?: string;
}

export interface HostRuntime {
  readonly client: Client;
  readonly claim: ClaimCapability;
  readonly stateDirectory: () => string;
  readonly told: unknown[];
}

export interface Hosts {
  readonly tool: (
    runtime: HostRuntime,
    host: string,
    input: Record<string, unknown>
  ) => Promise<unknown>;
  readonly news: (runtime: HostRuntime, host: string, deliveryKey?: string) => Promise<void>;
}

export const handoffReport = paneHandoffReport(process.env);

export const branchHead = (step: StepCopy) => findPushedBranchHead({ env: process.env, step });

function readRequest(): Request {
  const raw = process.env.OWNER_STEPS_CLIENT_REQUEST;
  if (raw === undefined || raw === "") {
    console.error("owner-steps-client: OWNER_STEPS_CLIENT_REQUEST is unset");
    process.exit(2);
  }
  return JSON.parse(raw) as Request;
}

function refusalOf(message: string): { status: number | null; code: string | null } {
  const named = /failed with (\d{3})(?: ([A-Z][A-Z0-9_]*))?:/.exec(message);
  return named === null
    ? { status: null, code: null }
    : { status: Number(named[1]), code: named[2] ?? null };
}

export async function answerRequest(hosts?: Hosts): Promise<void> {
  const request = readRequest();
  const { args, claim } = request;
  const reader = { claimToken: String(claim.claimToken), secret: String(claim.secret) };
  const contracts = new Set<string>();
  const presenting: typeof fetch = Object.assign(
    (input: RequestInfo | URL, init?: RequestInit) => {
      const path = new URL(input instanceof Request ? input.url : String(input)).pathname;
      const headers = new Headers(init?.headers);
      contracts.add(headers.get("Legion-Plugin-Contract") ?? "none");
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
    pluginContract: daemonContract(manifest, import.meta.dir),
    fetch: presenting,
  });
  const told: unknown[] = [];
  const runtime: HostRuntime = {
    client,
    claim,
    told,
    stateDirectory: () => {
      if (request.state === undefined || request.state === "") {
        throw new Error(`owner-steps-client: ${request.call} needs the request's state directory`);
      }
      mkdirSync(request.state, { recursive: true });
      return request.state;
    },
  };
  const ofHost = (): Hosts => {
    if (hosts === undefined) {
      throw new Error(`owner-steps-client: this client runs no host for ${request.call}`);
    }
    return hosts;
  };

  async function call(): Promise<unknown> {
    switch (request.call) {
      case "register_plan":
        return client.planRegister({
          grantId: await mintClaimGrant(client, claim),
          issue: args.issue,
          artifactId: args.artifactId,
          version: args.version,
        } as Parameters<Client["planRegister"]>[0]);
      case "stop_task":
        return client.taskStop({
          grantId: await mintClaimGrant(client, claim),
          issue: args.issue,
          task: args.task,
        } as Parameters<Client["taskStop"]>[0]);
      case "handoff_complete":
        return executePhaseOp(
          {
            daemon: client,
            claim,
            build: pluginBuildOf(manifest, import.meta.dir),
            env: process.env,
            handoffReport,
            branchHead,
          },
          { op: "handoff_complete", ...args }
        );
      case "complete":
        return client.handoffComplete({
          grantId: await mintClaimGrant(client, claim),
          summary: args.summary,
          verdict: args.verdict ?? "",
          ...(request.report ?? {}),
        } as Parameters<Client["handoffComplete"]>[0]);
      case "register": {
        const registration = await client.register(
          args as unknown as Parameters<Client["register"]>[0]
        );
        return { role: registration.role, generation: registration.generation };
      }
      case "state": {
        const state = await client.state(reader);
        const issue = String(args.issue);
        return {
          issue: state.issues[issue],
          held: (state.admission?.held ?? []).filter((row) => row.issue === issue),
          settings: (state.settings?.projects as Record<string, unknown> | undefined)?.[
            String(args.project)
          ],
        };
      }
      case "tool":
        return ofHost().tool(runtime, String(args.host), args.input as Record<string, unknown>);
      case "news":
        await ofHost().news(
          runtime,
          String(args.host),
          typeof args.deliveryKey === "string" ? args.deliveryKey : undefined
        );
        return null;
      default:
        throw new Error(`owner-steps-client: no call ${request.call}`);
    }
  }

  const spoken = () => ({ methods: Object.keys(client).sort(), contracts: [...contracts], told });
  try {
    const answer = await call();
    console.log(JSON.stringify({ ok: true, answer: answer ?? null, ...spoken() }));
  } catch (error) {
    const e = error as { name?: string; status?: number; code?: string; message?: string };
    const message = e?.message ?? String(error);
    const named = refusalOf(message);
    console.log(
      JSON.stringify({
        ok: false,
        error: e?.name ?? typeof error,
        status: e?.status ?? named.status,
        code: e?.code ?? named.code,
        message,
        ...spoken(),
      })
    );
  }
}
