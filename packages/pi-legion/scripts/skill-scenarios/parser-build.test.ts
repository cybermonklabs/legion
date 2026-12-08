import { expect, test } from "bun:test";
import { access, mkdir, readFile, symlink, writeFile } from "node:fs/promises";
import path from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { type BuildEnd, DispatchBlocks, ENVOY_MODULE, ParserBuildFailed } from "./dispatch-blocks";
import { docsGlueForm, glueForm, type ParserBuildForms } from "./dispatch-blocks-glue";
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
          throw new ParserBuildFailed(
            module,
            builtAt,
            glueForm(module, builtAt),
            docsGlueForm(module, builtAt),
            { exitCode: 1, signal: null },
            `# example/docs\n${diagnostic}\nsecond compiler error`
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
  let selected: ParserBuildForms | undefined;
  const built = await checkParserBuild(own, {
    checkout,
    build(_module, commit, binary, selection) {
      if (selection === undefined) throw new Error("the check supplied no build selection");
      selected = selection.forms;
      binaries.push(binary);
      return new DispatchBlocks(
        binary,
        commit,
        selection.forms.glue,
        selection.forms.docsGlue,
        selection.declares
      );
    },
  });
  if (selected === undefined) throw new Error("the check's build received no selection");
  expect(built).toEqual({ commit: own, built: true, ...selected, firstError: null });
  await expect(access(path.dirname(binaries[1] ?? ""))).rejects.toThrow();
  const fallback = fresh();
  const noServed = RebuildCase.parse({
    ...input,
    world: { ...input.world, served: undefined },
  });
  await expect(rebuild(noServed, fallback, {}, deps)).rejects.toThrow(own);
  expect(checked).toEqual([served, own, own]);
});

