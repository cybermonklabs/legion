/** A setting an e2e script gives a service must reach it through the environment, never through
 *  any process's arguments: /proc/<pid>/cmdline is world-readable for as long as the process runs
 *  (`ps` prints it), and /proc/<pid>/environ is its own user's and root's. A start written
 *  `start_process NAME env -i DATABASE_URL=… server` puts the URL's password in env's arguments
 *  until env execs, and one written `start_held … -- env -i DATABASE_URL=… server` puts it in
 *  held-port.py's python3 arguments too, for the whole of its listen, port write and exec.
 *
 *  Three groups of rows. The first drives the starts through lib/rig.sh with a sentinel password
 *  and reads, for each, the chain's argument vectors and the service's own environment:
 *  `start_with_settings`, and `start_held` with `--setting`, must give the service exactly its
 *  settings, and no process an argument holding one, against the same starts written with
 *  `env -i NAME=value` in their arguments, which are the controls that the reader sees a leak when
 *  there is one. The second reads every e2e script, and every file one sources, for a start that
 *  writes a secret in its arguments and names the file and line of each. The third plants trees of
 *  its own and holds that scan to the shapes it must find and the ones it must leave alone.
 *
 *  What the first group reads, and so what it can see. A `python3` and an `env` first on the
 *  driver's PATH each append their own /proc/self/cmdline to a file and then exec the real program
 *  (`exec -a`), so the real helper and the real env still run and what each was given is kept; and
 *  the service's own /proc/<pid>/cmdline, and that of every process under it, is read while it
 *  runs. That is every program these starts run, but not every program a start could run: a
 *  start that handed its settings to some other program's arguments, a long-lived `bash -c`
 *  among them, would leak where these rows do not look. The second group reads that leak: it reads
 *  every simple command of the scanned files, and every command string one runs, as
 *  docs/lib/source-scan.md ("The start scan") says.
 */

