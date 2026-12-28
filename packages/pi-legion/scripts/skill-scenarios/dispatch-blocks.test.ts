import { expect, test } from "bun:test";
import { chmodSync, mkdirSync, readdirSync, readFileSync, statSync, writeFileSync } from "node:fs";
import path from "node:path";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { z } from "zod";
import { buildAskOracle } from "./ask-oracle";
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
  ADMITTED_CALLER_GLUE,
  ASK_GLUE,
  admittedCallerGlue,
  askGlue,
  askGlueForm,
  DOCUMENT_TEXT_GLUE,
  documentTextGlue,
  EDITED_TREE_GLUE,
  editedTreeGlue,
  LAYOUT_GLUE,
  layoutGlue,
  PREPARED_UPLOAD_GLUE,
  parserDeclarations,
  preparedUploadGlue,
  READ_BACK_GLUE,
  readBackGlue,
  SCHEMA_ARGUMENT_GLUE,
  schemaArgumentGlue,
  UPLOAD_PRECONDITION_GLUE_SOURCES,
  uploadPreconditionGlue,
  VERSION_BLOCKS_GLUE,
  type VersionBlocksGlue,
  versionBlocksGlue,
  WRITTEN_ASK_GLUE,
  writtenAskGlue,
} from "./dispatch-blocks-glue";
import { parserCheckoutKey, repositoryParser } from "./dispatch-fixtures";
import { PARSER_BUILD, rowWithLimit, VCS_COMMAND } from "./test-limit";

const fresh = temporaryDirectories("skill-scenarios-dispatch-blocks");

const DISPATCH = "github.com/sjawhar/envoy/internal/dispatch";
const GO_MOD = ["module github.com/sjawhar/envoy", "", "go 1.27.3"];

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
  }, PARSER_BUILD)
);

