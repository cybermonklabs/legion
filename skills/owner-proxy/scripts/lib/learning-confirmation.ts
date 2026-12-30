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

export function dispatchActTime(row: Record<string, unknown>, recordedAt: string) {
  if (row.type === "review_repaired") {
    const at = asObject(row.repair)?.at;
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
  item: string
): boolean {
  const receipt = asObject(row.repair);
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
