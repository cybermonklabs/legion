import { describe, expect, test } from "bun:test";
import { existsSync, mkdirSync, readFileSync, statSync, writeFileSync } from "node:fs";
import path from "node:path";
import { fileLimit } from "@legion/test-fixtures/row-clock";
import { rowWaits } from "../../../../scripts/e2e/lib/row-waits";
import { scriptFunctions } from "../../../../scripts/e2e/lib/script-functions";
import { natsWithToken, useRigShell } from "./rig-test-fixtures";
import { sha256 } from "./scored-run-fixtures";
import { RIG_STEP, rowLimit } from "./test-limit";

rowWaits(fileLimit(rowLimit(RIG_STEP, RIG_STEP, RIG_STEP, RIG_STEP)));
const scenarios = import.meta.dir;
const root = path.resolve(scenarios, "../../../..");
const fn = scriptFunctions(path.join(scenarios, "rig.sh"));
const defs = (...names: string[]) => names.map((name) => fn(name)).join("\n");
const { callerPath, bash, childSpawn, freshDir } = useRigShell(import.meta.file);

/** A local release archive and the pin and digest required to read it. */
interface FakeRelease {
  base: string;
  pin: string;
  digest: string;
}

/** The permitted shell operations on the pane's exported variables. */
const PANE_USES = ["mapfile -t vars <PANE", `for var in "\${vars[@]}"; do export "$var"; done`];

