#!/usr/bin/env bun
// A plug-in of `incremental-engine` for TypeScript tests that `bun test` runs: one unit for each test file.
// The engine starts it in the root of the project and speaks one line of JSON for each message.
// See plugin/README.md.

import { readdirSync, readFileSync, lstatSync, existsSync } from "node:fs";

// Mark mode, one process for each unit under `--watch`: `bun <this file> --mark <begin> <end> <command…>` looks at
// the begin mark, runs the command and waits for it, then looks at the end mark. Not `sh`: its handlers of SIGINT
// and SIGCHLD have no SA_RESTART, and the engine then sees a `signal` gap in the unit (README, "Known costs").
if (process.argv[2] === "--mark") {
  const [begin, end, ...command] = process.argv.slice(3);
  existsSync(begin);
  const unit = Bun.spawnSync(command, { stdin: "ignore", stdout: "inherit", stderr: "inherit" });
  existsSync(end);
  process.exit(unit.exitCode ?? 1);
}

const args = process.argv.slice(2);
const opt = (name: string, dflt: string) => {
  const i = args.indexOf(name);
  return i >= 0 && i + 1 < args.length ? args[i + 1] : dflt;
};
const JOBS = Math.max(1, parseInt(opt("--jobs", "4"), 10) || 4);
const MARK = process.env.INCREMENTAL_MARK; // set only under `--watch`
const DEBUG = args.includes("--debug");
// Planted faults for the controls of plugin/tests: each name breaks one duty on purpose.
const FAULTS = new Set(opt("--fault", "").split(",").filter(Boolean));
// The version changes with each fault: under `--accept plug-in` the plug-in's arguments are no question.
const VERSION = "1" + (FAULTS.size ? "+fault:" + [...FAULTS].sort().join(",") : "");

function send(message: unknown) {
  const line = JSON.stringify(message);
  if (DEBUG) process.stderr.write(">> " + line + "\n");
  process.stdout.write(line + "\n");
}

// ---- The units: each test file that `bun test` would find. -------------------------------------------------
// bun's own patterns for a test file, kept to TypeScript: name.test.ts, name_test.ts, name.spec.ts, name_spec.ts.
const TEST_FILE = /(\.|_)(test|spec)\.(ts|tsx|mts|cts)$/;

function testFiles(): string[] {
  const found: string[] = [];
  const walk = (dir: string) => {
    let names: string[];
    try {
      names = readdirSync(dir === "" ? "." : dir);
    } catch {
      return;
    }
    for (const name of names.sort()) {
      if (name === "node_modules" || name.startsWith(".")) continue;
      const path = dir === "" ? name : `${dir}/${name}`;
      let isDir = false;
      try {
        isDir = lstatSync(path).isDirectory();
      } catch {
        continue;
      }
      if (isDir) walk(path);
      else if (TEST_FILE.test(name)) found.push(path);
    }
  };
  walk("");
  return found;
}

// A test file that says `// @incremental never-keep` on a line of its own may never be kept.
function mayKeep(unit: string): string | null {
  if (FAULTS.has("always-keep")) return "yes";
  if (FAULTS.has("never-keep")) return null;
  let text: string;
  try {
    text = readFileSync(unit, "utf8");
  } catch {
    return null; // nobody can tell
  }
  return /^\s*\/\/\s*@incremental\s+never-keep\s*$/m.test(text) ? null : "yes";
}

type Question = Record<string, unknown>;
function answer(question: Question): unknown {
  if (question && typeof question === "object") {
    if ("units" in question) {
      if (question.units !== null) return { value: [] }; // no unit makes others
      const value = testFiles().map((unit) => ({ unit }));
      // Planted fault: the list rests on the two listings, and not on what it could not read below them.
      if (FAULTS.has("units-layer")) return { value, rests_on: [{ dir: "." }, { dir: "tests" }], complete: true };
      return { value };
    }
    if ("asks" in question) {
      // What is known to matter before the run: the test file. Never all: a test can read anything.
      return { value: { asks: [{ file: question.asks }], complete: false } };
    }
    if ("may_keep" in question) return mayKeep(String(question.may_keep));
  }
  return null; // a question that we do not know: not known
}

