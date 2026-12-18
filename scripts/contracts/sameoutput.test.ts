import { describe, expect, test } from "bun:test";
import { readFileSync, rmSync } from "node:fs";
import { comparisonSources } from "./comparison-sources";
import { copy, passes, refuses, registerAt, treeWith } from "./copy-fixture";
import { fixtureSuite, write } from "./fixture";

const suite = fixtureSuite("contracts-sameoutput");
const TS = "packages/pi-shared/src/sameoutput/planted-copy.ts";
const ROWS = "packages/pi-shared/src/sameoutput/rows.json";
const GO = "packages/daemon/internal/notify/sameoutput_planted_test.go";
const GO_EXACT = "packages/daemon/internal/notify/sameoutput_test.go";
const GO_PRODUCTION = "packages/daemon/internal/notify/sameoutput_planted.go";
const GO_ROWS = "packages/daemon/internal/notify/sameoutput_rows.json";
const old = 'import { z } from "zod";\nexport const Old = z.object({ wa: z.string() });\n';
const anonymous = "export function make() { return z.array(z.object({ wa: z.string() })); }\n";
function metadata(
  root: string,
  symbol: string,
  renamed?: { name: string; file: string },
  path = ROWS,
  lines?: string
) {
  const sourcePath = path === GO_ROWS ? "planted/before.go" : "planted/before.ts";
  const source =
    path === GO_ROWS
      ? `package notify\ntype ${symbol} struct { A string \`json:"wa"\` }\n`
      : lines === undefined
        ? old.replaceAll("Old", symbol)
        : `import { z } from "zod";\nfunction ${symbol}() {\n  return z.array(z.object({ wa: z.string() }));\n}\n`;
  write(root, sourcePath, source);
  suite.git(root, "add", sourcePath);
  suite.git(root, "commit", "--allow-empty", "-qm", "old comparison declaration");
  const merge_base = suite.git(root, "rev-parse", "HEAD").trim();
  rmSync(`${root}/${sourcePath}`);
  write(
    root,
    path,
    JSON.stringify({
      merge_base,
      comparison: [{ row: "test-old", file: "planted-copy.ts" }],
      rows: [
        {
          row: "test-old",
          path: sourcePath,
          symbol,
          ...(renamed === undefined ? {} : { renamed }),
          ...(lines === undefined ? {} : { lines }),
        },
      ],
    })
  );
}
function namedTree() {
  const root = treeWith(suite, "copies: []\n", { [TS]: old });
  metadata(root, "Old");
  return root;
}

