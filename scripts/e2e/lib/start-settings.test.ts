import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { spawnSync } from "node:child_process";
import {
  chmodSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  realpathSync,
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

const shfmtHome = temporaryDirectory("source-scan-shfmt");
beforeAll(() => fetchShfmtIn(shfmtHome));
afterAll(() => fetchShfmtIn(undefined));

const repoRoot = join(import.meta.dir, "..", "..", "..");
const sentinel = "not-a-secret-7Qp2xV9mKd4LsTw8";
const databaseEntry = `DATABASE_URL=postgres://dispatch:${sentinel}@127.0.0.1:5999/dispatch`;

function recorder(bin: string, name: string, real: string, record: string): void {
  const path = join(bin, name);
  writeFileSync(
    path,
    `#!/bin/bash\ncat "/proc/$$/cmdline" >>${JSON.stringify(record)}\nprintf '\\n' >>${JSON.stringify(record)}\nexec -a "$0" ${JSON.stringify(real)} "$@"\n`
  );
  chmodSync(path, 0o755);
}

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

const realPython = hostTool("python3");
const realEnv = hostTool("env");

const driveDirs = temporaryDirectories("start-settings-drive");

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
# before an exec can be read while that exec's environment still reads empty. It waits in bash's
# own read, on a FIFO it holds open at both ends, for at most 600 s. It takes the descriptor from
# the held start and never binds a port itself.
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
  } catch {}
  const live = Number.isFinite(pid) && pid > 0 ? cmdlines(pid) : [];
  let environ: string[] = [];
  try {
    if (pid > 0)
      environ = readFileSync(`/proc/${pid}/environ`, "utf8")
        .split("\0")
        .filter((entry) => entry !== "");
  } catch {}
  const recorded = readFileSync(record, "utf8")
    .split("\n")
    .map((line) => line.replaceAll("\0", " "))
    .filter((line) => line !== "");
  try {
    if (pid > 0) process.kill(pid, "SIGKILL");
  } catch {}
  spawnSync("pkill", ["-f", dir], { timeout: 10_000 });
  return { argv: [...recorded, ...live], environ, out };
}

const host = hostGate({
  programs: ["bash", "python3", "env", "sleep", "mkfifo"],
  reason:
    process.platform === "linux"
      ? ""
      : `They read /proc, which this host's ${process.platform} does not have; they run on linux.`,
});

