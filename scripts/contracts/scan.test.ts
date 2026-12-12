import { describe, expect, test } from "bun:test";
import { passes, refuses } from "./copy-fixture";
import { fixtureSuite, type Ran, write } from "./fixture";
import { compilerPinProblem } from "./scan";

// The copy scan of docs/contracts.md, "Copies across languages". Each row plants a JSON Schema
// document, the source of an entry of its own, and files that declare its schemas' names or
// members, in a copy of the generated, committed fixture tree (scripts/contracts/fixture.ts), and
// reads what `bun run contracts:check` prints and fails on.

const suite = fixtureSuite("contracts-scan");

const DOCUMENT = "schemas/widget.schema.json";
const SOURCE_DIR = "schemas/source";
const ENTRY = "contracts/register/fixture-schema.yaml";

/** A document whose `$defs` hold Widget, three members of which one is required, and Gadget,
 * three members none of which is required. Its root, two members, is named by the fragment of the
 * entry's source symbol. */
const document = {
  $schema: "https://json-schema.org/draft/2020-12/schema",
  type: "object",
  properties: { widget: { $ref: "#/$defs/Widget" }, gadget: { $ref: "#/$defs/Gadget" } },
  $defs: {
    Widget: {
      type: "object",
      properties: { wa: { type: "string" }, wb: { type: "string" }, wc: { type: "string" } },
      required: ["wa"],
    },
    Gadget: {
      type: "object",
      properties: { ga: { type: "string" }, gb: { type: "string" }, gc: { type: "string" } },
    },
  },
};

const entry = `id: fixture-schema
family: fixture
owner: fixture
release: [fixture-v]
baseline_path: {none: "a test fixture"}
source:
  symbol: ${DOCUMENT}#WidgetDocument
  paths: [${DOCUMENT}, ${SOURCE_DIR}]
writers: [{path: ${DOCUMENT}, releases: [fixture-v]}]
readers: [{path: ${DOCUMENT}, releases: [fixture-v]}]
compatibility: {none: "a test fixture"}
`;

/** A copy of the fixture tree that holds the document, its entry and `files`. */
function treeWith(files: Record<string, string>): string {
  const root = suite.copy();
  write(root, DOCUMENT, `${JSON.stringify(document, null, 2)}\n`);
  write(root, `${SOURCE_DIR}/source.go`, "package source\n");
  write(root, ENTRY, entry);
  for (const [path, text] of Object.entries(files)) write(root, path, text);
  return root;
}

interface Hit {
  rule: string;
  entry: string;
  schema: string;
  path: string;
  symbol: string;
  at: string;
  category: string;
}

const HIT =
  /^copy scan: (name|structural) match of (\S+) schema (\S+) \([^)]*\): (.+?)#(\S+) at ("(?:[^"\\]|\\.)*") \((\S+), line \d+\)$/;

/** Each match the scan printed. */
function hits(stdout: string): Hit[] {
  return stdout.split("\n").flatMap((line) => {
    const found = HIT.exec(line);
    if (found === null) return [];
    const [, rule, entry, schema, path, symbol, at, category] = found as unknown as string[];
    return [{ rule, entry, schema, path, symbol, at: JSON.parse(at as string), category } as Hit];
  });
}

/** Refuses the run for each match it printed and for nothing else. No list row of this file
 * covers a match, so each match fails, naming its rule, entry, schema and declaration. */
function refusesEachMatch(done: Ran, label: string) {
  const found = hits(done.stdout);
  refuses(
    done,
    label,
    ...found.map(
      (hit) =>
        `contracts:check: copies: unlisted ${hit.rule} match of ${hit.entry} schema ${hit.schema}: ${hit.path}#${hit.symbol} at ${JSON.stringify(hit.at)} (${hit.category}, line `
    ),
    `contracts:check: ${found.length} problem${found.length === 1 ? "" : "s"}`
  );
}

const lines = (...text: string[]) => `${text.join("\n")}\n`;

