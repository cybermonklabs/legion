import type { ProxyEntry } from "./entry.ts";
import { asObject } from "./json.ts";
import type { LearningJournal } from "./learning-daily-asks.ts";
import { getLearning, scopedLearningEvents } from "./learning-daily-events.ts";
import { positiveFollowupNumber } from "./learning-daily-followups-entries.ts";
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
  root: string;
  route: string;
  message: string;
  payload: (message: string) => Record<string, unknown>;
  receipt: (value: unknown, message: string) => Receipt | "already_approved" | undefined;
  event: (event: FollowupEvent, message: string, session: string) => string | undefined;
  beforePost?: () => Promise<void>;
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

async function eventHead(root: string) {
  const events = await getLearning(`${root}/events?order=desc&limit=1`);
  if (!Array.isArray(events) || events.length > 1)
    throw new Error(`Dispatch did not return the event head for ${root}`);
  if (events.length === 0) return 0;
  const event = asObject(events[0]);
  if (!positiveFollowupNumber(event?.id) || !positiveFollowupNumber(event?.seq))
    throw new Error(`Dispatch did not identify the event head for ${root}`);
  return event.seq;
}

export async function deliverSpecFollowup(journal: LearningJournal, followup: FollowupWrite) {
  const { records, beforeWrite, verifyWriter, append, session } = journal;
  const { write, root } = followup;
  if (followupSettled(records, write.key)) return;
  const rows = records.filter(
    (row) => row.type === "learning_spec_followup" && row.followup_key === write.key
  );
  const sends = rows.filter(({ state }) => state === "sending");
  const committed = savedLearningCommit(records, write);
  let returned = rows.findLast(({ state }) => state === "receipt");
  const checkpoint = sends[0];
  const message = typeof checkpoint?.message === "string" ? checkpoint.message : followup.message;
  const sessions = sends.map((row) => row.session);
  const save = (state: string, fields: Record<string, unknown> = {}) =>
    append({ ...fields, type: "learning_spec_followup", followup_key: write.key, state });
  let after = typeof checkpoint?.after_seq === "number" ? checkpoint.after_seq : undefined;

  if (!committed && !returned) {
    try {
      await beforeWrite();
      after ??= await eventHead(root);
      if (!sessions.includes(session)) {
        await save("sending", { message, after_seq: after });
        sessions.push(session);
      }
      await verifyWriter();
      await followup.beforePost?.();
      await beforeWrite();
      const result = await postLearningCreate(followup.route, write, followup.payload(message));
      if (result.status === "uncertain" || result.status === "in_flight") return;
      if (result.status === "receipt") {
        const native = followup.receipt(result.receipt, message);
        if (native === "already_approved") {
          await save("already_approved");
          return;
        }
        returned = await save("receipt", {
          receipt_id: native?.id ?? null,
          opened_event_id: native?.openedEvent ?? null,
        });
      }
    } catch (error) {
      if (error instanceof FollowupVersionChanged && checkpoint) {
        const found = await findDelivery();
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

  async function findDelivery() {
    if (returned?.receipt_id === null || after === undefined || !sessions.length) return;
    let match: { receipt_id: string; event_id: number } | undefined;
    for await (const event of scopedLearningEvents(root, after)) {
      if (
        event.type === "ask.opened" &&
        returned?.opened_event_id != null &&
        returned.opened_event_id !== event.id
      )
        continue;
      const writer = sessions.find((candidate) => learningWriter(event.actor, candidate));
      if (!writer) continue;
      const id = followup.event(event, message, writer);
      if (!id || (returned && id !== returned.receipt_id)) continue;
      if (match) throw new Error(`More than one Dispatch event matches ${write.ref}`);
      match = { receipt_id: id, event_id: event.id };
    }
    return match;
  }
}
