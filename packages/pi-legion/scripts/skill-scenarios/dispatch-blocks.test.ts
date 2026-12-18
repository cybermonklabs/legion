import { expect, test } from "bun:test";
import {
  chmodSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  statSync,
  watch,
  writeFileSync,
} from "node:fs";
import os from "node:os";
import path from "node:path";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { spawnWithin, spawnWithinAsync } from "@legion/test-fixtures/row-clock";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import { z } from "zod";
import { prebuiltProgram } from "../../test/prebuilt";
import { blockSchemaRead, caseBlockSchema } from "./block-schema";
import { gitEnvironment } from "./case-patch";
import {
  buildDispatchBlocks,
  DispatchBlocks,
  ENVOY_MODULE,
  isRefusal,
  keptDispatchBlocks,
  openDispatchBlocks,
} from "./dispatch-blocks";
import { BUILD_ENVIRONMENT } from "./dispatch-blocks-environment";
import {
  ANCHOR_GLUE,
  anchorGlue,
  BLANK_UPLOAD_GLUE,
  BLOCK_ID_GLUE,
  blankUploadGlue,
  blockIdGlue,
  COVERAGE_GLUE,
  coverageGlue,
  DOCUMENT_TEXT_GLUE,
  docsGlueForm,
  documentTextGlue,
  FORK_COPY_GLUE,
  forkCopyGlue,
  glueForm,
  INPUT_GLUE,
  inputGlue,
  issueReadCounts,
  JSON_BODY_GLUE,
  jsonBodyGlue,
  LAYOUT_GLUE,
  layoutGlue,
  parserDeclarations,
  READ_BACK_GLUE,
  ROLE_NAME_GLUE_SOURCES,
  readBackGlue,
  roleNameGlue,
  SCHEMA_GLUE,
  schemaGlue,
  UPLOAD_PRECONDITION_GLUE_SOURCES,
  uploadPreconditionGlue,
  VERSION_BLOCKS_GLUE,
  type VersionBlocksGlue,
  versionBlocksGlue,
  WRITTEN_ASK_GLUE,
  writtenAskGlue,
} from "./dispatch-blocks-glue";
import {
  capturedAnswer,
  checkoutParser,
  dispatchIssue,
  parserCheckoutKey,
  repositoryParser,
  send,
} from "./dispatch-fixtures";
import { ReplayWrites } from "./replay-writes";
import { checkoutServed, REPOSITORY_BUILD } from "./served-checkout";
import { PARSER_BUILD, rowWithLimit, SCRIPT_RUN, VCS_COMMAND } from "./test-limit";

const fresh = temporaryDirectories("skill-scenarios-dispatch-blocks");
const servedCheckouts = temporaryDirectory("skill-scenarios-served-checkouts");

/** The import path of Dispatch's packages in a planted module. */
const DISPATCH = "github.com/sjawhar/envoy/internal/dispatch";
/** The module declaration shared by the planted Dispatch modules. */
const GO_MOD = ["module github.com/sjawhar/envoy", "", "go 1.27.3"];

/** The tests' parser: the build the run names (SKILL_SCENARIOS_DISPATCH_BLOCKS, or Bazel's
 *  :repository_parsers, which //packages/pi-legion:bun_test names), else built from this
 *  repository's envoy module or opened where a build is kept (repositoryParser). */
const built = repositoryParser();

/** Git as the served-checkout rows run it in `cwd`: hooks off, file transport only, and a fixture
 *  identity for the planted commits. Its trimmed output, after a zero exit. */
function servedGit(cwd: string, ...args: string[]): string {
  const result = spawnWithin(VCS_COMMAND, ["git", "-c", "core.hooksPath=/dev/null", ...args], {
    cwd,
    env: {
      ...gitEnvironment,
      GIT_ALLOW_PROTOCOL: "file",
      GIT_AUTHOR_NAME: "Fixture Author",
      GIT_AUTHOR_EMAIL: "fixture@example.invalid",
      GIT_COMMITTER_NAME: "Fixture Committer",
      GIT_COMMITTER_EMAIL: "fixture@example.invalid",
    },
  });
  expect(result.exitCode, result.stderr.toString()).toBe(0);
  return result.stdout.toString().trim();
}

let servedOrigins: { source: string; shallow: string; commit: string } | undefined;

/** The origins both served-checkout rows read, planted once: `source`, a repository of one file
 *  whose served commit has a child that changes that file, which stands in for this repository;
 *  and `shallow`, a depth-1 clone of it, which holds the child and not the served commit, as a
 *  depth-1 checkout misses an older served commit. A planted repository keeps the clones, the fetch
 *  and the checkout to that one file rather than this repository's tree, and holds no commit of
 *  this repository, so the rows read the same whether the suite runs in a full or a shallow clone.
 *  No network is used. */
function plantedOrigins() {
  if (servedOrigins !== undefined) return servedOrigins;
  const directory = path.join(servedCheckouts, "origins");
  mkdirSync(directory);
  const source = path.join(directory, "source");
  servedGit(directory, "init", "--quiet", "--template=", source);
  writeFileSync(path.join(source, "served.txt"), "the served commit\n");
  servedGit(source, "add", "served.txt");
  servedGit(source, "commit", "--quiet", "-m", "Fixture served commit");
  const commit = servedGit(source, "rev-parse", "HEAD");
  writeFileSync(path.join(source, "served.txt"), "its child\n");
  servedGit(source, "commit", "--quiet", "-am", "Fixture child");
  const shallow = path.join(directory, "shallow");
  servedGit(
    directory,
    "clone",
    "--quiet",
    "--depth=1",
    "--no-checkout",
    `file://${source}`,
    shallow
  );
  expect(servedGit(shallow, "rev-parse", "--is-shallow-repository")).toBe("true");
  const missing = spawnWithin(
    VCS_COMMAND,
    ["git", "-C", shallow, "cat-file", "-e", `${commit}^{commit}`],
    { cwd: directory, env: gitEnvironment }
  );
  expect(missing.exitCode).not.toBe(0);
  servedOrigins = { source, shallow, commit };
  return servedOrigins;
}

// Catches a served checkout made although the repository lacks the commit (a fetch from anywhere
// else, which no test may reach), or refused although it holds it, or left at another commit or
// tree than the served one's.
test(
  "a served commit held by the repository is checked out from it",
  ...rowWithLimit(() => {
    const { source, commit } = plantedOrigins();
    const checkout = path.join(servedCheckouts, "held");
    checkoutServed(commit, checkout, source);
    expect(servedGit(checkout, "rev-parse", "HEAD")).toBe(commit);
    expect(readFileSync(path.join(checkout, "served.txt"), "utf8")).toBe("the served commit\n");
  }, PARSER_BUILD)
);

test(
  "a served commit absent from a depth-1 repository is refused, naming where to declare it",
  ...rowWithLimit(() => {
    const { shallow, commit } = plantedOrigins();
    const checkout = path.join(servedCheckouts, "missing");
    expect(() => checkoutServed(commit, checkout, shallow)).toThrow(
      "//packages/pi-legion:served_parsers"
    );
    expect(existsSync(checkout)).toBe(false);
  }, PARSER_BUILD)
);

test("uncommitted parser sources have distinct stable kept-build keys", () => {
  const directory = fresh();
  const env = {
    ...gitEnvironment,
    GIT_AUTHOR_NAME: "Fixture Author",
    GIT_AUTHOR_EMAIL: "fixture@example.invalid",
    GIT_COMMITTER_NAME: "Fixture Committer",
    GIT_COMMITTER_EMAIL: "fixture@example.invalid",
  };
  const git = (...args: string[]) => {
    const result = spawnWithin(VCS_COMMAND, ["git", "-c", "core.hooksPath=/dev/null", ...args], {
      cwd: directory,
      env,
    });
    expect(result.exitCode, result.stderr.toString()).toBe(0);
  };
  const module = path.join(directory, "envoy");
  mkdirSync(module);
  const source = path.join(directory, "glue.go");
  const tracked = path.join(module, "parser.go");
  writeFileSync(tracked, "package parser\n");
  writeFileSync(source, "package glue\n");
  git("init", "--quiet", "--template=");
  git("add", ".");
  git("commit", "--quiet", "-m", "Fixture sources");
  const clean = parserCheckoutKey(module, [source]);
  expect(clean.key).toBe(clean.commit);
  writeFileSync(tracked, "package changed\n");
  const changed = parserCheckoutKey(module, [source]);
  expect(changed.commit).toBe(clean.commit);
  expect(changed.key).not.toBe(clean.key);
  expect(parserCheckoutKey(module, [source])).toEqual(changed);
  git("add", ".");
  expect(parserCheckoutKey(module, [source])).toEqual(changed);
  const untracked = path.join(module, "extra.go");
  writeFileSync(untracked, "package extra\n");
  const added = parserCheckoutKey(module, [source]);
  expect(added.key).not.toBe(changed.key);
  writeFileSync(untracked, "package different\n");
  const revised = parserCheckoutKey(module, [source]);
  expect(revised.key).not.toBe(added.key);
  writeFileSync(source, "package anotherglue\n");
  expect(parserCheckoutKey(module, [source]).key).not.toBe(revised.key);
});