// ---- Running a unit. ----------------------------------------------------------------------------------------
function markName(unit: string): string {
  let out = "";
  for (const byte of new TextEncoder().encode(unit)) {
    const c = String.fromCharCode(byte);
    out += /[A-Za-z0-9._-]/.test(c) ? c : "%" + byte.toString(16).toUpperCase().padStart(2, "0");
  }
  return out;
}

// What `bun test` printed for each test, without the times, so that the same run gives the same text.
function summary(report: string): string {
  const lines = report
    .split("\n")
    .map((l) => l.replace(/\s*\[[0-9.]+m?s\]\s*$/, "").trimEnd())
    .filter((l) => /^\((pass|fail|skip|todo)\) /.test(l));
  return lines.join("\n") + "\n";
}

const running = new Set<number>();
let slots = JOBS;
const waiting: (() => void)[] = [];
async function slot() {
  if (slots > 0) {
    slots--;
    return;
  }
  const { promise, resolve } = Promise.withResolvers<void>();
  waiting.push(resolve);
  await promise;
}
function free() {
  const next = waiting.shift();
  if (next) next();
  else slots++;
}

type Ran = {
  unit: string;
  ended: "done" | "failed";
  outputs: Record<string, unknown>;
  asked?: unknown[];
  complete?: boolean;
  observed_by?: string;
  parts?: { files: string[]; asked: number[] }[];
};
async function runUnit(unit: string): Promise<Ran> {
  await slot();
  try {
    // `./` makes bun take the argument as a path, not as a filter over every file of the project.
    let command = ["bun", "test", "--no-orphans", "./" + unit];
    // Planted fault `preload:<file>`: bun loads <file> before the test, in the test's own process.
    for (const f of FAULTS) if (f.startsWith("preload:")) command.splice(2, 0, "--preload", f.slice(8));
    const vouch = FAULTS.has("vouch"); // planted fault: no marks, and the plug-in vouches for the test file alone
    if (MARK && !vouch) {
      // The marks come from the unit's own process, so that units side by side are told apart.
      const name = markName(unit);
      command = [process.execPath, import.meta.path, "--mark", `${MARK}/begin/${name}`, `${MARK}/end/${name}`,
        ...command];
    }
    const child = Bun.spawn(command, { stdin: "ignore", stdout: "pipe", stderr: "pipe", env: process.env });
    running.add(child.pid);
    const [out, err] = await Promise.all([new Response(child.stdout).text(), new Response(child.stderr).text()]);
    const code = await child.exited;
    running.delete(child.pid);
    if (DEBUG) process.stderr.write(`${unit}: exit ${code}\n${err}`);
    const ran: Ran = {
      unit,
      ended: code === 0 || FAULTS.has("failed-as-done") ? "done" : "failed",
      outputs: { report: { text: summary(out + "\n" + err) } },
    };
    if (vouch) Object.assign(ran, { asked: [{ file: unit }], complete: true, observed_by: "plug-in" });
    // Planted fault `hide:<path>`: say that the unit used <path> only in part, through no question.
    const hidden = [...FAULTS].filter((f) => f.startsWith("hide:")).map((f) => f.slice(5));
    if (hidden.length) ran.parts = [{ files: hidden, asked: [] }];
    return ran;
  } finally {
    free();
  }
}

async function run(request: { id: number; units: { unit: string }[] }) {
  await Promise.all(
    request.units.map(async ({ unit }) => {
      send({ ran: await runUnit(unit) });
    }),
  );
  send({ done: request.id });
}

// ---- The conversation. --------------------------------------------------------------------------------------
send({ plugin: { speaks: 3, name: "bun-test", version: VERSION, takes: JOBS } });

for await (const line of console) {
  if (!line.trim()) continue;
  if (DEBUG) process.stderr.write("<< " + line + "\n");
  const message = JSON.parse(line);
  if (message.answer) {
    send({ answers: message.answer.questions.map(answer) });
  } else if (message.run) {
    void run(message.run);
  } else {
    process.stderr.write(`bun-test plug-in: a message that I do not know: ${line}\n`);
  }
}
// The input ended: the engine is gone. Stop all work at once.
for (const pid of running) {
  try {
    process.kill(pid, "SIGKILL");
  } catch {}
}
process.exit(0);
