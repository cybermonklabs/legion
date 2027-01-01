import { expect, test } from "bun:test";
import { once } from "node:events";
import {
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  realpathSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { watch } from "node:fs/promises";
import path from "node:path";
import { hostTool, skipWithout } from "@legion/test-fixtures/host-tools";
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  calls,
  dockerCallFile,
  dockerCallSource,
  dockerTestPath,
  ENDED_AT_BOUND_S,
  namesCallAndBound,
  rigFunctions,
  run,
  SPAWN_LIMIT_MS,
  scenes,
} from "./rig-docker-harness";
import { scriptFunctions, shellQuote } from "./script-functions";

// rig_docker (rig-services.sh) on its own: it runs docker only where the run chose Docker, and
// ends each call at its bound, saying so.

const scene = scenes("rig-docker");
const tmuxTmpPrefix = "tmux";
const tmuxDriverTmpdir = temporaryDirectories(tmuxTmpPrefix, {
  root: socketRoot("rig-docker.test.ts's daemon tmux socket", (root) =>
    socketPathRefusal(
      path.join(
        root,
        `${tmuxTmpPrefix}-XXXXXX`,
        "legion-e2emt.XXXXXXXXXX.XXXXXXXX/tmux/tmux-XXXXXXXXXX/legion-XXXXXXXXXX"
      )
    )
  ),
});
const untilTrue = scriptFunctions(path.join(import.meta.dir, "rig.sh"))("until_true");

test("the rig refuses direct Docker but its bounded daemon path still works", () => {
  const dir = scene(`case $1 in version) echo '29.1.0';; ps) echo 'from the daemon';; esac`);
  const result = run(
    dir,
    `${rigFunctions("docker_daemon")}
${rigFunctions("choose_rig_backend")}
${rigFunctions("rig_docker")}
rig_docker_wait=5
status=0
bash -c 'env docker ps' || status=$?
printf 'direct status %s\\n' "$status" >>"$LOG"
status=0
env docker-compose ps || status=$?
printf 'compose status %s\\n' "$status" >>"$LOG"
choose_rig_backend || exit $?
reply=$(rig_docker ps && [ "$rig_docker_complete" = yes ]) || exit $?
printf '%s\\n' "$reply" >>"$LOG"`
  );
  expect(result.code).toBe(0);
  expect(result.stderr).toContain("direct docker calls are not allowed");
  expect(result.stderr).toContain("rig_docker");
  const composeRefusal = result.stderr.split("\n").find((line) => line.includes("docker-compose"));
  expect(composeRefusal).toContain("rig_docker compose");
  expect(composeRefusal).toContain("docker_call");
  expect(composeRefusal).toContain("docker compose");
  expect(result.lines).toEqual([
    "direct status 126",
    "compose status 126",
    "docker version --format {{.Server.Version}}",
    "docker ps",
    "from the daemon",
  ]);
});

test("the automatic-upgrade driver gives its container a route through the bounded Docker runner", () => {
  const dir = scene(`
case " $* " in
  *" ip route add "*)
    [ "\${LEGION_CALL_OWNER:-}" = "$PPID" ] || exit 83
    printf 'supervised route\\n' >>"$LOG" ;;
esac
case $1 in inspect) echo 172.17.0.2 ;; exec) printf '%s\\n' '--- PASS: TestRoute (0.00s)' ;; esac`);
  const driver = scriptFunctions(path.join(import.meta.dir, "../automatic-upgrade-kind.sh"));
  const ran = run(
    dir,
    `${driver("run_driver")}
root=${shellQuote(path.resolve(import.meta.dir, "../../.."))}
kind_busybox=route-fixture-image image=worker-fixture-image
work=$STATE evidence=$STATE cluster=local-test test_name=TestRoute
pod_range=10.0.0.0/24 kind_broker_node_ip=172.17.0.3
kind_k() { :; }
note() { :; }
fail() { printf '%s\\n' "$*" >&2; exit 1; }
go_tests_passed() { grep -q 'PASS: TestRoute' "$1"; }
docker() { PATH="$FIXTURE_PATH" command docker "$@"; }
run_driver positive`,
    { FIXTURE_PATH: dockerTestPath(path.join(dir, "bin")) }
  );
  expect({
    status: ran.code,
    diagnostics: ran.stderr,
    supervised: ran.lines.includes("supervised route"),
  }).toEqual({ status: 0, diagnostics: "", supervised: true });
  expect(ran.lines).toContain(
    "docker run --rm --cpus 0.1 --memory 64m --user 0:0 --network container:local-test-positive --cap-add NET_ADMIN route-fixture-image ip route add 10.0.0.0/24 via 172.17.0.3"
  );
});

for (const driver of ["claude-backend-tmux", "multi-task-release", "single-node-acceptance"]) {
  test(`${driver} guards Docker in the driver and its scratch Dispatch child`, () => {
    const dir = scene("printf 'Docker stand-in reached\\n'");
    const state = path.join(dir, "state");
    const startup = path.join(dir, "startup.sh");
    const startupCommand =
      driver === "single-node-acceptance"
        ? 'app_credential_unsets "$implement_app_secret" ${review_app_secret:+"$review_app_secret"}'
        : "unset DISPATCH_TOKEN";
    writeFileSync(
      path.join(state, "dispatch"),
      '#!/bin/sh\nprintf "dispatch resolves %s\\n" "$(command -v docker)" >>"$LOG"\nexec docker ps\n',
      { mode: 0o755 }
    );
    writeFileSync(
      startup,
      `if [[ \${0##*/} != ${shellQuote(`${driver}.sh`)} ]]; then return; fi
export LEGION_E2E_SUBREAPER="$$ fixture"
# Substitute the external gateway check while keeping the Docker adapter,
# path snapshot, and service handoff.
bash() {
  case $1 in */model-gateway-unserved.sh) return 0;; esac
  command bash "$@"
}
curl() { echo 'the test reached a live prerequisite' >&2; exit 97; }
gh() { echo 'the test reached a live prerequisite' >&2; exit 97; }
at_startup() {
  trap - DEBUG
  local rc=0
  env docker ps || rc=$?
  printf 'driver %s\\n' "$rc" >>"$LOG"
  printf 'fixture\\n' >"$work/dispatch-token"
  printf 'fixture\\n' >"$work/envoy-token"
  app_key_unsets=() dispatch_identity_dispatch_env=() dispatch_broker_dispatch_env=()
  pg_url=postgres://localhost nats_host=localhost listener_host=localhost port_nats=4222 port_dispatch=5432
  dispatch_pid=fixture
  start_held() {
    while [[ $1 != -- ]]; do shift; done
    shift
    local status=0
    "$@" || status=$?
    printf 'dispatch %s\\n' "$status" >>"$LOG"
  }
  await_start() { :; }
  start_scratch_dispatch "$STATE/dispatch"
  exit 0
}
set -T
startup_command=${shellQuote(startupCommand)}
trap 'if [[ $BASH_COMMAND == "$startup_command" ]]; then at_startup; fi' DEBUG
`
    );
    const script = path.join(import.meta.dir, "..", `${driver}.sh`);
    const root = path.resolve(import.meta.dir, "../../..");
    let args: string[] = [];
    if (driver === "single-node-acceptance") {
      const source = path.join(dir, "selected");
      mkdirSync(path.join(source, "packages", "daemon"), { recursive: true });
      args = ["--scenario", "counter-control", "--source", source];
    }
    const log = path.join(dir, "calls.log");
    const ran = Bun.spawnSync(["/bin/bash", script, ...args], {
      env: {
        BASH_ENV: startup,
        PATH: dockerTestPath(path.join(dir, "bin")),
        TMPDIR: dir,
        HOME: dir,
        LOG: log,
        STATE: state,
        ...(driver === "single-node-acceptance"
          ? {
              LEGION_E2E_MODEL_ROUTE: "gateway",
              SINGLE_NODE_REVIEW_APP_ID: "123456",
              SINGLE_NODE_REVIEW_APP_SECRET: "FIXTURE_APP",
            }
          : {}),
      },
      cwd: root,
      timeout: SPAWN_LIMIT_MS,
    });
    if (ran.exitCode !== 0) throw new Error(`${driver} startup: ${ran.stdout}\n${ran.stderr}`);
    expect({
      status: ran.exitCode,
      calls: existsSync(log) ? readFileSync(log, "utf8").trim().split("\n") : [],
      diagnostics: `${ran.stderr.toString()}\n${ran.stdout.toString()}`.includes(
        "direct docker calls are not allowed"
      ),
    }).toEqual({
      status: 0,
      calls: [
        "driver 126",
        `dispatch resolves ${path.join(realpathSync(import.meta.dir), "docker-path/docker")}`,
        "dispatch 126",
      ],
      diagnostics: true,
    });
  });
}

