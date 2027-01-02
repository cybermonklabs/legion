import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { daemonContract } from "@legion/contracts/daemon-contract";
import {
  LEGION_PHASES,
  LEGION_WORKFLOW_PHASES,
  LegionProjectP0BoundClearRequest,
  LegionProjectP0BoundRequest,
  type LegionState,
  LegionStateResponse,
} from "@legion/contracts/legion-api";
import {
  createLegionDaemonClient,
  LegionDaemonApiError,
  type LegionDaemonClient,
} from "@legion/pi-shared/daemon-client";
import type { PiApi, RegisteredTool, SessionContext } from "@legion/pi-shared/pi-types";
import { withImageManifest } from "@legion/pi-shared/test/image-manifest";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { z } from "zod";
import pkg from "../package.json";
import { createLegionTool, type LegionControllerToolSession } from "./tools";

const PLUGIN_CONTRACT = daemonContract(pkg, import.meta.dir);

function context(sessionId: string): SessionContext {
  return {
    cwd: "/workspace",
    hasUI: true,
    setInterval: () => undefined,
    setTimeout: () => undefined,
    sessionManager: {
      getSessionId: () => sessionId,
      getSessionFile: () => "/sessions/208.jsonl",
      ensureOnDisk: async () => undefined,
      getEntries: () => [],
    },
    ui: { notify: () => undefined },
  };
}

const pi = {
  zod: z,
  sendMessage: () => undefined,
  appendEntry: () => undefined,
  getActiveTools: () => [],
  setActiveTools: async () => undefined,
  on: () => undefined,
  registerTool: () => undefined,
  registerCommand: () => undefined,
  registerMessageRenderer: () => undefined,
} as unknown as PiApi;

const noControllerGrant = async (sessionId: string): Promise<never> => {
  throw new Error(`no controller grant expected for ${sessionId}`);
};

const CONTROLLER_READER = {
  claimToken: "legion-legion-controller",
  secret: fixtureSecret("ctl"),
};
const CONTROLLER_SESSION: LegionControllerToolSession = {
  sessionID: "ses_controller",
  reader: CONTROLLER_READER,
};

function recordingDaemon(options: {
  readonly state?: unknown;
  readonly answers?: Readonly<Record<string, unknown>>;
  readonly daemonContract?: number;
}) {
  const calls: Array<readonly [string, object | undefined]> = [];
  const routes = [
    "freshSession",
    "compact",
    "stopAgent",
    "retryAgent",
    "issuePodUpdate",
    "intakeReplay",
    "intakeDiscard",
  ];
  const daemon = {
    grant: async (input: object) => {
      calls.push(["grant", input]);
      return { grantId: "grant-208", expiresAt: "2099-01-01T00:00:00Z" };
    },
    state: async (reader: object) => {
      calls.push(["state", reader]);
      return options.state ?? { issues: {} };
    },
    daemonContract: async () => {
      calls.push(["daemonContract", undefined]);
      return options.daemonContract;
    },
    ...Object.fromEntries(
      routes.map((name) => [
        name,
        async (input: object) => {
          calls.push([name, input]);
          const answer = options.answers?.[name];
          if (answer instanceof Error) throw answer;
          return answer ?? {};
        },
      ])
    ),
  };
  return { calls, daemon: () => daemon as never };
}

function daemonFixture(name: string): Record<string, unknown> {
  return JSON.parse(
    readFileSync(path.resolve(import.meta.dir, "../../contracts/fixtures/daemon-api", name), "utf8")
  );
}

function goldenDaemon(
  answers: Readonly<
    Record<string, string | readonly string[] | { readonly status: number; readonly body: unknown }>
  >,
  status = 200
) {
  const posted: Array<readonly [string, unknown]> = [];
  const calls = new Map<string, number>();
  const stub = (async (input, init) => {
    const route = new URL(input.toString()).pathname;
    posted.push([route, init?.body == null ? undefined : JSON.parse(init.body.toString())]);
    const call = calls.get(route) ?? 0;
    calls.set(route, call + 1);
    const answer = answers[route];
    if (answer !== undefined && typeof answer === "object" && "body" in answer) {
      return Response.json(answer.body, { status: answer.status });
    }
    const golden = typeof answer === "string" ? answer : answer?.[call];
    return golden === undefined
      ? Response.json({ error: `no golden answers call ${call + 1} of ${route}` }, { status: 404 })
      : Response.json(daemonFixture(golden), { status });
  }) as typeof fetch;
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: PLUGIN_CONTRACT,
    fetch: stub,
  });
  return { posted, daemon: () => client };
}

const controllerToolOf = (daemon: () => LegionDaemonClient) =>
  createLegionTool({
    pi,
    daemon,
    controllerGrant: noControllerGrant,
    session: () => CONTROLLER_SESSION,
  });

test("the Legion tool tells a controller that a pod update asks no role and has no bound", () => {
  const { description } = controllerToolOf(recordingDaemon({}).daemon);
  expect(description).toContain("Legion asks no role to answer.");
  expect(description).toContain(
    "The round replaces the pod once nothing holds it, with no time limit"
  );
  expect(description).not.toContain("update-stalled");
  expect(description).not.toContain("its bound");
});

function legionState(overrides: Record<string, unknown> = {}): LegionState {
  return LegionStateResponse.parse({
    daemon: {
      project: "INFRA",
      schemaVersion: 71,
      boots: 9,
      firstBootAt: "2026-10-01T00:00:00Z",
      startedAt: "2026-10-30T01:02:03Z",
    },
    admission: { cap: 8, active: [], waiting: [], blocked: [] },
    issues: {},
    pendingStatusWrites: [],
    heldOutboxRows: [],
    capabilities: [],
    repositories: { live: [], withoutWebhookApp: [], caches: [] },
    consumers: [],
    settings: { review_round_cap: 3, worker_boot_timeout_seconds: 900 },
    ...overrides,
  });
}

const WORKER_ROLES = ["planner", "implementer", "tester", "reviewer", "merger"] as const;

function stateOf92Issues(running = 46): LegionState {
  const at = (minutes: number) =>
    `2026-10-30T${String(Math.floor(minutes / 60)).padStart(2, "0")}:${String(minutes % 60).padStart(2, "0")}:00Z`;
  const claimView = (index: number, state: string) => ({
    session: `ses_${index}`,
    state,
    locator: {
      runtime: "sandbox",
      claim: `claim-${index}`,
      incarnation: `uid-${index}/1`,
      sandbox: {
        namespace: "legion",
        name: `infra-${index}`,
        podUid: `uid-${index}`,
        container: "roles",
        generation: 1,
      },
    },
    pluginContract: 42,
    lastTurnStart: at(index % 1440),
    lastTurnEnd: at((index + 7) % 1440),
  });
  const phases = LEGION_WORKFLOW_PHASES.filter((phase) => phase !== "done");
  const issues: Record<string, unknown> = {};
  for (let index = 0; index < 92; index += 1) {
    const key = `INFRA-${100 + index}`;
    const phase = phases[index % phases.length];
    issues[key] =
      index < running
        ? {
            key,
            generation: 2,
            phase,
            status: "in_progress",
            repo: "acme/widgets",
            defaultBranch: "main",
            ...(phase === "held" ? { holdReason: "escalated" } : {}),
            architect: claimView(index, "idle"),
            workers: Object.fromEntries(
              WORKER_ROLES.map((role, offset) => [
                role,
                {
                  claim: claimView(index * 6 + offset, offset === 0 ? "working" : "retired"),
                  pass: 1,
                  rounds: 0,
                },
              ])
            ),
            slot: { index: index % 8, admittedAt: at(index) },
            designGate: {
              artifactId: `artifact-${index}`,
              currentVersion: 3,
              approvedVersion: index % 2 === 0 ? 2 : null,
            },
            pullRequest: {
              repo: "acme/widgets",
              number: 1000 + index,
              head: `${index}`.padStart(40, "0"),
              state: "open",
              mergeState: "blocked",
              reviewDecision: "CHANGES_REQUESTED",
            },
          }
        : {
            key,
            generation: 2,
            phase: "done",
            status: "done",
            repo: "acme/widgets",
            defaultBranch: "main",
            workers: {},
          };
  }
  return legionState({
    issues,
    admission: {
      cap: 8,
      active: ["INFRA-100", "INFRA-101"],
      waiting: ["INFRA-102"],
      blocked: [{ issue: "INFRA-102", blockedBy: ["INFRA-103", "INFRA-104"] }],
    },
    capabilities: [
      { name: "subagents", status: "present", detail: "6 agents discovered" },
      {
        name: "model-fallback",
        status: "open",
        detail: "no fallback configured",
        configLine: "capabilities.decided.model-fallback",
      },
    ],
  });
}

