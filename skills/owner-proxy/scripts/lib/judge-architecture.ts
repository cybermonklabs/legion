import { captureCommand } from "./commands.ts";

export interface JudgeArchitectureSource {
  repo: string;
  checkout: string;
  cutoff: string;
  revision?: string;
}

export async function readRepositoryArchitecture(
  { repo, checkout, cutoff, revision: pinned }: JudgeArchitectureSource,
  git = async (args: string[]) => {
    const result = await captureCommand(["git", "-C", checkout, ...args], { timeoutMs: 10_000 });
    if (result.code !== 0) throw new Error(`Git could not read ${args.join(" ")} in ${repo}`);
    return result.stdout;
  }
) {
  const remote = (await git(["remote", "get-url", "origin"])).trim().replace(/\.git$/, "");
  if (!remote.endsWith(`/${repo}`) && remote !== `git@github.com:${repo}`)
    throw new Error(`The checkout does not identify repository ${repo}`);
  const revision = pinned ?? (await git(["rev-list", "-1", `--before=${cutoff}`, "HEAD"])).trim();
  if (!/^[0-9a-f]{40}$/.test(revision))
    throw new Error(`No readable architecture revision for ${repo}`);
  const paths = (await git(["ls-tree", "-r", "-z", "--name-only", revision]))
    .split("\0")
    .filter((path) => path === "ARCHITECTURE.md" || path.endsWith("/ARCHITECTURE.md"));
  const files = [];
  for (const path of paths) {
    const text = await git(["show", `${revision}:${path}`]);
    const encoded = path.split("/").map(encodeURIComponent).join("/");
    files.push({ source: `https://github.com/${repo}/blob/${revision}/${encoded}`, text });
  }
  return files;
}
