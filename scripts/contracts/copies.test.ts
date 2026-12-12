import { describe, expect, test } from "bun:test";
import {
  baseAt,
  COMMIT,
  COPIED,
  copied,
  copy,
  documentAt,
  ENTRY,
  fullLists,
  gadget,
  KEPT_MATCH,
  KEPT_NAME,
  passes,
  refuses,
  registerAt,
  released,
  treeWith,
  widget,
  without,
} from "./copy-fixture";
import { edit, fixtureSuite, write } from "./fixture";

const suite = fixtureSuite("contracts-copies");
const files = {
  [COPIED]: copied,
  [KEPT_NAME]: "export type Widget = { other: string };\n",
  [KEPT_MATCH]: released,
};
const listedTree = () => {
  const root = treeWith(suite, fullLists, files);
  baseAt(suite, root);
  return root;
};

describe("copy lists (T26, T41)", () => {
  test("prints copies, kept names, kept matches and frozen provenance", () => {
    const done = suite.run(listedTree(), ["--check"]);
    passes(done, "listed rows");
    for (const line of [
      "copy lists: copy fixture-schema schema Widget",
      `${COPIED}#Copied`,
      "deleting child fixture-cut",
      `kept name fixture-schema: ${KEPT_NAME}#Widget`,
      "another concept",
      `kept match fixture-schema schema Gadget: ${KEPT_MATCH}#ReleasedName`,
      "another contract",
      `frozen reader fixture-v1 (commit ${COMMIT})`,
    ])
      expect(done.stdout).toContain(line);
  }, 120_000);

  for (const [name, change, named] of [
    [
      "renames a kept name",
      (root: string) => edit(root, KEPT_NAME, "Widget", "Different"),
      [`kept_names row ${KEPT_NAME}#Widget`, "no declaration"],
    ],
    [
      "deletes a kept name",
      (root: string) => write(root, KEPT_NAME, "export {};\n"),
      [`kept_names row ${KEPT_NAME}#Widget`, "no declaration"],
    ],
    [
      "removes a kept name row",
      (root: string) =>
        registerAt(
          root,
          fullLists
            .replace(`  - {path: ${KEPT_NAME}, symbol: Widget, reason: another concept}\n`, "")
            .replace("kept_names:\n", "kept_names: []\n")
        ),
      [`${KEPT_NAME}#Widget`, "unlisted name match", "schema Widget"],
    ],
    [
      "removes a kept match row",
      (root: string) =>
        registerAt(
          root,
          `${fullLists.slice(0, fullLists.indexOf("kept_matches:"))}kept_matches: []\n`
        ),
      [`${KEPT_MATCH}#ReleasedName`, "unlisted structural match", "schema Gadget"],
    ],
    [
      "renames kind in a kept match",
      (root: string) => edit(root, KEPT_MATCH, 'json:"kind"', 'json:"different"'),
      [`kept_matches row ${KEPT_MATCH}#ReleasedName`, "no longer structurally matches", "Gadget"],
    ],
    [
      "deletes a kept match",
      (root: string) => without(root, KEPT_MATCH),
      [`kept_matches row ${KEPT_MATCH}#ReleasedName`, "no declaration"],
    ],
    [
      "removes frozen reader provenance",
      (root: string) => edit(root, ENTRY, `, provenance: {commit: ${COMMIT}}`, ""),
      ["kept_matches[0].frozen_reader.provenance", `row ${KEPT_MATCH}#ReleasedName`],
    ],
    [
      "deletes a listed copy declaration",
      (root: string) => write(root, COPIED, "export {};\n"),
      [`copies row ${COPIED}#Copied`, "no declaration"],
    ],
  ] as const) {
    test(name, () => {
      const root = listedTree();
      change(root);
      refuses(suite.run(root, ["--check"]), name, ...named);
    }, 120_000);
  }

  for (const [name, row, field] of [
    ["has no deleting child", `{path: ${COPIED}, symbol: Copied, schema: Widget}`, "child"],
    ["has no path", "{symbol: Copied, schema: Widget, child: fixture-cut}", "path"],
    ["has no symbol", `{path: ${COPIED}, schema: Widget, child: fixture-cut}`, "symbol"],
  ] as const) {
    test(`refuses a copies row that ${name}`, () => {
      const root = treeWith(suite, `copies:\n  - ${row}\n`, { [COPIED]: copied });
      refuses(suite.run(root, ["--check"]), name, `copies[0].${field}`, "row ");
    }, 120_000);
  }

  test("requires at when a file holds two declarations of its symbol", () => {
    const root = treeWith(suite, `copies:\n  - ${copy()}\n`, {
      [COPIED]: `${copied}{ const Copied = 1; }\n`,
    });
    refuses(
      suite.run(root, ["--check"]),
      "ambiguous at",
      `copies row ${COPIED}#Copied`,
      "ambiguous",
      "at"
    );
  }, 120_000);

  test("rejects a stale at locator", () => {
    const root = treeWith(
      suite,
      `copies:\n  - ${copy(COPIED, "Copied", "Widget", "const Copied = gone;")}\n`,
      { [COPIED]: copied }
    );
    refuses(
      suite.run(root, ["--check"]),
      "stale at",
      `copies row ${COPIED}#Copied`,
      "no declaration",
      "gone"
    );
  }, 120_000);

  test("deletes the declaration of a seeded event copy (T41)", () => {
    const root = treeWith(
      suite,
      "",
      { "planted/events.test.ts": 'function run() { const event = "wire event"; }\n' },
      { event: { type: "string" } }
    );
    baseAt(suite, root);
    registerAt(root, `copies:\n  - ${copy("planted/events.test.ts", "event", "event")}\n`);
    write(root, "planted/events.test.ts", "function run() {}\n");
    refuses(
      suite.run(root, ["--check"]),
      "T41 deleted event",
      "copies row planted/events.test.ts#event",
      "no declaration"
    );
  }, 120_000);
});

