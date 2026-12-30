import { asObject, field } from "../../lib/json.ts";
import {
  type ProjectAmbiguities,
  type ProjectIndex,
  projectInScope,
  projectsForGitHub,
  scopeProjectWork,
} from "../github/projects.ts";
import { type GitHubRead, readAsGitHubOwner } from "../github/transport.ts";
import type { Source, SourceItem, SourceResult, SourceScope } from "../registry.ts";
import {
  configuredDeployments,
  DeploymentReads,
  deploymentRepository,
  deploymentUrl,
  type PendingGate,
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
const scanBudgetMs = 4 * 60_000;

class DeploymentScanDeadline extends Error {
  constructor() {
    super("GitHub deployment discovery reached its four-minute budget");
  }
}

function boundedRead(read: GitHubRead, elapsed: () => number): GitHubRead {
  const deadline = elapsed() + scanBudgetMs;
  return async (...args) => {
    const remaining = deadline - elapsed();
    if (remaining <= 0) throw new DeploymentScanDeadline();
    const timeout = Promise.withResolvers<never>();
    const timer = setTimeout(() => timeout.reject(new DeploymentScanDeadline()), remaining);
    try {
      return await Promise.race([read(...args), timeout.promise]);
    } finally {
      clearTimeout(timer);
    }
  };
}

type RepositoryProgress = {
  cursor: WorkflowCursor;
  seen: number[];
  runs: Run[];
  pending?: { gates: PendingGate[]; at: string; proof?: GateProofProgress };
};

type ScanProgress = {
  version: 1;
  scope: string;
  target: number;
  repository: RepositoryProgress;
  unread: string[];
  population: number;
};

function repositoryProgress(): RepositoryProgress {
  return { cursor: workflowCursor(), seen: [], runs: [] };
}

function scanProgress(scope: string, targets: number, value: unknown): ScanProgress {
  const target = field(value, "target");
  const repository = field(value, "repository");
  if (
    field(value, "version") === 1 &&
    field(value, "scope") === scope &&
    typeof target === "number" &&
    Number.isSafeInteger(target) &&
    target >= 0 &&
    target < targets &&
    asObject(field(repository, "cursor")) &&
    Array.isArray(field(repository, "seen")) &&
    Array.isArray(field(repository, "runs")) &&
    Array.isArray(field(value, "unread")) &&
    typeof field(value, "population") === "number"
  ) {
    return structuredClone(value as ScanProgress);
  }
  return {
    version: 1,
    scope,
    target: 0,
    repository: repositoryProgress(),
    unread: [],
    population: 0,
  };
}

export function createDeploymentSource(
  read: GitHubRead,
  projects: () => Promise<ProjectIndex>,
  clock: () => Date = () => new Date(),
  elapsed: () => number = () => performance.now()
) {
  async function readWaiting(scope: SourceScope, continuation?: unknown): Promise<SourceResult> {
    const items = new Map<string, SourceItem>();
    const gateErrors: Record<string, string> = {};
    const failures: string[] = [];
    const ambiguities: ProjectAmbiguities = {};
    try {
      const repositories = configuredDeployments(scope.config);
      if (!repositories.size || scope.projects?.length === 0)
        return { ok: true, count: 0, items: [] };
      const projectMap = await projects();
      const targets = [...repositories.keys()].flatMap((repository) => {
        const project = projectInScope(scope, projectMap, repository, ambiguities)?.project;
        return project === undefined ? [] : [{ repository, project }];
      });
      const scopeKey = JSON.stringify([scope.config.owner.github.toLowerCase(), targets]);
      const progress = scanProgress(scopeKey, targets.length, continuation);
      const scopedRead = boundedRead(read, elapsed);
      let paused: string | undefined;
      try {
        for (const { repository, project } of targets.slice(progress.target)) {
          const state = progress.repository;
          const api = new DeploymentReads(scope.config, repository, scopedRead);
          paused = `waiting deployments in ${repository}`;
          while (state.runs.length || state.cursor.page !== null) {
            if (!state.runs.length) {
              paused = `waiting deployments in ${repository} page ${state.cursor.page}`;
              try {
                const page = await workflowPage(api, waitingEndpoint, state.cursor);
                failures.push(...page.failures.map((failure) => `${paused}: ${failure}`));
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
                    failures.push(unreadable(paused, error));
                  }
                }
              } catch (error) {
                if (error instanceof DeploymentScanDeadline) throw error;
                failures.push(unreadable(paused, error));
                break;
              }
            }
            const [run] = state.runs;
            if (!run) continue;
            paused = `pending gates for ${repository} run ${run.id}`;
            if (!state.pending) {
              try {
                const { gates, failures: invalid } = await pendingEnvironments(api, run.id);
                failures.push(
                  ...invalid.map(
                    ({ id, reason }) => `${paused}${id ? ` environment ${id}` : ""}: ${reason}`
                  )
                );
                state.pending = {
                  gates: gates.filter(({ owned }) => owned),
                  at: clock().toISOString(),
                };
              } catch (error) {
                if (error instanceof DeploymentScanDeadline) throw error;
                failures.push(unreadable(paused, error));
                state.runs.shift();
                continue;
              }
            }
            const pending = state.pending;
            for (let gate = pending.gates[0]; gate; gate = pending.gates[0]) {
              const { environment, timer } = gate;
              const item = deploymentUrl(repository, run.id, environment.id);
              paused = item;
              pending.proof ??= gateProofProgress();
              let proof: GateProof | undefined;
              try {
                proof = await gateProof(api, run, environment, true, pending.proof);
              } catch (error) {
                if (error instanceof DeploymentScanDeadline) throw error;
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
                  observation_source: `/actions/runs/${run.id}/pending_deployments`,
                }),
                revision: deploymentRevision(run, environment, proof?.job),
              });
              pending.gates.shift();
              pending.proof = undefined;
            }
            state.runs.shift();
            state.pending = undefined;
          }
          progress.repository = repositoryProgress();
          progress.target += 1;
        }
        paused = undefined;
      } catch (error) {
        if (!(error instanceof DeploymentScanDeadline)) throw error;
      }
      progress.unread = [...new Set([...progress.unread, ...failures])];
      const unread = paused
        ? [...progress.unread, `Four-minute budget reached while reading ${paused}`]
        : progress.unread;
      const population = progress.population + items.size;
      progress.population = population;
      return {
        ok: true,
        count: items.size,
        items: [...items.values()],
        ...(population !== items.size && { population_count: population }),
        ...(!unread.length && items.size === 0 && { emptyConfirmed: true as const }),
        ...(unread.length > 0 && {
          partial: {
            unread,
            ...(failures.length > 0 && { failures }),
            ...(paused && { continuation: progress }),
          },
        }),
        ...(Object.keys(gateErrors).length > 0 && { gate_errors: gateErrors }),
        ...(Object.keys(ambiguities).length > 0 && { project_ambiguities: ambiguities }),
      };
    } catch (error) {
      return { ok: false, error: error instanceof Error ? error.message : String(error) };
    }
  }

  function scopeWork(scope: SourceScope, readProjects = projects) {
    let repositories: ReadonlyMap<string, string> | undefined;
    return scopeProjectWork(readProjects, (item, index) => {
      repositories ??= configuredDeployments(scope.config);
      const repository = deploymentRepository(item);
      return repository && repositories.has(repository)
        ? projectInScope(scope, index, repository)?.project
        : undefined;
    });
  }

  return { readWaiting, readFull: readWaiting, scopeWork } satisfies Omit<Source, "kind">;
}

export const deploymentSource = createDeploymentSource(readAsGitHubOwner, projectsForGitHub);
