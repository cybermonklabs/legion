// single-node-acceptance.sh's container teardown, run against a stand-in docker: a container whose
// id docker answered is gone once docker says so, and one whose create docker never answered, or a
// compose project whose `up` never answered, fails the teardown with its outcome unknown, since
// docker may still be making it.
import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { scriptFunctions } from "./lib/script-functions";

const fn = scriptFunctions(join(import.meta.dir, "single-node-acceptance.sh"));
const functions = ["remove_container", "remove_postgres", "envoy_compose", "remove_envoy"]
  .map(fn)
  .join("\n");
let dir = "";

beforeAll(() => {
  dir = mkdtempSync(join(tmpdir(), "single-node-teardown-"));
  mkdirSync(join(dir, "bin"));
  mkdirSync(join(dir, "logs"));
  // docker records its arguments and answers as a daemon that holds no container and no volume.
  writeFileSync(
    join(dir, "bin", "docker"),
    `#!/bin/sh
printf '%s\\n' "$*" >>"$RECORDS/docker"
case "$1 \${2-}" in
  "container inspect") echo "Error response from daemon: No such container: $3" >&2; exit 1 ;;
esac
exit 0
`,
    { mode: 0o755 }
  );
});
afterAll(() => rmSync(dir, { recursive: true, force: true }));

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
  // The daemon page shows the merge and second basis, but not the refusal.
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

function teardownPart(call: string, settings: Record<string, string>) {
  const records = mkdtempSync(join(dir, "records-"));
  const assigned = Object.entries(settings)
    .map(([name, value]) => `${name}='${value}'`)
    .join("\n");
  const script = `set -Eeuo pipefail
evidence='${dir}' work='${dir}' compose_project=legion-sna-test envoy_compose_file='${dir}/compose.yml'
listener_container=legion-sna-listener-test pg_container=legion-sna-pg-test
rig_postgres_id= rig_postgres_creating= envoy_compose_started= envoy_compose_answered=
${assigned}
${functions}
status=0
${call} || status=$?
echo "status $status"`;
  const run = Bun.spawnSync(["bash", "-c", script], {
    env: { PATH: `${join(dir, "bin")}:${process.env.PATH}`, RECORDS: records },
  });
  let calls = "";
  try {
    calls = readFileSync(join(records, "docker"), "utf8");
  } catch {}
  return { out: run.stdout.toString(), err: run.stderr.toString(), calls };
}

describe("remove_postgres", () => {
  test("a container whose id docker answered is removed by that id and gone at docker's word", () => {
    const r = teardownPart("remove_postgres", { rig_postgres_id: "abc123" });
    expect(r.out).toContain("status 0");
    expect(r.calls).toContain("rm -f -v abc123");
    expect(r.calls).not.toContain("legion-sna-pg-test");
  });

  test("a create docker never answered fails the teardown, though docker says no such container", () => {
    const r = teardownPart("remove_postgres", { rig_postgres_creating: "1" });
    expect(r.out).toContain("status 1");
    expect(r.calls).toContain("rm -f -v legion-sna-pg-test");
    expect(r.err).toContain("unknown");
  });

  test("a run that started no create removes nothing", () => {
    const r = teardownPart("remove_postgres", {});
    expect(r.out).toContain("status 0");
    expect(r.calls).toBe("");
  });
});

describe("the teardown from the exit trap of a failed run", () => {
  test("a removed container still reads as removed, though the run's last command failed", () => {
    // A bare `return` in a trap handler returns the status of the command before the trap, which
    // in a failed run is the failure.
    const r = teardownPart(`trap 'remove_postgres; echo "trap status $?"' EXIT; exit 3`, {
      rig_postgres_id: "abc123",
    });
    expect(r.out).toContain("trap status 0");
  });
});

describe("remove_envoy", () => {
  test("a compose project whose up answered is gone, its built image too, once docker lists nothing of it", () => {
    const r = teardownPart("remove_envoy", {
      envoy_compose_started: "1",
      envoy_compose_answered: "1",
    });
    expect(r.out).toContain("status 0");
    expect(r.calls).toContain("down -v --rmi local");
    expect(r.calls).toContain("image ls -q --filter reference=legion-sna-test-*");
  });

  test("a compose up that never answered fails the teardown, though docker lists nothing of it", () => {
    const r = teardownPart("remove_envoy", { envoy_compose_started: "1" });
    expect(r.out).toContain("status 1");
    expect(r.calls).toContain("down -v");
    expect(r.err).toContain("unknown");
  });
});

