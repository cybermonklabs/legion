// The graph repository's commits, read from a git directory on disk or from GitHub.
import { captureCommand } from "../owner-proxy/graph/commands.ts";
import type { GhGet } from "../owner-proxy/graph/coverage.ts";
import { field } from "../owner-proxy/graph/json.ts";
import { Unreadable } from "../owner-proxy/graph/source.ts";
import { message } from "./findings.ts";
import { inside } from "./window.ts";

/** Runs git with `args` and answers its stdout as it printed it; a failed run throws. */
export type Git = (args: string[]) => Promise<string>;

const GITHUB_PAGE = 100;
export const GIT_TIMEOUT_MS = 120_000;

/** Runs `bin` as git, with `env` as its whole environment when given. */
export function gitRunner(bin: string, env?: Record<string, string | undefined>): Git {
  return async (args) => {
    const r = await captureCommand([bin, ...args], { timeoutMs: GIT_TIMEOUT_MS, env });
    const command = `git ${args.join(" ")}`;
    if (r.timedOut) throw new Error(`${command} ran past ${GIT_TIMEOUT_MS / 1000} s`);
    if (r.code !== 0) {
      throw new Error(`${command} exited ${r.code}: ${r.stderr.trim().split("\n")[0] ?? ""}`);
    }
    return r.stdout;
  };
}

interface Commit {
  sha: string;
  at: string;
  message: string;
}

export interface Commits {
  name: string;
  between: (from: Date, to: Date) => Promise<Commit[]>;
  fileAt: (sha: string, path: string) => Promise<string>;
}

export function gitCommits(gitDir: string, git: Git): Commits {
  const run = async (args: string[], what: string): Promise<string> => {
    try {
      return await git(["--git-dir", gitDir, ...args]);
    } catch (error) {
      throw new Unreadable(`${what} in ${gitDir} failed: ${message(error)}`);
    }
  };
  return {
    name: gitDir,
    async between(from, to) {
      // Every ref, and no date for git to stop its walk at: the window is applied here.
      const out = await run(["log", "--all", "--format=%H%x1f%cI%x1f%B%x1e"], "git log");
      const commits: Commit[] = [];
      for (const record of out.split("\x1e")) {
        if (record.trim() === "") continue;
        const [sha, at, body] = record.replace(/^\n/, "").split("\x1f");
        if (sha === undefined || at === undefined || body === undefined) {
          throw new Unreadable(`git log in ${gitDir} printed a commit it cannot read`);
        }
        if (inside(at, from, to)) commits.push({ sha, at, message: body });
      }
      return commits;
    },
    fileAt: (sha, path) => run(["show", `${sha}:${path}`], `git show ${sha}:${path}`),
  };
}

/** GitHub's `since`/`until` take whole seconds, so the bounds widen to the next second out. */
function githubTime(date: Date, up: boolean): string {
  const seconds = (up ? Math.ceil : Math.floor)(date.getTime() / 1000);
  return new Date(seconds * 1000).toISOString().replace(".000Z", "Z");
}

export function githubCommits(repository: string, gh: GhGet): Commits {
  const read = async (path: string): Promise<unknown> => {
    let r: { status: number; body: unknown };
    try {
      r = await gh(path);
    } catch (error) {
      throw new Unreadable(`${path} failed: ${message(error)}`);
    }
    if (r.status !== 200) throw new Unreadable(`${path} answered ${r.status}`);
    return r.body;
  };
  return {
    name: repository,
    async between(from, to) {
      const commits: Commit[] = [];
      for (let page = 1; ; page++) {
        const path = `repos/${repository}/commits?since=${githubTime(from, false)}&until=${githubTime(to, true)}&per_page=${GITHUB_PAGE}&page=${page}`;
        const body = await read(path);
        if (!Array.isArray(body)) throw new Unreadable(`${path} answered no list of commits`);
        for (const row of body) {
          const sha = field(row, "sha");
          const text = field(field(row, "commit"), "message");
          const at = field(field(field(row, "commit"), "committer"), "date");
          if (typeof sha !== "string" || typeof text !== "string" || typeof at !== "string") {
            throw new Unreadable(`${path} answered a commit with no sha, message or date`);
          }
          if (inside(at, from, to)) commits.push({ sha, at, message: text });
        }
        if (body.length < GITHUB_PAGE) return commits;
      }
    },
    async fileAt(sha, path) {
      const route = `repos/${repository}/contents/${path.split("/").map(encodeURIComponent).join("/")}?ref=${sha}`;
      const body = await read(route);
      const content = field(body, "content");
      if (field(body, "encoding") !== "base64" || typeof content !== "string") {
        throw new Unreadable(`${route} answered no base64 content`);
      }
      return Buffer.from(content, "base64").toString("utf8");
    },
  };
}