describe("sameoutput metadata", () => {
  test("fails on a zod copy that rows.json does not name, even in a comparison file", () => {
    const root = treeWith(suite, "copies: []\n", { [TS]: old });
    metadata(root, "Another");
    refuses(
      suite.run(root, ["--check"]),
      "sameoutput TS unlisted",
      TS,
      "fixture-schema",
      "schema Widget",
      "unlisted"
    );
  }, 120_000);
  test("fails on an unnamed zod copy under sameoutput", () => {
    const root = treeWith(suite, "copies: []\n", {
      [TS]: `import { z } from "zod";\n${anonymous}`,
    });
    metadata(root, "Another");
    refuses(
      suite.run(root, ["--check"]),
      "sameoutput anonymous TS",
      `${TS}#make/object`,
      "schema Widget",
      "unlisted"
    );
  }, 120_000);
  test("fails on a Go copy that sameoutput_rows.json does not name", () => {
    const root = treeWith(suite, "copies: []\n", {
      [GO]: 'package notify\ntype Old struct { A string `json:"wa"` }\n',
    });
    metadata(root, "Another", undefined, GO_ROWS);
    refuses(
      suite.run(root, ["--check"]),
      "sameoutput Go unlisted",
      GO,
      "fixture-schema",
      "schema Widget",
      "unlisted"
    );
  }, 120_000);
  test("fails on an unnamed Go copy under sameoutput_", () => {
    const root = treeWith(suite, "copies: []\n", {
      [GO]: 'package notify\nfunc use() { var value struct { A string `json:"wa"` }; _ = value }\n',
    });
    metadata(root, "Another", undefined, GO_ROWS);
    refuses(
      suite.run(root, ["--check"]),
      "sameoutput anonymous Go",
      `${GO}#value/struct`,
      "schema Widget",
      "unlisted"
    );
  }, 120_000);
  test("retargets the row to one old declaration and prints its row id", () => {
    const root = namedTree();
    const done = suite.run(root, ["--check"]);
    passes(done, "retargeted row");
    expect(done.stdout).toContain(`sameoutput row test-old: ${TS}#Old`);
    expect(done.stdout).toContain("planted/before.ts#Old");
  }, 120_000);
  test("names a Go declaration with sibling sameoutput_rows.json", () => {
    const root = treeWith(suite, "copies: []\n", {
      [GO]: 'package notify\ntype Old struct { A string `json:"wa"` }\n',
    });
    metadata(root, "Old", undefined, GO_ROWS);
    const done = suite.run(root, ["--check"]);
    passes(done, "named Go old declaration");
    expect(done.stdout).toContain(`sameoutput row test-old: ${GO}#Old`);
  }, 120_000);
  test("names a Go declaration in a file named exactly sameoutput_test.go", () => {
    const root = treeWith(suite, "copies: []\n", {
      [GO_EXACT]: 'package notify\ntype Old struct { A string `json:"wa"` }\n',
    });
    metadata(root, "Old", undefined, GO_ROWS);
    const done = suite.run(root, ["--check"]);
    passes(done, "named Go old declaration in sameoutput_test.go");
    expect(done.stdout).toContain(`sameoutput row test-old: ${GO_EXACT}#Old`);
  }, 120_000);
  test("fails on the Go declaration sameoutput_rows.json names in a production sameoutput_ file", () => {
    const root = treeWith(suite, "copies: []\n", {
      [GO_PRODUCTION]: 'package notify\ntype Old struct { A string `json:"wa"` }\n',
    });
    metadata(root, "Old", undefined, GO_ROWS);
    refuses(
      suite.run(root, ["--check"]),
      "production sameoutput_ Go file",
      `unlisted structural match of fixture-schema schema Widget: ${GO_PRODUCTION}#Old`
    );
  }, 120_000);
  test("exempts a renamed declaration by its new name and file", () => {
    const root = namedTree();
    write(root, TS, old.replaceAll("Old", "Renamed"));
    metadata(root, "Old", { name: "Renamed", file: TS });
    const done = suite.run(root, ["--check"]);
    passes(done, "renamed row");
    expect(done.stdout).toContain(`sameoutput row test-old: ${TS}#Renamed`);
  }, 120_000);
  test("does not exempt a renamed declaration by its old symbol", () => {
    const root = namedTree();
    write(root, TS, old.replaceAll("Old", "Renamed"));
    refuses(suite.run(root, ["--check"]), "renamed name removed", `${TS}#Renamed`, "unlisted");
  }, 120_000);
  test("a renamed row leaves a newly planted old spelling and anonymous object visible", () => {
    const root = namedTree();
    write(
      root,
      TS,
      `${old.replaceAll("Old", "Renamed")}export function Old() { return z.array(z.object({ wa: z.string() })); }\n`
    );
    metadata(root, "Old", { name: "Renamed", file: TS });
    refuses(suite.run(root, ["--check"]), "old spelling planted", `${TS}#Old/object`, "unlisted");
  }, 120_000);
  test("one row never exempts every occurrence of a spelling", () => {
    const root = namedTree();
    write(root, TS, `${old}{ const Old = z.object({ wa: z.string() }); }\n`);
    refuses(
      suite.run(root, ["--check"]),
      "duplicate old spelling",
      `${TS}#Old`,
      "unlisted",
      "ambiguous"
    );
  }, 120_000);
  test("renamed metadata does not exempt another file", () => {
    const root = namedTree();
    const other = "packages/pi-shared/src/sameoutput/other.ts";
    write(root, other, old.replaceAll("Old", "Renamed"));
    metadata(root, "Old", { name: "Renamed", file: other });
    refuses(suite.run(root, ["--check"]), "renamed file confinement", `${TS}#Old`, "unlisted");
  }, 120_000);
  test("a partial-function row exempts only declarations within its moved function", () => {
    const root = namedTree();
    write(
      root,
      TS,
      'import { z } from "zod";\nfunction movedPart() { return z.array(z.object({ wa: z.string() })); }\nexport const Planted = z.object({ wa: z.string() });\n'
    );
    metadata(root, "before", { name: "movedPart", file: TS }, ROWS, "3-3");
    const done = suite.run(root, ["--check"]);
    refuses(done, "partial function scope", `${TS}#Planted`, "unlisted");
    expect(done.stderr).not.toContain(
      `unlisted structural match of fixture-schema schema Widget: ${TS}#movedPart/object`
    );
    expect(done.stdout).toContain("sameoutput row test-old:");
    expect(done.stdout).toContain("lines 3-3");
  }, 120_000);
  for (const list of ["copies", "kept_names", "kept_matches"] as const) {
    test(`refuses a ${list} row pointing into sameoutput`, () => {
      const root = namedTree();
      const row =
        list === "copies"
          ? copy(TS, "Old")
          : `{path: ${TS}, symbol: Old, ${list === "kept_matches" ? "schema: Widget, " : ""}reason: another contract}`;
      registerAt(root, `${list}:\n  - ${row}\n`);
      refuses(
        suite.run(root, ["--check"]),
        `forbidden ${list}`,
        `${list} row ${TS}#Old`,
        "a register list cannot name a sameoutput file; only its metadata may name the old declaration"
      );
    }, 120_000);
  }
  test("refuses a list row naming a sameoutput_ Go file", () => {
    const root = treeWith(suite, `copies:\n  - ${copy(GO, "Old")}\n`, {
      [GO]: 'package notify\ntype Old struct { A string `json:"wa"` }\n',
    });
    metadata(root, "Old", undefined, GO_ROWS);
    refuses(
      suite.run(root, ["--check"]),
      "forbidden sibling-file row",
      `copies row ${GO}#Old`,
      "a register list cannot name a sameoutput file; only its metadata may name the old declaration"
    );
  }, 120_000);
});

describe("immutable comparison-source inputs", () => {
  test("derives and deduplicates both metadata forms through the checker's reader", () => {
    const root = namedTree();
    write(root, GO, "package notify\n");
    metadata(root, "Prior", undefined, GO_ROWS);
    const first = JSON.parse(readFileSync(`${root}/${ROWS}`, "utf8"));
    const second = JSON.parse(readFileSync(`${root}/${GO_ROWS}`, "utf8"));
    write(root, "another/sameoutput/rows.json", JSON.stringify(first));
    expect(comparisonSources(root)).toEqual(
      [...new Set([first.merge_base, second.merge_base])].sort()
    );
  });

  test("refuses unreadable metadata instead of supplying an incomplete fetch set", () => {
    const root = namedTree();
    write(root, ROWS, '{"merge_base":"not-a-commit","rows":[]}');
    expect(() => comparisonSources(root)).toThrow(ROWS);
  });
});
