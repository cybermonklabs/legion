import { Database } from "bun:sqlite";
import { afterEach, expect, test } from "bun:test";
import path from "node:path";
import { bearerCredential } from "@legion/envoy-client/bearer";
import { DispatchClient } from "@legion/envoy-client/dispatch-http";
import { sessionDirectory } from "@legion/envoy-client/dispatch-session-directory";
import { restoreEnvironment } from "@legion/test-fixtures/environment";
import { loopbackHost } from "@legion/test-fixtures/loopback-host";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { createLegionDaemonClient } from "./daemon-client";
import { executePhaseOp, type PhaseOpRuntime, replayPendingTaskReports } from "./legion-phase-ops";
import { taskReportWaits } from "./task-report-store";

const stateDirectory = temporaryDirectories("legion-task-report-store");
const run = "00000000-0000-4000-8000-000000000301";
const task = `task:LEGION-208:${run}:1:3:build`;
const commit = "a".repeat(40);
const pull = { repository: "acme/widgets", number: 16, repository_id: 282, pull_id: 723 };
const body = JSON.stringify({ head: commit, pull_request: pull, note: "Implemented." });
const UNCONFIRMED =
  "Dispatch cannot confirm the original identity of acme/widgets#16 yet: GitHub did not answer with both IDs. Keep this report pending and retry the same submission.";
const unconfirmed = () =>
  Response.json(
    { code: "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE", error: UNCONFIRMED },
    { status: 503 }
  );
const refused = () =>
  Response.json({ code: "RUN_REPORT_CONFLICT", error: "the run ended" }, { status: 409 });

const proxyNames = [
  "HTTP_PROXY",
  "HTTPS_PROXY",
  "ALL_PROXY",
  "http_proxy",
  "https_proxy",
  "all_proxy",
];
const stopServers: Array<() => void | Promise<void>> = [];
restoreEnvironment(proxyNames);
afterEach(async () => {
  await Promise.all(stopServers.splice(0).map((stop) => stop()));
});

function reporting(
  session: string,
  hold = 30_000,
  hostSignal?: AbortSignal,
  callSignal?: AbortSignal
) {
  const env = {
    LEGION_ISSUE: "LEGION-208",
    LEGION_WORKSPACE: "/state/workspaces/acme/widgets/legion-208",
    DISPATCH_STATE_DIR: stateDirectory(),
  };
  const sent: Array<{ key: string | null; body: string }> = [];
  const waits: number[] = [];
  const told: string[] = [];
  const warned: string[] = [];
  let clock = 0;
  let answer: () => Response | Promise<Response> = unconfirmed;
  let held = Promise.withResolvers<void>();
  let holding = Promise.withResolvers<void>();
  const receipt = {
    id: "00000000-0000-4000-8000-000000000303",
    issue: "LEGION-208",
    run,
    launch: 1,
    session,
    summary: "Implemented.",
    commit,
    body,
    pull_request: pull,
    status: "accepted",
  };
  for (const name of proxyNames) delete process.env[name];
  const server = Bun.serve({
    hostname: loopbackHost(),
    port: 0,
    async fetch(request) {
      if (
        request.method !== "PUT" ||
        new URL(request.url).pathname !== `/api/v2/issues/LEGION-208/runs/${run}/reports`
      ) {
        return new Response(null, { status: 404 });
      }
      sent.push({ key: request.headers.get("Idempotency-Key"), body: await request.text() });
      return answer();
    },
  });
  stopServers.push(() => server.stop(true));
  const dispatch = async () =>
    new DispatchClient(server.url.origin, bearerCredential("session-token"));
  const confirm = () => {
    const key = sent.at(-1)?.key;
    if (key == null) throw new Error("report lacked its key");
    return Response.json(receipt, { headers: { "Idempotency-Key": key } });
  };
  const sleep = async (ms: number, signal?: AbortSignal) => {
    waits.push(ms);
    clock += ms;
    if (ms < hold) return;
    holding.resolve();
    await held.promise;
    signal?.throwIfAborted();
  };
  let inbox = true;
  const tellAgent = (message: string) => {
    if (!inbox) throw new Error("the inbox is closed");
    told.push(message);
  };
  const ops: PhaseOpRuntime = {
    daemon: createLegionDaemonClient("http://daemon.test", {
      pluginContract: 60,
      fetch: (async () => {
        throw new Error("a bound report asks the daemon nothing");
      }) as unknown as typeof fetch,
    }),
    claim: {
      sessionID: session,
      tree: "LEGION-208",
      issue: "LEGION-208",
      role: "implementer",
      secret: "U2VjcmV0",
      claimToken: "legion-legion-legion-208-implementer",
      generation: 5,
    },
    build: { name: "@sjawhar/pi-legion", version: "1.0.0", pluginContract: 60 },
    env,
    handoffReport: async (_issue, _role, report) => ({ commit, report: report ?? "" }),
    branchHead: async () => "",
    dispatch,
    tellAgent,
    restart: {
      now: () => clock,
      sleep,
      ...(callSignal === undefined ? {} : { signal: callSignal }),
    },
    reportHostSignal: hostSignal,
  };
  return {
    sent,
    waits,
    told,
    warned,
    receipt,
    confirm,
    answers(next: () => Response | Promise<Response>) {
      answer = next;
    },
    inboxOpen(open: boolean) {
      inbox = open;
    },
    holding: () => settled("the sender to wait", holding.promise),
    wake() {
      const standing = held;
      held = Promise.withResolvers();
      holding = Promise.withResolvers();
      standing.resolve();
    },
    report: (summary = "Implemented.") =>
      settled(
        "the answer to handoff_complete",
        executePhaseOp(ops, {
          op: "handoff_complete",
          summary,
          report: body,
          task_report: {
            run,
            launch: 1,
            binding_id: "00000000-0000-4000-8000-000000000302",
            phase: "implementing",
            report_write_route: "reports",
          },
        })
      ),
    replay: () =>
      replayPendingTaskReports({
        session,
        env,
        dispatch,
        tellAgent,
        sleep,
        warn: (message) => warned.push(message),
      }),
    rows(table: "pending_reports" | "settled_reports" | "refused_reports") {
      const file = path.join(sessionDirectory(env, session), "legion-task-reports.sqlite");
      const store = new Database(file, { readonly: true });
      try {
        return store.query(`SELECT identity FROM ${table}`).all().length;
      } finally {
        store.close();
      }
    },
  };
}

