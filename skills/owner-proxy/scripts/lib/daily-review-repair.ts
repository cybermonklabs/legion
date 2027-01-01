import { isDeepStrictEqual } from "node:util";
import { effectiveMode, type ProxyConfig } from "./config.ts";
import { DAILY_REQUEST_KEY_TTL_MS, dailyKeyExpired } from "./daily-publication.ts";
import { authenticated, correctionContext } from "./daily-review-repair-auth.ts";
import {
  type NoticeTarget,
  RepairRefused,
  type ReviewRepairDelivery,
  type ReviewRepairRequest,
  type ReviewRepairResult,
  readRepairSource,
  replacementOf,
  text,
} from "./daily-review-repair-contract.ts";
import { dispatchRepair } from "./daily-review-repair-dispatch.ts";
import { githubRepair } from "./daily-review-repair-github.ts";
import {
  claimRepairReplay,
  recordRepairAbsence,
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

class RepairReadbackExpired extends Error {}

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
  delivery: ReviewRepairDelivery,
  now = new Date()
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
  let startedAt: number | undefined;
  function checkDeadline() {
    if (
      startedAt !== undefined &&
      dailyKeyExpired(startedAt, Math.max(now.getTime(), Date.now()))
    ) {
      const deadline = new Date(startedAt + DAILY_REQUEST_KEY_TTL_MS).toISOString();
      throw new RepairReadbackExpired(`The repair readback deadline was ${deadline}`);
    }
  }
  async function unresolved(reason: string, preflight = false): Promise<ReviewRepairResult> {
    let committedUnattributed: true | undefined;
    try {
      if (readbackAttempt) {
        if (repairWriteCommitted(await ledger.readDays(), readbackAttempt)) {
          committedUnattributed = true;
          await reportUnattributedRepair(ledger, readbackAttempt);
        }
      } else if (preflight) {
        const records = await ledger.readDays();
        if (!history(records).length) {
          await append(
            "preflight_unknown",
            { at: now.toISOString() },
            latestItem(records, original)?.id
          );
        }
      }
    } catch (error) {
      if (error instanceof LedgerConflictError) return { state: "pending", reason: error.message };
      reason += `. Could not record the repair diagnostic: ${error instanceof Error ? error.message : String(error)}`;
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
    const started = journal.find(
      (row) =>
        row.stage === "repair" ||
        row.stage === "repaired" ||
        row.stage === "notice" ||
        row.stage === "preflight_unknown"
    );
    if (started) startedAt = Date.parse(started.at);
    checkDeadline();
    const checkpoint = journal.find((row) => row.stage === "repaired");
    let attempt = journal.find((row) => row.stage === "repair");
    let repair = savedRepairReceipt(checkpoint?.receipt);
    let notice = checkpoint?.notice_target as NoticeTarget | undefined;
    const activeAttempt =
      repair && notice ? journal.find((row) => row.stage === "notice") : attempt;
    readbackAttempt = activeAttempt;
    const canReplay =
      activeAttempt !== undefined && (await claimRepairReplay(ledger, activeAttempt));
    if (!(await authenticated(ctx, records))) {
      const reason = "The current review comment is not the owner's comment on this act";
      if (readbackAttempt) return unresolved(reason);
      throw new RepairRefused(reason);
    }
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
      checkDeadline();
      const prepared = await readRepairSource(
        async () =>
          replacement.kind === "question" || replacement.kind === "approval"
            ? dispatchRepair(ctx, replacement)
            : githubRepair(ctx, replacement),
        attempt !== undefined
      );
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
        if (!repair && canReplay && prepared.current && operation.write) {
          write = replayRepairWrite(attempt, operation.write(attempt.id, attempt.session));
        }
      } else if (prepared.current) {
        if (operation.write) {
          const fresh = await ledger.readDays();
          if (blocked(fresh)) throw new RepairRefused("The proxy stopped or the item is off");
          if (history(fresh).some((row) => row.stage !== "preflight_unknown"))
            throw new LedgerConflictError("A repair already started");
          const pending = journalEntry("repair");
          write = operation.write(pending.id);
          attempt = await ledger.append(
            { ...pending, write_request: write },
            {
              ifLatest: latestItem(records, original)?.id,
              ifRunning: true,
            }
          );
          startedAt ??= Date.parse(attempt.at);
        } else {
          repair = await prepared.receipt(delivery.session, "");
        }
      } else {
        throw new RepairRefused("The current source does not match the confirmed act");
      }
      if (attempt && write) {
        if (blocked(await ledger.readDays()))
          throw new RepairRefused("The proxy stopped or the item is off");
        checkDeadline();
        readbackAttempt = attempt;
        const outcome = await delivery.request(write).catch((error: unknown) => {
          if (error instanceof RepairRefused) throw error;
        });
        const { id, session } = attempt;
        const sent = sender(await ledger.readDays(), id);
        const tokenId = text(sent?.token_id) ? sent.token_id : undefined;
        const readback = await readRepairSource(
          () => prepared.readBack(session, id, tokenId),
          true
        );
        if (readback.state === "confirmed") repair = readback.receipt;
        if (readback.state === "absent" && outcome !== null)
          await recordRepairAbsence(ledger, attempt);
      }
      if (!repair) {
        checkDeadline();
        return unresolved("The repair did not read back from its source");
      }
      readbackAttempt = undefined;
      records = await ledger.readDays();
      if (!history(records).some((row) => row.stage === "repaired")) {
        const sent = attempt && sender(records, attempt.id);
        const repaired = await append(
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
        startedAt ??= Date.parse(repaired.at);
      }
    }
    records = await ledger.readDays();
    if (blocked(records)) throw new RepairRefused("The proxy stopped or the item is off");
    checkDeadline();
    const noticeAttempt = history(records).find((row) => row.stage === "notice");
    readbackAttempt = noticeAttempt;
    const noticeReceipt = await sendRepairNotice(ctx, notice, repair, noticeAttempt, {
      ledger,
      canReplay: canReplay && activeAttempt?.id === noticeAttempt?.id,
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
        checkDeadline();
      },
    });
    if (!noticeReceipt) {
      checkDeadline();
      return unresolved("The notice did not read back from its source");
    }
    readbackAttempt = undefined;
    const finished = await ledger.readDays();
    if (!history(finished).some((row) => row.stage === "done")) {
      await append("done", { repair, notice: noticeReceipt }, latestItem(finished, original)?.id);
    }
    return { state: "confirmed", repair, notice: noticeReceipt };
  } catch (error) {
    const reason = error instanceof Error ? error.message : String(error);
    if (error instanceof LedgerConflictError) return { state: "pending", reason };
    if (error instanceof RepairReadbackExpired) return { state: "expired", reason };
    const result = await unresolved(reason, !(error instanceof RepairRefused));
    if (
      error instanceof RepairRefused &&
      result.state === "unknown" &&
      !result.committedUnattributed
    )
      return { state: "refused", reason: result.reason };
    return result;
  }
}
