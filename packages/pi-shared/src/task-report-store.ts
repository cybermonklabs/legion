import { Database } from "bun:sqlite";
import { randomUUID } from "node:crypto";
import { closeSync, mkdirSync, openSync, statSync } from "node:fs";
import { dirname, join } from "node:path";
import { setTimeout as wait } from "node:timers/promises";
import type {
  WorkflowRunReportInput,
  WorkflowRunReportReceipt,
} from "@legion/contracts/dispatch-api-v2";
import { lazySchema } from "@legion/contracts/lazy-schema";
import {
  type DispatchClient,
  DispatchServiceError,
  RUN_REPORT_PULL_IDENTITY_UNAVAILABLE,
} from "@legion/envoy-client/dispatch-http";
import { sessionDirectory } from "@legion/envoy-client/dispatch-session-directory";
import { messageFor } from "@legion/envoy-client/errors";
import type { KeyTakenResult, PublishResult } from "@legion/envoy-client/transport";
import { z } from "zod";

const reportIdentity = /* @__PURE__ */ lazySchema("reportIdentity", () =>
  z.tuple([
    z.string(),
    z.string(),
    z.string(),
    z.number().int().positive(),
    z.string(),
    z.string().nullable(),
  ])
);

const pendingSubmission = /* @__PURE__ */ lazySchema("pendingSubmission", () =>
  z.object({
    report_write_route: z.literal("reports"),
    request_key: z.uuid(),
    caller_input: z.string().optional(),
    saved_at: z.number().optional(),
    submission: z.custom<WorkflowRunReportInput>(
      (value) => typeof value === "object" && value !== null && !Array.isArray(value)
    ),
  })
);

export const TASK_REPORT_CONFIRMATION_REQUIRED =
  "The task report outcome needs confirmation. Ask the architect to check for its receipt in Dispatch.";

export type TaskReportIdentity = readonly [
  session: string,
  issue: string,
  run: string,
  launch: number,
  bindingId: string,
  afterReceipt: string | null,
];

interface SavedReport {
  readonly identity: string;
  readonly submission: string;
  readonly settled: 0 | 1;
}

type PendingChange = () => void;
const pendingListenersKey = Symbol.for("legion.pi-shared.task-report-pending-listeners");
const shared = globalThis as typeof globalThis & {
  [pendingListenersKey]?: Map<string, Set<PendingChange>>;
};
// pi-envoy and pi-legion bundle separate copies of this module.
shared[pendingListenersKey] ??= new Map();
const pendingListeners = shared[pendingListenersKey];

const ANSWER_WITHIN_MS = 45_000;
const REPORT_WAIT_NOTICE_AFTER_MS = 600_000;
const REPORT_WAIT_NOTICE_RETRY_MS = 300_000;

const REPORT_REPLACED = {
  ok: false,
  replaced: true,
  error: "Another report replaced this one.",
} as const;

const REPORT_CONFLICT = {
  ok: false,
  conflict: true,
  error:
    "Dispatch holds a different report for this launch. This report was not taken. No further report is needed.",
} as const;

interface Unconfirmed {
  readonly commit: string | undefined;
  readonly reason: string;
  readonly hasPullRequest: boolean;
}

type Sent =
  | { readonly receipt: WorkflowRunReportReceipt | undefined }
  | { readonly unconfirmed: Unconfirmed }
  | typeof REPORT_REPLACED
  | typeof REPORT_CONFLICT;

export type TaskReportWaitPublisher = (notice: {
  readonly issue: string;
  readonly message: string;
  readonly idempotencyKey: string;
  readonly sourceSessionID: string;
}) => Promise<Pick<PublishResult, "kept" | "keptUntil"> | KeyTakenResult | undefined>;

interface SendOptions {
  readonly dispatch: (() => Promise<DispatchClient | undefined>) | undefined;
  readonly signal: AbortSignal | undefined;
  readonly tellAgent: ((message: string) => void | Promise<void>) | undefined;
  readonly publishWait?: TaskReportWaitPublisher | undefined;
  readonly now?: (() => number) | undefined;
  readonly sleep?: ((ms: number, signal?: AbortSignal) => Promise<void>) | undefined;
}

