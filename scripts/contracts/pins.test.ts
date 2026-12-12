import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join, resolve } from "node:path";
import {
  FIXTURE_REGISTER,
  loadRegister,
} from "../../packages/contracts/scripts/contracts-register";
import { edit, fixtureSuite, write } from "./fixture";
import { goModPins, goPinProblem, pinProblem } from "./pins";
import { spawn } from "./spawn";

// Each generator's pin (docs/contracts.md, "Generators and their versions"). The Go pins are read
// from what `go mod edit -json` prints for a go.mod, whose captures beside this file are the
// parser's fixtures: testdata/pins-*.mod, and the JSON go 1.27.3 printed for each
// (`GOWORK=off go mod edit -json pins-<name>.mod`). The first rows hold that the pins read from
// what the go on this host prints are the pins read from each capture: builds of one go version
// print the JSON differently (one prints `"Exclude": null` for a list another omits), so the
// bytes are no test of the pins. The next rows read the captures, and the rows through the
// command plant each .mod as the pin of a fixture tree's step (scripts/contracts/fixture.ts).

const testdata = join(import.meta.dir, "testdata");
const capture = (name: string) => readFileSync(join(testdata, `${name}.json`), "utf8");
const goMod = (name: string) => readFileSync(join(testdata, `${name}.mod`), "utf8");

const suite = fixtureSuite("contracts-pins");

const OAPI_MODULE = "github.com/oapi-codegen/oapi-codegen/v2";
const OAPI_TOOL = `${OAPI_MODULE}/cmd/oapi-codegen`;

describe("the go mod edit -json captures", () => {
  for (const name of ["pins-single", "pins-block", "pins-not-required"]) {
    test(`go mod edit -json prints for ${name}.mod the pins ${name}.json holds`, () => {
      const done = Bun.spawnSync({
        cmd: ["go", "mod", "edit", "-json", `${name}.mod`],
        cwd: testdata,
        env: { ...suite.environment, GOWORK: "off" },
        stdout: "pipe",
        stderr: "pipe",
      });
      expect(done.stderr.toString()).toBe("");
      expect(done.exitCode).toBe(0);
      expect(goModPins(done.stdout.toString())).toEqual(goModPins(capture(name)));
    });
  }
});

// A Go tool is pinned by its `tool` directive and a `require` of its module, a Go library by
// a `require` alone, each by its exact path, in the single-line and the block form alike; a
// `replace` or an `exclude` pins nothing.
describe("the Go pins each capture holds", () => {
  const rows: [string, string, "go-library" | "go-tool", string, string | undefined][] = [
    ["a single-line tool and require", "pins-single", "go-tool", OAPI_TOOL, undefined],
    ["a block tool and require", "pins-block", "go-tool", OAPI_TOOL, undefined],
    [
      "a second tool of a block",
      "pins-block",
      "go-tool",
      "example.invalid/other/cmd/tool",
      undefined,
    ],
    ["a single-line require of a library", "pins-single", "go-library", OAPI_MODULE, undefined],
    [
      "a block require of a library",
      "pins-block",
      "go-library",
      "example.invalid/other",
      undefined,
    ],
    [
      "a library only a replace names",
      "pins-not-required",
      "go-library",
      OAPI_MODULE,
      `${OAPI_MODULE} is not required in the pin`,
    ],
    [
      "a library only an exclude names",
      "pins-not-required",
      "go-library",
      "github.com/swaggest/openapi-go",
      "github.com/swaggest/openapi-go is not required in the pin",
    ],
    [
      "a tool only a replace names",
      "pins-not-required",
      "go-tool",
      OAPI_TOOL,
      `${OAPI_TOOL} has no tool directive in the pin`,
    ],
    [
      "a library that only starts a required path",
      "pins-single",
      "go-library",
      "github.com/oapi-codegen/oapi-codegen",
      "github.com/oapi-codegen/oapi-codegen is not required in the pin",
    ],
    [
      "a tool that only starts a tool's path",
      "pins-block",
      "go-tool",
      `${OAPI_MODULE}/cmd/oapi`,
      `${OAPI_MODULE}/cmd/oapi has no tool directive in the pin`,
    ],
    [
      "a tool whose path a tool directive only starts",
      "pins-block",
      "go-tool",
      `${OAPI_TOOL}/v3`,
      `${OAPI_TOOL}/v3 has no tool directive in the pin`,
    ],
  ];
  for (const [name, file, kind, module, problem] of rows) {
    test(`${problem === undefined ? "accepts" : "refuses"} ${name} (${file})`, () => {
      expect(goPinProblem(goModPins(capture(file)), kind, module, "the pin")).toBe(problem);
    });
  }

  test("refuses a tool whose module no require names", () => {
    const pins = goModPins(
      JSON.stringify({ Module: { Path: "example.invalid/x" }, Tool: [{ Path: OAPI_TOOL }] })
    );
    expect(goPinProblem(pins, "go-tool", OAPI_TOOL, "the pin")).toBe(
      `${OAPI_TOOL} has a tool directive in the pin, and no require of its module`
    );
  });
});

