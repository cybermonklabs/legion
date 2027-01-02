// Each case is an edit of a small program: the functions that run in it are found by running it with its marks, and the key before and
// after the edit has to differ exactly where the case says so. A case that leaves the key must leave what the program prints, too.
import { afterAll, beforeAll, expect, setDefaultTimeout, test } from "bun:test";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, normalize } from "node:path";
import { type ModuleFacts, readModule, withMarks } from "./module-facts";
import { Project, Sources, type Used } from "./project";
import { CONTROLS, copyPlugin } from "./proof/controls";
import { MARKS_GLOBAL, type Places } from "./told";
import { WhatCounts } from "./what-counts";

type Files = Record<string, string>;
/** The functions that ran in each module that was loaded, and whether code took a piece of the program's own text. */
type Ran = { ran: Map<string, string[]>; places: Places };
// Most cases start Bun twice.
setDefaultTimeout(60_000);
let scratch = "";
beforeAll(() => {
  scratch = mkdtempSync(join(tmpdir(), "what-counts-"));
});
afterAll(() => rmSync(scratch, { recursive: true, force: true }));

function factsOf(files: Files): Map<string, ModuleFacts> {
  return new Map(
    Object.entries(files).flatMap(([path, source]) =>
      path.startsWith("node_modules/") || !/\.[jt]sx?$/.test(path)
        ? []
        : [[path, readModule(path, source)]]
    )
  );
}

/** What nobody can tell holds for no run. */
let unknowns = 0;
function keyOf(files: Files, { ran, places }: Ran, entries = ["main.ts"]): string {
  const whole = new WhatCounts(
    factsOf(files),
    (from, specifier) => {
      if (!specifier.startsWith(".")) return null;
      const base = normalize(join(dirname(from), specifier));
      return [base, `${base}.tsx`, `${base}.ts`].find((path) => path in files) ?? null;
    },
    (_, specifier) =>
      Object.keys(files).find((path) => path.startsWith(`node_modules/${specifier}/`)) ?? "no file"
  );
  const { key, unknown } = whole.key(entries, ran, places);
  return unknown !== null ? `${++unknowns}` : key;
}

/** Runs the program, with its marks or as it is: what it printed, and what ran. */
function run(files: Files, isMarked = true, entries = ["main.ts"]): Ran & { said: string } {
  const at = mkdtempSync(join(scratch, "run-"));
  const facts = factsOf(files);
  const paths = Object.keys(files);
  paths.forEach((path, i) => {
    mkdirSync(dirname(join(at, path)), { recursive: true });
    const of = facts.get(path);
    writeFileSync(join(at, path), of && isMarked ? withMarks(files[path]!, of, i) : files[path]!);
  });
  writeFileSync(
    join(at, "begin.ts"),
    `import { hearTexts, isAsGiven } from ${JSON.stringify(join(import.meta.dir, "hear.ts"))};
     const places = new Set();
     if (${isMarked}) hearTexts((of) => { for (const one of [of].flat()) places.add(one); });
     globalThis.${MARKS_GLOBAL} = Array.from({ length: ${paths.length} }, () => []);
     process.on("exit", () => console.log("\\n@" + JSON.stringify({ places: places.has("all") || !isAsGiven() ? "all" : [...places], loaded: Object.keys(require.cache), ran: globalThis.${MARKS_GLOBAL}.map((of) => Object.keys(of).map(Number)) })));`
  );
  const got = Bun.spawnSync(
    [
      process.execPath,
      ...["begin.ts", ...entries.slice(0, -1)].flatMap((one) => ["--preload", `./${one}`]),
      entries.at(-1)!,
    ],
    { cwd: at, env: { PATH: process.env.PATH ?? "" } }
  );
  const text = `${got.stdout}`;
  const split = text.lastIndexOf("\n@");
  const {
    places,
    loaded,
    ran: marks,
  }: { places: Places; loaded: string[]; ran: number[][] } = JSON.parse(text.slice(split + 2));
  return {
    said: `${got.exitCode} ${text.slice(0, split)}`.replaceAll(at, ""),
    places: places === "all" ? places : places.map((path) => path.slice(at.length + 1)),
    ran: new Map(
      paths.flatMap((path, i) =>
        loaded.includes(join(at, path)) && facts.has(path)
          ? [[path, marks[i]!.map((id) => facts.get(path)!.functions[id]!.name)]]
          : []
      )
    ),
  };
}

const BASE: Files = {
  "main.ts": `import { used } from "./used";
import * as tools from "./tools";
import "./effects";
console.log(used(1), tools.twice(4));
`,
  "used.ts": `import { LIMIT, SPARE } from "./constants";
import type { Shape } from "./shape";
// A comment.
export function used(value: number): number {
  const over = () => LIMIT * 2;
  if (value > LIMIT) return over();
  return [value].map((one) => one + 1)[0]!;
}
export function unused(shape: Shape): string {
  return \`\${shape.name} \${SPARE}\`;
}
`,
  "constants.ts":
    'export const LIMIT = 5;\nexport const SPARE = 7;\nexport const WORDS = { yes: "yes" };\n',
  "shape.ts": "export type Shape = { name: string };\n",
  "tools.ts":
    "export function twice(n: number) {\n  return n * 2;\n}\nexport function thrice(n: number) {\n  return n * 3;\n}\n",
  "effects.ts":
    'import { note } from "./note";\nnote("loaded");\nexport const late = () => note("late");\n',
  "note.ts":
    "export const notes: string[] = [];\nexport function note(what: string) {\n  notes.push(what);\n  console.log(what, notes.length);\n}\n",
};

/** An edit: the file, what goes, and what comes in its place. An empty first text puts the new text at the end. */
type Edit = [path: string, was: string, is: string];
function edited(files: Files, edits: Edit[]): Files {
  const next = { ...files };
  for (const [path, was, is] of edits) {
    const text = next[path] ?? "";
    if (was !== "" && !text.includes(was)) throw new Error(`${path} does not hold ${was}`);
    next[path] = was === "" ? text + is : text.replace(was, () => is);
  }
  return next;
}

