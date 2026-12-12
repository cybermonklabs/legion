import { describe, expect, test } from "bun:test";
import { rmSync } from "node:fs";
import { passes, refuses, treeWith } from "./copy-fixture";
import { fixtureSuite, write } from "./fixture";

const suite = fixtureSuite("contracts-old-copy-boundaries");
const TS = "comparison/sameoutput/reader.ts";
const GO = "comparison/sameoutput/reader_test.go";

function captured(source: string, moved: string, language: "ts" | "go", lines?: string) {
  const sourcePath = `legacy/reader.${language === "go" ? "go" : "ts"}`;
  const target = language === "go" ? GO : TS;
  const root = treeWith(suite, "copies: []\n", { [target]: moved });
  write(root, sourcePath, source);
  suite.git(root, "add", sourcePath);
  suite.git(root, "commit", "-qm", "original reader");
  const merge_base = suite.git(root, "rev-parse", "HEAD").trim();
  rmSync(`${root}/${sourcePath}`);
  write(
    root,
    "comparison/sameoutput/rows.json",
    JSON.stringify({
      merge_base,
      rows: [
        {
          row: "old-reader",
          path: sourcePath,
          symbol: "reader",
          renamed: { name: "oldReader", file: target },
          ...(lines === undefined ? {} : { lines }),
        },
      ],
    })
  );
  return root;
}

const source =
  'import { z } from "zod";\nfunction reader() {\n  const original = z.object({ wa: z.string() });\n  return original;\n}\n';

describe("exact old-copy boundaries", () => {
  test("a new anonymous copy inside a named old function is not exempt", () => {
    const moved = source
      .replace("function reader", "function oldReader")
      .replace(
        "  return original;",
        "  const planted = [z.object({ wa: z.string() })];\n  return [original, planted];"
      );
    const done = suite.run(captured(source, moved, "ts"), ["--check"]);
    refuses(done, "nested anonymous TS copy", `${TS}#planted/object`, "unlisted structural match");
    expect(done.stderr).not.toContain(`${TS}#original`);
    expect(done.stdout).toContain(`sameoutput row old-reader: ${TS}#original`);
  }, 120_000);

  test("partial-function provenance excludes a second nested declaration", () => {
    const two = source.replace(
      "  return original;",
      "  const outside = z.object({ wa: z.string() });\n  return [original, outside];"
    );
    const done = suite.run(
      captured(two, two.replace("function reader", "function oldReader"), "ts", "3-3"),
      ["--check"]
    );
    refuses(done, "partial nested declaration", `${TS}#outside`, "unlisted structural match");
    expect(done.stderr).not.toContain(`${TS}#original`);
    expect(done.stdout).toContain(`sameoutput row old-reader: ${TS}#original`);
  }, 120_000);

  test("a renamed old function keeps exactly its original nested declaration", () => {
    const done = suite.run(
      captured(source, source.replace("function reader", "function oldReader"), "ts"),
      ["--check"]
    );
    passes(done, "renamed original nested declaration");
    expect(done.stdout).toContain(`sameoutput row old-reader: ${TS}#original`);
  }, 120_000);

  test("a new anonymous Go struct inside a named old function is not exempt", () => {
    const before =
      'package reader\nfunc reader() {\n var original struct { A string `json:"wa"` }\n _ = original\n}\n';
    const after = before
      .replace("func reader", "func oldReader")
      .replace(
        " _ = original",
        ' var planted struct { A string `json:"wa"` }\n _ = planted\n _ = original'
      );
    const done = suite.run(captured(before, after, "go"), ["--check"]);
    refuses(done, "nested anonymous Go copy", `${GO}#planted/struct`, "unlisted structural match");
    expect(done.stderr).not.toContain(`${GO}#original/struct`);
    expect(done.stdout).toContain(`sameoutput row old-reader: ${GO}#original/struct`);
  }, 120_000);

  test("metadata cannot turn a changed named declaration into an old copy", () => {
    const before = 'import { z } from "zod";\nconst reader = z.object({ other: z.string() });\n';
    const after = 'import { z } from "zod";\nconst oldReader = z.object({ wa: z.string() });\n';
    const done = suite.run(captured(before, after, "ts"), ["--check"]);
    refuses(done, "changed named old copy", `${TS}#oldReader`, "unlisted structural match");
  }, 120_000);
});
