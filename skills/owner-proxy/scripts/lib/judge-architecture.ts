import { captureCommand } from "./commands.ts";
import { readGitHubArchitecture } from "./judge-architecture-github.ts";
import {
  type ArchitectureFile,
  architectureFile,
  architecturePath,
  gitObject,
  trackedBlob,
} from "./judge-architecture-source.ts";

export interface RepositoryPrinciplesScope {
  checkout: string;
  repository: string;
}

export interface RepositoryPrinciples {
  repository: string;
  files: ArchitectureFile[];
  root_missing: boolean;
}

const repositoryPattern = /^[a-z\d][a-z\d-]*\/(?!\.{1,2}$)[a-z\d_.-]+$/i;
const githubOrigin =
  /^(?:https?:\/\/github\.com\/|ssh:\/\/git@github\.com\/|git@github\.com:)([^/?#]+\/[^/?#]+)\/?$/i;

function repositoryPrinciples(repository: string, files: ArchitectureFile[]): RepositoryPrinciples {
  files.sort((left, right) => (left.path < right.path ? -1 : left.path > right.path ? 1 : 0));
  return {
    repository,
    files,
    root_missing: !files.some(({ path }) => path === "ARCHITECTURE.md"),
  };
}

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
  const git = (...args: string[]) =>
    captureCommand(["git", "-C", scope.checkout, ...args], {
      timeoutMs: 10_000,
      env: { ...process.env, GIT_NO_LAZY_FETCH: "1", GIT_NO_REPLACE_OBJECTS: "1" },
    });
  const remote = await git("remote", "get-url", "origin");
  const origin =
    remote.code === 0
      ? githubOrigin
          .exec(remote.stdout.trim())?.[1]
          ?.replace(/\.git$/i, "")
          .toLowerCase()
      : undefined;
  if (origin !== repository) {
    try {
      return repositoryPrinciples(repository, await readGitHubArchitecture(repository, cut));
    } catch (error) {
      const reason = error instanceof Error ? error.message : String(error);
      throw new Error(
        `The checkout does not identify the expected repository ${repository}. ${reason}`
      );
    }
  }
  const gitRead = async (source: string, ...args: string[]) => {
    const result = await git(...args);
    if (result.code !== 0) throw new Error(`Cannot read ${source} in ${repository}`);
    return result.stdout;
  };
  const snapshot = (
    await gitRead(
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

  const entries = await gitRead(
    "the architecture tree",
    "ls-tree",
    "-rtz",
    "--full-tree",
    snapshot
  );
  const files: ArchitectureFile[] = [];
  for (const entry of entries.split("\0")) {
    const separator = entry.indexOf("\t");
    const path = entry.slice(separator + 1);
    if (!architecturePath.test(path)) continue;
    const [mode, type, sha] = entry.slice(0, separator).split(" ");
    const blob = trackedBlob(repository, path, mode, type, sha);
    const [revision, date] = (
      await gitRead(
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
    const text = await gitRead(path, "cat-file", "blob", blob);
    files.push(
      architectureFile(
        repository,
        { path, revision: revision ?? "", date: date ?? "", blob, text },
        cut
      )
    );
  }
  return repositoryPrinciples(repository, files);
}