describe("bun run contracts:check", () => {
  // A pin names a module by its path, never by a pattern of it. The derive step writes no Go, so
  // the Go-from-TypeScript rule says nothing here, and go reads no gomod/pin.mod.
  const npmGenerator =
    "generator: {kind: npm, package: openapi-typescript, pin: packages/contracts/package.json}";
  const goLibrary = (module: string) =>
    `generator: {kind: go-library, module: "${module}", pin: gomod/pin.mod}`;
  const goTool = (module: string) => `generator: {kind: go-tool, module: "${module}"}`;

  test("fails on an npm generator pinned with a range", () => {
    const root = suite.copy();
    edit(root, "packages/contracts/package.json", '"7.13.0"', '"^7.13.0"');
    const done = suite.run(root, ["--check"]);
    expect(done.exitCode).not.toBe(0);
    expect(done.stderr).toContain("openapi-typescript");
    expect(done.stderr).toContain("^7.13.0");
  }, 120_000);

  test("fails naming a malformed npm pin and still reports another step's pin problem", () => {
    const root = suite.copy();
    write(root, "pins/package.json", "{");
    edit(
      root,
      "contracts/register/fixture-doc.yaml",
      "pin: packages/contracts/package.json",
      "pin: pins/package.json"
    );
    edit(root, "contracts/register/fixture-doc.yaml", "module: fixturelib,", "module: missinglib,");
    const done = suite.run(root, ["--check"]);
    expect(done.exitCode).not.toBe(0);
    expect(done.stderr).toContain("cannot read npm pin pins/package.json");
    expect(done.stderr).toContain("missinglib is not required in gomod/go.mod");
  }, 120_000);

  // Each package an npm generator's `with` names is pinned in its package.json as its package is.
  const manifest = (versions: Record<string, string>) =>
    `${JSON.stringify({ name: "fixture-contracts", devDependencies: { "openapi-typescript": "7.13.0", ...versions } }, null, 2)}\n`;
  const withPins: [string, Record<string, string>, string | undefined][] = [
    [
      "passes on a package its with names at an exact version",
      { "ajv-formats": "3.0.1" },
      undefined,
    ],
    [
      "fails on a package its with names pinned with a range",
      { "ajv-formats": "^3.0.1" },
      "ajv-formats is pinned as ^3.0.1 in packages/contracts/package.json, not an exact version",
    ],
    [
      "fails on a package its with names that its pin does not hold",
      {},
      "ajv-formats is not in packages/contracts/package.json",
    ],
  ];
  for (const [name, versions, problem] of withPins) {
    test(name, () => {
      const root = suite.copy();
      edit(
        root,
        "contracts/register/fixture-doc.yaml",
        "package: openapi-typescript,",
        "package: openapi-typescript, with: [ajv-formats],"
      );
      write(root, "packages/contracts/package.json", manifest(versions));
      const done = suite.run(root, ["--check"]);
      if (problem === undefined) {
        expect(done.stderr).toBe("");
        expect(done.exitCode).toBe(0);
      } else {
        expect(done.exitCode).not.toBe(0);
        expect(done.stderr).toContain(`fixture-doc: step derive-fixture: ${problem}`);
      }
    }, 120_000);
  }

  test("fails on a step that writes Go from TypeScript without gen-go.ts", () => {
    const root = suite.copy();
    edit(
      root,
      "contracts/register/fixture-consts.yaml",
      "generator: {kind: script, script: packages/contracts/scripts/gen-go.ts}",
      "generator: {kind: npm, package: openapi-typescript, pin: packages/contracts/package.json}"
    );
    const done = suite.run(root, ["--check"]);
    expect(done.exitCode).not.toBe(0);
    expect(done.stderr).toContain("gomod/consts/generated.go");
    expect(done.stderr).toContain("writes Go from TypeScript");
  }, 120_000);

  test("fails on a gen-go.ts Go output that names no child that ends it", () => {
    const root = suite.copy();
    edit(root, "contracts/register/fixture-consts.yaml", ", exception: {child: events}", "");
    const done = suite.run(root, ["--check"]);
    expect(done.exitCode).not.toBe(0);
    expect(done.stderr).toContain("gomod/consts/generated.go");
    expect(done.stderr).toContain("writes Go from TypeScript");
  }, 120_000);

  test("fails on a Go library whose module is required only as a pattern of it would read", () => {
    const root = suite.copy();
    edit(
      root,
      "contracts/register/fixture-doc.yaml",
      npmGenerator,
      goLibrary("github.com/a+b/lib")
    );
    write(root, "gomod/pin.mod", "module fixturepin\n\nrequire github.com/aab/lib v1.0.0\n");
    const done = suite.run(root, ["--check"]);
    expect(done.exitCode).not.toBe(0);
    expect(done.stderr).toContain("github.com/a+b/lib is not required in gomod/pin.mod");
  }, 120_000);

  test("passes on a Go library its pin requires by its exact path", () => {
    const root = suite.copy();
    edit(
      root,
      "contracts/register/fixture-doc.yaml",
      npmGenerator,
      goLibrary("github.com/a+b/lib")
    );
    write(root, "gomod/pin.mod", "module fixturepin\n\nrequire github.com/a+b/lib v1.0.0\n");
    const done = suite.run(root, ["--check"]);
    expect(done.stderr).toBe("");
    expect(done.exitCode).toBe(0);
  }, 120_000);

  // A Go tool is pinned by a tool directive of its whole path: the start of a longer tool's path
  // is another tool.
  test("fails on a Go tool whose path only starts the tool tools/go.mod names", () => {
    const root = suite.copy();
    edit(root, "contracts/register/fixture-doc.yaml", npmGenerator, goTool("github.com/x/gen"));
    write(
      root,
      "tools/go.mod",
      "module fixturetools\n\ngo 1.22\n\ntool github.com/x/gen/v2/cmd/gen\n\nrequire github.com/x/gen/v2 v2.0.0\n"
    );
    const done = suite.run(root, ["--check"]);
    expect(done.exitCode).not.toBe(0);
    expect(done.stderr).toContain("github.com/x/gen has no tool directive in tools/go.mod");
  }, 120_000);

  // Through the command, each capture's go.mod is the pin a step names, as tools/go.mod for
  // a tool and as gomod/pin.mod for a library.
  const pinned: [string, string, string, string | undefined][] = [
    ["a tool of a block tool directive", "pins-block", goTool(OAPI_TOOL), undefined],
    ["a tool of a single-line tool directive", "pins-single", goTool(OAPI_TOOL), undefined],
    [
      "a library of a block require, by its exact path",
      "pins-block",
      goLibrary(OAPI_MODULE),
      undefined,
    ],
    [
      "a library only a replace names",
      "pins-not-required",
      goLibrary(OAPI_MODULE),
      `${OAPI_MODULE} is not required in gomod/pin.mod`,
    ],
    [
      "a library only an exclude names",
      "pins-not-required",
      goLibrary("github.com/swaggest/openapi-go"),
      "github.com/swaggest/openapi-go is not required in gomod/pin.mod",
    ],
    [
      "a tool whose path only starts the tool directive's",
      "pins-block",
      goTool(`${OAPI_MODULE}/cmd/oapi`),
      `${OAPI_MODULE}/cmd/oapi has no tool directive in tools/go.mod`,
    ],
    [
      "a library whose path only starts the required one",
      "pins-single",
      goLibrary("github.com/oapi-codegen/oapi-codegen"),
      "github.com/oapi-codegen/oapi-codegen is not required in gomod/pin.mod",
    ],
  ];
  for (const [name, file, generator, problem] of pinned) {
    test(`${problem === undefined ? "passes on" : "fails on"} ${name} (${file}.mod)`, () => {
      const root = suite.copy();
      edit(root, "contracts/register/fixture-doc.yaml", npmGenerator, generator);
      write(root, generator.includes("go-tool") ? "tools/go.mod" : "gomod/pin.mod", goMod(file));
      const done = suite.run(root, ["--check"]);
      if (problem === undefined) {
        expect(done.stderr).toBe("");
        expect(done.exitCode).toBe(0);
      } else {
        expect(done.exitCode).not.toBe(0);
        expect(done.stderr).toContain(problem);
      }
    }, 120_000);
  }

  test("fails on a Go tool tools/go.mod names in a tool directive and requires no module of", () => {
    const root = suite.copy();
    edit(root, "contracts/register/fixture-doc.yaml", npmGenerator, goTool(OAPI_TOOL));
    write(root, "tools/go.mod", `module fixturetools\n\ngo 1.22\n\ntool ${OAPI_TOOL}\n`);
    const done = suite.run(root, ["--check"]);
    expect(done.exitCode).not.toBe(0);
    expect(done.stderr).toContain(
      `${OAPI_TOOL} has a tool directive in tools/go.mod, and no require of its module`
    );
  }, 120_000);
});

