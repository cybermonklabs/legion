import { expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import path from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { scriptFunctions } from "../../../../scripts/e2e/lib/script-functions";
import { dockerDaemonAnswers } from "./docker-daemon";

const scratch = temporaryDirectories("docker-daemon");
const probes = {
  "rig-services.sh": scriptFunctions(
    path.join(import.meta.dir, "../../../../scripts/e2e/lib/rig-services.sh")
  ),
  "rig.sh": scriptFunctions(path.join(import.meta.dir, "rig.sh")),
};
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

for (const [script, functions] of Object.entries(probes)) {
  for (const [name, client] of Object.entries(clients)) {
    const code = shellExits[name as keyof typeof clients];
    test(`${script}'s docker_daemon exits ${code} for ${name}`, () => {
      const run = Bun.spawnSync(
        ["/bin/bash", "-c", `${functions("docker_daemon")}\ndocker_daemon`],
        { env: { PATH: `${pathWith(client)}:/usr/bin:/bin` }, stdout: "pipe", stderr: "pipe" }
      );
      expect({
        code: run.exitCode,
        stdout: run.stdout.toString(),
        stderr: run.stderr.toString(),
      }).toEqual({ code, stdout: "", stderr: "" });
    });
  }
}
