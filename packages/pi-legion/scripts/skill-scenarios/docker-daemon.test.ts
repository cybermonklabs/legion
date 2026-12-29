import { expect, test } from "bun:test";
import { existsSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { fileLimit } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { rowWaits } from "../../../../scripts/e2e/lib/row-waits";
import { scriptFunctions, shellQuote } from "../../../../scripts/e2e/lib/script-functions";
import { dockerDaemonAnswers } from "./docker-daemon";
import { rowLimit } from "./test-limit";

rowWaits(fileLimit(rowLimit()));

const scratch = temporaryDirectories("docker-daemon");
const e2e = path.join(import.meta.dir, "../../../../scripts/e2e");
const probes = {
  "rig-services.sh": [scriptFunctions(path.join(e2e, "lib/rig-services.sh")), ["docker_daemon"]],
  "rig.sh": [scriptFunctions(path.join(import.meta.dir, "rig.sh")), ["docker_daemon"]],
} as const;
const down =
  "Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?";
const python = process.env.LEGION_TEST_DOCKER_PYTHON ?? Bun.which("python3");
if (!python) throw new Error("the Docker probe fixtures require python3");
const pythonDir = path.dirname(python);

function probePath(dir: string): string {
  return [dir, pythonDir, "/usr/bin", "/bin"].join(":");
}

const clients = {
  "a client whose daemon does not answer": `printf 'Client: 29.1.0\\n'; echo '${down}' >&2; exit 1`,
  "a client that prints no server version": "exit 0",
  "a client that prints only whitespace": "printf ' \\t \\n'",
  "a client whose daemon answers": `[ "$*" = "version --format {{.Server.Version}}" ] || exit 2; echo 29.1.0`,
} as const;

function pathWith(client: string | undefined): string {
  const dir = scratch();
  if (client !== undefined) {
    writeFileSync(path.join(dir, "docker"), `#!/bin/sh\n${client}\n`, { mode: 0o755 });
  }
  return dir;
}

for (const [name, client] of Object.entries(clients)) {
  const answers = name === "a client whose daemon answers";
  test(`dockerDaemonAnswers is ${answers} for ${name}`, () => {
    const dir = pathWith(`printf '%s\\n' "$*" >"$PROBE_CALLS"\n${client}`);
    const calls = path.join(dir, "calls");
    const started = performance.now();
    const answered = dockerDaemonAnswers({ PATH: probePath(dir), PROBE_CALLS: calls });
    console.log(`${name}: answered=${answered}, ${Math.round(performance.now() - started)} ms`);
    expect(readFileSync(calls, "utf8")).toBe("version --format {{.Server.Version}}\n");
    expect(answered).toBe(answers);
  });
}

test("dockerDaemonAnswers is false with no docker on PATH", () => {
  expect(dockerDaemonAnswers({ PATH: pathWith(undefined) })).toBe(false);
});

test("dockerDaemonAnswers refuses a version prefix while its writer still holds stdout", () => {
  const ready = pathWith(clients["a client whose daemon answers"]);
  // One quick call can miss the scheduler delay that the call past its deadline meets, so the
  // overhead is the slowest of several quick calls in this run.
  let baselineMs = 0;
  for (let call = 0; call < 5; call++) {
    const beforeBaseline = performance.now();
    const readyAnswered = dockerDaemonAnswers({ PATH: probePath(ready) });
    baselineMs = Math.max(baselineMs, Math.ceil(performance.now() - beforeBaseline));
    expect(readyAnswered).toBe(true);
  }
  // Allow for launch and delivery overhead without letting a 40-second deadline pass.
  const limitMs = 30_000 + Math.min(4 * baselineMs + 500, 9_000);

  const dir = pathWith(`test "$*" = "version --format {{.Server.Version}}" || exit 2
printf 29
"$PROBE_PYTHON" -c 'import os, sys, time
with open(sys.argv[1], "w") as f:
    f.write(str(os.getpid()))
time.sleep(60)
print(".1.0")' "$WRITER" 2>/dev/null &
exit 0`);
  const writer = path.join(dir, "writer");
  const started = performance.now();
  let answered: boolean;
  let elapsedMs: number;
  let writerPid: number | undefined;
  let writerHeldOutput = false;
  try {
    answered = dockerDaemonAnswers({ PATH: probePath(dir), PROBE_PYTHON: python, WRITER: writer });
    elapsedMs = performance.now() - started;
    const pid = Number(readFileSync(writer, "utf8"));
    expect(Number.isSafeInteger(pid) && pid > 1).toBe(true);
    writerPid = pid;
    writerHeldOutput = existsSync(`/proc/${pid}/fd/1`);
  } finally {
    if (writerHeldOutput && writerPid !== undefined) process.kill(writerPid, "SIGKILL");
  }
  console.log(
    `held Docker version writer: answered=${answered}, stdout open=${writerHeldOutput}, ${Math.round(elapsedMs)} ms (baseline ${baselineMs} ms, limit ${limitMs} ms)`
  );
  expect(answered).toBe(false);
  expect(elapsedMs).toBeLessThan(limitMs);
});

const shellExits: Record<keyof typeof clients, number> = {
  "a client whose daemon does not answer": 1,
  "a client that prints no server version": 1,
  "a client that prints only whitespace": 1,
  "a client whose daemon answers": 0,
};

function probe(script: keyof typeof probes, client: string, seconds: number) {
  const [functions, names] = probes[script];
  const started = performance.now();
  const run = Bun.spawnSync(
    [
      "/bin/bash",
      "-c",
      `source ${shellQuote(path.join(e2e, "lib/docker-call.sh"))}
${names.map(functions).join("\n")}
docker_daemon ${seconds}`,
    ],
    {
      env: { PATH: probePath(pathWith(client)) },
      stdout: "pipe",
      stderr: "pipe",
      timeout: 20_000,
    }
  );
  return { run, seconds: (performance.now() - started) / 1000 };
}

for (const script of Object.keys(probes) as (keyof typeof probes)[]) {
  for (const [name, client] of Object.entries(clients)) {
    const code = shellExits[name as keyof typeof clients];
    test(`${script}'s docker_daemon exits ${code} for ${name}`, () => {
      const { run } = probe(script, client, 5);
      expect({
        code: run.exitCode,
        stdout: run.stdout.toString(),
        stderr: run.stderr.toString(),
      }).toEqual({ code, stdout: "", stderr: "" });
    });
  }

  test(`${script}'s docker_daemon gives up on a daemon that never answers at its bound`, () => {
    const { run, seconds } = probe(script, "exec sleep 600", 1);
    expect({
      ended: run.exitCode !== null,
      answered: run.exitCode === 0,
      withinBound: seconds < 10,
      stdout: run.stdout.toString(),
      stderr: run.stderr.toString(),
    }).toEqual({ ended: true, answered: false, withinBound: true, stdout: "", stderr: "" });
  });
}
