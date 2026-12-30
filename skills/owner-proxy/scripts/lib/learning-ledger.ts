import { effectiveMode, KINDS, loadConfig, type ProxyConfig } from "./config.ts";
import { newEntry, type ProxyEntry } from "./entry.ts";
import { proxySession } from "./failure-report.ts";
import { asObject, stringsField } from "./json.ts";
import { stopIsCurrent } from "./judge-work.ts";
import {
  type DirectReceipt,
  documentLessonReverted,
  documentLessonVersion,
  learningArtifact,
} from "./learning-direct.ts";
import { checkDirect } from "./learning-direct-review.ts";
import { restoreReviewedFile } from "./learning-file-review.ts";
import { checkGitHub, type GitHubReceipt } from "./learning-github.ts";
import { activePrincipleLines, answerText } from "./learning-records.ts";
import { learningReviewAskId } from "./learning-review-ref.ts";
import { type ReviewState, renderLesson } from "./learning-types.ts";
import type { Ledger } from "./ledger.ts";

export function actorFields() {
  const session = proxySession();
  return { kind: "proxy", session, actor: `agent:${session}` };
}

export function latestPublication(records: readonly ProxyEntry[], id: string) {
  return records.findLast(
    (entry) => entry.type === "principle_update" && entry.principle_id === id
  );
}

export function reviewPrincipleId(line: ProxyEntry): string {
  return answerText(line.review_principle_id) ?? line.id;
}

export function learningVerificationKey(line: ProxyEntry): string {
  return `learning-verification:${line.id}`;
}

export async function requireLearningLive(config: ProxyConfig, ledger: Ledger, line?: ProxyEntry) {
  const records = await ledger.readDays();
  if (stopIsCurrent(records)) throw new Error("The owner proxy is stopped");
  const kind = KINDS.find((value) => value === line?.answer_kind);
  if (kind && effectiveMode(loadConfig(config.path), records, kind, line?.project) === "off") {
    throw new Error(`Learning is off for ${line?.project ?? "the owner"} ${kind}`);
  }
  return records;
}

function pendingFileReceipt(plan: ProxyEntry, line: ProxyEntry): DirectReceipt | undefined {
  const target = asObject(plan.target);
  const reviewAsk = answerText(plan.review_ask);
  if (
    target?.kind !== "file" ||
    typeof target.path !== "string" ||
    !learningReviewAskId(plan) ||
    !reviewAsk
  )
    return;
  return {
    destination: { kind: "file", path: target.path },
    publishedLine: renderLesson({
      line: String(line.line),
      answerLinks: stringsField(line, "answer_links"),
    }),
    previousLine: answerText(plan.previous_line),
    link: reviewAsk,
    reviewAsk,
  };
}

async function checkPendingDirect(
  plan: ProxyEntry,
  line: ProxyEntry,
  owner: ProxyConfig["owner"],
  stop: () => Promise<void>
) {
  const file = pendingFileReceipt(plan, line);
  if (file) return { review: await checkDirect(file, owner, stop), link: file.link };
  const target = asObject(plan.target);
  if (target?.kind === "document" && typeof target.ref === "string") {
    const document = await learningArtifact(target.ref);
    const version = documentLessonVersion(document, String(plan.publication_id));
    if (version !== undefined) {
      const publishedLine = renderLesson({
        line: String(line.line),
        answerLinks: stringsField(line, "answer_links"),
      });
      const reverted = await documentLessonReverted(
        document,
        target.ref,
        version,
        publishedLine,
        owner
      );
      const review: ReviewState = reverted
        ? { state: "retired", reason: "owner_reverted_document" }
        : { state: "active" };
      return { review, link: `${target.ref}@v${version}` };
    }
  }
}

function restoredFilePrinciple(row: ProxyEntry) {
  if (
    row.type === "principle_file_restored" ||
    (row.type === "principle_retired" && row.file_restored === true) ||
    (row.type === "principle_update" &&
      row.destination === "file" &&
      asObject(row.receipt)?.ownerReverted === true)
  )
    return row.principle_id ?? row.line_id;
}

export async function reconcileLearning(
  config: ProxyConfig,
  ledger: Ledger,
  records: ProxyEntry[],
  project?: string,
  onReviewError?: (entry: ProxyEntry, error: unknown) => void | Promise<void>
) {
  const restored = new Set(records.map(restoredFilePrinciple));
  const reverted = new Set(
    records
      .filter((row) => row.type === "principle_retired" && row.reason === "owner_reverted_file")
      .map((row) => row.principle_id ?? row.line_id)
  );
  const revertedLines = records
    .filter(
      (line) => line.type === "principle_line" && reverted.has(line.id) && !restored.has(line.id)
    )
    .reverse();
  const stop = async () => {
    await requireLearningLive(config, ledger);
  };
  for (const line of [...revertedLines, ...activePrincipleLines(records)]) {
    if (project !== undefined && line.project !== project) continue;
    const publication = latestPublication(records, line.id);
    const plan = publication?.receipt
      ? undefined
      : records.findLast(
          (entry) =>
            entry.type === "principle_target" &&
            entry.principle_id === line.id &&
            (asObject(entry.target)?.kind === "document" || learningReviewAskId(entry))
        );
    const reviewed = plan ?? publication ?? (reverted.has(line.id) ? line : undefined);
    if (!reviewed) continue;
    let review: ReviewState | undefined;
    let link = publication?.link;
    try {
      if (reverted.has(line.id)) {
        const current = await requireLearningLive(config, ledger);
        if (current.some((row) => restoredFilePrinciple(row) === line.id)) continue;
        const receipt = plan
          ? pendingFileReceipt(plan, line)
          : (publication?.receipt as DirectReceipt | undefined);
        if (
          receipt?.destination?.kind !== "file" ||
          typeof receipt.destination.path !== "string" ||
          typeof receipt.publishedLine !== "string" ||
          !receipt.publishedLine ||
          (receipt.previousLine !== undefined && typeof receipt.previousLine !== "string")
        )
          throw new Error(
            "Cannot confirm the retired principle is absent without its file receipt"
          );
        await restoreReviewedFile(receipt.destination.path, receipt, stop);
        await stop();
        records.push(
          await ledger.append(
            newEntry({
              ...actorFields(),
              type: "principle_file_restored",
              project: line.project,
              principle_id: line.id,
              link: receipt.link,
            })
          )
        );
        continue;
      }
      if (plan) {
        const pending = await checkPendingDirect(plan, line, config.owner, stop);
        review = pending?.review;
        link = pending?.link;
      } else if (publication?.receipt) {
        review =
          publication.destination === "github"
            ? await checkGitHub(publication.receipt as GitHubReceipt, config.owner)
            : await checkDirect(publication.receipt as DirectReceipt, config.owner, stop);
      }
    } catch (error) {
      if (!onReviewError) throw error;
      await onReviewError(reviewed, error);
      continue;
    }
    if (review?.state === "retired") {
      await stop();
      records.push(
        await ledger.append(
          newEntry({
            ...actorFields(),
            type: "principle_retired",
            principle_id: line.id,
            project: line.project,
            reason: review.reason,
            file_restored:
              review.reason === "owner_reverted_file" &&
              publication?.destination === "file" &&
              publication.receipt
                ? true
                : undefined,
            link,
          })
        )
      );
    }
  }
}
