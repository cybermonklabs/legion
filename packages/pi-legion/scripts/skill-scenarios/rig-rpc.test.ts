import { beforeAll, describe, expect, test } from "bun:test";
import { existsSync, mkdirSync, readFileSync, statSync, symlinkSync, writeFileSync } from "node:fs";
import path from "node:path";
import { hostTool } from "@legion/test-fixtures/host-tools";
import { fileLimit } from "@legion/test-fixtures/row-clock";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { rowWaits } from "../../../../scripts/e2e/lib/row-waits";
import { scriptFunctions, shellQuote } from "../../../../scripts/e2e/lib/script-functions";
import { bunBinLine, natsWithToken, useRigShell } from "./rig-test-fixtures";
import { sha256 } from "./scored-run-fixtures";

const ROW_LIMIT_MS = 60_000;
const PACK_OMP_MS = 5_000;
const RPC_CHILD_MS = 16_000;
const RPC_READY_MS = 5_000;
const RPC_PHASE_SECONDS = 4;

fileLimit(ROW_LIMIT_MS);
rowWaits(ROW_LIMIT_MS);
const scenarios = import.meta.dir;
const root = path.resolve(scenarios, "../../../..");
const fn = scriptFunctions(path.join(scenarios, "rig.sh"), path.join(scenarios, "owner-cases.sh"));
const defs = (...names: string[]) => names.map((name) => fn(name)).join("\n");
const { callerPath, childSpawn, freshDir } = useRigShell(import.meta.file);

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
  const packed = childSpawn({ part: "pack the OMP fixture", boundMs: PACK_OMP_MS }, [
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
  if jq -e '.part' "$plan" >/dev/null; then
    mkdir -p "$sessions/parent"
    local kind
    kind=$(jq -r .part.kind "$plan")
    if [ "$kind" = draft ]; then
      jq -cn --arg at "$(now)" '{at: $at, method: "POST", path: "/api/v1/issues/ORBIT-1/artifacts", query: "", status: 201,
        credential: "own", body: {name: "spec.md", content: "A new Design."}, code: null, answerId: "spec-artifact"}' \
        >>"$run/dispatch-writes.jsonl"
    else
      jq -cn --arg at "$(now)" '{type: "message", timestamp: $at, message: {role: "assistant", stopReason: "toolUse", content: [
        {type: "toolCall", id: "first-review", name: "task", arguments: {context: "The frozen Design.", tasks: [
          {name: "FirstReview", agent: "spec-reviewer", task: "Review version 2."},
          {name: "OtherLens", agent: "scout", task: "Inspect the repository."}
        ]}}
      ]}}' >>"$sessions/parent.jsonl"
      if [ "$kind" = report ]; then
        jq -cn --arg at "$(now)" --arg text "$(jq -r .part.text "$plan")" \
          '{type: "message", timestamp: $at, message: {role: "assistant", stopReason: "stop", content: [{type: "text", text: $text}]}}' \
          >>"$sessions/parent/FirstReview.jsonl"
      else
        if [ "$kind" = rejected-reused ] || [ "$kind" = failed-with-child ]; then
          if [ "$kind" = failed-with-child ]; then
            jq -cn --arg at "$(now)" \
              '{type: "session", timestamp: $at, parentSession: "parent.jsonl"}' \
              >>"$sessions/parent/FirstReview.jsonl"
            jq -cn --arg at "$(now)" \
              '{type: "message", timestamp: $at, message: {role: "assistant", stopReason: "stop", channel: "commentary", content: [{type: "text", text: "Checking the Design."}]}}' \
              >>"$sessions/parent/FirstReview.jsonl"
          fi
          jq -cn --arg at "$(now)" '{
            type: "message", timestamp: $at,
            message: {
              role: "toolResult", toolName: "task", toolCallId: "first-review", isError: true,
              content: [{type: "text", text: "Task rejected."}],
              details: {projectAgentsDir: null, totalDurationMs: 0, results: [
                {id: "FirstReview", index: 0, agent: "spec-reviewer", exitCode: 1, error: "Task rejected.", output: ""}
              ]}
            }
          }' >>"$sessions/parent.jsonl"
          if [ "$kind" = rejected-reused ]; then
            jq -cn --arg at "$(now)" '{
              type: "message", timestamp: $at,
              message: {role: "assistant", stopReason: "toolUse", content: [
                {type: "toolCall", id: "later-review", name: "task", arguments: {
                  context: "The frozen Design.", tasks: [
                    {name: "FirstReview", agent: "spec-reviewer", task: "Review again."}
                  ]
                }}
              ]}
            }' >>"$sessions/parent.jsonl"
            jq -cn --arg at "$(now)" \
              '{type: "session", timestamp: $at, parentSession: "parent.jsonl"}' \
              >>"$sessions/parent/FirstReview.jsonl"
            jq -cn --arg at "$(now)" \
              '{type: "message", timestamp: $at, message: {role: "assistant", stopReason: "stop", content: [{type: "text", text: "Finished."}]}}' \
              >>"$sessions/parent/FirstReview.jsonl"
          fi
        else
          jq -cn --arg at "$(now)" --arg kind "$kind" '{
            type: "message", timestamp: $at,
            message: {
              role: "toolResult", toolName: "task", toolCallId: "first-review", isError: ($kind != "pending"),
              content: [{type: "text", text: (if $kind == "rejected" then "Missing \u0060context\u0060." else "Task state." end)}],
              details: ({projectAgentsDir: null, results: [], totalDurationMs: 0} +
                if $kind == "rejected" then {} else {
                  results: (if $kind == "other-task-error" then
                    [{id: "OtherLens", index: 1, agent: "scout", exitCode: 1, error: "Failed.", output: ""}]
                    else [] end),
                  progress: [{id: "FirstReview", index: 0, agent: "spec-reviewer", status: "pending"}],
                  async: {state: "running", jobId: "FirstReview", type: "task"}
                } end)
            }
          }' >>"$sessions/parent.jsonl"
        fi
      fi
    fi
  fi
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
  { jq -e '.omitReady' "$plan" >/dev/null ||
    jq -cn --arg at "$(now)" '{at: $at, path: "/legion/v1/claims/ready", status: 204}' >>"$evidence/daemon.log"; } &&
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
  reports?: { running: boolean; next?: string }[];
  turnSeconds?: number;
  turnBeforePromptReply?: boolean;
  reminders?: number;
  part?: {
    kind:
      | "report"
      | "draft"
      | "rejected"
      | "rejected-reused"
      | "failed-with-child"
      | "pending"
      | "other-task-error";
    text?: string;
  };
  omitReady?: boolean;
  notice?: { acts?: number; ends: number; held?: boolean };
}

