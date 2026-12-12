import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import {
  baseAt,
  COPIED,
  copied,
  copy,
  documentAt,
  ENTRY,
  gadget,
  novel,
  passes,
  refuses,
  registerAt,
  treeWith,
  widget,
  without,
} from "./copy-fixture";
import { declarationsAt } from "./declarations";
import { fixtureSuite, write } from "./fixture";

const suite = fixtureSuite("contracts-copy-history");
const EXTRA = "planted/extra.ts";
const NOVEL = "planted/novel.ts";
const novelText = 'import { z } from "zod";\nexport const Legacy = z.object({ na: z.string() });\n';
const keptExtra = `kept_matches:\n  - {path: ${EXTRA}, symbol: Extra, schema: Widget, reason: another contract}\n`;
const listed = `copies:\n  - ${copy()}\n${keptExtra}`;
const extraCopy = copy(EXTRA, "Extra");
function established() {
  const root = treeWith(suite, listed, {
    [COPIED]: copied,
    [EXTRA]: copied.replaceAll("Copied", "Extra"),
    [NOVEL]: novelText,
  });
  baseAt(suite, root);
  return root;
}
function newSchema(root: string, row = copy(NOVEL, "Legacy", "Novel")) {
  documentAt(root, { Novel: novel }, "schemas/novel.json");
  registerAt(root, `copies:\n  - ${row}\n`, "fixture-new", "schemas/novel.json");
}
const addExtra = (root: string) => registerAt(root, `copies:\n  - ${copy()}\n  - ${extraCopy}\n`);
const check = (root: string) => suite.run(root, ["--check"]);