import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { spawnSync } from "node:child_process";
import {
  chmodSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  realpathSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { dirname, join, relative } from "node:path";
import { restoreEnvironment } from "@legion/test-fixtures/environment";
import { hostGate, hostTool } from "@legion/test-fixtures/host-tools";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import { libRowBoundMs, rowWaits } from "./row-waits";
import {
  controlPlantMark,
  fetchShfmtIn,
  parseShellFile,
  parseShellText,
  type ShellNode,
  type SourceScan,
  scanSources,
} from "./source-scan";

rowWaits(libRowBoundMs);

// The parser is fetched into this file's own directory, which its afterAll removes: bun test runs
// no `exit` handler, so a directory of the scan's own would outlive the run.
const shfmtHome = temporaryDirectory("source-scan-shfmt");
beforeAll(() => fetchShfmtIn(shfmtHome));
afterAll(() => fetchShfmtIn(undefined));

const repoRoot = join(import.meta.dir, "..", "..", "..");
/** The password no setting of this repository holds, so a hit is this row's own leak. */
const sentinel = "not-a-secret-7Qp2xV9mKd4LsTw8";
/** The entry the service's environment holds for `database_url`, which the driver sets. */
const databaseEntry = `DATABASE_URL=postgres://dispatch:${sentinel}@127.0.0.1:5999/dispatch`;

/** A program first on PATH that appends its own arguments to `record` and then execs the real
 *  `name`, so the chain runs as it would and what each step was given is kept. A held start with
 *  settings runs the interpreter `python3` reports as sys.executable (lib/rig.sh), which under
 *  `exec -a "$0"` is this recorder's own path, so the recorder still reads held-port.py's
 *  arguments. */
function recorder(bin: string, name: string, real: string, record: string): void {
  const path = join(bin, name);
  writeFileSync(
    path,
    // `cat /proc/self/cmdline` reads cat's own, so the shell reads its own by pid.
    `#!/bin/bash\ncat "/proc/$$/cmdline" >>${JSON.stringify(record)}\nprintf '\\n' >>${JSON.stringify(record)}\nexec -a "$0" ${JSON.stringify(real)} "$@"\n`
  );
  chmodSync(path, 0o755);
}

/** Every argument vector of `pid` and of each process under it, as /proc holds them now. */
function cmdlines(pid: number): string[] {
  const of = (each: number): string => {
    try {
      return readFileSync(`/proc/${each}/cmdline`, "utf8").replaceAll("\0", " ");
    } catch {
      return "";
    }
  };
  const children = (each: number): number[] => {
    try {
      return readdirSync(`/proc/${each}/task`)
        .flatMap((task) => readFileSync(`/proc/${each}/task/${task}/children`, "utf8").split(/\s+/))
        .filter((word) => word !== "")
        .map(Number);
    } catch {
      return [];
    }
  };
  const seen: string[] = [];
  const walk = (each: number): void => {
    seen.push(of(each));
    for (const child of children(each)) walk(child);
  };
  walk(pid);
  return seen;
}

/** What the recorders run, read before any row puts a directory of its own first on PATH
 *  (docs/testing/bun-tests.md). The rows that drive them run only where hostGate finds both. */
const realPython = hostTool("python3");
const realEnv = hostTool("env");

/** The scratch of each drive, removed after its row whatever the row did. */
const driveDirs = temporaryDirectories("start-settings-drive");

/** Runs `body` under bash in a directory of its own and answers what the chain was given: every
 *  recorded argument vector, every live one of the service and its children, the service's own
 *  environment (/proc/<pid>/environ, which this user reads), and the driver's output. The service
 *  writes its own pid to `pid`. */
function drive(label: string, body: string): { argv: string[]; environ: string[]; out: string } {
  if (realPython === null || realEnv === null) {
    throw new Error("a drive runs only where hostGate found python3 and env");
  }
  const dir = driveDirs(label);
  const bin = join(dir, "bin");
  const record = join(dir, "record");
  mkdirSync(bin, { recursive: true });
  mkdirSync(join(dir, "evidence", "logs"), { recursive: true });
  writeFileSync(record, "");
  recorder(bin, "python3", realPython, record);
  recorder(bin, "env", realEnv, record);
  // Under the recorder's `exec -a "$0"`, CPython takes the recorder's path for its own and looks for
  // its libraries from there. A standalone CPython 3.10 finds none and stops; 3.11 and later warn.
  // A pyvenv.cfg beside the recorder's directory names the interpreter's own directory as its home,
  // where CPython then finds them, as it does for a virtual environment, and sys.executable stays
  // the recorder's path.
  writeFileSync(join(dir, "pyvenv.cfg"), `home = ${dirname(realpathSync(realPython))}\n`);
  const driver = join(dir, "driver.sh");
  writeFileSync(
    driver,
    `#!/usr/bin/env bash
set -euo pipefail
root=${JSON.stringify(repoRoot)}
work=${JSON.stringify(dir)}
evidence=${JSON.stringify(join(dir, "evidence"))}
timeout_hook=""
note() { printf 'note: %s\\n' "$*" >&2; }
fail() { printf 'fail: %s\\n' "$*" >&2; exit 1; }
# shellcheck source=/dev/null
. "$root/scripts/e2e/lib/rig.sh"
sentinel=${JSON.stringify(sentinel)}
database_url="postgres://dispatch:$sentinel@127.0.0.1:5999/dispatch"
# The service: it writes its pid and then waits, so its arguments can be read while it runs. It
# writes the pid last, from the program it then waits in, and execs nothing after: a pid written
# before an exec can be read while that exec's environment still reads empty (untilExecDone,
# lib/own-group.ts). It waits in bash's own read, on a fifo it holds open at both ends, for at
# most 600 s. It is given the descriptor a held start hands over and never binds a port itself.
service="$work/service.sh"
cat >"$service" <<'SERVICE'
#!/usr/bin/env bash
mkfifo "$1.hold"
printf '%s\\n' "$$" >"$1"
read -r -t 600 _ <>"$1.hold"
SERVICE
chmod 755 "$service"
${body}
`
  );
  chmodSync(driver, 0o755);
  const ran = spawnSync("bash", [driver], {
    cwd: dir,
    encoding: "utf8",
    env: { HOME: dir, PATH: `${bin}:${process.env.PATH ?? ""}`, TMPDIR: dir },
    timeout: 120_000,
  });
  let out = `${ran.stdout ?? ""}${ran.stderr ?? ""}`;
  try {
    out += `service log: ${readFileSync(join(dir, "evidence", "logs", "service.log"), "utf8")}`;
  } catch {
    out += "service log: none";
  }
  let pid = 0;
  try {
    pid = Number(readFileSync(join(dir, "pid"), "utf8").trim());
  } catch {
    // The driver failed before the service wrote its pid; `out` says why.
  }
  const live = Number.isFinite(pid) && pid > 0 ? cmdlines(pid) : [];
  let environ: string[] = [];
  try {
    if (pid > 0)
      environ = readFileSync(`/proc/${pid}/environ`, "utf8")
        .split("\0")
        .filter((entry) => entry !== "");
  } catch {
    // The service ended before it was read; the rows below then find no setting.
  }
  const recorded = readFileSync(record, "utf8")
    .split("\n")
    .map((line) => line.replaceAll("\0", " "))
    .filter((line) => line !== "");
  try {
    if (pid > 0) process.kill(pid, "SIGKILL");
  } catch {
    // It ended on its own; nothing to stop.
  }
  // The driver's shell is gone but what it started is not: whatever still holds the run's directory
  // in its arguments is stopped with the rest.
  spawnSync("pkill", ["-f", dir], { timeout: 10_000 });
  return { argv: [...recorded, ...live], environ, out };
}

// The rows read /proc/<pid>/cmdline and /proc/<pid>/environ and run bash, python3, env, sleep and
// mkfifo. A host without them skips the rows outside CI, naming what it lacks, and fails each by name
// under GITHUB_ACTIONS (hostGate).
const host = hostGate({
  programs: ["bash", "python3", "env", "sleep", "mkfifo"],
  reason:
    process.platform === "linux"
      ? ""
      : `They read /proc, which this host's ${process.platform} does not have; they run on linux.`,
});

host.describe("a setting an e2e script gives a service is in no process's arguments", () => {
  // A start that writes its settings as `env -i NAME=value` arguments, which is the control:
  // `env -i NAME=value… command` puts each value in env's own arguments, where the reader must find
  // the sentinel. Without this the row's clean readings below would say nothing about the reader.
  test("control: a start that writes its settings as arguments leaks them, and the reader sees it", () => {
    const { argv, out } = drive(
      "control",
      `start_process service env -i PATH="$PATH" DATABASE_URL="$database_url" "$service" "$work/pid"
until_true 30 "the service to write its pid" test -s "$work/pid"`
    );
    expect({ leaked: argv.some((line) => line.includes(sentinel)), out }).toMatchObject({
      leaked: true,
    });
  });

  // A start that gives its settings through the environment, and no setting it was not given: the
  // service's own environment holds DATABASE_URL with the sentinel, and not the driver's HOME.
  test("a plain start gives its settings through the environment alone", () => {
    const { argv, environ, out } = drive(
      "plain",
      `start_with_settings service PATH="$PATH" DATABASE_URL="$database_url" -- "$service" "$work/pid"
until_true 30 "the service to write its pid" test -s "$work/pid"`
    );
    expect({
      leaked: argv.filter((line) => line.includes(sentinel)),
      read: argv.length > 0,
      given: environ.includes(databaseEntry),
      inherited: environ.filter((entry) => entry.startsWith("HOME=")),
      out,
    }).toMatchObject({ leaked: [], read: true, given: true, inherited: [] });
  });

  // The held shape, through the real held-port.py: the helper holds the port, writes it and execs
  // the service, and the setting is its environment, named to it alone (--pass).
  const heldStart = (label: string) => {
    const { argv, environ, out } = drive(
      label,
      `start_held service service_port LISTEN_FD --setting PATH="$PATH" \\
  --setting DATABASE_URL="$database_url" -- "$service" "$work/pid"
until_true 30 "the service to write its pid" test -s "$work/pid"`
    );
    const helper = argv.filter((line) => line.includes("held-port.py"));
    expect({
      leaked: argv.filter((line) => line.includes(sentinel)),
      namedToTheHelper: helper.some((line) => line.includes("--pass DATABASE_URL")),
      given: environ.includes(databaseEntry),
      descriptor: environ.includes("LISTEN_FD=3"),
      inherited: environ.filter((entry) => entry.startsWith("HOME=")),
      out,
    }).toMatchObject({
      leaked: [],
      namedToTheHelper: true,
      given: true,
      descriptor: true,
      inherited: [],
    });
  };
  test("a held start gives its settings through the environment alone, naming them to held-port.py", () =>
    heldStart("held"));

  // The same start where this process's first python3 on PATH is a version manager's shim. Under a
  // HOME with none of its configuration, as the driver's is, such a shim looks python3 up on PATH
  // again, where the recorder is first, and stops that recursion, as mise's does.
  describe("with a version manager's shim first on this process's PATH", () => {
    restoreEnvironment(["PATH"]);
    test("a held start gives its settings the same way", () => {
      const shim = driveDirs("held-shim");
      writeFileSync(
        join(shim, "python3"),
        `#!/bin/bash
if [ "\${SHIM_DEPTH:-0}" -ge 3 ]; then echo "shim fallback recursion detected for python3" >&2; exit 1; fi
export SHIM_DEPTH=$(( \${SHIM_DEPTH:-0} + 1 ))
exec python3 "$@"
`
      );
      chmodSync(join(shim, "python3"), 0o755);
      process.env.PATH = `${shim}:${process.env.PATH ?? ""}`;
      heldStart("held-through-shim");
    });
  });

  // The control for the held shape: the same start written with `env -i NAME=value` after its --,
  // which the reader must find in held-port.py's own arguments, where it stays until the helper
  // execs.
  test("control: a held start that writes its settings after -- leaks them into held-port.py's arguments", () => {
    const { argv, out } = drive(
      "held-control",
      `start_held service service_port LISTEN_FD -- \\
  env -i PATH="$PATH" LISTEN_FD=3 DATABASE_URL="$database_url" "$service" "$work/pid"
until_true 30 "the service to write its pid" test -s "$work/pid"`
    );
    const helper = argv.filter((line) => line.includes("held-port.py"));
    expect({ leaked: helper.some((line) => line.includes(sentinel)), out }).toMatchObject({
      leaked: true,
    });
  });
});

/** A name whose expanded value is a credential; a name that ends in _FILE names a path instead. */
const secretName = /(?:DATABASE_URL|DSN|TOKEN|PASSWORD|SECRET|PEM|PEM_B64|SEED|_KEY)$/;
const nodes = (node: ShellNode | undefined, key: string): ShellNode[] =>
  (node?.[key] as ShellNode[] | undefined) ?? [];
const child = (node: ShellNode | undefined, key: string): ShellNode | undefined =>
  node?.[key] as ShellNode | undefined;
const value = (node: ShellNode | undefined): string => (node?.Value as string | undefined) ?? "";
const lineOf = (node: ShellNode): number => (child(node, "Pos")?.Line as number | undefined) ?? 0;
const sourceOf = (text: Buffer, node: ShellNode): string =>
  text
    .subarray(child(node, "Pos")?.Offset as number, child(node, "End")?.Offset as number)
    .toString();

/** The commands that put nothing in any process's arguments, and so are passed over: `echo`,
 *  `read`, `printf -v`, and `printf` written as the bare command word, builtins whose words stay
 *  in the shell (`command printf`, `env printf` and a path to a printf stay read). An assignment
 *  before a command (`NAME=v cmd`) and a declaration (`export`, `local`, `declare`, `typeset`,
 *  `readonly`) are no simple command in the syntax tree. Every other simple command is read, a
 *  function call, a builtin and `exec` included. */
function passedOver(
  command: string | undefined,
  option: string | undefined,
  bare: boolean
): boolean {
  return (
    command === "echo" ||
    command === "read" ||
    (command === "printf" && (bare || /^-v/.test(option ?? "")))
  );
}

/** The settings channels: the words a start gives a service's environment alone, never a
 *  process's arguments (docs/lib/source-scan.md lists them), each with the one file whose
 *  definition the doc cites. `setting_flags K=V…` (lib/rig.sh:190-194) makes each of its words a
 *  `--setting` value. `start_with_settings NAME K=V… --` (lib/rig.sh:175-183), `exec_with_env
 *  K=V… --` (packages/envoy/scripts/lib/exec-env.sh:50-56, the export at :111), `isolated_exec
 *  KEEP K=V… --` (envoy-session-delivery.sh:607-617, the export at :614) and `isolated K=V… --`
 *  (nats-callout-sessions.sh:559-568, the export at :563) export each word before their first
 *  `--`. `start_held` and `start_kept` (lib/rig.sh:222-225, :291-293) run `_held_exec`, which
 *  exports the word after each `--setting` before their first `--` (:238-247) through
 *  exec_with_env (:267). */
const channels: Readonly<Record<string, string>> = {
  setting_flags: "scripts/e2e/lib/rig.sh",
  start_with_settings: "scripts/e2e/lib/rig.sh",
  start_held: "scripts/e2e/lib/rig.sh",
  start_kept: "scripts/e2e/lib/rig.sh",
  exec_with_env: "packages/envoy/scripts/lib/exec-env.sh",
  isolated_exec: "scripts/e2e/envoy-session-delivery.sh",
  isolated: "scripts/e2e/nats-callout-sessions.sh",
};

/** The words of a command that a settings channel gives the service's environment. A command is
 *  a channel only where `cited` says the scan's one definition of its name is in the file
 *  `channels` cites. Its leading operands (the service's name, port and descriptor, or
 *  isolated_exec's KEEP) are taken by position, so one that may be no word or many (oneWord)
 *  leaves no channel. The channel ends at the command's first literal `--`, or before it at the
 *  first word that may be no word, many words or `--`, a `--setting` value included: the
 *  wrapper's settings may end there, so that word and each after it is read as any other. An
 *  exporting wrapper's word must be a setting with a literal name (literalSetting). A splice of
 *  an array is a word of the channel only where `shapeOf` says every write of the array the
 *  reader sees can put no `--` there: a list of settings for the exporting wrappers, `--setting`
 *  pairs for start_held and start_kept. */
function channelOf(
  args: readonly ShellNode[],
  literals: readonly (string | undefined)[],
  shapeOf: (array: string) => number,
  cited: (command: string) => boolean
): Set<number> {
  const words = new Set<number>();
  const command = literals[0];
  if (command === undefined || !cited(command)) return words;
  if (command === "setting_flags") {
    for (let at = 1; at < args.length; at++) words.add(at);
    return words;
  }
  const held = command === "start_held" || command === "start_kept";
  const from = held ? 4 : command === "start_with_settings" || command === "isolated_exec" ? 2 : 1;
  for (let at = 1; at < from; at++) {
    const operand = args[at];
    if (operand === undefined || !oneWord(operand)) return words;
  }
  const end = literals.indexOf("--", from);
  if (end < 0) return words;
  for (let at = from; at < end; at++) {
    const word = args[at] as ShellNode;
    const splice = wholeSplice(word);
    if (held && literals[at] === "--setting") {
      const setting = args[at + 1];
      if (at + 1 >= end || setting === undefined || !oneWord(setting)) break;
      words.add(++at);
      continue;
    }
    if (splice !== undefined && (shapeOf(splice) & (held ? pairsShape : settingsShape)) !== 0) {
      words.add(at);
      continue;
    }
    if (held) {
      if (!oneWord(word) || mayBeDashes(word)) break;
      continue;
    }
    if (!literalSetting(word)) break;
    words.add(at);
  }
  return words;
}

/** Whether bash gives a word as exactly one word: no expansion outside quotes, which splits, no
 *  expansion that gives a word of its own for each value even in quotes (manyWords), no glob
 *  character outside quotes, and no brace expansion. */
function oneWord(word: ShellNode): boolean {
  const found = tokens(word);
  if (found.some((token) => "expansion" in token && !token.quoted)) return false;
  if (expansionsIn(word).some(manyWords)) return false;
  if (found.some((token) => "char" in token && !token.quoted && /[*?[]/.test(token.char)))
    return false;
  return braces(found)?.length === 1;
}

/** Whether an expansion gives a word of its own for each value even in quotes, and so may give
 *  no word or many: `"$@"` and `"${a[@]}"` with any operator, the keys `"${!a[@]}"`, the names
 *  `"${!prefix@}"`, and an indirect `"${!x}"`, which is `"${a[@]}"` where x holds `a[@]`. A
 *  count (`"${#a[@]}"`), a `*` join and the last argument (`"${!#}"`) are one word. */
function manyWords(part: ShellNode): boolean {
  if (part.Type !== "ParamExp" || part.Length) return false;
  const name = value(child(part, "Param"));
  const index = literalWord(child(part, "Index"));
  if (part.Names !== undefined) return part.Names === "@";
  if (part.Excl) return index === undefined ? name !== "#" : index !== "*";
  return name === "@" || index === "@";
}

/** The channel shapes of an array, as a mask: a list of settings, or of `--setting` pairs. */
const settingsShape = 1;
const pairsShape = 2;

/** The shapes the words of one array assignment have. A list of settings is one whose every
 *  word is a setting with a literal name (literalSetting); a list of pairs is `--setting` and
 *  such a setting in turn. In neither can a word be `--` once bash expands it. */
function shapeOfWords(
  words: readonly ShellNode[],
  reading: Reading,
  scope: string,
  assignment: ShellNode
): number {
  let shape = 0;
  if (
    words.every(
      (word) =>
        literalSetting(word) ||
        (wholeArguments(word) && forwardedSettings(reading, scope, assignment))
    )
  )
    shape |= settingsShape;
  if (
    words.length % 2 === 0 &&
    words.every((word, at) =>
      at % 2 === 0 ? literalWord(word) === "--setting" : literalSetting(word)
    )
  )
    shape |= pairsShape;
  return shape;
}

/** A quoted whole positional list; unlike "$*", each argument remains a separate word. */
function wholeArguments(word: ShellNode): boolean {
  const parts = nodes(word, "Parts");
  const quoted =
    parts.length === 1 && parts[0]?.Type === "DblQuoted" ? nodes(parts[0], "Parts") : [];
  const part = quoted.length === 1 ? quoted[0] : undefined;
  return (
    part?.Type === "ParamExp" &&
    value(child(part, "Param")) === "@" &&
    !part.Excl &&
    !part.Length &&
    !part.Width &&
    !part.Slice &&
    !part.Repl &&
    !part.Names &&
    !part.Exp
  );
}

/** The one positional argument a quoted command word expands, if its position is literal. */
function positionalCommand(word: ShellNode): number | undefined {
  if (!oneWord(word)) return undefined;
  const pieces = tokens(word);
  const token = pieces[0];
  if (pieces.length !== 1 || token === undefined || !("expansion" in token)) return undefined;
  const part = token.expansion;
  const name = value(child(part, "Param"));
  if (
    part.Type !== "ParamExp" ||
    part.Excl ||
    part.Length ||
    part.Width ||
    part.Index ||
    part.Exp ||
    part.Slice ||
    part.Repl ||
    part.Names ||
    !/^[1-9]\d*$/.test(name)
  )
    return undefined;
  const position = Number(name);
  return Number.isSafeInteger(position) ? position : undefined;
}

/** A quoted indirect positional parameter is one word when every call names a bare variable,
 * rather than an array splice such as `array[@]`. */
function oneCallWord(reading: Reading, scope: string, word: ShellNode): boolean {
  if (oneWord(word)) return true;
  const pieces = tokens(word);
  const token = pieces[0];
  if (pieces.length !== 1 || token === undefined || !("expansion" in token) || !token.quoted)
    return false;
  const part = token.expansion;
  const position = value(child(part, "Param"));
  if (
    part.Type !== "ParamExp" ||
    !part.Excl ||
    part.Index ||
    part.Length ||
    part.Width ||
    part.Slice ||
    part.Repl ||
    part.Names ||
    !/^[1-9]\d*$/.test(position)
  )
    return false;
  const alternate = child(part, "Exp");
  if (
    alternate !== undefined &&
    (!["-", ":-"].includes(String(alternate.Op)) || child(alternate, "Word") !== undefined)
  )
    return false;
  return namedByCalls(reading, position, scope) !== undefined;
}

/** The sole shift on the path to a use, if it is an unconditional earlier statement in the same
 * sequential block. A shift inside a loop may run more than once, so it gives no fixed offset. */
function shiftBefore(definition: ShellNode, use: ShellNode): number | undefined {
  const offset = child(use, "Pos")?.Offset as number | undefined;
  if (offset === undefined) return undefined;
  const shifts: ShellNode[] = [];
  let repeated = false;
  const contains = (candidate: unknown): boolean => {
    if (typeof candidate !== "object" || candidate === null || Array.isArray(candidate))
      return false;
    const node = candidate as ShellNode;
    const begin = child(node, "Pos")?.Offset as number | undefined;
    const end = child(node, "End")?.Offset as number | undefined;
    return begin !== undefined && end !== undefined && begin <= offset && offset < end;
  };
  const visit = (value: unknown, inLoop: boolean): void => {
    if (Array.isArray(value)) {
      const at = value.findIndex(contains);
      if (at < 0) return;
      for (const previous of value.slice(0, at)) {
        const command = child(previous as ShellNode, "Cmd");
        if (command?.Type === "CallExpr" && literalWord(nodes(command, "Args")[0]) === "shift") {
          shifts.push(command);
          if (inLoop) repeated = true;
        }
      }
      visit(value[at], inLoop);
      return;
    }
    if (typeof value !== "object" || value === null || !contains(value)) return;
    const node = value as ShellNode;
    const nestedLoop =
      inLoop || ["WhileClause", "ForClause", "CStyleLoop"].includes(String(node.Type));
    for (const next of Object.values(node)) visit(next, nestedLoop);
  };
  visit(child(definition, "Body"), false);
  if (repeated || shifts.length !== 1) return undefined;
  const args = nodes(shifts[0], "Args");
  const count = args.length === 1 ? "1" : args.length === 2 ? literalWord(args[1]) : undefined;
  if (count === undefined || !/^\d+$/.test(count)) return undefined;
  const parsed = Number(count);
  return Number.isSafeInteger(parsed) ? parsed : undefined;
}

/** The literal shift before a use of a function's arguments, and every visible direct call.
 * An unknown call, position or argument move gives no proof. */
function forwardedCalls(
  reading: Reading,
  scope: string,
  assignment: ShellNode
): { calls: ShellNode[][]; skip: number } | undefined {
  if (!scope.startsWith("function ")) return undefined;
  const name = scope.slice("function ".length);
  const defs = reading.functionNodes.get(name) ?? [];
  const calls = reading.callWords.get(name) ?? [];
  const scopes = reading.callScopes.get(name) ?? [];
  if (
    defs.length !== 1 ||
    calls.length === 0 ||
    scopes.length !== calls.length ||
    reading.mentioned.has(name)
  )
    return undefined;
  let skip = 0;
  const moves = reading.moves.get(scope) ?? 0;
  if (moves !== 0) {
    if (moves !== 1) return undefined;
    const shifted = shiftBefore(defs[0] as ShellNode, assignment);
    if (shifted === undefined) return undefined;
    skip = shifted;
  }
  if (
    !calls.every(
      (args, index) =>
        args.length >= skip &&
        args.slice(0, skip).every((word) => oneCallWord(reading, scopes[index] ?? "", word))
    )
  )
    return undefined;
  return { calls, skip };
}

/** Proves every word in the forwarded tail is a setting at every visible call. */
function forwardedSettings(reading: Reading, scope: string, assignment: ShellNode): boolean {
  const forwarded = forwardedCalls(reading, scope, assignment);
  return (
    forwarded !== undefined &&
    forwarded.calls.every((args) => args.slice(forwarded.skip).every(literalSetting))
  );
}

/** Whether a word may be `--` once bash expands it: one that holds an expansion before any text
 *  other than `-`. */
function mayBeDashes(word: ShellNode): boolean {
  for (const token of tokens(word)) {
    if ("expansion" in token) return true;
    if (token.char !== "-") return false;
  }
  return literalWord(word) === "--";
}

/** The array a word splices whole and quoted (`"${name[@]}"`), or undefined. */
function wholeSplice(word: ShellNode): string | undefined {
  const parts = nodes(word, "Parts");
  const quoted =
    parts.length === 1 && parts[0]?.Type === "DblQuoted" ? nodes(parts[0], "Parts") : [];
  const part = quoted.length === 1 ? quoted[0] : undefined;
  const index = literalWord(child(part, "Index"));
  if (part?.Type !== "ParamExp" || index !== "@") return undefined;
  if (part.Excl || part.Length || part.Width || part.Slice || part.Repl || part.Names || part.Exp)
    return undefined;
  return value(child(part, "Param"));
}

/** One character of a word's text, or one expansion, each with whether a quote or a backslash
 *  keeps it from being read as shell syntax. */
type Token =
  | { readonly char: string; readonly quoted: boolean }
  | { readonly expansion: ShellNode; readonly quoted: boolean };

/** The text bash makes of a `$'…'` quote. */
function ansiC(text: string): string {
  const named: Record<string, string> = {
    a: "\x07",
    b: "\b",
    e: "\x1b",
    E: "\x1b",
    f: "\f",
    n: "\n",
    r: "\r",
    t: "\t",
    v: "\v",
    "\\": "\\",
    "'": "'",
    '"': '"',
    "?": "?",
  };
  return text.replace(
    /\\(?:([abeEfnrtv\\'"?])|([0-7]{1,3})|x([0-9A-Fa-f]{1,2})|u([0-9A-Fa-f]{1,4})|U([0-9A-Fa-f]{1,8})|c(.))/gs,
    (whole, simple, octal, hex, short, long, control) => {
      if (simple !== undefined) return named[simple] ?? whole;
      if (octal !== undefined) return String.fromCharCode(Number.parseInt(octal, 8) & 0xff);
      if (hex !== undefined) return String.fromCharCode(Number.parseInt(hex, 16));
      if (short !== undefined || long !== undefined)
        return String.fromCodePoint(Number.parseInt(short ?? long, 16));
      return String.fromCharCode((control as string).charCodeAt(0) & 0x1f);
    }
  );
}

/** The tokens of `word` before expansion. */
function tokens(word: ShellNode, quoted = false): Token[] {
  return nodes(word, "Parts").flatMap((part): Token[] => {
    if (part.Type === "Lit") {
      const raw = value(part);
      const found: Token[] = [];
      for (let at = 0; at < raw.length; at++) {
        const char = raw[at] ?? "";
        const next = raw[at + 1];
        if (char === "\\" && next !== undefined && (!quoted || /[$`"\\\n]/.test(next))) {
          at++;
          if (next !== "\n") found.push({ char: next, quoted: true });
        } else found.push({ char, quoted });
      }
      return found;
    }
    if (part.Type === "SglQuoted")
      return [...(part.Dollar ? ansiC(value(part)) : value(part))].map((char) => ({
        char,
        quoted: true,
      }));
    if (part.Type === "DblQuoted") return tokens(part, true);
    return [{ expansion: part, quoted }];
  });
}

/** The most texts one word is read as; past it, the word is refused. */
const mostTexts = 64;
const bare = (token: Token | undefined, char: string): boolean =>
  token !== undefined && "char" in token && !token.quoted && token.char === char;

/** The texts bash makes of `text` by brace expansion (`{a,b}`, `{1..3}`), or undefined past
 *  mostTexts. A brace that is no expansion stays as it is. */
function braces(text: readonly Token[]): Token[][] | undefined {
  for (let open = 0; open < text.length; open++) {
    if (!bare(text[open], "{")) continue;
    let depth = 0;
    let close = -1;
    const commas: number[] = [];
    for (let at = open; at < text.length && close < 0; at++) {
      if (bare(text[at], "{")) depth++;
      else if (bare(text[at], "}") && --depth === 0) close = at;
      else if (depth === 1 && bare(text[at], ",")) commas.push(at);
    }
    if (close < 0) continue;
    const inner = text.slice(open + 1, close);
    const plain = inner.every((token) => "char" in token && !token.quoted)
      ? inner.map((token) => ("char" in token ? token.char : "")).join("")
      : undefined;
    const sequence = /^(-?\d+|[A-Za-z])\.\.(-?\d+|[A-Za-z])(?:\.\.-?\d+)?$/.exec(plain ?? "");
    let options: Token[][];
    if (commas.length > 0)
      options = [open, ...commas].map((from, index) =>
        text.slice(from + 1, [...commas, close][index])
      );
    else if (sequence !== null) {
      const [from, to] = [sequence[1] ?? "", sequence[2] ?? ""];
      const numeric = /^-?\d+$/.test(from) && /^-?\d+$/.test(to);
      const first = numeric ? Number(from) : from.charCodeAt(0);
      const last = numeric ? Number(to) : to.charCodeAt(0);
      if (Math.abs(last - first) >= mostTexts) return undefined;
      options = [];
      for (
        let step = first;
        first <= last ? step <= last : step >= last;
        step += first <= last ? 1 : -1
      )
        options.push(
          [...(numeric ? String(step) : String.fromCharCode(step))].map((char) => ({
            char,
            quoted: false,
          }))
        );
    } else continue;
    const expanded: Token[][] = [];
    for (const option of options) {
      const each = braces([...text.slice(0, open), ...option, ...text.slice(close + 1)]);
      if (each === undefined || expanded.push(...each) > mostTexts) return undefined;
    }
    return expanded;
  }
  return [[...text]];
}

/** Whether a word, or the word of a `${x…word}` in it, holds an `=` that is text: brace
 *  expansion makes no `=`, so a word without one gives no setting in any text it makes. */
function holdsEquals(word: ShellNode): boolean {
  return tokens(word).some((token) => {
    if ("char" in token) return token.char === "=";
    const alternate = child(child(token.expansion, "Exp"), "Word");
    return alternate !== undefined && holdsEquals(alternate);
  });
}

/** The texts a word can make, as bash makes them: each `${x…word}` as the variable or as its
 *  word, and each brace expansion expanded. Undefined past mostTexts. A word that holds no `=`
 *  (holdsEquals) is its one unexpanded text, as it gives no setting in any text. */
function texts(word: ShellNode, quoted = false): Token[][] | undefined {
  if (!holdsEquals(word)) return [tokens(word, quoted)];
  let made: Token[][] = [[]];
  for (const token of tokens(word, quoted)) {
    let options: Token[][] = [[token]];
    const alternate =
      "expansion" in token ? child(child(token.expansion, "Exp"), "Word") : undefined;
    if (alternate !== undefined) {
      const inner = texts(alternate, token.quoted);
      if (inner === undefined) return undefined;
      options = [[token], ...inner];
    }
    made = made.flatMap((before) => options.map((option) => [...before, ...option]));
    if (made.length > mostTexts) return undefined;
  }
  const expanded: Token[][] = [];
  for (const text of made) {
    const each = braces(text);
    if (each === undefined || expanded.push(...each) > mostTexts) return undefined;
  }
  return expanded;
}

/** The literal text of a word that holds no expansion, or undefined. */
function literalWord(word: ShellNode | undefined): string | undefined {
  if (word === undefined) return undefined;
  const found = tokens(word);
  return found.every((token) => "char" in token)
    ? found.map((token) => ("char" in token ? token.char : "")).join("")
    : undefined;
}

const identifierChar = (token: Token | undefined): boolean =>
  token !== undefined && "char" in token && /[A-Za-z0-9_]/.test(token.char);

/** The settings one text of a word gives: each secret-named `NAME=` whose name is literal text
 *  and whose value expands (a value written whole is in the repository already), and whether an
 *  `=` follows a name that an expansion builds, which may be any name at run time. An option's
 *  letters glued before the name (`-eNAME=`) are not part of it. In a value (`dangling`), a
 *  `NAME=` that ends the text counts too, since a later join gives it its value; and a
 *  secret-named name that an expansion follows before any `=` is `joined`, since that
 *  expansion may supply the `=`. A name that is secret-named only once upper-cased is `cased`,
 *  which `${x^^}` makes a setting, and a secret-named name that stands before such an `=` with
 *  other text between is `near`, which a replacement (`${x/ /}`) may join to it. */
function settingsOf(
  text: readonly Token[],
  dangling = false
): {
  secrets: string[];
  cased: string[];
  near: string[];
  built?: "variable" | "other";
  joined?: string;
} {
  const secrets: string[] = [];
  const cased: string[] = [];
  const near: string[] = [];
  let built: "variable" | "other" | undefined;
  let joined: string | undefined;
  const nameBefore = (at: number): { name: string; start: number; before: Token | undefined } => {
    let start = at;
    while (start > 0 && identifierChar(text[start - 1])) start--;
    const before = text[start - 1];
    let name = text
      .slice(start, at)
      .map((each) => ("char" in each ? each.char : ""))
      .join("");
    if (before !== undefined && "char" in before && before.char === "-")
      name = name.replace(/^[a-z]+(?=[A-Z_])/, "");
    return { name, start, before };
  };
  text.forEach((token, at) => {
    if ("expansion" in token) {
      const { name } = nameBefore(at);
      if (name !== "" && secretName.test(name)) joined ??= name;
      return;
    }
    if (token.char !== "=") return;
    const { name, start, before } = nameBefore(at);
    if (before !== undefined && "expansion" in before) {
      built ??= before.expansion.Type === "ParamExp" ? "variable" : "other";
      return;
    }
    const value = text.slice(at + 1);
    if (!value.some((each) => "expansion" in each) && !(dangling && value.length === 0)) return;
    if (name !== "" && secretName.test(name)) secrets.push(name);
    else if (secretName.test(name.toUpperCase())) cased.push(name.toUpperCase());
    for (let end = start; end > 0; ) {
      const run = nameBefore(end);
      if (run.name !== "" && secretName.test(run.name)) near.push(run.name);
      end = run.start === end ? end - 1 : run.start;
    }
  });
  return { secrets, cased, near, built, joined };
}

/** What a variable, an array or a function's arguments may hold: the secret-named settings, the
 *  names that upper-casing makes secret-named (`cased`), the secret-named names that end a word
 *  or stand before a later `=` (`tails`), which a join or a replacement may make a setting, the
 *  words the reader cannot read, and whether a word of it names a program that runs text as shell
 *  (`runs`: bash, sh, eval, trap, mapfile, xargs), so that a command whose command word expands
 *  it may run text the reader cannot read. */
interface Taint {
  names: Set<string>;
  cased: Set<string>;
  tails: Set<string>;
  unread: Set<string>;
  runs: boolean;
}
const clean = (): Taint => ({
  names: new Set(),
  cased: new Set(),
  tails: new Set(),
  unread: new Set(),
  runs: false,
});
const tainted = (taint: Taint): boolean =>
  taint.names.size > 0 || taint.cased.size > 0 || taint.tails.size > 0 || taint.unread.size > 0;

/** Adds `from` to `into`; answers whether `into` changed. */
function absorb(into: Taint, from: Taint): boolean {
  const sizes = (taint: Taint): number =>
    taint.names.size + taint.cased.size + taint.tails.size + taint.unread.size;
  const size = sizes(into);
  for (const name of from.names) into.names.add(name);
  for (const name of from.cased) into.cased.add(name);
  for (const name of from.tails) into.tails.add(name);
  for (const piece of from.unread) into.unread.add(piece);
  const runs = into.runs || from.runs;
  const changed = size !== sizes(into) || runs !== into.runs;
  into.runs = runs;
  return changed;
}

/** The programs that run text as shell, by the name a command word gives them. */
const shells = /^(?:.*\/)?(?:bash|sh|dash|zsh|ksh|mksh)$/;
const runsText = (name: string): boolean =>
  shells.test(name) || ["eval", "trap", "mapfile", "readarray", "xargs"].includes(name);

/** One piece of shell text the reader reads: a scanned file, or a command string that a command
 *  of one hands the shell, with the line its text starts on. */
interface Unit {
  file: string;
  text: Buffer;
  tree: ShellNode;
  line: number;
  /** The function whose arguments `$@` is at the unit's top: a script's own, or a `-c` string's. */
  scope: string;
  /** Scope that runs this literal command string; absent on a file's own unit. */
  owner?: string;
}

/** A source of standard input that encloses a command: a statement whose redirects reach it, or
 *  the left side of a pipe that it stands on the right of. */
type Input = { readonly redirects?: ShellNode; readonly pipe?: ShellNode };

/** Each node of a unit with the function it stands in (the unit's scope at its top) and the
 *  inputs that enclose it. A function's body is walked with none: its callers give its input. */
function commandsOf(
  unit: Unit,
  visit: (node: ShellNode, scope: string, input: readonly Input[]) => void
): void {
  const walk = (node: unknown, scope: string, input: readonly Input[]): void => {
    if (Array.isArray(node)) {
      for (const each of node) walk(each, scope, input);
      return;
    }
    if (typeof node !== "object" || node === null) return;
    const shell = node as ShellNode;
    if (shell.Type === "FuncDecl") {
      visit(shell, scope, input);
      walk(child(shell, "Body"), `function ${value(child(shell, "Name"))}`, []);
      return;
    }
    if ("Pos" in shell) visit(shell, scope, input);
    if (shell.Type === "BinaryCmd" && (shell.Op === "|" || shell.Op === "|&")) {
      walk(child(shell, "X"), scope, input);
      walk(child(shell, "Y"), scope, [...input, { pipe: child(shell, "X") as ShellNode }]);
      return;
    }
    const inner =
      "Cmd" in shell && nodes(shell, "Redirs").length > 0
        ? [...input, { redirects: shell }]
        : input;
    for (const each of Object.values(shell)) if (typeof each === "object") walk(each, scope, inner);
  };
  walk(unit.tree, unit.scope, []);
}

/** What the reader knows of one script and its sourced files, as one namespace: a library's
 *  function writes its caller's variables. A variable declared `local` is its function's own. */
interface Reading {
  variables: Map<string, Taint>;
  /** A nameref with a literal target is that target; one without is unread. */
  aliases: Map<string, string | undefined>;
  /** Every definition of each function, with its file; repeated definitions stay repeated. */
  functions: Map<string, string[]>;
  /** Syntax of each definition and each direct call, for bounded forwarding proofs. */
  functionNodes: Map<string, ShellNode[]>;
  callWords: Map<string, ShellNode[][]>;
  callScopes: Map<string, string[]>;
  /** Number of positional argument moves in each function. */
  moves: Map<string, number>;
  locals: Map<string, Set<string>>;
  /** The channel shapes (channelOf) every write of an array that the reader sees leaves it. */
  shapes: Map<string, number>;
  /** For each command name, each simple command that runs it by that literal word: the
   *  variable name each of its arguments gives as literal text, by position from `$1`, and
   *  undefined for one that is not, or that stands past a word that may make no word or many. */
  calls: Map<string, (string | undefined)[][]>;
  /** The functions (by scope) that move their own arguments, by `shift` or `set`. */
  moved: Set<string>;
  /** The literal text of every word of a scanned unit but the command word of a simple
   *  command: a function named there may run with arguments the reader does not see. */
  mentioned: Set<string>;
  refused: Map<string, string[]>;
  reachable: Set<string>;
  /** The source context's units, for proofs that need top-level declarations. */
  units: readonly Unit[];
}

/** The shapes of `array` as `scope` reads it (Reading.shapes); none for an array the reader sees
 *  no write of, or a nameref whose target it cannot name. */
function shapeOf(reading: Reading, array: string, scope: string): number {
  const key = resolved(reading, array, scope);
  return key === undefined ? 0 : (reading.shapes.get(key) ?? 0);
}

/** Whether `command` is a settings channel here: the scan's one definition of the name is in the
 *  file that `channels` cites, so a scanned function of the same name elsewhere ends it. */
function citedChannel(reading: Reading, command: string): boolean {
  const files = reading.functions.get(command);
  return files?.length === 1 && files[0] === channels[command];
}

/** Whether a word is one setting with a literal name, however bash expands it: `NAME=` in text
 *  first, and one word (oneWord), which no split, glob, brace or quoted `@` splice makes into
 *  none or many. */
function literalSetting(word: ShellNode): boolean {
  return /^[A-Za-z_][A-Za-z0-9_]*=/.test(leadingText(word)) && oneWord(word);
}

/** The key of a variable as `scope` reads it: a function's own for a local, else the global
 *  name. An argument list (`function f`, `script file`, `string file:line`) is its own key, and so
 *  is each position of a function's arguments (`function f#2`, and `function f#*` for a word no
 *  call places; positionsRead). */
function keyOf(reading: Reading, name: string, scope: string): string {
  return reading.locals.get(scope)?.has(name) ? `${scope}:${name}` : name;
}

/** The key a name reaches through its namerefs, or undefined through one whose target the
 *  reader cannot name. */
function resolved(reading: Reading, name: string, scope: string): string | undefined {
  let target: string | undefined = / /.test(name) ? name : keyOf(reading, name, scope);
  for (let hops = 0; hops < 8 && target !== undefined && reading.aliases.has(target); hops++)
    target = reading.aliases.get(target);
  return target;
}

/** A variable's taint, through its nameref. */
function taintOf(reading: Reading, name: string, scope = ""): Taint {
  const target = resolved(reading, name, scope);
  if (target === undefined) return { ...clean(), unread: new Set([`$${name}`]) };
  const known = reading.variables.get(target);
  if (known !== undefined) return known;
  const found = clean();
  reading.variables.set(target, found);
  return found;
}

/** The variable an expansion reads: its name, `scope` for an argument (`${!#}`, the last one,
 *  included), or undefined where it names none by itself: an indirect `${!x}` (readsOf names the
 *  one a function's own argument holds where every call names it), `$_`, which every command
 *  writes, and BASH_REMATCH, which the last `[[ … =~ … ]]` the shell ran wrote, in whichever
 *  function that was. Null for one that reads no value: a count, the names of keys, the attributes
 *  (`@a`), or `${x:+word}`, whose word is read as a text of its own. */
function expanded(part: ShellNode, scope: string): string | null | undefined {
  if (part.Type !== "ParamExp") return null;
  const name = value(child(part, "Param"));
  const index = literalWord(child(part, "Index"));
  const exp = child(part, "Exp");
  const op = exp?.Op;
  if (part.Length || part.Names || op === "+" || op === ":+") return null;
  if (op === "@" && literalWord(child(exp, "Word")) === "a") return null;
  if (part.Excl && name === "#") return scope;
  if (part.Excl) return index === "@" || index === "*" ? null : undefined;
  if (name === "@" || name === "*" || /^\d+$/.test(name)) return scope;
  if (name === "#" || name === "?" || name === "$" || name === "!" || name === "-") return null;
  if (name === "_" || name === "BASH_REMATCH") return undefined;
  return name;
}

/** What a word gives a process's arguments, or a variable it is written to: each secret-named
 *  setting, with the expansion that carries it (`through`), the secret-named names that end one
 *  of its texts (`tails`), and each piece the reader cannot read, with why. A piece is the whole
 *  word (`whole`), named after its command, or one expansion of it; one that a variable or a
 *  substitution brings names the words it brings (`from`). */
interface WordReading {
  found: { name: string; through?: string }[];
  cased: string[];
  tails: string[];
  unread: { text: string; why: string; whole?: boolean; from?: string[] }[];
  runs: boolean;
}

/** The variables an expansion reads (expanded): one by its name; a function's own arguments by
 *  the positions it reads, where the reader places them (positionsRead); or, for an indirect
 *  expansion of a function's own argument (`${!1}`), the variable each call of that function
 *  names there (namedByCalls). Null for one that reads no value; undefined where the reader
 *  cannot name it. */
function readsOf(reading: Reading, part: ShellNode, scope: string): string[] | null | undefined {
  const name = expanded(part, scope);
  if (name === null) return null;
  if (name === scope) return positionsRead(reading, part, scope) ?? [name];
  if (name !== undefined) return [name];
  if (!part.Excl || child(part, "Index") !== undefined) return undefined;
  return (
    namedByCalls(reading, value(child(part, "Param")), scope) ??
    localNameTargets(reading.units, reading, value(child(part, "Param")), scope, part)
  );
}

/** The arguments an expansion of a function's own arguments reads, by position, as the keys a
 *  call writes them under (writes): `$N` reads the words the calls place at N, and `${@:K}` or
 *  `${*:K}` those they place at K or past it; each also reads every word a call could not place
 *  (`#*`), one at or past a word that may make no word or many. Undefined, so that the expansion
 *  reads every argument as one, for `$@`, `$*`, the last argument (`${!#}`), a slice whose offset
 *  is no literal number above 0, and a function that moves its arguments (`shift`, `set`). */
function positionsRead(reading: Reading, part: ShellNode, scope: string): string[] | undefined {
  if (!scope.startsWith("function ") || reading.moved.has(scope) || part.Excl) return undefined;
  const param = value(child(part, "Param"));
  if (/^[1-9]\d*$/.test(param)) return [`${scope}#${param}`, `${scope}#*`];
  const offset = literalWord(child(child(part, "Slice"), "Offset"));
  if ((param !== "@" && param !== "*") || offset === undefined || !/^[1-9]\d*$/.test(offset))
    return undefined;
  const calls = reading.calls.get(scope.slice("function ".length)) ?? [];
  const most = Math.max(0, ...calls.map((call) => call.length));
  const keys = [`${scope}#*`];
  for (let at = Number(offset); at <= most; at++) keys.push(`${scope}#${at}`);
  return keys;
}

/** The variable a function's argument `position` names, where bash names the same one at every
 *  call the reader sees, so that `${!N}` reads it: each call that runs the function by its name
 *  gives that argument as a variable's name in literal text, and no word before it may make no
 *  word or many; the function moves no argument (`shift`, `set`); and the function's name is no
 *  other word of the scan, so no command the reader cannot place (`"$@"`, a variable command
 *  word, a trap's text) runs it with other arguments. The answer is the names the calls give,
 *  read as `$NAME` is, so a setting or an unread word that one of them carries is named through
 *  `${!N}`. Undefined where any of this fails, or where no call is seen. */
function namedByCalls(reading: Reading, position: string, scope: string): string[] | undefined {
  if (!/^[1-9]\d*$/.test(position)) return undefined;
  if (!scope.startsWith("function ") || reading.moved.has(scope)) return undefined;
  const name = scope.slice("function ".length);
  if (!argumentsResolved(reading, scope)) return undefined;
  const calls = reading.calls.get(name) ?? [];
  const names = new Set<string>();
  for (const call of calls) {
    const named = call[Number(position) - 1];
    if (named === undefined) return undefined;
    names.add(named);
  }
  return [...names];
}

/** Whether a function's own arguments are known from its callers: the group holds exactly one
 *  definition of it, the reader sees a call of it by its literal name, and no other word names it,
 *  so no forwarder, trap or variable command word runs it with arguments the reader does not see.
 *  Where they are not, a command word or an indirect name built from its arguments stays unread. */
function argumentsResolved(reading: Reading, scope: string): boolean {
  if (!scope.startsWith("function ")) return false;
  const name = scope.slice("function ".length);
  return (
    (reading.functions.get(name)?.length ?? 0) === 1 &&
    (reading.calls.get(name)?.length ?? 0) > 0 &&
    !reading.mentioned.has(name)
  );
}

/** Whether a word reads its function's own arguments directly: `$N`, `$@`, `$*`, `${!#}`. An
 *  indirect `${!N}` is not one: namedByCalls gives it no name where the arguments are not known,
 *  so it is refused as an expansion this reader cannot name. */
function readsOwnArguments(word: ShellNode, scope: string): boolean {
  if (!scope.startsWith("function ")) return false;
  return expansionsIn(word).some(
    (part) => part.Type === "ParamExp" && expanded(part, scope) === scope
  );
}

/** A local built from literal positional arguments immediately before this expansion can name
 * each target. Anything that could move arguments or change the local leaves the expansion unread. */
function localNameTargets(
  units: readonly Unit[],
  reading: Reading,
  local: string,
  scope: string,
  part: ShellNode
): string[] | undefined {
  if (
    part.Exp ||
    part.Slice ||
    part.Repl ||
    part.Names ||
    part.Length ||
    part.Width ||
    !scope.startsWith("function ") ||
    reading.moved.has(scope) ||
    !reading.locals.get(scope)?.has(local)
  )
    return undefined;
  const functionName = scope.slice("function ".length);
  const defs = reading.functionNodes.get(functionName) ?? [];
  const calls = reading.calls.get(functionName) ?? [];
  if (defs.length !== 1 || calls.length === 0 || reading.mentioned.has(functionName))
    return undefined;
  const statements = nodes(child(child(defs[0], "Body"), "Cmd"), "Stmts");
  const offset = child(part, "Pos")?.Offset as number | undefined;
  if (offset === undefined) return undefined;
  const at = statements.findIndex((statement) => {
    const begin = child(statement, "Pos")?.Offset as number | undefined;
    const end = child(statement, "End")?.Offset as number | undefined;
    return begin !== undefined && end !== undefined && begin <= offset && offset < end;
  });
  // Search backward from the use for the declaration, skipping proven non-clobbering statements.
  let declIdx = at - 1;
  while (declIdx >= 0) {
    const candidate = child(statements[declIdx], "Cmd");
    if (candidate?.Type === "DeclClause" && value(child(candidate, "Variant")) === "local") {
      const args = nodes(candidate, "Args");
      if (
        args.length === 1 &&
        value(child(args[0], "Name")) === local &&
        !reading.aliases.has(keyOf(reading, local, scope))
      )
        break;
    }
    // A statement is transparent if it is an assignment-only CallExpr (no command word) whose
    // targets are all literal names different from the carrier, and whose values contain no
    // executable expansion.
    if (candidate?.Type === "CallExpr" && nodes(candidate, "Args").length === 0) {
      const assigns = nodes(candidate, "Assigns");
      const transparent =
        assigns.length > 0 &&
        assigns.every((assignment) => {
          const target = value(child(assignment, "Name"));
          if (target === local || target === "") return false;
          if (reading.aliases.has(keyOf(reading, target, scope))) return false;
          const idx = child(assignment, "Index");
          if (idx !== undefined) {
            // An indexed write is transparent only on a proven associative array: its subscript
            // is a key, not arithmetic that could change the carrier.
            const key = keyOf(reading, target, scope);
            const isAssociativeDecl = (stmt: ShellNode): boolean => {
              const cmd = child(stmt, "Cmd");
              if (cmd?.Type !== "DeclClause") return false;
              const variant = value(child(cmd, "Variant"));
              if (variant !== "declare" && variant !== "local" && variant !== "typeset")
                return false;
              const flags = nodes(cmd, "Args").filter((arg) => arg.Name === undefined);
              const hasA = flags.some((flag) =>
                /^-[A-Za-z]*A/.test(literalWord(child(flag, "Value")) ?? "")
              );
              const named = nodes(cmd, "Args").filter((arg) => arg.Name !== undefined);
              return (
                hasA &&
                named.some((arg) => keyOf(reading, value(child(arg, "Name")), scope) === key)
              );
            };
            const inFunction = nodes(child(child(defs[0], "Body"), "Cmd"), "Stmts").some(
              isAssociativeDecl
            );
            const inContext = units.some(
              (u) => u.owner === undefined && nodes(u.tree, "Stmts").some(isAssociativeDecl)
            );
            if (!inFunction && !inContext) return false;
          }
          // Check value does not contain executable expansions
          const hasExec = (node: unknown): boolean => {
            if (Array.isArray(node)) return node.some(hasExec);
            if (typeof node !== "object" || node === null) return false;
            const each = node as ShellNode;
            if (["ArithmExp", "ArithmCmd", "CmdSubst", "ProcSubst"].includes(String(each.Type)))
              return true;
            if (each.Type === "ParamExp" && ["=", ":="].includes(String(child(each, "Exp")?.Op)))
              return true;
            return Object.values(each).some(hasExec);
          };
          return !hasExec(child(assignment, "Value")) && !hasExec(child(assignment, "Array"));
        });
      if (transparent) {
        declIdx--;
        continue;
      }
    }
    return undefined;
  }
  if (declIdx < 0) return undefined;
  const previous = child(statements[declIdx], "Cmd");
  if (previous?.Type !== "DeclClause" || value(child(previous, "Variant")) !== "local")
    return undefined;
  const declaration = nodes(previous, "Args");
  if (
    declaration.length !== 1 ||
    value(child(declaration[0], "Name")) !== local ||
    reading.aliases.has(keyOf(reading, local, scope))
  )
    return undefined;
  const expression = child(declaration[0], "Value");
  if (expression === undefined) return undefined;
  const current = child(statements[at], "Cmd");
  if (current?.Type !== "CallExpr" && current?.Type !== "DeclClause") return undefined;
  const couldChange = (node: unknown): boolean => {
    if (Array.isArray(node)) return node.some(couldChange);
    if (typeof node !== "object" || node === null) return false;
    const each = node as ShellNode;
    if (["ArithmExp", "ArithmCmd", "CmdSubst", "ProcSubst"].includes(String(each.Type)))
      return true;
    if (each.Type === "ParamExp" && ["=", ":="].includes(String(child(each, "Exp")?.Op)))
      return true;
    if (each.Name !== undefined && value(child(each, "Name")) === local && each.Type !== "ParamExp")
      return true;
    return Object.values(each).some(couldChange);
  };
  if (couldChange(current)) return undefined;
  let names = [""];
  for (const token of tokens(expression)) {
    if ("char" in token) {
      names = names.map((name) => name + token.char);
      continue;
    }
    const expansion = token.expansion;
    const position = value(child(expansion, "Param"));
    if (
      expansion.Type !== "ParamExp" ||
      expansion.Excl ||
      expansion.Length ||
      expansion.Slice ||
      expansion.Index ||
      expansion.Exp ||
      expansion.Repl ||
      !/^[1-9]\d*$/.test(position)
    )
      return undefined;
    const choices = namedByCalls(reading, position, scope);
    if (choices === undefined || names.length * choices.length > mostTexts) return undefined;
    names = names.flatMap((name) => choices.map((choice) => name + choice));
  }
  if (names.some((name) => !/^[A-Za-z_]\w*$/.test(name))) return undefined;
  const targets = new Set(names);
  // A caller's local can shadow a global in bash's dynamic scope. Include every local with the
  // same name in this source context, rather than treating such a target as a clean global.
  for (const [owner, locals] of reading.locals)
    for (const name of names) if (locals.has(name)) targets.add(`${owner}:${name}`);
  return [...targets];
}

test("an indirect name built past an associative-array write still resolves", () => {
  inTree(
    [
      {
        path: "scripts/e2e/assoc-indirect.sh",
        text: [
          "declare -gA kept=()",
          'run() { local pid_var=${1}_pid; kept[${!2}]=${1}; env "${!pid_var}" true; }',
          'alpha_pid="DATABASE_URL=$url"',
          "run alpha port",
        ].join("\n"),
      },
    ],
    (tree) => {
      expect(startsWithSecretArguments(tree)).toEqual([
        "scripts/e2e/assoc-indirect.sh:3: DATABASE_URL (through ${!pid_var})",
      ]);
      expect(unreadableStarts(tree)).toEqual([]);
    }
  );
});

test("an ordinary indexed write between declaration and use invalidates the proof", () => {
  inTree(
    [
      {
        path: "scripts/e2e/ordinary-index-clobber.sh",
        text: [
          'run() { local name=${1}_pid; a[(name=2)]=x; env "${!name}" true; }',
          "run alpha",
        ].join("\n"),
      },
    ],
    (tree) => {
      expect(unreadableStarts(tree)).toContain(
        'scripts/e2e/ordinary-index-clobber.sh:2: "${!name}": an expansion whose variable this reader cannot name'
      );
    }
  );
});

/** The taint of each variable `names` holds, as one: the variable's own for one name. */
function taintOfNames(reading: Reading, names: readonly string[], scope: string): Taint {
  if (names.length === 1) return taintOf(reading, names[0] as string, scope);
  const taint = clean();
  for (const name of names) absorb(taint, taintOf(reading, name, scope));
  return taint;
}

/** A variable's taint where an expansion reads one the reader can name, else undefined. */
function taintAt(reading: Reading, token: Token | undefined, scope: string): Taint | undefined {
  if (token === undefined || !("expansion" in token)) return undefined;
  const names = readsOf(reading, token.expansion, scope);
  return names ? taintOfNames(reading, names, scope) : undefined;
}

/** The one word reader: what each text of a word gives (settingsOf), what each expansion it
 *  holds reads, and what the commands of a substitution in it print, which the reader takes as
 *  their words. Both a command's arguments (readCommand) and every write read words here. An
 *  operator that rewrites a value is read where the rewrite is known: lower-casing (`,,`, `@L`)
 *  and `@Q`, `@K`, `@k` keep the variable's settings, upper-casing (`^^`, `@U`, `@u`) adds the
 *  names it makes secret-named, `@A` gives a secret-named variable's own `NAME=`, and a
 *  replacement's word is read as a word. `@P`, which runs its text as eval does, `@E`, which
 *  decodes escapes, and a replacement whose text holds an `=` are refused. A secret-named name
 *  that ends a variable's words, or stands before a later `=` (`tails`), is refused where another
 *  expansion follows it, where a `[*]` or `$*` joins those words with IFS's first character, or
 *  where a replacement rewrites them, since each may supply or join its `=`. `inValue` reads the
 *  word as a value that a later join may extend (settingsOf). */
function readWord(
  reading: Reading,
  unit: Unit,
  word: ShellNode,
  scope: string,
  inValue: boolean
): WordReading {
  const result: WordReading = { found: [], cased: [], tails: [], unread: [], runs: false };
  const source = sourceOf(unit.text, word);
  const joinedAt = (name: string): void => {
    result.unread.push({
      text: source,
      why: `a secret-named name (${name}) that an expansion follows, which may supply its \`=\``,
      whole: true,
    });
  };
  const each = texts(word);
  if (each === undefined)
    result.unread.push({
      text: source,
      why: "a word with more texts than this reader reads",
      whole: true,
    });
  for (const text of each ?? []) {
    const { secrets, cased, near, built, joined } = settingsOf(text, inValue);
    for (const name of secrets) result.found.push({ name });
    result.cased.push(...cased);
    result.tails.push(...near);
    if (built !== undefined)
      result.unread.push({
        text: source,
        why:
          built === "variable"
            ? "a setting whose name is a variable, known only at run time"
            : "a setting whose name this reader does not read exactly",
        whole: true,
      });
    if (joined !== undefined) joinedAt(joined);
    text.forEach((token, at) => {
      const before = taintAt(reading, text[at - 1], scope);
      if ("expansion" in token && before !== undefined)
        for (const name of before.tails) joinedAt(name);
    });
    // The name that ends this text: literal, or the last expansion's own.
    let start = text.length;
    while (start > 0 && identifierChar(text[start - 1])) start--;
    const tail = text
      .slice(start)
      .map((token) => ("char" in token ? token.char : ""))
      .join("");
    if (secretName.test(tail)) result.tails.push(tail);
    if (start === text.length)
      result.tails.push(...(taintAt(reading, text.at(-1), scope)?.tails ?? []));
    const literal = text.every((token) => "char" in token)
      ? text.map((token) => ("char" in token ? token.char : "")).join("")
      : undefined;
    if (literal !== undefined && runsText(literal)) result.runs = true;
  }
  const carried = (taint: Taint, spliced: string, label: string, why: string): void => {
    for (const name of taint.names) result.found.push({ name, through: spliced });
    result.cased.push(...taint.cased);
    if (taint.runs) result.runs = true;
    if (taint.unread.size > 0) result.unread.push({ text: label, why, from: [...taint.unread] });
  };
  for (const part of expansionsIn(word)) {
    const spliced = sourceOf(unit.text, part);
    const piece = `"${spliced}"`;
    if (part.Type === "CmdSubst" || part.Type === "ProcSubst") {
      const inner = clean();
      for (const each of wordsOf(part)) absorb(inner, taintOfWord(reading, unit, each, scope));
      // What a substitution prints is not its words, so they name no program it gives.
      carried(
        { ...inner, runs: false },
        spliced,
        JSON.stringify(spliced),
        "a substitution whose words come at run time"
      );
      continue;
    }
    if (part.Type !== "ParamExp") continue;
    const exp = child(part, "Exp");
    const op = String(exp?.Op ?? "");
    const letter = op === "@" ? literalWord(child(exp, "Word")) : undefined;
    if (letter === "P") {
      result.unread.push({
        text: piece,
        why: "a prompt expansion, which runs its text as eval does",
      });
      continue;
    }
    if (letter === "E") {
      result.unread.push({
        text: piece,
        why: "an escape decoding, which may write an `=` into the value",
      });
      continue;
    }
    const replacement = child(child(part, "Repl"), "With");
    if (replacement !== undefined && holdsEquals(replacement)) {
      result.unread.push({ text: piece, why: "a replacement that writes an `=` into the value" });
      continue;
    }
    if (replacement !== undefined) {
      const replaced = taintOfWord(reading, unit, replacement, scope);
      result.tails.push(...replaced.tails);
      carried(replaced, spliced, piece, "a replacement whose words come at run time");
    }
    const names = readsOf(reading, part, scope);
    if (names === null) continue;
    if (names === undefined) {
      result.unread.push({
        text: piece,
        why: "an expansion whose variable this reader cannot name",
      });
      continue;
    }
    // `${NAME@A}` is the assignment `NAME='value'`: a secret-named NAME gives that setting.
    if (letter === "A")
      for (const name of names)
        if (secretName.test(name)) result.found.push({ name, through: spliced });
    const taint = taintOfNames(reading, names, scope);
    if (child(part, "Repl") !== undefined && taint.tails.size > 0)
      result.unread.push({
        text: piece,
        why: `a replacement that may join a secret-named name (${[...taint.tails].join(" ")}) to an \`=\``,
      });
    if (["^", "^^"].includes(op) || ["U", "u"].includes(letter ?? ""))
      for (const named of taint.cased) result.found.push({ name: named, through: spliced });
    carried(taint, spliced, piece, "an array whose words come at run time");
    const joins = literalWord(child(part, "Index")) === "*" || value(child(part, "Param")) === "*";
    if (joins && taint.tails.size > 0)
      result.unread.push({
        text: piece,
        why: `a join by IFS's first character after a secret-named name (${[...taint.tails].join(" ")}), which may supply its \`=\``,
      });
  }
  return result;
}

/** A word as a value: what readWord finds, as one taint. */
function taintOfWord(reading: Reading, unit: Unit, word: ShellNode, scope: string): Taint {
  const read = readWord(reading, unit, word, scope, true);
  return {
    names: new Set(read.found.map(({ name }) => name)),
    cased: new Set(read.cased),
    tails: new Set(read.tails),
    unread: new Set(read.unread.flatMap(({ text, from }) => from ?? [text])),
    runs: read.runs,
  };
}

/** Each expansion of a word, those in quotes and in a `${x…word}`'s word included, but not those
 *  in the commands of a substitution, which are words of their own. */
function expansionsIn(word: ShellNode): ShellNode[] {
  return nodes(word, "Parts").flatMap((part): ShellNode[] => {
    if (part.Type === "Lit" || part.Type === "SglQuoted") return [];
    if (part.Type === "DblQuoted") return expansionsIn(part);
    const alternate = child(child(part, "Exp"), "Word");
    return [part, ...(alternate === undefined ? [] : expansionsIn(alternate))];
  });
}

/** Every word of the simple commands and assignments under `node`. */
function wordsOf(node: ShellNode): ShellNode[] {
  const found: ShellNode[] = [];
  const walk = (each: unknown): void => {
    if (Array.isArray(each)) for (const item of each) walk(item);
    else if (typeof each === "object" && each !== null) {
      const shell = each as ShellNode;
      if (shell.Parts !== undefined && shell.Type === undefined) found.push(shell);
      for (const inner of Object.values(shell)) if (typeof inner === "object") walk(inner);
    }
  };
  walk(nodes(node, "Stmts"));
  return found;
}

/** The words of an array assignment, as one taint. */
function taintOfArray(
  reading: Reading,
  unit: Unit,
  words: readonly ShellNode[],
  scope: string
): Taint {
  const taint = clean();
  for (const word of words) absorb(taint, taintOfWord(reading, unit, word, scope));
  return taint;
}

/** The names a builtin's operands write, read as bash's getopts reads its options: `takes` are
 *  the letters that take an argument, `flags` those that take none, and `array` the letter whose
 *  argument is an array to fill. Undefined for a word it cannot read, which may be any option. */
function operandsOf(
  words: readonly ShellNode[],
  takes: string,
  flags: string,
  array?: string
): { targets: ShellNode[]; callback?: ShellNode } | undefined {
  const targets: ShellNode[] = [];
  let callback: ShellNode | undefined;
  let at = 0;
  for (; at < words.length; at++) {
    const option = literalWord(words[at]);
    if (option === "--") {
      at++;
      break;
    }
    if (option === undefined) return undefined;
    if (!option.startsWith("-") || option === "-") break;
    for (let letter = 1; letter < option.length; letter++) {
      const flag = option[letter] ?? "";
      if (flags.includes(flag)) continue;
      if (!takes.includes(flag)) return undefined;
      const glued = option.slice(letter + 1);
      const argument = glued === "" ? words[++at] : undefined;
      if (flag === array) {
        if (argument === undefined && glued === "") return undefined;
        targets.push(argument ?? { Parts: [{ Type: "Lit", Value: glued }] });
      }
      if (flag === "C") callback = argument ?? { Parts: [{ Type: "Lit", Value: glued }] };
      break;
    }
  }
  return { targets: [...targets, ...words.slice(at)], callback };
}

/** What feeds a command's standard input that the reader sees: its own redirects and those of
 *  each statement that encloses it (a here-string, a heredoc, a file or a process substitution),
 *  the words of the commands on the left of each pipe that it stands on the right of, and, in a
 *  function, what the function's callers feed it (`stdin function NAME`, written by writes). */
function inputOf(
  reading: Reading,
  unit: Unit,
  statement: ShellNode,
  scope: string,
  input: readonly Input[]
): Taint {
  const taint = clean();
  const redirected = (each: ShellNode): void => {
    for (const redirect of nodes(each, "Redirs")) {
      const op = String(redirect.Op ?? "");
      const word = child(redirect, "Word");
      const heredoc = child(redirect, "Hdoc");
      if ((op === "<<<" || op === "<") && word !== undefined)
        absorb(taint, taintOfWord(reading, unit, word, scope));
      if (heredoc !== undefined) absorb(taint, taintOfWord(reading, unit, heredoc, scope));
    }
  };
  redirected(statement);
  for (const { redirects, pipe } of input) {
    if (redirects !== undefined) redirected(redirects);
    if (pipe !== undefined)
      for (const word of wordsOf({ Stmts: [pipe] } as ShellNode))
        absorb(taint, taintOfWord(reading, unit, word, scope));
  }
  if (scope.startsWith("function ")) absorb(taint, taintOf(reading, `stdin ${scope}`));
  return taint;
}

const validTarget = /^([A-Za-z_][A-Za-z0-9_]*)(\[.*\])?$/;

/** A declaration's quoted word that bash reads as an assignment (`declare 'NAME+=(…)'`), and
 *  its name: bash parses its text again, so the reader reads that text as a unit (unitsOf). */
const declaredAssignment = /^([A-Za-z_][A-Za-z0-9_]*)(?:\[[^\]]*\])?\+?=/;

/** The text of a word before its first expansion. */
function leadingText(word: ShellNode): string {
  let lead = "";
  for (const token of tokens(word)) {
    if ("expansion" in token) break;
    lead += token.char;
  }
  return lead;
}

/** The index of the word a simple command runs, past `builtin`, `command` and `command`'s `-p`
 *  and `--`; undefined for `command -v` or `-V`, which only look a name up. */
function commandAt(literals: readonly (string | undefined)[]): number | undefined {
  let first = 0;
  for (;;) {
    if (literals[first] === "builtin") first++;
    else if (literals[first] === "command") {
      first++;
      for (; /^-[pvV]+$/.test(literals[first] ?? ""); first++)
        if (/[vV]/.test(literals[first] ?? "")) return undefined;
      if (literals[first] === "--") first++;
    } else return first;
  }
}

/** The commands that run the command their arguments name, with the options each reads before
 *  it, as getopts reads them: the letters that take an argument and those that take none, the
 *  long options that take one and those that take none, and the operands before the command
 *  (timeout's duration). env also takes `NAME=value` words before its command. */
const runners: Readonly<
  Record<
    string,
    { takes: string; flags: string; longTakes: string[]; long: string[]; operands: number }
  >
> = {
  env: {
    takes: "uCS",
    flags: "i0v",
    longTakes: ["unset", "chdir", "split-string"],
    long: [
      "ignore-environment",
      "null",
      "debug",
      "list-signal-handling",
      "default-signal",
      "ignore-signal",
      "block-signal",
    ],
    operands: 0,
  },
  exec: { takes: "a", flags: "cl", longTakes: [], long: [], operands: 0 },
  nice: { takes: "n", flags: "0123456789", longTakes: ["adjustment"], long: [], operands: 0 },
  nohup: { takes: "", flags: "", longTakes: [], long: [], operands: 0 },
  setsid: { takes: "", flags: "cfw", longTakes: [], long: ["ctty", "fork", "wait"], operands: 0 },
  timeout: {
    takes: "sk",
    flags: "v",
    longTakes: ["signal", "kill-after"],
    long: ["preserve-status", "foreground", "verbose"],
    operands: 1,
  },
};

/** The index of the command a runner at `at` runs: past its options, its operands and, for env,
 *  its settings. `split` where env's literal option prefix names string splitting (`-S`), even
 *  with an expanded value; otherwise undefined for a word that is not literal text. */
function runnerCommand(
  args: readonly ShellNode[],
  literals: readonly (string | undefined)[],
  at: number
): number | "split" | undefined {
  const name = (literals[at] ?? "").replace(/^.*\//, "");
  const runner = runners[name];
  if (runner === undefined) return undefined;
  let next = at + 1;
  for (; next < args.length; next++) {
    const literal = literals[next];
    const option = literal ?? leadingText(args[next] as ShellNode);
    if (option === "--") {
      if (literal === undefined) return undefined;
      next++;
      break;
    }
    if (name === "env" && option === "-" && literal !== undefined) continue;
    if (!option.startsWith("-") || option === "-") {
      if (literal === undefined) return undefined;
      break;
    }
    if (option.startsWith("--")) {
      const long = option.slice(2).split("=")[0] ?? "";
      if (
        name === "env" &&
        long === "split-string" &&
        (literal !== undefined || option.includes("="))
      )
        return "split";
      if (literal === undefined) return undefined;
      if (runner.longTakes.includes(long)) {
        if (!option.includes("=")) next++;
        continue;
      }
      if (runner.long.includes(long)) continue;
      return undefined;
    }
    for (let letter = 1; letter < option.length; letter++) {
      const flag = option[letter] ?? "";
      if (runner.flags.includes(flag)) continue;
      if (!runner.takes.includes(flag)) return undefined;
      if (name === "env" && flag === "S") return "split";
      if (literal === undefined) return undefined;
      if (letter + 1 === option.length) next++;
      break;
    }
    if (literal === undefined) return undefined;
  }
  for (let operand = 0; operand < runner.operands; operand++, next++) {
    const word = args[next];
    if (word === undefined || !oneWord(word)) return undefined;
  }
  if (name === "env")
    for (; next < args.length; next++) {
      const word = args[next] as ShellNode;
      if (!/^[A-Za-z_][A-Za-z0-9_]*=/.test(leadingText(word))) break;
      if (!oneWord(word)) return undefined;
    }
  return next;
}

/** A program a simple command runs that the reader reads as text, or refuses: a `-c` string
 *  of a shell with the words after it as its arguments (`own`), `trap`'s text, or `mapfile -C`'s
 *  or `readarray -C`'s callback (`string`); a shell that reads its program from standard input
 *  (`stdin`); `xargs`, which makes its input into arguments; env's `-S`, which splits a string
 *  into words (`split`); and a command word that is not literal text (`word`), which may name a
 *  shell. */
type Program =
  | { kind: "string"; command: string; text: ShellNode; args: readonly ShellNode[]; own: boolean }
  | { kind: "stdin"; command: string }
  | { kind: "xargs" }
  | { kind: "split"; command: string }
  | { kind: "word"; word: ShellNode };

/** Each program a simple command may run (Program), found at its command word and at the
 *  command of each runner before it (runners). Where a runner's options cannot be read, each
 *  later word may be the command it runs, including one whose writes identify a shell and a
 *  shell that reads its program from standard input. */
function programsOf(args: readonly ShellNode[]): Program[] {
  const literals = args.map(literalWord);
  const first = commandAt(literals);
  if (first === undefined) return [];
  const found: Program[] = [];
  const candidates: number[] = [];
  for (let at = first; at < args.length; ) {
    candidates.push(at);
    const next = runnerCommand(args, literals, at);
    if (next === "split") {
      found.push({ kind: "split", command: `${literals[at]} -S` });
      break;
    }
    if (next === undefined) {
      if (runners[(literals[at] ?? "").replace(/^.*\//, "")] !== undefined)
        for (let later = at + 1; later < args.length; later++) candidates.push(later);
      break;
    }
    const skip = commandAt(literals.slice(next));
    if (skip === undefined) break;
    at = next + skip;
  }
  // A shell's program: its `-c` text and the words after it, or its standard input.
  const shellAt = (at: number): void => {
    let next = at + 1;
    let string = false;
    let stdin = false;
    for (; next < args.length; next++) {
      const option = literals[next];
      if (option === undefined || option === "-" || !/^[-+]/.test(option)) break;
      if (option === "--") {
        next++;
        break;
      }
      if (option.startsWith("--")) {
        if (option === "--rcfile" || option === "--init-file") next++;
        continue;
      }
      if (option.includes("c")) string = true;
      if (option.includes("s")) stdin = true;
      if (/[oO]/.test(option)) next++;
    }
    const operand = args[next];
    const command = literals[at] ?? "a command word that may be a shell, with";
    if (string && operand !== undefined)
      found.push({ kind: "string", command, text: operand, args: args.slice(next + 1), own: true });
    else if (!string && (stdin || operand === undefined)) found.push({ kind: "stdin", command });
  };
  for (const at of candidates) {
    const word = args[at] as ShellNode;
    const name = (literals[at] ?? "").replace(/^.*\//, "");
    if (literals[at] === undefined) {
      found.push({ kind: "word", word });
      // A command word the reader cannot read may be a shell: a `-c` after it gives its text.
      if (/^-[A-Za-z]*c/.test(literals[at + 1] ?? "")) shellAt(at);
      continue;
    }
    if (name === "xargs") found.push({ kind: "xargs" });
    if (name === "trap") {
      const text = literals[at + 1] === "--" ? at + 2 : at + 1;
      const given = literals[text];
      if (args[text] !== undefined && given !== "-" && !/^-[lp]$/.test(given ?? ""))
        found.push({
          kind: "string",
          command: name,
          text: args[text] as ShellNode,
          args: [],
          own: false,
        });
    }
    if (name === "mapfile" || name === "readarray") {
      const callback = operandsOf(args.slice(at + 1), "dnOsuCc", "t")?.callback;
      if (callback !== undefined)
        found.push({ kind: "string", command: name, text: callback, args: [], own: false });
    }
    if (shells.test(name)) shellAt(at);
  }
  // A shell named among another command's arguments with a `-c` (a wrapper's `"$@"` runs it).
  for (let at = first + 1; at < args.length; at++)
    if (
      !candidates.includes(at) &&
      shells.test((literals[at] ?? "").replace(/^.*\//, "")) &&
      /^-[A-Za-z]*c/.test(literals[at + 1] ?? "")
    )
      shellAt(at);
  return found;
}

/** Every write of one statement that the reader sees, into `reading`: an assignment, before a
 *  command or in a declaration; a nameref; a `for` variable; `${x:=word}` and `${x=word}`;
 *  `printf -v`, `read`, `mapfile` and `readarray` from their input (inputOf); `setting_flags`;
 *  `set --`; and the arguments and the input a call gives a function of the scan. A write whose
 *  target name the reader cannot read, of a tainted value, is refused by name, and so is a
 *  coproc of a simple command, which shfmt reads with its settings as assignments before its
 *  command. Each write also leaves its array the shapes its words have (shapeOfWords): a call of
 *  the cited `setting_flags` gives that array `--setting` pairs, and stands for the writes of its
 *  own body; every other write but a literal array assignment gives it none. Answers whether a
 *  taint or a shape changed. */
function writes(
  reading: Reading,
  unit: Unit,
  node: ShellNode,
  scope: string,
  input: readonly Input[]
): boolean {
  let changed = false;
  const at = `${unit.file}:${unit.line + lineOf(node)}`;
  const refuse = (why: string): void => {
    const known = reading.refused.get(at) ?? [];
    if (!known.includes(why)) reading.refused.set(at, [...known, why]);
  };
  const write = (name: string, taint: Taint, shape = 0): void => {
    const key = resolved(reading, name, scope);
    if (key === undefined) {
      if (tainted(taint))
        refuse(
          `${name}: a write through a nameref whose target this reader cannot name, of a tainted value`
        );
      return;
    }
    if (absorb(taintOf(reading, name, scope), taint)) changed = true;
    if (
      name === "setting_flags" &&
      scope === "function setting_flags" &&
      citedChannel(reading, name)
    )
      return;
    const now = (reading.shapes.get(key) ?? settingsShape | pairsShape) & shape;
    if (reading.shapes.get(key) !== now) {
      reading.shapes.set(key, now);
      changed = true;
    }
  };
  const assign = (assignment: ShellNode): void => {
    const name = value(child(assignment, "Name"));
    const array = child(assignment, "Array");
    const words = nodes(array, "Elems").flatMap((elem) => {
      const element = child(elem, "Value");
      return element === undefined ? [] : [element];
    });
    if (array !== undefined)
      write(
        name,
        taintOfArray(reading, unit, words, scope),
        shapeOfWords(words, reading, scope, node)
      );
    const scalar = child(assignment, "Value");
    if (scalar !== undefined) write(name, taintOfWord(reading, unit, scalar, scope));
  };
  if (node.Type === "CallExpr") for (const assignment of nodes(node, "Assigns")) assign(assignment);
  if (node.Type === "DeclClause") {
    const flags = nodes(node, "Args").flatMap((arg) =>
      arg.Name === undefined ? [literalWord(child(arg, "Value")) ?? ""] : []
    );
    // `-n` makes a nameref only for declare, local and typeset: `export -n` takes the export away.
    // An option word the reader cannot read may be `-n`, so each name it declares may be a
    // nameref whose target the reader cannot name.
    const declares = ["declare", "local", "typeset"].includes(value(child(node, "Variant")));
    const nameref = declares && flags.some((flag) => /^-[A-Za-z]*n/.test(flag));
    const maybeNameref =
      declares &&
      nodes(node, "Args").some((arg) => {
        const word = child(arg, "Value");
        return (
          arg.Name === undefined &&
          word !== undefined &&
          literalWord(word) === undefined &&
          mayBeDashes(word)
        );
      });
    const unknownTarget = (key: string): void => {
      if (reading.aliases.has(key) && reading.aliases.get(key) === undefined) return;
      reading.aliases.set(key, undefined);
      changed = true;
    };
    for (const arg of nodes(node, "Args")) {
      const name = value(child(arg, "Name"));
      const declared = child(arg, "Value");
      if (arg.Name === undefined) {
        if (
          declared !== undefined &&
          literalWord(declared) === undefined &&
          tainted(taintOfWord(reading, unit, declared, scope))
        )
          refuse(
            `${sourceOf(unit.text, arg)}: a declaration whose name this reader cannot read, of a tainted value`
          );
        const named = declared === undefined ? undefined : literalWord(declared);
        // A quoted `NAME=…` is an assignment to bash, read as a unit of its own (unitsOf).
        const assigned = declaredAssignment.exec(named ?? "")?.[1] ?? named;
        const key =
          assigned === undefined || !/^[A-Za-z_]\w*$/.test(assigned)
            ? undefined
            : keyOf(reading, assigned, scope);
        if ((nameref || maybeNameref) && key !== undefined) unknownTarget(key);
      } else if (maybeNameref && !nameref) {
        unknownTarget(keyOf(reading, name, scope));
        assign(arg);
      } else if (nameref) {
        const literal = declared === undefined ? undefined : literalWord(declared);
        const target = literal === undefined ? undefined : validTarget.exec(literal)?.[1];
        const key = keyOf(reading, name, scope);
        const reaches = target === undefined ? undefined : keyOf(reading, target, scope);
        // Two namerefs of one name with different targets make its target unknown.
        const known = reading.aliases.has(key) ? reading.aliases.get(key) : reaches;
        const now = known === reaches ? reaches : undefined;
        if (!reading.aliases.has(key) || reading.aliases.get(key) !== now) {
          reading.aliases.set(key, now);
          changed = true;
        }
      } else assign(arg);
    }
  }
  if (node.Type === "WordIter" && child(node, "Name") !== undefined) {
    const taint = clean();
    for (const item of nodes(node, "Items")) absorb(taint, taintOfWord(reading, unit, item, scope));
    write(value(child(node, "Name")), taint);
  }
  if (node.Type === "ParamExp" && !node.Excl) {
    const exp = child(node, "Exp");
    const assigned = child(exp, "Word");
    if ((exp?.Op === ":=" || exp?.Op === "=") && assigned !== undefined)
      write(value(child(node, "Param")), taintOfWord(reading, unit, assigned, scope));
  }
  if (node.Type === "CoprocClause" && child(child(node, "Stmt"), "Cmd")?.Type === "CallExpr")
    refuse(
      `${sourceOf(unit.text, node)}: a coproc of a simple command, whose settings shfmt reads as assignments, which this reader does not read`
    );
  if (!("Cmd" in node)) return changed;
  const command = child(node, "Cmd");
  if (command?.Type !== "CallExpr") return changed;
  const args = nodes(command, "Args");
  const first = commandAt(args.map(literalWord));
  if (first === undefined) return changed;
  const name = literalWord(args[first]);
  const rest = args.slice(first + 1);
  const into = (targets: readonly ShellNode[], taint: Taint, what: string): void => {
    for (const target of targets) {
      const literal = literalWord(target);
      const named = literal === undefined ? null : validTarget.exec(literal);
      if (named) write(named[1] ?? "", taint);
      else if (tainted(taint))
        refuse(
          `${what} ${sourceOf(unit.text, target)}: a write whose target name this reader cannot read, of a tainted value`
        );
    }
  };
  const lead = rest[0] === undefined ? "" : leadingText(rest[0]);
  if (name === "printf" && lead.startsWith("-v")) {
    // `-v` glued to a word the reader cannot read names a target it cannot read either.
    const option = literalWord(rest[0]);
    const target =
      option === "-v"
        ? rest[1]
        : option === undefined
          ? rest[0]
          : { Parts: [{ Type: "Lit", Value: option.slice(2) }] };
    const taint = clean();
    for (const word of rest.slice(option === "-v" ? 2 : 1))
      absorb(taint, taintOfWord(reading, unit, word, scope));
    if (target !== undefined) into([target], taint, option === undefined ? "printf" : "printf -v");
  }
  if (name === "read" || name === "mapfile" || name === "readarray") {
    const fed = inputOf(reading, unit, node, scope, input);
    const operands =
      name === "read" ? operandsOf(rest, "adinNptu", "ers", "a") : operandsOf(rest, "dnOsuCc", "t");
    if (operands === undefined) {
      if (tainted(fed))
        refuse(
          `${sourceOf(unit.text, command)}: a write whose target name this reader cannot read, of a tainted value`
        );
    } else {
      const targets = name === "read" ? operands.targets : operands.targets.slice(0, 1);
      const fallback = name === "read" ? "REPLY" : "MAPFILE";
      if (targets.length === 0) write(fallback, fed);
      into(targets, fed, name);
    }
  }
  if (name === "setting_flags" && first === 0 && citedChannel(reading, name)) {
    const taint = clean();
    for (const word of rest) absorb(taint, taintOfWord(reading, unit, word, scope));
    write("setting_flags", taint, pairsShape);
  }
  if (name === "set" && rest.length > 0 && !(literalWord(rest[0]) ?? "-").match(/^[-+][^-]/)) {
    const taint = clean();
    for (const word of rest)
      if (literalWord(word) !== "--") absorb(taint, taintOfWord(reading, unit, word, scope));
    write(scope, taint);
  }
  if (name !== undefined && first === 0 && reading.functions.has(name)) {
    const channel = channelOf(
      args,
      args.map(literalWord),
      (array) => shapeOf(reading, array, scope),
      (each) => citedChannel(reading, each)
    );
    // Each argument is written as one of all the call's arguments (`$@`), and under its position
    // (positionsRead): `#N` where the words before it each make one word, else `#*`.
    const taint = clean();
    let placed = true;
    rest.forEach((word, index) => {
      if (!oneWord(word)) placed = false;
      if (channel.has(index + 1)) return;
      // A function may reorder its arguments, so a shell beside `-c` still marks a possible
      // unread program even though programsOf reads the text where it stands in this call.
      const own = taintOfWord(reading, unit, word, scope);
      absorb(taint, own);
      write(`function ${name}#${placed ? index + 1 : "*"}`, own);
    });
    write(`function ${name}`, taint);
    write(`stdin function ${name}`, inputOf(reading, unit, node, scope, input));
  }
  return changed;
}

/** The text a statement hands the shell to parse: each `string` program of a simple command
 *  (programsOf), and each quoted `NAME=…` of a declaration (declaredAssignment). */
function stringsOf(
  node: ShellNode
): { command: string; text: ShellNode; args: readonly ShellNode[]; own: boolean }[] {
  if (node.Type === "CallExpr")
    return programsOf(nodes(node, "Args")).flatMap((program) =>
      program.kind === "string" ? [program] : []
    );
  if (node.Type !== "DeclClause") return [];
  return nodes(node, "Args").flatMap((arg) => {
    const word = child(arg, "Value");
    return arg.Name === undefined &&
      word !== undefined &&
      declaredAssignment.test(literalWord(word) ?? "")
      ? [{ command: value(child(node, "Variant")), text: word, args: [], own: false }]
      : [];
  });
}

/** The syntax tree of a string's literal text, or why there is none: it holds an expansion, so
 *  its text is known only at run time, or it does not parse. */
function parsedString(unit: Unit, text: ShellNode): ShellNode | string {
  const literal = literalWord(text);
  if (literal === undefined)
    return "a command string that is not literal text, which this reader does not read";
  const parsed = parseShellText(
    `start-settings-string:${unit.file}:${String(child(text, "Pos")?.Offset)}:${literal}`,
    literal
  );
  return "error" in parsed
    ? "a command string that does not parse as shell, which this reader does not read"
    : parsed.tree;
}

/** The units of a scan: each file, and each literal string of a unit that parses as shell
 *  (stringsOf). A string the reader cannot parse is refused where it is read (readCommand). */
function unitsOf(files: readonly { file: string; text: string; tree: ShellNode }[]): Unit[] {
  const units: Unit[] = files.map(({ file, text, tree }) => ({
    file,
    text: Buffer.from(text),
    tree,
    line: 0,
    scope: `script ${file}`,
  }));
  for (let index = 0; index < units.length; index++) {
    const unit = units[index] as Unit;
    commandsOf(unit, (node, scope) => {
      for (const string of stringsOf(node)) {
        const tree = parsedString(unit, string.text);
        if (typeof tree === "string") continue;
        const line = unit.line + lineOf(string.text) - 1;
        units.push({
          file: unit.file,
          text: Buffer.from(literalWord(string.text) ?? ""),
          tree,
          line,
          scope: string.own ? `string ${unit.file}:${line}` : scope,
          owner: scope,
        });
      }
    });
  }
  return units;
}

/** A one-word command with fixed literal pieces can name only functions containing those pieces
 * in order. Undefined means it has no fixed piece or can split into more than one word.
 *
 * When a word is a bare expansion of a single variable with no literal pieces in its own syntax,
 * and that variable has exactly one visible assignment in the source context whose right-hand side
 * has fixed literal pieces, those pieces are used instead. A second assignment or one with no
 * literal piece leaves the variable unknown. */
function fixedHeadCandidates(
  word: ShellNode,
  names: readonly string[],
  reading?: Reading
): string[] | undefined {
  if (!oneWord(word)) return undefined;
  const pieces: string[] = [];
  let literal = "";
  let bareExpansion: string | undefined;
  for (const token of tokens(word)) {
    if ("char" in token) literal += token.char;
    else {
      if (literal !== "") pieces.push(literal);
      literal = "";
      if (bareExpansion === undefined && pieces.length === 0) {
        const exp = token.expansion;
        if (
          exp.Type === "ParamExp" &&
          !exp.Excl &&
          !exp.Length &&
          !exp.Width &&
          !exp.Index &&
          !exp.Slice &&
          !exp.Repl &&
          !exp.Names &&
          !exp.Exp
        )
          bareExpansion = value(child(exp, "Param"));
        else bareExpansion = "";
      } else bareExpansion = "";
    }
  }
  if (literal !== "") pieces.push(literal);
  if (pieces.length === 0 && bareExpansion && bareExpansion !== "" && reading !== undefined) {
    const resolved = resolvedAssignmentPieces(reading, bareExpansion);
    if (resolved !== undefined) pieces.push(...resolved);
  }
  if (pieces.length === 0) return undefined;
  return names.filter((name) => {
    let at = 0;
    for (const piece of pieces) {
      const found = name.indexOf(piece, at);
      if (found < 0) return false;
      at = found + piece.length;
    }
    return true;
  });
}

/** Extract literal pieces from a variable's single known assignment in the source context.
 * Returns undefined if there are zero or more than one assignment, or none has a literal piece.
 * A `readonly` declaration after the assignment counts as a second write if it has a value. */
function resolvedAssignmentPieces(reading: Reading, name: string): string[] | undefined {
  const assignments: ShellNode[] = [];
  for (const unit of reading.units) {
    if (unit.owner !== undefined) continue;
    commandsOf(unit, (node) => {
      if (node.Type === "CallExpr") {
        for (const assign of nodes(node, "Assigns")) {
          if (value(child(assign, "Name")) === name) assignments.push(assign);
        }
      }
      if (node.Type === "DeclClause") {
        for (const arg of nodes(node, "Args")) {
          if (value(child(arg, "Name")) === name && child(arg, "Value") !== undefined)
            assignments.push(arg);
        }
      }
    });
  }
  if (assignments.length !== 1) return undefined;
  const rhs = child(assignments[0], "Value");
  if (rhs === undefined) return undefined;
  const pieces: string[] = [];
  let literal = "";
  for (const token of tokens(rhs)) {
    if ("char" in token) literal += token.char;
    else {
      if (literal !== "") pieces.push(literal);
      literal = "";
      // For ${x:-default}, also extract from the default
      const exp = token.expansion;
      const expExp = child(exp, "Exp");
      if (
        exp.Type === "ParamExp" &&
        expExp !== undefined &&
        [":-", "-"].includes(String(expExp.Op))
      ) {
        const word = child(expExp, "Word");
        if (word !== undefined) {
          let defLiteral = "";
          for (const defToken of tokens(word)) {
            if ("char" in defToken) defLiteral += defToken.char;
            else {
              if (defLiteral !== "") pieces.push(defLiteral);
              defLiteral = "";
            }
          }
          if (defLiteral !== "") pieces.push(defLiteral);
        }
      }
    }
  }
  if (literal !== "") pieces.push(literal);
  return pieces.length > 0 ? pieces : undefined;
}

/** A literal trap action is harmless to `name` if it runs only on EXIT, terminates, or assigns
 * a different ordinary scalar. Unknown or returning handlers can change a caller's local. */
function trapsLeaveLocal(
  units: readonly Unit[],
  reading: Reading,
  name: string,
  scope?: string
): boolean {
  if (reading.functions.has("trap")) return false;
  let safe = true;
  const assigned = new Set<string>();
  for (const unit of units)
    commandsOf(unit, (node) => {
      if (node.Type !== "CallExpr") return;
      const args = nodes(node, "Args").map(literalWord);
      if (args[0] !== "trap" || args.length === 1 || args[1] === "-") return;
      if (args.length > 2 && args.slice(2).every((signal) => signal === "EXIT" || signal === "0"))
        return;
      const handler = args[1];
      if (
        handler !== undefined &&
        /^exit [1-9][0-9]*$/.test(handler) &&
        !reading.functions.has("exit")
      )
        return;
      const simple = handler === undefined ? null : /^([A-Za-z_]\w*)=[A-Za-z0-9_]+$/.exec(handler);
      if (simple?.[1] !== undefined && simple[1] !== name) assigned.add(simple[1]);
      else safe = false;
    });
  if (!safe) return false;
  // A handler's apparently unrelated assignment can reach a caller's local through a nameref.
  // If a nameref's target is one of the assigned names, writing the nameref changes the target.
  // If a nameref's target is the array name itself, any handler's assignment to that nameref
  // changes the array. Both require a literal target; a dynamic target is unknown.
  for (const unit of units)
    commandsOf(unit, (node, currentScope) => {
      if (node.Type !== "DeclClause") return;
      // A nameref in another function's local scope can't see a local in this function's scope,
      // because bash's local creates a new variable in that function's frame. Only a nameref in
      // the same scope, or at the top level (which the array's function inherits), can reach it.
      if (scope !== undefined && currentScope.startsWith("function ") && currentScope !== scope)
        return;
      const args = nodes(node, "Args");
      const isNameref = args.some(
        (arg) =>
          arg.Name === undefined && /^-[A-Za-z]*n/.test(literalWord(child(arg, "Value")) ?? "")
      );
      if (!isNameref) return;
      for (const arg of args) {
        if (arg.Name === undefined) continue;
        const refTarget = literalWord(child(arg, "Value"));
        if (refTarget === undefined) {
          safe = false;
        } else if (refTarget === name) {
          const refName = value(child(arg, "Name"));
          if (assigned.has(refName)) safe = false;
        } else if (assigned.has(refTarget)) {
          if (value(child(arg, "Name")) === name) safe = false;
        }
      }
    });
  return safe;
}

/** Literal first element of an ordinary local array, only while no parent-shell effect can
 * change it. Unknown calls, writes, aliases and returning traps invalidate the proof. */
function localArrayCommand(
  units: readonly Unit[],
  reading: Reading,
  unit: Unit,
  scope: string,
  word: ShellNode
): string | undefined {
  const name = wholeSplice(word);
  if (
    name === undefined ||
    unit.owner !== undefined ||
    !scope.startsWith("function ") ||
    !reading.locals.get(scope)?.has(name)
  )
    return undefined;
  const defs = reading.functionNodes.get(scope.slice("function ".length)) ?? [];
  if (defs.length !== 1) return undefined;
  const use = child(word, "Pos")?.Offset as number | undefined;
  if (use === undefined) return undefined;
  const statements = nodes(child(child(defs[0], "Body"), "Cmd"), "Stmts");
  const declarations = statements.flatMap((statement) => {
    const command = child(statement, "Cmd");
    const end = child(statement, "End")?.Offset as number | undefined;
    if (
      end === undefined ||
      end >= use ||
      command?.Type !== "DeclClause" ||
      value(child(command, "Variant")) !== "local"
    )
      return [];
    const args = nodes(command, "Args");
    if (
      args.length !== 2 ||
      literalWord(child(args[0], "Value")) !== "-a" ||
      value(child(args[1], "Name")) !== name
    )
      return [];
    return [{ end, array: child(args[1], "Array") }];
  });
  if (declarations.length !== 1 || declarations[0]?.array === undefined) return undefined;
  const { end, array } = declarations[0];
  const elements = nodes(array, "Elems");
  if (elements.length === 0 || elements.some((element) => child(element, "Index") !== undefined))
    return undefined;
  const first = child(elements[0], "Value");
  const head = literalWord(first);
  if (first === undefined || head === undefined || head === "" || !oneWord(first)) return undefined;
  const firstToken = tokens(first)[0];
  if (
    head.startsWith("~") &&
    firstToken !== undefined &&
    "char" in firstToken &&
    !firstToken.quoted
  )
    return undefined;
  const changesParent = (value: unknown): boolean => {
    if (Array.isArray(value)) return value.some(changesParent);
    if (typeof value !== "object" || value === null) return false;
    const node = value as ShellNode;
    if (node.Type === "CmdSubst") return Boolean(node.TempFile || node.ReplyVar);
    if (["ArithmExp", "ArithmCmd", "ProcSubst", "LetClause"].includes(String(node.Type)))
      return true;
    if (
      node.Type === "ParamExp" &&
      (node.Excl || node.Index || ["=", ":=", "@"].includes(String(child(node, "Exp")?.Op)))
    )
      return true;
    return Object.values(node).some(changesParent);
  };
  if (elements.some((element) => changesParent(child(element, "Value")))) return undefined;
  if (!trapsLeaveLocal(units, reading, name, scope)) return undefined;
  let safe = true;
  commandsOf(unit, (node, currentScope) => {
    if (!safe || currentScope !== scope) return;
    const offset = child(node, "Pos")?.Offset as number | undefined;
    if (offset === undefined || offset < end || offset >= use) return;
    if (
      ["ArithmExp", "ArithmCmd", "ProcSubst", "LetClause", "DeclClause"].includes(String(node.Type))
    ) {
      safe = false;
      return;
    }
    if (node.Type === "ParamExp") {
      const plainArray =
        value(child(node, "Param")) === name &&
        !node.Excl &&
        literalWord(child(node, "Index")) === "@" &&
        !node.Exp &&
        !node.Slice &&
        !node.Repl;
      if (
        !plainArray &&
        (node.Excl || node.Index || ["=", ":=", "@"].includes(String(child(node, "Exp")?.Op)))
      )
        safe = false;
      if (!safe) return;
    }
    if (node.Type !== "CallExpr") return;
    const args = nodes(node, "Args");
    if (nodes(node, "Assigns").length !== 0) {
      safe = false;
      return;
    }
    const command = literalWord(args[0]);
    if (
      command === undefined &&
      args[0] !== undefined &&
      wholeSplice(args[0]) === name &&
      !reading.functions.has(head)
    )
      return;
    if (
      command === undefined ||
      reading.functions.has(command) ||
      ![":", "true", "false", "test", "[", "printf"].includes(command)
    ) {
      safe = false;
      return;
    }
    if (
      command === "printf" &&
      (args[1] === undefined ||
        literalWord(args[1]) === undefined ||
        (literalWord(args[1]) ?? "").startsWith("-v"))
    )
      safe = false;
  });
  return safe ? head : undefined;
}

/** `enable` can disable or replace the builtins a control-flow proof relies on. */
function builtinsMayChange(units: readonly Unit[]): boolean {
  let found = false;
  for (const unit of units)
    commandsOf(unit, (node) => {
      if (node.Type !== "CallExpr") return;
      const args = nodes(node, "Args").map(literalWord);
      const at = commandAt(args);
      if (at !== undefined && args[at] === "enable") found = true;
    });
  return found;
}

/** A basename inequality followed by an unconditional break leaves only the equal basename at
 * the next statement in the same loop. Unknown traps or effects keep the command unknown. */
function guardedBasename(
  units: readonly Unit[],
  reading: Reading,
  unit: Unit,
  scope: string,
  word: ShellNode
): string | undefined {
  if (
    unit.owner !== undefined ||
    !scope.startsWith("function ") ||
    reading.functions.has("[") ||
    reading.functions.has("break")
  )
    return undefined;
  const parts = tokens(word);
  const token = parts[0];
  if (!oneWord(word) || parts.length !== 1 || token === undefined || !("expansion" in token))
    return undefined;
  const part = token.expansion;
  const name = value(child(part, "Param"));
  if (
    part.Type !== "ParamExp" ||
    part.Excl ||
    part.Index ||
    part.Exp ||
    part.Slice ||
    part.Repl ||
    part.Length ||
    part.Names ||
    !reading.locals.get(scope)?.has(name)
  )
    return undefined;
  const defs = reading.functionNodes.get(scope.slice("function ".length)) ?? [];
  const use = child(word, "Pos")?.Offset as number | undefined;
  if (defs.length !== 1 || use === undefined || !trapsLeaveLocal(units, reading, name))
    return undefined;
  const contains = (candidate: unknown): boolean => {
    if (typeof candidate !== "object" || candidate === null || Array.isArray(candidate))
      return false;
    const node = candidate as ShellNode;
    const begin = child(node, "Pos")?.Offset as number | undefined;
    const end = child(node, "End")?.Offset as number | undefined;
    return begin !== undefined && end !== undefined && begin <= use && use < end;
  };
  const guards: { guard: ShellNode; statement: ShellNode; positive: boolean }[] = [];
  const visit = (value: unknown, inLoop: boolean): void => {
    if (Array.isArray(value)) {
      const at = value.findIndex(contains);
      if (at < 0) return;
      const statement = value[at] as ShellNode;
      const previous = at > 0 ? child(value[at - 1] as ShellNode, "Cmd") : undefined;
      if (inLoop && previous?.Type === "IfClause")
        guards.push({ guard: previous, statement, positive: false });
      visit(statement, inLoop);
      return;
    }
    if (typeof value !== "object" || value === null || !contains(value)) return;
    const node = value as ShellNode;
    if (node.Type === "IfClause") {
      const then = nodes(node, "Then");
      if (then.length > 0 && contains(then[0]))
        guards.push({ guard: node, statement: then[0] as ShellNode, positive: true });
    }
    const loop = inLoop || ["WhileClause", "ForClause", "CStyleLoop"].includes(String(node.Type));
    for (const next of Object.values(node)) visit(next, loop);
  };
  visit(child(defs[0], "Body"), false);
  for (const { guard, statement, positive } of guards) {
    if ((!positive && child(guard, "Else") !== undefined) || nodes(guard, "Cond").length !== 1)
      continue;
    const condition = child(nodes(guard, "Cond")[0], "Cmd");
    const args = nodes(condition, "Args");
    if (
      condition?.Type !== "CallExpr" ||
      args.length !== 5 ||
      literalWord(args[0]) !== "[" ||
      literalWord(args[2]) !== (positive ? "=" : "!=") ||
      literalWord(args[4]) !== "]"
    )
      continue;
    const base = literalWord(args[3]);
    if (
      base === undefined ||
      base === "" ||
      base.includes("/") ||
      args[1] === undefined ||
      !oneWord(args[1])
    )
      continue;
    const testParts = tokens(args[1]);
    const testToken = testParts[0];
    if (testParts.length !== 1 || testToken === undefined || !("expansion" in testToken)) continue;
    const tested = testToken.expansion;
    if (
      tested.Type !== "ParamExp" ||
      value(child(tested, "Param")) !== name ||
      tested.Excl ||
      tested.Index ||
      child(tested, "Exp")?.Op !== "##" ||
      literalWord(child(child(tested, "Exp"), "Word")) !== "*/"
    )
      continue;
    if (!positive) {
      const then = nodes(guard, "Then");
      const last = child(then[then.length - 1], "Cmd");
      const lastArgs = nodes(last, "Args").map(literalWord);
      if (last?.Type !== "CallExpr" || lastArgs.length !== 1 || lastArgs[0] !== "break") continue;
      // Before the break allow only assignments: a call or nested control could change what runs.
      if (
        then.slice(0, -1).some((step) => {
          const command = child(step, "Cmd");
          return command?.Type !== "CallExpr" || nodes(command, "Args").length !== 0;
        })
      )
        continue;
    }
    let safe = true;
    const start = child(statement, "Pos")?.Offset as number | undefined;
    if (start === undefined) continue;
    commandsOf(unit, (node, currentScope) => {
      if (!safe || currentScope !== scope) return;
      const offset = child(node, "Pos")?.Offset as number | undefined;
      if (offset === undefined || offset < start || offset >= use) return;
      if (
        ["ArithmExp", "ArithmCmd", "ProcSubst", "LetClause", "DeclClause"].includes(
          String(node.Type)
        )
      )
        safe = false;
      if (node.Type === "ParamExp" && ["=", ":="].includes(String(child(node, "Exp")?.Op)))
        safe = false;
      if (node.Type === "CallExpr" && nodes(node, "Args").length > 0) safe = false;
    });
    if (safe && !builtinsMayChange(units)) return base;
  }
  return undefined;
}

/** Function bodies that may run in this source context. An unresolved command activates every
 * function, not none; an orphan library has an unknown caller and starts with every body active. */
function reachableScopes(units: readonly Unit[], reading: Reading, orphan: boolean): Set<string> {
  const edges = new Map<string, Set<string>>();
  const wildcard = new Set<string>();
  const add = (from: string, to: string): void => {
    const targets = edges.get(from) ?? new Set<string>();
    targets.add(to);
    edges.set(from, targets);
  };
  const functionNames = [...reading.functions.keys()];
  const roots = new Set<string>();
  for (const unit of units) {
    if (unit.owner === undefined) roots.add(unit.scope);
    else add(unit.owner, unit.scope);
    commandsOf(unit, (node, scope) => {
      if (node.Type !== "CallExpr") return;
      const args = nodes(node, "Args");
      for (const word of args) {
        const name = literalWord(word);
        if (name !== undefined && reading.functions.has(name)) add(scope, `function ${name}`);
      }
      const first = args[0];
      if (first === undefined || literalWord(first) !== undefined) return;
      const fixed = fixedHeadCandidates(first, functionNames, reading);
      if (fixed !== undefined) {
        for (const name of fixed) add(scope, `function ${name}`);
        return;
      }
      const arrayHead = localArrayCommand(units, reading, unit, scope, first);
      if (arrayHead !== undefined) {
        if (reading.functions.has(arrayHead)) add(scope, `function ${arrayHead}`);
        return;
      }
      const basename = guardedBasename(units, reading, unit, scope, first);
      if (basename !== undefined) {
        for (const name of functionNames)
          if (name.slice(name.lastIndexOf("/") + 1) === basename) add(scope, `function ${name}`);
        return;
      }
      const position = wholeArguments(first) ? 1 : positionalCommand(first);
      if (position !== undefined) {
        const forwarded = forwardedCalls(reading, scope, node);
        if (forwarded !== undefined) {
          const candidates = forwarded.calls.map((call) => call[forwarded.skip + position - 1]);
          if (
            candidates.every(
              (candidate) => candidate === undefined || literalWord(candidate) !== undefined
            )
          ) {
            for (const candidate of candidates) {
              const name = literalWord(candidate);
              if (name !== undefined && reading.functions.has(name)) add(scope, `function ${name}`);
            }
            return;
          }
        }
      }
      wildcard.add(scope);
    });
  }
  if (orphan) for (const name of functionNames) roots.add(`function ${name}`);
  const pending = [...roots];
  const reached = new Set(roots);
  while (pending.length > 0) {
    const from = pending.pop() as string;
    const next = [...(edges.get(from) ?? [])];
    if (wildcard.has(from)) next.push(...functionNames.map((name) => `function ${name}`));
    for (const to of next) {
      if (reached.has(to)) continue;
      reached.add(to);
      pending.push(to);
    }
  }
  return reached;
}

function activeScope(reading: Reading, unit: Unit, scope: string): boolean {
  return (
    reading.reachable.has(scope) && (unit.owner === undefined || reading.reachable.has(unit.owner))
  );
}

/** Reads every write of every unit until no taint, shape or nameref changes. Taints only grow,
 *  shapes only shrink and a nameref changes at most twice, so the reading settles; one that does
 *  not within the rounds below throws rather than answer from a partial reading. */
function readWrites(units: readonly Unit[], orphan: boolean): Reading {
  const reading: Reading = {
    variables: new Map(),
    aliases: new Map(),
    functions: new Map(),
    functionNodes: new Map(),
    callWords: new Map(),
    callScopes: new Map(),
    moves: new Map(),
    locals: new Map(),
    shapes: new Map(),
    calls: new Map(),
    moved: new Set(),
    mentioned: new Set(),
    refused: new Map(),
    reachable: new Set(),
    units,
  };
  for (const unit of units) {
    const commandWords = new Set<ShellNode>();
    commandsOf(unit, (node, scope) => {
      if (node.Type === "FuncDecl") {
        const name = value(child(node, "Name"));
        reading.functions.set(name, [...(reading.functions.get(name) ?? []), unit.file]);
        reading.functionNodes.set(name, [...(reading.functionNodes.get(name) ?? []), node]);
      }
      const call = "Cmd" in node ? child(node, "Cmd") : undefined;
      if (call?.Type === "CallExpr") {
        const args = nodes(call, "Args");
        const literals = args.map(literalWord);
        if (args[0] !== undefined) commandWords.add(args[0]);
        const command = literals[0];
        if (command !== undefined) {
          // Past a word that may make no word or many, no argument's position is known.
          let placed = true;
          const named = args.slice(1).map((word, at) => {
            const literal = placed ? literals[at + 1] : undefined;
            if (!oneWord(word)) placed = false;
            return literal !== undefined && /^[A-Za-z_]\w*$/.test(literal) ? literal : undefined;
          });
          reading.calls.set(command, [...(reading.calls.get(command) ?? []), named]);
          reading.callWords.set(command, [
            ...(reading.callWords.get(command) ?? []),
            args.slice(1),
          ]);
          reading.callScopes.set(command, [...(reading.callScopes.get(command) ?? []), scope]);
        }
        const first = commandAt(literals);
        const runs = first === undefined ? undefined : literals[first];
        // `set` moves the arguments with any word but an option (`-e`, `+x`) or `-o`'s name.
        const rest = first === undefined ? [] : literals.slice(first + 1);
        let sets = false;
        for (let at = 0; at < rest.length && !sets; at++) {
          const word = rest[at];
          if (word === undefined || word === "-" || word === "--" || !/^[-+]/.test(word))
            sets = true;
          else if (/^[-+]o$/.test(word)) at++;
        }
        if (scope.startsWith("function ") && (runs === "shift" || (runs === "set" && sets))) {
          reading.moved.add(scope);
          reading.moves.set(scope, (reading.moves.get(scope) ?? 0) + 1);
        }
      }
      const variant = value(child(node, "Variant"));
      if (node.Type !== "DeclClause" || !scope.startsWith("function ")) return;
      const args = nodes(node, "Args");
      const global = args.some(
        (arg) =>
          arg.Name === undefined && /^-[A-Za-z]*g/.test(literalWord(child(arg, "Value")) ?? "")
      );
      if (variant !== "local" && (global || (variant !== "declare" && variant !== "typeset")))
        return;
      const own = reading.locals.get(scope) ?? new Set<string>();
      for (const arg of args) {
        const name =
          arg.Name === undefined ? literalWord(child(arg, "Value")) : value(child(arg, "Name"));
        if (name !== undefined && /^[A-Za-z_]\w*$/.test(name)) own.add(name);
      }
      reading.locals.set(scope, own);
    });
    for (const word of wordsOf(unit.tree)) {
      const literal = commandWords.has(word) ? undefined : literalWord(word);
      if (literal !== undefined) reading.mentioned.add(literal);
    }
  }
  reading.reachable = reachableScopes(units, reading, orphan);
  for (let round = 0; ; round++) {
    if (round === 32) throw new Error("the start reader's writes did not settle in 32 rounds");
    let changed = false;
    for (const unit of units)
      commandsOf(unit, (node, scope, input) => {
        if (!activeScope(reading, unit, scope)) return;
        if (writes(reading, unit, node, scope, input)) changed = true;
        // A `-c` string's arguments are the words after its text.
        for (const string of stringsOf(node)) {
          if (!string.own) continue;
          const taint = clean();
          for (const word of string.args.slice(1))
            absorb(taint, taintOfWord(reading, unit, word, scope));
          const key = `string ${unit.file}:${unit.line + lineOf(string.text) - 1}`;
          if (absorb(taintOf(reading, key), taint)) changed = true;
        }
      });
    if (!changed) return reading;
  }
}

type CommandReading = { names: string[]; refused: string[] };

/** One simple command, read: each secret-named setting its words give a process's arguments,
 *  directly or through a variable (readWord), each word the reader cannot read, and each
 *  program it runs that the reader cannot read (programsOf), refused by name. */
function readCommand(reading: Reading, unit: Unit, call: ShellNode, scope: string): CommandReading {
  const names: string[] = [];
  const refused: string[] = [];
  const args = nodes(call, "Args");
  const literals = args.map(literalWord);
  const first = commandAt(literals);
  if (first === undefined) return { names, refused };
  if (args.length === 0 || passedOver(literals[first], literals[first + 1], first === 0))
    return { names, refused };
  const command = literals[first] ?? sourceOf(unit.text, args[first] as ShellNode);
  if (literals[first] === "eval") {
    refused.push(`${sourceOf(unit.text, call)}: eval runs text this reader does not read`);
    return { names, refused };
  }
  for (const program of programsOf(args)) {
    if (program.kind === "word") {
      // A command word built from the function's own arguments is known only from its callers
      // (argumentsResolved); where they are not all seen, its value is unread whatever they give.
      const unresolved =
        readsOwnArguments(program.word, scope) && !argumentsResolved(reading, scope);
      if (unresolved || taintOfWord(reading, unit, program.word, scope).runs)
        refused.push(
          `"${sourceOf(unit.text, program.word)}": a command word whose value may name a shell, eval, trap, mapfile or xargs, whose text this reader does not read`
        );
    } else if (program.kind === "xargs")
      refused.push("xargs: xargs makes its input into arguments, which this reader does not read");
    else if (program.kind === "stdin")
      refused.push(
        `${program.command}: a shell that reads its program from standard input, which this reader does not read`
      );
    else if (program.kind === "split")
      refused.push(
        `${program.command}: env splits its text into words, which this reader does not read`
      );
    else {
      const tree = parsedString(unit, program.text);
      if (typeof tree === "string")
        refused.push(`${program.command} ${sourceOf(unit.text, program.text)}: ${tree}`);
    }
  }
  const channel =
    first === 0
      ? channelOf(
          args,
          literals,
          (array) => shapeOf(reading, array, scope),
          (each) => citedChannel(reading, each)
        )
      : new Set<number>();
  args.forEach((word, at) => {
    if (at < first || channel.has(at)) return;
    const read = readWord(reading, unit, word, scope, false);
    for (const { name, through } of read.found)
      names.push(through === undefined ? name : `${name} (through ${through})`);
    for (const { text, why, whole, from } of read.unread)
      refused.push(
        whole
          ? `${command} ${text}: ${why}`
          : from === undefined
            ? `${text}: ${why}`
            : `${text}: ${why}, from ${from.join(" ")}`
      );
  });
  return { names: [...new Set(names)], refused: [...new Set(refused)] };
}

/** What the scan takes as given about the environment the scripts run in: LEGION_E2E_KIND names
 *  the kind binary to run (lib/kind-sandbox.sh), so `"$kind_bin" create cluster` is that program
 *  and not `source` of a file named create. */
const assumptions = { programs: ["LEGION_E2E_KIND"] } as const;

/** The source scan of `tree` (`./source-scan`), once per tree: every script of its scripts/e2e and
 *  scripts/e2e/lib, and every file a source in one of them reaches, wherever in the tree, read as
 *  the shell reads it. A start that leaks lives as readily in a sourced library as in the script,
 *  so the scan reads what the scripts reach and not only the scripts. The tree is the checkout
 *  unless a control names one of its own. */
const scans = new Map<string, SourceScan>();
function scanOf(tree: string): SourceScan {
  let found = scans.get(tree);
  if (found === undefined) {
    // The files that are there, not the tracked ones: a script added and not yet committed runs
    // like any other, so the scan reads it too. They are read in the order of their names, which
    // is the same on every machine, and not in the order the file system lists them.
    const scripts = [join(tree, "scripts", "e2e"), join(tree, "scripts", "e2e", "lib")]
      .flatMap((dir) =>
        readdirSync(dir)
          .sort()
          .map((name) => join(dir, name))
      )
      .filter((path) => path.endsWith(".sh"));
    found = scanSources(tree, scripts, assumptions);
    scans.set(tree, found);
  }
  return found;
}

/** Every file the scan read. */
function scanned(tree: string = repoRoot): string[] {
  return scanOf(tree).read;
}

/** Every source command of a scanned file whose file the scan cannot name, with why, in the
 *  order of their text. Such a file is never read, so a start that leaks inside it is unseen: the
 *  scan refuses these rather than passing over them. */
function unreadable(tree: string = repoRoot): string[] {
  return [...scanOf(tree).refused].sort();
}

/** The reading of every simple command of every scanned file, and of every command string one
 *  runs, at its file and line, with the writes the reader refuses; kept per tree. */
const commandReadings = new Map<string, { at: string; reading: CommandReading }[]>();
function scannedCommands(tree: string): { at: string; reading: CommandReading }[] {
  const known = commandReadings.get(tree);
  if (known !== undefined) return known;
  const found: { at: string; reading: CommandReading }[] = [];
  const files = new Map<string, { file: string; text: string; tree: ShellNode }>();
  for (const path of scanned(tree)) {
    const parsed = parseShellFile(path);
    if ("error" in parsed)
      found.push({ at: relative(tree, path), reading: { names: [], refused: [parsed.error] } });
    else files.set(path, { file: relative(tree, path), text: parsed.text, tree: parsed.tree });
  }
  for (const group of scanOf(tree).readByScript) {
    const units = unitsOf(
      group.read.flatMap((path) => {
        const file = files.get(path);
        return file === undefined ? [] : [file];
      })
    );
    const reading = readWrites(units, (statSync(group.script).mode & 0o111) === 0);
    for (const [at, refused] of reading.refused)
      found.push({ at, reading: { names: [], refused } });
    for (const unit of units)
      commandsOf(unit, (node, scope) => {
        if (!activeScope(reading, unit, scope)) return;
        if (node.Type !== "CallExpr") return;
        found.push({
          at: `${unit.file}:${unit.line + lineOf(node)}`,
          reading: readCommand(reading, unit, node, scope),
        });
      });
  }
  commandReadings.set(tree, found);
  return found;
}

/** Every command whose arguments carry a secret-named setting, as `file:line: NAMES`. */
function startsWithSecretArguments(tree: string = repoRoot): string[] {
  const byLine = new Map<string, string[]>();
  for (const { at, reading } of scannedCommands(tree))
    if (reading.names.length > 0)
      byLine.set(at, [...new Set([...(byLine.get(at) ?? []), ...reading.names])]);
  return [...byLine].map(([at, names]) => `${at}: ${names.join(" ")}`);
}

/** Every word, write or program the reader refuses, by file and line. */
function unreadableStarts(tree: string = repoRoot): string[] {
  return [
    ...new Set(
      scannedCommands(tree).flatMap(({ at, reading }) =>
        reading.refused.map((why) => `${at}: ${why}`)
      )
    ),
  ].sort();
}

/** Each finding the scan makes in a process's arguments, as `file:line: FINDING`, with the
 *  expansion that carries it (`NAME (through $x)`) where one does. */
function secretSettingsFound(tree: string = repoRoot): string[] {
  const found = new Set<string>();
  for (const { at, reading } of scannedCommands(tree))
    for (const name of reading.names) found.add(`${at}: ${name}`);
  return [...found];
}

/** The heading of the doc's list of settings whose name matches secretName and whose value is no
 *  credential, each a table row `| \`file:line\` | \`FINDING\` | reason |`. */
const noCredentialHeading = "Secret-named settings whose value is no credential";

/** The doc's no-credential list, as `file:line: FINDING`. */
function noCredentialSettings(): string[] {
  const doc = readFileSync(
    join(repoRoot, "scripts", "e2e", "docs", "lib", "source-scan.md"),
    "utf8"
  );
  const section = doc.split(/^### /m).find((part) => part.startsWith(noCredentialHeading)) ?? "";
  return [
    ...section.matchAll(/^\| `([^`]+:\d+)` \| `([A-Z_][A-Z0-9_]*(?: \(through [^`]+\))?)` \| \S/gm),
  ].map(([, at, finding]) => `${at}: ${finding}`);
}

/** Each of `entries` without its line, sorted: `file:line: rest` becomes `file:: rest`, every
 *  other byte kept, and an entry with no line (`path: why`, a file the scan cannot parse) stays
 *  as it is. A row that holds the checkout to a list compares these on both sides, so a line
 *  another change adds above a listed site fails nothing, while a new word, finding or reason in
 *  any file still adds an entry. Each entry maps to one key and none is dropped or merged: the
 *  same word at two lines is two keys, and both sorted lists must hold each key as many times. */
function withoutLines(entries: readonly string[]): string[] {
  return entries.map((entry) => entry.replace(/^([^:]*:)\d+(?=: )/, "$1")).sort();
}

/** The text of an array refusal that comes before the words that reach the array, as
 *  readCommand writes it: `"$x": an array whose words come at run time, from "$a" "${!b}"`. */
const arrayOrigins = ": an array whose words come at run time, from ";

/** `entry` with the words its array refusal names after `from` (arrayOrigins) sorted, and every
 *  other byte kept; an entry with no such list stays as it is. The reader keeps those words in a
 *  set (Taint.unread), in the order its rounds reached them, so their order says nothing about
 *  the checkout, and an edit to another file can move it. Sorting both sides of a comparison
 *  drops only that order: a word added or removed, or named a second time, still changes the
 *  entry. The list is read as the arguments of `:`, each one shell word as shfmt parses it, and a
 *  list that is not those words joined by one space each throws, naming the entry, rather than
 *  lose a word. */
function withOriginsSorted(entry: string): string {
  const at = entry.indexOf(arrayOrigins);
  if (at === -1) return entry;
  const head = entry.slice(0, at + arrayOrigins.length);
  const list = entry.slice(head.length);
  const source = `: ${list}`;
  const parsed = parseShellText(`start-settings-origins:${list}`, source);
  if ("error" in parsed)
    throw new Error(`the words of ${entry} are not shell words: ${parsed.error}`);
  const text = Buffer.from(source);
  const statements = nodes(parsed.tree, "Stmts");
  const call = child(statements[0], "Cmd");
  const origins = nodes(call, "Args")
    .slice(1)
    .map((word) => sourceOf(text, word));
  if (statements.length !== 1 || call?.Type !== "CallExpr" || origins.join(" ") !== list)
    throw new Error(`the words of ${entry} are not shell words joined by one space each`);
  return `${head}${origins.sort().join(" ")}`;
}

/** A fresh tree for each control, laid out as the checkout is. A control written in the checkout
 *  is read by every scan of it that runs beside it on another worker, as a script of the tree: the
 *  rows above would report its planted leak or its refused source as real ones, or fail on a file
 *  removed between their listing and their read. A name of this run alone does not keep a
 *  directory scan from reading it. */
const controlTree = temporaryDirectories("start-settings-scan");

/** The checkout, as a script in scripts/e2e binds it. */
const bindRoot = 'root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)';

/** The settings channels' definitions, each in the file the doc cites (channels), for a control
 *  whose start uses one: a command is a channel only where the scan reads its definition there. */
const channelLibraries: readonly { readonly path: string; readonly text: string }[] = [
  {
    path: "scripts/e2e/lib/rig.sh",
    text: "setting_flags() { :; }\nstart_with_settings() { :; }\nstart_held() { :; }\nstart_kept() { :; }",
  },
  { path: "packages/envoy/scripts/lib/exec-env.sh", text: "exec_with_env() { :; }" },
  {
    path: "scripts/e2e/envoy-session-delivery.sh",
    text: `${bindRoot}\n. "$root/packages/envoy/scripts/lib/exec-env.sh"\nisolated_exec() { :; }`,
  },
  { path: "scripts/e2e/nats-callout-sessions.sh", text: "isolated() { :; }" },
];

/** Writes `files`, each a path under a fresh tree and the text of a script, with the mark every
 *  plant carries, and runs `body` on that tree. A file directly in scripts/e2e is a script that
 *  runs, as the tree's are; any other is a library. A file's text starts on its second line. */
function inTree(
  files: readonly { readonly path: string; readonly text: string }[],
  body: (tree: string) => void
): void {
  const tree = controlTree();
  mkdirSync(join(tree, "scripts", "e2e", "lib"), { recursive: true });
  const channelsProvided = channelLibraries.every((library) => files.includes(library));
  const sourceChannels = channelsProvided
    ? channelLibraries.map(({ path }) => `. ${JSON.stringify(join(tree, path))}; `).join("")
    : "";
  for (const file of files) {
    const { path, text } = file;
    mkdirSync(dirname(join(tree, path)), { recursive: true });
    const prefix =
      channelLibraries.includes(file) || !/^scripts\/e2e\/[^/]+\.sh$/.test(path)
        ? ""
        : sourceChannels;
    writeFileSync(
      join(tree, path),
      `#!/usr/bin/env bash\n${prefix}${text}\n${controlPlantMark}\n`,
      {
        mode: /^scripts\/e2e\/[^/]+\.sh$/.test(path) ? 0o755 : 0o644,
      }
    );
  }
  // The channel fixtures are real sources of each planted caller, not definitions merely present
  // elsewhere in the tree. A caller that needs no channel uses no such fixture.
  body(tree);
}

describe("every start of an e2e script keeps its secrets out of its arguments", () => {
  // A scan that enumerated nothing answers "no start leaks" exactly as a clean tree does, so what
  // it read is checked before what it found: the files it must have reached, by name, and a floor
  // under the count. Without this a wrong directory, a filter that selects nothing or a walk that
  // ends at the first file all read green.
  test("the scan reads the scripts and the libraries they reach", () => {
    const read = scanned().map((path) => relative(repoRoot, path));
    for (const name of [
      "scripts/e2e/lib/rig.sh",
      "scripts/e2e/lib/loopback-dsn.sh",
      "scripts/e2e/dispatch-session-settings.sh",
      "packages/envoy/scripts/lib/exec-env.sh",
      "packages/pi-envoy/scripts/role-takeover/clients.sh",
    ]) {
      expect({ name, read: read.includes(name) }).toEqual({ name, read: true });
    }
    expect(read.length).toBeGreaterThan(80);
  });

  // Each control writes its scripts in a tree of its own and marks every one, so a marked file in
  // the checkout is a plant: one a killed run left behind, or one a later test wrote there. It is
  // named here as a plant, rather than read as a script of the tree whose start or source the rows
  // below then report as real.
  test("no file the scan reads in the checkout is a test's planted control", () => {
    expect(
      scanned()
        .filter((path) => readFileSync(path, "utf8").includes(controlPlantMark))
        .map((path) => relative(repoRoot, path))
    ).toEqual([]);
  });

  // A setting whose name matches secretName but whose value is no credential is listed, with its
  // reason, in the doc's "Secret-named settings whose value is no credential". The row holds the
  // scan to that list exactly: a listed site the scan no longer finds fails it, and so does a
  // secret-named setting in a process's arguments that the list does not name.
  // A site matches by its file and complete finding, not by its line (withoutLines).
  test("no start writes a secret-named setting in the arguments it gives, but for the doc's no-credential list", () => {
    const listed = noCredentialSettings();
    expect(listed.length).toBeGreaterThan(0);
    expect(withoutLines(secretSettingsFound())).toEqual(withoutLines(listed));
  });

  // Each refusal is a named exception with a checked reason: either no secret-named setting
  // reaches a process's arguments, or the value is outside the NAME= rule (a DSN given to psql).
  // A new refusal, or an exception no longer refused, fails this row. All files share one
  // namespace, so each group names where its unread words originate.
  // A refusal matches by its file, word and reason (withoutLines): a line written below says
  // where it was found when it was named, and the row does not check it. In an array's refusal,
  // the words named after `from` match in any order, each as many times as it is named
  // (withOriginsSorted).
  test("every start's settings can be read, but for the words named here", () => {
    const exceptions: { why: string; refused: string[] }[] = [
      {
        why: "process-tree.sh:822-839 assigns local batch fixed single-quoted shell text. The sh -c at :908 takes procs_naming as argv[0], then -e patterns and environment-file paths as positional inputs, not shell source. NAMING_SNAP holds the fixed local snap awk program (:844-852), or the literal BEGIN { exit } (:859), and NAMING_MOVED holds the fixed local moved awk program (:853-854). No caller text is interpolated into shell or awk source; these settings hold programs, not credentials.",
        refused: [
          'scripts/e2e/lib/process-tree.sh:908: sh "$batch": a command string that is not literal text, which this reader does not read',
        ],
      },
      {
        why: "mode-switch.sh sets arch_arm_env to LEGION_E2E_MODE_SWITCH_ARM. arch_check_main limits arm to check or keys of arch_mutated; neither the setting's name nor its value is a credential.",
        refused: [
          'scripts/e2e/lib/architect-checks.sh:89: "$arch_arm_env=$arm": a declaration whose name this reader cannot read, of a tainted value',
        ],
      },
      {
        why: "The indirect reads are a port, PID, repository name or required input; BASH_REMATCH reads a jj version or the cache-summary suffix.",
        refused: [
          'scripts/e2e/lib/live-daemon-proof.sh:119: "${BASH_REMATCH[1]}": an expansion whose variable this reader cannot name',
          'scripts/e2e/lib/live-daemon-proof.sh:119: "${BASH_REMATCH[2]}": an expansion whose variable this reader cannot name',
          'scripts/e2e/lib/rig.sh:202: "${!_pid_var}": an expansion whose variable this reader cannot name',
          'scripts/e2e/multi-repo-acceptance.sh:145: "${!name:-}": an expansion whose variable this reader cannot name',
          'scripts/e2e/nats-callout-sessions.sh:478: "${!required:-}": an expansion whose variable this reader cannot name',
          'scripts/e2e/repository-cache-burst-probe.sh:1103: "${BASH_REMATCH[2]}": an expansion whose variable this reader cannot name',
        ],
      },
      {
        why: "reading is the literal array at claude-backend-tmux.sh:1098-1103: timeout, env and bash run step-models-check.sh. Its settings hold paths, URLs and identifiers, with credentials given by *_FILE paths.",
        refused: [
          ...[1104, 1105].map(
            (line) =>
              "scripts/e2e/claude-backend-tmux.sh:" +
              line +
              ': ""${reading[@]}"": a command word whose value may name a shell, eval, trap, mapfile or xargs, whose text this reader does not read'
          ),
        ],
      },
      {
        why: "exec_with_env forwards to exec_with_env_into (exec-env.sh:53), which removes the settings before -- (:62-70), exports them (:111), then execs the remaining words (:113). envoy-session-states.sh:1081-1094 puts ANTHROPIC_API_KEY in those settings and runs setsid/sh with the PID-recording program and Claude Code arguments after --. The reader merges positional taints and retains sh, but does not reconstruct that forwarded program; this exception covers the forwarding site, not arbitrary programs run through it.",
        refused: [
          'packages/envoy/scripts/lib/exec-env.sh:113: ""$@"": a command word whose value may name a shell, eval, trap, mapfile or xargs, whose text this reader does not read',
        ],
      },
      {
        why: "psql_env in dispatch-historical-search-two-builds.sh reads DATABASE_URL through database_url, then pg_url_run removes its password from psql's arguments. pg_url_decode's callers name only pg_url_split_password or key (pg-url.sh:114, :167-168); its printf -v at :199 fills that shell variable, never a process argument. The reader merges positional taints and cannot resolve the output-variable name through these calls.",
        refused: [
          'packages/envoy/scripts/lib/pg-url.sh:199: printf -v "$1": a write whose target name this reader cannot read, of a tainted value',
        ],
      },
      {
        why: "in_workspace's literal program (issue-pod-start-kind.sh:160) changes to the workspace, shifts its path, then execs the caller's command. Its callers run true (:293) or read_in_workspace (:165), which receives jj/git metadata queries (:300-307, :322) and sh -c programs counting tracked and present files (:309-311). Those inspected calls supply metadata commands and paths, not secret-named settings; the reader combines argument taints rather than reconstructing the command forwarded through $@.",
        refused: [
          'scripts/e2e/issue-pod-start-kind.sh:160: ""$@"": a command word whose value may name a shell, eval, trap, mapfile or xargs, whose text this reader does not read',
        ],
      },
      {
        why: "native_build runs its combined arguments at dispatch-live-stop.sh:46. Its caller (:204) supplies bash, the archived tree's pack-plugin.sh, the package name and an output path, not secret-named settings. The reader retains the shell name but does not bind those positions or read that script as a shell program.",
        refused: [
          'scripts/e2e/dispatch-live-stop.sh:46: ""$@"": a command word whose value may name a shell, eval, trap, mapfile or xargs, whose text this reader does not read',
        ],
      },
      {
        why: "build-tmux.sh:200 gives run a build-step label, sh and build.sh from the GNU make source tree. run shifts the label (:111) and runs the remaining arguments (:112). The reader combines its arguments rather than binding a shell's script operand; these words name the build script, not a secret setting.",
        refused: [
          'scripts/e2e/lib/build-tmux.sh:112: ""$@"": a command word whose value may name a shell, eval, trap, mapfile or xargs, whose text this reader does not read',
        ],
      },
      {
        why: "plan-pointer-drive.sh:414-416 gives start_process bash and packages/dispatch/e2e/run-server.sh, with DATABASE_URL and its other settings as prefix environment assignments. start_process runs its remaining arguments at rig.sh:438. The reader retains bash in the combined arguments but does not bind its script operand; no secret-named setting is in these command arguments.",
        refused: [
          'scripts/e2e/lib/rig.sh:438: ""$@"": a command word whose value may name a shell, eval, trap, mapfile or xargs, whose text this reader does not read',
        ],
      },
      {
        why: "isolated_exec (envoy-session-delivery.sh:669-679) exports the settings before -- (:676), then execs the remaining words (:678). The word that reads as a shell is bash, the name of Oh My Pi's tool in --tools bash (:1487), which start_pi passes to omp after -- setsid $omp (:1493-1494): an argument of omp, not a program. The settings reach the process through the export, not its arguments; this exception covers the forwarding site, not arbitrary programs run through it.",
        refused: [
          'scripts/e2e/envoy-session-delivery.sh:678: ""$@"": a command word whose value may name a shell, eval, trap, mapfile or xargs, whose text this reader does not read',
        ],
      },
      {
        why: "dispatch_driver_log_check shifts a step label and runs the remaining arguments. dispatch_task_form_check and dispatch_witness_check pass dispatch_driver_in_dir, dispatch_driver_fetch_history, dispatch_driver_playwright, dispatch_driver_keep_results, dispatch_task_form_playwright, dispatch_task_form_keep_results, dispatch_task_form_archive_base, dispatch_task_form_strict, dispatch_task_form_start_pg, dispatch_task_form_no_go_skips, dispatch_witness_prepare_source, go_tests_passed, cp, pg_ctl, env with bun and lib/witness-closure.ts, or bash with packages/envoy/scripts/build-dispatch-build.sh. These programs and functions run bun, bunx, go, git, jq, tar, find and cp with paths, revisions, test names and non-secret settings; no secret-named setting is in those arguments. The reader combines the forwarded positions rather than reconstructing the shell program they may name. dispatch_driver_in_dir's own forwarding has its entry below, because in two groups its arguments reach it through this site rather than from its literal callers.",
        refused: [
          'scripts/e2e/lib/dispatch-driver.sh:49: ""$@"": a command word whose value may name a shell, eval, trap, mapfile or xargs, whose text this reader does not read',
        ],
      },
      {
        why: "dispatch_driver_in_dir (dispatch-driver.sh:54) changes to its first argument's directory and runs its remaining arguments. Its literal calls pass bun -e with fixed text (dispatch-task-form-rows.sh:107) and env PLAYWRIGHT_JSON_OUTPUT_NAME=<a report path> bunx playwright test (dispatch-driver.sh:63). Its name is also an argument word of dispatch_task_form_check and dispatch_witness_check (dispatch-task-form-rows.sh:82, :121-125, :130, :153-154, :160, :162, :165; dispatch-witness-classes.sh:127-130, :132), which run it through dispatch_driver_log_check's forwarding at :49 (the exception above), so in the dispatch-task-form-rows.sh and dispatch-witness-classes.sh groups its own arguments are not known from its calls. Those callers pass go test and go build with package paths, test names and an ldflags commit, bun install, bun run and bun scripts of the checkout with paths, bunx playwright install chromium, and env DISPATCH_BUILD=<a commit> bun run build:web; no secret-named setting is among those words.",
        refused: [
          'scripts/e2e/lib/dispatch-driver.sh:54: ""$@"": a command word whose value may name a shell, eval, trap, mapfile or xargs, whose text this reader does not read',
        ],
      },
      {
        why: "The command strings run readiness checks (a container log, a port, an issue and its claim), record a process's pid, enter a role's namespaces, mount an NFS server, compare package versions, or remove a scratch path. share-volumes-kind.sh:263's token is a written-by-pod timestamp, not a credential. github-apps.sh:489 runs the operator's token command, whose output is the credential, not its command text. The claim token used at claude-backend-tmux.sh:1440 is not a NAME= setting; this rule does not cover credentials in other argument forms.",
        refused: [
          "scripts/e2e/claude-backend-tmux.sh:1310: sh \"'$work/legion' state --json --config '$work/legion.yaml' | jq -e --arg issue '$issue' '.admission.active == [\\$issue]' >/dev/null\": a command string that is not literal text, which this reader does not read",
          "scripts/e2e/claude-backend-tmux.sh:1440: sh \"'$work/legion' claims list --json --config '$work/legion.yaml' --operator-token-file '$work/operator-token' |\n    jq -e --arg token '$token' --argjson gen '$generation' '.claims[] | select(.token == \\$token) | .generation > \\$gen' >/dev/null\": a command string that is not literal text, which this reader does not read",
          "scripts/e2e/claude-backend-tmux.sh:364: sh \"docker logs '$nats_container' 2>&1 | grep -q 'Server is ready'\": a command string that is not literal text, which this reader does not read",
          'scripts/e2e/clean-session-stop-tmux.sh:302: sh "$record_pid_sh": a command string that is not literal text, which this reader does not read',
          "scripts/e2e/dispatch-session-settings.sh:320: sh \"curl -fsS http://127.0.0.1:$dispatch_port/healthz | jq -e '.ok and .nats'\": a command string that is not literal text, which this reader does not read",
          ...[1090, 326].map(
            (line) =>
              "scripts/e2e/envoy-session-states.sh:" +
              line +
              ': sh "$record_pid_sh": a command string that is not literal text, which this reader does not read'
          ),
          'scripts/e2e/issue-pod-start-kind.sh:159: sh "$role_enter_sh": a command string that is not literal text, which this reader does not read',
          'scripts/e2e/lib/github-apps.sh:489: sh "$command": a command string that is not literal text, which this reader does not read',
          'scripts/e2e/multi-repo-acceptance.sh:263: trap "rm -f $quoted_tmp; cleanup; exit 130": a command string that is not literal text, which this reader does not read',
          'scripts/e2e/multi-repo-acceptance.sh:265: trap "rm -f $quoted_tmp; cleanup; exit 143": a command string that is not literal text, which this reader does not read',
          'scripts/e2e/multi-repo-acceptance.sh:554: sh "$role_enter_sh": a command string that is not literal text, which this reader does not read',
          "scripts/e2e/repository-cache-burst-probe.sh:518: trap \"rm -rf '$dir'\": a command string that is not literal text, which this reader does not read",
          'scripts/e2e/share-volumes-kind.sh:190: sh "mkdir -p /tmp/share-check && mount -t nfs $server:/team /tmp/share-check && cat /tmp/share-check/seed.txt; umount /tmp/share-check": a command string that is not literal text, which this reader does not read',
          'scripts/e2e/share-volumes-kind.sh:240: sh "$role_enter_sh": a command string that is not literal text, which this reader does not read',
          "scripts/e2e/share-volumes-kind.sh:264: sh \"printf '%s\\n' '$token' >/mnt/scratch/from-issue-pod && ls -ln /mnt/scratch/from-issue-pod\": a command string that is not literal text, which this reader does not read",
          'scripts/e2e/share-volumes-kind.sh:76: sh "$shutdown": a command string that is not literal text, which this reader does not read',
          'scripts/e2e/shared-clone-kind.sh:341: sh "$role_enter_sh": a command string that is not literal text, which this reader does not read',
          'scripts/e2e/shared-clone-kind.sh:350: sh "cd $clone && jj log --ignore-working-copy --no-graph --color=never -r \'master@origin\' -T \'commit_id ++ \\" \\" ++ description.first_line() ++ \\"\\\\n\\"\'": a command string that is not literal text, which this reader does not read',
          'scripts/e2e/shared-clone-kind.sh:359: sh "cd \\"$clone\\" && jj git fetch": a command string that is not literal text, which this reader does not read',
          ...[408, 412].map(
            (line) =>
              "scripts/e2e/shared-clone-kind.sh:" +
              line +
              ': trap "rm -f \\"$tmp\\"": a command string that is not literal text, which this reader does not read'
          ),
          'scripts/e2e/tar-pin.sh:134: sh "$dpkg_answer": a command string that is not literal text, which this reader does not read',
        ],
      },
      {
        why: "shared-review-kind.sh sources role_enter_sh, which lib/role-namespaces.sh composes from its two namespace-entry programs, and builds agent_bash/agent_proc_bash from find_agent and fixed execution or /proc-observation text (:133-168). The six command-string arguments hold that program text, not settings expanded by the harness. agent_bash deliberately replays the actual agent's captured environment; these entries record unread programs, not proof that the forwarded environment is credential-free.",
        refused: [
          'scripts/e2e/shared-review-kind.sh:171: bash "$agent_bash": a command string that is not literal text, which this reader does not read',
          'scripts/e2e/shared-review-kind.sh:172: bash "$agent_bash": a command string that is not literal text, which this reader does not read',
          'scripts/e2e/shared-review-kind.sh:175: bash "$agent_proc_bash": a command string that is not literal text, which this reader does not read',
          'scripts/e2e/shared-review-kind.sh:171: sh "$role_enter_sh": a command string that is not literal text, which this reader does not read',
          'scripts/e2e/shared-review-kind.sh:172: sh "$role_enter_sh": a command string that is not literal text, which this reader does not read',
          'scripts/e2e/shared-review-kind.sh:175: sh "$role_enter_sh": a command string that is not literal text, which this reader does not read',
        ],
      },
      {
        why: "The fail/note words name a build input and its path or digest (DISPATCH_BIN, BASE_BIN, ISSUER_BIN), not a credential setting. dispatch-openapi-document.sh:60-63 and dispatch-served-addresses.sh:138-141 split each of those three overrides, written NAME:path, at its first colon into the input's name and its path. Both fail naming the input and path when the path is not executable. dispatch-openapi-document.sh also requires it to be a regular file.",
        refused: [
          'scripts/e2e/dispatch-openapi-document.sh:63: fail "${input%%:*}=$value is not an executable file": a setting whose name is a variable, known only at run time',
          'scripts/e2e/dispatch-served-addresses.sh:141: fail "${input%%:*}=$value is not an executable file": a setting whose name is a variable, known only at run time',
          'scripts/e2e/envoy-session-delivery.sh:696: note "$1 is the caller\'s build, not built here: $2=$3, sha256 $4": a setting whose name is a variable, known only at run time',
        ],
      },
      {
        why: "prebuilt_input's name=path label (:411) names a build input for diagnostics: the input's variable name and the executable path or web-app directory it holds.",
        refused: [
          ...[416, 417, 419, 420, 421, 422, 423, 426, 427, 429].map(
            (line) =>
              "scripts/e2e/envoy-session-delivery.sh:" +
              line +
              ': "$label": an array whose words come at run time, from "$name=$path"'
          ),
        ],
      },
      {
        why: "xargs reads find's NUL-separated file names for sha256sum (envoy-session-delivery.sh:389, repository-cache-burst-probe.sh:792), or /proc environ-file paths for grep (lib/process-tree.sh:908); none of that input is a setting.",
        refused: [
          "scripts/e2e/envoy-session-delivery.sh:389: xargs: xargs makes its input into arguments, which this reader does not read",
          "scripts/e2e/lib/process-tree.sh:908: xargs: xargs makes its input into arguments, which this reader does not read",
          "scripts/e2e/repository-cache-burst-probe.sh:792: xargs: xargs makes its input into arguments, which this reader does not read",
        ],
      },
      {
        why: "rum_env holds NAME=value for the five DISPATCH_RUM_* names listed at envoy-session-delivery.sh:1031, including DISPATCH_RUM_CLIENT_TOKEN. isolated_exec exports the words before -- (:614), then execs only the words after it (:616); the unread arguments that remain are the issuer's audience=principal=token-file below and held-port.py's words.",
        refused: [
          'scripts/e2e/envoy-session-delivery.sh:1035: "${rum_env[@]}": an array whose words come at run time, from "$setting=${!setting}" "${!setting}"',
          'scripts/e2e/envoy-session-delivery.sh:614: "${1?}": a declaration whose name this reader cannot read, of a tainted value',
          'scripts/e2e/envoy-session-delivery.sh:616: "$@": an array whose words come at run time, from "${dispatch_identity_audience}=${dispatch_identity_principal}=${identity_token_file}" "$setting=${!setting}" "${!setting}"',
        ],
      },
      {
        why: "The dev OIDC issuer's --token receives AUDIENCE=PRINCIPAL=TOKEN_FILE: an audience, a service-account name and the output token-file path (dispatch-identity.sh:25-26, :33). start_process runs these command words at rig.sh:438.",
        refused: [
          'scripts/e2e/envoy-session-delivery.sh:909: isolated_exec "${dispatch_identity_audience}=${dispatch_identity_principal}=${identity_token_file}": a setting whose name is a variable, known only at run time',
          'scripts/e2e/lib/dispatch-identity.sh:37: start_process "$dispatch_identity_audience=$dispatch_identity_principal=$token_file": a setting whose name is a variable, known only at run time',
          'scripts/e2e/lib/rig.sh:438: "$@": an array whose words come at run time, from "$dispatch_identity_audience=$dispatch_identity_principal=$token_file"',
        ],
      },
      {
        why: "push_env's unread words join the name LEGION_PRIVATE_NAME_RULES_FILE, held in rules_var, to one of three rule-file paths; the seven case-arm writes and the plain write give no credential.",
        refused: [
          ...[430, 431, 432, 433, 434, 435, 436, 437, 438].map(
            (line) =>
              "scripts/e2e/leak-guard-image-probe.sh:" +
              line +
              ': "${push_env[@]}": an array whose words come at run time, from "$rules_var=$rule_file" "$rules_var=$missing_rule_file" "$rules_var=$unparseable_rule_file"'
          ),
        ],
      },
      {
        why: "jj --named receives BRANCH=@-: a bookmark name and a revision, not a credential.",
        refused: [
          ...[434, 438].map(
            (line) =>
              "scripts/e2e/leak-guard-image-probe.sh:" +
              line +
              ': env "$4=@-": a setting whose name is a variable, known only at run time'
          ),
          'scripts/e2e/leak-guard-image-probe.sh:460: jj "$3=@-": a setting whose name is a variable, known only at run time',
        ],
      },
      {
        why: "plan-pointer-drive.sh evaluates its stand-in's recorded arguments: recorded command words, not service credentials.",
        refused: [
          'scripts/e2e/plan-pointer-drive.sh:288: eval "args=( $(cat "$dir/arg.txt") )": eval runs text this reader does not read',
        ],
      },
      {
        why: "require_app_inputs reads an App ID indirectly (:198), checks a numeric ID of at most 12 digits (:201), and printf -v writes implement_app_id or review_app_id (:202). An App ID is not the App's key.",
        refused: [
          'scripts/e2e/lib/github-apps.sh:202: printf -v "${role}_app_id": a write whose target name this reader cannot read, of a tainted value',
        ],
      },
      {
        why: "leftovers.sh:84-85 and :123-124 capture a numeric process owner from a run directory; the reader carries it into owner, stat and start. repository-cache-burst-probe.sh:1028-1029 captures the numeric streams count, used as streams_now and streams_max (:1209).",
        refused: [
          ...[130, 67].map(
            (line) =>
              "scripts/e2e/lib/leftovers.sh:" +
              line +
              ': "$owner": an array whose words come at run time, from "${BASH_REMATCH[1]}"'
          ),
          'scripts/e2e/lib/leftovers.sh:24: "$stat": an array whose words come at run time, from "${BASH_REMATCH[1]}"',
          'scripts/e2e/lib/leftovers.sh:26: "${stat_fields[0]}": an array whose words come at run time, from "${BASH_REMATCH[1]}"',
          'scripts/e2e/lib/leftovers.sh:34: "$1": an array whose words come at run time, from "${BASH_REMATCH[1]}"',
          'scripts/e2e/lib/leftovers.sh:35: "$start": an array whose words come at run time, from "${BASH_REMATCH[1]}"',
          'scripts/e2e/repository-cache-burst-probe.sh:1209: "$streams_max": an array whose words come at run time, from "${BASH_REMATCH[1]}"',
          'scripts/e2e/repository-cache-burst-probe.sh:1209: "$streams_now": an array whose words come at run time, from "${BASH_REMATCH[1]}"',
        ],
      },
      {
        why: "The three _env helpers read the caller's DSN from the variable its name gives, so the name alone is at the call and the DSN never is: require_loopback_env (loopback-dsn.sh:112), run_database_url_env (:157) and psql_env (:179). The reader cannot name that variable, and in each group the helper's own arguments are not known from its calls, so the indirect read stays refused and its value taints what each helper passes on. require_loopback_dsn (:100) and run_database_url (:148) give _loopback_dsn the variable's name, the DSN and the words that say what the run does, and _loopback_dsn moves its arguments (shift 3, :250), so the reader reads them together (:251). It exports NAME=DSN in its command substitution's own subshell, the environment of python3 and none of its arguments, and assigns python3's answer to the caller-named variable by printf -v (:253). Every refused word here is a variable's name, a database's name, a wait description or the helper's own refusal line, and the DSN reaches no process's arguments.",
        refused: [
          ...["$1", "$2", "$3", "$4"].map(
            (word) =>
              'scripts/e2e/lib/loopback-dsn.sh:100: "' +
              word +
              '": an array whose words come at run time, from "${!2-}"'
          ),
          ...["$1", "$2", "$3", "$4", "$5"].map(
            (word) =>
              'scripts/e2e/lib/loopback-dsn.sh:148: "' +
              word +
              '": an array whose words come at run time, from "${!2-}"'
          ),
          ...[112, 157].map(
            (line) =>
              "scripts/e2e/lib/loopback-dsn.sh:" +
              line +
              ': "${!2-}": an expansion whose variable this reader cannot name'
          ),
          'scripts/e2e/lib/loopback-dsn.sh:179: "${!1}": an expansion whose variable this reader cannot name',
          'scripts/e2e/lib/loopback-dsn.sh:251: "$@": an array whose words come at run time, from "${!2-}"',
          'scripts/e2e/lib/loopback-dsn.sh:251: "$_name": an array whose words come at run time, from "${!2-}"',
          'scripts/e2e/lib/loopback-dsn.sh:251: "$_name=$_dsn": a declaration whose name this reader cannot read, of a tainted value',
          'scripts/e2e/lib/loopback-dsn.sh:253: printf -v "$_answer_var": a write whose target name this reader cannot read, of a tainted value',
        ],
      },
      {
        why: "read_port_file's arguments are a port-file path, a caller-named output variable and a PID; the indirect PID read in rig.sh:202 reaches those arguments and the printf -v that writes the port.",
        refused: [
          'scripts/e2e/lib/port-file.sh:19: "$_port_file": an array whose words come at run time, from "${!_pid_var}"',
          'scripts/e2e/lib/port-file.sh:21: printf -v "$_port_var": a write whose target name this reader cannot read, of a tainted value',
          'scripts/e2e/lib/port-file.sh:24: "$_port_pid": an array whose words come at run time, from "${!_pid_var}"',
        ],
      },
      {
        why: "procs_naming builds NAME=run-directory grep patterns (process-tree.sh:893); the reader carries those command words through naming and naming_files (:907-909) into /proc/PID paths and pids (:961-967). The shared p also labels the glob-listed /proc/PID/environ path and its /proc/PID prefix (:873-881), not their contents. The anchored regex at :920-924 captures only a numeric PID from grep's Permission denied complaint; unread_pids merges that capture into the same local pid at :1023. The reader's fixed point carries both origins through proc_start (:67-80, :969), exec_state (:717-735, :980, :997) and names_dir (:317-324, :996). Their stat reads carry PID-derived state, start time and numeric memory bounds, not environment values; exec_state's printf -v writes at :733 and :735 carry those bounds. naming_may_carry (:1078-1082, called at :1012 and :1024) passes the PID through run_descendant (:649) or unread_may_carry (:615) to parents_may_carry (:670-693), whose stat fields supply parent PIDs, start times and ancestry comparisons. Where the reader cannot place an argument by its position, in a function that shifts its arguments (parents_may_carry, :673) or past a call's \"$@\" (held_names_dir's call of names_dir, :385), it reads the function's arguments together, so it also labels names_dir's run-directory test (:320) and parents_may_carry's fixed older-parent helper name (:687). These are process-metadata arguments, not secret-named settings or caller-supplied programs; ps -o FIELD= names a stat field. No refused value here is environment content or arbitrary diagnostic text.",
        refused: [
          'scripts/e2e/lib/process-tree.sh:320: "$dir": an array whose words come at run time, from "$name=$dir" "${BASH_REMATCH[1]}"',
          ...[324, 693, 968, 969, 974, 980, 996, 997, 1012, 1024].map(
            (line) =>
              "scripts/e2e/lib/process-tree.sh:" +
              line +
              ': "$pid": an array whose words come at run time, from "$name=$dir" "${BASH_REMATCH[1]}"'
          ),
          'scripts/e2e/lib/process-tree.sh:908: "${naming_patterns[@]}": an array whose words come at run time, from "$name=$dir"',
          'scripts/e2e/lib/process-tree.sh:909: "$naming": an array whose words come at run time, from "$name=$dir"',
          'scripts/e2e/lib/process-tree.sh:879: "$p": an array whose words come at run time, from "$name=$dir"',
          'scripts/e2e/lib/process-tree.sh:881: "${p%/environ}": an array whose words come at run time, from "$name=$dir"',
          'scripts/e2e/lib/process-tree.sh:922: "${BASH_REMATCH[1]}": an expansion whose variable this reader cannot name',
          ...[970, 980, 997].map(
            (line) =>
              "scripts/e2e/lib/process-tree.sh:" +
              line +
              ': "$before": an array whose words come at run time, from "$name=$dir" "${BASH_REMATCH[1]}"'
          ),
          'scripts/e2e/lib/process-tree.sh:693: "$(proc_start \\"$pid\\")": a substitution whose words come at run time, from "$name=$dir" "${BASH_REMATCH[1]}"',
          ...[53, 76, 677, 721].map(
            (line) =>
              "scripts/e2e/lib/process-tree.sh:" +
              line +
              ': "$stat": an array whose words come at run time, from "$name=$dir" "${BASH_REMATCH[1]}"'
          ),
          ...[57, 71, 72, 615, 649, 1080, 1082].map(
            (line) =>
              "scripts/e2e/lib/process-tree.sh:" +
              line +
              ': "$1": an array whose words come at run time, from "$name=$dir" "${BASH_REMATCH[1]}"'
          ),
          'scripts/e2e/lib/process-tree.sh:726: "$2": an array whose words come at run time, from "$name=$dir" "${BASH_REMATCH[1]}"',
          'scripts/e2e/lib/process-tree.sh:687: "$@": an array whose words come at run time, from "$name=$dir" "${BASH_REMATCH[1]}"',
          ...[684, 686, 687].map(
            (line) =>
              "scripts/e2e/lib/process-tree.sh:" +
              line +
              ': "$at": an array whose words come at run time, from "$name=$dir" "${BASH_REMATCH[1]}"'
          ),
          'scripts/e2e/lib/process-tree.sh:687: "$older": an array whose words come at run time, from "$name=$dir" "${BASH_REMATCH[1]}"',
          ...[684, 687, 690].map(
            (line) =>
              "scripts/e2e/lib/process-tree.sh:" +
              line +
              ': "$parent": an array whose words come at run time, from "$name=$dir" "${BASH_REMATCH[1]}"'
          ),
          ...[683, 684, 686].map(
            (line) =>
              "scripts/e2e/lib/process-tree.sh:" +
              line +
              ': "$shell": an array whose words come at run time, from "$name=$dir" "${BASH_REMATCH[1]}"'
          ),
          ...[681, 683, 693].map(
            (line) =>
              "scripts/e2e/lib/process-tree.sh:" +
              line +
              ': "$start": an array whose words come at run time, from "$name=$dir" "${BASH_REMATCH[1]}"'
          ),
          'scripts/e2e/lib/process-tree.sh:57: ps "$3=": a setting whose name is a variable, known only at run time',
          'scripts/e2e/lib/process-tree.sh:71: "$(proc_stat_field \\"$1\\" 3 state)": a substitution whose words come at run time, from "$name=$dir" "${BASH_REMATCH[1]}"',
          'scripts/e2e/lib/process-tree.sh:787: "${fields[0]}": an array whose words come at run time, from "$name=$dir" "${BASH_REMATCH[1]}"',
          'scripts/e2e/lib/process-tree.sh:729: "${fields[20]}": an array whose words come at run time, from "$name=$dir" "${BASH_REMATCH[1]}"',
          'scripts/e2e/lib/process-tree.sh:726: "${fields[19]}": an array whose words come at run time, from "$name=$dir" "${BASH_REMATCH[1]}"',
          'scripts/e2e/lib/process-tree.sh:690: "${fields[1]}": an array whose words come at run time, from "$name=$dir" "${BASH_REMATCH[1]}"',
          'scripts/e2e/lib/process-tree.sh:730: "${fields[23]:-0}": an array whose words come at run time, from "$name=$dir" "${BASH_REMATCH[1]}"',
          'scripts/e2e/lib/process-tree.sh:730: "${fields[47]:-0}": an array whose words come at run time, from "$name=$dir" "${BASH_REMATCH[1]}"',
          'scripts/e2e/lib/process-tree.sh:732: "${fields[47]}": an array whose words come at run time, from "$name=$dir" "${BASH_REMATCH[1]}"',
          'scripts/e2e/lib/process-tree.sh:732: "${fields[48]:-}": an array whose words come at run time, from "$name=$dir" "${BASH_REMATCH[1]}"',
          ...[733, 735].map(
            (line) =>
              "scripts/e2e/lib/process-tree.sh:" +
              line +
              ': printf -v "$3": a write whose target name this reader cannot read, of a tainted value'
          ),
        ],
      },
      {
        why: "two_builds_hold keeps each build's port with a keeper of the run's own and records that keeper's pid: it builds the pid variable's name from the service's name (two-builds.sh:303) and appends the pid that name holds to two_builds_keeper_pids (:305). The reader cannot name that variable, so the pid is unread, and the cleanup's stop_pid of each keeper (:123) carries it into process-tree.sh's stop_pid, signal_group, freeze_if, proc_start and proc_stat_field. Every refused word there is a pid, a signal name, a /proc path, a process's start time or its stat state, which the two-builds harness reads to stop what it started; no secret-named setting is among them, and the same words already carry the run-directory and BASH_REMATCH origins above.",
        refused: [
          'scripts/e2e/lib/two-builds.sh:123: "$keeper": an array whose words come at run time, from "${!pid_var}"',
          ...[
            159, 160, 208, 215, 216, 218, 221, 339, 340, 341, 343, 344, 345, 346, 348, 351, 352,
          ].map(
            (line) =>
              "scripts/e2e/lib/process-tree.sh:" +
              line +
              ': "$pid": an array whose words come at run time, from "${!pid_var}"'
          ),
          ...[218, 340, 345].map(
            (line) =>
              "scripts/e2e/lib/process-tree.sh:" +
              line +
              ': "$(proc_start \\"$pid\\")": a substitution whose words come at run time, from "${!pid_var}"'
          ),
          ...[340, 345].map(
            (line) =>
              "scripts/e2e/lib/process-tree.sh:" +
              line +
              ': "$start": an array whose words come at run time, from "${!pid_var}"'
          ),
          ...[341, 346].map(
            (line) =>
              "scripts/e2e/lib/process-tree.sh:" +
              line +
              ': "$@": an array whose words come at run time, from "${!pid_var}"'
          ),
          'scripts/e2e/lib/process-tree.sh:351: "$signal": an array whose words come at run time, from "${!pid_var}"',
          ...[53, 76].map(
            (line) =>
              "scripts/e2e/lib/process-tree.sh:" +
              line +
              ': "$stat": an array whose words come at run time, from "$name=$dir" "${!pid_var}" "${BASH_REMATCH[1]}"'
          ),
          ...[57, 71, 72].map(
            (line) =>
              "scripts/e2e/lib/process-tree.sh:" +
              line +
              ': "$1": an array whose words come at run time, from "$name=$dir" "${!pid_var}" "${BASH_REMATCH[1]}"'
          ),
          'scripts/e2e/lib/process-tree.sh:71: "$(proc_stat_field \\"$1\\" 3 state)": a substitution whose words come at run time, from "$name=$dir" "${!pid_var}" "${BASH_REMATCH[1]}"',
        ],
      },
      {
        why: "process_environ's nameref names the caller's entries array (:258); mapfile reads /proc/PID/environ (:259). The refused value here is the path containing the numeric PID propagated from procs_naming, not an environment value.",
        refused: [
          "scripts/e2e/lib/process-tree.sh:259: _environ: a write through a nameref whose target this reader cannot name, of a tainted value",
        ],
      },
      {
        why: "until_true shifts the seconds and description at rig.sh:106, then runs the readiness command at :112 and :122. Its sh -c callers inspect NATS logs, admission and claim generation (claude-backend-tmux.sh:364, :1310-1311, :1440-1442), or Dispatch health (dispatch-session-settings.sh:320). These command strings contain no secret-named NAME= setting; the claim token passed to jq --arg at :1442 is outside this rule. Their separate command-string refusals remain above; these two refusals retain the shell taint at the forwarding sites.",
        refused: [
          ...[112, 122].map(
            (line) =>
              "scripts/e2e/lib/rig.sh:" +
              line +
              ': ""$@"": a command word whose value may name a shell, eval, trap, mapfile or xargs, whose text this reader does not read'
          ),
        ],
      },
      {
        why: "await_start (rig.sh:446-455) shifts the service's name, pid, seconds and description (:448) and runs the readiness command at :450. stage1-skeleton.sh waits with its own await_second (:601), and no word in its group names await_start: the group has no call of it, so its body is active there only through a command word the reader cannot bound. Where a script calls await_start, its calls give literal readiness commands (grep, curl, report_port, reported_port, serving, port_answers) and it is read through them; no secret-named setting is among those words.",
        refused: [
          'scripts/e2e/lib/rig.sh:450: ""$@"": a command word whose value may name a shell, eval, trap, mapfile or xargs, whose text this reader does not read',
        ],
      },
      {
        why: "provision_fixture_buckets (rig.sh:488-494) runs its first argument, a build of envoy's fixturebuckets command, on a NATS URL (:490, :492). Its six callers give that first argument as a path of the run's own build: check-states-publish.sh:213, claude-backend-tmux.sh:1319, clean-session-stop-tmux.sh:812, dispatch-live-stop.sh:368, dispatch-session-settings.sh:277 and envoy-session-states.sh:771, and it is read through them in their groups. Twelve groups source rig.sh and never name it: dispatch-claimant-delivery, dispatch-historical-search-two-builds, dispatch-search-two-builds, dispatch-two-builds, pane-environment-tmux, pane-user-hostile, pane-user-sudo, plan-pointer-drive, results-many-heads, stage1-skeleton, typed-block-parity and verification-results. There its body is active only through the command words the reader cannot bound; in dispatch-two-builds those are until_true's rig.sh:129, :139 and :140, start_process's :477, stop_walked's process-tree.sh:523 and parents_may_carry's :737. No secret-named setting is among its arguments.",
        refused: [
          ...[490, 492].map(
            (line) =>
              "scripts/e2e/lib/rig.sh:" +
              line +
              ': ""$1"": a command word whose value may name a shell, eval, trap, mapfile or xargs, whose text this reader does not read'
          ),
        ],
      },
      {
        why: "The tar pin's ARG values are TAR_VERSION and two SHA-256 digests; problems reports malformed ARG NAME= lines, not a secret setting.",
        refused: [
          'scripts/e2e/lib/tar-pin-verdict.sh:84: "${values[i]}": an array whose words come at run time, from ${line#"ARG ${names[i]}="}',
          'scripts/e2e/lib/tar-pin-verdict.sh:90: "$problems": an array whose words come at run time, from "; it holds ${counts[i]} ARG ${names[i]}= lines, where a pin holds one" ${line#"ARG ${names[i]}="}',
        ],
      },
      {
        why: "The indirect value is a repository owner/name checked against repo_shape_re, quoted only for the failure message (:163), not a credential.",
        refused: [
          'scripts/e2e/multi-repo-acceptance.sh:163: "$(printf \'%q\' \\"${!name}\\")": a substitution whose words come at run time, from "${!name}"',
        ],
      },
      {
        why: "kubectl's selector and map_yaml's KEY=VALUE name the run's own label key (pack-memory-run, repository-cache-burst-run or review-clone-refs-run) and its value.",
        refused: [
          ...[407, 413].map(
            (line) =>
              "scripts/e2e/pack-memory-job.sh:" +
              line +
              ': setsid "$run_label_key=$run_label": a setting whose name is a variable, known only at run time'
          ),
          'scripts/e2e/pack-memory-job.sh:438: map_yaml "$run_label_key=$1": a setting whose name is a variable, known only at run time',
          ...[450, 456].map(
            (line) =>
              "scripts/e2e/repository-cache-burst-job.sh:" +
              line +
              ': setsid "$run_label_key=$run_label": a setting whose name is a variable, known only at run time'
          ),
          'scripts/e2e/repository-cache-burst-job.sh:620: map_yaml "$run_label_key=$1": a setting whose name is a variable, known only at run time',
          'scripts/e2e/review-clone-refs-job.sh:501: map_yaml "$run_label_key=$run": a setting whose name is a variable, known only at run time',
          ...[628, 633].map(
            (line) =>
              "scripts/e2e/review-clone-refs-job.sh:" +
              line +
              ': setsid "$run_label_key=$run": a setting whose name is a variable, known only at run time'
          ),
        ],
      },
      {
        why: "kept is a nameref to head_dirs or base_dirs (plan-pointer-drive.sh:551), the run's kept directories.",
        refused: [
          'scripts/e2e/plan-pointer-drive.sh:554: "${kept[@]}": an array whose words come at run time, from $kept',
        ],
      },
    ];
    expect(exceptions.every(({ why }) => why.length > 0)).toBe(true);
    expect(withoutLines(unreadableStarts().map(withOriginsSorted))).toEqual(
      withoutLines(exceptions.flatMap(({ refused }) => refused).map(withOriginsSorted))
    );
  });

  // One script runs text no reading of this tree can know, by design: plan-pointer-drive.sh reads a
  // stand-in's recorded arguments back with eval. The scan refuses that eval by name, and that
  // refusal, exactly as the scan writes it but for its line (withoutLines), is all it may refuse:
  // a new refusal anywhere, in that script too, fails this row, and so does this one once it no
  // longer occurs.
  test("every library a script of scripts/e2e sources can be read, but for the one eval named here", () => {
    expect(withoutLines(unreadable())).toEqual(
      withoutLines([
        'scripts/e2e/lib/host-tools.sh:40: "$program" which "${candidate##*/}" 2>/dev/null: its name may be `source`: a command substitution this scan does not run',
        'scripts/e2e/plan-pointer-drive.sh:288: eval "args=( $(cat "$dir/arg.txt") )": eval runs text this scan does not parse, which may source a library',
      ])
    );
  });

  // The first direction: a library sourced by a path the scan resolves is read, so a start that
  // leaks inside it is named.
  test("a start in a sourced library of another package is scanned and named", () => {
    inTree(
      [
        {
          path: "packages/envoy/scripts/lib/pg-url.sh",
          text: 'start_process dispatch env -i PATH="$PATH" DATABASE_URL="$url" true',
        },
        {
          path: "scripts/e2e/sourced-scan.sh",
          text: `${bindRoot}\n. "$root/packages/envoy/scripts/lib/pg-url.sh"`,
        },
      ],
      (tree) => {
        expect(unreadable(tree)).toEqual([]);
        expect(startsWithSecretArguments(tree)).toEqual([
          "packages/envoy/scripts/lib/pg-url.sh:2: DATABASE_URL",
        ]);
      }
    );
  });

  // The second direction, and the one that would have caught a workaround: a library sourced
  // through a variable is read through what the variable holds at the source, and where that is
  // not known the line is a refusal naming the file and line, never a silent skip. The leak
  // planted behind an unknown variable is unseen, which is why the line itself must fail.
  test("a library sourced through a variable is read through its binding, or fails the scan by name", () => {
    const library = {
      path: "packages/envoy/scripts/lib/pg-url.sh",
      text: 'start_process dispatch env -i PATH="$PATH" DATABASE_URL="$url" true',
    };
    inTree(
      [
        library,
        {
          path: "scripts/e2e/sourced-scan.sh",
          text: `${bindRoot}\npg_url_lib=$root/packages/envoy/scripts/lib/pg-url.sh\n. "$pg_url_lib"`,
        },
      ],
      (tree) => {
        expect(unreadable(tree)).toEqual([]);
        expect(startsWithSecretArguments(tree)).toEqual([
          "packages/envoy/scripts/lib/pg-url.sh:2: DATABASE_URL",
        ]);
      }
    );
    inTree(
      [library, { path: "scripts/e2e/sourced-scan.sh", text: `${bindRoot}\n. "$pg_url_lib"` }],
      (tree) => {
        expect(unreadable(tree)).toEqual([
          'scripts/e2e/sourced-scan.sh:3: . "$pg_url_lib": $pg_url_lib holds nothing known here',
        ]);
        expect(startsWithSecretArguments(tree)).toEqual([]);
      }
    );
  });

  // A path that reaches a directory is not a file the scan read. Taken for one, the walk queued
  // the directory and its read threw, so each of the scan's rows failed on that throw and none
  // named the line. It is refused by name, and the scan reads on past it.
  test("a library sourced as a directory is refused by name, and the scan reads on", () => {
    inTree(
      [
        {
          path: "packages/envoy/scripts/lib/pg-url.sh",
          text: 'start_process dispatch env -i PATH="$PATH" DATABASE_URL="$url" true',
        },
        {
          path: "scripts/e2e/sourced-scan.sh",
          text: `${bindRoot}\n. "$root/packages/envoy/scripts/lib"\n. "$root/packages/envoy/scripts/lib/pg-url.sh"`,
        },
      ],
      (tree) => {
        expect(
          scanned(tree)
            .map((path) => relative(tree, path))
            .sort()
        ).toEqual(["packages/envoy/scripts/lib/pg-url.sh", "scripts/e2e/sourced-scan.sh"]);
        expect(unreadable(tree)).toEqual([
          'scripts/e2e/sourced-scan.sh:3: . "$root/packages/envoy/scripts/lib": names no regular file',
        ]);
        expect(startsWithSecretArguments(tree)).toEqual([
          "packages/envoy/scripts/lib/pg-url.sh:2: DATABASE_URL",
        ]);
      }
    );
  });

  test("a library function is read when called, not merely because its file is sourced", () => {
    for (const call of ["pack", "leak", "outer", 'read -r fn <<<leak; "$fn"', "trap 'leak' EXIT"]) {
      inTree(
        [
          {
            path: "scripts/e2e/lib/reachability.sh",
            text: 'pack() { :; }\nleak() { env DATABASE_URL="$url" true; }\nouter() { leak; }',
          },
          {
            path: "scripts/e2e/reachability.sh",
            text: `${bindRoot}\n. "$root/scripts/e2e/lib/reachability.sh"\n${call}`,
          },
        ],
        (tree) => {
          const finding = "scripts/e2e/lib/reachability.sh:3: DATABASE_URL";
          if (call === "pack") expect(startsWithSecretArguments(tree)).not.toContain(finding);
          else expect(startsWithSecretArguments(tree)).toContain(finding);
        }
      );
    }
  });

  // A function a script never calls by a command word of its own, but names as an argument word
  // of a forwarder that runs its arguments (hnsw-freeze.sh's run_stage and checkpoint,
  // dispatch-github-verified.sh's step/need/spec, rig.sh's start_process): its body is reached,
  // and a secret-named setting in it is named with its file and line. The control's `quiet` case
  // is the same tree with the leaking function's name never written anywhere.
  test("a function named only as a forwarder's argument is still read", () => {
    const forwarders = [
      ["shifted", 'run() { shift 2; "$@"; }', "run label log leak extra"],
      ["whole", 'run() { "$@"; }', "run leak extra"],
      ["positional", 'run() { "$3"; }', "run label log leak"],
      ["nested", 'step() { shift; "$@"; }\nneed() { step why "$@"; }', "need leak extra"],
      ["quiet", 'run() { shift 2; "$@"; }', "run label log pack"],
    ] as const;
    for (const [name, library, call] of forwarders) {
      inTree(
        [
          {
            path: "scripts/e2e/lib/forwarded.sh",
            text: `pack() { :; }\nleak() { env DATABASE_URL="$url" true; }\n${library}`,
          },
          {
            path: "scripts/e2e/forwarded.sh",
            text: `${bindRoot}\n. "$root/scripts/e2e/lib/forwarded.sh"\n${call}`,
          },
        ],
        (tree) => {
          const found = startsWithSecretArguments(tree);
          const finding = "scripts/e2e/lib/forwarded.sh:3: DATABASE_URL";
          if (name === "quiet") expect(found).not.toContain(finding);
          else expect(found).toContain(finding);
        }
      );
    }
  });

  // A one-file root group (a script directly in scripts/e2e that sources nothing) whose top level
  // calls a run_stage-style forwarder. The reader resolves the forwarder's own arguments through its
  // callers only where the group holds one definition of it, a call by its literal name is read,
  // and no other word names it; a resolved command word is then read as that command.
  describe("a forwarded command word resolves through its callers only when they are all read", () => {
    const forwarder = 'run_stage() { local label=$1; shift; "$@"; }';
    const commandWord =
      ': ""$@"": a command word whose value may name a shell, eval, trap, mapfile or xargs, whose text this reader does not read';
    const solo = (text: string, check: (tree: string) => void) =>
      inTree([{ path: "scripts/e2e/solo.sh", text }], check);

    test("(a) a caller's command with a secret-named setting is named at that caller", () => {
      solo(`${forwarder}\nrun_stage build env DATABASE_URL="$url" true`, (tree) => {
        expect(startsWithSecretArguments(tree)).toContain("scripts/e2e/solo.sh:3: DATABASE_URL");
      });
    });

    test("(b) a caller's unread word is refused at that caller", () => {
      solo(`${forwarder}\nrun_stage build "\${!cmd}" x`, (tree) => {
        expect(unreadableStarts(tree)).toContain(
          'scripts/e2e/solo.sh:3: "${!cmd}": an expansion whose variable this reader cannot name'
        );
      });
    });

    test("(c) a second definition in the group keeps the refusal; one definition clears it", () => {
      solo(`${forwarder}\nrun_stage build go version`, (tree) => {
        expect(unreadableStarts(tree)).toEqual([]);
      });
      solo(`${forwarder}\n${forwarder}\nrun_stage build go version`, (tree) => {
        expect(unreadableStarts(tree)).toContain(`scripts/e2e/solo.sh:2${commandWord}`);
      });
    });

    test("a function another word names keeps the refusal, since a call the reader does not read may run it", () => {
      solo(`${forwarder}\nfwd() { "$@"; }\nfwd run_stage build go version`, (tree) => {
        expect(unreadableStarts(tree)).toContain(`scripts/e2e/solo.sh:2${commandWord}`);
      });
    });

    test("an indirect argument resolves only through one definition", () => {
      const reader = 'show() { env "${!1}" true; }';
      solo(`${reader}\nshow name\nname=value`, (tree) => {
        expect(unreadableStarts(tree)).toEqual([]);
      });
      solo(`${reader}\n${reader}\nshow name\nname=value`, (tree) => {
        expect(unreadableStarts(tree)).toContain(
          'scripts/e2e/solo.sh:2: "${!1}": an expansion whose variable this reader cannot name'
        );
      });
    });
  });

  test("a shifted command in a nested branch names the direct caller's command", () => {
    for (const [name, want] of [
      ["true", false],
      ["leak", true],
    ] as const) {
      inTree(
        [
          {
            path: "scripts/e2e/nested-shift.sh",
            text: [
              'leak() { env DATABASE_URL="$url" true; }',
              'run() { if true; then shift; if true; then "$1"; fi; fi; }',
              `run x ${name}`,
            ].join("\n"),
          },
        ],
        (tree) => {
          expect(
            startsWithSecretArguments(tree).some((entry) => entry.includes("DATABASE_URL"))
          ).toBe(want);
        }
      );
    }
  });

  test("a shift repeated in a loop does not prove a single command position", () => {
    inTree(
      [
        {
          path: "scripts/e2e/loop-shift.sh",
          text: [
            'leak() { env DATABASE_URL="$url" true; }',
            'run() { while true; do shift; "$1"; done; }',
            "run x true leak",
          ].join("\n"),
        },
      ],
      (tree) => {
        expect(startsWithSecretArguments(tree)).toContain(
          "scripts/e2e/loop-shift.sh:2: DATABASE_URL"
        );
      }
    );
  });

  test("a named indirect scalar does not move the following command position", () => {
    for (const [call, want] of [
      ["wrapper db", false],
      ['wrapper "$unknown"', true],
    ] as const) {
      inTree(
        [
          {
            path: "scripts/e2e/indirect-command-position.sh",
            text: [
              'leak() { env DATABASE_URL="$url" true; }',
              'run() { if true; then shift; "$1"; fi; }',
              'wrapper() { run "${!1}" true; }',
              'db="value"',
              call,
            ].join("\n"),
          },
        ],
        (tree) => {
          expect(
            startsWithSecretArguments(tree).some((entry) => entry.includes("DATABASE_URL"))
          ).toBe(want);
        }
      );
    }
  });

  test("an array command has a fixed first word only while its local binding stays unchanged", () => {
    const cases = [
      ['local -a post=(true "$body" "$(printf ok)"); "${post[@]}"', "", false],
      ['local -a post=(true leak); "${post[@]}" || true; "${post[@]}"', "", false],
      ['local -a post=(true leak); "${post[@]}" || false; "${post[@]}"', "", false],
      [
        'local -a post=(true leak); "${post[@]}" || helper; "${post[@]}"',
        "helper() { post[0]=leak; }",
        true,
      ],
      ['local -a post=(true leak); unset "post[0]"; "${post[@]}"', "", true],
      ['local -a post=(true leak); printf -v "post[0]" %s leak; "${post[@]}"', "", true],
      ['local -a post=(true leak); local -n ref=post; ref[0]=leak; "${post[@]}"', "", true],
      ['local -a post=("${prefix[@]}" true); "${post[@]}"', "", true],
      ['local -a post=(true [0]=leak); "${post[@]}"', "", true],
      ['local -a post=(true leak); change; "${post[@]}"', "change() { post[0]=leak; }", true],
      ['local -a post=(true leak); :; "${post[@]}"', "trap 'post=(leak)' USR1", true],
      ['local -a post=(true leak); :; "${post[@]}"', "set -T; trap 'post[0]=leak' DEBUG", true],
    ] as const;
    for (const [body, setup, want] of cases) {
      inTree(
        [
          {
            path: "scripts/e2e/array-head.sh",
            text: [
              'leak() { env DATABASE_URL="$url" true; }',
              setup,
              `run() { ${body}; }`,
              "run",
            ].join("\n"),
          },
        ],
        (tree) => {
          expect(
            startsWithSecretArguments(tree).some((entry) => entry.includes("DATABASE_URL"))
          ).toBe(want);
        }
      );
    }
  });

  test("a known array head still reaches a same-named function", () => {
    inTree(
      [
        {
          path: "scripts/e2e/array-function-head.sh",
          text: [
            'runner() { env DATABASE_URL="$url" true; }',
            'run() { local -a post=(runner "$body"); "${post[@]}"; }',
            "run",
          ].join("\n"),
        },
      ],
      (tree) => {
        expect(startsWithSecretArguments(tree)).toContain(
          "scripts/e2e/array-function-head.sh:2: DATABASE_URL"
        );
      }
    );
  });

  test("a known array head does not hide a secret in its arguments", () => {
    inTree(
      [
        {
          path: "scripts/e2e/array-head-argument.sh",
          text: 'run() { local -a post=(true "DATABASE_URL=$url"); "${post[@]}"; }\nrun',
        },
      ],
      (tree) => {
        expect(startsWithSecretArguments(tree)).toContain(
          "scripts/e2e/array-head-argument.sh:2: DATABASE_URL (through ${post[@]})"
        );
      }
    );
  });

  test("a basename guard bounds the called function without hiding a matching function", () => {
    for (const [guard, wantLeak] of [
      ['if [ "${program##*/}" != mise ]; then break; fi', false],
      ['if [ "${program##*/}" != mise ]; then :; fi', true],
      ['enable -n break; if [ "${program##*/}" != mise ]; then break; fi', true],
      ['if [ "${program##*/}" != mise ]; then break; fi; program=leak', true],
    ] as const) {
      inTree(
        [
          {
            path: "scripts/e2e/basename-command.sh",
            text: [
              'leak() { env DATABASE_URL="$url" true; }',
              'mise() { env DISPATCH_TOKEN="$token" true; }',
              `run() { local program=$candidate; while true; do ${guard}; "$program" which; break; done; }`,
              "run",
            ].join("\n"),
          },
        ],
        (tree) => {
          const findings = startsWithSecretArguments(tree);
          expect(findings.some((entry) => entry.includes("DATABASE_URL"))).toBe(wantLeak);
          expect(findings.some((entry) => entry.includes("DISPATCH_TOKEN"))).toBe(true);
        }
      );
    }
  });

  test("an equality guard bounds a command within its branch until the name changes", () => {
    for (const [change, wantLeak] of [
      ["", false],
      ["program=leak; ", true],
    ] as const) {
      inTree(
        [
          {
            path: "scripts/e2e/basename-equality.sh",
            text: [
              'leak() { env DATABASE_URL="$url" true; }',
              'mise() { env DISPATCH_TOKEN="$token" true; }',
              `run() { local program=$candidate; if [ "\${program##*/}" = mise ]; then ${change}"$program" which; fi; }`,
              "run",
            ].join("\n"),
          },
        ],
        (tree) => {
          const findings = startsWithSecretArguments(tree);
          expect(findings.some((entry) => entry.includes("DATABASE_URL"))).toBe(wantLeak);
          expect(findings.some((entry) => entry.includes("DISPATCH_TOKEN"))).toBe(true);
        }
      );
    }
  });

  test("a fixed command-word suffix excludes only function names it cannot form", () => {
    for (const [name, want] of [
      ["/some/bin/tool", true],
      ["not_a_path", false],
    ] as const) {
      inTree(
        [
          {
            path: "scripts/e2e/fixed-suffix.sh",
            text: [`function ${name} { env DATABASE_URL="$url" true; }`, '"$prefix/bin/tool"'].join(
              "\n"
            ),
          },
        ],
        (tree) => {
          expect(
            startsWithSecretArguments(tree).some((entry) => entry.includes("DATABASE_URL"))
          ).toBe(want);
        }
      );
    }
  });

  test("a bare expansion assigned from a path does not wildcard", () => {
    for (const [assign, want] of [
      ["fixturebuckets_bin=${prebuilt:-$work/bin/fixturebuckets}", false],
      ["fixturebuckets_bin=$work/bin/fixturebuckets", false],
      ["fixturebuckets_bin=/usr/local/bin/fixturebuckets", false],
      ["fixturebuckets_bin=$unknown", true],
    ] as const) {
      inTree(
        [
          {
            path: "scripts/e2e/bare-expansion-command.sh",
            text: [
              'leak() { env DATABASE_URL="$url" true; }',
              assign,
              '"$fixturebuckets_bin" -url "$nats_url"',
            ].join("\n"),
          },
        ],
        (tree) => {
          expect(
            startsWithSecretArguments(tree).some((entry) => entry.includes("DATABASE_URL"))
          ).toBe(want);
        }
      );
    }
  });

  test("a bare expansion reassigned loses its proof", () => {
    inTree(
      [
        {
          path: "scripts/e2e/bare-expansion-reassign.sh",
          text: [
            'leak() { env DATABASE_URL="$url" true; }',
            "cmd=$work/bin/safe",
            "cmd=$unknown",
            '"$cmd"',
          ].join("\n"),
        },
      ],
      (tree) => {
        expect(
          startsWithSecretArguments(tree).some((entry) => entry.includes("DATABASE_URL"))
        ).toBe(true);
      }
    );
  });

  test("the reader finds a function-valued OMP command before resolution and not after it", () => {
    const source = readFileSync(
      join(repoRoot, "scripts", "e2e", "envoy-session-delivery.sh"),
      "utf8"
    );
    const begin = source.indexOf("\nomp_requested=") + 1;
    const last = source.indexOf("\nreadonly omp=", begin);
    const end = source.indexOf("\n", last + 1);
    if (begin <= 0 || last < 0 || end < 0) throw new Error("the OMP selection block is missing");
    const resolved = source.slice(begin, end);
    const old = [
      "omp=${SESSION_DELIVERY_OMP:-$(command -v omp || true)}",
      'if [ -z "$omp" ] && [ -x /opt/omp/bin/omp ]; then omp=/opt/omp/bin/omp; fi',
      '[[ -n "$omp" && -x "$omp" ]] || refuse missing',
    ].join("\n");
    for (const [selection, invocation, want] of [
      [old, '"$omp" --version', true],
      [resolved, 'command "$omp" --version', false],
    ] as const) {
      inTree(
        [
          {
            path: "scripts/e2e/omp-reachability.sh",
            text: [
              'codex_start_real() { env DATABASE_URL="$url" true; }',
              selection,
              invocation,
            ].join("\n"),
          },
        ],
        (tree) => {
          const findings = startsWithSecretArguments(tree);
          expect(findings.some((entry) => entry.includes("DATABASE_URL"))).toBe(want);
        }
      );
    }
  });

  test("a shadowed builtin cannot prove a command's path is absolute", () => {
    inTree(
      [
        {
          path: "scripts/e2e/shadowed-builtin.sh",
          text: [
            'leak() { env DATABASE_URL="$url" true; }',
            "builtin() { :; }",
            "readonly program=leak",
            'readonly program="/safe/program" || builtin exit 1',
            '"$program"',
          ].join("\n"),
        },
      ],
      (tree) => {
        expect(startsWithSecretArguments(tree)).toContain(
          "scripts/e2e/shadowed-builtin.sh:2: DATABASE_URL"
        );
      }
    );
  });

  test("an absolute command name can still name a shell function", () => {
    inTree(
      [
        {
          path: "scripts/e2e/absolute-function.sh",
          text: [
            'function /safe/program { env DATABASE_URL="$url" true; }',
            'readonly program="/safe/program" || builtin exit 1',
            '"$program"',
          ].join("\n"),
        },
      ],
      (tree) => {
        expect(startsWithSecretArguments(tree)).toContain(
          "scripts/e2e/absolute-function.sh:2: DATABASE_URL"
        );
      }
    );
  });

  test("a channel definition in an unsourced file does not hide a setting", () => {
    inTree(
      [
        { path: "scripts/e2e/lib/rig.sh", text: "start_with_settings() { :; }" },
        {
          path: "scripts/e2e/unsourced-channel.sh",
          text: 'start_with_settings dispatch DATABASE_URL="$url" -- true',
        },
      ],
      (tree) => {
        expect(startsWithSecretArguments(tree)).toEqual([
          "scripts/e2e/unsourced-channel.sh:2: DATABASE_URL",
        ]);
      }
    );
  });

  test("separate scripts do not share a settings array, but a real argument leak is still named", () => {
    inTree(
      [
        ...channelLibraries,
        {
          path: "scripts/e2e/channel-owner.sh",
          text: [
            'settings=(DATABASE_URL="$url")',
            'start_with_settings dispatch "${settings[@]}" -- true',
            'env "${settings[@]}" true',
          ].join("\n"),
        },
        {
          path: "scripts/e2e/unrelated-settings.sh",
          text: 'settings=/tmp/input.json\ncat "$settings"',
        },
      ],
      (tree) => {
        expect(startsWithSecretArguments(tree)).toEqual([
          "scripts/e2e/channel-owner.sh:4: DATABASE_URL (through ${settings[@]})",
        ]);
      }
    );
  });

  test("forwarded settings stay in the channel, while a splice after -- is named", () => {
    inTree(
      [
        ...channelLibraries,
        {
          path: "scripts/e2e/forwarded-settings.sh",
          text: [
            'launch() { local settings=(DATABASE_URL="$url" "$@");',
            '  start_with_settings dispatch "${settings[@]}" -- true;',
            '  start_with_settings dispatch PATH="$PATH" -- true "${settings[@]}"; }',
            "launch OTHER=value",
          ].join("\n"),
        },
      ],
      (tree) => {
        expect(startsWithSecretArguments(tree)).toEqual([
          "scripts/e2e/forwarded-settings.sh:4: DATABASE_URL (through ${settings[@]})",
        ]);
      }
    );
  });

  test("a known shifted suffix of settings is safe, but an unsafe call ends the proof", () => {
    for (const unsafe of [false, true]) {
      inTree(
        [
          ...channelLibraries,
          {
            path: "scripts/e2e/shifted-settings.sh",
            text: [
              'launch() { shift 3; local settings=(DATABASE_URL="$url" "$@");',
              '  start_with_settings dispatch "${settings[@]}" -- true; }',
              "launch name binary port EXTRA=value",
              ...(unsafe ? ['launch name binary port -- env "DISPATCH_TOKEN=$token" true'] : []),
            ].join("\n"),
          },
        ],
        (tree) => {
          const found = startsWithSecretArguments(tree);
          const atChannel = found.filter((entry) =>
            entry.startsWith("scripts/e2e/shifted-settings.sh:3:")
          );
          if (unsafe) {
            expect(atChannel).toContain(
              "scripts/e2e/shifted-settings.sh:3: DATABASE_URL (through ${settings[@]}) DISPATCH_TOKEN (through ${settings[@]})"
            );
          } else expect(atChannel).toEqual([]);
        }
      );
    }
  });

  test("a script's setting remains visible to a library it sources", () => {
    inTree(
      [
        {
          path: "scripts/e2e/sourcing-owner.sh",
          text: `${bindRoot}\nsettings=(DATABASE_URL="$url")\n. "$root/scripts/e2e/lib/read-settings.sh"`,
        },
        {
          path: "scripts/e2e/lib/read-settings.sh",
          text: 'env "${settings[@]}" true',
        },
        {
          path: "scripts/e2e/unrelated-settings.sh",
          text: "settings=/tmp/input.json",
        },
      ],
      (tree) => {
        expect(startsWithSecretArguments(tree)).toEqual([
          "scripts/e2e/lib/read-settings.sh:2: DATABASE_URL (through ${settings[@]})",
        ]);
      }
    );
  });

  test("a forwarded delimiter ends the settings channel", () => {
    inTree(
      [
        ...channelLibraries,
        {
          path: "scripts/e2e/forwarded-delimiter.sh",
          text: [
            'launch() { local settings=(PATH="$PATH" "$@");',
            '  start_with_settings dispatch "${settings[@]}" -- true; }',
            'launch -- env "DATABASE_URL=$url" true',
          ].join("\n"),
        },
      ],
      (tree) => {
        expect(startsWithSecretArguments(tree)).toContain(
          "scripts/e2e/forwarded-delimiter.sh:3: DATABASE_URL (through ${settings[@]})"
        );
      }
    );
  });

  test("an indirect name built from a function argument reads every known target", () => {
    inTree(
      [
        {
          path: "scripts/e2e/indirect-target.sh",
          text: [
            'run() { local name=${1}_pid; env "${!name}" true; }',
            'alpha_pid="DATABASE_URL=$url"',
            "run alpha",
          ].join("\n"),
        },
      ],
      (tree) => {
        expect(startsWithSecretArguments(tree)).toEqual([
          "scripts/e2e/indirect-target.sh:2: DATABASE_URL (through ${!name})",
        ]);
        expect(unreadableStarts(tree)).toEqual([]);
      }
    );
  });

  test("an indirect name built from an unknown argument remains unread", () => {
    inTree(
      [
        {
          path: "scripts/e2e/unknown-indirect-target.sh",
          text: [
            'run() { local name=${1}_pid; env "${!name}" true; }',
            'alpha_pid="DATABASE_URL=$url"',
            'run "$unknown"',
          ].join("\n"),
        },
      ],
      (tree) => {
        expect(unreadableStarts(tree)).toContain(
          'scripts/e2e/unknown-indirect-target.sh:2: "${!name}": an expansion whose variable this reader cannot name'
        );
      }
    );
  });

  test("an indirect target may be a caller's local, and a changed name remains unread", () => {
    inTree(
      [
        {
          path: "scripts/e2e/caller-local-target.sh",
          text: [
            'run() { local name=${1}_pid; env "${!name}" true; }',
            'outer() { local alpha_pid="DATABASE_URL=$url"; run alpha; }',
            "outer",
          ].join("\n"),
        },
      ],
      (tree) => {
        expect(startsWithSecretArguments(tree)).toContain(
          "scripts/e2e/caller-local-target.sh:2: DATABASE_URL (through ${!name})"
        );
      }
    );
    inTree(
      [
        {
          path: "scripts/e2e/changed-indirect-target.sh",
          text: [
            'run() { local name=${1}_pid; name=other; env "${!name}" true; }',
            "run alpha",
          ].join("\n"),
        },
      ],
      (tree) => {
        expect(unreadableStarts(tree)).toContain(
          'scripts/e2e/changed-indirect-target.sh:2: "${!name}": an expansion whose variable this reader cannot name'
        );
      }
    );
  });

  test("a nameref local is not mistaken for an ordinary indirect name", () => {
    inTree(
      [
        {
          path: "scripts/e2e/nameref-indirect.sh",
          text: [
            'run() { local -n name=${1}_pid; env "${!name}" true; }',
            'alpha_pid="DATABASE_URL=$url"',
            "run alpha",
          ].join("\n"),
        },
      ],
      (tree) => {
        expect(unreadableStarts(tree)).toContain(
          'scripts/e2e/nameref-indirect.sh:2: "${!name}": an expansion whose variable this reader cannot name'
        );
      }
    );
  });

  test("a joined pair array is an argument, not a --setting pair", () => {
    inTree(
      [
        ...channelLibraries,
        {
          path: "scripts/e2e/joined-pairs.sh",
          text: [
            'settings=(--setting DATABASE_URL="$url")',
            'start_held svc port FD "${settings[*]}" -- true',
            'start_held svc port FD "${settings[@]}" -- true',
          ].join("\n"),
        },
      ],
      (tree) => {
        expect(startsWithSecretArguments(tree)).toEqual([
          "scripts/e2e/joined-pairs.sh:3: DATABASE_URL (through ${settings[*]})",
        ]);
      }
    );
  });

  // A --setting an array holds is decided where the array is spliced, as one written on the line
  // is, at every splice of the start: among a wrapper's own options its value goes through the
  // environment, and after the wrapper's first standalone -- it is the service's own argument. An
  // array no scanned file writes carries nothing (the doc's limit), so its splice is clean.
  test("control: a --setting array spliced after a wrapper's -- is named, and one spliced among its options is not", () => {
    inTree(
      [
        ...channelLibraries,
        {
          path: "scripts/e2e/setting-array.sh",
          text: [
            'settings=(--setting DATABASE_URL="$url")',
            'start_held svc port LISTEN_FD -- true "${settings[@]}"',
            'start_held svc port LISTEN_FD "${settings[@]}" -- true',
            'start_held svc port LISTEN_FD "${settings[@]}" -- true "${settings[@]}"',
            'start_held svc port LISTEN_FD -- true "${unknown[@]}"',
          ].join("\n"),
        },
      ],
      (tree) => {
        expect(startsWithSecretArguments(tree)).toEqual([
          "scripts/e2e/setting-array.sh:3: DATABASE_URL (through ${settings[@]})",
          "scripts/e2e/setting-array.sh:5: DATABASE_URL (through ${settings[@]})",
        ]);
        expect(unreadableStarts(tree)).toEqual([]);
      }
    );
  });

  // lib/rig.sh's setting_flags fills the array setting_flags with a --setting for each word it is
  // given, so a call of it is read as that assignment, and a splice of setting_flags after a
  // wrapper's -- gives the service each setting of the array the call was given.
  test("control: a setting_flags array spliced after a wrapper's -- is named, and one spliced among its options is not", () => {
    inTree(
      [
        ...channelLibraries,
        {
          path: "scripts/e2e/setting-flags.sh",
          text: [
            'dispatch_settings=(PATH="$PATH" DATABASE_URL="$url")',
            'setting_flags "${dispatch_settings[@]}"',
            'start_held dispatch port DISPATCH_LISTEN_FD -- "$work/dispatch" "${setting_flags[@]}"',
            'start_held dispatch port DISPATCH_LISTEN_FD "${setting_flags[@]}" -- "$work/dispatch"',
          ].join("\n"),
        },
      ],
      (tree) => {
        expect(startsWithSecretArguments(tree)).toEqual([
          "scripts/e2e/setting-flags.sh:4: DATABASE_URL (through ${setting_flags[@]})",
        ]);
        expect(unreadableStarts(tree)).toEqual([]);
      }
    );
  });

  // An array copied from another is read through that one, and one filled from a command
  // substitution or a mapfile is read through the words of the commands that fill it, so each
  // that a secret-named setting fills is named. One filled from words with none, or from an array
  // no scanned file writes, carries nothing.
  test("control: an array copied from a written-out one is read through it, and one filled at run time is read through its fill", () => {
    inTree(
      [
        {
          path: "scripts/e2e/copied-arrays.sh",
          text: [
            'inner=(DATABASE_URL="$u")',
            'copied=("${inner[@]}")',
            'env -i "${copied[@]}" true',
            "made=($(cmd))",
            'env -i "${made[@]}" true',
            "read_in=()",
            'mapfile -t read_in <"$f"',
            'env -i "${read_in[@]}" true',
            'blind=("${unknown[@]}")',
            'env -i "${blind[@]}" true',
            "filled=($(printf '%s' \"DATABASE_URL=$u\"))",
            'env -i "${filled[@]}" true',
            "mapfile -t from_input < <(printf '%s\\n' \"DATABASE_URL=$u\")",
            'env -i "${from_input[@]}" true',
          ].join("\n"),
        },
      ],
      (tree) => {
        expect(startsWithSecretArguments(tree)).toEqual([
          "scripts/e2e/copied-arrays.sh:4: DATABASE_URL (through ${copied[@]})",
          "scripts/e2e/copied-arrays.sh:13: DATABASE_URL (through ${filled[@]})",
          "scripts/e2e/copied-arrays.sh:15: DATABASE_URL (through ${from_input[@]})",
        ]);
        expect(unreadableStarts(tree)).toEqual([]);
      }
    );
  });

  // An env's words are read wherever they stand. An array a file writes, a variable a file
  // assigns, and a setting given only where a variable is set are read through what is written
  // there; an array or a variable no scanned file writes carries nothing.
  test("control: an env that splices a written-out array is named, and one no file writes is clean", () => {
    inTree(
      [
        {
          path: "scripts/e2e/env-forms.sh",
          text: [
            'settings=(PATH="$PATH" DATABASE_URL="$url")',
            'env "${settings[@]}" true',
            'env -u HOME "${unknown[@]}" true',
            "env $words true",
            'env JJ_RANDOMNESS_SEED=100 ${limit:+"DISPATCH_TOKEN=$t"} true',
            'fill=("DATABASE_URL=$u")',
            'env -u HOME "${fill[@]}" true',
            'split="DISPATCH_TOKEN=$t"',
            "env $split true",
          ].join("\n"),
        },
      ],
      (tree) => {
        expect(startsWithSecretArguments(tree)).toEqual([
          "scripts/e2e/env-forms.sh:3: DATABASE_URL (through ${settings[@]})",
          "scripts/e2e/env-forms.sh:6: DISPATCH_TOKEN",
          "scripts/e2e/env-forms.sh:8: DATABASE_URL (through ${fill[@]})",
          "scripts/e2e/env-forms.sh:10: DISPATCH_TOKEN (through $split)",
        ]);
        expect(unreadableStarts(tree)).toEqual([]);
      }
    );
  });

  // An array holding a setting whose name is a variable has words known only at run time, so each
  // splice is refused by name, with the word that makes it unreadable.
  test("control: an array holding a setting whose name is a variable is refused at every splice", () => {
    inTree(
      [
        {
          path: "scripts/e2e/variable-array.sh",
          text: [
            'push_env=("PUBLIC_LEAK_CHECK=x" "$rules_var=$rule_file")',
            'env "${push_env[@]}" cmd',
            'env "${push_env[@]}" other',
          ].join("\n"),
        },
      ],
      (tree) => {
        expect(startsWithSecretArguments(tree)).toEqual([]);
        expect(unreadableStarts(tree)).toEqual([
          'scripts/e2e/variable-array.sh:3: "${push_env[@]}": an array whose words come at run time, from "$rules_var=$rule_file"',
          'scripts/e2e/variable-array.sh:4: "${push_env[@]}": an array whose words come at run time, from "$rules_var=$rule_file"',
        ]);
      }
    );
  });

  // An env reads on after a setting whose name is a variable, refusing each one by name and
  // retaining any secret-named setting it can read.
  test("control: an env setting whose name is a variable is refused by name, and env reads on", () => {
    inTree(
      [
        {
          path: "scripts/e2e/variable-env.sh",
          text: [
            'env -i "$name=$value" true',
            'env "${name}=$value" true',
            'env "$name=$value" "${other}=$value" ${set:+"DISPATCH_TOKEN=$token"} true',
          ].join("\n"),
        },
      ],
      (tree) => {
        expect(startsWithSecretArguments(tree)).toEqual([
          "scripts/e2e/variable-env.sh:4: DISPATCH_TOKEN",
        ]);
        expect(unreadableStarts(tree)).toEqual([
          'scripts/e2e/variable-env.sh:2: env "$name=$value": a setting whose name is a variable, known only at run time',
          'scripts/e2e/variable-env.sh:3: env "${name}=$value": a setting whose name is a variable, known only at run time',
          'scripts/e2e/variable-env.sh:4: env "$name=$value": a setting whose name is a variable, known only at run time',
          'scripts/e2e/variable-env.sh:4: env "${other}=$value": a setting whose name is a variable, known only at run time',
        ]);
      }
    );
  });

  // A --setting among a wrapper's own options gives its value through the environment, even
  // where its name is a variable.
  test("control: a wrapper's own --setting whose name is a variable is not refused", () => {
    inTree(
      [
        ...channelLibraries,
        {
          path: "scripts/e2e/variable-setting.sh",
          text: [
            'start_held svc port LISTEN_FD --setting "$n=$v" -- true',
            'start_kept svc keeper LISTEN_FD --setting "${n}=$v" -- true',
          ].join("\n"),
        },
      ],
      (tree) => {
        expect(startsWithSecretArguments(tree)).toEqual([]);
        expect(unreadableStarts(tree)).toEqual([]);
      }
    );
  });

  // A settings array spliced into a start gives the start every setting it holds as arguments,
  // though the start's own line names none of them.
  test("a start that splices a settings array holding a secret is named, and one of names alone is not", () => {
    inTree(
      [
        ...channelLibraries,
        {
          path: "scripts/e2e/spliced.sh",
          text: [
            'settings=(PATH="$PATH"',
            '  DATABASE_URL="$url")',
            'start_process svc env -i "${settings[@]}" true',
            'held=(--setting PATH="$PATH" --setting DISPATCH_TOKEN="$token")',
            'start_held svc port LISTEN_FD "${held[@]}" -- true',
          ].join("\n"),
        },
      ],
      (tree) => {
        expect(startsWithSecretArguments(tree)).toEqual([
          "scripts/e2e/spliced.sh:4: DATABASE_URL (through ${settings[@]})",
        ]);
      }
    );
  });
});

// Each planted tree checks findings, refused words and source-scan refusals independently.
// Settings in process arguments, writes that carry them, settings channels and named limits
// all use the same reader as the real-tree rows.
describe("start settings controls", () => {
  const secret = ["DISPATCH", "TOKEN"].join("_");
  const variableName = "a setting whose name is a variable, known only at run time";
  const unreadName = "a setting whose name this reader does not read exactly";
  const runtimeArray = "an array whose words come at run time, from";
  const computedWrite = "a write whose target name this reader cannot read, of a tainted value";
  const unnamed = "an expansion whose variable this reader cannot name";
  const evalRefused = "eval runs text this reader does not read";
  const scanEval = "eval runs text this scan does not parse, which may source a library";
  const cases: {
    title: string;
    lines: string[];
    names: string[];
    refused: string[];
    scanRefused?: string[];
    withChannels?: boolean;
  }[] = [
    ...(
      [
        ['start_process dispatch env -i PATH="$PATH" DATABASE_URL="$url" true', "DATABASE_URL"],
        [
          'start_held dispatch port DISPATCH_LISTEN_FD -- env -i DISPATCH_AGENT_TOKEN="$t" true',
          "DISPATCH_AGENT_TOKEN",
        ],
        [
          'start_kept dispatch keeper DISPATCH_LISTEN_FD -- env -i DISPATCH_SIGNING_KEY="$k" true',
          "DISPATCH_SIGNING_KEY",
        ],
        [
          'python3 "$held_port" exec --fd-env LISTEN_FD -- "$settings" ANTHROPIC_API_KEY="$k" true',
          "ANTHROPIC_API_KEY",
        ],
        ['env -i PATH="$PATH" DISPATCH_TOKEN="$(cat "$f")" true', "DISPATCH_TOKEN"],
        [
          'docker run -d --name "$pg" -e POSTGRES_USER=legion -e POSTGRES_PASSWORD="$(cat "$work/pw")" "$image"',
          "POSTGRES_PASSWORD",
        ],
        ['docker run -d --env DATABASE_URL="$url" "$image"', "DATABASE_URL"],
        ['docker create --env=DISPATCH_TOKEN="$token" "$image"', "DISPATCH_TOKEN"],
        [
          'start_held dispatch port DISPATCH_LISTEN_FD -- true --setting DATABASE_URL="$url"',
          "DATABASE_URL",
        ],
        [
          'python3 "$held_port" exec --fd-env LISTEN_FD --pass DISPATCH_TOKEN="$t" -- true',
          "DISPATCH_TOKEN",
        ],
        [
          'env DISPATCH_TEST_DATABASE_URL="$dsn" TMPDIR="$work/tmp" go test ./cmd/dispatch',
          "DISPATCH_TEST_DATABASE_URL",
        ],
        ['env -u X DATABASE_URL="$u" cmd', "DATABASE_URL"],
        ['env -C "$d" DISPATCH_TOKEN="$t" true', "DISPATCH_TOKEN"],
        ['env - DATABASE_URL="$u" true', "DATABASE_URL"],
        ['env -i PATH="$PATH" DISPATCH_TOKEN="Bearer $t" true', "DISPATCH_TOKEN"],
        ["env DISPATCH_TOKEN=a\\ $t true", "DISPATCH_TOKEN"],
        ["start_process svc env -i DATABASE_URL=x\\ $u true", "DATABASE_URL"],
        ['env "DISPATCH_TOKEN=a $t" true', "DISPATCH_TOKEN"],
      ] as const
    ).map(([line, name]) => ({
      title: `an argument holds ${line}`,
      lines: [line],
      names: [`2: ${name}`],
      refused: [],
      // A start_held or start_kept row plants the channels' definitions, so its setting is found
      // where a real channel leaves it to the arguments.
      withChannels: line.startsWith("start_held ") || line.startsWith("start_kept "),
    })),
    ...[
      'start_held dispatch port DISPATCH_LISTEN_FD --setting DATABASE_URL="$url" -- true',
      'python3 "$held_port" exec --fd-env LISTEN_FD --pass DATABASE_URL -- true',
      'env LC_ALL=C sort "$file"',
      "env JJ_RANDOMNESS_SEED=100 jj op log",
      'env -i PATH="$PATH" ENVOY_TOKEN_FILE="$work/envoy-token" true',
      '# start_process dispatch env -i DATABASE_URL="$url" true',
      'POSTGRES_PASSWORD="$(cat "$work/pw")" docker run -d -e POSTGRES_PASSWORD "$image"',
      'docker run -d -e POSTGRES_PASSWORD=legion "$image"',
    ].map((line) => ({
      title: `a clean argument form: ${line}`,
      lines: [line],
      names: [],
      refused: [],
      withChannels: line.startsWith("start_held "),
    })),
    {
      title: "a container's nonliteral shell program is refused rather than read as clean",
      lines: ['docker run --rm "$image" sh -c "echo $HOME"'],
      names: [],
      refused: [
        '2: sh "echo $HOME": a command string that is not literal text, which this reader does not read',
      ],
    },
    {
      title: "a secret-named setting in any command's arguments is named",
      lines: [
        `docker exec -e ${secret}="$t" box true`,
        `docker exec -e${secret}="$t" box true`,
        `docker container exec -e ${secret}="$t" box true`,
        `docker compose run -e ${secret}="$t" svc true`,
        `python3 "$held_port" exec --env=${secret}="$t" -- true`,
        `env $'${secret}='"$t" true`,
        `env {${secret},OTHER}="$t" true`,
        `env \${x:-${secret}="$t"} true`,
        `trap 'env ${secret}="$t" true' EXIT`,
        `mapfile -C 'env ${secret}="$t" true' -c 1 lines <"$f"`,
        `start=(start_held svc port FD -- env ${secret}="$t" true)`,
        '"${start[@]}"',
        `env printf '%s' "${secret}=$t"`,
        `command printf '%s' "${secret}=$t"`,
      ],
      names: [2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 14, 15]
        .map((line) => `${line}: ${secret}`)
        .concat([`13: ${secret} (through \${start[@]})`]),
      refused: [],
    },
    {
      title: "a glued setting option is read as its setting",
      withChannels: true,
      lines: [
        `docker run -e${secret}="$t" image`,
        `start_held svc port FD --env=${secret}="$t" -- true`,
        `docker run -de ${secret}="$t" image`,
      ],
      names: [2, 3, 4].map((line) => `${line}: ${secret}`),
      refused: [],
    },
    // Docker's options and a wrapper's are read from the whole word.
    {
      title: "an option read from the whole word: docker -e with a quoted setting",
      lines: [`payload="${secret}=$token"`, `docker run -e"${secret}=$token" image`],
      names: [`3: ${secret}`],
      refused: [],
    },
    {
      title: "an option read from the whole word: docker -de with a quoted name",
      lines: [`payload="${secret}=$token"`, `docker run -de'${secret}'="$token" image`],
      names: [`3: ${secret}`],
      refused: [],
    },
    {
      title: "an option read from the whole word: docker -e glued to a variable",
      lines: [`payload="${secret}=$token"`, 'docker run -e"$payload" image'],
      names: [`3: ${secret} (through $payload)`],
      refused: [],
    },
    {
      // `""-S` is env's -S: the string it splits is still read, and the split is refused.
      title: "an option read from the whole word: env -S after an empty quote",
      lines: [`payload="${secret}=$token true"`, 'env ""-S "$payload"'],
      names: [`3: ${secret} (through $payload)`],
      refused: ["3: env -S: env splits its text into words, which this reader does not read"],
    },
    {
      title: "an option read from the whole word: start_held --env with a quoted letter",
      withChannels: true,
      lines: [`payload="${secret}=$token"`, 'start_held svc port FD --e"nv=$payload" -- true'],
      names: [`3: ${secret} (through $payload)`],
      refused: [],
    },
    {
      title: "an option read from the whole word: docker -e and --env with clean settings",
      lines: ["docker run -e 'PATH' --env 'LC_ALL=C' image"],
      names: [],
      refused: [],
    },
    // Docker's global options are no grammar the reader needs: every word of the command is read.
    ...["--unread-prefix argument", "--host endpoint", "-H endpoint", "--context context"].map(
      (prefix) => ({
        title: `a setting after the Docker global option ${prefix} is named`,
        lines: [
          `docker ${prefix} run -e ${secret}="$token" image`,
          `docker ${prefix} create -e LC_ALL=C image`,
        ],
        names: [`2: ${secret}`],
        refused: [],
      })
    ),
    {
      title: "a write carries a secret-named setting to every splice of what it writes",
      lines: [
        `x="${secret}=$t"`,
        'some_tool "$x"',
        `printf -v y '%s' "${secret}=$t"`,
        'some_tool "$y"',
        `read -r z <<<"${secret}=$t"`,
        'some_tool "$z"',
        "a=()",
        `a+=("${secret}=$t")`,
        'some_tool "${a[@]}"',
        'f() { some_tool "$1"; }',
        `f "${secret}=$t"`,
        // Loop and nameref writes, trap and mapfile text, defaults and quoted target names.
        `for settings in "${secret}=$t"; do env "\${settings[@]}" true; done`,
        `other=("${secret}=$t")`,
        'g() { local -n named=other; env "${named[@]}" true; }; g',
        `trap 'trapped=("${secret}=$t")' ERR`,
        'some_tool "${trapped[@]}"',
        `mapfile -t -c 1 -C 'called=("${secret}=$t") #' lines <"$f"`,
        'some_tool "${called[@]}"',
        `def="${secret}=$t"`,
        'some_tool "${def:-LC_ALL=C}"',
        `read -ra $'dec\\x6fded' <<<"${secret}=$t"`,
        'some_tool "${decoded[@]}"',
      ],
      names: [
        `3: ${secret} (through $x)`,
        `5: ${secret} (through $y)`,
        `7: ${secret} (through $z)`,
        `10: ${secret} (through \${a[@]})`,
        `11: ${secret} (through $1)`,
        `12: ${secret}`,
        `13: ${secret} (through \${settings[@]})`,
        `15: ${secret} (through \${named[@]})`,
        `17: ${secret} (through \${trapped[@]})`,
        `19: ${secret} (through \${called[@]})`,
        `21: ${secret} (through \${def:-LC_ALL=C})`,
        `23: ${secret} (through \${decoded[@]})`,
      ],
      refused: [],
    },
    {
      title: "a form the reader cannot read is refused by name",
      lines: ["n=x", 'some_tool "${!n}"', `eval "some_tool ${secret}=\\$t"`],
      names: [],
      refused: [`3: "\${!n}": ${unnamed}`, `4: eval "some_tool ${secret}=\\$t": ${evalRefused}`],
      scanRefused: [`4: eval "some_tool ${secret}=\\$t": ${scanEval}`],
    },
    {
      title: "a write whose target name is computed, of a secret, is refused by name",
      lines: [
        "a=sett",
        "b=ings",
        "target=$a$b",
        `printf -v "$target[0]" '%s' "${secret}=$token"`,
        `read -ra "$target" <<<"${secret}=$token"`,
        `mapfile -t "$target" < <(printf '%s\\n' "${secret}=$token")`,
        `declare -n ref=$target; ref+=("${secret}=$token")`,
        'env "${settings[@]}" true',
      ],
      names: [],
      refused: [
        `5: printf -v "$target[0]": ${computedWrite}`,
        `6: read "$target": ${computedWrite}`,
        `7: mapfile -t "$target": ${computedWrite}`,
        "8: ref: a write through a nameref whose target this reader cannot name, of a tainted value",
      ],
    },
    {
      // Bash parses quoted declaration text as an assignment; command -p still runs printf.
      // A computed declaration option may be -n, and -v glued to an expansion names a target.
      title:
        "a quoted declaration, command -p, a glued printf -v and a computed declare option are read",
      lines: [
        "settings=()",
        `declare 'settings+=(DATABASE_URL=$t)'`,
        'env "${settings[@]}" true',
        "a=sett",
        "b=ings",
        "target=$a$b",
        `command -p printf -v "$target[0]" '%s' "DATABASE_URL=$t"`,
        `printf -v"$target" '%s' "${secret}=$t"`,
        "opt=-n",
        'declare "$opt" ref=other',
        'ref+=("DATABASE_URL=$t")',
      ],
      names: ["4: DATABASE_URL (through ${settings[@]})"],
      refused: [
        `8: printf -v "$target[0]": ${computedWrite}`,
        `9: printf -v"$target": ${computedWrite}`,
        "12: ref: a write through a nameref whose target this reader cannot name, of a tainted value",
      ],
    },
    {
      title:
        "a channel's splice of an array that may hold -- ends its settings, and a literal one does not",
      withChannels: true,
      lines: [
        "extra=()",
        'read -ra extra <<<"--"',
        `exec_with_env "\${extra[@]}" ${secret}="$t" -- true`,
        `exec_with_env "$maybe" ${secret}="$t" -- true`,
        `start_held svc port FD "$maybe" --setting ${secret}="$t" -- true`,
        `s=(PATH="$PATH" ${secret}="$t")`,
        'exec_with_env "${s[@]}" -- true',
        `h=(--setting ${secret}="$t")`,
        'start_held svc port FD "${h[@]}" -- true',
      ],
      names: [`4: ${secret}`, `5: ${secret}`, `6: ${secret}`],
      refused: [],
    },
    {
      // A quoted splice may be no word or many, so no word after it has a known place: at a
      // --setting value or an option the channel ends, at a leading operand there is none, and
      // the setting after it is read as an argument.
      title: "a channel word that a quoted splice may make no word or many ends the channel",
      withChannels: true,
      lines: [
        `start_held svc port FD --setting "$@" --setting ${secret}="$t" -- true`,
        `start_held svc port FD --setting "\${a[@]}" --setting ${secret}="$t" -- true`,
        `start_held svc port FD --setting "\${!a[@]}" --setting ${secret}="$t" -- true`,
        `start_held svc port FD --setting "\${!p@}" --setting ${secret}="$t" -- true`,
        `start_held svc port FD --setting "\${!n}" --setting ${secret}="$t" -- true`,
        `start_held svc port FD --setting "X=$@" --setting ${secret}="$t" -- true`,
        `start_held svc port FD --setting "X=\${a[@]}" --setting ${secret}="$t" -- true`,
        `start_held svc port FD --env "PORT=\${a[@]}" --setting ${secret}="$t" -- true`,
        `start_held "$@" port FD --setting ${secret}="$t" -- true`,
        `start_kept svc "\${a[@]}" FD --setting ${secret}="$t" -- true`,
        `isolated_exec "\${a[@]}" ${secret}="$t" -- true`,
        `start_with_settings svc "X=\${a[@]}" ${secret}="$t" -- true`,
        `exec_with_env "X=$@" ${secret}="$t" -- true`,
      ],
      names: [2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14].map((line) => `${line}: ${secret}`),
      refused: [`6: "\${!n}": ${unnamed}`],
    },
    {
      // A scalar, a count, a `*` join and the last argument are one word in quotes, so the
      // channel reads on past them.
      title: "a channel word that bash gives as one word in quotes stays in the channel",
      withChannels: true,
      lines: [
        `start_held svc port FD --setting "$x" --setting ${secret}="$t" -- true`,
        `start_held svc port FD --setting "$*" --setting ${secret}="$t" -- true`,
        `start_held svc port FD --setting "\${a[*]}" --setting ${secret}="$t" -- true`,
        `start_held svc port FD --setting "\${#a[@]}" --setting ${secret}="$t" -- true`,
        `start_held svc port FD --setting "\${!a[*]}" --setting ${secret}="$t" -- true`,
        `start_held svc port FD --setting "\${!p*}" --setting ${secret}="$t" -- true`,
        `start_held svc port FD --setting "\${!#}" --setting ${secret}="$t" -- true`,
        `start_held "$x" port FD --setting ${secret}="$t" -- true`,
        `exec_with_env "X=\${a[*]}" ${secret}="$t" -- true`,
      ],
      names: [],
      refused: [],
    },
    {
      title: "names in quoted pieces are read as the shell joins them",
      lines: [
        'env "DATABASE_URL"="$u" true',
        "env 'DISPATCH_TOKEN'=\"$t\" cmd",
        'env DATABASE_"URL"="$u" true',
      ],
      names: ["2: DATABASE_URL", "3: DISPATCH_TOKEN", "4: DATABASE_URL"],
      refused: [],
    },
    {
      title: "expansion-built names are refused and later settings are still read",
      lines: [
        'env -i "${prefix}_TOKEN=$t" true',
        'env "DISPATCH_${kind}=$t" true',
        'env "${name:-DISPATCH_TOKEN}=$t" true',
        'env "$(printf TOKEN)=$t" true',
        'arr=("${prefix}_TOKEN=$t")',
        'env -i "${arr[@]}" true',
        'env "${p}_X=1" ${set:+"DISPATCH_TOKEN=$t"} true',
        'env ${set:+"DISPATCH_TOKEN=$t"} "${p}_X=1" true',
      ],
      names: ["4: DISPATCH_TOKEN", "8: DISPATCH_TOKEN", "9: DISPATCH_TOKEN"],
      refused: [
        '2: env "${prefix}_TOKEN=$t": ' + variableName,
        '3: env "DISPATCH_${kind}=$t": ' + variableName,
        '4: env "${name:-DISPATCH_TOKEN}=$t": ' + variableName,
        '5: env "$(printf TOKEN)=$t": ' + unreadName,
        '7: "${arr[@]}": ' + runtimeArray + ' "${prefix}_TOKEN=$t"',
        '8: env "${p}_X=1": ' + variableName,
        '9: env "${p}_X=1": ' + variableName,
      ],
    },
    {
      // The glued -S's letter is read into the name: the word holds the setting either way.
      title: "env string-splitting options are refused while their visible settings are named",
      lines: [
        'x="DISPATCH_TOKEN=$t cmd"',
        'env -S "$x"',
        'env -S"DISPATCH_TOKEN=$t cmd"',
        'env --split-string="DISPATCH_TOKEN=$t cmd"',
      ],
      names: ["3: DISPATCH_TOKEN (through $x)", "4: SDISPATCH_TOKEN", "5: DISPATCH_TOKEN"],
      refused: [3, 4, 5].map(
        (line) => `${line}: env -S: env splits its text into words, which this reader does not read`
      ),
    },
    {
      title: "clustered builtin options and nested element indices are read as their fills",
      lines: [
        "a=()",
        'read -aa <<<"DATABASE_URL=$u"',
        'env -i "${a[@]}" true',
        "r=()",
        'read -ar a <<<"DATABASE_URL=$u"',
        'env -i "${r[@]}" true',
        "m=()",
        "mapfile -td '' m < <(printf '%s\\0' \"DATABASE_URL=$u\")",
        'env -i "${m[@]}" true',
        "e=()",
        'e[${#e[@]}]="DATABASE_URL=$u"',
        'env -i "${e[@]}" true',
      ],
      names: [
        "4: DATABASE_URL (through ${a[@]})",
        "7: DATABASE_URL (through ${r[@]})",
        "10: DATABASE_URL (through ${m[@]})",
        "13: DATABASE_URL (through ${e[@]})",
      ],
      refused: [],
    },
    {
      title: "unparsed builtin options refuse the fill instead of guessing its target",
      lines: [
        "a=()",
        "flags=-aa",
        'read "$flags" <<<"DATABASE_URL=$u"',
        'env -i "${a[@]}" true',
        "flags=-td",
        "mapfile \"$flags\" '' a < <(printf '%s\\0' \"DATABASE_URL=$u\")",
        'env -i "${a[@]}" true',
      ],
      names: [],
      refused: [`4: read "$flags": ${computedWrite}`, `7: mapfile "$flags" '' a: ${computedWrite}`],
    },
    {
      title: "splice operators are read through the array they splice, directly and through a copy",
      lines: [
        'a=(DATABASE_URL="$u")',
        'env -i "${a[@]:0}" true',
        'env -i "${a[@]:-}" true',
        'env -i "${a[@]@Q}" true',
        'x=("${a[@]:1}")',
        'env -i "${x[@]}" true',
      ],
      names: [
        "3: DATABASE_URL (through ${a[@]:0})",
        "4: DATABASE_URL (through ${a[@]:-})",
        "5: DATABASE_URL (through ${a[@]@Q})",
        "7: DATABASE_URL (through ${x[@]})",
      ],
      refused: [],
    },
    {
      title: "word sources are read through their writes in env and in arrays",
      lines: [
        'x="DISPATCH_TOKEN=$t"',
        'a=("$x")',
        'env -i "${a[@]}" true',
        'set -- "DISPATCH_TOKEN=$t"',
        'env -i "$@" true',
        'b=("$@")',
        'env -i "${b[@]}" true',
      ],
      names: [
        "4: DISPATCH_TOKEN (through ${a[@]})",
        "5: DISPATCH_TOKEN",
        "6: DISPATCH_TOKEN (through $@)",
        "8: DISPATCH_TOKEN (through ${b[@]})",
      ],
      refused: [],
    },
    {
      title: "a shell program: bash c dashdash",
      lines: ['bash -c -- \'env DATABASE_URL="$1" true\' _ "$t"'],
      names: ["2: DATABASE_URL"],
      refused: [],
    },
    {
      title: "a shell program: bash c variable",
      lines: ["cmd='env DATABASE_URL=\"$t\" true'", 'bash -c "$cmd"'],
      names: [],
      refused: [
        '3: bash "$cmd": a command string that is not literal text, which this reader does not read',
      ],
    },
    {
      title: "a shell program: bash heredoc",
      lines: ["bash <<EOF", "env DATABASE_URL=$t true", "EOF"],
      names: [],
      refused: [
        "2: bash: a shell that reads its program from standard input, which this reader does not read",
      ],
    },
    {
      title: "a shell program: bash s heredoc",
      lines: ["bash -s <<'EOF' \"$t\"", 'env DATABASE_URL="$1" true', "EOF"],
      names: [],
      refused: [
        "2: bash: a shell that reads its program from standard input, which this reader does not read",
      ],
    },
    {
      title: "a shell program: bash s herestring",
      lines: ['bash -s <<<"env DATABASE_URL=$t true"'],
      names: [],
      refused: [
        "2: bash: a shell that reads its program from standard input, which this reader does not read",
      ],
    },
    {
      title: "a shell program: command bash c",
      lines: ["command bash -c 'env DATABASE_URL=\"$t\" true'"],
      names: ["2: DATABASE_URL"],
      refused: [],
    },
    {
      title: "a shell program: command trap",
      lines: ["command trap 'env DATABASE_URL=\"$t\" true' EXIT"],
      names: ["2: DATABASE_URL"],
      refused: [],
    },
    {
      title: "a shell program: env bash c",
      lines: ["env bash -c 'env DATABASE_URL=\"$t\" true'"],
      names: ["2: DATABASE_URL"],
      refused: [],
    },
    {
      title: "a shell program: exec a bash c",
      lines: ["exec -a p bash -c 'env DATABASE_URL=\"$t\" true'"],
      names: ["2: DATABASE_URL"],
      refused: [],
    },
    {
      title: "a shell program: exec bash c",
      lines: ["exec bash -c 'env DATABASE_URL=\"$t\" true'"],
      names: ["2: DATABASE_URL"],
      refused: [],
    },
    {
      title: "a shell program: mapfile callback variable",
      lines: ["cb='env DATABASE_URL=\"$t\" true #'", 'mapfile -t -C "$cb" -c 1 a <<<x'],
      names: [],
      refused: [
        '3: mapfile "$cb": a command string that is not literal text, which this reader does not read',
      ],
    },
    {
      title: "a shell program: nice bash c",
      lines: ["nice -n 1 bash -c 'env DATABASE_URL=\"$t\" true'"],
      names: ["2: DATABASE_URL"],
      refused: [],
    },
    {
      title: "a shell program: nohup bash c",
      lines: ["nohup bash -c 'env DATABASE_URL=\"$t\" true' >/dev/null 2>&1"],
      names: ["2: DATABASE_URL"],
      refused: [],
    },
    {
      title: "a shell program: pipe sh",
      lines: ['echo "env DATABASE_URL=$t true" | sh'],
      names: [],
      refused: [
        "2: sh: a shell that reads its program from standard input, which this reader does not read",
      ],
    },
    {
      title: "a shell program: setsid bash c",
      lines: ["setsid -w bash -c 'env DATABASE_URL=\"$t\" true'"],
      names: ["2: DATABASE_URL"],
      refused: [],
    },
    {
      title: "a shell program: sh c substitution",
      lines: ['sh -c "$(printf \'env DATABASE_URL=%s true\' "$t")"'],
      names: [],
      refused: [
        '2: sh "$(printf \'env DATABASE_URL=%s true\' "$t")": a command string that is not literal text, which this reader does not read',
      ],
    },
    {
      title: "a shell program: shell array",
      lines: ["run=(bash -c 'env DATABASE_URL=\"$1\" true' _)", '"${run[@]}" "$t"'],
      names: [],
      refused: [
        '3: ""${run[@]}"": a command word whose value may name a shell, eval, trap, mapfile or xargs, whose text this reader does not read',
      ],
    },
    {
      title: "a shell program: shell variable",
      lines: ["shell=bash", '"$shell" -c \'env DATABASE_URL="$t" true\''],
      names: ["3: DATABASE_URL"],
      refused: [
        '3: ""$shell"": a command word whose value may name a shell, eval, trap, mapfile or xargs, whose text this reader does not read',
      ],
    },
    {
      title: "a shell program: a known shell behind unread runner options",
      lines: [
        "option=--",
        "shell=bash",
        "export t=sentinel",
        'env "$option" "$shell" -c \'env DATABASE_URL="$t" true\'',
      ],
      names: ["5: DATABASE_URL"],
      refused: [
        '5: ""$shell"": a command word whose value may name a shell, eval, trap, mapfile or xargs, whose text this reader does not read',
      ],
    },
    {
      // A runner word the reader cannot place may leave any later word the command, so a shell
      // there that may read its program from standard input is refused, and one with an operand
      // is not.
      title: "a shell program: a stdin shell behind a runner word the reader cannot place",
      lines: [
        'env "X=${a[@]}" bash <<<"env DATABASE_URL=$t true"',
        'env "$opt" bash <<<"env DATABASE_URL=$t true"',
        'env X=$y sh -s <<<"env DATABASE_URL=$t true"',
        'timeout "$limit" bash <<<"env DATABASE_URL=$t true"',
        'env "X=${a[@]}" bash "$script"',
      ],
      names: [],
      refused: [
        "2: bash: a shell that reads its program from standard input, which this reader does not read",
        "3: bash: a shell that reads its program from standard input, which this reader does not read",
        "4: sh: a shell that reads its program from standard input, which this reader does not read",
        "5: bash: a shell that reads its program from standard input, which this reader does not read",
      ],
    },
    {
      title: "a shell program: a shell name passed through another function's arguments",
      lines: ['run() { "$@"; }', "shell=bash", 'run "$shell" -c \'env DATABASE_URL="$t" true\''],
      names: [],
      refused: [
        '2: ""$@"": a command word whose value may name a shell, eval, trap, mapfile or xargs, whose text this reader does not read',
      ],
    },
    {
      title: "a shell program: a function reorders the arguments after a literal shell and -c",
      lines: [
        'run() { "$1" "$2" "$4"; }',
        "export t=sentinel",
        "run bash -c true 'env DATABASE_URL=\"$t\" true'",
      ],
      names: [],
      refused: [
        '2: ""$1"": a command word whose value may name a shell, eval, trap, mapfile or xargs, whose text this reader does not read',
      ],
    },
    {
      title: "a shell program: timeout sh c",
      lines: ["timeout 5 sh -c 'env DATABASE_URL=\"$t\" true'"],
      names: ["2: DATABASE_URL"],
      refused: [],
    },
    {
      title: "a shell program: trap variable",
      lines: ["handler='env DATABASE_URL=\"$t\" true'", 'trap "$handler" EXIT'],
      names: [],
      refused: [
        '3: trap "$handler": a command string that is not literal text, which this reader does not read',
      ],
    },
    {
      title: "a shell program: unparsed text",
      lines: ["bash -c $'env DISPATCH_TOKEN=\"$T\" true\\n(('"],
      names: [],
      refused: [
        "2: bash $'env DISPATCH_TOKEN=\"$T\" true\\n((': a command string that does not parse as shell, which this reader does not read",
      ],
    },
    {
      title: "a command's input: bash rematch",
      lines: ['[[ "DATABASE_URL=$t" =~ (.*) ]]', 'env "${BASH_REMATCH[1]}" true'],
      names: [],
      refused: ['3: "${BASH_REMATCH[1]}": an expansion whose variable this reader cannot name'],
    },
    {
      title: "a command's input: block herestring",
      lines: ['{ read -r x; env "$x" true; } <<<"DATABASE_URL=$t"'],
      names: ["2: DATABASE_URL (through $x)"],
      refused: [],
    },
    {
      title: "a command's input: function stdin",
      lines: ['f() { read -r x; env "$x" true; }', "printf '%s\\n' \"DATABASE_URL=$t\" | f"],
      names: ["2: DATABASE_URL (through $x)"],
      refused: [],
    },
    {
      title: "a command's input: herestring xargs",
      lines: ['xargs env true <<<"DATABASE_URL=$t"'],
      names: [],
      refused: ["2: xargs: xargs makes its input into arguments, which this reader does not read"],
    },
    {
      title: "a command's input: last argument",
      lines: ['echo "DATABASE_URL=$t" >/dev/null', 'env "$_" true'],
      names: [],
      refused: ['3: "$_": an expansion whose variable this reader cannot name'],
    },
    {
      title: "a command's input: pipe block mapfile",
      lines: ['printf \'%s\\n\' "DATABASE_URL=$t" | { mapfile -t a; env "${a[@]}" true; }'],
      names: ["2: DATABASE_URL (through ${a[@]})"],
      refused: [],
    },
    {
      title: "a command's input: pipe while read",
      lines: ['printf \'%s\\n\' "DATABASE_URL=$t" | while read -r s; do env "$s" true; done'],
      names: ["2: DATABASE_URL (through $s)"],
      refused: [],
    },
    {
      title: "a command's input: pipe xargs 0",
      lines: ["printf 'DATABASE_URL=%s\\0' \"$t\" | xargs -0 env true"],
      names: [],
      refused: ["2: xargs: xargs makes its input into arguments, which this reader does not read"],
    },
    {
      title: "a command's input: pipe xargs",
      lines: ['echo "DATABASE_URL=$t" | xargs env true'],
      names: [],
      refused: ["2: xargs: xargs makes its input into arguments, which this reader does not read"],
    },
    {
      title: "a command's input: while read procsubst",
      lines: ['while read -r x; do env "$x" true; done < <(printf \'%s\\n\' "DATABASE_URL=$t")'],
      names: ["2: DATABASE_URL (through $x)"],
      refused: [],
    },
    {
      title: "a settings channel: exec with env brace",
      withChannels: true,
      lines: ["stub=env", 'exec_with_env {--,"$stub"} DATABASE_URL="$t" -- true'],
      names: ["3: DATABASE_URL"],
      refused: [],
    },
    {
      title: "a settings channel: exec with env split dashes",
      withChannels: true,
      lines: ['extra="x -- env DATABASE_URL=$t"', 'exec_with_env PATH="$PATH" X=$extra -- true'],
      names: ["3: DATABASE_URL (through $extra)"],
      refused: [],
    },
    {
      title: "a settings channel: isolated defined here",
      lines: ['isolated() { env "$@"; }', 'isolated DATABASE_URL="$t" -- true'],
      names: ["2: DATABASE_URL (through $@)", "3: DATABASE_URL"],
      refused: [],
    },
    {
      title: "a settings channel: start held split dashes",
      withChannels: true,
      lines: [
        'extra="x -- env DATABASE_URL=$t"',
        "start_held svc port FD --setting X=$extra -- true",
      ],
      names: ["3: DATABASE_URL (through $extra)"],
      refused: [],
    },
    {
      title: "a settings channel: start with settings defined here",
      lines: [
        'start_with_settings() { shift; env "$@"; }',
        'start_with_settings svc DATABASE_URL="$t" -- true',
      ],
      names: ["2: DATABASE_URL (through $@)", "3: DATABASE_URL"],
      refused: [],
    },
    {
      title: "a settings channel: start with settings split dashes",
      withChannels: true,
      lines: [
        'extra="x -- env DATABASE_URL=$t"',
        'start_with_settings service PATH="$PATH" X=$extra -- true',
      ],
      names: ["3: DATABASE_URL (through $extra)"],
      refused: [],
    },
    {
      title: "a setting whose name or equals is joined: append joined",
      lines: ["x=DATABASE_URL=", "x+=$t", 'env "$x" true'],
      names: ["4: DATABASE_URL (through $x)"],
      refused: [],
    },
    {
      title: "a setting whose name or equals is joined: arguments joined",
      lines: ['f() { env "$1$2" true; }', 'f DATABASE_URL= "$t"'],
      names: ["2: DATABASE_URL (through $1)"],
      refused: [],
    },
    {
      title: "a setting whose name or equals is joined: name and equals in two arguments",
      lines: ['f() { env "$1$2" true; }', 'f DATABASE_URL "=$t"'],
      names: [],
      refused: [
        '2: env "$1$2": a secret-named name (DATABASE_URL) that an expansion follows, which may supply its `=`',
      ],
    },
    {
      title: "a setting whose name or equals is joined: element joined",
      lines: ["pre=(DATABASE_URL=)", 'env "${pre[0]}$t" true'],
      names: ["3: DATABASE_URL (through ${pre[0]})"],
      refused: [],
    },
    {
      title: "a setting whose name or equals is joined: equals variable",
      lines: ['eq="="', 'env "DATABASE_URL${eq}$t" true'],
      names: [],
      refused: [
        '3: env "DATABASE_URL${eq}$t": a secret-named name (DATABASE_URL) that an expansion follows, which may supply its `=`',
      ],
    },
    {
      title: "a setting whose name or equals is joined: ifs join",
      lines: ["IFS='='", 'a=(DATABASE_URL "$t")', 'env "${a[*]}" true'],
      names: [],
      refused: [
        '4: "${a[*]}": a join by IFS\'s first character after a secret-named name (DATABASE_URL), which may supply its `=`',
      ],
    },
    {
      title: "a setting whose name or equals is joined: option joined",
      lines: ["opt=--env=DATABASE_URL=", 'env true "$opt$t"'],
      names: ["3: DATABASE_URL (through $opt)"],
      refused: [],
    },
    {
      title: "a setting whose name or equals is joined: prefix joined",
      lines: ["prefix=DATABASE_URL=", 'env "$prefix$t" true'],
      names: ["3: DATABASE_URL (through $prefix)"],
      refused: [],
    },
    {
      title: "a parameter operator: assignment form",
      lines: ["DATABASE_URL=$t", 'env "${DATABASE_URL@A}" true'],
      names: ["3: DATABASE_URL (through ${DATABASE_URL@A})"],
      refused: [],
    },
    {
      title: "a parameter operator: default echo",
      lines: ['echo "${s:=DATABASE_URL=$t}" >/dev/null', 'env "$s" true'],
      names: ["3: DATABASE_URL (through $s)"],
      refused: [],
    },
    {
      title: "a parameter operator: default prefix",
      lines: ["X=${s:=DATABASE_URL=$t} true", 'env "$s" true'],
      names: ["3: DATABASE_URL (through $s)"],
      refused: [],
    },
    {
      title: "a parameter operator: default printf v",
      lines: ['printf -v x %s "${s:=DATABASE_URL=$t}"', 'env "$s" true'],
      names: ["3: DATABASE_URL (through $s)"],
      refused: [],
    },
    {
      title: "a parameter operator: default printf",
      lines: ["printf '%s' \"${s:=DATABASE_URL=$t}\" >/dev/null", 'env "$s" true'],
      names: ["3: DATABASE_URL (through $s)"],
      refused: [],
    },
    {
      title: "a parameter operator: default read",
      lines: ['read -r x <<<"${s:=DATABASE_URL=$t}"', 'env "$s" true'],
      names: ["3: DATABASE_URL (through $s)"],
      refused: [],
    },
    {
      title: "a parameter operator: default unset form",
      lines: ['echo "${s=DATABASE_URL=$t}" >/dev/null', 'env "$s" true'],
      names: ["3: DATABASE_URL (through $s)"],
      refused: [],
    },
    {
      title: "a parameter operator: prompt form",
      lines: ["x='DATABASE_URL=$t'", 'env "${x@P}" true'],
      names: [],
      refused: ['3: "${x@P}": a prompt expansion, which runs its text as eval does'],
    },
    {
      title: "a parameter operator: replace equals",
      lines: ['s="DATABASE_URLX$t"', 'env "${s/X/=}" true'],
      names: [],
      refused: ['3: "${s/X/=}": a replacement that writes an `=` into the value'],
    },
    {
      title: "a parameter operator: replace prefix",
      lines: ["x=$t", 'env "${x/#/DATABASE_URL=}" true'],
      names: [],
      refused: ['3: "${x/#/DATABASE_URL=}": a replacement that writes an `=` into the value'],
    },
    {
      title: "a parameter operator: upper case pattern",
      lines: ['s="database_url=$t"', 'env "${s^^*}" true'],
      names: ["3: DATABASE_URL (through ${s^^*})"],
      refused: [],
    },
    {
      title: "a parameter operator: upper case",
      lines: ['s="database_url=$t"', 'env "${s^^}" true'],
      names: ["3: DATABASE_URL (through ${s^^})"],
      refused: [],
    },
    {
      title: "an indirect write: indirect array",
      lines: ['db="DATABASE_URL=$t"', "n=db", 'arr=("${!n}")', 'env "${arr[@]}" true'],
      names: [],
      refused: ['5: "${arr[@]}": an array whose words come at run time, from "${!n}"'],
    },
    {
      title: "an indirect write: indirect assignment",
      lines: ['db="DATABASE_URL=$t"', "n=db", "y=${!n}", 'env "$y" true'],
      names: [],
      refused: ['5: "$y": an array whose words come at run time, from "${!n}"'],
    },
    {
      title: "an indirect write: indirect printf v",
      lines: ['db="DATABASE_URL=$t"', "n=db", "printf -v y '%s' \"${!n}\"", 'env "$y" true'],
      names: [],
      refused: ['5: "$y": an array whose words come at run time, from "${!n}"'],
    },
    {
      title: "a simple-command coproc: coproc",
      lines: ['coproc env DATABASE_URL="$t" true', "wait"],
      names: [],
      refused: [
        '2: coproc env DATABASE_URL="$t" true: a coproc of a simple command, whose settings shfmt reads as assignments, which this reader does not read',
      ],
    },
    {
      title: "a DSN outside the NAME= rule: psql dsn",
      lines: [
        'psql_env() { psql "${!1}" "${@:2}"; }',
        'DSN="postgres://u:$t@h/db"',
        "psql_env DSN -c 'select 1'",
      ],
      names: [],
      refused: [],
    },
    {
      title: "a function's argument read by name: every call names the variable",
      lines: ['f() { env "${!1}" true; }', 'db="DATABASE_URL=$t"', "f db"],
      names: ["2: DATABASE_URL (through ${!1})"],
      refused: [],
    },
    {
      title: "a function's argument read by name: a call gives the name at run time",
      lines: ['f() { env "${!1}" true; }', 'db="DATABASE_URL=$t"', "n=db", 'f "$n"'],
      names: [],
      refused: ['2: "${!1}": an expansion whose variable this reader cannot name'],
    },
    {
      title: "a function's argument read by name: the function shifts its arguments",
      lines: ['f() { shift; env "${!1}" true; }', 'db="DATABASE_URL=$t"', "f x db"],
      names: [],
      refused: ['2: "${!1}": an expansion whose variable this reader cannot name'],
    },
    {
      title: "a function's argument read by name: another command runs the function",
      lines: [
        'run() { "$@"; }',
        'f() { env "${!1}" true; }',
        'db="DATABASE_URL=$t"',
        "f db",
        "run f other",
      ],
      names: [],
      refused: ['3: "${!1}": an expansion whose variable this reader cannot name'],
    },
    {
      title: "a function's argument read by name: a word before it may make no word or many",
      lines: ['f() { env "${!2}" true; }', 'db="DATABASE_URL=$t"', 'f "${a[@]}" db'],
      names: [],
      refused: ['2: "${!2}": an expansion whose variable this reader cannot name'],
    },
    {
      // The call's own words are a command's arguments too, so the call line names the setting.
      title: "a function's argument by position: another position's setting",
      lines: ['f() { env "$2" true; }', 'f "DATABASE_URL=$t" x'],
      names: ["3: DATABASE_URL"],
      refused: [],
    },
    {
      title: "a function's argument by position: its own position's setting",
      lines: ['f() { env "$2" true; }', 'f x "DATABASE_URL=$t"'],
      names: ["2: DATABASE_URL (through $2)", "3: DATABASE_URL"],
      refused: [],
    },
    {
      title: "a function's argument by position: past a word that may make no word or many",
      lines: ['a=("DATABASE_URL=$t")', 'f() { env "$2" true; }', 'f "${a[@]}" x'],
      names: ["3: DATABASE_URL (through $2)", "4: DATABASE_URL (through ${a[@]})"],
      refused: [],
    },
    {
      title: "a function's argument by position: a function that shifts reads them together",
      lines: ['f() { shift; env "$1" true; }', 'f "DATABASE_URL=$t" x'],
      names: ["2: DATABASE_URL (through $1)", "3: DATABASE_URL"],
      refused: [],
    },
    {
      title: "a function's argument by position: a slice reads its positions",
      lines: [
        'f() { env "${@:2}" true; }',
        'g() { env "${@:2}" true; }',
        'f x "DATABASE_URL=$t"',
        'g "DATABASE_URL=$t" x',
      ],
      names: ["2: DATABASE_URL (through ${@:2})", "4: DATABASE_URL", "5: DATABASE_URL"],
      refused: [],
    },
    {
      title: "a value carried by a write: xargs",
      lines: ["printf 'DATABASE_URL=%s\\n' \"$t\" | xargs env true"],
      names: [],
      refused: ["2: xargs: xargs makes its input into arguments, which this reader does not read"],
    },
    {
      title: "a value carried by a write: array",
      lines: ['typeset -a s=("DATABASE_URL=$t")', 'env "${s[@]}" true'],
      names: ["3: DATABASE_URL (through ${s[@]})"],
      refused: [],
    },
    {
      title: "a value carried by a write: replace append",
      lines: ["n=DATABASE_URL", 'eq="="', 'env "${n/%/$eq}$t" true'],
      names: [],
      refused: [
        '4: "${n/%/$eq}": a replacement that may join a secret-named name (DATABASE_URL) to an `=`',
        '4: env "${n/%/$eq}$t": a secret-named name (DATABASE_URL) that an expansion follows, which may supply its `=`',
      ],
    },
    {
      title: "a value carried by a write: replace space",
      lines: ['x="DATABASE_URL =$t"', 'env "${x// /}" true'],
      names: [],
      refused: [
        '3: "${x// /}": a replacement that may join a secret-named name (DATABASE_URL) to an `=`',
      ],
    },
    {
      title: "a value carried by a write: replace unread",
      lines: ["n=x", "y=${!n}", 'env "${s/a/$y}" true'],
      names: [],
      refused: ['4: "${s/a/$y}": a replacement whose words come at run time, from "${!n}"'],
    },
    {
      title: "a value carried by a write: variable name join",
      lines: ["n=DATABASE_URL", 'eq="="', 'env "$n$eq$t" true'],
      names: [],
      refused: [
        '4: env "$n$eq$t": a secret-named name (DATABASE_URL) that an expansion follows, which may supply its `=`',
      ],
    },
    {
      title: "an unwritten variable command is a named limit, not a known shell program",
      lines: ['env -i PATH="$PATH" "$command"', 'env "$command"'],
      names: [],
      refused: [],
    },
    {
      title: "escape decoding of a parameter is refused",
      lines: ["s='DATABASE_URL\\x3d'", 'env "${s@E}$t" true'],
      names: [],
      refused: ['3: "${s@E}": an escape decoding, which may write an `=` into the value'],
    },
    {
      // 64 texts are read and a 65th refuses the word, by one brace sequence or by two.
      title: "a word with more texts than this reader reads is refused just past the limit",
      lines: [
        'env DISPATCH_TOKEN="$t"{1..64} true',
        'env DISPATCH_TOKEN="$t"{1..8}{1..8} true',
        'env DISPATCH_TOKEN="$t"{1..65} true',
        'env DISPATCH_TOKEN="$t"{1..5}{1..13} true',
      ],
      names: ["2: DISPATCH_TOKEN", "3: DISPATCH_TOKEN"],
      refused: [
        '4: env DISPATCH_TOKEN="$t"{1..65}: a word with more texts than this reader reads',
        '5: env DISPATCH_TOKEN="$t"{1..5}{1..13}: a word with more texts than this reader reads',
      ],
    },
  ];
  for (const control of cases) {
    test(`control: ${control.title}`, () => {
      const path = "scripts/e2e/refusal-class.sh";
      const at = (each: string): string => `${path}:${each}`;
      inTree(
        [
          ...(control.withChannels ? channelLibraries : []),
          { path, text: control.lines.join("\n") },
        ],
        (tree) => {
          expect(unreadable(tree)).toEqual((control.scanRefused ?? []).map(at));
          expect([...startsWithSecretArguments(tree)].sort()).toEqual(control.names.map(at).sort());
          expect(unreadableStarts(tree)).toEqual(control.refused.map(at).sort());
        }
      );
    });
  }

  // A sourced library's writes are read with the script's own, as bash reads them in one shell.
  test("control: an array a sourced library writes is read at the script's splice", () => {
    inTree(
      [
        { path: "scripts/e2e/lib/settings-lib.sh", text: `lib_settings=(${secret}="$t")` },
        {
          path: "scripts/e2e/sourced-write.sh",
          text: `${bindRoot}\n. "$root/scripts/e2e/lib/settings-lib.sh"\nsome_tool "\${lib_settings[@]}"`,
        },
      ],
      (tree) => {
        expect(unreadable(tree)).toEqual([]);
        expect(startsWithSecretArguments(tree)).toEqual([
          `scripts/e2e/sourced-write.sh:4: ${secret} (through \${lib_settings[@]})`,
        ]);
        expect(unreadableStarts(tree)).toEqual([]);
      }
    );
  });

  // The commands bash runs itself, and the wrappers that export their settings, put nothing in a
  // process's arguments, so a secret-named setting there is clean; `command printf` and `env
  // printf` are read above.
  test("control: a settings channel and the passed-over builtins read as clean", () => {
    inTree(
      [
        ...channelLibraries,
        {
          path: "scripts/e2e/clean-channels.sh",
          text: [
            `s=(PATH="$PATH" ${secret}="$t")`,
            'exec_with_env "${s[@]}" -- true',
            `h=(--setting ${secret}="$t")`,
            'start_held svc port FD "${h[@]}" -- true',
            `start_with_settings svc ${secret}="$t" -- true`,
            `isolated_exec "" ${secret}="$t" -- true`,
            `setting_flags ${secret}="$t"`,
            'start_kept svc keeper FD "${setting_flags[@]}" -- true',
            `printf '%s' "${secret}=$t"`,
            `echo "${secret}=$t"`,
            `${secret}="$t" true`,
          ].join("\n"),
        },
      ],
      (tree) => {
        expect(unreadable(tree)).toEqual([]);
        expect(startsWithSecretArguments(tree)).toEqual([]);
        expect(unreadableStarts(tree)).toEqual([]);
      }
    );
  });

  // One planted shape for each entry of the doc's no-credential list: the scan must find each,
  // or the list's row could hold a site the scan no longer reads.
  const listShapes: { title: string; lines: string[]; names: string[] }[] = [
    {
      title: "a wrapper script's text that names GH_TOKEN (claude-backend-tmux.sh:500)",
      lines: [
        `q() { local s="'"; printf "'%s'" "\${1//$s/$s\\\\$s$s}"; }`,
        'run_gh="GH_TOKEN=\\"\\$$name\\" exec gh \\"\\$@\\""',
        `printf '%s\\n' "$(q "$run_gh")" >"$f"`,
      ],
      names: ["4: GH_TOKEN (through $run_gh)"],
    },
    {
      title: "a function that hands its arguments to python3 (pack-memory-probe.sh:530)",
      lines: [
        'measure() { local label=$1; shift; python3 "$peak" --label "$label" "$@"; }',
        "measure first --env JJ_RANDOMNESS_SEED=100",
        'measure again --env "JJ_RANDOMNESS_SEED=$seed" -- "$jj"',
      ],
      names: [
        "2: JJ_RANDOMNESS_SEED (through $label) JJ_RANDOMNESS_SEED (through $@)",
        "4: JJ_RANDOMNESS_SEED",
      ],
    },
    {
      title: "a seed from a function's argument (pack-memory-probe.sh:1498)",
      lines: ['measure "$copy" "$@" --env "JJ_RANDOMNESS_SEED=$seed" -- "$jj"'],
      names: ["2: JJ_RANDOMNESS_SEED"],
    },
    {
      title: "a seed from arithmetic (pack-memory-probe.sh:1501)",
      lines: ['measure "$copy" --env "JJ_RANDOMNESS_SEED=$((seed + 1))" -- "$jj"'],
      names: ["2: JJ_RANDOMNESS_SEED"],
    },
    {
      title: "a seed in a subshell (pack-memory-probe.sh:1731)",
      lines: ['(cd "$cwd" && measure "$copy" --env "JJ_RANDOMNESS_SEED=$((300 + n))" -- "$jj")'],
      names: ["2: JJ_RANDOMNESS_SEED"],
    },
    {
      title: "a password-less loopback DSN handed across sudo (pane-user-box.sh)",
      lines: [
        'exec sudo -n -u "$u" -H env PATH="$PATH" LEGION_E2E_PG_DSN="postgres://$u@127.0.0.1:5432/$u" bash "$s"',
      ],
      names: ["2: LEGION_E2E_PG_DSN"],
    },
  ];
  for (const shape of listShapes) {
    test(`control: the scan finds ${shape.title}`, () => {
      const path = "scripts/e2e/no-credential.sh";
      inTree([{ path, text: shape.lines.join("\n") }], (tree) => {
        expect(unreadable(tree)).toEqual([]);
        expect(startsWithSecretArguments(tree)).toEqual(
          shape.names.map((name) => `${path}:${name}`)
        );
        expect(unreadableStarts(tree)).toEqual([]);
      });
    });
  }

  test("control: array assignments are read in every command position", () => {
    const forms = [
      'if true; then ARRAY=(DATABASE_URL="$u"); fi',
      'case "$x" in x) ARRAY=(DATABASE_URL="$u") ;; esac',
      '[ -n "$x" ] || ARRAY=(DATABASE_URL="$u")',
      '[ -n "$x" ] && ARRAY+=(DATABASE_URL="$u")',
      'true; ARRAY=(DATABASE_URL="$u")',
      'for x in x; do ARRAY=(DATABASE_URL="$u"); done',
      '{ ARRAY=(DATABASE_URL="$u"); }',
      'ARRAY=(DATABASE_URL="$u") # a trailing comment',
      'true && ARRAY+=(DATABASE_URL="$u"\n  PATH="$PATH)") # a quoted paren is no closer',
    ];
    const lines: string[] = [],
      names: string[] = [];
    for (const [index, form] of forms.entries()) {
      const name = `a${index}`;
      lines.push(`${name}=(PATH="$PATH")`, ...form.replaceAll("ARRAY", name).split("\n"));
      lines.push(`env "\${${name}[@]}" true`);
      names.push(
        `scripts/e2e/positions.sh:${lines.length + 1}: DATABASE_URL (through \${${name}[@]})`
      );
    }
    inTree([{ path: "scripts/e2e/positions.sh", text: lines.join("\n") }], (tree) => {
      expect(unreadable(tree)).toEqual([]);
      expect(startsWithSecretArguments(tree)).toEqual(names);
      expect(unreadableStarts(tree)).toEqual([]);
    });
  });

  test("control: setting_flags calls after a condition are array assignments", () => {
    inTree(
      [
        ...channelLibraries,
        {
          path: "scripts/e2e/flags-position.sh",
          text: [
            'setting_flags PATH="$PATH"',
            'test -n "$x" && setting_flags DATABASE_URL="$u"',
            'start_held svc port FD -- true "${setting_flags[@]}"',
          ].join("\n"),
        },
      ],
      (tree) => {
        expect(unreadable(tree)).toEqual([]);
        expect(startsWithSecretArguments(tree)).toEqual([
          "scripts/e2e/flags-position.sh:4: DATABASE_URL (through ${setting_flags[@]})",
        ]);
        expect(unreadableStarts(tree)).toEqual([]);
      }
    );
  });

  test("control: literal settings and the passed-over printf forms read as clean", () => {
    inTree(
      [
        {
          path: "scripts/e2e/clean-literals.sh",
          text: [
            // The name is joined so that this file holds no line shaped like a credential assignment.
            `settings=(PATH="$PATH" LC_ALL=C ${["DISPATCH", "TOKEN"].join("_")}=already-in-the-script)`,
            'env -i "${settings[@]}" true',
            'env -i PATH="$PATH" LC_ALL=C true',
            'printf "%s\\n" setting_flags DATABASE_URL="$u"',
            'printf "%s\\n" \'a=(DATABASE_URL="$u")\'',
          ].join("\n"),
        },
      ],
      (tree) => {
        expect(unreadable(tree)).toEqual([]);
        expect(startsWithSecretArguments(tree)).toEqual([]);
        expect(unreadableStarts(tree)).toEqual([]);
      }
    );
  });

  test("control: shell text in a heredoc is data, not a start of its writer", () => {
    inTree(
      [
        {
          path: "scripts/e2e/heredoc-data.sh",
          text: ["cat <<'SCRIPT'", 'env DISPATCH_TOKEN="$t" true', "SCRIPT"].join("\n"),
        },
      ],
      (tree) => {
        expect(unreadable(tree)).toEqual([]);
        expect(startsWithSecretArguments(tree)).toEqual([]);
        expect(unreadableStarts(tree)).toEqual([]);
      }
    );
  });
});

describe("the start reader reads every word through the writes it sees", () => {
  const secret = ["DISPATCH", "TOKEN"].join("_");

  test("control: a word that expands a written variable is read through it where settings or commands can stand", () => {
    const forms: {
      lines: string[];
      names: string[];
      refused: string[];
      withChannels?: boolean;
    }[] = [
      {
        lines: [`payload="${secret}=$token"`, 'env "$payload" true'],
        names: [`3: ${secret} (through $payload)`],
        refused: [],
      },
      {
        lines: [`payload="${secret}=$token"`, "name=payload", 'env "${!name}" true'],
        names: [],
        refused: ['4: "${!name}": an expansion whose variable this reader cannot name'],
      },
      {
        lines: [`payload=("${secret}=$token")`, 'env "${payload[0]}" true'],
        names: [`3: ${secret} (through \${payload[0]})`],
        refused: [],
      },
      {
        lines: [`payload="${secret}=$token"`, 'env "prefix$payload" true'],
        names: [`3: ${secret} (through $payload)`],
        refused: [],
      },
      {
        lines: [`payload="--env=${secret}=$token"`, 'start_held svc port FD "$payload" -- true'],
        names: [`3: ${secret} (through $payload)`],
        refused: [],
        withChannels: true,
      },
      {
        lines: ["readonly command=/usr/bin/true", 'env "$command"', "env /usr/bin/true"],
        names: [],
        refused: [],
      },
    ];
    for (const { lines, names, refused, withChannels } of forms) {
      const path = "scripts/e2e/unread-env-command.sh";
      inTree(
        [...(withChannels ? channelLibraries : []), { path, text: lines.join("\n") }],
        (tree) => {
          expect(unreadable(tree)).toEqual([]);
          expect(startsWithSecretArguments(tree)).toEqual(names.map((each) => `${path}:${each}`));
          expect(unreadableStarts(tree)).toEqual(refused.map((each) => `${path}:${each}`));
        }
      );
    }
  });

  test("control: a write into an array through any builtin the reader reads names its splice", () => {
    const forms = [
      `builtin read -a settings <<<"${secret}=$token"`,
      `command mapfile settings < <(printf '%s\\n' "${secret}=$token")`,
      `read 'settings[0]' <<<"${secret}=$token"`,
      `printf -v 'settings[0]' '%s' "${secret}=$token"`,
      `declare -n ref=settings; ref+=("${secret}=$token")`,
      `fill() { local -n ref=settings; ref+=("${secret}=$token"); }; fill`,
    ];
    for (const form of forms) {
      const path = "scripts/e2e/array-mention.sh";
      inTree([{ path, text: `settings=()\n${form}\nenv "\${settings[@]}" true` }], (tree) => {
        expect(unreadable(tree)).toEqual([]);
        expect({ form, found: startsWithSecretArguments(tree) }).toEqual({
          form,
          found: [`${path}:4: ${secret} (through \${settings[@]})`],
        });
        expect(unreadableStarts(tree)).toEqual([]);
      });
    }
  });
});
