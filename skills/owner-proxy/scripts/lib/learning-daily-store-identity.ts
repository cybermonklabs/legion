import { asObject } from "./json.ts";
import { isRepairCheckpoint } from "./learning-confirmation.ts";

export const uuid = /^[\da-f]{8}(?:-[\da-f]{4}){3}-[\da-f]{12}$/i;
export const issueKey = /^[A-Z][A-Z0-9]*-\d+$/;

export function answerEventId(value: unknown): number | undefined {
  const id = typeof value === "string" && /^[1-9]\d*$/.test(value) ? Number(value) : value;
  if (typeof id === "number" && Number.isSafeInteger(id) && id > 0) return id;
}

export function namedOwnerActor(value: unknown, owner: string) {
  const actor = asObject(value);
  return actor?.kind === "user" && typeof actor.id === "string" && actor.id.toLowerCase() === owner;
}

export function verifiedOwnerActor(value: unknown, owner: string) {
  const actor = asObject(value);
  return actor?.proven === true && actor.act == null && namedOwnerActor(actor, owner);
}

export function proxyAnswerEvents(
  records: readonly Record<string, unknown>[]
): ReadonlySet<number> {
  const ids = new Set<number>();
  for (const row of records) {
    const kind =
      row.type === "review_repaired" && row.kind === "proxy"
        ? records.find(({ id, type }) => type === "confirmed" && id === row.entry_id)?.kind
        : row.kind;
    if (kind !== "questions" && kind !== "approvals") continue;
    let id: number | undefined;
    if (row.type === "confirmed" && row.source_id_kind === "event") {
      id = answerEventId(row.source_id);
      if (row.source_event_id != null && id !== answerEventId(row.source_event_id)) continue;
    } else if (isRepairCheckpoint(row) || row.type === "review_repaired") {
      const receipt = asObject(row.type === "review_repaired" ? row.repair : row.receipt);
      id = answerEventId(receipt?.source_event_id);
    }
    if (id !== undefined) ids.add(id);
  }
  return ids;
}
