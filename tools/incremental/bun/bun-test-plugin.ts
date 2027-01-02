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
import {
  existsSync,
  lstatSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  rmSync,
} from "node:fs";
import { availableParallelism, tmpdir } from "node:os";
import { dirname, join, relative, resolve } from "node:path";
import { deflateRawSync, inflateRawSync } from "node:zlib";
import { FACTS_VERSION } from "./module-facts";
import {
  aroundPackages,
  isModule,
  isTable,
  Packages,
  type Project,
  SETTINGS_OF_IMPORTS,
  Sources,
  type Used,
} from "./project";
import { type Given, TestSet } from "./test-set";
import { below, MARKS_GLOBAL, markName, PLACES_GLOBAL, type Told } from "./told";

type Case = { name: string; ended: string };
type Request = { id: number; units: { unit: string }[] };
type Question =
  | { units: string | null }
  | { asks: string }
  | { may_keep: string }
  | { own: [kind: string, of: string] };
/** `all_out`: no more test files come before some of these have their result. */
type Message = { answer?: { questions: Question[] }; run?: Request; all_out?: null };

const ROOT = process.cwd();
const HERE = import.meta.dir;
/** How long after the end of `bun test` its output is still read. What it wrote itself is there by then. */
const LEFT_MS = 1_000;
/** How often this looks for test files that have ended while others run. */
const EARLY_MS = 250;
/** How many bytes of large modules Bun may keep for the next run. */
const MOST_KEPT = 2 ** 29;

