import { describe, expect, test } from "bun:test";
import { mkdirSync, readFileSync, renameSync, rmSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { edit, FIXTURE_FILES, fixtureSuite, write } from "./fixture";

// The case-table rules of `bun run contracts:check` (docs/contracts.md, "Case tables"), each row
// planting one fault in a copy of the generated, committed fixture tree (fixture.ts), whose
// origin/main is the commit the tree was generated in. The suite's tree registers one case table on
// fixture-consts, `compatibility: cases`, with a Go reader and a TypeScript reader that both read
// it; neither is ever compiled or run, since the check reads their text.

const TABLE = "gomod/sign/testdata/cases/sign-rule.json";
const GO_READER = "gomod/sign/sign_test.go";
const TS_READER = "packages/contracts/src/sign-rule.test.ts";
const CONSTS = "contracts/register/fixture-consts.yaml";
const DOC = "contracts/register/fixture-doc.yaml";

/** A case table of `rule` holding `cases`. */
function table(rule: string, cases: { name: string; input: unknown; want: unknown }[]) {
  return `${JSON.stringify({ rule, source: "packages/contracts/src/consts.ts#SIGN", cases }, null, 2)}\n`;
}

const SIGN_CASES = [
  { name: "a plain sign", input: "A", want: "A" },
  { name: "no sign", input: null, want: null },
  { name: "a long sign", input: "ABC", want: "ABC" },
];

const HARNESS = '"github.com/sjawhar/envoy/contracttest"';

/** A Go reader of the table at `path`, importing `harness` (an import spec), calling `call`.Cases. */
function goReader(path: string, harness = HARNESS, call = "contracttest") {
  return `package sign

import (
\t"encoding/json"
\t"testing"

\t${harness}
)

func TestSign(t *testing.T) {
\t${call}.Cases(t, "${path}", func(t *testing.T, input json.RawMessage) any {
\t\treturn input
\t})
}
`;
}

/** The register line of a table and its readers. */
function casesBlock(path: string, readers: string[]) {
  return `cases:\n  - {path: ${path}, readers: [${readers.join(", ")}]}\n`;
}

const NONE = 'compatibility: {none: "a test fixture"}\n';

const suite = fixtureSuite("contracts-cases", {
  [TABLE]: table("sign-rule", SIGN_CASES),
  [GO_READER]: goReader(TABLE),
  [TS_READER]: `import { cases } from "@legion/test-fixtures/contracts";\n\ncases("${TABLE}", (input) => input);\n`,
  [CONSTS]: (FIXTURE_FILES[CONSTS] as string).replace(
    NONE,
    `${casesBlock(TABLE, [GO_READER, TS_READER])}compatibility: cases\n`
  ),
});

function failsNaming(root: string, ...named: string[]) {
  const done = suite.run(root, ["--check"]);
  expect(done.exitCode).not.toBe(0);
  for (const part of named) expect(done.stderr).toContain(part);
}

function passes(root: string) {
  const done = suite.run(root, ["--check"]);
  expect(done.stderr).toBe("");
  expect(done.exitCode).toBe(0);
}

/** Rewrites the cases of the table at `path` with `change`. */
function editCases(
  root: string,
  path: string,
  change: (cases: { name: string; input: unknown; want: unknown }[]) => unknown[]
) {
  const parsed = JSON.parse(readFileSync(join(root, path), "utf8"));
  writeFileSync(
    join(root, path),
    `${JSON.stringify({ ...parsed, cases: change(parsed.cases) }, null, 2)}\n`
  );
}

describe("bun run contracts:check's case tables", () => {
  test("passes on a cases entry whose table a Go reader and a TypeScript reader both read", () => {
    passes(suite.copy());
  }, 120_000);

  // A named table that is missing, not JSON or not of the table's shape fails, naming it.
  describe("a named table", () => {
    test("fails on a named case table that is missing", () => {
      const root = suite.copy();
      rmSync(join(root, TABLE));
      failsNaming(root, `case table ${TABLE} does not exist`, "fixture-consts");
    }, 120_000);

    test("fails on a named case table that is malformed", () => {
      const malformed: [(root: string) => void, string, ...string[]][] = [
        [(root) => write(root, TABLE, "{ not json\n"), "is not JSON"],
        [
          // a case without want, though null is a value it could hold
          (root) => editCases(root, TABLE, (cases) => [...cases, { name: "no want", input: null }]),
          "is malformed",
          "cases[3].want",
        ],
        [
          (root) => editCases(root, TABLE, (cases) => [...cases, { name: "no input", want: null }]),
          "is malformed",
          "cases[3].input",
        ],
        [
          (root) => editCases(root, TABLE, (cases) => [...cases, { ...cases[0] }]),
          "is malformed",
          "two cases are named a plain sign",
        ],
        [
          (root) => edit(root, TABLE, '"rule": "sign-rule"', '"rule": ""'),
          "is malformed",
          "at rule",
        ],
        [
          (root) => edit(root, TABLE, '"rule": "sign-rule"', '"rule": "other-rule"'),
          "is malformed",
          "its rule other-rule is not its file name",
        ],
        [
          (root) => edit(root, TABLE, '"rule": "sign-rule"', '"rule": "sign-rule "'),
          "is malformed",
          "is not its file name",
        ],
        [
          (root) => edit(root, TABLE, '"source": ', '"note": "x", "source": '),
          "is malformed",
          "note",
        ],
      ];
      for (const [plant, what, ...named] of malformed) {
        const root = suite.copy();
        plant(root);
        failsNaming(root, `case table ${TABLE} ${what}`, ...named);
      }
    }, 300_000);

    test("fails on a named case table whose cases array is empty", () => {
      const root = suite.copy();
      editCases(root, TABLE, () => []);
      failsNaming(root, `case table ${TABLE} is malformed`, "cases");
    }, 120_000);
  });

  // Each declared reader calls the harness with the table's literal path.
  describe("a declared reader", () => {
    test("fails on a table that a declared reader does not read", () => {
      const unread: [string, (root: string) => void, string][] = [
        [
          "a Go reader with no contracttest.Cases call",
          (root) => write(root, GO_READER, "package sign\n"),
          GO_READER,
        ],
        [
          "a Go reader whose call is a comment",
          (root) => edit(root, GO_READER, "\tcontracttest.Cases(t,", "\t// contracttest.Cases(t,"),
          GO_READER,
        ],
        [
          "a Go reader that reads another path",
          (root) => edit(root, GO_READER, `"${TABLE}"`, '"gomod/sign/testdata/cases/other.json"'),
          GO_READER,
        ],
        [
          "a TypeScript reader that reads another path",
          (root) => edit(root, TS_READER, `"${TABLE}"`, '"gomod/sign/testdata/cases/other.json"'),
          TS_READER,
        ],
        ["a reader that does not exist", (root) => rmSync(join(root, TS_READER)), TS_READER],
      ];
      for (const [, plant, reader] of unread) {
        const root = suite.copy();
        plant(root);
        failsNaming(root, `case table ${TABLE}`, `reader ${reader}`);
      }
    }, 300_000);

    // A reader is read as code, so the text of a former call held in a string, which still
    // compiles, reads nothing.
    test("fails on a reader whose call is only the text of a string", () => {
      const call = `contracttest.Cases(t, "${TABLE}", func(t *testing.T, input json.RawMessage) any {\n\t\treturn input\n\t})`;
      const inert: [string, string, string][] = [
        [
          "a Go reader whose call is the text of a raw string",
          GO_READER,
          `package sign\n\nimport "testing"\n\nfunc TestSign(t *testing.T) {\n\tconst recordedCall = \`${call}\`\n\t_ = recordedCall\n}\n`,
        ],
        [
          "a Go reader whose call is the text of an interpreted string",
          GO_READER,
          `package sign\n\nimport "testing"\n\nfunc TestSign(t *testing.T) {\n\tconst recordedCall = "contracttest.Cases(t, \`${TABLE}\`, nil)"\n\t_ = recordedCall\n}\n`,
        ],
        [
          "a TypeScript reader whose call is the text of a quoted string",
          TS_READER,
          `const recordedCall = 'cases("${TABLE}", (input) => input);';\nvoid recordedCall;\n`,
        ],
      ];
      for (const [, reader, text] of inert) {
        const root = suite.copy();
        write(root, reader, text);
        failsNaming(root, `case table ${TABLE}: reader ${reader} does not call`);
      }
    }, 300_000);

    test("passes on readers that pass the table's path as a raw string and a template literal", () => {
      const root = suite.copy();
      edit(root, GO_READER, `"${TABLE}"`, `\`${TABLE}\``);
      edit(root, TS_READER, `"${TABLE}"`, `\`${TABLE}\``);
      passes(root);
    }, 120_000);

    // A reader's call reaches the harness only through the reader's own import of it, so a call
    // to a function of the same name from elsewhere reads nothing.
    test("fails on a reader whose call does not reach the harness it imports", () => {
      const unbound: [string, string, string][] = [
        [
          "a TypeScript reader that calls a cases function of its own",
          TS_READER,
          `function cases(path: string, read: (input: unknown) => unknown) {\n  void [path, read];\n}\n\ncases("${TABLE}", (input) => input);\n`,
        ],
        [
          "a TypeScript reader that imports cases as a type alone",
          TS_READER,
          `import type { cases } from "@legion/test-fixtures/contracts";\n\ncases("${TABLE}", (input) => input);\n`,
        ],
        [
          "a TypeScript reader that imports cases from another module",
          TS_READER,
          `import { cases } from "./local-cases";\n\ncases("${TABLE}", (input) => input);\n`,
        ],
        [
          "a Go reader that does not import contracttest",
          GO_READER,
          goReader(TABLE, '"github.com/sjawhar/envoy/othertest"'),
        ],
        ["a Go reader that imports contracttest as _", GO_READER, goReader(TABLE, `_ ${HARNESS}`)],
      ];
      for (const [, reader, text] of unbound) {
        const root = suite.copy();
        write(root, reader, text);
        failsNaming(root, `case table ${TABLE}: reader ${reader} does not call`);
      }
    }, 360_000);

    test("passes on readers that import the harness under another name", () => {
      const named = suite.copy();
      write(named, GO_READER, goReader(TABLE, `ct ${HARNESS}`, "ct"));
      write(
        named,
        TS_READER,
        `import { cases as read } from "@legion/test-fixtures/contracts";\n\nread("${TABLE}", (input) => input);\n`
      );
      passes(named);
      const namespace = suite.copy();
      write(
        namespace,
        TS_READER,
        `import * as contracts from "@legion/test-fixtures/contracts";\n\ncontracts.cases("${TABLE}", (input) => input);\n`
      );
      passes(namespace);
    }, 240_000);

    // Go reads a test file only where the plain test build compiles it: a name that starts with _
    // or ., a system name suffix, or a build constraint leaves the reader out on some system.
    test("fails on a Go reader the test build leaves out", () => {
      const left: [string, string, string][] = [
        ["gomod/sign/_sign_test.go", goReader(TABLE), "its name starts with _ or ."],
        ["gomod/sign/sign_windows_test.go", goReader(TABLE), "the system name windows"],
        ["gomod/sign/sign_linux_arm64_test.go", goReader(TABLE), "the system name arm64"],
        [
          GO_READER,
          `//go:build ignore\n\n${goReader(TABLE)}`,
          "its build constraint //go:build ignore",
        ],
        [
          GO_READER,
          `// +build linux\n\n${goReader(TABLE)}`,
          "its build constraint // +build linux",
        ],
      ];
      for (const [reader, text, named] of left) {
        const root = suite.copy();
        if (reader !== GO_READER) {
          rmSync(join(root, GO_READER));
          edit(
            root,
            CONSTS,
            casesBlock(TABLE, [GO_READER, TS_READER]),
            casesBlock(TABLE, [reader, TS_READER])
          );
        }
        write(root, reader, text);
        failsNaming(
          root,
          `case table ${TABLE}: reader ${reader} is left out of the test build`,
          named
        );
      }
    }, 360_000);
  });

  // An entry whose compatibility is `cases` names its tables, and each has a reader in each
  // language; an entry of another compatibility keeps every other rule of its tables.
  describe("the compatibility of an entry", () => {
    test("fails on a cases entry whose table lacks a reader in one language", () => {
      for (const [readers, missing] of [
        [[GO_READER], "TypeScript"],
        [[TS_READER], "Go"],
      ] as const) {
        const root = suite.copy();
        edit(
          root,
          CONSTS,
          casesBlock(TABLE, [GO_READER, TS_READER]),
          casesBlock(TABLE, [...readers])
        );
        failsNaming(root, "fixture-consts", TABLE, `no ${missing} reader`);
      }
    }, 240_000);

    test("accepts a none entry with Go-only case tables", () => {
      const root = suite.copy();
      edit(root, CONSTS, casesBlock(TABLE, [GO_READER, TS_READER]), casesBlock(TABLE, [GO_READER]));
      edit(root, CONSTS, "compatibility: cases\n", NONE);
      passes(root);
    }, 120_000);

    test("a none entry's tables keep the missing, malformed, unread and add-only rules", () => {
      const plants: [(root: string) => void, string][] = [
        [(root) => rmSync(join(root, TABLE)), `case table ${TABLE} does not exist`],
        [(root) => write(root, TABLE, "{ not json\n"), "is not JSON"],
        [(root) => write(root, GO_READER, "package sign\n"), `reader ${GO_READER}`],
        [
          (root) => editCases(root, TABLE, (cases) => cases.slice(1)),
          "rule sign-rule: case a plain sign",
        ],
      ];
      for (const [plant, named] of plants) {
        const root = suite.copy();
        edit(
          root,
          CONSTS,
          casesBlock(TABLE, [GO_READER, TS_READER]),
          casesBlock(TABLE, [GO_READER])
        );
        edit(root, CONSTS, "compatibility: cases\n", NONE);
        plant(root);
        failsNaming(root, named);
      }
    }, 300_000);

    test("fails on a cases entry with no table list", () => {
      for (const list of ["", "cases: []\n"]) {
        const root = suite.copy();
        edit(root, CONSTS, casesBlock(TABLE, [GO_READER, TS_READER]), list);
        failsNaming(root, "fixture-consts: compatibility is cases, and it names no case table");
      }
    }, 240_000);
  });

  // Cases are only added. The base is origin/main, and a table's history is its rule's,
  // across every registered table of the base.
  describe("cases are only added", () => {
    test("fails on a deleted case, naming the rule and the case", () => {
      const root = suite.copy();
      editCases(root, TABLE, (cases) => cases.filter((found) => found.name !== "no sign"));
      failsNaming(root, "rule sign-rule: case no sign", "origin/main");
    }, 120_000);

    test("fails on a case changed under the same name, naming the rule and the case", () => {
      const root = suite.copy();
      editCases(root, TABLE, (cases) =>
        cases.map((found) => (found.name === "a long sign" ? { ...found, want: "ABD" } : found))
      );
      failsNaming(root, "rule sign-rule: case a long sign", "changed");
    }, 120_000);

    test("refuses a case renamed only by trailing whitespace", () => {
      const root = suite.copy();
      editCases(root, TABLE, (cases) =>
        cases.map((found) =>
          found.name === "a plain sign" ? { ...found, name: `${found.name} ` } : found
        )
      );
      failsNaming(root, "rule sign-rule: case a plain sign", "origin/main");
    }, 120_000);

    test("passes on a case added to a table", () => {
      const root = suite.copy();
      editCases(root, TABLE, (cases) => [...cases, { name: "a new sign", input: "B", want: "B" }]);
      passes(root);
    }, 120_000);

    test("fails on a moved table with a deleted case, naming the rule and the case", () => {
      const moved = "gomod/moved/testdata/cases/sign-rule.json";
      const root = suite.copy();
      mkdirSync(dirname(join(root, moved)), { recursive: true });
      renameSync(join(root, TABLE), join(root, moved));
      edit(root, GO_READER, `"${TABLE}"`, `"${moved}"`);
      edit(root, TS_READER, `"${TABLE}"`, `"${moved}"`);
      edit(root, CONSTS, `{path: ${TABLE},`, `{path: ${moved},`);
      passes(root);
      editCases(root, moved, (cases) => cases.filter((found) => found.name !== "a plain sign"));
      failsNaming(root, "rule sign-rule: case a plain sign");
    }, 240_000);

    test("fails on a table whose entry the head no longer registers, naming each case", () => {
      const root = suite.copy();
      edit(root, CONSTS, casesBlock(TABLE, [GO_READER, TS_READER]), "");
      edit(root, CONSTS, "compatibility: cases\n", NONE);
      failsNaming(root, "rule sign-rule: case a plain sign", "rule sign-rule: case no sign");
    }, 120_000);

    // A base register file is read for what the base rules compare alone, so a key a later
    // change removes from the register, which this tree's reader no longer knows, breaks nothing.
    test("reads a base register file holding a key the head's reader does not know", () => {
      const root = suite.copy();
      edit(root, CONSTS, "compatibility: cases\n", "compatibility: cases\nretired_key: gone\n");
      suite.git(root, "commit", "-qam", "a key the head removes");
      suite.git(root, "update-ref", "refs/remotes/origin/main", "HEAD");
      edit(root, CONSTS, "retired_key: gone\n", "");
      passes(root);
      editCases(root, TABLE, (cases) => cases.filter((found) => found.name !== "no sign"));
      failsNaming(root, "rule sign-rule: case no sign");
    }, 240_000);

    test("passes on a first-appearing table", () => {
      const table2 = "gomod/pages/testdata/cases/page-rule.json";
      const reader2 = "gomod/pages/pages_test.go";
      const root = suite.copy();
      write(root, table2, table("page-rule", [{ name: "one page", input: "/a", want: "/a" }]));
      write(root, reader2, goReader(table2).replace("package sign", "package pages"));
      edit(root, DOC, NONE, `${casesBlock(table2, [reader2])}${NONE}`);
      passes(root);
    }, 120_000);

    test("fails when origin/main cannot be read, naming the ref, rather than reading it as empty", () => {
      const root = suite.copy();
      suite.git(root, "update-ref", "-d", "refs/remotes/origin/main");
      failsNaming(root, "origin/main");
    }, 120_000);
  });
});
