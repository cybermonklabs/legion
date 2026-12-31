import { dispatchCreateKey } from "./commands.ts";
import { loadConfig, type ProxyConfig } from "./config.ts";
import { windowForDay } from "./daily-schedule.ts";
import { newEntry } from "./entry.ts";
import { proxySession, reportUsingLedger } from "./failure-report.ts";
import { asObject } from "./json.ts";
import type { LearningJournal } from "./learning-daily-asks.ts";
import { getLearning } from "./learning-daily-events.ts";
import { planDailyEdits } from "./learning-daily-plans.ts";
import { dayPlans } from "./learning-daily-schedule.ts";
import { settleLearningBatches } from "./learning-daily-settle.ts";
import { LearningUnattributedError } from "./learning-dispatch-create.ts";
import { type Ledger, LedgerConflictError, stopIsCurrent } from "./ledger.ts";
import { checkWakeDeadline } from "./wake-deadline.ts";

export async function runDailyLearning(config: ProxyConfig, ledger: Ledger, day: string) {
  if (config.learning !== "propose") return { state: "off" };
  const records = await ledger.readDays();
  if (stopIsCurrent(records)) return { state: "stopped" };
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
        current.ledger !== config.ledger ||
        stopIsCurrent(await ledger.readDays())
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
        newEntry({ ...fields, kind: "proxy", session, actor: `agent:${session}` }),
        { ifRunning: true }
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
  let pending = await settleLearningBatches(journal, plans, failed);
  if (!plans.some((plan) => plan.day === day)) {
    const window = windowForDay(day, config.review_at);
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
          source_from: window.from.toISOString(),
        });
      }
      const from =
        typeof initial?.source_from === "string" ? new Date(initial.source_from) : window.from;
      const { edits, sourceCursor, sourceIds } = await planDailyEdits(
        config,
        records,
        day,
        from,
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
              edits,
              source_cursor: sourceCursor,
              source_ids: sourceIds,
              arrived: window.to.toISOString(),
              state: "final",
            }),
            { ifRunning: true, ifLatest: null }
          )
        );
      } catch (error) {
        if (!(error instanceof LedgerConflictError)) throw error;
        records.splice(0, records.length, ...(await ledger.readDays()));
      }
      pending += await settleLearningBatches(
        journal,
        dayPlans(records, owner).filter((plan) => plan.day === day),
        failed
      );
    } catch (error) {
      failed(`dispatch://owner-proxy/daily-learning/${day}`, error);
    }
  }
  for (const [cause, items] of failures) {
    const key = dispatchCreateKey("learning-daily-failure", owner, day, cause);
    if (records.some((row) => row.type === "report" && row.failure_key === key)) continue;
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
