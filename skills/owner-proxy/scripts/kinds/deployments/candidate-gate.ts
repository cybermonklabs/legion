import { type DeploymentReads, environmentOf, pendingEnvironments, type Run, rows } from "./api.ts";

async function approvalState(
  api: DeploymentReads,
  run: Run,
  environmentId: number
): Promise<"approved" | "none" | { reason: string }> {
  const history = await api.pages(`/actions/runs/${run.id}/approvals?per_page=100`);
  const decisions = history.filter((review) =>
    rows(review.environments, "deployment review environments").some(
      (env) => environmentOf(env).id === environmentId
    )
  );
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
  return "approved";
}

type CandidateGate =
  | { state: "waiting"; eligible: boolean }
  | { state: "approved" }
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
      const pending = (await pendingEnvironments(api, run.id)).find(
        ({ environment }) => environment.id === gate.id && environment.name === gate.name
      );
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
    if (approval === "approved") return { state: "approved" };
    return { state: "unknown", waiting: false, reason: approval.reason };
  } catch (error) {
    return { state: "unknown", waiting: false, reason: unreadable("approval evidence", error) };
  }
}
