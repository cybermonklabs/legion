import { expect, spyOn, test } from "bun:test";
import {
  cpSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { type AnswerRow, daemonApiRecords } from "@legion/contracts/daemon-api-records";
import * as legionApi from "@legion/contracts/legion-api";
import { LegionReadyRequest } from "@legion/contracts/legion-api";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import * as ts from "typescript";
import { z } from "zod";
import {
  callReadyWithRetry,
  createLegionDaemonClient,
  daemonUnreachable,
  LegionDaemonApiError,
  type LegionDaemonClient,
  LegionDaemonContractError,
  type ReadyInput,
  retryWhileDaemonRestarts,
} from "./daemon-client";
import { type ClaimCapability, executePhaseOp } from "./legion-phase-ops";
import { toolFailure } from "./tool-result";

function daemonFixture(name: string): Record<string, unknown> {
  return JSON.parse(
    readFileSync(path.resolve(import.meta.dir, "../../contracts/fixtures/daemon-api", name), "utf8")
  );
}

function without(body: Record<string, unknown>, key: string): Record<string, unknown> {
  return Object.fromEntries(Object.entries(body).filter(([name]) => name !== key));
}

interface Recorded {
  readonly method: string;
  readonly url: string;
  readonly body: unknown;
}

function daemon(respond: (url: URL) => Response): {
  readonly fetch: typeof fetch;
  readonly requests: Recorded[];
} {
  const requests: Recorded[] = [];
  const stub = (async (input, init) => {
    const url = new URL(input.toString());
    requests.push({
      method: init?.method ?? "GET",
      url: url.toString(),
      body: init?.body == null ? undefined : JSON.parse(init.body.toString()),
    });
    return respond(url);
  }) as typeof fetch;
  return { fetch: stub, requests };
}

const CONTRACT = 60;

const CLAIM_SECRET = fixtureSecret("claim");
const BOOT_TOKEN = fixtureSecret("boot");
const READER = { claimToken: "legion-legion-legion-208-implementer", secret: CLAIM_SECRET };

const registration = {
  bootToken: BOOT_TOKEN,
  sessionId: "ses_architect_208",
  ompSessionFile: "/state/home/.omp/agent/sessions/ses_architect_208.jsonl",
  agentId: "ses_architect_208",
  pluginContract: 1,
};

test("registers with the claim wire's request and returns the claim the daemon issued", async () => {
  const issued = daemonFixture("register.json");
  const { fetch, requests } = daemon(() => Response.json(issued));
  const client = createLegionDaemonClient("http://daemon.test/", {
    pluginContract: CONTRACT,
    fetch,
  });

  await expect(client.register(registration)).resolves.toEqual(issued as never);
  expect(requests).toEqual([
    { method: "POST", url: "http://daemon.test/legion/v1/claims/register", body: registration },
  ]);
});

test("refuses a registration answer that drops a field the daemon API contract requires, without quoting its secret", async () => {
  const registered = daemonFixture("register.json");

  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: daemon(() => Response.json(without(registered, "promptAgents"))).fetch,
  });

  const refused = client.register(registration);
  await expect(refused).rejects.toBeInstanceOf(LegionDaemonContractError);
  await expect(refused).rejects.toThrow("POST /legion/v1/claims/register answered 200");
  await refused.catch((error: Error) => {
    expect(error.message).toContain("promptAgents");
    expect(error.message).not.toContain(String(registered.secret));
  });
});

test("a refusal carries its status and the daemon's sentence", async () => {
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: daemon(() => Response.json(daemonFixture("error.json"), { status: 409 })).fetch,
  });

  const refused = await client.register(registration).catch((error: unknown) => error);
  expect(refused).toBeInstanceOf(LegionDaemonApiError);
  expect(refused).toMatchObject({
    status: 409,
    detail: "Worker respawn must resume the same agent session",
    message:
      "POST /legion/v1/claims/register failed with 409: Worker respawn must resume the same agent session",
  });
});

test("a refusal whose body is not the daemon's refusal shape keeps its status and says so", async () => {
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: daemon(() => new Response("upstream timed out", { status: 504 })).fetch,
  });

  const refused = await client.register(registration).catch((error: unknown) => error);
  expect(refused).toBeInstanceOf(LegionDaemonApiError);
  expect(refused).toMatchObject({ status: 504 });
  expect((refused as LegionDaemonApiError).detail).toContain("a body of 18 bytes");
  expect((refused as LegionDaemonApiError).detail).not.toContain("upstream timed out");
  expect((refused as LegionDaemonApiError).detail).toContain("not the daemon's refusal");
});

test("ready and exit post the claim wire's requests and accept only the empty 204", async () => {
  const { fetch, requests } = daemon(() => new Response(null, { status: 204 }));
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch,
  });
  const ready = {
    claimToken: "legion-legion-legion-208-architect",
    sessionId: "ses_architect_208",
    secret: CLAIM_SECRET,
    generation: 3,
  };

  await expect(client.ready(ready)).resolves.toBeUndefined();
  await expect(client.exit({ ...ready, reason: "session ended" })).resolves.toBeUndefined();
  expect(requests).toEqual([
    { method: "POST", url: "http://daemon.test/legion/v1/claims/ready", body: ready },
    {
      method: "POST",
      url: "http://daemon.test/legion/v1/claims/exit",
      body: { ...ready, reason: "session ended" },
    },
  ]);

  const talkative = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: daemon(() => Response.json({})).fetch,
  });
  await expect(talkative.ready(ready)).rejects.toBeInstanceOf(LegionDaemonContractError);
});

test("a ready retried on a 5xx says its failures on the host's writer, and once the host's signal aborts it says nothing and sends no retry", async () => {
  const busy = new LegionDaemonApiError(
    "POST",
    "/legion/v1/claims/ready",
    503,
    undefined,
    "x",
    true,
    0
  );
  const consoleLines: unknown[][] = [];
  const consoleError = spyOn(console, "error").mockImplementation((...args: unknown[]) => {
    consoleLines.push(args);
  });
  try {
    const stoppedDuring = new AbortController();
    const during: string[] = [];
    let duringCalls = 0;
    const refused = await callReadyWithRetry(
      "claims/ready",
      async () => {
        duringCalls += 1;
        stoppedDuring.abort();
        throw busy;
      },
      { log: (line) => during.push(line), signal: stoppedDuring.signal }
    ).then(
      () => undefined,
      (error: unknown) => error
    );
    expect(refused).toBeInstanceOf(LegionDaemonApiError);
    expect(duringCalls).toBe(1);
    expect(during).toEqual([]);

    const stoppedWaiting = new AbortController();
    const waiting: string[] = [];
    let waitingCalls = 0;
    const ended = await callReadyWithRetry(
      "claims/ready",
      async () => {
        waitingCalls += 1;
        throw busy;
      },
      {
        log: (line) => {
          waiting.push(line);
          queueMicrotask(() => stoppedWaiting.abort());
        },
        signal: stoppedWaiting.signal,
      }
    ).then(
      () => undefined,
      (error: unknown) => error
    );
    expect(ended).toBe(busy);
    expect(waitingCalls).toBe(1);
    expect(waiting).toEqual([
      "claims/ready failed (attempt 1/3), retrying in 1 s: POST /legion/v1/claims/ready failed with 503: x",
    ]);
    expect(consoleLines).toEqual([]);
  } finally {
    consoleError.mockRestore();
  }
});

test("activity posts the claim wire's report and accepts only the empty 204", async () => {
  const { fetch, requests } = daemon(() => new Response(null, { status: 204 }));
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch,
  });
  const report = {
    claimToken: "legion-legion-legion-208-implementer",
    sessionId: "ses_implementer_208",
    secret: CLAIM_SECRET,
    activity: {
      at: "2026-11-01T12:00:00.000Z",
      backgroundWork: { running: true, kinds: ["async-job"] },
      phase: { nextReminderAt: "2026-11-01T12:05:00.000Z" },
    },
  };

  await expect(client.activity(report)).resolves.toBeUndefined();
  expect(requests).toEqual([
    { method: "POST", url: "http://daemon.test/legion/v1/claims/activity", body: report },
  ]);

  const talkative = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: daemon(() => Response.json({})).fetch,
  });
  await expect(talkative.activity(report)).rejects.toBeInstanceOf(LegionDaemonContractError);
});

test("activity accepts only the daemon's retired-claim refusal as an ended claim", async () => {
  const report = {
    claimToken: "legion-legion-legion-208-implementer",
    sessionId: "ses_implementer_208",
    secret: CLAIM_SECRET,
    activity: {
      at: "2026-11-01T12:00:00.000Z",
      backgroundWork: { running: false, kinds: [] },
      phase: { nextReminderAt: null },
    },
  };
  const answer = (status: number, code: string) =>
    createLegionDaemonClient("http://daemon.test", {
      pluginContract: CONTRACT,
      fetch: daemon(() => Response.json({ code, error: "the claim is retired" }, { status })).fetch,
    });
  await expect(answer(409, "CLAIM_RETIRED").activity(report)).resolves.toBeUndefined();
  await expect(answer(403, "CLAIM_RETIRED").activity(report)).rejects.toBeInstanceOf(
    LegionDaemonApiError
  );
  await expect(answer(409, "OTHER").activity(report)).rejects.toBeInstanceOf(LegionDaemonApiError);
  const badSecret = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: daemon(() => Response.json({ error: "Invalid session secret" }, { status: 403 })).fetch,
  });
  await expect(badSecret.activity(report)).rejects.toBeInstanceOf(LegionDaemonApiError);
  for (const body of ['{"code":"CLAIM_RETIRED"}', '{"code":"CLAIM_RETIRED","error":""}', "{"]) {
    const malformed = createLegionDaemonClient("http://daemon.test", {
      pluginContract: CONTRACT,
      fetch: daemon(() => new Response(body, { status: 409 })).fetch,
    });
    await expect(malformed.activity(report)).rejects.toBeInstanceOf(LegionDaemonApiError);
  }
});

test("turn outcome accepts only the retired-claim refusal without inventing an outcome", async () => {
  const report = {
    claimToken: "legion-legion-legion-208-implementer",
    sessionId: "ses_implementer_208",
    secret: CLAIM_SECRET,
    generation: 1,
    sequence: 1,
    outcome: "clean" as const,
  };
  const answer = (status: number, body: string) =>
    createLegionDaemonClient("http://daemon.test", {
      pluginContract: CONTRACT,
      fetch: daemon(() => new Response(body, { status })).fetch,
    });
  await expect(
    answer(409, '{"code":"CLAIM_RETIRED","error":"the claim is retired"}').turnOutcome(report)
  ).resolves.toBeUndefined();
  for (const [status, body] of [
    [403, '{"code":"CLAIM_RETIRED","error":"the claim is retired"}'],
    [403, '{"error":"Invalid session secret"}'],
    [409, '{"code":"OTHER","error":"the claim is retired"}'],
    [409, '{"code":"CLAIM_RETIRED"}'],
    [409, '{"code":"CLAIM_RETIRED","error":""}'],
    [409, "{"],
  ] as const) {
    await expect(answer(status, body).turnOutcome(report)).rejects.toBeInstanceOf(
      LegionDaemonApiError
    );
  }
  await expect(answer(200, '{"refusedRun":2,"failed":false}').turnOutcome(report)).resolves.toEqual(
    {
      refusedRun: 2,
      failed: false,
    }
  );
});

