import { dispatchCreateKey } from "./commands.ts";
import { loadConfig, type ProxyConfig } from "./config.ts";
import { newEntry } from "./entry.ts";
import { proxySession, reportUsingLedger } from "./failure-report.ts";
import { asObject } from "./json.ts";
import type { LearningJournal } from "./learning-daily-asks.ts";
import { getLearning } from "./learning-daily-events.ts";
import { followUpDailySpecEdits } from "./learning-daily-followups.ts";
import { planDailyEdits } from "./learning-daily-plans.ts";
import { dailyPublications } from "./learning-daily-publication.ts";
import { dayPlans } from "./learning-daily-schedule.ts";
import { settleLearningBatches } from "./learning-daily-settle.ts";
import { LearningUnattributedError } from "./learning-dispatch-create.ts";
import { type Ledger, LedgerConflictError, stopIsCurrent } from "./ledger.ts";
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
  function failed(ref: string, error: unknown) {
    if (error instanceof LearningUnattributedError) return;
    const cause = error instanceof Error ? error.message : String(error);
    const items = failures.get(cause) ?? new Set<string>();
    items.add(ref);
    failures.set(cause, items);
  }
  const plans = dayPlans(records, owner);
  let pending = await settleLearningBatches(journal, plans, issue, failed);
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
        config,
        records,
        day,
        startedAt,
        failed
      );
      await journal.beforeWrite();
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
              source_cursor: sourceCursor,
              source_cursor_at: sourceCursorAt,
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
        failed
      );
    } catch (error) {
      failed(`dispatch://owner-proxy/daily-learning/${day}`, error);
    }
  }
  pending += await followUpDailySpecEdits(
    journal,
    dailyPublications(records, owner, dayPlans(records, owner)),
    failed
  );
  for (const [cause, items] of failures) {
    const key = dispatchCreateKey("learning-daily-failure", owner, day, cause);
    if (records.some((row) => row.type === "report" && row.failure_key === key)) continue;
    if (stopIsCurrent(await ledger.readDays())) {
      await journal.append({
        type: "report",
        failure_type: "learning_daily_failed",
        failure_key: key,
        message: `${cause}\n\n${[...items].join("\n")}`,
      });
      continue;
    }
    await reportUsingLedger(
      config,
      {
        type: "learning_daily_failed",
        key,
        at: new Date().toISOString(),
        kind: "proxy",
        message: `${cause}\n\n${[...items].join("\n")}`,
      },
      session,
      ledger
    );
  }
  return { state: "processed", day, pending, failures: failures.size };
}
