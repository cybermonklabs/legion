import { expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { existsSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { goSpawnSync } from "./go-command";
import { hostGate } from "./host-tools";
import { temporaryDirectories } from "./temporary-directories";
import { temporaryTmpdir } from "./temporary-tmpdir";

// tmpdir() names a directory of this file's own, so the stand-in can read every file under it.
temporaryTmpdir("test-fixtures-go-command-tmpdir");
const makeDirectory = temporaryDirectories("test-fixtures-go-command");

// The rows read processes' command lines and environments in /proc, which macOS lacks.
const proc = hostGate({
  reason: existsSync("/proc/self/cmdline")
    ? ""
    : "this machine has no /proc, where these tests read processes' command lines and environments",
});

// A stand-in for go. It matches files against the marker in the shell itself, so that no
// process's arguments hold the marker.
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
proc.test(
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
proc.test(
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

// A caller's own standard error can be part of what it answers, as a pane's is: a quiet run keeps
// go's standard error off it and still answers it, and a run without quiet streams it there.
test("a quiet run keeps go's standard error off the caller's own and still answers it", () => {
  const dir = makeDirectory();
  const line = "go: downloading example.com/m v1.0.0\n";
  writeFileSync(join(dir, "go"), `#!/bin/sh\nprintf '%s' '${line}' >&2\n`, { mode: 0o755 });
  const caller = join(dir, "caller.ts");
  writeFileSync(
    caller,
    `import { goSpawnSync } from ${JSON.stringify(join(import.meta.dir, "go-command.ts"))};\n` +
      `const env = { PATH: ${JSON.stringify(`${dir}:${process.env["PATH"]}`)} };\n` +
      `const run = goSpawnSync(["version"], { cwd: ${JSON.stringify(dir)}, env, quiet: process.argv[2] === "quiet" });\n` +
      "process.stdout.write(run.stderr);\n"
  );
  for (const mode of ["quiet", "streaming"]) {
    const run = Bun.spawnSync([process.execPath, caller, mode], { stdout: "pipe", stderr: "pipe" });
    expect(run.stdout.toString()).toBe(line);
    expect(run.stderr.toString()).toBe(mode === "quiet" ? "" : line);
  }
});
