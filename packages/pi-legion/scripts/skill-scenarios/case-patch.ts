import { mkdir } from "node:fs/promises";
import { commitId } from "./record-values";

export const REPOSITORY = "cybermonklabs/legion";

/** Makes a detached checkout of `commit` in `directory`, a repository of its own with no remote. */
export type Checkout = (commit: string, directory: string) => Promise<void>;

export const gitEnvironment = {
  PATH: process.env.PATH,
  GIT_CONFIG_NOSYSTEM: "1",
  GIT_CONFIG_GLOBAL: "/dev/null",
  GIT_TERMINAL_PROMPT: "0",
  GIT_ALLOW_PROTOCOL: "https",
};

/** Git for the case's repository, the one way this tool runs it: hooks off, the pinned
 * environment, and stdout returned. */
export async function caseGit(
  cwd: string,
  args: string[],
  {
    patch,
    env = gitEnvironment,
  }: {
    /** Commands fed patch text can echo it on stderr. Report only the command and exit status. */
    patch?: Blob;
    env?: Readonly<Record<string, string | undefined>>;
  } = {}
): Promise<string> {
  const command = args[0];
  const proc = Bun.spawn(["git", "-c", "core.hooksPath=/dev/null", ...args], {
    cwd,
    env,
    stdin: patch ?? "ignore",
    stdout: "pipe",
    stderr: patch === undefined ? "inherit" : "ignore",
  });
  const [status, stdout] = await Promise.all([proc.exited, new Response(proc.stdout).text()]);
  if (status !== 0) throw new Error(`git ${command} exited ${status}`);
  return stdout;
}

/** Apply one format-patch to a detached checkout of commit and return its deterministic head. */
export async function applyRebuildPatch(
  commit: string,
  patch: string,
  cwd: string
): Promise<string> {
  const mail = new Blob([patch]);
  const info = await caseGit(cwd, ["mailinfo", "--encoding=UTF-8", "/dev/null", "/dev/null"], {
    patch: mail,
  });
  const name = /^Author: (.+)$/m.exec(info)?.[1];
  const email = /^Email: (.+)$/m.exec(info)?.[1];
  const date = /^Date: (.+)$/m.exec(info)?.[1];
  if (!name || !email || !date) throw new Error("the patch must name an author, email and date");
  await caseGit(cwd, ["am", "--no-3way", "--committer-date-is-author-date"], {
    patch: mail,
    env: {
      ...gitEnvironment,
      GIT_COMMITTER_NAME: name,
      GIT_COMMITTER_EMAIL: email,
    },
  });
  const [head, parent, ...others] = (await caseGit(cwd, ["show", "-s", "--format=%H %P", "HEAD"]))
    .trim()
    .split(" ");
  if (!head || head === commit || parent !== commit || others.length > 0) {
    throw new Error("the patch must produce exactly one commit with the case commit as its parent");
  }
  return commitId.parse(head);
}

/** Where a case's commits are fetched from, its own and the one Dispatch served (`world.served`):
 * `origin`, GitHub's copy of the case's repository by default, with git's environment `env`, the
 * pinned `gitEnvironment` by default. */
type CommitSource = { origin?: string; env?: Readonly<Record<string, string | undefined>> };

export const PUBLIC_ORIGIN = `https://github.com/${REPOSITORY}.git`;

export async function fetchPublic(
  commits: readonly string[],
  directory: string,
  { origin = PUBLIC_ORIGIN, env = gitEnvironment }: CommitSource = {}
): Promise<void> {
  await mkdir(directory);
  await caseGit(directory, ["init", "--quiet", "--template="], { env });
  await caseGit(directory, ["fetch", "--quiet", "--depth=1", "--no-tags", origin, ...commits], {
    env,
  });
}

/** The newest first-parent commit of main whose committer time is at or before `at`. Main's
 * first-parent chain records its successive tips, rather than the earlier commits of merged
 * branches. Fetch its history without blobs and remove fetchPublic's shallow boundary so a
 * case's own commit cannot hide a later tip at the moment. */
export async function mainAt(at: string, directory: string): Promise<string> {
  await caseGit(directory, [
    "fetch",
    "--quiet",
    "--filter=blob:none",
    "--unshallow",
    "--no-tags",
    PUBLIC_ORIGIN,
    "refs/heads/main",
  ]);
  const tip = await caseGit(directory, [
    "rev-list",
    "--first-parent",
    `--before=${at}`,
    "-1",
    "FETCH_HEAD",
  ]);
  return commitId.parse(tip.trim());
}

export async function checkoutDetached(
  commit: string,
  directory: string,
  env: CommitSource["env"] = gitEnvironment
): Promise<void> {
  await caseGit(directory, ["checkout", "--quiet", "--detach", commit], { env });
}

/** A detached checkout of a commit fetched from `source` (CommitSource), with no remote:
 * runStagedCase's own, of GitHub, by default. */
export function checkoutFrom(source: CommitSource = {}): Checkout {
  return async (commit, directory) => {
    await fetchPublic([commit], directory, source);
    await checkoutDetached(commit, directory, source.env);
  };
}
