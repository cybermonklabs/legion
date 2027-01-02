import { expect, test } from "bun:test";
import { chmodSync, mkdirSync, readdirSync, readFileSync, statSync, writeFileSync } from "node:fs";
import path from "node:path";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { z } from "zod";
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
import { GO_MOD, plantedEnvoyModule } from "./dispatch-blocks-fixture";
import {
  ADMITTED_CALLER_GLUE,
  admittedCallerGlue,
  BLOCK_ID_GLUE,
  blockIdGlue,
  DOCUMENT_TEXT_GLUE,
  documentTextGlue,
  LAYOUT_GLUE,
  layoutGlue,
  PREPARED_UPLOAD_GLUE,
  parserDeclarations,
  preparedUploadGlue,
  READ_BACK_GLUE,
  REMOVAL_RULE_GLUE,
  readBackGlue,
  removalRuleGlue,
  selectParserBuild,
  UPLOAD_PRECONDITION_GLUE_SOURCES,
  UPLOAD_RECOVERY_GLUE,
  uploadPreconditionGlue,
  uploadRecoveryGlue,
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

const built = repositoryParser();

for (const layout of ["nested", "root"] as const) {
  test(`uncommitted ${layout} parser sources and owning module pins have distinct stable kept-build keys`, () => {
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
    const pins = layout === "nested" ? module : directory;
    writeFileSync(path.join(pins, "go.mod"), "module example.test/parser\n\ngo 1.24.0\n");
    writeFileSync(path.join(pins, "go.sum"), "");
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
    git("add", ".");
    const shared = parserCheckoutKey(module, [source]);
    for (const pin of ["go.mod", "go.sum"]) {
      const file = path.join(pins, pin);
      const original = readFileSync(file, "utf8");
      writeFileSync(file, `${original}\n`);
      const changedPin = parserCheckoutKey(module, [source]);
      expect(changedPin.key).not.toBe(shared.key);
      expect(parserCheckoutKey(module, [source])).toEqual(changedPin);
      git("add", ".");
      expect(parserCheckoutKey(module, [source])).toEqual(changedPin);
      writeFileSync(file, original);
      expect(parserCheckoutKey(module, [source])).toEqual(shared);
    }
    writeFileSync(path.join(directory, "unrelated.txt"), "not a parser input\n");
    expect(parserCheckoutKey(module, [source])).toEqual(shared);
  });
}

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
    writeFileSync(
      path.join(module, "internal/dispatch/api/asks.go"),
      'package api\nfunc parseAskListState(r *http.Request) (string, error) { return "all", nil }\nfunc (s *server) anchorBlock(ctx context.Context, anchor *model.Anchor) (model.AnchorPosition, error) { return model.AnchorPosition{}, nil }\n'
    );
    const docs = path.join(module, "internal/dispatch/docs");
    mkdirSync(docs, { recursive: true });
    writeFileSync(
      path.join(docs, "ask.go"),
      "package docs\nfunc servedAskTree(tree *pmdoc.Node, kept bool) (*pmdoc.Node, bool) { return tree, false }\nfunc keptAskState(ask model.Ask, copied string) func(*pmdoc.Node) bool { return nil }\nfunc requirePreconditionCoverage(tree *batchTree, ops []model.EditOp, precondition model.EditPrecondition, before string) error { return nil }\nfunc markQuoteInTxn(txn *crdt.Transaction, fragment *crdt.YXmlFragment, doc *pmdoc.Node, quote string, occurrence *int, spec MarkSpec) (pmdoc.Range, error) { return pmdoc.Range{}, nil }\n"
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

const ARTIFACT_VERSION_BLOCKS_DECLARED =
  "func VersionBlocks(artifactID string, stored versions.Stored) (string, []model.ArtifactBlock, error)";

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

function expectGoBuildEnding(script: string, ended: string) {
  const restore = captureEnvironment(["PATH"]);
  const directory = fresh();
  try {
    const bin = path.join(directory, "bin");
    mkdirSync(bin);
    writeFileSync(path.join(bin, "go"), `#!/bin/sh\n${script}\n`, { mode: 0o755 });
    process.env.PATH = `${bin}:${process.env.PATH}`;
    expect(() =>
      buildDispatchBlocks(ENVOY_MODULE, "e".repeat(40), path.join(directory, "built"))
    ).toThrow(new RegExp(`: ${ended}$`));
  } finally {
    restore();
  }
}

test.if(process.platform === "linux")(
  "a go build that ends by a signal Bun reports by number names how it ended",
  () => expectGoBuildEnding("kill -36 $$", "go build was killed by 36")
);

test.each([
  ["a signal Bun reports by name", "kill -TERM $$", "go build was killed by SIGTERM"],
  ["exit 143, which no signal ended", "exit 143", "go build exited 143"],
])("a go build that ends by %s names how it ended", (_, script, ended) =>
  expectGoBuildEnding(script, ended)
);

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
  declares: "markdown" | "stored" | "artifact" | "none",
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
    artifact: [
      `import (\n\t"${DISPATCH}/model"\n\t"${DISPATCH}/versions"\n)`,
      "",
      `${ARTIFACT_VERSION_BLOCKS_DECLARED} {`,
      '\treturn "rendered " + artifactID + " " + stored.Text, []model.ArtifactBlock{{ID: artifactID}}, nil',
      "}",
    ],
  };
  write("internal/dispatch/docs/mutation.go", [
    "package docs",
    ...(declares === "none" ? [] : ["", ...bodies[declares]]),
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
    '\tmarkdown, blocks, read, err := docs.SkillScenariosVersionBlocks("artifact-1", "stored")',
    "\t_ = json.NewEncoder(os.Stdout).Encode([]any{markdown, blocks, read, err})",
    "}",
  ]);
  return module;
}

