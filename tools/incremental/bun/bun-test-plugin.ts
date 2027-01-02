#!/usr/bin/env bun
// A plug-in of `incremental-engine` for tests that `bun test` runs: one unit for each test file, and one `bun test` for all that run.
//
//   bun bun-test-plugin.ts [--in <dir>] [--memory <dir>] [--] [<argument of bun test>...] [<directory or file>...]
//   bun bun-test-plugin.ts --sets <file> [--memory <dir>]
//
// A report that you ask for (`--reporter`) isn't written: it would hold only the files that ran. The store has what each test file said.
// `--in` is the directory in which `bun test` runs, and `--memory` one that is there again next time: it only makes the next run faster.
// `--sets` names a JSON file with several such runs: `[{"name": "web", "in": "packages/web", "args": ["--timeout", "60000", "src"]}]`.
// The engine needs `--watch --accept plug-in`.
//
// `bun test` gets two preloads of this directory. They say to the recorder where each test file begins and ends, give Bun the modules of the
// project with a mark in each function, and say at the end which functions ran. A kept file rests on what those functions are and mention
// (`what-counts.ts`), on the content of every other file that it used, and on where imports lead.
import { existsSync, lstatSync, mkdirSync, mkdtempSync, readFileSync, rmSync } from "node:fs";
import { availableParallelism, tmpdir } from "node:os";
import { dirname, join, relative, resolve } from "node:path";
import { deflateRawSync, inflateRawSync } from "node:zlib";
import { FACTS_VERSION } from "./module-facts";
import {
  aroundPackages,
  isModule,
  isTable,
  lookAroundPackages,
  SETTINGS_OF_IMPORTS,
  Sources,
  type Used,
} from "./project";
import { type Given, TEST_FILE, TestSet } from "./test-set";
import { below, MARKS_GLOBAL, markName, PLACES_GLOBAL, type Told } from "./told";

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
/** The engine gives out the first test files while it still decides about others, and nothing says which are the last, except where all came. So
 *  they wait until the engine was silent for so long, and for twice its longest pause before. A file that comes later costs a second `bun test`,
 *  and no wrong result. */
const SILENT_MS = 400;

const args = process.argv.slice(2);
function take(name: string): string | null {
  const at = args.indexOf(name);
  return at < 0 ? null : (args.splice(at, 2)[1] ?? null);
}
const running = new Set<Bun.Subprocess>();
/** Ends this program with all that it runs. The engine then knows that no more results come. */
function end(code: number): never {
  for (const child of running) child.kill("SIGKILL");
  process.exit(code);
}
function stop(why: unknown): never {
  console.error(why);
  end(2);
}
/** The sets that this file names. The engine and a reader find a set by its name, so each has one of its own. */
function setsIn(file: string): Given[] {
  let all: unknown;
  try {
    all = JSON.parse(readFileSync(file, "utf8"));
  } catch (error) {
    stop(`--sets ${file}: ${error}`);
  }
  const names = new Set<string>();
  return (Array.isArray(all) ? all : [null]).map((one: unknown, at) => {
    const { name, in: dir, args } = isTable(one) ? one : {};
    if (typeof name !== "string" || !/^[\w.@+/-]+$/.test(name) || names.has(name))
      stop(
        `--sets ${file}: set ${at} needs a "name" that no other has, of letters, digits and _ . @ + / -`
      );
    if (
      typeof dir !== "string" ||
      !Array.isArray(args) ||
      !args.every((arg) => typeof arg === "string")
    )
      stop(`--sets ${file}: ${name} needs a directory "in" and a list "args" of texts`);
    names.add(name);
    return { name, in: dir, args };
  });
}
const SETS = take("--sets");
const IN = take("--in");
const MEMORY = take("--memory");
// Bun takes a `--` away that is the first argument.
const isFirst = args.length === process.argv.length - 2 && !args.includes("--");
if ((args.length && !isFirst && args.shift() !== "--") || (SETS && (IN || args.length)))
  stop(
    `usage: bun bun-test-plugin.ts [--in <directory>] [--memory <directory>] -- [<argument of bun test>...]
       bun bun-test-plugin.ts --sets <file> [--memory <directory>]`
  );
