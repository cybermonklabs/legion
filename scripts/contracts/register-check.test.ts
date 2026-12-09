import { describe, expect, test } from "bun:test";
import { readFileSync, rmSync } from "node:fs";
import { join, resolve } from "node:path";
import { type Entry, loadRegister } from "../../packages/contracts/scripts/contracts-register";
import { DERIVED, edit, fixtureSuite, PAGES_OUTPUT, write } from "./fixture";
import { resolveInputs } from "./inputs";
import { checkRegister } from "./register-check";

// Each row of "bun run contracts:check" plants one fault of the register in a copy of the
// generated, committed fixture tree (scripts/contracts/fixture.ts) and reads what
// `bun run contracts:check` says. The rows after it run checkRegister on the repository's own
// dispatch-tools entry.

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
        "an entry without family",
        (root) =>
          edit(root, "contracts/register/fixture-doc.yaml", "family: dispatch-document\n", ""),
        "fixture-doc: no family",
      ],
      [
        "an entry without compatibility",
        (root) =>
          edit(
            root,
            "contracts/register/fixture-doc.yaml",
            'compatibility: {none: "a test fixture"}\n',
            ""
          ),
        "fixture-doc: no compatibility",
      ],
      [
        "a compatibility of {none: <reason>} with no reason",
        (root) =>
          edit(
            root,
            "contracts/register/fixture-doc.yaml",
            'compatibility: {none: "a test fixture"}',
            'compatibility: {none: ""}'
          ),
        "fixture-doc: compatibility is {none: <reason>} with no reason",
      ],
      [
        "an entry with an empty source.paths",
        (root) =>
          edit(
            root,
            "contracts/register/fixture-doc.yaml",
            'paths: ["gomod/cmd/emit/**"]',
            "paths: []"
          ),
        "fixture-doc: no source paths",
      ],
      [
        "a writer in this repository that does not exist",
        (root) =>
          edit(
            root,
            "contracts/register/fixture-doc.yaml",
            "writers: [{path: gomod/cmd/emit, releases: [fixture-v]}]",
            "writers: [{path: gomod/cmd/gone, releases: [fixture-v]}]"
          ),
        "fixture-doc: writer gomod/cmd/gone does not exist",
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
      [
        "an entry that lists checks and runs no gen-reader.ts step",
        (root) =>
          edit(
            root,
            "contracts/register/fixture-doc.yaml",
            "compatibility:",
            "checks: {answers: [Signed]}\ncompatibility:"
          ),
        "fixture-doc: it lists checks, and no step of it runs packages/contracts/scripts/gen-reader.ts",
      ],
      [
        "an entry with a values output that runs no gen-reader.ts step",
        (root) =>
          edit(
            root,
            "contracts/register/fixture-doc.yaml",
            "{path: doc/emitted.json, tracked:",
            "{path: doc/emitted.json, kind: values, schema: Signed, tracked:"
          ),
        "fixture-doc: it lists a values output, and no step of it runs packages/contracts/scripts/gen-reader.ts",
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

    // An emitter entry's source paths cover each Go file of its emitter's Go closure that
    // declares a type its document carries as a component schema, by name and shape. Here the
    // emitted document carries Signed, which gomod/lib/lib.go declares outside fixture-doc's
    // source paths; gomod/pages/pages.go declares a Signed of another shape, which asks for no
    // source path. The same tree passes once the entry names lib.go.
    test("fails on a Go file declaring a type the emitted document carries that no source path covers, naming the file and the entry", () => {
      const root = suite.copy();
      edit(
        root,
        "gomod/lib/lib.go",
        'json.Marshal(map[string]string{"sign": sign, "pages": pages})',
        'json.Marshal(map[string]any{"sign": sign, "pages": pages, "components": map[string]any{"schemas": map[string]any{"Signed": map[string]any{"type": "object", "properties": map[string]any{"Sign": map[string]any{"type": "string"}}}}}})'
      );
      write(
        root,
        "gomod/lib/lib.go",
        `${readFileSync(join(root, "gomod/lib/lib.go"), "utf8")}\n// Signed is the one component schema of an emitted document.\ntype Signed struct{ Sign string }\n`
      );
      write(
        root,
        "gomod/pages/pages.go",
        `${readFileSync(join(root, "gomod/pages/pages.go"), "utf8")}\n// Signed is another shape of the component's name.\ntype Signed struct{ Page string }\n`
      );
      const written = suite.run(root, []);
      expect(written.stderr).toBe("");
      expect(written.exitCode).toBe(0);
      const done = suite.run(root, ["--check"]);
      expect(done.exitCode).not.toBe(0);
      expect(done.stderr).toContain("fixture-doc: gomod/lib/lib.go declares Signed");
      expect(done.stderr).not.toContain("gomod/pages/pages.go");
      edit(
        root,
        "contracts/register/fixture-doc.yaml",
        'paths: ["gomod/cmd/emit/**"]',
        'paths: ["gomod/cmd/emit/**", gomod/lib/lib.go]'
      );
      const covered = suite.run(root, ["--check"]);
      expect(covered.stderr).toBe("");
      expect(covered.exitCode).toBe(0);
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

  // T43: zod is a source only where every reader and writer is TypeScript. A new entry whose
  // source is a zod schema and that names a Go reader or a Go writer fails, naming the entry; the
  // gen-go.ts steps whose outputs name the child that ends them are the one transition (R4).
  describe("a zod source", () => {
    const SOURCE = "packages/contracts/src/widget.ts";
    const ENTRY = "contracts/register/fixture-zod.yaml";
    const zodEntry = (writers: string, readers: string) => `id: fixture-zod
family: fixture
owner: fixture
release: [fixture-v]
baseline_path: {none: "a test fixture"}
source:
  symbol: ${SOURCE}#WidgetSchema
  paths: [${SOURCE}]
writers: [${writers}]
readers: [${readers}]
compatibility: {none: "a test fixture"}
`;
    const TS_PLACE = `{path: ${SOURCE}, releases: [fixture-v]}`;
    const treeWith = (writers: string, readers: string) => {
      const root = suite.copy();
      write(
        root,
        SOURCE,
        'import { z } from "zod";\n\nexport const WidgetSchema = z.object({ name: z.string() });\n'
      );
      write(root, ENTRY, zodEntry(writers, readers));
      return root;
    };

    test("fails on a new zod source with a Go reader or writer", () => {
      for (const [writers, readers, place] of [
        [TS_PLACE, "{path: gomod/consts, releases: [fixture-v]}", "reader gomod/consts"],
        [
          "{path: gomod/pages/pages.go, releases: [fixture-v]}",
          TS_PLACE,
          "writer gomod/pages/pages.go",
        ],
      ] as const) {
        const done = suite.run(treeWith(writers, readers), ["--check"]);
        expect(done.exitCode).not.toBe(0);
        expect(done.stderr).toContain(
          `fixture-zod: its source ${SOURCE}#WidgetSchema is a zod schema, and its ${place} is Go`
        );
      }
    }, 240_000);

    test("passes on a zod source whose readers and writers are all TypeScript", () => {
      const done = suite.run(treeWith(TS_PLACE, TS_PLACE), ["--check"]);
      expect(done.stderr).toBe("");
      expect(done.exitCode).toBe(0);
    }, 120_000);
  });
});

// The gen-go.ts steps are the one way to write Go from TypeScript, and each output of one names
// the child that ends it. The repository's dispatch-tools entry names cli-actions-go.
describe("the gen-go.ts exception of the repository's dispatch-tools entry", () => {
  const root = resolve(import.meta.dir, "../..");

  function dispatchTools(): Entry {
    const entry = loadRegister(root).find((found) => found.id === "dispatch-tools");
    if (entry === undefined) throw new Error("the register holds no dispatch-tools entry");
    return entry;
  }

  function problems(entry: Entry) {
    return checkRegister(root, [entry], resolveInputs(root, entry.steps, { go: false }));
  }

  test("passes with the child that ends it, cli-actions-go", () => {
    const entry = dispatchTools();
    const outputs = entry.steps.flatMap((step) => step.outputs);
    expect(outputs.length).toBeGreaterThan(1);
    expect(outputs.map((output) => output.exception?.child)).toEqual(
      outputs.map(() => "cli-actions-go")
    );
    expect(problems(entry)).toEqual([]);
  }, 60_000);

  test("fails on a child that is none of those that end a gen-go.ts step, naming the output", () => {
    const entry = dispatchTools();
    const unknown: Entry = {
      ...entry,
      steps: entry.steps.map((step) => ({
        ...step,
        outputs: step.outputs.map((output) => ({
          ...output,
          exception: { child: "no-such-child" },
        })),
      })),
    };
    expect(problems(unknown)).toEqual(
      unknown.steps.flatMap((step) =>
        step.outputs.map((output) =>
          expect.objectContaining({
            kind: "pin",
            entry: "dispatch-tools",
            file: output.path,
            message: expect.stringContaining("writes Go from TypeScript"),
          })
        )
      )
    );
  }, 60_000);
});
