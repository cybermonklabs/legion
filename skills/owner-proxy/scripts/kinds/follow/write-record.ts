import { asObject } from "../../lib/json.ts";
import type { FollowRecord } from "./records.ts";
import type { FollowActionReceipt, FollowAttribution, FollowWrite } from "./types.ts";

export function readFollowAttribution(value: unknown): FollowAttribution | undefined {
  const row = asObject(value);
  if (
    typeof row?.judge_session === "string" &&
    row.judge_session.trim() &&
    typeof row.token_id === "string" &&
    row.token_id.trim()
  )
    return { judge_session: row.judge_session, token_id: row.token_id };
}

export function readActionReceipt(value: unknown): FollowActionReceipt | undefined {
  const row = asObject(value);
  const attribution = readFollowAttribution(row);
  if (attribution && typeof row?.ref === "string" && row.ref)
    return { ref: row.ref, ...attribution };
}

export function readFollowWrite(record: FollowRecord): FollowWrite | undefined {
  const { action_key: key, action_item: item, action_operation: operation } = record;
  if (
    typeof key === "string" &&
    /^owner-proxy:[0-9a-f]{64}$/.test(key) &&
    typeof item === "string" &&
    item.startsWith("dispatch://") &&
    (operation === "follow_comment" || operation === "follow_comment_delivery")
  )
    return { key, item, operation };
}

export function followWriteFields(write: FollowWrite) {
  return { action_key: write.key, action_item: write.item, action_operation: write.operation };
}