interface Sender {
  readonly session: string;
  readonly sent: Promise<Sent>;
  readonly alone: Promise<Sent>;
  readonly task: string;
  readonly pending: () => boolean;
  readonly waitState: { pullUnavailable: boolean };
  agentKnows: boolean;
  work?: string | undefined;
}

const senders = new Map<string, Sender>();
const refusalsBeingTold = new Set<string>();

export function taskReportWaits(session: string, work: string | undefined): boolean {
  for (const sender of senders.values()) {
    if (sender.session !== session) continue;
    if (work?.startsWith("task:")) {
      if (
        (sender.agentKnows || sender.waitState.pullUnavailable) &&
        work.startsWith(sender.task) &&
        sender.pending()
      ) {
        return true;
      }
      continue;
    }
    if (!sender.agentKnows) continue;
    sender.work ??= work;
    if (sender.work === work && sender.pending()) return true;
  }
  return false;
}

function withStore<T>(file: string, use: (store: Database) => T): T {
  const store = new Database(file, { create: false });
  try {
    store.run("PRAGMA busy_timeout = 5000");
    store.run(`CREATE TABLE IF NOT EXISTS pending_reports (
      identity TEXT PRIMARY KEY, submission TEXT NOT NULL
    )`);
    store.run(`CREATE TABLE IF NOT EXISTS settled_reports (
      identity TEXT PRIMARY KEY, submission TEXT NOT NULL
    )`);
    store.run(`CREATE TABLE IF NOT EXISTS refused_reports (
      identity TEXT NOT NULL, caller_input TEXT NOT NULL, submission TEXT NOT NULL,
      PRIMARY KEY (identity, caller_input)
    )`);
    store.run(`CREATE TABLE IF NOT EXISTS replaced_reports (
      identity TEXT NOT NULL, caller_input TEXT NOT NULL, submission TEXT NOT NULL,
      PRIMARY KEY (identity, caller_input)
    )`);
    store.run(`CREATE TABLE IF NOT EXISTS report_wait_notices (
      request_key TEXT PRIMARY KEY, last_attempt INTEGER NOT NULL, told INTEGER NOT NULL DEFAULT 0
    )`);
    return use(store);
  } finally {
    store.close();
  }
}

function parseSavedReport(saved: string): z.output<typeof pendingSubmission> {
  try {
    return pendingSubmission.parse(JSON.parse(saved));
  } catch {
    throw new Error(TASK_REPORT_CONFIRMATION_REQUIRED);
  }
}

type ReportPull = WorkflowRunReportInput["pull_request"];

// Each field the report gives for its pull request, GitHub's IDs included, in one order.
function pullFields(pull: ReportPull): string {
  if (pull === undefined || pull === null) return "";
  return JSON.stringify(
    Object.entries(pull)
      .filter(([, value]) => value !== undefined)
      .sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0))
  );
}

// A refusal answers the same caller input again. A kept receipt answers only the report it was for,
// also while a different report of the launch waits: that one goes to Dispatch, which keeps one report
// for each launch and says whether it took it. A report that a different one replaced before Dispatch
// answered it keeps its request key: a later call with its input and pull request takes it back
// (replaced), so Dispatch's answer to it can be read again, before a pending report that names the
// same pull request. A pending report takes a new call that names the same pull request with the
// same IDs.
function savedReportFor(
  store: Database,
  identity: string,
  callerInput: string,
  pull: ReportPull
): (SavedReport & { readonly replaced: boolean }) | undefined {
  const reports = store
    .query<SavedReport & { readonly preference: 0 | 1 | 2 | 3 }, [string, string]>(
      `SELECT identity, submission, 1 AS settled, 0 AS preference FROM refused_reports
         WHERE identity = ?1 AND caller_input = ?2
       UNION ALL
       SELECT identity, submission, 1 AS settled, 1 AS preference FROM settled_reports
         WHERE identity = ?1
       UNION ALL
       SELECT identity, submission, 0 AS settled, 2 AS preference FROM replaced_reports
         WHERE identity = ?1 AND caller_input = ?2
       UNION ALL
       SELECT identity, submission, 0 AS settled, 3 AS preference FROM pending_reports
         WHERE identity = ?1
       ORDER BY preference`
    )
    .all(identity, callerInput);
  for (const { preference, ...report } of reports) {
    const replaced = preference === 2;
    if (preference === 0) return { ...report, replaced };
    const saved = parseSavedReport(report.submission);
    if (pullFields(saved.submission.pull_request) !== pullFields(pull)) continue;
    if (preference !== 1 || saved.caller_input === callerInput) return { ...report, replaced };
  }
  if (reports.length !== 0) return undefined;
  const unknownInput = store
    .query("SELECT 1 FROM refused_reports WHERE identity = ? AND caller_input = ''")
    .get(identity);
  if (unknownInput !== null) throw new Error(TASK_REPORT_CONFIRMATION_REQUIRED);
  return undefined;
}

