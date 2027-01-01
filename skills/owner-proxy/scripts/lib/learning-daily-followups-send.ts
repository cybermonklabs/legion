import type { ProxyEntry } from "./entry.ts";
import { asObject } from "./json.ts";
import { UnreadableJudgeFact } from "./judge-read-failures.ts";
import type { LearningJournal } from "./learning-daily-asks.ts";
import { positiveFollowupNumber } from "./learning-daily-followups-entries.ts";
import { type DailyFactRead, dailyFactReader } from "./learning-daily-history-read.ts";
import {
  dailyWriteEventHead,
  dailyWriteEvents,
  recordDailyWriteAttempt,
  recoverDailyWrite,
} from "./learning-daily-write-recovery.ts";
import {
  attributeCommittedLearningCreate,
  type LearningDispatchCreate,
  LearningWriteRefused,
  learningWriter,
  postLearningCreate,
  savedLearningCommit,
} from "./learning-dispatch-create.ts";

interface Receipt {
  id: string;
  openedEvent?: number;
}

export type FollowupEvent = Record<string, unknown> & { id: number; seq: number };

export interface FollowupWrite {
  write: LearningDispatchCreate;
  project: string;
  root: string;
  route: string;
  approvalVersion?: number;
  message: string;
  payload: (message: string) => Record<string, unknown>;
  receipt: (value: unknown, message: string) => Receipt | "already_approved" | undefined;
  event: (event: FollowupEvent, message: string, session: string) => string | undefined;
  beforePost?: (read: DailyFactRead) => Promise<void>;
}

export class FollowupVersionChanged extends Error {}

export function followupSettled(records: readonly ProxyEntry[], key: string) {
  return records.some(
    (row) =>
      row.type === "learning_spec_followup" &&
      row.followup_key === key &&
      (row.state === "delivered" || row.state === "refused" || row.state === "already_approved")
  );
}

export function followupComplete(records: readonly ProxyEntry[], key: string) {
  return (
    followupSettled(records, key) ||
    records.some(
      (row) =>
        row.type === "verdict" &&
        row.kind === "proxy" &&
        row.verdict === "cannot_judge" &&
        row.revision === key &&
        typeof row.required_read === "string"
    )
  );
}

