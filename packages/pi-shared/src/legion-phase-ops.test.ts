import { Database } from "bun:sqlite";
import { expect, onTestFinished, test } from "bun:test";
import { existsSync, mkdirSync, readFileSync } from "node:fs";
import path from "node:path";
import { LEGION_PHASE_BACKWARD_TARGETS, type LegionPhase } from "@legion/contracts/legion-api";
import { bearerCredential } from "@legion/envoy-client/bearer";
import {
  DISPATCH_WRITE_RETRY,
  DispatchClient,
  DispatchServiceError,
  RUN_REPORT_PULL_IDENTITY_UNAVAILABLE,
  writeOutcomeUnknown,
} from "@legion/envoy-client/dispatch-http";
import { sessionDirectory } from "@legion/envoy-client/dispatch-session-directory";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { z } from "zod";
import { PlanRatingCases } from "../../contracts/src/plan-rating-cases";
import { stateAtPhase } from "../test/daemon-state";
import { createLegionDaemonClient } from "./daemon-client";
import { findHandoffReport, type HandoffReport, type JjRunner } from "./handoff-record";
import {
  type ClaimCapability,
  executePhaseOp,
  legionToolDescription,
  PHASE_OPS,
  PhaseOpArguments,
  type PhaseOpRuntime,
  phaseOpParameters,
  replayPendingTaskReports,
} from "./legion-phase-ops";
import { TaskReportStore } from "./task-report-store";

const CONTRACT = 60;
const reportState = temporaryDirectories("legion-task-report");

function echoedReport(receipt: unknown, init?: RequestInit): Response {
  const key = new Headers(init?.headers).get("Idempotency-Key");
  if (key === null) throw new Error("The report request needs a key.");
  return Response.json(receipt, { headers: { "Idempotency-Key": key } });
}

function daemonFixture(name: string): Record<string, unknown> {
  return JSON.parse(
    readFileSync(path.resolve(import.meta.dir, "../../contracts/fixtures/daemon-api", name), "utf8")
  );
}

const implementer: ClaimCapability = {
  sessionID: "ses_implementer",
  tree: "LEGION-208",
  issue: "LEGION-208",
  role: "implementer",
  secret: "U2VjcmV0",
  claimToken: "legion-legion-legion-208-implementer",
  generation: 5,
};

const IMPLEMENTED = JSON.stringify({ head: "a".repeat(40), note: "The change and its tests." });

const REPORT = { commit: "a".repeat(40), report: IMPLEMENTED };

const BUILD = { name: "@sjawhar/pi-legion", version: "18.14.1", pluginContract: CONTRACT } as const;

const RECORD_ROUTE = /^\/legion\/v1\/issues\/([^/]+)\/record$/;

function recordAnswer(
  key: string,
  state: Record<string, unknown>,
  metadata: {
    readonly completionPhase?: LegionPhase;
    readonly completionRetroReport?: boolean;
  } = {}
): Response {
  const issues = state.issues as Record<string, object> | undefined;
  const record = issues?.[key];
  if (record === undefined) {
    return Response.json(
      { code: "RECORD_NOT_FOUND", error: `The daemon has no record for ${key}` },
      { status: 404 }
    );
  }
  return Response.json({ ...record, ...metadata });
}

const RETRO_REPORT = { commit: "c".repeat(40) };

type DaemonRefusal = { readonly status: number; readonly code: string; readonly error: string };

function runtime(
  claim: ClaimCapability = implementer,
  state: Record<string, unknown> = daemonFixture("state.json"),
  {
    report = REPORT,
    completionPhases = {},
    retroReports = {},
    daemonContract = CONTRACT,
  }: {
    report?: HandoffReport;
    completionPhases?: Readonly<Record<string, LegionPhase>>;
    retroReports?: Readonly<Record<string, boolean>>;
    daemonContract?: number | null;
  } = {}
) {
  const routes: string[] = [];
  const bytes: { readonly route: string; readonly bytes: number }[] = [];
  const posted: Record<string, unknown>[] = [];
  const lookups: string[] = [];
  const claims: (string | null)[] = [];
  const answers: Record<string, Record<string, unknown>> = {
    "/legion/v1/state": state,
    "/legion/v1/grants": daemonFixture("grant.json"),
    "/legion/v1/handoff/complete": daemonFixture("handoff-complete.json"),
  };
  const stub = (async (input, init) => {
    const url = new URL(input.toString());
    const route = url.pathname;
    routes.push(route);
    if (route === "/healthz") {
      return Response.json(
        {},
        daemonContract === null
          ? undefined
          : { headers: { "Legion-Daemon-Contract": String(daemonContract) } }
      );
    }
    const body: Record<string, unknown> | undefined =
      typeof init?.body === "string" ? JSON.parse(init.body) : undefined;
    if (body !== undefined) posted.push(body);
    const named = RECORD_ROUTE.exec(route);
    let answer: Response;
    if (named === null) {
      answer = Response.json(answers[route] ?? {});
    } else {
      const asking = url.searchParams.get("claim");
      claims.push(asking);
      const completionPhase = asking === null ? undefined : completionPhases[asking];
      const completionRetroReport = asking === null ? undefined : retroReports[asking];
      answer = recordAnswer(decodeURIComponent(named[1] ?? ""), state, {
        ...(completionPhase === undefined ? {} : { completionPhase }),
        ...(completionRetroReport === undefined ? {} : { completionRetroReport }),
      });
    }
    bytes.push({ route, bytes: Buffer.byteLength(await answer.clone().text()) });
    return answer;
  }) as typeof fetch;
  const ops: PhaseOpRuntime = {
    daemon: createLegionDaemonClient("http://daemon.test", {
      pluginContract: CONTRACT,
      fetch: stub,
    }),
    claim,
    build: BUILD,
    env: {
      LEGION_ISSUE: claim.issue,
      LEGION_WORKSPACE: `/state/workspaces/acme/widgets/${claim.issue.toLowerCase()}`,
      LEGION_REVIEW_HEAD: "b".repeat(40),
    },
    handoffReport: async (issue, role, given) => {
      const of =
        issue.completionPhase === undefined
          ? `${issue.phase} ${role}`
          : `${issue.phase} ${role} of ${issue.completionPhase}`;
      lookups.push(given === undefined ? of : `${of} with a report`);
      return report;
    },
    branchHead: async () => {
      throw new Error("no branch-head lookup expected");
    },
  };
  return { ops, routes, bytes, posted, lookups, claims };
}

test("a reused session reports local and outside runs to their original issues while its daemon is unavailable", async () => {
  const claim = { ...implementer, role: "tester" as const, sessionID: "ses_reused" };
  const { ops } = runtime(claim);
  const daemonCalls: string[] = [];
  const dispatchCalls: unknown[] = [];
  const firstRun = "00000000-0000-4000-8000-000000000001";
  const secondRun = "00000000-0000-4000-8000-000000000002";
  const firstBinding = "00000000-0000-4000-8000-000000000003";
  const secondBinding = "00000000-0000-4000-8000-000000000004";
  const receipts = [
    {
      id: "00000000-0000-4000-8000-000000000005",
      issue: "LEGION-208",
      run: firstRun,
      launch: 2,
      session: "ses_reused",
      summary: "Tests passed",
      commit: REPORT.commit,
      verdict: "pass",
      body: IMPLEMENTED,
      status: "accepted",
    },
    {
      id: "00000000-0000-4000-8000-000000000006",
      issue: "CORE-311",
      run: secondRun,
      launch: 5,
      session: "ses_reused",
      summary: "Tests failed",
      commit: REPORT.commit,
      verdict: "fail",
      return_to: 1,
      failed_tasks: ["input-a"],
      body: IMPLEMENTED,
      status: "accepted",
    },
  ];
  const dispatchFetch = (async (input, init) => {
    const receipt = receipts[dispatchCalls.length];
    dispatchCalls.push({
      method: init?.method,
      path: new URL(input.toString()).pathname,
      authorization: new Headers(init?.headers).get("authorization"),
      body: typeof init?.body === "string" ? JSON.parse(init.body) : undefined,
    });
    return echoedReport(receipt, init);
  }) as typeof fetch;
  const daemonFetch = Object.assign(
    async (input: Parameters<typeof fetch>[0]) => {
      daemonCalls.push(new URL(input.toString()).pathname);
      throw new Error("daemon unavailable");
    },
    { preconnect: () => {} }
  );
  const bound = {
    ...ops,
    env: { ...ops.env, DISPATCH_STATE_DIR: reportState() },
    daemon: createLegionDaemonClient("http://daemon.test", {
      pluginContract: CONTRACT,
      fetch: daemonFetch,
    }),
    dispatch: async () =>
      new DispatchClient("http://dispatch.test", bearerCredential("session-token"), dispatchFetch),
    handoffReport: (issue, role, report) =>
      findHandoffReport({
        ...issue,
        role,
        ...(report === undefined ? {} : { report }),
        env: ops.env ?? {},
      }),
  } satisfies PhaseOpRuntime;
  const inputs = [
    {
      op: "handoff_complete",
      summary: "Tests passed",
      verdict: "pass",
      report: IMPLEMENTED,
      task_report: {
        run: firstRun,
        launch: 2,
        binding_id: firstBinding,
        phase: "testing",
        report_write_route: "reports",
      },
    },
    {
      op: "handoff_complete",
      summary: "Tests failed",
      verdict: "fail",
      report: IMPLEMENTED,
      return_to: 1,
      failed_tasks: ["input-a"],
      task_report: {
        issue: "CORE-311",
        run: secondRun,
        launch: 5,
        binding_id: secondBinding,
        report_write_route: "reports",
        phase: "testing",
      },
    },
  ];
  const results = await Promise.allSettled(inputs.map((input) => executePhaseOp(bound, input)));
  expect(daemonCalls).toEqual([]);
  expect(results).toEqual(receipts.map((value) => ({ status: "fulfilled", value })));
  expect(dispatchCalls).toEqual([
    {
      method: "PUT",
      path: `/api/v2/issues/LEGION-208/runs/${firstRun}/reports`,
      authorization: "Bearer session-token",
      body: {
        launch: 2,
        binding_id: firstBinding,
        summary: "Tests passed",
        verdict: "pass",
        commit: "a".repeat(40),
        body: IMPLEMENTED,
      },
    },
    {
      method: "PUT",
      path: `/api/v2/issues/CORE-311/runs/${secondRun}/reports`,
      authorization: "Bearer session-token",
      body: {
        launch: 5,
        binding_id: secondBinding,
        summary: "Tests failed",
        verdict: "fail",
        commit: "a".repeat(40),
        body: IMPLEMENTED,
        return_to: 1,
        failed_tasks: ["input-a"],
      },
    },
  ]);
});

test("a bound producer submits the pull request it opened as a report fact", async () => {
  const run = "00000000-0000-4000-8000-000000000111";
  const binding = "00000000-0000-4000-8000-000000000112";
  const pull = { repository: "acme/widgets", number: 91, repository_id: 282, pull_id: 723 };
  const body = JSON.stringify({ head: REPORT.commit, pull_request: pull, note: "Implemented." });
  const receipt = {
    id: "00000000-0000-4000-8000-000000000113",
    issue: "LEGION-208",
    run,
    launch: 4,
    session: implementer.sessionID,
    summary: "Implemented.",
    commit: REPORT.commit,
    body,
    pull_request: pull,
    status: "accepted",
  };
  const { ops, routes } = runtime(implementer, undefined, {
    report: { commit: REPORT.commit, report: body },
  });
  const requests: unknown[] = [];
  const dispatchFetch = (async (input, init) => {
    requests.push({
      method: init?.method,
      path: new URL(input.toString()).pathname,
      credential: new Headers(init?.headers).get("authorization"),
      submission: typeof init?.body === "string" ? JSON.parse(init.body) : undefined,
    });
    return echoedReport(receipt, init);
  }) as typeof fetch;
  await expect(
    executePhaseOp(
      {
        ...ops,
        env: { ...ops.env, DISPATCH_STATE_DIR: reportState() },
        dispatch: async () =>
          new DispatchClient(
            "http://dispatch.test",
            bearerCredential("session-token"),
            dispatchFetch
          ),
      },
      {
        op: "handoff_complete",
        summary: "Implemented.",
        report: body,
        task_report: {
          run,
          launch: 4,
          binding_id: binding,
          phase: "implementing",
          report_write_route: "reports",
        },
      }
    )
  ).resolves.toEqual(receipt);
  expect(requests).toEqual([
    {
      method: "PUT",
      path: `/api/v2/issues/LEGION-208/runs/${run}/reports`,
      credential: "Bearer session-token",
      submission: {
        launch: 4,
        binding_id: binding,
        summary: "Implemented.",
        commit: REPORT.commit,
        body,
        pull_request: pull,
      },
    },
  ]);
  expect(routes).toEqual([]);
});

const queuedRun = "00000000-0000-4000-8000-000000000191";
const restartReportBinding = "00000000-0000-4000-8000-000000000192";
const queuedInput = {
  op: "handoff_complete",
  summary: "Tested before restart.",
  verdict: "pass",
  report: IMPLEMENTED,
  task_report: { run: queuedRun, launch: 3, binding_id: restartReportBinding, phase: "testing" },
};

function queuedReportFixture(legacy = false, status: "accepted" | "historical" = "accepted") {
  const { ops, routes, lookups } = runtime({ ...implementer, role: "tester" });
  const env = { ...ops.env, DISPATCH_STATE_DIR: reportState() };
  const session = ops.claim.sessionID;
  const directory = sessionDirectory(env, session);
  const database = path.join(directory, "legion-task-reports.sqlite");
  const row = {
    identity: JSON.stringify([session, ops.claim.issue, queuedRun, 3, restartReportBinding, null]),
    submission: JSON.stringify({
      launch: 3,
      binding_id: restartReportBinding,
      summary: queuedInput.summary,
      verdict: "pass",
      commit: "a".repeat(40),
      body: IMPLEMENTED,
    }),
  };
  if (legacy) {
    mkdirSync(directory, { recursive: true });
    const db = new Database(database);
    try {
      db.run("CREATE TABLE pending_reports (identity TEXT PRIMARY KEY, submission TEXT NOT NULL)");
      db.run("INSERT INTO pending_reports VALUES (?, ?)", [row.identity, row.submission]);
    } finally {
      db.close();
    }
  }
  const requests: Array<{ method: string; path: string; key: string | null; body: string }> = [];
  const warnings: string[] = [];
  const response = {
    id: "00000000-0000-4000-8000-000000000193",
    issue: ops.claim.issue,
    run: queuedRun,
    launch: 3,
    session,
    summary: queuedInput.summary,
    commit: "a".repeat(40),
    verdict: "pass",
    body: IMPLEMENTED,
    status,
  };
  const dispatch = async (loseReply = false) => {
    const fetchReport = (async (input, init) => {
      requests.push({
        method: init?.method ?? "GET",
        path: new URL(input.toString()).pathname,
        key: new Headers(init?.headers).get("Idempotency-Key"),
        body: String(init?.body),
      });
      if (loseReply) throw new Error("lost response");
      return echoedReport(response, init);
    }) as typeof fetch;
    return new DispatchClient(
      "http://dispatch.test",
      bearerCredential("session-token"),
      fetchReport
    );
  };
  return {
    ops: { ...ops, env, dispatch },
    requests,
    warnings,
    routes,
    lookups,
    row,
    database,
    response,
    pending() {
      const db = new Database(database, { readonly: true });
      try {
        return db.query("SELECT identity, submission FROM pending_reports").all();
      } finally {
        db.close();
      }
    },
    replay: () =>
      replayPendingTaskReports({
        session,
        env,
        dispatch,
        warn: (warning) => warnings.push(warning),
      }),
  };
}

test.each(["repository_id", "pull_id"] as const)(
  "a new report with only %s sends nothing",
  async (id) => {
    const pull = { repository: "acme/widgets", number: 91, [id]: 123 };
    const body = JSON.stringify({ head: REPORT.commit, pull_request: pull });
    const { ops } = runtime(implementer, undefined, {
      report: { commit: REPORT.commit, report: body },
    });
    let sends = 0;
    const request = Object.assign(
      async () => {
        sends++;
        return Response.json(
          { code: "RUN_REPORT_INPUT", error: "Refused fixture" },
          { status: 400 }
        );
      },
      { preconnect: fetch.preconnect }
    );
    const env = { ...ops.env, DISPATCH_STATE_DIR: reportState() };
    const result = executePhaseOp(
      {
        ...ops,
        env,
        dispatch: async () =>
          new DispatchClient("http://dispatch.test", bearerCredential("session-token"), request),
      },
      {
        op: "handoff_complete",
        summary: "Implemented.",
        report: body,
        task_report: {
          run: queuedRun,
          launch: 3,
          binding_id: restartReportBinding,
          phase: "implementing",
          report_write_route: "reports",
        },
      }
    ).catch((error: unknown) => error);
    expect(await result).toBeInstanceOf(Error);
    expect(sends).toBe(0);
    expect(String(await result)).toContain("repository_id and pull_id");
  }
);

test.each(["repository_id", "pull_id"] as const)(
  "startup refuses a saved report with only %s from its immutable input",
  async (id) => {
    const fixture = queuedReportFixture(true);
    const serialized = JSON.stringify({
      report_write_route: "reports",
      request_key: "00000000-0000-4000-8000-000000000194",
      submission: {
        ...JSON.parse(fixture.row.submission),
        pull_request: { repository: "acme/widgets", number: 91, [id]: 123 },
      },
    });
    const db = new Database(fixture.database);
    try {
      db.run("UPDATE pending_reports SET submission = ?", [serialized]);
      await fixture.replay();
      expect(fixture.requests).toEqual([]);
      expect(fixture.pending()).toEqual([]);
      expect(db.query("SELECT caller_input, submission FROM refused_reports").all()).toEqual([
        { caller_input: "", submission: serialized },
      ]);
      expect(db.query("SELECT identity FROM settled_reports").all()).toEqual([]);
    } finally {
      db.close();
    }
  }
);

test("an unmarked task identity cannot start a report write", async () => {
  const fixture = queuedReportFixture();
  await expect(executePhaseOp(fixture.ops, queuedInput)).rejects.toThrow(
    "The task report outcome needs confirmation."
  );
  expect(fixture.requests).toEqual([]);
  expect(fixture.routes).toEqual([]);
  expect(fixture.lookups).toEqual([]);
  expect(existsSync(fixture.database)).toBe(false);
});

test("startup replay leaves an older SQLite report intact and asks for confirmation", async () => {
  const fixture = queuedReportFixture(true);
  await fixture.replay();
  expect(fixture.requests).toEqual([]);
  expect(fixture.warnings).toEqual([
    expect.stringContaining("The task report outcome needs confirmation."),
  ]);
  expect(fixture.pending()).toEqual([fixture.row]);
});

