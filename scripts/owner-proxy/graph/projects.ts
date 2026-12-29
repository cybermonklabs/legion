import { field, stringField } from "../../../skills/owner-proxy/scripts/lib/json.ts";
import { type DispatchGet, getOk, Unreadable } from "../../../skills/owner-proxy/scripts/lib/commands.ts";

export interface ProjectMap {
  projects: ReadonlySet<string>;
  repoProjects: ReadonlyMap<string, string>;
}

const PATH = "/api/v1/projects";
const KEY = /^[A-Z][A-Z0-9]*$/;

export function itemProjectOf(
  githubRefs: readonly string[],
  repoProjects: ReadonlyMap<string, string>,
  recordsProject: string
): string {
  const firstRepo = /^([^/]+\/[^#]+)#/.exec(githubRefs[0] ?? "")?.[1]?.toLowerCase();
  return (firstRepo && repoProjects.get(firstRepo)) || recordsProject;
}

export async function readProjectMap(get: DispatchGet): Promise<ProjectMap> {
  const body = await getOk(get, PATH);
  const rows: unknown = Array.isArray(body) ? body : field(body, "projects");
  if (!Array.isArray(rows)) throw new Unreadable(`${PATH} answered no project list`);
  const unreadable = rows.some((row) => {
    const repo = field(row, "default_repo") ?? null;
    return !KEY.test(stringField(row, "key")) || (repo !== null && typeof repo !== "string");
  });
  if (unreadable) throw new Unreadable(`${PATH} answered an unreadable project`);
  const projects = new Set(rows.map((row) => stringField(row, "key")));
  const repoProjects = new Map<string, string>();
  for (const row of rows) {
    const repo = stringField(row, "default_repo").toLowerCase();
    if (repo !== "" && !repoProjects.has(repo)) repoProjects.set(repo, stringField(row, "key"));
  }
  return { projects, repoProjects };
}