const sources = new Sources(ROOT, MEMORY && join(MEMORY, "facts.json"));
const sets = (SETS ? setsIn(SETS) : [{ name: "", in: IN ?? ".", args }]).map(
  (given) => new TestSet(ROOT, given, MEMORY, sources)
);
/** The set of this name, or of the unit of this name. */
const setOf = (name: string) => sets.find((set) => set.name === (SETS ? name.split(":")[0] : ""));

function send(message: unknown) {
  process.stdout.write(`${JSON.stringify(message)}\n`);
}

const pack = (value: unknown) => deflateRawSync(JSON.stringify(value)).toString("base64url");
const unpack = (text: string) =>
  JSON.parse(inflateRawSync(Buffer.from(text, "base64url")).toString());

function answerAll(questions: Question[]): unknown[] {
  const known = new Map<TestSet, boolean>();
  const isKnown = (set: TestSet) => {
    const is = known.get(set) ?? set.project.look(set.files());
    known.set(set, is);
    return is;
  };
  const answers = questions.map((question) => {
    if ("units" in question) {
      if (question.units !== null) return { value: [] };
      const value = sets.flatMap((set) =>
        set.files().map((path) => ({ unit: set.unit(path), asker: "bun" }))
      );
      listed = value.length;
      return { value };
    }
    if ("asks" in question) {
      const file = setOf(question.asks)?.path(question.asks) ?? question.asks;
      return { value: { asks: [{ file }], complete: false } };
    }
    if ("may_keep" in question) return setOf(question.may_keep)?.isKnownRun() ? "yes" : null;
    const [kind, of] = question.own;
    switch (kind) {
      case "project": {
        const set = setOf(of);
        // Only Bun knows all places where it looks for a module, so the engine has to ask each time where the imports lead.
        return set && isKnown(set)
          ? { answer: set.project.digest(), rests_on: set.project.rests() }
          : null;
      }
      case "what counts": {
        const [unit, used]: [string, Used] = unpack(of);
        const set = setOf(unit);
        if (!set || !isKnown(set)) return null;
        return {
          answer: set.project.key(set.path(unit), used).answer,
          rests_on: [{ own: ["project", set.name] }],
          complete: true,
        };
      }
      case "packages": {
        const { answer, rests } = lookAroundPackages(ROOT, unpack(of));
        return { answer, rests_on: rests, complete: true };
      }
      case "flags": {
        const set = setOf(of);
        if (!set) return null;
        const file = SETS ? [{ file: below(ROOT, resolve(SETS)) }] : [];
        return {
          answer: set.flagsThatCount(),
          rests_on: [{ arguments: null }, ...file],
          complete: true,
        };
      }
      default:
        return null;
    }
  });
  sources.save();
  return answers;
}

