import { expect, test } from "bun:test";
import { chmodSync, mkdirSync, readdirSync, readFileSync, statSync, writeFileSync } from "node:fs";
import path from "node:path";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { z } from "zod";
import { prebuiltProgram } from "../../test/prebuilt";
import { caseBlockSchema } from "./block-schema";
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
  ANCHOR_POSITION_GLUE,
  anchorPositionGlue,
  COVERAGE_GLUE,
  coverageGlue,
  DOCUMENT_TEXT_GLUE,
  docsGlueForm,
  documentTextGlue,
  issueReadCounts,
  LAYOUT_GLUE,
  layoutGlue,
  parserDeclarations,
  READ_BACK_GLUE,
  readBackGlue,
  UPLOAD_PRECONDITION_GLUE_SOURCES,
  uploadPreconditionGlue,
  VERSION_BLOCKS_GLUE,
  type VersionBlocksGlue,
  versionBlocksGlue,
  WRITTEN_ASK_GLUE,
  writtenAskGlue,
} from "./dispatch-blocks-glue";
import { checkoutParser, parserCheckoutKey, repositoryParser } from "./dispatch-fixtures";
import { REPOSITORY_BUILD } from "./served-checkout";
import { PARSER_BUILD, rowWithLimit, VCS_COMMAND } from "./test-limit";

const fresh = temporaryDirectories("skill-scenarios-dispatch-blocks");

/** The import path of Dispatch's packages in a planted module. */
const DISPATCH = "github.com/sjawhar/envoy/internal/dispatch";
/** The module declaration shared by the planted Dispatch modules. */
const GO_MOD = ["module github.com/sjawhar/envoy", "", "go 1.27.3"];

/** The tests' parser: the build the run names (SKILL_SCENARIOS_DISPATCH_BLOCKS, or Bazel's
 *  :repository_parsers, which //packages/pi-legion:bun_test names), else built from this
 *  repository's envoy module or opened where a build is kept (repositoryParser). */
const built = repositoryParser();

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
const WITH_ANCHOR_ENDED =
  "func (s *server) anchorBlock(ctx context.Context, anchor *model.Anchor) (model.AnchorPosition, bool) { return model.AnchorPosition{}, false }";
