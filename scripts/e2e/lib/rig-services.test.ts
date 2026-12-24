import { expect, setDefaultTimeout, test } from "bun:test";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { hostTool, skipWithout } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { scriptAssignments, scriptFunctions, shellQuote } from "./script-functions";

// The rigs' Docker calls through rig_docker (rig-services.sh): run only where the run chose Docker,
// always under a bound, and never read as success when the daemon does not answer. Each fake
// daemon below reads files the script creates as it goes: "up" makes it answer, and "silent"
// makes every call hang, as a daemon that stopped answering would.

const scratch = temporaryDirectories("rig-services");
const rigServices = path.join(import.meta.dir, "rig-services.sh");
const rigFunctions = scriptFunctions(
  rigServices,
  path.join(import.meta.dir, "tmux-deployment.sh"),
  path.join(import.meta.dir, "workflow.sh")
);
const singleNodeFunctions = scriptFunctions(
  path.join(import.meta.dir, "..", "single-node-acceptance.sh")
);
const rigAssignment = scriptAssignments(rigServices);
const untilTrue = scriptFunctions(path.join(import.meta.dir, "rig.sh"))("until_true");

// A row proves that a silent call ended at its bound, not at the fake's 600 s sleep. On a loaded
// host the fake client takes up to seconds to start and log its call, so a call the fake must
// answer, or whose logged line a row reads, runs under a bound of at least a second; the bash run
// gets SPAWN_LIMIT_MS, and "ended at its bound" means under ENDED_AT_BOUND_S, far below 600 s.
const SPAWN_LIMIT_MS = 30_000;
const ENDED_AT_BOUND_S = 25;
setDefaultTimeout(40_000);

type Ran = { code: number | null; seconds: number; stderr: string; lines: string[] };

function run(
  dir: string,
  script: string,
  env: Record<string, string> = {},
  limitMs = SPAWN_LIMIT_MS
): Ran {
  const log = path.join(dir, "calls.log");
  const started = performance.now();
  const result = Bun.spawnSync(["/bin/bash", "-c", script], {
    env: {
      PATH: `${path.join(dir, "bin")}:/usr/bin:/bin`,
      LOG: log,
      STATE: path.join(dir, "state"),
      ...env,
    },
    stdout: "pipe",
    stderr: "pipe",
    timeout: limitMs,
  });
  let lines: string[] = [];
  try {
    lines = readFileSync(log, "utf8").split("\n").filter(Boolean);
  } catch {}
  return {
    code: result.exitCode,
    seconds: (performance.now() - started) / 1000,
    stderr: result.stderr.toString(),
    lines,
  };
}

function scene(fakeDocker: string): string {
  const dir = scratch();
  for (const sub of ["bin", "state", "work/evidence/logs"])
    mkdirSync(path.join(dir, sub), { recursive: true });
  writeFileSync(path.join(dir, "work/postgres-password"), "p\n");
  const tool = (name: string, body: string) =>
    writeFileSync(path.join(dir, "bin", name), `#!/bin/sh\n${body}\n`, { mode: 0o755 });
  tool("docker", `printf 'docker %s\\n' "$*" >>"$LOG"\n${fakeDocker}`);
  tool("legion-testpg", `printf 'legion-testpg %s\\n' "$1" >>"$LOG"`);
  tool("psql", `printf 'psql %s\\n' "$*" >>"$LOG"`);
  return dir;
}

const daemon = `[ ! -e "$STATE/silent" ] || exec sleep 600
[ -e "$STATE/up" ] || { echo 'Cannot connect to the Docker daemon' >&2; exit 1; }
case $1 in
  version) echo 29.1.0 ;;
  run) echo cid ;;
  port) echo 127.0.0.1:5432 ;;
  logs) echo 'Server is ready' ;;
esac`;

const calls = (lines: string[]) => lines.map((line) => line.split(" ").slice(0, 2).join(" "));

function rigScript(dir: string, body: string, wait = "2"): string {
  return `${rigAssignment("rig_service_wait")}
${rigAssignment("rig_docker_wait")}
${rigAssignment("rig_backend")}
rig_docker_wait=${wait}
root=${shellQuote(path.join(import.meta.dir, "../../.."))} work=${shellQuote(path.join(dir, "work"))}
evidence=$work/evidence deployment_tag=legion-e2etest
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
  "rig_psql",
  "start_docker_postgres",
  "start_postgres",
  "rig_nats_ready",
  "start_nats",
  "stop_rig_services",
  "db_value",
]
  .map(rigFunctions)
  .join("\n")}
${body}
echo end >>"$LOG"`;
}

