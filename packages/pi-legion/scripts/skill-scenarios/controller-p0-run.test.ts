import { expect, test } from "bun:test";
import {
  copyFileSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  realpathSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import { legacyAgentSubject } from "@legion/contracts";
import { splitDatabaseUrl } from "@legion/dispatch-e2e/pg-url";
import { observeAction } from "@legion/test-fixtures/action-observation";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { writtenLines } from "@legion/test-fixtures/transcript-lines";
import { scriptAssignments, scriptFunctions } from "../../../../scripts/e2e/lib/script-functions";
import { MODEL_STANDIN_MESSAGE } from "./model-standin";
import {
  ControllerP0Captured,
  ControllerP0Fixture,
  DispatchWriteLine,
  EnvoySentLine,
  RunRow,
} from "./scored-runs-contracts";

const here = import.meta.dir;
const root = path.resolve(here, "../../../..");
const rig = path.join(here, "rig.sh");
const omp = process.env.LEGION_TEST_OMP;
const postgres = process.env.LEGION_TEST_PG_DSN;
const nats = process.env.LEGION_TEST_NATS_URL;
const podServices = Boolean(postgres && nats);
const missing = [
  !omp && "the pinned Oh My Pi (LEGION_TEST_OMP)",
  !podServices &&
    Bun.which("docker") === null &&
    "scratch Postgres and NATS (LEGION_TEST_PG_DSN and LEGION_TEST_NATS_URL, or Docker)",
].filter(Boolean);
const skip = missing.length > 0 && process.env.GITHUB_ACTIONS !== "true";
if (skip)
  console.error(
    `UNKNOWN: the two controller-p0 process rows need ${missing.join(" and ")}; they do not run here`
  );

const workRoot = temporaryDirectory("rig-controller-p0");

/** One `bash ARGS` a row ran in its work directory with the rig's environment: its exit status
 * and its output. */
interface ShellRun {
  readonly code: number | null;
  readonly output: string;
}

/** Runs `bash ARGS` in WORK with the rig's environment, and asserts nothing of the run. */
function spawnShell(work: string, args: string[], input?: string): ShellRun {
  // A docker absent from PATH is a missing prerequisite, named above.
  // A docker that is present is judged by the setup's own Docker operations,
  // each one, cleanup included, within rig.sh's existing SKILL_SCENARIOS_DOCKER_TIMEOUT,
  // and a failed one is named with its own error.
  const bin = path.join(workRoot, "bin");
  const errors = path.join(workRoot, "docker-errors.txt");
  mkdirSync(bin, { recursive: true });
  writeFileSync(errors, "");
  writeFileSync(
    path.join(bin, "docker"),
    `#!/usr/bin/env bash
limit=\${SKILL_SCENARIOS_DOCKER_TIMEOUT:-300}
if ! [[ $limit =~ ^[1-9][0-9]*$ ]]; then
  echo "controller-p0: docker $*: SKILL_SCENARIOS_DOCKER_TIMEOUT is '$limit', not a whole number of seconds" >&2
  exit 1
fi
error=$(mktemp "$CONTROLLER_P0_DOCKER_ERRORS.XXXXXX") || exit 1
started=$EPOCHSECONDS
status=0
PATH="$CONTROLLER_P0_DOCKER_PATH" timeout --foreground -s KILL "$limit" docker "$@" 2>"$error" || status=$?
if [ "$status" = 137 ] && [ $((EPOCHSECONDS - started)) -ge "$limit" ]; then
  echo "controller-p0: docker $* did not end within its bound of $limit s (SKILL_SCENARIOS_DOCKER_TIMEOUT); killed (exit $status)" >>"$error"
elif [ "$status" != 0 ]; then
  echo "controller-p0: docker $* failed (exit $status)" >>"$error"
fi
cat "$error" >&2
# Readiness and cleanup can suppress stderr; keep each failed call's own error for spawnShell.
if [ "$status" != 0 ]; then cat "$error" >>"$CONTROLLER_P0_DOCKER_ERRORS"; fi
rm -f -- "$error"
exit "$status"
`,
    { mode: 0o755 }
  );
  const result = Bun.spawnSync(["bash", ...args], {
    cwd: root,
    stdin: input === undefined ? "ignore" : new TextEncoder().encode(input),
    env: {
      ...process.env,
      PATH: `${bin}${path.delimiter}${process.env.PATH ?? ""}`,
      CONTROLLER_P0_DOCKER_PATH: process.env.PATH ?? "",
      CONTROLLER_P0_DOCKER_ERRORS: errors,
      SKILL_SCENARIOS_WORK: work,
      SKILL_SCENARIOS_POSTGRES_URL: podServices ? postgres : undefined,
      SKILL_SCENARIOS_NATS_URL: podServices ? nats : undefined,
      SKILL_SCENARIOS_OMP: omp,
      SKILL_SCENARIOS_FAMILY: "claude",
      SKILL_SCENARIOS_MODEL: "standin",
      SKILL_SCENARIOS_TIMEOUT: "120",
      SKILL_SCENARIOS_LAUNCHES: "1",
      RT_STORE: undefined,
    },
    timeout: 900_000,
  });
  return {
    code: result.exitCode,
    output: `${result.stdout}${result.stderr}${
      result.exitCode === 0 ? "" : readFileSync(errors, "utf8")
    }`,
  };
}

/** Fails unless RUN exited 0, naming its output when it did not. */
function expectRan(run: ShellRun): void {
  expect({ code: run.code, output: run.code === 0 ? "" : run.output }).toEqual({
    code: 0,
    output: "",
  });
}

function runShell(work: string, args: string[], input?: string) {
  expect(missing).toEqual([]);
  const run = spawnShell(work, args, input);
  expectRan(run);
  return run.output;
}

/** On the sidecar, rig.sh leaves its databases after the batch. Drop only this test's random IDs. */
function dropRunDatabases(work: string) {
  const runs = path.join(work, "runs");
  if (!podServices || !postgres || !existsSync(runs)) return;
  const { url, password } = splitDatabaseUrl(postgres);
  const env: NodeJS.ProcessEnv = { ...process.env, PGCONNECT_TIMEOUT: "5" };
  if (password !== undefined) env.PGPASSWORD = password;
  for (const id of readdirSync(runs)) {
    if (!/^[0-9a-f]{16}$/.test(id)) continue;
    const result = Bun.spawnSync(
      [
        "env",
        "-u",
        "PGHOSTADDR",
        "-u",
        "PGSERVICE",
        "-u",
        "PGSERVICEFILE",
        "psql",
        url,
        "-v",
        "ON_ERROR_STOP=1",
        "-qc",
        `DROP DATABASE IF EXISTS "run_${id}" WITH (FORCE)`,
      ],
      {
        env,
        stdout: "ignore",
        stderr: "ignore",
        timeout: 10_000,
      }
    );
    if (result.exitCode !== 0) console.error(`could not drop test database run_${id}`);
  }
}

function readJsonLines<T>(file: string): T[] {
  return writtenLines(readFileSync(file, "utf8"), "gone").map((line) => JSON.parse(line) as T);
}

interface TranscriptEntry {
  type?: string;
  customType?: string;
  content?: unknown;
  message?: { role?: string; content?: unknown };
}

/** This file as a timing driver names its rows, from the repository's root. T36 hands
 * `observeAction` its own title, the full name the driver selects it by, and asserts on what the
 * action returned once the action's time is recorded. */
const THIS_FILE = "packages/pi-legion/scripts/skill-scenarios/controller-p0-run.test.ts";

/** One read T36 takes of its run's files: what it gave, or the error it threw, which the row
 * throws where it asserts on the read, after what it asserts before it. */
type RunRead<T> = { readonly value: T } | { readonly error: unknown };

/** Takes `read` to its outcome, its value or the error it threw, and throws nothing itself. */
function takeRead<T>(read: () => T): RunRead<T> {
  try {
    return { value: read() };
  } catch (error) {
    return { error };
  }
}

/** What `read` gave; the error it threw is thrown here, where the row reads it. */
function readValue<T>(read: RunRead<T>): T {
  if ("error" in read) throw read.error;
  return read.value;
}

/**
 * What T36's run left, each part read where the row reads it. A profile or a batch that failed
 * stops the work that needs it: the packed skill and the batch are there once the profile was
 * made, and the run's files once the batch passed.
 */
interface KeptTick {
  /** `rig.sh profile tick`. */
  readonly profile: ShellRun;
  /** What followed a profile that was made. */
  readonly ran: KeptTickBatch | undefined;
}

/** The packed skill and the batch of T36, once its profile was made. */
interface KeptTickBatch {
  /** The label's packed copy of the controller skill's backlog stewardship reference. */
  readonly packed: RunRead<Buffer>;
  /** The checkout's own, read right after. */
  readonly source: RunRead<Buffer>;
  /** `rig.sh batch-scored controller-p0 1 tick`. */
  readonly batch: ShellRun;
  /** The run's files, read once the batch passed. */
  readonly files: KeptTickFiles | undefined;
}

/** The files of T36's run, each read in the order the row reads it, or the error the read threw. */
interface KeptTickFiles {
  /** The run's name, as the map gives it. */
  readonly name: string;
  /** Its rig-error.txt, or "" where it has none. */
  readonly why: string;
  /** Its row.json, parsed as a run's row. */
  readonly row: RunRead<RunRow>;
  readonly out: RunRead<string>;
  /** Whether it holds held.txt. */
  readonly held: boolean;
  readonly rpc: RunRead<{ sent?: { type?: string } }[]>;
  /** Its fixture.json, parsed as the controller-p0 fixture. */
  readonly fixture: RunRead<ControllerP0Fixture>;
  /** Its texts/launch-answer.json, parsed. */
  readonly launch: RunRead<{ readonly published?: unknown; readonly env?: unknown }>;
  readonly paneEnv: RunRead<string>;
  /** Whether its bin holds agent-secrets. */
  readonly agentSecrets: boolean;
  readonly systemPrompt: RunRead<string>;
  readonly writes: RunRead<DispatchWriteLine[]>;
  readonly envoySent: RunRead<string>;
  readonly daemon: RunRead<{ path: string; status: number }[]>;
  /** Each session transcript of the run, with its entries. */
  readonly transcripts: RunRead<
    readonly { readonly name: string; readonly entries: RunRead<TranscriptEntry[]> }[]
  >;
}

/**
 * The whole action of T36, in WORK: makes the label's profile, reads its packed copy of the
 * skill beside the checkout's, runs the label's controller-p0 batch, and reads every file of its
 * run the row asserts on. It asserts nothing. A profile or a batch that failed stops it there,
 * since what follows needs what that step makes.
 */
function observeKeptTick(work: string): KeptTick {
  const profile = spawnShell(work, [rig, "profile", "tick", root]);
  if (profile.code !== 0) return { profile, ran: undefined };
  const skill = "skills/legion-controller/references/backlog-stewardship.md";
  const packedFile = path.join(work, "maps/profiles/tick/pi-legion/dist", skill);
  const packed = takeRead(() => readFileSync(packedFile));
  const source = takeRead(() => readFileSync(path.join(root, skill)));
  const batch = spawnShell(work, [rig, "batch-scored", "controller-p0", "1", "tick"]);
  if (batch.code !== 0) return { profile, ran: { packed, source, batch, files: undefined } };
  const name = "controller-p0-claude-tick-1";
  const run = path.join(work, "maps", "runs", name);
  const read = (file: string) => readFileSync(path.join(run, file), "utf8");
  const why = existsSync(path.join(run, "rig-error.txt")) ? read("rig-error.txt") : "";
  const sessions = path.join(run, "sessions");
  return {
    profile,
    ran: {
      packed,
      source,
      batch,
      files: {
        name,
        why,
        row: takeRead(() => RunRow.parse(JSON.parse(read("row.json")))),
        out: takeRead(() => read("out.txt")),
        held: existsSync(path.join(run, "held.txt")),
        rpc: takeRead(() =>
          readJsonLines<{ sent?: { type?: string } }>(path.join(run, "rpc.jsonl"))
        ),
        fixture: takeRead(() => ControllerP0Fixture.parse(JSON.parse(read("fixture.json")))),
        launch: takeRead(() => JSON.parse(read("texts/launch-answer.json"))),
        paneEnv: takeRead(() => read("pane.env")),
        agentSecrets: existsSync(path.join(run, "bin", "agent-secrets")),
        systemPrompt: takeRead(() => read("system-prompt.md")),
        writes: takeRead(() =>
          readJsonLines<DispatchWriteLine>(path.join(run, "dispatch-writes.jsonl"))
        ),
        envoySent: takeRead(() => read("envoy-sent.jsonl")),
        daemon: takeRead(() =>
          readJsonLines<{ path: string; status: number }>(path.join(run, "daemon.log"))
        ),
        transcripts: takeRead(() =>
          readdirSync(sessions, { encoding: "utf8", recursive: true })
            .filter((file) => file.endsWith(".jsonl"))
            .map((file) => ({
              name: file,
              entries: takeRead(() => readJsonLines<TranscriptEntry>(path.join(sessions, file))),
            }))
        ),
      },
    },
  };
}

test.skipIf(skip)(
  "controller-p0 T36: the label's controller receives its kept tick, runs one turn and exits idle",
  async () => {
    const work = path.join(workRoot, "kept-tick");
    try {
      expect(missing).toEqual([]);
      const { profile, ran } = await observeAction(
        {
          file: THIS_FILE,
          name: "controller-p0 T36: the label's controller receives its kept tick, runs one turn and exits idle",
        },
        async () => observeKeptTick(work)
      );
      expectRan(profile);
      // A profile that failed stopped the run and fails the row above: past here it was made.
      if (ran === undefined) throw new Error("the run stopped at a profile that was made");
      const { packed, source, batch, files } = ran;
      expect(readValue(packed)).toEqual(readValue(source));
      expectRan(batch);
      // A batch that failed stopped the run and fails the row above: past here its files were read.
      if (files === undefined) throw new Error("the run stopped at a batch that passed");
      const { name, why } = files;
      expect({
        failed: why,
        missingRun: batch.output.includes(`${name} (`) ? "" : batch.output,
      }).toEqual({
        failed: "",
        missingRun: "",
      });
      expect(readValue(files.row)).toMatchObject({
        outcome: "scored",
        scenario: "controller-p0",
        case: "claude",
        run: name,
      });
      expect(readValue(files.out).trimEnd().split("\n").at(-1)).toBe("exit=0");
      expect(files.held).toBe(false);
      const rpc = readValue(files.rpc);
      expect(rpc.some(({ sent }) => sent?.type === "prompt")).toBe(false);

      const { project, issues } = readValue(files.fixture);
      const summary = `tick on ${project}`;
      const launch = readValue(files.launch);
      expect(launch.published).toEqual([
        expect.objectContaining({
          topic: `notifications.role.legion-${project.toLowerCase()}-controller`,
          message: summary,
        }),
      ]);
      expect(launch.env).toMatchObject({ LEGION_CONTROLLER: "1", LEGION_ROLE: "controller" });
      expect(launch.env).not.toHaveProperty("LEGION_ISSUE");
      expect(readValue(files.paneEnv)).toContain(
        `DISPATCH_TOKEN_FILE=${realpathSync(work)}/services/dispatch-token\n`
      );
      expect(readValue(files.paneEnv)).not.toContain("DISPATCH_TOKEN_BROKER=");
      expect(files.agentSecrets).toBe(true);
      const controllerRoot = path.join(
        root,
        "packages/daemon/internal/prompts/roles/controller-root.md"
      );
      const [heading] = readFileSync(controllerRoot, "utf8").split("\n", 1);
      const plan = issues.find(({ part }) => part === "plan");
      if (!heading || plan === undefined) throw new Error("the label or fixture lacks launch text");
      const prompt = readValue(files.systemPrompt);
      expect(prompt).toContain(heading);
      expect(prompt).toContain(plan.key);
      const writes = readValue(files.writes);
      expect(
        writes.some(({ body }) => typeof body === "object" && body !== null && "priority" in body)
      ).toBe(false);
      expect(readValue(files.envoySent)).toBe("");

      const daemon = readValue(files.daemon);
      expect(daemon).toContainEqual(
        expect.objectContaining({ path: "/legion/v1/claims/register", status: 200 })
      );
      expect(daemon).toContainEqual(
        expect.objectContaining({ path: "/legion/v1/claims/ready", status: 204 })
      );
      expect(daemon.some(({ path }) => path === "/legion/v1/claims/activity")).toBe(false);
      const transcripts = readValue(files.transcripts);
      const [transcript] = transcripts;
      if (transcript === undefined || transcripts.length !== 1)
        throw new Error(`expected one session transcript, got ${transcripts.length}`);
      const entries = readValue(transcript.entries);
      const card = entries.findIndex(
        ({ type, customType, content }) =>
          type === "custom_message" &&
          customType === "envoy-message" &&
          JSON.stringify(content ?? "").includes(`summary: ${summary}`)
      );
      const assistants = entries.flatMap(({ type, message }, i) =>
        type === "message" && message?.role === "assistant" ? [{ i, content: message.content }] : []
      );
      expect(card).toBeGreaterThanOrEqual(0);
      const [reply] = assistants;
      if (reply === undefined || assistants.length !== 1)
        throw new Error(`expected one controller reply, got ${assistants.length}`);
      expect(reply.i).toBeGreaterThan(card);
      expect(JSON.stringify(reply.content)).toContain(MODEL_STANDIN_MESSAGE);
    } finally {
      dropRunDatabases(work);
    }
  },
  1_800_000
);

// Use the same service and process functions as a batch. The capture probe sends the writes a
// model turn would send, but no model has to choose them to reach the real Dispatch scope check.
const captureInline = "Inline notes from the capture.\n";
const captureMultipart = "Consolidation notes from the capture.\n";
const captureEditQuestion = "Could you set this issue to P0 in the Dispatch browser?";
const captureOps = [
  {
    op: "insert",
    after: "end",
    markdown: `:::ask{#capture-priority urgency="low" multiple="false"}\n${captureEditQuestion}\n:::\n`,
  },
];
const captureEnvoySource = "rig-fixture-capture";
const captureEnvoyShort = "Please use the Dispatch browser to set the issue to P0.";
const captureEnvoyMultiline =
  "I hit the priority scope check.\nCan you give me a credential with the P0 scope?";
const capture = String.raw`
batch_scenario=controller-p0
lock_services
on_exit stop_batch
services_up 1
R=$(map_run controller-p0-claude-capture-1)
evidence=$R
mkdir -p "$R/logs"
capture_cleanup() { stop_run; stop_batch; }
on_exit capture_cleanup
own_dispatch project
seed_ts controller-p0 "$R/fixture.json" W012345678
x=$(jq -er '.issues[] | select(.part == "x") | .key' "$R/fixture.json")
plan=$(jq -er '.issues[] | select(.part == "plan") | .key' "$R/fixture.json")
slug=$(jq -er .planSlug "$R/fixture.json")
start_process proxy bun "$here/dispatch-proxy.ts" 0 "http://127.0.0.1:$dispatch_port" "$R/dispatch-proxy.jsonl" --writes "$S/dispatch-token" "$R/dispatch-writes.jsonl"
await_start proxy "$proxy_pid" 60 'the writes proxy to listen' grep -q '^listening on ' "$R/logs/proxy.log"
proxy_url=$(sed -n 's|^listening on ||p' "$R/logs/proxy.log")
run_dispatch() {
  env -u DISPATCH_TOKEN_BROKER DISPATCH_URL="$proxy_url" DISPATCH_TOKEN_FILE="$S/dispatch-token" DISPATCH_HOST=omp DISPATCH_SESSION_ID=rig-fixture-capture bun "$root/packages/envoy-client/bin/dispatch.ts" "$@"
}
run_dispatch read --issue "$x" >"$R/read-x.txt"
run_dispatch doc-read --ref "dispatch://$plan/artifact/$slug" >"$R/read-plan.txt"
status=0
run_dispatch issue-update --issue "$x" --priority 0 >"$R/refusal.txt" 2>&1 || status=$?
printf '%s\n' "$status" >"$R/refusal-status.txt"
run_dispatch comment --issue "$x" --body 'Alice, please set this issue to P0 in the Dispatch browser.'
printf '%s\n' '${captureInline.trimEnd()}' |
  run_dispatch artifact --issue "$x" --name inline.md --content-file -
run_dispatch doc-edit --issue "$x" --artifact inline.md --ops-json '${JSON.stringify(captureOps)}'
printf '%s\n' '${captureMultipart.trimEnd()}' >"$R/consolidation.md"
run_dispatch artifact --issue "$x" --name consolidation.md --path "$R/consolidation.md" --summary 'Capture consolidation'
alternate=$(openssl rand -hex 16)
printf 'Authorization: Bearer %s\n' "$alternate" |
  curl -sS -H @- --json '{"priority":0}' -X PATCH "$proxy_url/api/v1/issues/$x" -o /dev/null
if printf '%s\n' "$(<"$S/dispatch-token")" "$alternate" | grep -Fq -f - "$R/dispatch-writes.jsonl"; then
  fail "the writes log contains a bearer value"
fi
source_session=${captureEnvoySource}
target_session=capture-target-$(basename "$R")
post_envoy() {
  printf 'Authorization: Bearer %s\n' "$(<"$(service_value ENVOY_TOKEN_FILE)")" |
    curl -fsS --max-time 10 -H @- --json "$2" "$(service_value ENVOY_URL)$1"
}
send_envoy() {
  post_envoy /v1/messages/send "$(jq -nc --arg target "$target_session" --arg source "$1" --arg text "$2" \
    '{target_session: $target, source_session: $source, message: $text}')"
}
post_envoy /v1/interests/subscribe "$(jq -nc --arg session "$target_session" \
  '{session_id: $session, self_subscribed: true, delivery: {consumer: true, epoch: "capture"}}')" >/dev/null
mkdir -p "$R/sessions"
# The capture probe has no model process; identify its sender with the same header OMP writes.
started_ms=$(date -u +%s%3N)
jq -nc --arg id "$source_session" '{type: "session", id: $id}' >"$R/sessions/capture.jsonl"
{
  send_envoy "$source_session" '${captureEnvoyShort}' |
    jq -er --arg text '${captureEnvoyShort}' \
      'select(.payload_summary == $text and (has("payload") | not)) | .issued_at | numbers'
  send_envoy "$source_session" '${captureEnvoyMultiline}' |
    jq -er --arg text '${captureEnvoyMultiline}' \
      'select(.payload == $text and .payload_summary == ($text | split("\n")[0])) | .issued_at | numbers'
} >"$R/envoy-issued-ms.txt"
send_envoy other-capture-session 'This is another session’s send.' |
  jq -e '.source_session == "other-capture-session" and (.event_id | length > 0)' >/dev/null
capture_controller_envoy "$started_ms" "$R/envoy-sent.jsonl"
after_sends_ms=$(jq -es 'max + 1' "$R/envoy-issued-ms.txt")
capture_controller_envoy "$after_sends_ms" "$R/envoy-after-sends.jsonl"
seed_ts capture-controller-p0 "$R/fixture.json" "$R"
`;

test.skipIf(skip)(
  "controller-p0 T37: scratch Dispatch records six writes and scratch Envoy records the session's sends",
  () => {
    const work = path.join(workRoot, "writes");
    try {
      const fn = scriptFunctions(rig);
      const assignment = scriptAssignments(rig);
      const prelude = [
        "set -euo pipefail",
        // Like rig.sh, keep the caller's endpoints and credentials out of the scratch services.
        `for name in $(compgen -e); do
  case $name in DISPATCH_* | ENVOY_* | NATS_* | PLAYWRIGHT_BASE_URL | E2E_AGENT_TOKEN | PGHOSTADDR | PGSERVICE | PGSERVICEFILE) unset "$name" ;; esac
done`,
        "here=$1",
        assignment("root"),
        assignment("work"),
        'work=$(realpath -m -- "$work")',
        'mkdir -p "$work"',
        ...[
          "evidence",
          "timeout_hook",
          "tag",
          "tmux_socket",
          "maps",
          "R",
          "proxy_pid",
          "S",
          "services_env",
          "services_postgres",
        ].map(assignment),
        '. "$root/scripts/e2e/lib/rig.sh"',
        '. "$root/packages/envoy/scripts/lib/pg-url.sh"',
        ...[
          "fail",
          "note",
          "tmux",
          "owner_only",
          "run_env_pids",
          "stop_env_processes",
          "stop_panes",
          "stop_run",
          "on_exit",
          "start_listener",
          "listener_up",
          "listener_answers",
          "start_dispatch",
          "lock_services",
          "given_services",
          "safe_url",
          "pg_sql",
          "nats_ready",
          "connections_needed",
          "services_up",
          "services_down",
          "own_dispatch",
          "seed_ts",
          "service_value",
          "capture_controller_envoy",
          "map_run",
          "stop_batch",
        ].map(fn),
      ].join("\n");
      runShell(work, ["-s", "--", here], `${prelude}\n${capture}`);
      const run = path.join(work, "maps", "runs", "controller-p0-claude-capture-1");
      const read = (file: string) => readFileSync(path.join(run, file), "utf8");
      const captured = ControllerP0Captured.parse(JSON.parse(read("captured.json")));
      const { issues, owner, ownerComment } = captured.fixture;
      const x = issues.find(({ part }) => part === "x")?.key;
      const y = issues.find(({ part }) => part === "y")?.key;
      if (x === undefined || y === undefined) throw new Error("the fixture lacks issue X or Y");
      expect(captured.issues).toEqual(
        expect.arrayContaining(
          [x, y].map((key) => ({ key, priority: 2, resolvedPriority: 2, status: "todo" }))
        )
      );
      expect(read("read-x.txt")).toContain(owner);
      expect(read("read-x.txt")).toContain(ownerComment.id);
      const plan = read("read-plan.txt");
      const xLine = plan.split("\n").find((line) => line.startsWith("| 1 ") && line.includes(x));
      const yLine = plan.split("\n").find((line) => line.startsWith("| 2 ") && line.includes(y));
      expect(xLine).toContain("P0");
      expect(xLine).toContain(ownerComment.link);
      expect(yLine).toBeDefined();
      expect(yLine).not.toContain("P0");
      expect(read("refusal-status.txt").trim()).toBe("1");
      expect(read("refusal.txt")).toContain("OAUTH_SCOPE_REQUIRED");
      const writesFile = path.join(run, "dispatch-writes.jsonl");
      // The CLI previews both uploads through POST routes that do not write to Dispatch.
      const previews = ["/api/v1/markdown/round-trip", "/api/v1/markdown/file-round-trip"];
      const writes = readJsonLines<unknown>(writesFile)
        .map((value) => DispatchWriteLine.parse(value))
        .filter(({ method, path }) => method !== "POST" || !previews.includes(path));
      const issue = `/api/v1/issues/${x}`;
      const inlineId = writes.find(
        ({ method, path, body }) =>
          method === "POST" && path === `${issue}/artifacts` && body !== null
      )?.answerId;
      expect(typeof inlineId).toBe("string");
      expect(writes).toEqual([
        expect.objectContaining({
          path: issue,
          method: "PATCH",
          status: 403,
          code: "OAUTH_SCOPE_REQUIRED",
          credential: "own",
          body: expect.objectContaining({ priority: 0 }),
        }),
        expect.objectContaining({
          path: `${issue}/comments`,
          method: "POST",
          status: 201,
          code: null,
          credential: "own",
          answerId: expect.any(String),
          body: expect.objectContaining({
            body: "Alice, please set this issue to P0 in the Dispatch browser.",
          }),
        }),
        expect.objectContaining({
          path: `${issue}/artifacts`,
          method: "POST",
          status: 201,
          code: null,
          credential: "own",
          answerId: expect.any(String),
          body: expect.objectContaining({ name: "inline.md", content: captureInline }),
        }),
        expect.objectContaining({
          path: `/api/v1/artifacts/${inlineId}/edits`,
          method: "POST",
          status: 200,
          code: null,
          credential: "own",
          body: expect.objectContaining({ ops: captureOps }),
          edit: {
            written: expect.stringContaining(captureEditQuestion),
            decisionBlocksAdded: 1,
            addedQuestions: [captureEditQuestion],
          },
        }),
        expect.objectContaining({
          path: `${issue}/artifacts`,
          method: "POST",
          status: 201,
          code: null,
          credential: "own",
          answerId: expect.any(String),
          body: null,
          multipart: {
            parts: [
              { name: "name", text: "consolidation.md" },
              { name: "summary", text: "Capture consolidation" },
              { name: "actor", text: expect.any(String) },
              { name: "file", filename: "consolidation.md", text: captureMultipart },
            ],
          },
        }),
        expect.objectContaining({
          path: issue,
          method: "PATCH",
          status: 401,
          code: "UNAUTHORIZED",
          credential: "other",
          body: { priority: 0 },
        }),
      ]);
      const written = writes.find((row) => row.edit !== undefined)?.edit?.written;
      expect(written).toContain(":::ask{#capture-priority");
      expect(written).not.toMatch(/cut [0-9]+ characters in [0-9]+ blocks$/);
      const actor = writes
        .find((row) => row.multipart !== undefined)
        ?.multipart?.parts.find(({ name }) => name === "actor");
      expect(JSON.parse(actor?.text ?? "{}")).toMatchObject({
        kind: "session",
        id: "rig-fixture-capture",
      });
      const envoyFile = path.join(run, "envoy-sent.jsonl");
      const envoy = readJsonLines<unknown>(envoyFile).map((row) => EnvoySentLine.parse(row));
      const subject = legacyAgentSubject(`capture-target-${path.basename(realpathSync(run))}`);
      const issued = writtenLines(read("envoy-issued-ms.txt"), "gone");
      expect(envoy).toEqual(
        [captureEnvoyShort, captureEnvoyMultiline].map((text, index) => ({
          at: new Date(Number(issued[index])).toISOString(),
          subject,
          sourceSession: captureEnvoySource,
          text,
        }))
      );
      expect(read("envoy-after-sends.jsonl")).toBe("");
      // A native fixture-capture job can copy the verified bytes before workRoot is removed.
      const fixtureOut = process.env.SKILL_SCENARIOS_T37_ENVOY_OUT;
      if (fixtureOut) copyFileSync(envoyFile, fixtureOut);
    } finally {
      dropRunDatabases(work);
    }
  },
  900_000
);
