import { beforeAll, expect, test } from "bun:test";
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
import { spawnWithinAsync, type Wait } from "@legion/test-fixtures/row-clock";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { writtenLines } from "@legion/test-fixtures/transcript-lines";
import { scriptAssignments, scriptFunctions } from "../../../../scripts/e2e/lib/script-functions";
import { hasJetStream } from "../../test/nats-jetstream";
import { controllerP0Services } from "./controller-p0-services";
import { MODEL_STANDIN_MESSAGE } from "./model-standin";
import { withNamedLogs } from "./named-logs";
import { runEvidenceDir } from "./scored-runs";
import {
  ControllerP0Captured,
  ControllerP0Fixture,
  DispatchWriteLine,
  EnvoySentLine,
  RunRow,
} from "./scored-runs-contracts";
import { rowLimit } from "./test-limit";

const here = import.meta.dir;
const root = path.resolve(here, "../../../..");
const rig = path.join(here, "rig.sh");
const omp = process.env.LEGION_TEST_OMP;
const postgres = process.env.LEGION_TEST_PG_DSN;
// Under bazel test, the target's nats_jetstream service names its one server first in
// LEGION_TEST_NATS_URLS (bazel/go/services.bzl); outside Bazel, LEGION_TEST_NATS_URL names a running
// server, which must run JetStream for the rig to take it (controller-p0-services.ts).
const nats = process.env.LEGION_TEST_NATS_URLS?.split(",")[0] || process.env.LEGION_TEST_NATS_URL;
const docker = Bun.which("docker");
const services = controllerP0Services(
  postgres,
  nats,
  postgres && nats ? await hasJetStream(nats) : false
);
const podServices = services.SKILL_SCENARIOS_POSTGRES_URL !== undefined;
const missing = [
  !omp && "the pinned Oh My Pi (LEGION_TEST_OMP)",
  !podServices &&
    docker === null &&
    "scratch Postgres and NATS (LEGION_TEST_PG_DSN and LEGION_TEST_NATS_URLS or LEGION_TEST_NATS_URL, or Docker)",
].filter(Boolean);
const skip = missing.length > 0 && process.env.GITHUB_ACTIONS !== "true";
if (skip)
  console.error(
    `UNKNOWN: the two controller-p0 process rows need ${missing.join(" and ")}; they do not run here`
  );

const workRoot = temporaryDirectory("rig-controller-p0");

// Bazel passes rlocationpaths, but the rig runs from a copy of the workspace rather than the
// runfiles root. Outside Bazel, callers may give absolute paths, or give none and take the
// programs the beforeAll below builds.
const prebuilt = Object.fromEntries(
  [
    "SKILL_SCENARIOS_PREBUILT_TEXTS",
    "SKILL_SCENARIOS_PREBUILT_LISTENER",
    "SKILL_SCENARIOS_PREBUILT_DISPATCH",
    "SKILL_SCENARIOS_PREBUILT_FIXTUREBUCKETS",
    "SKILL_SCENARIOS_PREBUILT_CONNECTIONS",
    "SKILL_SCENARIOS_PREBUILT_LOOPBACKHOST",
  ].map((name) => {
    const value = process.env[name];
    return [
      name,
      value && !path.isAbsolute(value) && process.env.TEST_SRCDIR
        ? path.join(process.env.TEST_SRCDIR, value)
        : value,
    ];
  })
);

/** The checkout's label-texts.sh key: rig.sh runs a prebuilt program only for the tree it names. */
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

// Bind the prebuilt Go programs to the tree they were built from: given ones to the tree as this
// test process starts, and the ones built below to the tree as their build starts. A later control
// that changes the same checkout must compile its own tree instead of using these executables.
const givenPrebuilt = Boolean(process.env.TEST_SRCDIR) || Object.values(prebuilt).some(Boolean);
let prebuiltTree = givenPrebuilt ? treeKey() : undefined;

/**
 * How many times its slowest reading each build below may take. A reading is a cold build (an
 * empty Go build cache), after the builds before it in this order, in a gVisor build-cluster Job;
 * a build's slowest reading is the slowest over every such Job measured, on four kinds of node.
 * The room holds a build 7 times as slow as its slowest reading on a kind of node whose builds
 * take 1.6 times as long as another's (the most that one kind's median reading of a build exceeded
 * another kind's): 7 times 1.6, rounded up. That is more than 9, twice the 4.5 times slower that
 * pods ran this suite's rows than those Jobs, which
 * docs/testing/a-bun-test-waits-for-its-fact-and-its-command-sets-its-one-guard.md asks of a
 * process run's bound.
 */
const COLD_BUILD_ROOM = 12;

