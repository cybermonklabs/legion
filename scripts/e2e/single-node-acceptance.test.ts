import { expect, test } from "bun:test";
import { Buffer } from "node:buffer";
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { artifactTextCheck } from "../../packages/envoy-client/src/dispatch-commands/stored-text";
import type { DispatchClient } from "../../packages/envoy-client/src/dispatch-http";
import { scriptFunctions } from "./lib/script-functions";

const scratch = temporaryDirectories("single-node-a2");
const library = join(import.meta.dir, "lib/architect-a2.sh");
const root = join(import.meta.dir, "../..");

function bash(script: string, env: Record<string, string>) {
  const result = Bun.spawnSync(["bash", "-c", `set -euo pipefail\n. "$library"\n${script}`], {
    env: { ...process.env, library, root, ...env },
  });
  return {
    exitCode: result.exitCode,
    stdout: result.stdout.toString(),
    stderr: result.stderr.toString(),
  };
}

test("the A2 GitHub reader's reported port reaches Dispatch", () => {
  const evidence = scratch("github");
  mkdirSync(join(evidence, "logs"));
  const reportPort = scriptFunctions(join(import.meta.dir, "lib/report-port.sh"))("report_port");
  const result = bash(
    `${reportPort}
kit=/candidate-kit repo=scratch/widgets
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
architect_a2_start_dispatch`,
    { evidence }
  );
  expect(result.stderr).toBe("");
  expect(result.exitCode).toBe(0);
  expect(result.stdout).toBe("45678\nhttp://127.0.0.1:45678\n");
});