const STAYS: Record<string, Edit[]> = {
  "a comment": [["used.ts", "// A comment.", "// Another comment,\n// of two lines."]],
  "a comment that speaks to Vite alone": [["used.ts", "// A comment.", "/* @vite-ignore */"]],
  "the layout": [
    [
      "used.ts",
      "  if (value > LIMIT) return over();",
      "  if (\n    value > LIMIT\n  ) {return over()}".replace(
        "{return over()}",
        "\n    return over();"
      ),
    ],
  ],
  "a semicolon that is left out": [["used.ts", "return over();", "return over()"]],
  "other quotes": [["constants.ts", '"yes"', "'yes'"]],
  "a type": [["shape.ts", "name: string", "name: string; size?: number"]],
  "the type of a parameter": [["used.ts", "value: number): number", "value: 1 | 2): number"]],
  "a function that did not run": [["used.ts", "shape.name", "shape.name.trim()"]],
  "a function inside one that ran, that did not run": [["used.ts", "LIMIT * 2", "LIMIT * 3"]],
  "a constant that only such a function uses": [["constants.ts", "SPARE = 7", "SPARE = 8"]],
  "a constant that nothing uses": [["constants.ts", 'yes: "yes"', 'yes: "yes", no: "no"']],
  "a new function": [["tools.ts", "", "export function half(n: number) {\n  return n / 2;\n}\n"]],
  "a member of a module taken whole, that nothing names": [["tools.ts", "n * 3", "n + n + n"]],
  "a new import that is a type": [
    ["used.ts", "// A comment.", 'import type { Other } from "./other";\n'],
    ["other.ts", "", "export type Other = 1;\nconsole.log('other');\n"],
  ],
};
const CHANGES: Record<string, Edit[]> = {
  "a function that ran": [["used.ts", "one + 1", "one + 2"]],
  "a constant that it takes": [["constants.ts", "LIMIT = 5", "LIMIT = 0"]],
  "a member of a module taken whole": [["tools.ts", "n * 2", "n * 4"]],
  "a statement that runs at load": [["effects.ts", 'note("loaded")', 'note("loaded anew")']],
  "what a statement at load calls": [["note.ts", "notes.length", "notes.length * 10"]],
  "a new statement at load": [["constants.ts", "", 'console.log("constants");\n']],
  "a constant that throws at load": [
    [
      "constants.ts",
      "",
      "const shape: { a?: { b: number } } = {};\nexport const size = shape.a!.b;\n",
    ],
  ],
  "an export that is gone, which only a function that did not run uses": [
    ["constants.ts", "export const SPARE", "const SPARE"],
  ],
  "a new module that does something at load": [
    ["tools.ts", "", 'import "./other";\n'],
    ["other.ts", "", "console.log('other');\n"],
  ],
  "the order of two modules that do something": [
    ["main.ts", 'import "./effects";\n', ""],
    [
      "main.ts",
      'import { used } from "./used";',
      'import "./effects";\nimport { used } from "./used";',
    ],
    ["used.ts", "", 'console.log("used");\n'],
  ],
  "where a line ends after return": [["used.ts", "return [value]", "return\n  [value]"]],
  "an export that leads to another module": [
    ["main.ts", '"./used"', '"./again"'],
    ["again.ts", "", "export const used = (n: number) => n - 1;\n"],
  ],
  "a text that does not parse": [
    ["used.ts", "export function unused(", "export function unused(("],
  ],
};
// The last two start from a program in which both modules do something at load.
const WITH_BOTH = edited(BASE, [["used.ts", "", 'console.log("used");\n']]);

test.each(Object.entries(STAYS))("the key stays after an edit of %s", (_, edits) => {
  const { said, ...ran } = run(BASE);
  const after = edited(BASE, edits);
  expect(keyOf(after, ran)).toBe(keyOf(BASE, ran));
  expect(run(after).said).toBe(said);
});

test.each(Object.entries(CHANGES))("the key changes after an edit of %s", (name, edits) => {
  const before = name.startsWith("the order") ? WITH_BOTH : BASE;
  const ran = run(before);
  const after = edited(before, name.startsWith("the order") ? edits.slice(0, 2) : edits);
  expect(keyOf(after, ran)).not.toBe(keyOf(before, ran));
});

// Both definitions count before and after: only which name leads to which one is another.
const PAIR: Files = {
  "main.ts": 'import { left, right } from "./both";\nconsole.log(left(), right());\n',
  "both.ts": 'export { left, right } from "./pair";\n',
  "pair.ts":
    "export function left() {\n  return 1;\n}\nexport function right() {\n  return 2;\n}\n",
};
const NAMES: Record<string, [files: Files, edits: Edit[]]> = {
  "two names that change places in an import": [
    PAIR,
    [["main.ts", "{ left, right }", "{ right as left, left as right }"]],
  ],
  "two names that change places in a re-export": [
    PAIR,
    [["both.ts", "{ left, right }", "{ right as left, left as right }"]],
  ],
  "two names that change places in an export": [
    { ...PAIR, "both.ts": 'import { left, right } from "./pair";\nexport { left, right };\n' },
    [["both.ts", "export { left, right }", "export { left as right, right as left }"]],
  ],
  "two names that change places in a module taken whole": [
    {
      ...PAIR,
      "main.ts":
        'import * as both from "./both";\nconst all = Object.entries(both).map(([name, give]) => [name, give()]);\nconsole.log(JSON.stringify(all));\n',
    },
    [["both.ts", "{ left, right }", "{ right as left, left as right }"]],
  ],
  "the module from which a name comes, where both count": [
    {
      ...PAIR,
      "main.ts":
        'import { left } from "./pair";\nimport { left as other } from "./second";\nconsole.log(left(), other());\n',
      "second.ts": "export function left() {\n  return 3;\n}\n",
    },
    [
      ["main.ts", '"./pair"', '"./third"'],
      ["main.ts", '"./second"', '"./pair"'],
      ["main.ts", '"./third"', '"./second"'],
    ],
  ],
};

