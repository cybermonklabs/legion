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

test("order-judge enters single-node prerequisites without a two-merges expectation", () => {
  const result = Bun.spawnSync(
    [
      "bash",
      join(import.meta.dir, "single-node-acceptance.sh"),
      "--scenario",
      "order-judge",
      "--source",
      join(import.meta.dir, "..", ".."),
    ],
    {
      env: {
        ...process.env,
        TMPDIR: dir,
        SINGLE_NODE_EVIDENCE_DIR: join(dir, "order-prerequisites"),
        LEGION_E2E_MODEL_ROUTE: "",
      },
      timeout: 20_000,
    }
  );
  expect(result.exitCode).toBe(1);
  expect(result.stdout.toString()).toContain("FAIL prerequisites: LEGION_E2E_MODEL_ROUTE");
});

test("the proof human seeds and tracks a pull before the one-App review", () => {
  const head = "a".repeat(40);
  const script = `
set -euo pipefail
repo=sjawhar/legion-smoke
issue=SNFIX-1
timeout() { shift; "$@"; }
gh() {
  printf 'gh %s\\n' "$*" >&2
  case "$*" in
    *git/ref/heads/main*) printf '%s\\n' '${head}' ;;
    *repos/sjawhar/legion-smoke/pulls*) printf '17\\n' ;;
  esac
}
runner() { printf 'runner %s\\n' "$*"; }
${fn("seed_order_pull")}
seed_order_pull
`;
  const result = Bun.spawnSync(["bash", "-c", script]);
  expect(result.exitCode).toBe(0);
  expect(result.stderr.toString()).toContain(`-f ref=refs/heads/legion/SNFIX-1 -f sha=${head}`);
  expect(result.stderr.toString()).toContain("-f head=legion/SNFIX-1 -f base=main");
  expect(result.stdout.toString()).toBe(
    "runner track-branch --name legion/SNFIX-1\nrunner track-pr --number 17\n"
  );
});

test("an explicit fixture driver uses the single-node prerequisites", () => {
  const driver = join(dir, "fixture");
  writeFileSync(driver, "#!/bin/sh\nexit 42\n", { mode: 0o700 });
  const result = Bun.spawnSync(
    [
      "bash",
      join(import.meta.dir, "single-node-acceptance.sh"),
      "--scenario",
      "fixture",
      "--driver",
      driver,
      "--source",
      join(import.meta.dir, "..", ".."),
    ],
    {
      env: {
        ...process.env,
        TMPDIR: dir,
        SINGLE_NODE_EVIDENCE_DIR: join(dir, "fixture-prerequisites"),
        LEGION_E2E_MODEL_ROUTE: "",
      },
      timeout: 20_000,
    }
  );
  expect(result.exitCode).toBe(1);
  const output = result.stdout.toString() + result.stderr.toString();
  expect(output).toContain("FAIL prerequisites: LEGION_E2E_MODEL_ROUTE");
  expect(output).not.toContain("register_fixture_runs: command not found");
  expect(output).not.toContain("FAIL (teardown:");
});

test("fixture config can disable post-merge production work without changing the default", () => {
  const scratchConfig = scriptFunctions(join(import.meta.dir, "lib", "rig-services.sh"));
  const result = Bun.spawnSync([
    "bash",
    "-c",
    `project=SNFIX; ${scratchConfig("scratch_legion_config")}
scratch_legion_config
scratch_legion_config '{production_check: off}'`,
  ]);
  expect(result.exitCode).toBe(0);
  expect(result.stdout.toString()).toContain("  SNFIX: {}\n");
  expect(result.stdout.toString()).toContain("  SNFIX: {production_check: off}\n");
});

test("order creates all four issues before any can acquire a GitHub branch", () => {
  const script = `
set -euo pipefail
evidence=/unused root=/unused
review_app_id=2 implement_app_id=1 repo=example/smoke
write_transcript_reader() { :; }
bun() { :; }
new_run() { issue=$1; run_dir=$evidence/runs/$1; printf 'create %s\\n' "$1" >&2; }
runner() { if [ "$1" = start ]; then printf 'start %s\\n' "$issue" >&2; fi; }
${fn("run_order_judge")}
run_order_judge
`;
  const result = Bun.spawnSync(["bash", "-c", script]);
  expect(result.exitCode).toBe(0);
  expect(result.stderr.toString().trim().split("\n")).toEqual([
    "create order-reviewer",
    "create order-tester",
    "create order-implementer",
    "create order-planner",
    "start order-reviewer",
    "start order-tester",
    "start order-implementer",
    "start order-planner",
  ]);
});
