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

type DeploymentReplacement = DeploymentRef & { evidence?: readonly Evidence[] } & (
    | { confirmation: "approved" }
    | { confirmation: "waiting"; sourceRevision?: JsonValue }
    | { confirmation: "unconfirmed"; reason: string }
  );

export type Order =
  | { status: "newest"; unread?: readonly string[] }
  | {
      status: "unknown";
      reason: string;
      candidates?: readonly DeploymentCandidate[];
      unread?: readonly string[];
    }
  | {
      status: "newer";
      replacement: DeploymentReplacement;
      candidates?: readonly DeploymentCandidate[];
      unread?: readonly string[];
    };

export interface JudgedDeploymentJob {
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
  unusedReads?: readonly string[];
}

type SupersessionEvidence = DeploymentRef & {
  confirmation: DeploymentReplacement["confirmation"] | "unknown";
  reason: string;
  evidence?: readonly Evidence[];
};

export type DeploymentVerdict = JudgeVerdict & {
  depends_on?: DeploymentRef;
  supersession?: readonly SupersessionEvidence[];
};

function replacementReason(replacement: DeploymentReplacement): string {
  switch (replacement.confirmation) {
    case "approved":
      return "The newer run is approved";
    case "waiting":
      return "The newer run must first be confirmed approved";
    case "unconfirmed":
      return replacement.reason;
  }
}

export function deploymentSupersession(order: Order): SupersessionEvidence[] {
  if (order.status === "newest") return [];
  const fallback =
    order.status === "unknown" ? order.reason : "The newer run has not been confirmed approved";
  const candidates: SupersessionEvidence[] = (order.candidates ?? []).map((candidate) => ({
    ...candidate,
    confirmation: "unknown",
    reason: candidate.reason ?? fallback,
  }));
  if (order.status === "unknown") return candidates;
  const { item, revision, confirmation, evidence } = order.replacement;
  return [
    {
      item,
      revision,
      confirmation,
      reason: replacementReason(order.replacement),
      ...(evidence && { evidence }),
    },
    ...candidates,
  ];
}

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
  const unusedReads = replacement?.confirmation === "approved" ? facts.unusedReads : undefined;
  const excludedReads = Boolean(unusedReads?.length);
  const supersession = deploymentSupersession(order).filter(
    (record) => !excludedReads || record.confirmation === "approved"
  );
  const orderCitations = supersession.map(({ item, reason }) => ({ link: item, quote: reason }));
  if (
    replacement?.confirmation === "approved" ||
    (replacement?.confirmation === "waiting" &&
      comparison.status !== "incomplete" &&
      !supersession.some(({ confirmation }) => confirmation === "unknown"))
  ) {
    const { item, revision, evidence: replacementEvidence = [] } = replacement;
    const reason = replacementReason(replacement);
    return {
      verdict: "act",
      ...job,
      action: "reject",
      act_text: `The owner's proxy rejects this deployment because ${item} replaces it. ${reason}.`,
      evidence: [...(excludedReads ? [] : evidence), ...replacementEvidence, ...orderCitations],
      ...(unusedReads?.length && {
        reason: `The replacement rejection did not use these failed reads.\n${unusedReads.join("\n")}`,
      }),
      supersession,
      ...(replacement.confirmation === "waiting" && {
        depends_on: { item, revision: replacement.sourceRevision ?? revision },
      }),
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
    ...(supersession.length && { supersession }),
    evidence: [
      ...evidence,
      ...orderCitations,
      ...(comparison.status === "incomplete" || supersession.length === 0
        ? [{ link: subject.item, quote: reason }]
        : []),
    ],
  };
}
