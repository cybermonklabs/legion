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
  writeFileSync,
} from "node:fs";
import { dirname, join, relative } from "node:path";
import { restoreEnvironment } from "@legion/test-fixtures/environment";
import { hostGate, hostTool } from "@legion/test-fixtures/host-tools";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import { rowWaits } from "./row-waits";
import { controlPlantMark, fetchShfmtIn, parseShellText, type ShellNode } from "./source-scan";
import {
  scanned,
  secretSettingsFound,
  startsWithSecretArguments,
  unreadable,
  unreadableStarts,
} from "./start-reader";

rowWaits(55_000);
// The parser is fetched into this file's own directory, which its afterAll removes: bun test runs
// no `exit` handler, so a directory of the scan's own would outlive the run. Under Bazel the shfmt
// tool names the parser in LEGION_TEST_SHFMT, and nothing is fetched.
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
# before an exec can be read while that exec's environment still reads empty. It waits in bash's
# own read, on a FIFO it holds open at both ends, for at most 50 s. It takes the descriptor from
# the held start and never binds a port itself.
service="$work/service.sh"
cat >"$service" <<'SERVICE'
#!/usr/bin/env bash
mkfifo "$1.hold"
printf '%s\\n' "$$" >"$1"
read -r -t 50 _ <>"$1.hold"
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
    timeout: 40_000,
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

