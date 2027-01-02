import { describe, expect, test } from "bun:test";
import {
  existsSync,
  mkdirSync,
  readFileSync,
  readlinkSync,
  statSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import { hostTool } from "@legion/test-fixtures/host-tools";
import { hostToolsBin } from "@legion/test-fixtures/host-tools-bin";
import { fileLimit } from "@legion/test-fixtures/row-clock";
import { rowWaits } from "../../../../scripts/e2e/lib/row-waits";
import { scriptFunctions } from "../../../../scripts/e2e/lib/script-functions";
import { bunBinLine, natsWithToken, useRigShell } from "./rig-test-fixtures";
import { sha256 } from "./scored-run-fixtures";

const ROW_LIMIT_MS = 60_000;
const NEVER_READY_MS = 1_000;

fileLimit(ROW_LIMIT_MS);
const row = rowWaits(ROW_LIMIT_MS);
const scenarios = import.meta.dir;
const root = path.resolve(scenarios, "../../../..");
const fn = scriptFunctions(path.join(scenarios, "rig.sh"), path.join(scenarios, "owner-cases.sh"));
const defs = (...names: string[]) => names.map((name) => fn(name)).join("\n");
const { callerPath, bash, childSpawn, freshDir } = useRigShell(import.meta.file);

interface FakeRelease {
  base: string;
  pin: string;
  digest: string;
}
function fakeRelease(omp: string, version: string): FakeRelease {
  const base = freshDir("omp-releases");
  const name = `omp-v${version}-linux-x64`;
  const install = path.join(freshDir("omp-release-install"), name);
  mkdirSync(path.join(install, "bin"), { recursive: true });
  writeFileSync(path.join(install, "bin/omp"), omp, { mode: 0o755 });
  const dir = path.join(base, "example/oh-my-pi/releases/download", `v${version}`);
  mkdirSync(dir, { recursive: true });
  const archive = path.join(dir, `${name}.tar.gz`);
  const packed = childSpawn({ part: "pack the OMP fixture", boundMs: ROW_LIMIT_MS }, [
    "tar",
    "-czf",
    archive,
    "-C",
    path.dirname(install),
    name,
  ]);
  if (packed.exitCode !== 0) throw new Error(`tar could not pack ${archive}: ${packed.stderr}`);
  return {
    base: `file://${base}`,
    pin: `github:example/oh-my-pi@${version}`,
    digest: sha256(archive),
  };
}

const FAKE_OMP = String.raw`#!/usr/bin/env bash
run=$SKILL_SCENARIO_RUN plan=$FAKE_OMP_PLAN evidence=$FAKE_OMP_EVIDENCE
env >"$run/fake-omp.env"
[ -z "$NETWORK_PROBE" ] || /usr/bin/python3 "$NETWORK_PROBE" >"$run/network-observed.json" || exit
now() { date -u +%Y-%m-%dT%H:%M:%S.%3NZ; }
sessions=''
while [ $# -gt 0 ]; do
  [ "$1" != --session-dir ] || sessions=$2
  shift
done
if [ -n "$sessions" ] && jq -e .reminders "$plan" >/dev/null; then
  for ((i = 0; i < $(jq -r .reminders "$plan"); i++)); do
    jq -cn --argjson n "$i" '{type: "custom_message", customType: "legion-phase-reminder", content: "reminder \($n)", display: true}'
  done >>"$sessions/fake-omp.jsonl"
fi
report() {
  jq -cn --arg at "$(now)" --argjson r "$(jq -c ".reports[$1] // {running: false}" "$plan")" \
    '{at: $at, path: "/legion/v1/claims/activity", status: 204,
      body: {at: $at, backgroundWork: {running: $r.running, kinds: ($r.kinds // [])}, phase: {nextReminderAt: ($r.next // null)}}}' >>"$evidence/daemon.log"
  if jq -e '.malformedActivity' "$plan" >/dev/null; then printf '{bad}\n{' >>"$evidence/daemon.log"; fi
}
begin_turn_and_await_its_record() {
  local start="\"type\":\"agent_start\",\"turn\":\"$BASHPID-$EPOCHREALTIME\""
  : >"$run/fake-omp.streaming"
  echo "{$start}"
  until grep -qF "$start" "$run/rpc-events.jsonl" || ! kill -0 $$ 2>/dev/null; do sleep 0.02; done
}
turn() {
  begin_turn_and_await_its_record
  sleep "$(jq -r '.turnSeconds // 0.2' "$plan")"
  report 0
  rm -f "$run/fake-omp.streaming"
  echo '{"type":"agent_end"}'
}
notice() {
  local acts ends i=0
  acts=$(jq -r '.notice.acts // -1' "$plan") ends=$(jq -r '.notice.ends // "abort"' "$plan")
  begin_turn_and_await_its_record
  while { [ "$ends" = abort ] || [ "$i" -lt "$ends" ]; } && [ ! -e "$run/fake-omp.aborted" ] && kill -0 $$ 2>/dev/null; do
    [ "$i" != "$acts" ] || : >"$run/acts-made"
    sleep 0.1
    i=$((i + 1))
  done
  report 0
  rm -f "$run/fake-omp.streaming"
  echo '{"type":"agent_end"}'
}
wake_turn() {
  printf '{"woke":1}\n' >>"$ENVOY_CARD_WAKE_RECORD_FILE"
  begin_turn_and_await_its_record
  echo '{"type":"message_end","message":{"role":"custom","customType":"envoy-message","content":"1 Envoy message above arrived with no turn to read it: read it and act on it.","details":{"localNotice":true}}}'
  sleep 0.2
  rm -f "$run/fake-omp.streaming"
  echo '{"type":"agent_end"}'
}
(sleep 0.5 &&
  { ! jq -e '.notice.held' "$plan" >/dev/null || : >"$run/hold"; } &&
  { jq -e '.omitReady' "$plan" >/dev/null ||
    jq -cn --arg at "$(now)" '{at: $at, path: "/legion/v1/claims/ready", status: 204}' >>"$evidence/daemon.log"; } &&
  printf . >>"$run/rpc.wake" &&
  if jq -e '.controller.card' "$plan" >/dev/null; then
    sleep 0.3
    echo '{"type":"message_end","message":{"role":"custom","customType":"envoy-message","details":{"envoyCard":"kept-tick","handOver":"startup","wake":"startup"}}}'
  fi &&
  if jq -e .notice "$plan" >/dev/null; then notice; fi) &
turn_before_prompt_reply=$(jq -r '.turnBeforePromptReply // false' "$plan")
while IFS= read -r line; do
  id=$(jq -r .id <<<"$line")
  case $(jq -r .type <<<"$line") in
  prompt)
    if [ -e "$run/fake-omp.streaming" ]; then
      jq -cn --arg id "$id" '{type: "response", id: $id, command: "prompt", success: false}'
    else
      if [ "$turn_before_prompt_reply" = true ]; then
        turn
        jq -cn --arg id "$id" '{type: "response", id: $id, command: "prompt", success: true}'
      else
        jq -cn --arg id "$id" '{type: "response", id: $id, command: "prompt", success: true}'
        if jq -e .controller "$plan" >/dev/null; then { turn && wake_turn; } & else turn & fi
      fi
    fi
    ;;
  get_state)
    streaming=false
    [ ! -e "$run/fake-omp.streaming" ] && [ ! -e "$run/hold" ] || streaming=true
    jq -cn --arg id "$id" --argjson s "$streaming" '{type: "response", id: $id, command: "get_state", success: true, data: {isStreaming: $s}}'
    ;;
  abort)
    [ ! -e "$run/fake-omp.streaming" ] || : >"$run/fake-omp.aborted"
    jq -cn --arg id "$id" '{type: "response", id: $id, command: "abort", success: true}'
    ;;
  esac
done
if jq -e .malformedOnExit "$plan" >/dev/null; then
  echo '{'
fi
exit "$(jq -r '.exitStatus // 0' "$plan")"
`;

interface FakeOmpPlan {
  reports?: { running: boolean; next?: string }[];
  turnSeconds?: number;
  turnBeforePromptReply?: boolean;
  malformedOnExit?: boolean;
  malformedActivity?: boolean;
  reminders?: number;
  omitReady?: boolean;
  exitStatus?: number;
  notice?: { acts?: number; ends?: number; held?: boolean };
  controller?: { card: boolean };
}

let fakeOmpRelease: FakeRelease | undefined;

const realJq = hostTool("jq");
const paneTools = hostToolsBin("rig-pane-tools", { jq: realJq });

function rpcRun(
  name: string,
  plan: FakeOmpPlan,
  starts: string[],
  pane: { bin?: string; lines?: string[]; model?: string },
  {
    thens = [],
    check,
    bound = row.secondsLeft(),
    poll = 0.3,
    sessions,
    notice,
    env = {},
    start,
    afterReady = [],
    endsAtAbort = false,
  }: {
    thens?: string[];
    check?: string;
    bound?: number;
    poll?: number;
    sessions?: string;
    notice?: string;
    env?: Record<string, string>;
    start?: string;
    afterReady?: string[];
    endsAtAbort?: boolean;
  } = {}
) {
  const panePath = pane.bin === undefined ? callerPath : `${pane.bin}:${callerPath}`;
  fakeOmpRelease ??= fakeRelease(FAKE_OMP, "1.2.3-4");
  const R = freshDir(name);
  const bin = path.join(R, "omp-install/bin");
  mkdirSync(bin, { recursive: true });
  writeFileSync(path.join(bin, "omp"), FAKE_OMP, { mode: 0o755 });
  const evidence = freshDir("rpc-evidence");
  mkdirSync(path.join(evidence, "logs"));
  for (const dir of ["sessions", "cwd"]) mkdirSync(path.join(R, dir));
  if (pane.model) {
    const agent = path.join(R, "home/.omp/profiles/network-probe/agent");
    mkdirSync(agent, { recursive: true });
    writeFileSync(
      path.join(agent, "models.yml"),
      JSON.stringify({ providers: { standin: { baseUrl: pane.model } } })
    );
  }
  writeFileSync(path.join(R, "plan.json"), JSON.stringify(plan));
  writeFileSync(path.join(R, "system-prompt.md"), "the label's system prompt\n");
  writeFileSync(
    path.join(R, "pane.env"),
    [
      `HOME=${R}`,
      `PATH=${paneTools}:${panePath}`,
      `SKILL_SCENARIO_RUN=${R}`,
      `FAKE_OMP_PLAN=${path.join(R, "plan.json")}`,
      `FAKE_OMP_EVIDENCE=${evidence}`,
      ...(pane.lines ?? []),
      ...(start === undefined ? [] : [`ENVOY_CARD_WAKE_RECORD_FILE=${R}/card-wake.jsonl`]),
      "",
    ].join("\n")
  );
  if (start !== undefined) writeFileSync(path.join(R, "start.txt"), start);
  const files = (kind: string, texts: string[]) =>
    texts.map((text, i) => {
      const file = path.join(R, `${kind}-${i + 1}.txt`);
      writeFileSync(file, text);
      return file;
    });
  const script = [
    `root=$1 R=$2 evidence=${JSON.stringify(evidence)} work=$2/work timeout_hook=`,
    defs("fail", "note"),
    '. "$root/scripts/e2e/lib/rig.sh"',
    defs("pinned_omp", "pinned_omp_sha256", "rig_omp"),
    `. ${JSON.stringify(path.join(scenarios, "rpc.sh"))}`,
    ...(pane.model
      ? [
          defs("pid_view", "view_bind", "launch_network"),
          "here=$root/packages/pi-legion/scripts/skill-scenarios profile=network-probe P=$R/profile",
        ]
      : ['rpc_network() { : >"$R/rpc-view"; }']),
    `rpc_poll=${poll} omp_pid='' rpc_fd='' pin=${fakeOmpRelease.pin} pin_sha256=${fakeOmpRelease.digest}`,
    ...(check === undefined ? [] : [`rpc_part_done=(${check})`]),
    ...(sessions === undefined ? [] : [`rpc_sessions=${JSON.stringify(sessions)}`]),
    ...(notice === undefined ? [] : [`rpc_notice_publish=(bash -c ${JSON.stringify(notice)})`]),
    ...(start === undefined
      ? []
      : [
          "rpc_reports_activity=0 rpc_controller_start=$R/start.txt rpc_card_wakes=$R/card-wake.jsonl",
        ]),
    "rpc_fixture_cleanup() {",
    '  [ -z "$rpc_notice_pid" ] || { stop_tree "$rpc_notice_pid" || true; wait "$rpc_notice_pid" 2>/dev/null || true; }',
    '  [ -z "$omp_pid" ] || { stop_tree "$omp_pid" || true; wait "$omp_pid" 2>/dev/null || true; }',
    "}",
    "trap rpc_fixture_cleanup EXIT",
    ...(afterReady.length === 0
      ? []
      : [
          "ready_definition=$(declare -f rpc_ready)",
          `eval "\${ready_definition/rpc_ready/rpc_fixture_ready}"`,
          "rpc_ready() {",
          '  rpc_fixture_ready || return "$?"',
          ...afterReady,
          "}",
        ]),
    ...(endsAtAbort
      ? [
          "until_definition=$(declare -f rpc_until)",
          `eval "\${until_definition/rpc_until/rpc_clock_until}"`,
          "rpc_until() {",
          `  [ "$1" != "$end_ms" ] || ! grep -qs '"type":"abort"' "$R/rpc-sent.jsonl" || return 1`,
          '  rpc_clock_until "$1"',
          "}",
        ]
      : []),
    "bound=$3",
    "shift 3",
    'launch_rpc "$bound" "$@"',
  ].join("\n");
  const result = childSpawn(
    { part: "rig.sh launch_rpc", boundMs: ROW_LIMIT_MS },
    [
      "bash",
      "-c",
      `${bunBinLine()}\n${script}`,
      "-",
      root,
      R,
      String(bound),
      ...files("start", starts),
      "--",
      ...files("then", thens),
    ],
    {
      LEGION_PROOF_DEADLINE_MS: String(
        Date.now() + (plan.omitReady ? NEVER_READY_MS : row.secondsLeft() * 1000)
      ),
      SKILL_SCENARIOS_OMP: path.join(bin, "omp"),
      SKILL_SCENARIOS_OMP_RELEASES: fakeOmpRelease.base,
      ...(pane.bin === undefined ? {} : { PATH: panePath }),
      ...env,
    }
  );
  return {
    code: result.exitCode,
    stderr: result.stderr.toString(),
    R,
    evidence,
    out:
      existsSync(path.join(R, "out.txt")) && statSync(path.join(R, "out.txt")).isFile()
        ? readFileSync(path.join(R, "out.txt"), "utf8")
        : "",
  };
}

function recordRpcRefusal(run: { R: string; stderr: string; code: number }) {
  const launcher = freshDir("rpc-refusal-replay");
  writeFileSync(path.join(launcher, "stderr"), run.stderr);
  writeFileSync(
    path.join(launcher, "rig.sh"),
    `cat ${JSON.stringify(path.join(launcher, "stderr"))} >&2\nexit ${run.code}\n`
  );
  const name = "controller-p0-case-label-1";
  const recorded = bash(
    [
      "work=$1 maps=$1/refusal-map here=$2 start=0 scored_index=0",
      defs("scored_rig_error", "scored_attempt"),
      'mkdir -p "$maps/runs"',
      `ln -s "$work" "$maps/runs/${name}"`,
      "case_var=SKILL_SCENARIOS_FAMILY gateway_429=no",
      "store_scored_run() { :; }",
      "scored_attempt controller-p0 label case 1",
    ].join("\n"),
    [run.R, launcher]
  );
  if (recorded.code !== 0)
    throw new Error(`could not record the launch refusal: ${recorded.stderr}`);
  return {
    recorded: readFileSync(path.join(run.R, "rig-error.txt"), "utf8"),
    row: JSON.parse(readFileSync(path.join(run.R, "row.json"), "utf8")) as {
      outcome: string;
      error: string;
    },
  };
}

function framedRpcRun({
  events = "",
  daemon,
  wakes,
  response = "",
  script,
}: {
  events?: string;
  daemon?: string;
  wakes?: string;
  response?: string;
  script: string;
}) {
  const R = freshDir("rpc-framing");
  const evidence = freshDir("rpc-framing-evidence");
  writeFileSync(path.join(R, "rpc-events.jsonl"), events);
  writeFileSync(path.join(R, "rpc-sent.jsonl"), "");
  writeFileSync(path.join(R, "out.txt"), "");
  if (daemon !== undefined) writeFileSync(path.join(evidence, "daemon.log"), daemon);
  if (wakes !== undefined) writeFileSync(path.join(R, "card-wake.jsonl"), wakes);
  const run = bash(
    [
      "R=$1 evidence=$2 root=$3",
      defs("fail"),
      '. "$3/scripts/e2e/lib/rig.sh"',
      `. ${JSON.stringify(path.join(scenarios, "rpc.sh"))}`,
      "rpc_reports_activity=0 rpc_card_wakes=$R/card-wake.jsonl",
      'mkfifo "$R/commands" "$R/answers" "$R/wakes" "$R/append-go" "$R/append-done"',
      'exec {rpc_fd}<>"$R/commands" {rpc_answered}<>"$R/answers" {rpc_wake}<>"$R/wakes"',
      'exec {append_go}<>"$R/append-go" {append_done}<>"$R/append-done"',
      "rpc_ended='' writer_pid=''",
      'gate_append() { printf . >&"$append_go"; read -r -N 1 -u "$append_done" _; }',
      "(",
      "  trap - EXIT",
      '  while IFS= read -r -u "$rpc_fd" command; do',
      `    id=\${command#*'"id":"'}; id=\${id%%'"'*}`,
      response,
      '    jq -cn --arg id "$id" \'{got: {type: "response", id: $id, success: true, data: {isStreaming: false}}}\' >>"$R/rpc-events.jsonl"',
      '    printf . >&"$rpc_answered"',
      "  done",
      ") &",
      "omp_pid=$!",
      'trap \'[ -z "$omp_pid" ] || { kill "$omp_pid" 2>/dev/null; wait "$omp_pid" 2>/dev/null; }; [ -z "$writer_pid" ] || { kill "$writer_pid" 2>/dev/null; wait "$writer_pid" 2>/dev/null; }; :\' EXIT',
      script,
    ].join("\n"),
    [R, evidence, root]
  );
  return { ...run, R, evidence };
}

function gatedAppends(file: string, chunks: string[]): string {
  return [
    "(",
    "trap - EXIT",
    ...chunks.flatMap((chunk) => [
      'read -r -N 1 -u "$append_go" _',
      `printf %s '${chunk.replaceAll("'", "'\\''")}' >>"${file}"`,
      'printf . >&"$append_done"',
    ]),
    ") &",
    "writer_pid=$!",
  ].join("\n");
}

function appendingJq(name: string, afterRead: string[]): string {
  const bin = freshDir(name);
  writeFileSync(
    path.join(bin, "jq"),
    [
      "#!/usr/bin/env bash",
      `answer=$(${JSON.stringify(realJq)} "$@"); status=$?`,
      'for arg in "$@"; do',
      '  if [ "$arg" = "$RPC_EVENTS" ] && [ ! -e "$RPC_APPENDED" ]; then',
      ...afterRead.map((line) => `    ${line}`),
      '    : >"$RPC_APPENDED"',
      "  fi",
      "done",
      'printf "%s\\n" "$answer"',
      'exit "$status"',
      "",
    ].join("\n"),
    { mode: 0o755 }
  );
  return bin;
}

const endedFrames =
  '{"ms":10,"got":{"type":"agent_start"}}\n{"ms":20,"got":{"type":"agent_end"}}\n';
const idleActivity =
  '{"at":"2026-01-01T00:00:00Z","path":"/legion/v1/claims/activity","body":{"backgroundWork":{"running":false},"phase":{"nextReminderAt":null}}}\n';
const heldFrame = '{"got":{"type":"message_end","message":{"details":{"handOver":"startup"}}}}\n';

describe("RPC completed records", () => {
  for (const continuation of ["willContinue", "awaitingAsyncWork"] as const) {
    test(`a gated partial turn stays pending until its newline exposes ${continuation}, before a clean turn settles`, () => {
      const run = framedRpcRun({
        events: endedFrames,
        script: [
          gatedAppends("$R/rpc-events.jsonl", [
            '{"ms":30,"got":{"type":"agent_start"}}\n{"ms":40,"got":{"type":"agent_end",',
            `"${continuation}":true}}`,
            "\n",
            '{"ms":41,"got":{"type":"agent_start"}}\n{"ms":42,"got":{"type":"agent_end"}}\n',
          ]),
          "gate_append",
          "status=0; rpc_settled 1 || status=$?; echo partial=$status",
          "gate_append",
          "status=0; rpc_settled 1 || status=$?; echo no_newline=$status",
          "gate_append",
          "status=0; rpc_settled 1 || status=$?; echo continuation=$status",
          "gate_append",
          "status=0; rpc_settled 1 || status=$?; echo clean=$status",
        ].join("\n"),
      });
      expect({ code: run.code, stdout: run.stdout, stderr: run.stderr }).toEqual({
        code: 0,
        stdout: "partial=3\nno_newline=3\ncontinuation=1\nclean=0\n",
        stderr: "",
      });
    });
  }

  test("rpc_wait does not settle from idle activity before a gated running report and its later idle report finish", () => {
    const run = framedRpcRun({
      events: endedFrames,
      daemon: idleActivity,
      script: [
        "rpc_reports_activity=1",
        gatedAppends("$evidence/daemon.log", [
          '{"at":"2026-01-01T00:00:01Z","path":"/legion/v1/claims/activity","body":{"backgroundWork":{"running":',
          'true},"phase":{"nextReminderAt":null}}}\n',
          idleActivity,
        ]),
        "gate_append",
        "rests=0",
        "rpc_rest() { rests=$((rests + 1)); gate_append; }",
        'read -r _ now_ms <<<"$(rpc_now)"',
        `status=0; rpc_wait 1 "$((now_ms + ${row.secondsLeft() * 1000}))" || status=$?`,
        'printf "wait=%s rests=%s\\n" "$status" "$rests"',
      ].join("\n"),
    });
    expect({ code: run.code, stdout: run.stdout, stderr: run.stderr }).toEqual({
      code: 0,
      stdout: "wait=0 rests=2\n",
      stderr: "",
    });
  });

  test("rpc_wait does not settle after an ended turn while the session answers that it still streams", () => {
    const run = framedRpcRun({
      events: endedFrames,
      response: [
        'if [ ! -e "$R/streamed" ]; then',
        '  : >"$R/streamed"',
        '  jq -cn --arg id "$id" \'{got: {type: "response", id: $id, success: true, data: {isStreaming: true}}}\' >>"$R/rpc-events.jsonl"',
        '  printf . >&"$rpc_answered"',
        "  continue",
        "fi",
      ].join("\n"),
      script: [
        "rested=no",
        "rpc_rest() { rested=yes; }",
        'read -r _ now_ms <<<"$(rpc_now)"',
        `status=0; rpc_wait 1 "$((now_ms + ${row.secondsLeft() * 1000}))" || status=$?`,
        'printf "wait=%s rested=%s\\n" "$status" "$rested"',
      ].join("\n"),
    });
    expect({ code: run.code, stdout: run.stdout, stderr: run.stderr }).toEqual({
      code: 0,
      stdout: "wait=0 rested=yes\n",
      stderr: "",
    });
  });

  test("ready, held-card and response callers use completed matches with unrelated partial tails and no later matching wake", () => {
    const run = framedRpcRun({
      events: heldFrame + "{",
      daemon: '{"path":"/legion/v1/claims/ready","status":204}\n{',
      response: [
        'printf "}\\n" >>"$R/rpc-events.jsonl"',
        'jq -cn --arg id "$id" \'{got: {type: "response", id: $id, success: true}}\' >>"$R/rpc-events.jsonl"',
        'printf "{" >>"$R/rpc-events.jsonl"',
        'printf . >&"$rpc_answered"',
        "continue",
      ].join("\n"),
      script: [
        `read -r _ now_ms <<<"$(rpc_now)"; LEGION_PROOF_DEADLINE_MS=$((now_ms + ${row.secondsLeft() * 1000}))`,
        "rpc_ready || exit $?",
        'printf start >"$R/start.txt"',
        'rpc_start_controller "$R/start.txt" "$LEGION_PROOF_DEADLINE_MS" || exit $?',
        "echo started",
      ].join("\n"),
    });
    expect({ code: run.code, stdout: run.stdout, stderr: run.stderr }).toEqual({
      code: 0,
      stdout: "started\n",
      stderr: "",
    });
    const sent = readFileSync(path.join(run.R, "rpc-sent.jsonl"), "utf8")
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line) as { sent: { type: string; message: string } });
    expect(sent.map(({ sent }) => sent)).toEqual([
      expect.objectContaining({ type: "prompt", message: "start" }),
    ]);
  });

  test("rpc_answer keeps the last same-id response among all completed rows before a partial tail", () => {
    const run = framedRpcRun({
      events:
        '{"got":{"type":"response","id":"same","success":true,"data":{"isStreaming":true}}}\n' +
        '{"got":{"type":"response","id":"same","success":false,"data":{"isStreaming":false}}}\n{',
      script: [
        "prompt_ok=$(rpc_answer same success) || exit $?",
        "state=$(rpc_answer same data.isStreaming) || exit $?",
        'printf "prompt=%s state=%s\\n" "$prompt_ok" "$state"',
      ].join("\n"),
    });
    expect({ code: run.code, stdout: run.stdout, stderr: run.stderr }).toEqual({
      code: 0,
      stdout: "prompt=false state=false\n",
      stderr: "",
    });
  });

  test("a completed woke match can settle with an unrelated partial card record", () => {
    const run = framedRpcRun({
      events:
        endedFrames +
        '{"ms":30,"got":{"type":"message_end","message":{"customType":"envoy-message","content":"1 Envoy message above arrived with no turn to read it: read it and act on it."}}}\n' +
        '{"ms":31,"got":{"type":"agent_start"}}\n{"ms":40,"got":{"type":"agent_end"}}\n',
      wakes: '{"woke":1}\n{',
      script:
        "rpc_controller_start=start; status=0; rpc_settled 1 || status=$?; echo settled=$status",
    });
    expect({ code: run.code, stdout: run.stdout, stderr: run.stderr }).toEqual({
      code: 0,
      stdout: "settled=0\n",
      stderr: "",
    });
  });

  test("completed malformed rows stay fatal through conditional callers, after matches and before a partial suffix", () => {
    for (const [name, options, caller] of [
      ["bound", { events: endedFrames + "{bad}\n{" }, "rpc_bound 30 1"],
      [
        "turn",
        { events: endedFrames + "{bad}\n{" },
        'read -r _ now_ms <<<"$(rpc_now)"; rpc_wait 1 "$((now_ms + 30000))"',
      ],
      [
        "activity",
        { events: endedFrames, daemon: idleActivity + "{bad}\n{" },
        'rpc_reports_activity=1; rpc_part_done=(printf \'{"writes":7}\'); read -r _ now_ms <<<"$(rpc_now)"; rpc_part 1 "$((now_ms + 30000))"',
      ],
      [
        "held",
        { events: heldFrame + "{bad}\n{" },
        'printf start >"$R/start.txt"; read -r _ now_ms <<<"$(rpc_now)"; rpc_start_controller "$R/start.txt" "$((now_ms + 30000))"',
      ],
      [
        "woke",
        { events: endedFrames, wakes: '{"woke":1}\n{bad}\n{' },
        "rpc_controller_start=start; rpc_settled 1",
      ],
      [
        "ready",
        { daemon: '{"path":"/legion/v1/claims/ready","status":204}\n{bad}\n{' },
        'read -r _ now_ms <<<"$(rpc_now)"; LEGION_PROOF_DEADLINE_MS=$((now_ms + 30000)); rpc_ready',
      ],
      [
        "answer",
        {
          events: '{"got":{"type":"response","id":"prior","data":{"isStreaming":false}}}\n{bad}\n{',
        },
        "state=$(rpc_state)",
      ],
    ] as const) {
      const run = framedRpcRun({
        ...options,
        script: `status=0; { ${caller}; } || status=$?; echo status=$status`,
      });
      expect({ name, code: run.code, stdout: run.stdout }).toEqual({
        name,
        code: 0,
        stdout: "status=2\n",
      });
      expect(run.stderr).toContain("could not read completed records from");
      const sent = readFileSync(path.join(run.R, "rpc-sent.jsonl"), "utf8");
      expect(sent).not.toContain('"type":"abort"');
      expect(sent).not.toContain('"type":"prompt"');
    }
  });

  test("prompt and controller-start command substitutions propagate completed-record errors", () => {
    const bin = appendingJq("rpc-response-error-bin", [
      'printf "{bad}\\n{" >>"$RPC_EVENTS"',
      'printf . >&"$RPC_ANSWERED"',
    ]);
    for (const caller of [
      'read -r _ now_ms <<<"$(rpc_now)"; rpc_prompt "$R/start.txt" "$((now_ms + 30000))"',
      'read -r _ now_ms <<<"$(rpc_now)"; rpc_start_controller "$R/start.txt" "$((now_ms + 30000))"',
    ]) {
      const run = framedRpcRun({
        events: heldFrame,
        response: "continue",
        script: [
          'printf start >"$R/start.txt"',
          `export PATH=${JSON.stringify(bin)}:$PATH RPC_EVENTS=$R/rpc-events.jsonl RPC_APPENDED=$R/appended RPC_ANSWERED=$rpc_answered`,
          `status=0; { ${caller}; } || status=$?; echo status=$status`,
        ].join("\n"),
      });
      expect({ code: run.code, stdout: run.stdout }).toEqual({
        code: 0,
        stdout: "status=2\n",
      });
      expect(run.stderr).toContain("could not read completed records from");
    }
  });

  for (const failure of ["command descriptor", "sent evidence"] as const) {
    test(`RPC ${failure} write failures stay fatal through state, startup, prompt and abort-part callers`, () => {
      for (const [name, caller] of [
        ["state", "state=$(rpc_state)"],
        ["settlement", "rpc_settled 1"],
        ["startup", 'rpc_start_controller "$R/start.txt" 1700000030000'],
        ["prompt", 'rpc_prompt "$R/start.txt" 1700000030000'],
        ["abort", "rpc_abort"],
        ["part", "rpc_part_done=(printf '{\"writes\":7}'); rpc_part 1 1700000000000"],
      ] as const) {
        const run = framedRpcRun({
          events:
            heldFrame +
            (name === "part" ? '{"ms":10,"got":{"type":"agent_start"}}\n' : endedFrames) +
            '{"got":{"type":"response","id":"state-1700000000000000","data":{"isStreaming":false}}}\n' +
            '{"got":{"type":"response","id":"prompt-1700000000000000","success":true}}\n',
          response: [
            'if [ "$id" = drain-end ]; then',
            '  printf . >&"$append_done"',
            "  break",
            "fi",
            'printf "%s\\n" "$command" >>"$R/accepted.jsonl"',
            "continue",
          ].join("\n"),
          script: [
            "unset EPOCHREALTIME; EPOCHREALTIME=1700000000.000000",
            'printf start >"$R/start.txt"',
            ...(failure === "command descriptor"
              ? ["exec {rpc_fd}>&-", 'exec {rpc_fd}<"$R/commands"']
              : ['mv "$R/rpc-sent.jsonl" "$R/sent-before.jsonl"', 'mkdir "$R/rpc-sent.jsonl"']),
            `status=0; { ${caller}; } || status=$?`,
            'printf "status=%s\\n" "$status"',
            '[ "$status" != 0 ] || echo exit=0 >>"$R/out.txt"',
            'printf \'{"type":"drain","id":"drain-end"}\\n\' >"$R/commands"',
            'read -r -N 1 -u "$append_done" _',
            'wait "$omp_pid"; omp_pid=""',
          ].join("\n"),
        });
        expect({ name, code: run.code, stdout: run.stdout }).toEqual({
          name,
          code: 0,
          stdout: "status=2\n",
        });
        expect(run.stderr).toContain(
          failure === "command descriptor"
            ? "could not write RPC command"
            : `could not append ${run.R}/rpc-sent.jsonl`
        );
        expect(readFileSync(path.join(run.R, "out.txt"), "utf8")).toBe("");
        if (failure === "command descriptor") {
          expect(readFileSync(path.join(run.R, "rpc-sent.jsonl"), "utf8")).toBe("");
          expect(existsSync(path.join(run.R, "accepted.jsonl"))).toBe(false);
        } else {
          expect(readFileSync(path.join(run.R, "sent-before.jsonl"), "utf8")).toBe("");
          const accepted = readFileSync(path.join(run.R, "accepted.jsonl"), "utf8")
            .trim()
            .split("\n")
            .map((line) => JSON.parse(line) as { type: string });
          expect(accepted.map(({ type }) => type)).toEqual([
            name === "part" || name === "abort"
              ? "abort"
              : name === "state" || name === "settlement"
                ? "get_state"
                : "prompt",
          ]);
        }
      }
    });
  }

  test("rpc_bound refuses failed held and out writes before final merging or a clean marker", () => {
    for (const file of ["held.txt", "out.txt"]) {
      const run = framedRpcRun({
        events: '{"ms":10,"got":{"type":"agent_start"}}\n',
        script: [
          ...(file === "out.txt" ? ['rm "$R/out.txt"'] : []),
          `mkdir "$R/${file}"`,
          "status=0; rpc_bound 30 1 || status=$?; echo status=$status",
          '[ "$status" != 0 ] || echo exit=0 >"$R/clean.txt"',
        ].join("\n"),
      });
      expect({ file, code: run.code, stdout: run.stdout }).toEqual({
        file,
        code: 0,
        stdout: "status=2\n",
      });
      expect(run.stderr).toContain(
        `could not ${file === "held.txt" ? "write" : "append"} ${run.R}/${file}`
      );
      expect(existsSync(path.join(run.R, "rpc.jsonl"))).toBe(false);
      expect(existsSync(path.join(run.R, "clean.txt"))).toBe(false);
      if (file === "held.txt") expect(readFileSync(path.join(run.R, "out.txt"), "utf8")).toBe("");
    }
  });

  test("rpc_bound propagates a final merge failure through its conditional caller without a clean marker", () => {
    const run = framedRpcRun({
      events: '{"ms":10,"got":{"type":"agent_start"}}\n',
      script: [
        'printf "{}" >"$R/rpc-sent.jsonl"',
        "status=0; rpc_bound 30 1 || status=$?; echo status=$status",
        '[ "$status" != 0 ] || echo exit=0 >>"$R/out.txt"',
      ].join("\n"),
    });
    expect({ code: run.code, stdout: run.stdout }).toEqual({
      code: 0,
      stdout: "status=2\n",
    });
    expect(run.stderr).toContain(`could not merge ${run.R}/rpc-sent.jsonl`);
    expect(readFileSync(path.join(run.R, "out.txt"), "utf8")).toBe("exit=bound\n");
  });

  test("optional daemon and card evidence behind a nonsearchable ancestor is fatal under a non-root identity", () => {
    const run = framedRpcRun({
      events: endedFrames,
      script: [
        'chmod 755 "$R"; chmod 644 "$R/rpc-events.jsonl"',
        'mkdir -p "$R/denied/card" "$R/denied/daemon"',
        'printf \'{"woke":1}\\n\' >"$R/denied/card/card-wake.jsonl"',
        'printf \'{"path":"/legion/v1/claims/ready","status":204}\\n\' >"$R/denied/daemon/daemon.log"',
        'chmod 600 "$R/denied"',
        'cd "$R"',
        'RPC_PERMISSION_SCRIPT="$(declare -p rpc_framing rpc_ms); $(declare -f)"',
        `RPC_PERMISSION_SCRIPT+='
test "$EUID" != 0 || exit 9
echo nonroot
R=.
test -x . || exit 10
prefix=$(rpc_turn 1) || exit 11
test "$prefix" = "ended 20 10 false" || exit 12
echo prefix-readable
R=. rpc_card_wakes=denied/card/card-wake.jsonl evidence=denied/daemon rpc_reports_activity=1
status=0; rpc_woke || status=$?; echo woke=$status
status=0; rpc_claim_ready || status=$?; echo ready=$status
status=0; activity=$(rpc_activity 1) || status=$?; echo activity=$status
rpc_controller_start=start
status=0; rpc_settled 1 || status=$?; echo settled=$status
rpc_controller_start=""
status=0; rpc_bound 30 1 || status=$?; echo bound=$status
'`,
        "export RPC_PERMISSION_SCRIPT",
        "status=0",
        'if [ "$EUID" = 0 ]; then',
        `  "$bun_bin" -e 'process.setgroups([]); process.setgid(65534); process.setuid(65534); const child = Bun.spawnSync(["/bin/bash", "-c", process.env.RPC_PERMISSION_SCRIPT], { stdout: "inherit", stderr: "inherit" }); process.exit(child.exitCode);' || status=$?`,
        'else "$BASH" -c "$RPC_PERMISSION_SCRIPT" || status=$?; fi',
        'chmod 700 denied; exit "$status"',
      ].join("\n"),
    });
    expect({ code: run.code, stdout: run.stdout }).toEqual({
      code: 0,
      stdout: "nonroot\nprefix-readable\nwoke=2\nready=2\nactivity=2\nsettled=2\nbound=2\n",
    });
    expect(run.stderr).toContain(
      "could not read completed records from denied/card/card-wake.jsonl"
    );
    expect(run.stderr).toContain("could not read completed records from denied/daemon/daemon.log");
    expect(readFileSync(path.join(run.R, "rpc-sent.jsonl"), "utf8")).toBe("");
    expect(readFileSync(path.join(run.R, "out.txt"), "utf8")).toBe("");
  });

  test("dangling optional evidence symlinks are fatal rather than absent in predicates and bound diagnostics", () => {
    const run = framedRpcRun({
      events: endedFrames,
      script: [
        'ln -s "$R/missing" "$rpc_card_wakes"',
        'ln -s "$evidence/missing" "$evidence/daemon.log"',
        "status=0; rpc_woke || status=$?; echo woke=$status",
        "status=0; rpc_claim_ready || status=$?; echo ready=$status",
        "rpc_reports_activity=1",
        "status=0; rpc_bound 30 1 || status=$?; echo bound=$status",
      ].join("\n"),
    });
    expect({ code: run.code, stdout: run.stdout }).toEqual({
      code: 0,
      stdout: "woke=2\nready=2\nbound=2\n",
    });
    expect(run.stderr).toContain(`could not read completed records from ${run.R}/card-wake.jsonl`);
    expect(run.stderr).toContain(
      `could not read completed records from ${run.evidence}/daemon.log`
    );
    expect(existsSync(path.join(run.R, "held.txt"))).toBe(false);
    expect(readFileSync(path.join(run.R, "out.txt"), "utf8")).toBe("");
  });

  test("missing initialized RPC evidence and unreadable existing daemon or card evidence are fatal, not pending", () => {
    for (const [name, prepare, caller] of [
      [
        "RPC",
        'rm "$R/rpc-events.jsonl"',
        'read -r _ now_ms <<<"$(rpc_now)"; rpc_wait 1 "$((now_ms + 30000))"',
      ],
      [
        "daemon",
        'mkdir "$evidence/daemon.log"',
        'read -r _ now_ms <<<"$(rpc_now)"; LEGION_PROOF_DEADLINE_MS=$((now_ms + 30000)); rpc_ready',
      ],
      ["card", 'mkdir "$rpc_card_wakes"', "rpc_controller_start=start; rpc_settled 1"],
    ] as const) {
      const run = framedRpcRun({
        events: endedFrames,
        script: `${prepare}\nstatus=0; { ${caller}; } || status=$?; echo status=$status`,
      });
      expect({ name, code: run.code, stdout: run.stdout }).toEqual({
        name,
        code: 0,
        stdout: "status=2\n",
      });
      expect(run.stderr).toContain("could not read completed records from");
    }
  });

  test("not-yet-created daemon and card evidence stays pending without an I/O refusal", () => {
    const run = framedRpcRun({
      events: endedFrames,
      script: [
        "rpc_reports_activity=1",
        "status=0; rpc_settled 1 || status=$?; echo activity=$status",
        "status=0; rpc_claim_ready || status=$?; echo ready=$status",
        "rpc_controller_start=start",
        "status=0; rpc_settled 1 || status=$?; echo woke=$status",
        "rpc_controller_start=''",
        "status=0; rpc_bound 30 1 || status=$?; echo bound=$status",
      ].join("\n"),
    });
    expect({ code: run.code, stdout: run.stdout, stderr: run.stderr }).toEqual({
      code: 0,
      stdout: "activity=3\nready=1\nwoke=3\nbound=0\n",
      stderr: "",
    });
  });

  test("rpc_part records completed acts but sends no abort while a gated latest turn is unfinished", () => {
    const run = framedRpcRun({
      events: endedFrames + '{"ms":30,"got":{"type":"agent_end"',
      script: [
        gatedAppends("$R/rpc-events.jsonl", ["}}\n"]),
        "rpc_part_done=(printf '{\"writes\":7}')",
        "rests=0",
        'rpc_rest() { rests=$((rests + 1)); test ! -s "$R/rpc-sent.jsonl" || exit 9; gate_append; }',
        'read -r _ now_ms <<<"$(rpc_now)"',
        `status=0; rpc_part 1 "$((now_ms + ${row.secondsLeft() * 1000}))" || status=$?`,
        'printf "part=%s rests=%s\\n" "$status" "$rests"',
      ].join("\n"),
    });
    expect({ code: run.code, stdout: run.stdout, stderr: run.stderr }).toEqual({
      code: 0,
      stdout: "part=0 rests=1\n",
      stderr: "",
    });
    expect(readFileSync(path.join(run.R, "part-end.json"), "utf8")).toBe('{"writes":7}\n');
    expect(readFileSync(path.join(run.R, "rpc-sent.jsonl"), "utf8")).not.toContain(
      '"type":"abort"'
    );
  });

  test("rpc_bound names unfinished turn or activity evidence from its snapshot before final merging", () => {
    const bin = appendingJq("rpc-bound-gate-bin", [
      'printf . >&"$RPC_APPEND_GO"',
      'read -r -N 1 -u "$RPC_APPEND_DONE" _',
    ]);
    for (const source of ["turn", "activity"] as const) {
      const run = framedRpcRun({
        events: endedFrames + (source === "turn" ? '{"got":{}' : ""),
        ...(source === "activity" ? { daemon: idleActivity + '{"path":"other"' } : {}),
        script: [
          ...(source === "activity" ? ["rpc_reports_activity=1"] : []),
          gatedAppends(source === "turn" ? "$R/rpc-events.jsonl" : "$evidence/daemon.log", ["}\n"]),
          `export PATH=${JSON.stringify(bin)}:$PATH RPC_APPENDED=$R/released`,
          `export RPC_EVENTS=${source === "turn" ? "$R/rpc-events.jsonl" : "$evidence/daemon.log"}`,
          "export RPC_APPEND_GO=$append_go RPC_APPEND_DONE=$append_done",
          "rpc_bound 30 1 || exit $?",
          'cat "$R/held.txt" "$R/out.txt"',
        ].join("\n"),
      });
      const file = source === "turn" ? `${run.R}/rpc-events.jsonl` : `${run.evidence}/daemon.log`;
      expect({ source, code: run.code, stdout: run.stdout, stderr: run.stderr }).toEqual({
        source,
        code: 0,
        stdout: `the run did not end within 30 seconds: unfinished evidence in ${file}\nexit=bound\n`,
        stderr: "",
      });
    }
  });

  test("final merging refuses a valid JSON suffix without a newline and appends no clean marker", () => {
    const run = framedRpcRun({
      events: '{"got":{}}',
      script: 'rpc_end || exit $?; echo exit=0 >>"$R/out.txt"',
    });
    expect(run.code).toBe(2);
    expect(run.stderr).toContain(`could not merge ${run.R}/rpc-sent.jsonl`);
    expect(readFileSync(path.join(run.R, "out.txt"), "utf8")).toBe("");
  });
});

