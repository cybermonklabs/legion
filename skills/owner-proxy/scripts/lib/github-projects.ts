import type { SourceScope } from "../kinds/registry.ts";
import type { Mode } from "./config.ts";

export type ProjectIndex = ReadonlyMap<string, string | readonly string[]>;
export type ProjectAmbiguities = Record<string, readonly string[]>;
export type ProjectBinding = { project: string; mode: Exclude<Mode, "off"> };

export function indexProjectRepositories(
  repositories: Readonly<Record<string, string>>
): ProjectIndex {
  const projects = new Map<string, string[]>();
  for (const [project, value] of Object.entries(repositories)) {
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
): ProjectBinding | undefined {
  const repo = repository.toLowerCase();
  const matched = projects.get(repo);
  const aliases = typeof matched === "string" ? [matched] : [...(matched ?? [])].sort();
  if (!scope.mode) throw new Error("GitHub project scope requires effective modes");
  if (aliases.length > 1 && ambiguities) ambiguities[repo] = aliases;
  if (scope.projects && !aliases.length) return undefined;
  if (aliases.length > 1 && ambiguities) ambiguities[repo] = aliases;
  let selected: ProjectBinding | undefined;
  for (const project of aliases.length ? aliases : [`github:${repo}`]) {
    if (scope.projects && !scope.projects.includes(project)) return undefined;
    if (scope.excludeProjects?.includes(project)) return undefined;
    const mode = scope.mode(project);
    if (mode === "off") return undefined;
    if (!selected || (selected.mode === "decide" && mode === "shadow")) {
      selected = { project, mode };
    }
  }
  return selected;
}
