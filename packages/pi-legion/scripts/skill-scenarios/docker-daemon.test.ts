import { expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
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
  "rig.sh": [
    scriptFunctions(path.join(import.meta.dir, "rig.sh")),
    ["docker_daemon", "bounded_call"],
  ],
} as const;
const down =
  "Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?";

const clients = {
  "a client whose daemon does not answer": `printf 'Client: 29.1.0\\n'; echo '${down}' >&2; exit 1`,
  "a client that prints no server version": "exit 0",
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
    const PATH = pathWith(client);
    expect(Bun.which("docker", { PATH })).not.toBeNull();
    expect(dockerDaemonAnswers({ PATH })).toBe(answers);
  });
}

test("dockerDaemonAnswers is false with no docker on PATH", () => {
  expect(dockerDaemonAnswers({ PATH: pathWith(undefined) })).toBe(false);
});

const shellExits: Record<keyof typeof clients, number> = {
  "a client whose daemon does not answer": 1,
  "a client that prints no server version": 1,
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
      env: {
        PATH: [
          pathWith(client),
          process.env.LEGION_TEST_DOCKER_PYTHON &&
            path.dirname(process.env.LEGION_TEST_DOCKER_PYTHON),
          "/usr/bin",
          "/bin",
        ]
          .filter(Boolean)
          .join(":"),
      },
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
