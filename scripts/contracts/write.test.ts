import { describe, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import {
  chmodSync,
  cpSync,
  existsSync,
  readFileSync,
  renameSync,
  rmSync,
  statSync,
  symlinkSync,
  utimesSync,
  writeFileSync,
} from "node:fs";
import { delimiter, join } from "node:path";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { hostTool } from "@legion/test-fixtures/host-tools";
import { loadRegister } from "../../packages/contracts/scripts/contracts-register";
import {
  assertContractsFresh,
  listingDigest,
} from "../../packages/contracts/scripts/contracts-stamp";
import {
  bun,
  command,
  DERIVED,
  edit,
  FIXTURE_FILES,
  fixtureSuite,
  PAGES_OUTPUT,
  write,
} from "./fixture";
import { generatorInputs, insideRoot } from "./inputs";

// Every row runs the real command (`bun scripts/contracts.ts --root <tree>`) against a scratch tree
// (scripts/contracts/fixture.ts). The tree is generated once by the command and committed, so each
// row plants one fault in a copy and reads what the command writes.

const STEP_RUNS = ".contract-step-runs";
const suite = fixtureSuite("contracts-write", {
  "packages/contracts/scripts/gen-api.ts": FIXTURE_FILES["packages/contracts/scripts/gen-api.ts"]
    .replace(
      'import { dirname, join } from "node:path";',
      'import { dirname, join } from "node:path";\nimport { appendFileSync } from "node:fs";'
    )
    .replace(
      "const document =",
      `appendFileSync(join(import.meta.dir, "../../..", "${STEP_RUNS}"), "derive-fixture\\n");\nconst document =`
    ),
});

/** Every registered output, not only the ignored generated tree, and the stamp itself. */
function outputBytes(root: string) {
  const paths = new Set([
    "packages/contracts/generated/stamp.json",
    ...loadRegister(root).flatMap((entry) =>
      entry.steps.flatMap((step) => step.outputs.map(({ path }) => path))
    ),
  ]);
  return Object.fromEntries(
    [...paths].sort().map((path) => [path, readFileSync(join(root, path)).toString("hex")])
  );
}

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
  generator: { settings: string };
} {
  return JSON.parse(readFileSync(join(root, "packages/contracts/generated/stamp.json"), "utf8"));
}

/** Gives the tree's generators the write this repository's make (gen-go.ts, gen-api.ts and
 * api.WriteDocument, docs/contracts.md): an output that holds its render is left alone,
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

/** The real fixture emitter at Dispatch's registered path, built before any generated input
 * changes. Its trace distinguishes that binary from a later `go run` of the same source. */
function prebuiltDispatchFixture() {
  const root = suite.copy();
  cpSync(join(root, "gomod"), join(root, "packages/envoy"), { recursive: true });
  renameSync(join(root, "packages/envoy/cmd/emit"), join(root, "packages/envoy/cmd/dispatch"));
  for (const path of [
    "contracts/register/fixture-consts.yaml",
    "contracts/register/fixture-doc.yaml",
    "packages/contracts/scripts/gen-go.ts",
  ]) {
    write(
      root,
      path,
      readFileSync(join(root, path), "utf8")
        .replaceAll("gomod", "packages/envoy")
        .replaceAll("packages/envoy/pages/pages.json", "packages/envoy/pages/data/pages.json")
        .replaceAll("cmd/emit", "cmd/dispatch")
    );
  }
  // A nested embed output is not a direct child of any compiled Go package.
  write(
    root,
    "packages/envoy/pages/data/pages.json",
    readFileSync(join(root, "packages/envoy/pages/pages.json"), "utf8")
  );
  rmSync(join(root, "packages/envoy/pages/pages.json"));
  edit(
    root,
    "packages/envoy/pages/pages.go",
    "//go:embed pages.json",
    "//go:embed data/pages.json"
  );
  const main = "packages/envoy/cmd/dispatch/main.go";
  write(
    root,
    main,
    readFileSync(join(root, main), "utf8")
      .replace('\t"flag"\n', '\t"encoding/json"\n\t"flag"\n')
      .replace(
        "func main() {",
        `var built = "go run"

func main() {
\tif path := os.Getenv("CONTRACTS_FIXTURE_TRACE"); path != "" {
\t\ttrace, err := json.Marshal(append([]string{built}, os.Args[1:]...))
\t\tif err != nil {
\t\t\tpanic(err)
\t\t}
\t\tif err := os.WriteFile(path, trace, 0o644); err != nil {
\t\t\tpanic(err)
\t\t}
\t}`
      )
  );
  const bin = suite.scratch();
  const binary = join(bin, "dispatch");
  const trace = join(bin, "invocation.json");
  const go = hostTool("go");
  if (go === null) throw new Error("go is not on PATH");
  const built = Bun.spawnSync({
    cmd: [go, "build", "-ldflags=-X=main.built=prebuilt", "-o", binary, "./cmd/dispatch"],
    cwd: join(root, "packages/envoy"),
    env: suite.environment,
    stdout: "pipe",
    stderr: "pipe",
  });
  expect(built.stderr.toString()).toBe("");
  expect(built.exitCode).toBe(0);
  return {
    root,
    binary,
    trace,
    environment: {
      ...suite.environment,
      CONTRACTS_DISPATCH_BIN: binary,
      CONTRACTS_FIXTURE_TRACE: trace,
    },
  };
}

