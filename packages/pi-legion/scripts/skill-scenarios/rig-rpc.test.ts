import { describe, expect, test } from "bun:test";
import { existsSync, mkdirSync, readFileSync, statSync, writeFileSync } from "node:fs";
import path from "node:path";
import { hostTool, hostToolsBin } from "@legion/test-fixtures/host-tools";
import { fileLimit, ROW_MARGIN_MS } from "@legion/test-fixtures/row-clock";
import { rowWaits } from "../../../../scripts/e2e/lib/row-waits";
import { scriptFunctions } from "../../../../scripts/e2e/lib/script-functions";
import { natsWithToken, useRigShell } from "./rig-test-fixtures";
import { sha256 } from "./scored-run-fixtures";
import { RIG_STEP, rowLimit } from "./test-limit";

rowWaits(fileLimit(rowLimit(RIG_STEP, RIG_STEP, RIG_STEP, RIG_STEP)));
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
  const packed = childSpawn({ ...RIG_STEP, part: "pack the OMP fixture" }, [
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
}
turn() {
  : >"$run/fake-omp.streaming"
  echo '{"type":"agent_start"}'
  sleep "$(jq -r '.turnSeconds // 0.2' "$plan")"
  report 0
  rm -f "$run/fake-omp.streaming"
  echo '{"type":"agent_end"}'
}
notice() {
  local acts ends i=0
  acts=$(jq -r '.notice.acts // -1' "$plan") ends=$(jq -r '.notice.ends' "$plan")
  : >"$run/fake-omp.streaming"
  echo '{"type":"agent_start"}'
  while [ "$i" -lt "$ends" ] && [ ! -e "$run/fake-omp.aborted" ]; do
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
  : >"$run/fake-omp.streaming"
  echo '{"type":"agent_start"}'
  echo '{"type":"message_end","message":{"role":"custom","customType":"envoy-message","content":"1 Envoy message above arrived with no turn to read it: read it and act on it.","details":{"localNotice":true}}}'
  sleep 0.2
  rm -f "$run/fake-omp.streaming"
  echo '{"type":"agent_end"}'
}
(sleep 0.5 &&
  { ! jq -e '.notice.held' "$plan" >/dev/null || : >"$run/hold"; } &&
  jq -cn --arg at "$(now)" '{at: $at, path: "/legion/v1/claims/ready", status: 204}' >>"$evidence/daemon.log" &&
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
`;

interface FakeOmpPlan {
  reports?: { running: boolean; next?: string }[];
  turnSeconds?: number;
  turnBeforePromptReply?: boolean;
  malformedOnExit?: boolean;
  reminders?: number;
  notice?: { acts?: number; ends: number; held?: boolean };
  controller?: { card: boolean };
}

let fakeOmpRelease: FakeRelease | undefined;

const realJq = hostTool("jq");
const paneTools = hostToolsBin("rig-pane-tools", { jq: realJq });

function rpcRun(
  name: string,
  plan: FakeOmpPlan,
  starts: string[],
  pane: { bin?: string; lines?: string[] },
  {
    thens = [],
    check,
    bound = 30,
    poll = 0.3,
    sessions,
    notice,
    env = {},
    start,
  }: {
    thens?: string[];
    check?: string;
    bound?: number;
    poll?: number;
    sessions?: string;
    notice?: string;
    env?: Record<string, string>;
    start?: string;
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
    `rpc_poll=${poll} omp_pid='' rpc_fd='' pin=${fakeOmpRelease.pin} pin_sha256=${fakeOmpRelease.digest}`,
    ...(check === undefined ? [] : [`rpc_part_done=(${check})`]),
    ...(sessions === undefined ? [] : [`rpc_sessions=${JSON.stringify(sessions)}`]),
    ...(notice === undefined ? [] : [`rpc_notice_publish=(bash -c ${JSON.stringify(notice)})`]),
    ...(start === undefined
      ? []
      : [
          "rpc_reports_activity=0 rpc_controller_start=$R/start.txt rpc_card_wakes=$R/card-wake.jsonl",
        ]),
    "bound=$3",
    "shift 3",
    'launch_rpc "$bound" "$@"',
  ].join("\n");
  const result = bash(
    script,
    [root, R, String(bound), ...files("start", starts), "--", ...files("then", thens)],
    {
      LEGION_PROOF_DEADLINE_MS: String(Date.now() + RIG_STEP.boundMs - ROW_MARGIN_MS),
      SKILL_SCENARIOS_OMP: path.join(bin, "omp"),
      SKILL_SCENARIOS_OMP_RELEASES: fakeOmpRelease.base,
      ...(pane.bin === undefined ? {} : { PATH: panePath }),
      ...env,
    }
  );
  return {
    ...result,
    R,
    evidence,
    out: existsSync(path.join(R, "out.txt")) ? readFileSync(path.join(R, "out.txt"), "utf8") : "",
  };
}

describe("launch_rpc", () => {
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
      code: 1,
      refusal: `skill-scenarios: could not merge ${run.R}/rpc-sent.jsonl and ${run.R}/rpc-events.jsonl into ${run.R}/rpc.jsonl`,
      out: "",
    });
  });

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
      { notice: { acts: 5, ends: 100 } },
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
      [
        "rpc-part-mark-acts",
        { acts: 5, ends: 100 },
        "each act of the case was made",
        "running",
        ["abort"],
      ],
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
    const ran = rpcRun(
      "rpc-part-unsettled",
      { notice: { acts: 3, ends: 100, held: true } },
      [],
      {},
      { check: `bash ${JSON.stringify(check)} "$R"`, bound: 3 }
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
      held: "the run did not end within 3 seconds: a turn running\n",
      sent: ["abort"],
    });
    expect({
      why: existsSync(path.join(ran.R, "part-ended.txt")) ? partEnded(ran.R).why : undefined,
      end: existsSync(path.join(ran.R, "part-end.json"))
        ? readFileSync(path.join(ran.R, "part-end.json"), "utf8")
        : undefined,
    }).toEqual({ why: "each act of the case was made", end: '{"writes":7}\n' });
  });

  test("a run held at its bound by an armed reminder counts the reminders where Oh My Pi kept its session: in rpc_sessions when it is set, and in the run's sessions/ when it is not", () => {
    const next = "2026-12-14T21:00:00.000Z";
    for (const [name, sessions] of [
      ["rpc-reminders-question", freshDir("rpc-reminders-owner-sessions")],
      ["rpc-reminders-own", undefined],
    ] as const) {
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
    }
  });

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

  // If this test fails because it is brittle, delete it.
  test("a turn's agent_end wakes the look at the run's end at once, and rpc_poll only bounds it", () => {
    const poll = 20;
    const run = rpcRun("rpc-wake", { turnSeconds: 2 }, ["Do the work.\n"], {}, { poll });
    expect({
      code: run.code,
      out: run.out,
      wake: existsSync(path.join(run.R, "rpc.wake")),
    }).toEqual({ code: 0, out: "exit=0\n", wake: false });
    type Frame = { ms: number; sent?: { type?: string }; got?: { type?: string } };
    const frames = readFileSync(path.join(run.R, "rpc.jsonl"), "utf8")
      .trimEnd()
      .split("\n")
      .map((line) => JSON.parse(line) as Frame);
    const end = frames.find(({ got }) => got?.type === "agent_end");
    const look = end && frames.find(({ ms, sent }) => sent?.type === "get_state" && ms >= end.ms);
    if (end === undefined || look === undefined)
      throw new Error(`no get_state after an agent_end in ${path.join(run.R, "rpc.jsonl")}`);
    expect(look.ms - end.ms).toBeLessThan((poll / 2) * 1000);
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

  test("launch_rpc waits on the claim's ready, each answer and Oh My Pi's exit, and polls for none", () => {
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

  // If this test fails because it is brittle, delete it.
  test("a catch-up publisher that fails fails the run at once, naming its log", () => {
    const started = Date.now();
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
    expect(Date.now() - started).toBeLessThan(20_000);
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
      const bin = freshDir("rpc-snapshot-bin");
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
      writeFileSync(
        path.join(bin, "jq"),
        [
          "#!/usr/bin/env bash",
          `answer=$(${JSON.stringify(realJq)} "$@") || exit "$?"`,
          'for arg in "$@"; do',
          '  if [ "$arg" = "$RPC_EVENTS" ] && [ ! -e "$RPC_APPENDED" ]; then',
          '    cat "$RPC_APPEND" >>"$RPC_EVENTS" || exit "$?"',
          '    : >"$RPC_APPENDED"',
          "  fi",
          "done",
          'printf "%s\\n" "$answer"',
          "",
        ].join("\n"),
        { mode: 0o755 }
      );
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
