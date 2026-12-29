import type { Evidence, JudgeVerdict } from "../../lib/judge-stages.ts";
import type { JsonValue } from "../registry.ts";

export interface DeploymentRef {
  item: string;
  revision: JsonValue;
}

export type DeploymentCandidate = DeploymentRef & { reason?: string };

export type Preview = { artifact: string; link: string } & (
  | { status: "readable"; text: string; created?: string }
  | { status: "unreadable"; reason: string }
);

export type Comparison = { evidence: readonly Evidence[] } & (
  | { status: "covered" | "unreviewed" | "not_merged" }
  | { status: "incomplete"; reason: string }
);

export type Order =
  | { status: "newest" }
  | { status: "unknown"; reason: string; candidates?: readonly DeploymentCandidate[] }
  | {
      status: "newer";
      replacement: DeploymentRef &
        (
          | { confirmation: "waiting" | "approved"; evidence?: readonly Evidence[] }
          | { confirmation: "unconfirmed"; reason: string }
        );
    };

interface JudgedDeploymentJob {
  workflow_file: string;
  environment_id: number;
  environment: string;
  job_id: number;
  job_name: string;
}

export interface DeploymentFacts {
  subject: DeploymentRef;
  judgedJob?: JudgedDeploymentJob;
  preview: Preview;
  comparison: Comparison;
  order: Order;
}

export type DeploymentVerdict = JudgeVerdict & {
  depends_on?: DeploymentRef;
  judged_job?: JudgedDeploymentJob;
};

export function deploymentVerdict(facts: DeploymentFacts): DeploymentVerdict {
  const { subject, preview, comparison, order } = facts;
  const evidence = [...comparison.evidence];
  const job = facts.judgedJob === undefined ? {} : { judged_job: facts.judgedJob };
  if (preview.status === "unreadable") {
    const reason = `unreadable preview (${preview.artifact}): ${preview.reason}`;
    return {
      verdict: "cannot_judge",
      cannot_judge_reason: reason,
      evidence: [{ link: preview.link, quote: reason }],
    };
  }
  if (comparison.status === "unreviewed") {
    const changed = evidence[0];
    if (!changed) throw new Error("The deployment comparison did not name the unreviewed line");
    return {
      verdict: "act",
      ...job,
      action: "reject",
      evidence,
      act_text: `The owner's proxy rejects this deployment because the preview contains an unreviewed change: ${changed.quote}`,
    };
  }
  const replacement = order.status === "newer" ? order.replacement : undefined;
  if (
    replacement?.confirmation === "approved" ||
    (replacement?.confirmation === "waiting" && comparison.status !== "incomplete")
  ) {
    const { item, revision, confirmation, evidence: replacementEvidence = [] } = replacement;
    const waiting = confirmation === "waiting";
    const reason = waiting
      ? "The newer run must first be confirmed approved"
      : "The newer run is approved";
    return {
      verdict: "act",
      ...job,
      action: "reject",
      act_text: `The owner's proxy rejects this deployment because ${item} replaces it. ${reason}.`,
      evidence: [...evidence, ...replacementEvidence, { link: item, quote: reason }],
      ...(waiting && { depends_on: { item, revision } }),
    };
  }
  if (comparison.status === "covered" && order.status === "newest") {
    return {
      verdict: "act",
      ...job,
      action: "approve",
      evidence,
      act_text:
        "The owner's proxy approves this deployment. It is the newest waiting run of this job, its head is merged on the default branch, and the preview's changes match the reviewed files and lines.",
    };
  }
  const candidates: readonly DeploymentCandidate[] =
    order.status === "unknown" ? (order.candidates ?? []) : replacement ? [replacement] : [];
  const orderReason =
    order.status === "unknown"
      ? order.reason
      : replacement?.confirmation === "unconfirmed"
        ? replacement.reason
        : undefined;
  const reason =
    comparison.status === "incomplete" ? comparison.reason : (orderReason ?? "rule with no clause");
  return {
    verdict: "cannot_judge",
    cannot_judge_reason: reason,
    evidence: [
      ...evidence,
      ...candidates.map((candidate) => ({
        link: candidate.item,
        quote: candidate.reason ?? orderReason ?? "The newer run has not been confirmed approved",
      })),
      ...(comparison.status === "incomplete" || candidates.length === 0
        ? [{ link: subject.item, quote: reason }]
        : []),
    ],
  };
}