for (const [chose, backend] of [
  ["no backend", ""],
  ["host services", "host"],
] as const) {
  test(`rig_docker runs no docker where the run chose ${chose}`, () => {
    const dir = scene("exit 0");
    const ran = run(
      dir,
      `rig_backend=${backend} rig_docker_wait=5\n${rigFunctions("rig_docker")}\nrig_docker ps\necho "status $?" >>"$LOG"`
    );
    expect({ lines: ran.lines, namesTheChoice: ran.stderr.includes("choose_rig_backend") }).toEqual(
      {
        lines: ["status 2"],
        namesTheChoice: true,
      }
    );
  });
}

// A stderr line that names the call and its bound, in whatever words.
const namesCallAndBound = (stderr: string, call: string, bound: string) =>
  stderr
    .split("\n")
    .some(
      (line) =>
        line.includes(call) &&
        new RegExp(`(^|[^0-9.])${bound.replace(".", "\\.")}([^0-9]|$)`).test(line)
    );

test("rig_docker ends a call the daemon does not answer at its bound, and says so", () => {
  const dir = scene("exec sleep 600");
  const ran = run(
    dir,
    `rig_backend=docker rig_docker_wait=1\n${rigFunctions("rig_docker")}\nrig_docker ps\necho "status $?" >>"$LOG"`
  );
  expect({
    lines: ran.lines,
    withinBound: ran.seconds < ENDED_AT_BOUND_S,
    saysSo: namesCallAndBound(ran.stderr, "docker ps", "1"),
  }).toEqual({ lines: ["docker ps", "status 137"], withinBound: true, saysSo: true });
});

test("rig_docker --within bounds the call by its own seconds", () => {
  const dir = scene("exec sleep 600");
  const ran = run(
    dir,
    `rig_backend=docker rig_docker_wait=600\n${rigFunctions("rig_docker")}\nrig_docker --within 1 logs x\necho "status $?" >>"$LOG"`
  );
  expect({ lines: ran.lines, withinBound: ran.seconds < ENDED_AT_BOUND_S }).toEqual({
    lines: ["docker logs x", "status 137"],
    withinBound: true,
  });
});

// The real client against a socket that accepts the connection and never replies, the daemon
// that held the probes and the single-node rig's calls forever before this choke point.
test.skipIf(skipWithout("docker"))(
  "rig_docker and docker_daemon end at their bound with the real client and a daemon that never replies",
  () => {
    const dir = scene("");
    const socket = path.join(dir, "silent.sock");
    const listener = Bun.listen({ unix: socket, socket: { data() {} } });
    try {
      const client = path.dirname(hostTool("docker") as string);
      const env = { PATH: `${client}:/usr/bin:/bin`, DOCKER_HOST: `unix://${socket}`, HOME: dir };
      const call = run(
        dir,
        `rig_backend=docker rig_docker_wait=1\n${rigFunctions("rig_docker")}\nrig_docker version\necho "status $?" >>"$LOG"`,
        env
      );
      const probe = run(
        scene(""),
        `${rigFunctions("docker_daemon")}\ndocker_daemon 1\necho "probe $?" >>"$LOG"`,
        env
      );
      expect({
        call: call.lines,
        callWithinBound: call.seconds < ENDED_AT_BOUND_S,
        saysSo: namesCallAndBound(call.stderr, "docker version", "1"),
        probe: probe.lines,
        probeWithinBound: probe.seconds < ENDED_AT_BOUND_S,
      }).toEqual({
        call: ["status 137"],
        callWithinBound: true,
        saysSo: true,
        probe: ["probe 137"],
        probeWithinBound: true,
      });
    } finally {
      listener.stop(true);
    }
  }
);

test("host services the run chose stay its services when a Docker daemon starts answering", () => {
  const dir = scene(daemon);
  const ran = run(
    dir,
    rigScript(
      dir,
      `choose_rig_backend
start_postgres
start_nats
echo '-- answers' >>"$LOG"; touch "$STATE/up"
db_value 'select 1' >/dev/null
rig_psql -i legion -X <<<'select 1' >/dev/null
stop_rig_services`
    )
  );
  expect({ code: ran.code, stderr: ran.stderr, calls: calls(ran.lines) }).toEqual({
    code: 0,
    stderr: "",
    calls: [
      "docker version",
      "legion-testpg ensure",
      "psql -X",
      "start_process nats",
      "-- answers",
      "psql -X",
      "psql -X",
      "legion-testpg stop",
      "stop_tree 4242",
      "end",
    ],
  });
});