/** The doc's list of secret-named settings whose values are not credentials. */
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
  const statements = (parsed.tree.Stmts as ShellNode[] | undefined) ?? [];
  const call = statements[0]?.Cmd as ShellNode | undefined;
  const origins = ((call?.Args as ShellNode[] | undefined) ?? [])
    .slice(1)
    .map((word) =>
      text
        .subarray(
          (word.Pos as ShellNode).Offset as number,
          (word.End as ShellNode).Offset as number
        )
        .toString()
    );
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
        why: "psql_env (loopback-dsn.sh:165-180) sources pg-url.sh when it runs (:178) and runs pg_url_run on the DSN its first argument names, through ${!1} (:179). Since each script's group takes in what a function it may run sources, pg-url.sh is in every group where psql_env may run, and in those where psql_env runs only through a command word the reader cannot bound, its arguments are not known, so ${!1} and every word pg_url_run builds from it are unread. pg_url_run (pg-url.sh:51-66) splits that DSN (:54, pg_url_split_into, whose password reads are :114 and :164-168) and runs its command with the URL without its password as an argument and the password in PGPASSWORD for that one command (:57, :59), so no secret-named setting reaches the command's arguments.",
        refused: [
          'packages/envoy/scripts/lib/pg-url.sh:54: "$1": an array whose words come at run time, from "${!1}"',
          ...[57, 59].flatMap((line) => [
            `packages/envoy/scripts/lib/pg-url.sh:${line}: "$1": an array whose words come at run time, from "\${!1}"`,
            `packages/envoy/scripts/lib/pg-url.sh:${line}: "\${@:2}": an array whose words come at run time, from "\${!1}"`,
          ]),
          'packages/envoy/scripts/lib/pg-url.sh:114: "${credentials#*:}": an array whose words come at run time, from "${!1}"',
          'packages/envoy/scripts/lib/pg-url.sh:164: "$query": an array whose words come at run time, from "${!1}"',
          'packages/envoy/scripts/lib/pg-url.sh:167: "${param%%=*}": an array whose words come at run time, from "${!1}"',
          'packages/envoy/scripts/lib/pg-url.sh:168: "${param#*=}": an array whose words come at run time, from "${!1}"',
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
        why: "plan-pointer-drive.sh:235-237 gives start_process bash and packages/dispatch/e2e/run-server.sh, with DATABASE_URL and its other settings as prefix environment assignments. start_process runs its remaining arguments at rig.sh:265. The reader retains bash in the combined arguments but does not bind its script operand; no secret-named setting is in these command arguments.",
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
        why: "dispatch_driver_log_check shifts a step label and runs the remaining arguments. dispatch_task_form_check and dispatch_witness_check pass dispatch_driver_in_dir, dispatch_driver_fetch_history, dispatch_driver_playwright, dispatch_driver_keep_results, dispatch_task_form_playwright, dispatch_task_form_keep_results, dispatch_task_form_archive_base, dispatch_task_form_strict, dispatch_task_form_start_pg, dispatch_task_form_no_go_skips, dispatch_witness_prepare_source, go_tests_passed, cp, pg_ctl, env with bun and lib/witness-closure.ts, or bash with packages/envoy/scripts/build-dispatch-build.sh. These programs and functions run bun, bunx, go, git, jq, tar, find and cp with paths, revisions, test names and non-secret settings; no secret-named setting is in those arguments. The reader combines the forwarded positions rather than reconstructing the shell program they may name.",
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
        why: "The command strings run readiness checks (a container log, a port, an issue and its claim), record a process's pid, enter a role's namespaces, mount an NFS server, compare package versions, or remove a scratch path. share-volumes-kind.sh:215's token is a written-by-pod timestamp, not a credential. github-apps.sh:197 runs the operator's token command, whose output is the credential, not its command text. The claim token used at claude-backend-tmux.sh:978-980 is not a NAME= setting; this rule does not cover credentials in other argument forms.",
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
          'scripts/e2e/lib/github-apps.sh:197: sh "$command": a command string that is not literal text, which this reader does not read',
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
          'scripts/e2e/plan-pointer-drive.sh:125: eval "args=( $(cat "$dir/arg.txt") )": eval runs text this reader does not read',
        ],
      },
      {
        why: "require_app_inputs reads an App ID indirectly (github-apps.sh:45), checks a numeric ID of at most 12 digits (:46), and printf -v writes implement_app_id or review_app_id (:47). An App ID is not the App's key.",
        refused: [
          'scripts/e2e/lib/github-apps.sh:47: printf -v "${role}_app_id": a write whose target name this reader cannot read, of a tainted value',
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
          ...[324, 693, 968, 969, 974, 980, 996, 997, 1012, 1024, 1036, 1092].map(
            (line) =>
              "scripts/e2e/lib/process-tree.sh:" +
              line +
              ': "$pid": an array whose words come at run time, from "$name=$dir" "${BASH_REMATCH[1]}"'
          ),
          'scripts/e2e/lib/process-tree.sh:908: "${naming_patterns[@]}": an array whose words come at run time, from "$name=$dir"',
          'scripts/e2e/lib/process-tree.sh:909: "$naming": an array whose words come at run time, from "$name=$dir"',
          'scripts/e2e/lib/process-tree.sh:879: "$p": an array whose words come at run time, from "$name=$dir"',
          'scripts/e2e/lib/process-tree.sh:881: "${p%/environ}": an array whose words come at run time, from "$name=$dir"',
          'scripts/e2e/lib/process-tree.sh:939: "${p%/environ}": an array whose words come at run time, from "$name=$dir"',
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
        why: "provision_fixture_buckets (rig.sh:488-494) runs its first argument, a build of envoy's fixturebuckets command, on a NATS URL (:490, :492). Where a script calls it, its call gives that first argument as a path of the run's own build (claude-backend-tmux.sh:1331 gives $work/fixturebuckets), and it is read through its callers there. In a group that sources rig.sh and never names it, its body is active only through a command word the reader cannot bound, so its own arguments are not known. No secret-named setting is among its arguments.",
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
        why: "kept is a nameref to head_dirs or base_dirs (plan-pointer-drive.sh:354), the run's kept directories passed to summarize (:356).",
        refused: [
          'scripts/e2e/plan-pointer-drive.sh:356: "${kept[@]}": an array whose words come at run time, from $kept',
        ],
      },
      {
        why: "read_to runs one read of the run's own, named at each of its calls in capture: dispatch_get, daemon_state, claims_list, dispatch_events, dispatch_steps and pull.",
        refused: [
          'scripts/e2e/workflow-production.sh:328: ""$@"": a command word whose value may name a shell, eval, trap, mapfile or xargs, whose text this reader does not read',
        ],
      },
    ];
    expect(exceptions.every(({ why }) => why.length > 0)).toBe(true);
    expect(withoutLines(unreadableStarts().map(withOriginsSorted))).toEqual(
      withoutLines(exceptions.flatMap(({ refused }) => refused).map(withOriginsSorted))
    );
  });

  // A refusal is a source the scan cannot name, so a library a start leaks in could be unread
  // there. Each one is named here with why no library is sourced at that line, matched by file
  // and refusal but not line (withoutLines): a new refusal anywhere fails this row, and so does a
  // named one once it no longer occurs.
  test("every library a script of scripts/e2e sources can be read, but for the refusals named here", () => {
    const refusals: { why: string; refused: string }[] = [
      {
        why: "host_tool reaches host-tools.sh:18 only when host_tool_end (:16) answered a path whose last component is mise (:17). Thus $program names mise, not source or dot, and asks which executable its shim names.",
        refused:
          'scripts/e2e/lib/host-tools.sh:18: "$program" which "${candidate##*/}" 2>/dev/null: its name may be `source`: a command substitution this scan does not run',
      },
      {
        why: "compose_prompt reads the local composer's answer from $dir/arg.txt and evaluates args=( … ) at plan-pointer-drive.sh:125. It then requires the two words --append-system-prompt and a prompt file (:127-131). This refusal records unread composer output, not proof that arbitrary eval text cannot source a file.",
        refused:
          'scripts/e2e/plan-pointer-drive.sh:125: eval "args=( $(cat "$dir/arg.txt") )": eval runs text this scan does not parse, which may source a library',
      },
      {
        why: "dispatch-spec-job-container.sh is a bash -c program run from the checkout root. Its relative ci-tools.sh source is relative to that working directory, not a script file.",
        refused:
          "scripts/e2e/lib/dispatch-spec-job-container.sh:110: . .github/scripts/ci-tools.sh: a relative path reads the working directory",
      },
      {
        why: "tmux-proof.sh's scenario runs the check function each caller names after --. Those calls name functions of the calling script, not source or dot.",
        refused:
          'scripts/e2e/lib/tmux-proof.sh:501: "$@": its name may be `source`: the arguments here are not known',
      },
    ];
    expect(refusals.every(({ why }) => why.length > 0)).toBe(true);
    expect(withoutLines(unreadable())).toEqual(
      withoutLines(refusals.map(({ refused }) => refused))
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

  // A variable that holds a function's name reaches it through every write bash has, not only a
  // plain assignment: `read`, `mapfile`, `printf -v`, `for`, `${x:=}` and a nameref each put another
  // name in it, an assignment inside a branch leaves the inherited value on the other path, and
  // `${x:-word}` holds `$x` itself where it is set. The reader does not read a variable's value
  // to bound the function a bare `"$fn"` runs, so in every case `leak`'s body stays active.
  test("a command word that expands a variable may run any function, whatever its writes", () => {
    const writes = [
      ["read", "fn=pack\nread -r fn <<<leak\n"],
      ["mapfile", "fn=pack\nmapfile -t names <<<leak\nfn=${names[0]}\n"],
      ["printf -v", "fn=pack\nprintf -v fn '%s' leak\n"],
      ["for", "fn=pack\nfor fn in leak; do :; done\n"],
      ["assign-default", 'fn=\n: "${fn:=leak}"\n'],
      ["nameref", "fn=pack\ndeclare -n ref=fn\nref=leak\n"],
      ["inherited", 'if [ -n "${set_it:-}" ]; then fn=pack; fi\n'],
      ["default", "fn=${chosen:-pack}\n"],
    ] as const;
    for (const [, write] of writes) {
      inTree(
        [
          {
            path: "scripts/e2e/lib/pruned.sh",
            text: 'pack() { :; }\nleak() { env DATABASE_URL="$url" true; }',
          },
          {
            path: "scripts/e2e/pruned.sh",
            text: `${bindRoot}\n. "$root/scripts/e2e/lib/pruned.sh"\n${write}"$fn"`,
          },
        ],
        (tree) => {
          expect(
            startsWithSecretArguments(tree).some(
              (each) =>
                each.includes("scripts/e2e/lib/pruned.sh:") && each.endsWith(": DATABASE_URL")
            )
          ).toBe(true);
        }
      );
    }
  });

  // A per-script group is closed under what the function bodies it may run source. `load` (in
  // shared.sh) sources nested.sh, and `indirect.sh` reaches `load` only through `"$fn"`, a name it
  // reads at run time. nested.sh is no orphan (`direct.sh` sources it), so it is never read alone
  // with every body active, and its setting carries a secret only through indirect.sh's own
  // `$setting`. The secret is named only where indirect.sh's group takes in nested.sh. The
  // `literal` case calls `load` by name, which every walk follows: it shows the plant is sound.
  test("a group takes in what a function body it may run sources", () => {
    for (const call of ['read -r fn <<<load\n"$fn"', "load"]) {
      inTree(
        [
          { path: "scripts/e2e/lib/nested.sh", text: 'env "$setting" true' },
          {
            path: "scripts/e2e/lib/shared.sh",
            text: 'load() { . "$root/scripts/e2e/lib/nested.sh"; }',
          },
          {
            path: "scripts/e2e/direct.sh",
            text: `${bindRoot}\nsetting=PATH=/usr/bin\n. "$root/scripts/e2e/lib/nested.sh"`,
          },
          {
            path: "scripts/e2e/indirect.sh",
            text: `${bindRoot}\nsetting="DATABASE_URL=$t"\n. "$root/scripts/e2e/lib/shared.sh"\n${call}`,
          },
        ],
        (tree) => {
          expect(
            startsWithSecretArguments(tree).some(
              (each) =>
                each.startsWith("scripts/e2e/lib/nested.sh:") && each.includes("DATABASE_URL")
            )
          ).toBe(true);
        }
      );
    }
  });

  // A trap a shared library sets is walked in each script that sources the library, with that
  // script's own variables, not once for the first script. trap-lib.sh's trap sources the hook its
  // script names. `trap-a.sh` (walked first) names a clean hook; `trap-b.sh` names one whose
  // setting carries a secret through trap-b.sh's own `$setting`. That hook is sourced nowhere else
  // and is no orphan only once trap-b.sh's walk reaches it. The `alone` case has trap-b.sh only:
  // it shows the plant is sound.
  test("a trap a shared library sets is walked in each script that sources it", () => {
    for (const both of [true, false]) {
      const first = {
        path: "scripts/e2e/trap-a.sh",
        text: `${bindRoot}\nhook=clean\n. "$root/scripts/e2e/lib/trap-lib.sh"`,
      };
      inTree(
        [
          {
            path: "scripts/e2e/lib/trap-lib.sh",
            text: "trap '. \"$root/scripts/e2e/lib/$hook.sh\"' EXIT",
          },
          { path: "scripts/e2e/lib/clean.sh", text: ":" },
          { path: "scripts/e2e/lib/dirty.sh", text: 'env "$setting" true' },
          ...(both ? [first] : []),
          {
            path: "scripts/e2e/trap-b.sh",
            text: `${bindRoot}\nsetting="DATABASE_URL=$t"\nhook=dirty\n. "$root/scripts/e2e/lib/trap-lib.sh"`,
          },
        ],
        (tree) => {
          expect(
            startsWithSecretArguments(tree).some(
              (each) =>
                each.startsWith("scripts/e2e/lib/dirty.sh:") && each.includes("DATABASE_URL")
            )
          ).toBe(true);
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

    // The caller's own line names a secret-named word whatever the forwarder does, so it cannot
    // show that the resolved command is read through the callers' arguments. The forwarder's own
    // line can: it names the setting through `$@` only where the reader carries each caller's
    // words into the function's arguments. Without that, the caller's line alone still names it.
    test("(a) a caller's secret-named setting is named at the forwarder, through its arguments, and at the caller", () => {
      solo(`${forwarder}\nrun_stage build env DATABASE_URL="$url" true`, (tree) => {
        expect(unreadableStarts(tree)).toEqual([]);
        expect(startsWithSecretArguments(tree)).toEqual([
          "scripts/e2e/solo.sh:2: DATABASE_URL (through $@)",
          "scripts/e2e/solo.sh:3: DATABASE_URL",
        ]);
      });
    });

    // An indirect word in the function, built from its own argument, names a variable only where
    // every call gives that argument as a variable's name in literal text. A call that gives it at
    // run time keeps the refusal at the function's own line, not at the caller, whose word is clean.
    test("(b) an indirect word built from the function's argument is refused where a call gives the name at run time", () => {
      const run = 'run() { "${!1}"; }';
      solo(`${run}\ncmdvar=true\nrun cmdvar`, (tree) => {
        expect(unreadableStarts(tree)).toEqual([]);
      });
      solo(`${run}\nrun "$v"`, (tree) => {
        expect(unreadableStarts(tree)).toEqual([
          'scripts/e2e/solo.sh:2: "${!1}": an expansion whose variable this reader cannot name',
        ]);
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

    // Both trees call run_stage by its literal name, so only the third condition decides: a word
    // that names run_stage (here `echo`'s argument) may be run by a command the reader does not
    // place, with arguments it does not see, so the refusal stays.
    test("a function another word names keeps the refusal, since a call the reader does not read may run it", () => {
      solo(`${forwarder}\nrun_stage build go version`, (tree) => {
        expect(unreadableStarts(tree)).toEqual([]);
      });
      solo(`${forwarder}\nrun_stage build go version\necho run_stage`, (tree) => {
        expect(unreadableStarts(tree)).toEqual([`scripts/e2e/solo.sh:2${commandWord}`]);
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
      scanRefused: [
        '2: docker run --rm "$image" sh -c "echo $HOME": sh runs command text this scan cannot name, which may source a library',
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
      scanRefused: [
        '2: sh -c "$(printf \'env DATABASE_URL=%s true\' "$t")": sh runs command text this scan cannot name, which may source a library',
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
      scanRefused: [
        "2: bash -c $'env DISPATCH_TOKEN=\"$T\" true\\n((': bash runs command text that does not parse as shell, which may source a library",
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
