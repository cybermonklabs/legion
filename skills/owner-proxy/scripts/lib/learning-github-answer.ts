import { isDeepStrictEqual } from "node:util";
import type { JsonValue } from "../kinds/registry.ts";
import { effectiveMode, type ProxyConfig } from "./config.ts";
import { newEntry, type ProxyEntry } from "./entry.ts";
import { asObject } from "./json.ts";
import { UnreadableDispatchFact } from "./judge-read-failures.ts";
import { hasProxyAttribution } from "./judge-verdict.ts";
import { stopIsCurrent } from "./judge-work.ts";
import { dailyReadKey, readDailyFact } from "./learning-daily-history-read.ts";
import { deploymentAnswerLink, observeDeploymentLearning } from "./learning-deployment.ts";
import { github } from "./learning-github-api.ts";
import { isSelectedSample, type LearningSamples, readLearningSamples } from "./learning-samples.ts";
import { coverHadStopped, type DecisionInterval } from "./learning-times.ts";
import type { Ledger } from "./ledger.ts";

export { coverHadStopped } from "./learning-times.ts";

export interface GitHubOwnerDecision {
  kind: "code_owner_reviews" | "deployments";
  item: string;
  project: string;
  revision: NonNullable<ProxyEntry["revision"]>;
  login: string;
  action: string;
  link: string;
  at: string;
  body: string;
  proxyAct: boolean;
  interval?: DecisionInterval;
  sourceEntry?: string;
  auditReceipt?: string;
  coverCutoffAt?: string;
}

function actionFor(kind: GitHubOwnerDecision["kind"], action: string): string {
  const normalized = action
    .toLowerCase()
    .replace(/^approve$/, "approved")
    .replace(/^request[ _]changes$/, "changes_requested");
  return kind === "deployments" && normalized === "reject" ? "rejected" : normalized;
}

export async function recordGitHubLearning(
  config: ProxyConfig,
  ledger: Ledger,
  decision: GitHubOwnerDecision,
  sampling?: LearningSamples
) {
  if (decision.proxyAct || decision.login.toLowerCase() !== config.owner.github.toLowerCase())
    return;
  if (
    (decision.kind !== "deployments" ||
      decision.link !== deploymentAnswerLink(decision.item, decision.revision)) &&
    !decision.link.startsWith(`${decision.item}#`) &&
    !decision.link.startsWith(`${decision.item}/`) &&
    decision.link !== decision.item
  )
    return;
  const records = await ledger.readDays();
  const mode = effectiveMode(config, records, decision.kind, decision.project);
  if (mode === "off" || stopIsCurrent(records)) return;
  const eventAt = Date.parse(decision.at);
  if (
    !Number.isFinite(eventAt) ||
    records.some(
      (entry) =>
        (entry.type === "owner_answer" && entry.link === decision.link) ||
        (entry.type === "principle_update" &&
          entry.destination === "github" &&
          typeof entry.link === "string" &&
          entry.link.toLowerCase() === decision.item.toLowerCase())
    )
  )
    return;
  if (!coverHadStopped(records, decision)) return;
  const sameItem = records.filter(
    (entry) =>
      entry.kind === decision.kind &&
      entry.item === decision.item &&
      isDeepStrictEqual(entry.revision, decision.revision)
  );
  const upper = decision.interval?.upper;
  if (
    upper !== undefined &&
    sameItem.some(
      (entry) =>
        ["verdict", "sending", "sent", "confirmed", "unknown"].includes(entry.type) &&
        Date.parse(entry.at) > eventAt &&
        Date.parse(entry.at) <= Date.parse(upper)
    )
  )
    return;
  const earlier = sameItem.filter((entry) => Date.parse(entry.at) <= eventAt);
  const verdict = earlier.findLast((entry) => entry.type === "verdict");
  const confirmed = earlier.findLast((entry) => entry.type === "confirmed");
  const proposal =
    typeof verdict?.action === "string" ? actionFor(decision.kind, verdict.action) : undefined;
  const action = actionFor(decision.kind, decision.action);
  const priorLink = confirmed?.link ?? confirmed?.act_link;
  if (
    priorLink === decision.link ||
    (confirmed && (typeof priorLink !== "string" || !proposal || proposal === action))
  )
    return;
  if (
    !confirmed &&
    isSelectedSample(
      sampling ?? (await readLearningSamples(config, [])),
      decision.kind,
      decision.item,
      decision.revision as JsonValue
    )
  )
    return;
  const trigger = confirmed ? "correction" : "direct";
  const session =
    process.env.OMP_SESSION_ID ??
    process.env.ENVOY_SESSION_ID ??
    process.env.CLAUDE_CODE_SESSION_ID;
  if (!session) throw new Error("GitHub owner attribution needs an observing agent session");
  return ledger.append(
    newEntry({
      type: "owner_answer",
      kind: decision.kind,
      item: decision.item,
      mode,
      state: "final",
      project: decision.project,
      revision: decision.revision,
      actor: `person:${config.owner.email.toLowerCase()}`,
      session,
      source: "github",
      answered_at: decision.interval ? undefined : new Date(eventAt).toISOString(),
      observed_at: decision.interval?.upper,
      decision_interval: decision.interval,
      source_entry: decision.sourceEntry,
      audit_receipt: decision.auditReceipt,
      cover_cutoff_at: decision.coverCutoffAt,
      link: decision.link,
      answer: decision.body.trim() || decision.action,
      trigger,
      corrects: confirmed?.id,
    })
  );
}

