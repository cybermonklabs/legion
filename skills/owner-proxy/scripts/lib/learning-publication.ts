import { isDeepStrictEqual } from "node:util";
import type { Principles, ProxyConfig } from "./config.ts";
import { newEntry, type ProxyEntry } from "./entry.ts";
import { asObject, stringsField } from "./json.ts";
import {
  latestPublicationTarget as latestTarget,
  recordClosedLessons,
} from "./learning-closed-pull.ts";
import {
  type GitHubReceipt,
  githubLessonLine,
  publishGitHub,
  UnpublishedOnClosedPull,
} from "./learning-github.ts";
import { architecturePaths } from "./learning-github-api.ts";
import { findLearningPull } from "./learning-github-review.ts";
import { actorFields, latestPublication } from "./learning-ledger.ts";
import { chooseArchitecture, learningDestination } from "./learning-plan.ts";
import { answerText } from "./learning-records.ts";
import type { Destination, GitHubDestination, Lesson } from "./learning-types.ts";
import type { Ledger } from "./ledger.ts";

type Stop = () => Promise<void>;

async function appendTarget(
  ledger: Ledger,
  line: ProxyEntry,
  target: Destination,
  publicationId: string,
  previousLine: unknown,
  stop: Stop
) {
  await stop();
  return ledger.append(
    newEntry({
      ...actorFields(),
      type: "principle_target",
      project: line.project,
      principle_id: line.id,
      publication_id: publicationId,
      target,
      file_transaction: target.kind === "file" ? true : undefined,
      previous_line: previousLine,
    })
  );
}

export async function planPublication(
  config: ProxyConfig,
  ledger: Ledger,
  records: readonly ProxyEntry[],
  answer: ProxyEntry,
  line: ProxyEntry,
  stop: Stop
) {
  const existing = latestTarget(records, line.id);
  if (existing) return existing;
  if (line.target) return line;
  const principles = line.principles as Principles | undefined;
  let target: Destination =
    (line.intended_target as Destination | undefined) ??
    (await learningDestination(config, answer, principles));
  const previous = records.find((entry) => entry.id === line.replaces);
  const publication = previous && latestPublication(records, previous.id);
  const receipt = asObject(publication?.receipt);
  let publicationId = answer.id;
  let previousTarget = receipt?.destination;
  let previousLine = answerText(receipt?.publishedLine);
  if (target.kind === "github") {
    let selected: string | undefined;
    let pending: string | undefined;
    const examined = new Set<string>();
    for (const entry of records.toReversed()) {
      const replaces = entry.id === line.replaces;
      if (
        entry.type !== "principle_line" ||
        entry.id === line.id ||
        entry.project !== line.project ||
        (!replaces && entry.answer_kind !== line.answer_kind)
      )
        continue;
      const planned = latestTarget(records, entry.id) ?? entry;
      const saved = planned.target as Destination | undefined;
      const id = answerText(planned.publication_id);
      if (
        saved?.kind !== "github" ||
        !id ||
        saved.repo.toLowerCase() !== target.repo.toLowerCase() ||
        (principles?.path ? saved.path !== target.path : Boolean(entry.principles))
      )
        continue;
      if (replaces) {
        previousTarget = saved;
        previousLine ??= githubLessonLine({
          line: String(entry.line),
          answerLinks: stringsField(entry, "answer_links"),
        });
      }
      if ((selected && !replaces) || examined.has(id)) continue;
      examined.add(id);
      const pull = await findLearningPull(saved.repo, id, config.owner);
      if (pull?.state === "closed") {
        await recordClosedLessons(ledger, records, saved.repo, id, pull, config.owner, stop);
      } else if (pull && (!selected || replaces)) {
        selected = id;
      } else if (!pull && !pending && !latestPublication(records, entry.id)) {
        pending = id;
      }
    }
    publicationId = selected ?? pending ?? publicationId;
    const savedTarget = asObject(previousTarget);
    if (
      savedTarget?.kind === "github" &&
      answerText(savedTarget.repo)?.toLowerCase() === target.repo.toLowerCase() &&
      (principles?.path ? savedTarget.path === target.path : !previous?.principles)
    ) {
      target = previousTarget as GitHubDestination;
    } else if (!principles?.path) {
      const paths = await architecturePaths(target.repo);
      target = { ...target, path: await chooseArchitecture(config, answer, line.line, paths) };
    }
  }
  return appendTarget(
    ledger,
    line,
    target,
    publicationId,
    isDeepStrictEqual(previousTarget, target) ? previousLine : undefined,
    stop
  );
}

export async function publishPlannedGitHub(
  ledger: Ledger,
  records: readonly ProxyEntry[],
  line: ProxyEntry,
  plan: ProxyEntry,
  destination: GitHubDestination,
  lesson: Lesson,
  stop: Stop
): Promise<GitHubReceipt> {
  try {
    return await publishGitHub(destination, lesson, stop);
  } catch (error) {
    if (!(error instanceof UnpublishedOnClosedPull)) throw error;
    const closed = await findLearningPull(destination.repo, lesson.id, lesson.owner);
    if (closed?.number === error.number && closed.state === "closed") {
      await recordClosedLessons(
        ledger,
        records,
        destination.repo,
        lesson.id,
        closed,
        lesson.owner,
        stop
      );
    }
    const answerId = String(line.answer_id);
    const usedAnswerId =
      lesson.id === answerId ||
      records.some(
        (entry) =>
          entry.type === "principle_target" &&
          entry.principle_id === line.id &&
          entry.publication_id === answerId
      );
    const publicationId = usedAnswerId ? plan.id : answerId;
    await appendTarget(ledger, line, destination, publicationId, plan.previous_line, stop);
    return publishGitHub(destination, { ...lesson, id: publicationId }, stop);
  }
}