function controllerTool(daemon: () => LegionDaemonClient, minted: string[]): RegisteredTool {
  return createLegionTool({
    pi,
    daemon,
    controllerGrant: async (sessionId) => {
      minted.push(sessionId);
      return { grantId: "controller-grant-1", expiresAt: "2099-01-01T00:00:00Z" };
    },
    session: () => CONTROLLER_SESSION,
  });
}

async function summaryLinesOf(daemon: () => LegionDaemonClient): Promise<string[]> {
  const result = await controllerTool(daemon, []).execute(
    "",
    { op: "read_state" },
    undefined,
    undefined,
    context("ses_controller")
  );
  const [block] = result.content;
  return (block !== undefined && block.type === "text" ? block.text : "").split("\n");
}

test("the controller reads state without a grant and mints one for an agent action", async () => {
  const state = legionState({
    admission: { cap: 2, active: ["LEGION-208"], waiting: [], blocked: [] },
    issues: {
      "LEGION-208": {
        key: "LEGION-208",
        generation: 1,
        phase: "held",
        status: "in_progress",
        holdReason: "escalated",
        workers: {},
      },
    },
  });
  const minted: string[] = [];
  const notRestarted = {
    phaseNotRestarted:
      "legion-omp-legion-209-implementer is back in a new session owing no task, and nothing restarted its phase: " +
      "the tree LEGION-208 is lingering after it left the workflow, so the operator's restart of the implementer of LEGION-209 changed nothing",
  };
  const { calls, daemon } = recordingDaemon({ state, answers: { freshSession: notRestarted } });
  const tool = controllerTool(daemon, minted);
  const run = (parameters: Record<string, unknown>) =>
    tool.execute("", parameters, undefined, undefined, context("ses_controller"));

  const summary = await run({ op: "read_state" });
  expect(summary.details).toEqual({});
  expect(summary.content).toEqual([
    {
      type: "text",
      text: expect.stringContaining("\nissues 1\nLEGION-208 held in_progress\n  hold escalated"),
    },
  ]);
  expect(calls).toEqual([["state", CONTROLLER_READER]]);
  expect(minted).toEqual([]);

  const implementerClaim = "legion-omp-legion-209-implementer";
  await expect(run({ op: "fresh_session", claim: implementerClaim })).resolves.toEqual({
    content: [{ type: "text", text: JSON.stringify(notRestarted) }],
    details: notRestarted,
  });
  expect(minted).toEqual(["ses_controller"]);
  expect(calls.at(-1)).toEqual([
    "freshSession",
    { grantId: "controller-grant-1", claim: implementerClaim },
  ]);

  await expect(run({ op: "compact", claim: implementerClaim })).resolves.toEqual({
    content: [{ type: "text", text: "{}" }],
    details: {},
  });
  expect(calls.at(-1)).toEqual([
    "compact",
    { grantId: "controller-grant-1", claim: implementerClaim },
  ]);
  const checkerClaim = "legion-omp-legion-209-checker";
  await run({ op: "fresh_session", claim: checkerClaim });
  expect(calls.at(-1)).toEqual([
    "freshSession",
    { grantId: "controller-grant-1", claim: checkerClaim },
  ]);
  const before = calls.length;
  const refusals = [
    [{ op: "fresh_session" }, "fresh_session requires claim"],
    [{ op: "fresh_session", claim: "" }, "fresh_session requires claim"],
    [{ op: "fresh_session", claim: 42 }, "fresh_session requires claim"],
    [
      { op: "fresh_session", claim: implementerClaim, status: "todo" },
      'fresh_session does not accept field "status"; it takes claim',
    ],
    [
      { op: "read_state", to: "planning" },
      'read_state does not accept field "to"; it takes issue, issues, phase, settings',
    ],
    [{ op: "read_record", issue: "LEGION-208" }, "not available to a controller session"],
    [{ op: "handoff_complete", summary: "Done." }, "not available to a controller session"],
    [{ op: "sign_off", issue: "LEGION-208" }, "not available to a controller session"],
  ] as const;
  for (const [parameters, message] of refusals) {
    const result = await run(parameters);
    expect(result.isError).toBe(true);
    expect(result.content).toEqual([{ type: "text", text: expect.stringContaining(message) }]);
  }
  await expect(run({ op: "read_state", reason: "why" })).resolves.toEqual({
    content: [
      {
        type: "text",
        text: 'read_state does not accept field "reason"; it takes issue, issues, phase, settings',
      },
    ],
    details: {},
    isError: true,
  });
  expect(calls).toHaveLength(before);
  expect(minted).toEqual(["ses_controller", "ses_controller", "ses_controller"]);
});

test("read_state's summary lists the claim of a role of the issue's plan under its issue", async () => {
  const state = stateOf92Issues(1);
  const running = state.issues["INFRA-100"];
  const merger = running?.workers?.merger;
  if (running === undefined || merger === undefined) {
    throw new Error("INFRA-100 lacks its merger");
  }
  running.workers = { checker: merger, ...running.workers };
  const { daemon } = recordingDaemon({ state });
  const summary = await controllerTool(daemon, []).execute(
    "",
    { op: "read_state" },
    undefined,
    undefined,
    context("ses_controller")
  );
  const text = summary.content[0]?.type === "text" ? summary.content[0].text : "";
  const under = text
    .split("\n")
    .filter((line) => line.startsWith("  "))
    .map((line) => line.trim().split(" ")[0]);
  expect(under).toEqual([
    "slot",
    "gate",
    "architect",
    "planner",
    "implementer",
    "tester",
    "reviewer",
    "merger",
    "checker",
  ]);
});

test("read_state's summary names every claim of the same role", async () => {
  const first = "legion-legion-legion-209-implementer";
  const second = "legion-legion-legion-209-implementer-2";
  for (const names of [[first], [first, second]]) {
    const state = legionState({
      issues: {
        "LEGION-209": {
          key: "LEGION-209",
          generation: 1,
          phase: "implementing",
          status: "in_progress",
          workers: {},
          claims: Object.fromEntries(
            names.map((token, index) => [
              token,
              { role: "implementer", claim: { session: `session-${index}`, state: "working" } },
            ])
          ),
        },
      },
    });
    const { daemon } = recordingDaemon({ state });
    const lines = await summaryLinesOf(daemon);
    const rows = lines.filter((line) => line.startsWith("  implementer "));
    const want = names.map((token) => `  implementer ${token} working - -`);
    expect(rows).toEqual(want);
    if (names.length === 2) {
      const secondOnly = rows.filter((line) => line !== want[0]);
      expect(secondOnly).not.toEqual(want);
    }
  }
});