test("a marked task identity cannot promote a matching older pending report", async () => {
  const fixture = queuedReportFixture(true);
  await expect(
    executePhaseOp(fixture.ops, {
      ...queuedInput,
      summary: "Changed after upgrade.",
      task_report: { ...queuedInput.task_report, report_write_route: "reports" },
    })
  ).rejects.toThrow("The task report outcome needs confirmation.");
  expect(fixture.requests).toEqual([]);
  expect(fixture.routes).toEqual([]);
  expect(fixture.lookups).toEqual([]);
  expect(fixture.pending()).toEqual([fixture.row]);
});

test("startup replays the original marked report with the same plural PUT key and bytes", async () => {
  const fixture = queuedReportFixture();
  await expect(
    executePhaseOp(
      { ...fixture.ops, dispatch: () => fixture.ops.dispatch(true) },
      {
        ...queuedInput,
        task_report: { ...queuedInput.task_report, report_write_route: "reports" },
      }
    )
  ).rejects.toThrow("Dispatch did not confirm the task report.");
  expect(fixture.requests).toEqual([
    {
      method: "PUT",
      path: `/api/v2/issues/LEGION-208/runs/${queuedRun}/reports`,
      key: expect.any(String),
      body: fixture.row.submission,
    },
  ]);
  expect(fixture.requests[0]?.key).not.toBe("");
  expect(fixture.pending()).toHaveLength(1);

  await fixture.replay();
  expect(fixture.requests).toEqual([fixture.requests[0], fixture.requests[0]]);
  expect(fixture.pending()).toEqual([]);
  expect(fixture.warnings).toEqual([]);
});

test.each(["first send", "first startup", "lost reply", "lost insert race"] as const)(
  "a persisted report with a missing echo stays pending on %s",
  async (history) => {
    const fixture = queuedReportFixture();
    const input = {
      ...queuedInput,
      task_report: { ...queuedInput.task_report, report_write_route: "reports" },
    };
    const sends: Array<{ key: string | null; body: string }> = [];
    let echoed = false;
    const request = (async (_url, init) => {
      sends.push({
        key: new Headers(init?.headers).get("Idempotency-Key"),
        body: String(init?.body),
      });
      if (history === "lost reply" && sends.length === 1) throw new Error("Lost report response.");
      return echoed ? echoedReport(fixture.response, init) : Response.json(fixture.response);
    }) as typeof fetch;
    const dispatch = async () =>
      new DispatchClient("http://dispatch.test", bearerCredential("session-token"), request);
    const ops = { ...fixture.ops, dispatch };
    const invoke = (runtime = ops) =>
      executePhaseOp(runtime, input).catch((error: unknown) => error);
    if (history === "first startup") {
      await expect(
        executePhaseOp({ ...ops, dispatch: async () => undefined }, input)
      ).rejects.toThrow("saved for replay");
      await replayPendingTaskReports({
        ...ops,
        session: ops.claim.sessionID,
        env: ops.env,
        warn: () => {},
      });
    } else if (history === "lost insert race") {
      const handoffReady = Promise.withResolvers<void>();
      const handoffResume = Promise.withResolvers<void>();
      const lost = invoke({
        ...ops,
        handoffReport: async (...args) => {
          handoffReady.resolve();
          await handoffResume.promise;
          return ops.handoffReport(...args);
        },
      });
      try {
        await handoffReady.promise;
        expect(writeOutcomeUnknown(await invoke())).toBe(true);
      } finally {
        handoffResume.resolve();
      }
      expect(writeOutcomeUnknown(await lost)).toBe(true);
    } else {
      expect(writeOutcomeUnknown(await invoke())).toBe(true);
      if (history === "lost reply") expect(writeOutcomeUnknown(await invoke())).toBe(true);
    }
    const pending = fixture.pending();
    expect(pending).toHaveLength(1);
    echoed = true;
    await expect(executePhaseOp(ops, input)).resolves.toEqual(fixture.response);
    expect(fixture.pending()).toEqual([]);
    expect(sends[0]).toEqual({ key: expect.any(String), body: fixture.row.submission });
    expect(sends).toEqual(
      Array(history === "lost reply" || history === "lost insert race" ? 3 : 2).fill(sends[0])
    );
  }
);

test.each(["another call", "startup"] as const)(
  "%s shares the winning sender without settling an answer that lacks its echo",
  async (sender) => {
    const fixture = queuedReportFixture();
    const input = {
      ...queuedInput,
      task_report: {
        ...queuedInput.task_report,
        report_write_route: "reports",
        after_receipt: "00000000-0000-4000-8000-000000000189",
      },
    };
    const winnerReady = Promise.withResolvers<void>();
    const winnerResume = Promise.withResolvers<void>();
    const sends: Array<{ key: string | null; body: string }> = [];
    const stored = new Map<string | null, string>();
    let echoed = false;
    const request = (async (_url, init) => {
      const wire = {
        key: new Headers(init?.headers).get("Idempotency-Key"),
        body: String(init?.body),
      };
      sends.push(wire);
      const previous = stored.get(wire.key);
      if (previous === undefined) stored.set(wire.key, wire.body);
      else expect(wire.body).toBe(previous);
      return echoed ? echoedReport(fixture.response, init) : Response.json(fixture.response);
    }) as typeof fetch;
    const dispatch = async () =>
      new DispatchClient("http://dispatch.test", bearerCredential("session-token"), request);
    const ops = { ...fixture.ops, dispatch };
    const winner = executePhaseOp(
      {
        ...ops,
        dispatch: async () => {
          winnerReady.resolve();
          await winnerResume.promise;
          return dispatch();
        },
      },
      input
    ).catch((error: unknown) => error);
    let original: unknown[];
    let joined: Promise<unknown>;
    const warnings: string[] = [];
    try {
      await winnerReady.promise;
      original = fixture.pending();
      expect(original).toHaveLength(1);
      if (sender === "startup") {
        joined = replayPendingTaskReports({
          session: ops.claim.sessionID,
          env: ops.env,
          dispatch,
          warn: (message) => warnings.push(message),
        });
      } else {
        joined = executePhaseOp(ops, input).catch((error: unknown) => error);
      }
      expect(fixture.pending()).toEqual(original);
      expect(sends).toEqual([]);
    } finally {
      winnerResume.resolve();
    }
    expect(writeOutcomeUnknown(await winner)).toBe(true);
    const joiningResult = await joined;
    if (sender === "startup") expect(warnings).toHaveLength(1);
    else expect(writeOutcomeUnknown(joiningResult)).toBe(true);
    expect(fixture.pending()).toEqual(original);
    echoed = true;
    await expect(executePhaseOp(ops, input)).resolves.toEqual(fixture.response);
    expect(fixture.pending()).toEqual([]);
    expect(sends).toEqual(Array(2).fill(sends[0]));
    expect(JSON.parse(sends[0]?.body ?? "")).toHaveProperty(
      "after_receipt",
      input.task_report.after_receipt
    );
    expect(stored.size).toBe(1);
    const db = new Database(fixture.database, { readonly: true });
    try {
      expect(db.query("SELECT identity, submission FROM settled_reports").all()).toEqual(original);
      expect(db.query("SELECT identity FROM refused_reports").all()).toEqual([]);
    } finally {
      db.close();
    }
  }
);

test("a fresh provider wait on an earlier startup send recovers its original request", async () => {
  const fixture = queuedReportFixture();
  const session = fixture.ops.claim.sessionID;
  const identity = [
    session,
    fixture.ops.claim.issue,
    queuedRun,
    3,
    restartReportBinding,
    null,
  ] as const;
  const local = new TaskReportStore(fixture.ops.env, session);
  const report = local.save(identity, "reports", "new report", JSON.parse(fixture.row.submission));
  let refreshes = 0;
  const client = (send: DispatchClient["reportWorkflowRun"]) =>
    Object.assign(new DispatchClient("http://dispatch.test", bearerCredential("session-token")), {
      reportWorkflowRun: send,
    });
  const warnings: string[] = [];
  await local.replay({
    signal: undefined,
    tellAgent: undefined,
    dispatch: async () =>
      client(async () => {
        throw new Error("The first reply went missing.");
      }),
    warn: (message) => warnings.push(message),
  });
  expect(warnings).toHaveLength(1);
  const sent = await local.send(report, "agent", {
    dispatch: async () => {
      refreshes++;
      return client(async (_issue, _run, submission, _signal, key, saved) => {
        expect(key).toBe(JSON.parse(report.submission).request_key);
        expect(saved).toMatchObject({ recovering: true, body: JSON.stringify(submission) });
        if (refreshes === 1) {
          throw new DispatchServiceError(RUN_REPORT_PULL_IDENTITY_UNAVAILABLE, 503, "Try again.");
        }
        return fixture.response;
      });
    },
    signal: undefined,
    tellAgent: undefined,
    sleep: async () => {},
  });
  expect(refreshes).toBe(2);
  expect(sent).toEqual({ receipt: fixture.response });
  expect(fixture.pending()).toEqual([]);
});

test("startup keeps a saved worker session member with a lone pull ID pending", async () => {
  const fixture = queuedReportFixture(true);
  const session = fixture.ops.claim.sessionID;
  const local = new TaskReportStore(fixture.ops.env, session);
  const envelope = {
    report_write_route: "reports",
    request_key: "00000000-0000-4000-8000-000000000194",
    submission: {
      ...JSON.parse(fixture.row.submission),
      session: "ses_other",
      pull_request: { repository: "acme/widgets", number: 91, pull_id: 123 },
    },
  };
  const submission = JSON.stringify(envelope);
  using db = new Database(fixture.database);
  db.run("UPDATE pending_reports SET submission = ?", [submission]);
  const warnings: string[] = [];
  let clients = 0;
  await local.replay({
    signal: undefined,
    tellAgent: undefined,
    dispatch: async () => {
      clients++;
      return undefined;
    },
    warn: (message) => warnings.push(message),
  });
  expect(warnings.join("\n")).toContain("outcome needs confirmation");
  expect(clients).toBe(0);
  expect(fixture.pending()).toEqual([{ identity: fixture.row.identity, submission }]);
  expect(db.query("SELECT identity FROM refused_reports").all()).toEqual([]);
});

test("a stale paired-ID recovery leaves the corrected pending row and historical refusal intact", async () => {
  const fixture = queuedReportFixture(true);
  const session = fixture.ops.claim.sessionID;
  const identity = [
    session,
    fixture.ops.claim.issue,
    queuedRun,
    3,
    restartReportBinding,
    null,
  ] as const;
  const local = new TaskReportStore(fixture.ops.env, session);
  const submission = JSON.parse(fixture.row.submission);
  const old = JSON.stringify({
    report_write_route: "reports",
    request_key: "00000000-0000-4000-8000-000000000194",
    caller_input: "original lone ID",
    submission: {
      ...submission,
      pull_request: { repository: "acme/widgets", number: 91, pull_id: 123 },
    },
  });
  const db = new Database(fixture.database);
  try {
    db.run("UPDATE pending_reports SET submission = ?", [old]);
    const first = local.find(identity, "original lone ID");
    const stale = local.find(identity, "original lone ID");
    if (first === undefined || stale === undefined) {
      throw new Error("Expected two reads of the old row.");
    }
    let clients = 0;
    const dispatch = async () => {
      clients++;
      return undefined;
    };
    const send = { dispatch, signal: undefined, tellAgent: undefined };
    await expect(local.send(first, "agent", send)).rejects.toThrow("repository_id and pull_id");
    const corrected = local.save(identity, "reports", "corrected IDs", {
      ...submission,
      pull_request: { repository: "acme/widgets", number: 91, repository_id: 10, pull_id: 123 },
    });
    await expect(local.send(stale, "agent", send)).rejects.toThrow("repository_id and pull_id");
    expect(clients).toBe(0);
    expect(fixture.pending()).toEqual([
      { identity: fixture.row.identity, submission: corrected.submission },
    ]);
    expect(db.query("SELECT caller_input, submission FROM refused_reports").all()).toEqual([
      { caller_input: "original lone ID", submission: old },
    ]);
    expect(db.query("SELECT identity FROM settled_reports").all()).toEqual([]);
    expect(JSON.parse(corrected.submission).request_key).not.toBe(JSON.parse(old).request_key);
  } finally {
    db.close();
  }
});

test("startup requires the submitted verdict and commit even when the receipt echoes the key", async () => {
  const fixture = queuedReportFixture();
  const input = {
    ...queuedInput,
    task_report: { ...queuedInput.task_report, report_write_route: "reports" },
  };
  await expect(
    executePhaseOp({ ...fixture.ops, dispatch: async () => undefined }, input)
  ).rejects.toThrow("saved for replay");
  const original = fixture.pending();
  for (const field of ["commit", "verdict"] as const) {
    const fetchReport = (async (_url, init) =>
      echoedReport({ ...fixture.response, [field]: undefined }, init)) as typeof fetch;
    const warnings: string[] = [];
    await replayPendingTaskReports({
      session: fixture.ops.claim.sessionID,
      env: fixture.ops.env,
      dispatch: async () =>
        new DispatchClient("http://dispatch.test", bearerCredential("session-token"), fetchReport),
      warn: (message) => warnings.push(message),
    });
    expect(warnings).toHaveLength(1);
    expect(fixture.pending()).toEqual(original);
  }
  await fixture.replay();
  expect(fixture.pending()).toEqual([]);
  expect(fixture.warnings).toEqual([]);
});

test.each(["accepted", "historical"] as const)(
  "a settled %s report stays out of startup replay and repeats with its original evidence",
  async (status) => {
    const fixture = queuedReportFixture(false, status);
    const input = {
      ...queuedInput,
      task_report: { ...queuedInput.task_report, report_write_route: "reports" },
    };
    await expect(executePhaseOp(fixture.ops, input)).resolves.toMatchObject({ status });
    expect(fixture.lookups).toHaveLength(1);
    expect(fixture.requests).toHaveLength(1);
    expect(fixture.pending()).toEqual([]);

    await fixture.replay();
    expect(fixture.requests).toHaveLength(1);
    expect(fixture.warnings).toEqual([]);
    await expect(
      executePhaseOp(
        {
          ...fixture.ops,
          handoffReport: async () => {
            throw new Error("This checkout now stands on a different commit.");
          },
        },
        input
      )
    ).resolves.toMatchObject({ status });
    expect(fixture.requests).toEqual([fixture.requests[0], fixture.requests[0]]);
  }
);

test("replay keeps each offline launch until Dispatch answers for that session and launch", async () => {
  const run = "00000000-0000-4000-8000-000000000121";
  const bindings = ["00000000-0000-4000-8000-000000000122", "00000000-0000-4000-8000-000000000123"];
  const { ops, routes } = runtime({ ...implementer, role: "tester" });
  const env = { ...ops.env, DISPATCH_STATE_DIR: reportState() };
  for (const [index, binding] of bindings.entries()) {
    await expect(
      executePhaseOp(
        { ...ops, env },
        {
          op: "handoff_complete",
          summary: `Tested launch ${index + 1}.`,
          verdict: "pass",
          report: IMPLEMENTED,
          task_report: {
            run,
            launch: index + 1,
            binding_id: binding,
            phase: "testing",
            report_write_route: "reports",
          },
        }
      )
    ).rejects.toThrow("The task report is saved for replay.");
  }

  const received: Array<{ path: string; body: unknown }> = [];
  const wire: Array<{ method: string | undefined; key: string | null; body: string }> = [];
  const warnings: string[] = [];
  let firstSession = "ses_other";
  const dispatchFetch = (async (input, init) => {
    const path = new URL(input.toString()).pathname;
    const bytes = String(init?.body);
    wire.push({
      method: init?.method,
      key: new Headers(init?.headers).get("Idempotency-Key"),
      body: bytes,
    });
    const body = JSON.parse(bytes);
    received.push({ path, body });
    return echoedReport(
      {
        id: "00000000-0000-4000-8000-000000000124",
        issue: "LEGION-208",
        run,
        launch: body.launch,
        session: body.launch === 1 ? firstSession : ops.claim.sessionID,
        summary: body.summary,
        commit: REPORT.commit,
        verdict: "pass",
        body: IMPLEMENTED,
        status: "accepted",
      },
      init
    );
  }) as typeof fetch;
  const replay = {
    env,
    dispatch: async () =>
      new DispatchClient("http://dispatch.test", bearerCredential("session-token"), dispatchFetch),
    warn: (message: string) => warnings.push(message),
  };
  await replayPendingTaskReports({ ...replay, session: "ses_other" });
  expect(received).toEqual([]);
  expect(warnings).toEqual([]);

  await replayPendingTaskReports({ ...replay, session: ops.claim.sessionID });
  const first = {
    path: `/api/v2/issues/LEGION-208/runs/${run}/reports`,
    body: {
      launch: 1,
      binding_id: bindings[0],
      summary: "Tested launch 1.",
      verdict: "pass",
      commit: REPORT.commit,
      body: IMPLEMENTED,
    },
  };
  expect(received).toEqual([
    first,
    {
      ...first,
      body: { ...first.body, launch: 2, binding_id: bindings[1], summary: "Tested launch 2." },
    },
  ]);
  expect(warnings).toHaveLength(1);
  expect(warnings[0]).toContain("ANSWER_INVALID");
  expect(warnings[0]).toContain("handoff_complete");

  firstSession = ops.claim.sessionID;
  await replayPendingTaskReports({ ...replay, session: ops.claim.sessionID });
  expect(received.slice(2)).toEqual([first]);
  await replayPendingTaskReports({ ...replay, session: ops.claim.sessionID });
  expect(received.slice(2)).toEqual([first]);
  expect(wire).toHaveLength(3);
  expect(wire.map(({ method }) => method)).toEqual(["PUT", "PUT", "PUT"]);
  expect(wire[0]?.key).toBeTruthy();
  expect(wire[1]?.key).toBeTruthy();
  expect(wire[0]?.key).not.toBe(wire[1]?.key);
  expect(wire[2]).toEqual(wire[0]);
  expect(routes).toEqual([]);
});

