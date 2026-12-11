import { expect, test } from "bun:test";
import { copyFileSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const scratch = temporaryDirectories("daemon-go-job");
const root = join(import.meta.dir, "../../..");
const runner = join(import.meta.dir, "daemon-go-job-run.sh");
const passed = join(import.meta.dir, "go-tests-passed.sh");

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
    "lib/go-tests-passed.sh",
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

function run(...args: string[]) {
  const repo = checkout(scratch());
  return Bun.spawnSync(["bash", join(repo, "scripts/e2e/daemon-go-job.sh"), ...args], {
    cwd: repo,
    env: { ...process.env, LEGION_BUILD_JOB_SETTINGS: "" },
    stdout: "pipe",
    stderr: "pipe",
  });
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
  const result = Bun.spawnSync(
    [
      "bash",
      join(repo, "scripts/e2e/daemon-go-job.sh"),
      "--ref",
      "HEAD",
      "--command",
      "true",
      "--session",
      "abc",
      "--out",
      join(dir, "out"),
    ],
    {
      cwd: repo,
      env: { ...process.env, LEGION_BUILD_JOB_SETTINGS: settings },
      stdout: "pipe",
      stderr: "pipe",
    }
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
    "--command",
    "true",
    "--env",
    "LEGION_TEST_PG_DSN=wrong",
    "--out",
    "/nonexistent"
  );
  expect(result.exitCode).toBe(2);
  expect(result.stderr.toString()).toContain("LEGION_TEST_PG_DSN");
  expect(result.stderr.toString()).toContain("runner-owned");
});

test("verdicts require a top-level result for each named test", () => {
  const dir = scratch();
  const log = join(dir, "step.log");
  writeFileSync(
    log,
    [
      "--- PASS: TestPass (0.00s)",
      "--- FAIL: TestFail (0.00s)",
      "--- SKIP: TestSkip (0.00s)",
      "    --- PASS: TestParent (0.00s)",
      "",
    ].join("\n")
  );
  for (const [name, expected] of [
    ["TestPass", "PASS"],
    ["TestFail", "FAIL"],
    ["TestSkip", "SKIP"],
    ["TestMissing", "MISSING"],
    ["TestParent", "MISSING"],
  ]) {
    const result = Bun.spawnSync(
      [
        "bash",
        "-c",
        'source "$1"; source "$2"; daemon_go_result "$3" "$4"',
        "_",
        passed,
        runner,
        log,
        name,
      ],
      { stdout: "pipe", stderr: "pipe" }
    );
    expect(result.exitCode).toBe(0);
    expect(result.stdout.toString()).toBe(expected);
  }
});