function fakeBuild(builds: string[], commit: string) {
  return (binary: string) => {
    builds.push(binary);
    const built = {
      commit,
      glue: "writeHandlerError(w, r, err)",
      docsGlue: "SeedRendering and ReplacementRendering",
      declares: {
        fileUnderRoleNameRefusal: true,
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

function keptDirectory(directory: string, commit: string): string {
  const name = readdirSync(directory).find(
    (entry) => entry.startsWith(`${commit}-`) && !entry.endsWith(".lock")
  );
  if (name === undefined) throw new Error(`${directory} keeps no build of ${commit}`);
  return path.join(directory, name);
}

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
    process.env.TMPDIR = directory;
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
      "func VersionBlocks(stored string) (string, []model.ArtifactBlock, error) {",
      '\treturn "rendered " + stored, []model.ArtifactBlock{{ID: stored}}, nil',
      "}",
    ],
    stored: [
      `import (\n\t"${DISPATCH}/model"\n\t"${DISPATCH}/versions"\n)`,
      "",
      "func VersionBlocks(stored versions.Stored) (string, []model.ArtifactBlock, error) {",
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

const ERROR_TEXT_HELPER = [
  "func text(err error) string {",
  "\tif err == nil {",
  '\t\treturn ""',
  "\t}",
  "\treturn err.Error()",
  "}",
];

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

const WRITTEN_ASK_DECLARATIONS = {
  readWrittenAskBlockStrictly:
    'func readWrittenAskBlockStrictly(node *pmdoc.Node) error { return errors.New("readWrittenAskBlockStrictly " + node.Type) }',
  validateWrittenAskBlocks:
    'func validateWrittenAskBlocks(tree *pmdoc.Node) error { return errors.New("validateWrittenAskBlocks " + tree.Type) }',
  askRefusalInstead:
    'func askRefusalInstead(markdown string, err error) error { return errors.New("askRefusalInstead " + markdown + " " + err.Error()) }',
  schemaValidateWrittenAskBlocks:
    'func validateWrittenAskBlocks(schema pmdoc.SchemaContext, tree *pmdoc.Node) error { return errors.New("validateWrittenAskBlocks under " + schema.Name + " " + tree.Type) }',
  schemaAskRefusalInstead:
    'func askRefusalInstead(schema pmdoc.SchemaContext, markdown string, err error) error { return errors.New("askRefusalInstead under " + schema.Name + " " + markdown + " " + err.Error()) }',
} as const;

function writtenAskModule(...names: (keyof typeof WRITTEN_ASK_DECLARATIONS)[]): string {
  const imports = `import (\n\t"errors"\n\n\t"${DISPATCH}/pmdoc"\n)`;
  return plantedModule({
    "internal/dispatch/pmdoc/schema.go": [
      "package pmdoc",
      "",
      "type SchemaContext struct{ Name string }",
      "",
      'func CurrentSchemaContext() SchemaContext { return SchemaContext{Name: "installed"} }',
    ],
    "internal/dispatch/docs/ask_blocks.go": [
      "package docs",
      "",
      imports,
      "",
      'func readAskBlockStrictly(node *pmdoc.Node) error { return errors.New("readAskBlockStrictly " + node.Type) }',
      "",
      "func writtenAskBlockReader(schema pmdoc.SchemaContext) func(*pmdoc.Node) error {",
      '\treturn func(node *pmdoc.Node) error { return errors.New("writtenAskBlockReader under " + schema.Name + " " + node.Type) }',
      "}",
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

test("the written-ask glue selects buildable forms and refuses a mix", () => {
  const commit = "a".repeat(40);
  const { reads, blocks, schemaReads, contentErrors } = WRITTEN_ASK_GLUE.forms;
  const all = writtenAskModule(
    "readWrittenAskBlockStrictly",
    "validateWrittenAskBlocks",
    "askRefusalInstead"
  );
  const validating = writtenAskModule("validateWrittenAskBlocks");
  const schemaReading = writtenAskModule(
    "schemaValidateWrittenAskBlocks",
    "schemaAskRefusalInstead"
  );
  const none = writtenAskModule();
  expect(
    [all, validating, schemaReading, none].map((module) => writtenAskGlue(module, commit))
  ).toEqual([reads.source, blocks.source, schemaReads.source, contentErrors.source]);
  const mix = writtenAskModule("readWrittenAskBlockStrictly", "askRefusalInstead");
  expect(() => writtenAskGlue(mix, commit)).toThrow(
    `dispatch-blocks.go does not build against ${mix} at ${commit}: no one form of its written-ask glue matches what ${path.join(mix, "internal", "dispatch", "docs")} declares of readWrittenAskBlockStrictly, validateWrittenAskBlocks, askRefusalInstead: ${WRITTEN_ASK_DECLARATIONS.readWrittenAskBlockStrictly}; ${WRITTEN_ASK_DECLARATIONS.askRefusalInstead}`
  );
  const docs = (module: string) => path.join(module, "internal", "dispatch", "docs");
  for (const mixed of [
    writtenAskModule("schemaValidateWrittenAskBlocks"),
    writtenAskModule("schemaValidateWrittenAskBlocks", "askRefusalInstead"),
    writtenAskModule("validateWrittenAskBlocks", "schemaAskRefusalInstead"),
    writtenAskModule(
      "readWrittenAskBlockStrictly",
      "schemaValidateWrittenAskBlocks",
      "schemaAskRefusalInstead"
    ),
  ]) {
    expect(() => writtenAskGlue(mixed, commit)).toThrow(
      `no one form of its written-ask glue matches what ${docs(mixed)} declares of readWrittenAskBlockStrictly, validateWrittenAskBlocks, askRefusalInstead: `
    );
  }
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
    [
      schemaReading,
      [
        "writtenAskBlockReader under installed ask",
        "validateWrittenAskBlocks under installed ask",
        "askRefusalInstead under installed markdown parse",
      ],
    ],
    [none, ["AskContentError ask", "AskContentError ask", "parse"]],
  ] as const) {
    const called = probe(module, writtenAskGlue(module, commit));
    expect(called.exitCode, called.stderr).toBe(0);
    expect(JSON.parse(called.stdout)).toEqual(answered);
  }
  const mismatched = probe(writtenAskModule(), reads.source);
  expect(mismatched.exitCode).not.toBe(0);
  expect(mismatched.stderr).toContain("undefined: readWrittenAskBlockStrictly");
  const unpinned = probe(
    writtenAskModule("validateWrittenAskBlocks", "schemaAskRefusalInstead"),
    schemaReads.source
  );
  expect(unpinned.exitCode).not.toBe(0);
  expect(unpinned.stderr).toContain("validateWrittenAskBlocks");
  const unpinnedRefusal = probe(
    writtenAskModule("schemaValidateWrittenAskBlocks", "askRefusalInstead"),
    schemaReads.source
  );
  expect(unpinnedRefusal.exitCode).not.toBe(0);
  expect(unpinnedRefusal.stderr).toContain("askRefusalInstead");
});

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

function layoutModule(...names: (keyof typeof LAYOUT_DECLARATIONS)[]): string {
  return plantedModule({
    "internal/pgx/pgx.go": ["package pgx", "", "type Tx interface{}"],
    "internal/dispatch/pmdoc/layout.go": [
      "package pmdoc",
      "",
      'import "errors"',
      "",
      "func RenderWithLayout(tree *Node) (string, []BlockOffset, *Layout, error) {",
      '\tif tree.Type == "bad" {',
      '\t\treturn "", nil, nil, errors.New("RenderWithLayout refused bad")',
      "\t}",
      '\treturn "RenderWithLayout " + tree.Type, []BlockOffset{{}}, &Layout{}, nil',
      "}",
    ],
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
      "",
      "var counted []string",
      "",
      "func countDocumentRender(markdown string) { counted = append(counted, markdown) }",
      "",
      'func renderTreeError(err error) error { return fmt.Errorf("renderTreeError: %w", err) }',
      ...names.map((name) => LAYOUT_DECLARATIONS[name]),
    ],
    "internal/dispatch/docs/probe.go": [
      "package docs",
      "",
      `import (\n\t"errors"\n\n\t"${DISPATCH}/model"\n\t"${DISPATCH}/pmdoc"\n)`,
      ...ERROR_TEXT_HELPER,
      "",
      "func Probe() []any {",
      '\trendered, err := skillScenariosReplaceRender(&pmdoc.Node{Type: "doc"})',
      '\trefused := skillScenariosPreconditionRefusal(&batchTree{}, []model.EditOp{{Op: "insert"}}, errors.New("stale"))',
      '\t_, bad := skillScenariosReplaceRender(&pmdoc.Node{Type: "bad"})',
      "\treturn []any{rendered, err == nil, refused.Error(), SkillScenariosCheckBlockRule, text(bad), counted}",
      "}",
    ],
  });
}

test("the layout glue selects buildable forms and refuses a mix", () => {
  const commit = "b".repeat(40);
  const { declared, pmdocLayout, undeclared } = LAYOUT_GLUE.forms;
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
  const withoutHelper = layoutModule("adviseRemovedPreconditionBlock", "refuseIntroducedCIChecks");
  const none = layoutModule();
  expect(
    [withTrees, withIntroduced, withoutHelper, none].map((module) => layoutGlue(module, commit))
  ).toEqual([declared.source, declared.source, pmdocLayout.source, undeclared.source]);
  const docs = (module: string) => path.join(module, "internal", "dispatch", "docs");
  const mix = layoutModule("renderTreeWithLayout", "adviseRemovedPreconditionBlock");
  expect(() => layoutGlue(mix, commit)).toThrow(
    `dispatch-blocks.go does not build against ${mix} at ${commit}: no one form of its layout glue matches what ${docs(mix)} declares of renderTreeWithLayout, adviseRemovedPreconditionBlock, refuseCICheckBlocks: ${LAYOUT_DECLARATIONS.renderTreeWithLayout}; ${LAYOUT_DECLARATIONS.adviseRemovedPreconditionBlock}`
  );
  const adviceOnly = layoutModule("adviseRemovedPreconditionBlock");
  expect(() => layoutGlue(adviceOnly, commit)).toThrow(
    `dispatch-blocks.go does not build against ${adviceOnly} at ${commit}: no one form of its layout glue matches what ${docs(adviceOnly)} declares of renderTreeWithLayout, adviseRemovedPreconditionBlock, refuseCICheckBlocks: ${LAYOUT_DECLARATIONS.adviseRemovedPreconditionBlock}`
  );
  const probe = (module: string, source: string) =>
    runProbe(probedModule(module, [[LAYOUT_GLUE.placed, source]], "docs"));
  for (const [module, answered] of [
    [withTrees, ["renderTreeWithLayout doc", true, "advised 1 ops: stale", true, "", null]],
    [withIntroduced, ["renderTreeWithLayout doc", true, "advised 1 ops: stale", true, "", null]],
    [
      withoutHelper,
      [
        "RenderWithLayout doc",
        true,
        "advised 1 ops: stale",
        true,
        "renderTreeError: RenderWithLayout refused bad",
        ["RenderWithLayout doc", ""],
      ],
    ],
    [none, ["renderTree doc", true, "stale", false, "", null]],
  ] as const) {
    const called = probe(module, layoutGlue(module, commit));
    expect(called.exitCode, called.stderr).toBe(0);
    expect(JSON.parse(called.stdout)).toEqual(answered);
  }
  for (const form of [declared.source, pmdocLayout.source]) {
    const mismatched = probe(layoutModule(), form);
    expect(mismatched.exitCode).not.toBe(0);
    expect(mismatched.stderr).toContain(
      form === declared.source
        ? "undefined: renderTreeWithLayout"
        : "undefined: adviseRemovedPreconditionBlock"
    );
  }
});

const READ_BACK_DECLARATIONS = {
  "editBatch.readBack":
    'func (b editBatch) readBack(written pmdoc.ValidDocument) (string, error) { return "read back " + written.Text, nil }',
  "editBatch.readBackOffsets":
    'func (b editBatch) readBack(written *pmdoc.Node, markdown string, offsets []pmdoc.BlockOffset) string { reads++; return fmt.Sprintf("read back %s / %s / %d", written.Type, markdown, len(offsets)) }',
  "editBatch.readBackSparse":
    'func (b editBatch) readBack(write *liveWrite, written pmdoc.ValidSparseDocument) (string, error) { whole, err := written.Whole(); return fmt.Sprintf("read back %s outside a room: %t", whole.Text, write == nil), err }',
  "EditOutcome.Written": "Written string",
} as const;

function readBackModule(...names: (keyof typeof READ_BACK_DECLARATIONS)[]): string {
  const offsets = names.includes("editBatch.readBackOffsets");
  const sparse = names.includes("editBatch.readBackSparse");
  const probed = sparse
    ? [
        '\toutcome, err := skillScenariosReadBack(editBatch{}, EditOutcome{Changed: true}, pmdoc.ValidSparseDocument{Text: "text"})',
        "\twritten, answered := SkillScenariosWritten(outcome)",
        "\t_, failure := skillScenariosReadBack(editBatch{}, EditOutcome{}, pmdoc.ValidSparseDocument{StandIn: true})",
        '\tnode, nodeErr := skillScenariosWrittenNode(pmdoc.ValidSparseDocument{Text: "text"})',
        "\t_, partial := skillScenariosWrittenNode(pmdoc.ValidSparseDocument{StandIn: true})",
        "\treturn []any{written, answered, text(err), text(failure), node.Type, text(nodeErr), text(partial)}",
      ]
    : [
        '\toutcome, err := skillScenariosReadBack(editBatch{}, EditOutcome{Changed: true}, pmdoc.ValidDocument{Text: "text"})',
        "\twritten, answered := SkillScenariosWritten(outcome)",
        '\tnode, nodeErr := skillScenariosWrittenNode(pmdoc.ValidDocument{Text: "text"})',
        ...(offsets
          ? [
              '\tfailed, failure := skillScenariosReadBack(editBatch{}, EditOutcome{Written: "old"}, pmdoc.ValidDocument{Text: "bad"})',
              "\treturn []any{written, answered, err == nil, failed.Written, text(failure), reads, node.Type, nodeErr == nil}",
            ]
          : ["\treturn []any{written, answered, err == nil, node.Type, nodeErr == nil}"]),
      ];
  return plantedModule({
    "internal/dispatch/docs/edits.go": [
      "package docs",
      "",
      `import "${DISPATCH}/pmdoc"`,
      ...(offsets || sparse ? ['import "fmt"'] : []),
      ...(offsets ? ['import "errors"'] : []),
      "",
      "var _ pmdoc.ValidDocument",
      "",
      "type editBatch struct{}",
      "",
      "type liveWrite struct{}",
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
      ...(offsets
        ? [
            "var reads int",
            READ_BACK_DECLARATIONS["editBatch.readBackOffsets"],
            "func documentRenderingValidWithLayout(written pmdoc.ValidDocument) (string, []pmdoc.BlockOffset, *pmdoc.Layout, error) {",
            '\tif written.Text == "bad" { return "", nil, nil, errors.New("render refused") }',
            '\treturn "rendered " + written.Text, []pmdoc.BlockOffset{{}}, nil, nil',
            "}",
          ]
        : []),
      ...(sparse ? [READ_BACK_DECLARATIONS["editBatch.readBackSparse"]] : []),
    ],
    "internal/dispatch/docs/probe.go": [
      "package docs",
      "",
      `import "${DISPATCH}/pmdoc"`,
      ...ERROR_TEXT_HELPER,
      "",
      "func Probe() []any {",
      ...probed,
      "}",
    ],
    "internal/dispatch/pmdoc/read_back.go": [
      "package pmdoc",
      "",
      'import "errors"',
      "",
      "func (d ValidDocument) Node() *Node { return &Node{Type: d.Text} }",
      "",
      "type ValidSparseDocument struct {",
      "\tText    string",
      "\tStandIn bool",
      "}",
      "",
      "func (d ValidSparseDocument) Whole() (ValidDocument, error) {",
      "\tif d.StandIn {",
      '\t\treturn ValidDocument{}, errors.New("the document holds a stand-in")',
      "\t}",
      "\treturn ValidDocument{Text: d.Text}, nil",
      "}",
    ],
  });
}

test("the read-back glue selects buildable forms and refuses a mix", () => {
  const commit = "c".repeat(40);
  const { declared, rendered, sparse, undeclared } = READ_BACK_GLUE.forms;
  const both = readBackModule("editBatch.readBack", "EditOutcome.Written");
  const native = readBackModule("editBatch.readBackOffsets", "EditOutcome.Written");
  const sparsely = readBackModule("editBatch.readBackSparse", "EditOutcome.Written");
  const none = readBackModule();
  expect([both, native, sparsely, none].map((module) => readBackGlue(module, commit))).toEqual([
    declared.source,
    rendered.source,
    sparse.source,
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
  const sparseOnly = readBackModule("editBatch.readBackSparse");
  expect(() => readBackGlue(sparseOnly, commit)).toThrow(
    `dispatch-blocks.go does not build against ${sparseOnly} at ${commit}: no one form of its read-back glue matches what ${docs(sparseOnly)} declares of editBatch.readBack, EditOutcome.Written: ${READ_BACK_DECLARATIONS["editBatch.readBackSparse"]}`
  );
  const mixed = readBackModule(
    "editBatch.readBack",
    "editBatch.readBackOffsets",
    "EditOutcome.Written"
  );
  expect(() => readBackGlue(mixed, commit)).toThrow("no one form of its read-back glue");
  const sparseMixed = readBackModule(
    "editBatch.readBack",
    "editBatch.readBackSparse",
    "EditOutcome.Written"
  );
  expect(() => readBackGlue(sparseMixed, commit)).toThrow("no one form of its read-back glue");
  const unknown = readBackModule("EditOutcome.Written");
  writeFileSync(
    path.join(docs(unknown), "unknown.go"),
    "package docs\nfunc (b editBatch) readBack(written string) string { return written }\n"
  );
  expect(() => readBackGlue(unknown, commit)).toThrow("no one form of its read-back glue");
  const probe = (module: string, source: string) =>
    runProbe(probedModule(module, [[READ_BACK_GLUE.placed, source]], "docs"));
  for (const module of [both, native, sparsely, none]) {
    const called = probe(module, readBackGlue(module, commit));
    expect(called.exitCode, called.stderr).toBe(0);
    if (module === none) expect(JSON.parse(called.stdout)).toEqual(["", false, true, "text", true]);
    else if (module === native)
      expect(JSON.parse(called.stdout)).toEqual([
        "read back text / rendered text / 1",
        true,
        true,
        "",
        "render refused",
        1,
        "text",
        true,
      ]);
    else if (module === sparsely)
      expect(JSON.parse(called.stdout)).toEqual([
        "read back text outside a room: true",
        true,
        "",
        "the document holds a stand-in",
        "text",
        "",
        "the document holds a stand-in",
      ]);
    else {
      const answered = JSON.parse(called.stdout);
      expect(answered[0]).toStartWith("read back ");
      expect(answered[1]).toBe(true);
      expect(answered.slice(3)).toEqual(["text", true]);
    }
  }
  for (const form of [declared.source, sparse.source]) {
    const mismatched = probe(readBackModule(), form);
    expect(mismatched.exitCode).not.toBe(0);
    expect(mismatched.stderr).toContain("readBack");
  }
});

const ASK_STATE_DECLARATIONS = {
  setAskServerAttributes:
    'func setAskServerAttributes(node *pmdoc.Node, ask model.Ask, copied string, withholdAnswer bool) (changed, answered bool) { node.Type = "attributes " + ask.State + " " + copied; return true, false }',
  keptAskState:
    'func keptAskState(ask model.Ask, copied string) func(*pmdoc.Node) bool { return func(node *pmdoc.Node) bool { node.Type = "kept " + ask.State + " " + copied; return true } }',
  schemaKeptAskState:
    'func keptAskState(schema pmdoc.SchemaContext, ask model.Ask, copied string) func(*pmdoc.Node) bool { return func(node *pmdoc.Node) bool { node.Type = fmt.Sprintf("kept at %d %s %s", schema.Version, ask.State, copied); return true } }',
  servedAskTree:
    'func servedAskTree(tree *pmdoc.Node, kept bool) (*pmdoc.Node, bool) { served := *tree; served.Type = "served"; return &served, !kept }',
  schemaServedAskTree:
    'func servedAskTree(schema pmdoc.SchemaContext, tree *pmdoc.Node, kept bool) (*pmdoc.Node, bool) { served := *tree; served.Type = fmt.Sprintf("served at %d", schema.Version); return &served, !kept }',
} as const;

function askStateModule(...names: (keyof typeof ASK_STATE_DECLARATIONS)[]): string {
  const imports = `import (\n\t"fmt"\n\t"strings"\n\n\t"${DISPATCH}/model"\n\t"${DISPATCH}/pmdoc"\n)`;
  const schemaBlocks = names.includes("schemaServedAskTree");
  return plantedModule({
    "internal/dispatch/pmdoc/pmdoc.go": [
      "package pmdoc",
      "",
      "type Node struct {",
      "\tType     string",
      "\tBlock    string",
      "\tChildren []*Node",
      "}",
      "",
      "type SchemaContext struct{ Version int }",
      "",
      "func CurrentSchemaContext() SchemaContext { return SchemaContext{Version: 7} }",
      "",
      "func (n *Node) ID() string { return n.Block }",
      "",
      "func ParseRendering(markdown string) (*Node, error) {",
      '\treturn &Node{Type: "doc", Children: []*Node{{Type: "ask", Block: markdown}}}, nil',
      "}",
      "",
      "func Walk(tree *Node, visit func(*Node) bool) {",
      "\tif !visit(tree) {",
      "\t\treturn",
      "\t}",
      "\tfor _, child := range tree.Children {",
      "\t\tWalk(child, visit)",
      "\t}",
      "}",
    ],
    "internal/dispatch/model/ask.go": [
      "package model",
      "",
      "type Ask struct {",
      '\tID    string `json:"id"`',
      '\tState string `json:"state"`',
      "}",
      "",
      'type ArtifactBlock struct{ ID string `json:"id"` }',
    ],
    "internal/dispatch/docs/asks.go": [
      "package docs",
      "",
      imports,
      "",
      "var _ = fmt.Sprintf",
      "",
      schemaBlocks
        ? "func documentBlocks(schema pmdoc.SchemaContext, tree *pmdoc.Node) (string, []model.ArtifactBlock, error) {"
        : "func documentBlocks(tree *pmdoc.Node) (string, []model.ArtifactBlock, error) {",
      "\tvar types []string",
      "\tvar blocks []model.ArtifactBlock",
      "\tfor _, child := range tree.Children {",
      "\t\ttypes = append(types, child.Type)",
      "\t\tblocks = append(blocks, model.ArtifactBlock{ID: child.Block})",
      "\t}",
      schemaBlocks
        ? '\treturn fmt.Sprintf("%s (schema %d): %s", tree.Type, schema.Version, strings.Join(types, ", ")), blocks, nil'
        : '\treturn tree.Type + ": " + strings.Join(types, ", "), blocks, nil',
      "}",
      ...names.map((name) => ASK_STATE_DECLARATIONS[name]),
    ],
    "internal/dispatch/docs/probe.go": [
      "package docs",
      "",
      `import (\n\t"${DISPATCH}/model"\n\t"${DISPATCH}/pmdoc"\n)`,
      "",
      "func Probe() []any {",
      '\tnode := &pmdoc.Node{Type: "ask"}',
      '\tskillScenariosSetCapturedAsk(node, model.Ask{State: "answered"}, "copied")',
      "\tserved, changed := skillScenariosServedAskTree(node)",
      "\treturn []any{node.Type, served.Type, changed, SkillScenariosSeparateAsks}",
      "}",
    ],
  });
}

test(
  "the ask-state glue selects buildable forms, its ask oracle builds for each node form, and it refuses a mix",
  ...rowWithLimit(() => {
    const commit = "d".repeat(40);
    const { attributes, nodes, schemaTrees } = ASK_GLUE.forms;
    const attributed = askStateModule("setAskServerAttributes");
    const kept = askStateModule("keptAskState", "servedAskTree");
    const schemaKept = askStateModule("schemaKeptAskState", "servedAskTree");
    const schemaServed = askStateModule("schemaKeptAskState", "schemaServedAskTree");
    expect(
      [attributed, kept, schemaServed].map((module) => [
        askGlueForm(module, commit),
        askGlue(module, commit),
      ])
    ).toEqual([
      ["attributes", attributes.source],
      ["nodes", nodes.source],
      ["schemaTrees", schemaTrees.source],
    ]);
    const docs = (module: string) => path.join(module, "internal", "dispatch", "docs");
    expect(() => askGlue(schemaKept, commit)).toThrow(
      `dispatch-blocks.go does not build against ${schemaKept} at ${commit}: no one form of its ask-state glue matches what ${docs(schemaKept)} declares: ${ASK_STATE_DECLARATIONS.schemaKeptAskState}; ${ASK_STATE_DECLARATIONS.servedAskTree}`
    );
    const unserved = askStateModule("schemaKeptAskState");
    expect(() => askGlue(unserved, commit)).toThrow(
      `dispatch-blocks.go does not build against ${unserved} at ${commit}: no one form of its ask-state glue matches what ${docs(unserved)} declares: ${ASK_STATE_DECLARATIONS.schemaKeptAskState}`
    );
    const both = askStateModule("keptAskState", "schemaKeptAskState", "servedAskTree");
    expect(() => askGlueForm(both, commit)).toThrow(
      `dispatch-blocks.go does not build against ${both} at ${commit}: no one form of its ask-state glue matches what ${docs(both)} declares: ${ASK_STATE_DECLARATIONS.keptAskState}; ${ASK_STATE_DECLARATIONS.schemaKeptAskState}; ${ASK_STATE_DECLARATIONS.servedAskTree}`
    );
    const unpinnedState = askStateModule("keptAskState", "schemaServedAskTree");
    expect(() => askGlue(unpinnedState, commit)).toThrow(
      `dispatch-blocks.go does not build against ${unpinnedState} at ${commit}: no one form of its ask-state glue matches what ${docs(unpinnedState)} declares: ${ASK_STATE_DECLARATIONS.keptAskState}; ${ASK_STATE_DECLARATIONS.schemaServedAskTree}`
    );
    const none = askStateModule();
    expect(() => askGlue(none, commit)).toThrow(
      `no one form of its ask-state glue matches what ${docs(none)} declares: it declares none`
    );
    const probe = (module: string, source: string) =>
      runProbe(probedModule(module, [[ASK_GLUE.placed, source]], "docs"));
    for (const [module, answered] of [
      [attributed, ["attributes answered copied", "attributes answered copied", false, false]],
      [kept, ["kept answered copied", "served", true, true]],
      [schemaServed, ["kept at 7 answered copied", "served at 7", true, true]],
    ] as const) {
      const called = probe(module, askGlue(module, commit));
      expect(called.exitCode, called.stderr).toBe(0);
      expect(JSON.parse(called.stdout)).toEqual(answered);
    }
    for (const [module, state, read] of [
      [kept, "doc: kept answered copied", "served: kept answered copied"],
      [
        schemaServed,
        "doc (schema 7): kept at 7 answered copied",
        "served at 7 (schema 7): kept at 7 answered copied",
      ],
    ] as const) {
      const oracle = buildAskOracle(
        module,
        path.join(fresh(), "ask-oracle"),
        askGlueForm(module, commit)
      );
      const answer = Bun.spawnSync([oracle], {
        stdin: new TextEncoder().encode(
          JSON.stringify({ Markdown: "q1", ID: "q1", Copied: "copied", Ask: { state: "answered" } })
        ),
        stdout: "pipe",
        stderr: "pipe",
      });
      expect([answer.exitCode, answer.stderr.toString()]).toEqual([0, ""]);
      expect(JSON.parse(answer.stdout.toString())).toEqual({
        markdown: state,
        blocks: [{ id: "q1" }],
        read: { markdown: read, blocks: [{ id: "q1" }] },
      });
    }
    const mismatched = probe(kept, schemaTrees.source);
    expect(mismatched.exitCode).not.toBe(0);
    expect(mismatched.stderr).toContain("keptAskState");
    const unpinnedServed = probe(schemaKept, schemaTrees.source);
    expect(unpinnedServed.exitCode).not.toBe(0);
    expect(unpinnedServed.stderr).toContain("servedAskTree");
  }, PARSER_BUILD)
);

const SPARSE_BATCH = [
  "type editBatch struct {",
  "\ttree *pmdoc.SparseDocument",
  "}",
  "",
  "type batchTree struct {",
  "\tdoc *pmdoc.SparseDocument",
  "}",
  "",
];

const SPARSE_CHECK_TEXT = [
  "",
  "type introducedCICheck struct{ block string }",
  "",
  "func checkBlockNodes(tree *pmdoc.SparseDocument) []*pmdoc.Node { return []*pmdoc.Node{tree.Doc} }",
  "",
  "func introducedCIChecks(nodes []*pmdoc.Node, prior *pmdoc.SparseDocument) []introducedCICheck {",
  '\treturn []introducedCICheck{{block: nodes[0].Type + " over " + prior.Doc.Type}}',
  "}",
  "",
  "func refuseCICheckText(introduced []introducedCICheck) error {",
  '\treturn errors.New("check block " + introduced[0].block)',
  "}",
];

const EDITED_TREE_DECLARATIONS = {
  nodes: [
    "type editBatch struct {",
    "\ttree *pmdoc.Node",
    "}",
    "",
    "type batchTree struct {",
    "\tnode *pmdoc.Node",
    "}",
    "",
    "func validateEditedAskBlocks(before, after *pmdoc.Node) error {",
    '\tif after.Type == "refused stamped" {',
    '\t\treturn errors.New("an ask changed after " + before.Type)',
    "\t}",
    "\treturn nil",
    "}",
  ],
  sparse: [
    ...SPARSE_BATCH,
    "func validateEditedAskBlocks(before, after *pmdoc.SparseDocument) error {",
    '\tif after.Doc.Type == "refused stamped" {',
    '\t\treturn errors.New("an ask changed after " + before.Doc.Type)',
    "\t}",
    "\treturn nil",
    "}",
    ...SPARSE_CHECK_TEXT,
  ],
  schemaSparse: [
    ...SPARSE_BATCH,
    "func validateEditedAskBlocks(schema pmdoc.SchemaContext, before, after *pmdoc.SparseDocument) error {",
    '\tif after.Doc.Type == "refused stamped" {',
    '\t\treturn errors.New("an ask changed after " + before.Doc.Type + " under the " + schema.Name + " schema")',
    "\t}",
    "\treturn nil",
    "}",
    ...SPARSE_CHECK_TEXT,
  ],
  mixed: [
    "type editBatch struct {",
    "\ttree *pmdoc.Node",
    "}",
    "",
    "type batchTree struct {",
    "\tdoc *pmdoc.SparseDocument",
    "}",
    "",
    "func validateEditedAskBlocks(before, after *pmdoc.SparseDocument) error { return nil }",
  ],
  schemaMixed: [
    "type editBatch struct {",
    "\ttree *pmdoc.SparseDocument",
    "}",
    "",
    "type batchTree struct {",
    "\tnode *pmdoc.Node",
    "}",
    "",
    "func validateEditedAskBlocks(schema pmdoc.SchemaContext, before, after *pmdoc.SparseDocument) error { return nil }",
  ],
  bare: [],
} as const;

const EDITED_TREE_PROBES = {
  nodes: [
    "func Probe() []any {",
    '\tkept, refused := &pmdoc.Node{Type: "kept"}, &pmdoc.Node{Type: "refused"}',
    '\terr := skillScenariosEditedTree(&batchTree{node: &pmdoc.Node{Type: "before"}}, editBatch{tree: kept})',
    '\trefusal := skillScenariosEditedTree(&batchTree{node: &pmdoc.Node{Type: "before"}}, editBatch{tree: refused})',
    "\tvar invalid *ErrInvalidAskBlock",
    "\tunknown := skillScenariosCheckSparseText(kept, refused, func(int) {})",
    "\treturn []any{kept.Type, text(err), text(refusal), errors.As(refusal, &invalid), text(unknown)}",
    "}",
  ],
  schemaSparse: [
    "func Probe() []any {",
    '\tkept, refused := &pmdoc.Node{Type: "kept"}, &pmdoc.Node{Type: "refused"}',
    '\tstart := &batchTree{doc: &pmdoc.SparseDocument{Doc: &pmdoc.Node{Type: "before"}}}',
    "\terr := skillScenariosEditedTree(start, editBatch{tree: &pmdoc.SparseDocument{Doc: kept}})",
    "\trefusal := skillScenariosEditedTree(start, editBatch{tree: &pmdoc.SparseDocument{Doc: refused}})",
    "\tpartial := skillScenariosEditedTree(start, editBatch{tree: &pmdoc.SparseDocument{StandIn: true}})",
    "\tvar invalid *ErrInvalidAskBlock",
    '\tchecked := skillScenariosCheckSparseText(&pmdoc.Node{Type: "prior"}, &pmdoc.Node{Type: "written"}, nil)',
    "\treturn []any{kept.Type, text(err), text(refusal), errors.As(refusal, &invalid), text(partial), errors.As(partial, &invalid), text(checked)}",
    "}",
  ],
} as const;

function editedTreeModule(declares: keyof typeof EDITED_TREE_DECLARATIONS): string {
  const imports = `import (\n\t"errors"\n\n\t"${DISPATCH}/pmdoc"\n)`;
  return plantedModule({
    "internal/dispatch/pmdoc/sparse.go": [
      "package pmdoc",
      "",
      'import "errors"',
      "",
      'func EnsureBlockIDs(tree *Node) bool { tree.Type += " stamped"; return true }',
      "",
      "func WholeDocument(doc *Node) *SparseDocument { return &SparseDocument{Doc: doc} }",
      "",
      "type SparseDocument struct {",
      "\tDoc     *Node",
      "\tStandIn bool",
      "}",
      "",
      "func (d *SparseDocument) Whole() (*Node, error) {",
      "\tif d.StandIn {",
      '\t\treturn nil, errors.New("the document holds a stand-in")',
      "\t}",
      "\treturn d.Doc, nil",
      "}",
      "",
      "type SchemaContext struct{ Name string }",
      "",
      'func CurrentSchemaContext() SchemaContext { return SchemaContext{Name: "installed"} }',
    ],
    "internal/dispatch/docs/edits.go": [
      "package docs",
      "",
      imports,
      "",
      "type ErrInvalidAskBlock struct{ Reason error }",
      "",
      'func (e *ErrInvalidAskBlock) Error() string { return "invalid ask block: " + e.Reason.Error() }',
      "",
      ...EDITED_TREE_DECLARATIONS[declares],
    ],
    ...(declares === "nodes" || declares === "schemaSparse"
      ? {
          "internal/dispatch/docs/probe.go": [
            "package docs",
            "",
            imports,
            ...ERROR_TEXT_HELPER,
            "",
            ...EDITED_TREE_PROBES[declares],
          ],
        }
      : {}),
  });
}

test("the edited-tree glue selects buildable forms and refuses a mix", () => {
  const commit = "e".repeat(40);
  const { nodes, schemaSparse } = EDITED_TREE_GLUE.forms;
  const whole = editedTreeModule("nodes");
  const schemaSparsely = editedTreeModule("schemaSparse");
  const bare = editedTreeModule("bare");
  expect([whole, schemaSparsely, bare].map((module) => editedTreeGlue(module, commit))).toEqual([
    nodes.source,
    schemaSparse.source,
    nodes.source,
  ]);
  const unpinned = editedTreeModule("sparse");
  expect(() => editedTreeGlue(unpinned, commit)).toThrow(
    `dispatch-blocks.go does not build against ${unpinned} at ${commit}: no one form of its edited-tree glue matches what ${path.join(unpinned, "internal", "dispatch", "docs")} declares of editBatch.tree, batchTree.doc, validateEditedAskBlocks: tree *pmdoc.SparseDocument; doc *pmdoc.SparseDocument; func validateEditedAskBlocks(before, after *pmdoc.SparseDocument) error {`
  );
  const mixed = editedTreeModule("mixed");
  expect(() => editedTreeGlue(mixed, commit)).toThrow(
    `dispatch-blocks.go does not build against ${mixed} at ${commit}: no one form of its edited-tree glue matches what ${path.join(mixed, "internal", "dispatch", "docs")} declares of editBatch.tree, batchTree.doc, validateEditedAskBlocks: doc *pmdoc.SparseDocument; func validateEditedAskBlocks(before, after *pmdoc.SparseDocument) error { return nil }`
  );
  const schemaMixed = editedTreeModule("schemaMixed");
  expect(() => editedTreeGlue(schemaMixed, commit)).toThrow(
    `dispatch-blocks.go does not build against ${schemaMixed} at ${commit}: no one form of its edited-tree glue matches what ${path.join(schemaMixed, "internal", "dispatch", "docs")} declares of editBatch.tree, batchTree.doc, validateEditedAskBlocks: tree *pmdoc.SparseDocument; func validateEditedAskBlocks(schema pmdoc.SchemaContext, before, after *pmdoc.SparseDocument) error { return nil }`
  );
  const probe = (module: string, source: string) =>
    runProbe(probedModule(module, [[EDITED_TREE_GLUE.placed, source]], "docs"));
  for (const [module, answered] of [
    [
      whole,
      [
        "kept stamped",
        "",
        "invalid ask block: an ask changed after before",
        true,
        "the docs glue knows no shape of introducedCIChecks func(int)",
      ],
    ],
    [
      schemaSparsely,
      [
        "kept stamped",
        "",
        "invalid ask block: an ask changed after before under the installed schema",
        true,
        "the document holds a stand-in",
        false,
        "check block written over prior",
      ],
    ],
  ] as const) {
    const called = probe(module, editedTreeGlue(module, commit));
    expect(called.exitCode, called.stderr).toBe(0);
    expect(JSON.parse(called.stdout)).toEqual(answered);
  }
  const mismatched = probe(schemaSparsely, nodes.source);
  expect(mismatched.exitCode).not.toBe(0);
  expect(mismatched.stderr).toContain("start.node undefined");
  const refused = probe(bare, editedTreeGlue(bare, commit));
  expect(refused.exitCode).not.toBe(0);
  expect(refused.stderr).toContain("undefined: batchTree");
});

const SCHEMA_ARGUMENT_DECLARATIONS = {
  documentBlocks:
    'func documentBlocks(tree *pmdoc.Node) (string, []model.ArtifactBlock, error) { return "documentBlocks " + tree.Type, nil, nil }',
  treeOfUnshared:
    'func treeOfUnshared(doc *crdt.Doc) (pmdoc.ValidDocument, error) { return pmdoc.ValidDocument{Text: "treeOfUnshared " + doc.Name}, nil }',
  parseWrittenReplacing:
    'func parseWrittenReplacing(live *pmdoc.Node, markdown string) (*pmdoc.Node, pmdoc.WrittenReadBack, error) { return &pmdoc.Node{Type: "parseWrittenReplacing " + live.Type + " " + markdown}, pmdoc.WrittenReadBack{}, nil }',
  refuseChangedAsks:
    'func refuseChangedAsks(before, after *pmdoc.Node, check func(*pmdoc.Node) error, fingerprint func(*pmdoc.Node) (string, error)) error { return check(&pmdoc.Node{Type: "refuseChangedAsks " + before.Type + " " + after.Type}) }',
  newBatchTree:
    'func newBatchTree(node *pmdoc.Node) *batchTree { return &batchTree{node: node, schema: "its own"} }',
  newAskMarkdown: "func newAskMarkdown() func(*pmdoc.Node) (string, error) { return nil }",
  refuseGrowth:
    'func refuseGrowth(g growth) error { return errors.New("refuseGrowth " + g.before + " " + g.after) }',
  markQuoteInTxn:
    'func markQuoteInTxn(txn *crdt.Transaction, fragment *crdt.YXmlFragment, doc *pmdoc.Node, quote string, occurrence, near *int, spec MarkSpec) (*pmdoc.Node, error) { return nil, fmt.Errorf("markQuoteInTxn %s %s %s %s %d %t %s", txn.Name, fragment.Name, doc.Type, quote, *occurrence, near == nil, spec.ID) }',
  renderTree:
    'func renderTree(tree *pmdoc.Node) (string, error) { return "renderTree " + tree.Type, nil }',
  schemaDocumentBlocks:
    'func documentBlocks(schema pmdoc.SchemaContext, tree *pmdoc.Node) (string, []model.ArtifactBlock, error) { return "documentBlocks under " + schema.Name + " " + tree.Type, nil, nil }',
  schemaTreeOfUnshared:
    'func treeOfUnshared(doc *crdt.Doc, schema pmdoc.SchemaContext) (valid pmdoc.ValidDocument, err error) { return pmdoc.ValidDocument{Text: "treeOfUnshared under " + schema.Name + " " + doc.Name}, nil }',
  parseWrittenReplacingSchema:
    'func parseWrittenReplacingSchema(schema pmdoc.SchemaContext, live *pmdoc.Node, markdown string, count pmdoc.WholeRenderCount) (*pmdoc.Node, pmdoc.WrittenReadBack, error) { return &pmdoc.Node{Type: fmt.Sprintf("parseWrittenReplacingSchema under %s %s %s counted %t", schema.Name, live.Type, markdown, count != nil)}, pmdoc.WrittenReadBack{}, nil }',
  schemaRefuseChangedAsks:
    'func refuseChangedAsks(schema pmdoc.SchemaContext, before, after *pmdoc.Node, check func(*pmdoc.Node) error, fingerprint func(*pmdoc.Node) (string, error)) error { fingerprinted, _ := fingerprint(before); return check(&pmdoc.Node{Type: "refuseChangedAsks under " + schema.Name + " " + before.Type + " " + after.Type + " " + fingerprinted}) }',
  batchTreeForSchema:
    "func batchTreeForSchema(schema pmdoc.SchemaContext, node *pmdoc.Node) *batchTree { return &batchTree{node: node, schema: schema.Name} }",
  schemaNewAskMarkdown:
    'func newAskMarkdown(schema pmdoc.SchemaContext) func(*pmdoc.Node) (string, error) { return func(*pmdoc.Node) (string, error) { return "fingerprinted under " + schema.Name, nil } }',
  schemaRefuseGrowth:
    'func refuseGrowth(schema pmdoc.SchemaContext, g growth) error { return errors.New("refuseGrowth under " + schema.Name + " " + g.before + " " + g.after) }',
  schemaMarkQuoteInTxn:
    'func markQuoteInTxn(txn *crdt.Transaction, fragment *crdt.YXmlFragment, valid pmdoc.ValidDocument, quote string, occurrence, near *int, spec MarkSpec) (*pmdoc.Node, error) { return nil, fmt.Errorf("markQuoteInTxn %s %s %s %s %d %t %s", txn.Name, fragment.Name, valid.Text, quote, *occurrence, near == nil, spec.ID) }',
  renderTreeForSchema:
    'func renderTreeForSchema(schema pmdoc.SchemaContext, tree *pmdoc.Node) (string, []pmdoc.BlockOffset, error) { return "renderTreeForSchema under " + schema.Name + " " + tree.Type, nil, nil }',
} as const;

const INSTALLED_SCHEMA = [
  "documentBlocks",
  "treeOfUnshared",
  "parseWrittenReplacing",
  "refuseChangedAsks",
  "newBatchTree",
  "newAskMarkdown",
  "refuseGrowth",
  "markQuoteInTxn",
  "renderTree",
] as const;

const PASSED_SCHEMA = [
  "schemaDocumentBlocks",
  "schemaTreeOfUnshared",
  "parseWrittenReplacingSchema",
  "schemaRefuseChangedAsks",
  "batchTreeForSchema",
  "schemaNewAskMarkdown",
  "schemaRefuseGrowth",
  "schemaMarkQuoteInTxn",
  "renderTreeForSchema",
] as const;

function schemaArgumentModule(...names: (keyof typeof SCHEMA_ARGUMENT_DECLARATIONS)[]): string {
  const imports = `import (\n\t"errors"\n\t"fmt"\n\n\t"github.com/reearth/ygo/crdt"\n\n\t"${DISPATCH}/model"\n\t"${DISPATCH}/pmdoc"\n)`;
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
      "type Doc struct{ Name string }",
      "",
      "type Transaction struct{ Name string }",
      "",
      "type YXmlFragment struct{ Name string }",
    ],
    "internal/dispatch/pmdoc/schema.go": [
      "package pmdoc",
      "",
      "type SchemaContext struct{ Name string }",
      "",
      'func CurrentSchemaContext() SchemaContext { return SchemaContext{Name: "installed"} }',
      "",
      "type WrittenReadBack struct{}",
      "",
      "type WholeRenderCount func()",
      "",
      "func (c SchemaContext) ValidateDocument(doc *Node, operation string) (ValidDocument, error) {",
      '\treturn ValidDocument{Text: operation + " under " + c.Name + " " + doc.Type}, nil',
      "}",
    ],
    "internal/dispatch/model/blocks.go": [
      "package model",
      "",
      'type ArtifactBlock struct{ ID string `json:"id"` }',
    ],
    "internal/dispatch/docs/tree.go": [
      "package docs",
      "",
      imports,
      "",
      "var (",
      "\t_ = errors.New",
      "\t_ = fmt.Sprintf",
      "\t_ crdt.Doc",
      "\t_ model.ArtifactBlock",
      ")",
      "",
      "type batchTree struct {",
      "\tnode   *pmdoc.Node",
      "\tschema string",
      "}",
      "",
      "type growth struct{ before, after string }",
      "",
      "type MarkSpec struct{ ID string }",
      "",
      ...names.map((name) => SCHEMA_ARGUMENT_DECLARATIONS[name]),
    ],
    "internal/dispatch/docs/probe.go": [
      "package docs",
      "",
      imports,
      ...ERROR_TEXT_HELPER,
      "",
      "func Probe() []any {",
      '\tmarkdown, _, err := skillScenariosDocumentBlocks(&pmdoc.Node{Type: "doc"})',
      '\tunshared, unsharedErr := skillScenariosUnsharedTree(&crdt.Doc{Name: "fork"})',
      '\ttarget, parseErr := skillScenariosParseReplacement(&pmdoc.Node{Type: "live"}, "markdown")',
      '\trefused := skillScenariosRefuseChangedAsks(&pmdoc.Node{Type: "live"}, target, func(node *pmdoc.Node) error { return errors.New("checked " + node.Type) })',
      '\tstart := skillScenariosBatchTree(&pmdoc.Node{Type: "live"})',
      '\tgrown := skillScenariosRefuseGrowth(growth{before: "before", after: "after"})',
      "\toccurrence := 2",
      '\tmarked := skillScenariosMarkQuote(&crdt.Transaction{Name: "txn"}, &crdt.YXmlFragment{Name: "fragment"}, &pmdoc.Node{Type: "live"}, "quote", &occurrence, MarkSpec{ID: "c-1"})',
      '\trendered, renderErr := skillScenariosRenderTree(&pmdoc.Node{Type: "doc"})',
      "\t_ = fmt.Sprint",
      "\t_ = model.ArtifactBlock{}",
      '\treturn []any{markdown, text(err), unshared.Text, text(unsharedErr), target.Type, text(parseErr), text(refused), start.node.Type + " under " + start.schema, text(grown), text(marked), rendered, text(renderErr)}',
      "}",
    ],
  });
}

test("the schema-argument glue selects buildable forms and refuses a mix", () => {
  const commit = "f".repeat(40);
  const { installed, passed } = SCHEMA_ARGUMENT_GLUE.forms;
  const installing = schemaArgumentModule(...INSTALLED_SCHEMA);
  const passing = schemaArgumentModule(...PASSED_SCHEMA);
  const bare = schemaArgumentModule();
  expect([installing, passing, bare].map((module) => schemaArgumentGlue(module, commit))).toEqual([
    installed.source,
    passed.source,
    installed.source,
  ]);
  const mixed = schemaArgumentModule(
    "schemaDocumentBlocks",
    "treeOfUnshared",
    "parseWrittenReplacingSchema",
    "schemaRefuseChangedAsks"
  );
  expect(() => schemaArgumentGlue(mixed, commit)).toThrow(
    `dispatch-blocks.go does not build against ${mixed} at ${commit}: no one form of its schema-argument glue matches what ${path.join(mixed, "internal", "dispatch", "docs")} declares of documentBlocks, treeOfUnshared, refuseChangedAsks: ${SCHEMA_ARGUMENT_DECLARATIONS.schemaDocumentBlocks}; ${SCHEMA_ARGUMENT_DECLARATIONS.schemaRefuseChangedAsks}`
  );
  const probe = (module: string, source: string) =>
    runProbe(probedModule(module, [[SCHEMA_ARGUMENT_GLUE.placed, source]], "docs"));
  for (const [module, answered] of [
    [
      installing,
      [
        "documentBlocks doc",
        "",
        "treeOfUnshared fork",
        "",
        "parseWrittenReplacing live markdown",
        "",
        "checked refuseChangedAsks live parseWrittenReplacing live markdown",
        "live under its own",
        "refuseGrowth before after",
        "markQuoteInTxn txn fragment live quote 2 true c-1",
        "renderTree doc",
        "",
      ],
    ],
    [
      passing,
      [
        "documentBlocks under installed doc",
        "",
        "treeOfUnshared under installed fork",
        "",
        "parseWrittenReplacingSchema under installed live markdown counted false",
        "",
        "checked refuseChangedAsks under installed live parseWrittenReplacingSchema under installed live markdown counted false fingerprinted under installed",
        "live under installed",
        "refuseGrowth under installed before after",
        "markQuoteInTxn txn fragment anchor under installed live quote 2 true c-1",
        "renderTreeForSchema under installed doc",
        "",
      ],
    ],
  ] as const) {
    const called = probe(module, schemaArgumentGlue(module, commit));
    expect(called.exitCode, called.stderr).toBe(0);
    expect(JSON.parse(called.stdout)).toEqual(answered);
  }
  const unpassed = probe(schemaArgumentModule(...INSTALLED_SCHEMA), passed.source);
  expect(unpassed.exitCode).not.toBe(0);
  expect(unpassed.stderr).toContain("undefined: parseWrittenReplacingSchema");
  const uninstalled = probe(schemaArgumentModule(...PASSED_SCHEMA), installed.source);
  expect(uninstalled.exitCode).not.toBe(0);
  expect(uninstalled.stderr).toContain("undefined: parseWrittenReplacing");
  const partly = probe(
    schemaArgumentModule(
      "schemaDocumentBlocks",
      "schemaTreeOfUnshared",
      "parseWrittenReplacingSchema",
      "schemaRefuseChangedAsks",
      "batchTreeForSchema",
      "newAskMarkdown",
      "refuseGrowth",
      "markQuoteInTxn",
      "renderTree"
    ),
    passed.source
  );
  expect(partly.exitCode).not.toBe(0);
  for (const name of ["newAskMarkdown", "refuseGrowth", "markQuoteInTxn", "renderTreeForSchema"]) {
    expect(partly.stderr).toContain(name);
  }
});

const DOCUMENT_TEXT_DECLARATIONS = {
  declared:
    'func documentTextRefusal[T string | []byte](content T, file bool) error { return fmt.Errorf("documentTextRefusal %x %t", content, file) }',
  other:
    'func documentTextRefusal(content []byte, file bool) error { return fmt.Errorf("documentTextRefusal %x %t", content, file) }',
} as const;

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

const ADMITTED_CALLER_DECLARATIONS = {
  declared: [
    "type admittedCallerKey struct{}",
    "",
    "func admittedCallerOf(ctx context.Context) (resolvedCaller, bool) {",
    "\tcaller, ok := ctx.Value(admittedCallerKey{}).(resolvedCaller)",
    "\treturn caller, ok",
    "}",
  ],
  other: ["type admittedCallerKey string"],
} as const;

function admittedCallerModule(declaration?: keyof typeof ADMITTED_CALLER_DECLARATIONS): string {
  return plantedModule({
    "internal/dispatch/api/request_keys.go": [
      "package api",
      "",
      'import "context"',
      "",
      "type resolvedCallerKey struct{}",
      "",
      "type resolvedCaller struct{ human bool }",
      "",
      "func resolvedCallerOf(ctx context.Context) (resolvedCaller, bool) {",
      "\tcaller, ok := ctx.Value(resolvedCallerKey{}).(resolvedCaller)",
      "\treturn caller, ok",
      "}",
      ...(declaration === undefined ? [] : ["", ...ADMITTED_CALLER_DECLARATIONS[declaration]]),
    ],
    "internal/dispatch/api/probe.go": [
      "package api",
      "",
      'import "context"',
      "",
      "func Probe() []any {",
      "\tctx := skillScenariosCarryCaller(context.Background(), resolvedCaller{human: true})",
      "\tresolved, decided := resolvedCallerOf(ctx)",
      ...(declaration === "declared"
        ? [
            "\tadmitted, passed := admittedCallerOf(ctx)",
            "\treturn []any{resolved.human, decided, admitted.human, passed}",
          ]
        : ["\treturn []any{resolved.human, decided}"]),
      "}",
    ],
  });
}

test("the admitted-caller glue selects buildable forms that carry a caller on each key the api package declares, and refuses another declaration", () => {
  const commit = "4".repeat(40);
  const { declared, undeclared } = ADMITTED_CALLER_GLUE.forms;
  expect(admittedCallerGlue(ENVOY_MODULE, commit)).toBe(declared.source);
  const declaring = admittedCallerModule("declared");
  const none = admittedCallerModule();
  expect([declaring, none].map((module) => admittedCallerGlue(module, commit))).toEqual([
    declared.source,
    undeclared.source,
  ]);
  const other = admittedCallerModule("other");
  expect(() => admittedCallerGlue(other, commit)).toThrow(
    `dispatch-blocks.go does not build against ${other} at ${commit}: no one form of its admitted-caller glue matches what ${path.join(other, "internal", "dispatch", "api")} declares of admittedCallerKey: ${ADMITTED_CALLER_DECLARATIONS.other[0]}`
  );
  const probe = (module: string, source: string) =>
    runProbe(probedModule(module, [[ADMITTED_CALLER_GLUE.placed, source]], "api"));
  for (const [module, answered] of [
    [declaring, [true, true, true, true]],
    [none, [true, true]],
  ] as const) {
    const called = probe(module, admittedCallerGlue(module, commit));
    expect(called.exitCode, called.stderr).toBe(0);
    expect(JSON.parse(called.stdout)).toEqual(answered);
  }
  const mismatched = probe(admittedCallerModule(), declared.source);
  expect(mismatched.exitCode).not.toBe(0);
  expect(mismatched.stderr).toContain("undefined: admittedCallerKey");
});

const PREPARED_UPLOAD_DECLARATIONS = {
  prepare:
    "func (s *server) prepareArtifactUpload(w http.ResponseWriter, r *http.Request, prepared *artifactUploadPreparation, media artifactUploadMedia) {}",
  read: "func (s *server) readPreparedArtifactUpload(w http.ResponseWriter, r *http.Request, prepared *artifactUploadPreparation) (artifactUploadInput, bool) { return artifactUploadInput{}, true }",
  other:
    "func (s *server) prepareArtifactUpload(r *http.Request) *artifactUploadPreparation { return nil }",
} as const;

test("the prepared-upload glue takes the form whose upload readers the api package declares, and refuses another signature or one reader alone", () => {
  const commit = "5".repeat(40);
  const { declared, undeclared } = PREPARED_UPLOAD_GLUE.forms;
  const { prepare, read, other } = PREPARED_UPLOAD_DECLARATIONS;
  const module = (...declarations: string[]) =>
    plantedModule({ "internal/dispatch/api/artifacts.go": ["package api", "", ...declarations] });
  expect(preparedUploadGlue(ENVOY_MODULE, commit)).toBe(declared.source);
  expect(preparedUploadGlue(module(prepare, read), commit)).toBe(declared.source);
  expect(preparedUploadGlue(module(), commit)).toBe(undeclared.source);
  for (const declarations of [[other, read], [prepare]]) {
    expect(() => preparedUploadGlue(module(...declarations), commit)).toThrow(
      `declares of prepareArtifactUpload, readPreparedArtifactUpload: ${declarations.join("; ")}`
    );
  }
});

test("an upload's read answers the file's bytes, and a refusal with its status and code", () => {
  const parser = built.under(caseBlockSchema(JSON.parse(built.embeddedSchema())).staged);
  const text = "# Plan\n\nThe naïve reader dropped this file.\n";
  const form = (part: string) =>
    Buffer.from(`--fixture\r\nContent-Disposition: form-data; ${part}\r\n--fixture--\r\n`);
  const contentType = "multipart/form-data; boundary=fixture";
  const file = parser.readUpload(
    contentType,
    form(`name="file"; filename="plan.md"\r\nContent-Type: text/markdown\r\n\r\n${text}`),
    ""
  );
  expect(file.multipart).toBe(true);
  expect(file.upload).toMatchObject({ content: Buffer.from(text).toString("base64") });
  const inline = parser.readUpload(
    "application/json",
    Buffer.from(JSON.stringify({ name: "plan.md", content: text })),
    ""
  );
  expect(inline.multipart).toBe(false);
  expect(inline.upload).toMatchObject({ content: Buffer.from(text).toString("base64") });
  expect(parser.readUpload(contentType, form('name="name"\r\n\r\nplan.md'), "").upload).toEqual({
    status: 400,
    body: { code: "INVALID_ARTIFACT", error: expect.any(String) },
  });
  expect(parser.readUpload("application/json", Buffer.from("{"), "").upload).toEqual({
    status: 400,
    body: { code: "INVALID_JSON", error: expect.any(String) },
  });
});

test("a quote in a plan task that holds a stored size is anchored, not refused", () => {
  const schema = JSON.parse(built.embeddedSchema());
  const planTask = schema.types.find((type: { name: string }) => type.name === "plan_task");
  planTask.attributes.size.creatable_since = schema.version + 1;
  planTask.attributes.issue.creatable_since = schema.version + 1;
  const parser = built.under(caseBlockSchema(schema).staged);
  const plan = (attributes: string) =>
    `:::plan_task{#task${attributes}}\nRead the issue's open asks.\n:::\n`;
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
  expect(
    parser.anchor(document, "open asks", undefined, "cmt-size", {
      kind: "session",
      id: "ses-owner",
    })
  ).toEqual({ quote: "open asks", block_id: body?.id });
});