function paneUses(launcher: string) {
  return launcher
    .split("\n")
    .filter((line) => /\bvars\b/.test(line))
    .map((line) => line.replace(/^mapfile -t vars <\S+$/, "mapfile -t vars <PANE"));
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

/**
 * A stand-in of Oh My Pi in RPC mode for launch_rpc: it answers `prompt`, `get_state` and `abort`
 * as the real one does, runs each turn as agent_start and agent_end, its plan's (FAKE_OMP_PLAN)
 * turnSeconds apart (0.2 unless the plan says), and writes to the daemon stand-in's log
 * (`$FAKE_OMP_EVIDENCE/daemon.log`) the claim's claims/ready and the activity reports its plan
 * gives, as the label's plugin does at the claim's boot and at session_stop. Where the plan gives a
 * `notice`, a turn starts once the claim is ready, as a published notice starts one: it makes the
 * acts of its case (`$SKILL_SCENARIO_RUN/acts-made`) at `acts` tenths of a second, where the plan
 * gives that, and ends at `ends` tenths, or at once on an abort. Where the notice is `held`, the
 * fake makes `$SKILL_SCENARIO_RUN/hold` before the claim is ready, and answers get_state as
 * streaming while that file stands, so the session settles only once a run's own act check takes
 * it away: the test, not the clock, sets the look after which the turn reads settled. Where the plan
 * gives `reminders`, the fake writes that many `legion-phase-reminder` messages into a transcript in
 * the `--session-dir` it was given, where the label's plugin's reminders land in a session's own.
 */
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
(sleep 0.5 &&
  { ! jq -e '.notice.held' "$plan" >/dev/null || : >"$run/hold"; } &&
  jq -cn --arg at "$(now)" '{at: $at, path: "/legion/v1/claims/ready", status: 204}' >>"$evidence/daemon.log" &&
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
        turn &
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
`;

interface FakeOmpPlan {
  /** The activity report of each turn, in order: whether background work runs, and the reminder
   * the claim has armed (`next`, its nextReminderAt), where it has one. */
  reports?: { running: boolean; next?: string }[];
  turnSeconds?: number;
  /** A diagnosis test can require the activity report to be recorded before prompt returns. */
  turnBeforePromptReply?: boolean;
  /** How many reminders of Legion's the session's transcript holds. */
  reminders?: number;
  /** A turn a notice starts once the claim is ready: the tenth of a second it makes the case's
   * acts at, where it makes them, the tenth it ends at unless an abort ends it first, and whether
   * the session reads as streaming until the act check takes the hold away (`held`). */
  notice?: { acts?: number; ends: number; held?: boolean };
}

/** FAKE_OMP's own release, made by the first rpcRun: rig_omp holds each run's copy of FAKE_OMP to
 * bin/omp of this archive, at the archive's digest. */
let fakeOmpRelease: FakeRelease | undefined;

/** launch_rpc on the fake Oh My Pi with PLAN, in a run directory of its own, START's texts as its
 * start files and THEN's as its THEN files, and, with CHECK, rpc_part_done that command, each turn
 * bound to BOUND seconds (30 unless given) and rpc_poll at POLL seconds; with SESSIONS, rpc_sessions
 * that directory; with NOTICE, rpc_notice_publish that shell command, the owner's background
 * catch-up publisher. PANE's lines go after the run's own, and its bin goes first on the pane's PATH
 * and on the rig's. */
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
  }: {
    thens?: string[];
    check?: string;
    bound?: number;
    poll?: number;
    sessions?: string;
    notice?: string;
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
      `PATH=${panePath}`,
      `SKILL_SCENARIO_RUN=${R}`,
      `FAKE_OMP_PLAN=${path.join(R, "plan.json")}`,
      `FAKE_OMP_EVIDENCE=${evidence}`,
      ...(pane.lines ?? []),
      "",
    ].join("\n")
  );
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
    `rpc_poll=${poll} rpc_ready_bound=10 omp_pid='' rpc_fd='' pin=${fakeOmpRelease.pin} pin_sha256=${fakeOmpRelease.digest}`,
    ...(check === undefined ? [] : [`rpc_part_done=(${check})`]),
    ...(sessions === undefined ? [] : [`rpc_sessions=${JSON.stringify(sessions)}`]),
    ...(notice === undefined ? [] : [`rpc_notice_publish=(bash -c ${JSON.stringify(notice)})`]),
    "bound=$3",
    "shift 3",
    'launch_rpc "$bound" "$@"',
  ].join("\n");
  const result = bash(
    script,
    [root, R, String(bound), ...files("start", starts), "--", ...files("then", thens)],
    {
      SKILL_SCENARIOS_OMP: path.join(bin, "omp"),
      SKILL_SCENARIOS_OMP_RELEASES: fakeOmpRelease.base,
      ...(pane.bin === undefined ? {} : { PATH: panePath }),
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
  // Catches: a pane variable in a process's arguments, where every user of the machine reads it:
  // an owner's pane carries its launch answer's NATS URL, credential included, and the RPC launch
  // file once handed the pane to `env -i` as arguments. Every `env` the run starts on PATH records
  // its arguments here, and Oh My Pi's environment must be the pane's lines and nothing else. A
  // command named by its absolute path is no stand-in's, so launch-rpc.sh itself must give the
  // pane's lines to nothing but `export` (paneUses). The session's stdin, which carries every
  // prompt, is its owner's alone.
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
      paneUses: paneUses(readFileSync(path.join(run.R, "launch-rpc.sh"), "utf8")),
      stdinMode: (statSync(path.join(run.R, "rpc.in")).mode & 0o777).toString(8),
    }).toEqual({
      code: 0,
      out: "exit=0\n",
      envRan: true,
      leaked: [],
      ompEnv: paneLines.sort().map((line) => line.replaceAll(token, "<token>")),
      paneUses: PANE_USES,
      stdinMode: "600",
    });
    expect(existsSync(path.join(run.R, "daemon.log"))).toBe(false);
    const evidence = readFileSync(path.join(run.evidence, "daemon.log"), "utf8");
    expect(evidence).toContain("/legion/v1/claims/ready");
    expect(evidence).toContain("/legion/v1/claims/activity");
  });

  /** The commands launch_rpc sent run R's session, as rpc-sent.jsonl holds them, get_state's
   * polls left out: each one's type, its epoch milliseconds and its message, where it has one. */
  const sentOf = (R: string) =>
    readFileSync(path.join(R, "rpc-sent.jsonl"), "utf8")
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line) as { ms: number; sent: { type: string; message?: string } })
      .filter((line) => line.sent.type !== "get_state")
      .map((line) => ({ type: line.sent.type, ms: line.ms, message: line.sent.message }));
  /** Run R's part-ended.txt: its epoch milliseconds (the second word of rpc_now's time) and what
   * ended the part. */
  const partEnded = (R: string) => {
    const [, ms, ...why] = readFileSync(path.join(R, "part-ended.txt"), "utf8").trim().split(" ");
    return { ms: Number(ms), why: why.join(" ") };
  };
  /** The epoch milliseconds of the first agent_end run R's session printed. */
  const firstEnd = (R: string) =>
    readFileSync(path.join(R, "rpc-events.jsonl"), "utf8")
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line) as { ms: number; got: unknown })
      .find((line) => (line.got as { type?: string } | null)?.type === "agent_end")?.ms;

  // Catches: an owner's question sent before the planning part of its notice-started turn ended,
  // or while that turn works on past the case's acts, so what it does after them reaches the plans
  // scored; no abort once the acts are made, so the turn runs on; no record of how the part
  // ended, or the wrong one; or a turn that ends with no acts made left without its question.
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
    // part-ended.txt was written at the look that saw the acts, before the abort, which ended the
    // notice turn long before its own end at 10 seconds; the question's prompt came once the
    // session settled.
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

  // Catches: part-end.json written from another look than the one that ended the planning part:
  // an earlier one, or, where the turn settled first, the last look made before it settled rather
  // than one after, which would leave out what the turn wrote in its last poll; and a turn that
  // made its acts and settled within one poll recorded as one whose turn ended. The check counts
  // its looks and prints that count and whether the turn still ran (the fake's own mark). In the
  // held runs the fake reads as streaming until the check takes its hold away, which the check
  // does at the first look after the turn's agent_end and answers "not done" there: the session
  // settles only after that look, so the look after it is the first after the turn settled, and
  // there the acts, made in the turn's last tenths, read made, never sooner. The control, which
  // fails both held runs every time: replace the final `if rpc_part_look` block, inside
  // `if rpc_settled "$1"`, with `rpc_part_end 'the turn ended'`, leaving no final look.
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

  // Catches: where the planning part ended written only once the session settled after the
  // abort, so a session that does not settle before its bound leaves no part-ended.txt and is
  // scored on every write it made after its acts. The fake's hold, which this check never takes
  // away, keeps the session streaming past the abort. The control: in rpc_part, the line
  // `rpc_part_end 'each act of the case was made'` moved below `rpc_wait "$1" "$2"`, with the
  // wait's failure returned before it.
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

  // Catches: the reminders of a run held at its bound by an armed reminder counted in the run's
  // sessions/ where Oh My Pi keeps its session elsewhere (rpc_sessions): an owner's question turn,
  // which resumes the owner's transcript in the owner's run's sessions/, wrote "after 0 reminders"
  // to question/held.txt however many its transcript held. The fake writes its plan's reminders
  // into the --session-dir launch_rpc gave it. The controls: rpc_reminders reading "$R/sessions",
  // which fails the first run; and reading "$rpc_sessions" alone, which fails the second.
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

  // Catches: a write of where the planning part ended that fails while the run goes on to the
  // question and exit=0: with no part-ended.txt the scorer reads every write the owner made, its
  // answer to the question among them, as the part's (run-files.ts partEndOf). The check makes a
  // directory at the file's path, which fails that file's write, and answers "not done", so the
  // part ends at the turn's end and nothing of the session is left running once the run fails.
  // The controls, one for each row: in rpc.sh rpc_part_end, that file's `|| fail ...` taken off
  // its write.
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

  // Catches: a look at a run's end that waits out rpc_poll once the turn has ended, as launch_rpc's
  // sleep of rpc_poll between two looks did: a scored run sat up to 10 s past its last turn. The
  // frame loop wakes the look at each agent_end (rpc_rest), so the get_state that confirms the end
  // follows the agent_end at once; with rpc_poll at 20 s and a 2 s turn, a look that slept would
  // send it about 18 s after. rpc_end removes the wake FIFO, so a run's pack has none to leave out.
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

  // Catches: a background catch-up publisher that fails with nobody reading its status, as
  // rpc_end's `wait … || true` read it: the owner gets no catch-up, no turn starts, and the run
  // waits out its whole bound to end exit=bound as "no turn started", its cause only in
  // logs/notice.log. The look at the run's end reads the publisher's exit, so its failure fails the
  // run at once, naming that log. The control: the look without that check, under which this run
  // waits its 30 s bound and ends exit=bound.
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
