import { captureCommand } from "./commands.ts";

export interface RepositoryPrinciplesScope {
  checkout: string;
  repository: string;
}

interface ArchitectureFile {
  path: string;
  source: string;
  revision: string;
  date: string;
  text: string;
}

export interface RepositoryPrinciples {
  repository: string;
  files: ArchitectureFile[];
  root_missing: boolean;
}

const repositoryPattern = /^[a-z\d][a-z\d-]*\/[a-z\d_.-]+$/i;
const githubOrigin =
  /^(?:https?:\/\/github\.com\/|ssh:\/\/git@github\.com\/|git@github\.com:)([^/?#]+\/[^/?#]+)\/?$/i;
const architecturePath = /^(?:.*\/)?ARCHITECTURE\.md$/s;
const gitObject = /^[0-9a-f]{40}(?:[0-9a-f]{24})?$/;

export async function readRepositoryPrinciples(
  scope: RepositoryPrinciplesScope,
  cut?: string
): Promise<RepositoryPrinciples> {
  const repository = scope.repository.toLowerCase();
  if (!repositoryPattern.test(repository)) {
    throw new Error(
      `Cannot establish the repository for architecture principles: ${scope.repository}`
    );
  }
  const git = async (source: string, ...args: string[]) => {
    const result = await captureCommand(["git", "-C", scope.checkout, ...args], {
      timeoutMs: 10_000,
      env: { ...process.env, GIT_NO_LAZY_FETCH: "1", GIT_NO_REPLACE_OBJECTS: "1" },
    });
    if (result.code !== 0) throw new Error(`Cannot read ${source} in ${repository}`);
    return result.stdout;
  };
  const remote = (await git("the checkout origin", "remote", "get-url", "origin")).trim();
  const origin = githubOrigin
    .exec(remote)?.[1]
    ?.replace(/\.git$/i, "")
    .toLowerCase();
  if (origin !== repository) {
    throw new Error(`The checkout does not identify the expected repository ${repository}`);
  }
  const snapshot = (
    await git(
      "the architecture revision",
      "log",
      "-1",
      "--no-show-signature",
      "--format=%H",
      ...(cut === undefined ? [] : [`--before=${cut}`]),
      "HEAD"
    )
  ).trim();
  if (!gitObject.test(snapshot))
    throw new Error(`No readable architecture revision in ${repository}`);

  const entries = await git("the architecture tree", "ls-tree", "-rtz", "--full-tree", snapshot);
  const files: ArchitectureFile[] = [];
  for (const entry of entries.split("\0")) {
    const separator = entry.indexOf("\t");
    const path = entry.slice(separator + 1);
    if (!architecturePath.test(path)) continue;
    const [mode, type, blob] = entry.slice(0, separator).split(" ");
    if (
      (mode !== "100644" && mode !== "100755") ||
      type !== "blob" ||
      !blob ||
      !gitObject.test(blob)
    ) {
      throw new Error(`Cannot read ${path} as a tracked file in ${repository}`);
    }
    const [revision, date] = (
      await git(
        path,
        "--literal-pathspecs",
        "log",
        "-1",
        "--no-show-signature",
        "--format=%H %cI",
        snapshot,
        "--",
        path
      )
    )
      .trim()
      .split(" ");
    if (!revision || !gitObject.test(revision) || !date || !Number.isFinite(Date.parse(date))) {
      throw new Error(`Cannot establish the revision for ${path} in ${repository}`);
    }
    const text = await git(path, "cat-file", "blob", blob);
    const encodedPath = path.split("/").map(encodeURIComponent).join("/");
    files.push({
      path,
      revision,
      date,
      text,
      source: `https://github.com/${repository}/blob/${revision}/${encodedPath}`,
    });
  }
  return {
    repository,
    files,
    root_missing: !files.some(({ path }) => path === "ARCHITECTURE.md"),
  };
}
