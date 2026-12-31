import { captureCommand, ghAnswer } from "./commands.ts";
import { readProjectRepositories } from "./lifecycle-projects.ts";

const repoName = /^[a-z0-9_.-]+\/[a-z0-9_.-]+$/i;

export function githubRepo(value: string): string | undefined {
  const path =
    /^(?:https:\/\/github\.com\/|git@github\.com:|ssh:\/\/git@github\.com\/)([^/#?]+\/[^/#?]+?)(?:\.git)?\/?$/i.exec(
      value
    )?.[1];
  const result = path ?? value;
  return repoName.test(result) && !result.split("/").some((part) => part === "." || part === "..")
    ? result
    : undefined;
}

export function githubItemRepository(item: unknown): string | undefined {
  if (typeof item !== "string") return;
  const candidate = /^https:\/\/github\.com\/([^/]+\/[^/]+)\/(?:pull|actions)\//i.exec(item)?.[1];
  return candidate ? githubRepo(candidate) : undefined;
}

export async function resolveItemRepository(
  item: string | undefined,
  project: string | undefined,
  readItemRepository?: () => unknown
): Promise<string | undefined> {
  const native = githubItemRepository(item);
  if (native) return native;
  const explicit = await readItemRepository?.();
  if (explicit != null) {
    const repo = typeof explicit === "string" ? githubRepo(explicit) : undefined;
    if (!repo) throw new Error("The Dispatch item names an invalid GitHub repository");
    return repo;
  }
  if (!project || !/^[A-Z][A-Z0-9]*$/.test(project)) return;
  const fallback = (await readProjectRepositories())[project];
  return fallback ? githubRepo(fallback) : undefined;
}

export async function github(path: string, missing = false): Promise<unknown> {
  const env = { ...process.env };
  for (const key of ["GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN"])
    delete env[key];
  const result = await captureCommand(
    ["gh", "api", "--hostname", "github.com", "--include", "--method", "GET", path],
    { env, timeoutMs: 30_000 }
  );
  const response = ghAnswer(result.stdout, result.code);
  if (response.status === 404 && missing) return;
  if (response.status < 200 || response.status >= 300)
    throw new Error(`GitHub GET ${path} returned ${response.status}`);
  return response.body;
}