// What no `import` shows, and names that every object has.
const LATE: Files = {
  ...BASE,
  "late.ts": "export const size = 1;\nexport function grow() {\n  return size + 1;\n}\n",
};
const ELSEWHERE: Record<string, [files: Files, edits: Edit[]]> = {
  "a module that `import =` loads": [
    { ...LATE, "main.ts": 'import late = require("./late");\nconsole.log(late.size);\n' },
    [["late.ts", "size = 1", "size = 2"]],
  ],
  "a re-export that leads back to itself": [
    { ...PAIR, "main.ts": 'import "./both";\nconsole.log("main");\n' },
    [["both.ts", '"./pair"', '"./both"']],
  ],
  "a re-export that leads back to itself over another module": [
    {
      ...PAIR,
      "main.ts": 'import "./both";\nimport "./third";\nconsole.log("main");\n',
      "third.ts": 'export { left } from "./both";\n',
    },
    [
      ["both.ts", "{ left, right }", "{ right }"],
      ["both.ts", "", 'export { left } from "./third";\n'],
    ],
  ],
  "a function that did not run, and that was the only one to use an import: Bun no longer loads that module":
    [
      {
        ...BASE,
        "used.ts": `${BASE["used.ts"]}import { note } from "./effects2";\nexport const spare = () => note;\n`,
        "effects2.ts": 'console.log("effects2");\nexport const note = 1;\n',
      },
      [["used.ts", "export const spare = () => note;", "export const spare = () => 1;"]],
    ],
  "an import by which a module comes into a circle": [
    {
      "main.ts": 'import { b } from "./b";\nimport { a } from "./a";\nconsole.log(typeof a, b);\n',
      "a.ts": "export const a = () => 1;\n",
      "b.ts": 'import { a } from "./a";\nexport const b = a();\n',
    },
    [
      ["a.ts", "", 'import "./b";\n'],
      [
        "main.ts",
        'import { b } from "./b";\nimport { a } from "./a";',
        'import { a } from "./a";\nimport { b } from "./b";',
      ],
    ],
  ],
  "an import by which a circle is entered at another module": [
    {
      "main.ts": 'import { a } from "./a";\nconsole.log(typeof a);\n',
      "a.ts": 'import "./b";\nexport const a = () => 1;\n',
      "b.ts":
        'import { a } from "./a";\ntry {\n  console.log(a());\n} catch {\n  console.log("not yet");\n}\n',
    },
    [
      ["main.ts", "", 'import "./b";\n'],
      ["main.ts", 'import { a } from "./a";\n', ""],
      ["main.ts", "", 'import { a } from "./a";\n'],
    ],
  ],
  "an export that is gone and has a name that every object has": [
    edited(BASE, [
      ["constants.ts", "", "export const valueOf = 1;\n"],
      ["used.ts", "LIMIT, SPARE", "LIMIT, SPARE, valueOf"],
      ["used.ts", "${SPARE}", "${SPARE} ${valueOf}"],
    ]),
    [["constants.ts", "export const valueOf", "const valueOf"]],
  ],
};
// Texts that the parser takes and that Bun or its engine refuses, each put where nothing runs it, and imports that only Bun can judge.
const REFUSED: Record<string, string> = {
  "a name that is declared twice": "let spare = 1;\nconst spare = 2;\n",
  "a name that is exported twice": "export { LIMIT };\n",
  "a value for a constant": "export const set = () => {\n  LIMIT = 2;\n};\n",
  "a private name that is nowhere":
    "export const look = (one) => class { m() { return one.#no; } };\n",
  "a break outside of a loop": "export function stop() {\n  break;\n}\n",
  "two constructors": "export class Two {\n  constructor() {}\n  constructor() {}\n}\n",
  "a label twice": "export function twice() {\n  x: { x: { } }\n}\n",
  "a regular expression that is none": "export const find = () => /(/;\n",
  "the deletion of a name": "export function drop(one) {\n  delete one;\n}\n",
};
const UNUSED: Record<string, [files: Files, edits: Edit[]]> = {
  ...Object.fromEntries(
    Object.entries(REFUSED).map(([name, text]): [string, [Files, Edit[]]] => [
      name,
      [BASE, [["constants.ts", "", text]]],
    ])
  ),
  "an import whose name only a parameter has": [
    {
      ...BASE,
      "used.ts": `${BASE["used.ts"]}import { note } from "./other";\nexport const spare = () => note;\n`,
      "other.ts": 'console.log("other");\nexport const note = 1;\n',
    },
    [["used.ts", "() => note;", "(note: number) => note;"]],
  ],
  "an import whose name only a re-export has": [
    {
      ...BASE,
      "used.ts": `${BASE["used.ts"]}import { note } from "./other";\nexport const spare = () => note;\nexport { note as noted } from "./note";\n`,
      "other.ts": 'console.log("other");\nexport const note = 1;\n',
    },
    [["used.ts", "() => note;", "() => 1;"]],
  ],
  "a value for an import, which Bun refuses or not by what stands beside it": [
    {
      ...BASE,
      "used.ts": `${BASE["used.ts"]}import { twice } from "./tools";\nexport function set(one: number) {\n  twice = one;\n}\n`,
    },
    [["used.ts", "set(one: number) {", "set() {\n  let one = 2;"]],
  ],
  "a declaration that takes the name of an import": [
    {
      "main.ts": 'import { late } from "./late";\nconsole.log(late());\n',
      "late.ts":
        'import "./tools";\nimport * as more from "./tools";\nexport function late() {\n  return more.twice(2);\n}\nlet other = { twice: (n: number) => n * 5 };\n',
      "tools.ts": BASE["tools.ts"]!,
    },
    [["late.ts", "let other", "let more"]],
  ],
  "an import that only an element with a key after a spread uses": [
    {
      "main.ts": 'import { size } from "./page";\nconsole.log(size);\n',
      "page.tsx":
        'import { React } from "./other";\nexport const size = 1;\nexport const Page = (all: object) => <p {...all} key="a" />;\n',
      "other.ts": 'console.log("other");\nexport const React = { createElement: () => 1 };\n',
      "node_modules/react/package.json": '{ "name": "react", "version": "1.0.0" }',
      ...Object.fromEntries(
        ["index", "jsx-runtime", "jsx-dev-runtime"].map((name) => [
          `node_modules/react/${name}.js`,
          "export const createElement = 1, jsx = 1, jsxs = 1, jsxDEV = 1, Fragment = 1;\n",
        ])
      ),
    },
    [["page.tsx", '{...all} key="a"', 'key="a" {...all}']],
  ],
  "the function that makes the elements, which only a comment names": [
    {
      "main.ts":
        'import { page } from "./page";\nimport { make } from "./make";\nimport { make as other } from "./other";\nconsole.log(page(), make(1), other(1));\n',
      "page.tsx":
        '/** @jsxRuntime classic */\n/** @jsx make */\nimport { make } from "./make";\nexport const page = () => <p>one</p>;\n',
      "make.ts": "export const make = (...of: unknown[]) => JSON.stringify(of);\n",
      "other.ts": "export const make = (...of: unknown[]) => of.length;\n",
    },
    [["page.tsx", '"./make"', '"./other"']],
  ],
  "the module that makes the elements, which only a comment names": [
    {
      "main.ts": 'import { page } from "./page";\nconsole.log(page());\n',
      "page.tsx": "/** @jsxImportSource ./own */\nexport const page = () => <p>one</p>;\n",
      "own/jsx-dev-runtime.ts":
        "const sign = 1;\nexport const Fragment = 0;\nexport const jsxDEV = (...of: unknown[]) => JSON.stringify([sign, of[0]]);\n",
      "own/jsx-runtime.ts":
        'export { Fragment, jsxDEV as jsx, jsxDEV as jsxs } from "./jsx-dev-runtime";\n',
    },
    [["own/jsx-dev-runtime.ts", "sign = 1", "sign = 2"]],
  ],
  "a definition that is gone, and still stands among the exports": [
    {
      ...PAIR,
      "main.ts":
        'import { left, right } from "./both";\nexport const spare = () => left;\nconsole.log(right());\n',
      "pair.ts":
        "function left() {\n  return 1;\n}\nfunction right() {\n  return 2;\n}\nexport { left, right };\n",
    },
    [["pair.ts", "function left", "function other"]],
  ],
  "a name that two modules give, and both are given on": [
    {
      ...PAIR,
      "both.ts": 'export * from "./pair";\nexport * from "./second";\n',
      "second.ts": "export const other = 1;\n",
    },
    [["second.ts", "other", "left"]],
  ],
  "a name that two modules give, which only a function that did not run uses": [
    {
      ...PAIR,
      "main.ts":
        'import { left, right } from "./both";\nexport const spare = () => left;\nconsole.log(right());\n',
      "both.ts": 'export * from "./pair";\nexport * from "./second";\n',
      "second.ts": "export const other = 1;\n",
    },
    [["second.ts", "other", "left"]],
  ],
  "a default that is given on with all names, which is not among them": [
    {
      ...PAIR,
      "main.ts":
        'import it, { right } from "./both";\nexport const spare = () => it;\nconsole.log(right());\n',
      "both.ts": 'export * from "./pair";\nexport { default } from "./pair";\n',
      "pair.ts": `${PAIR["pair.ts"]}export default 1;\n`,
    },
    [["both.ts", 'export { default } from "./pair";\n', ""]],
  ],
  "a name that two modules give, in a module taken whole": [
    {
      ...PAIR,
      "main.ts": 'import * as both from "./both";\nconsole.log(Object.keys(both).join());\n',
      "both.ts": 'export * from "./pair";\nexport * from "./second";\n',
      "second.ts": "export const other = 1;\n",
    },
    [["second.ts", "other = 1;", "other = 1;\nexport const left = 1;"]],
  ],
};
// What the program does with its own text. In each case an edit that changes no behaviour of any code changes what it says.
const spoken = (say: string, more: string): Files => ({
  "main.ts": `import { inspect, format } from "node:util";\nimport * as util from "node:util";\nimport { boom, spare, Kind } from "./boom";\nconsole.log(${say});\n${more}`,
  "boom.ts":
    "// A comment.\nexport function boom(): Error {\n  const made = [0].map((at) => new Error(`boom ${at}`));\n  return made[0]!;\n}\nexport function spare(a: number) {\n  return a + 1;\n}\nexport class Kind {\n  size = 1;\n  grow(by: number) {\n    return this.size + by;\n  }\n}\n",
});
const LINE: Edit[] = [["boom.ts", "// A comment.", "// A comment\n// of two lines."]];
const BODY: Edit[] = [["boom.ts", "a + 1", "a + 2"]];
const TEXTS: Record<string, [files: Files, edits: Edit[]]> = {
  "a line above an error whose stack is read": [spoken("boom().stack", ""), LINE],
  "a line above an error whose stack is read by a name in brackets": [
    spoken('boom()["stack"]', ""),
    LINE,
  ],
  "a line above an error whose stack is read by a template in brackets": [
    spoken("boom()[`stack`]", ""),
    LINE,
  ],
  "a line above an error whose stack is read by a name from a template": [
    spoken("Reflect.get(boom(), `stack`)", ""),
    LINE,
  ],
  "a line above an error whose stack is taken apart by a template": [
    spoken("at(boom())", "function at({ [`stack`]: where }: Error) {\n  return where;\n}\n"),
    LINE,
  ],
  "a line above an error that, asked by a template in brackets, Bun shows": [
    spoken("Bun[`inspect`](boom())", ""),
    LINE,
  ],
  "a line above an error whose stack is read through Reflect": [
    spoken('Reflect.get(boom(), "stack")', ""),
    LINE,
  ],
  "a line above an error whose stack is read by a name that a function gives": [
    spoken("Object(boom())[where()]", 'function where() {\n  return "stack";\n}\n'),
    LINE,
  ],
  "a line above an error in a module with brackets and spaces in its name": [
    {
      "main.ts": 'import { boom } from "./a (b) c";\nconsole.log(boom().stack);\n',
      "a (b) c.ts": spoken("", "")["boom.ts"]!,
    },
    [["a (b) c.ts", "// A comment.", "// A comment\n// of two lines."]],
  ],
  "a line above an error whose stack the program writes itself": [
    {
      ...spoken("boom().stack", 'import "./form";\n'),
      "form.ts":
        "Error.prepareStackTrace = (_, calls) => calls.map((call) => call.getLineNumber()).join();\n",
    },
    LINE,
  ],
  "a line above an error whose stack is taken apart": [
    spoken(
      "at(boom())",
      "function at(error: Error) {\n  const { stack } = error;\n  return stack;\n}\n"
    ),
    LINE,
  ],
  "a line above an error whose stack is a parameter": [
    spoken(
      "at(boom())",
      "function at({ message, stack: where }: Error) {\n  return message + where;\n}\n"
    ),
    LINE,
  ],
  "a line above an error that Bun shows": [spoken("Bun.inspect(boom())", ""), LINE],
  "a line above an error that node shows": [spoken("inspect(boom())", ""), LINE],
  "a line above an error that node shows in a text": [spoken('format("%s", boom())', ""), LINE],
  "a line above an error that node shows in a text, by another name": [
    spoken('util.format("%o", boom())', ""),
    LINE,
  ],
  "the body of a function whose text is taken": [spoken("String(spare)", ""), BODY],
  "the body of a function that stands in a text": [spoken("`${spare}`", ""), BODY],
  "the body of a function whose text another function takes": [
    spoken("Function.prototype.toString.call(spare)", ""),
    BODY,
  ],
  "the body of an arrow function in others, beside brackets in texts": [
    {
      "main.ts": 'import { all } from "./all";\nconsole.log(String(all));\n',
      "all.ts":
        "export const all = (a: string) => [(b: number) => (c: number) => b + c, () => {}, () => \")\" + a + `(${a})` + '(', () => /[(/]\\)/.test(a), () => a.length / 2, () => (a.trim(), [a, a]), () => ({ a, b: [a] }), () => ({ a }).a, () => [a, a], () => f(a, a)];\nconst f = (...of: string[]) => of;\n",
    },
    [["all.ts", "b + c", "b - c"]],
  ],
  "the body of a function that reads stacks, and whose text is taken": [
    {
      "main.ts": 'import { all } from "./all";\nconsole.log(String(all));\n',
      "all.ts":
        "export const all = (a: Error, b?: Error) => [a.stack, (b ?? a).stack, new Error(`a${1}`).stack, [a, b][0]!.stack, { a }.a.stack, (() => a)().stack].length + 1;\n",
    },
    [["all.ts", "+ 1", "+ 2"]],
  ],
  "a class with no method that reads a stack, and whose text is taken": [
    {
      "main.ts": 'import { Place } from "./place";\nconsole.log(String(Place));\n',
      "place.ts": 'export class Place {\n  static has = Error("a").stack !== "";\n  size = 1;\n}\n',
    },
    [["place.ts", "size = 1", "size = 2"]],
  ],
  "a method of a class whose text is taken": [
    spoken("Kind.toString()", ""),
    [["boom.ts", "this.size + by", "this.size - by"]],
  ],
};
const MOMENTS: Record<string, [files: Files, edits: Edit[]]> = {
  "a comment that says the text is for Bun as it stands": [
    {
      "main.ts": 'import { one } from "./one";\nconsole.log(one);\n',
      "one.ts": "// A comment.\nexport const one: number = 1;\n",
    },
    [["one.ts", "// A comment.", "// @bun"]],
  ],
  "a comment that says the text is CommonJS for Bun": [
    {
      "main.ts": 'import { one } from "./one";\nconsole.log(one);\n',
      "one.js": "// A comment.\nexport const one = 1;\n",
    },
    [["one.js", "// A comment.", "// @bun @bun-cjs"]],
  ],
  "the first export of a module that was CommonJS": [
    { "main.ts": 'import "./one";\n', "one.js": "console.log(typeof module);\n" },
    [["one.js", "console", "export {};\nconsole"]],
  ],
  "a comment far before a call, by which Bun leaves it out": [
    {
      "main.ts": `const say = () => console.log("said");\n/* A comment. */ /* ${"long ".repeat(80)} */ say();\nexport {};\n`,
    },
    [["main.ts", "/* A comment. */", "/* @__PURE__ */"]],
  ],
  "the constant that an import() takes as the name of a module": [
    {
      "main.ts":
        'const ONE = "./first";\nconst { word } = await import(ONE);\nconsole.log(word);\nexport {};\n',
      "first.ts": 'export const word = "first";\n',
      "second.ts": 'export const word = "second";\n',
    },
    [["main.ts", "./first", "./second"]],
  ],
  "a module that an import() asks for by a constant": [
    {
      "main.ts":
        'export const ONE = "./first";\nconst { word } = await import(ONE);\nconsole.log(word);\n',
      "first.ts": 'export const word = "first";\n',
    },
    [["first.ts", '"first"', '"second"']],
  ],
  "what a module loads that an import() leads to, before another one loads it": [
    {
      "main.ts":
        'await import("./first");\nconsole.log("between");\nawait import("./second");\nexport {};\n',
      "first.ts": "export const one = 1;\n",
      "second.ts": 'console.log("second");\nexport {};\n',
    },
    [["first.ts", "export", 'import "./second";\nexport']],
  ],
  "when a module below a circle is loaded": [
    {
      "main.ts": 'import { left } from "./left";\nconsole.log(left());\n',
      "left.ts":
        'import { right } from "./right";\nexport function left() {\n  return right;\n}\nexport function give() {\n  return below;\n}\nimport { below } from "./below";\n',
      "right.ts":
        'import { give } from "./left";\nlet found = "";\ntry {\n  found = give();\n} catch {\n  found = "too early";\n}\nexport const right = found;\n',
      "below.ts": 'export const below = "below";\n',
    },
    [["right.ts", "", 'import "./below";\n']],
  ],
  "which of two modules is first, where one takes a name that the other changes": [
    {
      "main.ts":
        'import "./taker";\nimport "./changer";\nimport { has } from "./taker";\nconsole.log(has.count);\n',
      "state.ts": "export let count = 0;\nexport function more() {\n  count += 1;\n}\n",
      "taker.ts": 'import { count } from "./state";\nexport const has = { count };\n',
      "changer.ts": 'import { more } from "./state";\nmore();\n',
    },
    [["taker.ts", "export", 'import "./changer";\nexport']],
  ],
};
// Statements that look as if they did nothing when their module loads, though nobody uses what they declare.
const silent = (before: string, after: string, rest: Files = {}): [Files, Edit[]] => [
  { "main.ts": `${before}console.log("main");\nexport {};\n`, ...rest },
  [["main.ts", before, after]],
];
const TELLS =
  "class {\n  constructor(list: unknown) {\n    console.log(JSON.stringify(list));\n  }\n}";