test("a report Dispatch cannot confirm answers its call within a minute, and one sender goes on until the receipt", async () => {
  const session = reporting("ses_unconfirmed");
  const answer = await session.report();
  expect(answer).toEqual({ status: "pending", commit, note: expect.stringContaining(UNCONFIRMED) });
  expect(session.waits.slice(0, 5)).toEqual([1_000, 2_000, 4_000, 8_000, 16_000]);
  expect(session.sent).toHaveLength(6);

  await session.holding();
  expect(await session.report()).toEqual(answer);
  expect(await session.report("Said again in other words.")).toEqual(answer);
  expect(session.sent).toHaveLength(6);

  session.answers(() => new Response(null, { status: 502 }));
  session.wake();
  await session.holding();
  expect(session.sent).toHaveLength(7);
  session.answers(unconfirmed);
  session.wake();
  await session.holding();
  expect(session.sent).toHaveLength(8);
  session.answers(session.confirm);
  session.wake();
  await until("the receipt to be kept", () => session.rows("settled_reports") === 1);

  expect(session.rows("pending_reports")).toBe(0);
  expect(session.waits.slice(5)).toEqual([30_000, 30_000, 30_000]);
  expect(new Set(session.sent.map((request) => JSON.stringify(request))).size).toBe(1);
  expect(session.told).toEqual([]);
  expect(await session.report()).toEqual(session.receipt);
});

test("an unconfirmed answer after acknowledgement reaches the agent and leaves the report recoverable", async () => {
  const session = reporting("ses_refused");
  expect(await session.report()).toMatchObject({ status: "pending" });
  await session.holding();
  session.answers(refused);
  session.wake();
  await until("the agent to be told", () => session.told.length > 0);
  expect(session.told).toEqual([expect.stringContaining("RUN_REPORT_CONFLICT")]);
  expect(session.rows("pending_reports")).toBe(1);
  expect(session.rows("refused_reports")).toBe(0);
  expect(session.sent).toHaveLength(7);

  session.answers(session.confirm);
  await session.replay();
  expect(session.told).toHaveLength(1);
  expect(session.sent).toEqual(Array(8).fill(session.sent[0]));
  expect(session.rows("settled_reports")).toBe(1);
  expect(session.rows("pending_reports")).toBe(0);
});

