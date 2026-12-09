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
 *  settings, and no process an argument holding one, against the same starts written the old way,
 *  which are the controls that the reader sees a leak when there is one. The second reads every e2e
 *  script, and every file one sources, for a start that still writes a secret in its arguments and
 *  names the file and line of each. The third plants trees of its own and holds that scan to the
 *  shapes it must find and the ones it must leave alone.
 *
 *  What the first group reads, and so what it can see. A `python3` and an `env` first on the
 *  driver's PATH each append their own /proc/self/cmdline to a file and then exec the real program
 *  (`exec -a`), so the real helper and the real env still run and what each was given is kept; and
 *  the service's own /proc/<pid>/cmdline, and that of every process under it, is read while it
 *  runs. That is every program these starts run, but not every program a start could run: a
 *  start that handed its settings to some other program's arguments, a long-lived `bash -c`
 *  among them, would leak where these rows do not look. The scan does not see it either: it reads
 *  the starts it knows by name, the rig's wrappers, `held-port.py exec`, `docker run`, `env -i` and
 *  `env NAME=value`.
 */

import { describe, expect, test } from "bun:test";
import { execFileSync, spawnSync } from "node:child_process";
import { chmodSync, mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join, relative } from "node:path";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { libRowBoundMs, rowWaits } from "./row-waits";
import { controlPlantMark } from "./script-functions";
import { type SourceScan, scanSources } from "./source-scan";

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
  // The old shape of a plain start, which is the control: `env -i NAME=value… command` puts each
  // value in env's own arguments, where the reader must find the sentinel. Without this the
  // row's clean readings below would say nothing about the reader.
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

  // The control for the held shape: the same start written the old way, which the reader must find
  // in held-port.py's own arguments, where it stays until the helper execs.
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

/** A start that hands a command its settings: the rig's wrappers, held-port.py's exec, or `env`,
 *  clearing the environment (`env -i`) or adding to it (`env NAME=value command`). Each gives them
 *  as arguments unless they are a wrapper's own --setting (settingsHeld). */
const startsACommand =
  /(?<![\w-])(?:start_held|start_kept|start_process)\s|held-port\.py["']?\s+exec\b|\$\{?(?:HELD_PORT|held_port)\}?["']?\s+exec\b|(?<![\w-])env\s+(?:-i\b|(?=["']?[A-Za-z_][A-Za-z0-9_]*=))/;
/** The rig's wrappers that take --setting among their own options. */
const settingWrapper = /^start_(?:held|kept)\s/;
/** Every setting written as an argument, with the --setting before it where there is one, and its
 *  value up to the next blank. A `--pass NAME` gives the name alone and is none; a
 *  `--pass NAME=value` gives the value. */
