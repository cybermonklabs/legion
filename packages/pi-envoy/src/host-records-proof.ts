import { appendFile, readFile } from "node:fs/promises";
import { join } from "node:path";
import { setTimeout as delay } from "node:timers/promises";
import type { HandledIdentity } from "@legion/envoy-client/host/identity";
import type {
  Binding,
  FoundRow,
  HostRecord,
  RowReference,
} from "@legion/envoy-client/host/records";
import type { EntryRecords } from "./host-records";

export type HostRecordsProofOperation =
  | "read"
  | "findRow"
  | "confirmRow"
  | "append"
  | "after-confirmRow"
  | "after-append"
  | "before-hand"
  | "before-spawn";

export interface HostRecordsProofPoint {
  readonly binding: Binding;
  readonly identity?: HandledIdentity | undefined;
  readonly row?: RowReference | undefined;
  readonly recordIds?: readonly string[];
  readonly recordKinds?: readonly string[];
  readonly commandStates?: readonly string[];
  readonly commands?: readonly string[];
}

export interface ProofUnavailable {
  readonly kind: "unavailable";
  readonly reason: string;
}

const CONTROL_POLL_MS = 10;

function provenIdentity(identity: HandledIdentity): Record<string, unknown> {
  const { sessionId, source, eventId, sourceEventId, dedupeKey, person } = identity;
  return {
    sessionId,
    source,
    ...(eventId === undefined ? {} : { eventId }),
    ...(sourceEventId === undefined ? {} : { sourceEventId }),
    ...(dedupeKey === undefined ? {} : { dedupeKey }),
    ...(person === undefined
      ? {}
      : {
          person: {
            resource: person.resource,
            id: person.id,
            target: person.target,
            mode: person.mode,
            attempt: person.attempt,
          },
        }),
  };
}

export async function hostRecordsProof(
  operation: HostRecordsProofOperation,
  point: HostRecordsProofPoint
): Promise<ProofUnavailable | undefined> {
  const directory = process.env.LEGION_HOST_RECORDS_PROOF_DIR;
  if (directory === undefined || directory === "") return undefined;
  const { binding, identity, row, recordIds, recordKinds, commandStates, commands } = point;
  const event = {
    at: Date.now(),
    operation,
    pid: process.pid,
    binding,
    ...(identity === undefined ? {} : { identity: provenIdentity(identity) }),
    ...(row === undefined
      ? {}
      : { row: { binding: row.binding, journal: row.journal, location: row.location } }),
    ...(recordIds === undefined ? {} : { recordIds }),
    ...(recordKinds === undefined ? {} : { recordKinds }),
    ...(commandStates === undefined ? {} : { commandStates }),
    ...(commands === undefined ? {} : { commands }),
  };
  const note = async (phase: string, at = Date.now()): Promise<void> => {
    await appendFile(join(directory, "events.jsonl"), `${JSON.stringify({ ...event, at, phase })}\n`, { mode: 0o600 });
  };
  await note("entered", event.at);
  let held = false;
  for (;;) {
    let control: { operation?: unknown; action?: unknown; eventId?: unknown };
    try {
      control = JSON.parse(await readFile(join(directory, "control.json"), "utf8"));
    } catch (error) {
      if (error instanceof Error && "code" in error && error.code === "ENOENT") {
        if (held) await note("released");
        return undefined;
      }
      if (!(error instanceof SyntaxError)) throw error;
      await delay(CONTROL_POLL_MS);
      continue;
    }
    if (
      control.operation !== operation ||
      (control.eventId !== undefined && control.eventId !== identity?.eventId)
    ) {
      if (held) await note("released");
      return undefined;
    }
    if (control.action === "unavailable") {
      await note("refused");
      return { kind: "unavailable", reason: `Proof control holds ${operation} unavailable` };
    }
    if (control.action !== "hold") {
      if (held) await note("released");
      return undefined;
    }
    if (!held) {
      held = true;
      await note("held");
    }
    await delay(CONTROL_POLL_MS);
  }
}

function identityIn(records: readonly HostRecord[]): HandledIdentity | undefined {
  for (const { payload } of records) if ("identity" in payload) return payload.identity;
  return undefined;
}

export function provenRecords(records: EntryRecords): EntryRecords {
  const { binding, store } = records;
  const foundFor = new WeakMap<RowReference, HandledIdentity>();
  const find = async (
    identity: HandledIdentity,
    search: () => Promise<FoundRow>
  ): Promise<FoundRow> => {
    const refused = await hostRecordsProof("findRow", { binding, identity });
    if (refused !== undefined) return refused;
    const row = await search();
    if (row.kind === "found") foundFor.set(row.value, identity);
    return row;
  };
  const reader = {
    read: async (address: Binding) =>
      (await hostRecordsProof("read", { binding })) ?? store.read(address),
    findRow: (address: Binding, identity: HandledIdentity) =>
      find(identity, () => store.findRow(address, identity)),
    findRepeat: (address: Binding, identity: HandledIdentity, now: number) =>
      find(identity, () => store.findRepeat(address, identity, now)),
  };
  let appending: Promise<unknown> = Promise.resolve();
  const inTurn = async <Answer extends { readonly kind: string }>(
    saved: readonly HostRecord[],
    append: () => Promise<Answer>
  ): Promise<Answer | ProofUnavailable> => {
    const point = {
      binding, recordIds: saved.map(({ id }) => id), identity: identityIn(saved),
      recordKinds: saved.map(({ kind }) => kind),
      commandStates: saved.flatMap(({ kind, payload }) =>
        kind === "command-state" && "state" in payload ? [String(payload.state)] : []),
      commands: saved.flatMap(({ kind, payload }) =>
        kind === "command-state" && "command" in payload ? [String(payload.command)] : []),
    };
    const turn = appending.then(async () => {
      const refused = await hostRecordsProof("append", point);
      return refused ?? { pending: append() };
    });
    appending = turn.catch(() => undefined);
    const begun = await turn;
    if ("kind" in begun) return begun;
    const written = await begun.pending;
    if (written.kind === "unavailable") return written;
    return (await hostRecordsProof("after-append", point)) ?? written;
  };
  if (store.capability !== "confirmed") {
    return {
      ...records,
      store: {
        ...store,
        ...reader,
        append: (address, saved) => inTurn(saved, () => store.append(address, saved)),
        appendIf: (address, saved, may) =>
          inTurn(saved, () => store.appendIf(address, saved, may)),
      },
    };
  }
  return {
    ...records,
    store: {
      ...store,
      ...reader,
      append: (address, saved) => inTurn(saved, () => store.append(address, saved)),
      appendIf: (address, saved, may) =>
        inTurn(saved, () => store.appendIf(address, saved, may)),
      async confirmRow(address, row) {
        const point = { binding, row, identity: foundFor.get(row) };
        const refused = await hostRecordsProof("confirmRow", point);
        if (refused !== undefined) return refused;
        const confirmed = await store.confirmRow(address, row);
        if (confirmed.kind !== "found") return confirmed;
        return (await hostRecordsProof("after-confirmRow", point)) ?? confirmed;
      },
    },
  };
}