for (const [driver, evidenceVar, args] of [
  ["claude-backend-tmux", "CLAUDE_E2E_EVIDENCE_DIR", []],
  ["multi-task-release", "MULTI_TASK_EVIDENCE_DIR", []],
  ["single-node-acceptance", "SINGLE_NODE_EVIDENCE_DIR", ["--scenario", "counter-control"]],
] as const) {
  test(`${driver} reaches its proof with the requested model route and removes its helper on failure`, () => {
    const dir = scene("");
    const root = path.resolve(import.meta.dir, "../../..");
    const startup = path.join(dir, "model-startup.sh");
    const evidence = path.join(dir, "evidence");
    const key = path.join(dir, "key");
    writeFileSync(key, "fixture-key\n", { mode: 0o600 });
    // A release tree distinct from the driver checkout catches accidentally
    // resolving the installer against the build subject rather than the harness.
    const release = path.join(dir, "release");
    for (const member of ["scripts/e2e/lib/install-plugin-profile.sh", ".omp-pin"]) {
      const file = path.join(release, member);
      mkdirSync(path.dirname(file), { recursive: true });
      writeFileSync(file, "");
    }
    for (const member of [
      "packages/daemon/cmd/legion",
      "packages/daemon/cmd/legiond",
      "packages/envoy/cmd/dispatch",
      "packages/envoy/cmd/listener",
    ])
      mkdirSync(path.join(release, member), { recursive: true });
    const kit = path.join(dir, "kit");
    mkdirSync(kit);
    for (const name of ["legion", "legiond", "envoy-dispatch"])
      writeFileSync(path.join(kit, name), "", { mode: 0o755 });
    writeFileSync(
      startup,
      `[[ \${0##*/} == ${shellQuote(`${driver}.sh`)} ]] || return 0
export LEGION_E2E_SUBREAPER="$$ fixture"
bash() {
  case $1 in
    */model-gateway-unserved.sh) return 0 ;;
    */built-from.sh) printf '%s\\0' "$@" >"$FIXTURE/built-argv"; printf 'fixture build\\n'; return ;;
    */install-key-file-model-route.sh) printf '%s\\0' "$@" >"$FIXTURE/installer-argv" ;;
  esac
  command bash "$@"
}
isolate_prerequisites() {
  printf '%s\\n' "$work" >"$FIXTURE/work-path"
  printf '%s\\n' "$profile" >"$FIXTURE/profile"
  # Keep the real argument validation, installer, and EXIT cleanup. Stub
  # services, GitHub and the operator's tooling, none of which owns this route.
  read_role_apps() { :; }
  choose_rig_backend() { rig_backend=docker; }
  refuse_leftovers() { :; }
  require_postgres() { :; }
  rig_docker() { [[ "$*" == "compose version" ]]; }
  model_key_preflight() { :; }
  write_role_apps() { :; }
  pinned_bun() { printf '%s\\n' /usr/bin/true; }
  read_app_logins() { :; }
  real_bin_path() { mkdir -p "$1"; printf '%s\\n' "$1"; }
  route_proof_human_gh() { :; }
  require_proof_human() { :; }
  note_github_route() { :; }
  gh() { [[ "$1 $2" == "repo view" ]]; }
  gh_bounded() { [[ "$1 $2" == "repo view" ]]; }
  git() { case $* in *' rev-parse '*) printf '%s\\n' fixture-commit;; esac; }
  make_omp_home() { mkdir -p "$1/.omp"; }
  resolve_claude_code() { claude_bin=/usr/bin/true; }
  native_program() { printf '%s\\n' "$1"; }
  fresh_project_key() { printf '%s\\n' TEST; }
  stop_tree() { :; }
  stop_pid() { :; }
  stop_rig_services() { :; }
  stop_marked_processes() { :; }
  release_nats_host() { :; }
  collect_transcripts() { :; }
  remove_run_branch() { :; }
  remove_run_branches() { :; }
  stop_agents() { :; }
  stop_runner() { :; }
  remove_run_github() { :; }
  github_read_back() { :; }
  remove_envoy() { :; }
  remove_postgres() { :; }
  tmux() { :; }
  mise() { :; }
  jj() { :; }
  go() { return 97; }
  bun() { return 97; }
  agent-secrets() { return 97; }
  claude() { return 97; }
  curl() { return 97; }
}
trap '
  case $BASH_COMMAND in
    "begin prerequisites") isolate_prerequisites ;;
    "begin rig"|"begin cases")
      trap - DEBUG
      printf "%s\\n" "$key_command" >"$FIXTURE/installed"
      test -x "$key_command" || exit 98
      printf "%s\\n" "proof reached" >"$evidence/reached"
      exit 42
      ;;
  esac
' DEBUG
set -T
`
    );
    const ran = Bun.spawnSync(
      [
        "/bin/bash",
        path.join(root, "scripts/e2e", `${driver}.sh`),
        ...args,
        ...(driver === "single-node-acceptance" ? ["--source", release, "--kit", kit] : []),
      ],
      {
        env: {
          BASH_ENV: startup,
          PATH: dockerTestPath(path.join(dir, "bin")),
          TMPDIR: tmuxDriverTmpdir(),
          HOME: dir,
          FIXTURE: dir,
          [evidenceVar]: evidence,
          MULTI_TASK_RELEASE_TREE: release,
          LEGION_E2E_MODEL_ROUTE: "key-file",
          LEGION_E2E_MODEL: "anthropic/fixture-model",
          LEGION_E2E_ANTHROPIC_KEY_FILE: key,
          SINGLE_NODE_REVIEW_APP_ID: "123456",
          SINGLE_NODE_REVIEW_APP_SECRET: "FIXTURE_APP",
        },
        cwd: dir,
        timeout: SPAWN_LIMIT_MS,
      }
    );
    const argvFile = path.join(dir, "installer-argv");
    if (!existsSync(argvFile))
      throw new Error(
        `${driver} did not reach the installer (${ran.exitCode}): ${ran.stdout}\n${ran.stderr}`
      );
    const work = readFileSync(path.join(dir, "work-path"), "utf8").trim();
    const profile = readFileSync(path.join(dir, "profile"), "utf8").trim();
    const installer = path.join(root, "scripts/e2e/lib/install-key-file-model-route.sh");
    const fromShared = driver === "multi-task-release";
    const helper = path.join(work, "model-gateway-key/anthropic-key");
    if (driver === "single-node-acceptance") {
      expect(readFileSync(path.join(dir, "built-argv"), "utf8").split("\0").slice(0, -1)).toEqual([
        path.join(root, "scripts/e2e/lib/built-from.sh"),
        release,
        ...["legion", "legiond", "envoy-dispatch"].map((name) => path.join(kit, name)),
      ]);
      expect(readFileSync(path.join(evidence, "build-info.txt"), "utf8")).toBe("fixture build\n");
    }
    expect({
      code: ran.exitCode,
      installer: readFileSync(argvFile, "utf8").split("\0").slice(0, -1),
      installed: existsSync(path.join(dir, "installed"))
        ? readFileSync(path.join(dir, "installed"), "utf8").trim()
        : ran.stdout.toString() + ran.stderr.toString(),
      leftover: ["model-gateway-key", "model-key"].filter((name) =>
        existsSync(path.join(work, name))
      ),
      workKept: existsSync(work),
      evidence:
        existsSync(path.join(evidence, "reached")) &&
        readFileSync(path.join(evidence, "reached"), "utf8"),
    }).toEqual({
      code: 42,
      installer: [
        installer,
        "--profile",
        profile,
        "--home",
        path.join(work, "omp-home"),
        "--dest",
        path.join(evidence, "model-gateway"),
        "--key-dir",
        path.dirname(helper),
        "--key-file",
        key,
        "--base-url",
        "https://api.anthropic.com",
        ...(fromShared ? ["--model", "anthropic/fixture-model"] : []),
      ],
      installed: helper,
      leftover: [],
      workKept: true,
      evidence: "proof reached\n",
    });
  });
}

// The installer's preflight runs the key command the profile runs, so a key directory where that
// file cannot run (a noexec mount, say) is refused before the profile exists.
test("install-key-file-model-route.sh refuses a key command that cannot run, before it writes the profile", () => {
  const install = (runnable: boolean) => {
    const dir = scene("");
    const key = path.join(dir, "key");
    writeFileSync(key, "fixture-key\n", { mode: 0o600 });
    const home = path.join(dir, "omp-home");
    mkdirSync(path.join(home, ".omp"), { recursive: true });
    const startup = path.join(dir, "startup.sh");
    writeFileSync(
      startup,
      runnable
        ? ""
        : 'chmod() { case $2 in */anthropic-key) command chmod 0600 "$2" ;; *) command chmod "$@" ;; esac; }\n'
    );
    const ran = Bun.spawnSync(
      [
        "/bin/bash",
        path.join(import.meta.dir, "install-key-file-model-route.sh"),
        ...["--profile", "route-test", "--home", home, "--dest", path.join(dir, "record")],
        ...["--key-dir", path.join(dir, "key-dir"), "--key-file", key],
      ],
      { env: { BASH_ENV: startup, HOME: dir, PATH: "/usr/bin:/bin" }, timeout: SPAWN_LIMIT_MS }
    );
    return {
      code: ran.exitCode,
      profile: existsSync(path.join(home, ".omp/profiles/route-test/agent/models.yml")),
      refusal: ran.stderr.toString().includes("the preflight got no key"),
    };
  };
  expect(install(true)).toEqual({ code: 0, profile: true, refusal: false });
  expect(install(false)).toEqual({ code: 1, profile: false, refusal: true });
});