const SILENT: Record<string, [files: Files, edits: Edit[]]> = {
  "a list that is no list of pairs": silent(
    "const spare = new Map([]);\n",
    "const spare = new Map([1]);\n"
  ),
  "a list with a hole where a pair has to be": silent(
    "const spare = new Map([]);\n",
    "const spare = new Map([,]);\n"
  ),
  "a key that a WeakMap does not take": silent(
    "const spare = new WeakMap([]);\n",
    "const spare = new WeakMap([[1, 2]]);\n"
  ),
  "a value that a WeakSet does not take": silent(
    "const spare = new WeakSet([]);\n",
    "const spare = new WeakSet([1]);\n"
  ),
  "a number that an operator does not take": silent("const spare = +1;\n", "const spare = +1n;\n"),
  "what an imported class with the name of a collection gets": silent(
    'import { Map } from "./own";\nconst spare = new Map([[1, 2]]);\n',
    'import { Map } from "./own";\nconst spare = new Map([[1, 3]]);\n',
    {
      "own.ts": `export const Map = ${TELLS};\n`,
    }
  ),
  "a variable in a block that hides a collection": silent(
    "const spare = new Set();\n",
    "const spare = new Set();\nif (spare) {\n  var Set = Array;\n}\n"
  ),
  "an empty collection where another module put its own in the place of the engine's": silent(
    'import "./other";\nconst spare = new Map();\n',
    'import "./other";\n',
    {
      "other.ts": `Object.assign(globalThis, { Map: ${TELLS} });\n`,
    }
  ),
  "what a class extends, which nobody uses": [
    {
      "main.ts": 'import "./spare";\nconsole.log("main");\n',
      "spare.ts": 'import { Base } from "./base";\nexport class Spare extends Base {}\n',
      "base.ts": "export class Base {}\n",
    },
    [["base.ts", "class Base {}", "const Base = (() => 1) as never;"]],
  ],
  "a static field that calls": silent(
    "class Spare {\n  static one = 1;\n}\n",
    'class Spare {\n  static one = console.log("one");\n}\n'
  ),
  "a list that holds a constant from further down": silent(
    "const spare = [];\nconst late = 1;\n",
    "const spare = [late];\nconst late = 1;\n"
  ),
  "a list that holds a constant of a module that is loaded later": [
    {
      "main.ts": 'import { one } from "./one";\nconsole.log(typeof one);\n',
      "one.ts": 'import "./two";\nexport const one = 1;\n',
      "two.ts":
        'import { one } from "./one";\nexport const two = () => one;\nexport const spare = [];\n',
    },
    [["two.ts", "spare = []", "spare = [one]"]],
  ],
  "a function whose name gets another value": [
    {
      "main.ts": 'import { spare } from "./own";\nconsole.log(typeof spare[0]);\n',
      "own.ts":
        "function own() {}\n// @ts-ignore\nif (own.length) own = 1;\nexport const spare = [own];\n",
    },
    [["own.ts", "if (own.length)", "if (!own.length)"]],
  ],
  "what a collection gets that another module put in the place of the engine's": silent(
    'import "./other";\nconst spare = new Map([[1, 2]]);\n',
    'import "./other";\nconst spare = new Map([[1, 3]]);\n',
    {
      "other.ts": `Object.assign(globalThis, { Map: ${TELLS} });\n`,
    }
  ),
  "what a collection gets that stood there for a while": silent(
    'import "./other";\nconst spare = new Map([[1, 2]]);\nimport "./back";\n',
    'import "./other";\nconst spare = new Map([[1, 3]]);\nimport "./back";\n',
    {
      "other.ts": `const { Map: own } = globalThis;\nglobalThis.Map = ${TELLS} as never;\nqueueMicrotask(() => {\n  globalThis.Map = own;\n});\n`,
      "back.ts": "export {};\n",
    }
  ),
  "what a changed method of a collection gets": silent(
    'import "./other";\nconst spare = new Set([1]);\n',
    'import "./other";\nconst spare = new Set([2]);\n',
    {
      "other.ts": "Set.prototype.add = function (one) {\n  console.log(one);\n  return this;\n};\n",
    }
  ),
  "a comment by which Bun leaves out a call": silent(
    'console.log("one");\n',
    '/* @__PURE__ */ console.log("one");\n'
  ),
  "a name that is `__proto__`": [
    {
      "main.ts": 'import { __proto__ as it } from "./names";\nconsole.log(it);\n',
      "names.ts":
        "const one = 1;\nconst two = 2;\nconsole.log(typeof two);\nexport { one as __proto__ };\n",
    },
    [["names.ts", "one as", "two as"]],
  ],
  "the value at the end of many re-exports": [
    {
      "main.ts": 'import { far } from "./far0";\nconsole.log(far);\n',
      ...Object.fromEntries(
        Array.from({ length: 40 }, (_, i) => [
          `far${i}.ts`,
          `export { far } from "./far${i + 1}";\n`,
        ])
      ),
      "far40.ts": "export const far = 1;\n",
    },
    [["far40.ts", "far = 1", "far = 2"]],
  ],
  "a decorator of a parameter": [
    {
      "tsconfig.json": '{ "compilerOptions": { "experimentalDecorators": true } }',
      "main.ts":
        'const log = (word: string) => {\n  console.log(word);\n  return () => {};\n};\nclass Spare {\n  one(@log("one") given: number) {\n    return given;\n  }\n}\nconsole.log("main");\nexport {};\n',
    },
    [["main.ts", '@log("one")', '@log("two")']],
  ],
};
// Where Bun shows an error it quotes lines of the program, with the marks in them.
test.each(Object.entries(TEXTS).filter(([name]) => !name.endsWith("Bun shows")))(
  "marks do not show in a program that says %s",
  (_, [files]) => {
    const columns = /:\d+\)?$/gm;
    expect(run(files).said.replace(columns, "")).toBe(run(files, false).said.replace(columns, ""));
  }
);
test.each([
  ["a program that takes no text of its own", "spare(1), { stack: 1 }.stack, String(1)"],
  [
    "the name by which an object says how to show it",
    "spare(1), typeof Bun.inspect.custom, typeof inspect.custom, typeof util.inspect.custom",
  ],
])("%s does not make every byte count", (_, say) => {
  const files = spoken(say, "");
  const { said, ...ran } = run(files);
  expect(ran.places).toEqual([]);
  const after = edited(files, LINE);
  expect(keyOf(after, ran)).toBe(keyOf(files, ran));
});

