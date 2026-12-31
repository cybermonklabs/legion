import { isDeepStrictEqual } from "node:util";
import type { Kind } from "./config.ts";
import {
  type ReviewRepairReceipt,
  type ReviewRepairRequest,
  text,
  time,
} from "./daily-review-repair-contract.ts";
import { isDispatchEventId } from "./dispatch-answer-receipt.ts";
import { newEntry, type ProxyEntry } from "./entry.ts";
import { asObject } from "./json.ts";
import { type Ledger, LedgerConflictError, sameItem } from "./ledger.ts";
import { appendRunReportOnce, withDailyReportDelivery } from "./run-report-file.ts";

const journalType = "review_repair_attempt";
const dispatchKeyRetentionMs = 24 * 60 * 60 * 1_000;

export function replayRepairWrite(
  attempt: ProxyEntry,
  write: ReviewRepairRequest
): ReviewRepairRequest | undefined {
  const age = Date.now() - Date.parse(attempt.at);
  if (
    write.source === "dispatch" &&
    write.key === attempt.id &&
    text(attempt.session) &&
    age >= 0 &&
    age < dispatchKeyRetentionMs &&
    isDeepStrictEqual(attempt.write_request, write)
  ) {
    return attempt.write_request as ReviewRepairRequest;
  }
}

export function repairWriteCommitted(records: readonly ProxyEntry[], attempt: ProxyEntry) {
  return records.some(
    (row) =>
      row.type === journalType &&
      row.stage === "committed" &&
      row.attempt_id === attempt.id &&
      row.session === attempt.session
  );
}

export function repairWriteRefusal(records: readonly ProxyEntry[], attempt: ProxyEntry) {
  const row = records.find(
    (entry) =>
      entry.type === journalType &&
      entry.stage === "refused" &&
      entry.attempt_id === attempt.id &&
      entry.session === attempt.session
  );
  if (typeof row?.reason === "string") return row.reason;
}

export async function recordRepairOutcome(
  ledger: Ledger,
  attempt: ProxyEntry,
  outcome: { stage: "committed" } | { stage: "refused"; reason: string }
) {
  const { id, at: _at, write_request: _writeRequest, ...fields } = attempt;
  const entry = newEntry({ ...fields, ...outcome, attempt_id: id });
  for (let retry = 0; retry < 5; retry++) {
    const records = await ledger.readDays();
    if (repairWriteCommitted(records, attempt) || repairWriteRefusal(records, attempt)) return;
    const latest = records.findLast((row) => row.type !== "cover_act" && sameItem(row, attempt));
    try {
      await ledger.append(entry, { ifLatest: latest?.id ?? null });
      return;
    } catch (error) {
      if (!(error instanceof LedgerConflictError) || retry === 4) throw error;
    }
  }
}

export async function reportUnattributedRepair(ledger: Ledger, attempt: ProxyEntry) {
  await withDailyReportDelivery(async () => {
    const failureKey = `owner-proxy:dispatch-committed-unattributed:review-repair:${attempt.id}`;
    const previous = (await ledger.readDays()).find(
      (row) => row.type === "report" && row.failure_key === failureKey
    );
    const report =
      previous ??
      (await ledger.append(
        newEntry({
          type: "report",
          kind: "proxy",
          state: "committed_unattributed",
          failure_type: "dispatch_committed_unattributed",
          failure_key: failureKey,
          failure_item: attempt.item,
          write_operation: attempt.stage === "notice" ? "review_repair_notice" : "review_repair",
          session: attempt.session,
          actor: attempt.actor,
        })
      ));
    await appendRunReportOnce({ ...report, failure_key: failureKey });
  });
}

export function savedRepairReceipt(value: unknown): ReviewRepairReceipt | undefined {
  const data = asObject(value);
  if (text(data?.id) && text(data.link) && time(data.at)) {
    return {
      id: data.id,
      link: data.link,
      at: data.at,
      ...(text(data.decision) && { decision: data.decision }),
      ...(isDispatchEventId(data.source_event_id) && { source_event_id: data.source_event_id }),
    };
  }
}

export function reviewRepairJournal(
  ledger: Ledger,
  original: ProxyEntry,
  correction: ProxyEntry,
  kind: Kind,
  session: string
) {
  const journalEntry = (stage: string, fields: Record<string, unknown> = {}) =>
    newEntry({
      type: journalType,
      kind,
      state: "final",
      stage,
      repair_of: original.id,
      correction_id: correction.id,
      item: original.item,
      project: original.project,
      revision: original.revision,
      mode: original.mode,
      arrived: original.arrived,
      session,
      actor: `agent:${session}`,
      ...fields,
    });
  const history = (records: ProxyEntry[]) =>
    records.filter((row) => row.type === journalType && row.repair_of === original.id);
  return {
    journalEntry,
    history,
    append: (stage: string, fields: Record<string, unknown> = {}, latest?: string) =>
      ledger.append(
        journalEntry(stage, fields),
        latest === undefined ? undefined : { ifLatest: latest }
      ),
    sender: (records: ProxyEntry[], id: string) =>
      history(records).find((row) => row.stage === "sending" && row.attempt_id === id),
  };
}
