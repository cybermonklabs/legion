import { isDeepStrictEqual } from "node:util";
import { effectiveMode, type ProxyConfig } from "./config.ts";
import { authenticated, correctionContext } from "./daily-review-repair-auth.ts";
import {
  type NoticeTarget,
  RepairRefused,
  type ReviewRepairDelivery,
  type ReviewRepairRequest,
  type ReviewRepairResult,
  replacementOf,
  text,
} from "./daily-review-repair-contract.ts";
import { dispatchRepair } from "./daily-review-repair-dispatch.ts";
import { githubRepair } from "./daily-review-repair-github.ts";
import {
  repairWriteCommitted,
  replayRepairWrite,
  reportUnattributedRepair,
  reviewRepairJournal,
  savedRepairReceipt,
} from "./daily-review-repair-journal.ts";
import { sendRepairNotice } from "./daily-review-repair-notice.ts";
import type { ProxyEntry } from "./entry.ts";
import { stopIsCurrent } from "./judge-work.ts";
import { type Ledger, LedgerConflictError } from "./ledger.ts";

export type {
  ReviewRepairDelivery,
  ReviewRepairReceipt,
  ReviewRepairRequest,
  ReviewRepairResult,
} from "./daily-review-repair-contract.ts";
export { dailyReviewRepairDelivery } from "./daily-review-repair-transport.ts";

function latestItem(records: ProxyEntry[], original: ProxyEntry) {
  return records.findLast(
    (row) =>
      row.item === original.item &&
      row.kind === original.kind &&
      isDeepStrictEqual(row.revision, original.revision)
  );
}

