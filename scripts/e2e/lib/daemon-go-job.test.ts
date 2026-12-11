import { expect, test } from "bun:test";
import { copyFileSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const scratch = temporaryDirectories("daemon-go-job");
const root = join(import.meta.dir, "../../..");
const runner = join(import.meta.dir, "daemon-go-job-run.sh");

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
  *max_connections*) echo "\${PG_CONNECTIONS:-1030}";;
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
      workerKubeconfig: "/worker-config",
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

function client(
  repo: string,
  args: string[],
  env: Record<string, string | undefined> = {},
  timeout?: number
) {
  return Bun.spawnSync(clientArgs(repo, args), {
    cwd: repo,
    env: { ...process.env, ...env },
    stdout: "pipe",
    stderr: "pipe",
    timeout,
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
  const result = run(
    "--ref",
    "HEAD",
    "--step",
    "packages/daemon:./internal/admit:TestExample",
    "--env",
    "HOME=/other",
    "--out",
    "/nonexistent"
  );
  expect(result.exitCode).toBe(2);
  expect(result.stderr.toString()).toContain("invalid --env");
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
    '#!/bin/bash\ncase "$*" in *--dry-run=server*) printf kueue.x-k8s.io/multikueue;; *"get job"*) if [ ! -f "$JOB_EVENTS" ]; then echo first > "$JOB_EVENTS"; echo temporary >&2; exit 1; fi; printf \'{"status":{"conditions":[{"type":"Complete","status":"True"}]}}\';; *"delete job"*) echo deleted >> "$JOB_EVENTS";; *) printf job;; esac\n',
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
    },
    2000
  );
  expect(result.exitCode).toBe(3);
  expect(result.stderr.toString()).toContain("before verdict");
  expect(result.stderr.toString()).toContain("no cc for --race");
  expect(readFileSync(join(out, "step-1.log"), "utf8")).toBe("partial log\n");
  expect(readFileSync(join(dir, "job-events"), "utf8")).toBe("first\ndeleted\n");
  expect(readFileSync(join(dir, "job-copies"), "utf8")).toBe("attempted\nattempted\n");
  expect(result.stdout.toString()).toContain("Job admission: suspended=false start=not-started");
  expect(result.stdout.toString()).not.toContain("VERDICT");
});

test("interrupting a create deletes the Job after its name arrives", async () => {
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
  *"delete job"*) echo deleted > "$DELETED";;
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
}, 10_000);

