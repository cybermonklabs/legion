import { expect, test } from "bun:test";
import {
  chmodSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  statSync,
  writeFileSync,
} from "node:fs";
import os from "node:os";
import path from "node:path";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { spawnWithin, spawnWithinAsync } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { z } from "zod";
import {
  buildDispatchBlocks,
  DispatchBlocks,
  ENVOY_MODULE,
  keptDispatchBlocks,
  openDispatchBlocks,
} from "./dispatch-blocks";
import { BUILD_ENVIRONMENT } from "./dispatch-blocks-environment";
import {
  docsGlueForm,
  glueForm,
  parserDeclarations,
  ROLE_NAME_GLUE_SOURCES,
  roleNameGlue,
  VERSION_BLOCKS_GLUE_SOURCES,
  versionBlocksGlue,
} from "./dispatch-blocks-glue";
import { repositoryParser } from "./dispatch-fixtures";
import { SCRIPT_RUN } from "./test-limit";

const fresh = temporaryDirectories("skill-scenarios-dispatch-blocks");

/** The tests' parser, built from this repository's envoy module, or opened where a build is kept
 *  or where SKILL_SCENARIOS_DISPATCH_BLOCKS names one (repositoryParser). */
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
// declares writeHandlerError with the request and the four names DOCS_NAMES lists.
test("a module the program does not build against is a rig error naming the build's error", () => {
  const module = apiModule(WITH_REQUEST);
  const docs = path.join(module, "internal/dispatch/docs");
  mkdirSync(docs, { recursive: true });
  writeFileSync(
    path.join(docs, "ask.go"),
    "package docs\nfunc servedAskTree(tree *pmdoc.Node, kept bool) (*pmdoc.Node, bool) { return tree, false }\nfunc keptAskState(ask model.Ask, copied string) func(*pmdoc.Node) bool { return nil }\n"
  );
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
// it as every served commit does.
test("the version-blocks glue's form is the one the docs package's VersionBlocks chooses, and another declaration is a rig error", () => {
  const commit = "e".repeat(40);
  const { declared, undeclared } = VERSION_BLOCKS_GLUE_SOURCES;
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
// is a process of its own, whose build stands in for go's: it notes itself, waits, then writes a
// program that prints the commit, the glues' forms and the declarations, as `dispatch-blocks
// built` does.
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
  const calls = await Promise.all([call(), call()]);
  expect(calls.map(({ exitCode }) => exitCode)).toEqual([0, 0]);
  const opened = calls.map(({ stderr }) => JSON.parse(stderr.trim().split("\n").at(-1) ?? ""));
  expect(opened[0]).toEqual(opened[1]);
  expect(opened[0]?.[1]).toBe(commit);
  expect(readFileSync(builds, "utf8")).toBe("built\n");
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
// which declares the role refusal, writer check and conversion, but no file-precondition refusal.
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
    });
  }
  expect(built.declares).toEqual({
    fileUnderRoleNameRefusal: true,
    specWriter: true,
    roleFileConversion: true,
    filePreconditionRefusal: false,
    fileVersionTokens: true,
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
  write("go.mod", ["module github.com/sjawhar/envoy", "", "go 1.27.3"]);
  write("internal/dispatch/model/model.go", [
    "package model",
    "",
    "type Artifact struct {",
    '\tIssueKey *string `json:"issue_key"`',
    '\tSlug     string  `json:"slug"`',
    '\tRole     string  `json:"role"`',
    "}",
  ]);
  const dispatch = "github.com/sjawhar/envoy/internal/dispatch";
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
      `import (\n\t"encoding/json"\n\t"errors"\n\n\t"${dispatch}/model"\n)`,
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
    `import (\n\t"encoding/json"\n\t"os"\n\n\t"${dispatch}/api"\n\t"${dispatch}/model"\n)`,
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

// Catches: a role-name glue's form chosen by anything but the module's declaration of
// fileUnderRoleNameRefusal (roleNameGlue), so a module that declares none gets the form that calls
// it, which does not build there (the control: that form placed in such a module by hand fails,
// naming the function), or a module that declares it gets the form that refuses nothing; the
// declaring form passing that function other arguments than the upload's issue (a target naming
// it alone, the one member the function reads), kind, name, the artifact the name finds and the
// minted slug; or the form for a module that declares none refusing anything. The modules are
// planted, as glueForm's rows plant theirs.
test("the role-name glue's form a module's declaration chooses builds there, and the declaring one calls Dispatch's refusal with the upload's arguments", () => {
  const called = runProbe(roleNameModule(true));
  expect(called.exitCode, called.stderr).toBe(0);
  const asked = {
    issue: "DEMO-21",
    project: "",
    session: "",
    kind: "file",
    name: "plan.md",
    minted: "plan-md",
  };
  expect(
    z
      .array(z.string())
      .parse(JSON.parse(called.stdout))
      .map((answer) => JSON.parse(answer))
  ).toEqual([
    { ...asked, found: null },
    { ...asked, found: { issue_key: "DEMO-21", slug: "plan-md", role: "plan" } },
  ]);

  const none = runProbe(roleNameModule(false));
  expect(none.exitCode, none.stderr).toBe(0);
  expect(JSON.parse(none.stdout)).toEqual([null, null]);

  const mismatched = runProbe(roleNameModule(false, ROLE_NAME_GLUE_SOURCES.declared));
  expect(mismatched.exitCode).not.toBe(0);
  expect(mismatched.stderr).toContain("undefined: fileUnderRoleNameRefusal");
});

/** A module of Dispatch's name, planted here and no served commit's, whose docs package declares,
 *  where `declares`, a VersionBlocks of Dispatch's signature that answers from what it is given,
 *  and holds the version-blocks glue's form `form`, else the one its declaration chooses
 *  (versionBlocksGlue), at the path a build places it, beside a probe that calls that form once. */
function versionBlocksProbeModule(
  declares: boolean,
  form?: (typeof VERSION_BLOCKS_GLUE_SOURCES)[keyof typeof VERSION_BLOCKS_GLUE_SOURCES]["source"]
): string {
  const module = fresh();
  const write = (file: string, lines: readonly string[]) => {
    mkdirSync(path.dirname(path.join(module, file)), { recursive: true });
    writeFileSync(path.join(module, file), `${lines.join("\n")}\n`);
  };
  const dispatch = "github.com/sjawhar/envoy/internal/dispatch";
  write("go.mod", ["module github.com/sjawhar/envoy", "", "go 1.27.3"]);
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
          `import "${dispatch}/model"`,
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
    `import (\n\t"encoding/json"\n\t"os"\n\n\t"${dispatch}/docs"\n)`,
    "",
    "func main() {",
    '\tmarkdown, blocks, read, err := docs.SkillScenariosVersionBlocks("stored")',
    "\t_ = json.NewEncoder(os.Stdout).Encode([]any{markdown, blocks, read, err})",
    "}",
  ]);
  return module;
}

// Catches: a version-blocks glue's form that does not build where its module's declaration
// chooses it (the control: the declaring form placed by hand in a module that declares none
// fails, naming the function), the declaring form answering other than VersionBlocks' own
// rendering and blocks of the text it is given or saying the route reads no blocks, or the form
// for a module that declares none reading any. The modules are planted, as glueForm's rows plant
// theirs.
test("the version-blocks glue's form a module's declaration chooses builds there, and the declaring one answers VersionBlocks' own read", () => {
  const called = runProbe(versionBlocksProbeModule(true));
  expect(called.exitCode, called.stderr).toBe(0);
  expect(JSON.parse(called.stdout)).toEqual(["rendered stored", [{ id: "stored" }], true, null]);

  const none = runProbe(versionBlocksProbeModule(false));
  expect(none.exitCode, none.stderr).toBe(0);
  expect(JSON.parse(none.stdout)).toEqual(["stored", null, false, null]);

  const mismatched = runProbe(
    versionBlocksProbeModule(false, VERSION_BLOCKS_GLUE_SOURCES.declared.source)
  );
  expect(mismatched.exitCode).not.toBe(0);
  expect(mismatched.stderr).toContain("undefined: VersionBlocks");
});
