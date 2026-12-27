import { afterEach, beforeAll, describe, expect, it, jest, mock, spyOn } from "bun:test";
import { mkdirSync, readFileSync, symlinkSync } from "node:fs";
import path from "node:path";
import { createLegionDaemonClient } from "@legion/pi-shared/daemon-client";
import { resetEnvoyPluginInterfaceForTests } from "@legion/pi-shared/interface";
import type { SessionContext } from "@legion/pi-shared/pi-types";
import { legionRoleClaimBridge } from "@legion/pi-shared/role-claim-bridge";
import { RoleClaimStoppingError } from "@legion/pi-shared/role-claim-stopping";
import { hostAgentRegistryMock } from "@legion/pi-shared/test/host-registry";
import { restoreEnvironment } from "@legion/test-fixtures/environment";
import { turn } from "@legion/test-fixtures/fake-clock";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";
import { settledInRealTime } from "../test/settled-in-real-time";
import { HOST_STOP_GRACE_MS } from "./host-stop";

mock.module("@oh-my-pi/pi-coding-agent", () => ({
  copyToClipboard: async () => undefined,
  ...hostAgentRegistryMock,
}));

const { attributionInputs, createClaimSession } = await import("./claim-session");

restoreEnvironment(["LEGION_BOOT_TOKEN", "LEGION_STATE_DIR"]);
afterEach(() => resetEnvoyPluginInterfaceForTests());

const ROOT_TRANSCRIPT =
  "/sessions/-legion-default/2026-08-30T03-47-40-329Z_01a050c7-b4a9-7000-a539-240e20271441.jsonl";
const ROOT_ID = "01a050c7-b4a9-7000-a539-240e20271441";

const REAL_WORKSPACE = temporaryDirectory("claim-session-ws", { real: true });
const WORKSPACE = path.join(REAL_WORKSPACE, "link");
const REPOSITORY = path.join(REAL_WORKSPACE, ".jj", "repo");
beforeAll(() => {
  mkdirSync(REPOSITORY, { recursive: true });
  symlinkSync(REAL_WORKSPACE, WORKSPACE);
});

describe("attributionInputs", () => {
  // If this test fails because it is brittle, delete it.
  it("reads the session id, the state directory, the trailer key, the workspace's repository and the pane's identity", () => {
    expect(
      attributionInputs(ROOT_TRANSCRIPT, {
        LEGION_STATE_DIR: "/state",
        LEGION_ISSUE_TRAILER: "ACME-7",
        LEGION_WORKSPACE: WORKSPACE,
        JJ_EMAIL: "1+legion-implementer[bot]@users.noreply.github.com",
      })
    ).toEqual({
      sessionId: ROOT_ID,
      stateDir: "/state",
      issueKey: "ACME-7",
      repository: REPOSITORY,
      email: "1+legion-implementer[bot]@users.noreply.github.com",
    });
  });

  it.each([
    ["no LEGION_WORKSPACE", undefined],
    ["an empty LEGION_WORKSPACE", ""],
    ["a workspace that does not exist", "/no/such/workspace"],
  ])("takes no repository from %s", (_name, workspace) => {
    expect(
      attributionInputs(ROOT_TRANSCRIPT, {
        LEGION_STATE_DIR: "/state",
        LEGION_ISSUE_TRAILER: "ACME-7",
        ...(workspace === undefined ? {} : { LEGION_WORKSPACE: workspace }),
      }).repository
    ).toBeUndefined();
  });

  it("takes no key from LEGION_ISSUE", () => {
    expect(
      attributionInputs(ROOT_TRANSCRIPT, { LEGION_STATE_DIR: "/state", LEGION_ISSUE: "ACME-7" })
        .issueKey
    ).toBeUndefined();
  });

  it("takes no key from an empty LEGION_ISSUE_TRAILER", () => {
    expect(
      attributionInputs(ROOT_TRANSCRIPT, { LEGION_STATE_DIR: "/state", LEGION_ISSUE_TRAILER: "" })
        .issueKey
    ).toBeUndefined();
  });

  it("yields no session id for a subagent transcript", () => {
    expect(
      attributionInputs("/sessions/-x/2026-08-30T03-47-40-329Z_abc/Worker.jsonl", {
        LEGION_STATE_DIR: "/state",
        LEGION_ISSUE_TRAILER: "ACME-7",
      }).sessionId
    ).toBeUndefined();
  });

  // If this test fails because it is brittle, delete it.
  it("fails the pane that has no state directory", () => {
    expect(() => attributionInputs(ROOT_TRANSCRIPT, {})).toThrow(
      "LEGION_STATE_DIR is required for Legion"
    );
  });
});