const args = process.argv.slice(2);
function take(name: string): string | null {
  const at = args.indexOf(name);
  return at < 0 ? null : (args.splice(at, 2)[1] ?? null);
}
const running = new Set<Bun.Subprocess>();
const scratches = new Set<string>();
/** Ends this program with all that it runs. The engine then knows that no more results come. */
function end(code: number): never {
  for (const child of running) child.kill("SIGKILL");
  try {
    for (const scratch of scratches) rmSync(scratch, { recursive: true, force: true });
  } finally {
    process.exit(code);
  }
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
for (const set of sets) {
  const flag = set.leavesOut();
  if (flag)
    stop(`${flag} leaves out test files, and nothing could tell which. Name the files instead.`);
}
const madeIn = (dir: string) => resolve(dir, "transpiled");
/** The set of this name, or of the unit of this name. */
const setOf = (name: string) => sets.find((set) => set.name === (SETS ? name.split(":")[0] : ""));

function send(message: unknown) {
  process.stdout.write(`${JSON.stringify(message)}\n`);
}

const pack = (value: unknown) => deflateRawSync(JSON.stringify(value)).toString("base64url");
const unpack = (text: string) =>
  JSON.parse(inflateRawSync(Buffer.from(text, "base64url")).toString());

/** Whether somebody can tell what each project is, as of one moment after the engine started or after the last `bun test`. Nothing but these
 *  runs is there to change a project for the engine, so what it asks between them is about that moment. */
const looked = new Map<TestSet, boolean>();
function isKnown(set: TestSet): boolean {
  const is = looked.get(set) ?? set.project.look(set.files());
  looked.set(set, is);
  return is;
}

function answerAll(questions: Question[]): unknown[] {
  const around = new Packages(ROOT);
  const answers = questions.map((question) => {
    if ("units" in question) {
      if (question.units !== null) return { value: [] };
      return {
        value: sets.flatMap((set) => {
          const files = set.files();
          if (!files.length && !set.mayBeEmpty) {
            const name = set.name && `${set.name}: `;
            console.error(`${name}no test file is there, and \`bun test\` fails then`);
            end(1);
          }
          return files.map((path) => ({ unit: set.unit(path), asker: "bun" }));
        }),
      };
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
        const { answer, rests } = around.look(unpack(of));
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
  /** What the engine answers for a file if nobody changed it since the run began, else null, and when it was changed last. */
  readonly #known = new Map<string, { content: string | false | null; changed?: number }>();
  constructor(began: number) {
    this.#began = began;
  }

  of(path: string): string | false | null {
    const known = this.#known.get(path) ?? this.#read(path);
    this.#known.set(path, known);
    return known.content;
  }

  #read(path: string): { content: string | false | null; changed?: number } {
    const is = lstatSync(path, { throwIfNoEntry: false });
    if (!is) return { content: false };
    if (!is.isFile() || is.ctimeMs >= this.#began) return { content: null };
    const digest = new Bun.CryptoHasher("sha256").update(readFileSync(path)).digest("hex");
    return { content: digest + (is.mode & 0o100 ? " x" : ""), changed: is.ctimeMs };
  }

  /** Looks once more at each file that was read here while tests ran: one that somebody changed since can have given a later test file
   *  another content. */
  settle() {
    for (const [path, known] of this.#known)
      if (
        known.content !== null &&
        lstatSync(path, { throwIfNoEntry: false })?.ctimeMs !== known.changed
      )
        known.content = null;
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
function packages(around: Packages, dirs: string[]): unknown[] {
  return dirs.length ? [[{ own: ["packages", pack(dirs)] }, around.look(dirs).answer]] : [];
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
 *  that had an error outside of every test: the report of `bun test` says nothing of it. A program that a test left behind can hold the output
 *  open, so this ends `LEFT_MS` after `bun test` at the latest. */
async function say(
  output: ReadableStream<Uint8Array>,
  exited: Promise<number>,
  names: Set<string>,
  show: (lines: string) => void
): Promise<Set<string>> {
  const erred = new Set<string>();
  let file = "";
  const write = (lines: string) => {
    for (const line of Bun.stripANSI(lines).split("\n")) {
      if (line.endsWith(":") && names.has(line.slice(0, -1))) file = line.slice(0, -1);
      else if (line.startsWith("# Unhandled error between tests")) erred.add(file);
    }
    show(lines.replace(mark, ""));
  };
  const mark = new RegExp(`${MARKS_GLOBAL}\\[\\d+\\]\\[\\d+\\]=1[;,]|${PLACES_GLOBAL}(?=\\()`, "g");
  const text = new TextDecoder();
  let rest = "";
  const reader = output.getReader();
  void exited.then(() => setTimeout(() => void reader.cancel(), LEFT_MS).unref());
  for (;;) {
    const { done, value: bytes } = await reader.read();
    if (done) break;
    rest += text.decode(bytes, { stream: true });
    const end = rest.lastIndexOf("\n");
    if (end >= 0) write(rest.slice(0, end));
    rest = rest.slice(end + 1);
  }
  if (rest) write(rest);
  return erred;
}

/** What a test file said at its end, as its text, and what that says of the files that count. */
type Said = {
  text: string | null;
  said: Told | null;
  used: Used;
  files: Set<string>;
  places: string[];
};
type Heard = Said & { counts: unknown[]; unknown: string | null };

function heardIn(
  text: string | null,
  marked: ReturnType<Project["writeMarked"]>,
  set: TestSet
): Said {
  const said: Told | null = text === null ? null : JSON.parse(text);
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
  return { text, said, used, files, places: placesOf(files) };
}

/** Runs these test files of a set, which are named by their paths from the root. */
async function run(id: number, set: TestSet, paths: string[]) {
  const scratch = mkdtempSync(join(tmpdir(), "bun-test-"));
  scratches.add(scratch);
  mkdirSync(join(scratch, "told"));
  const report = join(scratch, "report.xml");
  // The clock of a file system can lag behind by one tick.
  const contents = new Contents(Date.now() - 20);
  const { project, times, workers } = set;
  looked.clear();
  project.look(set.files());
  sources.save();
  const marked = project.writeMarked(paths, join(scratch, "marked"));
  // Bun keeps here what it makes of a large module, by a digest of the text that it got: it reads a package's file all the same, and asks for
  // ours with their marks.
  const made = madeIn(MEMORY ?? scratch);
  // A file that saw no directory here would run again once there is one.
  mkdirSync(made, { recursive: true });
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
    // A shell would name the directory in PWD.
    env: {
      ...process.env,
      ...variables,
      PWD: set.in,
      INCREMENTAL_BUN_ROOT: ROOT,
      INCREMENTAL_BUN_SCRATCH: scratch,
      INCREMENTAL_BUN_UMASK: String(umask),
      INCREMENTAL_BUN_SET: set.name,
      BUN_RUNTIME_TRANSPILER_CACHE_PATH: made,
    },
  });
  running.add(child);
  const of = project.digest();
  const around = new Packages(ROOT);
  const heard = new Map<string, Heard>();
  const hear = (path: string): Heard => {
    const at = join(scratch, "told", markName(set.unit(path)));
    const text = existsSync(at) ? readFileSync(at, "utf8") : null;
    const known = heard.get(path);
    if (known && known.text === text) return known;
    const one = heardIn(text, marked, set);
    const { answer, unknown } = project.key(path, one.used);
    const found = {
      ...one,
      counts: [{ own: ["what counts", pack([set.unit(path), one.used])] }, answer],
      unknown,
    };
    heard.set(path, found);
    return found;
  };
  // Most of what there is to say of a test file is made while others still run.
  const byName = new Map(paths.map((path) => [markName(set.unit(path)), path]));
  const early = setInterval(() => {
    for (const name of readdirSync(join(scratch, "told"))) {
      const path = byName.get(name);
      if (!path) continue;
      try {
        for (const file of hear(path).files) contents.of(file);
        byName.delete(name);
      } catch {
        // The test file is still writing it.
      }
    }
  }, EARLY_MS);
  // Several sets run at a time, so each one's output waits for its end. `process.stderr.write` would leave the pipe such that it refuses
  // the engine's lines while it is full.
  const held = [`== ${set.name}: bun test in ${set.in}`];
  const names = new Set(named.values());
  const show = (lines: string) => (set.name ? held.push(lines) : console.error(lines));
  const [code, , erred] = await Promise.all([
    child.exited,
    say(child.stdout, child.exited, names, show),
    say(child.stderr, child.exited, names, show),
  ]);
  running.delete(child);
  if (set.name) console.error(held.join("\n"));
  times.keep(join(scratch, "times.json"));
  const results = existsSync(report)
    ? read(readFileSync(report, "utf8"), set.in)
    : new Map<string, Case[]>();
  clearInterval(early);
  const all = paths.map((path) => ({
    unit: set.unit(path),
    path,
    cases: results.get(path),
    ...hear(path),
  }));
  for (const { files } of all) for (const file of files) contents.of(file);
  contents.settle();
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
        asked: [
          ...[...common].map((path) => contents.asked(path)),
          ...packages(around, [...inEach]),
        ],
      },
    });
  const isSame = project.digest() === of;
  for (const { unit, said, cases = [], files, places, counts, unknown } of all) {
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
          ...packages(
            around,
            places.filter((dir) => !inEach.has(dir))
          ),
          ...[...files].filter((path) => !common.has(path)).map((path) => contents.asked(path)),
        ],
        shared: said ? [shared] : [],
        parts: [
          { files: [scratch, made], asked: [counts] },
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
        complete: !said
          ? "the test file said nothing of its modules"
          : isSame
            ? (unknown ?? true)
            : "somebody changed a module while the test files ran",
      },
    });
  }
  rmSync(scratch, { recursive: true, force: true });
  scratches.delete(scratch);
  looked.clear();
}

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