test("owed posts the claim's question and reads the daemon's answer through its contract", async () => {
  const owed = daemonFixture("owed.json");
  const { fetch, requests } = daemon(() => Response.json(owed));
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch,
  });
  const question = {
    claimToken: "legion-legion-legion-208-tester",
    sessionId: "ses_tester_208",
    secret: CLAIM_SECRET,
  };

  await expect(client.owed(question)).resolves.toEqual({
    owes: true,
    work: "the testing phase of LEGION-208",
    architect: "legion-legion-legion-208-architect",
  });
  expect(requests).toEqual([
    { method: "POST", url: "http://daemon.test/legion/v1/claims/owed", body: question },
  ]);

  for (const body of [
    { owes: true, work: "" },
    { owes: false, work: "the testing phase of LEGION-208" },
    without(owed, "work"),
  ]) {
    const refused = createLegionDaemonClient("http://daemon.test", {
      pluginContract: CONTRACT,
      fetch: daemon(() => Response.json(body)).fetch,
    });
    await expect(refused.owed(question)).rejects.toBeInstanceOf(LegionDaemonContractError);
  }

  await expect(client.owed({ ...question, secret: "" })).rejects.toThrow();
  expect(requests).toHaveLength(1);
});

test("the release records are read by a POST carrying the claim's token and secret, and a list the daemon left out is refused", async () => {
  const records = {
    releases: [
      {
        id: 1,
        issue: "LEGION-208",
        generation: 2,
        roles: ["implementer", "tester"],
        at: "2026-11-01T12:10:00Z",
        bundleBytes: 2048,
      },
    ],
    resumes: [
      {
        id: 1,
        release: 1,
        issue: "LEGION-208",
        role: "implementer",
        kind: "task",
        at: "2026-11-01T12:40:00Z",
        podReadyAt: "2026-11-01T12:41:00Z",
        firstTurnAt: "2026-11-01T12:42:00Z",
        stuck: false,
      },
    ],
    holds: [
      {
        id: 1,
        issue: "LEGION-209",
        reason: "background_work",
        detail: "async-job",
        firstAt: "2026-11-01T12:50:00Z",
        at: "2026-11-01T13:00:00Z",
        passes: 11,
      },
    ],
  };
  const { fetch, requests } = daemon(() => Response.json(records));
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch,
  });
  const window = {
    claimToken: "legion-legion-legion-208-implementer",
    secret: CLAIM_SECRET,
    since: "2026-11-01T12:00:00Z",
  };

  await expect(client.releaseRecords(window)).resolves.toEqual(records as never);
  expect(requests).toEqual([
    {
      method: "POST",
      url: "http://daemon.test/legion/v1/claims/release-records",
      body: window,
    },
  ]);

  const empty = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: daemon(() => Response.json({ releases: [], resumes: [], holds: [] })).fetch,
  });
  await expect(empty.releaseRecords(window)).resolves.toEqual({
    releases: [],
    resumes: [],
    holds: [],
  });
  const partial = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: daemon(() => Response.json({ releases: [], resumes: [] })).fetch,
  });
  await expect(partial.releaseRecords(window)).rejects.toBeInstanceOf(LegionDaemonContractError);
});

test("a ready carrying the capability report is the daemon's golden ReadyRequest, field for field", async () => {
  const fixture = daemonFixture("ready.json");
  const golden: ReadyInput = LegionReadyRequest.parse(fixture);
  const { fetch, requests } = daemon(() => new Response(null, { status: 204 }));
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch,
  });

  await expect(client.ready(golden)).resolves.toBeUndefined();
  expect(requests).toEqual([
    { method: "POST", url: "http://daemon.test/legion/v1/claims/ready", body: fixture },
  ]);
  expect(golden.capabilities?.rows).toHaveLength(3);
});

test("reads the daemon's state over a bodyless GET", async () => {
  const state = daemonFixture("state.json");
  const { fetch, requests } = daemon(() => Response.json(state));

  await expect(
    createLegionDaemonClient("http://daemon.test", { pluginContract: CONTRACT, fetch }).state(
      READER
    )
  ).resolves.toEqual(state as never);
  expect(requests).toEqual([
    { method: "GET", url: "http://daemon.test/legion/v1/state", body: undefined },
  ]);
});

function credentialRecorder(answer: (url: URL) => Response): {
  readonly fetch: typeof fetch;
  readonly seen: { path: string; authorization: string | null; claim: string | null }[];
} {
  const seen: { path: string; authorization: string | null; claim: string | null }[] = [];
  const stub = (async (input, init) => {
    const url = new URL(input.toString());
    const headers = new Headers(init?.headers);
    seen.push({
      path: `${init?.method ?? "GET"} ${url.pathname}`,
      authorization: headers.get("Authorization"),
      claim: headers.get("Legion-Claim"),
    });
    return answer(url);
  }) as typeof fetch;
  return { fetch: stub, seen };
}

test("the state and record reads present the reader's secret with its claim, and no other request does", async () => {
  const role = daemonFixture("register.json") as { claimToken: string; secret: string };
  const controller = daemonFixture("register-controller.json") as {
    claimToken: string;
    secret: string;
  };
  const { fetch, seen } = credentialRecorder((url) => {
    if (url.pathname === "/legion/v1/state") return Response.json(PARED_STATE);
    if (url.pathname === "/healthz") return Response.json({ project: "legion" });
    if (url.pathname.endsWith("/record")) return Response.json({ phase: "implementing" });
    return new Response(null, { status: 204 });
  });
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch,
  });

  await client.state(role);
  await client.record("LEGION-208", { reader: role });
  await client.state(controller);
  await client.health();
  await client.exit({
    claimToken: role.claimToken,
    sessionId: registration.sessionId,
    secret: role.secret,
    generation: 3,
    reason: "session ended",
  });

  const asRole = { authorization: `Bearer ${role.secret}`, claim: role.claimToken };
  expect(seen).toEqual([
    { path: "GET /legion/v1/state", ...asRole },
    { path: "GET /legion/v1/issues/LEGION-208/record", ...asRole },
    {
      path: "GET /legion/v1/state",
      authorization: `Bearer ${controller.secret}`,
      claim: controller.claimToken,
    },
    { path: "GET /healthz", authorization: null, claim: null },
    { path: "POST /legion/v1/claims/exit", authorization: null, claim: null },
  ]);
});

test("a state from a daemon a release ahead parses without its unknown top-level and nested fields, and read_record reads the record out of it", async () => {
  const state = daemonFixture("state.json") as { issues: Record<string, unknown> };
  const record = state.issues["LEGION-208"] as Record<string, unknown>;
  const ahead = {
    ...state,
    runnerPools: [{ name: "gvisor", size: 4 }],
    issues: { ...state.issues, "LEGION-208": { ...record, reparentedAt: "2026-10-30T09:00:00Z" } },
  };
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: daemon((url) =>
      url.pathname === "/legion/v1/issues/LEGION-208/record"
        ? Response.json(ahead.issues["LEGION-208"])
        : Response.json(ahead)
    ).fetch,
  });
  const claim: ClaimCapability = {
    sessionID: "ses_implementer_208",
    tree: "LEGION-208",
    issue: "LEGION-208",
    role: "implementer",
    secret: "U2VjcmV0",
    claimToken: "legion-legion-legion-208-implementer",
    generation: 1,
  };

  await expect(client.state(READER)).resolves.toEqual(state as never);
  await expect(
    executePhaseOp(
      {
        daemon: client,
        claim,
        build: { name: "@sjawhar/pi-shared", version: "0.0.0", pluginContract: CONTRACT },
        handoffReport: async () => ({ commit: "a".repeat(40) }),
        branchHead: async () => {
          throw new Error("no branch-head lookup expected");
        },
      },
      { op: "read_record", issue: "LEGION-208" }
    )
  ).resolves.toEqual({ record });
});

