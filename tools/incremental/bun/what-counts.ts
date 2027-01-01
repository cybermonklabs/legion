// What of the project's own modules can change what a test file does, from the facts of each module and the functions that ran.
//
// It counts: each function that ran; each top statement that acts when its module is loaded; and whatever they mention, directly or through
// others. A function that is mentioned and did not run counts by its head alone: nothing ran its body. If all that counts stays the same,
// the same functions run again and do the same, so the rest cannot have been used. Which definition each name leads to counts as well: two
// names can change places while the same definitions count. A module that the run loaded in a way that no import
// shows counts whole: nothing here says what was taken from it. Where code took a piece of the program's own text, a stack or a function
// as text, every byte of the modules that were loaded counts.
import { type ModuleFacts, PLACES, type Target } from "./module-facts";
import type { Places } from "./told";

/** The module that a name in an import leads to from a module; null where it is none of the project's own. */
export type LeadsTo = (from: string, specifier: string) => string | null;
type Part = { module: number; name: string; digest: string; mentions: string[] };
type Counted = { order: Set<string>; parts: Set<number>; isAnyTaken: boolean };
/** What loading one module does after some others: what runs, in this order, and every module that is loaded by it. */
type Load = { order: Set<string>; acting: number[]; modules: number[] };

/** The entries whose loads are through before another one begins, and what they loaded. */
type Before = { entries: string[]; modules: Set<number> };

/** Everything that any mention can lead to. */
const EVERYTHING = "import()";

export class WhatCounts {
  readonly #paths: string[];
  readonly #numbers = new Map<string, number>();
  readonly #facts: ModuleFacts[];
  readonly #leadsTo: LeadsTo;
  /** Where a name leads that leads to no module here. */
  readonly #leadsOut: (from: string, specifier: string) => string;
  readonly #parts: Part[] = [];
  readonly #functions: Map<string, number>[] = [];
  readonly #statements: number[][] = [];
  readonly #declared: Map<string, number[]>[] = [];
  readonly #others = new Map<string, number>();
  readonly #edges: (number[] | undefined)[] = [];
  /** Of each part whose mentions were followed: a digest of itself and of what each name in it leads to. */
  readonly #bound: string[] = [];
  readonly #loads: ({ own: number[]; all: string[] } | undefined)[] = [];
  /** For each module a number that it shares with the modules of its circle of imports, and how many share it. */
  readonly #circles: Int32Array;
  readonly #sizes = new Map<number, number>();
  readonly #acting: (number[] | undefined)[] = [];
  /** By the modules that are loaded before, and the one that is loaded. */
  readonly #loading = new Map<string, Load>();
  /** By the entries before the last one. */
  readonly #reached = new Map<string, Set<number>>();
  /** Names that change after their declaration, each with its module. */
  readonly #changing: Set<string>;

  constructor(modules: Map<string, ModuleFacts>, leadsTo: LeadsTo, leadsOut: (from: string, specifier: string) => string) {
    // In the order of their paths, so that parts side by side belong to one module and the same facts give the same key.
    this.#paths = [...modules.keys()].sort();
    this.#facts = this.#paths.map((path) => modules.get(path)!);
    this.#leadsTo = leadsTo;
    this.#leadsOut = leadsOut;
    this.#paths.forEach((path, module) => this.#numbers.set(path, module));
    this.#facts.forEach((facts, module) => {
      const byName = new Map<string, number>();
      for (const { name, digest, mentions } of facts.functions) byName.set(name, this.#parts.push({ module, name, digest, mentions }) - 1);
      const declared = new Map<string, number[]>();
      const statements = facts.statements.map(({ declares, digest, mentions }) => {
        const part = this.#parts.push({ module, name: declares.join() || `a statement of ${digest}`, digest, mentions }) - 1;
        for (const name of declares) declared.set(name, [...(declared.get(name) ?? []), part]);
        return part;
      });
      this.#functions.push(byName);
      this.#statements.push(statements);
      this.#declared.push(declared);
    });
    this.#changing = new Set(this.#facts.flatMap(({ changes }, module) => changes.map((name) => `${this.#paths[module]} ${name}`)));
    this.#circles = this.#findCircles();
    for (const circle of this.#circles) this.#sizes.set(circle, (this.#sizes.get(circle) ?? 0) + 1);
  }

