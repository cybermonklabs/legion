import { afterEach, beforeEach, describe, expect, jest, spyOn, test } from "bun:test";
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
import { turn } from "@legion/test-fixtures/fake-clock";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import * as ts from "typescript";
import { z } from "zod";
import fetchErrors from "../test/fixtures/daemon-fetch-errors.json" with { type: "json" };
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

/** A response the daemon's own golden test wrote (`packages/daemon/internal/api`). */
function daemonFixture(name: string): Record<string, unknown> {
  return JSON.parse(
    readFileSync(path.resolve(import.meta.dir, "../../contracts/fixtures/daemon-api", name), "utf8")
  );
}

/** `body` without `key`: what a daemon that dropped a field the contract requires would answer. */
function without(body: Record<string, unknown>, key: string): Record<string, unknown> {
  return Object.fromEntries(Object.entries(body).filter(([name]) => name !== key));
}

interface Recorded {
  readonly method: string;
  readonly url: string;
  readonly body: unknown;
}

function daemon(respond: (url: URL, init?: RequestInit) => Response | Promise<Response>): {
  readonly fetch: typeof fetch;
  readonly requests: Recorded[];
} {
  const requests: Recorded[] = [];
  const stub = (async (input, init) => {
    init?.signal?.throwIfAborted();
    const url = new URL(input.toString());
    requests.push({
      method: init?.method ?? "GET",
      url: url.toString(),
      body: init?.body == null ? undefined : JSON.parse(init.body.toString()),
    });
    return respond(url, init);
  }) as typeof fetch;
  return { fetch: stub, requests };
}

/** A contract the test's client states. Every request states it, and the refusal cases below
 * set the contract the daemon states against it. */
const CONTRACT = 60;

/** A claim's secret, as the claim wire's requests below carry it. */
const CLAIM_SECRET = fixtureSecret("claim");
/** The boot token the pane hands a registering session. */
const BOOT_TOKEN = fixtureSecret("boot");
/** The credential a state or record read below presents: a claim and the secret its
 * registration was issued (`StateReader`). */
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

