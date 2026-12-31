import { isDeepStrictEqual } from "node:util";
import type { FeedbackInput } from "./daily-feedback.ts";
import { dailyCommentSource, matchesRecordedComment } from "./daily-review-comments.ts";
import { interpretReviewCorrection } from "./daily-review-correction.ts";
import { type ReviewRepairDelivery, repairDailyReviewAct } from "./daily-review-repair.ts";
import { dispatchAskTarget } from "./dispatch-ask.ts";
import { newEntry, type ProxyEntry } from "./entry.ts";
import { reportUsingLedger } from "./failure-report.ts";
import { asObject } from "./json.ts";
import { stopIsCurrent } from "./judge-work.ts";
import { LedgerConflictError } from "./ledger.ts";
import { readProjectRepositories } from "./lifecycle-projects.ts";

type WorkerInput = Omit<FeedbackInput, "delivery"> & {
  id: string;
  delivery: ReviewRepairDelivery;
  interpret?: typeof interpretReviewCorrection;
};

const githubItem = /^https:\/\/github\.com\/([\w.-]+\/[\w.-]+)\/(?:pull|actions\/runs)\/[1-9]\d*$/;
const repositoryName = /^[\w.-]+\/[\w.-]+$/;

async function correctionRepository(
  target: ProxyEntry,
  delivery: ReviewRepairDelivery
): Promise<string | undefined> {
  if (!target.item) return;
  const nativeRepo = githubItem.exec(target.item)?.[1];
  if (nativeRepo) return nativeRepo.toLowerCase();
  try {
    const { issue, project } = dispatchAskTarget(target.item);
    if (project !== target.project) return;
    const read = (path: string) => delivery.request({ source: "dispatch", path });
    if (issue) {
      const source = asObject(await read(`/api/v1/issues/${issue}`));
      if (source?.key !== issue) return;
      const repo = source.resolved_repo;
      if (repo !== null) {
        return typeof repo === "string" && repositoryName.test(repo)
          ? repo.toLowerCase()
          : undefined;
      }
    }
    const repo = (await readProjectRepositories(read))[project];
    if (typeof repo === "string" && repositoryName.test(repo)) return repo.toLowerCase();
  } catch {
    return;
  }
}

export async function processReviewComment({
  id,
  config,
  ledger,
  now,
  session,
  delivery,
  interpret = interpretReviewCorrection,
}: WorkerInput) {
  const records = await ledger.readDays();
  if (stopIsCurrent(records)) return { stopped: true };
  const work = records.find((row) => row.type === "review_comment" && row.id === id);
  if (!work || work.session === session || delivery.session !== session)
    throw new Error("Review comment processing needs a fresh worker for this entry");
  if (records.some((row) => row.type === "review_comment_done" && row.comment_entry_id === id)) {
    return { state: "settled" };
  }
  const target = records.find((row) => row.id === work.entry_id);
  const publication = records.find((row) =>
    work.report_id !== undefined
      ? row.type === "daily_report" && row.id === work.report_id
      : row.type === "daily_review" && row.id === work.review_id
  );
  const source = publication && dailyCommentSource(publication);
  const append = (fields: Record<string, unknown>) =>
    ledger.append(
      newEntry({
        kind: work.kind,
        at: now.toISOString(),
        session,
        actor: `agent:${session}`,
        comment_entry_id: id,
        ...fields,
      })
    );
  async function finish(state: string, reason?: string) {
    await append({ type: "review_comment_done", state, reason });
    return { state, ...(reason && { reason }) };
  }
  const key = `daily-review-repair:${id}`;
  async function report(type: string, message: string) {
    const history = await ledger.readDays();
    if (
      stopIsCurrent(history) ||
      history.some((row) => row.type === "report" && row.failure_key === key)
    )
      return;
    await reportUsingLedger(
      config,
      {
        key,
        type,
        message,
        at: new Date().toISOString(),
        session,
      },
      session,
      ledger
    );
  }
  if (!target || !source?.entryIds.includes(target.id)) {
    return finish("refused", "Review source and act could not be matched");
  }
  const owner = config.owner.email.toLowerCase();
  const comment = (await delivery.readComments(source.link)).find(
    (row) =>
      Date.parse(row.at) <= now.getTime() &&
      matchesRecordedComment(source, row, work, target, owner)
  );
  if (!comment) {
    await report("source_unreadable", `Review comment could not be verified on ${target.item}`);
    return finish("refused", "Review source no longer contains the recorded owner comment");
  }
  let correction = records.find(
    (row) => row.type === "owner_answer" && row.comment_entry_id === id
  );
  if (!correction) {
    const decision = await interpret(config, target, comment.body);
    const repository = await correctionRepository(target, delivery);
    const fresh = await ledger.readDays();
    if (stopIsCurrent(fresh)) return { stopped: true };
    if (fresh.some((row) => row.type === "owner_answer" && row.comment_entry_id === id)) {
      return { state: "pending" };
    }
    const latest = fresh.findLast(
      (row) =>
        row.kind === target.kind &&
        row.item === target.item &&
        isDeepStrictEqual(row.revision, target.revision)
    );
    const label = newEntry({
      type: "owner_answer",
      kind: target.kind,
      item: target.item,
      project: target.project,
      revision: target.revision,
      mode: target.mode,
      state: "final",
      session,
      actor: `person:${owner}`,
      comment_entry_id: id,
      corrects: target.id,
      trigger: "correction",
      source: "daily_review",
      report_id: work.report_id,
      answered_at: comment.at,
      answer_event_id: comment.id,
      answer: comment.body,
      link: comment.link,
      feedback: decision.overturn ? "disagree" : "lesson",
      cost: decision.cost,
      ...((decision.replacement || repository) && {
        owner_answer: {
          ...(decision.replacement && { replacement: decision.replacement }),
          ...(repository && { repository }),
        },
      }),
    });
    try {
      correction = await ledger.append(label, { ifLatest: latest?.id ?? null, ifRunning: true });
    } catch (error) {
      if (error instanceof LedgerConflictError) return { state: "pending" };
      throw error;
    }
  }
  if (correction.feedback !== "disagree") return finish("labelled");
  if (target.mode === "shadow") {
    if (!records.some((row) => row.type === "review_withdrawn" && row.entry_id === target.id))
      await append({
        type: "review_withdrawn",
        entry_id: target.id,
        answer_event_id: comment.id,
        link: comment.link,
      });
    return finish("withdrawn");
  }
  if (target.type !== "confirmed") return finish("labelled");
  const result = await repairDailyReviewAct(config, target, correction, ledger, delivery);
  if (result.state === "confirmed") {
    if (
      !records.some((row) => row.type === "review_repaired" && row.correction_id === correction?.id)
    ) {
      await append({
        type: "review_repaired",
        correction_id: correction.id,
        entry_id: target.id,
        repair: result.repair,
        notice: result.notice,
      });
    }
    return finish("confirmed");
  }
  if (result.state === "pending") return result;
  if (result.state === "unknown" && result.committedUnattributed) return result;
  await report(
    result.state === "unknown" ? "write_unknown" : "write_refused",
    `The repair of ${target.item} needs attention. ${result.reason}`
  );
  if (result.state === "refused") return finish("refused", result.reason);
  return result;
}
