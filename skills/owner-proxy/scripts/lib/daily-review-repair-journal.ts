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
import type { Ledger } from "./ledger.ts";

const journalType = "review_repair_attempt";
const dispatchKeyRetentionMs = 24 * 60 * 60 * 1_000;

export function replayRepairWrite(
  attempt: ProxyEntry,
  write: ReviewRepairRequest,
  session: string
): ReviewRepairRequest | undefined {
  const age = Date.now() - Date.parse(attempt.at);
  if (
    write.source === "dispatch" &&
    write.key === attempt.id &&
    attempt.session === session &&
    age >= 0 &&
    age < dispatchKeyRetentionMs &&
    isDeepStrictEqual(attempt.write_request, write)
  ) {
    return attempt.write_request as ReviewRepairRequest;
  }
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