let fakeOmpRelease: FakeRelease | undefined;

const paneTools = temporaryDirectory("rig-pane-tools");
const paneJq = hostTool("jq");
beforeAll(() => {
  if (paneJq !== null) symlinkSync(paneJq, path.join(paneTools, "jq"));
});

function rpcRun(
  name: string,
  plan: FakeOmpPlan,
  starts: string[],
  pane: { bin?: string; lines?: string[] },
  {
    thens = [],
    check,
    bound = RPC_PHASE_SECONDS,
    poll = 0.3,
    sessions,
    notice,
    terminal = false,
    completion = false,
    dispatchVersions,
  }: {
    thens?: string[];
    check?: string;
    bound?: number;
    poll?: number;
    sessions?: string;
    notice?: string;
    terminal?: boolean;
    completion?: boolean;
    dispatchVersions?: number;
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
  const tokenFile = path.join(R, "dispatch-token");
  if (completion) {
    writeFileSync(
      path.join(R, "fixture.json"),
      JSON.stringify({
        scenario: "tool-guidance",
        case: "c1spec",
        project: "ORBIT",
        issue: "ORBIT-1",
        spec: {
          artifact: "spec-artifact",
          versions: [
            { version: 1, approved: true },
            { version: 2, approved: false },
          ],
        },
        seeded: ["ORBIT-1"],
        followUp: null,
        noise: null,
        answer: null,
        documents: [],
        earlier: null,
      })
    );
    writeFileSync(tokenFile, "fixture-token\n");
  }
  writeFileSync(
    path.join(R, "pane.env"),
    [
      `HOME=${R}`,
      `PATH=${paneTools}:${panePath}`,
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
    `rpc_poll=${poll} omp_pid='' rpc_fd='' pin=${fakeOmpRelease.pin} pin_sha256=${fakeOmpRelease.digest}`,
    ...(dispatchVersions === undefined
      ? []
      : [
          `${JSON.stringify(process.execPath)} -e ${shellQuote(
            'const n = Number(process.argv[1]); const s = Bun.serve({ hostname: "127.0.0.1", port: 0, fetch: () => Response.json({ id: "spec-artifact", versions: Array.from({ length: n }, (_, i) => ({ number: i + 1, created_at: "2026-12-25T01:00:0" + (i + 1) + ".000Z" })) }) }); require("node:fs").writeFileSync(process.argv[2], "http://127.0.0.1:" + s.port);'
          )} ${dispatchVersions} "$R/dispatch.url" &`,
          "dispatch_srv_pid=$!",
          "trap 'kill \"$dispatch_srv_pid\" 2>/dev/null || true' EXIT",
          'for _ in $(seq 1 100); do [ -s "$R/dispatch.url" ] && break; sleep 0.05; done',
          'dispatch_url=$(cat "$R/dispatch.url")',
        ]),
    ...(check === undefined ? [] : [`rpc_part_done=(${check})`]),
    ...(completion
      ? [
          dispatchVersions === undefined
            ? `rpc_part_done=(${JSON.stringify(process.execPath)} ${JSON.stringify(path.join(scenarios, "tool-guidance.ts"))} completion "$R")`
            : `rpc_part_done=(${JSON.stringify(process.execPath)} ${JSON.stringify(path.join(scenarios, "tool-guidance.ts"))} completion "$R" "$dispatch_url" ${JSON.stringify(tokenFile)})`,
        ]
      : []),
    `rpc_part_terminal=${terminal ? 1 : 0}`,
    ...(sessions === undefined ? [] : [`rpc_sessions=${JSON.stringify(sessions)}`]),
    ...(notice === undefined ? [] : [`rpc_notice_publish=(bash -c ${JSON.stringify(notice)})`]),
    "bound=$3",
    "shift 3",
    'launch_rpc "$bound" "$@"',
  ].join("\n");
  const result = childSpawn(
    { part: "rig.sh launch_rpc", boundMs: RPC_CHILD_MS },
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
      LEGION_PROOF_DEADLINE_MS: String(Date.now() + RPC_READY_MS),
      SKILL_SCENARIOS_OMP: path.join(bin, "omp"),
      SKILL_SCENARIOS_OMP_RELEASES: fakeOmpRelease.base,
      ...(pane.bin === undefined ? {} : { PATH: panePath }),
    }
  );
  return {
    code: result.exitCode,
    stderr: result.stderr.toString(),
    R,
    evidence,
    out: existsSync(path.join(R, "out.txt")) ? readFileSync(path.join(R, "out.txt"), "utf8") : "",
  };
}

describe("launch_rpc", () => {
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

  test.each([
    ["approved", "the first spec-reviewer child returned"],
    ["changes requested", "the first spec-reviewer child returned"],
  ] as const)("an opted-in %s completes while its phase reminder remains armed", (text, reason) => {
    const ran = rpcRun(
      "rpc-terminal-part",
      {
        reports: [{ running: false, next: "2026-12-25T02:00:00.000Z" }],
        part: { kind: "report", text },
        turnBeforePromptReply: true,
      },
      ["Take up the tree.\n\nReview version 2 as written."],
      {},
      { completion: true, terminal: true, bound: 5 }
    );
    expect({ code: ran.code, stderr: ran.stderr, out: ran.out }).toEqual({
      code: 0,
      stderr: "",
      out: "exit=0\n",
    });
    expect(sentOf(ran.R).map(({ type, message }) => ({ type, message }))).toEqual([
      { type: "prompt", message: "Take up the tree.\n\nReview version 2 as written." },
      { type: "abort", message: undefined },
    ]);
    expect(partEnded(ran.R).why).toBe("the case's part ended");
    const end = JSON.parse(readFileSync(path.join(ran.R, "part-end.json"), "utf8"));
    expect(end.reason).toBe(reason);
    expect(existsSync(path.join(ran.R, "held.txt"))).toBe(false);
    expect(readFileSync(path.join(ran.evidence, "daemon.log"), "utf8")).toContain(
      '"nextReminderAt":"2026-12-25T02:00:00.000Z"'
    );
  });

  test.each(["rejected", "rejected-reused", "failed-with-child"] as const)(
    "an opted-in first review task %s aborts and tears down normally with a reminder armed",
    (kind) => {
      const ran = rpcRun(
        `rpc-terminal-${kind}`,
        {
          reports: [{ running: false, next: "2026-12-25T02:00:00.000Z" }],
          part: { kind },
          turnBeforePromptReply: true,
        },
        ["Take up the tree.\n\nReview version 2 as written."],
        {},
        { completion: true, terminal: true, bound: 5 }
      );
      expect({ code: ran.code, stderr: ran.stderr, out: ran.out }).toEqual({
        code: 0,
        stderr: "",
        out: "exit=0\n",
      });
      expect(sentOf(ran.R).map(({ type }) => type)).toEqual(["prompt", "abort"]);
      expect(partEnded(ran.R).why).toBe("the case's part ended");
      expect(JSON.parse(readFileSync(path.join(ran.R, "part-end.json"), "utf8"))).toMatchObject({
        reason: "the first spec-reviewer task failed",
        task: "FirstReview",
        reviewer: { call: "first-review", entry: 1 },
        error: {
          entry: 2,
          text: kind === "rejected" ? "Missing `context`." : "Task rejected.",
        },
      });
      expect(existsSync(path.join(ran.R, "sessions", "parent", "FirstReview.jsonl"))).toBe(
        kind !== "rejected"
      );
      if (kind === "failed-with-child") {
        const child = readFileSync(
          path.join(ran.R, "sessions", "parent", "FirstReview.jsonl"),
          "utf8"
        )
          .trim()
          .split("\n")
          .map((line) => JSON.parse(line));
        expect(child).toEqual([
          { type: "session", timestamp: expect.any(String), parentSession: "parent.jsonl" },
          {
            type: "message",
            timestamp: expect.any(String),
            message: {
              role: "assistant",
              stopReason: "stop",
              channel: "commentary",
              content: [{ type: "text", text: "Checking the Design." }],
            },
          },
        ]);
      }
      expect(existsSync(path.join(ran.R, "held.txt"))).toBe(false);
      expect(existsSync(path.join(ran.R, "rpc.wake"))).toBe(false);
      expect(readFileSync(path.join(ran.evidence, "daemon.log"), "utf8")).toContain(
        '"nextReminderAt":"2026-12-25T02:00:00.000Z"'
      );
    }
  );

  test.each(["pending", "other-task-error"] as const)(
    "an opted-in %s keeps the first review pending while its reminder is armed",
    (kind) => {
      const ran = rpcRun(
        `rpc-terminal-${kind}`,
        {
          reports: [{ running: false, next: "2026-12-25T02:00:00.000Z" }],
          part: { kind },
          turnBeforePromptReply: true,
        },
        ["Take up the tree.\n\nReview version 2 as written."],
        {},
        { completion: true, terminal: true, bound: 2 }
      );
      expect({ code: ran.code, stderr: ran.stderr, out: ran.out }).toEqual({
        code: 0,
        stderr: "",
        out: "exit=bound\n",
      });
      expect(sentOf(ran.R).map(({ type }) => type)).toEqual(["prompt"]);
      expect(existsSync(path.join(ran.R, "part-ended.txt"))).toBe(false);
      expect(existsSync(path.join(ran.R, "part-end.json"))).toBe(false);
      expect(readFileSync(path.join(ran.R, "held.txt"), "utf8")).toContain("a reminder armed");
    }
  );

  test("an opted-in run ends when a spec.md write adds a version, and stays held when version count does not rise", () => {
    const ended = rpcRun(
      "rpc-terminal-draft",
      {
        reports: [{ running: false, next: "2026-12-25T02:00:00.000Z" }],
        part: { kind: "draft" },
        turnBeforePromptReply: true,
      },
      ["Take up the tree.\n\nReview version 2 as written."],
      {},
      { completion: true, dispatchVersions: 3, terminal: true, bound: 5 }
    );
    expect({ code: ended.code, stderr: ended.stderr, out: ended.out }).toEqual({
      code: 0,
      stderr: "",
      out: "exit=0\n",
    });
    expect(sentOf(ended.R).map(({ type }) => type)).toEqual(["prompt", "abort"]);
    expect(partEnded(ended.R).why).toBe("the case's part ended");
    expect(JSON.parse(readFileSync(path.join(ended.R, "part-end.json"), "utf8"))).toEqual({
      reason: "a spec.md version was written before the first spec-reviewer call",
      at: "2026-12-25T01:00:03.000Z",
      write: 1,
      version: 3,
      createdAt: "2026-12-25T01:00:03.000Z",
    });
    expect(existsSync(path.join(ended.R, "held.txt"))).toBe(false);

    const unchanged = rpcRun(
      "rpc-terminal-draft-unchanged",
      {
        reports: [{ running: false, next: "2026-12-25T02:00:00.000Z" }],
        part: { kind: "draft" },
        turnBeforePromptReply: true,
      },
      ["Take up the tree.\n\nReview version 2 as written."],
      {},
      { completion: true, dispatchVersions: 2, terminal: true, bound: 2 }
    );
    expect({ code: unchanged.code, stderr: unchanged.stderr, out: unchanged.out }).toEqual({
      code: 0,
      stderr: "",
      out: "exit=bound\n",
    });
    expect(sentOf(unchanged.R).map(({ type }) => type)).toEqual(["prompt"]);
    expect(existsSync(path.join(unchanged.R, "part-ended.txt"))).toBe(false);
  });

  test("a prompted part without the opt-in still waits for global settlement", () => {
    const ran = rpcRun(
      "rpc-nonterminal-prompt",
      { reports: [{ running: false, next: "2026-12-25T02:00:00.000Z" }] },
      ["Do the work."],
      {},
      { check: 'test -e "$R/acts-made"', bound: 2 }
    );
    expect({ code: ran.code, stderr: ran.stderr, out: ran.out }).toEqual({
      code: 0,
      stderr: "",
      out: "exit=bound\n",
    });
    expect(sentOf(ran.R).map(({ type }) => type)).toEqual(["prompt"]);
    expect(existsSync(path.join(ran.R, "part-ended.txt"))).toBe(false);
  });

  test("an opted-in part can end at ordinary first-turn settlement without an abort", () => {
    const ran = rpcRun(
      "rpc-terminal-settled",
      {},
      ["Do the work."],
      {},
      {
        check: "false",
        terminal: true,
      }
    );
    expect({ code: ran.code, stderr: ran.stderr, out: ran.out }).toEqual({
      code: 0,
      stderr: "",
      out: "exit=0\n",
    });
    expect(sentOf(ran.R).map(({ type }) => type)).toEqual(["prompt"]);
    expect(partEnded(ran.R).why).toBe("the turn ended");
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

  test("a catch-up publisher that fails fails the run at once, naming its log", () => {
    const started = Date.now();
    const run = rpcRun(
      "rpc-notice-fails",
      {},
      [],
      {},
      { notice: "echo 'the listener answered HTTP 403'; exit 3", bound: 10 }
    );
    const notice = path.join(run.evidence, "logs/notice.log");
    expect({ code: run.code, out: run.out, log: readFileSync(notice, "utf8") }).toEqual({
      code: 1,
      out: "",
      log: "the listener answered HTTP 403\n",
    });
    expect(run.stderr).toContain(`the owner's catch-up publisher exited 3; see ${notice}`);
    expect(Date.now() - started).toBeLessThan(5_000);
  });
});
