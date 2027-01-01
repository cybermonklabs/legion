// Hears where code takes a piece of the program's own text: a function as text, or a stack, which says on which line each function stands.
// What it gets then depends on every byte of the project's modules, comments and functions that never ran among them.
//
// Hears too where code asks for the names in a directory. Bun lists directories itself when it looks for a module, and a recorder can't tell
// the one from the other.
import { resolve } from "node:path";
import Module from "node:module";
import { ASKS_GLOBAL, MARKS_GLOBAL, PLACES_GLOBAL, type Places } from "./told";

// As Bun prints them: a statement at the start of a body, or `(mark, expression)` as the body of an arrow function.
const ONE = `${MARKS_GLOBAL}\\[\\d+\\]\\[\\d+\\] ?= ?1`;
const ALONE = new RegExp(`\\{\\s*${ONE};\\s*\\}`, "g");
const FIRST = new RegExp(`\\s*${ONE};`, "g");
const BEFORE = new RegExp(`\\(${ONE}, ?`);
const ASKED = new RegExp(`${PLACES_GLOBAL}\\(|${ASKS_GLOBAL}\\(\\[\\d+\\], ?`);
/** What can hold a bracket that closes nothing, and the brackets and commas. Bun prints a division with a space behind it. */
const TOKEN = /"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|`(?:\\.|[^`\\])*`|\/(?![ =])(?:\\.|\[(?:\\.|[^\]\\])*\]|[^/\\\n])+\/|[()[\]{},]/g;

/** What stands in front of the bracket that closes more than `text` opens, the text behind it, and what of the first is in no bracket. */
function upToTheEnd(text: string): [inner: string, rest: string, outer: string] {
  let open = 0;
  let outer = "";
  let last = 0;
  for (const { 0: token, index } of text.matchAll(TOKEN)) {
    if (open === 0) outer += text.slice(last, index);
    last = index + token.length;
    if (/^[([{]$/.test(token)) open++;
    else if (/^[)\]}]$/.test(token) && --open < 0) return [text.slice(0, index), text.slice(last), outer];
    if (open === 0 && token === ",") outer += token;
  }
  return [text, "", outer];
}

/** Bun puts brackets round a sequence as the body of an arrow function, and round an object at its start, which would be a block. */
function bodyOf(inner: string, outer: string): string {
  if (outer.includes(",")) return `(${inner})`;
  if (!inner.startsWith("{")) return inner;
  const object = `{${upToTheEnd(inner.slice(1))[0]}}`;
  return `(${object})${inner.slice(object.length)}`;
}

/** The text of a function as it is without marks. */
function withoutMarks(marked: string): string {
  let text = marked.replace(ALONE, "{}").replace(FIRST, "");
  for (let found = ASKED.exec(text) ?? BEFORE.exec(text); found; found = ASKED.exec(text) ?? BEFORE.exec(text)) {
    const [inner, rest, outer] = upToTheEnd(text.slice(found.index + found[0].length));
    // Before `.stack`, what has an operator outside of its own brackets needs brackets.
    const plain = found[0].startsWith(ASKS_GLOBAL) ? inner : found[0].startsWith(PLACES_GLOBAL) ? (outer.replace(/^new /, "").includes(" ") ? `(${inner})` : inner) : bodyOf(inner, outer);
    text = text.slice(0, found.index) + plain + rest;
  }
  return text;
}

/** What `new Map([[a, b]])` and its like use, which the analysis takes for the engine's own. */
const collections = (): unknown[] => [
  ...[Map, Set, WeakMap, WeakSet, Map.prototype.set, Set.prototype.add],
  ...[Array.prototype[Symbol.iterator], Object.getPrototypeOf([][Symbol.iterator]()).next],
];
// The first preload loads this file before any code of the project runs.
const given = collections();
/** Whether no code of the project changed them for good. */
export const isAsGiven = (): boolean => collections().every((one, i) => one === given[i]);

/** What says how a stack is written, before any code of the project runs. */
const writeStack: unknown = Reflect.get(Error, "prepareStackTrace");
/** The files that stand in the text of a stack; `all` where a line of it has another form than Bun gives it. */
function onStack(stack: string): Places {
  const found: string[] = [];
  for (const [, frame = ""] of stack.matchAll(/^ +at (.*)$/gm)) {
    const path = /^(?:async )?(?:.*? \()?(?:file:\/\/)?(\/.*?)(?::\d+)*\)?$/.exec(frame)?.[1];
    if (path) found.push(path);
    else if (frame.includes("/")) return "all";
  }
  return Reflect.get(Error, "prepareStackTrace") === writeStack ? found : "all";
}

/** Calls `heard` each time with the files whose text it is. Code gets the text of a function without the marks in it. */
export function hearTexts(heard: (places: Places) => void): void {
  Object.defineProperty(globalThis, PLACES_GLOBAL, {
    configurable: true,
    value: (of: unknown) => {
      if (typeof of === "object" && of !== null && "stack" in of && typeof of.stack === "string") heard(onStack(of.stack));
      return of;
    },
  });
  const own = Function.prototype.toString;
  // A method, as the engine's own one: it has no `prototype` and cannot be called with `new`.
  const { toString } = {
    toString(this: unknown): string {
      const text: string = Reflect.apply(own, this, []);
      if (![MARKS_GLOBAL, PLACES_GLOBAL, ASKS_GLOBAL].some((name) => text.includes(name))) return text;
      heard("all");
      return withoutMarks(text);
    },
  };
  Object.defineProperty(Function.prototype, "toString", { value: toString, writable: true, configurable: true });
}

