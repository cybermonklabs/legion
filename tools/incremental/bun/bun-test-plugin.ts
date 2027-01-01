#!/usr/bin/env bun
// A plug-in of `incremental-engine` for tests that `bun test` runs: one unit for each test file, and one `bun test` for all that run.
//
//   bun bun-test-plugin.ts [--in <dir>] [--parallel <n>] [--] [<argument of bun test>...] [<directory or file>...]
//
// `bun test` runs with `--parallel`, which gives each test file a global of its own, and with two preloads of this directory that say
// to the recorder where each file begins and ends, and to this program which modules it had.
import { existsSync, lstatSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, relative, resolve } from "node:path";

const args = process.argv.slice(2);
function take(name: string, otherwise: string): string {
  const at = args.indexOf(name);
  if (at < 0) return otherwise;
  const [, value] = args.splice(at, 2);
  return value ?? otherwise;
}
const ROOT = process.cwd();
const IN = take("--in", ".");
const PARALLEL = take("--parallel", "4");
// Planted faults, each for a control that has to go wrong.
const FAULTS = new Set(take("--fault", "").split(",").filter(Boolean));
if (args[0] === "--") args.shift();
// The arguments that name a place are where the tests are looked for; all others go to `bun test` as they are.
const places = args.filter((arg, i) => !arg.startsWith("-") && !args[i - 1]?.match(/^--(preload|timeout|test-name-pattern)$|^-t$/));
const flags = args.filter((arg) => !places.includes(arg));
const MARK = process.env.INCREMENTAL_MARK;
const HERE = import.meta.dir;
const QUIET_MS = 400;
const TEST_FILE = /[._](test|spec)\.(ts|tsx|mts|cts|js|jsx|mjs|cjs)$/;

function send(message: unknown) {
  process.stdout.write(`${JSON.stringify(message)}\n`);
}

/** Each test file that `bun test` finds below the places, by its path from the root. */
function testFiles(): string[] {
  const found: string[] = [];
  const walk = (path: string) => {
    const at = lstatSync(path, { throwIfNoEntry: false });
    if (!at?.isDirectory()) {
      if (at && TEST_FILE.test(path)) found.push(relative(ROOT, path));
      return;
    }
    for (const name of readdirSync(path).sort()) {
      if (name !== "node_modules" && !name.startsWith(".")) walk(join(path, name));
    }
  };
  for (const place of places.length ? places : ["."]) walk(resolve(ROOT, IN, place));
  return [...new Set(found)].sort();
}

function answer(question: Record<string, unknown>): unknown {
  if ("units" in question) return { value: question.units === null ? testFiles().map((unit) => ({ unit, asker: "bun" })) : [] };
  if ("asks" in question) return { value: { asks: [{ file: question.asks }], complete: false } };
  if ("may_keep" in question) return "yes";
  return null;
}