// Catches a build that ended for another cause than Go's compiler refusing the program, a signal
// that killed it (as the memory guard of a shared pod kills one) or a module the go command could
// not download, recorded as "parser does not build", so the skip rule skips a case its parser
// builds for; or a `parser` row written for such a build. The control is a compiler diagnostic,
// which still refuses the case with its first diagnostic.
test("a build a signal killed or whose module download failed throws with no parser row, and only a compiler diagnostic refuses", async () => {
  const commit = "e".repeat(40);
  const input = RebuildCase.parse({
    id: "parser-transient",
    issue: { key: "DEMO-21", repository: "cybermonklabs/legion" },
    commit,
    at: "2026-01-01T00:00:00Z",
    session: { path: "/sessions/example.jsonl", entry: "task" },
    world: {
      role: "architect",
      moment: "planning",
      steps: ["implementer", "reviewer"],
      github: [],
      writes: "answered",
    },
  });
  const checkout = async (_commit: string, destination: string) => {
    await mkdir(path.join(destination, "packages"), { recursive: true });
    await symlink(ENVOY_MODULE, path.join(destination, "packages", "envoy"));
  };
  const unreachable = async (): Promise<never> => {
    throw new Error("the stage continued past the parser check");
  };
  const stage = (ended: BuildEnd, stderr: string) => {
    const directory = fresh();
    const deps = {
      parser: (built: string) =>
        checkParserBuild(built, {
          checkout,
          build(module, builtAt) {
            throw new ParserBuildFailed(
              module,
              builtAt,
              glueForm(module, builtAt),
              docsGlueForm(module, builtAt),
              ended,
              stderr
            );
          },
        }),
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
    const rows = async () => {
      const record = path.join(directory, "rebuild.jsonl");
      const text = await readFile(record, "utf8").catch(() => "");
      return text.split("\n").filter((line) => line !== "");
    };
    return { result: rebuild(input, directory, {}, deps), rows };
  };
  const proxy =
    'Get "https://proxy.golang.org/example.com/module/@v/v1.0.0.zip": dial tcp: lookup proxy.golang.org: no such host';
  for (const [ended, stderr, cause] of [
    [{ exitCode: null, signal: "SIGKILL" }, "", "go build was killed by SIGKILL"],
    [
      { exitCode: 1, signal: null },
      `go: downloading example.com/module v1.0.0\ngo: example.com/module@v1.0.0: ${proxy}`,
      proxy,
    ],
    [
      { exitCode: 1, signal: null },
      `cmd/dispatch-blocks/main.go:12:2: example.com/module@v1.0.0: ${proxy}`,
      proxy,
    ],
    [
      { exitCode: 1, signal: null },
      "# example/api\ninternal/dispatch/api/skill_scenarios_glue.go:9:2: internal compiler error: invalid IR",
      "internal compiler error",
    ],
  ] as const) {
    const { result, rows } = stage(ended, stderr);
    await expect(result).rejects.toThrow(
      `the parser's build at ${commit} failed for a cause other than Go's compiler refusing it`
    );
    await expect(result).rejects.toThrow(cause);
    expect((await rows()).map((row) => JSON.parse(row).event)).not.toContain("parser");
  }
  const diagnostic =
    "internal/dispatch/api/skill_scenarios_glue.go:9:2: undefined: writeHandlerError";
  const overlayDiagnostic = "/tmp/overlay/dispatch-blocks.go:19:3: undefined: selectedForm";
  for (const [stderr, firstError] of [
    [`go: downloading example.com/module v1.0.0\n# example/api\n${diagnostic}`, diagnostic],
    [
      `# example/api\ninternal/dispatch/api/skill_scenarios_glue.go:9: too many errors\n${diagnostic}`,
      diagnostic,
    ],
    [`# github.com/sjawhar/envoy/cmd/dispatch-blocks\n${overlayDiagnostic}`, overlayDiagnostic],
  ]) {
    const { result, rows } = stage({ exitCode: 1, signal: null }, stderr);
    await expect(result).rejects.toThrow(
      `case ${input.id} parser does not build at ${commit}: ${firstError}`
    );
    expect((await rows()).map((row) => JSON.parse(row))).toEqual([
      { case: input.id, event: "parser", result: "refused", commit, reason: firstError },
    ]);
  }
});

// A selector that cannot call the checkout's declaration proves nothing about whether Go would
// compile the parser. Both an unsupported signature and ambiguous declarations stop before build.
test("unsupported or ambiguous glue declarations stop staging as rig errors without a parser refusal or upload", async () => {
  const commit = "f".repeat(40);
  const input = RebuildCase.parse({
    id: "parser-selector-error",
    issue: { key: "DEMO-21", repository: "cybermonklabs/legion" },
    commit,
    at: "2026-01-01T00:00:00Z",
    session: { path: "/sessions/example.jsonl", entry: "task" },
    world: {
      role: "architect",
      moment: "planning",
      steps: ["implementer", "reviewer"],
      github: [],
      writes: "answered",
    },
  });
  for (const declarations of [
    "func (s *server) writeHandlerError(w http.ResponseWriter, err error, code int) {}",
    [
      "func (s *server) writeHandlerError(w http.ResponseWriter, r *http.Request, err error) {}",
      "func (s *server) writeHandlerError(w http.ResponseWriter, err error) {}",
    ].join("\n"),
  ]) {
    const directory = fresh();
    let builds = 0;
    let uploads = 0;
    const unreachable = async (): Promise<never> => {
      throw new Error("the stage continued past unsupported parser declarations");
    };
    const result = rebuild(
      input,
      directory,
      {},
      {
        parser: (builtAt) =>
          checkParserBuild(builtAt, {
            checkout: async (_commit, destination) => {
              const api = path.join(destination, "packages/envoy/internal/dispatch/api");
              await mkdir(api, { recursive: true });
              await writeFile(path.join(api, "handler.go"), `package api\n${declarations}\n`);
            },
            build() {
              builds++;
              throw new Error("the builder ran after selection should have failed");
            },
          }),
        fetchCommits: unreachable,
        blockSchema: unreachable,
        dispatch: unreachable,
        transcript(): AsyncIterable<string> {
          throw new Error("the stage read the transcript");
        },
        repositoryId: unreachable,
        scan: unreachable,
        scanCredentials: unreachable,
        staging: {
          put: async () => {
            uploads++;
            throw new Error("the stage uploaded a case whose glue selection failed");
          },
          delete: unreachable,
        },
        runJobs: unreachable,
      }
    );
    await expect(result).rejects.toThrow(
      `the parser's build at ${commit} failed for a cause other than Go's compiler refusing it`
    );
    await expect(result).rejects.toThrow("no one form of its glue");
    expect(builds).toBe(0);
    expect(uploads).toBe(0);
    await expect(access(path.join(directory, "rebuild.jsonl"))).rejects.toThrow();
  }
});