const PANE_SESSION = "ses_pane_stopping";
const SUBAGENT_TRANSCRIPT = "/sessions/-x/2026-08-30T03-47-40-329Z_abc/Worker.jsonl";
const STATE_DIR = temporaryDirectory("claim-session-state");

function pane(
  options: {
    readonly ready?: () => Response | Promise<Response>;
    readonly hostStop?: () => Promise<void> | undefined;
    readonly steps?: string[];
    readonly claimError?: (role: string) => Error | undefined;
  } = {}
) {
  process.env.LEGION_BOOT_TOKEN = fixtureSecret("boot");
  process.env.LEGION_STATE_DIR = STATE_DIR;
  const registered = readFileSync(
    path.resolve(import.meta.dir, "../../contracts/fixtures/daemon-api/register.json"),
    "utf8"
  );
  const daemon = createLegionDaemonClient("http://daemon.test", {
    pluginContract: 60,
    fetch: (async (input) => {
      const route = new URL(input.toString()).pathname;
      if (route.endsWith("/claims/register")) {
        return new Response(registered, { headers: { "content-type": "application/json" } });
      }
      if (route.endsWith("/claims/ready") && options.ready !== undefined) return options.ready();
      return new Response(null, { status: 204 });
    }) as typeof fetch,
  });
  const claims: string[] = [];
  const reached = Promise.withResolvers<void>();
  legionRoleClaimBridge().instances.push({
    claim: async (_sessionID, role) => {
      claims.push(role);
      reached.resolve();
      const refusal =
        options.claimError === undefined
          ? new RoleClaimStoppingError(role)
          : options.claimError(role);
      if (refusal !== undefined) throw refusal;
    },
    subscribe: async () => undefined,
    sessionID: () => PANE_SESSION,
  });
  const exits: number[] = [];
  const exited = Promise.withResolvers<void>();
  const claim = createClaimSession({
    daemon: () => daemon,
    persistedTranscript: async () => ({ sessionFile: SUBAGENT_TRANSCRIPT, agentId: PANE_SESSION }),
    exitProcess: (code) => {
      exits.push(code);
      options.steps?.push(`exit ${code}`);
      exited.resolve();
      return undefined as never;
    },
    hostStop: options.hostStop ?? (() => undefined),
  });
  const context = {
    sessionManager: { getSessionId: () => PANE_SESSION },
  } as unknown as SessionContext;
  return { claim, context, claims, exits, exited: exited.promise, reached: reached.promise };
}

it("starts claiming the Envoy role during pane boot, with no agent turn, and says ready again once it holds it", async () => {
  const steps: string[] = [];
  const { claim, context, claims } = pane({
    ready: () => {
      steps.push("ready answered");
      return new Response(null, { status: 204 });
    },
    claimError: (role) => {
      steps.push(`claimed ${role}`);
      return undefined;
    },
  });

  await claim.bootstrap(context);

  expect(claims).toEqual(["legion-legion-legion-208-architect"]);
  expect(steps).toEqual(["ready answered", "claimed legion-legion-legion-208-architect", "ready answered"]);
});

it("exposes only the issue and session ID as registration metadata", async () => {
  const { claim, context } = pane();
  jest.useFakeTimers();
  try {
    await claim.bootstrap(context);

    const registered = claim.registered();
    expect(Object.keys(registered ?? {}).sort()).toEqual(["issue", "sessionID"]);
    expect(registered).toEqual({ issue: "LEGION-208", sessionID: PANE_SESSION });
  } finally {
    claim.stop();
    jest.useRealTimers();
  }
});

