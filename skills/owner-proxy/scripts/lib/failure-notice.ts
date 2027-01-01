import type { ProxyFailure } from "./failure-report.ts";
import { stringField } from "./json.ts";
import type { WakeEntry } from "./wake-state.ts";

const noticeTypes: Partial<Record<string, true>> = {
  unknown_write: true,
  stale_caught: true,
  pre_send_failure: true,
  act_receipt_notice: true,
};

export function isActNotice({ type }: Pick<ProxyFailure, "type">): boolean {
  return Object.hasOwn(noticeTypes, type);
}

function hasOwnerNoticeReceipt(row: WakeEntry): boolean {
  return Boolean(
    row.owner_delivered === true &&
      stringField(row, "owner_receipt") &&
      (row.delivery_route === "comment" ||
        typeof row.delivery_key === "string" ||
        (typeof row.owner_event_id === "number" &&
          Number.isSafeInteger(row.owner_event_id) &&
          row.owner_event_id > 0))
  );
}

export function isLegacyActNoticeReport(row: WakeEntry): boolean {
  return (
    row.type === "report" &&
    isActNotice({ type: stringField(row, "failure_type") }) &&
    row.report_occurrence === undefined &&
    row.delivery_key === undefined
  );
}

export function recordedActNoticeKeys(records: readonly WakeEntry[]): ReadonlySet<string> {
  const keys = new Set<string>();
  for (const row of records) {
    if (row.type !== "report" || !isActNotice({ type: stringField(row, "failure_type") }))
      continue;
    if (
      typeof row.report_occurrence === "string" ||
      row.delivery_file_written === true ||
      hasOwnerNoticeReceipt(row) ||
      stringField(row, "delivery_refusal_code") ||
      row.notice_source !== undefined
    ) {
      const key = stringField(row, "attempted_key") || stringField(row, "failure_key");
      if (key) keys.add(key);
    }
  }
  return keys;
}

export function actNotice(row: WakeEntry): ProxyFailure | undefined {
  const item = stringField(row, "item");
  if (!item) return;
  let type: string;
  switch (row.type) {
    case "unknown":
      type = "unknown_write";
      break;
    case "stale_caught":
      if (
        row.state === "undo_pending" ||
        row.undo_state === "pending" ||
        row.undo_state === "sending"
      )
        return;
      type = "stale_caught";
      break;
    case "confirmed":
      if (row.act_failure !== "act_receipt_notice") return;
      type = "act_receipt_notice";
      break;
    default:
      if (row.act_failure !== "pre_send_failure") return;
      type = "pre_send_failure";
  }
  const reason =
    stringField(row, "reason") || `The write for ${item} has no confirmed source receipt.`;
  const undo = type === "stale_caught" ? stringField(row, "undo_state") : "";
  const undoReason = undo ? stringField(row, "undo_reason") : "";
  const undoOutcome =
    undo === "unavailable"
      ? "No reversal was possible"
      : undo === "not_sent"
        ? "The reversal was not sent"
        : undo;
  return {
    type,
    key: `${type}:${row.id}`,
    message: [reason, undoOutcome, undoReason].filter(Boolean).join(". "),
    at: row.at,
    item,
    kind: row.kind,
    session: stringField(row, "judge_session") || undefined,
  };
}
