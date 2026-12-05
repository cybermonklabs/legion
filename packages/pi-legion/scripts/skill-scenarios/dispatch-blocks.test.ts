import { expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import path from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { buildDispatchBlocks, ENVOY_MODULE, openDispatchBlocks } from "./dispatch-blocks";
import { repositoryParser } from "./dispatch-fixtures";

const fresh = temporaryDirectories("skill-scenarios-dispatch-blocks");

/** The tests' parser, built once at load from this repository's envoy module. */
const built = repositoryParser();

// Catches: a module dispatch-blocks.go does not build against answered with a parser anyway, or
// refused with an error that does not name the build's own, so a case whose commit cannot build
// the program would read as one another parser answered; or a parser that names another commit
// than the one it was built from. The control is this repository's envoy module, which the tests
// build the program in.
test("a module the program does not build against is a rig error naming the build's error", () => {
  const module = fresh();
  writeFileSync(path.join(module, "go.mod"), "module github.com/sjawhar/envoy\n\ngo 1.27.3\n");
  const commit = "b".repeat(40);
  expect(() => buildDispatchBlocks(module, commit, path.join(fresh(), "dispatch-blocks"))).toThrow(
    new RegExp(`^dispatch-blocks\\.go does not build against ${module} at ${commit}: .+`, "s")
  );
  const head = Bun.spawnSync(["git", "rev-parse", "HEAD"], { cwd: ENVOY_MODULE });
  expect(built.commit).toBe(head.stdout.toString().trim());
  expect(openDispatchBlocks(built.binary).commit).toBe(built.commit);
}, 120_000);
