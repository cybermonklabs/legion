import { effectiveMode, KINDS, loadConfig, type ProxyConfig } from "./config.ts";
import { newEntry, type ProxyEntry } from "./entry.ts";
import { proxySession } from "./failure-report.ts";
import { stopIsCurrent } from "./judge-work.ts";
import type { DirectReceipt } from "./learning-direct.ts";
import { checkDirect } from "./learning-direct-review.ts";
import { checkGitHub, type GitHubReceipt } from "./learning-github.ts";
import { activePrincipleLines } from "./learning-records.ts";
import type { ReviewState } from "./learning-types.ts";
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
    if (!publication?.receipt) continue;
    const kind = KINDS.find((value) => value === line.answer_kind);
    if (kind && effectiveMode(config, records, kind, line.project) === "off") continue;
    const stop = async () => {
      await requireLearningLive(config, ledger, line);
    };
    let review: ReviewState;
    try {
      review =
        publication.destination === "github"
          ? await checkGitHub(publication.receipt as GitHubReceipt, config.owner)
          : await checkDirect(publication.receipt as DirectReceipt, config.owner, stop);
    } catch (error) {
      if (!onReviewError) throw error;
      await onReviewError(publication, error);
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
            link: publication.link,
          })
        )
      );
    }
  }
}
