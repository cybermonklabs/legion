import { type ProxyEntry, registerEntryType } from "./entry.ts";
import { asObject } from "./json.ts";

export const noticeIssue = /^[A-Z][A-Z0-9]*-[1-9]\d*$/;
export const personLogin = /^[a-z0-9._%+'-]+@[a-z0-9-]+(?:\.[a-z0-9-]+)+$/;
export const followupID = /^[\da-f]{8}(?:-[\da-f]{4}){3}-[\da-f]{12}$/i;
const writeKey = /^owner-proxy:[\da-f]{64}$/;

export interface NoticeTarget {
  issue: string;
  owner: string;
}

function noticeTarget(value: unknown): value is NoticeTarget {
  const target = asObject(value);
  return (
    typeof target?.issue === "string" &&
    noticeIssue.test(target.issue) &&
    typeof target.owner === "string" &&
    personLogin.test(target.owner)
  );
}

export function readNoticePlan(
  entry: ProxyEntry
): { targets: NoticeTarget[]; complete: boolean } | undefined {
  if (
    entry.type !== "learning_spec_notice_plan" ||
    typeof entry.complete !== "boolean" ||
    !Array.isArray(entry.targets) ||
    !entry.targets.every(noticeTarget) ||
    new Set(entry.targets.map(({ issue }) => issue)).size !== entry.targets.length
  )
    return;
  return { targets: entry.targets, complete: entry.complete };
}

export function savedSpecNoticePlan(records: readonly ProxyEntry[], editKey: string) {
  const row = records.findLast(
    (entry) => entry.type === "learning_spec_notice_plan" && entry.edit_key === editKey
  );
  return row && readNoticePlan(row);
}

registerEntryType("learning_spec_notice_plan", (entry): undefined => {
  if (
    entry.kind !== "proxy" ||
    typeof entry.edit_key !== "string" ||
    !writeKey.test(entry.edit_key) ||
    !readNoticePlan(entry)
  )
    throw new Error(
      "A Spec notice plan needs an edit key, distinct issue owners and a discovery state"
    );
});

export function positiveFollowupNumber(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value > 0;
}

function nativeID(value: unknown): value is string {
  return typeof value === "string" && followupID.test(value);
}

registerEntryType("learning_spec_followup", (entry): undefined => {
  if (
    entry.kind !== "proxy" ||
    typeof entry.followup_key !== "string" ||
    !writeKey.test(entry.followup_key)
  )
    throw new Error("A Spec follow-up needs a durable write key");
  switch (entry.state) {
    case "sending":
      if (
        typeof entry.message === "string" &&
        entry.message.trim() &&
        (entry.after_seq === 0 || positiveFollowupNumber(entry.after_seq))
      )
        return;
      break;
    case "receipt":
      if (
        (entry.receipt_id === null || nativeID(entry.receipt_id)) &&
        (entry.opened_event_id === null || positiveFollowupNumber(entry.opened_event_id))
      )
        return;
      break;
    case "delivered":
      if (nativeID(entry.receipt_id) && positiveFollowupNumber(entry.event_id)) return;
      break;
    case "already_approved":
      return;
    case "refused":
      if (typeof entry.code === "string" && entry.code.trim()) return;
      break;
  }
  throw new Error("A Spec follow-up needs valid fields for its delivery state");
});