export async function deliverSpecFollowup(journal: LearningJournal, followup: FollowupWrite) {
  const { records, beforeWrite, verifyWriter, append, session } = journal;
  const { write, root } = followup;
  if (followupComplete(records, write.key)) return;
  const read = dailyFactReader(journal.readConfig, {
    kind: "proxy",
    item: write.ref,
    project: followup.project,
    revision: write.key,
    arrived: null,
  });
  const rows = records.filter(
    (row) => row.type === "learning_spec_followup" && row.followup_key === write.key
  );
  const sends = rows.filter(({ state }) => state === "sending");
  const committed = savedLearningCommit(records, write);
  let returned = rows.findLast(({ state }) => state === "receipt");
  const checkpoint = sends[0];
  const message = typeof checkpoint?.message === "string" ? checkpoint.message : followup.message;
  const sessions = sends.map((row) => row.session);
  const artifact = /^\/api\/v1\/artifacts\/([^/]+)$/.exec(root)?.[1];
  const issue = /^\/api\/v1\/issues\/([^/]+)$/.exec(root)?.[1];
  const save = (state: string, fields: Record<string, unknown> = {}) =>
    append({
      ...fields,
      type: "learning_spec_followup",
      followup_key: write.key,
      write_operation: write.operation,
      artifact_id: artifact,
      approval_version: followup.approvalVersion,
      state,
    });
  let after = typeof checkpoint?.after_seq === "number" ? checkpoint.after_seq : undefined;

  const recover = () => recoverDailyWrite(journal, write, () => findDelivery(true));

  if (!committed && !returned && checkpoint) {
    const found = await recover();
    if (found) {
      await save("delivered", found);
      return;
    }
  }
  if (!committed && !returned) {
    try {
      await beforeWrite();
      const position = after ?? (await dailyWriteEventHead(root, read));
      after = position;
      await verifyWriter();
      await followup.beforePost?.(read);
      await beforeWrite();
      const requestKey = await recordDailyWriteAttempt(write, sends, session, (fields) =>
        save("sending", { ...fields, message, after_seq: position })
      );
      await beforeWrite();
      if (!sessions.includes(session)) sessions.push(session);
      const result = await postLearningCreate(
        followup.route,
        write,
        followup.payload(message),
        requestKey
      );
      if (result.status === "uncertain" || result.status === "in_flight") return;
      const native =
        result.status === "receipt" ? followup.receipt(result.receipt, message) : undefined;
      if (native === "already_approved") {
        await save("already_approved");
        return;
      }
      returned = await save("receipt", {
        receipt_id: native?.id ?? null,
        opened_event_id: native?.openedEvent ?? null,
      });
    } catch (error) {
      if (
        checkpoint &&
        (error instanceof FollowupVersionChanged ||
          (error instanceof LearningWriteRefused && error.code === "PRECONDITION_FAILED"))
      ) {
        const found = await recover();
        if (found) {
          await save("delivered", found);
          return;
        }
      }
      if (error instanceof FollowupVersionChanged || error instanceof LearningWriteRefused) {
        await save("refused", {
          code: error instanceof FollowupVersionChanged ? "SPEC_VERSION_CHANGED" : error.code,
        });
      }
      throw error;
    }
  }

  const found = await attributeCommittedLearningCreate(write, committed, findDelivery, append);
  await save("delivered", found);

  async function findDelivery(recovering = false) {
    if (after === undefined || !sessions.length)
      throw new Error(`The delivery checkpoint is incomplete for ${write.ref}`);
    let match: { receipt_id: string; event_id: number } | undefined;
    let head: number | undefined;
    const readDelivery: DailyFactRead = (path, decode) =>
      read(path, async (body) => {
        const result = await decode(body);
        if (typeof result === "number") head = result;
        const complete =
          typeof result === "number"
            ? result === after
            : Array.isArray(result) && result.some((row) => asObject(row)?.seq === head);
        if (complete && !recovering && !match)
          throw new UnreadableJudgeFact(`Dispatch did not prove the delivery to ${write.ref}`);
        return result;
      });
    for await (const _event of dailyWriteEvents(root, after, readDelivery, verifyEvent)) {
      void _event;
    }
    return match;

    function verifyEvent(event: FollowupEvent) {
      if ((artifact && event.artifact_id !== artifact) || (issue && event.issue_key !== issue))
        throw new UnreadableJudgeFact(`Dispatch returned an event outside ${write.ref}`);
      const approval = write.operation === "learning_daily_approval";
      if (
        approval
          ? event.type !== "ask.opened" && event.type !== "ask.handed_back"
          : event.type !== "comment.created"
      )
        return;
      const payload = asObject(event.payload);
      const actor = asObject(event.actor);
      if (!payload || typeof actor?.id !== "string")
        throw new UnreadableJudgeFact(
          `Dispatch returned an incomplete delivery event for ${write.ref}`
        );
      if (
        event.type === "ask.opened" &&
        returned?.opened_event_id != null &&
        returned.opened_event_id !== event.id
      )
        return;
      const writer = sessions.find((candidate) => learningWriter(event.actor, candidate));
      const id = writer && followup.event(event, message, writer);
      if (!id) {
        if (recovering && approval) {
          const actorId = actor?.id;
          const authorId = asObject(payload?.author)?.id;
          if (
            !sessions.some((candidate) => candidate === actorId || candidate === authorId) ||
            payload?.restored === true ||
            (typeof payload?.kind === "string" && payload.kind !== "approval")
          )
            return;
          const documents = asObject(payload?.approval)?.documents;
          const doc =
            Array.isArray(documents) && documents.length === 1 ? asObject(documents[0]) : null;
          if (
            doc &&
            doc.artifact_id === artifact &&
            positiveFollowupNumber(doc.version) &&
            positiveFollowupNumber(doc.requested_version) &&
            doc.version !== followup.approvalVersion &&
            doc.requested_version !== followup.approvalVersion
          )
            return;
          throw new Error(`Dispatch returned an unproven approval event for ${write.ref}`);
        }
        if (recovering && !approval) {
          const body = typeof payload.body === "string" ? payload.body : undefined;
          const authorId = asObject(payload.author)?.id;
          if (
            (body !== undefined &&
              (body.includes(`Owner proxy request key: ${write.key}`) ||
                (payload.body_truncated === true && message.startsWith(body)))) ||
            (!body?.trim() &&
              sessions.some((candidate) => candidate === actor.id || candidate === authorId))
          )
            throw new Error(`Dispatch returned an unproven notice event for ${write.ref}`);
        }
        return;
      }
      if (returned?.receipt_id != null && id !== returned.receipt_id) return;
      if (match) throw new UnreadableJudgeFact(`More than one Dispatch event matches ${write.ref}`);
      match = { receipt_id: id, event_id: event.id };
    }
  }
}