test("read_state omits over claims under done and unrecorded issues", async () => {
  const ended = "legion-legion-legion-201-implementer";
  const live = "legion-legion-legion-202-implementer-2";
  const waiting = "legion-legion-legion-203-implementer";
  const queued = "legion-legion-legion-205-implementer";
  const claim = (state: string) => ({ role: "implementer", claim: { session: "", state } });
  const state = legionState({
    issues: {
      "LEGION-201": {
        key: "LEGION-201",
        generation: 1,
        phase: "done",
        status: "done",
        workers: {},
        designGate: { artifactId: "spec-201", currentVersion: 1, approvedVersion: 1 },
        claims: { [ended]: claim("queued") },
      },
      "LEGION-202": {
        key: "LEGION-202",
        generation: 1,
        phase: "done",
        status: "done",
        workers: {},
        designGate: { artifactId: "spec-202", currentVersion: 2, approvedVersion: 2 },
        claims: {
          "legion-legion-legion-202-implementer": claim("queued"),
          [live]: claim("working"),
        },
      },
      "LEGION-203": {
        key: "LEGION-203",
        generation: 0,
        phase: "unrecorded",
        status: "unrecorded",
        workers: {},
        claims: { [waiting]: claim("ready") },
      },
      "LEGION-204": {
        key: "LEGION-204",
        generation: 0,
        phase: "unrecorded",
        status: "unrecorded",
        workers: {},
        claims: { "legion-legion-legion-204-implementer": claim("retired") },
      },
      "LEGION-205": {
        key: "LEGION-205",
        generation: 0,
        phase: "unrecorded",
        status: "unrecorded",
        workers: {},
        claims: { [queued]: claim("queued") },
      },
    },
  });
  const { daemon } = recordingDaemon({ state });
  const lines = await summaryLinesOf(daemon);
  const endedOnly = lines.indexOf("LEGION-201 done done");
  expect(endedOnly).toBeGreaterThan(-1);
  expect(lines[endedOnly + 1]).toBe("LEGION-202 done done");
  const mixed = lines.indexOf("LEGION-202 done done");
  expect(lines.slice(mixed + 1, mixed + 3)).toEqual([
    "  gate 2 approved 2",
    `  implementer ${live} working - -`,
  ]);
  const retired = lines.indexOf("LEGION-204 unrecorded unrecorded");
  expect(retired).toBeGreaterThan(-1);
  expect(lines.slice(retired + 1, retired + 3)).toEqual([
    "LEGION-205 unrecorded unrecorded",
    `  implementer ${queued} queued - -`,
  ]);
  expect(lines.filter((line) => line.startsWith("  implementer "))).toEqual([
    `  implementer ${live} working - -`,
    `  implementer ${waiting} ready - -`,
    `  implementer ${queued} queued - -`,
  ]);
});

// If this test fails because it is brittle, delete it.
test("the controller stops and retries an agent it names by claim", async () => {
  const minted: string[] = [];
  const claim = "legion-omp-legion-209-tester";
  const answers = {
    stopAgent: { claim, state: "retired" },
    retryAgent: { state: "launching" },
  };
  const { calls, daemon } = recordingDaemon({ answers });
  const tool = controllerTool(daemon, minted);
  const run = (parameters: Record<string, unknown>) =>
    tool.execute("", parameters, undefined, undefined, context("ses_controller"));

  for (const [op, route] of [
    ["stop", "stopAgent"],
    ["retry", "retryAgent"],
  ] as const) {
    const answer = answers[route];
    await expect(run({ op, claim })).resolves.toEqual({
      content: [{ type: "text", text: JSON.stringify(answer) }],
      details: answer,
    });
    expect(calls.at(-1)).toEqual([route, { grantId: "controller-grant-1", claim }]);
  }
  expect(minted).toEqual(["ses_controller", "ses_controller"]);

  const before = calls.length;
  for (const [parameters, message] of [
    [{ op: "stop" }, "stop requires claim"],
    [{ op: "retry", claim: "" }, "retry requires claim"],
    [{ op: "stop", claim: 42 }, "stop requires claim"],
    [{ op: "retry", claim, reason: "why" }, 'retry does not accept field "reason"; it takes claim'],
  ] as const) {
    const result = await run(parameters);
    expect(result.isError).toBe(true);
    expect(result.content).toEqual([{ type: "text", text: expect.stringContaining(message) }]);
  }
  expect(calls).toHaveLength(before);
  expect(minted).toHaveLength(2);

  const refusing = recordingDaemon({
    answers: {
      retryAgent: new LegionDaemonApiError(
        "POST",
        "/legion/v1/agents/retry",
        409,
        "CLAIM_IN_A_TURN",
        "legion-omp-legion-209-tester is stored working, and a retry reaches no agent in a turn",
        true,
        0
      ),
    },
  });
  const refused = await controllerTool(refusing.daemon, []).execute(
    "",
    { op: "retry", claim },
    undefined,
    undefined,
    context("ses_controller")
  );
  expect(refused.isError).toBe(true);
  expect(refused.content).toEqual([
    { type: "text", text: expect.stringContaining("CLAIM_IN_A_TURN") },
  ]);
});

test.each([
  ["stop", "/legion/v1/agents/stop", "agent-stop.json"],
  ["retry", "/legion/v1/agents/retry", "agent-retry.json"],
  ["compact", "/legion/v1/claims/compact", "compact.json"],
  ["fresh_session", "/legion/v1/claims/fresh-session", "fresh-session.json"],
] as const)("%s targets an agent by claim alone", async (op, route, fixture) => {
  const { posted, daemon } = goldenDaemon({ [route]: fixture });
  const minted: string[] = [];
  const tool = controllerTool(daemon, minted);
  const run = (parameters: Record<string, unknown>) =>
    tool.execute("", parameters, undefined, undefined, context("ses_controller"));

  const missing = await run({ op });
  expect(missing.isError).toBe(true);
  expect(missing.content).toEqual([
    { type: "text", text: expect.stringContaining(`${op} requires claim`) },
  ]);
  expect(minted).toEqual([]);
  expect(posted).toEqual([]);

  const claim = "legion-legion-legion-209-implementer-2";
  const parameters = { op, claim };
  for (const [field, value] of [
    ["issue", "LEGION-209"],
    ["role", "implementer"],
    ["planTask", "add-route"],
  ] as const) {
    const refused = await run({ ...parameters, [field]: value });
    expect(refused.isError).toBe(true);
    expect(refused.content).toEqual([
      { type: "text", text: expect.stringContaining(`${op} does not accept field "${field}"`) },
    ]);
  }
  expect(minted).toEqual([]);
  expect(posted).toEqual([]);

  const result = await run(parameters);
  expect(result.isError).toBeUndefined();
  expect((tool.parameters as z.ZodType).parse(parameters)).toEqual(parameters);
  expect(minted).toEqual(["ses_controller"]);
  expect(posted).toEqual([[route, { grantId: "controller-grant-1", claim }]]);
});

test("the controller asks for the replacement of an issue's pod with its own grant", async () => {
  const minted: string[] = [];
  const opened = {
    round: "pod:9d3f0c7a-2b41-4a39-9f6b-6c1d0a7e5b22",
    reasons: "the project's controller asked for the replacement of this pod",
    opened: true,
  };
  const { calls, daemon } = recordingDaemon({ answers: { issuePodUpdate: opened } });
  const tool = controllerTool(daemon, minted);
  const run = (parameters: Record<string, unknown>) =>
    tool.execute("", parameters, undefined, undefined, context("ses_controller"));

  await expect(run({ op: "replace_pod", issue: "LEGION-209" })).resolves.toEqual({
    content: [{ type: "text", text: JSON.stringify(opened) }],
    details: opened,
  });
  expect(calls.at(-1)).toEqual([
    "issuePodUpdate",
    { grantId: "controller-grant-1", issue: "LEGION-209" },
  ]);
  expect(minted).toEqual(["ses_controller"]);

  const before = calls.length;
  for (const [parameters, message] of [
    [{ op: "replace_pod" }, "replace_pod requires issue"],
    [
      { op: "replace_pod", issue: "LEGION-209", role: "tester" },
      'replace_pod does not accept field "role"; it takes issue',
    ],
  ] as const) {
    const result = await run(parameters);
    expect(result.isError).toBe(true);
    expect(result.content).toEqual([{ type: "text", text: expect.stringContaining(message) }]);
  }
  expect(calls).toHaveLength(before);
  expect(minted).toHaveLength(1);

  const refusing = recordingDaemon({
    answers: {
      issuePodUpdate: new LegionDaemonApiError(
        "POST",
        "/legion/v1/issues/pod-update",
        409,
        "POD_UPDATE_LIMITED",
        "the project's pod_update_max_open_rounds (2) holds back the update round of LEGION-209",
        true,
        0
      ),
    },
  });
  const refused = await controllerTool(refusing.daemon, []).execute(
    "",
    { op: "replace_pod", issue: "LEGION-209" },
    undefined,
    undefined,
    context("ses_controller")
  );
  expect(refused.isError).toBe(true);
  expect(refused.content).toEqual([
    { type: "text", text: expect.stringContaining("POD_UPDATE_LIMITED") },
  ]);
});

