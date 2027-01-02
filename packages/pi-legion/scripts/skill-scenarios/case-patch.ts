import { mkdir } from "node:fs/promises";
import { commitId } from "./record-values";

export const REPOSITORY = "cybermonklabs/legion";

export type Checkout = (commit: string, directory: string) => Promise<void>;

export const gitEnvironment = {
  PATH: process.env.PATH,
  GIT_CONFIG_NOSYSTEM: "1",
  GIT_CONFIG_GLOBAL: "/dev/null",
  GIT_TERMINAL_PROMPT: "0",
  GIT_ALLOW_PROTOCOL: "https",
};

export async function caseGit(
  cwd: string,
  args: string[],
  {
    patch,
    env = gitEnvironment,
  }: {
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

type CommitSource = { origin?: string; env?: Readonly<Record<string, string | undefined>> };

const PUBLIC_ORIGIN = `https://github.com/${REPOSITORY}.git`;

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

export async function checkoutDetached(
  commit: string,
  directory: string,
  env: CommitSource["env"] = gitEnvironment
): Promise<void> {
  await caseGit(directory, ["checkout", "--quiet", "--detach", commit], { env });
}

export function checkoutFrom(source: CommitSource = {}): Checkout {
  return async (commit, directory) => {
    await fetchPublic([commit], directory, source);
    await checkoutDetached(commit, directory, source.env);
  };
}