/** One of the rig's Go programs, built in CWD by the command line ARGV gives for the directory the
 *  programs go in, and the path PROGRAM gives for it there. */
interface RigBuild {
  readonly name: string;
  readonly wait: Wait;
  readonly cwd: string;
  readonly argv: (programs: string) => string[];
  readonly program: (programs: string) => string;
}

/** rig.sh's own build of NAME, `go build PKG` in packages/envoy (rig_program), which builds ./cmd/dispatch
 *  with -tags testhooks, the test server every launcher of one builds. */
function envoyBuild(name: string, pkg: string, slowestMs: number): RigBuild {
  const tags = pkg === "./cmd/dispatch" ? ["-tags", "testhooks"] : [];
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
      pkg,
    ],
    program: (programs) => path.join(programs, path.basename(pkg)),
  };
}

// Outside Bazel, where no variable names them, the rig's six Go programs are built once before the
// rows, so a row's runShell bound holds its run and not a cold compile, whose length is the
// machine's and the tree's.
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
  // label-texts.sh's compile, run as the build's own process so that its bound's kill ends the
  // compile. label-texts.sh takes the directory's workflow.test, daemon.test and api.test.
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
  // It takes fixturebuckets' reading, not its own (0.7 s at most): it builds after fixturebuckets
  // and reuses its packages, so its own reading is no cold build.
  envoyBuild(
    "SKILL_SCENARIOS_PREBUILT_LOOPBACKHOST",
    "./internal/testnats/cmd/loopbackhost",
    18_300
  ),
];
const rigBuildsLimit = rowLimit(...rigBuilds.map(({ wait }) => wait));

beforeAll(async () => {
  if (missing.length > 0 || givenPrebuilt) return;
  const key = treeKey();
  const programs = path.join(workRoot, "programs");
  mkdirSync(programs);
  for (const { name, wait, cwd, argv, program } of rigBuilds) {
    const { exitCode, stderr } = await spawnWithinAsync(wait, argv(programs), { cwd });
    if (exitCode !== 0) throw new Error(`${wait.part} exited ${exitCode}: ${stderr}`);
    prebuilt[name] = program(programs);
  }
  prebuiltTree = key;
}, rigBuildsLimit);

/** One `bash ARGS` a row ran in its work directory with the rig's environment: its exit status
 * and its output. */
interface ShellRun {
  readonly code: number | null;
  readonly output: string;
}

/** What a row gives a run beside its arguments: its stdin, and variables added to the ones every
 *  run gets. */
interface ShellOptions {
  readonly input?: string;
  readonly env?: Record<string, string>;
}

/** Runs `bash ARGS` from the repository root on WORK, with `input` as its stdin and `env` added to
 *  the variables every run gets, and asserts nothing of the run. */
function spawnShell(
  work: string,
  args: string[],
  { input, env = {} }: ShellOptions = {}
): ShellRun {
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
      ...prebuilt,
      SKILL_SCENARIOS_PREBUILT_KEY: prebuiltTree,
      SKILL_SCENARIOS_REQUIRE_PREBUILT: process.env.TEST_SRCDIR ? "1" : undefined,
      PATH: `${bin}${path.delimiter}${process.env.PATH ?? ""}`,
      CONTROLLER_P0_DOCKER_PATH: process.env.PATH ?? "",
      CONTROLLER_P0_DOCKER_ERRORS: errors,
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
    timeout: 900_000,
  });
  return {
    code: result.exitCode,
    output: `${result.stdout}${result.stderr}${
      result.exitCode === 0 ? "" : readFileSync(errors, "utf8")
    }`,
  };
}

/** Fails unless RUN exited 0, naming its output when it did not, with each service log that
 *  output names (`withNamedLogs`), since the row's directory goes with the file. */
function expectRan(run: ShellRun): void {
  expect({ code: run.code, output: run.code === 0 ? "" : withNamedLogs(run.output) }).toEqual({
    code: 0,
    output: "",
  });
}

/** Runs `bash ARGS` from the repository root on WORK as `spawnShell` does, and returns its output;
 *  a run that fails fails the row (`expectRan`). */
