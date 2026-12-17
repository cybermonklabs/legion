import { expect, test } from "bun:test";
import { copyFileSync, existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";

const scratch = temporaryDirectories("daemon-go-job");
const root = join(import.meta.dir, "../../..");
const runner = join(import.meta.dir, "daemon-go-job-run.sh");
const postgresCommand = Bun.spawnSync(
  ["bash", join(root, ".github/scripts/postgres-service-settings.sh"), "--command"],
  { stdout: "pipe", stderr: "pipe" }
);
const connectionSetting = /(?:^|\s)max_connections=(\d+)(?:\s|$)/.exec(
  postgresCommand.stdout.toString()
);
if (postgresCommand.exitCode !== 0 || !connectionSetting) {
  throw new Error(
    `could not read PostgreSQL connection limit: ${postgresCommand.stderr.toString()}`
  );
}
const maxConnections = Number(connectionSetting[1]);

// A small checkout with its own origin/main makes the client's history checks independent of CI checkout depth.
function checkout(dir: string): string {
  const repo = join(dir, "repo");
  const e2e = join(repo, "scripts/e2e");
  mkdirSync(join(e2e, "lib"), { recursive: true });
  mkdirSync(join(repo, "packages/daemon"), { recursive: true });
  writeFileSync(join(repo, "packages/daemon/go.mod"), "module example.test/daemon\n\ngo 1.24\n");
  for (const file of [
    "daemon-go-job.sh",
    "daemon-go-job.yaml",
    "lib/daemon-go-job-run.sh",
    "lib/report-port.sh",
  ]) {
    copyFileSync(join(root, "scripts/e2e", file), join(e2e, file));
  }
  const env = Object.fromEntries(
    Object.entries(process.env).filter(([key]) => !key.startsWith("GIT_"))
  );
  env.GIT_CONFIG_GLOBAL = "/dev/null";
  env.GIT_CONFIG_NOSYSTEM = "1";
  for (const args of [
    ["init", "-q", "-b", "main"],
    ["add", "."],
    ["-c", "user.name=Fixture", "-c", "user.email=fixture@example.com", "commit", "-qm", "fixture"],
    ["update-ref", "refs/remotes/origin/main", "HEAD"],
  ]) {
    const result = Bun.spawnSync(["git", ...args], {
      cwd: repo,
      env,
      stdout: "pipe",
      stderr: "pipe",
    });
    if (result.exitCode !== 0) throw new Error(`git ${args[0]}: ${result.stderr.toString()}`);
  }
  return repo;
}

function fakePostgres(bin: string): void {
  writeFileSync(join(bin, "pg_config"), `#!/bin/sh\nprintf '%s\\n' ${JSON.stringify(bin)}\n`, {
    mode: 0o755,
  });
  writeFileSync(join(bin, "pg_ctl"), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
  writeFileSync(
    join(bin, "psql"),
    `#!/bin/bash
case "$*" in
  *rolsuper*) echo "\${PG_SUPER:-t}";;
  *max_connections*) echo "\${PG_CONNECTIONS:-${maxConnections}}";;
  *max_prepared_transactions*) echo "\${PG_PREPARED:-10}";;
esac
`,
    { mode: 0o755 }
  );
}

function validSettings(dir: string): string {
  const path = join(dir, "settings.json");
  writeFileSync(
    path,
    JSON.stringify({
      bucket: "example",
      labelDomain: "example.org",
      managerKubeconfig: "/example",
      nodeSelector: { "cloud.google.com/compute-class": "spot" },
      owner: "owner",
      project: "infra",
    })
  );
  return path;
}

function clientArgs(repo: string, args: string[]): string[] {
  return ["bash", join(repo, "scripts/e2e/daemon-go-job.sh"), ...args];
}

function client(repo: string, args: string[], env: Record<string, string | undefined> = {}) {
  return Bun.spawnSync(clientArgs(repo, args), {
    cwd: repo,
    env: { ...process.env, ...env },
    stdout: "pipe",
    stderr: "pipe",
  });
}

function run(...args: string[]) {
  const repo = checkout(scratch());
  return client(repo, args, { LEGION_BUILD_JOB_SETTINGS: "" });
}

test("the client refuses an unknown flag", () => {
  const result = run("--unknown");
  expect(result.exitCode).toBe(2);
  expect(result.stderr.toString()).toContain("unknown flag");
});

test("the client refuses a step without a test", () => {
  const result = run(
    "--ref",
    "HEAD",
    "--step",
    "packages/daemon:./internal/admit:",
    "--out",
    "/nonexistent"
  );
  expect(result.exitCode).toBe(2);
  expect(result.stderr.toString()).toContain("invalid step");
});

test("the client refuses a step whose test name contains a line break", () => {
  const result = run(
    "--ref",
    "HEAD",
    "--step",
    "packages/daemon:./internal/admit:TestExample\nNOT_A_TEST",
    "--out",
    "/nonexistent"
  );
  expect(result.exitCode).toBe(2);
  expect(result.stderr.toString()).toContain("invalid step");
});

test("the client refuses a missing settings file", () => {
  const result = run(
    "--ref",
    "HEAD",
    "--step",
    "packages/daemon:./internal/admit:TestExample",
    "--out",
    "/nonexistent"
  );
  expect(result.exitCode).toBe(2);
  expect(result.stderr.toString()).toContain("LEGION_BUILD_JOB_SETTINGS");
});

test("the client refuses a settings file missing a required key", () => {
  const dir = scratch();
  const repo = checkout(dir);
  const settings = join(dir, "settings.json");
  writeFileSync(
    settings,
    JSON.stringify({
      bucket: "example",
      labelDomain: "example.org",
      managerKubeconfig: "/example",
      nodeSelector: { "cloud.google.com/compute-class": "spot" },
      owner: "owner",
    })
  );
  const result = client(
    repo,
    [
      "--ref",
      "HEAD",
      "--step",
      "packages/daemon:./internal/intake:TestExample",
      "--session",
      "abc",
      "--out",
      join(dir, "out"),
    ],
    { LEGION_BUILD_JOB_SETTINGS: settings }
  );
  expect(result.exitCode).toBe(2);
  expect(result.stderr.toString()).toContain("settings need");
});

test("the client refuses an unrelated environment variable", () => {
  for (const name of ["HOME", "DISPATCH_TEST_DATABASE_URL", "BROKER_TEST_DATABASE_URL"]) {
    const result = run(
      "--ref",
      "HEAD",
      "--step",
      "packages/daemon:./internal/admit:TestExample",
      "--env",
      `${name}=wrong`,
      "--out",
      "/nonexistent"
    );
    expect(result.exitCode).toBe(2);
    expect(result.stderr.toString()).toContain("invalid --env");
  }
});

test("the client refuses a runner-owned environment name", () => {
  const result = run(
    "--ref",
    "HEAD",
    "--step",
    "packages/daemon:./internal/intake:TestExample",
    "--env",
    "LEGION_TEST_PG_DSN=wrong",
    "--out",
    "/nonexistent"
  );
  expect(result.exitCode).toBe(2);
  expect(result.stderr.toString()).toContain("LEGION_TEST_PG_DSN");
  expect(result.stderr.toString()).toContain("runner-owned");
});

test("verdicts require top-level events and retain each package's worst result", () => {
  const dir = scratch();
  const log = join(dir, "step.log");
  const events = [
    ["pass", "a", "TestPass"],
    ["fail", "a", "TestFail"],
    ["skip", "a", "TestSkip"],
    ["skip", "a", "TestSharedSkip"],
    ["pass", "b", "TestSharedSkip"],
    ["pass", "a", "TestSharedFail"],
    ["fail", "b", "TestSharedFail"],
    ["pass", "a", "TestParent/child"],
  ].map(([Action, pkg, Test]) =>
    JSON.stringify({ Action, Package: `example.test/fixture/${pkg}`, Test })
  );
  writeFileSync(log, `${events.join("\n")}\n`);
  const names = [
    "TestPass",
    "TestFail",
    "TestSkip",
    "TestMissing",
    "TestSharedSkip",
    "TestSharedFail",
    "TestParent",
  ];
  const result = Bun.spawnSync(
    [
      "bash",
      "-c",
      'source "$1"; daemon_go_results "$2" "$3" "$4"',
      "_",
      runner,
      log,
      JSON.stringify(names),
      "example.test/fixture",
    ],
    { stdout: "pipe", stderr: "pipe" }
  );
  expect(result.exitCode).toBe(0);
  expect(result.stdout.toString()).toBe(
    "TestPass\tPASS\t./a\nTestFail\tFAIL\t./a\nTestSkip\tSKIP\t./a\nTestMissing\tMISSING\tnone\nTestSharedSkip\tSKIP\t./a,./b\nTestSharedFail\tFAIL\t./a,./b\nTestParent\tMISSING\tnone\n"
  );
});

test("Go JSON events distinguish NUL output, printed pass lines and package results", () => {
  const dir = scratch();
  mkdirSync(join(dir, "a"));
  mkdirSync(join(dir, "b"));
  writeFileSync(join(dir, "go.mod"), "module example.test/fixture\n\ngo 1.24\n");
  writeFileSync(
    join(dir, "a", "a_test.go"),
    `package a
import ("fmt"; "testing")
func TestShared(t *testing.T) { t.Logf("frame %s", []byte{1,0,2}) }
func TestOnlyA(t *testing.T) {}
func TestPrint(t *testing.T) { fmt.Println("--- PASS: TestNeverRan (0.00s)") }
`
  );
  writeFileSync(
    join(dir, "b", "b_test.go"),
    `package b
import "testing"
func TestShared(t *testing.T) { t.Skip("skip") }
`
  );
  const go = Bun.spawnSync(["go", "test", "-json", "-count=1", "./a", "./b"], {
    cwd: dir,
    env: { ...process.env, GOWORK: "off" },
    stdout: "pipe",
    stderr: "pipe",
  });
  expect(go.exitCode).toBe(0);
  const events = join(dir, "events.jsonl");
  writeFileSync(events, go.stdout);
  const result = Bun.spawnSync(
    [
      "bash",
      "-c",
      'source "$1"; daemon_go_results "$2" "$3" "$4"',
      "_",
      runner,
      events,
      JSON.stringify(["TestShared", "TestNeverRan", "TestOnlyA"]),
      "example.test/fixture",
    ],
    { stdout: "pipe", stderr: "pipe" }
  );
  expect(result.exitCode).toBe(0);
  expect(result.stdout.toString()).toBe(
    "TestShared\tSKIP\t./a,./b\nTestNeverRan\tMISSING\tnone\nTestOnlyA\tPASS\t./a\n"
  );
});

test("a patch that does not apply is refused before uploading", () => {
  const dir = scratch();
  const repo = checkout(dir);
  const patch = join(dir, "bad.patch");
  writeFileSync(
    patch,
    "diff --git a/missing b/missing\n--- a/missing\n+++ b/missing\n@@ -1 +1 @@\n-old\n+new\n"
  );
  const settings = validSettings(dir);
  const result = client(
    repo,
    [
      "--ref",
      "HEAD",
      "--step",
      "packages/daemon:./internal/intake:TestExample",
      "--patch",
      patch,
      "--session",
      "abc",
      "--session-title",
      "fixture",
      "--out",
      join(dir, "out"),
    ],
    { LEGION_BUILD_JOB_SETTINGS: settings }
  );
  expect(result.exitCode).toBe(2);
  expect(result.stderr.toString()).toContain("patch does not apply");
});

test("an unpushed ref is bundled and sent as an input", () => {
  const dir = scratch();
  const repo = checkout(dir);
  const bin = join(dir, "bin");
  mkdirSync(bin);
  const commit = Bun.spawnSync(
    [
      "git",
      "-c",
      "user.name=Fixture",
      "-c",
      "user.email=fixture@example.com",
      "commit",
      "--allow-empty",
      "-qm",
      "ahead",
    ],
    { cwd: repo, stdout: "pipe", stderr: "pipe" }
  );
  expect(commit.exitCode).toBe(0);
  const head = Bun.spawnSync(["git", "rev-parse", "HEAD"], {
    cwd: repo,
    stdout: "pipe",
    stderr: "pipe",
  });
  expect(head.exitCode).toBe(0);
  writeFileSync(
    join(bin, "gcloud"),
    '#!/bin/bash\ncase "$*" in *legion.bundle*) git bundle list-heads "$4" > "$BUNDLE_MARKER"; exit 1;; esac\n',
    { mode: 0o755 }
  );
  const settings = validSettings(dir);
  const result = client(
    repo,
    [
      "--ref",
      "HEAD",
      "--step",
      "packages/daemon:./internal/intake:TestExample",
      "--session",
      "abc",
      "--session-title",
      "fixture",
      "--out",
      join(dir, "out"),
    ],
    {
      LEGION_BUILD_JOB_SETTINGS: settings,
      BUNDLE_MARKER: join(dir, "marker"),
      PATH: `${bin}:${process.env.PATH}`,
    }
  );
  expect(result.exitCode).toBe(3);
  expect(readFileSync(join(dir, "marker"), "utf8")).toContain(head.stdout.toString().trim());
});

test("an upload failure has no verdict and exits 3", () => {
  const dir = scratch();
  const repo = checkout(dir);
  const bin = join(dir, "bin");
  mkdirSync(bin);
  writeFileSync(join(bin, "gcloud"), '#!/bin/sh\necho reached > "$UPLOAD_MARKER"\nexit 1\n', {
    mode: 0o755,
  });
  const settings = validSettings(dir);
  const result = client(
    repo,
    [
      "--ref",
      "HEAD",
      "--step",
      "packages/daemon:./internal/intake:TestExample",
      "--session",
      "abc",
      "--session-title",
      "fixture",
      "--out",
      join(dir, "out"),
    ],
    {
      LEGION_BUILD_JOB_SETTINGS: settings,
      UPLOAD_MARKER: join(dir, "upload-marker"),
      PATH: `${bin}:${process.env.PATH}`,
    }
  );
  expect(result.exitCode).toBe(3);
  expect(result.stderr.toString()).toContain("could not obtain a verdict");
  expect(readFileSync(join(dir, "upload-marker"), "utf8")).toBe("reached\n");
  expect(result.stdout.toString()).not.toContain("VERDICT");
});

test("a verdict that omits a requested test is not evidence", () => {
  const dir = scratch();
  const repo = checkout(dir);
  const bin = join(dir, "bin");
  mkdirSync(bin);
  writeFileSync(
    join(bin, "kubectl"),
    `#!/bin/bash\ncase "$*" in *--dry-run=server*) printf kueue.x-k8s.io/multikueue;; *"get job"*) printf '{"status":{"conditions":[{"type":"Complete","status":"True"}]}}';; *) printf job;; esac\n`,
    { mode: 0o755 }
  );
  writeFileSync(
    join(bin, "gcloud"),
    `#!/bin/bash
case "$*" in
  *"objects describe"*) echo 1;;
  *verdict.tsv*) printf '1\\tTestFirst\\tPASS\\t./internal/admit\\n' > "\${@: -1}";;
esac
`,
    { mode: 0o755 }
  );
  const settings = validSettings(dir);
  const result = client(
    repo,
    [
      "--ref",
      "HEAD",
      "--step",
      "packages/daemon:./internal/admit:TestFirst,TestSecond",
      "--session",
      "abc",
      "--session-title",
      "fixture",
      "--out",
      join(dir, "out"),
    ],
    { LEGION_BUILD_JOB_SETTINGS: settings, PATH: `${bin}:${process.env.PATH}` }
  );
  expect(result.exitCode).toBe(3);
  expect(result.stderr.toString()).toContain("verdict does not match");
  expect(result.stdout.toString()).not.toContain("VERDICT");
});

test("the client retries a Job read and reports missing evidence", () => {
  const dir = scratch();
  const repo = checkout(dir);
  const bin = join(dir, "bin");
  const out = join(dir, "out");
  mkdirSync(bin);
  mkdirSync(out);
  writeFileSync(join(bin, "sleep"), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
  writeFileSync(
    join(bin, "kubectl"),
    '#!/bin/bash\ncase "$*" in *--dry-run=server*) printf kueue.x-k8s.io/multikueue;; *"get jobs -l"*) printf \'{"items":[]}\';; *"get job"*) if [ ! -f "$JOB_EVENTS" ]; then echo first > "$JOB_EVENTS"; echo temporary >&2; exit 1; fi; printf \'{"status":{"conditions":[{"type":"Complete","status":"True"}]}}\';; *" delete "*) echo deleted >> "$JOB_EVENTS";; *) printf job;; esac\n',
    { mode: 0o755 }
  );
  writeFileSync(
    join(bin, "gcloud"),
    '#!/bin/bash\nfor arg; do last=$arg; done\ncase "$*" in *"objects describe"*) echo 1;; *verdict.tsv*) echo attempted >> "$JOB_COPIES"; exit 1;; *bootstrap.log*) printf "no cc for --race\\n" > "$last";; *step-1.log*) printf "partial log\\n" > "$last";; esac\n',
    { mode: 0o755 }
  );
  const settings = validSettings(dir);
  const result = client(
    repo,
    [
      "--ref",
      "HEAD",
      "--step",
      "packages/daemon:./internal/intake:TestExample",
      "--session",
      "abc",
      "--session-title",
      "fixture",
      "--out",
      out,
    ],
    {
      LEGION_BUILD_JOB_SETTINGS: settings,
      JOB_EVENTS: join(dir, "job-events"),
      JOB_COPIES: join(dir, "job-copies"),
      PATH: `${bin}:${process.env.PATH}`,
    }
  );
  expect(result.exitCode).toBe(3);
  expect(result.stderr.toString()).toContain("cannot read verdict.tsv of the completed Job");
  expect(result.stderr.toString()).toContain("no cc for --race");
  expect(readFileSync(join(out, "step-1.log"), "utf8")).toBe("partial log\n");
  // The Job completed, so the client keeps it; it reads the verdict once while it polls and five
  // times after the Job completed.
  expect(readFileSync(join(dir, "job-events"), "utf8")).toBe("first\n");
  expect(result.stderr.toString()).toContain("daemon-go-job: kept finished Job job");
  expect(readFileSync(join(dir, "job-copies"), "utf8")).toBe("attempted\n".repeat(6));
  expect(result.stdout.toString()).toContain("Job admission: suspended=false start=not-started");
  expect(result.stdout.toString()).not.toContain("VERDICT");
});

// The bucket's output of a completed one-step run whose TestExample passed.
function completedRun(dir: string): string {
  const fixture = join(dir, "remote");
  mkdirSync(join(fixture, "artifacts"), { recursive: true });
  writeFileSync(join(fixture, "artifacts/evidence.txt"), "step evidence\n");
  writeFileSync(join(fixture, "verdict.tsv"), "1\tTestExample\tPASS\t./internal/intake\n");
  writeFileSync(join(fixture, "run.json"), '{"step_exit_codes":[0]}\n');
  writeFileSync(join(fixture, "step-1.log"), "completed\n");
  writeFileSync(join(fixture, "step-1.stderr.log"), "");
  const packed = Bun.spawnSync(
    ["tar", "-C", fixture, "-cf", join(fixture, "artifacts.tar"), "artifacts"],
    { stdout: "pipe", stderr: "pipe" }
  );
  expect(packed.exitCode).toBe(0);
  return fixture;
}

test("a Job that completes as the polling ends still gives its verdict", () => {
  const dir = scratch();
  const repo = checkout(dir);
  const bin = join(dir, "bin");
  const fixture = completedRun(dir);
  mkdirSync(bin);
  // The Job completes during a pause of the client that runs past the polling bound of one
  // second: its sleep between reads, a verdict read that the gcloud snap holds and then fails, or
  // a Job read that took its unfinished answer before the Job completed and returns it after the
  // bound. The read that shows the Job complete comes after the bound.
  writeFileSync(
    join(bin, "sleep"),
    '#!/bin/sh\n[ "$PAUSE_IN" = sleep ] || exit 0\ntouch "$SLEPT"\nexec /bin/sleep 2.1\n',
    { mode: 0o755 }
  );
  writeFileSync(
    join(bin, "kubectl"),
    `#!/bin/bash
case "$*" in
  *--dry-run=server*) printf kueue.x-k8s.io/multikueue;;
  *" delete "*) echo deleted >> "$JOB_EVENTS";;
  *"get jobs -l"*) printf '{"items":[]}';;
  *"get job"*)
    if [ "$PAUSE_IN" = kubectl ] && [ ! -e "$SLEPT" ]; then
      touch "$SLEPT"; /bin/sleep 2.1; printf '{"status":{"startTime":"2026-12-16T00:00:00Z"}}'; exit 0
    fi
    if [ ! -e "$SLEPT" ]; then printf '{"status":{"startTime":"2026-12-16T00:00:00Z"}}'; exit 0; fi
    printf '{"status":{"failed":0,"conditions":[{"type":"Complete","status":"True"}]}}';;
  *) printf job;;
esac
`,
    { mode: 0o755 }
  );
  writeFileSync(
    join(bin, "gcloud"),
    `#!/bin/bash
for arg; do last=$arg; done
if [[ "$last" == gs://* ]]; then exit 0; fi
for arg; do case "$arg" in gs://*) source=$arg; break;; esac; done
case "$source" in */out/builds/*) ;; *) echo 1; exit 0;; esac
if [ "$PAUSE_IN" = gcloud ] && [ ! -e "$SLEPT" ]; then touch "$SLEPT"; /bin/sleep 2.1; echo snap >&2; exit 46; fi
case "$*" in *"objects describe"*) echo 1;; *) cp "$FIXTURE/\${source##*/}" "$last";; esac
`,
    { mode: 0o755 }
  );
  for (const pause of ["sleep", "gcloud", "kubectl"]) {
    const events = join(dir, `${pause}-events`);
    const result = client(
      repo,
      [
        "--ref",
        "HEAD",
        "--step",
        "packages/daemon:./internal/intake:TestExample",
        "--session",
        "abc",
        "--session-title",
        "fixture",
        "--deadline",
        "1",
        "--out",
        join(dir, `${pause}-out`),
      ],
      {
        LEGION_BUILD_JOB_SETTINGS: validSettings(dir),
        LEGION_DAEMON_GO_JOB_WAIT_SLACK: "0",
        FIXTURE: fixture,
        PAUSE_IN: pause,
        SLEPT: join(dir, `${pause}-slept`),
        JOB_EVENTS: events,
        PATH: `${bin}:${process.env.PATH}`,
      }
    );
    const stdout = result.stdout.toString();
    expect({
      pause,
      exit: result.exitCode,
      job: existsSync(events) ? readFileSync(events, "utf8").trim() : "kept",
      lines: stdout.split("\n").filter((line) => /^(RESULT|VERDICT)/.test(line)),
      stderr: result.stderr
        .toString()
        .split("\n")
        .filter((line) => /verdict|Job/.test(line)),
    }).toEqual({
      pause,
      exit: 0,
      job: "kept",
      lines: ["RESULT TestExample pass packages=./internal/intake", "VERDICT pass"],
      stderr: [],
    });
  }
});

// On a loaded host the gcloud snap fails before gcloud runs; kubectl's auth plugin runs it too.
const snapFailure =
  'internal error, please report: running "google-cloud-cli.gcloud" failed: transient scope not created in 10s';

test("a short gcloud or kubectl failure after the Job finished keeps its verdict and its Job", () => {
  const dir = scratch();
  const repo = checkout(dir);
  const bin = join(dir, "bin");
  const fixture = completedRun(dir);
  mkdirSync(bin);
  writeFileSync(join(bin, "sleep"), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
  // The Job's second read, after the downloads, fails once.
  writeFileSync(
    join(bin, "kubectl"),
    `#!/bin/bash
case "$*" in
  *--dry-run=server*) printf kueue.x-k8s.io/multikueue;;
  *" delete "*) echo deleted >> "$JOB_EVENTS";;
  *"get jobs -l"*) printf '{"items":[]}';;
  *"get job"*)
    n=$(( $(cat "$COUNTS/get-job" 2>/dev/null || echo 0) + 1 )); echo "$n" > "$COUNTS/get-job"
    if [ "$n" = 2 ]; then echo '${snapFailure}' >&2; exit 1; fi
    printf '{"status":{"failed":0,"conditions":[{"type":"Complete","status":"True"}]}}';;
  *) printf job;;
esac
`,
    { mode: 0o755 }
  );
  // Each read of the run's output fails once, and the verdict's first VERDICT_FAILS reads fail;
  // the inputs and the write-back of run.json succeed.
  writeFileSync(
    join(bin, "gcloud"),
    `#!/bin/bash
for arg; do last=$arg; done
if [[ "$last" == gs://* ]]; then exit 0; fi
for arg; do case "$arg" in gs://*) source=$arg; break;; esac; done
case "$source" in */out/builds/*) ;; *) echo 1; exit 0;; esac
name=\${source##*/}
key=$name
case "$*" in *"objects describe"*) key=describe-$name;; esac
n=$(( $(cat "$COUNTS/$key" 2>/dev/null || echo 0) + 1 )); echo "$n" > "$COUNTS/$key"
limit=1
if [ "$key" = verdict.tsv ]; then limit=$VERDICT_FAILS; fi
if [ "$n" -le "$limit" ]; then echo '${snapFailure}' >&2; exit 46; fi
case "$key" in describe-*) echo 1;; *) cp "$FIXTURE/$name" "$last";; esac
`,
    { mode: 0o755 }
  );
  const settings = validSettings(dir);
  // The Job reads as complete at once, so the verdict's copy in that pass is the one that counts;
  // it fails VERDICT_FAILS times and is made again each time, in silence, as polls are.
  for (const verdictFails of ["2", "1"]) {
    const out = join(dir, `out-${verdictFails}`);
    const counts = join(dir, `counts-${verdictFails}`);
    const events = join(dir, `events-${verdictFails}`);
    mkdirSync(counts);
    const result = client(
      repo,
      [
        "--ref",
        "HEAD",
        "--step",
        "packages/daemon:./internal/intake:TestExample",
        "--session",
        "abc",
        "--session-title",
        "fixture",
        "--out",
        out,
      ],
      {
        LEGION_BUILD_JOB_SETTINGS: settings,
        FIXTURE: fixture,
        COUNTS: counts,
        JOB_EVENTS: events,
        VERDICT_FAILS: verdictFails,
        PATH: `${bin}:${process.env.PATH}`,
      }
    );
    const stdout = result.stdout.toString();
    const stderr = result.stderr.toString();
    expect({
      verdictFails,
      exit: result.exitCode,
      job: existsSync(events) ? readFileSync(events, "utf8").trim() : "kept",
      lines: [...stdout.split("\n"), ...stderr.split("\n")].filter((line) =>
        /^(RESULT|VERDICT|Job failed pods|Job ended|daemon-go-job: )/.test(line)
      ),
    }).toEqual({
      verdictFails,
      exit: 0,
      job: "kept",
      // One retry each for run.json, the two step logs, the archive's size and copy and the
      // Job's read; the verdict's retries are silent.
      lines: [
        "Job failed pods: 0",
        "RESULT TestExample pass packages=./internal/intake",
        "VERDICT pass",
        ...Array(6).fill(expect.stringContaining("daemon-go-job: try 1 of 5 failed")),
      ],
    });
    expect(stderr).toContain(snapFailure);
    expect(JSON.parse(readFileSync(join(out, "run.json"), "utf8")).job_failed_pods).toBe(0);
    expect(readFileSync(join(out, "step-1.log"), "utf8")).toBe("completed\n");
    expect(readFileSync(join(out, "artifacts/evidence.txt"), "utf8")).toBe("step evidence\n");
  }
});

// snapd's three errors for a scope it could not set up, each printed before gcloud runs
// (canonical/snapd sandbox/cgroup/tracking.go).
const snapdFailures = [
  snapFailure,
  'internal error, please report: running "google-cloud-cli.gcloud" failed: transient scope could not be started, job /org/freedesktop/systemd1/job/4242 finished with result failed',
  'internal error, please report: running "google-cloud-cli.gcloud" failed: cannot create transient scope: DBus error "org.freedesktop.DBus.Error.NoReply"',
];

// Stand-ins for every gcloud and kubectl call of the client. Each call is named by a key, counted
// in $CALLS, and the calls of $FAIL_KEY numbered $FAIL_FROM to $FAIL_FROM + $FAIL_COUNT - 1 fail
// with $FAIL_TEXT. $SCENARIO picks the run: pass (the Job completes with a passing verdict); failed
// (the Job fails); noverdict (the Job completes and its verdict is missing); cancel (the Job is
// still running when the wait ends); interim-failure and interim-success (as cancel, with the Job
// marked FailureTarget or SuccessCriteriaMet when cleanup reads it); lostcreate (the create makes
// the Job and prints no name while the Job runs); lostanswer (the create makes the Job and its
// answer is lost); foreign (as lostanswer, with an older Job of another run that the list also
// returns); several (as lostanswer, with two Jobs of this run made); unreached (the create never
// reaches the server); late (the create's Job lands only after the client's first list).
function retryRig(dir: string) {
  const repo = checkout(dir);
  const bin = join(dir, "bin");
  mkdirSync(bin);
  const fixture = join(dir, "remote");
  mkdirSync(join(fixture, "artifacts"), { recursive: true });
  writeFileSync(join(fixture, "artifacts/evidence.txt"), "evidence\n");
  // An unpushed commit and a patch, so the client uploads its bundle, its patch and its tools.
  const ahead = Bun.spawnSync(
    [
      "git",
      "-c",
      "user.name=F",
      "-c",
      "user.email=f@example.com",
      "commit",
      "-q",
      "--allow-empty",
      "-m",
      "ahead",
    ],
    {
      cwd: repo,
      env: { PATH: process.env.PATH ?? "", ...versionControlEnvironment(join(dir, "home")) },
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  expect(ahead.exitCode).toBe(0);
  const patch = join(dir, "change.patch");
  writeFileSync(
    patch,
    "diff --git a/added b/added\nnew file mode 100644\n--- /dev/null\n+++ b/added\n@@ -0,0 +1 @@\n+added\n"
  );
  writeFileSync(join(bin, "sleep"), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
  const fail = `echo "$key" >> "$CALLS"
n=$(grep -cxF -- "$key" "$CALLS")
if [ "$key" = "$FAIL_KEY" ] && [ "$n" -ge "$FAIL_FROM" ] && [ "$n" -lt $((FAIL_FROM + FAIL_COUNT)) ]; then
  echo "$FAIL_TEXT" >&2
  exit 46
fi`;
  writeFileSync(
    join(bin, "kubectl"),
    `#!/bin/bash
case "$*" in
  *--dry-run=server*) key=dry-run;;
  *" create "*) key=create;;
  *"get jobs -l"*) key=label-lookup;;
  *"get job"*--ignore-not-found*) key=cleanup-read;;
  *"get job"*) key=job-read;;
  *" delete "*) key=delete;;
  *) key=other;;
esac
${fail}
# The Jobs the server holds, one line each: name, run label, creation time. foreign: another run's
# Job, older than any of this run's, is there from the start.
jobs="$EVENTS.jobs"
if [ "$SCENARIO" = foreign ] && [ ! -e "$jobs" ]; then echo 'job-foreign daemon-go-another-run 2026-12-16T00:00:00Z' > "$jobs"; fi
meta='"metadata":{"name":"job","uid":"u","resourceVersion":"1"}'
timeout='Unable to connect to the server: net/http: request canceled (Client.Timeout exceeded while awaiting headers)'
case "$key" in
  dry-run) printf kueue.x-k8s.io/multikueue;;
  create)
    prev=''; for a; do [ "$prev" = -f ] && file=$a; prev=$a; done
    run=$(sed -n 's/^ *example\\.org\\/run: "\\(.*\\)"$/\\1/p' "$file" | head -n 1)
    case "$SCENARIO" in
      lostanswer | foreign | several)
        # The server makes the Job, and its answer is lost on the way back.
        echo "job $run 2026-12-16T00:00:02Z" >> "$jobs"; echo created >> "$EVENTS"
        if [ "$SCENARIO" = several ]; then echo "job-twin $run 2026-12-16T00:00:03Z" >> "$jobs"; echo created >> "$EVENTS"; fi
        echo "$timeout" >&2; exit 1;;
      unreached)
        # The create never reaches the server.
        echo "$timeout" >&2; exit 1;;
      late)
        # The create's answer is lost before the server makes its Job, which lands after the
        # client's first list of this run's Jobs.
        echo "job-late $run 2026-12-16T00:00:02Z" > "$EVENTS.landing"
        echo "$timeout" >&2; exit 1;;
    esac
    echo "job $run 2026-12-16T00:00:02Z" >> "$jobs"; echo created >> "$EVENTS"
    [ "$SCENARIO" = lostcreate ] || printf job;;
  label-lookup)
    # Every Job, whatever its label: the client must pick this run's by the label itself.
    printf '{"items":['; sep=''
    while read -r name run created; do
      printf '%s{"metadata":{"name":"%s","uid":"uid-%s","creationTimestamp":"%s","labels":{"example.org/run":"%s"}}}' "$sep" "$name" "$name" "$created" "$run"; sep=,
    done < <(cat "$jobs" 2>/dev/null)
    printf ']}'
    if [ -e "$EVENTS.landing" ]; then cat "$EVENTS.landing" >> "$jobs"; rm "$EVENTS.landing"; echo created >> "$EVENTS"; fi;;
  job-read|cleanup-read) case "$SCENARIO:$key" in
    failed:*) printf '{%s,"status":{"conditions":[{"type":"Failed","status":"True"}]}}' "$meta";;
    interim-failure:cleanup-read) printf '{%s,"status":{"conditions":[{"type":"FailureTarget","status":"True"}]}}' "$meta";;
    interim-success:cleanup-read) printf '{%s,"status":{"conditions":[{"type":"SuccessCriteriaMet","status":"True"}]}}' "$meta";;
    cancel:* | interim-*:* | lostcreate:* | late:*) printf '{%s,"status":{"startTime":"2026-12-16T00:00:00Z"}}' "$meta";;
    *) printf '{%s,"status":{"failed":0,"conditions":[{"type":"Complete","status":"True"}]}}' "$meta";;
  esac;;
  delete)
    prev=''; for a; do [ "$prev" = --raw ] && path=$a; prev=$a; done
    echo "deleted \${path##*/}" >> "$EVENTS";;
esac
`,
    { mode: 0o755 }
  );
  writeFileSync(
    join(bin, "gcloud"),
    `#!/bin/bash
for arg; do last=$arg; done
src=''; for arg; do case "$arg" in gs://*) src=$arg; break;; esac; done
case "$*" in
  *"objects describe"*) key=describe:\${src##*/};;
  *) if [[ "$last" == gs://* ]]; then key=upload:\${last##*/}; else key=download:\${src##*/}; fi;;
esac
${fail}
case "$key" in
  upload:*) ;;
  describe:*) echo 1;;
  download:verdict.tsv)
    case "$SCENARIO" in pass | lostanswer | foreign) ;; *) echo 'ERROR: (gcloud.storage.cp) URL matched no objects' >&2; exit 1;; esac
    printf '1\\tTestExample\\tPASS\\t./internal/intake\\n' > "$last";;
  download:bootstrap.log) echo 'BOOTSTRAP LOG' > "$last";;
  download:artifacts.tar) tar -C "$FIXTURE" -cf "$last" artifacts;;
  download:run.json) echo '{"step_exit_codes":[0]}' > "$last";;
  download:*) echo "\${src##*/}" > "$last";;
esac
`,
    { mode: 0o755 }
  );
  let runs = 0;
  return async (scenario: string, key: string, from: number, count: number, text = snapFailure) => {
    runs += 1;
    const run = join(dir, `run-${runs}`);
    mkdirSync(run);
    const out = join(run, "out");
    const proc = Bun.spawn(
      clientArgs(repo, [
        "--ref",
        "HEAD",
        "--patch",
        patch,
        "--step",
        "packages/daemon:./internal/intake:TestExample",
        "--session",
        "abc",
        "--session-title",
        "fixture",
        "--deadline",
        scenario === "cancel" || scenario.startsWith("interim-") ? "1" : "30",
        "--out",
        out,
      ]),
      {
        cwd: repo,
        env: {
          ...process.env,
          LEGION_BUILD_JOB_SETTINGS: validSettings(run),
          LEGION_DAEMON_GO_JOB_WAIT_SLACK: "0",
          FIXTURE: fixture,
          SCENARIO: scenario,
          FAIL_KEY: key,
          FAIL_FROM: String(from),
          FAIL_COUNT: String(count),
          FAIL_TEXT: text,
          CALLS: join(run, "calls"),
          EVENTS: join(run, "events"),
          PATH: `${bin}:${process.env.PATH}`,
        },
        stdout: "pipe",
        stderr: "pipe",
      }
    );
    const [stdout, stderr, exit] = await Promise.all([
      new Response(proc.stdout).text(),
      new Response(proc.stderr).text(),
      proc.exited,
    ]);
    const eventsFile = join(run, "events");
    const events = existsSync(eventsFile) ? readFileSync(eventsFile, "utf8").split("\n") : [];
    return {
      exit,
      verdict: /^VERDICT (\w+)$/m.exec(stdout)?.[1] ?? "none",
      creates: events.filter((event) => event === "created").length,
      deleted: events.some((event) => event.startsWith("deleted ")),
      deletions: events
        .filter((event) => event.startsWith("deleted "))
        .map((event) => event.slice(8)),
      used: /^Job (\S+): /m.exec(stdout)?.[1] ?? "none",
      bootstrap: stderr.includes("BOOTSTRAP LOG"),
      steplog: existsSync(join(out, "step-1.log")),
      gaveUp: stderr.split("\n").filter((line) => line.includes("giving up after 5 tries:")),
      tries: readFileSync(join(run, "calls"), "utf8")
        .split("\n")
        .filter((call) => call === key).length,
      createCalls: readFileSync(join(run, "calls"), "utf8")
        .split("\n")
        .filter((call) => call === "create").length,
      cleanupReads: readFileSync(join(run, "calls"), "utf8")
        .split("\n")
        .filter((call) => call === "cleanup-read").length,
      stderr,
    };
  };
}

// Each gcloud and kubectl call of a run, by the key the stand-ins give it, the scenario that makes
// it, which of its calls fails, how many calls of that key a run makes without a failure, what of
// the run shows the call's outcome, the text that names the call when the client gives up, and
// whether the client discards the call's output, as it does for the step logs copied at exit.
const retryCalls: {
  key: string;
  scenario: string;
  from?: number;
  calls?: number;
  shows: "verdict" | "bootstrap" | "steplog" | "deleted";
  names: string;
  quiet?: true;
}[] = [
  { key: "upload:legion.bundle", scenario: "pass", shows: "verdict", names: "/legion.bundle" },
  { key: "describe:legion.bundle", scenario: "pass", shows: "verdict", names: "describe gs://" },
  { key: "upload:change.patch", scenario: "pass", shows: "verdict", names: "/change.patch" },
  { key: "describe:change.patch", scenario: "pass", shows: "verdict", names: "describe gs://" },
  { key: "upload:tools.tar", scenario: "pass", shows: "verdict", names: "/tools.tar" },
  { key: "describe:tools.tar", scenario: "pass", shows: "verdict", names: "describe gs://" },
  { key: "dry-run", scenario: "pass", shows: "verdict", names: "--dry-run=server" },
  { key: "job-read", scenario: "pass", calls: 2, shows: "verdict", names: "get job job -o json" },
  { key: "download:verdict.tsv", scenario: "pass", shows: "verdict", names: "/verdict.tsv" },
  { key: "download:run.json", scenario: "pass", shows: "verdict", names: "/run.json" },
  { key: "download:step-1.log", scenario: "pass", shows: "verdict", names: "/step-1.log" },
  { key: "download:step-1.stderr.log", scenario: "pass", shows: "verdict", names: "stderr.log" },
  { key: "describe:artifacts.tar", scenario: "pass", shows: "verdict", names: "artifacts.tar" },
  { key: "download:artifacts.tar", scenario: "pass", shows: "verdict", names: "artifacts.tar" },
  {
    key: "job-read",
    scenario: "pass",
    from: 2,
    calls: 2,
    shows: "verdict",
    names: "get job job -o json",
  },
  { key: "upload:run.json", scenario: "pass", shows: "verdict", names: "/run.json" },
  { key: "download:bootstrap.log", scenario: "failed", shows: "bootstrap", names: "bootstrap.log" },
  {
    key: "download:bootstrap.log",
    scenario: "noverdict",
    shows: "bootstrap",
    names: "bootstrap.log",
  },
  {
    key: "download:step-1.log",
    scenario: "noverdict",
    shows: "steplog",
    names: "/step-1.log",
    quiet: true,
  },
  { key: "label-lookup", scenario: "lostcreate", shows: "deleted", names: "get jobs -l" },
  { key: "cleanup-read", scenario: "cancel", shows: "deleted", names: "--ignore-not-found" },
  { key: "delete", scenario: "cancel", shows: "deleted", names: "delete --raw" },
];

function retryLabel(call: (typeof retryCalls)[number]): string {
  return `${call.key}${call.from ? `#${call.from}` : ""} (${call.scenario})`;
}

test("every gcloud and kubectl call that fails once with snapd's error is made again", async () => {
  const rig = retryRig(scratch());
  const runs = await Promise.all(
    retryCalls.map((call) => rig(call.scenario, call.key, call.from ?? 1, 1))
  );
  const outcome: Record<string, string> = {};
  const expected: Record<string, string> = {};
  retryCalls.forEach((call, index) => {
    const run = runs[index];
    if (!run) throw new Error(`no run for ${retryLabel(call)}`);
    const shown = {
      verdict: `exit=${run.exit} verdict=${run.verdict} creates=${run.creates}`,
      bootstrap: `exit=${run.exit} bootstrap=${run.bootstrap}`,
      steplog: `exit=${run.exit} steplog=${run.steplog}`,
      deleted: `exit=${run.exit} deleted=${run.deleted}`,
    }[call.shows];
    const named = run.gaveUp.some((line) => line.includes(call.names));
    outcome[retryLabel(call)] = `${shown} tries=${run.tries} gaveUp=${named}`;
    expected[retryLabel(call)] = `${
      {
        verdict: "exit=0 verdict=pass creates=1",
        bootstrap: "exit=3 bootstrap=true",
        steplog: "exit=3 steplog=true",
        deleted: "exit=3 deleted=true",
      }[call.shows]
    } tries=${(call.calls ?? 1) + 1} gaveUp=false`;
  });
  expect(outcome).toEqual(expected);
});

test("every gcloud and kubectl call that keeps failing gives up after 5 tries, naming the call", async () => {
  const rig = retryRig(scratch());
  const [lost, ...runs] = await Promise.all([
    rig("lostcreate", "label-lookup", 1, 99),
    ...retryCalls.map((call) => rig(call.scenario, call.key, call.from ?? 1, 99)),
  ]);
  const outcome: Record<string, string> = {};
  const expected: Record<string, string> = {};
  retryCalls.forEach((call, index) => {
    const run = runs[index];
    if (!run) throw new Error(`no run for ${retryLabel(call)}`);
    const shown = {
      verdict: `exit=${run.exit} verdict=${run.verdict}`,
      bootstrap: `exit=${run.exit} bootstrap=${run.bootstrap}`,
      steplog: `exit=${run.exit} steplog=${run.steplog}`,
      deleted: `exit=${run.exit} deleted=${run.deleted}`,
    }[call.shows];
    const named = run.gaveUp.some((line) => line.includes(call.names));
    outcome[retryLabel(call)] = `${shown} named=${named}`;
    expected[retryLabel(call)] = `${
      {
        verdict: "exit=3 verdict=none",
        bootstrap: "exit=3 bootstrap=false",
        steplog: "exit=3 steplog=false",
        // Without a read, the wait's last read stands in for one conditional delete; a delete that
        // keeps failing leaves the Job.
        deleted: `exit=3 deleted=${call.key === "cleanup-read"}`,
      }[call.shows]
    } named=${!call.quiet}`;
  });
  expect(outcome).toEqual(expected);
  // A lookup that keeps failing prints the command that deletes the Job by its run label.
  expect(lost?.stderr).toMatch(/delete job -l example\.org\/run=daemon-go-/);
});

test("each of snapd's three scope errors makes a call again, and another error does not", async () => {
  const rig = retryRig(scratch());
  const cases = snapdFailures.flatMap((text) => [
    { key: "upload:tools.tar", scenario: "pass", text },
    { key: "delete", scenario: "cancel", text },
  ]);
  const [plain, ...runs] = await Promise.all([
    rig("pass", "upload:tools.tar", 1, 1, "ERROR: 503 Service Unavailable"),
    ...cases.map(({ key, scenario, text }) => rig(scenario, key, 1, 1, text)),
  ]);
  expect(
    runs.map((run) => ({
      exit: run.exit,
      tries: run.tries,
      cleanupReads: run.cleanupReads,
      verdict: run.verdict,
      deleted: run.deleted,
    }))
  ).toEqual(
    // A delete that retry makes again follows one cleanup read; a delete that retry gave up on would
    // be made again only after cancel_job's second read.
    snapdFailures.flatMap(() => [
      { exit: 0, tries: 2, cleanupReads: 0, verdict: "pass", deleted: false },
      { exit: 3, tries: 2, cleanupReads: 1, verdict: "none", deleted: true },
    ])
  );
  // An upload that fails another way is made once: its repeat after a success would fail.
  expect({ exit: plain?.exit, tries: plain?.tries, creates: plain?.creates }).toEqual({
    exit: 3,
    tries: 1,
    creates: 0,
  });
});

test("the client makes the create once, uses the Job of a lost answer, and never makes a second Job", async () => {
  const rig = retryRig(scratch());
  // The scenarios are the rig's. The create also fails once with snapd's error in a run that would
  // pass, and the run-label list fails every time in a lostanswer run.
  const scenarios: [string, string, number][] = [
    ["lostanswer", "none", 0],
    ["foreign", "none", 0],
    ["unreached", "none", 0],
    ["late", "none", 0],
    ["lostanswer", "label-lookup", 99],
    ["pass", "create", 1],
    ["several", "none", 0],
  ];
  const runs = await Promise.all(
    scenarios.map(([scenario, key, count]) => rig(scenario, key, 1, count))
  );
  expect(
    runs.map((run) => ({
      exit: run.exit,
      verdict: run.verdict,
      used: run.used,
      createCalls: run.createCalls,
      jobs: run.creates,
      deletions: run.deletions,
    }))
  ).toEqual([
    { exit: 0, verdict: "pass", used: "job", createCalls: 1, jobs: 1, deletions: [] },
    { exit: 0, verdict: "pass", used: "job", createCalls: 1, jobs: 1, deletions: [] },
    { exit: 3, verdict: "none", used: "none", createCalls: 1, jobs: 0, deletions: [] },
    { exit: 3, verdict: "none", used: "none", createCalls: 1, jobs: 1, deletions: ["job-late"] },
    { exit: 3, verdict: "none", used: "none", createCalls: 1, jobs: 1, deletions: [] },
    { exit: 3, verdict: "none", used: "none", createCalls: 1, jobs: 0, deletions: [] },
    { exit: 3, verdict: "none", used: "none", createCalls: 1, jobs: 2, deletions: [] },
  ]);
  const byLabel = /delete job -l example\.org\/run=daemon-go-/;
  expect(runs[0]?.stderr).toContain("the answer of the create was lost; the create made Job job");
  for (const run of [runs[2], runs[5]]) {
    expect(run?.stderr).toContain("the create failed, and no Job of run daemon-go-");
    expect(run?.stderr).toContain("job.yaml stays, so a new run needs a new --out");
    expect(run?.stderr).toMatch(byLabel);
  }
  expect(runs[3]?.stderr).toContain("deleted unfinished Job job-late");
  expect(runs[4]?.stderr).toContain("cannot be listed");
  expect(runs[4]?.stderr).toMatch(byLabel);
  expect(runs[6]?.stderr).toContain("has more than one Job: job job-twin");
  // A delete by label would take a finished Job too, so with several Jobs cleanup names each delete.
  expect(runs[6]?.stderr).toContain(
    "(job job-twin), so cleanup touched none; delete each that still runs: kubectl"
  );
  expect(runs[6]?.stderr).not.toMatch(byLabel);
});

test("cleanup keeps a Job marked FailureTarget or SuccessCriteriaMet and deletes a running one", async () => {
  const rig = retryRig(scratch());
  const runs = await Promise.all(
    ["cancel", "interim-failure", "interim-success"].map((scenario) => rig(scenario, "none", 1, 0))
  );
  expect(
    runs.map((run) => ({
      exit: run.exit,
      deleted: run.deleted,
      kept: run.stderr.includes("kept finished Job job"),
    }))
  ).toEqual([
    { exit: 3, deleted: true, kept: false },
    { exit: 3, deleted: false, kept: true },
    { exit: 3, deleted: false, kept: true },
  ]);
});

test("the client refuses noncanonical wait slack before creating a Job", () => {
  const dir = scratch();
  const repo = checkout(dir);
  const bin = join(dir, "bin");
  const marker = join(dir, "kubectl-called");
  mkdirSync(bin);
  writeFileSync(join(bin, "kubectl"), '#!/bin/sh\ntouch "$KUBECTL_MARKER"\nexit 1\n', {
    mode: 0o755,
  });
  for (const slack of ["08", "010"]) {
    const result = client(
      repo,
      [
        "--ref",
        "HEAD",
        "--step",
        "packages/daemon:./internal/intake:TestExample",
        "--session",
        "abc",
        "--dry-run",
        "--out",
        join(dir, slack),
      ],
      {
        LEGION_BUILD_JOB_SETTINGS: validSettings(dir),
        LEGION_DAEMON_GO_JOB_WAIT_SLACK: slack,
        KUBECTL_MARKER: marker,
        PATH: `${bin}:${process.env.PATH}`,
      }
    );
    expect(result.exitCode).toBe(2);
    expect(result.stderr.toString()).toContain("LEGION_DAEMON_GO_JOB_WAIT_SLACK");
    expect(existsSync(marker)).toBe(false);
  }
});

test("bounds the wait, and deletes a Job only while a read shows it unfinished", () => {
  const dir = scratch();
  const repo = checkout(dir);
  const bin = join(dir, "bin");
  mkdirSync(bin);
  writeFileSync(join(bin, "sleep"), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
  // unreadable-later: only the wait's first read succeeds. completed-unseen: the Job completes
  // after the wait's last read. finishes-at-delete: the Job completes before the delete arrives,
  // so the API server refuses the delete's precondition.
  writeFileSync(
    join(bin, "kubectl"),
    `#!/bin/bash
running='{"metadata":{"uid":"u","resourceVersion":"1"},"spec":{"suspend":true},"status":{}}'
complete='{"metadata":{"uid":"u","resourceVersion":"2"},"status":{"conditions":[{"type":"Complete","status":"True"}]}}'
case "$*" in
  *--dry-run=server*) printf kueue.x-k8s.io/multikueue;;
  *"get jobs -l"*) printf '{"items":[]}';;
  *"get job"*)
    n=$(( $(cat "$JOB_EVENTS.reads" 2>/dev/null || echo 0) + 1 )); echo "$n" > "$JOB_EVENTS.reads"
    case "$JOB_MODE" in
      unreadable) exit 1;;
      unreadable-later) [ "$n" = 1 ] || exit 1; printf '%s' "$running";;
      completed-unseen) case "$*" in *--ignore-not-found*) printf '%s' "$complete";; *) printf '%s' "$running";; esac;;
      finishes-at-delete) if [ -e "$JOB_EVENTS.finished" ]; then printf '%s' "$complete"; else printf '%s' "$running"; fi;;
      *) printf '%s' "$running";;
    esac;;
  *" delete "*)
    cp "\${@: -1}" "$JOB_EVENTS.body"
    if [ "$JOB_MODE" = finishes-at-delete ]; then
      touch "$JOB_EVENTS.finished"; echo refused >> "$JOB_EVENTS"
      echo 'Error from server (Conflict): the object has been modified' >&2; exit 1
    fi
    echo deleted >> "$JOB_EVENTS";;
  *) printf job;;
esac
`,
    { mode: 0o755 }
  );
  writeFileSync(
    join(bin, "gcloud"),
    '#!/bin/bash\ncase "$*" in *"objects describe"*) echo 1;; *verdict.tsv*) exit 1;; esac\n',
    { mode: 0o755 }
  );
  const settings = validSettings(dir);
  for (const [mode, message, job, said] of [
    ["suspended", "no completed verdict", "deleted", "Job admission"],
    ["unreadable", "cannot read Job state", "kept", "Job job stays: no read of it succeeded"],
    ["unreadable-later", "cannot read Job state", "deleted", "Job admission"],
    ["completed-unseen", "no completed verdict", "kept", "kept finished Job job"],
    ["finishes-at-delete", "no completed verdict", "refused", "kept finished Job job"],
  ]) {
    const events = join(dir, `${mode}-events`);
    const result = client(
      repo,
      [
        "--ref",
        "HEAD",
        "--step",
        "packages/daemon:./internal/intake:TestExample",
        "--session",
        "abc",
        "--session-title",
        "fixture",
        "--deadline",
        mode.startsWith("unreadable") ? "30" : "1",
        "--out",
        join(dir, mode),
      ],
      {
        LEGION_BUILD_JOB_SETTINGS: settings,
        LEGION_DAEMON_GO_JOB_WAIT_SLACK: "0",
        JOB_MODE: mode,
        JOB_EVENTS: events,
        PATH: `${bin}:${process.env.PATH}`,
      }
    );
    expect(result.exitCode).toBe(3);
    expect(result.stderr.toString()).toContain(message);
    expect(result.stdout.toString()).not.toContain("VERDICT");
    expect(existsSync(events) ? readFileSync(events, "utf8").trim() : "kept").toBe(job);
    expect(`${result.stdout.toString()}${result.stderr.toString()}`).toContain(said);
    if (job !== "kept") {
      // The delete is conditional on the uid and version of the read that showed it unfinished.
      expect(JSON.parse(readFileSync(`${events}.body`, "utf8"))).toEqual({
        apiVersion: "v1",
        kind: "DeleteOptions",
        propagationPolicy: "Background",
        preconditions: { uid: "u", resourceVersion: "1" },
      });
    }
  }
});

test("interrupting a create deletes the Job after its name arrives", async () => {
  // This create stand-in, a bash script, keeps the ignore of TERM that it inherits, so the create
  // finishes and names its Job. Real kubectl does not keep it; the next test covers that create.
  const dir = scratch();
  const repo = checkout(dir);
  const bin = join(dir, "bin");
  mkdirSync(bin);
  const release = join(dir, "release");
  const deleted = join(dir, "deleted");
  expect(Bun.spawnSync(["mkfifo", release]).exitCode).toBe(0);
  writeFileSync(
    join(bin, "kubectl"),
    `#!/bin/bash
case "$*" in
  *--dry-run=server*) printf kueue.x-k8s.io/multikueue;;
  *" delete "*) echo deleted > "$DELETED";;
  *"get job"*) printf '{"metadata":{"uid":"u","resourceVersion":"1"},"status":{}}';;
  *create*) echo "CREATE_STARTED $$" >&2; read -r _ < "$RELEASE"; printf job;;
esac
`,
    { mode: 0o755 }
  );
  writeFileSync(
    join(bin, "gcloud"),
    '#!/bin/bash\ncase "$*" in *"objects describe"*) echo 1;; esac\n',
    { mode: 0o755 }
  );
  const settings = validSettings(dir);
  const proc = Bun.spawn(
    clientArgs(repo, [
      "--ref",
      "HEAD",
      "--step",
      "packages/daemon:./internal/intake:TestExample",
      "--session",
      "abc",
      "--session-title",
      "fixture",
      "--out",
      join(dir, "out"),
    ]),
    {
      cwd: repo,
      env: {
        ...process.env,
        LEGION_BUILD_JOB_SETTINGS: settings,
        RELEASE: release,
        DELETED: deleted,
        PATH: `${bin}:${process.env.PATH}`,
      },
      stdout: "ignore",
      stderr: "pipe",
    }
  );
  const reader = proc.stderr.getReader();
  let observed = "";
  while (!/CREATE_STARTED \d+/.test(observed)) {
    const chunk = await reader.read();
    if (chunk.done) throw new Error(`client exited before create: ${observed}`);
    observed += new TextDecoder().decode(chunk.value);
  }
  const child = Number(observed.match(/CREATE_STARTED (\d+)/)?.[1]);
  proc.kill("SIGTERM");
  process.kill(child, "SIGTERM");
  const unblock = Bun.spawn(["bash", "-c", 'printf "go\\n" > "$1"', "_", release], {
    stdout: "ignore",
    stderr: "pipe",
  });
  const code = await proc.exited;
  unblock.kill("SIGTERM");
  await unblock.exited;
  expect(code).toBe(143);
  expect(readFileSync(deleted, "utf8")).toBe("deleted\n");
});

test("a signal that ends the create after the server made the Job leaves no Job running", async () => {
  const dir = scratch();
  const repo = checkout(dir);
  const bin = join(dir, "bin");
  mkdirSync(bin);
  const made = join(dir, "made");
  const deleted = join(dir, "deleted");
  // As kubectl does, the create resets the inherited ignore of TERM, so the signal ends it after the
  // server made the Job and before its name reaches the client. It announces itself only after the
  // reset, and otherwise sleeps past the row's guard, so a TERM that did not end it fails the row.
  writeFileSync(
    join(bin, "kubectl"),
    `#!/bin/bash
case "$*" in
  *--dry-run=server*) printf kueue.x-k8s.io/multikueue;;
  *" delete "*) echo deleted > "$DELETED";;
  *"get jobs -l"*)
    if [ -s "$MADE" ]; then printf '{"items":[{"metadata":{"name":"job","labels":{"example.org/run":"%s"}}}]}' "$(cat "$MADE")"; else printf '{"items":[]}'; fi;;
  *"get job"*) printf '{"metadata":{"uid":"u","resourceVersion":"1"},"status":{}}';;
  *create*)
    prev=''; for a; do [ "$prev" = -f ] && file=$a; prev=$a; done
    sed -n 's/^ *example\\.org\\/run: "\\(.*\\)"$/\\1/p' "$file" | head -n 1 > "$MADE"
    exec python3 -c 'import os, signal, sys, time; signal.signal(signal.SIGTERM, signal.SIG_DFL); print("CREATE_STARTED", os.getpid(), file=sys.stderr, flush=True); time.sleep(600)';;
esac
`,
    { mode: 0o755 }
  );
  writeFileSync(
    join(bin, "gcloud"),
    '#!/bin/bash\ncase "$*" in *"objects describe"*) echo 1;; esac\n',
    { mode: 0o755 }
  );
  const proc = Bun.spawn(
    clientArgs(repo, [
      "--ref",
      "HEAD",
      "--step",
      "packages/daemon:./internal/intake:TestExample",
      "--session",
      "abc",
      "--session-title",
      "fixture",
      "--out",
      join(dir, "out"),
    ]),
    {
      cwd: repo,
      env: {
        ...process.env,
        LEGION_BUILD_JOB_SETTINGS: validSettings(dir),
        MADE: made,
        DELETED: deleted,
        PATH: `${bin}:${process.env.PATH}`,
      },
      stdout: "ignore",
      stderr: "pipe",
    }
  );
  const reader = proc.stderr.getReader();
  let observed = "";
  while (!/CREATE_STARTED \d+/.test(observed)) {
    const chunk = await reader.read();
    if (chunk.done) throw new Error(`client exited before create: ${observed}`);
    observed += new TextDecoder().decode(chunk.value);
  }
  const child = Number(observed.match(/CREATE_STARTED (\d+)/)?.[1]);
  proc.kill("SIGTERM");
  process.kill(child, "SIGTERM");
  for (let chunk = await reader.read(); !chunk.done; chunk = await reader.read()) {
    observed += new TextDecoder().decode(chunk.value);
  }
  expect(await proc.exited).toBe(143);
  expect(existsSync(deleted) ? readFileSync(deleted, "utf8") : "kept").toBe("deleted\n");
  expect(observed).toContain("daemon-go-job: deleted unfinished Job job");
});

test("interrupting after the verdict keeps the completed Job", async () => {
  const dir = scratch();
  const repo = checkout(dir);
  const bin = join(dir, "bin");
  mkdirSync(bin);
  const release = join(dir, "release");
  const deleted = join(dir, "deleted");
  expect(Bun.spawnSync(["mkfifo", release]).exitCode).toBe(0);
  writeFileSync(
    join(bin, "kubectl"),
    `#!/bin/bash
case "$*" in
  *--dry-run=server*) printf kueue.x-k8s.io/multikueue;;
  *" delete "*) echo deleted > "$DELETED";;
  *"get job"*) printf '{"status":{"conditions":[{"type":"Complete","status":"True"}]}}';;
  *create*) printf job;;
esac
`,
    { mode: 0o755 }
  );
  writeFileSync(
    join(bin, "gcloud"),
    `#!/bin/bash
for arg; do last=$arg; done
case "$*" in
  *"objects describe"*) echo 1;;
  *verdict.tsv*) printf '1\\tTestExample\\tPASS\\t./internal/intake\\n' > "$last";;
  *run.json*) echo '{"step_exit_codes":[0]}' > "$last";;
  *step-1.log*|*step-1.stderr.log*) : > "$last";;
  *artifacts.tar*) echo ARTIFACT_STARTED >&2; read -r _ < "$RELEASE"; : > "$last";;
esac
`,
    { mode: 0o755 }
  );
  const settings = validSettings(dir);
  const proc = Bun.spawn(
    clientArgs(repo, [
      "--ref",
      "HEAD",
      "--step",
      "packages/daemon:./internal/intake:TestExample",
      "--session",
      "abc",
      "--session-title",
      "fixture",
      "--out",
      join(dir, "out"),
    ]),
    {
      cwd: repo,
      env: {
        ...process.env,
        LEGION_BUILD_JOB_SETTINGS: settings,
        RELEASE: release,
        DELETED: deleted,
        PATH: `${bin}:${process.env.PATH}`,
      },
      stdout: "ignore",
      stderr: "pipe",
    }
  );
  const reader = proc.stderr.getReader();
  let observed = "";
  while (!observed.includes("ARTIFACT_STARTED")) {
    const chunk = await reader.read();
    if (chunk.done) throw new Error(`client exited before artifact download: ${observed}`);
    observed += new TextDecoder().decode(chunk.value);
  }
  proc.kill("SIGTERM");
  const unblock = Bun.spawn(["bash", "-c", 'printf "go\\n" > "$1"', "_", release], {
    stdout: "ignore",
    stderr: "pipe",
  });
  expect(await unblock.exited).toBe(0);
  expect(await proc.exited).toBe(143);
  for (let chunk = await reader.read(); !chunk.done; chunk = await reader.read()) {
    observed += new TextDecoder().decode(chunk.value);
  }
  expect(observed).toContain("daemon-go-job: kept finished Job job");
  expect(existsSync(deleted)).toBe(false);
});

test("the client downloads the step's artifacts to its output directory", () => {
  const dir = scratch();
  const repo = checkout(dir);
  const bin = join(dir, "bin");
  const fixture = join(dir, "remote");
  const out = join(dir, "out");
  mkdirSync(bin);
  mkdirSync(join(fixture, "artifacts"), { recursive: true });
  writeFileSync(join(fixture, "artifacts/evidence.txt"), "step evidence\n");
  writeFileSync(join(fixture, "verdict.tsv"), "1\tTestArtifact\tPASS\t./internal/intake\n");
  writeFileSync(join(fixture, "run.json"), '{"step_exit_codes":[0]}\n');
  writeFileSync(join(fixture, "step-1.log"), "completed\n");
  writeFileSync(join(fixture, "step-1.stderr.log"), "");
  const forged = join(dir, "forged");
  mkdirSync(join(forged, "artifacts"), { recursive: true });
  writeFileSync(join(forged, "artifacts/evidence.txt"), "step evidence\n");
  writeFileSync(join(forged, "run.json"), '{"step_exit_codes":[0],"forged":true}\n');
  const packed = Bun.spawnSync(
    ["tar", "-C", forged, "-cf", join(fixture, "artifacts.tar"), "artifacts", "run.json"],
    { stdout: "pipe", stderr: "pipe" }
  );
  expect(packed.exitCode).toBe(0);
  writeFileSync(
    join(bin, "kubectl"),
    `#!/bin/bash
case "$*" in
  *--dry-run=server*) printf kueue.x-k8s.io/multikueue;;
  *"get job"*) if [ "\${JOB_FAILED:-0}" = 1 ]; then state=Failed; else state=Complete; fi; printf '{"metadata":{"uid":"job-uid"},"spec":{"template":{"metadata":{"annotations":{"kueue.x-k8s.io/workload":"work"}}}},"status":{"failed":2,"conditions":[{"type":"%s","status":"True","reason":"PodFailurePolicy","message":"test process exited 137"}]}}' "$state";;
  *) printf job;;
esac
`,
    { mode: 0o755 }
  );
  writeFileSync(
    join(bin, "gcloud"),
    `#!/bin/bash
for arg; do last=$arg; done
if [[ "$last" == gs://* ]]; then exit 0; fi
case "$*" in
  *"objects describe"*"artifacts.tar"*) echo "\${ARTIFACT_SIZE:-1}";;
  *"objects describe"*) echo 1;;
  *"/out/builds/"*"verdict.tsv"*) cp "$FIXTURE/verdict.tsv" "$last";;
  *"/out/builds/"*"run.json"*) cp "$FIXTURE/run.json" "$last";;
  *"/out/builds/"*"step-1.log"*) cp "$FIXTURE/step-1.log" "$last";;
  *"/out/builds/"*"step-1.stderr.log"*) cp "$FIXTURE/step-1.stderr.log" "$last";;
  *"/out/builds/"*"artifacts.tar"*) if [ -n "\${DOWNLOAD_MARKER:-}" ]; then touch "$DOWNLOAD_MARKER"; fi; cp "$FIXTURE/artifacts.tar" "$last";;
esac
`,
    { mode: 0o755 }
  );
  const settings = validSettings(dir);
  const result = client(
    repo,
    [
      "--ref",
      "HEAD",
      "--step",
      "packages/daemon:./internal/intake:TestArtifact",
      "--session",
      "abc",
      "--session-title",
      "fixture",
      "--out",
      out,
    ],
    {
      LEGION_BUILD_JOB_SETTINGS: settings,
      FIXTURE: fixture,
      PATH: `${bin}:${process.env.PATH}`,
    }
  );
  expect(result.exitCode).toBe(0);
  expect(result.stdout.toString()).toContain("VERDICT pass");
  expect(result.stdout.toString()).toContain("Job failed pods: 2");
  expect(JSON.parse(readFileSync(join(out, "run.json"), "utf8")).job_failed_pods).toBe(2);
  expect(JSON.parse(readFileSync(join(out, "run.json"), "utf8")).forged).toBeUndefined();
  expect(readFileSync(join(out, "artifacts/evidence.txt"), "utf8")).toBe("step evidence\n");
  expect(result.stdout.toString()).toContain("RESULT TestArtifact pass packages=./internal/intake");
  const failedJob = client(
    repo,
    [
      "--ref",
      "HEAD",
      "--step",
      "packages/daemon:./internal/intake:TestArtifact",
      "--session",
      "abc",
      "--session-title",
      "fixture",
      "--out",
      join(dir, "failed-job"),
    ],
    {
      LEGION_BUILD_JOB_SETTINGS: settings,
      FIXTURE: fixture,
      JOB_FAILED: "1",
      PATH: `${bin}:${process.env.PATH}`,
    }
  );
  expect(failedJob.exitCode).toBe(3);
  expect(failedJob.stdout.toString()).not.toContain("VERDICT pass");
  expect(failedJob.stderr.toString()).toContain("PodFailurePolicy");
  expect(failedJob.stderr.toString()).toContain("test process exited 137");
  for (const verdict of ["FAIL", "SKIP", "MISSING"]) {
    writeFileSync(
      join(fixture, "verdict.tsv"),
      `1\tTestArtifact\t${verdict}\t${verdict === "MISSING" ? "none" : "./internal/intake"}`
    );
    const failed = client(
      repo,
      [
        "--ref",
        "HEAD",
        "--step",
        "packages/daemon:./internal/intake:TestArtifact",
        "--session",
        "abc",
        "--session-title",
        "fixture",
        "--out",
        join(dir, verdict),
      ],
      { LEGION_BUILD_JOB_SETTINGS: settings, FIXTURE: fixture, PATH: `${bin}:${process.env.PATH}` }
    );
    expect(failed.exitCode).toBe(1);
    expect(failed.stdout.toString()).toContain(`RESULT TestArtifact ${verdict.toLowerCase()}`);
    expect(failed.stdout.toString()).toContain("VERDICT fail");
  }
  writeFileSync(join(fixture, "verdict.tsv"), "1\tTestArtifact\tPASS\t./internal/intake\n");
  writeFileSync(join(fixture, "run.json"), '{"step_exit_codes":[1]}\n');
  const broken = client(
    repo,
    [
      "--ref",
      "HEAD",
      "--step",
      "packages/daemon:./internal/intake:TestArtifact",
      "--session",
      "abc",
      "--session-title",
      "fixture",
      "--out",
      join(dir, "build-failed"),
    ],
    { LEGION_BUILD_JOB_SETTINGS: settings, FIXTURE: fixture, PATH: `${bin}:${process.env.PATH}` }
  );
  expect(broken.exitCode).toBe(1);
  expect(broken.stdout.toString()).toContain("VERDICT fail");
  writeFileSync(join(fixture, "run.json"), '{"step_exit_codes":[0]}\n');
  const marker = join(dir, "archive-downloaded");
  const remoteOversized = client(
    repo,
    [
      "--ref",
      "HEAD",
      "--step",
      "packages/daemon:./internal/intake:TestArtifact",
      "--session",
      "abc",
      "--session-title",
      "fixture",
      "--out",
      join(dir, "remote-oversized"),
    ],
    {
      LEGION_BUILD_JOB_SETTINGS: settings,
      FIXTURE: fixture,
      ARTIFACT_SIZE: "1073741825",
      DOWNLOAD_MARKER: marker,
      PATH: `${bin}:${process.env.PATH}`,
    }
  );
  expect(remoteOversized.exitCode).toBe(3);
  expect(remoteOversized.stderr.toString()).toContain("artifact archive exceeds");
  expect(existsSync(marker)).toBe(false);
  writeFileSync(join(fixture, "run.json"), '{"step_exit_codes":[0]}\n');
  writeFileSync(join(bin, "stat"), "#!/bin/sh\necho 1073741825\n", { mode: 0o755 });
  const oversized = client(
    repo,
    [
      "--ref",
      "HEAD",
      "--step",
      "packages/daemon:./internal/intake:TestArtifact",
      "--session",
      "abc",
      "--session-title",
      "fixture",
      "--out",
      join(dir, "oversized"),
    ],
    { LEGION_BUILD_JOB_SETTINGS: settings, FIXTURE: fixture, PATH: `${bin}:${process.env.PATH}` }
  );
  expect(oversized.exitCode).toBe(3);
  expect(oversized.stderr.toString()).toContain("artifact archive exceeds");
  expect(() => readFileSync(join(dir, "oversized", "artifacts/evidence.txt"))).toThrow();
});

test("the client refuses a nonempty output directory without changing it", () => {
  const dir = scratch();
  const repo = checkout(dir);
  const bin = join(dir, "bin");
  const out = join(dir, "out");
  mkdirSync(bin);
  mkdirSync(out);
  writeFileSync(join(out, "old.txt"), "old data\n");
  writeFileSync(join(bin, "gcloud"), "#!/bin/sh\nexit 1\n", { mode: 0o755 });
  const settings = validSettings(dir);
  const result = client(
    repo,
    [
      "--ref",
      "HEAD",
      "--step",
      "packages/daemon:./internal/intake:TestExample",
      "--session",
      "abc",
      "--session-title",
      "fixture",
      "--out",
      out,
    ],
    { LEGION_BUILD_JOB_SETTINGS: settings, PATH: `${bin}:${process.env.PATH}` }
  );
  expect(result.exitCode).toBe(2);
  expect(result.stderr.toString()).toContain(out);
  expect(readFileSync(join(out, "old.txt"), "utf8")).toBe("old data\n");
});

test("the Job template is valid YAML before substitution", () => {
  const template = readFileSync(join(root, "scripts/e2e/daemon-go-job.yaml"), "utf8");
  expect(Bun.YAML.parse(template)).toMatchObject({ kind: "Job" });
});

test("dry-run carries steps, environment and race into its Job", () => {
  const dir = scratch();
  const repo = checkout(dir);
  const bin = join(dir, "bin");
  mkdirSync(bin);
  writeFileSync(join(bin, "kubectl"), "#!/bin/sh\nprintf kueue.x-k8s.io/multikueue\n", {
    mode: 0o755,
  });
  writeFileSync(join(bin, "date"), "#!/bin/sh\necho fixture\n", { mode: 0o755 });
  const sessionTitle = `${String.fromCodePoint(0x1f4ec)} Example             # Caller-provided environment`;
  writeFileSync(
    join(bin, "envoy"),
    `#!/bin/sh\nprintf '%s' '${JSON.stringify([{ session_id: "abc", title: sessionTitle }])}'\n`,
    { mode: 0o755 }
  );
  const settings = validSettings(dir);
  const callerEnv = {
    LEGION_EXAMPLE: "hello world",
    LEGION_COMPLEX: "line one\n'$(unchanged)'=two $" + "{HOME}",
  };
  const out = join(dir, "out");
  const result = client(
    repo,
    [
      "--ref",
      "HEAD",
      "--step",
      "packages/daemon:./internal/admit:TestFirst,TestSecond",
      "--timeout",
      "1h30m",
      "--env",
      `LEGION_EXAMPLE=${callerEnv.LEGION_EXAMPLE}`,
      "--env",
      `LEGION_COMPLEX=${callerEnv.LEGION_COMPLEX}`,
      "--session",
      "abc",
      "--race",
      "--dry-run",
      "--out",
      out,
    ],
    { LEGION_BUILD_JOB_SETTINGS: settings, PATH: `${bin}:${process.env.PATH}` }
  );
  expect(result.stderr.toString()).toBe("");
  expect(result.exitCode).toBe(0);
  const manifest = readFileSync(join(out, "job.yaml"), "utf8");
  expect(() => Bun.YAML.parse(manifest)).not.toThrow();
  const parsed = Bun.YAML.parse(manifest) as {
    metadata: { annotations: Record<string, string> };
    spec: {
      backoffLimit: number;
      podFailurePolicy: { rules: unknown[] };
      template: {
        spec: {
          securityContext: unknown;
          containers: { securityContext: unknown; env: { name: string; value?: string }[] }[];
        };
      };
    };
  };
  expect(parsed.spec.backoffLimit).toBe(3);
  expect(parsed.spec.podFailurePolicy.rules).toEqual([
    { action: "Count", onPodConditions: [{ type: "DisruptionTarget" }] },
    { action: "FailJob", onExitCodes: { containerName: "test", operator: "NotIn", values: [0] } },
  ]);
  expect(parsed.spec.template.spec.securityContext).toMatchObject({
    runAsNonRoot: true,
    runAsUser: 1000,
    runAsGroup: 1000,
    fsGroup: 1000,
  });
  expect(parsed.spec.template.spec.containers[0]?.securityContext).toEqual({
    allowPrivilegeEscalation: false,
    capabilities: { drop: ["ALL"] },
    seccompProfile: { type: "RuntimeDefault" },
  });
  expect(parsed.metadata.annotations["example.org/omp-session-title"]).toBe(sessionTitle);
  expect(manifest).toContain(sessionTitle);
  expect(
    parsed.spec.template.spec.containers[0]?.env.filter((entry) => entry.name.startsWith("LEGION_"))
  ).toEqual([
    { name: "LEGION_EXAMPLE", value: callerEnv.LEGION_EXAMPLE },
    { name: "LEGION_COMPLEX", value: callerEnv.LEGION_COMPLEX },
  ]);
  const encoded = parsed.spec.template.spec.containers[0]?.env.find(
    (entry) => entry.name === "CONFIG"
  )?.value;
  if (encoded === undefined) throw new Error("the Job has no configuration");
  const config = JSON.parse(Buffer.from(encoded, "base64").toString());
  expect(config.env).toEqual(callerEnv);
  expect(config.race).toBe(true);
  expect(config.steps).toEqual([
    { dir: "packages/daemon", packages: ["./internal/admit"], tests: ["TestFirst", "TestSecond"] },
  ]);
  const secondOut = join(dir, "out2");
  const second = client(
    repo,
    [
      "--ref",
      "HEAD",
      "--step",
      "packages/daemon:./internal/admit:TestFirst",
      "--session",
      "abc",
      "--session-title",
      "fixture",
      "--dry-run",
      "--out",
      secondOut,
    ],
    { LEGION_BUILD_JOB_SETTINGS: settings, PATH: `${bin}:${process.env.PATH}` }
  );
  expect(second.exitCode).toBe(0);
  const secondManifest = readFileSync(join(secondOut, "job.yaml"), "utf8");
  const secondParsed = Bun.YAML.parse(secondManifest) as typeof parsed;
  const secondEncoded = secondParsed.spec.template.spec.containers[0]?.env.find(
    (entry) => entry.name === "CONFIG"
  )?.value;
  if (secondEncoded === undefined) throw new Error("the second Job has no configuration");
  const secondConfig = JSON.parse(Buffer.from(secondEncoded, "base64").toString());
  expect(secondConfig.run).not.toBe(config.run);
});

test("a later step cannot change an earlier verdict or step status", () => {
  const dir = scratch();
  const bin = join(dir, "bin");
  const out = join(dir, "out");
  const remote = join(dir, "remote");
  const complexEnv = "first line\nsecond='$(not-a-command)' = value";
  mkdirSync(bin);
  fakePostgres(bin);
  mkdirSync(remote);
  const program = (name: string, body: string) =>
    writeFileSync(join(bin, name), `#!/bin/bash\nset -eu\n${body}\n`, { mode: 0o755 });
  program(
    "legion-testpg",
    `test "$LEGION_TESTPG_DIR" = ${JSON.stringify(join(dir, "work", "testpg"))}`
  );
  program(
    "nats-server",
    `echo 'Starting http monitor on 127.0.0.1:8222'
echo 'Listening for client connections on 127.0.0.1:4222'
echo 'Server is ready'
exec sleep 30`
  );
  program(
    "go",
    `if [ "$1" = install ]; then cp "$FAKE_NATS" "$GOBIN/nats-server"; exit 0; fi
if [[ "$*" == *"mod edit -json"* ]]; then echo '{"Module":{"Path":"example.test/daemon"}}'; exit 0; fi
test -z "\${OUTPUT+x}\${INPUT+x}\${CONFIG+x}"
printf '%s\\n' "$LEGION_EXAMPLE" >> "$LEGION_GO_JOB_ARTIFACTS/env.txt"
printf '%s' "$LEGION_COMPLEX" > "$LEGION_GO_JOB_ARTIFACTS/complex.txt"
printf '%s\\n' "$CGO_ENABLED" >> "$LEGION_GO_JOB_ARTIFACTS/cgo.txt"
printf '%s\\n' "$*" >> "$LEGION_GO_JOB_ARTIFACTS/args.txt"
case "$*" in
  *TestFirst*) echo '{"Action":"skip","Package":"example.test/daemon/internal/admit","Test":"TestFirst"}';;
  *TestSecond*)
    if [ -f "$LEGION_GO_JOB_ARTIFACTS/../verdict.pending" ]; then printf '1\\tTestFirst\\tPASS\\t./internal/admit\\n' > "$LEGION_GO_JOB_ARTIFACTS/../verdict.pending"; fi
    if [ -f "$LEGION_GO_JOB_ARTIFACTS/../step-statuses.jsonl" ]; then printf '0\\n' > "$LEGION_GO_JOB_ARTIFACTS/../step-statuses.jsonl"; fi
    echo '{"Action":"pass","Package":"example.test/daemon/internal/intake","Test":"TestSecond"}'; exit 1;;
  *TestThird*) echo '{"Action":"fail","Package":"example.test/daemon/internal/intake","Test":"TestThird"}'; exit 1;;
esac`
  );
  program(
    "gcloud",
    'shift 2; if [ "$1" = --recursive ]; then shift; cp -R "$1" "$2"; else cp "$1" "$2"; fi'
  );
  const config = join(dir, "run.json");
  writeFileSync(
    config,
    JSON.stringify({
      env: { LEGION_EXAMPLE: "value with spaces", LEGION_COMPLEX: complexEnv },
      nats: true,
      race: false,
      timeout: "60m",
      steps: [
        { dir: "packages/daemon", packages: ["./internal/admit"], tests: ["TestFirst"] },
        { dir: "packages/daemon", packages: ["./internal/intake"], tests: ["TestSecond"] },
        { dir: "packages/daemon", packages: ["./internal/intake"], tests: ["TestThird"] },
      ],
    })
  );
  const result = Bun.spawnSync(["bash", runner, config, out, remote, join(dir, "work")], {
    cwd: root,
    env: {
      ...process.env,
      LEGION_EXAMPLE: "value with spaces",
      LEGION_COMPLEX: complexEnv,
      OUTPUT: "private-output",
      INPUT: "private-input",
      CONFIG: "private-config",
      CGO_ENABLED: "0",
      FAKE_NATS: join(bin, "nats-server"),
      PATH: `${bin}:${process.env.PATH}`,
    },
    stdout: "pipe",
    stderr: "pipe",
  });
  expect(result.stderr.toString()).toBe("");
  expect(result.exitCode).toBe(0);
  expect(readFileSync(join(remote, "artifacts/env.txt"), "utf8")).toBe(
    "value with spaces\nvalue with spaces\nvalue with spaces\n"
  );
  expect(readFileSync(join(remote, "artifacts/complex.txt"), "utf8")).toBe(complexEnv);
  expect(readFileSync(join(remote, "artifacts/args.txt"), "utf8")).not.toContain("-race");
  expect(
    readFileSync(join(remote, "artifacts/args.txt"), "utf8")
      .trim()
      .split("\n")
      .every((line) => line.includes("-p 1"))
  ).toBe(true);
  expect(readFileSync(join(remote, "artifacts/cgo.txt"), "utf8")).toBe("1\n1\n1\n");
  expect(readFileSync(join(remote, "verdict.tsv"), "utf8")).toBe(
    "1\tTestFirst\tSKIP\t./internal/admit\n2\tTestSecond\tPASS\t./internal/intake\n3\tTestThird\tFAIL\t./internal/intake\n"
  );
  expect(JSON.parse(readFileSync(join(remote, "run.json"), "utf8")).postgresql).toEqual({
    rolsuper: true,
    max_connections: maxConnections,
    max_prepared_transactions: 10,
  });
  expect(JSON.parse(readFileSync(join(remote, "run.json"), "utf8")).step_exit_codes).toEqual([
    0, 1, 1,
  ]);
  expect(JSON.parse(readFileSync(join(remote, "run.json"), "utf8")).env).toEqual({
    LEGION_EXAMPLE: "value with spaces",
    LEGION_COMPLEX: complexEnv,
  });
});

test("the runner exports its PostgreSQL to daemon, Dispatch and broker tests", () => {
  const dir = scratch();
  const bin = join(dir, "bin");
  const out = join(dir, "out");
  const remote = join(dir, "remote");
  mkdirSync(bin);
  mkdirSync(remote);
  fakePostgres(bin);
  writeFileSync(join(bin, "legion-testpg"), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
  writeFileSync(
    join(bin, "go"),
    `#!/bin/bash
if [[ "$*" == *"mod edit -json"* ]]; then echo '{"Module":{"Path":"example.test/daemon"}}'; exit 0; fi
printf '%s\\n' "\${LEGION_TEST_PG_DSN-}" "\${DISPATCH_TEST_DATABASE_URL-}" "\${BROKER_TEST_DATABASE_URL-}" > "$LEGION_GO_JOB_ARTIFACTS/database-env.txt"
echo '{"Action":"pass","Package":"example.test/daemon/internal/intake","Test":"TestFake"}'
`,
    { mode: 0o755 }
  );
  writeFileSync(
    join(bin, "gcloud"),
    '#!/bin/bash\nshift 2; if [ "$1" = --recursive ]; then shift; cp -R "$1" "$2"; else cp "$1" "$2"; fi',
    { mode: 0o755 }
  );
  const config = join(dir, "run.json");
  writeFileSync(
    config,
    JSON.stringify({
      env: {},
      nats: false,
      race: false,
      timeout: "60m",
      steps: [{ dir: "packages/daemon", packages: ["./internal/intake"], tests: ["TestFake"] }],
    })
  );
  const result = Bun.spawnSync(["bash", runner, config, out, remote, join(dir, "work")], {
    cwd: root,
    env: {
      ...process.env,
      DISPATCH_TEST_DATABASE_URL: "",
      BROKER_TEST_DATABASE_URL: "",
      PATH: `${bin}:${process.env.PATH}`,
    },
    stdout: "pipe",
    stderr: "pipe",
  });
  expect(result.exitCode).toBe(0);
  const expected = "postgres://legion_test@127.0.0.1:5433/legion_test?sslmode=disable";
  expect(readFileSync(join(remote, "artifacts/database-env.txt"), "utf8")).toBe(
    `${expected}\n${expected}\n${expected}\n`
  );
});

test("an invalid PostgreSQL role or limit cannot produce a verdict", () => {
  const dir = scratch();
  const bin = join(dir, "bin");
  mkdirSync(bin);
  fakePostgres(bin);
  writeFileSync(join(bin, "legion-testpg"), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
  writeFileSync(join(bin, "go"), "#!/bin/sh\necho '--- PASS: TestFake (0.00s)'\n", { mode: 0o755 });
  writeFileSync(join(bin, "gcloud"), '#!/bin/bash\nshift 2; cp "$1" "$2"\n', { mode: 0o755 });
  const config = join(dir, "run.json");
  writeFileSync(
    config,
    JSON.stringify({
      env: {},
      nats: false,
      race: false,
      timeout: "60m",
      steps: [{ dir: "packages/daemon", packages: ["./internal/intake"], tests: ["TestFake"] }],
    })
  );
  for (const [name, settings, expected] of [
    ["role", { PG_SUPER: "f" }, "rolsuper=f"],
    ["connections", { PG_CONNECTIONS: "1015" }, "max_connections=1015"],
    ["prepared", { PG_PREPARED: "3" }, "max_prepared_transactions=3"],
  ] as const) {
    const out = join(dir, `out-${name}`);
    const remote = join(dir, `remote-${name}`);
    mkdirSync(remote);
    const result = Bun.spawnSync(["bash", runner, config, out, remote, join(dir, `work-${name}`)], {
      cwd: root,
      env: { ...process.env, ...settings, PATH: `${bin}:${process.env.PATH}` },
      stdout: "pipe",
      stderr: "pipe",
    });
    expect(result.exitCode).toBe(3);
    expect(result.stderr.toString()).toContain("invalid PostgreSQL settings");
    expect(result.stderr.toString()).toContain(expected);
    expect(() => readFileSync(join(remote, "verdict.tsv"))).toThrow();
  }
});

test("a failed log writer produces no verdict", () => {
  const dir = scratch();
  const bin = join(dir, "bin");
  const out = join(dir, "out");
  const remote = join(dir, "remote");
  mkdirSync(bin);
  fakePostgres(bin);
  mkdirSync(remote);
  writeFileSync(join(bin, "legion-testpg"), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
  writeFileSync(
    join(bin, "go"),
    `#!/bin/bash\nif [[ "$*" == *"mod edit -json"* ]]; then echo '{"Module":{"Path":"example.test/daemon"}}'; else echo '{"Action":"pass","Package":"example.test/daemon/internal/intake","Test":"TestLog"}'; fi\n`,
    { mode: 0o755 }
  );
  writeFileSync(join(bin, "tee"), '#!/bin/sh\n: > "$1"\nexit 1\n', { mode: 0o755 });
  writeFileSync(join(bin, "gcloud"), '#!/bin/bash\nshift 2; cp "$1" "$2"\n', { mode: 0o755 });
  const config = join(dir, "run.json");
  writeFileSync(
    config,
    JSON.stringify({
      env: {},
      nats: false,
      race: false,
      timeout: "60m",
      steps: [{ dir: "packages/daemon", packages: ["./internal/intake"], tests: ["TestLog"] }],
    })
  );
  const result = Bun.spawnSync(["bash", runner, config, out, remote, join(dir, "work")], {
    cwd: root,
    env: { ...process.env, PATH: `${bin}:${process.env.PATH}` },
    stdout: "pipe",
    stderr: "pipe",
  });
  expect(result.exitCode).toBe(3);
  expect(result.stderr.toString()).toContain("could not write its log");
  expect(() => readFileSync(join(remote, "verdict.tsv"))).toThrow();
});

test("the race option reaches go test with cgo enabled", () => {
  const dir = scratch();
  const bin = join(dir, "bin");
  const out = join(dir, "out");
  const remote = join(dir, "remote");
  mkdirSync(bin);
  fakePostgres(bin);
  mkdirSync(remote);
  writeFileSync(join(bin, "legion-testpg"), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
  writeFileSync(
    join(bin, "go"),
    `#!/bin/bash\nif [[ "$*" == *"mod edit -json"* ]]; then echo '{"Module":{"Path":"example.test/daemon"}}'; exit 0; fi\nprintf "%s %s\\n" "$CGO_ENABLED" "$*" > "$LEGION_GO_JOB_ARTIFACTS/args.txt"\necho '{"Action":"pass","Package":"example.test/daemon/internal/intake","Test":"TestRace"}'\n`,
    { mode: 0o755 }
  );
  writeFileSync(
    join(bin, "gcloud"),
    '#!/bin/bash\nshift 2; if [ "$1" = --recursive ]; then shift; cp -R "$1" "$2"; else cp "$1" "$2"; fi\n',
    { mode: 0o755 }
  );
  const config = join(dir, "run.json");
  writeFileSync(
    config,
    JSON.stringify({
      env: {},
      nats: false,
      race: true,
      timeout: "60m",
      steps: [{ dir: "packages/daemon", packages: ["./internal/intake"], tests: ["TestRace"] }],
    })
  );
  const result = Bun.spawnSync(["bash", runner, config, out, remote, join(dir, "work")], {
    cwd: root,
    env: { ...process.env, CGO_ENABLED: "0", PATH: `${bin}:${process.env.PATH}` },
    stdout: "pipe",
    stderr: "pipe",
  });
  expect(result.exitCode).toBe(0);
  expect(readFileSync(join(remote, "artifacts/args.txt"), "utf8")).toContain(
    "1 -C packages/daemon test -json -count=1 -timeout 60m -race"
  );
  expect(readFileSync(join(remote, "verdict.tsv"), "utf8")).toBe(
    "1\tTestRace\tPASS\t./internal/intake\n"
  );
});
