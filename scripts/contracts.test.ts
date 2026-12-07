import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { cpSync, mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { listingDigest } from "../packages/contracts/scripts/contracts-stamp";
import { checkContracts } from "./contracts";
import {
  bun,
  command,
  DERIVED,
  edit,
  generatedTree,
  git,
  PAGES_OUTPUT,
  run,
  write,
} from "./contracts-fixture";

// Every row runs the real command (`bun scripts/contracts.ts --root <tree>`) against a scratch tree
// (scripts/contracts-fixture.ts). The tree is generated once by the command and committed, so each
// row plants one fault in a copy and reads what the command says.

let base = "";
const scratch: string[] = [];

/** A copy of the generated, committed fixture tree, with file modes and times kept. */
function fixture(): string {
  const root = mkdtempSync(join(tmpdir(), "contracts-fixture-"));
  scratch.push(root);
  cpSync(base, root, { recursive: true, preserveTimestamps: true });
  return root;
}

/** Registers, in fixture-doc, a step that writes Go at `out` from the emitted document. */
function registerGoTypes(root: string, out: string, args = "") {
  const step = [
    "  - id: gotypes-fixture",
    "    kind: generator",
    "    generator: {kind: toolchain, name: go, pin: gomod/go.mod}",
    `    run: "go run ./cmd/gotypes --document {out}/doc/emitted.json --out {out}/${out}${args}"`,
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

beforeAll(() => {
  base = generatedTree();
  scratch.push(base);
}, 120_000);

afterAll(() => {
  for (const root of scratch) rmSync(root, { force: true, recursive: true });
});

describe("bun run contracts", () => {
  test("one write carries a TypeScript constant through the generated Go into the emitted document", () => {
    const root = fixture();
    edit(root, "packages/contracts/src/consts.ts", '"A"', '"B"');
    expect(run(root, []).exitCode).toBe(0);
    expect(readFileSync(join(root, "gomod/consts/generated.go"), "utf8")).toContain(
      'const Sign = "B"'
    );
    expect(JSON.parse(readFileSync(join(root, "doc/emitted.json"), "utf8")).sign).toBe("B");
    expect(
      JSON.parse(
        readFileSync(join(root, "packages/contracts/generated/fixture-doc/derived.json"), "utf8")
      ).sign
    ).toBe("B");
    const checked = run(root, ["--check"]);
    expect(checked.stderr).toBe("");
    expect(checked.exitCode).toBe(0);
  }, 120_000);

  // gomod/consts holds no file until the generator writes one, so only the import path of the
  // emitter's package names it: the emitter must still run after the generator. Here the
  // generator writes nothing else the emitter reads, and its entry sorts after the emitter's, so
  // no other edge and no file order puts it first.
  test("a first write, before any generated file exists, writes the generator's Go before compiling the emitter", () => {
    const root = fixture();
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
    const done = run(root, []);
    expect(done.stderr).toBe("");
    expect(done.exitCode).toBe(0);
    expect(JSON.parse(readFileSync(join(root, "doc/emitted.json"), "utf8")).sign).toBe("A");
  }, 120_000);

  // A step that writes Go from the emitted document runs after the emitter. Its Go is in no
  // package the emitter compiles, so no edge runs the emitter after it, and its list is read
  // where it runs (cwd gomod, where `go run ./cmd/gotypes` resolves).
  test("a step that writes Go from the emitted document into a package the emitter does not import runs after the emitter", () => {
    const root = fixture();
    registerGoTypes(root, "othermod/types.gen.go");
    const written = run(root, []);
    expect(written.stderr).toBe("");
    expect(written.exitCode).toBe(0);
    expect(readFileSync(join(root, "othermod/types.gen.go"), "utf8")).toContain(
      'const EmittedSign = "A"'
    );
    const checked = run(root, ["--check"]);
    expect(checked.stderr).toBe("");
    expect(checked.exitCode).toBe(0);
  }, 120_000);

  test("a step that writes Go from the emitted document into a package the emitter imports is a cycle", () => {
    const root = fixture();
    registerGoTypes(root, "gomod/consts/emitted.go", " --package consts");
    const done = run(root, []);
    expect(done.exitCode).not.toBe(0);
    expect(done.stderr).toContain("cycle");
    expect(done.stderr).toContain("emit-fixture");
    expect(done.stderr).toContain("gotypes-fixture");
  }, 120_000);

  test("writes a stamp of every input it read, with the register and Go package directories it listed", () => {
    const root = fixture();
    expect(run(root, []).exitCode).toBe(0);
    const stamp = stampOf(root);
    expect(Object.keys(stamp.files)).toEqual(
      expect.arrayContaining([
        "packages/contracts/src/consts.ts",
        "packages/contracts/scripts/gen-go.ts",
        "packages/contracts/package.json",
        "gomod/consts/generated.go",
        "gomod/pages/pages.json",
        "gomod/cmd/emit/main.go",
        "contracts/register/fixture-doc.yaml",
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
    const root = fixture();
    expect(run(root, []).exitCode).toBe(0);
    const recorded = stampOf(root).listings["contracts/register"].sha256;
    expect(listingDigest(root, "contracts/register", false)).toBe(recorded);
    write(root, "contracts/register/fixture-added.yaml", "id: fixture-added\n");
    expect(listingDigest(root, "contracts/register", false)).not.toBe(recorded);
  }, 120_000);

  // The generator of fixture-doc, which runs after the consts step, edits the source that step
  // read: the outputs may then come from the earlier bytes, so the command writes no stamp and
  // names the input. The same tree with the generator as it was writes the stamp.
  test("an input edited while the command runs is named, and no stamp is written", () => {
    const root = fixture();
    expect(run(root, []).exitCode).toBe(0);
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
    const done = run(root, []);
    expect(done.exitCode).not.toBe(0);
    expect(done.stderr).toContain("changed while the command ran");
    expect(done.stderr).toContain("packages/contracts/src/consts.ts");
    expect(readFileSync(join(root, "packages/contracts/generated/stamp.json"), "utf8")).toBe(stamp);
  }, 120_000);

  test("refuses a flag without its value, or an unknown flag, before writing anything", () => {
    const root = fixture();
    const stamp = readFileSync(join(root, "packages/contracts/generated/stamp.json"), "utf8");
    for (const [args, named] of [
      [["--root", root, "--root"], "--root"],
      [["--root", root, "--chek"], "--chek"],
    ] as const) {
      const done = Bun.spawnSync({ cmd: [bun, command, ...args], stdout: "pipe", stderr: "pipe" });
      expect(done.exitCode).not.toBe(0);
      expect(done.stderr.toString()).toContain(named);
    }
    expect(git(root, "status", "--porcelain")).toBe("");
    expect(readFileSync(join(root, "packages/contracts/generated/stamp.json"), "utf8")).toBe(stamp);
  }, 120_000);

  test("refuses a directory as a step input before writing anything", () => {
    const root = fixture();
    edit(root, "packages/contracts/src/consts.ts", '"A"', '"B"');
    edit(root, "contracts/register/fixture-doc.yaml", "paths: [gomod/go.mod]", "paths: [gomod]");
    const done = run(root, []);
    expect(done.exitCode).not.toBe(0);
    expect(done.stderr).toContain("its input gomod is a directory");
    expect(readFileSync(join(root, "gomod/consts/generated.go"), "utf8")).toContain(
      'const Sign = "A"'
    );
  }, 120_000);

  // A step that starts a TypeScript script it declares only as an input path, with no
  // ts_closure: the module the script imports is an input too, which the stamp records.
  test("records the imports of a TypeScript script a step declares only as an input path", () => {
    const root = fixture();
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
    const done = run(root, []);
    expect(done.stderr).toBe("");
    expect(done.exitCode).toBe(0);
    expect(Object.keys(stampOf(root).files)).toContain("packages/contracts/scripts/derive-sign.ts");
  }, 120_000);

  test("names a missing go before any step runs", () => {
    const root = fixture();
    edit(root, "packages/contracts/src/consts.ts", '"A"', '"B"');
    const done = run(root, [], { PATH: dirname(bun), HOME: process.env.HOME });
    expect(done.exitCode).not.toBe(0);
    expect(done.stderr).toContain("`go`");
    expect(readFileSync(join(root, "gomod/consts/generated.go"), "utf8")).toContain(
      'const Sign = "A"'
    );
  }, 120_000);

  // The register is what the command enumerates. With none of it left, a write that said nothing
  // would leave every committed output unnamed and its stamp fresh, so it refuses and writes
  // nothing; the row above, on the same tree with its entries, is the control that it can pass.
  test("refuses an empty register before writing anything", () => {
    const root = fixture();
    const stamp = readFileSync(join(root, "packages/contracts/generated/stamp.json"), "utf8");
    for (const file of ["fixture-consts.yaml", "fixture-doc.yaml"]) {
      rmSync(join(root, "contracts/register", file));
    }
    const done = run(root, []);
    expect(done.exitCode).not.toBe(0);
    expect(done.stderr).toContain("contracts/register holds no entry");
    expect(readFileSync(join(root, "packages/contracts/generated/stamp.json"), "utf8")).toBe(stamp);
  }, 120_000);
});

describe("bun run contracts:check", () => {
  test("passes on the generated tree and prints each entry with its owner, release and readers", () => {
    const root = fixture();
    const done = run(root, ["--check"]);
    expect(done.stderr).toBe("");
    expect(done.exitCode).toBe(0);
    expect(done.stdout).toContain("fixture-consts");
    expect(done.stdout).toContain("fixture-doc");
    expect(done.stdout).toContain("owner: fixture");
    expect(done.stdout).toContain("release: fixture-v");
    expect(done.stdout).toContain("doc (releases: none)");
  }, 120_000);

  describe("register", () => {
    const cases: [string, (root: string) => void, string][] = [
      [
        "a source that does not exist",
        (root) =>
          edit(
            root,
            "contracts/register/fixture-consts.yaml",
            "paths: [packages/contracts/src/consts.ts]",
            "paths: [packages/contracts/src/gone.ts]"
          ),
        "packages/contracts/src/gone.ts",
      ],
      [
        "an entry with no release",
        (root) => edit(root, "contracts/register/fixture-doc.yaml", "release: [fixture-v]\n", ""),
        "fixture-doc: no release",
      ],
      [
        "an empty release list",
        (root) =>
          edit(root, "contracts/register/fixture-doc.yaml", "release: [fixture-v]", "release: []"),
        "fixture-doc: no release",
      ],
      [
        "a reader without releases",
        (root) =>
          edit(
            root,
            "contracts/register/fixture-doc.yaml",
            "{path: doc, releases: []}",
            "{path: doc}"
          ),
        "fixture-doc: reader doc has no releases",
      ],
      [
        "a release prefix that no release-push.sh call tags",
        (root) =>
          edit(
            root,
            "contracts/register/fixture-doc.yaml",
            "release: [fixture-v]",
            "release: [untagged-v]"
          ),
        "untagged-v",
      ],
      [
        "a reader in this repository that does not exist",
        (root) =>
          edit(
            root,
            "contracts/register/fixture-doc.yaml",
            "{path: doc, releases: []}",
            "{path: nowhere, releases: []}"
          ),
        "fixture-doc: reader nowhere does not exist",
      ],
      [
        "an entry without owner",
        (root) => edit(root, "contracts/register/fixture-doc.yaml", "owner: fixture\n", ""),
        "fixture-doc: no owner",
      ],
      [
        "an entry without baseline_path",
        (root) =>
          edit(
            root,
            "contracts/register/fixture-doc.yaml",
            "baseline_path: doc/emitted.json\n",
            ""
          ),
        "fixture-doc: no baseline_path",
      ],
      [
        "a misspelled key, which a strict schema refuses rather than drops",
        (root) =>
          edit(
            root,
            "contracts/register/fixture-consts.yaml",
            "inputs: {ts_closure:",
            "inputs: {ts-closure:"
          ),
        "contracts/register/fixture-consts.yaml is not a register entry",
      ],
      [
        "a generator step without the list of the outputs it can write",
        (root) =>
          edit(
            root,
            "contracts/register/fixture-doc.yaml",
            '    list: "bun packages/contracts/scripts/gen-api.ts --list-outputs"\n',
            ""
          ),
        "contracts/register/fixture-doc.yaml is not a register entry",
      ],
      [
        "a compatibility that is no known method",
        (root) =>
          edit(
            root,
            "contracts/register/fixture-doc.yaml",
            'compatibility: {none: "a test fixture"}',
            "compatibility: oasdif"
          ),
        "contracts/register/fixture-doc.yaml is not a register entry",
      ],
      [
        "a register file that is not YAML",
        (root) =>
          edit(
            root,
            "contracts/register/fixture-doc.yaml",
            "owner: fixture\n",
            "owner: fixture\nowner: again\n"
          ),
        "contracts/register/fixture-doc.yaml is not YAML",
      ],
      [
        "a register file not named <id>.yaml",
        (root) =>
          write(
            root,
            "contracts/register/fixture-extra.yml",
            readFileSync(join(root, "contracts/register/fixture-doc.yaml"), "utf8")
          ),
        "contracts/register/fixture-extra.yml is not a register file",
      ],
      [
        "a writer without releases",
        (root) =>
          edit(
            root,
            "contracts/register/fixture-doc.yaml",
            "writers: [{path: gomod/cmd/emit, releases: [fixture-v]}]",
            "writers: [{path: gomod/cmd/emit}]"
          ),
        "fixture-doc: writer gomod/cmd/emit has no releases",
      ],
      [
        "a reader's release prefix that no release-push.sh call tags",
        (root) =>
          edit(
            root,
            "contracts/register/fixture-doc.yaml",
            "{path: doc, releases: []}",
            "{path: doc, releases: [untagged-v]}"
          ),
        "fixture-doc: reader doc: release prefix untagged-v",
      ],
      [
        "a step that runs a TypeScript file its ts_closure does not name",
        (root) =>
          edit(
            root,
            "contracts/register/fixture-doc.yaml",
            "inputs: {ts_closure: packages/contracts/scripts/gen-api.ts, paths: [doc/emitted.json]}",
            "inputs: {paths: [doc/emitted.json]}"
          ),
        "step derive-fixture: it names packages/contracts/scripts/gen-api.ts",
      ],
      [
        "two steps that write one output",
        (root) =>
          edit(
            root,
            "contracts/register/fixture-consts.yaml",
            PAGES_OUTPUT,
            `${PAGES_OUTPUT}      - {path: ${DERIVED}}\n`
          ),
        `${DERIVED} is written by two steps, gen-go-fixture and derive-fixture`,
      ],
      [
        "a Go output with two sources that names no child that ends that",
        (root) =>
          edit(
            root,
            "contracts/register/fixture-consts.yaml",
            "exception: {child: events}}",
            "exception: {child: events}, sources: [packages/contracts/src/consts.ts, gomod/go.mod]}"
          ),
        "gomod/consts/generated.go has 2 sources and names no child that ends that",
      ],
      [
        "an output marked tracked that git does not track",
        (root) => git(root, "rm", "--cached", "-q", "doc/emitted.json"),
        "doc/emitted.json: fixture-doc marks it tracked, and git does not track it",
      ],
      [
        "a generator list that prints nothing, whose outputs are then unknown",
        (root) =>
          edit(
            root,
            "contracts/register/fixture-consts.yaml",
            'list: "bun packages/contracts/scripts/gen-go.ts --list-outputs"',
            'list: "bun -e process.exitCode=0"'
          ),
        "listed no output, so its outputs are unknown",
      ],
      [
        "a tree git cannot list, whose committed outputs are then unknown",
        (root) => rmSync(join(root, ".git"), { force: true, recursive: true }),
        "so which outputs are committed is unknown",
      ],
      [
        "a register with no entry, which enumerated nothing",
        (root) => {
          for (const file of ["fixture-consts.yaml", "fixture-doc.yaml"]) {
            rmSync(join(root, "contracts/register", file));
          }
        },
        "contracts/register holds no entry",
      ],
      [
        "a source symbol whose file does not exist",
        (root) =>
          edit(
            root,
            "contracts/register/fixture-consts.yaml",
            "symbol: packages/contracts/src/consts.ts#SIGN",
            "symbol: packages/contracts/src/gone.ts#SIGN"
          ),
        "source symbol packages/contracts/src/gone.ts#SIGN: its file does not exist",
      ],
    ];
    for (const [name, plant, named] of cases) {
      test(`fails on ${name}, naming it`, () => {
        const root = fixture();
        plant(root);
        const done = run(root, ["--check"]);
        expect(done.exitCode).not.toBe(0);
        expect(done.stderr).toContain(named);
      }, 120_000);
    }

    test("prints a reader and a writer in another repository and does not look for their paths", () => {
      const root = fixture();
      edit(
        root,
        "contracts/register/fixture-doc.yaml",
        "{path: doc, releases: []}",
        "{path: doc, releases: []}\n  - {repository: deployment, path: nowhere/at/all, releases: []}"
      );
      edit(
        root,
        "contracts/register/fixture-doc.yaml",
        "writers: [{path: gomod/cmd/emit, releases: [fixture-v]}]",
        "writers: [{path: gomod/cmd/emit, releases: [fixture-v]}, {repository: deployment, path: elsewhere, releases: [other-v]}]"
      );
      const done = run(root, ["--check"]);
      expect(done.stderr).toBe("");
      expect(done.exitCode).toBe(0);
      expect(done.stdout).toContain("deployment:nowhere/at/all (external, not read)");
      expect(done.stdout).toContain("deployment:elsewhere (external, not read)");
    }, 120_000);

    // Key order inside a step's mappings is no part of what the step runs. An `env` mapping keeps
    // the order it was written in through its load, so it is the case a text comparison fails.
    test("one step two entries declare with their keys in another order is one invocation", () => {
      const root = fixture();
      edit(
        root,
        "contracts/register/fixture-consts.yaml",
        "    inputs: {ts_closure:",
        '    env: {FIXTURE_A: "1", FIXTURE_B: "2"}\n    inputs: {ts_closure:'
      );
      write(
        root,
        "contracts/register/fixture-twin.yaml",
        readFileSync(join(root, "contracts/register/fixture-consts.yaml"), "utf8")
          .replace("id: fixture-consts", "id: fixture-twin")
          .replace('env: {FIXTURE_A: "1", FIXTURE_B: "2"}', 'env: {FIXTURE_B: "2", FIXTURE_A: "1"}')
      );
      const done = run(root, ["--check"]);
      expect(done.stderr).toBe("");
      expect(done.exitCode).toBe(0);
    }, 120_000);
  });

  describe("output inventory", () => {
    test("fails on an output the generator writes that no entry names, found through --list-outputs", () => {
      const root = fixture();
      edit(root, "contracts/register/fixture-consts.yaml", PAGES_OUTPUT, "");
      edit(
        root,
        "contracts/register/fixture-consts.yaml",
        "--only gomod/consts/generated.go,gomod/pages/pages.json",
        "--only gomod/consts/generated.go"
      );
      const done = run(root, ["--check"]);
      expect(done.exitCode).not.toBe(0);
      expect(done.stderr).toContain("gomod/pages/pages.json");
      expect(done.stderr).toContain("no entry names");
    }, 120_000);

    test("fails on a file a step writes that no entry names", () => {
      const root = fixture();
      edit(
        root,
        "packages/contracts/scripts/gen-api.ts",
        "writeFileSync(target,",
        'writeFileSync(join(dirname(target), "extra.json"), "{}\\n");\nwriteFileSync(target,'
      );
      const done = run(root, ["--check"]);
      expect(done.exitCode).not.toBe(0);
      expect(done.stderr).toContain("packages/contracts/generated/fixture-doc/extra.json");
      expect(done.stderr).toContain("no entry names");
    }, 120_000);

    // A register that names no step of a generator leaves that generator's outputs committed and
    // checked by nothing, which is how a family child ending a step would silence the check. The
    // generator itself is asked whatever the register holds, so both its outputs are named.
    test("fails on the outputs of a generator whose only entry was deleted", () => {
      const root = fixture();
      rmSync(join(root, "contracts/register/fixture-consts.yaml"));
      const done = run(root, ["--check"]);
      expect(done.exitCode).not.toBe(0);
      expect(done.stderr).toContain(
        "which `bun packages/contracts/scripts/gen-go.ts --list-outputs` lists"
      );
      expect(done.stderr).toContain("gomod/consts/generated.go");
      expect(done.stderr).toContain("gomod/pages/pages.json");
      expect(done.stderr).toContain("no entry names");
    }, 120_000);

    // The same for the generator the emitted document feeds: deleting the entry of a document
    // leaves the file it derives named by nothing.
    test("fails on the output of the document generator whose only entry was deleted", () => {
      const root = fixture();
      rmSync(join(root, "contracts/register/fixture-doc.yaml"));
      const done = run(root, ["--check"]);
      expect(done.exitCode).not.toBe(0);
      expect(done.stderr).toContain(
        "which `bun packages/contracts/scripts/gen-api.ts --list-outputs` lists"
      );
      expect(done.stderr).toContain("doc/derived.json");
      expect(done.stderr).toContain("no entry names");
    }, 120_000);
  });

  describe("graph and isolation", () => {
    test("fails on a cycle between two steps, naming both", () => {
      const root = fixture();
      edit(
        root,
        "contracts/register/fixture-consts.yaml",
        "inputs: {ts_closure: packages/contracts/scripts/gen-go.ts}",
        `inputs: {ts_closure: packages/contracts/scripts/gen-go.ts, paths: [${DERIVED}]}`
      );
      const done = run(root, ["--check"]);
      expect(done.exitCode).not.toBe(0);
      expect(done.stderr).toContain("cycle");
      expect(done.stderr).toContain("gen-go-fixture");
      expect(done.stderr).toContain("emit-fixture");
    }, 120_000);

    test("compiles the emitter from the regenerated Go, not the stale committed Go", () => {
      const root = fixture();
      edit(root, "packages/contracts/src/consts.ts", '"A"', '"B"');
      const done = run(root, ["--check"]);
      expect(done.exitCode).not.toBe(0);
      expect(done.stderr).toContain("drift: gomod/consts/generated.go");
      expect(done.stderr).toContain("drift: doc/emitted.json");
    }, 120_000);

    // The emitted document copies the embedded pages.json, so it can differ from the committed
    // document only when the compile read the regenerated pages.json through the overlay.
    test("an embedded generated file is overlaid: the emitted document that embeds it is named", () => {
      const root = fixture();
      edit(root, "packages/contracts/src/consts.ts", '["/a"]', '["/a", "/b"]');
      const done = run(root, ["--check"]);
      expect(done.exitCode).not.toBe(0);
      expect(done.stderr).toContain("drift: gomod/pages/pages.json");
      expect(done.stderr).toContain("drift: doc/emitted.json");
    }, 120_000);

    // The counter-control: without the overlay the compile reads the stale committed pages.json,
    // so the embedded file's own drift is named and the document's is not. The row above can fail.
    test("with the overlay off, only the embedded file's own drift is named", async () => {
      const root = fixture();
      edit(root, "packages/contracts/src/consts.ts", '["/a"]', '["/a", "/b"]');
      const problems = await checkContracts(root, { overlay: false });
      const files = problems.map((problem) => problem.file);
      expect(files).toContain("gomod/pages/pages.json");
      expect(files).not.toContain("doc/emitted.json");
    }, 120_000);

    test("a hand-edited tracked document changes nothing a scratch generator reads", () => {
      const root = fixture();
      edit(root, "doc/emitted.json", '"sign":"A"', '"sign":"Z"');
      const done = run(root, ["--check"]);
      expect(done.exitCode).not.toBe(0);
      expect(done.stderr).toContain("drift: doc/emitted.json");
      expect(done.stderr).not.toContain(DERIVED);
    }, 120_000);

    test("fails on one step id that names two different invocations", () => {
      const root = fixture();
      write(
        root,
        "contracts/register/fixture-twin.yaml",
        readFileSync(join(root, "contracts/register/fixture-consts.yaml"), "utf8")
          .replace("id: fixture-consts", "id: fixture-twin")
          .replace("--out-root {out}", "--out-root {out} --twin")
      );
      const done = run(root, ["--check"]);
      expect(done.exitCode).not.toBe(0);
      expect(done.stderr).toContain("gen-go-fixture");
      expect(done.stderr).toContain("two different invocations");
    }, 120_000);
  });

  describe("drift", () => {
    test("fails on a hand edit of a committed generated Go file, naming it", () => {
      const root = fixture();
      write(
        root,
        "gomod/consts/generated.go",
        `${readFileSync(join(root, "gomod/consts/generated.go"), "utf8")}// hand-edited\n`
      );
      const done = run(root, ["--check"]);
      expect(done.exitCode).not.toBe(0);
      expect(done.stderr).toContain("drift: gomod/consts/generated.go");
      expect(done.stderr).toContain("bun run contracts");
    }, 120_000);
  });

  // The commit rule (docs/contracts.md): a generated file other than a Go file is a build output
  // under packages/contracts/generated/, which git ignores, unless its entry marks it tracked.
  describe("what git tracks", () => {
    test("fails on a build output that git tracks, naming it", () => {
      const root = fixture();
      git(root, "add", "-f", DERIVED);
      const done = run(root, ["--check"]);
      expect(done.exitCode).not.toBe(0);
      expect(done.stderr).toContain(`${DERIVED}: git tracks it`);
    }, 120_000);

    // The same rule for a file under packages/contracts/generated/ that no entry names: a build
    // output git ignores may lie there untracked (the stamp does), and git tracks none of it.
    test("fails on a tracked file under packages/contracts/generated/ that no entry names, naming it", () => {
      const root = fixture();
      const extra = "packages/contracts/generated/fixture-doc/extra.json";
      write(root, extra, "{}\n");
      const ignored = run(root, ["--check"]);
      expect(ignored.stderr).toBe("");
      expect(ignored.exitCode).toBe(0);
      git(root, "add", "-f", extra);
      const done = run(root, ["--check"]);
      expect(done.exitCode).not.toBe(0);
      expect(done.stderr).toContain(`${extra}: git tracks it`);
    }, 120_000);

    test("fails on a tracked output whose entry no longer marks it tracked, naming it", () => {
      const root = fixture();
      edit(
        root,
        "contracts/register/fixture-consts.yaml",
        PAGES_OUTPUT,
        "      - {path: gomod/pages/pages.json}\n"
      );
      const done = run(root, ["--check"]);
      expect(done.exitCode).not.toBe(0);
      expect(done.stderr).toContain("gomod/pages/pages.json: git tracks it");
    }, 120_000);

    test("fails on a generated file other than Go outside packages/contracts/generated/", () => {
      const root = fixture();
      edit(root, "packages/contracts/scripts/gen-api.ts", DERIVED, "doc/derived.json");
      edit(root, "packages/contracts/scripts/gen-api.ts", DERIVED, "doc/derived.json");
      edit(
        root,
        "contracts/register/fixture-doc.yaml",
        `{path: ${DERIVED}}`,
        "{path: doc/derived.json}"
      );
      const done = run(root, ["--check"]);
      expect(done.exitCode).not.toBe(0);
      expect(done.stderr).toContain("doc/derived.json: a build output outside");
    }, 120_000);

    // The generator itself splits the header, so the committed file is what it writes and only
    // the header rule can name it.
    test("fails on a committed Go file whose generated mark is split over two lines", () => {
      const root = fixture();
      edit(
        root,
        "packages/contracts/scripts/gen-go.ts",
        "// Code generated by packages/contracts/scripts/gen-go.ts. DO NOT EDIT.",
        "// Code generated by packages/contracts/scripts/gen-go.ts.\n// DO NOT EDIT."
      );
      expect(run(root, []).exitCode).toBe(0);
      const done = run(root, ["--check"]);
      expect(done.exitCode).not.toBe(0);
      expect(done.stderr).toContain("gomod/consts/generated.go: the committed Go file has no line");
      expect(done.stderr).not.toContain("drift: gomod/consts/generated.go");
    }, 120_000);
  });

  describe("pins", () => {
    test("fails on an npm generator pinned with a range", () => {
      const root = fixture();
      edit(root, "packages/contracts/package.json", '"7.13.0"', '"^7.13.0"');
      const done = run(root, ["--check"]);
      expect(done.exitCode).not.toBe(0);
      expect(done.stderr).toContain("openapi-typescript");
      expect(done.stderr).toContain("^7.13.0");
    }, 120_000);

    test("fails on a step that writes Go from TypeScript without gen-go.ts", () => {
      const root = fixture();
      edit(
        root,
        "contracts/register/fixture-consts.yaml",
        "generator: {kind: script, script: packages/contracts/scripts/gen-go.ts}",
        "generator: {kind: npm, package: openapi-typescript, pin: packages/contracts/package.json}"
      );
      const done = run(root, ["--check"]);
      expect(done.exitCode).not.toBe(0);
      expect(done.stderr).toContain("gomod/consts/generated.go");
      expect(done.stderr).toContain("writes Go from TypeScript");
    }, 120_000);

    test("fails on a gen-go.ts Go output that names no child that ends it", () => {
      const root = fixture();
      edit(root, "contracts/register/fixture-consts.yaml", ", exception: {child: events}", "");
      const done = run(root, ["--check"]);
      expect(done.exitCode).not.toBe(0);
      expect(done.stderr).toContain("gomod/consts/generated.go");
      expect(done.stderr).toContain("writes Go from TypeScript");
    }, 120_000);

    // A pin names a module by its path, never by a pattern of it. The derive step writes no Go, so
    // the Go-from-TypeScript rule says nothing here, and go reads no gomod/pin.mod.
    const npmGenerator =
      "generator: {kind: npm, package: openapi-typescript, pin: packages/contracts/package.json}";
    const goLibrary =
      'generator: {kind: go-library, module: "github.com/a+b/lib", pin: gomod/pin.mod}';

    test("fails on a Go library whose module is required only as a pattern of it would read", () => {
      const root = fixture();
      edit(root, "contracts/register/fixture-doc.yaml", npmGenerator, goLibrary);
      write(root, "gomod/pin.mod", "module fixturepin\n\nrequire github.com/aab/lib v1.0.0\n");
      const done = run(root, ["--check"]);
      expect(done.exitCode).not.toBe(0);
      expect(done.stderr).toContain("github.com/a+b/lib is not required in gomod/pin.mod");
    }, 120_000);

    test("passes on a Go library its pin requires by its exact path", () => {
      const root = fixture();
      edit(root, "contracts/register/fixture-doc.yaml", npmGenerator, goLibrary);
      write(root, "gomod/pin.mod", "module fixturepin\n\nrequire github.com/a+b/lib v1.0.0\n");
      const done = run(root, ["--check"]);
      expect(done.stderr).toBe("");
      expect(done.exitCode).toBe(0);
    }, 120_000);

    // A Go tool is pinned by a tool directive of its whole path: the start of a longer tool's path
    // is another tool.
    test("fails on a Go tool whose path only starts the tool tools/go.mod names", () => {
      const root = fixture();
      edit(
        root,
        "contracts/register/fixture-doc.yaml",
        npmGenerator,
        "generator: {kind: go-tool, module: github.com/x/gen}"
      );
      write(
        root,
        "tools/go.mod",
        "module fixturetools\n\ngo 1.22\n\ntool github.com/x/gen/v2/cmd/gen\n"
      );
      const done = run(root, ["--check"]);
      expect(done.exitCode).not.toBe(0);
      expect(done.stderr).toContain("github.com/x/gen has no tool directive in tools/go.mod");
    }, 120_000);

    test("passes on a Go tool tools/go.mod names by its whole path", () => {
      const root = fixture();
      edit(
        root,
        "contracts/register/fixture-doc.yaml",
        npmGenerator,
        "generator: {kind: go-tool, module: github.com/x/gen/v2/cmd/gen}"
      );
      write(
        root,
        "tools/go.mod",
        "module fixturetools\n\ngo 1.22\n\ntool github.com/x/gen/v2/cmd/gen\n"
      );
      const done = run(root, ["--check"]);
      expect(done.stderr).toBe("");
      expect(done.exitCode).toBe(0);
    }, 120_000);
  });

  test("writes nothing into the tree", () => {
    const root = fixture();
    edit(root, "packages/contracts/src/consts.ts", '"A"', '"B"');
    const stamp = readFileSync(join(root, "packages/contracts/generated/stamp.json"), "utf8");
    run(root, ["--check"]);
    expect(git(root, "status", "--porcelain")).toBe(" M packages/contracts/src/consts.ts\n");
    expect(readFileSync(join(root, "packages/contracts/generated/stamp.json"), "utf8")).toBe(stamp);
  }, 120_000);
});