// The agents' stop and the GitHub read-back, against stand-ins: tmux answers as TMUX_ANSWER says,
// and gh lists the issue's refs as the file REFS holds at each call. The other teardown parts are
// stubs that hold.
function agentsPart(
  call: string,
  settings: Record<string, string>,
  env: Record<string, string> = {}
) {
  const bin = mkdtempSync(join(dir, "agents-bin-"));
  const run = mkdtempSync(join(dir, "run-"));
  if (env.NO_CLEANUP_RECORD)
    writeFileSync(
      join(run, "manifest.json"),
      JSON.stringify({ issue: "SN1-1", pulls: [], branches: [] })
    );
  else writeFileSync(join(run, "cleanup.json"), JSON.stringify({ issue: "SN1-1", pulls: [] }));
  writeFileSync(
    join(bin, "tmux"),
    `#!/bin/sh
for a in "$@"; do case $a in list-panes) case $TMUX_ANSWER in broken) echo "lost server" >&2; exit 1 ;; gone) echo "no server running on /x" >&2; exit 1 ;; *) exit 0 ;; esac ;; has-session|list-sessions) [ "$TMUX_ANSWER" = broken ] && exit 0; exit 1 ;; esac; done
exit 0
`,
    { mode: 0o755 }
  );
  // gh's matching-refs list answers the next line of REFS at each call (empty past its end).
  writeFileSync(
    join(bin, "gh"),
    `#!/bin/sh
n=$(cat "$REFS.n" 2>/dev/null || echo 0); n=$((n + 1)); echo $n >"$REFS.n"
sed -n "\${n}p" "$REFS" | tr '|' '\\n'
`,
    { mode: 0o755 }
  );
  const refs = join(bin, "refs");
  writeFileSync(refs, env.REFS_LINES ?? "\n\n");
  const assigned = Object.entries(settings)
    .map(([name, value]) => `${name}='${value}'`)
    .join("\n");
  const script = `set -Eeuo pipefail
work='${dir}' evidence='${dir}' repo=acme/smoke run_dirs=('${run}') ptoken=sn1 compose_project=p
relay_pid= daemon_pid= dispatch_pid= dispatch_identity_issuer_pid= dispatch_broker_pid= daemon_keeper_pid=
teardown_done= teardown_status=0 profile_agent='${dir}/none' runner_active= runner_active_dir='${run}'
${assigned}
${["stop_agents", "stop_runner", "github_read_back", "remove_run_github", "teardown"].map(fn).join("\n")}
stop_pid() { :; }; stop_marked_processes() { return 0; }; release_nats_host() { :; }
runner_in() { [ -z "\${RUNNER_FAILS:-}" ]; }
remove_envoy() { return 0; }; remove_postgres() { return 0; }
mkdir -p '${run}/.lock'
sleep 300 & sleeper=$!
[ -z "\${WITH_RUNNER:-}" ] || runner_active=$sleeper
status=0
${call} || status=$?
echo "status $status"
kill -0 "$sleeper" 2>/dev/null && echo "runner alive" || echo "runner gone"
[ -d '${run}/.lock' ] && echo "lock held" || echo "lock taken"
kill "$sleeper" 2>/dev/null || true`;
  const out = Bun.spawnSync(["bash", "-c", script], {
    env: {
      PATH: `${bin}:${process.env.PATH}`,
      TMUX_ANSWER: env.TMUX_ANSWER ?? "gone",
      REFS: refs,
      ...(env.WITH_RUNNER ? { WITH_RUNNER: "1" } : {}),
      ...(env.RUNNER_FAILS ? { RUNNER_FAILS: "1" } : {}),
    },
  });
  return { out: out.stdout.toString(), err: out.stderr.toString() };
}

