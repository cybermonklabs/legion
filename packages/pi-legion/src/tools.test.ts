import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { type LegionRole, type LegionStepRole, roleToken } from "@legion/contracts";
import { daemonContract } from "@legion/contracts/daemon-contract";
import {
  LEGION_PHASES,
  LEGION_WORKFLOW_PHASES,
  type LegionPhase,
  LegionProjectP0BoundClearRequest,
  LegionProjectP0BoundRequest,
  type LegionState,
  LegionStateResponse,
} from "@legion/contracts/legion-api";
import { bearerCredential } from "@legion/envoy-client/bearer";
import {
  DispatchClient,
  RUN_REPORT_PULL_IDENTITY_UNAVAILABLE,
} from "@legion/envoy-client/dispatch-http";
import { fakeDispatchFetch } from "@legion/envoy-client/test/fake-dispatch";
import {
  createLegionDaemonClient,
  LegionDaemonApiError,
  type LegionDaemonClient,
} from "@legion/pi-shared/daemon-client";
import {
  findHandoffReport,
  type HandoffRecordFields,
  type HandoffReporter,
  type JjRunner,
} from "@legion/pi-shared/handoff-record";
import { phaseOpParameters } from "@legion/pi-shared/legion-phase-ops";
import type { PiApi, RegisteredTool, SessionContext } from "@legion/pi-shared/pi-types";
import { withImageManifest } from "@legion/pi-shared/test/image-manifest";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { z } from "zod";
import { TaskReportStore } from "../../pi-shared/src/task-report-store";
import pkg from "../package.json";
import { createLegionTool, type DocumentRegistrationClient, type LegionToolSession } from "./tools";

const PLUGIN_CONTRACT = daemonContract(pkg, import.meta.dir);
const reportState = temporaryDirectories("pi-legion-task-report");

