import type { JsonValue, SourceItem } from "../kinds/registry.ts";
import { utcTime } from "./entry.ts";
import { asObject, isStrings } from "./json.ts";
import { requestMicros } from "./judge-request.ts";
import { checkWakeDeadline } from "./wake-deadline.ts";
import type { SourceRead } from "./wake-source-receipts.ts";
import type { WakeScope } from "./wake-state.ts";

function text(value: unknown): value is string {
  return typeof value === "string" && value.trim().length > 0;
}

export function sourceTime(value: unknown): value is string {
  try {
    utcTime(value, "source time");
    return true;
  } catch {
    return false;
  }
}

export function isJsonValue(value: unknown): value is JsonValue {
  if (value === null || typeof value === "string" || typeof value === "boolean") return true;
  if (typeof value === "number") return Number.isFinite(value);
  if (Array.isArray(value)) return value.every(isJsonValue);
  const fields = asObject(value);
  return fields !== null && Object.values(fields).every(isJsonValue);
}

function sourceItem(
  row: Record<string, unknown>,
  project: string,
  kind: string
): SourceItem | undefined {
  const {
    item,
    revision,
    arrived,
    observed_at,
    source_observed_at,
    observation_source,
    keys,
    ownerWait,
    revision_arrived,
    request_seq,
    last_reply_at,
  } = row;
  if (typeof item !== "string" || !/^(?:dispatch:\/\/|https:\/\/github\.com\/)/i.test(item)) return;
  if (
    revision !== null &&
    typeof revision !== "string" &&
    typeof revision !== "number" &&
    !asObject(revision)
  )
    return;
  try {
    if (!isJsonValue(revision)) return;
  } catch {
    return;
  }
  if (keys !== undefined && !isStrings(keys)) return;
  if (ownerWait !== undefined && typeof ownerWait !== "boolean") return;
  if (
    revision_arrived !== undefined &&
    (typeof revision_arrived !== "string" || requestMicros(revision_arrived) === undefined)
  )
    return;
  if (
    request_seq !== undefined &&
    (kind !== "approvals" ||
      revision_arrived === undefined ||
      typeof request_seq !== "number" ||
      !Number.isSafeInteger(request_seq) ||
      request_seq <= 0)
  )
    return;
  if (
    last_reply_at !== undefined &&
    ((kind !== "approvals" && kind !== "questions") ||
      (last_reply_at !== null &&
        (typeof last_reply_at !== "string" || requestMicros(last_reply_at) === undefined)))
  )
    return;
  const fields = {
    item,
    project,
    revision,
    ...(keys !== undefined && { keys }),
    ...(ownerWait !== undefined && { ownerWait }),
    ...(revision_arrived !== undefined && { revision_arrived }),
    ...(request_seq !== undefined && { request_seq }),
    ...(last_reply_at !== undefined && { last_reply_at }),
    ...(typeof source_observed_at === "string" &&
      sourceTime(source_observed_at) && { source_observed_at }),
  };
  if (sourceTime(arrived)) return { ...fields, arrived };
  if (
    arrived === null &&
    kind !== "questions" &&
    kind !== "approvals" &&
    sourceTime(observed_at) &&
    text(observation_source)
  ) {
    return { ...fields, arrived, observed_at, observation_source };
  }
}

export function scopedSourceItems(scope: WakeScope, rows: readonly unknown[]) {
  const items: SourceItem[] = [];
  let invalid = false;
  for (const raw of rows) {
    checkWakeDeadline();
    const row = asObject(raw);
    const project = row?.project;
    if (!row || !text(project)) {
      invalid = true;
      continue;
    }
    if (scope.mode(project) === "off") continue;
    const item = sourceItem(row, project, scope.kind);
    if (item) items.push(item);
    else invalid = true;
  }
  return { items, invalid };
}

export function scopedRead(
  scope: WakeScope,
  read: SourceRead
): { read: SourceRead; invalid: boolean } {
  if (!read.result.ok) return { read, invalid: false };
  const { items, invalid } = scopedSourceItems(scope, read.result.items);
  const { emptyConfirmed, ...result } = read.result;
  return {
    invalid,
    read: {
      ...read,
      invalidItems: invalid ? true : read.invalidItems,
      result: {
        ...result,
        items,
        count: items.length,
        ...(!result.partial &&
          (emptyConfirmed || (!invalid && items.length === 0 && result.count > 0)) && {
            emptyConfirmed: true as const,
          }),
      },
    },
  };
}
