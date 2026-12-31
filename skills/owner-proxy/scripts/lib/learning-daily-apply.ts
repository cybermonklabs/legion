import { dispatchCreateKey } from "./commands.ts";
import { asObject } from "./json.ts";
import type { LearningJournal } from "./learning-daily-asks.ts";
import { dailyEditKey } from "./learning-daily-batches.ts";
import { type DailyEdit, projectSpec, readSpecText } from "./learning-daily-documents.ts";
import { getLearning } from "./learning-daily-sources.ts";
import {
  attributeCommittedLearningCreate,
  type LearningDispatchCreate,
  LearningWriteRefused,
  learningWriter,
  postLearningCreate,
  savedLearningCommit,
} from "./learning-dispatch-create.ts";

interface EditReceipt {
  version: number;
  block: string;
}

export async function applyDailyEdit(
  journal: LearningJournal,
  batchKey: string,
  edit: DailyEdit,
  index: number
) {
  const { records, append, session, beforeWrite } = journal;
  const root = `/api/v1/artifacts/${edit.artifact}`;
  const ref = `dispatch://${edit.project}/artifact/${edit.artifact}`;
  const key = dailyEditKey(batchKey, index);
  const write: LearningDispatchCreate = { key, ref, operation: "learning_daily_edit" };
  const rows = records.filter((row) => row.type === "learning_edit" && row.edit_key === key);
  const checkpoint = rows.find((row) => row.state === "sending");
  const state = rows.at(-1)?.state;
  if (state === "applied") return true;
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
    if (!projectSpec(await getLearning(root), edit.project)) {
      await save("stale");
      return false;
    }
    const current = await readSpecText(edit.artifact);
    if ([...current.paragraphs.values()].includes(edit.text)) {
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
      edit.old === null
        ? `${current.markdown.trimEnd()}\n\n${edit.text}`.trimStart()
        : current.markdown.replace(edit.old, () => edit.text);
    revision = {
      token: current.token,
      delete_count: current.deleteCount,
      version: current.version,
      ...(edit.block === null && { block_ids: [...current.paragraphs.keys()] }),
      expected: dispatchCreateKey("learning-markdown", markdown.trimEnd()),
    };
  }
  const op =
    edit.block === null
      ? { op: "insert", after: "end", markdown: edit.text }
      : { op: "replace", find: edit.old, with: edit.text };
  const { token, delete_count, expected } = revision;
  const payload = { summary: key, precondition: { document: token }, delete_count, ops: [op] };

  const committed = savedLearningCommit(records, write);
  const sessions = rows.filter(({ state }) => state === "sending").map(({ session }) => session);
  async function lookup(version?: unknown): Promise<EditReceipt | undefined> {
    function attributable(point: Record<string, unknown> | null) {
      const authors = point?.authors;
      return (
        point?.summary === key &&
        Array.isArray(authors) &&
        authors.length === 1 &&
        sessions.some((writer) => learningWriter(authors[0], writer))
      );
    }
    let number = version;
    if (number === undefined) {
      const meta = asObject(await getLearning(root));
      if (
        meta?.id !== edit.artifact ||
        meta.project !== edit.project ||
        !Array.isArray(meta.versions)
      )
        return;
      const matched = meta.versions.map(asObject).filter(attributable);
      if (matched.length !== 1) return;
      number = matched[0]?.number;
    }
    if (
      typeof number !== "number" ||
      !Number.isSafeInteger(number) ||
      number < 1 ||
      (typeof revision?.version === "number" && number <= revision.version)
    )
      return;
    const immutable = asObject(await getLearning(`${root}/versions/${number}`));
    if (
      immutable?.number !== number ||
      !attributable(immutable) ||
      typeof immutable.created_at !== "string" ||
      !Number.isFinite(Date.parse(immutable.created_at)) ||
      typeof immutable.markdown !== "string" ||
      dispatchCreateKey("learning-markdown", immutable.markdown.trimEnd()) !== expected
    )
      return;
    const historical = await readSpecText(edit.artifact, immutable.created_at);
    if (
      historical.version !== number ||
      dispatchCreateKey("learning-markdown", historical.markdown.trimEnd()) !== expected
    )
      return;
    const matches = [...historical.paragraphs].filter(([, text]) => text === edit.text);
    const block = matches[0]?.[0];
    if (
      matches.length !== 1 ||
      !block ||
      (edit.block !== null && block !== edit.block) ||
      (Array.isArray(revision?.block_ids) && revision.block_ids.includes(block))
    )
      return;
    return { version: number, block };
  }

  let returned = rows.findLast(({ state }) => state === "receipt");
  const readBack = () =>
    returned?.version === null ? Promise.resolve(undefined) : lookup(returned?.version);
  let receipt: EditReceipt;
  if (committed || returned) {
    receipt = await attributeCommittedLearningCreate(write, committed, readBack, append);
  } else {
    await beforeWrite();
    if (!sessions.includes(session)) {
      await save("sending", { revision_read: revision });
      sessions.push(session);
    }
    await beforeWrite();
    await journal.verifyWriter();
    await beforeWrite();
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
  await save("applied", { ...receipt });
  return true;
}
