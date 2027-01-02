interface SentPost {
  readonly event: Readonly<Record<string, unknown>> & { readonly payload: PostWords };
  readonly delivery: { readonly attempt: number; readonly mode: string };
}
interface PostWords {
  readonly id: string;
  readonly author: unknown;
  readonly body: string;
  readonly created_at: string;
  readonly edited_at?: string | null;
}

export interface LateMessage {
  readonly issueKey?: string | null;
  readonly target?: string;
}

export function asLateMessage(
  payload: string,
  { issueKey = null, target }: LateMessage = {}
): string {
  const { event, delivery } = JSON.parse(payload) as SentPost;
  const { id, author, body, created_at, edited_at = null } = event.payload;
  const message = { id, issue_key: issueKey, author, body, created_at, edited_at, target };
  return JSON.stringify({
    event: { ...event, type: "message.created", issue_key: issueKey, payload: message },
    delivery: { attempt: delivery.attempt, mode: delivery.mode },
  });
}

export function lateCopy(raw: string, message?: LateMessage): string {
  const envelope = JSON.parse(raw);
  return JSON.stringify({ ...envelope, payload: asLateMessage(envelope.payload, message) });
}
