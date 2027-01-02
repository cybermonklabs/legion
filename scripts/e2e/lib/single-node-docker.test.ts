import { expect, test } from "bun:test";
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import {
  calls,
  ENDED_AT_BOUND_S,
  namesCallAndBound,
  refused,
  rigAssignment,
  rigFunctions,
  run,
  scenes,
} from "./rig-docker-harness";
import { scriptFunctions, shellQuote } from "./script-functions";

const scene = scenes("single-node-docker");
const singleNodeFunctions = scriptFunctions(
  path.join(import.meta.dir, "..", "single-node-acceptance.sh")
);
const untilTrue = scriptFunctions(path.join(import.meta.dir, "rig.sh"))("until_true");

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
port_nats= port_listener= verdict_app_id=1 run_word=test nats_host=127.0.0.2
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

test("image inspection cannot authorize a build with a NUL in its result kind", () => {
  const python = Bun.which("python3");
  if (!python) throw new Error("Python is required for the runner fixture");
  const outcomes = [
    ["exit", "1"],
    ["ex\\000it", "1"],
    ["exit", "7"],
  ].map(([kind, status]) => {
    const dir = scene(singleNodeDaemon);
    writeFileSync(
      path.join(dir, "bin/python3"),
      `#!/bin/bash
code=0
${shellQuote(python)} "$@" || code=$?
[ "$1" = -S ] && shift
if [ "$code" = 1 ] && [ "$5 $6 $7" = 'docker image inspect' ]; then
  printf 'v1 %s ${kind} complete ${status} yes\\n' "\${3##*/}" >"$3/result"
fi
exit "$code"`,
      { mode: 0o755 }
    );
    const ran = run(
      dir,
      singleNodeScript(dir, `${singleNodeFunctions("build_envoy_image")}\nbuild_envoy_image`, "8")
    );
    return {
      kind,
      status,
      code: ran.code,
      inspected: ran.lines.some((line) => line.startsWith("docker image inspect ")),
      built: existsSync(path.join(dir, "state/built")),
    };
  });
  expect(outcomes).toEqual([
    { kind: "exit", status: "1", code: 0, inspected: true, built: true },
    { kind: "ex\\000it", status: "1", code: 1, inspected: true, built: false },
    { kind: "exit", status: "7", code: 1, inspected: true, built: false },
  ]);
});

test("only completed container absence counts as gone during teardown", () => {
  const outcomes = (["gone", "partial", "silent"] as const).map((mode) => {
    const dir = scene(`if [ "$1 $2" = 'container inspect' ]; then
  ${mode === "silent" ? ":" : "echo 'Error: No such container: cid' >&2"}
  echo inspected >>"$LOG"
  ${mode === "gone" ? "exit 1" : "exec sleep 600"}
fi`);
    const bound = mode === "gone" ? "5" : "2";
    const ran = run(
      dir,
      singleNodeScript(
        dir,
        `${singleNodeFunctions("remove_container")}\nremove_container cid || exit "$?"`,
        bound
      )
    );
    return {
      mode,
      code: ran.code,
      inspected: ran.lines.includes("inspected"),
      reportsDeadline: namesCallAndBound(ran.stderr, "docker container inspect", bound),
    };
  });
  expect(outcomes).toEqual([
    { mode: "gone", code: 0, inspected: true, reportsDeadline: false },
    { mode: "partial", code: 1, inspected: true, reportsDeadline: true },
    { mode: "silent", code: 1, inspected: true, reportsDeadline: true },
  ]);
});

test("a killed container inspect cannot confirm removal", () => {
  const dir = scene(`if [ "$1 $2" = 'container inspect' ]; then
  echo 'Error: No such container: cid' >&2
  (kill -KILL "$$")
fi`);
  const ran = run(
    dir,
    singleNodeScript(
      dir,
      `${singleNodeFunctions("remove_container")}\nremove_container cid || exit "$?"`,
      "5"
    )
  );
  expect(ran.lines.filter((line) => line.startsWith("docker container inspect "))).toHaveLength(1);
  expect(ran.code).toBe(1);
  expect(ran.stderr).toContain("137 (signal,");
});

