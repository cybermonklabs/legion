import { dispatchCreateKey } from "./commands.ts";
import { loadConfig, type ProxyConfig } from "./config.ts";
import { newEntry } from "./entry.ts";
import { proxySession, reportUsingLedger } from "./failure-report.ts";
import { asObject } from "./json.ts";
import { PersistentJudgeReadFailure } from "./judge-read-failures.ts";
import type { LearningJournal } from "./learning-daily-asks.ts";
import { getLearning } from "./learning-daily-events.ts";
import { followUpDailySpecEdits } from "./learning-daily-followups.ts";
import { DailyReadFailure, dailyReadKey } from "./learning-daily-history-read.ts";
import { planDailyEdits } from "./learning-daily-plans.ts";
import { dailyPublications } from "./learning-daily-publication.ts";
import { dayPlans } from "./learning-daily-schedule.ts";
import { settleLearningBatches } from "./learning-daily-settle.ts";
import { LearningUnattributedError } from "./learning-dispatch-create.ts";
import { type Ledger, LedgerConflictError, stopIsCurrent } from "./ledger.ts";
import { reportFilePath } from "./report-destination.ts";
import { checkWakeDeadline } from "./wake-deadline.ts";

export async function runDailyLearning(
  config: ProxyConfig,
  ledger: Ledger,
  day: string,
  startedAt = new Date()
) {
  if (config.learning !== "propose") return { state: "off" };
  const issue = config.learning_to;
  if (!issue) throw new Error("learning: propose requires learning_to to name a Dispatch issue");
  const records = await ledger.readDays();
  const session = proxySession();
  const owner = config.owner.email.toLowerCase();
  const journal: LearningJournal = {
    records,
    session,
    owner,
    readConfig: config,
    async failed(ref, error) {
      failed(ref, error);
      if (error instanceof DailyReadFailure && error.terminal) await recordTerminalReads();
    },
    async beforeWrite() {
      checkWakeDeadline();
      const current = loadConfig(config.path);
      if (
        current.learning !== "propose" ||
        current.owner.email.toLowerCase() !== owner ||
        current.learning_to !== issue ||
        current.ledger !== config.ledger
      ) {
        throw new Error("The daily learning worker is no longer active for this owner and ledger");
      }
      checkWakeDeadline();
    },
    async verifyWriter() {
      const identity = asObject(await getLearning("/api/v1/whoami"));
      if (identity?.kind !== "agent" || identity.session !== session) {
        throw new Error("Dispatch did not prove the daily learning worker's own session");
      }
    },
    async append(fields) {
      const row = await ledger.append(
        newEntry({ ...fields, kind: "proxy", session, actor: `agent:${session}` })
      );
      records.push(row);
      return row;
    },
  };
  const failures = new Map<string, Set<string>>();
  const readFailures = new Map<string, DailyReadFailure>();
  function failed(ref: string, error: unknown) {
    if (error instanceof LearningUnattributedError) return;
    if (error instanceof DailyReadFailure) {
      readFailures.set(`${error.item}@${error.revision}:${error.read}`, error);
      return;
    }
    const cause = error instanceof Error ? error.message : String(error);
    const items = failures.get(cause) ?? new Set<string>();
    items.add(ref);
    failures.set(cause, items);
  }
  const report = async (
    type: string,
    key: string,
    message: string,
    item?: string,
    at = new Date().toISOString()
  ) => {
    if (records.some((row) => row.type === "report" && row.failure_key === key)) return;
    const latest = await ledger.readDays();
    if (latest.some((row) => row.type === "report" && row.failure_key === key)) return;
    if (stopIsCurrent(latest)) {
      await journal.append({ type: "report", failure_type: type, failure_key: key, message });
    } else {
      await reportUsingLedger(
        config,
        { type, key, at, kind: "proxy", item, message },
        session,
        ledger,
        reportFilePath(config.report_to)
          ? { ownerDelivered: false, pending: [], deliveryKey: key }
          : undefined
      );
    }
  };
  for (const row of records) {
    if (
      row.type !== "verdict" ||
      row.kind !== "proxy" ||
      row.verdict !== "cannot_judge" ||
      typeof row.item !== "string" ||
      (typeof row.revision !== "string" && typeof row.revision !== "number") ||
      typeof row.required_read !== "string" ||
      typeof row.cannot_judge_reason !== "string" ||
      row.failure_key !== dailyReadKey(owner, row.item, row.revision, row.required_read)
    )
      continue;
    await report("cannot_judge", row.failure_key, row.cannot_judge_reason, row.item, row.at);
  }
  const reportedReads = new Set<string>();
  let terminalWrites = Promise.resolve();
  const recordTerminalReads = () => {
    const flushed = terminalWrites.then(async () => {
      for (const [ref, failure] of readFailures) {
        if (!failure.terminal || reportedReads.has(ref)) continue;
        const key = dailyReadKey(owner, failure.item, failure.revision, failure.read);
        const { cause } = failure;
        const times =
          cause instanceof PersistentJudgeReadFailure
            ? { first_failure_at: cause.firstFailureAt, last_failure_at: cause.lastFailureAt }
            : {};
        const row =
          records.find(({ type, failure_key }) => type === "verdict" && failure_key === key) ??
          (await journal.append({
            type: "verdict",
            state: "verdict",
            mode: "shadow",
            item: failure.item,
            ...(failure.project && { project: failure.project }),
            revision: failure.revision,
            verdict: "cannot_judge",
            cannot_judge_reason: failure.message,
            failure_key: key,
            required_read: failure.read,
            ...times,
          }));
        await report("cannot_judge", key, failure.message, failure.item, row.at);
        reportedReads.add(ref);
      }
    });
    terminalWrites = flushed.catch(() => {});
    return flushed;
  };
  const askReadFailures = new Map<string, DailyReadFailure>();
  const plans = dayPlans(records, owner);
  const blocked = new Set<string>();
  let pending = 0;
  let settledPrevious = false;
  const settlePrevious = async () => {
    if (settledPrevious) return;
    settledPrevious = true;
    pending += await settleLearningBatches(journal, plans, issue, failed, blocked, askReadFailures);
  };
  if (!plans.some((plan) => plan.day === day)) {
    const sourceStart = new Date(Date.parse(day) - 86_400_000);
    try {
      records.splice(0, records.length, ...(await ledger.readDays()));
      const initial = records.find(
        (row) => row.type === "learning_source" && row.learning_owner === owner
      );
      if (!initial && !plans.some((plan) => plan.cursor !== undefined)) {
        await journal.beforeWrite();
        await journal.append({
          type: "learning_source",
          learning_owner: owner,
          source_from: sourceStart.toISOString(),
        });
      }
      const { edits, drafts, sourceCursor, sourceCursorAt, sourceIds } = await planDailyEdits(
        {
          ...config,
          onTerminalRead: async (failure) => {
            await journal.failed?.(failure.item, failure);
          },
        },
        records,
        day,
        startedAt,
        failed,
        blocked,
        settlePrevious,
        askReadFailures
      );
      await journal.beforeWrite();
      await recordTerminalReads();
      const readsComplete = ![...readFailures.values()].some(({ terminal }) => !terminal);
      try {
        records.push(
          await ledger.append(
            newEntry({
              type: "learning_day",
              kind: "proxy",
              session,
              actor: `agent:${session}`,
              item: "dispatch://owner-proxy/daily-learning",
              revision: day,
              mode: "shadow",
              day,
              learning_owner: owner,
              learning_issue: issue,
              edits,
              draft_edits: drafts,
              source_cursor: readsComplete ? sourceCursor : undefined,
              source_cursor_at: readsComplete ? sourceCursorAt : undefined,
              source_ids: sourceIds,
              arrived: startedAt.toISOString(),
              state: "final",
            }),
            { ifLatest: null }
          )
        );
      } catch (error) {
        if (!(error instanceof LedgerConflictError)) throw error;
        records.splice(0, records.length, ...(await ledger.readDays()));
      }
      pending += await settleLearningBatches(
        journal,
        dayPlans(records, owner).filter((plan) => plan.day === day),
        issue,
        failed,
        blocked,
        askReadFailures
      );
    } catch (error) {
      failed(`dispatch://owner-proxy/daily-learning/${day}`, error);
    }
  }
  await settlePrevious();
  pending += await followUpDailySpecEdits(
    journal,
    dailyPublications(records, owner, dayPlans(records, owner)).filter(
      ({ artifact }) => !blocked.has(artifact)
    ),
    failed
  );
  await recordTerminalReads();
  for (const [cause, items] of failures) {
    const key = dispatchCreateKey("learning-daily-failure", owner, day, cause);
    await report("source_unreadable", key, `${cause}\n\n${[...items].join("\n")}`);
  }
  return { state: "processed", day, pending, failures: failures.size + readFailures.size };
}