test("an op the tool does not have is refused before any grant", async () => {
  const { calls, daemon } = recordingDaemon({});
  const tool = controllerToolOf(daemon);
  for (const op of ["register_spec", "handoff_complete"]) {
    await expect(
      tool.execute("", { op, issue: "LEGION-208" }, undefined, undefined, context("ses_controller"))
    ).resolves.toEqual({
      content: [{ type: "text", text: `${op} is not available to a controller session` }],
      details: {},
      isError: true,
    });
  }
  expect(calls).toEqual([]);
});

const TOOLS_LOADED_UNDER_THE_IMAGE_MOCK = "./tools?read_build";
test("read_build answers the package and version this process loaded, both contract numbers, and reads no state", async () => {
  const atImagePath = {
    ...pkg,
    version: "0.0.0-image",
    legion: { daemonApiVersion: PLUGIN_CONTRACT - 1 },
  };
  await withImageManifest("/opt/legion/pi-legion/package.json", atImagePath, async () => {
    const { createLegionTool: createFreshLegionTool } = (await import(
      TOOLS_LOADED_UNDER_THE_IMAGE_MOCK
    )) as { readonly createLegionTool: typeof createLegionTool };
    const { calls, daemon } = recordingDaemon({ daemonContract: PLUGIN_CONTRACT + 1 });
    const tool = createFreshLegionTool({
      pi,
      daemon,
      controllerGrant: noControllerGrant,
      session: () => CONTROLLER_SESSION,
    });

    await expect(
      tool.execute("", { op: "read_build" }, undefined, undefined, context("ses_controller"))
    ).resolves.toMatchObject({
      details: {
        plugin: pkg.name,
        version: pkg.version,
        pluginContract: PLUGIN_CONTRACT,
        daemonContract: PLUGIN_CONTRACT + 1,
        daemonContractNote: null,
      },
    });
    expect(calls).toEqual([["daemonContract", undefined]]);
  });
});

test("read_build says the daemon stated no contract, and takes no field", async () => {
  const controller = controllerToolOf(recordingDaemon({}).daemon);
  await expect(
    controller.execute("", { op: "read_build" }, undefined, undefined, context("ses_controller"))
  ).resolves.toMatchObject({
    details: {
      plugin: pkg.name,
      version: pkg.version,
      pluginContract: PLUGIN_CONTRACT,
      daemonContract: null,
      daemonContractNote: "the daemon stated no contract",
    },
  });
  await expect(
    controller.execute(
      "",
      { op: "read_build", issue: "LEGION-208" },
      undefined,
      undefined,
      context("ses_controller")
    )
  ).resolves.toMatchObject({
    isError: true,
    content: [{ type: "text", text: 'read_build does not accept field "issue"; it takes none' }],
  });
});

// If this test fails because it is brittle, delete it.
test("the controller pauses the project with its reason and resumes it, and each answer is the daemon's golden", async () => {
  const { posted, daemon } = goldenDaemon({
    "/legion/v1/project/pause": "project-pause.json",
    "/legion/v1/project/resume": "project-resume.json",
  });
  const minted: string[] = [];
  const tool = controllerTool(daemon, minted);
  const run = (parameters: Record<string, unknown>) =>
    tool.execute("", parameters, undefined, undefined, context("ses_controller"));
  const reason = "the model provider is refusing every turn";

  const paused = await run({ op: "pause", reason });
  expect(paused.isError).toBeUndefined();
  expect(paused.details).toEqual(daemonFixture("project-pause.json"));
  expect(paused.content).toEqual([{ type: "text", text: JSON.stringify(paused.details) }]);
  expect(posted).toEqual([["/legion/v1/project/pause", { grantId: "controller-grant-1", reason }]]);
  expect(minted).toEqual(["ses_controller"]);

  const resumed = await run({ op: "resume" });
  expect(resumed.isError).toBeUndefined();
  expect(resumed.details).toEqual(daemonFixture("project-resume.json"));
  expect(resumed.content).toEqual([{ type: "text", text: JSON.stringify(resumed.details) }]);
  expect(posted.at(-1)).toEqual(["/legion/v1/project/resume", { grantId: "controller-grant-1" }]);
  expect(minted).toEqual(["ses_controller", "ses_controller"]);

  const refusals = [
    [{ op: "pause" }, "pause requires reason"],
    [{ op: "pause", reason: " " }, "pause requires reason"],
    [
      { op: "pause", reason, issue: "LEGION-208" },
      'pause does not accept field "issue"; it takes reason',
    ],
    [{ op: "resume", reason }, 'resume does not accept field "reason"; it takes none'],
    [{ op: "resume", issue: "LEGION-208" }, 'resume does not accept field "issue"; it takes none'],
  ] as const;
  for (const [parameters, text] of refusals) {
    await expect(run(parameters)).resolves.toEqual({
      content: [{ type: "text", text }],
      details: {},
      isError: true,
    });
  }
  expect(posted).toHaveLength(2);
  expect(minted).toHaveLength(2);
});

// If this test fails because it is brittle, delete it.
test("the controller sets and clears the P0 bound, each request the contract's and each answer the daemon's golden", async () => {
  const { posted, daemon } = goldenDaemon({
    "/legion/v1/project/p0-bound": ["p0-bound.json", "p0-bound-none.json"],
    "/legion/v1/project/p0-bound/clear": "p0-bound-clear.json",
  });
  const minted: string[] = [];
  const tool = controllerTool(daemon, minted);
  const run = (parameters: Record<string, unknown>) =>
    tool.execute("", parameters, undefined, undefined, context("ses_controller"));
  const reason = "the P0 issues outran the gateway";

  const set = await run({ op: "set_p0_bound", bound: 2, reason });
  expect(set.isError).toBeUndefined();
  expect(set.details).toEqual(daemonFixture("p0-bound.json"));
  const none = await run({ op: "set_p0_bound", unbounded: true, reason });
  expect(none.isError).toBeUndefined();
  expect(daemonFixture("p0-bound-none.json")).toMatchObject({ bound: null, live: { bound: null } });
  expect(none.details).toEqual(daemonFixture("p0-bound-none.json"));
  const cleared = await run({ op: "clear_p0_bound", reason: "back to the file" });
  expect(cleared.details).toEqual(daemonFixture("p0-bound-clear.json"));
  expect(posted).toEqual([
    ["/legion/v1/project/p0-bound", { grantId: "controller-grant-1", bound: 2, reason }],
    ["/legion/v1/project/p0-bound", { grantId: "controller-grant-1", unbounded: true, reason }],
    [
      "/legion/v1/project/p0-bound/clear",
      { grantId: "controller-grant-1", reason: "back to the file" },
    ],
  ]);
  expect(LegionProjectP0BoundRequest.safeParse(posted[0]?.[1]).success).toBeTrue();
  expect(LegionProjectP0BoundRequest.safeParse(posted[1]?.[1]).success).toBeTrue();
  expect(LegionProjectP0BoundClearRequest.safeParse(posted[2]?.[1]).success).toBeTrue();

  const refusals = [
    [
      { op: "set_p0_bound", reason },
      "set_p0_bound requires bound, a whole number from 1 to 2147483647, or unbounded true, not both",
    ],
    [
      { op: "set_p0_bound", bound: 2, unbounded: true, reason },
      "set_p0_bound requires bound, a whole number from 1 to 2147483647, or unbounded true, not both",
    ],
    [
      { op: "set_p0_bound", bound: 0, reason },
      "set_p0_bound's bound is a whole number from 1 to 2147483647",
    ],
    [
      { op: "set_p0_bound", bound: 2147483648, reason },
      "set_p0_bound's bound is a whole number from 1 to 2147483647",
    ],
    [{ op: "set_p0_bound", bound: 2 }, "set_p0_bound requires reason"],
    [{ op: "clear_p0_bound" }, "clear_p0_bound requires reason"],
  ] as const;
  for (const [parameters, text] of refusals) {
    await expect(run(parameters)).resolves.toEqual({
      content: [{ type: "text", text }],
      details: {},
      isError: true,
    });
  }
  expect(posted).toHaveLength(3);
  expect(minted).toHaveLength(3);
});

