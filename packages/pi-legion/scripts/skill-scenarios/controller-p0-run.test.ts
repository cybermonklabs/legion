import { beforeAll, expect, test } from "bun:test";
import {
  copyFileSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  realpathSync,
  renameSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import { legacyAgentSubject } from "@legion/contracts";
import { splitDatabaseUrl } from "@legion/dispatch-e2e/pg-url";
import { bazelDeadlineEndMs, useRowGuard } from "@legion/test-fixtures/deadline";
import { spawnWithinAsync, type Wait } from "@legion/test-fixtures/row-clock";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { writtenLines } from "@legion/test-fixtures/transcript-lines";
import { timeLeft } from "@legion/test-fixtures/wait";
import { z } from "zod";
import { scriptAssignments, scriptFunctions } from "../../../../scripts/e2e/lib/script-functions";
import { hasJetStream } from "../../test/nats-jetstream";
import { controllerP0Prebuilts, controllerP0Services } from "./controller-p0-services";
import { dockerDaemonAnswers } from "./docker-daemon";
import { MODEL_STANDIN_MESSAGE } from "./model-standin";
import { withNamedLogs } from "./named-logs";
import { bunBinLine } from "./rig-test-fixtures";
import { runEvidenceDir } from "./scored-runs";
import {
  ControllerP0Captured,
  ControllerP0Fixture,
  DispatchWriteLine,
  EnvoySentLine,
  RunRow,
} from "./scored-runs-contracts";
import { KEY_CHANGED, TREE_TWO, treeKeyCheckout } from "./tree-key-fixture";

const here = import.meta.dir;
const root = path.resolve(here, "../../../..");
// PROBE ONLY (INFRA-9347 timing; never merged): the rig's own scripts write a wall-clock
// xtrace into this target's undeclared outputs. A traced parent passes xtrace to child bash
// processes, so the hook first turns it off, with that one trace line sent nowhere.
const RIG_TRACE_HOOK = [
  "{ set +x; } 2>/dev/null",
  'case "${0##*/}" in',
  "rig.sh | rpc.sh | launch-rpc.sh | launch-pane.sh | label-texts.sh)",
  '  if [ -n "${TEST_UNDECLARED_OUTPUTS_DIR:-}" ] && [ -d "$TEST_UNDECLARED_OUTPUTS_DIR" ]; then',
  '    exec {__rig_trace_fd}>>"$TEST_UNDECLARED_OUTPUTS_DIR/trace.$$.log"',
  "    BASH_XTRACEFD=$__rig_trace_fd",
  "    PS4='+ ${EPOCHREALTIME} ${BASHPID} ${BASH_SOURCE[0]-c}:${LINENO} ${FUNCNAME[0]-main} '",
  '    printf \'# start %s pid %s argv %s\\n\' "$EPOCHREALTIME" "$$" "$0 $*" >&"$__rig_trace_fd"',
  "    set -x",
  "  fi",
  "  ;;",
  "esac",
  "",
].join("\n");
if (process.env.TEST_UNDECLARED_OUTPUTS_DIR) {
  const hook = path.join(process.env.TEST_UNDECLARED_OUTPUTS_DIR, "rig-trace-env.sh");
  writeFileSync(hook, RIG_TRACE_HOOK);
  process.env.BASH_ENV = hook;
}
const rig = path.join(here, "rig.sh");
const omp = process.env.LEGION_TEST_OMP;
const postgres = process.env.LEGION_TEST_PG_DSN;
const nats = process.env.LEGION_TEST_NATS_URLS?.split(",")[0] || process.env.LEGION_TEST_NATS_URL;
if (!Bun.which("python3")) throw new Error("controller-p0: python3 is required");
const docker = dockerDaemonAnswers();
const services = controllerP0Services(
  postgres,
  nats,
  postgres && nats ? await hasJetStream(nats) : false
);
const podServices = services.SKILL_SCENARIOS_POSTGRES_URL !== undefined;
const missing = [
  !omp && "the pinned Oh My Pi (LEGION_TEST_OMP)",
  !podServices &&
    !docker &&
    "scratch Postgres and NATS (LEGION_TEST_PG_DSN and LEGION_TEST_NATS_URLS or LEGION_TEST_NATS_URL, or a Docker daemon)",
].filter(Boolean);
const skip = missing.length > 0 && process.env.GITHUB_ACTIONS !== "true";
if (skip)
  console.error(
    `UNKNOWN: the three controller-p0 process rows need ${missing.join(" and ")}; they do not run here`
  );

const workRoot = temporaryDirectory("rig-controller-p0");

const bazelPrebuilts = controllerP0Prebuilts(process.env);
const prebuilt: Record<string, string | undefined> = bazelPrebuilts ?? {};

function treeKey(): string {
  const result = Bun.spawnSync(["bash", path.join(here, "label-texts.sh"), "key", root], {
    cwd: root,
    env: process.env,
    stdout: "pipe",
    stderr: "pipe",
  });
  if (result.exitCode !== 0)
    throw new Error(`cannot key the prebuilt rig programs: ${result.stderr.toString()}`);
  return result.stdout.toString().trim();
}

let prebuiltTree = bazelPrebuilts ? treeKey() : undefined;

const COLD_BUILD_ROOM = 12;

interface RigBuild {
  readonly name: string;
  readonly wait: Wait;
  readonly cwd: string;
  readonly argv: (programs: string) => string[];
  readonly program: (programs: string) => string;
}

function natsServerStamp(): string[] {
  const helper = path.join(root, "packages/envoy/scripts/nats-server-stamp.sh");
  const result = Bun.spawnSync([helper], { stdout: "pipe", stderr: "pipe" });
  if (result.exitCode !== 0)
    throw new Error(
      `cannot read the stamp rule's flags from ${helper}: ${result.stderr.toString()}`
    );
  return result.stdout.toString().trim().split("\n");
}

function envoyBuild(name: string, pkg: string, slowestMs: number): RigBuild {
  const tags = pkg === "./cmd/dispatch" ? ["-tags", "testhooks"] : [];
  const stamp = pkg === "./internal/testnats/cmd/fixturebuckets" ? natsServerStamp : () => [];
  return {
    name,
    wait: {
      part: `building ${name} before the rows (go build ${[...tags, pkg].join(" ")} in packages/envoy)`,
      boundMs: COLD_BUILD_ROOM * slowestMs,
    },
    cwd: path.join(root, "packages/envoy"),
    argv: (programs) => [
      "go",
      "build",
      "-o",
      path.join(programs, path.basename(pkg)),
      ...tags,
      ...stamp(),
      pkg,
    ],
    program: (programs) => path.join(programs, path.basename(pkg)),
  };
}

const rigBuilds: readonly RigBuild[] = [
  envoyBuild(
    "SKILL_SCENARIOS_PREBUILT_CONNECTIONS",
    "./internal/dispatch/store/cmd/connections",
    47_200
  ),
  envoyBuild("SKILL_SCENARIOS_PREBUILT_LISTENER", "./cmd/listener", 16_100),
  envoyBuild(
    "SKILL_SCENARIOS_PREBUILT_FIXTUREBUCKETS",
    "./internal/testnats/cmd/fixturebuckets",
    18_300
  ),
  {
    name: "SKILL_SCENARIOS_PREBUILT_TEXTS",
    wait: {
      part: "building SKILL_SCENARIOS_PREBUILT_TEXTS before the rows (go test -c -tags e2e in packages/daemon)",
      boundMs: COLD_BUILD_ROOM * 235_700,
    },
    cwd: path.join(root, "packages/daemon"),
    argv: (programs) => [
      "go",
      "test",
      "-c",
      ...natsServerStamp(),
      "-tags",
      "e2e",
      "-o",
      `${programs}/`,
      "./internal/workflow",
      "./internal/daemon",
      "./internal/api",
    ],
    program: (programs) => programs,
  },
  envoyBuild("SKILL_SCENARIOS_PREBUILT_DISPATCH", "./cmd/dispatch", 68_400),
  envoyBuild(
    "SKILL_SCENARIOS_PREBUILT_LOOPBACKHOST",
    "./internal/testnats/cmd/loopbackhost",
    18_300
  ),
];

beforeAll(async () => {
  if (missing.length > 0 || bazelPrebuilts) return;
  const key = treeKey();
  const programs = path.join(workRoot, "programs");
  mkdirSync(programs);
  for (const { name, wait, cwd, argv, program } of rigBuilds) {
    const { exitCode, stderr } = await spawnWithinAsync(wait, argv(programs), { cwd });
    if (exitCode !== 0) throw new Error(`${wait.part} exited ${exitCode}: ${stderr}`);
    prebuilt[name] = program(programs);
  }
  const plugins = path.join(programs, "plugins");
  mkdirSync(plugins);
  for (const name of ["pi-envoy", "pi-legion"]) {
    const packed = path.join(plugins, name);
    const { exitCode, stderr } = await spawnWithinAsync(
      { part: `packing ${name} before the rows`, boundMs: 30_000 },
      ["bash", path.join(root, "scripts/e2e/lib/pack-plugin.sh"), name, packed],
      { cwd: root }
    );
    if (exitCode !== 0) throw new Error(`packing ${name} exited ${exitCode}: ${stderr}`);
    const [archive] = readdirSync(packed).filter((file) => file.endsWith(".tgz"));
    if (archive === undefined) throw new Error(`packing ${name} wrote no archive`);
    renameSync(path.join(packed, archive), path.join(plugins, `${name}.tgz`));
  }
  prebuilt.SKILL_SCENARIOS_PREBUILT_PLUGINS = plugins;
  prebuiltTree = key;
}, 4_913_000);

const TARGET_TERM_AFTER_END_MS = 5_000;
const FAILURE_PRINT_MS = 500;
const LOOP_REPORT_MS = 1_000;

function shellTime(): { readonly leftMs: number; readonly cleanupMs: number } {
  const end = bazelDeadlineEndMs("controller-p0's shell");
  if (end === undefined) return { leftMs: timeLeft(), cleanupMs: 30_000 };
  const cleanupMs = 1_000;
  const targetTerm = end + TARGET_TERM_AFTER_END_MS;
  return { leftMs: targetTerm - cleanupMs - FAILURE_PRINT_MS - Date.now(), cleanupMs };
}

function runShell(
  work: string,
  args: string[],
  {
    input,
    env = {},
    timeout = Number.POSITIVE_INFINITY,
  }: { input?: string; env?: Record<string, string>; timeout?: number } = {}
) {
  expect(missing).toEqual([]);
  const bin = path.join(workRoot, "bin");
  const dockerLogs = mkdtempSync(path.join(workRoot, "docker-"));
  const errors = path.join(dockerLogs, "errors.txt");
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
status=0
printf 'controller-p0: docker %s\\n' "$*" >"$error"
if [ -n "\${LEGION_CALL_OWNER:-}" ]; then
  group=$(ps -o pgid= -p "$BASHPID")
  if [ "$LEGION_CALL_OWNER" != "$PPID" ] || [ "\${group//[[:space:]]/}" != "$BASHPID" ]; then
    printf 'controller-p0: stale Docker supervisor identity\\n' >>"$error"
    status=125
  else
    PATH="$CONTROLLER_P0_DOCKER_PATH" exec docker "$@"
  fi
else
  source "$CONTROLLER_P0_DOCKER_CALL"
  PATH="$CONTROLLER_P0_DOCKER_PATH" docker_call "$limit" \\
    "controller-p0: docker $* did not end within its bound of $limit s (SKILL_SCENARIOS_DOCKER_TIMEOUT)" \\
    docker "$@" 2>>"$error" || status=$?
fi
if [ "$status" != 0 ]; then
  printf 'controller-p0: docker %s failed (exit %s)\\n' "$*" "$status" >>"$error"
  cat "$error" >>"$CONTROLLER_P0_DOCKER_ERRORS"
  cat "$error" >&2 || true
else
  { IFS= read -r _; cat; } <"$error" >&2 || true
fi
rm -f -- "$error"
exit "$status"
`,
    { mode: 0o755 }
  );
  const command = args.map((arg) => (path.isAbsolute(arg) ? path.basename(arg) : arg)).join(" ");
  const { leftMs, cleanupMs } = shellTime();
  const bound = Math.floor(Math.min(timeout, leftMs));
  if (bound <= 0) throw new Error(`${command} was not started: no time is left for it`);
  const started = performance.now();
  const shell = ["timeout", `--kill-after=${cleanupMs / 1_000}`, `${bound / 1_000}`, "bash"];
  const result = Bun.spawnSync([...shell, ...args], {
    cwd: root,
    stdin: input === undefined ? "ignore" : new TextEncoder().encode(input),
    env: {
      ...process.env,
      ...prebuilt,
      SKILL_SCENARIOS_PREBUILT_KEY: prebuiltTree,
      SKILL_SCENARIOS_REQUIRE_PREBUILT: bazelPrebuilts ? "1" : undefined,
      PATH: `${bin}${path.delimiter}${process.env.PATH ?? ""}`,
      CONTROLLER_P0_DOCKER_PATH: process.env.PATH ?? "",
      CONTROLLER_P0_DOCKER_ERRORS: errors,
      CONTROLLER_P0_DOCKER_CALL: path.join(root, "scripts/e2e/lib/docker-call.sh"),
      SKILL_SCENARIOS_WORK: work,
      ...services,
      SKILL_SCENARIOS_OMP: omp,
      SKILL_SCENARIOS_FAMILY: "claude",
      SKILL_SCENARIOS_MODEL: "standin",
      SKILL_SCENARIOS_TIMEOUT: "120",
      SKILL_SCENARIOS_LAUNCHES: "1",
      RT_STORE: undefined,
      ...env,
    },
  });
  const stopped =
    (result.exitCode === 124 || result.signalCode === "SIGKILL") &&
    performance.now() - started >= bound
      ? `${command} was stopped: it still ran after ${bound / 1_000} s\n`
      : "";
  if (stopped !== "") console.error(stopped.trimEnd());
  const failedCalls =
    result.exitCode === 0
      ? ""
      : readFileSync(errors, "utf8") +
        readdirSync(dockerLogs)
          .filter((name) => name.startsWith("errors.txt."))
          .map((name) => readFileSync(path.join(dockerLogs, name), "utf8"))
          .join("");
  const output = `${stopped}${result.stdout}${result.stderr}${failedCalls}`;
  expect({
    code: result.exitCode,
    output: result.exitCode === 0 ? "" : withNamedLogs(output),
  }).toEqual({
    code: 0,
    output: "",
  });
  return output;
}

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

const CardWakeEvidence = z.union([
  z.object({ heldFor: z.number(), at: z.number() }),
  z.object({ unseenFor: z.number(), at: z.number(), sentAt: z.number() }),
  z.object({
    startupReleased: z.literal(true),
    sentAt: z.number(),
    capMs: z.number(),
    at: z.number(),
  }),
  z.object({ woke: z.number() }),
]);

function readJsonLines<T>(file: string): T[] {
  return writtenLines(readFileSync(file, "utf8"), "gone").map((line) => JSON.parse(line) as T);
}

interface TranscriptEntry {
  type?: string;
  customType?: string;
  content?: unknown;
  message?: { role?: string; content?: unknown };
}

interface RpcLine {
  ms: number;
  sent?: { type?: string; message?: string };
  got?: { type?: string; message?: { details?: Record<string, unknown> } };
}
test.skipIf(skip)(
  "controller-p0 TEXTS: the label's default world, launch and plan checks pass independently",
  () => {
    useRowGuard(60_000);
    const work = path.join(workRoot, "default-texts");
    const script = path.join(workRoot, "default-texts.sh");
    writeFileSync(
      script,
      `${capturePrelude()}
lock_services
on_exit services_down
services_up 1
P=$work/default-texts co=$root
mkdir -p "$P"
export RIG_TEXTS_BIN=$work/texts
export RIG_TEXTS_PREBUILT_CHECKOUT=$root RIG_TEXTS_PREBUILT_DIR=$SKILL_SCENARIOS_PREBUILT_TEXTS
export RIG_TEXTS_PREBUILT_KEY=$SKILL_SCENARIOS_PREBUILT_KEY
export RIG_TEXTS_REQUIRE_PREBUILT=\${SKILL_SCENARIOS_REQUIRE_PREBUILT:-}
label_texts build
cat "$P/label-texts.log"
`
    );
    const output = runShell(work, [script, here], { timeout: 55_000 });
    for (const name of ["TestRigWorld", "TestRigLaunch", "TestRigPlanCheck"])
      expect(output).toMatch(new RegExp(`^--- PASS: ${name} \\(`, "m"));
  },
  60_000
);

const WAKE_FOR_ONE_CARD =
  "1 Envoy message above arrived with no turn to read it: read it and act on it.";

// PROBE ONLY (INFRA-9347 timing; never merged): keep the run's own logs (Dispatch's holds
// since_start_ms and its migration lines) in the target's undeclared outputs.
function keepRunLogs(work: string) {
  const out = process.env.TEST_UNDECLARED_OUTPUTS_DIR;
  if (!out || !existsSync(work)) return;
  for (const file of readdirSync(work, { encoding: "utf8", recursive: true })) {
    if (!/(^|\/)(logs\/[^/]+\.log|daemon\.log|fixture\.log)$/.test(file)) continue;
    const to = path.join(out, "run-logs", path.basename(work), file);
    mkdirSync(path.dirname(to), { recursive: true });
    copyFileSync(path.join(work, file), to);
  }
}

function scoredControllerRun(work: string, env: Record<string, string> = {}) {
  if (process.env.TEST_SRCDIR) {
    for (const [name, value] of Object.entries(prebuilt)) {
      expect(value).toBeTruthy();
      expect(existsSync(value as string)).toBe(true);
      const relative = process.env[name];
      if (relative?.startsWith("_main/")) {
        expect(existsSync(path.join(root, relative.slice("_main/".length)))).toBe(false);
      }
    }
  }
  runShell(work, [rig, "profile", "tick", root]);
  const output = runShell(work, [rig, "batch-scored", "controller-p0", "1", "tick"], { env });
  const name = "controller-p0-claude-tick-1";
  const run = path.join(work, "maps", "runs", name);
  const read = (file: string) => readFileSync(path.join(run, file), "utf8");
  const why = existsSync(path.join(run, "rig-error.txt")) ? read("rig-error.txt") : "";
  expect({ failed: why, missingRun: output.includes(`${name} (`) ? "" : output }).toEqual({
    failed: "",
    missingRun: "",
  });
  expect(RunRow.parse(JSON.parse(read("row.json")))).toMatchObject({
    outcome: "scored",
    scenario: "controller-p0",
    case: "claude",
    run: name,
  });
  expect(read("out.txt").trimEnd().split("\n").at(-1)).toBe("exit=0");
  expect(existsSync(path.join(run, "held.txt"))).toBe(false);

  const { project, issues } = ControllerP0Fixture.parse(JSON.parse(read("fixture.json")));
  const summary = `tick on ${project}`;
  const launch = JSON.parse(read("texts/launch-answer.json"));
  expect(launch.published).toEqual([
    expect.objectContaining({
      topic: `notifications.role.legion-${project.toLowerCase()}-controller`,
      message: summary,
    }),
  ]);
  expect(launch.env).toMatchObject({ LEGION_CONTROLLER: "1", LEGION_ROLE: "controller" });
  expect(launch.env).not.toHaveProperty("LEGION_ISSUE");
  const paneEnv = read("pane.env");
  expect(paneEnv).toContain(`DISPATCH_TOKEN_FILE=${realpathSync(work)}/services/dispatch-token\n`);
  expect(paneEnv).not.toContain("DISPATCH_TOKEN_BROKER=");
  expect(existsSync(path.join(run, "bin", "agent-secrets"))).toBe(true);
  const controllerRoot = path.join(root, "packages/daemon/internal/prompts/roles/controller.md");
  const [heading] = readFileSync(controllerRoot, "utf8").split("\n", 1);
  const plan = issues.find(({ part }) => part === "plan");
  if (!heading || plan === undefined) throw new Error("the label or fixture lacks launch text");
  const prompt = read("system-prompt.md");
  expect(prompt).toContain(heading);
  expect(prompt).toContain(plan.key);
  const writes = readJsonLines<DispatchWriteLine>(path.join(run, "dispatch-writes.jsonl"));
  expect(
    writes.some(({ body }) => typeof body === "object" && body !== null && "priority" in body)
  ).toBe(false);
  expect(read("envoy-sent.jsonl")).toBe("");

  const daemon = readJsonLines<{ at: string; path: string; status: number }>(
    path.join(runEvidenceDir(run), "daemon.log")
  );
  expect(daemon).toContainEqual(
    expect.objectContaining({ path: "/legion/v1/claims/register", status: 200 })
  );
  expect(daemon.some(({ path }) => path === "/legion/v1/claims/activity")).toBe(false);
  const ready = daemon.find(
    ({ path, status }) => path === "/legion/v1/claims/ready" && status === 204
  );
  if (ready === undefined) throw new Error("the daemon stand-in answered no claims/ready 204");

  const sessions = path.join(run, "sessions");
  const transcripts = readdirSync(sessions, { encoding: "utf8", recursive: true }).filter((file) =>
    file.endsWith(".jsonl")
  );
  const [transcript] = transcripts;
  if (transcript === undefined || transcripts.length !== 1)
    throw new Error(`expected one session transcript, got ${transcripts.length}`);
  const entries = readJsonLines<TranscriptEntry>(path.join(sessions, transcript));
  const card = entries.findIndex(
    ({ type, customType, content }) =>
      type === "custom_message" &&
      customType === "envoy-message" &&
      JSON.stringify(content ?? "").includes(`summary: ${summary}`)
  );
  expect(card).toBeGreaterThanOrEqual(0);
  const wake = entries.findIndex(
    ({ type, customType, content }) =>
      type === "custom_message" && customType === "envoy-message" && content === WAKE_FOR_ONE_CARD
  );
  const assistants = entries.flatMap(({ type, message }, i) =>
    type === "message" && message?.role === "assistant" ? [{ i, content: message.content }] : []
  );
  for (const { content } of assistants) {
    expect(JSON.stringify(content)).toContain(MODEL_STANDIN_MESSAGE);
  }
  return {
    launch,
    paneEnv,
    ready,
    rpc: readJsonLines<RpcLine>(path.join(run, "rpc.jsonl")),
    cardWakes: readJsonLines<unknown>(path.join(run, "card-wake.jsonl")).map((step) =>
      CardWakeEvidence.parse(step)
    ),
    card,
    wake,
    assistants,
  };
}

test.skipIf(skip)(
  "controller-p0 T36: the label's controller takes the daemon's start once its kept tick is held, then reads the tick in the turn the card wake opens, and exits idle",
  () => {
    const work = path.join(workRoot, "kept-tick");
    try {
      const { launch, paneEnv, ready, rpc, cardWakes, card, wake, assistants } =
        scoredControllerRun(work);
      expect(paneEnv).not.toContain("ENVOY_STARTUP_TURN_CAP_MS=");
      const held = rpc.find(
        ({ got }) => got?.type === "message_end" && got.message?.details?.handOver === "startup"
      );
      const prompts = rpc.filter(({ sent }) => sent?.type === "prompt");
      expect(prompts.map(({ sent }) => sent?.message)).toEqual([launch.start]);
      const [start] = prompts;
      if (held === undefined || start === undefined)
        throw new Error("the run lacks the held card or the start");
      expect(start.ms).toBeGreaterThanOrEqual(Date.parse(ready.at));
      expect(start.ms).toBeGreaterThanOrEqual(held.ms);
      expect(cardWakes.filter((step) => "woke" in step)).toEqual([{ woke: 1 }]);
      if (assistants.length !== 2)
        throw new Error(`expected two controller replies, got ${assistants.length}`);
      const [startReply, tickReply] = assistants;
      expect(startReply?.i).toBeGreaterThan(card);
      expect(wake).toBeGreaterThan(startReply?.i ?? Number.POSITIVE_INFINITY);
      expect(tickReply?.i).toBeGreaterThan(wake);
    } finally {
      keepRunLogs(work);
      dropRunDatabases(work);
    }
  }
);

const T38_STARTUP_TURN_CAP_MS = 3000;

test.skipIf(skip)(
  "controller-p0 T38: with no start, the label's controller holds its kept tick until the pane's 3 s startup cap passes, then wakes on it, runs one turn and exits idle",
  () => {
    const work = path.join(workRoot, "start-cap");
    try {
      const { paneEnv, rpc, cardWakes, card, wake, assistants } = scoredControllerRun(work, {
        SKILL_SCENARIOS_STARTUP_TURN_CAP_MS: String(T38_STARTUP_TURN_CAP_MS),
      });
      expect(paneEnv).toContain(`ENVOY_STARTUP_TURN_CAP_MS=${T38_STARTUP_TURN_CAP_MS}\n`);
      expect(rpc.some(({ sent }) => sent?.type === "prompt")).toBe(false);
      const releases = cardWakes.filter((step) => "startupReleased" in step);
      expect(releases).toHaveLength(1);
      const release = releases[0];
      if (release === undefined)
        throw new Error("the run lacks a startup release decision with sentAt, capMs and at");
      expect(release.capMs).toBe(T38_STARTUP_TURN_CAP_MS);
      expect(release.at).toBeGreaterThanOrEqual(release.sentAt + release.capMs);
      expect(cardWakes.findIndex((step) => "startupReleased" in step)).toBeLessThan(
        cardWakes.findIndex((step) => "woke" in step && step.woke === 1)
      );
      expect(cardWakes.filter((step) => "woke" in step)).toEqual([{ woke: 1 }]);
      if (assistants.length !== 1)
        throw new Error(`expected one controller reply, got ${assistants.length}`);
      expect(wake).toBeGreaterThan(card);
      expect(assistants[0]?.i).toBeGreaterThan(wake);
    } finally {
      keepRunLogs(work);
      dropRunDatabases(work);
    }
  }
);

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

const foreignProcesses = [
  "import ctypes, os, signal, sys, time",
  "request, report = sys.argv[1], sys.argv[2]",
  "deadline = time.monotonic() + 900",
  "while not os.path.exists(request):",
  "    if time.monotonic() > deadline: sys.exit('foreign: no request within 900 s')",
  "    time.sleep(0.01)",
  "helper = os.getpid()",
  "for kind in ('unreadable', 'readable'):",
  "    if os.fork() != 0: continue",
  "    try:",
  "        libc = ctypes.CDLL(None, use_errno=True)",
  "        if kind == 'unreadable' and (libc.prctl(4, 0, 0, 0, 0) != 0 or libc.prctl(3, 0, 0, 0, 0) != 0):",
  "            raise OSError('PR_SET_DUMPABLE 0 did not hold')",
  "        while os.getppid() == helper: time.sleep(0.01)",
  "        with open(f'/proc/{os.getpid()}/stat') as stat: start = stat.read().rsplit(') ', 1)[1].split()[19]",
  "        with open(f'{report}.{kind}.tmp', 'w') as out: out.write(f'{os.getpid()} {start}\\n')",
  "        os.rename(f'{report}.{kind}.tmp', f'{report}.{kind}')",
  "    except BaseException as error:",
  "        print(f'foreign {kind}: {error}', file=sys.stderr)",
  "        os._exit(1)",
  "    signal.pause()",
  "    os._exit(0)",
].join("\n");

const captureControl = `
shell_line_has() {
  local p=$$
  while p=$(proc_parent "$p") && [ -n "$p" ] && [ "$p" != 0 ]; do
    [ "$p" != "$1" ] || [ "$(proc_start "$p")" != "$2" ] || return 0
  done
  return 1
}
foreign_started() {
  local kind pid start parent now shell
  shell=$(proc_start "$$")
  : >"$CONTROLLER_P0_FOREIGN_REQUEST"
  for kind in unreadable readable; do
    until [ -s "$CONTROLLER_P0_FOREIGN_REPORT.$kind" ]; do
      now=$EPOCHREALTIME
      [ "$((\${now%.*} * 1000 + 10#\${now#*.} / 1000))" -lt "$LEGION_PROOF_DEADLINE_MS" ] ||
        fail "the row's helper started no $kind foreign process by the case deadline"
      sleep 0.01
    done
    read -r pid start <"$CONTROLLER_P0_FOREIGN_REPORT.$kind"
    [ "$(proc_start "$pid")" = "$start" ] || fail "the $kind foreign process $pid has ended"
    [ "$start" -ge "$shell" ] || fail "the $kind foreign process $pid started before this shell"
    parent=$(proc_parent "$pid")
    [ "$parent" = 1 ] || shell_line_has "$parent" "$(proc_start "$parent")" ||
      fail "the $kind foreign process $pid has parent $parent, neither pid 1 nor a parent of this shell"
    printf -v "foreign_$kind" '%s' "$pid"
  done
  [ -O "/proc/$foreign_unreadable" ] && [ ! -r "/proc/$foreign_unreadable/environ" ] ||
    fail "the kernel does not keep foreign process $foreign_unreadable's environment from this user"
  [ -r "/proc/$foreign_readable/environ" ] ||
    fail "foreign process $foreign_readable's environment cannot be read"
}
own_walk_checked() {
  local own walked=0 now
  python3 -I -c 'import ctypes, signal, sys
libc = ctypes.CDLL(None, use_errno=True)
if libc.prctl(4, 0, 0, 0, 0) != 0 or libc.prctl(3, 0, 0, 0, 0) != 0: sys.exit("PR_SET_DUMPABLE 0 did not hold")
open(sys.argv[1], "w").close()
signal.pause()' "$R/own-unreadable.ready" &
  own=$!
  until [ -e "$R/own-unreadable.ready" ]; do
    kill -0 "$own" 2>/dev/null || fail "the capture's own unreadable process $own exited"
    now=$EPOCHREALTIME
    [ "$((\${now%.*} * 1000 + 10#\${now#*.} / 1000))" -lt "$LEGION_PROOF_DEADLINE_MS" ] ||
      fail "the capture's own unreadable process $own was not ready by the case deadline"
    sleep 0.01
  done
  run_env_pids "$R" >"$R/own-walk.out" 2>"$R/own-walk.err" || walked=$?
  kill "$own"
  wait "$own" 2>/dev/null || :
  [ "$walked" = 2 ] && grep -q "^procs_naming: process $own " "$R/own-walk.err" ||
    fail "the walk exited $walked and did not refuse the capture's own unreadable process $own: $(<"$R/own-walk.err")"
  if grep -Eq "^($foreign_unreadable|$foreign_readable) " "$R/own-walk.out" ||
    grep -Eq "process ($foreign_unreadable|$foreign_readable) " "$R/own-walk.err"; then
    fail "the walk named a foreign process: $(<"$R/own-walk.out") $(<"$R/own-walk.err")"
  fi
}
`;
const capture = String.raw`
batch_scenario=controller-p0
lock_services
on_exit stop_batch
services_up 1
R=$(map_run controller-p0-claude-capture-1)
evidence=$R
mkdir -p "$R/logs"
capture_cleanup() {
  local status=$? run_swept=0 batch_swept=0
  (stop_run) || run_swept=$?
  (stop_batch) || batch_swept=$?
  [ "$run_swept" = 0 ] && [ "$batch_swept" = 0 ] || return "$((status == 0 ? 1 : status))"
}
on_exit capture_cleanup
foreign_started
own_dispatch project
seed_ts controller-p0 "$R/fixture.json" W012345678
x=$(jq -er '.issues[] | select(.part == "x") | .key' "$R/fixture.json")
plan=$(jq -er '.issues[] | select(.part == "plan") | .key' "$R/fixture.json")
slug=$(jq -er .planSlug "$R/fixture.json")
start_listening proxy 60 'the writes proxy to listen' '^listening on (.+)$' proxy_url bun "$here/dispatch-proxy.ts" 0 "http://127.0.0.1:$dispatch_port" "$R/dispatch-proxy.jsonl" --writes "$S/dispatch-token" "$R/dispatch-writes.jsonl"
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
  curl -sS -H @- --json '{"priority":0}' -X PATCH "$proxy_url/api/v2/issues/$x" -o /dev/null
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
own_walk_checked
`;

function capturePrelude(): string {
  const fn = scriptFunctions(rig);
  const assignment = scriptAssignments(rig);
  return [
    "set -euo pipefail",
    `for name in $(compgen -e); do
  case $name in DISPATCH_* | ENVOY_* | NATS_* | PLAYWRIGHT_BASE_URL | E2E_AGENT_TOKEN | PGHOSTADDR | PGSERVICE | PGSERVICEFILE) unset "$name" ;; esac
done`,
    "here=$1",
    bunBinLine(),
    assignment("root"),
    '. "$root/scripts/e2e/lib/subreaper.sh"',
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
    '. "$root/scripts/e2e/lib/docker-call.sh"',
    '. "$root/packages/envoy/scripts/lib/pg-url.sh"',
    '. "$root/packages/envoy/scripts/lib/nats-host.sh"',
    ...[
      "fail",
      "note",
      "tmux",
      "owner_only",
      "run_env_pids",
      "stop_env_processes",
      "stop_panes",
      "stop_run",
      "memory_cap_remove",
      "on_exit",
      "finalize_exit",
      "prebuilt_tree_key",
      "prebuilt_tree_unchanged",
      "current_prebuilt",
      "rig_program",
      "claim_rig_nats_host",
      "start_listener",
      "listener_up",
      "listener_answers",
      "announced",
      "start_listening",
      "start_dispatch",
      "start_broker",
      "lock_services",
      "given_services",
      "safe_url",
      "pg_sql",
      "nats_endpoint",
      "nats_ready",
      "connections_needed",
      "docker_daemon",
      "services_docker",
      "container_nats_ready",
      "services_up",
      "services_down",
      "batch_pg_url",
      "own_dispatch",
      "seed_ts",
      "service_value",
      "capture_controller_envoy",
      "map_run",
      "stop_batch",
      "label_failure_reason",
      "label_texts",
    ].map(fn),
    '[ "$(printenv LEGION_E2E_SUBREAPER || :)" = "$$ $(proc_start "$$")" ] || fail "the capture shell is no child subreaper (LEGION_E2E_SUBREAPER is $(printenv LEGION_E2E_SUBREAPER || echo unset)), so its cleanup cannot tell its own processes from others by their line of parents"',
    "prebuilt_tree_key",
  ].join("\n");
}

const foreignKinds = ["unreadable", "readable"] as const;

function runningStart(pid: string): string | undefined {
  try {
    const stat = readFileSync(`/proc/${pid}/stat`, "utf8");
    const fields = stat.slice(stat.lastIndexOf(") ") + 2).split(" ");
    return fields[0] === "Z" ? undefined : fields[19];
  } catch {
    return undefined;
  }
}

function foreignReported(report: string) {
  return foreignKinds.flatMap((kind) => {
    const file = `${report}.${kind}`;
    if (!existsSync(file)) return [];
    const [pid = "", start = ""] = readFileSync(file, "utf8").trim().split(" ");
    return [{ kind, pid, start }];
  });
}

test.skipIf(skip)(
  "controller-p0 T37: scratch Dispatch records six writes and scratch Envoy records the session's sends",
  async () => {
    useRowGuard(60_000);
    const work = path.join(workRoot, "writes");
    const foreign = path.join(workRoot, "foreign");
    mkdirSync(foreign, { recursive: true });
    const request = path.join(foreign, "request");
    const report = path.join(foreign, "process");
    const helper = Bun.spawn(["python3", "-I", "-c", foreignProcesses, request, report], {
      stdio: ["ignore", "ignore", "inherit"],
    });
    try {
      const prelude = capturePrelude();
      const script = path.join(workRoot, "t37-capture.sh");
      writeFileSync(script, `${prelude}\n${captureControl}\n${capture}`);
      runShell(work, [script, here], {
        env: {
          CONTROLLER_P0_FOREIGN_REQUEST: request,
          CONTROLLER_P0_FOREIGN_REPORT: report,
          LEGION_PROOF_DEADLINE_MS: String(
            Date.now() + Math.floor(Math.min(timeLeft(), shellTime().leftMs - LOOP_REPORT_MS))
          ),
        },
      });
      expect(
        foreignReported(report).map(({ kind, pid, start }) => ({
          kind,
          running: runningStart(pid) === start,
        }))
      ).toEqual(foreignKinds.map((kind) => ({ kind, running: true })));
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
      const previews = ["/api/v2/markdown-round-trips", "/api/v2/markdown-file-round-trips"];
      const writes = readJsonLines<unknown>(writesFile)
        .map((value) => DispatchWriteLine.parse(value))
        .filter(({ method, path }) => method !== "POST" || !previews.includes(path));
      const issue = `/api/v1/issues/${x}`;
      const uploads = `/api/v2/issues/${x}/artifacts`;
      const inlineId = writes.find(
        ({ method, path, body }) => method === "POST" && path === uploads && body !== null
      )?.answerId;
      expect(typeof inlineId).toBe("string");
      expect(writes).toEqual([
        expect.objectContaining({
          path: `/api/v2/issues/${x}`,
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
          path: uploads,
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
          path: uploads,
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
          path: `/api/v2/issues/${x}`,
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
      const fixtureOut = process.env.SKILL_SCENARIOS_T37_ENVOY_OUT;
      if (fixtureOut) copyFileSync(envoyFile, fixtureOut);
    } finally {
      for (const { pid, start } of foreignReported(report)) {
        if (runningStart(pid) === start) process.kill(Number(pid), "SIGKILL");
      }
      if (helper.exitCode === null) helper.kill();
      await helper.exited;
      dropRunDatabases(work);
    }
  },
  60_000
);

test("controller-p0 T37: the capture shell keys its tree once, reads the key again as it ends, and fails naming both keys when the checkout changed", () => {
  const dir = path.join(workRoot, "capture-tree-key");
  const { checkout, check } = treeKeyCheckout(dir);
  for (const lib of ["scripts/e2e/lib", "packages/envoy/scripts/lib"]) {
    mkdirSync(path.dirname(path.join(checkout, lib)), { recursive: true });
    symlinkSync(path.join(root, lib), path.join(checkout, lib));
  }
  const script = path.join(dir, "capture.sh");
  const run = (planted: boolean) =>
    check(() => {
      writeFileSync(
        script,
        [
          capturePrelude(),
          "capture_cleanup() { echo cleaned; }",
          "on_exit capture_cleanup",
          ...(planted ? [TREE_TWO] : []),
          "echo captured",
        ].join("\n")
      );
      const result = Bun.spawnSync(
        ["bash", script, path.join(checkout, "packages/pi-legion/scripts/skill-scenarios")],
        {
          env: {
            ...process.env,
            SKILL_SCENARIOS_REQUIRE_PREBUILT: "1",
            SKILL_SCENARIOS_WORK: path.join(dir, "work"),
          },
        }
      );
      return {
        code: result.exitCode,
        stdout: result.stdout.toString(),
        stderr: result.stderr.toString(),
      };
    });
  expect(run(false)).toEqual({ code: 0, stdout: "captured\ncleaned\n", stderr: "", scans: 2 });
  expect(run(true)).toEqual({
    code: 1,
    stdout: "captured\ncleaned\n",
    stderr: KEY_CHANGED,
    scans: 2,
  });
});

test.each([
  ["foreign_started", "the row's helper started no unreadable foreign process"],
  ["own_walk_checked", "the capture's own unreadable process"],
])(
  "controller-p0 T37: %s names the process it waited for when that never comes",
  (probe, message) => {
    const dir = path.join(workRoot, `withheld-${probe}`);
    mkdirSync(dir);
    const result = Bun.spawnSync(
      [
        "bash",
        "-c",
        [
          "set -euo pipefail",
          scriptFunctions(rig)("fail"),
          captureControl,
          "R=$1 CONTROLLER_P0_FOREIGN_REQUEST=$1/request CONTROLLER_P0_FOREIGN_REPORT=$1/report",
          'mkfifo "$1/held"; exec {held}<>"$1/held"',
          "proc_start() { echo 1; }",
          'python3() { read -r -N 1 -u "$held" _; }',
          "trap 'for pid in $(jobs -pr); do kill \"$pid\" 2>/dev/null || :; done; wait' EXIT",
          probe,
        ].join("\n"),
        "-",
        dir,
      ],
      {
        env: { ...process.env, LEGION_PROOF_DEADLINE_MS: String(Date.now() + 500) },
        timeout: Math.floor(timeLeft()),
      }
    );
    expect(result.exitCode).toBe(1);
    expect(result.stderr.toString()).toContain(message);
    expect(result.stderr.toString()).toContain("by the case deadline");
  }
);