describe("the agents' stop and the GitHub read-back", () => {
  test("a pane list that fails while the run's tmux server answers fails the stop", () => {
    const r = agentsPart("stop_agents", {}, { TMUX_ANSWER: "broken" });
    expect(r.out).toContain("status 1");
    expect(r.err).toContain("pane");
  });

  test("a run whose tmux server is gone has no pane to stop", () => {
    expect(agentsPart("stop_agents", {}, { TMUX_ANSWER: "gone" }).out).toContain("status 0");
  });

  test("a branch a late writer makes after the first read-back fails the teardown, read back after the sweep", () => {
    // The first read-back finds no ref; one appears before the second.
    const r = agentsPart("teardown", {}, { REFS_LINES: "\nrefs/heads/legion/SN1-1.left\n" });
    expect(r.out).toContain("status 1");
    expect(r.err).toContain("legion/SN1-1.left");
  });

  test("a teardown whose read-backs both find nothing holds", () => {
    expect(agentsPart("teardown", {}, { REFS_LINES: "\n\n" }).out).toContain("status 0");
  });

  test("the runner the driver waited on is ended and its lock taken, so the teardown's cleanup runs", () => {
    const r = agentsPart("stop_runner", {}, { WITH_RUNNER: "1" });
    expect(r.out).toContain("status 0");
    expect(r.out).toContain("runner gone");
    expect(r.out).toContain("lock taken");
  });

  test("with no runner running the lock is left to its holder", () => {
    const r = agentsPart("stop_runner", {});
    expect(r.out).toContain("lock held");
  });

  test("a cleanup that left no record still names the run's leftover branches, read from its manifest", () => {
    const r = agentsPart(
      "teardown",
      {},
      {
        NO_CLEANUP_RECORD: "1",
        RUNNER_FAILS: "1",
        REFS_LINES: "refs/heads/legion/SN1-1\nrefs/heads/legion/SN1-1\n",
      }
    );
    expect(r.out).toContain("status 1");
    expect(r.err).toContain("legion/SN1-1");
  });
});

describe("engine-only startup credentials", () => {
  for (const scenario of ["two-merges", "counter-control", "engine-events"]) {
    test(`${scenario} gets only its own NATS settings`, () => {
      const work = mkdtempSync(join(dir, "startup-"));
      const composeDir = join(work, "source", "packages", "envoy", "deploy", "compose");
      mkdirSync(composeDir, { recursive: true });
      mkdirSync(join(work, "logs"));
      writeFileSync(join(composeDir, "single-node.compose.yml"), "");
      writeFileSync(join(work, "envoy-token"), "");
      writeFileSync(join(work, "webhook-secret"), "");
      writeFileSync(
        join(work, "render"),
        '#!/bin/sh\n[ "$1" = render ] || exit 1\nprintf "{}\\n"\n',
        { mode: 0o755 }
      );
      const run = Bun.spawnSync(
        [
          "bash",
          "-c",
          `set -euo pipefail
work=$1 scenario=$2
source_root=$work/source root=$work evidence=$work
nats_host=127.0.0.1 listener_container=fixture run_word=fixture review_app_id=1
compose_project=fixture rig_service_wait=1 flags=$work/daemon-argv
omp_home=$work profile=fixture state=$work realbin=$work rig_path=$PATH kit=$work
dispatch_identity_listener_env=() app_key_unsets=() session_unsets=() dispatch_broker_daemon_env=()
build_envoy_image() { envoy_image=fixture; }
until_true() { :; }
fail() { printf '%s\\n' "$*" >&2; exit 1; }
go() {
  [ "$scenario" = engine-events ] || fail "legacy startup built the engine helper"
  cp "$work/render" "$3"
}
free_port() {
  local port
  port=$(cat "$work/port")
  printf '%s\\n' "$((port + 1))" >"$work/port"
  printf '%s\\n' "$port"
}
keep_port() { port_daemon=50003; }
write_legion_config() { :; }
legion_path() { printf '%s' "$2"; }
start_kept() { printf '%s\\n' "$@" >"$flags"; daemon_pid=fixture; }
await_start() { :; }
${fn("start_envoy")}
${fn("start_daemon")}
printf '50000\\n' >"$work/port"
start_envoy
start_daemon`,
          "legacy-rig",
          work,
          scenario,
        ],
        { env: { PATH: `${join(dir, "bin")}:${process.env.PATH}`, RECORDS: work } }
      );
      expect(run.stderr.toString()).toBe("");
      expect(readFileSync(join(work, "docker"), "utf8")).toContain("up -d --wait");
      expect(run.exitCode).toBe(0);
      const compose = readFileSync(join(work, "envoy.compose.yml"), "utf8");
      const args = readFileSync(join(work, "daemon-argv"), "utf8").split("\n");
      const engine = scenario === "engine-events";
      expect(compose).toContain("--port=50000");
      expect(compose.includes("--config=/etc/nats/engine-nats.json")).toBe(engine);
      expect(compose.includes(`"${work}/engine-nats.json:/etc/nats/engine-nats.json:ro"`)).toBe(
        engine
      );
      expect(args.filter((arg) => arg.startsWith("NATS_DAEMON_NKEY_SEED_FILE="))).toEqual(
        engine ? [`NATS_DAEMON_NKEY_SEED_FILE=${work}/nats-daemon.seed`] : []
      );
    });
  }
});
