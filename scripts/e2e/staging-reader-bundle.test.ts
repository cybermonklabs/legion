import { expect, test } from "bun:test";
import { rmSync } from "node:fs";
import { mkdir, mkdtemp, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";

const verify = join(import.meta.dir, "staging-reader-bundle.sh");

test("the protected checker accepts its exact bundle and refuses altered pins or sources", async () => {
  const fixture = await mkdtemp(join(tmpdir(), "staging-reader-bundle-"));
  try {
    const git = (...args: string[]) => Bun.spawnSync(["git", ...args], { cwd: fixture });
    expect(git("init", "-q").exitCode).toBe(0);
    await writeFile(join(fixture, ".gitignore"), "/node_modules/\n");
    await writeFile(
      join(fixture, "reader.ts"),
      'import { basename } from "node:path"; import { verdict } from "bundle-dep"; console.log(basename(verdict));\n'
    );
    await writeFile(
      join(fixture, "network-reader.ts"),
      'import { connect } from "node:net"; console.log(connect);\n'
    );
    await mkdir(join(fixture, "dep"));
    await writeFile(
      join(fixture, "dep/package.json"),
      '{"name":"bundle-dep","version":"1.0.0","type":"module","main":"index.js"}\n'
    );
    await writeFile(join(fixture, "dep/index.js"), 'export const verdict = "fixture";\n');
    await writeFile(
      join(fixture, "package.json"),
      '{"name":"bundle-fixture","private":true,"dependencies":{"bundle-dep":"file:./dep"}}\n'
    );
    const lock = Bun.spawnSync([process.execPath, "install", "--ignore-scripts"], {
      cwd: fixture,
    });
    expect(lock.exitCode).toBe(0);
    expect(
      git(
        "add",
        "--",
        ".gitignore",
        "dep",
        "reader.ts",
        "network-reader.ts",
        "package.json",
        "bun.lock"
      ).exitCode
    ).toBe(0);
    expect(
      git(
        "-c",
        "user.name=Fixture",
        "-c",
        "user.email=fixture@example.invalid",
        "-c",
        "commit.gpgsign=false",
        "-c",
        "core.hooksPath=/dev/null",
        "commit",
        "-qm",
        "fixture"
      ).exitCode
    ).toBe(0);
    const head = git("rev-parse", "HEAD").stdout.toString().trim();
    const compiled = Bun.spawnSync(
      [
        process.execPath,
        "build",
        "--target=bun",
        "--format=esm",
        "--packages=bundle",
        "--reject-unresolved",
        "--minify",
        "--sourcemap=none",
        "--env=disable",
        "reader.ts",
      ],
      { cwd: fixture }
    );
    expect(compiled.exitCode).toBe(0);
    const digest = new Bun.CryptoHasher("sha256").update(compiled.stdout).digest("hex");
    const revision = Bun.spawnSync([process.execPath, "--revision"]).stdout.toString().trim();
    function check(commit: string, pin: string, entry = "reader.ts") {
      return Bun.spawnSync(["bash", verify, commit, revision, entry, pin], { cwd: fixture });
    }
    const network = check(head, digest, "network-reader.ts");
    expect(network.exitCode).not.toBe(0);
    expect(network.stderr.toString()).toContain("outside the allowed file and path built-ins");
    const valid = check(head, digest);
    expect(valid.stderr.toString()).toBe("");
    expect(valid.exitCode).toBe(0);
    expect(valid.stdout.toString().trim()).toBe(digest);
    const wrongDigest = check(head, "1".repeat(64));
    expect(wrongDigest.exitCode).not.toBe(0);
    expect(wrongDigest.stderr.toString()).toContain("bundle digest mismatch");
    const wrongCommit = check("1".repeat(40), digest);
    expect(wrongCommit.exitCode).not.toBe(0);
    expect(wrongCommit.stderr.toString()).toContain("source commit mismatch");
    await writeFile(join(fixture, "reader.ts"), 'console.log("unreviewed source");\n');
    const dirty = check(head, digest);
    expect(dirty.exitCode).not.toBe(0);
    expect(dirty.stderr.toString()).toContain("source checkout is not pristine");
    expect(git("update-index", "--assume-unchanged", "reader.ts").exitCode).toBe(0);
    const indexBlind = git("status", "--porcelain");
    expect(indexBlind.exitCode).toBe(0);
    expect(indexBlind.stdout.toString()).toBe("");
    const pinned = check(head, digest);
    expect(pinned.stderr.toString()).toBe("");
    expect(pinned.exitCode).toBe(0);
    expect(pinned.stdout.toString().trim()).toBe(digest);
    await writeFile(join(fixture, ".git/info/attributes"), "/dep export-ignore\n");
    const pruned = check(head, digest);
    expect(pruned.exitCode).not.toBe(0);
    expect(pruned.stderr.toString()).toContain("cannot archive the exact tree");
  } finally {
    rmSync(fixture, { recursive: true, force: true });
  }
}, 120_000);