test("build_envoy_image refuses an inspect that prints missing-image text and then stalls", () => {
  const dir = scene(`case "$1 $2 $3" in
  "image inspect -f") echo c0ffee ;;
  "image inspect "*) echo 'Error: No such image: envoy' >&2; echo inspected >>"$LOG"; exec sleep 600 ;;
esac`);
  const ran = run(
    dir,
    singleNodeScript(dir, `${singleNodeFunctions("build_envoy_image")}\nbuild_envoy_image`, "2")
  );
  expect({
    code: ran.code,
    inspected: ran.lines.includes("inspected"),
    built: calls(ran.lines).includes("docker build"),
    namesTheBound: namesCallAndBound(ran.lines.join("\n"), "docker image inspect", "2"),
  }).toEqual({ code: 1, inspected: true, built: false, namesTheBound: true });
});

for (const [how, end] of [
  ["exit", "exit 137"],
  ["signal", '(kill -KILL "$$")'],
] as const) {
  test(`missing-image text and status 137 from ${how} do not authorize a build`, () => {
    const dir = scene(`case "$1 $2 $3" in
  "image inspect -f") echo c0ffee ;;
  "image inspect "*) echo 'Error: No such image: envoy' >&2; ${end} ;;
esac`);
    const ran = run(
      dir,
      singleNodeScript(dir, `${singleNodeFunctions("build_envoy_image")}\nbuild_envoy_image`, "5")
    );
    expect(calls(ran.lines).filter((call) => call.startsWith("docker "))).toEqual(["docker image"]);
    expect(ran.code).toBe(1);
    expect(ran.lines.find((line) => line.startsWith("fail:"))).toContain(`137 (${how},`);
  });
}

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

// The relay-control and tree-stop reads of Postgres and the listener's log. The rig puts the Docker
// refusal first on PATH, so each read must reach the client through the bounded runner, with the
// caller's stdin, and end at its bound when the daemon stops answering.
const readsDaemon = `[ ! -e "$STATE/silent" ] || exec sleep 600
case $1 in
  exec) IFS= read -r line; printf 'stdin %s\\n' "$line" >>"$LOG"; cat "$STATE/answer" ;;
  logs) printf '%s\\n' '{"msg":"settled"}'; printf '%s\\n' 'listener diagnostic' >&2 ;;
esac`;
const relayRun = `repo=owner/repo probe_sha=c0ffee probe_pull=7
printf '{}\\n' >"$evidence/relay-expected.json"`;

test("relay_control_applied reads Dispatch's ledger through the bounded runner", () => {
  const dir = scene(readsDaemon);
  writeFileSync(path.join(dir, "state/answer"), '{"suites":[]}\n');
  const ran = run(
    dir,
    singleNodeScript(
      dir,
      `${singleNodeFunctions("relay_control_applied")}
${relayRun}
jq() { printf 'jq %s\\n' "$(command cat)" >>"$LOG"; }
status=0
relay_control_applied || status=$?
printf 'applied %s %s\\n' "$status" "$(command cat "$evidence/relay-applied.json" 2>&1)" >>"$LOG"`,
      "5"
    )
  );
  expect(ran.lines).toEqual([
    "docker exec -i cid psql -U legion -d dispatch -X -qAt -v ON_ERROR_STOP=1 -v repo=owner/repo -v head=c0ffee",
    "stdin select jsonb_build_object(",
    'jq {"suites":[]}',
    'applied 0 {"suites":[]}',
    "end",
  ]);
});

test("relay_control_settled reads the listener's whole log through the bounded runner", () => {
  const dir = scene(readsDaemon);
  const ran = run(
    dir,
    singleNodeScript(
      dir,
      `${singleNodeFunctions("relay_control_settled")}
${relayRun}
jq() { command cat; }
status=0
relay_control_settled || status=$?
printf 'settled %s\\n' "$status" >>"$LOG"
LC_ALL=C sort "$evidence/relay-settlement.jsonl" >>"$LOG"`,
      "5"
    )
  );
  expect(ran.lines).toEqual([
    "docker logs listener-test",
    "settled 0",
    "listener diagnostic",
    '{"msg":"settled"}',
    "end",
  ]);
});

test("tree_stop_applied reads the daemon's store through the bounded runner", () => {
  const dir = scene(readsDaemon);
  writeFileSync(path.join(dir, "state/answer"), "1|3\n");
  const ran = run(
    dir,
    singleNodeScript(
      dir,
      `${singleNodeFunctions("tree_stop_applied")}
answer=$(tree_stop_applied evt-1) || printf 'tree_stop_applied %s\\n' "$?" >>"$LOG"
printf 'applied %s\\n' "$answer" >>"$LOG"`,
      "5"
    )
  );
  expect(ran.lines).toEqual([
    "docker exec -i cid psql -U legion -d legion -X -v ON_ERROR_STOP=1 -tA -v id=evt-1 -f -",
    "stdin select count(*) filter (where event_id = :'id'), count(*) from processed_events where source = 'dispatch'",
    "applied 1|3",
    "end",
  ]);
});