export async function observeGitHubLearning(
  config: ProxyConfig,
  ledger: Ledger,
  records: ProxyEntry[],
  onReviewError?: (entry: ProxyEntry, error: unknown) => void | Promise<void>,
  sampling?: LearningSamples
) {
  await observeDeploymentLearning(config, ledger, records, (config, ledger, decision) =>
    recordGitHubLearning(config, ledger, decision, sampling)
  );
  const found = records.filter(
    (entry) => entry.type === "decision_observed" && entry.kind === "code_owner_reviews"
  );
  if (!found.length) return;
  for (const entry of found) {
    const decision = asObject(entry.decision);
    const receipt = decision?.receipt;
    const at = decision?.at;
    const head = entry.revision;
    if (
      !entry.project ||
      !entry.item ||
      typeof receipt !== "string" ||
      typeof at !== "string" ||
      typeof head !== "string"
    )
      continue;
    if (
      records.some(
        (row) =>
          row.link === receipt &&
          (row.type === "owner_answer" ||
            (row.type === "confirmed" &&
              row.kind === "code_owner_reviews" &&
              row.item === entry.item &&
              row.revision === head))
      ) ||
      effectiveMode(config, records, "code_owner_reviews", entry.project) === "off" ||
      !coverHadStopped(records, { kind: "code_owner_reviews", project: entry.project, at })
    )
      continue;
    const match =
      /^https:\/\/github\.com\/([a-z\d_.-]+\/[a-z\d_.-]+)\/pull\/([1-9]\d*)#pullrequestreview-([1-9]\d*)$/i.exec(
        receipt
      );
    if (!match || receipt.split("#")[0] !== entry.item) continue;
    const path = `repos/${match[1]}/pulls/${match[2]}/reviews/${match[3]}`;
    const read = `GitHub GET ${path}`;
    const failureKey = dailyReadKey(config.owner.email.toLowerCase(), entry.item, head, read);
    if (
      records.some((row) => row.verdict === "cannot_judge" && row.failure_key === failureKey) &&
      records.some((row) => row.type === "report" && row.failure_key === failureKey)
    )
      continue;
    let review: { login: string; action: "APPROVED" | "CHANGES_REQUESTED"; body: string };
    try {
      review = await readDailyFact(
        config,
        {
          kind: entry.kind,
          item: entry.item,
          project: entry.project,
          revision: head,
          arrived: entry.arrived ?? null,
        },
        read,
        async () => {
          const result = asObject(await github(path));
          const login = asObject(result?.user)?.login;
          const action = result?.state;
          if (
            result?.html_url !== receipt ||
            result.commit_id !== head ||
            typeof result.submitted_at !== "string" ||
            Date.parse(result.submitted_at) !== Date.parse(at) ||
            typeof login !== "string" ||
            (action !== "APPROVED" && action !== "CHANGES_REQUESTED")
          )
            throw new UnreadableDispatchFact(`${read} did not return the requested review`);
          return { login, action, body: typeof result.body === "string" ? result.body : "" };
        }
      );
    } catch (error) {
      if (!onReviewError) throw error;
      await onReviewError(entry, error);
      continue;
    }
    const answer = await recordGitHubLearning(
      config,
      ledger,
      {
        kind: "code_owner_reviews",
        item: entry.item,
        project: entry.project,
        revision: head,
        login: review.login,
        action: review.action,
        link: receipt,
        at,
        body: review.body,
        proxyAct: hasProxyAttribution(review.body),
      },
      sampling
    );
    if (answer) records.push(answer);
  }
}