/** Loads that are another one, and nothing can meet the difference. */
const NO_MOMENTS: Record<string, [Files, [string, string, string][]]> = {
  "one more module that asks for a package": [
    {
      "main.ts":
        'import { first } from "./first";\nimport { second } from "./second";\nconsole.log(first(), typeof second);\n',
      "first.ts":
        'import { basename } from "node:path";\nexport const first = () => basename("/first");\n',
      "second.ts": "export const second = () => 2;\n",
    },
    [
      [
        "second.ts",
        "export",
        'import { basename } from "node:path";\nexport const other = () => basename("/other");\nexport',
      ],
    ],
  ],
  "one more module below a circle in which nothing acts": [
    {
      "main.ts": 'import { left } from "./left";\nconsole.log(left());\n',
      "left.ts":
        'import { right } from "./right";\nexport function left() {\n  return right();\n}\n',
      "right.ts":
        'import { left } from "./left";\nexport function right() {\n  return typeof left;\n}\n',
      "below.ts": "export const below = () => 3;\n",
    },
    [
      [
        "right.ts",
        "export",
        'import { below } from "./below";\nexport const other = () => below();\nexport',
      ],
    ],
  ],
};
test.each(Object.entries(NO_MOMENTS))("the key stays after an edit of %s", (_, [before, edits]) => {
  const after = edited(before, edits);
  const ran = run(before);
  expect(keyOf(after, ran)).toBe(keyOf(before, ran));
  expect(run(after, false).said).toBe(run(before, false).said);
});