// The manual credential proof's teardown: a Docker removal the daemon does not confirm fails a run
// that had passed, after the rest of the teardown has run, and an earlier failure keeps its status.
const credential = scriptFunctions(path.join(import.meta.dir, "../dispatch-compose-credential.sh"));
for (const [name, runStatus, composeStatus, imageStatus, exit, named] of [
  ["a run whose removals Docker confirms", 0, 0, 0, 0, []],
  ["an unconfirmed Compose removal", 0, 1, 0, 1, ["Compose project dcc-test"]],
  ["an unconfirmed image removal", 0, 0, 137, 137, ["the Envoy image fixture-tag"]],
  ["an earlier failure", 2, 1, 137, 2, ["Compose project dcc-test", "the Envoy image fixture-tag"]],
] as const) {
  test(`dispatch-compose-credential's cleanup exits ${exit} after ${name}`, () => {
    const wanted: string[] = [...named];
    const dir = scene("");
    const ran = run(
      dir,
      `${credential("teardown")}
${credential("cleanup")}
work=$STATE/work evidence=$STATE/evidence project=dcc-test image_tag=fixture-tag image_built=true
database_made=true database=fixture stack_pid= stack_tmp=
mkdir -p "$work" "$evidence" && printf 'fixture\\n' >"$work/compose.env"
compose() { printf 'compose %s\\n' "$1" >>"$LOG"; [ "$1" != down ] || return "$COMPOSE_STATUS"; }
credential_docker() { printf 'docker %s %s\\n' "$3" "$4" >>"$LOG"; return "$IMAGE_STATUS"; }
psql_env() { printf 'psql %s\\n' "$*" >>"$LOG"; }
(cleanup ${runStatus}) >/dev/null
printf 'exit %s\\n' "$?" >>"$LOG"`,
      { COMPOSE_STATUS: String(composeStatus), IMAGE_STATUS: String(imageStatus) }
    );
    expect({
      lines: ran.lines,
      named: wanted.filter((resource) => ran.stderr.includes(`confirm removal of ${resource}`)),
    }).toEqual({
      lines: [
        "compose logs",
        "compose down",
        "docker image rm",
        "psql pg_dsn -Xq -c drop database if exists fixture with (force)",
        `exit ${exit}`,
      ],
      named: wanted,
    });
  });
}

test("composed-workflows starts the live proof with the selected checkout and evidence directory", () => {
  const dir = scene("");
  const checkout = path.join(dir, "checkout");
  mkdirSync(path.join(checkout, "node_modules"), { recursive: true });
  symlinkSync(path.join(import.meta.dir, "../.."), path.join(checkout, "scripts"));
  symlinkSync(path.resolve(import.meta.dir, "../../../packages"), path.join(checkout, "packages"));
  const build = path.join(dir, "build");
  mkdirSync(build);
  const packed = Bun.spawnSync([
    "/usr/bin/tar",
    "-cf",
    path.join(build, "cli.tar"),
    "--files-from",
    "/dev/null",
  ]);
  expect(packed.exitCode).toBe(0);
  const startup = path.join(dir, "proof-startup.sh");
  writeFileSync(
    startup,
    `bun() { return 97; }
jj() { return 97; }
go() { return 97; }
set -T
trap '
  if [[ $BASH_COMMAND == "begin prerequisites" && \${FUNCNAME[0]:-} == live_daemon_proof ]]; then
    printf "%s\\0" "$@" "$LEGION_E2E_REPO_ROOT" >"$FIXTURE/argv"
    trap - EXIT DEBUG
    exit 2
  fi
' DEBUG
`
  );
  const evidence = path.join(dir, "evidence");
  const script = path.join(checkout, "scripts/e2e/composed-workflows.sh");
  const ran = Bun.spawnSync(["/bin/bash", script], {
    env: {
      BASH_ENV: startup,
      PATH: dockerTestPath(path.join(dir, "bin")),
      HOME: dir,
      TMPDIR: dir,
      FIXTURE: dir,
      TEST_SRCDIR: dir,
      LEGION_TEST_PG_DSN: "postgres://127.0.0.1:5432/fixture",
      // loopback-dsn.py reads the DSN with libpq: the Bazel target declares one, and a run outside
      // Bazel finds the machine's own.
      ...(process.env.LOOPBACK_LIBPQ ? { LOOPBACK_LIBPQ: process.env.LOOPBACK_LIBPQ } : {}),
      LEGION_E2E_COMPOSED_BUILD: "build",
      LEGION_E2E_COVERED_MIGRATIONS_DISPATCH: path.join(build, "envoy-dispatch"),
      COMPOSED_WORKFLOWS_EVIDENCE_DIR: evidence,
    },
    cwd: dir,
    timeout: SPAWN_LIMIT_MS,
  });
  if (!existsSync(path.join(dir, "argv")))
    throw new Error(`composed-workflows did not reach its proof: ${ran.stdout}\n${ran.stderr}`);
  expect({
    status: ran.exitCode,
    args: readFileSync(path.join(dir, "argv"), "utf8").split("\0").slice(0, -1),
  }).toEqual({
    status: 2,
    args: [
      "composed workflows",
      "composed-workflows",
      "TestComposedWorkflowsLive",
      evidence,
      checkout,
    ],
  });
});

test("the rig loads its selected exec helper after a relative import and a directory change", () => {
  const dir = scene("");
  const root = path.resolve(import.meta.dir, "../../..");
  const other = path.join(dir, "state/packages/envoy/scripts/lib");
  mkdirSync(other, { recursive: true });
  writeFileSync(path.join(other, "exec-env.sh"), "return 9\n");
  const ran = run(
    dir,
    `root=${shellQuote(root)}
cd "$root"
. scripts/e2e/lib/rig.sh
cd "$STATE"
if read_exec_env && declare -F exec_with_env >/dev/null; then echo loaded >>"$LOG"; fi
unset -f exec_with_env
exec_env_read= root=$STATE
start_process() { echo unexpected-child >>"$LOG"; }
status=0
start_with_settings unused KEY=value -- /bin/true || status=$?
printf 'load failure %s, cached=%s\\n' "$status" "$exec_env_read" >>"$LOG"`
  );
  expect(ran.lines).toEqual(["loaded", "load failure 9, cached="]);
  expect(ran.stderr).toBe("");
});

function roundTripMs(name: string, composeClient?: string): number {
  const dir = scene("printf 'round-trip\\n'");
  const response = path.join(dir, "state/round-trip");
  const result = run(
    dir,
    `${rigFunctions("rig_docker")}
rig_backend=docker rig_docker_wait=15
rig_docker ${composeClient ? "compose version" : "version"} >${shellQuote(response)}`,
    composeClient ? { PATH: dockerTestPath(composeClient), HOME: dir } : {}
  );
  expect(result.code).toBe(0);
  const reply = readFileSync(response, "utf8");
  if (composeClient) expect(reply).toContain("Docker Compose");
  else
    expect({ reply, calls: result.lines }).toEqual({
      reply: "round-trip\n",
      calls: ["docker version"],
    });
  const baselineMs = Math.ceil(result.seconds * 1000);
  console.log(`${name}: one adapter round trip ${baselineMs} ms`);
  return baselineMs;
}

const PROMPT_MARGIN_MS = 5_000;

// Include the measured launch cost when the fixture must start before the runner can stop it.
function probeWindow(name: string, composeClient?: string) {
  const baseline = roundTripMs(name, composeClient);
  const bound = Math.ceil((1_000 + 3 * baseline) / 1000);
  const finishMs = bound * 1000 + 4 * baseline + PROMPT_MARGIN_MS;
  return { baseline, bound, finishMs };
}

function expectPrompt(name: string, elapsedMs: number, limitMs: number) {
  console.log(`${name}: ${Math.round(elapsedMs)} ms (limit ${limitMs} ms)`);
  expect(elapsedMs).toBeLessThan(limitMs);
}

for (const [end, script, how, complete] of [
  ["exit", "exit 137", "exit", "yes"],
  ["signal", '(kill -KILL "$$")', "signal", "no"],
  ["deadline", "exec 1>&- 2>&-; exec sleep 600", "deadline", "no"],
] as const) {
  test(`the adapter distinguishes status 137 from ${end}`, () => {
    const window = end === "deadline" ? probeWindow("status 137 at the deadline") : undefined;
    const bound = window?.bound ?? 5;
    const notice = window ? `docker inspect did not end within ${bound} s` : "";
    const dir = scene(`printf 'same output'
printf 'same diagnostic\\n' >&2
printf 'client-wrote %s\\n' "$$" >>"$LOG"
${script}`);
    const ran = run(
      dir,
      `
status=0
docker_call ${bound} ${shellQuote(notice)} docker inspect >"$STATE/output" || status=$?
printf 'result %s %s %s %s\\n' "$status" "$docker_call_how" "$docker_call_output" "$rig_docker_complete" >>"$LOG"
`
    );
    const client = ran.lines[1];
    expect(client).toMatch(/^client-wrote [1-9][0-9]*$/);
    expect(ran.lines).toEqual(["docker inspect", client, `result 137 ${how} complete ${complete}`]);
    expect(readFileSync(path.join(dir, "state/output"), "utf8")).toBe("same output");
    const diagnostic = `same diagnostic\n${notice ? `${notice}\n` : ""}`;
    expect(ran.stderr.startsWith(diagnostic)).toBe(true);
    const extra = ran.stderr.slice(diagnostic.length);
    if (window) {
      expect(ran.seconds).toBeGreaterThanOrEqual(bound);
      expectPrompt("status 137 at the deadline", ran.seconds * 1000, window.finishMs);
    }
    if (!window || !extra) {
      expect(ran.stderr).toBe(diagnostic);
    } else {
      const warning = extra.trimEnd();
      expect(warning).not.toContain("\n");
      expect(warning).toMatch(/\bcleanup\b/i);
      expect(warning.split(/\D+/)).toContain(client.split(" ")[1]);
    }
  });
}