// One declaration of each category the scan knows, in each language, all named Widget, a
// schema of the fixture entry. The name rule reads the shape and value/function categories, and
// no parameter, binding, class member, field, key, import or re-export.
const NAMES_TS = lines(
  'import { z } from "zod";',
  'import { Widget as Imported } from "./elsewhere";',
  'export { Widget } from "./elsewhere";',
  "type Widget = { Widget: string };",
  "interface Widget {",
  "  Widget: string;",
  "}",
  "enum Widget {",
  "  Widget,",
  "}",
  "class Widget {",
  "  Widget = 1;",
  "  get Widgets() {",
  "    return Imported;",
  "  }",
  "}",
  "namespace Widget {}",
  "function Widget(Widget: string) {",
  "  const Widget = 1;",
  "  for (const Widget of [Widget]) {}",
  "  try {",
  "  } catch (Widget) {}",
  "  const { Widget: renamed, ...Widget } = { Widget: 2 };",
  "  return [renamed, Widget];",
  "}",
  "const Widget = z.object({ other: z.string() });",
  "let Widget = 1;",
  "const keys = { Widget: 1 };"
);

const NAMES_GO = lines(
  "package planted",
  "",
  'import Widget "fmt"',
  "",
  "type Widget struct{ Widget int }",
  "",
  "const Widget = 1",
  "",
  "var Widget = 2",
  "",
  "func Widget(Widget int) (Widget int) {",
  "\ttype Widget int",
  "\tconst Widget = 3",
  "\tvar Widget = 4",
  "\tWidget := 5",
  "\tfor Widget := range 3 {",
  "\t}",
  "Widget:",
  "\treturn",
  "}",
  "",
  "func (Widget *Gadgetry) Widget() {}",
  "",
  "type Gadgetry interface{ Widget() }"
);

