import { copyFileSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { scriptAssignments, scriptFunctions, shellQuote } from "./script-functions";

// The harness of the rigs' Docker rows (rig-services, leftovers and single-node-docker tests). A row
// runs a bash script against a fake docker client on PATH that logs each call to $LOG and reads
// files the script creates as it goes: "up" makes it answer, and "silent" makes every call hang, as
// a daemon that stopped answering would.
//
// A row proves that a silent call ended at its bound, not at the fake's 600 s sleep, from the rig's
// own status, notices and clock. Spawning a process can take a second on a loaded host, so a call
// the fake must answer runs under a bound of seconds, and the bash run gets SPAWN_LIMIT_MS: a run
// that reaches it hung, and its row fails. "Ended at its bound" means under ENDED_AT_BOUND_S, far
// below 600 s. The targets run each file with `bun test --timeout=45000` (BUILD.bazel), above
// SPAWN_LIMIT_MS.
export const SPAWN_LIMIT_MS = 40_000;
export const ENDED_AT_BOUND_S = 20;

export const rigServices = path.join(import.meta.dir, "rig-services.sh");
export const dockerCallFile = path.join(import.meta.dir, "docker-call.sh");
export const dockerCallSource = `source ${shellQuote(dockerCallFile)}`;
const testPython = Bun.which("python3") ?? "";
if (!testPython) throw new Error("the bounded Docker runner's tests need python3 on PATH");
export const dockerTestPath = (client: string) =>
  [client, path.dirname(testPython), "/usr/bin", "/bin"].join(":");
export const rigFunctions = scriptFunctions(
  rigServices,
  path.join(import.meta.dir, "tmux-deployment.sh"),
  path.join(import.meta.dir, "workflow.sh")
);
export const rigAssignment = scriptAssignments(rigServices);

export type Ran = { code: number | null; seconds: number; stderr: string; lines: string[] };

export function run(
  dir: string,
  script: string,
  env: Record<string, string> = {},
  limitMs = SPAWN_LIMIT_MS
): Ran {
  const log = path.join(dir, "calls.log");
  const started = performance.now();
  const result = Bun.spawnSync(["/bin/bash", "-c", `${dockerCallSource}\n${script}`], {
    env: {
      PATH: dockerTestPath(path.join(dir, "bin")),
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

// scenes makes a directory per row with the fake docker client and psql on PATH, and the fake
// checkout `root` whose packages/daemon/docker/legion-testpg the tmux rig's start_postgres runs.
export function scenes(prefix: string): (fakeDocker: string) => string {
  const scratch = temporaryDirectories(prefix);
  return (fakeDocker) => {
    const dir = scratch();
    for (const sub of ["bin", "state", "work/evidence/logs", "root/packages/daemon/docker"])
      mkdirSync(path.join(dir, sub), { recursive: true });
    writeFileSync(path.join(dir, "work/postgres-password"), "p\n");
    const tool = (file: string, body: string) =>
      writeFileSync(path.join(dir, file), `#!/bin/sh\n${body}\n`, { mode: 0o755 });
    tool("bin/docker", `printf 'docker %s\\n' "$*" >>"$LOG"\n${fakeDocker}`);
    tool("bin/psql", `printf 'psql %s\\n' "$*" >>"$LOG"`);
    tool("root/packages/daemon/docker/legion-testpg", `printf 'legion-testpg %s\\n' "$1" >>"$LOG"`);
    return dir;
  };
}

export const calls = (lines: string[]) =>
  lines.map((line) => line.split(" ").slice(0, 2).join(" "));

export const refused = (ran: Ran) => ran.lines.filter((line) => line.startsWith("fail:")).length;

// A stderr line that names the call and its bound, in whatever words.
export const namesCallAndBound = (stderr: string, call: string, bound: string) =>
  stderr
    .split("\n")
    .some(
      (line) =>
        line.includes(call) &&
        new RegExp(`(^|[^0-9.])${bound.replace(".", "\\.")}([^0-9]|$)`).test(line)
    );

// The fake daemon of the services rows: it answers while $STATE/up exists, and every call hangs
// once $STATE/silent does.
export const daemon = `[ ! -e "$STATE/silent" ] || exec sleep 600
[ -e "$STATE/up" ] || { echo 'Cannot connect to the Docker daemon' >&2; exit 1; }
case $1 in
  version) echo 29.1.0 ;;
  context) echo unix:///var/run/docker.sock ;;
  run) echo cid ;;
  inspect) echo 172.17.0.2 ;;
esac`;

// A rig script that starts and stops the run's services with the fakes on PATH; WAIT is
// rig_docker_wait. start_docker_postgres's dial of the container's address is logged, not made.
export function rigScript(dir: string, body: string, wait = "2"): string {
  const root = path.join(dir, "root");
  for (const file of ["scripts/e2e/lib/postgres-image.sh", "bazel/images/images.MODULE.bazel"]) {
    const destination = path.join(root, file);
    mkdirSync(path.dirname(destination), { recursive: true });
    copyFileSync(path.resolve(import.meta.dir, "../../..", file), destination);
  }
  const functions = path.join(dir, "rig-functions.sh");
  writeFileSync(
    functions,
    [
      "docker_daemon",
      "choose_rig_backend",
      "rig_on_docker",
      "rig_docker",
      "rig_psql",
      "pg_dsn",
      "start_docker_postgres",
      "start_postgres",
      "start_nats",
      "stop_rig_services",
      "db_value",
    ]
      .map(rigFunctions)
      .join("\n")
  );
  return `${rigAssignment("rig_service_wait")}
${rigAssignment("rig_docker_wait")}
${rigAssignment("rig_backend")}
${rigAssignment("pg_query")}
rig_docker_wait=${wait}
root=${shellQuote(root)} work=${shellQuote(path.join(dir, "work"))}
evidence=$work/evidence deployment_tag=legion-e2etest
pg_container=pg-test pg_url= testpg_dir= nats_pid= nats_host=127.0.0.2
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
address_answers() { printf 'dial %s %s\\n' "$1" "$2" >>"$LOG"; }
. ${shellQuote(functions)}
${body}
echo end >>"$LOG"`;
}
