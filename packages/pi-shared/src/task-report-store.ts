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

const ANSWER_WITHIN_MS = 45_000;

interface Unconfirmed {
  readonly commit: string | undefined;
  readonly reason: string;
}

type Sent =
  | { readonly receipt: WorkflowRunReportReceipt | undefined }
  | { readonly unconfirmed: Unconfirmed };

interface SendOptions {
  readonly dispatch: (() => Promise<DispatchClient | undefined>) | undefined;
  readonly signal: AbortSignal | undefined;
  readonly tellAgent: ((message: string) => void | Promise<void>) | undefined;
  readonly now?: (() => number) | undefined;
  readonly sleep?: ((ms: number, signal?: AbortSignal) => Promise<void>) | undefined;
}

interface Sender {
  readonly session: string;
  readonly sent: Promise<Sent>;
  readonly alone: Promise<Sent>;
  readonly task: string;
  agentKnows: boolean;
  work?: string | undefined;
}

const senders = new Map<string, Sender>();
const refusalsBeingTold = new Set<string>();

export function taskReportWaits(session: string, work: string | undefined): boolean {
  for (const sender of senders.values()) {
    if (sender.session !== session || !sender.agentKnows) continue;
    if (work?.startsWith("task:")) {
      if (work.startsWith(sender.task)) return true;
      continue;
    }
    sender.work ??= work;
    if (sender.work === work) return true;
  }
  return false;
}

function withStore<T>(file: string, use: (store: Database) => T): T {
  const store = new Database(file, { create: false });
  try {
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
    return use(store);
  } finally {
    store.close();
  }
}

function savedReportFor(
  store: Database,
  identity: string,
  callerInput: string
): SavedReport | undefined {
  const report = store
    .query<SavedReport, [string, string]>(
      `SELECT identity, submission, 1 AS settled, 0 AS preference FROM refused_reports
         WHERE identity = ?1 AND caller_input = ?2
       UNION ALL
       SELECT identity, submission, 1 AS settled, 1 AS preference FROM settled_reports
         WHERE identity = ?1
       UNION ALL
       SELECT identity, submission, 0 AS settled, 2 AS preference FROM pending_reports
         WHERE identity = ?1
       ORDER BY preference LIMIT 1`
    )
    .get(identity, callerInput);
  if (report !== null) return report;
  const unknownInput = store
    .query("SELECT 1 FROM refused_reports WHERE identity = ? AND caller_input = ''")
    .get(identity);
  if (unknownInput !== null) throw new Error(TASK_REPORT_CONFIRMATION_REQUIRED);
  return undefined;
}

export class TaskReportStore {
  readonly #session: string;
  readonly #file: string;

  constructor(env: NodeJS.ProcessEnv, session: string) {
    this.#session = session;
    this.#file = join(sessionDirectory(env, session), "legion-task-reports.sqlite");
  }

  find(identity: TaskReportIdentity, callerInput: string): SavedReport | undefined {
    if (statSync(this.#file, { throwIfNoEntry: false }) === undefined) return undefined;
    return withStore(this.#file, (store) =>
      savedReportFor(store, JSON.stringify(identity), callerInput)
    );
  }

  save(
    identity: TaskReportIdentity,
    reportWriteRoute: "reports",
    callerInput: string,
    submission: WorkflowRunReportInput
  ): SavedReport {
    mkdirSync(dirname(this.#file), { recursive: true, mode: 0o700 });
    closeSync(openSync(this.#file, "a", 0o600));
    const key = JSON.stringify(identity);
    return withStore(this.#file, (store) => {
      const keep = store.transaction(() => {
        const existing = savedReportFor(store, key, callerInput);
        if (existing !== undefined) return existing;
        const pending: SavedReport = {
          identity: key,
          submission: JSON.stringify({
            report_write_route: reportWriteRoute,
            request_key: randomUUID(),
            caller_input: callerInput,
            submission,
          }),
          settled: 0,
        };
        store.run("INSERT INTO pending_reports VALUES (?, ?)", [
          pending.identity,
          pending.submission,
        ]);
        return pending;
      });
      return keep.immediate();
    });
  }

  async send(report: SavedReport, caller: "agent" | "replay", options: SendOptions): Promise<Sent> {
    const key = this.#key(report);
    let sender = senders.get(key);
    if (sender === undefined) {
      const alone = Promise.withResolvers<Sent>();
      const [, issue, run, launch] = reportIdentity.parse(JSON.parse(report.identity));
      sender = {
        session: this.#session,
        task: `task:${issue}:${run.toLowerCase()}:${launch}:`,
        alone: alone.promise,
        agentKnows: false,
        sent: this.#deliver(report, caller, options, (unconfirmed) =>
          alone.resolve({ unconfirmed })
        )
          .then((receipt) => ({ receipt }))
          .finally(() => senders.delete(key)),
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
    goOnAlone: (unconfirmed: Unconfirmed) => void
  ): Promise<WorkflowRunReportReceipt | undefined> {
    const { identity, submission: saved, settled } = report;
    let savedReport: z.output<typeof pendingSubmission>;
    try {
      savedReport = pendingSubmission.parse(JSON.parse(saved));
    } catch {
      throw new Error(TASK_REPORT_CONFIRMATION_REQUIRED);
    }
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
    const { now = Date.now, tellAgent } = options;
    const answerBy = now() + ANSWER_WITHIN_MS;
    let agentWaits = caller === "agent";
    let goesOn = !agentWaits;
    let reason: string | undefined;
    let { signal } = options;
    let retryDelay = 1_000;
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
        if (dispatch === undefined) return undefined;
        receipt = await dispatch.reportWorkflowRun(issue, run, submission, signal, key);
      } catch (error) {
        signal?.throwIfAborted();
        const answer =
          error instanceof DispatchServiceError && error.fromDispatch ? error : undefined;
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
        goesOn ||= answer?.code === RUN_REPORT_PULL_IDENTITY_UNAVAILABLE;
        if (!goesOn) throw error;
        if (agentWaits && now() + retryDelay > answerBy) {
          agentWaits = false;
          signal = undefined;
        }
        if (answer !== undefined || reason === undefined) reason = messageFor(error);
        if (!agentWaits) goOnAlone({ commit: submission.commit, reason });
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
      return receipt;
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
        store.run("DELETE FROM pending_reports WHERE identity = ? AND submission = ?", [
          report.identity,
          report.submission,
        ]);
      });
      settle.immediate();
    });
  }

  async replay(options: SendOptions & { readonly warn: (message: string) => void }): Promise<void> {
    if (options.signal?.aborted || statSync(this.#file, { throwIfNoEntry: false }) === undefined) {
      return;
    }
    const pending = withStore(this.#file, (store) =>
      store
        .query<SavedReport, []>(
          `SELECT identity, submission, 0 AS settled FROM pending_reports
           WHERE NOT EXISTS (
             SELECT 1 FROM settled_reports WHERE identity = pending_reports.identity
           )
           ORDER BY rowid`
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
