import { isDeepStrictEqual } from "node:util";
import { effectiveMode, type ProxyConfig } from "./config.ts";
import { newEntry, type ProxyEntry } from "./entry.ts";
import { proxySession } from "./failure-report.ts";
import { asObject } from "./json.ts";
import { hasProxyAttribution } from "./judge-verdict.ts";
import type { GitHubOwnerDecision } from "./learning-github-answer.ts";
import { coverCutoff, decisionInterval } from "./learning-times.ts";
import type { Ledger } from "./ledger.ts";

const deploymentReversal = /\r?\n\r?\nThe owner's proxy rejects this superseded deployment\.\s*$/;

export function deploymentAnswerLink(item: string, revision: unknown): string | undefined {
  const match =
    /^(https:\/\/github\.com\/[\w.-]+\/[\w.-]+\/actions\/runs\/([1-9]\d*))#environment-([1-9]\d*)$/i.exec(
      item
    );
  const proof = asObject(revision);
  const attempt = proof?.run_attempt;
  if (
    !match ||
    Number(match[2]) !== proof?.run_id ||
    Number(match[3]) !== proof?.environment_id ||
    typeof attempt !== "number" ||
    !Number.isSafeInteger(attempt) ||
    attempt < 1
  )
    return;
  return `${match[1]}/attempts/${attempt}#environment-${match[3]}`;
}

export async function observeDeploymentLearning(
  config: ProxyConfig,
  ledger: Ledger,
  records: ProxyEntry[],
  record: (
    config: ProxyConfig,
    ledger: Ledger,
    decision: GitHubOwnerDecision
  ) => Promise<ProxyEntry | undefined>
) {
  for (const entry of records.filter(
    (row) => row.type === "decision_observed" && row.kind === "deployments"
  )) {
    const { item, project, revision } = entry;
    const source = asObject(entry.decision);
    if (
      !item ||
      !project ||
      !revision ||
      source?.item !== item ||
      source.project !== project ||
      source.kind !== "deployments" ||
      !isDeepStrictEqual(source.revision, revision) ||
      effectiveMode(config, records, "deployments", project) === "off" ||
      records.some((row) => row.source_entry === entry.id)
    )
      continue;
    const link = deploymentAnswerLink(item, revision);
    const { at, reviewer, outcome, audit_receipt } = source;
    const interval = decisionInterval(source.interval);
    if (
      !link ||
      typeof at !== "string" ||
      !Number.isFinite(Date.parse(at)) ||
      typeof reviewer !== "string" ||
      reviewer.toLowerCase() !== config.owner.github.toLowerCase() ||
      (outcome !== "approved" && outcome !== "rejected") ||
      (source.interval !== undefined &&
        (!interval || Date.parse(interval.lower) !== Date.parse(at))) ||
      (!interval && (typeof audit_receipt !== "string" || !audit_receipt.trim()))
    )
      continue;
    const body = typeof source.body === "string" ? source.body : "";
    const decision: GitHubOwnerDecision = {
      kind: "deployments",
      item,
      project,
      revision,
      login: reviewer,
      action: outcome,
      link,
      at,
      body,
      interval,
      sourceEntry: entry.id,
      auditReceipt: typeof audit_receipt === "string" ? audit_receipt : undefined,
      proxyAct:
        source.proxy_act === true || hasProxyAttribution(body.replace(deploymentReversal, "")),
    };
    if (decision.proxyAct) continue;
    const cutoff = coverCutoff(records, decision);
    if (cutoff === undefined) continue;
    const coverCutoffAt = new Date(cutoff).toISOString();
    if (Date.parse(at) <= cutoff) {
      if (interval && Date.parse(interval.upper) >= cutoff) {
        const session = proxySession();
        records.push(
          await ledger.append(
            newEntry({
              session,
              actor: `agent:${session}`,
              type: "learning_attribution",
              kind: "deployments",
              project,
              source_entry: entry.id,
              link,
              reason: "cover_cutoff_straddled",
              cover_cutoff_at: coverCutoffAt,
              decision_interval: interval,
            })
          )
        );
      }
      continue;
    }
    const answer = await record(config, ledger, { ...decision, coverCutoffAt });
    if (answer) records.push(answer);
  }
}