// The Legion boot's `claims/ready` retries say each failure on the host's own writer, and stop
// with the host (R24 of dispatch://INFRA-3589): once its signal aborts, nothing more is said and
// no attempt is sent again.
test("a ready retried on a 5xx says its failures on the host's writer, and once the host's signal aborts it says nothing and sends no retry", async () => {
  const busy = new LegionDaemonApiError(
    "POST",
    "/legion/v1/claims/ready",
    500,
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
    // The stop begins while the first attempt is on the wire.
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

    // The stop begins while the boot waits to try again, just after the line that says so.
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
    expect(waiting).toHaveLength(1);
    expect(waiting[0]).toContain("claims/ready failed");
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

  // The answer names the architect that owns the claim, which the architect notice goes to.
  await expect(client.owed(question)).resolves.toEqual({
    owes: true,
    work: "the testing phase of LEGION-208",
    architect: "legion-legion-legion-208-architect",
  });
  expect(requests).toEqual([
    { method: "POST", url: "http://daemon.test/legion/v1/claims/owed", body: question },
  ]);

  // An answer that owes work and names none, or names work and owes none, is not one the reminder
  // can render: it is refused, and the reminder reads it as no answer.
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

  // The request is the claim wire's own: a blank field is refused before it leaves the pane.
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
  // The pod holds its claim and no operator token, so the claim's own token and secret
  // authenticate the read, and the secret rides in the body rather than a query string.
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

  // A window with nothing in it is three empty lists; a list the daemon left out is no answer.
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
  // ready.json is what the daemon's golden test wrote of a `claim.ReadyRequest` with a report, so
  // sending it as the client's input and recording the body it posts pins both sides to it.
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

/** The Authorization and Legion-Claim each request carried, by method and path. */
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

// Daemon API contract entry 20261130025255: the state and an issue's record answer only a caller
// presenting a credential of the daemon. A session presents the secret its registration was
// issued, as the bearer, with the claim it was issued for in Legion-Claim: a role's claim, or the
// controller's.
// No other request of the client carries the secret in a header.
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

// A session runs the release before its daemon's through every roll, so the state it reads can
// carry fields this build has no schema line for. read_record is what every phase worker reads its
// own record with, so it is what proves such a response is not merely parsed but used.
test("a state from a daemon a release ahead parses without its unknown top-level and nested fields, and read_record reads the record out of it", async () => {
  const state = daemonFixture("state.json") as { issues: Record<string, unknown> };
  const record = state.issues["LEGION-208"] as Record<string, unknown>;
  const ahead = {
    ...state,
    runnerPools: [{ name: "gvisor", size: 4 }],
    issues: { ...state.issues, "LEGION-208": { ...record, reparentedAt: "2026-10-30T09:00:00Z" } },
  };
  // The record route answers the issue the path names, and the state route the whole body:
  // `read_record` reads one issue of this daemon and no project state (dispatch://INFRA-2694).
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
    readonly podReleaseConfirmation: (body: object) => Promise<unknown>;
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
    // An implementing round's completion carries its handoff report and the pushed tip, which the
    // legion tool found in the pane; the daemon answers an empty object.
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
    // A tester's fail names the step its task returns to (contract 219).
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
    // The controller's status write names the Dispatch last_seq of the reading it was decided
    // on (entry 20261129202346 (status-writes-name-their-reading)).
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
    // The compaction's answer is the one claim recovery that carries a body: whether the
    // session was compacted, and the reason it was not.
    [
      "compact",
      "/legion/v1/claims/compact",
      { grantId: "grant-208", issue: "LEGION-209", role: "implementer" },
      "compact.json",
    ],
    // Four of the six agent actions (stop, retry, suspend, resume) take the body of the other
    // two, the recoveries, and answer the claim's state after each, with who holds a suspension
    // over the agent.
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
    // The controller's replace_pod: the daemon's update round over the issue's pod, its reasons,
    // and whether this request opened it.
    [
      "issuePodUpdate",
      "/legion/v1/issues/pod-update",
      { grantId: "grant-208", issue: "LEGION-209" },
      "issue-pod-update.json",
    ],
    // The controller's confirm_pod_release: a person's confirmation that the workspace of an issue
    // pod no path can read may go, with the person and the reference to their answer. The daemon
    // answers the issue's records, the confirmation among them.
    [
      "podReleaseConfirmation",
      "/legion/v1/issues/pod-release-confirmation",
      {
        grantId: "grant-208",
        issue: "LEGION-208",
        podUid: "pod-a",
        reason: "The person answered the ask and lets the workspace go.",
        confirmedBy: "a person",
        source: "dispatch://ACME-1115/ask/7",
      },
      "pod-release-confirmation.json",
    ],
    // The controller's pause and resume name no project: the daemon pauses its own. Each
    // answers the pause as the daemon's golden wrote it, the resume with how many held rows it
    // let out.
    [
      "projectPause",
      "/legion/v1/project/pause",
      { grantId: "grant-208", reason: "the model provider is refusing every turn" },
      "project-pause.json",
    ],
    ["projectResume", "/legion/v1/project/resume", { grantId: "grant-208" }, "project-resume.json"],
    // The controller's replay and discard of the intake's give-ups: one record by its id, or a
    // consumer's open records through a stream sequence. Each answers as the daemon's golden
    // wrote it, the replay with each record's outcome and the discard with the ids it closed.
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
    // A registration on an ancestor's basis carries the ancestor's document id, its version and
    // the architect's reason beside the root's own document (entry 20261125161152 (gate-basis)).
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
    // The architect's assign_review (entry 20261213110235, review-assignment): the pull request
    // and head the reviewer of an issue of its tree reviews. The daemon answers the empty object.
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
    // The owner's plan (contract 219): register_plan answers the plan it took, stop_task nothing.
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

// The contract entry 20261204223640 (several-tasks): register_plan's answer names each task's
// `needs` and the tasks its version `added`, and the client keeps both whole, so the `legion` tool
// hands them to its agent. A reader that dropped either key would answer the plan without them.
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

// The defect routes: report_defect's and withdraw_defect's requests go on their own routes as the
// contract shapes them, and each answer is read as the daemon wrote it. No plugin code reads the
// answer, which the tool hands to its agent whole, so a state word a later daemon adds is read
// rather than refused, and a body that leaves out a key it always writes is read too.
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

  // A request the contract refuses never leaves the pane: a report with no head, and a
  // withdrawal with no reason. The client parses a request before it posts it, and that parse
  // throws, so each call runs inside an async function that turns the throw into its rejection.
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

// A refused plan is answered 409 PLAN_REFUSED with every reason in its sentence, beside `reasons`
// by task, which the refusal's schema strips: the agent reads each cause in the error.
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

// The daemon refuses a returnTo on a completion that fails no step (RETURN_TO_NEEDS_FAIL); the
// request's schema refuses it the same, so it never leaves the pane.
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
// A refused pause or resume carries more than a code and a sentence: the pause that stands, or
// the last pause (`LegionPauseFailureResponse`). The client reads the refusal through the plain
// refusal shape, which ignores those keys, so the caller still gets the daemon's code and its
// sentence, which names the pause in words.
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

  // A pause with no reason is refused before it leaves the pane, as every request the schema
  // does not describe is.
  const { fetch, requests } = daemon(() => Response.json(daemonFixture("project-pause.json")));
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch,
  });
  expect(() => client.projectPause({ grantId: "grant-208", reason: "" })).toThrow();
  expect(requests).toEqual([]);
});

// A replay or a discard that names both forms of selection, or neither, and a discard with no
// reason, are refused before they leave the pane, as every request the schema does not describe
// is; the daemon would refuse each (`GIVE_UP_REQUEST_INVALID`).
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

// A status write that names no expectedSequence, or one below 1, is refused before it leaves the
// pane, as every request the schema does not describe is; the daemon would refuse it
// (`400 MISSING_FIELD`).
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
  // A claim's registration is not a controller's, nor the other way round.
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

/** A daemon whose every route refuses with that status, that code, and a key no schema names. */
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

// An architect's request the daemon read for a generation of the issue, or a run of its step,
// that no longer stands is refused 409 with one of these codes, and its sentence says to read the
// record again (`packages/daemon/internal/intake/facts.go`). A plugin a release behind its daemon
// has no line for any of them, so this guards what both releases do with a code they do not know:
// the agent is shown it with its sentence after one request, and nothing sends it again. sign_off
// and register_gate run through the restart retry, as the legion tool runs them; the backward
// move, retry_or_escalate and close_root go to the daemon once, with no retry around them.
test("a refusal of a stale request is shown with its code and sentence after one request, and is never retried", async () => {
  type Refusable = Record<
    "signOff" | "gateRegister" | "phaseBackward" | "phaseRetry" | "rootClose",
    (body: object) => Promise<unknown>
  >;
  const rows: ReadonlyArray<{
    readonly code: string;
    readonly operation: keyof Refusable;
    /** The label the tool's restart retry runs the request under; none for a direct request. */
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

test("a coded 502 refusal keeps its stable code through extra fields and is handed back at once", async () => {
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

function behindAProxy(
  status: number,
  body?: Record<string, unknown>
): { client: LegionDaemonClient; attempts: () => number } {
  let attempts = 0;
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: (async (_input, _init) => {
      attempts += 1;
      return attempts === 1
        ? body === undefined
          ? new Response(`<html>${status}</html>`, {
              status,
              headers: { "Content-Type": "text/html" },
            })
          : Response.json(body, { status })
        : Response.json(
            { code: "GATE_UNAPPROVED", error: "the gate is not approved" },
            { status: 409 }
          );
    }) as typeof fetch,
  });
  return { client, attempts: () => attempts };
}

// An outage whose body is not the daemon's refusal shape (`@legion/contracts/http-status`), a
// proxy's page, is no answer of the daemon's, so the restart retry waits it out. The daemon writes
// no 429, so a proxy turned the request away before it forwarded anything: that attempt reached
// nothing. After a 5xx or a 408 it may have (a proxy whose own timeout runs out after it forwarded
// the request answers 408), so the daemon's refusal that follows says the earlier attempt may have
// been applied.
test.each([
  [408, "dropped"],
  [429, "refused"],
  [500, "dropped"],
  [501, "dropped"],
  [502, "dropped"],
  [503, "dropped"],
  [504, "dropped"],
  [505, "dropped"],
] as const)(
  "R1 a proxy's page answering %i is an outage the restart retry waits out, %s",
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

test.each([502, 503, 504])(
  "R1 uncoded gateway refusal answering %i is retried before returning a coded answer",
  async (status) => {
    const body = daemonFixture("error.json");
    const firstPeer = behindAProxy(status, body);
    const first = await firstPeer.client.state(READER).catch((error: unknown) => error);
    expect(first).toMatchObject({ status, code: undefined, refusalShape: true });
    expect(daemonUnreachable(first)).toBe("dropped");

    const peer = behindAProxy(status, body);
    let clock = 0;
    const refused = await retryWhileDaemonRestarts(
      "handoff_complete",
      () => peer.client.state(READER),
      {
        now: () => clock,
        sleep: async (ms) => {
          clock += ms;
        },
      }
    ).catch((error: unknown) => error);
    expect(peer.attempts()).toBe(2);
    expect(refused).toMatchObject({ status: 409, code: "GATE_UNAPPROVED" });
    expect((refused as Error).message).toContain("may have been applied");
  }
);

test.each([408, 429, 500, 501, 505])(
  "R1 terminal daemon refusal answering %i with no code is handed back at once",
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

test.each([
  ["missing", {}, undefined, true],
  ["missing with extra fields", { extra: "ignored" }, undefined, true],
  ["valid", { code: "DISPATCH_UNAVAILABLE" }, "DISPATCH_UNAVAILABLE", true],
  ["valid with extra fields", { code: "FUTURE_CODE", extra: "ignored" }, "FUTURE_CODE", true],
  ["whitespace", { code: " " }, " ", true],
  ["empty", { code: "" }, undefined, false],
  ["numeric", { code: 503 }, undefined, false],
  ["null", { code: null }, undefined, false],
] as const)(
  "R1 refusal parser preserves %s code interpretation before classifying retries",
  async (_name, fields, code, refusalShape) => {
    for (const status of [408, 429, 500, 501, 502, 503, 504, 505]) {
      const peer = behindAProxy(status, { ...daemonFixture("error.json"), ...fields });
      const first = await peer.client.state(READER).catch((error: unknown) => error);
      expect(first).toMatchObject({ status, code, refusalShape });
      const retryable = !refusalShape || (code === undefined && [502, 503, 504].includes(status));
      const reading = status === 429 ? "refused" : "dropped";
      expect(daemonUnreachable(first)).toBe(retryable ? reading : undefined);

      const retried = behindAProxy(status, { ...daemonFixture("error.json"), ...fields });
      let clock = 0;
      const refused = await retryWhileDaemonRestarts(
        "handoff_complete",
        () => retried.client.state(READER),
        {
          now: () => clock,
          sleep: async (ms) => {
            clock += ms;
          },
        }
      ).catch((error: unknown) => error);
      expect(retried.attempts()).toBe(retryable ? 2 : 1);
      expect(refused).toMatchObject(
        retryable ? { status: 409, code: "GATE_UNAPPROVED" } : { status, code }
      );
      expect((refused as Error).message.includes("may have been applied")).toBe(
        retryable && reading === "dropped"
      );
    }
  }
);

test("R1 captured Bun transport shapes and separately injected aliases retry without inventing a daemon answer", async () => {
  for (const row of [...fetchErrors.observed, ...fetchErrors.injected_aliases]) {
    const { name, message, code } = row.error;
    const error = Object.assign(
      name === "TypeError" ? new TypeError(message) : new Error(message),
      { name, code }
    );
    const refused = [
      "ECONNREFUSED",
      "ConnectionRefused",
      "ENOTFOUND",
      "EAI_AGAIN",
      "EHOSTUNREACH",
      "ENETUNREACH",
    ].includes(String(code));
    expect(daemonUnreachable(error)).toBe(refused ? "refused" : "dropped");
    let attempts = 0;
    let clock = 0;
    const peer = daemon(() => {
      if (++attempts === 1) throw error;
      return Response.json({ project: "legion" });
    });
    const client = createLegionDaemonClient("http://daemon.test", {
      pluginContract: CONTRACT,
      fetch: peer.fetch,
    });
    await expect(
      retryWhileDaemonRestarts("health", (signal) => client.health({ signal }), {
        now: () => clock,
        sleep: async (ms) => {
          clock += ms;
        },
      })
    ).resolves.toEqual({ project: "legion" });
    expect(attempts).toBe(2);
  }
  expect(daemonUnreachable(new Error("ECONNRESET"))).toBeUndefined();
  expect(daemonUnreachable(new TypeError("not a network failure"))).toBeUndefined();
  expect(
    daemonUnreachable(Object.assign(new Error("unknown code"), { code: "__proto__" }))
  ).toBeUndefined();
});

test.each([
  "register",
  "ready",
  "handoffComplete",
  "signOff",
  "gateRegister",
  "planRegister",
  "taskStop",
  "turnOutcome",
] as const)(
  "R1 response matrix reaches %s through the actual request client",
  async (operation) => {
    const rows: { name: string; first: () => Response; retry: boolean; readyTries?: number }[] = [];
    for (const status of [408, 429, 500, 501, 502, 503, 504, 505]) {
      rows.push({
        name: `proxy ${status}`,
        first: () => new Response("proxy unavailable", { status }),
        retry: true,
      });
    }
    for (const status of [502, 503, 504]) {
      rows.push({
        name: `uncoded gateway ${status}`,
        first: () => Response.json(daemonFixture("error.json"), { status }),
        retry: true,
      });
    }
    for (const status of [408, 429, 500, 501, 505]) {
      rows.push({
        name: `terminal daemon ${status}`,
        first: () => Response.json(daemonFixture("error.json"), { status }),
        retry: false,
        readyTries: 3,
      });
    }
    for (const [status, code] of [
      [500, "DISPATCH_UNAVAILABLE"],
      [502, "DISPATCH_FAILED"],
      [503, "READY_UNAVAILABLE"],
    ] as const) {
      rows.push({
        name: `coded ${status}`,
        first: () =>
          Response.json({ error: "caller-owned refusal", code, extra: "ignored" }, { status }),
        retry: false,
        readyTries: 3,
      });
    }
    rows.push({
      name: "other 4xx",
      first: () => Response.json({ error: "refused" }, { status: 403 }),
      retry: false,
    });
    rows.push({ name: "invalid success", first: () => new Response("not JSON"), retry: false });
    rows.push({
      name: "nonnetwork error",
      first: () => {
        throw new Error("local failure");
      },
      retry: false,
    });
    for (const row of [...fetchErrors.observed, ...fetchErrors.injected_aliases]) {
      rows.push({
        name: JSON.stringify(row.error),
        first: () => {
          const { name, message, code } = row.error;
          throw Object.assign(name === "TypeError" ? new TypeError(message) : new Error(message), {
            name,
            code,
          });
        },
        retry: true,
      });
    }
    for (const row of rows) {
      let attempts = 0;
      let clock = 0;
      const peer = daemon(() => {
        if (++attempts === 1 || !row.retry) return row.first();
        if (operation === "ready") return new Response(null, { status: 204 });
        const fixture =
          operation === "register"
            ? "register.json"
            : operation === "planRegister"
              ? "plan-register.json"
              : operation === "turnOutcome"
                ? "turn-outcome.json"
                : "handoff-complete.json";
        return Response.json(daemonFixture(fixture));
      });
      const client = createLegionDaemonClient("http://daemon.test", {
        pluginContract: CONTRACT,
        fetch: peer.fetch,
      });
      const send = (signal: AbortSignal): Promise<unknown> => {
        const options = { signal };
        const document = {
          grantId: "grant",
          issue: "LEGION-208",
          artifactId: "5b1f0c2e-9d7a-4c3b-8e61-2f4a9d0c7b13",
          version: 1,
        };
        switch (operation) {
          case "register":
            return client.register(registration, options);
          case "ready":
            return callReadyWithRetry(
              "claims/ready",
              () => client.ready(readyInput, options),
              { signal, log: () => {} },
              async () => {}
            );
          case "handoffComplete":
            return client.handoffComplete(
              { grantId: "grant", summary: "finished", verdict: "" },
              options
            );
          case "signOff":
            return client.signOff({ grantId: "grant", issue: "LEGION-208" }, options);
          case "gateRegister":
            return client.gateRegister(document, options);
          case "planRegister":
            return client.planRegister(document, options);
          case "taskStop":
            return client.taskStop(
              { grantId: "grant", issue: "LEGION-208", task: "default" },
              options
            );
          case "turnOutcome":
            return client.turnOutcome(
              {
                claimToken: "legion-legion-legion-208-implementer",
                sessionId: "ses_208",
                secret: CLAIM_SECRET,
                generation: 1,
                sequence: 1,
                outcome: "clean",
              },
              options
            );
        }
      };
      const outcome = await retryWhileDaemonRestarts(operation, send, {
        now: () => clock,
        sleep: async (ms) => {
          clock += ms;
        },
      }).then(
        (value) => ({ value }),
        (error: unknown) => ({ error })
      );
      expect("error" in outcome, `${operation}: ${row.name}`).toBe(!row.retry);
      expect(attempts, `${operation}: ${row.name}`).toBe(
        row.retry ? 2 : operation === "ready" ? (row.readyTries ?? 1) : 1
      );
      for (const request of peer.requests) expect(request.body).toEqual(peer.requests[0]?.body);
    }
  }
);

test.each(["5", "120"] as const)(
  "R1 proxy Retry-After %s is honored and capped by the outer wait",
  async (asked) => {
    let attempts = 0;
    let clock = 0;
    const waits: number[] = [];
    const peer = daemon(() =>
      ++attempts === 1
        ? new Response("proxy busy", { status: 429, headers: { "Retry-After": asked } })
        : new Response(null, { status: 204 })
    );
    const client = createLegionDaemonClient("http://daemon.test", {
      pluginContract: CONTRACT,
      fetch: peer.fetch,
    });
    await retryWhileDaemonRestarts(
      "claims/ready",
      (signal) => client.ready(readyInput, { signal }),
      {
        now: () => clock,
        sleep: async (ms) => {
          waits.push(ms);
          clock += ms;
        },
      }
    );
    expect(waits).toEqual([asked === "5" ? 5_000 : 30_000]);
    expect(attempts).toBe(2);
  }
);

test("R1 unanswered handoff followed by HANDOFF_ALREADY_RECORDED retains the record-reading warning", async () => {
  let attempts = 0;
  let timers = 0;
  const peer = daemon(() => {
    if (++attempts === 1) return Promise.withResolvers<Response>().promise;
    return Response.json(
      { error: "already recorded", code: "HANDOFF_ALREADY_RECORDED" },
      { status: 409 }
    );
  });
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: peer.fetch,
  });
  const refused = await retryWhileDaemonRestarts(
    "handoff_complete",
    (signal) =>
      client.handoffComplete({ grantId: "grant", summary: "finished", verdict: "" }, { signal }),
    {
      sleep: async () => {},
      attemptLimit: async () => {
        if (++timers === 1) return;
        await Promise.withResolvers<void>().promise;
      },
    }
  ).catch((error: unknown) => error);
  expect(refused).toMatchObject({ code: "HANDOFF_ALREADY_RECORDED", status: 409 });
  expect((refused as Error).message).toContain("may have been applied");
  expect((refused as Error).message).toContain("read_record");
  expect(attempts).toBe(2);
});

test.each([
  [408, undefined],
  [429, undefined],
  [500, undefined],
  [501, undefined],
  [505, undefined],
  [500, "DISPATCH_UNAVAILABLE"],
  [502, "DISPATCH_FAILED"],
  [503, "PAUSE_UNAVAILABLE"],
] as const)(
  "R1 terminal ready refusal %i %p retains its three inner attempts",
  async (status, code) => {
    const peer = daemon(() =>
      Response.json(
        { ...daemonFixture("error.json"), ...(code === undefined ? {} : { code }) },
        { status }
      )
    );
    const client = createLegionDaemonClient("http://daemon.test", {
      pluginContract: CONTRACT,
      fetch: peer.fetch,
    });
    const waits: number[] = [];
    const refused = await callReadyWithRetry(
      "claims/ready",
      () => client.ready(readyInput),
      { log: () => undefined },
      async (ms) => {
        waits.push(ms);
      }
    ).catch((error: unknown) => error);
    expect(refused).toMatchObject({ status, code, refusalShape: true });
    expect(peer.requests).toEqual(
      Array.from({ length: 3 }, () => ({
        method: "POST",
        url: "http://daemon.test/legion/v1/claims/ready",
        body: readyInput,
      }))
    );
    expect(waits).toEqual([1_000, 1_000]);
  }
);

test.each([11, 55])(
  "R1 bounded wait succeeds after %i minutes of refused connections",
  async (minutes) => {
    let clock = 0;
    const attempts: number[] = [];
    const peer = daemon(() => {
      attempts.push(clock);
      if (clock < minutes * 60_000) {
        throw Object.assign(new Error("connection refused"), { code: "ECONNREFUSED" });
      }
      return Response.json({ project: "legion" });
    });
    const client = createLegionDaemonClient("http://daemon.test", {
      pluginContract: CONTRACT,
      fetch: peer.fetch,
    });
    await expect(
      retryWhileDaemonRestarts("health", (signal) => client.health({ signal }), {
        now: () => clock,
        sleep: async (ms) => {
          clock += ms;
        },
      })
    ).resolves.toEqual({ project: "legion" });
    expect(attempts.at(-1)).toBeGreaterThanOrEqual(minutes * 60_000);
    expect(attempts.at(-1)).toBeLessThan(3_600_000);
  }
);

test.each([
  ["default", undefined, 3_600_000],
  ["explicit hour", { kind: "bounded", budgetMs: 3_600_000 }, 3_600_000],
  ["shorter", { kind: "bounded", budgetMs: 120_000 }, 120_000],
] as const)(
  "R1 bounded wait starts no request at the %s policy deadline",
  async (_name, policy, deadline) => {
    let clock = 0;
    const attempts: number[] = [];
    const peer = daemon(() => {
      attempts.push(clock);
      throw Object.assign(new Error("connection refused"), { code: "ECONNREFUSED" });
    });
    const client = createLegionDaemonClient("http://daemon.test", {
      pluginContract: CONTRACT,
      fetch: peer.fetch,
    });
    const refused = await retryWhileDaemonRestarts(
      "health",
      (signal) => client.health({ signal }),
      {
        ...(policy === undefined ? {} : { policy }),
        now: () => clock,
        sleep: async () => {
          clock += deadline;
        },
      }
    ).catch((error: unknown) => error);
    expect(refused).toBeInstanceOf(Error);
    expect(attempts).toEqual([0]);
  }
);

test.each(["register", "ready"] as const)(
  "R1 startup wait keeps %s pending through two outages without a successful attempt between them",
  async (operation) => {
    let clock = 0;
    const attempts: number[] = [];
    const nextWake = [55 * 60_000, 57 * 60_000, 72 * 60_000];
    const issued = legionApi.LegionRegisterResponse.parse(daemonFixture("register.json"));
    const peer = daemon(() => {
      attempts.push(clock);
      if (attempts.length < 4) {
        throw Object.assign(new Error("connection refused"), { code: "ECONNREFUSED" });
      }
      return operation === "register" ? Response.json(issued) : new Response(null, { status: 204 });
    });
    const client = createLegionDaemonClient("http://daemon.test", {
      pluginContract: CONTRACT,
      fetch: peer.fetch,
    });
    let waits = 0;
    const answer = await retryWhileDaemonRestarts(
      `claims/${operation}`,
      async (signal) =>
        operation === "register"
          ? client.register(registration, { signal })
          : client.ready(readyInput, { signal }),
      {
        policy: { kind: "startup" },
        now: () => clock,
        sleep: async () => {
          const wake = nextWake[waits++];
          if (wake === undefined) throw new Error("startup fixture received an unexpected retry");
          clock = wake;
        },
      }
    );
    expect(answer).toEqual(operation === "register" ? issued : undefined);
    expect(attempts).toEqual([0, 55 * 60_000, 57 * 60_000, 72 * 60_000]);
    expect(peer.requests.map(({ url, body }) => [new URL(url).pathname, body])).toEqual(
      attempts.map(() => [
        `/legion/v1/claims/${operation}`,
        operation === "register" ? registration : readyInput,
      ])
    );
  }
);

function observeRetry<T>(promise: Promise<T>): {
  state: { done: boolean; value?: T; error?: unknown };
  settled: Promise<void>;
} {
  const state: { done: boolean; value?: T; error?: unknown } = { done: false };
  const settled = promise.then(
    (value) => {
      Object.assign(state, { done: true, value });
    },
    (error: unknown) => {
      Object.assign(state, { done: true, error });
    }
  );
  return { state, settled };
}

function heldHealthReply(
  stage: "headers" | "body",
  options: { refuseFirst?: boolean; holdHeaders?: boolean } = {}
) {
  const headers = Promise.withResolvers<Response>();
  let body: ReadableStreamDefaultController<Uint8Array> | undefined;
  let pending = true;
  let removeAbort = (): void => undefined;
  const signals: Array<AbortSignal | undefined> = [];
  const abortedAt: number[] = [];
  const startedAt: number[] = [];
  let openHeaders = (): void => undefined;
  const finish = (error?: unknown): void => {
    if (!pending) return;
    pending = false;
    removeAbort();
    if (stage === "headers") {
      if (error === undefined) headers.resolve(Response.json({ project: "legion" }));
      else headers.reject(error);
    } else {
      if (body === undefined) throw new Error("held health body stream was not created");
      if (error === undefined) {
        body.enqueue(new TextEncoder().encode('{"project":"legion"}'));
        body.close();
      } else {
        if (options.holdHeaders) headers.reject(error);
        body.error(error);
      }
    }
  };
  const peer = daemon((_url, init) => {
    startedAt.push(Date.now());
    if (options.refuseFirst && startedAt.length === 1) {
      throw Object.assign(new Error("connection refused"), { code: "ECONNREFUSED" });
    }
    const signal = init?.signal ?? undefined;
    signals.push(signal);
    if (signals.length > 1) return Response.json({ project: "legion" });
    const abort = (): void => {
      abortedAt.push(Date.now());
      finish(signal?.reason);
    };
    signal?.addEventListener("abort", abort, { once: true });
    removeAbort = () => signal?.removeEventListener("abort", abort);
    if (stage === "headers") return headers.promise;
    const response = new Response(
      new ReadableStream<Uint8Array>({
        start(controller) {
          body = controller;
        },
      }),
      { headers: { "Content-Type": "application/json" } }
    );
    openHeaders = () => headers.resolve(response);
    return options.holdHeaders ? headers.promise : response;
  });
  return {
    client: createLegionDaemonClient("http://daemon.test", {
      pluginContract: CONTRACT,
      fetch: peer.fetch,
    }),
    requests: peer.requests,
    signals,
    abortedAt,
    startedAt,
    openHeaders: () => openHeaders(),
    release: () => finish(),
    close: () => finish(new Error("test finished")),
  };
}

describe("R1 retry timer boundaries", () => {
  beforeEach(() => {
    jest.useFakeTimers({ now: 0 });
  });
  afterEach(() => {
    jest.clearAllTimers();
    jest.useRealTimers();
  });

  test("R1 attempt cancellation preserves spent daemon time across outside work", async () => {
    const stop = new AbortController();
    const first = Promise.withResolvers<Response>();
    const second = Promise.withResolvers<Response>();
    const local = Promise.withResolvers<void>();
    const enteredLocal = Promise.withResolvers<void>();
    const signals: Array<AbortSignal | undefined> = [];
    const abortedAt: number[] = [];
    const peer = daemon((_url, init) => {
      const signal = init?.signal ?? undefined;
      signals.push(signal);
      const response = signals.length === 1 ? first : second;
      const abort = (): void => {
        abortedAt.push(Date.now());
        response.reject(signal?.reason);
      };
      signal?.addEventListener("abort", abort, { once: true });
      return response.promise.finally(() => signal?.removeEventListener("abort", abort));
    });
    const client = createLegionDaemonClient("http://daemon.test", {
      pluginContract: CONTRACT,
      fetch: peer.fetch,
    });
    const running = observeRetry(
      retryWhileDaemonRestarts(
        "handoff_complete",
        async (signal, outside) => {
          await client.health({ signal });
          await outside(async () => {
            enteredLocal.resolve();
            await local.promise;
          });
          await client.health({ signal });
        },
        { signal: stop.signal }
      )
    );
    try {
      await turn();
      expect(peer.requests).toHaveLength(1);
      jest.advanceTimersByTime(4 * 60_000);
      first.resolve(Response.json({ project: "legion" }));
      await enteredLocal.promise;
      jest.advanceTimersByTime(2 * 3_600_000);
      await turn();
      expect(signals[0]?.aborted).toBe(false);
      expect(running.state.done).toBe(false);
      local.resolve();
      await turn();
      expect(peer.requests).toHaveLength(2);
      expect(signals[1]).toBe(signals[0]);
      jest.advanceTimersByTime(60_000 - 1);
      await turn();
      expect(signals[1]?.aborted).toBe(false);
      jest.advanceTimersByTime(1);
      await turn();
      expect(signals[1]?.aborted).toBe(true);
      expect(abortedAt).toEqual([2 * 3_600_000 + 5 * 60_000]);
      expect(peer.requests).toHaveLength(2);
    } finally {
      stop.abort();
      local.resolve();
      await running.settled;
    }
  });

  test("R1 bounded wait aborts an attempt begun at minute 59 by the hour", async () => {
    const peer = heldHealthReply("headers", { refuseFirst: true });
    const running = observeRetry(
      retryWhileDaemonRestarts("health", (signal) => peer.client.health({ signal }), {
        sleep: async () => {
          jest.advanceTimersByTime(59 * 60_000);
        },
      })
    );
    try {
      await turn();
      expect(peer.startedAt).toEqual([0, 59 * 60_000]);
      jest.advanceTimersByTime(60_000 - 1);
      await turn();
      expect(running.state.done).toBe(false);
      expect(peer.abortedAt).toEqual([]);
      jest.advanceTimersByTime(1);
      await turn();
      expect(peer.abortedAt).toEqual([3_600_000]);
      expect(running.state.done).toBe(true);
      expect(running.state.error).toBeInstanceOf(Error);
      expect(peer.startedAt).toEqual([0, 59 * 60_000]);
    } finally {
      peer.close();
      await running.settled;
    }
  });

  test.each([
    ["headers", 0],
    ["body", 0],
    ["body", 240_000],
  ] as const)(
    "R1 attempt cancellation aborts unanswered %s with headers delayed %i ms at five minutes and retries",
    async (stage, headerDelay) => {
      const stop = new AbortController();
      const peer = heldHealthReply(stage, { holdHeaders: headerDelay > 0 });
      const running = observeRetry(
        retryWhileDaemonRestarts("health", (signal) => peer.client.health({ signal }), {
          signal: stop.signal,
        })
      );
      try {
        await turn();
        expect(peer.requests).toHaveLength(1);
        if (headerDelay > 0) {
          jest.advanceTimersByTime(headerDelay);
          peer.openHeaders();
          await turn();
        }
        jest.advanceTimersByTime(300_000 - headerDelay - 1);
        await turn();
        expect(peer.abortedAt).toEqual([]);
        expect(running.state.done).toBe(false);
        jest.advanceTimersByTime(1);
        await turn();
        expect(peer.abortedAt).toEqual([300_000]);
        expect(peer.signals[0]?.aborted).toBe(true);
        expect(peer.requests).toHaveLength(1);
        jest.advanceTimersByTime(500);
        await turn();
        expect(running.state).toEqual({ done: true, value: { project: "legion" } });
        expect(peer.requests).toHaveLength(2);
        expect(peer.signals[1]).not.toBe(peer.signals[0]);
      } finally {
        stop.abort();
        peer.close();
        await running.settled;
      }
    }
  );

  test("R1 attempt cancellation before the first request sends no write", async () => {
    const stop = new AbortController();
    stop.abort();
    const peer = daemon(() => new Response(null, { status: 204 }));
    const client = createLegionDaemonClient("http://daemon.test", {
      pluginContract: CONTRACT,
      fetch: peer.fetch,
    });
    const refused = await retryWhileDaemonRestarts(
      "claims/ready",
      (signal) => client.ready(readyInput, { signal }),
      { signal: stop.signal }
    ).catch((error: unknown) => error);
    expect(refused).toBeInstanceOf(Error);
    expect(peer.requests).toEqual([]);
  });

  test.each(["headers", "body"] as const)(
    "R1 attempt cancellation during %s prevents a later write",
    async (stage) => {
      const stop = new AbortController();
      const peer = heldHealthReply(stage);
      const running = observeRetry(
        retryWhileDaemonRestarts(
          "claims/ready",
          async (signal) => {
            await peer.client.health({ signal });
            await peer.client.ready(readyInput, { signal });
          },
          { signal: stop.signal }
        )
      );
      try {
        await turn();
        jest.advanceTimersByTime(60_000);
        stop.abort();
        await turn();
        const stopped = { ...running.state };
        peer.release();
        jest.advanceTimersByTime(3_600_000);
        await turn();
        expect(stopped.done).toBe(true);
        expect(stopped.error).toBeInstanceOf(Error);
        expect(peer.abortedAt).toEqual([60_000]);
        expect(peer.requests.map(({ method, url }) => [method, new URL(url).pathname])).toEqual([
          ["GET", "/healthz"],
        ]);
      } finally {
        stop.abort();
        peer.close();
        await running.settled;
      }
    }
  );

  test("R1 attempt cancellation during backoff sends no later write", async () => {
    const stop = new AbortController();
    const peer = daemon(() => {
      throw Object.assign(new Error("connection refused"), { code: "ECONNREFUSED" });
    });
    const client = createLegionDaemonClient("http://daemon.test", {
      pluginContract: CONTRACT,
      fetch: peer.fetch,
    });
    const running = observeRetry(
      retryWhileDaemonRestarts("claims/ready", (signal) => client.ready(readyInput, { signal }), {
        signal: stop.signal,
      })
    );
    await turn();
    jest.advanceTimersByTime(250);
    stop.abort();
    await turn();
    expect(running.state.done).toBe(true);
    expect(running.state.error).toBeInstanceOf(Error);
    jest.advanceTimersByTime(3_600_000);
    await running.settled;
    expect(peer.requests).toHaveLength(1);
  });

  test.each([
    ["headers", "host stop"],
    ["body", "host stop"],
    ["headers", "attempt limit"],
    ["body", "attempt limit"],
  ] as const)(
    "R1 attempt cancellation fences a late grant %s after %s before the final post",
    async (stage, stopWhen) => {
      const stop = new AbortController();
      const grant = daemonFixture("grant.json");
      const headers = Promise.withResolvers<Response>();
      let body: ReadableStreamDefaultController<Uint8Array> | undefined;
      let firstSignal: AbortSignal | undefined;
      const peer = daemon((url, init) => {
        if (url.pathname !== "/legion/v1/grants") return new Response(null, { status: 204 });
        firstSignal ??= init?.signal ?? undefined;
        if (stage === "headers") return headers.promise;
        return new Response(
          new ReadableStream<Uint8Array>({
            start(controller) {
              body = controller;
            },
          })
        );
      });
      const client = createLegionDaemonClient("http://daemon.test", {
        pluginContract: CONTRACT,
        fetch: peer.fetch,
      });
      const running = observeRetry(
        retryWhileDaemonRestarts(
          "sign_off",
          async (signal) => {
            const issued = await client.grant(
              {
                sessionId: "ses_208",
                secret: CLAIM_SECRET,
                tree: "LEGION-208",
                issue: "LEGION-209",
              },
              { signal }
            );
            await client.signOff({ grantId: issued.grantId, issue: "LEGION-209" }, { signal });
          },
          { signal: stop.signal }
        )
      );
      await turn();
      let attemptEndedBeforeStop = false;
      if (stopWhen === "attempt limit") {
        jest.advanceTimersByTime(300_000);
        await turn();
        attemptEndedBeforeStop = firstSignal?.aborted === true;
      }
      stop.abort();
      await turn();
      if (stage === "headers") headers.resolve(Response.json(grant));
      else {
        if (body === undefined) throw new Error("late grant body stream was not created");
        body.enqueue(new TextEncoder().encode(JSON.stringify(grant)));
        body.close();
      }
      await turn();
      jest.advanceTimersByTime(3_600_000);
      await running.settled;
      expect(running.state.error).toBeInstanceOf(Error);
      expect(attemptEndedBeforeStop).toBe(stopWhen === "attempt limit");
      expect(peer.requests.map(({ method, url }) => [method, new URL(url).pathname])).toEqual([
        ["POST", "/legion/v1/grants"],
      ]);
    }
  );

  test("R1 startup wait ends on host stop after the client hour", async () => {
    const stop = new AbortController();
    const peer = heldHealthReply("headers");
    const running = observeRetry(
      retryWhileDaemonRestarts("startup health", (signal) => peer.client.health({ signal }), {
        policy: { kind: "startup" },
        signal: stop.signal,
        sleep: async () => {
          jest.advanceTimersByTime(61 * 60_000);
          stop.abort();
        },
      })
    );
    try {
      await turn();
      jest.advanceTimersByTime(300_000);
      await turn();
      expect(running.state.done).toBe(true);
      expect(running.state.error).toBeInstanceOf(Error);
      expect(peer.requests).toHaveLength(1);
      expect(peer.signals[0]?.aborted).toBe(true);
    } finally {
      stop.abort();
      peer.close();
      await running.settled;
    }
  });
});

/** The daemon's golden ready request, which these rows send. */
const readyInput: ReadyInput = LegionReadyRequest.parse(daemonFixture("ready.json"));

// The ready's terminal daemon refusal retains its Retry-After floor and cap.
test.each([
  ["5", [5_000, 5_000]],
  ["120", [30_000, 30_000]],
  ["0", [1_000, 1_000]],
  [undefined, [1_000, 1_000]],
] as const)(
  "a refusal-shaped ready answered 429 with Retry-After %p waits %p between its attempts",
  async (asked, waited) => {
    let attempts = 0;
    const client = createLegionDaemonClient("http://daemon.test", {
      pluginContract: CONTRACT,
      fetch: (async (_input, _init) => {
        attempts += 1;
        if (attempts === 3) return new Response(null, { status: 204 });
        return new Response(JSON.stringify({ error: "ready rate limited" }), {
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

/** A daemon that answers `body` with `contract` in its `Legion-Daemon-Contract` header, and
 * states no contract where `contract` is undefined. */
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

/** The state as a daemon serves it to a build that reads only what plugin code reads: every
 * field of `LEGION_ANSWER_READS` and nothing else. */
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

  // The per-issue record and the health body, pared the same way.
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
  // The phrase the refusal opens with, spelled here rather than taken from the client: a reader
  // of a log learns from it that the daemon's answer, and not the request, is what this build
  // cannot read.
  expect((refused as Error).message).toContain(
    "answered 200 with a body the daemon API contract does not describe"
  );
});

/** The refusal a build at `CONTRACT` raises for a state body it cannot read, from a daemon
 * stating `daemon`. The body drops `issues`, which plugin code reads, and carries a word no
 * message may quote. */
async function refusalFrom(daemonContract: number | undefined): Promise<Error> {
  const client = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: stating({ daemon: { project: "legion" }, secret: BODY_SECRET }, daemonContract),
  });
  return (await client.state(READER).catch((error: unknown) => error)) as Error;
}

/** A value only the body carries: no refusal message may quote it. */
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
  // A proxy's page in front of the daemon, with a value only its end carries: the refusal names
  // the page by its length in bytes and quotes none of it. `state` is not wrapped in the restart
  // retry, so its 503 comes straight back.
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
  // Still a dropped attempt to the restart retry: the class, the status and a body that is not
  // the daemon's refusal shape are kept.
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

  // One bare word, which a JSON parser's own message quotes up to about 200 characters of: the
  // refusal names its length in bytes and quotes none of it.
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
  // The first attempt loses its connection before the daemon answers, as a restart makes it;
  // the second reaches a daemon whose answer this build cannot read.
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

  // A 404 of another code is a read that failed, not an absent record.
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
  // The same answer through `health`, which does parse, is refused: the two differ by the body.
  await expect(client.health()).rejects.toBeInstanceOf(LegionDaemonContractError);

  const silent = createLegionDaemonClient("http://daemon.test", {
    pluginContract: CONTRACT,
    fetch: stating({ project: "legion" }, undefined),
  });
  await expect(silent.daemonContract()).resolves.toBeUndefined();
});

/** `compute`, run at the first call and held after it. Every derived value of the two censuses
 * below reads only files and schemas no test changes, so computing one a second time would read
 * the same bytes and build the same answer. */
function once<T>(compute: () => T): () => T {
  let held: { readonly value: T } | undefined;
  return () => {
    held ??= { value: compute() };
    return held.value;
  };
}

// ─────────────────────────────────────────────────────────────────────────────
// The table census: the answers this client parses, held to the daemon's table.
//
// The daemon's own table of the answers a plugin parses (`packages/daemon/internal/api/answers.go`)
// is the rows of `packages/contracts/fixtures/daemon-api/answers.json`, which are the numbered
// entries' alone, with the rows each entry fixture adds over them (`daemonApiRecords`), one row
// per response schema. This census reads the client's source and fails when either side names an
// answer the other does not. The two sides are joined by route and by nothing else: no mapping of
// schema to row id is written here, so neither side can be taught to agree with the other.
//
// What the join does not reach. A row carries its id, its routes, its `since` and its `noBody`
// (the state's row its typed settings keys too, which the settings census below reads), and no
// response schema, so the two sides meet on the route set alone. The census therefore proves
// one route set per row, and not one response schema per row. A parse site that named
// another schema on the same routes leaves every key unchanged, and so do two schemas that
// exchange their route sets, and the census stays green for both. Joining on the schema itself
// needs a statement neither side holds: a mapping of row id to schema identifier written here
// would be a copy this file keeps by hand, which can be edited to agree with whichever side
// changed. The daemon's own record of each answer's shape (`contract-shapes.json`) names key
// paths rather than a schema, and names them as a subset of the schema's keys, since every
// field no plugin code reads is optional here.
// ─────────────────────────────────────────────────────────────────────────────

/** The four helpers of `daemon-client.ts` that read an answer: `read` and `post` parse a success
 * body, `acknowledge` parses no schema at all and accepts only the empty 204, and `parseBody` is
 * what `call` runs over an answer that is not a success. A call of one of them is a parse site.
 * `call` is not among them: `daemonContract()` reaches the daemon through `call` and reads the
 * stated contract off the header, parsing no schema, so it is no parse site and the table owes
 * it no row. */
const PARSE_HELPERS = new Set(["read", "post", "acknowledge", "parseBody"]);

/** One call of one of those helpers: the schema identifier it names (`undefined` at an
 * `acknowledge`, which names none), the route the answer is parsed on (`undefined` at the
 * `parseBody` of a refusal, which carries no path of its own) and where the call stands. */
interface ParseSite {
  readonly schema: string | undefined;
  readonly route: string | undefined;
  readonly where: string;
}

/** The route a path argument names, each substitution of a template literal written `{}` as
 * `answers.json` writes a route's parameter (`GET /legion/v1/issues/{key}/record`, whose `{key}`
 * this census writes `{}` as well). Undefined where this pass cannot read the argument as a
 * literal, which fails the census rather than passing the call over. */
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

/** The method a `read` call names, which is a literal of the two the helper takes. */
function literalMethod(node: ts.Expression | undefined): string | undefined {
  if (node === undefined || !ts.isStringLiteral(node)) return undefined;
  return node.text === "GET" || node.text === "POST" ? node.text : undefined;
}

/** The schema a call names, which is a plain identifier or nothing this pass reads. */
function schemaIdentifier(node: ts.Expression | undefined): string | undefined {
  return node !== undefined && ts.isIdentifier(node) ? node.text : undefined;
}

/** What one call of one helper is: a parse site, or the sentence saying why this pass refuses to
 * read it. The arguments are the helpers' own: `read(method, path, schema, …)`,
 * `post(path, request, response, body)` — which answers a POST, since `post` hands its path to
 * `read` with `"POST"` — `acknowledge(path, body, …)` and `parseBody(schema, body)`. */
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

/** Every parse site of the client's source, and the calls this pass refuses to read.
 *
 * A call standing inside the declaration of one of the four helpers is no site: there the
 * schema and the path are that helper's own parameters, named by the call that reached it, and
 * the site is that call. Every other call of one of the four is read or refused — the census
 * fails closed, naming a call whose schema is no plain identifier or whose path it cannot read
 * as a literal rather than passing it over. */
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
      PARSE_HELPERS.has(node.name.text);
    const inside = insideHelper || declaresHelper;
    if (
      !inside &&
      ts.isCallExpression(node) &&
      ts.isIdentifier(node.expression) &&
      PARSE_HELPERS.has(node.expression.text)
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

/** One answer the client parses: how a failure names it, where it is first parsed, the routes it
 * is parsed on, and whether it parses no body at all. */
interface ClientAnswer {
  readonly label: string;
  readonly where: string;
  readonly noBody: boolean;
  readonly routes: readonly string[];
}

/** The answers the parse sites make, grouped by the schema each names.
 *
 * Two groups are not a schema's. The sites that name no schema are the `acknowledge` calls,
 * which parse nothing and accept only the empty 204: they are one answer, the table's row with
 * `noBody` true, which names the four routes that answer it. A site that names no route of its
 * own is the `parseBody` of a refusal, which `call` runs over every answer that is not a
 * success, whatever the route: it is the table's row with no route at all. */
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

/** What the two sides are joined on: whether the answer carries a body at all, and the routes it
 * is answered on, each route's parameter written `{}` whichever name the table gives it. */
function answerKey(noBody: boolean, routes: readonly string[]): string {
  const named = routes.map((route) => route.replace(/\{[^}]*\}/g, "{}")).sort();
  return `${noBody ? "no body" : "a body"} on ${named.length === 0 ? "no route" : named.join(", ")}`;
}

/** Where this checkout holds the daemon API fixtures. */
const DAEMON_API_FIXTURES = path.resolve(import.meta.dir, "../../contracts/fixtures/daemon-api");

/** The client's own source, parsed once. The table census reads its parse sites, and the
 * read-set census takes the schemas those sites name. */
const clientSource = once(() => {
  const file = path.resolve(import.meta.dir, "daemon-client.ts");
  return ts.createSourceFile(file, readFileSync(file, "utf8"), ts.ScriptTarget.Latest, true);
});

/** The parse sites of the client's source, read once. */
const clientParseSites = once(() => parseSites(clientSource()));

/** What the table census finds wrong between the client and the table of the build whose daemon
 * API fixtures are `fixtureDir`: each answer the client parses that no row holds, and each row no
 * parse site of the client parses. */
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
  // Fails closed: a call this pass could not read is named here, never passed over.
  expect(problems).toEqual([]);
  // A pass that read no call at all would leave every comparison below holding vacuously.
  expect(sites.length).toBeGreaterThan(0);
  expect(tableMismatches(DAEMON_API_FIXTURES)).toEqual([]);
});

/** The state schema's own `settings`, unwrapped as the read-set census walks a schema. */
function stateSettings(): z.ZodObject {
  let settings: z.core.$ZodType = legionApi.LegionStateResponse.shape.settings;
  if (settings instanceof z.ZodOptional) settings = settings.def.innerType;
  if (!(settings instanceof z.ZodObject)) {
    throw new Error("LegionStateResponse's settings is no object schema this census can read");
  }
  return settings;
}

/** The settings keys the table of the build whose daemon API fixtures are `fixtureDir` types at
 * that build's own contract, sorted. */
function declaredSettings(fixtureDir: string): string[] {
  // The build's own contract is the tree's: L plus its count of entry fixtures.
  const { contract, answers } = daemonApiRecords(fixtureDir);
  const declaring = answers.filter((row) => row.typedSettings !== undefined);
  expect(declaring.map((row) => row.id)).toEqual(["state"]);
  return (declaring[0]?.typedSettings ?? [])
    .filter((setting) => setting.since <= contract && (setting.until ?? contract) >= contract)
    .map((setting) => setting.key)
    .sort();
}

// The settings census: the keys the daemon's table declares a reader types at its own contract
// are the keys `legionSettings` types. The daemon's records of the state hold a settings key path
// exactly where its table types the key (the state row's `typedSettings`, answers.go's
// `typedSettings`), so a key this schema types with no row there is a key whose removal a reader
// refuses and no record catches, and a row typing a key this schema does not name holds every
// later legion.yaml change to a record no reader needs.
test("the settings keys answers.json types at the daemon's own contract are the keys legionSettings types", () => {
  const typed = Object.keys(stateSettings().def.shape).sort();
  // A schema typing no key would leave the comparison below holding for an empty table.
  expect(typed.length).toBeGreaterThan(0);
  expect(declaredSettings(DAEMON_API_FIXTURES)).toEqual(typed);
});

// Both censuses read the table of the build, and an entry fixture adds rows to that table as
// `answers.json` holds them: an entry that adds an answer the client parses adds its row, and one
// that types a settings key adds the key to the state's row. So a tree whose entry adds a row or a
// key holds both censuses as the tree whose `answers.json` holds it does. This tree is the
// checkout's fixtures with one row the client parses and one key the state's row types taken out
// of `answers.json`, and put back by one entry fixture that ranks after every other.
test("a row and a settings key an entry fixture adds are in the daemon's table for both censuses", () => {
  // The frozen rows: the tree below holds them in its `answers.json`, less what its entry adds.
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

// The premise both the census above and the daemon's settings records rest on, as
// `packages/daemon/internal/api/version.go` measures it at entry 193: `legionSettings` passes a
// key it does not name through whole, so a key no reader types is refused for nothing and no
// record holds it, and each key it types is a scalar, so no path below a typed key is typed and
// no record holds one either. A block that refused or stripped a key it does not name, or a typed
// key with keys of its own, departs from that measurement and is red here.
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

/** The kinds a key `legionSettings` types may be: a scalar, which holds no key below it. */
const SETTINGS_SCALAR_KINDS: Record<string, true> = {
  boolean: true,
  enum: true,
  literal: true,
  number: true,
  string: true,
};

test("every key legionSettings types is a scalar, so no path below a typed key is typed", () => {
  const shape = stateSettings().def.shape;
  // A schema typing no key would leave the check below holding for an empty table.
  expect(Object.keys(shape).length).toBeGreaterThan(0);
  const nested = Object.entries(shape).flatMap(([key, value]) => {
    // Unwrapped as the read-set census walks a schema: an optional or nullable key is the
    // schema it wraps.
    let node: z.core.$ZodType = value;
    while (node instanceof z.ZodOptional || node instanceof z.ZodNullable) {
      node = node.def.innerType;
    }
    const kind = node._zod.def.type;
    return SETTINGS_SCALAR_KINDS[kind] === true ? [] : [`${key} is a ${kind}`];
  });
  expect(nested).toEqual([]);
});

// ─────────────────────────────────────────────────────────────────────────────
// The read-set census: the answer schemas, held to the set of fields plugin code reads.
//
// `LEGION_ANSWER_READS` (`packages/contracts/src/legion-api.ts`) is the declared read set: one
// entry per field a read in plugin code names, by the schema's exported name and the path of the
// field within it. This census holds the schemas and that set to one another in three
// directions: a field the set does not name is optional, a name of the set is read somewhere in
// the consumer sources, and a field those sources read is named by the set.
//
// It reaches the answer schemas this client parses and no others: the roster is the schemas the
// parse sites above name, so an answer no plugin code parses — the operator and controller
// answers the Go CLI reads — is outside the census by that rule rather than by a list of names,
// and keeps every field the daemon always writes required.
//
// Both directions that read the sources match a read of a field below an answer's root by the
// field's name under its parent's name, as the source writes the two (`paused.by.kind`),
// whichever schema the value was taken from. A field at the root has no parent: it is matched by
// its bare name (nameOfRead), the third direction passes it over, and the set names it only where
// plugin code takes its value off that answer, or off the same node reached by another path (the
// issue record's root is the state's `issues{}`, so the record names what the `read_state`
// summary reads off the state's issues). So a consumer source takes each field below the
// root off its parent under the parent's own name: a field a helper reads off a parameter it was
// handed is named under the parameter, not under a field of the answer, and is no read this census
// sees, which is why `pauseSummary` (`packages/pi-legion/src/tools.ts`) takes each field off the
// state's own `paused` and `lastPause`. The limit of matching by name is known too: a property of
// some other object with the same name is read as a read of the field, which keeps the field
// required (the set may name it) instead of making it optional. That errs toward refusing a body
// the plugin could have read, not toward a plugin reading a field that is not there, which is the
// side this issue cares about.
// ─────────────────────────────────────────────────────────────────────────────

/** The directories whose TypeScript consumes a daemon answer, their test files left out: a test
 * reads a field to prove the schema, which is no plugin read of it. */
const CONSUMER_SOURCES = [
  "packages/pi-shared/src",
  "packages/pi-legion/src",
  "packages/pi-legion/extensions",
  "packages/claude-envoy/src",
];

const REPOSITORY_ROOT = path.resolve(import.meta.dir, "../../..");

/** Whether `value` is a zod schema this census can walk. */
function isSchema(value: unknown): value is z.ZodType {
  return (
    typeof value === "object" &&
    value !== null &&
    "def" in value &&
    "safeParse" in value &&
    typeof value.safeParse === "function"
  );
}

/** One field of one answer schema: the path from that schema's root, written as the read set
 * writes it — a record's value `{}`, a list's element `[]`, a union's option `|0` — the field's
 * own name, the name of the field it sits under (nothing at the schema's root), the object node
 * that declares it, whether the schema accepts a body without it, and whether it is the
 * discriminator of a union. The node is what tells one field reached at two paths from two
 * fields of the same name: the issue record is the state's `issues{}`, so `phase` at both paths
 * is one field, and the claim view stands at an issue's `architect` and under `workers{}.claim`
 * alike. */
interface AnswerField {
  readonly schema: string;
  readonly path: string;
  readonly name: string;
  readonly parent: string | undefined;
  readonly holder: object;
  readonly optional: boolean;
  readonly discriminator: boolean;
}

/** The node kinds the answer schemas are built from that hold no field below them. A kind
 * outside this list and the walk's own branches throws rather than taking its subtree out of
 * the census in silence, as the object census in `packages/contracts/src/legion-api.test.ts`
 * does. */
const READ_CENSUS_LEAF_KINDS: Record<string, true> = {
  boolean: true,
  enum: true,
  literal: true,
  number: true,
  string: true,
  unknown: true,
};

/** The field a path ends at, as a name alone: the last step with its `{}`, `[]` and `|0` marks
 * taken off. */
function endOfPath(path: string): string {
  const steps = path.split(".");
  return steps[steps.length - 1].replace(/(\{\}|\[\]|\|\d+)+$/, "");
}

/** The answer schemas `daemon-client.ts` parses, by the exported name each parse site names.
 * An answer outside this set is one no plugin code parses, and the census below leaves it and
 * its fields alone. */
const parsedSchemas = once(() => {
  const { sites, problems } = clientParseSites();
  // Fails closed, as the table census does: a call that pass could not read would otherwise
  // take its schema out of the census in silence.
  if (problems.length > 0) throw new Error(problems.join("; "));
  const named = new Set(sites.flatMap((site) => (site.schema === undefined ? [] : [site.schema])));
  if (named.size === 0) throw new Error("the census read no parse site of daemon-client.ts");
  return named;
});

/** Every field of every answer schema the client parses. The roster is derived from those parse
 * sites, so a schema a later change parses is walked with nobody adding a row here.
 *
 * A node two paths reach is walked at each of them, since the read set names a field at each
 * path that reaches it: the claim view is read at an issue's `architect` and sits under
 * `workers{}.claim` as well. The schemas hold no cycle — a cycle needs a `z.lazy`, which the
 * leaf-kind guard above would throw on — so the walk ends. */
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
      // The discriminator is read off the union itself, never from a name written here: a body
      // without it matches no member, so `.optional()` on it would state what the parse does
      // not do.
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

/** The declared read set, one string per entry: `<schema>.<path>`. */
const declaredReads = once((): Set<string> => {
  const declared = new Set<string>();
  for (const [schema, paths] of Object.entries(legionApi.LEGION_ANSWER_READS)) {
    for (const field of paths) declared.add(`${schema}.${field}`);
  }
  return declared;
});

/** Every `.ts` file of the consumer sources, its test files left out. */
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

/** No local name stands for a field: what `readFrom` takes where a file's own names are not
 * read, which is how `localNames` reads the file's bindings themselves. */
const NO_LOCAL_NAMES: ReadonlyMap<string, string> = new Map();

/** The node one step below `node`, where that step changes nothing about which field is read:
 * an index, a parenthesis, a `!` and an `as`, and the left side of a `??` or a `||`, whose
 * right side is the stand-in a source writes for a key the daemon did not serve. Undefined at a
 * node this walk goes no further down. */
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

/** What a property access reads from, where the source names it: the property below the access,
 * with everything `below` passes over on the way down, so `state.issues[key].phase` reads
 * `phase` of `issues` and a loop over `admission.blocked ?? []` reads an element of `blocked`.
 * A local name the file took from a field reads from that field (`localNames`), so `check.role`
 * of `const check = record.check` reads `role` of `check`. Undefined where what the access
 * reads from is no property of something else — a name bound to a call's answer, `this`. */
function readFrom(node: ts.Expression, locals: ReadonlyMap<string, string>): string | undefined {
  let base: ts.Node = node;
  for (let next = below(base); next !== undefined; next = below(base)) {
    base = next;
  }
  if (ts.isPropertyAccessExpression(base) && ts.isIdentifier(base.name)) return base.name.text;
  return ts.isIdentifier(base) ? locals.get(base.text) : undefined;
}

/**
 * The local names one file binds to a field of a value it read, each to that field's own name.
 * The sources read a record's check, an issue's architect and every row of the release records
 * through such a name, so without this the pair of a read would be lost at the binding.
 *
 * Three bindings take a field: a `const` of it (`const check = record.check`), a loop over a
 * list (`for (const resume of records.resumes)`) and a callback's element, which is the argument
 * before the callback (`countedBy(records.holds, (hold) => …)`) or what the method was called on
 * (`records.resumes.flatMap((resume) => …)`). A name is read one binding deep: the field a
 * binding takes is read from the source itself, never through another local name. A name the
 * file binds twice to different fields stands for neither, so a second binding of one name
 * widens no read.
 */
function localNames(source: ts.SourceFile): ReadonlyMap<string, string> {
  /** Undefined where the file binds the name to two fields of different names. */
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

/** What the consumer sources take the value of: every property name they read, and every
 * `<parent>.<field>` pair among those reads, by the first place the pair stands. A name is read
 * by a property access (`claim.state`), by an index written as a string (`row["state"]`) and by
 * an object pattern that binds it (`const { grantId } = grant`), which all take the value. A
 * pair stands where the source reads the field through a local name as well, since `readFrom`
 * takes the file's own bindings (`localNames`). */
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
  // Without this the two cases below would read a mistyped path as a field nothing requires.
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

  // The two fields that stay required whether or not the read set names them are the
  // discriminators, exempted above by what the union itself declares. Were that reading to stop
  // working the list would empty, and the case would hold nothing.
  const discriminators = fields
    .filter((field) => field.discriminator)
    .map((field) => `${field.schema}.${field.path}`);
  expect(discriminators.length).toBeGreaterThan(0);
  expect([...new Set(discriminators.map(endOfPath))].sort()).toEqual(["kind", "runtime"]);
});

/** How a consumer source names a read of one field: `<parent>.<field>` where the field sits
 * under another, and the field's own name at an answer's root, where the value holding the
 * answer carries no name of the contract's. */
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
  // Every row of one field, by the node it sits in and its own name: one field two paths reach
  // stands in one list, since `LegionIssueRecordResponse` is the state's `issues{}` and the claim
  // view stands at an issue's `architect` and under `workers{}.claim` alike. The node is told
  // from another by its place in this map, which no path of a schema could do.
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
  // The pair the source reads the field by, not the name alone: a bare name passes on any
  // `.state` or `.at` the consumer sources write, whatever it is a field of, so `architect.state`
  // would pass on a `.state` of something else entirely. The case below holds the other direction
  // by the same pair. A field two paths reach is read where either path's own name for it is
  // read: the issue record's `phase` is the state's `issues{}.phase`, one field of one node, and
  // this set names it at both.
  const unread = [...declaredReads()].flatMap((entry) => {
    const field = byPath.get(entry);
    // An entry that names no field at all is the first case's to report, not this one's.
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
  // This direction reaches the fields below an answer's root, where the source names the field
  // under the field it sits in and the pair tells it from a property of something else. A field
  // at the root is named under the value holding the answer, which carries no name of the
  // contract's, so no pair can be read for it and this direction leaves it to the case above.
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

test("R1 wait records pair outages, retain entry identity and exclude outside work", async () => {
  const records: Record<string, unknown>[] = [];
  const logging = spyOn(console, "error").mockImplementation((line: unknown) => {
    if (typeof line === "string" && line.startsWith("{")) records.push(JSON.parse(line));
  });
  const identity = {
    claimToken: "legion-acme-acme-1-tester",
    sessionId: "session-first",
    generation: 4,
  };
  let clock = 1_000;
  let attempts = 0;
  try {
    const result = await retryWhileDaemonRestarts(
      "handoff_complete",
      async (_signal, outside) => {
        clock += 100;
        await outside(async () => {
          clock += 9_000;
        });
        if (++attempts === 1) {
          identity.sessionId = "session-replacement";
          identity.generation = 5;
          throw Object.assign(new Error("refused"), { code: "ECONNREFUSED" });
        }
        return "applied";
      },
      {
        identity,
        now: () => clock,
        sleep: async (ms) => {
          clock += ms;
        },
      }
    );
    expect(result).toBe("applied");
    expect(records).toHaveLength(2);
    expect(
      records.map((record) => [
        record.phase,
        record.outcome,
        record.atMs,
        record.elapsedDaemonWaitMs,
      ])
    ).toEqual([
      ["start", "waiting", 1_000, 0],
      ["end", "success", 19_700, 700],
    ]);
    for (const record of records) {
      expect(record).toMatchObject({
        event: "daemon_wait",
        version: 1,
        producer: "ts-retry",
        claimToken: "legion-acme-acme-1-tester",
        sessionId: "session-first",
        generation: 4,
        operation: "handoff_complete",
      });
      expect(record.producerId).toBeString();
      expect(record.waitId).toBeString();
    }
    expect(records[0]?.producerId).toBe(records[1]?.producerId);
    expect(records[0]?.waitId).toBe(records[1]?.waitId);
  } finally {
    logging.mockRestore();
  }
});

test.each(["refused", "expired", "cancelled"] as const)(
  "R1 wait records end with %s without exposing daemon data",
  async (outcome) => {
    const records: Record<string, unknown>[] = [];
    const logging = spyOn(console, "error").mockImplementation((line: unknown) => {
      if (typeof line === "string" && line.startsWith("{")) records.push(JSON.parse(line));
    });
    const stop = new AbortController();
    let clock = 0;
    let attempts = 0;
    try {
      const peer = daemon(() => {
        if (++attempts === 1) return new Response("private proxy body", { status: 503 });
        return Response.json(
          { error: "private refusal body", code: "HANDOFF_ALREADY_RECORDED" },
          { status: 409 }
        );
      });
      const client = createLegionDaemonClient("http://daemon.test", {
        pluginContract: CONTRACT,
        fetch: peer.fetch,
      });
      await expect(
        retryWhileDaemonRestarts("handoff_complete", (signal) => client.health({ signal }), {
          identity: {
            claimToken: "legion-acme-acme-2-tester",
            sessionId: "session-end",
            generation: 7,
          },
          signal: stop.signal,
          now: () => clock,
          policy: { kind: "bounded", budgetMs: 500 },
          sleep: async () => {
            if (outcome === "cancelled") stop.abort();
            else clock += outcome === "expired" ? 500 : 100;
          },
        })
      ).rejects.toBeDefined();
      expect(records.map((record) => [record.phase, record.outcome])).toEqual([
        ["start", "waiting"],
        ["end", outcome],
      ]);
      expect(records[0]?.waitId).toBe(records[1]?.waitId);
      const encoded = JSON.stringify(records);
      expect(encoded).not.toContain("private");
      expect(encoded).not.toContain("HANDOFF_ALREADY_RECORDED");
      expect(encoded).not.toContain("http:");
    } finally {
      logging.mockRestore();
    }
  }
);

test("R1 wait records omit healthy calls and isolate concurrent identities", async () => {
  const records: Record<string, unknown>[] = [];
  const logging = spyOn(console, "error").mockImplementation((line: unknown) => {
    if (typeof line === "string" && line.startsWith("{")) records.push(JSON.parse(line));
  });
  try {
    const identity = {
      claimToken: "legion-acme-acme-3-tester",
      sessionId: "healthy",
      generation: 1,
    };
    await retryWhileDaemonRestarts("claims/ready", async () => undefined, { identity });
    expect(records).toEqual([]);
    await Promise.all(
      ["session-a", "session-b"].map(async (sessionId) => {
        let attempts = 0;
        await retryWhileDaemonRestarts(
          "claims/ready",
          async () => {
            if (++attempts === 1)
              throw Object.assign(new Error("refused"), { code: "ECONNREFUSED" });
          },
          { identity: { ...identity, sessionId }, sleep: async () => undefined }
        );
      })
    );
    const starts = records.filter((record) => record.phase === "start");
    expect(new Set(starts.map((record) => record.waitId)).size).toBe(2);
    for (const start of starts) {
      expect(
        records.filter((record) => record.waitId === start.waitId).map((record) => record.sessionId)
      ).toEqual([start.sessionId, start.sessionId]);
    }
  } finally {
    logging.mockRestore();
  }
});

function credentialURLFixture(): string {
  const url = new URL("http://private-host.invalid/");
  url.username = "private-user";
  url.password = fixtureSecret("private");
  return url.href;
}

test.each(["response detail", "transport URL"] as const)(
  "R1 wait records and retry notices redact %s without replacing thrown errors",
  async (source) => {
    const lines: string[] = [];
    const logging = spyOn(console, "error").mockImplementation((line: unknown) =>
      lines.push(String(line))
    );
    const first =
      source === "response detail"
        ? new LegionDaemonApiError(
            "POST",
            "/claims/ready",
            503,
            undefined,
            "private-body-and-secret",
            false,
            0
          )
        : Object.assign(new Error(credentialURLFixture()), {
            code: "ECONNREFUSED",
          });
    const terminal = new Error("terminal call failure");
    let attempts = 0;
    try {
      await expect(
        retryWhileDaemonRestarts(
          "claims/ready",
          async () => {
            if (++attempts === 1) throw first;
            throw terminal;
          },
          {
            identity: {
              claimToken: "legion-acme-acme-1-tester",
              sessionId: "safe-session",
              generation: 1,
            },
            sleep: async () => undefined,
            onRetrying: (line) => lines.push(line),
          }
        )
      ).rejects.toBe(terminal);
      expect(attempts).toBe(2);
      expect(lines.length).toBeGreaterThan(2);
      expect(lines.join("\n")).not.toContain("private-");
      expect(lines.join("\n")).not.toContain("http:");
    } finally {
      logging.mockRestore();
    }
  }
);

test("R1 wait records admit the existing stopped-report operation label", async () => {
  const records: Record<string, unknown>[] = [];
  const logging = spyOn(console, "error").mockImplementation((line: unknown) => {
    if (typeof line === "string" && line.startsWith("{")) records.push(JSON.parse(line));
  });
  let attempts = 0;
  try {
    await retryWhileDaemonRestarts(
      "the stopped stall watch's report",
      async () => {
        if (++attempts === 1) throw Object.assign(new Error("refused"), { code: "ECONNREFUSED" });
      },
      {
        identity: {
          claimToken: "legion-acme-acme-1-tester",
          sessionId: "stopped-session",
          generation: 1,
        },
        sleep: async () => undefined,
      }
    );
    expect(records.map((record) => [record.operation, record.phase])).toEqual([
      ["the stopped stall watch's report", "start"],
      ["the stopped stall watch's report", "end"],
    ]);
  } finally {
    logging.mockRestore();
  }
});

test("R1 wait records reject URL-shaped identity without changing the call", async () => {
  const lines: string[] = [];
  const logging = spyOn(console, "error").mockImplementation((line: unknown) =>
    lines.push(String(line))
  );
  let attempts = 0;
  try {
    await expect(
      retryWhileDaemonRestarts(
        "claims/ready",
        async () => {
          if (++attempts === 1) throw Object.assign(new Error("refused"), { code: "ECONNREFUSED" });
          return "accepted";
        },
        {
          identity: {
            claimToken: "legion-acme-acme-1-tester",
            sessionId: credentialURLFixture(),
            generation: 1,
          },
          sleep: async () => undefined,
        }
      )
    ).resolves.toBe("accepted");
    expect(attempts).toBe(2);
    expect(lines.filter((line) => line.startsWith("{"))).toEqual([]);
    expect(lines.join("\n")).not.toContain("private-");
    expect(lines.join("\n")).not.toContain("http:");
  } finally {
    logging.mockRestore();
  }
});

// What fetch rejects with when it got no answer from the daemon, as each runtime a session may run
// under answers it: Bun 1.4 a TypeError, Bun 1.3 a plain Error whose code for a refused port is
// `ConnectionRefused`, and for a name that does not resolve `ConnectionRefused` and
// `FailedToOpenSocket` on alternate lookups (measured on Bun 1.4.4 and 1.3.14). A refusal or an
// unresolved name reached no daemon; a reset may have reached it. Either way the outer retry, which
// owns transport outages, asks `claims/ready` again.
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
    await retryWhileDaemonRestarts(
      "claims/ready",
      () =>
        callReadyWithRetry(
          "claims/ready",
          async () => {
            attempts += 1;
            if (attempts === 1) throw failed;
          },
          { log: () => undefined },
          async () => undefined
        ),
      { sleep: async () => {} }
    );
    expect(attempts).toBe(2);
  }
);