test("a completed call does not hide an earlier incomplete call in the same poll", () => {
  const ran = run(
    scene(`case $1 in inspect) (kill -KILL "$$");; ps) echo healthy;; esac`),
    `${untilTrue}
${rigFunctions("rig_docker")}
work=$STATE evidence=$STATE rig_backend=docker rig_docker_wait=5 timeout_hook=
note() { :; }
fail() { printf '%s\\n' "$*" >>"$LOG"; exit 1; }
sample() { local answer; answer=$(rig_docker inspect) || :; answer=$(rig_docker ps) && [ "$answer" = healthy ]; }
until_true 30 mixed sample`
  );
  expect(ran.lines.slice(0, 2)).toEqual(["docker inspect", "docker ps"]);
  expect(ran.code).toBe(1);
  expect(ran.lines.at(-1)).toContain("signal");
});

test("a wait receives one record for each successful and ordinary failing call", () => {
  const ran = run(
    scene('[ "$1" = ps ] || exit 7'),
    `${untilTrue}
work=$STATE evidence=$STATE rig_backend=docker timeout_hook=
note() { :; }
fail() { return 1; }
sample() {
  local id how output status complete version rest
  docker_call 5 '' docker ps || exit 2
  docker_call 5 '' docker inspect || [ "$?" = 7 ] || exit 2
  while read -r version id how output status complete rest; do
    printf 'seen %s %s %s %s %s\\n' "$id" "$how" "$output" "$status" "$complete" >>"$LOG"
  done <"$rig_docker_poll_result_file"
  while read -r id; do
    printf 'registered %s\\n' "$id" >>"$LOG"
  done <"$rig_docker_registration_file"
}
until_true 20 "matching results" sample`
  );
  expect(ran.code).toBe(0);
  expect(ran.lines.slice(0, 2)).toEqual(["docker ps", "docker inspect"]);
  const records = ran.lines.slice(2, 4).map((line) => line.split(" "));
  expect(records.map((record) => record.slice(2))).toEqual([
    ["exit", "complete", "0", "yes"],
    ["exit", "complete", "7", "yes"],
  ]);
  expect(records[0][1]).not.toBe(records[1][1]);
  expect(ran.lines.slice(4)).toEqual(records.map((record) => `registered ${record[1]}`));
});

test("a failed journal append cannot authorize output or a successful wait", () => {
  const outcomes = ["writable", "read-only"].map((mode) => {
    const ran = run(
      scene(`printf payload
if [ "${mode}" = read-only ]; then
  chmod a-w "$rig_docker_poll_result_file" || exit 2
  [ ! -w "$rig_docker_poll_result_file" ] || exit 2
fi`),
      `${untilTrue}
work=$STATE evidence=$STATE rig_backend=docker timeout_hook=
note() { :; }
fail() { return 1; }
sample() {
  local status=0
  docker_call 8 '' docker ps >"$STATE/bytes" || status=$?
  chmod u+w "$rig_docker_poll_result_file" || exit 2
  printf 'result %s %s %s %s\\n' "$status" "$docker_call_how" "$docker_call_output" "$rig_docker_complete" >>"$LOG"
  printf 'bytes %s\\n' "$(<"$STATE/bytes")" >>"$LOG"
  if [ -s "$rig_docker_poll_result_file" ]; then
    printf 'recorded\\n' >>"$LOG"
  elif [ -r "$rig_docker_poll_result_file" ]; then
    printf 'empty\\n' >>"$LOG"
  fi
  return 0
}
until_true 20 "result fixture" sample`
    );
    return { mode, code: ran.code, events: ran.lines };
  });
  expect(outcomes).toEqual([
    {
      mode: "writable",
      code: 0,
      events: ["docker ps", "result 0 exit complete yes", "bytes payload", "recorded"],
    },
    {
      mode: "read-only",
      code: 1,
      events: ["docker ps", "result 125 unknown lost:stdout,stderr no", "bytes payload", "empty"],
    },
  ]);
});

for (const [damage, change] of [
  ["missing", 'rm "$3/result"'],
  ["truncated", 'printf "v1 %s exit complete 0 yes" "$id" >"$3/result"'],
  [
    "read-error",
    `target=/proc/self/mem
[ -r "$target" ] && : <"$target" 2>/dev/null || target=$STATE
ln -sfnT "$target" "$3/result"`,
  ],
  ["wrong identity", 'printf "v1 foreign exit complete 0 yes\\n" >"$3/result"'],
  ["wrong observed status", 'printf "v1 %s exit complete 7 yes\\n" "$id" >"$3/result"'],
  ["inconsistent kind and status", 'printf "v1 %s deadline complete 0 no\\n" "$id" >"$3/result"'],
  ["inconsistent completeness", 'printf "v1 %s exit lost:stdout 0 yes\\n" "$id" >"$3/result"'],
] as const) {
  test(`a ${damage} runner record cannot authorize use of output`, () => {
    const dir = scene("printf payload");
    const python = Bun.which("python3");
    if (!python) throw new Error("Python is required for the runner fixture");
    writeFileSync(
      path.join(dir, "bin/python3"),
      `#!/bin/bash
${shellQuote(python)} "$@" || exit $?
[ "$1" = -S ] && shift
id=\${3##*/}
${change}
`,
      { mode: 0o755 }
    );
    const ran = run(
      dir,
      `status=0
docker_call 5 '' docker ps >"$STATE/bytes" || status=$?
printf 'result %s %s %s %s\\n' "$status" "$docker_call_how" "$rig_docker_complete" "$(<"$STATE/bytes")" >>"$LOG"`
    );
    expect(ran.lines).toEqual(["docker ps", "result 125 unknown no payload"]);
  });
}

test("a poll journal with a NUL in the kind cannot authorize success", () => {
  const outcomes = ["exit", "ex\\000it", "ex!it"].map((kind) => {
    const ran = run(
      scene("printf payload"),
      `${untilTrue}
work=$STATE evidence=$STATE rig_backend=docker timeout_hook=
note() { :; }
fail() { printf '%s\\n' "$*" >>"$LOG"; exit 1; }
sample() {
  local answer version id rest
  answer=$(docker_call 8 '' docker ps) || return
  printf 'client delivered %s\\n' "$answer" >>"$LOG"
  IFS=' ' read -r version id rest <"$rig_docker_poll_result_file" || return
  printf 'v1 %s ${kind} complete 0 yes 8 docker/ps -\\n' "$id" >"$rig_docker_poll_result_file"
  [ "$answer" = payload ]
}
until_true 20 "result fixture" sample`
    );
    return {
      kind,
      status: ran.code,
      calls: ran.lines.filter((line) => line === "docker ps"),
      delivered: ran.lines.includes("client delivered payload"),
    };
  });
  expect(outcomes).toEqual([
    { kind: "exit", status: 0, calls: ["docker ps"], delivered: true },
    { kind: "ex\\000it", status: 1, calls: ["docker ps"], delivered: true },
    { kind: "ex!it", status: 1, calls: ["docker ps"], delivered: true },
  ]);
});

// Each record breaks one format rule of the runner's record, v1 ID HOW OUTPUT STATUS COMPLETE,
// and is otherwise one that docker_call_decode accepts beside the well-formed record.
const wellFormedRecord = "v1 a.b-1 exit complete 0 yes";
for (const [rule, record] of [
  ["a version other than v1", "v2 a.b-1 exit complete 0 yes"],
  ["a doubled space", "v1 a.b-1  exit complete 0 yes"],
  ["a leading space", " v1 a.b-1 exit complete 0 yes"],
  ["a trailing space", "v1 a.b-1 exit complete 0 yes "],
  ["a second line", `${wellFormedRecord}\n${wellFormedRecord}`],
  ["five fields", "v1 a.b-1 exit complete 0"],
  ["seven fields", "v1 a.b-1 exit complete 0 yes yes"],
  ["an identity outside its alphabet", "v1 a_b exit complete 0 yes"],
  ["an identity of 65 bytes", `v1 ${"x".repeat(65)} exit complete 0 yes`],
  ["an unknown kind", "v1 a.b-1 exited complete 0 no"],
  ["an unknown output state", "v1 a.b-1 exit partial 1 no"],
  ["a status with a leading zero", "v1 a.b-1 exit complete 07 yes"],
  ["a status with a sign", "v1 a.b-1 exit complete +7 yes"],
  ["an unknown completeness", "v1 a.b-1 exit complete 0 maybe"],
] as const) {
  test(`docker_call_decode refuses a record with ${rule}`, () => {
    const ran = run(
      scene(""),
      `for record in ${shellQuote(wellFormedRecord)} ${shellQuote(record)}; do
  status=0
  docker_call_decode "$record" '' '' || status=$?
  printf 'decode %s\\n' "$status" >>"$LOG"
done`
    );
    expect(ran.lines).toEqual(["decode 0", "decode 1"]);
  });
}