/** What the report of `bun test` says of each test file, by its path from the root. */
function read(report: string, dir: string): Map<string, Case[]> {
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
  // The suites around a test: its file, and each `describe`. Its own attribute names them from the inside out, and `bun test` the other way.
  const around: string[] = [];
  for (const [tag, suite, attributes = "", , body = ""] of report.matchAll(
    /<\/?testsuite\b([^>]*)>|<testcase\b([^>]*?)(\/>|>([\s\S]*?)<\/testcase>)/g
  )) {
    const of = Object.fromEntries(
      [...(suite ?? attributes).matchAll(/(\w+)="([^"]*)"/g)].map(([, key, value]) => [
        key,
        text(value!),
      ])
    );
    if (suite !== undefined) {
      if (tag.startsWith("</")) around.pop();
      else if (!suite.endsWith("/")) around.push(of.name ?? "");
      continue;
    }
    const path = below(ROOT, resolve(dir, of.file ?? ""));
    const ended = /<(?:failure|error)\b/.test(body)
      ? "fail"
      : /<skipped message="TODO"/.test(body)
        ? "todo"
        : /<skipped\b/.test(body)
          ? "skip"
          : "pass";
    files.set(path, [
      ...(files.get(path) ?? []),
      { name: [...around.slice(1), of.name].join(" > "), ended },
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
    return content === null ? { file: below(ROOT, path) } : [{ file: below(ROOT, path) }, content];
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
async function say(
  output: ReadableStream<Uint8Array>,
  show: (lines: string) => void
): Promise<Set<string>> {
  const erred = new Set<string>();
  let file = "";
  const write = (lines: string) => {
    for (const line of Bun.stripANSI(lines).split("\n")) {
      if (line.endsWith(":") && TEST_FILE.test(line.slice(0, -1))) file = line.slice(0, -1);
      else if (line.startsWith("# Unhandled error between tests")) erred.add(file);
    }
    show(lines.replace(mark, ""));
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

/** Runs these test files of a set, which are named by their paths from the root. */
async function run(id: number, set: TestSet, paths: string[]) {
  const scratch = mkdtempSync(join(tmpdir(), "bun-test-"));
  mkdirSync(join(scratch, "told"));
  const report = join(scratch, "report.xml");
  // The clock of a file system can lag behind by one tick.
  const contents = new Contents(Date.now() - 20);
  const { project, times, workers } = set;
  project.look(set.files());
  sources.save();
  const marked = project.writeMarked(paths, join(scratch, "marked"));
  const umask = process.umask();
  const { flags, variables } = set.start(scratch, workers > 1 && paths.length > 1);
  const named = new Map(paths.map((path) => [path, relative(set.in, join(ROOT, path))]));
  const command = ["bun", "test", ...flags, `--parallel=${workers}`];
  command.push(
    ...times.flags(join(scratch, "times.json"), [...named.values()], workers),
    "--reporter=junit",
    `--reporter-outfile=${report}`,
    ...[...named.values()].map((name) => `./${name}`)
  );
  const child = Bun.spawn(command, {
    cwd: set.in,
    stdin: "ignore",
    stdout: "pipe",
    stderr: "pipe",
    // A shell would name the directory in PWD. Bun keeps what it made of a module for the next process, and doesn't ask a plug-in then.
    env: {
      ...process.env,
      ...variables,
      PWD: set.in,
      INCREMENTAL_BUN_ROOT: ROOT,
      INCREMENTAL_BUN_SCRATCH: scratch,
      INCREMENTAL_BUN_UMASK: String(umask),
      INCREMENTAL_BUN_SET: set.name,
      BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0",
    },
  });
  running.add(child);
  // Several sets run at a time, so each one's output waits for its end. `process.stderr.write` would leave the pipe such that it refuses
  // the engine's lines while it is full.
  const held = [`== ${set.name}: bun test in ${set.in}`];
  const show = (lines: string) => (set.name ? held.push(lines) : console.error(lines));
  const [code, , erred] = await Promise.all([
    child.exited,
    say(child.stdout, show),
    say(child.stderr, show),
  ]);
  running.delete(child);
  if (set.name) console.error(held.join("\n"));
  times.keep(join(scratch, "times.json"));
  const results = existsSync(report)
    ? read(readFileSync(report, "utf8"), set.in)
    : new Map<string, Case[]>();
  const all = paths.map((path) => {
    const unit = set.unit(path);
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
      .map((path) => below(ROOT, path))
      .filter((path) => isModule(path) || path.includes("?"))
      .sort();
    const used: Used = {
      ran: own.map((path) => [path, ran.get(path) ?? null]),
      places:
        typeof said?.places === "object"
          ? said.places
              .map((path) => below(ROOT, path))
              .filter((path) => ran.has(path))
              .sort()
          : "all",
    };
    // The marks tell what of a module counts. Of everything else, the content does.
    const files = new Set(
      [...loaded]
        .filter((path) => !ran.has(below(ROOT, path)))
        .concat(settingsAbove(loaded), set.settingsFile)
    );
    return { unit, path, said, cases: results.get(path), files, used };
  });
  const told = all.filter(({ said }) => said);
  const failed = new Set(
    all
      .filter(
        ({ path, said, cases = [] }) =>
          cases.some(({ ended }) => ended === "fail") ||
          erred.has(named.get(path)!) ||
          // Code that ends the process with 0 also takes the files that `bun test` had not come to, and it then ends well.
          (!said && (code !== 0 || !cases.length))
      )
      .map(({ unit }) => unit)
  );
  // `bun test` failed, and nothing above says where.
  if (code !== 0 && !failed.size) for (const { unit } of all) failed.add(unit);
  // What every test file had is one list, which the engine reads once.
  const common = new Set(
    [...(told[0]?.files ?? [])].filter(
      (path) => contents.of(path) !== null && told.every(({ files }) => files.has(path))
    )
  );
  const inEach = new Set(placesOf(common));
  const shared = `modules of ${id} ${set.name}`;
  if (told.length)
    send({
      shared: {
        name: shared,
        asked: [...[...common].map((path) => contents.asked(path)), ...packages([...inEach])],
      },
    });
  for (const { unit, path, said, cases = [], files, used } of all) {
    const { answer, unknown } = project.key(path, used);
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
          [{ own: ["flags", set.name] }, set.flagsThatCount()],
          ...packages(placesOf(files).filter((dir) => !inEach.has(dir))),
          ...[...files].filter((path) => !common.has(path)).map((path) => contents.asked(path)),
        ],
        shared: said ? [shared] : [],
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
/** How many test files the engine heard of last. */
let listed = 0;
/** When the engine or this program said something last, and the longest pause between an answer of ours and the engine's next word. */
let spoke = performance.now();
let pause = 0;
let isBusy = false;
/** Runs these units: one `bun test` for each set, and as many of them side by side as their workers fit on the processors. */
async function runAll(id: number, units: string[]) {
  let free = availableParallelism();
  const going = new Set<Promise<void>>();
  for (const [set, own] of Map.groupBy(units, setOf)) {
    if (!set) continue;
    const workers = Math.min(set.workers, own.length);
    while (going.size && free < workers) await Promise.race(going);
    free -= workers;
    const one = run(
      id,
      set,
      own.map((unit) => set.path(unit))
    ).finally(() => {
      free += workers;
      going.delete(one);
    });
    going.add(one);
  }
  await Promise.all(going);
}

/** Runs all that waits. */
async function work() {
  if (isBusy) return;
  isBusy = true;
  const isAll = () => waiting.reduce((sum, { units }) => sum + units.length, 0) === listed;
  while (waiting.length) {
    while (
      !isAll() &&
      performance.now() - spoke < Math.max(SILENT_MS, Math.min(2 * pause, 10 * SILENT_MS))
    )
      await Bun.sleep(SILENT_MS / 4);
    const requests = waiting.splice(0);
    await runAll(
      requests[0]!.id,
      requests.flatMap(({ units }) => units.map(({ unit }) => unit))
    );
    for (const { id } of requests) send({ done: id });
  }
  isBusy = false;
}

send({ plugin: { speaks: 3, takes: 8, name: "bun-test", version: `6 ${FACTS_VERSION}` } });
for await (const line of console) {
  if (!line.trim()) continue;
  const message: Message = JSON.parse(line);
  if (!running.size) pause = Math.max(pause, performance.now() - spoke);
  if (message.answer) send({ answers: answerAll(message.answer.questions) });
  spoke = performance.now();
  if (message.run) {
    waiting.push(message.run);
    work().catch(stop);
  }
}
// The engine is gone.
end(0);