host.describe("a setting an e2e script gives a service is in no process's arguments", () => {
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

const channels: Readonly<Record<string, string>> = {
  setting_flags: "scripts/e2e/lib/rig.sh",
  start_with_settings: "scripts/e2e/lib/rig.sh",
  start_held: "scripts/e2e/lib/rig.sh",
  start_kept: "scripts/e2e/lib/rig.sh",
  exec_with_env: "packages/envoy/scripts/lib/exec-env.sh",
  isolated_exec: "scripts/e2e/envoy-session-delivery.sh",
  isolated: "scripts/e2e/nats-callout-sessions.sh",
};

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

function oneWord(word: ShellNode): boolean {
  const found = tokens(word);
  if (found.some((token) => "expansion" in token && !token.quoted)) return false;
  if (expansionsIn(word).some(manyWords)) return false;
  if (found.some((token) => "char" in token && !token.quoted && /[*?[]/.test(token.char)))
    return false;
  return braces(found)?.length === 1;
}

function manyWords(part: ShellNode): boolean {
  if (part.Type !== "ParamExp" || part.Length) return false;
  const name = value(child(part, "Param"));
  const index = literalWord(child(part, "Index"));
  if (part.Names !== undefined) return part.Names === "@";
  if (part.Excl) return index === undefined ? name !== "#" : index !== "*";
  return name === "@" || index === "@";
}

const settingsShape = 1;
const pairsShape = 2;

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

function mayBeDashes(word: ShellNode): boolean {
  for (const token of tokens(word)) {
    if ("expansion" in token) return true;
    if (token.char !== "-") return false;
  }
  return literalWord(word) === "--";
}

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

type Token =
  | { readonly char: string; readonly quoted: boolean }
  | { readonly expansion: ShellNode; readonly quoted: boolean };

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

const mostTexts = 64;
const bare = (token: Token | undefined, char: string): boolean =>
  token !== undefined && "char" in token && !token.quoted && token.char === char;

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

function holdsEquals(word: ShellNode): boolean {
  return tokens(word).some((token) => {
    if ("char" in token) return token.char === "=";
    const alternate = child(child(token.expansion, "Exp"), "Word");
    return alternate !== undefined && holdsEquals(alternate);
  });
}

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

function literalWord(word: ShellNode | undefined): string | undefined {
  if (word === undefined) return undefined;
  const found = tokens(word);
  return found.every((token) => "char" in token)
    ? found.map((token) => ("char" in token ? token.char : "")).join("")
    : undefined;
}

const identifierChar = (token: Token | undefined): boolean =>
  token !== undefined && "char" in token && /[A-Za-z0-9_]/.test(token.char);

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

const shells = /^(?:.*\/)?(?:bash|sh|dash|zsh|ksh|mksh)$/;
const runsText = (name: string): boolean =>
  shells.test(name) || ["eval", "trap", "mapfile", "readarray", "xargs"].includes(name);

interface Unit {
  file: string;
  text: Buffer;
  tree: ShellNode;
  line: number;
  scope: string;
}

type Input = { readonly redirects?: ShellNode; readonly pipe?: ShellNode };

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

interface Reading {
  variables: Map<string, Taint>;
  aliases: Map<string, string | undefined>;
  functions: Map<string, string[]>;
  locals: Map<string, Set<string>>;
  shapes: Map<string, number>;
  calls: Map<string, (string | undefined)[][]>;
  moved: Set<string>;
  mentioned: Set<string>;
  refused: Map<string, string[]>;
}

function shapeOf(reading: Reading, array: string, scope: string): number {
  const key = resolved(reading, array, scope);
  return key === undefined ? 0 : (reading.shapes.get(key) ?? 0);
}

function citedChannel(reading: Reading, command: string): boolean {
  const files = reading.functions.get(command);
  return files?.length === 1 && files[0] === channels[command];
}

function literalSetting(word: ShellNode): boolean {
  return /^[A-Za-z_][A-Za-z0-9_]*=/.test(leadingText(word)) && oneWord(word);
}

function keyOf(reading: Reading, name: string, scope: string): string {
  return reading.locals.get(scope)?.has(name) ? `${scope}:${name}` : name;
}

function resolved(reading: Reading, name: string, scope: string): string | undefined {
  let target: string | undefined = / /.test(name) ? name : keyOf(reading, name, scope);
  for (let hops = 0; hops < 8 && target !== undefined && reading.aliases.has(target); hops++)
    target = reading.aliases.get(target);
  return target;
}

function taintOf(reading: Reading, name: string, scope = ""): Taint {
  const target = resolved(reading, name, scope);
  if (target === undefined) return { ...clean(), unread: new Set([`$${name}`]) };
  const known = reading.variables.get(target);
  if (known !== undefined) return known;
  const found = clean();
  reading.variables.set(target, found);
  return found;
}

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

interface WordReading {
  found: { name: string; through?: string }[];
  cased: string[];
  tails: string[];
  unread: { text: string; why: string; whole?: boolean; from?: string[] }[];
  runs: boolean;
}

function readsOf(reading: Reading, part: ShellNode, scope: string): string[] | null | undefined {
  const name = expanded(part, scope);
  if (name === null) return null;
  if (name === scope) return positionsRead(reading, part, scope) ?? [name];
  if (name !== undefined) return [name];
  return part.Excl && child(part, "Index") === undefined
    ? namedByCalls(reading, value(child(part, "Param")), scope)
    : undefined;
}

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

function namedByCalls(reading: Reading, position: string, scope: string): string[] | undefined {
  if (!/^[1-9]\d*$/.test(position)) return undefined;
  if (!scope.startsWith("function ") || reading.moved.has(scope)) return undefined;
  const name = scope.slice("function ".length);
  const calls = reading.calls.get(name) ?? [];
  if (calls.length === 0 || reading.mentioned.has(name)) return undefined;
  const names = new Set<string>();
  for (const call of calls) {
    const named = call[Number(position) - 1];
    if (named === undefined) return undefined;
    names.add(named);
  }
  return [...names];
}

function taintOfNames(reading: Reading, names: readonly string[], scope: string): Taint {
  if (names.length === 1) return taintOf(reading, names[0] as string, scope);
  const taint = clean();
  for (const name of names) absorb(taint, taintOf(reading, name, scope));
  return taint;
}

function taintAt(reading: Reading, token: Token | undefined, scope: string): Taint | undefined {
  if (token === undefined || !("expansion" in token)) return undefined;
  const names = readsOf(reading, token.expansion, scope);
  return names ? taintOfNames(reading, names, scope) : undefined;
}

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

function expansionsIn(word: ShellNode): ShellNode[] {
  return nodes(word, "Parts").flatMap((part): ShellNode[] => {
    if (part.Type === "Lit" || part.Type === "SglQuoted") return [];
    if (part.Type === "DblQuoted") return expansionsIn(part);
    const alternate = child(child(part, "Exp"), "Word");
    return [part, ...(alternate === undefined ? [] : expansionsIn(alternate))];
  });
}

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

const declaredAssignment = /^([A-Za-z_][A-Za-z0-9_]*)(?:\[[^\]]*\])?\+?=/;

function leadingText(word: ShellNode): string {
  let lead = "";
  for (const token of tokens(word)) {
    if ("expansion" in token) break;
    lead += token.char;
  }
  return lead;
}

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

type Program =
  | { kind: "string"; command: string; text: ShellNode; args: readonly ShellNode[]; own: boolean }
  | { kind: "stdin"; command: string }
  | { kind: "xargs" }
  | { kind: "split"; command: string }
  | { kind: "word"; word: ShellNode };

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
  for (let at = first + 1; at < args.length; at++)
    if (
      !candidates.includes(at) &&
      shells.test((literals[at] ?? "").replace(/^.*\//, "")) &&
      /^-[A-Za-z]*c/.test(literals[at + 1] ?? "")
    )
      shellAt(at);
  return found;
}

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
      write(name, taintOfArray(reading, unit, words, scope), shapeOfWords(words));
    const scalar = child(assignment, "Value");
    if (scalar !== undefined) write(name, taintOfWord(reading, unit, scalar, scope));
  };
  if (node.Type === "CallExpr") for (const assignment of nodes(node, "Assigns")) assign(assignment);
  if (node.Type === "DeclClause") {
    const flags = nodes(node, "Args").flatMap((arg) =>
      arg.Name === undefined ? [literalWord(child(arg, "Value")) ?? ""] : []
    );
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
    const taint = clean();
    let placed = true;
    rest.forEach((word, index) => {
      if (!oneWord(word)) placed = false;
      if (channel.has(index + 1)) return;
      const own = taintOfWord(reading, unit, word, scope);
      absorb(taint, own);
      write(`function ${name}#${placed ? index + 1 : "*"}`, own);
    });
    write(`function ${name}`, taint);
    write(`stdin function ${name}`, inputOf(reading, unit, node, scope, input));
  }
  return changed;
}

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
        });
      }
    });
  }
  return units;
}