describe("a claim whose session's stop has begun", () => {
  it("is not made once the session's shutdown stopped the claim session, and exits nothing", async () => {
    const readyPosted = Promise.withResolvers<void>();
    const readyAnswer = Promise.withResolvers<Response>();
    const { claim, context, claims, exits } = pane({
      ready: () => {
        readyPosted.resolve();
        return readyAnswer.promise;
      },
    });
    const lines = spyOn(console, "error").mockImplementation(() => undefined);
    try {
      const boot = claim.bootstrap(context);
      await settled("the pane's ready request", readyPosted.promise);
      claim.stop();
      readyAnswer.resolve(new Response(null, { status: 204 }));
      await settled("the stopped claim's boot to finish", boot);

      expect(claims).toEqual([]);
      expect(exits).toEqual([]);
      expect(lines).not.toHaveBeenCalled();
    } finally {
      readyAnswer.resolve(new Response(null, { status: 204 }));
      lines.mockRestore();
    }
  });

  it("that Envoy refuses naming the stop says nothing and exits nothing", async () => {
    const { claim, context, claims, exits, reached } = pane();
    const lines = spyOn(console, "error").mockImplementation(() => undefined);
    try {
      await claim.bootstrap(context);
      await settled("the pane's role claim to reach Envoy at the bound", reached);
      await turn();

      expect(claims).toHaveLength(1);
      expect(exits).toEqual([]);
      expect(lines).not.toHaveBeenCalled();
    } finally {
      lines.mockRestore();
    }
  });
});

describe("a claim with no stop begun", () => {
  it("control: that Envoy refuses for another reason says why and exits 1", async () => {
    const { claim, context, claims, exits, exited } = pane({
      claimError: (role) => new Error(`Envoy role ${role} is held by live session ses_other`),
    });
    const lines = spyOn(console, "error").mockImplementation(() => undefined);
    try {
      await claim.bootstrap(context);
      await settled("the pane's exit", exited);
      await turn();

      expect(claims).toHaveLength(1);
      expect(exits).toEqual([1]);
      expect(lines).toHaveBeenCalledTimes(1);
    } finally {
      lines.mockRestore();
    }
  });
});

const readyRefused = (): Response =>
  Response.json({ error: "this claim's process was retired" }, { status: 409 });

function hostStopRunning(steps: string[]) {
  steps.push("release");
  const ended = Promise.withResolvers<void>();
  return {
    hostStop: () => ended.promise,
    end: () => {
      steps.push("delete");
      ended.resolve();
    },
  };
}

describe("a claim the daemon refuses while the host's stop runs", () => {
  it("exits only after the stop's DELETE, with status 1", async () => {
    const steps: string[] = [];
    const stop = hostStopRunning(steps);
    const { claim, context, exited } = pane({
      ready: readyRefused,
      hostStop: stop.hostStop,
      steps,
    });
    const lines = spyOn(console, "error").mockImplementation(() => undefined);
    try {
      await claim.bootstrap(context);
      stop.end();
      await settled("the pane's exit after the stop's DELETE", exited);

      expect(steps).toEqual(["release", "delete", "exit 1"]);
      expect(lines).toHaveBeenCalledTimes(1);
    } finally {
      lines.mockRestore();
    }
  });

  it("exits at once where no stop has begun", async () => {
    const steps: string[] = [];
    const { claim, context } = pane({ ready: readyRefused, steps });
    const lines = spyOn(console, "error").mockImplementation(() => undefined);
    try {
      await claim.bootstrap(context);

      expect(steps).toEqual(["exit 1"]);
    } finally {
      lines.mockRestore();
    }
  });

  // If this test fails because it is brittle, delete it.
  it("exits at the bound where the stop does not end", async () => {
    const steps: string[] = [];
    const stop = hostStopRunning(steps);
    const { claim, context, exited } = pane({
      ready: readyRefused,
      hostStop: stop.hostStop,
      steps,
    });
    const lines = spyOn(console, "error").mockImplementation(() => undefined);
    jest.useFakeTimers();
    try {
      await claim.bootstrap(context);
      jest.advanceTimersByTime(HOST_STOP_GRACE_MS - 1);
      await Promise.resolve();
      expect(steps).toEqual(["release"]);
      jest.advanceTimersByTime(1);
      await settledInRealTime("the pane's exit at the host stop's bound", exited);

      expect(steps).toEqual(["release", "exit 1"]);
    } finally {
      jest.useRealTimers();
      lines.mockRestore();
    }
  });
});
