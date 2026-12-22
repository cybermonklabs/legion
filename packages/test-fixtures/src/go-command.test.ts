import { expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { existsSync, readFileSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { goSpawnSync } from "./go-command";
import { temporaryDirectories } from "./temporary-directories";
import { temporaryTmpdir } from "./temporary-tmpdir";

const FILE = "packages/test-fixtures/src/go-command.test.ts";

// tmpdir() names a directory of this file's own, so the stand-in can read every file under it.
temporaryTmpdir("test-fixtures-go-command-tmpdir");
const makeDirectory = temporaryDirectories("test-fixtures-go-command");

// Whether the rows, which read processes' command lines and environments in /proc, must skip on
// this machine: where /proc/self/cmdline cannot be read, as on macOS, they skip and say so. On
// GitHub Actions on Linux they never skip: a /proc that cannot be read there is a broken runner,
// so the rows run and fail (held-process.ts's skipWithoutIgnoreMasks holds the same rule).
function skipWithoutProc(): boolean {
  let readable = false;
  try {
    readable = readFileSync("/proc/self/cmdline").length > 0;
  } catch {
    readable = false;
  }
  if (readable) return false;
  if (process.env["GITHUB_ACTIONS"] === "true" && process.platform === "linux") {
    console.error(
      `${FILE}: /proc/self/cmdline cannot be read on GitHub Actions on Linux, where it must be, ` +
        "so the rows that read /proc run and fail."
    );
    return false;
  }
  console.error(
    `${FILE}: the rows that read processes' command lines and environments are skipped, since ` +
      "this machine's /proc/self/cmdline cannot be read."
  );
  return true;
}

const withoutProc = skipWithoutProc();

// A stand-in for go. It prints its own command line and its parent's, the process that started
// it, each read by pid and printed on one line, its arguments joined by spaces. Where
// GO_COMMAND_MARKER is set, it then prints each file under GO_COMMAND_TMPDIR that holds the
// marker, matched by the shell itself, so that no process's arguments hold the marker. Last it
// prints its own environment as the kernel handed it over.
const STANDIN = `#!/bin/sh
tr '\\0\\n' '  ' < /proc/$$/cmdline; echo
tr '\\0\\n' '  ' < /proc/$PPID/cmdline; echo
if [ -n "$GO_COMMAND_MARKER" ]; then
  find "$GO_COMMAND_TMPDIR" -type f | while read -r f; do
    case $(cat "$f") in *"$GO_COMMAND_MARKER"*) echo "$f" ;; esac
  done
fi
echo --
cat /proc/$$/environ
`;

// Runs the stand-in go, with the argument `version`, and env, and answers what it printed: its own
// and its parent's command lines, the files that hold the marker, and its environment as
// NAME=VALUE lines in byte order.
function runStandin(dir: string, env: Record<string, string>) {
  writeFileSync(join(dir, "go"), STANDIN, { mode: 0o755 });
  const run = goSpawnSync(["version"], { cwd: dir, env });
  expect(run.exitCode).toBe(0);
  const [seen = "", environment = ""] = run.stdout.split("\n--\n");
  const [self = "", parent = "", ...files] = seen.split("\n");
  return { self, parent, files, environment: environment.split("\0").filter(Boolean).sort() };
}

function lines(env: Record<string, string>) {
  return Object.entries(env)
    .map(([name, value]) => `${name}=${value}`)
    .sort();
}

// A value of go's environment is often a secret, such as a token or a database password: any user
// of the host can read a process's arguments in /proc/<pid>/cmdline, and any process of the same
// user can read a file the caller writes, which a caller killed mid-run leaves behind. Both command
// lines must hold go's argument, and the one file the test planted must be found, so that a look
// that reads nothing fails; that go sees command.env exactly shows the marker did reach go.
test.skipIf(withoutProc)(
  "go's environment reaches no process's arguments and no file, and is command.env exactly",
  () => {
    const dir = makeDirectory();
    const marker = `go-command-marker-${randomUUID()}`;
    const planted = join(tmpdir(), `planted-${randomUUID()}`);
    writeFileSync(planted, marker);
    const env = {
      PATH: `${dir}:${process.env["PATH"]}`,
      GO_COMMAND_MARKER: marker,
      GO_COMMAND_TMPDIR: tmpdir(),
    };
    const { self, parent, files, environment } = runStandin(dir, env);
    expect(self.split(" ")).toContain("version");
    expect(parent.split(" ")).toContain("version");
    expect(self).not.toContain(marker);
    expect(parent).not.toContain(marker);
    expect(files).toEqual([planted]);
    expect(environment).toEqual(lines(env));
  }
);

// The process between the test and go is a bun, which reads BUN_OPTIONS from its environment: a
// caller's BUN_OPTIONS is go's, and must not make that bun preload a script.
test.skipIf(withoutProc)(
  "a caller's BUN_OPTIONS reaches go and runs nothing in the process that starts it",
  () => {
    const dir = makeDirectory();
    const ran = join(dir, "preload-ran");
    const preload = join(dir, "preload.ts");
    writeFileSync(preload, `require("node:fs").writeFileSync(${JSON.stringify(ran)}, "");\n`);
    const env = { PATH: `${dir}:${process.env["PATH"]}`, BUN_OPTIONS: `--preload ${preload}` };
    const { environment } = runStandin(dir, env);
    expect(existsSync(ran)).toBe(false);
    expect(environment).toEqual(lines(env));
  }
);