test("the read_state summary gives the P0 holders and the P0 bound in force", async () => {
  const base = daemonFixture("state.json") as LegionState;
  const summaryOf = async (state: LegionState) => {
    const { daemon } = recordingDaemon({ state });
    return (
      await controllerTool(daemon, []).execute(
        "",
        { op: "read_state" },
        undefined,
        undefined,
        context("ses_controller")
      )
    ).content[0];
  };
  const admission = base.admission;
  const live = admission?.p0Bound?.live;
  if (
    admission?.p0Holders === undefined ||
    live === undefined ||
    live.setBy.kind !== "controller"
  ) {
    throw new Error(
      "state.json carries no P0 holders or no live P0 bound set by the controller: this test proves nothing"
    );
  }
  expect(await summaryOf(base)).toMatchObject({
    text: expect.stringContaining(
      `\np0 holders ${admission.p0Holders} bound ${admission.p0Bound?.bound} set ${live.bound} by the controller (session ${live.setBy.session}) at ${live.setAt}: ${live.reason}\n`
    ),
  });

  const { p0Holders: _held, p0Bound: _bound, ...older } = admission;
  for (const body of [
    older,
    { ...older, p0Holders: admission.p0Holders },
    { ...older, p0Bound: admission.p0Bound },
  ]) {
    const summary = await summaryOf({ ...base, admission: body });
    expect(summary).toMatchObject({ text: expect.stringContaining("\nadmission cap ") });
    expect(summary).toMatchObject({ text: expect.not.stringContaining("\np0 holders") });
  }
});

// If this test fails because it is brittle, delete it.
test("a refused pause and a refused resume tell the controller the daemon's code and its sentence", async () => {
  const refusals = [
    [
      { op: "pause", reason: "a second pause" },
      "/legion/v1/project/pause",
      "project-pause-refused.json",
      "PROJECT_ALREADY_PAUSED",
    ],
    [
      { op: "pause", reason: "a pause while a release runs" },
      "/legion/v1/project/pause",
      "project-pause-releasing.json",
      "PROJECT_RELEASING",
    ],
    [
      { op: "resume" },
      "/legion/v1/project/resume",
      "project-resume-refused.json",
      "PROJECT_NOT_PAUSED",
    ],
  ] as const;
  for (const [parameters, route, golden, code] of refusals) {
    const { daemon } = goldenDaemon({ [route]: golden }, 409);
    await expect(
      controllerTool(daemon, []).execute(
        "",
        parameters,
        undefined,
        undefined,
        context("ses_controller")
      )
    ).resolves.toEqual({
      content: [
        {
          type: "text",
          text: `POST ${route} failed with 409 ${code}: ${daemonFixture(golden).error}`,
        },
      ],
      details: {},
      isError: true,
    });
  }
});

test("the controller's replay_give_up sends one record id to the daemon's controller route and returns its answer", async () => {
  const { posted, daemon } = goldenDaemon({ "/legion/v1/intake/replay": "intake-replay.json" });
  const minted: string[] = [];
  const replayed = await controllerTool(daemon, minted).execute(
    "",
    { op: "replay_give_up", giveUp: 41 },
    undefined,
    undefined,
    context("ses_controller")
  );
  expect(replayed.isError).toBeUndefined();
  expect(replayed.details).toEqual(daemonFixture("intake-replay.json"));
  expect(replayed.content).toEqual([{ type: "text", text: JSON.stringify(replayed.details) }]);
  expect(posted).toEqual([
    ["/legion/v1/intake/replay", { grantId: "controller-grant-1", giveUp: 41 }],
  ]);
  expect(minted).toEqual(["ses_controller"]);
});

test("the controller's replay_give_up sends a consumer and every open record at or below a stream sequence (throughSeq)", async () => {
  const { posted, daemon } = goldenDaemon({ "/legion/v1/intake/replay": "intake-replay.json" });
  const minted: string[] = [];
  const tool = controllerTool(daemon, minted);
  const run = (parameters: Record<string, unknown>) =>
    tool.execute("", parameters, undefined, undefined, context("ses_controller"));
  const consumer = "legion-go-LEGION-dispatch";

  const replayed = await run({ op: "replay_give_up", consumer, throughSeq: 6044896 });
  expect(replayed.details).toEqual(daemonFixture("intake-replay.json"));
  expect(posted).toEqual([
    ["/legion/v1/intake/replay", { grantId: "controller-grant-1", consumer, throughSeq: 6044896 }],
  ]);
  expect(minted).toEqual(["ses_controller"]);

  const refusals = [
    [
      { op: "replay_give_up", giveUp: 41, consumer, throughSeq: 6044896 },
      "replay_give_up takes giveUp, or consumer and throughSeq, not both",
    ],
    [{ op: "replay_give_up" }, "replay_give_up requires giveUp, or consumer and throughSeq"],
    [
      { op: "replay_give_up", consumer },
      "replay_give_up requires throughSeq with consumer, a stream sequence from 1",
    ],
    [
      { op: "replay_give_up", consumer, throughSeq: 0 },
      "replay_give_up requires throughSeq with consumer, a stream sequence from 1",
    ],
    [{ op: "replay_give_up", throughSeq: 6044896 }, "replay_give_up requires consumer"],
    [
      { op: "replay_give_up", giveUp: 41.5 },
      "replay_give_up's giveUp is a give-up's record id, a whole number from 1",
    ],
    [
      { op: "replay_give_up", giveUp: 41, reason: "the fix runs" },
      'replay_give_up does not accept field "reason"; it takes giveUp, consumer, throughSeq',
    ],
  ] as const;
  for (const [parameters, text] of refusals) {
    await expect(run(parameters)).resolves.toEqual({
      content: [{ type: "text", text }],
      details: {},
      isError: true,
    });
  }
  expect(posted).toHaveLength(1);
  expect(minted).toHaveLength(1);
});

