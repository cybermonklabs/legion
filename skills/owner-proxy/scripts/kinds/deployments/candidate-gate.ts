import { field, stringField } from "../../lib/json.ts";
import type { Evidence } from "../../lib/judge-stages.ts";
import {
  type DeploymentReads,
  environmentOf,
  instant,
  pendingEnvironments,
  pendingGate,
  positiveId,
  type Run,
  rows,
} from "./api.ts";

async function approvalState(
  api: DeploymentReads,
  run: Run,
  environmentId: number
): Promise<{ evidence: Evidence[] } | "none" | { reason: string }> {
  const endpoint = `/actions/runs/${run.id}/approvals?per_page=100`;
  const history = await api.pages(endpoint);
  const observedAt = new Date().toISOString();
  const decisions = history.filter((review) =>
    rows(review.environments, "deployment review environments").some(
      (env) => environmentOf(env).id === environmentId
    )
  );
  if (decisions.some(({ state }) => state !== "approved" && state !== "rejected"))
    return { reason: "unreadable approval evidence: GitHub did not identify an approval decision" };
  if (!decisions.some(({ state }) => state === "approved")) return "none";
  if (decisions.some(({ state }) => state !== "approved"))
    return {
      reason:
        "unreadable approval evidence: GitHub returned conflicting approval decisions for the newer environment",
    };
  if (run.attempt !== 1)
    return {
      reason: "unreadable approval evidence: GitHub did not bind approval to the newer run attempt",
    };
  return {
    evidence: decisions.map((review) => {
      const login = stringField(review.user, "login");
      const id = positiveId(field(review.user, "id"));
      const actor = /^[a-z\d-]+(?:\[bot\])?$/i.test(login)
        ? login
        : id
          ? `GitHub user ${id}`
          : "an unreported approver";
      const acceptedAt = instant(review.submitted_at);
      const time = acceptedAt
        ? `at ${acceptedAt}`
        : `(decision time unavailable, observed at ${observedAt})`;
      return {
        link: `https://api.github.com${api.path(endpoint)}`,
        quote: `GitHub recorded approval by ${actor} ${time} for run ${run.id}, attempt ${run.attempt}, environment ${environmentId}.`,
      };
    }),
  };
}

type CandidateGate =
  | { state: "waiting"; eligible: boolean }
  | { state: "approved"; evidence: Evidence[] }
  | { state: "unknown"; reason: string; waiting: boolean };

export function unreadable(evidence: string, error: unknown): string {
  return `unreadable ${evidence}: ${error instanceof Error ? error.message : String(error)}`;
}

export async function candidateGate(
  api: DeploymentReads,
  run: Run,
  gate: { id: number; name: string }
): Promise<CandidateGate | undefined> {
  if (run.status === "waiting") {
    try {
      const pending = pendingGate(await pendingEnvironments(api, run.id), gate);
      if (pending) return { state: "waiting", eligible: pending.owned && pending.eligible };
    } catch (error) {
      return {
        state: "unknown",
        waiting: true,
        reason: unreadable("pending gate evidence", error),
      };
    }
  }
  try {
    const approval = await approvalState(api, run, gate.id);
    if (approval === "none") return undefined;
    if ("evidence" in approval) return { state: "approved", evidence: approval.evidence };
    return { state: "unknown", waiting: false, reason: approval.reason };
  } catch (error) {
    return { state: "unknown", waiting: false, reason: unreadable("approval evidence", error) };
  }
}
