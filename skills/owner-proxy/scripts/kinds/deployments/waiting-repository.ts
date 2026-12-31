import { GitHubSourceDeadline, observeGitHubReadFailure } from "../github/source-deadline.ts";
import type { SourceItem, SourceScope } from "../registry.ts";
import {
  type DeploymentReads,
  deploymentRepository,
  deploymentUrl,
  type PendingGate,
  pendingDeploymentEndpoint,
  pendingEnvironments,
  type Run,
  type WorkflowCursor,
  workflowCursor,
} from "./api.ts";
import { unreadable } from "./candidate-gate.ts";
import {
  deploymentRevision,
  type GateProof,
  type GateProofProgress,
  gateProof,
  gateProofProgress,
} from "./gate.ts";
import { readWaitingPage, type WaitingPages } from "./waiting-pages.ts";

type GateWork = { gate: PendingGate; proof?: GateProofProgress };
type RunWork = {
  run: Run;
  pending?: {
    gates: GateWork[];
    unreadable?: GateWork[];
    at: string;
    refresh: boolean;
    done: number[];
  };
};

export type RepositoryProgress = WaitingPages & {
  runs: RunWork[];
  completed?: Record<number, string>;
  observed?: string[];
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

async function readWaitingRun(
  api: DeploymentReads,
  scope: SourceScope,
  project: string,
  work: RunWork,
  observed: string[],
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
      const known = [...(previous?.gates ?? []), ...(previous?.unreadable ?? [])];
      const done = previous?.done ?? [];
      const invalid = failures.map(
        ({ id, reason }) => `${label}${id ? ` environment ${id}` : ""}: ${reason}`
      );
      scan.failures.push(...invalid);
      scope.observeGitHubRead?.({ path, ...(invalid.length && { error: invalid.join("\n") }) });
      work.pending = {
        at: previous?.at ?? clock().toISOString(),
        refresh: invalid.length > 0,
        unreadable: known.filter(
          ({ gate }) =>
            !gates.some(({ environment }) => environment.id === gate.environment.id) &&
            failures.some(({ id }) => id === undefined || id === gate.environment.id)
        ),
        done,
        gates: gates
          .filter(({ owned, environment }) => owned && !done.includes(environment.id))
          .map((gate) => ({
            gate,
            proof: known.find(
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
      pending.refresh = true;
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
    if (!observed.includes(item)) observed.push(item);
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
  let canRestart = true;
  let refresh = state.cursor.page === null;
  let retry = (state.failedPages ?? []).filter(({ cursor }) => cursor.page !== state.cursor.page);
  const completed: Record<number, string> = {};
  state.observed ??= [];
  const binding = ({ attempt, head }: Run) => `${attempt}:${head}`;
  while (true) {
    const work = state.runs[index];
    if (work) {
      if (await readWaitingRun(api, scope, project, work, state.observed, scan, clock)) {
        const revision = binding(work.run);
        completed[work.run.id] = revision;
        state.completed ??= {};
        state.completed[work.run.id] = revision;
        state.runs.splice(index, 1);
      } else index++;
      continue;
    }
    const page = retry.shift();
    if (!page && (!readable || state.cursor.page === null)) {
      if (!refresh || (!state.runs.length && !state.failedPages?.length)) break;
      refresh = false;
      readable = true;
      state.cursor = workflowCursor();
      state.seen = [];
      state.observed = [...scan.items.keys()].filter(
        (item) => deploymentRepository(item) === api.repository
      );
      state.completed = completed;
      state.failedPages = [];
      continue;
    }
    const result = await readWaitingPage(
      api,
      scope.observeGitHubRead,
      state,
      scan,
      page,
      canRestart
    );
    if (result.next === "restart") {
      canRestart = false;
      refresh = false;
      readable = true;
      retry = [];
      state.cursor = workflowCursor();
      state.seen = [];
      state.failedPages = [];
      continue;
    }
    if (!page) readable = result.next !== "blocked";
    for (const run of result.runs) {
      if (state.completed?.[run.id] === binding(run)) continue;
      const prior = state.runs.findIndex((entry) => entry.run.id === run.id);
      if (prior !== -1) {
        if (binding(state.runs[prior].run) === binding(run)) continue;
        state.runs.splice(prior, 1);
        index--;
      }
      state.runs.push({ run });
    }
  }
  return state.cursor.page === null && !state.failedPages?.length && state.runs.length === 0;
}
