import { afterAll, beforeAll, expect, test } from "bun:test";
import { Buffer } from "node:buffer";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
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

test("the A2 verification has no soft line break in its after-merge check", () => {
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
  const check = /^:::check\{[^\n]*when="after_merge"\}\n([^\n]*)\n:::$/m.exec(markdown);
  expect(check, markdown).not.toBeNull();
  expect(check?.[1], markdown).toContain("30 seconds");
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
