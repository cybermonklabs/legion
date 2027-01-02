#!/usr/bin/env bun
// A plug-in of `incremental-engine` for tests that `bun test` runs: one unit for each test file, and one `bun test` for all that run.
//
//   bun bun-test-plugin.ts [--in <dir>] [--memory <dir>] [--] [<argument of bun test>...] [<directory or file>...]
//
// A report that you ask for (`--reporter`) isn't written: it would hold only the files that ran. The store has what each test file said.
// `--in` is the directory in which `bun test` runs, and `--memory` one that is there again next time: it only makes the next run faster.
// The engine needs `--watch --accept plug-in`.
//
// `bun test` gets two preloads of this directory. They say to the recorder where each test file begins and ends, give Bun the modules of the
// project with a mark in each function, and say at the end which functions ran. A kept file rests on what those functions are and mention
// (`what-counts.ts`), on the content of every other file that it used, and on where imports lead.
import {
  existsSync,
  lstatSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  renameSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { availableParallelism, tmpdir } from "node:os";
import { dirname, join, relative, resolve } from "node:path";
import { deflateRawSync, inflateRawSync } from "node:zlib";
import { FACTS_VERSION } from "./module-facts";
import {
  aroundPackages,
  isModule,
  isTable,
  lookAroundPackages,
  Project,
  SETTINGS_OF_IMPORTS,
  type Table,
  type Used,
} from "./project";
import { MARKS_GLOBAL, markName, PLACES_GLOBAL, type Told } from "./told";

type Case = { name: string; ended: string };
type Request = { id: number; units: { unit: string }[] };
type Question =
  | { units: string | null }
  | { asks: string }
  | { may_keep: string }
  | { own: [kind: string, of: string] };
type Message = { answer?: { questions: Question[] }; run?: Request };

const ROOT = process.cwd();
const HERE = import.meta.dir;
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
const TEST_FILE = /[._](?:test|spec)\.(?:[cm]?[jt]s|[jt]sx)$/;
/** The engine gives out the first test files while it still decides about others, and nothing says which are the last. So they wait until the
 *  engine was silent for so long, and for twice its longest pause before. A file that comes later costs a second `bun test`, and no wrong result. */
const SILENT_MS = 400;

const args = process.argv.slice(2);
function take(name: string): string | null {
  const at = args.indexOf(name);
  return at < 0 ? null : (args.splice(at, 2)[1] ?? null);
}
const IN = resolve(ROOT, take("--in") ?? ".");
const MEMORY = take("--memory");
// Bun takes a `--` away that is the first argument.
const isFirst = args.length === process.argv.length - 2 && !args.includes("--");
if (args.length && !isFirst && args.shift() !== "--") {
  console.error(
    "usage: bun bun-test-plugin.ts [--in <directory>] [--memory <directory>] -- [<argument of bun test>...]"
  );
  process.exit(2);
}
/** The arguments of `bun test`, each flag with its value, and the places where the tests are looked for. */
const flags: string[][] = [];
const places: string[] = [];
for (let i = 0; i < args.length; i++) {
  const arg = args[i]!;
  if (!arg.startsWith("-")) places.push(arg);
  else if (WITH_VALUE.has(arg) && i + 1 < args.length) flags.push([arg, args[++i]!]);
  else flags.push([arg]);
}
function valuesOf(...names: string[]): string[] {
  return flags.flatMap(([flag = "", value]) => {
    const equals = flag.indexOf("=");
    if (equals > 0) return names.includes(flag.slice(0, equals)) ? [flag.slice(equals + 1)] : [];
    return value !== undefined && names.includes(flag) ? [value] : [];
  });
}
const nameOf = ([flag = ""]: string[]) => flag.replace(/=.*$/s, "");
// `bun test` reads the file of `--config=<file>` alone: it ignores `-c`, and behind a bare `--config` the next argument is a filter.
const SETTINGS = resolve(IN, valuesOf("--config").at(-1) ?? "bunfig.toml");

const PRELOAD = ["-r", "--preload", "--require", "--import"];
/** The settings of `bun test`: what stands under `[test]`, and all others. */
function settings(): { test: Table; others: Table } {
  let all: unknown;
  try {
    all = Bun.TOML.parse(readFileSync(SETTINGS, "utf8"));
  } catch {
    // No settings, or Bun says itself what is wrong with them.
  }
  const { test, ...others } = isTable(all) ? all : {};
  return { test: isTable(test) ? test : {}, others };
}
/** The names of the modules that `bun test` loads before each test file, in this order. */
function preloadNames(): string[] {
  return [settings().test.preload, valuesOf(...PRELOAD)]
    .flat()
    .filter((name) => typeof name === "string");
}
/** The same by their paths from the root. */
function preloads(): string[] {
  return preloadNames().flatMap((name) => {
    try {
      return [below(Bun.resolveSync(name, IN))];
    } catch {
      return [];
    }
  });
}

function send(message: unknown) {
  process.stdout.write(`${JSON.stringify(message)}\n`);
}

function below(path: string): string {
  return path.startsWith(`${ROOT}/`) ? path.slice(ROOT.length + 1) : path;
}

/** Each test file that `bun test` finds, by its path from the root. */
function testFiles(): string[] {
  const walk = (path: string): string[] => {
    const at = lstatSync(path, { throwIfNoEntry: false });
    if (!at?.isDirectory()) return at && TEST_FILE.test(path) ? [below(path)] : [];
    return readdirSync(path).flatMap((name) =>
      name === "node_modules" || name.startsWith(".") ? [] : walk(join(path, name))
    );
  };
  if (!places.length) return walk(IN).sort();
  const all: string[] = [];
  // A place that is no path is a part of the names that `bun test` takes.
  const found = places.flatMap((place) => {
    if (existsSync(resolve(IN, place))) return walk(resolve(IN, place));
    if (!all.length) all.push(...walk(IN));
    return all.filter((file) => file.includes(place));
  });
  return [...new Set(found)].sort();
}

const pack = (value: unknown) => deflateRawSync(JSON.stringify(value)).toString("base64url");
const unpack = (text: string) =>
  JSON.parse(inflateRawSync(Buffer.from(text, "base64url")).toString());

const project = new Project(ROOT, preloads(), MEMORY && join(MEMORY, "facts.json"));

function answerAll(questions: Question[]): unknown[] {
  let known: boolean | null = null;
  const isKnown = () => (known ??= project.look(testFiles()));
  return questions.map((question) => {
    if ("units" in question)
      return {
        value: question.units === null ? testFiles().map((unit) => ({ unit, asker: "bun" })) : [],
      };
    if ("asks" in question) return { value: { asks: [{ file: question.asks }], complete: false } };
    if ("may_keep" in question) return isKnownRun() ? "yes" : null;
    const [kind, of] = question.own;
    switch (kind) {
      case "project":
        // Only Bun knows all places where it looks for a module, so the engine has to ask each time where the imports lead.
        return isKnown() ? { answer: project.digest(), rests_on: project.rests() } : null;
      case "what counts": {
        const [unit, used]: [string, Used] = unpack(of);
        if (!isKnown()) return null;
        return {
          answer: project.key(unit, used).answer,
          rests_on: [{ own: ["project", ""] }],
          complete: true,
        };
      }
      case "packages": {
        const { answer, rests } = lookAroundPackages(ROOT, unpack(of));
        return { answer, rests_on: rests, complete: true };
      }
      case "flags":
        return { answer: flagsThatCount(), rests_on: [{ arguments: null }], complete: true };
      default:
        return null;
    }
  });
}

/** The directory in which `bun test` runs, and the flags that change how a test file ends. */
function flagsThatCount(): string {
  return JSON.stringify([
    relative(ROOT, IN),
    ...flags.filter((flag) => !SAYS_ONLY_HOW.includes(nameOf(flag))),
  ]);
}
function isKnownRun(): boolean {
  const { test, others } = settings();
  return (
    !process.env.BUN_OPTIONS &&
    flags.every((flag) => FLAGS.has(nameOf(flag)) && flag[0] !== "--config") &&
    Object.keys(test).every((name) => SETTINGS_OF_TESTS.has(name)) &&
    Object.keys(others).every((name) => name === "install")
  );
}

/** What the report of `bun test` says of each test file, by its path from the root. */
function read(report: string): Map<string, Case[]> {
  const files = new Map<string, Case[]>();
  const named: Record<string, string> = { lt: "<", gt: ">", quot: '"', apos: "'", amp: "&" };
  const text = (raw: string) =>
    raw.replace(
      /&(?:#x([0-9a-f]+)|#(\d+)|(\w+));/gi,
      (all, hex?: string, number?: string, name = "") =>
        hex
          ? String.fromCodePoint(Number.parseInt(hex, 16))
          : number
            ? String.fromCodePoint(Number(number))
            : (named[name.toLowerCase()] ?? all)
    );
  for (const [, attributes = "", , body = ""] of report.matchAll(
    /<testcase\b([^>]*?)(\/>|>([\s\S]*?)<\/testcase>)/g
  )) {
    const of = Object.fromEntries(
      [...attributes.matchAll(/(\w+)="([^"]*)"/g)].map(([, key, value]) => [key, text(value!)])
    );
    const unit = below(resolve(IN, of.file ?? ""));
    const ended = /<(?:failure|error)\b/.test(body)
      ? "fail"
      : /<skipped message="TODO"/.test(body)
        ? "todo"
        : /<skipped\b/.test(body)
          ? "skip"
          : "pass";
    files.set(unit, [
      ...(files.get(unit) ?? []),
      { name: `${of.classname ? `${of.classname} > ` : ""}${of.name}`, ended },
    ]);
  }
  return files;
}

/** What the files of one run held, for those that no marks tell of. */
class Contents {
  readonly #began: number;
  readonly #known = new Map<string, string | false | null>();
  constructor(began: number) {
    this.#began = began;
  }

  /** What the engine answers for this file, if nobody changed it since the run began; else null. */
  of(path: string): string | false | null {
    const known = this.#known.get(path);
    if (known !== undefined) return known;
    let content: string | false | null = null;
    const before = lstatSync(path, { throwIfNoEntry: false });
    if (!before) content = false;
    else if (before.isFile() && before.ctimeMs < this.#began) {
      const digest = new Bun.CryptoHasher("sha256").update(readFileSync(path)).digest("hex");
      if (lstatSync(path, { throwIfNoEntry: false })?.ctimeMs === before.ctimeMs)
        content = digest + (before.mode & 0o100 ? " x" : "");
    }
    this.#known.set(path, content);
    return content;
  }

  asked(path: string): unknown {
    const content = this.of(path);
    return content === null ? { file: below(path) } : [{ file: below(path) }, content];
  }
}

/** The directories that say where an import of a package leads, from the modules of packages among these. */
function placesOf(files: Iterable<string>): string[] {
  return aroundPackages(
    ROOT,
    [...files].filter((path) => path.split("/").includes("node_modules"))
  );
}
function packages(dirs: string[]): unknown[] {
  return dirs.length
    ? [[{ own: ["packages", pack(dirs)] }, lookAroundPackages(ROOT, dirs).answer]]
    : [];
}

/** Where Bun looks for the settings of these modules. It keeps what it read, so the recorder sees that only for
 *  the first test file of a process. */
function settingsAbove(modules: Iterable<string>): string[] {
  const dirs = new Set<string>();
  for (const path of modules) {
    for (let dir = dirname(path); dir !== dirname(dir) && !dirs.has(dir); dir = dirname(dir)) {
      dirs.add(dir);
      if (dir === ROOT || dir.endsWith("/node_modules")) break;
    }
  }
  return [...dirs]
    .filter((dir) => !dir.endsWith("/node_modules"))
    .flatMap((dir) => SETTINGS_OF_IMPORTS.map((name) => join(dir, name)));
}

/** Writes the output of `bun test` on, without the marks in the lines of the program that Bun shows. Gives the test files, as Bun names them,
 *  that had an error outside of every test: the report of `bun test` says nothing of it. */
async function say(output: ReadableStream<Uint8Array>): Promise<Set<string>> {
  const erred = new Set<string>();
  let file = "";
  const write = (lines: string) => {
    for (const line of Bun.stripANSI(lines).split("\n")) {
      if (line.endsWith(":") && TEST_FILE.test(line.slice(0, -1))) file = line.slice(0, -1);
      else if (line.startsWith("# Unhandled error between tests")) erred.add(file);
    }
    // `process.stderr.write` would leave the pipe such that it refuses the engine's lines while it is full.
    console.error(lines.replace(mark, ""));
  };
  const mark = new RegExp(`${MARKS_GLOBAL}\\[\\d+\\]\\[\\d+\\]=1[;,]|${PLACES_GLOBAL}(?=\\()`, "g");
  const text = new TextDecoder();
  let rest = "";
  for await (const bytes of output) {
    rest += text.decode(bytes, { stream: true });
    const end = rest.lastIndexOf("\n");
    if (end >= 0) write(rest.slice(0, end));
    rest = rest.slice(end + 1);
  }
  if (rest) write(rest);
  return erred;
}

/** How long each test file took, as `bun test --timings` reads and writes it: the slowest start first. Before its first test file a worker
 *  looks at that one where no mark can say whose look it is, so an edit of it starts all others of that worker: the quickest go there. */
class Times {
  readonly #store = MEMORY && join(MEMORY, "times.json");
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
  flags(to: string, units: string[], workers: number): string[] {
    if (!this.#store || valuesOf("--timings").length) return [];
    const { files } = this.#read(this.#store);
    const own = units.map((unit) => relative(IN, join(ROOT, unit))).filter((file) => file in files);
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
const times = new Times();

/** The flags of this run, and the variables. Bun loads the preloads of its settings first, so these go without them, and ours comes before
 *  all. Where the settings shuffle, Bun shuffles the files too, and then has no ear for how long each took. So there are two settings: what
 *  `--config` names says how the files are handed out, and the workers obey this variable alone, which `begin.ts` takes back. With one file
 *  or one worker Bun starts no worker and hands nothing out: what `--config` names shuffles the tests then. */
function start(
  scratch: string,
  hasWorkers: boolean
): { flags: string[]; variables: Record<string, string> } {
  const { test, others } = settings();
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
  const rest = flags.filter((flag) => !own.has(nameOf(flag)));
  const loads = [join(HERE, "begin.ts"), ...preloadNames(), join(HERE, "end.ts")].flatMap(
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

const running = new Set<Bun.Subprocess>();

async function run(id: number, units: string[]) {
  const scratch = mkdtempSync(join(tmpdir(), "bun-test-"));
  mkdirSync(join(scratch, "told"));
  const report = join(scratch, "report.xml");
  // The clock of a file system can lag behind by one tick.
  const contents = new Contents(Date.now() - 20);
  project.look(testFiles());
  const marked = project.writeMarked(units, join(scratch, "marked"));
  const umask = process.umask();
  const parallel = flags.filter((flag) => nameOf(flag) === "--parallel").length;
  const workers =
    Number(valuesOf("--parallel").at(-1)) ||
    Math.min(parallel ? Infinity : 4, availableParallelism());
  const { flags: given, variables } = start(scratch, workers > 1 && units.length > 1);
  const command = ["bun", "test", ...given, `--parallel=${workers}`];
  command.push(
    ...times.flags(join(scratch, "times.json"), units, workers),
    "--reporter=junit",
    `--reporter-outfile=${report}`,
    ...units.map((unit) => `./${relative(IN, join(ROOT, unit))}`)
  );
  const child = Bun.spawn(command, {
    cwd: IN,
    stdin: "ignore",
    stdout: "pipe",
    stderr: "pipe",
    // A shell would name the directory in PWD. Bun keeps what it made of a module for the next process, and doesn't ask a plug-in then.
    env: {
      ...process.env,
      ...variables,
      PWD: IN,
      INCREMENTAL_BUN_ROOT: ROOT,
      INCREMENTAL_BUN_SCRATCH: scratch,
      INCREMENTAL_BUN_UMASK: String(umask),
      BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0",
    },
  });
  running.add(child);
  const [code, , erred] = await Promise.all([child.exited, say(child.stdout), say(child.stderr)]);
  running.delete(child);
  times.keep(join(scratch, "times.json"));
  const results = existsSync(report)
    ? read(readFileSync(report, "utf8"))
    : new Map<string, Case[]>();
  const all = units.map((unit) => {
    const at = join(scratch, "told", markName(unit));
    const said: Told | null = existsSync(at) ? JSON.parse(readFileSync(at, "utf8")) : null;
    const loaded = new Set((said?.modules ?? []).filter((path) => path.startsWith("/")));
    const ran = new Map(
      (said?.ran ?? []).map(([module, functions]) => [
        marked[module]!.path,
        functions.map((at) => marked[module]!.facts.functions[at]!.name),
      ])
    );
    for (const path of ran.keys()) loaded.add(join(ROOT, path));
    // With a question mark in its name, a module was loaded once more, and no import shows that.
    const own = [...loaded]
      .map(below)
      .filter((path) => isModule(path) || path.includes("?"))
      .sort();
    const used: Used = {
      ran: own.map((path) => [path, ran.get(path) ?? null]),
      places:
        typeof said?.places === "object"
          ? said.places
              .map(below)
              .filter((path) => ran.has(path))
              .sort()
          : "all",
    };
    // The marks tell what of a module counts. Of everything else, the content does.
    const files = new Set(
      [...loaded].filter((path) => !ran.has(below(path))).concat(settingsAbove(loaded), SETTINGS)
    );
    return { unit, said, cases: results.get(unit), files, used };
  });
  const told = all.filter(({ said }) => said);
  const failed = new Set(
    all
      .filter(
        ({ unit, said, cases = [] }) =>
          cases.some(({ ended }) => ended === "fail") ||
          erred.has(relative(IN, join(ROOT, unit))) ||
          (!said && code !== 0)
      )
      .map(({ unit }) => unit)
  );
  // `bun test` failed, and nothing above says where.
  if (code !== 0 && !failed.size) for (const unit of units) failed.add(unit);
  // What every test file had is one list, which the engine reads once.
  const common = new Set(
    [...(told[0]?.files ?? [])].filter(
      (path) => contents.of(path) !== null && told.every(({ files }) => files.has(path))
    )
  );
  const inEach = new Set(placesOf(common));
  if (told.length)
    send({
      shared: {
        name: `modules of ${id}`,
        asked: [...[...common].map((path) => contents.asked(path)), ...packages([...inEach])],
      },
    });
  for (const { unit, said, cases = [], files, used } of all) {
    const { answer, unknown } = project.key(unit, used);
    const counts = [{ own: ["what counts", pack([unit, used])] }, answer];
    send({
      ran: {
        unit,
        ended: failed.has(unit) ? "failed" : "done",
        outputs: {
          // Where the project shuffles its tests, each run has another order, and the same result has to be the same text.
          report: {
            text: cases
              .map(({ name, ended }) => `(${ended}) ${name.replaceAll("\n", "\\n")}\n`)
              .sort()
              .join(""),
          },
        },
        asked: [
          counts,
          [{ own: ["flags", ""] }, flagsThatCount()],
          ...packages(placesOf(files).filter((dir) => !inEach.has(dir))),
          ...[...files].filter((path) => !common.has(path)).map((path) => contents.asked(path)),
        ],
        shared: said ? [`modules of ${id}`] : [],
        parts: [
          { files: [scratch], asked: [counts] },
          // The version of this plug-in stands for its own modules.
          {
            files: [
              "begin.ts",
              "end.ts",
              "hear.ts",
              "told.ts",
              "package.json",
              "tsconfig.json",
            ].map((name) => join(HERE, name)),
            asked: [],
          },
        ],
        complete: said ? (unknown ?? true) : "the test file said nothing of its modules",
      },
    });
  }
  rmSync(scratch, { recursive: true, force: true });
}

const waiting: Request[] = [];
/** When the engine or this program said something last, and the longest pause between an answer of ours and the engine's next word. */
let spoke = performance.now();
let pause = 0;
let isBusy = false;
/** Runs all that waits in one `bun test`. */
async function work() {
  if (isBusy) return;
  isBusy = true;
  while (waiting.length) {
    while (performance.now() - spoke < Math.max(SILENT_MS, Math.min(2 * pause, 10 * SILENT_MS)))
      await Bun.sleep(SILENT_MS / 4);
    const requests = waiting.splice(0);
    await run(
      requests[0]!.id,
      requests.flatMap(({ units }) => units.map(({ unit }) => unit))
    );
    for (const { id } of requests) send({ done: id });
  }
  isBusy = false;
}

send({ plugin: { speaks: 3, takes: 8, name: "bun-test", version: `5 ${FACTS_VERSION}` } });
for await (const line of console) {
  if (!line.trim()) continue;
  const message: Message = JSON.parse(line);
  if (!running.size) pause = Math.max(pause, performance.now() - spoke);
  if (message.answer) send({ answers: answerAll(message.answer.questions) });
  spoke = performance.now();
  if (message.run) {
    waiting.push(message.run);
    void work();
  }
}
// The engine is gone: end what runs.
for (const child of running) child.kill("SIGKILL");
process.exit(0);
