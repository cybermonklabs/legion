import type { WorkItem } from "../kinds/registry.ts";
import type { ProxyConfig } from "./config.ts";
import { completedDailyReviews } from "./daily-schedule.ts";
import type { ProxyEntry } from "./entry.ts";
import { recoverDailyAsk } from "./learning-daily-asks.ts";
import { batchRows, dailyBatches } from "./learning-daily-batches.ts";
import type { DailyEdit } from "./learning-daily-documents.ts";
import { reviewAskId } from "./learning-review-ref.ts";
import { type Ledger, stopIsCurrent } from "./ledger.ts";
import type { WakeState } from "./wake-state.ts";

const dayId = /^\d{4}-\d\d-\d\d$/;

export function isLearningDay(value: unknown): value is string {
  return (
    typeof value === "string" &&
    dayId.test(value) &&
    Number.isFinite(Date.parse(value)) &&
    new Date(value).toISOString().slice(0, 10) === value
  );
}

export function dayPlans(records: readonly ProxyEntry[], owner: string) {
  return records.flatMap((row) =>
    row.type === "learning_day" &&
    row.learning_owner === owner &&
    isLearningDay(row.day) &&
    Array.isArray(row.edits)
      ? [{ day: row.day, edits: row.edits as DailyEdit[] }]
      : []
  );
}

export function unfinishedBatch(records: readonly ProxyEntry[], key: string) {
  return !records.some(
    (row) =>
      row.type === "learning_batch" &&
      row.batch_key === key &&
      ["closed", "refused"].includes(row.state ?? "")
  );
}

export function dailyLearningWork(
  config: ProxyConfig,
  records: readonly ProxyEntry[],
  now: Date
): WorkItem[] {
  if (config.learning !== "propose" || stopIsCurrent(records)) return [];
  const owner = config.owner.email.toLowerCase();
  const plans = dayPlans(records, owner);
  const complete = [...completedDailyReviews(records).entries()].filter(
    ([day]) => isLearningDay(day) && day <= now.toISOString().slice(0, 10)
  );
  const queued =
    complete.findLast(([day]) => !plans.some((plan) => day === plan.day)) ??
    complete.findLast(([day]) =>
      plans.some(
        (plan) =>
          day === plan.day &&
          dailyBatches(day, plan.edits, owner).some(({ write }) =>
            unfinishedBatch(records, write.key)
          )
      )
    );
  if (!queued) return [];
  const [day, review] = queued;
  return [
    {
      kind: "proxy",
      reason: "learning",
      project: "",
      entry_id: day,
      item: "dispatch://owner-proxy/daily-learning",
      revision: day,
      mode: "shadow",
      arrived: review.at,
      free_at: now.toISOString(),
    },
  ];
}

export async function holdUnreceiptedLearningAsks(
  config: ProxyConfig,
  ledger: Ledger,
  state: WakeState,
  item?: string
) {
  const records = await ledger.readDays();
  const owner = config.owner.email.toLowerCase();
  for (const { day, edits } of dayPlans(records, owner)) {
    for (const batch of dailyBatches(day, edits, owner)) {
      const { project, slug } = batch.edits[0];
      if (item && !item.startsWith(`dispatch://${project}/artifact/`)) continue;
      const rows = batchRows(records, batch);
      const phase = rows.at(-1)?.state;
      if (phase !== "asking" && phase !== "receipt") continue;
      try {
        const ask = await recoverDailyAsk(batch, owner, rows);
        if (ask)
          state.ownerHolds.push((kind, ref) => kind === "questions" && reviewAskId(ref) === ask.id);
      } catch (error) {
        state.ownerHolds.push(
          (kind, ref) =>
            kind === "questions" &&
            (ref.startsWith(`${batch.write.ref}/ask/`) ||
              ref.startsWith(`dispatch://${project}/artifact/${slug}/ask/`))
        );
        await state.report({
          type: "source_unreadable",
          key: `learning-ask:${batch.write.key}`,
          item: batch.write.ref,
          message: `Could not verify the daily learning ask: ${String(error)}`,
        });
      }
    }
  }
}
