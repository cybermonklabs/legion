// Makes small programs of some modules from a seed, edits each one at random, and runs it before and after. Where what the program says is
// another and the key is the same, a result would have been kept that is wrong.
//
//   bun made-programs.ts <first seed> <programs> [<edits of each>]   counts; prints each wrong keep with its seed; exit 1 if there is one
//   bun made-programs.ts show <seed> <edit>                          that program, the edit, and what both say
//   bun made-programs.ts files <first seed> <programs> [<edits of each>]   the same where imports have no ending and files come and go
//   bun made-programs.ts show-files <seed> <edit>
//
// A few thousand programs run in one process, so start one process for each range of seeds.
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { hearTexts } from "../hear";
import { type ModuleFacts, readModule, withMarks } from "../module-facts";
import { Project, Sources } from "../project";
import { MARKS_GLOBAL, type Places } from "../told";
import { WhatCounts } from "../what-counts";

type Kind =
  | "value"
  | "variable"
  | "object"
  | "plain"
  | "empty"
  | "function"
  | "async"
  | "generator"
  | "class"
  | "enum"
  | "map"
  | "nothing";
type Item = { text: string; name: string | null; kind: Kind };
type Import = { from: string; name: string; as: string; kind: Kind };
type Export = { local: string; as: string };
type Again = { from: string; name: string; as: string };
type Module = {
  path: string;
  imports: Import[];
  items: Item[];
  exports: Export[];
  again: Again[];
  stars: string[];
  only: string[];
};
type Program = Module[];
// Every way to run again what runs already goes through `tick()`, which ends a program that would not end.

const NAMES = ["a", "b", "c", "d", "e", "f", "g", "h", "i", "j"];
const KEYS = ["k", "l", "m"];

