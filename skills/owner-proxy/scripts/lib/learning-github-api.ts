import { dirname, isAbsolute, relative, resolve, sep } from "node:path";
import { captureCommand, ghAnswer } from "./commands.ts";
import { asObject } from "./json.ts";
import type { GitHubDestination } from "./learning-types.ts";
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

export async function resolveGitHubPath(file: string): Promise<GitHubDestination | undefined> {
  const cwd = dirname(resolve(file));
  const root = await captureCommand(["git", "rev-parse", "--show-toplevel"], {
    cwd,
    timeoutMs: 5_000,
  });
  if (root.code !== 0) {
    if (/not a git repository/i.test(root.stderr)) return;
    throw new Error(`Cannot resolve the checkout for ${file}`);
  }
  const remote = await captureCommand(["git", "remote", "get-url", "origin"], {
    cwd,
    timeoutMs: 5_000,
  });
  const repo = remote.code === 0 && githubRepo(remote.stdout.trim());
  if (!repo) return;
  const path = relative(root.stdout.trim(), resolve(file));
  if (!path || path.split(sep).includes("..") || isAbsolute(path))
    throw new Error("Principles path is outside its checkout");
  return { kind: "github", repo, path };
}

export function repository(repo: string): string {
  if (!githubRepo(repo) || !repoName.test(repo))
    throw new Error("Invalid GitHub repository for learning");
  return `repos/${repo}`;
}

export const fileEndpoint = ({ repo, path }: GitHubDestination) =>
  `${repository(repo)}/contents/${path.split("/").map(encodeURIComponent).join("/")}`;

type GitHubWrite = {
  method: "POST" | "PUT";
  payload: object;
  stop: () => Promise<void>;
};

async function githubRequest(
  path: string,
  missing: boolean,
  write?: GitHubWrite
): Promise<unknown> {
  const method = write?.method ?? "GET";
  const payload = write?.payload;
  const env = { ...process.env };
  for (const key of ["GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN"])
    delete env[key];
  if (write) {
    const [, owner, repo] = /^repos\/([a-z\d_.-]+)\/([a-z\d_.-]+)\//i.exec(path) ?? [];
    if (!owner || !repo) throw new Error("A learning write needs a specific GitHub repository");
    const token = await captureCommand(
      ["gh-app-token", "agent", "--owner", owner, "--repo", repo],
      { env, timeoutMs: 30_000 }
    );
    const credential = token.stdout.trim();
    if (token.code !== 0 || !credential || /\s/.test(credential))
      throw new Error(`Could not obtain the GitHub agent identity for ${owner}/${repo}`);
    env.GH_TOKEN = credential;
    await write.stop();
  }
  const result = await captureCommand(
    [
      "gh",
      "api",
      "--hostname",
      "github.com",
      "--include",
      "--method",
      method,
      ...(payload ? ["--input", "-"] : []),
      path,
    ],
    { env, timeoutMs: 30_000, stdin: payload && JSON.stringify(payload) }
  );
  const response = ghAnswer(result.stdout, result.code);
  if (response.status === 404 && missing) return;
  if (response.status < 200 || response.status >= 300)
    throw new Error(`GitHub ${method} ${path} returned ${response.status}`);
  return response.body;
}

export function github(path: string, missing = false): Promise<unknown> {
  return githubRequest(path, missing);
}

export function githubWrite(
  path: string,
  method: GitHubWrite["method"],
  payload: object,
  stop: GitHubWrite["stop"]
): Promise<unknown> {
  return githubRequest(path, false, { method, payload, stop });
}

export async function githubList(path: string): Promise<Record<string, unknown>[]> {
  const found: Record<string, unknown>[] = [];
  for (let page = 1; ; page++) {
    const raw = await github(`${path}${path.includes("?") ? "&" : "?"}per_page=100&page=${page}`);
    if (!Array.isArray(raw) || !raw.every((value) => asObject(value)))
      throw new Error(`GitHub did not return a list for ${path}`);
    found.push(...raw);
    if (raw.length < 100) return found;
  }
}

export async function defaultBranch(repo: string): Promise<string> {
  const value = asObject(await github(repository(repo)))?.default_branch;
  if (typeof value !== "string" || !value)
    throw new Error(`${repo} has no readable default branch`);
  return value;
}

export async function githubFile(
  destination: GitHubDestination,
  revision: string,
  missing = false
) {
  const value = await github(
    `${fileEndpoint(destination)}?ref=${encodeURIComponent(revision)}`,
    missing
  );
  if (value === undefined && missing) return;
  const raw = asObject(value);
  if (
    raw?.encoding !== "base64" ||
    typeof raw.content !== "string" ||
    typeof raw.sha !== "string"
  ) {
    throw new Error(`GitHub did not return readable contents for ${destination.path}`);
  }
  return { text: Buffer.from(raw.content, "base64").toString("utf8"), sha: raw.sha };
}

export async function architecturePaths(repo: string): Promise<readonly string[]> {
  const branch = await defaultBranch(repo);
  const tree = asObject(
    await github(`${repository(repo)}/git/trees/${encodeURIComponent(branch)}?recursive=1`)
  );
  if (tree?.truncated !== false || !Array.isArray(tree.tree))
    throw new Error(`GitHub did not return the full tree for ${repo}`);
  const paths = tree.tree.flatMap((value) => {
    const node = asObject(value);
    return node?.type === "blob" &&
      node.mode !== "120000" &&
      typeof node.path === "string" &&
      /(?:^|\/)ARCHITECTURE\.md$/.test(node.path)
      ? [node.path]
      : [];
  });
  const root = "ARCHITECTURE.md";
  return tree.tree.some((value) => asObject(value)?.path === root) ? paths : [root, ...paths];
}