describe("bun run contracts:check", () => {
  test("the name rule reads each declared category and no other", () => {
    const root = treeWith({ "planted/names.ts": NAMES_TS, "planted/names.go": NAMES_GO });
    const done = suite.run(root, ["--check"]);
    refusesEachMatch(done, "name rule categories");
    const found = hits(done.stdout)
      .filter((hit) => hit.rule === "name" && hit.entry === "fixture-schema")
      .map((hit) => `${hit.path}#${hit.symbol} ${hit.category} ${hit.schema}`)
      .sort();
    expect(found).toEqual(
      [
        "planted/names.go#Gadgetry.Widget go-method Widget",
        "planted/names.go#Widget go-const Widget",
        "planted/names.go#Widget go-func Widget",
        "planted/names.go#Widget go-local-const Widget",
        "planted/names.go#Widget go-local-type Widget",
        "planted/names.go#Widget go-local-var Widget",
        "planted/names.go#Widget go-type Widget",
        "planted/names.go#Widget go-var Widget",
        "planted/names.ts#Widget ts-class Widget",
        "planted/names.ts#Widget ts-function Widget",
        "planted/names.ts#Widget ts-local-var Widget",
        "planted/names.ts#Widget ts-local-var Widget",
        "planted/names.ts#Widget ts-local-var Widget",
        "planted/names.ts#Widget ts-type Widget",
        "planted/names.ts#Widget ts-type Widget",
        "planted/names.ts#Widget ts-type Widget",
        "planted/names.ts#Widget ts-var Widget",
        "planted/names.ts#Widget ts-zod Widget",
      ].sort()
    );
    // Each of a file's declarations of one name is its own, told apart by its first line.
    const ats = hits(done.stdout)
      .filter((hit) => hit.rule === "name" && hit.path === "planted/names.ts")
      .map((hit) => hit.at);
    expect(new Set(ats).size).toBe(ats.length);
  }, 120_000);

  test("names the root of a JSON Schema by the fragment of the entry's source symbol", () => {
    const root = treeWith({
      "planted/root.ts": "export type WidgetDocument = { widget: string };\n",
    });
    const done = suite.run(root, ["--check"]);
    refusesEachMatch(done, "root name");
    expect(hits(done.stdout)).toContainEqual(
      expect.objectContaining({
        rule: "name",
        schema: "WidgetDocument",
        path: "planted/root.ts",
        symbol: "WidgetDocument",
        category: "ts-type",
      })
    );
  }, 120_000);

  // The structural rule over a schema with three or more members: a zod object or a Go
  // struct that declares every required member matches, and where the schema requires none, one
  // that declares every declared member. Members a copy adds stop no match.
  const structural: [string, Record<string, string>, string[]][] = [
    [
      "a zod object that declares only the one required member of a schema of three",
      {
        "planted/copy.ts": lines(
          'import { z } from "zod";',
          "export const Copied = z.object({ wa: z.string(), extra: z.number() });"
        ),
      },
      ["planted/copy.ts#Copied Widget"],
    ],
    [
      "a Go struct whose json names hold the required member",
      {
        "planted/copy.go": lines(
          "package planted",
          "",
          "type Copied struct {",
          '\tA     string `json:"wa"`',
          "\tExtra int",
          "}"
        ),
      },
      ["planted/copy.go#Copied Widget"],
    ],
    [
      "a struct that declares every member of a schema that requires none",
      {
        "planted/gadget.go": lines(
          "package planted",
          "",
          "type AllOf struct {",
          '\tA string `json:"ga"`',
          '\tB string `json:"gb"`',
          '\tC string `json:"gc"`',
          "}"
        ),
      },
      ["planted/gadget.go#AllOf Gadget"],
    ],
    [
      "no struct that declares two of the members of a schema that requires none, or none of them",
      {
        "planted/gadget.go": lines(
          "package planted",
          "",
          "type TwoOf struct {",
          '\tA string `json:"ga"`',
          '\tB string `json:"gb"`',
          "}",
          "",
          "type Unrelated struct {",
          "\tName string",
          "}"
        ),
      },
      [],
    ],
    [
      "no struct that declares the optional members of a schema and not the required one",
      {
        "planted/optional.go": lines(
          "package planted",
          "",
          "type Optional struct {",
          '\tB string `json:"wb"`',
          '\tC string `json:"wc"`',
          "}"
        ),
      },
      [],
    ],
    [
      "a zod object composed by .extend and a spread of local zod objects",
      {
        "planted/composed.ts": lines(
          'import { z } from "zod";',
          "const Base = z.object({ wb: z.string() });",
          "const Fields = z.object({ wa: z.string() });",
          "export const Composed = Base.extend({ ...Fields.shape });"
        ),
      },
      ["planted/composed.ts#Composed Widget", "planted/composed.ts#Fields Widget"],
    ],
    [
      "a Go struct that embeds a struct another file of its package declares",
      {
        "planted/embedded/base.go": lines(
          "package embedded",
          "",
          "type Base struct {",
          '\tA string `json:"wa"`',
          "}"
        ),
        "planted/embedded/copy.go": lines(
          "package embedded",
          "",
          "type Promoted struct {",
          "\tBase",
          "}"
        ),
      },
      ["planted/embedded/base.go#Base Widget", "planted/embedded/copy.go#Promoted Widget"],
    ],
    [
      "an anonymous zod object, by the declaration it is in",
      {
        "planted/anonymous.ts": lines(
          'import { z } from "zod";',
          "export function build() {",
          "  return z.array(z.object({ wa: z.string() }));",
          "}"
        ),
      },
      ["planted/anonymous.ts#build/object Widget"],
    ],
    [
      "no copy in the entry's own source paths",
      {
        [`${SOURCE_DIR}/copy.go`]: lines(
          "package source",
          "",
          "type Copied struct {",
          '\tA string `json:"wa"`',
          "}"
        ),
      },
      [],
    ],
  ];
  for (const [name, files, expected] of structural) {
    test(`the structural rule finds ${name}`, () => {
      const done = suite.run(treeWith(files), ["--check"]);
      if (expected.length === 0) passes(done, name);
      else refusesEachMatch(done, name);
      const found = hits(done.stdout)
        .filter((hit) => hit.rule === "structural" && hit.entry === "fixture-schema")
        .map((hit) => `${hit.path}#${hit.symbol} ${hit.schema}`)
        .sort();
      expect(found).toEqual(expected);
    }, 120_000);
  }

  // A construct whose members the scan cannot read fails, naming the declaration; it is
  // never left out.
  const unresolved: [string, Record<string, string>, string][] = [
    [
      "a zod object whose shape a call returns",
      {
        "planted/dynamic.ts": lines(
          'import { z } from "zod";',
          "declare function shapeOf(): Record<string, z.ZodType>;",
          "export const Dynamic = z.object(shapeOf());"
        ),
      },
      "planted/dynamic.ts#Dynamic",
    ],
    [
      "a Go struct that embeds a type of a package the scan cannot read",
      {
        "planted/external.go": lines(
          "package planted",
          "",
          'import "example.invalid/elsewhere"',
          "",
          "type External struct {",
          "\telsewhere.Thing",
          '\tA string `json:"wa"`',
          "}"
        ),
      },
      "planted/external.go#External",
    ],
  ];
  for (const [name, files, named] of unresolved) {
    test(`fails on ${name}, naming the declaration`, () => {
      const done = suite.run(treeWith(files), ["--check"]);
      expect(done.exitCode).not.toBe(0);
      expect(done.stderr).toContain(`contracts:check: copies: ${named}`);
    }, 120_000);
  }
});

