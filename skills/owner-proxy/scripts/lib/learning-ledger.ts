import { effectiveMode, KINDS, loadConfig, type ProxyConfig } from "./config.ts";
import { newEntry, type ProxyEntry } from "./entry.ts";
import { proxySession } from "./failure-report.ts";
import { asObject, stringsField } from "./json.ts";
import { stopIsCurrent } from "./judge-work.ts";
import type { DirectReceipt } from "./learning-direct.ts";
import { checkDirect } from "./learning-direct-review.ts";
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

export async function requireLearningLive(config: ProxyConfig, ledger: Ledger, line?: ProxyEntry) {
  const records = await ledger.readDays();
  if (stopIsCurrent(records)) throw new Error("The owner proxy is stopped");
  const kind = KINDS.find((value) => value === line?.answer_kind);
  if (kind && effectiveMode(loadConfig(config.path), records, kind, line?.project) === "off") {
    throw new Error(`Learning is off for ${line?.project ?? "the owner"} ${kind}`);
  }
  return records;
}

function pendingFileReview(records: readonly ProxyEntry[], line: ProxyEntry) {
  const plan = records.findLast(
    (entry) =>
      entry.principle_id === line.id &&
      entry.type === "principle_target" &&
      learningReviewAskId(entry)
  );
  const target = asObject(plan?.target);
  const reviewAsk = answerText(plan?.review_ask);
  if (!plan || target?.kind !== "file" || typeof target.path !== "string" || !reviewAsk) return;
  const receipt: DirectReceipt = {
    destination: { kind: "file", path: target.path },
    publishedLine: renderLesson({
      line: String(line.line),
      answerLinks: stringsField(line, "answer_links"),
    }),
    previousLine: answerText(plan.previous_line),
    link: reviewAsk,
    reviewAsk,
  };
  return { plan, receipt };
}

export async function reconcileLearning(
  config: ProxyConfig,
  ledger: Ledger,
  records: ProxyEntry[],
  project?: string,
  onReviewError?: (entry: ProxyEntry, error: unknown) => void | Promise<void>
) {
  for (const line of activePrincipleLines(records)) {
    if (project !== undefined && line.project !== project) continue;
    const publication = latestPublication(records, line.id);
    const pending = publication?.receipt ? undefined : pendingFileReview(records, line);
    const receipt = publication?.receipt ?? pending?.receipt;
    const reviewed = pending?.plan ?? publication;
    if (!receipt || !reviewed) continue;
    const stop = async () => {
      await requireLearningLive(config, ledger);
    };
    let review: ReviewState;
    try {
      review =
        publication?.destination === "github" && !pending
          ? await checkGitHub(receipt as GitHubReceipt, config.owner)
          : await checkDirect(receipt as DirectReceipt, config.owner, stop);
    } catch (error) {
      if (!onReviewError) throw error;
      await onReviewError(reviewed, error);
      continue;
    }
    if (review.state === "retired") {
      await stop();
      records.push(
        await ledger.append(
          newEntry({
            ...actorFields(),
            type: "principle_retired",
            principle_id: line.id,
            project: line.project,
            reason: review.reason,
            link: pending?.receipt.link ?? publication?.link,
          })
        )
      );
    }
  }
}