test.each([false, true])(
  "a pending pull report reuses the original work and stops when cancelled (%s)",
  async (stop) => {
    const pull = { repository: "acme/widgets", number: 91, repository_id: 282, pull_id: 723 };
    const body = JSON.stringify({ head: REPORT.commit, pull_request: pull, note: "Implemented." });
    const { ops } = runtime(implementer, undefined, {
      report: { commit: REPORT.commit, report: body },
    });
    const env = { ...ops.env, DISPATCH_STATE_DIR: reportState() };
    const restart = new AbortController();
    const run = "00000000-0000-4000-8000-000000000131";
    const binding = "00000000-0000-4000-8000-000000000132";
    const { promise: firstSent, resolve: markSent } = Promise.withResolvers<void>();
    const sent: string[] = [];
    const keys: Array<string | null> = [];
    let available = false;
    let handoffs = 0;
    const server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      async fetch(request) {
        sent.push(await request.text());
        keys.push(request.headers.get("Idempotency-Key"));
        markSent();
        if (!available) {
          return Response.json(
            { code: "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE", error: "Still pending" },
            { status: 503 }
          );
        }
        return echoedReport(
          {
            id: "00000000-0000-4000-8000-000000000133",
            issue: "LEGION-208",
            run,
            launch: 1,
            session: ops.claim.sessionID,
            summary: "Implemented.",
            commit: REPORT.commit,
            body,
            pull_request: pull,
            status: "accepted",
          },
          { headers: request.headers }
        );
      },
    });
    onTestFinished(() => server.stop(true));
    const dispatch = async () =>
      new DispatchClient(server.url.origin, bearerCredential("session-token"), fetch, {
        deadlineMs: 500,
      });
    const result = executePhaseOp(
      {
        ...ops,
        env,
        dispatch,
        restart: { signal: restart.signal },
        handoffReport: async (...args) => {
          handoffs++;
          return ops.handoffReport(...args);
        },
      },
      {
        op: "handoff_complete",
        summary: "Implemented.",
        report: body,
        task_report: {
          run,
          launch: 1,
          binding_id: binding,
          phase: "implementing",
          report_write_route: "reports",
        },
      }
    ).then(
      (receipt) => receipt.status,
      (error: unknown) => {
        if (!stop) throw error;
        return "interrupted";
      }
    );
    await Promise.race([
      firstSent,
      result.then((status) => {
        throw new Error(`the report ended as ${status} before it was sent`);
      }),
    ]);
    if (stop) restart.abort();
    else available = true;
    expect(await result).toBe(stop ? "interrupted" : "accepted");
    expect(sent).toHaveLength(stop ? 1 : 2);
    if (stop) {
      available = true;
      await replayPendingTaskReports({
        env,
        session: ops.claim.sessionID,
        dispatch,
        warn: () => {},
      });
    }
    expect(sent).toHaveLength(2);
    expect(JSON.parse(sent[0] ?? "null")).toMatchObject({ body, pull_request: pull });
    expect(sent[1]).toBe(sent[0]);
    expect(keys[0]).toEqual(expect.any(String));
    expect(keys[1]).toBe(keys[0]);
    expect(handoffs).toBe(1);
  }
);

test.each([
  ["RUN_REPORT_INPUT", false],
  ["DECISION_BLOCK_IN_BODY", false],
  ["CAP_EXCEEDED", false],
  ["RUN_REPORT_INPUT", true],
] as const)(
  "a gateway %s keeps the original report pending after earlier uncertainty (429: %s)",
  async (code, throttled) => {
    const fixture = queuedReportFixture();
    const input = {
      ...queuedInput,
      task_report: { ...queuedInput.task_report, report_write_route: "reports" },
    };
    const sent: Array<{ key: string | null; body: string }> = [];
    let available = false;
    const fetchReport = (async (_url, init) => {
      const key = new Headers(init?.headers).get("Idempotency-Key");
      sent.push({ key, body: String(init?.body) });
      if (available) return echoedReport(fixture.response, init);
      if (sent.length === 1) {
        if (throttled) return Response.json({ code: "UPSTREAM_QUOTA" }, { status: 429 });
        throw new Error("the first reply was unavailable");
      }
      return Response.json(
        { code, error: "The gateway supplied an input refusal." },
        { status: 400, headers: { "Idempotency-Key": key ?? "", "Idempotency-Replayed": "?1" } }
      );
    }) as typeof fetch;
    const dispatch = async () =>
      new DispatchClient("http://dispatch.test", bearerCredential("session-token"), fetchReport, {
        writeRetry: { ...DISPATCH_WRITE_RETRY, pause: async () => {} },
      });
    const ops = { ...fixture.ops, dispatch };
    if (!throttled) {
      await expect(executePhaseOp(ops, input)).rejects.toThrow();
    }

    const first = await executePhaseOp(ops, input).catch((error: unknown) => error);
    expect(first).toMatchObject({
      status: throttled ? 429 : 400,
      code: throttled ? "UPSTREAM_QUOTA" : code,
    });
    expect(writeOutcomeUnknown(first)).toBe(true);
    expect(sent).toHaveLength(2);
    const standing = fixture.pending();
    expect(standing).toHaveLength(1);
    const db = new Database(fixture.database, { readonly: true });
    try {
      expect(db.query("SELECT identity FROM refused_reports").all()).toEqual([]);
      expect(db.query("SELECT identity FROM settled_reports").all()).toEqual([]);
      const second = await executePhaseOp(ops, { ...input, summary: "Proposed change." }).catch(
        (error: unknown) => error
      );
      expect(second).toMatchObject({ status: 400, code });
      expect(writeOutcomeUnknown(second)).toBe(true);
      expect(fixture.pending()).toEqual(standing);
      expect(db.query("SELECT identity FROM refused_reports").all()).toEqual([]);

      available = true;
      await expect(executePhaseOp(ops, input)).resolves.toEqual(fixture.response);
      expect(fixture.pending()).toEqual([]);
      expect(db.query("SELECT identity, submission FROM settled_reports").all()).toEqual(standing);
      expect(db.query("SELECT identity FROM refused_reports").all()).toEqual([]);
    } finally {
      db.close();
    }
    expect(sent[0]).toEqual({ key: expect.any(String), body: fixture.row.submission });
    expect(sent).toEqual(Array(4).fill(sent[0]));
  }
);

test("a provider wait preserves an unanswered send from before the credential refreshed", async () => {
  const fixture = queuedReportFixture();
  const input = {
    ...queuedInput,
    task_report: { ...queuedInput.task_report, report_write_route: "reports" },
  };
  const sent: Array<{ key: string | null; body: string }> = [];
  let refreshed = 0;
  const credential = {
    ...bearerCredential("session-token"),
    stale: () => {
      refreshed++;
    },
  };
  const fetchReport = (async (_url, init) => {
    sent.push({ key: new Headers(init?.headers).get("Idempotency-Key"), body: String(init?.body) });
    switch (sent.length) {
      case 1:
        return Response.json(
          { code: "BROKER_TOKEN_NOT_ACTIVE", error: "Token needs replacement." },
          { status: 401 }
        );
      case 2:
        return Response.json(
          { code: RUN_REPORT_PULL_IDENTITY_UNAVAILABLE, error: "Pull identity is unavailable." },
          { status: 503 }
        );
      default:
        return Response.json(
          { code: "RUN_REPORT_INPUT", error: "The request may need a correction." },
          { status: 400 }
        );
    }
  }) as typeof fetch;
  const dispatch = async () => new DispatchClient("http://dispatch.test", credential, fetchReport);
  const rejected = await executePhaseOp(
    { ...fixture.ops, dispatch, restart: { sleep: async () => {} } },
    input
  ).catch((error: unknown) => error);
  expect(refreshed).toBe(1);
  expect(sent).toEqual(Array(3).fill({ key: expect.any(String), body: fixture.row.submission }));
  expect(new Set(sent.map((row) => row.key)).size).toBe(1);
  expect(rejected).toMatchObject({ code: "RUN_REPORT_INPUT", status: 400 });
  expect(writeOutcomeUnknown(rejected)).toBe(true);
  expect(fixture.pending()).toHaveLength(1);
  using db = new Database(fixture.database, { readonly: true });
  expect(db.query("SELECT identity FROM refused_reports").all()).toEqual([]);
});

test.each([true, false])(
  "startup skips a historical refusal with known caller input %s",
  async (knownInput) => {
    const fixture = queuedReportFixture(true);
    const input = {
      ...queuedInput,
      task_report: { ...queuedInput.task_report, report_write_route: "reports" },
    };
    const callerInput = JSON.stringify({
      summary: queuedInput.summary,
      verdict: queuedInput.verdict,
      report: queuedInput.report,
    });
    const key = "00000000-0000-4000-8000-000000000194";
    const saved = JSON.stringify({
      report_write_route: "reports",
      request_key: key,
      ...(knownInput ? { caller_input: callerInput } : {}),
      submission: JSON.parse(fixture.row.submission),
    });
    const db = new Database(fixture.database);
    try {
      db.run(`CREATE TABLE refused_reports (
        identity TEXT NOT NULL, caller_input TEXT NOT NULL, submission TEXT NOT NULL,
        PRIMARY KEY (identity, caller_input)
      )`);
      db.run("DELETE FROM pending_reports");
      db.run("INSERT INTO refused_reports VALUES (?, ?, ?)", [
        fixture.row.identity,
        knownInput ? callerInput : "",
        saved,
      ]);
      await fixture.replay();
      expect(fixture.requests).toEqual([]);
      expect(fixture.warnings).toEqual([]);
      const refused = fixture.response;
      const sends: Array<{ key: string | null; body: string }> = [];
      const fetchReport = (async (_url, init) => {
        const sentKey = new Headers(init?.headers).get("Idempotency-Key");
        sends.push({ key: sentKey, body: String(init?.body) });
        return sentKey === key
          ? Response.json(
              { code: "RUN_REPORT_INPUT", error: "Historically refused." },
              { status: 400 }
            )
          : echoedReport({ ...refused, summary: "Corrected report." }, init);
      }) as typeof fetch;
      const ops = {
        ...fixture.ops,
        dispatch: async () =>
          new DispatchClient(
            "http://dispatch.test",
            bearerCredential("session-token"),
            fetchReport
          ),
      };
      const revised = { ...input, summary: "Corrected report." };
      if (knownInput) {
        await expect(executePhaseOp(ops, input)).rejects.toThrow("RUN_REPORT_INPUT");
        expect(sends).toEqual([{ key, body: fixture.row.submission }]);
        await expect(executePhaseOp(ops, revised)).resolves.toMatchObject({
          summary: revised.summary,
        });
        expect(sends).toHaveLength(2);
        expect(sends[1]?.key).not.toBe(key);
      } else {
        await expect(executePhaseOp(ops, revised)).rejects.toThrow(
          "The task report outcome needs confirmation."
        );
        expect(sends).toEqual([]);
      }
      expect(db.query("SELECT submission FROM refused_reports").all()).toEqual([
        { submission: saved },
      ]);
    } finally {
      db.close();
    }
  }
);

test.each([
  ["BAD_REQUEST", 400],
  ["RUN_REPORT_FORBIDDEN", 403],
  ["RUN_REPORT_CONFLICT", 409],
] as const)("%s preserves the first bound report bytes", async (code, status) => {
  const { ops } = runtime({ ...implementer, role: "tester" });
  const run = "00000000-0000-4000-8000-000000000151";
  const binding = "00000000-0000-4000-8000-000000000152";
  const receipt = {
    id: "00000000-0000-4000-8000-000000000153",
    issue: "LEGION-208",
    run,
    launch: 3,
    session: ops.claim.sessionID,
    summary: "Tests passed.",
    commit: REPORT.commit,
    verdict: "pass",
    body: IMPLEMENTED,
    status: "accepted",
  };
  const sent: string[] = [];
  const fetchReport = (async (_input, init) => {
    sent.push(String(init?.body));
    if (sent.length === 1) {
      return Response.json({ code, error: "RUN_REPORT_INPUT is only text here." }, { status });
    }
    return echoedReport(receipt, init);
  }) as typeof fetch;
  const bound = {
    ...ops,
    env: { ...ops.env, DISPATCH_STATE_DIR: reportState() },
    dispatch: async () =>
      new DispatchClient("http://dispatch.test", bearerCredential("session-token"), fetchReport),
  } satisfies PhaseOpRuntime;
  const input = {
    op: "handoff_complete",
    summary: receipt.summary,
    verdict: "pass",
    report: IMPLEMENTED,
    task_report: {
      run,
      launch: 3,
      binding_id: binding,
      phase: "testing",
      report_write_route: "reports",
    },
  };
  await expect(executePhaseOp(bound, input)).rejects.toThrow(code);
  await expect(
    executePhaseOp(bound, { ...input, summary: "Changed after the generic refusal." })
  ).resolves.toEqual(receipt);
  expect(JSON.parse(sent[0] ?? "null")).toMatchObject({
    summary: "Tests passed.",
    binding_id: binding,
  });
  expect(sent).toEqual([sent[0], sent[0]]);
});

test("a bound report can be repeated unchanged after a lost answer without contacting the daemon", async () => {
  const { ops, routes } = runtime({ ...implementer, role: "tester" });
  const run = "00000000-0000-4000-8000-000000000007";
  const binding = "00000000-0000-4000-8000-000000000008";
  const receipt = {
    id: "00000000-0000-4000-8000-000000000009",
    issue: "LEGION-208",
    run,
    launch: 1,
    session: ops.claim.sessionID,
    summary: "Tests passed",
    commit: REPORT.commit,
    verdict: "pass",
    body: IMPLEMENTED,
  };
  const sent: (string | undefined)[] = [];
  const keys: Array<string | null> = [];
  const dispatchFetch = (async (_input, init) => {
    sent.push(typeof init?.body === "string" ? init.body : undefined);
    keys.push(new Headers(init?.headers).get("Idempotency-Key"));
    switch (sent.length) {
      case 1:
        throw new Error("connection lost");
      case 2:
        return echoedReport(
          {
            ...receipt,
            binding_id: binding,
            status: "historical",
            write_recipients: {
              known: true,
              items: [{ kind: "role", id: `check-${binding}`, state: "routed" }],
              event_ids: [42],
            },
            reason: `Run ${binding} needs a current test head.`,
          },
          init
        );
      case 3:
        return echoedReport({ ...receipt, status: "unrecognized" }, init);
      case 5:
        return echoedReport(
          {
            ...receipt,
            id: "00000000-0000-4000-8000-000000000010",
            status: "accepted",
          },
          init
        );
      default:
        return Response.json(
          { code: "REPORT_STALE", error: `Run ${binding} is no longer current.` },
          { status: 409 }
        );
    }
  }) as typeof fetch;
  const bound = {
    ...ops,
    env: { ...ops.env, DISPATCH_STATE_DIR: reportState() },
    dispatch: async () =>
      new DispatchClient("http://dispatch.test", bearerCredential("session-token"), dispatchFetch),
  } satisfies PhaseOpRuntime;
  const input = {
    op: "handoff_complete",
    summary: "Tests passed",
    verdict: "pass",
    report: IMPLEMENTED,
    task_report: {
      run,
      launch: 1,
      binding_id: binding,
      phase: "testing",
      report_write_route: "reports",
    },
  };
  await expect(executePhaseOp(bound, input)).rejects.toThrow(
    "Dispatch did not confirm the task report."
  );
  await expect(
    executePhaseOp(bound, { ...input, summary: "Changed after the loss" })
  ).resolves.toEqual({
    ...receipt,
    status: "historical",
    reason: "Run [redacted] needs a current test head.",
    write_recipients: {
      known: true,
      items: [{ kind: "role", id: "check-[redacted]", state: "routed" }],
      event_ids: [42],
    },
  });
  const invalid = await executePhaseOp(bound, input).catch((error: unknown) => error);
  expect(writeOutcomeUnknown(invalid)).toBe(true);
  expect(invalid).toMatchObject({ code: "ANSWER_INVALID", status: 200 });
  const stale = await executePhaseOp(bound, input).catch((error: unknown) => error);
  expect(stale).toMatchObject({ code: "REPORT_STALE", status: 409 });
  expect(writeOutcomeUnknown(stale)).toBe(true);
  expect(JSON.stringify(stale)).not.toContain(binding);
  expect(sent).toHaveLength(4);
  expect(new Set(sent).size).toBe(1);
  expect(keys[0]).toBeTruthy();
  expect(new Set(keys)).toEqual(new Set([keys[0]]));
  await expect(
    executePhaseOp(bound, {
      ...input,
      task_report: { ...input.task_report, after_receipt: receipt.id },
    })
  ).resolves.toMatchObject({ id: "00000000-0000-4000-8000-000000000010", status: "accepted" });
  expect(sent).toHaveLength(5);
  expect(keys[4]).toBeTruthy();
  expect(keys[4]).not.toBe(keys[0]);
  expect(JSON.parse(sent[4] ?? "")).toEqual({
    ...JSON.parse(sent[0] ?? ""),
    after_receipt: receipt.id,
  });
  expect(routes).toEqual([]);
});

test("a bound retro retries the same rating after Dispatch loses the reply", async () => {
  const { ops, routes, lookups } = runtime({
    ...implementer,
    role: "retro",
    sessionID: "ses_retro",
  });
  const run = "00000000-0000-4000-8000-000000000081";
  const binding = "00000000-0000-4000-8000-000000000082";
  const reason = "The review caught a missing case.";
  const task = {
    run,
    launch: 3,
    binding_id: binding,
    phase: "step",
    report_write_route: "reports",
  };
  const input = {
    op: "handoff_complete",
    summary: "Reviewed the plan.",
    task_report: task,
    plan_rating: 4,
    plan_reason: reason,
  };
  const receipt = {
    id: "00000000-0000-4000-8000-000000000083",
    issue: ops.claim.issue,
    run,
    launch: 3,
    session: ops.claim.sessionID,
    summary: input.summary,
    body: "",
    status: "accepted",
    rating: 4,
    rating_reason: reason,
  };
  const sent: string[] = [];
  const fetchReport = (async (url, init) => {
    expect(init?.method).toBe("PUT");
    expect(new URL(url.toString()).pathname).toBe(
      `/api/v2/issues/${ops.claim.issue}/runs/${run}/reports`
    );
    sent.push(String(init?.body));
    if (sent.length === 1) throw new Error("lost response");
    return echoedReport(receipt, init);
  }) as typeof fetch;
  const rated = {
    ...ops,
    env: { ...ops.env, DISPATCH_STATE_DIR: reportState() },
    dispatch: async () =>
      new DispatchClient("http://dispatch.test", bearerCredential("session-token"), fetchReport),
  };
  for (const fields of [{ verdict: "fail" }, { report: IMPLEMENTED }, { failed_tasks: ["a"] }]) {
    await expect(executePhaseOp(rated, { ...input, ...fields })).rejects.toThrow(
      "A retro task report carries no verdict, handoff report or failed_tasks."
    );
  }
  expect(sent).toEqual([]);
  await expect(executePhaseOp(rated, input)).rejects.toThrow("did not confirm the task report");
  await expect(
    executePhaseOp(rated, { ...input, plan_rating: 2, plan_reason: "A different reason." })
  ).resolves.toEqual(receipt);
  expect(sent).toEqual([sent[0], sent[0]]);
  expect(JSON.parse(sent[0] ?? "")).toEqual({
    launch: 3,
    binding_id: binding,
    summary: input.summary,
    rating: 4,
    rating_reason: reason,
  });
  expect(lookups).toEqual([]);
  expect(routes).toEqual([]);
});