  /** What counts for a test file: `entries` are loaded in this order, and `ran` has each module that was loaded, and its functions that ran. */
  #count(entries: string[], ran: Map<string, string[]>, places: Places): Counted {
    const counted = new Set<number>();
    const open: number[] = [];
    const count = (part: number) => {
      if (counted.has(part)) return;
      counted.add(part);
      open.push(part);
    };
    const loaded = new Set<number>();
    // The order of each load by itself is enough: what it finds loaded already follows from the loads before it.
    const order = new Set<string>();
    const nothing: Before = { entries: [], modules: new Set() };
    const load = (module: number, before = nothing) => {
      const { order: own, acting, modules } = this.#loadOf(module, before);
      order.add(`${this.#paths[module]}: ${[...own].join(", ")}`);
      for (const one of modules) loaded.add(one);
      for (const part of acting) count(part);
    };
    const loadPath = (path: string, before?: Before) => {
      const module = this.#numbers.get(path);
      if (module === undefined) order.add(path);
      else load(module, before);
    };
    let before = nothing;
    for (const [i, entry] of entries.entries()) {
      before = { entries: entries.slice(0, i), modules: new Set(loaded) };
      loadPath(entry, before);
    }
    const early = this.#everReached(before);
    const ranParts = new Set<number>();
    for (const [path, names] of ran) {
      const module = this.#numbers.get(path);
      for (const name of names) {
        const part = module === undefined ? undefined : this.#functions[module]!.get(name);
        if (part === undefined) count(this.#other(`gone ${path} ${name}`));
        else {
          ranParts.add(part);
          count(part);
        }
      }
    }
    const countWhole = (module: number) => {
      for (const part of [...this.#statements[module]!, ...this.#functions[module]!.values(), ...this.#everyName(module)]) count(part);
    };
    let isAnyTaken = false;
    const follow = () => {
      while (open.length) {
        const part = open.pop()!;
        const { module, mentions } = this.#parts[part]!;
        for (const next of this.#edgesOf(part)) count(next);
        if (module < 0) continue;
        for (const mention of mentions) {
          if (mention === PLACES) places = "all";
          else if (mention === EVERYTHING) isAnyTaken = true;
          else if (mention.startsWith("import(")) {
            const to = this.#leadsTo(this.#paths[module]!, mention.slice(7, -1));
            if (to !== null) loadPath(to, early.has(module) ? nothing : before);
          }
        }
      }
    };
    follow();
    for (const path of ran.keys()) {
      const module = this.#numbers.get(path);
      if (module === undefined) count(this.#other(`gone ${path}`));
      else if (!loaded.has(module)) {
        load(module);
        countWhole(module);
        follow();
      }
    }
    if (isAnyTaken) {
      count(this.#other("everything"));
      // What counts can load more, and a set gives what comes while one goes through it.
      for (const module of loaded) {
        countWhole(module);
        follow();
      }
    }
    for (const module of loaded) {
      const { isCommon, takenAs } = this.#facts[module]!;
      if (isCommon || takenAs.length) count(this.#other(`taken as ${this.#paths[module]} ${JSON.stringify([isCommon, takenAs])}`));
      if (places === "all" || places.includes(this.#paths[module]!)) count(this.#other(`every byte ${this.#paths[module]} ${this.#facts[module]!.text}`));
    }
    return { order, parts: counted, isAnyTaken };
  }

  /** The key of a test file: it changes where something that counts for it does. `places` says of which modules code took a piece of the text.
   *  `isAnyTaken` says that code which counts makes the name of a module in the run. */
  key(entries: string[], ran: Map<string, string[]>, places: Places): { key: string; isAnyTaken: boolean } {
    const { order, parts: counted, isAnyTaken } = this.#count(entries, ran, places);
    const hash = new Bun.CryptoHasher("sha256");
    hash.update(`${entries.join("\n")}\n\n`);
    // Which load comes first follows from code that counts, and from the entries.
    for (const one of [...order].sort()) hash.update(`${one}\n`);
    let last = -2;
    for (const part of [...counted].sort((a, b) => a - b)) {
      const { module } = this.#parts[part]!;
      if (module !== last && module >= 0) hash.update(`\n${this.#paths[module]}\n`);
      last = module;
      if (module >= 0) hash.update(`${this.#bound[part]}\n`);
    }
    // What is no part of a module gets its number when it is first met, so its order says nothing.
    const others = [...counted].filter((part) => this.#parts[part]!.module < 0).map((part) => this.#parts[part]!.digest);
    return { key: hash.update(`\n${others.sort().join("\n")}`).digest("hex"), isAnyTaken };
  }

  /** The same for a person: each part that counts, and its digest. */
  list(entries: string[], ran: Map<string, string[]>, places: Places): Map<string, string> {
    const { order, parts } = this.#count(entries, ran, places);
    const found = new Map([["the order in which modules are loaded", [...order].join(" ")]]);
    for (const part of parts) {
      found.set(this.#nameOf(part), this.#bound[part]!);
    }
    return found;
  }

  #nameOf(part: number): string {
    const { module, name } = this.#parts[part]!;
    return module < 0 ? name : `${this.#paths[module]} ${name}`;
  }

  /** Something that is no part of a module: a name of a package, a name that is nowhere. */
  #other(what: string): number {
    const known = this.#others.get(what);
    if (known !== undefined) return known;
    const made = this.#parts.push({ module: -1, name: what, digest: what, mentions: [] }) - 1;
    this.#others.set(what, made);
    return made;
  }

  /** What the code of these modules can load at some time, with them: what runs there can run before the last entry is loaded. */
  #everReached({ entries, modules }: Before): Set<number> {
    const key = entries.join("\n");
    const known = this.#reached.get(key);
    if (known) return known;
    const found = new Set(modules);
    this.#reached.set(key, found);
    for (const module of found) {
      const parts = [...this.#statements[module]!, ...this.#functions[module]!.values()].flatMap((part) => this.#parts[part]!.mentions);
      if (parts.includes(EVERYTHING)) for (const any of this.#facts.keys()) found.add(any);
      const later = parts.filter((mention) => mention.startsWith("import(")).map((mention) => this.#own(module, mention.slice(7, -1)) ?? -1);
      for (const to of [...this.#loadsOf(module).own, ...later]) if (to >= 0) found.add(to);
    }
    return found;
  }

  #loadOf(first: number, before: Before): Load {
    const key = [...before.entries, first].join("\n");
    const known = this.#loading.get(key);
    if (known) return known;
    const found: Load = { order: new Set(), acting: [], modules: [] };
    const entered = new Set<number>();
    /** The circles of which a module did something already. */
    const begun = new Set<number>();
    // Modules run in the order in which a walk over their imports leaves them.
    const way: { module: number; next: number; circles: number[] }[] = [];
    const enter = (module: number, around: number[]) => {
      if (entered.has(module) || before.modules.has(module)) return;
      entered.add(module);
      found.modules.push(module);
      const circle = this.#circles[module]!;
      way.push({ module, next: 0, circles: this.#sizes.get(circle)! > 1 && !around.includes(circle) ? [...around, circle] : around });
    };
    enter(first, []);
    while (way.length) {
      const at = way[way.length - 1]!;
      const { own, all } = this.#loadsOf(at.module);
      if (at.next < all.length) {
        const next = own[at.next]!;
        if (next < 0) found.order.add(all[at.next]!);
        else enter(next, at.circles);
        at.next++;
        continue;
      }
      way.pop();
      const acting = this.#actingIn(at.module);
      // A module runs after all that it imports, but not in a circle. What a module of the circle does can then meet names that are not set
      // yet: those of each module in the circle and below it that runs later. Where one runs before all that, its place says nothing.
      const isLate = at.circles.some((circle) => begun.has(circle));
      if (acting.length || isLate) found.order.add(isLate ? `${this.#paths[at.module]} late` : this.#paths[at.module]!);
      if (acting.length) begun.add(this.#circles[at.module]!);
      found.acting.push(...acting);
    }
    this.#loading.set(key, found);
    return found;
  }

  #loadsOf(module: number): { own: number[]; all: string[] } {
    const known = this.#loads[module];
    if (known) return known;
    const { loads } = this.#facts[module]!;
    const own = loads.map((specifier) => this.#numbers.get(this.#leadsTo(this.#paths[module]!, specifier) ?? "") ?? -1);
    return (this.#loads[module] = { own, all: loads.map((specifier, i) => (own[i]! < 0 ? this.#outOf(module, specifier) : specifier)) });
  }

  /** What loading this module does by itself. */
  #actingIn(module: number): number[] {
    const known = this.#acting[module];
    if (known) return known;
    const { statements, imports, exports, broken } = this.#facts[module]!;
    const found: number[] = [];
    statements.forEach(({ acts, takes }, i) => {
      // In a circle of imports a name can have no value yet when it is taken, and one that changes has another value later.
      const isOfThatMoment = () => takes.some((name) => this.#isInCircle(module, imports[name]!) || this.#isChanging(module, imports[name]!));
      if (acts || isOfThatMoment()) found.push(this.#statements[module]![i]!);
    });
    if (broken) found.push(this.#other(`broken ${this.#paths[module]} ${broken}`));
    // A name that the other module does not give, or gives twice, ends the load with an error, whether anything uses it or not.
    for (const given of [...Object.values(imports), ...Object.values(exports)]) {
      const to = "from" in given ? this.#own(module, given.from) : null;
      if (to === null || !("from" in given)) continue;
      const origins = this.#originsOf(to, given.name);
      if (origins.size !== 1) found.push(this.#other(`${this.#paths[to]} gives ${given.name} from ${[...origins].sort().join(" and ") || "nowhere"}`));
    }
    return (this.#acting[module] = found);
  }

  /** A name that leads to no module here, and where it leads: a new package can come before the one that it found. */
  #outOf(from: number, specifier: string): string {
    return `${specifier} at ${this.#leadsOut(this.#paths[from]!, specifier)}`;
  }

  #own(from: number, specifier: string): number | null {
    const to = this.#leadsTo(this.#paths[from]!, specifier);
    return to === null ? null : (this.#numbers.get(to) ?? null);
  }

  #isInCircle(module: number, { from }: Target): boolean {
    const to = this.#own(module, from);
    return to !== null && this.#circles[to] === this.#circles[module];
  }

  #isChanging(module: number, { from, name }: Target): boolean {
    const to = this.#own(module, from);
    return to !== null && [...this.#originsOf(to, name)].some((origin) => this.#changing.has(origin));
  }

  /** Where a name that the module exports comes from: nowhere, one place, or several, which the engine takes for an error. */
  #originsOf(module: number, name: string, way = new Set<string>()): Set<string> {
    const { imports, exports, stars, broken } = this.#facts[module]!;
    const step = `${this.#paths[module]} ${name}`;
    if (name === "*" || broken) return new Set([step]);
    // A name that only leads back to itself comes from nowhere.
    if (way.has(step)) return new Set();
    way.add(step);
    const behind = ({ from, name: theirs }: Target) => {
      const to = this.#own(module, from);
      // What a package gives is not known here: its files are asked about by their content.
      return to === null ? new Set([`${from} ${theirs}`]) : this.#originsOf(to, theirs, way);
    };
    if (Object.hasOwn(exports, name)) {
      const given = exports[name]!;
      if ("from" in given) return behind(given);
      if (Object.hasOwn(imports, given.local)) return behind(imports[given.local]!);
      // Bun leaves out an export of a name that the module does not have.
      return new Set(this.#declared[module]!.has(given.local) ? [`${this.#paths[module]} ${given.local}`] : []);
    }
    return new Set(name === "default" ? [] : stars.flatMap((from) => [...behind({ from, name })]));
  }

  /** The parts that a name of this module leads to. */
  #named(module: number, name: string): number[] {
    const here = this.#declared[module]!.get(name);
    if (here) return here;
    const { imports } = this.#facts[module]!;
    return Object.hasOwn(imports, name) ? this.#exported(module, imports[name]!) : [];
  }

  /** `way` has the names of modules that led here. */
  #exported(from: number, { from: specifier, name }: Target, way: string[] = []): number[] {
    const module = this.#own(from, specifier);
    if (module === null) return [this.#other(`of ${this.#outOf(from, specifier)}: ${name}`)];
    const step = `${this.#paths[module]} ${name}`;
    if (way.includes(step)) return [this.#other(`back to ${step}`)];
    way = [...way, step];
    if (name === "*") return this.#everyName(module, way);
    const { exports, stars } = this.#facts[module]!;
    if (Object.hasOwn(exports, name)) return this.#given(module, name, way);
    const found = stars.flatMap((star) => {
      const to = name === "default" ? null : this.#own(module, star);
      return to !== null && this.#originsOf(to, name).size ? this.#exported(module, { from: star, name }, way) : [];
    });
    return found.length ? [...new Set(found)] : [this.#other(`missing ${this.#paths[module]} ${name}`)];
  }

  /** What a module gives to one that takes it whole: each name and what it leads to. */
  #everyName(module: number, way: string[] = []): number[] {
    const { exports, stars } = this.#facts[module]!;
    const names = Object.keys(exports).sort().map((name) => ({ name, to: this.#given(module, name, way) }));
    const said = names.map(({ name, to }) => `${name}=${to.map((part) => this.#nameOf(part)).join("+")}`);
    return [
      this.#other(`names ${this.#paths[module]} ${said.join()}`),
      ...names.flatMap(({ to }) => to),
      ...stars.flatMap((star) => this.#exported(module, { from: star, name: "*" }, way)),
    ];
  }

  #given(module: number, name: string, way: string[]): number[] {
    const given = this.#facts[module]!.exports[name]!;
    return "from" in given ? this.#exported(module, given, way) : this.#named(module, given.local);
  }

  #edgesOf(part: number): number[] {
    const known = this.#edges[part];
    if (known) return known;
    const { module, digest, mentions } = this.#parts[part]!;
    const found = new Set<number>();
    const leads = [digest];
    if (module >= 0)
      for (const mention of mentions) {
        const to = this.#ledToBy(module, mention);
        // A name of the language, or one that is declared further in.
        if (!to.length) continue;
        leads.push(`${mention}=${to.map((one) => this.#nameOf(one)).join("+")}`);
        for (const one of to) found.add(one);
      }
    found.delete(part);
    this.#bound[part] = leads.length > 1 ? new Bun.CryptoHasher("sha256").update(leads.join("\n")).digest("base64url") : digest;
    return (this.#edges[part] = [...found]);
  }

  /** The parts that a mention in a module leads to. */
  #ledToBy(module: number, mention: string): number[] {
    if (mention === EVERYTHING || mention === PLACES) return [];
    if (mention.startsWith("import(")) return this.#exported(module, { from: mention.slice(7, -1), name: "*" });
    const dot = mention.indexOf(".");
    if (dot < 0) return this.#named(module, mention);
    const { imports } = this.#facts[module]!;
    const space = mention.slice(0, dot);
    return Object.hasOwn(imports, space) ? this.#exported(module, { from: imports[space]!.from, name: mention.slice(dot + 1) }) : [];
  }

  #findCircles(): Int32Array {
    const size = this.#facts.length;
    const [met, low, circle] = [new Int32Array(size).fill(-1), new Int32Array(size), new Int32Array(size).fill(-1)];
    const stack: number[] = [];
    let clock = 0;
    for (let first = 0; first < size; first++) {
      if (met[first] !== -1) continue;
      const way = [{ module: first, next: 0 }];
      while (way.length) {
        const at = way[way.length - 1]!;
        if (at.next === 0) {
          met[at.module] = low[at.module] = clock++;
          stack.push(at.module);
        }
        const { own } = this.#loadsOf(at.module);
        let isEntered = false;
        while (at.next < own.length) {
          const to = own[at.next++]!;
          if (to < 0) continue;
          if (met[to] === -1) {
            way.push({ module: to, next: 0 });
            isEntered = true;
            break;
          }
          if (circle[to] === -1) low[at.module] = Math.min(low[at.module]!, met[to]!);
        }
        if (isEntered) continue;
        if (at.next === 0) at.next = 1;
        way.pop();
        const before = way[way.length - 1];
        if (before) low[before.module] = Math.min(low[before.module]!, low[at.module]!);
        if (low[at.module] !== met[at.module]) continue;
        for (let one = stack.pop()!; ; one = stack.pop()!) {
          circle[one] = at.module;
          if (one === at.module) break;
        }
      }
    }
    return circle;
  }
}
