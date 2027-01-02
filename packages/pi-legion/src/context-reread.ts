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

// A request of the session's own loop: not one Oh My Pi builds while it compacts, not a side turn,
// not the handoff document's request, and not a rebuild of an earlier point in the branch.
export function isMainRequest({ messages, branch, compacting }: RereadRequest): boolean {
  if (compacting) return false;
  const last = messages.findLastIndex((message) => !isPerRequestMessage(message));
  const hostMessages =
    last >= 0 && last < messages.length - 1 ? messages.slice(0, last + 1) : messages;
  return (
    sideTurnStart(hostMessages) === undefined &&
    !isHandoffPrompt(hostMessages) &&
    branchPosition(hostMessages, branch).at !== "before"
  );
}

export async function withFreshReread(
  request: RereadRequest,
  read: () => Promise<string | undefined>
): Promise<unknown[] | undefined> {
  if (!isMainRequest(request)) return undefined;
  const text = await read();
  return text === undefined ? undefined : [...request.messages, userTextMessage(text)];
}
