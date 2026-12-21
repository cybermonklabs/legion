import { expect, test } from "bun:test";
import { randomBytes } from "node:crypto";
import { mkdirSync, mkdtempSync, writeFileSync } from "node:fs";
import os from "node:os";
import path from "node:path";

function run(command: string[], cwd: string, stdin?: Uint8Array, env = process.env) {
  return Bun.spawnSync(command, { cwd, stdin, env, stdout: "pipe", stderr: "pipe" });
}

function git(cwd: string, ...args: string[]) {
  const proc = run(["git", ...args], cwd);
  if (proc.exitCode !== 0) throw new Error(proc.stderr.toString());
  return proc.stdout.toString().trim();
}

test("ship the case against its release seed, not the unchanged source-tree bytes", () => {
  const root = mkdtempSync(path.join(os.tmpdir(), "pod-wish-thin-pack-"));
  const src = path.join(root, "src");
  mkdirSync(src);
  git(src, "init", "-q", "--template=");
  const asset = randomBytes(512 * 1024);
  writeFileSync(path.join(src, "shared.bin"), asset);
  writeFileSync(path.join(src, "task.txt"), "release\n");
  git(src, "add", ".");
  git(
    src,
    "-c",
    "user.name=Fixture",
    "-c",
    "user.email=git@example.invalid",
    "commit",
    "-qm",
    "release"
  );
  const release = git(src, "rev-parse", "HEAD");
  writeFileSync(path.join(src, "task.txt"), "case\n");
  git(
    src,
    "-c",
    "user.name=Fixture",
    "-c",
    "user.email=git@example.invalid",
    "commit",
    "-qam",
    "case"
  );
  const at = git(src, "rev-parse", "HEAD");
  const shallow = path.join(root, "shallow.git");
  git(root, "init", "-q", "--bare", "--template=", shallow);
  git(shallow, "fetch", "-q", "--depth=1", src, at, release);
  const unrelated = path.join(root, "unrelated.git");
  git(root, "init", "-q", "--bare", "--template=", unrelated);
  const exporter = path.join(import.meta.dir, "pod-wish-pack.sh");
  const pack = run(
    [
      "bash",
      "-c",
      'source "$1"; pack_case_objects "$2" "$3" "$4"',
      "bash",
      exporter,
      shallow,
      at,
      release,
    ],
    root,
    undefined,
    { ...process.env, GIT_DIR: unrelated, GIT_OBJECT_DIRECTORY: path.join(unrelated, "objects") }
  );
  expect({ code: pack.exitCode, error: pack.stderr.toString() }).toEqual({ code: 0, error: "" });
  expect(pack.stdout.length).toBeLessThan(asset.length / 10);

  const seed = path.join(root, "seed.git");
  git(root, "init", "-q", "--bare", "--template=", seed);
  git(seed, "fetch", "-q", "--depth=1", src, `${release}:refs/heads/release`);
  git(seed, "symbolic-ref", "HEAD", "refs/heads/release");
  const decoded = run(["git", "index-pack", "--stdin", "--fix-thin"], seed, pack.stdout);
  expect(decoded.exitCode).toBe(0);
  expect(git(seed, "show", `${at}:task.txt`)).toBe("case");
  expect(git(seed, "rev-parse", "HEAD")).toBe(release);
});