for (const read of [
  "relay_control_applied",
  "relay_control_settled",
  "tree_stop_applied",
] as const) {
  test(`${read} ends at its bound when the daemon stops answering`, () => {
    const dir = scene(readsDaemon);
    writeFileSync(path.join(dir, "state/silent"), "");
    const ran = run(
      dir,
      singleNodeScript(
        dir,
        `${singleNodeFunctions(read)}
${relayRun}
set -o pipefail
jq() { command cat >/dev/null; }
${read} evt-1 >/dev/null || printf '${read} %s\\n' "$?" >>"$LOG"`,
        "0.5"
      )
    );
    expect({ withinBound: ran.seconds < ENDED_AT_BOUND_S, lines: ran.lines.slice(-2) }).toEqual({
      withinBound: true,
      lines: [`${read} 137`, "end"],
    });
  });
}

for (const [fault, injection, publisherStatus] of [
  [
    "read-only journal",
    `chmod a-w "$PARK_JOURNAL" "\${PARK_JOURNAL%/*}" || exit 2
  if [ -w "$PARK_JOURNAL" ] || [ -w "\${PARK_JOURNAL%/*}" ]; then exit 2; fi`,
    143,
  ],
  [
    "publisher killed by SIGXFSZ",
    `set -- $(ps -o ppid= -p "$LEGION_CALL_OWNER")
  prlimit --pid "$1" --fsize=0:unlimited || exit 2`,
    153,
  ],
] as const) {
  test(`the park wait does not retry after a ${fault}`, () => {
    const dir = scene(`if [ "$1" != exec ]; then exit 2; fi
printf 'park query %s\\n' "$(printf '%s' "$*" | tr '\\n' ' ')" >>"$LOG"
if [ ! -e "$STATE/park-queried" ]; then
  touch "$STATE/park-queried"
  ${injection}
  printf 'park client printed 1 before TERM\\n' >>"$LOG"
  echo 1
  kill -TERM "$$"
fi
echo 1`);
    const ran = run(
      dir,
      singleNodeScript(
        dir,
        `${untilTrue}
${singleNodeFunctions("counter_db").replace("counter_db()", "park_counter_db()")}
${singleNodeFunctions("counter_park_queued")}
unset -f sleep
issue=TEST-1 timeout_hook= rig_docker_reason_dir=$STATE/journal
mkdir "$rig_docker_reason_dir" || exit 2
counter_db() {
  local answer status=0
  answer=$(park_counter_db "$@") || status=$?
  printf 'park publisher %s %s\\n' "$status" "$answer" >>"$LOG"
  printf '%s' "$answer"
  return "$status"
}
poll_park() {
  local status=0 journal
  PARK_JOURNAL=$rig_docker_poll_result_file counter_park_queued "$@" || status=$?
  if [ ! -e "$STATE/journal-restored" ]; then
    chmod u+w "$rig_docker_poll_result_file" "\${rig_docker_poll_result_file%/*}" || exit 2
    journal=$(command cat -- "$rig_docker_poll_result_file") || exit 2
    [ -z "$journal" ] && [ ! -s "$rig_docker_poll_result_file" ] || exit 2
    touch "$STATE/journal-restored"
    printf 'park poll %s, journal readable and empty\\n' "$status" >>"$LOG"
  fi
  return "$status"
}
until_true 300 "park" poll_park 2000-01-01`,
        "8"
      )
    );
    const queries = ran.lines.filter((line) => line.startsWith("park query "));
    expect(queries[0]).toContain("single_node_outbox_audit");
    expect(queries[0]).toContain("row->>'issue' = 'TEST-1'");
    expect(queries[0]).toContain("'end_session', 'suspend'");
    expect(queries[0]).toContain("at >= '2000-01-01'");
    expect(ran.lines).toContain("park client printed 1 before TERM");
    expect(ran.lines).toContain(`park publisher ${publisherStatus} 1`);
    expect(ran.lines).toContain("park poll 1, journal readable and empty");
    expect({ code: ran.code, queries: queries.length }).toEqual({ code: 1, queries: 1 });
  });
}

