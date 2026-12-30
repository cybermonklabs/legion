import { principleRepositories } from "./active-principles.ts";
import type { ProxyConfig } from "./config.ts";
import { newEntry, type ProxyEntry } from "./entry.ts";
import { reportUsingLedger } from "./failure-report.ts";
import { asObject } from "./json.ts";
import { recoverRejectedGitHubAnswer } from "./learning-closed-pull.ts";
import { publishDirect, publishUnverifiedReview } from "./learning-direct.ts";
import {
  actorFields,
  fileReviewJournal,
  latestPublication,
  learningVerificationKey,
  requireLearningLive,
  retryableLearningVerification,
  reviewPrincipleId,
} from "./learning-ledger.ts";
import { draftLearning, learningDestination, sourceIssue } from "./learning-plan.ts";
import { planPublication, publishPlannedGitHub } from "./learning-publication.ts";
import { activePrincipleLines, answerText, learningAnswer } from "./learning-records.ts";
import { recordReviewIntent } from "./learning-review-ask.ts";
import type { Destination, Lesson } from "./learning-types.ts";
import { learningWebLink } from "./learning-web-link.ts";
import type { Ledger } from "./ledger.ts";

async function reportUnverifiedLesson(
  config: ProxyConfig,
  ledger: Ledger,
  records: readonly ProxyEntry[],
  answer: ProxyEntry,
  line: ProxyEntry
) {
  const at = new Date().toISOString();
  const key = learningVerificationKey(line);
  const retryable = retryableLearningVerification(line);
  if (
    records.some(
      (row) =>
        row.type === "report" &&
        row.failure_key === key &&
        (!retryable || row.at.slice(0, 10) === at.slice(0, 10))
    )
  )
    return;
  const message = retryable
    ? "The proposed principle remains unverified after retrying the owner's answer."
    : "The verifier's rejection is final for this proposed principle.";
  await requireLearningLive(config, ledger, line);
  const result = await reportUsingLedger(
    config,
    { type: "learning_unverified", key, at, kind: answer.kind, item: answer.item, message },
    undefined,
    ledger
  );
  if (!result.locallyRecorded && !result.ownerDelivered)
    throw new Error(
      result.errors.join("\n") || "The failed learning verification was not reported"
    );
}

async function recordLesson(
  config: ProxyConfig,
  ledger: Ledger,
  records: ProxyEntry[],
  answer: ProxyEntry,
  pending?: ProxyEntry
) {
  const scope = { project: answer.project, answer_kind: answer.kind };
  const live = { ...answer, ...scope };
  if (
    await recoverRejectedGitHubAnswer(ledger, records, answer, config.owner, async () => {
      await requireLearningLive(config, ledger, live);
    })
  )
    records = await ledger.readDays();
  const principles = config.projects[answer.project ?? ""]?.principles ?? config.principles;
  const target = await learningDestination(config, answer, principles);
  const repository = target.kind === "github" ? target.repo.toLowerCase() : undefined;
  const repositoryFor = principleRepositories(records);
  const sameScope = (entry: ProxyEntry) =>
    entry.project === answer.project && repositoryFor(entry) === repository;
  const active = activePrincipleLines(records).filter(sameScope);
  const sameAnswer = (entry: ProxyEntry) => {
    if (entry.answer_id === answer.id) return true;
    const publication = latestPublication(records, entry.id);
    if (publication?.destination === "github") {
      const receipt = asObject(publication.receipt);
      if (Array.isArray(receipt?.answerLinks)) return receipt.answerLinks.includes(answer.link);
      if (typeof receipt?.publishedLine === "string")
        return receipt.publishedLine.includes(
          `[Owner answer](${learningWebLink(String(answer.link))})`
        );
    }
    return Array.isArray(entry.answer_links) && entry.answer_links.includes(answer.link);
  };
  const rejected = records.find(
    (entry) =>
      entry.type === "principle_line" &&
      sameScope(entry) &&
      sameAnswer(entry) &&
      records.some(
        (retired) =>
          retired.type === "principle_retired" &&
          retired.principle_id === entry.id &&
          retired.reason !== "replaced"
      )
  );
  if (rejected) {
    await requireLearningLive(config, ledger, live);
    return ledger.append(
      newEntry({
        ...actorFields(),
        type: "learning_skipped",
        answer_id: answer.id,
        reason: "owner_rejected_lesson",
        principle_id: rejected.id,
      })
    );
  }
  const draft = await draftLearning(
    config,
    answer,
    active,
    pending && {
      line: String(pending.line),
      replaces: active.find((entry) => entry.id === pending.proposed_replaces)?.id,
    }
  );
  if (pending && draft.verification === "retryable") {
    await reportUnverifiedLesson(config, ledger, records, answer, pending);
    return pending;
  }
  const supported = draft.verification === "supported";
  const previous = supported
    ? draft.replaces
      ? active.find((entry) => entry.id === draft.replaces)
      : active.find((entry) => entry.line === draft.line)
    : undefined;
  const earlierLinks = Array.isArray(previous?.answer_links) ? previous.answer_links : [];
  const answerLinks = [...new Set([...earlierLinks, answer.link])];
  await requireLearningLive(config, ledger, live);
  return ledger.append(
    newEntry({
      ...actorFields(),
      ...scope,
      type: "principle_line",
      line: draft.line,
      answer_id: answer.id,
      answer_link: answer.link,
      answer_links: answerLinks,
      answer_text: answer.answer,
      trigger: answer.trigger,
      destination: supported ? target.kind : "review",
      verification: supported ? "supported" : "unverified",
      verification_outcome: supported ? undefined : draft.verification,
      proposed_replaces: draft.verification === "retryable" ? draft.replaces : undefined,
      review_principle_id: !supported && pending ? reviewPrincipleId(pending) : undefined,
      intended_target: target,
      principles: target.kind === "report" ? undefined : principles,
      replaces: previous?.id,
    })
  );
}

export async function learnEntry(config: ProxyConfig, ledger: Ledger, id: string) {
  const records = await requireLearningLive(config, ledger);
  const answer = records.find((entry) => entry.id === id);
  if (!answer || !learningAnswer(answer, config.owner.email))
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
