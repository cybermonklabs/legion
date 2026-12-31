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

type GateWork = { gate: PendingGate; proof?: GateProofProgress };
type RunWork = {
  run: Run;
  pending?: { gates: GateWork[]; at: string; refresh: boolean; done: number[] };
};

export type RepositoryProgress = {
  cursor: WorkflowCursor;
  seen: number[];
  runs: RunWork[];
  retryIds?: number[];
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

export function resumeRepository(value: unknown): RepositoryProgress | undefined {
  if (!value || typeof value !== "object") return undefined;
  const old = value as {
    cursor?: WorkflowCursor;
    seen?: number[];
    runs?: Run[];
    pending?: { gates: PendingGate[]; at: string; proof?: GateProofProgress };
  };
  if (!old.cursor || !Array.isArray(old.seen) || !Array.isArray(old.runs)) return undefined;
  const pending = old.pending;
  return {
    cursor: old.cursor,
    seen: old.seen,
    runs: old.runs.map((run, index) => ({
      run,
      ...(index === 0 &&
        pending && {
          pending: {
            gates: pending.gates.map((gate, i) => ({
              gate,
              ...(i === 0 && { proof: pending.proof }),
            })),
            at: pending.at,
            refresh: false,
            done: [],
          },
        }),
    })),
  };
}

async function readWaitingPage(
  api: DeploymentReads,
  scope: SourceScope,
  state: RepositoryProgress,
  scan: DeploymentScan
): Promise<boolean> {
  const cursor = { ...state.cursor };
  if (cursor.page === null) return false;
  const label = `waiting deployments in ${api.repository} page ${cursor.page}`;
  const path = api.pagePath(waitingEndpoint, cursor.page);
  scan.paused = label;
  try {
    const page = await workflowPage(api, waitingEndpoint, cursor);
    const failures = page.failures.map((failure) => `${label}: ${failure}`);
    const ids = new Set<number>();
    for (const row of page.entries) {
      try {
        const run = runOf(row);
        if (run.status !== "waiting")
          throw new Error("GitHub returned a run outside the waiting filter");
        if (ids.has(run.id) || (state.seen.includes(run.id) && !state.retryIds?.includes(run.id))) {
          throw new Error(`GitHub repeated workflow run ${run.id}`);
        }
        ids.add(run.id);
        if (state.seen.includes(run.id)) continue;
        state.seen.push(run.id);
        state.runs.push({ run });
      } catch (error) {
        failures.push(unreadable(label, error));
      }
    }
    scan.failures.push(...failures);
    scope.observeGitHubRead?.({ path, ...(failures.length && { error: failures.join("\n") }) });
    if (failures.length) {
      state.retryIds = [...new Set([...(state.retryIds ?? []), ...ids])];
      return false;
    }
    state.cursor = cursor;
    state.retryIds = undefined;
    return true;
  } catch (error) {
    observeGitHubReadFailure(scope.observeGitHubRead, path, label, error);
    if (error instanceof GitHubSourceDeadline) throw error;
    scan.failures.push(unreadable(label, error));
    return false;
  }
}

async function readWaitingRun(
  api: DeploymentReads,
  scope: SourceScope,
  project: string,
  work: RunWork,
  scan: DeploymentScan,
  clock: () => Date
): Promise<boolean> {
  const { repository } = api;
  const { run } = work;
  const label = `pending gates for ${repository} run ${run.id}`;
  scan.paused = label;
  if (!work.pending || work.pending.refresh) {
    const path = api.path(pendingDeploymentEndpoint(run.id));
    try {
      const { gates, failures } = await pendingEnvironments(api, run.id);
      const previous = work.pending;
      const done = previous?.done ?? [];
      const invalid = failures.map(
        ({ id, reason }) => `${label}${id ? ` environment ${id}` : ""}: ${reason}`
      );
      scan.failures.push(...invalid);
      scope.observeGitHubRead?.({ path, ...(invalid.length && { error: invalid.join("\n") }) });
      work.pending = {
        at: previous?.at ?? clock().toISOString(),
        refresh: invalid.length > 0,
        done,
        gates: gates
          .filter(({ owned, environment }) => owned && !done.includes(environment.id))
          .map((gate) => ({
            gate,
            proof: previous?.gates.find(
              ({ gate: saved }) =>
                saved.environment.id === gate.environment.id &&
                saved.environment.name === gate.environment.name
            )?.proof,
          })),
      };
    } catch (error) {
      observeGitHubReadFailure(scope.observeGitHubRead, path, label, error);
      if (error instanceof GitHubSourceDeadline) throw error;
      scan.failures.push(unreadable(label, error));
      return false;
    }
  }
  const pending = work.pending;
  for (let index = 0; index < pending.gates.length; ) {
    const evidence = pending.gates[index];
    const { environment, timer } = evidence.gate;
    const item = deploymentUrl(repository, run.id, environment.id);
    scan.paused = item;
    evidence.proof ??= gateProofProgress();
    let proof: GateProof | undefined;
    try {
      proof = await gateProof(api, run, environment, true, evidence.proof, scope.observeGitHubRead);
      pending.gates.splice(index, 1);
      pending.done.push(environment.id);
    } catch (error) {
      if (error instanceof GitHubSourceDeadline) throw error;
      const cause = error instanceof Error ? error.message : String(error);
      scan.gateErrors[item] = cause;
      scan.failures.push(`${item}: ${cause}`);
      index++;
    }
    const arrived = timer ?? proof?.arrived ?? null;
    scan.items.set(item, {
      item,
      project,
      arrived,
      ...(arrived === null && {
        observed_at: pending.at,
        observation_source: pendingDeploymentEndpoint(run.id),
      }),
      revision: deploymentRevision(run, environment, proof?.job),
    });
  }
  return !pending.refresh && pending.gates.length === 0;
}

export async function readWaitingRepository(
  api: DeploymentReads,
  scope: SourceScope,
  project: string,
  state: RepositoryProgress,
  scan: DeploymentScan,
  clock: () => Date
): Promise<boolean> {
  let index = 0;
  let readable = true;
  while (index < state.runs.length || (readable && state.cursor.page !== null)) {
    const work = state.runs[index];
    if (!work) {
      readable = await readWaitingPage(api, scope, state, scan);
    } else if (await readWaitingRun(api, scope, project, work, scan, clock)) {
      state.runs.splice(index, 1);
    } else {
      index++;
    }
  }
  return state.cursor.page === null && state.runs.length === 0;
}
