import type { WorkItem } from "../kinds/registry.ts";
import type { ProxyConfig } from "./config.ts";
import { dailyWindow, windowForDay } from "./daily-schedule.ts";
import type { ProxyEntry } from "./entry.ts";
import { isStrings } from "./json.ts";
import { recoverDailyAsk } from "./learning-daily-asks.ts";
import { batchRows, dailyBatches } from "./learning-daily-batches.ts";
import type { DailyEdit } from "./learning-daily-documents.ts";
import { learningReviewAskId, reviewAskId } from "./learning-review-ref.ts";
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
      ? [
          {
            day: row.day,
            edits: row.edits as DailyEdit[],
            cursor: typeof row.source_cursor === "number" ? row.source_cursor : undefined,
            sourceIds: isStrings(row.source_ids) ? row.source_ids : [],
          },
        ]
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
  const window = dailyWindow(now, config.review_at);
  const pending = plans.findLast(
    ({ day, edits }) =>
      windowForDay(day, config.review_at).to <= now &&
      dailyBatches(day, edits, owner).some(({ write }) => unfinishedBatch(records, write.key))
  );
  const day = window?.day ?? pending?.day;
  if (!day || (!pending && plans.some((plan) => plan.day === day))) return [];
  return [
    {
      kind: "proxy",
      reason: "learning",
      project: "",
      entry_id: day,
      item: "dispatch://owner-proxy/daily-learning",
      revision: day,
      mode: "shadow",
      arrived: windowForDay(day, config.review_at).to.toISOString(),
      free_at: now.toISOString(),
    },
  ];
}

export async function* pendingDailyAsks(
  records: readonly ProxyEntry[],
  owner: string,
  item?: string
): AsyncGenerator<{ id: string } | { roots: string[]; key: string; error: unknown }> {
  const candidate = item?.toLowerCase();
  for (const { day, edits } of dayPlans(records, owner)) {
    for (const batch of dailyBatches(day, edits, owner)) {
      const { project, slug } = batch.edits[0];
      const roots = [batch.write.ref, `dispatch://${project}/artifact/${slug}`];
      if (candidate && !roots.some((root) => candidate.startsWith(`${root.toLowerCase()}/ask/`)))
        continue;
      const rows = batchRows(records, batch);
      const phase = rows.at(-1)?.state;
      if (phase !== "asking" && phase !== "receipt") continue;
      try {
        const ask = await recoverDailyAsk(batch, owner, rows);
        if (ask) yield { id: ask.id.toLowerCase() };
      } catch (error) {
        yield { roots, key: batch.write.key, error };
      }
    }
  }
}

export async function isOwnLearningAsk(
  config: ProxyConfig,
  records: readonly ProxyEntry[],
  item: string
) {
  const id = reviewAskId(item);
  if (!id) return false;
  if (records.some((row) => learningReviewAskId(row) === id)) return true;
  for await (const pending of pendingDailyAsks(records, config.owner.email.toLowerCase(), item)) {
    if ("error" in pending) throw pending.error;
    if (pending.id === id) return true;
  }
  return false;
}

export async function holdUnreceiptedLearningAsks(
  config: ProxyConfig,
  ledger: Ledger,
  state: WakeState,
  item?: string
) {
  const records = await ledger.readDays();
  for await (const pending of pendingDailyAsks(records, config.owner.email.toLowerCase(), item)) {
    if ("error" in pending) {
      state.ownerHolds.push(
        (kind, ref) =>
          kind === "questions" &&
          pending.roots.some((root) => ref.toLowerCase().startsWith(`${root.toLowerCase()}/ask/`))
      );
      await state.report({
        type: "source_unreadable",
        key: `learning-ask:${pending.key}`,
        item: pending.roots[0],
        message: `Could not verify the daily learning ask: ${String(pending.error)}`,
      });
    } else {
      state.ownerHolds.push((kind, ref) => kind === "questions" && reviewAskId(ref) === pending.id);
    }
  }
}
