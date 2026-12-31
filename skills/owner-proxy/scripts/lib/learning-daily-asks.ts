import type { ProxyEntry } from "./entry.ts";
import { asObject } from "./json.ts";
import { type Batch, batchRows } from "./learning-daily-batches.ts";
import { scopedLearningEvent, scopedLearningEvents } from "./learning-daily-events.ts";
import { getLearning, uuid } from "./learning-daily-sources.ts";
import {
  attributeCommittedLearningCreate,
  learningWriter,
  postLearningCreate,
  savedLearningCommit,
} from "./learning-dispatch-create.ts";

export interface LearningJournal {
  records: ProxyEntry[];
  session: string;
  owner: string;
  beforeWrite: () => Promise<void>;
  verifyWriter: () => Promise<void>;
  append: (fields: Record<string, unknown>) => Promise<ProxyEntry>;
}

interface AskReceipt {
  id: string;
  event: number;
  ref: string;
}

function receiptOf(value: unknown, batch: Batch): AskReceipt | undefined {
  const ask = asObject(value);
  if (
    !ask ||
    (batch.issue
      ? ask.issue_key !== batch.issue || ask.artifact_id !== null
      : ask.artifact_id !== batch.artifact) ||
    typeof ask.id !== "string" ||
    !uuid.test(ask.id) ||
    typeof ask.opened_event_id !== "number" ||
    !Number.isSafeInteger(ask.opened_event_id) ||
    ask.opened_event_id < 1
  )
    return;
  return { id: ask.id, event: ask.opened_event_id, ref: `${batch.write.ref}/ask/${ask.id}` };
}

async function findLegacyOpening(batch: Batch, owner: string, sessions: string[]) {
  const root = `/api/v1/artifacts/${batch.artifact}`;
  const asks = await getLearning(`${root}/asks?state=all`);
  if (!Array.isArray(asks)) throw new Error(`Cannot read asks at ${batch.write.ref}`);
  const matches: AskReceipt[] = [];
  for (const value of asks) {
    const ask = asObject(value);
    const received = receiptOf(ask, batch);
    if (
      !received ||
      ask?.kind !== "question" ||
      !sessions.some((session) => learningWriter(ask.author, session))
    )
      continue;
    const events = await getLearning(`${root}/events?ids=${received.event}`);
    if (!Array.isArray(events) || events.length !== 1)
      throw new Error(`Dispatch did not return one opening event for ${received.ref}`);
    const event = asObject(events[0]);
    const body = asObject(event?.payload);
    if (
      event?.id !== received.event ||
      event.type !== "ask.opened" ||
      event.artifact_id !== batch.artifact ||
      body?.id !== received.id ||
      body.artifact_id !== batch.artifact ||
      body.kind !== "question" ||
      body.asked_of !== owner ||
      body.restored === true ||
      typeof body.question !== "string" ||
      !body.question.endsWith(`\n\nOwner proxy request key: ${batch.write.key}`) ||
      !sessions.some(
        (session) =>
          learningWriter(ask.author, session) &&
          learningWriter(event.actor, session) &&
          learningWriter(body.author, session)
      )
    )
      continue;
    matches.push(received);
  }
  if (matches.length > 1) throw new Error(`More than one opening event matches ${batch.write.ref}`);
  return matches[0];
}

async function findIssueOpening(
  batch: Batch,
  owner: string,
  sessions: string[],
  saved?: ProxyEntry
) {
  const root = `/api/v1/issues/${batch.issue}`;
  const expected =
    saved &&
    receiptOf(
      {
        id: saved.ask_id,
        opened_event_id: saved.opened_event_id,
        issue_key: batch.issue,
        artifact_id: null,
      },
      batch
    );
  if (saved && !expected) return;
  const matches: AskReceipt[] = [];
  const events = expected
    ? [await scopedLearningEvent(root, expected.event)]
    : scopedLearningEvents(root);
  for await (const event of events) {
    const body = asObject(event?.payload);
    if (
      event?.type !== "ask.opened" ||
      event.issue_key !== batch.issue ||
      event.artifact_id !== null ||
      body?.issue_key !== batch.issue ||
      body?.artifact_id !== null ||
      body.kind !== "question" ||
      body.asked_of !== owner ||
      body.restored === true ||
      typeof body.question !== "string" ||
      !body.question.endsWith(`\n\nOwner proxy request key: ${batch.write.key}`) ||
      !sessions.some(
        (session) => learningWriter(event.actor, session) && learningWriter(body.author, session)
      )
    )
      continue;
    const receipt = receiptOf({ ...body, opened_event_id: event.id }, batch);
    if (receipt && (!expected || expected.id === receipt.id)) matches.push(receipt);
  }
  if (matches.length > 1) throw new Error(`More than one opening event matches ${batch.write.ref}`);
  return matches[0];
}

export async function recoverDailyAsk(batch: Batch, owner: string, rows: ProxyEntry[]) {
  const sessions = rows.filter(({ state }) => state === "asking").map(({ session }) => session);
  if (!sessions.length) return;
  if (!batch.issue) return findLegacyOpening(batch, owner, sessions);
  const saved = rows.findLast(({ state }) => state === "receipt");
  const received = saved && (await findIssueOpening(batch, owner, sessions, saved));
  return received ?? findIssueOpening(batch, owner, sessions);
}

export async function ensureDailyAsk(journal: LearningJournal, batch: Batch) {
  const { records, owner, session, append, beforeWrite } = journal;
  const { write, issue, question, options } = batch;
  if (!issue) throw new Error("A new learning ask needs a recorded Dispatch issue");
  const rows = batchRows(records, batch);
  const sessions = rows.filter(({ state }) => state === "asking").map(({ session }) => session);
  const committed = savedLearningCommit(records, write);
  let returned = rows.findLast(({ state }) => state === "receipt");
  const lookup = () => findIssueOpening(batch, owner, sessions, returned);
  let receipt: AskReceipt;
  if (committed || returned) {
    receipt = await attributeCommittedLearningCreate(write, committed, lookup, append);
  } else {
    await beforeWrite();
    if (!sessions.includes(session)) {
      await append({
        type: "learning_batch",
        batch_key: write.key,
        learning_issue: issue,
        state: "asking",
      });
      sessions.push(session);
    }
    await journal.verifyWriter();
    await beforeWrite();
    const result = await postLearningCreate(`/api/v1/issues/${issue}/asks`, write, {
      asked_of: owner,
      question,
      options,
      multiple: true,
    });
    if (result.status === "uncertain" || result.status === "in_flight") return;
    if (result.status === "receipt") {
      const expected = receiptOf(result.receipt, batch);
      returned = await append({
        type: "learning_batch",
        batch_key: write.key,
        learning_issue: issue,
        state: "receipt",
        ask_id: expected?.id ?? null,
        opened_event_id: expected?.event ?? null,
      });
    }
    receipt = await attributeCommittedLearningCreate(write, undefined, lookup, append);
  }
  return append({
    type: "learning_batch",
    batch_key: write.key,
    learning_issue: issue,
    state: "open",
    ask_id: receipt.id,
    ask_ref: receipt.ref,
    opened_event_id: receipt.event,
  });
}
