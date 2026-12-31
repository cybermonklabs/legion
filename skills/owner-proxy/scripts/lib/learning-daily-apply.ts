import { dispatchCreateKey } from "./commands.ts";
import { asObject } from "./json.ts";
import type { LearningJournal } from "./learning-daily-asks.ts";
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
  block: string | null;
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
  const key = dispatchCreateKey("learning-daily-edit", batchKey, String(index));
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
    if (edit.block === null) {
      if ([...current.paragraphs.values()].includes(edit.text)) {
        await save("stale");
        return false;
      }
    } else if (
      current.paragraphs.get(edit.block) !== edit.old ||
      !edit.old ||
      current.markdown.indexOf(edit.old) !== current.markdown.lastIndexOf(edit.old)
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
    const meta = asObject(await getLearning(root));
    if (
      meta?.id !== edit.artifact ||
      meta.project !== edit.project ||
      !Array.isArray(meta.versions)
    )
      return;
    function attributable(point: Record<string, unknown> | null) {
      const authors = point?.authors;
      return (
        point?.summary === key &&
        Array.isArray(authors) &&
        authors.length === 1 &&
        sessions.some((writer) => learningWriter(authors[0], writer))
      );
    }
    const matched = meta.versions
      .map(asObject)
      .filter(
        (point) => attributable(point) && (version === undefined || version === point?.number)
      );
    const number = matched[0]?.number;
    if (
      matched.length !== 1 ||
      typeof number !== "number" ||
      !Number.isSafeInteger(number) ||
      number < 1
    )
      return;
    const immutable = asObject(await getLearning(`${root}/versions/${number}?blocks=true`));
    if (
      immutable?.number !== number ||
      !attributable(immutable) ||
      typeof immutable.markdown !== "string" ||
      dispatchCreateKey("learning-markdown", immutable.markdown.trimEnd()) !== expected
    )
      return;
    const current = await readSpecText(edit.artifact).catch(() => undefined);
    if (current?.version === number) {
      const blocks = [...current.paragraphs].filter(([, text]) => text === edit.text);
      if (
        edit.block === null ? blocks.length !== 1 : current.paragraphs.get(edit.block) !== edit.text
      )
        return;
      return { version: number, block: edit.block ?? blocks[0]?.[0] ?? null };
    }
    return { version: number, block: edit.block };
  }

  let receipt: EditReceipt;
  if (committed) {
    receipt = await attributeCommittedLearningCreate(write, committed, lookup, append);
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
    receipt = await attributeCommittedLearningCreate(
      write,
      undefined,
      async () => {
        if (outcome.status === "committed_no_receipt") return lookup();
        const version = asObject(native?.version)?.number;
        if (native?.applied === 1 && native.changed === true && typeof version === "number")
          return lookup(version);
      },
      append
    );
  }
  await save("applied", { ...receipt });
  return true;
}
