import { afterAll, beforeAll, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { scriptFunctions } from "./lib/script-functions";

let dir = "";

beforeAll(() => {
  dir = mkdtempSync(join(tmpdir(), "single-node-a2-"));
});
afterAll(() => rmSync(dir, { recursive: true, force: true }));

test("single-node config renders both the architect and admission fixtures", () => {
  const work = mkdtempSync(join(dir, "rig-config-"));
  writeFileSync(join(work, "github-apps.yaml"), "github_apps: {}\n");
  const functions = scriptFunctions(
    join(import.meta.dir, "single-node-acceptance.sh"),
    join(import.meta.dir, "lib/rig-services.sh")
  );
  const script = `set -euo pipefail
work=$1 scenario=$2 state=$1/state model_base_url= project=RIG pin=fixture
port_daemon=50001 port_listener=50002 port_nats=50003 port_dispatch=50004
pg_url=postgres://fixture listener_host=127.0.0.1 nats_host=127.0.0.1
rig_admission_cap=1
if [ "$scenario" = v-engine-capacity-notice ]; then
  rig_admission_cap=2
  rig_dispatch_daemon_url=http://127.0.0.1:50005
  rig_project_settings='{experiments: {planning: {mode: on, unit: issue, on_variant: b, variants: [{name: a, plan: owner}, {name: b, plan: owner}]}}}'
  rig_child_wait_limit=1h
fi
${functions("scratch_legion_config")}
${functions("scratch_pane_env")}
${functions("write_legion_config")}
write_legion_config
cat "$work/legion.yaml"`;
  for (const [scenario, expected] of [
    [
      "architect-a2-e4",
      {
        admission_cap: 3,
        dispatch_url: "http://127.0.0.1:50004",
        dispatch: { runtime_token_file: join(work, "architect-a2-runtime-credential") },
        projects: { RIG: {} },
      },
    ],
    [
      "v-engine-capacity-notice",
      {
        admission_cap: 2,
        dispatch_url: "http://127.0.0.1:50005",
        admission: { child_wait_limit: "1h" },
        projects: { RIG: { experiments: { planning: { on_variant: "b" } } } },
      },
    ],
  ] as const) {
    const result = Bun.spawnSync(["bash", "-c", script, "rig-config", work, scenario]);
    expect(result.exitCode, result.stderr.toString()).toBe(0);
    expect(Bun.YAML.parse(result.stdout.toString()), scenario).toMatchObject(expected);
  }
});

test.each(["architect-a2", "architect-a2-e4"])(
  "the %s daemon starts without the engine-events scenario's NATS seed",
  (scenario) => {
    const startDaemon = scriptFunctions(join(import.meta.dir, "single-node-acceptance.sh"))(
      "start_daemon"
    );
    const result = Bun.spawnSync([
      "bash",
      "-c",
      `set -euo pipefail
${startDaemon}
scenario=$1 expect= engine_grants=no daemon_keeper_pid=
work=/fixture omp_home=/fixture profile=fixture state=/fixture realbin=/fixture rig_path=$PATH kit=/fixture
app_key_unsets=() session_unsets=() dispatch_broker_daemon_env=()
keep_port() { port_daemon=50003; }
write_legion_config() { :; }
legion_path() { printf '%s' "$2"; }
start_kept() {
  for arg; do
    case "$arg" in NATS_DAEMON_NKEY_SEED_FILE=*) exit 3 ;; esac
  done
  daemon_pid=123
}
await_start() { test "$2" = 123; }
env_of() { test "$1" = 123 && test "$2" = NATS_DAEMON_NKEY_SEED_FILE && return 1; return 2; }
fail() { printf '%s\\n' "$*" >&2; exit 1; }
start_daemon`,
      "seed-fixture",
      scenario,
    ]);
    expect(result.exitCode, result.stderr.toString()).toBe(0);
  }
);

test("the A2 GitHub reader's reported port reaches Dispatch", () => {
  const evidence = mkdtempSync(join(dir, "a2-github-"));
  mkdirSync(join(evidence, "logs"));
  const startDispatch = scriptFunctions(join(import.meta.dir, "lib/architect-a2.sh"))(
    "architect_a2_start_dispatch"
  );
  const reportPort = scriptFunctions(join(import.meta.dir, "lib/report-port.sh"))("report_port");
  const script = `set -euo pipefail
${startDispatch}
${reportPort}
root=. kit=/candidate-kit repo=scratch/widgets
start_process() {
  dispatch_github_pid=77
  printf '%s\\n' 'GitHub read stand-in on 127.0.0.1:45678' >"$evidence/logs/$1.log"
}
await_start() { shift 4; "$@"; }
openssl() { printf '%s\\n' scratch-key; }
start_scratch_dispatch() {
  test "$DISPATCH_APP_PEM_B64" = scratch-key
  test "$DISPATCH_APP_CLIENT_ID" = Iv1.scratch
  test "$1" = /candidate-kit/envoy-dispatch
  printf '%s\\n' "$DISPATCH_GITHUB_API_BASE"
}
architect_a2_start_dispatch`;
  const result = Bun.spawnSync(["bash", "-c", script], { env: { ...process.env, evidence } });
  expect(result.exitCode).toBe(0);
  expect(result.stdout.toString()).toBe("45678\nhttp://127.0.0.1:45678\n");
});

test("the A2 check gate needs the architect-only refusal after the protected merge", () => {
  const runDir = mkdtempSync(join(dir, "a2-close-"));
  const source = join(import.meta.dir, "lib/architect-a2.sh");
  writeFileSync(
    join(runDir, "engine-events.json"),
    JSON.stringify([
      { type: "pull_request.finalized", event_seq: 37, payload: {} },
      { type: "issue.close_basis", event_seq: 40, payload: { holds: false, basis_revision: 2 } },
    ])
  );
  writeFileSync(
    join(runDir, "work-record.json"),
    JSON.stringify({
      finalized: [{ outcome: "merged", protected_base: true, in_delivery_set: true }],
    })
  );
  const refusal = (seq: number, unmet: string[]) => ({
    type: "request.answered",
    seq,
    payload: {
      payload: {
        request_kind: "work_decision",
        answer: "refused",
        reason: "close_basis_unmet",
        result: { unmet: unmet.map((condition) => ({ condition })) },
      },
    },
  });
  const merge = {
    type: "pull_request.finalized",
    seq: 51,
    payload: { payload: { protected_base: true } },
  };
  const before = refusal(36, ["delivery", "after_merge"]);
  const after = refusal(60, ["request", "after_merge"]);
  const script = `set -euo pipefail
. "$source"
issue=RIG-1
architect_a2_records() { :; }
architect_a2_events() { :; }
dispatch_human() {
  test "$1" = GET
  case "$2" in
    'issues/RIG-1/events?after=0&limit=200') cat "$run_dir/architect-page-fixture.json" ;;
    'issues/RIG-1/events?after=200&limit=200') cat "$run_dir/architect-next-page.json" ;;
    *) exit 2 ;;
  esac
}
architect_a2_check_still_pending`;
  const fullPage = Array.from({ length: 200 }, (_, index) => ({
    type: "unrelated",
    seq: index + 1,
  }));
  writeFileSync(
    join(runDir, "architect-next-page.json"),
    JSON.stringify([
      { ...merge, seq: 201 },
      { ...after, seq: 202 },
    ])
  );
  for (const [page, status] of [
    [[before, merge], 1],
    [[before, merge, refusal(60, ["delivery", "after_merge"])], 1],
    [[before, merge, after], 0],
    [fullPage, 0],
  ] as const) {
    writeFileSync(join(runDir, "architect-page-fixture.json"), JSON.stringify(page));
    const result = Bun.spawnSync(["bash", "-c", script], {
      env: { ...process.env, source, run_dir: runDir, root: join(import.meta.dir, "../..") },
    });
    expect(result.stderr.toString()).toBe("");
    expect(result.exitCode).toBe(status);
  }
});

test("the A2 setup sends the protected-bases request envelope", () => {
  const runDir = mkdtempSync(join(dir, "a2-protected-bases-"));
  const source = join(import.meta.dir, "lib/architect-a2.sh");
  const result = Bun.spawnSync(
    [
      "bash",
      "-c",
      `set -euo pipefail
. "$source"
evidence=$work project=RIG repo=scratch/widgets dispatch_base=http://fixture
dispatch_human() { printf '%s\\n' '{"token":"fixture-operator"}'; }
architect_a2_operator() { :; }
bun() { :; }
curl() {
  while (( $# > 0 )); do
    case "$1" in
      -o) printf '%s\\n' '{"base_refs":["main"]}' >"$2"; shift ;;
      --data) printf '%s\\n' "$2" >"$work/request.json"; shift ;;
      http://*) test "$1" = "http://fixture/api/v2/repositories/scratch/widgets/protected-bases" ;;
    esac
    shift
  done
  printf '%s' 200
}
architect_a2_setup`,
    ],
    { env: { ...process.env, source, work: runDir, root: "/fixture" } }
  );
  expect(result.exitCode).toBe(0);
  const body = JSON.parse(readFileSync(join(runDir, "request.json"), "utf8"));
  expect(body).toEqual({
    request_id: expect.stringMatching(/^[\da-f]{8}-(?:[\da-f]{4}-){3}[\da-f]{12}$/i),
    run_epoch: 0,
    mode_epoch: 0,
    expected_revision: 0,
    authority_epoch: null,
    base_refs: ["main"],
  });
});
