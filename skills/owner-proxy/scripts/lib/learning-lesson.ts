import { principleRepositories } from "./active-principles.ts";
import type { ProxyConfig } from "./config.ts";
import { newEntry, type ProxyEntry } from "./entry.ts";
import { reportUsingLedger } from "./failure-report.ts";
import { asObject } from "./json.ts";
import { recoverRejectedGitHubAnswer } from "./learning-closed-pull.ts";
import {
  actorFields,
  latestPublication,
  learningVerificationKey,
  requireLearningLive,
  retryableLearningVerification,
  reviewPrincipleId,
} from "./learning-ledger.ts";
import { draftLearning, learningDestination } from "./learning-plan.ts";
import { activePrincipleLines } from "./learning-records.ts";
import { learningWebLink } from "./learning-web-link.ts";
import type { Ledger } from "./ledger.ts";

export async function reportUnverifiedLesson(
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

export async function recordLesson(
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