// Each line breaks one format rule of a poll journal line, a record's six fields and then
// BOUND CALL BOUND_NAME, in bytes the journal's reader keeps.
const wellFormedLine = "v1 p.1 exit complete 0 yes 8 docker/ps -";
for (const [rule, line] of [
  ["a version other than v1", "v2 p.1 exit complete 0 yes 8 docker/ps -"],
  ["a doubled space", "v1 p.1 exit complete 0 yes 8  docker/ps -"],
  ["a leading space", " v1 p.1 exit complete 0 yes 8 docker/ps -"],
  ["a trailing space", "v1 p.1 exit complete 0 yes 8 docker/ps - "],
  ["eight fields", "v1 p.1 exit complete 0 yes 8 docker/ps"],
  ["ten fields", "v1 p.1 exit complete 0 yes 8 docker/ps - -"],
  ["an identity outside its alphabet", "v1 p.1_2 exit complete 0 yes 8 docker/ps -"],
  ["a kind outside its alphabet", "v1 p.1 EXIT complete 0 yes 8 docker/ps -"],
  ["an output state outside its alphabet", "v1 p.1 exit lost_stdout 1 no 8 docker/ps -"],
  ["a status of four digits", "v1 p.1 exit complete 1000 yes 8 docker/ps -"],
  ["an unknown completeness", "v1 p.1 exit complete 0 maybe 8 docker/ps -"],
  ["a bound that is no number", "v1 p.1 exit complete 0 yes 8s docker/ps -"],
  ["a bound of 25 bytes", `v1 p.1 exit complete 0 yes ${"9".repeat(25)} docker/ps -`],
  ["a call outside its alphabet", "v1 p.1 exit complete 0 yes 8 docker+ps -"],
  ["a bound name outside its alphabet", "v1 p.1 exit complete 0 yes 8 docker/ps a,b"],
] as const) {
  test(`a poll journal line with ${rule} stops the wait unread`, () => {
    const ran = run(
      scene(""),
      `exec {rig_docker_registration_error_fd}<> <(:)
for line in ${shellQuote(wellFormedLine)} ${shellQuote(line)}; do
  printf 'p.1\\n' >"$STATE/registered"
  printf '%s\\n' "$line" >"$STATE/results"
  until_true_stop= status=0
  docker_call_poll_failure "$STATE/results" "$STATE/registered" p || status=$?
  printf 'poll %s stop=%s\\n' "$status" "$until_true_stop" >>"$LOG"
done`
    );
    expect(ran.lines).toEqual([
      "poll 1 stop=",
      "poll 0 stop=could not read the Docker call result",
    ]);
  });
}

test("a poll journal read or write error cannot hide an incomplete call", () => {
  const outcomes = ["intact", "read error", "write error", "empty"].map((mode) => {
    const ran = run(
      scene(`printf partial\nkill -TERM "$$"`),
      `${untilTrue}
work=$STATE evidence=$STATE rig_backend=docker timeout_hook=
rig_docker_reason_dir=$STATE/journal
mkdir "$rig_docker_reason_dir" || exit 2
note() { :; }
fail() { exit 1; }
call_client() {
  local status=0
  docker_call 8 '' docker ps || status=$?
  printf 'client result %s %s %s %s\\n' "$status" "$docker_call_how" "$docker_call_output" "$rig_docker_complete" >>"$LOG"
  return "$status"
}
sample() {
  local answer status=0 target=/proc/self/mem
  printf 'poll\\n' >>"$LOG"
  if [ "${mode}" = empty ]; then
    answer=$(cat -- "$rig_docker_poll_result_file") || exit 2
    [ -z "$answer" ] && [ ! -s "$rig_docker_poll_result_file" ] || exit 2
    printf 'empty input read\\n' >>"$LOG"
    [ -e "$STATE/retried" ] && return 0
    : >"$STATE/retried"
    return 1
  fi
  if [ "${mode}" = 'write error' ]; then
    chmod a-w "$rig_docker_poll_result_file" "\${rig_docker_poll_result_file%/*}" || exit 2
    if [ -w "$rig_docker_poll_result_file" ] || [ -w "\${rig_docker_poll_result_file%/*}" ]; then
      chmod u+w "$rig_docker_poll_result_file" "\${rig_docker_poll_result_file%/*}"
      exit 2
    fi
  fi
  answer=$(call_client) || status=$?
  printf 'client %s %s\\n' "$status" "$answer" >>"$LOG"
  if [ "${mode}" = 'write error' ]; then
    chmod u+w "$rig_docker_poll_result_file" "\${rig_docker_poll_result_file%/*}" || exit 2
    answer=$(cat -- "$rig_docker_poll_result_file") || exit 2
    [ -z "$answer" ] && [ ! -s "$rig_docker_poll_result_file" ] || exit 2
    printf 'failed write left an empty journal\\n' >>"$LOG"
  fi
  if [ "${mode}" = 'read error' ]; then
    # Sandboxes without /proc/self/mem give the same read failure on an open directory.
    [ -r "$target" ] && : <"$target" 2>/dev/null || target=$STATE
    ln -sfnT "$target" "$rig_docker_poll_result_file" || exit 2
    if { IFS= read -r answer; } <"$rig_docker_poll_result_file" 2>"$STATE/read-error" || [ ! -s "$STATE/read-error" ]; then
      exit 2
    fi
    printf 'input read failed\\n' >>"$LOG"
  fi
  printf 'callback success\\n' >>"$LOG"
  return 0
}
until_true 25 "result fixture" sample`
    );
    return {
      mode,
      code: ran.code,
      events: ran.lines,
    };
  });
  const incomplete = [
    "poll",
    "docker ps",
    "client result 143 signal complete no",
    "client 143 partial",
  ];
  expect(outcomes).toEqual([
    { mode: "intact", code: 1, events: [...incomplete, "callback success"] },
    {
      mode: "read error",
      code: 1,
      events: [...incomplete, "input read failed", "callback success"],
    },
    {
      mode: "write error",
      code: 1,
      events: [
        "poll",
        "docker ps",
        "client result 143 unknown lost:stdout,stderr no",
        "client 143 partial",
        "failed write left an empty journal",
        "callback success",
      ],
    },
    { mode: "empty", code: 0, events: ["poll", "empty input read", "poll", "empty input read"] },
  ]);
});

for (const [mode, change, status, invocations] of [
  ["intact", "", 0, ["docker ps"]],
  ["missing", ': >"$rig_docker_poll_result_file"', 1, ["docker ps"]],
  [
    "missing before a second success",
    `: >"$rig_docker_poll_result_file"
  answer=$(docker_call 8 '' docker inspect) || exit 2
  [ "$answer" = payload ] || exit 2
  printf 'second client delivered payload\\n' >>"$LOG"`,
    1,
    ["docker ps", "docker inspect"],
  ],
  [
    "replacement",
    `printf '%s\\n' "\${record/$id/$id.extra}" >"$rig_docker_poll_result_file"`,
    1,
    ["docker ps"],
  ],
  [
    "extra",
    `printf '%s\\n' "\${record/$id/$id.extra}" >>"$rig_docker_poll_result_file"`,
    1,
    ["docker ps"],
  ],
  ["duplicate", `printf '%s\\n' "$record" >>"$rig_docker_poll_result_file"`, 1, ["docker ps"]],
] as const) {
  test(`a masked callback with ${mode} journal records must match its registered calls`, () => {
    const ran = run(
      scene("printf payload"),
      `${untilTrue}
work=$STATE evidence=$STATE rig_backend=docker timeout_hook=
note() { :; }
fail() { exit 1; }
sample() {
  local answer record version id rest
  printf 'poll\\n' >>"$LOG"
  answer=$(docker_call 8 '' docker ps) || exit 2
  [ "$answer" = payload ] || exit 2
  IFS= read -r record <"$rig_docker_poll_result_file" || exit 2
  read -r version id rest <<<"$record" || exit 2
  printf 'first client %s\\n' "$rest" >>"$LOG"
  ${change}
  printf 'callback success\\n' >>"$LOG"
  return 0
}
until_true 30 "result fixture" sample`
    );
    const seen: readonly string[] = ran.lines.filter((line) => line.startsWith("docker "));
    expect({
      code: ran.code,
      invocations: seen,
      first: ran.lines.filter((line) => line.startsWith("first client ")),
      second: ran.lines.includes("second client delivered payload"),
      polls: ran.lines.filter((line) => line === "poll" || line === "callback success"),
    }).toEqual({
      code: status,
      invocations,
      first: ["first client exit complete 0 yes 8 docker/ps -"],
      second: invocations.length === 2,
      polls: ["poll", "callback success"],
    });
  });
}

