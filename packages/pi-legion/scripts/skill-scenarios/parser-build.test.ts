import { expect, test } from "bun:test";
import { access, mkdir, readFile, symlink } from "node:fs/promises";
import path from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { DispatchBlocks, ENVOY_MODULE } from "./dispatch-blocks";
import { docsGlueForm, glueForm, parserDeclarations } from "./dispatch-blocks-glue";
import { checkParserBuild, type ParserBuildCheck } from "./parser-build";
import { rebuild } from "./rebuild";
import { RebuildCase } from "./rebuild-case";

const fresh = temporaryDirectories("skill-parser-build");

// Catches a case staged before its parser builds, a check at the owner's commit instead of the
// served one, a lost first compiler error, or a check whose disposable binary is kept for a run.
test("the stage refuses an unbuildable parser at the run's commit and records its first error without staging", async () => {
  const own = "c".repeat(40);
  const served = "d".repeat(40);
  const input = RebuildCase.parse({
    id: "parser-refusal",
    issue: { key: "DEMO-21", repository: "cybermonklabs/legion" },
    commit: own,
    at: "2026-01-01T00:00:00Z",
    session: { path: "/sessions/example.jsonl", entry: "task" },
    world: {
      role: "architect",
      moment: "planning",
      steps: ["implementer", "reviewer"],
      github: [],
      writes: "answered",
      served,
    },
  });
  const directory = fresh();
  const checked: string[] = [];
  const binaries: string[] = [];
  const checkout = async (commit: string, destination: string) => {
    checked.push(commit);
    await mkdir(path.join(destination, "packages"), { recursive: true });
    await symlink(ENVOY_MODULE, path.join(destination, "packages", "envoy"));
  };
  const diagnostic = "internal/dispatch/docs/skill_scenarios.go:17:2: undefined: SeedRendering";
  let result: ParserBuildCheck | undefined;
  const unreachable = async (): Promise<never> => {
    throw new Error("the stage continued past the parser refusal");
  };
  const deps = {
    parser: async (commit: string) => {
      result = await checkParserBuild(commit, {
        checkout,
        build(module, builtAt, binary) {
          binaries.push(binary);
          throw new Error(
            `dispatch-blocks.go does not build against ${module} at ${builtAt} with the glue's form ${glueForm(module, builtAt)} and the docs glue's form ${docsGlueForm(module, builtAt)}: # example/docs\n${diagnostic}\nsecond compiler error`
          );
        },
      });
      return result;
    },
    fetchCommits: unreachable,
    blockSchema: unreachable,
    dispatch: unreachable,
    transcript(): AsyncIterable<string> {
      throw new Error("the stage read the transcript");
    },
    repositoryId: unreachable,
    scan: unreachable,
    scanCredentials: unreachable,
    staging: { put: unreachable, delete: unreachable },
    runJobs: unreachable,
  };
  await expect(rebuild(input, directory, {}, deps)).rejects.toThrow(
    `case ${input.id} parser does not build at ${served}: ${diagnostic}`
  );
  expect(checked).toEqual([served]);
  expect(result).toMatchObject({
    commit: served,
    built: false,
    glue: glueForm(ENVOY_MODULE, served),
    docsGlue: docsGlueForm(ENVOY_MODULE, served),
    firstError: diagnostic,
  });
  expect(result?.versionBlocksGlue).not.toBeNull();
  expect(result?.roleNameGlue).not.toBeNull();
  expect(result?.askGlue).not.toBeNull();
  expect((await readFile(path.join(directory, "rebuild.jsonl"), "utf8")).trim()).toBe(
    JSON.stringify({
      case: input.id,
      event: "parser",
      result: "refused",
      commit: served,
      reason: diagnostic,
    })
  );
  expect(binaries).toHaveLength(1);
  await expect(access(path.dirname(binaries[0] ?? ""))).rejects.toThrow();
  const built = await checkParserBuild(own, {
    checkout,
    build(module, commit, binary) {
      binaries.push(binary);
      return new DispatchBlocks(
        binary,
        commit,
        glueForm(module, commit),
        docsGlueForm(module, commit),
        parserDeclarations(module)
      );
    },
  });
  expect(built).toMatchObject({ commit: own, built: true, firstError: null });
  await expect(access(path.dirname(binaries[1] ?? ""))).rejects.toThrow();
  const fallback = fresh();
  const noServed = RebuildCase.parse({
    ...input,
    world: { ...input.world, served: undefined },
  });
  await expect(rebuild(noServed, fallback, {}, deps)).rejects.toThrow(own);
  expect(checked).toEqual([served, own, own]);
});