// The TypeScript compiler the scan parses and prints with is the exact version
// packages/contracts/package.json pins, and the version the scan loaded. The command reads that
// manifest in its own repository, so these rows hand the decision a manifest and a loaded version.
describe("the copy scan's TypeScript compiler", () => {
  const LOADED = "5.9.3";
  const PIN = "packages/contracts/package.json";
  const refused: [string, unknown, string][] = [
    [
      "a range pin",
      { devDependencies: { typescript: "^5.9.3" } },
      `typescript is pinned as ^5.9.3 in ${PIN}, not an exact version`,
    ],
    [
      "a manifest that pins no typescript",
      { devDependencies: { "openapi-typescript": "7.13.0" } },
      `typescript is not in ${PIN}`,
    ],
    [
      "an exact pin of another version than the one loaded",
      { devDependencies: { typescript: "5.9.2" } },
      `typescript is pinned as 5.9.2 in ${PIN}, and the scan loaded ${LOADED}`,
    ],
  ];
  for (const [name, manifest, named] of refused) {
    test(`fails on ${name}, naming the pin`, () => {
      expect(compilerPinProblem(manifest, LOADED)).toEqual({
        kind: "pin",
        message: expect.stringContaining(`the copy scan's TypeScript compiler: ${named}`),
      });
    });
  }

  test("passes on an exact pin of the version loaded", () => {
    expect(compilerPinProblem({ devDependencies: { typescript: LOADED } }, LOADED)).toBeUndefined();
  });
});