test("a blocked inbox delays its notice while the same saved report can still recover", async () => {
  const session = reporting("ses_untold");
  await session.report();
  expect(taskReportWaits("ses_untold", task)).toBe(true);
  await session.holding();
  session.inboxOpen(false);
  session.answers(refused);
  session.wake();
  await until("the wait to end", () => !taskReportWaits("ses_untold", task));
  await session.holding();
  expect(session.rows("pending_reports")).toBe(1);
  await expect(session.report()).rejects.toMatchObject({
    code: "RUN_REPORT_CONFLICT",
    status: 409,
  });
  const receipt = Promise.withResolvers<Response>();
  session.answers(() => receipt.promise);
  const replayed = session.replay();
  await until("the recovery request to send", () => session.sent.length === 9);
  const joined = session.replay();
  session.inboxOpen(true);
  session.wake();
  await until("the inbox to receive the notice", () => session.told.length > 0);
  expect(session.told).toEqual([expect.stringContaining("RUN_REPORT_CONFLICT")]);
  receipt.resolve(session.confirm());
  await settled("both replay calls to end", Promise.all([replayed, joined]));
  expect(session.sent).toEqual(Array(9).fill(session.sent[0]));
  expect(session.rows("pending_reports")).toBe(0);
  expect(session.rows("refused_reports")).toBe(0);
  expect(session.rows("settled_reports")).toBe(1);
});

test("a repeated handoff joins an in-flight startup recovery on the same saved row", async () => {
  const session = reporting("ses_restarted", 0);
  session.answers(() => new Response(null, { status: 502 }));
  await expect(session.report()).rejects.toMatchObject({ status: 502 });
  const receipt = Promise.withResolvers<Response>();
  session.answers(() => receipt.promise);
  const replayed = session.replay();
  await until("the startup request to send", () => session.sent.length === 2);
  const repeated = session.report();
  expect(taskReportWaits("ses_restarted", task)).toBe(false);
  receipt.resolve(session.confirm());
  expect(await repeated).toEqual(session.receipt);
  await settled("startup recovery to finish", replayed);
  expect(session.sent).toEqual(Array(2).fill(session.sent[0]));
  expect(session.warned).toEqual([]);
  expect(session.rows("settled_reports")).toBe(1);
});

test("only the work whose report waits for Dispatch counts as reported", async () => {
  const session = reporting("ses_waiting");
  expect(taskReportWaits("ses_waiting", task)).toBe(false);
  await session.report();
  const later = "00000000-0000-4000-8000-000000000401";
  expect(taskReportWaits("ses_waiting", `task:LEGION-208:${later}:1:3:build`)).toBe(false);
  expect(taskReportWaits("ses_waiting", `task:LEGION-208:${run}:2:3:build`)).toBe(false);
  expect(taskReportWaits("ses_waiting", task)).toBe(true);
  expect(taskReportWaits("ses_other", task)).toBe(false);
  expect(taskReportWaits("ses_waiting", "phase:LEGION-208:3:tester:84")).toBe(false);
  expect(taskReportWaits("ses_waiting", undefined)).toBe(false);
  await session.holding();
  session.answers(session.confirm);
  session.wake();
  await until("the wait to end", () => !taskReportWaits("ses_waiting", task));
  expect(session.rows("settled_reports")).toBe(1);
});