test("the controller's discard_give_up sends its reason and returns the daemon's answer", async () => {
  const { posted, daemon } = goldenDaemon({ "/legion/v1/intake/discard": "intake-discard.json" });
  const minted: string[] = [];
  const tool = controllerTool(daemon, minted);
  const run = (parameters: Record<string, unknown>) =>
    tool.execute("", parameters, undefined, undefined, context("ses_controller"));
  const consumer = "legion-go-LEGION-github";
  const reason = "the listener published these bodies as text, and no fix can apply them";

  const bulk = await run({ op: "discard_give_up", consumer, throughSeq: 812004, reason });
  expect(bulk.isError).toBeUndefined();
  expect(bulk.details).toEqual(daemonFixture("intake-discard.json"));
  expect(bulk.content).toEqual([{ type: "text", text: JSON.stringify(bulk.details) }]);
  const one = await run({ op: "discard_give_up", giveUp: 42, reason });
  expect(one.details).toEqual(daemonFixture("intake-discard.json"));
  expect(posted).toEqual([
    [
      "/legion/v1/intake/discard",
      { grantId: "controller-grant-1", consumer, throughSeq: 812004, reason },
    ],
    ["/legion/v1/intake/discard", { grantId: "controller-grant-1", giveUp: 42, reason }],
  ]);
  expect(minted).toEqual(["ses_controller", "ses_controller"]);
});

test("discard_give_up without a reason is refused before any call", async () => {
  const { posted, daemon } = goldenDaemon({ "/legion/v1/intake/discard": "intake-discard.json" });
  const minted: string[] = [];
  const tool = controllerTool(daemon, minted);
  const refusals = [
    [{ op: "discard_give_up", giveUp: 41 }, "discard_give_up requires reason"],
    [{ op: "discard_give_up", giveUp: 41, reason: " " }, "discard_give_up requires reason"],
    [
      { op: "discard_give_up", consumer: "legion-go-LEGION-dispatch", throughSeq: 6044896 },
      "discard_give_up requires reason",
    ],
    [
      { op: "discard_give_up", reason: "it can never apply" },
      "discard_give_up requires giveUp, or consumer and throughSeq",
    ],
  ] as const;
  for (const [parameters, text] of refusals) {
    await expect(
      tool.execute("", parameters, undefined, undefined, context("ses_controller"))
    ).resolves.toEqual({ content: [{ type: "text", text }], details: {}, isError: true });
  }
  expect(posted).toEqual([]);
  expect(minted).toEqual([]);
});

// If this test fails because it is brittle, delete it.
test("read_state with no field summarizes 92 issues under the tool's limit, naming every one", async () => {
  const state = stateOf92Issues();
  const { daemon } = recordingDaemon({ state });
  const tool = controllerTool(daemon, []);
  const result = await tool.execute(
    "",
    { op: "read_state" },
    undefined,
    undefined,
    context("ses_controller")
  );
  const [block] = result.content;
  const summary = block !== undefined && block.type === "text" ? block.text : "";

  expect(Buffer.byteLength(JSON.stringify(state), "utf8")).toBeGreaterThan(100 * 1024);
  expect(Buffer.byteLength(summary, "utf8")).toBeLessThan(30720);
  expect(summary).toContain("\nissues 92\n");
  const lines = summary.split("\n");
  for (const [key, issue] of Object.entries(state.issues)) {
    expect(lines).toContain(`${key} ${issue.phase} ${issue.status}`);
  }

  expect(summary).toContain("project INFRA boots 9 started 2026-10-30T01:02:03Z");
  expect(summary).toContain(
    "\nadmission cap 8\nactive INFRA-100 INFRA-101\nwaiting INFRA-102\nblocked INFRA-102 on INFRA-103 INFRA-104\n"
  );
  expect(summary).toContain("\ncapability subagents present\n");
  expect(summary).toContain(
    "\ncapability model-fallback open no fallback configured config capabilities.decided.model-fallback\n"
  );
  expect(summary).toContain(
    [
      "\nINFRA-100 admitted in_progress",
      "  slot 0 since 2026-10-30T00:00:00Z",
      "  gate 3 approved 2",
      "  architect idle 2026-10-30T00:00:00Z 2026-10-30T00:07:00Z",
      "  planner working 2026-10-30T00:00:00Z 2026-10-30T00:07:00Z",
      "  implementer retired 2026-10-30T00:01:00Z 2026-10-30T00:08:00Z",
      "  tester retired 2026-10-30T00:02:00Z 2026-10-30T00:09:00Z",
      "  reviewer retired 2026-10-30T00:03:00Z 2026-10-30T00:10:00Z",
      "  merger retired 2026-10-30T00:04:00Z 2026-10-30T00:11:00Z\n",
    ].join("\n")
  );
  expect(summary).toContain("\n  hold escalated\n");
  expect(summary).toContain("  gate 3 approved none\n");
  expect(summary).toContain("\nINFRA-146 done done\nINFRA-147 done done\n");
});

test("read_state with no field prints legion state's line for each repository whose read failed or that lacks an App", async () => {
  const state = legionState({
    capabilities: [{ name: "subagents", status: "present", detail: "6 agents discovered" }],
    repositories: {
      live: [
        { repo: "acme/gadgets", apps: { implement: true, review: false } },
        { repo: "acme/widgets", apps: { implement: true, review: true } },
        { repo: "other/tools", apps: { implement: false, review: true } },
        {
          repo: "sjawhar/legion",
          servedAs: "cybermonklabs/legion",
          apps: { implement: false, review: false },
        },
        { repo: "zeta/archive", readError: "GitHub answered 404 for zeta/archive" },
        {
          repo: "zeta/both",
          readError: "GitHub did not answer for zeta/both",
          apps: { implement: true, review: false },
        },
        { repo: "zeta/new" },
      ],
      withoutWebhookApp: [],
      caches: [],
    },
  });
  const { daemon } = recordingDaemon({ state });
  const result = await controllerTool(daemon, []).execute(
    "",
    { op: "read_state" },
    undefined,
    undefined,
    context("ses_controller")
  );
  const [block] = result.content;
  const summary = block !== undefined && block.type === "text" ? block.text : "";

  expect(summary).toContain(
    [
      "\ncapability subagents present",
      "repository acme/gadgets: the review App is not installed on acme/gadgets",
      "repository other/tools: the implement App is not installed on other/tools",
      "repository sjawhar/legion (served as cybermonklabs/legion): the implement and review Apps are not installed on cybermonklabs/legion",
      "repository zeta/archive: GitHub answered 404 for zeta/archive",
      "repository zeta/both: GitHub did not answer for zeta/both; the review App is not installed on zeta/both",
      "issues 0",
    ].join("\n")
  );
  expect(summary).not.toContain("acme/widgets");
  expect(summary).not.toContain("zeta/new");
});

test("read_state's summary names a step on an ancestor's basis by its gatedSteps entry, not as approved", async () => {
  const root = (key: string, designGate: unknown, gatedSteps: unknown[]) => ({
    key,
    generation: 1,
    phase: "planning",
    status: "in_progress",
    workers: {},
    designGate,
    gatedSteps,
  });
  const state = legionState({
    issues: {
      "LEGION-207": root(
        "LEGION-207",
        { artifactId: "spec-207", currentVersion: 4, approvedVersion: 4 },
        [
          {
            step: "spec",
            artifactId: "spec-207",
            currentVersion: 4,
            approvedVersion: 4,
            status: "open_on_basis",
            basis: {
              issue: "LEGION-200",
              artifactId: "spec-200",
              version: 5,
              approver: "user:alice",
              approvedAt: "2026-09-20T15:02:41Z",
            },
          },
        ]
      ),
      "LEGION-214": root(
        "LEGION-214",
        { artifactId: "spec-214", currentVersion: 2, approvedVersion: 1 },
        [
          {
            step: "spec",
            artifactId: "spec-214",
            currentVersion: 2,
            approvedVersion: 1,
            status: "pending_on_basis",
            basis: { issue: "LEGION-200", artifactId: "spec-200", version: 6, askId: "ask-200" },
          },
        ]
      ),
      "LEGION-218": root(
        "LEGION-218",
        { artifactId: "spec-218", currentVersion: 3, approvedVersion: 3 },
        [
          {
            step: "spec",
            artifactId: "spec-218",
            currentVersion: 3,
            approvedVersion: 3,
            status: "approved",
          },
        ]
      ),
    },
  });
  const { daemon } = recordingDaemon({ state });
  const result = await controllerTool(daemon, []).execute(
    "",
    { op: "read_state" },
    undefined,
    undefined,
    context("ses_controller")
  );
  const [block] = result.content;
  const summary = block !== undefined && block.type === "text" ? block.text : "";

  expect(summary).toContain(
    "\nLEGION-207 planning in_progress\n  gate 4 open_on_basis LEGION-200 5\n"
  );
  expect(summary).toContain(
    "\nLEGION-214 planning in_progress\n  gate 2 pending_on_basis LEGION-200 6\n"
  );
  expect(summary).toContain(
    "\nLEGION-218 planning in_progress\n  gate 3 approved, approved version 3"
  );
  expect(summary).not.toContain("approved 4");
  expect(summary).not.toContain("approved 1");
});

