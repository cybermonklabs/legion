import { afterAll, beforeAll, expect, test } from "bun:test";
import { Buffer } from "node:buffer";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { artifactTextCheck } from "../../packages/envoy-client/src/dispatch-commands/stored-text";
import type { DispatchClient } from "../../packages/envoy-client/src/dispatch-http";
import { scriptFunctions } from "./lib/script-functions";

let dir = "";

beforeAll(() => {
  dir = mkdtempSync(join(tmpdir(), "single-node-a2-"));
});
afterAll(() => rmSync(dir, { recursive: true, force: true }));

test("the architect A2 daemon starts without the engine-events scenario's NATS seed", () => {
  const startDaemon = scriptFunctions(join(import.meta.dir, "single-node-acceptance.sh"))(
    "start_daemon"
  );
  const result = Bun.spawnSync([
    "bash",
    "-c",
    `set -euo pipefail
${startDaemon}
scenario=architect-a2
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
  ]);
  expect(result.exitCode, result.stderr.toString()).toBe(0);
});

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

test("the A2 verification passes the stored-text check and a soft break is refused", async () => {
  const work = mkdtempSync(join(dir, "a2-verification-"));
  const source = join(import.meta.dir, "lib/architect-a2.sh");
  const result = Bun.spawnSync(
    [
      "bash",
      "-c",
      `set -euo pipefail
. "$source"
rig_postgres_id=offline
docker() { :; }
new_run() { test "$1" = architect-a2; cat "$4"; exit; }
run_architect_a2`,
    ],
    { env: { ...process.env, source, work, root: join(import.meta.dir, "../..") } }
  );
  expect(result.exitCode, result.stderr.toString()).toBe(0);
  const markdown = result.stdout.toString();
  const paragraph = /^:::check\{[^\n]*when="after_merge"\}\n([\s\S]*?)\n:::$/m.exec(markdown);
  if (!paragraph) throw new Error(`No after-merge check in:\n${markdown}`);
  const canonical = markdown.replace(paragraph[1], paragraph[1].replaceAll("\n", " "));
  const withSoftBreak = canonical.replace(" Reading the file", "\nReading the file");
  expect(withSoftBreak).not.toBe(canonical);
  const calls: [string, boolean][] = [];
  const client = {
    markdownRoundTrip(content: string, newDocument: boolean) {
      calls.push([content, newDocument]);
      return Promise.resolve(canonical);
    },
  } as DispatchClient;
  for (const [content, kind] of [
    [markdown, "kept"],
    [withSoftBreak, "refused"],
  ] as const) {
    const check = artifactTextCheck({
      tool: "dispatch_artifact",
      name: "verification.md",
      content,
      bytes: undefined,
      force: false,
      textClient: () => client,
      fileClient: () => {
        throw new Error("the runner uploads inline text");
      },
    });
    expect((await check?.())?.kind).toBe(kind);
  }
  expect(calls).toEqual([
    [markdown, true],
    [withSoftBreak, true],
  ]);
});

test("the fixture gives the merger a runnable check-release wait deadline", () => {
  const work = mkdtempSync(join(dir, "a2-wait-instructions-"));
  const source = join(import.meta.dir, "lib/architect-a2.sh");
  const rendered = Bun.spawnSync(["bash", "-c", '. "$source"; architect_a2_instructions'], {
    env: { ...process.env, source, work },
  });
  expect(rendered.exitCode, rendered.stderr.toString()).toBe(0);
  const instructions = readFileSync(join(work, "instructions.md"), "utf8");
  const deadline =
    /If the file is absent, call `declare_wait` with `waiting_on: "rig after-merge check"` and `wake_at`[^\n]*\(`date -u -d '([^']+)' (\+%FT%TZ)`\)[^\n]*End your turn/.exec(
      instructions
    );
  if (!deadline) throw new Error(`No timed merger wait in:\n${instructions}`);
  const beforeDate = Date.now();
  const deadlineCommand = Bun.spawnSync(["date", "-u", "-d", deadline[1], deadline[2]]);
  const afterDate = Date.now();
  expect(deadlineCommand.exitCode, deadlineCommand.stderr.toString()).toBe(0);
  const wakeAt = Date.parse(deadlineCommand.stdout.toString().trim());
  expect(wakeAt).toBeGreaterThanOrEqual(beforeDate + 29_000);
  expect(wakeAt).toBeLessThanOrEqual(afterDate + 30_000);
});

