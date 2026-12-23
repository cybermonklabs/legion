import { messageKey } from "@legion/pi-shared/context-request";

export const MESSAGE_TAKEN_ENTRY = "envoy-dispatch-message-taken";

export interface MessageTaken {
  readonly session_id: string;
  readonly message_id: string;
  readonly message_key?: string;
}

export function messageTaken(session: string, messageId: string, message?: unknown): MessageTaken {
  return {
    session_id: session,
    message_id: messageId,
    ...(message === undefined ? {} : { message_key: messageKey(message) }),
  };
}