test("a call whose registration cannot be written does not launch", () => {
  const ran = run(
    scene("printf payload"),
    `${untilTrue}
work=$STATE evidence=$STATE rig_backend=docker timeout_hook=
note() { :; }
fail() { exit 1; }
sample() {
  local status=0
  if [ -n "\${rig_docker_registration_file:-}" ]; then
    chmod a-w "$rig_docker_registration_file" || exit 2
    [ ! -w "$rig_docker_registration_file" ] || exit 2
  fi
  docker_call 8 '' docker ps || status=$?
  if [ -n "\${rig_docker_registration_file:-}" ]; then
    chmod u+w "$rig_docker_registration_file" || exit 2
  fi
  printf 'result %s %s %s\\n' "$status" "$docker_call_how" "$rig_docker_complete" >>"$LOG"
  return 0
}
until_true 25 "result fixture" sample`
  );
  expect({ code: ran.code, events: ran.lines }).toEqual({
    code: 1,
    events: ["result 125 unknown no"],
  });
});

for (const mode of ["fork-only", "fresh Bash"] as const) {
  test(`a ${mode} callback cannot hide a terminal Docker call`, () => {
    const client = `${dockerCallSource}
status=0
docker_call 12 '' docker ps >"$STATE/bytes" || status=$?
printf 'client %s %s %s %s %s\\n' "$status" "$docker_call_how" "$docker_call_output" "$rig_docker_complete" "$(<"$STATE/bytes")" >>"$LOG"
exit "$status"`;
    const invoke = mode === "fork-only" ? `(${client})` : `bash -c ${shellQuote(client)}`;
    const ran = run(
      scene(`printf partial\nkill -TERM "$$"`),
      `${untilTrue}
work=$STATE evidence=$STATE rig_backend=docker timeout_hook=
note() { :; }
fail() { printf '%s\\n' "$until_true_stop" >>"$LOG"; return 1; }
sample() {
  local status=0
  printf 'poll\\n' >>"$LOG"
  [ ! -e "$STATE/first" ] || return 0
  : >"$STATE/first"
  ${invoke} || status=$?
  printf 'callback masked %s\\n' "$status" >>"$LOG"
  return 1
}
until_true 28 "result fixture" sample`
    );
    const refusal = ran.lines.at(-1) ?? "";
    expect({ code: ran.code, events: ran.lines.slice(0, -1) }).toEqual({
      code: 1,
      events: ["poll", "docker ps", "client 143 signal complete no partial", "callback masked 143"],
    });
    expect(namesCallAndBound(refusal, "docker ps", "12")).toBe(true);
    expect(refusal).toMatch(/\bsignal\b/);
    expect(refusal).toMatch(/\b143\b/);
  });
}

test("a standalone child Bash can still call Docker without poll context", () => {
  const client = `${dockerCallSource}
status=0
docker_call 12 '' docker ps >"$STATE/bytes" || status=$?
printf 'standalone %s %s %s %s %s\\n' "$status" "$docker_call_how" "$docker_call_output" "$rig_docker_complete" "$(<"$STATE/bytes")" >>"$LOG"
exit "$status"`;
  const ran = run(scene("printf payload"), `bash -c ${shellQuote(client)}`);
  expect({ code: ran.code, events: ran.lines }).toEqual({
    code: 0,
    events: ["docker ps", "standalone 0 exit complete yes payload"],
  });
});

test("a child Bash with only part of a poll context cannot launch", () => {
  const client = `${dockerCallSource}
status=0
docker_call 12 '' docker ps || status=$?
printf 'incomplete %s %s %s\\n' "$status" "$docker_call_how" "$rig_docker_complete" >>"$LOG"
exit "$status"`;
  const ran = run(
    scene("printf payload"),
    `export rig_docker_poll_result_file=$STATE/results
bash -c ${shellQuote(client)}`
  );
  expect({ code: ran.code, events: ran.lines }).toEqual({
    code: 125,
    events: ["incomplete 125 unknown no"],
  });
});

for (const mode of ["fork-only", "fresh Bash"] as const) {
  test(`a ${mode} call cannot launch after its poll has closed`, () => {
    const client = `${dockerCallSource}
status=0
while [ ! -e "$STATE/release" ]; do sleep 0.02; done
docker_call 8 '' docker ps || status=$?
printf 'late result %s %s %s\\n' "$status" "$docker_call_how" "$rig_docker_complete" >>"$LOG"`;
    const invoke = mode === "fork-only" ? `(${client})` : `bash -c ${shellQuote(client)}`;
    const ran = run(
      scene("printf payload"),
      `${untilTrue}
work=$STATE evidence=$STATE rig_backend=docker timeout_hook=
note() { :; }
fail() { return 1; }
sample() {
  ${invoke} &
  late_pid=$!
}
status=0
until_true 25 "result fixture" sample || status=$?
printf 'wait result %s\\n' "$status" >>"$LOG"
: >"$STATE/release"
wait "$late_pid"`
    );
    expect({ code: ran.code, events: ran.lines }).toEqual({
      code: 0,
      events: ["wait result 0", "late result 125 unknown no"],
    });
  });
}

test("concurrent waits with child shells keep their registrations and results separate", () => {
  const child = `bash -c ${shellQuote(`${dockerCallSource}\ndocker_call 12 '' docker "$@"`)} bash`;
  const ran = run(
    scene(`case "$1" in
  build)
    : >"$STATE/build-started"
    while [ ! -e "$STATE/version-started" ]; do sleep 0.02; done
    printf partial
    kill -TERM "$$" ;;
  version)
    : >"$STATE/version-started"
    while [ ! -e "$STATE/build-started" ]; do sleep 0.02; done
    printf ready ;;
esac`),
    `${untilTrue}
work=$STATE evidence=$STATE rig_backend=docker timeout_hook=
note() { :; }
fail() { return 1; }
sample() {
  local call=$1 status=0 version id how output recorded complete rest
  printf '%s poll\\n' "$call" >>"$LOG"
  [ ! -e "$STATE/$call-polled" ] || return 0
  : >"$STATE/$call-polled"
  ${child} "$call" >"$STATE/$call-bytes" || status=$?
  printf '%s client %s %s\\n' "$call" "$status" "$(<"$STATE/$call-bytes")" >>"$LOG"
  if read -r version id how output recorded complete rest <"$rig_docker_poll_result_file"; then
    printf '%s record %s %s %s %s\\n' "$call" "$how" "$output" "$recorded" "$complete" >>"$LOG"
    printf '%s\\n' "$id" >"$STATE/$call-id"
  else
    printf '%s record missing\\n' "$call" >>"$LOG"
  fi
  return "$status"
}
run_wait() {
  local status=0
  until_true 28 "$1 fixture" sample "$1" || status=$?
  printf '%s wait %s\\n' "$1" "$status" >>"$LOG"
}
run_wait build & build_wait=$!
run_wait version & version_wait=$!
wait "$build_wait" "$version_wait"
if [ -s "$STATE/build-id" ] && [ -s "$STATE/version-id" ] &&
  [ "$(<"$STATE/build-id")" != "$(<"$STATE/version-id")" ]; then
  printf 'distinct records\\n' >>"$LOG"
fi`
  );
  expect({ code: ran.code, events: ran.lines.sort() }).toEqual({
    code: 0,
    events: [
      "build client 143 partial",
      "build poll",
      "build record signal complete 143 no",
      "build wait 1",
      "distinct records",
      "docker build",
      "docker version",
      "version client 0 ready",
      "version poll",
      "version record exit complete 0 yes",
      "version wait 0",
    ],
  });
});

for (const [name, holdOwn, startOther, otherClient, otherCalls] of [
  [
    "another wait does not stop on a concurrent Docker deadline",
    "other-finished",
    ":",
    `if [ ! -e "$STATE/other-started" ]; then
  touch "$STATE/other-started"
  while [ ! -e "$STATE/own-recorded" ]; do sleep 0.02; done
  exit 0
fi`,
    2,
  ],
  [
    "a second wait does not erase the first wait's own Docker deadline",
    "other-started",
    'while [ ! -e "$STATE/own-recorded" ]; do sleep 0.02; done',
    'touch "$STATE/other-started"',
    1,
  ],
] as const) {
  test(name, () => {
    const dir = scene(`case $2 in
  own)
    if [ ! -e "$STATE/own-started" ]; then
      touch "$STATE/own-started"
      ${otherCalls === 2 ? 'while [ ! -e "$STATE/other-started" ]; do sleep 0.02; done' : ":"}
      echo own-produced >>"$LOG"
      printf 1
      exec sleep 600
    fi ;;
  other) ${otherClient} ;;
esac
printf 1`);
    const ran = run(
      dir,
      `${untilTrue}
${rigFunctions("rig_docker")}
work=${shellQuote(path.join(dir, "work"))}
evidence=$work/evidence rig_backend=docker rig_docker_wait=15 timeout_hook=
note() { :; }
fail() { printf 'stop %s\\n' "$*" >>"$LOG"; exit 1; }
poll_own() {
  local value status=0
  value=$(rig_docker --within 3 exec own) || status=$?
  printf 'own poll %s\\n' "$status" >>"$LOG"
  if [ "$status" = 137 ]; then
    touch "$STATE/own-recorded"
    while [ ! -e "$STATE/${holdOwn}" ]; do sleep 0.02; done
  fi
  [ "$status" = 0 ] && [ "$value" = 1 ]
}
poll_other() { local value; value=$(rig_docker exec other) && [ "$value" = 1 ]; }
(
  (until_true 20 "own wait" poll_own)
  echo "own result $?" >>"$LOG"
) &
own_pid=$!
(
  ${startOther}
  (until_true 20 "other wait" poll_other)
  echo "other result $?" >>"$LOG"
  touch "$STATE/other-finished"
) &
other_pid=$!
wait "$own_pid" "$other_pid"
shopt -s nullglob
reason_files=("$work"/rig-docker-*)
echo "reason files \${#reason_files[@]}" >>"$LOG"`,
      {},
      20_000
    );
    const stopped = ran.lines.filter((line) => line.startsWith("stop "));
    expect(ran.lines).toContain("own-produced");
    expect(ran.lines).toContain("other result 0");
    expect(ran.lines.filter((line) => line === "docker exec other")).toHaveLength(otherCalls);
    expect(ran.lines.filter((line) => line.startsWith("own poll "))).toEqual(["own poll 137"]);
    expect(ran.lines).toContain("own result 1");
    expect(stopped).toHaveLength(1);
    expect(namesCallAndBound(stopped[0], "docker exec", "3")).toBe(true);
    expect(ran.lines.at(-1)).toBe("reason files 0");
  });
}