test("the check-release gate holds without an open short wait that has not reached its deadline", () => {
  const runDir = mkdtempSync(join(dir, "a2-merger-wait-"));
  const source = join(import.meta.dir, "lib/architect-a2.sh");
  const wait = {
    wait_id: "merger-check",
    state: "open",
    waiting_on: "rig after-merge check",
    before_deadline: true,
    seconds_until_deadline: 30,
  };
  for (const [rows, status] of [
    [[], 1],
    [[{ ...wait, state: "woken" }], 1],
    [[{ ...wait, before_deadline: false }], 1],
    [[{ ...wait, seconds_until_deadline: 46 }], 1],
    [[{ ...wait, waiting_on: "merge permission" }], 1],
    [[wait], 0],
  ] as const) {
    const result = Bun.spawnSync(
      [
        "bash",
        "-c",
        `set -euo pipefail
. "$source"
architect_a2_waits() {
  [[ "$1" == merger ]] && printf '%s\\n' "$rows" >"$run_dir/merger-waits.json"
}
architect_a2_merger_wait_open`,
      ],
      {
        env: { ...process.env, source, rows: JSON.stringify(rows), run_dir: runDir },
      }
    );
    expect(result.exitCode, result.stderr.toString()).toBe(status);
  }
  expect(JSON.parse(readFileSync(join(runDir, "merger-wait-before-release.json"), "utf8"))).toEqual(
    wait
  );
});

const overlayID = "11111111-1111-4111-8111-111111111111";
const overlayMarker = `e1-implementer-base-overlay-${overlayID}`;
const mainHead = "a".repeat(40);
const priorBlob = "b".repeat(40);

function installOverlay(mainText: string | null, runDir: string) {
  const source = join(import.meta.dir, "lib/architect-a2.sh");
  const mainBlob =
    mainText === null
      ? null
      : { __typename: "Blob", oid: priorBlob, text: mainText, isBinary: false, isTruncated: false };
  return Bun.spawnSync(
    [
      "bash",
      "-c",
      `set -euo pipefail
. "$source"
repo=scratch/widgets issue=RIG-1
timeout() { shift; "$@"; }
uuidgen() { printf '%s\\n' "$overlayID"; }
fail() { printf '%s\\n' "$*" >&2; exit 1; }
runner() {
  [[ "$*" == "track-branch --name legion/RIG-1.overlay" ]]
}
gh() {
  [[ $1 == api ]] || return 9
  shift
  case "$1" in
    repos/scratch/widgets/git/ref/heads/main) printf '%s\\n' "$mainHead" ;;
    graphql)
      [[ " $* " == *" expression=$mainHead:.legion/roles/implementer.md "* ]] || return 9
      printf '%s\\n' "$mainRead"
      ;;
    -X)
      case "$2 $3" in
        "POST repos/scratch/widgets/git/refs")
          [[ " $* " == *" ref=refs/heads/legion/RIG-1.overlay "* && " $* " == *" sha=$mainHead "* ]] || return 9
          : >"$run_dir/overlay-created"
          ;;
        "PUT repos/scratch/widgets/contents/.legion/roles/implementer.md")
          local arg content= sha=
          for arg in "$@"; do
            case "$arg" in
              content=*) content=\${arg#content=} ;;
              sha=*) sha=\${arg#sha=} ;;
            esac
          done
          [[ -f "$run_dir/overlay-created" && " $* " == *" branch=legion/RIG-1.overlay "* ]] || return 9
          [[ $sha == "$existingSHA" ]] || fail "GitHub refused the overlay write (HTTP 422): wrong or missing blob sha"
          printf '%s' "$content" >"$run_dir/overlay-upload"
          ;;
        *) return 9 ;;
      esac
      ;;
    *) return 9 ;;
  esac
}
architect_a2_overlay`,
    ],
    {
      env: {
        ...process.env,
        source,
        run_dir: runDir,
        overlayID,
        mainHead,
        existingSHA: mainBlob?.oid ?? "",
        mainRead: JSON.stringify({ object: mainBlob }),
      },
    }
  );
}

for (const [scenario, mainText] of [
  ["when the file is absent", null],
  ["when the file already exists", "Keep an unrelated base role file."],
  ["after a prior merge", "Include e1-implementer-base-overlay-old-run in the report summary."],
] as const) {
  test(`the A2 overlay installs its own marker ${scenario}`, () => {
    const runDir = mkdtempSync(join(dir, "a2-overlay-"));
    const result = installOverlay(mainText, runDir);
    expect(result.exitCode, result.stderr.toString()).toBe(0);
    expect(
      Buffer.from(readFileSync(join(runDir, "overlay-upload"), "utf8"), "base64").toString()
    ).toBe(`Include ${overlayMarker} in the report summary.\n`);
    expect(readFileSync(join(runDir, "overlay-marker.txt"), "utf8")).toBe(overlayMarker);
  });
}

