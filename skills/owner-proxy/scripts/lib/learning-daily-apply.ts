import type { ProxyEntry } from "./entry.ts";
import { asObject } from "./json.ts";
import { UnreadableDispatchFact } from "./judge-read-failures.ts";
import type { LearningJournal } from "./learning-daily-asks.ts";
import { dailyEditKey } from "./learning-daily-batches.ts";
import type { DailyEdit } from "./learning-daily-documents.ts";
import { readWrittenSpecEdit } from "./learning-daily-edit-receipt.ts";
import { prepareDailyEditRevision, readDailySpecApproval } from "./learning-daily-edit-revision.ts";
import { savedSpecNoticePlan } from "./learning-daily-followups-entries.ts";
import { specNoticeTargets } from "./learning-daily-followups-notices.ts";
import { DailyReadFailure, dailyFactReader, readDailyFact } from "./learning-daily-history-read.ts";
import { recordDailyWriteAttempt, recoverDailyWrite } from "./learning-daily-write-recovery.ts";
import {
  attributeCommittedLearningCreate,
  type LearningDispatchCreate,
  LearningWriteRefused,
  postLearningCreate,
  savedLearningCommit,
} from "./learning-dispatch-create.ts";
import { ownerApprovedBeforeDraftEdit } from "./learning-draft-history.ts";
import {
  type LandedDraftEdit,
  landedDraftEditFields,
} from "./learning-draft-history-resolution.ts";
import { encodePublicLearningVersionSummary } from "./learning-public-receipt.ts";
import { WakeDeadlineExceeded } from "./wake-deadline.ts";

export interface EditSelection {
  ask: string;
  option: string;
  answer_event_id: number;
}

type EditAuthority =
  | { selection: EditSelection; stillCurrent: (editKey: string) => Promise<boolean> }
  | { draft: true }
  | { revert: LandedDraftEdit; ask: string; stillCurrent: (editKey: string) => Promise<boolean> }
  | { recoveryOnly: true; ask: string };

export function terminalDailyEditRead(records: readonly ProxyEntry[], key: string) {
  return records.some(
    (row) =>
      row.type === "verdict" &&
      row.verdict === "cannot_judge" &&
      (row.revision === key ||
        row.revision === `${key}:receipt` ||
        row.revision === `${key}:approval`)
  );
}

export async function stopDailyEditOnReadFailure(
  journal: LearningJournal,
  batchKey: string,
  index: number,
  error: unknown,
  failed: (ref: string, error: unknown) => void
) {
  if (!(error instanceof DailyReadFailure) || !error.terminal) return false;
  await (journal.failed ?? failed)(error.item, error);
  const editKey = dailyEditKey(batchKey, index);
  await journal.append({
    type: "learning_edit",
    batch_key: batchKey,
    edit_key: editKey,
    state: "refused",
    required_read_failed: true,
    write_unconfirmed: journal.records.some(
      (row) => row.type === "learning_edit" && row.edit_key === editKey && row.state === "sending"
    ),
  });
  return true;
}

