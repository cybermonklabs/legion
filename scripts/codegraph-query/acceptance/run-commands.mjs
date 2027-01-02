// Runs each command of fixture.json against one CodeGraph index the way the hosted service runs a
// query (hs-design "Serving a query"): the fixture's argv plus `--path <tree>`, working directory
// <tree>, HOME a new empty directory, a 60 s timeout and stdout capped at 8 MiB. It writes each
// command's exact stdout and stderr bytes and its exit code beside a commands.json summary.
//
// node run-commands.mjs --engine <codegraph> --tree <checkout> --fixture <fixture.json> --out <dir> [--repeat N]
import { spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { parseArgs } from "node:util";

const STDOUT_CAP = 8 * 1024 * 1024;
const TIMEOUT_MS = 60_000;

const { values } = parseArgs({
  options: {
    engine: { type: "string" },
    tree: { type: "string" },
    fixture: { type: "string" },
    out: { type: "string" },
    repeat: { type: "string", default: "2" },
  },
});
for (const name of ["engine", "tree", "fixture", "out"]) {
  if (!values[name]) throw new Error(`--${name} is required`);
}
const repeat = Number(values.repeat);
if (!Number.isInteger(repeat) || repeat < 1) throw new Error("--repeat must be a positive integer");

const fixture = JSON.parse(readFileSync(values.fixture, "utf8"));
const commands = fixture.commands;
if (!Array.isArray(commands) || commands.length === 0)
  throw new Error("the fixture lists no commands");
const names = new Set();
for (const command of commands) {
  if (!/^[a-z][a-z0-9-]*$/.test(command.name ?? "") || names.has(command.name)) {
    throw new Error(`bad or repeated command name: ${JSON.stringify(command.name)}`);
  }
  names.add(command.name);
  if (
    !Array.isArray(command.argv) ||
    command.argv.length === 0 ||
    !command.argv.every((a) => typeof a === "string")
  ) {
    throw new Error(`command ${command.name} has no argv of strings`);
  }
  if (command.argv.includes("--path"))
    throw new Error(`command ${command.name} names --path; the runner adds it`);
}

const sha256 = (bytes) => createHash("sha256").update(bytes).digest("hex");
const treePath = Buffer.from(values.tree);

function runOnce(argv) {
  const home = mkdtempSync(join(process.env.TMPDIR || tmpdir(), "cg-home-"));
  const started = process.hrtime.bigint();
  const result = spawnSync(values.engine, argv, {
    cwd: values.tree,
    env: { ...process.env, HOME: home },
    timeout: TIMEOUT_MS,
    killSignal: "SIGKILL",
    maxBuffer: STDOUT_CAP + 1,
  });
  const ms = Number((process.hrtime.bigint() - started) / 1_000_000n);
  rmSync(home, { recursive: true, force: true });
  return { result, ms };
}

mkdirSync(values.out, { recursive: true });
const summary = [];
let failed = 0;
for (const command of commands) {
  const fullArgv = [...command.argv, "--path", values.tree];
  const runs = [];
  for (let i = 0; i < repeat; i++) runs.push(runOnce(fullArgv));
  const [{ result, ms }] = runs;
  const stdout = result.stdout ?? Buffer.alloc(0);
  const stderr = result.stderr ?? Buffer.alloc(0);
  const error = result.error ? String(result.error.code || result.error.message) : null;
  if (error || result.status === null) failed++;
  writeFileSync(join(values.out, `${command.name}.stdout`), stdout);
  writeFileSync(join(values.out, `${command.name}.stderr`), stderr);
  writeFileSync(join(values.out, `${command.name}.exit`), `${result.status ?? "null"}\n`);
  summary.push({
    name: command.name,
    argv: command.argv,
    fullArgv,
    exitCode: result.status,
    signal: result.signal,
    error,
    stdoutBytes: stdout.length,
    stdoutSha256: sha256(stdout),
    stderrBytes: stderr.length,
    stderrSha256: sha256(stderr),
    stdoutNamesTreePath: stdout.includes(treePath),
    ms,
    repeatMs: runs.slice(1).map((run) => run.ms),
    repeatEqual: runs
      .slice(1)
      .every((run) => Buffer.compare(run.result.stdout ?? Buffer.alloc(0), stdout) === 0),
  });
  console.log(
    `${command.name}: exit ${result.status} stdout ${stdout.length} B sha256 ${sha256(stdout).slice(0, 16)} ${ms} ms${error ? ` error ${error}` : ""}`
  );
}
writeFileSync(join(values.out, "commands.json"), `${JSON.stringify(summary, null, 2)}\n`);
process.exit(failed ? 1 : 0);
