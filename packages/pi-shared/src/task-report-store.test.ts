import { Database } from "bun:sqlite";
import { expect, test } from "bun:test";
import path from "node:path";
import { setImmediate } from "node:timers/promises";
import { IDEMPOTENCY_KEY_IN_FLIGHT } from "@legion/contracts";
import type { LegionOwed } from "@legion/contracts/legion-api";
import { bearerCredential } from "@legion/envoy-client/bearer";
import { DispatchClient } from "@legion/envoy-client/dispatch-http";
import { sessionDirectory } from "@legion/envoy-client/dispatch-session-directory";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { createLegionDaemonClient } from "./daemon-client";
import {
  type ClaimCapability,
  executePhaseOp,
  type PhaseOpRuntime,
  replayPendingTaskReports,
  taskReportWaitPublisher,
} from "./legion-phase-ops";
import type * as TaskReportStoreModule from "./task-report-store";
import {
  type TaskReportIdentity,
  TaskReportStore,
  type TaskReportWaitPublisher,
  taskReportWaits,
} from "./task-report-store";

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
const DIFFERENT_REPORT =
  "Dispatch holds a different report for this launch. This report was not taken. No further report is needed.";
const REPLACED_REPORT = {
  ok: false,
  replaced: true,
  error: "Another report replaced this one.",
} as const;
const refused = () =>
  Response.json({ code: "RUN_REPORT_CONFLICT", error: "the run ended" }, { status: 409 });
const conflict = () =>
  Response.json(
    { code: "RUN_REPORT_CONFLICT", error: "this submission already holds different report facts" },
    { status: 409 }
  );

function receiptFor(session: string) {
  return {
    id: "00000000-0000-4000-8000-000000000303",
    issue: "LEGION-208",
    run,
    launch: 1,
    session,
    summary: "Implemented.",
    commit,
    body,
    pull_request: pull,
    status: "accepted" as const,
  };
}