function runShell(work: string, args: string[], options: ShellOptions = {}) {
  expect(missing).toEqual([]);
  const run = spawnShell(work, args, options);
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

/** T36's cap on its controller's sent start-turn mark (rig.sh's
 *  SKILL_SCENARIOS_STARTUP_TURN_CAP_MS, which the pane gets as ENVOY_STARTUP_TURN_CAP_MS). The
 *  daemon stand-in sends no start, so the kept tick's card waits out pi-envoy's cap from the mark's
 *  send before its wake starts the turn: 30 s unset (STARTUP_TURN_CAP_MS). Every scored run keeps
 *  the 30 s. */
const T36_STARTUP_TURN_CAP_MS = "3000";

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
 * stops the work that needs it: the batch is there once the profile was made, and the run's files
 * once the batch passed.
 */
interface KeptTick {
  /** `rig.sh profile tick`. */
  readonly profile: ShellRun;
  /** What followed a profile that was made. */
  readonly ran: KeptTickBatch | undefined;
}

/** The batch of T36, once its profile was made. */
interface KeptTickBatch {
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
 * The whole action of T36, in WORK: makes the label's profile, runs the label's controller-p0
 * batch, and reads every file of its run the row asserts on. It asserts nothing. A profile or a
 * batch that failed stops it there, since what follows needs what that step makes.
 */
function observeKeptTick(work: string): KeptTick {
  const profile = spawnShell(work, [rig, "profile", "tick", root]);
  if (profile.code !== 0) return { profile, ran: undefined };
  const batch = spawnShell(work, [rig, "batch-scored", "controller-p0", "1", "tick"], {
    env: { SKILL_SCENARIOS_STARTUP_TURN_CAP_MS: T36_STARTUP_TURN_CAP_MS },
  });
  if (batch.code !== 0) return { profile, ran: { batch, files: undefined } };
  const name = "controller-p0-claude-tick-1";
  const run = path.join(work, "maps", "runs", name);
  const read = (file: string) => readFileSync(path.join(run, file), "utf8");
  const why = existsSync(path.join(run, "rig-error.txt")) ? read("rig-error.txt") : "";
  const sessions = path.join(run, "sessions");
  return {
    profile,
    ran: {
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
          readJsonLines<{ path: string; status: number }>(
            path.join(runEvidenceDir(run), "daemon.log")
          )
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
      const { batch, files } = ran;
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
      const paneEnv = readValue(files.paneEnv);
      expect(paneEnv).toContain(
        `DISPATCH_TOKEN_FILE=${realpathSync(work)}/services/dispatch-token\n`
      );
      expect(paneEnv).not.toContain("DISPATCH_TOKEN_BROKER=");
      expect(paneEnv).toContain(`ENVOY_STARTUP_TURN_CAP_MS=${T36_STARTUP_TURN_CAP_MS}\n`);
      expect(files.agentSecrets).toBe(true);
      const controllerRoot = path.join(
        root,
        "packages/daemon/internal/prompts/roles/controller.md"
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

// The control of the capture's cleanup, which ends only processes of its own. The cleanup's walk
// (run_env_pids, procs_naming in scripts/e2e/lib/process-tree.sh) cannot read the environment of a
// process of this user that the kernel keeps from this user, so it judges that process by its line
// of parents. A process the capture did not start is none of its own, whatever that line, as the
// rig's own Postgres container is (Docker runs it as this user, under a shim that pid 1 adopts).
// This program, which the row starts before the capture and so outside the capture shell's tree,
// waits for REQUEST, forks two processes of this user and exits, so the kernel gives both to the
// reaper above the row's own process (pid 1, or a child subreaper above it): one that made itself
// not dumpable, whose environment the kernel then keeps from this user, and one that did not. Each
// writes `PID START` (field 22 of its stat) to REPORT.KIND once its parent is that reaper, and
// then waits to be killed.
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

// foreign_started makes the request foreignProcesses waits for, and holds each of its two processes
// to the case the control is for: a process of this user that started after this shell and is not
// below it, whose parent is pid 1 or one of this shell's own parents, the reapers a walk that reads
// no child subreaper takes for the run's own; the unreadable one's environment is one the kernel
// keeps from this user, and the readable one's is not. own_walk_checked holds the walk to both
// sides of its judgment while both run: a process this shell started that made itself not dumpable
// may carry the run's mark, so the walk names it and fails with 2, and no foreign process is named.
// Neither foreign process carries the run's mark, so the cleanup at the capture's exit must end
// neither and must not fail on the unreadable one.
const captureControl = `
shell_line_has() {
  local p=$$
  while p=$(proc_parent "$p") && [ -n "$p" ] && [ "$p" != 0 ]; do
    [ "$p" != "$1" ] || [ "$(proc_start "$p")" != "$2" ] || return 0
  done
  return 1
}
foreign_started() {
  local kind pid start parent waited shell
  shell=$(proc_start "$$")
  : >"$CONTROLLER_P0_FOREIGN_REQUEST"
  for kind in unreadable readable; do
    waited=0
    until [ -s "$CONTROLLER_P0_FOREIGN_REPORT.$kind" ]; do
      [ "$waited" -lt 6000 ] || fail "the row's helper started no $kind foreign process within 60 s"
      sleep 0.01
      waited=$((waited + 1))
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
  local own walked=0 waited=0
  python3 -I -c 'import ctypes, signal, sys
libc = ctypes.CDLL(None, use_errno=True)
if libc.prctl(4, 0, 0, 0, 0) != 0 or libc.prctl(3, 0, 0, 0, 0) != 0: sys.exit("PR_SET_DUMPABLE 0 did not hold")
open(sys.argv[1], "w").close()
signal.pause()' "$R/own-unreadable.ready" &
  own=$!
  until [ -e "$R/own-unreadable.ready" ]; do
    kill -0 "$own" 2>/dev/null || fail "the capture's own unreadable process $own exited"
    [ "$waited" -lt 6000 ] || fail "the capture's own unreadable process $own was not ready within 60 s"
    sleep 0.01
    waited=$((waited + 1))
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
  [ "$run_swept" = 0 ] && [ "$batch_swept" = 0 ] || exit "$((status == 0 ? 1 : status))"
}
on_exit capture_cleanup
foreign_started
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
own_walk_checked
`;

const foreignKinds = ["unreadable", "readable"] as const;

/** The start of PID (field 22 of /proc/PID/stat) while it runs, and undefined once it has ended or
 *  is a zombie. */
function runningStart(pid: string): string | undefined {
  try {
    const stat = readFileSync(`/proc/${pid}/stat`, "utf8");
    const fields = stat.slice(stat.lastIndexOf(") ") + 2).split(" ");
    return fields[0] === "Z" ? undefined : fields[19];
  } catch {
    return undefined;
  }
}

/** Each process foreignProcesses reported under REPORT, with its kind, pid and start. */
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
    const work = path.join(workRoot, "writes");
    const foreign = path.join(workRoot, "foreign");
    mkdirSync(foreign, { recursive: true });
    const request = path.join(foreign, "request");
    const report = path.join(foreign, "process");
    // Started before the capture, so neither process it forks is below the capture's shell.
    const helper = Bun.spawn(["python3", "-I", "-c", foreignProcesses, request, report], {
      stdio: ["ignore", "ignore", "inherit"],
    });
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
        // As rig.sh's run and batch commands do, the capture runs as a child subreaper:
        // scripts/e2e/lib/subreaper.sh runs this script again under subreaper.py, so every process
        // the capture starts stays below its shell, and its cleanup's walk judges an environment it
        // cannot read by that line of parents (run_descendant, scripts/e2e/lib/process-tree.sh),
        // which a process of this user that the capture did not start never reaches.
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
        '. "$root/packages/envoy/scripts/lib/pg-url.sh"',
        // As rig.sh sources it: services_up, given no servers, claims the loopback address its
        // NATS container listens on, and services_down releases it.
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
          "current_prebuilt",
          "rig_program",
          "claim_rig_nats_host",
          "start_listener",
          "listener_up",
          "listener_answers",
          "start_dispatch",
          "start_broker",
          "lock_services",
          "given_services",
          "safe_url",
          "pg_sql",
          "nats_endpoint",
          "nats_ready",
          "nats_endpoint",
          "connections_needed",
          "services_up",
          "services_down",
          "batch_pg_url",
          "own_dispatch",
          "seed_ts",
          "service_value",
          "capture_controller_envoy",
          "map_run",
          "stop_batch",
        ].map(fn),
        // A shell that is no child subreaper (no python3, or a refused mark) would judge a process
        // of this user that pid 1 adopted during the capture as possibly its own, and its cleanup
        // would fail on it.
        '[ "$(printenv LEGION_E2E_SUBREAPER || :)" = "$$ $(proc_start "$$")" ] || fail "the capture shell is no child subreaper (LEGION_E2E_SUBREAPER is $(printenv LEGION_E2E_SUBREAPER || echo unset)), so its cleanup cannot tell its own processes from others by their line of parents"',
      ].join("\n");
      // subreaper.sh runs the script again by its path, so the capture is a file, not stdin.
      const script = path.join(workRoot, "t37-capture.sh");
      writeFileSync(script, `${prelude}\n${captureControl}\n${capture}`);
      runShell(work, [script, here], {
        env: { CONTROLLER_P0_FOREIGN_REQUEST: request, CONTROLLER_P0_FOREIGN_REPORT: report },
      });
      // The capture's cleanup ended neither foreign process: each still runs from its own start.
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
      for (const { pid, start } of foreignReported(report)) {
        if (runningStart(pid) === start) process.kill(Number(pid), "SIGKILL");
      }
      if (helper.exitCode === null) helper.kill();
      await helper.exited;
      dropRunDatabases(work);
    }
  },
  900_000
);
