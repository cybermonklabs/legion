import type { ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";
import { isStrings } from "./json.ts";
import { PersistentJudgeReadFailure } from "./judge-read-failures.ts";
import { holdDailyApprovals } from "./learning-daily-approval-holds.ts";
import { recoverDailyAsk, savedDailyAskId } from "./learning-daily-asks.ts";
import { batchRows, type DailyPlan, dailyBatches } from "./learning-daily-batches.ts";
import type { DailyEdit } from "./learning-daily-documents.ts";
import {
  type DailyFactRead,
  type DailyReadConfig,
  DailyReadFailure,
  dailyReadKey,
} from "./learning-daily-history-read.ts";
import { dailyPublications } from "./learning-daily-publication.ts";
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

export function dayPlans(records: readonly ProxyEntry[], owner: string): DailyPlan[] {
  return records.flatMap((row) =>
    row.type === "learning_day" &&
    row.learning_owner === owner &&
    isLearningDay(row.day) &&
    Array.isArray(row.edits)
      ? [
          {
            day: row.day,
            issue: typeof row.learning_issue === "string" ? row.learning_issue : undefined,
            edits: row.edits as DailyEdit[],
            drafts: Array.isArray(row.draft_edits) ? (row.draft_edits as DailyEdit[]) : [],
            cursor: typeof row.source_cursor === "number" ? row.source_cursor : undefined,
            sourceIds: isStrings(row.source_ids) ? row.source_ids : [],
          },
        ]
      : []
  );
}

export function unfinishedBatch(records: readonly ProxyEntry[], key: string) {
  if (
    records.some(
      (row) => row.type === "verdict" && row.verdict === "cannot_judge" && row.revision === key
    )
  )
    return false;
  const state = records.findLast(
    (row) =>
      row.type === "learning_batch" &&
      row.batch_key === key &&
      (row.state === "closed" || row.state === "refused" || row.state === "answer")
  )?.state;
  return state !== "closed" && state !== "refused";
}

export async function* pendingDailyAsks(
  records: readonly ProxyEntry[],
  owner: string,
  item?: string,
  readConfig?: DailyReadConfig,
  readOverride?: DailyFactRead
): AsyncGenerator<
  | { id: string }
  | { roots: string[]; project: string; key: string; knownId?: string; error: unknown }
> {
  const candidate = item?.toLowerCase();
  for (const plan of dayPlans(records, owner)) {
    for (const batch of dailyBatches(plan, owner, records) ?? []) {
      const { project, slug } = batch.edits[0];
      const roots = batch.issue
        ? [batch.write.ref]
        : [batch.write.ref, `dispatch://${project}/artifact/${slug}`];
      if (candidate && !roots.some((root) => candidate.startsWith(`${root.toLowerCase()}/ask/`)))
        continue;
      const rows = batchRows(records, batch);
      const knownId = savedDailyAskId(rows);
      if (candidate && knownId && reviewAskId(candidate) !== knownId) continue;
      if (!rows.some(({ state }) => state === "asking" || state === "receipt")) continue;
      if (rows.some((row) => learningReviewAskId(row) || row.state === "closed")) continue;
      const terminal = records.findLast(
        (row) =>
          row.type === "verdict" &&
          row.verdict === "cannot_judge" &&
          row.revision === batch.write.key &&
          roots.some((root) => row.item === root || row.item?.startsWith(`${root}/ask/`))
      );
      const refused = rows.findLast(({ state }) => state === "refused");
      if (terminal || refused) {
        const id = knownId ?? reviewAskId(terminal?.item);
        if (id && (terminal || refused?.required_read_failed)) yield { id };
        continue;
      }
      try {
        const ask = await recoverDailyAsk(batch, owner, rows, readConfig, readOverride);
        if (ask) yield { id: ask.id.toLowerCase() };
      } catch (error) {
        yield {
          roots,
          project: batch.issue?.split("-")[0] ?? project,
          key: batch.write.key,
          knownId:
            knownId ?? (error instanceof DailyReadFailure ? reviewAskId(error.item) : undefined),
          error,
        };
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
  for await (const pending of pendingDailyAsks(
    records,
    config.owner.email.toLowerCase(),
    item,
    config
  )) {
    if ("error" in pending) {
      if (pending.error instanceof DailyReadFailure && pending.error.terminal) {
        if (pending.knownId === id) return true;
        continue;
      }
      throw pending.error;
    }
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
  await holdPendingDailyAsks(
    config.owner.email.toLowerCase(),
    ledger,
    await ledger.readDays(),
    state,
    config,
    item
  );
}

export async function holdDailyLearningCards(
  config: ProxyConfig,
  ledger: Ledger,
  state: WakeState
) {
  const records = await ledger.readDays();
  const owner = config.owner.email.toLowerCase();
  await holdPendingDailyAsks(owner, ledger, records, state, config);
  await holdDailyApprovals(
    records,
    () => dailyPublications(records, owner, dayPlans(records, owner)),
    state
  );
}

async function holdPendingDailyAsks(
  owner: string,
  ledger: Ledger,
  records: readonly ProxyEntry[],
  state: WakeState,
  readConfig: DailyReadConfig,
  item?: string
) {
  for await (const pending of pendingDailyAsks(records, owner, item, readConfig)) {
    if (!("error" in pending)) {
      state.ownerHolds.push((kind, ref) => kind === "questions" && reviewAskId(ref) === pending.id);
      continue;
    }
    const { error, knownId } = pending;
    if (knownId)
      state.ownerHolds.push((kind, ref) => kind === "questions" && reviewAskId(ref) === knownId);
    if (error instanceof DailyReadFailure && error.terminal) {
      const key = dailyReadKey(owner, error.item, error.revision, error.read);
      const latest = await ledger.readDays();
      const { cause } = error;
      if (!latest.some((row) => row.type === "verdict" && row.failure_key === key)) {
        await state.append({
          type: "verdict",
          kind: "proxy",
          state: "verdict",
          mode: "shadow",
          item: error.item,
          ...(error.project && { project: error.project }),
          revision: error.revision,
          verdict: "cannot_judge",
          cannot_judge_reason: error.message,
          required_read: error.read,
          failure_key: key,
          ...(cause instanceof PersistentJudgeReadFailure && {
            first_failure_at: cause.firstFailureAt,
            last_failure_at: cause.lastFailureAt,
          }),
        });
      }
      const current = await ledger.readDays();
      if (current.some((row) => row.type === "report" && row.failure_key === key)) continue;
      if (stopIsCurrent(current)) {
        await state.append({
          type: "report",
          kind: "proxy",
          failure_type: "cannot_judge",
          failure_key: key,
          message: error.message,
        });
      } else {
        await state.report({
          type: "cannot_judge",
          kind: "proxy",
          key,
          item: error.item,
          message: error.message,
        });
      }
      continue;
    }
    if (!knownId) {
      state.ownerHolds.push(
        (kind, ref) =>
          kind === "questions" &&
          pending.roots.some((root) => ref.toLowerCase().startsWith(`${root.toLowerCase()}/ask/`))
      );
    }
    if (!(error instanceof DailyReadFailure)) {
      await state.report({
        type: "source_unreadable",
        key: `learning-ask:${pending.key}`,
        item: pending.roots[0],
        message: `Could not verify the daily learning ask: ${String(pending.error)}`,
      });
    }
  }
}