const rpcBwrap = process.env.TEST_SRCDIR
  ? process.env.LEGION_TEST_BWRAP &&
    path.join(process.env.TEST_SRCDIR, process.env.LEGION_TEST_BWRAP)
  : hostTool("bwrap");

test.skipIf(!rpcBwrap && process.env.TEST_SRCDIR !== undefined)(
  "launch_rpc reaches its model and services in a private network namespace",
  async () => {
    if (!rpcBwrap || !existsSync("/usr/bin/python3")) throw new Error("Need Bubblewrap and Python");
    const service = Bun.spawn(
      [
        process.execPath,
        "-e",
        `const sites = [
          ["127.0.0.2","model"], ["127.0.0.1","dispatch"], ["127.0.0.1","envoy"],
          ["127.0.0.1","nats"], ["127.0.0.1","daemon"], ["127.0.0.1","other-run"],
          ["127.0.0.3","other-host"],
        ].map(([hostname, text]) =>
          Bun.serve({ hostname, port: 0, fetch: () => new Response(text) }).url.href);
        console.log(JSON.stringify(sites));`,
      ],
      { stdout: "pipe", stderr: "inherit" }
    );
    const reader = service.stdout.pipeThrough(new TextDecoderStream()).getReader();
    try {
      let ready = "";
      while (!ready.includes("\n")) {
        const { done, value } = await reader.read();
        if (done) throw new Error("The RPC network fixtures did not start");
        ready += value;
      }
      const [model, dispatch, envoy, nats, daemon, otherRun, otherHost]: string[] =
        JSON.parse(ready);
      const routes = [model, dispatch, envoy, nats, daemon, otherRun, otherHost];
      expect(await Promise.all(routes.map(async (url) => (await fetch(url)).text()))).toEqual([
        "model",
        "dispatch",
        "envoy",
        "nats",
        "daemon",
        "other-run",
        "other-host",
      ]);
      const probe = path.join(freshDir("rpc-network-probe"), "probe.py");
      writeFileSync(
        probe,
        `import json, os, socket, urllib.request
routes = [${JSON.stringify(model)}, os.environ["DISPATCH_URL"], os.environ["ENVOY_URL"],
          "http://" + os.environ["ENVOY_NATS_URL"], os.environ["LEGION_DAEMON_URL"],
          ${JSON.stringify(otherRun)}, ${JSON.stringify(otherHost)}]
results = []
for url in routes:
    try:
        with urllib.request.urlopen(url, timeout=3) as response:
            results.append(response.read().decode())
    except OSError:
        results.append("refused")
with socket.socket(socket.AF_UNIX) as resolver:
    try:
        resolver.connect("/run/systemd/resolve/io.systemd.Resolve")
    except OSError:
        resolver_visible = False
    else:
        resolver_visible = True
# Oh My Pi starts a child with stdin "ignore" by opening /dev/null, its apiKey command too; a view
# whose /dev is a nodev bind refuses that open, and the child never runs.
try:
    os.close(os.open("/dev/null", os.O_RDONLY))
except OSError as error:
    dev_null = error.strerror
else:
    dev_null = "opens"
print(json.dumps({"namespace": os.readlink("/proc/self/ns/net"), "results": results,
                  "resolverVisible": resolver_visible, "devNull": dev_null}))
`
      );
      const run = rpcRun("rpc-network", {}, ["prompt"], {
        bin: path.dirname(rpcBwrap),
        model,
        lines: [
          `NETWORK_PROBE=${probe}`,
          `DISPATCH_URL=${dispatch}`,
          `ENVOY_URL=${envoy}`,
          `ENVOY_NATS_URL=${new URL(nats).host}`,
          `LEGION_DAEMON_URL=${daemon}`,
        ],
      });
      if (run.code !== 0) {
        throw new Error(
          `${run.stderr}\n${readFileSync(path.join(run.R, "omp-stderr.txt"), "utf8")}`
        );
      }
      expect({ code: run.code, stderr: run.stderr, out: run.out }).toEqual({
        code: 0,
        stderr: "",
        out: "exit=0\n",
      });
      const observed = JSON.parse(readFileSync(path.join(run.R, "network-observed.json"), "utf8"));
      console.log(`RPC network observations: ${JSON.stringify(observed)}`);
      expect(observed.results).toEqual([
        "model",
        "dispatch",
        "envoy",
        "nats",
        "daemon",
        "refused",
        "refused",
      ]);
      expect(observed.namespace).not.toBe(readlinkSync("/proc/self/ns/net"));
      expect(observed.resolverVisible).toBe(false);
      expect(observed.devNull).toBe("opens");
    } finally {
      reader.releaseLock();
      service.kill();
      await service.exited;
    }
  }
);