// The generators the repository's steps run, the fixture register's among them, each listed in
// docs/contracts.md's table of generators with the version its pin holds.
const repo = resolve(import.meta.dir, "../..");

/** Whether a row of docs/contracts.md's table of generators names `name` in its Generator cell
 * and holds `version` in its Version cell. */
function listed(name: string, version: string | undefined): boolean {
  return readFileSync(join(repo, "docs/contracts.md"), "utf8")
    .split("\n")
    .filter((line) => line.startsWith("| "))
    .map((line) => line.split("|").map((cell) => cell.trim()))
    .some((cells) => (cells[1] ?? "").split(/[\s,`]+/).includes(name) && cells[2] === version);
}

// Each npm generator: each package a step names, and each its `with` names, is an exact version
// of the step's pin.
describe("the repository's npm generators", () => {
  test("are exact versions of their pins, each listed with its version in docs/contracts.md", () => {
    const pinned = new Map<string, string>();
    for (const entry of loadRegister(repo, FIXTURE_REGISTER)) {
      for (const step of entry.steps) {
        if (step.generator.kind !== "npm") continue;
        expect(pinProblem(repo, step)).toBeUndefined();
        const manifest = JSON.parse(readFileSync(join(repo, step.generator.pin ?? ""), "utf8"));
        for (const name of [step.generator.package ?? "", ...(step.generator.with ?? [])])
          pinned.set(name, manifest.dependencies?.[name] ?? manifest.devDependencies?.[name]);
      }
    }
    expect([...pinned.keys()].sort()).toEqual([
      "ajv",
      "ajv-formats",
      "json-schema-to-typescript",
      "openapi-typescript",
    ]);
    expect([...pinned].filter(([name, version]) => !listed(name, version))).toEqual([]);
  }, 60_000);
});

// Each Go tool has its tool directive and a require of its module in tools/go.mod, and the
// table names it with the version of that require, so a version changed in one and not in the
// other fails.
describe("the repository's Go tools", () => {
  test("are pinned in tools/go.mod, each listed with its module's version in docs/contracts.md", () => {
    const read = spawn(["go", "mod", "edit", "-json", "go.mod"], join(repo, "tools"), {
      GOWORK: "off",
    });
    expect(read.stderr).toBe("");
    const requires: { Path: string; Version: string }[] = JSON.parse(read.stdout).Require ?? [];
    const pinned = new Map<string, string | undefined>();
    for (const entry of loadRegister(repo, FIXTURE_REGISTER)) {
      for (const step of entry.steps) {
        if (step.generator.kind !== "go-tool") continue;
        expect(pinProblem(repo, step)).toBeUndefined();
        const tool = step.generator.module ?? "";
        // The tool's module is the longest required path that is the tool's or starts it.
        const [module] = requires
          .filter(({ Path }) => tool === Path || tool.startsWith(`${Path}/`))
          .sort((a, b) => b.Path.length - a.Path.length);
        pinned.set(tool, module?.Version);
      }
    }
    expect([...pinned.keys()].sort()).toEqual([OAPI_TOOL]);
    expect([...pinned].filter(([tool, version]) => !listed(tool, version))).toEqual([]);
  }, 60_000);
});