test("an upload failure has no verdict and exits 3", () => {
  const dir = scratch();
  const repo = checkout(dir);
  const bin = join(dir, "bin");
  mkdirSync(bin);
  writeFileSync(join(bin, "gcloud"), '#!/bin/sh\necho reached > "$UPLOAD_MARKER"\nexit 1\n', {
    mode: 0o755,
  });
  const settings = join(dir, "settings.json");
  writeFileSync(
    settings,
    JSON.stringify({
      bucket: "example",
      labelDomain: "example.org",
      managerKubeconfig: "/example",
      nodeSelector: { "cloud.google.com/compute-class": "spot" },
      owner: "owner",
      project: "infra",
    })
  );
  const result = Bun.spawnSync(
    [
      "bash",
      join(repo, "scripts/e2e/daemon-go-job.sh"),
      "--ref",
      "HEAD",
      "--command",
      "true",
      "--session",
      "abc",
      "--session-title",
      "fixture",
      "--out",
      join(dir, "out"),
    ],
    {
      cwd: repo,
      env: {
        ...process.env,
        LEGION_BUILD_JOB_SETTINGS: settings,
        UPLOAD_MARKER: join(dir, "upload-marker"),
        PATH: `${bin}:${process.env.PATH}`,
      },
      stdout: "pipe",
      stderr: "pipe",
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
    '#!/bin/bash\ncase "$*" in *--dry-run=server*) printf kueue.x-k8s.io/multikueue;; *) printf job;; esac\n',
    { mode: 0o755 }
  );
  writeFileSync(
    join(bin, "gcloud"),
    `#!/bin/bash
case "$*" in
  *"objects describe"*) echo 1;;
  *verdict.tsv*) printf '1\\tTestFirst\\tPASS\\n' > "\${@: -1}";;
esac
`,
    { mode: 0o755 }
  );
  const settings = join(dir, "settings.json");
  writeFileSync(
    settings,
    JSON.stringify({
      bucket: "example",
      labelDomain: "example.org",
      managerKubeconfig: "/example",
      nodeSelector: { "cloud.google.com/compute-class": "spot" },
      owner: "owner",
      project: "infra",
    })
  );
  const result = Bun.spawnSync(
    [
      "bash",
      join(repo, "scripts/e2e/daemon-go-job.sh"),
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
    {
      cwd: repo,
      env: {
        ...process.env,
        LEGION_BUILD_JOB_SETTINGS: settings,
        PATH: `${bin}:${process.env.PATH}`,
      },
      stdout: "pipe",
      stderr: "pipe",
    }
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
    '#!/bin/bash\nfor arg; do last=$arg; done\ncase "$*" in *"objects describe"*) echo 1;; *verdict.tsv*) echo attempted >> "$JOB_COPIES"; exit 1;; *bootstrap.log*) printf "no cc for --race\\n" > "$last";; esac\n',
    { mode: 0o755 }
  );
  const settings = join(dir, "settings.json");
  writeFileSync(
    settings,
    JSON.stringify({
      bucket: "example",
      labelDomain: "example.org",
      managerKubeconfig: "/example",
      nodeSelector: { "cloud.google.com/compute-class": "spot" },
      owner: "owner",
      project: "infra",
    })
  );
  const result = Bun.spawnSync(
    [
      "bash",
      join(repo, "scripts/e2e/daemon-go-job.sh"),
      "--ref",
      "HEAD",
      "--command",
      "true",
      "--session",
      "abc",
      "--session-title",
      "fixture",
      "--out",
      out,
    ],
    {
      cwd: repo,
      timeout: 2000,
      env: {
        ...process.env,
        LEGION_BUILD_JOB_SETTINGS: settings,
        JOB_EVENTS: join(dir, "job-events"),
        JOB_COPIES: join(dir, "job-copies"),
        PATH: `${bin}:${process.env.PATH}`,
      },
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  expect(result.exitCode).toBe(3);
  expect(result.stderr.toString()).toContain("before verdict");
  expect(result.stderr.toString()).toContain("no cc for --race");
  expect(readFileSync(join(dir, "job-events"), "utf8")).toBe("first\ndeleted\n");
  expect(readFileSync(join(dir, "job-copies"), "utf8")).toBe("attempted\nattempted\nattempted\n");
  expect(result.stdout.toString()).not.toContain("VERDICT");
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
  writeFileSync(join(fixture, "verdict.tsv"), "1\tcommand-1\tPASS\n");
  writeFileSync(join(fixture, "run.json"), "{}\n");
  writeFileSync(join(fixture, "step-1.log"), "completed\n");
  const packed = Bun.spawnSync(
    ["tar", "-C", fixture, "-cf", join(fixture, "artifacts.tar"), "artifacts"],
    { stdout: "pipe", stderr: "pipe" }
  );
  expect(packed.exitCode).toBe(0);
  writeFileSync(
    join(bin, "kubectl"),
    '#!/bin/bash\ncase "$*" in *--dry-run=server*) printf kueue.x-k8s.io/multikueue;; *) printf job;; esac\n',
    { mode: 0o755 }
  );
  writeFileSync(
    join(bin, "gcloud"),
    `#!/bin/bash
for arg; do last=$arg; done
case "$*" in
  *"objects describe"*) echo 1;;
  *"/out/builds/"*"verdict.tsv"*) cp "$FIXTURE/verdict.tsv" "$last";;
  *"/out/builds/"*"run.json"*) cp "$FIXTURE/run.json" "$last";;
  *"/out/builds/"*"step-1.log"*) cp "$FIXTURE/step-1.log" "$last";;
  *"/out/builds/"*"artifacts.tar"*) cp "$FIXTURE/artifacts.tar" "$last";;
esac
`,
    { mode: 0o755 }
  );
  const settings = join(dir, "settings.json");
  writeFileSync(
    settings,
    JSON.stringify({
      bucket: "example",
      labelDomain: "example.org",
      managerKubeconfig: "/example",
      nodeSelector: { "cloud.google.com/compute-class": "spot" },
      owner: "owner",
      project: "infra",
    })
  );
  const result = Bun.spawnSync(
    [
      "bash",
      join(repo, "scripts/e2e/daemon-go-job.sh"),
      "--ref",
      "HEAD",
      "--command",
      "true",
      "--session",
      "abc",
      "--session-title",
      "fixture",
      "--out",
      out,
    ],
    {
      cwd: repo,
      env: {
        ...process.env,
        LEGION_BUILD_JOB_SETTINGS: settings,
        FIXTURE: fixture,
        PATH: `${bin}:${process.env.PATH}`,
      },
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  expect(result.exitCode).toBe(0);
  expect(result.stdout.toString()).toContain("VERDICT pass");
  expect(readFileSync(join(out, "artifacts/evidence.txt"), "utf8")).toBe("step evidence\n");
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
  const settings = join(dir, "settings.json");
  writeFileSync(
    settings,
    JSON.stringify({
      bucket: "example",
      labelDomain: "example.org",
      managerKubeconfig: "/example",
      nodeSelector: { "cloud.google.com/compute-class": "spot" },
      owner: "owner",
      project: "infra",
    })
  );
  const result = Bun.spawnSync(
    [
      "bash",
      join(repo, "scripts/e2e/daemon-go-job.sh"),
      "--ref",
      "HEAD",
      "--command",
      "true",
      "--session",
      "abc",
      "--session-title",
      "fixture",
      "--out",
      out,
    ],
    {
      cwd: repo,
      env: {
        ...process.env,
        LEGION_BUILD_JOB_SETTINGS: settings,
        PATH: `${bin}:${process.env.PATH}`,
      },
      stdout: "pipe",
      stderr: "pipe",
    }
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
  const sessionTitle = `${String.fromCodePoint(0x1f4ec)} Example session`;
  writeFileSync(
    join(bin, "envoy"),
    `#!/bin/sh\nprintf '%s' '${JSON.stringify([{ session_id: "abc", title: sessionTitle }])}'\n`,
    { mode: 0o755 }
  );
  const settings = join(dir, "settings.json");
  writeFileSync(
    settings,
    JSON.stringify({
      bucket: "example",
      labelDomain: "example.org",
      managerKubeconfig: "/example",
      nodeSelector: { "cloud.google.com/compute-class": "spot" },
      owner: "owner",
      project: "infra",
    })
  );
  const out = join(dir, "out");
  const result = Bun.spawnSync(
    [
      "bash",
      join(repo, "scripts/e2e/daemon-go-job.sh"),
      "--ref",
      "HEAD",
      "--step",
      "packages/daemon:./internal/admit:TestFirst,TestSecond",
      "--step",
      "packages/daemon:./...:-",
      "--command",
      "printf hello",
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
    {
      cwd: repo,
      env: {
        ...process.env,
        LEGION_BUILD_JOB_SETTINGS: settings,
        PATH: `${bin}:${process.env.PATH}`,
      },
      stdout: "pipe",
      stderr: "pipe",
    }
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
    { dir: "packages/daemon", packages: ["./..."], tests: [], whole: true },
    { command: "printf hello" },
  ]);
});

test("the runner passes the environment to each step and uploads artifacts", () => {
  const dir = scratch();
  const bin = join(dir, "bin");
  const out = join(dir, "out");
  const remote = join(dir, "remote");
  mkdirSync(bin);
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
printf '%s\\n' "$LEGION_EXAMPLE" >> "$LEGION_GO_JOB_ARTIFACTS/env.txt"
printf '%s\\n' "$CGO_ENABLED" >> "$LEGION_GO_JOB_ARTIFACTS/cgo.txt"
printf '%s\\n' "$*" >> "$LEGION_GO_JOB_ARTIFACTS/args.txt"
case "$*" in *TestFirst*) echo '--- PASS: TestFirst (0.00s)';; *TestSecond*) echo '--- PASS: TestSecond (0.00s)';; *./fails*) exit 1;; esac`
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
        { command: 'printf "%s\\n" "$LEGION_EXAMPLE" > "$LEGION_GO_JOB_ARTIFACTS/command.txt"' },
        { command: "exit 23" },
        { command: "cat >/dev/null" },
        { dir: "packages/daemon", packages: ["./passes"], tests: [], whole: true },
        { dir: "packages/daemon", packages: ["./fails"], tests: [], whole: true },
      ],
    })
  );
  const result = Bun.spawnSync(["bash", runner, config, out, remote, join(dir, "work")], {
    cwd: root,
    env: {
      ...process.env,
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
    "value with spaces\nvalue with spaces\nvalue with spaces\nvalue with spaces\n"
  );
  expect(readFileSync(join(remote, "artifacts/args.txt"), "utf8")).not.toContain("-race");
  expect(
    readFileSync(join(remote, "artifacts/args.txt"), "utf8")
      .trim()
      .split("\n")
      .every((line) => line.includes("-p 1"))
  ).toBe(true);
  expect(readFileSync(join(remote, "artifacts/cgo.txt"), "utf8")).toBe("1\n1\n1\n1\n");
  expect(
    readFileSync(join(remote, "artifacts/args.txt"), "utf8").trim().split("\n").slice(2).join("\n")
  ).not.toContain("-run");
  expect(readFileSync(join(remote, "artifacts/command.txt"), "utf8")).toBe("value with spaces\n");
  expect(readFileSync(join(remote, "verdict.tsv"), "utf8")).toBe(
    "1\tTestFirst\tPASS\n2\tTestSecond\tPASS\n3\tcommand-3\tPASS\n4\tcommand-4\tFAIL\n5\tcommand-5\tPASS\n6\tpackage-6\tPASS\n7\tpackage-7\tFAIL\n"
  );
  expect(JSON.parse(readFileSync(join(remote, "run.json"), "utf8")).env).toEqual({
    LEGION_EXAMPLE: "value with spaces",
  });
});

test("a failed log writer produces no verdict", () => {
  const dir = scratch();
  const bin = join(dir, "bin");
  const out = join(dir, "out");
  const remote = join(dir, "remote");
  mkdirSync(bin);
  mkdirSync(remote);
  writeFileSync(join(bin, "legion-testpg"), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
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
      steps: [{ command: "true" }],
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

test("the command timeout stops its child and records failure", () => {
  const dir = scratch();
  const bin = join(dir, "bin");
  const out = join(dir, "out");
  const remote = join(dir, "remote");
  mkdirSync(bin);
  mkdirSync(remote);
  writeFileSync(join(bin, "legion-testpg"), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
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
      race: false,
      timeout: "100ms",
      steps: [
        { command: "sleep 3; true" },
        { command: "sleep 3 &" },
        {
          command: `bash -c 'trap "" TERM; echo $$ > "$LEGION_GO_JOB_ARTIFACTS/child.pid"; exec sleep 5' &`,
        },
        {
          command:
            'p=$(cat "$LEGION_GO_JOB_ARTIFACTS/child.pid"); if kill -0 "$p" 2>/dev/null && [ "$(cut -d " " -f 3 "/proc/$p/stat")" != Z ]; then kill -KILL "$p"; exit 1; fi',
        },
      ],
    })
  );
  const result = Bun.spawnSync(["bash", runner, config, out, remote, join(dir, "work")], {
    cwd: root,
    timeout: 2000,
    env: { ...process.env, PATH: `${bin}:${process.env.PATH}` },
    stdout: "pipe",
    stderr: "pipe",
  });
  expect(result.exitCode).toBe(0);
  expect(readFileSync(join(remote, "verdict.tsv"), "utf8")).toBe(
    "1\tcommand-1\tFAIL\n2\tcommand-2\tFAIL\n3\tcommand-3\tFAIL\n4\tcommand-4\tPASS\n"
  );
});

test("the race option reaches go test with cgo enabled", () => {
  const dir = scratch();
  const bin = join(dir, "bin");
  const out = join(dir, "out");
  const remote = join(dir, "remote");
  mkdirSync(bin);
  mkdirSync(remote);
  writeFileSync(join(bin, "legion-testpg"), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
  writeFileSync(
    join(bin, "go"),
    '#!/bin/sh\nprintf "%s %s\\n" "$CGO_ENABLED" "$*" > "$LEGION_GO_JOB_ARTIFACTS/args.txt"\necho "--- PASS: TestRace (0.00s)"\n',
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
    "1 -C packages/daemon test -v -count=1 -timeout 60m -race"
  );
  expect(readFileSync(join(remote, "verdict.tsv"), "utf8")).toBe("1\tTestRace\tPASS\n");
});