async function assertProtectedMergerReplay(length: number) {
  const { ops, routes, lookups } = runtime({
    ...implementer,
    role: "merger",
    sessionID: "ses_merger",
  });
  const run = "00000000-0000-4000-8000-000000000181";
  const binding = "00000000-0000-4000-8000-000000000182";
  const head = "a".repeat(length);
  const merge = "b".repeat(length);
  const input = {
    op: "handoff_complete",
    summary: "The assigned pull merged.",
    task_report: {
      run,
      launch: 3,
      binding_id: binding,
      phase: "step",
      report_write_route: "reports",
    },
    report: JSON.stringify({
      head,
      pull_request: { repository: "acme/widgets", number: 70, merge_commit: merge },
    }),
  };
  const facts = {
    summary: input.summary,
    commit: head,
    pull_request: { repository: "acme/widgets", number: 70, merge_commit: merge },
  };
  const receipt = {
    ...facts,
    id: "00000000-0000-4000-8000-000000000183",
    issue: ops.claim.issue,
    run,
    launch: 3,
    session: ops.claim.sessionID,
    body: "",
    status: "accepted",
  };
  const sent: string[] = [];
  const applied: string[] = [];
  const fetchReport = (async (url, init) => {
    expect(init?.method).toBe("PUT");
    expect(new URL(url.toString()).pathname).toBe(
      `/api/v2/issues/${ops.claim.issue}/runs/${run}/reports`
    );
    sent.push(String(init?.body));
    if (applied.length === 0) {
      applied.push(sent[0]);
      throw new Error("lost response");
    }
    expect(sent.at(-1)).toBe(applied[0]);
    return echoedReport(receipt, init);
  }) as typeof fetch;
  const bound = {
    ...ops,
    env: { ...ops.env, DISPATCH_STATE_DIR: reportState() },
    dispatch: async () =>
      new DispatchClient("http://dispatch.test", bearerCredential("session-token"), fetchReport),
  };

  await expect(executePhaseOp(bound, { ...input, merged_pull_request: {} })).rejects.toThrow(
    'handoff_complete does not accept field "merged_pull_request"'
  );
  await expect(executePhaseOp({ ...bound, claim: implementer }, input)).rejects.toThrow(
    "Only a bound merger can report a pull request's merge commit."
  );
  await expect(executePhaseOp(bound, { ...input, verdict: "pass" })).rejects.toThrow(
    "A merger reports its protected merge with summary, task_report and report."
  );
  expect(sent).toEqual([]);
  await expect(executePhaseOp(bound, input)).rejects.toThrow("did not confirm the task report");
  await expect(executePhaseOp(bound, input)).resolves.toEqual(receipt);
  expect(sent).toEqual([sent[0], sent[0]]);
  expect(applied).toEqual([sent[0]]);
  expect(JSON.parse(sent[0] ?? "")).toEqual({ launch: 3, binding_id: binding, ...facts });
  expect(lookups).toEqual([]);
  expect(routes).toEqual([]);
}

test("a bound merger reports the exact completed pull to Dispatch and replays it unchanged", () =>
  assertProtectedMergerReplay(40));

test.each([40, 64])("a merger reports %i-character GitHub commits", assertProtectedMergerReplay);

test("a bound report cannot be submitted as a production check, retro or merge", async () => {
  const { ops, routes } = runtime({ ...implementer, role: "tester" });
  const task = {
    run: "00000000-0000-4000-8000-000000000007",
    launch: 1,
    binding_id: "00000000-0000-4000-8000-000000000008",
  };
  for (const fields of [
    { task_report: { ...task, phase: "testing" }, verdict: "pass", check_opened_at: CHECK_OPENED },
    { task_report: { ...task, phase: "retro" } },
    { task_report: { ...task, phase: "merging" } },
    { task_report: { ...task, phase: "step" }, plan_rating: 4, plan_reason: "It fit." },
  ]) {
    await expect(
      executePhaseOp(ops, { op: "handoff_complete", summary: "Done", ...fields })
    ).rejects.toThrow("task_report only reports a regular task");
  }
  expect(routes).toEqual([]);
});

const CHECK_OPENED = "2026-10-19T06:00:00.123456Z";

const LOOK_ID = "AW4FVNJMOMMYLHJQ7XVPHX5RIA";

test("a look's report names its check and its look and is posted as it is, with no record read", async () => {
  for (const phase of ["implementing", "done"] as const) {
    const state = stateAtPhase(phase);
    const { ops, routes, posted, lookups } = runtime({ ...implementer, role: "tester" }, state);
    await expect(
      executePhaseOp(ops, {
        op: "handoff_complete",
        summary: "still checking",
        verdict: "pending",
        wake_at: NEXT_LOOK,
        check_opened_at: CHECK_OPENED,
        look_id: LOOK_ID,
      })
    ).resolves.toEqual({});
    expect(routes).toEqual(["/legion/v1/grants", "/legion/v1/handoff/complete"]);
    expect(lookups).toEqual([]);
    expect(posted.at(-1)).toEqual({
      grantId: "grant-for-one-command",
      summary: "still checking",
      verdict: "pending",
      wakeAt: NEXT_LOOK,
      checkOpenedAt: CHECK_OPENED,
      lookId: LOOK_ID,
    });
  }
});

test.each(["done", "verifying"] as const)(
  "the tool prepares a phase completion without check_opened_at in %s",
  async (phase) => {
    const state = stateAtPhase(phase, checkRecord());
    const tester = { ...implementer, role: "tester" };
    const { ops, lookups, posted } = runtime(tester, state, {
      completionPhases: { [tester.claimToken]: "testing" },
    });
    await executePhaseOp(ops, { op: "handoff_complete", summary: "tests pass", verdict: "pass" });
    expect(lookups).toEqual([`${phase} tester of testing`]);
    expect(posted.at(-1)).toEqual({
      grantId: "grant-for-one-command",
      summary: "tests pass",
      verdict: "pass",
      ...REPORT,
    });
    for (const input of [
      { verdict: "pending" },
      { verdict: "pass", wake_at: NEXT_LOOK },
      { verdict: "pass", look_id: LOOK_ID },
    ]) {
      const fresh = runtime({ ...implementer, role: "tester" }, state);
      await expect(
        executePhaseOp(fresh.ops, { op: "handoff_complete", summary: "waiting", ...input })
      ).rejects.toThrow("check_opened_at");
      expect(fresh.routes).toEqual([]);
    }
  },
  210_000
);

test("a look's report refuses here only what no state decides", async () => {
  for (const fields of [
    {},
    { verdict: "fail", return_to: 1 },
    { verdict: "pass", wake_at: NEXT_LOOK },
  ]) {
    const { ops, routes } = runtime();
    await expect(
      executePhaseOp(ops, {
        op: "handoff_complete",
        summary: "looked",
        check_opened_at: CHECK_OPENED,
        ...fields,
      })
    ).rejects.toThrow();
    expect(routes).toEqual([]);
  }
  const { ops, posted } = closedRuntime(implementer, checkRecord({ last: true }), {
    status: 400,
    code: "CHECK_WAKE_UNEXPECTED",
    error: "no next look",
  });
  await expect(
    executePhaseOp(ops, {
      op: "handoff_complete",
      summary: "looked",
      verdict: "pending",
      wake_at: NEXT_LOOK,
      check_opened_at: CHECK_OPENED,
      look_id: LOOK_ID,
    })
  ).rejects.toThrow("CHECK_WAKE_UNEXPECTED");
  expect(posted.at(-1)).toMatchObject({
    checkOpenedAt: CHECK_OPENED,
    lookId: LOOK_ID,
    wakeAt: NEXT_LOOK,
  });
});

test("a tester's step completion beside an open check of its role sends its report and return_to", async () => {
  const state = stateAtPhase("testing", checkRecord({ role: "tester" }));
  const { ops, posted, lookups } = runtime({ ...implementer, role: "tester" }, state);
  await executePhaseOp(ops, {
    op: "handoff_complete",
    summary: "failed",
    verdict: "fail",
    return_to: 1,
  });
  expect(lookups).toEqual(["testing tester"]);
  expect(posted.at(-1)).toEqual({
    grantId: "grant-for-one-command",
    summary: "failed",
    verdict: "fail",
    ...REPORT,
    returnTo: 1,
  });
});

test("the phase ops' fields, as a host declares them, are every field of every op, each optional, from the host's Zod", () => {
  const declared = z.toJSONSchema(z.object({ op: z.enum(PHASE_OPS), ...phaseOpParameters(z) }));
  expect(declared).toMatchObject({
    properties: {
      op: { enum: [...PHASE_OPS] },
      issue: { type: "string" },
      summary: { type: "string" },
      verdict: { enum: ["pass", "pending", "fail"] },
      wake_at: { type: "string" },
      waiting_on: { type: "string" },
      look_id: { type: "string" },
      plan_rating: { type: "integer", minimum: 1, maximum: 5 },
      plan_reason: { type: "string" },
      return_to: { type: "integer", minimum: 1 },
      failed_tasks: { type: "array", items: { type: "string" }, minItems: 1 },
      to: { enum: [...LEGION_PHASE_BACKWARD_TARGETS] },
      reason: { type: "string" },
      task: { type: "string" },
      round: { type: "string" },
      defect: { type: "string" },
      head: { type: "string" },
      check: { type: "string" },
    },
    required: ["op"],
  });
  const fields = new Set(
    PhaseOpArguments.options
      .flatMap((option) => Object.keys(option.shape))
      .filter((f) => f !== "op")
  );
  expect(Object.keys(phaseOpParameters(z)).sort()).toEqual([...fields].sort());
});

test("the description sets the host's texts before and after handoff_complete's contract, and ends on the host's Envoy publish tool", () => {
  const before = "planted-before-7d31. ";
  const after = "planted-after-7d31. ";
  const publish = "planted_publish_7d31";
  const bare = legionToolDescription({ envoyPublish: publish });
  const placed = legionToolDescription({ envoyPublish: publish, before, after });
  expect(bare).not.toContain(before);
  expect(bare).not.toContain(after);
  for (const op of ["read_record", "request_backward_move"]) {
    expect(bare).not.toContain(op);
  }
  const at = placed.indexOf(before);
  const later = placed.indexOf(after);
  expect(at, "the description holds no `before`").toBeGreaterThan(-1);
  expect(later, "the description holds no `after` after `before`").toBeGreaterThan(at);
  const without = placed.replace(before, "").replace(after, "");
  expect(without, "without the host's two texts it is not the bare description").toBe(bare);
  const contract = at + before.length;
  const op = placed.indexOf("handoff_complete", at);
  expect(op, "handoff_complete's contract does not follow `before`").toBe(contract);
  const update = placed.indexOf("ready_for_update", contract);
  expect(update, "ready_for_update's part is not after the contract").toBeGreaterThan(contract);
  expect(update, "ready_for_update's part is not before `after`").toBeLessThan(later);
  const updatePart = placed.slice(update, later);
  expect(updatePart).toContain("`round`");
  const tool = placed.lastIndexOf(publish);
  expect(tool, "the Envoy publish tool is not named after `after`").toBeGreaterThan(later);
  expect(placed.slice(tool + publish.length)).toMatch(/^\W*$/);
});

test("each op refuses its arguments whole before any daemon request, naming every problem", async () => {
  const { ops, routes } = runtime();
  const refusals = [
    [{ op: "handoff_complete" }, "handoff_complete requires summary"],
    [{ op: "handoff_complete", summary: "  " }, "handoff_complete requires summary"],
    [
      { op: "handoff_complete", summary: "x", issue: 44 },
      "handoff_complete's issue is an issue key, as LEGION-208 is",
    ],
    [
      { op: "handoff_complete", summary: "x", verdict: "maybe" },
      "handoff_complete's verdict is pass, pending or fail",
    ],
    [
      { op: "handoff_complete", summary: "x", verdict: "pending", wake_at: " " },
      "handoff_complete requires wake_at",
    ],
    ...[" ", 7].map(
      (lookId) =>
        [
          {
            op: "handoff_complete",
            summary: "x",
            verdict: "pass",
            check_opened_at: CHECK_OPENED,
            look_id: lookId,
          },
          "handoff_complete requires look_id",
        ] as const
    ),
    [
      { op: "handoff_complete", summary: "x", verdict: "pending", wake_at: "tomorrow" },
      "handoff_complete's wake_at is an RFC 3339 time, as 2026-11-02T09:00:00Z is",
    ],
    [
      { op: "handoff_complete", summary: "x", verdict: "pending", wake_at: "2026-11-06T10:00Z" },
      "handoff_complete's wake_at is an RFC 3339 time, as 2026-11-02T09:00:00Z is",
    ],
    [
      { op: "handoff_complete", summary: "x", plan_rating: 0, plan_reason: "r" },
      "handoff_complete's plan_rating is a whole number from 1 to 5",
    ],
    [
      { op: "handoff_complete", summary: "x", plan_rating: 6, plan_reason: "r" },
      "handoff_complete's plan_rating is a whole number from 1 to 5",
    ],
    [
      { op: "handoff_complete", summary: "x", plan_rating: 4.5, plan_reason: "r" },
      "handoff_complete's plan_rating is a whole number from 1 to 5",
    ],
    [
      { op: "handoff_complete", summary: "x", plan_rating: "4", plan_reason: "r" },
      "handoff_complete's plan_rating is a whole number from 1 to 5",
    ],
    [
      { op: "handoff_complete", summary: "x", plan_rating: 4, plan_reason: " \t\n" },
      "handoff_complete requires plan_reason",
    ],
    [
      { op: "handoff_complete", summary: "x", plan_rating: 4, plan_reason: 5 },
      "handoff_complete requires plan_reason",
    ],
    [
      { op: "handoff_complete", summary: "x", plan_rating: 4, plan_reason: "é".repeat(2001) },
      "handoff_complete's plan_reason holds at most 2,000 characters",
    ],
    [
      { op: "handoff_complete", summary: "x", plan_rating: 4 },
      "handoff_complete names plan_rating without plan_reason",
    ],
    [
      { op: "handoff_complete", summary: "x", plan_reason: "The plan fit the work." },
      "handoff_complete names plan_reason without plan_rating",
    ],
    ...[0, -1, 1.5, "2"].map(
      (returnTo) =>
        [
          { op: "handoff_complete", summary: "x", verdict: "fail", return_to: returnTo },
          "handoff_complete's return_to is a whole number of 1 or more: the place of a step of your task, 1 for its first",
        ] as const
    ),
    ...[{ verdict: "pass" }, {}].map(
      (verdict) =>
        [
          { op: "handoff_complete", summary: "x", ...verdict, return_to: 1 },
          "handoff_complete names return_to without the verdict fail: only the completion of a step that failed, with the verdict fail, names the step its task returns to; send it again without return_to",
        ] as const
    ),
    [
      { op: "handoff_complete", summary: " ", plan_rating: 4 },
      "handoff_complete requires summary; handoff_complete names plan_rating without plan_reason",
    ],
    [
      { op: "handoff_complete", summary: "x", phase: "plan", other: 1 },
      'handoff_complete does not accept field "phase"; handoff_complete does not accept field "other"',
    ],
    [{ op: "read_record", issue: 44 }, "read_record's issue is an issue key, as LEGION-208 is"],
    [{ op: "request_backward_move", reason: "r" }, "request_backward_move requires to"],
    [{ op: "request_backward_move", to: " ", reason: "r" }, "request_backward_move requires to"],
    [{ op: "request_backward_move", to: 44, reason: "r" }, "request_backward_move requires to"],
    [
      { op: "request_backward_move", to: "implementing", reason: "r", issue: 44 },
      "request_backward_move's issue is an issue key, as LEGION-208 is",
    ],
    [
      { op: "request_backward_move" },
      "request_backward_move requires to; request_backward_move requires reason",
    ],
    [
      { op: "request_backward_move", to: "integrating", reason: "r" },
      `request_backward_move's to is one of ${LEGION_PHASE_BACKWARD_TARGETS.join(", ")}`,
    ],
    [{ op: "set_status" }, "op is one of read_record, handoff_complete, request_backward_move"],
    [{}, "op is one of read_record, handoff_complete, request_backward_move"],
  ] as const;
  for (const [input, message] of refusals) {
    await expect(executePhaseOp(ops, input)).rejects.toThrow(message);
  }
  expect(routes).toEqual([]);
});

test("handoff_complete reads the issue's phase, works out the commit for it, the claim's role and the report it gives, then mints its grant and posts them", async () => {
  const { ops, routes, posted, lookups, claims } = runtime();
  await expect(
    executePhaseOp(ops, {
      op: "handoff_complete",
      summary: "Done.",
      verdict: "pass",
      report: IMPLEMENTED,
    })
  ).resolves.toEqual(daemonFixture("handoff-complete.json"));
  expect(claims).toEqual([implementer.claimToken]);
  expect(lookups).toEqual(["implementing implementer with a report"]);
  expect(routes).toEqual([
    "/legion/v1/issues/LEGION-208/record",
    "/legion/v1/grants",
    "/legion/v1/handoff/complete",
  ]);
  expect(posted.at(-1)).toEqual({
    grantId: "grant-for-one-command",
    summary: "Done.",
    verdict: "pass",
    ...REPORT,
  });
});

test("handoff_complete posts the report it is given, with the head it names as the commit, and reaches nothing but the daemon", async () => {
  const head = "b".repeat(40);
  const report = JSON.stringify({ head, note: "The tests cover the empty case." });
  const tester: ClaimCapability = {
    ...implementer,
    role: "tester",
    claimToken: "legion-legion-legion-208-tester",
  };
  const { ops, routes, posted } = runtime(tester, stateAtPhase("testing"), {
    completionPhases: { [tester.claimToken]: "testing" },
  });
  const env = {
    LEGION_WORKSPACE: "/state/workspaces/acme/widgets/legion-208",
    LEGION_ISSUE: "LEGION-208",
  };
  await executePhaseOp(
    {
      ...ops,
      env,
      handoffReport: (issue, role, given) =>
        findHandoffReport({
          ...issue,
          role,
          env,
          ...(given === undefined ? {} : { report: given }),
          jj: async (args) => {
            throw new Error(`the tester's completion runs no jj: ${args.join(" ")}`);
          },
        }),
    },
    { op: "handoff_complete", summary: "Tested.", verdict: "pass", report }
  );
  expect(routes).toEqual([
    "/legion/v1/issues/LEGION-208/record",
    "/legion/v1/grants",
    "/legion/v1/handoff/complete",
  ]);
  expect(posted.at(-1)).toEqual({
    grantId: "grant-for-one-command",
    summary: "Tested.",
    verdict: "pass",
    commit: head,
    report,
  });
});