describe("bun run contracts", () => {
  test("reuses the prebuilt Dispatch with unchanged Go outputs and a stamp reusable without it", () => {
    const { root, trace, environment } = prebuiltDispatchFixture();
    const done = suite.run(root, [], environment);
    expect(done.stderr).toBe("");
    expect(done.exitCode).toBe(0);
    expect(JSON.parse(readFileSync(trace, "utf8"))).toEqual([
      "prebuilt",
      "--out",
      join(root, "doc/emitted.json"),
    ]);
    expect(JSON.parse(readFileSync(join(root, DERIVED), "utf8")).sign).toBe("A");
    expect(() => assertContractsFresh(root)).not.toThrow();
    const settled = outputBytes(root);
    rmSync(trace);
    const again = suite.run(root, [], {
      ...suite.environment,
      CONTRACTS_FIXTURE_TRACE: trace,
    });
    expect(again.stderr).toBe("");
    expect(again.exitCode).toBe(0);
    expect(outputBytes(root)).toEqual(settled);
    expect(existsSync(trace)).toBe(false);
    expect(readFileSync(join(root, STEP_RUNS), "utf8")).toBe("derive-fixture\n".repeat(2));
  }, 120_000);

  for (const row of [
    { name: "changed Go", from: '"A"', to: '"B"', sign: "B", pages: '["/a"]\n' },
    {
      name: "changed embed",
      from: '["/a"]',
      to: '["/a", "/b"]',
      sign: "A",
      pages: '["/a","/b"]\n',
    },
    {
      name: "new Go output",
      missing: "packages/envoy/consts/generated.go",
      sign: "A",
      pages: '["/a"]\n',
    },
    {
      name: "new embed output",
      missing: "packages/envoy/pages/data/pages.json",
      sign: "A",
      pages: '["/a"]\n',
    },
  ] as const) {
    test(`falls back from prebuilt Dispatch after an earlier step writes ${row.name}`, () => {
      const { root, trace, environment } = prebuiltDispatchFixture();
      if (row.missing !== undefined) rmSync(join(root, row.missing));
      else edit(root, "packages/contracts/src/consts.ts", row.from, row.to);
      const done = suite.run(root, [], environment);
      expect(done.stderr).toBe("");
      expect(done.exitCode).toBe(0);
      expect(JSON.parse(readFileSync(trace, "utf8"))).toEqual([
        "go run",
        "--out",
        join(root, "doc/emitted.json"),
      ]);
      const document = JSON.parse(readFileSync(join(root, "doc/emitted.json"), "utf8"));
      expect(document).toEqual({ sign: row.sign, pages: row.pages });
      expect(JSON.parse(readFileSync(join(root, DERIVED), "utf8")).sign).toBe(row.sign);
      expect(() => assertContractsFresh(root)).not.toThrow();
    }, 120_000);
  }

  for (const binary of ["unset", "missing", "directory"] as const) {
    test(`runs the registered go run when the supplied Dispatch binary is ${binary}`, () => {
      const fixture = prebuiltDispatchFixture();
      const { root, trace } = fixture;
      const environment: Record<string, string> = {
        ...suite.environment,
        CONTRACTS_FIXTURE_TRACE: trace,
      };
      if (binary === "missing") environment.CONTRACTS_DISPATCH_BIN = `${fixture.binary}.missing`;
      if (binary === "directory") environment.CONTRACTS_DISPATCH_BIN = root;
      const done = suite.run(root, [], environment);
      expect(done.stderr).toBe("");
      expect(done.exitCode).toBe(0);
      expect(JSON.parse(readFileSync(trace, "utf8"))).toEqual([
        "go run",
        "--out",
        join(root, "doc/emitted.json"),
      ]);
      expect(JSON.parse(readFileSync(join(root, DERIVED), "utf8")).sign).toBe("A");
      expect(() => assertContractsFresh(root)).not.toThrow();
    }, 120_000);
  }

  test("a non-executable prebuilt Dispatch fails without publishing a stamp", () => {
    const { root, binary, trace, environment } = prebuiltDispatchFixture();
    const before = readFileSync(join(root, "packages/contracts/generated/stamp.json"), "utf8");
    chmodSync(binary, 0o644);
    const done = suite.run(root, [], environment);
    expect(done.exitCode).not.toBe(0);
    expect(done.stderr).toContain(binary);
    expect(existsSync(trace)).toBe(false);
    expect(readFileSync(join(root, "packages/contracts/generated/stamp.json"), "utf8")).toBe(
      before
    );
  }, 120_000);

  test("checks ignore the prebuilt Dispatch and compile regenerated Go through the scratch overlay", () => {
    const { root, binary, trace, environment } = prebuiltDispatchFixture();
    suite.git(root, "add", "packages/envoy");
    // Even an unusable supplied binary cannot affect a check.
    chmodSync(binary, 0o644);
    edit(root, "packages/contracts/src/consts.ts", '"A"', '"B"');
    const bin = suite.scratch();
    const calls = join(bin, "go-calls");
    const go = hostTool("go");
    if (go === null) throw new Error("go is not on PATH");
    write(
      bin,
      "go",
      `#!/bin/sh\nprintf '%s\\n' "$*" >> ${JSON.stringify(calls)}\nexec ${JSON.stringify(go)} "$@"\n`
    );
    chmodSync(join(bin, "go"), 0o755);
    const before = outputBytes(root);
    const done = suite.run(root, ["--check"], {
      ...environment,
      PATH: `${bin}${delimiter}${suite.environment.PATH}`,
    });
    expect(done.exitCode).not.toBe(0);
    expect(done.stderr).toContain("drift: packages/envoy/consts/generated.go");
    expect(done.stderr).toContain("drift: doc/emitted.json");
    expect(done.stderr).not.toContain("step emit-fixture");
    expect(readFileSync(calls, "utf8")).toMatch(/run -overlay=\S+ \.\/cmd\/dispatch --out /);
    const [invoked, flag, output] = JSON.parse(readFileSync(trace, "utf8"));
    expect(invoked).toBe("go run");
    expect(flag).toBe("--out");
    expect(output).not.toBe(join(root, "doc/emitted.json"));
    expect(output).toEndWith("/doc/emitted.json");
    expect(outputBytes(root)).toEqual(before);
  }, 120_000);

  for (const row of [
    { name: "a fresh tree", change: (_root: string) => {}, runs: 1, sign: "A" },
    {
      name: "a changed register source",
      change: (root: string) => edit(root, "packages/contracts/src/consts.ts", '"A"', '"B"'),
      runs: 2,
      sign: "B",
    },
    {
      name: "a changed Go file in the emitter closure",
      change: (root: string) =>
        edit(root, "gomod/lib/lib.go", '"sign": sign,', '"sign": sign + "!",'),
      runs: 2,
      sign: "A!",
    },
    {
      name: "a file added to a watched directory",
      change: (root: string) =>
        write(root, "gomod/pages/added.go", "package pages\n\nconst Added = true\n"),
      runs: 2,
      sign: "A",
    },
  ]) {
    test(`fresh fast path: ${row.name} runs only the required steps and then writes nothing`, () => {
      const root = suite.copy();
      const before = outputBytes(root);
      row.change(root);
      const done = suite.run(root, []);
      expect(done.stderr).toBe("");
      expect(done.exitCode).toBe(0);
      expect(done.stdout).toContain(
        "contracts: wrote every output the register names, and packages/contracts/generated/stamp.json"
      );
      expect(readFileSync(join(root, STEP_RUNS), "utf8")).toBe("derive-fixture\n".repeat(row.runs));
      expect(JSON.parse(readFileSync(join(root, DERIVED), "utf8")).sign).toBe(row.sign);
      const settled = outputBytes(root);
      if (row.runs === 1) expect(settled).toEqual(before);
      else expect(settled).not.toEqual(before);
      const again = suite.run(root, []);
      expect(again.stderr).toBe("");
      expect(again.exitCode).toBe(0);
      expect(outputBytes(root)).toEqual(settled);
      expect(readFileSync(join(root, STEP_RUNS), "utf8")).toBe("derive-fixture\n".repeat(row.runs));
      if (row.runs === 1) {
        // A no-op alone also passes with unconditional reuse; a missing output must regenerate.
        rmSync(join(root, DERIVED));
        const repaired = suite.run(root, []);
        expect(repaired.stderr).toBe("");
        expect(repaired.exitCode).toBe(0);
        expect(readFileSync(join(root, STEP_RUNS), "utf8")).toBe("derive-fixture\n".repeat(2));
        expect(JSON.parse(readFileSync(join(root, DERIVED), "utf8")).sign).toBe("A");
      }
    }, 120_000);
  }

  // A restore or a copy can keep a file's whole key (size, times, inode) while its bytes change.
  // The artifact readers' shortcut then takes the file as unchanged; a write's reuse reads bytes.
  test("a source whose key the stamp still matches but whose bytes changed regenerates", () => {
    const root = suite.copy();
    const path = "packages/contracts/src/consts.ts";
    const before = statSync(join(root, path));
    edit(root, path, '"A"', '"Z"');
    utimesSync(join(root, path), before.atime, before.mtime);
    const now = statSync(join(root, path), { bigint: true });
    const stampPath = join(root, "packages/contracts/generated/stamp.json");
    const stamp = JSON.parse(readFileSync(stampPath, "utf8"));
    stamp.files[path] = {
      ...stamp.files[path],
      size: Number(now.size),
      mtimeNs: now.mtimeNs.toString(),
      ctimeNs: now.ctimeNs.toString(),
      ino: now.ino.toString(),
    };
    stamp.inventory_sha256 = createHash("sha256")
      .update(JSON.stringify([stamp.files, stamp.listings, stamp.register]))
      .digest("hex");
    writeFileSync(stampPath, `${JSON.stringify(stamp, null, 2)}\n`);
    expect(() => assertContractsFresh(root)).not.toThrow();
    const done = suite.run(root, []);
    expect(done.stderr).toBe("");
    expect(done.exitCode).toBe(0);
    expect(readFileSync(join(root, STEP_RUNS), "utf8")).toBe("derive-fixture\n".repeat(2));
    expect(JSON.parse(readFileSync(join(root, DERIVED), "utf8")).sign).toBe("Z");
  }, 120_000);

  test("records ignored Go source before an edit can enable its build constraint", () => {
    const root = suite.copy();
    const path = "gomod/pages/disabled.go";
    write(root, path, "//go:build contracts_extra\n\npackage pages\n\nconst Extra = true\n");
    expect(suite.run(root, []).exitCode).toBe(0);
    expect(Object.keys(stampOf(root).files)).toContain(path);
    edit(root, path, "//go:build contracts_extra", "//go:build !contracts_extra");
    expect(suite.run(root, []).exitCode).toBe(0);
    expect(readFileSync(join(root, STEP_RUNS), "utf8")).toBe("derive-fixture\n".repeat(3));
  }, 120_000);

  test("records a local Go dependency's module metadata outside its compiled package directories", () => {
    const root = suite.copy();
    expect(Object.keys(stampOf(root).files)).toContain("gomod/lib/go.mod");
    write(root, "gomod/lib/go.mod", "module fixturelib\n\ngo 1.22\n\n// changed metadata\n");
    const done = suite.run(root, []);
    expect(done.stderr).toBe("");
    expect(done.exitCode).toBe(0);
    expect(readFileSync(join(root, STEP_RUNS), "utf8")).toBe("derive-fixture\n".repeat(2));
  }, 120_000);

  test("a newly added compiler configuration is recorded, with its inherited configuration", () => {
    const root = suite.copy();
    write(root, "packages/contracts/scripts/tsconfig.json", '{"extends":"../generator.json"}\n');
    write(root, "packages/contracts/generator.json", '{"compilerOptions":{"target":"ES2022"}}\n');
    const done = suite.run(root, []);
    expect(done.stderr).toBe("");
    expect(done.exitCode).toBe(0);
    expect(Object.keys(stampOf(root).files)).toEqual(
      expect.arrayContaining([
        "packages/contracts/scripts/tsconfig.json",
        "packages/contracts/generator.json",
      ])
    );
    expect(readFileSync(join(root, STEP_RUNS), "utf8")).toBe("derive-fixture\n".repeat(2));
    edit(root, "packages/contracts/generator.json", "ES2022", "ES2023");
    expect(suite.run(root, []).exitCode).toBe(0);
    expect(readFileSync(join(root, STEP_RUNS), "utf8")).toBe("derive-fixture\n".repeat(3));
  }, 120_000);

  test("a copied generation tree takes the fast path with consumer files and preserves strict listing refusals", () => {
    const producer = suite.copy();
    const consumer = suite.copy();
    for (const root of [producer, consumer]) {
      write(root, "gomod/pages/consumer_test.go", "package pages\n");
    }
    expect(suite.run(producer, []).exitCode).toBe(0);
    for (const path of Object.keys(outputBytes(producer))) {
      cpSync(join(producer, path), join(consumer, path));
    }
    write(consumer, "packages/consumer/extra.ts", "export const consumer = true;\n");
    const before = outputBytes(consumer);
    const done = suite.run(consumer, []);
    expect(done.stderr).toBe("");
    expect(done.exitCode).toBe(0);
    expect(outputBytes(consumer)).toEqual(before);
    expect(readFileSync(join(consumer, STEP_RUNS), "utf8")).toBe("derive-fixture\n");
    write(consumer, "gomod/pages/README.md", "a genuinely new watched entry\n");
    expect(() => assertContractsFresh(consumer)).toThrow("changed listing of gomod/pages");
  }, 120_000);

  test("hashes Go settings without collapsing quoted flag contents or storing their plaintext", () => {
    const root = suite.copy();
    const steps = loadRegister(root).flatMap((entry) => entry.steps);
    const restore = captureEnvironment(["GOFLAGS"]);
    try {
      process.env.GOFLAGS = `"-ldflags=-X 'main.Marker=a  b'"`;
      const before = generatorInputs(root, steps).settings;
      process.env.GOFLAGS = `"-ldflags=-X 'main.Marker=a b'"`;
      const after = generatorInputs(root, steps).settings;
      expect(after).not.toBe(before);
      expect(before).toMatch(/^[a-f0-9]{64}$/);
      expect(after).toMatch(/^[a-f0-9]{64}$/);
    } finally {
      restore();
    }
  }, 120_000);

  test("a newly preferred module resolution regenerates rather than reusing its former import", () => {
    const root = suite.copy();
    write(
      root,
      "packages/contracts/scripts/choose/index.ts",
      "export const pick = (document) => document.sign;\n"
    );
    edit(
      root,
      "packages/contracts/scripts/gen-api.ts",
      'from "node:path";',
      'from "node:path";\nimport { pick } from "./choose";'
    );
    edit(
      root,
      "packages/contracts/scripts/gen-api.ts",
      "sign: document.sign",
      "sign: pick(document)"
    );
    expect(suite.run(root, []).exitCode).toBe(0);
    write(
      root,
      "packages/contracts/scripts/choose.ts",
      'export const pick = (document) => document.sign + "!";\n'
    );
    const done = suite.run(root, []);
    expect(done.stderr).toBe("");
    expect(done.exitCode).toBe(0);
    expect(JSON.parse(readFileSync(join(root, DERIVED), "utf8")).sign).toBe("A!");
    expect(readFileSync(join(root, STEP_RUNS), "utf8")).toBe("derive-fixture\n".repeat(3));
    expect(suite.run(root, []).exitCode).toBe(0);
    expect(readFileSync(join(root, STEP_RUNS), "utf8")).toBe("derive-fixture\n".repeat(3));
  }, 120_000);

  for (const tool of ["bun", "go"] as const) {
    test(`replacing the ${tool} executable at the same path prevents reuse of its former run`, () => {
      const root = suite.copy();
      const actual = tool === "bun" ? bun : hostTool("go");
      if (actual === null) throw new Error("go is not on PATH");
      const bin = suite.scratch();
      const path = join(bin, tool);
      write(bin, tool, `#!/bin/sh\n# identity one\nexec ${JSON.stringify(actual)} "$@"\n`);
      chmodSync(path, 0o755);
      const environment = {
        ...suite.environment,
        PATH: `${bin}${delimiter}${suite.environment.PATH}`,
      };
      expect(suite.run(root, [], environment).exitCode).toBe(0);
      expect(readFileSync(join(root, STEP_RUNS), "utf8")).toBe("derive-fixture\n".repeat(2));
      expect(suite.run(root, [], environment).exitCode).toBe(0);
      expect(readFileSync(join(root, STEP_RUNS), "utf8")).toBe("derive-fixture\n".repeat(2));
      edit(bin, tool, "identity one", "identity two");
      expect(suite.run(root, [], environment).exitCode).toBe(0);
      expect(readFileSync(join(root, STEP_RUNS), "utf8")).toBe("derive-fixture\n".repeat(3));
    }, 120_000);
  }

  test("a source path beginning with two dots is inside the root unless it crosses a path boundary", () => {
    const root = suite.copy();
    expect(insideRoot(root, join(root, "..cache/source.ts"))).toBe("..cache/source.ts");
    expect(insideRoot(root, join(root, "../outside.ts"))).toBeUndefined();
    expect(insideRoot(root, root)).toBeUndefined();
  }, 120_000);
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
    expect(stamp.generator.settings).toMatch(/^[a-f0-9]{64}$/);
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

  // The first `go` the command starts, which reads the toolchain after the register is parsed and
  // before any other input is read, replaces a register file with one that registers another
  // output. The stamp's entries of the register are what the parse answered, so the command
  // writes no stamp and names the register file, and the freshness check reads the edited
  // register, naming the output it adds.
  test("a register file edited after the command parsed it is named, and no stamp is written", () => {
    const root = suite.copy();
    const stampPath = join(root, "packages/contracts/generated/stamp.json");
    const stamp = readFileSync(stampPath, "utf8");
    const register = "contracts/register/fixture-doc.yaml";
    const added = "packages/contracts/generated/fixture-doc/added.json";
    const bin = suite.scratch();
    write(bin, "fixture-doc.yaml", readFileSync(join(root, register), "utf8"));
    edit(
      bin,
      "fixture-doc.yaml",
      `      - {path: ${DERIVED}}\n`,
      `      - {path: ${DERIVED}}\n      - {path: ${added}}\n`
    );
    const go = hostTool("go");
    if (go === null) throw new Error("go is not on PATH");
    const marker = JSON.stringify(join(bin, "edited"));
    write(
      bin,
      "go",
      `#!/bin/sh\nif [ ! -e ${marker} ]; then\n  : > ${marker}\n  cp ${JSON.stringify(join(bin, "fixture-doc.yaml"))} ${JSON.stringify(join(root, register))}\nfi\nexec ${JSON.stringify(go)} "$@"\n`
    );
    chmodSync(join(bin, "go"), 0o755);
    const done = suite.run(root, [], {
      ...suite.environment,
      PATH: `${bin}${delimiter}${suite.environment.PATH}`,
    });
    expect(done.exitCode).not.toBe(0);
    expect(done.stderr).toContain("changed while the command ran");
    expect(done.stderr).toContain(register);
    expect(readFileSync(stampPath, "utf8")).toBe(stamp);
    expect(() => assertContractsFresh(root)).toThrow(`missing ${added}`);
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
    expect(done.stderr).toStartWith("contracts: register:");
    expect(done.stderr).not.toContain("contracts:check:");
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
