import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { isAbsolute, join } from "node:path";
import { requireHostTools } from "@legion/test-fixtures/host-tools";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

const helper = join(import.meta.dir, "held-port.py");
const work = temporaryDirectory("held-port");

// The interpreter python3 reports as sys.executable, resolved once with the caller's environment
// and run directly, as claude-backend-guards.test.ts's unreadable-environment row runs it: the
// first python3 on PATH can be a version manager's shim (mise's), which runs the helper with a
// PATH of its own, so the --pass row read the shim's PATH back from env(1), not the one it gave,
// and passed or failed by which python3 the machine put first. Without python3 a row fails naming
// it (requireHostTools).
let resolvedPython: string | undefined;
function python(): string {
  if (resolvedPython !== undefined) return resolvedPython;
  requireHostTools("python3");
  const resolved = Bun.spawnSync(["python3", "-I", "-c", "import sys; print(sys.executable)"]);
  const path = resolved.stdout.toString().trim();
  if (resolved.exitCode !== 0 || !isAbsolute(path)) {
    throw new Error(
      `could not resolve the python3 interpreter (exit ${resolved.exitCode}): ${resolved.stderr.toString() || "no absolute executable path"}`
    );
  }
  resolvedPython = path;
  return path;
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
