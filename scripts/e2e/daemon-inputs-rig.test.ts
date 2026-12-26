import { expect, test } from "bun:test";
import {
  chmodSync,
  existsSync,
  mkdirSync,
  readFileSync,
  statSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { join } from "node:path";
import { hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { scriptFunctions } from "./lib/script-functions";

const jq = hostTool("jq");
const scratch = temporaryDirectories("daemon-inputs-rig");
const repository = join(import.meta.dir, "..", "..");
const functions = scriptFunctions(
  join(import.meta.dir, "single-node-acceptance.sh"),
  join(import.meta.dir, "lib", "rig-services.sh")
);
const daemonGo = join(repository, "packages", "daemon", "internal", "daemon", "daemon.go");
const call = "\tplantDaemonInputsReads(ctx, cfg.DispatchURL)";

function workWithTools(): string {
  const work = scratch();
  if (jq === null) throw new Error("the rig's functions need jq");
  mkdirSync(join(work, "bin"));
  symlinkSync(jq, join(work, "bin", "jq"));
  writeFileSync(
    join(work, "bin", "go"),
    `#!/usr/bin/env bash
printf '%s %s\\n' "$PWD" "$*" >>"${work}/go.calls"
while [ "$#" -gt 0 ]; do
  if [ "$1" = -o ]; then : >"$2"; fi
  shift
done
`
  );
  chmodSync(join(work, "bin", "go"), 0o755);
  return work;
}

function bash(work: string, script: string, ...args: string[]) {
  const run = Bun.spawnSync(["bash", "-c", script, "daemon-inputs-rig", work, ...args], {
    env: { PATH: `${join(work, "bin")}:${process.env.PATH}`, HOME: work },
  });
  return { exitCode: run.exitCode, stdout: run.stdout.toString(), stderr: run.stderr.toString() };
}

const buildControl = `set -euo pipefail
work=$1 evidence=$1/evidence source_root=$2 run_word=abcd1234 repo=o/r
planted_document=/api/v1/artifacts/daemon-inputs-control-$run_word/versions/1
planted_github=/repos/$repo/pulls/1
kit_binaries=(legion legiond envoy-dispatch)
fail() { printf 'FAIL: %s\\n' "$*" >&2; exit 1; }
note() { :; }
${functions("daemon_inputs_control_source")}
${functions("build_control_kit")}
mkdir -p "$evidence"
build_control_kit`;

test("the control plants its two reads at the start of the daemon's run, in an overlay of --source's own files", () => {
  const work = workWithTools();
  const run = bash(work, buildControl, repository);
  expect(run.stderr).toBe("");
  expect(run.exitCode).toBe(0);
  const dir = join(work, "daemon-inputs-control");
  const original = readFileSync(daemonGo, "utf8").split("\n");
  const planted = readFileSync(join(dir, "daemon.go"), "utf8").split("\n");
  const start = original.findIndex((line) =>
    line.startsWith("func run(ctx context.Context, cfg config.Config")
  );
  expect(start).toBeGreaterThan(0);
  expect(planted[start + 1]).toBe(call);
  expect(planted.filter((line) => line !== call)).toEqual(original);
  const source = readFileSync(join(dir, "daemon_inputs_control.go"), "utf8");
  expect(source).toStartWith("  package daemon\n");
  expect(source).toContain(
    'go read(http.DefaultClient, strings.TrimRight(dispatchURL, "/")+"/api/v1/artifacts/daemon-inputs-control-abcd1234/versions/1")'
  );
  expect(source).toContain(
    'read(githubrest.HTTPClient(), "https://api.github.com"+"/repos/o/r/pulls/1")'
  );
  const daemonDir = join(repository, "packages", "daemon", "internal", "daemon");
  expect(JSON.parse(readFileSync(join(dir, "overlay.json"), "utf8"))).toEqual({
    Replace: {
      [join(daemonDir, "daemon.go")]: join(dir, "daemon.go"),
      [join(daemonDir, "daemon_inputs_control.go")]: join(dir, "daemon_inputs_control.go"),
    },
  });
  const packageDir = join(repository, "packages", "daemon");
  expect(readFileSync(join(work, "go.calls"), "utf8")).toBe(
    `${packageDir} build -overlay ${dir}/overlay.json -o ${dir}/kit/legion ./cmd/legion\n` +
      `${packageDir} build -overlay ${dir}/overlay.json -o ${dir}/kit/legiond ./cmd/legiond\n`
  );
  expect(readFileSync(join(work, "evidence", "build-info.txt"), "utf8")).toMatch(
    /^control legion: sha256 [0-9a-f]{64}, .*\ncontrol legiond: sha256 [0-9a-f]{64}, .*\n$/
  );
});

test("the control refuses a --source whose daemon has no run to plant its reads at", () => {
  const work = workWithTools();
  const source = join(work, "source");
  mkdirSync(join(source, "packages", "daemon", "internal", "daemon"), { recursive: true });
  writeFileSync(
    join(source, "packages", "daemon", "internal", "daemon", "daemon.go"),
    "package daemon\n\nfunc start(cfg config.Config) error {\n\treturn nil\n}\n"
  );
  const run = bash(work, buildControl, source);
  expect(run.exitCode).toBe(1);
  expect(run.stderr).toContain("holds no func run(ctx context.Context, cfg config.Config, …)");
  expect(existsSync(join(work, "go.calls"))).toBe(false);
});

test("through the recorder, the daemon's Dispatch URL and proxy are the recorder's, its panes go direct, and the recorder knows its pid", () => {
  const work = workWithTools();
  writeFileSync(join(work, "github-apps.yaml"), "github_apps: {}\n");
  const run = bash(
    work,
    `set -euo pipefail
work=$1 state=$1/state evidence=$1/evidence kit=$1/kit omp_home=$1/home profile=p realbin=$1/realbin rig_path=/usr/bin
model_base_url= port_daemon=4000 port_dispatch=4100 dispatch_base=http://127.0.0.1:4100
recorder_url= recorder_env=() egress_recorder_pid= recorder_client_pid_file=$1/client.pid
app_key_unsets=() session_unsets=() dispatch_broker_daemon_env=()
declare -A rig_keeper_socket=([daemon_keeper]=$1/keeper)
note() { :; }
stop_pid() { printf '%s\\n' "$1" >>"$work/stopped"; }
start_process() { printf '%s\\n' "$@" >"$work/recorder.args"; printf -v "$1_pid" '%s' 7000; }
await_port_file() { printf -v "$3" '%s' 4555; }
start_kept() { printf '%s\\n' "$@" >"$work/$1.args"; printf -v "$1_pid" '%s' 4242; }
await_start() { printf '%s\\n' "$@" >"$work/$1.await"; }
legion_path() { printf '%s\\n' "$1/bin:$2"; }
scratch_legion_config() { printf 'dispatch_url: http://127.0.0.1:%s\\n' "$port_dispatch"; }
${functions("scratch_pane_env")}
${functions("write_legion_config")}
${functions("start_daemon")}
${functions("launch_daemon")}
${functions("await_daemon_health")}
${functions("start_recorder")}
${functions("stop_recorder")}
start_recorder run
start_daemon control_daemon "$work/control-kit"
cp "$work/legion.yaml" "$work/through.yaml"
stop_recorder
rm -f "$recorder_client_pid_file"
start_daemon`
  );
  expect(run.stderr).toBe("");
  expect(run.exitCode).toBe(0);
  expect(readFileSync(join(work, "recorder.args"), "utf8").split("\n")).toEqual([
    "egress_recorder",
    `${work}/egress-recorder`,
    "--dispatch",
    "http://127.0.0.1:4100",
    "--record",
    `${work}/evidence/daemon-inputs/run.jsonl`,
    "--port-file",
    `${work}/egress_recorder.port`,
    "--client-pid-file",
    `${work}/client.pid`,
    "--ca-dir",
    `${work}/egress-ca-run`,
    "",
  ]);
  const through = Bun.YAML.parse(readFileSync(join(work, "through.yaml"), "utf8")) as {
    dispatch_url: string;
    runtime: { tmux: { pane_env: Record<string, string> } };
  };
  expect(through.dispatch_url).toBe("http://127.0.0.1:4555");
  expect(through.runtime.tmux.pane_env).toMatchObject({ HTTPS_PROXY: "", HTTP_PROXY: "" });
  const control = readFileSync(join(work, "control_daemon.args"), "utf8").split("\n");
  const routed = [
    "-u",
    "https_proxy",
    "-u",
    "http_proxy",
    "-u",
    "all_proxy",
    "-u",
    "ALL_PROXY",
    "-u",
    "no_proxy",
    "-u",
    "NO_PROXY",
    "HTTPS_PROXY=http://127.0.0.1:4555",
    "HTTP_PROXY=http://127.0.0.1:4555",
    `SSL_CERT_FILE=${work}/egress-ca-run/trust.pem`,
    `HOME=${work}/home`,
  ];
  const at = control.indexOf("ANTHROPIC_API_KEY");
  expect(control.slice(at + 1, at + 1 + routed.length)).toEqual(routed);
  expect(control.slice(-5)).toEqual([
    `${work}/control-kit/legion`,
    "start",
    "--config",
    `${work}/legion.yaml`,
    "",
  ]);
  expect(readFileSync(join(work, "control_daemon.await"), "utf8").split("\n").slice(0, 2)).toEqual([
    "control_daemon",
    "4242",
  ]);
  expect(readFileSync(join(work, "stopped"), "utf8")).toBe("7000\n");
  const direct = Bun.YAML.parse(readFileSync(join(work, "legion.yaml"), "utf8")) as {
    dispatch_url: string;
    runtime: { tmux: { pane_env: Record<string, string> } };
  };
  expect(direct.dispatch_url).toBe("http://127.0.0.1:4100");
  expect(direct.runtime.tmux.pane_env).not.toHaveProperty("HTTPS_PROXY");
  const daemon = readFileSync(join(work, "daemon.args"), "utf8");
  expect(daemon).not.toContain("HTTPS_PROXY");
  expect(daemon).toContain(`${work}/kit/legion\nstart\n`);
  expect(existsSync(join(work, "client.pid"))).toBe(false);
});

test("the control daemon runs on a state directory and a database of its own, and the run's daemon on the run's", () => {
  const work = workWithTools();
  writeFileSync(join(work, "github-apps.yaml"), "github_apps: {}\n");
  const run = bash(
    work,
    `set -euo pipefail
work=$1 state=$1/state evidence=$1/evidence kit=$1/kit omp_home=$1/home profile=p realbin=$1/realbin rig_path=/usr/bin
model_base_url= port_daemon=4000 port_dispatch=4100 project=SNX pin=omp@1 rig_postgres_id=pg-1 check=setup
pg_url=postgres://legion:pw@127.0.0.1:5432 listener_host=127.0.0.2 port_listener=4200 nats_host=127.0.0.2 port_nats=4222
recorder_url= recorder_client_pid_file=$1/client.pid planted_document=/api/v1/artifacts/a/versions/1 planted_github=/repos/o/r/pulls/1
app_key_unsets=() session_unsets=() dispatch_broker_daemon_env=() recorder_env=()
declare -A rig_keeper_socket=([daemon_keeper]=$1/keeper)
note() { :; }
begin() { check=$1; }
pass() { :; }
fail() { printf 'FAIL: %s\\n' "$*" >&2; exit 1; }
docker() { printf '%s\\n' "$*" >>"$work/docker.calls"; }
start_recorder() { :; }
stop_recorder() { :; }
until_true() { :; }
stop_agents() { :; }
count_inputs() { :; }
start_kept() { printf '%s\\n' "$@" >"$work/$1.args"; printf -v "$1_pid" '%s' 4242; }
await_start() { :; }
legion_path() { printf '%s\\n' "$1/bin:$2"; }
${functions("scratch_legion_config")}
${functions("scratch_pane_env")}
${functions("write_legion_config")}
${functions("start_daemon")}
${functions("launch_daemon")}
${functions("await_daemon_health")}
${functions("run_daemon_inputs_controls")}
run_daemon_inputs_controls
cp "$work/legion.yaml" "$work/control.yaml"
start_daemon`
  );
  expect(run.stderr).toBe("");
  expect(run.exitCode).toBe(0);
  type Config = {
    postgres_dsn: string;
    state_dir: string;
    runtime: { tmux: { pane_env: Record<string, string> } };
  };
  const controlState = join(work, "daemon-inputs-control", "state");
  expect(readFileSync(join(work, "docker.calls"), "utf8")).toBe(
    "exec pg-1 createdb -U legion legion_control\n"
  );
  expect(statSync(controlState).mode & 0o777).toBe(0o700);
  const control = Bun.YAML.parse(readFileSync(join(work, "control.yaml"), "utf8")) as Config;
  expect(control.postgres_dsn).toBe(
    "postgres://legion:pw@127.0.0.1:5432/legion_control?sslmode=disable"
  );
  expect(control.state_dir).toBe(controlState);
  expect(control.runtime.tmux.pane_env.XDG_STATE_HOME).toBe(`${controlState}/home/.local/state`);
  expect(readFileSync(join(work, "control_daemon.args"), "utf8")).toContain(
    `\nPATH=${controlState}/bin:${work}/realbin:/usr/bin\n`
  );
  const daemon = Bun.YAML.parse(readFileSync(join(work, "legion.yaml"), "utf8")) as Config;
  expect(daemon.postgres_dsn).toBe("postgres://legion:pw@127.0.0.1:5432/legion?sslmode=disable");
  expect(daemon.state_dir).toBe(join(work, "state"));
  expect(daemon.runtime.tmux.pane_env.XDG_STATE_HOME).toBe(`${work}/state/home/.local/state`);
  expect(readFileSync(join(work, "daemon.args"), "utf8")).toContain(
    `\nPATH=${work}/state/bin:${work}/realbin:/usr/bin\n`
  );
});