test("one name that comes over two ways from one module is no doubt", () => {
  const files = {
    ...PAIR,
    "both.ts": 'export * from "./pair";\nexport * from "./second";\n',
    "second.ts": 'export { left } from "./pair";\n',
  };
  const { said, ...ran } = run(files);
  expect(said.trim()).toBe("0 1 2");
  const after = edited(files, [["second.ts", "", "export const spare = 1;\n"]]);
  expect(keyOf(after, ran)).toBe(keyOf(files, ran));
});
// In these a module has something that the analysis does not know, before the edit or after it: then it counts whole.
const WHOLE = new Set([
  ...[
    "a module that `import =` loads",
    "a declaration that takes the name of an import",
    "the function that makes the elements, which only a comment names",
    "the module that makes the elements, which only a comment names",
  ],
  ...[
    "a comment that says the text is for Bun as it stands",
    "a comment that says the text is CommonJS for Bun",
    "the first export of a module that was CommonJS",
    "a comment far before a call, by which Bun leaves it out",
  ],
  ...[
    "what an imported class with the name of a collection gets",
    "a variable in a block that hides a collection",
    "a comment by which Bun leaves out a call",
    "a name that is `__proto__`",
    "a decorator of a parameter",
  ],
  ...["a function whose name gets another value"],
]);
test.each(Object.entries({ ...NAMES, ...ELSEWHERE, ...UNUSED, ...TEXTS, ...MOMENTS, ...SILENT }))(
  "the key changes after an edit of %s",
  (name, [before, edits]) => {
    const { said, ...ran } = run(before);
    const after = edited(before, edits);
    expect(run(after).said).not.toBe(said);
    expect(keyOf(after, ran)).not.toBe(keyOf(before, ran));
    if (WHOLE.has(name))
      expect(
        [before, after].flatMap((files) =>
          [...factsOf(files).values()].flatMap(({ whole }) => whole)
        )
      ).not.toEqual([]);
  }
);
test.each([
  [
    "numbers, texts, lists and objects",
    'const spare = [1, "a", { b: [null] }];',
    "const spare = { c: [-1, `d`, /e/] };",
  ],
  [
    "a function in an object",
    "const spare = { one: () => 1, two() {} };",
    "const spare = [function () {}];",
  ],
  [
    "an empty collection",
    "const spare = new Map();",
    "const spare = { one: new WeakSet(), two: new Set() };",
  ],
  ["a name of a function", "const spare = { tell };", "const spare = [tell, late];"],
  [
    "a class",
    "class Spare {\n  one = tell();\n}",
    "class Spare {\n  static two = [tell];\n  constructor(private one = tell()) {}\n}",
  ],
])("a definition counts for nobody who does not use it: %s", (_, was, is) => {
  const files: Files = {
    "main.ts": `import { tell } from "./tell";\n${was}\nfunction late() {}\ntell();\n`,
    "tell.ts": 'export function tell() {\n  console.log("told");\n}\n',
  };
  const after = edited(files, [["main.ts", was, is]]);
  const ran = run(files);
  expect(run(after).said).toBe(ran.said);
  expect(keyOf(after, ran)).toBe(keyOf(files, ran));
});
test.each([
  ["import()", "await import(`./${name}`)", true],
  ["require", "require(`./${name}`)", true],
  ["require by another name", "[require].map((load) => load(`./${name}`))", true],
  ["createRequire", "createRequire(import.meta.url)(`./${name}`)", true],
  ["import.meta.require", "import.meta.require(`./${name}`)", true],
  ["import.meta.resolve", "import.meta.resolve(`./${name}`)", true],
  ["Bun.resolveSync", "Bun.resolveSync(`./${name}`, import.meta.dir)", true],
  ["eval", "eval('import(`./${name}`)')", true],
  ["a name that the text shows", 'await import("./one")', false],
  ["a name that a template shows", "await import(`./one`)", false],
  ["a name that the text shows, for require", 'require("./one")', false],
  ["a name that the text shows, for import.meta.resolve", 'import.meta.resolve("./one")', false],
  [
    "a name that the text shows, for Bun.resolveSync",
    'Bun.resolveSync("./one", import.meta.dir)',
    false,
  ],
  ["another place for Bun.resolveSync", 'Bun.resolveSync("./one", `${import.meta.dir}/`)', true],
  [
    "Bun.resolveSync by another name",
    '[Bun.resolveSync].map((find) => find("./one", import.meta.dir))',
    true,
  ],
  ["the name of a constant", "await import(ONE)", false],
  ["the name of a constant, for require", "require(ONE)", false],
  ["the name of a constant, for import.meta.resolve", "import.meta.resolve(ONE)", false],
  ["the name of a constant, for Bun.resolveSync", "Bun.resolveSync(ONE, import.meta.dir)", false],
  ["the name of a constant that an argument hides", "((ONE) => import(ONE))(`./${name}`)", true],
  [
    "the name of a constant that a variable in a block hides",
    "(() => { let ONE = `./${name}`; return import(ONE); })()",
    true,
  ],
  [
    "the name of a constant that an enum in a block hides",
    "(() => { enum ONE { two } return import(ONE as never); })()",
    true,
  ],
  ["the name of a constant with a query", "await import(AGAIN)", true],
  ["the name of a constant that is made", "await import(MADE)", true],
  ["the name of a variable", "await import(later)", true],
  ["a place for import.meta.resolve", 'import.meta.resolve("./one", `/${name}/`)', true],
  ["a member by a made name", 'import.meta[`${"resolve"}`]("./one")', true],
  ["eval by a template in brackets", "globalThis[`eval`]('import(`./${name}`)')", true],
  ["a made query", "await import(`./one?${name}`)", true],
  ["a query", 'await import("./one?first")', true],
  ["a query, for require", 'require("./one?first")', true],
  ["a query, for import.meta.resolve", 'import.meta.resolve("./one?first")', true],
  ["a query, for import", '0)); import { one as again } from "./one?first"; void ((again', true],
  ["a query, for export from", '0)); export * from "./one?first"; void ((0', true],
])("nobody can tell what counts where code makes the name of a module: %s", (_, how, isMade) => {
  const files = {
    "main.ts":
      `import { createRequire } from "node:module";\nexport const spare = createRequire.length;\nconst name = "one";\nconst ONE = "./one";\nconst AGAIN = "./one?first";\nconst MADE = "./" + name;\nlet later = "./one";\nconsole.log(typeof (${how}));\n`.replace(
        how.includes("createRequire") ? "\u0001" : /^.*createRequire.*\n.*\n/,
        ""
      ),
    "one.ts": "export const one = 1;\n",
  };
  const { ran, places } = run(files);
  expect(
    new WhatCounts(
      factsOf(files),
      (_, name) => (name === "./one" ? "one.ts" : null),
      () => "elsewhere"
    ).key(["main.ts"], ran, places).unknown !== null
  ).toBe(isMade);
});
test.each([
  ["of bun:test", 'import { expect } from "bun:test";', "expect.any(Function)", false],
  [
    "of bun:test, by a name of its own",
    'import { expect as is } from "bun:test";',
    "is.any(Function)",
    false,
  ],
  ["another", 'const expect = { any: (of) => of("return 1")() };', "expect.any(Function)", true],
  [
    "of bun:test, and an argument hides it",
    'import { expect } from "bun:test";',
    '((expect) => expect.any(Function))({ any: (of) => of("return 1")() })',
    true,
  ],
  [
    "of bun:test, and a variable in a block hides it",
    'import { expect } from "bun:test";',
    '(() => { const { expect } = { expect: { any: (of) => of("return 1")() } }; return expect.any(Function); })()',
    true,
  ],
  [
    "of bun:test, and what it gets is made",
    'import { expect } from "bun:test";',
    'expect.any([Function].map((of) => of("return Map")())[0])',
    true,
  ],
  [
    "of bun:test, in another of its methods",
    'import { expect } from "bun:test";',
    "expect.objectContaining({ Function })",
    true,
  ],
])(
  "the name Function makes no code as the whole argument of expect.any: expect %s",
  (_, from, how, isMade) => {
    const files = { "main.ts": `${from}\nconsole.log(typeof (${how}));\n` };
    const { ran, places } = run(files);
    expect(
      new WhatCounts(
        factsOf(files),
        () => null,
        () => "elsewhere"
      ).key(["main.ts"], ran, places).unknown !== null
    ).toBe(isMade);
  }
);
test("a global name that every object has is no import", () => {
  const files = { ...BASE, "main.ts": "console.log(typeof toString, typeof constructor);\n" };
  const ran = run(files);
  expect(keyOf(files, ran)).toBe(keyOf({ ...files }, ran));
});

