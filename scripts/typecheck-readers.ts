import {
  existsSync,
  readdirSync,
  readFileSync,
  realpathSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { availableParallelism } from "node:os";
import { basename, dirname, join, normalize, relative, resolve } from "node:path";

export const LIST = ".github/typecheck-readers.json";

export type Run = { cwd: string; args: string[] };
export type TypeCheck = { label: string; runs: Run[] };
export type Lister<T> = (root: string, run: Run) => Promise<T>;

type Call = { words: string[]; cwd: string };
type Token = {
  kind: "name" | "string" | "number" | "op" | "end";
  value: string;
  at: number;
  col: number;
  first: boolean;
};
type Dict = { dict: Map<string, Value> };
type Unread = { unread: string[]; head?: string[] };
type Value = string | null | Value[] | Dict | Unread;
type MacroCall = { source: string; read: (name: string) => Value | undefined; all: Value[] };
type Arg = {
  kind: "positional" | "keyword" | "args" | "kwargs";
  name?: string;
  at?: number;
  start: number;
  end: number;
};

const SKIPPED = new Set(["node_modules", ".git", ".jj", ".codegraph", ".worktrees"]);
const BUN_COMMANDS = new Set([
  "x",
  "test",
  "install",
  "add",
  "remove",
  "update",
  "build",
  "exec",
  "pm",
]);
const BOUNDS = new Set(["&&", "||", ";", "|"]);
const SAFE_FLAGS = new Set(["--bun", "--silent"]);
const FILTER_FLAGS = new Set(["--filter", "-F"]);
const UNREAD_FLAGS = ["--cwd", "--filter", "-F", "--workspaces"];
const NAME_CHARACTER = /[A-Za-z0-9_:.-]/;
const SCRIPT_FILE = /\.(?:ts|tsx|mts|cts|js|jsx|mjs|cjs)$/;
const DIRECTORY = /^(?![-/~])[A-Za-z0-9_./-]+$/;
const MACRO = "bun_script_test";
const GROUP = /^[({]|\$\(|`/;
const MUTATORS = new Set([
  "append",
  "clear",
  "extend",
  "insert",
  "pop",
  "popitem",
  "remove",
  "setdefault",
  "update",
]);
const PARAMETERS = [
  "name",
  "data",
  "script",
  "bun_args",
  "command",
  "install",
  "directory",
  "before",
  "env",
  "tags",
  "deadline",
  "overlay",
  "tools",
  "images",
  "git_index",
];
const OPEN = new Set(["(", "[", "{"]);
const CLOSE = new Set([")", "]", "}"]);
const COMPARISONS = new Set(["==", "!=", "<=", ">="]);
const OPERATORS = [
  "**=",
  "//=",
  ">>=",
  "<<=",
  "**",
  "//",
  "==",
  "!=",
  "<=",
  ">=",
  "+=",
  "-=",
  "*=",
  "/=",
  "%=",
  "|=",
  "&=",
  "^=",
  "->",
  "<<",
  ">>",
];
const HEX_DIGITS: Record<string, number> = { x: 2, u: 4, U: 8 };
const ESCAPES: Record<string, string> = {
  n: "\n",
  t: "\t",
  r: "\r",
  a: "\x07",
  b: "\b",
  f: "\f",
  v: "\v",
  "\\": "\\",
  "'": "'",
  '"': '"',
  "\n": "",
};

function files(root: string, wanted: (name: string) => boolean, dir = ""): string[] {
  const found: string[] = [];
  for (const entry of readdirSync(join(root, dir), { withFileTypes: true })) {
    if (SKIPPED.has(entry.name) || entry.name.startsWith("bazel-")) continue;
    const path = dir ? `${dir}/${entry.name}` : entry.name;
    if (entry.isDirectory()) found.push(...files(root, wanted, path));
    else if (wanted(entry.name)) found.push(path);
  }
  return found;
}

function sources(root: string): string[] {
  return files(root, (name) => name === "BUILD.bazel" || name === "BUILD" || name.endsWith(".bzl"));
}

function quoted(text: string, at: number, raw: boolean): [string, number] {
  const quote = text[at];
  const close = text.startsWith(quote.repeat(3), at) ? quote.repeat(3) : quote;
  let value = "";
  for (let i = at + close.length; i < text.length; ) {
    if (text.startsWith(close, i)) return [value, i + close.length];
    const c = text[i];
    if (c === "\n" && close.length === 1) break;
    if (c !== "\\" || i + 1 >= text.length) {
      value += c;
      i++;
      continue;
    }
    const next = text[i + 1];
    const hex = HEX_DIGITS[next] ?? 0;
    const octal = /^[0-7]{1,3}/.exec(text.slice(i + 1, i + 4))?.[0];
    if (raw) {
      value += c + next;
      i += 2;
    } else if (hex && new RegExp(`^[0-9a-fA-F]{${hex}}`).test(text.slice(i + 2))) {
      value += String.fromCodePoint(Number.parseInt(text.slice(i + 2, i + 2 + hex), 16));
      i += 2 + hex;
    } else if (octal) {
      value += String.fromCharCode(Number.parseInt(octal, 8));
      i += 1 + octal.length;
    } else {
      value += ESCAPES[next] ?? c + next;
      i += 2;
    }
  }
  throw new Error(`a string at offset ${at} does not end`);
}

export function tokens(text: string): Token[] {
  const found: Token[] = [];
  let depth = 0;
  let line = 0;
  let first = true;
  const push = (kind: Token["kind"], value: string, at: number) => {
    found.push({ kind, value, at, col: at - line, first });
    first = false;
  };
  for (let i = 0; i < text.length; ) {
    const c = text[i];
    if (c === "\n") {
      if (depth === 0 && !first) push("end", "", i);
      if (depth === 0) first = true;
      line = ++i;
      continue;
    }
    if (" \t\r\f".includes(c)) {
      i++;
      continue;
    }
    if (c === "#") {
      const end = text.indexOf("\n", i);
      i = end < 0 ? text.length : end;
      continue;
    }
    if (c === "\\" && text[i + 1] === "\n") {
      i += 2;
      line = i;
      continue;
    }
    const name = /[A-Za-z_][A-Za-z0-9_]*/y;
    name.lastIndex = i;
    const word = name.exec(text)?.[0];
    const after = word === undefined ? c : text[i + word.length];
    if (word !== undefined && /^(?:[rRbB]|[rR][bB]|[bB][rR])$/.test(word) && /["']/.test(after)) {
      const [value, end] = quoted(text, i + word.length, /[rR]/.test(word));
      push("string", value, i);
      i = end;
    } else if (word !== undefined) {
      push("name", word, i);
      i += word.length;
    } else if (c === '"' || c === "'") {
      const [value, end] = quoted(text, i, false);
      push("string", value, i);
      i = end;
    } else if (/[0-9]/.test(c)) {
      const number = /[0-9][0-9A-Za-z_.]*/y;
      number.lastIndex = i;
      const digits = number.exec(text)?.[0] ?? c;
      push("number", digits, i);
      i += digits.length;
    } else {
      const op = OPERATORS.find((operator) => text.startsWith(operator, i)) ?? c;
      if (OPEN.has(op)) depth++;
      else if (CLOSE.has(op)) depth = Math.max(0, depth - 1);
      push("op", op, i);
      i += op.length;
    }
  }
  if (!first) push("end", "", text.length);
  return found;
}

function unread(visible: string[], head?: string[]): Unread {
  return head === undefined ? { unread: visible } : { unread: visible, head };
}

function isUnread(value: Value | undefined): value is Unread {
  return typeof value === "object" && value !== null && "unread" in value;
}

function isDict(value: Value | undefined): value is Dict {
  return typeof value === "object" && value !== null && "dict" in value;
}

function strings(value: Value | undefined): string[] {
  if (value === undefined || value === null) return [];
  if (typeof value === "string") return [value];
  if (Array.isArray(value)) return value.flatMap(strings);
  if (isUnread(value)) return value.unread;
  return [...value.dict].flatMap(([key, item]) => [key, ...strings(item)]);
}

function stringList(value: Value | undefined): string[] | undefined {
  return Array.isArray(value) && value.every((item) => typeof item === "string")
    ? (value as string[])
    : undefined;
}

function headOf(values: Value[]): string[] | undefined {
  const head: string[] = [];
  for (const [i, value] of values.entries()) {
    const list = stringList(value);
    if (list) head.push(...list);
    else if (isUnread(value) && value.head) return [...head, ...value.head];
    else return i === 0 ? undefined : head;
  }
  return head;
}

class Starlark {
  readonly tokens: Token[];
  readonly macros = new Set([MACRO]);
  private readonly used = new Set<number>();
  private readonly bindings = new Map<string, Array<[number, number] | null>>();
  private readonly loaded = new Set<number>();
  private readonly values = new Map<string, Value>();
  private readonly resolving = new Set<string>();
  private readonly aliases = new Map<string, Set<string>>();

  constructor(
    private readonly text: string,
    private readonly resolves: boolean
  ) {
    this.tokens = tokens(text);
    let start = 0;
    for (let i = 0; i <= this.tokens.length; i++) {
      if (i < this.tokens.length && this.tokens[i].kind !== "end") continue;
      this.statement(start, i);
      start = i + 1;
    }
    const mutated: string[] = [];
    for (const [i, token] of this.tokens.entries()) {
      if (token.kind === "name" && token.value === "for") {
        for (let j = i + 1; j < this.tokens.length && !this.is(j, "name", "in"); j++)
          if (this.tokens[j].kind === "name") this.bind(this.tokens[j].value, null);
      } else if (
        this.is(i, "op", ".") &&
        this.is(i + 1, "name") &&
        MUTATORS.has(this.tokens[i + 1].value) &&
        this.is(i + 2, "op", "(")
      ) {
        const receiver = this.receiver(i - 1);
        if (receiver !== undefined) mutated.push(receiver);
      }
    }
    for (const seen = new Set<string>(); mutated.length > 0; ) {
      const name = mutated.pop() as string;
      if (seen.has(name)) continue;
      seen.add(name);
      this.bind(name, null);
      mutated.push(...(this.aliases.get(name) ?? []));
    }
  }

  private receiver(at: number): string | undefined {
    let i = at;
    while (this.is(i, "op", "]")) {
      for (let depth = 0; i >= 0; i--) {
        const token = this.tokens[i];
        if (token.kind !== "op") continue;
        if (CLOSE.has(token.value)) depth++;
        else if (OPEN.has(token.value) && --depth === 0) break;
      }
      i--;
    }
    return this.is(i, "name") ? this.tokens[i].value : undefined;
  }

  private alias(one: string, other: string): void {
    for (const [from, to] of [
      [one, other],
      [other, one],
    ])
      this.aliases.set(from, new Set([...(this.aliases.get(from) ?? []), to]));
  }

  private is(i: number, kind: Token["kind"], value?: string): boolean {
    const token = this.tokens[i];
    return token?.kind === kind && (value === undefined || token.value === value);
  }

  private bind(name: string, span: [number, number] | null): void {
    this.bindings.set(name, [...(this.bindings.get(name) ?? []), span]);
  }

  private statement(start: number, end: number): void {
    if (this.is(start, "name", "load") && this.is(start + 1, "op", "(")) {
      for (const arg of this.args(start + 1).list.slice(1)) {
        const symbol = this.tokens[arg.start];
        if (arg.end !== arg.start + 1 || symbol.kind !== "string") continue;
        if (arg.at !== undefined) this.loaded.add(arg.at);
        this.bind(arg.name ?? symbol.value, null);
        if (symbol.value === MACRO) this.macros.add(arg.name ?? symbol.value);
      }
      return;
    }
    let depth = 0;
    for (let i = start; i < end; i++) {
      const token = this.tokens[i];
      if (token.kind !== "op") continue;
      if (OPEN.has(token.value)) depth++;
      else if (CLOSE.has(token.value)) depth--;
      else if (depth === 0 && token.value.endsWith("=") && !COMPARISONS.has(token.value)) {
        const plain =
          token.value === "=" &&
          i === start + 1 &&
          this.is(start, "name") &&
          this.tokens[start].col === 0;
        for (let j = start; j < i; j++)
          if (this.tokens[j].kind === "name")
            this.bind(this.tokens[j].value, plain ? [i + 1, end] : null);
        if (plain && end === i + 2 && this.is(i + 1, "name"))
          this.alias(this.tokens[start].value, this.tokens[i + 1].value);
        return;
      }
    }
  }

  private end(i: number, colon = false): number {
    let depth = 0;
    for (; i < this.tokens.length; i++) {
      const token = this.tokens[i];
      if (token.kind === "end") return i;
      if (token.kind !== "op") continue;
      if (OPEN.has(token.value)) depth++;
      else if (CLOSE.has(token.value)) {
        if (depth === 0) return i;
        depth--;
      } else if (depth === 0 && (token.value === "," || (colon && token.value === ":"))) return i;
    }
    return i;
  }

  private closing(open: number): number {
    let depth = 0;
    for (let i = open; i < this.tokens.length; i++) {
      const token = this.tokens[i];
      if (token.kind !== "op") continue;
      if (OPEN.has(token.value)) depth++;
      else if (CLOSE.has(token.value) && --depth === 0) return i;
    }
    return -1;
  }

  private args(open: number): { list: Arg[]; close: number } {
    const list: Arg[] = [];
    let i = open + 1;
    while (i < this.tokens.length && !this.is(i, "op", ")")) {
      let arg: Arg;
      if (this.is(i, "op", "**") || this.is(i, "op", "*")) {
        const kind = this.tokens[i].value === "**" ? "kwargs" : "args";
        arg = { kind, start: i + 1, end: this.end(i + 1) };
      } else if (this.is(i, "name") && this.is(i + 1, "op", "=")) {
        const name = this.tokens[i].value;
        arg = { kind: "keyword", name, at: i, start: i + 2, end: this.end(i + 2) };
      } else arg = { kind: "positional", start: i, end: this.end(i) };
      if (arg.end === arg.start)
        throw new Error(`cannot read a call's arguments at line ${this.line(i)}`);
      list.push(arg);
      i = this.is(arg.end, "op", ",") ? arg.end + 1 : arg.end;
      if (i === arg.end && !this.is(i, "op", ")"))
        throw new Error(`cannot read a call's arguments at line ${this.line(i)}`);
    }
    return { list, close: i };
  }

  private line(i: number): number {
    const at = this.tokens[Math.min(i, this.tokens.length - 1)]?.at ?? 0;
    return this.text.slice(0, at).split("\n").length;
  }

  private evaluate(start: number, end: number): Value {
    const parts: Array<[number, number]> = [];
    let depth = 0;
    let from = start;
    for (let i = start; i < end; i++) {
      const token = this.tokens[i];
      if (token.kind !== "op") continue;
      if (OPEN.has(token.value)) depth++;
      else if (CLOSE.has(token.value)) depth--;
      else if (depth === 0 && token.value === "+") {
        parts.push([from, i]);
        from = i + 1;
      }
    }
    parts.push([from, end]);
    const values = parts.map(([part, stop]) => this.term(part, stop));
    let total: Value = values[0];
    for (const value of values.slice(1)) {
      if (typeof total === "string" && typeof value === "string") total += value;
      else if (Array.isArray(total) && Array.isArray(value)) total = [...total, ...value];
      else return unread(values.flatMap(strings), headOf(values));
    }
    return isUnread(total) ? unread(values.flatMap(strings), headOf(values)) : total;
  }

  private term(start: number, end: number): Value {
    const token = this.tokens[start];
    if (end - start === 1 && token.kind === "string") {
      this.used.add(start);
      return token.value;
    }
    if (end - start === 1 && token.kind === "name")
      return token.value === "None" ? null : this.resolve(token.value);
    if (end > start && token.kind === "op" && this.closing(start) === end - 1) {
      if (token.value === "[") return this.items(start, end - 1);
      if (token.value === "{") return this.dict(start, end - 1);
      if (token.value === "(" && this.end(start + 1) === end - 1)
        return this.evaluate(start + 1, end - 1);
    }
    return unread(this.visible(start, end));
  }

  private items(open: number, close: number): Value {
    const found: Value[] = [];
    for (let i = open + 1; i < close; ) {
      const end = this.end(i);
      if (end === i) return unread(this.visible(open, close + 1));
      found.push(this.evaluate(i, end));
      i = this.is(end, "op", ",") ? end + 1 : end;
    }
    const head = found.slice(
      0,
      found.findIndex((item) => typeof item !== "string")
    );
    return found.some(isUnread) ? unread(found.flatMap(strings), head as string[]) : found;
  }

  private dict(open: number, close: number): Value {
    const entries = new Map<string, Value>();
    for (let i = open + 1; i < close; ) {
      const colon = this.end(i, true);
      if (!this.is(colon, "op", ":")) return unread(this.visible(open, close + 1));
      const end = this.end(colon + 1);
      const key = this.evaluate(i, colon);
      const value = this.evaluate(colon + 1, end);
      if (typeof key !== "string" || isUnread(value)) return unread(this.visible(open, close + 1));
      entries.set(key, value);
      i = this.is(end, "op", ",") ? end + 1 : end;
    }
    return { dict: entries };
  }

  private visible(start: number, end: number): string[] {
    const found: string[] = [];
    for (let i = start; i < end; i++) {
      const token = this.tokens[i];
      if (token.kind === "string") {
        this.used.add(i);
        found.push(token.value);
      } else if (token.kind === "name" && !this.is(i - 1, "op", ".") && !this.is(i + 1, "op", "="))
        found.push(...strings(this.resolve(token.value)));
    }
    return found;
  }

  private resolve(name: string): Value {
    const spans = this.bindings.get(name);
    const span = spans?.length === 1 ? spans[0] : null;
    if (!this.resolves || span === null || this.resolving.has(name)) return unread([]);
    const known = this.values.get(name);
    if (known !== undefined) return known;
    this.resolving.add(name);
    const value = this.evaluate(...span);
    this.resolving.delete(name);
    this.values.set(name, value);
    return value;
  }

  calls(): MacroCall[] {
    const found: MacroCall[] = [];
    for (const [i, token] of this.tokens.entries()) {
      if (token.kind !== "name" || !this.macros.has(token.value) || this.loaded.has(i)) continue;
      if (this.is(i - 1, "name", "def")) continue;
      if (!this.is(i + 1, "op", "("))
        throw new Error(`uses ${token.value} other than by calling it, at line ${this.line(i)}`);
      const { list, close } = this.args(i + 1);
      const values = new Map<string, Value>();
      const all: Value[] = [];
      const rest: string[] = [];
      let open = false;
      let position = 0;
      const place = (value: Value) => {
        const parameter = PARAMETERS[position++];
        if (parameter !== undefined) values.set(parameter, value);
      };
      for (const arg of list) {
        const value = this.evaluate(arg.start, arg.end);
        all.push(value);
        if (arg.kind === "keyword") values.set(arg.name as string, value);
        else if (arg.kind === "positional") place(value);
        else if (arg.kind === "kwargs" && isDict(value))
          for (const [key, item] of value.dict) values.set(key, item);
        else if (arg.kind === "args" && Array.isArray(value)) value.forEach(place);
        else {
          open = true;
          rest.push(...strings(value));
        }
      }
      const end = this.tokens[close]?.at ?? this.text.length;
      found.push({
        source: this.text.slice(token.at, end + 1),
        read: (name: string) =>
          values.has(name) ? values.get(name) : open ? unread(rest) : undefined,
        all,
      });
    }
    return found;
  }

  private docstring(i: number): boolean {
    return this.tokens[i].first && this.is(i + 1, "end");
  }

  mentionsTsgo(unusedOnly: boolean): boolean {
    return this.tokens.some(
      (token, i) =>
        token.kind === "string" &&
        token.value.includes("tsgo") &&
        !this.docstring(i) &&
        !(unusedOnly && this.used.has(i))
    );
  }
}

function manifestScripts(root: string, dir: string): Record<string, string> {
  const manifest = join(root, dir, "package.json");
  return existsSync(manifest) ? (JSON.parse(readFileSync(manifest, "utf8")).scripts ?? {}) : {};
}

function manifestDir(root: string, cwd: string): string | undefined {
  for (let dir = cwd; ; dir = dir.includes("/") ? dir.slice(0, dir.lastIndexOf("/")) : "") {
    if (existsSync(join(root, dir, "package.json"))) return dir;
    if (dir === "") return undefined;
  }
}

function scriptsOf(root: string, cwd: string): Record<string, string> {
  const dir = manifestDir(root, cwd);
  return dir === undefined ? {} : manifestScripts(root, dir);
}

const everyTsgoScriptOf = new Map<string, Set<string>>();

function everyTsgoScript(root: string): Set<string> {
  let found = everyTsgoScriptOf.get(root);
  if (found === undefined) {
    found = new Set(
      files(root, (name) => name === "package.json").flatMap((manifest) => [
        ...tsgoScripts(manifestScripts(root, dirname(manifest) === "." ? "" : dirname(manifest))),
      ])
    );
    everyTsgoScriptOf.set(root, found);
  }
  return found;
}

function workspaces(root: string): string[] | undefined {
  const manifest = join(root, "package.json");
  if (!existsSync(manifest)) return undefined;
  const listed = JSON.parse(readFileSync(manifest, "utf8")).workspaces;
  const entries: unknown = Array.isArray(listed) ? listed : listed?.packages;
  return Array.isArray(entries) &&
    entries.every((entry) => typeof entry === "string" && !/[*?{}[\]!]/.test(entry))
    ? entries.map((entry: string) => normalize(entry).replace(/\/$/, ""))
    : undefined;
}

function filtered(root: string, cwd: string, pattern: string | undefined): string[] | undefined {
  const dirs = pattern === undefined ? undefined : workspaces(root);
  if (pattern === undefined || dirs === undefined) return undefined;
  const found = /^\.\.?\//.test(pattern)
    ? dirs.filter((dir) => dir === normalize(join(cwd, pattern)).replace(/\/$/, ""))
    : dirs.filter((dir) => {
        const manifest = join(root, dir, "package.json");
        return existsSync(manifest) && JSON.parse(readFileSync(manifest, "utf8")).name === pattern;
      });
  return found.length > 0 ? found : undefined;
}

function directoryAt(root: string, cwd: string, target: string): string | undefined {
  if (!DIRECTORY.test(target)) return undefined;
  const path = normalize(join(cwd, target)).replace(/\/$/, "");
  if (path === ".." || path.startsWith("../")) return undefined;
  const full = join(root, path);
  return existsSync(full) && statSync(full).isDirectory() ? (path === "." ? "" : path) : undefined;
}

export function shellWords(line: string): string[] {
  const words: string[] = [];
  let word: string | undefined;
  let quote = "";
  const end = () => {
    if (word !== undefined) words.push(word);
    word = undefined;
  };
  for (let i = 0; i < line.length; i++) {
    const c = line[i];
    if (quote) {
      if (c === quote) quote = "";
      else if (c === "\\" && quote === '"' && i + 1 < line.length) word += line[++i];
      else word += c;
    } else if (c === '"' || c === "'") {
      quote = c;
      word ??= "";
    } else if (c === "\\" && line[i + 1] === "\n") i++;
    else if (c === "\\" && i + 1 < line.length) word = (word ?? "") + line[++i];
    else if (c === "|" && line[i + 1] !== "|" && line[i - 1] !== "|") {
      end();
      words.push("|");
    } else if (
      ";|\n".includes(c) ||
      (c === "&" && !"<>".includes(line[i - 1]) && line[i + 1] !== ">")
    ) {
      end();
      words.push(";");
    } else if (/\s/.test(c)) end();
    else word = (word ?? "") + c;
  }
  end();
  return words;
}

function split(words: string[]): string[][] {
  const found: string[][] = [];
  let current: string[] = [];
  for (const word of [...words, ";"]) {
    if (!BOUNDS.has(word)) {
      current.push(word);
      continue;
    }
    if (current.length > 0) found.push(current);
    current = [];
  }
  return found;
}

function mentions(word: string, name: string): boolean {
  for (let at = word.indexOf(name); at >= 0; at = word.indexOf(name, at + 1)) {
    const before = word[at - 1] ?? "";
    const after = word[at + name.length] ?? "";
    if (!NAME_CHARACTER.test(before) && !NAME_CHARACTER.test(after)) return true;
  }
  return false;
}

function touches(call: string[], scripts: Set<string>): boolean {
  const subcommand =
    call[0] === "bun" ? call.findIndex((word, i) => i > 0 && !word.startsWith("-")) : -1;
  return call.some(
    (word, i) =>
      word.includes("tsgo") ||
      (!(i === subcommand && BUN_COMMANDS.has(word)) &&
        [...scripts].some((name) => mentions(word, name)))
  );
}

function scriptCall(
  root: string,
  call: string[],
  cwd: string
): { at: number; dirs: string[]; filtered: boolean } | undefined {
  if (call[0] !== "bun") return undefined;
  let at = 1;
  let dirs = [manifestDir(root, cwd) ?? cwd];
  let filters = 0;
  let separate = false;
  const flags = (): boolean => {
    for (;;) {
      const word = call[at] ?? "";
      if (SAFE_FLAGS.has(word)) at++;
      else if (FILTER_FLAGS.has(word) || word.startsWith("--filter=")) {
        const found = filtered(
          root,
          cwd,
          word.startsWith("--filter=") ? word.slice("--filter=".length) : call[at + 1]
        );
        if (found === undefined || ++filters > 1) return false;
        dirs = found;
        separate ||= !word.startsWith("--filter=");
        at += word.startsWith("--filter=") ? 1 : 2;
      } else return true;
    }
  };
  if (!flags()) return undefined;
  const run = call[at] === "run" && !separate;
  if (run) at++;
  if (run && !flags()) return undefined;
  const name = call[at];
  if (name === undefined || (BUN_COMMANDS.has(name) && !run)) return undefined;
  return dirs.every((dir) => Object.hasOwn(scriptsOf(root, dir), name))
    ? { at, dirs, filtered: filters > 0 }
    : undefined;
}

function commands(root: string, words: string[], cwd: string, seen = new Set<string>()): Call[] {
  const found: Call[] = [];
  let here = cwd;
  let current: string[] = [];
  let bound = ";";
  let grouped = false;
  for (const word of [...words, ";"]) {
    if (!BOUNDS.has(word)) {
      current.push(word);
      continue;
    }
    const piped = bound === "|" || word === "|";
    const moved =
      current[0] === "cd" && current.length === 2 && !piped
        ? directoryAt(root, here, current[1])
        : undefined;
    grouped ||= current.some((part) => GROUP.test(part));
    const script = moved === undefined && !grouped ? scriptCall(root, current, here) : undefined;
    const fresh = script?.dirs.every((dir) => !seen.has(`${dir}\0${current[script.at]}`));
    if (moved !== undefined) here = moved;
    else if (script && fresh) {
      const name = current[script.at];
      for (const dir of script.dirs) {
        const scripts = scriptsOf(root, dir);
        const next = new Set([...seen, `${dir}\0${name}`]);
        for (const part of [`pre${name}`, name, `post${name}`]) {
          if (!Object.hasOwn(scripts, part)) continue;
          const tail = part === name || script.filtered ? current.slice(script.at + 1) : [];
          found.push(...commands(root, [...shellWords(scripts[part]), ...tail], dir, next));
        }
      }
    } else if (current.length > 0) found.push({ words: current, cwd: here });
    current = [];
    bound = word;
  }
  return found;
}

function nested(calls: Call[]): Call[] {
  return calls.flatMap((call) => [
    call,
    ...nested(
      call.words
        .filter((word) => /\s/.test(word))
        .flatMap((word) => split(shellWords(word)).map((words) => ({ words, cwd: call.cwd })))
    ),
  ]);
}

function tsgoScripts(scripts: Record<string, string>): Set<string> {
  const found = new Set<string>();
  for (let grown = true; grown; ) {
    grown = false;
    for (const [name, line] of Object.entries(scripts)) {
      if (found.has(name)) continue;
      if (
        found.has(`pre${name}`) ||
        found.has(`post${name}`) ||
        split(shellWords(line)).some((call) => touches(call, found))
      ) {
        found.add(name);
        grown = true;
      }
    }
  }
  return found;
}

function subcommandOf(call: string[]): string | undefined {
  return call.find((word, i) => i > 0 && !word.startsWith("-"));
}

function plainMacroCall(call: string[]): boolean {
  const subcommand = subcommandOf(call);
  return (
    call[0] === "bun" &&
    subcommand !== undefined &&
    (subcommand.includes("/") || SCRIPT_FILE.test(subcommand)) &&
    !call.some((word) => word.includes("tsgo"))
  );
}

function unreadCall(root: string, call: Call): boolean {
  const words = call.words;
  return (
    words.includes("cd") ||
    (touches(words, everyTsgoScript(root)) && !words.includes("tsgo")) ||
    words.some(
      (word) =>
        (word.includes("tsgo") && word !== "tsgo") ||
        UNREAD_FLAGS.some((flag) => word === flag || word.startsWith(`${flag}=`))
    )
  );
}

function mayRunTsgo(
  root: string,
  cwd: string,
  visible: string[],
  scriptRun: boolean,
  program: string[] = []
): boolean {
  const viaTsgo = tsgoScripts(scriptsOf(root, cwd));
  const subcommand = subcommandOf(program);
  const script =
    program[0] === "bun" &&
    !(
      subcommand &&
      (subcommand.includes("/") || SCRIPT_FILE.test(subcommand) || BUN_COMMANDS.has(subcommand))
    );
  return (
    (scriptRun ? viaTsgo.size > 0 : program.length === 0 || script) ||
    nested(split(visible).map((words) => ({ words, cwd }))).some(
      (call) => touches(call.words, viaTsgo) || unreadCall(root, call)
    )
  );
}

function checkProject(file: string, name: string, root: string, run: Run): void {
  const project = projectArgument(run);
  if (project === undefined) return;
  const path = join(root, run.cwd, project);
  if (!/\.jsonc?$/.test(project) && !(existsSync(path) && statSync(path).isDirectory())) {
    throw new Error(
      `${file}: ${name} runs tsgo with the config ${project}, a change to which does not select the list's test: name a .json or .jsonc file or a directory`
    );
  }
}

function projectArgument(run: Run): string | undefined {
  for (const [i, arg] of run.args.entries()) {
    if (arg === "-p" || arg === "--project") return run.args[i + 1];
    if (arg.startsWith("--project=")) return arg.slice("--project=".length);
  }
  return undefined;
}

function readCheck(
  root: string,
  file: string,
  pkg: string,
  call: MacroCall
): TypeCheck | undefined {
  const name = call.read("name");
  const command = call.read("command");
  const script = call.read("script");
  const bunArgs = call.read("bun_args");
  const directory = call.read("directory");
  const before = call.read("before");
  if (directory != null && typeof directory !== "string")
    throw new Error(`${file}: cannot read the directory of a bun_script_test:\n${call.source}`);
  const cwd = typeof directory === "string" ? directory : pkg;
  const target =
    typeof script === "string"
      ? script
      : script == null && typeof name === "string"
        ? name
        : undefined;
  const args = bunArgs === undefined ? [] : stringList(bunArgs);
  const words =
    stringList(command) ??
    (command == null && target !== undefined && args !== undefined
      ? ["bun", "run", target, ...args]
      : undefined);
  if (words === undefined) {
    const scriptRun = command == null;
    const visible = scriptRun
      ? [script, bunArgs, ...(script == null ? [name] : [])].flatMap(strings)
      : strings(command);
    const program = isUnread(command) ? command.head : undefined;
    if (mayRunTsgo(root, cwd, visible, scriptRun, program))
      throw new Error(`${file}: cannot read a bun_script_test that may run tsgo:\n${call.source}`);
  }
  const found = words === undefined ? [] : commands(root, words, cwd);
  if (typeof before === "string") found.unshift(...commands(root, shellWords(before), ""));
  else if (before != null)
    throw new Error(`${file}: cannot read the before script of a bun_script_test:\n${call.source}`);
  const unreadOne = nested(found).find((one) => unreadCall(root, one));
  if (unreadOne)
    throw new Error(
      `${file}: cannot read how ${name} runs its commands: ${unreadOne.words.join(" ")}`
    );
  const runs: Run[] = [];
  for (const one of found) {
    const at = one.words.indexOf("tsgo");
    if (at < 0) continue;
    const runArgs = one.words.slice(at + 1);
    if (runArgs.some((arg) => arg === "-b" || arg === "--build")) {
      throw new Error(
        `${file}: ${name} runs tsgo in build mode, which --listFilesOnly does not list`
      );
    }
    const run = { cwd: one.cwd, args: runArgs };
    checkProject(file, String(name), root, run);
    runs.push(run);
  }
  if (runs.length > 0 && nested(found).some((one) => one.words.some((word) => GROUP.test(word))))
    throw new Error(
      `${file}: ${name} runs tsgo beside a subshell or a group, in which it cannot follow a cd`
    );
  if (runs.length > 0 && typeof name !== "string")
    throw new Error(`${file}: cannot read the name of a check that runs tsgo:\n${call.source}`);
  if (runs.length > 0) return { label: `//${pkg}:${name}`, runs };
  if (call.all.some((value) => strings(value).some((text) => text.includes("tsgo"))))
    throw new Error(`${file}: cannot read the tsgo call of ${name}:\n${call.source}`);
  return undefined;
}

export function typeChecks(root: string): TypeCheck[] {
  everyTsgoScriptOf.delete(root);
  const checks: TypeCheck[] = [];
  for (const file of sources(root)) {
    const macro = file.endsWith(".bzl");
    const starlark = (() => {
      try {
        return new Starlark(readFileSync(join(root, file), "utf8"), !macro);
      } catch (error) {
        throw new Error(`${file}: ${(error as Error).message}`);
      }
    })();
    const calls = (() => {
      try {
        return starlark.calls();
      } catch (error) {
        throw new Error(`${file}: ${(error as Error).message}`);
      }
    })();
    if (macro) {
      if (starlark.mentionsTsgo(false))
        throw new Error(`${file} runs tsgo in a macro, which this list does not read`);
      for (const call of calls) {
        const command = stringList(call.read("command"));
        if (!command || !split(command).every(plainMacroCall) || call.read("before") != null) {
          throw new Error(
            `${file} calls bun_script_test in a macro with a command or a before script that may run a package script, which this list does not read:\n${call.source}`
          );
        }
      }
      continue;
    }
    const pkg = dirname(file) === "." ? "" : dirname(file);
    for (const call of calls) {
      const check = readCheck(root, file, pkg, call);
      if (check) checks.push(check);
    }
    if (starlark.mentionsTsgo(true))
      throw new Error(`${file} runs tsgo outside a bun_script_test, which this list does not read`);
  }
  return checks.sort((a, b) => a.label.localeCompare(b.label));
}

const DIAG_T0 = performance.now();
process.stderr.write(`DIAG script module loaded at ${new Date().toISOString()}, ${(DIAG_T0 / 1000).toFixed(3)}s after the process began\n`);
function diag(text: string): void {
  process.stderr.write(`DIAG +${((performance.now() - DIAG_T0) / 1000).toFixed(3)}s ${text}\n`);
}

async function tsgo(root: string, run: Run, flag: string): Promise<string> {
  const began = performance.now();
  try {
    return await tsgoTimed(root, run, flag);
  } finally {
    diag(`tsgo ${flag} ${run.cwd} ${run.args.join(" ")} took ${((performance.now() - began) / 1000).toFixed(3)}s`);
  }
}

async function tsgoTimed(root: string, run: Run, flag: string): Promise<string> {
  const spawned = Bun.spawn(["bun", "x", "--no-install", "tsgo", ...run.args, flag], {
    cwd: join(root, run.cwd),
    stdout: "pipe",
    stderr: "pipe",
  });
  const [out, err, code] = await Promise.all([
    new Response(spawned.stdout).text(),
    new Response(spawned.stderr).text(),
    spawned.exited,
  ]);
  if (code !== 0)
    throw new Error(
      `tsgo ${[...run.args, flag].join(" ")} in ${run.cwd || "."} exited ${code}: ${err.slice(0, 2000)}`
    );
  return out;
}

export async function compiledFiles(root: string, run: Run): Promise<string[]> {
  const dir = join(root, run.cwd);
  const lines = (await tsgo(root, run, "--listFilesOnly"))
    .split("\n")
    .map((line) => line.trim())
    .filter(Boolean);
  if (lines.length === 0)
    throw new Error(
      `tsgo ${run.args.join(" ")} --listFilesOnly in ${run.cwd || "."} listed no file`
    );
  const top = realpathSync(root);
  return lines.map((line) => {
    const path = resolve(dir, line);
    return relative(top, existsSync(path) ? realpathSync(path) : path);
  });
}

function projectFile(root: string, run: Run): string {
  const dir = resolve(root, run.cwd);
  const given = projectArgument(run);
  if (given !== undefined) {
    const path = resolve(dir, given);
    return existsSync(path) && statSync(path).isDirectory() ? join(path, "tsconfig.json") : path;
  }
  for (let here = dir; ; here = dirname(here)) {
    if (existsSync(join(here, "tsconfig.json"))) return join(here, "tsconfig.json");
    if (here === resolve(root) || dirname(here) === here)
      throw new Error(`found no tsconfig.json for tsgo in ${run.cwd || "."}`);
  }
}

// tsgo takes no references through `extends`, so a config's own list is all of them, and reading it
// spares one tsgo process for each run.
export async function references(root: string, run: Run): Promise<Run[]> {
  const config = projectFile(root, run);
  const name = relative(root, config);
  let read: unknown;
  try {
    read = Bun.JSONC.parse(readFileSync(config, "utf8"));
  } catch (error) {
    throw new Error(`tsgo's config ${name} in ${run.cwd || "."}: ${error}`);
  }
  const own = read && typeof read === "object" && "references" in read ? read.references : [];
  if (!Array.isArray(own) || !own.every((entry) => typeof entry?.path === "string"))
    throw new Error(`${name}: its references are not a list of { "path": ... }`);
  return own.map(({ path }: { path: string }) => {
    let target = resolve(dirname(config), path);
    if (existsSync(target) && statSync(target).isDirectory())
      target = join(target, "tsconfig.json");
    if (!existsSync(target))
      throw new Error(`${name} references ${path}, which is no config`);
    return { cwd: relative(resolve(root), dirname(target)), args: ["-p", basename(target)] };
  });
}

// The config a run lists when it names one and gives no other argument but --noEmit. tsgo reads that
// config's files from the config's own directory, and --noEmit changes nothing --listFilesOnly
// prints, so every such run of one config, from any directory, lists the same files.
function listedConfig(root: string, run: Run): string | undefined {
  if (projectArgument(run) === undefined) return undefined;
  for (let i = 0; i < run.args.length; i++) {
    const arg = run.args[i];
    if (arg === "-p" || arg === "--project") i++;
    else if (arg !== "--noEmit" && !arg.startsWith("--project=")) return undefined;
  }
  return relative(resolve(root), projectFile(root, run));
}

async function inParallel<T, R>(items: T[], read: (item: T) => Promise<R>): Promise<R[]> {
  const results: R[] = new Array(items.length);
  let next = 0;
  await Promise.all(
    Array.from({ length: Math.min(4, availableParallelism(), items.length) }, async () => {
      while (next < items.length) {
        const i = next++;
        results[i] = await read(items[i]);
      }
    })
  );
  return results;
}

function ownerOf(file: string, packages: Set<string>): string | undefined {
  for (let dir = dirname(file); ; dir = dirname(dir)) {
    const name = dir === "." ? "" : dir;
    if (packages.has(name)) return name;
    if (name === "" || name === "/") return undefined;
  }
}

export async function readers(
  root: string,
  list: Lister<string[]> = compiledFiles,
  refer: Lister<Run[]> = references
): Promise<Record<string, string[]>> {
  diag(`readers begins, ${availableParallelism()} processors`);
  const checks = typeChecks(root);
  diag(`typeChecks found ${checks.length} checks`);
  if (checks.length === 0) throw new Error("found no bun_script_test that runs tsgo");
  // A check's run and a reference's run of one config are listed once.
  const key = (run: Run) => {
    const config = listedConfig(root, run);
    return config === undefined ? JSON.stringify(run) : `config ${config}`;
  };
  const files = new Map<string, string[]>();
  const referenced = new Map<string, Run[]>();
  let wave = [
    ...new Map(checks.flatMap((check) => check.runs.map((run) => [key(run), run]))).values(),
  ];
  while (wave.length > 0) {
    diag(`wave of ${wave.length} runs begins`);
    const read = await inParallel(
      wave,
      async (run) => [await list(root, run), await refer(root, run)] as const
    );
    const next = new Map<string, Run>();
    for (const [i, run] of wave.entries()) {
      files.set(key(run), read[i][0]);
      referenced.set(key(run), read[i][1]);
      for (const more of read[i][1]) next.set(key(more), more);
    }
    wave = [...next.values()].filter((run) => !files.has(key(run)));
  }
  diag("waves done; packages walk begins");
  const packages = new Set(
    sources(root)
      .filter((file) => /(?:^|\/)BUILD(?:\.bazel)?$/.test(file))
      .map((file) => (dirname(file) === "." ? "" : dirname(file)))
  );
  diag("packages walk done");
  const found = new Map<string, Set<string>>();
  for (const check of checks) {
    const own = check.label.slice(2, check.label.indexOf(":"));
    const seen = new Set<string>();
    const pending = [...check.runs];
    for (let run = pending.pop(); run; run = pending.pop()) {
      if (seen.has(key(run))) continue;
      seen.add(key(run));
      pending.push(...(referenced.get(key(run)) ?? []));
      for (const file of files.get(key(run)) ?? []) {
        if (file.startsWith("../") || file.split("/").includes("node_modules")) continue;
        const owner = ownerOf(file, packages);
        if (owner === undefined || owner === own) continue;
        if (!found.has(owner)) found.set(owner, new Set());
        found.get(owner)?.add(check.label);
      }
    }
  }
  return Object.fromEntries(
    [...found.keys()].sort().map((tree) => [tree, [...(found.get(tree) ?? [])].sort()])
  );
}

export function format(list: Record<string, string[]>): string {
  return `${JSON.stringify(list, null, 2)}\n`;
}

function value(text: string): string {
  try {
    return JSON.stringify(JSON.parse(text));
  } catch {
    return text;
  }
}

if (import.meta.main) {
  const root = process.cwd();
  const mode = process.argv[2];
  if (mode !== "--write" && mode !== "--check") {
    console.error("usage: bun scripts/typecheck-readers.ts --write | --check");
    process.exit(2);
  }
  const now = await readers(root);
  const path = join(root, LIST);
  if (mode === "--write") {
    writeFileSync(path, format(now));
    const biome = Bun.spawnSync(["bun", "x", "--no-install", "biome", "format", "--write", LIST], {
      cwd: root,
    });
    if (biome.exitCode !== 0)
      throw new Error(`biome format ${LIST} exited ${biome.exitCode}: ${biome.stderr}`);
  } else {
    const saved = existsSync(path) ? readFileSync(path, "utf8") : "";
    if (value(saved) !== JSON.stringify(now)) {
      console.error(
        `${LIST} differs from the type checks that compile each package's files now. ` +
          `Run: bun scripts/typecheck-readers.ts --write\n--- ${LIST}\n${saved}\n+++ tsgo now\n${format(now)}`
      );
      process.exit(1);
    }
    console.log(`${LIST} matches tsgo`);
    diag("check done");
  }
}