describe("launch_rpc lifecycle", () => {
  test("a child that never reports ready fails naming claims/ready", () => {
    const run = rpcRun("rpc-not-ready", { omitReady: true }, [], {});
    expect(run.code).toBe(1);
    expect(run.stderr).toContain("the session's claim was not ready by LEGION_PROOF_DEADLINE_MS");
    expect(run.stderr).toContain("holds no claims/ready");
  });

  test("the pane's variables reach Oh My Pi in its environment alone, never in an argument", () => {
    const bin = freshDir("rpc-env-bin");
    const argvLog = path.join(bin, "argv.log");
    const realEnv = Bun.which("env", { PATH: callerPath });
    writeFileSync(
      path.join(bin, "env"),
      `#!/bin/sh\nprintf '%s\n' "$@" >>${JSON.stringify(argvLog)}\nexec ${JSON.stringify(realEnv)} "$@"\n`,
      { mode: 0o755 }
    );
    const { token, url } = natsWithToken();
    const run = rpcRun("rpc-env", { reports: [{ running: false }] }, ["Do the work.\n"], {
      bin,
      lines: [`ENVOY_NATS_URL=${url}`, "NOTE=two words"],
    });
    if (run.code !== 0) {
      const log = path.join(run.evidence, "logs/omp.log");
      const detail = existsSync(log) ? readFileSync(log, "utf8") : "the launcher wrote no log";
      throw new Error(`${run.stderr}\n${detail}`.replaceAll(token, "<token>"));
    }
    const argvLines = existsSync(argvLog)
      ? readFileSync(argvLog, "utf8").trimEnd().split("\n")
      : [];
    const fakeOmp = path.join(run.R, "fake-omp.env");
    const fakeOmpLines = existsSync(fakeOmp)
      ? readFileSync(fakeOmp, "utf8").trimEnd().split("\n")
      : [];
    const paneLines = readFileSync(path.join(run.R, "pane.env"), "utf8").trimEnd().split("\n");
    const ompEnv = fakeOmpLines.filter((line) => !/^(PWD|OLDPWD|SHLVL|_)=/.test(line)).sort();
    expect({
      code: run.code,
      out: run.out,
      envRan: existsSync(argvLog),
      leaked: argvLines
        .filter((line) => line.includes(token))
        .map((line) => line.replaceAll(token, "<token>")),
      ompEnv: ompEnv.map((line) => line.replaceAll(token, "<token>")),
      stdinMode: (statSync(path.join(run.R, "rpc.in")).mode & 0o777).toString(8),
    }).toEqual({
      code: 0,
      out: "exit=0\n",
      envRan: true,
      leaked: [],
      ompEnv: paneLines.sort().map((line) => line.replaceAll(token, "<token>")),
      stdinMode: "600",
    });
    expect(existsSync(path.join(run.R, "daemon.log"))).toBe(false);
    const evidence = readFileSync(path.join(run.evidence, "daemon.log"), "utf8");
    expect(evidence).toContain("/legion/v1/claims/ready");
    expect(evidence).toContain("/legion/v1/claims/activity");
  });

  test("a malformed completed activity row fails launch_rpc instead of reporting a clean turn", () => {
    const run = rpcRun(
      "rpc-malformed-activity",
      { reports: [{ running: false }], malformedActivity: true },
      ["Do the work.\n"],
      {}
    );
    expect(run.code).toBe(1);
    expect(run.stderr).toContain(
      `could not read completed records from ${run.evidence}/daemon.log`
    );
    expect(run.out).toBe("");
  });

  test("malformed RPC evidence fails launch_rpc without appending a clean exit marker", () => {
    const run = rpcRun(
      "rpc-malformed-exit",
      { reports: [{ running: false }], malformedOnExit: true },
      ["Do the work.\n"],
      {}
    );
    expect({
      code: run.code,
      refusal: run.stderr.trimEnd().split("\n").at(-1),
      out: run.out,
    }).toEqual({
      code: 2,
      refusal: `skill-scenarios: could not merge ${run.R}/rpc-sent.jsonl and ${run.R}/rpc-events.jsonl into ${run.R}/rpc.jsonl`,
      out: "",
    });
  });

  test("a nonzero Oh My Pi exit after a settled turn fails without a clean marker", () => {
    const run = rpcRun(
      "rpc-failed-exit",
      { reports: [{ running: false }], exitStatus: 7 },
      ["Do the work.\n"],
      {}
    );
    expect(run.code).toBe(2);
    expect(run.stderr).toContain("Oh My Pi's launcher exited 7 once its input closed");
    expect(run.out).toBe("");
  });

  test("a state answer cannot settle a turn after the run deadline", () => {
    const run = framedRpcRun({
      events: endedFrames,
      script: [
        'rpc_state() { printf "1700000001.000000\\n" >"$R/clock"; echo false; }',
        'rpc_now() { if [ -e "$R/clock" ]; then echo "unused 1700000001000"; else echo "unused 1700000000000"; fi; }',
        "status=0; rpc_wait 1 1700000000500 || status=$?; echo status=$status",
      ].join("\n"),
    });
    expect({ code: run.code, stdout: run.stdout, stderr: run.stderr }).toEqual({
      code: 0,
      stdout: "status=1\n",
      stderr: "",
    });
  });

  const promptWait =
    '(rpc_prompt "$R/start.txt" "$deadline") 2>&1 | sed "s#$R/##g"; status=${PIPESTATUS[0]}';
  const promptGone =
    "skill-scenarios: Oh My Pi exited before it answered the prompt of start.txt; see omp-stderr.txt\n";
  const refuseThenExit = [
    `[[ $command != *'"type":"get_state"'* ]] || exit`,
    'jq -cn --arg id "$id" \'{got: {type: "response", id: $id, success: false}}\' >>"$R/rpc-events.jsonl"',
    'printf . >&"$rpc_answered"',
    "continue",
  ].join("\n");
  test.each([
    ["an await", '(rpc_await "$deadline" gone late false) 2>&1', "skill-scenarios: gone\n", []],
    ["a wait for an answer", 'rpc_answer none success "$deadline"', "", []],
    ["a prompt", promptWait, promptGone, ["prompt"]],
    ["a prompt it had refused", promptWait, promptGone, ["prompt", "get_state"], refuseThenExit],
  ] as [name: string, wait: string, stdout: string, sent: string[], refusal?: string][])(
    "a launcher that exits after %s looked for it, with no byte left to wake the wait, ends it before its deadline",
    (_name, wait, stdout, sent, refusal = "") => {
      const run = framedRpcRun({
        response: refusal || "continue",
        script: [
          'echo "Do the work." >"$R/start.txt"',
          "until_definition=$(declare -f rpc_until)",
          `eval "\${until_definition/rpc_until/rpc_clock_until}"`,
          ...(refusal === ""
            ? [
                'rpc_until() { kill "$omp_pid" 2>/dev/null; while kill -0 "$omp_pid" 2>/dev/null; do sleep 0.05; done; rpc_clock_until "$@"; }',
              ]
            : []),
          "now=$(rpc_now)",
          `deadline=$((\${now#* } + ${row.secondsLeft() * 1000}))`,
          `status=0; ${wait} || status=$?`,
          'if rpc_clock_until "$deadline" >/dev/null; then echo "$status, before the deadline"; else echo "$status, at the deadline"; fi',
        ].join("\n"),
      });
      expect({ code: run.code, stdout: run.stdout, stderr: run.stderr }).toEqual({
        code: 0,
        stdout: `${stdout}1, before the deadline\n`,
        stderr: "",
      });
      expect(
        readFileSync(path.join(run.R, "rpc-sent.jsonl"), "utf8")
          .split("\n")
          .filter(Boolean)
          .map((line) => (JSON.parse(line) as { sent: { type: string } }).sent.type)
      ).toEqual(sent);
    }
  );

  test("a late first turn ends at its bound without sending a later prompt", () => {
    const run = rpcRun(
      "rpc-late-first-turn",
      { turnSeconds: 3, turnBeforePromptReply: true, reports: [{ running: false }] },
      ["First turn.\n"],
      {},
      { bound: 2, thens: ["Must not be sent.\n"] }
    );
    expect(run.code).toBe(0);
    expect(run.out).toBe("exit=bound\n");
    const sent = readFileSync(path.join(run.R, "rpc-sent.jsonl"), "utf8")
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line) as { sent: { type: string; message?: string } });
    expect(
      sent.filter(({ sent }) => sent.type === "prompt").map(({ sent }) => sent.message)
    ).toEqual(["First turn.\n"]);
    expect(readFileSync(path.join(run.R, "held.txt"), "utf8")).toBe(
      "the run did not end within 2 seconds: no look saw the session settle before the deadline\n"
    );
  });

  test("launch_rpc preserves a bound final-merge refusal as the recorded rig error", () => {
    const run = rpcRun(
      "rpc-bound-refusal",
      {},
      [],
      {},
      { bound: 0, afterReady: ['printf "{}" >"$R/rpc-sent.jsonl"'] }
    );
    const reason = `could not merge ${run.R}/rpc-sent.jsonl and ${run.R}/rpc-events.jsonl into ${run.R}/rpc.jsonl`;
    expect({
      code: run.code,
      ...recordRpcRefusal(run),
      out: run.out,
      held: existsSync(path.join(run.R, "held.txt")),
    }).toEqual({
      code: 1,
      recorded: `${reason}\n`,
      row: expect.objectContaining({
        outcome: "rig-error",
        error: `the rig failed the run: ${reason}`,
      }),
      out: "exit=bound\n",
      held: true,
    });
  });

  test("launch_rpc preserves sender write refusals as the recorded rig error", () => {
    for (const failure of ["command descriptor", "sent evidence"] as const) {
      for (const controller of [false, true]) {
        const run = rpcRun(
          "rpc-send-refusal",
          controller ? { controller: { card: true } } : {},
          controller ? [] : ["Do the work.\n"],
          {},
          {
            ...(controller ? { start: "Start.\n" } : {}),
            afterReady:
              failure === "command descriptor"
                ? [
                    'exec {readonly_fd}<"$R/rpc.in"',
                    "exec {fixture_writer}>&$rpc_fd",
                    "exec {rpc_fd}>&-",
                    "rpc_fd=$readonly_fd",
                  ]
                : ['rm "$R/rpc-sent.jsonl"', 'mkdir "$R/rpc-sent.jsonl"'],
          }
        );
        const reason =
          failure === "command descriptor"
            ? `could not write RPC command to ${run.R}/rpc.in`
            : `could not append ${run.R}/rpc-sent.jsonl`;
        const recorded = recordRpcRefusal(run);
        expect({ failure, controller, code: run.code, out: run.out }).toEqual({
          failure,
          controller,
          code: 1,
          out: "",
        });
        expect(recorded.recorded).toStartWith(reason);
        expect(recorded.row).toEqual(
          expect.objectContaining({
            outcome: "rig-error",
            error: `the rig failed the run: ${recorded.recorded.trimEnd()}`,
          })
        );
        expect(existsSync(path.join(run.R, "rpc.jsonl"))).toBe(false);
      }
    }
  });

  test("launch_rpc preserves held and out write refusals as the recorded rig error", () => {
    for (const file of ["held.txt", "out.txt"]) {
      const run = rpcRun(
        "rpc-bound-write-refusal",
        {},
        [],
        {},
        {
          bound: 0,
          afterReady: [...(file === "out.txt" ? ['rm "$R/out.txt"'] : []), `mkdir "$R/${file}"`],
        }
      );
      const reason = `could not ${file === "held.txt" ? "write" : "append"} ${run.R}/${file}`;
      expect({ code: run.code, ...recordRpcRefusal(run), out: run.out }).toEqual({
        code: 1,
        recorded: `${reason}\n`,
        row: expect.objectContaining({
          outcome: "rig-error",
          error: `the rig failed the run: ${reason}`,
        }),
        out: "",
      });
      expect(existsSync(path.join(run.R, "rpc.jsonl"))).toBe(false);
    }
  });
});

