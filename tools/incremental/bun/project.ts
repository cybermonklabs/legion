// The project's own modules that test files can load: their facts, where their imports lead, and on what all of that rests.
import {
  existsSync,
  lstatSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  readlinkSync,
  renameSync,
  type Stats,
  statSync,
  writeFileSync,
} from "node:fs";
import { dirname, join, resolve } from "node:path";
import { FACTS_VERSION, type ModuleFacts, readModule, withMarks } from "./module-facts";
import type { Marked, Places } from "./told";
import { WhatCounts } from "./what-counts";

export type Table = Record<string, unknown>;
export const isTable = (value: unknown): value is Table =>
  typeof value === "object" && value !== null && !Array.isArray(value);
/** A question that the engine answers. */
export type Place = { file: string } | { dir: string } | { link: string };
type Module = { digest: string; facts: ModuleFacts; stamp: string };
type Kept = { version: string; facts: Record<string, ModuleFacts> };

const SOURCE = /\.[cm]?[jt]sx?$/;
/** What Bun looks for beside a module and above it, to know how to read it and where an import leads. */
const CONFIGS = ["tsconfig.json", "jsconfig.json"];
export const SETTINGS_OF_IMPORTS = ["package.json", ...CONFIGS];
/** The options that change nothing in how Bun reads a module, or only where its imports lead, which Bun says itself. With any other one, Bun can
 *  use a name that no text shows, so nobody can tell what counts. */
const OPTIONS = new Set(
  (
    "allowImportingTsExtensions allowJs allowSyntheticDefaultImports allowUnreachableCode allowUnusedLabels baseUrl checkJs composite declaration declarationMap emitDeclarationOnly esModuleInterop " +
    "exactOptionalPropertyTypes experimentalDecorators forceConsistentCasingInFileNames incremental isolatedDeclarations isolatedModules lib module moduleDetection moduleResolution noEmit noEmitOnError " +
    "noErrorTruncation noFallthroughCasesInSwitch noImplicitAny noImplicitOverride noImplicitReturns noImplicitThis noPropertyAccessFromIndexSignature noUncheckedIndexedAccess noUncheckedSideEffectImports " +
    "noUnusedLocals noUnusedParameters outDir paths pretty resolveJsonModule resolvePackageJsonExports resolvePackageJsonImports rootDir skipDefaultLibCheck skipLibCheck sourceMap strict strictNullChecks " +
    "target tsBuildInfoFile typeRoots types verbatimModuleSyntax"
  ).split(" ")
);
/** Ways to make elements. Bun takes all but the first as if nothing stood there. What makes the elements is a module by a name that Bun writes, and `module-facts.ts` names it. */
const ELEMENTS = new Set<unknown>(["react-jsx", "react-jsxdev", "preserve", "react-native"]);

/** What a test file used of the modules: each that it loaded, with the functions that ran, or null where it had no marks. */
export type Used = { ran: [path: string, functions: string[] | null][]; places: Places };
/** What counts, as one text, or why nobody can tell it. */
type Key = { answer: string; unknown: string | null };

/** A file of the project whose functions this can tell apart. */
export function isModule(path: string): boolean {
  return (
    SOURCE.test(path) &&
    !path.endsWith(".d.ts") &&
    !path.split("/").includes("node_modules") &&
    !path.startsWith("/")
  );
}

/** The modules of a project as they were read last. All sets of test files of one process share them. */
export class Sources {
  readonly #root: string;
  /** The facts of each text that was read before, by the text's digest: only a changed module is parsed again. */
  readonly #store: string | null;
  #known = new Map<string, ModuleFacts>();
  #isNew = false;
  readonly #last = new Map<string, Module>();

  constructor(root: string, store: string | null) {
    this.#root = root;
    this.#store = store;
    if (!store || !existsSync(store)) return;
    try {
      const kept: Kept = JSON.parse(readFileSync(store, "utf8"));
      if (kept.version === FACTS_VERSION) this.#known = new Map(Object.entries(kept.facts));
    } catch {
      // Only a help: what can't be read is made again.
    }
  }

