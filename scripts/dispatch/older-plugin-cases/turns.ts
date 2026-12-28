export interface ConversationRow {
  readonly at: string;
  readonly kind: string;
  readonly role: string;
}

export interface TurnAfter {
  readonly laterAt: number | undefined;
  readonly open: boolean;
}

const DELIVERIES = ["custom:envoy-message", "custom:async-result", "user:meta"];

const endsATurn = (row: ConversationRow | undefined): boolean =>
  row === undefined || row.kind === "assistant" || row.kind === "error";

export function turnAfter(
  rows: readonly ConversationRow[],
  sentAt: number,
  openCallAt: string | null
): TurnAfter {
  let laterAt: number | undefined;
  let began: number | undefined;
  let previous: ConversationRow | undefined;
  for (const row of rows) {
    const at = Date.parse(row.at);
    if (row.kind === "user" || DELIVERIES.includes(row.role)) {
      if (at > sentAt && endsATurn(previous)) began ??= at;
    } else {
      laterAt ??= began;
    }
    previous = row;
  }
  const calling =
    openCallAt !== null &&
    previous !== undefined &&
    Date.parse(openCallAt) >= Date.parse(previous.at);
  return { laterAt, open: calling || !endsATurn(previous) };
}