test("the version-blocks glue's selected forms build, and the declaring forms require VersionBlocks as they call it", () => {
  const withArtifact = runProbe(versionBlocksProbeModule("artifact"));
  expect(withArtifact.exitCode, withArtifact.stderr).toBe(0);
  expect(JSON.parse(withArtifact.stdout)).toEqual([
    "rendered artifact-1 stored",
    [{ id: "artifact-1" }],
    true,
    null,
  ]);
  for (const declares of ["markdown", "stored"] as const) {
    const called = runProbe(versionBlocksProbeModule(declares));
    expect(called.exitCode, called.stderr).toBe(0);
    expect(JSON.parse(called.stdout)).toEqual(["rendered stored", [{ id: "stored" }], true, null]);
  }

  const none = runProbe(versionBlocksProbeModule("none"));
  expect(none.exitCode, none.stderr).toBe(0);
  expect(JSON.parse(none.stdout)).toEqual(["stored", null, false, null]);

  const { declared, stored, artifact } = VERSION_BLOCKS_GLUE.forms;
  for (const form of [declared.source, stored.source, artifact.source]) {
    const mismatched = runProbe(versionBlocksProbeModule("none", form));
    expect(mismatched.exitCode).not.toBe(0);
    expect(mismatched.stderr).toContain("undefined: VersionBlocks");
  }
  const crossed = runProbe(versionBlocksProbeModule("markdown", stored.source));
  expect(crossed.exitCode).not.toBe(0);
  expect(crossed.stderr).toContain("cannot use versions.Stored");

  const storedAlone = runProbe(versionBlocksProbeModule("stored", artifact.source));
  expect(storedAlone.exitCode).not.toBe(0);
  expect(storedAlone.stderr).toContain("too many arguments in call to VersionBlocks");
});

