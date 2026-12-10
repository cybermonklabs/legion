import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { pythonInterpreter, requireHostTools } from "@legion/test-fixtures/host-tools";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

const helper = join(import.meta.dir, "held-port.py");
const work = temporaryDirectory("held-port");

// The interpreter python3 reports as sys.executable (pythonInterpreter), resolved once, at the
// first row that starts it, with the caller's environment, and run directly: the first python3 on
// PATH can be a version manager's shim (mise's), which runs the helper with a PATH of its own.
// Without python3 a row fails naming it (requireHostTools).
let resolvedPython: string | undefined;
function python(): string {
  if (resolvedPython === undefined) {
    requireHostTools("python3");
    resolvedPython = pythonInterpreter();
  }
  return resolvedPython;
}

// --pass needs neither /proc nor the listener: the command is env(1), which prints the environment
// it was executed with and exits.
describe("held-port.py exec --pass", () => {
  function passExec(label: string, names: string[], environment: Record<string, string>) {
    const portFile = join(work, `${label}.port`);
    const run = Bun.spawnSync(
      [
        python(),
        helper,
        "exec",
        "--port-file",
        portFile,
        "--fd-env",
        "LISTEN_FD",
        "--env",
        "PORT={port}",
        ...names.flatMap((name) => ["--pass", name]),
        "--",
        "env",
      ],
      { env: environment, stdout: "pipe", stderr: "pipe" }
    );
    const lines = run.stdout.toString().split("\n").filter(Boolean).sort();
    return { code: run.exitCode, lines, stderr: run.stderr.toString(), portFile };
  }

  test("the command's environment is exactly the variables --pass names, the --env pairs and the descriptor's name", () => {
    const path = Bun.env.PATH ?? "";
    const url = "postgres://tester:not-a-secret@127.0.0.1:5999/dispatch";
    const { code, lines, stderr, portFile } = passExec("pass", ["PATH", "DATABASE_URL"], {
      PATH: path,
      DATABASE_URL: url,
      NOT_PASSED: "left behind",
    });
    expect(code, stderr).toBe(0);
    const port = readFileSync(portFile, "utf8").trim();
    expect(lines).toEqual(
      [`DATABASE_URL=${url}`, "LISTEN_FD=3", `PATH=${path}`, `PORT=${port}`].sort()
    );
  });
});
