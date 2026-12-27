/** One row of a session's conversation, without its text. */
export interface ConversationRow {
  readonly at: string;
  readonly kind: string;
  readonly role: string;
}

/** What a session did after a frame was sent to it. */
export interface TurnAfter {
  /** When the first turn that began after the frame began. */
  readonly laterAt: number | undefined;
  /** Whether the transcript ends inside a turn. */
  readonly open: boolean;
}

const DELIVERIES = ["custom:envoy-message", "custom:async-result", "user:meta"];

const endsATurn = (row: ConversationRow | undefined): boolean =>
  row === undefined || row.kind === "assistant" || row.kind === "error";

/**
 * Reads a conversation in its order. A turn begins at a prompt or a delivery that follows the
 * agent's last words, and counts once the agent does something in it. One that follows a tool
 * result came during a turn. `openCallAt` is the start of the last tool call that has no end.
 */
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