test("a 400 after an unanswered report keeps its exact pending submission", async () => {
  const session = reporting("ses_untrusted_input");
  const origin = new Map<string, string>();
  session.answers(() => {
    const { key, body } = session.sent.at(-1)!;
    if (key === null) throw new Error("report lacked its key");
    origin.set(key, body);
    return new Response(null, { status: 502 });
  });
  await expect(session.report()).rejects.toMatchObject({ status: 502 });
  session.answers(() =>
    Response.json(
      { code: "RUN_REPORT_INPUT", error: "the saved task report could not be accepted" },
      { status: 400 }
    )
  );
  await expect(session.report()).rejects.toMatchObject({ code: "RUN_REPORT_INPUT", status: 400 });
  const original = session.sent[0]!;
  expect(origin.size).toBe(1);
  expect(origin.get(original.key!)).toBe(original.body);
  expect([
    session.rows("pending_reports"),
    session.rows("refused_reports"),
    session.rows("settled_reports"),
  ]).toEqual([1, 0, 0]);
  session.answers(() => {
    const { key, body } = session.sent.at(-1)!;
    if (key === null || origin.get(key) !== body) return new Response(null, { status: 409 });
    return Response.json(session.receipt, { headers: { "Idempotency-Key": key } });
  });
  expect(await session.report()).toEqual(session.receipt);
  expect(session.sent).toEqual([original, original, original]);
  expect(session.rows("settled_reports")).toBe(1);
  expect(origin.size).toBe(1);
});

test("startup retries a typed provider response after an unanswered send under the original key", async () => {
  const session = reporting("ses_startup_prior_send", 0);
  session.answers(() => new Response(null, { status: 502 }));
  await expect(session.report()).rejects.toMatchObject({ status: 502 });
  const original = session.sent[0]!;
  expect(original.key).not.toBeNull();
  expect(session.rows("pending_reports")).toBe(1);
  session.answers(unconfirmed);
  await session.replay();
  await session.holding();
  expect(session.sent).toEqual([original, original]);
  expect(session.waits).toEqual([1_000]);
  expect(session.rows("pending_reports")).toBe(1);
  session.answers(session.confirm);
  session.wake();
  await until(
    "the echoed receipt to settle the operation",
    () => session.rows("settled_reports") === 1
  );
  expect(session.sent).toEqual([original, original, original]);
  expect(session.rows("pending_reports")).toBe(0);
});

test("ending the host cancels a clean provider wait after acknowledging the saved report", async () => {
  const host = new AbortController();
  const session = reporting("ses_ended_host", 30_000, host.signal);
  expect(await session.report()).toMatchObject({ status: "pending" });
  await session.holding();
  expect(session.sent).toHaveLength(6);
  expect(taskReportWaits("ses_ended_host", task)).toBe(true);
  host.abort();
  session.answers(session.confirm);
  session.wake();
  await until(
    "the stopped host to release its sender",
    () => !taskReportWaits("ses_ended_host", task)
  );
  expect(session.sent).toHaveLength(6);
  expect(session.rows("pending_reports")).toBe(1);
  expect(session.rows("settled_reports")).toBe(0);
});

test("a first named input refusal lets a corrected report use a new request key", async () => {
  const session = reporting("ses_first_input_refusal");
  session.answers(() =>
    Response.json(
      { code: "RUN_REPORT_INPUT", error: "the summary must name the work" },
      { status: 400 }
    )
  );
  await expect(session.report()).rejects.toMatchObject({ code: "RUN_REPORT_INPUT", status: 400 });
  expect(session.rows("pending_reports")).toBe(0);
  expect(session.rows("refused_reports")).toBe(1);
  expect(session.rows("settled_reports")).toBe(0);
  session.answers(() => {
    const request = session.sent.at(-1)!;
    return Response.json(
      { ...session.receipt, summary: "Name the work." },
      { headers: { "Idempotency-Key": request.key! } }
    );
  });
  expect(await session.report("Name the work.")).toMatchObject({ summary: "Name the work." });
  expect(session.sent).toHaveLength(2);
  expect(session.sent[0]!.key).not.toBeNull();
  expect(session.sent[1]!.key).not.toBeNull();
  expect(session.sent[1]!.key).not.toBe(session.sent[0]!.key);
  expect(session.rows("refused_reports")).toBe(1);
  expect(session.rows("settled_reports")).toBe(1);
});

test("ending the call after acknowledgement leaves the sender alive until the host ends", async () => {
  const host = new AbortController();
  const call = new AbortController();
  const session = reporting("ses_ended_call", 30_000, host.signal, call.signal);
  expect(await session.report()).toMatchObject({ status: "pending" });
  await session.holding();
  call.abort();
  session.answers(session.confirm);
  session.wake();
  await until("the host sender to keep the receipt", () => session.rows("settled_reports") === 1);
  expect(session.sent).toEqual(Array(7).fill(session.sent[0]));
  host.abort();
});