test("the functions that ran are the ones that ran", () => {
  expect(Object.fromEntries(run(BASE).ran)).toEqual({
    "main.ts": [],
    "used.ts": ["/used~0", "/used~0/~0"],
    "constants.ts": [],
    "tools.ts": ["/twice~0"],
    "effects.ts": [],
    "note.ts": ["/note~0"],
  });
});

test("a stack makes only those modules count by every byte that stand on it", () => {
  const files = spoken("boom().stack, spare(1)", 'import { other } from "./other";\nother();\n');
  files["other.ts"] = "// A comment.\nexport function other() {\n  return 1;\n}\n";
  const ran = run(files);
  expect(ran.places.length, `${ran.places}`).toBe(2);
  const key = keyOf(files, ran);
  expect(
    keyOf(edited(files, [["other.ts", "// A comment.", "// A comment\n// of two lines."]]), ran)
  ).toBe(key);
  expect(keyOf(edited(files, LINE), ran)).not.toBe(key);
});

const PRELOADED: Files = {
  "pre.ts": 'import "./shared";\nconsole.log("pre");\n',
  "then.ts": 'console.log("then");\n',
  "shared.ts": 'console.log("shared");\nexport const shared = 1;\n',
  "first.ts": 'console.log("first");\nexport const first = 1;\n',
  "main.ts": 'import "./first";\nimport "./shared";\nconsole.log("main");\n',
};
const AFTER_BOTH = ["pre.ts", "then.ts", "main.ts"];
test("the key stays where a module loads earlier what a preload loaded already", () => {
  const after = edited(PRELOADED, [["first.ts", "", 'import "./shared";\n']]);
  const ran = run(PRELOADED, true, AFTER_BOTH);
  expect(run(after, false, AFTER_BOTH).said).toBe(run(PRELOADED, false, AFTER_BOTH).said);
  expect(keyOf(after, ran, AFTER_BOTH)).toBe(keyOf(PRELOADED, ran, AFTER_BOTH));
  // Without the preload it is another program.
  expect(keyOf(after, ran)).not.toBe(keyOf(PRELOADED, ran));
});
test("the order of the preloads counts", () => {
  const swapped = ["then.ts", "pre.ts", "main.ts"];
  const ran = run(PRELOADED, true, AFTER_BOTH);
  expect(run(PRELOADED, false, swapped).said).not.toBe(run(PRELOADED, false, AFTER_BOTH).said);
  expect(keyOf(PRELOADED, ran, swapped)).not.toBe(keyOf(PRELOADED, ran, AFTER_BOTH));
});
test.each([
  ["a preload itself", 'await import("./lazy");\n', {}],
  [
    "a module that a preload loads by import()",
    'await import("./between");\n',
    { "between.ts": 'await import("./lazy");\nexport {};\n' },
  ],
  [
    "a module that a preload loads by a computed name",
    'const name = "between";\nawait import(`./${name}`);\n',
    { "between.ts": 'await import("./lazy");\nexport {};\n' },
  ],
])(
  "what import() loads before the next preload counts from nothing where %s asks for it",
  (_, asks, more: Files) => {
    const before: Files = {
      ...more,
      "pre.ts": asks,
      "next.ts": 'import "./late";\nconsole.log("next");\n',
      "lazy.ts": 'console.log("lazy");\nexport const lazy = 1;\n',
      "late.ts": 'console.log("late");\nexport const late = 1;\n',
      "main.ts": `${"between.ts" in more ? 'import "./between";\n' : ""}console.log("main");\nexport {};\n`,
    };
    const entries = ["pre.ts", "next.ts", "main.ts"];
    const after = edited(before, [["lazy.ts", "", 'import "./late";\n']]);
    const ran = run(before, true, entries);
    expect(run(after, false, entries).said).not.toBe(run(before, false, entries).said);
    expect(keyOf(after, ran, entries)).not.toBe(keyOf(before, ran, entries));
  }
);
const ELEMENTS: Record<string, [options: object, isKnown: boolean]> = {
  "the usual way to make elements": [
    { jsx: "react-jsx", strict: true, paths: { "@/*": ["./src/*"] } },
    true,
  ],
  "that elements stay as they are written": [{ jsx: "preserve" }, true],
  "another way to make elements": [{ jsx: "react" }, false],
  "a function that makes elements": [
    { jsx: "react", jsxFactory: "h", jsxFragmentFactory: "Frag" },
    false,
  ],
  "a module that makes elements": [
    { jsx: "react-jsx", jsxImportSource: "own", paths: { "own/*": ["../lib/h.ts"] } },
    false,
  ],
  "types that are values": [{ emitDecoratorMetadata: true }, false],
  "a setting that nobody knows": [{ readsModulesBackwards: true }, false],
};
test.each(
  Object.entries(ELEMENTS).flatMap(([name, [options, isKnown]]) =>
    ["tsconfig.json", "jsconfig.json", "base.json"].map(
      (file) =>
        [
          `${name}, in ${file}`,
          file,
          JSON.stringify({ compilerOptions: options }),
          isKnown,
        ] as const
    )
  )
)("a test file runs each time where settings say %s", (name, file, text, isKnown) => {
  const at = mkdtempSync(join(scratch, "settings-"));
  for (const dir of ["app/src", "lib"]) mkdirSync(join(at, dir), { recursive: true });
  writeFileSync(join(at, "app", file), text);
  if (file === "base.json") writeFileSync(join(at, "app/tsconfig.json"), '{ "extends": "./base" }');
  writeFileSync(
    join(at, "app/src/main.tsx"),
    'import { h, Frag, other } from "../../lib/h";\nconsole.log(other, <></>);\n'
  );
  writeFileSync(
    join(at, "lib/h.ts"),
    "export const h = (what: unknown) => what;\nexport const Frag = 1;\nexport const other = 1;\n"
  );
  const unknownFor = (path: string) => {
    const project = new Project(at, [], new Sources(at, null));
    project.look([path]);
    return project.key(path, { ran: [[path, null]], places: [] }).unknown;
  };
  if (isKnown) expect(unknownFor("app/src/main.tsx"), name).toBeNull();
  else expect(unknownFor("app/src/main.tsx"), name).toContain(`app/${file} has "`);
  expect(unknownFor("lib/h.ts")).toBeNull();
});
/** What Bun makes of an element and of a function without one, for each kind of file, where the settings hold `jsx`. */
function madeUnder(jsx?: string): string {
  const at = mkdtempSync(join(scratch, "jsx-"));
  const maker = (name: string) => `export const ${name} = (what: unknown) => ["${name}", what];\n`;
  const options = { jsx, paths: { "react/*": ["./made.ts"] } };
  writeFileSync(join(at, "tsconfig.json"), JSON.stringify({ compilerOptions: options }));
  writeFileSync(
    join(at, "made.ts"),
    `${["jsx", "jsxs", "jsxDEV"].map(maker).join("")}export const React = { createElement: (what: unknown) => ["createElement", what] };\n`
  );
  const kinds = ["ts", "tsx", "js", "jsx"];
  for (const kind of kinds) {
    const element = kind === "ts" ? "1" : "<a />";
    writeFileSync(
      join(at, `one.${kind}`),
      `import { React } from "./made";\nexport const one = (of = 1) => [of ?? 2, typeof React, ${element}];\n`
    );
  }
  writeFileSync(
    join(at, "main.ts"),
    `for (const kind of ${JSON.stringify(kinds)}) {\n  const { one } = await import(\`./one.\${kind}\`);\n  console.log(kind, one(), \`\${one}\`);\n}\n`
  );
  const got = Bun.spawnSync([process.execPath, "main.ts"], {
    cwd: at,
    env: { PATH: process.env.PATH ?? "" },
  });
  expect(got.exitCode, `${got.stderr}`).toBe(0);
  return `${got.stdout}`;
}
test.each(["preserve", "react-jsxdev", "react-native"])(
  'Bun takes "jsx": "%s" as if nothing stood there',
  (jsx) => {
    expect(madeUnder(jsx)).toBe(madeUnder());
  }
);
test('Bun takes "jsx": "react" as another way to make elements', () => {
  expect(madeUnder("react")).not.toBe(madeUnder());
});
test("what makes the elements counts where its name leads to a module of the project", () => {
  const at = mkdtempSync(join(scratch, "elements-"));
  writeFileSync(
    join(at, "tsconfig.json"),
    '{ "compilerOptions": { "paths": { "react/*": ["./h.ts"] } } }'
  );
  writeFileSync(join(at, "main.tsx"), 'import { other } from "./h";\nconsole.log(other, <></>);\n');
  const key = (sign: number) => {
    writeFileSync(
      join(at, "h.ts"),
      `export const jsxDEV = (what: unknown) => what;\nexport const Fragment = ${sign};\nexport const other = 1;\n`
    );
    const project = new Project(at, [], new Sources(at, null));
    project.look(["main.tsx"]);
    return project.key("main.tsx", {
      ran: [
        ["h.ts", []],
        ["main.tsx", []],
      ],
      places: [],
    });
  };
  expect(key(1)).toEqual({ ...key(1), unknown: null });
  expect(key(2).answer).not.toBe(key(1).answer);
});
test("a project says the same of a test file until something that counts is another one", () => {
  const at = mkdtempSync(join(scratch, "looks-"));
  const write = (path: string, text: string) => writeFileSync(join(at, path), text);
  write("package.json", "{}");
  write("main.ts", 'import { used } from "./lib";\nused();\n');
  write("lib.ts", "export function used() { return 1; }\nexport function other() { return 1; }\n");
  const project = new Project(at, [], new Sources(at, null));
  const key = (functions: string[]) => {
    project.look(["main.ts"]);
    const used: Used = {
      ran: [
        ["lib.ts", functions],
        ["main.ts", []],
      ],
      places: [],
    };
    const { answer, unknown } = project.key("main.ts", used);
    expect(unknown).toBeNull();
    return answer;
  };
  const first = key(["/used~0"]);
  expect(key(["/used~0"])).toBe(first);
  expect(key(["/used~0", "/other~0"])).not.toBe(first);
  write("lib.ts", "export function used() { return 1; }\nexport function other() { return 2; }\n");
  expect(key(["/used~0"])).toBe(first);
  write("lib.ts", "export function used() { return 2; }\nexport function other() { return 2; }\n");
  expect(key(["/used~0"])).not.toBe(first);
  write("lib.ts", "export function used() { return 1; }\nexport function other() { return 1; }\n");
  expect(key(["/used~0"])).toBe(first);
});
test.each(Object.keys(CONTROLS))(
  "the proof's control `%s` is the plug-in with something left out",
  (control) => {
    const at = mkdtempSync(join(scratch, "control-"));
    expect(copyPlugin(at, control)).toBe(join(at, "bun-test-plugin.ts"));
    for (const [file] of CONTROLS[control]!)
      expect(readFileSync(join(at, file), "utf8")).not.toBe(
        readFileSync(join(import.meta.dir, file), "utf8")
      );
  }
);
test("where a package leads counts for code that uses it", () => {
  const before: Files = {
    "main.ts": 'import { name } from "pack";\nconsole.log(name);\n',
    "node_modules/pack/index.js": 'export const name = "pack";\n',
  };
  const ran = run(before);
  const key = (leads: string) =>
    new WhatCounts(
      factsOf(before),
      () => null,
      () => leads
    ).key(["main.ts"], ran.ran, []).key;
  expect(key("node_modules/pack/index.js")).not.toBe(key("web/node_modules/pack/index.js"));
});