describe("builder and literal rules through contracts:check", () => {
  const source = (...body: string[]) => `import { z } from "zod";\n${body.join("\n")}\n`;
  const cases: [string, string, string][] = [
    [
      "a parameter builder and its matching caller literal",
      source(
        "function build(shape: z.ZodRawShape) { return z.object(shape); }",
        "build({ wa: z.string(), wb: z.string().optional() });",
        "build({ wb: z.string() });"
      ),
      "ts-schema-literal",
    ],
    [
      "a SchemaApi arguments callback and a runtime-selected spec",
      source(
        "interface SchemaNode { optional(): SchemaNode; nullable(): SchemaNode; describe(s: string): SchemaNode }",
        "interface SchemaApi { string(): SchemaNode; number(): SchemaNode }",
        "interface ToolSpec { arguments(schema: SchemaApi): Readonly<Record<string, SchemaNode>> }",
        "const specs: ToolSpec[] = [{ arguments: (schema) => ({ wa: schema.string(), wb: schema.number().optional() }) }];",
        "declare const selection: number;",
        "const selected = specs[selection];",
        "const result = z.object(selected.arguments(z));"
      ),
      "ts-schema-literal",
    ],
    [
      "a caller literal together with its builder's own member",
      source(
        "function operation(op: string, shape: z.ZodRawShape) { return z.strictObject({ wa: z.literal(op), ...shape }); }",
        'operation("send", { wb: z.string(), wc: z.string().optional() });'
      ),
      "ts-builder-call",
    ],
    [
      "a generic loose-object builder's finite own spread and its matching caller",
      source(
        "const own = { wc: z.string() };",
        "function build<Shape extends Record<string, z.ZodType>>(shape: Shape) { return z.looseObject({ ...shape, ...own }); }",
        "build({ wa: z.string(), wb: z.string().optional() });"
      ),
      "ts-builder-call",
    ],
    [
      "a generic loose-object builder's chained finite typed shape",
      source(
        "const own = { wc: z.string() };",
        "function build<Shape extends Record<string, z.ZodType>>(shape: Shape) { return z.looseObject({ ...shape, ...own }); }",
        "declare function fields(): { wa: z.ZodString; wb: z.ZodString };",
        "export const Chained = build(fields()).extend({ extra: z.string() });"
      ),
      "ts-zod",
    ],
  ];
  for (const [name, text, category] of cases) {
    test(`reads ${name} without exempting the planted copy`, () => {
      const root = treeWith({ "planted/builder.ts": text });
      const done = suite.run(root, ["--check"]);
      refusesEachMatch(done, name);
      expect(done.stdout).toContain("copy scan: builder:");
      const matches = hits(done.stdout).filter(
        (hit) =>
          hit.path === "planted/builder.ts" &&
          hit.entry === "fixture-schema" &&
          hit.schema === "Widget" &&
          hit.rule === "structural"
      );
      expect(matches).toHaveLength(1);
      expect(matches[0]?.category).toBe(category);
      expect(
        hits(done.stdout).filter((hit) => hit.rule === "name" && hit.category === category)
      ).toHaveLength(0);
    }, 120_000);
  }

  test("prints a computed-key builder without treating it as a complete literal", () => {
    const root = treeWith({
      "planted/computed.ts": source(
        "function keyed(key: string) { return z.object({ [key]: z.string() }); }"
      ),
    });
    const done = suite.run(root, ["--check"]);
    expect(done.exitCode).toBe(0);
    expect(done.stderr).toBe("");
    expect(done.stdout).toContain("copy scan: builder: planted/computed.ts#keyed/object");
    expect(done.stdout).toContain("computed");
    expect(hits(done.stdout).filter((hit) => hit.path === "planted/computed.ts")).toHaveLength(0);
  }, 120_000);

  test("refuses an unlisted finite typed shape instead of calling it a builder", () => {
    const root = treeWith({
      "planted/finite.ts": source(
        "declare function fields(): { wa: z.ZodString; wb: z.ZodString };",
        "export const Finite = z.object(fields());"
      ),
    });
    write(root, ENTRY, `${entry}copies: []\n`);
    const done = suite.run(root, ["--check"]);
    expect(done.exitCode).not.toBe(0);
    expect(done.stderr).toContain("planted/finite.ts#Finite");
    expect(done.stderr).toContain("unlisted structural match");
    expect(done.stdout).not.toContain("copy scan: builder: planted/finite.ts#Finite");
  }, 120_000);

  test("refuses an opaque shape at a fixed position, and prints selected parameters and run-time choices as builders", () => {
    const shapes = ["declare function opaque(): z.ZodRawShape;", "const shapes = [opaque()];"];
    const fixed = suite.run(
      treeWith({
        "planted/fixed.ts": source(
          ...shapes,
          "export const Copy = z.object(shapes[0]);",
          "export function Unselected(shape: z.ZodRawShape) { const options = [opaque(), shape] as const; return z.object(options[0]); }"
        ),
      }),
      ["--check"]
    );
    expect(fixed.exitCode).not.toBe(0);
    expect(fixed.stderr).toContain("contracts:check: copies: planted/fixed.ts#Copy");
    expect(fixed.stderr).toContain("contracts:check: copies: planted/fixed.ts#Unselected/object");
    expect(fixed.stderr).toContain("the copy scan cannot read its members");
    expect(fixed.stdout).not.toContain("copy scan: builder: planted/fixed.ts");
    const chosen = suite.run(
      treeWith({
        "planted/chosen.ts": source(
          ...shapes,
          "declare const choose: number;",
          "export const Copy = z.object(shapes[choose]);",
          "export function Selected(shape: z.ZodRawShape) { const options = [opaque(), shape] as const; return z.object(options[1]); }"
        ),
      }),
      ["--check"]
    );
    expect(chosen.stderr).toBe("");
    expect(chosen.exitCode).toBe(0);
    expect(chosen.stdout).toContain(
      'copy scan: builder: planted/chosen.ts#Copy at "export const Copy = z.object(shapes[choose]);" (ts-zod, line 5): shape comes from a run-time selected spec'
    );
    expect(chosen.stdout).toMatch(
      /copy scan: builder: planted\/chosen\.ts#Selected\/object at .*: shape depends on parameter shape/
    );
  }, 240_000);

  test("counts a direct shape once and optional values still declare their member", () => {
    const root = treeWith({
      "planted/direct.ts": source("export const Direct = z.object({ wa: z.string().optional() });"),
    });
    const done = suite.run(root, ["--check"]);
    refusesEachMatch(done, "direct shape");
    expect(
      hits(done.stdout).filter(
        (hit) =>
          hit.rule === "structural" && hit.path === "planted/direct.ts" && hit.schema === "Widget"
      )
    ).toEqual([expect.objectContaining({ symbol: "Direct", category: "ts-zod" })]);
  }, 120_000);
});