test("posts every Stage 3 workflow request through its matching route", async () => {
  type WorkflowClient = {
    readonly grant: (body: object) => Promise<unknown>;
    readonly handoffComplete: (body: object) => Promise<unknown>;
    readonly issueStatus: (body: object) => Promise<unknown>;
    readonly freshSession: (body: object) => Promise<unknown>;
    readonly compact: (body: object) => Promise<unknown>;
    readonly stopAgent: (body: object) => Promise<unknown>;
    readonly retryAgent: (body: object) => Promise<unknown>;
    readonly suspendAgent: (body: object) => Promise<unknown>;
    readonly resumeAgent: (body: object) => Promise<unknown>;
    readonly issuePodUpdate: (body: object) => Promise<unknown>;
    readonly projectPause: (body: object) => Promise<unknown>;
    readonly projectResume: (body: object) => Promise<unknown>;
    readonly intakeReplay: (body: object) => Promise<unknown>;
    readonly intakeDiscard: (body: object) => Promise<unknown>;
    readonly gateRegister: (body: object) => Promise<unknown>;
    readonly waveRelease: (body: object) => Promise<unknown>;
    readonly phaseBackward: (body: object) => Promise<unknown>;
    readonly phaseRetry: (body: object) => Promise<unknown>;
    readonly signOff: (body: object) => Promise<unknown>;
    readonly childRerun: (body: object) => Promise<unknown>;
    readonly reviewAssign: (body: object) => Promise<unknown>;
    readonly planRegister: (body: object) => Promise<unknown>;
    readonly taskStop: (body: object) => Promise<unknown>;
  };
  const calls: ReadonlyArray<readonly [keyof WorkflowClient, string, object, string]> = [
    [
      "grant",
      "/legion/v1/grants",
      { sessionId: "ses_208", secret: CLAIM_SECRET, tree: "LEGION-208", issue: "LEGION-209" },
      "grant.json",
    ],
    [
      "handoffComplete",
      "/legion/v1/handoff/complete",
      {
        grantId: "grant-208",
        summary: "done",
        verdict: "",
        commit: "abc123",
        report: '{"head":"abc123"}',
      },
      "handoff-complete.json",
    ],
    [
      "handoffComplete",
      "/legion/v1/handoff/complete",
      {
        grantId: "grant-209",
        summary: "the proof is thin",
        verdict: "fail",
        commit: "abc123",
        report: '{"head":"abc123"}',
        returnTo: 1,
      },
      "handoff-complete.json",
    ],
    [
      "issueStatus",
      "/legion/v1/issues/status",
      { grantId: "grant-208", issue: "LEGION-208", status: "todo", expectedSequence: 10 },
      "issue-status.json",
    ],
    [
      "freshSession",
      "/legion/v1/claims/fresh-session",
      { grantId: "grant-208", issue: "LEGION-209", role: "implementer" },
      "fresh-session.json",
    ],
    [
      "compact",
      "/legion/v1/claims/compact",
      { grantId: "grant-208", issue: "LEGION-209", role: "implementer" },
      "compact.json",
    ],
    [
      "stopAgent",
      "/legion/v1/agents/stop",
      { grantId: "grant-208", issue: "LEGION-209", role: "implementer" },
      "agent-stop.json",
    ],
    [
      "retryAgent",
      "/legion/v1/agents/retry",
      { grantId: "grant-208", issue: "LEGION-209", role: "implementer" },
      "agent-retry.json",
    ],
    [
      "suspendAgent",
      "/legion/v1/agents/suspend",
      { grantId: "grant-208", issue: "LEGION-209", role: "implementer" },
      "agent-suspend.json",
    ],
    [
      "resumeAgent",
      "/legion/v1/agents/resume",
      { grantId: "grant-208", issue: "LEGION-209", role: "implementer" },
      "agent-resume.json",
    ],
    [
      "issuePodUpdate",
      "/legion/v1/issues/pod-update",
      { grantId: "grant-208", issue: "LEGION-209" },
      "issue-pod-update.json",
    ],
    [
      "projectPause",
      "/legion/v1/project/pause",
      { grantId: "grant-208", reason: "the model provider is refusing every turn" },
      "project-pause.json",
    ],
    ["projectResume", "/legion/v1/project/resume", { grantId: "grant-208" }, "project-resume.json"],
    [
      "intakeReplay",
      "/legion/v1/intake/replay",
      { grantId: "grant-208", giveUp: 41 },
      "intake-replay.json",
    ],
    [
      "intakeDiscard",
      "/legion/v1/intake/discard",
      {
        grantId: "grant-208",
        consumer: "legion-go-LEGION-dispatch",
        throughSeq: 6044896,
        reason: "the listener published a non-JSON body",
      },
      "intake-discard.json",
    ],
    [
      "gateRegister",
      "/legion/v1/gates/register",
      {
        grantId: "grant-208",
        issue: "LEGION-208",
        artifactId: "d2f1c6b4-8e07-4a53-9c1d-6b8f2e5a7093",
        version: 7,
      },
      "gate-register.json",
    ],
    [
      "gateRegister",
      "/legion/v1/gates/register",
      {
        grantId: "grant-208",
        issue: "LEGION-208",
        artifactId: "d2f1c6b4-8e07-4a53-9c1d-6b8f2e5a7093",
        version: 4,
        step: "spec",
        basisArtifactId: "6f4a2c8e-1b3d-4f5a-8c7e-9d0b1a2c3e4f",
        basisVersion: 3,
        reason: "LEGION-208's checks serve P2 of LEGION-100's approved spec.",
      },
      "gate-register.json",
    ],
    [
      "waveRelease",
      "/legion/v1/waves/release",
      { grantId: "grant-208", issues: ["LEGION-209"] },
      "wave-release.json",
    ],
    [
      "phaseBackward",
      "/legion/v1/phase/backward",
      { grantId: "grant-208", to: "implementing", reason: "test failed" },
      "phase-backward.json",
    ],
    [
      "phaseRetry",
      "/legion/v1/phase/retry",
      { grantId: "grant-208", issue: "LEGION-208", decision: "retry" },
      "phase-retry.json",
    ],
    [
      "signOff",
      "/legion/v1/signoff",
      { grantId: "grant-208", issue: "LEGION-208" },
      "signoff.json",
    ],
    [
      "childRerun",
      "/legion/v1/children/rerun",
      { grantId: "grant-208", issue: "LEGION-209" },
      "child-rerun.json",
    ],
    [
      "reviewAssign",
      "/legion/v1/reviews/assign",
      {
        grantId: "grant-208",
        issue: "LEGION-209",
        repo: "acme/widgets",
        pullRequest: 42,
        head: "51de000000000000000000000000000000000042",
      },
      "review-assign.json",
    ],
    [
      "planRegister",
      "/legion/v1/plans/register",
      {
        grantId: "grant-208",
        issue: "LEGION-209",
        artifactId: "8f14e45f-ceea-467f-a0e6-1d8b2f8c9d11",
        version: 4,
      },
      "plan-register.json",
    ],
    [
      "taskStop",
      "/legion/v1/tasks/stop",
      { grantId: "grant-208", issue: "LEGION-209", task: "a" },
      "task-stop.json",
    ],
  ];
  const { fetch, requests } = daemon((url) => {
    const call = calls.find(([, route]) => route === url.pathname);
    return Response.json(call === undefined ? { error: "no route" } : daemonFixture(call[3]));
  });
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch,
  }) as unknown as WorkflowClient;

  for (const [operation, route, body, fixture] of calls) {
    expect(client[operation], `${operation} is available`).toBeDefined();
    await expect(client[operation](body)).resolves.toEqual(daemonFixture(fixture));
    expect(requests.at(-1)).toEqual({
      method: "POST",
      url: `http://daemon.test${route}`,
      body,
    });
  }
});

test("pod release confirmations keep validated records separate from the warning header without retry", async () => {
  const records = daemonFixture("pod-release-confirmation.json");
  const input = {
    grantId: "grant-208",
    issue: "LEGION-208",
    podUid: "pod-a",
    reason: "The person answered the ask and lets the workspace go.",
    confirmedBy: "a person",
    source: "dispatch://ACME-1115/ask/7",
  };
  for (const warning of [undefined, "A recorded pause stop covers pod-a. Preserve its work."]) {
    const { fetch, requests } = daemon(() =>
      Response.json(
        { ...records, futureField: true },
        {
          headers:
            warning === undefined ? {} : { [legionApi.LEGION_POD_RELEASE_WARNING_HEADER]: warning },
        }
      )
    );
    const client = createLegionDaemonClient("http://daemon.test", {
      pluginContract: CONTRACT,
      fetch,
    });
    await expect(client.podReleaseConfirmation(input)).resolves.toEqual({ records, warning });
    expect(requests).toEqual([
      {
        method: "POST",
        url: "http://daemon.test/legion/v1/issues/pod-release-confirmation",
        body: input,
      },
    ]);
  }

  const headers = { [legionApi.LEGION_POD_RELEASE_WARNING_HEADER]: "Preserve its work." };
  const malformed = daemon(() =>
    Response.json({ ...records, confirmations: "not an array" }, { headers })
  );
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: malformed.fetch,
  });
  await expect(client.podReleaseConfirmation(input)).rejects.toBeInstanceOf(
    LegionDaemonContractError
  );
  expect(malformed.requests).toHaveLength(1);

  const refusing = daemon(() =>
    Response.json(
      { code: "POD_IN_TURN", error: "A role of LEGION-208 is in a turn. Nothing is recorded." },
      { status: 409, headers }
    )
  );
  const refused = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: refusing.fetch,
  });
  await expect(refused.podReleaseConfirmation(input)).rejects.toMatchObject({
    status: 409,
    code: "POD_IN_TURN",
    detail: "A role of LEGION-208 is in a turn. Nothing is recorded.",
  });
  expect(refusing.requests).toHaveLength(1);
});

test("register_plan's answer keeps each task's needs and the tasks its version added", async () => {
  const taken = {
    plan: {
      version: 2,
      added: ["b"],
      tasks: [
        { id: "a", steps: ["implementer", "reviewer"], needs: [] },
        {
          id: "b",
          steps: ["implementer", "reviewer"],
          needs: ["a"],
          running: [{ kind: "step", place: 1, role: "implementer" }],
        },
      ],
    },
  };
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: daemon(() => Response.json(taken)).fetch,
  });

  await expect(
    client.planRegister({
      grantId: "grant-208",
      issue: "LEGION-209",
      artifactId: "8f14e45f-ceea-467f-a0e6-1d8b2f8c9d11",
      version: 2,
    })
  ).resolves.toEqual(taken);
});

test("a workflow refusal surfaces its stable code and message", async () => {
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: daemon(() =>
      Response.json(
        { code: "GATE_UNAPPROVED", error: "the current spec version needs approval" },
        { status: 409 }
      )
    ).fetch,
  }) as unknown as {
    readonly gateRegister?: (body: object) => Promise<unknown>;
  };

  expect(client.gateRegister, "gateRegister is available").toBeDefined();
  if (client.gateRegister === undefined) return;
  const refused = await client
    .gateRegister({
      grantId: "grant-208",
      issue: "LEGION-208",
      artifactId: "d2f1c6b4-8e07-4a53-9c1d-6b8f2e5a7093",
      version: 7,
    })
    .catch((error: unknown) => error);
  expect(refused).toMatchObject({
    code: "GATE_UNAPPROVED",
    detail: "the current spec version needs approval",
    message:
      "POST /legion/v1/gates/register failed with 409 GATE_UNAPPROVED: the current spec version needs approval",
  });
});

test("reportDefect and withdrawDefect post the contract's requests to the defect routes and read the daemon's answers", async () => {
  const report = {
    grantId: "grant-208",
    issue: "LEGION-208",
    defect: "The merged widget drops its last row: `bun test widget` fails on row 12.",
    head: "3f2a9c41d0b7e6a85c1f4d2e9b0a7c6d5e4f3a2b",
    check: "c-after",
  };
  const withdrawal = {
    grantId: "grant-208",
    issue: "LEGION-208",
    defect: "41",
    reason: "The row the report names is the fixture's own, not the widget's.",
  };
  for (const [operation, route, body, answer] of [
    [
      "reportDefect",
      "/legion/v1/defects/report",
      report,
      { defect: "41", state: "recorded", nextChange: 4 },
    ],
    ["reportDefect", "/legion/v1/defects/report", report, { defect: "41", state: "same" }],
    ["reportDefect", "/legion/v1/defects/report", report, { defect: "41", state: "a_later_word" }],
    [
      "withdrawDefect",
      "/legion/v1/defects/withdraw",
      withdrawal,
      { defect: "41", state: "withdrawn" },
    ],
  ] as const) {
    const { fetch, requests } = daemon(() => Response.json(answer));
    const client = createLegionDaemonClient("http://daemon.test", {
      pluginContract: CONTRACT,
      fetch,
    }) as unknown as Record<string, ((body: object) => Promise<unknown>) | undefined>;
    const call = client[operation];
    expect(call, `${operation} is available`).toBeDefined();
    await expect(call?.(body)).resolves.toEqual(answer);
    expect(requests).toEqual([{ method: "POST", url: `http://daemon.test${route}`, body }]);
  }

  const unsent = daemon(() => Response.json({}));
  const guarded = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: unsent.fetch,
  }) as unknown as Record<string, ((body: object) => Promise<unknown>) | undefined>;
  for (const [operation, body] of [
    ["reportDefect", without(report, "head")],
    ["withdrawDefect", without(withdrawal, "reason")],
  ] as const) {
    await expect((async () => guarded[operation]?.(body))(), operation).rejects.toBeInstanceOf(
      z.ZodError
    );
  }
  expect(unsent.requests).toEqual([]);
});

