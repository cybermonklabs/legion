import { isDeepStrictEqual } from "node:util";
import { effectiveMode, type ProxyConfig } from "./config.ts";
import "./daily-schedule.ts";
import { authenticated, correctionContext } from "./daily-review-repair-auth.ts";
import {
  type NoticeTarget,
  RepairRefused,
  type ReviewRepairDelivery,
  type ReviewRepairReceipt,
  type ReviewRepairResult,
  replacementOf,
  text,
  time,
} from "./daily-review-repair-contract.ts";
import { dispatchRepair } from "./daily-review-repair-dispatch.ts";
import { githubRepair } from "./daily-review-repair-github.ts";
import { sendRepairNotice } from "./daily-review-repair-notice.ts";
import { newEntry, type ProxyEntry, registerEntryType } from "./entry.ts";
import { asObject } from "./json.ts";
import { stopIsCurrent } from "./judge-work.ts";
import { type Ledger, LedgerConflictError } from "./ledger.ts";

export type {
  ReviewRepairDelivery,
  ReviewRepairReceipt,
  ReviewRepairRequest,
  ReviewRepairResult,
} from "./daily-review-repair-contract.ts";
export { dailyReviewRepairDelivery } from "./daily-review-repair-transport.ts";

const journalType = "review_repair_attempt";
registerEntryType(journalType, () => undefined);

function savedReceipt(value: unknown): ReviewRepairReceipt | undefined {
  const data = asObject(value);
  if (text(data?.id) && text(data.link) && time(data.at))
    return {
      id: data.id,
      link: data.link,
      at: data.at,
      ...(text(data.decision) && { decision: data.decision }),
    };
}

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
    return { state: "pending", reason: "The owner comment has no explicit replacement" };
  const { ctx, kind } = context;
  const blocked = (records: ProxyEntry[]) =>
    stopIsCurrent(records) || effectiveMode(config, records, kind, original.project) === "off";
  const append = (stage: string, fields: Record<string, unknown> = {}, latest?: string) =>
    ledger.append(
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
        session: delivery.session,
        actor: `agent:${delivery.session}`,
        ...fields,
      }),
      latest === undefined ? undefined : { ifLatest: latest }
    );
  const history = (records: ProxyEntry[]) =>
    records.filter((row) => row.type === journalType && row.repair_of === original.id);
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
    const confirmed = savedReceipt(done?.repair);
    const notified = savedReceipt(done?.notice);
    if (confirmed && notified) return { state: "confirmed", repair: confirmed, notice: notified };
    if (!(await authenticated(ctx, records)))
      throw new RepairRefused("The current review comment is not the owner's comment on this act");
    const checkpoint = journal.find((row) => row.stage === "repaired");
    let repair = savedReceipt(checkpoint?.receipt);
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
      const prepared =
        replacement.kind === "question" || replacement.kind === "approval"
          ? await dispatchRepair(ctx, replacement)
          : await githubRepair(ctx, replacement);
      const { operation } = prepared;
      notice = operation.notice;
      let attempt = journal.find((row) => row.stage === "repair");
      if (attempt) {
        repair = prepared.receipt(attempt.session, attempt.id);
      } else if (prepared.current) {
        if (operation.write) {
          const fresh = await ledger.readDays();
          if (blocked(fresh)) throw new RepairRefused("The proxy stopped or the item is off");
          if (history(fresh).length) throw new LedgerConflictError("A repair already started");
          attempt = await append("repair", {}, latestItem(records, original)?.id);
          if (blocked(await ledger.readDays()))
            throw new RepairRefused("The proxy stopped or the item is off");
          await delivery.request(operation.write(attempt.id)).catch(() => undefined);
          repair = await prepared.readBack(attempt.session, attempt.id);
        } else {
          repair = prepared.receipt(delivery.session, "");
        }
      } else {
        throw new RepairRefused("The current source does not match the confirmed act");
      }
      if (!repair)
        return { state: "unknown", reason: "The repair did not read back from its source" };
      records = await ledger.readDays();
      if (!history(records).some((row) => row.stage === "repaired")) {
        await append(
          "repaired",
          { receipt: repair, notice_target: notice },
          latestItem(records, original)?.id
        );
      }
    }
    records = await ledger.readDays();
    if (blocked(records)) throw new RepairRefused("The proxy stopped or the item is off");
    const noticeAttempt = history(records).find((row) => row.stage === "notice");
    const noticeReceipt = await sendRepairNotice(ctx, notice, repair, noticeAttempt, async () => {
      const attempt = await append("notice", {}, latestItem(records, original)?.id);
      if (blocked(await ledger.readDays()))
        throw new RepairRefused("The proxy stopped or the item is off");
      return attempt;
    });
    if (!noticeReceipt)
      return { state: "unknown", reason: "The notice did not read back from its source" };
    await append("done", { repair, notice: noticeReceipt });
    return { state: "confirmed", repair, notice: noticeReceipt };
  } catch (error) {
    const state =
      error instanceof RepairRefused
        ? "refused"
        : error instanceof LedgerConflictError
          ? "pending"
          : "unknown";
    return { state, reason: error instanceof Error ? error.message : String(error) };
  }
}