function reporting(session: string, hold = 30_000, publishWait?: TaskReportWaitPublisher) {
  const env = {
    LEGION_ISSUE: "LEGION-208",
    LEGION_WORKSPACE: "/state/workspaces/acme/widgets/legion-208",
    DISPATCH_STATE_DIR: stateDirectory(),
  };
  const sent: Array<{ key: string | null; body: string }> = [];
  const calls: string[] = [];
  const waits: number[] = [];
  const told: string[] = [];
  const warned: string[] = [];
  let clock = 0;
  let answer: () => Response | Promise<Response> = unconfirmed;
  let held = Promise.withResolvers<void>();
  let holding = Promise.withResolvers<void>();
  const receipt = receiptFor(session);
  const dispatch = async () =>
    new DispatchClient(
      "http://dispatch.test",
      bearerCredential("session-token"),
      (async (input, init) => {
        calls.push(`${init?.method} ${new URL(String(input)).pathname}`);
        sent.push({
          key: new Headers(init?.headers).get("Idempotency-Key"),
          body: String(init?.body),
        });
        return answer();
      }) as typeof fetch,
      { retryNoRoute: false }
    );
  const sleep = async (ms: number) => {
    waits.push(ms);
    clock += ms;
    if (ms < hold) return;
    holding.resolve();
    await held.promise;
  };
  let inbox = true;
  let checkoutMoved = false;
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
    handoffReport: async (_issue, _role, report) => {
      if (checkoutMoved) throw new Error("the checkout moved past the reported head");
      return { commit, report: report ?? "" };
    },
    branchHead: async () => "",
    dispatch,
    tellAgent,
    publishWait,
    restart: { now: () => clock, sleep },
  };
  return {
    ops,
    sent,
    calls,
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
    moveCheckout() {
      checkoutMoved = true;
    },
    holding: () => settled("the sender to wait", holding.promise),
    wake(at = clock) {
      clock = at;
      const standing = held;
      held = Promise.withResolvers();
      holding = Promise.withResolvers();
      standing.resolve();
    },
    report: (summary = "Implemented.", pullRequest: typeof pull | null = pull) =>
      settled(
        "the answer to handoff_complete",
        executePhaseOp(ops, {
          op: "handoff_complete",
          summary,
          report: JSON.stringify({ ...JSON.parse(body), pull_request: pullRequest ?? undefined }),
          task_report: {
            run,
            launch: 1,
            binding_id: "00000000-0000-4000-8000-000000000302",
            phase: "implementing",
            report_write_route: "reports",
          },
        })
      ),
    replay: (launched: NodeJS.ProcessEnv = {}) =>
      replayPendingTaskReports({
        session,
        env: { ...env, ...launched },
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
  expect(answer.note).toContain("Otherwise, end your turn.");
  expect(session.waits.slice(0, 5)).toEqual([1_000, 2_000, 4_000, 8_000, 16_000]);
  expect(session.sent).toHaveLength(6);

  await session.holding();
  expect(await session.report()).toEqual(answer);
  expect(await session.report("Said again in other words.")).toEqual(answer);
  expect(answer.note).toContain("correct it and call again");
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

const REPORTS = `/api/internal/issues/LEGION-208/runs/${run}/reports`;
const heldKey = (code: string) => () =>
  Response.json({ code, error: "the first request under this key decides" }, { status: 409 });

test("a report whose first send still runs is sent again under its key", async () => {
  const session = reporting("ses_key_in_flight");
  session.answers(() =>
    session.sent.length === 1 ? heldKey("KEY_IN_FLIGHT")() : Response.json(session.receipt)
  );

  expect(await session.report()).toEqual(session.receipt);

  expect(session.calls).toEqual([`POST ${REPORTS}`, `POST ${REPORTS}`]);
  expect(session.sent[1]).toEqual(session.sent[0]);
  expect(session.rows("settled_reports")).toBe(1);
  expect(session.rows("refused_reports")).toBe(0);
});

test("a report that Dispatch took without an answer gets its receipt under a new key", async () => {
  const session = reporting("ses_key_committed");
  session.answers(() =>
    session.sent.length === 1 ? heldKey("KEY_COMMITTED")() : Response.json(session.receipt)
  );

  expect(await session.report()).toEqual(session.receipt);

  expect(session.calls).toEqual([`POST ${REPORTS}`, `POST ${REPORTS}`]);
  expect(session.sent[1]?.body).toEqual(session.sent[0]?.body);
  expect(session.sent[1]?.key).not.toEqual(session.sent[0]?.key);
  expect(session.rows("settled_reports")).toBe(1);
});

test("a replay of a report that Dispatch took without an answer settles it and tells the agent nothing", async () => {
  const session = reporting("ses_key_committed_replay");
  session.answers(otherUnavailable);
  await expect(session.report()).rejects.toThrow("Dispatch did not confirm the task report");
  session.answers(() =>
    session.sent.length === 2 ? heldKey("KEY_COMMITTED")() : Response.json(session.receipt)
  );

  await session.replay();
  await until("the receipt to be kept", () => session.rows("settled_reports") === 1);

  expect(session.sent[1]?.key).toEqual(session.sent[0]?.key);
  expect(session.sent[2]?.key).not.toEqual(session.sent[0]?.key);
  expect(session.rows("pending_reports")).toBe(0);
  expect(session.told).toEqual([]);
});

test("a report that Dispatch took is never told as refused, also when its receipt comes after a restart", async () => {
  const session = reporting("ses_key_committed_restart");
  session.answers(() =>
    session.sent.length === 1 ? heldKey("KEY_COMMITTED")() : otherUnavailable()
  );
  await expect(session.report()).rejects.toThrow("Dispatch did not confirm the task report");
  session.answers(() =>
    session.sent.length === 3 ? heldKey("KEY_COMMITTED")() : Response.json(session.receipt)
  );

  await session.replay();

  expect(session.sent[2]).toEqual(session.sent[0]);
  expect(new Set(session.sent.map(({ key }) => key)).size).toBe(3);
  expect(session.rows("settled_reports")).toBe(1);
  expect(session.told).toEqual([]);
});

test("a refused report that Dispatch took later without an answer is told to stand", async () => {
  const session = reporting("ses_refused_then_committed");
  session.answers(notRecorded);
  await expect(session.report()).rejects.toThrow(MERGE_NOT_RECORDED);
  session.answers(() =>
    session.sent.length === 2 ? heldKey("KEY_COMMITTED")() : Response.json(session.receipt)
  );

  await session.replay();

  expect(session.rows("settled_reports")).toBe(1);
  expect(session.told).toEqual([expect.stringContaining("but now it stands")]);
});

test("a refused report that the agent sent again gets the receipt whose answer was lost", async () => {
  const session = reporting("ses_resend_committed");
  session.answers(otherUnavailable);
  await expect(session.report()).rejects.toThrow("Dispatch did not confirm the task report");
  session.answers(notRecorded);
  await session.replay();
  await until("the refusal to be kept", () => session.rows("refused_reports") === 1);
  session.answers(() => {
    throw new Error("the answer was lost");
  });
  await expect(session.report()).rejects.toThrow("Dispatch did not confirm the task report");
  const sent = session.sent.length;
  session.answers(() =>
    session.sent.length === sent + 1 ? heldKey("KEY_COMMITTED")() : Response.json(session.receipt)
  );

  await session.replay();

  expect(session.sent).toHaveLength(sent + 2);
  expect(session.rows("settled_reports")).toBe(1);
  expect(session.told.at(-1)).toContain("but now it stands");
});

for (const [name, notServed] of [
  [
    "a Dispatch that does not know the route yet",
    () =>
      Response.json({ code: "NO_ROUTE", error: `no route for POST ${REPORTS}` }, { status: 404 }),
  ],
  [
    "a Dispatch whose route has ended",
    () => Response.json({ code: "API_ROUTE_ENDED", error: "this route ended" }, { status: 410 }),
  ],
] as const) {
  test(`a report to ${name} is kept and sent again`, async () => {
    const session = reporting(`ses_not_served_${notServed().status}`);
    session.answers(notServed);

    await expect(session.report()).rejects.toThrow(
      "Dispatch did not confirm its durable report capability. Send the same handoff_complete call again."
    );
    expect(session.rows("pending_reports")).toBe(1);

    const replay = session.replay();
    await session.holding();
    expect(session.told).toEqual([]);
    session.answers(() => Response.json(session.receipt));
    session.wake();
    await until("the receipt to be kept", () => session.rows("settled_reports") === 1);
    await replay;

    expect(session.rows("pending_reports")).toBe(0);
    expect(new Set(session.sent.map((request) => JSON.stringify(request))).size).toBe(1);
  });
}

test("a report whose input Dispatch refuses is kept as refused, and a corrected one is sent and taken", async () => {
  const session = reporting("ses_invalid_input");
  session.answers(() =>
    Response.json({ code: "INVALID_INPUT", error: "summary is too long" }, { status: 400 })
  );
  await expect(session.report()).rejects.toThrow("INVALID_INPUT: summary is too long");
  expect(session.rows("pending_reports")).toBe(0);
  expect(session.rows("refused_reports")).toBe(1);

  await session.replay();
  expect(session.sent).toHaveLength(1);
  session.answers(() => Response.json(session.receipt));
  expect(await session.report("Done.")).toEqual(session.receipt);
  expect(session.sent[1]?.key).not.toBe(session.sent[0]?.key);
});

test("a report refused as another session's reaches the agent, stays owed and is taken once with the right sign-in", async () => {
  const session = reporting("ses_session_mismatch");
  session.answers(() =>
    Response.json(
      { code: "ACTOR_SESSION_MISMATCH", error: "the report names another session" },
      { status: 403 }
    )
  );
  await expect(session.report()).rejects.toThrow(
    "ACTOR_SESSION_MISMATCH: the report names another session"
  );
  expect(session.rows("pending_reports")).toBe(1);

  session.answers(() => Response.json(session.receipt));
  await session.replay();
  expect(session.rows("settled_reports")).toBe(1);
  expect(session.sent).toHaveLength(2);
  expect(session.sent[1]).toEqual(session.sent[0]);
  expect(session.told).toEqual([]);
});

test("an agent call publishes a notice for a pull request inherited from its launch", async () => {
  const notices: Parameters<TaskReportWaitPublisher>[0][] = [];
  const session = reporting("ses_inherited_pull_agent_call", 30_000, async (notice) => {
    notices.push(notice);
    return {};
  });
  try {
    const { status, note } = await session.report("Implemented.", null);
    expect(status).toBe("pending");
    expect(note).toContain(UNCONFIRMED);
    expect(note).not.toContain("correct it and call again");
    expect(JSON.parse(session.sent[0]?.body ?? "{}")).not.toHaveProperty("pull_request");
    await session.holding();
    expect(notices).toEqual([]);
    session.wake(Date.now() + 600_000);
    await session.holding();
    await until("the agent's report sender to publish the notice", () => notices.length);
    expect(notices).toEqual([
      expect.objectContaining({
        idempotencyKey: `pull-wait/${session.sent[0]?.key}`,
        message: expect.stringContaining(
          `Dispatch says RUN_REPORT_PULL_IDENTITY_UNAVAILABLE: ${UNCONFIRMED}`
        ),
      }),
    ]);
  } finally {
    session.answers(() => Response.json(session.receipt));
    session.wake();
    await until("the accepted report to settle", () => session.rows("settled_reports") === 1);
  }
});

for (const winner of ["original", "correction"] as const) {
  test(`a corrected pull report keeps only the receipt when the ${winner} is accepted first`, async () => {
    const session = reporting(`ses_corrected_${winner}`);
    session.answers(() =>
      Response.json({ code: "DISPATCH_UNAVAILABLE", error: "Try again." }, { status: 503 })
    );
    await expect(session.report()).rejects.toThrow("Dispatch did not confirm the task report");
    const original = session.sent[0];
    const oldReply = Promise.withResolvers<() => Response>();
    const newReply = Promise.withResolvers<Response>();
    const correctionRetry = Promise.withResolvers<Response>();
    session.answers(() => {
      if (session.sent.at(-1)?.key === original?.key) {
        return oldReply.promise.then((reply) => reply());
      }
      return session.sent.length === 3 ? newReply.promise : correctionRetry.promise;
    });
    const replay = session.replay();
    await until("an original retry to be in flight", () => session.sent.length === 2);

    const correctedPull =
      winner === "original" ? { ...pull, repository: "acme/gadgets" } : { ...pull, number: 17 };
    const corrected = session.report("Implemented.", correctedPull);
    await until("the correction to be sent", () => session.sent.length === 3);
    expect(session.sent[1]).toEqual(original);
    expect(session.sent[2]?.key).not.toBe(original?.key);
    expect(JSON.parse(session.sent[2]?.body ?? "{}").pull_request).toEqual(correctedPull);
    const accepted =
      winner === "original" ? session.receipt : { ...session.receipt, pull_request: correctedPull };
    if (winner === "original") {
      expect(session.rows("settled_reports")).toBe(0);
      newReply.resolve(unconfirmed());
      await until("the corrected report to retry after its 503", () => session.sent.length === 4);
      expect(session.sent[3]).toEqual(session.sent[2]);
      oldReply.resolve(() => Response.json(accepted));
      await replay;
      expect(session.rows("settled_reports")).toBe(1);
      expect(session.rows("pending_reports")).toBe(1);
      const repeatCorrection = session.report("Same correction, reworded.", correctedPull);
      const results = Promise.allSettled([corrected, repeatCorrection]);
      correctionRetry.resolve(conflict());
      expect(await results).toEqual([
        { status: "rejected", reason: expect.objectContaining({ message: DIFFERENT_REPORT }) },
        { status: "rejected", reason: expect.objectContaining({ message: DIFFERENT_REPORT }) },
      ]);
    } else {
      newReply.resolve(Response.json(accepted));
      await expect(corrected).resolves.toEqual(accepted);
      oldReply.resolve(conflict);
    }
    await replay;
    expect(session.rows("settled_reports")).toBe(1);
    expect(session.rows("pending_reports")).toBe(0);
    expect(session.told).toEqual(winner === "original" ? [] : [DIFFERENT_REPORT]);
    session.answers(() => Response.json(accepted));
    expect(
      await session.report("Implemented.", winner === "original" ? pull : correctedPull)
    ).toEqual(accepted);
    const winnerKey = session.sent[winner === "original" ? 1 : 2]?.key;
    expect(session.sent.slice(winner === "original" ? 4 : 3).map((request) => request.key)).toEqual(
      [winnerKey]
    );
  });
}

// Dispatch keeps one report for each launch, so the receipt it keeps answers each later call of the
// launch: one with other text, and one with a changed body and pull request, as the late-completion
// live test repeats a tester's report (late_completion_live_test.go). Each asks again under the kept
// report's key, so Dispatch answers the receipt it holds, and nothing new is saved.
test("a kept receipt answers a later call of the launch with other text or a changed body", async () => {
  const session = reporting("ses_second_report_after_receipt");
  const probe = {
    ...session.receipt,
    summary: "probe",
    body: JSON.stringify({ head: commit, note: "Implemented." }),
    pull_request: undefined,
  };
  let probeKey: string | null | undefined;
  session.answers(() => {
    const request = session.sent.at(-1);
    probeKey ??= request?.key;
    return request?.key === probeKey ? Response.json(probe) : conflict();
  });
  expect(await session.report("probe", null)).toEqual(probe);
  expect(session.rows("settled_reports")).toBe(1);

  expect(await session.report("probe, reported again", null)).toEqual(probe);
  expect(await session.report()).toEqual(probe);
  const keys = session.sent.map((request) => request.key);
  expect(probeKey).toBeString();
  expect(keys).toEqual([probeKey ?? null, probeKey ?? null, probeKey ?? null]);
  expect(session.rows("pending_reports")).toBe(0);
  expect(session.rows("settled_reports")).toBe(1);
});

test("a refusal answers only its own report, so the corrected report goes to Dispatch under its own key", async () => {
  const session = reporting("ses_refused_then_corrected");
  const nameIt =
    "a task result pull request requires an exact repository, number and reported commit";
  const refusal = () => Response.json({ code: "RUN_REPORT_INPUT", error: nameIt }, { status: 400 });
  session.answers(refusal);
  await expect(session.report("probe", null)).rejects.toThrow(nameIt);
  expect(session.rows("refused_reports")).toBe(1);

  session.answers(() => Response.json(session.receipt));
  expect(await session.report()).toEqual(session.receipt);
  expect(session.sent).toHaveLength(2);
  expect(session.sent[1]?.key).not.toBe(session.sent[0]?.key);
  expect(JSON.parse(session.sent[1]?.body ?? "{}").pull_request).toEqual(pull);

  session.answers(refusal);
  await expect(session.report("probe", null)).rejects.toThrow(nameIt);
  const keys = session.sent.map((request) => request.key);
  expect(keys).toHaveLength(3);
  expect(keys[2]).toBe(keys[0]);
});

// A report that names no pull request waits for Dispatch, and the agent reports again with the pull
// request, which is a different report: it waits beside the first. Dispatch takes the first. A repeat
// of the first gets its receipt under its key, and the report with the pull request hears Dispatch's
// conflict.
test("a kept receipt answers its own report again while a different report of the launch waits for Dispatch", async () => {
  const session = reporting("ses_repeat_beside_pending");
  const probe = {
    ...session.receipt,
    summary: "probe",
    body: JSON.stringify({ head: commit, note: "Implemented." }),
    pull_request: undefined,
  };
  const heldProbe = Promise.withResolvers<Response>();
  const heldPull = Promise.withResolvers<Response>();
  let probeKey: string | null | undefined;
  session.answers(() => {
    const request = session.sent.at(-1);
    probeKey ??= request?.key;
    if (request?.key !== probeKey) return heldPull.promise;
    return session.sent.length === 1 ? heldProbe.promise : Response.json(probe);
  });
  const first = session.report("probe", null);
  await until("the report with no pull request to reach Dispatch", () => session.sent.length === 1);
  const different = session.report();
  await until(
    "the report with the pull request to reach Dispatch",
    () => session.sent.length === 2
  );
  expect(session.sent[1]?.key).not.toBe(probeKey);
  heldProbe.resolve(Response.json(probe));
  expect(await first).toEqual(probe);

  expect(await session.report("probe", null)).toEqual(probe);
  expect(probeKey).toBeString();
  expect(session.sent.slice(2).map((request) => request.key)).toEqual([probeKey ?? null]);
  heldPull.resolve(conflict());
  await expect(different).rejects.toThrow(DIFFERENT_REPORT);
});

test("a pending report takes no call whose pull request has other IDs", async () => {
  const session = reporting("ses_pending_pull_ids_corrected");
  const first = Promise.withResolvers<Response>();
  const second = Promise.withResolvers<Response>();
  session.answers(() => (session.sent.length === 1 ? first.promise : second.promise));
  const original = session.report();
  await until("the original report to reach Dispatch", () => session.sent.length === 1);

  const correctedPull = { ...pull, pull_id: 724 };
  const corrected = session.report("Implemented.", correctedPull);
  await until("the corrected report to reach Dispatch", () => session.sent.length === 2);
  expect(session.sent[1]?.key).not.toBe(session.sent[0]?.key);
  expect(JSON.parse(session.sent[1]?.body ?? "{}").pull_request).toEqual(correctedPull);

  first.resolve(conflict());
  second.resolve(Response.json({ ...session.receipt, pull_request: correctedPull }));
  await Promise.allSettled([original, corrected]);
});

test("a report replaced while its answer is lost keeps its key, so a call with it again reads Dispatch's receipt", async () => {
  const session = reporting("ses_replaced_keeps_its_key");
  session.answers(() =>
    Response.json({ code: "DISPATCH_UNAVAILABLE", error: "Try again." }, { status: 503 })
  );
  await expect(session.report()).rejects.toThrow("Dispatch did not confirm the task report");
  const firstKey = session.sent[0]?.key;
  session.answers(() =>
    session.sent.at(-1)?.key === firstKey ? Response.json(session.receipt) : conflict()
  );

  const otherIDs = { ...pull, pull_id: 724 };
  await expect(session.report("Implemented.", otherIDs)).rejects.toThrow(DIFFERENT_REPORT);
  expect(session.sent[1]?.key).not.toBe(firstKey);
  expect(JSON.parse(session.sent[1]?.body ?? "{}").pull_request).toEqual(otherIDs);

  expect(await session.report()).toEqual(session.receipt);
  expect(session.sent.slice(2).map((request) => request.key)).toEqual([firstKey]);
  expect(session.rows("settled_reports")).toBe(1);
  expect(session.rows("pending_reports")).toBe(0);
});

test("a report replaced while its answer is lost is sent again from a checkout that moved on", async () => {
  const session = reporting("ses_replaced_checkout_moved");
  session.answers(otherUnavailable);
  await expect(session.report()).rejects.toThrow("Dispatch did not confirm the task report");
  const firstKey = session.sent[0]?.key;
  session.answers(() =>
    session.sent.at(-1)?.key === firstKey ? Response.json(session.receipt) : conflict()
  );
  await expect(session.report("Implemented.", { ...pull, pull_id: 724 })).rejects.toThrow(
    DIFFERENT_REPORT
  );

  session.moveCheckout();
  expect(await session.report()).toEqual(session.receipt);
  expect(session.sent.at(-1)?.key).toBe(firstKey);
  expect(session.rows("pending_reports")).toBe(0);
});

test("a replaced report keeps its key against a later pending report that names its pull request", () => {
  const env = { DISPATCH_STATE_DIR: stateDirectory() };
  const store = new TaskReportStore(env, "ses_replaced_twice");
  const identity: TaskReportIdentity = ["ses_replaced_twice", "LEGION-208", run, 1, binding, null];
  const save = (summary: string, pullRequest: typeof pull) =>
    store.save(identity, "reports", summary, {
      launch: 1,
      binding_id: binding,
      summary,
      pull_request: pullRequest,
    });
  const first = save("First.", pull);
  save("Second.", correction);
  const third = save("Third.", pull);

  expect(store.find(identity, "First.", pull)?.submission).toBe(first.submission);
  expect(save("First.", pull).submission).toBe(first.submission);
  expect(store.find(identity, "Third.", pull)?.submission).toBe(third.submission);
});

test("a replaced report that Dispatch refuses for good answers a call with it again and leaves its replacement pending", async () => {
  const session = reporting("ses_replaced_then_refused");
  const firstAnswer = Promise.withResolvers<Response>();
  const secondAnswer = Promise.withResolvers<Response>();
  session.answers(() => (session.sent.length === 1 ? firstAnswer.promise : secondAnswer.promise));
  const original = session.report();
  await until("the original report to reach Dispatch", () => session.sent.length === 1);
  const firstKey = session.sent[0]?.key;
  const otherIDs = { ...pull, pull_id: 724 };
  const replacement = session.report("Implemented.", otherIDs);
  await until("the replacement to reach Dispatch", () => session.sent.length === 2);
  firstAnswer.resolve(conflict());
  await expect(original).rejects.toThrow(DIFFERENT_REPORT);

  session.answers(conflict);
  await expect(session.report()).rejects.toThrow(DIFFERENT_REPORT);
  expect(session.sent.at(-1)?.key).toBe(firstKey);
  expect(session.rows("pending_reports")).toBe(1);

  const accepted = { ...session.receipt, pull_request: otherIDs };
  secondAnswer.resolve(Response.json(accepted));
  await expect(replacement).resolves.toEqual(accepted);
  expect(session.rows("settled_reports")).toBe(1);
  expect(session.rows("pending_reports")).toBe(0);
});

test("an agent joining replay before Dispatch's exact 409 gets the conflict", async () => {
  const session = reporting("ses_joined_replay_conflict");
  session.answers(otherUnavailable);
  await expect(session.report()).rejects.toThrow("Dispatch did not confirm the task report");
  const answer = Promise.withResolvers<Response>();
  session.answers(() => answer.promise);
  const replay = session.replay();
  await until("the replay to reach Dispatch", () => session.sent.length === 2);

  const joined = session.report();
  answer.resolve(conflict());
  await expect(joined).rejects.toThrow(DIFFERENT_REPORT);
  await replay;
  expect(session.told).toEqual([DIFFERENT_REPORT]);
  expect(session.rows("pending_reports")).toBe(0);
  expect(session.sent).toHaveLength(2);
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

test("a delayed refusal notice leaves a resend pending until its receipt arrives", async () => {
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
  await until("the refusal to be told", () => session.told.length > 0);
  await setImmediate();
  expect(session.rows("pending_reports")).toBe(1);
  expect(session.rows("refused_reports")).toBe(0);
  session.answers(() => Response.json(session.receipt));
  late.reject(new Error("lost response"));
  await settled("the last replay to release its caller", replayed);
  await until("the resent report to settle", () => session.rows("settled_reports") === 1);
  expect(session.told).toEqual([
    expect.stringContaining("RUN_REPORT_CONFLICT: the run ended"),
    expect.stringContaining("Dispatch took it"),
  ]);
  expect(session.rows("pending_reports")).toBe(0);
  await session.replay();
  expect(session.sent).toHaveLength(12);
  expect(session.sent[11]).toEqual(session.sent[10]);
});

const MERGE_NOT_RECORDED = "Dispatch has not recorded the assigned pull request's merge yet";
const notRecorded = () =>
  Response.json({ code: "RUN_REPORT_CONFLICT", error: MERGE_NOT_RECORDED }, { status: 409 });

function keptDecisions(session: ReturnType<typeof reporting>) {
  const refusedKeys = new Set<string>();
  let recorded = false;
  session.answers(() => {
    const key = session.sent.at(-1)?.key;
    if (!key) throw new Error("The task report is missing its Idempotency-Key.");
    if (recorded && !refusedKeys.has(key)) return Response.json(session.receipt);
    refusedKeys.add(key);
    return notRecorded();
  });
  return {
    record() {
      recorded = true;
    },
  };
}

test("two kept conflicts ask under three distinct keys with the same report body", async () => {
  const session = reporting("ses_refused_then_recorded");
  const dispatch = keptDecisions(session);
  await expect(session.report()).rejects.toThrow(MERGE_NOT_RECORDED);
  await expect(session.report()).rejects.toThrow(MERGE_NOT_RECORDED);
  dispatch.record();

  expect(await session.report()).toEqual(session.receipt);
  expect(session.sent).toHaveLength(3);
  expect(new Set(session.sent.map(({ body }) => body)).size).toBe(1);
  expect(new Set(session.sent.map(({ key }) => key)).size).toBe(3);
});

test("a refusal told after the call answered leaves a repeat of the same report to ask again under a new key", async () => {
  const session = reporting("ses_told_then_recorded");
  expect(await session.report()).toMatchObject({ status: "pending" });
  await session.holding();
  const waited = session.sent.length;
  const dispatch = keptDecisions(session);
  session.wake();
  await until("the refusal to be told", () => session.rows("refused_reports") === 1);
  expect(session.told).toEqual([expect.stringContaining(MERGE_NOT_RECORDED)]);
  await expect(session.report()).rejects.toThrow(MERGE_NOT_RECORDED);
  dispatch.record();

  expect(await session.report()).toEqual(session.receipt);
  expect(session.sent).toHaveLength(waited + 3);
  expect(session.sent.at(-1)?.body).toBe(session.sent[0]?.body);
  expect(session.sent.at(-1)?.key).not.toBe(session.sent[0]?.key);
  expect(session.sent.at(-1)?.key).not.toBe(session.sent.at(-2)?.key);
  expect(session.rows("settled_reports")).toBe(1);
});

test("an in-flight key keeps a background report pending under the same key", async () => {
  const session = reporting("ses_report_in_flight");
  expect(await session.report()).toMatchObject({ status: "pending" });
  await session.holding();
  session.answers(() =>
    Response.json({ code: IDEMPOTENCY_KEY_IN_FLIGHT, error: "still running" }, { status: 409 })
  );
  session.wake();
  await session.holding();
  expect(session.told).toEqual([]);
  expect(session.rows("pending_reports")).toBe(1);

  session.answers(() => Response.json(session.receipt));
  session.wake();
  await until(
    "the in-flight report's receipt to settle",
    () => session.rows("settled_reports") > 0
  );
  expect(new Set(session.sent.map(({ key }) => key))).toEqual(new Set([session.sent[0]?.key]));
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

test("a refusal of a report that an earlier process saved tells an agent that the launcher runs to send it with dispatch report", async () => {
  const told = async (launched: NodeJS.ProcessEnv) => {
    const session = reporting(`ses_refused_at_replay_${Object.keys(launched).length}`);
    session.answers(otherUnavailable);
    await expect(session.report()).rejects.toThrow("Dispatch did not confirm the task report");
    session.answers(refused);
    await session.replay(launched);
    await until("the agent to be told", () => session.told.length > 0);
    expect(session.told).toHaveLength(1);
    return session.told[0] ?? "";
  };
  const legionTool = /legion[`]* tool|handoff_complete|task_report/;
  const plugin = await told({});
  expect(plugin).toContain("RUN_REPORT_CONFLICT: the run ended");
  expect(plugin).toContain("call handoff_complete again with the same task_report.");
  const launcher = await told({ ENVOY_LAUNCHER_SOCKET: "/run/envoy/launcher.sock" });
  expect(launcher).toContain("RUN_REPORT_CONFLICT: the run ended");
  expect(launcher).toContain(
    "correct what Dispatch names and send the report again with `dispatch report`, as the end of your task's text says."
  );
  expect(launcher).not.toMatch(legionTool);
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

const binding = "00000000-0000-4000-8000-000000000302";
const correction = { ...pull, number: 17 };
const otherUnavailable = () =>
  Response.json({ code: "DISPATCH_UNAVAILABLE", error: "Try again." }, { status: 503 });

function savedReport(session: string) {
  const env = { DISPATCH_STATE_DIR: stateDirectory() };
  const file = path.join(sessionDirectory(env, session), "legion-task-reports.sqlite");
  const store = new TaskReportStore(env, session);
  const identity: TaskReportIdentity = [session, "LEGION-208", run, 1, binding, null];
  const save = (pullRequest = pull, at = 0) =>
    store.save(
      identity,
      "reports",
      "Implemented.",
      { launch: 1, binding_id: binding, summary: "Implemented.", pull_request: pullRequest },
      at
    );
  const open = <T>(use: (db: Database) => T): T => {
    const db = new Database(file);
    try {
      return use(db);
    } finally {
      db.close();
    }
  };
  const dispatch = (answer: (key: string | null) => Response | Promise<Response>) =>
    new DispatchClient("http://dispatch.test", bearerCredential("session-token"), (async (
      _input,
      init
    ) => answer(new Headers(init?.headers).get("Idempotency-Key"))) as typeof fetch);
  const saved = save();
  const requestKey = String(JSON.parse(saved.submission).request_key);
  return { env, store, identity, saved, save, open, dispatch, requestKey };
}

test("a late conflict cannot discard the key another sender used for an unanswered report", async () => {
  const session = "ses_late_report_conflict";
  const fixture = savedReport(session);
  const otherModule = "./task-report-store.ts?copy";
  const copy: typeof TaskReportStoreModule = await import(otherModule);
  expect(copy.TaskReportStore).not.toBe(TaskReportStore);
  const other = new copy.TaskReportStore(fixture.env, session);
  const sent: Array<string | null> = [];
  const ready = Promise.withResolvers<void>();
  const late = Promise.withResolvers<Response>();
  const oldAttempt = other.send(fixture.saved, "agent", {
    dispatch: async () =>
      fixture.dispatch((key) => {
        sent.push(key);
        ready.resolve();
        return late.promise;
      }),
    signal: undefined,
    tellAgent: undefined,
  });
  await settled("the other sender to put its report on the wire", ready.promise);

  let acceptedKey: string | null = null;
  const send = (answer: (key: string | null) => Response) =>
    fixture.store.send(fixture.saved, "agent", {
      dispatch: async () =>
        fixture.dispatch((key) => {
          sent.push(key);
          return answer(key);
        }),
      signal: undefined,
      tellAgent: undefined,
    });
  try {
    await expect(send(notRecorded)).rejects.toThrow(MERGE_NOT_RECORDED);
    await expect(
      send((key) => {
        acceptedKey = key;
        throw new Error("lost acceptance");
      })
    ).rejects.toThrow("Dispatch did not confirm the task report");
  } finally {
    late.resolve(notRecorded());
    await expect(settled("the old refusal", oldAttempt)).rejects.toThrow(MERGE_NOT_RECORDED);
  }

  await expect(
    send((key) => {
      if (key !== acceptedKey) throw new Error("Dispatch has no kept acceptance under this key");
      return Response.json(receiptFor(session));
    })
  ).resolves.toEqual({ receipt: receiptFor(session) });
  expect(acceptedKey).toEqual(expect.any(String));
  expect(acceptedKey).not.toBe(fixture.requestKey);
  expect(sent).toEqual([fixture.requestKey, fixture.requestKey, acceptedKey, acceptedKey]);
});

for (const restart of [false, true]) {
  test(`a corrected report after a refusal told in the call is the one sent${restart ? ", also after a restart" : ""}`, async () => {
    const session = reporting(`ses_corrected_after_conflict_${restart}`);
    const dispatch = keptDecisions(session);
    await expect(session.report("The login works.")).rejects.toThrow(MERGE_NOT_RECORDED);
    dispatch.record();
    if (restart) await session.replay();
    await session.report("The login breaks.");
    expect(JSON.parse(session.sent.at(-1)?.body ?? "{}").summary).toBe("The login breaks.");
  });
}

const tested = (session: ReturnType<typeof reporting>, verdict: "pass" | "fail") =>
  settled(
    "the answer to handoff_complete",
    executePhaseOp(
      { ...session.ops, claim: { ...session.ops.claim, role: "tester" } },
      {
        op: "handoff_complete",
        summary: `The checks ${verdict}.`,
        verdict,
        report: JSON.stringify({ head: commit }),
        task_report: {
          run,
          launch: 1,
          binding_id: "00000000-0000-4000-8000-000000000302",
          phase: "testing",
          report_write_route: "reports",
        },
      }
    )
  );

test("a pass that a restart gets taken is told, and a later fail learns that the pass stands", async () => {
  const session = reporting("ses_restart_then_fail");
  const refusedKeys = new Set<string | null>();
  let ready = false;
  let held: string | undefined;
  session.answers(() => {
    const { key, body: sentBody } = session.sent.at(-1) ?? { key: null, body: "{}" };
    if (!ready || refusedKeys.has(key)) {
      refusedKeys.add(key);
      return notRecorded();
    }
    const { verdict } = JSON.parse(sentBody);
    held ??= verdict;
    return held === verdict ? Response.json(session.receipt) : conflict();
  });
  await expect(tested(session, "pass")).rejects.toThrow(MERGE_NOT_RECORDED);
  ready = true;
  await session.replay();
  expect(held).toBe("pass");
  await until("the agent to be told that its report was taken", () => session.told.length === 1);
  expect(session.told[0]).toContain("pass");

  const answer = await tested(session, "fail").then(
    () => "taken",
    (error: Error) => error.message
  );
  expect(answer).toContain("pass");
  expect(answer).not.toContain("No further report is needed");
});

test("a fail does not hear that nothing more is needed while the verdict Dispatch took is unknown", async () => {
  const session = reporting("ses_lost_pass_then_fail");
  session.answers(notRecorded);
  await expect(tested(session, "pass")).rejects.toThrow(MERGE_NOT_RECORDED);
  session.answers(() => {
    const { verdict } = JSON.parse(session.sent.at(-1)?.body ?? "{}");
    if (verdict === "pass") throw new Error("lost response");
    return conflict();
  });
  const replayed = session.replay();
  await session.holding();
  const answer = await tested(session, "fail").then(
    () => "taken",
    (error: Error) => error.message
  );
  expect(answer).toContain("write to the architect of LEGION-208");
  expect(answer).not.toContain("No further report is needed");
  session.wake();
  await settled("the replay to end", replayed);
});

test("a restart sends only the newest report of a launch", async () => {
  const session = reporting("ses_newest_after_restart");
  expect(await session.report("The login works.")).toMatchObject({ status: "pending" });
  await session.holding();
  keptDecisions(session);
  session.wake();
  await until("the refusal to be told", () => session.rows("refused_reports") === 1);
  session.answers(() => {
    throw new Error("lost answer");
  });
  await expect(session.report("The login works.")).rejects.toThrow("did not confirm");
  await expect(session.report("The login breaks.")).rejects.toThrow("did not confirm");
  const before = session.sent.length;
  session.answers(() => Response.json(session.receipt));
  await session.replay();
  const summaries = session.sent.slice(before).map(({ body }) => JSON.parse(body).summary);
  expect(summaries).toEqual(["The login breaks."]);
});

test("a newer report stops the send loop of a refused report that the agent repeated", async () => {
  const session = "ses_newer_stops_loop";
  const fixture = savedReport(session);
  await fixture.store.replay({
    dispatch: async () => fixture.dispatch(notRecorded),
    signal: undefined,
    tellAgent: () => {},
    warn: () => {},
  });
  await until("the refusal to be told", () => !fixture.store.hasReplayablePending());
  let now = 0;
  let asks = 0;
  const keys: Array<string | null> = [];
  const paused = Promise.withResolvers<void>();
  const resume = Promise.withResolvers<void>();
  const askedAgain = Promise.withResolvers<void>();
  const repeat = await fixture.store.send(fixture.save(), "agent", {
    dispatch: async () => {
      asks += 1;
      if (asks === 2) askedAgain.resolve();
      return fixture.dispatch((key) => {
        keys.push(key);
        now += 120_000;
        return keys.length === 1 ? unconfirmed() : Response.json(receiptFor(session));
      });
    },
    signal: undefined,
    tellAgent: undefined,
    now: () => now,
    sleep: async () => {
      paused.resolve();
      await resume.promise;
    },
  });
  expect(repeat).toMatchObject({ unconfirmed: { reason: expect.stringContaining(UNCONFIRMED) } });
  await settled("the repeated report to wait before its next send", paused.promise);

  fixture.store.save(
    fixture.identity,
    "reports",
    "Corrected.",
    { launch: 1, binding_id: binding, summary: "Corrected.", pull_request: pull },
    0
  );
  resume.resolve();
  await settled("the repeated report's loop to go on", askedAgain.promise);
  await setImmediate();
  expect(keys).toHaveLength(1);
  expect(fixture.open((db) => db.query("SELECT 1 FROM settled_reports").all())).toEqual([]);
});

test("shutdown after a parsed conflict leaves startup replay a fresh key", async () => {
  const session = "ses_shutdown_after_conflict";
  const fixture = savedReport(session);
  const stop = new AbortController();
  await expect(
    fixture.store.send(fixture.saved, "agent", {
      dispatch: async () =>
        fixture.dispatch(() => {
          stop.abort(new Error("session stopped"));
          return notRecorded();
        }),
      signal: stop.signal,
      tellAgent: undefined,
    })
  ).rejects.toThrow("session stopped");

  const restartModule = "./task-report-store.ts?restart";
  const copy: typeof TaskReportStoreModule = await import(restartModule);
  expect(copy.TaskReportStore).not.toBe(TaskReportStore);
  const restarted = new copy.TaskReportStore(fixture.env, session);
  await restarted.replay({
    dispatch: async () =>
      fixture.dispatch((key) => {
        expect(key).toEqual(expect.any(String));
        expect(key).not.toBe(fixture.requestKey);
        return Response.json(receiptFor(session));
      }),
    signal: undefined,
    tellAgent: undefined,
    warn: (message) => {
      throw new Error(message);
    },
  });
  expect(restarted.hasReplayablePending()).toBe(false);
});

test.each(["lost answer", "503", "archived report's lost answer"] as const)(
  "startup replay keeps a renewed report key after %s",
  async (mode) => {
    const session = `ses_report_restart_${mode.replaceAll(/[^a-z0-9]/g, "_")}`;
    const fixture = savedReport(session);
    const sent: Array<string | null> = [];
    const dispatch = (answer: () => Response) => async () =>
      fixture.dispatch((key) => {
        sent.push(key);
        return answer();
      });
    const send = (answer: () => Response) =>
      fixture.store.send(fixture.save(), "agent", {
        dispatch: dispatch(answer),
        signal: undefined,
        tellAgent: undefined,
      });
    if (mode === "archived report's lost answer") {
      await fixture.store.replay({
        dispatch: dispatch(notRecorded),
        signal: undefined,
        tellAgent: () => {},
        warn: () => {},
      });
      await until(
        "the original refusal to leave startup replay",
        () => !fixture.store.hasReplayablePending()
      );
    } else {
      await expect(send(notRecorded)).rejects.toThrow(MERGE_NOT_RECORDED);
    }
    await expect(
      send(() => {
        if (mode === "503") return otherUnavailable();
        throw new Error("lost acceptance");
      })
    ).rejects.toThrow("Dispatch did not confirm the task report");
    expect(fixture.store.hasReplayablePending()).toBe(true);

    const restartModule = "./task-report-store.ts?restart";
    const copy: typeof TaskReportStoreModule = await import(restartModule);
    const restarted = new copy.TaskReportStore(fixture.env, session);
    await restarted.replay({
      dispatch: async () =>
        fixture.dispatch((key) => {
          sent.push(key);
          return key === sent[1] ? Response.json(receiptFor(session)) : notRecorded();
        }),
      signal: undefined,
      tellAgent: undefined,
      warn: (message) => {
        throw new Error(message);
      },
    });
    expect(sent).toEqual([fixture.requestKey, expect.any(String), sent[1]]);
    expect(sent[1]).not.toBe(fixture.requestKey);
    expect(restarted.hasReplayablePending()).toBe(false);
  }
);

test("a 400 after renewal keeps the renewed key for the refused input", async () => {
  const session = reporting("ses_refused_input_after_renewal");
  session.answers(notRecorded);
  await expect(session.report()).rejects.toThrow(MERGE_NOT_RECORDED);
  session.answers(() =>
    Response.json({ code: "RUN_REPORT_INPUT", error: "correct the report input" }, { status: 400 })
  );
  await expect(session.report()).rejects.toThrow("RUN_REPORT_INPUT");
  expect(session.rows("refused_reports")).toBe(1);
  await expect(session.report()).rejects.toThrow("RUN_REPORT_INPUT");
  await session.replay();
  expect(session.sent).toHaveLength(3);
  expect(session.sent[1]?.key).toEqual(expect.any(String));
  expect(session.sent[1]?.key).not.toBe(session.sent[0]?.key);
  expect(session.sent[2]).toEqual(session.sent[1]);
});

test("a failed key renewal still tells the agent why Dispatch refused", async () => {
  const fixture = savedReport("ses_report_renewal_failed");
  fixture.open((db) =>
    db.run(`CREATE TRIGGER fail_key_renewal BEFORE INSERT ON refused_request_keys
            BEGIN SELECT RAISE(FAIL, 'cannot save request key'); END`)
  );
  const told: string[] = [];
  const warned: string[] = [];
  await fixture.store.replay({
    dispatch: async () => fixture.dispatch(notRecorded),
    signal: undefined,
    tellAgent: (message) => {
      told.push(message);
    },
    warn: (message) => {
      warned.push(message);
    },
  });
  expect(told).toEqual([expect.stringContaining(MERGE_NOT_RECORDED)]);
  expect(warned).toEqual([expect.stringContaining(MERGE_NOT_RECORDED)]);
  expect(fixture.store.hasReplayablePending()).toBe(true);
});

for (const available of [true, false]) {
  test(`a replaced report is fenced after credential lookup when Dispatch is ${available ? "available" : "unavailable"}`, async () => {
    const fixture = savedReport(`ses_replaced_before_send_${available}`);
    const credential = Promise.withResolvers<DispatchClient | undefined>();
    let writes = 0;
    const attempt = fixture.store.send(fixture.saved, "agent", {
      dispatch: () => credential.promise,
      signal: undefined,
      tellAgent: undefined,
    });
    const latest = fixture.save(correction);
    credential.resolve(
      available
        ? fixture.dispatch(() => {
            writes += 1;
            return refused();
          })
        : undefined
    );

    expect(await attempt).toEqual(REPLACED_REPORT);
    expect(writes).toBe(0);
    expect(fixture.store.find(fixture.identity, "Implemented.", correction)).toMatchObject(latest);
  });
}

for (const reply of [unconfirmed, refused]) {
  test(`a replaced report stops on an in-flight ${reply().status} without consuming its replacement`, async () => {
    const fixture = savedReport(`ses_replaced_after_send_${reply().status}`);
    const onWire = Promise.withResolvers<void>();
    const answer = Promise.withResolvers<Response>();
    const attempt = fixture.store.send(fixture.saved, "agent", {
      dispatch: async () =>
        fixture.dispatch(() => {
          onWire.resolve();
          return answer.promise;
        }),
      signal: undefined,
      tellAgent: undefined,
    });
    await settled("the original report to reach Dispatch", onWire.promise);
    const latest = fixture.save(correction);
    answer.resolve(reply());

    expect(await attempt).toEqual(REPLACED_REPORT);
    expect(fixture.store.find(fixture.identity, "Implemented.", correction)).toMatchObject(latest);
  });
}

function waitingReport(session: string, startAt: number) {
  const fixture = savedReport(session);
  const notices: Parameters<TaskReportWaitPublisher>[0][] = [];
  let now = startAt;
  let reply = unconfirmed;
  let attempts = 0;
  let publish: TaskReportWaitPublisher = async () => ({});

  return {
    ...fixture,
    notices,
    pending: () =>
      fixture.open((db) => db.query("SELECT identity FROM pending_reports").all().length),
    told: () =>
      fixture.open((db) =>
        db.query("SELECT request_key FROM report_wait_notices WHERE told = 1").all()
      ),
    publisher: (next: TaskReportWaitPublisher) => {
      publish = next;
    },
    async replay(beforePause?: () => void) {
      const stop = new AbortController();
      let resume = Promise.withResolvers<void>();
      let paused = Promise.withResolvers<void>();
      const report = new TaskReportStore(fixture.env, session);
      await settled(
        "replay to release its caller",
        report.replay({
          dispatch: async () =>
            fixture.dispatch(() => {
              attempts += 1;
              return reply();
            }),
          signal: stop.signal,
          tellAgent: undefined,
          publishWait: (notice) => {
            notices.push(notice);
            return publish(notice);
          },
          now: () => now,
          sleep: () => {
            beforePause?.();
            paused.resolve();
            return resume.promise;
          },
          warn: () => {},
        })
      );
      await settled("the report to pause before its next send", paused.promise);
      return {
        attempts: () => attempts,
        advance(at: number, answer = unconfirmed) {
          now = at;
          reply = answer;
          paused = Promise.withResolvers();
          const waiting = resume;
          resume = Promise.withResolvers();
          waiting.resolve();
        },
        paused: () => settled("the next report retry to pause", paused.promise),
        async stop() {
          stop.abort();
          resume.resolve();
          await setImmediate();
        },
      };
    },
  };
}

const childReportClaim = (sessionID: string): ClaimCapability => ({
  sessionID,
  issue: "LEGION-208",
  tree: "LEGION-100",
  role: "implementer",
  claimToken: "legion-legion-legion-100-child-implementer",
  generation: 1,
  secret: "claim-secret",
});

test("a waiting child report tells the architect named at publish time", async () => {
  const report = waitingReport("ses_child_report_wait", 599_999);
  const topics: string[] = [];
  let architect = "legion-legion-previous-child-architect";
  report.publisher(
    taskReportWaitPublisher(
      childReportClaim,
      "legion",
      async () =>
        async ({ topic }) => {
          topics.push(topic);
          return {};
        },
      async () => ({ owes: true, work: "task build of LEGION-208", architect })
    )
  );
  const replay = await report.replay();
  try {
    expect(topics).toEqual([]);
    architect = "legion-legion-legion-208-architect";
    replay.advance(600_000);
    await until("the child report notice to be recorded", () => report.told().length);
    expect(topics).toEqual(["notifications.role.legion-legion-legion-208-architect"]);
  } finally {
    await replay.stop();
  }
});

test("a failed architect lookup leaves the notice retryable while Dispatch report retries continue", async () => {
  const report = waitingReport("ses_child_report_owed_unavailable", 600_000);
  const topics: string[] = [];
  const read = Promise.withResolvers<LegionOwed>();
  let reads = 0;
  report.publisher(
    taskReportWaitPublisher(
      childReportClaim,
      "legion",
      async () =>
        async ({ topic }) => {
          topics.push(topic);
          return {};
        },
      async () => {
        reads += 1;
        if (reads === 1) return read.promise;
        return { owes: true, work: "task build of LEGION-208" };
      }
    )
  );
  const replay = await report.replay();
  try {
    await until("the first lookup of the child's architect", () => reads === 1);
    replay.advance(600_001);
    await replay.paused();
    expect(replay.attempts()).toBe(2);
    expect(topics).toEqual([]);
    read.reject(new Error("The daemon could not read what the claim owes."));
    await setImmediate();
    expect(report.told()).toEqual([]);
    replay.advance(899_999);
    await replay.paused();
    expect(reads).toBe(1);
    expect(topics).toEqual([]);
    replay.advance(900_000);
    await until("the successful lookup to allow the notice", () => report.told().length);
    expect(reads).toBe(2);
    expect(topics).toEqual(["notifications.role.legion-legion-legion-100-architect"]);
  } finally {
    read.resolve({ owes: true, work: "" });
    await replay.stop();
  }
});

test("replay publishes on the first exact pull identity 503 at the saved ten-minute cutoff", async () => {
  const report = waitingReport("ses_wait_cutoff", 599_999);
  await expect(
    report.store.send(report.saved, "agent", {
      dispatch: async () => report.dispatch(notRecorded),
      signal: undefined,
      tellAgent: undefined,
    })
  ).rejects.toThrow(MERGE_NOT_RECORDED);
  const replay = await report.replay();
  try {
    expect(report.notices).toEqual([]);

    replay.advance(600_000, otherUnavailable);
    await replay.paused();
    expect(replay.attempts()).toBe(2);
    expect(report.notices).toEqual([]);

    replay.advance(600_000);
    await replay.paused();
    expect(report.notices).toEqual([
      {
        issue: "LEGION-208",
        sourceSessionID: "ses_wait_cutoff",
        idempotencyKey: `pull-wait/${report.requestKey}`,
        message: expect.stringContaining("acme/widgets#16"),
      },
    ]);
    expect(report.notices[0]?.message).toContain(UNCONFIRMED);
    expect(report.notices[0]?.message).toContain(`attempt ${run}, launch 1`);
  } finally {
    await replay.stop();
  }
});

test("replay holds the reminder for a report waiting on its launch's pull request", async () => {
  const session = "ses_inherited_pull_replayed";
  const report = waitingReport(session, 599_999);
  report.open((db) =>
    db.run(
      "UPDATE pending_reports SET submission = json_remove(submission, '$.submission.pull_request')"
    )
  );
  const replay = await report.replay();
  try {
    expect(taskReportWaits(session, `task:LEGION-208:${run}:1:3:build`)).toBe(true);
    expect(report.notices).toEqual([]);
    replay.advance(600_000);
    await replay.paused();
    expect(report.notices).toHaveLength(1);
    expect(report.notices[0]?.message).toContain(
      "The saved report has waited at least 10 minutes."
    );
  } finally {
    await replay.stop();
  }
});

test("a legacy saved report waits ten minutes from the start of replay", async () => {
  const report = waitingReport("ses_wait_legacy", 1_200_000);
  report.open((db) =>
    db.run("UPDATE pending_reports SET submission = json_remove(submission, '$.saved_at')")
  );
  const replay = await report.replay();
  try {
    expect(report.notices).toEqual([]);
    replay.advance(1_799_999);
    await replay.paused();
    expect(report.notices).toEqual([]);
    replay.advance(1_800_000);
    await replay.paused();
    expect(report.notices).toHaveLength(1);
  } finally {
    await replay.stop();
  }
});

test("a detached publish rechecks the exact report after a replacement was saved", async () => {
  const report = waitingReport("ses_wait_replaced", 600_000);
  const original = await report.replay(() => report.save(correction));
  try {
    expect(original.attempts()).toBe(1);
    expect(report.pending()).toBe(1);
    expect(report.notices).toEqual([]);
  } finally {
    await original.stop();
  }
  const corrected = await report.replay();
  try {
    expect(report.notices).toHaveLength(1);
    expect(report.notices[0]?.message).toContain("acme/widgets#17");
    expect(report.notices[0]?.idempotencyKey).not.toBe(`pull-wait/${report.requestKey}`);
  } finally {
    await corrected.stop();
  }
});

for (const kept of [false, true]) {
  test(`a ${kept ? "durably kept" : "normal"} notice stops publishes across replay`, async () => {
    const report = waitingReport(`ses_wait_confirmed_${kept}`, 600_000);
    report.publisher(async () => (kept ? { kept: true, keptUntil: 4_200_000 } : {}));
    const first = await report.replay();
    try {
      await until("the confirmed notice key to be stored in SQLite", () => report.told().length);
      expect(report.told()).toEqual([{ request_key: report.requestKey }]);
      expect(report.notices).toHaveLength(1);
      first.advance(260_000_000);
      await first.paused();
      expect(report.notices).toHaveLength(1);
    } finally {
      await first.stop();
    }
    const restarted = await report.replay();
    try {
      expect(report.pending()).toBe(1);
      expect(report.notices).toHaveLength(1);
    } finally {
      await restarted.stop();
    }
  });
}

const unconfirmedPublishers: Record<string, TaskReportWaitPublisher> = {
  unavailable: async () => undefined,
  thrown: async () => {
    throw new Error("The publisher did not answer.");
  },
  transient: async () => ({ kept: true }),
  keyTaken: async () => ({
    keyTaken: {
      eventId: "00000000-0000-4000-8000-000000000403",
      issuedAt: 599_999,
      topic: "notifications.role.example-architect",
    },
    delivered: false,
  }),
};

for (const [outcome, publish] of Object.entries(unconfirmedPublishers)) {
  test(`a ${outcome} publish remains untold and retries with the same key after five minutes`, async () => {
    const report = waitingReport(`ses_wait_unconfirmed_${outcome}`, 600_000);
    report.publisher(publish);
    const first = await report.replay();
    try {
      expect(report.notices).toHaveLength(1);
      expect(report.told()).toEqual([]);
      first.advance(899_999);
      await first.paused();
      expect(report.notices).toHaveLength(1);
    } finally {
      await first.stop();
    }
    report.publisher(async () => ({}));
    const restarted = await report.replay();
    try {
      expect(report.notices).toHaveLength(1);
      restarted.advance(900_000);
      await restarted.paused();
      await until("the confirmed retry to mark its notice", () => report.told().length);
      expect(report.notices.map((notice) => notice.idempotencyKey)).toEqual([
        `pull-wait/${report.requestKey}`,
        `pull-wait/${report.requestKey}`,
      ]);
      expect(report.told()).toEqual([{ request_key: report.requestKey }]);
    } finally {
      await restarted.stop();
    }
  });
}

test("an unanswered Envoy publish leaves Dispatch able to accept the report", async () => {
  const session = "ses_wait_nonblocking";
  const report = waitingReport(session, 600_000);
  const publish = Promise.withResolvers<{ kept?: boolean } | undefined>();
  report.publisher(() => publish.promise);
  const replay = await report.replay();
  try {
    expect(report.notices).toHaveLength(1);
    expect(report.told()).toEqual([]);
    replay.advance(901_000);
    await replay.paused();
    expect(report.notices).toHaveLength(1);
    replay.advance(901_001, () => Response.json(receiptFor(session)));
    await until("the accepted report to leave the pending table", () => report.pending() === 0);
    expect(report.told()).toEqual([]);
    publish.resolve({});
    await until("the publish receipt to be recorded", () => report.told().length);
  } finally {
    publish.resolve(undefined);
    await replay.stop();
  }
});