test("handoff_complete refuses a report that is not one JSON object, or is longer than a record holds, before any request", async () => {
  const { ops, routes, lookups } = runtime();
  const NOT_AN_OBJECT = "handoff_complete's report is the text of one JSON object";
  for (const [report, message] of [
    ["", NOT_AN_OBJECT],
    ["[1]", NOT_AN_OBJECT],
    ['"text"', NOT_AN_OBJECT],
    ['{"head":', NOT_AN_OBJECT],
    ["{} {}", NOT_AN_OBJECT],
    [7, NOT_AN_OBJECT],
    [{ head: "a".repeat(40) }, NOT_AN_OBJECT],
    [`{"a":"${"é".repeat(131_069)}"}`, "handoff_complete's report holds at most 262,144 bytes"],
  ] as const) {
    await expect(
      executePhaseOp(ops, { op: "handoff_complete", summary: "Done.", report })
    ).rejects.toThrow(message);
  }
  expect(routes).toEqual([]);
  expect(lookups).toEqual([]);
});

test("handoff_complete posts the merged head an implementer stands on once GitHub deleted its branch, from the pull request the issue's record holds", async () => {
  const head = "d".repeat(40);
  const { ops, posted, routes } = runtime(implementer, stateAtPhase("implementing"), {
    completionPhases: { [implementer.claimToken]: "implementing" },
  });
  const pull = {
    repository: "acme/widgets",
    branch: "legion/LEGION-208",
    claim: implementer.claimToken,
    launch: implementer.generation,
    number: 1247,
    head,
  };
  const pulls = [
    { ...pull, branch: "legion/LEGION-209" },
    { ...pull, claim: "another-implementer" },
    { ...pull, launch: implementer.generation - 1 },
  ];
  const reads: string[] = [];
  const fetchWorkflow = (async (url, init) => {
    expect(init?.method).toBe("GET");
    reads.push(new URL(url.toString()).pathname);
    return Response.json({
      issue: implementer.issue,
      pull_requests: [
        {
          repository: pull.repository,
          number: pull.number + 1,
          state: "merged",
          head,
          head_repository: pull.repository,
          original_branch: pull.branch,
        },
      ],
      legacy_merged_pulls: pulls,
    });
  }) as typeof fetch;
  const jj: JjRunner = async (args) => (args[2] === "@-" ? head : "");
  const report = JSON.stringify({ schemaVersion: 1, issue: "LEGION-208", head });
  const env = {
    LEGION_WORKSPACE: "/state/workspaces/acme/widgets/legion-208",
    LEGION_ISSUE: "LEGION-208",
  };
  const legacy: PhaseOpRuntime = {
    ...ops,
    env,
    dispatch: async () =>
      new DispatchClient("http://dispatch.test", bearerCredential("session-token"), fetchWorkflow),
    handoffReport: (issue, role, given) =>
      findHandoffReport({
        ...issue,
        role,
        env,
        jj,
        ...(given === undefined ? {} : { report: given }),
      }),
  };
  const input = { op: "handoff_complete", summary: "Done.", report };
  await expect(executePhaseOp(legacy, input)).rejects.toThrow(
    "jj git push --bookmark legion/LEGION-208"
  );
  expect(posted).toEqual([]);
  pulls.push({ ...pull, head: "" });
  await expect(executePhaseOp(legacy, input)).rejects.toThrow(
    "Dispatch has no verified merge for this launch on legion/LEGION-208"
  );
  expect(posted).toEqual([]);
  pulls[pulls.length - 1] = pull;
  await expect(executePhaseOp(legacy, input)).resolves.toEqual(
    daemonFixture("handoff-complete.json")
  );
  expect(reads).toEqual(
    Array.of(
      `/api/v2/issues/${implementer.issue}/workflow`,
      `/api/v2/issues/${implementer.issue}/workflow`,
      `/api/v2/issues/${implementer.issue}/workflow`
    )
  );
  expect(routes).not.toContain("/legion/v1/state");
  expect(posted.at(-1)).toEqual({
    grantId: "grant-for-one-command",
    summary: "Done.",
    verdict: "",
    commit: head,
    report,
  });
});

test("handoff_complete posts the merged head from task_report.pull_request after the implementer's branch deletion", async () => {
  const head = "d".repeat(40);
  const run = "00000000-0000-4000-8000-000000000181";
  const binding = "00000000-0000-4000-8000-000000000182";
  const report = JSON.stringify({ head });
  const { ops, routes } = runtime();
  const env = { ...ops.env, DISPATCH_STATE_DIR: reportState() };
  const sent: unknown[] = [];
  const receipt = {
    id: "00000000-0000-4000-8000-000000000183",
    issue: implementer.issue,
    run,
    launch: 1,
    session: implementer.sessionID,
    summary: "Done.",
    commit: head,
    body: report,
    status: "accepted",
  };
  const fetchReport = (async (url, init) => {
    expect(init?.method).toBe("PUT");
    expect(new URL(url.toString()).pathname).toBe(
      `/api/v2/issues/${implementer.issue}/runs/${run}/reports`
    );
    sent.push(JSON.parse(String(init?.body)));
    return echoedReport(receipt, init);
  }) as typeof fetch;
  const native: PhaseOpRuntime = {
    ...ops,
    env,
    dispatch: async () =>
      new DispatchClient("http://dispatch.test", bearerCredential("session-token"), fetchReport),
    handoffReport: (issue, role, given) =>
      findHandoffReport({
        ...issue,
        role,
        env,
        jj: async (args) => (args[2] === "@-" ? head : ""),
        ...(given === undefined ? {} : { report: given }),
      }),
  };
  const task = {
    run,
    launch: 1,
    binding_id: binding,
    phase: "implementing",
    report_write_route: "reports",
  };
  const completion = { op: "handoff_complete", summary: "Done.", report };
  await expect(
    executePhaseOp(native, {
      ...completion,
      task_report: { ...task, pull_request: { state: "merged", head: "a".repeat(40) } },
    })
  ).rejects.toThrow("the pull request on legion/LEGION-208 merged at");
  expect(sent).toEqual([]);
  await expect(
    executePhaseOp(native, {
      ...completion,
      task_report: { ...task, pull_request: { state: "merged", head } },
    })
  ).resolves.toEqual(receipt);
  expect(sent).toEqual([
    { launch: 1, binding_id: binding, summary: "Done.", commit: head, body: report },
  ]);
  expect(routes).toEqual([]);
});

test("the retro's completion sends plan_rating and plan_reason as planRating and planReason", async () => {
  const { ops, routes, posted, lookups } = runtime(implementer, stateAtPhase("retro"), {
    report: RETRO_REPORT,
    completionPhases: { [implementer.claimToken]: "retro" },
    retroReports: { [implementer.claimToken]: false },
  });
  const reason = "The tester found the bug the plan had left out.";
  await expect(
    executePhaseOp(ops, {
      op: "handoff_complete",
      summary: "Retro done.",
      plan_rating: 4,
      plan_reason: reason,
    })
  ).resolves.toEqual(daemonFixture("handoff-complete.json"));
  expect(lookups).toEqual(["retro implementer of retro"]);
  expect(routes).toEqual([
    "/legion/v1/issues/LEGION-208/record",
    "/legion/v1/grants",
    "/legion/v1/handoff/complete",
  ]);
  expect(posted.at(-1)).toEqual({
    grantId: "grant-for-one-command",
    summary: "Retro done.",
    verdict: "",
    ...RETRO_REPORT,
    planRating: 4,
    planReason: reason,
  });
  for (const [rating, sent] of [
    [1, "😀".repeat(2000)],
    [5, "The plan fit the work."],
  ] as const) {
    await executePhaseOp(ops, {
      op: "handoff_complete",
      summary: "Retro done.",
      plan_rating: rating,
      plan_reason: sent,
    });
    expect(posted.at(-1)).toMatchObject({ planRating: rating, planReason: sent });
  }
});

test("a rating is sent on a completion at any phase: the retro beside the merge's at merging, with no commit, and one at implementing, which the daemon takes", async () => {
  const besideMerge = runtime(implementer, stateAtPhase("merging"), {
    report: RETRO_REPORT,
    retroReports: { [implementer.claimToken]: true },
  });
  const besideReason = "The reviewer's two rounds were the test step the plan had left out.";
  await expect(
    executePhaseOp(besideMerge.ops, {
      op: "handoff_complete",
      summary: "Retro done.",
      plan_rating: 2,
      plan_reason: besideReason,
    })
  ).resolves.toEqual(daemonFixture("handoff-complete.json"));
  expect(besideMerge.lookups).toEqual([]);
  expect(besideMerge.posted.at(-1)).toEqual({
    grantId: "grant-for-one-command",
    summary: "Retro done.",
    verdict: "",
    planRating: 2,
    planReason: besideReason,
  });

  const early = runtime(implementer, stateAtPhase("implementing"), {
    completionPhases: { [implementer.claimToken]: "implementing" },
    retroReports: { [implementer.claimToken]: false },
  });
  const earlyReason = "The plan named every file this round changed.";
  await expect(
    executePhaseOp(early.ops, {
      op: "handoff_complete",
      summary: "Implemented.",
      plan_rating: 3,
      plan_reason: earlyReason,
    })
  ).resolves.toEqual(daemonFixture("handoff-complete.json"));
  expect(early.posted.at(-1)).toEqual({
    grantId: "grant-for-one-command",
    summary: "Implemented.",
    verdict: "",
    ...REPORT,
    planRating: 3,
    planReason: earlyReason,
  });
});

test("the tool takes exactly the ratings the daemon takes, and sends a refused one nowhere", async () => {
  const { cases } = PlanRatingCases.parse(daemonFixture("plan-rating-cases.json"));
  const parted: string[] = [];
  for (const c of cases) {
    const { ops, routes, posted } = runtime(implementer, stateAtPhase("retro"), {
      report: RETRO_REPORT,
    });
    const rating = {
      ...(c.planRating === undefined ? {} : { plan_rating: c.planRating }),
      ...(c.planReason === undefined ? {} : { plan_reason: c.planReason }),
    };
    const refusal = await executePhaseOp(ops, {
      op: "handoff_complete",
      summary: "Retro done.",
      ...rating,
    }).then(
      () => undefined,
      (error: unknown) => (error instanceof Error ? error.message : String(error))
    );
    const told = `${c.name}: the daemon answers ${c.verdict}, the tool`;
    if (refusal === undefined) {
      const sent = posted.at(-1);
      const want = {
        grantId: "grant-for-one-command",
        summary: "Retro done.",
        verdict: "",
        ...RETRO_REPORT,
        planRating: c.planRating,
        planReason: c.planReason,
      };
      if (c.verdict !== "accepted") parted.push(`${told} took it`);
      else if (!Bun.deepEquals(sent, want)) parted.push(`${told} sent ${JSON.stringify(sent)}`);
    } else if (c.verdict === "accepted") parted.push(`${told} refused it: ${refusal}`);
    else if (routes.length > 0 || !/plan_rating|plan_reason/.test(refusal)) {
      parted.push(`${told} refused it after ${routes.join(", ") || "no request"}: ${refusal}`);
    }
  }
  expect(parted).toEqual([]);
});

test("a tester's fail sends return_to as returnTo", async () => {
  const tester = { ...implementer, role: "tester" as const };
  const { ops, routes, posted, lookups } = runtime(tester, stateAtPhase("testing"));
  await expect(
    executePhaseOp(ops, {
      op: "handoff_complete",
      summary: "The proof is thin.",
      verdict: "fail",
      return_to: 1,
    })
  ).resolves.toEqual(daemonFixture("handoff-complete.json"));
  expect(lookups).toEqual(["testing tester"]);
  expect(routes).toEqual([
    "/legion/v1/issues/LEGION-208/record",
    "/legion/v1/grants",
    "/legion/v1/handoff/complete",
  ]);
  expect(posted.at(-1)).toEqual({
    grantId: "grant-for-one-command",
    summary: "The proof is thin.",
    verdict: "fail",
    ...REPORT,
    returnTo: 1,
  });
  await executePhaseOp(ops, { op: "handoff_complete", summary: "Red.", verdict: "fail" });
  expect(posted.at(-1)).not.toHaveProperty("returnTo");
});

const checker: ClaimCapability = {
  ...implementer,
  role: "checker",
  claimToken: "legion-legion-legion-208-checker",
};

test("a plan role's completion sends its verdict and the commit it stands on, and no report", async () => {
  const standing = "c".repeat(40);
  const { ops, routes, posted } = runtime(checker, stateAtPhase("step"), {
    completionPhases: { [checker.claimToken]: "step" },
  });
  const pane: PhaseOpRuntime = {
    ...ops,
    handoffReport: (issue, role, given) =>
      findHandoffReport({
        ...issue,
        role,
        env: { LEGION_WORKSPACE: "/workspace", LEGION_ISSUE: "LEGION-208" },
        jj: async () => standing,
        ...(given === undefined ? {} : { report: given }),
      }),
  };
  await expect(
    executePhaseOp(pane, { op: "handoff_complete", summary: "Checked.", verdict: "pass" })
  ).resolves.toEqual(daemonFixture("handoff-complete.json"));
  expect(routes).toEqual([
    "/legion/v1/issues/LEGION-208/record",
    "/legion/v1/grants",
    "/legion/v1/handoff/complete",
  ]);
  expect(posted.at(-1)).toEqual({
    grantId: "grant-for-one-command",
    summary: "Checked.",
    verdict: "pass",
    commit: standing,
  });
});

test("a custom check without a pull request can report the input head without its task copy", async () => {
  const head = "a".repeat(40);
  const report = JSON.stringify({ head, summary: "Checked the recorded input." });
  for (const mode of [
    "no pull request",
    "pull request arrived during the check",
    "prepared copy",
  ]) {
    const prepared = mode === "prepared copy";
    const { ops, posted } = runtime(
      checker,
      stateAtPhase("step", {
        tasks: [
          {
            id: "b",
            state: "running",
            phase: "step",
            role: "checker",
            claim: checker.claimToken,
            branch: "legion/LEGION-208.b",
            ...(mode === "no pull request"
              ? {}
              : { pullRequest: { repo: "acme/widgets", number: 7 } }),
          },
        ],
      }),
      { completionPhases: { [checker.claimToken]: "step" } }
    );
    const standing = "b".repeat(40);
    const pane: PhaseOpRuntime = {
      ...ops,
      handoffReport: (issue, role, given) =>
        findHandoffReport({
          ...issue,
          role,
          env: ops.env ?? {},
          jj: async () => {
            if (!prepared) throw new Error("the read-only task copy was not created");
            return standing;
          },
          ...(given === undefined ? {} : { report: given }),
        }),
    };
    await expect(
      executePhaseOp(pane, {
        op: "handoff_complete",
        summary: "Checked.",
        verdict: "pass",
        ...(prepared ? {} : { report }),
      })
    ).resolves.toEqual(daemonFixture("handoff-complete.json"));
    expect(posted.at(-1)).toEqual({
      grantId: "grant-for-one-command",
      summary: "Checked.",
      verdict: "pass",
      commit: prepared ? standing : head,
    });
  }
});

test("request_backward_move sends return_to as returnTo", async () => {
  const { ops, routes, posted } = runtime(checker, stateAtPhase("step"));
  await expect(
    executePhaseOp(ops, {
      op: "request_backward_move",
      to: "step",
      reason: "The check needs the earlier checker's report again.",
      return_to: 2,
    })
  ).resolves.toEqual({});
  expect(routes).toEqual(["/legion/v1/grants", "/legion/v1/phase/backward"]);
  expect(posted.at(-1)).toEqual({
    grantId: "grant-for-one-command",
    to: "step",
    reason: "The check needs the earlier checker's report again.",
    returnTo: 2,
  });
  await executePhaseOp(ops, { op: "request_backward_move", to: "implementing", reason: "Red." });
  expect(posted.at(-1)).not.toHaveProperty("returnTo");
  await expect(
    executePhaseOp(ops, { op: "request_backward_move", to: "step", reason: "r", return_to: 0 })
  ).rejects.toThrow(
    "request_backward_move's return_to is a whole number of 1 or more: the place of a step of your task, 1 for its first"
  );
});

test("request_backward_move reports an older daemon's refusal of step and return_to", async () => {
  const posted: Record<string, unknown>[] = [];
  const older = (async (input, init) => {
    const route = new URL(input.toString()).pathname;
    if (route === "/legion/v1/grants") return Response.json(daemonFixture("grant.json"));
    const body = JSON.parse(String(init?.body)) as Record<string, unknown>;
    posted.push(body);
    if ("returnTo" in body) {
      return Response.json(
        { error: 'invalid request body: json: unknown field "returnTo"' },
        { status: 400 }
      );
    }
    if (body.to === "step") {
      return Response.json({ code: "INVALID_PHASE", error: "to is not a phase" }, { status: 400 });
    }
    return Response.json({});
  }) as typeof fetch;
  const ops: PhaseOpRuntime = {
    ...runtime(implementer, stateAtPhase("testing")).ops,
    daemon: createLegionDaemonClient("http://daemon.test", {
      pluginContract: CONTRACT,
      fetch: older,
    }),
  };
  await expect(
    executePhaseOp(ops, { op: "request_backward_move", to: "step", reason: "Red." })
  ).rejects.toThrow(
    "POST /legion/v1/phase/backward failed with 400 INVALID_PHASE: to is not a phase"
  );
  await expect(
    executePhaseOp(ops, {
      op: "request_backward_move",
      to: "implementing",
      reason: "Red.",
      return_to: 1,
    })
  ).rejects.toThrow(
    'POST /legion/v1/phase/backward failed with 400: invalid request body: json: unknown field "returnTo"'
  );
  expect(posted.map(({ to, returnTo }) => ({ to, returnTo }))).toEqual([
    { to: "step", returnTo: undefined },
    { to: "implementing", returnTo: 1 },
  ]);
});

test("request_backward_move sends the task it names as task", async () => {
  const architect = runtime({ ...implementer, role: "architect" });
  await expect(
    executePhaseOp(architect.ops, {
      op: "request_backward_move",
      issue: "LEGION-208",
      to: "implementing",
      reason: "Task b's change misses its spec.",
      task: "b",
    })
  ).resolves.toEqual({});
  expect(architect.routes).toEqual(["/legion/v1/grants", "/legion/v1/phase/backward"]);
  expect(architect.posted.at(-1)).toEqual({
    grantId: "grant-for-one-command",
    to: "implementing",
    reason: "Task b's change misses its spec.",
    issue: "LEGION-208",
    task: "b",
  });
  const worker = runtime();
  await executePhaseOp(worker.ops, {
    op: "request_backward_move",
    to: "implementing",
    reason: "Red.",
    task: " a ",
  });
  expect(worker.posted.at(-1)).toEqual({
    grantId: "grant-for-one-command",
    to: "implementing",
    reason: "Red.",
    task: "a",
  });
  await executePhaseOp(worker.ops, {
    op: "request_backward_move",
    to: "implementing",
    reason: "Red.",
  });
  expect(worker.posted.at(-1)).not.toHaveProperty("task");
  const sent = worker.routes.length;
  for (const task of [" ", 7]) {
    await expect(
      executePhaseOp(worker.ops, {
        op: "request_backward_move",
        to: "implementing",
        reason: "r",
        task,
      })
    ).rejects.toThrow(
      "request_backward_move's task must be the non-blank id of a task of the issue's plan"
    );
  }
  expect(worker.routes).toHaveLength(sent);
});

