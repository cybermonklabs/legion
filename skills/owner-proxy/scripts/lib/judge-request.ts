import { field } from "./json.ts";
import { UnreadableJudgeFact } from "./judge-read-failures.ts";
import { timestampMicros } from "./timestamp.ts";

export function requestMicros(value: unknown): bigint | undefined {
  return typeof value === "string" ? timestampMicros(value) : undefined;
}

export function compareDispatchReplies(candidate: unknown, previous: unknown): number {
  const next = requestMicros(candidate);
  const prior = requestMicros(previous);
  if (next === prior) return 0;
  return prior === undefined || (next !== undefined && next > prior) ? 1 : -1;
}

export interface ApprovalRequestBinding {
  arrived: string;
  request_seq: number;
}

export function projectedApprovalRequest(
  value: unknown,
  openedAt: unknown
): ApprovalRequestBinding | undefined {
  const arrived = field(value, "approval_requested_at");
  const request_seq = field(value, "approval_request_seq");
  if (arrived === undefined && request_seq === undefined) return;
  const requested = requestMicros(arrived);
  const opened = requestMicros(openedAt);
  if (
    typeof arrived !== "string" ||
    requested === undefined ||
    opened === undefined ||
    requested < opened ||
    typeof request_seq !== "number" ||
    !Number.isSafeInteger(request_seq) ||
    request_seq < 1
  ) {
    throw new UnreadableJudgeFact("Dispatch returned an invalid approval request binding");
  }
  return { arrived, request_seq };
}
export function latestQuestionRequest(created: string, edited: unknown, askedOf: unknown): string {
  let arrived = created;
  let latest = requestMicros(arrived);
  if (latest === undefined) throw new Error("The arrival time is unreadable");
  for (const candidate of [edited, askedOf]) {
    if (candidate == null) continue;
    const at = requestMicros(candidate);
    if (typeof candidate !== "string" || at === undefined)
      throw new Error("The arrival time is unreadable");
    if (at > latest) {
      arrived = candidate;
      latest = at;
    }
  }
  return arrived;
}

export function sameRequestArrival(expected: unknown, actual: unknown): boolean {
  const arrival = requestMicros(expected);
  return arrival !== undefined && arrival === requestMicros(actual);
}

interface RequestPosition {
  arrived?: unknown;
  revision_arrived?: unknown;
  request_seq?: unknown;
}

export function compareDispatchRequests(
  candidate: RequestPosition,
  previous: RequestPosition
): number {
  const next = requestMicros(candidate.revision_arrived);
  const prior = requestMicros(previous.revision_arrived ?? previous.arrived);
  if (next === undefined || prior === undefined) return 0;
  if (typeof candidate.request_seq === "number" && typeof previous.request_seq === "number")
    return Math.sign(candidate.request_seq - previous.request_seq);
  return next > prior ? 1 : next < prior ? -1 : 0;
}
