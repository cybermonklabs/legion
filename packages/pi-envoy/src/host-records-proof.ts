import { appendFile, readFile } from "node:fs/promises";
import { join } from "node:path";
import { setTimeout as delay } from "node:timers/promises";
import type { HandledIdentity } from "@legion/envoy-client/host/identity";
import type { Binding, RowReference } from "@legion/envoy-client/host/records";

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
  readonly identity?: HandledIdentity;
  readonly row?: RowReference;
  readonly recordIds?: readonly string[];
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

/**
 * Lets a functional proof hold or refuse one step of a real session. Without
 * `LEGION_HOST_RECORDS_PROOF_DIR` it touches no file.
 */
export async function hostRecordsProof(
  operation: HostRecordsProofOperation,
  point: HostRecordsProofPoint
): Promise<ProofUnavailable | undefined> {
  const directory = process.env.LEGION_HOST_RECORDS_PROOF_DIR;
  if (directory === undefined || directory === "") return undefined;
  const { binding, identity, row, recordIds } = point;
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
  };
  await appendFile(join(directory, "events.jsonl"), `${JSON.stringify(event)}\n`, { mode: 0o600 });
  for (;;) {
    let control: { operation?: unknown; action?: unknown; eventId?: unknown };
    try {
      control = JSON.parse(await readFile(join(directory, "control.json"), "utf8"));
    } catch (error) {
      if (error instanceof Error && "code" in error && error.code === "ENOENT") return undefined;
      if (!(error instanceof SyntaxError)) throw error;
      await delay(CONTROL_POLL_MS);
      continue;
    }
    if (
      control.operation !== operation ||
      (control.eventId !== undefined && control.eventId !== identity?.eventId)
    ) {
      return undefined;
    }
    if (control.action === "unavailable") {
      return { kind: "unavailable", reason: `Proof control holds ${operation} unavailable` };
    }
    if (control.action !== "hold") return undefined;
    await delay(CONTROL_POLL_MS);
  }
}