/** A module of Dispatch's name whose api package holds `declarations`, one Go file of them. */
function apiModule(...declarations: string[]): string {
  const module = fresh();
  writeFileSync(path.join(module, "go.mod"), `${GO_MOD.join("\n")}\n`);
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
// The module declares what the ask-state, coverage and block-id glues read, which have no form for
// a package that declares none of it, so the selector chooses a form of each and Go runs. The
// control is this repository's envoy module, which the tests' parser is built from and which
// declares writeHandlerError with the request and the four names DOCS_NAMES lists: built by the
// test, it names this repository's commit; built by Bazel (:repository_parsers), Git's null id
// (REPOSITORY_BUILD), which that build is stamped with.
test(
  "a module the program does not build against is a rig error naming the build's error",
  ...rowWithLimit(() => {
    const module = apiModule(WITH_REQUEST);
    const docs = path.join(module, "internal/dispatch/docs");
    mkdirSync(docs, { recursive: true });
    writeFileSync(
      path.join(docs, "ask.go"),
      "package docs\nfunc servedAskTree(tree *pmdoc.Node, kept bool) (*pmdoc.Node, bool) { return tree, false }\nfunc keptAskState(ask model.Ask, copied string) func(*pmdoc.Node) bool { return nil }\nfunc requirePreconditionCoverage(tree *batchTree, ops []model.EditOp, precondition model.EditPrecondition, before string) error { return nil }\n"
    );
    const pmdoc = path.join(module, "internal/dispatch/pmdoc");
    mkdirSync(pmdoc, { recursive: true });
    writeFileSync(path.join(pmdoc, "node.go"), "package pmdoc\ntype Attrs map[string]any\n");
    const commit = "b".repeat(40);
    expect(() =>
      buildDispatchBlocks(module, commit, path.join(fresh(), "dispatch-blocks"))
    ).toThrow(
      new RegExp(
        `^dispatch-blocks\\.go does not build against ${module} at ${commit} with the glue's form writeHandlerError\\(w, r, err\\) and the docs glue's form SeedText's and ReplaceText's steps: .+`,
        "s"
      )
    );
    const head = Bun.spawnSync(["git", "rev-parse", "HEAD"], { cwd: ENVOY_MODULE });
    const stamp =
      prebuiltProgram("SKILL_SCENARIOS_REPOSITORY_PARSERS") === undefined
        ? head.stdout.toString().trim()
        : REPOSITORY_BUILD;
    expect([built.commit, built.glue, built.docsGlue]).toEqual([
      stamp,
      "writeHandlerError(w, r, err)",
      "SeedRendering and ReplacementRendering",
    ]);
  }, PARSER_BUILD)
);

// Catches: the test's own build of the tests' parser (repositoryParser where the run names no
// build) made from another module than this repository's packages/envoy, or at or named as another
// commit than this repository's HEAD, so it answers as another commit's parser. The build stands
// in for go's: it notes the module and the commit it is handed, and writes a program that names
// that commit, the glues' forms and the declarations, as `dispatch-blocks built` does, which the
// kept build opens. The control on the real build is the row above, where the test builds it.
test("the checkout's own build of the tests' parser is of packages/envoy at this repository's commit, and names it", () => {
  const head = Bun.spawnSync(["git", "rev-parse", "HEAD"], { cwd: ENVOY_MODULE });
  const asked: [string, string][] = [];
  const parser = checkoutParser(fresh(), (module, commit, binary) => {
    asked.push([module, commit]);
    const names = { commit, glue: built.glue, docsGlue: built.docsGlue, declares: built.declares };
    writeFileSync(binary, `#!/bin/sh\necho '${JSON.stringify(names)}'\n`, { mode: 0o755 });
  });
  expect(asked).toEqual([[ENVOY_MODULE, head.stdout.toString().trim()]]);
  expect(parser.commit).toBe(head.stdout.toString().trim());
});

// Catches: a glue's form chosen by anything but the declaration of writeHandlerError the module's
// api package holds, so a module that declares it without the request gets the call with the
// request, which it does not build with; a test file's declaration taken for the package's; or a
// module that declares it in neither form's way, or not at all, given a form anyway rather than
// refused naming what it declares.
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

/** The functions of Dispatch's docs package that the docs glue's form with renderings calls, the
 *  form for a module whose docs package declares them. */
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
// the four names DOCS_NAMES lists, so a module that declares none of them gets the form that calls
// them, which it does not build with, or a module that declares them all the form that leaves out
// the rule of a check block's own attributes; a test file's declaration taken for the package's; or
// a module that declares some of the four and not the others given a form anyway rather than
// refused naming its commit and what it declares.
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

/** VersionBlocks as every docs package Dispatch served a case declares it. */
const VERSION_BLOCKS_DECLARED =
  "func VersionBlocks(stored string) (string, []model.ArtifactBlock, error)";

/** A module of Dispatch's name whose docs package holds `declaration`, where given, in one Go
 *  file, and a test file that declares VersionBlocks as the declaring form calls it. */
function versionBlocksModule(declaration?: string): string {
  const module = fresh();
  const docs = path.join(module, "internal", "dispatch", "docs");
  mkdirSync(docs, { recursive: true });
  writeFileSync(path.join(docs, "mutation.go"), `package docs\n\n${declaration ?? ""}\n`);
  writeFileSync(
    path.join(docs, "mutation_test.go"),
    `package docs\n\n${VERSION_BLOCKS_DECLARED} { return "", nil, nil }\n`
  );
  return module;
}

// Catches: a version-blocks glue's form chosen by anything but how the module's docs package
// declares VersionBlocks: a module that declares none given the form that calls it, which does
// not build there; one that declares it given the form that reads no blocks, so a version read
// with ?blocks=true is answered without them; a test file's or a comment's declaration taken for
// the package's; or a module that declares it in another way given a form anyway rather than
// refused naming what it declares. The control is this repository's envoy module, which declares
// it.
test("the version-blocks glue's form is the one the docs package's VersionBlocks chooses, and another declaration is a rig error", () => {
  const commit = "e".repeat(40);
  const { declared, undeclared } = VERSION_BLOCKS_GLUE.forms;
  expect(versionBlocksGlue(ENVOY_MODULE, commit)).toBe(declared.source);
  expect(versionBlocksGlue(versionBlocksModule(`${VERSION_BLOCKS_DECLARED} {}`), commit)).toBe(
    declared.source
  );
  expect(versionBlocksGlue(versionBlocksModule(), commit)).toBe(undeclared.source);
  expect(versionBlocksGlue(versionBlocksModule(`// ${VERSION_BLOCKS_DECLARED} {}`), commit)).toBe(
    undeclared.source
  );
  const other = "func VersionBlocks(stored string) ([]model.ArtifactBlock, error) {}";
  const otherModule = versionBlocksModule(other);
  expect(() => versionBlocksGlue(otherModule, commit)).toThrow(
    `dispatch-blocks.go does not build against ${otherModule} at ${commit}: no form of its version-blocks glue calls VersionBlocks as ${path.join(otherModule, "internal", "dispatch", "docs")} declares it: ${other}`
  );
});

// Catches: two calls of one commit at once that each build the parser, as the --parallel workers
// of a test run, or two runs of a case, would without the lock; a call that opens a build before
// it is whole; or a waiting call that answers another parser than the one built. Each call here
// is a process of its own, whose build stands in for go's: it notes itself, waits for `release`,
// then writes a program that prints the commit, the glues' forms and the declarations, as
// `dispatch-blocks built` does. The test writes `release` once the other call has met the lock
// and been refused by it, or has built without it. Each try at the lock writes a staged lock file
// beside it, `<lock>.<token>`, and removes it (takeLock), so three tokens are the holder's one try
// and two of the other call's, which tries again, every 250 ms, only after the lock refused it.
test("two calls of one commit at once give one kept build, which both open", async () => {
  const directory = fresh();
  const builds = path.join(fresh(), "builds");
  writeFileSync(builds, "");
  const release = path.join(fresh(), "release");
  const commit = "c".repeat(40);
  const script = [
    `import { appendFileSync, existsSync, writeFileSync } from "node:fs";`,
    `import { keptDispatchBlocks } from ${JSON.stringify(path.join(import.meta.dir, "dispatch-blocks.ts"))};`,
    `const parser = keptDispatchBlocks(${JSON.stringify(directory)}, ${JSON.stringify(commit)}, (binary) => {`,
    `  appendFileSync(${JSON.stringify(builds)}, "built\\n");`,
    `  while (!existsSync(${JSON.stringify(release)})) Bun.sleepSync(5);`,
    `  writeFileSync(binary, ${JSON.stringify(`#!/bin/sh\necho '${JSON.stringify({ commit, glue: "writeHandlerError(w, r, err)", docsGlue: "SeedRendering and ReplacementRendering", declares: built.declares })}'\n`)}, { mode: 0o755 });`,
    "});",
    `console.error(JSON.stringify([parser.binary, parser.commit]));`,
  ].join("\n");
  const call = () =>
    spawnWithinAsync({ ...SCRIPT_RUN, part: "keptDispatchBlocks" }, [
      process.execPath,
      "-e",
      script,
    ]);
  const staged = new Set<string>();
  const refusedOrBuilt = Promise.withResolvers<void>();
  const look = () => {
    if (staged.size >= 3 || readFileSync(builds, "utf8").split("\n").length > 2)
      refusedOrBuilt.resolve();
  };
  const watchers = [
    watch(directory, (_event, name) => {
      if (name !== null && /\.lock\.[0-9a-f-]{36}$/.test(name)) staged.add(name);
      look();
    }),
    watch(builds, look),
  ];
  try {
    const running = Promise.all([call(), call()]);
    await Promise.race([refusedOrBuilt.promise, running]);
    writeFileSync(release, "");
    const calls = await running;
    expect(calls.map(({ exitCode }) => exitCode)).toEqual([0, 0]);
    const opened = calls.map(({ stderr }) => JSON.parse(stderr.trim().split("\n").at(-1) ?? ""));
    expect(opened[0]).toEqual(opened[1]);
    expect(opened[0]?.[1]).toBe(commit);
    expect(readFileSync(builds, "utf8")).toBe("built\n");
    expect(staged.size).toBeGreaterThanOrEqual(3);
  } finally {
    for (const watcher of watchers) watcher.close();
  }
});

/** A build that stands in for go's: it notes itself in `builds` and writes a program that names
 *  `commit`, the glues' forms and the declarations, as `dispatch-blocks built` does. */
function fakeBuild(builds: string[], commit: string) {
  return (binary: string) => {
    builds.push(binary);
    const built = {
      commit,
      glue: "writeHandlerError(w, r, err)",
      docsGlue: "SeedRendering and ReplacementRendering",
      declares: {
        fileUnderRoleNameRefusal: true,
        specWriter: true,
        roleFileConversion: true,
        filePreconditionRefusal: false,
        fileVersionTokens: true,
        uploadPrecondition: true,
        approvalCarriesVersion: true,
      },
    };
    writeFileSync(binary, `#!/bin/sh\necho '${JSON.stringify(built)}'\n`, { mode: 0o755 });
  };
}

/** The directory `directory` keeps the build of `commit` in, `<commit>-<digest>`, as a first
 *  build there made it. */
function keptDirectory(directory: string, commit: string): string {
  const name = readdirSync(directory).find(
    (entry) => entry.startsWith(`${commit}-`) && !entry.endsWith(".lock")
  );
  if (name === undefined) throw new Error(`${directory} keeps no build of ${commit}`);
  return path.join(directory, name);
}

// Catches: a lock a call left when it died holding it (the run's bound reached during a cold
// build, an OOM kill) waited on by every later call of its commit for the whole wait and then a
// rig error, until removed by hand; or a lock whose holder still runs, or runs on another host
// whose processes this one cannot see, taken over, so two builds of one commit run at once. The
// dead holder is a process this test started and that has exited.
test("a kept build's lock whose holder is gone is taken over at once, and one a live or unseen holder holds is waited for", () => {
  const directory = fresh();
  const builds: string[] = [];
  const first = "a".repeat(40);
  keptDispatchBlocks(directory, first, fakeBuild(builds, first));
  const digest = path.basename(keptDirectory(directory, first)).slice(first.length + 1);
  const dead = Bun.spawnSync(["true"]).pid;
  const plant = (commit: string, holder: Record<string, unknown>) =>
    writeFileSync(path.join(directory, `${commit}-${digest}.lock`), JSON.stringify(holder));

  const gone = "b".repeat(40);
  plant(gone, { host: os.hostname(), pid: dead, token: "planted" });
  // Bounded below the build's own wait, so a lock left waited on fails here rather than holding
  // the test for that wait, which sleeps and so outlasts the test's own limit.
  const taken = (() => {
    try {
      return keptDispatchBlocks(directory, gone, fakeBuild(builds, gone), 10_000).commit;
    } catch (error) {
      return error instanceof Error ? error.message : String(error);
    }
  })();
  expect({
    taken,
    builds: builds.length,
    lock: existsSync(path.join(directory, `${gone}-${digest}.lock`)),
  }).toEqual({ taken: gone, builds: 2, lock: false });

  for (const [holder, holds] of [
    [
      { host: os.hostname(), pid: process.pid, token: "live" },
      `pid ${process.pid} on ${os.hostname()}, which still runs`,
    ],
    [
      { host: "elsewhere.invalid", pid: dead, token: "unseen" },
      `pid ${dead} on elsewhere.invalid, which is another host, whose processes this one cannot see`,
    ],
  ] as const) {
    const held = holder.token === "live" ? "c".repeat(40) : "e".repeat(40);
    plant(held, holder);
    expect(() => keptDispatchBlocks(directory, held, fakeBuild(builds, held), 1000)).toThrow(
      `waited 1 s for the build of ${path.join(directory, `${held}-${digest}`, "dispatch-blocks")}, which ${path.join(directory, `${held}-${digest}.lock`)} holds (${holds})`
    );
  }
  expect(builds.length).toBe(2);
});

// Catches: kept builds, which every later call runs, kept where another
// user can put a program of their own: a kept builds' directory left writable by others, or a
// kept build opened from a directory other users can write, or one other users can write.
test("the kept builds' directory is made 0700, and a kept build that another user can write, or whose directory they can write, is refused", () => {
  const directory = path.join(fresh(), "kept");
  mkdirSync(directory);
  chmodSync(directory, 0o777);
  const builds: string[] = [];
  const commit = "f".repeat(40);
  const build = fakeBuild(builds, commit);
  keptDispatchBlocks(directory, commit, build);
  expect((statSync(directory).mode & 0o777).toString(8)).toBe("700");
  const kept = keptDirectory(directory, commit);
  const binary = path.join(kept, "dispatch-blocks");
  chmodSync(kept, 0o777);
  expect(() => keptDispatchBlocks(directory, commit, build)).toThrow(
    `the directory of the kept build ${kept} can be written by other users (mode 777): no kept build another user could have put there is run`
  );
  chmodSync(kept, 0o755);
  chmodSync(binary, 0o775);
  expect(() => keptDispatchBlocks(directory, commit, build)).toThrow(
    `the kept build ${binary} can be written by other users (mode 775): no kept build another user could have put there is run`
  );
  chmodSync(binary, 0o755);
  expect(keptDispatchBlocks(directory, commit, build).commit).toBe(commit);
  expect(builds.length).toBe(1);
});

// Catches a launcher credential reaching either child. Each stand-in notes its environment: the
// parser must see PATH alone, the build each name of the allowlist and no other, and neither the
// planted credential nor GOAUTH, so adding either name to the allowlist fails it.
test("the parser runs with PATH alone, and its build keeps only the configuration allowlist", () => {
  const restore = captureEnvironment([
    ...BUILD_ENVIRONMENT,
    "SKILL_SCENARIOS_PLANTED_TOKEN",
    "GOAUTH",
  ]);
  const directory = fresh();
  try {
    process.env.SKILL_SCENARIOS_PLANTED_TOKEN = "planted";
    process.env.GOAUTH = "planted-authentication";
    for (const name of BUILD_ENVIRONMENT) {
      if (name !== "PATH") process.env[name] = `planted-${name}`;
    }
    process.env.GOFLAGS = "-p=1";
    const names = path.join(directory, "names");
    const noting = `require("node:fs").appendFileSync(${JSON.stringify(names)}, JSON.stringify(Object.keys(process.env).sort()) + "\\n");`;
    const commit = "e".repeat(40);
    const program = path.join(directory, "dispatch-blocks");
    writeFileSync(
      program,
      [
        `#!${process.execPath}`,
        noting,
        `console.log(process.argv[2] === "built" ? ${JSON.stringify(JSON.stringify({ commit, glue: built.glue, docsGlue: built.docsGlue, declares: built.declares }))} : "{}");`,
        "",
      ].join("\n"),
      { mode: 0o755 }
    );
    const bin = path.join(directory, "bin");
    mkdirSync(bin);
    writeFileSync(
      path.join(bin, "go"),
      [`#!${process.execPath}`, noting, "process.exit(1);", ""].join("\n"),
      { mode: 0o755 }
    );
    expect(openDispatchBlocks(program).commit).toBe(commit);
    expect(
      new DispatchBlocks(
        program,
        commit,
        built.glue,
        built.docsGlue,
        built.declares
      ).embeddedSchema()
    ).toBe("{}\n");
    process.env.PATH = `${bin}:${process.env.PATH}`;
    expect(() => buildDispatchBlocks(ENVOY_MODULE, commit, path.join(directory, "built"))).toThrow(
      /^dispatch-blocks\.go does not build against /
    );
    const seen = readFileSync(names, "utf8")
      .trim()
      .split("\n")
      .map((line) => z.array(z.string()).parse(JSON.parse(line)));
    expect(seen.slice(0, 2)).toEqual([["PATH"], ["PATH"]]);
    expect({
      count: seen.length,
      read: seen[2]?.filter((name) => !BUILD_ENVIRONMENT.includes(name)),
      kept: BUILD_ENVIRONMENT.filter((name) => seen[2]?.includes(name)),
    }).toEqual({ count: 3, read: [], kept: BUILD_ENVIRONMENT });
    expect(
      ["SKILL_SCENARIOS_PLANTED_TOKEN", "GOAUTH"].filter((name) => seen[2]?.includes(name))
    ).toEqual([]);
  } finally {
    restore();
  }
});

/** Each name parserDeclarations reads, as a Go file of a planted api package declares it. */
const DECLARATIONS = {
  fileUnderRoleNameRefusal: "func fileUnderRoleNameRefusal() {}",
  specWriter: "func refuseSpecWriter() {}",
  roleFileConversion:
    "const conversion = `update artifacts set kind = 'doc', role = $2 where id = $1 and kind <> 'doc'`",
  filePreconditionRefusal: `func upload() {
    if kind != "doc" {
      s.writeHandlerError(w, &docs.ErrInvalidPrecondition{Reason: "fixture"})
    }
  }`,
} as const;

// Catches: one name's lookup answering for another's, which a module that plants each name alone
// tells apart; or a declaration read from a test file of the api package. The modules are planted
// here, none a served commit's; the control is this repository's envoy module, the tests' parser's,
// which declares the role refusal and conversion, but no writer check and no file-precondition
// refusal.
test("parserDeclarations reads each name from the api package's own Go files, each alone", () => {
  const names = Object.keys(DECLARATIONS) as (keyof typeof DECLARATIONS)[];
  for (const planted of [[], ...names.map((name) => [name]), names]) {
    const module = apiModule(...planted.map((name) => DECLARATIONS[name]));
    writeFileSync(
      path.join(module, "internal", "dispatch", "api", "checks_test.go"),
      `package api\n${Object.values(DECLARATIONS).join("\n")}\n`
    );
    expect(parserDeclarations(module)).toEqual({
      fileUnderRoleNameRefusal: planted.includes("fileUnderRoleNameRefusal"),
      specWriter: planted.includes("specWriter"),
      roleFileConversion: planted.includes("roleFileConversion"),
      filePreconditionRefusal: planted.includes("filePreconditionRefusal"),
      fileVersionTokens: false,
      uploadPrecondition: false,
      approvalCarriesVersion: false,
    });
  }
  expect(built.declares).toEqual({
    fileUnderRoleNameRefusal: true,
    specWriter: false,
    roleFileConversion: true,
    filePreconditionRefusal: false,
    fileVersionTokens: true,
    uploadPrecondition: true,
    approvalCarriesVersion: true,
  });
  expect(openDispatchBlocks(built.binary).declares).toEqual(built.declares);
});

// Each planted statement is code in the control and only a comment in the other fixtures.
// Strings stay intact: a raw SQL string whose text opens with Go comment delimiters still holds
// its statement, which a read that took the delimiters for a comment would blank.
test("declaration choices ignore statements in line and block comments, but keep code", () => {
  for (const name of Object.keys(DECLARATIONS) as (keyof typeof DECLARATIONS)[]) {
    const statement = DECLARATIONS[name];
    const control = parserDeclarations(apiModule(statement));
    expect(control[name]).toBeTrue();
    for (const comment of [
      statement
        .split("\n")
        .map((line) => `// ${line}`)
        .join("\n"),
      `/*\n${statement}\n*/`,
      `packageOnly := true // ${statement.replaceAll("\n", " ")}`,
    ]) {
      expect(parserDeclarations(apiModule(comment))[name]).toBeFalse();
    }
  }
  const delimited = DECLARATIONS.roleFileConversion.replace("`update", "`// /* update");
  expect(parserDeclarations(apiModule(delimited)).roleFileConversion).toBeTrue();
});

// The model.Version field, not another struct, a comment or a test's declaration, chooses whether
// file versions carry tokens. Each absent-field fixture is the present-field fixture's control.
test("file-version tokens follow the model Version field", () => {
  const field = 'Token *string `json:"token,omitempty"`';
  for (const [source, tokens] of [
    [`type Version struct {\n${field}\n}`, true],
    ["type Version struct {\nNumber int\n}", false],
    [`type Other struct {\n${field}\n}\ntype Version struct {}`, false],
    [`type Version struct {\n// ${field}\n}`, false],
    [`type Version struct {\n/*\n${field}\n*/\n}`, false],
  ] as const) {
    const module = apiModule();
    const model = path.join(module, "internal", "dispatch", "model");
    mkdirSync(model, { recursive: true });
    writeFileSync(path.join(model, "model.go"), source);
    writeFileSync(path.join(model, "model_test.go"), `type Version struct {\n${field}\n}`);
    expect(parserDeclarations(module).fileVersionTokens).toBe(tokens);
  }
});

// The field belongs to ArtifactApproval, not another struct, a comment, a literal or a test.
test("approval carry versions follow the model ArtifactApproval field", () => {
  const field = 'CarriesVersion *int `json:"carries_version"`';
  const declaration = `type ArtifactApproval struct {\n${field}\n}`;
  expect(parserDeclarations(ENVOY_MODULE).approvalCarriesVersion).toBeTrue();
  for (const [source, carries] of [
    [declaration, true],
    ["type ArtifactApproval struct {\nState string\n}", false],
    [`type Other struct {\n${field}\n}\ntype ArtifactApproval struct {\n}`, false],
    [`type ArtifactApproval struct {\n// ${field}\n}`, false],
    [`type ArtifactApproval struct {\n/*\n${field}\n*/\n}`, false],
    [`/*\n${declaration}\n*/`, false],
    [`const example = \`\n${declaration}\n\``, false],
    [`const example = ${JSON.stringify(declaration)}`, false],
  ] as const) {
    const module = apiModule();
    const model = path.join(module, "internal", "dispatch", "model");
    mkdirSync(model, { recursive: true });
    writeFileSync(path.join(model, "model.go"), source);
    writeFileSync(path.join(model, "model_test.go"), declaration);
    expect(parserDeclarations(module).approvalCarriesVersion).toBe(carries);
  }
});

// Catches a stand-in told that its served Dispatch reads an issue read's referenced_by_count where
// that Dispatch ignores it, or the other way, which answers the dispatch CLI's issue read as no
// served commit does: the function belongs to the api package's own code, not a comment, a
// literal or a test's. The repository's own api package declares it; each absent fixture is the
// present one's control.
test("an issue read's referenced_by_count follows the api package's issueReadCountsBacklinks", () => {
  const declaration =
    "func issueReadCountsBacklinks(values []string) (bool, error) {\nreturn len(values) == 0, nil\n}";
  expect(issueReadCounts(ENVOY_MODULE)).toBeTrue();
  for (const [source, counts] of [
    [declaration, true],
    ["func getIssue(w http.ResponseWriter, r *http.Request) {}", false],
    [`func issueReadCountsBacklinksOf(values []string) bool {\nreturn true\n}`, false],
    [`// ${declaration.replaceAll("\n", " ")}`, false],
    [`/*\n${declaration}\n*/`, false],
    [`const example = \`\n${declaration}\n\``, false],
  ] as const) {
    const module = apiModule(source);
    writeFileSync(
      path.join(module, "internal", "dispatch", "api", "issue_test.go"),
      `package api\n${declaration}\n`
    );
    expect(issueReadCounts(module)).toBe(counts);
  }
});

// A stale upload changes the document only when the api input declares no precondition.
// Comments, another input and a test's field are absent-field controls, not served source builds.
test("upload preconditions follow the api artifactUploadInput field through replacement state", async () => {
  const field = "precondition *model.EditPrecondition";
  const declaration = `type artifactUploadInput struct {\n${field}\n}`;
  const at = "2026-01-01T00:00:00Z";
  const artifact = {
    id: "upload-input-proof",
    name: "proof.md",
    slug: "proof-md",
    kind: "doc",
    issue_key: "DEMO-21",
    project: "DEMO",
    versions: [{ number: 1, named: false, summary: null }],
  };
  const token = `sha256:${"a".repeat(64)}`;
  const reads = [
    blockSchemaRead(built.embeddedSchema()),
    capturedAnswer(
      "/api/v1/issues/DEMO-21",
      dispatchIssue("DEMO-21", null, { created_at: at, artifacts: [artifact] })
    ),
    capturedAnswer(`/api/v1/artifacts/${artifact.id}/text`, {
      markdown: "Before.\n",
      token,
      version: 1,
    }),
  ];
  for (const [source, takes] of [
    [declaration, true],
    ["type artifactUploadInput struct {\nname string\n}", false],
    [`type Other struct {\n${field}\n}\ntype artifactUploadInput struct {}`, false],
    [`type artifactUploadInput struct {\n// ${field}\n}`, false],
    [`type artifactUploadInput struct {\n/*\n${field}\n*/\n}`, false],
    [`/*\n${declaration}\n*/`, false],
    [`const example = \`\n${declaration}\n\``, false],
  ] as const) {
    const module = apiModule(source);
    writeFileSync(
      path.join(module, "internal", "dispatch", "api", "upload_test.go"),
      `package api\n${declaration}\n`
    );
    const parsed = parserDeclarations(module);
    const build = new DispatchBlocks(built.binary, built.commit, built.glue, built.docsGlue, {
      ...built.declares,
      uploadPrecondition: parsed.uploadPrecondition,
    });
    const writes = new ReplayWrites(reads, { at }, build);
    const answer = await send(writes, "POST", "/api/v1/issues/DEMO-21/artifacts", {
      name: artifact.name,
      content: "After.\n",
      precondition: { document: `sha256:${"b".repeat(64)}` },
    });
    expect([answer.status, answer.body.code]).toEqual(
      takes ? [409, "PRECONDITION_FAILED"] : [201, undefined]
    );
    expect(writes.memory.document(artifact.id)).toMatchObject({
      markdown: takes ? "Before.\n" : "After.\n",
      versions: takes ? [{ number: 1 }] : [{ number: 1 }, { number: 2 }],
    });
    if (takes) expect(writes.memory.document(artifact.id)?.token).toBe(token);
    else expect(writes.memory.document(artifact.id)?.token).not.toBe(token);
  }
});

/** A module of Dispatch's name, planted here and no served commit's, whose api package declares,
 *  where `declares`, a fileUnderRoleNameRefusal of Dispatch's signature that answers the arguments
 *  it is given, and holds the role-name glue's form `form`, else the form its declarations choose
 *  (roleNameGlue), at the path a build places it, beside a probe that calls that form once for a
 *  new artifact and once for one the name finds. */
function roleNameModule(
  declares: boolean,
  form?: (typeof ROLE_NAME_GLUE_SOURCES)[keyof typeof ROLE_NAME_GLUE_SOURCES]
): string {
  const module = fresh();
  const write = (file: string, lines: readonly string[]) => {
    mkdirSync(path.dirname(path.join(module, file)), { recursive: true });
    writeFileSync(path.join(module, file), `${lines.join("\n")}\n`);
  };
  write("go.mod", GO_MOD);
  write("internal/dispatch/model/model.go", [
    "package model",
    "",
    "type Artifact struct {",
    '\tIssueKey *string `json:"issue_key"`',
    '\tSlug     string  `json:"slug"`',
    '\tRole     string  `json:"role"`',
    "}",
  ]);
  write("internal/dispatch/api/artifacts.go", [
    "package api",
    "",
    "type artifactTarget struct {",
    "\tIssueKey *string",
    "\tProject  string",
    "\tSession  string",
    "}",
  ]);
  if (declares)
    write("internal/dispatch/api/refusal.go", [
      "package api",
      "",
      `import (\n\t"encoding/json"\n\t"errors"\n\n\t"${DISPATCH}/model"\n)`,
      "",
      "func fileUnderRoleNameRefusal(target artifactTarget, kind, name string, found *model.Artifact, minted string) error {",
      '\ttext, _ := json.Marshal(map[string]any{"issue": target.IssueKey, "project": target.Project, "session": target.Session, "kind": kind, "name": name, "found": found, "minted": minted})',
      "\treturn errors.New(string(text))",
      "}",
    ]);
  writeFileSync(
    path.join(module, "internal/dispatch/api/skill_scenarios_role_name.go"),
    readFileSync(path.join(import.meta.dir, form ?? roleNameGlue(parserDeclarations(module))))
  );
  write("cmd/probe/main.go", [
    "package main",
    "",
    `import (\n\t"encoding/json"\n\t"os"\n\n\t"${DISPATCH}/api"\n\t"${DISPATCH}/model"\n)`,
    "",
    "func main() {",
    '\tkey := "DEMO-21"',
    "\tanswers := []*string{}",
    '\tfor _, found := range []*model.Artifact{nil, {IssueKey: &key, Slug: "plan-md", Role: "plan"}} {',
    "\t\tvar answer *string",
    '\t\tif err := api.SkillScenariosRoleNameRefusal(key, "file", "plan.md", found, "plan-md"); err != nil {',
    "\t\t\ttext := err.Error()",
    "\t\t\tanswer = &text",
    "\t\t}",
    "\t\tanswers = append(answers, answer)",
    "\t}",
    "\t_ = json.NewEncoder(os.Stdout).Encode(answers)",
    "}",
  ]);
  return module;
}

/** The probe of `module` (roleNameModule, versionBlocksProbeModule) built and run: its exit code,
 *  what it printed and what go said. */
function runProbe(module: string) {
  const result = spawnWithin(
    { part: "the go run of a glue form's probe", boundMs: 120_000 },
    ["go", "run", "./cmd/probe"],
    { cwd: module, env: { ...process.env, GOWORK: "off", GOTOOLCHAIN: "local" } }
  );
  return {
    exitCode: result.exitCode,
    stdout: result.stdout.toString(),
    stderr: result.stderr.toString(),
  };
}

// The selected form builds where its function is declared; the mismatched form cannot build.
// The undeclared form makes no role-name refusal.
test("the role-name glue's selected forms build, and the declaring form requires its function", () => {
  const called = runProbe(roleNameModule(true));
  expect(called.exitCode, called.stderr).toBe(0);
  expect(
    z
      .array(z.string())
      .parse(JSON.parse(called.stdout))
      .map((answer) => {
        const target = JSON.parse(answer);
        return [target.project, target.session];
      })
  ).toEqual([
    ["", ""],
    ["", ""],
  ]);

  const none = runProbe(roleNameModule(false));
  expect(none.exitCode, none.stderr).toBe(0);
  expect(JSON.parse(none.stdout)).toEqual([null, null]);

  const mismatched = runProbe(roleNameModule(false, ROLE_NAME_GLUE_SOURCES.declared));
  expect(mismatched.exitCode).not.toBe(0);
  expect(mismatched.stderr).toContain("undefined: fileUnderRoleNameRefusal");
});

/** A planted module whose artifactUploadInput declares a precondition where `declares`, beside a
 *  probe of the upload-precondition glue's selected form, or `form` for a mismatched control. */
function uploadPreconditionModule(
  declares: boolean,
  form?: (typeof UPLOAD_PRECONDITION_GLUE_SOURCES)[keyof typeof UPLOAD_PRECONDITION_GLUE_SOURCES]
): string {
  const module = plantedModule({
    "internal/dispatch/api/artifacts.go": [
      "package api",
      ...(declares ? ["", `import "${DISPATCH}/model"`] : []),
      "",
      "type artifactUploadInput struct {",
      ...(declares ? ["\tprecondition *model.EditPrecondition"] : []),
      "}",
    ],
    "internal/dispatch/api/probe.go": [
      "package api",
      "",
      `import "${DISPATCH}/model"`,
      "",
      "func Probe() []*model.EditPrecondition {",
      "\tvar absent, current artifactUploadInput",
      ...(declares
        ? ['\tcurrent.precondition = &model.EditPrecondition{Document: "current"}']
        : []),
      "\treturn []*model.EditPrecondition{",
      "\t\tskillScenariosUploadPrecondition(absent),",
      "\t\tskillScenariosUploadPrecondition(current),",
      "\t}",
      "}",
    ],
  });
  return probedModule(
    module,
    [
      [
        "internal/dispatch/api/skill_scenarios_upload_precondition.go",
        form ?? uploadPreconditionGlue(parserDeclarations(module)),
      ],
    ],
    "api"
  );
}

// The selected form builds where its member is declared; the mismatched form cannot build.
// The undeclared form reads no precondition.
test("the upload-precondition glue's selected forms build, and the declaring form requires its member", () => {
  const called = runProbe(uploadPreconditionModule(true));
  expect(called.exitCode, called.stderr).toBe(0);
  expect(JSON.parse(called.stdout)).toEqual([null, { document: "current" }]);

  const none = runProbe(uploadPreconditionModule(false));
  expect(none.exitCode, none.stderr).toBe(0);
  expect(JSON.parse(none.stdout)).toEqual([null, null]);

  const mismatched = runProbe(
    uploadPreconditionModule(false, UPLOAD_PRECONDITION_GLUE_SOURCES.declared)
  );
  expect(mismatched.exitCode).not.toBe(0);
  expect(mismatched.stderr).toContain("input.precondition undefined");
});

/** A module of Dispatch's name, planted here and no served commit's, whose docs package declares,
 *  where `declares`, a VersionBlocks of Dispatch's signature that answers from what it is given,
 *  and holds the version-blocks glue's form `form`, else the one its declaration chooses
 *  (versionBlocksGlue), at the path a build places it, beside a probe that calls that form once. */
function versionBlocksProbeModule(declares: boolean, form?: VersionBlocksGlue): string {
  const module = fresh();
  const write = (file: string, lines: readonly string[]) => {
    mkdirSync(path.dirname(path.join(module, file)), { recursive: true });
    writeFileSync(path.join(module, file), `${lines.join("\n")}\n`);
  };
  write("go.mod", GO_MOD);
  write("internal/dispatch/model/model.go", [
    "package model",
    "",
    "type ArtifactBlock struct {",
    '\tID string `json:"id"`',
    "}",
  ]);
  write("internal/dispatch/docs/mutation.go", [
    "package docs",
    ...(declares
      ? [
          "",
          `import "${DISPATCH}/model"`,
          "",
          `${VERSION_BLOCKS_DECLARED} {`,
          '\treturn "rendered " + stored, []model.ArtifactBlock{{ID: stored}}, nil',
          "}",
        ]
      : []),
  ]);
  writeFileSync(
    path.join(module, "internal/dispatch/docs/skill_scenarios_version_blocks.go"),
    readFileSync(path.join(import.meta.dir, form ?? versionBlocksGlue(module, "f".repeat(40))))
  );
  write("cmd/probe/main.go", [
    "package main",
    "",
    `import (\n\t"encoding/json"\n\t"os"\n\n\t"${DISPATCH}/docs"\n)`,
    "",
    "func main() {",
    '\tmarkdown, blocks, read, err := docs.SkillScenariosVersionBlocks("stored")',
    "\t_ = json.NewEncoder(os.Stdout).Encode([]any{markdown, blocks, read, err})",
    "}",
  ]);
  return module;
}

// Each selected form builds; the declaring form cannot build without VersionBlocks, and the
// undeclared form reads no blocks.
test("the version-blocks glue's selected forms build, and the declaring form requires VersionBlocks", () => {
  const called = runProbe(versionBlocksProbeModule(true));
  expect(called.exitCode, called.stderr).toBe(0);
  expect(JSON.parse(called.stdout)[2]).toBe(true);
  expect(JSON.parse(called.stdout)[0]).toStartWith("rendered ");

  const none = runProbe(versionBlocksProbeModule(false));
  expect(none.exitCode, none.stderr).toBe(0);
  expect(JSON.parse(none.stdout)).toEqual(["stored", null, false, null]);

  const mismatched = runProbe(
    versionBlocksProbeModule(false, VERSION_BLOCKS_GLUE.forms.declared.source)
  );
  expect(mismatched.exitCode).not.toBe(0);
  expect(mismatched.stderr).toContain("undefined: VersionBlocks");
});

/** The pmdoc and model packages a planted module holds for the declared glues' probes: the types
 *  their forms name, and an AskContentError that names the node it is given. */
const STUB_PACKAGES = {
  "internal/dispatch/pmdoc/pmdoc.go": [
    "package pmdoc",
    "",
    'import "errors"',
    "",
    "type Node struct{ Type string }",
    "type BlockOffset struct{}",
    "type Layout struct{}",
    "type ValidDocument struct{ Text string }",
    "type BlockSchema struct{ Version int }",
    "",
    'func AskContentError(node *Node) error { return errors.New("AskContentError " + node.Type) }',
  ],
  "internal/dispatch/model/model.go": [
    "package model",
    "",
    'type EditOp struct{ Op string `json:"op"` }',
    'type EditPrecondition struct{ Document string `json:"document"` }',
    'type Artifact struct{ Slug string `json:"slug"` }',
  ],
} as const;

/** The error-text helper shared by planted probes: "" for no error. */
const ERROR_TEXT_HELPER = [
  "func text(err error) string {",
  "\tif err == nil {",
  '\t\treturn ""',
  "\t}",
  "\treturn err.Error()",
  "}",
];

/** The helpers of an api package's probe: a JSON request whose body is `body`, and an error's
 *  words, "" for none. */
const API_PROBE_HELPERS = [
  "func request(body string) *http.Request {",
  '\tr := httptest.NewRequest(http.MethodPost, "/api/v1", bytes.NewReader([]byte(body)))',
  '\tr.Header.Set("Content-Type", "application/json")',
  "\treturn r",
  "}",
  "",
  ...ERROR_TEXT_HELPER,
];

/** A module of Dispatch's name, planted here and no served commit's, holding `files`, each a path
 *  under the module and its lines, beside STUB_PACKAGES. */
function plantedModule(files: Readonly<Record<string, readonly string[]>>): string {
  const module = fresh();
  const planted = {
    "go.mod": GO_MOD,
    ...STUB_PACKAGES,
    ...files,
  };
  for (const [file, lines] of Object.entries(planted)) {
    mkdirSync(path.dirname(path.join(module, file)), { recursive: true });
    writeFileSync(path.join(module, file), `${lines.join("\n")}\n`);
  }
  return module;
}

/** `module` with each of `forms`, a declared glue's form by the path a build places it at and its
 *  source, placed there, and a probe that prints as JSON what Probe, which the planted package
 *  `probed` of Dispatch's declares, answers. */
function probedModule(
  module: string,
  forms: readonly (readonly [string, string])[],
  probed: string
): string {
  for (const [placed, source] of forms) {
    mkdirSync(path.dirname(path.join(module, placed)), { recursive: true });
    writeFileSync(path.join(module, placed), readFileSync(path.join(import.meta.dir, source)));
  }
  mkdirSync(path.join(module, "cmd", "probe"), { recursive: true });
  writeFileSync(
    path.join(module, "cmd", "probe", "main.go"),
    [
      "package main",
      "",
      `import (\n\t"encoding/json"\n\t"os"\n\n\t"${DISPATCH}/${probed}"\n)`,
      "",
      `func main() { _ = json.NewEncoder(os.Stdout).Encode(${probed}.Probe()) }`,
      "",
    ].join("\n")
  );
  return module;
}

/** The docs package's functions the written-ask glue reads, each as a commit declares it, each
 *  answering an error that names it and what it was given. */
const WRITTEN_ASK_DECLARATIONS = {
  readWrittenAskBlockStrictly:
    'func readWrittenAskBlockStrictly(node *pmdoc.Node) error { return errors.New("readWrittenAskBlockStrictly " + node.Type) }',
  validateWrittenAskBlocks:
    'func validateWrittenAskBlocks(tree *pmdoc.Node) error { return errors.New("validateWrittenAskBlocks " + tree.Type) }',
  askRefusalInstead:
    'func askRefusalInstead(markdown string, err error) error { return errors.New("askRefusalInstead " + markdown + " " + err.Error()) }',
} as const;

/** A planted module whose docs package declares readAskBlockStrictly, as every commit does, and
 *  each of `names`, beside a Probe that calls each function a form of the written-ask glue
 *  defines. */
function writtenAskModule(...names: (keyof typeof WRITTEN_ASK_DECLARATIONS)[]): string {
  const imports = `import (\n\t"errors"\n\n\t"${DISPATCH}/pmdoc"\n)`;
  return plantedModule({
    "internal/dispatch/docs/ask_blocks.go": [
      "package docs",
      "",
      imports,
      "",
      'func readAskBlockStrictly(node *pmdoc.Node) error { return errors.New("readAskBlockStrictly " + node.Type) }',
      ...names.map((name) => WRITTEN_ASK_DECLARATIONS[name]),
    ],
    "internal/dispatch/docs/probe.go": [
      "package docs",
      "",
      imports,
      "",
      "func Probe() []string {",
      '\tnode := &pmdoc.Node{Type: "ask"}',
      "\treturn []string{",
      "\t\tskillScenariosReplaceAskCheck(node).Error(),",
      "\t\tskillScenariosSeedAsks(node).Error(),",
      '\t\tskillScenariosAskRefusalInstead("markdown", errors.New("parse")).Error(),',
      "\t}",
      "}",
    ],
  });
}

// Each form routes changed asks, seed asks and parse refusals to its declared rules or fallback.
// A mixed set is refused, and the declaring form cannot build without its functions.
test("the written-ask glue selects buildable forms and refuses a mix", () => {
  const commit = "a".repeat(40);
  const { reads, blocks, contentErrors } = WRITTEN_ASK_GLUE.forms;
  const all = writtenAskModule(
    "readWrittenAskBlockStrictly",
    "validateWrittenAskBlocks",
    "askRefusalInstead"
  );
  const validating = writtenAskModule("validateWrittenAskBlocks");
  const none = writtenAskModule();
  expect([all, validating, none].map((module) => writtenAskGlue(module, commit))).toEqual([
    reads.source,
    blocks.source,
    contentErrors.source,
  ]);
  const mix = writtenAskModule("readWrittenAskBlockStrictly", "askRefusalInstead");
  expect(() => writtenAskGlue(mix, commit)).toThrow(
    `dispatch-blocks.go does not build against ${mix} at ${commit}: no one form of its written-ask glue matches what ${path.join(mix, "internal", "dispatch", "docs")} declares of readWrittenAskBlockStrictly, validateWrittenAskBlocks, askRefusalInstead: ${WRITTEN_ASK_DECLARATIONS.readWrittenAskBlockStrictly}; ${WRITTEN_ASK_DECLARATIONS.askRefusalInstead}`
  );
  const probe = (module: string, source: string) =>
    runProbe(probedModule(module, [[WRITTEN_ASK_GLUE.placed, source]], "docs"));
  for (const [module, answered] of [
    [
      all,
      [
        "readWrittenAskBlockStrictly ask",
        "validateWrittenAskBlocks ask",
        "askRefusalInstead markdown parse",
      ],
    ],
    [validating, ["readAskBlockStrictly ask", "validateWrittenAskBlocks ask", "parse"]],
    [none, ["AskContentError ask", "AskContentError ask", "parse"]],
  ] as const) {
    const called = probe(module, writtenAskGlue(module, commit));
    expect(called.exitCode, called.stderr).toBe(0);
    expect(JSON.parse(called.stdout)).toEqual(answered);
  }
  const mismatched = probe(writtenAskModule(), reads.source);
  expect(mismatched.exitCode).not.toBe(0);
  expect(mismatched.stderr).toContain("undefined: readWrittenAskBlockStrictly");
});

/** The docs package's functions the layout glue reads, each as a commit declares it:
 *  renderTreeWithLayout in its four-result and its renderedTree signature, and refuseCICheckBlocks
 *  in each of the two signatures commits declared it with. */
const LAYOUT_DECLARATIONS = {
  renderTreeWithLayout:
    'func renderTreeWithLayout(tree *pmdoc.Node) (string, []pmdoc.BlockOffset, *pmdoc.Layout, error) { return "renderTreeWithLayout " + tree.Type, nil, nil, nil }',
  renderTreeWithLayoutRendered:
    'type renderedTree struct{ markdown string }\n\nfunc renderTreeWithLayout(tree *pmdoc.Node) (renderedTree, error) { return renderedTree{markdown: "renderedTree " + tree.Type}, nil }',
  adviseRemovedPreconditionBlock:
    'func adviseRemovedPreconditionBlock(tree *batchTree, ops []model.EditOp, err error) error { return fmt.Errorf("advised %d ops: %w", len(ops), err) }',
  refuseCICheckBlocks:
    "func refuseCICheckBlocks(ctx context.Context, tx pgx.Tx, artifactID string, tree, prior *pmdoc.Node) error { return nil }",
  refuseIntroducedCIChecks:
    "func refuseCICheckBlocks(ctx context.Context, tx pgx.Tx, artifactID string, introduced []introducedCICheck) error { return nil }",
} as const;

/** A planted module whose docs package declares renderTree, as every commit does, and each of
 *  `names`, beside a Probe that calls each function a form of the layout glue defines and reads
 *  its SkillScenariosCheckBlockRule. */
function layoutModule(...names: (keyof typeof LAYOUT_DECLARATIONS)[]): string {
  return plantedModule({
    "internal/pgx/pgx.go": ["package pgx", "", "type Tx interface{}"],
    "internal/dispatch/docs/tree.go": [
      "package docs",
      "",
      `import (\n\t"context"\n\t"fmt"\n\n\t"${DISPATCH}/model"\n\t"${DISPATCH}/pmdoc"\n\t"github.com/sjawhar/envoy/internal/pgx"\n)`,
      "",
      "var (",
      "\t_ context.Context",
      "\t_ pgx.Tx",
      "\t_ = fmt.Errorf",
      "\t_ model.EditOp",
      ")",
      "",
      "type batchTree struct{}",
      "",
      "type introducedCICheck struct{}",
      "",
      'func renderTree(tree *pmdoc.Node) (string, error) { return "renderTree " + tree.Type, nil }',
      ...names.map((name) => LAYOUT_DECLARATIONS[name]),
    ],
    "internal/dispatch/docs/probe.go": [
      "package docs",
      "",
      `import (\n\t"errors"\n\n\t"${DISPATCH}/model"\n\t"${DISPATCH}/pmdoc"\n)`,
      "",
      "func Probe() []any {",
      '\trendered, err := skillScenariosReplaceRender(&pmdoc.Node{Type: "doc"})',
      '\trefused := skillScenariosPreconditionRefusal(&batchTree{}, []model.EditOp{{Op: "insert"}}, errors.New("stale"))',
      "\treturn []any{rendered, err == nil, refused.Error(), SkillScenariosCheckBlockRule}",
      "}",
    ],
  });
}

// Both refuseCICheckBlocks signatures select the layout render, precondition advice and check
// rule, with the four-result render's form or the renderedTree render's form as the package
// declares renderTreeWithLayout; the undeclared form uses the plain render and refusal and answers
// no check rule.
test("the layout glue selects buildable forms and refuses a mix", () => {
  const commit = "b".repeat(40);
  const { declared, rendered, undeclared } = LAYOUT_GLUE.forms;
  const withTrees = layoutModule(
    "renderTreeWithLayout",
    "adviseRemovedPreconditionBlock",
    "refuseCICheckBlocks"
  );
  const withIntroduced = layoutModule(
    "renderTreeWithLayout",
    "adviseRemovedPreconditionBlock",
    "refuseIntroducedCIChecks"
  );
  const withRendered = layoutModule(
    "renderTreeWithLayoutRendered",
    "adviseRemovedPreconditionBlock",
    "refuseIntroducedCIChecks"
  );
  const none = layoutModule();
  expect(
    [withTrees, withIntroduced, withRendered, none].map((module) => layoutGlue(module, commit))
  ).toEqual([declared.source, declared.source, rendered.source, undeclared.source]);
  const mix = layoutModule("renderTreeWithLayout", "adviseRemovedPreconditionBlock");
  expect(() => layoutGlue(mix, commit)).toThrow(
    `dispatch-blocks.go does not build against ${mix} at ${commit}: no one form of its layout glue matches what ${path.join(mix, "internal", "dispatch", "docs")} declares of renderTreeWithLayout, adviseRemovedPreconditionBlock, refuseCICheckBlocks: ${LAYOUT_DECLARATIONS.renderTreeWithLayout}; ${LAYOUT_DECLARATIONS.adviseRemovedPreconditionBlock}`
  );
  const probe = (module: string, source: string) =>
    runProbe(probedModule(module, [[LAYOUT_GLUE.placed, source]], "docs"));
  for (const [module, answered] of [
    [withTrees, ["renderTreeWithLayout doc", true, "advised 1 ops: stale", true]],
    [withIntroduced, ["renderTreeWithLayout doc", true, "advised 1 ops: stale", true]],
    [withRendered, ["renderedTree doc", true, "advised 1 ops: stale", true]],
    [none, ["renderTree doc", true, "stale", false]],
  ] as const) {
    const called = probe(module, layoutGlue(module, commit));
    expect(called.exitCode, called.stderr).toBe(0);
    expect(JSON.parse(called.stdout)).toEqual(answered);
  }
  const mismatched = probe(layoutModule(), declared.source);
  expect(mismatched.exitCode).not.toBe(0);
  expect(mismatched.stderr).toContain("undefined: renderTreeWithLayout");
  const fourResultsOverRendered = probe(withRendered, declared.source);
  expect(fourResultsOverRendered.exitCode).not.toBe(0);
  expect(fourResultsOverRendered.stderr).toContain("assignment mismatch");
});

/** The docs package's declarations the anchor glue's forms call or are chosen by, each as a commit
 *  declares it: markQuoteInTxn, which writes the mark it finds and records the step, and
 *  (*Service).markAt, whose presence marks a package whose MarkQuote finds and marks in two steps. */
const ANCHOR_DECLARATIONS = {
  markQuoteInTxn:
    'func markQuoteInTxn(txn *crdt.Transaction, fragment *crdt.YXmlFragment, doc *pmdoc.Node, quote string, occurrence, near *int, spec MarkSpec) (pmdoc.Range, error) { if quote == "missing" { return pmdoc.Range{}, errors.New("quote not found") }; txn.Marks = append(txn.Marks, "markQuoteInTxn "+quote+" "+spec.ID); return pmdoc.Range{}, nil }',
  markAt:
    "func (s *Service) markAt(ctx context.Context, artifactID string, mark MarkSpec, find func(*pmdoc.Node) (pmdoc.Range, error)) (Anchored, error) { return Anchored{}, nil }",
} as const;

/** A planted module whose docs package declares MarkSpec, Service and documentSchemaError and each
 *  of `names`, with stand-ins of ygo's crdt and of pmdoc's FindQuote and MarkRange, beside a Probe
 *  that writes three marks through the anchor glue's form: one found and taken, one whose quote is
 *  missing, and one the mark's schema refuses. */
function anchorModule(...names: (keyof typeof ANCHOR_DECLARATIONS)[]): string {
  return plantedModule({
    "go.mod": [
      ...GO_MOD,
      "",
      "require github.com/reearth/ygo v0.0.0",
      "",
      "replace github.com/reearth/ygo => ./ygo",
    ],
    "ygo/go.mod": ["module github.com/reearth/ygo", "", "go 1.27.3"],
    "ygo/crdt/crdt.go": [
      "package crdt",
      "",
      "type Transaction struct{ Marks []string }",
      "type YXmlFragment struct{}",
    ],
    "internal/dispatch/pmdoc/anchor.go": [
      "package pmdoc",
      "",
      'import (\n\t"errors"\n\t"fmt"\n\n\t"github.com/reearth/ygo/crdt"\n)',
      "",
      "type Range struct{ From, To int }",
      "type Mark struct{ Type string }",
      "",
      "func FindQuote(doc *Node, quote string, occurrence *int, near *int) (Range, error) {",
      '\tif quote == "missing" { return Range{}, errors.New("quote not found") }',
      "\treturn Range{From: len(doc.Type), To: len(quote)}, nil",
      "}",
      "",
      "func MarkRange(txn *crdt.Transaction, frag *crdt.YXmlFragment, r Range, mark Mark) error {",
      '\tif mark.Type == "refused" { return errors.New("mark refused") }',
      '\ttxn.Marks = append(txn.Marks, fmt.Sprintf("MarkRange %d-%d %s", r.From, r.To, mark.Type))',
      "\treturn nil",
      "}",
    ],
    "internal/dispatch/docs/marks.go": [
      "package docs",
      "",
      `import (\n\t"context"\n\t"errors"\n\n\t"github.com/reearth/ygo/crdt"\n\n\t"${DISPATCH}/pmdoc"\n)`,
      "",
      "var (",
      "\t_ context.Context",
      "\t_ = errors.New",
      "\t_ *crdt.Transaction",
      ")",
      "",
      "type MarkSpec struct{ Kind, ID string }",
      "",
      "func (m MarkSpec) pmMark() pmdoc.Mark { return pmdoc.Mark{Type: m.Kind} }",
      "",
      "type Anchored struct{}",
      "",
      "type Service struct{}",
      "",
      'func documentSchemaError(err error) error { if err == nil { return nil }; return errors.New("schema: " + err.Error()) }',
      ...names.map((name) => ANCHOR_DECLARATIONS[name]),
    ],
    "internal/dispatch/docs/probe.go": [
      "package docs",
      "",
      `import (\n\t"github.com/reearth/ygo/crdt"\n\n\t"${DISPATCH}/pmdoc"\n)`,
      ...ERROR_TEXT_HELPER,
      "",
      "func Probe() []any {",
      "\ttxn := &crdt.Transaction{}",
      '\tlive := &pmdoc.Node{Type: "doc"}',
      '\twritten := skillScenariosMarkQuote(txn, &crdt.YXmlFragment{}, live, "quote", nil, MarkSpec{Kind: "comment", ID: "c1"})',
      '\tmissing := skillScenariosMarkQuote(txn, &crdt.YXmlFragment{}, live, "missing", nil, MarkSpec{Kind: "comment", ID: "c2"})',
      '\trefused := skillScenariosMarkQuote(txn, &crdt.YXmlFragment{}, live, "quote", nil, MarkSpec{Kind: "refused", ID: "c3"})',
      "\treturn []any{txn.Marks, text(written), text(missing), text(refused)}",
      "}",
    ],
  });
}

// A package that declares no markAt takes the one-step markQuoteInTxn form; one that declares
// markAt takes the find-then-mark form, whose schema refusal is the document's schema error, as
// markAt's is. The one-step form does not build against a package that declares no markQuoteInTxn.
test("the anchor glue selects buildable forms and refuses another markAt", () => {
  const commit = "d".repeat(40);
  const { quoteInTxn, markRange } = ANCHOR_GLUE.forms;
  const inTxn = anchorModule("markQuoteInTxn");
  const twoSteps = anchorModule("markAt");
  expect([inTxn, twoSteps].map((module) => anchorGlue(module, commit))).toEqual([
    quoteInTxn.source,
    markRange.source,
  ]);
  expect(anchorGlue(ENVOY_MODULE, commit)).toBe(markRange.source);
  const other = anchorModule("markQuoteInTxn");
  writeFileSync(
    path.join(other, "internal", "dispatch", "docs", "other.go"),
    "package docs\nfunc (s *Service) markAt(artifactID string) error { return nil }\n"
  );
  expect(() => anchorGlue(other, commit)).toThrow(
    `dispatch-blocks.go does not build against ${other} at ${commit}: no one form of its anchor glue matches what ${path.join(other, "internal", "dispatch", "docs")} declares of Service.markAt: func (s *Service) markAt(artifactID string) error { return nil }`
  );
  const probe = (module: string, source: string) =>
    runProbe(probedModule(module, [[ANCHOR_GLUE.placed, source]], "docs"));
  for (const [module, answered] of [
    [inTxn, [["markQuoteInTxn quote c1", "markQuoteInTxn quote c3"], "", "quote not found", ""]],
    [twoSteps, [["MarkRange 3-5 comment"], "", "quote not found", "schema: mark refused"]],
  ] as const) {
    const called = probe(module, anchorGlue(module, commit));
    expect(called.exitCode, called.stderr).toBe(0);
    expect(JSON.parse(called.stdout)).toEqual(answered);
  }
  const mismatched = probe(anchorModule("markAt"), quoteInTxn.source);
  expect(mismatched.exitCode).not.toBe(0);
  expect(mismatched.stderr).toContain("undefined: markQuoteInTxn");
});

/** The read-back glue's declarations, as a commit declares each: editBatch's readBack, answering
 *  what it reads back of the document it is given, EditOutcome's Written, and
 *  renderValidTextSources, the render with sources of a package that declares it in place of
 *  documentRenderingValidWithLayout. */
const READ_BACK_DECLARATIONS = {
  "editBatch.readBack":
    'func (b editBatch) readBack(written pmdoc.ValidDocument) (string, error) { return "read back " + written.Text, nil }',
  "editBatch.readBackOffsets":
    'func (b editBatch) readBack(written *pmdoc.Node, markdown string, offsets []pmdoc.BlockOffset) string { reads++; return fmt.Sprintf("read back %s / %s / %d", written.Type, markdown, len(offsets)) }',
  "EditOutcome.Written": "Written string",
  renderValidTextSources:
    "func renderValidTextSources(written pmdoc.ValidDocument, warm bool) (renderedTree, error) {",
} as const;

/** A planted module whose docs package declares editBatch, EditOutcome and each of `names`, beside
 *  a Probe that calls each function a form of the read-back glue defines. A module that declares
 *  readBack's offsets form renders with documentRenderingValidWithLayout, or with
 *  renderValidTextSources in its place where `names` holds it. */
function readBackModule(...names: (keyof typeof READ_BACK_DECLARATIONS)[]): string {
  return plantedModule({
    "internal/dispatch/docs/edits.go": [
      "package docs",
      "",
      `import "${DISPATCH}/pmdoc"`,
      ...(names.includes("editBatch.readBackOffsets") ? ['import "fmt"', 'import "errors"'] : []),
      "",
      "var _ pmdoc.ValidDocument",
      "",
      "type editBatch struct{}",
      "",
      "type EditOutcome struct {",
      "\tChanged bool",
      ...(names.includes("EditOutcome.Written")
        ? [`\t${READ_BACK_DECLARATIONS["EditOutcome.Written"]}`]
        : []),
      "}",
      ...(names.includes("editBatch.readBack")
        ? [READ_BACK_DECLARATIONS["editBatch.readBack"]]
        : []),
      ...(names.includes("editBatch.readBackOffsets")
        ? ["var reads int", READ_BACK_DECLARATIONS["editBatch.readBackOffsets"]]
        : []),
      ...(names.includes("editBatch.readBackOffsets") && !names.includes("renderValidTextSources")
        ? [
            "func documentRenderingValidWithLayout(written pmdoc.ValidDocument) (string, []pmdoc.BlockOffset, *pmdoc.Layout, error) {",
            '\tif written.Text == "bad" { return "", nil, nil, errors.New("render refused") }',
            '\treturn "rendered " + written.Text, []pmdoc.BlockOffset{{}}, nil, nil',
            "}",
          ]
        : []),
      ...(names.includes("renderValidTextSources")
        ? [
            "type renderedTree struct {",
            "\tmarkdown string",
            "\toffsets  []pmdoc.BlockOffset",
            "}",
            READ_BACK_DECLARATIONS.renderValidTextSources,
            '\tif written.Text == "bad" { return renderedTree{}, errors.New("render refused") }',
            '\treturn renderedTree{markdown: "sourced " + written.Text, offsets: []pmdoc.BlockOffset{{}, {}}}, nil',
            "}",
          ]
        : []),
    ],
    "internal/dispatch/docs/probe.go": [
      "package docs",
      "",
      `import "${DISPATCH}/pmdoc"`,
      ...ERROR_TEXT_HELPER,
      "",
      "func Probe() []any {",
      '\toutcome, err := skillScenariosReadBack(editBatch{}, EditOutcome{Changed: true}, pmdoc.ValidDocument{Text: "text"})',
      "\twritten, answered := SkillScenariosWritten(outcome)",
      ...(names.includes("editBatch.readBackOffsets")
        ? [
            '\tfailed, failure := skillScenariosReadBack(editBatch{}, EditOutcome{Written: "old"}, pmdoc.ValidDocument{Text: "bad"})',
            "\treturn []any{written, answered, err == nil, failed.Written, text(failure), reads}",
          ]
        : []),
      ...(names.includes("editBatch.readBackOffsets")
        ? []
        : ["\treturn []any{written, answered, err == nil}"]),
      "}",
    ],
    "internal/dispatch/pmdoc/read_back.go": [
      "package pmdoc",
      "func (d ValidDocument) Node() *Node { return &Node{Type: d.Text} }",
    ],
  });
}

// Every selected API builds and delegates its output. Unknown, missing and mixed declarations
// are refused, and a native rendering failure reaches the caller without a fabricated Written.
// A package that renders with renderValidTextSources takes the sources form; the rendered form,
// which calls documentRenderingValidWithLayout, does not build against it.
test("the read-back glue selects buildable forms and refuses a mix", () => {
  const commit = "c".repeat(40);
  const { declared, rendered, sources, undeclared } = READ_BACK_GLUE.forms;
  const both = readBackModule("editBatch.readBack", "EditOutcome.Written");
  const native = readBackModule("editBatch.readBackOffsets", "EditOutcome.Written");
  const sourced = readBackModule(
    "editBatch.readBackOffsets",
    "EditOutcome.Written",
    "renderValidTextSources"
  );
  const none = readBackModule();
  expect([both, native, sourced, none].map((module) => readBackGlue(module, commit))).toEqual([
    declared.source,
    rendered.source,
    sources.source,
    undeclared.source,
  ]);
  const unrelated = readBackModule();
  for (const declaration of [
    "func (other) readBack() {}",
    "func (o other) readBack() {}",
    "func (o *other) readBack() {}",
    "func readBack() {}",
  ]) {
    writeFileSync(
      path.join(unrelated, "internal", "dispatch", "docs", "other.go"),
      ["package docs", "", "type other struct{}", "", declaration].join("\n")
    );
    expect(readBackGlue(unrelated, commit)).toBe(undeclared.source);
  }
  const docs = (module: string) => path.join(module, "internal", "dispatch", "docs");
  const methodOnly = readBackModule("editBatch.readBack");
  expect(() => readBackGlue(methodOnly, commit)).toThrow(
    `dispatch-blocks.go does not build against ${methodOnly} at ${commit}: no one form of its read-back glue matches what ${docs(methodOnly)} declares of editBatch.readBack, EditOutcome.Written, renderValidTextSources: ${READ_BACK_DECLARATIONS["editBatch.readBack"]}`
  );
  const memberOnly = readBackModule("EditOutcome.Written");
  expect(() => readBackGlue(memberOnly, commit)).toThrow(
    `dispatch-blocks.go does not build against ${memberOnly} at ${commit}: no one form of its read-back glue matches what ${docs(memberOnly)} declares of editBatch.readBack, EditOutcome.Written, renderValidTextSources: Written string`
  );
  const mixed = readBackModule(
    "editBatch.readBack",
    "editBatch.readBackOffsets",
    "EditOutcome.Written"
  );
  expect(() => readBackGlue(mixed, commit)).toThrow("no one form of its read-back glue");
  const unknown = readBackModule("EditOutcome.Written");
  writeFileSync(
    path.join(docs(unknown), "unknown.go"),
    "package docs\nfunc (b editBatch) readBack(written string) string { return written }\n"
  );
  expect(() => readBackGlue(unknown, commit)).toThrow("no one form of its read-back glue");
  const probe = (module: string, source: string) =>
    runProbe(probedModule(module, [[READ_BACK_GLUE.placed, source]], "docs"));
  for (const module of [both, native, sourced, none]) {
    const called = probe(module, readBackGlue(module, commit));
    expect(called.exitCode, called.stderr).toBe(0);
    if (module === none) expect(JSON.parse(called.stdout)).toEqual(["", false, true]);
    else if (module === native)
      expect(JSON.parse(called.stdout)).toEqual([
        "read back text / rendered text / 1",
        true,
        true,
        "",
        "render refused",
        1,
      ]);
    else if (module === sourced)
      expect(JSON.parse(called.stdout)).toEqual([
        "read back text / sourced text / 2",
        true,
        true,
        "",
        "render refused",
        1,
      ]);
    else {
      const answered = JSON.parse(called.stdout);
      expect(answered[0]).toStartWith("read back ");
      expect(answered[1]).toBe(true);
    }
  }
  const mismatched = probe(readBackModule(), declared.source);
  expect(mismatched.exitCode).not.toBe(0);
  expect(mismatched.stderr).toContain("readBack");
  const renderedOverSources = probe(sourced, rendered.source);
  expect(renderedOverSources.exitCode).not.toBe(0);
  expect(renderedOverSources.stderr).toContain("undefined: documentRenderingValidWithLayout");
});

// A raw string may describe a struct or a function without declaring either.
test("shared declaration scans ignore fields and functions in Go literals", () => {
  const commit = "5".repeat(40);
  const { declared, undeclared } = READ_BACK_GLUE.forms;
  expect(readBackGlue(readBackModule("editBatch.readBack", "EditOutcome.Written"), commit)).toBe(
    declared.source
  );
  for (const example of [
    "type EditOutcome struct {\nWritten string\n}",
    READ_BACK_DECLARATIONS["editBatch.readBack"],
    `type EditOutcome struct {\nWritten string\n}\n${READ_BACK_DECLARATIONS["editBatch.readBack"]}`,
  ]) {
    const module = readBackModule();
    writeFileSync(
      path.join(module, "internal/dispatch/docs/example.go"),
      `package docs\nconst example = \`\n${example}\n\`\n`
    );
    expect(readBackGlue(module, commit)).toBe(undeclared.source);
  }
});

/** Install as every pmdoc package that declares one declares it, answering the version of what it
 *  is given. */
const INSTALL =
  'func Install(value BlockSchema) error { return fmt.Errorf("installed %d", value.Version) }';

/** A planted module whose pmdoc package declares `install`, where given, beside a Probe that calls
 *  the schema glue's form's SkillScenariosInstall. */
function schemaModule(install?: string): string {
  return plantedModule({
    ...(install === undefined
      ? {}
      : {
          "internal/dispatch/pmdoc/manifest.go": ["package pmdoc", "", 'import "fmt"', "", install],
        }),
    "internal/dispatch/pmdoc/probe.go": [
      "package pmdoc",
      "",
      "func Probe() string {",
      "\tif err := SkillScenariosInstall(BlockSchema{Version: 3}); err != nil {",
      "\t\treturn err.Error()",
      "\t}",
      '\treturn ""',
      "}",
    ],
  });
}

// Both selected forms build; an unsupported signature is refused and the declaring form cannot
// build without Install. The undeclared form installs nothing.
test("the schema glue selects buildable forms and refuses another signature", () => {
  const commit = "d".repeat(40);
  const { declared, undeclared } = SCHEMA_GLUE.forms;
  const installing = schemaModule(INSTALL);
  const none = schemaModule();
  expect([installing, none].map((module) => schemaGlue(module, commit))).toEqual([
    declared.source,
    undeclared.source,
  ]);
  const other =
    'func Install(value BlockSchema, strict bool) error { return fmt.Errorf("installed %d", value.Version) }';
  const otherModule = schemaModule(other);
  expect(() => schemaGlue(otherModule, commit)).toThrow(
    `dispatch-blocks.go does not build against ${otherModule} at ${commit}: no one form of its schema glue matches what ${path.join(otherModule, "internal", "dispatch", "pmdoc")} declares of Install: ${other}`
  );
  const probe = (module: string, source: string) =>
    runProbe(probedModule(module, [[SCHEMA_GLUE.placed, source]], "pmdoc"));
  for (const module of [installing, none]) {
    const called = probe(module, schemaGlue(module, commit));
    expect(called.exitCode, called.stderr).toBe(0);
    if (module === none) expect(JSON.parse(called.stdout)).toBe("");
    else expect(JSON.parse(called.stdout)).toStartWith("installed ");
  }
  const mismatched = probe(schemaModule(), declared.source);
  expect(mismatched.exitCode).not.toBe(0);
  expect(mismatched.stderr).toContain("undefined: Install");
});

/** decodeJSON as a planted api package declares it: a strict read of a request's body into value,
 *  refused in words of its own. */
const DECODE_JSON = [
  "func decodeJSON(r *http.Request, value any) error {",
  "\tdecoder := json.NewDecoder(r.Body)",
  "\tdecoder.DisallowUnknownFields()",
  "\tif err := decoder.Decode(value); err != nil {",
  '\t\treturn fmt.Errorf("refused: %v", err)',
  "\t}",
  "\treturn nil",
  "}",
];

/** The input types the input glue reads, as a planted api package declares them. */
const INPUT_DECLARATIONS = {
  createIssueInput: 'type createIssueInput struct { Title string `json:"title"` }',
  updateIssueInput: 'type updateIssueInput struct { Title string `json:"title"` }',
  claimIssueInput: 'type claimIssueInput struct { Force bool `json:"force"` }',
  actorInput: 'type actorInput struct { Actor string `json:"actor"` }',
  approvalRequestInput: 'type approvalRequestInput struct { Summary string `json:"summary"` }',
  editArtifactInput:
    'type editArtifactInput struct { Ops []model.EditOp `json:"ops"`; Precondition *model.EditPrecondition `json:"precondition"` }',
} as const;

/** A planted module whose api package declares decodeJSON and each of `names`, beside the
 *  JSON-body glue's form for a package that declares neither of its names and a Probe that reads
 *  a filing's body and two edits' through the input glue's form. */
function inputModule(...names: (keyof typeof INPUT_DECLARATIONS)[]): string {
  return plantedModule({
    "internal/dispatch/api/server.go": [
      "package api",
      "",
      `import (\n\t"encoding/json"\n\t"fmt"\n\t"net/http"\n\n\t"${DISPATCH}/model"\n)`,
      "",
      "var _ model.EditOp",
      "",
      ...DECODE_JSON,
      ...names.map((name) => INPUT_DECLARATIONS[name]),
    ],
    "internal/dispatch/api/probe.go": [
      "package api",
      "",
      'import (\n\t"bytes"\n\t"net/http"\n\t"net/http/httptest"\n)',
      "",
      ...API_PROBE_HELPERS,
      "",
      "func Probe() []any {",
      '\tknown, untyped, err := skillScenariosReadInput("POST /api/v1/issues", request(`{"title":"t","other":1}`))',
      '\tops, precondition, editUntyped, editErr := skillScenariosEditInput(request(`{"ops":[{"op":"insert"}],"precondition":{"document":"d"}}`))',
      '\t_, _, _, mistyped := skillScenariosEditInput(request(`{"ops":"insert"}`))',
      '\tother, _, _ := skillScenariosReadInput("GET /api/v1", request(`{}`))',
      "\treturn []any{known, untyped, text(err), ops, precondition, editUntyped, text(editErr), text(mistyped), other}",
      "}",
    ],
  });
}

// Catches: an input glue's form chosen by anything but what the module's api package declares of
// the write routes' input types, so a commit that names none of them, whose handlers read
// those bodies into types of their own, gets the form that names createIssueInput, which it does
// not declare (the control: that form placed by hand in such a module fails, naming the type), or
// a commit that declares them the form that leaves out their refusals; the declaring form reading
// a body otherwise than into its route's own type, or saying it read one without it; the other
// refusing a member no type of its own declares, failing to read an edit's ops and precondition,
// answering a member those types cannot hold as anything but decodeJSON's refusal, or saying it
// read a body with its route's type; either reading a route it does not read; or a module that
// declares some of the types and not the others given a form anyway rather than refused naming
// what it declares. The modules are planted, as glueForm's rows plant theirs.
test("the input glue's form is the one the api package's input types choose, builds there and reads bodies with or without them, and a mix is a rig error", () => {
  const commit = "e".repeat(40);
  const { declared, undeclared } = INPUT_GLUE.forms;
  const names = Object.keys(INPUT_DECLARATIONS) as (keyof typeof INPUT_DECLARATIONS)[];
  const typed = inputModule(...names);
  const untyped = inputModule();
  expect([typed, untyped].map((module) => inputGlue(module, commit))).toEqual([
    declared.source,
    undeclared.source,
  ]);
  const some = inputModule("createIssueInput", "editArtifactInput");
  expect(() => inputGlue(some, commit)).toThrow(
    `dispatch-blocks.go does not build against ${some} at ${commit}: no one form of its input glue matches what ${path.join(some, "internal", "dispatch", "api")} declares of ${names.join(", ")}: ${INPUT_DECLARATIONS.createIssueInput}; ${INPUT_DECLARATIONS.editArtifactInput}`
  );
  const probe = (module: string, source: string) =>
    runProbe(
      probedModule(
        module,
        [
          [INPUT_GLUE.placed, source],
          [JSON_BODY_GLUE.placed, JSON_BODY_GLUE.forms.undeclared.source],
        ],
        "api"
      )
    );
  const mistyped = expect.stringMatching(/^refused: json: cannot unmarshal string into Go /);
  const ops = [{ op: "insert" }];
  for (const module of [typed, untyped]) {
    const called = probe(module, inputGlue(module, commit));
    expect(called.exitCode, called.stderr).toBe(0);
    const answered = JSON.parse(called.stdout) as unknown[];
    if (module === typed) {
      expect(answered).toEqual([
        true,
        false,
        'refused: json: unknown field "other"',
        ops,
        { document: "d" },
        false,
        "",
        mistyped,
        false,
      ]);
    } else {
      expect(answered).toEqual([true, true, "", ops, { document: "d" }, true, "", mistyped, false]);
    }
  }
  const mismatched = probe(inputModule(), declared.source);
  expect(mismatched.exitCode).not.toBe(0);
  expect(mismatched.stderr).toContain("undefined: createIssueInput");
});

/** The api package's functions the JSON-body glue reads, as a commit declares each: decodeJSONBody
 *  answering the body it read, and replaceFieldsRefusal naming what it was given. */
const JSON_BODY_DECLARATIONS = {
  decodeJSONBody: [
    "func decodeJSONBody(r *http.Request, value any) ([]byte, error) {",
    "\tbody, _ := io.ReadAll(r.Body)",
    "\treturn body, json.Unmarshal(body, value)",
    "}",
  ],
  replaceFieldsRefusal: [
    'func replaceFieldsRefusal(ops []model.EditOp, body []byte) error { return fmt.Errorf("replace fields of %d ops in %s", len(ops), body) }',
  ],
} as const;

/** A planted module whose api package declares decodeJSON and each of `names`, beside a Probe that
 *  reads an edit's body and holds a replace to the members it names through the JSON-body glue's
 *  form. */
function jsonBodyModule(...names: (keyof typeof JSON_BODY_DECLARATIONS)[]): string {
  return plantedModule({
    "internal/dispatch/api/server.go": [
      "package api",
      "",
      `import (\n\t"encoding/json"\n\t"fmt"\n\t"io"\n\t"net/http"\n\n\t"${DISPATCH}/model"\n)`,
      "",
      "var (",
      "\t_ = io.ReadAll",
      "\t_ model.EditOp",
      ")",
      "",
      ...DECODE_JSON,
      ...names.flatMap((name) => JSON_BODY_DECLARATIONS[name]),
    ],
    "internal/dispatch/api/probe.go": [
      "package api",
      "",
      `import (\n\t"bytes"\n\t"net/http"\n\t"net/http/httptest"\n\n\t"${DISPATCH}/model"\n)`,
      "",
      ...API_PROBE_HELPERS,
      "",
      "func Probe() []any {",
      "\tvar value map[string]any",
      '\tread, err := skillScenariosDecodeEditBody(request(`{"ops":[]}`), &value)',
      '\trefused := skillScenariosReplaceFields([]model.EditOp{{Op: "replace"}}, read)',
      "\treturn []any{string(read), text(err), len(value), text(refused)}",
      "}",
    ],
  });
}

// Both selected forms build; a mixed set is refused and the declaring form cannot build without
// its functions. The undeclared form reads the JSON value but keeps no bytes and refuses no replace.
test("the JSON-body glue selects buildable forms and refuses a mix", () => {
  const commit = "f".repeat(40);
  const { declared, undeclared } = JSON_BODY_GLUE.forms;
  const both = jsonBodyModule("decodeJSONBody", "replaceFieldsRefusal");
  const none = jsonBodyModule();
  expect([both, none].map((module) => jsonBodyGlue(module, commit))).toEqual([
    declared.source,
    undeclared.source,
  ]);
  const reader = jsonBodyModule("decodeJSONBody");
  expect(() => jsonBodyGlue(reader, commit)).toThrow(
    `dispatch-blocks.go does not build against ${reader} at ${commit}: no one form of its JSON-body glue matches what ${path.join(reader, "internal", "dispatch", "api")} declares of decodeJSONBody, replaceFieldsRefusal: ${JSON_BODY_DECLARATIONS.decodeJSONBody[0]}`
  );
  const probe = (module: string, source: string) =>
    runProbe(probedModule(module, [[JSON_BODY_GLUE.placed, source]], "api"));
  for (const module of [both, none]) {
    const called = probe(module, jsonBodyGlue(module, commit));
    expect(called.exitCode, called.stderr).toBe(0);
    if (module === none) expect(JSON.parse(called.stdout)).toEqual(["", "", 1, ""]);
    else expect(JSON.parse(called.stdout)[3]).toStartWith("replace fields of ");
  }
  const mismatched = probe(jsonBodyModule(), declared.source);
  expect(mismatched.exitCode).not.toBe(0);
  expect(mismatched.stderr).toContain("undefined: decodeJSONBody");
});

/** The api package's refusals the blank-upload glue reads, as a commit declares each, each naming
 *  what it was given. */
const BLANK_UPLOAD_DECLARATIONS = {
  createRoleNameRefusal:
    'func createRoleNameRefusal(name, slug, role string) error { return errors.New("createRoleNameRefusal " + name + " " + slug + " " + role) }',
  blankWriteToADocumentThatExists:
    'func blankWriteToADocumentThatExists(name string, artifact model.Artifact) error { return errors.New("blankWriteToADocumentThatExists " + name + " " + artifact.Slug) }',
} as const;

/** A planted module whose api package declares each of `names`, beside a Probe that asks both of
 *  the blank-upload glue's form's refusals. */
function blankUploadModule(...names: (keyof typeof BLANK_UPLOAD_DECLARATIONS)[]): string {
  return plantedModule({
    "internal/dispatch/api/artifacts.go": [
      "package api",
      "",
      `import (\n\t"errors"\n\n\t"${DISPATCH}/model"\n)`,
      "",
      "var (",
      "\t_ = errors.New",
      "\t_ model.Artifact",
      ")",
      "",
      ...names.map((name) => BLANK_UPLOAD_DECLARATIONS[name]),
    ],
    "internal/dispatch/api/probe.go": [
      "package api",
      "",
      `import "${DISPATCH}/model"`,
      "",
      ...ERROR_TEXT_HELPER,
      "",
      "func Probe() []string {",
      "\treturn []string{",
      '\t\ttext(SkillScenariosCreateRoleName("Plan.md", "plan-md", "plan")),',
      '\t\ttext(SkillScenariosBlankWrite("plan.md", model.Artifact{Slug: "plan-md"})),',
      "\t}",
      "}",
    ],
  });
}

// Both selected forms build; a mixed set is refused and the declaring form cannot build without
// its functions. The undeclared form makes neither refusal.
test("the blank-upload glue selects buildable forms and refuses a mix", () => {
  const commit = "9".repeat(40);
  const { declared, undeclared } = BLANK_UPLOAD_GLUE.forms;
  const both = blankUploadModule("createRoleNameRefusal", "blankWriteToADocumentThatExists");
  const none = blankUploadModule();
  expect([both, none].map((module) => blankUploadGlue(module, commit))).toEqual([
    declared.source,
    undeclared.source,
  ]);
  const one = blankUploadModule("blankWriteToADocumentThatExists");
  expect(() => blankUploadGlue(one, commit)).toThrow(
    `dispatch-blocks.go does not build against ${one} at ${commit}: no one form of its blank-upload glue matches what ${path.join(one, "internal", "dispatch", "api")} declares of createRoleNameRefusal, blankWriteToADocumentThatExists: ${BLANK_UPLOAD_DECLARATIONS.blankWriteToADocumentThatExists}`
  );
  const probe = (module: string, source: string) =>
    runProbe(probedModule(module, [[BLANK_UPLOAD_GLUE.placed, source]], "api"));
  for (const module of [both, none]) {
    const called = probe(module, blankUploadGlue(module, commit));
    expect(called.exitCode, called.stderr).toBe(0);
    if (module === none) expect(JSON.parse(called.stdout)).toEqual(["", ""]);
    else {
      const answered = JSON.parse(called.stdout) as string[];
      expect(answered[0]).toStartWith("createRoleNameRefusal ");
      expect(answered[1]).toStartWith("blankWriteToADocumentThatExists ");
    }
  }
  const mismatched = probe(blankUploadModule(), declared.source);
  expect(mismatched.exitCode).not.toBe(0);
  expect(mismatched.stderr).toContain("undefined: createRoleNameRefusal");
});

/** A declaration of documentTextRefusal with Dispatch's generic signature, and one with a
 *  different signature that no document-text glue form supports. Each names its arguments. */
const DOCUMENT_TEXT_DECLARATIONS = {
  declared:
    'func documentTextRefusal[T string | []byte](content T, file bool) error { return fmt.Errorf("documentTextRefusal %x %t", content, file) }',
  other:
    'func documentTextRefusal(content []byte, file bool) error { return fmt.Errorf("documentTextRefusal %x %t", content, file) }',
} as const;

/** A planted module with `declaration`, or none, beside a probe of text at and past its own bound,
 *  unstorable bytes and storable Unicode, each read as JSON and multipart. */
function documentTextModule(declaration?: keyof typeof DOCUMENT_TEXT_DECLARATIONS): string {
  return plantedModule({
    "internal/dispatch/api/artifacts.go": [
      "package api",
      ...(declaration === undefined ? [] : ["", 'import "fmt"']),
      "",
      "const maxDocumentMarkdownBytes = 5",
      ...(declaration === undefined ? [] : ["", DOCUMENT_TEXT_DECLARATIONS[declaration]]),
    ],
    "internal/dispatch/text/text.go": [
      "package text",
      "",
      'import "unicode/utf8"',
      "",
      "func StorableBytes(content []byte) bool { return utf8.Valid(content) }",
    ],
    "internal/dispatch/api/probe.go": [
      "package api",
      "",
      "func Probe() []any {",
      "\tanswers := []any{}",
      '\tfor _, content := range [][]byte{[]byte("small"), []byte("longer"), {0xff}, []byte("ü")} {',
      "\t\tfor _, multipart := range []bool{false, true} {",
      "\t\t\tinHandler, refusal := skillScenariosDocumentText(content, multipart)",
      "\t\t\tvar refused string",
      "\t\t\tif refusal != nil {",
      "\t\t\t\trefused = refusal.Error()",
      "\t\t\t}",
      "\t\t\tanswers = append(answers, []any{inHandler, refused})",
      "\t\t}",
      "\t}",
      "\treturn answers",
      "}",
    ],
  });
}

// Both selected forms build and an unsupported signature is refused. The undeclared form detects
// both handler refusal conditions but accepts storable text at or below the commit's bound.
// Without a glue form the same probe must fail to build, naming its call of the form.
test("the document-text glue selects buildable forms, detects handler refusal conditions, and refuses another signature", () => {
  const commit = "8".repeat(40);
  const { declared, undeclared } = DOCUMENT_TEXT_GLUE.forms;
  const declaring = documentTextModule("declared");
  const none = documentTextModule();
  expect([declaring, none].map((module) => documentTextGlue(module, commit))).toEqual([
    declared.source,
    undeclared.source,
  ]);
  const other = documentTextModule("other");
  expect(() => documentTextGlue(other, commit)).toThrow(
    `dispatch-blocks.go does not build against ${other} at ${commit}: no one form of its document-text glue matches what ${path.join(other, "internal", "dispatch", "api")} declares of documentTextRefusal: ${DOCUMENT_TEXT_DECLARATIONS.other}`
  );
  const probe = (module: string, source: string) =>
    runProbe(probedModule(module, [[DOCUMENT_TEXT_GLUE.placed, source]], "api"));
  const declaredProbe = probe(declaring, documentTextGlue(declaring, commit));
  expect(declaredProbe.exitCode, declaredProbe.stderr).toBe(0);
  expect(
    (JSON.parse(declaredProbe.stdout) as [boolean, string][]).map(([inHandler]) => inHandler)
  ).toEqual(Array(8).fill(false));
  const noneProbe = probe(none, documentTextGlue(none, commit));
  expect(noneProbe.exitCode, noneProbe.stderr).toBe(0);
  expect(JSON.parse(noneProbe.stdout)).toEqual([
    [false, ""],
    [false, ""],
    [true, ""],
    [true, ""],
    [true, ""],
    [true, ""],
    [false, ""],
    [false, ""],
  ]);
  const missing = runProbe(probedModule(documentTextModule(), [], "api"));
  expect(missing.exitCode).not.toBe(0);
  expect(missing.stderr).toContain("undefined: skillScenariosDocumentText");
});

/** The pmdoc package's declarations the block-id glue reads, as a commit declares each, beside
 *  held, a node that holds the block id "parsed": Attrs as a map of any value to a string key;
 *  Attrs as a struct, with the methods that read and replace its block id, each naming itself in
 *  what it reads or writes; and Attrs as a map of another value, which no form reads. */
const BLOCK_ID_DECLARATIONS = {
  map: [
    "type Attrs map[string]any",
    "",
    'func held() *Node { return &Node{Attrs: Attrs{BlockIDAttr: "parsed"}} }',
  ],
  struct: [
    "type Attrs struct {",
    "\tBlockID string",
    "}",
    "",
    'func (n *Node) ID() string { return "ID " + n.Attrs.BlockID }',
    'func (n *Node) SetID(id string) { n.Attrs.BlockID = "SetID " + id }',
    "",
    'func held() *Node { return &Node{Attrs: Attrs{BlockID: "parsed"}} }',
  ],
  other: ["type Attrs map[string]string"],
} as const;

/** A planted module whose pmdoc package declares a Node that holds Attrs, BlockIDAttr and the
 *  declarations `form` names (BLOCK_ID_DECLARATIONS), beside a Probe that reads held's block id
 *  through the block-id glue's form, gives it another and reads it again. */
function blockIdModule(form: keyof typeof BLOCK_ID_DECLARATIONS): string {
  return plantedModule({
    "internal/dispatch/pmdoc/pmdoc.go": [
      "package pmdoc",
      "",
      "type Node struct {",
      "\tType  string",
      "\tAttrs Attrs",
      "}",
      "",
      'const BlockIDAttr = "blockId"',
    ],
    "internal/dispatch/pmdoc/attrs.go": ["package pmdoc", "", ...BLOCK_ID_DECLARATIONS[form]],
    "internal/dispatch/pmdoc/probe.go": [
      "package pmdoc",
      "",
      "func Probe() []string {",
      "\tnode := held()",
      "\tread := SkillScenariosBlockID(node)",
      '\tSkillScenariosSetBlockID(node, "named")',
      "\treturn []string{read, SkillScenariosBlockID(node)}",
      "}",
    ],
  });
}

// Both forms read and replace block ids through their chosen key or methods. Another Attrs
// declaration is refused, and the struct form cannot build without its methods.
test("the block-id glue selects buildable forms and refuses another declaration", () => {
  const commit = "7".repeat(40);
  const { map, struct } = BLOCK_ID_GLUE.forms;
  expect(blockIdGlue(ENVOY_MODULE, commit)).toBe(struct.source);
  const mapped = blockIdModule("map");
  const structured = blockIdModule("struct");
  expect([mapped, structured].map((module) => blockIdGlue(module, commit))).toEqual([
    map.source,
    struct.source,
  ]);
  const other = blockIdModule("other");
  expect(() => blockIdGlue(other, commit)).toThrow(
    `dispatch-blocks.go does not build against ${other} at ${commit}: no one form of its block-id glue matches what ${path.join(other, "internal", "dispatch", "pmdoc")} declares of Attrs, Node.ID, Node.SetID: ${BLOCK_ID_DECLARATIONS.other[0]}`
  );
  const probe = (module: string, source: string) =>
    runProbe(probedModule(module, [[BLOCK_ID_GLUE.placed, source]], "pmdoc"));
  for (const [module, answered] of [
    [mapped, ["parsed", "named"]],
    [structured, ["ID parsed", "ID SetID named"]],
  ] as const) {
    const called = probe(module, blockIdGlue(module, commit));
    expect(called.exitCode, called.stderr).toBe(0);
    expect(JSON.parse(called.stdout)).toEqual(answered);
  }
  const mismatched = probe(blockIdModule("map"), struct.source);
  expect(mismatched.exitCode).not.toBe(0);
  expect(mismatched.stderr).toContain("node.ID undefined");
});

/** The import path of the CRDT library Dispatch writes its documents with, whose types the
 *  fork-copy glue's forms name. */
const CRDT = "github.com/reearth/ygo/crdt";

/** The pmdoc package's declarations the fork-copy glue reads, beside the Update every package
 *  declares, as a commit declares each, each naming itself and the trees it is given in its error:
 *  none; UpdateHolding as Dispatch declares it; and UpdateHolding of another signature, which no
 *  form calls. */
const FORK_COPY_DECLARATIONS = {
  undeclared: [],
  declared: [
    'func UpdateHolding(txn *crdt.Transaction, frag *crdt.YXmlFragment, want, held *Node) error { return errors.New("UpdateHolding " + want.Type + " " + held.Type) }',
  ],
  other: [
    'func UpdateHolding(txn *crdt.Transaction, frag *crdt.YXmlFragment, want *Node) error { return errors.New("UpdateHolding " + want.Type) }',
  ],
} as const;

/** A planted module whose pmdoc package declares Update and the declarations `form` names
 *  (FORK_COPY_DECLARATIONS), beside a stand-in of the CRDT library that its go.mod puts in the
 *  library's place, so its probe builds with no download, and a Probe that copies the tree "live"
 *  through the fork-copy glue's form. */
function forkCopyModule(form: keyof typeof FORK_COPY_DECLARATIONS): string {
  return plantedModule({
    "go.mod": [
      ...GO_MOD,
      "",
      "require github.com/reearth/ygo v0.0.0",
      "",
      "replace github.com/reearth/ygo => ./ygo",
    ],
    "ygo/go.mod": ["module github.com/reearth/ygo", "", GO_MOD[2]],
    "ygo/crdt/crdt.go": [
      "package crdt",
      "",
      "type Transaction struct{}",
      "type YXmlFragment struct{}",
    ],
    "internal/dispatch/pmdoc/update.go": [
      "package pmdoc",
      "",
      `import (\n\t"errors"\n\n\t"${CRDT}"\n)`,
      "",
      'func Update(txn *crdt.Transaction, frag *crdt.YXmlFragment, want *Node) error { return errors.New("Update " + want.Type) }',
      ...FORK_COPY_DECLARATIONS[form],
    ],
    "internal/dispatch/pmdoc/probe.go": [
      "package pmdoc",
      "",
      `import "${CRDT}"`,
      "",
      "func Probe() string {",
      '\treturn text(SkillScenariosForkCopy(&crdt.Transaction{}, &crdt.YXmlFragment{}, &Node{Type: "live"}))',
      "}",
      "",
      ...ERROR_TEXT_HELPER,
    ],
  });
}

// Both forms copy the held tree with the write their package declares: the declaring form with
// UpdateHolding, judged against that tree itself, the other with Update. Another signature of
// UpdateHolding is refused, and the declaring form cannot build without UpdateHolding.
test("the fork-copy glue selects buildable forms and refuses another signature", () => {
  const commit = "5".repeat(40);
  const { declared, undeclared } = FORK_COPY_GLUE.forms;
  expect(forkCopyGlue(ENVOY_MODULE, commit)).toBe(declared.source);
  const holding = forkCopyModule("declared");
  const updating = forkCopyModule("undeclared");
  expect([holding, updating].map((module) => forkCopyGlue(module, commit))).toEqual([
    declared.source,
    undeclared.source,
  ]);
  const other = forkCopyModule("other");
  expect(() => forkCopyGlue(other, commit)).toThrow(
    `dispatch-blocks.go does not build against ${other} at ${commit}: no one form of its fork-copy glue matches what ${path.join(other, "internal", "dispatch", "pmdoc")} declares of UpdateHolding: ${FORK_COPY_DECLARATIONS.other[0]}`
  );
  const probe = (module: string, source: string) =>
    runProbe(probedModule(module, [[FORK_COPY_GLUE.placed, source]], "pmdoc"));
  for (const [module, answered] of [
    [holding, "UpdateHolding live live"],
    [updating, "Update live"],
  ] as const) {
    const called = probe(module, forkCopyGlue(module, commit));
    expect(called.exitCode, called.stderr).toBe(0);
    expect(JSON.parse(called.stdout)).toBe(answered);
  }
  const mismatched = probe(forkCopyModule("undeclared"), declared.source);
  expect(mismatched.exitCode).not.toBe(0);
  expect(mismatched.stderr).toContain("undefined: UpdateHolding");
});

// Catches: the anchor's fork judging its copy of the held tree against the empty fork, which
// refuses an element the held document stores and this build cannot write, here the task's issue,
// so the anchor answers that refusal where Dispatch marks the quote. Negative control: the
// fork-copy glue's declaring form (dispatch-blocks-pmdoc-with-update-holding.go) calling
// Update(txn, fragment, live) in place of UpdateHolding(txn, fragment, live, live) fails this row at
// its last assertion, which then reads the anchor's refusal.
test("a quote in a plan task that holds a stored size is anchored, not refused", () => {
  const parser = built.under(caseBlockSchema(JSON.parse(built.embeddedSchema())).staged);
  const plan = (attributes: string) =>
    `:::plan_task{#task${attributes}}\nRead the issue's open asks.\n:::\n`;
  // Until the raise that creates a size, this build writes one as a version-16 build does, its
  // count followed by `m`, so a new document may hold one; it reads a task's issue and writes
  // none, so a document holds one only as a later build stored it, which the held text keeps.
  const held = ' size="90m" issue="dispatch://ACME-2"';
  expect(isRefusal(parser.seed(plan("")))).toBe(false);
  expect(isRefusal(parser.seed(plan(' size="90m"')))).toBe(false);
  expect(isRefusal(parser.seed(plan(' issue="dispatch://ACME-2"')))).toBe(true);
  const document = parser.blocks(plan(held));
  if (isRefusal(document)) throw new Error(document.body.error);
  expect(document.markdown).toContain(`{#task${held}}`);
  const [task, body] = document.blocks;
  expect([task?.type, body?.type]).toEqual(["plan_task", "paragraph"]);
  expect(task?.attributes).toContainEqual({ name: "size", value: 90, kind: "minutes" });
  expect(task?.attributes).toContainEqual({
    name: "issue",
    value: "dispatch://ACME-2",
    kind: "issue",
  });
  // Dispatch's anchor names the innermost block that holds the quote (readAnchored,
  // pmdoc.BlockIDForRange): the paragraph of the task's text.
  expect(
    parser.anchor(document, "open asks", undefined, "cmt-size", {
      kind: "session",
      id: "ses-owner",
    })
  ).toEqual({ quote: "open asks", block_id: body?.id });
});

/** The docs package's declarations the coverage glue reads, as a commit declares each: an
 *  EditOutcome and a requirePreconditionCoverage that answers its refusal alone; an EditOutcome
 *  that holds UnguardedBlocks and a requirePreconditionCoverage that answers them beside its
 *  refusal; each refuses the guard "refused" naming the op it was given, and the second answers,
 *  for any other guard, that op as an unguarded block whose token names the guard; and a
 *  requirePreconditionCoverage of another signature, which no form calls. */
const COVERAGE_DECLARATIONS = {
  refusalOnly: [
    "type EditOutcome struct {",
    "\tApplied int",
    "}",
    "",
    "func requirePreconditionCoverage(tree *batchTree, ops []model.EditOp, precondition model.EditPrecondition, before string) error {",
    '\tif precondition.Document == "refused" {',
    '\t\treturn errors.New("requirePreconditionCoverage refused " + ops[0].Op)',
    "\t}",
    "\treturn nil",
    "}",
  ],
  unguarded: [
    "type EditOutcome struct {",
    "\tApplied         int",
    "\tUnguardedBlocks []model.EditBlockPrecondition",
    "}",
    "",
    "func requirePreconditionCoverage(tree *batchTree, ops []model.EditOp, precondition model.EditPrecondition, before string) (unguarded []model.EditBlockPrecondition, err error) {",
    '\tif precondition.Document == "refused" {',
    '\t\treturn nil, errors.New("requirePreconditionCoverage refused " + ops[0].Op)',
    "\t}",
    '\treturn []model.EditBlockPrecondition{{ID: ops[0].Op, Token: "read " + precondition.Document}}, nil',
    "}",
  ],
  nodeTree: [
    "type EditOutcome struct {",
    "\tApplied int",
    "}",
    "",
    "func requirePreconditionCoverage(tree *pmdoc.Node, ops []model.EditOp, precondition model.EditPrecondition) error { return nil }",
  ],
  other: [
    "func requirePreconditionCoverage(tree *batchTree, ops []model.EditOp, precondition model.EditPrecondition) error { return nil }",
    "",
    "type EditOutcome struct {",
    "\tApplied int",
    "}",
  ],
} as const;

/** A planted module whose model package declares EditBlockPrecondition and whose docs package
 *  declares batchTree and the declarations `form` names (COVERAGE_DECLARATIONS), beside a Probe
 *  that holds the guards "refused" and "taken" of one op through the coverage glue's form and
 *  puts what each answers on an outcome. */
function coverageModule(form: keyof typeof COVERAGE_DECLARATIONS): string {
  return plantedModule({
    "internal/dispatch/model/edits.go": [
      "package model",
      "",
      "type EditBlockPrecondition struct {",
      "\tID    string",
      "\tToken string",
      "}",
    ],
    "internal/dispatch/docs/edits.go": [
      "package docs",
      "",
      `import (\n\t"errors"\n\n\t"${DISPATCH}/model"\n)`,
      "",
      "var _ = errors.New",
      "",
      "type batchTree struct{}",
      "type SkillScenariosTokens struct {",
      "\tDocument string",
      "\tBlocks map[string]string",
      "}",
      "type ErrPreconditionFailed struct { Unguarded []model.EditBlockPrecondition }",
      'func (*ErrPreconditionFailed) Error() string { return "precondition failed" }',
      "",
      ...COVERAGE_DECLARATIONS[form],
    ],
    "internal/dispatch/docs/probe.go": [
      "package docs",
      "",
      `import "${DISPATCH}/model"`,
      "",
      "func Probe() []any {",
      "\tanswers := []any{}",
      '\tfor _, guard := range []string{"refused", "taken"} {',
      '\t\tunguarded, err := skillScenariosCoverage(&batchTree{}, []model.EditOp{{Op: "replace"}}, model.EditPrecondition{Document: guard}, SkillScenariosTokens{})',
      "\t\tanswers = append(answers, text(err), skillScenariosUnguarded(EditOutcome{Applied: 1}, unguarded))",
      "\t}",
      "\treturn answers",
      "}",
      "",
      ...ERROR_TEXT_HELPER,
    ],
  });
}

// The unguarded form puts returned blocks on the outcome, using the replay's tokens; the
// refusal-only form leaves out that member. Unsupported signatures and missing members fail.
test("the coverage glue selects buildable forms and refuses another signature", () => {
  const commit = "6".repeat(40);
  const { unguarded, refusalOnly } = COVERAGE_GLUE.forms;
  expect(coverageGlue(ENVOY_MODULE, commit)).toBe(unguarded.source);
  const answering = coverageModule("unguarded");
  const refusing = coverageModule("refusalOnly");
  expect([answering, refusing].map((module) => coverageGlue(module, commit))).toEqual([
    unguarded.source,
    refusalOnly.source,
  ]);
  const other = coverageModule("other");
  expect(() => coverageGlue(other, commit)).toThrow(
    `dispatch-blocks.go does not build against ${other} at ${commit}: no one form of its coverage glue matches what ${path.join(other, "internal", "dispatch", "docs")} declares of requirePreconditionCoverage, EditOutcome.UnguardedBlocks: ${COVERAGE_DECLARATIONS.other[0]}`
  );
  const probe = (module: string, source: string) =>
    runProbe(probedModule(module, [[COVERAGE_GLUE.placed, source]], "docs"));
  for (const [module, answered] of [
    [
      answering,
      [
        "requirePreconditionCoverage refused replace",
        { Applied: 1, UnguardedBlocks: null },
        "",
        { Applied: 1, UnguardedBlocks: [{ ID: "replace", Token: "" }] },
      ],
    ],
    [refusing, ["requirePreconditionCoverage refused replace", { Applied: 1 }, "", { Applied: 1 }]],
  ] as const) {
    const called = probe(module, coverageGlue(module, commit));
    expect(called.exitCode, called.stderr).toBe(0);
    expect(JSON.parse(called.stdout)).toEqual(answered);
  }
  const mismatched = probe(coverageModule("refusalOnly"), unguarded.source);
  expect(mismatched.exitCode).not.toBe(0);
  expect(mismatched.stderr).toContain("outcome.UnguardedBlocks undefined");
});

// The old node-tree signature chooses its own call, not the batch-tree fallback. This checks
// selection alone: the full parser still reaches Go's compiler on commits without batchTree.
test("node-tree coverage is selected only for its exact declaration without an unguarded outcome", () => {
  const commit = "7".repeat(40);
  const module = coverageModule("nodeTree");
  expect(coverageGlue(module, commit)).toBe(COVERAGE_GLUE.forms.nodeTree.source);
  const edits = path.join(module, "internal/dispatch/docs/edits.go");
  writeFileSync(
    edits,
    readFileSync(edits, "utf8").replace(
      "type EditOutcome struct {",
      "type EditOutcome struct {\n\tUnguardedBlocks []model.EditBlockPrecondition"
    )
  );
  expect(() => coverageGlue(module, commit)).toThrow(/no one form of its coverage glue matches/);
});
