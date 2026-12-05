import { expect, test } from "bun:test";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { spawnWithinAsync } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { buildDispatchBlocks, docsGlueForm, ENVOY_MODULE, glueForm } from "./dispatch-blocks";
import { repositoryParser } from "./dispatch-fixtures";
import { SCRIPT_RUN } from "./test-limit";

const fresh = temporaryDirectories("skill-scenarios-dispatch-blocks");

/** The tests' parser, built from this repository's envoy module or opened where a build is kept. */
const built = repositoryParser();

/** A module of Dispatch's name whose api package holds `declarations`, one Go file of them. */
function apiModule(...declarations: string[]): string {
  const module = fresh();
  writeFileSync(path.join(module, "go.mod"), "module github.com/sjawhar/envoy\n\ngo 1.27.3\n");
  const api = path.join(module, "internal", "dispatch", "api");
  mkdirSync(api, { recursive: true });
  writeFileSync(
    path.join(api, "handler_errors.go"),
    ["package api", "", 'import "net/http"', "", "type server struct{}", "", ...declarations].join(
      "\n"
    )
  );
  return module;
}

const WITH_REQUEST =
  "func (s *server) writeHandlerError(w http.ResponseWriter, r *http.Request, err error) {}";
const WITHOUT_REQUEST = "func (s *server) writeHandlerError(w http.ResponseWriter, err error) {}";

// Catches: a module dispatch-blocks.go does not build against answered with a parser anyway, or
// refused with an error that does not name the build's own and the forms of its glue and of its
// docs glue it built with, so a case whose commit cannot build the program would read as one
// another parser answered; or a parser, built or kept, that another commit stamped than the one it
// is opened for, or that names another glue's or docs glue's form than the one its module declares.
// The control is this repository's envoy module, which the tests build the program in and which
// declares writeHandlerError with the request and the four names of the docs glue's newer form.
test("a module the program does not build against is a rig error naming the build's error", () => {
  const module = apiModule(WITH_REQUEST);
  const commit = "b".repeat(40);
  expect(() => buildDispatchBlocks(module, commit, path.join(fresh(), "dispatch-blocks"))).toThrow(
    new RegExp(
      `^dispatch-blocks\\.go does not build against ${module} at ${commit} with the glue's form writeHandlerError\\(w, r, err\\) and the docs glue's form SeedText's and ReplaceText's steps: .+`,
      "s"
    )
  );
  const head = Bun.spawnSync(["git", "rev-parse", "HEAD"], { cwd: ENVOY_MODULE });
  expect([built.commit, built.glue, built.docsGlue]).toEqual([
    head.stdout.toString().trim(),
    "writeHandlerError(w, r, err)",
    "SeedRendering and ReplacementRendering",
  ]);
}, 120_000);

// Catches: a glue's form chosen by anything but the declaration of writeHandlerError the module's
// api package holds, so a commit before 91be99d7c gets the call with the request, which it does
// not build with; a test file's declaration taken for the package's; or a module that declares it
// in neither form's way, or not at all, given a form anyway rather than refused naming what it
// declares.
test("the glue's form is the one whose call the module declares, and a module that declares neither is a rig error", () => {
  const commit = "c".repeat(40);
  expect(glueForm(apiModule(WITH_REQUEST), commit)).toBe("writeHandlerError(w, r, err)");
  expect(glueForm(apiModule(WITHOUT_REQUEST), commit)).toBe("writeHandlerError(w, err)");
  const testOnly = apiModule(WITHOUT_REQUEST);
  writeFileSync(
    path.join(testOnly, "internal", "dispatch", "api", "handler_errors_test.go"),
    `package api_test\n\n${WITH_REQUEST}\n`
  );
  expect(glueForm(testOnly, commit)).toBe("writeHandlerError(w, err)");
  const other =
    "func (s *server) writeHandlerError(w http.ResponseWriter, r *http.Request, err error, status int) {}";
  const otherModule = apiModule(other);
  expect(() => glueForm(otherModule, commit)).toThrow(
    `dispatch-blocks.go does not build against ${otherModule} at ${commit}: no one form of its glue (writeHandlerError(w, r, err), writeHandlerError(w, err)) calls writeHandlerError as ${path.join(otherModule, "internal", "dispatch", "api")} declares it: ${other}`
  );
  const none = apiModule();
  expect(() => glueForm(none, commit)).toThrow(/: it declares none$/);
});

/** The functions of Dispatch's docs package the docs glue's newer form calls, which d25252d5b
 *  added. */
const DOCS_NAMES = [
  "SeedRendering",
  "ReplacementRendering",
  "refuseCICheckText",
  "introducedCIChecks",
];

/** A module of Dispatch's name whose docs package declares each of `names`, a function each, in
 *  one Go file. */
function docsModule(...names: string[]): string {
  const module = fresh();
  const docs = path.join(module, "internal", "dispatch", "docs");
  mkdirSync(docs, { recursive: true });
  writeFileSync(
    path.join(docs, "mutation.go"),
    ["package docs", "", ...names.map((name) => `func ${name}() {}`), ""].join("\n")
  );
  return module;
}

// Catches: a docs glue's form chosen by anything but what the module's docs package declares of
// the four names d25252d5b added, so a commit before it gets the form that calls them, which it
// does not build with, or a commit from it the form that leaves out the rule of a check block's
// own attributes; a test file's declaration taken for the package's; or a module that declares some
// of the four and not the others given a form anyway rather than refused naming its commit and what
// it declares.
test("the docs glue's form is the one whose names the module's docs package declares, and a module that declares some of them is a rig error", () => {
  const commit = "d".repeat(40);
  expect(docsGlueForm(docsModule(...DOCS_NAMES), commit)).toBe(
    "SeedRendering and ReplacementRendering"
  );
  expect(docsGlueForm(docsModule("SeedText", "ReplaceText"), commit)).toBe(
    "SeedText's and ReplaceText's steps"
  );
  expect(docsGlueForm(fresh(), commit)).toBe("SeedText's and ReplaceText's steps");
  const testOnly = docsModule("SeedText");
  writeFileSync(
    path.join(testOnly, "internal", "dispatch", "docs", "mutation_test.go"),
    ["package docs", "", ...DOCS_NAMES.map((name) => `func ${name}() {}`), ""].join("\n")
  );
  expect(docsGlueForm(testOnly, commit)).toBe("SeedText's and ReplaceText's steps");
  const some = docsModule("SeedRendering", "refuseCICheckText");
  expect(() => docsGlueForm(some, commit)).toThrow(
    `dispatch-blocks.go does not build against ${some} at ${commit}: no one form of its docs glue (SeedRendering and ReplacementRendering, SeedText's and ReplaceText's steps) matches what ${path.join(some, "internal", "dispatch", "docs")} declares of SeedRendering, ReplacementRendering, refuseCICheckText, introducedCIChecks: SeedRendering, refuseCICheckText, and not ReplacementRendering, introducedCIChecks`
  );
});

// Catches: two calls of one commit at once that each build the parser, as the --parallel workers
// of a test run, or two runs of a case, would without the lock; a call that opens a build before
// it is whole; or a waiting call that answers another parser than the one built. Each call here
// is a process of its own, whose build stands in for go's: it notes itself, waits, then writes a
// program that prints the commit and the glue's form, as `dispatch-blocks built` does.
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
    `  writeFileSync(binary, ${JSON.stringify(`#!/bin/sh\necho '${JSON.stringify({ commit, glue: "writeHandlerError(w, r, err)", docsGlue: "SeedRendering and ReplacementRendering" })}'\n`)}, { mode: 0o755 });`,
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
