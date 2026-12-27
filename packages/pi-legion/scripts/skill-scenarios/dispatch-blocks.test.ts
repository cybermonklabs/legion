import { expect, test } from "bun:test";
import {
  chmodSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  rmSync,
  statSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { goOutputSync } from "@legion/test-fixtures/go-command";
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
import {
  BUILD_ENVIRONMENT,
  envoyImportPrefix,
  templateEnvoyImportPrefix,
} from "./dispatch-blocks-environment";
import {
  DOCUMENT_TEXT_GLUE,
  documentTextGlue,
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
import { parserCheckoutKey, repositoryParser } from "./dispatch-fixtures";
import { PARSER_BUILD, rowWithLimit, VCS_COMMAND } from "./test-limit";

const fresh = temporaryDirectories("skill-scenarios-dispatch-blocks");

const DISPATCH = "github.com/sjawhar/envoy/internal/dispatch";
const GO_MOD = ["module github.com/sjawhar/envoy", "", "go 1.27.3"];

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

for (const layout of ["nested", "root"] as const) {
  test(`Go import prefixes decode the selected ${layout} module path and refuse control bytes`, () => {
    const root = fresh();
    const envoy = path.join(root, "packages/envoy");
    const module = layout === "nested" ? envoy : root;
    mkdirSync(envoy, { recursive: true });
    const metadata = path.join(module, "go.mod");
    const selectedPrefix =
      layout === "nested" ? "example.test/selected" : "example.test/selected/packages/envoy";
    writeFileSync(metadata, 'module "example.test/selected"\n\ngo 1.24.0\n');
    expect(envoyImportPrefix(envoy)).toBe(selectedPrefix);
    expect(templateEnvoyImportPrefix(root)).toBe(selectedPrefix);
    for (const control of ["\0", "\t", "\n", "\r", "\x1b", "\x7f", "\x85"]) {
      writeFileSync(
        metadata,
        `module ${JSON.stringify(`example.test/selected${control}injected`)}\n\ngo 1.24.0\n`
      );
      expect(() => envoyImportPrefix(envoy)).toThrow(/^Go module Path contains control bytes$/);
      expect(() => templateEnvoyImportPrefix(root)).toThrow(
        /^Go module Path contains control bytes$/
      );
    }
  });
}

const ORACLE_LAYOUTS = [
  {
    name: "old module",
    modulePath: ["github.com", "sjawhar", "envoy"].join("/"),
    moduleDirectory: "packages/envoy",
    packagePrefix: ["github.com", "sjawhar", "envoy"].join("/"),
  },
  {
    name: "root module",
    modulePath: "github.com/cybermonklabs/legion",
    moduleDirectory: ".",
    packagePrefix: "github.com/cybermonklabs/legion/packages/envoy",
  },
  {
    name: "differently named root module",
    modulePath: "example.invalid/parser-layout",
    moduleDirectory: ".",
    packagePrefix: "example.invalid/parser-layout/packages/envoy",
  },
] as const;

for (const layout of ORACLE_LAYOUTS) {
  for (const form of ["attributes", "nodes"] as const) {
    test(`ask-oracle overlays compile the selected ${layout.name} with ${form}`, () => {
      const root = fresh();
      const envoy = path.join(root, "packages/envoy");
      const module = path.join(root, layout.moduleDirectory);
      const dispatch = `${layout.packagePrefix}/internal/dispatch`;
      plantedModule(
        {
          "internal/dispatch/pmdoc/oracle.go": [
            "package pmdoc",
            "",
            'const BlockIDAttr = "id"',
            'func ParseRendering(markdown string) (*Node, error) { return &Node{Type: "ask", Attrs: map[string]any{BlockIDAttr: "a-selected", "markdown": markdown, "state": "open"}}, nil }',
            "func Walk(node *Node, visit func(*Node) bool) { visit(node) }",
            "func (node *Node) ID() string { return node.Attrs[BlockIDAttr].(string) }",
          ],
          "internal/dispatch/model/oracle.go": ["package model", "type Ask struct{ State string }"],
          "internal/dispatch/docs/oracle.go": [
            "package docs",
            "",
            `import (\n\t"${dispatch}/model"\n\t"${dispatch}/pmdoc"\n)`,
            ...(form === "nodes"
              ? [
                  "func keptAskState(ask model.Ask, copied string) func(*pmdoc.Node) bool {",
                  '\treturn func(node *pmdoc.Node) bool { node.Attrs["state"] = ask.State + "|" + copied; return true }',
                  "}",
                  "func servedAskTree(tree *pmdoc.Node, kept bool) (*pmdoc.Node, bool) {",
                  '\treturn &pmdoc.Node{Type: "served", Attrs: tree.Attrs}, true',
                  "}",
                ]
              : [
                  "func setAskServerAttributes(node *pmdoc.Node, ask model.Ask, copied string, kept bool) (changed, answered bool) {",
                  '\tnode.Attrs["state"] = ask.State + "|" + copied; return true, true',
                  "}",
                ]),
            "func documentBlocks(tree *pmdoc.Node) (string, []string, error) {",
            `\treturn ${JSON.stringify(`${layout.name}/${form}:`)} + tree.Type + ":" + tree.Attrs["markdown"].(string) + "|" + tree.Attrs["state"].(string), []string{tree.Type}, nil`,
            "}",
          ],
        },
        envoy
      );
      if (module !== envoy) {
        mkdirSync(module, { recursive: true });
        rmSync(path.join(envoy, "go.mod"));
      }
      writeFileSync(
        path.join(module, "go.mod"),
        [`module ${layout.modulePath}`, ...GO_MOD.slice(1), ""].join("\n")
      );
      const restore = captureEnvironment(["GOWORK", "GOTOOLCHAIN", "GOPROXY", "GOSUMDB"]);
      try {
        process.env.GOWORK = "off";
        process.env.GOTOOLCHAIN = "local";
        process.env.GOPROXY = "off";
        process.env.GOSUMDB = "off";
        const oracle = buildAskOracle(envoy, path.join(fresh(), "ask-oracle"), form);
        const identity = goOutputSync(["version", "-m", oracle], { cwd: root });
        expect(identity).toContain(`\tpath\t${layout.packagePrefix}/cmd/ask-oracle\n`);
        const called = Bun.spawnSync([oracle], {
          env: { PATH: process.env.PATH },
          stdin: new TextEncoder().encode(
            JSON.stringify({
              Markdown: "selected tree",
              ID: "a-selected",
              Copied: "source.md",
              Ask: { State: "answered" },
            })
          ),
          stdout: "pipe",
          stderr: "pipe",
        });
        expect(called.exitCode, called.stderr.toString()).toBe(0);
        const answer = JSON.parse(called.stdout.toString());
        expect(answer.markdown).toBe(`${layout.name}/${form}:ask:selected tree|answered|source.md`);
        expect(answer.blocks).toEqual(["ask"]);
        if (form === "nodes")
          expect(answer.read.markdown).toBe(
            `${layout.name}/${form}:served:selected tree|answered|source.md`
          );
        else expect(answer).not.toHaveProperty("read");
        const wrong = Bun.spawnSync([oracle], {
          env: { PATH: process.env.PATH },
          stdin: new TextEncoder().encode("{"),
          stdout: "pipe",
          stderr: "pipe",
        });
        expect(wrong.exitCode).not.toBe(0);
        expect(wrong.stdout.toString()).toBe("");
        expect(() =>
          buildAskOracle(
            envoy,
            path.join(fresh(), "wrong-ask-oracle"),
            form === "nodes" ? "attributes" : "nodes"
          )
        ).toThrow(
          form === "nodes" ? "undefined: setAskServerAttributes" : "undefined: keptAskState"
        );
      } finally {
        restore();
      }
    }, 5_000);
  }
}

const PINNED_SERVED_COMMIT = "36267ca7f326fe9dc622d65c27a76e24c028df27";

const BUN_CHECKOUT = path.resolve(import.meta.dir, "../../../../bazel/tools/bun-checkout.sh");

function servedShellFixture() {
  const directory = fresh();
  const checkout = path.join(directory, "checkout");
  const plugin = path.join(checkout, "packages/pi-legion");
  const scripts = path.join(plugin, "scripts/skill-scenarios");
  const install = path.join(directory, "install");
  const installed = path.join(install, "packages/pi-legion/node_modules/layout-probe");
  mkdirSync(scripts, { recursive: true });
  mkdirSync(installed, { recursive: true });
  writeFileSync(path.join(plugin, "package.json"), '{"type":"module"}\n');
  writeFileSync(
    path.join(installed, "package.json"),
    '{"name":"layout-probe","type":"module","exports":"./index.js"}\n'
  );
  writeFileSync(
    path.join(installed, "index.js"),
    [
      "export function build(source, binary) {",
      '  const result = Bun.spawnSync(["go", "build", "-trimpath", "-buildvcs=false", "-o", binary, "./cmd/layout-probe"], {',
      '    cwd: source + "/packages/envoy",',
      '    stdin: "ignore", stdout: "inherit", stderr: "inherit",',
      "  });",
      "  if (result.exitCode !== 0) process.exit(result.exitCode);",
      "}",
      "",
    ].join("\n")
  );
  writeFileSync(
    path.join(scripts, "served-parsers.ts"),
    [
      'import path from "node:path";',
      'import { build } from "layout-probe";',
      "const [out, ...entries] = process.argv.slice(2);",
      "for (const entry of entries) {",
      '  const [name, source] = entry.split("=");',
      "  build(source, path.join(out, name));",
      "}",
      "",
    ].join("\n")
  );
  const archive = path.join(install, "install.tar");
  const archived = spawnWithin(
    { part: "archiving the shell fixture's declared Bun member", boundMs: 60_000 },
    ["tar", "-cf", archive, "-C", install, "packages/pi-legion/node_modules"],
    { env: { PATH: process.env.PATH } }
  );
  expect(archived.exitCode, archived.stderr.toString()).toBe(0);
  writeFileSync(path.join(install, "members.txt"), "packages/pi-legion/node_modules\n");
  writeFileSync(path.join(install, "workspaces.txt"), "packages/pi-legion\n");
  const proxy = path.join(directory, "proxy");
  mkdirSync(proxy);
  const go = Bun.which("go");
  if (go === null) throw new Error("the served parser fixture needs Go");
  return {
    checkout,
    run(...entries: string[]) {
      const listing = path.join(directory, "files");
      writeFileSync(listing, `${readdirSync(checkout).join("\n")}\n`);
      return spawnWithin(
        { part: "running the served parser shell fixture", boundMs: 60_000 },
        [
          "bash",
          path.join(import.meta.dir, "served-parsers.sh"),
          process.execPath,
          BUN_CHECKOUT,
          archive,
          go,
          proxy,
          "out",
          listing,
          ...entries,
        ],
        { cwd: checkout, env: { PATH: process.env.PATH } }
      );
    },
  };
}

function plantedShellModule(directory: string, modulePath: string, identity: string): void {
  const main = path.join(directory, "cmd/layout-probe");
  mkdirSync(main, { recursive: true });
  writeFileSync(
    path.join(directory, "go.mod"),
    [`module ${modulePath}`, ...GO_MOD.slice(1), ""].join("\n")
  );
  writeFileSync(path.join(directory, "go.sum"), "");
  writeFileSync(
    path.join(main, "main.go"),
    ["package main", `func main() { println(${JSON.stringify(identity)}) }`, ""].join("\n")
  );
}

for (const layout of [
  {
    name: "old workspace",
    moduleDirectory: "packages/envoy",
    modulePath: "example.invalid/old-envoy",
    packagePath: "example.invalid/old-envoy/cmd/layout-probe",
  },
  {
    name: "root module",
    moduleDirectory: ".",
    modulePath: "example.invalid/root",
    packagePath: "example.invalid/root/packages/envoy/cmd/layout-probe",
  },
] as const) {
  test(`the served parser repository action builds the ${layout.name}`, () => {
    const fixture = servedShellFixture();
    const envoy = path.join(fixture.checkout, "packages/envoy");
    plantedShellModule(envoy, layout.modulePath, layout.name);
    if (layout.moduleDirectory === ".") {
      rmSync(path.join(envoy, "go.mod"));
      writeFileSync(
        path.join(fixture.checkout, "go.mod"),
        [`module ${layout.modulePath}`, ...GO_MOD.slice(1), ""].join("\n")
      );
    } else {
      writeFileSync(
        path.join(fixture.checkout, "go.work"),
        [...GO_MOD.slice(2), "", "use ./packages/envoy", ""].join("\n")
      );
    }
    const result = fixture.run("repository");
    expect(result.exitCode, result.stderr.toString()).toBe(0);
    const binary = path.join(fixture.checkout, "out/repository");
    const identity = goOutputSync(["version", "-m", binary], { cwd: fixture.checkout });
    expect(identity).toContain(`\tpath\t${layout.packagePath}\n`);
    const called = spawnWithin(
      { part: "running the selected layout's Go binary", boundMs: 60_000 },
      [binary],
      { env: { PATH: process.env.PATH } }
    );
    expect(called.exitCode, called.stderr.toString()).toBe(0);
    expect(called.stdout.toString()).toBe("");
    expect(called.stderr.toString()).toBe(`${layout.name}\n`);
  });
}

test("the served parser repository action refuses a present broken workspace", () => {
  const fixture = servedShellFixture();
  plantedShellModule(
    path.join(fixture.checkout, "packages/envoy"),
    "example.invalid/old-envoy",
    "old workspace"
  );
  writeFileSync(
    path.join(fixture.checkout, "go.work"),
    [...GO_MOD.slice(2), "", "use ./missing-module", ""].join("\n")
  );
  const result = fixture.run("repository");
  expect(result.exitCode).toBe(1);
  expect(readdirSync(path.join(fixture.checkout, "out"))).toEqual([]);
});

test("the served parser action builds matching historical module bytes without a workspace", () => {
  const fixture = servedShellFixture();
  const source = path.join(fresh(), "source");
  const envoy = path.join(source, "packages/envoy");
  plantedShellModule(envoy, "example.invalid/served-envoy", "served module");
  const pinned = fresh();
  for (const file of ["go.mod", "go.sum"])
    writeFileSync(path.join(pinned, file), readFileSync(path.join(envoy, file)));
  writeFileSync(
    path.join(fixture.checkout, "go.work"),
    [...GO_MOD.slice(2), "", "use ./missing-module", ""].join("\n")
  );
  const result = fixture.run(`${PINNED_SERVED_COMMIT}=${source}=${pinned}`);
  expect(result.exitCode, result.stderr.toString()).toBe(0);
  const binary = path.join(fixture.checkout, "out", PINNED_SERVED_COMMIT);
  const called = spawnWithin(
    { part: "running the selected served module's Go binary", boundMs: 60_000 },
    [binary],
    { env: { PATH: process.env.PATH } }
  );
  expect(called.exitCode, called.stderr.toString()).toBe(0);
  expect(called.stderr.toString()).toBe("served module\n");
});

for (const mismatched of ["go.mod", "go.sum"]) {
  test(`served parser builds refuse changed historical ${mismatched} bytes`, () => {
    const fixture = servedShellFixture();
    const source = path.join(fresh(), "source");
    const envoy = path.join(source, "packages/envoy");
    plantedShellModule(envoy, "example.invalid/served-envoy", "served module");
    const pinned = fresh();
    for (const file of ["go.mod", "go.sum"])
      writeFileSync(path.join(pinned, file), readFileSync(path.join(envoy, file)));
    writeFileSync(
      path.join(pinned, mismatched),
      `${readFileSync(path.join(envoy, mismatched), "utf8")}\n`
    );
    const result = fixture.run(`${PINNED_SERVED_COMMIT}=${source}=${pinned}`);
    expect(result.exitCode).toBe(1);
    expect(result.stdout.toString()).toBe("");
    expect(readdirSync(path.join(fixture.checkout, "out"))).toEqual([]);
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

function plantedModule(
  files: Readonly<Record<string, readonly string[]>>,
  module = fresh()
): string {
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
