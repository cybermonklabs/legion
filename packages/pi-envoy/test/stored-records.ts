import type { LedgerState } from "@legion/envoy-client/delivery-ledger";
import type { HostRecordKind, HostRecordPayloads } from "@legion/envoy-client/host/records";
import { HOST_RECORD_ENTRY, hostRecordsFromEntry } from "@legion/pi-shared/dispatch-user-turn";
import { hostRecord } from "../src/host-records";

interface StoredRecord {
  readonly kind: string;
  readonly payload: Readonly<Record<string, unknown>>;
}

interface StoredCompletion {
  readonly identity: {
    readonly dedupeKey?: string;
    readonly eventId?: string;
    readonly person?: { readonly attempt: number; readonly id: string };
  };
  readonly outcome: { readonly kind: string; readonly shown: boolean | "unknown" };
}

function payloadsIn<Payload>(entries: readonly unknown[], kind: string): readonly Payload[] {
  return entries
    .flatMap((entry) => (hostRecordsFromEntry(entry) ?? []) as readonly StoredRecord[])
    .filter((record) => record.kind === kind)
    .map(({ payload }) => payload as Payload);
}

/** What the session's records say became of each message, oldest first. */
export const completionsIn = (entries: readonly unknown[]): readonly StoredCompletion[] =>
  payloadsIn(entries, "completion");

/** The Dispatch messages that the session's records say a Stop withdrew, oldest first. */
export const withdrawnIn = (entries: readonly unknown[]): readonly (string | undefined)[] =>
  completionsIn(entries)
    .filter(({ outcome }) => outcome.kind === "withdrawn")
    .map(({ identity }) => identity.person?.id);

export const attemptsIn = (entries: readonly unknown[]): readonly unknown[] =>
  payloadsIn(entries, "acceptance-attempt");

export const positionsIn = (
  entries: readonly unknown[]
): readonly Readonly<Record<string, unknown>>[] => payloadsIn(entries, "relay-position");

interface StoredFollows {
  readonly topics: readonly string[];
  readonly unfollowed?: readonly string[];
  readonly unreleasedShortKeys?: readonly string[];
}

export const followChangesIn = (entries: readonly unknown[]): readonly StoredFollows[] =>
  payloadsIn(entries, "follow-change");

/** The follows the session saved last, without the lists that hold nothing. */
export function followsIn(entries: readonly unknown[]): LedgerState | undefined {
  const newest = followChangesIn(entries).at(-1);
  if (newest === undefined) return undefined;
  const { topics, unfollowed = [], unreleasedShortKeys = [] } = newest;
  return {
    topics: [...topics],
    ...(unfollowed.length === 0 ? {} : { unfollowed: [...unfollowed] }),
    ...(unreleasedShortKeys.length === 0 ? {} : { unreleasedShortKeys: [...unreleasedShortKeys] }),
  };
}

/** One entry of host records, as a session whose host names no journal writes it. */
export function recordEntry<Kind extends HostRecordKind>(
  session: string,
  kind: Kind,
  payload: HostRecordPayloads[Kind]
) {
  const binding = { sessionId: session, journalId: session };
  return {
    type: "custom" as const,
    customType: HOST_RECORD_ENTRY,
    data: { records: [hostRecord(binding, kind, payload, Date.now())] },
  };
}
