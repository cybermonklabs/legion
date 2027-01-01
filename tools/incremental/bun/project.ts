// The project's own modules that test files can load: their facts, where their imports lead, and on what all of that rests.
import { existsSync, mkdirSync, readdirSync, readFileSync, renameSync, statSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { FACTS_VERSION, type ModuleFacts, readModule, withMarks } from "./module-facts";
import type { Marked } from "./told";
import { WhatCounts } from "./what-counts";

export type Question = Record<string, unknown>;
type Module = { digest: string; facts: ModuleFacts };
type Kept = { version: string; facts: Record<string, ModuleFacts> };

const SOURCE = /\.[cm]?[jt]sx?$/;
/** What Bun looks for beside a module and above it, to know how to read it and where an import leads. */
const SETTINGS = ["package.json", "tsconfig.json", "jsconfig.json"];

/** A file of the project whose functions this can tell apart. */
export function isModule(path: string): boolean {
  return SOURCE.test(path) && !path.endsWith(".d.ts") && !path.split("/").includes("node_modules") && !path.startsWith("/");
}

export class Project {
  readonly #root: string;
  /** The facts of each text that was read before, by the text's digest: only a changed module is parsed again. */
  readonly #store: string | null;
  readonly #preloads: string[];
  #known = new Map<string, ModuleFacts>();
  #isNew = false;
  #modules = new Map<string, Module>();
  #places = new Map<string, string | null>();
  /** Names in imports that lead out of the project, and where to. */
  #outside = new Map<string, string>();
  #whole: WhatCounts | null = null;

  constructor(root: string, preloads: string[], store: string | null) {
    this.#root = root;
    this.#preloads = preloads;
    this.#store = store;
    if (!store || !existsSync(store)) return;
    try {
      const kept: Kept = JSON.parse(readFileSync(store, "utf8"));
      if (kept.version === FACTS_VERSION) this.#known = new Map(Object.entries(kept.facts));
    } catch {
      // Only a help: what can't be read is made again.
    }
  }

  /** Reads anew every module that these test files can load. */
  look(units: string[]): void {
    this.#modules = new Map();
    this.#places.clear();
    this.#outside.clear();
    this.#whole = null;
    const open = [...this.#preloads, ...units];
    while (open.length) {
      const path = open.pop()!;
      if (this.#modules.has(path) || !isModule(path)) continue;
      const module = this.#read(path);
      if (!module) continue;
      this.#modules.set(path, module);
      for (const name of namesIn(module.facts)) {
        const to = this.leadsTo(path, name);
        if (to !== null) open.push(to);
      }
    }
    this.#save();
  }

  #read(path: string): Module | null {
    let source: string;
    try {
      source = readFileSync(join(this.#root, path), "utf8");
    } catch {
      return null;
    }
    const digest = new Bun.CryptoHasher("sha256").update(source).digest("hex");
    // The name of a file says how its text is read.
    const key = `${digest}${path.slice(path.lastIndexOf("."))}`;
    let facts = this.#known.get(key);
    if (!facts) {
      facts = readModule(path, source);
      this.#known.set(key, facts);
      this.#isNew = true;
    }
    return { digest: key, facts };
  }

  #save(): void {
    if (!this.#isNew || !this.#store) return;
    this.#isNew = false;
    const facts: Kept["facts"] = {};
    for (const { digest, facts: one } of this.#modules.values()) facts[digest] = one;
    try {
      mkdirSync(dirname(this.#store), { recursive: true });
      const made = `${this.#store}.${process.pid}`;
      writeFileSync(made, JSON.stringify({ version: FACTS_VERSION, facts } satisfies Kept));
      renameSync(made, this.#store);
    } catch {
      // The next run parses again.
    }
  }

  /** The own module that a name leads to from a module, by its path from the root; null where it leads out of the project or nowhere. */
  leadsTo = (from: string, name: string): string | null => {
    const dir = dirname(from);
    const key = `${dir}\0${name}`;
    const known = this.#places.get(key);
    if (known !== undefined) return known;
    let to: string | null = null;
    let found = "nowhere";
    try {
      found = Bun.resolveSync(name, join(this.#root, dir));
    } catch {}
    if (found.startsWith(`${this.#root}/`)) {
      const path = found.slice(this.#root.length + 1);
      if (!path.split("/").includes("node_modules")) to = path;
    }
    if (to === null) this.#outside.set(key, found);
    this.#places.set(key, to);
    return to;
  };

  get modules(): ReadonlyMap<string, Module> {
    return this.#modules;
  }

  /** What counts for a test file, as one text; null where a module of its run is not known. */
  key(unit: string, ran: Map<string, string[]>): string {
    this.#whole ??= new WhatCounts(new Map([...this.#modules].map(([path, { facts }]) => [path, facts])), this.leadsTo);
    return this.#whole.key([...this.#preloads, unit], ran);
  }

  /** A digest of everything that `key` is made from. */
  digest(): string {
    const hash = new Bun.CryptoHasher("sha256");
    for (const [path, { digest }] of [...this.#modules].sort(([a], [b]) => (a < b ? -1 : 1))) hash.update(`${path} ${digest}\n`);
    for (const [key, to] of [...this.#places].sort(([a], [b]) => (a < b ? -1 : 1))) hash.update(`${key} ${to ?? this.#outside.get(key)}\n`);
    return hash.digest("hex");
  }

  /** What all of this rests on: the modules, the lists of names that decide where an import leads, and the settings above them. */
  rests(): Question[] {
    const questions: Question[] = [...this.#modules.keys()].sort().map((file) => ({ file }));
    const dirs = new Set<string>();
    const above = new Set<string>();
    const climb = (from: string) => {
      for (let dir = from; !above.has(dir); dir = dirname(dir)) {
        above.add(dir);
        if (dir === ".") break;
      }
    };
    for (const path of this.#modules.keys()) climb(dirname(path));
    for (const [key, to] of this.#places) {
      const [from = ".", name = ""] = key.split("\0");
      if (name.startsWith(".")) {
        const near = join(from, name);
        dirs.add(dirname(near));
        if (to !== null) dirs.add(dirname(to));
      }
      if (to !== null) climb(dirname(to));
    }
    for (const dir of dirs) questions.push({ dir });
    for (const dir of above) {
      for (const name of SETTINGS) questions.push({ file: join(dir, name) });
      questions.push(...this.#packagesIn(dir));
    }
    for (const file of this.#inherited(above)) questions.push({ file });
    return questions;
  }

  /** Where an import of a package leads from this directory: the names in its `node_modules`, and where those that are links lead. */
  #packagesIn(dir: string): Question[] {
    const at = join(dir, "node_modules");
    const questions: Question[] = [{ dir: at }];
    for (const name of namesOf(join(this.#root, at))) {
      if (name.startsWith(".")) continue;
      if (name.startsWith("@")) {
        questions.push({ dir: join(at, name) });
        for (const inner of namesOf(join(this.#root, at, name))) questions.push({ link: join(at, name, inner) });
      } else questions.push({ link: join(at, name) });
    }
    return questions;
  }

  /** The settings that a `tsconfig.json` takes over from others. */
  #inherited(dirs: Iterable<string>): Set<string> {
    const found = new Set<string>();
    const open = [...dirs].map((dir) => join(dir, "tsconfig.json"));
    while (open.length) {
      const path = open.pop()!;
      let text: string;
      try {
        text = readFileSync(join(this.#root, path), "utf8");
      } catch {
        continue;
      }
      const all = /"extends"\s*:\s*(\[[^\]]*\]|"[^"]*")/.exec(text)?.[1] ?? "";
      for (const [, name = ""] of all.matchAll(/"([^"]*)"/g)) {
        if (!name.startsWith(".")) continue;
        const to = join(dirname(path), name.endsWith(".json") ? name : `${name}.json`);
        if (found.has(to)) continue;
        found.add(to);
        open.push(to);
      }
    }
    return found;
  }

  /** Writes the modules that these test files can load, with their marks, for the preload. Gives the facts of each in the order of the list. */
  writeMarked(units: string[], out: string): { path: string; facts: ModuleFacts }[] {
    const wanted = new Set<string>();
    const plain = new Set<string>();
    const open = [...this.#preloads, ...units];
    while (open.length) {
      const path = open.pop()!;
      const module = this.#modules.get(path);
      if (!module || wanted.has(path)) continue;
      wanted.add(path);
      for (const name of namesIn(module.facts)) {
        const to = this.leadsTo(path, name);
        if (to !== null) open.push(to);
      }
      for (const name of module.facts.asText) {
        const to = this.leadsTo(path, name);
        if (to !== null) plain.add(to);
      }
    }
    const list: { path: string; facts: ModuleFacts }[] = [];
    const modules: Marked[] = [];
    const texts: Uint8Array[] = [];
    let at = 0;
    for (const path of wanted) {
      const { facts, digest } = this.#modules.get(path)!;
      if (facts.broken || facts.isCommon || /\.[cm][jt]s$/.test(path) || units.includes(path)) plain.add(path);
      if (plain.has(path)) continue;
      const source = readFileSync(join(this.#root, path), "utf8");
      // Somebody wrote to it since it was read: Bun reads it itself, and its content counts.
      if (`${new Bun.CryptoHasher("sha256").update(source).digest("hex")}${path.slice(path.lastIndexOf("."))}` !== digest) {
        plain.add(path);
        continue;
      }
      const text = new TextEncoder().encode(withMarks(source, facts, list.length));
      modules.push([join(this.#root, path), facts.functions.length, at, at + text.length]);
      list.push({ path, facts });
      texts.push(text);
      at += text.length;
    }
    const escape = (text: string) => text.replace(/[.*+?^${}()|[\]\\/]/g, "\\$&");
    const without = [...plain].map((path) => escape(path)).join("|");
    const filter = `^${escape(this.#root)}/(?!.*node_modules/)${without && `(?!(?:${without})(?:\\?|$))`}.*\\.[jt]sx?(?:\\?.*)?$`;
    writeFileSync(`${out}.texts`, Buffer.concat(texts));
    writeFileSync(`${out}.json`, JSON.stringify({ filter, modules }));
    return list;
  }
}

/** Every name by which a module asks for another one. */
function namesIn(facts: ModuleFacts): string[] {
  const dynamic = [...facts.functions, ...facts.statements].flatMap(({ mentions }) => mentions.filter((one) => one.startsWith("import(") && one !== "import()"));
  return [...facts.loads, ...dynamic.map((one) => one.slice(7, -1))];
}

function namesOf(dir: string): string[] {
  try {
    return statSync(dir).isDirectory() ? readdirSync(dir).sort() : [];
  } catch {
    return [];
  }
}
