import { describe, expect, test } from "bun:test";
import { readFileSync, rmSync } from "node:fs";
import { join } from "node:path";
import { DERIVED, edit, fixtureSuite, PAGES_OUTPUT, write } from "./fixture";

// What `bun run contracts:check` compares after its steps ran into a scratch directory: every
// output named by an entry, each committed output equal to the run's, and the commit rule. Each
// row plants one fault in a copy of the generated, committed fixture tree
// (scripts/contracts/fixture.ts).

const suite = fixtureSuite("contracts-drift");

describe("bun run contracts:check", () => {
  describe("output inventory", () => {
    test("fails on an output the generator writes that no entry names, found through --list-outputs", () => {
      const root = suite.copy();
      edit(root, "contracts/register/fixture-consts.yaml", PAGES_OUTPUT, "");
      edit(
        root,
        "contracts/register/fixture-consts.yaml",
        "--only gomod/consts/generated.go,gomod/pages/pages.json",
        "--only gomod/consts/generated.go"
      );
      const done = suite.run(root, ["--check"]);
      expect(done.exitCode).not.toBe(0);
      expect(done.stderr).toContain("gomod/pages/pages.json");
      expect(done.stderr).toContain("no entry names");
    }, 120_000);

    test("fails on a file a step writes that no entry names", () => {
      const root = suite.copy();
      edit(
        root,
        "packages/contracts/scripts/gen-api.ts",
        "writeFileSync(target,",
        'writeFileSync(join(dirname(target), "extra.json"), "{}\\n");\nwriteFileSync(target,'
      );
      const done = suite.run(root, ["--check"]);
      expect(done.exitCode).not.toBe(0);
      expect(done.stderr).toContain("packages/contracts/generated/fixture-doc/extra.json");
      expect(done.stderr).toContain("no entry names");
    }, 120_000);

    // A register that names no step of a generator leaves that generator's outputs committed and
    // checked by nothing, which is how a family child ending a step would silence the check. The
    // generator itself is asked whatever the register holds, so both its outputs are named.
    test("fails on the outputs of a generator whose only entry was deleted", () => {
      const root = suite.copy();
      rmSync(join(root, "contracts/register/fixture-consts.yaml"));
      const done = suite.run(root, ["--check"]);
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
      const root = suite.copy();
      rmSync(join(root, "contracts/register/fixture-doc.yaml"));
      const done = suite.run(root, ["--check"]);
      expect(done.exitCode).not.toBe(0);
      expect(done.stderr).toContain(
        "which `bun packages/contracts/scripts/gen-api.ts --list-outputs` lists"
      );
      expect(done.stderr).toContain("doc/derived.json");
      expect(done.stderr).toContain("no entry names");
    }, 120_000);
  });

  describe("drift", () => {
    test("fails on a hand edit of a committed generated Go file, naming it", () => {
      const root = suite.copy();
      write(
        root,
        "gomod/consts/generated.go",
        `${readFileSync(join(root, "gomod/consts/generated.go"), "utf8")}// hand-edited\n`
      );
      const done = suite.run(root, ["--check"]);
      expect(done.exitCode).not.toBe(0);
      expect(done.stderr).toContain("drift: gomod/consts/generated.go");
      expect(done.stderr).toContain("bun run contracts");
    }, 120_000);
  });

  // The commit rule (docs/contracts.md): a generated file other than a Go file is a build output
  // under packages/contracts/generated/, which git ignores, unless its entry marks it tracked.
  describe("what git tracks", () => {
    test("fails on a build output that git tracks, naming it", () => {
      const root = suite.copy();
      suite.git(root, "add", "-f", DERIVED);
      const done = suite.run(root, ["--check"]);
      expect(done.exitCode).not.toBe(0);
      expect(done.stderr).toContain(`${DERIVED}: git tracks it`);
    }, 120_000);

    // The same rule for a file under packages/contracts/generated/ that no entry names: a build
    // output git ignores may lie there untracked (the stamp does), and git tracks none of it.
    test("fails on a tracked file under packages/contracts/generated/ that no entry names, naming it", () => {
      const root = suite.copy();
      const extra = "packages/contracts/generated/fixture-doc/extra.json";
      write(root, extra, "{}\n");
      const ignored = suite.run(root, ["--check"]);
      expect(ignored.stderr).toBe("");
      expect(ignored.exitCode).toBe(0);
      suite.git(root, "add", "-f", extra);
      const done = suite.run(root, ["--check"]);
      expect(done.exitCode).not.toBe(0);
      expect(done.stderr).toContain(`${extra}: git tracks it`);
    }, 120_000);

    // An entry's baseline_path names where a release made before releases attached documents
    // held its document. A tracked file there is a tracked generated file unless an entry declares
    // it a tracked output or a source: a snapshot whose delivery removed it and its mark, and that
    // came back, is named.
    test("fails on a tracked file at a baseline_path that no entry declares", () => {
      const root = suite.copy();
      const snapshot = "doc/v1-snapshot.json";
      edit(
        root,
        "contracts/register/fixture-consts.yaml",
        'baseline_path: {none: "a test fixture"}',
        `baseline_path: ${snapshot}`
      );
      const absent = suite.run(root, ["--check"]);
      expect(absent.stderr).toBe("");
      expect(absent.exitCode).toBe(0);
      write(root, snapshot, "{}\n");
      suite.git(root, "add", "-f", snapshot);
      const done = suite.run(root, ["--check"]);
      expect(done.exitCode).not.toBe(0);
      expect(done.stderr).toContain(`${snapshot}: git tracks it at fixture-consts's baseline_path`);
    }, 120_000);

    test("passes a tracked source at its own baseline_path", () => {
      const root = suite.copy();
      edit(
        root,
        "contracts/register/fixture-consts.yaml",
        'baseline_path: {none: "a test fixture"}',
        "baseline_path: packages/contracts/src/consts.ts"
      );
      const done = suite.run(root, ["--check"]);
      expect(done.stderr).toBe("");
      expect(done.exitCode).toBe(0);
    }, 120_000);

    test("fails on a tracked output whose entry no longer marks it tracked, naming it", () => {
      const root = suite.copy();
      edit(
        root,
        "contracts/register/fixture-consts.yaml",
        PAGES_OUTPUT,
        "      - {path: gomod/pages/pages.json}\n"
      );
      const done = suite.run(root, ["--check"]);
      expect(done.exitCode).not.toBe(0);
      expect(done.stderr).toContain("gomod/pages/pages.json: git tracks it");
    }, 120_000);

    test("fails on a generated file other than Go outside packages/contracts/generated/", () => {
      const root = suite.copy();
      edit(root, "packages/contracts/scripts/gen-api.ts", DERIVED, "doc/derived.json");
      edit(root, "packages/contracts/scripts/gen-api.ts", DERIVED, "doc/derived.json");
      edit(
        root,
        "contracts/register/fixture-doc.yaml",
        `{path: ${DERIVED}}`,
        "{path: doc/derived.json}"
      );
      const done = suite.run(root, ["--check"]);
      expect(done.exitCode).not.toBe(0);
      expect(done.stderr).toContain("doc/derived.json: a build output outside");
    }, 120_000);

    // The generator itself splits the header, so the committed file is what it writes and only
    // the header rule can name it.
    test("fails on a committed Go file whose generated mark is split over two lines", () => {
      const root = suite.copy();
      edit(
        root,
        "packages/contracts/scripts/gen-go.ts",
        "// Code generated by packages/contracts/scripts/gen-go.ts. DO NOT EDIT.",
        "// Code generated by packages/contracts/scripts/gen-go.ts.\n// DO NOT EDIT."
      );
      expect(suite.run(root, []).exitCode).toBe(0);
      const done = suite.run(root, ["--check"]);
      expect(done.exitCode).not.toBe(0);
      expect(done.stderr).toContain("gomod/consts/generated.go: the committed Go file has no line");
      expect(done.stderr).not.toContain("drift: gomod/consts/generated.go");
    }, 120_000);

    // A tracked mark answers the commit rule of a generated file other than Go, and waives
    // nothing of a Go output's header.
    test("fails on a Go output marked tracked whose generated mark is split over two lines", () => {
      const root = suite.copy();
      edit(
        root,
        "contracts/register/fixture-consts.yaml",
        "{path: gomod/consts/generated.go,",
        '{path: gomod/consts/generated.go, tracked: {reason: "go build reads it", child: closed-sets},'
      );
      const marked = suite.run(root, ["--check"]);
      expect(marked.stderr).toBe("");
      expect(marked.exitCode).toBe(0);
      edit(
        root,
        "packages/contracts/scripts/gen-go.ts",
        "// Code generated by packages/contracts/scripts/gen-go.ts. DO NOT EDIT.",
        "// Code generated by packages/contracts/scripts/gen-go.ts.\n// DO NOT EDIT."
      );
      expect(suite.run(root, []).exitCode).toBe(0);
      const done = suite.run(root, ["--check"]);
      expect(done.exitCode).not.toBe(0);
      expect(done.stderr).toContain("gomod/consts/generated.go: the committed Go file has no line");
      expect(done.stderr).not.toContain("drift: gomod/consts/generated.go");
    }, 240_000);
  });

  test("writes nothing into the tree", () => {
    const root = suite.copy();
    edit(root, "packages/contracts/src/consts.ts", '"A"', '"B"');
    const stamp = readFileSync(join(root, "packages/contracts/generated/stamp.json"), "utf8");
    suite.run(root, ["--check"]);
    expect(suite.git(root, "status", "--porcelain")).toBe(" M packages/contracts/src/consts.ts\n");
    expect(readFileSync(join(root, "packages/contracts/generated/stamp.json"), "utf8")).toBe(stamp);
  }, 120_000);
});