// pend makes submission the launch's pending report. A different pending report, whose answer
// Dispatch has not given, keeps its request key among the replaced reports, under its caller input.
function pend(store: Database, identity: string, submission: string): void {
  store.run(
    `INSERT INTO replaced_reports
     SELECT identity, coalesce(json_extract(submission, '$.caller_input'), ''), submission
       FROM pending_reports WHERE identity = ?1 AND submission <> ?2
     ON CONFLICT(identity, caller_input) DO UPDATE SET submission = excluded.submission`,
    [identity, submission]
  );
  store.run(`DELETE FROM replaced_reports WHERE identity = ? AND submission = ?`, [
    identity,
    submission,
  ]);
  store.run(
    `INSERT INTO pending_reports VALUES (?, ?)
     ON CONFLICT(identity) DO UPDATE SET submission = excluded.submission`,
    [identity, submission]
  );
}

export class TaskReportStore {
  readonly #session: string;
  readonly #file: string;

  constructor(env: NodeJS.ProcessEnv, session: string) {
    this.#session = session;
    this.#file = join(sessionDirectory(env, session), "legion-task-reports.sqlite");
  }

  hasReplayablePending(): boolean {
    if (statSync(this.#file, { throwIfNoEntry: false }) === undefined) return false;
    return withStore(this.#file, (store) => {
      const pending = store.query<{ submission: string }, []>(
        "SELECT submission FROM pending_reports"
      );
      for (const { submission } of pending.iterate()) {
        try {
          parseSavedReport(submission);
          return true;
        } catch {}
      }
      return false;
    });
  }

  onPendingChange(listener: PendingChange): () => void {
    const listeners = pendingListeners.get(this.#file) ?? new Set<PendingChange>();
    listeners.add(listener);
    pendingListeners.set(this.#file, listeners);
    return () => {
      if (listeners.delete(listener) && listeners.size === 0) pendingListeners.delete(this.#file);
    };
  }

  #notifyPendingChange(): void {
    for (const listener of pendingListeners.get(this.#file) ?? []) {
      try {
        listener();
      } catch (error) {
        console.warn(`Could not update pending task-report work: ${messageFor(error)}`);
      }
    }
  }

  // find answers the saved report that a call takes (savedReportFor). It takes a replaced report back
  // as save does, so the call sends that report under its key without building it again from a
  // checkout that can have moved on.
  find(
    identity: TaskReportIdentity,
    callerInput: string,
    pull: WorkflowRunReportInput["pull_request"]
  ): SavedReport | undefined {
    if (statSync(this.#file, { throwIfNoEntry: false }) === undefined) return undefined;
    const key = JSON.stringify(identity);
    let restored = false;
    const found = withStore(this.#file, (store) => {
      const take = store.transaction((): SavedReport | undefined => {
        const saved = savedReportFor(store, key, callerInput, pull);
        if (saved === undefined) return undefined;
        const { replaced, ...report } = saved;
        if (replaced) {
          pend(store, key, report.submission);
          restored = true;
        }
        return report;
      });
      return take.immediate();
    });
    if (restored) this.#notifyPendingChange();
    return found;
  }

  save(
    identity: TaskReportIdentity,
    reportWriteRoute: "reports",
    callerInput: string,
    submission: WorkflowRunReportInput,
    savedAt = Date.now()
  ): SavedReport {
    mkdirSync(dirname(this.#file), { recursive: true, mode: 0o700 });
    closeSync(openSync(this.#file, "a", 0o600));
    const key = JSON.stringify(identity);
    const saved = withStore(this.#file, (store) => {
      const keep = store.transaction((): SavedReport => {
        const existing = savedReportFor(store, key, callerInput, submission.pull_request);
        if (existing !== undefined) {
          const { replaced, ...report } = existing;
          if (replaced) pend(store, key, report.submission);
          return report;
        }
        const pending: SavedReport = {
          identity: key,
          submission: JSON.stringify({
            report_write_route: reportWriteRoute,
            request_key: randomUUID(),
            caller_input: callerInput,
            saved_at: savedAt,
            submission,
          }),
          settled: 0,
        };
        pend(store, key, pending.submission);
        return pending;
      });
      return keep.immediate();
    });
    this.#notifyPendingChange();
    return saved;
  }

  async send(report: SavedReport, caller: "agent" | "replay", options: SendOptions): Promise<Sent> {
    const key = this.#key(report);
    let sender = senders.get(key);
    if (sender === undefined) {
      const alone = Promise.withResolvers<Sent>();
      const [, issue, run, launch] = reportIdentity.parse(JSON.parse(report.identity));
      const waitState = { pullUnavailable: false };
      sender = {
        session: this.#session,
        task: `task:${issue}:${run.toLowerCase()}:${launch}:`,
        alone: alone.promise,
        agentKnows: false,
        waitState,
        pending: () => report.settled === 0 && this.#isPending(report),
        sent: this.#deliver(report, caller, options, waitState, (unconfirmed) =>
          alone.resolve({ unconfirmed })
        ).finally(() => senders.delete(key)),
      };
      senders.set(key, sender);
    }
    const sent = await Promise.race([sender.sent, sender.alone]);
    if (caller === "agent" && "unconfirmed" in sent) sender.agentKnows = true;
    return sent;
  }

  async #deliver(
    report: SavedReport,
    caller: "agent" | "replay",
    options: SendOptions,
    waitState: Sender["waitState"],
    goOnAlone: (unconfirmed: Unconfirmed) => void
  ): Promise<Sent> {
    const { identity, submission: saved, settled } = report;
    const savedReport = parseSavedReport(saved);
    const [session, issue, run, launch, binding, afterReceipt] = reportIdentity.parse(
      JSON.parse(identity)
    );
    const { submission, request_key: key } = savedReport;
    if (
      session !== this.#session ||
      submission.launch !== launch ||
      submission.binding_id !== binding ||
      (submission.after_receipt ?? null) !== afterReceipt
    ) {
      throw new Error("The saved task report does not match its identity.");
    }
    const { now = Date.now, publishWait, tellAgent } = options;
    const startedAt = now();
    const savedAt = savedReport.saved_at ?? startedAt;
    const pull = submission.pull_request;
    const answerBy = startedAt + ANSWER_WITHIN_MS;
    let agentWaits = caller === "agent";
    let goesOn = !agentWaits;
    let reason: string | undefined;
    let { signal } = options;
    let retryDelay = 1_000;
    let noticeInFlight: Promise<void> | undefined;
    const pause = async (): Promise<void> => {
      await (options.sleep?.(retryDelay, signal) ??
        wait(retryDelay, undefined, { signal, ref: agentWaits }));
      retryDelay = Math.min(retryDelay * 2, 30_000);
    };
    for (;;) {
      signal?.throwIfAborted();
      let receipt: WorkflowRunReportReceipt;
      try {
        const dispatch = await options.dispatch?.();
        if (settled === 0 && !this.#isPending(report)) return REPORT_REPLACED;
        if (dispatch === undefined) return { receipt: undefined };
        receipt = await dispatch.reportWorkflowRun(issue, run, submission, signal, key);
      } catch (error) {
        signal?.throwIfAborted();
        const answer =
          error instanceof DispatchServiceError && error.fromDispatch ? error : undefined;
        const pullUnavailable =
          answer?.status === 503 && answer.code === RUN_REPORT_PULL_IDENTITY_UNAVAILABLE;
        if (answer !== undefined) {
          waitState.pullUnavailable = pullUnavailable;
        }
        if (
          answer?.status === 409 &&
          answer.code === "RUN_REPORT_CONFLICT" &&
          answer.message ===
            "RUN_REPORT_CONFLICT: this submission already holds different report facts"
        ) {
          // A report that a different one replaced keeps no key once Dispatch refused it for good: a
          // call with it again answers the same conflict and leaves its replacement pending.
          if (settled === 0 && !this.#isPending(report)) {
            this.#refuseReplaced(report, savedReport.caller_input ?? "");
          } else {
            withStore(this.#file, (store) =>
              store.run("DELETE FROM pending_reports WHERE identity = ? AND submission = ?", [
                identity,
                saved,
              ])
            );
          }
          this.#notifyPendingChange();
          if (!agentWaits) await tellAgent?.(REPORT_CONFLICT.error);
          return REPORT_CONFLICT;
        }
        if (settled === 0 && !this.#isPending(report)) return REPORT_REPLACED;
        const refusal =
          answer !== undefined &&
          answer.status < 500 &&
          (agentWaits || (answer.status !== 401 && answer.status !== 429))
            ? answer
            : undefined;
        if (refusal !== undefined) {
          const refusedInput = savedReport.caller_input ?? "";
          if (!agentWaits && tellAgent !== undefined) {
            const message =
              `Dispatch refused your task report for ${issue}, run ${run}. Dispatch says: ${messageFor(refusal)}\n` +
              "If the task is still yours, correct what Dispatch names and call handoff_complete again with the same task_report.";
            retryDelay = 1_000;
            void this.#tellRefusal(report, refusedInput, () => tellAgent(message), pause);
          } else if (
            settled === 0 &&
            refusal.status === 400 &&
            (refusal.code === "RUN_REPORT_INPUT" ||
              refusal.code === "DECISION_BLOCK_IN_BODY" ||
              refusal.code === "CAP_EXCEEDED")
          ) {
            this.#settle(report, refusedInput);
          }
          throw error;
        }
        goesOn ||= pullUnavailable;
        if (!goesOn) throw error;
        if (agentWaits && now() + retryDelay > answerBy) {
          agentWaits = false;
          signal = undefined;
        }
        if (answer !== undefined || reason === undefined) reason = messageFor(error);
        if (
          settled === 0 &&
          pullUnavailable &&
          publishWait !== undefined &&
          noticeInFlight === undefined &&
          now() - savedAt >= REPORT_WAIT_NOTICE_AFTER_MS
        ) {
          const target = pull === undefined ? "" : ` names ${pull.repository}#${pull.number} and`;
          const checkPull =
            pull === undefined
              ? "Check the repository and pull request number configured for this launch, and check that the pull request is open. "
              : "Check that the pull request is open in that repository. If the repository or number is wrong, tell the agent to correct it and report again with the same task launch. ";
          const message =
            `Check whether the task for attempt ${run}, launch ${launch}, of ${issue} already has an accepted report. ` +
            "If it does, or if the launch was stopped or replaced, nothing more is needed. " +
            `The saved report${target} has waited at least 10 minutes. ` +
            checkPull +
            "If both are right, the GitHub event may be missing. A new event on that pull request, such as a push or an edit, lets the saved report settle.\n\n" +
            `Dispatch says ${reason}`;
          noticeInFlight = Promise.resolve()
            .then(async () => {
              if (signal?.aborted) return;
              const reserved = withStore(this.#file, (store) =>
                store.run(
                  `INSERT INTO report_wait_notices (request_key, last_attempt)
                   SELECT ?, ? WHERE EXISTS (
                     SELECT 1 FROM pending_reports WHERE identity = ? AND submission = ?
                   )
                   ON CONFLICT(request_key) DO UPDATE SET last_attempt = excluded.last_attempt
                   WHERE told = 0 AND last_attempt <= excluded.last_attempt - ?`,
                  [key, now(), identity, saved, REPORT_WAIT_NOTICE_RETRY_MS]
                )
              );
              if (reserved.changes === 0) return;
              const result = await publishWait({
                issue,
                message,
                idempotencyKey: `pull-wait/${key}`,
                sourceSessionID: session,
              });
              if (
                result === undefined ||
                "keyTaken" in result ||
                (result.kept === true && (result.keptUntil ?? 0) <= 0)
              ) {
                return;
              }
              withStore(this.#file, (store) =>
                store.run("UPDATE report_wait_notices SET told = 1 WHERE request_key = ?", [key])
              );
            })
            .catch(() => {})
            .finally(() => {
              noticeInFlight = undefined;
            });
        }
        if (!agentWaits) {
          goOnAlone({
            commit: submission.commit,
            reason,
            hasPullRequest: submission.pull_request !== undefined,
          });
        }
        await pause();
        continue;
      }
      if (
        receipt.issue !== issue ||
        receipt.run !== run.toLowerCase() ||
        receipt.launch !== launch ||
        receipt.session !== session
      ) {
        throw new Error("Dispatch did not return a receipt for this task report.");
      }
      if (settled === 0) this.#settle(report);
      return { receipt };
    }
  }

  #key(report: SavedReport): string {
    return [this.#file, report.identity, report.submission].join("\n");
  }

  #isPending({ identity, submission }: SavedReport): boolean {
    return withStore(
      this.#file,
      (store) =>
        store
          .query("SELECT 1 FROM pending_reports WHERE identity = ? AND submission = ?")
          .get(identity, submission) !== null
    );
  }

  async #tellRefusal(
    report: SavedReport,
    refusedInput: string,
    tell: () => void | Promise<void>,
    pause: () => Promise<void>
  ): Promise<void> {
    const key = this.#key(report);
    if (refusalsBeingTold.has(key)) return;
    refusalsBeingTold.add(key);
    try {
      while (report.settled === 1 || this.#isPending(report)) {
        try {
          await tell();
        } catch {
          await pause();
          continue;
        }
        if (report.settled === 0) this.#settle(report, refusedInput);
        return;
      }
    } catch {
      return;
    } finally {
      refusalsBeingTold.delete(key);
    }
  }

  // refuseReplaced keeps a replaced report that Dispatch refused for good as a refusal of its caller
  // input, where it is still among the replaced reports.
  #refuseReplaced(report: SavedReport, callerInput: string): void {
    withStore(this.#file, (store) => {
      const refuse = store.transaction(() => {
        const removed = store.run(
          "DELETE FROM replaced_reports WHERE identity = ? AND submission = ?",
          [report.identity, report.submission]
        );
        if (removed.changes > 0) {
          store.run("INSERT OR IGNORE INTO refused_reports VALUES (?, ?, ?)", [
            report.identity,
            callerInput,
            report.submission,
          ]);
        }
      });
      refuse.immediate();
    });
  }

  #settle(report: SavedReport, refusedInput?: string): void {
    withStore(this.#file, (store) => {
      const settle = store.transaction(() => {
        if (refusedInput === undefined) {
          store.run("INSERT OR IGNORE INTO settled_reports VALUES (?, ?)", [
            report.identity,
            report.submission,
          ]);
        } else {
          store.run("INSERT OR IGNORE INTO refused_reports VALUES (?, ?, ?)", [
            report.identity,
            refusedInput,
            report.submission,
          ]);
        }
        for (const table of ["pending_reports", "replaced_reports"]) {
          store.run(`DELETE FROM ${table} WHERE identity = ? AND submission = ?`, [
            report.identity,
            report.submission,
          ]);
        }
      });
      settle.immediate();
    });
    this.#notifyPendingChange();
  }

  async replay(options: SendOptions & { readonly warn: (message: string) => void }): Promise<void> {
    if (options.signal?.aborted || statSync(this.#file, { throwIfNoEntry: false }) === undefined) {
      return;
    }
    const pending = withStore(this.#file, (store) =>
      store
        .query<SavedReport, []>(
          "SELECT identity, submission, 0 AS settled FROM pending_reports ORDER BY rowid"
        )
        .all()
    );
    await Promise.all(
      pending.map(async (report) => {
        try {
          const sent = await this.send(report, "replay", options);
          if ("unconfirmed" in sent) {
            options.warn(`A saved task report waits for Dispatch: ${sent.unconfirmed.reason}`);
          }
        } catch (error) {
          if (!options.signal?.aborted) {
            options.warn(`Could not replay a task report: ${messageFor(error)}`);
          }
        }
      })
    );
  }
}
