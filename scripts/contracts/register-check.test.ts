import { describe, expect, test } from "bun:test";
import { readFileSync, rmSync } from "node:fs";
import { join } from "node:path";
import { DERIVED, edit, fixtureSuite, PAGES_OUTPUT, write } from "./fixture";

// Each row plants one fault of the register in a copy of the generated, committed fixture tree
// (scripts/contracts/fixture.ts) and reads what `bun run contracts:check` says.

const suite = fixtureSuite("contracts-register-check");

describe("bun run contracts:check", () => {
  test("passes on the generated tree and prints each entry with its owner, release and readers", () => {
    const root = suite.copy();
    const done = suite.run(root, ["--check"]);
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
        (root) => suite.git(root, "rm", "--cached", "-q", "doc/emitted.json"),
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
        const root = suite.copy();
        plant(root);
        const done = suite.run(root, ["--check"]);
        expect(done.exitCode).not.toBe(0);
        expect(done.stderr).toContain(named);
      }, 120_000);
    }

    test("prints a reader and a writer in another repository and does not look for their paths", () => {
      const root = suite.copy();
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
      const done = suite.run(root, ["--check"]);
      expect(done.stderr).toBe("");
      expect(done.exitCode).toBe(0);
      expect(done.stdout).toContain("deployment:nowhere/at/all (external, not read)");
      expect(done.stdout).toContain("deployment:elsewhere (external, not read)");
    }, 120_000);

    // Key order inside a step's mappings is no part of what the step runs. An `env` mapping keeps
    // the order it was written in through its load, so it is the case a text comparison fails.
    test("one step two entries declare with their keys in another order is one invocation", () => {
      const root = suite.copy();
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
      const done = suite.run(root, ["--check"]);
      expect(done.stderr).toBe("");
      expect(done.exitCode).toBe(0);
    }, 120_000);

    // The register is checked before any step runs, so a step that fails does not hide what is
    // wrong with the register: both are named.
    test("names a register problem when a step fails, as well as the step", () => {
      const root = suite.copy();
      edit(root, "contracts/register/fixture-doc.yaml", "owner: fixture\n", "");
      edit(
        root,
        "packages/contracts/scripts/gen-api.ts",
        "const document =",
        "process.exit(3);\nconst document ="
      );
      const done = suite.run(root, ["--check"]);
      expect(done.exitCode).not.toBe(0);
      expect(done.stderr).toContain("fixture-doc: no owner");
      expect(done.stderr).toContain("step derive-fixture");
      expect(done.stderr).toContain("exited 3");
    }, 120_000);
  });
});
