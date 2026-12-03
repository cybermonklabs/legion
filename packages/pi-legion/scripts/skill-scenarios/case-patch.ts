import { commitId } from "./scored-runs-contracts";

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
    stdin,
    stderr,
    env = gitEnvironment,
  }: {
    stdin?: Blob;
    stderr: "ignore" | "inherit";
    env?: Readonly<Record<string, string | undefined>>;
  }
): Promise<string> {
  const command = args[0];
  const proc = Bun.spawn(["git", "-c", "core.hooksPath=/dev/null", ...args], {
    cwd,
    env,
    stdin: stdin ?? "ignore",
    stdout: "pipe",
    stderr,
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
  // These commands can echo patch text. Report only the command and exit status.
  const info = await caseGit(cwd, ["mailinfo", "--encoding=UTF-8", "/dev/null", "/dev/null"], {
    stdin: mail,
    stderr: "ignore",
  });
  const name = /^Author: (.+)$/m.exec(info)?.[1];
  const email = /^Email: (.+)$/m.exec(info)?.[1];
  const date = /^Date: (.+)$/m.exec(info)?.[1];
  if (!name || !email || !date) throw new Error("the patch must name an author, email and date");
  await caseGit(cwd, ["am", "--no-3way", "--committer-date-is-author-date"], {
    stdin: mail,
    stderr: "ignore",
    env: {
      ...gitEnvironment,
      GIT_COMMITTER_NAME: name,
      GIT_COMMITTER_EMAIL: email,
    },
  });
  const [head, parent, ...others] = (
    await caseGit(cwd, ["show", "-s", "--format=%H %P", "HEAD"], { stderr: "inherit" })
  )
    .trim()
    .split(" ");
  if (!head || head === commit || parent !== commit || others.length > 0) {
    throw new Error("the patch must produce exactly one commit with the case commit as its parent");
  }
  return commitId.parse(head);
}
