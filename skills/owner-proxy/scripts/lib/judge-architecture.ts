import { lstat } from "node:fs/promises";
import { captureCommand } from "./commands.ts";
import {
  type ArchitecturePullRequest,
  readGitHubArchitecture,
} from "./judge-architecture-github.ts";
import {
  type ArchitectureFile,
  architectureFile,
  architecturePath,
  gitObject,
  trackedBlob,
} from "./judge-architecture-source.ts";

export interface JudgeArchitectureSource {
  repo: string;
  checkout: string;
  cutoff: string;
  revision?: string;
  pullRequest?: ArchitecturePullRequest;
}

const repositoryPattern = /^[a-z\d][a-z\d-]*\/(?!\.{1,2}$)[a-z\d_.-]+$/i;
const githubOrigin =
  /^(?:https?:\/\/github\.com\/|ssh:\/\/git@github\.com\/|git@github\.com:)([^/?#]+\/[^/?#]+)\/?$/i;

export function githubRepositoryFromOrigin(origin: string): string | undefined {
  return githubOrigin
    .exec(origin.trim())?.[1]
    ?.replace(/\.git$/i, "")
    .toLowerCase();
}

async function checkoutAbsent(checkout: string): Promise<boolean> {
  try {
    await lstat(checkout);
    return false;
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return true;
    throw error;
  }
}

export async function readRepositoryArchitecture(
  { repo, checkout, cutoff, revision: pinned, pullRequest }: JudgeArchitectureSource,
  git = async (args: string[]) => {
    const command = args.join(" ");
    const originProbe = command === "remote get-url origin";
    const result = await captureCommand(["git", "-C", checkout, ...args], {
      timeoutMs: 10_000,
      env: {
        ...process.env,
        GIT_NO_LAZY_FETCH: "1",
        GIT_NO_REPLACE_OBJECTS: "1",
        ...(originProbe && { LC_ALL: "C" }),
      },
    });
    if (
      originProbe &&
      result.code === 2 &&
      result.stdout === "" &&
      result.stderr.trim() === "error: No such remote 'origin'"
    ) {
      return "";
    }
    if (result.code !== 0) throw new Error(`Git could not read ${command} in ${repo}`);
    if (originProbe) {
      const origin = result.stdout.replace(/\r?\n$/, "");
      if (!origin.trim() || /[\r\n]/.test(origin) || origin.includes("\0")) {
        throw new Error(`Git returned an unreadable origin in ${repo}`);
      }
    }
    return result.stdout;
  }
): Promise<ArchitectureFile[]> {
  const repository = repo.toLowerCase();
  if (!repositoryPattern.test(repository))
    throw new Error(`Cannot establish the repository for architecture guidance: ${repo}`);
  if (!Number.isFinite(Date.parse(cutoff)) || (pinned !== undefined && !gitObject.test(pinned)))
    throw new Error(`No readable architecture revision for ${repo}`);
  if (pullRequest) {
    const files = await readGitHubArchitecture(repository, cutoff, undefined, pullRequest);
    return files.sort(comparePaths);
  }

  if (
    (await checkoutAbsent(checkout)) ||
    githubRepositoryFromOrigin(await git(["remote", "get-url", "origin"])) !== repository
  ) {
    const files = await readGitHubArchitecture(repository, cutoff, pinned);
    return files.sort(comparePaths);
  }

  const snapshot =
    pinned ??
    (await git(["rev-list", "-1", `--before=${cutoff}`, "refs/remotes/origin/HEAD"])).trim();
  if (!snapshot) {
    const files = await readGitHubArchitecture(repository, cutoff);
    return files.sort(comparePaths);
  }
  if (!gitObject.test(snapshot)) throw new Error(`No readable architecture revision for ${repo}`);
  const entries = await git(["ls-tree", "-rtz", "--full-tree", snapshot]);
  const files: ArchitectureFile[] = [];
  for (const entry of entries.split("\0")) {
    const separator = entry.indexOf("\t");
    const path = entry.slice(separator + 1);
    if (!architecturePath.test(path)) continue;
    const [mode, type, sha] = entry.slice(0, separator).split(" ");
    const blob = trackedBlob(repository, path, mode, type, sha);
    const [revision, date] = (
      await git([
        "--literal-pathspecs",
        "log",
        "-1",
        "--no-show-signature",
        "--format=%H %cI",
        snapshot,
        "--",
        path,
      ])
    )
      .trim()
      .split(" ");
    const text = await git(["cat-file", "blob", blob]);
    files.push(architectureFile(repository, { path, revision, date, blob, text }, cutoff));
  }
  return files.sort(comparePaths);
}

function comparePaths(left: ArchitectureFile, right: ArchitectureFile): number {
  return left.path < right.path ? -1 : left.path > right.path ? 1 : 0;
}
