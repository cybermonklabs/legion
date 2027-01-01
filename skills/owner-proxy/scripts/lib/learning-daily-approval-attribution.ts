import { matchingAsk } from "./dispatch-ask.ts";
import type { ProxyEntry } from "./entry.ts";
import { asObject } from "./json.ts";
import { UnreadableJudgeFact } from "./judge-read-failures.ts";
import { requestMicros } from "./judge-request.ts";
import type { AppliedSpecEdit } from "./learning-daily-followups.ts";
import { followupID, positiveFollowupNumber } from "./learning-daily-followups-entries.ts";
import { approvalFollowupEvent, approvalFollowupKey } from "./learning-daily-followups-native.ts";
import { type DailyFactRead, dailyReadKey, getDailyFact } from "./learning-daily-history-read.ts";
import { dailyWriteEvents } from "./learning-daily-write-recovery.ts";

interface ApprovalFollowup {
  rows: ProxyEntry[];
  edit?: AppliedSpecEdit;
}

interface PendingApproval {
  artifact: string;
  version: number;
  attempts: { after: number; at: string; session: string }[];
  openedEvent: unknown;
}

function receiptId(row: ProxyEntry) {
  if (
    (row.state === "receipt" || row.state === "delivered") &&
    typeof row.receipt_id === "string" &&
    followupID.test(row.receipt_id)
  )
    return row.receipt_id.toLowerCase();
}

export function dailyApprovalFollowups(
  records: readonly ProxyEntry[],
  publications: () => readonly AppliedSpecEdit[]
) {
  const groups = new Map<string, ApprovalFollowup>();
  const held = new Set<string>();
  const followups = records.filter((row) => row.type === "learning_spec_followup");
  if (!followups.length) return { groups, held };

  const edits = new Map(publications().map((edit) => [approvalFollowupKey(edit), edit]));
  for (const row of followups) {
    if (typeof row.followup_key !== "string") continue;
    const key = row.followup_key;
    const edit = edits.get(key);
    if (row.write_operation === "learning_daily_approval") {
      if (
        typeof row.artifact_id !== "string" ||
        !followupID.test(row.artifact_id) ||
        (edit && row.artifact_id !== edit.artifact) ||
        (row.approval_version !== undefined &&
          (!positiveFollowupNumber(row.approval_version) ||
            approvalFollowupKey({ artifact: row.artifact_id, version: row.approval_version }) !==
              key))
      )
        continue;
    } else if (row.write_operation !== undefined || !edit) {
      continue;
    }
    const group = groups.get(key) ?? { rows: [], edit };
    group.rows.push(row);
    groups.set(key, group);
    const id = receiptId(row);
    if (id) held.add(id);
  }
  return { groups, held };
}

export function pendingDailyApproval({
  rows,
  edit,
}: ApprovalFollowup): PendingApproval | undefined {
  if (
    rows.some(
      (row) => row.state === "already_approved" || row.state === "refused" || receiptId(row)
    )
  )
    return;
  const stamped = rows.findLast((row) => positiveFollowupNumber(row.approval_version));
  const artifact = edit?.artifact ?? stamped?.artifact_id;
  const version = edit?.version ?? stamped?.approval_version;
  if (typeof artifact !== "string" || !positiveFollowupNumber(version)) return;
  const attempts = rows.flatMap((row) =>
    row.state === "sending" && (row.after_seq === 0 || positiveFollowupNumber(row.after_seq))
      ? [{ after: row.after_seq, at: row.at, session: row.session }]
      : []
  );
  if (!attempts.length) return;
  const openedEvent = rows.findLast((row) => row.state === "receipt")?.opened_event_id;
  return { artifact, version, attempts, openedEvent };
}

export function recordedDailyApprovalReadFailure(
  records: readonly Record<string, unknown>[],
  owner: string | undefined,
  item: string,
  key: string,
  artifact: string
) {
  if (!owner) return;
  return records.findLast(
    (row) =>
      row.type === "verdict" &&
      row.kind === "proxy" &&
      row.verdict === "cannot_judge" &&
      row.item === item &&
      row.revision === key &&
      typeof row.required_read === "string" &&
      row.required_read.startsWith(`/api/v1/artifacts/${artifact}/events?`) &&
      row.failure_key === dailyReadKey(owner, item, key, row.required_read)
  );
}

export function approvalCreatedAfterFailure(
  pending: PendingApproval,
  createdAt: unknown,
  failureAt: unknown
) {
  const created = requestMicros(createdAt);
  const failed = requestMicros(failureAt);
  return (
    created !== undefined &&
    failed !== undefined &&
    created > failed &&
    pending.attempts.every(({ at }) => {
      const sent = requestMicros(at);
      return sent !== undefined && created > sent;
    })
  );
}

export async function approvalOpenedAfterFailure(
  pending: PendingApproval,
  id: string,
  requestArrival: string,
  failureAt: unknown
) {
  if (!approvalCreatedAfterFailure(pending, requestArrival, failureAt)) return false;
  const path = `/api/v1/asks/${id}`;
  const ask = matchingAsk(await getDailyFact(path), id, path);
  if (ask.kind !== "approval" || ask.issue_key !== null || ask.artifact_id !== pending.artifact)
    throw new UnreadableJudgeFact(
      `Dispatch returned an approval request outside ${pending.artifact}`
    );
  return approvalCreatedAfterFailure(pending, ask.created_at, failureAt);
}

export async function* dailyApprovalEventMatches(
  { artifact, version, attempts, openedEvent }: PendingApproval,
  item: string,
  read?: DailyFactRead
) {
  const root = `/api/v1/artifacts/${artifact}`;
  const after = Math.min(...attempts.map((attempt) => attempt.after));
  const events = dailyWriteEvents(root, after, read, (event) => {
    if (event.artifact_id !== artifact)
      throw new UnreadableJudgeFact(`Dispatch returned an approval event outside ${item}`);
    if (
      (event.type === "ask.opened" || event.type === "ask.handed_back") &&
      (typeof event.project !== "string" ||
        !asObject(event.payload) ||
        typeof asObject(event.actor)?.id !== "string")
    )
      throw new UnreadableJudgeFact(`Dispatch returned an incomplete approval event for ${item}`);
  });
  for await (const event of events) {
    if (
      typeof event.project !== "string" ||
      (event.type === "ask.opened" &&
        positiveFollowupNumber(openedEvent) &&
        event.id !== openedEvent)
    )
      continue;
    for (const attempt of attempts) {
      if (event.seq <= attempt.after) continue;
      const id = approvalFollowupEvent(
        event,
        { artifact, project: event.project, version },
        attempt.session
      );
      if (id) yield { id: id.toLowerCase(), project: event.project };
    }
  }
}
