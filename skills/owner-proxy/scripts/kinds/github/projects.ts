import { readProjectRepositories } from "../../lib/lifecycle.ts";
import type { SourceScope } from "../registry.ts";

export type ProjectIndex = ReadonlyMap<string, string | readonly string[]>;
export type ProjectAmbiguities = Record<string, readonly string[]>;

export async function projectsForGitHub(): Promise<ProjectIndex> {
  const projects = new Map<string, string[]>();
  for (const [project, value] of Object.entries(await readProjectRepositories())) {
    const repo = value.toLowerCase();
    const aliases = projects.get(repo);
    if (aliases) aliases.push(project);
    else projects.set(repo, [project]);
  }
  return projects;
}

export function projectInScope(
  scope: SourceScope,
  projects: ProjectIndex,
  repository: string,
  ambiguities?: ProjectAmbiguities
): string | undefined {
  const repo = repository.toLowerCase();
  const matched = projects.get(repo);
  const aliases = typeof matched === "string" ? [matched] : (matched ?? []);
  if (
    scope.projects &&
    (!aliases.length || aliases.some((project) => !scope.projects?.includes(project)))
  ) {
    return undefined;
  }
  if (aliases.some((project) => scope.excludeProjects?.includes(project))) return undefined;
  if (aliases.length === 1) return aliases[0];
  const explicit = aliases.filter((project) => Object.hasOwn(scope.config.projects ?? {}, project));
  if (explicit.length === 1) return explicit[0];
  if (aliases.length > 1 && ambiguities) ambiguities[repo] = [...aliases].sort();
  return scope.projects ? undefined : `github:${repo}`;
}
