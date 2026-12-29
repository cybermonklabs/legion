import { DELIVERY_DUPLICATE_WINDOW_MS } from "../../../packages/contracts/src/dispatch-api-constants.ts";

export interface ConversationRow {
  readonly at: string;
  readonly kind: string;
  readonly role: string;
}

export interface TurnAfter {
  readonly nextRowAt: number | undefined;
  readonly laterAt: number | undefined;
  readonly open: boolean;
  readonly sentInATurn: boolean;
}

const DELIVERIES = ["custom:envoy-message", "custom:async-result", "user:meta"];

const endsATurn = (row: ConversationRow | undefined): boolean =>
  row === undefined || row.kind === "assistant" || row.kind === "error";

export function turnAfter(
  rows: readonly ConversationRow[],
  sentAt: number,
  openCallAt: string | null
): TurnAfter {
  let nextRowAt: number | undefined;
  let laterAt: number | undefined;
  let began: number | undefined;
  let sentInATurn = false;
  let previous: ConversationRow | undefined;
  for (const row of rows) {
    const at = Date.parse(row.at);
    const arrives = row.kind === "user" || DELIVERIES.includes(row.role);
    const begins = arrives && endsATurn(previous);
    if (at > sentAt) {
      if (nextRowAt === undefined) sentInATurn = !begins;
      nextRowAt ??= at;
      if (begins) began ??= at;
    }
    if (!arrives) laterAt ??= began;
    previous = row;
  }
  const calling =
    openCallAt !== null &&
    previous !== undefined &&
    Date.parse(openCallAt) >= Date.parse(previous.at);
  return { nextRowAt, laterAt, open: calling || !endsATurn(previous), sentInATurn };
}

export function notReadAfter(
  turns: readonly TurnAfter[],
  sentAt: readonly string[],
  format: string
): "no_send_time" | "no_later_row" | "in_claude_turn" | "expired" | undefined {
  const last = turns.at(-1);
  const lastSentAt = sentAt.at(-1);
  if (last === undefined || lastSentAt === undefined) return "no_send_time";
  if (last.nextRowAt === undefined) return "no_later_row";
  if (format === "claude" && turns.some((turn) => turn.sentInATurn)) return "in_claude_turn";
  return last.nextRowAt - Date.parse(lastSentAt) > DELIVERY_DUPLICATE_WINDOW_MS
    ? "expired"
    : undefined;
}
