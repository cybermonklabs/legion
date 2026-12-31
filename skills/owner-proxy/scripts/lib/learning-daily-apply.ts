import { dispatchCreateKey } from "./commands.ts";
import { asObject } from "./json.ts";
import type { LearningJournal } from "./learning-daily-asks.ts";
import { dailyEditKey } from "./learning-daily-batches.ts";
import { type DailyEdit, projectSpec, readSpecText } from "./learning-daily-documents.ts";
import {
  type EditReceipt,
  ownerHasRecentSpecEdit,
  readWrittenSpecEdit,
} from "./learning-daily-edit-receipt.ts";
import { getLearning } from "./learning-daily-sources.ts";
import {
  attributeCommittedLearningCreate,
  type LearningDispatchCreate,
  LearningWriteRefused,
  postLearningCreate,
  savedLearningCommit,
} from "./learning-dispatch-create.ts";
import { hasOwnerSpecApproval, ownerApprovedBeforeDraftEdit } from "./learning-draft-history.ts";
import {
  guardedDraftReversal,
  type LandedDraftEdit,
  landedDraftEditFields,
} from "./learning-draft-history-resolution.ts";
import { encodePublicLearningVersionSummary } from "./learning-public-receipt.ts";
import { removeParagraph, replaySpecEdit } from "./learning-version-replay.ts";

export interface EditSelection {
  ask: string;
  option: string;
  answer_event_id: number;
}

type EditAuthority = { selection: EditSelection } | { draft: true } | { revert: LandedDraftEdit };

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
  const checkpoint = rows.find((row) => row.state === "sending");
  const draft = "draft" in authority;
  const removing = "revert" in authority && edit.text === "";
  const selection = "selection" in authority ? authority.selection : undefined;
  const state = rows.at(-1)?.state;
  if (state === "applied" || state === "landed_after_approval" || state === "requires_approval")
    return true;
  if (state === "stale" || state === "refused") return false;
  const save = (state: string, fields: Record<string, unknown> = {}) =>
    append({
      ...fields,
      type: "learning_edit",
      batch_key: batchKey,
      edit_key: key,
      state,
    });
  let revision = asObject(checkpoint?.revision_read);
  if (!revision) {
    const metadata = asObject(await getLearning(root));
    if (!projectSpec(metadata, edit.project)) {
      await save("stale");
      return false;
    }
    const current = await readSpecText(edit.artifact);
    if (ownerHasRecentSpecEdit(metadata?.versions, current.version, journal.owner)) return;
    if (
      ("revert" in authority && !guardedDraftReversal(authority.revert, current)) ||
      current.version === null ||
      [...current.paragraphs.values()].includes(edit.text)
    ) {
      await save("stale");
      return false;
    }
    if (
      edit.block !== null &&
      (current.paragraphs.get(edit.block) !== edit.old ||
        !edit.old ||
        current.markdown.indexOf(edit.old) !== current.markdown.lastIndexOf(edit.old))
    ) {
      await save("stale");
      return false;
    }
    const markdown =
      removing && edit.old
        ? removeParagraph(current.markdown, edit.old)
        : replaySpecEdit(current.markdown, edit.old, edit.text);
    if (markdown === undefined) {
      await save("stale");
      return false;
    }
    revision = {
      token: current.token,
      delete_count: current.deleteCount,
      version: current.version,
      ...(edit.block === null && { block_ids: [...current.paragraphs.keys()] }),
      expected: dispatchCreateKey("learning-markdown", markdown.trimEnd()),
    };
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
  const sessions = rows.filter(({ state }) => state === "sending").map(({ session }) => session);
  const lookup = (version?: unknown) =>
    readWrittenSpecEdit(edit, revision, payload.summary, sessions, version);

  let returned = rows.findLast(({ state }) => state === "receipt");
  const readBack = () =>
    returned?.version === null ? Promise.resolve(undefined) : lookup(returned?.version);
  let receipt: EditReceipt;
  if (committed || returned) {
    receipt = await attributeCommittedLearningCreate(write, committed, readBack, append);
  } else if (checkpoint && draft && (await hasOwnerSpecApproval(edit.artifact, journal.owner))) {
    const existing = await lookup();
    if (!existing) {
      await save("requires_approval");
      return true;
    }
    receipt = existing;
  } else {
    await beforeWrite();
    if (!sessions.includes(session)) {
      await save("sending", { revision_read: revision, selection, summary });
      sessions.push(session);
    }
    await beforeWrite();
    await journal.verifyWriter();
    await beforeWrite();
    if (draft && (await hasOwnerSpecApproval(edit.artifact, journal.owner))) {
      await save("requires_approval");
      return true;
    }
    const outcome = await postLearningCreate(`${root}/edits`, write, payload).catch(
      async (error) => {
        if (!(error instanceof LearningWriteRefused)) throw error;
        const stale =
          error.code === "PRECONDITION_FAILED" || error.code === "EDIT_LOST_TO_CONCURRENT_CHANGE";
        await save(stale ? "stale" : "refused", { code: error.code });
        return false as const;
      }
    );
    if (outcome === false) return false;
    if (outcome.status === "uncertain" || outcome.status === "in_flight") return;
    const native = outcome.status === "receipt" ? asObject(outcome.receipt) : undefined;
    if (Array.isArray(native?.lost_ops) && native.lost_ops.length > 0) {
      await save("stale");
      return false;
    }
    if (outcome.status === "receipt") {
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
    }
    receipt = await attributeCommittedLearningCreate(write, undefined, readBack, append);
  }
  if (draft) {
    const history = await ownerApprovedBeforeDraftEdit(edit.artifact, journal.owner, {
      version: receipt.version,
      key,
      sessions,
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
