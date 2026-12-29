import { isDeepStrictEqual } from "node:util";
import { newEntry, type ProxyEntry } from "./entry.ts";
import { asObject, stringsField } from "./json.ts";
import { checkGitHub, type GitHubReceipt, readPublishedGitHubLesson } from "./learning-github.ts";
import { findLearningPull, type LearningPull } from "./learning-github-review.ts";
import { actorFields, latestPublication } from "./learning-ledger.ts";
import { answerText } from "./learning-records.ts";
import type { GitHubDestination, Owner } from "./learning-types.ts";
import type { Ledger } from "./ledger.ts";

type Stop = () => Promise<void>;

export function latestPublicationTarget(records: readonly ProxyEntry[], id: string) {
  return records.findLast(
    (entry) => entry.type === "principle_target" && entry.principle_id === id
  );
}

export async function recordClosedLessons(
  ledger: Ledger,
  records: readonly ProxyEntry[],
  repo: string,
  publicationId: string,
  pull: LearningPull,
  owner: Owner,
  stop: Stop
) {
  let recorded = false;
  for (const line of records) {
    if (
      line.type !== "principle_line" ||
      records.some(
        (entry) =>
          entry.type === "principle_retired" &&
          entry.principle_id === line.id &&
          entry.reason === "owner_rejected_pull_request"
      )
    )
      continue;
    const plan = latestPublicationTarget(records, line.id) ?? line;
    const destination = asObject(plan.target);
    if (
      plan.publication_id !== publicationId ||
      destination?.kind !== "github" ||
      typeof destination.repo !== "string" ||
      destination.repo.toLowerCase() !== repo.toLowerCase() ||
      typeof destination.path !== "string"
    )
      continue;
    const target: GitHubDestination = {
      kind: "github",
      repo: destination.repo,
      path: destination.path,
    };
    const saved = asObject(latestPublication(records, line.id)?.receipt);
    const answerLink = answerText(line.answer_link);
    const receipt = saved
      ? saved.number === pull.number && isDeepStrictEqual(saved.destination, target)
        ? (saved as unknown as GitHubReceipt)
        : undefined
      : answerLink &&
        (await readPublishedGitHubLesson(target, pull, {
          line: String(line.line),
          answerLink,
          answerLinks: stringsField(line, "answer_links"),
          previousLine: answerText(plan.previous_line),
        }));
    if (!receipt) continue;
    const review = await checkGitHub(receipt, owner);
    if (review.state !== "retired" || review.reason !== "owner_rejected_pull_request") continue;
    await stop();
    if (!saved)
      await ledger.append(
        newEntry({
          ...actorFields(),
          type: "principle_update",
          project: line.project,
          principle_id: line.id,
          destination: "github",
          receipt,
          link: receipt.link,
        })
      );
    await ledger.append(
      newEntry({
        ...actorFields(),
        type: "principle_retired",
        project: line.project,
        principle_id: line.id,
        reason: review.reason,
        link: receipt.link,
      })
    );
    recorded = true;
  }
  return recorded;
}

export async function recoverRejectedGitHubAnswer(
  ledger: Ledger,
  records: readonly ProxyEntry[],
  answer: ProxyEntry,
  owner: Owner,
  stop: Stop
) {
  const visited = new Set<string>();
  for (const line of records) {
    if (
      line.type !== "principle_line" ||
      line.project !== answer.project ||
      line.answer_kind !== answer.kind ||
      line.answer_link !== answer.link ||
      records.some(
        (entry) =>
          entry.type === "principle_retired" &&
          entry.principle_id === line.id &&
          entry.reason === "owner_rejected_pull_request"
      )
    )
      continue;
    const plan = latestPublicationTarget(records, line.id) ?? line;
    const target = asObject(plan.target);
    const id = answerText(plan.publication_id);
    if (
      target?.kind !== "github" ||
      typeof target.repo !== "string" ||
      typeof target.path !== "string" ||
      !id ||
      visited.has(id)
    )
      continue;
    visited.add(id);
    const pull = await findLearningPull(target.repo, id, owner);
    if (
      pull?.state === "closed" &&
      (await recordClosedLessons(ledger, records, target.repo, id, pull, owner, stop))
    )
      return true;
  }
  return false;
}
