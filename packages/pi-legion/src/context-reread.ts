import {
  branchPosition,
  isHandoffPrompt,
  isPerRequestMessage,
  sideTurnStart,
  userTextMessage,
} from "@legion/pi-shared/context-request";

export interface RereadRequest {
  readonly messages: readonly unknown[];
  readonly branch: readonly unknown[];
  readonly compacting: boolean;
}

export async function withFreshReread(
  { messages, branch, compacting }: RereadRequest,
  read: () => Promise<string | undefined>
): Promise<unknown[] | undefined> {
  if (compacting) return undefined;
  const last = messages.findLastIndex((message) => !isPerRequestMessage(message));
  const hostMessages =
    last >= 0 && last < messages.length - 1 ? messages.slice(0, last + 1) : messages;
  if (
    sideTurnStart(hostMessages) !== undefined ||
    isHandoffPrompt(hostMessages) ||
    branchPosition(hostMessages, branch).at === "before"
  ) {
    return undefined;
  }
  const text = await read();
  return text === undefined ? undefined : [...messages, userTextMessage(text)];
}