test("read_state's summary names the spec step's status word beside an approved version below the current one", async () => {
  const root = (key: string, status: string) => ({
    key,
    generation: 1,
    phase: "admitted",
    status: "in_progress",
    workers: {},
    designGate: { artifactId: `spec-${key}`, currentVersion: 8, approvedVersion: 7 },
    gatedSteps: [
      { step: "spec", artifactId: `spec-${key}`, currentVersion: 8, approvedVersion: 7, status },
    ],
  });
  const state = legionState({
    issues: {
      "LEGION-230": root("LEGION-230", "approved"),
      "LEGION-231": root("LEGION-231", "waiting"),
    },
  });
  const summary = (await summaryLinesOf(recordingDaemon({ state }).daemon)).join("\n");

  expect(summary).toContain(
    "\nLEGION-230 admitted in_progress\n  gate 8 approved, approved version 7\n"
  );
  expect(summary).toContain(
    "\nLEGION-231 admitted in_progress\n  gate 8 waiting, approved version 7"
  );
  expect(summary).not.toContain("gate 8 approved 7");
});

// If this test fails because it is brittle, delete it.
test("read_state's summary names the live trees and each held issue with its reason", async () => {
  const admissionLines = (lines: readonly string[]) =>
    lines.filter((line) => /^(active|waiting|trees|blocked|held) /.test(line));

  const golden = await summaryLinesOf(goldenDaemon({ "/legion/v1/state": "state.json" }).daemon);
  expect(admissionLines(golden)).toEqual([
    "active LEGION-208 LEGION-210 LEGION-212 LEGION-218 LEGION-219 LEGION-220 LEGION-240 LEGION-241",
    "waiting LEGION-212 LEGION-211 LEGION-216",
    "trees LEGION-208 LEGION-210 LEGION-211 LEGION-212 LEGION-215 LEGION-216 LEGION-218 LEGION-219 LEGION-240 LEGION-241",
    "blocked LEGION-209 on LEGION-210 LEGION-213",
    "blocked LEGION-216 on LEGION-210",
    "held LEGION-209 dispatch_blocker by LEGION-210 LEGION-213",
    "held LEGION-214 label_off",
    "held LEGION-215 ancestry by LEGION-208",
  ]);

  const idle = legionState({
    admission: { cap: 8, active: [], waiting: [], trees: [], blocked: [], held: [] },
  });
  expect(admissionLines(await summaryLinesOf(recordingDaemon({ state: idle }).daemon))).toEqual([
    "active (none)",
    "waiting (none)",
    "trees (none)",
  ]);

  const stripped = legionState();
  expect(stripped.admission?.trees).toBeUndefined();
  expect(admissionLines(await summaryLinesOf(recordingDaemon({ state: stripped }).daemon))).toEqual(
    ["active (none)", "waiting (none)"]
  );
});

// If this test fails because it is brittle, delete it.
test("read_state's summary prints the pause's line while the project is paused and the last pause's line while it runs", async () => {
  const pauseLines = (lines: readonly string[]) =>
    lines.filter((line) => line.startsWith("paused: ") || line.startsWith("last pause: "));

  const paused = await summaryLinesOf(
    goldenDaemon({ "/legion/v1/state": "state-paused.json" }).daemon
  );
  const pausedLine =
    "paused: pause 1 since 2126-09-22T09:18:00Z by the controller (session ses_controller): " +
    "the model provider is refusing every turn; waits on no claim; holds 2 rows";
  expect(pauseLines(paused)).toEqual([pausedLine]);
  expect(
    pauseLines(await summaryLinesOf(goldenDaemon({ "/legion/v1/state": "state.json" }).daemon))
  ).toEqual([]);

  const running = await summaryLinesOf(
    goldenDaemon({ "/legion/v1/state": "state-last-pause.json" }).daemon
  );
  expect(pauseLines(running)).toEqual([
    "last pause: pause 1 since 2026-11-15T09:00:00Z by the operator: " +
      "the model provider is refusing every turn; " +
      "ended 2026-11-15T09:41:30Z by the controller (session ses_controller)",
  ]);

  const unpaused = await summaryLinesOf(recordingDaemon({ state: legionState() }).daemon);
  expect(pauseLines(unpaused)).toEqual([]);

  const pause = {
    id: 9,
    since: "2026-11-16T08:00:00Z",
    by: { kind: "operator" },
    reason: "a provider outage",
  };
  const settled = legionState({ paused: { ...pause, waitsOn: [], held: [] } });
  expect(pauseLines(await summaryLinesOf(recordingDaemon({ state: settled }).daemon))).toEqual([
    "paused: pause 9 since 2026-11-16T08:00:00Z by the operator: a provider outage; " +
      "waits on no claim; holds no row",
  ]);
  const waiting = legionState({
    paused: {
      ...pause,
      waitsOn: [
        {
          claim: "legion-infra-infra-100-architect",
          issue: "INFRA-100",
          role: "architect",
          askedAt: "2026-11-16T08:00:00Z",
        },
        {
          claim: "legion-infra-infra-101-tester",
          issue: "INFRA-101",
          role: "tester",
          askedAt: "2026-11-16T08:00:00Z",
        },
        {
          claim: "legion-infra-infra-102-implementer-2",
          issue: "INFRA-102",
          role: "implementer",
          askedAt: "2026-11-16T08:00:00Z",
        },
      ],
      held: [{ id: 41, kind: "notice", issue: "INFRA-100", waitedSeconds: 30 }],
    },
  });
  expect(pauseLines(await summaryLinesOf(recordingDaemon({ state: waiting }).daemon))).toEqual([
    "paused: pause 9 since 2026-11-16T08:00:00Z by the operator: a provider outage; " +
      "waits on 3 claims — INFRA-100 architect, INFRA-101 tester, " +
      "INFRA-102 implementer (claim legion-infra-infra-102-implementer-2); holds 1 row",
  ]);
});