test("interrupting after the verdict still deletes the Job", async () => {
  const dir = scratch();
  const repo = checkout(dir);
  const bin = join(dir, "bin");
  mkdirSync(bin);
  const release = join(dir, "release");
  const deleted = join(dir, "deleted");
  expect(Bun.spawnSync(["mkfifo", release]).exitCode).toBe(0);
  const awk = Bun.which("awk");
  if (awk === null) throw new Error("awk is required");
  writeFileSync(
    join(bin, "awk"),
    `#!/bin/bash\ncase "$*" in *"NF != 3"*) exit 0;; *) exec ${JSON.stringify(awk)} "$@";; esac\n`,
    { mode: 0o755 }
  );
  writeFileSync(
    join(bin, "kubectl"),
    `#!/bin/bash
case "$*" in
  *--dry-run=server*) printf kueue.x-k8s.io/multikueue;;
  *"delete job"*) echo deleted > "$DELETED";;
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
  expect(readFileSync(deleted, "utf8")).toBe("deleted\n");
}, 10_000);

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
  writeFileSync(
    join(fixture, "pods.json"),
    JSON.stringify({
      items: [
        {
          metadata: { name: "job-first", uid: "uid-first" },
          spec: { nodeName: "node-one" },
          status: {
            phase: "Failed",
            reason: "Error",
            containerStatuses: [
              { name: "test", state: { terminated: { reason: "OOMKilled", exitCode: 137 } } },
            ],
            conditions: [{ type: "DisruptionTarget", status: "False" }],
          },
        },
        {
          metadata: {
            name: "job-second",
            uid: "uid-second",
            creationTimestamp: "2026-12-11T08:02:48Z",
          },
          spec: { nodeName: "node-two" },
          status: {
            phase: "Failed",
            reason: "Terminated",
            conditions: [
              { type: "DisruptionTarget", status: "True", reason: "TerminationByKubelet" },
            ],
          },
        },
      ],
    })
  );
  writeFileSync(
    join(fixture, "events.json"),
    JSON.stringify({
      items: [
        {
          involvedObject: { kind: "Node", name: "node-two" },
          reason: "Shutdown",
          message: "Shutdown manager detected shutdown event",
          eventTime: "2026-12-11T08:02:48.171041Z",
        },
      ],
    })
  );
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
  *"config get-contexts"*) [ "$KUBECONFIG" = /worker-config ] || exit 1; echo gke_project_region_worker-a;;
  *"get workload"*) printf '{"status":{"clusterName":"worker-a"}}';;
  *"get pods"*) [ "$KUBECONFIG" = /worker-config ] || exit 1; if [ -n "\${POD_ONCE:-}" ]; then if [ -e "$POD_ONCE" ]; then echo '{"items":[]}'; else touch "$POD_ONCE"; cat "$FIXTURE/pods.json"; fi; else cat "$FIXTURE/pods.json"; fi;;
  *"get events"*) [ "$KUBECONFIG" = /worker-config ] || exit 1; cat "$FIXTURE/events.json";;
  *"get job"*) if [ "\${JOB_FAILED:-0}" = 1 ]; then state=Failed; else state=Complete; fi; printf '{"metadata":{"uid":"job-uid"},"spec":{"template":{"metadata":{"annotations":{"kueue.x-k8s.io/workload":"work"}}}},"status":{"failed":2,"conditions":[{"type":"%s","status":"True"}]}}' "$state";;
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
  *"objects describe"*) echo 1;;
  *"/out/builds/"*"verdict.tsv"*) cp "$FIXTURE/verdict.tsv" "$last";;
  *"/out/builds/"*"run.json"*) cp "$FIXTURE/run.json" "$last";;
  *"/out/builds/"*"step-1.log"*) cp "$FIXTURE/step-1.log" "$last";;
  *"/out/builds/"*"step-1.stderr.log"*) cp "$FIXTURE/step-1.stderr.log" "$last";;
  *"/out/builds/"*"artifacts.tar"*) cp "$FIXTURE/artifacts.tar" "$last";;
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
      POD_ONCE: join(dir, "pod-seen"),
      PATH: `${bin}:${process.env.PATH}`,
    }
  );
  expect(result.exitCode).toBe(0);
  expect(result.stdout.toString()).toContain("VERDICT pass");
  expect(result.stdout.toString()).toContain("Job failed pods: 2");
  expect(JSON.parse(readFileSync(join(out, "run.json"), "utf8")).job_failed_pods).toBe(2);
  const failures = JSON.parse(readFileSync(join(out, "run.json"), "utf8")).job_failed_pod_details;
  expect(failures).toHaveLength(2);
  expect(failures[0].name).toBe("job-first");
  expect(failures[0].terminated[0]).toMatchObject({ reason: "OOMKilled", exitCode: 137 });
  expect(failures[0].conditions[0]).toMatchObject({ type: "DisruptionTarget", status: "False" });
  expect(failures[1].name).toBe("job-second");
  expect(failures[1].node_shutdown_events[0]).toMatchObject({
    reason: "Shutdown",
    message: "Shutdown manager detected shutdown event",
  });
  expect(result.stdout.toString()).toContain("OOMKilled");
  expect(result.stdout.toString()).toContain("Shutdown manager detected shutdown event");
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
  expect(failedJob.stdout.toString()).toContain("OOMKilled");
  expect(
    JSON.parse(readFileSync(join(dir, "failed-job", "run.json"), "utf8")).job_failed_pod_details
  ).toHaveLength(2);
  writeFileSync(join(fixture, "events.json"), '{"items":[]}\n');
  const unexplained = client(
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
      join(dir, "unexplained"),
    ],
    { LEGION_BUILD_JOB_SETTINGS: settings, FIXTURE: fixture, PATH: `${bin}:${process.env.PATH}` }
  );
  expect(unexplained.exitCode).toBe(3);
  expect(unexplained.stderr.toString()).toContain(
    "termination and node-shutdown evidence unavailable"
  );
  writeFileSync(
    join(fixture, "events.json"),
    JSON.stringify({
      items: [
        {
          involvedObject: { kind: "Node", name: "node-two" },
          reason: "Shutdown",
          message: "Shutdown manager detected shutdown event",
          eventTime: "2026-12-11T08:02:48.171041Z",
        },
      ],
    })
  );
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
  writeFileSync(join(fixture, "pods.json"), '{"items":[]}\n');
  const unseen = client(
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
      join(dir, "unseen"),
    ],
    { LEGION_BUILD_JOB_SETTINGS: settings, FIXTURE: fixture, PATH: `${bin}:${process.env.PATH}` }
  );
  expect(unseen.exitCode).toBe(3);
  expect(unseen.stderr.toString()).toContain("failed pod evidence incomplete");
  expect(
    JSON.parse(readFileSync(join(dir, "unseen", "run.json"), "utf8")).job_failed_pod_details
  ).toEqual([]);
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

test("dry-run carries steps, environment and race into its Job", () => {
  const dir = scratch();
  const repo = checkout(dir);
  const bin = join(dir, "bin");
  mkdirSync(bin);
  writeFileSync(join(bin, "kubectl"), "#!/bin/sh\nprintf kueue.x-k8s.io/multikueue\n", {
    mode: 0o755,
  });
  writeFileSync(join(bin, "date"), "#!/bin/sh\necho fixture\n", { mode: 0o755 });
  const sessionTitle = `${String.fromCodePoint(0x1f4ec)} Example session`;
  writeFileSync(
    join(bin, "envoy"),
    `#!/bin/sh\nprintf '%s' '${JSON.stringify([{ session_id: "abc", title: sessionTitle }])}'\n`,
    { mode: 0o755 }
  );
  const settings = validSettings(dir);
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
      "LEGION_EXAMPLE=hello world",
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
  const parsed = Bun.YAML.parse(manifest) as { metadata: { annotations: Record<string, string> } };
  expect(parsed.metadata.annotations["example.org/omp-session-title"]).toBe(sessionTitle);
  expect(manifest).toContain(sessionTitle);
  const encoded = manifest.match(/name: CONFIG, value: "([^"]+)"/)?.[1];
  if (encoded === undefined) throw new Error("the Job has no configuration");
  const config = JSON.parse(Buffer.from(encoded, "base64").toString());
  expect(config.env).toEqual({ LEGION_EXAMPLE: "hello world" });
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
  const secondEncoded = secondManifest.match(/name: CONFIG, value: "([^"]+)"/)?.[1];
  if (secondEncoded === undefined) throw new Error("the second Job has no configuration");
  const secondConfig = JSON.parse(Buffer.from(secondEncoded, "base64").toString());
  expect(secondConfig.run).not.toBe(config.run);
});

