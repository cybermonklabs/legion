import { type PendingGate, type Run, type WorkflowCursor, workflowCursor } from "./api.ts";
import type { GateProofProgress } from "./gate.ts";
import type { WaitingPages } from "./waiting-pages.ts";

type GateWork = { gate: PendingGate; proof?: GateProofProgress };
export type RunWork = {
  run: Run;
  pending?: {
    gates: GateWork[];
    unreadable?: GateWork[];
    at: string;
    source_observed_at?: string;
    refresh: boolean;
    done: number[];
  };
};

export type RepositoryProgress = WaitingPages & {
  runs: RunWork[];
  completed?: Record<number, string>;
  observed?: string[];
  refreshAfterResume?: true;
};

export function repositoryProgress(): RepositoryProgress {
  return { cursor: workflowCursor(), seen: [], runs: [] };
}

export function resumeRepository(value: unknown): RepositoryProgress | undefined {
  if (!value || typeof value !== "object") return undefined;
  const old = value as {
    cursor?: WorkflowCursor;
    seen?: number[];
    runs?: Run[];
    pending?: { gates: PendingGate[]; at: string; proof?: GateProofProgress };
  };
  if (!old.cursor || !Array.isArray(old.seen) || !Array.isArray(old.runs)) return undefined;
  const pending = old.pending;
  return {
    cursor: old.cursor,
    seen: old.seen,
    runs: old.runs.map((run, index) => ({
      run,
      ...(index === 0 &&
        pending && {
          pending: {
            gates: pending.gates.map((gate, i) => ({
              gate,
              ...(i === 0 && { proof: pending.proof }),
            })),
            at: pending.at,
            refresh: false,
            done: [],
          },
        }),
    })),
  };
}