function context(sessionId = "ses_208"): SessionContext {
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

const noDispatch = async (): Promise<DispatchClient> => {
  throw new Error("no Dispatch read expected");
};

const noControllerGrant = async (sessionId: string): Promise<never> => {
  throw new Error(`no controller grant expected for ${sessionId}`);
};

const noHandoffReport = async (
  issue: HandoffRecordFields,
  role: LegionStepRole
): Promise<never> => {
  throw new Error(`no handoff report expected for the ${role} at ${issue.phase}`);
};

const noBranchHead = async (): Promise<string> => {
  throw new Error("branchHead is not expected in this test");
};

const CLAIM_SECRET = fixtureSecret("claim");
const DISPATCH_TOKEN = fixtureSecret("dispatch");

const CONTROLLER_READER = {
  claimToken: "legion-legion-controller",
  secret: fixtureSecret("ctl"),
};
const CONTROLLER_SESSION: LegionToolSession = {
  kind: "controller",
  sessionID: "ses_controller",
  reader: CONTROLLER_READER,
};

function claimSession(role: LegionRole, issue = "LEGION-208"): LegionToolSession {
  return {
    kind: role === "architect" ? "architect" : "phase-worker",
    role,
    sessionID: "ses_208",
    tree: "LEGION-208",
    issue,
    secret: CLAIM_SECRET,
    claimToken: roleToken("omp", issue, role),
    generation: 1,
  };
}

function recordingDaemon(options: {
  readonly state?: unknown;
  readonly answers?: Readonly<Record<string, unknown>>;
  readonly daemonContract?: number;
  readonly completionPhases?: Readonly<Record<string, LegionPhase>>;
}) {
  const calls: Array<readonly [string, object | undefined]> = [];
  const routes = [
    "phaseBackward",
    "signOff",
    "reportDefect",
    "withdrawDefect",
    "rootClose",
    "planRegister",
    "freshSession",
    "compact",
    "stopAgent",
    "retryAgent",
    "issuePodUpdate",
    "intakeReplay",
    "intakeDiscard",
    "handoffComplete",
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
    record: async (issue: string, reading?: { readonly claim?: string }) => {
      const claim = reading?.claim;
      calls.push(["record", claim === undefined ? { issue } : { issue, claim }]);
      const state = (options.state ?? { issues: {} }) as { issues: Record<string, object> };
      const held = state.issues[issue];
      const completionPhase = claim === undefined ? undefined : options.completionPhases?.[claim];
      return held === undefined || completionPhase === undefined
        ? held
        : { ...held, completionPhase };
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

const EVERY_SESSION: readonly LegionToolSession[] = [
  claimSession("architect"),
  claimSession("architect", "LEGION-209"),
  ...(["planner", "implementer", "tester", "reviewer", "merger"] as const).map((role) =>
    claimSession(role)
  ),
  CONTROLLER_SESSION,
];

const toolFor = (active: LegionToolSession) =>
  createLegionTool({
    pi,
    daemon: recordingDaemon({}).daemon,
    controllerGrant: noControllerGrant,
    onUpdateAnswered: () => undefined,
    handoffReport: noHandoffReport,
    branchHead: noBranchHead,
    dispatch: noDispatch,
    session: () => active,
  });

test("the Legion tool tells a worker when an ordinary failure reruns its step", () => {
  const { description } = toolFor(claimSession("tester"));
  expect(description).toContain(
    "Without `return_to`, an ordinary failure returns to the earliest implementation step before the failed step. If there is none, the failed step runs again."
  );
});

test("the Legion tool tells a planner how to link subordinate plan tasks before completion", () => {
  const { description } = toolFor(claimSession("planner"));
  expect(description).toContain(
    "Before completing as a planner, put your `plan_task` blocks in `plan.md` under the owner's task block."
  );
  expect(description).toContain(
    "Set each block's `parent` to `dispatch://<issue>/artifact/plan-md#b-<task>`."
  );
});

test("the Legion tool omits guidance for the retired rerun_child operation", () => {
  const { description } = toolFor(claimSession("architect"));
  expect(description).not.toContain("rerun_child");
});

test("the Legion tool tells a controller that a pod update asks no role and has no bound", () => {
  const { description } = toolFor(CONTROLLER_SESSION);
  expect(description).toContain("Legion asks no role to answer.");
  expect(description).toContain(
    "The round replaces the pod once nothing holds it, with no time limit"
  );
  expect(description).not.toContain("update-stalled");
  expect(description).not.toContain("its bound");
});

test("the schema exposed to Oh My Pi includes the phase operation fields", () => {
  const schema = z.toJSONSchema(toolFor(claimSession("implementer")).parameters as z.ZodType);
  const fields = Object.keys(schema.properties ?? {});
  expect(fields).toContain("wake_at");
  expect(fields).toContain("look_id");
  for (const field of Object.keys(phaseOpParameters(z))) expect(fields).toContain(field);
});

test.each(["pushed", "merged"] as const)(
  "Oh My Pi reports a bound implementer's %s head from the assigned copy",
  async (delivery) => {
    const { calls, daemon } = recordingDaemon({});
    const run = "00000000-0000-4000-8000-000000000001";
    const binding = "00000000-0000-4000-8000-000000000002";
    const env = {
      LEGION_ISSUE: "LEGION-208",
      LEGION_WORKSPACE: "/state/workspaces/acme/widgets/legion-208",
      DISPATCH_STATE_DIR: reportState(),
    };
    const report = JSON.stringify({ head: "a".repeat(40) });
    const receipt = {
      id: "00000000-0000-4000-8000-000000000003",
      issue: env.LEGION_ISSUE,
      run,
      launch: 1,
      session: "ses_208",
      summary: "Implemented.",
      body: report,
      status: "accepted",
    };
    const posted: unknown[] = [];
    const fetchReport = (async (input, init) => {
      posted.push([
        init?.method,
        new URL(input.toString()).pathname,
        typeof init?.body === "string" ? JSON.parse(init.body) : undefined,
      ]);
      return Response.json(receipt);
    }) as typeof fetch;
    const tool = createLegionTool({
      pi,
      daemon,
      env,
      controllerGrant: noControllerGrant,
      onUpdateAnswered: () => undefined,
      handoffReport: (issue, role, given) =>
        findHandoffReport({
          ...issue,
          env,
          role,
          ...(given === undefined ? {} : { report: given }),
          jj: async (args, cwd) => {
            expect(cwd).toBe("/state/workspaces/acme/widgets/legion-208.part");
            const rev = args[args.indexOf("-r") + 1];
            if (rev === "@-") return "a".repeat(40);
            expect(rev).toContain(
              'remote_bookmarks(exact:"legion/LEGION-208.part", exact:"origin")'
            );
            if (delivery === "pushed") return "a".repeat(40);
            return "";
          },
        }),
      branchHead: noBranchHead,
      dispatch: async () =>
        new DispatchClient("http://dispatch.test", bearerCredential("session-token"), fetchReport),
      session: () => claimSession("implementer"),
    });
    const schema = tool.parameters as z.ZodType<Record<string, unknown>>;
    const input = {
      op: "handoff_complete",
      summary: receipt.summary,
      report,
      task_report: {
        run,
        launch: 1,
        binding_id: binding,
        report_write_route: "reports",
        phase: "implementing",
        branch: "legion/LEGION-208.part",
        ...(delivery === "merged"
          ? { pull_request: { state: "merged", head: "a".repeat(40) } }
          : {}),
      },
    };
    const wrong = await tool.execute(
      "",
      schema.parse({
        ...input,
        ...(delivery === "merged"
          ? {
              task_report: {
                ...input.task_report,
                pull_request: { state: "merged", head: "b".repeat(40) },
              },
            }
          : { report: JSON.stringify({ head: "b".repeat(40) }) }),
      }),
      undefined,
      undefined,
      context()
    );
    expect(wrong).toHaveProperty("isError", true);
    expect(wrong.content[0]).toMatchObject({
      text: expect.stringContaining(
        delivery === "merged"
          ? `merged at ${"b".repeat(40)}`
          : `workspace stands on, ${"a".repeat(40)}`
      ),
    });
    expect(posted).toEqual([]);
    expect(tool.description).toContain("When the assignment calls for a pull request");
    const result = await tool.execute("", schema.parse(input), undefined, undefined, context());
    expect(result.details).toEqual(receipt);
    expect(posted).toEqual([
      [
        "PUT",
        `/api/v2/issues/LEGION-208/runs/${run}/reports`,
        {
          launch: 1,
          binding_id: binding,
          summary: "Implemented.",
          commit: "a".repeat(40),
          body: report,
        },
      ],
    ]);
    expect(calls).toEqual([]);
  }
);

test("Oh My Pi publishes a wait notice from its handoff tool's report sender", async () => {
  const { daemon } = recordingDaemon({});
  const env = { DISPATCH_STATE_DIR: reportState() };
  const run = "00000000-0000-4000-8000-000000000001";
  const binding = "00000000-0000-4000-8000-000000000002";
  const issue = "LEGION-208";
  const session = "ses_208";
  const summary = "Implemented.";
  const pull = { repository: "acme/widgets", number: 16 };
  const head = "a".repeat(40);
  const report = JSON.stringify({ head, pull_request: pull });
  new TaskReportStore(env, session).save(
    [session, issue, run, 1, binding, null],
    "reports",
    JSON.stringify({ summary, report }),
    { launch: 1, binding_id: binding, summary, commit: head, body: report, pull_request: pull },
    Date.now() - 10 * 60_000
  );
  const receipt = {
    id: "00000000-0000-4000-8000-000000000003",
    issue,
    run,
    launch: 1,
    session,
    summary,
    body: report,
    status: "accepted",
  };
  const notices: unknown[] = [];
  let attempts = 0;
  const fetchReport = (async (_input, _init) => {
    if (attempts++ > 0) return Response.json(receipt);
    return Response.json(
      { code: RUN_REPORT_PULL_IDENTITY_UNAVAILABLE, error: "Waiting for pull request identity." },
      { status: 503 }
    );
  }) as typeof fetch;
  const tool = createLegionTool({
    pi,
    daemon,
    env,
    controllerGrant: noControllerGrant,
    onUpdateAnswered: () => undefined,
    handoffReport: noHandoffReport,
    branchHead: noBranchHead,
    dispatch: async () =>
      new DispatchClient("http://dispatch.test", bearerCredential("session-token"), fetchReport),
    session: () => claimSession("implementer", issue),
    restartClock: { sleep: async () => undefined },
    publishWait: async (notice) => {
      notices.push(notice);
      return {};
    },
  });
  const result = await tool.execute(
    "",
    {
      op: "handoff_complete",
      summary,
      report,
      task_report: {
        run,
        launch: 1,
        binding_id: binding,
        phase: "implementing",
        report_write_route: "reports",
      },
    },
    undefined,
    undefined,
    context(session)
  );
  expect(result.details).toEqual(receipt);
  expect(notices).toEqual([
    expect.objectContaining({
      issue,
      sourceSessionID: session,
      message: expect.stringContaining("acme/widgets#16"),
    }),
  ]);
});

test("Oh My Pi completes a bound retro through Dispatch with its plan rating", async () => {
  const { calls, daemon } = recordingDaemon({});
  const run = "00000000-0000-4000-8000-000000000091";
  const binding = "00000000-0000-4000-8000-000000000092";
  const receipt = {
    id: "00000000-0000-4000-8000-000000000093",
    issue: "LEGION-208",
    run,
    launch: 1,
    session: "ses_208",
    summary: "Reviewed the plan.",
    body: "",
    status: "accepted",
    rating: 4,
    rating_reason: "The reviewer found the missing case.",
  };
  const active = claimSession("implementer");
  if (active.kind !== "phase-worker") throw new Error("expected a worker fixture");
  const posted: unknown[] = [];
  const fetchReport = (async (input, init) => {
    posted.push([init?.method, new URL(input.toString()).pathname, JSON.parse(String(init?.body))]);
    return Response.json(receipt);
  }) as typeof fetch;
  const tool = createLegionTool({
    pi,
    daemon,
    env: { DISPATCH_STATE_DIR: reportState() },
    controllerGrant: noControllerGrant,
    onUpdateAnswered: () => undefined,
    handoffReport: noHandoffReport,
    branchHead: noBranchHead,
    dispatch: async () =>
      new DispatchClient("http://dispatch.test", bearerCredential("session-token"), fetchReport),
    session: () => ({ ...active, role: "retro" }),
  });
  const schema = tool.parameters as z.ZodType<Record<string, unknown>>;
  const input = schema.parse({
    op: "handoff_complete",
    summary: receipt.summary,
    task_report: {
      run,
      launch: 1,
      binding_id: binding,
      phase: "step",
      report_write_route: "reports",
    },
    plan_rating: receipt.rating,
    plan_reason: receipt.rating_reason,
  });
  const result = await tool.execute("", input, undefined, undefined, context());
  expect(result.details).toEqual(receipt);
  expect(posted).toEqual([
    [
      "PUT",
      `/api/v2/issues/LEGION-208/runs/${run}/reports`,
      {
        launch: 1,
        binding_id: binding,
        summary: receipt.summary,
        rating: 4,
        rating_reason: receipt.rating_reason,
      },
    ],
  ]);
  expect(calls).toEqual([]);
});

const rootRecord = (completionRetroReport: boolean) => ({
  issues: {
    "LEGION-208": {
      key: "LEGION-208",
      phase: "merging",
      completionPhase: "merging",
      completionRetroReport,
    },
  },
});

test("a root architect's handoff_complete whose record says its claim serves no retro is refused, rated or not", async () => {
  const refusal =
    "handoff_complete is not available to a root architect session but for the retro it does as the owner of a task that merges with no implementation step: its completion of the phase retro, where the daemon's record names that phase for this claim, or its report of a retro the record says this claim serves, sent with no check_opened_at";
  for (const parameters of [
    { summary: "Done." },
    { summary: "Retro done.", plan_rating: 4, plan_reason: "The plan fit the work." },
  ]) {
    const { calls, daemon } = recordingDaemon({ state: rootRecord(false) });
    const root = createLegionTool({
      pi,
      daemon,
      controllerGrant: noControllerGrant,
      onUpdateAnswered: () => undefined,
      handoffReport: async () => ({ commit: "c".repeat(40) }),
      branchHead: noBranchHead,
      dispatch: noDispatch,
      session: () => claimSession("architect"),
    });
    await expect(
      root.execute("", { op: "handoff_complete", ...parameters }, undefined, undefined, context())
    ).resolves.toEqual({
      content: [{ type: "text", text: refusal }],
      details: {},
      isError: true,
    });
    expect(calls.map(([name]) => name)).toEqual(["record"]);
  }
});

test("a root architect's retro report, rated or not, is posted to the daemon with no commit", async () => {
  for (const rating of [{}, { plan_rating: 4, plan_reason: "The plan fit the work." }]) {
    const { calls, daemon } = recordingDaemon({ state: rootRecord(true) });
    const tool = createLegionTool({
      pi,
      daemon,
      controllerGrant: noControllerGrant,
      onUpdateAnswered: () => undefined,
      handoffReport: async () => ({ commit: "c".repeat(40) }),
      branchHead: noBranchHead,
      dispatch: noDispatch,
      session: () => claimSession("architect"),
    });
    const answer = await tool.execute(
      "",
      { op: "handoff_complete", summary: "Retro done.", ...rating },
      undefined,
      undefined,
      context()
    );
    expect(answer).toMatchObject({ details: {} });
    expect(calls.find(([name]) => name === "handoffComplete")?.[1]).toEqual({
      grantId: "grant-208",
      summary: "Retro done.",
      verdict: "",
      ...("plan_rating" in rating ? { planRating: 4, planReason: "The plan fit the work." } : {}),
    });
  }
});

// If this test fails because it is brittle, delete it.
test("the legion tool exposes only the workflow operations each role owns", async () => {
  const state = {
    issues: { "LEGION-208": { key: "LEGION-208", phase: "held" } },
  };
  const { calls, daemon } = recordingDaemon({ state });
  const run = async (session: LegionToolSession, parameters: Record<string, unknown>) =>
    createLegionTool({
      pi,
      daemon,
      controllerGrant: noControllerGrant,
      onUpdateAnswered: () => undefined,
      handoffReport: noHandoffReport,
      branchHead: noBranchHead,
      dispatch: treeDispatch().dispatch,
      session: () => session,
    }).execute("", parameters, undefined, undefined, context());
  const architect = claimSession("architect");
  const worker = claimSession("implementer");
  const phaseWorkerTool = createLegionTool({
    pi,
    daemon,
    controllerGrant: noControllerGrant,
    onUpdateAnswered: () => undefined,
    handoffReport: noHandoffReport,
    branchHead: noBranchHead,
    dispatch: noDispatch,
    session: () => worker,
  });

  await expect(run(architect, { op: "sign_off", issue: "LEGION-208" })).resolves.toMatchObject({
    details: {},
  });
  expect(calls).toEqual([
    [
      "grant",
      { sessionId: "ses_208", secret: CLAIM_SECRET, tree: "LEGION-208", issue: "LEGION-208" },
    ],
    ["signOff", { grantId: "grant-208", issue: "LEGION-208" }],
  ]);
  expect(
    (phaseWorkerTool.parameters as z.ZodType).safeParse({
      op: "request_backward_move",
      to: "integrating",
      reason: "test failed",
    }).success
  ).toBeFalse();

  await expect(
    run(worker, { op: "request_backward_move", to: "implementing", reason: "test failed" })
  ).resolves.toMatchObject({ details: {} });
  expect(calls.at(-1)).toEqual([
    "phaseBackward",
    { grantId: "grant-208", to: "implementing", reason: "test failed" },
  ]);
  await expect(
    run(worker, {
      op: "request_backward_move",
      to: "implementing",
      reason: "test failed",
      issue: "LEGION-208",
    })
  ).resolves.toMatchObject({ details: {} });
  expect(calls.at(-1)).toEqual([
    "phaseBackward",
    { grantId: "grant-208", to: "implementing", reason: "test failed" },
  ]);
  const beforeRefusedMove = calls.length;
  await expect(
    run(worker, {
      op: "request_backward_move",
      to: "implementing",
      reason: "test failed",
      issue: "LEGION-209",
    })
  ).resolves.toMatchObject({
    isError: true,
    content: [
      {
        type: "text",
        text: expect.stringContaining(
          "a phase worker moves only its own issue LEGION-208, not LEGION-209"
        ),
      },
    ],
  });
  await expect(
    run(architect, { op: "request_backward_move", to: "testing", reason: "the proof is thin" })
  ).resolves.toMatchObject({
    isError: true,
    content: [
      { type: "text", text: expect.stringContaining("request_backward_move requires issue") },
    ],
  });
  expect(calls).toHaveLength(beforeRefusedMove);
  await expect(
    run(architect, {
      op: "request_backward_move",
      to: "testing",
      reason: "the proof is thin",
      issue: "LEGION-209",
    })
  ).resolves.toMatchObject({ details: {} });
  expect(calls.at(-1)).toEqual([
    "phaseBackward",
    { grantId: "grant-208", to: "testing", reason: "the proof is thin", issue: "LEGION-209" },
  ]);
  await expect(run(architect, { op: "sign_off", issue: "LEGION-208" })).resolves.toMatchObject({
    details: {},
  });
  expect(calls.at(-1)).toEqual(["signOff", { grantId: "grant-208", issue: "LEGION-208" }]);
  await expect(
    run(architect, { op: "close_root", issue: "LEGION-208", reason: "no change" })
  ).resolves.toMatchObject({ details: {} });
  expect(calls.at(-1)).toEqual([
    "rootClose",
    { grantId: "grant-208", issue: "LEGION-208", reason: "no change" },
  ]);
  await expect(run(architect, { op: "close_root", issue: "LEGION-208" })).resolves.toMatchObject({
    isError: true,
  });
  await expect(run(architect, { op: "read_record", issue: "LEGION-208" })).resolves.toMatchObject({
    details: { record: state.issues["LEGION-208"] },
  });
  for (const op of ["sign_off", "close_root"]) {
    await expect(run(worker, { op, issue: "LEGION-208" })).resolves.toMatchObject({
      isError: true,
    });
  }
  for (const session of [architect, worker]) {
    await expect(run(session, { op: "read_state" })).resolves.toMatchObject({
      isError: true,
      content: [
        {
          type: "text",
          text: `read_state is not available to ${session.kind === "architect" ? "an" : "a"} ${session.kind} session`,
        },
      ],
    });
    await expect(run(session, { op: "replace_pod", issue: "LEGION-208" })).resolves.toMatchObject({
      isError: true,
      content: [
        {
          type: "text",
          text: `replace_pod is not available to ${session.kind === "architect" ? "an" : "a"} ${session.kind} session`,
        },
      ],
    });
  }
  await expect(run(architect, { op: "spawn_worker", issue: "LEGION-208" })).resolves.toMatchObject({
    isError: true,
  });
});

test("architect legion refuses retry_or_escalate without contacting the daemon", async () => {
  const accepted = { status: 200, body: {} };
  const { posted, daemon } = goldenDaemon({
    "/legion/v1/grants": "grant.json",
    "/legion/v1/escalations": accepted,
    "/legion/v1/phase/retry": accepted,
  });
  const tool = createLegionTool({
    pi,
    daemon,
    controllerGrant: noControllerGrant,
    onUpdateAnswered: () => undefined,
    handoffReport: noHandoffReport,
    branchHead: noBranchHead,
    dispatch: noDispatch,
    session: () => claimSession("architect"),
  });
  const ctx = context();

  const reason = "The worker reached its restart limit.";
  await expect(
    tool.execute("", { op: "escalate", reason }, undefined, undefined, ctx)
  ).resolves.toMatchObject({ details: {} });
  expect(posted).toEqual([
    [
      "/legion/v1/grants",
      { sessionId: "ses_208", secret: CLAIM_SECRET, tree: "LEGION-208", issue: "LEGION-208" },
    ],
    [
      "/legion/v1/escalations",
      { grantId: "grant-for-one-command", requestId: expect.any(String), reason },
    ],
  ]);

  const before = posted.length;
  const retired = await tool.execute(
    "",
    { op: "retry_or_escalate", issue: "LEGION-208", decision: "retry" },
    undefined,
    undefined,
    ctx
  );
  expect(posted.slice(before).map(([route]) => route)).toEqual([]);
  expect(retired.isError).toBe(true);
});

test("architect legion refuses stop_task without contacting the daemon", async () => {
  const { posted, daemon } = goldenDaemon({
    "/legion/v1/grants": "grant.json",
    "/legion/v1/tasks/stop": "task-stop.json",
  });
  const tool = createLegionTool({
    pi,
    daemon,
    controllerGrant: noControllerGrant,
    onUpdateAnswered: () => undefined,
    handoffReport: noHandoffReport,
    branchHead: noBranchHead,
    dispatch: noDispatch,
    session: () => claimSession("architect"),
  });

  const retired = await tool.execute(
    "",
    { op: "stop_task", issue: "LEGION-208", task: "a" },
    undefined,
    undefined,
    context()
  );

  expect(posted.map(([route]) => route)).toEqual([]);
  expect(retired).toMatchObject({
    isError: true,
    content: [{ type: "text", text: "stop_task is not available to an architect session" }],
  });
});

// If this test fails because it is brittle, delete it.
test("sign_off and request_backward_move send the task they name", async () => {
  const { calls, daemon } = recordingDaemon({});
  const run = async (parameters: Record<string, unknown>) =>
    createLegionTool({
      pi,
      daemon,
      controllerGrant: noControllerGrant,
      onUpdateAnswered: () => undefined,
      handoffReport: noHandoffReport,
      branchHead: noBranchHead,
      dispatch: noDispatch,
      session: () => claimSession("architect"),
    }).execute("", parameters, undefined, undefined, context());

  await expect(run({ op: "sign_off", issue: "LEGION-208", task: "a" })).resolves.toMatchObject({
    details: {},
  });
  expect(calls.at(-1)).toEqual([
    "signOff",
    { grantId: "grant-208", issue: "LEGION-208", task: "a" },
  ]);
  await expect(
    run({
      op: "request_backward_move",
      issue: "LEGION-208",
      to: "implementing",
      reason: "needs another pass",
      task: "b",
    })
  ).resolves.toMatchObject({ details: {} });
  expect(calls.at(-1)).toEqual([
    "phaseBackward",
    {
      grantId: "grant-208",
      to: "implementing",
      reason: "needs another pass",
      issue: "LEGION-208",
      task: "b",
    },
  ]);
  await expect(run({ op: "sign_off", issue: "LEGION-208" })).resolves.toMatchObject({
    details: {},
  });
  expect(calls.at(-1)).toEqual(["signOff", { grantId: "grant-208", issue: "LEGION-208" }]);

  const before = calls.length;
  await expect(run({ op: "sign_off", issue: "LEGION-208", task: " " })).resolves.toMatchObject({
    isError: true,
    content: [{ type: "text", text: "sign_off requires task" }],
  });
  expect(calls).toHaveLength(before);
});

test("architect operations refuse unknown fields before minting a grant and name the fields they take", async () => {
  const { calls, daemon } = recordingDaemon({});
  const tool = createLegionTool({
    pi,
    daemon,
    controllerGrant: noControllerGrant,
    onUpdateAnswered: () => undefined,
    handoffReport: noHandoffReport,
    branchHead: noBranchHead,
    dispatch: noDispatch,
    session: () => claimSession("architect"),
  });
  const refusals = [
    [
      { op: "sign_off", issue: "LEGION-208", reason: "approved", note: "x" },
      'sign_off does not accept field "reason"; sign_off does not accept field "note"; it takes issue, task',
    ],
    [
      { op: "register_plan", issue: "LEGION-209", artifactId: "plan", version: 1, step: "spec" },
      'register_plan does not accept field "step"; it takes issue, artifactId, version, cancellations, transfers, archives',
    ],
  ] as const;
  for (const [parameters, text] of refusals) {
    await expect(tool.execute("", parameters, undefined, undefined, context())).resolves.toEqual({
      content: [{ type: "text", text }],
      details: {},
      isError: true,
    });
  }
  expect(calls).toEqual([]);
});

test("a workflow refusal tells the agent both its code and message", async () => {
  const refusal = Object.assign(
    new Error(
      "POST /legion/v1/signoff failed with 409 SIGNOFF_OUTSIDE_ACCEPTING: LEGION-208 is in phase reviewing, not accepting; this sign-off changed nothing"
    ),
    {
      code: "SIGNOFF_OUTSIDE_ACCEPTING",
      detail: "LEGION-208 is in phase reviewing, not accepting; this sign-off changed nothing",
    }
  );
  const tool = createLegionTool({
    pi,
    daemon: (() => ({
      grant: async () => ({ grantId: "grant-208" }),
      signOff: async () => Promise.reject(refusal),
    })) as never,
    controllerGrant: noControllerGrant,
    onUpdateAnswered: () => undefined,
    handoffReport: noHandoffReport,
    branchHead: noBranchHead,
    dispatch: noDispatch,
    session: () => claimSession("architect"),
  });

  await expect(
    tool.execute("", { op: "sign_off", issue: "LEGION-208" }, undefined, undefined, context())
  ).resolves.toMatchObject({
    content: [{ type: "text", text: expect.stringContaining("SIGNOFF_OUTSIDE_ACCEPTING") }],
    isError: true,
    details: {},
  });
});

<<<<<<< branch
const ROOT_SPEC = "d2f1c6b4-8e07-4a53-9c1d-6b8f2e5a7093";
const ROOT_VERIFICATION = "3b9e7f10-5c2d-4e8a-9f61-0a7d2c4b8e15";
const ANCESTOR_SPEC = "6f4a2c8e-1b3d-4f5a-8c7e-9d0b1a2c3e4f";
const ANCESTOR_VERIFICATION = "9a8b7c6d-5e4f-4a3b-8c2d-1e0f9a8b7c6d";
const CHILD_PLAN = "8f14e45f-ceea-467f-a0e6-1d8b2f8c9d11";

function document(
  id: string,
  issue: string,
  slug: string,
  name: string,
  primary: boolean,
  latest: number
) {
  return {
    id,
    issue_key: issue,
    slug,
    name,
    kind: "doc",
    primary,
    approval: { state: "draft", latest_version: latest },
  };
}

const OPEN_QUESTION = "Which store holds the export?";

const ownAsk = (
  state: "open" | "answered",
  answer?: { readonly user: string; readonly at: string }
) => ({
  id: "ask-b-1",
  kind: "question",
  block_id: "b-1",
  block_artifact: { id: ROOT_SPEC },
  state,
  question: OPEN_QUESTION,
  ...(answer === undefined ? {} : { answer: { ...answer, selected: [], text: null } }),
});

interface AskBlock {
  readonly asks: readonly unknown[];
  readonly versionOpener: string;
  readonly liveAsks?: readonly unknown[];
  readonly liveOpener?: string;
  readonly routes?: Readonly<Record<string, unknown>>;
}

const OPEN_BLOCK: AskBlock = {
  asks: [ownAsk("open")],
  versionOpener: ':::ask{#b-1 urgency="med" multiple="false" state="open"}',
  liveAsks: [{ block_id: "b-1", state: "open" }],
};

const basisCall = {
  op: "register_gate",
  issue: "LEGION-208",
  artifactId: "spec",
  version: 4,
  step: "spec",
  basis: "dispatch://LEGION-100/spec",
  basisVersion: 3,
  reason: "LEGION-208's checks serve P2 of LEGION-100's approved spec.",
};

const ROOT_READ = "/api/v1/issues/LEGION-208?referenced_by_count=none&versions=latest";
const ANCESTOR_READ = "/api/v1/issues/LEGION-100?referenced_by_count=none&versions=latest";

type GateRegisterInput = Parameters<DocumentRegistrationClient["gateRegister"]>[0];
type PlanRegisterInput = Parameters<DocumentRegistrationClient["planRegister"]>[0];

function checkRegistrationInputTypes(
  registrations: DocumentRegistrationClient,
  gate: GateRegisterInput,
  plan: PlanRegisterInput
): void {
  // @ts-expect-error The gate request requires an ID verified against Dispatch.
  void registrations.gateRegister({ ...gate, artifactId: ROOT_SPEC });
  // @ts-expect-error The basis field requires a verified ID even if the string is a UUID.
  void registrations.gateRegister({ ...gate, basisArtifactId: ANCESTOR_SPEC });
  // @ts-expect-error The plan request requires an ID verified against Dispatch.
  void registrations.planRegister({ ...plan, artifactId: CHILD_PLAN });
}
void checkRegistrationInputTypes;

function treeDispatch(
  block?: AskBlock,
  routes: Readonly<Record<string, unknown>> = {},
  parent = "LEGION-100"
) {
  const rootSpec = document(ROOT_SPEC, "LEGION-208", "spec", "spec.md", true, 4);
  const ancestorSpec = document(ANCESTOR_SPEC, "LEGION-100", "spec", "spec.md", true, 3);
  const childPlan = document(CHILD_PLAN, "LEGION-209", "plan-md", "plan.md", false, 4);
  const rootDocuments = [
    rootSpec,
    document(ROOT_VERIFICATION, "LEGION-208", "verification-md", "verification.md", false, 2),
  ];
  const ancestorDocuments = [
    ancestorSpec,
    document(ANCESTOR_VERIFICATION, "LEGION-100", "verification-md", "verification.md", false, 5),
  ];
  const board = fakeDispatchFetch({
    routes: {
      "/api/v1/issues/LEGION-208": {
        key: "LEGION-208",
        parent,
        primary_artifact_id: ROOT_SPEC,
        artifacts: rootDocuments,
      },
      "/api/v1/issues/LEGION-100": {
        key: "LEGION-100",
        parent: null,
        primary_artifact_id: ANCESTOR_SPEC,
        artifacts: ancestorDocuments,
      },
      "/api/v1/issues/LEGION-209": {
        key: "LEGION-209",
        parent: "LEGION-208",
        artifacts: [childPlan],
      },
      [`/api/v1/artifacts/${ROOT_SPEC}`]: rootSpec,
      [`/api/v1/artifacts/${ANCESTOR_SPEC}`]: ancestorSpec,
      [`/api/v1/artifacts/${CHILD_PLAN}`]: childPlan,
      "/api/v1/issues/LEGION-208/artifacts": rootDocuments,
      "/api/v1/issues/LEGION-100/artifacts": ancestorDocuments,
      [`/api/v2/artifacts/${ROOT_SPEC}`]: {
        id: ROOT_SPEC,
        blocks: block === undefined ? [] : [{ id: "b-1", type: "ask", from: 0, to: 90 }],
      },
      [`/api/v2/artifacts/${ROOT_VERIFICATION}`]: { id: ROOT_VERIFICATION, blocks: [] },
      ...(block === undefined
        ? {}
        : {
            "/api/v1/issues/LEGION-208/asks": block.asks,
            [`/api/v1/artifacts/${ROOT_SPEC}/versions/4`]: {
              number: 4,
              markdown: `## Export\n\n${block.versionOpener}\n${OPEN_QUESTION}\n:::`,
            },
            [`/api/v1/artifacts/${ROOT_SPEC}/text`]: {
              markdown: `## Export\n\n${block.liveOpener ?? ':::ask{#b-1 urgency="med" multiple="false"}'}\n${OPEN_QUESTION}\n:::`,
              token: "sha256:live",
              version: 4,
              ...(block.liveAsks === undefined ? {} : { asks: block.liveAsks }),
            },
            ...block.routes,
          }),
      ...routes,
    },
  });
  return {
    paths: board.paths,
    dispatch: async () =>
      new DispatchClient("http://dispatch.test", bearerCredential(DISPATCH_TOKEN), board.fetchImpl),
  };
}

const gateTool = (
  daemon: () => LegionDaemonClient,
  dispatch: () => Promise<DispatchClient | undefined>,
  sessionIssue = "LEGION-208"
) =>
  createLegionTool({
    pi,
    daemon,
    controllerGrant: noControllerGrant,
    onUpdateAnswered: () => undefined,
    handoffReport: noHandoffReport,
    branchHead: noBranchHead,
    dispatch,
    session: () => claimSession("architect", sessionIssue),
  });

const registrations = (calls: ReadonlyArray<readonly [string, object | undefined]>) =>
  calls.filter(([route]) => route === "gateRegister").map(([, body]) => body);

test("register_gate takes the document reference the Dispatch tools take, and registers its id", async () => {
  const { calls, daemon } = recordingDaemon({});
  const { paths, dispatch } = treeDispatch();
  const run = (
    artifactId: string,
    issue = "LEGION-208",
    sessionIssue = "LEGION-208",
    pane: () => Promise<DispatchClient | undefined> = dispatch
  ) =>
    gateTool(daemon, pane, sessionIssue).execute(
      "",
      { op: "register_gate", issue, artifactId, version: 4 },
      undefined,
      undefined,
      context()
    );
  const registration = {
    grantId: "grant-208",
    issue: "LEGION-208",
    artifactId: ROOT_SPEC,
    version: 4,
  };

  await expect(run("spec")).resolves.toMatchObject({ details: {} });
  await expect(run(ROOT_SPEC)).resolves.toMatchObject({ details: {} });
  expect(registrations(calls)).toEqual([registration, registration]);
  expect(paths).toEqual([ROOT_READ, ROOT_READ]);

  const sent = calls.length;
  const root = "the design gate belongs to the tree root LEGION-208";
  const refusals = [
    [
      await run("notes"),
      'register_gate could not look up document \\"notes\\" on LEGION-208 in Dispatch: document \\"notes\\" not found by slug',
    ],
    [
      await run("spec", "LEGION-208", "LEGION-208", async () => undefined),
      'register_gate cannot look up document \\"spec\\" on LEGION-208: this pane has no Dispatch configured',
    ],
    [
      await run(ROOT_SPEC, "LEGION-208", "LEGION-208", async () => undefined),
      `register_gate cannot look up document \\"${ROOT_SPEC}\\" on LEGION-208: this pane has no Dispatch configured`,
    ],
    [await run("spec", "LEGION-208", "LEGION-209"), `${root}; its root architect registers it`],
    [await run("spec", "LEGION-209"), `${root}; register it there`],
  ] as const;
  for (const [result, message] of refusals) {
    expect(result.isError).toBe(true);
    expect(JSON.stringify(result.content)).toContain(message);
  }
  expect(calls).toHaveLength(sent);
  expect(paths).toEqual([
    ROOT_READ,
    ROOT_READ,
    ROOT_READ,
    "/api/v1/issues/LEGION-208/artifacts?include_deleted=true&versions=latest",
    "/api/v1/issues/LEGION-208/artifacts/notes",
  ]);
});

const uuidSpellings = [
  ["hyphenated", (id: string) => id],
  ["uppercase", (id: string) => id.toUpperCase()],
  ["compact", (id: string) => id.replaceAll("-", "")],
  ["braced", (id: string) => `{${id}}`],
  ["URN", (id: string) => `urn:uuid:${id}`],
] as const;

for (const [op, route, issue, artifactId, otherIssueArtifact] of [
  ["register_gate", "/legion/v1/gates/register", "LEGION-208", ROOT_SPEC, ANCESTOR_SPEC],
  ["register_plan", "/legion/v1/plans/register", "LEGION-209", CHILD_PLAN, ROOT_SPEC],
] as const) {
  const answer = op === "register_gate" ? "gate-register.json" : "plan-register.json";
  test.each(uuidSpellings)(`${op} registration ownership: %s ID`, async (_, spell) => {
    const { posted, daemon } = goldenDaemon({ "/legion/v1/grants": "grant.json", [route]: answer });
    const { paths, dispatch } = treeDispatch();
    const result = await gateTool(daemon, dispatch).execute(
      "",
      { op, issue, artifactId: spell(artifactId), version: 4 },
      undefined,
      undefined,
      context()
    );

    expect(posted.filter(([path]) => path === route)).toEqual([
      [route, { grantId: "grant-for-one-command", issue, artifactId, version: 4 }],
    ]);
    expect(result.isError, JSON.stringify(result.content)).toBeUndefined();
    expect(paths).toContain(`/api/v1/issues/${issue}?referenced_by_count=none`);
  });

  test(`${op} registration ownership: sends nothing for another issue's artifact ID`, async () => {
    const { posted, daemon } = goldenDaemon({ "/legion/v1/grants": "grant.json", [route]: answer });
    const { dispatch } = treeDispatch();
    const result = await gateTool(daemon, dispatch).execute(
      "",
      { op, issue, artifactId: otherIssueArtifact, version: 4 },
      undefined,
      undefined,
      context()
    );

    expect(posted.map(([path]) => path)).toEqual([]);
    expect(result.isError).toBe(true);
  });
}

test.each(uuidSpellings)("gate basis ownership: grandparent's %s ID", async (_, spell) => {
  const { posted, daemon } = goldenDaemon({
    "/legion/v1/grants": "grant.json",
    "/legion/v1/gates/register": "gate-register.json",
  });
  const { paths, dispatch } = treeDispatch(
    undefined,
    { "/api/v1/issues/LEGION-150": { key: "LEGION-150", parent: "LEGION-100", artifacts: [] } },
    "LEGION-150"
  );
  const result = await gateTool(daemon, dispatch).execute(
    "",
    { ...basisCall, basis: spell(ANCESTOR_SPEC) },
    undefined,
    undefined,
    context()
  );

  expect(posted.filter(([path]) => path === "/legion/v1/gates/register")).toEqual([
    [
      "/legion/v1/gates/register",
      {
        grantId: "grant-for-one-command",
        issue: "LEGION-208",
        artifactId: ROOT_SPEC,
        version: 4,
        step: "spec",
        basisArtifactId: ANCESTOR_SPEC,
        basisVersion: 3,
        reason: basisCall.reason,
      },
    ],
  ]);
  expect(result.isError, JSON.stringify(result.content)).toBeUndefined();
  expect(paths).toContain("/api/v1/issues/LEGION-150?referenced_by_count=none");
  expect(paths).toContain(ANCESTOR_READ);
});

test("gate basis ownership: an unlisted ancestor artifact needs only one ID lookup", async () => {
  const { calls, daemon } = recordingDaemon({});
  const { paths, dispatch } = treeDispatch(undefined, {
    "/api/v1/issues/LEGION-100": { key: "LEGION-100", parent: null, artifacts: [] },
  });
  const result = await gateTool(daemon, dispatch).execute(
    "",
    { ...basisCall, basis: ANCESTOR_SPEC },
    undefined,
    undefined,
    context()
  );

  expect(result.isError, JSON.stringify(result.content)).toBeUndefined();
  expect(registrations(calls)).toEqual([
    {
      grantId: "grant-208",
      issue: "LEGION-208",
      artifactId: ROOT_SPEC,
      version: 4,
      step: "spec",
      basisArtifactId: ANCESTOR_SPEC,
      basisVersion: 3,
      reason: basisCall.reason,
    },
  ]);
  expect(paths.filter((path) => path === `/api/v1/artifacts/${ANCESTOR_SPEC}`)).toHaveLength(1);
});

test("gate basis ownership: rejects a canonical lookup that returns an artifact of another issue", async () => {
  const { calls, daemon } = recordingDaemon({});
  const foreign = document(ANCESTOR_SPEC, "LEGION-211", "spec", "spec.md", true, 3);
  const { dispatch } = treeDispatch(undefined, {
    "/api/v1/issues/LEGION-100": {
      key: "LEGION-100",
      primary_artifact_id: ANCESTOR_SPEC,
      artifacts: [foreign],
    },
  });
  const result = await gateTool(daemon, dispatch).execute(
    "",
    basisCall,
    undefined,
    undefined,
    context()
  );

  expect(result.isError).toBe(true);
  expect(calls).toEqual([]);
});

const peerSpec = document(
  "344d1444-4a23-4675-8817-85f077c194c9",
  "LEGION-211",
  "spec",
  "spec.md",
  true,
  3
);
const foreignSpec = document(
  "fe5a4f4f-8580-4d04-8000-2bb6d01950da",
  "OTHER-1",
  "spec",
  "spec.md",
  true,
  3
);

test.each([
  ["its own bare ID", ROOT_SPEC, ROOT_SPEC, "LEGION-208"],
  ["a peer's bare ID", peerSpec.id, peerSpec.id, "LEGION-211"],
  ["a foreign issue's bare ID", foreignSpec.id, foreignSpec.id, "OTHER-1"],
  ["its own canonical reference", "dispatch://LEGION-208/artifact/spec@v3", "spec", "LEGION-208"],
  ["a peer's canonical reference", "dispatch://LEGION-211/artifact/spec@v3", "spec", "LEGION-211"],
])("gate basis ownership: sends nothing for %s", async (_, basis, label, owner) => {
  const { posted, daemon } = goldenDaemon({
    "/legion/v1/grants": "grant.json",
    "/legion/v1/gates/register": "gate-register.json",
  });
  const { dispatch } = treeDispatch(undefined, {
    [`/api/v1/artifacts/${peerSpec.id}`]: peerSpec,
    [`/api/v1/artifacts/${foreignSpec.id}`]: foreignSpec,
    "/api/v1/issues/LEGION-211": {
      key: "LEGION-211",
      parent: "LEGION-100",
      primary_artifact_id: peerSpec.id,
      artifacts: [peerSpec],
    },
    "/api/v1/issues/OTHER-1": {
      key: "OTHER-1",
      parent: null,
      primary_artifact_id: foreignSpec.id,
      artifacts: [foreignSpec],
    },
  });
  const result = await gateTool(daemon, dispatch).execute(
    "",
    { ...basisCall, basis },
    undefined,
    undefined,
    context()
  );

  expect(posted.map(([path]) => path)).toEqual([]);
  expect(result).toEqual({
    content: [
      {
        type: "text",
        text: `register_gate's basis "${label}" must be a document of a Dispatch ancestor of LEGION-208; it is on ${owner}`,
      },
    ],
    details: {},
    isError: true,
  });
});

test("register_gate resolves a basis reference on the issue it names, and sends the basis, its version and the reason", async () => {
  const { calls, daemon } = recordingDaemon({});
  const { paths, dispatch } = treeDispatch();
  const reason = "LEGION-208 is a view on LEGION-100: its checks serve P2 of the approved spec.";
  const register = async (
    artifactId: string,
    version: number,
    step: string,
    basis: string,
    basisVersion: number
  ) => {
    const read = paths.length;
    const result = await gateTool(daemon, dispatch).execute(
      "",
      {
        op: "register_gate",
        issue: "LEGION-208",
        artifactId,
        version,
        step,
        basis,
        basisVersion,
        reason,
      },
      undefined,
      undefined,
      context()
    );
    expect(result).toMatchObject({ details: {} });
    expect(result.isError).toBeUndefined();
    return paths.slice(read);
  };

  expect(await register("spec", 4, "spec", "dispatch://LEGION-100/spec", 3)).toEqual([
    ROOT_READ,
    `/api/v2/artifacts/${ROOT_SPEC}?include=blocks`,
    ANCESTOR_READ,
  ]);
  expect(
    await register(
      "verification-md",
      2,
      "criteria",
      "dispatch://LEGION-100/artifact/verification-md@v5",
      5
    )
  ).toEqual([
    ROOT_READ,
    "/api/v1/issues/LEGION-208/artifacts?include_deleted=true&versions=latest",
    `/api/v2/artifacts/${ROOT_VERIFICATION}?include=blocks`,
    ANCESTOR_READ,
  ]);
  expect(await register(ROOT_SPEC, 4, "spec", ANCESTOR_SPEC, 3)).toEqual([
    ROOT_READ,
    `/api/v2/artifacts/${ROOT_SPEC}?include=blocks`,
    `/api/v1/artifacts/${ANCESTOR_SPEC}`,
    ANCESTOR_READ,
  ]);

  const registered = { grantId: "grant-208", issue: "LEGION-208", reason };
  expect(registrations(calls)).toEqual([
    {
      ...registered,
      artifactId: ROOT_SPEC,
      version: 4,
      step: "spec",
      basisArtifactId: ANCESTOR_SPEC,
      basisVersion: 3,
    },
    {
      ...registered,
      artifactId: ROOT_VERIFICATION,
      version: 2,
      step: "criteria",
      basisArtifactId: ANCESTOR_VERIFICATION,
      basisVersion: 5,
    },
    {
      ...registered,
      artifactId: ROOT_SPEC,
      version: 4,
      step: "spec",
      basisArtifactId: ANCESTOR_SPEC,
      basisVersion: 3,
    },
  ]);
});

test.each([false, true])(
  "register_gate uses a UUID-shaped canonical basis slug (collision: %s)",
  async (collision) => {
    const { calls, daemon } = recordingDaemon({});
    const slug = ROOT_VERIFICATION;
    const artifacts = [
      { id: ANCESTOR_VERIFICATION, slug, name: "Basis", kind: "doc", primary: false },
      ...(collision
        ? [{ id: slug, slug: "other", name: "Other", kind: "doc", primary: false }]
        : []),
    ];
    const { paths, dispatch } = treeDispatch(undefined, {
      "/api/v1/issues/LEGION-100": { key: "LEGION-100", artifacts },
      "/api/v1/issues/LEGION-100/artifacts?include_deleted=true": artifacts,
    });
    const result = await gateTool(daemon, dispatch).execute(
      "",
      { ...basisCall, basis: `dispatch://LEGION-100/artifact/${slug}@v3` },
      undefined,
      undefined,
      context()
    );

    expect(result.isError, JSON.stringify(result)).toBeUndefined();
    expect(registrations(calls)).toEqual([
      {
        grantId: "grant-208",
        issue: "LEGION-208",
        artifactId: ROOT_SPEC,
        version: 4,
        step: "spec",
        basisArtifactId: ANCESTOR_VERIFICATION,
        basisVersion: 3,
        reason: basisCall.reason,
      },
    ]);
    expect(paths).toEqual([
      ROOT_READ,
      `/api/v2/artifacts/${ROOT_SPEC}?include=blocks`,
      ANCESTOR_READ,
    ]);
  }
);

test("register_gate refuses a basis reference whose artifact id is no document of the issue it names", async () => {
  const { calls, daemon } = recordingDaemon({});
  const { paths, dispatch } = treeDispatch();
  const register = (basis: string) =>
    gateTool(daemon, dispatch).execute(
      "",
      {
        op: "register_gate",
        issue: "LEGION-208",
        artifactId: "spec",
        version: 4,
        step: "spec",
        basis,
        basisVersion: 3,
        reason: "LEGION-208's checks serve P2 of LEGION-100's approved spec.",
      },
      undefined,
      undefined,
      context()
    );

  await expect(register(`dispatch://LEGION-100/artifact/${ROOT_SPEC}`)).resolves.toEqual({
    content: [
      {
        type: "text",
        text: `register_gate could not look up document "${ROOT_SPEC}" on LEGION-100 in Dispatch: document "${ROOT_SPEC}" not found by slug; this issue's documents: spec (spec.md), verification-md (verification.md)`,
      },
    ],
    details: {},
    isError: true,
  });
  expect(calls).toEqual([]);
  expect(paths).toEqual([
    ROOT_READ,
    `/api/v2/artifacts/${ROOT_SPEC}?include=blocks`,
    ANCESTOR_READ,
    `/api/v1/issues/LEGION-100/artifacts/${ROOT_SPEC}`,
    "/api/v1/issues/LEGION-100/artifacts?include_deleted=true&versions=latest",
  ]);

  await expect(register("dispatch://LEGION-100/artifact/spec")).resolves.toMatchObject({
    details: {},
  });
  expect(registrations(calls)).toEqual([
    {
      grantId: "grant-208",
      issue: "LEGION-208",
      artifactId: ROOT_SPEC,
      version: 4,
      step: "spec",
      basisArtifactId: ANCESTOR_SPEC,
      basisVersion: 3,
      reason: "LEGION-208's checks serve P2 of LEGION-100's approved spec.",
    },
  ]);
});

test("register_gate refuses a basis named in part, or one that names no issue's document, before Dispatch or the daemon is asked anything", async () => {
  const { calls, daemon } = recordingDaemon({});
  const { paths, dispatch } = treeDispatch();
  const tool = gateTool(daemon, dispatch);
  const reason = "LEGION-208's checks serve P2 of LEGION-100's approved spec.";
  const forms =
    "register_gate's basis is the ancestor's document as dispatch://<KEY>/spec, dispatch://<KEY>/artifact/<slug> or its artifact id";
  const together = "register_gate takes basis, basisVersion and reason together or not at all";
  const refusals = [
    [
      { basis: "dispatch://LEGION-100/spec" },
      `${together}; this call names basis without basisVersion and reason`,
    ],
    [
      { basis: "dispatch://LEGION-100/spec", basisVersion: 3 },
      `${together}; this call names basis and basisVersion without reason`,
    ],
    [
      { basisVersion: 3, reason },
      `${together}; this call names basisVersion and reason without basis`,
    ],
    [{ reason }, `${together}; this call names reason without basis and basisVersion`],
    [
      { basis: "dispatch://LEGION-100/spec", basisVersion: 0, reason },
      "register_gate's basisVersion is a positive integer",
    ],
    [{ basis: "spec", basisVersion: 3, reason }, `${forms}, not "spec"`],
    [
      { basis: "dispatch://LEGION-100/spec#b-p2", basisVersion: 3, reason },
      `${forms}, not "dispatch://LEGION-100/spec#b-p2"`,
    ],
    [
      { basis: "dispatch://LEGION-100/artifact/verification-md@v4", basisVersion: 5, reason },
      "register_gate's basis dispatch://LEGION-100/artifact/verification-md@v4 names version 4, not basisVersion 5",
    ],
  ] as const;
  for (const [basis, text] of refusals) {
    await expect(
      tool.execute(
        "",
        { op: "register_gate", issue: "LEGION-208", artifactId: "spec", version: 4, ...basis },
        undefined,
        undefined,
        context()
      )
    ).resolves.toEqual({ content: [{ type: "text", text }], details: {}, isError: true });
  }
  expect(calls).toEqual([]);
  expect(paths).toEqual([]);
});

test("register_gate refuses a basis while the root's document holds an open ask block, before the daemon is asked anything", async () => {
  const { calls, daemon } = recordingDaemon({});
  const { paths, dispatch } = treeDispatch(OPEN_BLOCK);

  const refused = await gateTool(daemon, dispatch).execute(
    "",
    basisCall,
    undefined,
    undefined,
    context()
  );
  expect(refused.isError).toBe(true);
  const [refusal] = refused.content;
  const lines = refusal?.type === "text" ? refusal.text.split("\n") : [];
  expect(lines.slice(0, 2)).toEqual([
    "legion register_gate was not called: spec.md (version 4) has 1 open ask block. A basis opens the step with no person's review of this document, so its open question would go unanswered, and answering one writes a new version, which this registration does not name.",
    `- ${JSON.stringify(OPEN_QUESTION)} (block b-1, ask ask-b-1)`,
  ]);
  expect(lines[2]).toStartWith("Do not register on a basis over an open block.");
  expect(calls).toEqual([]);
  expect([...paths].sort()).toEqual(
    [
      ROOT_READ,
      `/api/v2/artifacts/${ROOT_SPEC}?include=blocks`,
      "/api/v1/issues/LEGION-208/asks",
      `/api/v1/artifacts/${ROOT_SPEC}/versions/4`,
    ].sort()
  );

  await expect(
    gateTool(daemon, async () => undefined).execute("", basisCall, undefined, undefined, context())
  ).resolves.toEqual({
    content: [
      {
        type: "text",
        text: "register_gate cannot register LEGION-208 on a basis: this pane has no Dispatch configured, where the tool reads the root's document for an open ask block",
      },
    ],
    details: {},
    isError: true,
  });
  expect(calls).toEqual([]);

  const read = paths.length;
  await expect(
    gateTool(daemon, dispatch).execute(
      "",
      { op: "register_gate", issue: "LEGION-208", artifactId: ROOT_SPEC, version: 4, step: "spec" },
      undefined,
      undefined,
      context()
    )
  ).resolves.toMatchObject({ details: {} });
  expect(registrations(calls)).toEqual([
    { grantId: "grant-208", issue: "LEGION-208", artifactId: ROOT_SPEC, version: 4, step: "spec" },
  ]);
  expect(paths.slice(read)).toEqual([ROOT_READ]);
});

test("register_gate on a basis waits for the saved version to record an answered ask or copy settled", async () => {
  const runWith = async (block: AskBlock) => {
    const { calls, daemon } = recordingDaemon({});
    const { dispatch, paths } = treeDispatch(block);
    const result = await gateTool(daemon, dispatch).execute(
      "",
      basisCall,
      undefined,
      undefined,
      context()
    );
    const [first] = result.content;
    return {
      calls,
      paths,
      isError: result.isError === true,
      text: first?.type === "text" ? first.text : "",
    };
  };
  const answer = { user: "alice", at: "2026-11-20T10:00:00Z" };
  const changed = { user: "alice", at: "2026-11-20T10:05:00Z" };
  const answeredLive = (at: string) => ({
    block_id: "b-1",
    state: "answered",
    answered_by: answer.user,
    answered_at: at,
    selected: [],
  });
  const answerAt = (at: string) =>
    ` state="answered" answered_by="${answer.user}" answered_at="${at}"`;
  const recordedAnswer = answerAt(answer.at);
  const ownOpener = (recorded = "") => `:::ask{#b-1 urgency="med" multiple="false"${recorded}}`;
  const copySource = {
    copied_from: "ask-source",
    copied_from_document: "dispatch://LEGION-100/spec",
  };
  const copyOpener = (recorded = "") =>
    `:::ask{#b-1 urgency="med" multiple="false"${recorded} copied_from="${copySource.copied_from}" copied_from_document="${copySource.copied_from_document}"}`;
  const sourceAnswered = (at: string) => ({
    "/api/v1/asks/ask-source": {
      ask: {
        id: "ask-source",
        kind: "question",
        block_id: "b-src",
        block_artifact: { id: ANCESTOR_SPEC },
        state: "answered",
        question: OPEN_QUESTION,
        answer: { user: answer.user, at, selected: [], text: null },
      },
    },
  });

  const unansweredOwn = await runWith({
    asks: [ownAsk("open")],
    versionOpener: ownOpener(),
    liveAsks: [{ block_id: "b-1", state: "open" }],
  });
  expect(unansweredOwn.isError).toBe(true);
  expect(unansweredOwn.calls).toEqual([]);
  expect(unansweredOwn.text).toContain("legion register_gate was not called");
  expect(unansweredOwn.text).toContain("(block b-1, ask ask-b-1)");
  expect(unansweredOwn.text).not.toContain("still open in version 4");

  const unsettledOwn = await runWith({
    asks: [ownAsk("answered", answer)],
    versionOpener: ownOpener(),
    liveAsks: [answeredLive(answer.at)],
  });
  expect(unsettledOwn.isError).toBe(true);
  expect(unsettledOwn.calls).toEqual([]);
  expect(unsettledOwn.text).toContain("answered but still open in version 4");
  expect(unsettledOwn.text).toContain("wait for that version");

  const changedOwn = await runWith({
    asks: [ownAsk("answered", changed)],
    versionOpener: ownOpener(recordedAnswer),
    liveAsks: [answeredLive(changed.at)],
  });
  expect(changedOwn.isError).toBe(true);
  expect(changedOwn.calls).toEqual([]);
  expect(changedOwn.text).toContain("answered but still open in version 4");
  expect(changedOwn.text).toContain("wait for that version");

  const settledOwn = await runWith({
    asks: [ownAsk("answered", answer)],
    versionOpener: ownOpener(recordedAnswer),
    liveAsks: [answeredLive(answer.at)],
  });
  expect(settledOwn.isError).toBe(false);
  expect(registrations(settledOwn.calls)).toHaveLength(1);

  const changedSettledOwn = await runWith({
    asks: [ownAsk("answered", changed)],
    versionOpener: ownOpener(answerAt(changed.at)),
    liveAsks: [answeredLive(changed.at)],
  });
  expect(changedSettledOwn.isError).toBe(false);
  expect(registrations(changedSettledOwn.calls)).toHaveLength(1);

  const unsettledOwnBefore = await runWith({
    asks: [ownAsk("answered", answer)],
    versionOpener: ownOpener(' state="open"'),
    liveOpener: ownOpener(recordedAnswer),
  });
  expect(unsettledOwnBefore.isError).toBe(true);
  expect(unsettledOwnBefore.calls).toEqual([]);
  expect(unsettledOwnBefore.text).toContain("(block b-1, ask ask-b-1), answered but still open");
  expect(unsettledOwnBefore.text).toContain("wait for that version");

  const changedOwnBefore = await runWith({
    asks: [ownAsk("answered", changed)],
    versionOpener: ownOpener(recordedAnswer),
    liveOpener: ownOpener(answerAt(changed.at)),
  });
  expect(changedOwnBefore.isError).toBe(true);
  expect(changedOwnBefore.calls).toEqual([]);
  expect(changedOwnBefore.text).toContain("(block b-1, ask ask-b-1), answered but still open");
  expect(changedOwnBefore.text).toContain("wait for that version");

  const settledOwnBefore = await runWith({
    asks: [ownAsk("answered", answer)],
    versionOpener: ownOpener(recordedAnswer),
    liveOpener: ownOpener(recordedAnswer),
  });
  expect(settledOwnBefore.isError).toBe(false);
  expect(registrations(settledOwnBefore.calls)).toHaveLength(1);
  const changedSettledOwnBefore = await runWith({
    asks: [ownAsk("answered", changed)],
    versionOpener: ownOpener(answerAt(changed.at)),
    liveOpener: ownOpener(answerAt(changed.at)),
  });
  expect(changedSettledOwnBefore.isError).toBe(false);
  expect(registrations(changedSettledOwnBefore.calls)).toHaveLength(1);

  const openCopy = await runWith({
    asks: [],
    versionOpener: copyOpener(),
    liveAsks: [{ block_id: "b-1", state: "open", ...copySource }],
  });
  expect(openCopy.isError).toBe(true);
  expect(openCopy.calls).toEqual([]);
  expect(openCopy.text).toContain("a copy of ask dispatch://LEGION-100/ask/ask-source");
  expect(openCopy.text).toContain("answer it there");

  const unsettledCopy = await runWith({
    asks: [],
    versionOpener: copyOpener(),
    liveAsks: [{ ...answeredLive(answer.at), ...copySource }],
  });
  expect(unsettledCopy.isError).toBe(true);
  expect(unsettledCopy.calls).toEqual([]);
  expect(unsettledCopy.text).toContain("a copy of ask dispatch://LEGION-100/ask/ask-source");
  expect(unsettledCopy.text).toContain("answered but still open in version 4");
  expect(unsettledCopy.text).toContain("wait for that version");

  const changedCopy = await runWith({
    asks: [],
    versionOpener: copyOpener(recordedAnswer),
    liveAsks: [{ ...answeredLive(changed.at), ...copySource }],
  });
  expect(changedCopy.isError).toBe(true);
  expect(changedCopy.calls).toEqual([]);
  expect(changedCopy.text).toContain("a copy of ask dispatch://LEGION-100/ask/ask-source");
  expect(changedCopy.text).toContain("answered but still open in version 4");
  expect(changedCopy.text).toContain("wait for that version");

  const resolvedCopy = await runWith({
    asks: [],
    versionOpener: copyOpener(),
    liveAsks: [{ block_id: "b-1", state: "resolved", ...copySource }],
  });
  expect(resolvedCopy.isError).toBe(true);
  expect(resolvedCopy.calls).toEqual([]);
  expect(resolvedCopy.text).toContain(
    "a copy of ask dispatch://LEGION-100/ask/ask-source on LEGION-100 spec, resolved but still open in version 4: write the decision into the text with dispatch doc-edit, which writes a version that carries it"
  );

  const settledCopy = await runWith({
    asks: [],
    versionOpener: copyOpener(recordedAnswer),
    liveAsks: [{ ...answeredLive(answer.at), ...copySource }],
  });
  expect(settledCopy.isError).toBe(false);
  expect(registrations(settledCopy.calls)).toHaveLength(1);

  const changedSettledCopy = await runWith({
    asks: [],
    versionOpener: copyOpener(answerAt(changed.at)),
    liveAsks: [{ ...answeredLive(changed.at), ...copySource }],
  });
  expect(changedSettledCopy.isError).toBe(false);
  expect(registrations(changedSettledCopy.calls)).toHaveLength(1);
  expect(changedSettledCopy.paths).not.toContain("/api/v1/asks/ask-source");

  const unsettledCopyBefore = await runWith({
    asks: [],
    versionOpener: copyOpener(' state="open"'),
    liveOpener: copyOpener(' state="open"'),
    routes: sourceAnswered(answer.at),
  });
  expect(unsettledCopyBefore.isError).toBe(true);
  expect(unsettledCopyBefore.calls).toEqual([]);
  expect(unsettledCopyBefore.text).toContain(
    "a copy of ask dispatch://LEGION-100/ask/ask-source on LEGION-100 spec, answered but still open in version 4"
  );
  expect(unsettledCopyBefore.text).toContain("wait for that version");

  const settledCopyBefore = await runWith({
    asks: [],
    versionOpener: copyOpener(recordedAnswer),
    liveOpener: copyOpener(recordedAnswer),
    routes: sourceAnswered(answer.at),
  });
  expect(settledCopyBefore.isError).toBe(false);
  expect(registrations(settledCopyBefore.calls)).toHaveLength(1);
  expect(settledCopyBefore.paths.filter((path) => path === "/api/v1/asks/ask-source")).toHaveLength(
    1
  );
});

test("register_gate on a basis waits for a copy whose source's answer changed on a Dispatch of the release before", async () => {
  const earlier = { user: "alice", at: "2026-11-20T10:00:00Z" };
  const changed = { user: "alice", at: "2026-11-20T10:05:00Z" };
  const recorded = (at: string) => ` state="answered" answered_by="alice" answered_at="${at}"`;
  const copyOpener = (at: string) =>
    `:::ask{#b-1 urgency="med" multiple="false"${recorded(at)} copied_from="ask-source" copied_from_document="dispatch://LEGION-100/spec"}`;
  const source = (answer: { readonly user: string; readonly at: string }) => ({
    "/api/v1/asks/ask-source": {
      ask: {
        id: "ask-source",
        kind: "question",
        block_id: "b-src",
        block_artifact: { id: ANCESTOR_SPEC },
        state: "answered",
        question: OPEN_QUESTION,
        answer: { ...answer, selected: [], text: null },
      },
    },
    [`/api/v1/artifacts/${ANCESTOR_SPEC}/text`]: {
      markdown: `## Source\n\n:::ask{#b-src urgency="med" multiple="false"${recorded(answer.at)}}\n${OPEN_QUESTION}\n:::`,
      token: "sha256:source",
      version: 3,
    },
  });
  const runWith = async (block: AskBlock) => {
    const { calls, daemon } = recordingDaemon({});
    const { dispatch } = treeDispatch(block);
    const result = await gateTool(daemon, dispatch).execute(
      "",
      basisCall,
      undefined,
      undefined,
      context()
    );
    const [first] = result.content;
    return {
      calls,
      isError: result.isError === true,
      text: first?.type === "text" ? first.text : "",
    };
  };

  const lagging = await runWith({
    asks: [],
    versionOpener: copyOpener(earlier.at),
    liveOpener: copyOpener(earlier.at),
    routes: source(changed),
  });
  expect(lagging.calls).toEqual([]);
  expect(lagging.isError).toBe(true);
  expect(lagging.text).toContain("a copy of ask dispatch://LEGION-100/ask/ask-source");
  expect(lagging.text).toContain("wait for that version");

  const settled = await runWith({
    asks: [],
    versionOpener: copyOpener(changed.at),
    liveOpener: copyOpener(changed.at),
    routes: source(changed),
  });
  expect(settled.isError).toBe(false);
  expect(registrations(settled.calls)).toHaveLength(1);
});

||||||| below both
const ROOT_SPEC = "d2f1c6b4-8e07-4a53-9c1d-6b8f2e5a7093";
const ROOT_VERIFICATION = "3b9e7f10-5c2d-4e8a-9f61-0a7d2c4b8e15";
const ANCESTOR_SPEC = "6f4a2c8e-1b3d-4f5a-8c7e-9d0b1a2c3e4f";
const ANCESTOR_VERIFICATION = "9a8b7c6d-5e4f-4a3b-8c2d-1e0f9a8b7c6d";

const OPEN_QUESTION = "Which store holds the export?";

const ownAsk = (
  state: "open" | "answered",
  answer?: { readonly user: string; readonly at: string }
) => ({
  id: "ask-b-1",
  kind: "question",
  block_id: "b-1",
  block_artifact: { id: ROOT_SPEC },
  state,
  question: OPEN_QUESTION,
  ...(answer === undefined ? {} : { answer: { ...answer, selected: [], text: null } }),
});

interface AskBlock {
  readonly asks: readonly unknown[];
  readonly versionOpener: string;
  readonly liveAsks?: readonly unknown[];
  readonly liveOpener?: string;
  readonly routes?: Readonly<Record<string, unknown>>;
}

const OPEN_BLOCK: AskBlock = {
  asks: [ownAsk("open")],
  versionOpener: ':::ask{#b-1 urgency="med" multiple="false" state="open"}',
  liveAsks: [{ block_id: "b-1", state: "open" }],
};

const basisCall = {
  op: "register_gate",
  issue: "LEGION-208",
  artifactId: "spec",
  version: 4,
  step: "spec",
  basis: "dispatch://LEGION-100/spec",
  basisVersion: 3,
  reason: "LEGION-208's checks serve P2 of LEGION-100's approved spec.",
};

const ROOT_READ = "/api/v1/issues/LEGION-208?referenced_by_count=none&versions=latest";
const ANCESTOR_READ = "/api/v1/issues/LEGION-100?referenced_by_count=none&versions=latest";

function treeDispatch(block?: AskBlock) {
  const document = (id: string, slug: string, name: string, primary: boolean, latest: number) => ({
    id,
    slug,
    name,
    kind: "doc",
    primary,
    approval: { state: "draft", latest_version: latest },
  });
  const board = fakeDispatchFetch({
    routes: {
      "/api/v1/issues/LEGION-208": {
        key: "LEGION-208",
        primary_artifact_id: ROOT_SPEC,
        artifacts: [
          document(ROOT_SPEC, "spec", "spec.md", true, 4),
          document(ROOT_VERIFICATION, "verification-md", "verification.md", false, 2),
        ],
      },
      "/api/v1/issues/LEGION-100": {
        key: "LEGION-100",
        primary_artifact_id: ANCESTOR_SPEC,
        artifacts: [
          document(ANCESTOR_SPEC, "spec", "spec.md", true, 3),
          document(ANCESTOR_VERIFICATION, "verification-md", "verification.md", false, 5),
        ],
      },
      [`/api/v2/artifacts/${ROOT_SPEC}`]: {
        id: ROOT_SPEC,
        blocks: block === undefined ? [] : [{ id: "b-1", type: "ask", from: 0, to: 90 }],
      },
      [`/api/v2/artifacts/${ROOT_VERIFICATION}`]: { id: ROOT_VERIFICATION, blocks: [] },
      ...(block === undefined
        ? {}
        : {
            "/api/v1/issues/LEGION-208/asks": block.asks,
            [`/api/v1/artifacts/${ROOT_SPEC}/versions/4`]: {
              number: 4,
              markdown: `## Export\n\n${block.versionOpener}\n${OPEN_QUESTION}\n:::`,
            },
            [`/api/v1/artifacts/${ROOT_SPEC}/text`]: {
              markdown: `## Export\n\n${block.liveOpener ?? ':::ask{#b-1 urgency="med" multiple="false"}'}\n${OPEN_QUESTION}\n:::`,
              token: "sha256:live",
              version: 4,
              ...(block.liveAsks === undefined ? {} : { asks: block.liveAsks }),
            },
            ...block.routes,
          }),
    },
  });
  return {
    paths: board.paths,
    dispatch: async () =>
      new DispatchClient("http://dispatch.test", bearerCredential(DISPATCH_TOKEN), board.fetchImpl),
  };
}

const gateTool = (
  daemon: () => LegionDaemonClient,
  dispatch: () => Promise<DispatchClient | undefined>,
  sessionIssue = "LEGION-208"
) =>
  createLegionTool({
    pi,
    daemon,
    controllerGrant: noControllerGrant,
    onUpdateAnswered: () => undefined,
    handoffReport: noHandoffReport,
    branchHead: noBranchHead,
    dispatch,
    session: () => claimSession("architect", sessionIssue),
  });

const registrations = (calls: ReadonlyArray<readonly [string, object | undefined]>) =>
  calls.filter(([route]) => route === "gateRegister").map(([, body]) => body);

test("register_gate takes the document reference the Dispatch tools take, and registers its id", async () => {
  const { calls, daemon } = recordingDaemon({});
  const { paths, dispatch } = treeDispatch();
  const run = (
    artifactId: string,
    issue = "LEGION-208",
    sessionIssue = "LEGION-208",
    pane: () => Promise<DispatchClient | undefined> = dispatch
  ) =>
    gateTool(daemon, pane, sessionIssue).execute(
      "",
      { op: "register_gate", issue, artifactId, version: 4 },
      undefined,
      undefined,
      context()
    );
  const registration = {
    grantId: "grant-208",
    issue: "LEGION-208",
    artifactId: ROOT_SPEC,
    version: 4,
  };

  await expect(run("spec")).resolves.toMatchObject({ details: {} });
  await expect(run(ROOT_SPEC)).resolves.toMatchObject({ details: {} });
  expect(registrations(calls)).toEqual([registration, registration]);
  expect(paths).toEqual([ROOT_READ]);

  const sent = calls.length;
  const root = "the design gate belongs to the tree root LEGION-208";
  const refusals = [
    [
      await run("notes"),
      'register_gate could not look up document \\"notes\\" on LEGION-208 in Dispatch: document \\"notes\\" not found by slug',
    ],
    [
      await run("spec", "LEGION-208", "LEGION-208", async () => undefined),
      'register_gate cannot look up document \\"spec\\" on LEGION-208: this pane has no Dispatch configured; pass the document\'s id',
    ],
    [await run("spec", "LEGION-208", "LEGION-209"), `${root}; its root architect registers it`],
    [await run("spec", "LEGION-209"), `${root}; register it there`],
  ] as const;
  for (const [result, message] of refusals) {
    expect(result.isError).toBe(true);
    expect(JSON.stringify(result.content)).toContain(message);
  }
  expect(calls).toHaveLength(sent);
  expect(paths).toEqual([
    ROOT_READ,
    ROOT_READ,
    "/api/v1/issues/LEGION-208/artifacts?include_deleted=true&versions=latest",
  ]);
});

test("register_gate resolves a basis reference on the issue it names, and sends the basis, its version and the reason", async () => {
  const { calls, daemon } = recordingDaemon({});
  const { paths, dispatch } = treeDispatch();
  const reason = "LEGION-208 is a view on LEGION-100: its checks serve P2 of the approved spec.";
  const register = async (
    artifactId: string,
    version: number,
    step: string,
    basis: string,
    basisVersion: number
  ) => {
    const read = paths.length;
    const result = await gateTool(daemon, dispatch).execute(
      "",
      {
        op: "register_gate",
        issue: "LEGION-208",
        artifactId,
        version,
        step,
        basis,
        basisVersion,
        reason,
      },
      undefined,
      undefined,
      context()
    );
    expect(result).toMatchObject({ details: {} });
    expect(result.isError).toBeUndefined();
    return paths.slice(read);
  };

  expect(await register("spec", 4, "spec", "dispatch://LEGION-100/spec", 3)).toEqual([
    ROOT_READ,
    `/api/v2/artifacts/${ROOT_SPEC}?include=blocks`,
    ANCESTOR_READ,
  ]);
  expect(
    await register(
      "verification-md",
      2,
      "criteria",
      "dispatch://LEGION-100/artifact/verification-md@v5",
      5
    )
  ).toEqual([ROOT_READ, `/api/v2/artifacts/${ROOT_VERIFICATION}?include=blocks`, ANCESTOR_READ]);
  expect(await register(ROOT_SPEC, 4, "spec", ANCESTOR_SPEC, 3)).toEqual([
    ROOT_READ,
    `/api/v2/artifacts/${ROOT_SPEC}?include=blocks`,
  ]);

  const registered = { grantId: "grant-208", issue: "LEGION-208", reason };
  expect(registrations(calls)).toEqual([
    {
      ...registered,
      artifactId: ROOT_SPEC,
      version: 4,
      step: "spec",
      basisArtifactId: ANCESTOR_SPEC,
      basisVersion: 3,
    },
    {
      ...registered,
      artifactId: ROOT_VERIFICATION,
      version: 2,
      step: "criteria",
      basisArtifactId: ANCESTOR_VERIFICATION,
      basisVersion: 5,
    },
    {
      ...registered,
      artifactId: ROOT_SPEC,
      version: 4,
      step: "spec",
      basisArtifactId: ANCESTOR_SPEC,
      basisVersion: 3,
    },
  ]);
});

test("register_gate refuses a basis reference whose artifact id is no document of the issue it names", async () => {
  const { calls, daemon } = recordingDaemon({});
  const { paths, dispatch } = treeDispatch();
  const register = (basis: string) =>
    gateTool(daemon, dispatch).execute(
      "",
      {
        op: "register_gate",
        issue: "LEGION-208",
        artifactId: "spec",
        version: 4,
        step: "spec",
        basis,
        basisVersion: 3,
        reason: "LEGION-208's checks serve P2 of LEGION-100's approved spec.",
      },
      undefined,
      undefined,
      context()
    );

  await expect(register(`dispatch://LEGION-100/artifact/${ROOT_SPEC}`)).resolves.toEqual({
    content: [
      {
        type: "text",
        text: `register_gate could not look up document "${ROOT_SPEC}" on LEGION-100 in Dispatch: document "${ROOT_SPEC}" not found by slug; this issue's documents: spec (spec.md), verification-md (verification.md)`,
      },
    ],
    details: {},
    isError: true,
  });
  expect(calls).toEqual([]);
  expect(paths).toEqual([
    ROOT_READ,
    `/api/v2/artifacts/${ROOT_SPEC}?include=blocks`,
    ANCESTOR_READ,
    "/api/v1/issues/LEGION-100/artifacts?include_deleted=true&versions=latest",
  ]);

  await expect(register(`dispatch://LEGION-100/artifact/${ANCESTOR_SPEC}`)).resolves.toMatchObject({
    details: {},
  });
  expect(registrations(calls)).toEqual([
    {
      grantId: "grant-208",
      issue: "LEGION-208",
      artifactId: ROOT_SPEC,
      version: 4,
      step: "spec",
      basisArtifactId: ANCESTOR_SPEC,
      basisVersion: 3,
      reason: "LEGION-208's checks serve P2 of LEGION-100's approved spec.",
    },
  ]);
});

test("register_gate refuses a basis named in part, or one that names no issue's document, before Dispatch or the daemon is asked anything", async () => {
  const { calls, daemon } = recordingDaemon({});
  const { paths, dispatch } = treeDispatch();
  const tool = gateTool(daemon, dispatch);
  const reason = "LEGION-208's checks serve P2 of LEGION-100's approved spec.";
  const forms =
    "register_gate's basis is the ancestor's document as dispatch://<KEY>/spec, dispatch://<KEY>/artifact/<slug> or its artifact id";
  const together = "register_gate takes basis, basisVersion and reason together or not at all";
  const refusals = [
    [
      { basis: "dispatch://LEGION-100/spec" },
      `${together}; this call names basis without basisVersion and reason`,
    ],
    [
      { basis: "dispatch://LEGION-100/spec", basisVersion: 3 },
      `${together}; this call names basis and basisVersion without reason`,
    ],
    [
      { basisVersion: 3, reason },
      `${together}; this call names basisVersion and reason without basis`,
    ],
    [{ reason }, `${together}; this call names reason without basis and basisVersion`],
    [
      { basis: "dispatch://LEGION-100/spec", basisVersion: 0, reason },
      "register_gate's basisVersion is a positive integer",
    ],
    [{ basis: "spec", basisVersion: 3, reason }, `${forms}, not "spec"`],
    [
      { basis: "dispatch://LEGION-100/spec#b-p2", basisVersion: 3, reason },
      `${forms}, not "dispatch://LEGION-100/spec#b-p2"`,
    ],
    [
      { basis: "dispatch://LEGION-100/artifact/verification-md@v4", basisVersion: 5, reason },
      "register_gate's basis dispatch://LEGION-100/artifact/verification-md@v4 names version 4, not basisVersion 5",
    ],
  ] as const;
  for (const [basis, text] of refusals) {
    await expect(
      tool.execute(
        "",
        { op: "register_gate", issue: "LEGION-208", artifactId: "spec", version: 4, ...basis },
        undefined,
        undefined,
        context()
      )
    ).resolves.toEqual({ content: [{ type: "text", text }], details: {}, isError: true });
  }
  expect(calls).toEqual([]);
  expect(paths).toEqual([]);
});

test("register_gate refuses a basis while the root's document holds an open ask block, before the daemon is asked anything", async () => {
  const { calls, daemon } = recordingDaemon({});
  const { paths, dispatch } = treeDispatch(OPEN_BLOCK);

  const refused = await gateTool(daemon, dispatch).execute(
    "",
    basisCall,
    undefined,
    undefined,
    context()
  );
  expect(refused.isError).toBe(true);
  const [refusal] = refused.content;
  const lines = refusal?.type === "text" ? refusal.text.split("\n") : [];
  expect(lines.slice(0, 2)).toEqual([
    "legion register_gate was not called: spec.md (version 4) has 1 open ask block. A basis opens the step with no person's review of this document, so its open question would go unanswered, and answering one writes a new version, which this registration does not name.",
    `- ${JSON.stringify(OPEN_QUESTION)} (block b-1, ask ask-b-1)`,
  ]);
  expect(lines[2]).toStartWith("Do not register on a basis over an open block.");
  expect(calls).toEqual([]);
  expect([...paths].sort()).toEqual(
    [
      ROOT_READ,
      `/api/v2/artifacts/${ROOT_SPEC}?include=blocks`,
      "/api/v1/issues/LEGION-208/asks",
      `/api/v1/artifacts/${ROOT_SPEC}/versions/4`,
    ].sort()
  );

  await expect(
    gateTool(daemon, async () => undefined).execute("", basisCall, undefined, undefined, context())
  ).resolves.toEqual({
    content: [
      {
        type: "text",
        text: "register_gate cannot register LEGION-208 on a basis: this pane has no Dispatch configured, where the tool reads the root's document for an open ask block",
      },
    ],
    details: {},
    isError: true,
  });
  expect(calls).toEqual([]);

  const read = paths.length;
  await expect(
    gateTool(daemon, dispatch).execute(
      "",
      { op: "register_gate", issue: "LEGION-208", artifactId: ROOT_SPEC, version: 4, step: "spec" },
      undefined,
      undefined,
      context()
    )
  ).resolves.toMatchObject({ details: {} });
  expect(registrations(calls)).toEqual([
    { grantId: "grant-208", issue: "LEGION-208", artifactId: ROOT_SPEC, version: 4, step: "spec" },
  ]);
  expect(paths).toHaveLength(read);
});

test("register_gate on a basis waits for the saved version to record an answered ask or copy settled", async () => {
  const runWith = async (block: AskBlock) => {
    const { calls, daemon } = recordingDaemon({});
    const { dispatch, paths } = treeDispatch(block);
    const result = await gateTool(daemon, dispatch).execute(
      "",
      basisCall,
      undefined,
      undefined,
      context()
    );
    const [first] = result.content;
    return {
      calls,
      paths,
      isError: result.isError === true,
      text: first?.type === "text" ? first.text : "",
    };
  };
  const answer = { user: "alice", at: "2026-11-20T10:00:00Z" };
  const changed = { user: "alice", at: "2026-11-20T10:05:00Z" };
  const answeredLive = (at: string) => ({
    block_id: "b-1",
    state: "answered",
    answered_by: answer.user,
    answered_at: at,
    selected: [],
  });
  const answerAt = (at: string) =>
    ` state="answered" answered_by="${answer.user}" answered_at="${at}"`;
  const recordedAnswer = answerAt(answer.at);
  const ownOpener = (recorded = "") => `:::ask{#b-1 urgency="med" multiple="false"${recorded}}`;
  const copySource = {
    copied_from: "ask-source",
    copied_from_document: "dispatch://LEGION-100/spec",
  };
  const copyOpener = (recorded = "") =>
    `:::ask{#b-1 urgency="med" multiple="false"${recorded} copied_from="${copySource.copied_from}" copied_from_document="${copySource.copied_from_document}"}`;
  const sourceAnswered = (at: string) => ({
    "/api/v1/asks/ask-source": {
      ask: {
        id: "ask-source",
        kind: "question",
        block_id: "b-src",
        block_artifact: { id: ANCESTOR_SPEC },
        state: "answered",
        question: OPEN_QUESTION,
        answer: { user: answer.user, at, selected: [], text: null },
      },
    },
  });

  const unansweredOwn = await runWith({
    asks: [ownAsk("open")],
    versionOpener: ownOpener(),
    liveAsks: [{ block_id: "b-1", state: "open" }],
  });
  expect(unansweredOwn.isError).toBe(true);
  expect(unansweredOwn.calls).toEqual([]);
  expect(unansweredOwn.text).toContain("legion register_gate was not called");
  expect(unansweredOwn.text).toContain("(block b-1, ask ask-b-1)");
  expect(unansweredOwn.text).not.toContain("still open in version 4");

  const unsettledOwn = await runWith({
    asks: [ownAsk("answered", answer)],
    versionOpener: ownOpener(),
    liveAsks: [answeredLive(answer.at)],
  });
  expect(unsettledOwn.isError).toBe(true);
  expect(unsettledOwn.calls).toEqual([]);
  expect(unsettledOwn.text).toContain("answered but still open in version 4");
  expect(unsettledOwn.text).toContain("wait for that version");

  const changedOwn = await runWith({
    asks: [ownAsk("answered", changed)],
    versionOpener: ownOpener(recordedAnswer),
    liveAsks: [answeredLive(changed.at)],
  });
  expect(changedOwn.isError).toBe(true);
  expect(changedOwn.calls).toEqual([]);
  expect(changedOwn.text).toContain("answered but still open in version 4");
  expect(changedOwn.text).toContain("wait for that version");

  const settledOwn = await runWith({
    asks: [ownAsk("answered", answer)],
    versionOpener: ownOpener(recordedAnswer),
    liveAsks: [answeredLive(answer.at)],
  });
  expect(settledOwn.isError).toBe(false);
  expect(registrations(settledOwn.calls)).toHaveLength(1);

  const changedSettledOwn = await runWith({
    asks: [ownAsk("answered", changed)],
    versionOpener: ownOpener(answerAt(changed.at)),
    liveAsks: [answeredLive(changed.at)],
  });
  expect(changedSettledOwn.isError).toBe(false);
  expect(registrations(changedSettledOwn.calls)).toHaveLength(1);

  const unsettledOwnBefore = await runWith({
    asks: [ownAsk("answered", answer)],
    versionOpener: ownOpener(' state="open"'),
    liveOpener: ownOpener(recordedAnswer),
  });
  expect(unsettledOwnBefore.isError).toBe(true);
  expect(unsettledOwnBefore.calls).toEqual([]);
  expect(unsettledOwnBefore.text).toContain("(block b-1, ask ask-b-1), answered but still open");
  expect(unsettledOwnBefore.text).toContain("wait for that version");

  const changedOwnBefore = await runWith({
    asks: [ownAsk("answered", changed)],
    versionOpener: ownOpener(recordedAnswer),
    liveOpener: ownOpener(answerAt(changed.at)),
  });
  expect(changedOwnBefore.isError).toBe(true);
  expect(changedOwnBefore.calls).toEqual([]);
  expect(changedOwnBefore.text).toContain("(block b-1, ask ask-b-1), answered but still open");
  expect(changedOwnBefore.text).toContain("wait for that version");

  const settledOwnBefore = await runWith({
    asks: [ownAsk("answered", answer)],
    versionOpener: ownOpener(recordedAnswer),
    liveOpener: ownOpener(recordedAnswer),
  });
  expect(settledOwnBefore.isError).toBe(false);
  expect(registrations(settledOwnBefore.calls)).toHaveLength(1);
  const changedSettledOwnBefore = await runWith({
    asks: [ownAsk("answered", changed)],
    versionOpener: ownOpener(answerAt(changed.at)),
    liveOpener: ownOpener(answerAt(changed.at)),
  });
  expect(changedSettledOwnBefore.isError).toBe(false);
  expect(registrations(changedSettledOwnBefore.calls)).toHaveLength(1);

  const openCopy = await runWith({
    asks: [],
    versionOpener: copyOpener(),
    liveAsks: [{ block_id: "b-1", state: "open", ...copySource }],
  });
  expect(openCopy.isError).toBe(true);
  expect(openCopy.calls).toEqual([]);
  expect(openCopy.text).toContain("a copy of ask dispatch://LEGION-100/ask/ask-source");
  expect(openCopy.text).toContain("answer it there");

  const unsettledCopy = await runWith({
    asks: [],
    versionOpener: copyOpener(),
    liveAsks: [{ ...answeredLive(answer.at), ...copySource }],
  });
  expect(unsettledCopy.isError).toBe(true);
  expect(unsettledCopy.calls).toEqual([]);
  expect(unsettledCopy.text).toContain("a copy of ask dispatch://LEGION-100/ask/ask-source");
  expect(unsettledCopy.text).toContain("answered but still open in version 4");
  expect(unsettledCopy.text).toContain("wait for that version");

  const changedCopy = await runWith({
    asks: [],
    versionOpener: copyOpener(recordedAnswer),
    liveAsks: [{ ...answeredLive(changed.at), ...copySource }],
  });
  expect(changedCopy.isError).toBe(true);
  expect(changedCopy.calls).toEqual([]);
  expect(changedCopy.text).toContain("a copy of ask dispatch://LEGION-100/ask/ask-source");
  expect(changedCopy.text).toContain("answered but still open in version 4");
  expect(changedCopy.text).toContain("wait for that version");

  const resolvedCopy = await runWith({
    asks: [],
    versionOpener: copyOpener(),
    liveAsks: [{ block_id: "b-1", state: "resolved", ...copySource }],
  });
  expect(resolvedCopy.isError).toBe(true);
  expect(resolvedCopy.calls).toEqual([]);
  expect(resolvedCopy.text).toContain(
    "a copy of ask dispatch://LEGION-100/ask/ask-source on LEGION-100 spec, resolved but still open in version 4: write the decision into the text with dispatch doc-edit, which writes a version that carries it"
  );

  const settledCopy = await runWith({
    asks: [],
    versionOpener: copyOpener(recordedAnswer),
    liveAsks: [{ ...answeredLive(answer.at), ...copySource }],
  });
  expect(settledCopy.isError).toBe(false);
  expect(registrations(settledCopy.calls)).toHaveLength(1);

  const changedSettledCopy = await runWith({
    asks: [],
    versionOpener: copyOpener(answerAt(changed.at)),
    liveAsks: [{ ...answeredLive(changed.at), ...copySource }],
  });
  expect(changedSettledCopy.isError).toBe(false);
  expect(registrations(changedSettledCopy.calls)).toHaveLength(1);
  expect(changedSettledCopy.paths).not.toContain("/api/v1/asks/ask-source");

  const unsettledCopyBefore = await runWith({
    asks: [],
    versionOpener: copyOpener(' state="open"'),
    liveOpener: copyOpener(' state="open"'),
    routes: sourceAnswered(answer.at),
  });
  expect(unsettledCopyBefore.isError).toBe(true);
  expect(unsettledCopyBefore.calls).toEqual([]);
  expect(unsettledCopyBefore.text).toContain(
    "a copy of ask dispatch://LEGION-100/ask/ask-source on LEGION-100 spec, answered but still open in version 4"
  );
  expect(unsettledCopyBefore.text).toContain("wait for that version");

  const settledCopyBefore = await runWith({
    asks: [],
    versionOpener: copyOpener(recordedAnswer),
    liveOpener: copyOpener(recordedAnswer),
    routes: sourceAnswered(answer.at),
  });
  expect(settledCopyBefore.isError).toBe(false);
  expect(registrations(settledCopyBefore.calls)).toHaveLength(1);
  expect(settledCopyBefore.paths.filter((path) => path === "/api/v1/asks/ask-source")).toHaveLength(
    1
  );
});

test("register_gate on a basis waits for a copy whose source's answer changed on a Dispatch of the release before", async () => {
  const earlier = { user: "alice", at: "2026-11-20T10:00:00Z" };
  const changed = { user: "alice", at: "2026-11-20T10:05:00Z" };
  const recorded = (at: string) => ` state="answered" answered_by="alice" answered_at="${at}"`;
  const copyOpener = (at: string) =>
    `:::ask{#b-1 urgency="med" multiple="false"${recorded(at)} copied_from="ask-source" copied_from_document="dispatch://LEGION-100/spec"}`;
  const source = (answer: { readonly user: string; readonly at: string }) => ({
    "/api/v1/asks/ask-source": {
      ask: {
        id: "ask-source",
        kind: "question",
        block_id: "b-src",
        block_artifact: { id: ANCESTOR_SPEC },
        state: "answered",
        question: OPEN_QUESTION,
        answer: { ...answer, selected: [], text: null },
      },
    },
    [`/api/v1/artifacts/${ANCESTOR_SPEC}/text`]: {
      markdown: `## Source\n\n:::ask{#b-src urgency="med" multiple="false"${recorded(answer.at)}}\n${OPEN_QUESTION}\n:::`,
      token: "sha256:source",
      version: 3,
    },
  });
  const runWith = async (block: AskBlock) => {
    const { calls, daemon } = recordingDaemon({});
    const { dispatch } = treeDispatch(block);
    const result = await gateTool(daemon, dispatch).execute(
      "",
      basisCall,
      undefined,
      undefined,
      context()
    );
    const [first] = result.content;
    return {
      calls,
      isError: result.isError === true,
      text: first?.type === "text" ? first.text : "",
    };
  };

  const lagging = await runWith({
    asks: [],
    versionOpener: copyOpener(earlier.at),
    liveOpener: copyOpener(earlier.at),
    routes: source(changed),
  });
  expect(lagging.calls).toEqual([]);
  expect(lagging.isError).toBe(true);
  expect(lagging.text).toContain("a copy of ask dispatch://LEGION-100/ask/ask-source");
  expect(lagging.text).toContain("wait for that version");

  const settled = await runWith({
    asks: [],
    versionOpener: copyOpener(changed.at),
    liveOpener: copyOpener(changed.at),
    routes: source(changed),
  });
  expect(settled.isError).toBe(false);
  expect(registrations(settled.calls)).toHaveLength(1);
});

=======
>>>>>>> main
test("take_task sends the source task with a grant for the architect's current issue", async () => {
  const taken = { issue: "SOURCE-12", task: "@plan", attempt: "source-plan-attempt" };
  const { daemon, posted } = goldenDaemon({
    "/legion/v1/grants": "grant.json",
    "/legion/v1/tasks/take": { status: 200, body: taken },
  });
  const tool = createLegionTool({
    pi,
    daemon,
    controllerGrant: noControllerGrant,
    onUpdateAnswered: () => undefined,
    handoffReport: noHandoffReport,
    branchHead: noBranchHead,
    dispatch: noDispatch,
    session: () => claimSession("architect", "LEGION-209"),
  });
  await expect(
    tool.execute(
      "",
      { op: "take_task", issue: "SOURCE-12", task: "@plan" },
      undefined,
      undefined,
      context()
    )
  ).resolves.toMatchObject({ details: taken });
  expect(posted).toEqual([
    [
      "/legion/v1/grants",
      { sessionId: "ses_208", secret: CLAIM_SECRET, tree: "LEGION-208", issue: "LEGION-209" },
    ],
    [
      "/legion/v1/tasks/take",
      { grantId: daemonFixture("grant.json").grantId, issue: "SOURCE-12", task: "@plan" },
    ],
  ]);
  await expect(
    tool.execute(
      "",
      { op: "take_task", issue: "SOURCE-12", task: " " },
      undefined,
      undefined,
      context()
    )
  ).resolves.toMatchObject({ content: [{ type: "text", text: "take_task requires task" }] });
  expect(posted).toHaveLength(2);
});

test("register_plan takes the document reference the Dispatch tools take and answers the plan Legion took", async () => {
  const plan = "8f14e45f-ceea-467f-a0e6-1d8b2f8c9d11";
  const taken = {
    plan: {
      version: 3,
      added: ["b"],
      tasks: [
        {
          id: "a",
          steps: ["implementer", "reviewer"],
          needs: [],
          running: [{ kind: "step", place: 2, role: "reviewer" }],
        },
        { id: "b", steps: ["implementer", "reviewer"], needs: ["a"] },
      ],
    },
  };
  const planDocuments = [
    {
      id: plan,
      slug: "plan-md",
      name: "plan.md",
      kind: "doc",
      primary: false,
      approval: { state: "draft", latest_version: 3 },
    },
  ];
  const board = fakeDispatchFetch({
    routes: {
      "/api/v1/issues/LEGION-209": {
        key: "LEGION-209",
        artifacts: planDocuments,
      },
      "/api/v1/issues/LEGION-209/artifacts": planDocuments,
    },
  });
  const { calls, daemon } = recordingDaemon({ answers: { planRegister: taken } });
  const run = (
    parameters: Record<string, unknown>,
    sessionIssue = "LEGION-208",
    client: () => LegionDaemonClient = daemon,
    dispatch: () => Promise<DispatchClient | undefined> = async () =>
      new DispatchClient("http://dispatch.test", bearerCredential(DISPATCH_TOKEN), board.fetchImpl)
  ) =>
    createLegionTool({
      pi,
      daemon: client,
      controllerGrant: noControllerGrant,
      onUpdateAnswered: () => undefined,
      handoffReport: noHandoffReport,
      branchHead: noBranchHead,
      dispatch,
      session: () => claimSession("architect", sessionIssue),
    }).execute("", { op: "register_plan", ...parameters }, undefined, undefined, context());

  await expect(run({ issue: "LEGION-209", artifactId: "plan.md", version: 3 })).resolves.toEqual({
    content: [{ type: "text", text: JSON.stringify(taken) }],
    details: taken,
  });
  await expect(
    run({ issue: "LEGION-209", artifactId: plan, version: 3 }, "LEGION-209")
  ).resolves.toMatchObject({ details: taken });
  expect(board.paths).toContain("/api/v1/issues/LEGION-209/artifacts?include_deleted=true");
  expect(board.paths.every((path) => path.startsWith("/api/v1/issues/LEGION-209"))).toBe(true);
  const registration = { grantId: "grant-208", issue: "LEGION-209", artifactId: plan, version: 3 };
  expect(calls.filter(([route]) => route === "planRegister")).toEqual([
    ["planRegister", registration],
    ["planRegister", registration],
  ]);

  const real = goldenDaemon({
    "/legion/v1/grants": "grant.json",
    "/legion/v1/plans/register": { status: 200, body: taken },
  });
  await expect(
    run({ issue: "LEGION-209", artifactId: plan, version: 3 }, "LEGION-209", real.daemon)
  ).resolves.toEqual({ content: [{ type: "text", text: JSON.stringify(taken) }], details: taken });

  const cancellations = [{ task: "drop", reason: "Retire the duplicate check. Keep its report." }];
  await expect(
    run(
      { issue: "LEGION-209", artifactId: plan, version: 3, cancellations },
      "LEGION-209",
      real.daemon
    )
  ).resolves.toMatchObject({ details: taken });
  const httpRegistration = { ...registration, grantId: "grant-for-one-command" };
  expect(real.posted.filter(([route]) => route === "/legion/v1/plans/register")).toEqual([
    ["/legion/v1/plans/register", httpRegistration],
    ["/legion/v1/plans/register", { ...httpRegistration, cancellations }],
  ]);

  const lookups = board.paths.length;
  const before = calls.length;
  for (const [parameters, text] of [
    [{ artifactId: "plan", version: 1 }, "register_plan requires issue"],
    [{ issue: "LEGION-209", version: 1 }, "register_plan requires artifactId"],
    [
      { issue: "LEGION-209", artifactId: "plan" },
      "register_plan requires a positive integer version",
    ],
    [
      { issue: "LEGION-209", artifactId: "plan", version: 0 },
      "register_plan requires a positive integer version",
    ],
    [
      { issue: "LEGION-209", artifactId: "plan", version: 1.5 },
      "register_plan requires a positive integer version",
    ],
  ] as const) {
    await expect(run(parameters)).resolves.toEqual({
      content: [{ type: "text", text }],
      details: {},
      isError: true,
    });
  }
  expect(calls).toHaveLength(before);
  expect(board.paths).toHaveLength(lookups);

  const sent = calls.length;
  await expect(run({ issue: "LEGION-209", artifactId: "notes", version: 3 })).resolves.toEqual({
    content: [
      {
        type: "text",
        text: expect.stringContaining(
          'register_plan could not look up document "notes" on LEGION-209 in Dispatch: document "notes" not found by slug'
        ),
      },
    ],
    details: {},
    isError: true,
  });
  await expect(
    run(
      { issue: "LEGION-209", artifactId: "plan.md", version: 3 },
      "LEGION-208",
      daemon,
      async () => undefined
    )
  ).resolves.toEqual({
    content: [
      {
        type: "text",
        text: 'register_plan cannot look up document "plan.md" on LEGION-209: this pane has no Dispatch configured; pass the document\'s id',
      },
    ],
    details: {},
    isError: true,
  });
  expect(calls).toHaveLength(sent);
});

test("register_plan forwards native disposition from the public tool schema to the daemon", async () => {
  const taken = { plan: { version: 2, tasks: [{ id: "continued", role: "implementer" }] } };
  const real = goldenDaemon({
    "/legion/v1/grants": "grant.json",
    "/legion/v1/plans/register": { status: 200, body: taken },
  });
  const board = treeDispatch();
  const tool = createLegionTool({
    pi,
    daemon: real.daemon,
    controllerGrant: noControllerGrant,
    onUpdateAnswered: () => undefined,
    handoffReport: noHandoffReport,
    branchHead: noBranchHead,
    dispatch: board.dispatch,
    session: () => claimSession("architect"),
  });
  expect(tool.description).toContain("at least one authored task");
  const request = {
    issue: "LEGION-209",
    artifactId: CHILD_PLAN,
    version: 2,
    cancellations: [{ task: "duplicate", reason: "Keep its previous work." }],
    transfers: [{ task: "obsolete", binding: "continued" }],
    archives: [
      {
        task: "duplicate",
        repository: "example/source",
        tag: "retained/v2",
        commit: "a0123456789abcdef0123456789abcdef0123456",
      },
    ],
  };
  const parameters = (tool.parameters as z.ZodType<Record<string, unknown>>).parse({
    op: "register_plan",
    ...request,
  });
  await expect(
    tool.execute("", parameters, undefined, undefined, context())
  ).resolves.toMatchObject({ details: taken });
  expect(board.paths).toEqual(["/api/v1/issues/LEGION-209?referenced_by_count=none"]);
  expect(real.posted.filter(([route]) => route === "/legion/v1/plans/register")).toEqual([
    ["/legion/v1/plans/register", { grantId: "grant-for-one-command", ...request }],
  ]);
});

// If this test fails because it is brittle, delete it.
test("register_plan passes on the daemon's refusal of a plan with its code and every reason", async () => {
  const refusal = Object.assign(
    new Error(
      "POST /legion/v1/plans/register failed with 409 PLAN_REFUSED: Legion refused this plan and recorded nothing: step 2 of task a names the role prober, which neither Legion, the plan nor the repository's .legion/roles defines."
    ),
    { code: "PLAN_REFUSED" }
  );
  const { daemon } = recordingDaemon({ answers: { planRegister: refusal } });
  const result = await createLegionTool({
    pi,
    daemon,
    controllerGrant: noControllerGrant,
    onUpdateAnswered: () => undefined,
    handoffReport: noHandoffReport,
    branchHead: noBranchHead,
    dispatch: treeDispatch().dispatch,
    session: () => claimSession("architect"),
  }).execute(
    "",
    {
      op: "register_plan",
      issue: "LEGION-209",
      artifactId: CHILD_PLAN,
      version: 2,
    },
    undefined,
    undefined,
    context()
  );
  expect(result.isError).toBe(true);
  expect(JSON.stringify(result.content)).toContain("409 PLAN_REFUSED");
  expect(JSON.stringify(result.content)).toContain("step 2 of task a names the role prober");
});

const paneEnv = { LEGION_WORKSPACE: "/workspaces/LEGION-208", LEGION_ISSUE: "LEGION-208" };
const TIP = "210d53a9d1b109df97fbb5dd5041d659dbab1323";
const STANDING = "c0de0000000000000000000000000000000000ff";
const reportNaming = (head?: string) =>
  JSON.stringify({
    schemaVersion: 1,
    issue: "LEGION-208",
    ...(head === undefined ? {} : { head }),
  });
const REPORT = reportNaming(TIP);

function paneJj(standing = STANDING, pushed = true): JjRunner {
  return async (args) => {
    const revision = args[2] ?? "";
    if (revision === "@-") return standing;
    if (revision.startsWith("remote_bookmarks(") && revision.endsWith(` & ${standing}::`)) {
      return pushed ? TIP : "";
    }
    throw new Error(`unexpected jj ${args.join(" ")}`);
  };
}

function paneReport(jj: JjRunner = paneJj()): HandoffReporter {
  return (issue, role, report) =>
    findHandoffReport({
      ...issue,
      role,
      env: paneEnv,
      jj,
      ...(report === undefined ? {} : { report }),
    });
}

const stateAt = (phase: LegionPhase) => ({
  issues: {
    "LEGION-208": { key: "LEGION-208", phase },
    "LEGION-209": { key: "LEGION-209", phase: "admitted" },
  },
});

test("a reviewer of a task that stands behind the issue's phase reports its own step", async () => {
  const fixture = daemonFixture("task-dirs.json") as {
    cases: { name: string; workspace: string; branch: string; dir?: string }[];
  };
  const row = fixture.cases.find((row) => row.name === "a slug's first give");
  if (row?.dir === undefined)
    throw new Error("the task-dirs fixture has no directory for a first give");
  const branch = row.branch.replace("WIDGETS-42", "LEGION-208");
  const workspace = row.dir.replace("widgets-42", "legion-208");
  const { calls, daemon } = recordingDaemon({
    state: {
      issues: {
        "LEGION-208": {
          phase: "implementing",
          completionPhase: "reviewing",
          tasks: [
            {
              agent: "reviewer",
              claim: roleToken("omp", "LEGION-208", "reviewer"),
              state: "running",
              phase: "reviewing",
              branch,
            },
          ],
        },
      },
    },
  });
  const env = {
    LEGION_ISSUE: "LEGION-208",
    LEGION_WORKSPACE: row.workspace.replace("widgets-42", "legion-208"),
  };
  const reports: unknown[] = [];
  const tool = createLegionTool({
    pi,
    daemon,
    env,
    controllerGrant: noControllerGrant,
    onUpdateAnswered: () => undefined,
    handoffReport: async (issue, role) => {
      reports.push({ role, step: issue.step, completionPhase: issue.completionPhase });
      return { commit: TIP };
    },
    branchHead: noBranchHead,
    dispatch: noDispatch,
    session: () => claimSession("reviewer"),
  });
  const result = await tool.execute(
    "",
    { op: "handoff_complete", summary: "Reviewed." },
    undefined,
    undefined,
    context()
  );
  expect(result).not.toHaveProperty("isError", true);
  expect(reports).toEqual([
    {
      role: "reviewer",
      completionPhase: "reviewing",
      step: { phase: "reviewing", workspace, bookmark: branch },
    },
  ]);
  expect(calls.at(-1)).toMatchObject(["handoffComplete", { commit: TIP }]);
});

const LOOK_ID = "AW4FVNJMOMMYLHJQ7XVPHX5RIA";

test("a named look's report posts its check_opened_at and look_id, and a step's completion posts neither", async () => {
  const { calls, daemon } = recordingDaemon({ state: stateAt("testing") });
  const tool = createLegionTool({
    pi,
    daemon,
    controllerGrant: noControllerGrant,
    onUpdateAnswered: () => undefined,
    handoffReport: async () => ({ commit: TIP, report: REPORT }),
    branchHead: noBranchHead,
    dispatch: noDispatch,
    session: () => claimSession("tester"),
  });
  const report = await tool.execute(
    "",
    {
      op: "handoff_complete",
      summary: "looked",
      verdict: "pass",
      check_opened_at: "2026-10-19T06:00:00.123456Z",
      look_id: LOOK_ID,
    },
    undefined,
    undefined,
    context()
  );
  expect(report).not.toHaveProperty("isError", true);
  expect(calls.at(-1)).toEqual([
    "handoffComplete",
    {
      grantId: "grant-208",
      summary: "looked",
      verdict: "pass",
      checkOpenedAt: "2026-10-19T06:00:00.123456Z",
      lookId: LOOK_ID,
    },
  ]);
  await tool.execute(
    "",
    { op: "handoff_complete", summary: "tested", verdict: "pass" },
    undefined,
    undefined,
    context()
  );
  expect(calls.at(-1)?.[1]).not.toHaveProperty("checkOpenedAt");
  expect(calls.at(-1)?.[1]).not.toHaveProperty("lookId");
});

const DEFECT_REPORT = {
  op: "report_defect",
  issue: "LEGION-208",
  defect: "The merged widget drops its last row: `bun test widget` fails on row 12.",
  head: TIP,
} as const;

const defectTool = (
  daemon: () => LegionDaemonClient,
  active: LegionToolSession,
  env?: NodeJS.ProcessEnv
) =>
  createLegionTool({
    pi,
    daemon,
    controllerGrant: noControllerGrant,
    onUpdateAnswered: () => {
      throw new Error("no update answer expected");
    },
    handoffReport: noHandoffReport,
    branchHead: noBranchHead,
    dispatch: noDispatch,
    session: () => active,
    ...(env === undefined ? {} : { env }),
  });

test("report_defect moves no phase", async () => {
  const recorded = { defect: "41", state: "recorded", nextChange: 4 };
  const { calls, daemon } = recordingDaemon({ answers: { reportDefect: recorded } });
  for (const role of ["implementer", "merger", "architect"] as const) {
    const result = await defectTool(daemon, claimSession(role)).execute(
      "",
      DEFECT_REPORT,
      undefined,
      undefined,
      context()
    );
    expect(result, role).not.toHaveProperty("isError", true);
    expect(result, role).toMatchObject({ details: recorded });
  }
  const sent = {
    grantId: "grant-208",
    issue: "LEGION-208",
    defect: DEFECT_REPORT.defect,
    head: TIP,
  };
  expect(calls.filter(([name]) => name === "reportDefect")).toEqual([
    ["reportDefect", sent],
    ["reportDefect", sent],
    ["reportDefect", sent],
  ]);
  expect(calls.map(([name]) => name)).toEqual([
    "grant",
    "reportDefect",
    "grant",
    "reportDefect",
    "grant",
    "reportDefect",
  ]);
});

test("withdraw_defect posts the defect's id and its reason with a fresh grant, and answers the daemon's answer", async () => {
  const withdrawn = { defect: "41", state: "withdrawn" };
  const withdrawal = {
    op: "withdraw_defect",
    issue: "LEGION-209",
    defect: "41",
    reason: "The row the report names is the fixture's own, not the widget's.",
  };
  const { calls, daemon } = recordingDaemon({ answers: { withdrawDefect: withdrawn } });
  await expect(
    defectTool(daemon, claimSession("architect")).execute(
      "",
      withdrawal,
      undefined,
      undefined,
      context()
    )
  ).resolves.toMatchObject({ details: withdrawn });
  expect(calls).toEqual([
    [
      "grant",
      { sessionId: "ses_208", secret: CLAIM_SECRET, tree: "LEGION-208", issue: "LEGION-208" },
    ],
    [
      "withdrawDefect",
      {
        grantId: "grant-208",
        issue: "LEGION-209",
        defect: "41",
        reason: withdrawal.reason,
      },
    ],
  ]);

  const sentence = "defect 41 of LEGION-209 is the merger's report, not yours";
  const refusing = recordingDaemon({
    answers: {
      withdrawDefect: new LegionDaemonApiError(
        "POST",
        "/legion/v1/defects/withdraw",
        403,
        "DEFECT_WITHDRAW_NOT_OWNER",
        sentence,
        true,
        0
      ),
    },
  });
  await expect(
    defectTool(refusing.daemon, claimSession("architect")).execute(
      "",
      withdrawal,
      undefined,
      undefined,
      context()
    )
  ).resolves.toEqual({
    content: [
      {
        type: "text",
        text: `POST /legion/v1/defects/withdraw failed with 403 DEFECT_WITHDRAW_NOT_OWNER: ${sentence}`,
      },
    ],
    details: {},
    isError: true,
  });
});

// If this test fails because it is brittle, delete it.
test("report_defect and withdraw_defect refuse each field they require by name, and a head that is no full commit, before any grant", async () => {
  const { calls, daemon } = recordingDaemon({});
  const withdrawal = {
    op: "withdraw_defect",
    issue: "LEGION-209",
    defect: "41",
    reason: "The row the report names is the fixture's own, not the widget's.",
  };
  const { defect, head } = DEFECT_REPORT;
  const { reason } = withdrawal;
  const refusals: ReadonlyArray<readonly [LegionToolSession, Record<string, unknown>, string]> = [
    [claimSession("merger"), { op: "report_defect", defect, head }, "report_defect requires issue"],
    [
      claimSession("merger"),
      { op: "report_defect", issue: "LEGION-208", head },
      "report_defect requires defect",
    ],
    [
      claimSession("merger"),
      { op: "report_defect", issue: "LEGION-208", defect },
      "report_defect requires head",
    ],
    [
      claimSession("implementer"),
      { ...DEFECT_REPORT, head: TIP.slice(0, 12) },
      "report_defect's head is the whole commit id",
    ],
    [
      claimSession("architect"),
      { ...DEFECT_REPORT, head: TIP.toUpperCase() },
      "report_defect's head is the whole commit id",
    ],
    [
      claimSession("architect"),
      { op: "withdraw_defect", defect: "41", reason },
      "withdraw_defect requires issue",
    ],
    [
      claimSession("architect"),
      { op: "withdraw_defect", issue: "LEGION-209", reason },
      "withdraw_defect requires defect",
    ],
    [
      claimSession("architect"),
      { op: "withdraw_defect", issue: "LEGION-209", defect: "41" },
      "withdraw_defect requires reason",
    ],
    [claimSession("architect"), { ...withdrawal, defect: "  " }, "withdraw_defect requires defect"],
    [
      claimSession("architect"),
      { ...withdrawal, head: TIP },
      'withdraw_defect does not accept field "head"',
    ],
    [
      claimSession("merger"),
      withdrawal,
      "withdraw_defect is not available to a phase-worker session",
    ],
  ];
  for (const [active, parameters, refusal] of refusals) {
    await expect(
      defectTool(daemon, active).execute("", parameters, undefined, undefined, context())
    ).resolves.toMatchObject({
      isError: true,
      content: [{ type: "text", text: expect.stringContaining(refusal) }],
    });
  }
  expect(calls).toEqual([]);
});

test("handoff_complete posts the report it is given and the head it names, with a fresh grant", async () => {
  const { calls, daemon } = recordingDaemon({
    state: stateAt("implementing"),
    completionPhases: {
      [roleToken("omp", "LEGION-208", "implementer")]: "implementing",
      [roleToken("omp", "LEGION-208", "tester")]: "testing",
      [roleToken("omp", "LEGION-208", "merger")]: "merging",
      [roleToken("omp", "LEGION-209", "architect")]: "admitted",
    },
  });
  const run = (
    session: LegionToolSession,
    parameters: Record<string, unknown>,
    jj: JjRunner = paneJj()
  ) =>
    createLegionTool({
      pi,
      daemon,
      controllerGrant: noControllerGrant,
      onUpdateAnswered: () => undefined,
      handoffReport: paneReport(jj),
      branchHead: noBranchHead,
      dispatch: noDispatch,
      session: () => session,
    }).execute("", parameters, undefined, undefined, context());

  await expect(
    run(
      claimSession("implementer"),
      { op: "handoff_complete", summary: "Done.", report: REPORT },
      paneJj(TIP)
    )
  ).resolves.toEqual({ content: [{ type: "text", text: "{}" }], details: {} });
  expect(calls).toEqual([
    ["record", { issue: "LEGION-208", claim: roleToken("omp", "LEGION-208", "implementer") }],
    [
      "grant",
      { sessionId: "ses_208", secret: CLAIM_SECRET, tree: "LEGION-208", issue: "LEGION-208" },
    ],
    [
      "handoffComplete",
      { grantId: "grant-208", summary: "Done.", verdict: "", commit: TIP, report: REPORT },
    ],
  ]);

  await run(claimSession("tester"), {
    op: "handoff_complete",
    summary: "Red.",
    verdict: "fail",
    report: REPORT,
  });
  expect(calls.at(-1)).toEqual([
    "handoffComplete",
    { grantId: "grant-208", summary: "Red.", verdict: "fail", commit: TIP, report: REPORT },
  ]);
  await run(claimSession("merger"), { op: "handoff_complete", summary: "Merged." });
  expect(calls.at(-1)).toEqual([
    "handoffComplete",
    { grantId: "grant-208", summary: "Merged.", verdict: "", commit: STANDING },
  ]);
  await run(claimSession("architect", "LEGION-209"), {
    op: "handoff_complete",
    summary: "Children released.",
  });
  expect(calls.at(-1)).toEqual([
    "handoffComplete",
    { grantId: "grant-208", summary: "Children released.", verdict: "", commit: STANDING },
  ]);

  const before = calls.length;
  const refusals = [
    [claimSession("implementer"), {}, "handoff_complete requires summary"],
    [
      claimSession("tester"),
      { summary: "x", verdict: "maybe" },
      "verdict is pass, pending or fail",
    ],
    [claimSession("planner"), { summary: "x", phase: "plan" }, 'does not accept field "phase"'],
    [
      claimSession("implementer"),
      { summary: "x", report: "[1]" },
      "handoff_complete's report is the text of one JSON object",
    ],
  ] as const;
  for (const [session, parameters, message] of refusals) {
    const result = await run(session, { op: "handoff_complete", ...parameters });
    expect(result.isError).toBe(true);
    expect(result.content).toEqual([{ type: "text", text: expect.stringContaining(message) }]);
  }
  expect(calls).toHaveLength(before);

  const pendingOnPhase = await run(claimSession("tester"), {
    op: "handoff_complete",
    summary: "Waiting on the deploy.",
    verdict: "pending",
  });
  expect(pendingOnPhase.isError).toBe(true);
  expect(pendingOnPhase.content).toEqual([
    {
      type: "text",
      text: "handoff_complete's pending verdict reports a production check. Send check_opened_at and look_id from the task of the look. To complete a step, send pass or fail.",
    },
  ]);
  expect(calls).toHaveLength(before);

  const reportRefusals = [
    [
      paneJj(),
      undefined,
      "the implementer's completion of implementing carries its implement report: call handoff_complete again with `report`, the text of one JSON object holding `head`, the commit the work it reports was done against, its whole id of 40 lowercase hex characters, or 64 for a SHA-256 repository, and the fields your role's instructions give",
    ],
    [
      paneJj(STANDING, false),
      REPORT,
      `the commit this workspace stands on, ${STANDING}, is not on legion/LEGION-208@origin: push it with \`jj bookmark set legion/LEGION-208 -r @- && jj git push --bookmark legion/LEGION-208\`; the report's \`head\` must name that pushed commit, and your implement report names ${TIP}, so when that is another commit, set its \`head\` to ${STANDING}; then complete again`,
    ],
    [
      paneJj(),
      REPORT,
      `your implement report names ${TIP} as its head, not the commit this workspace stands on, ${STANDING}, which legion/LEGION-208@origin carries: complete again with the report's \`head\` set to ${STANDING}`,
    ],
    [
      paneJj(),
      reportNaming(),
      'your implement report names no head: complete again with the report\'s `head` set to the commit you pushed as `@-`, its whole id of 40 lowercase hex characters, or 64 for a SHA-256 repository, as `jj -R "$LEGION_WORKSPACE" log -r @- --no-graph -T commit_id` prints it once the push succeeded',
    ],
  ] as const;
  for (const [jj, report, message] of reportRefusals) {
    const result = await run(
      claimSession("implementer"),
      { op: "handoff_complete", summary: "Done.", ...(report === undefined ? {} : { report }) },
      jj
    );
    expect(result.isError).toBe(true);
    expect(result.content).toEqual([{ type: "text", text: message }]);
    expect(calls.at(-1)).toEqual([
      "record",
      { issue: "LEGION-208", claim: roleToken("omp", "LEGION-208", "implementer") },
    ]);
  }
});

test("the planner, the tester and the reviewer post their report and the head it names, and read no workspace", async () => {
  for (const [phase, role] of [
    ["planning", "planner"],
    ["testing", "tester"],
    ["reviewing", "reviewer"],
  ] as const) {
    const { calls, daemon } = recordingDaemon({
      state: stateAt(phase),
      completionPhases: { [roleToken("omp", "LEGION-208", role)]: phase },
    });
    const result = await createLegionTool({
      pi,
      daemon,
      controllerGrant: noControllerGrant,
      onUpdateAnswered: () => undefined,
      handoffReport: paneReport(async (args) => {
        throw new Error(`no jj expected for the ${role}: ${args.join(" ")}`);
      }),
      branchHead: noBranchHead,
      dispatch: noDispatch,
      session: () => claimSession(role),
    }).execute(
      "",
      {
        op: "handoff_complete",
        summary: "Done.",
        report: REPORT,
        ...(role === "tester" ? { verdict: "pass" } : {}),
      },
      undefined,
      undefined,
      context()
    );
    expect(result.isError).toBeUndefined();
    expect(calls.at(-1)).toEqual([
      "handoffComplete",
      {
        grantId: "grant-208",
        summary: "Done.",
        verdict: role === "tester" ? "pass" : "",
        commit: TIP,
        report: REPORT,
      },
    ]);
  }
});

test("the retro's handoff_complete posts its rating of the plan as planRating and planReason, with the commit the workspace stands on", async () => {
  const { calls, daemon } = recordingDaemon({
    state: stateAt("retro"),
    completionPhases: { [roleToken("omp", "LEGION-208", "implementer")]: "retro" },
  });
  const reason = "The plan's tester step caught the regression the review would have missed.";
  const result = await createLegionTool({
    pi,
    daemon,
    controllerGrant: noControllerGrant,
    onUpdateAnswered: () => undefined,
    handoffReport: paneReport(),
    branchHead: noBranchHead,
    dispatch: noDispatch,
    session: () => claimSession("implementer"),
  }).execute(
    "",
    { op: "handoff_complete", summary: "Retro done.", plan_rating: 5, plan_reason: reason },
    undefined,
    undefined,
    context()
  );
  expect(result.isError).toBeUndefined();
  expect(calls.at(-1)).toEqual([
    "handoffComplete",
    {
      grantId: "grant-208",
      summary: "Retro done.",
      verdict: "",
      commit: STANDING,
      planRating: 5,
      planReason: reason,
    },
  ]);
});

test("a completion once the issue moved on posts the report it gives of the phase it left, and @- where that phase writes none", async () => {
  const reported = { commit: TIP, report: REPORT };
  for (const [phase, completionPhase, role, issue, given, sent] of [
    ["implementing", "reviewing", "reviewer", "LEGION-208", REPORT, reported],
    ["accepting", "reviewing", "reviewer", "LEGION-208", REPORT, reported],
    ["reviewing", "testing", "tester", "LEGION-208", REPORT, reported],
    ["merging", "retro", "implementer", "LEGION-208", undefined, { commit: STANDING }],
    ["implementing", "accepting", "architect", "LEGION-209", undefined, { commit: STANDING }],
  ] as const) {
    const { calls, daemon } = recordingDaemon({
      state: { issues: { [issue]: { key: issue, phase } } },
      completionPhases: { [roleToken("omp", issue, role)]: completionPhase },
    });
    const result = await createLegionTool({
      pi,
      daemon,
      controllerGrant: noControllerGrant,
      onUpdateAnswered: () => undefined,
      handoffReport: paneReport(),
      branchHead: noBranchHead,
      dispatch: noDispatch,
      session: () => claimSession(role, issue),
    }).execute(
      "",
      {
        op: "handoff_complete",
        summary: "Done.",
        ...(given === undefined ? {} : { report: given }),
        ...(role === "tester" ? { verdict: "pass" } : {}),
      },
      undefined,
      undefined,
      context()
    );
    expect(result.isError).toBeUndefined();
    expect(calls.at(-1)).toEqual([
      "handoffComplete",
      {
        grantId: "grant-208",
        summary: "Done.",
        verdict: role === "tester" ? "pass" : "",
        ...sent,
      },
    ]);
  }
});

test("an implementer whose issue is in testing posts its implement report, though @- is the tester's unpushed commit", async () => {
  const asked: string[] = [];
  const workspace = paneJj(STANDING, false);
  const { calls, daemon } = recordingDaemon({
    state: stateAt("testing"),
    completionPhases: { [roleToken("omp", "LEGION-208", "implementer")]: "implementing" },
  });
  const result = await createLegionTool({
    pi,
    daemon,
    controllerGrant: noControllerGrant,
    onUpdateAnswered: () => undefined,
    handoffReport: paneReport((args, cwd) => {
      asked.push(args.join(" "));
      return workspace(args, cwd);
    }),
    branchHead: noBranchHead,
    dispatch: noDispatch,
    session: () => claimSession("implementer"),
  }).execute(
    "",
    { op: "handoff_complete", summary: "Done.", report: REPORT },
    undefined,
    undefined,
    context()
  );
  expect(result.isError).toBeUndefined();
  expect(calls.at(-1)).toEqual([
    "handoffComplete",
    { grantId: "grant-208", summary: "Done.", verdict: "", commit: TIP, report: REPORT },
  ]);
  expect(asked).toEqual([]);
});

test("a tester with no report on a held issue posts @-, and the daemon's answer reaches the agent", async () => {
  const refusal = Object.assign(
    new Error(
      "POST /legion/v1/handoff/complete failed with 409 HANDOFF_NOT_CURRENT_PHASE: the tester does not run phase held of LEGION-208; this completion changed nothing"
    ),
    { code: "HANDOFF_NOT_CURRENT_PHASE" }
  );
  const { calls, daemon } = recordingDaemon({
    state: stateAt("held"),
    answers: { handoffComplete: refusal },
    completionPhases: { [roleToken("omp", "LEGION-208", "tester")]: "testing" },
  });
  const result = await createLegionTool({
    pi,
    daemon,
    controllerGrant: noControllerGrant,
    onUpdateAnswered: () => undefined,
    handoffReport: paneReport(),
    branchHead: noBranchHead,
    dispatch: noDispatch,
    session: () => claimSession("tester"),
  }).execute(
    "",
    { op: "handoff_complete", summary: "Tests pass.", verdict: "pass" },
    undefined,
    undefined,
    context()
  );
  expect(calls.at(-1)).toEqual([
    "handoffComplete",
    { grantId: "grant-208", summary: "Tests pass.", verdict: "pass", commit: STANDING },
  ]);
  expect(result).toMatchObject({
    isError: true,
    content: [{ type: "text", text: expect.stringContaining("409 HANDOFF_NOT_CURRENT_PHASE") }],
  });
});

const openCheck = {
  repo: "acme/widgets",
  pullRequest: 1239,
  mergeCommit: "3e9c0a7b5d2f4e8a1c6b9d0f2a4e7c5b8d1f3a60",
  openedAt: "2026-09-22T08:40:12Z",
  role: "implementer",
  looks: 2,
  lookOpen: true,
  lastWake: {
    kind: "issue.deployed",
    detail: "run 38230245571 completed 2026-09-22T09:10:44Z",
    at: "2026-09-22T09:10:51Z",
  },
  nextWakeAt: "2026-10-06T08:40:12Z",
  last: false,
};

const NEXT_LOOK = "2026-09-29T09:00:00Z";

test("a report on its issue's production check carries a verdict and no commit, and a pending its next look", async () => {
  const { calls, daemon } = recordingDaemon({
    state: {
      issues: {
        "LEGION-208": { key: "LEGION-208", phase: "done", check: openCheck },
      },
    },
  });
  const run = (session: LegionToolSession, parameters: Record<string, unknown>) =>
    createLegionTool({
      pi,
      daemon,
      controllerGrant: noControllerGrant,
      onUpdateAnswered: () => undefined,
      handoffReport: noHandoffReport,
      branchHead: noBranchHead,
      dispatch: noDispatch,
      session: () => session,
    }).execute("", parameters, undefined, undefined, context());

  for (const verdict of ["pending", "pass", "fail"]) {
    const wake = verdict === "pending" ? { wake_at: NEXT_LOOK } : {};
    await expect(
      run(claimSession("implementer"), {
        op: "handoff_complete",
        summary: `Look 2: ${verdict}.`,
        verdict,
        check_opened_at: openCheck.openedAt,
        look_id: LOOK_ID,
        ...wake,
      })
    ).resolves.toEqual({ content: [{ type: "text", text: "{}" }], details: {} });
    expect(calls.slice(-2)).toEqual([
      [
        "grant",
        { sessionId: "ses_208", secret: CLAIM_SECRET, tree: "LEGION-208", issue: "LEGION-208" },
      ],
      [
        "handoffComplete",
        {
          grantId: "grant-208",
          summary: `Look 2: ${verdict}.`,
          verdict,
          checkOpenedAt: openCheck.openedAt,
          lookId: LOOK_ID,
          ...(verdict === "pending" ? { wakeAt: NEXT_LOOK } : {}),
        },
      ],
    ]);
  }

  const noVerdict = await run(claimSession("implementer"), {
    op: "handoff_complete",
    summary: "Looked.",
    check_opened_at: openCheck.openedAt,
  });
  expect(noVerdict.isError).toBe(true);
  expect(noVerdict.content).toEqual([
    {
      type: "text",
      text: "handoff_complete with check_opened_at names a verdict of pass, pending or fail",
    },
  ]);
  expect(calls).toHaveLength(6);

  const { calls: testerCalls, daemon: testerDaemon } = recordingDaemon({
    state: {
      issues: {
        "LEGION-208": {
          key: "LEGION-208",
          phase: "done",
          check: { ...openCheck, role: "tester" },
        },
      },
    },
  });
  const testerAtDone = await createLegionTool({
    pi,
    daemon: testerDaemon,
    controllerGrant: noControllerGrant,
    onUpdateAnswered: () => undefined,
    handoffReport: noHandoffReport,
    branchHead: noBranchHead,
    dispatch: noDispatch,
    session: () => claimSession("tester"),
  }).execute(
    "",
    {
      op: "handoff_complete",
      summary: "Looked.",
      verdict: "pending",
      wake_at: NEXT_LOOK,
      check_opened_at: openCheck.openedAt,
      look_id: LOOK_ID,
    },
    undefined,
    undefined,
    context()
  );
  expect(testerAtDone.isError).toBeUndefined();
  expect(testerCalls.at(-1)).toEqual([
    "handoffComplete",
    {
      grantId: "grant-208",
      summary: "Looked.",
      verdict: "pending",
      wakeAt: NEXT_LOOK,
      checkOpenedAt: openCheck.openedAt,
      lookId: LOOK_ID,
    },
  ]);

  const { calls: closedCalls, daemon: closedDaemon } = recordingDaemon({
    state: { issues: { "LEGION-208": { key: "LEGION-208", phase: "done" } } },
  });
  const implementerAtDone = await createLegionTool({
    pi,
    daemon: closedDaemon,
    controllerGrant: noControllerGrant,
    onUpdateAnswered: () => undefined,
    handoffReport: noHandoffReport,
    branchHead: noBranchHead,
    dispatch: noDispatch,
    session: () => claimSession("implementer"),
  }).execute(
    "",
    {
      op: "handoff_complete",
      summary: "Looked.",
      verdict: "pass",
      check_opened_at: openCheck.openedAt,
    },
    undefined,
    undefined,
    context()
  );
  expect(implementerAtDone.isError).toBeUndefined();
  expect(closedCalls.at(-1)).toEqual([
    "handoffComplete",
    {
      grantId: "grant-208",
      summary: "Looked.",
      verdict: "pass",
      checkOpenedAt: openCheck.openedAt,
    },
  ]);
});

function testerReport(daemon: () => LegionDaemonClient) {
  const tool = createLegionTool({
    pi,
    daemon,
    controllerGrant: noControllerGrant,
    onUpdateAnswered: () => undefined,
    handoffReport: noHandoffReport,
    branchHead: noBranchHead,
    dispatch: noDispatch,
    session: () => claimSession("tester"),
  });
  return (parameters: Record<string, unknown>) =>
    tool.execute("", { op: "handoff_complete", ...parameters }, undefined, undefined, context());
}

const TESTER_GRANT = {
  sessionId: "ses_208",
  secret: CLAIM_SECRET,
  tree: "LEGION-208",
  issue: "LEGION-208",
};

test("a look's report sends check_opened_at and look_id as checkOpenedAt and lookId, on a done issue and on an issue that runs again", async () => {
  for (const phase of ["done", "implementing"] as const) {
    const { posted, daemon } = goldenDaemon({
      "/legion/v1/grants": "grant.json",
      "/legion/v1/issues/LEGION-208/record": {
        status: 200,
        body: { key: "LEGION-208", phase, check: { ...openCheck, role: "tester" } },
      },
      "/legion/v1/handoff/complete": "handoff-complete.json",
    });
    await expect(
      testerReport(daemon)({
        summary: "Look 2: pass.",
        verdict: "pass",
        check_opened_at: openCheck.openedAt,
        look_id: LOOK_ID,
      })
    ).resolves.toEqual({ content: [{ type: "text", text: "{}" }], details: {} });
    expect(posted, phase).toEqual([
      ["/legion/v1/grants", TESTER_GRANT],
      [
        "/legion/v1/handoff/complete",
        {
          grantId: "grant-for-one-command",
          summary: "Look 2: pass.",
          verdict: "pass",
          checkOpenedAt: openCheck.openedAt,
          lookId: LOOK_ID,
        },
      ],
    ]);
  }
});

test("a report that gives check_opened_at and no look_id reaches the daemon, and the daemon's answer comes back unchanged", async () => {
  const sentence =
    "This report on LEGION-208's production check gives no lookId. The current look of the check is look 2. A report gives check_opened_at and look_id from the task of its look. Nothing was recorded. Send the report again with the look id from the task of look 2.";
  const { posted, daemon } = goldenDaemon({
    "/legion/v1/grants": "grant.json",
    "/legion/v1/handoff/complete": {
      status: 400,
      body: { code: "CHECK_LOOK_ID_REQUIRED", error: sentence },
    },
  });
  await expect(
    testerReport(daemon)({
      summary: "Look 2: pass.",
      verdict: "pass",
      check_opened_at: openCheck.openedAt,
    })
  ).resolves.toEqual({
    content: [
      {
        type: "text",
        text: `POST /legion/v1/handoff/complete failed with 400 CHECK_LOOK_ID_REQUIRED: ${sentence}`,
      },
    ],
    details: {},
    isError: true,
  });
  expect(posted).toEqual([
    ["/legion/v1/grants", TESTER_GRANT],
    [
      "/legion/v1/handoff/complete",
      {
        grantId: "grant-for-one-command",
        summary: "Look 2: pass.",
        verdict: "pass",
        checkOpenedAt: openCheck.openedAt,
      },
    ],
  ]);
});

test("a refused completion surfaces the daemon's code", async () => {
  const refusal = Object.assign(
    new Error(
      "POST /legion/v1/handoff/complete failed with 409 HANDOFF_RETRY_CHANGED: this completion of implementing at the same commit carried another report; send it again with the report it first carried"
    ),
    { code: "HANDOFF_RETRY_CHANGED" }
  );
  const { daemon } = recordingDaemon({
    state: stateAt("implementing"),
    answers: { handoffComplete: refusal },
    completionPhases: { [roleToken("omp", "LEGION-208", "implementer")]: "implementing" },
  });
  const tool = createLegionTool({
    pi,
    daemon,
    controllerGrant: noControllerGrant,
    onUpdateAnswered: () => undefined,
    handoffReport: paneReport(paneJj(TIP)),
    branchHead: noBranchHead,
    dispatch: noDispatch,
    session: () => claimSession("implementer"),
  });

  await expect(
    tool.execute(
      "",
      { op: "handoff_complete", summary: "Done.", report: REPORT },
      undefined,
      undefined,
      context()
    )
  ).resolves.toMatchObject({
    isError: true,
    content: [{ type: "text", text: expect.stringContaining("HANDOFF_RETRY_CHANGED") }],
  });
});

const WAITING_TESTER = {
  ...claimSession("tester"),
  claimToken: roleToken("legion", "LEGION-208", "tester"),
};

function waitGolden() {
  return daemonFixture("wait.json") as {
    readonly wait: {
      readonly id: string;
      readonly issue: string;
      readonly generation: number;
      readonly claim: string;
      readonly waitingOn: string;
      readonly wakeAt: string;
    };
  };
}

function waitingTool(daemon: () => LegionDaemonClient, declared: string[]): RegisteredTool {
  return createLegionTool({
    pi,
    daemon,
    controllerGrant: noControllerGrant,
    onUpdateAnswered: () => undefined,
    onWaitDeclared: (_context, id) => {
      declared.push(id);
    },
    handoffReport: noHandoffReport,
    branchHead: noBranchHead,
    dispatch: noDispatch,
    session: () => WAITING_TESTER,
  });
}

test("declare_wait tells the host of no wait while the daemon has not answered, then of the wait the daemon recorded", async () => {
  const golden = waitGolden();
  expect(golden.wait).toMatchObject({
    issue: "LEGION-208",
    generation: 1,
    claim: WAITING_TESTER.claimToken,
  });
  const posted: Array<readonly [string, unknown]> = [];
  const reached = Promise.withResolvers<void>();
  const answer = Promise.withResolvers<void>();
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: PLUGIN_CONTRACT,
    fetch: (async (input, init) => {
      posted.push([new URL(input.toString()).pathname, JSON.parse(String(init?.body))]);
      reached.resolve();
      await answer.promise;
      return Response.json(golden);
    }) as typeof fetch,
  });
  const declared: string[] = [];
  const running = waitingTool(() => client, declared).execute(
    "",
    { op: "declare_wait", waiting_on: golden.wait.waitingOn, wake_at: golden.wait.wakeAt },
    undefined,
    undefined,
    context()
  );
  await Promise.race([reached.promise, running]);
  const beforeAcceptance = [...declared];
  answer.resolve();
  const result = await running;
  expect(beforeAcceptance).toEqual([]);
  expect(declared).toEqual([golden.wait.id]);
  expect(result).toEqual({
    content: [{ type: "text", text: JSON.stringify(golden) }],
    details: golden,
  });
  expect(posted).toEqual([
    [
      "/legion/v1/claims/wait",
      {
        claimToken: WAITING_TESTER.claimToken,
        sessionId: WAITING_TESTER.sessionID,
        secret: CLAIM_SECRET,
        waitingOn: golden.wait.waitingOn,
        wakeAt: golden.wait.wakeAt,
      },
    ],
  ]);
});

test("declare_wait that the daemon refuses tells the host of no wait, and the agent reads the daemon's code and sentence", async () => {
  const golden = waitGolden();
  const wakeAt = "2026-12-09T23:19:48Z";
  const sentence = "wakeAt must be at most 24 hours after the declaration; nothing was recorded";
  const { posted, daemon } = goldenDaemon({
    "/legion/v1/claims/wait": { status: 400, body: { code: "WAIT_TOO_FAR", error: sentence } },
  });
  const declared: string[] = [];
  await expect(
    waitingTool(daemon, declared).execute(
      "",
      { op: "declare_wait", waiting_on: golden.wait.waitingOn, wake_at: wakeAt },
      undefined,
      undefined,
      context()
    )
  ).resolves.toEqual({
    content: [
      {
        type: "text",
        text: `POST /legion/v1/claims/wait failed with 400 WAIT_TOO_FAR: ${sentence}`,
      },
    ],
    details: {},
    isError: true,
  });
  expect(declared).toEqual([]);
  expect(posted).toEqual([
    [
      "/legion/v1/claims/wait",
      {
        claimToken: WAITING_TESTER.claimToken,
        sessionId: WAITING_TESTER.sessionID,
        secret: CLAIM_SECRET,
        waitingOn: golden.wait.waitingOn,
        wakeAt,
      },
    ],
  ]);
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
    onUpdateAnswered: () => {
      throw new Error("a controller answers no update message");
    },
    handoffReport: noHandoffReport,
    branchHead: noBranchHead,
    dispatch: noDispatch,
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

// If this test fails because it is brittle, delete it.
test("an architect's operation set is the tree's operations and none of the agent actions", async () => {
  const opSchema = z.toJSONSchema(toolFor(claimSession("architect")).parameters as z.ZodType)
    .properties?.op;
  const declared = typeof opSchema === "object" ? (opSchema.enum ?? []).map(String) : [];
  expect(declared).toContain("read_record");
  for (const retired of [
    "set_status",
    "release_children",
    "rerun_child",
    "stop_task",
    "register_gate",
  ]) {
    expect(declared).not.toContain(retired);
  }
  for (const architect of [claimSession("architect"), claimSession("architect", "LEGION-209")]) {
    const tool = toolFor(architect);
    const available: string[] = [];
    for (const op of declared) {
      const result = await tool.execute("", { op }, undefined, undefined, context());
      const refused = result.content.some(
        (part) =>
          part.type === "text" && part.text === `${op} is not available to an architect session`
      );
      if (!refused) available.push(op);
    }
    expect(available).toEqual([
      "register_plan",
      "take_task",
      "request_backward_move",
      "escalate",
      "sign_off",
      "report_defect",
      "withdraw_defect",
      "close_root",
      "read_record",
      "handoff_complete",
      "ready_for_update",
      "declare_wait",
      "acknowledge_wait",
      "read_build",
    ]);
  }
  const controller = controllerTool(recordingDaemon({}).daemon, []);
  const controllerAvailable: string[] = [];
  for (const op of declared) {
    const result = await controller.execute(
      "",
      { op },
      undefined,
      undefined,
      context("ses_controller")
    );
    const refused = result.content.some(
      (part) =>
        part.type === "text" && part.text === `${op} is not available to a controller session`
    );
    if (!refused) controllerAvailable.push(op);
  }
  expect(controllerAvailable).toEqual([
    "read_build",
    "read_state",
    "replace_pod",
    "fresh_session",
    "compact",
    "stop",
    "retry",
    "pause",
    "resume",
    "set_p0_bound",
    "clear_p0_bound",
    "replay_give_up",
    "discard_give_up",
  ]);
});

test("an architect's agent action is refused as unavailable before any grant", async () => {
  for (const architect of [claimSession("architect"), claimSession("architect", "LEGION-209")]) {
    const { calls, daemon } = recordingDaemon({});
    const tool = createLegionTool({
      pi,
      daemon,
      controllerGrant: noControllerGrant,
      onUpdateAnswered: () => undefined,
      handoffReport: noHandoffReport,
      branchHead: noBranchHead,
      dispatch: noDispatch,
      session: () => architect,
    });
    for (const op of ["fresh_session", "compact", "stop", "retry"]) {
      await expect(
        tool.execute(
          "",
          { op, claim: "legion-omp-legion-209-tester" },
          undefined,
          undefined,
          context()
        )
      ).resolves.toEqual({
        content: [{ type: "text", text: `${op} is not available to an architect session` }],
        details: {},
        isError: true,
      });
    }
    expect(calls).toEqual([]);
  }
});

test("an architect's register_gate is refused as an op the tool does not have, as any unknown op is, before any grant", async () => {
  for (const architect of [claimSession("architect"), claimSession("architect", "LEGION-209")]) {
    const { calls, daemon } = recordingDaemon({});
    const tool = createLegionTool({
      pi,
      daemon,
      controllerGrant: noControllerGrant,
      onUpdateAnswered: () => undefined,
      handoffReport: noHandoffReport,
      branchHead: noBranchHead,
      dispatch: noDispatch,
      session: () => architect,
    });
    // register_spec is an op the tool never had; register_gate gets the same refusal.
    for (const op of ["register_spec", "register_gate"]) {
      await expect(
        tool.execute(
          "",
          {
            op,
            issue: "LEGION-208",
            artifactId: "d2f1c6b4-8e07-4a53-9c1d-6b8f2e5a7093",
            version: 1,
          },
          undefined,
          undefined,
          context()
        )
      ).resolves.toEqual({
        content: [{ type: "text", text: `${op} is not available to an architect session` }],
        details: {},
        isError: true,
      });
    }
    expect(calls).toEqual([]);
  }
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
      onUpdateAnswered: () => undefined,
      handoffReport: noHandoffReport,
      branchHead: noBranchHead,
      dispatch: noDispatch,
      session: () => claimSession("implementer"),
    });

    await expect(
      tool.execute("", { op: "read_build" }, undefined, undefined, context())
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

test("read_build says the daemon stated no contract, and belongs to the controller session too", async () => {
  const { daemon } = recordingDaemon({});
  const toolFor = (active: LegionToolSession) =>
    createLegionTool({
      pi,
      daemon,
      controllerGrant: noControllerGrant,
      onUpdateAnswered: () => undefined,
      handoffReport: noHandoffReport,
      branchHead: noBranchHead,
      dispatch: noDispatch,
      session: () => active,
    });

  for (const active of [claimSession("architect"), claimSession("implementer")]) {
    await expect(
      toolFor(active).execute("", { op: "read_build" }, undefined, undefined, context())
    ).resolves.toMatchObject({
      details: { daemonContract: null, daemonContractNote: "the daemon stated no contract" },
    });
  }
  const controller = toolFor(CONTROLLER_SESSION);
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

test("pause and resume are offered to no architect and no phase worker", async () => {
  const { posted, daemon } = goldenDaemon({
    "/legion/v1/project/pause": "project-pause.json",
    "/legion/v1/project/resume": "project-resume.json",
  });
  const claims = EVERY_SESSION.filter((session) => session.kind !== "controller");
  expect(claims).toHaveLength(7);
  for (const session of claims) {
    const tool = createLegionTool({
      pi,
      daemon,
      controllerGrant: noControllerGrant,
      onUpdateAnswered: () => undefined,
      handoffReport: noHandoffReport,
      branchHead: noBranchHead,
      dispatch: noDispatch,
      session: () => session,
    });
    for (const parameters of [{ op: "pause", reason: "the provider is down" }, { op: "resume" }]) {
      await expect(tool.execute("", parameters, undefined, undefined, context())).resolves.toEqual({
        content: [
          {
            type: "text",
            text: `${parameters.op} is not available to ${session.kind === "architect" ? "an" : "a"} ${session.kind} session`,
          },
        ],
        details: {},
        isError: true,
      });
    }
  }
  expect(posted).toEqual([]);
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

test("a phase worker and an architect have neither replay_give_up nor discard_give_up", async () => {
  const { posted, daemon } = goldenDaemon({
    "/legion/v1/intake/replay": "intake-replay.json",
    "/legion/v1/intake/discard": "intake-discard.json",
  });
  const claims = EVERY_SESSION.filter((session) => session.kind !== "controller");
  expect(claims).toHaveLength(7);
  for (const session of claims) {
    const tool = createLegionTool({
      pi,
      daemon,
      controllerGrant: noControllerGrant,
      onUpdateAnswered: () => undefined,
      handoffReport: noHandoffReport,
      branchHead: noBranchHead,
      dispatch: noDispatch,
      session: () => session,
    });
    for (const parameters of [
      { op: "replay_give_up", giveUp: 41 },
      { op: "discard_give_up", giveUp: 41, reason: "it can never apply" },
    ]) {
      await expect(tool.execute("", parameters, undefined, undefined, context())).resolves.toEqual({
        content: [
          {
            type: "text",
            text: `${parameters.op} is not available to ${session.kind === "architect" ? "an" : "a"} ${session.kind} session`,
          },
        ],
        details: {},
        isError: true,
      });
    }
  }
  expect(posted).toEqual([]);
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