// If this test fails because it is brittle, delete it.
test("read_state's summary counts the wakes the pacing holds and says when the earliest is due, or that the daemon served no count", async () => {
  const wakesLines = (lines: readonly string[]) =>
    lines.filter((line) => line.startsWith("wakes waiting"));

  const unsaid = wakesLines(await summaryLinesOf(recordingDaemon({ state: legionState() }).daemon));
  expect(unsaid).toHaveLength(1);
  const [unserved = ""] = unsaid;
  expect(unserved).not.toMatch(/^wakes waiting \d/);
  expect(unserved).toContain("wakesWaiting");
  expect(unserved).toMatch(/\b53\b/);

  const none = legionState({ wakesWaiting: [] });
  expect(wakesLines(await summaryLinesOf(recordingDaemon({ state: none }).daemon))).toEqual([
    "wakes waiting 0",
  ]);

  const wave = legionState({
    admission: {
      cap: 8,
      active: ["INFRA-100", "INFRA-101"],
      waiting: ["INFRA-102"],
      blocked: [{ issue: "INFRA-102", blockedBy: ["INFRA-103"] }],
    },
    capabilities: [{ name: "subagents", status: "present", detail: "6 agents discovered" }],
    wakesWaiting: [
      {
        claim: "legion-infra-infra-100-architect",
        issue: "INFRA-100",
        role: "architect",
        kind: "catch-up",
        dueAt: "2026-11-16T08:00:23Z",
      },
      {
        claim: "legion-infra-infra-100-implementer",
        issue: "INFRA-100",
        role: "implementer",
        kind: "launch",
        dueAt: "2026-11-16T08:00:08.5Z",
      },
      {
        claim: "legion-infra-infra-101-tester",
        issue: "INFRA-101",
        role: "tester",
        kind: "plugin-refresh",
        dueAt: "2026-11-16T08:00:08Z",
      },
    ],
  });
  const waiting = await summaryLinesOf(recordingDaemon({ state: wave }).daemon);
  const waitingLine = "wakes waiting 3 next 2026-11-16T08:00:08Z";
  expect(wakesLines(waiting)).toEqual([waitingLine]);

  const golden = await summaryLinesOf(goldenDaemon({ "/legion/v1/state": "state.json" }).daemon);
  expect(wakesLines(golden)).toEqual(["wakes waiting 3 next 2126-09-22T09:17:56Z"]);
});

test("read_state's summary names a blocked_by cycle on its blocked line", async () => {
  const state = legionState({
    admission: {
      cap: 2,
      active: [],
      waiting: [],
      blocked: [
        { issue: "INFRA-100", blockedBy: ["INFRA-101"] },
        { issue: "INFRA-101", blockedBy: ["INFRA-100"], cycle: "INFRA-100" },
      ],
    },
  });
  const lines = await summaryLinesOf(recordingDaemon({ state }).daemon);
  expect(lines.filter((line) => line.startsWith("blocked "))).toEqual([
    "blocked INFRA-100 on INFRA-101",
    "blocked INFRA-101 on INFRA-100 cycle INFRA-100",
  ]);
  expect(lines[0]).toContain("[cycle <issue>]");
});

test("read_state's summary prints a slots line that counts its P0 holders, and slots in use above the cap", async () => {
  const line =
    "slots: 160 of 157 in use (3 P0): 100 working (oldest 2026-11-20T09:00Z), 1 stopped, 0 person, 0 issue, 59 idle (oldest 2026-11-20T08:00Z). Started work without a slot: 0 wait only for a slot, 0 in all. No issue waits for a slot.";
  const state = legionState({
    admission: {
      cap: 157,
      p0Holders: 3,
      p0Bound: { bound: null },
      active: [],
      waiting: [],
      blocked: [],
      slots: {
        inUse: 160,
        cap: 157,
        p0: 3,
        working: { count: 100, oldest: "2026-11-20T09:00:00Z" },
        stopped: { count: 1 },
        person: { count: 0 },
        issue: { count: 0 },
        idle: { count: 59, oldest: "2026-11-20T08:00:00Z" },
        waitOnlyForSlot: { count: 0 },
        startedWithoutSlot: { count: 0 },
        belowFirstWaiting: { count: 0 },
        line,
      },
    },
  });
  expect(state.admission?.slots?.p0).toBe(3);

  const { daemon } = recordingDaemon({ state });
  const lines = await summaryLinesOf(daemon);
  const capLine = lines.indexOf("admission cap 157");
  expect(capLine).toBeGreaterThan(0);
  expect(lines[capLine + 1]).toBe(line);
  expect(lines[capLine + 1]).toContain("160 of 157 in use (3 P0):");
  expect(lines[capLine + 2]).toBe("p0 holders 3 bound none");
  expect(lines.filter((each) => each.startsWith("slots: "))).toEqual([line]);
  const printedP0 = Number(/in use \((\d+) P0\)/.exec(lines[capLine + 1] ?? "")?.[1]);
  expect(state.admission?.p0Holders).toBe(printedP0);
  expect(state.admission?.slots?.p0).toBe(printedP0);
});

// If this test fails because it is brittle, delete it.
test("the read_state summary prints each consumer's open give-ups and their newest sequence, or that the daemon served none", async () => {
  const giveUpLines = (lines: readonly string[]) =>
    lines.filter((line) => line.startsWith("intake give-ups"));

  const golden = await summaryLinesOf(goldenDaemon({ "/legion/v1/state": "state.json" }).daemon);
  expect(giveUpLines(golden)).toEqual([
    "intake give-ups legion-go-LEGION-dispatch open 2 newest seq 6044896",
    "intake give-ups legion-go-LEGION-github open 1 newest seq 812004",
  ]);
  expect(golden[0]).toContain(
    "intake give-ups <consumer> open <count> newest seq <stream sequence>"
  );

  const none = await summaryLinesOf(
    goldenDaemon({ "/legion/v1/state": "state-stage3.json" }).daemon
  );
  expect(giveUpLines(none)).toEqual(["intake give-ups (none)"]);

  const unsaid = giveUpLines(
    await summaryLinesOf(recordingDaemon({ state: legionState() }).daemon)
  );
  expect(unsaid).toHaveLength(1);
  const [unserved = ""] = unsaid;
  expect(unserved).not.toBe("intake give-ups (none)");
  expect(unserved).not.toMatch(/ open \d+ newest seq \d+$/);
  expect(unserved).toContain("intakeGiveUps");
  expect(unserved).toMatch(/\b228\b/);
});

// If this test fails because it is brittle, delete it.
test("read_state's filters answer full records, and name what they cannot select", async () => {
  const state = stateOf92Issues();
  const { daemon } = recordingDaemon({ state });
  const tool = controllerTool(daemon, []);
  const run = (parameters: Record<string, unknown>) =>
    tool.execute("", parameters, undefined, undefined, context("ses_controller"));

  await expect(run({ op: "read_state", issue: "INFRA-101" })).resolves.toEqual({
    content: [
      {
        type: "text",
        text: JSON.stringify({ issues: { "INFRA-101": state.issues["INFRA-101"] } }),
      },
    ],
    details: { issues: { "INFRA-101": state.issues["INFRA-101"] } },
  });
  await expect(
    run({ op: "read_state", issues: ["INFRA-101", "INFRA-130"] })
  ).resolves.toMatchObject({
    details: {
      issues: { "INFRA-101": state.issues["INFRA-101"], "INFRA-130": state.issues["INFRA-130"] },
    },
  });
  const reviewing = Object.fromEntries(
    Object.entries(state.issues).filter(([, issue]) => issue.phase === "reviewing")
  );
  expect(Object.keys(reviewing).length).toBeGreaterThan(1);
  await expect(run({ op: "read_state", phase: "reviewing" })).resolves.toMatchObject({
    details: { issues: reviewing },
  });
  await expect(run({ op: "read_state", settings: true })).resolves.toMatchObject({
    details: { settings: state.settings },
  });

  const refusals = [
    [{ op: "read_state", issue: "INFRA-999" }, "The daemon has no record for INFRA-999"],
    [
      { op: "read_state", issues: ["INFRA-998", "INFRA-999"] },
      "The daemon has no record for INFRA-998, INFRA-999",
    ],
    [
      { op: "read_state", issue: "INFRA-101", settings: true },
      "read_state takes one of issue, issues, phase, settings, not issue and settings",
    ],
    [{ op: "read_state", phase: "nowhere" }, `read_state's phase is one of ${LEGION_PHASES[0]}`],
    [{ op: "read_state", settings: false }, "read_state's settings is true"],
    [{ op: "read_state", issues: "INFRA-101" }, "read_state's issues is a list of issue keys"],
  ] as const;
  for (const [parameters, message] of refusals) {
    const result = await run(parameters);
    expect(result.isError).toBe(true);
    expect(result.content).toEqual([{ type: "text", text: expect.stringContaining(message) }]);
  }
});