const STUB_PACKAGES = {
  "internal/dispatch/pmdoc/pmdoc.go": [
    "package pmdoc",
    "",
    'import "errors"',
    "",
    "type Node struct{ Type string; Attrs map[string]any }",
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
  return plantedEnvoyModule({ ...STUB_PACKAGES, ...files }, fresh());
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
} as const;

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

const REMOVAL_RULE_DECLARATIONS = {
  refuseUnquotedRemoval:
    'func refuseUnquotedRemoval(document *pmdoc.Node) operationValidator { return func(tree *batchTree, op model.EditOp) error { return errors.New("judged " + op.Op + " of " + document.Type) } }',
  applyJudgedBatch:
    "func applyJudgedBatch(start *batchTree, ops []model.EditOp, judge, validate operationValidator, working stillWorking) (editBatch, error) { return editBatch{}, errors.Join(validate(start, ops[0]), judge(start, ops[0]), working()) }",
} as const;

function removalRuleModule(...names: (keyof typeof REMOVAL_RULE_DECLARATIONS)[]): string {
  return plantedModule({
    "internal/dispatch/docs/edits.go": [
      "package docs",
      "",
      `import (\n\t"errors"\n\n\t"${DISPATCH}/model"\n\t"${DISPATCH}/pmdoc"\n)`,
      "",
      "var _ = errors.Join",
      "",
      "type batchTree struct{ node *pmdoc.Node }",
      "",
      "type editBatch struct{}",
      "",
      "type operationValidator func(*batchTree, model.EditOp) error",
      "",
      "type stillWorking func() error",
      "",
      "func notInTransaction() error { return nil }",
      "",
      "func skillScenariosBatch(*batchTree, []model.EditOp) (editBatch, error) { return editBatch{}, nil }",
      ...names.map((name) => REMOVAL_RULE_DECLARATIONS[name]),
    ],
    "internal/dispatch/docs/probe.go": [
      "package docs",
      "",
      `import (\n\t"${DISPATCH}/model"\n\t"${DISPATCH}/pmdoc"\n)`,
      "",
      ...ERROR_TEXT_HELPER,
      "",
      "func Probe() []any {",
      '\t_, err := skillScenariosJudgedBatch(&batchTree{node: &pmdoc.Node{Type: "doc"}}, []model.EditOp{{Op: "delete"}})',
      "\treturn []any{text(err), SkillScenariosRemovalRule}",
      "}",
    ],
  });
}

test("the removal-rule glue calls the server's own rule where the docs package declares it, and refuses half of it", () => {
  const commit = "b".repeat(40);
  const { declared, undeclared } = REMOVAL_RULE_GLUE.forms;
  const withRule = removalRuleModule("refuseUnquotedRemoval", "applyJudgedBatch");
  const without = removalRuleModule();
  for (const [module, source, answered] of [
    [withRule, declared.source, ["judged delete of doc", true]],
    [without, undeclared.source, ["", false]],
  ] as const) {
    expect(removalRuleGlue(module, commit)).toBe(source);
    const called = runProbe(probedModule(module, [[REMOVAL_RULE_GLUE.placed, source]], "docs"));
    expect(called.exitCode, called.stderr).toBe(0);
    expect(JSON.parse(called.stdout)).toEqual(answered);
  }
  expect(() => removalRuleGlue(removalRuleModule("refuseUnquotedRemoval"), commit)).toThrow(
    "no one form of its removal-rule glue matches"
  );
});

const BLOCK_ID_DECLARATIONS = {
  Attrs: "type Attrs struct {\n\tid string\n}",
  "Node.ID": "func (n *Node) ID() string { return n.Attrs.id }",
  "Node.SetID": "func (n *Node) SetID(id string) { n.Attrs.id = id }",
} as const;

const BLOCK_ID_PACKAGES = {
  map: {
    "internal/dispatch/pmdoc/pmdoc.go": [
      "package pmdoc",
      'const BlockIDAttr = "blockId"',
      "type Attrs map[string]any",
      "type Node struct{ Attrs Attrs }",
      "func sample() *Node { return &Node{Attrs: Attrs{}} }",
    ],
  },
  struct: {
    "internal/dispatch/pmdoc/pmdoc.go": [
      "package pmdoc",
      "type Node struct{ Attrs Attrs }",
      "func sample() *Node { return &Node{} }",
      ...Object.values(BLOCK_ID_DECLARATIONS),
    ],
  },
  aliased: {
    "internal/dispatch/doctree/doctree.go": [
      "package doctree",
      "type Node struct{ Attrs Attrs }",
      ...Object.values(BLOCK_ID_DECLARATIONS),
    ],
    "internal/dispatch/pmdoc/pmdoc.go": [
      "package pmdoc",
      `import "${DISPATCH}/doctree"`,
      "type (\n\tAttrs = doctree.Attrs\n\tNode = doctree.Node\n)",
      "func sample() *Node { return &Node{} }",
    ],
  },
} as const;

test("the block-id glue reads and sets an id on each form of the block type, and refuses a struct without its methods", () => {
  const commit = "c".repeat(40);
  const probe = {
    "internal/dispatch/pmdoc/probe.go": [
      "package pmdoc",
      "func Probe() string {",
      "\tnode := sample()",
      '\tSkillScenariosSetBlockID(node, "b-one")',
      "\treturn SkillScenariosBlockID(node)",
      "}",
    ],
  };
  for (const form of ["map", "struct", "aliased"] as const) {
    const module = plantedModule({ ...BLOCK_ID_PACKAGES[form], ...probe });
    const source = blockIdGlue(module, commit);
    expect(source).toBe(BLOCK_ID_GLUE.forms[form].source);
    const called = runProbe(probedModule(module, [[BLOCK_ID_GLUE.placed, source]], "pmdoc"));
    expect(called.exitCode, called.stderr).toBe(0);
    expect(JSON.parse(called.stdout)).toBe("b-one");
  }
  const without = plantedModule({
    "internal/dispatch/pmdoc/pmdoc.go": ["package pmdoc", BLOCK_ID_DECLARATIONS.Attrs],
  });
  expect(() => blockIdGlue(without, commit)).toThrow(
    "no one form of its block-id glue matches what"
  );
});

const READ_BACK_DECLARATIONS = {
  "editBatch.readBack":
    'func (b editBatch) readBack(written pmdoc.ValidDocument) (string, error) { return "read back " + written.Text, nil }',
  "editBatch.readBackOffsets":
    'func (b editBatch) readBack(written *pmdoc.Node, markdown string, offsets []pmdoc.BlockOffset) string { reads++; return fmt.Sprintf("read back %s / %s / %d", written.Type, markdown, len(offsets)) }',
  "EditOutcome.Written": "Written string",
} as const;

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
  expect(selectParserBuild(ENVOY_MODULE, commit).forms.admittedCallerGlue).toBeNull();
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
  expect(selectParserBuild(ENVOY_MODULE, commit).forms.preparedUploadGlue).toBeNull();
  expect(preparedUploadGlue(module(prepare, read), commit)).toBe(declared.source);
  expect(preparedUploadGlue(module(), commit)).toBe(undeclared.source);
  for (const declarations of [[other, read], [prepare]]) {
    expect(() => preparedUploadGlue(module(...declarations), commit)).toThrow(
      `declares of prepareArtifactUpload, readPreparedArtifactUpload: ${declarations.join("; ")}`
    );
  }
});