/** Calls `heard` with each name by which code asks where a module is, and the file from which it asks; a directory ends with `/`. `import(name)` and
 *  `import.meta.resolve(name)` have a mark that says the module, whose path `pathOf` gives. Of packages only those names count that lead out of them. */
export function hearAsks(pathOf: (module: number) => string, heard: (from: string, name: string) => void): void {
  Object.defineProperty(globalThis, ASKS_GLOBAL, {
    configurable: true,
    value: ([module = 0]: number[], name: unknown) => {
      if (typeof name === "string" || name instanceof URL) heard(pathOf(module), String(name));
      return name;
    },
  });
  const wrap = (of: object, name: string, tell: (args: unknown[]) => void) => {
    const own: unknown = Reflect.get(of, name);
    if (typeof own !== "function") return;
    const apply = (to: Function, self: unknown, args: unknown[]) => {
      tell(args);
      return Reflect.apply(to, self, args);
    };
    Reflect.set(of, name, new Proxy(own, { apply }));
  };
  // `require`, `require.resolve`, `import.meta.require` and what `createRequire` gives come by here.
  wrap(Module, "_resolveFilename", ([name, parent]) => {
    const from: unknown = Object(parent).filename ?? Object(parent).id;
    if (typeof name !== "string" || typeof from !== "string") return;
    if (!from.includes("/node_modules/") || name.startsWith("/")) heard(from, name);
  });
  for (const name of ["resolve", "resolveSync"]) {
    wrap(Bun, name, ([asked, from]) => {
      if (typeof asked === "string" && typeof from === "string") heard(`${from}/`, asked);
    });
  }
}

/** The functions as they were before the first test file of this process. */
const OWN = Symbol.for("incremental-bun-own");
type Call = (args: unknown[]) => unknown;
const textOf = (value: unknown): string | null => (typeof value === "string" ? value : value instanceof URL ? Bun.fileURLToPath(value) : value instanceof Uint8Array ? new TextDecoder().decode(value) : null);
const option = (args: unknown[], name: string): unknown => args.map((arg) => (typeof arg === "object" && arg !== null ? Reflect.get(arg, name) : undefined)).find((value) => value !== undefined);

/** Calls `heard` with each directory in which code asks for names, there or below it; with null where nobody can tell which these are. */
export function hearListings(heard: (dir: string | null) => void): void {
  const first: Call = ([path]) => {
    const dir = textOf(path);
    heard(dir === null ? null : resolve(dir));
  };
  const from = (cwd: unknown) => {
    const dir = cwd === undefined ? process.cwd() : textOf(cwd);
    heard(dir === null ? null : resolve(dir));
  };
  /** A pattern can lead out of the directory from which it goes. */
  const pattern: Call = ([of]) => {
    if (![of].flat().every((one) => typeof one === "string" && !/^\/|\.\.|[{,]\//.test(one))) heard(null);
  };
  const glob: Call = (args) => {
    pattern(args);
    from(option(args.slice(1), "cwd"));
  };
  const below: Call = (args) => {
    if (option(args.slice(1), "recursive")) heard(null);
  };
  const any: Call = () => heard(null);
  const hear = (of: object, name: string, call: Call) => {
    const all: Map<string, Function> = Reflect.get(of, OWN) ?? new Map<string, Function>();
    if (!Reflect.has(of, OWN)) Object.defineProperty(of, OWN, { value: all });
    const own = all.get(name) ?? Reflect.get(of, name);
    if (typeof own !== "function") return;
    all.set(name, own);
    const apply = (to: Function, self: unknown, args: unknown[]) => {
      call(args);
      return Reflect.apply(to, self, args);
    };
    const construct = (to: Function, args: unknown[], as: Function): object => {
      call(args);
      return Reflect.construct(to, args, as);
    };
    Reflect.set(of, name, new Proxy(own, { apply, construct }));
  };
  const fs = process.getBuiltinModule("node:fs");
  for (const of of [fs, fs.promises]) {
    for (const name of ["readdir", "readdirSync", "opendir", "opendirSync"]) hear(of, name, first);
    for (const name of ["glob", "globSync"]) hear(of, name, glob);
    for (const name of ["cp", "cpSync", "rm", "rmSync", "rmdir", "rmdirSync", "watch"]) hear(of, name, below);
  }
  for (const name of ["scan", "scanSync"]) hear(Bun.Glob.prototype, name, ([given]) => from(typeof given === "string" ? given : option([given], "cwd")));
  hear(Bun, "Glob", pattern);
  for (const name of ["build", "FileSystemRouter", "$"]) hear(Bun, name, any);
  hear(globalThis, "Worker", any);
}