test("a refused plan surfaces its code and every reason in its sentence", async () => {
  const error =
    "Legion refused this plan and recorded nothing: the plan has 2 tasks, and this release runs a plan of one task. This release of Legion does not carry it out yet.";
  const { fetch, requests } = daemon(() =>
    Response.json(
      {
        code: "PLAN_REFUSED",
        error,
        reasons: [
          {
            task: "",
            reason:
              "the plan has 2 tasks, and this release runs a plan of one task. This release of Legion does not carry it out yet.",
          },
        ],
      },
      { status: 409 }
    )
  );
  const refused = await createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch,
  })
    .planRegister({
      grantId: "grant-208",
      issue: "LEGION-209",
      artifactId: "8f14e45f-ceea-467f-a0e6-1d8b2f8c9d11",
      version: 5,
    })
    .catch((caught: unknown) => caught);
  expect(refused).toMatchObject({ status: 409, code: "PLAN_REFUSED", detail: error });
  expect(requests).toHaveLength(1);
});

test("a completion naming returnTo without the verdict fail is refused before it goes", async () => {
  const { fetch, requests } = daemon(() => Response.json({}));
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch,
  });
  for (const verdict of ["pass", ""]) {
    const refused = await (async () =>
      client.handoffComplete({ grantId: "grant-209", summary: "done", verdict, returnTo: 1 }))()
      .then(() => undefined)
      .catch((caught: unknown) => caught);
    expect(refused, `verdict ${JSON.stringify(verdict)} with returnTo`).toBeInstanceOf(Error);
  }
  expect(requests).toHaveLength(0);
});
test("a refused pause and a refused resume surface the daemon's code and sentence from its goldens", async () => {
  const refusals = [
    ["projectPause", "project-pause-refused.json", "PROJECT_ALREADY_PAUSED"],
    ["projectPause", "project-pause-unavailable.json", "PAUSE_UNAVAILABLE"],
    ["projectResume", "project-resume-refused.json", "PROJECT_NOT_PAUSED"],
  ] as const;
  for (const [operation, fixture, code] of refusals) {
    const refusal = daemonFixture(fixture);
    const client = createLegionDaemonClient("http://daemon.test", {
      pluginContract: CONTRACT,
      fetch: daemon(() => Response.json(refusal, { status: 409 })).fetch,
    });
    const refused = await (operation === "projectPause"
      ? client.projectPause({ grantId: "grant-208", reason: "the provider is down" })
      : client.projectResume({ grantId: "grant-208" })
    ).catch((error: unknown) => error);
    expect(refused, fixture).toBeInstanceOf(LegionDaemonApiError);
    expect(refused, fixture).toMatchObject({ status: 409, code, detail: refusal.error });
  }

  const { fetch, requests } = daemon(() => Response.json(daemonFixture("project-pause.json")));
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch,
  });
  expect(() => client.projectPause({ grantId: "grant-208", reason: "" })).toThrow();
  expect(requests).toEqual([]);
});

test("a give-up selection of both forms or neither, and a discard with no reason, are refused before any request", () => {
  const { fetch, requests } = daemon(() => Response.json(daemonFixture("intake-replay.json")));
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch,
  });
  const both = {
    grantId: "grant-208",
    giveUp: 41,
    consumer: "legion-go-LEGION-dispatch",
    throughSeq: 6044896,
  };
  expect(() => client.intakeReplay(both as never)).toThrow();
  expect(() => client.intakeReplay({ grantId: "grant-208" } as never)).toThrow();
  expect(() => client.intakeDiscard({ grantId: "grant-208", giveUp: 41, reason: "" })).toThrow();
  expect(requests).toEqual([]);
});

test("a status write with no expectedSequence, or one below 1, is refused before any request", () => {
  const { fetch, requests } = daemon(() => Response.json(daemonFixture("issue-status.json")));
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch,
  });
  const write = { grantId: "grant-208", issue: "LEGION-208", status: "todo" } as const;
  expect(() => client.issueStatus(write as never)).toThrow();
  expect(() => client.issueStatus({ ...write, expectedSequence: 0 })).toThrow();
  expect(requests).toEqual([]);
});

test("a controller registers on the claim route with its capability and reads the controller's answer", async () => {
  const issued = daemonFixture("register-controller.json");
  const { fetch, requests } = daemon(() => Response.json(issued));
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch,
  });
  const controllerCapability = fixtureSecret("ctl");
  const capability = { ...registration, bootToken: controllerCapability };

  await expect(client.registerController(capability)).resolves.toEqual(issued as never);
  expect(requests).toEqual([
    { method: "POST", url: "http://daemon.test/legion/v1/claims/register", body: capability },
  ]);
  const claimAnswer = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: daemon(() => Response.json(daemonFixture("register.json"))).fetch,
  });
  await expect(claimAnswer.registerController(capability)).rejects.toBeInstanceOf(
    LegionDaemonContractError
  );
  await expect(
    createLegionDaemonClient("http://daemon.test", { pluginContract: CONTRACT, fetch }).register(
      registration
    )
  ).rejects.toBeInstanceOf(LegionDaemonContractError);
});

test("the registered controller mints its grant with the session form that names no tree", async () => {
  const { fetch, requests } = daemon(() => Response.json(daemonFixture("grant.json")));
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch,
  });
  const registrationSecret = fixtureSecret("reg");

  await expect(
    client.controllerGrant({ sessionId: "ses_controller", secret: registrationSecret })
  ).resolves.toEqual(daemonFixture("grant.json") as never);
  expect(requests).toEqual([
    {
      method: "POST",
      url: "http://daemon.test/legion/v1/grants",
      body: { sessionId: "ses_controller", secret: registrationSecret },
    },
  ]);
});

test("the registration, the grant and the handoff completion are read whole when each carries a key no schema names, and the key is not in the value", async () => {
  const registered = daemonFixture("register.json");
  const granted = daemonFixture("grant.json");
  const completed = daemonFixture("handoff-complete.json");
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: daemon((url) => {
      if (url.pathname === "/legion/v1/claims/register")
        return Response.json({ ...registered, roleTokens: { reviewer: "t" } });
      if (url.pathname === "/legion/v1/grants") return Response.json({ ...granted, scope: "repo" });
      return Response.json({ ...completed, mergeQueuePosition: 2 });
    }).fetch,
  });

  const claim = await client.register(registration);
  expect(claim).toEqual(registered as never);
  expect(claim).not.toHaveProperty("roleTokens");

  const grant = await client.grant({
    sessionId: "ses_208",
    secret: CLAIM_SECRET,
    tree: "LEGION-208",
    issue: "LEGION-209",
  });
  expect(grant).toEqual(granted as never);
  expect(grant).not.toHaveProperty("scope");

  const completion = await client.handoffComplete({
    grantId: "grant-208",
    summary: "done",
    verdict: "",
    commit: "abc123",
    report: '{"head":"abc123"}',
  });
  expect(completion).toEqual(completed as never);
  expect(completion).not.toHaveProperty("mergeQueuePosition");
});

test("a body that drops a field the plugin reads, or carries one of a type the contract does not describe, is refused by the path of the field that is wrong", async () => {
  const state = daemonFixture("state.json");
  const issues = state.issues as Record<string, Record<string, unknown>>;

  const dropped = await createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: daemon(() => Response.json(without(state, "issues"))).fetch,
  })
    .state(READER)
    .catch((error: unknown) => error);
  expect(dropped).toBeInstanceOf(LegionDaemonContractError);
  expect((dropped as Error).message).toContain("issues");

  const mistyped = await createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: daemon(() =>
      Response.json({
        ...state,
        issues: { ...issues, "LEGION-208": { ...issues["LEGION-208"], generation: "three" } },
      })
    ).fetch,
  })
    .state(READER)
    .catch((error: unknown) => error);
  expect(mistyped).toBeInstanceOf(LegionDaemonContractError);
  expect((mistyped as Error).message).toContain("issues.LEGION-208.generation");
});

function refusing(status: number, code: string): LegionDaemonClient {
  return createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: daemon(() =>
      Response.json(
        { code, error: "Dispatch refused the write", retryAfterSeconds: 30 },
        { status }
      )
    ).fetch,
  });
}

test("a 409 refusal keeps its stable code through a key no schema names", async () => {
  const refused = await refusing(409, "GATE_UNAPPROVED")
    .state(READER)
    .catch((error: unknown) => error);

  expect(refused).toBeInstanceOf(LegionDaemonApiError);
  expect(refused).toMatchObject({
    status: 409,
    code: "GATE_UNAPPROVED",
    detail: "Dispatch refused the write",
  });
});

test("a refusal of a stale request is shown with its code and sentence after one request, and is never retried", async () => {
  type Refusable = Record<
    "signOff" | "gateRegister" | "phaseBackward" | "phaseRetry" | "rootClose",
    (body: object) => Promise<unknown>
  >;
  const rows: ReadonlyArray<{
    readonly code: string;
    readonly operation: keyof Refusable;
    readonly retriedAs?: string;
    readonly route: string;
    readonly body: object;
    readonly sentence: string;
  }> = [
    {
      code: "SIGNOFF_STALE_GENERATION",
      operation: "signOff",
      retriedAs: "sign_off",
      route: "/legion/v1/signoff",
      body: { grantId: "grant-208", issue: "LEGION-208" },
      sentence:
        "the sign-off was asked for generation 1 of LEGION-208, and LEGION-208 is on generation 2 now. Read the issue again before you sign it off. This sign-off changed nothing.",
    },
    {
      code: "SIGNOFF_STALE_ENTRY",
      operation: "signOff",
      retriedAs: "sign_off",
      route: "/legion/v1/signoff",
      body: { grantId: "grant-208", issue: "LEGION-208" },
      sentence:
        "the sign-off was asked of run 1 of the step at place 2 of task a of LEGION-208, and LEGION-208 stands at run 2 of the step at place 2 of task a now. Read the evidence of the run that stands before you sign it off. This sign-off changed nothing.",
    },
    {
      code: "BACKWARD_STALE_GENERATION",
      operation: "phaseBackward",
      route: "/legion/v1/phase/backward",
      body: {
        grantId: "grant-208",
        issue: "LEGION-208",
        to: "implementing",
        reason: "the review found no test of the refusal",
      },
      sentence:
        "the backward move was asked for generation 1 of LEGION-208, and LEGION-208 is on generation 2 now. Read the issue again before you move it back. This move changed nothing.",
    },
    {
      code: "BACKWARD_STALE_ENTRY",
      operation: "phaseBackward",
      route: "/legion/v1/phase/backward",
      body: {
        grantId: "grant-208",
        issue: "LEGION-208",
        to: "implementing",
        reason: "the review found no test of the refusal",
      },
      sentence:
        "the backward move was asked of run 1 of the step at place 2 of task a of LEGION-208, and LEGION-208 stands at no run of a step now. Read the run that stands before you move it back. This move changed nothing.",
    },
    {
      code: "RETRY_STALE_GENERATION",
      operation: "phaseRetry",
      route: "/legion/v1/phase/retry",
      body: { grantId: "grant-208", issue: "LEGION-208", decision: "retry" },
      sentence:
        "the retry_or_escalate was asked for generation 1 of LEGION-208, and LEGION-208 is on generation 2 now. Read the issue again before you decide its hold. This decision changed nothing.",
    },
    {
      code: "CLOSE_STALE_GENERATION",
      operation: "rootClose",
      route: "/legion/v1/roots/close",
      body: { grantId: "grant-208", issue: "LEGION-208", reason: "the work is done elsewhere" },
      sentence:
        "the close was asked for generation 1 of LEGION-208, and LEGION-208 is on generation 2 now. Read the root again before you close it. This close changed nothing.",
    },
    {
      code: "GATE_STALE_GENERATION",
      operation: "gateRegister",
      retriedAs: "register_gate",
      route: "/legion/v1/gates/register",
      body: {
        grantId: "grant-208",
        issue: "LEGION-208",
        artifactId: "d2f1c6b4-8e07-4a53-9c1d-6b8f2e5a7093",
        version: 7,
      },
      sentence:
        "the registration was asked for generation 1 of LEGION-208, and LEGION-208 is on generation 2 now. Register the document again for the run that stands. This registration changed nothing.",
    },
  ];

  for (const { code, operation, retriedAs, route, body, sentence } of rows) {
    const { fetch, requests } = daemon(() =>
      Response.json({ code, error: sentence }, { status: 409 })
    );
    const client = createLegionDaemonClient("http://daemon.test", {
      pluginContract: CONTRACT,
      fetch,
    }) as unknown as Refusable;
    let clock = 0;
    const waits: number[] = [];
    const send = () => client[operation](body);
    const refused = await (retriedAs === undefined
      ? send()
      : retryWhileDaemonRestarts(retriedAs, send, {
          now: () => clock,
          sleep: async (ms: number) => {
            waits.push(ms);
            clock += ms;
          },
        })
    ).catch((error: unknown) => error);

    expect(refused, code).toBeInstanceOf(LegionDaemonApiError);
    expect(refused, code).toMatchObject({ status: 409, code, detail: sentence });
    expect(daemonUnreachable(refused), code).toBeUndefined();
    expect(requests, code).toEqual([{ method: "POST", url: `http://daemon.test${route}`, body }]);
    expect(waits, code).toEqual([]);
    expect(toolFailure(refused), code).toEqual({
      content: [{ type: "text", text: `POST ${route} failed with 409 ${code}: ${sentence}` }],
      details: {},
      isError: true,
    });
  }
});