describe("launch_rpc planning", () => {
  const sentOf = (R: string) =>
    readFileSync(path.join(R, "rpc-sent.jsonl"), "utf8")
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line) as { ms: number; sent: { type: string; message?: string } })
      .filter((line) => line.sent.type !== "get_state")
      .map((line) => ({ type: line.sent.type, ms: line.ms, message: line.sent.message }));
  const partEnded = (R: string) => {
    const [, ms, ...why] = readFileSync(path.join(R, "part-ended.txt"), "utf8").trim().split(" ");
    return { ms: Number(ms), why: why.join(" ") };
  };
  const firstEnd = (R: string) =>
    readFileSync(path.join(R, "rpc-events.jsonl"), "utf8")
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line) as { ms: number; got: unknown })
      .find((line) => (line.got as { type?: string } | null)?.type === "agent_end")?.ms;

  // If this test fails because it is brittle, delete it.
  test("the question comes after the planning part: the abort and part-ended.txt before its prompt when the acts are made mid-turn, and the turn's end before it when they are not", () => {
    const question = "The question.\n";
    const check = 'test -e "$R/acts-made"';
    const made = rpcRun(
      "rpc-part-acts",
      { notice: { acts: 5 } },
      [],
      {},
      { thens: [question], check }
    );
    expect({ code: made.code, stderr: made.stderr, out: made.out }).toEqual({
      code: 0,
      stderr: "",
      out: "exit=0\n",
    });
    const [abort, prompt, ...rest] = sentOf(made.R);
    expect({ abort: abort?.type, prompt: prompt?.type, message: prompt?.message, rest }).toEqual({
      abort: "abort",
      prompt: "prompt",
      message: question,
      rest: [],
    });
    const part = partEnded(made.R);
    expect(part.why).toBe("each act of the case was made");
    expect(existsSync(path.join(made.R, "fake-omp.aborted"))).toBe(true);
    const order = [part.ms, abort?.ms, firstEnd(made.R), prompt?.ms].map((ms) => ms ?? Number.NaN);
    expect(order).toEqual([...order].sort((a, b) => a - b));

    const ended = rpcRun(
      "rpc-part-ended",
      { notice: { ends: 5 } },
      [],
      {},
      {
        thens: [question],
        check,
      }
    );
    expect({ code: ended.code, stderr: ended.stderr, out: ended.out }).toEqual({
      code: 0,
      stderr: "",
      out: "exit=0\n",
    });
    const sent = sentOf(ended.R);
    expect(sent.map(({ type, message }) => ({ type, message }))).toEqual([
      { type: "prompt", message: question },
    ]);
    const turnEnded = partEnded(ended.R);
    expect(turnEnded.why).toBe("the turn ended");
    const endMs = firstEnd(ended.R) ?? Number.NaN;
    expect(endMs <= turnEnded.ms && turnEnded.ms <= (sent[0]?.ms ?? Number.NaN)).toBe(true);
  });

  // If this test fails because it is brittle, delete it.
  test("part-end.json holds what the look that ended the planning part printed: the look that saw the acts made while the turn ran, or the first look once the turn settled, which reads acts made within its last poll as made", () => {
    const counter = path.join(freshDir("rpc-part-mark-check"), "check.sh");
    writeFileSync(
      counter,
      [
        'looks=$(($(cat "$1/looks" 2>/dev/null || echo 0) + 1))',
        'echo "$looks" >"$1/looks"',
        'if [ -e "$1/hold" ]; then',
        `  if grep -qF '{"type":"agent_end"}' "$1/rpc-events.jsonl"; then`,
        '    rm "$1/hold"',
        '    echo "look $looks, the hold taken away"',
        "  else",
        '    echo "look $looks, held"',
        "  fi",
        "  exit 1",
        "fi",
        'if [ -e "$1/fake-omp.streaming" ]; then turn=running; else turn=ended; fi',
        'echo "look $looks, the turn $turn"',
        'test -e "$1/acts-made"',
        "",
      ].join("\n")
    );
    const check = `bash ${JSON.stringify(counter)} "$R"`;
    for (const [name, notice, why, turn, sent] of [
      ["rpc-part-mark-acts", { acts: 5 }, "each act of the case was made", "running", ["abort"]],
      ["rpc-part-mark-ended", { ends: 5, held: true }, "the turn ended", "ended", []],
      [
        "rpc-part-mark-acts-ended",
        { acts: 2, ends: 5, held: true },
        "each act of the case was made",
        "ended",
        [],
      ],
    ] as const) {
      const ran = rpcRun(name, { notice }, [], {}, { check });
      expect({ name, code: ran.code, stderr: ran.stderr, out: ran.out }).toEqual({
        name,
        code: 0,
        stderr: "",
        out: "exit=0\n",
      });
      const looks = readFileSync(path.join(ran.R, "looks"), "utf8").trim();
      expect({
        name,
        why: partEnded(ran.R).why,
        mark: readFileSync(path.join(ran.R, "part-end.json"), "utf8"),
        sent: sentOf(ran.R).map(({ type }) => type),
      }).toEqual({ name, why, mark: `look ${looks}, the turn ${turn}\n`, sent: [...sent] });
    }
  });

  test("the part's end is written at the look that saw the acts, before the abort's wait, so a run that then meets its bound keeps it", () => {
    const check = path.join(freshDir("rpc-part-unsettled-check"), "check.sh");
    writeFileSync(check, `echo '{"writes":7}'\ntest -e "$1/acts-made"\n`);
    const bound = row.secondsLeft();
    const ran = rpcRun(
      "rpc-part-unsettled",
      { notice: { acts: 3, held: true } },
      [],
      {},
      { check: `bash ${JSON.stringify(check)} "$R"`, bound, endsAtAbort: true }
    );
    expect({
      code: ran.code,
      stderr: ran.stderr,
      out: ran.out,
      held: readFileSync(path.join(ran.R, "held.txt"), "utf8"),
      sent: sentOf(ran.R).map(({ type }) => type),
    }).toEqual({
      code: 0,
      stderr: "",
      out: "exit=bound\n",
      held: `the run did not end within ${bound} seconds: a turn running\n`,
      sent: ["abort"],
    });
    expect({
      why: existsSync(path.join(ran.R, "part-ended.txt")) ? partEnded(ran.R).why : undefined,
      end: existsSync(path.join(ran.R, "part-end.json"))
        ? readFileSync(path.join(ran.R, "part-end.json"), "utf8")
        : undefined,
    }).toEqual({ why: "each act of the case was made", end: '{"writes":7}\n' });
  });

  for (const [name, location] of [
    ["rpc-reminders-question", "the RPC session directory"],
    ["rpc-reminders-own", "the run's session directory"],
  ]) {
    test(`a run held at its bound by an armed reminder counts reminders in ${location}`, () => {
      const next = "2026-12-14T21:00:00.000Z";
      const sessions =
        name === "rpc-reminders-question" ? freshDir("rpc-reminders-owner-sessions") : undefined;
      const ran = rpcRun(
        name,
        { reports: [{ running: false, next }], reminders: 2, turnBeforePromptReply: true },
        ["The question.\n"],
        {},
        { bound: 2, sessions }
      );
      expect({
        name,
        code: ran.code,
        stderr: ran.stderr,
        out: ran.out,
        held: readFileSync(path.join(ran.R, "held.txt"), "utf8"),
      }).toEqual({
        name,
        code: 0,
        stderr: "",
        out: "exit=bound\n",
        held: `the run did not end within 2 seconds: a reminder armed for ${next}, after 2 reminders\n`,
      });
    });
  }

  test("a write of the planning part's end that fails fails the run, naming the file, and sends no question", () => {
    const check = path.join(freshDir("rpc-part-unwritten-check"), "check.sh");
    writeFileSync(check, 'mkdir -p "$1"\nexit 1\n');
    for (const [name, file] of [
      ["rpc-part-unwritten-end", "part-end.json"],
      ["rpc-part-unwritten-ended", "part-ended.txt"],
    ] as const) {
      const ran = rpcRun(
        name,
        { notice: { ends: 5 } },
        [],
        {},
        { thens: ["The question.\n"], check: `bash ${JSON.stringify(check)} "$R/${file}"` }
      );
      expect({
        file,
        code: ran.code,
        refusal: ran.stderr.trimEnd().split("\n").at(-1),
        out: ran.out,
        sent: sentOf(ran.R).map(({ type }) => type),
      }).toEqual({
        file,
        code: 1,
        refusal: `skill-scenarios: could not write ${path.join(ran.R, file)}`,
        out: "",
        sent: [],
      });
    }
  });
});

