import { GitHubSourceDeadline, observeGitHubReadFailure } from "../github/source-deadline.ts";
import type { SourceItem, SourceScope } from "../registry.ts";
import {
  type DeploymentReads,
  deploymentUrl,
  type PendingGate,
  pendingDeploymentEndpoint,
  pendingEnvironments,
  type Run,
  runOf,
  type WorkflowCursor,
  workflowCursor,
  workflowPage,
} from "./api.ts";
import { unreadable } from "./candidate-gate.ts";
import {
  deploymentRevision,
  type GateProof,
  type GateProofProgress,
  gateProof,
  gateProofProgress,
} from "./gate.ts";

const waitingEndpoint = "/actions/runs?status=waiting&per_page=100";

export type RepositoryProgress = {
  cursor: WorkflowCursor;
  seen: number[];
  runs: Run[];
  pending?: { gates: PendingGate[]; at: string; proof?: GateProofProgress };
};

export type DeploymentScan = {
  items: Map<string, SourceItem>;
  failures: string[];
  gateErrors: Record<string, string>;
  paused?: string;
};

export function repositoryProgress(): RepositoryProgress {
  return { cursor: workflowCursor(), seen: [], runs: [] };
}

export async function readWaitingRepository(
  api: DeploymentReads,
  scope: SourceScope,
  project: string,
  state: RepositoryProgress,
  scan: DeploymentScan,
  clock: () => Date
) {
  const { repository } = api;
  const { items, failures, gateErrors } = scan;
  scan.paused = `waiting deployments in ${repository}`;
  while (state.runs.length || state.cursor.page !== null) {
    if (!state.runs.length && state.cursor.page !== null) {
      const label = `waiting deployments in ${repository} page ${state.cursor.page}`;
      scan.paused = label;
      const path = api.pagePath(waitingEndpoint, state.cursor.page);
      try {
        const page = await workflowPage(api, waitingEndpoint, state.cursor);
        const pageFailures = page.failures.map((failure) => `${label}: ${failure}`);
        for (const row of page.entries) {
          try {
            const run = runOf(row);
            if (run.status !== "waiting")
              throw new Error("GitHub returned a run outside the waiting filter");
            if (state.seen.includes(run.id))
              throw new Error(`GitHub repeated workflow run ${run.id}`);
            state.seen.push(run.id);
            state.runs.push(run);
          } catch (error) {
            pageFailures.push(unreadable(label, error));
          }
        }
        failures.push(...pageFailures);
        scope.observeGitHubRead?.({
          path,
          ...(pageFailures.length > 0 && { error: pageFailures.join("\n") }),
        });
      } catch (error) {
        if (error instanceof GitHubSourceDeadline) {
          observeGitHubReadFailure(scope.observeGitHubRead, path, label, error);
          throw error;
        }
        const failure = unreadable(label, error);
        scope.observeGitHubRead?.({ path, error: failure });
        failures.push(failure);
        break;
      }
    }
    const [run] = state.runs;
    if (!run) continue;
    const label = `pending gates for ${repository} run ${run.id}`;
    scan.paused = label;
    if (!state.pending) {
      const path = api.path(pendingDeploymentEndpoint(run.id));
      try {
        const { gates, failures: invalid } = await pendingEnvironments(api, run.id);
        const invalidGates = invalid.map(
          ({ id, reason }) => `${label}${id ? ` environment ${id}` : ""}: ${reason}`
        );
        failures.push(...invalidGates);
        scope.observeGitHubRead?.({
          path,
          ...(invalidGates.length > 0 && { error: invalidGates.join("\n") }),
        });
        state.pending = {
          gates: gates.filter(({ owned }) => owned),
          at: clock().toISOString(),
        };
      } catch (error) {
        if (error instanceof GitHubSourceDeadline) {
          observeGitHubReadFailure(scope.observeGitHubRead, path, label, error);
          throw error;
        }
        const failure = unreadable(label, error);
        scope.observeGitHubRead?.({ path, error: failure });
        failures.push(failure);
        state.runs.shift();
        continue;
      }
    }
    const pending = state.pending;
    for (let gate = pending.gates[0]; gate; gate = pending.gates[0]) {
      const { environment, timer } = gate;
      const item = deploymentUrl(repository, run.id, environment.id);
      scan.paused = item;
      pending.proof ??= gateProofProgress();
      let proof: GateProof | undefined;
      try {
        proof = await gateProof(
          api,
          run,
          environment,
          true,
          pending.proof,
          scope.observeGitHubRead
        );
      } catch (error) {
        if (error instanceof GitHubSourceDeadline) throw error;
        const cause = error instanceof Error ? error.message : String(error);
        gateErrors[item] = cause;
        failures.push(`${item}: ${cause}`);
      }
      const arrived = timer ?? proof?.arrived ?? null;
      items.set(item, {
        item,
        project,
        arrived,
        ...(arrived === null && {
          observed_at: pending.at,
          observation_source: pendingDeploymentEndpoint(run.id),
        }),
        revision: deploymentRevision(run, environment, proof?.job),
      });
      pending.gates.shift();
      pending.proof = undefined;
    }
    state.runs.shift();
    state.pending = undefined;
  }
}