test("containers the run chose stay its services, each call bounded, when the daemon stops answering", () => {
  const dir = scene(daemon);
  const ran = run(
    dir,
    rigScript(
      dir,
      `touch "$STATE/up"
choose_rig_backend
start_postgres
start_nats
echo '-- silent' >>"$LOG"; touch "$STATE/silent"
rig_docker_wait=1
db_value 'select 1' >/dev/null || echo 'db_value failed' >>"$LOG"
rig_psql -i legion -X <<<'select 1' >/dev/null || echo 'rig_psql failed' >>"$LOG"
stop_rig_services`,
      "5"
    )
  );
  const execs = ran.lines.filter((line) => line.startsWith("docker exec"));
  expect({
    code: ran.code,
    withinBounds: ran.seconds < ENDED_AT_BOUND_S,
    calls: calls(ran.lines),
    // db_value keeps its stdin; rig_psql -i hands the query on stdin to the container's psql.
    stdin: execs.slice(-2).map((line) => line.split(" ")[2]),
    // Cleanup that could not remove the containers says which, for the operator and the next run.
    warnsOfBoth: ran.stderr
      .split("\n")
      .some((line) => line.includes("pg-test") && line.includes("nats-test")),
  }).toEqual({
    code: 0,
    withinBounds: true,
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
      "rig_psql failed",
      "docker rm",
      "end",
    ],
    stdin: ["cid", "-i"],
    warnsOfBoth: true,
  });
});

test("a run that chose no backend stops no container and refuses its database reads", () => {
  const dir = scene(daemon);
  const ran = run(
    dir,
    rigScript(
      dir,
      `touch "$STATE/up"
stop_rig_services
db_value 'select 1'`
    )
  );
  expect({
    code: ran.code,
    servicesCalled: ran.lines.filter((line) => /^(docker|psql|legion-testpg) /.test(line)),
    namesTheChoice: ran.lines.some(
      (line) => line.startsWith("fail:") && line.includes("choose_rig_backend")
    ),
  }).toEqual({ code: 1, servicesCalled: [], namesTheChoice: true });
});

// until_true (lib/rig.sh) silences each poll, so a Docker call its bound ends must stop the wait
// itself: the next poll would wait on the same daemon, up to rig_service_wait.
for (const [what, start, silentCall] of [
  ["Postgres's readiness", "start_postgres", "exec"],
  ["NATS's readiness", "start_nats", "logs"],
] as const) {
  test(`the wait for ${what} stops at the first docker ${silentCall} its bound ends, naming it`, () => {
    const dir = scene(`case $1 in
  ${silentCall}) exec sleep 600 ;;
  run) echo cid ;;
  port) echo 127.0.0.1:5432 ;;
esac`);
    const ran = run(dir, rigScript(dir, `rig_backend=docker\n${untilTrue}\n${start}`, "2"));
    const failed = ran.lines.filter((line) => line.startsWith("fail:")).join("\n");
    expect({
      code: ran.code,
      withinBound: ran.seconds < ENDED_AT_BOUND_S,
      polls: calls(ran.lines).filter((call) => call === `docker ${silentCall}`).length,
      namesIt: namesCallAndBound(failed, `docker ${silentCall}`, "2"),
    }).toEqual({ code: 1, withinBound: true, polls: 1, namesIt: true });
  });
}

const leftovers = path.join(import.meta.dir, "leftovers.sh");

// A leftover listing: the fake daemon lists one container of an earlier run whose driver is gone
// (a pid no process has), then answers its inspect as `inspect` says. The rigs run
// refuse_leftovers bare under `set -euo pipefail`, so the harness does too.
function leftoverRun(
  backend: string | undefined,
  listing: "silent" | "none" | "one",
  inspect: "created" | "silent" | "gone" | "warns"
) {
  const inspected = {
    created: "echo 2020-01-01T00:00:00Z",
    silent: "exec sleep 600",
    gone: "echo 'Error: No such object: legion-e2etest-pg-4194304' >&2; exit 1",
    warns:
      "echo 'WARNING: Error parsing config file (/home/x/.docker/config.json)' >&2; echo 2020-01-01T00:00:00Z",
  }[inspect];
  const dir = scene(`case $1 in
  ps) ${listing === "silent" ? "exec sleep 600" : listing === "one" ? "echo legion-e2etest-pg-4194304" : "exit 0"} ;;
  inspect) ${inspected} ;;
esac`);
  mkdirSync(path.join(dir, "proc/1"), { recursive: true });
  return run(
    dir,
    `set -euo pipefail
${rigAssignment("rig_docker_wait")}
rig_docker_wait=2
${backend === undefined ? "rig_backend=" : `rig_backend=${backend}`}
proc_root=${shellQuote(path.join(dir, "proc"))}
fail() { printf 'fail: %s\\n' "$*" >>"$LOG"; }
${rigFunctions("rig_docker")}
. ${shellQuote(leftovers)}
trap 'echo "refuse_leftovers $?" >>"$LOG"' EXIT
refuse_leftovers legion-e2etest`,
    { TMPDIR: dir }
  );
}

