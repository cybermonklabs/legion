import { expect, test } from "bun:test";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { fileLimit } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { rowWaits } from "../../../../scripts/e2e/lib/row-waits";
import {
  scriptAssignments,
  scriptFunctions,
  shellQuote,
} from "../../../../scripts/e2e/lib/script-functions";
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
    ["/bin/bash", "-c", `${names.map(functions).join("\n")}\ndocker_daemon ${seconds}`],
    {
      env: { PATH: `${pathWith(client)}:/usr/bin:/bin` },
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

const rigServices = path.join(e2e, "lib/rig-services.sh");
const rigFunctions = scriptFunctions(
  rigServices,
  path.join(e2e, "lib/tmux-deployment.sh"),
  path.join(e2e, "lib/workflow.sh"),
  path.join(e2e, "workflow-production.sh")
);
const rigAssignment = scriptAssignments(rigServices);

// The fake daemon reads files the harness's script creates as it goes: "up" makes it answer, and
// "silent" makes every call hang, as a daemon that stopped answering would.
function rigHarness(body: string) {
  const dir = scratch();
  const bin = path.join(dir, "bin");
  const state = path.join(dir, "state");
  const log = path.join(dir, "calls.log");
  mkdirSync(bin);
  mkdirSync(state);
  mkdirSync(path.join(dir, "work/evidence/logs"), { recursive: true });
  writeFileSync(path.join(dir, "work/postgres-password"), "p\n");
  const tool = (name: string, script: string) =>
    writeFileSync(path.join(bin, name), `#!/bin/bash\n${script}\n`, { mode: 0o755 });
  tool(
    "docker",
    `printf 'docker %s\\n' "$*" >>"$LOG"
[ ! -e "$STATE/silent" ] || exec sleep 600
[ -e "$STATE/up" ] || { echo 'Cannot connect to the Docker daemon' >&2; exit 1; }
case $1 in
  version) echo 29.1.0 ;;
  run) echo cid ;;
  port) echo 127.0.0.1:5432 ;;
  logs) echo 'Server is ready' ;;
esac`
  );
  tool("legion-testpg", `printf 'legion-testpg %s\\n' "$1" >>"$LOG"`);
  tool("psql", `printf 'psql\\n' >>"$LOG"`);
  const script = `${rigAssignment("rig_service_wait")}
${rigAssignment("rig_docker_wait")}
${rigAssignment("rig_backend")}
rig_docker_wait=1
root=${shellQuote(path.join(e2e, "../.."))} work=${shellQuote(path.join(dir, "work"))}
evidence=$work/evidence deployment_tag=legion-e2etest issue_adopted=I-1
pg_container=pg-test nats_container=nats-test pg_url= testpg_dir= nats_pid= nats_host=127.0.0.2
fail() { printf 'fail: %s\\n' "$*" >>"$LOG"; exit 1; }
note() { :; }
until_true() { shift 2; "$@"; }
claim_nats_host() { :; }
go() { echo v2.10.0; }
build_nats_server() { :; }
start_process() { printf 'start_process %s\\n' "$1" >>"$LOG"; nats_pid=4242; }
await_start() { :; }
report_port() { echo 4222; }
stop_tree() { [ -z "$1" ] || printf 'stop_tree %s\\n' "$1" >>"$LOG"; }
${[
  "docker_daemon",
  "choose_rig_backend",
  "rig_on_docker",
  "rig_docker",
  "start_docker_postgres",
  "start_postgres",
  "start_nats",
  "stop_rig_services",
  "db_value",
  "scratch_psql",
]
  .map(rigFunctions)
  .join("\n")}
${body}
echo end >>"$LOG"`;
  const started = performance.now();
  const run = Bun.spawnSync(["/bin/bash", "-c", script], {
    env: { PATH: `${bin}:/usr/bin:/bin`, LOG: log, STATE: state },
    stdout: "pipe",
    stderr: "pipe",
    timeout: 30_000,
  });
  let lines: string[] = [];
  try {
    lines = readFileSync(log, "utf8").split("\n").filter(Boolean);
  } catch {}
  return {
    code: run.exitCode,
    seconds: (performance.now() - started) / 1000,
    stderr: run.stderr.toString(),
    lines,
    calls: lines.map((line) => line.split(" ").slice(0, 2).join(" ")),
  };
}

test("host services the run chose stay its services when a Docker daemon starts answering", () => {
  const run = rigHarness(`choose_rig_backend
start_postgres
start_nats
echo '-- answers' >>"$LOG"; touch "$STATE/up"
db_value 'select 1' >/dev/null
scratch_psql legion <<<'select 1' >/dev/null
stop_rig_services`);
  expect({ code: run.code, stderr: run.stderr, calls: run.calls }).toEqual({
    code: 0,
    stderr: "",
    calls: [
      "docker version",
      "legion-testpg ensure",
      "psql",
      "start_process nats",
      "-- answers",
      "psql",
      "psql",
      "legion-testpg stop",
      "stop_tree 4242",
      "end",
    ],
  });
});

test("containers the run chose stay its services, each call bounded, when the daemon stops answering", () => {
  const run = rigHarness(`touch "$STATE/up"
choose_rig_backend
start_postgres
start_nats
echo '-- silent' >>"$LOG"; touch "$STATE/silent"
db_value 'select 1' >/dev/null || echo 'db_value failed' >>"$LOG"
scratch_psql legion <<<'select 1' >/dev/null || echo 'scratch_psql failed' >>"$LOG"
stop_rig_services`);
  expect({
    code: run.code,
    withinBounds: run.seconds < 15,
    stderr: run.stderr,
    calls: run.calls,
  }).toEqual({
    code: 0,
    withinBounds: true,
    stderr: "",
    calls: [
      "docker version",
      "docker run",
      "docker port",
      "docker exec",
      "docker exec",
      "docker run",
      "docker port",
      "docker logs",
      "-- silent",
      "docker exec",
      "db_value failed",
      "docker exec",
      "scratch_psql failed",
      "docker rm",
      "end",
    ],
  });
});

test("a run that chose no backend stops no container and refuses its database reads", () => {
  const run = rigHarness(`touch "$STATE/up"
stop_rig_services
db_value 'select 1'`);
  expect({ code: run.code, lines: run.lines }).toEqual({
    code: 1,
    lines: ["fail: the run chose no backend for its Postgres and NATS (choose_rig_backend)"],
  });
});

const leftovers = path.join(e2e, "lib/leftovers.sh");

function leftoverHarness(backend: string | undefined, daemon: "answers" | "silent") {
  const dir = scratch();
  const bin = path.join(dir, "bin");
  const log = path.join(dir, "calls.log");
  mkdirSync(bin);
  mkdirSync(path.join(dir, "proc/1"), { recursive: true });
  writeFileSync(
    path.join(bin, "docker"),
    `#!/bin/bash\nprintf 'docker %s\\n' "$*" >>"$LOG"\n${daemon === "silent" ? "exec sleep 600" : "exit 0"}\n`,
    { mode: 0o755 }
  );
  const script = `${rigAssignment("rig_docker_wait")}
rig_docker_wait=1
${backend === undefined ? "" : `rig_backend=${backend}`}
proc_root=${shellQuote(path.join(dir, "proc"))}
fail() { printf 'fail: %s\\n' "$*" >>"$LOG"; }
${rigFunctions("rig_docker")}
. ${shellQuote(leftovers)}
refuse_leftovers legion-e2etest
echo "refuse_leftovers $?" >>"$LOG"`;
  const started = performance.now();
  const run = Bun.spawnSync(["/bin/bash", "-c", script], {
    env: { PATH: `${bin}:/usr/bin:/bin`, LOG: log, TMPDIR: dir },
    stdout: "pipe",
    stderr: "pipe",
    timeout: 30_000,
  });
  let lines: string[] = [];
  try {
    lines = readFileSync(log, "utf8").split("\n").filter(Boolean);
  } catch {}
  return {
    ended: run.exitCode !== null,
    withinBound: (performance.now() - started) / 1000 < 10,
    stderr: run.stderr.toString(),
    lines: lines.map((line) => line.split(" ").slice(0, 2).join(" ")),
    said: lines,
  };
}

test("refuse_leftovers lists no container where the run chose host services", () => {
  const run = leftoverHarness("host", "answers");
  expect({ ended: run.ended, stderr: run.stderr, said: run.said }).toEqual({
    ended: true,
    stderr: "",
    said: ["refuse_leftovers 0"],
  });
});

test("refuse_leftovers refuses, within its bound, a daemon that does not list the containers", () => {
  const run = leftoverHarness("docker", "silent");
  expect({ ended: run.ended, withinBound: run.withinBound, lines: run.lines }).toEqual({
    ended: true,
    withinBound: true,
    lines: ["docker ps", "fail: refuse_leftovers:", "refuse_leftovers 2"],
  });
});

test("refuse_leftovers refuses a run that chose no backend", () => {
  const run = leftoverHarness(undefined, "answers");
  expect({ ended: run.ended, said: run.said }).toEqual({
    ended: true,
    said: [
      "fail: refuse_leftovers: the run chose no backend (choose_rig_backend), so whether an earlier legion-e2etest run left containers was not read",
      "refuse_leftovers 2",
    ],
  });
});