test("read_record with no issue answers the claim's own record; handoff_complete takes its own issue and refuses another", async () => {
  const { ops, routes, posted } = runtime();
  const state = daemonFixture("state.json") as { issues: Record<string, unknown> };
  await expect(executePhaseOp(ops, { op: "read_record" })).resolves.toEqual({
    record: state.issues["LEGION-208"],
  });
  await expect(executePhaseOp(ops, { op: "read_record", issue: " " })).resolves.toEqual({
    record: state.issues["LEGION-208"],
  });
  for (const issue of ["LEGION-209", " LEGION-209\n"]) {
    await expect(executePhaseOp(ops, { op: "read_record", issue })).resolves.toEqual({
      record: state.issues["LEGION-209"],
    });
  }
  await expect(
    executePhaseOp(ops, { op: "handoff_complete", summary: "Done.", issue: "LEGION-209" })
  ).rejects.toThrow(
    new Error(
      "handoff_complete reports this session's own issue LEGION-208; leave issue out, or name LEGION-208, not LEGION-209"
    )
  );
  expect(routes).toEqual([
    "/legion/v1/issues/LEGION-208/record",
    "/legion/v1/issues/LEGION-208/record",
    "/legion/v1/issues/LEGION-209/record",
    "/legion/v1/issues/LEGION-209/record",
  ]);
  expect(posted).toEqual([]);
  await expect(
    executePhaseOp(ops, { op: "handoff_complete", summary: "Done.", verdict: "pass" })
  ).resolves.toEqual(daemonFixture("handoff-complete.json"));
  const unnamed = posted.at(-1);
  expect(unnamed).toMatchObject({ summary: "Done.", verdict: "pass" });
  for (const issue of ["LEGION-208", " LEGION-208 "]) {
    await expect(
      executePhaseOp(ops, { op: "handoff_complete", summary: "Done.", verdict: "pass", issue })
    ).resolves.toEqual(daemonFixture("handoff-complete.json"));
    expect(posted.at(-1)).toEqual(unnamed);
  }
});

function stateWithKeysNoSchemaNames(): Record<string, unknown> {
  const state = daemonFixture("state.json");
  const issues = state.issues as Record<string, Record<string, unknown>>;
  const issue = issues["LEGION-208"];
  const workers = issue.workers as Record<string, Record<string, unknown>>;
  const worker = workers.implementer;
  const claim = worker.claim as Record<string, unknown>;
  return {
    ...state,
    workerAdmission: { queue: ["LEGION-211"] },
    issues: {
      ...issues,
      "LEGION-208": {
        ...issue,
        escalation: { reason: "a field this build's contract has no name for" },
        workers: {
          ...workers,
          implementer: {
            ...worker,
            claim: {
              ...claim,
              lease: { holder: "daemon" },
              locator: { ...(claim.locator as Record<string, unknown>), zone: "us-east-1a" },
            },
          },
        },
      },
    },
  };
}

test("a record carrying keys no schema names at three depths is read, and read_record and handoff_complete hand none of them on", async () => {
  const golden = daemonFixture("state.json") as { issues: Record<string, unknown> };
  const { ops, routes } = runtime(implementer, stateWithKeysNoSchemaNames());

  expect(await executePhaseOp(ops, { op: "read_record", issue: "LEGION-208" })).toEqual({
    record: golden.issues["LEGION-208"],
  });
  expect(
    await executePhaseOp(ops, { op: "handoff_complete", summary: "Done.", verdict: "pass" })
  ).toEqual(daemonFixture("handoff-complete.json"));
  expect(routes).toEqual([
    "/legion/v1/issues/LEGION-208/record",
    "/legion/v1/issues/LEGION-208/record",
    "/legion/v1/grants",
    "/legion/v1/handoff/complete",
  ]);
});

const ROOT_REFUSAL =
  "handoff_complete is not available to a root architect session but for the retro it does as the owner of a task that merges with no implementation step: its completion of the phase retro, where the daemon's record names that phase for this claim, or its report of a retro the record says this claim serves, sent with no check_opened_at";

test("a root architect's completion whose record says its claim serves no retro is refused, rated or not, with nothing minted", async () => {
  for (const served of [false, undefined]) {
    for (const input of [
      { op: "handoff_complete", summary: "Done." },
      { op: "handoff_complete", summary: "Done.", verdict: "pass" },
      {
        op: "handoff_complete",
        summary: "Retro done.",
        plan_rating: 4,
        plan_reason: "The plan fit the work.",
      },
    ]) {
      const root = runtime({ ...implementer, role: "architect" }, stateAtPhase("merging"), {
        completionPhases: { [implementer.claimToken]: "merging" },
        retroReports: served === undefined ? {} : { [implementer.claimToken]: served },
      });
      await expect(executePhaseOp(root.ops, input), `${served}`).rejects.toThrow(
        new Error(ROOT_REFUSAL)
      );
      expect(root.routes, `${served}`).toEqual(["/legion/v1/issues/LEGION-208/record"]);
      expect(root.claims, `${served}`).toEqual([implementer.claimToken]);
    }
  }
  const check = runtime({ ...implementer, role: "architect" }, stateAtPhase("done"), {
    retroReports: { [implementer.claimToken]: true },
  });
  await expect(
    executePhaseOp(check.ops, {
      op: "handoff_complete",
      summary: "Looked.",
      verdict: "pass",
      check_opened_at: CHECK_OPENED,
      look_id: LOOK_ID,
    })
  ).rejects.toThrow(new Error(ROOT_REFUSAL));
  expect(check.routes).toEqual([]);
});

test.each([
  ["unrated", {}],
  ["rated", { plan_rating: 4, plan_reason: "The plan fit the work." }],
] as const)(
  "a root architect's %s completion of the phase retro, whose record names that phase and no retro it serves, takes the step path",
  async (_, rating) => {
    const { ops, routes, posted, lookups } = runtime(
      { ...implementer, role: "architect" },
      stateAtPhase("retro"),
      {
        report: RETRO_REPORT,
        completionPhases: { [implementer.claimToken]: "retro" },
        retroReports: { [implementer.claimToken]: false },
      }
    );
    await expect(
      executePhaseOp(ops, { op: "handoff_complete", summary: "Retro done.", ...rating })
    ).resolves.toEqual(daemonFixture("handoff-complete.json"));
    expect(lookups).toEqual(["retro architect of retro"]);
    expect(routes).toEqual([
      "/legion/v1/issues/LEGION-208/record",
      "/legion/v1/grants",
      "/legion/v1/handoff/complete",
    ]);
    expect(posted.at(-1)).toEqual({
      grantId: "grant-for-one-command",
      summary: "Retro done.",
      verdict: "",
      ...RETRO_REPORT,
      ...("plan_rating" in rating
        ? { planRating: rating.plan_rating, planReason: rating.plan_reason }
        : {}),
    });
  },
  210_000
);

test("a root architect's handoff_complete with a field problem is refused for that field before any request", async () => {
  const root = runtime({ ...implementer, role: "architect" });
  for (const [input, message] of [
    [{ op: "handoff_complete" }, "handoff_complete requires summary"],
    [{ op: "handoff_complete", summary: "x", plan_rating: 4 }, "plan_rating without plan_reason"],
    [
      { op: "handoff_complete", phase: "plan" },
      /^handoff_complete does not accept field "phase"; it takes /,
    ],
  ] as const) {
    await expect(executePhaseOp(root.ops, input)).rejects.toThrow(message);
  }
  expect(root.routes).toEqual([]);
});

test("a root architect's retro report with no plan rating, whose record says its claim serves that retro, is posted with no commit", async () => {
  const { ops, routes, posted, lookups } = runtime(
    { ...implementer, role: "architect" },
    stateAtPhase("merging"),
    {
      report: RETRO_REPORT,
      completionPhases: { [implementer.claimToken]: "merging" },
      retroReports: { [implementer.claimToken]: true },
    }
  );
  await expect(
    executePhaseOp(ops, { op: "handoff_complete", summary: "Retro done." })
  ).resolves.toEqual(daemonFixture("handoff-complete.json"));
  expect(lookups).toEqual([]);
  expect(routes).toEqual([
    "/legion/v1/issues/LEGION-208/record",
    "/legion/v1/grants",
    "/legion/v1/handoff/complete",
  ]);
  expect(posted.at(-1)).toEqual({
    grantId: "grant-for-one-command",
    summary: "Retro done.",
    verdict: "",
  });
});

test("a root architect's rated retro report, whose record says its claim serves that retro, is posted with its rating and no commit", async () => {
  const { ops, routes, posted, lookups } = runtime(
    { ...implementer, role: "architect" },
    stateAtPhase("merging"),
    {
      report: RETRO_REPORT,
      completionPhases: { [implementer.claimToken]: "merging" },
      retroReports: { [implementer.claimToken]: true },
    }
  );
  const reason = "The plan fit the work.";
  await expect(
    executePhaseOp(ops, {
      op: "handoff_complete",
      summary: "Retro done.",
      plan_rating: 4,
      plan_reason: reason,
    })
  ).resolves.toEqual(daemonFixture("handoff-complete.json"));
  expect(lookups).toEqual([]);
  expect(routes).toEqual([
    "/legion/v1/issues/LEGION-208/record",
    "/legion/v1/grants",
    "/legion/v1/handoff/complete",
  ]);
  expect(posted.at(-1)).toEqual({
    grantId: "grant-for-one-command",
    summary: "Retro done.",
    verdict: "",
    planRating: 4,
    planReason: reason,
  });
});