for (const mode of ["terminal", "signalled", "ready after retry", "later wait"] as const) {
  test(`the park query's outer wait handles ${mode}`, () => {
    const dir = scene(`if [ "$1" = exec ]; then
  printf 'park query %s\\n' "$(printf '%s' "$*" | tr '\\n' ' ')" >>"$LOG"
  if [ ! -e "$STATE/park-queried" ]; then
    touch "$STATE/park-queried"
    ${mode === "ready after retry" ? "exit 0" : mode === "signalled" ? 'echo 1; echo "park client ready" >>"$LOG"; kill -KILL "$$"' : "echo 1; exec sleep 600"}
  fi
  echo 1
fi`);
    const parkWait = 'until_true 300 "park" counter_park_queued 2000-01-01';
    const dockerWait = mode === "signalled" || mode === "ready after retry" ? "8" : "2";
    const wait =
      mode === "later wait"
        ? `(${parkWait}) || :
echo later >>"$LOG"
never_ready() { echo false-poll >>"$LOG"; return 1; }
until_true 2 "unrelated wait" never_ready`
        : parkWait;
    const ran = run(
      dir,
      singleNodeScript(
        dir,
        `${untilTrue}
${["counter_db", "counter_park_queued"].map(singleNodeFunctions).join("\n")}
unset -f sleep
issue=TEST-1 timeout_hook=
${wait}
`,
        dockerWait
      )
    );
    const beforeLater = ran.lines.slice(0, ran.lines.indexOf("later"));
    const afterLater = ran.lines.slice(ran.lines.indexOf("later") + 1);
    const queries = ran.lines.filter((line) => line.startsWith("park query "));
    expect(queries).toHaveLength(mode === "ready after retry" ? 2 : 1);
    for (const query of queries) {
      expect(query).toContain("single_node_outbox_audit");
      expect(query).toContain("row->>'issue' = 'TEST-1'");
      expect(query).toContain("'end_session', 'suspend'");
      expect(query).toContain("at >= '2000-01-01'");
    }
    expect(ran.seconds).toBeLessThan(ENDED_AT_BOUND_S);
    if (mode === "ready after retry") {
      expect(ran.code).toBe(0);
      expect(refused(ran)).toBe(0);
    } else {
      expect(ran.code).toBe(1);
      const failures = mode === "later wait" ? beforeLater : ran.lines;
      expect(namesCallAndBound(failures.join("\n"), "docker exec", dockerWait)).toBe(true);
      if (mode === "signalled") expect(failures).toContain("park client ready");
      const terminal = failures.join("\n");
      expect(terminal).toMatch(mode === "signalled" ? /\bsignal\b/ : /\bdeadline\b/);
      expect(terminal).toMatch(/\b137\b/);
      if (mode === "later wait") {
        expect(afterLater.filter((line) => line === "false-poll").length).toBeGreaterThan(1);
        expect(afterLater.at(-1)).toContain("unrelated wait");
        expect(afterLater.at(-1)).not.toContain("docker exec");
      }
    }
  });
}

for (const [mode, command, answered, success] of [
  ["deadline", "exec sleep 600", "", false],
  ["client SIGTERM", '(kill -TERM "$$")', "", false],
  ["normal exit 143", "exit 143", "1", false],
  ["normal success", "exit 0", "1", true],
] as const) {
  test(`Compose up uses completeness for ${mode}`, () => {
    const dir = scene(
      `case $1 in
  compose) printf 'same compose output\\n'; ${command} ;;
  logs) printf 'listener message\\n' ;;
esac`
    );
    const compose = path.join(dir, "work/packages/envoy/deploy/compose");
    mkdirSync(compose, { recursive: true });
    writeFileSync(path.join(compose, "single-node.compose.yml"), "");
    const ran = run(
      dir,
      singleNodeScript(
        dir,
        `${["envoy_compose", "start_envoy", "remove_envoy"].map(singleNodeFunctions).join("\n")}
build_envoy_image() { :; }
listener_answers() { echo listener-polled >>"$LOG"; }
trap 'echo "started=\${envoy_compose_started} answered=\${envoy_compose_answered}" >>"$LOG"' EXIT
start_envoy${success ? "\nremove_envoy || exit $?" : ""}`,
        "1",
        "1"
      )
    );
    expect({
      invoked: ran.lines.some((line) => /^docker compose .+ up(?: |$)/.test(line)),
      refused: refused(ran),
      listener: ran.lines.includes("listener-polled"),
      compose: ran.lines.at(-1),
    }).toEqual({
      invoked: true,
      refused: success ? 0 : 1,
      listener: success,
      compose: `started=1 answered=${answered}`,
    });
    if (success) {
      expect(ran.lines).toContain("docker logs listener-test");
      expect(readFileSync(path.join(dir, "work/evidence/logs/listener.log"), "utf8")).toBe(
        "listener message\n"
      );
      expect(readFileSync(path.join(dir, "work/envoy.compose.yml"), "utf8")).toEndWith(
        '      ENVOY_VERDICT_APP_ID: "1"\n      ENVOY_OIDC_ISSUER: "x"\n'
      );
    }
  });
}