/** Removes what was not used for the longest time, until no more than `most` bytes are left in this directory. */
function shrink(dir: string, most: number) {
  const files = readdirSync(dir).flatMap((name) => {
    const at = join(dir, name);
    const is = lstatSync(at, { throwIfNoEntry: false });
    return is ? [{ at, size: is.size, used: is.atimeMs }] : [];
  });
  let size = files.reduce((sum, file) => sum + file.size, 0);
  for (const file of files.sort((a, b) => a.used - b.used)) {
    if (size <= most) return;
    rmSync(file.at, { force: true });
    size -= file.size;
  }
}

/** Runs all units of these requests at once. */
async function runRequests(requests: Request[]) {
  if (!requests.length) return;
  await runAll(
    requests[0]!.id,
    requests.flatMap(({ units }) => units.map(({ unit }) => unit))
  );
  if (MEMORY) shrink(madeIn(MEMORY), MOST_KEPT);
  for (const { id } of requests) send({ done: id });
}

send({
  plugin: {
    speaks: 3,
    takes: 8,
    all_out: true,
    name: "bun-test",
    version: `7 ${FACTS_VERSION}`,
  },
});
/** What the engine gave out. It does so while it still decides about other test files, and each start of `bun test` costs time. */
const waiting: Request[] = [];
let going = Promise.resolve();
for await (const line of console) {
  if (!line.trim()) continue;
  const message: Message = JSON.parse(line);
  if (message.answer) send({ answers: answerAll(message.answer.questions) });
  if (message.run) waiting.push(message.run);
  if (message.all_out !== undefined) {
    const requests = waiting.splice(0);
    going = going.then(() => runRequests(requests)).catch(stop);
  }
}
// The engine is gone.
end(0);
