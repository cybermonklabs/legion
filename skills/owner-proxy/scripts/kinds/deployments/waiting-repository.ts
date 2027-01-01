import {
  GitHubSourceDeadline,
  type GitHubSourceItem,
  githubSourceObservedAt,
  observeGitHubReadFailure,
} from "../github/source-deadline.ts";
import type { GitHubSourceScope } from "../github/source-observation.ts";
import {
  type DeploymentReads,
  deploymentRepository,
  deploymentUrl,
  pendingDeploymentEndpoint,
  pendingEnvironments,
  type Run,
  workflowCursor,
} from "./api.ts";
import { unreadable } from "./candidate-gate.ts";
import { deploymentRevision, type GateProof, gateProof, gateProofProgress } from "./gate.ts";
import type { RepositoryProgress, RunWork } from "./repository-checkpoint.ts";
import { readWaitingPage } from "./waiting-pages.ts";

export type DeploymentScan = {
  items: Map<string, GitHubSourceItem>;
  failures: string[];
  gateErrors: Record<string, string>;
  paused?: string;
};

async function readWaitingRun(
  api: DeploymentReads,
  scope: GitHubSourceScope,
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
  let sourceObservedAt = work.pending?.source_observed_at;
  if (!work.pending || work.pending.refresh || sourceObservedAt === undefined) {
    const path = api.path(pendingDeploymentEndpoint(run.id));
    try {
      const { gates, date, failures } = await pendingEnvironments(api, run.id);
      sourceObservedAt = githubSourceObservedAt(path, date);
      const previous = work.pending;
      const known = [...(previous?.gates ?? []), ...(previous?.unreadable ?? [])];
      const done = previous?.done ?? [];
      const invalid = failures.map(
        ({ id, reason }) => `${label}${id ? ` environment ${id}` : ""}: ${reason}`
      );
      const failure = invalid.join("\n");
      if (failure) scan.failures.push(failure);
      scope.observeGitHubRead?.({ path, ...(failure && { error: failure }) });
      work.pending = {
        at: previous?.at ?? clock().toISOString(),
        source_observed_at: sourceObservedAt,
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
      source_observed_at: sourceObservedAt,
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
  scope: GitHubSourceScope,
  project: string,
  state: RepositoryProgress,
  scan: DeploymentScan,
  clock: () => Date
): Promise<boolean> {
  let index = 0;
  let canRestart = true;
  let refresh = state.cursor.page !== 1 || state.refreshAfterResume === true;
  let retry = (state.failedPages ?? []).filter(({ cursor }) => cursor.page !== state.cursor.page);
  const blockedPages = new Set<number>();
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
    const position = page?.cursor.page ?? state.cursor.page;
    if (!page && (position === null || blockedPages.has(position))) {
      if (
        !refresh ||
        (!state.refreshAfterResume && !state.runs.length && !state.failedPages?.length)
      )
        break;
      refresh = false;
      state.refreshAfterResume = undefined;
      state.cursor = workflowCursor();
      state.seen = [];
      state.observed = [...scan.items.keys()].filter(
        (item) => deploymentRepository(item) === api.repository
      );
      state.completed = completed;
      state.retryIds = undefined;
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
      state.refreshAfterResume = undefined;
      retry = [];
      state.cursor = workflowCursor();
      state.seen = [];
      state.retryIds = undefined;
      state.failedPages = [];
      continue;
    }
    if (position !== null && result.next === "blocked") blockedPages.add(position);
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
