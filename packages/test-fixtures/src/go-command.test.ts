import { expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { existsSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { goSpawnSync } from "./go-command";
import { temporaryDirectories } from "./temporary-directories";

const makeDirectory = temporaryDirectories("test-fixtures-go-command");

// A stand-in for go: where GO_COMMAND_MARKER is set, it looks while it runs for the marker in every
// process's arguments, through a pattern file so that grep's own arguments hold no marker; then it
// prints its own environment as the kernel handed it over (/proc/$$/environ).
const STANDIN = `#!/bin/sh
if [ -n "$GO_COMMAND_MARKER" ]; then
  printf '%s\\n' "$GO_COMMAND_MARKER" > ./marker
  found=$(grep -F -l -a -f ./marker /proc/[0-9]*/cmdline 2>/dev/null)
  if [ -z "$found" ]; then
    echo "the marker is in no process's arguments"
  else
    for f in $found; do printf '%s: ' "$f"; tr '\\0' ' ' < "$f"; echo; done
  fi
fi
echo --
cat /proc/$$/environ
`;

// Runs the stand-in go with env, and answers what it saw in other processes' arguments and its own
// environment, as NAME=VALUE lines in byte order.
function runStandin(dir: string, env: Record<string, string>) {
  writeFileSync(join(dir, "go"), STANDIN, { mode: 0o755 });
  const run = goSpawnSync(["version"], { cwd: dir, env });
  expect(run.exitCode).toBe(0);
  const [seen = "", environment = ""] = `\n${run.stdout}`.split("\n--\n");
  return { seen: seen.trim(), environment: environment.split("\0").filter(Boolean).sort() };
}

function lines(env: Record<string, string>) {
  return Object.entries(env)
    .map(([name, value]) => `${name}=${value}`)
    .sort();
}

// A value of go's environment is often a secret, such as a token or a database password, and any
// user of the host can read a process's arguments in /proc/<pid>/cmdline, but only its owner its
// environment.
test("go's environment reaches no process's arguments, and is command.env exactly", () => {
  const dir = makeDirectory();
  const env = {
    PATH: `${dir}:${process.env["PATH"]}`,
    GO_COMMAND_MARKER: `go-command-marker-${randomUUID()}`,
  };
  const { seen, environment } = runStandin(dir, env);
  expect(seen).toBe("the marker is in no process's arguments");
  expect(environment).toEqual(lines(env));
});

// The process between the test and go is a bun, which reads BUN_OPTIONS from its environment: a
// caller's BUN_OPTIONS is go's, and must not make that bun preload a script.
test("a caller's BUN_OPTIONS reaches go and runs nothing in the process that starts it", () => {
  const dir = makeDirectory();
  const ran = join(dir, "preload-ran");
  const preload = join(dir, "preload.ts");
  writeFileSync(preload, `require("node:fs").writeFileSync(${JSON.stringify(ran)}, "");\n`);
  const env = { PATH: `${dir}:${process.env["PATH"]}`, BUN_OPTIONS: `--preload ${preload}` };
  const { environment } = runStandin(dir, env);
  expect(existsSync(ran)).toBe(false);
  expect(environment).toEqual(lines(env));
});
