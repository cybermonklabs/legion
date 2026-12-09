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
 *  among them, would leak where these rows do not look. The scan does not see it either: it reads
 *  the starts it knows by name, the rig's wrappers, `held-port.py exec`, `env`, `docker run` and
 *  `docker create`.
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
  walkShell,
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

/** A name whose expanded value is a credential; _FILE names its path instead. */
const secretName = /(?:DATABASE_URL|DSN|TOKEN|PASSWORD|SECRET|PEM|PEM_B64|SEED|_KEY)$/;
const envCommand = /(?:^|\/)env$/;
const dockerCommand = /(?:^|\/)docker$/;
const nodes = (node: ShellNode | undefined, key: string): ShellNode[] =>
  (node?.[key] as ShellNode[] | undefined) ?? [];
const child = (node: ShellNode | undefined, key: string): ShellNode | undefined =>
  node?.[key] as ShellNode | undefined;
const value = (node: ShellNode | undefined): string => (node?.Value as string | undefined) ?? "";
const sourceOf = (text: Buffer, node: ShellNode): string =>
  text
    .subarray(child(node, "Pos")?.Offset as number, child(node, "End")?.Offset as number)
    .toString();

type Piece = { text: string; glob?: boolean } | { expansion: ShellNode; quoted: boolean };

/** Shell syntax, not characters inside an expansion: an equals sign in ${x:-NAME=value}
 *  belongs to its alternate word, not to the name of the outer word. */