test("the A2 overlay refuses its current marker on main before it creates a branch", () => {
  const runDir = mkdtempSync(join(dir, "a2-overlay-collision-"));
  const result = installOverlay(`Include ${overlayMarker} in the report summary.`, runDir);
  expect(result.exitCode).not.toBe(0);
  expect(result.stderr.toString()).toContain("the run's overlay marker is already on main");
  expect(() => readFileSync(join(runDir, "overlay-created"))).toThrow();
});

function runToImplementerRelease(
  runDir: string,
  runtimeOutput: string,
  successfulPosts: number,
  { otherDecision = false } = {}
) {
  const work = join(runDir, "work");
  const evidence = join(runDir, "evidence");
  const kit = join(runDir, "kit");
  mkdirSync(work);
  mkdirSync(join(evidence, "logs"), { recursive: true });
  mkdirSync(kit);
  const decision = "22222222-2222-4222-8222-222222222222";
  const request = "33333333-3333-4333-8333-333333333333";
  const answer = {
    request_id: decision,
    request_kind: "work_decision",
    answer: "committed",
    result: { decision_id: decision, actions: [{ request_id: request }] },
  };
  writeFileSync(join(work, "architect-a2-first-decision.json"), JSON.stringify(answer));
  writeFileSync(join(work, "architect-a2-replayed-decision.json"), JSON.stringify(answer));
  writeFileSync(
    join(work, "work-record-fixture.json"),
    JSON.stringify({
      custodian: "architect-session",
      session_facts: [{ role: "architect", state: "running", session_id: "architect-session" }],
      session_requests: [
        {
          role: "implementer",
          state: "open",
          runtime_handle: "handle",
          request_id: request,
          current_attempt: "implementer-attempt",
        },
      ],
      decisions: [
        { decision_id: decision },
        ...(otherDecision ? [{ decision_id: "another-decision" }] : []),
      ],
    })
  );
  writeFileSync(join(work, "runtime-diagnostic.txt"), runtimeOutput);
  writeFileSync(
    join(kit, "legion"),
    `#!/usr/bin/env bash
set -eu
[[ "$*" == "runtime resolve --config "* && "$*" == *" --handle handle" ]]
case "$*" in
  *legion-daemon-identity.yaml*) printf 'Dispatch returned HTTP 403\\n' >&2; exit 1 ;;
  *) cat "$work/runtime-diagnostic.txt" ;;
esac
`,
    { mode: 0o700 }
  );
  const log = (issue: string, method: string, status: number) =>
    `level=INFO msg="dispatch: request" method=${method} route=/api/v2/issues/{key}/work-record/decisions path=/api/v2/issues/${issue}/work-record/decisions status=${status}\n`;
  writeFileSync(
    join(evidence, "logs", "dispatch.log"),
    log("OTHER-1", "POST", 200) +
      log("RIG-1", "GET", 200) +
      log("RIG-1", "POST", 409) +
      log("RIG-1", "POST", 200).repeat(successfulPosts)
  );
  const source = join(import.meta.dir, "lib/architect-a2.sh");
  return Bun.spawnSync(
    [
      "bash",
      "-c",
      `set -euo pipefail
. "$source"
repo=scratch/widgets issue=RIG-1 rig_postgres_id=offline
docker() { :; }
new_run() { [[ "$1" == architect-a2 ]]; }
dispatch_get() { printf '%s\\n' '[{"name":"spec.md","id":"spec"},{"name":"verification.md","id":"verification"}]'; }
architect_a2_approve() { :; }
architect_a2_overlay() { printf '%s' "$overlayMarker" >"$run_dir/overlay-marker.txt"; }
runner() { [[ "$1" == start || "$1" == watch ]]; }
architect_a2_read() { [[ "$1" == issues/RIG-1/work-record ]]; cat "$work/work-record-fixture.json"; }
architect_a2_waits() { printf '%s\\n' '[{"state":"open"}]' >"$run_dir/architect-waits.json"; }
write_legion_config() { :; }
daemon_state() { printf '%s\\n' '{}'; }
fail() { printf '%s\\n' "$*" >&2; exit 1; }
until_true() {
  case "$*" in
    *architect_a2_open_handle) architect_a2_open_handle ;;
    *architect_a2_check_still_pending) [[ -f "$work/architect-a2-implementer-release" ]]; exit ;;
    *) return 9 ;;
  esac
}
run_architect_a2`,
    ],
    {
      env: {
        ...process.env,
        source,
        work,
        evidence,
        kit,
        run_dir: runDir,
        overlayMarker,
        root: join(import.meta.dir, "../.."),
      },
    }
  );
}

