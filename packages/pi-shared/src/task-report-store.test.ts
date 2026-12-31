import { Database } from "bun:sqlite";
import { expect, test } from "bun:test";
import path from "node:path";
import { bearerCredential } from "@legion/envoy-client/bearer";
import { DispatchClient } from "@legion/envoy-client/dispatch-http";
import { sessionDirectory } from "@legion/envoy-client/dispatch-session-directory";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { createLegionDaemonClient } from "./daemon-client";
import { executePhaseOp, type PhaseOpRuntime, replayPendingTaskReports } from "./legion-phase-ops";
import { taskReportWaits } from "./task-report-store";

const stateDirectory = temporaryDirectories("legion-task-report-store");
const run = "00000000-0000-4000-8000-000000000301";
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

function reporting(session: string, hold = 30_000) {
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
  const dispatch = async () =>
    new DispatchClient("http://dispatch.test", bearerCredential("session-token"), (async (
      _input,
      init
    ) => {
      sent.push({
        key: new Headers(init?.headers).get("Idempotency-Key"),
        body: String(init?.body),
      });
      return answer();
    }) as typeof fetch);
  const sleep = async (ms: number) => {
    waits.push(ms);
    clock += ms;
    if (ms < hold) return;
    holding.resolve();
    await held.promise;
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
    restart: { now: () => clock, sleep },
  };
  return {
    sent,
    waits,
    told,
    warned,
    receipt,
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
  session.answers(() => {
    if (session.sent.length > 1) throw new Error("lost response");
    return unconfirmed();
  });
  const answer = await session.report();
  expect(answer).toEqual({ status: "pending", commit, note: expect.stringContaining(UNCONFIRMED) });
  expect(answer.note).toContain("End your turn. Do not repeat this call");
  expect(session.waits.slice(0, 5)).toEqual([1_000, 2_000, 4_000, 8_000, 16_000]);
  expect(session.sent).toHaveLength(6);

  await session.holding();
  expect(await session.report()).toEqual(answer);
  expect(await session.report("Said again in other words.")).toEqual(answer);
  expect(session.sent).toHaveLength(6);

  session.wake();
  await session.holding();
  expect(session.sent).toHaveLength(7);
  session.answers(() => {
    throw new Error("lost response");
  });
  session.wake();
  await session.holding();
  session.answers(() => Response.json(session.receipt));
  session.wake();
  await until("the receipt to be kept", () => session.rows("settled_reports") === 1);

  expect(session.rows("pending_reports")).toBe(0);
  expect(session.waits.slice(5)).toEqual([30_000, 30_000, 30_000]);
  expect(new Set(session.sent.map((request) => JSON.stringify(request))).size).toBe(1);
  expect(session.told).toEqual([]);
  expect(await session.report()).toEqual(session.receipt);
});

test("a refusal that comes after the call answered reaches the agent once, also across a restart", async () => {
  const session = reporting("ses_refused");
  expect(await session.report()).toMatchObject({ status: "pending" });
  await session.holding();
  session.answers(refused);
  session.wake();
  await until("the agent to be told", () => session.told.length > 0);
  expect(session.told).toEqual([expect.stringContaining("RUN_REPORT_CONFLICT: the run ended")]);
  await until("the refused report to end", () => session.rows("pending_reports") === 0);

  await session.replay();
  expect(session.told).toHaveLength(1);
  expect(session.sent).toHaveLength(7);
  await expect(session.report()).rejects.toThrow("RUN_REPORT_CONFLICT: the run ended");

  session.answers(unconfirmed);
  expect(await session.report("Corrected.")).toMatchObject({ status: "pending" });
  session.answers(refused);
  await expect(session.report()).rejects.toThrow("RUN_REPORT_CONFLICT: the run ended");
});

test("a refusal that no message can carry ends the wait, answers a repeat, and is told when the inbox is back", async () => {
  const session = reporting("ses_untold");
  await session.report();
  expect(taskReportWaits("ses_untold", "task-1")).toBe(true);
  await session.holding();
  session.inboxOpen(false);
  session.answers(refused);
  session.wake();
  await until("the wait to end", () => !taskReportWaits("ses_untold", "task-1"));
  await session.holding();
  expect(session.rows("pending_reports")).toBe(1);
  await expect(session.report()).rejects.toThrow("RUN_REPORT_CONFLICT: the run ended");
  await session.replay();
  await session.replay();
  expect(session.sent).toHaveLength(10);
  const late = Promise.withResolvers<Response>();
  session.answers(() => late.promise);
  const replayed = session.replay();
  await until("the last replay to send", () => session.sent.length === 11);

  session.inboxOpen(true);
  session.wake();
  await until("the refused report to end", () => session.rows("refused_reports") === 1);
  late.resolve(refused());
  await settled("the last replay to end", replayed);
  expect(session.told).toEqual([expect.stringContaining("RUN_REPORT_CONFLICT: the run ended")]);
  expect(session.rows("pending_reports")).toBe(0);
  await session.replay();
  expect(session.sent).toHaveLength(11);
});

test("a restart sends a saved report through the same sender: the call answers at once and a refusal reaches the agent", async () => {
  const session = reporting("ses_restarted", 0);
  session.answers(() => {
    throw new Error("lost response");
  });
  await expect(session.report()).rejects.toThrow("Dispatch did not confirm the task report.");
  session.answers(unconfirmed);
  await session.replay();
  await session.replay();
  expect(taskReportWaits("ses_restarted", "task-2")).toBe(false);
  expect(await session.report()).toMatchObject({
    status: "pending",
    note: expect.stringContaining(UNCONFIRMED),
  });
  expect(taskReportWaits("ses_restarted", "task-1")).toBe(true);
  expect(session.sent).toHaveLength(2);

  session.answers(refused);
  session.wake();
  await until("the agent to be told", () => session.told.length > 0);
  expect(session.told).toEqual([expect.stringContaining("RUN_REPORT_CONFLICT: the run ended")]);
  expect(session.warned).toEqual([
    expect.stringContaining(UNCONFIRMED),
    expect.stringContaining(UNCONFIRMED),
  ]);
});

test("only the work whose report waits for Dispatch counts as reported", async () => {
  const session = reporting("ses_waiting");
  expect(taskReportWaits("ses_waiting", "task-1")).toBe(false);
  await session.report();
  const later = "00000000-0000-4000-8000-000000000401";
  expect(taskReportWaits("ses_waiting", `task:LEGION-208:${later}:1:3:build`)).toBe(false);
  expect(taskReportWaits("ses_waiting", `task:LEGION-208:${run}:2:3:build`)).toBe(false);
  expect(taskReportWaits("ses_waiting", `task:LEGION-208:${run}:1:3:build`)).toBe(true);
  expect(taskReportWaits("ses_other", "task-1")).toBe(false);
  expect(taskReportWaits("ses_waiting", "task-1")).toBe(true);
  expect(taskReportWaits("ses_waiting", "task-2")).toBe(false);
  await session.holding();
  session.answers(() => Response.json(session.receipt));
  session.wake();
  await until("the wait to end", () => !taskReportWaits("ses_waiting", "task-1"));
  expect(session.rows("settled_reports")).toBe(1);
});
