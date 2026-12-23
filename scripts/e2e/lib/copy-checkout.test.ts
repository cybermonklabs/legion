import { expect } from "bun:test";
import { existsSync, mkdirSync, readFileSync, readlinkSync, symlinkSync } from "node:fs";
import { join } from "node:path";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { gitBinary } from "@legion/test-fixtures/version-control-tools";

const host = hostGate({ programs: ["git", "tar"] });
const scratch = temporaryDirectories("copy-checkout-test");
const helper = join(import.meta.dir, "copy-checkout.sh");

host.test("copies working files and symlinks but skips deleted and ignored paths", async () => {
  const dir = scratch();
  const source = join(dir, "source checkout");
  const tree = join(dir, "control copy");
  const bin = join(dir, "bin");
  for (const path of [source, tree, bin]) mkdirSync(path);
  symlinkSync(await gitBinary(dir), join(bin, "git"));

  const result = Bun.spawnSync(
    [
      "bash",
      "-c",
      `set -euo pipefail
(
  cd "$2"
  git init -q .
  printf 'ignored.txt\\n' >.gitignore
  printf 'kept\\n' >kept.txt
  printf 'before\\n' >edited.txt
  printf 'gone\\n' >deleted.txt
  ln -s missing-target dangling-link
  git add .
  printf 'after\\n' >edited.txt
  rm deleted.txt
  printf 'new\\n' >$'-untracked\\nfile.txt'
  printf 'skip\\n' >ignored.txt
)
. "$1"
copy_checkout "$2" "$3"`,
      "copy-checkout",
      helper,
      source,
      tree,
    ],
    {
      cwd: dir,
      env: {
        ...versionControlEnvironment(join(dir, "home")),
        PATH: `${bin}:${process.env.PATH ?? ""}`,
      },
    }
  );

  expect({ code: result.exitCode, err: result.stderr.toString() }).toEqual({ code: 0, err: "" });
  expect(readFileSync(join(tree, "kept.txt"), "utf8")).toBe("kept\n");
  expect(readFileSync(join(tree, "edited.txt"), "utf8")).toBe("after\n");
  expect(readFileSync(join(tree, "-untracked\nfile.txt"), "utf8")).toBe("new\n");
  expect(readlinkSync(join(tree, "dangling-link"))).toBe("missing-target");
  expect(existsSync(join(tree, ".gitignore"))).toBe(true);
  expect(existsSync(join(tree, ".git"))).toBe(false);
  expect(existsSync(join(tree, "deleted.txt"))).toBe(false);
  expect(existsSync(join(tree, "ignored.txt"))).toBe(false);
});