const refused = (ran: Ran) => ran.lines.filter((line) => line.startsWith("fail:")).length;

test("refuse_leftovers lists no container where the run chose host services", () => {
  const ran = leftoverRun("host", "one", "created");
  expect({ lines: ran.lines, stderr: ran.stderr }).toEqual({
    lines: ["refuse_leftovers 0"],
    stderr: "",
  });
});

test("refuse_leftovers refuses, within its bound, a daemon that does not list the containers", () => {
  const ran = leftoverRun("docker", "silent", "created");
  expect({
    withinBound: ran.seconds < ENDED_AT_BOUND_S,
    refused: refused(ran),
    last: ran.lines.at(-1),
  }).toEqual({
    withinBound: true,
    refused: 1,
    last: "refuse_leftovers 2",
  });
});

test("refuse_leftovers refuses a run that chose no backend, and asks docker nothing", () => {
  const ran = leftoverRun(undefined, "one", "created");
  expect({
    asked: ran.lines.filter((line) => line.startsWith("docker ")),
    namesTheChoice: ran.lines.some(
      (line) => line.startsWith("fail:") && line.includes("choose_rig_backend")
    ),
    last: ran.lines.at(-1),
  }).toEqual({ asked: [], namesTheChoice: true, last: "refuse_leftovers 2" });
});

test("refuse_leftovers refuses, within its bound, a listed container whose inspect does not answer", () => {
  const ran = leftoverRun("docker", "one", "silent");
  expect({
    withinBound: ran.seconds < ENDED_AT_BOUND_S,
    refused: refused(ran),
    last: ran.lines.at(-1),
  }).toEqual({
    withinBound: true,
    refused: 1,
    last: "refuse_leftovers 2",
  });
});

test("refuse_leftovers passes a listed container that went away before its inspect", () => {
  const ran = leftoverRun("docker", "one", "gone");
  expect({ refused: refused(ran), last: ran.lines.at(-1) }).toEqual({
    refused: 0,
    last: "refuse_leftovers 0",
  });
});

test("refuse_leftovers names a listed container of an earlier run whose driver is gone", () => {
  const ran = leftoverRun("docker", "one", "created");
  expect({
    namesIt: ran.lines.some(
      (line) => line.startsWith("fail:") && line.includes("legion-e2etest-pg-4194304")
    ),
  }).toEqual({ namesIt: true });
});

test("refuse_leftovers reads the inspect's answer, not its warnings, when docker warns and answers", () => {
  const ran = leftoverRun("docker", "one", "warns");
  expect({
    namesIt: ran.lines.some(
      (line) => line.startsWith("fail:") && line.includes("legion-e2etest-pg-4194304")
    ),
    last: ran.lines.at(-1),
  }).toEqual({ namesIt: true, last: "refuse_leftovers 0" });
});

test("refuse_leftovers passes a daemon that lists no container", () => {
  const ran = leftoverRun("docker", "none", "created");
  expect(ran.lines).toEqual([
    "docker ps -a --filter name=^legion-e2etest- --format {{.Names}}",
    "refuse_leftovers 0",
  ]);
});

// single-node-acceptance.sh's own Docker calls, after it chose Docker: each ends at its bound and
// refuses when the daemon stops answering.
const singleNodeDaemon = `[ ! -e "$STATE/silent" ] || exec sleep 600
case "$1 $2" in
  "image inspect") case $3 in
      -f) echo c0ffee ;;
      *) [ -e "$STATE/built" ] || { echo "Error response from daemon: No such image: $3" >&2; exit 1; } ;;
    esac ;;
  "build "*) touch "$STATE/built" ;;
esac`;