test("a successful client cannot hide output lost at the destination", () => {
  const dir = scene("");
  const runner = shellQuote(path.join(import.meta.dir, "docker-call.py"));
  const ran = run(
    dir,
    `status=0
docker_call 8 '' /usr/bin/printf payload >/dev/full || status=$?
printf 'full %s %s %s %s\\n' "$status" "$docker_call_how" "$docker_call_output" "$rig_docker_complete" >>"$LOG"
stream() {
  local status=0
  docker_call 8 '' /usr/bin/yes payload || status=$?
  printf 'closed %s %s %s %s\\n' "$status" "$docker_call_how" "$docker_call_output" "$rig_docker_complete" >>"$LOG"
}
stream | :
whole=$(python3 -B ${runner} 5 - '' /usr/bin/printf payload)
printf 'whole %s %s\\n' "$?" "$whole" >>"$LOG"`
  );
  expect(ran.lines).toEqual([
    "full 125 exit lost:stdout no",
    "closed 141 signal lost:stdout no",
    "whole 0 payload",
  ]);
  expect(ran.stderr).toContain("stdout");
  expect(ran.stderr).toContain("output");
  expect(ran.stderr).not.toContain("Traceback");
});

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

// A call its bound kills may die before the fake client logs it on a loaded host, so these rows
// read rig_docker's own status and notice, not the fake's log line of the killed call.
test("rig_docker ends a call the daemon does not answer at its bound, and says so", () => {
  const dir = scene("exec sleep 600");
  const ran = run(
    dir,
    `rig_backend=docker rig_docker_wait=0.5\n${rigFunctions("rig_docker")}\nrig_docker ps\necho "status $?" >>"$LOG"`
  );
  expect({
    status: ran.lines.filter((line) => line.startsWith("status")),
    withinBound: ran.seconds < ENDED_AT_BOUND_S,
    saysSo: namesCallAndBound(ran.stderr, "docker ps", "0.5"),
  }).toEqual({ status: ["status 137"], withinBound: true, saysSo: true });
});

