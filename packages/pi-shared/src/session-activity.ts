import type {
  LegionActivityRequestBody,
  LegionSessionActivityBody,
} from "@legion/contracts/legion-api";
import { withBound } from "./daemon-client";
import type { ClaimCapability } from "./legion-phase-ops";

export const ASYNC_JOB_KIND = "async-job";

export const SUBAGENT_KIND = "subagent";

export const CLAUDE_BACKGROUND_TASK_KIND = "claude-background-task";

export type SessionActivityReport = LegionSessionActivityBody;

export type SessionActivityPhase = SessionActivityReport["phase"];

export interface RunningAsyncJobs {
  readonly running: readonly { readonly id?: string; readonly type: string }[];
  readonly recent?: readonly { readonly id: string; readonly type: string }[];
  readonly delivery?: { readonly pendingJobIds: readonly string[] };
}

export function asyncJobKinds(snapshot: RunningAsyncJobs | null | undefined): string[] {
  if (snapshot === null || snapshot === undefined) return [];
  const kind = (type: string | undefined): string =>
    type === "task" ? SUBAGENT_KIND : ASYNC_JOB_KIND;
  const running = new Set(
    snapshot.running.flatMap((job) => (job.id === undefined ? [] : [job.id]))
  );
  const owed = (snapshot.delivery?.pendingJobIds ?? []).filter((id) => !running.has(id));
  return [
    ...snapshot.running.map((job) => kind(job.type)),
    ...owed.map((id) => kind(snapshot.recent?.find((job) => job.id === id)?.type)),
  ];
}

export function sessionActivity(
  kinds: readonly string[],
  phase: SessionActivityPhase,
  at: Date = new Date()
): SessionActivityReport {
  const found = [...new Set(kinds)].sort();
  return {
    at: at.toISOString(),
    backgroundWork: { running: found.length > 0, kinds: found },
    phase,
  };
}

export function sameSessionActivity(
  one: SessionActivityReport,
  other: SessionActivityReport
): boolean {
  return (
    one.backgroundWork.running === other.backgroundWork.running &&
    one.backgroundWork.kinds.length === other.backgroundWork.kinds.length &&
    one.backgroundWork.kinds.every((kind, index) => kind === other.backgroundWork.kinds[index]) &&
    one.phase.nextReminderAt === other.phase.nextReminderAt
  );
}

export function sessionActivityRequest(input: {
  readonly claim: ClaimCapability;
} & (
  | { readonly report: SessionActivityReport }
  | {
      readonly capacityRefusalCount: number;
      readonly capacityRefusals: NonNullable<LegionActivityRequestBody["capacityRefusals"]>;
    }
)): LegionActivityRequestBody {
  return {
    claimToken: input.claim.claimToken,
    sessionId: input.claim.sessionID,
    secret: input.claim.secret,
    ...("report" in input
      ? { activity: input.report }
      : {
          generation: input.claim.generation,
          capacityRefusalCount: input.capacityRefusalCount,
          capacityRefusals: input.capacityRefusals,
        }),
  };
}

export const ACTIVITY_REPORT_BOUND_MS = 3_000;

export function reportActivityWithin(
  send: (request: LegionActivityRequestBody, signal: AbortSignal) => Promise<void>,
  request: LegionActivityRequestBody
): Promise<void> {
  return withBound((signal) => send(request, signal), ACTIVITY_REPORT_BOUND_MS);
}

export const ACTIVITY_BETWEEN_TURNS_BOUND_MS = 60_000;

export function reportActivityBetweenTurns(
  send: (request: LegionActivityRequestBody, signal: AbortSignal) => Promise<void>,
  request: LegionActivityRequestBody
): Promise<void> {
  return withBound((signal) => send(request, signal), ACTIVITY_BETWEEN_TURNS_BOUND_MS);
}