type Case = { name: string; ended: string };
/** What the report of `bun test` says of each test file, by its path from the root. */
function read(report: string): Map<string, Case[]> {
  const files = new Map<string, Case[]>();
  const text = (raw: string) =>
    raw.replace(/&(lt|gt|quot|apos|amp|#x?[0-9a-f]+);/gi, (_, name: string) =>
      name[0] === "#"
        ? String.fromCodePoint(name[1] === "x" ? Number.parseInt(name.slice(2), 16) : Number(name.slice(1)))
        : ({ lt: "<", gt: ">", quot: '"', apos: "'", amp: "&" })[name.toLowerCase()]!,
    );
  const each = /<testcase\b([^>]*?)(\/>|>([\s\S]*?)<\/testcase>)/g;
  for (const [, attributes = "", , body = ""] of report.matchAll(each)) {
    const of = Object.fromEntries([...attributes.matchAll(/(\w+)="([^"]*)"/g)].map(([, key, value]) => [key, text(value!)]));
    const unit = relative(ROOT, resolve(ROOT, IN, of.file ?? ""));
    const ended = /<(failure|error)\b/.test(body) ? "fail" : /<skipped\b/.test(body) ? "skip" : "pass";
    const cases = files.get(unit) ?? [];
    cases.push({ name: `${of.classname ? `${of.classname} > ` : ""}${of.name}`, ended });
    files.set(unit, cases);
  }
  return files;
}

function markName(unit: string): string {
  return [...new TextEncoder().encode(unit)]
    .map((byte) => {
      const letter = String.fromCharCode(byte);
      return /[A-Za-z0-9._-]/.test(letter) ? letter : `%${byte.toString(16).toUpperCase().padStart(2, "0")}`;
    })
    .join("");
}

function below(path: string): string {
  return path.startsWith(`${ROOT}/`) ? path.slice(ROOT.length + 1) : path;
}

const contents = new Map<string, string | null>();
/** What the engine answers for this file, if nobody changed it since that moment; else null. */
function contentSince(path: string, began: number): string | null {
  const known = contents.get(path);
  if (known !== undefined) return known;
  let content: string | null = null;
  try {
    const before = lstatSync(path);
    if (before.isFile() && before.ctimeMs < began) {
      const digest = new Bun.CryptoHasher("sha256").update(readFileSync(path)).digest("hex");
      if (lstatSync(path).ctimeMs === before.ctimeMs) content = digest + (before.mode & 0o100 ? " x" : "");
    }
  } catch {}
  contents.set(path, content);
  return content;
}

/** Where Bun looks for a `package.json` and a `tsconfig.json` for these modules. It keeps what it read, so the recorder sees that only for
 *  the first file of a process. */
function settingsAbove(modules: Set<string>): string[] {
  const dirs = new Set<string>();
  for (const path of modules) {
    for (let dir = dirname(path); dir !== dirname(dir) && !dirs.has(dir); dir = dirname(dir)) {
      dirs.add(dir);
      if (dir === ROOT || dir.endsWith("/node_modules")) break;
    }
  }
  return [...dirs].filter((dir) => !dir.endsWith("/node_modules")).flatMap((dir) => ["package.json", "tsconfig.json"].map((name) => below(join(dir, name))));
}

function settingSince(path: string, began: number): string | boolean {
  return existsSync(path) ? (contentSince(path, began) ?? "changed while the tests ran") : false;
}

let child: Bun.Subprocess | null = null;
type Request = { id: number; units: { unit: string }[] };
const waiting: Request[] = [];
let heard = 0;
let isBusy = false;
/** Runs all that waits in one `bun test`. The engine gives out the first units while it still decides about others, so this waits until
 *  nothing more comes for a moment. */
async function work() {
  if (isBusy) return;
  isBusy = true;
  while (waiting.length) {
    while (performance.now() - heard < QUIET_MS) await Bun.sleep(QUIET_MS / 4);
    const requests = waiting.splice(0);
    await run(requests[0]!.id, requests.flatMap(({ units }) => units));
    for (const { id } of requests) send({ done: id });
  }
  isBusy = false;
}

async function run(id: number, units: { unit: string }[]) {
  // The clock of a file system can lag behind by one tick.
  const began = Date.now() - 20;
  contents.clear();
  const scratch = mkdtempSync(join(tmpdir(), "bun-test-plugin-"));
  const told = join(scratch, "told");
  mkdirSync(told);
  const report = join(scratch, "report.xml");
  const command = ["bun", "test", `--parallel=${PARALLEL}`, "--preload", join(HERE, "begin.ts"), ...flags, "--preload", join(HERE, "end.ts")];
  command.push("--reporter=junit", `--reporter-outfile=${report}`, ...units.map(({ unit }) => `./${relative(IN, unit)}`));
  child = Bun.spawn(command, {
    cwd: resolve(ROOT, IN),
    stdin: "ignore",
    stdout: 2,
    stderr: 2,
    env: { ...process.env, INCREMENTAL_BUN_ROOT: ROOT, INCREMENTAL_BUN_TOLD: told, BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0" },
  });
  const code = await child.exited;
  child = null;
  const results = existsSync(report) ? read(readFileSync(report, "utf8")) : new Map<string, Case[]>();
  const all = units.map(({ unit }) => {
    const at = join(told, markName(unit));
    const said = existsSync(at) ? (JSON.parse(readFileSync(at, "utf8")) as { pid: number; modules: string[] }) : null;
    return { unit, said, cases: results.get(unit), modules: new Set(FAULTS.has("ignore-modules") ? [] : (said?.modules ?? []).filter((path) => path.startsWith("/"))) };
  });
  // What every file had is one list, which the engine reads once.
  const [first] = all.filter(({ said }) => said);
  const common = [...(first?.modules ?? [])].filter((path) => all.every(({ said, modules }) => !said || modules.has(path)));
  const shared: unknown[] = [];
  const open: unknown[] = [];
  for (const path of common) {
    const got = contentSince(path, began);
    (got === null ? open : shared).push(got === null ? { file: below(path) } : [{ file: below(path) }, got]);
  }
  if (shared.length) send({ shared: { name: `modules of ${id}`, asked: shared } });
  const isCommon = new Set(common);
  const configs = settingsAbove(new Set(all.flatMap(({ modules }) => [...modules])));
  if (configs.length) send({ shared: { name: `settings of ${id}`, asked: configs.map((path) => [{ file: path }, settingSince(path, began)]) } });
  for (const { unit, said, cases, modules } of all) {
    const failed = !cases || cases.some(({ ended }) => ended === "fail");
    const asked = [...open];
    for (const path of modules) {
      if (isCommon.has(path)) continue;
      const got = contentSince(path, began);
      asked.push(got === null ? { file: below(path) } : [{ file: below(path) }, got]);
    }
    const dirs = new Set([...modules].filter((path) => !path.includes("/node_modules/")).map((path) => dirname(below(path))));
    for (const dir of dirs) asked.push({ dir });
    send({
      ran: {
        unit,
        ended: failed || (code !== 0 && !said) ? "failed" : "done",
        outputs: { report: { text: (cases ?? []).map(({ name, ended }) => `(${ended}) ${name}\n`).join("") } },
        asked,
        shared: [...(shared.length ? [`modules of ${id}`] : []), ...(configs.length ? [`settings of ${id}`] : [])],
        complete: said ? true : "the file said nothing of its modules",
      },
    });
  }
  rmSync(scratch, { recursive: true, force: true });
}

send({ plugin: { speaks: 3, takes: 8, name: "bun-test", version: ["2", ...FAULTS].join("+") } });
for await (const line of console) {
  if (!line.trim()) continue;
  const message = JSON.parse(line);
  heard = performance.now();
  if (message.answer) send({ answers: message.answer.questions.map(answer) });
  else if (message.run) {
    waiting.push(message.run);
    void work();
  }
}
// The engine is gone: end what runs.
(child as Bun.Subprocess | null)?.kill("SIGKILL");
process.exit(0);