// Catches: a module dispatch-blocks.go does not build against answered with a parser anyway, or
// refused with an error that does not name the build's own and the forms of its glue and of its
// docs glue it built with, so a case whose commit cannot build the program would read as one
// another parser answered; or a parser, built or kept, that another commit stamped than the one it
// is opened for, or that names another glue's or docs glue's form than the one its module declares.
// The module declares what the ask-state, coverage, block-id and anchor-position glues read,
// which have no form for a package that declares none of it, so the selector chooses a form of
// each and Go runs. The control is this repository's envoy module, which the tests' parser is
// built from and which declares writeHandlerError with the request and the four names DOCS_NAMES
// lists: built by the test, it names this repository's commit; built by Bazel
// (:repository_parsers), Git's null id (REPOSITORY_BUILD), which that build is stamped with.
test(
  "a module the program does not build against is a rig error naming the build's error",
  ...rowWithLimit(() => {
    const module = apiModule(WITH_REQUEST, WITH_ANCHOR_ENDED);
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

/** VersionBlocks as each docs package before the versions accessor declares it. */
const VERSION_BLOCKS_DECLARED =
  "func VersionBlocks(stored string) (string, []model.ArtifactBlock, error)";

/** VersionBlocks as a docs package that reads a version through the versions accessor declares
 *  it. */
const VERSION_BLOCKS_STORED =
  "func VersionBlocks(stored versions.Stored) (string, []model.ArtifactBlock, error)";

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
// declares VersionBlocks: a module that declares none given a form that calls it, which does
// not build there; one that declares it given the form that reads no blocks, so a version read
// with ?blocks=true is answered without them; one that declares it over a stored version given
// the form that passes it markdown, or the reverse, which does not build there; a test file's or
// a comment's declaration taken for the package's; or a module that declares it in another way
// given a form anyway rather than refused naming what it declares. The control is this
// repository's envoy module, which declares it over a stored version.
test("the version-blocks glue's form is the one the docs package's VersionBlocks chooses, and another declaration is a rig error", () => {
  const commit = "e".repeat(40);
  const { declared, stored, undeclared } = VERSION_BLOCKS_GLUE.forms;
  expect(versionBlocksGlue(ENVOY_MODULE, commit)).toBe(stored.source);
  expect(versionBlocksGlue(versionBlocksModule(`${VERSION_BLOCKS_DECLARED} {}`), commit)).toBe(
    declared.source
  );
  expect(versionBlocksGlue(versionBlocksModule(`${VERSION_BLOCKS_STORED} {}`), commit)).toBe(
    stored.source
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
 *  where `declares` names a signature, a VersionBlocks of that signature that answers from what
 *  it is given (over a version's markdown, `markdown`, or over a version the versions accessor
 *  reads, `stored`, beside a versions package with that type), and holds the version-blocks
 *  glue's form `form`, else the one its declaration chooses (versionBlocksGlue), at the path a
 *  build places it, beside a probe that calls that form once. */
function versionBlocksProbeModule(
  declares: "markdown" | "stored" | false,
  form?: VersionBlocksGlue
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
    "type ArtifactBlock struct {",
    '\tID string `json:"id"`',
    "}",
  ]);
  write("internal/dispatch/versions/versions.go", [
    "package versions",
    "",
    "type Stored struct{ Text string }",
  ]);
  const bodies = {
    markdown: [
      `import "${DISPATCH}/model"`,
      "",
      `${VERSION_BLOCKS_DECLARED} {`,
      '\treturn "rendered " + stored, []model.ArtifactBlock{{ID: stored}}, nil',
      "}",
    ],
    stored: [
      `import (\n\t"${DISPATCH}/model"\n\t"${DISPATCH}/versions"\n)`,
      "",
      `${VERSION_BLOCKS_STORED} {`,
      '\treturn "rendered " + stored.Text, []model.ArtifactBlock{{ID: stored.Text}}, nil',
      "}",
    ],
  };
  write("internal/dispatch/docs/mutation.go", [
    "package docs",
    ...(declares ? ["", ...bodies[declares]] : []),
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

// Each selected form builds; each declaring form cannot build without VersionBlocks or against
// the other declaration, and the undeclared form reads no blocks.
test("the version-blocks glue's selected forms build, and the declaring forms require VersionBlocks as they call it", () => {
  for (const declares of ["markdown", "stored"] as const) {
    const called = runProbe(versionBlocksProbeModule(declares));
    expect(called.exitCode, called.stderr).toBe(0);
    expect(JSON.parse(called.stdout)[2]).toBe(true);
    expect(JSON.parse(called.stdout)[0]).toBe("rendered stored");
  }

  const none = runProbe(versionBlocksProbeModule(false));
  expect(none.exitCode, none.stderr).toBe(0);
  expect(JSON.parse(none.stdout)).toEqual(["stored", null, false, null]);

  const { declared, stored } = VERSION_BLOCKS_GLUE.forms;
  for (const form of [declared.source, stored.source]) {
    const mismatched = runProbe(versionBlocksProbeModule(false, form));
    expect(mismatched.exitCode).not.toBe(0);
    expect(mismatched.stderr).toContain("undefined: VersionBlocks");
  }
  const crossed = runProbe(versionBlocksProbeModule("markdown", stored.source));
  expect(crossed.exitCode).not.toBe(0);
  expect(crossed.stderr).toContain("cannot use versions.Stored");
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
 *  refuseCICheckBlocks in each of the two signatures commits declared it with. */
const LAYOUT_DECLARATIONS = {
  renderTreeWithLayout:
    'func renderTreeWithLayout(tree *pmdoc.Node) (string, []pmdoc.BlockOffset, *pmdoc.Layout, error) { return "renderTreeWithLayout " + tree.Type, nil, nil, nil }',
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
// rule; the undeclared form uses the plain render and refusal and answers no check rule.
test("the layout glue selects buildable forms and refuses a mix", () => {
  const commit = "b".repeat(40);
  const { declared, undeclared } = LAYOUT_GLUE.forms;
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
  const none = layoutModule();
  expect([withTrees, withIntroduced, none].map((module) => layoutGlue(module, commit))).toEqual([
    declared.source,
    declared.source,
    undeclared.source,
  ]);
  const mix = layoutModule("renderTreeWithLayout", "adviseRemovedPreconditionBlock");
  expect(() => layoutGlue(mix, commit)).toThrow(
    `dispatch-blocks.go does not build against ${mix} at ${commit}: no one form of its layout glue matches what ${path.join(mix, "internal", "dispatch", "docs")} declares of renderTreeWithLayout, adviseRemovedPreconditionBlock, refuseCICheckBlocks: ${LAYOUT_DECLARATIONS.renderTreeWithLayout}; ${LAYOUT_DECLARATIONS.adviseRemovedPreconditionBlock}`
  );
  const probe = (module: string, source: string) =>
    runProbe(probedModule(module, [[LAYOUT_GLUE.placed, source]], "docs"));
  for (const [module, answered] of [
    [withTrees, ["renderTreeWithLayout doc", true, "advised 1 ops: stale", true]],
    [withIntroduced, ["renderTreeWithLayout doc", true, "advised 1 ops: stale", true]],
    [none, ["renderTree doc", true, "stale", false]],
  ] as const) {
    const called = probe(module, layoutGlue(module, commit));
    expect(called.exitCode, called.stderr).toBe(0);
    expect(JSON.parse(called.stdout)).toEqual(answered);
  }
  const mismatched = probe(layoutModule(), declared.source);
  expect(mismatched.exitCode).not.toBe(0);
  expect(mismatched.stderr).toContain("undefined: renderTreeWithLayout");
});

/** The read-back glue's declarations, as a commit declares each: editBatch's readBack, answering
 *  what it reads back of the document it is given, and EditOutcome's Written. */
const READ_BACK_DECLARATIONS = {
  "editBatch.readBack":
    'func (b editBatch) readBack(written pmdoc.ValidDocument) (string, error) { return "read back " + written.Text, nil }',
  "editBatch.readBackOffsets":
    'func (b editBatch) readBack(written *pmdoc.Node, markdown string, offsets []pmdoc.BlockOffset) string { reads++; return fmt.Sprintf("read back %s / %s / %d", written.Type, markdown, len(offsets)) }',
  "EditOutcome.Written": "Written string",
} as const;

/** A planted module whose docs package declares editBatch, EditOutcome and each of `names`, beside
 *  a Probe that calls each function a form of the read-back glue defines. */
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
        ? [
            "var reads int",
            READ_BACK_DECLARATIONS["editBatch.readBackOffsets"],
            "func documentRenderingValidWithLayout(written pmdoc.ValidDocument) (string, []pmdoc.BlockOffset, *pmdoc.Layout, error) {",
            '\tif written.Text == "bad" { return "", nil, nil, errors.New("render refused") }',
            '\treturn "rendered " + written.Text, []pmdoc.BlockOffset{{}}, nil, nil',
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
test("the read-back glue selects buildable forms and refuses a mix", () => {
  const commit = "c".repeat(40);
  const { declared, rendered, undeclared } = READ_BACK_GLUE.forms;
  const both = readBackModule("editBatch.readBack", "EditOutcome.Written");
  const native = readBackModule("editBatch.readBackOffsets", "EditOutcome.Written");
  const none = readBackModule();
  expect([both, native, none].map((module) => readBackGlue(module, commit))).toEqual([
    declared.source,
    rendered.source,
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
    `dispatch-blocks.go does not build against ${methodOnly} at ${commit}: no one form of its read-back glue matches what ${docs(methodOnly)} declares of editBatch.readBack, EditOutcome.Written: ${READ_BACK_DECLARATIONS["editBatch.readBack"]}`
  );
  const memberOnly = readBackModule("EditOutcome.Written");
  expect(() => readBackGlue(memberOnly, commit)).toThrow(
    `dispatch-blocks.go does not build against ${memberOnly} at ${commit}: no one form of its read-back glue matches what ${docs(memberOnly)} declares of editBatch.readBack, EditOutcome.Written: Written string`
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
  for (const module of [both, native, none]) {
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
    else {
      const answered = JSON.parse(called.stdout);
      expect(answered[0]).toStartWith("read back ");
      expect(answered[1]).toBe(true);
    }
  }
  const mismatched = probe(readBackModule(), declared.source);
  expect(mismatched.exitCode).not.toBe(0);
  expect(mismatched.stderr).toContain("readBack");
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

/** anchorBlock as an api package each form of the anchor-position glue is for declares it, each
 *  answering the block id its anchor names under a live context and that form's answer of a read
 *  once its context has ended, and as one with a signature no form calls. */
const ANCHOR_BLOCK_DECLARATIONS = {
  error: [
    "func (s *server) anchorBlock(ctx context.Context, anchor *model.Anchor) (model.AnchorPosition, error) {",
    "\tif ctx.Err() != nil {",
    "\t\treturn model.AnchorPosition{}, ctx.Err()",
    "\t}",
    '\treturn model.AnchorPosition{Block: "error " + anchor.BlockID}, nil',
    "}",
  ],
  ended: [
    "func (s *server) anchorBlock(ctx context.Context, anchor *model.Anchor) (position model.AnchorPosition, ended bool) {",
    "\tif ctx.Err() != nil {",
    "\t\treturn model.AnchorPosition{}, true",
    "\t}",
    '\treturn model.AnchorPosition{Block: "ended " + anchor.BlockID}, false',
    "}",
  ],
  other: [
    "func (s *server) anchorBlock(ctx context.Context, anchor *model.Anchor) model.AnchorPosition {",
    '\treturn model.AnchorPosition{Block: "other " + anchor.BlockID}',
    "}",
  ],
} as const;

/** A planted module whose api package declares anchorBlock as `declaration` names, or declares
 *  none, beside a probe that asks the anchor-position glue's form for anchor "b" under a live
 *  context and under one that has ended. */
function anchorBlockModule(declaration?: keyof typeof ANCHOR_BLOCK_DECLARATIONS): string {
  const imports = `import (\n\t"context"\n\n\t"${DISPATCH}/model"\n)`;
  return plantedModule({
    "internal/dispatch/model/anchors.go": [
      "package model",
      "",
      "type Anchor struct{ BlockID string }",
      'type AnchorPosition struct{ Block string `json:"block"` }',
    ],
    "internal/dispatch/api/anchors.go": [
      "package api",
      ...(declaration === undefined ? [] : ["", imports]),
      "",
      "type server struct{}",
      ...(declaration === undefined ? [] : ["", ...ANCHOR_BLOCK_DECLARATIONS[declaration]]),
    ],
    "internal/dispatch/api/probe.go": [
      "package api",
      "",
      imports,
      "",
      "func Probe() []any {",
      "\tended, end := context.WithCancel(context.Background())",
      "\tend()",
      "\tanswers := []any{}",
      "\tfor _, ctx := range []context.Context{context.Background(), ended} {",
      '\t\tposition, err := skillScenariosAnchorBlock(ctx, &server{}, &model.Anchor{BlockID: "b"})',
      "\t\tanswers = append(answers, []any{position, text(err)})",
      "\t}",
      "\treturn answers",
      "}",
      "",
      ...ERROR_TEXT_HELPER,
    ],
  });
}

// Catches: the anchor-position glue choosing a form by anything but anchorBlock's signature, this
// checkout's declaration taking no form, the ended form answering a read whose context ended as a
// position with no error, and a package that declares anchorBlock in neither way, or in a third
// way, given a form. Negative control: the error form fails to build against the ended
// declaration, whose second result is a bool where that form returns an error.
test("the anchor-position glue selects the form anchorBlock's signature chooses, answers a read whose context ended as an error, and refuses another signature", () => {
  const commit = "9".repeat(40);
  const { error, ended } = ANCHOR_POSITION_GLUE.forms;
  expect(anchorPositionGlue(ENVOY_MODULE, commit)).toBe(ended.source);
  const erring = anchorBlockModule("error");
  const ending = anchorBlockModule("ended");
  expect([erring, ending].map((module) => anchorPositionGlue(module, commit))).toEqual([
    error.source,
    ended.source,
  ]);
  const refused = (module: string, declares: string) =>
    `dispatch-blocks.go does not build against ${module} at ${commit}: no one form of its anchor-position glue matches what ${path.join(module, "internal", "dispatch", "api")} declares of server.anchorBlock: ${declares}`;
  const other = anchorBlockModule("other");
  expect(() => anchorPositionGlue(other, commit)).toThrow(
    refused(other, ANCHOR_BLOCK_DECLARATIONS.other[0])
  );
  const none = anchorBlockModule();
  expect(() => anchorPositionGlue(none, commit)).toThrow(refused(none, "it declares none"));
  const probe = (module: string, source: string) =>
    runProbe(probedModule(module, [[ANCHOR_POSITION_GLUE.placed, source]], "api"));
  const erringProbe = probe(erring, anchorPositionGlue(erring, commit));
  expect(erringProbe.exitCode, erringProbe.stderr).toBe(0);
  expect(JSON.parse(erringProbe.stdout)).toEqual([
    [{ block: "error b" }, ""],
    [{ block: "" }, "context canceled"],
  ]);
  const endingProbe = probe(ending, anchorPositionGlue(ending, commit));
  expect(endingProbe.exitCode, endingProbe.stderr).toBe(0);
  expect(JSON.parse(endingProbe.stdout)).toEqual([
    [{ block: "ended b" }, ""],
    [{ block: "" }, "anchorBlock's read ended: context canceled"],
  ]);
  const mismatched = probe(anchorBlockModule("ended"), error.source);
  expect(mismatched.exitCode).not.toBe(0);
  expect(mismatched.stderr).toContain(
    "cannot use 2nd function result (value of type bool) as error value in return statement"
  );
});

// Catches: the anchor's fork judging its copy of the held tree against the empty fork, which
// refuses an element the held document stores and this build cannot write, here the task's issue,
// so the anchor answers that refusal where Dispatch marks the quote. This build creates both size
// and issue, so the parser installs its embedded schema as of the version below size's
// creatable_since, the build before the raise, as Dispatch installs a store's schema
// (pmdoc.Install). Negative control: the fork-copy glue's declaring form
// (dispatch-blocks-pmdoc-with-update-holding.go) calling Update(txn, fragment, live) in place of
// UpdateHolding(txn, fragment, live, live) fails this row at its last assertion, which then reads
// the anchor's refusal.
test("a quote in a plan task that holds a stored size is anchored, not refused", () => {
  const schema = JSON.parse(built.embeddedSchema());
  schema.version =
    schema.types.find((type: { name: string }) => type.name === "plan_task").attributes.size
      .creatable_since - 1;
  const parser = built.under(caseBlockSchema(schema).staged);
  const plan = (attributes: string) =>
    `:::plan_task{#task${attributes}}\nRead the issue's open asks.\n:::\n`;
  // Until the raise that creates a size, a build writes one as a version-16 build does, its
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