// The override holds each identity value in a double-quoted YAML scalar that Compose interpolates.
// The refused setting comes after an accepted one, so a check made while writing would leave that one.
for (const [character, value] of [
  ["a quote", 'x"y'],
  ["a backslash", "x\\y"],
  ["a dollar sign", "x$y"],
  ["a line break", "x\ny"],
] as const) {
  test(`start_envoy refuses an identity setting with ${character} before it writes the override`, () => {
    const dir = scene("exit 0");
    const compose = path.join(dir, "work/packages/envoy/deploy/compose");
    mkdirSync(compose, { recursive: true });
    writeFileSync(path.join(compose, "single-node.compose.yml"), "");
    const ran = run(
      dir,
      singleNodeScript(
        dir,
        `${["envoy_compose", "start_envoy"].map(singleNodeFunctions).join("\n")}
build_envoy_image() { :; }
dispatch_identity_listener_env=(ENVOY_OIDC_AUDIENCE=fixture ${shellQuote(`ENVOY_OIDC_ISSUER=${value}`)})
start_envoy`,
        "1",
        "1"
      )
    );
    expect({
      code: ran.code,
      lines: ran.lines,
      override: existsSync(path.join(dir, "work/envoy.compose.yml")),
    }).toEqual({
      code: 1,
      lines: [
        `fail: Dispatch's identity setting ENVOY_OIDC_ISSUER cannot be written into ${path.join(dir, "work")}/envoy.compose.yml`,
      ],
      override: false,
    });
  });
}

// until_true keeps its Docker poll context in locals while it waits. An exit from inside it, at its
// deadline or on a signal between two polls, runs the teardown in that scope, whose removals are no
// poll: the client must still receive them.
for (const [ending, wait, code] of [
  [
    "at until_true's deadline",
    'unset -f sleep\nuntil_true 1 "Postgres" rig_docker exec cid pg_isready',
    1,
  ],
  [
    "on TERM between two polls",
    `sleep() { [ -e "$STATE/termed" ] || { : >"$STATE/termed"; kill -TERM "$$"; }; }
until_true 300 "Postgres" rig_docker exec cid pg_isready`,
    143,
  ],
] as const) {
  test(`the exit trap's teardown removes the Postgres container when the run ends ${ending}`, () => {
    const dir = scene(`case "$1 $2" in
  "exec cid") exit 1 ;;
  "container inspect") echo "Error response from daemon: No such container: $3" >&2; exit 1 ;;
esac`);
    const stubs = [
      "retire_airlock_guard",
      "stop_agents",
      "stop_runner",
      "remove_run_github",
      "stop_pid",
      "stop_marked_processes",
      "github_read_back",
      "release_nats_host",
    ];
    const ran = run(
      dir,
      singleNodeScript(
        dir,
        `${untilTrue}
${["teardown", "remove_postgres", "remove_container", "remove_envoy", "cleanup"].map(singleNodeFunctions).join("\n")}
${stubs.map((name) => `${name}() { :; }`).join("\n")}
teardown_done= teardown_status= secrets=$work/secrets profile_agent=$work/agent ok= tree_stop_owed= check=wait timeout_hook=
trap cleanup EXIT
trap 'exit 143' TERM
${wait}`,
        "8"
      )
    );
    expect({
      code: ran.code,
      polls: ran.lines.filter((line) => line === "docker exec cid pg_isready").length > 0,
      removal: ran.lines.filter((line) => /^docker (rm|container) /.test(line)),
      teardownFailed: ran.stderr.includes("FAIL (teardown"),
    }).toEqual({
      code,
      polls: true,
      removal: ["docker rm -f -v cid", "docker container inspect cid"],
      teardownFailed: false,
    });
    if (code === 143)
      expect(ran.lines.filter((line) => line === "docker exec cid pg_isready")).toHaveLength(1);
    else expect(ran.lines).toContainEqual(expect.stringMatching(/^fail: timed out after 1s /));
  });
}
