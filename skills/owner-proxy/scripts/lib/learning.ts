import type { ProxyConfig } from "./config.ts";
import { newEntry } from "./entry.ts";
import { publishDirect, publishUnverifiedReview } from "./learning-direct.ts";
import {
  actorFields,
  fileReviewJournal,
  latestPublication,
  requireLearningLive,
  retryableLearningVerification,
  reviewPrincipleId,
} from "./learning-ledger.ts";
import { recordLesson, reportUnverifiedLesson } from "./learning-lesson.ts";
import { sourceIssue } from "./learning-plan.ts";
import { planPublication, publishPlannedGitHub } from "./learning-publication.ts";
import { activePrincipleLines, admitsDispatchRepairCorrection, answerText, learningAnswer } from "./learning-records.ts";
import { recordReviewIntent } from "./learning-review-ask.ts";
import type { Destination, Lesson } from "./learning-types.ts";
import { admitsLearningSample, readLearningSamples } from "./learning-samples.ts";
import type { Ledger } from "./ledger.ts";

export async function learnEntry(config: ProxyConfig, ledger: Ledger, id: string) {
  const records = await requireLearningLive(config, ledger);
  const answer = records.find((entry) => entry.id === id);
  if (
    !answer ||
    !learningAnswer(answer, config.owner.email) ||
    !admitsDispatchRepairCorrection(answer, records, config.owner.email) ||
    !admitsLearningSample(answer, await readLearningSamples(config, records), records)
  )
    throw new Error(`Entry ${id} is not a teaching answer of the owner`);
  const link = String(answer.link);
  if (
    !/^(?:dispatch:\/\/[A-Za-z0-9_.@/#-]+|https:\/\/github\.com\/[A-Za-z0-9_.@/#?=&%-]+)$/.test(
      link
    )
  ) {
    throw new Error("The owner answer has no supported source link");
  }
  const live = { ...answer, answer_kind: answer.kind };
  await requireLearningLive(config, ledger, live);
  const existing = records.findLast(
    (entry) => ["principle_line", "learning_skipped"].includes(entry.type) && entry.answer_id === id
  );
  const line =
    !existing || retryableLearningVerification(existing)
      ? await recordLesson(config, ledger, records, answer, existing)
      : existing;
  if (line.type === "learning_skipped")
    return { skipped: true, reason: line.reason, principle: line.principle_id };
  const unverified = line.verification === "unverified";
  if (unverified && !retryableLearningVerification(line))
    await reportUnverifiedLesson(config, ledger, records, answer, line);
  const stop = async () => {
    await requireLearningLive(config, ledger, line);
  };
  if (
    !unverified &&
    line.replaces &&
    !records.some(
      (entry) => entry.type === "principle_retired" && entry.principle_id === line.replaces
    )
  ) {
    await stop();
    await ledger.append(
      newEntry({
        ...actorFields(),
        type: "principle_retired",
        project: line.project,
        principle_id: line.replaces,
        replaced_by: line.id,
        reason: "replaced",
        link,
      })
    );
  }
  if (line.destination === "report" && !unverified)
    return { principle: line.id, destination: "report" };
  const reviewId = reviewPrincipleId(line);
  const prior = latestPublication(records, reviewId);
  const verification = unverified ? { verification: "unverified" } : {};
  if (prior)
    return {
      principle: line.id,
      destination: prior.destination,
      link: prior.link,
      ...verification,
    };
  if (
    existing?.id === line.id &&
    !unverified &&
    !activePrincipleLines(records).some((entry) => entry.id === line.id)
  )
    return { skipped: true, reason: "lesson_inactive", principle: line.id };
  const plan = unverified
    ? undefined
    : await planPublication(config, ledger, records, answer, line, stop);
  const target = plan?.target as Destination | undefined;
  if (target?.kind === "report") return { principle: line.id, destination: "report" };
  if (!unverified && !target) throw new Error("The learned principle has no publication target");
  const lesson: Lesson = {
    id: String(plan?.publication_id ?? answer.id),
    project: String(answer.project),
    issue: sourceIssue(config, answer),
    owner: config.owner,
    line: String(line.line),
    previousLine: answerText(plan?.previous_line),
    answerLinks: line.answer_links as string[],
    answerLink: link,
  };
  const receipt =
    plan && target
      ? target.kind === "github"
        ? await publishPlannedGitHub(ledger, records, line, plan, target, lesson, stop)
        : await publishDirect(
            target,
            lesson,
            stop,
            recordReviewIntent(ledger, plan),
            fileReviewJournal(ledger, line)
          )
      : await publishUnverifiedReview(
          lesson,
          stop,
          (parent, ref, ...request) => {
            const reviewPlan = newEntry({
              ...actorFields(),
              type: "principle_target",
              project: line.project,
              principle_id: reviewId,
              publication_id: lesson.id,
              target: { kind: "document", ref },
            });
            return recordReviewIntent(ledger, reviewPlan)(parent, ref, ...request);
          },
          fileReviewJournal(ledger, { id: reviewId, project: line.project })
        );
  if (!receipt) return { skipped: true, reason: "lesson_inactive", principle: line.id };
  const destination = receipt.destination.kind;
  if (destination === "document" && "ownerReverted" in receipt && receipt.ownerReverted) {
    await requireLearningLive(config, ledger);
    await ledger.append(
      newEntry({
        ...actorFields(),
        type: "principle_retired",
        project: line.project,
        principle_id: line.id,
        reason: "owner_reverted_document",
        link: receipt.link,
      })
    );
  }
  await ledger.append(
    newEntry({
      ...actorFields(),
      project: answer.project,
      type: "principle_update",
      principle_id: reviewId,
      destination,
      receipt: Object.fromEntries(
        Object.entries(receipt).filter(([, value]) => value !== undefined)
      ),
      link: receipt.link,
      review_ask: "reviewAsk" in receipt ? receipt.reviewAsk : undefined,
    })
  );
  return { principle: line.id, destination, link: receipt.link, ...verification };
}