function readWrites(units: readonly Unit[]): Reading {
  const reading: Reading = {
    variables: new Map(),
    aliases: new Map(),
    functions: new Map(),
    locals: new Map(),
    shapes: new Map(),
    calls: new Map(),
    moved: new Set(),
    mentioned: new Set(),
    refused: new Map(),
  };
  for (const unit of units) {
    const commandWords = new Set<ShellNode>();
    commandsOf(unit, (node, scope) => {
      if (node.Type === "FuncDecl") {
        const name = value(child(node, "Name"));
        reading.functions.set(name, [...(reading.functions.get(name) ?? []), unit.file]);
      }
      const call = "Cmd" in node ? child(node, "Cmd") : undefined;
      if (call?.Type === "CallExpr") {
        const args = nodes(call, "Args");
        const literals = args.map(literalWord);
        if (args[0] !== undefined) commandWords.add(args[0]);
        const command = literals[0];
        if (command !== undefined) {
          let placed = true;
          const named = args.slice(1).map((word, at) => {
            const literal = placed ? literals[at + 1] : undefined;
            if (!oneWord(word)) placed = false;
            return literal !== undefined && /^[A-Za-z_]\w*$/.test(literal) ? literal : undefined;
          });
          reading.calls.set(command, [...(reading.calls.get(command) ?? []), named]);
        }
        const first = commandAt(literals);
        const runs = first === undefined ? undefined : literals[first];
        const rest = first === undefined ? [] : literals.slice(first + 1);
        let sets = false;
        for (let at = 0; at < rest.length && !sets; at++) {
          const word = rest[at];
          if (word === undefined || word === "-" || word === "--" || !/^[-+]/.test(word))
            sets = true;
          else if (/^[-+]o$/.test(word)) at++;
        }
        if (scope.startsWith("function ") && (runs === "shift" || (runs === "set" && sets)))
          reading.moved.add(scope);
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
  for (let round = 0; ; round++) {
    if (round === 32) throw new Error("the start reader's writes did not settle in 32 rounds");
    let changed = false;
    for (const unit of units)
      commandsOf(unit, (node, scope, input) => {
        if (writes(reading, unit, node, scope, input)) changed = true;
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
      if (taintOfWord(reading, unit, program.word, scope).runs)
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

const assumptions = { programs: ["LEGION_E2E_KIND"] } as const;

const scans = new Map<string, SourceScan>();
function scanOf(tree: string): SourceScan {
  let found = scans.get(tree);
  if (found === undefined) {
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

function scanned(tree: string = repoRoot): string[] {
  return scanOf(tree).read;
}

function unreadable(tree: string = repoRoot): string[] {
  return [...scanOf(tree).refused].sort();
}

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

function startsWithSecretArguments(tree: string = repoRoot): string[] {
  const byLine = new Map<string, string[]>();
  for (const { at, reading } of scannedCommands(tree))
    if (reading.names.length > 0)
      byLine.set(at, [...new Set([...(byLine.get(at) ?? []), ...reading.names])]);
  return [...byLine].map(([at, names]) => `${at}: ${names.join(" ")}`);
}

function unreadableStarts(tree: string = repoRoot): string[] {
  return [
    ...new Set(
      scannedCommands(tree).flatMap(({ at, reading }) =>
        reading.refused.map((why) => `${at}: ${why}`)
      )
    ),
  ].sort();
}

function secretSettingsFound(tree: string = repoRoot): string[] {
  const found = new Set<string>();
  for (const { at, reading } of scannedCommands(tree))
    for (const name of reading.names) found.add(`${at}: ${name}`);
  return [...found];
}

const noCredentialHeading = "Secret-named settings whose value is no credential";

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

function withoutLines(entries: readonly string[]): string[] {
  return entries.map((entry) => entry.replace(/^([^:]*:)\d+(?=: )/, "$1")).sort();
}

const arrayOrigins = ": an array whose words come at run time, from ";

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

const controlTree = temporaryDirectories("start-settings-scan");

const bindRoot = 'root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)';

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

function inTree(
  files: readonly { readonly path: string; readonly text: string }[],
  body: (tree: string) => void
): void {
  const tree = controlTree();
  mkdirSync(join(tree, "scripts", "e2e", "lib"), { recursive: true });
  for (const { path, text } of files) {
    mkdirSync(dirname(join(tree, path)), { recursive: true });
    writeFileSync(join(tree, path), `#!/usr/bin/env bash\n${text}\n${controlPlantMark}\n`, {
      mode: /^scripts\/e2e\/[^/]+\.sh$/.test(path) ? 0o755 : 0o644,
    });
  }
  body(tree);
}

describe("every start of an e2e script keeps its secrets out of its arguments", () => {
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

  test("no file the scan reads in the checkout is a test's planted control", () => {
    expect(
      scanned()
        .filter((path) => readFileSync(path, "utf8").includes(controlPlantMark))
        .map((path) => relative(repoRoot, path))
    ).toEqual([]);
  });

  test("no start writes a secret-named setting in the arguments it gives, but for the doc's no-credential list", () => {
    const listed = noCredentialSettings();
    expect(listed.length).toBeGreaterThan(0);
    expect(withoutLines(secretSettingsFound())).toEqual(withoutLines(listed));
  });

  test("every start's settings can be read, but for the words named here", () => {
    const exceptions: { why: string; refused: string[] }[] = [
      {
        why: "The Go Job forms TESTNATS_SERVER_<release> from a validated numeric release. Its value is the path to the digest-checked server executable, not a credential.",
        refused: [
          `scripts/e2e/lib/daemon-go-job-run.sh:223: "TESTNATS_SERVER_\${release//./_}=$scratch/bin/nats-server": a declaration whose name this reader cannot read, of a tainted value`,
        ],
      },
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
          'scripts/e2e/dispatch-live-stop.sh:398: "${!2}": an expansion whose variable this reader cannot name',
          'scripts/e2e/lib/live-daemon-proof.sh:119: "${BASH_REMATCH[1]}": an expansion whose variable this reader cannot name',
          'scripts/e2e/lib/live-daemon-proof.sh:119: "${BASH_REMATCH[2]}": an expansion whose variable this reader cannot name',
          'scripts/e2e/lib/rig.sh:202: "${!_pid_var}": an expansion whose variable this reader cannot name',
          'scripts/e2e/multi-repo-acceptance.sh:145: "${!name:-}": an expansion whose variable this reader cannot name',
          'scripts/e2e/nats-callout-sessions.sh:478: "${!required:-}": an expansion whose variable this reader cannot name',
          'scripts/e2e/repository-cache-burst-probe.sh:1103: "${BASH_REMATCH[2]}": an expansion whose variable this reader cannot name',
        ],
      },
      {
        why: "dispatch-cosine-retirement-two-releases.sh keeps each build's process ID and registry instance in variables named for the build: start_process's printf -v (rig.sh:468) sets base_pid, reader_pid and head_pid, and identify's (:145) sets the _instance ones. identify (:146-148), terminate (:232-238) and require_terminated (:244-248) read them through pid_var and instance_var. kill and wait take the process ID, grep matches both in the run's terminations.txt, and note and fail print them; neither is a credential.",
        refused: [
          ...[234, 235, 236, 238].map(
            (line) =>
              "scripts/e2e/dispatch-cosine-retirement-two-releases.sh:" +
              line +
              ': "$pid": an array whose words come at run time, from "${!pid_var}"'
          ),
          ...[238, 245, 246, 248].map(
            (line) =>
              "scripts/e2e/dispatch-cosine-retirement-two-releases.sh:" +
              line +
              ': "${!instance_var}": an expansion whose variable this reader cannot name'
          ),
          ...[148, 245, 246, 247, 248].map(
            (line) =>
              "scripts/e2e/dispatch-cosine-retirement-two-releases.sh:" +
              line +
              ': "${!pid_var}": an expansion whose variable this reader cannot name'
          ),
        ],
      },
      {
        why: "reading is the literal array at claude-backend-tmux.sh:651-656: timeout, env and bash run step-models-check.sh. Its settings hold paths, URLs and identifiers, with credentials given by *_FILE paths.",
        refused: [
          ...[657, 658].map(
            (line) =>
              "scripts/e2e/claude-backend-tmux.sh:" +
              line +
              ': ""${reading[@]}"": a command word whose value may name a shell, eval, trap, mapfile or xargs, whose text this reader does not read'
          ),
        ],
      },
      {
        why: "exec_with_env forwards to exec_with_env_into (exec-env.sh:53), which removes the settings before -- (:62-70), exports them (:111), then execs the remaining words (:113). envoy-session-states.sh:1234-1249 puts ANTHROPIC_API_KEY in those settings and runs setsid/sh with the PID-recording program and Claude Code arguments after --. The reader merges positional taints and retains sh, but does not reconstruct that forwarded program; this exception covers the forwarding site, not arbitrary programs run through it.",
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
        why: "checkpoint's callers (hnsw-freeze.sh:80, :123, :132, :152, :167, :209) pass closed evidence files (stage records, identities, hashes and proof results) and their names. checkpoint constructs name from cf-$mode and that evidence name (:41), then launches RT_STORE put with only PATH and TMPDIR in its environment (:44). The $1 and $name words are file/name inputs, not shell source or secret-named settings; these exceptions cover only that forwarding site.",
        refused: [
          'scripts/e2e/lib/hnsw-freeze.sh:44: ""$1"": a command word whose value may name a shell, eval, trap, mapfile or xargs, whose text this reader does not read',
          'scripts/e2e/lib/hnsw-freeze.sh:44: ""$name"": a command word whose value may name a shell, eval, trap, mapfile or xargs, whose text this reader does not read',
        ],
      },
      {
        why: "run_stage shifts its label and log (hnsw-freeze.sh:70) before forwarding the remaining arguments (:72). Its inspected callers run go build/clean, rm, freeze-test, or the local fetch_baseline/archive_baseline functions (:97-101, :129-130, :147-163, :195-203). Those literal commands take build options, scratch/evidence paths, proof modes and commit identities, not secret-named settings; DATABASE_URL stays in the environment. This exception covers the forwarding site, not arbitrary shell programs.",
        refused: [
          'scripts/e2e/lib/hnsw-freeze.sh:72: ""$@"": a command word whose value may name a shell, eval, trap, mapfile or xargs, whose text this reader does not read',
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
        why: "dispatch_driver_log_check shifts a step label and runs the remaining arguments. dispatch_task_form_check and dispatch_witness_check pass dispatch_driver_in_dir, dispatch_driver_fetch_history, dispatch_driver_playwright, dispatch_driver_keep_results, dispatch_task_form_playwright, dispatch_task_form_keep_results, dispatch_task_form_archive_base, dispatch_task_form_strict, dispatch_task_form_start_pg, dispatch_task_form_no_go_skips, dispatch_witness_prepare_source, go_tests_passed, cp, pg_ctl, env with bun and lib/witness-closure.ts, or bash with packages/envoy/scripts/build-dispatch-build.sh. These programs and functions run bun, bunx, go, git, jq, tar, find and cp with paths, revisions, test names and non-secret settings; no secret-named setting is in those arguments. The reader combines the forwarded positions rather than reconstructing the shell program they may name. dispatch_driver_in_dir's forwarding is read through its callers' literal bun, bunx, go and env programs and needs no exception entry.",
        refused: [
          'scripts/e2e/lib/dispatch-driver.sh:49: ""$@"": a command word whose value may name a shell, eval, trap, mapfile or xargs, whose text this reader does not read',
        ],
      },
      {
        why: "The command strings run readiness checks (a container log, a port, an issue and its claim), record a process's pid, enter a role's namespaces, mount an NFS server, compare package versions, or remove a scratch path. share-volumes-kind.sh:263's token is a written-by-pod timestamp, not a credential. github-apps.sh:489 runs the operator's token command, whose output is the credential, not its command text. The claim token used at claude-backend-tmux.sh:1019 is not a NAME= setting; this rule does not cover credentials in other argument forms.",
        refused: [
          "scripts/e2e/claude-backend-tmux.sh:879: sh \"'$work/legion' state --json --config '$work/legion.yaml' | jq -e --arg issue '$issue' '.admission.active == [\\$issue]' >/dev/null\": a command string that is not literal text, which this reader does not read",
          "scripts/e2e/claude-backend-tmux.sh:1019: sh \"'$work/legion' claims list --json --config '$work/legion.yaml' --operator-token-file '$work/operator-token' |\n    jq -e --arg token '$token' --argjson gen '$generation' '.claims[] | select(.token == \\$token) | .generation > \\$gen' >/dev/null\": a command string that is not literal text, which this reader does not read",
          "scripts/e2e/lib/tmux-deployment.sh:122: sh \"docker logs '$nats_container' 2>&1 | grep -q 'Server is ready'\": a command string that is not literal text, which this reader does not read",
          'scripts/e2e/clean-session-stop-tmux.sh:302: sh "$record_pid_sh": a command string that is not literal text, which this reader does not read',
          "scripts/e2e/dispatch-session-settings.sh:320: sh \"curl -fsS http://127.0.0.1:$dispatch_port/healthz | jq -e '.ok and .nats'\": a command string that is not literal text, which this reader does not read",
          ...[1244, 372].map(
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
        why: "These messages name a build input and its executable path or digest, not a credential. dispatch-served-addresses.sh splits each NAME:path override at its first colon and reports paths that are not executable.",
        refused: [
          'scripts/e2e/dispatch-served-addresses.sh:145: fail "${input%%:*}=$value is not an executable file": a setting whose name is a variable, known only at run time',
          'scripts/e2e/envoy-session-delivery.sh:965: note "$1 is the caller\'s build, not built here: $2=$3, sha256 $4": a setting whose name is a variable, known only at run time',
        ],
      },
      {
        why: "prebuilt_input's name=path label (:554) names a build input for diagnostics: the input's variable name and the executable path or web-app directory it holds.",
        refused: [
          ...[559, 560, 562, 563, 564, 565, 566, 569, 570, 572].map(
            (line) =>
              "scripts/e2e/envoy-session-delivery.sh:" +
              line +
              ': "$label": an array whose words come at run time, from "$name=$path"'
          ),
        ],
      },
      {
        why: "xargs reads find's NUL-separated file names for sha256sum (envoy-session-delivery.sh:539, repository-cache-burst-probe.sh:792), or /proc environ-file paths for grep (lib/process-tree.sh:908); none of that input is a setting.",
        refused: [
          "scripts/e2e/envoy-session-delivery.sh:539: xargs: xargs makes its input into arguments, which this reader does not read",
          "scripts/e2e/lib/process-tree.sh:908: xargs: xargs makes its input into arguments, which this reader does not read",
          "scripts/e2e/repository-cache-burst-probe.sh:792: xargs: xargs makes its input into arguments, which this reader does not read",
        ],
      },
      {
        why: "rum_env holds NAME=value for the five DISPATCH_RUM_* names listed at envoy-session-delivery.sh:1273, including DISPATCH_RUM_CLIENT_TOKEN. isolated_exec exports the words before -- (:808), then execs only the words after it (:810); the unread arguments that remain are the issuer's audience=principal=token-file below and held-port.py's words.",
        refused: [
          'scripts/e2e/envoy-session-delivery.sh:1277: "${rum_env[@]}": an array whose words come at run time, from "$setting=${!setting}" "${!setting}"',
          'scripts/e2e/envoy-session-delivery.sh:808: "${1?}": a declaration whose name this reader cannot read, of a tainted value',
          'scripts/e2e/envoy-session-delivery.sh:810: "$@": an array whose words come at run time, from "${dispatch_identity_audience}=${dispatch_identity_principal}=${identity_token_file}" "$setting=${!setting}" "${!setting}"',
        ],
      },
      {
        why: "The dev OIDC issuer's --token receives AUDIENCE=PRINCIPAL=TOKEN_FILE: an audience, a service-account name and the output token-file path (dispatch-identity.sh:25-26, :33). start_process runs these command words at rig.sh:438.",
        refused: [
          'scripts/e2e/envoy-session-delivery.sh:1150: isolated_exec "${dispatch_identity_audience}=${dispatch_identity_principal}=${identity_token_file}": a setting whose name is a variable, known only at run time',
          'scripts/e2e/lib/dispatch-identity.sh:37: start_process "$dispatch_identity_audience=$dispatch_identity_principal=$token_file": a setting whose name is a variable, known only at run time',
          'scripts/e2e/lib/rig.sh:438: "$@": an array whose words come at run time, from "$dispatch_identity_audience=$dispatch_identity_principal=$token_file"',
        ],
      },
      {
        why: "Each reason, fail or refuse carries diagnostic text through the shared namespace: a jj version, build-input names and paths, an owner/name repository, a port, a DSN variable's name, and a build's process ID and registry instance. envoy-session-states.sh's check 9 gathers each failed wait's or read's reason into failed and joins them into its one refusal (:2079, :2167), and two of its refusals add to a wait's reason (:2047, :2316): session ids, counts, and the tail of Claude Code's stderr or of the entry watcher's log. The messages carry no secret-named setting.",
        refused: [
          ...[2047, 2316].map(
            (line) =>
              "scripts/e2e/envoy-session-states.sh:" +
              line +
              ': "$reason": an array whose words come at run time, from "$name=$path" "${BASH_REMATCH[1]}" "${BASH_REMATCH[2]}" "${input%%:*}=$value is not an executable file" "${!name}" "$*" "${!2}" "${!pid_var}" "${!instance_var}"'
          ),
          ...[2079, 2167].map(
            (line) =>
              "scripts/e2e/envoy-session-states.sh:" +
              line +
              ': "${joined%; }": an array whose words come at run time, from "$name=$path" "${BASH_REMATCH[1]}" "${BASH_REMATCH[2]}" "${input%%:*}=$value is not an executable file" "${!name}" "$*" "${!2}" "${!pid_var}" "${!instance_var}"'
          ),
          'scripts/e2e/forward-count.sh:107: "${reason:-lib/operator-dispatch.ts failed}": an array whose words come at run time, from "$name=$path" "${BASH_REMATCH[1]}" "${BASH_REMATCH[2]}" "${input%%:*}=$value is not an executable file" "${!name}" "$*" "${!2}" "${!pid_var}" "${!instance_var}"',
          'scripts/e2e/lib/install-key-file-model-route.sh:255: "${reason:-$key_command exited $status and said nothing}": an array whose words come at run time, from "$name=$path" "${BASH_REMATCH[1]}" "${BASH_REMATCH[2]}" "${input%%:*}=$value is not an executable file" "${!name}" "$*" "${!2}" "${!pid_var}" "${!instance_var}"',
          'scripts/e2e/lib/install-model-gateway.sh:327: "$reason": an array whose words come at run time, from "$name=$path" "${BASH_REMATCH[1]}" "${BASH_REMATCH[2]}" "${input%%:*}=$value is not an executable file" "${!name}" "$*" "${!2}" "${!pid_var}" "${!instance_var}"',
          'scripts/e2e/lib/install-model-gateway.sh:329: "${reason:-$key_command exited $status and said nothing}": an array whose words come at run time, from "$name=$path" "${BASH_REMATCH[1]}" "${BASH_REMATCH[2]}" "${input%%:*}=$value is not an executable file" "${!name}" "$*" "${!2}" "${!pid_var}" "${!instance_var}"',
          'scripts/e2e/nats-callout-sessions.sh:236: "$*": an array whose words come at run time, from "${BASH_REMATCH[1]}" "${BASH_REMATCH[2]}" "${input%%:*}=$value is not an executable file" "${!name}" "$name=$path" "${!2}" "$*" "${!pid_var}" "${!instance_var}"',
          'scripts/e2e/tar-pin.sh:87: "$*": an array whose words come at run time, from "${BASH_REMATCH[1]}" "${BASH_REMATCH[2]}" "${input%%:*}=$value is not an executable file" "${!name}" "$name=$path" "${!2}" "$*" "${!pid_var}" "${!instance_var}"',
        ],
      },
      {
        why: "fail's jq reason and substitution (:154), and mset's JSON value (:356), write diagnostic JSON to manifest.json, not service settings. The reader merges callers by function name across scripts, so shared fail diagnostic taint reaches the jq words and mset's second argument; its first argument is a JSON path read separately by position.",
        refused: [
          'scripts/e2e/relay-too-large-sessions.sh:154: "$(jq -nc --arg step \\"$step\\" --arg reason \\"$1\\" \'{step: $step, reason: $reason}\')": a substitution whose words come at run time, from "${BASH_REMATCH[1]}" "${BASH_REMATCH[2]}" "${!pid_var}" "${input%%:*}=$value is not an executable file" "${!name}" "$name=$path" "${!2}" "${!instance_var}" "$*"',
          'scripts/e2e/relay-too-large-sessions.sh:154: "$1": an array whose words come at run time, from "${BASH_REMATCH[1]}" "${BASH_REMATCH[2]}" "${input%%:*}=$value is not an executable file" "${!name}" "$name=$path" "${!2}" "$*" "${!pid_var}" "${!instance_var}"',
          'scripts/e2e/relay-too-large-sessions.sh:356: "$2": an array whose words come at run time, from "${BASH_REMATCH[1]}" "${BASH_REMATCH[2]}" "${input%%:*}=$value is not an executable file" "${!name}" "$name=$path" "${!2}" "$*" "${!pid_var}" "${!instance_var}"',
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
        why: "leftovers.sh:85-86 and :124-125 capture a numeric process owner from a run directory; the reader carries it into owner, stat and start. repository-cache-burst-probe.sh:1028-1029 captures the numeric streams count, used as streams_now and streams_max (:1209).",
        refused: [
          ...[131, 68].map(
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
        why: "_loopback_dsn moves its arguments (shift 3, loopback-dsn.sh:235), so the reader reads them together, and they hold the name of the caller's DSN variable, a secret-named name such as LEGION_TEST_PG_DSN. It exports NAME=DSN in its command substitution's own subshell, the environment of python3 and none of its arguments (:236), and assigns python3's answer to the caller-named variable by printf -v (:238).",
        refused: [
          'scripts/e2e/lib/loopback-dsn.sh:236: "$_name=$_dsn": a declaration whose name this reader cannot read, of a tainted value',
          'scripts/e2e/lib/loopback-dsn.sh:238: printf -v "$_answer_var": a write whose target name this reader cannot read, of a tainted value',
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
        why: "process_environ's nameref names the caller's entries array (:258); mapfile reads /proc/PID/environ (:259). The refused value here is the path containing the numeric PID propagated from procs_naming, not an environment value.",
        refused: [
          "scripts/e2e/lib/process-tree.sh:259: _environ: a write through a nameref whose target this reader cannot name, of a tainted value",
        ],
      },
      {
        why: "until_true's what and limit are a wait description and seconds, and its $@ is the readiness command. The indirect port value from dispatch-live-stop.sh:398 reaches them through function arguments; none is a secret-named setting.",
        refused: [
          ...[108, 115, 124].map(
            (line) =>
              "scripts/e2e/lib/rig.sh:" +
              line +
              ': "$what": an array whose words come at run time, from "${!2}"'
          ),
          ...[108, 115, 124].map(
            (line) =>
              "scripts/e2e/lib/rig.sh:" +
              line +
              ': "${limit}": an array whose words come at run time, from "${!2}"'
          ),
          ...[112, 122].map(
            (line) =>
              "scripts/e2e/lib/rig.sh:" +
              line +
              ': "$@": an array whose words come at run time, from "${!2}"'
          ),
        ],
      },
      {
        why: "until_true shifts the seconds and description at rig.sh:106, then runs the readiness command at :112 and :122. Its sh -c callers inspect NATS logs (tmux-deployment.sh:122), admission and claim generation (claude-backend-tmux.sh:879-880, :1019-1021), or Dispatch health (dispatch-session-settings.sh:320). These command strings contain no secret-named NAME= setting; the claim token passed to jq --arg at :1021 is outside this rule. Their separate command-string refusals remain above; these two refusals retain the shell taint at the forwarding sites.",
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
        why: "The fail functions' $* joins diagnostic messages. The names CLEAN_SESSION_STOP_PG_DSN, LEGION_TEST_PG_DSN and ENVOY_SESSION_STATES_PG_DSN are variable names required by require_loopback_env, not their DSN values.",
        refused: [
          'scripts/e2e/nats-callout-sessions.sh:236: "$*": a join by IFS\'s first character after a secret-named name (CLEAN_SESSION_STOP_PG_DSN LEGION_TEST_PG_DSN ENVOY_SESSION_STATES_PG_DSN), which may supply its `=`',
          'scripts/e2e/tar-pin.sh:87: "$*": a join by IFS\'s first character after a secret-named name (CLEAN_SESSION_STOP_PG_DSN LEGION_TEST_PG_DSN ENVOY_SESSION_STATES_PG_DSN), which may supply its `=`',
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

  test("every library a script of scripts/e2e sources can be read, but for the sources named here", () => {
    expect(withoutLines(unreadable())).toEqual(
      withoutLines([
        "scripts/e2e/lib/dispatch-spec-job-container.sh:110: . .github/scripts/ci-tools.sh: a relative path reads the working directory",
        'scripts/e2e/lib/host-tools.sh:40: "$program" which "${candidate##*/}" 2>/dev/null: its name may be `source`: a command substitution this scan does not run',
        'scripts/e2e/multi-task-release.sh:694: "$@": its name may be `source`: the arguments here are not known',
        'scripts/e2e/plan-pointer-drive.sh:288: eval "args=( $(cat "$dir/arg.txt") )": eval runs text this scan does not parse, which may source a library',
      ])
    );
  });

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

  const listShapes: { title: string; lines: string[]; names: string[] }[] = [
    {
      title: "a wrapper script's text that names GH_TOKEN (lib/tmux-deployment.sh:207)",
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
