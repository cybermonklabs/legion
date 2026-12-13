import { randomUUID } from "node:crypto";

interface WaitSpan {
  readonly toolCallId: string;
  readonly from: number;
  to: number | undefined;
  readonly steps: { readonly from: number; to: number | undefined }[];
}

const waits: WaitSpan[] = [];
const COMPLETED_RETENTION = 32;

export interface DaemonWaitRecord {
  readonly paused: (at: number) => void;
  readonly resumed: (at: number) => void;
  readonly ended: (at: number) => void;
}

/** A wait belongs to the actual host tool call, never to an operation name shared by calls. */
export function daemonWaitBegan(toolCallId: string, from: number): DaemonWaitRecord {
  const wait: WaitSpan = { toolCallId, from, to: undefined, steps: [] };
  waits.push(wait);
  return {
    paused: (at) => {
      if (wait.to !== undefined) return;
      const last = wait.steps.at(-1);
      if (last !== undefined && last.to === undefined) return;
      wait.steps.push({ from: Math.max(at, last?.to ?? from), to: undefined });
    },
    resumed: (at) => {
      if (wait.to !== undefined) return;
      const last = wait.steps.at(-1);
      if (last !== undefined && last.to === undefined) last.to = Math.max(at, last.from);
    },
    ended: (at) => {
      if (wait.to !== undefined) return;
      wait.to = Math.max(at, from);
      let completed = 0;
      for (let index = waits.length - 1; index >= 0; index--) {
        if (waits[index]?.to !== undefined && ++completed > COMPLETED_RETENTION) {
          waits.splice(index, 1);
        }
      }
    },
  };
}

/** The union, not the sum: overlapping retry loops can block one tool call only once. */
export function daemonWaitMs(toolCallId: string, from: number, to: number): number {
  if (to <= from) return 0;
  const spans: { from: number; to: number }[] = [];
  for (const wait of waits) {
    if (wait.toolCallId !== toolCallId) continue;
    const end = Math.min(wait.to ?? to, to);
    let start = Math.max(wait.from, from);
    for (const step of wait.steps) {
      const until = Math.min(step.from, end);
      if (until > start) spans.push({ from: start, to: until });
      start = Math.max(start, step.to ?? end);
    }
    if (end > start) spans.push({ from: start, to: end });
  }
  spans.sort((left, right) => left.from - right.from);
  let total = 0;
  let through = from;
  for (const span of spans) {
    total += Math.max(0, span.to - Math.max(span.from, through));
    through = Math.max(through, span.to);
  }
  return total;
}

export interface DaemonWaitIdentity {
  readonly claimToken: string;
  readonly sessionId: string;
  readonly generation: number;
}

export type DaemonWaitOutcome = "success" | "refused" | "failed" | "expired" | "cancelled";

export type DaemonWaitEnd = (at: number, elapsed: number, outcome: DaemonWaitOutcome) => void;

const producerId = randomUUID();
let waitSequence = 0;

/** Identity is copied at call entry; a replacement session cannot finish an older wait. */
export function daemonWaitIdentity(
  identity: DaemonWaitIdentity | undefined
): DaemonWaitIdentity | undefined {
  if (identity === undefined) return undefined;
  return {
    claimToken: identity.claimToken,
    sessionId: identity.sessionId,
    generation: identity.generation,
  };
}

export function daemonWaitLog(
  identity: DaemonWaitIdentity | undefined,
  operation: string,
  from: number
): DaemonWaitEnd | undefined {
  if (
    identity === undefined ||
    !/^[A-Za-z0-9_.-]{1,512}$/.test(identity.claimToken) ||
    !/^[A-Za-z0-9_.-]{1,512}$/.test(identity.sessionId) ||
    !Number.isSafeInteger(identity.generation) ||
    identity.generation <= 0 ||
    !/^[A-Za-z0-9_ /'-]{1,128}$/.test(operation)
  ) {
    console.error(
      "[legion] daemon wait observation unavailable: missing or invalid launch identity or operation"
    );
    return undefined;
  }
  const record = {
    event: "daemon_wait",
    version: 1,
    producer: "ts-retry",
    producerId,
    waitId: String(++waitSequence),
    claimToken: identity.claimToken,
    sessionId: identity.sessionId,
    generation: identity.generation,
    operation,
  } as const;
  console.error(
    JSON.stringify({
      ...record,
      phase: "start",
      atMs: from,
      elapsedDaemonWaitMs: 0,
      outcome: "waiting",
    })
  );
  return (at, elapsed, outcome) => {
    console.error(
      JSON.stringify({
        ...record,
        phase: "end",
        atMs: at,
        elapsedDaemonWaitMs: Math.max(0, elapsed),
        outcome,
      })
    );
  };
}