describe("copy history (T27)", () => {
  test("adds a copy", () => {
    const root = established();
    addExtra(root);
    refuses(
      check(root),
      "adds a copy",
      `${EXTRA}#Extra`,
      "schema Widget",
      "only shrink",
      "origin/main"
    );
  }, 120_000);
  test("removes a copy", () => {
    const root = established();
    without(root, COPIED);
    registerAt(root, `copies: []\n${keptExtra}`);
    passes(check(root), "removes a copy");
  }, 120_000);
  test("moves a retained declaration", () => {
    const root = established();
    write(
      root,
      COPIED,
      'import { z } from "zod";\n\n// location and layout change\nexport const Copied = z.object({\n  wa: z.string(),\n});\n'
    );
    registerAt(
      root,
      `copies:\n  - ${copy(COPIED, "Copied", "Widget", "export const Copied = z.object({")}\n${keptExtra}`
    );
    passes(check(root), "moves a retained declaration");
  }, 120_000);
  test("renames the register file and id and adds a copy", () => {
    const root = established();
    without(root, ENTRY);
    registerAt(root, `copies:\n  - ${copy()}\n  - ${extraCopy}\n`, "fixture-renamed");
    const done = check(root);
    refuses(done, "renamed register growth", `${EXTRA}#Extra`, "only shrink", "fixture-schema");
    expect(done.stderr).not.toContain(`copies row ${COPIED}#Copied`);
  }, 120_000);
  test("moves an established schema to another register file", () => {
    const root = established();
    documentAt(root, { Gadget: gadget });
    registerAt(root, "copies: []\n");
    documentAt(root, { Widget: widget }, "schemas/moved.json");
    registerAt(root, listed, "fixture-moved", "schemas/moved.json");
    passes(check(root), "moved schema");
    registerAt(
      root,
      `copies:\n  - ${copy()}\n  - ${extraCopy}\n`,
      "fixture-moved",
      "schemas/moved.json"
    );
    refuses(check(root), "moved schema growth", `${EXTRA}#Extra`, "only shrink", "fixture-schema");
  }, 180_000);
  for (const changed of [false, true]) {
    test(changed
      ? "seeds a declaration the head changed"
      : "seeds a declaration the head adds", () => {
      const root = treeWith(
        suite,
        "",
        changed ? { [COPIED]: 'export const Copied = "other";\n' } : {}
      );
      baseAt(suite, root);
      write(root, COPIED, copied);
      registerAt(root, `copies:\n  - ${copy()}\n`);
      refuses(
        check(root),
        changed ? "changed seed" : "added seed",
        `${COPIED}#Copied`,
        "unchanged",
        "origin/main"
      );
    }, 120_000);
  }
  test("seeds an unchanged declaration after comments and AST layout change", () => {
    const root = treeWith(suite, "", { [COPIED]: copied });
    baseAt(suite, root);
    write(
      root,
      COPIED,
      'import { z } from "zod";\n// the same declaration\nexport const Copied = z.object({\n wa: z.string(),\n});\n'
    );
    registerAt(root, `copies:\n  - ${copy()}\n`);
    passes(check(root), "layout-only seed");
  }, 120_000);
  test("seeds an unchanged SchemaApi literal using its immutable imported type declarations", () => {
    const path = "legacy/schema.ts";
    const root = treeWith(suite, "", {
      "legacy/api.ts": [
        "export interface Node { optional(): Node; nullable(): Node; describe(text: string): Node }",
        "export interface SchemaApi { string(): Node }",
      ].join("\n"),
      [path]:
        'import type { SchemaApi } from "./api";\ndeclare const schema: SchemaApi;\nexport const fields = { wa: schema.string().optional() };\n',
    });
    baseAt(suite, root);
    registerAt(root, `copies:\n  - ${copy(path, "fields/literal")}\n`);
    passes(check(root), "immutable SchemaApi literal seed");
  }, 120_000);
  test("seeds an unchanged SchemaApi literal whose type passes through an immutable JavaScript re-export", () => {
    const path = "legacy/schema.ts";
    const root = treeWith(suite, "", {
      "legacy/tsconfig.json": JSON.stringify({
        compilerOptions: {
          allowJs: true,
          module: "ESNext",
          moduleResolution: "Bundler",
          noEmit: true,
        },
      }),
      "legacy/api.ts": [
        "export interface Node { optional(): Node; nullable(): Node; describe(text: string): Node }",
        "export interface SchemaApi { string(): Node }",
        "export declare const schema: SchemaApi;",
      ].join("\n"),
      "legacy/helper.js": 'export { schema } from "./api.js";\n',
      [path]:
        'import { schema } from "./helper.js";\nexport const fields = { wa: schema.string().optional() };\n',
    });
    baseAt(suite, root);
    registerAt(root, `copies:\n  - ${copy(path, "fields/literal")}\n`);
    passes(check(root), "immutable JavaScript re-export seed");
  }, 120_000);

  for (const link of ["namespace re-export", "reference directive"] as const) {
    test(`reads immutable literal dependencies through a ${link} without live-source borrowing`, () => {
      const path = "legacy/schema.ts";
      const api = link === "namespace re-export" ? "legacy/api.ts" : "legacy/api.d.ts";
      const interfaces = [
        "interface Node { optional(): Node; nullable(): Node; describe(text: string): Node }",
        "interface SchemaApi { string(): Node }",
      ];
      const root = treeWith(suite, "", {
        [api]:
          link === "namespace re-export"
            ? `${interfaces.map((line) => `export ${line}`).join("\n")}\nexport declare const schema: SchemaApi;\n`
            : `${interfaces.join("\n")}\n`,
        ...(link === "namespace re-export"
          ? {
              "legacy/bridge.ts": 'export * as api from "./api";\n',
            }
          : {}),
        [path]:
          link === "namespace re-export"
            ? 'import { api } from "./bridge";\nexport const fields = { wa: api.schema.string().optional() };\n'
            : '/// <reference path="./api.d.ts" />\ndeclare const schema: SchemaApi;\nexport const fields = { wa: schema.string().optional() };\n',
      });
      baseAt(suite, root);
      const commit = suite.git(root, "rev-parse", "HEAD").trim();
      write(root, api, "this is not the immutable API;\n");
      const restore = captureEnvironment(Object.keys(suite.environment));
      try {
        Object.assign(process.env, suite.environment);
        const declarations = declarationsAt({ root, commit }, [path], []);
        expect(declarations).toEqual(
          expect.arrayContaining([
            expect.objectContaining({ path, symbol: "fields/literal", members: ["wa"] }),
          ])
        );
        expect(declarations.every((one) => one.path === path)).toBe(true);
      } finally {
        restore();
      }
    }, 120_000);
  }
  for (const changed of ["none", "builder", "aliased literal"] as const) {
    test(`${changed === "none" ? "seeds an unchanged" : `refuses a changed ${changed} behind a`} builder call`, () => {
      const path = "legacy/caller.ts";
      const before = [
        'import { z } from "zod";',
        `function build(shape: z.ZodRawShape) { return z.strictObject({ ${changed === "builder" ? "wc" : "wa"}: z.string(), ...shape }); }`,
        `const fields = { ${changed === "aliased literal" ? "wc" : "wb"}: z.string() };`,
        "export const result = build(fields);",
      ].join("\n");
      const root = treeWith(suite, "", { [path]: before });
      documentAt(root, { Widget: { ...widget, required: ["wa", "wb"] } });
      baseAt(suite, root);
      const after = [
        'import { z } from "zod";',
        "function build(shape: z.ZodRawShape) { return z.strictObject({ wa: z.string(), ...shape }); }",
        "const fields = { wb: z.string() };",
        "export const result = build(fields);",
      ].join("\n");
      write(root, path, after);
      registerAt(root, `copies:\n  - ${copy(path, "result/call")}\n`);
      const done = check(root);
      if (changed === "none") passes(done, "unchanged composed builder call");
      else {
        refuses(
          done,
          `changed ${changed} dependency`,
          `${path}#result/call`,
          "unchanged",
          "origin/main"
        );
        expect(done.stderr).not.toContain("unlisted");
      }
    }, 120_000);
  }
  test("rejects a seed whose literal contents changed", () => {
    const root = treeWith(suite, "", { [COPIED]: 'export type Widget = { text: "a b" };\n' });
    baseAt(suite, root);
    write(root, COPIED, 'export type Widget = { text: "ab" };\n');
    registerAt(root, `copies:\n  - ${copy(COPIED, "Widget")}\n`);
    refuses(check(root), "changed literal seed", `${COPIED}#Widget`, "unchanged");
  }, 120_000);

  // Seeds compare parsed declarations from the same path and symbol, not just their members or
  // names. Optional '=' and '...' tokens change Go semantics and must survive that comparison.
  for (const row of [
    {
      name: "an alias changed into a defined Go type",
      before: "type Target string\ntype Widget = Target\n",
      after: "type Target string\ntype Widget Target\n",
    },
    {
      name: "variadic expansion changed into one slice argument",
      before:
        "func Take(values ...any) int { return len(values) }\nfunc Widget(values []any) int { return Take(values...) }\n",
      after:
        "func Take(values ...any) int { return len(values) }\nfunc Widget(values []any) int { return Take(values) }\n",
    },
  ]) {
    test(`rejects a seed of ${row.name}`, () => {
      const path = "legacy/identity.go";
      const root = treeWith(suite, "", { [path]: `package legacy\n\n${row.before}` });
      baseAt(suite, root);
      write(root, path, `package legacy\n\n${row.after}`);
      registerAt(root, `copies:\n  - ${copy(path, "Widget")}\n`);
      const done = check(root);
      refuses(done, row.name, `${path}#Widget`, "unchanged", "origin/main");
      expect(done.stderr).not.toContain("unlisted");
      expect(done.stderr).toContain("contracts:check: 1 problem");
    }, 120_000);
  }
  test("adds a second row for an identity listed once", () => {
    const root = established();
    registerAt(root, `copies:\n  - ${copy()}\n  - ${copy()}\n${keptExtra}`);
    refuses(check(root), "duplicate association", `copies row ${COPIED}#Copied`, "occurrence");
  }, 120_000);
  test("seeds two rows for one base declaration under one schema", () => {
    const root = treeWith(suite, "", { [COPIED]: copied });
    baseAt(suite, root);
    registerAt(root, `copies:\n  - ${copy()}\n  - ${copy()}\n`);
    refuses(check(root), "duplicate seed", `copies row ${COPIED}#Copied`, "occurrence");
  }, 120_000);
  test("seeds one base declaration under two schemas", () => {
    const root = treeWith(suite, "", { [COPIED]: copied }, { Widget: widget });
    documentAt(root, { Widget: widget }, "schemas/twin.json");
    registerAt(root, "", "fixture-twin", "schemas/twin.json");
    baseAt(suite, root);
    registerAt(root, `copies:\n  - ${copy()}\n`);
    registerAt(root, `copies:\n  - ${copy()}\n`, "fixture-twin", "schemas/twin.json");
    const done = check(root);
    passes(done, "two-schema seed");
    expect(done.stdout).toContain("2 copy associations, 1 physical declaration");
  }, 120_000);
  test("lists one base declaration under two schemas", () => {
    const root = established();
    documentAt(root, {
      Widget: widget,
      Gadget: gadget,
      Additional: { ...widget, properties: { ...widget.properties, extra: { type: "boolean" } } },
    });
    registerAt(
      root,
      `copies:\n  - ${copy()}\n  - ${copy(COPIED, "Copied", "Additional")}\n${keptExtra}  - {path: ${EXTRA}, symbol: Extra, schema: Additional, reason: another contract}\n`
    );
    const done = check(root);
    passes(done, "new association shared declaration");
    expect(done.stdout).toContain("2 copy associations, 1 physical declaration");
  }, 120_000);
  test("moves a listed copy from schema A to schema B", () => {
    const root = established();
    write(
      root,
      COPIED,
      'import { z } from "zod";\nexport const Copied = z.object({ kind: z.string(), name: z.string(), value: z.string() });\n'
    );
    registerAt(root, `copies:\n  - ${copy(COPIED, "Copied", "Gadget")}\n${keptExtra}`);
    refuses(
      check(root),
      "cross-schema transfer",
      `${COPIED}#Copied`,
      "schema Gadget",
      "only shrink"
    );
  }, 120_000);
  test("renames a schema inside its entry", () => {
    const root = established();
    documentAt(root, { Renamed: widget, Gadget: gadget });
    registerAt(root, listed.replaceAll("schema: Widget", "schema: Renamed"));
    passes(check(root), "in-entry rename");
    registerAt(
      root,
      `copies:\n  - ${copy(COPIED, "Copied", "Renamed")}\n  - ${copy(EXTRA, "Extra", "Renamed")}\n`
    );
    refuses(
      check(root),
      "in-entry rename growth",
      `${EXTRA}#Extra`,
      "only shrink",
      "schema Renamed"
    );
  }, 180_000);
  test("has no origin/main", () => {
    const root = established();
    suite.git(root, "update-ref", "-d", "refs/remotes/origin/main");
    refuses(check(root), "unreadable base", "origin/main", "copy inventory");
  }, 120_000);
  test("treats an empty copies key as an established inventory", () => {
    const root = treeWith(
      suite,
      `copies: []\nkept_matches:\n  - {path: ${COPIED}, symbol: Copied, schema: Widget, reason: another contract}\n`,
      { [COPIED]: copied }
    );
    baseAt(suite, root);
    registerAt(root, `copies:\n  - ${copy()}\n`);
    refuses(check(root), "empty established inventory", `${COPIED}#Copied`, "only shrink");
  }, 180_000);
});

