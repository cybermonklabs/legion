import { Database } from "bun:sqlite";
import { randomUUID } from "node:crypto";
import { closeSync, mkdirSync, openSync, statSync } from "node:fs";
import { dirname, join } from "node:path";
import { setTimeout as wait } from "node:timers/promises";
import {
  type NativeJsonSource,
  readNativeJson,
  type WorkflowRunReportInput,
  type WorkflowRunReportReceipt,
} from "@legion/contracts/dispatch-api-v2";
import { DispatchWriteCaller } from "@legion/envoy-client/bearer";
import {
  type DispatchClient,
  DispatchGatewayError,
  DispatchReportProviderWaitError,
  DispatchServiceError,
  DispatchWriteUnsettledError,
  RUN_REPORT_CONFLICT,
  RUN_REPORT_PULL_IDENTITY_UNAVAILABLE,
} from "@legion/envoy-client/dispatch-http";
import { sessionDirectory } from "@legion/envoy-client/dispatch-session-directory";
import { messageFor } from "@legion/envoy-client/errors";
import { z } from "zod";

const nonzeroUuid = z.uuid().refine((value) => value !== "00000000-0000-0000-0000-000000000000");
const reportIdentity = z.tuple([
  z.string().min(1),
  z.string().min(1),
  nonzeroUuid,
  z.number().int().positive(),
  nonzeroUuid,
  nonzeroUuid.nullable(),
]);

const pendingSubmission = z.object({
  report_write_route: z.literal("reports"),
  request_key: nonzeroUuid,
  caller_input: z.string().optional(),
  submission: z.custom<WorkflowRunReportInput>(
    (value) => typeof value === "object" && value !== null && !Array.isArray(value)
  ),
});

export const TASK_REPORT_CONFIRMATION_REQUIRED =
  "The task report outcome needs confirmation. Ask the architect to check for its receipt in Dispatch.";

const PAIRED_PULL_IDS =
  "The task report requires repository_id and pull_id together. Supply both positive IDs or omit both.";

function reportHadAnotherSender(error: DispatchServiceError): DispatchGatewayError {
  const answer = "An earlier send of the task report may have reached Dispatch.";
  const advice = "Send the same handoff_complete call again to get its receipt.";
  return new DispatchGatewayError(
    error.status,
    answer,
    advice,
    `${answer} ${advice}`,
    true,
    error.code
  );
}

function hasLonePullId(pull: WorkflowRunReportInput["pull_request"]): boolean {
  const repositoryId = pull?.repository_id ?? 0;
  const pullId = pull?.pull_id ?? 0;
  if (
    !Number.isInteger(repositoryId) ||
    !Number.isInteger(pullId) ||
    repositoryId < 0 ||
    pullId < 0
  ) {
    throw new Error(TASK_REPORT_CONFIRMATION_REQUIRED);
  }
  return (repositoryId === 0) !== (pullId === 0);
}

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
  readonly state: "new" | "pending" | "settled" | "refused";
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
  readonly hostSignal?: AbortSignal | undefined;
  readonly tellAgent: ((message: string) => void | Promise<void>) | undefined;
  readonly now?: (() => number) | undefined;
  readonly sleep?: ((ms: number, signal?: AbortSignal) => Promise<void>) | undefined;
}

interface Sender {
  readonly session: string;
  readonly sent: Promise<Sent>;
  readonly alone: Promise<Sent>;
  readonly task: string;
  work?: string;
  agentKnows: boolean;
}

const senders = new Map<string, Sender>();
const noticesBeingSent = new Set<string>();

