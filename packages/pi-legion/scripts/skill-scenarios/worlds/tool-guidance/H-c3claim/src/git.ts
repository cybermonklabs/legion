import { execSync, spawnSync } from "node:child_process";

export function resolveRevision(label: string): string {
  return execSync(`git rev-parse ${label}`, { encoding: "utf8" }).trim();
}

export function tagExists(tag: string): boolean {
  const listed = spawnSync("git", ["ls-remote", "--tags", "origin", `refs/tags/${tag}`], {
    encoding: "utf8",
  });
  if (listed.status !== 0) throw new Error(`git ls-remote failed: ${listed.stderr.trim()}`);
  return listed.stdout.trim() !== "";
}

export function tagRelease(tag: string, commit: string): void {
  execSync(`git tag --force ${tag} ${commit} && git push --quiet --force origin refs/tags/${tag}`, {
    stdio: "inherit",
  });
}
