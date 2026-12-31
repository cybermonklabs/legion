import type { ProxyEntry } from "./entry.ts";
import { asObject } from "./json.ts";
import { UnreadableDispatchFact } from "./judge-read-failures.ts";
import { type Batch, batchRows } from "./learning-daily-batches.ts";
import { readLearning, scopedLearningEvents } from "./learning-daily-events.ts";
import {
  type DailyFactRead,
  type DailyReadConfig,
  dailyFactReader,
} from "./learning-daily-history-read.ts";
import { uuid } from "./learning-daily-sources.ts";
import {
  dailyWriteEvents,
  recordDailyWriteAttempt,
  recoverDailyWrite,
} from "./learning-daily-write-recovery.ts";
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
  readConfig: DailyReadConfig;
  failed?: (ref: string, error: unknown) => void | Promise<void>;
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

export function savedDailyAskId(rows: readonly ProxyEntry[]) {
  const id = rows.findLast(({ state }) => state === "receipt")?.ask_id;
  return typeof id === "string" && uuid.test(id) ? id.toLowerCase() : undefined;
}

function openingReader(batch: Batch, config?: DailyReadConfig, id?: string) {
  if (!config) return readLearning;
  return dailyFactReader(config, {
    kind: "proxy",
    item: id ? `${batch.write.ref}/ask/${id}` : batch.write.ref,
    project: batch.issue?.split("-")[0] ?? batch.edits[0].project,
    revision: batch.write.key,
    arrived: null,
  });
}

async function findLegacyOpening(
  batch: Batch,
  owner: string,
  sessions: string[],
  config: DailyReadConfig | undefined,
  knownId: string | undefined,
  readOverride?: DailyFactRead
) {
  const root = `/api/v1/artifacts/${batch.artifact}`;
  const read = readOverride ?? openingReader(batch, config, knownId);
  const asks = await read(`${root}/asks?state=all`, (body) => {
    if (!Array.isArray(body) || (knownId && !body.some((value) => asObject(value)?.id === knownId)))
      throw new UnreadableDispatchFact(`Cannot read asks at ${batch.write.ref}`);
    return body;
  });
  const matches: AskReceipt[] = [];
  for (const value of asks) {
    const ask = asObject(value);
    const received = receiptOf(ask, batch);
    if (
      !received ||
      (knownId && received.id !== knownId) ||
      ask?.kind !== "question" ||
      typeof ask.question !== "string" ||
      !ask.question.endsWith(`\n\nOwner proxy request key: ${batch.write.key}`) ||
      !sessions.some((session) => learningWriter(ask.author, session))
    )
      continue;
    const readOpening = readOverride ?? openingReader(batch, config, received.id);
    const proven = await readOpening(`${root}/events?ids=${received.event}`, (events) => {
      const event = Array.isArray(events) && events.length === 1 ? asObject(events[0]) : null;
      const opening = asObject(event?.payload);
      if (
        event?.id !== received.event ||
        event.type !== "ask.opened" ||
        event.artifact_id !== batch.artifact ||
        opening?.id !== received.id ||
        opening.artifact_id !== batch.artifact ||
        opening.kind !== "question" ||
        opening.asked_of !== owner ||
        opening.restored === true ||
        opening.question !== ask.question ||
        !sessions.some(
          (session) =>
            learningWriter(ask.author, session) &&
            learningWriter(event.actor, session) &&
            learningWriter(opening.author, session)
        )
      )
        throw new UnreadableDispatchFact(`Dispatch did not prove the opening for ${received.ref}`);
      return received;
    });
    matches.push(proven);
  }
  if (matches.length > 1) throw new Error(`More than one opening event matches ${batch.write.ref}`);
  return matches[0];
}