  /** A module as it is now, or null where it can't be read. */
  read(path: string): Module | null {
    const before = this.#last.get(path);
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
    const module = { digest: key, facts, stamp };
    this.#last.set(path, module);
    return module;
  }

  /** Keeps the facts for the next process, if this one parsed a module. */
  save(): void {
    if (!this.#isNew || !this.#store) return;
    this.#isNew = false;
    const facts: Kept["facts"] = {};
    for (const { digest } of this.#last.values()) facts[digest] = this.#known.get(digest)!;
    try {
      mkdirSync(dirname(this.#store), { recursive: true });
      const made = `${this.#store}.${process.pid}`;
      writeFileSync(made, JSON.stringify({ version: FACTS_VERSION, facts } satisfies Kept));
      renameSync(made, this.#store);
    } catch {
      // The next run parses again.
    }
  }
}

/** What one set of test files can load, and where its imports lead. */
export class Project {
  readonly #root: string;
  readonly #preloads: string[];
  readonly #sources: Sources;
  #modules = new Map<string, Module>();
  #places = new Map<string, string | null>();
  /** Names in imports that lead out of the project, and where to. */
  #outside = new Map<string, string>();
  /** Made from what `digest` says, so it stays as long as that is the same. */
  #whole: { of: string; counts: WhatCounts; keys: Map<string, Key> } | null = null;
  /** For each directory the first setting above its modules that is not known here. */
  #strange = new Map<string, string | null>();
  /** What stands where imports can lead, at the first look and at the last one. Bun keeps what it found first as long as this process lives. */
  #around: { first: string; last: string } | null = null;

  constructor(root: string, preloads: string[], sources: Sources) {
    this.#root = root;
    this.#preloads = preloads;
    this.#sources = sources;
  }

  /** Reads every module that these test files can load, where it is another one than at the last look. False where nobody can tell what
   *  the project is now: something that says where imports lead changed since this process looked at it first. */
  look(units: string[]): boolean {
    this.#modules = new Map();
    this.#strange.clear();
    this.#places.clear();
    this.#outside.clear();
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
    const last = this.#lookAround();
    const first = this.#around?.first ?? last;
    this.#around = { first, last };
    if (this.#whole?.of !== this.digest()) this.#whole = null;
    return first === last;
  }

  #read(path: string): Module | null {
    const module = this.#sources.read(path);
    if (!module || this.#strangeAbove(dirname(path)) === null) return module;
    return { ...module, facts: { ...module.facts, isForBun: true } };
  }

  #strangeAbove(dir: string): string | null {
    const known = this.#strange.get(dir);
    if (known !== undefined) return known;
    let found = dir === "." ? null : this.#strangeAbove(dirname(dir));
    const own = CONFIGS.map((name) => join(dir, name));
    for (const path of [...own, ...this.#inherited(own)])
      for (const what of settingsIn(join(this.#root, path)).strange)
        found ??= `${path} has ${what}, which this plug-in does not know`;
    this.#strange.set(dir, found);
    return found;
  }

  /** A digest of the names and links that say where an import leads, and of the settings. */
  #lookAround(): string {
    const hash = new Bun.CryptoHasher("sha256");
    for (const place of this.rests()) {
      if ("file" in place && this.#modules.has(place.file)) continue;
      const found =
        "file" in place
          ? contentOf(join(this.#root, place.file))
          : "link" in place
            ? linkOf(join(this.#root, place.link))
            : namesOf(join(this.#root, place.dir)).join("/");
      hash.update(`${JSON.stringify(place)} ${found}\n`);
    }
    return hash.digest("hex");
  }

  /** The own module that a name leads to from a module, by its path from the root; null where it leads out of the project or nowhere. */
  leadsTo = (from: string, name: string): string | null => {
    const key = placeOf(from, name);
    const known = this.#places.get(key);
    if (known !== undefined) return known;
    const found = this.#find(from, name);
    const isOwn = found.startsWith("./") && !found.split("/").includes("node_modules");
    const to = isOwn ? found.slice(2) : null;
    if (to === null) this.#outside.set(key, found);
    this.#places.set(key, to);
    return to;
  };

  /** Where Bun finds what a name asks for: `./` and the path from the root where it is below it. */
  #find(from: string, name: string): string {
    try {
      const found = Bun.resolveSync(
        name,
        resolve(this.#root, from.endsWith("/") ? from : dirname(from))
      );
      return found.startsWith(`${this.#root}/`) ? `.${found.slice(this.#root.length)}` : found;
    } catch {
      return "nowhere";
    }
  }

  /** Where a name leads that leads to no module of the project. A file or a package that is new can lead it elsewhere though no module changed.
   *  Bun keeps where it found a module for the next test file of the process, so the recorder sees it look only for the first one. */
  #leadsOut = (from: string, name: string): string =>
    this.leadsTo(from, name) ?? this.#outside.get(placeOf(from, name))!;

  /** What counts for a test file. Where nobody can tell it, the file has to run each time. */
  key(unit: string, used: Used): Key {
    this.#whole ??= {
      of: this.digest(),
      counts: new WhatCounts(
        new Map([...this.#modules].map(([path, { facts }]) => [path, facts])),
        this.leadsTo,
        this.#leadsOut
      ),
      keys: new Map(),
    };
    const { counts, keys } = this.#whole;
    // The engine asks for the same test file several times in a run.
    const asked = JSON.stringify([unit, used]);
    const key = keys.get(asked) ?? this.#keyOf(counts, unit, used);
    keys.set(asked, key);
    return key;
  }

  #keyOf(counts: WhatCounts, unit: string, { ran, places }: Used): Key {
    // Nobody saw which functions of a module without marks ran, or whether its code read a stack.
    const named = new Map(
      ran.map(([path, names]) => [
        path,
        names ?? this.#modules.get(path)?.facts.functions.map(({ name }) => name) ?? [],
      ])
    );
    const reads = ran.some(
      ([path, names]) => names === null && this.#modules.get(path)?.facts.readsStack
    );
    const { key, unknown } = counts.key([...this.#preloads, unit], named, reads ? "all" : places);
    const strange = ran
      // No setting of the project stands above a module from outside of it.
      .filter(([path]) => !path.startsWith("/"))
      .map(([path]) => this.#strangeAbove(dirname(path)))
      .find((one) => one !== null);
    return { answer: key, unknown: strange ?? unknown };
  }

  /** A digest of everything that `key` is made from. */
  digest(): string {
    const hash = new Bun.CryptoHasher("sha256");
    for (const [path, { digest }] of [...this.#modules].sort(([a], [b]) => (a < b ? -1 : 1)))
      hash.update(`${path} ${digest}\n`);
    for (const [key, to] of [...this.#places].sort(([a], [b]) => (a < b ? -1 : 1)))
      hash.update(`${key} ${to ?? this.#outside.get(key)}\n`);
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
    for (const path of this.#modules.keys()) {
      dirs.add(dirname(path));
      climb(dirname(path));
    }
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
    for (const file of this.#inherited(
      [...above].flatMap((dir) => CONFIGS.map((name) => join(dir, name)))
    ))
      questions.push({ file });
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
        for (const inner of namesOf(join(this.#root, at, name)))
          questions.push({ link: join(at, name, inner) });
      } else questions.push({ link: join(at, name) });
    }
    return questions;
  }

  /** The files from which these settings take others over. */
  #inherited(paths: string[]): Set<string> {
    const found = new Set<string>();
    const open = [...paths];
    while (open.length) {
      const path = open.pop()!;
      for (const name of settingsIn(join(this.#root, path)).from) {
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
      if (facts.broken || facts.isForBun || /\.[cm][jt]s$/.test(path) || units.includes(path))
        plain.add(path);
      if (plain.has(path)) continue;
      const source = readFileSync(join(this.#root, path), "utf8");
      // Somebody wrote to it since it was read: Bun reads it itself, and its content counts.
      if (
        `${new Bun.CryptoHasher("sha256").update(source).digest("hex")}${path.slice(path.lastIndexOf("."))}` !==
        digest
      ) {
        plain.add(path);
        continue;
      }
      const text = new TextEncoder().encode(withMarks(source, facts, list.length));
      modules.push([join(this.#root, path), facts.functions.length, at, at + text.length]);
      list.push({ path, facts });
      texts.push(text);
      at += text.length;
    }
    const quoted = (text: string) => text.replace(/[.*+?^${}()|[\]\\/]/g, "\\$&");
    const without = [...plain].map((path) => quoted(path)).join("|");
    const filter = `^${quoted(this.#root)}/(?!.*node_modules/)${without && `(?!(?:${without})$)`}.*\\.[jt]sx?$`;
    writeFileSync(`${out}.texts`, Buffer.concat(texts));
    writeFileSync(`${out}.json`, JSON.stringify({ filter, modules }));
    return list;
  }
}

/** What a `tsconfig.json` says: the files that it takes settings from, and what of it is not known here. */
function settingsIn(path: string): { from: string[]; strange: string[] } {
  let all: unknown;
  try {
    all = Bun.JSONC.parse(readFileSync(path, "utf8"));
  } catch {
    return { from: [], strange: existsSync(path) ? ["a text that is no JSON"] : [] };
  }
  if (!isTable(all)) return { from: [], strange: [] };
  const from = [all.extends ?? []].flat().map(String);
  const options = isTable(all.compilerOptions) ? all.compilerOptions : {};
  const others = Object.keys(options).filter(
    (name) => !OPTIONS.has(name) && !(name === "jsx" && ELEMENTS.has(options.jsx))
  );
  return {
    from: from.filter((name) => name.startsWith(".")),
    strange: [
      ...from.filter((name) => !name.startsWith(".")).map((name) => `settings of "${name}"`),
      ...others.map((name) => `"${name}"`),
    ],
  };
}

/** Every name by which a module asks for another one. */
function namesIn(facts: ModuleFacts): string[] {
  const dynamic = [...facts.functions, ...facts.statements].flatMap(({ mentions }) =>
    mentions.filter((one) => one.startsWith("import(") && one !== "import()")
  );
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
    for (let dir = own; dir !== dirname(dir) && dir !== root; dir = dirname(dir))
      if (!dir.endsWith("/node_modules")) dirs.add(join(dir, "node_modules"));
  }
  return [...dirs]
    .map((dir) => (dir.startsWith(`${root}/`) ? dir.slice(root.length + 1) : dir))
    .sort();
}

/** What is at those places now, and the questions that say whether it is still so. */
export class Packages {
  readonly #root: string;
  /** What stands in each directory. Many test files ask for the same ones, so this looks once: it is for one moment. */
  readonly #seen = new Map<string, { text: string; rests: Place[] }>();
  constructor(root: string) {
    this.#root = root;
  }

  look(dirs: string[]): { answer: string; rests: Place[] } {
    const all = dirs.map((dir) => this.#in(dir, false));
    return {
      answer: new Bun.CryptoHasher("sha256")
        .update(all.map(({ text }) => text).join(""))
        .digest("hex"),
      rests: all.flatMap(({ rests }) => rests),
    };
  }

  #in(dir: string, isScope: boolean): { text: string; rests: Place[] } {
    const key = `${isScope} ${dir}`;
    const known = this.#seen.get(key);
    if (known) return known;
    const names = namesOf(resolve(this.#root, dir));
    const found = { text: `${dir} ${names.join("/")}\n`, rests: [{ dir }] as Place[] };
    for (const name of isScope || dir.endsWith("node_modules") ? names : []) {
      if (name.startsWith(".")) continue;
      if (name.startsWith("@") && !isScope) {
        const { text, rests } = this.#in(join(dir, name), true);
        found.text += text;
        found.rests.push(...rests);
      } else {
        found.rests.push({ link: join(dir, name) });
        found.text += `${name} ${linkOf(resolve(this.#root, dir, name))}\n`;
      }
    }
    this.#seen.set(key, found);
    return found;
  }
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
