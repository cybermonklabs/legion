/**
 * The plugin's own daemon client, driven against a real daemon: one call of the `legion` tool's
 * client per run, as `packages/pi-legion/src/tools.ts` and `packages/pi-shared/src/legion-phase-ops.ts`
 * make it, or one call of a host's own `legion` tool and phase reminder. The Go driver
 * `TestOwnerStepsClientLive` (`packages/daemon/internal/daemon/owner_steps_client_live_test.go`,
 * run by `scripts/e2e/owner-steps-client.sh`) boots the whole daemon and runs this script once per
 * call:
 *
 *   OWNER_STEPS_CLIENT_REQUEST='<json>' [OWNER_STEPS_CLIENT_ROOT=<checkout>] bun scripts/e2e/owner-steps-client.ts
 *
 * OWNER_STEPS_CLIENT_ROOT names the checkout whose `packages/pi-shared` the client is imported
 * from: this checkout by default, or a tree of an earlier daemon API contract (a plugin of the
 * release before), with its own `bun install`, so its `@legion/contracts` schemas read the answers.
 *
 * The request: `{ daemon, claim, call, args, report?, state? }`. `daemon` is the daemon's base URL;
 * `claim` the `ClaimCapability` of the session that calls (session id, secret, tree, issue, role,
 * claim token, generation). `call` is one of:
 *   - `register_plan` (args `issue`, `artifactId`, `version`): `client.planRegister` with a grant
 *     minted by `mintClaimGrant`, as tools.ts's `register_plan` posts it;
 *   - `stop_task` (args `issue`, `task`): `client.taskStop`, as tools.ts's `stop_task`;
 *   - `handoff_complete` (args as the tool's: `summary`, `verdict`, `return_to`, `report`): the
 *     phase op itself (`executePhaseOp`), with the pane's own reporter (`paneHandoffReport`), which
 *     sends the report with the head it names as the commit;
 *   - `complete` (args `summary`, `verdict`): `client.handoffComplete` with a fresh grant and
 *     `report`'s fields, for a client whose phase op cannot run (one whose state read refuses);
 *   - `state` (args `issue`, `project`, and `bare` to send the request as the client makes it):
 *     `client.state(...)`, answering that issue's record, its `admission.held` rows and the
 *     project's settings. The claim's token and secret are the credential the daemon requires of
 *     a state read (daemon API contract entry 20261130025255). This checkout's client presents
 *     them itself; a client of a tree before that entry presents none, so the driver lays them on
 *     its state read (`presenting`) unless `bare` is set, and the older tree's schemas still read
 *     what this daemon serves its contract;
 *   - `register` (args as `RegisterInput`: `bootToken`, `sessionId`, `ompSessionFile`, `agentId`,
 *     `pluginContract`): `client.register`, the pane's own registration, answering the claim's
 *     role and generation (never its secret);
 *   - `tool` (args `host`, `input`): the host's own `legion` tool given `input`, the tool call's
 *     arguments: for `omp` Oh My Pi's (`createLegionTool`, `packages/pi-legion/src/tools.ts`), its
 *     `declare_wait` telling the phase reminder of `@legion/pi-shared/phase-reminder` as the
 *     extension wires it; for `claude` Claude Code's (`answerLegionTool`,
 *     `packages/claude-envoy/src/legion-tool.ts`), its `declare_wait` telling the phase hook
 *     endpoint (`createPhaseHookEndpoint`, `packages/claude-envoy/src/legion-phase-hook.ts`);
 *   - `news` (args `host`, `deliveryKey`): that host's reminder told that news reached the session
 *     (`news(deliveryKey)`), which reports it on the wait the session declared.
 * `tool` and `news` keep the host's reminder record in `state`, a directory of the session's own:
 * Oh My Pi's transcript entry as a file, Claude Code's state file (`phaseStallFile`). A process
 * restores it as the host's relaunch does, so the wait one run declares is the one the next
 * reports news on.
 * It prints one JSON line: `{"ok":true,"answer":…,"methods":[…],"told":[…]}` or
 * `{"ok":false,"error":<class name>,"status":…,"code":…,"message":…,"methods":[…],"told":[…]}`,
 * where `methods` lists the client's own calls (a client of an earlier contract has no
 * planRegister) and `told` is each answer the daemon gave the host's wait-news reports. An Oh My
 * Pi tool answers a refusal as its result's text, whose status and code are read from its
 * `failed with <status> <CODE>:`. Exit 0 for either; exit 2 only when the request itself cannot be
 * read.
 */
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { z } from "zod";
// By path: the root package does not depend on @legion/contracts. It is this checkout's, whatever
// tree the client comes from: a tree of a commit before daemonContract() has a manifest that
// declares its contract, which daemonContract() answers first.
import { daemonContract } from "../../packages/contracts/src/daemon-contract";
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
// The client's tree is chosen at run time (this checkout, or a tree of an earlier contract), so its
// modules cannot be imported statically.
const clientModule = await import(resolve(root, "packages/pi-shared/src/daemon-client.ts"));
const phaseOps = await import(resolve(root, "packages/pi-shared/src/legion-phase-ops.ts"));
const handoffModule = await import(resolve(root, "packages/pi-shared/src/handoff-record.ts"));
// Each client states the contract its own tree's plugin speaks, as the plugin passes its own
// (`daemonContract(pkg, import.meta.dir)`, `packages/pi-legion/src/claim-session.ts`): that tree's
// manifest's `legion.daemonApiVersion` where it declares one, else its frozen list's greatest
// number plus its count of entry fixtures, counted from that tree's own `packages/pi-legion`. The
// daemon serves each caller the shape of the contract it states.
const manifest = await import(resolve(root, "packages/pi-legion/package.json"), {
  with: { type: "json" },
});
const claim = request.claim;
const args = request.args;
/** The credential the daemon requires of a state or record read: the claim's token and secret. */
const reader = { claimToken: String(claim.claimToken), secret: String(claim.secret) };
/** fetch, laying `reader` on a state or record read that carries no credential of its own, as a
 * client of a tree before daemon API contract entry 20261130025255 sends it; `bare` leaves every
 * request as the client made it. */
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
const client = clientModule.createLegionDaemonClient(request.daemon, {
  pluginContract: daemonContract(manifest.default, resolve(root, "packages/pi-legion")),
  fetch: presenting,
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

/** The directory the host keeps this session's reminder record in, made on first use. */
function stateDirectory(): string {
  if (request.state === undefined || request.state === "") {
    throw new Error(`owner-steps-client: ${request.call} needs the request's state directory`);
  }
  mkdirSync(request.state, { recursive: true });
  return request.state;
}

/** The daemon's wait-news route as the host's reminder calls it, each answer kept in `told`. */
async function reportNews(input: unknown, signal: AbortSignal): Promise<unknown> {
  const answer = await client.waitNews(input, { signal });
  told.push(answer);
  return answer;
}

/** The phase reminder each host builds, over the record the state directory holds. Oh My Pi's is
 * `createPhaseReminder` as `packages/pi-legion/extensions/legion.ts` builds it, its transcript entry
 * a file; Claude Code's is the reminder inside `createPhaseHookEndpoint`, built as
 * `packages/claude-envoy/src/envoy-channel-server.ts` builds it, whose claim boot never settles
 * here, so no resume timer is armed. */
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

/** One call of the host's own `legion` tool with `input`, answering what the tool answered. An Oh
 * My Pi tool answers a refusal as its result's text, which is thrown here as the tool's message. */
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
        grantId: await phaseOps.mintClaimGrant(client, claim),
        summary: args.summary,
        verdict: args.verdict ?? "",
        ...(request.report ?? {}),
      });
    case "register": {
      const registration = await client.register(args);
      return { role: registration.role, generation: registration.generation };
    }
    case "state": {
      const state = await client.state(reader);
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

/** The status and code a refusal's message names (`failed with <status> <CODE>:`), which is all an
 * Oh My Pi tool's refusal carries of them. */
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
