import { setDefaultTimeout } from "bun:test";
import { spawnSync } from "node:child_process";
import { cpSync, mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

// A test makes a repository and runs git and bun in it, which a busy machine can stretch past the
// default five seconds.
setDefaultTimeout(30_000);

const ROOT = join(import.meta.dir, "..");
const AUTHOR = ["-c", "user.name=relkit", "-c", "user.email=relkit@example.invalid"];

export function git(cwd: string, ...args: string[]): string {
  const result = spawnSync("git", args, { cwd, encoding: "utf8" });
  if (result.status !== 0) throw new Error(`git ${args.join(" ")}: ${result.stderr}`);
  return result.stdout.trim();
}

export function commit(cwd: string, message: string): string {
  git(cwd, ...AUTHOR, "commit", "--quiet", "--allow-empty", "--all", "-m", message);
  return git(cwd, "rev-parse", "HEAD");
}

export interface Repo {
  work: string;
  origin: string;
  remove(): void;
}

// A repository holding this tree's sources, notes and releases, whose origin is a bare repository
// of its own, as a release job checks it out.
export function releaseRepo(): Repo {
  const dir = mkdtempSync(join(tmpdir(), "relkit-"));
  const origin = join(dir, "origin.git");
  const work = join(dir, "work");
  for (const path of ["package.json", "src", "notes", "releases"]) {
    cpSync(join(ROOT, path), join(work, path), { recursive: true });
  }
  git(work, "init", "--quiet", "--initial-branch=main");
  git(work, "add", ".");
  git(work, ...AUTHOR, "commit", "--quiet", "-m", "the release");
  git(dir, "clone", "--quiet", "--bare", work, origin);
  git(work, "remote", "add", "origin", origin);
  return { work, origin, remove: () => rmSync(dir, { recursive: true, force: true }) };
}

export function relkit(cwd: string, ...args: string[]) {
  const result = spawnSync(process.execPath, args, { cwd, encoding: "utf8" });
  return { status: result.status, stdout: result.stdout, stderr: result.stderr };
}

export function tagOf(repo: Repo, tag: string): string | null {
  const result = spawnSync("git", ["rev-parse", "--quiet", "--verify", `refs/tags/${tag}`], {
    cwd: repo.origin,
    encoding: "utf8",
  });
  return result.status === 0 ? result.stdout.trim() : null;
}