test("a later step cannot change an earlier verdict or step status", () => {
  const dir = scratch();
  const bin = join(dir, "bin");
  const out = join(dir, "out");
  const remote = join(dir, "remote");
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
printf '%s\\n' "$CGO_ENABLED" >> "$LEGION_GO_JOB_ARTIFACTS/cgo.txt"
printf '%s\\n' "$*" >> "$LEGION_GO_JOB_ARTIFACTS/args.txt"
case "$*" in
  *TestFirst*) echo '{"Action":"skip","Package":"example.test/daemon/internal/admit","Test":"TestFirst"}';;
  *TestSecond*)
    if [ -f "$LEGION_GO_JOB_ARTIFACTS/../verdict.pending" ]; then printf '1\\tTestFirst\\tPASS\\t./internal/admit\\n' > "$LEGION_GO_JOB_ARTIFACTS/../verdict.pending"; fi
    if [ -f "$LEGION_GO_JOB_ARTIFACTS/../step-statuses.jsonl" ]; then printf '0\\n' > "$LEGION_GO_JOB_ARTIFACTS/../step-statuses.jsonl"; fi
    echo '{"Action":"pass","Package":"example.test/daemon/internal/intake","Test":"TestSecond"}'; exit 1;;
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
      env: { LEGION_EXAMPLE: "value with spaces" },
      nats: true,
      race: false,
      timeout: "60m",
      steps: [
        { dir: "packages/daemon", packages: ["./internal/admit"], tests: ["TestFirst"] },
        { dir: "packages/daemon", packages: ["./internal/intake"], tests: ["TestSecond"] },
      ],
    })
  );
  const result = Bun.spawnSync(["bash", runner, config, out, remote, join(dir, "work")], {
    cwd: root,
    env: {
      ...process.env,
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
    "value with spaces\nvalue with spaces\n"
  );
  expect(readFileSync(join(remote, "artifacts/args.txt"), "utf8")).not.toContain("-race");
  expect(
    readFileSync(join(remote, "artifacts/args.txt"), "utf8")
      .trim()
      .split("\n")
      .every((line) => line.includes("-p 1"))
  ).toBe(true);
  expect(readFileSync(join(remote, "artifacts/cgo.txt"), "utf8")).toBe("1\n1\n");
  expect(readFileSync(join(remote, "verdict.tsv"), "utf8")).toBe(
    "1\tTestFirst\tSKIP\t./internal/admit\n2\tTestSecond\tPASS\t./internal/intake\n"
  );
  expect(JSON.parse(readFileSync(join(remote, "run.json"), "utf8")).postgresql).toEqual({
    rolsuper: true,
    max_connections: 1030,
    max_prepared_transactions: 10,
  });
  expect(JSON.parse(readFileSync(join(remote, "run.json"), "utf8")).step_exit_codes).toEqual([
    0, 1,
  ]);
  expect(JSON.parse(readFileSync(join(remote, "run.json"), "utf8")).env).toEqual({
    LEGION_EXAMPLE: "value with spaces",
  });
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
  for (const [name, settings] of [
    ["role", { PG_SUPER: "f" }],
    ["connections", { PG_CONNECTIONS: "1015" }],
    ["prepared", { PG_PREPARED: "3" }],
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
