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

import { describe, expect, test } from "bun:test";
import { execFileSync, spawnSync } from "node:child_process";
import { chmodSync, mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join, relative } from "node:path";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { libRowBoundMs, rowWaits } from "./row-waits";
import {
  controlPlantMark,
  parseShellFile,
  parseShellText,
  type ShellNode,
  type SourceScan,
  scanSources,
} from "./source-scan";

rowWaits(libRowBoundMs);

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

/** The scratch of each drive, removed after its row whatever the row did. */
const driveDirs = temporaryDirectories("start-settings-drive");

/** Runs `script` under bash in a directory of its own and answers what the chain was given: every
 *  recorded argument vector, every live one of the service and its children, the service's own
 *  environment (/proc/<pid>/environ, which this user reads), and the driver's output. The driver
 *  writes the service's pid to `pid`. */
function drive(label: string, body: string): { argv: string[]; environ: string[]; out: string } {
  const dir = driveDirs(label);
  const bin = join(dir, "bin");
  const record = join(dir, "record");
  mkdirSync(bin, { recursive: true });
  mkdirSync(join(dir, "evidence", "logs"), { recursive: true });
  writeFileSync(record, "");
  for (const name of ["python3", "env"] as const) {
    const real = execFileSync("sh", ["-c", `command -v ${name}`], { encoding: "utf8" }).trim();
    recorder(bin, name, real, record);
  }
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
# The service: it prints its pid and sleeps, so its arguments and its children's can be read while
# it runs. It is given the descriptor a held start hands over and never binds a port itself.
service="$work/service.sh"
cat >"$service" <<'SERVICE'
#!/usr/bin/env bash
printf '%s\\n' "$$" >"$1"
exec sleep 600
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

// The rows read /proc/<pid>/cmdline and /proc/<pid>/environ and run bash, python3, env and sleep. A
// host without them skips the rows outside CI, naming what it lacks, and fails each by name under
// GITHUB_ACTIONS (hostGate).
const host = hostGate({
  programs: ["bash", "python3", "env", "sleep"],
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
  test("a held start gives its settings through the environment alone, naming them to held-port.py", () => {
    const { argv, environ, out } = drive(
      "held",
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
 *  process's arguments (docs/lib/source-scan.md lists them). `setting_flags K=V…`
 *  (lib/rig.sh:190-194) makes each of its words a `--setting` value. `start_with_settings NAME
 *  K=V… --` (lib/rig.sh:175-183), `exec_with_env K=V… --` (packages/envoy/scripts/lib/
 *  exec-env.sh:50-56, the export at :111), `isolated_exec KEEP K=V… --`
 *  (envoy-session-delivery.sh:584-594, the export at :591) and `isolated K=V… --`
 *  (nats-callout-sessions.sh:559-568, the export at :563) export each word before their first
 *  `--`. `start_held` and `start_kept` (lib/rig.sh:222-225, :291-293) run `_held_exec`, which
 *  exports the word after each `--setting` before their first `--` (:238-247) through
 *  exec_with_env (:267). The channel ends at the command's first literal `--`, or before that at
 *  the first word that may itself be `--` (mayBeDashes): bash ends the wrapper's settings at such
 *  a `--`, so that word and each after it is read as any other. A splice of an array is a word of
 *  the channel only where `shapeOf` says every write of the array the reader sees can put no
 *  `--` there: a list of settings for the exporting wrappers, `--setting` pairs for start_held
 *  and start_kept. Answers the words of the channel. */
function channelOf(
  args: readonly ShellNode[],
  literals: readonly (string | undefined)[],
  shapeOf: (array: string) => number
): Set<number> {
  const words = new Set<number>();
  const command = literals[0];
  if (command === "setting_flags") {
    for (let at = 1; at < args.length; at++) words.add(at);
    return words;
  }
  const held = command === "start_held" || command === "start_kept";
  const from = held
    ? 4
    : command === "start_with_settings" || command === "isolated_exec"
      ? 2
      : command === "exec_with_env" || command === "isolated"
        ? 1
        : -1;
  const end = literals.indexOf("--", Math.max(from, 1));
  if (from < 0 || end < 0) return words;
  for (let at = from; at < end; at++) {
    const word = args[at] as ShellNode;
    const splice = wholeSplice(word);
    if (held && literals[at] === "--setting") {
      if (at + 1 < end) words.add(++at);
      continue;
    }
    if (splice !== undefined && (shapeOf(splice) & (held ? pairsShape : settingsShape)) !== 0)
      words.add(at);
    else if (mayBeDashes(word)) break;
    else if (!held) words.add(at);
  }
  return words;
}

/** The channel shapes of an array, as a mask: a list of settings, or of `--setting` pairs. */
const settingsShape = 1;
const pairsShape = 2;

/** The shapes the words of one array assignment have. A list of settings is one whose every
 *  word is a setting with a literal name (literalSetting); a list of pairs is `--setting` and
 *  such a setting in turn. In neither can a word be `--` once bash expands it. */
function shapeOfWords(words: readonly ShellNode[]): number {
  let shape = 0;
  if (words.every(literalSetting)) shape |= settingsShape;
  if (
    words.length % 2 === 0 &&
    words.every((word, at) =>
      at % 2 === 0 ? literalWord(word) === "--setting" : literalSetting(word)
    )
  )
    shape |= pairsShape;
  return shape;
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
  if (part?.Type !== "ParamExp" || (index !== "@" && index !== "*")) return undefined;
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
 *  letters glued before the name (`-eNAME=`) are not part of it. */
function settingsOf(text: readonly Token[]): { secrets: string[]; built?: "variable" | "other" } {
  const secrets: string[] = [];
  let built: "variable" | "other" | undefined;
  text.forEach((token, at) => {
    if (!("char" in token) || token.char !== "=") return;
    let start = at;
    while (start > 0 && identifierChar(text[start - 1])) start--;
    const before = text[start - 1];
    if (before !== undefined && "expansion" in before) {
      built ??= before.expansion.Type === "ParamExp" ? "variable" : "other";
      return;
    }
    let name = text
      .slice(start, at)
      .map((each) => ("char" in each ? each.char : ""))
      .join("");
    if (before !== undefined && "char" in before && before.char === "-")
      name = name.replace(/^[a-z]+(?=[A-Z_])/, "");
    if (
      name !== "" &&
      secretName.test(name) &&
      text.slice(at + 1).some((each) => "expansion" in each)
    )
      secrets.push(name);
  });
  return { secrets, built };
}

/** What a variable, an array or a function's arguments may hold: the secret-named settings, and
 *  the words the reader cannot read. */
interface Taint {
  names: Set<string>;
  unread: Set<string>;
}
const clean = (): Taint => ({ names: new Set(), unread: new Set() });
const tainted = (taint: Taint): boolean => taint.names.size > 0 || taint.unread.size > 0;

/** Adds `from` to `into`; answers whether `into` changed. */
function absorb(into: Taint, from: Taint): boolean {
  const size = into.names.size + into.unread.size;
  for (const name of from.names) into.names.add(name);
  for (const piece of from.unread) into.unread.add(piece);
  return size !== into.names.size + into.unread.size;
}

/** One piece of shell text the reader reads: a scanned file, or a command string that a command
 *  of one hands the shell, with the line its text starts on. */
interface Unit {
  file: string;
  text: Buffer;
  tree: ShellNode;
  line: number;
  /** The function whose arguments `$@` is at the unit's top: a script's own, or a `-c` string's. */
  scope: string;
}

/** Each simple command of a unit with the function it stands in: the unit's scope at its top. */
function commandsOf(unit: Unit, visit: (node: ShellNode, scope: string) => void): void {
  const walk = (node: unknown, scope: string): void => {
    if (Array.isArray(node)) {
      for (const each of node) walk(each, scope);
      return;
    }
    if (typeof node !== "object" || node === null) return;
    const shell = node as ShellNode;
    if (shell.Type === "FuncDecl") {
      visit(shell, scope);
      walk(child(shell, "Body"), `function ${value(child(shell, "Name"))}`);
      return;
    }
    if ("Pos" in shell) visit(shell, scope);
    for (const each of Object.values(shell)) if (typeof each === "object") walk(each, scope);
  };
  walk(unit.tree, unit.scope);
}

/** What the reader knows of every variable, array and argument list of a scan, read over all
 *  its files together, as one namespace: bash has one, and a library's function writes its
 *  caller's variables. A variable a function declares `local` is that function's own. */
interface Reading {
  variables: Map<string, Taint>;
  /** A nameref with a literal target is that target; one without is unread. */
  aliases: Map<string, string | undefined>;
  functions: Set<string>;
  locals: Map<string, Set<string>>;
  /** The channel shapes (channelOf) every write of an array that the reader sees leaves it. */
  shapes: Map<string, number>;
  refused: Map<string, string[]>;
}

/** The shapes of `array` as `scope` reads it (Reading.shapes); none for an array the reader sees
 *  no write of, or a nameref whose target it cannot name. */
function shapeOf(reading: Reading, array: string, scope: string): number {
  const key = resolved(reading, array, scope);
  return key === undefined ? 0 : (reading.shapes.get(key) ?? 0);
}

/** Whether a word is one setting with a literal name, however bash expands it: `NAME=` in text
 *  first, and no expansion outside quotes after it, which could split it into more words. */
function literalSetting(word: ShellNode): boolean {
  return (
    /^[A-Za-z_][A-Za-z0-9_]*=/.test(leadingText(word)) &&
    tokens(word).every((token) => !("expansion" in token) || token.quoted)
  );
}

/** The key of a variable as `scope` reads it: a function's own for a local, else the global
 *  name. An argument list (`function f`, `script file`, `string file:line`) is its own key. */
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
  if (target === undefined) return { names: new Set(), unread: new Set([`$${name}`]) };
  const known = reading.variables.get(target);
  if (known !== undefined) return known;
  const found = clean();
  reading.variables.set(target, found);
  return found;
}

/** The variable an expansion reads: its name, `scope` for an argument, or undefined where the
 *  reader cannot name it (an indirect `${!x}`). Undefined too for one that reads no value: a
 *  count, the names of keys, or `${x:+word}`, whose word is read as a text of its own. */
function expanded(part: ShellNode, scope: string): string | null | undefined {
  if (part.Type !== "ParamExp") return null;
  const name = value(child(part, "Param"));
  const index = literalWord(child(part, "Index"));
  const op = child(part, "Exp")?.Op;
  if (part.Length || part.Names || op === "+" || op === ":+") return null;
  if (part.Excl) return index === "@" || index === "*" ? null : undefined;
  if (name === "@" || name === "*" || /^\d+$/.test(name)) return scope;
  if (name === "#" || name === "?" || name === "$" || name === "!" || name === "-") return null;
  return name;
}

/** What one word holds: what each of its texts gives, what each expansion it holds reads, and
 *  what the commands of a substitution in it print, which the reader takes as their words. */
function taintOfWord(reading: Reading, unit: Unit, word: ShellNode, scope: string): Taint {
  const taint = clean();
  const source = sourceOf(unit.text, word);
  const each = texts(word);
  if (each === undefined) taint.unread.add(source);
  for (const text of each ?? []) {
    const { secrets, built } = settingsOf(text);
    for (const name of secrets) taint.names.add(name);
    if (built !== undefined) taint.unread.add(source);
  }
  for (const part of expansionsIn(word)) {
    if (part.Type === "CmdSubst" || part.Type === "ProcSubst") {
      for (const inner of wordsOf(part)) absorb(taint, taintOfWord(reading, unit, inner, scope));
      continue;
    }
    const name = expanded(part, scope);
    if (name !== undefined && name !== null) absorb(taint, taintOf(reading, name, scope));
  }
  return taint;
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
      if (flag === "C") callback = argument;
      break;
    }
  }
  return { targets: [...targets, ...words.slice(at)], callback };
}

/** What feeds a command's standard input that the reader sees: a here-string, a heredoc whose
 *  text expands, or a process substitution's commands. */
function inputOf(reading: Reading, unit: Unit, statement: ShellNode, scope: string): Taint {
  const taint = clean();
  for (const redirect of nodes(statement, "Redirs")) {
    const op = String(redirect.Op ?? "");
    const word = child(redirect, "Word");
    const heredoc = child(redirect, "Hdoc");
    if (op === "<<<" && word !== undefined) absorb(taint, taintOfWord(reading, unit, word, scope));
    if (heredoc !== undefined) absorb(taint, taintOfWord(reading, unit, heredoc, scope));
    if (op === "<" && word !== undefined) absorb(taint, taintOfWord(reading, unit, word, scope));
  }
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

/** Every write of one statement that the reader sees, into `reading`: an assignment, before a
 *  command or in a declaration; a nameref; a `for` variable; `printf -v`, `read`, `mapfile` and
 *  `readarray` from their input; `setting_flags`; `set --`; and the arguments a call gives a
 *  function of the scan. A write whose target name the reader cannot read, of a tainted value,
 *  is refused by name. Each write also leaves its array the shapes its words have (shapeOfWords):
 *  a call of `setting_flags` gives that array `--setting` pairs, and stands for the writes of its
 *  own body; every other write but a literal array assignment gives it none. Answers whether a
 *  taint or a shape changed. */
function writes(reading: Reading, unit: Unit, node: ShellNode, scope: string): boolean {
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
    if (name === "setting_flags" && scope === "function setting_flags") return;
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
      write(name, taintOfArray(reading, unit, words, scope), shapeOfWords(words));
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
    const input = inputOf(reading, unit, node, scope);
    const operands =
      name === "read" ? operandsOf(rest, "adinNptu", "ers", "a") : operandsOf(rest, "dnOsuCc", "t");
    if (operands === undefined) {
      if (tainted(input))
        refuse(
          `${sourceOf(unit.text, command)}: a write whose target name this reader cannot read, of a tainted value`
        );
    } else {
      const targets = name === "read" ? operands.targets : operands.targets.slice(0, 1);
      const fallback = name === "read" ? "REPLY" : "MAPFILE";
      if (targets.length === 0) write(fallback, input);
      into(targets, input, name);
    }
  }
  if (name === "setting_flags" && first === 0) {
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
    const channel = channelOf(args, args.map(literalWord), (array) =>
      shapeOf(reading, array, scope)
    );
    const taint = clean();
    rest.forEach((word, index) => {
      if (!channel.has(index + 1)) absorb(taint, taintOfWord(reading, unit, word, scope));
    });
    write(`function ${name}`, taint);
  }
  return changed;
}

/** A command string the shell runs: `bash -c` or `sh -c` text, with the words after it as its
 *  arguments; `trap`'s text; and `mapfile -C`'s or `readarray -C`'s callback. Undefined for any
 *  other command. `eval` is refused where it is read (readCommand). */
function commandString(
  args: readonly ShellNode[]
): { text: ShellNode; args: ShellNode[]; own: boolean } | undefined {
  const literals = args.map(literalWord);
  const command = (literals[0] ?? "").replace(/^.*\//, "");
  if (["bash", "sh", "dash", "zsh", "ksh"].includes(command)) {
    let at = 1;
    let string = false;
    for (; at < args.length; at++) {
      const option = literals[at];
      if (option === undefined || !/^[-+]/.test(option) || option === "--") break;
      if (/^-[A-Za-z]*c/.test(option)) string = true;
      if (option === "-o" || option === "+o") at++;
    }
    if (string && args[at] !== undefined)
      return { text: args[at] as ShellNode, args: args.slice(at + 1), own: true };
  }
  if (command === "trap") {
    const at = literals[1] === "--" ? 2 : 1;
    if (args[at] !== undefined && !/^-[lp]$/.test(literals[at] ?? ""))
      return { text: args[at] as ShellNode, args: [], own: false };
  }
  if (command === "mapfile" || command === "readarray") {
    const callback = operandsOf(args.slice(1), "dnOsuCc", "t")?.callback;
    if (callback !== undefined) return { text: callback, args: [], own: false };
  }
  return undefined;
}

/** The units of a scan: each file, and each literal command string of a unit, parsed as shell.
 *  A string that holds an expansion is no unit: it is a word of its command, read as any other. */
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
      const strings: { text: ShellNode; own: boolean }[] = [];
      if (node.Type === "CallExpr") {
        const string = commandString(nodes(node, "Args"));
        if (string !== undefined) strings.push(string);
      }
      if (node.Type === "DeclClause")
        for (const arg of nodes(node, "Args")) {
          const word = child(arg, "Value");
          if (
            arg.Name === undefined &&
            word !== undefined &&
            declaredAssignment.test(literalWord(word) ?? "")
          )
            strings.push({ text: word, own: false });
        }
      for (const string of strings) {
        const text = literalWord(string.text);
        if (text === undefined) continue;
        const parsed = parseShellText(
          `start-settings-string:${unit.file}:${String(child(string.text, "Pos")?.Offset)}:${text}`,
          text
        );
        if ("error" in parsed) continue;
        const line = unit.line + lineOf(string.text) - 1;
        units.push({
          file: unit.file,
          text: Buffer.from(text),
          tree: parsed.tree,
          line,
          scope: string.own ? `string ${unit.file}:${line}` : scope,
        });
      }
    });
  }
  return units;
}

/** Reads every write of every unit until no taint, shape or nameref changes. Taints only grow,
 *  shapes only shrink and a nameref changes at most twice, so the reading settles; one that does
 *  not within the rounds below throws rather than answer from a partial reading. */
function readWrites(units: readonly Unit[]): Reading {
  const reading: Reading = {
    variables: new Map(),
    aliases: new Map(),
    functions: new Set(),
    locals: new Map(),
    shapes: new Map(),
    refused: new Map(),
  };
  for (const unit of units)
    commandsOf(unit, (node, scope) => {
      if (node.Type === "FuncDecl") reading.functions.add(value(child(node, "Name")));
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
  for (let round = 0; ; round++) {
    if (round === 32) throw new Error("the start reader's writes did not settle in 32 rounds");
    let changed = false;
    for (const unit of units) {
      commandsOf(unit, (node, scope) => {
        if (writes(reading, unit, node, scope)) changed = true;
      });
      // A `-c` string's arguments are the words after its text.
      commandsOf(unit, (node, scope) => {
        if (node.Type !== "CallExpr") return;
        const string = commandString(nodes(node, "Args"));
        if (string === undefined || !string.own) return;
        const taint = clean();
        for (const word of string.args.slice(1))
          absorb(taint, taintOfWord(reading, unit, word, scope));
        if (
          absorb(
            taintOf(reading, `string ${unit.file}:${unit.line + lineOf(string.text) - 1}`),
            taint
          )
        )
          changed = true;
      });
    }
    if (!changed) return reading;
  }
}

type CommandReading = { names: string[]; refused: string[] };

/** One simple command, read: each secret-named setting its words give a process's arguments,
 *  directly or through a variable, and each word the reader cannot read, refused by name. */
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
  const channel =
    first === 0
      ? channelOf(args, literals, (array) => shapeOf(reading, array, scope))
      : new Set<number>();
  args.forEach((word, at) => {
    if (at < first || channel.has(at)) return;
    const source = sourceOf(unit.text, word);
    const each = texts(word);
    if (each === undefined)
      refused.push(`${command} ${source}: a word with more texts than this reader reads`);
    let built: "variable" | "other" | undefined;
    for (const text of each ?? []) {
      const found = settingsOf(text);
      names.push(...found.secrets);
      built ??= found.built;
    }
    if (built !== undefined)
      refused.push(
        `${command} ${source}: ${built === "variable" ? "a setting whose name is a variable, known only at run time" : "a setting whose name this reader does not read exactly"}`
      );
    for (const part of expansionsIn(word)) {
      if (part.Type === "CmdSubst" || part.Type === "ProcSubst") {
        const taint = clean();
        for (const inner of wordsOf(part)) absorb(taint, taintOfWord(reading, unit, inner, scope));
        for (const name of taint.names)
          names.push(`${name} (through ${sourceOf(unit.text, part)})`);
        if (taint.unread.size > 0)
          refused.push(
            `${JSON.stringify(sourceOf(unit.text, part))}: a substitution whose words come at run time, from ${[...taint.unread].join(" ")}`
          );
        continue;
      }
      const name = expanded(part, scope);
      const spliced = sourceOf(unit.text, part);
      if (name === null) continue;
      if (name === undefined) {
        refused.push(`"${spliced}": an expansion whose variable this reader cannot name`);
        continue;
      }
      const taint = taintOf(reading, name, scope);
      if (!tainted(taint)) continue;
      for (const secret of taint.names) names.push(`${secret} (through ${spliced})`);
      if (taint.unread.size > 0)
        refused.push(
          `"${spliced}": an array whose words come at run time, from ${[...taint.unread].join(" ")}`
        );
    }
  });
  return { names: [...new Set(names)], refused: [...new Set(refused)] };
}

/** The shape controls use the same reader as the file scan. */
function secretArgumentNames(text: string): string[] {
  const parsed = parseShellText(`start-settings-control:${text}`, text);
  if ("error" in parsed) throw new Error(parsed.error);
  const units = unitsOf([{ file: "line", text, tree: parsed.tree }]);
  const reading = readWrites(units);
  const names: string[] = [];
  for (const unit of units)
    commandsOf(unit, (node, scope) => {
      if (node.Type === "CallExpr") names.push(...readCommand(reading, unit, node, scope).names);
    });
  return [...new Set(names)];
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
  const files: { file: string; text: string; tree: ShellNode }[] = [];
  for (const path of scanned(tree)) {
    const parsed = parseShellFile(path);
    if ("error" in parsed)
      found.push({ at: relative(tree, path), reading: { names: [], refused: [parsed.error] } });
    else files.push({ file: relative(tree, path), text: parsed.text, tree: parsed.tree });
  }
  const units = unitsOf(files);
  const reading = readWrites(units);
  for (const [at, refused] of reading.refused) found.push({ at, reading: { names: [], refused } });
  for (const unit of units)
    commandsOf(unit, (node, scope) => {
      if (node.Type !== "CallExpr") return;
      found.push({
        at: `${unit.file}:${unit.line + lineOf(node)}`,
        reading: readCommand(reading, unit, node, scope),
      });
    });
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

/** Every word or write the reader cannot read, by file and line, never an implicit clean reading. */
function unreadableStarts(tree: string = repoRoot): string[] {
  return [
    ...new Set(
      scannedCommands(tree).flatMap(({ at, reading }) =>
        reading.refused.map((why) => `${at}: ${why}`)
      )
    ),
  ].sort();
}

/** Each secret-named setting the scan finds in a process's arguments, as `file:line: NAME`, once
 *  per name and line, whether it is written there or reaches it through a variable. */
function secretSettingsFound(tree: string = repoRoot): string[] {
  const found = new Set<string>();
  for (const { at, reading } of scannedCommands(tree))
    for (const name of reading.names) found.add(`${at}: ${name.split(" ")[0]}`);
  return [...found];
}

/** The heading of the doc's list of settings whose name matches secretName and whose value is no
 *  credential, each a table row `| \`file:line\` | \`NAME\` | reason |`. */
const noCredentialHeading = "Secret-named settings whose value is no credential";

/** The doc's no-credential list, as `file:line: NAME`. */
function noCredentialSettings(): string[] {
  const doc = readFileSync(
    join(repoRoot, "scripts", "e2e", "docs", "lib", "source-scan.md"),
    "utf8"
  );
  const section = doc.split(/^### /m).find((part) => part.startsWith(noCredentialHeading)) ?? "";
  return [...section.matchAll(/^\| `([^`]+:\d+)` \| `([A-Z_][A-Z0-9_]*)` \| \S/gm)].map(
    ([, at, name]) => `${at}: ${name}`
  );
}

/** A fresh tree for each control, laid out as the checkout is. A control written in the checkout
 *  is read by every scan of it that runs beside it on another worker, as a script of the tree: the
 *  rows above would report its planted leak or its refused source as real ones, or fail on a file
 *  removed between their listing and their read. A name of this run alone does not keep a
 *  directory scan from reading it. */
const controlTree = temporaryDirectories("start-settings-scan");

/** The checkout, as a script in scripts/e2e binds it. */
const bindRoot = 'root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)';

/** Writes `files`, each a path under a fresh tree and the text of a script, with the mark every
 *  plant carries, and runs `body` on that tree. A file directly in scripts/e2e is a script that
 *  runs, as the tree's are; any other is a library. */
function inTree(
  files: readonly { readonly path: string; readonly text: string }[],
  body: (tree: string) => void
): void {
  const tree = controlTree();
  mkdirSync(join(tree, "scripts", "e2e", "lib"), { recursive: true });
  for (const { path, text } of files) {
    mkdirSync(dirname(join(tree, path)), { recursive: true });
    // $bin is the controls' known command, not an unresolved setting source.
    // Keep the binding on the first body line so the file:line assertions do not move.
    writeFileSync(
      join(tree, path),
      `#!/usr/bin/env bash\nreadonly bin=/usr/bin/true; ${text}\n${controlPlantMark}\n`,
      {
        mode: /^scripts\/e2e\/[^/]+\.sh$/.test(path) ? 0o755 : 0o644,
      }
    );
  }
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
  test("no start writes a secret-named setting in the arguments it gives, but for the doc's no-credential list", () => {
    const listed = noCredentialSettings();
    expect(listed.length).toBeGreaterThan(0);
    expect(secretSettingsFound().sort()).toEqual([...listed].sort());
  });

  // Each refusal of the real tree is a named exception with the reason its words hold no
  // secret-named setting in a process's arguments, not a skip: a new refusal fails this row, and
  // so does an exception the tree no longer refuses. The scan reads every file as one namespace
  // (docs/lib/source-scan.md), so a variable or a function's arguments carry what any file writes
  // there; the groups below say where each unread word comes from.
  test("every start's settings can be read, but for the words named here", () => {
    const runTime = (at: string, word: string, ...from: string[]): string =>
      `${at}: ${word}: an array whose words come at run time, from ${from.join(" ")}`;
    const substitution = (at: string, word: string, ...from: string[]): string =>
      `${at}: ${word}: a substitution whose words come at run time, from ${from.join(" ")}`;
    const variableName = (at: string, command: string, word: string): string =>
      `${at}: ${command} ${word}: a setting whose name is a variable, known only at run time`;
    const unnamed = (at: string, word: string): string =>
      `${at}: ${word}: an expansion whose variable this reader cannot name`;
    const computedName = (at: string, word: string): string =>
      `${at}: ${word}: a declaration whose name this reader cannot read, of a tainted value`;
    const delivery = "scripts/e2e/envoy-session-delivery.sh";
    const probe = "scripts/e2e/leak-guard-image-probe.sh";
    const tree = "scripts/e2e/lib/process-tree.sh";
    const dsn = "scripts/e2e/lib/loopback-dsn.sh";
    const label = '"$name=$path"';
    const message = '"${input%%:*}=$value is not an executable file"';
    const naming = '"$name=$dir"';
    const identity = '"$dispatch_identity_audience=$dispatch_identity_principal=$token_file"';
    const issuer =
      '"${dispatch_identity_audience}=${dispatch_identity_principal}=${identity_token_file}"';
    const rum = '"$setting=${!setting}"';
    const rules = [
      '"$rules_var=$rule_file"',
      '"$rules_var=$missing_rule_file"',
      '"$rules_var=$unparseable_rule_file"',
    ];
    const exceptions: { why: string; refused: string[] }[] = [
      {
        why: "prebuilt_input's label is `NAME=path` (envoy-session-delivery.sh:385) for its refuse messages: the name of a variable that holds a build's path",
        refused: [390, 391, 393, 394, 395, 396, 397, 400, 401, 403].map((line) =>
          runTime(`${delivery}:${line}`, '"$label"', label)
        ),
      },
      {
        why: "messages to fail and note, whose `=` follows the name of a build input (DISPATCH_BIN, BASE_BIN, ISSUER_BIN) or of a prebuilt input's variable",
        refused: [
          variableName("scripts/e2e/dispatch-served-addresses.sh:141", "fail", message),
          variableName(
            `${delivery}:681`,
            "note",
            `"$1 is the caller's build, not built here: $2=$3, sha256 $4"`
          ),
        ],
      },
      {
        why: "the messages above reach every fail or refuse function's `$*`, and every variable named reason, through the one namespace; each is a message to the run's log",
        refused: [
          runTime(
            "scripts/e2e/forward-count.sh:107",
            '"${reason:-lib/operator-dispatch.ts failed}"',
            label,
            message
          ),
          runTime(
            "scripts/e2e/lib/install-key-file-model-route.sh:255",
            '"${reason:-$key_command exited $status and said nothing}"',
            label,
            message
          ),
          runTime("scripts/e2e/lib/install-model-gateway.sh:327", '"$reason"', label, message),
          runTime(
            "scripts/e2e/lib/install-model-gateway.sh:329",
            '"${reason:-$key_command exited $status and said nothing}"',
            label,
            message
          ),
          runTime("scripts/e2e/nats-callout-sessions.sh:236", '"$*"', message, label),
          runTime("scripts/e2e/tar-pin.sh:87", '"$*"', message, label),
        ],
      },
      {
        why: "the dev OIDC issuer's --token AUDIENCE=PRINCIPAL=TOKEN_FILE: an audience, a service-account name and the path the issuer writes its token to (lib/dispatch-identity.sh:25-26, :33); start_process runs its words as the command (lib/rig.sh:444)",
        refused: [
          variableName("scripts/e2e/lib/dispatch-identity.sh:37", "start_process", identity),
          variableName(`${delivery}:890`, "isolated_exec", issuer),
          runTime("scripts/e2e/lib/rig.sh:444", '"$@"', identity),
        ],
      },
      {
        why: "rum_env holds NAME=value for the five DISPATCH_RUM_* names the loop at envoy-session-delivery.sh:980 lists, DISPATCH_RUM_CLIENT_TOKEN among them; isolated_exec exports each word before its `--` (:591) and execs only the words after it (:593), the issuer's arguments above and held-port.py's",
        refused: [
          runTime(`${delivery}:984`, '"${rum_env[@]}"', rum),
          runTime(`${delivery}:593`, '"$@"', issuer, rum),
          computedName(`${delivery}:591`, '"${1?}"'),
        ],
      },
      {
        why: "push_env's unread words are the rule variable's name with three rule-file paths: rules_var holds LEGION_PRIVATE_NAME_RULES_FILE, a path's name",
        refused: [430, 431, 432, 433, 434, 435, 436, 437, 438].map((line) =>
          runTime(`${probe}:${line}`, '"${push_env[@]}"', ...rules)
        ),
      },
      {
        why: "jj's --named BRANCH=@-: a branch name and a revision",
        refused: [
          variableName(`${probe}:434`, "env", '"$4=@-"'),
          variableName(`${probe}:438`, "env", '"$4=@-"'),
          variableName(`${probe}:460`, "jj", '"$3=@-"'),
        ],
      },
      {
        why: "kubectl's label selector and map_yaml's label KEY=VALUE: the run's own label key (pack-memory-run, repository-cache-burst-run) and its value",
        refused: [
          variableName(
            "scripts/e2e/pack-memory-job.sh:407",
            "setsid",
            '"$run_label_key=$run_label"'
          ),
          variableName(
            "scripts/e2e/pack-memory-job.sh:413",
            "setsid",
            '"$run_label_key=$run_label"'
          ),
          variableName("scripts/e2e/pack-memory-job.sh:438", "map_yaml", '"$run_label_key=$1"'),
          variableName(
            "scripts/e2e/repository-cache-burst-job.sh:450",
            "setsid",
            '"$run_label_key=$run_label"'
          ),
          variableName(
            "scripts/e2e/repository-cache-burst-job.sh:456",
            "setsid",
            '"$run_label_key=$run_label"'
          ),
          variableName(
            "scripts/e2e/repository-cache-burst-job.sh:620",
            "map_yaml",
            '"$run_label_key=$1"'
          ),
        ],
      },
      {
        why: "procs_naming's grep patterns -e NAME=<run directory> (lib/process-tree.sh:516) name a run directory; the reader takes what a substitution's commands are given as what they print, so the pids, stat fields and start times read from grep's file names carry that text; ps -o FIELD= names a ps field",
        refused: [
          runTime(`${tree}:76`, '"$stat"', naming),
          runTime(`${tree}:80`, '"$1"', naming),
          runTime(`${tree}:80`, '"$3"', naming),
          variableName(`${tree}:80`, "ps", '"$3="'),
          substitution(`${tree}:94`, '"$(proc_stat_field \\"$1\\" 3 state)"', naming),
          runTime(`${tree}:94`, '"$1"', naming),
          runTime(`${tree}:95`, '"$1"', naming),
          runTime(`${tree}:99`, '"$stat"', naming),
          runTime(`${tree}:101`, '"${fields[0]}"', naming),
          runTime(`${tree}:384`, '"$dir"', naming),
          runTime(`${tree}:525`, '"${naming_patterns[@]}"', naming),
          runTime(`${tree}:526`, '"$naming"', naming),
          runTime(`${tree}:537`, '"$pid"', naming),
          runTime(`${tree}:538`, '"$pid"', naming),
          runTime(`${tree}:539`, '"$before"', naming),
          runTime(`${tree}:540`, '"$pid"', naming),
          substitution(`${tree}:541`, '"$(proc_start \\"$pid\\")"', naming),
          runTime(`${tree}:541`, '"$before"', naming),
          runTime(`${tree}:541`, '"$pid"', naming),
        ],
      },
      {
        why: "a tar pin's ARG values (TAR_VERSION and two SHA-256 digests) and the problems named with them, cut from its ARG NAME= lines",
        refused: [
          runTime(
            "scripts/e2e/lib/tar-pin-verdict.sh:84",
            '"${values[i]}"',
            '${line#"ARG ${names[i]}="}'
          ),
          runTime(
            "scripts/e2e/lib/tar-pin-verdict.sh:90",
            '"$problems"',
            '"; it holds ${counts[i]} ARG ${names[i]}= lines, where a pin holds one"',
            '${line#"ARG ${names[i]}="}'
          ),
        ],
      },
      {
        why: "indirect expansions of a variable the caller names: a port (dispatch-live-stop.sh:398), a pid (lib/rig.sh:202), `[`'s operand, a builtin's (multi-repo-acceptance.sh:145, nats-callout-sessions.sh:478), and the DSN a caller's variable holds, given to this file's functions (lib/loopback-dsn.sh:98, :142) or to psql as its connection string (:152), a DSN and no NAME= setting",
        refused: [
          unnamed("scripts/e2e/dispatch-live-stop.sh:398", '"${!2}"'),
          unnamed("scripts/e2e/lib/rig.sh:202", '"${!_pid_var}"'),
          unnamed("scripts/e2e/multi-repo-acceptance.sh:145", '"${!name:-}"'),
          unnamed("scripts/e2e/nats-callout-sessions.sh:478", '"${!required:-}"'),
          unnamed(`${dsn}:98`, '"${!2-}"'),
          unnamed(`${dsn}:142`, '"${!2-}"'),
          unnamed(`${dsn}:152`, '"${!1}"'),
        ],
      },
      {
        why: "_loopback_dsn exports the DSN under the name its caller gives, for python3's environment (lib/loopback-dsn.sh:214), and assigns python3's answer to the variable its caller names (:216)",
        refused: [
          computedName(`${dsn}:214`, '"$_name=$_dsn"'),
          `${dsn}:216: printf -v "$_answer_var": a write whose target name this reader cannot read, of a tainted value`,
        ],
      },
      {
        why: "an eval: lib/arg-max-force.sh's old start form it must see fail, and plan-pointer-drive.sh's recorded arguments (the source scan's row below)",
        refused: [
          'scripts/e2e/lib/arg-max-force.sh:63: eval "$old": eval runs text this reader does not read',
          'scripts/e2e/plan-pointer-drive.sh:288: eval "args=( $(cat "$dir/arg.txt") )": eval runs text this reader does not read',
        ],
      },
      {
        why: "kept is a nameref to head_dirs or base_dirs (plan-pointer-drive.sh:551), the run's kept directories",
        refused: [runTime("scripts/e2e/plan-pointer-drive.sh:554", '"${kept[@]}"', "$kept")],
      },
    ];
    expect(exceptions.every(({ why }) => why.length > 0)).toBe(true);
    expect(unreadableStarts()).toEqual(exceptions.flatMap(({ refused }) => refused).sort());
  });

  // One script runs text no reading of this tree can know, by design: plan-pointer-drive.sh reads a
  // stand-in's recorded arguments back with eval. The scan refuses that eval by name, and that
  // refusal, exactly as the scan writes it, is all it may refuse: a new refusal anywhere, in that
  // script too, fails this row, and so does this one once it no longer occurs. (lib/arg-max-force.sh
  // also runs an eval, in a function no script of scripts/e2e calls, which the walk never reaches.)
  test("every library a script of scripts/e2e sources can be read, but for the one eval named here", () => {
    expect(unreadable()).toEqual([
      'scripts/e2e/plan-pointer-drive.sh:288: eval "args=( $(cat "$dir/arg.txt") )": eval runs text this scan does not parse, which may source a library',
    ]);
  });

  // The first direction: a library sourced by a path the scan resolves is read, so a start that
  // leaks inside it is named.
  test("a start in a sourced library of another package is scanned and named", () => {
    inTree(
      [
        {
          path: "packages/envoy/scripts/lib/pg-url.sh",
          text: 'start_process dispatch env -i PATH="$PATH" DATABASE_URL="$url" "$bin"',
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
      text: 'start_process dispatch env -i PATH="$PATH" DATABASE_URL="$url" "$bin"',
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
          text: 'start_process dispatch env -i PATH="$PATH" DATABASE_URL="$url" "$bin"',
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

  // The scan reads what it is pointed at: each shape it must find, and the ones it must leave
  // alone, through the same function the scan uses.
  test("control: the scan finds each shape that writes one, and reads the rest as none", () => {
    expect(
      [
        'start_process dispatch env -i PATH="$PATH" DATABASE_URL="$url" "$bin"',
        'start_held dispatch port DISPATCH_LISTEN_FD -- env -i DISPATCH_AGENT_TOKEN="$t" "$bin"',
        'start_kept dispatch keeper DISPATCH_LISTEN_FD -- env -i DISPATCH_SIGNING_KEY="$k" "$bin"',
        'python3 "$held_port" exec --fd-env LISTEN_FD -- "$settings" ANTHROPIC_API_KEY="$k" "$b"',
        'env -i PATH="$PATH" DISPATCH_TOKEN="$(cat "$f")" "$cli"',
        // docker hands -e's value to the container, and holds it in its own arguments until then.
        'docker run -d --name "$pg" -e POSTGRES_USER=legion -e POSTGRES_PASSWORD="$(cat "$work/pw")" "$image"',
        'docker run -d --env DATABASE_URL="$url" "$image"',
        'docker create --env=DISPATCH_TOKEN="$token" "$image"',
        // After a wrapper's first standalone --, a --setting is the service's own argument.
        'start_held dispatch port DISPATCH_LISTEN_FD -- "$bin" --setting DATABASE_URL="$url"',
        // A --pass that gives a value hands it to held-port.py as its own argument.
        'python3 "$held_port" exec --fd-env LISTEN_FD --pass DISPATCH_TOKEN="$t" -- "$bin"',
        // env without -i keeps the rest of its environment and takes each setting as its argument.
        'env DISPATCH_TEST_DATABASE_URL="$dsn" TMPDIR="$work/tmp" go test ./cmd/dispatch',
        // env takes its settings after its options, whichever they are.
        'env -u X DATABASE_URL="$u" cmd',
        'env -C "$d" DISPATCH_TOKEN="$t" "$bin"',
        'env - DATABASE_URL="$u" "$bin"',
        // A value is read as the shell reads its word: a quoted blank, an escaped blank and a quote
        // before the name each keep the value whole.
        'env -i PATH="$PATH" DISPATCH_TOKEN="Bearer $t" "$bin"',
        'env DISPATCH_TOKEN=a\\ $t "$bin"',
        'start_process svc env -i DATABASE_URL=x\\ $u "$bin"',
        'env "DISPATCH_TOKEN=a $t" "$bin"',
      ].map((line) => secretArgumentNames(line))
    ).toEqual([
      ["DATABASE_URL"],
      ["DISPATCH_AGENT_TOKEN"],
      ["DISPATCH_SIGNING_KEY"],
      ["ANTHROPIC_API_KEY"],
      ["DISPATCH_TOKEN"],
      ["POSTGRES_PASSWORD"],
      ["DATABASE_URL"],
      ["DISPATCH_TOKEN"],
      ["DATABASE_URL"],
      ["DISPATCH_TOKEN"],
      ["DISPATCH_TEST_DATABASE_URL"],
      ["DATABASE_URL"],
      ["DISPATCH_TOKEN"],
      ["DATABASE_URL"],
      ["DISPATCH_TOKEN"],
      ["DISPATCH_TOKEN"],
      ["DATABASE_URL"],
      ["DISPATCH_TOKEN"],
    ]);
    expect(
      [
        // A --setting among the wrapper's own options: its value goes through the environment, and
        // held-port.py's --pass carries the name alone.
        'start_held dispatch port DISPATCH_LISTEN_FD --setting DATABASE_URL="$url" -- "$bin"',
        // The name alone, which held-port.py hands on from its own environment.
        'python3 "$held_port" exec --fd-env LISTEN_FD --pass DATABASE_URL -- "$bin"',
        // An env setting whose name is no secret's.
        'env LC_ALL=C sort "$file"',
        // A value written whole in the script, which the repository holds already.
        'env JJ_RANDOMNESS_SEED=100 "$jj" op log',
        // A path to a credential, not the credential.
        'env -i PATH="$PATH" ENVOY_TOKEN_FILE="$work/envoy-token" "$bin"',
        // A comment naming the shape.
        '# start_process dispatch env -i DATABASE_URL="$url" "$bin"',
        // The name alone, whose value docker reads from its own environment.
        'POSTGRES_PASSWORD="$(cat "$work/pw")" docker run -d -e POSTGRES_PASSWORD "$image"',
        // A value written whole in the script, which the repository holds already.
        'docker run -d -e POSTGRES_PASSWORD=legion "$image"',
        // A value given to the container's command, not to docker's -e.
        'docker run --rm "$image" sh -c "echo $HOME"',
      ].map((line) => secretArgumentNames(line))
    ).toEqual([[], [], [], [], [], [], [], [], []]);
  });

  // A --setting an array holds is decided where the array is spliced, as one written on the line
  // is, at every splice of the start: among a wrapper's own options its value goes through the
  // environment, and after the wrapper's first standalone -- it is the service's own argument. An
  // array no scanned file writes carries nothing (the doc's limit), so its splice is clean.
  test("control: a --setting array spliced after a wrapper's -- is named, and one spliced among its options is not", () => {
    inTree(
      [
        {
          path: "scripts/e2e/setting-array.sh",
          text: [
            'settings=(--setting DATABASE_URL="$url")',
            'start_held svc port LISTEN_FD -- "$bin" "${settings[@]}"',
            'start_held svc port LISTEN_FD "${settings[@]}" -- "$bin"',
            'start_held svc port LISTEN_FD "${settings[@]}" -- "$bin" "${settings[@]}"',
            'start_held svc port LISTEN_FD -- "$bin" "${unknown[@]}"',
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
            'env -i "${copied[@]}" "$bin"',
            "made=($(cmd))",
            'env -i "${made[@]}" "$bin"',
            "read_in=()",
            'mapfile -t read_in <"$f"',
            'env -i "${read_in[@]}" "$bin"',
            'blind=("${unknown[@]}")',
            'env -i "${blind[@]}" "$bin"',
            "filled=($(printf '%s' \"DATABASE_URL=$u\"))",
            'env -i "${filled[@]}" "$bin"',
            "mapfile -t from_input < <(printf '%s\\n' \"DATABASE_URL=$u\")",
            'env -i "${from_input[@]}" "$bin"',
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
            'env "${settings[@]}" "$bin"',
            'env -u HOME "${unknown[@]}" "$bin"',
            'env $words "$bin"',
            'env JJ_RANDOMNESS_SEED=100 ${limit:+"DISPATCH_TOKEN=$t"} "$bin"',
            'fill=("DATABASE_URL=$u")',
            'env -u HOME "${fill[@]}" "$bin"',
            'split="DISPATCH_TOKEN=$t"',
            'env $split "$bin"',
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
            'env -i "$name=$value" "$bin"',
            'env "${name}=$value" "$bin"',
            'env "$name=$value" "${other}=$value" ${set:+"DISPATCH_TOKEN=$token"} "$bin"',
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

  // A quoted scalar is a command only when its binding proves a complete literal command.
  test("control: env keeps a quoted variable command after its settings or on its own", () => {
    inTree(
      [
        {
          path: "scripts/e2e/variable-command.sh",
          text: ['env -i PATH="$PATH" "$bin"', 'env "$bin"'].join("\n"),
        },
      ],
      (tree) => {
        expect(startsWithSecretArguments(tree)).toEqual([]);
        expect(unreadableStarts(tree)).toEqual([]);
      }
    );
  });

  // A --setting among a wrapper's own options gives its value through the environment, even
  // where its name is a variable.
  test("control: a wrapper's own --setting whose name is a variable is not refused", () => {
    inTree(
      [
        {
          path: "scripts/e2e/variable-setting.sh",
          text: [
            'start_held svc port LISTEN_FD --setting "$n=$v" -- "$bin"',
            'start_kept svc keeper LISTEN_FD --setting "${n}=$v" -- "$bin"',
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
        {
          path: "scripts/e2e/spliced.sh",
          text: [
            'settings=(PATH="$PATH"',
            '  DATABASE_URL="$url")',
            'start_process svc env -i "${settings[@]}" "$bin"',
            'held=(--setting PATH="$PATH" --setting DISPATCH_TOKEN="$token")',
            'start_held svc port LISTEN_FD "${held[@]}" -- "$bin"',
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

// One planted tree per refusal class, with every finding and every refused word named: a
// secret-named setting written in any command's arguments, glued options among them, one that a
// write carries to its splice, and a form the reader cannot read. The round-four forms follow,
// each read exactly or refused by name.
describe("default-deny start settings controls", () => {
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
  }[] = [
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
      lines: [
        `docker run -e${secret}="$t" image`,
        `start_held svc port FD --env=${secret}="$t" -- true`,
      ],
      names: [`2: ${secret}`, `3: ${secret}`],
      refused: [],
    },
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
        // Round six's writers: a loop variable, a nameref's declared name, a trap's text, a
        // mapfile callback, a variable's own value under :-, and an ANSI-C quoted target.
        `for settings in "${secret}=$t"; do env "\${settings[@]}" true; done`,
        `other=("${secret}=$t")`,
        'g() { local -n named=other; env "${named[@]}" true; }',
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
      // Round six's three false cleans: bash reads a quoted declaration's NAME=… as an
      // assignment, `command -p` still runs printf, and -v glued to an expansion still names a
      // target; a declaration option the reader cannot read may be -n.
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
      title: "names in quoted pieces are read as the shell joins them",
      lines: [
        'env "DATABASE_URL"="$u" "$bin"',
        "env 'DISPATCH_TOKEN'=\"$t\" cmd",
        'env DATABASE_"URL"="$u" "$bin"',
      ],
      names: ["2: DATABASE_URL", "3: DISPATCH_TOKEN", "4: DATABASE_URL"],
      refused: [],
    },
    {
      title: "expansion-built names are refused and later settings are still read",
      lines: [
        'env -i "${prefix}_TOKEN=$t" "$bin"',
        'env "DISPATCH_${kind}=$t" "$bin"',
        'env "${name:-DISPATCH_TOKEN}=$t" "$bin"',
        'env "$(printf TOKEN)=$t" "$bin"',
        'arr=("${prefix}_TOKEN=$t")',
        'env -i "${arr[@]}" "$bin"',
        'env "${p}_X=1" ${set:+"DISPATCH_TOKEN=$t"} "$bin"',
        'env ${set:+"DISPATCH_TOKEN=$t"} "${p}_X=1" "$bin"',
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
      title: "env string-splitting options are read as the words they split",
      lines: [
        'x="DISPATCH_TOKEN=$t cmd"',
        'env -S "$x"',
        'env -S"DISPATCH_TOKEN=$t cmd"',
        'env --split-string="DISPATCH_TOKEN=$t cmd"',
      ],
      names: ["3: DISPATCH_TOKEN (through $x)", "4: SDISPATCH_TOKEN", "5: DISPATCH_TOKEN"],
      refused: [],
    },
    {
      title: "glued docker and helper setting options are never read as clean",
      lines: [
        'docker run -eDATABASE_URL="$u" "$image"',
        'docker run -de DATABASE_URL="$u" "$image"',
        'start_held svc port FD --env=DATABASE_URL="$u" -- "$bin"',
        'docker create --env=DISPATCH_TOKEN="$t" "$image"',
      ],
      names: ["2: DATABASE_URL", "3: DATABASE_URL", "4: DATABASE_URL", "5: DISPATCH_TOKEN"],
      refused: [],
    },
    {
      title: "clustered builtin options and nested element indices are read as their fills",
      lines: [
        "a=()",
        'read -aa <<<"DATABASE_URL=$u"',
        'env -i "${a[@]}" "$bin"',
        "r=()",
        'read -ar a <<<"DATABASE_URL=$u"',
        'env -i "${r[@]}" "$bin"',
        "m=()",
        "mapfile -td '' m < <(printf '%s\\0' \"DATABASE_URL=$u\")",
        'env -i "${m[@]}" "$bin"',
        "e=()",
        'e[${#e[@]}]="DATABASE_URL=$u"',
        'env -i "${e[@]}" "$bin"',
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
        'env -i "${a[@]}" "$bin"',
        "flags=-td",
        "mapfile \"$flags\" '' a < <(printf '%s\\0' \"DATABASE_URL=$u\")",
        'env -i "${a[@]}" "$bin"',
      ],
      names: [],
      refused: [`4: read "$flags": ${computedWrite}`, `7: mapfile "$flags" '' a: ${computedWrite}`],
    },
    {
      title: "splice operators are read through the array they splice, directly and through a copy",
      lines: [
        'a=(DATABASE_URL="$u")',
        'env -i "${a[@]:0}" "$bin"',
        'env -i "${a[@]:-}" "$bin"',
        'env -i "${a[@]@Q}" "$bin"',
        'x=("${a[@]:1}")',
        'env -i "${x[@]}" "$bin"',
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
        'env -i "${a[@]}" "$bin"',
        'set -- "DISPATCH_TOKEN=$t"',
        'env -i "$@" "$bin"',
        'b=("$@")',
        'env -i "${b[@]}" "$bin"',
      ],
      names: [
        "4: DISPATCH_TOKEN (through ${a[@]})",
        "5: DISPATCH_TOKEN",
        "6: DISPATCH_TOKEN (through $@)",
        "8: DISPATCH_TOKEN (through ${b[@]})",
      ],
      refused: [],
    },
  ];
  for (const control of cases) {
    test(`control: ${control.title}`, () => {
      const path = "scripts/e2e/refusal-class.sh";
      const at = (each: string): string => `${path}:${each}`;
      inTree([{ path, text: control.lines.join("\n") }], (tree) => {
        expect(unreadable(tree)).toEqual((control.scanRefused ?? []).map(at));
        expect([...startsWithSecretArguments(tree)].sort()).toEqual(control.names.map(at).sort());
        expect(unreadableStarts(tree)).toEqual(control.refused.map(at).sort());
      });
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
      lines.push(`env "\${${name}[@]}" "$bin"`);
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
        {
          path: "scripts/e2e/flags-position.sh",
          text: [
            'setting_flags PATH="$PATH"',
            'test -n "$x" && setting_flags DATABASE_URL="$u"',
            'start_held svc port FD -- "$bin" "${setting_flags[@]}"',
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

  test("control: literal settings and a quoted variable command still read as clean", () => {
    inTree(
      [
        {
          path: "scripts/e2e/clean-literals.sh",
          text: [
            // The name is joined so that this file holds no line shaped like a credential assignment.
            `settings=(PATH="$PATH" LC_ALL=C ${["DISPATCH", "TOKEN"].join("_")}=already-in-the-script)`,
            'env -i "${settings[@]}" "$bin"',
            'env -i PATH="$PATH" LC_ALL=C "$bin"',
            'env "$bin"',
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
          text: ["cat <<'SCRIPT'", 'env DISPATCH_TOKEN="$t" "$bin"', "SCRIPT"].join("\n"),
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
    const forms: { lines: string[]; names: string[]; refused: string[] }[] = [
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
      },
      {
        lines: ["readonly command=/usr/bin/true", 'env "$command"', "env /usr/bin/true"],
        names: [],
        refused: [],
      },
    ];
    for (const { lines, names, refused } of forms) {
      const path = "scripts/e2e/unread-env-command.sh";
      inTree([{ path, text: lines.join("\n") }], (tree) => {
        expect(unreadable(tree)).toEqual([]);
        expect(startsWithSecretArguments(tree)).toEqual(names.map((each) => `${path}:${each}`));
        expect(unreadableStarts(tree)).toEqual(refused.map((each) => `${path}:${each}`));
      });
    }
  });

  test("control: Docker's options and a wrapper's are read from the whole word", () => {
    const forms: { lines: string[]; names: string[] }[] = [
      {
        lines: [`payload="${secret}=$token"`, `docker run -e"${secret}=$token" image`],
        names: [`3: ${secret}`],
      },
      {
        lines: [`payload="${secret}=$token"`, `docker run -de'${secret}'="$token" image`],
        names: [`3: ${secret}`],
      },
      {
        lines: [`payload="${secret}=$token"`, 'docker run -e"$payload" image'],
        names: [`3: ${secret} (through $payload)`],
      },
      {
        lines: [`payload="${secret}=$token true"`, 'env ""-S "$payload"'],
        names: [`3: ${secret} (through $payload)`],
      },
      {
        lines: [`payload="${secret}=$token"`, 'start_held svc port FD --e"nv=$payload" -- true'],
        names: [`3: ${secret} (through $payload)`],
      },
      { lines: ["docker run -e 'PATH' --env 'LC_ALL=C' image"], names: [] },
    ];
    for (const { lines, names } of forms) {
      const path = "scripts/e2e/attached-docker-setting.sh";
      inTree([{ path, text: lines.join("\n") }], (tree) => {
        expect(unreadable(tree)).toEqual([]);
        expect(startsWithSecretArguments(tree)).toEqual(names.map((each) => `${path}:${each}`));
        expect(unreadableStarts(tree)).toEqual([]);
      });
    }
  });

  // Docker's global options are no grammar the reader needs: every word of the command is read.
  test("control: a setting after any Docker global option is named", () => {
    for (const prefix of [
      "--unread-prefix argument",
      "--host endpoint",
      "-H endpoint",
      "--context context",
    ]) {
      const path = "scripts/e2e/docker-prefix.sh";
      inTree(
        [
          {
            path,
            text: `docker ${prefix} run -e ${secret}="$token" image\ndocker ${prefix} create -e LC_ALL=C image`,
          },
        ],
        (tree) => {
          expect(startsWithSecretArguments(tree)).toEqual([`${path}:2: ${secret}`]);
          expect(unreadableStarts(tree)).toEqual([]);
        }
      );
    }
  });

  // The array's name is built at run time, so the reader cannot follow the write: it refuses the
  // writer by name where the value carries a secret-named setting.
  test("control: a writer whose target name is computed is refused by name", () => {
    const path = "scripts/e2e/computed-writer.sh";
    const forms: { form: string; refused: string }[] = [
      {
        form: `printf -v "$target[0]" '%s' "${secret}=$token"`,
        refused:
          'printf -v "$target[0]": a write whose target name this reader cannot read, of a tainted value',
      },
      {
        form: `read -ra "$target" <<<"${secret}=$token"`,
        refused:
          'read "$target": a write whose target name this reader cannot read, of a tainted value',
      },
      {
        form: `mapfile -t "$target" < <(printf '%s\\n' "${secret}=$token")`,
        refused:
          'mapfile -t "$target": a write whose target name this reader cannot read, of a tainted value',
      },
      {
        form: `declare -n ref=$target; ref+=("${secret}=$token")`,
        refused:
          "ref: a write through a nameref whose target this reader cannot name, of a tainted value",
      },
      {
        form: `eval "$target+=(${secret}=\\$token)"`,
        refused: `eval "$target+=(${secret}=\\$token)": eval runs text this reader does not read`,
      },
    ];
    for (const { form, refused } of forms) {
      inTree(
        [
          {
            path,
            text: [
              "settings=()",
              "a=sett",
              "b=ings",
              "target=$a$b",
              form,
              'env "${settings[@]}" true',
            ].join("\n"),
          },
        ],
        (tree) => {
          // The source scan refuses an eval of its own as well.
          expect(unreadable(tree)).toEqual(
            form.startsWith("eval")
              ? [
                  `${path}:6: ${form}: eval runs text this scan does not parse, which may source a library`,
                ]
              : []
          );
          expect(startsWithSecretArguments(tree)).toEqual([]);
          expect(unreadableStarts(tree)).toEqual([`${path}:6: ${refused}`]);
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
