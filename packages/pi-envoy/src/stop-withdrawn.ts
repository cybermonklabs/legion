import { customData } from "@legion/pi-shared/custom-entry";
import { grownWalk } from "@legion/pi-shared/grown-fold";
import { storedTag } from "@legion/pi-shared/read-once";

/** A private transcript entry for Dispatch inputs a Stop withdrew: the inputs taken from Oh My
 *  Pi's queue or the plugin's handoff, written once the abort call returns successfully, and the
 *  person's Sends withdrawn while their accept was open, written with their withdrawal record
 *  whatever the abort does. */
export const STOP_WITHDRAWN_ENTRY = "envoy-stop-withdrawn";

export interface StopWithdrawn {
  readonly turnId: string;
  readonly messageIds: readonly string[];
  /** The attempt of each of `messageIds` the Stop withdrew, in the same order. An entry a release
   *  before write receipts wrote has none, and a reader of that release reads `messageIds`
   *  alone. */
  readonly attempts: readonly number[];
  readonly at: number;
}

/** Whether the session holds another attempt of the message `messageId` than the attempts a Stop
 *  withdrew of it (`withdrawn`), by a record of the session's other than a tagged user row: a take
 *  it recorded of the message, which names no attempt but is never recorded for an attempt a Stop
 *  withdrew, or a receipt of an attempt the session wrote, whose outcome Dispatch holds, or that
 *  the plugin holds for the host. */
export type OtherAttemptHeld = (messageId: string, withdrawn: ReadonlySet<number>) => boolean;

/** The attempts `data` names beside `messageIds`, one positive integer per id, or undefined for an
 *  entry that names none, as a release before write receipts wrote it, or names them malformed. */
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

/** What one entry says of a Stop's withdrawals: the messages a Stop withdrew, with the attempt of
 *  each where the entry names them (`withdrawnAttempts`), or the message a typed user turn took
 *  (its tag, read once per process: `storedTag`). */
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

/** The message ids a Stop withdrew that every automatic reference list leaves out.
 *
 *  A Stop's entry (`STOP_WITHDRAWN_ENTRY`) names the attempt of each message it withdrew, and a
 *  Stop never withdraws an attempt the host wrote. So such a message stays listed where another
 *  attempt of it reached the session: the branch holds a tagged user row of the message, before
 *  the entry or after it, or `otherAttemptHeld` says so, from a take the session recorded of the
 *  message or another attempt's receipts. An entry with no attempts, which a plugin before this
 *  one wrote, keeps its message out until a tagged user row of it comes after the entry, as that
 *  release read it.
 *
 *  The branch is the durable source, so this set belongs to one decision, never the process; the
 *  branch's events are walked once as it grows (`grownWalk`). */
export function withdrawnMessages(
  entries: readonly unknown[],
  otherAttemptHeld: OtherAttemptHeld = () => false
): ReadonlySet<string> {
  const withdrawn = new Set<string>();
  /** The withdrawn messages an entry with no attempts named since their last tagged user row. */
  const unattempted = new Set<string>();
  /** The attempts the entries name of each withdrawn message. */
  const attemptsOf = new Map<string, Set<number>>();
  /** The messages a tagged user row of stands anywhere in the branch. */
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
