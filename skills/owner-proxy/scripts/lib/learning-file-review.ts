import { readFile } from "node:fs/promises";
import type { ProxyEntry } from "./entry.ts";
import { asObject } from "./json.ts";
import {
  commitPrinciplesEdit,
  discardPrinciplesStage,
  discardUnreferencedPrinciplesStages,
  isPrinciplesStage,
  principlesRenameCommitted,
  stagePrinciplesEdit,
  withPrinciplesFileLock,
} from "./learning-file.ts";
import { learningDispatchGet } from "./learning-review-ask.ts";
import type { Owner } from "./learning-types.ts";

export type FileReview = {
  path: string;
  publishedLine: string;
  previousLine?: string;
  reviewAsk?: string;
  link: string;
};

export type FileReviewJournal = {
  principleId: string;
  read(): Promise<ProxyEntry[]>;
  append(fields: Record<string, unknown>): Promise<ProxyEntry>;
};

type Stop = () => Promise<void>;
type FileEdit = "publish" | "restore";

export function restoredFilePrinciple(row: ProxyEntry) {
  if (
    row.type === "principle_file_restored" ||
    (row.type === "principle_retired" && row.file_restored === true) ||
    (row.type === "principle_update" &&
      row.destination === "file" &&
      asObject(row.receipt)?.ownerReverted === true)
  )
    return row.principle_id ?? row.line_id;
}

async function ownerRevertedFile(review: FileReview, owner: Owner): Promise<boolean> {
  const id = /\/ask\/([a-f0-9-]+)$/i.exec(review.reviewAsk ?? "")?.[1];
  if (!id) throw new Error("The file review ask reference is invalid");
  const response = await learningDispatchGet(`/api/v1/asks/${id}`);
  const ask = asObject(asObject(response.body)?.ask);
  if (response.status !== 200 || !ask)
    throw new Error(`Could not read file review ${review.reviewAsk}`);
  const answer = asObject(ask.answer);
  return (
    ask.state === "answered" &&
    typeof answer?.user === "string" &&
    answer.user.toLowerCase() === owner.email.toLowerCase() &&
    !answer.act &&
    Array.isArray(answer.selected) &&
    answer.selected.length === 1 &&
    answer.selected[0] === "Revert"
  );
}

async function settleFileEdit(
  journal: FileReviewJournal,
  path: string,
  operation: FileEdit,
  intent: ProxyEntry,
  state: "committed" | "aborted"
) {
  await journal.append({
    type: "principle_file_change",
    path,
    operation,
    state,
    intent_id: intent.id,
  });
  await discardPrinciplesStage(path, String(intent.stage));
}

async function appendFileEdit(
  journal: FileReviewJournal,
  path: string,
  review: FileReview,
  operation: FileEdit,
  stop: Stop
) {
  const stage = await stagePrinciplesEdit(
    path,
    review.publishedLine,
    review.previousLine,
    operation === "restore"
  );
  if (!stage) {
    return journal.append({ type: "principle_file_change", path, operation, state: "unchanged" });
  }
  const intent = await journal.append({
    type: "principle_file_change",
    path,
    operation,
    state: "prepared",
    stage: stage.name,
  });
  await stop();
  await commitPrinciplesEdit(path, stage);
  await settleFileEdit(journal, path, operation, intent, "committed");
}