describe("new schema history (T48)", () => {
  test("registers a new schema with an unchanged base copy", () => {
    const root = established();
    newSchema(root);
    passes(check(root), "new schema unchanged seed");
  }, 180_000);
  for (const changed of [false, true]) {
    test(changed
      ? "registers a new schema with a copy the head changed"
      : "registers a new schema with a copy the head adds", () => {
      const root = treeWith(suite, listed, {
        [COPIED]: copied,
        [EXTRA]: copied.replaceAll("Copied", "Extra"),
        ...(changed ? { [NOVEL]: 'export const Legacy = "other";\n' } : {}),
      });
      baseAt(suite, root);
      write(root, NOVEL, novelText);
      newSchema(root);
      refuses(
        check(root),
        changed ? "new schema changed copy" : "new schema added copy",
        `${NOVEL}#Legacy`,
        "unchanged",
        "origin/main"
      );
    }, 180_000);
  }
  test("registers a new schema with two rows for one base declaration", () => {
    const root = established();
    write(root, NOVEL, `${novelText}${novelText.split("\n")[1]}\n`);
    newSchema(root);
    registerAt(
      root,
      `copies:\n  - ${copy(NOVEL, "Legacy", "Novel", "export const Legacy = z.object({ na: z.string() });#1")}\n  - ${copy(NOVEL, "Legacy", "Novel", "export const Legacy = z.object({ na: z.string() });#2")}\n`,
      "fixture-new",
      "schemas/novel.json"
    );
    refuses(check(root), "new schema pasted twin", `${NOVEL}#Legacy`, "unchanged", "occurrence");
  }, 180_000);
  test("registers a known shape under a new entry id", () => {
    const root = established();
    documentAt(root, { Widget: widget }, "schemas/known.json");
    registerAt(
      root,
      `copies:\n  - ${extraCopy}\nkept_matches:\n  - {path: ${COPIED}, symbol: Copied, schema: Widget, reason: another contract}\n`,
      "fixture-known",
      "schemas/known.json"
    );
    refuses(
      check(root),
      "known shape new entry",
      `${EXTRA}#Extra`,
      "only shrink",
      "fixture-schema"
    );
  }, 180_000);
  test("registers a known shape spelled differently", () => {
    const root = established();
    documentAt(
      root,
      {
        Different: {
          description: "description",
          title: "title",
          default: {},
          examples: [],
          "x-note": 1,
          required: ["wa"],
          properties: { wc: { type: "string" }, wb: { type: "string" }, wa: { type: "string" } },
          type: "object",
        },
      },
      "schemas/known.json"
    );
    registerAt(
      root,
      `copies:\n  - ${copy(EXTRA, "Extra", "Different")}\nkept_matches:\n  - {path: ${COPIED}, symbol: Copied, schema: Different, reason: another contract}\n`,
      "fixture-known",
      "schemas/known.json"
    );
    refuses(
      check(root),
      "normalized shape twin",
      `${EXTRA}#Extra`,
      "only shrink",
      "fixture-schema"
    );
  }, 180_000);
  test("registers a shape that matches two base schemas", () => {
    const root = established();
    documentAt(root, { Widget: widget }, "schemas/twin.json");
    registerAt(root, listed, "fixture-twin", "schemas/twin.json");
    baseAt(suite, root);
    documentAt(root, { Widget: widget }, "schemas/third.json");
    registerAt(root, listed, "fixture-third", "schemas/third.json");
    refuses(
      check(root),
      "ambiguous global shape",
      "ambiguous",
      "fixture-schema#Widget",
      "fixture-twin#Widget",
      "fixture-third"
    );
    registerAt(
      root,
      `copies: []\nkept_matches:\n  - {path: ${COPIED}, symbol: Copied, schema: Widget, reason: another contract}\n  - {path: ${EXTRA}, symbol: Extra, schema: Widget, reason: another contract}\n`,
      "fixture-third",
      "schemas/third.json"
    );
    passes(check(root), "ambiguous shape without copy rows");
    without(root, "contracts/register/fixture-third.yaml");
    documentAt(root, { Renamed: widget, Gadget: gadget });
    registerAt(root, listed.replaceAll("schema: Widget", "schema: Renamed"));
    passes(check(root), "same-entry shape takes precedence");
  }, 240_000);
  test("pastes a copy of a listed declaration under a new schema", () => {
    const root = established();
    write(root, COPIED, `${copied}${copied.split("\n")[1]}\n`);
    registerAt(
      root,
      listed.replace(
        copy(),
        copy(COPIED, "Copied", "Widget", "export const Copied = z.object({ wa: z.string() });#1")
      )
    );
    documentAt(
      root,
      {
        Additional: {
          ...widget,
          properties: { ...widget.properties, newField: { type: "string" } },
        },
      },
      "schemas/additional.json"
    );
    registerAt(
      root,
      `copies:\n  - ${copy(COPIED, "Copied", "Additional", "export const Copied = z.object({ wa: z.string() });#2")}\nkept_matches:\n  - {path: ${EXTRA}, symbol: Extra, schema: Additional, reason: another contract}\n`,
      "fixture-additional",
      "schemas/additional.json"
    );
    refuses(
      check(root),
      "only pasted twin listed",
      `${COPIED}#Copied`,
      "unlisted structural match",
      "schema Additional"
    );
    registerAt(
      root,
      `copies:\n  - ${copy(COPIED, "Copied", "Additional", "export const Copied = z.object({ wa: z.string() });#1")}\n  - ${copy(COPIED, "Copied", "Additional", "export const Copied = z.object({ wa: z.string() });#2")}\nkept_matches:\n  - {path: ${EXTRA}, symbol: Extra, schema: Additional, reason: another contract}\n`,
      "fixture-additional",
      "schemas/additional.json"
    );
    refuses(
      check(root),
      "both pasted twins listed",
      `${COPIED}#Copied`,
      "schema Additional",
      "unchanged",
      "occurrence"
    );
  }, 180_000);
  test("has a base that does not build", () => {
    const root = established();
    const pkg = JSON.parse(readFileSync(`${root}/package.json`, "utf8"));
    pkg.scripts.contracts = "bun -e 'process.exit(19)'";
    write(root, "package.json", JSON.stringify(pkg));
    suite.git(root, "add", "package.json");
    suite.git(root, "commit", "-qm", "broken base build");
    suite.git(root, "update-ref", "refs/remotes/origin/main", "HEAD");
    newSchema(root);
    refuses(check(root), "base build failure", "origin/main", "bun run contracts", "19");
  }, 180_000);
});