describe("listed anonymous copies", () => {
  const header = 'import { z } from "zod";\n';
  const typedHeader =
    "interface SchemaNode { optional(): SchemaNode; nullable(): SchemaNode; describe(text: string): SchemaNode }\ndeclare function text(): SchemaNode;\n";
  const fixtures = [
    {
      name: "nested Zod object",
      path: "planted/listed.ts",
      symbol: "Rows/copy",
      at: "copy: z.looseObject({ wa: z.string() }),",
      source: `${header}export const Rows = {\n copy: z.looseObject({ wa: z.string() }),\n};\n`,
      duplicates:
        `${header}export const Rows = {\n copy: z.union([\n` +
        "  z.looseObject({\n   wa: z.string(),\n  }),\n" +
        "  z.looseObject({\n   wb: z.string(),\n  }),\n ]),\n};\n",
      empty: "export {};\n",
    },
    {
      name: "checker-pruned schema literal",
      path: "planted/listed.ts",
      symbol: "fields/literal",
      at: "export const fields = { wa: text() };",
      source: `${typedHeader}export const fields = { wa: text() };\n`,
      duplicates: `${typedHeader}export const fields = [\n {\n  wa: text(),\n },\n {\n  wb: text(),\n },\n];\n`,
      empty: "export {};\n",
    },
    {
      name: "Go anonymous struct",
      path: "planted/listed.go",
      symbol: "build/struct",
      at: "return struct {",
      source:
        'package planted\nfunc build() any {\n return struct {\n  A string `json:"wa"`\n }{}\n}\n',
      duplicates:
        "package planted\nfunc build() []any {\n return []any{\n" +
        '  struct {\n   A string `json:"wa"`\n  }{},\n' +
        '  struct {\n   B string `json:"wb"`\n  }{},\n }\n}\n',
      empty: "package planted\n",
    },
  ];
  const drift = (root: string) =>
    documentAt(root, {
      Widget: {
        ...widget,
        properties: { ...widget.properties, carries_version: { type: ["string", "null"] } },
        required: [...widget.required, "carries_version"],
      },
      Gadget: gadget,
    });

  for (const fixture of fixtures) {
    const { name, path, symbol, at, source, duplicates, empty } = fixture;
    const listed = `copies:\n  - ${copy(path, symbol)}\n`;

    test(`keeps an unchanged ${name} listed after its schema gains a required member`, () => {
      const root = treeWith(suite, listed, { [path]: source });
      baseAt(suite, root);
      drift(root);
      const done = suite.run(root, ["--check"]);
      passes(done, `drifted ${name}`);
      expect(done.stdout).toContain(
        `copy lists: copy fixture-schema schema Widget: ${path}#${symbol} at ${JSON.stringify(at)}; deleting child fixture-cut`
      );
    }, 120_000);

    test(`rejects deletion of a listed ${name} after schema drift`, () => {
      const root = treeWith(suite, listed, { [path]: source });
      baseAt(suite, root);
      drift(root);
      write(root, path, empty);
      refuses(
        suite.run(root, ["--check"]),
        `deleted ${name}`,
        `copies row ${path}#${symbol}`,
        "no declaration matches this path, symbol and at locator"
      );
    }, 120_000);

    test(`rejects an ambiguous ${name} locator even when only one occurrence matches`, () => {
      const root = treeWith(suite, listed, { [path]: duplicates });
      baseAt(suite, root);
      refuses(
        suite.run(root, ["--check"]),
        `ambiguous ${name}`,
        `copies row ${path}#${symbol}`,
        "ambiguous declaration (2 occurrences)",
        "give at the exact first line"
      );
    }, 120_000);

    test(`rejects a stale ${name} locator after schema drift`, () => {
      const root = treeWith(suite, listed, { [path]: source });
      baseAt(suite, root);
      drift(root);
      registerAt(root, `copies:\n  - ${copy(path, symbol, "Widget", `${at}#2`)}\n`);
      refuses(
        suite.run(root, ["--check"]),
        `stale ${name}`,
        `copies row ${path}#${symbol} at ${JSON.stringify(`${at}#2`)}`,
        "no declaration matches this path, symbol and at locator"
      );
    }, 120_000);

    test(`still requires a kept ${name} to match its schema`, () => {
      const root = treeWith(
        suite,
        `copies: []\nkept_matches:\n  - {path: ${JSON.stringify(path)}, symbol: ${JSON.stringify(symbol)}, schema: Widget, reason: another contract}\n`,
        { [path]: source }
      );
      baseAt(suite, root);
      drift(root);
      refuses(
        suite.run(root, ["--check"]),
        `drifted kept ${name}`,
        `kept_matches row ${path}#${symbol}`,
        "the declaration no longer structurally matches schema Widget"
      );
    }, 120_000);

    test(`still rejects an unlisted matching ${name}`, () => {
      const root = treeWith(suite, "copies: []\n", { [path]: source });
      refuses(
        suite.run(root, ["--check"]),
        `unlisted ${name}`,
        `${path}#${symbol}`,
        "unlisted structural match",
        "schema Widget"
      );
    }, 120_000);
  }
});

describe("unlisted copy controls", () => {
  // Neither the base nor the zod row's register writes a copies, kept_names or kept_matches key.
  // The other rows write an empty copies list. Each planted match fails either way.
  const controls: [string, string, string, boolean, string?][] = [
    ["planted zod copy with no list key", "planted/zod.ts", copied, false, ""],
    [
      "planted Go copy",
      "planted/copy.go",
      'package planted\ntype Copied struct { A string `json:"wa"` }\n',
      false,
    ],
    [
      "planted TypeScript name",
      "planted/name.ts",
      "export type Widget = { unrelated: string };\n",
      false,
    ],
    ["zero-required all members", "planted/zero.go", released, false],
    [
      "zero-required unrelated",
      "planted/unrelated.go",
      "package planted\ntype Unrelated struct { Else string }\n",
      true,
    ],
    [
      "one required two optional",
      "planted/required.go",
      'package planted\ntype Required struct { A string `json:"wa"` }\n',
      false,
    ],
  ];
  for (const [name, path, text, pass, lists = "copies: []\n"] of controls) {
    test(name, () => {
      const root = treeWith(suite, lists, { [path]: text }, { Widget: widget, Gadget: gadget });
      const done = suite.run(root, ["--check"]);
      if (pass) passes(done, name);
      else
        refuses(
          done,
          name,
          "fixture-schema",
          path,
          "unlisted",
          name === "zero-required all members" ? "Gadget" : "Widget"
        );
    }, 120_000);
  }
});
