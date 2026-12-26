import { Database } from "bun:sqlite";
import { closeSync, mkdirSync, openSync, statSync } from "node:fs";
import { dirname, join } from "node:path";
import { setTimeout as wait } from "node:timers/promises";
import type {
  WorkflowRunReportInput,
  WorkflowRunReportReceipt,
} from "@legion/contracts/dispatch-api-v2";
import {
  type DispatchClient,
  DispatchServiceError,
  RUN_REPORT_PULL_IDENTITY_UNAVAILABLE,
} from "@legion/envoy-client/dispatch-http";
import { sessionDirectory } from "@legion/envoy-client/dispatch-session-directory";
import { messageFor } from "@legion/envoy-client/errors";
import { z } from "zod";

const reportIdentity = z.tuple([
  z.string(),
  z.string(),
  z.string(),
  z.number().int().positive(),
  z.string(),
  z.string().nullable(),
]);

export type TaskReportIdentity = readonly [
  session: string,
  issue: string,
  run: string,
  launch: number,
  bindingId: string,
  afterReceipt: string | null,
];

interface PendingReport {
  readonly identity: string;
  readonly submission: string;
}

function withStore<T>(file: string, use: (store: Database) => T): T {
  const store = new Database(file, { create: false });
  try {
    store.run(`CREATE TABLE IF NOT EXISTS pending_reports (
      identity TEXT PRIMARY KEY, submission TEXT NOT NULL
    )`);
    return use(store);
  } finally {
    store.close();
  }
}

export class TaskReportStore {
  readonly #session: string;
  readonly #file: string;

  constructor(env: NodeJS.ProcessEnv, session: string) {
    this.#session = session;
    this.#file = join(sessionDirectory(env, session), "legion-task-reports.sqlite");
  }

  find(identity: TaskReportIdentity): PendingReport | undefined {
    if (statSync(this.#file, { throwIfNoEntry: false }) === undefined) return undefined;
    return withStore(this.#file, (store) => {
      return (
        store
          .query<PendingReport, [string]>("SELECT * FROM pending_reports WHERE identity = ?")
          .get(JSON.stringify(identity)) ?? undefined
      );
    });
  }

  save(identity: TaskReportIdentity, submission: WorkflowRunReportInput): PendingReport {
    mkdirSync(dirname(this.#file), { recursive: true, mode: 0o700 });
    closeSync(openSync(this.#file, "a", 0o600));
    const key = JSON.stringify(identity);
    return withStore(this.#file, (store) => {
      const keep = store.transaction(() => {
        store.run("INSERT OR IGNORE INTO pending_reports VALUES (?, ?)", [
          key,
          JSON.stringify(submission),
        ]);
        const pending = store
          .query<PendingReport, [string]>("SELECT * FROM pending_reports WHERE identity = ?")
          .get(key);
        if (pending === null) throw new Error("The task report could not be saved.");
        return pending;
      });
      return keep.immediate();
    });
  }

  async send(
    pending: PendingReport,
    dispatch: DispatchClient,
    freshDispatch: () => Promise<DispatchClient | undefined>,
    signal: AbortSignal | undefined
  ): Promise<WorkflowRunReportReceipt> {
    const [session, issue, run, launch, binding, afterReceipt] = reportIdentity.parse(
      JSON.parse(pending.identity)
    );
    const submission = JSON.parse(pending.submission) as WorkflowRunReportInput;
    if (
      session !== this.#session ||
      submission.launch !== launch ||
      submission.binding_id !== binding ||
      (submission.after_receipt ?? null) !== afterReceipt
    ) {
      throw new Error("The saved task report does not match its identity.");
    }
    let retryDelay = 1_000;
    for (;;) {
      signal?.throwIfAborted();
      let receipt: WorkflowRunReportReceipt;
      try {
        receipt = await dispatch.reportWorkflowRun(issue, run, submission, signal);
      } catch (error) {
        if (error instanceof DispatchServiceError && error.fromDispatch) {
          if (error.status === 503 && error.code === RUN_REPORT_PULL_IDENTITY_UNAVAILABLE) {
            await wait(retryDelay, undefined, { signal });
            const refreshed = await freshDispatch();
            if (refreshed === undefined) {
              throw new Error(
                "Dispatch is not configured for this session. The task report is saved for replay."
              );
            }
            dispatch = refreshed;
            retryDelay = Math.min(retryDelay * 2, 30_000);
            continue;
          }
          if (
            error.status === 400 &&
            (error.code === "RUN_REPORT_INPUT" ||
              error.code === "DECISION_BLOCK_IN_BODY" ||
              error.code === "CAP_EXCEEDED")
          ) {
            this.#clear(pending);
          }
        }
        throw error;
      }
      if (
        receipt.issue !== issue ||
        receipt.run !== run ||
        receipt.launch !== launch ||
        receipt.session !== session
      ) {
        throw new Error("Dispatch did not return a receipt for this task report.");
      }
      this.#clear(pending);
      return receipt;
    }
  }

  #clear(pending: PendingReport): void {
    withStore(this.#file, (store) => {
      store.run("DELETE FROM pending_reports WHERE identity = ? AND submission = ?", [
        pending.identity,
        pending.submission,
      ]);
    });
  }

  async replay(options: {
    readonly dispatch: () => Promise<DispatchClient | undefined>;
    readonly signal?: AbortSignal;
    readonly warn: (message: string) => void;
  }): Promise<void> {
    if (options.signal?.aborted || statSync(this.#file, { throwIfNoEntry: false }) === undefined) {
      return;
    }
    const pending = withStore(this.#file, (store) =>
      store.query<PendingReport, []>("SELECT * FROM pending_reports ORDER BY rowid").all()
    );
    if (pending.length === 0) return;
    const dispatch = await options.dispatch();
    if (dispatch === undefined) return;
    await Promise.all(
      pending.map(async (report) => {
        try {
          await this.send(report, dispatch, options.dispatch, options.signal);
        } catch (error) {
          if (!options.signal?.aborted) {
            options.warn(`Could not replay a task report: ${messageFor(error)}`);
          }
        }
      })
    );
  }
}