export async function applyDailyEdit(
  journal: LearningJournal,
  batchKey: string,
  edit: DailyEdit,
  index: number,
  authority: EditAuthority
) {
  const { records, append, session, beforeWrite } = journal;
  const root = `/api/v1/artifacts/${edit.artifact}`;
  const ref = `dispatch://${edit.project}/artifact/${edit.artifact}`;
  const key = dailyEditKey(batchKey, index);
  const write: LearningDispatchCreate = { key, ref, operation: "learning_daily_edit" };
  const rows = records.filter((row) => row.type === "learning_edit" && row.edit_key === key);
  const attempts = rows.filter(({ state }) => state === "sending");
  const checkpoint = attempts[0];
  const draft = "draft" in authority;
  const recoveryOnly = "recoveryOnly" in authority;
  const removing = ("revert" in authority || edit.revert !== undefined) && edit.text === "";
  const selection = "selection" in authority ? authority.selection : undefined;
  const scope = {
    kind: "proxy",
    item: selection?.ask ?? ("ask" in authority ? authority.ask : ref),
    project: edit.project,
    revision: key,
    arrived: null,
  };
  const read = dailyFactReader(journal.readConfig, scope);
  const state = rows.at(-1)?.state;
  if (state === "applied" || state === "landed_after_approval" || state === "requires_approval")
    return true;
  if (state === "stale" || state === "refused") return false;
  if (recoveryOnly && !checkpoint) return true;
  const save = (state: string, fields: Record<string, unknown> = {}) =>
    append({
      ...fields,
      type: "learning_edit",
      batch_key: batchKey,
      edit_key: key,
      state,
    });
  const revision =
    asObject(checkpoint?.revision_read) ??
    (await prepareDailyEditRevision(
      edit,
      journal.owner,
      "revert" in authority ? authority.revert : undefined,
      read
    ));
  if (revision === undefined) return;
  if (revision === "stale") {
    await save("stale");
    return false;
  }
  const baseVersion = revision.version;
  if (typeof baseVersion !== "number")
    throw new Error("The selected edit lacks its baseline version");
  const op = removing
    ? { op: "delete", block: edit.block }
    : edit.block === null
      ? { op: "insert", after: "end", markdown: edit.text }
      : { op: "replace", find: edit.old, with: edit.text };
  const { token, delete_count } = revision;
  const summary =
    typeof checkpoint?.summary === "string"
      ? checkpoint.summary
      : !checkpoint && selection && edit.baseVersion !== undefined
        ? encodePublicLearningVersionSummary(selection.ask, selection.option, key)
        : key;
  const payload = { summary, precondition: { document: token }, delete_count, ops: [op] };

  const committed = savedLearningCommit(records, write);
  const sessions = attempts.map(({ session }) => session);
  const lookup = (version?: unknown) =>
    readWrittenSpecEdit(
      edit,
      revision,
      payload.summary,
      sessions,
      dailyFactReader(journal.readConfig, { ...scope, revision: `${key}:receipt` }),
      version
    );

  let returned = rows.findLast(({ state }) => state === "receipt");
  const readBack = () => lookup(returned?.version);
  const recover = () => recoverDailyWrite(journal, write, lookup);
  let receipt =
    committed || returned
      ? await attributeCommittedLearningCreate(write, committed, readBack, append)
      : checkpoint
        ? await recover()
        : undefined;
  if (!receipt) {
    if (recoveryOnly) return true;
    await beforeWrite();
    await journal.verifyWriter();
    await beforeWrite();
    if (draft && (await readDailySpecApproval(journal.readConfig, edit, journal.owner, key))) {
      if (checkpoint) receipt = await recover();
      if (!receipt) {
        await save("requires_approval");
        return true;
      }
    } else {
      const savedPlan = removing ? savedSpecNoticePlan(records, key) : undefined;
      if (removing && edit.block !== null && !savedPlan?.complete) {
        const plan = await specNoticeTargets(
          { ...edit, block: edit.block },
          {
            pinned: { config: journal.readConfig, version: baseVersion },
            failed: journal.failed,
            records,
            known: savedPlan?.targets,
          }
        );
        await beforeWrite();
        await append({ type: "learning_spec_notice_plan", edit_key: key, ...plan });
        if (!plan.complete) return;
      }
      const requestKey = await recordDailyWriteAttempt(write, attempts, session, (fields) =>
        save("sending", { ...fields, revision_read: revision, selection, summary })
      );
      if (!sessions.includes(session)) sessions.push(session);
      await beforeWrite();
      if ("stillCurrent" in authority && !(await authority.stillCurrent(key))) return;
      const outcome = await postLearningCreate(`${root}/edits`, write, payload, requestKey).catch(
        async (error) => {
          if (!(error instanceof LearningWriteRefused)) throw error;
          const stale =
            error.code === "PRECONDITION_FAILED" || error.code === "EDIT_LOST_TO_CONCURRENT_CHANGE";
          if (checkpoint && error.code === "PRECONDITION_FAILED") {
            const existing = await recover();
            if (existing) return existing;
          }
          await save(stale ? "stale" : "refused", { code: error.code });
          return false as const;
        }
      );
      if (outcome === false) return false;
      if ("version" in outcome) {
        receipt = outcome;
      } else {
        if (outcome.status === "uncertain" || outcome.status === "in_flight") return;
        const native = outcome.status === "receipt" ? asObject(outcome.receipt) : undefined;
        if (Array.isArray(native?.lost_ops) && native.lost_ops.length > 0) {
          await save("stale");
          return false;
        }
        const version = asObject(native?.version)?.number;
        returned = await save("receipt", {
          version:
            native?.applied === 1 &&
            native.changed === true &&
            typeof version === "number" &&
            Number.isSafeInteger(version) &&
            version > 0
              ? version
              : null,
        });
        receipt = await attributeCommittedLearningCreate(write, undefined, readBack, append);
      }
    }
  }
  if (draft) {
    const approvalScope = { ...scope, revision: `${key}:approval` };
    const readApproval = dailyFactReader(journal.readConfig, approvalScope);
    let lastPage = `${root}/events?after=0&order=asc&limit=100`;
    const history = await ownerApprovedBeforeDraftEdit(
      edit.artifact,
      journal.owner,
      { version: receipt.version, key, sessions },
      (path) => {
        lastPage = path;
        return readApproval(path, (body) => body);
      }
    ).catch((error) => {
      if (error instanceof DailyReadFailure || error instanceof WakeDeadlineExceeded) throw error;
      return readDailyFact(
        journal.readConfig,
        approvalScope,
        `${lastPage} approval proof`,
        async () => {
          throw new UnreadableDispatchFact(String(error), { cause: error });
        }
      );
    });
    if (history.approvalVersion !== undefined) {
      await save(
        "landed_after_approval",
        landedDraftEditFields(edit, receipt, baseVersion, history)
      );
      return true;
    }
  }
  await save("applied", { ...receipt });
  return true;
}