test("a 502 refusal keeps its stable code through a key no schema names, and is the daemon's own answer, which is handed back rather than retried for ten minutes", async () => {
  const client = refusing(502, "DISPATCH_FAILED");
  const refused = await client.state(READER).catch((error: unknown) => error);

  expect(refused).toBeInstanceOf(LegionDaemonApiError);
  expect(refused).toMatchObject({ status: 502, code: "DISPATCH_FAILED" });
  expect(daemonUnreachable(refused)).toBeUndefined();
  let clock = 0;
  const waits: number[] = [];
  let attempts = 0;
  const retried = await retryWhileDaemonRestarts(
    "read the state",
    async () => {
      attempts += 1;
      return client.state(READER);
    },
    {
      now: () => clock,
      sleep: async (ms: number) => {
        waits.push(ms);
        clock += ms;
      },
    }
  ).catch((error: unknown) => error);
  expect(retried).toBeInstanceOf(LegionDaemonApiError);
  expect(retried).toMatchObject({ status: 502, code: "DISPATCH_FAILED" });
  expect(attempts).toBe(1);
  expect(waits).toEqual([]);
});

function behindAProxy(status: number): { client: LegionDaemonClient; attempts: () => number } {
  let attempts = 0;
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: (async (_input, _init) => {
      attempts += 1;
      return attempts === 1
        ? new Response(`<html>${status}</html>`, {
            status,
            headers: { "Content-Type": "text/html" },
          })
        : Response.json(
            { code: "GATE_UNAPPROVED", error: "the gate is not approved" },
            { status: 409 }
          );
    }) as typeof fetch,
  });
  return { client, attempts: () => attempts };
}

test.each([
  [408, "dropped"],
  [429, "refused"],
  [500, "dropped"],
  [502, "dropped"],
  [503, "dropped"],
  [504, "dropped"],
] as const)(
  "a proxy's page answering %i is an outage the restart retry waits out, %s",
  async (status, reading) => {
    const { client, attempts } = behindAProxy(status);
    const first = await client.state(READER).catch((error: unknown) => error);
    expect(first).toMatchObject({ status, code: undefined, refusalShape: false });
    expect(daemonUnreachable(first)).toBe(reading);

    const proxied = behindAProxy(status);
    let clock = 0;
    const refused = (await retryWhileDaemonRestarts(
      "handoff_complete",
      () => proxied.client.state(READER),
      {
        now: () => clock,
        sleep: async (ms: number) => {
          clock += ms;
        },
      }
    ).catch((error: unknown) => error)) as LegionDaemonApiError;
    expect(attempts()).toBe(1);
    expect(proxied.attempts()).toBe(2);
    expect(refused).toMatchObject({ status: 409, code: "GATE_UNAPPROVED" });
    expect(refused.message.includes("may have been applied")).toBe(reading === "dropped");
  }
);

test.each([408, 429, 500, 502, 503, 504])(
  "the daemon's own refusal answering %i with no code is its answer, handed back at once",
  async (status) => {
    const sentence = "the daemon keeps no release records";
    let attempts = 0;
    const client = createLegionDaemonClient("http://daemon.test", {
      pluginContract: CONTRACT,
      fetch: (async (_input, _init) => {
        attempts += 1;
        return Response.json({ error: sentence }, { status });
      }) as typeof fetch,
    });
    const first = await client.state(READER).catch((error: unknown) => error);
    expect(first).toBeInstanceOf(LegionDaemonApiError);
    expect(first).toMatchObject({ status, code: undefined, detail: sentence, refusalShape: true });
    expect(daemonUnreachable(first)).toBeUndefined();

    attempts = 0;
    let clock = 0;
    const waits: number[] = [];
    const told: string[] = [];
    const refused = await retryWhileDaemonRestarts("handoff_complete", () => client.state(READER), {
      now: () => clock,
      sleep: async (ms: number) => {
        waits.push(ms);
        clock += ms;
      },
      onRetrying: (message) => told.push(message),
    }).catch((error: unknown) => error);
    expect(refused).toBeInstanceOf(LegionDaemonApiError);
    expect(refused).toMatchObject({ status, code: undefined, detail: sentence });
    expect((refused as Error).message).not.toContain("unreachable");
    expect(attempts).toBe(1);
    expect(waits).toEqual([]);
    expect(told).toEqual([]);
  }
);

test("a coded refusal of an outage's status and a 4xx with no code are the daemon's answer, and a page whose status is no outage is not retried", () => {
  for (const [status, code, refusalShape] of [
    [500, "STORE_FAILED", true],
    [503, "PAUSE_UNAVAILABLE", true],
    [429, "SOME_CODE", true],
    [404, undefined, true],
    [409, undefined, true],
    [404, undefined, false],
  ] as const) {
    const refusal = new LegionDaemonApiError(
      "POST",
      "/legion/v1/x",
      status,
      code,
      "refused",
      refusalShape,
      0
    );
    expect([status, refusalShape, daemonUnreachable(refusal)]).toEqual([
      status,
      refusalShape,
      undefined,
    ]);
  }
});

const readyInput: ReadyInput = LegionReadyRequest.parse(daemonFixture("ready.json"));

test.each([
  ["5", [5_000, 5_000]],
  ["120", [30_000, 30_000]],
  ["0", [1_000, 1_000]],
  [undefined, [1_000, 1_000]],
] as const)(
  "a ready answered 429 with Retry-After %p waits %p between its attempts",
  async (asked, waited) => {
    let attempts = 0;
    const client = createLegionDaemonClient("http://daemon.test", {
      pluginContract: CONTRACT,
      fetch: (async (_input, _init) => {
        attempts += 1;
        if (attempts === 3) return new Response(null, { status: 204 });
        return new Response("<html>429 Too Many Requests</html>", {
          status: 429,
          headers: asked === undefined ? {} : { "Retry-After": asked },
        });
      }) as typeof fetch,
    });
    const first = await client.ready(readyInput).catch((error: unknown) => error);
    expect(first).toMatchObject({
      status: 429,
      retryAfterMs: asked === undefined ? 0 : Number(asked) * 1_000,
    });

    attempts = 0;
    const waits: number[] = [];
    await callReadyWithRetry(
      "claims/ready",
      () => client.ready(readyInput),
      { log: () => undefined },
      async (ms) => {
        waits.push(ms);
      }
    );
    expect(attempts).toBe(3);
    expect(waits).toEqual([...waited]);
  }
);

function stating(body: unknown, contract: number | undefined, status = 200): typeof fetch {
  return (async (_input, _init) =>
    new Response(JSON.stringify(body), {
      status,
      headers: {
        "Content-Type": "application/json",
        ...(contract === undefined ? {} : { "Legion-Daemon-Contract": String(contract) }),
      },
    })) as typeof fetch;
}

const PARED_STATE = {
  daemon: { project: "legion" },
  issues: { "LEGION-208": { phase: "implementing" } },
};

test("an answer with every field no plugin code reads left out is read whole", async () => {
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: stating(PARED_STATE, CONTRACT),
  });

  await expect(client.state(READER)).resolves.toEqual(PARED_STATE as never);

  const record = { phase: "done", check: { role: "tester", looks: 2, last: false } };
  const reading = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: stating(record, CONTRACT),
  });
  await expect(reading.record("LEGION-208", { reader: READER })).resolves.toEqual(record as never);

  const healthy = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: stating({ project: "legion" }, CONTRACT),
  });
  await expect(healthy.health()).resolves.toEqual({ project: "legion" });
});

test("an answer whose field carries a type the contract does not describe is refused", async () => {
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: stating({ ...PARED_STATE, issues: { "LEGION-208": { phase: 7 } } }, CONTRACT),
  });

  const refused = await client.state(READER).catch((error: unknown) => error);
  expect(refused).toBeInstanceOf(LegionDaemonContractError);
  expect((refused as Error).message).toContain("issues.LEGION-208.phase");
  expect((refused as Error).message).toContain(
    "answered 200 with a body the daemon API contract does not describe"
  );
});

async function refusalFrom(daemonContract: number | undefined): Promise<Error> {
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: stating({ daemon: { project: "legion" }, secret: BODY_SECRET }, daemonContract),
  });
  return (await client.state(READER).catch((error: unknown) => error)) as Error;
}

const BODY_SECRET = fixtureSecret("body");

test("a refusal from a build below the daemon says the process waits for its replacement", async () => {
  const refused = await refusalFrom(CONTRACT + 1);

  expect(refused).toBeInstanceOf(LegionDaemonContractError);
  expect(refused.message).toContain("issues");
  expect(refused.message).toContain(`This build speaks daemon API contract ${CONTRACT}.`);
  expect(refused.message).toContain(`The daemon speaks ${CONTRACT + 1}.`);
  expect(refused.message).toContain(
    "This process is behind the daemon and waits for its replacement."
  );
  expect(refused.message).not.toContain(BODY_SECRET);
});

