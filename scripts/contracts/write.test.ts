import { describe, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { existsSync, readFileSync, rmSync, symlinkSync } from "node:fs";
import { join } from "node:path";
import {
  assertContractsFresh,
  listingDigest,
} from "../../packages/contracts/scripts/contracts-stamp";
import { bun, command, DERIVED, edit, fixtureSuite, PAGES_OUTPUT, write } from "./fixture";

// Every row runs the real command (`bun scripts/contracts.ts --root <tree>`) against a scratch tree
// (scripts/contracts/fixture.ts). The tree is generated once by the command and committed, so each
// row plants one fault in a copy and reads what the command writes.

const suite = fixtureSuite("contracts-write");

/** Registers, in fixture-doc, a step that writes Go at `out` from the emitted document. */
function registerGoTypes(root: string, out: string, args = "") {
  const step = [
    "  - id: gotypes-fixture",
    "    kind: generator",
    "    generator: {kind: go-library, module: fixturelib, pin: gomod/go.mod}",
    `    run: "go run {overlay} ./cmd/gotypes --document {out}/doc/emitted.json --out {out}/${out}${args}"`,
    '    list: "go run ./cmd/gotypes --list-outputs"',
    "    cwd: gomod",
    "    inputs: {go_closure: ./cmd/gotypes, paths: [doc/emitted.json]}",
    "    outputs:",
    `      - {path: ${out}}`,
    "",
  ].join("\n");
  edit(root, "contracts/register/fixture-doc.yaml", "writers: [", `${step}writers: [`);
}

function stampOf(root: string): {
  files: Record<string, { sha256: string }>;
  listings: Record<string, { sha256: string }>;
} {
  return JSON.parse(readFileSync(join(root, "packages/contracts/generated/stamp.json"), "utf8"));
}

/** Gives the tree's generators the write this repository's make (gen-go.ts, gen-api.ts and
 * cmd/dispatch's writeDocument, docs/contracts.md): an output that holds its render is left alone,
 * and a changed one is written whole to a temporary file outside every directory the stamp lists,
 * then renamed into place. */
function writeAsTheGeneratorsDo(root: string) {
  for (const script of ["gen-go.ts", "gen-api.ts"]) {
    const path = `packages/contracts/scripts/${script}`;
    edit(root, path, 'from "node:fs";', 'from "node:fs";\nimport * as fs from "node:fs";');
    write(
      root,
      path,
      `${readFileSync(join(root, path), "utf8").replace(/\n {0,2}writeFileSync\(/, "\nwriteOutput(")}
function writeOutput(target, text) {
  if (fs.existsSync(target) && fs.readFileSync(target, "utf8") === text) return;
  const root = args.includes("--out-root") ? args[args.indexOf("--out-root") + 1] : resolve(import.meta.dir, "../../..");
  const temporary = join(root, "packages/contracts/generated", \`.${script}-\${process.pid}\`);
  mkdirSync(dirname(temporary), { recursive: true });
  fs.writeFileSync(temporary, text);
  fs.renameSync(temporary, target);
}
`
    );
  }
  edit(
    root,
    "packages/contracts/scripts/gen-api.ts",
    'from "node:path";',
    'from "node:path";\nimport { resolve } from "node:path";'
  );
  write(
    root,
    "gomod/cmd/emit/main.go",
    readFileSync(join(root, "gomod/cmd/emit/main.go"), "utf8")
      .replace('\t"flag"\n', '\t"bytes"\n\t"flag"\n')
      .replace('\t"os"\n', '\t"os"\n\t"path/filepath"\n')
      .replace(
        "\tif err := os.WriteFile(*out, append(document, '\\n'), 0o644); err != nil {",
        [
          "\tdata := append(document, '\\n')",
          "\tif current, err := os.ReadFile(*out); err == nil && bytes.Equal(current, data) {",
          "\t\treturn",
          "\t}",
          '\ttmp, err := os.CreateTemp(filepath.Dir(*out), ".emitted-*")',
          "\tif err != nil {",
          "\t\tpanic(err)",
          "\t}",
          "\tif _, err := tmp.Write(data); err != nil {",
          "\t\tpanic(err)",
          "\t}",
          "\tif err := tmp.Chmod(0o644); err != nil {",
          "\t\tpanic(err)",
          "\t}",
          "\tif err := tmp.Close(); err != nil {",
          "\t\tpanic(err)",
          "\t}",
          "\tif err := os.Rename(tmp.Name(), *out); err != nil {",
        ].join("\n")
      )
  );
}

/** An environment whose PATH is a directory of the row's own that holds a link to this Bun and
 * nothing else, so no host's `go` can be on it, wherever that host keeps its Bun. */
function bunAlone(): Record<string, string> {
  const bin = suite.scratch();
  symlinkSync(bun, join(bin, "bun"));
  return { ...suite.environment, PATH: bin };
}

describe("bun run contracts", () => {
  test("one write carries a TypeScript constant through the generated Go into the emitted document", () => {
    const root = suite.copy();
    edit(root, "packages/contracts/src/consts.ts", '"A"', '"B"');
    expect(suite.run(root, []).exitCode).toBe(0);
    expect(readFileSync(join(root, "gomod/consts/generated.go"), "utf8")).toContain(
      'const Sign = "B"'
    );
    expect(JSON.parse(readFileSync(join(root, "doc/emitted.json"), "utf8")).sign).toBe("B");
    expect(
      JSON.parse(
        readFileSync(join(root, "packages/contracts/generated/fixture-doc/derived.json"), "utf8")
      ).sign
    ).toBe("B");
    const checked = suite.run(root, ["--check"]);
    expect(checked.stderr).toBe("");
    expect(checked.exitCode).toBe(0);
  }, 120_000);

  // gomod/consts holds no file until the generator writes one, so only the import path of the
  // emitter's package names it: the emitter must still run after the generator. Here the
  // generator writes nothing else the emitter reads, and its entry sorts after the emitter's, so
  // no other edge and no file order puts it first.
  test("a first write, before any generated file exists, writes the generator's Go before compiling the emitter", () => {
    const root = suite.copy();
    const consts = readFileSync(join(root, "contracts/register/fixture-consts.yaml"), "utf8")
      .replace("id: fixture-consts", "id: fixture-zconsts")
      .replace(
        "--only gomod/consts/generated.go,gomod/pages/pages.json",
        "--only gomod/consts/generated.go"
      )
      .replace(PAGES_OUTPUT, "");
    rmSync(join(root, "contracts/register/fixture-consts.yaml"));
    write(root, "contracts/register/fixture-zconsts.yaml", consts);
    for (const path of ["gomod/consts", "doc"]) {
      rmSync(join(root, path), { force: true, recursive: true });
    }
    const done = suite.run(root, []);
    expect(done.stderr).toBe("");
    expect(done.exitCode).toBe(0);
    expect(JSON.parse(readFileSync(join(root, "doc/emitted.json"), "utf8")).sign).toBe("A");
  }, 120_000);

  // A step that writes Go from the emitted document runs after the emitter. Its Go is in no
  // package the emitter compiles, so no edge runs the emitter after it, and its list is read
  // where it runs (cwd gomod, where `go run ./cmd/gotypes` resolves).
  test("a step that writes Go from the emitted document into a package the emitter does not import runs after the emitter", () => {
    const root = suite.copy();
    registerGoTypes(root, "othermod/types.gen.go");
    const written = suite.run(root, []);
    expect(written.stderr).toBe("");
    expect(written.exitCode).toBe(0);
    expect(readFileSync(join(root, "othermod/types.gen.go"), "utf8")).toContain(
      'const EmittedSign = "A"'
    );
    const checked = suite.run(root, ["--check"]);
    expect(checked.stderr).toBe("");
    expect(checked.exitCode).toBe(0);
  }, 120_000);

  test("a step that writes Go from the emitted document into a package the emitter imports is a cycle", () => {
    const root = suite.copy();
    registerGoTypes(root, "gomod/consts/emitted.go", " --package consts");
    const done = suite.run(root, []);
    expect(done.exitCode).not.toBe(0);
    expect(done.stderr).toContain("cycle");
    expect(done.stderr).toContain("emit-fixture");
    expect(done.stderr).toContain("gotypes-fixture");
  }, 120_000);

  test("writes a stamp of every input it read and every output it wrote, with the register and Go package directories it listed", () => {
    const root = suite.copy();
    expect(suite.run(root, []).exitCode).toBe(0);
    const stamp = stampOf(root);
    expect(Object.keys(stamp.files)).toEqual(
      expect.arrayContaining([
        "packages/contracts/src/consts.ts",
        "packages/contracts/scripts/gen-go.ts",
        "packages/contracts/package.json",
        "gomod/consts/generated.go",
        "gomod/pages/pages.json",
        "gomod/cmd/emit/main.go",
        "gomod/lib/lib.go",
        "contracts/register/fixture-doc.yaml",
        "doc/emitted.json",
        DERIVED,
      ])
    );
    for (const [path, record] of Object.entries(stamp.files)) {
      const actual = createHash("sha256")
        .update(readFileSync(join(root, path)))
        .digest("hex");
      expect({ path, sha256: record.sha256 }).toEqual({ path, sha256: actual });
    }
    expect(Object.keys(stamp.listings)).toEqual(
      expect.arrayContaining([
        "contracts/register",
        "gomod/consts",
        "gomod/pages",
        "gomod/cmd/emit",
      ])
    );
  }, 120_000);

  test("a register file added after the write no longer matches the stamp's listing of the register", () => {
    const root = suite.copy();
    expect(suite.run(root, []).exitCode).toBe(0);
    const recorded = stampOf(root).listings["contracts/register"].sha256;
    expect(listingDigest(root, "contracts/register", false)).toBe(recorded);
    write(root, "contracts/register/fixture-added.yaml", "id: fixture-added\n");
    expect(listingDigest(root, "contracts/register", false)).not.toBe(recorded);
  }, 120_000);

  // The generator of fixture-doc, which runs after the consts step, edits the source that step
  // read: the outputs may then come from the earlier bytes, so the command writes no stamp and
  // names the input. The same tree with the generator as it was writes the stamp.
  test("an input edited while the command runs is named, and no stamp is written", () => {
    const root = suite.copy();
    expect(suite.run(root, []).exitCode).toBe(0);
    const stamp = readFileSync(join(root, "packages/contracts/generated/stamp.json"), "utf8");
    edit(
      root,
      "packages/contracts/scripts/gen-api.ts",
      'import { mkdirSync, readFileSync, writeFileSync } from "node:fs";',
      'import { appendFileSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";'
    );
    edit(
      root,
      "packages/contracts/scripts/gen-api.ts",
      "writeFileSync(target,",
      'appendFileSync(join(args[args.indexOf("--out-root") + 1], "packages/contracts/src/consts.ts"), "// edited during the run\\n");\nwriteFileSync(target,'
    );
    const done = suite.run(root, []);
    expect(done.exitCode).not.toBe(0);
    expect(done.stderr).toContain("changed while the command ran");
    expect(done.stderr).toContain("packages/contracts/src/consts.ts");
    expect(readFileSync(join(root, "packages/contracts/generated/stamp.json"), "utf8")).toBe(stamp);
  }, 120_000);

  // Two package scripts started together run the command twice at once over one tree. With
  // generators that write as the repository's do, each run writes its stamp, and the stamp the
  // tree is left with matches every input and output it holds.
  test("two runs at once over an edited source each write a stamp, and the one left is fresh", async () => {
    const root = suite.copy();
    writeAsTheGeneratorsDo(root);
    const settled = suite.run(root, []);
    expect(settled.stderr).toBe("");
    expect(settled.exitCode).toBe(0);
    edit(root, "packages/contracts/src/consts.ts", '"A"', '"B"');
    const runs = [1, 2].map(() =>
      Bun.spawn({
        cmd: [bun, command, "--root", root],
        env: suite.environment,
        stdout: "ignore",
        stderr: "pipe",
      })
    );
    const done = await Promise.all(
      runs.map(async (run) => ({
        stderr: await new Response(run.stderr).text(),
        exitCode: await run.exited,
      }))
    );
    expect(done).toEqual([
      { stderr: "", exitCode: 0 },
      { stderr: "", exitCode: 0 },
    ]);
    expect(() => assertContractsFresh(root)).not.toThrow();
    expect(JSON.parse(readFileSync(join(root, DERIVED), "utf8")).sign).toBe("B");
    expect(readFileSync(join(root, "gomod/consts/generated.go"), "utf8")).toContain(
      'const Sign = "B"'
    );
  }, 120_000);

  test("refuses a flag without its value, or an unknown flag, before writing anything", () => {
    const root = suite.copy();
    const stamp = readFileSync(join(root, "packages/contracts/generated/stamp.json"), "utf8");
    for (const [args, named] of [
      [["--root", root, "--root"], "--root"],
      [["--root", root, "--chek"], "--chek"],
    ] as const) {
      const done = Bun.spawnSync({
        cmd: [bun, command, ...args],
        env: suite.environment,
        stdout: "pipe",
        stderr: "pipe",
      });
      expect(done.exitCode).not.toBe(0);
      expect(done.stderr.toString()).toContain(named);
    }
    expect(suite.git(root, "status", "--porcelain")).toBe("");
    expect(readFileSync(join(root, "packages/contracts/generated/stamp.json"), "utf8")).toBe(stamp);
  }, 120_000);

  test("refuses a directory as a step input before writing anything", () => {
    const root = suite.copy();
    edit(root, "packages/contracts/src/consts.ts", '"A"', '"B"');
    edit(root, "contracts/register/fixture-doc.yaml", "paths: [gomod/go.mod]", "paths: [gomod]");
    const done = suite.run(root, []);
    expect(done.exitCode).not.toBe(0);
    expect(done.stderr).toContain("its input gomod is a directory");
    expect(readFileSync(join(root, "gomod/consts/generated.go"), "utf8")).toContain(
      'const Sign = "A"'
    );
  }, 120_000);

  // A step that starts a TypeScript script it declares only as an input path, with no
  // ts_closure: the module the script imports is an input too, which the stamp records.
  test("records the imports of a TypeScript script a step declares only as an input path", () => {
    const root = suite.copy();
    write(
      root,
      "packages/contracts/scripts/derive-sign.ts",
      "export const pick = (document: { sign: string }) => document.sign;\n"
    );
    edit(
      root,
      "packages/contracts/scripts/gen-api.ts",
      'import { dirname, join } from "node:path";',
      'import { dirname, join } from "node:path";\nimport { pick } from "./derive-sign";'
    );
    edit(
      root,
      "packages/contracts/scripts/gen-api.ts",
      "sign: document.sign",
      "sign: pick(document)"
    );
    edit(
      root,
      "contracts/register/fixture-doc.yaml",
      "inputs: {ts_closure: packages/contracts/scripts/gen-api.ts, paths: [doc/emitted.json]}",
      "inputs: {paths: [doc/emitted.json, packages/contracts/scripts/gen-api.ts]}"
    );
    const done = suite.run(root, []);
    expect(done.stderr).toBe("");
    expect(done.exitCode).toBe(0);
    expect(Object.keys(stampOf(root).files)).toContain("packages/contracts/scripts/derive-sign.ts");
  }, 120_000);

  test("names a missing go before any step runs", () => {
    const root = suite.copy();
    edit(root, "packages/contracts/src/consts.ts", '"A"', '"B"');
    const done = suite.run(root, [], bunAlone());
    expect(done.exitCode).not.toBe(0);
    expect(done.stderr).toContain("`go`");
    expect(readFileSync(join(root, "gomod/consts/generated.go"), "utf8")).toContain(
      'const Sign = "A"'
    );
  }, 120_000);

  // A Go library's pin is read with `go mod edit -json`, so a step whose generator is one needs go
  // even when its own command starts only bun. The register here holds that one step, reading
  // the committed document, so nothing else of it asks for go.
  test("names a missing go for a step whose generator is a Go library, before any step runs", () => {
    const root = suite.copy();
    rmSync(join(root, "contracts/register/fixture-consts.yaml"));
    const doc = readFileSync(join(root, "contracts/register/fixture-doc.yaml"), "utf8");
    write(
      root,
      "contracts/register/fixture-doc.yaml",
      doc
        .slice(0, doc.indexOf("  - id: emit-fixture"))
        .concat(doc.slice(doc.indexOf("  - id: derive-fixture")))
        .replace(
          "generator: {kind: npm, package: openapi-typescript, pin: packages/contracts/package.json}",
          "generator: {kind: go-library, module: fixturelib, pin: gomod/go.mod}"
        )
    );
    rmSync(join(root, DERIVED));
    const done = suite.run(root, [], bunAlone());
    expect(done.exitCode).not.toBe(0);
    expect(done.stderr).toContain("`go`");
    expect(done.stderr).toContain("no step ran");
    expect(existsSync(join(root, DERIVED))).toBe(false);
  }, 120_000);

  // The register is what the command enumerates. With none of it left, a write that said nothing
  // would leave every committed output unnamed and its stamp fresh, so it refuses and writes
  // nothing; the first row, a write of the same tree with its entries, is the control that a
  // write can pass.
  test("refuses an empty register before writing anything", () => {
    const root = suite.copy();
    const stamp = readFileSync(join(root, "packages/contracts/generated/stamp.json"), "utf8");
    for (const file of ["fixture-consts.yaml", "fixture-doc.yaml"]) {
      rmSync(join(root, "contracts/register", file));
    }
    const done = suite.run(root, []);
    expect(done.exitCode).not.toBe(0);
    expect(done.stderr).toContain("contracts/register holds no entry");
    expect(readFileSync(join(root, "packages/contracts/generated/stamp.json"), "utf8")).toBe(stamp);
  }, 120_000);
});