test("a field an op does not take is refused naming the fields the op takes", async () => {
  const { ops, routes } = runtime();
  const refusals = [
    [
      { op: "ready_for_update", round: "r1", issue: "LEGION-208" },
      'ready_for_update does not accept field "issue"; it takes round',
    ],
    [
      { op: "read_record", issue: "LEGION-208", reason: "why" },
      'read_record does not accept field "reason"; it takes issue',
    ],
  ] as const;
  for (const [input, message] of refusals) {
    await expect(executePhaseOp(ops, input)).rejects.toThrow(new Error(message));
  }
  await expect(
    executePhaseOp(ops, { op: "handoff_complete", summary: "x", phase: "plan", other: 1 })
  ).rejects.toThrow(
    /^handoff_complete does not accept field "phase"; handoff_complete does not accept field "other"; it takes [^;]*\btask_report\b/
  );
  expect(routes).toEqual([]);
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

const checkRecord = (fields: Record<string, unknown> = {}) => ({
  check: { ...openCheck, ...fields },
});

const NEXT_LOOK = "2026-09-29T09:00:00Z";

function closedRuntime(
  claim: ClaimCapability,
  record: Record<string, unknown>,
  refusal?: DaemonRefusal
) {
  const posted: Record<string, unknown>[] = [];
  const stub = (async (input, init) => {
    const route = new URL(input.toString()).pathname;
    if (route === "/legion/v1/issues/LEGION-208/record") {
      const { issues } = stateAtPhase("done", record) as { issues: Record<string, object> };
      return Response.json(issues["LEGION-208"]);
    }
    if (typeof init?.body === "string") posted.push(JSON.parse(init.body));
    if (route === "/legion/v1/grants") return Response.json(daemonFixture("grant.json"));
    if (route === "/legion/v1/handoff/complete" && refusal !== undefined) {
      return Response.json(
        { code: refusal.code, error: refusal.error },
        { status: refusal.status }
      );
    }
    return Response.json({});
  }) as typeof fetch;
  const ops: PhaseOpRuntime = {
    daemon: createLegionDaemonClient("http://daemon.test", {
      pluginContract: CONTRACT,
      fetch: stub,
    }),
    claim,
    build: BUILD,
    handoffReport: async (issue, role) => {
      throw new Error(`no handoff report expected for the ${role} at ${issue.phase}`);
    },
    branchHead: async () => {
      throw new Error("no branch-head lookup expected");
    },
  };
  return { ops, posted };
}

test("a report on the production check the claim's own role works carries a verdict and no commit, and a pending its next look", async () => {
  const { ops, posted } = closedRuntime(implementer, checkRecord());
  for (const verdict of ["pending", "pass", "fail"]) {
    const wake = verdict === "pending" ? { wake_at: NEXT_LOOK } : {};
    await expect(
      executePhaseOp(ops, {
        op: "handoff_complete",
        summary: `Look 2: ${verdict}.`,
        verdict,
        check_opened_at: CHECK_OPENED,
        look_id: LOOK_ID,
        ...wake,
      })
    ).resolves.toEqual({});
    expect(posted.at(-1)).toEqual({
      grantId: "grant-for-one-command",
      summary: `Look 2: ${verdict}.`,
      verdict,
      checkOpenedAt: CHECK_OPENED,
      lookId: LOOK_ID,
      ...(verdict === "pending" ? { wakeAt: NEXT_LOOK } : {}),
    });
  }
  expect(posted).toHaveLength(6);
});

test("a tester's pending report on its closed issue's check reaches the daemon, carrying the wake it named", async () => {
  const { ops, posted } = closedRuntime(
    { ...implementer, role: "tester" },
    checkRecord({ role: "tester" })
  );
  const summary = "Look 2: production does not carry the merge yet.";
  await expect(
    executePhaseOp(ops, {
      op: "handoff_complete",
      summary,
      verdict: "pending",
      wake_at: NEXT_LOOK,
      check_opened_at: CHECK_OPENED,
      look_id: LOOK_ID,
    })
  ).resolves.toEqual({});
  expect(posted).toEqual([
    { sessionId: "ses_implementer", secret: "U2VjcmV0", tree: "LEGION-208", issue: "LEGION-208" },
    {
      grantId: "grant-for-one-command",
      summary,
      verdict: "pending",
      wakeAt: NEXT_LOOK,
      checkOpenedAt: CHECK_OPENED,
      lookId: LOOK_ID,
    },
  ]);
});

test("a named check absent from the record is still posted for the daemon's CHECK_NOT_OPEN", async () => {
  const { ops, posted } = closedRuntime(
    { ...implementer, role: "tester" },
    {},
    {
      status: 409,
      code: "CHECK_NOT_OPEN",
      error: "the named check is not open",
    }
  );
  await expect(
    executePhaseOp(ops, {
      op: "handoff_complete",
      summary: "Looked.",
      verdict: "pass",
      check_opened_at: CHECK_OPENED,
    })
  ).rejects.toThrow("409 CHECK_NOT_OPEN: the named check is not open");
  expect(posted.at(-1)).toEqual({
    grantId: "grant-for-one-command",
    summary: "Looked.",
    verdict: "pass",
    checkOpenedAt: CHECK_OPENED,
  });
});

test("a rating on a production check's report is sent as given", async () => {
  const { ops, posted } = closedRuntime(implementer, checkRecord());
  await expect(
    executePhaseOp(ops, {
      op: "handoff_complete",
      summary: "Look 2: pass.",
      verdict: "pass",
      check_opened_at: CHECK_OPENED,
      look_id: LOOK_ID,
      plan_rating: 4,
      plan_reason: "The plan fit the work.",
    })
  ).resolves.toEqual({});
  expect(posted.at(-1)).toEqual({
    grantId: "grant-for-one-command",
    summary: "Look 2: pass.",
    verdict: "pass",
    checkOpenedAt: CHECK_OPENED,
    lookId: LOOK_ID,
    planRating: 4,
    planReason: "The plan fit the work.",
  });
});

test("a named report reaches the daemon for its role refusal, without a record read", async () => {
  const { ops, posted } = closedRuntime({ ...implementer, role: "tester" }, checkRecord(), {
    status: 409,
    code: "CHECK_ROLE_MISMATCH",
    error: "only the check's role reports it",
  });
  await expect(
    executePhaseOp(ops, {
      op: "handoff_complete",
      summary: "Looked.",
      verdict: "pass",
      check_opened_at: CHECK_OPENED,
    })
  ).rejects.toThrow("409 CHECK_ROLE_MISMATCH");
  expect(posted).toHaveLength(2);
});

test("a check report's state-independent wrong shapes are refused before any call", async () => {
  const check = closedRuntime(implementer, checkRecord());
  for (const [input, message] of [
    [{ op: "handoff_complete", summary: "Looked." }, "names a verdict"],
    [
      { op: "handoff_complete", summary: "Looked.", verdict: "pass", wake_at: NEXT_LOOK },
      "no look follows a pass or fail",
    ],
    [
      { op: "handoff_complete", summary: "Looked.", verdict: "pending", wake_at: "tomorrow" },
      "wake_at is an RFC 3339 time",
    ],
    [
      { op: "handoff_complete", summary: "Looked.", verdict: "fail", return_to: 1 },
      "return_to names the step",
    ],
  ] as const) {
    await expect(
      executePhaseOp(check.ops, { ...input, check_opened_at: CHECK_OPENED })
    ).rejects.toThrow(message);
  }
  expect(check.posted).toEqual([]);
});

test("the daemon, not the record's last-look flag, decides whether a pending needs a wake", async () => {
  const { ops, posted } = closedRuntime(implementer, checkRecord(), {
    status: 400,
    code: "CHECK_WAKE_REQUIRED",
    error: "the next look needs wakeAt",
  });
  await expect(
    executePhaseOp(ops, {
      op: "handoff_complete",
      summary: "Looked.",
      verdict: "pending",
      check_opened_at: CHECK_OPENED,
      look_id: LOOK_ID,
    })
  ).rejects.toThrow("400 CHECK_WAKE_REQUIRED");
  expect(posted.at(-1)).toMatchObject({
    verdict: "pending",
    checkOpenedAt: CHECK_OPENED,
    lookId: LOOK_ID,
  });
});

test("a retro report on a done issue with an open check posts the rating and no verdict", async () => {
  const reason = "The plan named the tests the change needed.";
  for (const role of ["implementer", "tester"]) {
    const { ops, posted } = closedRuntime(implementer, {
      ...checkRecord({ role }),
      completionRetroReport: true,
    });
    await expect(
      executePhaseOp(ops, {
        op: "handoff_complete",
        summary: "Retro after the close done.",
        plan_rating: 4,
        plan_reason: reason,
      })
    ).resolves.toEqual({});
    expect(posted.at(-1)).toEqual({
      grantId: "grant-for-one-command",
      summary: "Retro after the close done.",
      verdict: "",
      planRating: 4,
      planReason: reason,
    });
  }
});

test("an unrated retro report on a done issue, whose record names no completionPhase, is posted with no verdict and no commit", async () => {
  for (const role of ["implementer", "tester"]) {
    const { ops, posted } = closedRuntime(implementer, {
      ...checkRecord({ role }),
      completionRetroReport: true,
    });
    await expect(
      executePhaseOp(ops, { op: "handoff_complete", summary: "Retro after the close done." })
    ).resolves.toEqual({});
    expect(posted.at(-1), role).toEqual({
      grantId: "grant-for-one-command",
      summary: "Retro after the close done.",
      verdict: "",
    });
  }
});

test("the report of a retro beside the merge posts the rating with no commit and no handoff lookup, in merging and on a done issue", async () => {
  const reason = "The plan named the tests the change needed.";
  for (const at of ["merging", "done"]) {
    const { ops, lookups, posted } = runtime(implementer, stateAtPhase(at), {
      report: RETRO_REPORT,
      completionPhases: { [implementer.claimToken]: "retro" },
      retroReports: { [implementer.claimToken]: true },
    });
    await expect(
      executePhaseOp(ops, {
        op: "handoff_complete",
        summary: "Retro beside the merge done.",
        plan_rating: 4,
        plan_reason: reason,
      })
    ).resolves.toEqual(daemonFixture("handoff-complete.json"));
    expect(posted.at(-1), at).not.toHaveProperty("commit");
    expect(posted.at(-1), at).toEqual({
      grantId: "grant-for-one-command",
      summary: "Retro beside the merge done.",
      verdict: "",
      planRating: 4,
      planReason: reason,
    });
    expect(lookups, at).toEqual([]);
  }

  const merger = runtime({ ...implementer, role: "merger" }, stateAtPhase("merging"), {
    report: { commit: "d".repeat(40) },
    completionPhases: { [implementer.claimToken]: "merging" },
    retroReports: { [implementer.claimToken]: false },
  });
  await executePhaseOp(merger.ops, {
    op: "handoff_complete",
    summary: "Merged.",
    plan_rating: 4,
    plan_reason: reason,
  });
  expect(merger.lookups).toEqual(["merging merger of merging"]);
  expect(merger.posted.at(-1)).toMatchObject({ commit: "d".repeat(40), planRating: 4 });
});

test("the report of a retro beside the merge posts no handoff and no commit while its issue is held from merging", async () => {
  const reason = "The plan named the tests the change needed.";
  const { ops, lookups, posted } = runtime(
    implementer,
    stateAtPhase("held", { heldFrom: "merging", holdReason: "escalated" }),
    {
      completionPhases: { [implementer.claimToken]: "retro" },
      retroReports: { [implementer.claimToken]: true },
    }
  );
  await expect(
    executePhaseOp(ops, {
      op: "handoff_complete",
      summary: "Retro beside the merge done.",
      plan_rating: 4,
      plan_reason: reason,
    })
  ).resolves.toEqual(daemonFixture("handoff-complete.json"));
  expect(lookups).toEqual([]);
  expect(posted.at(-1)).toEqual({
    grantId: "grant-for-one-command",
    summary: "Retro beside the merge done.",
    verdict: "",
    planRating: 4,
    planReason: reason,
  });
});

test("the report of a retro beside the merge posts no handoff and no commit while its issue stands in verifying, and the merger's rated completion there takes a step's path", async () => {
  const reason = "The plan named the tests the change needed.";
  const { ops, lookups, posted } = runtime(implementer, stateAtPhase("verifying"), {
    report: REPORT,
    completionPhases: { [implementer.claimToken]: "retro" },
    retroReports: { [implementer.claimToken]: true },
  });
  await expect(
    executePhaseOp(ops, {
      op: "handoff_complete",
      summary: "Retro beside the merge done.",
      plan_rating: 4,
      plan_reason: reason,
    })
  ).resolves.toEqual(daemonFixture("handoff-complete.json"));
  expect(lookups).toEqual([]);
  expect(posted.at(-1)).toEqual({
    grantId: "grant-for-one-command",
    summary: "Retro beside the merge done.",
    verdict: "",
    planRating: 4,
    planReason: reason,
  });

  const merger = runtime({ ...implementer, role: "merger" }, stateAtPhase("verifying"), {
    report: { commit: "d".repeat(40) },
    completionPhases: { [implementer.claimToken]: "merging" },
    retroReports: { [implementer.claimToken]: false },
  });
  await executePhaseOp(merger.ops, {
    op: "handoff_complete",
    summary: "Merged.",
    plan_rating: 4,
    plan_reason: reason,
  });
  expect(merger.lookups).toEqual(["verifying merger of merging"]);
  expect(merger.posted.at(-1)).toMatchObject({ commit: "d".repeat(40), planRating: 4 });
});

test("the report of a retro beside the merge is no route for a parent held for its children, which takes a step's path from either hold", async () => {
  const reason = "The plan named the tests the change needed.";
  const sent = [];
  for (const heldFrom of ["merging", "retro"] as const) {
    const { ops, lookups, posted } = runtime(
      implementer,
      stateAtPhase("held", { heldFrom, holdReason: "children" }),
      {
        completionPhases: { [implementer.claimToken]: "implementing" },
        retroReports: { [implementer.claimToken]: false },
      }
    );
    await executePhaseOp(ops, {
      op: "handoff_complete",
      summary: "Retro beside the merge done.",
      plan_rating: 4,
      plan_reason: reason,
    });
    sent.push({ heldFrom, lookups, posted: posted.at(-1) });
  }
  const [fromMerging, fromRetro] = sent;
  expect(fromRetro.lookups).toEqual(["held implementer of implementing"]);
  expect(fromRetro.posted).toEqual({
    grantId: "grant-for-one-command",
    summary: "Retro beside the merge done.",
    verdict: "",
    ...REPORT,
    planRating: 4,
    planReason: reason,
  });
  expect({ lookups: fromMerging.lookups, posted: fromMerging.posted }).toEqual({
    lookups: fromRetro.lookups,
    posted: fromRetro.posted,
  });
});

test("a completion with neither a verdict nor a rating on a done issue follows the step completion path", async () => {
  for (const role of ["implementer", "tester"] as const) {
    const { ops, lookups, posted } = runtime(
      implementer,
      stateAtPhase("done", checkRecord({ role })),
      {
        completionPhases: { [implementer.claimToken]: "implementing" },
        retroReports: { [implementer.claimToken]: true },
      }
    );
    await expect(
      executePhaseOp(ops, { op: "handoff_complete", summary: "Retro after the close done." })
    ).resolves.toEqual({});
    expect(lookups).toEqual(["done implementer of implementing"]);
    expect(posted.at(-1)).toEqual({
      grantId: "grant-for-one-command",
      summary: "Retro after the close done.",
      verdict: "",
      ...REPORT,
    });
  }
});

test("a rated completion whose record does not say its claim serves a retro takes the step path, whatever the issue's phase and the role", async () => {
  const reason = "The plan named the tests the change needed.";
  for (const [at, served] of [
    ["done", false],
    ["done", undefined],
    ["merging", false],
    ["merging", undefined],
  ] as const) {
    const { ops, lookups, posted } = runtime(implementer, stateAtPhase(at), {
      completionPhases: { [implementer.claimToken]: "implementing" },
      retroReports: served === undefined ? {} : { [implementer.claimToken]: served },
    });
    await executePhaseOp(ops, {
      op: "handoff_complete",
      summary: "Retro done.",
      plan_rating: 4,
      plan_reason: reason,
    });
    expect(lookups, `${at} ${served}`).toEqual([`${at} implementer of implementing`]);
    expect(posted.at(-1), `${at} ${served}`).toEqual({
      grantId: "grant-for-one-command",
      summary: "Retro done.",
      verdict: "",
      ...REPORT,
      planRating: 4,
      planReason: reason,
    });
  }
});

test("the check's last look asks for no wake: a pending there is posted without one", async () => {
  const { ops, posted } = closedRuntime(implementer, checkRecord({ last: true }));
  await expect(
    executePhaseOp(ops, {
      op: "handoff_complete",
      summary: "Look 2: production never carried the merge.",
      verdict: "pending",
      check_opened_at: CHECK_OPENED,
      look_id: LOOK_ID,
    })
  ).resolves.toEqual({});
  expect(posted.at(-1)).toEqual({
    grantId: "grant-for-one-command",
    summary: "Look 2: production never carried the merge.",
    verdict: "pending",
    checkOpenedAt: CHECK_OPENED,
    lookId: LOOK_ID,
  });
});

test("pending without check_opened_at is refused before a record is read", async () => {
  const { ops, routes, lookups } = runtime({ ...implementer, role: "tester" });
  await expect(
    executePhaseOp(ops, { op: "handoff_complete", summary: "Waiting.", verdict: "pending" })
  ).rejects.toThrow(
    new Error(
      "handoff_complete's pending verdict reports a production check. Send check_opened_at and look_id from the task of the look. To complete a step, send pass or fail."
    )
  );
  expect(routes).toEqual([]);
  expect(lookups).toEqual([]);
});

test("wake_at is a check report's: a phase completion carrying one is refused, since the daemon reads none there", async () => {
  const { ops, routes, lookups } = runtime({ ...implementer, role: "tester" });
  await expect(
    executePhaseOp(ops, {
      op: "handoff_complete",
      summary: "Green.",
      verdict: "pass",
      wake_at: NEXT_LOOK,
    })
  ).rejects.toThrow(
    new Error(
      "handoff_complete's wake_at reports a production check. Send check_opened_at and look_id from the task of the look. A step's completion carries no wake."
    )
  );
  expect(routes).toEqual([]);
  expect(lookups).toEqual([]);
});

test("look_id is a check report's: a completion giving one without check_opened_at is refused before any request", async () => {
  for (const verdict of [
    { verdict: "pass" },
    { verdict: "fail" },
    {},
    { verdict: "pending" },
    { wake_at: NEXT_LOOK },
    { verdict: "pending", return_to: 1 },
  ]) {
    const { ops, routes, lookups } = runtime({ ...implementer, role: "tester" });
    await expect(
      executePhaseOp(ops, {
        op: "handoff_complete",
        summary: "Green.",
        ...verdict,
        look_id: LOOK_ID,
      })
    ).rejects.toThrow(
      new Error(
        "handoff_complete's look_id reports a production check. Send check_opened_at and look_id from the task of the look. A step's completion gives no look id."
      )
    );
    expect(routes).toEqual([]);
    expect(lookups).toEqual([]);
  }
});

test("request_backward_move names the issue an architect returns from accepting, and only a phase worker's own issue", async () => {
  const posted: Record<string, unknown>[] = [];
  const stub = (async (input, init) => {
    const route = new URL(input.toString()).pathname;
    if (typeof init?.body === "string") posted.push(JSON.parse(init.body));
    if (route === "/legion/v1/grants") return Response.json(daemonFixture("grant.json"));
    return Response.json({});
  }) as typeof fetch;
  const runtimeFor = (claim: ClaimCapability): PhaseOpRuntime => ({
    daemon: createLegionDaemonClient("http://daemon.test", {
      pluginContract: CONTRACT,
      fetch: stub,
    }),
    claim,
    build: BUILD,
    handoffReport: async () => REPORT,
    branchHead: async () => {
      throw new Error("no branch-head lookup expected");
    },
  });
  for (const architect of [
    { ...implementer, role: "architect" as const },
    { ...implementer, role: "architect" as const, issue: "LEGION-209" },
  ]) {
    await expect(
      executePhaseOp(runtimeFor(architect), {
        op: "request_backward_move",
        to: "testing",
        reason: "the proof is thin",
        issue: "LEGION-210",
      })
    ).resolves.toEqual({});
    expect(posted.at(-1)).toEqual({
      grantId: "grant-for-one-command",
      to: "testing",
      reason: "the proof is thin",
      issue: "LEGION-210",
    });
    await expect(
      executePhaseOp(runtimeFor(architect), {
        op: "request_backward_move",
        to: "testing",
        reason: "the proof is thin",
      })
    ).rejects.toThrow(new Error("request_backward_move requires issue"));
  }
  const before = posted.length;
  await expect(
    executePhaseOp(runtimeFor(implementer), {
      op: "request_backward_move",
      to: "implementing",
      reason: "test failed",
      issue: "LEGION-208",
    })
  ).resolves.toEqual({});
  expect(posted.at(-1)).toEqual({
    grantId: "grant-for-one-command",
    to: "implementing",
    reason: "test failed",
  });
  await expect(
    executePhaseOp(runtimeFor(implementer), {
      op: "request_backward_move",
      to: "implementing",
      reason: "test failed",
      issue: " LEGION-208 ",
    })
  ).resolves.toEqual({});
  expect(posted.at(-1)).toEqual({
    grantId: "grant-for-one-command",
    to: "implementing",
    reason: "test failed",
  });
  await expect(
    executePhaseOp(runtimeFor(implementer), {
      op: "request_backward_move",
      to: "implementing",
      reason: "test failed",
      issue: "LEGION-209",
    })
  ).rejects.toThrow(
    new Error("a phase worker moves only its own issue LEGION-208, not LEGION-209")
  );
  expect(posted).toHaveLength(before + 4);
});

const HEAD_SEEN = "3f2a9c41d0b7e6a85c1f4d2e9b0a7c6d5e4f3a2b";
const DEFECT_REPORT = {
  op: "report_defect",
  issue: "LEGION-208",
  defect: "The merged widget drops its last row: `bun test widget` fails on row 12.",
  head: HEAD_SEEN,
} as const;

const reportWithout = (field: keyof typeof DEFECT_REPORT): Record<string, unknown> =>
  Object.fromEntries(Object.entries(DEFECT_REPORT).filter(([name]) => name !== field));

const HEAD_REFUSAL =
  "report_defect's head is the whole commit id the pull request's head stood at when you saw the defect: 40 lowercase hex characters, or 64 for a SHA-256 repository";

test("report_defect refuses each field it requires by name, and a head that is no full lower-case commit, before any daemon request", async () => {
  const { ops, routes } = runtime();
  for (const [input, message] of [
    [reportWithout("issue"), "report_defect requires issue"],
    [{ ...DEFECT_REPORT, issue: "  " }, "report_defect requires issue"],
    [reportWithout("defect"), "report_defect requires defect"],
    [{ ...DEFECT_REPORT, defect: " \n\t" }, "report_defect requires defect"],
    [reportWithout("head"), "report_defect requires head"],
    [{ ...DEFECT_REPORT, head: " " }, "report_defect requires head"],
    [{ ...DEFECT_REPORT, head: HEAD_SEEN.toUpperCase() }, HEAD_REFUSAL],
    [{ ...DEFECT_REPORT, head: HEAD_SEEN.slice(0, 39) }, HEAD_REFUSAL],
    [{ ...DEFECT_REPORT, head: `${HEAD_SEEN}0` }, HEAD_REFUSAL],
    [{ ...DEFECT_REPORT, head: "3f2a9c4" }, HEAD_REFUSAL],
    [{ ...DEFECT_REPORT, head: "g".repeat(40) }, HEAD_REFUSAL],
    [{ ...DEFECT_REPORT, head: "c7".repeat(32).slice(0, 63) }, HEAD_REFUSAL],
    [{ ...DEFECT_REPORT, head: `${"c7".repeat(32)}0` }, HEAD_REFUSAL],
    [{ ...DEFECT_REPORT, head: "C7".repeat(32) }, HEAD_REFUSAL],
    [
      { ...DEFECT_REPORT, check: " " },
      "report_defect's check is the block id of one of the issue's checks",
    ],
    [
      { op: "report_defect" },
      "report_defect requires issue; report_defect requires defect; report_defect requires head",
    ],
    [{ ...DEFECT_REPORT, reason: "r" }, 'report_defect does not accept field "reason"'],
  ] as const) {
    await expect(executePhaseOp(ops, input)).rejects.toThrow(message);
  }
  expect(routes).toEqual([]);
});

test("report_defect mints a grant, posts the defect, its head and its check, and answers the daemon's answer", async () => {
  const posted: { readonly route: string; readonly body: unknown }[] = [];
  const recorded = { defect: "41", state: "recorded", nextChange: 4 };
  const stub = (async (input, init) => {
    const route = new URL(input.toString()).pathname;
    posted.push({
      route,
      body: typeof init?.body === "string" ? JSON.parse(init.body) : undefined,
    });
    if (route === "/legion/v1/grants") return Response.json(daemonFixture("grant.json"));
    return Response.json(recorded);
  }) as typeof fetch;
  const runtimeFor = (claim: ClaimCapability): PhaseOpRuntime => ({
    daemon: createLegionDaemonClient("http://daemon.test", {
      pluginContract: CONTRACT,
      fetch: stub,
    }),
    claim,
    build: BUILD,
    handoffReport: async () => {
      throw new Error("no handoff report expected");
    },
    branchHead: async () => {
      throw new Error("no branch-head lookup expected");
    },
  });
  const grant = {
    route: "/legion/v1/grants",
    body: {
      sessionId: "ses_implementer",
      secret: "U2VjcmV0",
      tree: "LEGION-208",
      issue: "LEGION-208",
    },
  };

  for (const role of ["implementer", "merger", "architect"] as const) {
    posted.length = 0;
    await expect(
      executePhaseOp(runtimeFor({ ...implementer, role }), DEFECT_REPORT)
    ).resolves.toEqual(recorded);
    expect(posted).toEqual([
      grant,
      {
        route: "/legion/v1/defects/report",
        body: {
          grantId: "grant-for-one-command",
          issue: "LEGION-208",
          defect: DEFECT_REPORT.defect,
          head: HEAD_SEEN,
        },
      },
    ]);
  }
  posted.length = 0;
  await expect(
    executePhaseOp(runtimeFor(implementer), { ...DEFECT_REPORT, check: "c-after" })
  ).resolves.toEqual(recorded);
  expect(posted.at(-1)).toEqual({
    route: "/legion/v1/defects/report",
    body: {
      grantId: "grant-for-one-command",
      issue: "LEGION-208",
      defect: DEFECT_REPORT.defect,
      head: HEAD_SEEN,
      check: "c-after",
    },
  });

  posted.length = 0;
  const sha256Head = "c7".repeat(32);
  await expect(
    executePhaseOp(runtimeFor(implementer), { ...DEFECT_REPORT, head: sha256Head })
  ).resolves.toEqual(recorded);
  expect(posted.at(-1)).toEqual({
    route: "/legion/v1/defects/report",
    body: {
      grantId: "grant-for-one-command",
      issue: "LEGION-208",
      defect: DEFECT_REPORT.defect,
      head: sha256Head,
    },
  });

  const refusing: PhaseOpRuntime = {
    ...runtimeFor(implementer),
    daemon: createLegionDaemonClient("http://daemon.test", {
      pluginContract: CONTRACT,
      fetch: (async (input) =>
        new URL(input.toString()).pathname === "/legion/v1/grants"
          ? Response.json(daemonFixture("grant.json"))
          : Response.json(
              {
                code: "DEFECT_BEFORE_LAST_STEP",
                error: "LEGION-208 has not merged yet; send the defect to its step instead",
              },
              { status: 409 }
            )) as typeof fetch,
    }),
  };
  await expect(executePhaseOp(refusing, DEFECT_REPORT)).rejects.toThrow(
    "POST /legion/v1/defects/report failed with 409 DEFECT_BEFORE_LAST_STEP: LEGION-208 has not merged yet; send the defect to its step instead"
  );
});

test("read_record answers the record of any issue the caller names, or the claim's own when it names none, and names an issue the daemon has none for; request_backward_move posts with a fresh grant", async () => {
  const { ops, routes } = runtime();
  const state = daemonFixture("state.json") as { issues: Record<string, unknown> };
  await expect(executePhaseOp(ops, { op: "read_record", issue: "LEGION-208" })).resolves.toEqual({
    record: state.issues["LEGION-208"],
  });
  await expect(executePhaseOp(ops, { op: "read_record" })).resolves.toEqual({
    record: state.issues["LEGION-208"],
  });
  await expect(executePhaseOp(ops, { op: "read_record", issue: "  " })).resolves.toEqual({
    record: state.issues["LEGION-208"],
  });
  await expect(
    executePhaseOp(
      { ...ops, claim: { ...implementer, issue: "LEGION-210" } },
      { op: "read_record" }
    )
  ).resolves.toEqual({ record: state.issues["LEGION-210"] });
  const architect = runtime({ ...implementer, role: "architect" });
  await expect(
    executePhaseOp(architect.ops, { op: "read_record", issue: "LEGION-209" })
  ).resolves.toEqual({ record: state.issues["LEGION-209"] });
  expect(architect.routes).toEqual(["/legion/v1/issues/LEGION-209/record"]);
  await expect(executePhaseOp(ops, { op: "read_record", issue: "LEGION-999" })).rejects.toThrow(
    "The daemon has no record for LEGION-999"
  );
  await expect(
    executePhaseOp(ops, {
      op: "request_backward_move",
      to: "planning",
      reason: "The plan misses X.",
    })
  ).resolves.toEqual({});
  expect(routes).toEqual([
    "/legion/v1/issues/LEGION-208/record",
    "/legion/v1/issues/LEGION-208/record",
    "/legion/v1/issues/LEGION-208/record",
    "/legion/v1/issues/LEGION-210/record",
    "/legion/v1/issues/LEGION-999/record",
    "/legion/v1/grants",
    "/legion/v1/phase/backward",
  ]);
});

test("read_record and handoff_complete ask for their own issue's record and never for the project", async () => {
  const { ops, routes, bytes } = runtime();
  const project = Buffer.byteLength(JSON.stringify(daemonFixture("state.json")));

  await executePhaseOp(ops, { op: "read_record", issue: "LEGION-208" });
  await executePhaseOp(ops, { op: "handoff_complete", summary: "Done.", verdict: "pass" });

  expect(routes).not.toContain("/legion/v1/state");
  const records = bytes.filter(({ route }) => route.endsWith("/record"));
  expect(records.map(({ route }) => route)).toEqual([
    "/legion/v1/issues/LEGION-208/record",
    "/legion/v1/issues/LEGION-208/record",
  ]);
  for (const read of records) expect(read.bytes).toBeLessThan(project);
  console.log(
    `read_record and handoff_complete each read ${records.map(({ bytes: read }) => read).join(" and ")} bytes, where the whole project body is ${project} bytes`
  );
});

test("read_record hands on the place of an issue standing in the admission line", async () => {
  const state = daemonFixture("state.json");
  const issues = state.issues as Record<string, Record<string, unknown>>;
  const admission = state.admission as Record<string, unknown>;
  const waitingLine = { place: 1, length: 1 };
  const { ops } = runtime(implementer, {
    ...state,
    admission: { ...admission, waiting: ["LEGION-212"] },
    issues: { ...issues, "LEGION-212": { ...issues["LEGION-212"], waitingLine } },
  });

  const standing = (await executePhaseOp(ops, { op: "read_record", issue: "LEGION-212" })) as {
    record: Record<string, unknown>;
  };
  expect(standing.record.waitingLine).toEqual(waitingLine);
  const holding = (await executePhaseOp(ops, { op: "read_record", issue: "LEGION-208" })) as {
    record: Record<string, unknown>;
  };
  expect(holding.record).not.toHaveProperty("waitingLine");
});

test("a failed claim carries its cause", async () => {
  const { ops } = runtime();
  const golden = daemonFixture("state.json") as { issues: Record<string, Record<string, unknown>> };
  const failure = {
    cause: "died" as const,
    detail: "launch failures ran out",
    at: "2126-09-22T08:47:03Z",
    attempts: { launchFailures: 4, deaths: 1, promptFailures: 0, promptRetires: 0 },
  };

  const answered = (await executePhaseOp(ops, { op: "read_record", issue: "LEGION-210" })) as {
    record: Record<string, unknown>;
  };
  expect(answered.record).toEqual(golden.issues["LEGION-210"]);
  const issue = answered.record as {
    workers: Record<string, { claim: { failure?: Record<string, unknown> } }>;
  };
  expect(issue.workers.implementer?.claim.failure).toEqual(failure);

  const state = await ops.daemon.state(ops.claim);
  expect(state.issues["LEGION-210"] as unknown).toEqual(golden.issues["LEGION-210"]);
  expect(state.issues["LEGION-210"]?.workers?.implementer?.claim?.failure).toEqual(failure);
  expect(state.settings).toMatchObject({
    launch_failure_limit: 4,
    prompt_failure_limit: 5,
    prompt_retire_limit: 3,
  });
});

test("ready_for_update answers for the round its task named, with the branch head, and leaves the head out when the branch is not on the remote", async () => {
  const posted: { route: string; body: unknown }[] = [];
  const stub = (async (input, init) => {
    const route = new URL(input.toString()).pathname;
    posted.push({
      route,
      body: typeof init?.body === "string" ? JSON.parse(init.body) : undefined,
    });
    if (RECORD_ROUTE.test(route)) return Response.json({ phase: "implementing" });
    return new Response(null, { status: 204 });
  }) as typeof fetch;
  const head = "9f1c0a7d4b2e6f8a3c5d1e7b9a0f2c4d6e8b1a35";
  const round = "pod:9d3f0c7a-2b41-4a39-9f6b-6c1d0a7e5b22";
  const runtimeFor = (branchHead: () => Promise<string>): PhaseOpRuntime => ({
    daemon: createLegionDaemonClient("http://daemon.test", {
      pluginContract: CONTRACT,
      fetch: stub,
    }),
    claim: implementer,
    build: BUILD,
    handoffReport: async () => {
      throw new Error("no handoff report expected");
    },
    branchHead,
  });
  await expect(
    executePhaseOp(
      runtimeFor(async () => head),
      { op: "ready_for_update", round }
    )
  ).resolves.toEqual({});
  expect(posted).toEqual([
    { route: "/legion/v1/issues/LEGION-208/record", body: undefined },
    {
      route: "/legion/v1/claims/ready-for-update",
      body: {
        claimToken: "legion-legion-legion-208-implementer",
        sessionId: "ses_implementer",
        secret: "U2VjcmV0",
        generation: 5,
        round,
        head,
      },
    },
  ]);

  await expect(
    executePhaseOp(
      runtimeFor(async () => ""),
      { op: "ready_for_update", round }
    )
  ).resolves.toEqual({});
  expect(posted.at(-1)?.body).toEqual({
    claimToken: "legion-legion-legion-208-implementer",
    sessionId: "ses_implementer",
    secret: "U2VjcmV0",
    generation: 5,
    round,
  });

  await expect(
    executePhaseOp(
      runtimeFor(async () => head),
      { op: "ready_for_update", round, head }
    )
  ).rejects.toThrow(new Error('ready_for_update does not accept field "head"; it takes round'));
  expect(posted).toHaveLength(4);
});

test("ready_for_update with no round is refused before any daemon request", async () => {
  const posted: string[] = [];
  const stub = (async (input) => {
    posted.push(new URL(input.toString()).pathname);
    return new Response(null, { status: 204 });
  }) as typeof fetch;
  const ops: PhaseOpRuntime = {
    daemon: createLegionDaemonClient("http://daemon.test", {
      pluginContract: CONTRACT,
      fetch: stub,
    }),
    claim: implementer,
    build: BUILD,
    handoffReport: async () => {
      throw new Error("no handoff report expected");
    },
    branchHead: async () => {
      throw new Error("no branch-head lookup expected");
    },
  };
  for (const input of [{ op: "ready_for_update" }, { op: "ready_for_update", round: "  " }]) {
    await expect(executePhaseOp(ops, input)).rejects.toThrow(
      new Error("ready_for_update requires round")
    );
  }
  expect(posted).toEqual([]);
});

test("ready_for_update signals without a head when the branch-head lookup fails, and says so", async () => {
  const posted: { route: string; body: unknown }[] = [];
  const stub = (async (input, init) => {
    const route = new URL(input.toString()).pathname;
    posted.push({
      route,
      body: typeof init?.body === "string" ? JSON.parse(init.body) : undefined,
    });
    if (RECORD_ROUTE.test(route)) return Response.json({ phase: "implementing" });
    return new Response(null, { status: 204 });
  }) as typeof fetch;
  const failure =
    'jj log -r remote_bookmarks(exact:"legion/LEGION-208", exact:"origin") failed: Error: The lockfile at \'/workspace/.jj/working_copy/working_copy.lock\' might need manual deletion';
  await expect(
    executePhaseOp(
      {
        daemon: createLegionDaemonClient("http://daemon.test", {
          pluginContract: CONTRACT,
          fetch: stub,
        }),
        claim: implementer,
        build: BUILD,
        handoffReport: async () => {
          throw new Error("no handoff report expected");
        },
        branchHead: async () => {
          throw new Error(failure);
        },
      },
      { op: "ready_for_update", round: "plugin:44" }
    )
  ).resolves.toEqual({
    note:
      "The daemon has your ready_for_update signal. The signal reports no branch head, because " +
      "the branch-head lookup (the issue's record, your step's working copy and branch, then jj) " +
      "failed. The daemon checks no head, so your signal counts without one. Repair what the " +
      `lookup's message names before your next jj command. The lookup said: ${failure}`,
  });
  expect(posted).toEqual([
    { route: "/legion/v1/issues/LEGION-208/record", body: undefined },
    {
      route: "/legion/v1/claims/ready-for-update",
      body: {
        claimToken: "legion-legion-legion-208-implementer",
        sessionId: "ses_implementer",
        secret: "U2VjcmV0",
        generation: 5,
        round: "plugin:44",
      },
    },
  ]);
});

function opsOver(stub: typeof fetch): PhaseOpRuntime {
  return {
    daemon: createLegionDaemonClient("http://daemon.test", {
      pluginContract: CONTRACT,
      fetch: stub,
    }),
    claim: implementer,
    build: BUILD,
    handoffReport: async () => {
      throw new Error("no handoff report expected");
    },
    branchHead: async () => {
      throw new Error("no branch-head lookup expected");
    },
  };
}

function healthDaemon(contract: number | undefined) {
  const routes: string[] = [];
  const stub = (async (input) => {
    routes.push(new URL(input.toString()).pathname);
    return new Response(JSON.stringify({ status: "ok", project: "legion" }), {
      headers: {
        "Content-Type": "application/json",
        ...(contract === undefined ? {} : { "Legion-Daemon-Contract": String(contract) }),
      },
    });
  }) as typeof fetch;
  return { ops: opsOver(stub), routes };
}

function unansweringDaemon(how: "refuses" | "is down") {
  const routes: string[] = [];
  const stub = (async (input) => {
    routes.push(new URL(input.toString()).pathname);
    if (how === "is down")
      throw new TypeError("Unable to connect. Is the computer able to access the url?");
    return Response.json({ error: "the daemon is restarting" }, { status: 503 });
  }) as typeof fetch;
  return { ops: opsOver(stub), routes };
}

test("read_build answers the build this process loaded and the contract the daemon states, and reads no project state", async () => {
  const { ops, routes } = healthDaemon(CONTRACT);

  await expect(executePhaseOp(ops, { op: "read_build" })).resolves.toEqual({
    plugin: BUILD.name,
    version: BUILD.version,
    pluginContract: CONTRACT,
    daemonContract: CONTRACT,
    daemonContractNote: null,
  });
  expect(routes).toEqual(["/healthz"]);
});

test("read_build shows both numbers where the two builds disagree, and says so where the daemon states none", async () => {
  const ahead = healthDaemon(CONTRACT + 1);
  await expect(executePhaseOp(ahead.ops, { op: "read_build" })).resolves.toMatchObject({
    pluginContract: CONTRACT,
    daemonContract: CONTRACT + 1,
    daemonContractNote: null,
  });

  const behind = healthDaemon(CONTRACT - 1);
  await expect(executePhaseOp(behind.ops, { op: "read_build" })).resolves.toMatchObject({
    pluginContract: CONTRACT,
    daemonContract: CONTRACT - 1,
    daemonContractNote: null,
  });

  const silent = healthDaemon(undefined);
  await expect(executePhaseOp(silent.ops, { op: "read_build" })).resolves.toMatchObject({
    pluginContract: CONTRACT,
    daemonContract: null,
    daemonContractNote: "the daemon stated no contract",
  });
  expect(silent.routes).toEqual(["/healthz"]);
});

test("read_build still answers this build where the daemon refuses the health route or is down", async () => {
  const notes = {
    refuses: "the daemon refused the health route",
    "is down": "the daemon did not answer at all",
  } as const;
  for (const how of ["refuses", "is down"] as const) {
    const { ops, routes } = unansweringDaemon(how);
    await expect(executePhaseOp(ops, { op: "read_build" })).resolves.toEqual({
      plugin: BUILD.name,
      version: BUILD.version,
      pluginContract: CONTRACT,
      daemonContract: null,
      daemonContractNote: notes[how],
    });
    expect(routes).toEqual(["/healthz"]);
  }
});

test("read_build takes no field, and refuses one it is given before any request", async () => {
  const { ops, routes } = healthDaemon(CONTRACT);

  await expect(executePhaseOp(ops, { op: "read_build", issue: "LEGION-208" })).rejects.toThrow(
    'read_build does not accept field "issue"'
  );
  expect(routes).toEqual([]);
});

test("an architect declares and acknowledges an exact ask through Dispatch without ending a worker wait", async () => {
  const ask_id = "fbf34c5b-5499-49b0-820a-a2a0709d3f3e";
  const wait_id = "45f00caf-8152-4b90-9d57-a77b9cfeaac0";
  const wake_at = new Date().toISOString();
  const input = { op: "declare_wait", ask_id, ask_revision: 8, wait_id, wake_at };
  const { ops, routes } = runtime({ ...implementer, role: "architect" });
  const puts: unknown[] = [];
  const dispatch = new DispatchClient("http://dispatch.test", bearerCredential("test"), (async (
    url,
    init
  ) => {
    const path = new URL(String(url)).pathname;
    puts.push([init?.method, path, JSON.parse(String(init?.body))]);
    return Response.json({
      id: wait_id,
      ask_id,
      ask_revision: 8,
      deadline: wake_at,
      declared: { event_id: 19 },
      answered: { event_id: 17 },
      ...(path.endsWith("/acknowledgement")
        ? { acknowledged_event_id: 20, disposition: "received" }
        : {}),
    });
  }) as typeof fetch);
  const session = { ...ops, dispatch: async () => dispatch };
  await expect(executePhaseOp({ ...session, claim: implementer }, input)).rejects.toThrow();
  await expect(executePhaseOp(session, { ...input, ask_revision: undefined })).rejects.toThrow();
  await executePhaseOp(session, input);
  await executePhaseOp(session, { op: "acknowledge_wait", wait_id, answer_event_id: 17 });
  const path = `/api/v2/issues/${implementer.issue}/workflow/waits/${wait_id}`;
  expect(puts).toEqual([
    ["PUT", path, { ask_id, ask_revision: 8, deadline: wake_at }],
    ["PUT", `${path}/acknowledgement`, { answer_event_id: 17, disposition: "received" }],
  ]);
  expect(routes).toEqual([]);
});

test("declare_wait posts its own claim and session, then tells the host the returned wait id", async () => {
  const { ops } = runtime();
  const posted: { route: string; body: unknown }[] = [];
  const declared: string[] = [];
  const wait = {
    id: "wait-a",
    issue: "LEGION-208",
    generation: 1,
    task: "a",
    kind: "step",
    position: 1,
    attempt: 1,
    claim: implementer.claimToken,
    waitingOn: "the check result",
    declaredAt: "2026-12-09T12:00:00Z",
    wakeAt: "2026-12-09T13:00:00Z",
    takenEntry: 1,
  };
  const daemon = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: (async (input, init) => {
      posted.push({
        route: new URL(input.toString()).pathname,
        body: JSON.parse(String(init?.body)),
      });
      return Response.json({ wait });
    }) as typeof fetch,
  });
  await expect(
    executePhaseOp(
      {
        ...ops,
        daemon,
        onWaitDeclared: (id) => {
          declared.push(id);
        },
      },
      { op: "declare_wait", waiting_on: "the check result", wake_at: wait.wakeAt }
    )
  ).resolves.toEqual({ wait });
  expect(posted).toEqual([
    {
      route: "/legion/v1/claims/wait",
      body: {
        claimToken: implementer.claimToken,
        sessionId: implementer.sessionID,
        secret: implementer.secret,
        waitingOn: "the check result",
        wakeAt: wait.wakeAt,
      },
    },
  ]);
  expect(declared).toEqual([wait.id]);
});

test("declare_wait rejects missing fields before a request or a host declaration", async () => {
  for (const fields of [{}, { waiting_on: "the result" }, { wake_at: "2026-12-09T13:00:00Z" }]) {
    const { ops, routes } = runtime();
    const declared: string[] = [];
    await expect(
      executePhaseOp(
        {
          ...ops,
          onWaitDeclared: (id) => {
            declared.push(id);
          },
        },
        { op: "declare_wait", ...fields }
      )
    ).rejects.toThrow();
    expect(routes).toEqual([]);
    expect(declared).toEqual([]);
  }
});