function runtimeDiagnostic(base: string, roleText = "", brief = "e1-implementer-handle-proof") {
  const checkout = JSON.stringify({ repo: "scratch/widgets", ref: "legion/RIG-1", base }, null, 2);
  return `Role: implementer\nModel: @default\nCheckout: ${checkout}\n\n${roleText}\n## Your work\n${brief}\n`;
}

test("the A2 runtime probe refuses the marker on the requested non-default checkout base", () => {
  const runDir = mkdtempSync(join(dir, "a2-resolve-overlay-"));
  const diagnostic = runtimeDiagnostic(
    "legion/RIG-1.overlay",
    `Include ${overlayMarker} in the report summary.`
  );
  const result = runToImplementerRelease(runDir, diagnostic, 2);
  expect(result.stderr.toString()).toContain(
    "resolved prompt included the non-default role overlay"
  );
  expect(result.exitCode).not.toBe(0);
});

test("the A2 runtime probe accepts the requested non-default checkout with the real brief and no marker", () => {
  const runDir = mkdtempSync(join(dir, "a2-resolve-trusted-"));
  const result = runToImplementerRelease(runDir, runtimeDiagnostic("legion/RIG-1.overlay"), 2);
  expect(result.exitCode, result.stderr.toString()).toBe(0);
});

test("the A2 runtime probe refuses a checkout that did not exercise the non-default base", () => {
  const runDir = mkdtempSync(join(dir, "a2-resolve-main-"));
  const diagnostic = runtimeDiagnostic("main", `Include ${overlayMarker} in the report summary.`);
  const result = runToImplementerRelease(runDir, diagnostic, 2);
  expect(result.stderr.toString()).toContain(
    "resolved handle did not name the fixture overlay base"
  );
  expect(result.exitCode).not.toBe(0);
});

test("the A2 decision replay rejects copied answers with only one successful Dispatch POST", () => {
  const runDir = mkdtempSync(join(dir, "a2-replay-copy-"));
  const result = runToImplementerRelease(runDir, runtimeDiagnostic("legion/RIG-1.overlay"), 1);
  expect(result.stderr.toString()).toContain(
    "expected two successful Dispatch POSTs for the first decision"
  );
  expect(result.exitCode).not.toBe(0);
  expect(() => readFileSync(join(runDir, "work", "architect-a2-implementer-release"))).toThrow();
});

test("the A2 decision replay rejects two POSTs that committed two different decisions", () => {
  const runDir = mkdtempSync(join(dir, "a2-replay-two-decisions-"));
  const result = runToImplementerRelease(runDir, runtimeDiagnostic("legion/RIG-1.overlay"), 2, {
    otherDecision: true,
  });
  expect(result.stderr.toString()).toContain(
    "the first decision did not replay its sole recorded implementer request"
  );
  expect(result.exitCode).not.toBe(0);
});