test("rig_docker --within bounds the call by its own seconds", () => {
  const dir = scene("exec sleep 600");
  const ran = run(
    dir,
    `rig_backend=docker rig_docker_wait=600\n${rigFunctions("rig_docker")}\nrig_docker --within 0.5 logs x\necho "status $?" >>"$LOG"`
  );
  expect({
    status: ran.lines.filter((line) => line.startsWith("status")),
    withinBound: ran.seconds < ENDED_AT_BOUND_S,
    saysSo: namesCallAndBound(ran.stderr, "docker logs", "0.5"),
  }).toEqual({ status: ["status 137"], withinBound: true, saysSo: true });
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
      const env = { PATH: dockerTestPath(client), DOCKER_HOST: `unix://${socket}`, HOME: dir };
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

test("the backend probe ends when a Docker wrapper leaves a child holding stdout", () => {
  const name = "wrapper probe";
  const { bound, finishMs } = probeWindow(name);
  const sleeperSeconds = Math.max(20, Math.ceil(finishMs / 1000) + 3);
  const dir = scene(`sleep ${sleeperSeconds}\nexit 23`);
  const ran = run(
    dir,
    `${rigFunctions("docker_daemon")}
${rigFunctions("choose_rig_backend")}
export -f docker_daemon choose_rig_backend
timeout --foreground ${finishMs / 1000} bash -c '
source "$1"
rig_docker_wait=${bound}
choose_rig_backend
printf "backend=%s\\n" "$rig_backend" >>"$LOG"
' bash ${shellQuote(dockerCallFile)}`,
    {},
    finishMs + 1_000
  );
  expect({ code: ran.code, calls: calls(ran.lines) }).toEqual({
    code: 0,
    calls: ["docker version", "backend=host"],
  });
  expectPrompt(name, ran.seconds * 1000, finishMs);
});

test.skipIf(skipWithout("docker"))(
  "rig_docker closes the real Compose plugin's output when the daemon never replies",
  async () => {
    const client = path.dirname(hostTool("docker") as string);
    const { baseline, bound, finishMs } = probeWindow("silent Compose", client);
    const dir = scene("");
    const socket = path.join(dir, "silent.sock");
    const log = path.join(dir, "calls.log");
    writeFileSync(path.join(dir, "compose.yaml"), "services:\n  fixture:\n    image: busybox\n");
    let request = "";
    const listener = Bun.listen({
      unix: socket,
      socket: {
        data(_socket, data) {
          request += data.toString();
        },
      },
    });
    try {
      const process = Bun.spawn(
        [
          "timeout",
          "--foreground",
          String(finishMs / 1000),
          "/bin/bash",
          "-c",
          `${dockerCallSource}
${rigFunctions("rig_docker")}
rig_backend=docker rig_docker_wait=${bound}
# The shell cannot leave the substitution before every writer closes the pipe.
notice=$(
  rig_docker compose -f compose.yaml ps 2>&1
  printf '%s %s\\n' "$?" "\${EPOCHREALTIME/./}" >>"$LOG"
)
printf '%s\\n' "\${EPOCHREALTIME/./}" >>"$LOG"
printf '%s\\n' "$notice"
`,
        ],
        {
          cwd: dir,
          env: {
            PATH: dockerTestPath(client),
            DOCKER_HOST: `unix://${socket}`,
            HOME: dir,
            LOG: log,
          },
          stdout: "pipe",
        }
      );
      const [code, output] = await Promise.all([
        process.exited,
        new Response(process.stdout).text(),
      ]);
      expect(request).toContain("HEAD /_ping");
      const [status, returned, drained] = readFileSync(log, "utf8").trim().split(/\s+/);
      expect(status).toBe("137");
      expect(code).toBe(0);
      expect(namesCallAndBound(output, "docker compose", String(bound))).toBe(true);
      expectPrompt(
        "Compose output drain",
        (Number(drained) - Number(returned)) / 1000,
        2 * baseline + 250
      );
    } finally {
      listener.stop(true);
    }
  }
);

test("closed stderr does not skip a Docker call or turn failure into success", () => {
  const dir = scene("printf 'diagnostic\\n' >&2; exit 7");
  const ran = run(
    dir,
    `${rigFunctions("rig_docker")}
rig_backend=docker rig_docker_wait=5
rig_docker ps 2>&-`
  );
  expect({ code: ran.code, calls: calls(ran.lines), stderr: ran.stderr }).toEqual({
    code: 7,
    calls: ["docker ps"],
    stderr: "",
  });
});

// A stream the caller closed is one it asked to discard: a call that writes to it and exits 0 has
// delivered all it was asked to deliver.
test("a stream the caller closed is discarded, and a successful call stays complete", () => {
  const dir = scene("printf 'payload\\n'; printf 'warning\\n' >&2");
  const ran = run(
    dir,
    `${rigFunctions("rig_docker")}
rig_backend=docker rig_docker_wait=5
for closed in stdout stderr; do
  status=0
  case $closed in
    stdout) rig_docker ps 1>&- 2>/dev/null || status=$? ;;
    stderr) rig_docker ps 2>&- >/dev/null || status=$? ;;
  esac
  printf '%s closed: %s %s %s\\n' "$closed" "$status" "$docker_call_output" "$rig_docker_complete" >>"$LOG"
done`
  );
  expect({ code: ran.code, lines: ran.lines }).toEqual({
    code: 0,
    lines: [
      "docker ps",
      "stdout closed: 0 complete yes",
      "docker ps",
      "stderr closed: 0 complete yes",
    ],
  });
});

for (const mode of ["only logs", "calls Docker"] as const) {
  test(`a returning TERM trap that ${mode} preserves the interrupted result`, () => {
    const dir = scene(`case "$1" in
  build)
    printf partial
    kill -TERM "$SIGNAL_TARGET"
    exec sleep 600 ;;
  version) printf ready ;;
esac`);
    const nested =
      mode === "calls Docker"
        ? `docker_call 12 '' docker version >"$STATE/version-bytes" || nested=$?
  printf 'nested %s %s %s %s %s\\n' "$nested" "$docker_call_how" "$docker_call_output" "$rig_docker_complete" "$(<"$STATE/version-bytes")" >>"$LOG"`
        : "";
    const ran = run(
      dir,
      `${untilTrue}
work=$STATE evidence=$STATE rig_backend=docker timeout_hook=
note() { :; }
fail() { return 1; }
on_term() {
  local nested=0
  interrupt_id=$docker_call_id
  printf 'caller trap\\n' >>"$LOG"
  ${nested}
  return 0
}
sample() {
  local status=0 interrupt_id=
  trap on_term TERM
  SIGNAL_TARGET=$BASHPID docker_call 12 '' docker build >"$STATE/build-bytes" || status=$?
  trap - TERM
  printf 'build %s %s %s %s %s %s\\n' "$status" "$docker_call_how" "$docker_call_output" "$docker_call_status" "$rig_docker_complete" "$(<"$STATE/build-bytes")" >>"$LOG"
  printf 'reason %s\\n' "$rig_docker_reason" >>"$LOG"
  if [ "$docker_call_id" = "$interrupt_id" ]; then printf 'original runner identity\\n' >>"$LOG"; fi
  while read -r _ identity how output status complete _ call _; do
    printf 'journal %s %s %s %s %s\\n' "$call" "$how" "$output" "$status" "$complete" >>"$LOG"
    printf '%s\\n' "$identity" >"$STATE/\${call##*/}-id"
  done <"$rig_docker_poll_result_file"
}
until_true 25 "interrupted build" sample`
    );
    expect(ran.lines).toEqual([
      "docker build",
      "caller trap",
      ...(mode === "calls Docker" ? ["docker version", "nested 0 exit complete yes ready"] : []),
      "build 143 interrupt complete 143 no partial",
      "reason interrupt, output complete",
      "original runner identity",
      "journal docker/build interrupt complete 143 no",
      ...(mode === "calls Docker" ? ["journal docker/version exit complete 0 yes"] : []),
    ]);
    if (mode === "calls Docker") {
      expect(readFileSync(path.join(dir, "state/build-id"), "utf8")).not.toBe(
        readFileSync(path.join(dir, "state/version-id"), "utf8")
      );
    }
    expect(ran.code).toBe(1);
  });
}

test("a signal just before control cleanup does not leave its directory", () => {
  const dir = scene("exit 0");
  const ran = run(
    dir,
    `TMPDIR=$STATE
trap 'printf "caller trap\\n" >>"$LOG"; exit 143' TERM
rm() {
  printf 'control removal began\\n' >>"$LOG"
  kill -s TERM "$BASHPID"
  command rm "$@"
}
docker_call 5 '' docker ps`
  );
  expect(ran.lines).toEqual(["docker ps", "control removal began", "caller trap"]);
  expect(ran.stderr).toBe("");
  expect({
    code: ran.code,
    control: readdirSync(path.join(dir, "state")).filter((name) => name.startsWith("legion-call.")),
  }).toEqual({ code: 143, control: [] });
});

test("a signal after control cleanup reaches the restored caller trap", () => {
  const ran = run(
    scene("exit 0"),
    `trap 'printf "caller trap\\n" >>"$LOG"' TERM
rm() {
  command rm "$@" || return
  printf 'control removed\\n' >>"$LOG"
  kill -s TERM "$BASHPID"
}
docker_call 5 '' docker ps`
  );
  expect(ran.lines).toEqual(["docker ps", "control removed", "caller trap"]);
  expect(ran.stderr).toBe("");
  expect(ran.code).toBe(0);
});

test("a detached child keeps only private output when the probe reaches its deadline", () => {
  const name = "detached-writer probe";
  const { bound, finishMs } = probeWindow(name);
  const sleeperSeconds = Math.max(30, Math.ceil(finishMs / 1000) + 3);
  const dir = scene(`setsid /usr/bin/sleep ${sleeperSeconds} &
printf 'escaped %s\\n' "$!" >>"$LOG"
exit 23`);
  const ran = run(
    dir,
    `${rigFunctions("docker_daemon")}
${rigFunctions("choose_rig_backend")}
export -f docker_daemon choose_rig_backend
timeout --foreground ${finishMs / 1000} bash -c '
source "$1"
rig_docker_wait=${bound}
choose_rig_backend
printf "backend=%s\\n" "$rig_backend" >>"$LOG"
' bash ${shellQuote(dockerCallFile)}`,
    {},
    finishMs + 1_000
  );
  const escaped = ran.lines.find((line) => line.startsWith("escaped "));
  expect(escaped).toBeDefined();
  const pid = Number(escaped?.split(" ")[1]);
  try {
    expect(process.kill(pid, 0)).toBe(true);
    expect(ran.code).toBe(0);
    expect(ran.lines).toContain("backend=host");
    expectPrompt(name, ran.seconds * 1000, finishMs);
  } finally {
    process.kill(pid, "SIGKILL");
  }
});

for (const [signalName, status] of [
  ["INT", 130],
  ["HUP", 129],
  ["TERM", 143],
] as const) {
  for (const target of ["shell", "group"] as const) {
    const name = `${signalName} to the ${target} stops the client before the rig cleans up`;
    test(name, async () => {
      const baseline = roundTripMs(name);
      const windowMs = 4 * baseline + PROMPT_MARGIN_MS;
      const callBound = Math.max(20, Math.ceil((2 * windowMs) / 1000) + 2);
      const dir = scene(`
trap 'printf "client-received ${signalName}\\n" >>"$LOG"; while :; do /usr/bin/sleep 1; done' ${signalName}
printf '%s\\n' "$$" >"$STATE/starting"
mv "$STATE/starting" "$STATE/client"
/usr/bin/sleep ${callBound} & wait`);
      const log = path.join(dir, "calls.log");
      const state = path.join(dir, "state");
      const clientFile = path.join(state, "client");
      const child = Bun.spawn(
        [
          "/bin/bash",
          "-c",
          `${dockerCallSource}
${rigFunctions("rig_docker")}
trap 'printf "caller-trap %s\\n" "$BASHPID" >>"$LOG"; exit ${status}' ${signalName}
trap 'if kill -0 "$(cat "$STATE/client")" 2>/dev/null; then
  printf "cleanup-before-reap\\n" >>"$LOG"
else
  printf "cleanup-after-reap\\n" >>"$LOG"
fi' EXIT
rig_backend=docker rig_docker_wait=${callBound}
rig_docker build`,
        ],
        {
          cwd: dir,
          detached: true,
          env: { PATH: dockerTestPath(path.join(dir, "bin")), LOG: log, STATE: state },
          stdout: "pipe",
          stderr: "pipe",
        }
      );
      try {
        const watcher = watch(state, { signal: AbortSignal.timeout(windowMs) })[
          Symbol.asyncIterator
        ]();
        while (!existsSync(clientFile)) await watcher.next();
        await watcher.return?.();
        const before = performance.now();
        process.kill(target === "shell" ? child.pid : -child.pid, `SIG${signalName}`);
        // A real signal and pipe EOF are kernel events; a fake clock cannot test the deadline.
        const [code, stdout, stderr] = await Promise.race([
          Promise.all([
            child.exited,
            new Response(child.stdout).text(),
            new Response(child.stderr).text(),
          ]),
          once(AbortSignal.timeout(windowMs), "abort").then(() => {
            throw new Error(`signal exit exceeded ${windowMs} ms (baseline ${baseline} ms)`);
          }),
        ]);
        const elapsedMs = performance.now() - before;
        expect({ code, stdout }).toEqual({ code: status, stdout: "" });
        // The runner can report incomplete cleanup rather than exceed the interrupt bound. It also
        // passes on the client's own stderr: the stand-in traps the signal, so where the forwarded
        // signal ends its foreground mv, its Bash prints that job's status, such as "Terminated".
        // The runner's warning is the one line left.
        const jobStatus = { INT: "Interrupt", HUP: "Hangup", TERM: "Terminated" }[signalName];
        const warnings = stderr.split("\n").filter((line) => line !== "" && line !== jobStatus);
        if (warnings.length > 0) {
          const clientPid = readFileSync(clientFile, "utf8").trim();
          expect(warnings).toHaveLength(1);
          const [warning] = warnings;
          expect(warning).toMatch(/\bcleanup\b/i);
          expect(warning?.split(/\D+/)).toContain(clientPid);
        }
        expect(readFileSync(log, "utf8").trim().split("\n")).toEqual([
          "docker build",
          `client-received ${signalName}`,
          `caller-trap ${child.pid}`,
          "cleanup-after-reap",
        ]);
        expectPrompt(name, elapsedMs, windowMs);
      } finally {
        if (child.exitCode === null) {
          child.kill("SIGKILL");
          if (existsSync(clientFile)) {
            const pgid = Number(readFileSync(clientFile, "utf8"));
            if (existsSync(`/proc/${pgid}`)) process.kill(-pgid, "SIGKILL");
          }
        }
      }
    });
  }
}
