// The project's own modules that test files can load: their facts, where their imports lead, and on what all of that rests.
import { existsSync, type Stats, lstatSync, mkdirSync, readdirSync, readFileSync, readlinkSync, renameSync, statSync, writeFileSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { FACTS_VERSION, type ModuleFacts, readModule, withMarks } from "./module-facts";
import type { Marked } from "./told";
import { WhatCounts } from "./what-counts";

/** A question that the engine answers. */
export type Place = { file: string } | { dir: string } | { link: string };
type Module = { digest: string; facts: ModuleFacts; stamp: string };
type Kept = { version: string; facts: Record<string, ModuleFacts> };

const SOURCE = /\.[cm]?[jt]sx?$/;
/** What Bun looks for beside a module and above it, to know how to read it and where an import leads. */
export const SETTINGS_OF_IMPORTS = ["package.json", "tsconfig.json", "jsconfig.json"];
/** With these, Bun puts names into what it makes of a module that its text does not mention. */
const HIDDEN_NAMES = /"(?:jsxFactory|jsxFragmentFactory|emitDecoratorMetadata)"/;

/** What a test file used of the modules: each that it loaded, with the functions that ran, or null where it had no marks. */
export type Used = { ran: [path: string, functions: string[] | null][]; places: boolean };
/** What is left to say of a module that counts by all of its text. */
const WHOLE = { functions: [], statements: [], imports: {}, exports: {}, stars: [], marks: [] };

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
  #isWhole = new Map<string, boolean>();
  /** Where all imports of a module lead, as one text. */
  #leads = new Map<string, string>();
  /** The modules that no import shows, and what they load, by their paths: a project of its own for each list of them. */
  #hidden = new Map<string, Project>();
  /** What stands where imports can lead, at the first look and at the last one. Bun keeps what it found first as long as this process lives. */
  #around: { first: string; last: string } | null = null;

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

  /** Reads every module that these test files can load, where it is another one than at the last look. False where nobody can tell what
   *  the project is now: something that says where imports lead changed since this process looked at it first. */
  look(units: string[]): boolean {
    const before = this.#modules;
    this.#modules = new Map();
    this.#isWhole.clear();
    this.#hidden.clear();
    this.#leads.clear();
    this.#places.clear();
    this.#outside.clear();
    this.#whole = null;
    const open = [...this.#preloads, ...units];
    while (open.length) {
      const path = open.pop()!;
      if (this.#modules.has(path) || !isModule(path)) continue;
      const module = this.#read(path, before.get(path));
      if (!module) continue;
      this.#modules.set(path, module);
      for (const name of namesIn(module.facts)) {
        const to = this.leadsTo(path, name);
        if (to !== null) open.push(to);
      }
    }
    this.#save();
    const last = this.#lookAround();
    const first = this.#around?.first ?? last;
    this.#around = { first, last };
    return first === last;
  }

  #read(path: string, before: Module | undefined): Module | null {
    let source: string;
    let stamp: string;
    try {
      stamp = stampOf(lstatSync(join(this.#root, path)));
      if (before?.stamp === stamp) return before;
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
    return { digest: key, facts: this.#hasHiddenNames(dirname(path)) ? { ...facts, ...WHOLE, loads: namesIn(facts), broken: facts.text } : facts, stamp };
  }

  /** The settings for this directory let Bun use names that no text shows, so a module there counts by all of its text. */
  #hasHiddenNames(dir: string): boolean {
    const known = this.#isWhole.get(dir);
    if (known !== undefined) return known;
    const path = join(dir, "tsconfig.json");
    let has = false;
    if (existsSync(join(this.#root, path))) {
      has = [path, ...this.#inherited([dir])].some((one) => {
        try {
          return HIDDEN_NAMES.test(readFileSync(join(this.#root, one), "utf8"));
        } catch {
          return false;
        }
      });
    } else if (dir !== ".") has = this.#hasHiddenNames(dirname(dir));
    this.#isWhole.set(dir, has);
    return has;
  }

  /** A digest of the names and links that say where an import leads, and of the settings. */
  #lookAround(): string {
    const hash = new Bun.CryptoHasher("sha256");
    for (const place of this.rests()) {
      if ("file" in place && this.#modules.has(place.file)) continue;
      const found = "file" in place ? contentOf(join(this.#root, place.file)) : "link" in place ? linkOf(join(this.#root, place.link)) : namesOf(join(this.#root, place.dir)).join("/");
      hash.update(`${JSON.stringify(place)} ${found}\n`);
    }
    return hash.digest("hex");
  }

  #save(): void {
    if (!this.#isNew || !this.#store) return;
    this.#isNew = false;
    const facts: Kept["facts"] = {};
    for (const { digest } of this.#modules.values()) facts[digest] = this.#known.get(digest)!;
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
    const key = placeOf(from, name);
    const known = this.#places.get(key);
    if (known !== undefined) return known;
    let to: string | null = null;
    let found = "nowhere";
    try {
      found = Bun.resolveSync(name, join(this.#root, dirname(from)));
    } catch {}
    if (found.startsWith(`${this.#root}/`)) {
      found = found.slice(this.#root.length + 1);
      if (!found.split("/").includes("node_modules")) to = found;
    }
    if (to === null) this.#outside.set(key, found);
    this.#places.set(key, to);
    return to;
  };

  has(path: string): boolean {
    return this.#modules.has(path);
  }

  /** What counts for a test file, as one text. It rests on the project alone, but where the run loaded modules that no import shows. */
  key(unit: string, { ran, places }: Used): { answer: string; isOfProject: boolean } {
    this.#whole ??= new WhatCounts(new Map([...this.#modules].map(([path, { facts }]) => [path, facts])), this.leadsTo);
    // Nobody saw which functions of a module without marks ran, or whether its code read a stack.
    const named = new Map(ran.map(([path, names]) => [path, names ?? this.#modules.get(path)?.facts.functions.map(({ name }) => name) ?? []]));
    const reads = ran.some(([path, names]) => names === null && this.#modules.get(path)?.facts.readsStack);
    const { key, isAnyTaken } = this.#whole.key([...this.#preloads, unit], named, places || reads);
    const hash = new Bun.CryptoHasher("sha256").update(key);
    // A file or a package that is new can lead an import elsewhere though no module changed. Bun keeps where it found a module for the next
    // test file of the process, so the recorder sees it look only for the first one.
    for (const [path] of ran) hash.update(this.#leadsOf(path));
    // Code that makes a name in the run can ask for any file, also for one that is not there yet.
    if (isAnyTaken) hash.update(`\n${this.#around?.last}`);
    const hidden = this.#hiddenAmong(ran.map(([path]) => path).filter((path) => !this.#modules.has(path)));
    if (hidden) hash.update(`\n${hidden.digest()}`);
    return { answer: hash.digest("hex"), isOfProject: !hidden };
  }

  #leadsOf(path: string): string {
    const known = this.#leads.get(path);
    if (known !== undefined) return known;
    const module = this.#modules.get(path);
    const names = module ? namesIn(module.facts) : [];
    const leads = `\n${path}${names.map((name) => `\n ${name} ${this.leadsTo(path, name) ?? this.#outside.get(placeOf(path, name))}`).join("")}`;
    this.#leads.set(path, leads);
    return leads;
  }

  /** What these modules are and load, each by its whole text: no import shows them, as where code makes their names in the run. */
  #hiddenAmong(paths: string[]): Project | null {
    if (!paths.length) return null;
    const key = paths.join("\0");
    let hidden = this.#hidden.get(key);
    if (!hidden) {
      hidden = new Project(this.#root, [], null);
      hidden.look(paths);
      this.#hidden.set(key, hidden);
    }
    return hidden;
  }

  /** A digest of everything that `key` is made from. */
  digest(): string {
    const hash = new Bun.CryptoHasher("sha256");
    for (const [path, { digest }] of [...this.#modules].sort(([a], [b]) => (a < b ? -1 : 1))) hash.update(`${path} ${digest}\n`);
    for (const [key, to] of [...this.#places].sort(([a], [b]) => (a < b ? -1 : 1))) hash.update(`${key} ${to ?? this.#outside.get(key)}\n`);
    return hash.update(`${this.#around?.last}`).digest("hex");
  }

  /** What all of this rests on: the modules, the lists of names that decide where an import leads, and the settings above them. Bun has more
   *  rules for that than stand here, so these are not all. */
  rests(): Place[] {
    const questions: Place[] = [...this.#modules.keys()].sort().map((file) => ({ file }));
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
      if (name.startsWith(".")) dirs.add(dirname(join(from, name)));
      if (to === null) continue;
      dirs.add(dirname(to));
      climb(dirname(to));
    }
    for (const dir of dirs) questions.push({ dir });
    for (const dir of above) {
      for (const name of SETTINGS_OF_IMPORTS) questions.push({ file: join(dir, name) });
      questions.push(...this.#packagesIn(dir));
    }
    for (const file of this.#inherited(above)) questions.push({ file });
    return questions;
  }

  /** Where an import of a package leads from this directory: the names in its `node_modules`, and where those that are links lead. */
  #packagesIn(dir: string): Place[] {
    const at = join(dir, "node_modules");
    const questions: Place[] = [{ dir: at }];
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

/** Modules of one directory have the same answer for where a name leads. */
function placeOf(from: string, name: string): string {
  return `${dirname(from)}\0${name}`;
}

/** What is the same as long as nobody wrote to the file. */
function stampOf({ dev, ino, size, mode, mtimeMs, ctimeMs }: Stats): string {
  return [dev, ino, size, mode, mtimeMs, ctimeMs].join();
}

function contentOf(path: string): string {
  try {
    return new Bun.CryptoHasher("sha256").update(readFileSync(path)).digest("hex");
  } catch {
    return "";
  }
}

/** Where the imports of these files of packages can lead: the names beside them, and in each `node_modules` above them, with what its links lead to. */
export function aroundPackages(root: string, files: Iterable<string>): string[] {
  const dirs = new Set<string>();
  for (const file of files) {
    const own = dirname(file);
    if (dirs.has(own)) continue;
    dirs.add(own);
    for (let dir = own; dir !== dirname(dir) && dir !== root; dir = dirname(dir)) if (!dir.endsWith("/node_modules")) dirs.add(join(dir, "node_modules"));
  }
  return [...dirs].map((dir) => (dir.startsWith(`${root}/`) ? dir.slice(root.length + 1) : dir)).sort();
}

/** What is at those places now, and the questions that say whether it is still so. */
export function lookAroundPackages(root: string, dirs: string[]): { answer: string; rests: Place[] } {
  const hash = new Bun.CryptoHasher("sha256");
  const rests: Place[] = [];
  const look = (dir: string, isScope: boolean) => {
    rests.push({ dir });
    const names = namesOf(resolve(root, dir));
    hash.update(`${dir} ${names.join("/")}\n`);
    if (!isScope && !dir.endsWith("node_modules")) return;
    for (const name of names) {
      if (name.startsWith(".")) continue;
      if (name.startsWith("@") && !isScope) look(join(dir, name), true);
      else {
        rests.push({ link: join(dir, name) });
        hash.update(`${name} ${linkOf(resolve(root, dir, name))}\n`);
      }
    }
  };
  for (const dir of dirs) look(dir, false);
  return { answer: hash.digest("hex"), rests };
}

function linkOf(path: string): string {
  try {
    return readlinkSync(path);
  } catch {
    return "";
  }
}

function namesOf(dir: string): string[] {
  try {
    return statSync(dir).isDirectory() ? readdirSync(dir).sort() : [];
  } catch {
    return [];
  }
}