describe("launch_rpc completion", () => {
  test("a turn's agent_end wakes the look at the run's end, which no poll of the row could reach", () => {
    const run = rpcRun(
      "rpc-wake",
      { turnSeconds: 2 },
      ["Do the work.\n"],
      {},
      { poll: ROW_LIMIT_MS / 1000 }
    );
    expect({
      code: run.code,
      out: run.out,
      wake: existsSync(path.join(run.R, "rpc.wake")),
    }).toEqual({ code: 0, out: "exit=0\n", wake: false });
  });

  const CONTROLLER_START = "Legion controller start: the daemon's own words, from the label.";
  type Frame = {
    ms: number;
    sent?: { type?: string; message?: string };
    got?: { type?: string; message?: { details?: Record<string, unknown> } };
  };
  const framesOf = (file: string) =>
    readFileSync(file, "utf8")
      .trimEnd()
      .split("\n")
      .filter(Boolean)
      .map((line) => JSON.parse(line) as Frame);

  test("a controller's run sends the label's start once its claim is ready and its kept card is held, and ends on the turn the card wake opens", () => {
    const run = rpcRun(
      "rpc-controller-start",
      { controller: { card: true } },
      [],
      {},
      { start: CONTROLLER_START }
    );
    expect({ code: run.code, stderr: run.stderr, out: run.out }).toEqual({
      code: 0,
      stderr: "",
      out: "exit=0\n",
    });
    const frames = framesOf(path.join(run.R, "rpc.jsonl"));
    const prompts = frames.filter(({ sent }) => sent?.type === "prompt");
    expect(prompts.map(({ sent }) => sent?.message)).toEqual([CONTROLLER_START]);
    const card = frames.find(
      ({ got }) => got?.type === "message_end" && got.message?.details?.handOver === "startup"
    );
    const wake = frames.find(
      ({ got }) => got?.type === "message_end" && got.message?.details?.localNotice === true
    );
    const ends = frames.filter(({ got }) => got?.type === "agent_end");
    if (card === undefined || wake === undefined || prompts[0] === undefined)
      throw new Error(`no held card, start or wake message in ${path.join(run.R, "rpc.jsonl")}`);
    expect(prompts[0].ms).toBeGreaterThanOrEqual(card.ms);
    expect(ends.at(-1)?.ms ?? 0).toBeGreaterThanOrEqual(wake.ms);
    expect(readFileSync(path.join(run.R, "card-wake.jsonl"), "utf8")).toBe('{"woke":1}\n');
  });

  test("a controller's run whose kept card is never held sends no start and fails naming the card", () => {
    const run = rpcRun(
      "rpc-controller-no-card",
      { controller: { card: false } },
      [],
      {},
      { start: CONTROLLER_START, bound: 2 }
    );
    expect({
      code: run.code,
      refusal: run.stderr.trimEnd().split("\n").at(-1),
      prompts: framesOf(path.join(run.R, "rpc-sent.jsonl")).filter(
        ({ sent }) => sent?.type === "prompt"
      ),
    }).toEqual({
      code: 1,
      refusal: `skill-scenarios: the kept tick's card was not held by the run's deadline: ${path.join(run.R, "rpc-events.jsonl")} holds no message_end of a card with handOver "startup", so the controller's start was not sent`,
      prompts: [],
    });
  });

  test("launch_rpc waits on the claim's ready, each answer and Oh My Pi's exit without a sleep", () => {
    const bin = freshDir("rpc-no-poll-bin");
    const sleeps = path.join(bin, "sleeps");
    const sleep = Bun.which("sleep", { PATH: callerPath });
    if (sleep === null) throw new Error("the sleep wrapper needs a sleep on PATH");
    writeFileSync(
      path.join(bin, "sleep"),
      `#!/bin/sh\n[ -z "\${RIG_SLEEPS:-}" ] || printf '%s\\n' "$*" >>"$RIG_SLEEPS"\nexec ${JSON.stringify(sleep)} "$@"\n`,
      { mode: 0o755 }
    );
    const run = rpcRun(
      "rpc-no-poll",
      { reports: [{ running: false }] },
      ["Do the work.\n"],
      { bin },
      { env: { RIG_SLEEPS: sleeps } }
    );
    expect({ code: run.code, stderr: run.stderr, out: run.out }).toEqual({
      code: 0,
      stderr: "",
      out: "exit=0\n",
    });
    expect(existsSync(sleeps) ? readFileSync(sleeps, "utf8") : "").toBe("");
  });

  test("a catch-up publisher that fails fails the run before its bound, naming its log", () => {
    const run = rpcRun(
      "rpc-notice-fails",
      {},
      [],
      {},
      { notice: "echo 'the listener answered HTTP 403'; exit 3" }
    );
    const notice = path.join(run.evidence, "logs/notice.log");
    expect({ code: run.code, out: run.out, log: readFileSync(notice, "utf8") }).toEqual({
      code: 1,
      out: "",
      log: "the listener answered HTTP 403\n",
    });
    expect(run.stderr).toContain(`the owner's catch-up publisher exited 3; see ${notice}`);
  });
});

