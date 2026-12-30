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
  pendingEnvironments,
  runOf,
} from "./api.ts";
import { unreadable } from "./candidate-gate.ts";
import { deploymentRevision, gateProof } from "./gate.ts";

export function createDeploymentSource(
  read: GitHubRead,
  projects: () => Promise<ProjectIndex>,
  clock: () => Date = () => new Date()
) {
  async function readWaiting(scope: SourceScope): Promise<SourceResult> {
    const items = new Map<string, SourceItem>();
    const gateErrors: Record<string, string> = {};
    const failures: string[] = [];
    const ambiguities: ProjectAmbiguities = {};
    try {
      const repositories = configuredDeployments(scope.config);
      if (!repositories.size || scope.projects?.length === 0)
        return { ok: true, count: 0, items: [] };
      const projectMap = await projects();
      for (const repository of repositories.keys()) {
        const project = projectInScope(scope, projectMap, repository, ambiguities)?.project;
        if (project === undefined) continue;
        const api = new DeploymentReads(scope.config, repository, read);
        const waiting = await api
          .pages("/actions/runs?status=waiting&per_page=100", "workflow_runs", 1000)
          .catch((error: unknown) => {
            failures.push(unreadable(`waiting deployments in ${repository}`, error));
            return [];
          });
        for (const row of waiting) {
          const loaded = await (async () => {
            const run = runOf(row);
            if (run.status !== "waiting")
              throw new Error("GitHub returned a run outside the waiting filter");
            return { run, pending: await pendingEnvironments(api, run.id) };
          })().catch((error: unknown) => {
            const id = typeof row.id === "number" ? ` ${row.id}` : "";
            failures.push(unreadable(`pending gates for ${repository} run${id}`, error));
            return undefined;
          });
          if (!loaded) continue;
          const { run, pending } = loaded;
          const observedAt = clock().toISOString();
          for (const { environment, owned, timer } of pending) {
            if (!owned) continue;
            const item = deploymentUrl(repository, run.id, environment.id);
            if (items.has(item)) {
              failures.push(`GitHub repeated the pending deployment ${item}`);
              continue;
            }
            const gate = await gateProof(api, run, environment).catch((error: unknown) => {
              gateErrors[item] = error instanceof Error ? error.message : String(error);
              return undefined;
            });
            const arrived = timer ?? gate?.arrived ?? null;
            items.set(item, {
              item,
              project,
              arrived,
              ...(arrived === null && {
                observed_at: observedAt,
                observation_source: `/actions/runs/${run.id}/pending_deployments`,
              }),
              revision: deploymentRevision(run, environment, gate?.job),
            });
          }
        }
      }
      failures.push(...Object.entries(gateErrors).map(([item, cause]) => `${item}: ${cause}`));
      return {
        ok: true,
        count: items.size,
        items: [...items.values()],
        ...(failures.length > 0 && { partial: { unread: failures, failures } }),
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