const UPLOAD_RECOVERY_DECLARATIONS = {
  withRecovery:
    'func (s *Server) UploadArtifactFor(w http.ResponseWriter, r *http.Request, target ArtifactTarget, recovery RecoveryHandle[UploadRecovery]) { _, _ = w.Write([]byte("with recovery")) }',
  withoutRecovery:
    'func (s *Server) UploadArtifactFor(w http.ResponseWriter, r *http.Request, target ArtifactTarget) { _, _ = w.Write([]byte("without recovery")) }',
  kitsWithRecovery:
    'func (s *Server) UploadArtifactFor(w http.ResponseWriter, r *http.Request, target core.ArtifactTarget, recovery core.RecoveryHandle[core.UploadRecovery]) { _, _ = w.Write([]byte("documents with recovery")) }',
  kitsWithoutRecovery:
    'func (s *Server) UploadArtifactFor(w http.ResponseWriter, r *http.Request, target core.ArtifactTarget) { _, _ = w.Write([]byte("documents without recovery")) }',
  other:
    'func (s *Server) UploadArtifactFor(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("other")) }',
} as const;

function uploadRecoveryModule(declaration: keyof typeof UPLOAD_RECOVERY_DECLARATIONS): string {
  const kits = declaration === "kitsWithRecovery" || declaration === "kitsWithoutRecovery";
  return plantedModule({
    "internal/dispatch/api/core/artifacts.go": [
      "package core",
      "",
      ...(kits ? [] : ['import "net/http"', ""]),
      "type Server struct{}",
      "type ArtifactTarget struct{}",
      "type UploadRecovery struct{}",
      "type RecoveryHandle[T any] struct{}",
      ...(kits ? [] : ["", UPLOAD_RECOVERY_DECLARATIONS[declaration]]),
    ],
    ...(kits
      ? {
          "internal/dispatch/api/core/documentkit/artifacts.go": ["package documentkit"],
          "internal/dispatch/api/documents/artifacts.go": [
            "package documents",
            "",
            `import (\n\t"net/http"\n\n\t"${DISPATCH}/api/core"\n)`,
            "",
            "type Server struct{ *core.Server }",
            "",
            UPLOAD_RECOVERY_DECLARATIONS[declaration],
          ],
        }
      : {}),
    "internal/dispatch/api/probe.go": [
      "package api",
      "",
      `import (\n\t"net/http"\n\t"net/http/httptest"\n\n\t"${DISPATCH}/api/core"\n)`,
      "",
      "type server struct{ *core.Server }",
      "",
      "func skillScenariosServer() *server { return &server{Server: &core.Server{}} }",
      "",
      "func Probe() string {",
      "\tanswer := httptest.NewRecorder()",
      '\tskillScenariosUploadArtifactFor(answer, httptest.NewRequest(http.MethodPost, "/api/v1", nil))',
      "\treturn answer.Body.String()",
      "}",
    ],
  });
}