function singleNodeScript(dir: string, body: string, wait: string, serviceWait = "300"): string {
  return `${rigAssignment("rig_docker_wait")}
rig_docker_wait=${wait} rig_service_wait=${serviceWait} rig_build_wait=600 rig_backend=docker
work=${shellQuote(path.join(dir, "work"))} evidence=$work/evidence source_root=$work
pg_container=pg-test rig_postgres_id=cid rig_postgres_creating= listener_container=listener-test
compose_project=legion-sna-test envoy_compose_file=$work/compose.yml
envoy_compose_started= envoy_compose_answered= dispatch_identity_listener_env=(ENVOY_OIDC_ISSUER=x)
port_nats= port_listener= review_app_id=1 run_word=test nats_host=127.0.0.2
fail() { printf 'fail: %s\\n' "$*" >>"$LOG"; exit 1; }
note() { :; }
sleep() { :; }
git() { case $* in *rev-parse*) echo c0ffee ;; esac; }
free_port() { local n=40000; [ ! -f "$STATE/port" ] || read -r n <"$STATE/port"; echo $((n + 1)) >"$STATE/port"; echo $((n + 1)); }
until_true() { shift 2; "$@"; }
listener_answers() { :; }
cat() { if [ $# = 0 ]; then command cat; else echo secret; fi; }
${["rig_on_docker", "rig_docker", "rig_psql"].map(rigFunctions).join("\n")}
${body}
echo end >>"$LOG"`;
}

test("single-node's teardown ends at its bound and reports what it could not remove when the daemon stops answering", () => {
  const dir = scene(singleNodeDaemon);
  writeFileSync(path.join(dir, "state/silent"), "");
  const ran = run(
    dir,
    singleNodeScript(
      dir,
      `${["remove_container", "remove_postgres", "envoy_compose", "remove_envoy"].map(singleNodeFunctions).join("\n")}
envoy_compose_started=1 envoy_compose_answered=1
remove_postgres; echo "remove_postgres $?" >>"$LOG"
remove_envoy; echo "remove_envoy $?" >>"$LOG"`,
      "0.1",
      "0.1"
    )
  );
  expect({
    withinBounds: ran.code !== null,
    results: ran.lines.filter((line) => line.startsWith("remove_")),
  }).toEqual({ withinBounds: true, results: ["remove_postgres 1", "remove_envoy 1"] });
});

test("build_envoy_image refuses an image inspect that does not answer, and builds only an image docker says it lacks", () => {
  const silent = scene(singleNodeDaemon);
  writeFileSync(path.join(silent, "state/silent"), "");
  const quiet = run(
    silent,
    singleNodeScript(
      silent,
      `${singleNodeFunctions("build_envoy_image")}\nbuild_envoy_image`,
      "0.5"
    )
  );
  const lacking = scene(singleNodeDaemon);
  const built = run(
    lacking,
    singleNodeScript(lacking, `${singleNodeFunctions("build_envoy_image")}\nbuild_envoy_image`, "5")
  );
  expect({
    quiet: {
      code: quiet.code,
      built: calls(quiet.lines).includes("docker build"),
      refused: refused(quiet),
    },
    lacking: { code: built.code, calls: calls(built.lines) },
  }).toEqual({
    quiet: { code: 1, built: false, refused: 1 },
    lacking: { code: 0, calls: ["docker image", "docker build", "docker image", "end"] },
  });
});

test("counter_db ends at its bound when the daemon stops answering", () => {
  const dir = scene(singleNodeDaemon);
  writeFileSync(path.join(dir, "state/silent"), "");
  const ran = run(
    dir,
    singleNodeScript(
      dir,
      `${singleNodeFunctions("counter_db")}\ncounter_db 'select 1' || echo "counter_db $?" >>"$LOG"`,
      "0.5"
    )
  );
  expect({ withinBound: ran.seconds < ENDED_AT_BOUND_S, lines: ran.lines.slice(-2) }).toEqual({
    withinBound: true,
    lines: ["counter_db 137", "end"],
  });
});

test("start_envoy's compose up ends at its bound and leaves whether compose answered unknown", () => {
  const dir = scene(singleNodeDaemon);
  const compose = path.join(dir, "work/packages/envoy/deploy/compose");
  mkdirSync(compose, { recursive: true });
  writeFileSync(path.join(compose, "single-node.compose.yml"), "");
  writeFileSync(path.join(dir, "state/silent"), "");
  const ran = run(
    dir,
    singleNodeScript(
      dir,
      `${["envoy_compose", "start_envoy"].map(singleNodeFunctions).join("\n")}
build_envoy_image() { :; }
trap 'echo "started=\${envoy_compose_started} answered=\${envoy_compose_answered}" >>"$LOG"' EXIT
start_envoy`,
      "1",
      "1"
    )
  );
  expect({
    withinBound: ran.code !== null && ran.seconds < ENDED_AT_BOUND_S,
    // started=1 says the run reached compose up, and an unset answered says its bound killed it
    // (137): neither needs the fake to start and log its call on a loaded host.
    refused: refused(ran),
    compose: ran.lines.at(-1),
  }).toEqual({
    withinBound: true,
    refused: 1,
    compose: "started=1 answered=",
  });
});
