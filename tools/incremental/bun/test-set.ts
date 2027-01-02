// One way in which a project runs `bun test`: a directory, flags with the settings, and the places where the tests are.
import {
  existsSync,
  lstatSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  renameSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { availableParallelism } from "node:os";
import { dirname, join, relative, resolve } from "node:path";
import { isTable, Project, type Sources, type Table } from "./project";
import { below, markName, unitOf } from "./told";

/** The flags of `bun test` whose value is an argument of its own where no `=` joins them. `--parallel` takes its number only behind a `=`. */
const WITH_VALUE = new Set([
  "--timeout",
  "--rerun-each",
  "--retry",
  "--seed",
  "--coverage-reporter",
  "--coverage-dir",
  "-t",
  "--test-name-pattern",
  "--reporter",
  "--reporter-outfile",
  "--max-concurrency",
  "--path-ignore-patterns",
  "--shard",
  "--timings",
  "-r",
  "--preload",
  "--require",
  "--import",
  "-d",
  "--define",
  "-l",
  "--loader",
  "--conditions",
  "--tsconfig-override",
  "--env-file",
  "--cwd",
  "--parallel-delay",
]);
/** These don't change how a test file ends. */
const SAYS_ONLY_HOW = [
  "--parallel",
  "--parallel-delay",
  "--timings",
  "--dots",
  "--only-failures",
  "--reporter",
  "--reporter-outfile",
];
/** With any other flag, or other settings of `bun test`, nothing is kept: Bun can then read a module in another way than this plug-in takes it to. */
const FLAGS = new Set([
  ...SAYS_ONLY_HOW,
  "--timeout",
  "--rerun-each",
  "--retry",
  "--seed",
  "--randomize",
  "--concurrent",
  "--max-concurrency",
  "--todo",
  "--only",
  "--pass-with-no-tests",
  "--isolate",
  "-t",
  "--test-name-pattern",
  "-r",
  "--preload",
  "--require",
  "--import",
  "--env-file",
  "--config",
]);
const SETTINGS_OF_TESTS = new Set([
  "preload",
  "randomize",
  "seed",
  "timeout",
  "retry",
  "rerunEach",
  "onlyFailures",
  "concurrentTestGlob",
]);
/** With these, `bun test` leaves out some of the files that it is given. */
const LEAVE_OUT = new Set(["--bail", "--changed", "--path-ignore-patterns", "--shard"]);
export const TEST_FILE = /[._](?:test|spec)\.(?:[cm]?[jt]s|[jt]sx)$/;
const HERE = import.meta.dir;
const PRELOAD = ["-r", "--preload", "--require", "--import"];
const nameOf = ([flag = ""]: string[]) => flag.replace(/=.*$/s, "");

/** What somebody gives for a set. `args` are the arguments of `bun test`. A name keeps the results of this set apart from those of another one. */
export type Given = { name: string; in: string; args: string[] };

export class TestSet {
  readonly name: string;
  /** The directory in which `bun test` runs. */
  readonly in: string;
  readonly project: Project;
  readonly times: Times;
  readonly workers: number;
  readonly settingsFile: string;
  readonly #root: string;
  /** Each flag with its value. */
  readonly #flags: string[][] = [];
  readonly #places: string[] = [];

  constructor(root: string, given: Given, memory: string | null, sources: Sources) {
    this.#root = root;
    this.name = given.name;
    this.in = resolve(root, given.in);
    const { args } = given;
    for (let i = 0; i < args.length; i++) {
      const arg = args[i]!;
      if (!arg.startsWith("-")) this.#places.push(arg);
      else if (WITH_VALUE.has(arg) && i + 1 < args.length) this.#flags.push([arg, args[++i]!]);
      else this.#flags.push([arg]);
    }
    // `bun test` reads the file of `--config=<file>` alone: it ignores `-c`, and behind a bare `--config` the next argument is a filter.
    this.settingsFile = resolve(this.in, this.#valuesOf("--config").at(-1) ?? "bunfig.toml");
    const parallel = this.#flags.filter((flag) => nameOf(flag) === "--parallel").length;
    this.workers =
      Number(this.#valuesOf("--parallel").at(-1)) ||
      Math.min(parallel ? Infinity : 4, availableParallelism());
    const timesOf = `times${this.name && `.${markName(this.name)}`}.json`;
    this.times = new Times(
      this.#valuesOf("--timings").length || !memory ? null : join(memory, timesOf)
    );
    this.project = new Project(root, this.#preloads(), sources);
  }

  /** A flag with which `bun test` leaves out some of these test files. */
  leavesOut(): string | undefined {
    return this.#flags.map(nameOf).find((flag) => LEAVE_OUT.has(flag));
  }

  /** The name of the unit of a test file, and the path from the root that a unit's name holds. */
  unit(path: string): string {
    return unitOf(this.#root, this.name, path);
  }
  path(unit: string): string {
    return this.name ? unit.slice(this.name.length + 1) : unit;
  }

  #valuesOf(...names: string[]): string[] {
    return this.#flags.flatMap(([flag = "", value]) => {
      const equals = flag.indexOf("=");
      if (equals > 0) return names.includes(flag.slice(0, equals)) ? [flag.slice(equals + 1)] : [];
      return value !== undefined && names.includes(flag) ? [value] : [];
    });
  }
  /** The settings of `bun test`: what stands under `[test]`, and all others. */
  #settings(): { test: Table; others: Table } {
    let all: unknown;
    try {
      all = Bun.TOML.parse(readFileSync(this.settingsFile, "utf8"));
    } catch {
      // No settings, or Bun says itself what is wrong with them.
    }
    const { test, ...others } = isTable(all) ? all : {};
    return { test: isTable(test) ? test : {}, others };
  }
  /** The names of the modules that `bun test` loads before each test file, in this order. */
  #preloadNames(): string[] {
    return [this.#settings().test.preload, this.#valuesOf(...PRELOAD)]
      .flat()
      .filter((name) => typeof name === "string");
  }
  /** The same by their paths from the root. */
  #preloads(): string[] {
    return this.#preloadNames().flatMap((name) => {
      try {
        return [below(this.#root, Bun.resolveSync(name, this.in))];
      } catch {
        return [];
      }
    });
  }

  /** Each test file that `bun test` finds, by its path from the root. */
  files(): string[] {
    const walk = (path: string): string[] => {
      const at = lstatSync(path, { throwIfNoEntry: false });
      if (!at?.isDirectory()) return at && TEST_FILE.test(path) ? [below(this.#root, path)] : [];
      return readdirSync(path).flatMap((name) =>
        name === "node_modules" || name.startsWith(".") ? [] : walk(join(path, name))
      );
    };
    if (!this.#places.length) return walk(this.in).sort();
    const all: string[] = [];
    // A place that is no path is a part of the names that `bun test` takes.
    const found = this.#places.flatMap((place) => {
      const path = resolve(this.in, place);
      // What begins as a path names a file to Bun, whatever the file is called.
      if (/^\.{0,2}\//.test(place) && statSync(path, { throwIfNoEntry: false })?.isFile())
        return [below(this.#root, path)];
      if (existsSync(path)) return walk(path);
      if (!all.length) all.push(...walk(this.in));
      return all.filter((file) => file.includes(place));
    });
    return [...new Set(found)].sort();
  }

  /** Whether `bun test` is content where it finds no test file. */
  get mayBeEmpty(): boolean {
    return this.#flags.some((flag) => nameOf(flag) === "--pass-with-no-tests");
  }

  /** The directory in which `bun test` runs, and the flags that change how a test file ends. */
  flagsThatCount(): string {
    return JSON.stringify([
      relative(this.#root, this.in),
      ...this.#flags.filter((flag) => !SAYS_ONLY_HOW.includes(nameOf(flag))),
    ]);
  }
  isKnownRun(): boolean {
    const { test, others } = this.#settings();
    return (
      !process.env.BUN_OPTIONS &&
      this.#flags.every((flag) => FLAGS.has(nameOf(flag)) && flag[0] !== "--config") &&
      Object.keys(test).every((name) => SETTINGS_OF_TESTS.has(name)) &&
      Object.keys(others).every((name) => name === "install")
    );
  }

  /** The flags of this run, and the variables. Bun loads the preloads of its settings first, so these go without them, and ours comes before
   *  all. Where the settings shuffle, Bun shuffles the files too, and then has no ear for how long each took. So there are two settings: what
   *  `--config` names says how the files are handed out, and the workers obey this variable alone, which `begin.ts` takes back. With one file
   *  or one worker Bun starts no worker and hands nothing out: what `--config` names shuffles the tests then. */
  start(
    scratch: string,
    hasWorkers: boolean
  ): { flags: string[]; variables: Record<string, string> } {
    const { test, others } = this.#settings();
    const { preload, ...kept } = test;
    // Bun refuses a seed where nothing shuffles.
    const { seed, ...unseeded } = kept;
    const isTaken = preload !== undefined || kept.randomize === true;
    const write = (name: string, settings: object) => {
      const to = join(scratch, name);
      writeFileSync(to, Bun.TOML.stringify({ ...others, test: settings }) ?? "");
      return to;
    };
    const own = new Set([
      ...PRELOAD,
      "--parallel",
      "--reporter",
      "--reporter-outfile",
      ...(isTaken ? ["--config"] : []),
    ]);
    const rest = this.#flags.filter((flag) => !own.has(nameOf(flag)));
    const loads = [join(HERE, "begin.ts"), ...this.#preloadNames(), join(HERE, "end.ts")].flatMap(
      (name) => ["--preload", name]
    );
    if (!isTaken) return { flags: [...rest.flat(), ...loads], variables: {} };
    const options = process.env.BUN_OPTIONS ?? "";
    const variables = {
      BUN_OPTIONS: `${options} "--config=${write("workers.toml", kept)}"`.trim(),
      INCREMENTAL_BUN_OPTIONS: options,
    };
    return {
      flags: [
        ...rest.flat(),
        `--config=${write("files.toml", hasWorkers ? { ...unseeded, randomize: false } : kept)}`,
        ...loads,
      ],
      variables,
    };
  }
}

/** How long each test file took, as `bun test --timings` reads and writes it: the slowest start first. Before its first test file a worker
 *  looks at that one where no mark can say whose look it is, so an edit of it starts all others of that worker: the quickest go there. */
class Times {
  readonly #store: string | null;
  constructor(store: string | null) {
    this.#store = store;
  }
  #read(path: string | null): { files: Record<string, number> } {
    try {
      const { files }: { files?: Record<string, number> } = JSON.parse(
        readFileSync(path ?? "", "utf8")
      );
      return { files: files ?? {} };
    } catch {
      return { files: {} };
    }
  }
  /** `names` are the test files as Bun names them. */
  flags(to: string, names: string[], workers: number): string[] {
    if (!this.#store) return [];
    const { files } = this.#read(this.#store);
    const own = names.filter((file) => file in files);
    const isMuch = own.length > 2 * workers;
    if (isMuch)
      for (const file of own.sort((a, b) => files[a]! - files[b]!).slice(0, workers))
        files[file] = Number.MAX_SAFE_INTEGER;
    writeFileSync(to, JSON.stringify({ version: 1, files }));
    return [`--timings=${to}`, "--update-timings", ...(isMuch ? ["--parallel-delay=0"] : [])];
  }
  keep(from: string) {
    if (!this.#store || !existsSync(from)) return;
    try {
      mkdirSync(dirname(this.#store), { recursive: true });
      const made = `${this.#store}.${process.pid}`;
      writeFileSync(
        made,
        JSON.stringify({
          version: 1,
          files: { ...this.#read(this.#store).files, ...this.#read(from).files },
        })
      );
      renameSync(made, this.#store);
    } catch {
      // The next run starts them in another order.
    }
  }
}
