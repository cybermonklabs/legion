import { mkdir } from "node:fs/promises";
import { z } from "zod";
import { type Fetch, parseInstant } from "./production-dispatch";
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

const PUBLIC_ORIGIN = `https://github.com/${REPOSITORY}.git`;

export const GITHUB_NAME = /^[A-Za-z0-9-]+\/(?!\.\.?$)[A-Za-z0-9._-]+$/;

/** This environment is for the trusted fetch only. It contains routes to the role's scoped
 * credential helper, not the credentials, and is never used as the replay agent's environment. */
export function repositoryCommitSource(
  repository: string,
  env: Readonly<Record<string, string | undefined>>
): CommitSource {
  if (!GITHUB_NAME.test(repository))
    throw new Error("a case repository must name a GitHub owner and repository");
  if (repository === REPOSITORY) return {};
  if (!env.LEGION_GH_OWNERS_DIR)
    throw new Error("a fleet repository fetch needs the issue pod's GitHub role bundle");
  return {
    origin: `https://github.com/${repository}.git`,
    env: {
      ...gitEnvironment,
      PATH: env.PATH,
      LEGION_GH_OWNERS_DIR: env.LEGION_GH_OWNERS_DIR,
      GH_CONFIG_DIR: env.GH_CONFIG_DIR,
      GIT_CONFIG_COUNT: "3",
      GIT_CONFIG_KEY_0: "credential.https://github.com.helper",
      GIT_CONFIG_VALUE_0: "!legion git-credential",
      GIT_CONFIG_KEY_1: "credential.https://github.com.useHttpPath",
      GIT_CONFIG_VALUE_1: "true",
      GIT_CONFIG_KEY_2: "credential.interactive",
      GIT_CONFIG_VALUE_2: "false",
    },
  };
}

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

/** GitHub's repository activity of main, newest first, 100 pushes a page. */
export const MAIN_ACTIVITY = `https://api.github.com/repos/${REPOSITORY}/activity?ref=refs%2Fheads%2Fmain&per_page=100`;

/** The GitHub token `env` sets for the reads of this tool, none where it sets none: `GH_TOKEN`,
 * else `GITHUB_TOKEN`, an empty value passed over, as the gh commands of this repository take a
 * caller's token (packages/daemon/cmd/legion/gh.go). GitHub answers 60 reads an hour from one
 * address with no token and 5,000 an hour on one. */
export function githubToken(env: Readonly<Record<string, string | undefined>>): string | undefined {
  return [env.GH_TOKEN, env.GITHUB_TOKEN].find((token) => token !== undefined && token !== "");
}

/** Why GitHub's record of the pushes to main cannot tell main's tip at a case's moment: the stage
 * records the reason in `rebuild.jsonl` and refuses the case (rebuild.ts). */
export class MainAtRefusal extends Error {}

/** One update of main as GitHub's repository activity lists it, with the time it records, to the
 * second, as `pushed`, in nanoseconds. */
const MainPush = z
  .object({
    before: commitId,
    after: commitId,
    ref: z.literal("refs/heads/main"),
    timestamp: z.string(),
  })
  .transform((push, context) => {
    const pushed = parseInstant(push.timestamp);
    if (pushed !== undefined) return { ...push, pushed };
    context.addIssue({ code: "custom", path: ["timestamp"], message: "not an RFC 3339 time" });
    return z.NEVER;
  });
type MainPush = z.infer<typeof MainPush>;

/** The pushes to main, newest first, from MAIN_ACTIVITY and then each page its answer's `next`
 * link names, each read with `token` where one is given (githubToken). An answer that is not 2xx,
 * or is not a list of pushes to main, stops the read, naming it. */
async function* mainPushes(read: Fetch, token: string | undefined): AsyncGenerator<MainPush> {
  const headers = {
    accept: "application/vnd.github+json",
    ...(token === undefined ? {} : { authorization: `Bearer ${token}` }),
  };
  let url: string | undefined = MAIN_ACTIVITY;
  while (url !== undefined) {
    const answer = await read(url, { headers });
    if (!answer.ok) throw new Error(`GET ${url} answered ${answer.status}`);
    const page = z.array(MainPush).safeParse(await answer.json().catch(() => undefined));
    if (!page.success) {
      throw new Error(
        `GET ${url} answered no page of main's pushes: ${z.prettifyError(page.error)}`
      );
    }
    yield* page.data;
    url = /<([^>]+)>;\s*rel="next"/.exec(answer.headers.get("link") ?? "")?.[1];
  }
}

const SECOND = 1_000_000_000n;

/**
 * Main's tip at the instant `at`, from GitHub's record of the pushes to main read with `read`: the
 * `after` of the newest push at or before `at`. Main's commits cannot tell it: GitHub's merge
 * queue lands a commit on main after its committer time, often hours after, and several
 * first-parent commits in one push. The read stops at the page that holds that push.
 *
 * It refuses the moment (MainAtRefusal) where the record cannot tell main's tip then: the record
 * ends before `at`, since GitHub keeps limited activity; the push after that push does not start
 * where it left main, so the record lacks a push between the two; or either of the two is recorded
 * within a second of `at`, since a push GitHub records at a second may have come at any instant
 * within a second of it. A break between two later pushes leaves main's tip at `at` known.
 *
 * Each page is read with `token` where one is given, the token the environment set (githubToken).
 */
export function mainAtFrom(read: Fetch, token?: string): (at: string) => Promise<string> {
  return async (at) => {
    const moment = parseInstant(at);
    if (moment === undefined) throw new Error(`the moment ${at} is not an RFC 3339 time`);
    let later: MainPush | undefined;
    for await (const push of mainPushes(read, token)) {
      if (push.pushed > moment) {
        later = push;
        continue;
      }
      if (later !== undefined && later.before !== push.after) {
        throw new MainAtRefusal(
          `GitHub's activity of main holds no push between its push at ${push.timestamp}, which left it at ${push.after}, and its push at ${later.timestamp}, which starts at ${later.before}, so its tip at the moment ${at} is unknown`
        );
      }
      const near = [push, later].find(
        (each) =>
          each !== undefined &&
          (each.pushed > moment ? each.pushed - moment : moment - each.pushed) < SECOND
      );
      if (near !== undefined) {
        throw new MainAtRefusal(
          `main's push at ${near.timestamp}, which GitHub records to the second, is within a second of the moment ${at}`
        );
      }
      return push.after;
    }
    throw new MainAtRefusal(
      later === undefined
        ? "GitHub's activity of main holds no push"
        : `GitHub's activity of main reaches back only to its push at ${later.timestamp}, after the moment ${at}`
    );
  };
}

/** mainAtFrom, reading GitHub with the global fetch, on the token `env` sets (githubToken). */
export const mainAtWith = (env: Readonly<Record<string, string | undefined>>) =>
  mainAtFrom(fetch, githubToken(env));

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