class Chance {
  #state: number;
  /** Code of this program takes functions as text, and stacks. Then every byte counts, so only some programs do. */
  readonly speaks: boolean;
  constructor(seed: number, speaks = false) {
    this.speaks = speaks;
    this.#state = (seed * 2654435761) >>> 0;
  }
  next(): number {
    this.#state = (this.#state + 0x6d2b79f5) >>> 0;
    let mixed = Math.imul(this.#state ^ (this.#state >>> 15), this.#state | 1);
    mixed ^= mixed + Math.imul(mixed ^ (mixed >>> 7), mixed | 61);
    return ((mixed ^ (mixed >>> 14)) >>> 0) / 4294967296;
  }
  below(n: number): number {
    return Math.floor(this.next() * n);
  }
  is(part: number): boolean {
    return this.next() < part;
  }
  of<T>(list: readonly T[]): T {
    return list[this.below(list.length)]!;
  }
}

type Scope = { names: Map<string, Kind>; locals: string[] };

/** An expression. What it uses is in scope, or hidden, or not there yet: programs that throw are programs too. */
function expression(r: Chance, scope: Scope, depth: number): string {
  const inner = () => expression(r, scope, depth - 1);
  const literal = () => (r.is(0.7) ? `${r.below(9)}` : `"s${r.below(9)}"`);
  if (depth <= 0) return scope.locals.length && r.is(0.4) ? r.of(scope.locals) : literal();
  if (scope.names.size && r.is(0.62)) {
    const [name, kind] = r.of([...scope.names]);
    if (r.speaks && r.is(0.1)) return `String(${name})`;
    switch (kind) {
      case "function":
        return r.is(0.8)
          ? `${name}(${inner()})`
          : r.of([name, `[1, 2].map(${name})`, `typeof ${name}`, `${name}.length`]);
      case "generator":
        return `[...${name}(${inner()})]`;
      case "async":
        return r.of([`(${name}(${inner()}), ${inner()})`, name]);
      case "class":
        return r.of([
          `new ${name}(${inner()}).m(${inner()})`,
          `new ${name}(${inner()}).k`,
          `new ${name}(1).q`,
          `${name}.s`,
          `${name}.t(${inner()})`,
          `new ${name}(2) instanceof ${name}`,
          name,
        ]);
      case "object":
        return r.of([
          `${name}.${r.of(KEYS)}`,
          `${name}[${JSON.stringify(r.of(KEYS))}]`,
          `${name}[["k", "l", "m"][num(${inner()}) % 3]]`,
          name,
          `{ ...${name} }.l`,
          `call(${name}.${r.of(KEYS)}, ${inner()})`,
        ]);
      case "enum":
        return r.of([`${name}.${r.of(["A", "B", "C"])}`, `${name}[1]`, name]);
      case "plain":
        return r.of([
          `call(${name}.k, ${inner()})`,
          `call(${name}[${r.below(3)}], ${inner()})`,
          `${name}.l`,
          `call(${name}.l?.k, ${inner()})`,
          name,
        ]);
      case "empty":
        return r.of([
          `${name}.size`,
          `(${name}.set ?? ${name}.add).call(${name}, ${inner()}, ${inner()})`,
          `${name}.has(${inner()})`,
          name,
        ]);
      case "map":
        return `call(${name}.get(${r.below(3)}), ${inner()})`;
      default:
        return name;
    }
  }
  if (r.speaks && r.is(0.05))
    return r.of([
      'new Error("s").stack',
      'new Error("s")["stack"]',
      '(({ stack }) => stack)(new Error("s"))',
      'Reflect.get(new Error("s"), "stack")',
    ]);
  switch (r.below(9)) {
    case 0:
      return `num(${inner()}) + num(${inner()})`;
    case 1:
      return `(num(${inner()}) > ${r.below(9)} ? ${inner()} : ${inner()})`;
    case 2:
      return `({ k: ${inner()}, l: ${inner()} })`;
    case 3:
      return `[${inner()}, ${inner()}]`;
    case 4: {
      const local = r.of(NAMES);
      return `((${local}) => ${expression(r, hide(scope, [local]), depth - 1)})(${inner()})`;
    }
    case 5:
      return `\`t\${num(${inner()})}\``;
    case 6:
      return `(${inner()} ?? ${inner()})`;
    case 7:
      return `((p = ${inner()}) => p)()`;
    default:
      return literal();
  }
}

/** The scope in a function that declares these names itself. */
function hide(scope: Scope, locals: string[]): Scope {
  const names = new Map(scope.names);
  for (const local of locals) names.delete(local);
  return { names, locals: [...scope.locals.filter((one) => !locals.includes(one)), ...locals] };
}

function body(r: Chance, scope: Scope, depth: number): string {
  const lines = ["tick();"];
  let now = scope;
  for (let n = r.below(3); n > 0; n--) {
    const value = () => expression(r, now, depth);
    switch (r.below(9)) {
      case 7: {
        const variables = [...now.names].filter(([, kind]) => kind === "variable");
        if (variables.length) lines.push(`${r.of(variables)[0]} = ${value()};`);
        break;
      }
      case 8: {
        const objects = [...now.names].filter(([, kind]) => kind === "object");
        if (objects.length)
          lines.push(
            `if (typeof ${r.of(objects)[0]} === "object") try { ${r.of(objects)[0]}.${r.of(KEYS)} = ${value()}; } catch { log("fixed"); }`
          );
        break;
      }
      case 0: {
        // A name of the module can stand here for another value.
        const local = r.is(0.3) ? r.of(NAMES) : `v${r.below(3)}`;
        if (lines.some((line) => line.startsWith(`let ${local} `))) break;
        if (now.locals.includes(local)) break;
        lines.push(`let ${local} = ${value()};`);
        now = hide(now, [local]);
        break;
      }
      case 1:
        lines.push(`if (num(${now.locals[0] ?? "1"}) > ${r.below(6)}) return ${value()};`);
        break;
      case 2:
        lines.push(`try { log(${value()}); } catch (error) { log("caught"); }`);
        break;
      case 3:
        lines.push(`for (const one of [1, 2]) { ${value()}; }`);
        break;
      case 4:
        lines.push(
          `function w(p) { tick(); return ${expression(r, hide(now, ["p"]), 1)}; }`,
          `if (num(${value()}) % 2) w(1);`
        );
        now = { ...now, locals: now.locals.filter((one) => one !== "w") };
        if (lines.filter((line) => line.startsWith("function w")).length > 1) lines.splice(-2, 2);
        break;
      case 5:
        lines.push(`log(${value()});`);
        break;
      default:
        lines.push(
          `switch (num(${value()}) % 3) { case 0: return ${value()}; case 1: log("one"); }`
        );
    }
  }
  lines.push(`return ${expression(r, now, depth)};`);
  return lines.join(" ");
}

function item(r: Chance, scope: Scope, name: string, wanted?: Kind): Item {
  const value = (depth = 2) => expression(r, scope, depth);
  const made = (kind: Kind, text: string): Item => ({ text, name, kind });
  const classes = [...scope.names].filter(([one, kind]) => kind === "class" && one !== name);
  const inFunction = hide(scope, ["p"]);
  const kind =
    wanted ??
    r.of<Kind>([
      "value",
      "value",
      "variable",
      "object",
      "object",
      "function",
      "function",
      "function",
      "async",
      "class",
      "class",
      "enum",
      "generator",
      "map",
      "plain",
      "plain",
      "empty",
    ]);
  switch (kind) {
    case "object": {
      const part = () => {
        const given = [...scope.names.keys()];
        return r.of([
          value(1),
          given.length ? r.of(given) : "1",
          `(p) => { ${body(r, inFunction, 1)} }`,
          `function (p) { ${body(r, inFunction, 1)} }`,
        ]);
      };
      const method = r.is(0.3)
        ? `, m(p) { ${body(r, inFunction, 1)} }`
        : r.is(0.3)
          ? `, get m() { tick(); return ${value(1)}; }`
          : r.is(0.3)
            ? `, ["m"]: ${part()}`
            : "";
      return made("object", `const ${name} = { k: ${part()}, l: ${part()}${method} };`);
    }
    case "function":
      return made(
        "function",
        r.of([
          `function ${name}(p) { ${body(r, inFunction, 2)} }`,
          `function ${name}(p = (tick(), ${value(1)})) { ${body(r, inFunction, 2)} }`,
          `const ${name} = (p) => (tick(), ${expression(r, inFunction, 2)});`,
          `const ${name} = (p) => { ${body(r, inFunction, 2)} };`,
        ])
      );
    case "variable":
      return made(
        "variable",
        r.of([`let ${name} = ${value(1)};`, `var ${name} = ${value(1)};`, `let ${name};`])
      );
    case "async":
      return made(
        "async",
        r.of([
          `async function ${name}(p) { ${body(r, inFunction, 1)} }`,
          `const ${name} = async (p) => { await null; ${body(r, inFunction, 1)} };`,
        ])
      );
    case "generator":
      return made(
        "generator",
        `function* ${name}(p) { tick(); yield ${expression(r, inFunction, 1)}; yield ${expression(r, inFunction, 1)}; }`
      );
    case "class": {
      const base = classes.length && r.is(0.35) ? ` extends ${r.of(classes)[0]}` : "";
      const parts = [
        `k = (tick(), ${value(1)});`,
        `static s = ${r.is(0.5) ? value(1) : value(0)};`,
        `m(p) { ${body(r, inFunction, 1)} }`,
        `get q() { tick(); return ${value(1)}; }`,
        `static t(p) { ${body(r, inFunction, 1)} }`,
        r.is(0.6)
          ? `constructor(p) { ${base ? "super(p); " : ""}tick(); this.n = ${expression(r, inFunction, 1)}; }`
          : `constructor(private n = (tick(), ${value(1)})) { ${base ? "super(n); " : ""}tick(); }`,
        `static { ${r.is(0.3) ? `log(${value(1)});` : ""} }`,
        `#own = (tick(), ${value(1)}); own() { return this.#own; }`,
      ].filter((_, i) => r.is(i === 6 ? 0.15 : 0.6));
      return made("class", `class ${name}${base} { ${parts.join(" ")} }`);
    }
    case "enum":
      return made(
        "enum",
        `enum ${name} { A${r.is(0.5) ? ` = ${r.below(5)}` : ""}, B = ${r.below(5)}, C = "c${r.below(5)}" }`
      );
    case "plain": {
      // What does nothing when it is loaded: literals, functions, and names that lead to functions or to something else.
      const given = [...scope.names]
        .filter(([, kind]) => ["function", "async", "generator"].includes(kind) || r.is(0.1))
        .map(([one]) => one);
      const part = (depth: number): string =>
        r.of([
          () => `${r.below(9)}`,
          () => `"s${r.below(9)}"`,
          () => `-${r.below(9)}`,
          () => (given.length ? r.of(given) : "null"),
          () => (given.length ? r.of(given) : "true"),
          () => `(p) => { ${body(r, inFunction, 1)} }`,
          () => `new ${r.of(["Map", "Set"])}()`,
          () => (depth ? `{ k: ${part(depth - 1)} }` : "[]"),
        ])();
      return made(
        "plain",
        `const ${name} = ${r.is(0.5) ? `{ k: ${part(1)}, l: ${part(1)} }` : `[${part(1)}, ${part(1)}]`};`
      );
    }
    case "empty":
      return made(
        "empty",
        `const ${name} = new ${r.of(["Map", "Set", "Map", "Set", "WeakMap", "WeakSet"])}();`
      );
    case "map":
      return made(
        "map",
        `const ${name} = new Map([[0, ${value(0)}], [1, ${r.is(0.5) ? value(1) : `(p) => { ${body(r, inFunction, 1)} }`}]]);`
      );
    case "nothing":
      return {
        ...made(
          "nothing",
          r.of([
            `log(${value()});`,
            `if (num(${value()}) > 3) log("more");`,
            `try { ${value()}; } catch { log("caught at the top"); }`,
            `for (const one of [1, 2]) log(num(one) + num(${value(1)}));`,
          ])
        ),
        name: null,
      };
    default:
      return made(
        "value",
        r.of([
          `const ${name} = ${value(0)};`,
          `const ${name} = ${value()};`,
          `const { k: ${name} = ${value(0)} } = ({ k: ${value(1)} });`,
          `const [${name}] = [${value(1)}];`,
        ])
      );
  }
}

function program(r: Chance): Program {
  const size = 3 + r.below(3);
  const modules: Program = [];
  // The last module first, so that most imports lead to one that is there.
  for (let at = size - 1; at >= 0; at--) {
    const module: Module = {
      path: `m${at}.ts`,
      imports: [],
      items: [],
      exports: [],
      again: [],
      stars: [],
      only: [],
    };
    const free = [...NAMES].sort(() => r.next() - 0.5);
    const names = new Map<string, Kind>();
    for (let n = modules.length ? 1 + r.below(4) : 0; n > 0 && free.length > 4; n--) {
      const from = r.of(modules);
      const given = gives(modules, from.path);
      const as = free.pop()!;
      if (r.is(0.12)) {
        module.imports.push({ from: from.path, name: "*", as, kind: "object" });
        names.set(as, "object");
      } else if (given.size) {
        const [name, kind] = r.of([...given]);
        module.imports.push({ from: from.path, name, as, kind });
        names.set(as, kind);
      }
    }
    if (modules.length && r.is(0.15)) module.only.push(r.of(modules).path);
    const scope: Scope = { names, locals: [] };
    const planned = Array.from({ length: 2 + r.below(4) }, () => free.pop()).filter(
      (one) => one !== undefined
    );
    for (const name of planned) {
      const made = item(r, scope, name);
      module.items.push(made);
      names.set(name, made.kind);
      if (r.is(0.8))
        module.exports.push({ local: name, as: r.is(0.75) ? name : r.of([...NAMES, "default"]) });
      if (r.is(0.2)) module.items.push(item(r, scope, "", "nothing"));
    }
    module.exports = module.exports.filter(
      ({ as }, i, all) => all.findIndex((one) => one.as === as) === i
    );
    if (modules.length && r.is(0.3)) {
      const from = r.of(modules);
      const given = [...gives(modules, from.path).keys()].filter(
        (name) => !module.exports.some(({ as }) => as === name)
      );
      if (given.length) {
        const name = r.of(given);
        module.again.push({
          from: from.path,
          name,
          as: r.is(0.6) || module.exports.some(({ as }) => as === "z") ? name : "z",
        });
      }
    }
    if (modules.length && r.is(0.15)) module.stars.push(r.of(modules).path);
    if (at === 0) {
      for (const name of [...names.keys()].slice(0, 6)) {
        if (names.get(name) === "async")
          module.items.push({
            text: `log(await ${name}(${r.below(9)}));`,
            name: null,
            kind: "nothing",
          });
        else
          module.items.push({
            text: r.is(0.5)
              ? `log(${expression(r, { names: new Map([[name, names.get(name)!]]), locals: [] }, 2)});`
              : `try { log(${expression(r, scope, 3)}); } catch (error) { log(error); }`,
            name: null,
            kind: "nothing",
          });
      }
      // A module that no import shows: by a name that is made in the run, or by another name for require.
      if (modules.length && r.is(0.15))
        module.items.push({
          text: `log((await import("./" + ${JSON.stringify(r.of(modules).path)})).${r.of(NAMES)});`,
          name: null,
          kind: "nothing",
        });
      if (modules.length && r.is(0.15))
        module.items.push({
          text: `log((await import("./${r.of(modules).path}${r.of(["", "", "", "", "?first"])}")).${r.of(NAMES)});`,
          name: null,
          kind: "nothing",
        });
      if (modules.length && r.is(0.15)) module.items.push(...asksByConstant(r, r.of(modules).path));
      if (modules.length && r.is(0.15))
        module.items.push({
          text: `try { log(import.meta.resolve("./${r.of(["m1", "m2", "m3", "m4", "m5"])}.ts")); } catch (error) { log(error.name); }`,
          name: null,
          kind: "nothing",
        });
      if (modules.length && r.is(0.15))
        module.items.push({
          text: `try { log(Bun.resolveSync("./${r.of(["m1", "m2", "m3", "m4", "m5"])}${r.of(["", ".ts"])}", import.meta.dir)); } catch (error) { log(error.name); }`,
          name: null,
          kind: "nothing",
        });
      if (modules.length && r.is(0.15))
        module.items.push({
          text: `log(expect.any(Function).asymmetricMatch?.(${r.of(["log", "1"])}) ?? "asked");`,
          name: null,
          kind: "nothing",
        });
      if (modules.length && r.is(0.15))
        module.items.push({
          text: `log(process.getBuiltinModule("module").createRequire(import.meta.url)("./${r.of(modules).path}").${r.of(NAMES)});`,
          name: null,
          kind: "nothing",
        });
    }
    modules.push(module);
  }
  // Now and then a circle: an earlier module asks for a later one.
  if (r.is(0.2)) {
    const [late, early] = [r.of(modules), r.of(canBeAsked(modules))];
    const given = [...gives(modules, early.path)];
    const taken = new Set([
      ...late.imports.map(({ as }) => as),
      ...late.items.map(({ name }) => name),
    ]);
    const as = NAMES.find((name) => !taken.has(name));
    if (given.length && as && late !== early) {
      const [name, kind] = r.of(given);
      late.imports.push({ from: early.path, name, as, kind });
      late.items.push(
        r.is(0.5)
          ? { ...item(r, { names: new Map([[as, kind]]), locals: [] }, "", "nothing") }
          : { text: `log(typeof ${as});`, name: null, kind: "nothing" }
      );
    }
  }
  return modules.reverse();
}

/** Whether the module `from` is `to` or loads it: with an `await` of `from` in the text of `to`, each would wait for the other. */
function leadsTo(modules: Program, from: string, to: string, seen = new Set<string>()): boolean {
  if (from === to) return true;
  const module = modules.find(({ path }) => path === from);
  if (!module || seen.has(from)) return false;
  seen.add(from);
  const asked = [
    ...[...module.imports, ...module.again].map((one) => one.from),
    ...module.stars,
    ...module.only,
    ...module.items.flatMap(({ text }) => text.match(/m\d\.ts/g) ?? []),
  ];
  return asked.some((path) => leadsTo(modules, path, to, seen));
}

/** The modules that another one can ask for: a program that waits for an import of itself never ends. */
function canBeAsked(modules: Program): Program {
  return modules.filter(
    ({ path, items }) =>
      path !== "m0.ts" ||
      !items.some(({ text }) => text.startsWith("log(await") || text.includes("await import"))
  );
}

function gives(modules: Program, path: string, depth = 0): Map<string, Kind> {
  const found = new Map<string, Kind>();
  const module = modules.find((one) => one.path === path);
  if (!module || depth > 5) return found;
  for (const star of module.stars)
    for (const [name, kind] of gives(modules, star, depth + 1))
      if (name !== "default") found.set(name, kind);
  for (const { from, name, as } of module.again)
    found.set(as, gives(modules, from, depth + 1).get(name) ?? "value");
  for (const { local, as } of module.exports)
    found.set(
      as,
      module.items.find(({ name }) => name === local)?.kind ??
        module.imports.find((one) => one.as === local)?.kind ??
        "value"
    );
  return found;
}

/** Half of the modules write `export` before what they define. */
function isInline(module: Module, { local, as }: Export): boolean {
  const defined = module.items.find(({ name }) => name === local);
  return (
    Number(module.path[1]) % 2 === 1 &&
    !!defined &&
    (as === local || as === "default") &&
    module.exports.filter((one) => one.local === local).length === 1
  );
}

/** Imports name a module with its ending, so that no other file can come before it. */
let hasEndings = true;
function textOf(module: Module): string {
  const lines = [
    ...module.only.map((from) => `import "./${from}";`),
    ...module.imports.map(({ from, name, as }) =>
      name === "*"
        ? `import * as ${as} from "./${from}";`
        : `import { ${name === as ? name : `${name} as ${as}`} } from "./${from}";`
    ),
    ...module.again.map(({ from, name, as }) => `export { ${name} as ${as} } from "./${from}";`),
    ...module.stars.map((from) => `export * from "./${from}";`),
    ...(module.items.some(({ text }) => text.includes("expect.any("))
      ? ['import { expect } from "bun:test";']
      : []),
    ...module.items.map(({ text, name }) => {
      // `export` before the definition, where it is given under its own name or as the default.
      const given = module.exports.find(({ local }) => local === name);
      if (!given || !name || !isInline(module, given)) return text;
      if (given.as === name) return `export ${text}`;
      return /^(?:async )?(?:function|class)/.test(text)
        ? `export default ${text}`
        : `${text} export default ${name};`;
    }),
  ];
  const listed = module.exports.filter((one) => !isInline(module, one));
  if (listed.length)
    lines.push(
      `export { ${listed.map(({ local, as }) => (local === as ? local : `${local} as ${as}`)).join(", ")} };`
    );
  const text = `${lines.join("\n")}\n`;
  return hasEndings ? text : text.replace(/(["/])(m\d)\.ts"/g, '$1$2"');
}

/** A constant, and a call that takes it as the name of a module. */
function asksByConstant(r: Chance, path: string): Program[number]["items"] {
  return [
    { text: `const asked = "./${path}";`, name: null, kind: "nothing" },
    {
      text: `try { log((await import(asked)).${r.of(NAMES)}); } catch (error) { log(error.name); }`,
      name: null,
      kind: "nothing",
    },
  ];
}

const EDITS = [
  "a comment with a word for Bun",
  "a comment with a word for Bun",
  "a name of the engine gets another value",
  "a copy of a module",
  "a constant names another module",
  "a comment that lets Bun leave out a call",
  "a list that does not fit",
  "a literal",
  "a name for another name",
  "a definition anew",
  "a definition of another kind",
  "two items change places",
  "an item goes",
  "a new item",
  "two imports change places",
  "another name from the same module",
  "the same name from another module",
  "two exports change places",
  "a re-export leads elsewhere",
  "another order of imports",
  "one more module is loaded",
  "a name is hidden",
  "an export goes",
  "a comment and a type",
  "a name is put into an object",
];

/** Changes the program in one place. Gives what it did; null where the program has no such place. */
function edit(r: Chance, modules: Program): string | null {
  const what = r.of(EDITS);
  const module = r.of(modules);
  const names = new Map<string, Kind>([
    ...module.imports.map(({ as, kind }) => [as, kind] as const),
    ...module.items.flatMap(({ name, kind }) => (name ? [[name, kind] as const] : [])),
  ]);
  const scope: Scope = { names, locals: [] };
  const at = r.below(module.items.length);
  const one = module.items[at];
  const swap = <T>(list: T[], change: (a: T, b: T) => void): boolean => {
    if (list.length < 2) return false;
    const i = r.below(list.length);
    const j = (i + 1 + r.below(list.length - 1)) % list.length;
    change(list[i]!, list[j]!);
    return true;
  };
  /** One of the places where the pattern fits, changed. */
  const inText = (text: string, pattern: RegExp, to: (was: string) => string): string | null => {
    const found = [...text.matchAll(pattern)];
    if (!found.length) return null;
    const hit = r.of(found);
    return text.slice(0, hit.index) + to(hit[0]) + text.slice(hit.index + hit[0].length);
  };
  const isDone = (): boolean => {
    switch (what) {
      case "a literal": {
        const next =
          one &&
          inText(one.text, /\b\d\b|"s\d"/g, (was) =>
            was.startsWith('"') ? `"s${r.below(9)}"` : `${r.below(9)}`
          );
        if (!next || next === one.text) return false;
        one.text = next;
        return true;
      }
      case "a name for another name": {
        const next =
          one &&
          inText(one.text, /(?<![.\w"])[a-j](?![\w"]|: |\) =>| = )/g, () =>
            r.of([...names.keys()])
          );
        if (!next || next === one.text) return false;
        one.text = next;
        return true;
      }
      case "a definition anew":
      case "a definition of another kind":
        if (!one?.name) return false;
        module.items[at] = item(
          r,
          scope,
          one.name,
          what === "a definition anew" ? one.kind : undefined
        );
        return true;
      case "two items change places":
        return swap(module.items, (a, b) => {
          const was = { ...a };
          Object.assign(a, b);
          Object.assign(b, was);
        });
      case "an item goes":
        if (!one) return false;
        module.items.splice(at, 1);
        module.exports = module.exports.filter(({ local }) => local !== one.name);
        return true;
      case "a new item": {
        const free = NAMES.filter((name) => !names.has(name));
        module.items.splice(
          at,
          0,
          free.length && r.is(0.5) ? item(r, scope, r.of(free)) : item(r, scope, "", "nothing")
        );
        return true;
      }
      case "two imports change places":
        return swap(
          module.imports,
          (a, b) => ([a.from, a.name, b.from, b.name] = [b.from, b.name, a.from, a.name])
        );
      case "another name from the same module": {
        if (!module.imports.length) return false;
        const from = r.of(module.imports);
        const given = [...gives(modules, from.from).keys()];
        if (!given.length) return false;
        from.name = r.of(given);
        return true;
      }
      case "the same name from another module": {
        if (!module.imports.length) return false;
        const from = r.of(module.imports);
        from.from = r.of(canBeAsked(modules)).path;
        return true;
      }
      case "two exports change places":
        return swap(module.exports, (a, b) => ([a.as, b.as] = [b.as, a.as]));
      case "a re-export leads elsewhere": {
        if (!module.again.length) return false;
        const again = r.of(module.again);
        const from = r.of(canBeAsked(modules));
        const given = [...gives(modules, from.path).keys()];
        if (!given.length) return false;
        [again.from, again.name] = [from.path, r.of(given)];
        return true;
      }
      case "another order of imports":
        if (module.imports.length < 2) return false;
        module.imports.reverse();
        return true;
      case "one more module is loaded":
        module.only.push(r.of(canBeAsked(modules)).path);
        return true;
      case "a name is hidden": {
        const next =
          one &&
          inText(
            one.text,
            /tick\(\);/g,
            () => `tick(); let ${r.of([...names.keys()])} = ${r.below(9)};`
          );
        if (!next) return false;
        one.text = next;
        return true;
      }
      case "a comment that lets Bun leave out a call": {
        const next =
          one &&
          inText(
            one.text,
            /(?<![.\w])(?:log|call|num|new \w+|[a-j])\(/g,
            (was) => `/* @__PURE__ */ ${was}`
          );
        if (!next) return false;
        one.text = next;
        return true;
      }
      case "a list that does not fit": {
        const next =
          one &&
          (inText(
            one.text,
            /new Map\(\[/g,
            (was) => `${was}${r.of(["1, ", "[], ", ", ", "{}, ", '"s1", '])}`
          ) ??
            inText(one.text, /new (?:Weak)?(?:Map|Set)\(\)/g, (was) =>
              was.replace("()", r.of(["([1])", "([[1, 2]])", "([])", "(1)", "([,])", '("s1")']))
            ));
        if (!next) return false;
        one.text = next;
        return true;
      }
      case "a comment with a word for Bun":
        // At the top of the text, or before one of the definitions.
        module.items.splice(r.is(0.4) ? 0 : at, 0, {
          text: r.of([
            "// @bun",
            "// @bun @bun-cjs",
            "/* @jsx a */",
            "/* #__NO_SIDE_EFFECTS__ */",
            "// @__NO_SIDE_EFFECTS__",
            "/* @__PURE__ */",
            "// @preserve",
            "/* @internal */",
          ]),
          name: null,
          kind: "nothing",
        });
        return true;
      case "a name of the engine gets another value":
        module.items.splice(at, 0, {
          text: r.of([
            "{ var Map = class { constructor(...p) { log(p.length); } }; }",
            "{ var Set = class { constructor(...p) { log(p.length); } }; }",
            "var WeakMap = Array;",
          ]),
          name: null,
          kind: "nothing",
        });
        return true;
      case "a copy of a module":
        module.items.push({
          text: `log((await import("./${r.of(canBeAsked(modules).filter(({ path }) => path !== "m0.ts" && !leadsTo(modules, path, module.path)))?.path ?? "m9.ts"}${r.of(["", "", "", "", "?first"])}")).${r.of(NAMES)});`,
          name: null,
          kind: "nothing",
        });
        return true;
      case "a constant names another module": {
        const path = r.of(
          canBeAsked(modules).filter(
            (to) => to.path !== "m0.ts" && !leadsTo(modules, to.path, module.path)
          )
        )?.path;
        const constant = module.items.find(({ text }) => text.startsWith("const asked"));
        if (!path || constant?.text.includes(path)) return false;
        if (constant) constant.text = `const asked = "./${path}";`;
        else module.items.push(...asksByConstant(r, path));
        return true;
      }
      case "an export goes":
        if (!module.exports.length) return false;
        module.exports.splice(r.below(module.exports.length), 1);
        return true;
      case "a comment and a type":
        module.items.splice(at, 0, {
          text: `// Another comment.\ntype T${r.below(9)} = { k: number };`,
          name: null,
          kind: "nothing",
        });
        return true;
      default: {
        if (one?.kind !== "object") return false;
        one.text = one.text.replace(/\bk: /, () => `k: ${r.of([...names.keys()])}, j: `);
        return true;
      }
    }
  };
  return names.size && isDone() ? `${what} in ${module.path}` : null;
}

/** What stands beside the modules after an edit: files that came, and modules under another name, or gone. */
type Files = { come: [path: string, text: string][]; go: [path: string, to: string | null][] };
const FILE_EDITS = ["a file comes", "a file goes", "a file gets another name"];

/** Lets a file come, go or get another name where names have no ending, so that an import can lead elsewhere though no module changed. */
function editFiles(r: Chance, modules: Program): { did: string; files: Files } {
  const what = r.of(FILE_EDITS);
  const module = r.of(modules.slice(1));
  const name = module.path.slice(0, -3);
  // Bun takes the first two before `.ts`.
  const other = `${name}${r.is(0.5) ? r.of([".tsx", ""]) : r.of([".js", ".mjs", ".cjs", ".jsx", ".mts", ".json", "/index.ts", "/index.js", "/index.tsx"])}`;
  if (what === "a file goes")
    return { did: `${what}: ${module.path}`, files: { come: [], go: [[module.path, null]] } };
  if (what === "a file gets another name")
    return {
      did: `${what}: ${module.path} is ${other}`,
      files: { come: [], go: [[module.path, other]] },
    };
  // As the module itself, but for what one of its numbers or texts says.
  const text = textOf(module);
  const hits = [...text.matchAll(/\b\d\b(?!\.ts)|"s\d"/g)];
  const hit = hits.length ? r.of(hits) : null;
  const come: Files["come"] = [
    [
      other,
      hit
        ? `${text.slice(0, hit.index)}${hit[0].startsWith('"') ? '"s9"' : "9"}${text.slice(hit.index + hit[0].length)}`
        : `${text}log("came");\n`,
    ],
  ];
  if (other !== name && r.is(0.15))
    come.push(
      [`${name}/package.json`, `{"main":"./${r.of(["index.ts", "main.js"])}"}`],
      [`${name}/main.js`, 'log("main");\n']
    );
  return { did: `${what}: ${come.map(([path]) => path).join(" and ")}`, files: { come, go: [] } };
}

/** What a program says, and what it did: the same text for the same behaviour. */
const said: string[] = [];
let ticks = 0;
function show(value: unknown, depth = 0): string {
  if (typeof value === "function") return `function ${value.name}/${value.length}`;
  if (typeof value !== "object" || value === null)
    return typeof value === "string" ? JSON.stringify(value) : String(value);
  if (value instanceof Error) return `${value.name}: ${value.message}`;
  if (depth > 3) return "…";
  if (value instanceof Set) return `Set(${[...value].map((one) => show(one, depth + 1)).join()})`;
  if (value instanceof Map) return `Map(${[...value].map((one) => show(one, depth + 1)).join()})`;
  if (Array.isArray(value)) return `[${value.map((one) => show(one, depth + 1)).join()}]`;
  const parts = Object.keys(value).map((key) => {
    try {
      return `${key}:${show(Reflect.get(value, key), depth + 1)}`;
    } catch (error) {
      return `${key}!${show(error)}`;
    }
  });
  return `{${parts.join()}}`;
}
Object.assign(globalThis, {
  log: (value: unknown) => void said.push(show(value)),
  tick: () => {
    if (++ticks > 300) throw new Error("too long");
  },
  num: (value: unknown) =>
    typeof value === "number"
      ? value
      : typeof value === "string"
        ? value.includes("\n")
          ? 4
          : value.length
        : typeof value === "function"
          ? 7
          : value === undefined
            ? 1
            : 3,
  call: (value: unknown, given: unknown) =>
    typeof value === "function" && !/^[A-Z]/.test(value.name)
      ? Reflect.apply(value, { k: 1 }, [given])
      : value,
});

let places: Places = [];
hearTexts(() => {
  places = "all";
});
process.on("unhandledRejection", (error) => void said.push(`rejected: ${show(error)}`));

const scratch = mkdtempSync(join(tmpdir(), "made-"));
let turn = 0;
/** What Bun asked for, as the plug-in's first preload hears it: a module that fails while it loads is not in `require.cache`. */
const asked = new Set<string>();
Bun.plugin({
  name: "made",
  setup(build) {
    build.onLoad({ filter: /\/made-[^/]+\/\d+\/m\d\.ts(?:\?.*)?$/ }, ({ path }) => {
      const file = path.replace(/\?.*$/, "");
      asked.add(file);
      return { contents: readFileSync(file, "utf8"), loader: "ts" };
    });
  },
});
type Ran = { text: string; ran: Map<string, string[]>; places: Places };
/** A program that waits for itself never ends, and says so after this time. */
const NEVER_MS = 20_000;
/** The modules that are loaded, one after the other: in a third of the programs one or two others come before the first module, as preloads do. */
function entriesOf(seed: number, modules: Program): string[] {
  const r = new Chance(seed * 7 + 3);
  const before = r.is(0.35)
    ? [r.of(modules.slice(1)).path, ...(r.is(0.5) ? [r.of(modules.slice(1)).path] : [])]
    : [];
  return [...new Set([...before, "m0.ts"])];
}
/** Writes the program to a directory of its own, each module as `of` gives it, and lets files come and go there. */
function layOut(
  modules: Program,
  { come, go }: Files = { come: [], go: [] },
  of: (module: Module, i: number) => string = textOf
): string {
  const at = join(scratch, `${turn++}`);
  const write = (path: string, text: string) => {
    mkdirSync(dirname(join(at, path)), { recursive: true });
    writeFileSync(join(at, path), text);
  };
  for (const [i, module] of modules.entries()) write(module.path, of(module, i));
  for (const [path, to] of go) {
    if (to !== null) write(to, readFileSync(join(at, path), "utf8"));
    rmSync(join(at, path));
  }
  for (const [path, text] of come) write(path, text);
  return at;
}
/** Runs it, with marks or as it is. */
async function run(
  modules: Program,
  entries: string[],
  facts: Map<string, ModuleFacts> | null,
  files?: Files
): Promise<Ran> {
  const marks: Record<number, number>[] = modules.map(() => ({}));
  Reflect.set(globalThis, MARKS_GLOBAL, marks);
  const at = layOut(modules, files, (module, i) =>
    facts ? withMarks(textOf(module), facts.get(module.path)!, i) : textOf(module)
  );
  said.length = 0;
  ticks = 0;
  places = [];
  asked.clear();
  try {
    for (const entry of entries) {
      const waits = Promise.withResolvers<never>();
      const timer = setTimeout(() => waits.reject(new Error("never ends")), NEVER_MS);
      await Promise.race([import(join(at, entry)), waits.promise]).finally(() =>
        clearTimeout(timer)
      );
    }
  } catch (error) {
    said.push(
      `ends with ${error instanceof Error ? `${error.name}: ${error.message}` : show(error)}`
    );
  }
  // Its `async` functions can still run, and would write into what the next program says.
  for (let before = -1; before !== said.length + ticks; ) {
    before = said.length + ticks;
    await new Promise((done) => setTimeout(done, 0));
  }
  // The engine quotes the program in some of its messages, with the marks that are in that piece.
  const text = said
    .join("\n")
    .replaceAll(at, "")
    .replace(/(m\d\.ts:\d+):\d+/g, "$1")
    .replace(/ \((?:In|evaluating|near) '.*/g, "")
    .replace(/Error: .*(?= is not (?:a|an|iterable|defined)\b)/g, "Error: …");
  const ran = new Map<string, string[]>();
  for (const [i, { path }] of modules.entries()) {
    if (!asked.has(join(at, path))) continue;
    if (facts)
      ran.set(
        path,
        Object.keys(marks[i]!).map((id) => facts.get(path)!.functions[Number(id)]!.name)
      );
  }
  for (const path of Object.keys(require.cache))
    if (path.startsWith(`${at}/`)) delete require.cache[path];
  rmSync(at, { recursive: true, force: true });
  return { text, ran, places };
}

const factsOf = (modules: Program) =>
  new Map(modules.map((module) => [module.path, readModule(module.path, textOf(module))]));
/** What nobody can tell holds for no run. */
let unknowns = 0;
const keyOf = (
  entries: string[],
  facts: Map<string, ModuleFacts>,
  { ran, places }: { ran: Map<string, string[]>; places: Places }
) => {
  const { key, unknown } = new WhatCounts(
    facts,
    (_, name) =>
      ((path) => (name.startsWith("./") && facts.has(path) ? path : null))(name.slice(2)),
    () => "elsewhere"
  ).key(entries, ran, places);
  return unknown === null ? key : `${unknowns++}`;
};
/** The control that leaves out what other code mentions. */
const bare = (facts: Map<string, ModuleFacts>) =>
  new Map(
    [...facts].map(([path, one]) => [
      path,
      {
        ...one,
        functions: one.functions.map((part) => ({ ...part, mentions: [] })),
        statements: one.statements.map((part) => ({ ...part, mentions: [] })),
      },
    ])
  );

/** The key as the plug-in makes it from what stands in a directory. The control takes it that imports lead where they led before. */
function keyOfFiles(
  modules: Program,
  entries: string[],
  files: Files | undefined,
  { ran, places }: Ran
): { key: string; control: string } {
  const at = layOut(modules, files);
  const project = new Project(at, entries.slice(0, -1), new Sources(at, null));
  project.look(["m0.ts"]);
  const { answer, unknown } = project.key("m0.ts", {
    ran: [...ran].sort(([a], [b]) => (a < b ? -1 : 1)),
    places,
  });
  const facts = new Map(
    modules
      .filter(({ path }) => existsSync(join(at, path)))
      .map(({ path }) => [path, readModule(path, readFileSync(join(at, path), "utf8"))])
  );
  const control = new WhatCounts(
    facts,
    (_, name) => (/^\.\/m\d$/.test(name) ? `${name.slice(2)}.ts` : null),
    () => "elsewhere"
  ).key(entries, ran, places).key;
  rmSync(at, { recursive: true, force: true });
  return { key: unknown === null ? answer : `${unknowns++}`, control };
}

/** Programs whose imports can lead elsewhere though no module changed. Gives the number of wrong keeps. */
async function comeAndGo(
  first: number,
  count: number,
  each: number,
  isShown: boolean
): Promise<number> {
  hasEndings = false;
  const sum = {
    programs: 0,
    edits: 0,
    "another output": 0,
    kept: 0,
    "ran though nothing was another": 0,
    "wrong keeps": 0,
    "wrong keeps of the control": 0,
    "marks that changed the output": 0,
  };
  for (let seed = first; seed < first + count; seed++) {
    const base = program(new Chance(seed));
    const entries = entriesOf(seed, base);
    const before = await run(base, entries, factsOf(base));
    const plain = await run(base, entries, null);
    sum.programs++;
    if (plain.text !== before.text) {
      sum["marks that changed the output"]++;
      continue;
    }
    const was = keyOfFiles(base, entries, undefined, before);
    for (let n = 0; n < each; n++) {
      const { did, files } = editFiles(new Chance(seed * 1000 + n), base);
      // Bun does not begin where a preload is missing.
      if (files.go.some(([path]) => entries.slice(0, -1).includes(path))) continue;
      const after = await run(base, entries, null, files);
      const now = keyOfFiles(base, entries, files, before);
      const isSame = after.text === before.text;
      sum.edits++;
      if (!isSame) sum["another output"]++;
      if (now.key === was.key) sum.kept++;
      else if (isSame) sum["ran though nothing was another"]++;
      if (!isSame && now.control === was.control) sum["wrong keeps of the control"]++;
      if (!isSame && now.key === was.key && ++sum["wrong keeps"] <= 12)
        console.log(`WRONG KEEP: seed ${seed}, edit ${n}: ${did}`);
      if (isShown && n === each - 1) {
        for (const module of base) console.log(`--- ${module.path}\n${textOf(module)}`);
        for (const [path, text] of files.come) console.log(`--- ${path} comes\n${text}`);
        console.log(
          `=== ${did}; loads ${entries.join(", ")}; key ${now.key === was.key ? "stays" : "changes"}; ran ${JSON.stringify(Object.fromEntries(before.ran))}\n--- said before\n${before.text}\n--- said after\n${after.text}`
        );
      }
    }
  }
  console.log(JSON.stringify({ first, ...sum }));
  return sum["wrong keeps"];
}

const args = process.argv.slice(2);
if (args[0] === "files" || args[0] === "show-files") {
  const [seed, other] = [Number(args[1]), Number(args[2])];
  const wrong = await (args[0] === "files"
    ? comeAndGo(seed, other, Number(args[3] ?? 6), false)
    : comeAndGo(seed, 1, other + 1, true));
  rmSync(scratch, { recursive: true, force: true });
  process.exit(wrong ? 1 : 0);
}
const isShown = args[0] === "show";
const [first, count, each] = isShown
  ? [Number(args[1]), 1, Number(args[2]) + 1]
  : [Number(args[0] ?? 1), Number(args[1] ?? 100), Number(args[2] ?? 6)];
const sum = {
  programs: 0,
  edits: 0,
  "another output": 0,
  kept: 0,
  "ran though nothing was another": 0,
  "wrong keeps": 0,
  "wrong keeps of the control": 0,
  "marks that changed the output": 0,
  "wrong keeps where marks changed the output": 0,
  "refused by the parser": 0,
};
const wrongBy: Record<string, number> = {};
for (let seed = first; seed < first + count; seed++) {
  const base = program(new Chance(seed, seed % 8 === 7));
  const facts = factsOf(base);
  const entries = entriesOf(seed, base);
  const before = await run(base, entries, facts);
  sum.programs++;
  const plain = await run(base, entries, null);
  if (plain.text !== before.text) {
    if (isShown) console.log(`--- said without marks\n${plain.text}`);
    sum["marks that changed the output"]++;
    if (sum["marks that changed the output"] <= 3)
      console.log(`MARKS change what seed ${seed} says`);
  }
  const key = keyOf(entries, facts, before);
  const control = keyOf(entries, bare(facts), before);
  for (let n = 0; n < each; n++) {
    const next: Program = structuredClone(base);
    const did = edit(new Chance(seed * 1000 + n), next);
    if (!did) continue;
    const factsNow = factsOf(next);
    const after = await run(next, entries, null);
    const isSame = after.text === before.text;
    const isKept = keyOf(entries, factsNow, before) === key;
    sum.edits++;
    if ([...factsNow.values()].some(({ broken }) => broken)) sum["refused by the parser"]++;
    if (!isSame) sum["another output"]++;
    if (isKept) sum.kept++;
    if (isSame && !isKept) sum["ran though nothing was another"]++;
    if (!isSame && keyOf(entries, bare(factsNow), before) === control)
      sum["wrong keeps of the control"]++;
    // There the run with marks did something else than the plain one, so the functions that ran are not those of the plain run.
    if (!isSame && isKept && plain.text !== before.text)
      sum["wrong keeps where marks changed the output"]++;
    else if (!isSame && isKept) {
      sum["wrong keeps"]++;
      const kind = did.replace(/ in m\d.*/, "");
      wrongBy[kind] = (wrongBy[kind] ?? 0) + 1;
      if (sum["wrong keeps"] <= 12) console.log(`WRONG KEEP: seed ${seed}, edit ${n}: ${did}`);
    }
    if (isShown && n === each - 1) {
      for (const [i, module] of base.entries()) {
        const [was, is] = [textOf(module), textOf(next[i]!)];
        console.log(
          `--- ${module.path}${was === is ? "" : " before"}\n${was}${was === is ? "" : `--- ${module.path} after\n${is}`}`
        );
      }
      console.log(
        `=== ${did}; loads ${entries.join(", ")}; key ${isKept ? "stays" : "changes"}; ran ${JSON.stringify(Object.fromEntries(before.ran))}\n--- said before\n${before.text}\n--- said after\n${after.text}`
      );
    }
  }
}
rmSync(scratch, { recursive: true, force: true });
console.log(JSON.stringify({ first, ...sum, ...(sum["wrong keeps"] ? { wrongBy } : {}) }));
process.exit(sum["wrong keeps"] ? 1 : 0);
