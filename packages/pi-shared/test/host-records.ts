import type { HandledIdentity } from "@legion/envoy-client/host/identity";
import {
  type Binding,
  type DispatchAnswer,
  type DurableEffect,
  decodeHostRecord,
  type HostRecord,
  type HostRecordKind,
  type HostRecordPayloads,
  type RowReference,
} from "@legion/envoy-client/host/records";

export const BINDING: Binding = { sessionId: "reader-session", journalId: "reader-journal" };
export const AT = 1_700_000_000_000;

export function person(id: string, binding = BINDING): HandledIdentity {
  return {
    sessionId: binding.sessionId,
    source: "dispatch",
    eventId: `event-${id}`,
    person: {
      resource: "message",
      id,
      target: `session:${binding.sessionId}`,
      mode: "steer",
      attempt: 1,
    },
  };
}

export function record<Kind extends HostRecordKind>(
  id: string,
  kind: Kind,
  payload: HostRecordPayloads[Kind],
  binding = BINDING
): HostRecord<Kind> {
  const made = { format: 1, required: true, ...binding, id, recordedAt: AT, kind, payload };
  const read = decodeHostRecord(made);
  if (read.kind !== "found") throw new Error(`the host record ${id} does not decode`);
  return made as HostRecord<Kind>;
}

export function row(id: string, binding = BINDING): RowReference {
  return {
    binding,
    journal: { journalId: binding.journalId, incarnation: binding.journalId },
    location: { kind: "entry", entryId: id, ordinal: 1 },
  };
}

export function effect(id: string, binding = BINDING): DurableEffect {
  const reference = row(id, binding);
  return {
    kind: "conversation",
    row: reference,
    receipt: {
      binding,
      journal: reference.journal,
      frontier: { kind: "entry", entryId: id, ordinal: 1 },
      fence: { kind: "local" },
    },
    confirmedAt: AT,
  };
}

export function answer(id: string): DispatchAnswer {
  return {
    kind: "dispatch-answer",
    resource: "message",
    id,
    attempt: 1,
    target: `session:${BINDING.sessionId}`,
    mode: "steer",
    confirmedAt: AT,
  };
}

export function saved(records: readonly HostRecord[]) {
  return { type: "custom", customType: "envoy-host-record", data: { records } };
}

export function shown(id: string, binding = BINDING): HostRecord<"completion"> {
  return record(
    `shown-${id}`,
    "completion",
    {
      identity: person(id, binding),
      confirmation: "confirmed",
      outcome: { kind: "conversation", shown: true, effect: effect(id, binding) },
    },
    binding
  );
}