describe("rpc_settled", () => {
  for (const [name, end, deadline] of [
    ["awaiting async work", { awaitingAsyncWork: true }, 50],
    ["continuing", { willContinue: true }, 50],
    ["at the deadline", {}, 40],
  ] as const) {
    test(`settlement never combines an older turn with a newly appended wake turn: ${name}`, () => {
      const R = freshDir("rpc-snapshot");
      const events = path.join(R, "rpc-events.jsonl");
      const append = path.join(R, "append.jsonl");
      writeFileSync(
        events,
        [
          { ms: 10, got: { type: "agent_start" } },
          { ms: 20, got: { type: "agent_end" } },
        ]
          .map((frame) => JSON.stringify(frame))
          .join("\n") + "\n"
      );
      writeFileSync(
        append,
        [
          {
            ms: 30,
            got: {
              type: "message_end",
              message: {
                role: "custom",
                customType: "envoy-message",
                content:
                  "1 Envoy message above arrived with no turn to read it: read it and act on it.",
                details: { localNotice: true },
              },
            },
          },
          { ms: 31, got: { type: "agent_start" } },
          { ms: 40, got: { type: "agent_end", ...end } },
        ]
          .map((frame) => JSON.stringify(frame))
          .join("\n") + "\n"
      );
      writeFileSync(path.join(R, "card-wake.jsonl"), '{"woke":1}\n');
      const bin = appendingJq("rpc-snapshot-bin", [
        'cat "$RPC_APPEND" >>"$RPC_EVENTS" || exit "$?"',
      ]);
      const run = bash(
        [
          "R=$1",
          defs("fail"),
          `. ${JSON.stringify(path.join(scenarios, "rpc.sh"))}`,
          "rpc_controller_start=controller rpc_card_wakes=$R/card-wake.jsonl rpc_reports_activity=0",
          "rpc_state() { echo false; }",
          'if rpc_settled 1 "$2"; then echo first=settled; else echo first=pending; fi',
          'if rpc_settled 1 "$2"; then echo next=settled; else echo next=pending; fi',
          `printf '%s\\n' '{"ms":41,"got":{"type":"agent_start"}}' '{"ms":42,"got":{"type":"agent_end"}}' >>"$R/rpc-events.jsonl"`,
          "if rpc_settled 1 50; then echo clean=settled; else echo clean=pending; fi",
        ].join("\n"),
        [R, String(deadline)],
        {
          PATH: `${bin}:${callerPath}`,
          RPC_EVENTS: events,
          RPC_APPEND: append,
          RPC_APPENDED: path.join(R, "appended"),
        }
      );
      expect(run).toEqual({
        code: 0,
        stdout: "first=pending\nnext=pending\nclean=settled\n",
        stderr: "",
      });
    });
  }
});
