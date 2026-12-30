import { isDeepStrictEqual } from "node:util";
import { asObject } from "./json.ts";
import { reviewAskId } from "./learning-review-ref.ts";

function eventNumber(row: Record<string, unknown>) {
  const id = row.source_event_id;
  if (
    typeof id === "number" &&
    Number.isSafeInteger(id) &&
    id > 0 &&
    row.source_id_kind === "event" &&
    row.source_id === String(id)
  ) {
    return id;
  }
}

function isRepairCheckpoint(row: Record<string, unknown>) {
  return row.type === "review_repair_attempt" && row.stage === "repaired" && row.state === "final";
}

export function sourceConfirmedDispatchRepair(
  checkpoint: Record<string, unknown>,
  original: Record<string, unknown>,
  attempt: Record<string, unknown> | undefined
): boolean {
  if (
    !isRepairCheckpoint(checkpoint) ||
    attempt?.type !== "review_repair_attempt" ||
    attempt.stage !== "repair"
  )
    return false;
  const ask = reviewAskId(original.item);
  if (!ask || (original.kind !== "questions" && original.kind !== "approvals")) return false;
  const path =
    original.kind === "questions"
      ? `/api/v1/asks/${ask}/answer`
      : `/api/v2/asks/${ask}/approval-review-corrections`;
  const request = asObject(attempt.write_request);
  const receipt = asObject(checkpoint.receipt);
  const event = receipt?.source_event_id;
  return (
    [checkpoint, attempt].every(
      (row) =>
        row.repair_of === original.id &&
        row.item === original.item &&
        row.kind === original.kind &&
        row.project === original.project &&
        isDeepStrictEqual(row.revision, original.revision)
    ) &&
    typeof checkpoint.correction_id === "string" &&
    attempt.correction_id === checkpoint.correction_id &&
    attempt.session === checkpoint.judge_session &&
    typeof checkpoint.token_id === "string" &&
    !!checkpoint.token_id &&
    request?.source === "dispatch" &&
    request.authority === "owner" &&
    request.path === path &&
    typeof receipt?.link === "string" &&
    !!receipt.link.trim() &&
    typeof event === "number" &&
    Number.isSafeInteger(event) &&
    event > 0
  );
}

export function isCompletedRepairAlias(
  completion: Record<string, unknown>,
  checkpoint: Record<string, unknown>
): boolean {
  const legacy = asObject(completion.repair);
  const receipt = asObject(checkpoint.receipt);
  return (
    completion.type === "review_repaired" &&
    completion.entry_id === checkpoint.repair_of &&
    completion.correction_id === checkpoint.correction_id &&
    Boolean(
      legacy &&
        receipt &&
        ["id", "at", "link", "source_event_id"].every((field) => legacy[field] === receipt[field])
    )
  );
}

function repairedReceipt(row: Record<string, unknown>) {
  return asObject(isRepairCheckpoint(row) ? row.receipt : row.repair);
}

export function dispatchActTime(row: Record<string, unknown>, recordedAt: string) {
  if (row.type === "review_repaired" || isRepairCheckpoint(row)) {
    const at = repairedReceipt(row)?.at;
    return typeof at === "string" ? Date.parse(at) : NaN;
  }
  if (
    row.type === "confirmed" &&
    eventNumber(row) !== undefined &&
    typeof row.acted_at === "string"
  ) {
    return Date.parse(row.acted_at);
  }
  return Date.parse(recordedAt);
}

export function matchesRepairedDispatchAnswer(
  row: Record<string, unknown>,
  previous: Record<string, unknown>,
  correctionEvent: number,
  item: string,
  owner: string
): boolean {
  const receipt = repairedReceipt(row);
  if (
    typeof receipt?.id !== "string" ||
    !receipt.id ||
    typeof receipt.at !== "string" ||
    typeof previous.at !== "string" ||
    Date.parse(receipt.at) !== Date.parse(previous.at)
  )
    return false;
  const ask = reviewAskId(item);
  const previousId =
    typeof previous.id === "string" && previous.id.trim() ? previous.id : undefined;
  if (receipt.id !== (previousId ?? (ask ? `${ask}:${previous.at}` : undefined))) return false;
  const event = receipt.source_event_id;
  if (isRepairCheckpoint(row)) {
    const act = asObject(previous.act);
    if (
      previous.at !== receipt.at ||
      (previous.source_event_id !== undefined && previous.source_event_id !== event) ||
      typeof previous.user !== "string" ||
      previous.user.toLowerCase() !== owner.toLowerCase() ||
      act?.session !== row.judge_session ||
      act?.token_id !== row.token_id
    )
      return false;
  }
  return (
    event === undefined ||
    (typeof event === "number" &&
      Number.isSafeInteger(event) &&
      event > 0 &&
      event < correctionEvent)
  );
}

export function matchesConfirmedDispatchAnswer(
  confirmed: Record<string, unknown>,
  previous: Record<string, unknown>,
  correctionEvent: number
): boolean {
  const native = asObject(asObject(confirmed.read_back)?.answer);
  const priorAct = asObject(previous.act);
  if (native) {
    const originalAct = asObject(native.act);
    const sourceEvent = eventNumber(confirmed);
    if (
      sourceEvent === undefined ||
      sourceEvent >= correctionEvent ||
      typeof confirmed.judge_session !== "string" ||
      typeof confirmed.token_id !== "string" ||
      !confirmed.token_id ||
      !confirmed.judge_session ||
      originalAct?.session !== confirmed.judge_session ||
      originalAct.token_id !== confirmed.token_id ||
      priorAct?.session !== confirmed.judge_session ||
      priorAct.token_id !== confirmed.token_id ||
      native.at !== confirmed.acted_at ||
      previous.at !== native.at ||
      previous.user !== native.user
    )
      return false;
    if (native.id && previous.id) return native.id === previous.id;
    return previous.text === native.text && isDeepStrictEqual(previous.selected, native.selected);
  }
  const legacy = asObject(asObject(confirmed.receipt)?.answer) ?? asObject(confirmed.answer);
  if (typeof legacy?.id === "string" && typeof previous.id === "string") {
    return legacy.id === previous.id;
  }
  return (
    typeof confirmed.judge_session === "string" &&
    confirmed.judge_session.length > 0 &&
    priorAct?.session_proven === true &&
    priorAct.session === confirmed.judge_session
  );
}