test("a refusal from a build above the daemon says the daemon is older than this build", async () => {
  const refused = await refusalFrom(CONTRACT - 1);

  expect(refused).toBeInstanceOf(LegionDaemonContractError);
  expect(refused.message).toContain(`This build speaks daemon API contract ${CONTRACT}.`);
  expect(refused.message).toContain(`The daemon speaks ${CONTRACT - 1}.`);
  expect(refused.message).toContain("The daemon is older than this build.");
  expect(refused.message).not.toContain("waits for its replacement");
  expect(refused.message).not.toContain(BODY_SECRET);
});

test("a refusal of an answer carrying no contract says the daemon stated none", async () => {
  const refused = await refusalFrom(undefined);

  expect(refused).toBeInstanceOf(LegionDaemonContractError);
  expect(refused.message).toContain(`This build speaks daemon API contract ${CONTRACT}.`);
  expect(refused.message).toContain(
    "The daemon stated no contract, so this build cannot say which side is behind."
  );
  expect(refused.message).not.toContain(BODY_SECRET);
});

test("a non-success answer that is not the daemon's refusal names both contracts and the body's length and quotes no part of it", async () => {
  const page = `<html>\n503 Service Unavailable</html>${"x".repeat(4000)}${BODY_SECRET}`;
  const proxied = (daemonContract: number, body = page): LegionDaemonClient =>
    createLegionDaemonClient("http://daemon.test", {
      pluginContract: CONTRACT,
      fetch: (async (_input, _init) =>
        new Response(body, {
          status: 503,
          headers: {
            "Content-Type": "text/html",
            "Legion-Daemon-Contract": String(daemonContract),
          },
        })) as typeof fetch,
    });

  const behind = await proxied(CONTRACT + 1)
    .state(READER)
    .catch((error: unknown) => error);
  expect(behind).toBeInstanceOf(LegionDaemonApiError);
  expect(behind).toMatchObject({ status: 503, code: undefined, refusalShape: false });
  expect(daemonUnreachable(behind)).toBe("dropped");
  const detail = (behind as LegionDaemonApiError).detail;
  expect(detail).toContain(`This build speaks daemon API contract ${CONTRACT}.`);
  expect(detail).toContain(`The daemon speaks ${CONTRACT + 1}.`);
  expect(detail).toContain("This process is behind the daemon and waits for its replacement.");
  expect(detail).toContain(`${new TextEncoder().encode(page).length} bytes`);
  expect(detail).toContain("not the daemon's refusal shape");
  expect(detail).not.toContain("<html>");
  expect(detail).not.toContain("Service Unavailable");
  expect(detail).not.toContain("x".repeat(8));
  expect(detail).not.toContain(BODY_SECRET);
  expect((behind as LegionDaemonApiError).message).not.toContain("\n");
  expect((behind as LegionDaemonApiError).message.length).toBeLessThan(400);

  const ahead = await proxied(CONTRACT - 1)
    .state(READER)
    .catch((error: unknown) => error);
  expect(ahead).toBeInstanceOf(LegionDaemonApiError);
  expect(ahead).toMatchObject({ status: 503, code: undefined });
  expect((ahead as LegionDaemonApiError).detail).toContain(`The daemon speaks ${CONTRACT - 1}.`);
  expect((ahead as LegionDaemonApiError).detail).toContain("The daemon is older than this build.");
  expect((ahead as LegionDaemonApiError).detail).not.toContain("waits for its replacement");
  expect((ahead as LegionDaemonApiError).detail).not.toContain(BODY_SECRET);

  const bare = `${"a".repeat(180)}${BODY_SECRET}`;
  const word = await proxied(CONTRACT + 1, bare)
    .state(READER)
    .catch((error: unknown) => error);
  expect(word).toBeInstanceOf(LegionDaemonApiError);
  const wordDetail = (word as LegionDaemonApiError).detail;
  expect(wordDetail).toContain(`a body of ${new TextEncoder().encode(bare).length} bytes`);
  expect(wordDetail).not.toContain("a".repeat(8));
  expect(wordDetail).not.toContain(BODY_SECRET);
});

test("a refusal raised on the retry of a dropped attempt says the earlier attempt may have been applied", async () => {
  let attempts = 0;
  const restarting = (async (_input, _init) => {
    attempts += 1;
    if (attempts === 1) throw new TypeError("fetch failed");
    return new Response(JSON.stringify({ daemon: { project: "legion" }, secret: BODY_SECRET }), {
      status: 200,
      headers: {
        "Content-Type": "application/json",
        "Legion-Daemon-Contract": String(CONTRACT + 1),
      },
    });
  }) as typeof fetch;
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: restarting,
  });

  let clock = 0;
  const refused = (await retryWhileDaemonRestarts("handoff_complete", () => client.state(READER), {
    now: () => clock,
    sleep: async (ms: number) => {
      clock += ms;
    },
  }).catch((error: unknown) => error)) as Error;

  expect(refused).toBeInstanceOf(LegionDaemonContractError);
  expect(attempts).toBe(2);
  expect(refused.message).toContain(
    "an earlier attempt of handoff_complete lost its connection before the daemon answered, and may have been applied: read_record of your own issue says whether it landed"
  );
  expect(refused.message).toContain(
    "This process is behind the daemon and waits for its replacement."
  );
  expect(refused.message).not.toContain(BODY_SECRET);
});

test("every request states this build's contract, a GET included", async () => {
  const stated: { readonly method: string; readonly contract: string | null }[] = [];
  const recording = (async (input, init) => {
    stated.push({
      method: init?.method ?? "GET",
      contract: new Headers(init?.headers).get("Legion-Plugin-Contract"),
    });
    const url = new URL(input.toString());
    if (url.pathname === "/legion/v1/state") return Response.json(PARED_STATE);
    if (url.pathname === "/healthz") return Response.json({ project: "legion" });
    if (url.pathname.endsWith("/record")) return Response.json({ phase: "implementing" });
    return new Response(null, { status: 204 });
  }) as typeof fetch;
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: recording,
  });

  await client.state(READER);
  await client.record("LEGION-208", { reader: READER });
  await client.health();
  await client.daemonContract();
  await client.exit({
    claimToken: "legion-legion-legion-208-architect",
    sessionId: "ses_architect_208",
    secret: CLAIM_SECRET,
    generation: 3,
    reason: "session ended",
  });

  expect(stated).toEqual([
    { method: "GET", contract: String(CONTRACT) },
    { method: "GET", contract: String(CONTRACT) },
    { method: "GET", contract: String(CONTRACT) },
    { method: "GET", contract: String(CONTRACT) },
    { method: "POST", contract: String(CONTRACT) },
  ]);
});

test("a record read encodes the claim query and omits it when no claim is given", async () => {
  const requests: string[] = [];
  const recording = (async (input) => {
    requests.push(input.toString());
    return Response.json({ phase: "implementing" });
  }) as typeof fetch;
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: recording,
  });
  const claim = "claim/208 +?&=";

  await client.record("LEGION/208", { reader: READER, claim });
  await client.record("LEGION/208", { reader: READER });

  expect(requests).toEqual([
    `http://daemon.test/legion/v1/issues/LEGION%2F208/record?claim=${encodeURIComponent(claim)}`,
    "http://daemon.test/legion/v1/issues/LEGION%2F208/record",
  ]);
});

test("a record read answers undefined for RECORD_NOT_FOUND and throws for every other refusal", async () => {
  const absent = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: stating(
      { code: "RECORD_NOT_FOUND", error: "The daemon has no record for LEGION-404" },
      CONTRACT,
      404
    ),
  });
  await expect(absent.record("LEGION-404", { reader: READER })).resolves.toBeUndefined();

  const otherCode = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: stating({ code: "ISSUE_NOT_FOUND", error: "no such issue" }, CONTRACT, 404),
  });
  await expect(otherCode.record("LEGION-404", { reader: READER })).rejects.toBeInstanceOf(
    LegionDaemonApiError
  );

  const refused = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: stating({ error: "the daemon is restarting" }, CONTRACT, 503),
  });
  await expect(refused.record("LEGION-208", { reader: READER })).rejects.toBeInstanceOf(
    LegionDaemonApiError
  );

  const unreadable = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: stating({ status: "ok" }, CONTRACT),
  });
  await expect(unreadable.record("LEGION-208", { reader: READER })).rejects.toBeInstanceOf(
    LegionDaemonContractError
  );
});

test("the daemon's contract is read from the header, and no body is parsed", async () => {
  const requests: string[] = [];
  const unreadable = (async (input) => {
    requests.push(new URL(input.toString()).pathname);
    return new Response("this is no JSON body", {
      status: 200,
      headers: { "Legion-Daemon-Contract": "61" },
    });
  }) as typeof fetch;
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: unreadable,
  });

  await expect(client.daemonContract()).resolves.toBe(61);
  expect(requests).toEqual(["/healthz"]);
  await expect(client.health()).rejects.toBeInstanceOf(LegionDaemonContractError);

  const silent = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: stating({ project: "legion" }, undefined),
  });
  await expect(silent.daemonContract()).resolves.toBeUndefined();
});

function once<T>(compute: () => T): () => T {
  let held: { readonly value: T } | undefined;
  return () => {
    held ??= { value: compute() };
    return held.value;
  };
}

const PARSE_HELPERS: Record<string, true> = {
  read: true,
  readWithHeaders: true,
  post: true,
  acknowledge: true,
  parseBody: true,
};

interface ParseSite {
  readonly schema: string | undefined;
  readonly route: string | undefined;
  readonly where: string;
}

function literalPath(node: ts.Expression | undefined): string | undefined {
  if (node === undefined) return undefined;
  if (ts.isStringLiteral(node) || ts.isNoSubstitutionTemplateLiteral(node)) return node.text;
  if (ts.isTemplateExpression(node)) {
    return node.templateSpans.reduce(
      (text, span) => `${text}{}${span.literal.text}`,
      node.head.text
    );
  }
  return undefined;
}

function literalMethod(node: ts.Expression | undefined): string | undefined {
  if (node === undefined || !ts.isStringLiteral(node)) return undefined;
  return node.text === "GET" || node.text === "POST" ? node.text : undefined;
}

function schemaIdentifier(node: ts.Expression | undefined): string | undefined {
  return node !== undefined && ts.isIdentifier(node) ? node.text : undefined;
}

