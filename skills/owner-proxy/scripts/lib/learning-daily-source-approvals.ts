import type { ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";
import { asObject } from "./json.ts";
import { UnreadableDispatchFact } from "./judge-read-failures.ts";
import { followupID, positiveFollowupNumber } from "./learning-daily-followups-entries.ts";
import { approvalFollowupEvent, approvalFollowupKey } from "./learning-daily-followups-native.ts";
import { followupSettled } from "./learning-daily-followups-send.ts";
import { dailyFactReader } from "./learning-daily-history-read.ts";
import { verifiedOwnerActor } from "./learning-daily-store-identity.ts";
import { dailyWriteEvents } from "./learning-daily-write-recovery.ts";

interface ApprovalAttempt {
  after: number;
  version: number;
  session: string;
}

export function pendingSourceApprovals(
  config: ProxyConfig,
  owner: string,
  records: readonly ProxyEntry[],
  known: ReadonlySet<string>
) {
  const attempts = new Map<string, ApprovalAttempt[]>();
  for (const row of records) {
    if (
      row.type !== "learning_spec_followup" ||
      row.state !== "sending" ||
      row.write_operation !== "learning_daily_approval" ||
      typeof row.artifact_id !== "string" ||
      !followupID.test(row.artifact_id) ||
      !positiveFollowupNumber(row.approval_version) ||
      (row.after_seq !== 0 && !positiveFollowupNumber(row.after_seq)) ||
      typeof row.followup_key !== "string" ||
      row.followup_key !==
        approvalFollowupKey({ artifact: row.artifact_id, version: row.approval_version }) ||
      followupSettled(records, row.followup_key)
    )
      continue;
    const batch = attempts.get(row.artifact_id) ?? [];
    batch.push({ after: row.after_seq, version: row.approval_version, session: row.session });
    attempts.set(row.artifact_id, batch);
  }

  const scans = new Map<string, Promise<ReadonlyMap<string, number>>>();
  async function readApprovals(project: string, artifact: string, batch: ApprovalAttempt[]) {
    const root = `/api/v1/artifacts/${artifact}`;
    const item = `dispatch://${project}/artifact/${artifact}`;
    const after = Math.min(...batch.map((attempt) => attempt.after));
    const read = dailyFactReader(config, {
      kind: "proxy",
      item,
      project,
      revision: after,
      arrived: null,
    });
    const opened = new Map<string, number>();
    const events = dailyWriteEvents(root, after, read, (event) => {
      if (
        (event.artifact_id != null && event.artifact_id !== artifact) ||
        (event.project != null && event.project !== project)
      )
        throw new UnreadableDispatchFact(`Dispatch returned events outside ${item}`);
    });
    for await (const event of events) {
      for (const attempt of batch) {
        if (event.seq <= attempt.after) continue;
        const receipt = approvalFollowupEvent(
          event,
          { artifact, project, version: attempt.version },
          attempt.session
        )?.toLowerCase();
        if (receipt && !opened.has(receipt)) opened.set(receipt, event.id);
      }
    }
    return opened;
  }

  return async (event: Record<string, unknown> & { id: number }, project: string) => {
    const { actor, artifact_id: artifact, type } = event;
    if (
      typeof artifact !== "string" ||
      !verifiedOwnerActor(actor, owner) ||
      (type !== "ask.answered" && type !== "comment.created" && type !== "comment.answered")
    )
      return false;
    const batch = attempts.get(artifact);
    if (!batch) return false;
    const body = asObject(event.payload);
    const ask = type === "ask.answered" ? body?.kind === "approval" && body.id : body?.ask_id;
    if (typeof ask !== "string" || !followupID.test(ask)) return false;
    const id = ask.toLowerCase();
    if (known.has(id)) return true;
    const key = `${project}/${artifact}`;
    let scan = scans.get(key);
    if (!scan) {
      scan = readApprovals(project, artifact, batch);
      scans.set(key, scan);
    }
    const recoveredAt = (await scan).get(id);
    return recoveredAt !== undefined && recoveredAt < event.id;
  };
}
