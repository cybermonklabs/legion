import type { ProxyEntry } from "./entry.ts";
import { asObject } from "./json.ts";
import { UnreadableJudgeFact } from "./judge-read-failures.ts";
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

function receiptAskId(row?: ProxyEntry) {
  const id = row?.ask_id;
  return typeof id === "string" && uuid.test(id) ? id.toLowerCase() : undefined;
}

export function savedDailyAskId(rows: readonly ProxyEntry[]) {
  return receiptAskId(rows.findLast(({ state }) => state === "receipt"));
}

function openingScope(batch: Batch, id?: string) {
  return {
    kind: "proxy" as const,
    item: id ? `${batch.write.ref}/ask/${id}` : batch.write.ref,
    project: batch.issue?.split("-")[0] ?? batch.edits[0].project,
    revision: batch.write.key,
    arrived: null,
  };
}

function openingReader(batch: Batch, config?: DailyReadConfig, id?: string) {
  return config ? dailyFactReader(config, openingScope(batch, id)) : readLearning;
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
  const path = `${root}/asks?state=all`;
  const asks = await read(path, (body) => {
    if (!Array.isArray(body))
      throw new UnreadableJudgeFact(`Cannot read asks at ${batch.write.ref}`);
    const candidates = body.flatMap((value) => {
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
        return [];
      return [{ ask, received }];
    });
    if (knownId && candidates.length !== 1)
      throw new UnreadableJudgeFact(
        `Dispatch did not identify the opening for ${batch.write.ref}/ask/${knownId} at ${path}`
      );
    return candidates;
  });
  const matches: AskReceipt[] = [];
  for (const { ask, received } of asks) {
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
        throw new UnreadableJudgeFact(`Dispatch did not prove the opening for ${received.ref}`);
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
  mode: "discovery" | "uncertain" | "committed" = "discovery",
  config?: DailyReadConfig,
  readOverride?: DailyFactRead
) {
  const root = `/api/v1/issues/${batch.issue}`;
  const knownId = receiptAskId(saved);
  const knownEvent = saved?.opened_event_id;
  const read = readOverride ?? openingReader(batch, config, knownId);
  const uncertain = mode === "uncertain";
  function matchingOpening(event: Record<string, unknown> & { id: number }) {
    if (event?.type !== "ask.opened") return;
    const body = asObject(event.payload);
    if (uncertain && (!body || typeof body.kind !== "string"))
      throw new Error(`Dispatch returned an incomplete opening event for ${batch.write.ref}`);
    if (body?.kind !== "question" || body.restored === true) return;
    if (uncertain && typeof body.question !== "string")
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
    if (uncertain)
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
      if (!matched) throw new UnreadableJudgeFact(`Dispatch did not prove the opening at ${path}`);
      return matched;
    });
  }
  const matches: AskReceipt[] = [];
  const events =
    mode === "discovery" ? scopedLearningEvents(root, 0, read) : dailyWriteEvents(root, 0, read);
  for await (const event of events) {
    const receipt = matchingOpening(event);
    if (receipt) matches.push(receipt);
  }
  if (matches.length > 1 && mode !== "committed")
    throw new Error(`More than one opening event matches ${batch.write.ref}`);
  return matches.length === 1 ? matches[0] : undefined;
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
  return findIssueOpening(batch, owner, sessions, saved, "discovery", readConfig, readOverride);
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
  let receipt =
    !committed && !returned && attempts.length
      ? await recoverDailyWrite(journal, write, () =>
          findIssueOpening(batch, owner, sessions, undefined, "uncertain", journal.readConfig)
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
    const scope = openingScope(batch, receiptAskId(returned));
    const read = `/api/v1/issues/${issue}/events opening proof`;
    receipt = await attributeCommittedLearningCreate(
      write,
      committed,
      () => findIssueOpening(batch, owner, sessions, returned, "committed", journal.readConfig),
      append,
      {
        config: journal.readConfig,
        scope,
        read,
        diagnostic: `Dispatch did not prove the opening for ${scope.item} at ${read}`,
      }
    );
  }
  return save("open", {
    ask_id: receipt.id,
    ask_ref: receipt.ref,
    opened_event_id: receipt.event,
  });
}