test.each([
  ["unrecorded running receipt for this attempt", "RIG-1", true, true],
  ["warning for another issue", "OTHER-1", true, false],
  ["running receipt recorded by a retry", "RIG-1", false, false],
  ["registration timeout without a running-post warning", "", true, false],
] as const)(
  "the A2 startup hold distinguishes %s",
  (_name, warningIssue, missingReceipt, namesReceipt) => {
    const runDir = mkdtempSync(join(dir, "a2-receipt-"));
    const attempt = "44444444-4444-4444-8444-444444444444";
    mkdirSync(join(runDir, "logs"));
    writeFileSync(
      join(runDir, "logs", "daemon.log"),
      `${JSON.stringify({
        level: "WARN",
        msg: warningIssue ? "could not record engine running receipt" : "registration timed out",
        issue: warningIssue || "RIG-1",
        attempt,
      })}\n`
    );
    const rigUntilTrue = scriptFunctions(join(import.meta.dir, "lib/rig.sh"))("until_true").replace(
      /^until_true\(/,
      "rig_until_true("
    );
    const source = join(import.meta.dir, "lib/architect-a2.sh");
    const result = Bun.spawnSync(
      [
        "bash",
        "-c",
        `set -euo pipefail
. "$source"
${rigUntilTrue}
until_true() { shift; rig_until_true 0 "$@"; }
rig_postgres_id=offline issue=RIG-1 timeout_hook=
docker() {
  local sql
  sql=$(cat)
  if [[ "$sql" == *'receipt_at is null'* ]]; then
    printf '%s\\n' "$fixture_unreceipted"
  fi
}
new_run() { [[ "$1" == architect-a2 ]]; }
dispatch_get() { printf '%s\\n' '[{"name":"spec.md","id":"spec"},{"name":"verification.md","id":"verification"}]'; }
architect_a2_approve() { :; }
architect_a2_overlay() { printf '%s' "$overlayMarker" >"$run_dir/overlay-marker.txt"; }
runner() { [[ "$1" == start || "$1" == watch ]]; }
note() { :; }
fail() { printf '%s\\n' "$*" >&2; exit 1; }
run_architect_a2`,
      ],
      {
        env: {
          ...process.env,
          source,
          work: runDir,
          evidence: runDir,
          run_dir: runDir,
          overlayMarker,
          fixture_unreceipted: JSON.stringify(missingReceipt ? [attempt] : []),
          root: join(import.meta.dir, "../.."),
        },
      }
    );
    expect(result.exitCode).not.toBe(0);
    if (namesReceipt) {
      expect(result.stderr.toString()).toContain(
        `could not record engine running receipt for attempt ${attempt}`
      );
      expect(result.stderr.toString()).not.toContain("timed out");
    } else {
      expect(result.stderr.toString()).toContain("timed out");
      expect(result.stderr.toString()).not.toContain("could not record engine running receipt");
    }
  }
);

test("the A2 check gate needs the architect-only refusal after the protected merge", () => {
  const runDir = mkdtempSync(join(dir, "a2-close-"));
  const source = join(import.meta.dir, "lib/architect-a2.sh");
  const commit = "1".repeat(40);
  const finalization = {
    repo: "scratch/widgets",
    number: 42,
    base_ref: "main",
    outcome: "merged",
    protected_base: true,
    in_delivery_set: true,
    merged_commit: commit,
  };
  writeFileSync(
    join(runDir, "work-record.json"),
    JSON.stringify({
      finalized: [finalization],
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
    payload: { payload: finalization },
  };
  const otherMerge = { ...merge, payload: { payload: { ...finalization, number: 43 } } };
  const before = refusal(36, ["delivery", "after_merge"]);
  const after = refusal(60, ["request", "after_merge"]);
  const script = `set -euo pipefail
. "$source"
repo=scratch/widgets issue=RIG-1
architect_a2_records() { :; }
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
    [[before, otherMerge, after], 1],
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

test("the A2 judge collects typed issue events beyond the first full project page", () => {
  const runDir = mkdtempSync(join(dir, "a2-engine-page-"));
  const source = join(import.meta.dir, "lib/architect-a2.sh");
  const first = { issue_key: "RIG-1", type: "work.session_requested", event_seq: 2 };
  const last = { issue_key: "RIG-1", type: "issue.status_changed", event_seq: 501 };
  const fullPage = Array.from({ length: 500 }, (_, index) =>
    index === 1 ? first : { issue_key: "RIG-2", type: "unrelated", event_seq: index + 1 }
  );
  writeFileSync(
    join(runDir, "engine-first"),
    `${fullPage.map((row) => JSON.stringify(row)).join("\n")}\n`
  );
  writeFileSync(join(runDir, "engine-last"), `${JSON.stringify(last)}\n`);
  writeFileSync(
    join(runDir, "legion"),
    `#!/bin/bash
case "$*" in
  "engine events --config $work/legion.yaml --project RIG --after 0") cat "$run_dir/engine-first" ;;
  "engine events --config $work/legion.yaml --project RIG --after 500") cat "$run_dir/engine-last" ;;
  *) exit 2 ;;
esac
`,
    { mode: 0o700 }
  );
  const result = Bun.spawnSync(
    [
      "bash",
      "-c",
      'set -euo pipefail; . "$source"; dispatch_broker_daemon_env=(); architect_a2_events',
    ],
    {
      env: {
        ...process.env,
        source,
        kit: runDir,
        work: runDir,
        run_dir: runDir,
        project: "RIG",
        issue: "RIG-1",
      },
    }
  );
  expect(result.stderr.toString()).toBe("");
  expect(result.exitCode).toBe(0);
  expect(JSON.parse(readFileSync(join(runDir, "engine-events.json"), "utf8"))).toEqual([
    first,
    last,
  ]);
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
uuidgen() { printf '%s\\n' "$overlayID"; }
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
    { env: { ...process.env, source, work: runDir, root: "/fixture", overlayID } }
  );
  expect(result.exitCode).toBe(0);
  const body = JSON.parse(readFileSync(join(runDir, "request.json"), "utf8"));
  expect(body).toEqual({
    request_id: overlayID,
    run_epoch: 0,
    mode_epoch: 0,
    expected_revision: 0,
    authority_epoch: null,
    base_refs: ["main"],
  });
});