test("the A2 verification paragraph is one physical line, and a soft break is refused", async () => {
  const work = scratch("verification");
  const rendered = bash("architect_a2_documents", { work });
  expect(rendered.stderr).toBe("");
  expect(rendered.exitCode).toBe(0);
  const markdown = readFileSync(join(work, "verification.md"), "utf8");
  const paragraph = /^:::check\{[^\n]*when="after_merge"\}\n([^\n]*)\n:::$/m.exec(markdown);
  if (!paragraph) throw new Error(`No one-line after-merge check in:\n${markdown}`);
  const withSoftBreak = markdown.replace(" Reading the file", "\nReading the file");
  expect(withSoftBreak).not.toBe(markdown);
  const calls: [string, boolean][] = [];
  const client = {
    markdownRoundTrip(content: string, newDocument: boolean) {
      calls.push([content, newDocument]);
      return Promise.resolve(markdown);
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

test("the instructions name the close answer file the driver's gate reads and the merger's two waits", () => {
  const work = scratch("instructions");
  const rendered = bash("architect_a2_instructions", { work });
  expect(rendered.exitCode).toBe(0);
  const instructions = readFileSync(join(work, "instructions.md"), "utf8");
  expect(instructions).toContain("`$LEGION_E2E_RUN/architect-a2-close-pending.json`");
  expect(readFileSync(library, "utf8")).toContain('"$work/architect-a2-close-pending.json"');
  expect(instructions).toContain("wait for `pull_request.finalized`");
  expect(instructions).toContain("until the proof driver's message says it is released");
  expect(instructions).toContain("request one tester session");
});

const overlayID = "11111111-1111-4111-8111-111111111111";
const overlayMarker = `a2-implementer-base-overlay-${overlayID}`;
const mainHead = "a".repeat(40);
const priorBlob = "b".repeat(40);

function installOverlay(
  mainText: string | null,
  runDir: string,
  uuid = `printf '%s\\n' "$overlayID"`
) {
  const mainBlob =
    mainText === null
      ? null
      : { __typename: "Blob", oid: priorBlob, text: mainText, isBinary: false, isTruncated: false };
  return bash(
    `repo=scratch/widgets issue=RIG-1
timeout() { shift; "$@"; }
uuidgen() { ${uuid}; }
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
    {
      run_dir: runDir,
      overlayID,
      mainHead,
      existingSHA: mainBlob?.oid ?? "",
      mainRead: JSON.stringify({ object: mainBlob }),
    }
  );
}

for (const [scenario, mainText] of [
  ["when the file is absent", null],
  ["when the file already exists", "Keep an unrelated base role file."],
  ["after a prior merge", "Include a2-implementer-base-overlay-old-run in the report summary."],
] as const) {
  test(`the A2 overlay installs its own marker ${scenario}`, () => {
    const runDir = scratch("overlay");
    const result = installOverlay(mainText, runDir);
    expect(result.stderr).toBe("");
    expect(result.exitCode).toBe(0);
    expect(
      Buffer.from(readFileSync(join(runDir, "overlay-upload"), "utf8"), "base64").toString()
    ).toBe(`Include ${overlayMarker} in the report summary.\n`);
    expect(readFileSync(join(runDir, "overlay-marker.txt"), "utf8")).toBe(overlayMarker);
  });
}

test("the A2 overlay refuses its current marker on main before it creates a branch", () => {
  const runDir = scratch("overlay-collision");
  const result = installOverlay(`Include ${overlayMarker} in the report summary.`, runDir);
  expect(result.exitCode).not.toBe(0);
  expect(result.stderr).toContain("the run's overlay marker is already on main");
  expect(existsSync(join(runDir, "overlay-created"))).toBe(false);
});

test("each run takes a fresh overlay marker", () => {
  const counter = join(scratch("uuids"), "drawn");
  const draw = `printf x >>"${counter}"; printf '%s-%s\\n' "$overlayID" "$(wc -c <"${counter}")"`;
  const markers = ["first", "second"].map((name) => {
    const runDir = scratch(`overlay-${name}`);
    expect(installOverlay(null, runDir, draw).exitCode).toBe(0);
    return readFileSync(join(runDir, "overlay-marker.txt"), "utf8");
  });
  expect(markers).toEqual([`${overlayMarker}-1`, `${overlayMarker}-2`]);
});

test("the A2 setup sets the project's default mode and sends main as the protected base", () => {
  const work = scratch("setup");
  const result = bash(
    `evidence=$work project=RIG repo=scratch/widgets dispatch_base=http://fixture
dispatch_human() { printf '%s\\n' '{"token":"fixture-operator"}'; }
architect_a2_operator() { printf '%s\\n' "$*" >"$work/operator-args"; }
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
    { work }
  );
  expect(result.stderr).toBe("");
  expect(result.exitCode).toBe(0);
  expect(readFileSync(join(work, "operator-args"), "utf8")).toBe(
    "project-update --project RIG --default-mode a2\n"
  );
  expect(JSON.parse(readFileSync(join(work, "request.json"), "utf8"))).toEqual({
    base_refs: ["main"],
  });
  expect(readFileSync(join(work, "architect-a2-operator-token"), "utf8")).toBe(
    "fixture-operator\n"
  );
});

test("the release gate holds until the architect's refused close for the pending check after the merge", () => {
  const runDir = scratch("close-gate");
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
  writeFileSync(join(runDir, "work-record.json"), JSON.stringify({ finalized: [finalization] }));
  const merge = { type: "pull_request.finalized", seq: 51, payload: finalization };
  const pending = {
    type: "issue.close_basis",
    seq: 52,
    payload: { holds: false, unmet: [{ condition: "after_merge", ref: "file-on-main" }] },
  };
  const holding = { ...pending, payload: { holds: true, unmet: [] } };
  const answer = (current: number, kind = "refused") => ({
    request_id: "close-1",
    request_kind: "work_decision",
    answer: kind,
    reason: kind === "refused" ? "close_basis_unmet" : null,
    current_revision: current,
    record_revision: 6,
    result: null,
  });
  const script = `repo=scratch/widgets issue=RIG-1 work=$run_dir
architect_a2_records() { :; }
dispatch_human() {
  test "$1" = GET
  case "$2" in
    'issues/RIG-1/events?after=0&limit=200') cat "$run_dir/page.json" ;;
    'issues/RIG-1/events?after=200&limit=200') cat "$run_dir/next-page.json" ;;
    *) exit 2 ;;
  esac
}
architect_a2_close_pending`;
  const fullPage = Array.from({ length: 200 }, (_, index) => ({
    type: "unrelated",
    seq: index + 1,
  }));
  writeFileSync(
    join(runDir, "next-page.json"),
    JSON.stringify([
      { ...merge, seq: 201 },
      { ...pending, seq: 202 },
    ])
  );
  for (const [page, given, status] of [
    [[merge, pending], null, 1],
    [[merge, pending], answer(52), 0],
    [[merge, pending], answer(50), 1],
    [[merge, pending], answer(52, "committed"), 1],
    [[merge, holding], answer(52), 1],
    [[{ ...merge, payload: { ...finalization, number: 43 } }, pending], answer(52), 1],
    [fullPage, answer(202), 0],
  ] as const) {
    writeFileSync(join(runDir, "page.json"), JSON.stringify(page));
    const file = join(runDir, "architect-a2-close-pending.json");
    if (given === null) Bun.spawnSync(["rm", "-f", file]);
    else writeFileSync(file, JSON.stringify(given));
    const result = bash(script, { run_dir: runDir });
    expect(result.stderr).toBe("");
    expect(result.exitCode).toBe(status);
  }
});

test("the release message goes to the merger session the work record names", () => {
  const runDir = scratch("release");
  writeFileSync(
    join(runDir, "work-record.json"),
    JSON.stringify({
      session_requests: [
        { role: "implementer", holder: { session: "ses-implementer" } },
        { role: "merger", holder: { session: "ses-merger" } },
      ],
    })
  );
  const result = bash(
    `issue=RIG-1
note() { :; }
dispatch_human() { printf '%s %s %s\\n' "$1" "$2" "$3" >"$run_dir/sent"; }
architect_a2_release_merger`,
    { run_dir: runDir }
  );
  expect(result.stderr).toBe("");
  expect(result.exitCode).toBe(0);
  const sent = readFileSync(join(runDir, "sent"), "utf8");
  expect(sent).toStartWith("POST issues/RIG-1/messages ");
  const body = JSON.parse(sent.slice("POST issues/RIG-1/messages ".length));
  expect(body.target).toBe("session:ses-merger");
  expect(body.delivery).toBe("steer");
  expect(body.body).toContain("after-merge check of RIG-1 is released");
});

test("the mode wait ends on the probe's verdict and goes on while the mode is unknown", () => {
  const work = scratch("mode");
  const runDir = join(work, "run");
  mkdirSync(runDir);
  writeFileSync(
    join(work, "legion"),
    `#!/usr/bin/env bash
case "$MODE" in
  none) printf '{"issues":{"RIG-1":{"key":"RIG-1"}}}\\n' ;;
  *) printf '{"issues":{"RIG-1":{"key":"RIG-1","mode":"%s"}}}\\n' "$MODE" ;;
esac
`,
    { mode: 0o700 }
  );
  for (const [mode, status, verdict] of [
    ["a2", 0, "PASS:"],
    ["a1", 0, "FAIL:"],
    ["none", 1, "UNKNOWN:"],
  ] as const) {
    const result = bash("issue=RIG-1\narchitect_a2_mode", { work, run_dir: runDir, MODE: mode });
    expect(result.exitCode).toBe(status);
    expect(readFileSync(join(runDir, "mode-probe.txt"), "utf8")).toStartWith(verdict);
  }
});
