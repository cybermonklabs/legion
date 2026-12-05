import { expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { spawnWithinAsync } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { buildDispatchBlocks, ENVOY_MODULE } from "./dispatch-blocks";
import { repositoryParser } from "./dispatch-fixtures";
import { SCRIPT_RUN } from "./test-limit";

const fresh = temporaryDirectories("skill-scenarios-dispatch-blocks");

/** The tests' parser, built from this repository's envoy module or opened where a build is kept. */
const built = repositoryParser();

// Catches: a module dispatch-blocks.go does not build against answered with a parser anyway, or
// refused with an error that does not name the build's own, so a case whose commit cannot build
// the program would read as one another parser answered; or a parser, built or kept, that
// another commit stamped than the one it is opened for. The control is this repository's envoy
// module, which the tests build the program in.
test("a module the program does not build against is a rig error naming the build's error", () => {
  const module = fresh();
  writeFileSync(path.join(module, "go.mod"), "module github.com/sjawhar/envoy\n\ngo 1.27.3\n");
  const commit = "b".repeat(40);
  expect(() => buildDispatchBlocks(module, commit, path.join(fresh(), "dispatch-blocks"))).toThrow(
    new RegExp(`^dispatch-blocks\\.go does not build against ${module} at ${commit}: .+`, "s")
  );
  const head = Bun.spawnSync(["git", "rev-parse", "HEAD"], { cwd: ENVOY_MODULE });
  expect(built.commit).toBe(head.stdout.toString().trim());
}, 120_000);

// Catches: two calls of one commit at once that each build the parser, as the --parallel workers
// of a test run, or two runs of a case, would without the lock; a call that opens a build before
// it is whole; or a waiting call that answers another parser than the one built. Each call here
// is a process of its own, whose build stands in for go's: it notes itself, waits, then writes a
// program that prints the commit.
test("two calls of one commit at once give one kept build, which both open", async () => {
  const directory = fresh();
  const builds = path.join(fresh(), "builds");
  writeFileSync(builds, "");
  const commit = "c".repeat(40);
  const script = [
    `import { appendFileSync, writeFileSync } from "node:fs";`,
    `import { keptDispatchBlocks } from ${JSON.stringify(path.join(import.meta.dir, "dispatch-blocks.ts"))};`,
    `const parser = keptDispatchBlocks(${JSON.stringify(directory)}, ${JSON.stringify(commit)}, (binary) => {`,
    `  appendFileSync(${JSON.stringify(builds)}, "built\\n");`,
    "  Bun.sleepSync(1000);",
    `  writeFileSync(binary, "#!/bin/sh\\necho ${commit}\\n", { mode: 0o755 });`,
    "});",
    `console.error(JSON.stringify([parser.binary, parser.commit]));`,
  ].join("\n");
  const call = () =>
    spawnWithinAsync({ ...SCRIPT_RUN, part: "keptDispatchBlocks" }, [
      process.execPath,
      "-e",
      script,
    ]);
  const calls = await Promise.all([call(), call()]);
  expect(calls.map(({ exitCode }) => exitCode)).toEqual([0, 0]);
  const opened = calls.map(({ stderr }) => JSON.parse(stderr.trim().split("\n").at(-1) ?? ""));
  expect(opened[0]).toEqual(opened[1]);
  expect(opened[0]?.[1]).toBe(commit);
  expect(readFileSync(builds, "utf8")).toBe("built\n");
}, 60_000);
