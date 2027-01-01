import { asObject, field, stringField } from "../../lib/json.ts";
import type { Evidence } from "../../lib/judge-stages.ts";
import { githubReadError } from "../github/transport.ts";
import {
  type DeploymentReads,
  type Environment,
  instant,
  pendingEnvironments,
  pendingGate,
  positiveId,
  type Run,
} from "./api.ts";

type CandidateGate = { unread?: readonly string[] } & (
  | { state: "none" }
  | { state: "waiting"; eligible: boolean }
  | { state: "approved"; evidence: Evidence[] }
  | { state: "unknown"; reason: string; waiting: boolean }
);

function matchingDecision(
  review: Record<string, unknown>,
  gate: Environment,
  report: (message: string, affectsTarget: boolean) => void
): "approved" | "rejected" | undefined {
  if (!Array.isArray(review.environments)) {
    report("GitHub did not return deployment review environments as a list", true);
    return undefined;
  }
  const ids = new Set<number>();
  let unidentified = false;
  let matches = false;
  for (const [index, env] of review.environments.entries()) {
    const id = positiveId(field(env, "id"));
    if (id === undefined) {
      unidentified = true;
      report(`GitHub returned an invalid deployment environment at entry ${index + 1}`, true);
      continue;
    }
    ids.add(id);
    const isTarget = id === gate.id;
    const name = stringField(env, "name");
    if (!name) report(`GitHub returned an invalid deployment environment ${id}`, isTarget);
    else if (isTarget) {
      if (name === gate.name) matches = true;
      else report(`GitHub returned a conflicting deployment environment name for ID ${id}`, true);
    }
  }
  if (review.state !== "approved" && review.state !== "rejected") {
    const environments = [...ids].map((id) => `environment ${id}`).join(", ");
    const scope = environments ? ` for ${environments}` : "";
    report(
      `GitHub did not identify an approval decision${scope}`,
      unidentified || ids.has(gate.id)
    );
    return undefined;
  }
  return matches ? review.state : undefined;
}

async function approvalState(
  api: DeploymentReads,
  run: Run,
  gate: Environment
): Promise<CandidateGate> {
  const endpoint = `/actions/runs/${run.id}/approvals?per_page=100`;
  const approved: Record<string, unknown>[] = [];
  const unread: string[] = [];
  let rejected = false;
  let uncertainty: string | undefined;
  let reviewNumber = 0;
  const recordFailure = (where: string, error: unknown, affectsTarget: boolean) => {
    const reason = unreadable(`approval evidence for run ${run.id}${where}`, error);
    unread.push(reason);
    if (affectsTarget) uncertainty ??= reason;
  };
  try {
    for await (const { body, path } of api.paginate(endpoint)) {
      if (!Array.isArray(body)) {
        recordFailure(
          "",
          githubReadError(path, "did not return deployment reviews as a list"),
          true
        );
        continue;
      }
      for (const entry of body) {
        const where = `, review ${++reviewNumber}`;
        const review = asObject(entry);
        if (!review) {
          recordFailure(
            where,
            githubReadError(path, "returned an invalid deployment review entry"),
            true
          );
          continue;
        }
        const state = matchingDecision(review, gate, (message, affectsTarget) =>
          recordFailure(where, githubReadError(path, message), affectsTarget)
        );
        if (state === "approved") approved.push(review);
        if (state === "rejected") rejected = true;
      }
    }
  } catch (error) {
    recordFailure("", error, true);
  }
  const diagnostics = unread.length ? { unread } : {};
  const unknown = (reason: string): CandidateGate => ({
    state: "unknown",
    waiting: false,
    reason,
    ...diagnostics,
  });
  if (uncertainty) return unknown(uncertainty);
  if (!approved.length) return { state: "none", ...diagnostics };
  if (rejected)
    return unknown(
      "unreadable approval evidence: GitHub returned conflicting approval decisions for the newer environment"
    );
  if (run.attempt !== 1)
    return unknown(
      "unreadable approval evidence: GitHub did not bind approval to the newer run attempt"
    );
  const observedAt = new Date().toISOString();
  return {
    state: "approved",
    ...diagnostics,
    evidence: approved.map((review) => {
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
        quote: `GitHub recorded approval by ${actor} ${time} for run ${run.id}, attempt ${run.attempt}, environment ${gate.id}.`,
      };
    }),
  };
}

export function unreadable(evidence: string, error: unknown): string {
  return `unreadable ${evidence}: ${error instanceof Error ? error.message : String(error)}`;
}

export async function candidateGate(
  api: DeploymentReads,
  run: Run,
  gate: Environment
): Promise<CandidateGate> {
  const unread: string[] = [];
  if (run.status === "waiting") {
    try {
      const environments = await pendingEnvironments(api, run.id);
      for (const { id, reason } of environments.failures) {
        const label = id === undefined ? "pending environment" : `pending environment ${id}`;
        unread.push(unreadable(`${label} for run ${run.id}`, reason));
      }
      const pending = pendingGate(environments, gate);
      if (pending) {
        return { state: "waiting", eligible: pending.owned && pending.eligible, unread };
      }
    } catch (error) {
      return {
        state: "unknown",
        waiting: true,
        reason: unreadable("pending gate evidence", error),
        unread,
      };
    }
  }
  const approval = await approvalState(api, run, gate);
  return unread.length
    ? { ...approval, unread: [...unread, ...(approval.unread ?? [])] }
    : approval;
}