function pieces(word: ShellNode, quoted = false): Piece[] {
  return nodes(word, "Parts").flatMap((part): Piece[] => {
    if (part.Type === "Lit")
      return [
        {
          text: value(part).replace(quoted ? /\\([$`"\\\n])/g : /\\(.)/gs, "$1"),
          glob: !quoted && /(^|[^\\])[*?[]/.test(value(part)),
        },
      ];
    if (part.Type === "SglQuoted") return [{ text: value(part) }];
    if (part.Type === "DblQuoted") return pieces(part, true);
    return [{ expansion: part, quoted }];
  });
}

function literalWord(word: ShellNode | undefined): string | undefined {
  if (word === undefined) return undefined;
  const parts = pieces(word);
  return parts.every((part) => "text" in part && !part.glob)
    ? parts.map((part) => ("text" in part ? part.text : "")).join("")
    : undefined;
}

/** Only the leading, literal readonly declarations prove scalar values without a second shell
 *  interpreter. Later declarations and ordinary assignments do not prove a command's value. */
function literalBindings(tree: ShellNode): Map<string, string> {
  const bindings = new Map<string, string>();
  for (const statement of nodes(tree, "Stmts")) {
    const command = child(statement, "Cmd");
    if (command?.Type !== "DeclClause" || value(child(command, "Variant")) !== "readonly") break;
    const assigned = nodes(command, "Args").map((arg) => ({
      name: value(child(arg, "Name")),
      text: !arg.Append && !arg.Array && !arg.Index ? literalWord(child(arg, "Value")) : undefined,
    }));
    if (
      assigned.length === 0 ||
      !assigned.every(
        (entry): entry is { name: string; text: string } =>
          entry.name !== "" && entry.text !== undefined && !bindings.has(entry.name)
      ) ||
      new Set(assigned.map(({ name }) => name)).size !== assigned.length
    )
      break;
    for (const { name, text } of assigned) bindings.set(name, text);
  }
  return bindings;
}

/** Resolves only quoted, unmodified scalars with literal bindings; unknown is never a command. */
function wholeWord(word: ShellNode, bindings: ReadonlyMap<string, string>): string | undefined {
  let text = "";
  for (const part of pieces(word)) {
    if ("text" in part) {
      if (part.glob) return undefined;
      text += part.text;
      continue;
    }
    const parameter = part.expansion;
    if (
      !part.quoted ||
      parameter.Type !== "ParamExp" ||
      parameter.Exp ||
      parameter.Index ||
      parameter.Excl ||
      parameter.Length ||
      parameter.Width ||
      parameter.Slice ||
      parameter.Repl
    )
      return undefined;
    const bound = bindings.get(value(child(parameter, "Param")));
    if (bound === undefined) return undefined;
    text += bound;
  }
  return text;
}

/** All literal pieces matter. The marker preserves an attached unread piece instead of
 *  mistaking it for a missing option argument and consuming the next shell word. */
function optionShape(word: ShellNode): string {
  return pieces(word)
    .map((piece) => ("text" in piece ? piece.text : "\0"))
    .join("");
}

/** A setting is accepted only when one literal part writes its whole name and equals sign.
 *  Names in quoted pieces or containing an expansion are refused, not guessed. */
function settingOf(
  word: ShellNode
): { name?: string; variableName: boolean; expands: boolean; splits: boolean } | undefined {
  const parts = pieces(word);
  const equals = parts.findIndex((part) => "text" in part && part.text.includes("="));
  if (equals < 0) return undefined;
  const part = parts[equals];
  const name = part !== undefined && "text" in part ? (part.text.split("=")[0] ?? "") : "";
  if (equals === 0 && name.startsWith("-")) return undefined;
  return {
    name: equals === 0 && /^[A-Za-z_][A-Za-z0-9_]*$/.test(name) ? name : undefined,
    variableName: parts
      .slice(0, equals)
      .some((part) => "expansion" in part && part.expansion.Type === "ParamExp"),
    expands: parts.slice(equals).some((part) => "expansion" in part || part.glob),
    splits: parts
      .slice(equals)
      .some((part) =>
        "text" in part
          ? part.glob
          : !part.quoted ||
            (part.expansion.Type === "ParamExp" &&
              (["@", "*"].includes(value(child(part.expansion, "Param"))) ||
                ["@", "*"].includes(literalWord(child(part.expansion, "Index")) ?? "")))
      ),
  };
}

/** A whole, unmodified array splice is the only splice this reader reads exactly.
 *  Every other operator, including slices and transformations, is refused. */
function spliceOf(part: ShellNode): { name: string; exact: boolean } | undefined {
  if (part.Type !== "ParamExp" || !["@", "*"].includes(literalWord(child(part, "Index")) ?? ""))
    return undefined;
  return {
    name: value(child(part, "Param")),
    exact:
      !part.Excl &&
      !part.Length &&
      !part.Width &&
      !part.Slice &&
      !part.Repl &&
      !part.Names &&
      !part.Exp,
  };
}

/** The one array-word production shared by assignments, mentions and wrapper options. */
function wholeSplice(word: ShellNode): string | undefined {
  const parts = pieces(word);
  const only = parts.length === 1 ? parts[0] : undefined;
  if (only === undefined || "text" in only || !only.quoted) return undefined;
  const array = spliceOf(only.expansion);
  return array?.exact ? array.name : undefined;
}

/** Splices in words and alternate words, but not inside the commands a substitution runs. */
function splices(
  word: ShellNode
): { node: ShellNode; name: string; exact: boolean; quoted: boolean }[] {
  return pieces(word).flatMap((piece) => {
    if ("text" in piece) return [];
    const splice = spliceOf(piece.expansion);
    const alternate = child(child(piece.expansion, "Exp"), "Word");
    return [
      ...(splice === undefined ? [] : [{ node: piece.expansion, ...splice, quoted: piece.quoted }]),
      ...(alternate === undefined ? [] : splices(alternate)),
    ];
  });
}

interface ArraySettings {
  readonly plain: readonly string[];
  readonly setting: readonly string[];
  readonly runTime: readonly string[];
}
type ArrayItem =
  | { kind: "secret"; name: string; setting: boolean }
  | { kind: "splice"; of: string; setting: boolean }
  | { kind: "runTime"; piece: string };

/** Default deny: only literal words, settings with literal names, and exact whole splices.
 *  In particular a quoted scalar expansion in an array is not assumed to be a harmless word. */
function arrayItems(words: readonly ShellNode[], allSettings: boolean, text: Buffer): ArrayItem[] {
  const items: ArrayItem[] = [];
  let setting = allSettings;
  for (const word of words) {
    if (literalWord(word) === "--setting") {
      setting = true;
      continue;
    }
    const assigned = settingOf(word);
    const splice = wholeSplice(word);
    if (assigned?.name !== undefined) {
      if (secretName.test(assigned.name) && assigned.expands)
        items.push({ kind: "secret", name: assigned.name, setting });
      if (assigned.splits) items.push({ kind: "runTime", piece: sourceOf(text, word) });
    } else if (splice !== undefined) items.push({ kind: "splice", of: splice, setting });
    else if (assigned !== undefined || literalWord(word) === undefined)
      items.push({ kind: "runTime", piece: sourceOf(text, word) });
    setting = allSettings;
  }
  return items;
}

/** Whether a writer whose target name is computed counts as a mention of every array of its
 *  file. The architect's default-deny reading of round five; kept behind this one constant so the
 *  exceptions it adds can be weighed (INFRA-8094). */
const computedTargetsReadEveryArray = true;

/** How each shell writer names its target: the option letters that take an argument, those whose
 *  argument is a target, the letters that take none, and which operands are targets. printf's
 *  first operand is its format, so a word it cannot read there is data, not an option. */
const writerTargets: Record<
  string,
  {
    takes: string;
    target: string;
    flags: string;
    operands: "all" | "first" | "second" | "none";
    data?: true;
  }
> = {
  read: { takes: "adinNptu", target: "a", flags: "ers", operands: "all" },
  mapfile: { takes: "dnOsuCc", target: "C", flags: "t", operands: "first" },
  readarray: { takes: "dnOsuCc", target: "C", flags: "t", operands: "first" },
  printf: { takes: "v", target: "v", flags: "", operands: "none", data: true },
  getopts: { takes: "", target: "", flags: "", operands: "second" },
  unset: { takes: "", target: "", flags: "fvn", operands: "all" },
};

/** The one rule for computed names: each writer of `tree` whose target name is not literal text,
 *  as the source of that writer and target. Such a writer may write any array of its file. The
 *  writers are the commands of writerTargets (behind `builtin` or `command` too), `eval`, a
 *  declaration whose name or nameref target is computed, and an arithmetic evaluation that
 *  expands a word into its expression. */
function computedNameWriters(tree: ShellNode, text: Buffer): string[] {
  const found: string[] = [];
  const computed = (word: ShellNode | undefined): boolean =>
    word !== undefined && literalWord(word) === undefined;
  walkShell(tree, (node) => {
    if (node.Type === "CallExpr") {
      const args = nodes(node, "Args");
      let at = 0;
      while (["builtin", "command"].includes(literalWord(args[at]) ?? "")) at++;
      const name = literalWord(args[at]) ?? "";
      if (name === "eval") {
        found.push(sourceOf(text, node));
        return;
      }
      const spec = writerTargets[name];
      if (spec === undefined) return;
      const writer = (target: ShellNode, option = ""): void => {
        found.push(`${name} ${option}${sourceOf(text, target)}`);
      };
      let next = at + 1;
      for (; next < args.length; next++) {
        const word = args[next] as ShellNode;
        const option = literalWord(word);
        if (option === "--") {
          next++;
          break;
        }
        if (option === undefined) {
          if (!spec.data) writer(word);
          break;
        }
        if (!option.startsWith("-") || option === "-") break;
        for (let letter = 1; letter < option.length; letter++) {
          const flag = option[letter] ?? "";
          if (spec.flags.includes(flag)) continue;
          if (!spec.takes.includes(flag)) {
            writer(word);
            break;
          }
          const glued = option.slice(letter + 1);
          const argument = glued === "" ? args[++next] : undefined;
          if (spec.target.includes(flag) && computed(argument))
            writer(argument as ShellNode, `-${flag} `);
          break;
        }
      }
      const operands = args.slice(next);
      const targets =
        spec.operands === "all"
          ? operands
          : spec.operands === "first"
            ? operands.slice(0, 1)
            : spec.operands === "second"
              ? operands.slice(1, 2)
              : [];
      for (const target of targets) if (computed(target)) writer(target);
      return;
    }
    if (node.Type === "DeclClause") {
      const variant = value(child(node, "Variant"));
      const flags = nodes(node, "Args")
        .filter((arg) => arg.Name === undefined)
        .map((arg) => literalWord(child(arg, "Value")) ?? "");
      const nameref = flags.some((flag) => /^-[A-Za-z]*n/.test(flag));
      for (const arg of nodes(node, "Args")) {
        const declared = child(arg, "Value");
        if (arg.Name === undefined ? computed(declared) : nameref && computed(declared))
          found.push(`${variant} ${sourceOf(text, arg)}`);
      }
      return;
    }
    if (node.Type === "ArithmCmd" || node.Type === "LetClause" || node.Type === "ArithmExp") {
      // An expansion in arithmetic is evaluated as an expression, so it can assign any name. The
      // operands are read here; a command a substitution runs is walked as its own command.
      const operands = (expression: ShellNode | undefined): void => {
        if (expression === undefined) return;
        if (expression.Parts !== undefined) {
          for (const part of pieces(expression))
            if (
              "expansion" in part &&
              !part.expansion.Length &&
              sourceOf(text, part.expansion).startsWith("$")
            )
              found.push(`arithmetic ${sourceOf(text, part.expansion)}`);
          return;
        }
        operands(child(expression, "X"));
        operands(child(expression, "Y"));
      };
      operands(child(node, "X"));
      for (const expression of nodes(node, "Exprs")) operands(expression);
    }
  });
  return [...new Set(found)];
}

/** All assignments and calls in the syntax tree count at every splice in their file.
 *  Branches, compound commands, trailing comments and nested brackets need no line parser. */
function secretArrays(
  tree: ShellNode,
  text: Buffer,
  bindings: ReadonlyMap<string, string>
): Map<string, ArraySettings> {
  const raw = new Map<string, ArrayItem[]>();
  const assignments: ShellNode[] = [];
  const allowedMentions = new Set<ShellNode>();
  const add = (name: string, items: readonly ArrayItem[]): void => {
    raw.set(name, [...(raw.get(name) ?? []), ...items]);
  };
  walkShell(tree, (node) => {
    if (
      node.Name !== undefined &&
      (node.Array !== undefined || node.Index !== undefined) &&
      node.Type === undefined
    ) {
      const name = value(child(node, "Name"));
      const array = child(node, "Array");
      if (array !== undefined)
        add(
          name,
          arrayItems(
            nodes(array, "Elems").flatMap((elem) =>
              child(elem, "Value") === undefined ? [] : [child(elem, "Value")!]
            ),
            false,
            text
          )
        );
      else add(name, [{ kind: "runTime", piece: `${name}[…]=` }]);
    } else if (node.Name !== undefined && node.Value !== undefined && node.Type === undefined)
      assignments.push(node);
    if (node.Type !== "CallExpr") return;
    const args = nodes(node, "Args");
    if (literalWord(args[0]) === "setting_flags") {
      allowedMentions.add(args[0]!);
      add("setting_flags", arrayItems(args.slice(1), true, text));
    }
  });
  // Names in a command argument, an index/count/indirect expansion or a nameref's target are
  // outside the array grammar. This does not need a list of commands that can write arrays.
  const mentions = new Map<string, Set<string>>();
  walkShell(tree, (node) => {
    if (!node.Parts || node.Type === "DblQuoted" || allowedMentions.has(node)) return;
    const parts = pieces(node);
    if (wholeSplice(node) !== undefined) return;
    const named = wholeWord(node, bindings);
    const names = new Map<string, string>();
    // An option can carry a name without a separating blank. Since the command is outside
    // the assignment/splice grammar, an overlapping name there is unread too.
    for (const name of raw.keys())
      if (
        (named?.startsWith("-") && named.includes(name)) ||
        parts.some(
          (part) => "text" in part && (part.text === name || part.text.startsWith(`${name}[`))
        )
      )
        names.set(name, "");
    const literalPrefix = optionShape(node).split("\0")[0] ?? "";
    const indexed = /^([A-Za-z_][A-Za-z0-9_]*)\[/.exec(literalPrefix)?.[1];
    if (indexed !== undefined) names.set(indexed, "");
    if (named !== undefined) {
      const target = /^([A-Za-z_][A-Za-z0-9_]*)(?:\[.*\])?$/.exec(named)?.[1];
      if (target !== undefined) names.set(target, "");
    }
    for (const part of parts)
      if ("expansion" in part && part.expansion.Type === "ParamExp")
        names.set(
          value(child(part.expansion, "Param")),
          spliceOf(part.expansion)?.exact ? "" : sourceOf(text, part.expansion)
        );
    for (const [name, piece] of names) {
      if (!raw.has(name)) continue;
      const found = mentions.get(name) ?? new Set<string>();
      found.add(`mention ${JSON.stringify(piece || sourceOf(text, node))}`);
      mentions.set(name, found);
    }
  });
  for (const [name, found] of mentions) {
    for (const piece of found) add(name, [{ kind: "runTime", piece }]);
  }
  if (computedTargetsReadEveryArray)
    for (const writer of computedNameWriters(tree, text))
      for (const name of raw.keys())
        add(name, [{ kind: "runTime", piece: `writer ${JSON.stringify(writer)}` }]);
  for (const assigned of assignments) {
    const name = value(child(assigned, "Name"));
    if (raw.has(name)) add(name, arrayItems([child(assigned, "Value")!], false, text));
  }
  const resolved = new Map<string, ArraySettings>();
  const resolve = (name: string, through: ReadonlySet<string>): ArraySettings => {
    const known = resolved.get(name);
    if (known !== undefined) return known;
    const plain: string[] = [],
      setting: string[] = [],
      runTime: string[] = [];
    for (const item of raw.get(name) ?? []) {
      if (item.kind === "secret") (item.setting ? setting : plain).push(item.name);
      else if (item.kind === "runTime") runTime.push(item.piece);
      else if (!raw.has(item.of) || through.has(item.of)) runTime.push(`"\${${item.of}[@]}"`);
      else {
        const inner = resolve(item.of, new Set([...through, name]));
        (item.setting ? setting : plain).push(...inner.plain);
        setting.push(...inner.setting);
        runTime.push(...inner.runTime);
      }
    }
    const result = {
      plain: [...new Set(plain)],
      setting: [...new Set(setting)],
      runTime: [...new Set(runTime)],
    };
    resolved.set(name, result);
    return result;
  };
  for (const name of raw.keys()) resolve(name, new Set([name]));
  return resolved;
}

type StartReading = { names: string[]; refused: string[] };

/** Each wrapper option here takes exactly one argument before the service's `--`. */
const wrapperValueOptions: Record<string, true> = {
  "--setting": true,
  "--env": true,
  "--pass": true,
  "--host": true,
  "--fd-env": true,
  "--from": true,
  "--port-file": true,
};

/** Docker options whose arity this reader knows. All others are refused before the image. */
const dockerOptions: Record<string, "boolean" | "value"> = {
  "--rm": "boolean",
  "--init": "boolean",
  "--privileged": "boolean",
  "--read-only": "boolean",
  "--quiet": "boolean",
  "--tty": "boolean",
  "--interactive": "boolean",
  "--detach": "boolean",
  "--publish-all": "boolean",
  "--name": "value",
  "--cpus": "value",
  "--memory": "value",
  "--network": "value",
  "--user": "value",
  "--mount": "value",
  "--tmpfs": "value",
  "--volume": "value",
  "--publish": "value",
  "--env-file": "value",
  "--entrypoint": "value",
  "--workdir": "value",
  "--hostname": "value",
  "--label": "value",
  "--env": "value",
};

/** Docker's known global option grammar; an unread prefix never means "not a start". */
const dockerGlobalOptions: Record<string, "flag" | "value"> = {
  "--config": "value",
  "--context": "value",
  "--host": "value",
  "--log-level": "value",
  "--debug": "flag",
  "--tls": "flag",
  "--tlsverify": "flag",
  "--tlscacert": "value",
  "--tlscert": "value",
  "--tlskey": "value",
};
function dockerOptionsAt(
  args: readonly ShellNode[],
  from: number,
  text: Buffer
): { at?: number; refused: string[] } {
  const unknown = (word: ShellNode | undefined): { refused: string[] } => ({
    refused: [
      `docker ${word === undefined ? "(missing subcommand)" : sourceOf(text, word)}: a command prefix this reader does not read exactly`,
    ],
  });
  for (let at = from; at < args.length; at++) {
    const word = args[at]!;
    const literal = literalWord(word);
    const shape = optionShape(word);
    if (["--help", "--version", "-h", "-v"].includes(literal ?? "")) return { refused: [] };
    if (shape.startsWith("--")) {
      const flag = shape.split("=")[0] ?? "";
      const kind = dockerGlobalOptions[flag];
      if (kind === undefined || (kind === "flag" && literal !== flag)) return unknown(word);
      if (kind === "value" && !shape.includes("=") && args[++at] === undefined)
        return unknown(word);
      continue;
    }
    if (shape.startsWith("-")) {
      for (let letter = 1; letter < shape.length; letter++) {
        const flag = shape[letter] ?? "";
        if (flag === "D") continue;
        if (!"Hcl".includes(flag)) return unknown(word);
        if (letter + 1 === shape.length && args[++at] === undefined) return unknown(word);
        break;
      }
      continue;
    }
    if (literal === undefined) return unknown(word);
    const subcommand = literal === "container" ? literalWord(args[++at]) : literal;
    if (subcommand === undefined) return unknown(args[at]);
    return ["run", "create"].includes(subcommand) ? { at: at + 1, refused: [] } : { refused: [] };
  }
  return unknown(undefined);
}

/** The syntax of one command, with a refusal as the default in each setting position. */
function readStart(
  args: readonly ShellNode[],
  text: Buffer,
  arrays: ReadonlyMap<string, ArraySettings>,
  bindings: ReadonlyMap<string, string> = new Map()
): StartReading {
  const names: string[] = [],
    refused: string[] = [];
  const raw = (word: ShellNode): string => sourceOf(text, word);
  const literals = args.map(literalWord);
  // `command -v/-V` inspects its operands; they are not invocations of those executables.
  if (literals[0] === "command") {
    for (let at = 1; at < literals.length; at++) {
      const option = literals[at] ?? "";
      if (!/^-[pvV]+$/.test(option)) break;
      if (/[vV]/.test(option)) return { names, refused };
    }
  }
  const start = args.findIndex(
    (word, at) =>
      ["start_held", "start_kept", "start_process"].includes(literals[at] ?? "") ||
      envCommand.test(literals[at] ?? "") ||
      dockerCommand.test(literals[at] ?? "") ||
      (literals[at + 1] === "exec" && /held-port\.py|HELD_PORT|held_port/.test(raw(word)))
  );
  if (start < 0) return { names, refused };
  const wrapper = ["start_held", "start_kept"].includes(literals[start] ?? "");
  const end = args.findIndex((_, at) => at > start && literals[at] === "--");
  const optionsEnd = wrapper ? (end < 0 ? args.length : end) : start;
  const setting = (word: ShellNode, context: string, required = false): boolean => {
    const assigned = settingOf(word);
    if (assigned?.name !== undefined) {
      if (secretName.test(assigned.name) && assigned.expands) names.push(assigned.name);
      if (assigned.splits)
        refused.push(
          `${context} ${raw(word)}: a setting value whose words this reader does not read exactly`
        );
      return true;
    }
    if (assigned !== undefined) {
      const why = assigned.variableName
        ? "a setting whose name is a variable, known only at run time"
        : "a setting whose name this reader does not read exactly";
      refused.push(`${context} ${raw(word)}: ${why}`);
      return true;
    }
    if (required && literalWord(word) === undefined)
      refused.push(`${context} ${raw(word)}: a setting word this reader does not read exactly`);
    return false;
  };
  for (let at = start + 1; at < args.length; at++) {
    const word = args[at]!;
    if (
      !(at < optionsEnd && literals[at - 1] === "--setting") &&
      settingOf(word)?.name !== undefined
    )
      setting(
        word,
        literals.slice(start, at).some((word) => envCommand.test(word ?? "")) ? "env" : "start"
      );
    for (const splice of splices(word)) {
      const held = arrays.get(splice.name);
      if (!splice.exact || !splice.quoted) {
        refused.push(
          `${JSON.stringify(raw(splice.node))}: ${
            splice.exact
              ? "an array splice outside quotes, whose words this reader does not read exactly"
              : "an array splice whose operator this reader does not read exactly"
          }`
        );
        continue;
      }
      if (held === undefined)
        refused.push(
          `"\${${splice.name}[@]}": an array this file does not write out, whose settings are known only at run time`
        );
      else {
        for (const name of [...held.plain, ...(at < optionsEnd ? [] : held.setting)])
          names.push(`${name} (through \${${splice.name}[@]})`);
        if (held.runTime.length > 0)
          refused.push(
            `"\${${splice.name}[@]}": an array whose words come at run time, from ${held.runTime.join(" ")}`
          );
      }
    }
    if (literals[at] === "--env" || literals[at] === "--pass") {
      if (args[at + 1] !== undefined) setting(args[at + 1]!, literals[at]!, true);
    }
    const shape = optionShape(word);
    const glued = /^--(?:env|pass)=/.test(shape);
    if (glued)
      refused.push(`${raw(word)}: a glued setting option this reader does not read exactly`);
    if (wrapper && at >= start + 4 && at < optionsEnd && !glued) {
      const flag = shape.split("=")[0] ?? "";
      const metadata =
        !["--setting", "--env", "--pass"].includes(flag) &&
        wrapperValueOptions[flag] === true &&
        shape.includes("=");
      if (
        !(wrapperValueOptions[literals[at] ?? ""] === true && at + 1 < optionsEnd) &&
        wrapperValueOptions[literals[at - 1] ?? ""] !== true &&
        !metadata &&
        wholeSplice(word) === undefined
      )
        refused.push(`start ${raw(word)}: an option word this reader does not read exactly`);
    }
  }
  const docker = literals.findIndex((word, at) => at >= start && dockerCommand.test(word ?? ""));
  if (docker >= 0) {
    const gluedSetting = (word: ShellNode, given: string): void => {
      const name = /^([A-Za-z_][A-Za-z0-9_]*)=/.exec(given)?.[1];
      if (name !== undefined && secretName.test(name) && literalWord(word) === undefined)
        names.push(name);
      refused.push(`${raw(word)}: a glued setting option this reader does not read exactly`);
    };
    const invocation = dockerOptionsAt(args, docker + 1, text);
    refused.push(...invocation.refused);
    for (let at = invocation.at ?? args.length; at < args.length; at++) {
      const word = args[at]!;
      const option = optionShape(word);
      if (!option.startsWith("-")) break; // The image, then the container's command.
      if (option.startsWith("--")) {
        const flag = option.split("=")[0] ?? "";
        if (dockerOptions[flag] === "boolean" && literalWord(word) === flag) continue;
        if (dockerOptions[flag] !== "value") {
          refused.push(`docker ${raw(word)}: an option this reader does not read exactly`);
          continue;
        }
        if (flag === "--env") {
          if (option.includes("=")) gluedSetting(word, option.slice(flag.length + 1));
          else if (args[at + 1] !== undefined) setting(args[++at]!, "docker", true);
        } else if (!option.includes("=")) at++;
        continue;
      }
      for (let letter = 1; letter < option.length; letter++) {
        const flag = option[letter] ?? "";
        if ("ditqP".includes(flag)) continue;
        if ("acehlmpuvw".includes(flag)) {
          const given = option.slice(letter + 1);
          if (flag === "e") {
            if (given !== "") gluedSetting(word, given.replace(/^=/, ""));
            else if (args[at + 1] !== undefined) setting(args[++at]!, "docker", true);
          } else if (given === "") at++;
          break;
        }
        refused.push(`docker ${raw(word)}: an option this reader does not read exactly`);
        break;
      }
    }
  }
  for (let at = start; at < args.length; at++) {
    if (!envCommand.test(literals[at] ?? "")) continue;
    for (let next = at + 1; next < args.length; next++) {
      const word = args[next]!,
        literal = literals[next],
        written = raw(word);
      if (literal === "-u" || literal === "-C" || literal === "--unset" || literal === "--chdir") {
        next++;
        continue;
      }
      if (
        literal !== undefined &&
        /^(?:-|--|-i|--ignore-environment|--null|--debug|--default-signal(?:=.*)?|--ignore-signal(?:=.*)?|--block-signal(?:=.*)?|--list-signal-handling|-0|-v|--unset=.*|--chdir=.*)$/.test(
          literal
        )
      )
        continue;
      if (optionShape(word).startsWith("-")) {
        refused.push(`env ${written}: an option this reader does not read exactly`);
        continue;
      }
      if (setting(word, "env")) continue;
      if (splices(word).length > 0) continue;
      const parts = pieces(word);
      const only = parts.length === 1 ? parts[0] : undefined;
      const parameter = only !== undefined && "expansion" in only ? only.expansion : undefined;
      const alternate = child(child(parameter, "Exp"), "Word");
      if (
        alternate !== undefined &&
        [":+", "+", ":-", "-"].includes(child(parameter, "Exp")?.Op as string)
      ) {
        if (!setting(alternate, "env"))
          refused.push(`env ${written}: a conditional word this reader does not read exactly`);
        continue;
      }
      if (literal !== undefined) break;
      const resolved = wholeWord(word, bindings);
      if (
        resolved !== undefined &&
        resolved !== "" &&
        !resolved.includes("=") &&
        !resolved.startsWith("-")
      )
        break;
      refused.push(
        parts.some((part) => "expansion" in part && !part.quoted)
          ? `env ${written}: an expansion outside quotes, which may split into settings known only at run time`
          : `env ${written}: a word this reader does not read exactly`
      );
    }
  }
  return { names: [...new Set(names)], refused: [...new Set(refused)] };
}

/** The shape controls use the same parser and command reader as the file scan. */
function secretArgumentNames(text: string): string[] {
  const parsed = parseShellText(`start-settings-control:${text}`, text);
  if ("error" in parsed) throw new Error(parsed.error);
  const names: string[] = [];
  const bytes = Buffer.from(text);
  walkShell(parsed.tree, (node) => {
    if (node.Type === "CallExpr")
      names.push(...readStart(nodes(node, "Args"), bytes, new Map()).names);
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

/** The readings of every command in a scanned file's syntax tree, kept per control tree. */
const startReadings = new Map<string, { at: string; reading: StartReading }[]>();
function scannedStarts(tree: string): { at: string; reading: StartReading }[] {
  const known = startReadings.get(tree);
  if (known !== undefined) return known;
  const found: { at: string; reading: StartReading }[] = [];
  for (const path of scanned(tree)) {
    const name = relative(tree, path);
    const parsed = parseShellFile(path);
    if ("error" in parsed) {
      found.push({ at: name, reading: { names: [], refused: [parsed.error] } });
      continue;
    }
    const bytes = Buffer.from(parsed.text);
    const bindings = literalBindings(parsed.tree);
    const arrays = secretArrays(parsed.tree, bytes, bindings);
    walkShell(parsed.tree, (node) => {
      if (node.Type !== "CallExpr") return;
      const args = nodes(node, "Args");
      const reading = readStart(args, bytes, arrays, bindings);
      found.push({ at: `${name}:${child(node, "Pos")?.Line ?? 0}`, reading });
    });
  }
  startReadings.set(tree, found);
  return found;
}

/** Every start whose arguments carry a secret-named setting, as `file:line: NAMES`. */
function startsWithSecretArguments(tree: string = repoRoot): string[] {
  return scannedStarts(tree).flatMap(({ at, reading }) =>
    reading.names.length > 0 ? [`${at}: ${reading.names.join(" ")}`] : []
  );
}

/** Every unread setting word, by file and line, never an implicit clean reading. */
function unreadableStarts(tree: string = repoRoot): string[] {
  return [
    ...new Set(
      scannedStarts(tree).flatMap(({ at, reading }) =>
        reading.refused.map((why) => `${at}: ${why}`)
      )
    ),
  ].sort();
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

  test("no start writes a secret-named setting in the arguments it gives", () => {
    expect(startsWithSecretArguments()).toEqual([]);
  });

  // These are named exceptions, not skips: a new refusal fails this row, as does an exception
  // absent from the tree. app_key_unsets is lib/github-apps.sh's -u NAME list; the two identity
  // arrays come from lib/dispatch-identity.sh; broker_env and told_env come from its caller.
  // push_env is read from all seven case arms and the later plain assignment in its own file.
  // Its unread words are the rule-variable name and its pairs with three rule-file paths, not
  // credentials: rules_var holds LEGION_PRIVATE_NAME_RULES_FILE.
  // setting_flags (lib/rig.sh's function, which fills the array) is read through each call of it
  // in the file that splices it. Every call counts at each splice, so an identity array in one
  // call refuses every setting_flags splice in that file, even calls with no identity array.
  // The local-array exceptions below state why their unread words hold no secret-named setting.
  // A writer whose target name is computed (computedTargetsReadEveryArray) may write any array
  // of its file, so each splice there names that file's writers; none of them is given a secret.
  test("every start's settings can be read, but for the words named here", () => {
    const notWritten =
      "an array this file does not write out, whose settings are known only at run time";
    const runTime = "an array whose words come at run time, from";
    const writers = (...each: string[]): string =>
      each.map((writer) => `writer ${JSON.stringify(writer)}`).join(" ");
    const stopWriters = writers('unset "$variable"', 'printf -v "$2"');
    const liveStopWriters = writers('unset "$name"');
    const settingsWriters = writers('unset "$variable"');
    const deliveryWriters = writers(
      'export "$variable"',
      'unset "$variable"',
      "arithmetic $#",
      'printf -v "$1"',
      'printf -v "${1}_sha256"',
      'unset "pid[$label]"',
      'unset "fd[$1]"',
      'export "${name?}"',
      'export "${1?}"',
      "arithmetic $1",
      "arithmetic $3",
      'printf -v "$3"',
      'printf -v "$2"',
      `arithmetic $(awk 'END {print NR + 0}' "$file")`,
      'arithmetic ${count["$label:$m"]:-0}',
      'arithmetic ${count["$s:$m"]:-0}'
    );
    const statesWriters = writers(
      'unset "$variable"',
      'printf -v "$2"',
      'printf -v "$3"',
      `arithmetic $(log_count "$work/omp.out" '"type":"agent_end"')`,
      `arithmetic $(log_count "$work/claude.out" '"type":"result"')`,
      "arithmetic ${role_reap_interval%s}"
    );
    const calloutWriters = writers(
      'unset "$variable"',
      "arithmetic $1",
      'printf -v "$name"',
      'export "${1?}"'
    );
    const rigWriters = writers('printf -v "${name}_pid"');
    const planWriters = writers(
      'eval "args=( $(cat "$dir/arg.txt") )"',
      'declare kept="${arm}_dirs"'
    );
    const stageWriters = writers("arithmetic $$", "arithmetic $(date +%s)");
    const identityIn = (between: string): string =>
      `"\${setting_flags[@]}": ${runTime} "\${dispatch_identity_listener_env[@]}" ${between} "\${dispatch_identity_dispatch_env[@]}"`;
    const pushEnv = `"\${push_env[@]}": ${runTime} "$rules_var=$rule_file" "$rules_var" "$rules_var=$missing_rule_file" "$rules_var=$unparseable_rule_file"`;
    const daemon = `"\${daemon[@]}": ${runTime} "$work/legion" "$work/legion.yaml" "$app_proxy_write_profile" "$repo" "\${role_issue:+$role_issue: }the Claude Code test deployment (scripts/e2e/claude-backend-tmux.sh) runs its Legion daemon as the implement App on $repo through the airlock proxy" "$airlock_bundle" "\${daemon[@]}" mention "daemon" mention "--daemon-log" ${writers('unset "${role_environment_dropped[@]}"', "arithmetic $$", "arithmetic $(date +%s)", "local _env=$2", "arithmetic $1")}`;
    const envCommands: { at: string; words: string[]; options: string[] }[] = [
      // $1 is the built Go plan-driver binary; the remaining words are its test flags.
      {
        at: "scripts/e2e/approved-version-news.sh:697",
        words: ['"$1"', '"^$sessions_test\\$"'],
        options: ["-part-two-plan", "-test.count=1", "-test.run"],
      },
      // These two commands are the run's listener and Dispatch binaries.
      {
        at: "scripts/e2e/claude-backend-tmux.sh:571",
        words: ['"$work/envoy-listener"'],
        options: [],
      },
      {
        at: "scripts/e2e/claude-backend-tmux.sh:588",
        words: ['"$work/envoy-dispatch"'],
        options: [],
      },
      // The CLI helper passes arguments after its Legion binary; the token is a file path.
      {
        at: "scripts/e2e/clean-session-stop-tmux.sh:515",
        words: ['"$@"', '"$work/bin/legion"', '"$work/legion.yaml"', '"$work/operator-token"'],
        options: ["--config", "--operator-token-file"],
      },
      // The profile helper invokes the installed Oh My Pi binary with its caller's arguments.
      {
        at: "scripts/e2e/clean-session-stop-tmux.sh:722",
        words: ['"$@"', '"$omp_bin"'],
        options: [],
      },
      // This start invokes Legion; its settings have already ended before the binary path.
      {
        at: "scripts/e2e/clean-session-stop-tmux.sh:865",
        words: ['"$work/bin/legion"'],
        options: [],
      },
      // The control client invokes Oh My Pi with an extension path and RPC mode.
      {
        at: "scripts/e2e/clean-session-stop-tmux.sh:944",
        words: ['"$omp_bin"', '"$work/pi-envoy"'],
        options: ["--extension", "--mode"],
      },
      // The Claude bridge invokes the run's Claude executable with stream-input flags.
      {
        at: "scripts/e2e/envoy-session-delivery.sh:1257",
        words: ['"$work/bin/claude"'],
        options: ["--input-format", "-p"],
      },
      // This Oh My Pi session uses the installed extension path and RPC mode.
      {
        at: "scripts/e2e/envoy-session-states.sh:963",
        words: ['"$omp_bin"', '"$work/pi-envoy"'],
        options: ["--extension", "--mode"],
      },
      // The Codex stand-in takes plugin/cwd paths and two log-file paths, not setting values.
      {
        at: "scripts/e2e/lib/codex-host.sh:96",
        words: [
          '"$base/cwd"',
          '"$installed"',
          '"$work/codex-bin/codex"',
          '"$work/logs/$label-hooks.jsonl"',
          '"$work/logs/$label-server.err"',
        ],
        options: ["--cwd", "--hook-log", "--plugin", "--stderr"],
      },
      // The e2e Go driver takes a test-name pattern and ordinary Go test flags.
      {
        at: "scripts/e2e/lib/live-rig.sh:376",
        words: ['"$driver"', '"$pattern"'],
        options: [
          "-test.count=1",
          "-test.run",
          '-test.timeout="${LIVE_RIG_TEST_TIMEOUT:-90m}"',
          "-test.v",
        ],
      },
      // $1 is this proof's compiled Go plan driver, as in approved-version-news.sh.
      {
        at: "scripts/e2e/merger-queued-conflict.sh:228",
        words: ['"$1"', '"^$driver_test\\$"'],
        options: ["-merger-queued-plan", "-test.count=1", "-test.run"],
      },
      // $real_git is this file's /usr/bin/git; the identity settings before it are no secrets.
      {
        at: "scripts/e2e/leak-guard-image-probe.sh:365",
        words: ['"$real_git"'],
        options: [],
      },
      // The selected jj binary reads the copied workspace's operation log.
      {
        at: "scripts/e2e/pack-memory-probe.sh:1376",
        words: ['"$each_ws"', '"$jj"'],
        options: ["--ignore-working-copy", "-R"],
      },
    ];
    expect(unreadableStarts()).toEqual(
      [
        `scripts/e2e/claude-backend-tmux.sh:571: "\${app_key_unsets[@]}": ${notWritten}`,
        `scripts/e2e/claude-backend-tmux.sh:571: "\${dispatch_identity_listener_env[@]}": ${notWritten}`,
        `scripts/e2e/claude-backend-tmux.sh:588: "\${app_key_unsets[@]}": ${notWritten}`,
        `scripts/e2e/claude-backend-tmux.sh:588: "\${dispatch_identity_dispatch_env[@]}": ${notWritten}`,
        `scripts/e2e/claude-backend-tmux.sh:682: "\${app_key_unsets[@]}": ${notWritten}`,
        // The daemon array holds a binary, config and proxy-run arguments, not settings.
        // Its other mentions are a self-copy, the service label and --daemon-log.
        `scripts/e2e/claude-backend-tmux.sh:682: ${daemon}`,
        // listener_settings' ENVOY_API_TOKEN is a --setting among start_kept's own options, so its
        // value reaches the listener through the environment; the other settings are paths and ports.
        `scripts/e2e/clean-session-stop-tmux.sh:806: "\${setting_flags[@]}": ${runTime} ${stopWriters}`,
        `scripts/e2e/dispatch-live-stop.sh:380: ${identityIn(liveStopWriters)}`,
        `scripts/e2e/dispatch-live-stop.sh:396: ${identityIn(liveStopWriters)}`,
        `scripts/e2e/dispatch-session-settings.sh:297: ${identityIn(settingsWriters)}`,
        `scripts/e2e/dispatch-session-settings.sh:316: ${identityIn(settingsWriters)}`,
        // These --plugin-dir arguments are paths to the installed plugin.
        `scripts/e2e/envoy-session-delivery.sh:1257: "\${plugin_dirs[@]}": ${runTime} "$claude_plugin" "$claude_plugin/legion" ${deliveryWriters}`,
        // replay_flag is empty or holds --replay-user-messages; its other mention is a log note.
        `scripts/e2e/envoy-session-delivery.sh:1257: "\${replay_flag[@]}": ${runTime} mention "\${replay_flag[*]:-without --replay-user-messages}" ${deliveryWriters}`,
        `scripts/e2e/envoy-session-states.sh:1673: ${identityIn(statesWriters)}`,
        `scripts/e2e/envoy-session-states.sh:760: ${identityIn(statesWriters)}`,
        `scripts/e2e/envoy-session-states.sh:784: ${identityIn(statesWriters)}`,
        `scripts/e2e/envoy-session-states.sh:826: ${identityIn(statesWriters)}`,
        `scripts/e2e/leak-guard-image-probe.sh:430: ${pushEnv}`,
        `scripts/e2e/leak-guard-image-probe.sh:431: ${pushEnv}`,
        `scripts/e2e/leak-guard-image-probe.sh:432: ${pushEnv}`,
        `scripts/e2e/leak-guard-image-probe.sh:433: ${pushEnv}`,
        `scripts/e2e/leak-guard-image-probe.sh:434: ${pushEnv}`,
        `scripts/e2e/leak-guard-image-probe.sh:435: ${pushEnv}`,
        `scripts/e2e/leak-guard-image-probe.sh:436: ${pushEnv}`,
        `scripts/e2e/leak-guard-image-probe.sh:437: ${pushEnv}`,
        `scripts/e2e/leak-guard-image-probe.sh:438: ${pushEnv}`,
        `scripts/e2e/lib/codex-host.sh:96: "\${broker_env[@]}": ${notWritten}`,
        `scripts/e2e/lib/codex-host.sh:96: "\${told_env[@]}": ${notWritten}`,
        // Callers give kubeconfig/context, image, work/result paths and repository/branch names.
        `scripts/e2e/lib/kind-sandbox.sh:157: "\${options[@]}": ${runTime} "$1"`,
        // These internal calls forward the wrapper's option tail. Current callers use exports
        // for secret settings and --env for port values; the tail itself remains unread.
        `scripts/e2e/lib/rig.sh:223: start "\${@:4}": an option word this reader does not read exactly`,
        `scripts/e2e/lib/rig.sh:292: start "\${@:4}": an option word this reader does not read exactly`,
        // _options holds helper options; --setting values are removed and exported instead.
        `scripts/e2e/lib/rig.sh:269: "\${_options[@]}": ${runTime} "$1" ${rigWriters}`,
        // _run calls python or exec_with_env, whose settings are shell-function arguments.
        // The transitive _settings count is metadata, not a setting value in argv.
        `scripts/e2e/lib/rig.sh:269: "\${_run[@]}": ${runTime} "$2" mention "\${#_settings[@]}" ${rigWriters} "$_python"`,
        // passed holds --pass and validated variable names, never their values.
        `scripts/e2e/lib/rig.sh:269: "\${passed[@]}": ${runTime} "\${2%%=*}" ${rigWriters}`,
        // broker_env holds the secrets broker's URL, identity kind and token-file path; omp_auth is
        // told_env, none or NATS_AUTH=broker; claude_flags is none or --withhold-inbox-answers true.
        `scripts/e2e/nats-callout-sessions.sh:581: "\${broker_env[@]}": ${runTime} ${calloutWriters}`,
        `scripts/e2e/nats-callout-sessions.sh:581: "\${omp_auth[@]}": ${runTime} ${calloutWriters}`,
        `scripts/e2e/nats-callout-sessions.sh:606: "\${claude_flags[@]}": ${runTime} ${calloutWriters}`,
        `scripts/e2e/nats-callout-sessions.sh:909: "\${broker_env[@]}": ${runTime} ${calloutWriters}`,
        // The runtime word comes from session_unsets: -u and names from compgen -e.
        `scripts/e2e/plan-pointer-drive.sh:457: "\${session_env[@]}": ${runTime} "$name" ${planWriters}`,
        `scripts/e2e/plan-pointer-drive.sh:482: "\${session_env[@]}": ${runTime} "$name" ${planWriters}`,
        // envs is empty or the storage emulator's address and the fixture bucket's name.
        `scripts/e2e/repository-cache-burst-probe.sh:950: "\${envs[@]}": ${runTime} ${writers("arithmetic $2", "arithmetic ${EPOCHREALTIME/./}", "arithmetic $n")}`,
        // pane_home is env with two -u, the run's HOME and PATH.
        `scripts/e2e/stage1-skeleton.sh:415: "\${pane_home[@]}": ${runTime} ${stageWriters}`,
        `scripts/e2e/stage1-skeleton.sh:438: "\${pane_home[@]}": ${runTime} ${stageWriters}`,
        `scripts/e2e/stage1-skeleton.sh:532: "\${pane_home[@]}": ${runTime} ${stageWriters}`,
        `scripts/e2e/stage1-skeleton.sh:566: "\${pane_home[@]}": ${runTime} ${stageWriters}`,
        ...envCommands.flatMap(({ at, words, options }) => [
          ...words.map((word) => `${at}: env ${word}: a word this reader does not read exactly`),
          ...options.map(
            (option) => `${at}: env ${option}: an option this reader does not read exactly`
          ),
        ]),
      ].sort()
    );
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
  // array the file does not write out is refused by name wherever it is spliced.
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
        expect(unreadableStarts(tree)).toEqual([
          'scripts/e2e/setting-array.sh:6: "${unknown[@]}": an array this file does not write out, whose settings are known only at run time',
        ]);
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

  // An array copied from another is read through that one where the file writes it out; one whose
  // words the shell makes at run time, a command substitution, a mapfile or a splice of an array
  // the file does not write out, cannot be read, so a start that splices it is refused by name.
  test("control: an array copied from a written-out one is read through it, and one filled at run time is refused", () => {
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
          ].join("\n"),
        },
      ],
      (tree) => {
        expect(startsWithSecretArguments(tree)).toEqual([
          "scripts/e2e/copied-arrays.sh:4: DATABASE_URL (through ${copied[@]})",
        ]);
        expect(unreadableStarts(tree)).toEqual([
          'scripts/e2e/copied-arrays.sh:11: "${blind[@]}": an array whose words come at run time, from "${unknown[@]}"',
          'scripts/e2e/copied-arrays.sh:6: "${made[@]}": an array whose words come at run time, from $(cmd)',
          'scripts/e2e/copied-arrays.sh:9: "${read_in[@]}": an array whose words come at run time, from mention "read_in"',
        ]);
      }
    );
  });

  // An env reads its settings from every word before its command. An array its file writes out,
  // and a setting given only where a variable is set, can be read; an array the file does not
  // write out, and an expansion outside quotes, give settings known only at run time, so the env
  // is refused by name and never read as clean.
  test("control: an env that splices a written-out array is named, and one whose settings come at run time is refused", () => {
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
          ].join("\n"),
        },
      ],
      (tree) => {
        expect(startsWithSecretArguments(tree)).toEqual([
          "scripts/e2e/env-forms.sh:3: DATABASE_URL (through ${settings[@]})",
          "scripts/e2e/env-forms.sh:6: DISPATCH_TOKEN",
        ]);
        expect(unreadableStarts(tree)).toEqual([
          'scripts/e2e/env-forms.sh:4: "${unknown[@]}": an array this file does not write out, whose settings are known only at run time',
          "scripts/e2e/env-forms.sh:5: env $words: an expansion outside quotes, which may split into settings known only at run time",
        ]);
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

// One planted tree per refusal class, with all of its unread words named.
// The same controls run against an older reader without changing their assertions.
describe("default-deny start settings controls", () => {
  const variableName = "a setting whose name is a variable, known only at run time";
  const unreadName = "a setting whose name this reader does not read exactly";
  const option = "an option this reader does not read exactly";
  const glued = "a glued setting option this reader does not read exactly";
  const spliceOperator = "an array splice whose operator this reader does not read exactly";
  const runtimeArray = "an array whose words come at run time, from";
  const cases: { title: string; lines: string[]; names: string[]; refused: string[] }[] = [
    {
      title: "names in quoted pieces are refused",
      lines: [
        'env "DATABASE_URL"="$u" "$bin"',
        "env 'DISPATCH_TOKEN'=\"$t\" cmd",
        'env DATABASE_"URL"="$u" "$bin"',
      ],
      names: [],
      refused: [
        `2: env "DATABASE_URL"="$u": ${unreadName}`,
        `3: env 'DISPATCH_TOKEN'="$t": ${unreadName}`,
        `4: env DATABASE_"URL"="$u": ${unreadName}`,
      ],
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
      names: ["8: DISPATCH_TOKEN", "9: DISPATCH_TOKEN"],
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
      title: "env string-splitting options are refused",
      lines: [
        'x="DISPATCH_TOKEN=$t cmd"',
        'env -S "$x"',
        'env -S"DISPATCH_TOKEN=$t cmd"',
        'env --split-string="DISPATCH_TOKEN=$t cmd"',
      ],
      names: [],
      refused: [
        '3: env "$x": a word this reader does not read exactly',
        `3: env -S: ${option}`,
        `4: env -S"DISPATCH_TOKEN=$t cmd": ${option}`,
        `5: env --split-string="DISPATCH_TOKEN=$t cmd": ${option}`,
      ],
    },
    {
      title: "glued docker and helper setting options are never read as clean",
      lines: [
        'docker run -eDATABASE_URL="$u" "$image"',
        'docker run -de DATABASE_URL="$u" "$image"',
        'start_held svc port FD --env=DATABASE_URL="$u" -- "$bin"',
        'docker create --env=DISPATCH_TOKEN="$t" "$image"',
      ],
      names: ["2: DATABASE_URL", "3: DATABASE_URL", "5: DISPATCH_TOKEN"],
      refused: [
        `2: -eDATABASE_URL="$u": ${glued}`,
        `4: --env=DATABASE_URL="$u": ${glued}`,
        `5: --env=DISPATCH_TOKEN="$t": ${glued}`,
      ],
    },
    {
      title: "clustered builtin options and nested element indices refuse runtime fills",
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
      names: [],
      refused: [
        '4: "${a[@]}": ' + runtimeArray + ' mention "-aa" mention "-ar" mention "a"',
        '7: "${r[@]}": ' + runtimeArray + ' mention "-ar"',
        '10: "${m[@]}": ' + runtimeArray + ' mention "m"',
        '13: "${e[@]}": ' + runtimeArray + ' e[…]= mention "${#e[@]}"',
      ],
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
      refused: [
        '5: "${a[@]}": ' +
          runtimeArray +
          ' mention "-aa" mention "a" writer "read \\"$flags\\"" writer "mapfile \\"$flags\\""',
        '8: "${a[@]}": ' +
          runtimeArray +
          ' mention "-aa" mention "a" writer "read \\"$flags\\"" writer "mapfile \\"$flags\\""',
      ],
    },
    {
      title: "unread splice operators are refused both directly and through a copied array",
      lines: [
        'a=(DATABASE_URL="$u")',
        'env -i "${a[@]:0}" "$bin"',
        'env -i "${a[@]:-}" "$bin"',
        'env -i "${a[@]@Q}" "$bin"',
        'x=("${a[@]:1}")',
        'env -i "${x[@]}" "$bin"',
      ],
      names: [],
      refused: [
        '3: "${a[@]:0}": ' + spliceOperator,
        '4: "${a[@]:-}": ' + spliceOperator,
        '5: "${a[@]@Q}": ' + spliceOperator,
        '7: "${x[@]}": ' + runtimeArray + ' "${a[@]:1}"',
      ],
    },
    {
      title: "unknown word sources are refused in env and in arrays",
      lines: [
        'x="DISPATCH_TOKEN=$t"',
        'a=("$x")',
        'env -i "${a[@]}" "$bin"',
        'set -- "DISPATCH_TOKEN=$t"',
        'env -i "$@" "$bin"',
        'b=("$@")',
        'env -i "${b[@]}" "$bin"',
      ],
      names: [],
      refused: [
        '4: "${a[@]}": ' + runtimeArray + ' "$x"',
        '6: env "$@": a word this reader does not read exactly',
        '8: "${b[@]}": ' + runtimeArray + ' "$@"',
      ],
    },
  ];
  for (const control of cases) {
    test(`control: ${control.title}`, () => {
      const path = "scripts/e2e/refusal-class.sh";
      inTree([{ path, text: control.lines.join("\n") }], (tree) => {
        expect(unreadable(tree)).toEqual([]);
        expect(startsWithSecretArguments(tree)).toEqual(
          control.names.map((name) => `${path}:${name}`)
        );
        expect(unreadableStarts(tree)).toEqual(
          control.refused.map((why) => `${path}:${why}`).sort()
        );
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

describe("the start reader's grammar refuses unsupported input", () => {
  const secret = ["DISPATCH", "TOKEN"].join("_");

  test("control: unresolved words are refused where settings or commands can stand", () => {
    const forms = [
      [`payload="${secret}=$token"`, 'env "$payload" true'],
      [`payload="${secret}=$token"`, "name=payload", 'env "${!name}" true'],
      [`payload=("${secret}=$token")`, 'env "${payload[0]}" true'],
      [`payload="${secret}=$token"`, 'env "prefix$payload" true'],
    ];
    for (const lines of forms) {
      inTree([{ path: "scripts/e2e/unread-env-command.sh", text: lines.join("\n") }], (tree) => {
        expect(unreadable(tree)).toEqual([]);
        expect(unreadableStarts(tree)).toEqual([
          `scripts/e2e/unread-env-command.sh:${lines.length + 1}: env ${lines.at(-1)!.slice(4, -5)}: a word this reader does not read exactly`,
        ]);
      });
    }
    inTree(
      [
        {
          path: "scripts/e2e/unread-wrapper-option.sh",
          text: `payload="--env=${secret}=$token"\nstart_held svc port FD "$payload" -- true`,
        },
      ],
      (tree) => {
        expect(unreadableStarts(tree)).toEqual([
          'scripts/e2e/unread-wrapper-option.sh:3: start "$payload": an option word this reader does not read exactly',
        ]);
      }
    );
    inTree(
      [
        {
          path: "scripts/e2e/literal-env-command.sh",
          text: 'readonly command=/usr/bin/true\nenv "$command"\nenv /usr/bin/true',
        },
      ],
      (tree) => {
        expect(startsWithSecretArguments(tree)).toEqual([]);
        expect(unreadableStarts(tree)).toEqual([]);
      }
    );
  });

  test("control: Docker reads every piece of an option before consuming the next word", () => {
    for (const option of [`-e"${secret}=$token"`, `-de'${secret}'="$token"`, '-e"$payload"']) {
      inTree(
        [
          {
            path: "scripts/e2e/attached-docker-setting.sh",
            text: `payload="${secret}=$token"\ndocker run ${option} image`,
          },
        ],
        (tree) => {
          expect(unreadable(tree)).toEqual([]);
          expect(unreadableStarts(tree)).toEqual([
            `scripts/e2e/attached-docker-setting.sh:3: ${option}: a glued setting option this reader does not read exactly`,
          ]);
        }
      );
    }
    inTree(
      [
        {
          path: "scripts/e2e/split-option-pieces.sh",
          text: `payload="${secret}=$token true"\nenv ""-S "$payload"`,
        },
      ],
      (tree) => {
        expect(unreadableStarts(tree)).toEqual(
          [
            'scripts/e2e/split-option-pieces.sh:3: env ""-S: an option this reader does not read exactly',
            'scripts/e2e/split-option-pieces.sh:3: env "$payload": a word this reader does not read exactly',
          ].sort()
        );
      }
    );
    inTree(
      [
        {
          path: "scripts/e2e/split-wrapper-option.sh",
          text: `payload="${secret}=$token"\nstart_held svc port FD --e"nv=$payload" -- true`,
        },
      ],
      (tree) => {
        expect(unreadableStarts(tree)).toEqual([
          'scripts/e2e/split-wrapper-option.sh:3: --e"nv=$payload": a glued setting option this reader does not read exactly',
        ]);
      }
    );
    inTree(
      [
        {
          path: "scripts/e2e/literal-docker-setting.sh",
          text: "docker run -e 'PATH' --env 'LC_ALL=C' image",
        },
      ],
      (tree) => {
        expect(startsWithSecretArguments(tree)).toEqual([]);
        expect(unreadableStarts(tree)).toEqual([]);
      }
    );
  });

  test("control: Docker's executable is recognized before its global options are read", () => {
    inTree(
      [
        {
          path: "scripts/e2e/unknown-docker-prefix.sh",
          text: `docker --unread-prefix argument run -e ${secret}="$token" image`,
        },
      ],
      (tree) => {
        expect(unreadableStarts(tree)).toEqual([
          "scripts/e2e/unknown-docker-prefix.sh:2: docker --unread-prefix: a command prefix this reader does not read exactly",
        ]);
      }
    );
    for (const prefix of ["--host endpoint", "-H endpoint", "--context context"]) {
      inTree(
        [
          {
            path: "scripts/e2e/literal-docker-prefix.sh",
            text: `docker ${prefix} run -e ${secret}="$token" image\ndocker ${prefix} create -e LC_ALL=C image`,
          },
        ],
        (tree) => {
          expect(startsWithSecretArguments(tree)).toEqual([
            `scripts/e2e/literal-docker-prefix.sh:2: ${secret}`,
          ]);
          expect(unreadableStarts(tree)).toEqual([]);
        }
      );
    }
  });

  // The array's name is built at run time, so no literal word of the file mentions it: only the
  // computed-name rule (computedTargetsReadEveryArray) can see that the writer may reach it.
  test("control: a writer whose target name is computed refuses every array of its file", () => {
    const forms = [
      `printf -v "$target[0]" '%s' "${secret}=$token"`,
      `read -ra "$target" <<<"${secret}=$token"`,
      `mapfile -t "$target" < <(printf '%s\\n' "${secret}=$token")`,
      `declare -n ref=$target; ref+=("${secret}=$token")`,
      `eval "$target+=(${secret}=\\$token)"`,
    ];
    for (const form of forms) {
      inTree(
        [
          {
            path: "scripts/e2e/computed-writer.sh",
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
          // The source scan refuses an eval of its own as well; the start reader refuses the splice.
          expect(unreadable(tree)).toEqual(
            form.startsWith("eval")
              ? [
                  `scripts/e2e/computed-writer.sh:6: ${form}: eval runs text this scan does not parse, which may source a library`,
                ]
              : []
          );
          const refused = unreadableStarts(tree);
          expect({ form, refused: refused.length }).toEqual({ form, refused: 1 });
          expect(refused[0]).toStartWith(
            'scripts/e2e/computed-writer.sh:7: "${settings[@]}": an array whose words come at run time, from writer '
          );
        }
      );
    }
  });

  test("control: an unsupported array mention invalidates a literal initial assignment", () => {
    const forms = [
      `builtin read -a settings <<<"${secret}=$token"`,
      `command mapfile settings < <(printf '%s\\n' "${secret}=$token")`,
      `read 'settings[0]' <<<"${secret}=$token"`,
      `printf -v 'settings[0]' '%s' "${secret}=$token"`,
      `declare -n ref=settings; ref+=("${secret}=$token")`,
      `fill() { local -n ref=settings; ref+=("${secret}=$token"); }; fill`,
      "unknown_writer settings",
    ];
    for (const form of forms) {
      inTree(
        [
          {
            path: "scripts/e2e/array-mention.sh",
            text: `settings=()\n${form}\nenv "\${settings[@]}" true`,
          },
        ],
        (tree) => {
          expect(unreadable(tree)).toEqual([]);
          const refused = unreadableStarts(tree);
          expect(refused.length).toBeGreaterThan(0);
          expect(
            refused.every((line) =>
              line.startsWith('scripts/e2e/array-mention.sh:4: "${settings[@]}":')
            )
          ).toBe(true);
        }
      );
    }
  });
});