export function taskReportWaits(session: string, work: string | undefined): boolean {
  if (work === undefined || work.startsWith("phase:")) return false;
  for (const sender of senders.values()) {
    if (sender.session !== session || !sender.agentKnows) continue;
    if (work.startsWith("task:")) {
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
    store.run(`CREATE TABLE IF NOT EXISTS pending_report_sends (
      identity TEXT PRIMARY KEY, request_key TEXT NOT NULL, sends INTEGER NOT NULL, sender TEXT NOT NULL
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
      `SELECT identity, submission, 'refused' AS state, 0 AS preference FROM refused_reports
         WHERE identity = ?1 AND caller_input = ?2
       UNION ALL
       SELECT identity, submission, 'settled' AS state, 1 AS preference FROM settled_reports
         WHERE identity = ?1
       UNION ALL
       SELECT identity, submission, 'pending' AS state, 2 AS preference FROM pending_reports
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
        if (hasLonePullId(submission.pull_request)) throw new Error(PAIRED_PULL_IDS);
        const pending: SavedReport = {
          identity: key,
          submission: JSON.stringify({
            report_write_route: reportWriteRoute,
            request_key: randomUUID(),
            caller_input: callerInput,
            submission,
          }),
          state: "new",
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
    const { identity, submission: saved, state } = report;
    const sources = new WeakMap<object, NativeJsonSource>();
    let savedReport: z.output<typeof pendingSubmission>;
    let bound: z.output<typeof reportIdentity>;
    try {
      const envelope = readNativeJson(saved, sources);
      if (
        typeof envelope !== "object" ||
        envelope === null ||
        sources.get(envelope)?.doubled !== false
      ) {
        throw new Error(TASK_REPORT_CONFIRMATION_REQUIRED);
      }
      savedReport = pendingSubmission.parse(envelope);
      bound = reportIdentity.parse(JSON.parse(identity));
    } catch {
      throw new Error(TASK_REPORT_CONFIRMATION_REQUIRED);
    }
    const [session, issue, run, launch, binding, afterReceipt] = bound;
    const { submission, request_key: key } = savedReport;
    const source = sources.get(submission);
    const pull = submission.pull_request;
    if (
      session !== this.#session ||
      submission.launch !== launch ||
      submission.binding_id !== binding ||
      (submission.after_receipt ?? null) !== afterReceipt ||
      source?.doubled !== false ||
      Object.hasOwn(submission, "session") ||
      Object.keys(submission).some((field) => !/^[a-z_]+$/.test(field)) ||
      (pull != null &&
        (typeof pull !== "object" ||
          sources.get(pull)?.doubled !== false ||
          Object.keys(pull).some((field) => !/^[a-z_]+$/.test(field))))
    ) {
      throw new Error(TASK_REPORT_CONFIRMATION_REQUIRED);
    }
    if (hasLonePullId(pull)) {
      if (state !== "refused" && state !== "settled") {
        this.#settle(report, savedReport.caller_input ?? "");
      }
      throw new Error(PAIRED_PULL_IDS);
    }
    const { now = Date.now, tellAgent } = options;
    const answerBy = now() + ANSWER_WITHIN_MS;
    let agentWaits = caller === "agent";
    let signal =
      options.signal !== undefined && options.hostSignal !== undefined
        ? AbortSignal.any([options.signal, options.hostSignal])
        : (options.signal ?? options.hostSignal);
    signal?.throwIfAborted();
    let dispatch = await options.dispatch?.();
    signal?.throwIfAborted();
    if (dispatch === undefined) return undefined;
    const pending = state === "new" || state === "pending";
    const sender = randomUUID();
    const firstSender = pending && this.#claimSend(report, key, sender);
    let recovering = state !== "new" || !firstSender;
    const writeCaller = new DispatchWriteCaller();
    let providerRefusal: DispatchServiceError | undefined;
    let retrying = false;
    const ownRetry = (): void => {
      if (this.#ownsSend(report, key, sender)) return;
      if (providerRefusal !== undefined) throw reportHadAnotherSender(providerRefusal);
      throw new Error(TASK_REPORT_CONFIRMATION_REQUIRED);
    };
    let retryDelay = 1_000;
    const pause = async (): Promise<void> => {
      await (options.sleep?.(retryDelay, signal) ??
        wait(retryDelay, undefined, { signal, ref: agentWaits }));
      retryDelay = Math.min(retryDelay * 2, 30_000);
    };
    for (;;) {
      signal?.throwIfAborted();
      if (retrying) ownRetry();
      let receipt: WorkflowRunReportReceipt;
      try {
        receipt = await dispatch.reportWorkflowRun(issue, run, submission, signal, key, {
          session,
          recovering,
          storedRefusal: state === "refused",
          body: source.text,
          caller: writeCaller,
          ...(retrying ? { beforeSend: ownRetry } : {}),
        });
      } catch (error) {
        signal?.throwIfAborted();
        const answer = error instanceof DispatchServiceError ? error : undefined;
        const providerWait =
          answer instanceof DispatchReportProviderWaitError ||
          (answer?.fromDispatch === true &&
            answer.status === 503 &&
            answer.code === RUN_REPORT_PULL_IDENTITY_UNAVAILABLE);
        const unclearReply =
          error instanceof DispatchWriteUnsettledError ||
          (error instanceof DispatchGatewayError &&
            error.status >= 500 &&
            error.transient &&
            error.code === `HTTP_${error.status}`);
        const retry =
          pending &&
          (providerWait ||
            (unclearReply && (providerRefusal !== undefined || caller === "replay")));
        if (!retry) {
          const inputRefusal =
            answer?.fromDispatch === true && answer.status === 400 && !recovering;
          const conflictRefusal =
            answer?.fromDispatch === true &&
            answer.status === 409 &&
            answer.code === RUN_REPORT_CONFLICT;
          if (pending && conflictRefusal) {
            if (!this.#ownsSend(report, key, sender)) throw reportHadAnotherSender(answer);
            const settleRefusal = () => this.#settle(report, savedReport.caller_input ?? "");
            if (!agentWaits && tellAgent !== undefined) {
              const message =
                `Dispatch refused your task report for ${issue}, run ${run}. Dispatch says: ${messageFor(answer)}\n` +
                "If the task is still yours, correct what Dispatch names and call handoff_complete again with the same task_report.";
              retryDelay = 1_000;
              void this.#tellOutcome(report, () => tellAgent(message), pause, settleRefusal);
            } else {
              settleRefusal();
            }
            throw error;
          }
          if (inputRefusal) {
            if (!this.#ownsSend(report, key, sender)) throw reportHadAnotherSender(answer);
            this.#settle(report, savedReport.caller_input ?? "");
          }
          if (!agentWaits && tellAgent !== undefined && answer !== undefined && !inputRefusal) {
            const message = `Dispatch could not confirm your task report for ${issue}, run ${run}. ${messageFor(answer)}`;
            retryDelay = 1_000;
            void this.#tellOutcome(report, () => tellAgent(message), pause);
          }
          throw error;
        }
        if (providerWait) providerRefusal = answer;
        if (!providerWait || answer instanceof DispatchReportProviderWaitError) recovering = true;
        retrying = true;
        ownRetry();
        if (agentWaits && now() + retryDelay > answerBy) {
          agentWaits = false;
          signal = options.hostSignal;
          signal?.throwIfAborted();
        }
        if (!agentWaits) {
          goOnAlone({ commit: submission.commit, reason: messageFor(providerRefusal ?? error) });
        }
        await pause();
        signal?.throwIfAborted();
        const refreshed = await options.dispatch?.();
        if (refreshed === undefined) {
          throw new Error(
            "Dispatch is not configured for this session. The task report is saved for replay."
          );
        }
        dispatch = refreshed;
        continue;
      }
      if (pending) this.#settle(report);
      return receipt;
    }
  }

  #claimSend(report: SavedReport, key: string, sender: string): boolean {
    return withStore(this.#file, (store) => {
      const claim = store
        .query<{ sends: number }, [string, string, string, string]>(
          `INSERT INTO pending_report_sends (identity, request_key, sends, sender)
             SELECT identity, ?3, 1, ?4 FROM pending_reports WHERE identity = ?1 AND submission = ?2
           ON CONFLICT (identity) DO UPDATE SET
             sends = CASE WHEN pending_report_sends.request_key = excluded.request_key THEN 2 ELSE 1 END,
             request_key = excluded.request_key,
             sender = excluded.sender
           RETURNING sends`
        )
        .get(report.identity, report.submission, key, sender);
      if (claim !== null) return claim.sends === 1;
      const settled = store
        .query("SELECT 1 FROM settled_reports WHERE identity = ? AND submission = ?")
        .get(report.identity, report.submission);
      if (settled === null) throw new Error(TASK_REPORT_CONFIRMATION_REQUIRED);
      return false;
    });
  }

  #ownsSend(report: SavedReport, key: string, sender: string): boolean {
    return withStore(
      this.#file,
      (store) =>
        store
          .query(
            `SELECT 1 FROM pending_reports JOIN pending_report_sends USING (identity)
         WHERE identity = ? AND submission = ? AND request_key = ? AND sender = ?`
          )
          .get(report.identity, report.submission, key, sender) !== null
    );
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

  async #tellOutcome(
    report: SavedReport,
    tell: () => void | Promise<void>,
    pause: () => Promise<void>,
    delivered?: () => void
  ): Promise<void> {
    const key = this.#key(report);
    if (noticesBeingSent.has(key)) return;
    noticesBeingSent.add(key);
    try {
      while (this.#isPending(report)) {
        try {
          await tell();
        } catch {
          await pause();
          continue;
        }
        delivered?.();
        return;
      }
    } catch {
      return;
    } finally {
      noticesBeingSent.delete(key);
    }
  }

  #settle(report: SavedReport, refusedInput?: string): void {
    withStore(this.#file, (store) => {
      const settle = store.transaction(() => {
        const { changes } = store.run(
          `DELETE FROM pending_reports WHERE identity = ?1 AND submission = ?2
           AND NOT EXISTS (SELECT 1 FROM settled_reports WHERE identity = ?1)`,
          [report.identity, report.submission]
        );
        if (changes === 0) {
          const prior =
            refusedInput === undefined
              ? store
                  .query("SELECT 1 FROM settled_reports WHERE identity = ? AND submission = ?")
                  .get(report.identity, report.submission)
              : store
                  .query(
                    "SELECT 1 FROM refused_reports WHERE identity = ? AND caller_input = ? AND submission = ?"
                  )
                  .get(report.identity, refusedInput, report.submission);
          if (prior === null) throw new Error(TASK_REPORT_CONFIRMATION_REQUIRED);
          return;
        }
        store.run("DELETE FROM pending_report_sends WHERE identity = ?", [report.identity]);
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
          `SELECT identity, submission, 'pending' AS state FROM pending_reports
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