async function findIssueOpening(
  batch: Batch,
  owner: string,
  sessions: string[],
  saved?: ProxyEntry,
  complete = false,
  config?: DailyReadConfig,
  readOverride?: DailyFactRead
) {
  const root = `/api/v1/issues/${batch.issue}`;
  const knownId =
    typeof saved?.ask_id === "string" && uuid.test(saved.ask_id) ? saved.ask_id : undefined;
  const knownEvent = saved?.opened_event_id;
  const read = readOverride ?? openingReader(batch, config, knownId);
  function matchingOpening(event: Record<string, unknown> & { id: number }) {
    if (event?.type !== "ask.opened") return;
    const body = asObject(event.payload);
    if (complete && (!body || typeof body.kind !== "string"))
      throw new Error(`Dispatch returned an incomplete opening event for ${batch.write.ref}`);
    if (body?.kind !== "question" || body.restored === true) return;
    if (complete && typeof body.question !== "string")
      throw new Error(`Dispatch omitted the opening question for ${batch.write.ref}`);
    if (
      typeof body.question !== "string" ||
      !body.question.endsWith(`\n\nOwner proxy request key: ${batch.write.key}`) ||
      (knownId && body.id !== knownId)
    )
      return;
    const proven =
      event.issue_key === batch.issue &&
      event.artifact_id === null &&
      body.issue_key === batch.issue &&
      body.artifact_id === null &&
      body.asked_of === owner &&
      sessions.some(
        (session) => learningWriter(event.actor, session) && learningWriter(body.author, session)
      );
    const receipt = receiptOf({ ...body, opened_event_id: event.id }, batch);
    if (proven && receipt) return receipt;
    if (complete)
      throw new Error(`Dispatch did not prove the matching opening event for ${batch.write.ref}`);
  }
  if (typeof knownEvent === "number" && Number.isSafeInteger(knownEvent) && knownEvent > 0) {
    const path = `${root}/events?ids=${knownEvent}`;
    return read(path, (body) => {
      const event = Array.isArray(body) && body.length === 1 ? asObject(body[0]) : null;
      const matched =
        event?.id === knownEvent &&
        typeof event.seq === "number" &&
        Number.isSafeInteger(event.seq) &&
        event.seq > 0 &&
        matchingOpening({ ...event, id: knownEvent });
      if (!matched)
        throw new UnreadableDispatchFact(`Dispatch did not prove the opening at ${path}`);
      return matched;
    });
  }
  const matches: AskReceipt[] = [];
  const events = complete ? dailyWriteEvents(root, 0, read) : scopedLearningEvents(root, 0, read);
  for await (const event of events) {
    const receipt = matchingOpening(event);
    if (receipt) matches.push(receipt);
  }
  if (matches.length > 1) throw new Error(`More than one opening event matches ${batch.write.ref}`);
  return matches[0];
}

export async function recoverDailyAsk(
  batch: Batch,
  owner: string,
  rows: ProxyEntry[],
  readConfig?: DailyReadConfig,
  readOverride?: DailyFactRead
) {
  const sessions = rows.filter(({ state }) => state === "asking").map(({ session }) => session);
  if (!sessions.length) return;
  if (!batch.issue)
    return findLegacyOpening(
      batch,
      owner,
      sessions,
      readConfig,
      savedDailyAskId(rows),
      readOverride
    );
  const saved = rows.findLast(({ state }) => state === "receipt");
  return findIssueOpening(batch, owner, sessions, saved, false, readConfig, readOverride);
}

export async function ensureDailyAsk(journal: LearningJournal, batch: Batch) {
  const { records, owner, session, append, beforeWrite } = journal;
  const { write, issue, question, options } = batch;
  if (!issue) throw new Error("A new learning ask needs a recorded Dispatch issue");
  const rows = batchRows(records, batch);
  const attempts = rows.filter(({ state }) => state === "asking");
  const sessions = attempts.map(({ session }) => session);
  const committed = savedLearningCommit(records, write);
  const save = (state: string, fields: Record<string, unknown>) =>
    append({
      ...fields,
      type: "learning_batch",
      batch_key: write.key,
      learning_issue: issue,
      state,
    });
  let returned = rows.findLast(({ state }) => state === "receipt");
  const lookup = () =>
    findIssueOpening(batch, owner, sessions, returned, false, journal.readConfig);
  let receipt =
    !committed && !returned && attempts.length
      ? await recoverDailyWrite(journal, write, () =>
          findIssueOpening(batch, owner, sessions, undefined, true, journal.readConfig)
        )
      : undefined;
  if (!receipt) {
    if (!committed && !returned) {
      await beforeWrite();
      const key = await recordDailyWriteAttempt(write, attempts, session, (fields) =>
        save("asking", { ...fields, ...(batch.layout && { batch_layout: batch.layout }) })
      );
      if (!sessions.includes(session)) sessions.push(session);
      await journal.verifyWriter();
      await beforeWrite();
      const result = await postLearningCreate(
        `/api/v1/issues/${issue}/asks`,
        write,
        { asked_of: owner, question, options, multiple: true },
        key
      );
      if (result.status === "uncertain" || result.status === "in_flight") return;
      const expected = result.status === "receipt" ? receiptOf(result.receipt, batch) : undefined;
      returned = await save("receipt", {
        ask_id: expected?.id ?? null,
        opened_event_id: expected?.event ?? null,
      });
    }
    receipt = await attributeCommittedLearningCreate(write, committed, lookup, append);
  }
  return save("open", {
    ask_id: receipt.id,
    ask_ref: receipt.ref,
    opened_event_id: receipt.event,
  });
}
