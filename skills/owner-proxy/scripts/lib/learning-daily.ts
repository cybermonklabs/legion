import { dispatchCreateKey } from "./commands.ts";
import { loadConfig, type ProxyConfig } from "./config.ts";
import { completedDailyReviews, windowForDay } from "./daily-schedule.ts";
import { newEntry } from "./entry.ts";
import { proxySession, reportUsingLedger } from "./failure-report.ts";
import { asObject } from "./json.ts";
import { dailySelection } from "./learning-daily-answer.ts";
import { applyDailyEdit } from "./learning-daily-apply.ts";
import { ensureDailyAsk, type LearningJournal } from "./learning-daily-asks.ts";
import { batchRows, dailyBatches } from "./learning-daily-batches.ts";
import { planDailyEdits } from "./learning-daily-plans.ts";
import { dayPlans, unfinishedBatch } from "./learning-daily-schedule.ts";
import { getLearning } from "./learning-daily-sources.ts";
import { LearningUnattributedError, LearningWriteRefused } from "./learning-dispatch-create.ts";
import { type Ledger, LedgerConflictError, stopIsCurrent } from "./ledger.ts";
import { checkWakeDeadline } from "./wake-deadline.ts";

export async function runDailyLearning(config: ProxyConfig, ledger: Ledger, day: string) {
  if (config.learning !== "propose") return { state: "off" };
  const records = await ledger.readDays();
  if (stopIsCurrent(records)) return { state: "stopped" };
  const review = completedDailyReviews(records).get(day);
  if (!review) return { state: "waiting_for_review", day };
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
  let plans = dayPlans(records, owner);
  if (!plans.some((plan) => plan.day === day)) {
    const window = windowForDay(day, config.review_at);
    const to =
      typeof review.to === "string" && Number.isFinite(Date.parse(review.to))
        ? new Date(review.to)
        : window.to;
    const from = new Date(+to - 86_400_000);
    try {
      const edits = await planDailyEdits(config, records, day, from, to, failed);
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
              arrived: to.toISOString(),
              state: "final",
            }),
            { ifRunning: true, ifLatest: null }
          )
        );
      } catch (error) {
        if (!(error instanceof LedgerConflictError)) throw error;
        records.splice(0, records.length, ...(await ledger.readDays()));
      }
      plans = dayPlans(records, owner);
    } catch (error) {
      failed(`dispatch://owner-proxy/daily-learning/${day}`, error);
    }
  }
  let pending = 0;
  for (const plan of plans) {
    for (const batch of dailyBatches(plan.day, plan.edits, owner)) {
      const { write } = batch;
      if (!unfinishedBatch(records, write.key)) continue;
      try {
        const rows = batchRows(records, batch);
        const opened =
          rows.findLast(({ state }) => state === "open") ?? (await ensureDailyAsk(journal, batch));
        if (!opened) {
          pending++;
          continue;
        }
        const selected = await dailySelection(journal, batch, opened);
        if (!selected) {
          pending++;
          continue;
        }
        const savedAnswer = asObject(rows.findLast(({ state }) => state === "answer")?.answer);
        if (!savedAnswer || savedAnswer.answer_event_id !== selected.answer_event_id) {
          await journal.append({
            type: "learning_batch",
            batch_key: write.key,
            state: "answer",
            answer: selected,
          });
        }
        let unsettled = false;
        for (const [index, edit] of batch.edits.entries()) {
          if (!selected.selected.includes(batch.options[index].label)) continue;
          try {
            const applied = await applyDailyEdit(journal, write.key, edit, index);
            if (applied === undefined) unsettled = true;
            if (applied === false)
              failed(
                `dispatch://${edit.project}/artifact/${edit.artifact}`,
                "The approved spec edit is stale or refused. The document was left as it is."
              );
          } catch (error) {
            unsettled = true;
            failed(`dispatch://${edit.project}/artifact/${edit.artifact}`, error);
          }
        }
        if (unsettled) pending++;
        else
          await journal.append({ type: "learning_batch", batch_key: write.key, state: "closed" });
      } catch (error) {
        if (error instanceof LearningWriteRefused) {
          await journal.append({
            type: "learning_batch",
            batch_key: write.key,
            state: "refused",
            code: error.code,
          });
        } else pending++;
        failed(write.ref, error);
      }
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