function siteOfCall(
  helper: string,
  args: ts.NodeArray<ts.Expression>,
  where: string
): ParseSite | string {
  if (helper === "parseBody") {
    const schema = schemaIdentifier(args.at(0));
    return schema === undefined
      ? `${where}: the schema this parseBody call names is no plain identifier`
      : { schema, route: undefined, where };
  }
  if (helper === "acknowledge") {
    const route = literalPath(args.at(0));
    return route === undefined
      ? `${where}: this acknowledge call's path is no literal this census can read`
      : { schema: undefined, route: `POST ${route}`, where };
  }
  const method = helper === "post" ? "POST" : literalMethod(args.at(0));
  const route = literalPath(args.at(helper === "post" ? 0 : 1));
  const schema = schemaIdentifier(args.at(2));
  if (method === undefined) {
    return `${where}: this read call's method is no "GET" or "POST" literal`;
  }
  if (route === undefined) {
    return `${where}: this ${helper} call's path is no literal this census can read`;
  }
  if (schema === undefined) {
    return `${where}: the schema this ${helper} call names is no plain identifier`;
  }
  return { schema, route: `${method} ${route}`, where };
}

function parseSites(source: ts.SourceFile): {
  readonly sites: readonly ParseSite[];
  readonly problems: readonly string[];
} {
  const sites: ParseSite[] = [];
  const problems: string[] = [];
  const visit = (node: ts.Node, insideHelper: boolean): void => {
    const declaresHelper =
      (ts.isVariableDeclaration(node) || ts.isFunctionDeclaration(node)) &&
      node.name !== undefined &&
      ts.isIdentifier(node.name) &&
      PARSE_HELPERS[node.name.text] === true;
    const inside = insideHelper || declaresHelper;
    if (
      !inside &&
      ts.isCallExpression(node) &&
      ts.isIdentifier(node.expression) &&
      PARSE_HELPERS[node.expression.text] === true
    ) {
      const line = source.getLineAndCharacterOfPosition(node.getStart(source)).line + 1;
      const read = siteOfCall(node.expression.text, node.arguments, `daemon-client.ts:${line}`);
      if (typeof read === "string") problems.push(read);
      else sites.push(read);
    }
    ts.forEachChild(node, (child) => visit(child, inside));
  };
  visit(source, false);
  return { sites, problems };
}

interface ClientAnswer {
  readonly label: string;
  readonly where: string;
  readonly noBody: boolean;
  readonly routes: readonly string[];
}

function clientAnswers(sites: readonly ParseSite[]): ClientAnswer[] {
  const bySchema = new Map<string, { routes: Set<string>; where: string }>();
  const acknowledged = new Set<string>();
  let acknowledgedAt = "";
  for (const site of sites) {
    if (site.schema === undefined) {
      if (site.route !== undefined) acknowledged.add(site.route);
      if (acknowledgedAt === "") acknowledgedAt = site.where;
      continue;
    }
    const group = bySchema.get(site.schema) ?? { routes: new Set<string>(), where: site.where };
    if (site.route !== undefined) group.routes.add(site.route);
    bySchema.set(site.schema, group);
  }
  const answers = [...bySchema].map(([schema, group]) => ({
    label: schema,
    where: group.where,
    noBody: false,
    routes: [...group.routes].sort(),
  }));
  if (acknowledged.size > 0) {
    answers.push({
      label: "the acknowledge sites, which parse no schema",
      where: acknowledgedAt,
      noBody: true,
      routes: [...acknowledged].sort(),
    });
  }
  return answers;
}

function answerKey(noBody: boolean, routes: readonly string[]): string {
  const named = routes.map((route) => route.replace(/\{[^}]*\}/g, "{}")).sort();
  return `${noBody ? "no body" : "a body"} on ${named.length === 0 ? "no route" : named.join(", ")}`;
}

const DAEMON_API_FIXTURES = path.resolve(import.meta.dir, "../../contracts/fixtures/daemon-api");

const clientSource = once(() => {
  const file = path.resolve(import.meta.dir, "daemon-client.ts");
  return ts.createSourceFile(file, readFileSync(file, "utf8"), ts.ScriptTarget.Latest, true);
});

const clientParseSites = once(() => parseSites(clientSource()));

function tableMismatches(fixtureDir: string): string[] {
  const rows = daemonApiRecords(fixtureDir).answers;
  const unmatched = new Map<string, AnswerRow[]>();
  for (const row of rows) {
    const key = answerKey(row.noBody, row.routes);
    unmatched.set(key, [...(unmatched.get(key) ?? []), row]);
  }

  const wrong: string[] = [];
  for (const answer of clientAnswers(clientParseSites().sites)) {
    const key = answerKey(answer.noBody, answer.routes);
    const rowsHere = unmatched.get(key);
    if (rowsHere !== undefined && rowsHere.length > 0) {
      rowsHere.shift();
      continue;
    }
    wrong.push(
      `${answer.where} parses ${answer.label} on ${answer.routes.length === 0 ? "no route of its own" : answer.routes.join(", ")} and answers.json has no row for it`
    );
  }
  for (const rowsHere of unmatched.values()) {
    for (const row of rowsHere) {
      wrong.push(
        `answers.json names ${row.id} on ${row.routes.length === 0 ? "no route" : row.routes.join(", ")} and no parse site of the client parses it`
      );
    }
  }
  return wrong;
}

test("every answer the client parses is a row of the daemon's table, and every row is parsed", () => {
  const { sites, problems } = clientParseSites();
  expect(problems).toEqual([]);
  expect(sites.length).toBeGreaterThan(0);
  expect(tableMismatches(DAEMON_API_FIXTURES)).toEqual([]);
});

function stateSettings(): z.ZodObject {
  let settings: z.core.$ZodType = legionApi.LegionStateResponse.shape.settings;
  if (settings instanceof z.ZodOptional) settings = settings.def.innerType;
  if (!(settings instanceof z.ZodObject)) {
    throw new Error("LegionStateResponse's settings is no object schema this census can read");
  }
  return settings;
}

function declaredSettings(fixtureDir: string): string[] {
  const { contract, answers } = daemonApiRecords(fixtureDir);
  const declaring = answers.filter((row) => row.typedSettings !== undefined);
  expect(declaring.map((row) => row.id)).toEqual(["state"]);
  return (declaring[0]?.typedSettings ?? [])
    .filter((setting) => setting.since <= contract && (setting.until ?? contract) >= contract)
    .map((setting) => setting.key)
    .sort();
}

test("the settings keys answers.json types at the daemon's own contract are the keys legionSettings types", () => {
  const typed = Object.keys(stateSettings().def.shape).sort();
  expect(typed.length).toBeGreaterThan(0);
  expect(declaredSettings(DAEMON_API_FIXTURES)).toEqual(typed);
});