test("the upload-recovery glue selects a buildable form for each signature of the split API's upload handler, and refuses another", () => {
  const commit = "6".repeat(40);
  const { withRecovery, withoutRecovery, kitsWithRecovery, kitsWithoutRecovery } =
    UPLOAD_RECOVERY_GLUE.forms;
  expect(selectParserBuild(ENVOY_MODULE, commit).forms.uploadRecoveryGlue).toBe(
    kitsWithRecovery.source
  );
  const other = uploadRecoveryModule("other");
  expect(() => uploadRecoveryGlue(other, commit)).toThrow(
    `dispatch-blocks.go does not build against ${other} at ${commit}: no one form of its upload-recovery glue matches what ${path.join(other, "internal/dispatch/api/core")} declares of UploadArtifactFor: ${UPLOAD_RECOVERY_DECLARATIONS.other}`
  );
  const probe = (module: string, source: string) =>
    runProbe(probedModule(module, [[UPLOAD_RECOVERY_GLUE.placed, source]], "api"));
  for (const [declaration, source, answered] of [
    ["withRecovery", withRecovery.source, "with recovery"],
    ["withoutRecovery", withoutRecovery.source, "without recovery"],
    ["kitsWithRecovery", kitsWithRecovery.source, "documents with recovery"],
    ["kitsWithoutRecovery", kitsWithoutRecovery.source, "documents without recovery"],
  ] as const) {
    const module = uploadRecoveryModule(declaration);
    expect(uploadRecoveryGlue(module, commit)).toBe(source);
    const called = probe(module, source);
    expect(called.exitCode, called.stderr).toBe(0);
    expect(JSON.parse(called.stdout)).toBe(answered);
  }
  const mismatched = probe(uploadRecoveryModule("withRecovery"), withoutRecovery.source);
  expect(mismatched.exitCode).not.toBe(0);
  expect(mismatched.stderr).toContain("not enough arguments in call");
});

test("the split parser decodes typed request bodies in both API packages", () => {
  expect(built.glue).toBe("WriteHandlerError(w, r, err)");
  const parser = built.under(caseBlockSchema(JSON.parse(built.embeddedSchema())).staged);
  for (const [route, body, invalid] of [
    ["POST /api/v1/issues", '{"project":"example"}', '{"project":42}'],
    ["POST /api/v1/issues/{key}/claim", '{"force":true}', '{"force":42}'],
  ] as const) {
    expect(parser.readBody(route, body)).toEqual({ refusal: undefined, untyped: false });
    expect(parser.readBody(route, invalid)).toMatchObject({
      refusal: { status: 400, body: { code: "INVALID_JSON" } },
      untyped: false,
    });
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
