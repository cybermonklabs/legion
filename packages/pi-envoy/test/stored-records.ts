import { readFile } from "node:fs/promises";
import type { LedgerState } from "@legion/envoy-client/delivery-ledger";
import {
  type HostRecord,
  type HostRecordKind,
  type HostRecordPayloads,
  hostRecord,
} from "@legion/envoy-client/host/records";
import { savedFollows } from "@legion/envoy-client/host/saved-follows";
import { HOST_RECORD_ENTRY, hostRecordsFromEntry } from "@legion/pi-shared/dispatch-user-turn";
import { completeLines } from "@legion/test-fixtures/transcript-lines";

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

export const storedEntries = async (file: string): Promise<readonly unknown[]> =>
  completeLines(await readFile(file, "utf8")).map((line) => JSON.parse(line));

export const completionsIn = (entries: readonly unknown[]): readonly StoredCompletion[] =>
  payloadsIn(entries, "completion");

export const withdrawnIn = (entries: readonly unknown[]): readonly (string | undefined)[] =>
  completionsIn(entries)
    .filter(({ outcome }) => outcome.kind === "withdrawn")
    .map(({ identity }) => identity.person?.id);

export const attemptsIn = (
  entries: readonly unknown[]
): readonly HostRecordPayloads["acceptance-attempt"][] => payloadsIn(entries, "acceptance-attempt");

export const commandsIn = (
  entries: readonly unknown[]
): readonly HostRecordPayloads["command-state"][] => payloadsIn(entries, "command-state");

export const positionsIn = (
  entries: readonly unknown[]
): readonly Readonly<Record<string, unknown>>[] => payloadsIn(entries, "relay-position");

export const nativeNewsIn = (
  entries: readonly unknown[]
): readonly HostRecordPayloads["native-session"][] => payloadsIn(entries, "native-session");

export const handOversIn = (
  entries: readonly unknown[]
): readonly HostRecordPayloads["hand-over"][] => payloadsIn(entries, "hand-over");

const recordsIn = (entries: readonly unknown[]) =>
  entries.flatMap((entry) => (hostRecordsFromEntry(entry) ?? []) as readonly HostRecord[]);

export const followChangesIn = (entries: readonly unknown[]): readonly unknown[] =>
  payloadsIn(entries, "follow-change");

export const removalsIn = (entries: readonly unknown[]): readonly HostRecordPayloads["removal"][] =>
  payloadsIn(entries, "removal");

const savedFollowsIn = (entries: readonly unknown[]) =>
  savedFollows({ records: recordsIn(entries).map((record) => ({ raw: "", record })) });

export const followsIn = (entries: readonly unknown[]): LedgerState | undefined =>
  savedFollowsIn(entries).state;

export const lastAskIn = (entries: readonly unknown[], topic: string): number | undefined =>
  savedFollowsIn(entries).lastAskAt.get(topic);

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