export async function repairDailyReviewAct(
  config: ProxyConfig,
  original: ProxyEntry,
  correction: ProxyEntry,
  ledger: Ledger,
  delivery: ReviewRepairDelivery
): Promise<ReviewRepairResult> {
  const context = correctionContext(config, original, correction, delivery);
  if (!context) {
    return {
      state: "refused",
      reason: "The entry is not an owner correction of this confirmed act",
    };
  }
  const replacement = replacementOf(correction);
  if (!replacement)
    return { state: "refused", reason: "The owner comment has no unambiguous replacement" };
  const { ctx, kind } = context;
  const blocked = (records: ProxyEntry[]) =>
    stopIsCurrent(records) || effectiveMode(config, records, kind, original.project) === "off";
  const { journalEntry, append, history, sender } = reviewRepairJournal(
    ledger,
    original,
    correction,
    kind,
    delivery.session
  );
  let readbackAttempt: ProxyEntry | undefined;
  async function unresolved(reason: string): Promise<ReviewRepairResult> {
    let committedUnattributed: true | undefined;
    if (readbackAttempt) {
      try {
        if (repairWriteCommitted(await ledger.readDays(), readbackAttempt)) {
          committedUnattributed = true;
          await reportUnattributedRepair(ledger, readbackAttempt);
        }
      } catch (error) {
        reason += `. Could not record the repair diagnostic: ${error instanceof Error ? error.message : String(error)}`;
      }
    }
    return { state: "unknown", reason, ...(committedUnattributed && { committedUnattributed }) };
  }
  try {
    let records = await ledger.readDays();
    if (blocked(records)) throw new RepairRefused("The proxy is stopped or the item is off");
    if (
      !records.some((row) => isDeepStrictEqual(row, original)) ||
      !records.some((row) => isDeepStrictEqual(row, correction))
    ) {
      throw new RepairRefused("The confirmed act and correction must both match the ledger");
    }
    const journal = history(records);
    if (journal.some((row) => row.correction_id !== correction.id))
      throw new RepairRefused("This act already has a different correction");
    const done = journal.find((row) => row.stage === "done");
    const confirmed = savedRepairReceipt(done?.repair);
    const notified = savedRepairReceipt(done?.notice);
    if (confirmed && notified) return { state: "confirmed", repair: confirmed, notice: notified };
    const refusal = journal.find((row) => row.stage === "refused");
    if (typeof refusal?.reason === "string") return { state: "refused", reason: refusal.reason };
    if (!(await authenticated(ctx, records)))
      throw new RepairRefused("The current review comment is not the owner's comment on this act");
    const checkpoint = journal.find((row) => row.stage === "repaired");
    let repair = savedRepairReceipt(checkpoint?.receipt);
    let notice = checkpoint?.notice_target as NoticeTarget | undefined;
    if (!repair || !notice) {
      const matchKind =
        replacement.kind === "question"
          ? "questions"
          : replacement.kind === "approval"
            ? "approvals"
            : replacement.kind === "pull_request"
              ? "code_owner_reviews"
              : "deployments";
      if (kind !== matchKind)
        throw new RepairRefused("The replacement does not belong to this source kind");
      let attempt = journal.find((row) => row.stage === "repair");
      readbackAttempt = attempt;
      const prepared =
        replacement.kind === "question" || replacement.kind === "approval"
          ? await dispatchRepair(ctx, replacement)
          : await githubRepair(ctx, replacement);
      const { operation } = prepared;
      notice = operation.notice;
      let write: ReviewRepairRequest | undefined;
      if (attempt) {
        const sent = sender(records, attempt.id);
        repair = await prepared.receipt(
          attempt.session,
          attempt.id,
          text(sent?.token_id) ? sent.token_id : undefined
        );
        if (
          !repair &&
          !repairWriteCommitted(records, attempt) &&
          prepared.current &&
          operation.write
        ) {
          write = replayRepairWrite(attempt, operation.write(attempt.id, attempt.session));
        }
      } else if (prepared.current) {
        if (operation.write) {
          const fresh = await ledger.readDays();
          if (blocked(fresh)) throw new RepairRefused("The proxy stopped or the item is off");
          if (history(fresh).length) throw new LedgerConflictError("A repair already started");
          const pending = journalEntry("repair");
          write = operation.write(pending.id);
          attempt = await ledger.append(
            { ...pending, write_request: write },
            {
              ifLatest: latestItem(records, original)?.id,
              ifRunning: true,
            }
          );
        } else {
          repair = await prepared.receipt(delivery.session, "");
        }
      } else {
        throw new RepairRefused("The current source does not match the confirmed act");
      }
      if (attempt && write) {
        if (blocked(await ledger.readDays()))
          throw new RepairRefused("The proxy stopped or the item is off");
        readbackAttempt = attempt;
        await delivery.request(write).catch((error: unknown) => {
          if (error instanceof RepairRefused) throw error;
        });
        const sent = sender(await ledger.readDays(), attempt.id);
        repair = await prepared.readBack(
          attempt.session,
          attempt.id,
          text(sent?.token_id) ? sent.token_id : undefined
        );
      }
      if (!repair) return unresolved("The repair did not read back from its source");
      readbackAttempt = undefined;
      records = await ledger.readDays();
      if (!history(records).some((row) => row.stage === "repaired")) {
        const sent = attempt && sender(records, attempt.id);
        await append(
          "repaired",
          {
            attempt_id: attempt?.id,
            receipt: repair,
            notice_target: notice,
            judge_session: sent?.judge_session,
            token_id: sent?.token_id,
          },
          latestItem(records, original)?.id
        );
      }
    }
    records = await ledger.readDays();
    if (blocked(records)) throw new RepairRefused("The proxy stopped or the item is off");
    const noticeAttempt = history(records).find((row) => row.stage === "notice");
    readbackAttempt = noticeAttempt;
    const noticeReceipt = await sendRepairNotice(ctx, notice, repair, noticeAttempt, {
      committed: noticeAttempt !== undefined && repairWriteCommitted(records, noticeAttempt),
      async claim(request) {
        const pending = journalEntry("notice");
        const claimed = await ledger.append(
          { ...pending, write_request: request(pending) },
          { ifLatest: latestItem(records, original)?.id, ifRunning: true }
        );
        readbackAttempt = claimed;
        return claimed;
      },
      async beforeSend() {
        if (blocked(await ledger.readDays()))
          throw new RepairRefused("The proxy stopped or the item is off");
      },
    });
    if (!noticeReceipt) return unresolved("The notice did not read back from its source");
    readbackAttempt = undefined;
    const finished = await ledger.readDays();
    if (!history(finished).some((row) => row.stage === "done")) {
      await append("done", { repair, notice: noticeReceipt }, latestItem(finished, original)?.id);
    }
    return { state: "confirmed", repair, notice: noticeReceipt };
  } catch (error) {
    const reason = error instanceof Error ? error.message : String(error);
    if (error instanceof LedgerConflictError) return { state: "pending", reason };
    const result = await unresolved(reason);
    if (
      error instanceof RepairRefused &&
      result.state === "unknown" &&
      !result.committedUnattributed
    )
      return { state: "refused", reason: result.reason };
    return result;
  }
}