test("a row and a settings key an entry fixture adds are in the daemon's table for both censuses", () => {
  const rows: AnswerRow[] = JSON.parse(
    readFileSync(path.join(DAEMON_API_FIXTURES, "answers.json"), "utf8")
  );
  const moved = rows.find((row) => row.typedSettings === undefined);
  const state = rows.find((row) => row.id === "state");
  const key = state?.typedSettings?.find((setting) => setting.until === undefined)?.key;
  if (moved === undefined || state === undefined || key === undefined) {
    throw new Error(
      "answers.json holds no row without typed settings, or no state's row typing a key to the daemon's own contract"
    );
  }
  const root = mkdtempSync(path.join(tmpdir(), "daemon-client-entry-"));
  try {
    const fixtureDir = path.join(root, "packages", "contracts", "fixtures", "daemon-api");
    cpSync(DAEMON_API_FIXTURES, fixtureDir, { recursive: true });
    const frozen = rows
      .filter((row) => row !== moved)
      .map((row) =>
        row === state
          ? { ...row, typedSettings: row.typedSettings?.filter((setting) => setting.key !== key) }
          : row
      );
    writeFileSync(path.join(fixtureDir, "answers.json"), JSON.stringify(frozen));
    mkdirSync(path.join(fixtureDir, "contracts"), { recursive: true });
    const entry = {
      answers: [],
      routes: [],
      answerRows: [
        { id: moved.id, routes: moved.routes, noBody: moved.noBody },
        { id: state.id, routes: [], noBody: state.noBody, typedSettings: [{ key }] },
      ],
      enumeratedRows: [],
    };
    writeFileSync(
      path.join(fixtureDir, "contracts", "99991231235959_entry-rows.json"),
      JSON.stringify(entry)
    );

    expect(tableMismatches(fixtureDir)).toEqual([]);
    expect(declaredSettings(fixtureDir)).toEqual(Object.keys(stateSettings().def.shape).sort());
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

test("legionSettings passes a key it does not name through, and keeps it whole", () => {
  const body = {
    review_round_cap: 1,
    worker_boot_timeout_seconds: 1,
    unknown_key: { nested: true },
  };
  const parsed = stateSettings().safeParse(body);
  expect(parsed.error).toBeUndefined();
  expect(parsed.data).toEqual(body);
});

const SETTINGS_SCALAR_KINDS: Record<string, true> = {
  boolean: true,
  enum: true,
  literal: true,
  number: true,
  string: true,
};

test("every key legionSettings types is a scalar, so no path below a typed key is typed", () => {
  const shape = stateSettings().def.shape;
  expect(Object.keys(shape).length).toBeGreaterThan(0);
  const nested = Object.entries(shape).flatMap(([key, value]) => {
    let node: z.core.$ZodType = value;
    while (node instanceof z.ZodOptional || node instanceof z.ZodNullable) {
      node = node.def.innerType;
    }
    const kind = node._zod.def.type;
    return SETTINGS_SCALAR_KINDS[kind] === true ? [] : [`${key} is a ${kind}`];
  });
  expect(nested).toEqual([]);
});

const CONSUMER_SOURCES = [
  "packages/pi-shared/src",
  "packages/pi-legion/src",
  "packages/pi-legion/extensions",
  "packages/claude-envoy/src",
];

const REPOSITORY_ROOT = path.resolve(import.meta.dir, "../../..");

function isSchema(value: unknown): value is z.ZodType {
  return (
    typeof value === "object" &&
    value !== null &&
    "def" in value &&
    "safeParse" in value &&
    typeof value.safeParse === "function"
  );
}

interface AnswerField {
  readonly schema: string;
  readonly path: string;
  readonly name: string;
  readonly parent: string | undefined;
  readonly holder: object;
  readonly optional: boolean;
  readonly discriminator: boolean;
}

const READ_CENSUS_LEAF_KINDS: Record<string, true> = {
  boolean: true,
  enum: true,
  literal: true,
  number: true,
  string: true,
  unknown: true,
};

function endOfPath(path: string): string {
  const steps = path.split(".");
  return steps[steps.length - 1].replace(/(\{\}|\[\]|\|\d+)+$/, "");
}

const parsedSchemas = once(() => {
  const { sites, problems } = clientParseSites();
  if (problems.length > 0) throw new Error(problems.join("; "));
  const named = new Set(sites.flatMap((site) => (site.schema === undefined ? [] : [site.schema])));
  if (named.size === 0) throw new Error("the census read no parse site of daemon-client.ts");
  return named;
});

const answerFields = once((): AnswerField[] => {
  const fields: AnswerField[] = [];
  const walk = (
    node: z.core.$ZodType,
    schema: string,
    here: string,
    discriminator: string | undefined
  ): void => {
    if (node instanceof z.ZodObject) {
      for (const [key, value] of Object.entries(node.def.shape)) {
        const below = here === "" ? key : `${here}.${key}`;
        fields.push({
          schema,
          path: below,
          name: key,
          parent: here === "" ? undefined : endOfPath(here),
          holder: node,
          optional: value instanceof z.ZodOptional,
          discriminator: key === discriminator,
        });
        walk(value, schema, below, undefined);
      }
      return;
    }
    if (node instanceof z.ZodArray) {
      walk(node.def.element, schema, `${here}[]`, undefined);
      return;
    }
    if (node instanceof z.ZodRecord) {
      walk(node.def.valueType, schema, `${here}{}`, undefined);
      return;
    }
    if (node instanceof z.ZodDiscriminatedUnion) {
      for (const [index, option] of node.def.options.entries()) {
        walk(option, schema, `${here}|${index}`, node.def.discriminator);
      }
      return;
    }
    if (node instanceof z.ZodUnion) {
      for (const [index, option] of node.def.options.entries()) {
        walk(option, schema, `${here}|${index}`, undefined);
      }
      return;
    }
    if (node instanceof z.ZodOptional || node instanceof z.ZodNullable) {
      walk(node.def.innerType, schema, here, discriminator);
      return;
    }
    const kind = node._zod.def.type;
    if (READ_CENSUS_LEAF_KINDS[kind] !== true) {
      throw new Error(`the census reached a ${kind} node it does not walk, at ${schema}.${here}`);
    }
  };
  const parsed = parsedSchemas();
  for (const [name, value] of Object.entries(legionApi)) {
    if (isSchema(value) && parsed.has(name)) walk(value, name, "", undefined);
  }
  return fields;
});

const declaredReads = once((): Set<string> => {
  const declared = new Set<string>();
  for (const [schema, paths] of Object.entries(legionApi.LEGION_ANSWER_READS)) {
    for (const field of paths) declared.add(`${schema}.${field}`);
  }
  return declared;
});

const consumerFiles = once((): string[] => {
  const found: string[] = [];
  const walk = (directory: string): void => {
    for (const entry of readdirSync(directory, { withFileTypes: true })) {
      const full = path.join(directory, entry.name);
      if (entry.isDirectory()) walk(full);
      else if (/\.tsx?$/.test(entry.name) && !/\.test\.tsx?$/.test(entry.name)) found.push(full);
    }
  };
  for (const directory of CONSUMER_SOURCES) walk(path.join(REPOSITORY_ROOT, directory));
  return found.sort();
});

const NO_LOCAL_NAMES: ReadonlyMap<string, string> = new Map();

function below(node: ts.Node): ts.Node | undefined {
  if (
    ts.isParenthesizedExpression(node) ||
    ts.isNonNullExpression(node) ||
    ts.isAsExpression(node) ||
    ts.isElementAccessExpression(node)
  ) {
    return node.expression;
  }
  if (
    ts.isBinaryExpression(node) &&
    (node.operatorToken.kind === ts.SyntaxKind.QuestionQuestionToken ||
      node.operatorToken.kind === ts.SyntaxKind.BarBarToken)
  ) {
    return node.left;
  }
  return undefined;
}

function readFrom(node: ts.Expression, locals: ReadonlyMap<string, string>): string | undefined {
  let base: ts.Node = node;
  for (let next = below(base); next !== undefined; next = below(base)) {
    base = next;
  }
  if (ts.isPropertyAccessExpression(base) && ts.isIdentifier(base.name)) return base.name.text;
  return ts.isIdentifier(base) ? locals.get(base.text) : undefined;
}

function localNames(source: ts.SourceFile): ReadonlyMap<string, string> {
  const bound = new Map<string, string | undefined>();
  const bind = (name: ts.BindingName | undefined, from: ts.Expression | undefined): void => {
    if (name === undefined || from === undefined || !ts.isIdentifier(name)) return;
    const field = readFrom(from, NO_LOCAL_NAMES);
    if (field === undefined) return;
    bound.set(
      name.text,
      bound.has(name.text) && bound.get(name.text) !== field ? undefined : field
    );
  };
  const visit = (node: ts.Node): void => {
    if (ts.isVariableDeclaration(node)) bind(node.name, node.initializer);
    if (ts.isForOfStatement(node) && ts.isVariableDeclarationList(node.initializer)) {
      for (const declaration of node.initializer.declarations) {
        bind(declaration.name, node.expression);
      }
    }
    if (ts.isCallExpression(node)) {
      for (const [index, argument] of node.arguments.entries()) {
        if (!ts.isArrowFunction(argument) && !ts.isFunctionExpression(argument)) continue;
        const list =
          index > 0
            ? node.arguments[index - 1]
            : ts.isPropertyAccessExpression(node.expression)
              ? node.expression.expression
              : undefined;
        bind(argument.parameters[0]?.name, list);
      }
    }
    ts.forEachChild(node, visit);
  };
  visit(source);
  const named = new Map<string, string>();
  for (const [name, field] of bound) if (field !== undefined) named.set(name, field);
  return named;
}

interface PropertyReads {
  readonly names: ReadonlySet<string>;
  readonly pairs: ReadonlyMap<string, string>;
  readonly files: number;
}

const propertyReads = once((): PropertyReads => {
  const names = new Set<string>();
  const pairs = new Map<string, string>();
  const files = consumerFiles();
  for (const file of files) {
    const source = ts.createSourceFile(
      file,
      readFileSync(file, "utf8"),
      ts.ScriptTarget.Latest,
      true
    );
    const where = path.relative(REPOSITORY_ROOT, file);
    const locals = localNames(source);
    const visit = (node: ts.Node): void => {
      if (ts.isPropertyAccessExpression(node) && ts.isIdentifier(node.name)) {
        names.add(node.name.text);
        const parent = readFrom(node.expression, locals);
        const pair = parent === undefined ? undefined : `${parent}.${node.name.text}`;
        if (pair !== undefined && !pairs.has(pair)) {
          const line = source.getLineAndCharacterOfPosition(node.getStart(source)).line + 1;
          pairs.set(pair, `${where}:${line}`);
        }
      }
      if (ts.isElementAccessExpression(node) && ts.isStringLiteralLike(node.argumentExpression)) {
        names.add(node.argumentExpression.text);
      }
      if (ts.isBindingElement(node) && ts.isObjectBindingPattern(node.parent)) {
        const key = node.propertyName ?? node.name;
        if (ts.isIdentifier(key)) names.add(key.text);
      }
      ts.forEachChild(node, visit);
    };
    visit(source);
  }
  return { names, pairs, files: files.length };
});

test("every path of the declared read set names a field of its answer schema", () => {
  const fields = answerFields();
  const known = new Set(fields.map((field) => `${field.schema}.${field.path}`));
  const stale = [...declaredReads()]
    .filter((entry) => !known.has(entry))
    .map((entry) => `LEGION_ANSWER_READS names ${entry}, which is no field of an answer schema`);
  expect(stale).toEqual([]);
  expect(fields.length).toBeGreaterThan(0);
});

test("a field of an answer schema the declared read set does not name is optional", () => {
  const declared = declaredReads();
  const fields = answerFields();
  const required = fields
    .filter(
      (field) =>
        !field.optional && !field.discriminator && !declared.has(`${field.schema}.${field.path}`)
    )
    .map(
      (field) =>
        `${field.schema}.${field.path} is required and LEGION_ANSWER_READS does not name it, so a daemon that stops serving it is refused rather than read`
    );
  expect(required).toEqual([]);

  const discriminators = fields
    .filter((field) => field.discriminator)
    .map((field) => `${field.schema}.${field.path}`);
  expect(discriminators.length).toBeGreaterThan(0);
  expect([...new Set(discriminators.map(endOfPath))].sort()).toEqual(["kind", "runtime"]);
});

function nameOfRead(field: AnswerField): string {
  return field.parent === undefined || field.parent === ""
    ? field.name
    : `${field.parent}.${field.name}`;
}

test("every name the declared read set holds is read by the consumer sources", () => {
  const reads = propertyReads();
  expect(reads.files).toBeGreaterThan(0);
  const fields = answerFields();
  const byPath = new Map(fields.map((field) => [`${field.schema}.${field.path}`, field]));
  const numbers = new Map<object, number>();
  const rows = new Map<string, AnswerField[]>();
  const keyOf = (field: AnswerField): string => {
    let number = numbers.get(field.holder);
    if (number === undefined) {
      number = numbers.size;
      numbers.set(field.holder, number);
    }
    return `${number}.${field.name}`;
  };
  for (const field of fields) {
    const key = keyOf(field);
    rows.set(key, [...(rows.get(key) ?? []), field]);
  }
  const taken = (field: AnswerField): boolean =>
    field.parent === undefined || field.parent === ""
      ? reads.names.has(field.name)
      : reads.pairs.has(nameOfRead(field));
  const unread = [...declaredReads()].flatMap((entry) => {
    const field = byPath.get(entry);
    if (field === undefined) return [];
    const ways = rows.get(keyOf(field)) ?? [field];
    if (ways.some(taken)) return [];
    const tried = [...new Set(ways.map((way) => `\`${nameOfRead(way)}\``))].join(" or ");
    return [
      `LEGION_ANSWER_READS names ${entry} and no consumer source takes the value of ${tried}`,
    ];
  });
  expect(unread).toEqual([]);
});

test("a field the consumer sources read of its own parent is in the declared read set", () => {
  const reads = propertyReads();
  const declared = declaredReads();
  expect(reads.pairs.size).toBeGreaterThan(0);
  const undeclared = answerFields()
    .filter((field) => field.parent !== undefined)
    .flatMap((field) => {
      const site = reads.pairs.get(`${field.parent}.${field.name}`);
      return site === undefined || declared.has(`${field.schema}.${field.path}`)
        ? []
        : [
            `${field.schema}.${field.path} is read at ${site} and LEGION_ANSWER_READS does not name it`,
          ];
    });
  expect(undeclared).toEqual([]);
});

test.each([
  ["Bun 1.4, refused", TypeError, "ECONNREFUSED", "refused"],
  ["Bun 1.3, refused", Error, "ConnectionRefused", "refused"],
  ["Bun 1.3, a name that did not resolve", Error, "FailedToOpenSocket", "refused"],
  ["Bun 1.4, a name that did not resolve", TypeError, "ENOTFOUND", "refused"],
  ["Bun 1.4, reset", TypeError, "ECONNRESET", "dropped"],
  ["Bun 1.3, reset", Error, "ECONNRESET", "dropped"],
] as const)(
  "a fetch that got no answer from the daemon (%s) is read as unreachable and its ready asked again",
  async (_, Thrown, code, reading) => {
    const failed = Object.assign(new Thrown("Unable to connect"), { code });
    expect(daemonUnreachable(failed)).toBe(reading);
    let attempts = 0;
    await callReadyWithRetry(
      "claims/ready",
      async () => {
        attempts += 1;
        if (attempts === 1) throw failed;
      },
      { log: () => undefined },
      async () => undefined
    );
    expect(attempts).toBe(2);
  }
);