async function readFileReviewState(journal: FileReviewJournal, path: string, stop: Stop) {
  await stop();
  const history = await journal.read();
  if (
    !history.some(
      (row) =>
        row.id === journal.principleId || (row.principle_id ?? row.line_id) === journal.principleId
    )
  )
    throw new Error("The principles file review is missing from the ledger");
  const records = history.filter(
    (row) => (row.principle_id ?? row.line_id) === journal.principleId
  );
  const complete = records.some((row) => restoredFilePrinciple(row) === journal.principleId);
  const retirement =
    records.findLast(
      (row) => row.type === "principle_retired" && row.reason === "owner_reverted_file"
    ) ?? records.findLast((row) => row.type === "principle_retired");
  const legacy = !records.some(
    (row) => row.type === "principle_target" && row.file_transaction === true
  );
  const edits = records.filter((row) => row.type === "principle_file_change");
  const committed = new Set<FileEdit>();
  const unchanged = new Set<FileEdit>();
  const intents = new Map(
    edits.filter((row) => row.state === "prepared").map((row) => [row.id, row])
  );
  const settled = new Set<string>();
  for (const row of edits) {
    if (row.state !== "aborted" && row.state !== "committed") continue;
    const intent = typeof row.intent_id === "string" ? intents.get(row.intent_id) : undefined;
    if (
      !intent ||
      row.path !== intent.path ||
      row.operation !== intent.operation ||
      settled.has(intent.id)
    ) {
      throw new Error("The principles file outcome does not identify one pending edit");
    }
    settled.add(intent.id);
  }
  for (const row of edits) {
    const operation = row.operation;
    if (row.path !== path || (operation !== "publish" && operation !== "restore"))
      throw new Error("The saved principles file transaction changed destination or operation");
    if (row.state === "committed") committed.add(operation);
    if (row.state === "unchanged") unchanged.add(operation);
    if (row.state === "prepared") {
      if (!isPrinciplesStage(path, row.stage))
        throw new Error("Missing principles file staging directory");
      if (settled.has(row.id)) {
        await discardPrinciplesStage(path, row.stage);
        continue;
      }
      const moved = await principlesRenameCommitted(path, row.stage);
      await settleFileEdit(journal, path, operation, row, moved ? "committed" : "aborted");
      if (moved) committed.add(operation);
    }
  }
  await discardUnreferencedPrinciplesStages(
    path,
    new Set(
      history.flatMap((row) =>
        row.type === "principle_file_change" && typeof row.stage === "string" ? [row.stage] : []
      )
    )
  );
  return { complete, retirement, legacy, committed, unchanged };
}

type ReviewState = Awaited<ReturnType<typeof readFileReviewState>>;

async function finishFileRestore(
  path: string,
  review: FileReview,
  journal: FileReviewJournal,
  state: ReviewState,
  stop: Stop
) {
  if (state.retirement?.reason !== "owner_reverted_file") {
    await stop();
    await journal.append({
      type: "principle_retired",
      reason: "owner_reverted_file",
      link: review.link,
    });
  }
  if (
    !state.committed.has("restore") &&
    !state.unchanged.has("restore") &&
    !state.unchanged.has("publish") &&
    (state.committed.has("publish") || state.legacy)
  ) {
    await appendFileEdit(journal, path, review, "restore", stop);
  }
  await stop();
  await journal.append({ type: "principle_file_restored", link: review.link });
}

export async function reconcileReviewedFile(
  review: FileReview,
  owner: Owner,
  stop: Stop,
  journal: FileReviewJournal
): Promise<void> {
  await withPrinciplesFileLock(review.path, async (path) => {
    const state = await readFileReviewState(journal, path, stop);
    if (state.complete) return;
    if (
      state.retirement?.reason === "owner_reverted_file" ||
      (await ownerRevertedFile(review, owner))
    )
      await finishFileRestore(path, review, journal, state, stop);
  });
}

export async function publishReviewedFile(
  review: FileReview,
  owner: Owner,
  stop: Stop,
  journal: FileReviewJournal
): Promise<"published" | "owner_reverted" | "retired"> {
  const reverted = await ownerRevertedFile(review, owner);
  await stop();
  return withPrinciplesFileLock(review.path, async (path) => {
    const state = await readFileReviewState(journal, path, stop);
    if (state.complete) return "owner_reverted";
    if (
      state.retirement?.reason === "owner_reverted_file" ||
      reverted ||
      (await ownerRevertedFile(review, owner))
    ) {
      await finishFileRestore(path, review, journal, state, stop);
      return "owner_reverted";
    }
    if (state.retirement) return "retired";
    if (!state.committed.has("publish") && !state.unchanged.has("publish")) {
      if (
        !state.legacy ||
        !(await readFile(path, "utf8")).split(/\r?\n/).includes(review.publishedLine)
      )
        await appendFileEdit(journal, path, review, "publish", stop);
    }
    if (await ownerRevertedFile(review, owner)) {
      const written = await readFileReviewState(journal, path, stop);
      await finishFileRestore(path, review, journal, written, stop);
      return "owner_reverted";
    }
    if (!(await readFile(path, "utf8")).split(/\r?\n/).includes(review.publishedLine))
      throw new Error("The principles file did not read back");
    return "published";
  });
}
