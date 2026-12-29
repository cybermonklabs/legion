import { indexProjectRepositories, type ProjectIndex } from "../../lib/github-projects.ts";
import { readProjectRepositories } from "../../lib/lifecycle.ts";

export {
  type ProjectAmbiguities,
  type ProjectIndex,
  projectInScope,
} from "../../lib/github-projects.ts";

export async function projectsForGitHub(): Promise<ProjectIndex> {
  return indexProjectRepositories(await readProjectRepositories());
}

export function scopeProjectWork(
  projects: () => Promise<ProjectIndex>,
  selectProject: (item: string, index: ProjectIndex) => string | undefined
) {
  let index: Promise<ProjectIndex> | undefined;
  return async (item: string, project: string) => {
    index ??= projects();
    return selectProject(item, await index) === project;
  };
}
