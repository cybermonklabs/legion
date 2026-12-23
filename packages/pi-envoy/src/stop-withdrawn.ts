import { customData } from "@legion/pi-shared/custom-entry";
import { grownWalk } from "@legion/pi-shared/grown-fold";
import { storedTag } from "@legion/pi-shared/read-once";

export const STOP_WITHDRAWN_ENTRY = "envoy-stop-withdrawn";

export interface StopWithdrawn {
  readonly turnId: string;
  readonly messageIds: readonly string[];
  readonly attempts: readonly number[];
  readonly at: number;
}

export type OtherAttemptHeld = (messageId: string, withdrawn: ReadonlySet<number>) => boolean;

function withdrawnAttempts(data: object, messageIds: readonly string[]): number[] | undefined {
  if (!("attempts" in data) || !Array.isArray(data.attempts)) return undefined;
  const attempts: unknown[] = data.attempts;
  if (attempts.length !== messageIds.length) return undefined;
  const valid: number[] = [];
  for (const attempt of attempts) {
    if (typeof attempt !== "number" || !Number.isSafeInteger(attempt) || attempt < 1) {
      return undefined;
    }
    valid.push(attempt);
  }
  return valid;
}

type WithdrawalEvent =
  | { readonly withdrew: readonly string[]; readonly attempts: readonly number[] | undefined }
  | { readonly took: string };

const withdrawalEvents = grownWalk((entry): WithdrawalEvent | undefined => {
  const data = customData(entry, STOP_WITHDRAWN_ENTRY);
  if (
    typeof data === "object" &&
    data !== null &&
    "messageIds" in data &&
    Array.isArray(data.messageIds) &&
    data.messageIds.every((id) => typeof id === "string")
  ) {
    const messageIds: readonly string[] = data.messageIds;
    return { withdrew: messageIds, attempts: withdrawnAttempts(data, messageIds) };
  }
  if (typeof entry !== "object" || entry === null || !("type" in entry)) return undefined;
  if (entry.type !== "message" || !("message" in entry)) return undefined;
  const message = entry.message;
  if (typeof message !== "object" || message === null) return undefined;
  if (!("role" in message) || message.role !== "user") return undefined;
  const tag = storedTag(message);
  return tag === undefined ? undefined : { took: tag };
});

export function withdrawnMessages(
  entries: readonly unknown[],
  otherAttemptHeld: OtherAttemptHeld = () => false
): ReadonlySet<string> {
  const withdrawn = new Set<string>();
  const unattempted = new Set<string>();
  const attemptsOf = new Map<string, Set<number>>();
  const written = new Set<string>();
  for (const event of withdrawalEvents(entries)) {
    if ("took" in event) {
      withdrawn.delete(event.took);
      unattempted.delete(event.took);
      written.add(event.took);
      continue;
    }
    for (const [index, id] of event.withdrew.entries()) {
      withdrawn.add(id);
      const attempt = event.attempts?.[index];
      if (attempt === undefined) {
        unattempted.add(id);
        continue;
      }
      const named = attemptsOf.get(id) ?? new Set<number>();
      named.add(attempt);
      attemptsOf.set(id, named);
    }
  }
  for (const id of withdrawn) {
    if (unattempted.has(id)) continue;
    if (written.has(id) || otherAttemptHeld(id, attemptsOf.get(id) ?? new Set())) {
      withdrawn.delete(id);
    }
  }
  return withdrawn;
}