const assignment = /(?:^|\s)(--setting)?\s*["']?([A-Z][A-Z0-9_]*)=(\S*)/g;
/** A name whose value is a credential: a URL carrying a password, a bearer, a key or a seed. A
 *  name ending in _FILE is a path to one, which is why the scripts hand those. */
const secretName = /(?:DATABASE_URL|DSN|TOKEN|PASSWORD|SECRET|PEM|PEM_B64|SEED|_KEY)$/;

/** `docker run` or `docker create`: -e and --env give the container a setting, and docker holds
 *  it in its own arguments until the container has it, an image pull included. */
const dockerStart = /(?<![\w-])docker\s+(?:container\s+)?(?:run|create)\b/;
/** A -e or --env that gives a name a value. `-e NAME` alone, whose value docker reads from its
 *  own environment, gives none. */
const dockerSetting = /(?:^|\s)(?:-e|--env)(?:\s+|=)["']?([A-Z][A-Z0-9_]*)=(\S*)/g;

/** The secret-named settings one logical line gives a command as its arguments, in order. A value
 *  written whole in the script's text is in the repository already, so only one the shell expands
 *  is counted. */
function secretArgumentNames(text: string): string[] {
  if (text.trimStart().startsWith("#")) return [];
  const names: string[] = [];
  const docker = dockerStart.exec(text);
  if (docker !== null)
    for (const hit of text.slice(docker.index + docker[0].length).matchAll(dockerSetting)) {
      const name = hit[1] ?? "";
      if (secretName.test(name) && /[$`]/.test(hit[2] ?? "")) names.push(name);
    }
  const match = startsACommand.exec(text);
  if (match !== null) {
    const rest = text.slice(match.index + match[0].length);
    names.push(...settingsHeld(rest, settingWrapper.test(match[0]) ? optionsEnd(rest) : 0));
  }
  return [...new Set(names)];
}

/** Where a wrapper's own options end in `text`, the words after its name: at the first standalone
 *  `--`, after which every word is the service's own argument, or at the end where none is. */
function optionsEnd(text: string): number {
  const dashes = /(?:^|\s)--(?=\s|$)/.exec(text);
  return dashes === null ? text.length : dashes.index;
}

/** The secret-named settings `text` gives as `NAME=value`, but for each --setting that stands
 *  before `exemptBefore`, among a wrapper's own options, which gives its value through the
 *  environment, and for each value written whole in the script's text, with no quote, expansion
 *  or escape, which the repository holds already (`JJ_RANDOMNESS_SEED=100`). */
function settingsHeld(text: string, exemptBefore: number): string[] {
  return [...text.matchAll(assignment)]
    .filter((hit) => hit[1] !== "--setting" || (hit.index ?? 0) >= exemptBefore)
    .filter((hit) => /["'$`\\]/.test(hit[3] ?? ""))
    .map((hit) => hit[2] ?? "")
    .filter((name) => secretName.test(name));
}

/** Each array a script assigns (`name=(…)`, `name+=(…)`) whose text holds a secret-named setting
 *  other than a --setting, with those settings: a start that splices `"${name[@]}"` gives each of
 *  them as an argument, though its own line names none. A --setting in an array is read as one
 *  for a wrapper's own options. */
function secretArrays(lines: string[]): Map<string, string[]> {
  const arrays = new Map<string, string[]>();
  for (let index = 0; index < lines.length; index++) {
    const { text, last } = logicalLine(lines, index);
    index = last;
    const opened =
      /^\s*(?:(?:local|declare|typeset)\s+(?:-[a-zA-Z]+\s+)*)?([A-Za-z_][A-Za-z0-9_]*)\+?=\((.*)\)\s*$/s.exec(
        text
      );
    if (opened === null) continue;
    const held = settingsHeld(opened[2] ?? "", Number.POSITIVE_INFINITY);
    if (held.length > 0)
      arrays.set(opened[1] ?? "", [...(arrays.get(opened[1] ?? "") ?? []), ...held]);
  }
  return arrays;
}

/** The logical line starting at `lines[from]`: its backslash continuations joined, and, where it
 *  opens a settings array (`name=(`), every line to the one that closes it, so an array written
 *  over several lines is read as the one command it stands for. Answers the text and the index of
 *  its last line. */
function logicalLine(lines: string[], from: number): { text: string; last: number } {
  let text = lines[from] ?? "";
  let index = from;
  const open = (of: string): number =>
    (of.match(/\(/g) ?? []).length - (of.match(/\)/g) ?? []).length;
  const array = /^\s*[A-Za-z_][A-Za-z0-9_]*(?:\+)?=\(/.test(text);
  while (index + 1 < lines.length) {
    if (text.endsWith("\\")) {
      index++;
      text = `${text.slice(0, -1)} ${lines[index]}`;
      continue;
    }
    if (array && open(text) > 0) {
      index++;
      text = `${text} ${lines[index]}`;
      continue;
    }
    break;
  }
  return { text, last: index };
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
    // like any other, so the scan reads it too.
    const scripts = [join(tree, "scripts", "e2e"), join(tree, "scripts", "e2e", "lib")]
      .flatMap((dir) => readdirSync(dir).map((name) => join(dir, name)))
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

/** Every source command of a scanned file whose file the scan cannot name, with why. Such a file
 *  is never read, so a start that leaks inside it is unseen: the scan refuses these rather than
 *  passing over them. */
function unreadable(tree: string = repoRoot): string[] {
  return scanOf(tree).refused;
}

/** Every start among the scanned files whose arguments carry a setting named for a secret, its
 *  own or one an array it splices holds, as `file:line: NAMES`. */
function startsWithSecretArguments(tree: string = repoRoot): string[] {
  const found: string[] = [];
  for (const path of scanned(tree)) {
    const name = relative(tree, path);
    const lines = readFileSync(path, "utf8").split("\n");
    const arrays = secretArrays(lines);
    for (let index = 0; index < lines.length; index++) {
      const first = index;
      const { text, last } = logicalLine(lines, index);
      index = last;
      const names = secretArgumentNames(text);
      const starts =
        !text.trimStart().startsWith("#") && (startsACommand.test(text) || dockerStart.test(text));
      if (starts)
        for (const [array, held] of arrays)
          if (new RegExp(String.raw`\$\{${array}\[[@*]\]\}`).test(text))
            for (const secret of held) names.push(`${secret} (through \${${array}[@]})`);
      if (names.length > 0) found.push(`${name}:${first + 1}: ${names.join(" ")}`);
    }
  }
  return found;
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
    writeFileSync(join(tree, path), `#!/usr/bin/env bash\n${text}\n${controlPlantMark}\n`, {
      mode: /^scripts\/e2e\/[^/]+\.sh$/.test(path) ? 0o755 : 0o644,
    });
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
    ]);
    expect(
      [
        // The names alone, which is what the fix gives held-port.py.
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
