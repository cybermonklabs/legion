import { expect, test } from "bun:test";
import {
  copyFileSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { dirname, join } from "node:path";
import { pathToFileURL } from "node:url";
import { goOutputSync } from "@legion/test-fixtures/go-command";
import { hostTool, requireHostTools } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { scriptFunctions } from "./script-functions";

const scratch = temporaryDirectories("daemon-go-job");
const root = join(import.meta.dir, "../../..");
const runner = join(import.meta.dir, "daemon-go-job-run.sh");
const jobScript = join(root, "scripts/e2e/daemon-go-job.sh");
const jobFunctions = scriptFunctions(jobScript);
const hostUname = hostTool("uname");
type ClientMachine = "x86_64" | "aarch64";

/** The runner as the Job runs it: tools.tar, written by daemon-go-job.sh's daemon_go_tools_tar,
 *  unpacked into `dir`/tools, so the runner sources the port reporter beside it and nothing of the
 *  checkout it runs in. Returns the unpacked runner's path. */
function stagedRunner(dir: string): string {
  const tools = join(dir, "tools");
  mkdirSync(tools, { recursive: true });
  const packed = Bun.spawnSync(
    [
      "bash",
      "-c",
      `set -euo pipefail
here=${JSON.stringify(dirname(jobScript))} root=${JSON.stringify(root)}
${jobFunctions("daemon_go_tools_tar")}
daemon_go_tools_tar "$1"
tar -xf "$1" -C "$2"`,
      "_",
      join(dir, "tools.tar"),
      tools,
    ],
    { stdout: "pipe", stderr: "pipe" }
  );
  if (packed.exitCode !== 0) throw new Error(`tools.tar: ${packed.stderr.toString()}`);
  return join(tools, "daemon-go-job-run.sh");
}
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
// The settings of that command line, name=value, in its order.
const postgresSettings = postgresCommand.stdout
  .toString()
  .trim()
  .split(" ")
  .filter((_, index, words) => index > 0 && words[index - 1] === "-c");
// CI's Postgres service as .github/workflows/ci.yaml defines it: the Job's database is held to its
// image (named as a cluster pulls it, without the :443 the runner's pull needs), its password and
// the database URL the workflow exports.
const ciWorkflow = readFileSync(join(root, ".github/workflows/ci.yaml"), "utf8");
const ciPostgres =
  /\n {6}postgres: &postgres\n(?: {8}#.*\n)* {8}image: (\S+)\n {8}env:\n {10}POSTGRES_PASSWORD: (\S+)\n/.exec(
    ciWorkflow
  );
const ciDatabaseURL = /\n {6}DISPATCH_TEST_DATABASE_URL: (\S+)\n/.exec(ciWorkflow);
if (!ciPostgres || !ciDatabaseURL) throw new Error("could not read ci.yaml's Postgres service");
const ciPostgresImage = ciPostgres[1].replace("ghcr.io:443/", "ghcr.io/");
const ciPostgresPassword = ciPostgres[2];
const ciDatabase = ciDatabaseURL[1];
// The SCRAM iterations //bazel/postgres:server's initdb stores the password verifier at: the
// default of postgres_server's scram_iterations, which the Job's sidecars are held to.
const bazelScram = /def postgres_server\([^)]*scram_iterations = (\d+)/.exec(
  readFileSync(join(root, "bazel/postgres/defs.bzl"), "utf8")
);
if (!bazelScram) throw new Error("could not read postgres_server's scram_iterations default");
const bazelScramIterations = bazelScram[1];
// CI's pg_stat server, //bazel/postgres:server_pg_stat: the service's settings, then the -c
// arguments its target adds, a later setting of a name replacing the earlier.
const pgStatTarget = /postgres_server\(\s*name = "server_pg_stat",\s*args = \[([^\]]*)\]/.exec(
  readFileSync(join(root, "bazel/postgres/BUILD.bazel"), "utf8")
);
if (!pgStatTarget) throw new Error("could not read //bazel/postgres:server_pg_stat's arguments");
const pgStatArguments = [...pgStatTarget[1].matchAll(/"([^"]*)"/g)]
  .map((match) => match[1])
  .filter((_, index) => index % 2 === 1);
const pgStatSettings = Object.entries(
  Object.fromEntries(
    [...postgresSettings, ...pgStatArguments].map((setting) => [
      setting.slice(0, setting.indexOf("=")),
      setting.slice(setting.indexOf("=") + 1),
    ])
  )
).map(([name, value]) => `${name}=${value}`);
// The databases' part of a runner's configuration, as the client writes it.
const postgresConfig = {
  postgres_settings: postgresSettings,
  postgres_pg_stat_settings: pgStatSettings,
};

/** The `inputs` hash that the fixture checkout's install-strace prints, and the digest of the
 *  prepush strace recorder that the fixture bucket keeps under it. */
const straceInputs = "a".repeat(64);
const straceDigest = "b".repeat(64);
const customTimeFlag = /--custom-time=[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z/;
const normalizedCopyCalls = (calls: string) =>
  readFileSync(calls, "utf8").replaceAll(
    new RegExp(customTimeFlag.source, "g"),
    "--custom-time=<time>"
  );
/** Where the fixture bucket keeps that recorder: one place for every project's client. */
const straceStore = `gs://example/out/builds/prepush-strace/${straceInputs}`;

/** A fixture gcloud's JSON listing of straceStore's identity file: `versions` gives each version's
 *  noncurrent_time, empty for the live one. gcloud lists the versions a replace or a delete left. */
function straceListing(...versions: string[]): string {
  const name = `out/builds/prepush-strace/${straceInputs}/install-identity.json`;
  const rows = versions.map((noncurrent, n) => ({
    name,
    generation: String(n + 4),
    ...(noncurrent ? { noncurrent_time: noncurrent } : {}),
  }));
  return `printf '%s' '${JSON.stringify(rows)}'`;
}
/** The identity file of straceStore after one replace: a version the replace left, and the live one. */
const straceListed = straceListing("2026-12-20T00:09:42+0000", "");
/** The identity file of straceStore, recording a build of straceInputs. */
const straceIdentity = `printf '%s' '${JSON.stringify({ inputs_sha256: straceInputs, binary_sha256: straceDigest })}' > "$last"`;

/** The first lines of a fixture gcloud: they answer the client's listing, read and copy of the
 *  recorder the bucket keeps in straceStore, and its read of the jj copy, which records the digest
 *  its path names, and leave every other call to the lines after them. */
const straceAnswers = `for arg; do last=$arg; done
case "$*" in
  "storage objects list ${straceStore}/install-identity.json "*) ${straceListed}; exit 0;;
  "storage cp ${straceStore}/install-identity.json "*) ${straceIdentity}; exit 0;;
  "storage cp --if-generation-match=0 ${straceStore}/strace gs://"*) exit 0;;
  *"objects describe"*"/prepush-strace"*) echo 7; exit 0;;
  *"objects describe"*"/jj/"*) for arg; do case $arg in */jj/*/jj) jjd=\${arg%/jj}; printf '7\\t%s\\n' "\${jjd##*/}";; esac; done; exit 0;;
  *"objects describe"*"value(generation,custom_fields.sha256)"*) printf '7\\t%s\\n' '${"d".repeat(64)}'; exit 0;;
esac
`;

/** The fixture checkout's packages/envoy/go.mod and go.sum. */
const fixtureEnvoyMod =
  "module example.test/envoy\n\ngo 1.24\n\nrequire github.com/nats-io/nats-server/v2 v2.15.4\n";
const fixtureEnvoySum = "github.com/nats-io/nats-server/v2 v2.15.4/go.mod h1:fixture=\n";

// A small checkout with its own origin/main makes the client's history checks independent of CI checkout depth.
// `files` are more files of its one commit, by path.
function checkout(
  dir: string,
  files: Record<string, string> = {},
  machine: ClientMachine = "x86_64"
): string {
  const repo = join(dir, "repo");
  // The fixture bucket serves x86-64 NATS, independent of the host running Bun.
  fakeUname(join(dir, "client-bin"), machine);
  const e2e = join(repo, "scripts/e2e");
  mkdirSync(join(e2e, "lib"), { recursive: true });
  mkdirSync(join(repo, "packages/daemon"), { recursive: true });
  writeFileSync(join(repo, "packages/daemon/go.mod"), "module example.test/daemon\n\ngo 1.24\n");
  // The module files the client builds the Job's nats-server from, and keys its copy by.
  mkdirSync(join(repo, "packages/envoy"), { recursive: true });
  writeFileSync(join(repo, "packages/envoy/go.mod"), fixtureEnvoyMod);
  writeFileSync(join(repo, "packages/envoy/go.sum"), fixtureEnvoySum);
  for (const file of [
    "daemon-go-job.sh",
    "daemon-go-job.yaml",
    "lib/daemon-go-job-run.sh",
    "lib/daemon-go-job-envoy.py",
    "lib/daemon-go-job-fixtures.py",
    "lib/daemon-go-job-checkout.sh",
    "lib/daemon-go-job-shared.sh",
    "lib/report-port.sh",
    "lib/daemon-go-skip-report.jq",
  ]) {
    copyFileSync(join(root, "scripts/e2e", file), join(e2e, file));
  }
  // The files the client reads from its own checkout: the manifest whose jj row it fetches and the
  // ci-tools.sh it reads that row with, CI's Postgres service command and the pg_stat server's
  // arguments.
  for (const file of [
    ".github/ci-tools.yaml",
    ".github/scripts/ci-tools.sh",
    ".github/scripts/go_name_lists.py",
    ".github/scripts/go_build_tags.py",
    ".github/scripts/postgres-service-settings.sh",
    "bazel/postgres/BUILD.bazel",
    "bazel/bazel_patterns.py",
    "packages/envoy/scripts/database-skips.sh",
  ]) {
    mkdirSync(dirname(join(repo, file)), { recursive: true });
    copyFileSync(join(root, file), join(repo, file));
  }
  // install-strace's identity, whose inputs hash names the recorder the client reads.
  mkdirSync(join(repo, ".github/actions/install-strace"), { recursive: true });
  writeFileSync(
    join(repo, ".github/actions/install-strace/install.sh"),
    `#!/bin/bash\n[ "$*" = --identity ] || exit 2\nprintf 'platform=%s\\ninputs=%s\\n' ${"c".repeat(32)} ${straceInputs}\n`
  );
  for (const [path, text] of Object.entries(files)) {
    mkdirSync(dirname(join(repo, path)), { recursive: true });
    writeFileSync(join(repo, path), text);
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

// A psql that answers as CI's servers would: each `show` from the settings of the server its URL
// names (the pg_stat server's on port 5433, the service's otherwise), unless FAKE_PG_SHOW
// (name=value words) names another value, and the identity read with PG_SUPER (default t) and an
// en_US.utf8 database.
function fakePostgres(bin: string): void {
  const [pgStatShown, serviceShown] = [pgStatSettings, postgresSettings].map((settings) =>
    settings
      .map((setting) => {
        const at = setting.indexOf("=");
        return `[${JSON.stringify(setting.slice(0, at))}]=${JSON.stringify(setting.slice(at + 1))}`;
      })
      .join(" ")
  );
  writeFileSync(
    join(bin, "psql"),
    `#!/bin/bash
case "$1" in
  *:5433/*) declare -A shown=(${pgStatShown});;
  *) declare -A shown=(${serviceShown});;
esac
for pair in \${FAKE_PG_SHOW-}; do shown[\${pair%%=*}]=\${pair#*=}; done
while [ $# -gt 0 ]; do
  if [ "$1" = -c ]; then
    case "$2" in
      "show "*) printf '%s\\n' "\${shown[\${2#show }]-}";;
      *rolsuper*) printf '%s|en_US.utf8|en_US.utf8|c\\n' "\${PG_SUPER:-t}";;
    esac
    shift
  fi
  shift
done
`,
    { mode: 0o755 }
  );
}

function validSettings(dir: string, project = "infra"): string {
  const path = join(dir, "settings.json");
  writeFileSync(
    path,
    JSON.stringify({
      bucket: "example",
      labelDomain: "example.org",
      managerKubeconfig: "/example",
      nodeSelector: { "cloud.google.com/compute-class": "spot" },
      owner: "owner",
      project,
    })
  );
  return path;
}

function clientArgs(repo: string, args: string[]): string[] {
  return ["bash", join(repo, "scripts/e2e/daemon-go-job.sh"), ...args];
}

function fakeUname(bin: string, machine: ClientMachine): void {
  if (!hostUname) throw new Error("uname is required");
  mkdirSync(bin, { recursive: true });
  writeFileSync(
    join(bin, "uname"),
    `#!/bin/sh\nif [ "$#" -eq 1 ] && [ "$1" = -m ]; then printf '%s\\n' ${machine}; else exec ${JSON.stringify(hostUname)} "$@"; fi\n`,
    { mode: 0o755 }
  );
}

function clientEnvironment(repo: string, env: Record<string, string | undefined>) {
  return {
    ...process.env,
    ...env,
    PATH: `${join(dirname(repo), "client-bin")}:${env.PATH ?? process.env.PATH}`,
  };
}

function client(
  repo: string,
  args: string[],
  env: Record<string, string | undefined> = {},
  guardSeconds?: string
) {
  const command = clientArgs(repo, args);
  const argv = guardSeconds
    ? ["timeout", "-s", "INT", "-k", "1", guardSeconds, ...command]
    : command;
  return Bun.spawnSync(argv, {
    cwd: repo,
    env: clientEnvironment(repo, env),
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
  for (const [name, said] of [
    ["LEGION_TEST_PG_DSN", "LEGION_TEST_PG_DSN"],
    ["LEGION_PREPUSH_STRACE", "LEGION_PREPUSH_STRACE"],
    ["LEGION_TEST_NATS_IMAGE_HELPER", "LEGION_TEST_NATS_IMAGE_HELPER"],
    ["LEGION_TEST_FIXTURE_EXTRA", "LEGION_TEST_FIXTURE_EXTRA"],
  ]) {
    const result = run(
      "--ref",
      "HEAD",
      "--step",
      "packages/daemon:./internal/intake:TestExample",
      "--env",
      `${name}=wrong`,
      "--out",
      "/nonexistent"
    );
    expect(result.exitCode).toBe(2);
    expect(result.stderr.toString()).toContain(said);
    expect(result.stderr.toString()).toContain("runner-owned");
  }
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
    "TestPass\tPASS\t./a\t0\nTestFail\tFAIL\t./a\t0\nTestSkip\tSKIP\t./a\t0\nTestMissing\tMISSING\tnone\t0\nTestSharedSkip\tSKIP\t./a,./b\t0\nTestSharedFail\tFAIL\t./a,./b\t0\nTestParent\tMISSING\tnone\t0\n"
  );
});

test("a step's verdicts come out whole when its names pass the 128 KiB argument limit", () => {
  const dir = scratch();
  const log = join(dir, "step.log");
  const names = Array.from(
    { length: 3200 },
    (_, index) => `TestANameListLongerThanOneArgument${String(index).padStart(5, "0")}`
  );
  const namesJSON = JSON.stringify(names);
  expect(namesJSON.length).toBeGreaterThan(128 * 1024);
  writeFileSync(
    log,
    `${names.map((Test) => JSON.stringify({ Action: "pass", Package: "example.test/fixture/a", Test })).join("\n")}\n`
  );
  const namesFile = join(dir, "names.json");
  writeFileSync(namesFile, namesJSON);
  // The names are read inside bash, as the runner holds them, since as an argument of bash they
  // would meet the same limit before the runner did.
  const result = Bun.spawnSync(
    [
      "bash",
      "-c",
      'source "$1"; daemon_go_results "$2" "$(cat "$3")" "$4"',
      "_",
      runner,
      log,
      namesFile,
      "example.test/fixture",
    ],
    { stdout: "pipe", stderr: "pipe" }
  );
  expect(result.stderr.toString()).toBe("");
  expect(result.exitCode).toBe(0);
  expect(result.stdout.toString()).toBe(names.map((name) => `${name}\tPASS\t./a\t0\n`).join(""));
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
  const events = join(dir, "events.jsonl");
  writeFileSync(
    events,
    goOutputSync(["test", "-json", "-count=1", "./a", "./b"], {
      cwd: dir,
      env: { ...process.env, GOWORK: "off" },
    })
  );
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
    "TestShared\tSKIP\t./a,./b\t0\nTestNeverRan\tMISSING\tnone\t0\nTestOnlyA\tPASS\t./a\t0\n"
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

test("an unpushed ref reaches an offline checkout from the client's packs", () => {
  const dir = scratch();
  const repo = checkout(dir);
  const [, base, main] = mainHistory(repo);
  fixtureGit(repo, ["checkout", "-q", "-b", "work", base]);
  writeFileSync(join(repo, "feature.txt"), "unpushed\n");
  fixtureGit(repo, ["add", "feature.txt"]);
  fixtureGit(repo, ["commit", "-qm", "unpushed"]);
  const ref = fixtureGit(repo, ["rev-parse", "HEAD"]);
  const packs = packClient(dir, repo, ref);
  const { pod, config, ...ran } = podCheckout(dir, ref, main, packs);
  expect(ran).toMatchObject({ code: 0 });
  expectCheckout(repo, pod, config, ref, main, base);
  expect(readFileSync(join(pod, "feature.txt"), "utf8")).toBe("unpushed\n");
  expect(readFileSync(join(pod, "lines.txt"), "utf8")).toBe("v2\n");
  expect(existsSync(join(pod, "other.txt"))).toBe(false);
});

/** The environment a fixture's git runs in: versionControlEnvironment's, on a home of its own,
 *  without this process's GIT_ names, and with `config` as the global configuration if given. */
function gitEnvironment(config?: string): Record<string, string | undefined> {
  const env = Object.fromEntries(
    Object.entries(process.env).filter(([key]) => !key.startsWith("GIT_"))
  );
  return {
    ...env,
    ...versionControlEnvironment(scratch()),
    ...(config ? { GIT_CONFIG_GLOBAL: config } : {}),
  };
}

/** Runs git in `cwd` with the fixture's identity in gitEnvironment(config). */
function gitIn(cwd: string, args: string[], config?: string) {
  return Bun.spawnSync(
    ["git", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.com", ...args],
    { cwd, env: gitEnvironment(config), stdout: "pipe", stderr: "pipe" }
  );
}

/** gitIn's output without its last line break; a failed git fails the test. */
function fixtureGit(cwd: string, args: string[], config?: string): string {
  const result = gitIn(cwd, args, config);
  if (result.exitCode !== 0) throw new Error(`git ${args.join(" ")}: ${result.stderr.toString()}`);
  return result.stdout.toString().trim();
}

/** Main moves on in the fixture checkout, one commit at a time: lines.txt at v1, lines.txt at
 *  v2, then other.txt. main and origin/main name the last; the three commits are returned. */
function mainHistory(repo: string): string[] {
  const commits: string[] = [];
  for (const [path, body] of [
    ["lines.txt", "v1\n"],
    ["lines.txt", "v2\n"],
    ["other.txt", "main moved\n"],
  ] as const) {
    writeFileSync(join(repo, path), body);
    fixtureGit(repo, ["add", path]);
    fixtureGit(repo, ["commit", "-qm", `${path} ${body.trim()}`]);
    commits.push(fixtureGit(repo, ["rev-parse", "HEAD"]));
  }
  fixtureGit(repo, ["update-ref", "refs/remotes/origin/main", "HEAD"]);
  return commits;
}

/** Runs the client until its source-pack upload, retaining both packs in a fixture bucket. */
function packClient(dir: string, repo: string, ref: string, run = "first") {
  const bin = join(dir, "bin");
  mkdirSync(bin, { recursive: true });
  const snapshot = join(dir, "snapshot.pack");
  const source = join(dir, `source-${run}.pack`);
  const calls = join(dir, "snapshot-uploads");
  const updates = join(dir, `snapshot-updates-${run}`);
  const packCalls = join(dir, "pack-calls");
  const git = Bun.which("git");
  if (!git) throw new Error("git is required");
  writeFileSync(
    join(bin, "git"),
    `#!/bin/bash
case "$*" in *pack-objects*) echo pack >> "$PACK_CALLS";; esac
exec ${JSON.stringify(git)} "$@"
`,
    { mode: 0o755 }
  );
  writeFileSync(
    join(bin, "gcloud"),
    `#!/bin/bash
case "$*" in
  *"objects describe"*"/legion-snapshot/"*)
    [ -f "$SNAPSHOT_COPY" ] || exit 1
    printf '7\\t%s\\n' "$(sha256sum "$SNAPSHOT_COPY" | cut -d ' ' -f1)"
    exit 0;;
  *"storage cp"*"/legion-snapshot/"*)
    [[ $# -eq 6 || ( $# -eq 7 && $5 = --custom-time=* ) ]] || exit 2
    cp "\${@: -2:1}" "$SNAPSHOT_COPY" || exit 2
    echo "$*" >> "$SNAPSHOT_CALLS"
    exit 0;;
  *"objects update"*"/legion-snapshot/"*)
    echo "$*" >> "$SNAPSHOT_UPDATES"
    exit 0;;
  *"storage cp"*"/legion.pack"*)
    cp "$4" "$SOURCE_COPY"
    exit 1;;
esac
${straceAnswers}
`,
    { mode: 0o755 }
  );
  const result = client(
    repo,
    [
      "--ref",
      ref,
      "--step",
      "packages/daemon:./internal/intake:TestExample",
      "--session",
      "abc",
      "--session-title",
      "fixture",
      "--out",
      join(dir, `out-${run}`),
    ],
    {
      LEGION_BUILD_JOB_SETTINGS: validSettings(dir),
      SNAPSHOT_COPY: snapshot,
      SOURCE_COPY: source,
      SNAPSHOT_CALLS: calls,
      SNAPSHOT_UPDATES: updates,
      PACK_CALLS: packCalls,
      PATH: `${bin}:${process.env.PATH}`,
    }
  );
  expect({ code: result.exitCode, stderr: result.stderr.toString() }).toMatchObject({ code: 3 });
  expect(existsSync(snapshot)).toBe(true);
  expect(existsSync(source)).toBe(true);
  return { snapshot, source, calls, updates, packCalls };
}

/** Runs the staged checkout with an unreachable origin unless a fixture origin is supplied. */
function podCheckout(
  dir: string,
  ref: string,
  main: string,
  packs: { snapshot: string; source: string },
  origin = join(dir, "missing-origin")
) {
  const config = join(dir, "pod.gitconfig");
  writeFileSync(
    config,
    `[url "file://${origin}"]\n\tinsteadOf = https://github.com/cybermonklabs/legion\n`
  );
  const pod = join(dir, "pod");
  const result = Bun.spawnSync(
    [
      "bash",
      join(dirname(stagedRunner(dir)), "daemon-go-job-checkout.sh"),
      pod,
      ref,
      main,
      packs.snapshot,
      packs.source,
    ],
    { env: gitEnvironment(config), stdout: "pipe", stderr: "pipe" }
  );
  return { pod, config, code: result.exitCode, stderr: result.stderr.toString() };
}

function expectCheckout(
  repo: string,
  pod: string,
  config: string,
  ref: string,
  main: string,
  base: string
) {
  expect(fixtureGit(pod, ["rev-parse", "HEAD"], config)).toBe(ref);
  expect(fixtureGit(pod, ["rev-parse", "refs/remotes/origin/main"], config)).toBe(main);
  expect(fixtureGit(pod, ["rev-list", "--count", "HEAD"], config)).toBe(
    fixtureGit(repo, ["rev-list", "--count", ref])
  );
  expect(fixtureGit(pod, ["merge-base", "HEAD", "refs/remotes/origin/main"], config)).toBe(base);
}

test("the Job checks out a main commit offline with its full history", () => {
  const dir = scratch();
  const repo = checkout(dir);
  const [, ref, main] = mainHistory(repo);
  const packs = packClient(dir, repo, ref);
  const { pod, config, ...ran } = podCheckout(dir, ref, main, packs);
  expect(ran).toMatchObject({ code: 0 });
  expectCheckout(repo, pod, config, ref, main, ref);
  expect(readFileSync(join(pod, "lines.txt"), "utf8")).toBe("v2\n");
  expect(existsSync(join(pod, "other.txt"))).toBe(false);
});

test("the shared snapshot holds anchor history rather than repeating it in the run pack", () => {
  const dir = scratch();
  const repo = checkout(dir);
  const [old, , ref] = mainHistory(repo);
  const packs = packClient(dir, repo, ref);
  fixtureGit(repo, ["index-pack", packs.snapshot]);
  fixtureGit(repo, ["index-pack", packs.source]);
  const snapshotObjects = fixtureGit(repo, [
    "verify-pack",
    "-v",
    packs.snapshot.replace(/\.pack$/, ".idx"),
  ]);
  const sourceObjects = fixtureGit(repo, [
    "verify-pack",
    "-v",
    packs.source.replace(/\.pack$/, ".idx"),
  ]);
  expect(snapshotObjects).toContain(`${old} commit `);
  expect(snapshotObjects).toContain(`${ref} commit `);
  expect(sourceObjects).not.toContain(`${old} commit `);
  expect(sourceObjects).not.toContain(`${ref} commit `);
});

test("the Job lazily fetches an older commit's file from its origin", () => {
  const dir = scratch();
  const repo = checkout(dir);
  const [old, , ref] = mainHistory(repo);
  fixtureGit(repo, ["config", "uploadpack.allowFilter", "true"]);
  fixtureGit(repo, ["config", "uploadpack.allowAnySHA1InWant", "true"]);
  const oldBlob = fixtureGit(repo, ["rev-parse", `${old}:lines.txt`]);
  const packs = packClient(dir, repo, ref);
  const { pod, config, ...ran } = podCheckout(dir, ref, ref, packs, repo);
  expect(ran).toMatchObject({ code: 0 });
  const before = fixtureGit(
    pod,
    ["cat-file", "--batch-all-objects", "--batch-check=%(objectname)"],
    config
  );
  expect(before.split("\n")).not.toContain(oldBlob);
  expect(fixtureGit(pod, ["show", `${old}:lines.txt`], config)).toBe("v1");
  const after = fixtureGit(
    pod,
    ["cat-file", "--batch-all-objects", "--batch-check=%(objectname)"],
    config
  );
  expect(after.split("\n")).toContain(oldBlob);
});

test("the Job refuses a ref absent from its packs without fetching it", () => {
  const dir = scratch();
  const repo = checkout(dir);
  const [, , main] = mainHistory(repo);
  fixtureGit(repo, ["config", "uploadpack.allowFilter", "true"]);
  fixtureGit(repo, ["config", "uploadpack.allowAnySHA1InWant", "true"]);
  const packs = packClient(dir, repo, main);
  writeFileSync(join(repo, "not-packed.txt"), "not packed\n");
  fixtureGit(repo, ["add", "not-packed.txt"]);
  fixtureGit(repo, ["commit", "-qm", "not packed"]);
  const other = fixtureGit(repo, ["rev-parse", "HEAD"]);
  const { pod, config, code, stderr } = podCheckout(dir, other, main, packs, repo);
  expect(code).not.toBe(0);
  expect(stderr).toContain(other);
  expect(existsSync(join(pod, "not-packed.txt"))).toBe(false);
  const held = fixtureGit(
    pod,
    ["cat-file", "--batch-all-objects", "--batch-check=%(objectname)"],
    config
  );
  expect(held.split("\n")).not.toContain(other);
  const fetched = gitIn(pod, ["fetch", "origin", other], config);
  expect({ code: fetched.exitCode, stderr: fetched.stderr.toString() }).toMatchObject({ code: 0 });
  expect(fixtureGit(pod, ["cat-file", "-t", other], config)).toBe("commit");
});

test("an unpushed ref that restores an older file reaches the Job's checkout whole", () => {
  const dir = scratch();
  const repo = checkout(dir);
  const [, second, main] = mainHistory(repo);
  fixtureGit(repo, ["checkout", "-q", "-b", "work", second]);
  writeFileSync(join(repo, "lines.txt"), "v1\n");
  fixtureGit(repo, ["commit", "-qam", "restore lines.txt"]);
  fixtureGit(repo, ["merge", "-q", "--no-edit", main]);
  const ref = fixtureGit(repo, ["rev-parse", "HEAD"]);
  const packs = packClient(dir, repo, ref);
  const { pod, config, ...ran } = podCheckout(dir, ref, main, packs);
  expect(ran).toMatchObject({ code: 0 });
  expectCheckout(repo, pod, config, ref, main, main);
  expect(readFileSync(join(pod, "lines.txt"), "utf8")).toBe("v1\n");
  expect(readFileSync(join(pod, "other.txt"), "utf8")).toBe("main moved\n");
});

test("the client builds an absent snapshot once and reuses the shared copy", () => {
  const dir = scratch();
  const repo = checkout(dir);
  const ref = fixtureGit(repo, ["rev-parse", "HEAD"]);
  const first = packClient(dir, repo, ref);
  const sha = new Bun.CryptoHasher("sha256").update(readFileSync(first.snapshot)).digest("hex");
  const uploads = readFileSync(first.calls, "utf8");
  expect(uploads.trim().split("\n")).toHaveLength(1);
  expect(uploads.replace(customTimeFlag, "--custom-time=<time>")).toContain(
    `storage cp --if-generation-match=0 --custom-metadata=sha256=${sha} --custom-time=<time> `
  );
  expect(uploads).toContain(`/legion-snapshot/${ref}.trees.pack`);
  expect(readFileSync(first.packCalls, "utf8").trim().split("\n")).toHaveLength(2);
  const second = packClient(dir, repo, ref, "second");
  expect(readFileSync(second.calls, "utf8")).toBe(uploads);
  expect(readFileSync(second.updates, "utf8").replace(customTimeFlag, "--custom-time=<time>")).toBe(
    `storage objects update gs://example/out/builds/infra/legion-snapshot/${ref}.trees.pack --custom-time=<time> --if-generation-match=7\n`
  );
  expect(readFileSync(second.packCalls, "utf8").trim().split("\n")).toHaveLength(3);
  const { pod, config, ...ran } = podCheckout(dir, ref, ref, second);
  expect(ran).toMatchObject({ code: 0 });
  expectCheckout(repo, pod, config, ref, ref, ref);
});

/** A commit of `path` = `body` in `repo` committed at `date`, which fixtureGit cannot set: its
 *  environment drops every GIT_ name. Returns the commit. */
function commitAt(repo: string, path: string, body: string, date: string): string {
  writeFileSync(join(repo, path), body);
  fixtureGit(repo, ["add", path]);
  const result = Bun.spawnSync(
    [
      "git",
      "-c",
      "user.name=Fixture",
      "-c",
      "user.email=fixture@example.com",
      "commit",
      "-qm",
      `${path} ${body.trim()}`,
    ],
    {
      cwd: repo,
      env: { ...gitEnvironment(), GIT_AUTHOR_DATE: date, GIT_COMMITTER_DATE: date },
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  if (result.exitCode !== 0) throw new Error(`git commit: ${result.stderr.toString()}`);
  return fixtureGit(repo, ["rev-parse", "HEAD"]);
}

test("a failed walk of the anchor's files uploads no snapshot", () => {
  const dir = scratch();
  const repo = checkout(dir);
  const [, , main] = mainHistory(repo);
  const bin = join(dir, "bin");
  mkdirSync(bin);
  const git = Bun.which("git");
  if (!git) throw new Error("git is required");
  // The first walk of a commit's whole tree is the snapshot's; it dies as a lazy fetch that fails
  // partway through would, after printing part of its list.
  writeFileSync(
    join(bin, "git"),
    `#!/bin/bash
case "$*" in
  *"rev-list --objects --no-walk "*)
    if [ ! -e "$FAILED_ONCE" ]; then
      : > "$FAILED_ONCE"
      ${JSON.stringify(git)} "$@" | head -n 2
      echo "fatal: could not fetch from promisor remote" >&2
      exit 128
    fi;;
esac
exec ${JSON.stringify(git)} "$@"
`,
    { mode: 0o755 }
  );
  const calls = join(dir, "calls");
  writeFileSync(
    join(bin, "gcloud"),
    `#!/bin/bash
printf '%s\\n' "$*" >> "$CALLS"
case "$*" in
  *"objects describe"*"/nats-server/"*) printf '7\\t%s\\n' ${"c".repeat(64)}; exit 0;;
  *"objects describe"*"/legion-snapshot/"*) exit 1;;
  *"storage cp"*"/legion-snapshot/"*) exit 0;;
esac
${straceAnswers}
exit 1
`,
    { mode: 0o755 }
  );
  const result = client(
    repo,
    [
      "--ref",
      main,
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
      LEGION_BUILD_JOB_SETTINGS: validSettings(dir),
      CALLS: calls,
      FAILED_ONCE: join(dir, "failed-once"),
      PATH: `${bin}:${process.env.PATH}`,
    }
  );
  expect(existsSync(join(dir, "failed-once"))).toBe(true);
  expect(result.exitCode).toBe(2);
  expect(result.stderr.toString()).toContain("no snapshot of");
  const uploads = readFileSync(calls, "utf8")
    .split("\n")
    .filter((line) => line.includes("storage cp") && line.includes("/legion-snapshot/"));
  expect(uploads).toEqual([]);
});

test("two refs whose merge bases share a six-hour window share one snapshot", () => {
  const dir = scratch();
  const repo = checkout(dir);
  // The anchor of both is the commit before 12:00Z: each later commit is in the window that opens then.
  const anchor = commitAt(repo, "lines.txt", "v1\n", "2026-12-20T11:30:00Z");
  const first = commitAt(repo, "lines.txt", "v2\n", "2026-12-20T13:00:00Z");
  const second = commitAt(repo, "other.txt", "main moved\n", "2026-12-20T14:00:00Z");
  fixtureGit(repo, ["update-ref", "refs/remotes/origin/main", "HEAD"]);
  const one = packClient(dir, repo, first, "first");
  const uploads = readFileSync(one.calls, "utf8");
  expect(uploads.trim().split("\n")).toHaveLength(1);
  expect(uploads).toContain(`/legion-snapshot/${anchor}.trees.pack`);
  const two = packClient(dir, repo, second, "second");
  expect(readFileSync(two.calls, "utf8")).toBe(uploads);
  for (const [ref, packs] of [
    [first, one],
    [second, two],
  ] as const) {
    rmSync(join(dir, "pod"), { recursive: true, force: true });
    const { pod, config, ...ran } = podCheckout(dir, ref, second, packs);
    expect(ran).toMatchObject({ code: 0 });
    expectCheckout(repo, pod, config, ref, second, ref);
  }
});

test("a history walk limited to a path reads no object from GitHub", () => {
  const dir = scratch();
  const repo = checkout(dir);
  const [v1, v2, main] = mainHistory(repo);
  const packs = packClient(dir, repo, main);
  const { pod, config, ...ran } = podCheckout(dir, main, main, packs);
  expect(ran).toMatchObject({ code: 0 });
  const walked = Bun.spawnSync(
    ["git", "rev-list", "--first-parent", "refs/remotes/origin/main", "--", "lines.txt"],
    {
      cwd: pod,
      env: { ...gitEnvironment(config), GIT_NO_LAZY_FETCH: "1" },
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  expect({ code: walked.exitCode, stderr: walked.stderr.toString() }).toEqual({
    code: 0,
    stderr: "",
  });
  expect(walked.stdout.toString().trim().split("\n")).toEqual([v2, v1]);
});

/** The client's arguments for one step of packages/daemon with NATS on, its output at `out`. */
function natsClientArgs(out: string): string[] {
  return [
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
  ];
}

/** Runs the client of `repo` with NATS on, in a directory of its own under `dir`, up to its read of
 *  the nats-server copy, which the fixture bucket holds, and stops it where the run pack's upload
 *  fails. Its go is natsBuild's, with `release` as the Go release `go env GOVERSION` names, and the
 *  caller's GOWORK is auto. Returns the key in the copy's object name, the configuration the run
 *  wrote, and the directory natsBuild keeps its record in. */
function natsCopyRun(dir: string, repo: string, release: string) {
  const run = join(
    dir,
    `copy-run-${readdirSync(dir).filter((name) => name.startsWith("copy-run-")).length}`
  );
  const bin = join(run, "bin");
  mkdirSync(bin, { recursive: true });
  writeFileSync(
    join(bin, "go"),
    `#!/bin/bash\n${natsBuild(run, { version: "v2.15.4" })}\necho "the stand-in answers no go $*" >&2\nexit 2\n`,
    { mode: 0o755 }
  );
  writeFileSync(
    join(bin, "gcloud"),
    `#!/bin/bash
printf '%s\\n' "$*" >> "$CALLS"
case "$*" in
  *"objects describe"*"/nats-server/"*|*"objects describe"*"/legion-snapshot/"*) printf '7\\t%s\\n' ${"c".repeat(64)}; exit 0;;
  *"storage cp"*"/legion.pack"*) exit 1;;
esac
${straceAnswers}
`,
    { mode: 0o755 }
  );
  const calls = join(run, "calls");
  const result = client(repo, natsClientArgs(join(run, "out")), {
    LEGION_BUILD_JOB_SETTINGS: validSettings(dir),
    CALLS: calls,
    GO_RELEASE: release,
    GOWORK: "auto",
    PATH: `${bin}:${process.env.PATH}`,
  });
  if (result.exitCode !== 3) {
    throw new Error(
      `the client ended ${result.exitCode}, not at the run pack's upload:\n${result.stderr}`
    );
  }
  const read = readFileSync(calls, "utf8")
    .split("\n")
    .filter((line) => line.includes("/nats-server/"));
  const key =
    read.length === 1
      ? /objects describe gs:\/\/\S+\/nats-server\/([0-9a-f]{64})\/nats-server /.exec(read[0])?.[1]
      : undefined;
  if (!key) throw new Error(`the client read no one nats-server copy:\n${read.join("\n")}`);
  // The copy is fixed, as every shared executable is: no Custom-Time, which only the snapshot and
  // the module cache renew.
  if (read.some((line) => line.includes("--custom-time"))) {
    throw new Error(`the client set a Custom-Time on the nats-server copy:\n${read.join("\n")}`);
  }
  return {
    key,
    config: JSON.parse(readFileSync(join(run, "out/config.json"), "utf8")),
    record: join(run, "nats-build"),
  };
}

/** Runs `measure` with the first `from` in `file` replaced by `to`, and puts the file back after. */
function withEdit<T>(file: string, from: string, to: string, measure: () => T): T {
  const text = readFileSync(file, "utf8");
  if (!text.includes(from)) throw new Error(`${file} holds no ${JSON.stringify(from)}`);
  writeFileSync(file, text.replace(from, to));
  try {
    return measure();
  } finally {
    writeFileSync(file, text);
  }
}

/** Runs `measure` at a commit of `repo` whose `path` holds `body`, then commits `path` as it was. */
function withCommitted<T>(repo: string, path: string, body: string, measure: () => T): T {
  const text = readFileSync(join(repo, path), "utf8");
  const commit = (content: string, message: string) => {
    writeFileSync(join(repo, path), content);
    fixtureGit(repo, ["add", path]);
    fixtureGit(repo, ["commit", "-qm", message]);
  };
  commit(body, `${path} moved`);
  try {
    return measure();
  } finally {
    commit(text, `${path} back`);
  }
}

// Each thing that shapes the client's build of the Job's nats-server is in the copy's key: the text
// of the client's daemon_go_nats_copy and of the runner's daemon_go_nats_build, the Go release that
// build selects, and the tested tree's packages/envoy go.mod and go.sum. A change to any of them
// names another copy. A run that changes none of them names the same copy, and so does one that
// changes go.mod only in the working tree, which the Job does not test.
test("the key of the client's nats-server copy moves with each thing that shapes the copy's build, and with nothing else", () => {
  const dir = scratch();
  const repo = checkout(dir);
  const runner = join(repo, "scripts/e2e/lib/daemon-go-job-run.sh");
  const wrapper = join(repo, "scripts/e2e/daemon-go-job.sh");
  const keyAt = (release = "go1.27.3") => natsCopyRun(dir, repo, release).key;
  const first = natsCopyRun(dir, repo, "go1.27.3");
  const keys = {
    "the Go release": keyAt("go1.27.4"),
    "daemon_go_nats_build's text": withEdit(
      runner,
      "daemon_go_nats_build() {\n",
      "daemon_go_nats_build() {\n  : another build\n",
      () => keyAt()
    ),
    "daemon_go_nats_copy's text": withEdit(
      wrapper,
      "daemon_go_nats_copy() {\n",
      "daemon_go_nats_copy() {\n  : another wrapper\n",
      () => keyAt()
    ),
    "the tested go.mod": withCommitted(
      repo,
      "packages/envoy/go.mod",
      `${fixtureEnvoyMod}require example.test/other v1.0.0\n`,
      () => keyAt()
    ),
    "the tested go.sum": withCommitted(
      repo,
      "packages/envoy/go.sum",
      `${fixtureEnvoySum}example.test/other v1.0.0/go.mod h1:other=\n`,
      () => keyAt()
    ),
    "go.mod in the working tree alone": withEdit(
      join(repo, "packages/envoy/go.mod"),
      fixtureEnvoyMod,
      `${fixtureEnvoyMod}// not committed\n`,
      () => keyAt()
    ),
    nothing: keyAt(),
  };
  expect(
    Object.fromEntries(Object.entries(keys).map(([what, key]) => [what, key === first.key]))
  ).toEqual({
    "the Go release": false,
    "daemon_go_nats_build's text": false,
    "daemon_go_nats_copy's text": false,
    "the tested go.mod": false,
    "the tested go.sum": false,
    "go.mod in the working tree alone": true,
    nothing: true,
  });
  // The run names the copy it read in the Job's configuration and builds none. It reads the Go
  // release where the build selects it: in the tested tree's packages/envoy, with no workspace.
  expect(first.config.nats_server).toEqual({
    object: expect.stringMatching(new RegExp(`/nats-server/${first.key}/nats-server$`)),
    generation: "7",
    sha256: "c".repeat(64),
  });
  expect(existsSync(join(first.record, "args"))).toBe(false);
  const releaseReads = join(first.record, "release-reads");
  expect(existsSync(releaseReads) ? readFileSync(releaseReads, "utf8") : "").toMatch(
    /^\/\S+\/nats-tree\/packages\/envoy GOWORK=off\n$/
  );
}, 120_000);

/** Lines that make the go stand-in fail one call before natsBuild answers it: the build, or the
 *  read of the Go release the build selects. */
const goFails = {
  build: `if [ "$1" = -C ] && [ "$3" = build ]; then echo 'go: the fixture build fails' >&2; exit 1; fi\n`,
  release: `if [ "$1" = -C ] && [ "$3" = env ] && [ "$4" = GOVERSION ]; then echo 'go: the fixture names no Go release' >&2; exit 1; fi\n`,
};

/** Runs the client with NATS on where the bucket holds no copy of the nats-server: its go is
 *  natsBuild's, which keeps its record in `dir`/nats-build, and fails the call `fails` names;
 *  gcloud records each call in CALLS, answers the first read of the copy as absent and a read
 *  after an upload with the uploaded file's digest, keeps the uploaded file, and fails the run
 *  pack's upload, so the run ends once config.json is written. The caller's CGO_ENABLED, GOWORK
 *  and GOFLAGS are other values than the build's, so the build's own show in what it records. */
function runNatsBuildClient(fails?: keyof typeof goFails) {
  const dir = scratch();
  const repo = checkout(dir);
  const bin = join(dir, "bin");
  mkdirSync(bin);
  const calls = join(dir, "calls");
  const uploaded = join(dir, "uploaded-nats-server");
  writeFileSync(
    join(bin, "go"),
    `#!/bin/bash\n${fails ? goFails[fails] : ""}${natsBuild(dir, { version: "v2.15.4" })}\necho "the stand-in answers no go $*" >&2\nexit 2\n`,
    { mode: 0o755 }
  );
  writeFileSync(
    join(bin, "gcloud"),
    `#!/bin/bash
printf '%s\\n' "$*" >> "$CALLS"
case "$*" in
  *"objects describe"*"/nats-server/"*)
    [ -f "$UPLOADED" ] || exit 1
    printf '7\\t%s\\n' "$(sha256sum "$UPLOADED" | cut -d ' ' -f1)"; exit 0;;
  *"storage cp"*"/nats-server/"*) cp "$5" "$UPLOADED"; exit 0;;
  *"objects describe"*"/legion-snapshot/"*) printf '7\\t%s\\n' ${"c".repeat(64)}; exit 0;;
  *"storage cp"*"/legion.pack"*) exit 1;;
esac
${straceAnswers}
`,
    { mode: 0o755 }
  );
  const result = client(repo, natsClientArgs(join(dir, "out")), {
    LEGION_BUILD_JOB_SETTINGS: validSettings(dir),
    CALLS: calls,
    UPLOADED: uploaded,
    CGO_ENABLED: "1",
    GOWORK: "auto",
    GOFLAGS: "-mod=readonly",
    PATH: `${bin}:${process.env.PATH}`,
  });
  return { dir, result, calls, record: join(dir, "nats-build"), uploaded };
}

test("the client builds the nats-server the tested tree's packages/envoy/go.mod names where the bucket holds no copy, with no cgo, and uploads it under its key", () => {
  const { dir, result, calls, record, uploaded } = runNatsBuildClient();
  expect({ code: result.exitCode, stderr: result.stderr.toString() }).toMatchObject({ code: 3 });
  expect(readFileSync(join(record, "env"), "utf8")).toBe(
    "CGO_ENABLED=0 GOWORK=off GOFLAGS=-mod=mod\n"
  );
  expect(readFileSync(join(record, "go.mod"), "utf8")).toBe(fixtureEnvoyMod);
  const digest = new Bun.CryptoHasher("sha256").update(readFileSync(uploaded)).digest("hex");
  const made = readFileSync(calls, "utf8").split("\n");
  const uploads = made.filter(
    (line) => line.includes("storage cp") && line.includes("/nats-server/")
  );
  expect(uploads).toHaveLength(1);
  expect(uploads[0]).toContain(`--if-generation-match=0 --custom-metadata=sha256=${digest} `);
  const object = uploads[0].split(" ").at(-1) ?? "";
  expect(object).toMatch(/\/nats-server\/[0-9a-f]{64}\/nats-server$/);
  // The two reads of the copy, before the build and after the upload, name the object it uploaded.
  const read = made.filter(
    (line) => line.includes("objects describe") && line.includes("/nats-server/")
  );
  expect(read).toHaveLength(2);
  expect(read.every((line) => line.includes(`${object} `))).toBe(true);
  const config = JSON.parse(readFileSync(join(dir, "out/config.json"), "utf8"));
  expect(config.nats_server).toEqual({ object, generation: "7", sha256: digest });
  expect(result.stderr.toString()).toContain(
    "nats-server: v2.15.4, built from packages/envoy/go.mod: github.com/nats-io/nats-server/v2 v2.15.4\n"
  );
});

test("the client refuses with exit 2 where the nats-server the tested tree's packages/envoy/go.mod names does not build, and uploads no copy", () => {
  const { dir, result, calls } = runNatsBuildClient("build");
  expect(result.exitCode).toBe(2);
  const stderr = result.stderr.toString();
  expect(stderr).toContain("go: the fixture build fails\n");
  expect(stderr).toContain(
    "the nats-server packages/envoy/go.mod names could not be built (above)\n"
  );
  expect(stderr).toContain("no copy of nats-server at gs://");
  const made = readFileSync(calls, "utf8");
  expect(made).not.toContain("--custom-metadata");
  expect(made).not.toContain("/legion.pack");
  expect(existsSync(join(dir, "out/config.json"))).toBe(false);
});

// The copy's key holds the Go release the build selects, so a client that cannot read that release
// names no copy: it stops before it reads, builds or uploads one.
test("the client refuses with exit 2 where go cannot name the Go release that builds the nats-server, before it reads, builds or uploads a copy", () => {
  const { dir, result, calls, record } = runNatsBuildClient("release");
  expect(result.exitCode).toBe(2);
  const stderr = result.stderr.toString();
  expect(stderr).toContain("go: the fixture names no Go release\n");
  expect(stderr).toContain(
    "go could not name the Go release that builds nats-server from the tested tree's packages/envoy/go.mod (go's error is above)"
  );
  expect(existsSync(calls) ? readFileSync(calls, "utf8") : "").not.toContain("/nats-server/");
  expect(existsSync(join(record, "args"))).toBe(false);
  expect(existsSync(join(dir, "out/config.json"))).toBe(false);
});

/** The digest the `jj` row of the manifest text pins: the jj binary's own sha256. */
function jjDigest(manifest: string): string {
  const row = /\n {2}- name: jj\n(?: {4}.*\n)*? {4}digest: ([0-9a-f]{64})\n/.exec(manifest);
  if (!row) throw new Error("the manifest has no jj row with a digest");
  return row[1];
}

/** A client run of the fixture checkout's HEAD whose gcloud records its calls in `calls`, answers
 *  with `answers` first, and refuses the run pack's upload, so the run stops after config.json. */
function jjClient(dir: string, repo: string, calls: string, answers = "") {
  const bin = join(dir, "bin");
  mkdirSync(bin);
  writeFileSync(
    join(bin, "gcloud"),
    `#!/bin/bash
printf '%s\\n' "$*" >> "$CALLS"
${answers}
case "$*" in *"storage cp"*"/legion.pack"*) exit 1;; esac
${straceAnswers}
`,
    { mode: 0o755 }
  );
  return client(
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
      LEGION_BUILD_JOB_SETTINGS: validSettings(dir),
      CALLS: calls,
      PATH: `${bin}:${process.env.PATH}`,
    }
  );
}

// The jj a test of the pinned jj runs (fixturegit.PinnedJJ) is the one the tested tree pins, which
// can differ from the client checkout's own: here the checkout's working copy pins another digest.
test("the client names in the Job's configuration the jj copy of the digest the tested tree pins", () => {
  const dir = scratch();
  const repo = checkout(dir);
  const manifest = join(repo, ".github/ci-tools.yaml");
  const text = readFileSync(manifest, "utf8");
  const pinned = jjDigest(text);
  const other = "e".repeat(64);
  writeFileSync(manifest, text.replace(`    digest: ${pinned}\n`, `    digest: ${other}\n`));
  expect(jjDigest(readFileSync(manifest, "utf8"))).toBe(other);
  const calls = join(dir, "calls");
  const result = jjClient(dir, repo, calls);
  expect({ code: result.exitCode, stderr: result.stderr.toString() }).toMatchObject({ code: 3 });
  const described = readFileSync(calls, "utf8")
    .split("\n")
    .filter((line) => line.includes("/jj/"));
  expect(described).toEqual([
    `storage objects describe gs://example/out/builds/infra/jj/${pinned}/jj --format=value(generation,custom_fields.sha256)`,
  ]);
  const config = JSON.parse(readFileSync(join(dir, "out/config.json"), "utf8"));
  expect(config.jj).toEqual({
    object: `gs://example/out/builds/infra/jj/${pinned}/jj`,
    generation: "7",
    sha256: pinned,
  });
});

test("the client refuses before any upload where the bucket's jj copy records another digest than the pin", () => {
  const dir = scratch();
  const repo = checkout(dir);
  const pinned = jjDigest(readFileSync(join(repo, ".github/ci-tools.yaml"), "utf8"));
  const calls = join(dir, "calls");
  const result = jjClient(
    dir,
    repo,
    calls,
    `case "$*" in *"objects describe"*"/jj/"*) printf '7\\t%s\\n' ${"f".repeat(64)}; exit 0;; esac`
  );
  expect(result.exitCode).toBe(2);
  expect(result.stderr.toString()).toContain(
    `records sha256 ${"f".repeat(64)}, not ${pinned}, the jj binary the tested tree pins`
  );
  expect(readFileSync(calls, "utf8")).not.toContain("/legion.pack");
  expect(existsSync(join(dir, "out/config.json"))).toBe(false);
});

test("the client refuses an aarch64 NATS run before it builds or stages NATS", () => {
  const dir = scratch();
  const repo = checkout(dir, {}, "aarch64");
  const bin = join(dir, "bin");
  const calls = join(dir, "calls");
  const out = join(dir, "out");
  mkdirSync(bin);
  writeFileSync(
    join(bin, "gcloud"),
    `#!/bin/bash
printf '%s\\n' "$*" >> "$CALLS"
case "$*" in *"/nats-server/"*) exit 1;; esac
${straceAnswers}
exit 1
`,
    { mode: 0o755 }
  );
  writeFileSync(
    join(bin, "go"),
    `#!/bin/sh\nprintf 'unexpected go: %s\\n' "$*" >> "$CALLS"\nexit 1\n`,
    { mode: 0o755 }
  );
  const result = client(repo, natsClientArgs(out), {
    LEGION_BUILD_JOB_SETTINGS: validSettings(dir),
    CALLS: calls,
    PATH: `${bin}:${process.env.PATH}`,
  });
  expect(result.exitCode).toBe(2);
  expect(result.stderr.toString()).toContain(
    "the build nodes are x86_64, and this aarch64 machine would build another nats-server"
  );
  // The recorder's four calls and the read of the jj copy, which the build nodes' jj row names on
  // any client: nothing of NATS.
  const made = readFileSync(calls, "utf8").trim().split("\n");
  expect(made).toHaveLength(5);
  expect(made.filter((call) => call.includes("/prepush-strace"))).toHaveLength(4);
  expect(made.filter((call) => call.includes("/jj/"))).toHaveLength(1);
  expect(made.some((call) => call.includes("nats-server"))).toBe(false);
  expect(existsSync(join(out, "config.json"))).toBe(false);
});

// ci-tools.sh reads the jj row of every run, with NATS or without, with PyYAML.
test("the client refuses a run, with or without NATS, before any bucket call where python3 has no PyYAML", () => {
  // The fake delegates to the interpreter itself, read before bin shadows PATH: a version
  // manager's shim (mise's) runs the next python3 on PATH, which is this fake once bin is ahead,
  // and recurses.
  const found = Bun.which("python3");
  if (!found) throw new Error("python3 is required");
  const resolved = Bun.spawnSync([found, "-c", "import sys; print(sys.executable)"], {
    stdout: "pipe",
    stderr: "pipe",
  });
  const python = resolved.stdout.toString().trim();
  if (resolved.exitCode !== 0 || !python) {
    throw new Error(`${found} names no interpreter: ${resolved.stderr.toString()}`);
  }
  for (const flags of [[], ["--no-nats"]]) {
    const dir = scratch();
    const repo = checkout(dir);
    const bin = join(dir, "bin");
    mkdirSync(bin);
    writeFileSync(
      join(bin, "python3"),
      `#!/bin/bash\n[ "$*" = "-c import yaml" ] && { echo "ModuleNotFoundError: No module named 'yaml'" >&2; exit 1; }\nexec ${JSON.stringify(python)} "$@"\n`,
      { mode: 0o755 }
    );
    const calls = join(dir, "calls");
    writeFileSync(
      join(bin, "gcloud"),
      `#!/bin/bash\nprintf '%s\\n' "$*" >> "$CALLS"\n${straceAnswers}\nexit 1\n`,
      { mode: 0o755 }
    );
    const result = client(
      repo,
      [
        ...flags,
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
        LEGION_BUILD_JOB_SETTINGS: validSettings(dir),
        CALLS: calls,
        PATH: `${bin}:${process.env.PATH}`,
      }
    );
    expect({ flags, code: result.exitCode }).toEqual({ flags, code: 2 });
    expect(result.stderr.toString()).toContain("needs python3 with PyYAML");
    expect(existsSync(calls)).toBe(false);
  }
});

function runSharedCopy(
  regionalContents: string | null,
  clientContents: string | null,
  options?: {
    kind?: "legion-snapshot" | "gomodcache";
    liveContents: string | null;
    refreshFails?: boolean;
    racingWriter?: boolean;
  }
) {
  const dir = scratch();
  const bin = join(dir, "bin");
  mkdirSync(bin);
  const managed = options?.kind !== undefined;
  const sharedName = managed
    ? options?.kind === "legion-snapshot"
      ? "legion-snapshot/fixture.trees.pack"
      : "gomodcache/fixture.tar"
    : "shared/object.tar";
  const object = `gs://client-bucket/out/builds/infra/${sharedName}`;
  const good = "trusted shared bytes\n";
  const sha = new Bun.CryptoHasher("sha256").update(good).digest("hex");
  const regionalPrefix = managed ? "daemon-go-cache/infra" : "out/builds/infra";
  const regional = `gs://regional-bucket/${regionalPrefix}/${sharedName}.sha256-${sha}`;
  const clientFile = join(dir, "client");
  const liveFile = join(dir, "live");
  const regionalFile = join(dir, "regional");
  const output = join(dir, "output");
  const uploaded = join(dir, "uploaded");
  const calls = join(dir, "calls");
  if (clientContents !== null) writeFileSync(clientFile, clientContents);
  if (regionalContents !== null) writeFileSync(regionalFile, regionalContents);
  if (options?.liveContents != null) writeFileSync(liveFile, options.liveContents);
  writeFileSync(
    join(bin, "gcloud"),
    `#!/bin/bash
printf '%s\\n' "$*" >> "$CALLS"
regional_generation=$(cat "$REGIONAL_FILE.gen" 2>/dev/null || echo 12)
if [ "$1 $2 $3" = "storage objects describe" ]; then
  [ "$5" = '--format=value(generation)' ] || exit 2
  case "$4" in
    "$REGIONAL") [ -f "$REGIONAL_FILE" ] && echo "$regional_generation";;
    "$CLIENT_OBJECT") [ -f "$LIVE_FILE" ] && echo 19;;
    *) exit 2;;
  esac
  exit $?
fi
if [ "$1 $2 $3" = "storage objects update" ]; then
  [ "$#" -eq 6 ] && [[ $5 =~ ^${customTimeFlag.source}$ ]] || exit 2
  case "$4 $6" in
    "$REGIONAL#$regional_generation --if-generation-match=$regional_generation"|"$CLIENT_OBJECT#19 --if-generation-match=19");;
    *) exit 2;;
  esac
  [ "$REFRESH_FAILS" = 0 ]
  exit $?
fi
[ "$1" = storage ] && [ "$2" = cp ] || exit 2
shift 2
case "$1" in
  "$REGIONAL"|"$REGIONAL#$regional_generation") cp "$REGIONAL_FILE" "$2";;
  "$CLIENT_OBJECT#7")
    [ -f "$CLIENT_FILE" ] || exit 44
    if [ "$RACING_WRITER" = 1 ]; then
      cp "$CLIENT_FILE" "$REGIONAL_FILE"
      echo 14 > "$REGIONAL_FILE.gen"
    fi
    cp "$CLIENT_FILE" "$2";;
  "$CLIENT_OBJECT"|"$CLIENT_OBJECT#19")
    [ -f "$LIVE_FILE" ] || exit 44
    cp "$LIVE_FILE" "$2";;
  --if-generation-match=*)
    match=\${1#*=}
    [ "$2" = "--custom-metadata=sha256=$DIGEST" ] || exit 2
    shift 2
    if [ "$MANAGED" = refresh ]; then
      [[ $1 =~ ^${customTimeFlag.source}$ ]] || exit 2
      shift
    fi
    [ "$#" -eq 2 ] && [ "$2" = "$REGIONAL" ] || exit 2
    cp "$1" "$UPLOADED" || exit 2
    [ "$MANAGED" = refresh ] || exit 1
    if [ ! -f "$REGIONAL_FILE" ]; then regional_generation=0; fi
    [ "$match" = "$regional_generation" ] || exit 44
    cp "$1" "$REGIONAL_FILE" || exit 2
    echo 13 > "$REGIONAL_FILE.gen"
    ;;
  *) exit 2;;
esac
`,
    { mode: 0o755 }
  );
  const args = [
    "bash",
    join(root, "scripts/e2e/lib/daemon-go-job-shared.sh"),
    object,
    "7",
    sha,
    output,
    ...(managed ? ["refresh"] : []),
  ];
  const env = {
    ...process.env,
    PATH: `${bin}:${process.env.PATH}`,
    BUILD_IO_BUCKET: "regional-bucket",
    CALLS: calls,
    REGIONAL: regional,
    REGIONAL_FILE: regionalFile,
    CLIENT_OBJECT: object,
    CLIENT_FILE: clientFile,
    LIVE_FILE: liveFile,
    MANAGED: managed ? "refresh" : "",
    REFRESH_FAILS: options?.refreshFails ? "1" : "0",
    RACING_WRITER: options?.racingWriter ? "1" : "0",
    DIGEST: sha,
    UPLOADED: uploaded,
  };
  const readCopy = () => Bun.spawnSync(args, { env, stdout: "pipe", stderr: "pipe" });
  return { result: readCopy(), readCopy, object, regional, sha, output, uploaded, calls, good };
}

test("a valid regional shared copy avoids reading the client object", () => {
  const run = runSharedCopy("trusted shared bytes\n", "bad client bytes\n");
  expect(run.result.exitCode).toBe(0);
  expect(readFileSync(run.output, "utf8")).toBe(run.good);
  expect(readFileSync(run.calls, "utf8")).toBe(`storage cp ${run.regional} ${run.output}\n`);
  expect(existsSync(run.uploaded)).toBe(false);
});

test.each([
  ["success", false],
  ["failure", true],
] as const)(
  "a managed regional hit attempts to renew the exact generation before download: update %s",
  (_, refreshFails) => {
    const run = runSharedCopy("trusted shared bytes\n", null, {
      kind: "gomodcache",
      liveContents: null,
      refreshFails,
    });
    expect(run.result.exitCode).toBe(0);
    expect(readFileSync(run.output, "utf8")).toBe(run.good);
    expect(normalizedCopyCalls(run.calls)).toBe(
      `storage objects describe ${run.regional} --format=value(generation)\n` +
        `storage objects update ${run.regional}#12 --custom-time=<time> --if-generation-match=12\n` +
        `storage cp ${run.regional}#12 ${run.output}\n`
    );
    expect(run.result.stderr.toString().includes("could not refresh regional cache")).toBe(
      refreshFails
    );
    expect(existsSync(run.uploaded)).toBe(false);
  }
);

test.each([
  ["when the corrupt generation is still live", false, 13],
  ["without replacing a concurrently repaired generation", true, 14],
] as const)(
  "a second managed regional read uses the verified cache %s",
  (_, racingWriter, next) => {
    const run = runSharedCopy("bad regional bytes\n", "trusted shared bytes\n", {
      kind: "gomodcache",
      liveContents: null,
      racingWriter,
    });
    expect(run.result.exitCode).toBe(0);
    expect(readFileSync(run.output, "utf8")).toBe(run.good);
    rmSync(run.output);
    expect(run.readCopy().exitCode).toBe(0);
    expect(readFileSync(run.output, "utf8")).toBe(run.good);
    expect(normalizedCopyCalls(run.calls)).toBe(
      `storage objects describe ${run.regional} --format=value(generation)\n` +
        `storage objects update ${run.regional}#12 --custom-time=<time> --if-generation-match=12\n` +
        `storage cp ${run.regional}#12 ${run.output}\n` +
        `storage cp ${run.object}#7 ${run.output}\n` +
        `storage cp --if-generation-match=12 --custom-metadata=sha256=${run.sha} --custom-time=<time> ${run.output} ${run.regional}\n` +
        `storage objects describe ${run.regional} --format=value(generation)\n` +
        `storage objects update ${run.regional}#${next} --custom-time=<time> --if-generation-match=${next}\n` +
        `storage cp ${run.regional}#${next} ${run.output}\n`
    );
  }
);

test("a fixed copy returns the missing pinned version's status without reading the live object", () => {
  const run = runSharedCopy(null, null, { liveContents: "trusted shared bytes\n" });
  expect(run.result.exitCode).toBe(44);
  expect(readFileSync(run.calls, "utf8")).toBe(
    `storage cp ${run.regional} ${run.output}\nstorage cp ${run.object}#7 ${run.output}\n`
  );
  expect(existsSync(run.uploaded)).toBe(false);
});

test("a corrupt regional shared copy falls back to the pinned client object and attempts a create-only copy", () => {
  const run = runSharedCopy("bad regional bytes\n", "trusted shared bytes\n");
  expect(run.result.exitCode).toBe(0);
  expect(readFileSync(run.output, "utf8")).toBe(run.good);
  expect(readFileSync(run.uploaded, "utf8")).toBe(run.good);
  expect(readFileSync(run.calls, "utf8").split("\n")).toEqual([
    `storage cp ${run.regional} ${run.output}`,
    `storage cp ${run.object}#7 ${run.output}`,
    `storage cp --if-generation-match=0 --custom-metadata=sha256=${run.sha} ${run.output} ${run.regional}`,
    "",
  ]);
});

test("a corrupt pinned client copy is refused without a regional upload", () => {
  const run = runSharedCopy("bad regional bytes\n", "bad client bytes\n");
  expect(run.result.exitCode).toBe(1);
  expect(run.result.stderr.toString()).toContain("is not the copy of sha256");
  expect(readFileSync(run.calls, "utf8").split("\n")).toEqual([
    `storage cp ${run.regional} ${run.output}`,
    `storage cp ${run.object}#7 ${run.output}`,
    "",
  ]);
  expect(existsSync(run.uploaded)).toBe(false);
});

test.each([
  ["legion-snapshot", false],
  ["gomodcache", false],
  ["gomodcache", true],
] as const)(
  "a managed %s copy renews the verified live generation (update fails: %s)",
  (kind, refreshFails) => {
    const run = runSharedCopy(null, null, {
      kind,
      liveContents: "trusted shared bytes\n",
      refreshFails,
    });
    expect(run.result.exitCode, run.result.stderr.toString()).toBe(0);
    expect(readFileSync(run.output, "utf8")).toBe(run.good);
    expect(readFileSync(run.uploaded, "utf8")).toBe(run.good);
    expect(normalizedCopyCalls(run.calls)).toBe(
      `storage objects describe ${run.regional} --format=value(generation)\n` +
        `storage cp ${run.object}#7 ${run.output}\n` +
        `storage objects describe ${run.object} --format=value(generation)\n` +
        `storage cp ${run.object}#19 ${run.output}\n` +
        `storage objects update ${run.object}#19 --custom-time=<time> --if-generation-match=19\n` +
        `storage cp --if-generation-match=0 --custom-metadata=sha256=${run.sha} --custom-time=<time> ${run.output} ${run.regional}\n`
    );
    expect(run.result.stderr.toString().includes("could not refresh source cache")).toBe(
      refreshFails
    );
  }
);

test("a managed shared copy requests replay when neither source generation is readable", () => {
  const run = runSharedCopy(null, null, { kind: "gomodcache", liveContents: null });
  expect(run.result.exitCode, run.result.stderr.toString()).toBe(75);
  expect(readFileSync(run.calls, "utf8")).toBe(
    `storage objects describe ${run.regional} --format=value(generation)\n` +
      `storage cp ${run.object}#7 ${run.output}\n` +
      `storage objects describe ${run.object} --format=value(generation)\n`
  );
  expect(existsSync(run.uploaded)).toBe(false);
});

test("a managed shared copy refuses a different digest from the current generation", () => {
  const run = runSharedCopy(null, null, {
    kind: "gomodcache",
    liveContents: "replacement bytes\n",
  });
  expect(run.result.exitCode, run.result.stderr.toString()).toBe(1);
  expect(readFileSync(run.calls, "utf8")).toBe(
    `storage objects describe ${run.regional} --format=value(generation)\n` +
      `storage cp ${run.object}#7 ${run.output}\n` +
      `storage objects describe ${run.object} --format=value(generation)\n` +
      `storage cp ${run.object}#19 ${run.output}\n`
  );
  expect(existsSync(run.uploaded)).toBe(false);
});

test("a managed shared copy refuses corrupt pinned bytes even when the live copy matches", () => {
  const run = runSharedCopy(null, "bad client bytes\n", {
    kind: "legion-snapshot",
    liveContents: "trusted shared bytes\n",
  });
  expect(run.result.exitCode).toBe(1);
  expect(run.result.stderr.toString()).toContain("is not the copy of sha256");
  expect(readFileSync(run.calls, "utf8")).toBe(
    `storage objects describe ${run.regional} --format=value(generation)\n` +
      `storage cp ${run.object}#7 ${run.output}\n`
  );
  expect(existsSync(run.uploaded)).toBe(false);
});

/** A Go stand-in for module staging: records each invocation and creates a download cache. */
function installModuleGo(bin: string) {
  writeFileSync(
    join(bin, "go"),
    `#!/bin/bash
printf '%s\\t%s\\t%s\\t%s\\t%s\\n' "$*" "\${GOWORK-unset}" "\${GOMODCACHE-unset}" "\${GOPROXY-unset}" "\${GOFLAGS-unset}" >> "$GO_CALLS"
case "$*" in
  "env GOMODCACHE") echo /fixture/modcache;;
  "env GOPROXY") echo https://proxy.example;;
  *" env GOWORK") echo "\${WORK_FILE:-off}";;
  "mod edit -json "*|"work edit -json "*) printf '%s\\n' "$MODULE_JSON";;
  *" mod download"*)
    mkdir -p "$GOMODCACHE/cache/download"
    printf 'fixture module\\n' > "$GOMODCACHE/cache/download/fixture";;
  *) echo "unexpected go call: $*" >&2; exit 2;;
esac
`,
    { mode: 0o755 }
  );
}

test("module staging uses GOWORK=auto per step and downloads the higher Go or toolchain release", () => {
  for (const [goVersion, toolchain, expected, workspace] of [
    ["1.27", "", "go1.27.0", false],
    ["1.27.3", "go1.27.4", "go1.27.4", true],
    ["1.27.4", "go1.27.3", "go1.27.4", false],
  ] as const) {
    const dir = scratch();
    const repo = checkout(dir);
    const bin = join(dir, "bin");
    const work = join(dir, "work");
    const calls = join(dir, "go-calls");
    mkdirSync(bin);
    mkdirSync(work);
    mkdirSync(join(repo, "packages/other"), { recursive: true });
    const mod = `module example.test/fixture\n\ngo ${goVersion}\n${toolchain ? `toolchain ${toolchain}\n` : ""}`;
    writeFileSync(join(repo, "packages/daemon/go.mod"), mod);
    writeFileSync(join(repo, "packages/other/go.mod"), mod);
    if (workspace) {
      writeFileSync(join(repo, "go.work"), `go ${goVersion}\ntoolchain ${toolchain}\n`);
    }
    fixtureGit(repo, ["add", "."]);
    fixtureGit(repo, ["commit", "-qm", "module fixture"]);
    installModuleGo(bin);
    const archive = join(dir, "cache.tar");
    const result = Bun.spawnSync(
      [
        "bash",
        "-c",
        `set -euo pipefail
root=$1 work=$2
module_files=(packages/daemon/go.mod packages/other/go.mod)
if [ "$3" = yes ]; then module_files+=(go.work); fi
module_dirs=(packages/daemon packages/other)
GIT_INDEX_FILE="$work/tree.index" git -C "$root" read-tree HEAD
${jobFunctions("daemon_go_modules")}
daemon_go_modules "$4"`,
        "_",
        repo,
        work,
        workspace ? "yes" : "no",
        archive,
      ],
      {
        env: {
          ...process.env,
          PATH: `${bin}:${process.env.PATH}`,
          GOWORK: "/wrong/inherited/go.work",
          GO_CALLS: calls,
          MODULE_JSON: JSON.stringify({
            Go: goVersion,
            ...(toolchain ? { Toolchain: toolchain } : {}),
          }),
          WORK_FILE: workspace ? join(work, "modules/go.work") : "off",
        },
        stdout: "pipe",
        stderr: "pipe",
      }
    );
    expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
      code: 0,
      stderr: "",
    });
    const rows = readFileSync(calls, "utf8")
      .trim()
      .split("\n")
      .map((line) => line.split("\t"));
    for (const moduleDir of ["packages/daemon", "packages/other"]) {
      const command = `-C ${join(work, "modules", moduleDir)} mod download`;
      expect(rows.filter(([args]) => args === command)).toEqual([
        [
          command,
          "auto",
          join(work, "gomod"),
          "file:///fixture/modcache/cache/download,https://proxy.example",
          "-mod=mod -modcacherw",
        ],
      ]);
      const workQuery = rows.filter(
        ([args]) => args === `-C ${join(work, "modules", moduleDir)} env GOWORK`
      );
      expect(workQuery).toHaveLength(1);
      expect(workQuery[0][1]).toBe("auto");
    }
    const toolchains = rows.filter(([args]) => args.includes("mod download golang.org/toolchain@"));
    expect(toolchains.map(([args]) => args)).toEqual([
      `-C ${join(work, "modules")} mod download golang.org/toolchain@v0.0.1-${expected}.linux-amd64`,
      `-C ${join(work, "modules")} mod download golang.org/toolchain@v0.0.1-${expected}.linux-amd64`,
    ]);
    for (const row of toolchains) {
      expect(row.slice(2)).toEqual([
        join(work, "gomod"),
        "file:///fixture/modcache/cache/download,https://proxy.example",
        "-modcacherw",
      ]);
    }
    const listed = Bun.spawnSync(["tar", "-tf", archive], { stdout: "pipe", stderr: "pipe" });
    expect(listed.exitCode).toBe(0);
    expect(listed.stdout.toString()).toContain("download/fixture");
  }
});

test("the client uploads a module cache with its digest and keys it by go.sum", () => {
  const dir = scratch();
  const repo = checkout(dir);
  const bin = join(dir, "bin");
  mkdirSync(bin);
  installModuleGo(bin);
  writeFileSync(
    join(bin, "gcloud"),
    `#!/bin/bash
case "$*" in
  *"objects describe"*"/gomodcache/"*)
    [ -f "$MODULE_COPY" ] || exit 1
    printf '7\\t%s\\n' "$(sha256sum "$MODULE_COPY" | cut -d ' ' -f1)"
    exit 0;;
  *"storage cp"*"/gomodcache/"*)
    [[ $# -eq 6 || ( $# -eq 7 && $5 = --custom-time=* ) ]] || exit 2
    cp "\${@: -2:1}" "$MODULE_COPY" || exit 2
    printf '%s\\n' "$*" > "$MODULE_UPLOAD"
    exit 0;;
  *"storage cp"*"/tools.tar"*) exit 1;;
esac
${straceAnswers}
case "$*" in *"objects describe"*) echo 1;; esac
`,
    { mode: 0o755 }
  );
  const objects: string[] = [];
  for (const [run, sum] of [
    ["first", "example.test/dep v1.0.0 h1:first\n"],
    ["second", "example.test/dep v1.0.0 h1:second\n"],
    ["unrelated", null],
  ] as const) {
    if (sum === null) {
      writeFileSync(join(repo, "unrelated.txt"), "not a module input\n");
      fixtureGit(repo, ["add", "unrelated.txt"]);
    } else {
      writeFileSync(join(repo, "packages/daemon/go.sum"), sum);
      fixtureGit(repo, ["add", "packages/daemon/go.sum"]);
    }
    fixtureGit(repo, ["commit", "-qm", `${run} fixture`]);
    fixtureGit(repo, ["update-ref", "refs/remotes/origin/main", "HEAD"]);
    const copy = join(dir, `${run}.tar`);
    const upload = join(dir, `${run}-upload`);
    const result = client(
      repo,
      [
        "--ref",
        "HEAD",
        "--step",
        "packages/daemon:./internal/intake:TestExample",
        "--no-nats",
        "--session",
        "abc",
        "--session-title",
        "fixture",
        "--out",
        join(dir, `out-${run}`),
      ],
      {
        LEGION_BUILD_JOB_SETTINGS: validSettings(dir),
        PATH: `${bin}:${process.env.PATH}`,
        GO_CALLS: join(dir, `${run}-go-calls`),
        MODULE_JSON: JSON.stringify({ Go: "1.24" }),
        WORK_FILE: "off",
        MODULE_COPY: copy,
        MODULE_UPLOAD: upload,
      }
    );
    expect({ code: result.exitCode, stderr: result.stderr.toString() }).toMatchObject({ code: 3 });
    const sha = new Bun.CryptoHasher("sha256").update(readFileSync(copy)).digest("hex");
    const sent = readFileSync(upload, "utf8").trim();
    expect(sent.replace(customTimeFlag, "--custom-time=<time>")).toContain(
      `storage cp --if-generation-match=0 --custom-metadata=sha256=${sha} --custom-time=<time> `
    );
    const object = sent.split(" ").at(-1) ?? "";
    expect(object).toMatch(/^gs:\/\/example\/out\/builds\/infra\/gomodcache\/[0-9a-f]{64}\.tar$/);
    objects.push(object);
  }
  expect(objects[0]).not.toBe(objects[1]);
  expect(objects[2]).toBe(objects[1]);
});

test("an upload failure has no verdict and exits 3", () => {
  const dir = scratch();
  const repo = checkout(dir);
  const bin = join(dir, "bin");
  mkdirSync(bin);
  // The cache refresh succeeds, so the first call that fails is the upload of the run's inputs.
  writeFileSync(
    join(bin, "gcloud"),
    `#!/bin/sh\n${straceAnswers}case "$*" in *"objects update"*) exit 0;; esac\necho reached > "$UPLOAD_MARKER"\nexit 1\n`,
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
      UPLOAD_MARKER: join(dir, "upload-marker"),
      PATH: `${bin}:${process.env.PATH}`,
    }
  );
  expect(result.exitCode).toBe(3);
  expect(result.stderr.toString()).toContain("could not obtain a verdict");
  expect(readFileSync(join(dir, "upload-marker"), "utf8")).toBe("reached\n");
  expect(result.stdout.toString()).not.toContain("VERDICT");
});

test("the client refuses before it uploads the run's inputs where the bucket keeps no usable prepush strace recorder of install-strace's inputs, and names a read or copy it could not make as such", () => {
  const dir = scratch();
  const repo = checkout(dir);
  const bin = join(dir, "bin");
  mkdirSync(bin);
  const identity = `${straceStore}/install-identity.json`;
  const listing = `storage objects list ${identity} --format=json`;
  const read = `storage cp ${identity} `;
  const copy = `storage cp --if-generation-match=0 ${straceStore}/strace gs://example/in/builds/infra/`;
  const fail = (error: string) => `echo ${JSON.stringify(error)} >&2; exit 1`;
  /** One case: the fixture's answers to the listing, the read of the identity file and the copy of
   *  the binary; the refusal; whether it is about what the bucket holds, and so carries the command
   *  that uploads a build; the error gcloud printed for a read or copy that failed; and the calls
   *  the client makes. */
  type Row = {
    name: string;
    list: string;
    identity?: string;
    binary?: string;
    refusal: string;
    upload?: boolean;
    gcloudError?: string;
    calls: string[];
  };
  const missing = `the bucket holds no prepush strace recorder of install-strace inputs ${straceInputs}.`;
  const rows: Row[] = [
    { name: "none", list: straceListing(), refusal: missing, upload: true, calls: [listing] },
    {
      name: "deleted",
      list: straceListing("2026-12-20T18:23:41+0000"),
      refusal: missing,
      upload: true,
      calls: [listing],
    },
    {
      name: "denied",
      // gcloud prints an empty list on stdout before it fails on a denied bucket.
      list: `echo '[]'; ${fail("ERROR: (gcloud.storage.objects.list) HTTPError 403: denied")}`,
      refusal: `could not list ${identity} (gcloud's error is above), so whether the bucket holds the prepush strace recorder of install-strace inputs ${straceInputs} is unknown`,
      gcloudError: "ERROR: (gcloud.storage.objects.list) HTTPError 403: denied",
      calls: [listing],
    },
    {
      name: "garbled",
      list: "echo 'not a listing'",
      refusal: `the listing of ${identity} is no JSON list of objects: not a listing`,
      calls: [listing],
    },
    {
      name: "unreadable",
      list: straceListed,
      identity: fail("ERROR: (gcloud.storage.cp) HTTPError 503: unavailable"),
      refusal: `could not read ${identity}, which the bucket lists (gcloud's error is above)`,
      gcloudError: "ERROR: (gcloud.storage.cp) HTTPError 503: unavailable",
      calls: [listing, read],
    },
    {
      name: "other",
      list: straceListed,
      identity: `printf '%s' '${JSON.stringify({ inputs_sha256: "d".repeat(64), binary_sha256: straceDigest })}' > "$last"`,
      refusal: `${identity} does not record a build of install-strace inputs ${straceInputs}. The objects there must be removed before a build of these inputs can be uploaded`,
      upload: true,
      calls: [listing, read],
    },
    {
      name: "binary",
      list: straceListed,
      identity: straceIdentity,
      binary: fail("ERROR: (gcloud.storage.cp) HTTPError 404: no strace"),
      refusal: `could not copy ${straceStore}/strace, beside an identity of install-strace inputs ${straceInputs}, into the run's input (gcloud's error is above)`,
      gcloudError: "ERROR: (gcloud.storage.cp) HTTPError 404: no strace",
      calls: [listing, read, copy],
    },
  ];
  const upload = `bash .github/actions/install-strace/install.sh "$dir" && gcloud storage cp --if-generation-match=0 "$dir/bin/strace" "$dir/install-identity.json" ${straceStore}/`;
  for (const row of rows) {
    const calls = join(dir, `calls-${row.name}`);
    writeFileSync(
      join(bin, "gcloud"),
      `#!/bin/bash
echo "$*" >> "$CALLS"
for arg; do last=$arg; done
case "$*" in
  "storage objects list "*) ${row.list};;
  *install-identity.json*) ${row.identity ?? "exit 1"};;
  *"/strace gs://"*) ${row.binary ?? "exit 0"};;
esac
`,
      { mode: 0o755 }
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
        "--session-title",
        "fixture",
        "--out",
        join(dir, `out-${row.name}`),
      ],
      {
        LEGION_BUILD_JOB_SETTINGS: validSettings(dir),
        CALLS: calls,
        PATH: `${bin}:${process.env.PATH}`,
      }
    );
    expect(result.exitCode).toBe(2);
    const stderr = result.stderr.toString();
    expect(stderr).toContain(row.refusal);
    if (row.upload) {
      expect(stderr).toContain(upload);
    } else {
      // A listing, read or copy that failed says nothing about what the bucket holds.
      expect(stderr).not.toContain("holds no prepush strace recorder");
      expect(stderr).not.toContain(upload);
    }
    if (row.gcloudError) expect(stderr).toContain(row.gcloudError);
    const lines = readFileSync(calls, "utf8").trim().split("\n");
    expect(lines.map((line, n) => line.slice(0, row.calls[n]?.length))).toEqual(row.calls);
  }
});

test("the client refuses before any upload where the tree the Job tests holds another install-strace than its checkout", () => {
  const dir = scratch();
  const repo = checkout(dir);
  const bin = join(dir, "bin");
  mkdirSync(bin);
  const script = join(repo, ".github/actions/install-strace/install.sh");
  const recipe = readFileSync(script, "utf8");
  writeFileSync(script, `${recipe}# another recipe\n`);
  const gitEnv = {
    ...Object.fromEntries(Object.entries(process.env).filter(([key]) => !key.startsWith("GIT_"))),
    GIT_CONFIG_GLOBAL: "/dev/null",
    GIT_CONFIG_NOSYSTEM: "1",
  };
  const patch = join(dir, "recipe.patch");
  writeFileSync(
    patch,
    Bun.spawnSync(["git", "diff"], { cwd: repo, env: gitEnv, stdout: "pipe" }).stdout
  );
  // First the checkout holds the edit and the Job tests HEAD; then the checkout is HEAD and the patch holds the edit.
  const cases: [string, string[]][] = [
    ["checkout", []],
    ["patch", ["--patch", patch]],
  ];
  for (const [name, extra] of cases) {
    if (name === "patch") writeFileSync(script, recipe);
    const calls = join(dir, `calls-${name}`);
    writeFileSync(join(bin, "gcloud"), `#!/bin/bash\necho "$*" >> "$CALLS"\n${straceAnswers}`, {
      mode: 0o755,
    });
    const result = client(
      repo,
      [
        "--ref",
        "HEAD",
        "--step",
        "packages/daemon:./internal/intake:TestExample",
        ...extra,
        "--session",
        "abc",
        "--session-title",
        "fixture",
        "--out",
        join(dir, `out-${name}`),
      ],
      {
        LEGION_BUILD_JOB_SETTINGS: validSettings(dir),
        CALLS: calls,
        PATH: `${bin}:${process.env.PATH}`,
      }
    );
    expect(result.exitCode).toBe(2);
    expect(result.stderr.toString()).toContain(
      "holds another .github/actions/install-strace than this checkout"
    );
    expect(existsSync(calls)).toBe(false);
  }
});

test("the client of every project copies the one recorder of install-strace's inputs into the run's input and names it, with the digest kept beside it, in the Job's configuration", () => {
  const dir = scratch();
  const repo = checkout(dir);
  const bin = join(dir, "bin");
  mkdirSync(bin);
  writeFileSync(join(bin, "kubectl"), "#!/bin/sh\nexit 1\n", { mode: 0o755 });
  writeFileSync(
    join(bin, "gcloud"),
    `#!/bin/bash\necho "$*" >> "$CALLS"\n${straceAnswers}case "$*" in *"objects describe"*) echo 1;; esac\n`,
    { mode: 0o755 }
  );
  // The build depends on install-strace's inputs alone, so a client of another project than the
  // one that uploaded it reads the same objects.
  for (const project of ["infra", "linux"]) {
    const calls = join(dir, `calls-${project}`);
    const out = join(dir, `out-${project}`);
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
        LEGION_BUILD_JOB_SETTINGS: validSettings(dir, project),
        CALLS: calls,
        PATH: `${bin}:${process.env.PATH}`,
      }
    );
    expect(result.exitCode).toBe(3);
    const config = JSON.parse(readFileSync(join(out, "config.json"), "utf8"));
    const object = `gs://example/in/builds/${project}/${config.run}/prepush-strace`;
    expect(config.prepush_strace).toEqual({
      object,
      generation: "7",
      sha256: straceDigest,
      inputs: straceInputs,
    });
    const made = readFileSync(calls, "utf8");
    expect(made).toContain(`storage cp ${straceStore}/install-identity.json `);
    expect(made).toContain(`storage cp --if-generation-match=0 ${straceStore}/strace ${object}\n`);
    // The generation the runner fetches is the run's copy's, not the shared build's.
    expect(made).toContain(`storage objects describe ${object} --format=value(generation)\n`);
  }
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
${straceAnswers}case "$*" in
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
    `#!/bin/bash\n${straceAnswers}case "$*" in *"objects describe"*) echo 1;; *verdict.tsv*) echo attempted >> "$JOB_COPIES"; exit 1;; *bootstrap.log*) printf "no cc for --race\\n" > "$last";; *step-1.log*) printf "partial log\\n" > "$last";; esac\n`,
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
  expect(result.stderr.toString()).toContain("before verdict");
  expect(result.stderr.toString()).toContain("no cc for --race");
  expect(readFileSync(join(out, "step-1.log"), "utf8")).toBe("partial log\n");
  expect(readFileSync(join(dir, "job-events"), "utf8")).toBe("first\ndeleted\n");
  expect(readFileSync(join(dir, "job-copies"), "utf8")).toBe("attempted\n");
  expect(result.stdout.toString()).toContain("Job admission: suspended=false start=not-started");
  expect(result.stdout.toString()).not.toContain("VERDICT");
});

test.each([
  ["replays a bootstrap failure once for a matching shared-cache marker", ""],
  ["replays a module cache miss and reports the replacement verdict", "module-recovery"],
  ["does not replay when the current snapshot has the wrong digest", "wrong-digest"],
  ["replays with the submitted bootstrap even if the checkout template changes", "template-change"],
  ["does not replay a bootstrap failure for another Job's shared-cache marker", "wrong-marker"],
  ["does not replay after a disrupted pod leaves an earlier cache marker", "disrupted"],
  ["does not replay when the terminal pod is not the cache marker's pod", "wrong-pod"],
  ["does not replay when another pod already failed in the Job", "other-failure"],
  ["does not replay a cache failure on an unrelated Job condition", "wrong-reason"],
  ["does not submit a replacement when its server admission outlasts the wait limit", "late"],
  ["reports missing evidence when the initial render fails", "initial-render"],
  ["reports missing evidence when the replacement render fails", "replacement-render"],
  ["reports evidence failure if replacement cannot re-pin the snapshot", "snapshot"],
  ["reports evidence failure if replacement cannot re-pin the modules", "modules"],
] as const)("the client %s", (_, scenario) => {
  const moduleRecovery = scenario === "module-recovery";
  const wrongDigest = scenario === "wrong-digest";
  const replay = scenario === "" || scenario === "template-change" || moduleRecovery;
  const unavailable = scenario === "snapshot" || scenario === "modules" ? scenario : "";
  const dir = scratch();
  const jjContents = "fixture jj\n";
  const jjSHA = new Bun.CryptoHasher("sha256").update(jjContents).digest("hex");
  const manifest = readFileSync(join(root, ".github/ci-tools.yaml"), "utf8");
  const repo = checkout(
    dir,
    moduleRecovery
      ? {
          ".github/ci-tools.yaml": manifest.replace(
            `    digest: ${jjDigest(manifest)}\n`,
            `    digest: ${jjSHA}\n`
          ),
        }
      : {}
  );
  const bin = join(dir, "bin");
  const out = join(dir, "out");
  let snapshotSHA: string | undefined;
  let moduleSHA: string | undefined;
  let recorderSHA = straceDigest;
  if (moduleRecovery) {
    const packed = Bun.spawnSync([
      "bash",
      "-c",
      `set -euo pipefail
root=$1
${jobFunctions("daemon_go_snapshot")}
daemon_go_snapshot "$2" "$3"`,
      "_",
      repo,
      fixtureGit(repo, ["rev-parse", "HEAD"]),
      join(dir, "snapshot.pack"),
    ]);
    expect(packed.exitCode, packed.stderr.toString()).toBe(0);
    snapshotSHA = new Bun.CryptoHasher("sha256")
      .update(readFileSync(join(dir, "snapshot.pack")))
      .digest("hex");
    const cache = join(dir, "modules", "download/example.test/fixture/@v");
    mkdirSync(cache, { recursive: true });
    writeFileSync(join(cache, "v1.0.0.mod"), "module example.test/fixture\n");
    const tar = Bun.spawnSync([
      "tar",
      "-cf",
      join(dir, "modules.tar"),
      "-C",
      join(dir, "modules"),
      ".",
    ]);
    expect(tar.exitCode, tar.stderr.toString()).toBe(0);
    moduleSHA = new Bun.CryptoHasher("sha256")
      .update(readFileSync(join(dir, "modules.tar")))
      .digest("hex");
    const recorder = "fixture recorder\n";
    writeFileSync(join(dir, "prepush-strace"), recorder);
    writeFileSync(join(dir, "jj"), jjContents);
    recorderSHA = new Bun.CryptoHasher("sha256").update(recorder).digest("hex");
  }
  const initial = {
    SNAPSHOT_GENERATION: "7",
    SNAPSHOT_SHA256: snapshotSHA ?? "1".repeat(64),
    MODULES_GENERATION: "8",
    MODULES_SHA256: "2".repeat(64),
  };
  const refreshed = {
    SNAPSHOT_GENERATION: "17",
    SNAPSHOT_SHA256: snapshotSHA ?? "3".repeat(64),
    MODULES_GENERATION: "18",
    MODULES_SHA256: moduleSHA ?? "4".repeat(64),
  };
  const terminalFailure = (pod: string, code: number, reason = "PodFailurePolicy", failed = 1) =>
    JSON.stringify({
      status: {
        failed,
        conditions: [
          {
            type: "Failed",
            status: "True",
            reason,
            message: `Container test for pod builds/${pod} failed with exit code ${code} matching FailJob rule at index 1`,
          },
        ],
      },
    });
  const firstFailure =
    scenario === "disrupted" || scenario === "wrong-pod"
      ? terminalFailure("fixture-job-1-later", scenario === "disrupted" ? 1 : 75)
      : terminalFailure(
          "fixture-job-1-cache",
          75,
          scenario === "wrong-reason" ? "BackoffLimitExceeded" : undefined,
          scenario === "other-failure" ? 2 : 1
        );
  // Run the rendered container command. Only the scratch mount and the storage API are fixtures.
  writeFileSync(
    join(dir, "bootstrap-fixture.ts"),
    `
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
const trace = process.env.TRACE;
const n = process.argv[2];
const job = "fixture-job-" + n;
const pod = job + "-cache";
const scratch = join(trace, pod);
const { command, args, env } = Bun.YAML.parse(readFileSync(join(trace, "job-" + n + ".yaml"), "utf8")).spec.template.spec.containers[0];
const mounted = (value) => value.replaceAll("/scratch", scratch);
const variables = Object.fromEntries(env.flatMap(({name, value, valueFrom}) => {
  if (typeof value === "string") return [[name, mounted(value)]];
  switch (valueFrom?.fieldRef?.fieldPath) {
    case "metadata.labels['job-name']":
      return [[name, process.env.SCENARIO === "wrong-marker" ? "other-job" : job]];
    case "metadata.name":
      return [[name, pod]];
    default:
      return [];
  }
}));
const ran = Bun.spawnSync([...command, ...args.map(mounted)], {
  env: { ...process.env, ...variables, BUILD_IO_BUCKET: "region-fixture", IN_POD: "1",
    FIXTURE_SCRATCH: scratch, FIXTURE_POD_NUMBER: n },
  stdout: "pipe", stderr: "pipe",
});
writeFileSync(join(trace, pod + ".exit"), String(ran.exitCode));
const expected = process.env.SCENARIO === "wrong-digest" ? 1
  : process.env.SCENARIO === "module-recovery" && n === "2" ? 0 : 75;
if (ran.exitCode !== expected) throw new Error(ran.stdout.toString() + ran.stderr.toString());
`
  );
  mkdirSync(bin);
  for (const tool of ["go", "sleep"]) {
    writeFileSync(join(bin, tool), "#!/bin/sh\nexit 2\n", { mode: 0o755 });
  }
  if (moduleRecovery) {
    fakePostgres(bin);
    writeFileSync(join(bin, "legion-testpg"), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
    // The host fixture lacks the pod's /scratch mount. Give the real runner its fixture mount.
    writeFileSync(
      join(bin, "bash"),
      `#!/bin/sh
case "$1" in
  */daemon-go-job-run.sh) exec /bin/bash "$@" "$FIXTURE_SCRATCH";;
  *) exec /bin/bash "$@";;
esac
`,
      { mode: 0o755 }
    );
    writeFileSync(
      join(bin, "go"),
      `#!/bin/bash
set -eu
[[ "$FIXTURE_POD_NUMBER" == 2 ]] || exit 99
case "$*" in
  *"mod edit -json") printf '%s\\n' '{"Module":{"Path":"example.test/daemon"}}';;
  *"test -json "*)
    test "$(cat "$GOMODCACHE/cache/download/example.test/fixture/@v/v1.0.0.mod")" = 'module example.test/fixture'
    printf '%s\\n' '{"Action":"pass","Test":"TestExample","Package":"example.test/daemon/internal/intake"}';;
  *) exit 99;;
esac
`,
      { mode: 0o755 }
    );
  }
  const clockHook = join(dir, "late-clock.sh");
  if (scenario === "late") {
    // Advance only the submitting shell's clock, after the second dry-run returns.
    writeFileSync(
      clockHook,
      `
case "$0" in */scripts/e2e/daemon-go-job.sh)
  set -T
  trap '[[ ! -f "$TRACE/late-admission" ]] || SECONDS=1000000' DEBUG
esac
`
    );
  }
  if (scenario.endsWith("-render")) {
    const python = Bun.which("python3");
    if (!python) throw new Error("python3 is required for the initial Job render");
    writeFileSync(
      join(bin, "python3"),
      `#!/bin/bash
if [[ "\${@: -1}" == */daemon-go-job.yaml ]] &&
   [[ "$SCENARIO" = initial-render || -f "$TRACE/fixture-job-1.deleted" ]]; then
  echo 'fixture render failure' >&2
  exit 1
fi
exec ${JSON.stringify(python)} "$@"
`,
      { mode: 0o755 }
    );
  }
  writeFileSync(
    join(bin, "kubectl"),
    `#!/bin/bash
set -eu
case "$*" in
  *--dry-run=server*)
    if [ "$SCENARIO" = late ] && [ -f "$TRACE/job-1.yaml" ]; then
      touch "$TRACE/late-admission"
    fi
    printf kueue.x-k8s.io/multikueue;;
  *"create -f "*)
    n=1
    while [ -f "$TRACE/job-$n.yaml" ]; do n=$((n + 1)); done
    printf 'create fixture-job-%s\\n' "$n" >> "$TRACE/lifecycle"
    [ "$n" -le 2 ] || exit 2
    while [ "$1" != -f ]; do shift; done
    cp "$2" "$TRACE/job-$n.yaml"
    printf 'fixture-job-%s' "$n";;
  *"get job "*)
    while [ "$1" != job ]; do shift; done
    case "$2" in
      fixture-job-1) n=1; failure='${firstFailure}';;
      fixture-job-2) n=2; failure='${moduleRecovery ? '{"status":{"conditions":[{"type":"Complete","status":"True"}]}}' : terminalFailure("fixture-job-2-cache", 75)}';;
      *) exit 2;;
    esac
    if [ "$SCENARIO" = template-change ] && [ "$n" = 1 ]; then
      printf '\\n# fixture checkout switched while the first Job ran\\n' >> scripts/e2e/daemon-go-job.yaml
    fi
    if [ ! -f "$TRACE/fixture-job-$n-cache.exit" ]; then
      ${JSON.stringify(process.execPath)} "$TRACE/bootstrap-fixture.ts" "$n" >&2
    fi
    if [ "$SCENARIO" = wrong-digest ]; then
      code=$(cat "$TRACE/fixture-job-$n-cache.exit")
      failure=$(printf '%s' "$failure" | jq --arg code "$code" '.status.conditions[0].message |= sub("exit code 75"; ("exit code " + $code))')
    fi
    printf '%s' "$failure";;
  *"delete job "*)
    while [ "$1" != job ]; do shift; done
    printf 'delete %s\\n' "$2" >> "$TRACE/lifecycle"
    touch "$TRACE/$2.deleted";;
  *) exit 2;;
esac
`,
    { mode: 0o755 }
  );
  writeFileSync(
    join(bin, "gcloud"),
    `#!/bin/bash
set -eu
printf '%s\\n' "$*" >> "$TRACE/cloud"
for arg; do last=$arg; done
if [ "\${IN_POD:-}" = 1 ]; then
  case "$*" in
    "storage cp "*/tools.tar#11" "*) cp "$TRACE/tools.tar" "$4";;
    "storage objects describe "*/legion-snapshot/*" --format=value(generation)")
      [[ "$SCENARIO" = wrong-digest && $4 == gs://example/* ]] || exit 44
      echo 19;;
    "storage cp gs://example/"*/legion-snapshot/*"#7 "*|"storage cp gs://example/"*/legion-snapshot/*"#17 "*)
      [ "$SCENARIO" = module-recovery ] || exit 44
      cp "$TRACE/snapshot.pack" "$4";;
    "storage cp gs://example/"*/legion-snapshot/*"#19 "*|"storage cp gs://example/"*/legion-snapshot/*" "*)
      [[ "$SCENARIO" = wrong-digest && ( $3 != *"#"* || $3 == *"#19" ) ]] || exit 44
      printf 'wrong snapshot bytes\\n' > "$4";;
    "storage cp "*/gomodcache/*"#18 "*)
      [ "$FIXTURE_POD_NUMBER" = 2 ] && [ "$SCENARIO" = module-recovery ] || exit 44
      cp "$TRACE/modules.tar" "$4";;
    "storage cp "*/gomodcache/*) exit 44;;
    "storage cp "*/legion.pack#11" "*) cp "$TRACE/legion.pack" "$4";;
    "storage cp "*/config.json#11" "*) cp "$TRACE/config.json" "$4";;
    "storage cp --if-generation-match=0 "*) cp "$4" "$TRACE/\${5##*/}";;
    "storage cp "*/prepush-strace#7" "*) cp "$TRACE/prepush-strace" "$4";;
    "storage cp "*/jj/*/jj#7" "*) cp "$TRACE/jj" "$4";;
    "storage cp "*/legion-snapshot/*) exit 44;;
    "storage cp "*)
      [[ "$#" = 4 && $last == gs://example/out/builds/* ]] || exit 11
      cp "$3" "$TRACE/\${last##*/}";;
    *) exit 11;;
  esac
  exit
fi
case "$*" in
  *"objects describe"*"/legion-snapshot/"*)
    if [ -f "$TRACE/fixture-job-1.deleted" ]; then
      if [ "$UNAVAILABLE" = snapshot ]; then printf '17\\n'; exit 0; fi
      printf '%s\\t%s\\n' '${refreshed.SNAPSHOT_GENERATION}' '${refreshed.SNAPSHOT_SHA256}'
    else
      printf '%s\\t%s\\n' '${initial.SNAPSHOT_GENERATION}' '${initial.SNAPSHOT_SHA256}'
    fi
    exit 0;;
  *"objects describe"*"/gomodcache/"*)
    if [ -f "$TRACE/fixture-job-1.deleted" ]; then
      if [ "$UNAVAILABLE" = modules ]; then printf '18\\n'; exit 0; fi
      printf '%s\\t%s\\n' '${refreshed.MODULES_GENERATION}' '${refreshed.MODULES_SHA256}'
    else
      printf '%s\\t%s\\n' '${initial.MODULES_GENERATION}' '${initial.MODULES_SHA256}'
    fi
    exit 0;;
  *"objects update"*"/legion-snapshot/"*|*"objects update"*"/gomodcache/"*)
    printf '%s\\n' "$*" >> "$TRACE/lifecycle"; exit 0;;
  "storage cp "*/shared-cache-miss-*)
    key=\${3##*/}
    # The mismatched case's real pod writes the same key but an unrelated Job in the body.
    cp "$TRACE/$key" "$4" || exit 44
    exit 0;;
  "storage cp "*/bootstrap.log" "*) cp "$TRACE/bootstrap.log" "$last"; exit $?;;
  "storage cp "*/install-identity.json" "*)
    printf '%s' '${JSON.stringify({ inputs_sha256: straceInputs, binary_sha256: recorderSHA })}' > "$last"; exit 0;;
  "storage cp gs://example/out/builds/"*) cp "$TRACE/\${3##*/}" "$4"; exit $?;;
  "storage cp --if-generation-match=0 "*/tools.tar|"storage cp --if-generation-match=0 "*/legion.pack|"storage cp --if-generation-match=0 "*/config.json)
    cp "$4" "$TRACE/\${last##*/}"; exit 0;;
  "storage cp "*)
    if [[ $last == gs://example/out/builds/*/run.json ]]; then cp "$3" "$TRACE/run.json"; exit $?; fi;;
esac
${straceAnswers}
case "$*" in
  "storage objects describe "*/artifacts.tar" --format=value(size)") stat -c %s "$TRACE/artifacts.tar";;
  "storage objects describe "*) printf '11\\n';;
  "storage cp --if-generation-match=0 "*) exit 0;;
  *) exit 2;;
esac
`,
    { mode: 0o755 }
  );
  const result = client(
    repo,
    [
      "--ref",
      "HEAD",
      "--step",
      "packages/daemon:./internal/intake:TestExample",
      "--no-nats",
      "--session",
      "abc",
      "--session-title",
      "fixture",
      ...(scenario === "initial-render" ? ["--dry-run"] : []),
      "--out",
      out,
    ],
    {
      LEGION_BUILD_JOB_SETTINGS: validSettings(dir),
      BASH_ENV: scenario === "late" ? clockHook : undefined,
      LEGION_DAEMON_GO_JOB_WAIT_SLACK: "0",
      SCENARIO: scenario,
      UNAVAILABLE: unavailable,
      PG_CALLS: "",
      TRACE: dir,
      PATH: `${bin}:${process.env.PATH}`,
    }
  );
  expect(result.exitCode, result.stderr.toString()).toBe(moduleRecovery ? 0 : 3);
  if (scenario === "initial-render") {
    expect(result.stderr.toString()).toContain("fixture render failure");
    expect(result.stdout.toString()).not.toContain("VERDICT");
    expect(existsSync(join(dir, "lifecycle"))).toBe(false);
    return;
  }
  if (wrongDigest) {
    expect(readFileSync(join(dir, "fixture-job-1-cache.exit"), "utf8")).toBe("1");
    expect(existsSync(join(dir, "shared-cache-miss-fixture-job-1-cache"))).toBe(false);
    expect(existsSync(join(dir, "job-2.yaml"))).toBe(false);
    expect(result.stdout.toString()).not.toContain("VERDICT");
    return;
  }
  expect(result.stderr.toString()).toContain("no copy of");
  expect(readFileSync(join(dir, "fixture-job-1-cache.exit"), "utf8")).toBe("75");
  if (moduleRecovery) {
    expect(readFileSync(join(dir, "fixture-job-2-cache.exit"), "utf8")).toBe("0");
    expect(existsSync(join(dir, "shared-cache-miss-fixture-job-2-cache"))).toBe(false);
    expect(result.stdout.toString()).toContain(
      "RESULT TestExample pass packages=./internal/intake"
    );
    expect(result.stdout.toString()).toContain("VERDICT pass");
    expect(readFileSync(join(out, "verdict.tsv"), "utf8")).toBe(
      "1\tTestExample\tPASS\t./internal/intake\n"
    );
  } else {
    expect(result.stdout.toString()).not.toContain("VERDICT");
  }
  if (unavailable) {
    expect(result.stderr.toString()).toContain(
      unavailable === "snapshot" ? "no snapshot of" : "no Go module cache"
    );
  }

  const submittedEnv = (n: number): Record<string, string> => {
    const yaml = Bun.YAML.parse(readFileSync(join(dir, `job-${n}.yaml`), "utf8")) as {
      spec: { template: { spec: { containers: [{ env: { name: string; value?: string }[] }] } } };
    };
    const values: Record<string, string> = {};
    for (const { name, value } of yaml.spec.template.spec.containers[0].env) {
      if (value !== undefined) values[name] = value;
    }
    return values;
  };
  const first = submittedEnv(1);
  expect(first).toMatchObject({
    ...initial,
    SOURCE_GENERATION: "11",
    TOOLS_GENERATION: "11",
    CONFIG_GENERATION: "11",
  });
  const lifecycle = readFileSync(join(dir, "lifecycle"), "utf8")
    .trim()
    .split("\n")
    .map((line) => line.replace(customTimeFlag, "--custom-time=<time>"));
  const update = (object: string, gen: string) =>
    `storage objects update ${object} --custom-time=<time> --if-generation-match=${gen}`;
  expect(lifecycle).toEqual([
    update(first.SNAPSHOT, initial.SNAPSHOT_GENERATION),
    update(first.MODULES, initial.MODULES_GENERATION),
    "create fixture-job-1",
    "delete fixture-job-1",
    ...(scenario === "late" || scenario === "replacement-render" || unavailable === "modules"
      ? [update(first.SNAPSHOT, refreshed.SNAPSHOT_GENERATION)]
      : []),
    ...(scenario === "late" || scenario === "replacement-render"
      ? [update(first.MODULES, refreshed.MODULES_GENERATION)]
      : []),
    ...(replay
      ? [
          update(first.SNAPSHOT, refreshed.SNAPSHOT_GENERATION),
          update(first.MODULES, refreshed.MODULES_GENERATION),
          "create fixture-job-2",
          ...(moduleRecovery ? [] : ["delete fixture-job-2"]),
        ]
      : []),
  ]);
  expect(readFileSync(join(dir, "shared-cache-miss-fixture-job-1-cache"), "utf8")).toBe(
    `${scenario === "wrong-marker" ? "other-job" : "fixture-job-1"} fixture-job-1-cache\n`
  );
  if (scenario === "late") {
    expect(existsSync(join(dir, "late-admission"))).toBe(true);
    expect(result.stderr.toString()).toContain("wait limit reached");
  }
  if (scenario === "replacement-render") {
    expect(result.stderr.toString()).toContain("fixture render failure");
  }
  const cloud = readFileSync(join(dir, "cloud"), "utf8").trim().split("\n");
  expect(
    cloud.some((line) => line.endsWith(` ${first.OUTPUT}/shared-cache-miss-fixture-job-1-cache`))
  ).toBe(true);
  expect(
    cloud.some((line) =>
      line.startsWith(`storage cp ${first.OUTPUT}/shared-cache-miss-fixture-job-1-cache `)
    )
  ).toBe(!["disrupted", "wrong-reason", "wrong-pod", "other-failure"].includes(scenario));
  expect(
    cloud.filter(
      (line) =>
        line.startsWith("storage cp ") &&
        (line.endsWith(` ${first.SNAPSHOT}`) || line.endsWith(` ${first.MODULES}`))
    )
  ).toEqual([]);
  expect(
    cloud
      .filter((line) => line.startsWith("storage cp "))
      .map((line) => line.split(" ").at(-1))
      .filter((destination) => destination?.startsWith(`${first.INPUT}/`))
  ).toEqual(
    ["prepush-strace", "legion.pack", "tools.tar", "config.json"].map(
      (name) => `${first.INPUT}/${name}`
    )
  );
  expect(
    cloud.filter((line) => line.startsWith(`storage cp ${first.INPUT}/tools.tar#11 `))
  ).toHaveLength(replay ? 2 : 1);
  const runnerConfigs = cloud.filter((line) =>
    line.startsWith(`storage cp ${first.INPUT}/config.json#11 `)
  );
  if (moduleRecovery) {
    expect(result.stderr.toString()).toContain(`no copy of ${first.MODULES}`);
    expect(cloud.some((line) => line.startsWith(`storage cp ${first.MODULES}#8 `))).toBe(true);
    expect(cloud.some((line) => line.startsWith(`storage cp ${first.MODULES}#18 `))).toBe(true);
    expect(runnerConfigs).toEqual([
      `storage cp ${first.INPUT}/config.json#11 ${join(dir, "fixture-job-2-cache/run.json")}`,
    ]);
  } else {
    expect(runnerConfigs).toEqual([]);
  }
  if (replay) {
    expect(submittedEnv(2)).toEqual({ ...first, ...refreshed });
    const firstYAML = readFileSync(join(dir, "job-1.yaml"), "utf8");
    const secondYAML = readFileSync(join(dir, "job-2.yaml"), "utf8");
    const pinValues = /(\n\s+- name: (?:SNAPSHOT|MODULES)_(?:GENERATION|SHA256)\n\s+value: ).+/g;
    expect(secondYAML.replace(pinValues, "$1<pin>")).toBe(firstYAML.replace(pinValues, "$1<pin>"));
    expect(readFileSync(join(out, "job.yaml"), "utf8")).toBe(
      readFileSync(join(dir, "job-2.yaml"), "utf8")
    );
  }
});

test.each([
  ["generation moves after a guarded update", "moved", "8", ["7", "8"]],
  ["same generation already has a later stamp", "later", "7", ["7"]],
  ["update is denied and the version is unstamped", "denied", null, ["7", "7", "7"]],
] as const)("the client pins a shared snapshot only after refresh: %s", (_, mode, pin, updates) => {
  const dir = scratch();
  const repo = checkout(dir);
  const bin = join(dir, "bin");
  const out = join(dir, "out");
  mkdirSync(bin);
  writeFileSync(join(bin, "go"), "#!/bin/sh\nexit 99\n", { mode: 0o755 });
  writeFileSync(
    join(bin, "kubectl"),
    `#!/bin/bash
case "$*" in
  *--dry-run=server*) printf kueue.x-k8s.io/multikueue;;
  *"create -f "*) touch "$TRACE/create"; exit 1;;
  *) exit 1;;
esac
`,
    { mode: 0o755 }
  );
  writeFileSync(
    join(bin, "gcloud"),
    `#!/bin/bash
set -eu
case "$*" in
  "storage objects describe "*/legion-snapshot/*)
    generation=7
    if [ -f "$TRACE/moved" ]; then generation=8; fi
    if [ "$5" = '--format=value(generation,custom_time)' ]; then
      if [ "$MODE" = later ]; then
        requested=$(date -u -d "$(cat "$TRACE/requested")" +%s)
        stamp=$(date -u -d "@$((requested + 3600))" +%Y-%m-%dT%H:%M:%S%z)
        printf '%s\\t%s\\n' "$generation" "$stamp"
      else
        printf '%s\\t\\n' "$generation"
      fi
    else
      printf '%s\\t%s\\n' "$generation" '${"a".repeat(64)}'
    fi
    exit 0;;
  "storage objects update "*/legion-snapshot/*)
    [[ $5 =~ ^${customTimeFlag.source}$ && $6 == --if-generation-match=* ]] || exit 9
    generation=\${6#*=}
    printf '%s\\n' "$generation" >> "$TRACE/updates"
    printf '%s\\n' "\${5#*=}" > "$TRACE/requested"
    case "$MODE:$generation" in
      moved:7) touch "$TRACE/moved"; echo 412 >&2; exit 1;;
      moved:8) exit 0;;
      later:7) echo 400 >&2; exit 1;;
      denied:7) echo 403 >&2; exit 1;;
      *) exit 9;;
    esac;;
esac
${straceAnswers}
case "$*" in
  "storage objects update "*) exit 0;;
  "storage objects describe "*) echo 11;;
  "storage cp --if-generation-match=0 "*) exit 0;;
  *) exit 9;;
esac
`,
    { mode: 0o755 }
  );
  const result = client(
    repo,
    [
      "--ref",
      "HEAD",
      "--step",
      "packages/daemon:./internal/intake:TestExample",
      "--no-nats",
      "--session",
      "abc",
      "--session-title",
      "fixture",
      "--out",
      out,
    ],
    {
      LEGION_BUILD_JOB_SETTINGS: validSettings(dir),
      MODE: mode,
      TRACE: dir,
      PATH: `${bin}:${process.env.PATH}`,
    }
  );
  expect(readFileSync(join(dir, "updates"), "utf8").trim().split("\n")).toEqual([...updates]);
  if (pin === null) {
    expect(result.exitCode).toBe(2);
    expect(existsSync(join(dir, "create"))).toBe(false);
    expect(existsSync(join(out, "job.yaml"))).toBe(false);
  } else {
    expect(result.exitCode).toBe(3); // The simulated Kubernetes create is refused.
    expect(existsSync(join(dir, "create"))).toBe(true);
    expect(readFileSync(join(out, "job.yaml"), "utf8")).toContain(
      `- name: SNAPSHOT_GENERATION\n              value: "${pin}"`
    );
  }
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

test("bounds the wait for suspended and unreadable Jobs", () => {
  const dir = scratch();
  const repo = checkout(dir);
  const bin = join(dir, "bin");
  mkdirSync(bin);
  writeFileSync(join(bin, "sleep"), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
  writeFileSync(
    join(bin, "kubectl"),
    `#!/bin/bash
case "$*" in
  *--dry-run=server*) printf kueue.x-k8s.io/multikueue;;
  *"get job"*) if [ "$JOB_MODE" = unreadable ]; then exit 1; else printf '{"spec":{"suspend":true},"status":{}}'; fi;;
  *"delete job"*) exit 0;;
  *) printf job;;
esac
`,
    { mode: 0o755 }
  );
  writeFileSync(
    join(bin, "gcloud"),
    `#!/bin/bash\n${straceAnswers}case "$*" in *"objects describe"*) echo 1;; *verdict.tsv*) exit 1;; esac\n`,
    { mode: 0o755 }
  );
  const settings = validSettings(dir);
  for (const [mode, message] of [
    ["suspended", "no completed verdict"],
    ["unreadable", "cannot read Job state"],
  ]) {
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
        mode === "suspended" ? "1" : "30",
        "--out",
        join(dir, mode),
      ],
      {
        LEGION_BUILD_JOB_SETTINGS: settings,
        LEGION_DAEMON_GO_JOB_WAIT_SLACK: "0",
        JOB_MODE: mode,
        PATH: `${bin}:${process.env.PATH}`,
      }
    );
    expect(result.exitCode).toBe(3);
    expect(result.stderr.toString()).toContain(message);
    expect(result.stdout.toString()).not.toContain("VERDICT");
  }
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
    `#!/bin/bash\n${straceAnswers}case "$*" in *"objects describe"*) echo 1;; esac\n`,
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
      env: clientEnvironment(repo, {
        LEGION_BUILD_JOB_SETTINGS: settings,
        RELEASE: release,
        DELETED: deleted,
        PATH: `${bin}:${process.env.PATH}`,
      }),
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

test("interrupting after the verdict still deletes the Job", async () => {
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
  *"get job"*) printf '{"status":{"conditions":[{"type":"Complete","status":"True"}]}}';;
  *create*) printf job;;
esac
`,
    { mode: 0o755 }
  );
  writeFileSync(
    join(bin, "gcloud"),
    `#!/bin/bash
${straceAnswers}case "$*" in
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
      env: clientEnvironment(repo, {
        LEGION_BUILD_JOB_SETTINGS: settings,
        RELEASE: release,
        DELETED: deleted,
        PATH: `${bin}:${process.env.PATH}`,
      }),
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
});

function artifactJob(files: Record<string, string> = {}, guardSeconds?: string) {
  const dir = scratch();
  const repo = checkout(dir, files);
  const bin = join(dir, "bin");
  const fixture = join(dir, "remote");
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
${straceAnswers}if [[ "$last" == gs://* ]]; then exit 0; fi
case "$*" in
  *"objects describe"*"artifacts.tar"*) echo "\${ARTIFACT_SIZE:-1}";;
  *"objects describe"*) echo 1;;
  *"/out/builds/"*"verdict.tsv"*)
    if [ -n "\${VERDICT_COPIES:-}" ]; then printf 'copy\\n' >> "$VERDICT_COPIES"; fi
    cp "$FIXTURE/verdict.tsv" "$last";;
  *"/out/builds/"*"run.json"*) cp "$FIXTURE/run.json" "$last";;
  *"/out/builds/"*"step-1.log"*) cp "$FIXTURE/step-1.log" "$last";;
  *"/out/builds/"*"step-1.stderr.log"*)
    if [ -n "\${HANG_STEP_LOG:-}" ]; then
      trap '' TERM
      : > "$HANG_STEP_LOG.started"
      read -r _ < "$HANG_STEP_LOG"
    fi
    cp "$FIXTURE/step-1.stderr.log" "$last";;
  *"/out/builds/"*"artifacts.tar"*) if [ -n "\${DOWNLOAD_MARKER:-}" ]; then touch "$DOWNLOAD_MARKER"; fi; cp "$FIXTURE/artifacts.tar" "$last";;
esac
`,
    { mode: 0o755 }
  );
  const settings = validSettings(dir);
  const step = (
    out: string,
    env: Record<string, string> = {},
    tests = "TestArtifact",
    selection = "packages/daemon:./internal/intake"
  ) =>
    client(
      repo,
      [
        "--ref",
        "HEAD",
        "--step",
        `${selection}:${tests}`,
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
        ...env,
      },
      guardSeconds
    );
  return { dir, bin, fixture, repo, step };
}

test("the client downloads the verdict once when the first Job read is Complete", () => {
  const { dir, step } = artifactJob();
  const copies = join(dir, "verdict-copies");
  const result = step(join(dir, "out"), { VERDICT_COPIES: copies });
  expect(result.exitCode, result.stderr.toString()).toBe(0);
  expect(result.stdout.toString()).toContain("VERDICT pass");
  expect(readFileSync(copies, "utf8").trim().split("\n")).toHaveLength(1);
});

test("a gcloud download that ignores TERM times out as a missing verdict", () => {
  const { dir, step } = artifactJob({}, "45");
  const out = join(dir, "out");
  const blocked = join(dir, "blocked-log");
  expect(Bun.spawnSync(["mkfifo", blocked]).exitCode).toBe(0);

  const result = step(out, {
    HANG_STEP_LOG: blocked,
    LEGION_DAEMON_GO_JOB_GCLOUD_TIMEOUT: "1",
  });

  expect(existsSync(`${blocked}.started`)).toBe(true);
  expect(result.exitCode, result.stderr.toString()).toBe(3);
  expect(result.stdout.toString()).not.toContain("VERDICT");
  expect(readFileSync(join(out, "job.yaml"), "utf8")).not.toContain(
    "LEGION_DAEMON_GO_JOB_GCLOUD_TIMEOUT"
  );
  expect(JSON.parse(readFileSync(join(out, "config.json"), "utf8")).env).toEqual({});
});

test("the client downloads the step's artifacts to its output directory", () => {
  const { dir, bin, fixture, step } = artifactJob();
  const armHost = join(dir, "arm-host");
  fakeUname(armHost, "aarch64");
  const out = join(dir, "out");
  writeFileSync(
    join(fixture, "run.json"),
    '{"step_exit_codes":[0],"go_module_cache_miss_count":1,"go_module_cache_misses":["example.test/Tools@v1.0.0"]}\n'
  );
  const result = step(out, { PATH: `${bin}:${armHost}:${process.env.PATH}` });
  expect(result.exitCode, result.stderr.toString()).toBe(0);
  expect(result.stdout.toString()).toContain("VERDICT pass");
  expect(result.stdout.toString()).toContain("Job failed pods: 2");
  expect(result.stdout.toString()).toContain(
    "Go module cache misses: 1\n  example.test/Tools@v1.0.0\n"
  );
  const record = JSON.parse(readFileSync(join(out, "run.json"), "utf8"));
  expect(record).toMatchObject({
    job_failed_pods: 2,
    go_module_cache_miss_count: 1,
    go_module_cache_misses: ["example.test/Tools@v1.0.0"],
  });
  expect(record.forged).toBeUndefined();
  expect(readFileSync(join(out, "artifacts/evidence.txt"), "utf8")).toBe("step evidence\n");
  expect(result.stdout.toString()).toContain("RESULT TestArtifact pass packages=./internal/intake");
});

test("the client reports zero module cache misses when all downloads were staged", () => {
  const { dir, fixture, step } = artifactJob();
  writeFileSync(
    join(fixture, "run.json"),
    '{"step_exit_codes":[0],"go_module_cache_miss_count":0,"go_module_cache_misses":[]}\n'
  );
  const cached = step(join(dir, "cached"));
  expect(cached.exitCode).toBe(0);
  expect(cached.stdout.toString()).toContain("Go module cache misses: 0\nVERDICT pass");
});

test.each([
  ["missing", {}],
  ["malformed", { go_module_cache_miss_count: 0, go_module_cache_misses: false }],
] as const)(
  "the client reports %s cache telemetry as not reported without changing the verdict",
  (kind, telemetry) => {
    const { dir, fixture, step } = artifactJob();
    writeFileSync(
      join(fixture, "run.json"),
      JSON.stringify({ step_exit_codes: [0], ...telemetry })
    );
    const result = step(join(dir, "out"));
    expect(result.exitCode, result.stderr.toString()).toBe(0);
    expect(result.stdout.toString()).toContain(
      "Go module cache misses: not reported\nVERDICT pass\n"
    );
    expect(
      result.stderr.toString().includes("warning: could not format Go module cache misses")
    ).toBe(kind === "malformed");
  }
);

test("the client exits 3 on a failed Job and prints its failure reason", () => {
  const { dir, step } = artifactJob();
  const failedJob = step(join(dir, "failed-job"), { JOB_FAILED: "1" });
  expect(failedJob.exitCode).toBe(3);
  expect(failedJob.stdout.toString()).not.toContain("VERDICT pass");
  expect(failedJob.stderr.toString()).toContain("PodFailurePolicy");
  expect(failedJob.stderr.toString()).toContain("test process exited 137");
});

test.each([
  ["empty inventory", { tests: [] }, "whole-package step has no valid Go test inventory"],
  ["changed step", { packages: ["./internal/other"] }, "Job changed a requested step"],
] as const)("the client refuses a returned whole-package %s", (_, override, diagnostic) => {
  const { dir, fixture, step } = artifactJob();
  const out = join(dir, "invalid");
  writeFileSync(
    join(fixture, "run.json"),
    JSON.stringify({
      step_exit_codes: [0],
      steps: [
        {
          dir: "packages/daemon",
          packages: ["./internal/intake"],
          whole_package: true,
          tests: ["TestArtifact"],
          pg_stat_tests: [],
          ...override,
        },
      ],
    })
  );
  const result = step(out, {}, "*");
  expect(result.exitCode).toBe(3);
  expect(result.stderr.toString()).toContain(diagnostic);
  expect(existsSync(join(out, "verdict.tsv"))).toBe(false);
});

test.each(["FAIL", "MISSING"])("the client fails a step whose verdict is %s", (verdict) => {
  const { dir, fixture, step } = artifactJob();
  writeFileSync(
    join(fixture, "verdict.tsv"),
    `1\tTestArtifact\t${verdict}\t${verdict === "MISSING" ? "none" : "./internal/intake"}`
  );
  const failed = step(join(dir, verdict));
  expect(failed.exitCode).toBe(1);
  expect(failed.stdout.toString()).toContain(`RESULT TestArtifact ${verdict.toLowerCase()}`);
  expect(failed.stdout.toString()).toContain("VERDICT fail");
});

// A requested test that skipped is no pass, and no failure either: the verdict names it apart.
test("the client reports a step whose requested test skipped as a skip, not a failure", () => {
  const { dir, fixture, step } = artifactJob();
  writeFileSync(join(fixture, "verdict.tsv"), "1\tTestArtifact\tSKIP\t./internal/intake\n");
  const skipped = step(join(dir, "SKIP"));
  expect(skipped.exitCode).toBe(4);
  expect(skipped.stdout.toString()).toContain(
    "RESULT TestArtifact skip packages=./internal/intake skipped_subtests=0\n"
  );
  expect(skipped.stdout.toString()).toContain("VERDICT skip tests=TestArtifact\n");
  expect(skipped.stdout.toString()).not.toContain("VERDICT fail");
});

test("the client reports a skip beside a passing test as a skip", () => {
  const { dir, fixture, step } = artifactJob();
  writeFileSync(
    join(fixture, "verdict.tsv"),
    "1\tTestArtifact\tSKIP\t./internal/intake\n1\tTestOther\tPASS\t./internal/intake\n"
  );
  const besidePass = step(join(dir, "skip-beside-pass"), {}, "TestArtifact,TestOther");
  expect(besidePass.exitCode).toBe(4);
  expect(besidePass.stdout.toString()).toContain("VERDICT skip tests=TestArtifact\n");
});

test("the client fails a skip beside a failing test", () => {
  const { dir, fixture, step } = artifactJob();
  writeFileSync(
    join(fixture, "verdict.tsv"),
    "1\tTestArtifact\tSKIP\t./internal/intake\n1\tTestOther\tFAIL\t./internal/intake\n"
  );
  const besideFail = step(join(dir, "skip-beside-fail"), {}, "TestArtifact,TestOther");
  expect(besideFail.exitCode).toBe(1);
  expect(besideFail.stdout.toString()).toContain("VERDICT fail");
});

test("the client fails a skip in a step whose exit code is nonzero", () => {
  const { dir, fixture, step } = artifactJob();
  writeFileSync(join(fixture, "verdict.tsv"), "1\tTestArtifact\tSKIP\t./internal/intake\n");
  writeFileSync(join(fixture, "run.json"), '{"step_exit_codes":[1]}\n');
  const skippedInAFailedStep = step(join(dir, "skip-failed-step"));
  expect(skippedInAFailedStep.exitCode).toBe(1);
  expect(skippedInAFailedStep.stdout.toString()).toContain("VERDICT fail");
});

test("the client fails a step whose exit code is nonzero though its test passed", () => {
  const { dir, fixture, step } = artifactJob();
  writeFileSync(join(fixture, "run.json"), '{"step_exit_codes":[1]}\n');
  const broken = step(join(dir, "build-failed"));
  expect(broken.exitCode).toBe(1);
  expect(broken.stdout.toString()).toContain("VERDICT fail");
});

test.each([
  ["unallowed subtest", "TestArtifact/database", 4, false],
  ["allowed test", "TestPrioritiesReadTimeOnTheClock", 0, false],
  ["allowed test in a whole package", "TestPrioritiesReadTimeOnTheClock", 0, true],
  ["opt-in test", "TestOptInCorpus", 4, false],
  ["tested-tree allowance", "TestAllowedOnlyByTheTestedTree", 0, false],
  ["test also selected by CI", "TestOptInCorpus", 4, false],
  ["missing skip detail", "TestPrioritiesReadTimeOnTheClock", 3, false],
  ["missing policy report", "TestPrioritiesReadTimeOnTheClock", 3, false],
  ["skip before a repeated pass", "TestArtifact/database", 4, false],
  ["evaluated opt-in selector", "TestOptInCorpus", 4, false],
  ["skip-only report with different wording", "TestPrioritiesReadTimeOnTheClock", 4, false],
  ["missing disposition", "TestPrioritiesReadTimeOnTheClock", 3, false],
  ["substituted subtest", "TestArtifact/database", 3, false],
  ["stale whole-package allowance", "TestPrioritiesReadTimeOnTheClock", 1, true],
  ["allowance outside a race build", "TestPrioritiesReadTimeOnTheClock", 0, true],
  ["stale allowance in a race build", "TestPrioritiesReadTimeOnTheClock", 1, true],
  ["whole-package opt-in", "TestOptInCorpus", 0, true],
  ["normalized Envoy directory", "TestArtifact/database", 4, false],
  ["older checkout with a skipped subtest", "TestArtifact/database", 0, false],
  ["older checkout with a skipped named test", "TestPrioritiesReadTimeOnTheClock", 4, false],
] as const)(
  "the client judges an Envoy %s using CI's database skip rule",
  (scenario, skipped, code, whole) => {
    const packageDir = "./internal/dispatch/api";
    const Package = "github.com/sjawhar/envoy/internal/dispatch/api";
    const checker = "packages/envoy/scripts/database-skips.sh";
    const policy = readFileSync(join(root, checker), "utf8");
    const older = scenario.startsWith("older checkout");
    const skipOnly = scenario === "skip-only report with different wording";
    const race =
      scenario === "allowance outside a race build" ||
      scenario === "stale allowance in a race build";
    const fixturePolicy =
      scenario === "allowed test in a whole package" ||
      scenario === "whole-package opt-in" ||
      scenario === "allowance outside a race build"
        ? policy.replace(/^EXPECTED_SKIPS='([^']*)'/m, (_, rows: string) => {
            const selected = rows
              .split("\n")
              .filter(
                (row) =>
                  !row.startsWith(`${Package} `) ||
                  row.startsWith(`${Package} ${skipped} `) ||
                  row.startsWith(`${Package} TestSearchLatencyOnCorpus `) ||
                  (race &&
                    row.startsWith(
                      `${Package} TestAnAppendWaitsAtMostOneFillBatchWithThePairStored `
                    ))
              );
            return `EXPECTED_SKIPS='${selected.join("\n")}'`;
          })
        : policy;
    const { dir, fixture, repo, step } = artifactJob({
      "packages/envoy/go.mod": "module github.com/sjawhar/envoy\n\ngo 1.24\n",
      "packages/envoy/internal/dispatch/api/ordinary_only_test.go":
        '//go:build !race\n\npackage api\nimport "testing"\nfunc TestAnAppendWaitsAtMostOneFillBatchWithThePairStored(t *testing.T) {}\n',
      "packages/envoy/internal/dispatch/api/bench.bzl": `${scenario === "evaluated opt-in selector" ? 'BENCH_ARGS = ["-test.run"] + ["^$$"]' : 'BENCH_ARGS = ["-test.run", "^$$"]'}\nOPT_IN_TAGS = ["manual", "ci-excluded"]\n`,
      "packages/envoy/internal/dispatch/api/BUILD.bazel": `
load(":bench.bzl", "BENCH_ARGS", "OPT_IN_TAGS")

OPT_IN = ["TestOptInCorpus", "TestSearchLatencyOnCorpus"]
go_test(name = "api_test", args = ["-test.skip", anchored(OPT_IN)])
go_test_part(name = "api_bench", of = "api_test", args = BENCH_ARGS)
go_test_part(
    name = "api_corpus_measurement_test",
    of = "api_test",
    args = ["-test.run", anchored(OPT_IN)],
    tags = OPT_IN_TAGS,
)
${scenario === "test also selected by CI" ? 'go_test_part(name = "api_ci_test", of = "api_test", args = ["-test.run", anchored(OPT_IN)])' : ""}
`,
      [checker]:
        scenario === "tested-tree allowance"
          ? fixturePolicy.replace("TestPrioritiesReadTimeOnTheClock", skipped)
          : fixturePolicy,
    });
    if (older) {
      fixtureGit(repo, ["rm", "--", checker]);
      fixtureGit(repo, ["commit", "-qm", "tested tree without the skip checker"]);
    }
    const goLog = join(dir, "go.log");
    const tests = skipOnly
      ? [skipped]
      : skipped.includes("/")
        ? ["TestArtifact"]
        : ["TestArtifact", skipped];
    const events = [
      { Action: "start" },
      ...(skipOnly ? [] : [{ Action: "run", Test: "TestArtifact" }]),
      { Action: "run", Test: skipped },
      { Action: "output", Test: skipped, Output: "    api_test.go:7: fixture is unavailable\n" },
      { Action: "skip", Test: skipped },
      ...(scenario === "skip before a repeated pass"
        ? [
            { Action: "run", Test: skipped },
            { Action: "output", Test: skipped, Output: "    api_test.go:7: fixture came back\n" },
            { Action: "pass", Test: skipped },
          ]
        : []),
      ...(skipOnly ? [] : [{ Action: "pass", Test: "TestArtifact" }]),
      { Action: "pass" },
    ];
    const listing = join(dir, "list.log");
    const inventory = [
      { Action: "start" },
      ...tests.map((name) => ({ Action: "output", Output: `${name}\n` })),
      { Action: "pass" },
    ];
    for (const [file, records] of [
      [goLog, events],
      [listing, inventory],
    ] as const) {
      writeFileSync(
        file,
        `${records.map((event) => JSON.stringify({ Package, ...event })).join("\n")}\n`
      );
    }
    const runnerBin = join(dir, "runner-bin");
    mkdirSync(runnerBin);
    fakePostgres(runnerBin);
    const bazelRules = join(dir, "bazel-rules.jsonl");
    const target = "//packages/envoy/internal/dispatch/api";
    const rule = (
      name: string,
      kind: string,
      args: string[],
      tags: string[] = [],
      data: string[] = [],
      srcs: string[] = []
    ) => ({
      type: "RULE",
      rule: {
        name: `${target}:${name}`,
        ruleClass: kind,
        attribute: [
          { name: "args", stringListValue: args },
          { name: "tags", stringListValue: tags },
          { name: "data", stringListValue: data },
          { name: "srcs", stringListValue: srcs },
        ],
      },
    });
    const optIn = "^(TestOptInCorpus|TestSearchLatencyOnCorpus)$$";
    const rules = [
      rule("api_test", "go_test", ["-test.skip", optIn]),
      rule("api_bench", "go_test", ["-test.run", "^$$"]),
      rule("api_inner", "go_test", [], ["ci-inner"]),
      rule(
        "api_test_shards_test",
        "sh_test",
        ["$(rootpath :api_inner)", "8"],
        [],
        [`${target}:api_inner`],
        ["//bazel/go:shard-partition-check.sh"]
      ),
      rule(
        "api_corpus_measurement_test",
        "sh_test",
        ["$(rootpath :api_inner)", "-test.run", optIn],
        ["manual", "ci-excluded"],
        [`${target}:api_inner`]
      ),
      ...(scenario === "test also selected by CI"
        ? [rule("api_ci_test", "go_test", ["-test.run", "^(TestOptInCorpus)$$"])]
        : []),
    ];
    writeFileSync(bazelRules, `${rules.map((entry) => JSON.stringify(entry)).join("\n")}\n`);
    const bazel = join(runnerBin, "bazel");
    writeFileSync(
      bazel,
      `#!/bin/bash
set -eu
[[ "$1 $2" == "--batch query" ]] || exit 3
for arg; do
  if [[ $arg == --query_file=* ]]; then
    IFS= read -r query < "\${arg#*=}"
    [[ $query == '//packages/envoy/internal/dispatch/api:*' ]] || exit 3
    exec cat "$BAZEL_RULES"
  fi
done
exit 3
`,
      { mode: 0o755 }
    );
    writeFileSync(
      join(runnerBin, "go"),
      `#!/bin/bash
case " $* " in
  *" mod edit "*) echo '{"Module":{"Path":"github.com/sjawhar/envoy"}}';;
  *" list "*) printf '{"Dir":"%s/internal/dispatch/api","TestGoFiles":["ordinary_only_test.go"]}\\n' "$PWD";;
  *" -list "*) cat "$GO_LIST";;
  *) cat "$GO_LOG";;
esac
`,
      { mode: 0o755 }
    );
    writeFileSync(join(runnerBin, "gcloud"), '#!/bin/bash\nshift 2; cp "$1" "$2"\n', {
      mode: 0o755,
    });
    const config = join(dir, "runner-config.json");
    writeFileSync(
      config,
      JSON.stringify({
        ...postgresConfig,
        nats: false,
        timeout: "1m",
        race,
        steps: [
          {
            dir: "packages/envoy",
            packages: [packageDir],
            ...(whole ? { whole_package: true, pg_stat_tests: [], tests: [] } : { tests }),
          },
        ],
      })
    );
    const staged = stagedRunner(dir);
    const stagedChecker = join(dirname(staged), checker);
    if (skipOnly) {
      const script = readFileSync(stagedChecker, "utf8");
      writeFileSync(
        stagedChecker,
        script.replace(
          "holds no test of $package that passed or failed",
          "has no completed test of $package"
        )
      );
    }
    const ran = Bun.spawnSync(
      ["bash", staged, config, join(dir, "job-out"), fixture, join(dir, "job-work")],
      {
        cwd: repo,
        env: {
          ...process.env,
          BAZEL: bazel,
          BAZEL_RULES: bazelRules,
          GO_LOG: goLog,
          GO_LIST: listing,
          PATH: `${runnerBin}:${process.env.PATH}`,
        },
        stdout: "pipe",
        stderr: "pipe",
      }
    );
    expect(ran.exitCode, ran.stderr.toString()).toBe(0);
    // The new client carries the checker, even though the revision it runs does not.
    if (older) {
      mkdirSync(dirname(join(repo, checker)), { recursive: true });
      copyFileSync(join(root, checker), join(repo, checker));
    }
    if (
      scenario === "missing skip detail" ||
      scenario === "missing policy report" ||
      scenario === "missing disposition" ||
      scenario === "substituted subtest"
    ) {
      const path = join(fixture, "run.json");
      const run = JSON.parse(readFileSync(path, "utf8"));
      if (scenario === "missing policy report") {
        run.database_skip_checks[0] = null;
      } else if (scenario === "missing skip detail") {
        run.database_skip_checks[0].tests = [];
      } else if (scenario === "substituted subtest") {
        run.database_skip_checks[0].tests[0].test = "TestArtifact/different";
      } else {
        const row = run.database_skip_checks[0].tests[0];
        delete row.disposition;
      }
      writeFileSync(path, JSON.stringify(run));
    }
    const selection = `${scenario === "normalized Envoy directory" ? "./packages/envoy/" : "packages/envoy"}:${packageDir}`;
    const result = step(join(dir, "out"), {}, whole ? "*" : tests.join(","), selection);
    const stdout = result.stdout.toString();
    expect({ code: result.exitCode, stdout }).toMatchObject({ code });
    if (older) {
      expect(
        stdout.split("\n").filter((line) => line.includes(checker) && line.includes("not applied"))
      ).toHaveLength(1);
      expect(stdout).not.toContain("ALLOWED SKIP");
      if (skipped.includes("/")) {
        expect(stdout).toContain(
          `RESULT TestArtifact pass packages=${packageDir} skipped_subtests=1`
        );
        expect(stdout).toContain("VERDICT pass\n");
      } else {
        expect(stdout).toContain(`RESULT ${skipped} skip`);
        expect(stdout).toContain(`VERDICT skip tests=${skipped}\n`);
      }
      return;
    }
    if (scenario === "missing policy report") {
      expect(result.stderr.toString()).toContain("no database skip verdict for Envoy step");
      expect(stdout).not.toContain("VERDICT pass\n");
      return;
    }
    if (scenario === "missing skip detail" || scenario === "substituted subtest") {
      expect(result.stderr.toString()).toContain("no Envoy skip detail");
      expect(stdout).not.toContain("VERDICT pass\n");
      return;
    }
    if (scenario === "missing disposition") {
      expect(result.stderr.toString()).toContain("malformed Envoy skip detail");
      expect(stdout).not.toContain("VERDICT pass\n");
      return;
    }
    if (
      scenario === "stale whole-package allowance" ||
      scenario === "stale allowance in a race build"
    ) {
      expect(result.stderr.toString()).toContain("which the report");
      expect(result.stderr.toString()).toContain("does not hold");
      expect(stdout).toContain("VERDICT fail\n");
      return;
    }
    expect(stdout).toContain(code === 0 ? "VERDICT pass\n" : `VERDICT skip tests=${skipped}\n`);
    if (
      scenario === "opt-in test" ||
      scenario === "evaluated opt-in selector" ||
      scenario === "whole-package opt-in"
    ) {
      expect(stdout).toContain(
        `NOT RUN BY CI ${skipped} (opt-in target //packages/envoy/internal/dispatch/api:api_corpus_measurement_test)`
      );
      expect(readFileSync(join(fixture, "step-1.stderr.log"), "utf8")).toContain(
        "database_skips=0"
      );
    } else if (skipOnly) {
      expect(stdout).toContain(`UNVERIFIED SKIP ${skipped}`);
    } else if (scenario === "test also selected by CI") {
      expect(stdout).not.toContain(`NOT RUN BY CI ${skipped}`);
      expect(stdout).toContain(`SKIP ${skipped} packages=${Package}: fixture is unavailable`);
      expect(readFileSync(join(fixture, "step-1.stderr.log"), "utf8")).toContain(
        "database_skips=1"
      );
    } else if (skipped.includes("/")) {
      expect(stdout).toContain(
        `RESULT TestArtifact pass packages=${packageDir} skipped_subtests=1`
      );
      expect(stdout + result.stderr.toString()).toContain("fixture is unavailable");
      expect(stdout).not.toContain("fixture came back");
    } else {
      expect(stdout).toContain(`RESULT ${skipped} skip`);
    }
  }
);

test("the client refuses a remote artifact archive over 1 GiB without downloading it", () => {
  const { dir, step } = artifactJob();
  const marker = join(dir, "archive-downloaded");
  const remoteOversized = step(join(dir, "remote-oversized"), {
    ARTIFACT_SIZE: "1073741825",
    DOWNLOAD_MARKER: marker,
  });
  expect(remoteOversized.exitCode).toBe(3);
  expect(remoteOversized.stderr.toString()).toContain("artifact archive exceeds");
  expect(existsSync(marker)).toBe(false);
});

test("the client refuses a downloaded artifact archive over 1 GiB and unpacks nothing", () => {
  const { dir, bin, step } = artifactJob();
  writeFileSync(join(bin, "stat"), "#!/bin/sh\necho 1073741825\n", { mode: 0o755 });
  const oversized = step(join(dir, "oversized"));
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

// A package BUILD.bazel with a target that runs TestSecond and TestThird on the pg_stat server, as
// api_pg_stat_test runs its four, and one that names no server.
const pgStatBuild = `go_test_part(
    name = "admit_pg_stat_test",
    of = "admit_test",
    args = [
        "-test.run",
        anchored([
            "TestSecond",
            "TestThird",
        ]),
    ],
    env = {"DISPATCH_TEST_DATABASE_URL_FROM": "DISPATCH_PG_STAT_DATABASE_URL"},
    services = ["postgres_pg_stat"],
)

go_test_part(
    name = "admit_other_test",
    of = "admit_test",
    args = ["-test.run", anchored(["TestFirst"])],
)
`;

test("dry-run carries steps, environment and race into its Job", () => {
  const dir = scratch();
  const repo = checkout(dir, {
    "packages/daemon/internal/admit/BUILD.bazel": pgStatBuild,
  });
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
          containers: {
            image: string;
            securityContext: unknown;
            env: { name: string; value?: string }[];
            volumeMounts: { name: string; mountPath: string }[];
          }[];
          initContainers: {
            name: string;
            image: string;
            restartPolicy: string;
            args: string[];
            securityContext: unknown;
            env: { name: string; value?: string }[];
            volumeMounts: { name: string; mountPath: string }[];
          }[];
          volumes: { name: string; emptyDir?: { medium?: string; sizeLimit?: string } }[];
        };
      };
    };
  };
  expect(parsed.spec.template.spec.containers[0]?.image).toBe(
    "ghcr.io/cybermonklabs/legion-worker@sha256:c9d5d67bc87299644ba26e40a5353bf85643e15437de120f9c2852298e01d6b9"
  );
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
  // The worker image's /var/run/legion/private is a root-owned, empty mount point that an issue
  // pod binds each role's own private directory over, and that the leak guard copies a check
  // under whenever it is there. The Job mounts a directory of its own there, as a pod does, so a
  // test of `legion gh` or of the relay can make that copy.
  const privateMount = parsed.spec.template.spec.containers[0]?.volumeMounts.find(
    (mount) => mount.mountPath === "/var/run/legion/private"
  );
  expect(privateMount).toBeDefined();
  expect(
    parsed.spec.template.spec.volumes.find((volume) => volume.name === privateMount?.name)?.emptyDir
  ).toBeDefined();
  expect(parsed.metadata.annotations["example.org/omp-session-title"]).toBe(sessionTitle);
  expect(manifest).toContain(sessionTitle);
  expect(
    parsed.spec.template.spec.containers[0]?.env.filter((entry) => entry.name.startsWith("LEGION_"))
  ).toEqual([
    { name: "LEGION_EXAMPLE", value: callerEnv.LEGION_EXAMPLE },
    { name: "LEGION_COMPLEX", value: callerEnv.LEGION_COMPLEX },
  ]);
  const env = parsed.spec.template.spec.containers[0]?.env ?? [];
  const configText = readFileSync(join(out, "config.json"), "utf8");
  expect(env.find((entry) => entry.name === "CONFIG_SHA256")?.value).toBe(
    new Bun.CryptoHasher("sha256").update(configText).digest("hex")
  );
  expect(env.find((entry) => entry.name === "CONFIG")).toBeUndefined();
  const config = JSON.parse(configText);
  expect(config.env).toEqual(callerEnv);
  expect(config.race).toBe(true);
  // A dry run uploads nothing, so it copies no recorder and no jj into the run's input.
  expect(config.prepush_strace).toBeNull();
  expect(config.jj).toBeNull();
  // TestSecond runs on the pg_stat server in CI, so its step goes there, after the rest.
  expect(config.steps).toEqual([
    { dir: "packages/daemon", packages: ["./internal/admit"], tests: ["TestFirst"] },
    {
      dir: "packages/daemon",
      packages: ["./internal/admit"],
      tests: ["TestSecond"],
      database: "pg_stat",
    },
  ]);
  expect(config.postgres_settings).toEqual(postgresSettings);
  expect(config.postgres_pg_stat_settings).toEqual(pgStatSettings);
  // The databases are CI's, beside the tests: ci.yaml's image and password, the command line every
  // CI service runs (and the pg_stat server's, on its own port), and a 1 GiB /dev/shm each.
  const pod = parsed.spec.template.spec;
  for (const [name, args] of [
    ["postgres", postgresCommand.stdout.toString().trim().split(" ")],
    [
      "postgres-pg-stat",
      ["postgres", ...pgStatSettings.flatMap((setting) => ["-c", setting]), "-c", "port=5433"],
    ],
  ] as const) {
    const server = pod.initContainers.find((container) => container.name === name);
    expect(server?.image).toBe(ciPostgresImage);
    expect(server?.restartPolicy).toBe("Always");
    expect(server?.args).toEqual([...args]);
    expect(server?.env).toContainEqual({ name: "POSTGRES_PASSWORD", value: ciPostgresPassword });
    expect(server?.env).toContainEqual({
      name: "POSTGRES_INITDB_ARGS",
      value: `-c scram_iterations=${bazelScramIterations}`,
    });
    expect(server?.securityContext).toEqual(pod.containers[0]?.securityContext);
    const shm = server?.volumeMounts.find((mount) => mount.mountPath === "/dev/shm");
    expect(pod.volumes.find((volume) => volume.name === shm?.name)?.emptyDir).toEqual({
      medium: "Memory",
      sizeLimit: "1Gi",
    });
  }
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
  const secondConfig = JSON.parse(readFileSync(join(secondOut, "config.json"), "utf8"));
  expect(secondConfig.run).not.toBe(config.run);
});

test("a truncated session lookup falls back to the default Job title", () => {
  const dir = scratch();
  const repo = checkout(dir);
  const bin = join(dir, "bin");
  mkdirSync(bin);
  writeFileSync(join(bin, "kubectl"), "#!/bin/sh\nprintf kueue.x-k8s.io/multikueue\n", {
    mode: 0o755,
  });
  writeFileSync(join(bin, "envoy"), `#!/bin/sh\nprintf '[{"title": "unfinished'\nexit 124\n`, {
    mode: 0o755,
  });
  const out = join(dir, "out");
  const result = client(
    repo,
    [
      "--ref",
      "HEAD",
      "--step",
      "packages/daemon:.:TestFirst",
      "--session",
      "abc",
      "--dry-run",
      "--out",
      out,
    ],
    { LEGION_BUILD_JOB_SETTINGS: validSettings(dir), PATH: `${bin}:${process.env.PATH}` }
  );
  expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
    code: 0,
    stderr: "",
  });
  expect(readFileSync(join(out, "job.yaml"), "utf8")).toContain(
    'example.org/omp-session-title: "Daemon Go test Job"'
  );
});

test("the client refuses a step whose server it cannot tell", () => {
  const dir = scratch();
  // The pg_stat target's run list becomes a name the client cannot read as a list of tests.
  const repo = checkout(dir, {
    "packages/daemon/internal/admit/BUILD.bazel": pgStatBuild.replace(
      /anchored\(\[[^\]]*\]\)/,
      "SECOND_TESTS"
    ),
  });
  const result = client(
    repo,
    [
      "--ref",
      "HEAD",
      "--step",
      "packages/daemon:./internal/admit:TestFirst",
      "--session",
      "abc",
      "--dry-run",
      "--out",
      join(dir, "out"),
    ],
    { LEGION_BUILD_JOB_SETTINGS: validSettings(dir) }
  );
  expect(result.exitCode).toBe(2);
  expect(result.stderr.toString()).toContain("cannot read the tests of admit_pg_stat_test");
  expect(result.stderr.toString()).toContain("cannot tell which server CI runs");
});

test("the client refuses pg_stat routing hidden inside an unsupported BUILD target", () => {
  const dir = scratch();
  const repo = checkout(dir, {
    "packages/daemon/internal/admit/BUILD.bazel":
      'custom_test(name = "stats", services = ["postgres_pg_stat"])\n',
  });
  const result = client(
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
      join(dir, "out"),
    ],
    { LEGION_BUILD_JOB_SETTINGS: validSettings(dir) }
  );
  expect(result.exitCode).toBe(2);
  expect(result.stderr.toString()).toContain("pg_stat routing outside a supported go_test_part");
});

test("a package named with a trailing slash or as . routes its pg_stat tests, and a pattern is refused", () => {
  const dir = scratch();
  const repo = checkout(dir, {
    "packages/daemon/BUILD.bazel": pgStatBuild,
    "packages/daemon/internal/admit/BUILD.bazel": pgStatBuild,
  });
  const bin = join(dir, "bin");
  mkdirSync(bin);
  writeFileSync(join(bin, "kubectl"), "#!/bin/sh\nprintf kueue.x-k8s.io/multikueue\n", {
    mode: 0o755,
  });
  const settings = validSettings(dir);
  const dryRun = (packages: string, out: string) =>
    client(
      repo,
      [
        "--ref",
        "HEAD",
        "--step",
        `packages/daemon:${packages}:TestFirst,TestSecond`,
        "--session",
        "abc",
        "--dry-run",
        "--out",
        out,
      ],
      { LEGION_BUILD_JOB_SETTINGS: settings, PATH: `${bin}:${process.env.PATH}` }
    );
  for (const packages of ["./internal/admit/", "."]) {
    const out = join(dir, `out-${packages.replaceAll("/", "_")}`);
    const result = dryRun(packages, out);
    expect(result.stderr.toString()).toBe("");
    expect(result.exitCode).toBe(0);
    expect(JSON.parse(readFileSync(join(out, "config.json"), "utf8")).steps).toEqual([
      { dir: "packages/daemon", packages: [packages], tests: ["TestFirst"] },
      { dir: "packages/daemon", packages: [packages], tests: ["TestSecond"], database: "pg_stat" },
    ]);
  }
  for (const packages of ["./...", "./internal/..."]) {
    const result = dryRun(packages, join(dir, `out-${packages.replaceAll("/", "_")}`));
    expect(result.exitCode).toBe(2);
    expect(result.stderr.toString()).toContain(`${packages} is a pattern`);
  }
});

test("the client selects CLI fixtures for normalized package paths and imports", () => {
  const dir = scratch();
  const repo = checkout(dir, {
    "packages/daemon/cmd/legion/BUILD.bazel": "# no pg_stat tests\n",
    "packages/daemon/go.mod": 'module "example.test/daem\\u006fn"\r\n\r\ngo 1.24\r\n',
  });
  const bin = join(dir, "bin");
  mkdirSync(bin);
  writeFileSync(join(bin, "kubectl"), "#!/bin/sh\nprintf kueue.x-k8s.io/multikueue\n", {
    mode: 0o755,
  });
  const out = join(dir, "out");
  const result = client(
    repo,
    [
      "--ref",
      "HEAD",
      "--session",
      "abc",
      "--dry-run",
      "--out",
      out,
      "--step",
      "packages/daemon:./internal/intake:TestFixture",
      "--step",
      "packages/daemon/:../daemon/cmd//legion/:TestFixture",
      "--step",
      "packages/envoy:example.test/daemon/cmd/legion:TestFixture",
    ],
    { LEGION_BUILD_JOB_SETTINGS: validSettings(dir), PATH: `${bin}:${process.env.PATH}` }
  );
  expect(result.exitCode, result.stderr.toString()).toBe(0);
  expect(JSON.parse(readFileSync(join(out, "config.json"), "utf8")).steps).toEqual([
    { dir: "packages/daemon", packages: ["./internal/intake"], tests: ["TestFixture"] },
    {
      dir: "packages/daemon",
      packages: ["../daemon/cmd//legion/"],
      tests: ["TestFixture"],
      legion_fixtures: true,
    },
    {
      dir: "packages/envoy",
      packages: ["example.test/daemon/cmd/legion"],
      tests: ["TestFixture"],
      legion_fixtures: true,
    },
  ]);
});

test("the client routes a pg_stat step whose environment comes from dict() in the tested patch", () => {
  const dir = scratch();
  const buildFile = "packages/daemon/internal/admit/BUILD.bazel";
  const env = 'env = {"DISPATCH_TEST_DATABASE_URL_FROM": "DISPATCH_PG_STAT_DATABASE_URL"}';
  const repo = checkout(dir, {
    [buildFile]: pgStatBuild.replace(env, "env = {}").replace('["postgres_pg_stat"]', "[]"),
  });
  writeFileSync(
    join(repo, buildFile),
    pgStatBuild.replace(
      env,
      'env = dict(_API_ENV, DISPATCH_TEST_DATABASE_URL_FROM = "DISPATCH_PG_STAT_DATABASE_URL")'
    )
  );
  const patch = join(dir, "pg-stat.patch");
  writeFileSync(patch, `${fixtureGit(repo, ["diff", "--", buildFile])}\n`);
  const bin = join(dir, "bin");
  mkdirSync(bin);
  writeFileSync(join(bin, "kubectl"), "#!/bin/sh\nprintf kueue.x-k8s.io/multikueue\n", {
    mode: 0o755,
  });
  const out = join(dir, "out");
  const result = client(
    repo,
    [
      "--ref",
      "HEAD",
      "--step",
      "packages/daemon:./internal/admit:TestFirst,TestSecond",
      "--patch",
      patch,
      "--session",
      "abc",
      "--session-title",
      "fixture",
      "--dry-run",
      "--out",
      out,
    ],
    { LEGION_BUILD_JOB_SETTINGS: validSettings(dir), PATH: `${bin}:${process.env.PATH}` }
  );
  expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
    code: 0,
    stderr: "",
  });
  expect(JSON.parse(readFileSync(join(out, "config.json"), "utf8")).steps).toEqual([
    { dir: "packages/daemon", packages: ["./internal/admit"], tests: ["TestFirst"] },
    {
      dir: "packages/daemon",
      packages: ["./internal/admit"],
      tests: ["TestSecond"],
      database: "pg_stat",
    },
  ]);
});

test("a whole-package step runs each test Go lists on its server", () => {
  const dir = scratch();
  const bin = join(dir, "bin");
  mkdirSync(bin);
  writeFileSync(join(bin, "kubectl"), "#!/bin/sh\nprintf kueue.x-k8s.io/multikueue\n", {
    mode: 0o755,
  });
  writeFileSync(
    join(bin, "gcloud"),
    `#!/bin/bash\nshift 2; if [ "$1" = --recursive ]; then shift; cp -R "$1" "$2"; else cp "$1" "$2"; fi`,
    { mode: 0o755 }
  );
  fakePostgres(bin);
  const repo = checkout(dir, {
    "packages/daemon/internal/admit/BUILD.bazel": pgStatBuild,
    "packages/daemon/internal/admit/admit.go": "package admit\n",
    "packages/daemon/internal/admit/admit_test.go": `package admit
import ("os"; "testing")
func TestFirst(t *testing.T) {
  if os.Getenv("DISPATCH_TEST_DATABASE_URL_FROM") != "" { t.Fatal("wrong server") }
}
func TestSecond(t *testing.T) {
  if os.Getenv("DISPATCH_TEST_DATABASE_URL_FROM") != "DISPATCH_PG_STAT_DATABASE_URL" { t.Fatal("wrong server") }
}
func FuzzInventory(f *testing.F) {
  f.Add("seed")
  f.Fuzz(func(t *testing.T, seed string) { t.Skip("fixture skip") })
}
func Example() {
  // Output:
}
func BenchmarkUnselected(b *testing.B) {}
`,
    "packages/daemon/internal/admit/external_test.go": `package admit_test
import "testing"
func TestNeverInACallersStaleList(t *testing.T) {}
`,
    "packages/daemon/internal/admit/excluded_test.go": `//go:build never_in_this_job

package admit
import "testing"
func TestNotInThisBuild(t *testing.T) { t.Fatal("wrong build") }
`,
  });
  const env = { ...process.env, GOWORK: "off", PATH: `${bin}:${process.env.PATH}` };
  const out = join(dir, "out");
  const rendered = client(
    repo,
    [
      "--ref",
      "HEAD",
      "--step",
      "packages/daemon:./internal/admit:*",
      "--session",
      "abc",
      "--session-title",
      "fixture",
      "--dry-run",
      "--no-nats",
      "--out",
      out,
    ],
    { ...env, LEGION_BUILD_JOB_SETTINGS: validSettings(dir) }
  );
  expect({ code: rendered.exitCode, stderr: rendered.stderr.toString() }).toEqual({
    code: 0,
    stderr: "",
  });
  const go = Bun.which("go");
  if (!go) throw new Error("Go is required");
  // Leave the inventory intact but elide one test result, even when the Go command exits zero.
  writeFileSync(
    join(bin, "go"),
    `#!/bin/bash
set -o pipefail
if [ "\${DROP_RESULT:-}" = yes ] && [ "$3" = test ] && [ "$4" = -json ]; then
  ${JSON.stringify(go)} "$@" | jq -c 'select(.Test != "FuzzInventory")'
else
  exec ${JSON.stringify(go)} "$@"
fi
`,
    { mode: 0o755 }
  );
  const dropped = join(dir, "dropped");
  mkdirSync(dropped);
  const control = Bun.spawnSync(
    ["bash", runner, join(out, "config.json"), join(dir, "red"), dropped, join(dir, "work-red")],
    { cwd: repo, env: { ...env, DROP_RESULT: "yes" }, stdout: "pipe", stderr: "pipe" }
  );
  expect({ code: control.exitCode, stderr: control.stderr.toString() }).toEqual({
    code: 0,
    stderr: "",
  });
  expect(JSON.parse(readFileSync(join(dropped, "run.json"), "utf8")).step_exit_codes).toEqual([0]);
  expect(readFileSync(join(dropped, "verdict.tsv"), "utf8")).toContain(
    "1\tFuzzInventory\tMISSING\tnone\n"
  );
  const remote = join(dir, "remote");
  mkdirSync(remote);
  const result = Bun.spawnSync(
    ["bash", runner, join(out, "config.json"), join(dir, "result"), remote, join(dir, "work")],
    { cwd: repo, env, stdout: "pipe", stderr: "pipe" }
  );
  expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
    code: 0,
    stderr: "",
  });
  const run = JSON.parse(readFileSync(join(remote, "run.json"), "utf8"));
  expect(run.step_exit_codes).toEqual([0]);
  expect(run.skipped_subtests).toEqual([{ step: 1, test: "FuzzInventory", count: 1 }]);
  const verdict = readFileSync(join(remote, "verdict.tsv"), "utf8").trimEnd().split("\n").sort();
  expect(verdict).toEqual([
    "1\tExample\tPASS\t./internal/admit",
    "1\tFuzzInventory\tPASS\t./internal/admit",
    "1\tTestFirst\tPASS\t./internal/admit",
    "1\tTestNeverInACallersStaleList\tPASS\t./internal/admit",
    "1\tTestSecond\tPASS\t./internal/admit",
  ]);
});

test.each([
  ["wrong package", "Go reported a terminal event from the wrong package"],
  ["duplicate result", "Go reported a duplicate terminal event"],
  ["extra result", "Go ran tests outside the whole-package inventory"],
  ["empty inventory", "Go listed no tests"],
  ["duplicate inventory name", "Go listed duplicate test names"],
  ["two inventory packages", "Go did not list tests for exactly one package"],
] as const)("the whole-package runner refuses %s", (fault, diagnostic) => {
  const dir = scratch();
  const bin = join(dir, "bin");
  const out = join(dir, "out");
  const remote = join(dir, "remote");
  mkdirSync(bin);
  mkdirSync(remote);
  fakePostgres(bin);
  const event = {
    Action: "pass",
    Package: "example.test/daemon/target",
    Test: "TestWanted",
  };
  const events =
    fault === "wrong package"
      ? [{ ...event, Package: "example.test/daemon/other" }]
      : fault === "duplicate result"
        ? [event, event]
        : fault === "extra result"
          ? [event, { ...event, Test: "TestExtra" }]
          : [event];
  const start = { Action: "start", Package: event.Package };
  const listedTest = { Action: "output", Package: event.Package, Output: "TestWanted\n" };
  const listed = fault === "empty inventory" ? [] : [listedTest];
  if (fault === "duplicate inventory name") listed.push(listedTest);
  const records: { Action: string; Package: string; Output?: string }[] = [
    start,
    ...listed,
    { ...start, Action: "pass" },
  ];
  if (fault === "two inventory packages") {
    const Package = "example.test/daemon/other";
    records.push(
      { Action: "start", Package },
      { Action: "output", Package, Output: "TestOther\n" },
      { Action: "pass", Package }
    );
  }
  const listingJson = records.map((row) => JSON.stringify(row)).join("\n");
  const eventsJson = events.map((row) => JSON.stringify(row)).join("\n");
  writeFileSync(
    join(bin, "go"),
    `#!/bin/bash
case " $* " in
  *" mod edit "*) echo '{"Module":{"Path":"example.test/daemon"}}';;
  *" -list "*)
    case " $* " in
      *" -json "*) printf '%s\\n' '${listingJson}';;
      *) printf '%s' '${listed[0]?.Output ?? ""}';;
    esac;;
  *) printf '%s\\n' '${eventsJson}';;
esac
`,
    { mode: 0o755 }
  );
  writeFileSync(join(bin, "gcloud"), '#!/bin/bash\nshift 2; cp "$1" "$2"\n', { mode: 0o755 });
  const config = join(dir, "config.json");
  writeFileSync(
    config,
    JSON.stringify({
      ...postgresConfig,
      nats: false,
      race: false,
      timeout: "1m",
      steps: [
        {
          dir: ".",
          packages: ["./target"],
          whole_package: true,
          tests: [],
          pg_stat_tests: [],
        },
      ],
    })
  );
  const result = Bun.spawnSync(["bash", runner, config, out, remote, join(dir, "work")], {
    cwd: dir,
    env: { ...process.env, PATH: `${bin}:${process.env.PATH}` },
    stdout: "pipe",
    stderr: "pipe",
  });
  expect(result.exitCode, result.stderr.toString()).toBe(3);
  expect(result.stderr.toString()).toContain(diagnostic);
  expect(existsSync(join(out, "verdict.tsv"))).toBe(false);
  expect(existsSync(join(remote, "verdict.tsv"))).toBe(false);
});

test.each(["matching", "wrong"] as const)("a step the client splits in two: %s verdict", (kind) => {
  const dir = scratch();
  const repo = checkout(dir, { "packages/daemon/internal/admit/BUILD.bazel": pgStatBuild });
  const bin = join(dir, "bin");
  const fixture = join(dir, "remote");
  const out = join(dir, "out");
  mkdirSync(bin);
  mkdirSync(join(fixture, "artifacts"), { recursive: true });
  writeFileSync(join(fixture, "artifacts/evidence.txt"), "step evidence\n");
  writeFileSync(
    join(fixture, "verdict.tsv"),
    `1\tTestFirst\tPASS\t./internal/admit\n2\t${kind === "matching" ? "TestSecond" : "TestOther"}\tPASS\t./internal/admit\n`
  );
  writeFileSync(join(fixture, "run.json"), '{"step_exit_codes":[0,0]}\n');
  for (const step of [1, 2]) {
    writeFileSync(join(fixture, `step-${step}.log`), `step ${step}\n`);
    writeFileSync(join(fixture, `step-${step}.stderr.log`), "");
  }
  const packed = Bun.spawnSync(
    ["tar", "-C", fixture, "-cf", join(fixture, "artifacts.tar"), "artifacts"],
    { stdout: "pipe", stderr: "pipe" }
  );
  expect(packed.exitCode).toBe(0);
  writeFileSync(
    join(bin, "kubectl"),
    `#!/bin/bash
case "$*" in
  *--dry-run=server*) printf kueue.x-k8s.io/multikueue;;
  *"get job"*) printf '{"status":{"failed":0,"conditions":[{"type":"Complete","status":"True"}]}}';;
  *) printf job;;
esac
`,
    { mode: 0o755 }
  );
  // The fixture bucket accepts refreshes of the pinned cache inputs and serves the step outputs.
  writeFileSync(
    join(bin, "gcloud"),
    `#!/bin/bash
${straceAnswers}case "$1 $2 $3 $4" in
  "storage objects update gs://example/out/builds/infra/legion-snapshot/"*|"storage objects update gs://example/out/builds/infra/gomodcache/"*)
    [[ $# -eq 6 && $5 =~ ^${customTimeFlag.source}$ && $6 = --if-generation-match=7 ]]
    exit $?;;
esac
case "$*" in
  "storage objects describe gs://example/in/builds/infra/"*" --format=value(generation)") echo 1;;
  "storage objects describe gs://example/out/builds/infra/"*"/artifacts.tar --format=value(size)") stat -c %s "$FIXTURE/artifacts.tar";;
  "storage cp --if-generation-match=0 "*)
    [ "$#" -eq 5 ] || exit 2
    case "$last" in
      gs://example/in/builds/infra/*/legion.pack|gs://example/in/builds/infra/*/tools.tar|gs://example/in/builds/infra/*/config.json) exit 0;;
      *) exit 2;;
    esac;;
  "storage cp "*)
    [ "$#" -eq 4 ] || exit 2
    [[ $4 != gs://example/out/builds/infra/*/run.json ]] || exit 0
    case "$3" in
      gs://example/out/builds/infra/*) cp "$FIXTURE/\${3##*/}" "$4";;
      *) exit 2;;
    esac;;
  *) exit 2;;
esac
`,
    { mode: 0o755 }
  );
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
      out,
    ],
    {
      LEGION_BUILD_JOB_SETTINGS: validSettings(dir),
      FIXTURE: fixture,
      PATH: `${bin}:${process.env.PATH}`,
    }
  );
  if (kind === "wrong") {
    expect(result.exitCode).toBe(3);
    expect(result.stderr.toString()).toContain("verdict does not match the requested tests");
    expect(result.stdout.toString()).not.toContain("VERDICT");
    return;
  }
  expect(result.stderr.toString()).toBe("");
  expect(result.exitCode).toBe(0);
  expect(result.stdout.toString()).toContain("VERDICT pass");
  expect(readFileSync(join(out, "step-1.log"), "utf8")).toBe("step 1\n");
  expect(readFileSync(join(out, "step-2.log"), "utf8")).toBe("step 2\n");
});

// The defaults come from the runs that took them, 2026-12-14 to 2026-12-20 (daemon-go-job.sh's
// header); a caller that needs more passes its own.
test("dry-run requests the measured defaults, and --cpu, --memory and --disk replace them", () => {
  const dir = scratch();
  const repo = checkout(dir);
  const bin = join(dir, "bin");
  mkdirSync(bin);
  writeFileSync(join(bin, "kubectl"), "#!/bin/sh\nprintf kueue.x-k8s.io/multikueue\n", {
    mode: 0o755,
  });
  const settings = validSettings(dir);
  type Manifest = {
    spec: {
      template: {
        spec: {
          volumes: { name: string; emptyDir?: { sizeLimit?: string } }[];
          containers: {
            name: string;
            resources: { requests: Record<string, string>; limits: Record<string, string> };
          }[];
        };
      };
    };
  };
  const render = (name: string, extra: string[]) => {
    const out = join(dir, name);
    const result = client(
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
        ...extra,
        "--out",
        out,
      ],
      { LEGION_BUILD_JOB_SETTINGS: settings, PATH: `${bin}:${process.env.PATH}` }
    );
    expect(result.stderr.toString()).toBe("");
    expect(result.exitCode).toBe(0);
    const pod = (Bun.YAML.parse(readFileSync(join(out, "job.yaml"), "utf8")) as Manifest).spec
      .template.spec;
    const test = pod.containers.find((container) => container.name === "test");
    return {
      requests: test?.resources.requests,
      limits: test?.resources.limits,
      scratch: pod.volumes.find((volume) => volume.name === "scratch")?.emptyDir?.sizeLimit,
    };
  };
  const shape = (cpu: string, memory: string, disk: string, scratch: string) => {
    const amounts = { cpu, memory, "ephemeral-storage": disk };
    return { requests: amounts, limits: amounts, scratch };
  };
  expect(render("defaults", [])).toEqual(shape("8", "32Gi", "20Gi", "18Gi"));
  expect(render("race", ["--race"])).toEqual(shape("8", "32Gi", "20Gi", "18Gi"));
  expect(render("memory-race", ["--memory", "24Gi", "--race"])).toEqual(
    shape("8", "24Gi", "20Gi", "18Gi")
  );
  // The smallest and largest disk the client takes; scratch keeps 2 GiB out of each.
  expect(render("smallest-disk", ["--disk", "3Gi"])).toEqual(shape("8", "32Gi", "3Gi", "1Gi"));
  expect(render("largest-disk", ["--disk", "9999Gi"])).toEqual(
    shape("8", "32Gi", "9999Gi", "9997Gi")
  );
  expect(render("larger", ["--cpu", "16", "--memory", "40Gi", "--disk", "50Gi"])).toEqual(
    shape("16", "40Gi", "50Gi", "48Gi")
  );
});

test("the client refuses a --disk that is not a whole number of GiB from 3 to 9999", () => {
  // 9223372036854775807Gi fits Bash's arithmetic, but Kubernetes caps it at the same byte count as
  // its scratch volume, which would leave nothing outside scratch.
  for (const disk of [
    "30G",
    "31.5Gi",
    "031Gi",
    "2Gi",
    "0Gi",
    "Gi",
    "10000Gi",
    "9223372036854775807Gi",
  ]) {
    const result = run(
      "--ref",
      "HEAD",
      "--step",
      "packages/daemon:./internal/admit:TestFirst",
      "--disk",
      disk,
      "--out",
      "/nonexistent"
    );
    expect(result.exitCode).toBe(2);
    expect(result.stderr.toString()).toContain("--disk must be whole GiB");
  }
});

test("the client refuses an empty --memory rather than taking a default", () => {
  const result = run(
    "--ref",
    "HEAD",
    "--step",
    "packages/daemon:./internal/admit:TestFirst",
    "--memory",
    "",
    "--race",
    "--out",
    "/nonexistent"
  );
  expect(result.exitCode).toBe(2);
  expect(result.stderr.toString()).toContain("--memory is not a quantity");
});

/** The nats-server a REF's packages/envoy/go.mod names: the version its require gives, where it
 *  has one, and the module and version its replace gives where it has one. */
interface NatsPin {
  version?: string;
  replacement?: string;
}

/** packages/envoy/go.mod's pin where it replaces nats-server with the fork. */
const forkPin: NatsPin = {
  version: "v2.15.4",
  replacement: "github.com/sjawhar/nats-server/v2 v2.0.0-20261220173909-151face59cee",
};

/** A checkout at `dir`/ref that holds nothing but packages/envoy's go.mod, which names `pin`, and
 *  its go.sum. Returns its path and the two files' text. */
function envoyCheckout(dir: string, pin: NatsPin) {
  const ref = join(dir, "ref");
  const goMod =
    "module github.com/sjawhar/envoy\n\ngo 1.27.3\n" +
    (pin.version ? `\nrequire github.com/nats-io/nats-server/v2 ${pin.version}\n` : "") +
    (pin.replacement ? `\nreplace github.com/nats-io/nats-server/v2 => ${pin.replacement}\n` : "");
  const goSum = pin.version
    ? `github.com/nats-io/nats-server/v2 ${pin.version}/go.mod h1:fixture=\n`
    : "github.com/klauspost/compress v1.21.0/go.mod h1:fixture=\n";
  mkdirSync(join(ref, "packages/envoy"), { recursive: true });
  writeFileSync(join(ref, "packages/envoy/go.mod"), goMod);
  writeFileSync(join(ref, "packages/envoy/go.sum"), goSum);
  return { ref, goMod, goSum };
}

/**
 * Lines for a `go` stand-in that answer the runner's nats-server build of `pin` and keep what the
 * build received in `dir`/nats-build. `go mod edit -json <file>` prints the module, requires and
 * replaces of <file> as Go's JSON names them, and `go mod edit -require=<module>@<version> <file>`
 * sets <module>'s require in <file> to <version>, adding one where <file> has none; each writes its
 * arguments as a line of edits.
 * `go -C <module> build -modfile=<file> -o <path> <package>` writes its arguments to args, its
 * CGO_ENABLED, GOWORK and GOFLAGS to env, the path -modfile names to modfile, that file and the
 * go.sum beside it, as the build found them, to go.mod and go.sum, and the version that file
 * requires nats-server at to version. It then adds a line to each file, as -mod=mod adds a
 * requirement and its sum, and writes at <path> a stand-in server. The server answers --version
 * with the version the build read; started, it writes its own path to started and prints the lines
 * the runner reads its readiness and ports from. `go version -m <path>` prints the build
 * information Go records in a server built from that version, replaced as `pin` says.
 * `go -C <dir> env GOVERSION` prints GO_RELEASE, go1.27.3 where it is unset, and adds
 * `<dir> GOWORK=<GOWORK>` to release-reads.
 */
function natsBuild(dir: string, pin: NatsPin): string {
  const record = join(dir, "nats-build");
  const at = (name: string) => JSON.stringify(join(record, name));
  mkdirSync(record, { recursive: true });
  writeFileSync(
    join(record, "server"),
    `#!/bin/sh
if [ "$1" = --version ]; then echo "nats-server: $(cat ${at("version")})"; exit 0; fi
printf '%s\\n' "$0" > ${at("started")}
echo 'Starting http monitor on 127.0.0.1:8222'
echo 'Listening for client connections on 127.0.0.1:4222'
echo 'Server is ready'
exec sleep 30
`,
    { mode: 0o755 }
  );
  writeFileSync(
    join(record, "build-info"),
    [
      "\tpath\tgithub.com/nats-io/nats-server/v2",
      pin.replacement
        ? `\tmod\tgithub.com/nats-io/nats-server/v2\t@VERSION@\t\n\t=>\t${pin.replacement.replace(" ", "\t")}\th1:fork=`
        : "\tmod\tgithub.com/nats-io/nats-server/v2\t@VERSION@\th1:release=",
      "\tdep\tgithub.com/klauspost/compress\tv1.21.0\th1:compress=",
      "\tbuild\tCGO_ENABLED=1",
      "",
    ].join("\n")
  );
  return `if [ "\${1-}" = -C ] && [ "\${3-}" = env ] && [ "\${4-}" = GOVERSION ] && [ "$#" -eq 4 ]; then
  printf '%s GOWORK=%s\\n' "$2" "\${GOWORK-unset}" >> ${at("release-reads")}
  printf '%s\\n' "\${GO_RELEASE:-go1.27.3}"; exit 0
fi
if [ "\${1-}" = version ] && [ "\${2-}" = -m ]; then printf '%s: go1.27.3\\n' "$3"; sed "s/@VERSION@/$(cat ${at("version")})/" ${at("build-info")}; exit 0; fi
if [ "\${1-}" = mod ] && [ "\${2-}" = edit ] && [ "$#" -eq 4 ]; then
  printf '%s\\n' "$*" >> ${at("edits")}
  case $3 in
    -json)
      jq -nR '[inputs | [splits(" +")]] as $lines | def rows($kind): [$lines[] | select(.[0] == $kind)];
        def list: if . == [] then null else . end;
        {Module: {Path: rows("module")[0][1]},
         Require: (rows("require") | map({Path: .[1], Version: .[2]}) | list),
         Replace: (rows("replace") | map({Old: {Path: .[1]}, New: {Path: .[3], Version: .[4]}}) | list)}' "$4" ;;
    -require=*@*)
      wanted=\${3#-require=}
      if grep -q "^require \${wanted%@*} " "$4"; then
        sed -i "s|^require \${wanted%@*} .*|require \${wanted%@*} \${wanted#*@}|" "$4"
      else
        printf 'require %s %s\\n' "\${wanted%@*}" "\${wanted#*@}" >> "$4"
      fi ;;
    *) echo "the stand-in answers no go $*" >&2; exit 2 ;;
  esac
  exit 0
fi
if [ "\${1-}" = -C ] && [ "\${3-}" = build ]; then
  printf '%s\\n' "$*" > ${at("args")}
  printf 'CGO_ENABLED=%s GOWORK=%s GOFLAGS=%s\\n' "\${CGO_ENABLED-unset}" "\${GOWORK-unset}" "\${GOFLAGS-unset}" > ${at("env")}
  out='' modfile=''
  while [ "$#" -gt 0 ]; do
    case $1 in -o) out=$2; shift ;; -modfile=*) modfile=\${1#-modfile=} ;; esac
    shift
  done
  printf '%s\\n' "$modfile" > ${at("modfile")}
  cp "$modfile" ${at("go.mod")}
  cp "\${modfile%.mod}.sum" ${at("go.sum")}
  awk '$1 == "require" && $2 == "github.com/nats-io/nats-server/v2" { print $3 }' "$modfile" > ${at("version")}
  echo 'require example.test/added v1.0.0' >> "$modfile"
  echo 'example.test/added v1.0.0 h1:added=' >> "\${modfile%.mod}.sum"
  cp ${at("server")} "$out"
  exit 0
fi`;
}

/** Runs the runner from tools.tar with NATS on and one step, on an x86_64 node, where the
 *  configuration names the client's copy of the nats-server in the bucket, held to its digest when
 *  `valid` and to another otherwise. The go stand-in touches BUILD_MARKER where it is asked to build
 *  the server, which a run with a copy must not do. */
function runWithNatsCopy(valid: boolean) {
  const dir = scratch();
  const bin = join(dir, "bin");
  const remote = join(dir, "remote");
  const out = join(dir, "out");
  const work = join(dir, "work");
  mkdirSync(bin);
  mkdirSync(remote);
  fakePostgres(bin);
  writeFileSync(join(bin, "uname"), "#!/bin/sh\necho x86_64\n", { mode: 0o755 });
  writeFileSync(
    join(bin, "go"),
    `#!/bin/bash
if [ "$1" = -C ] && [ "$3" = build ]; then touch "$BUILD_MARKER"; exit 1; fi
if [[ "$*" == *"mod edit -json"* ]]; then echo '{"Module":{"Path":"example.test/daemon"}}'; exit 0; fi
echo ran > "$LEGION_GO_JOB_ARTIFACTS/go-ran.txt"
echo '{"Action":"pass","Package":"example.test/daemon/internal/intake","Test":"TestFake"}'
`,
    { mode: 0o755 }
  );
  const binary = join(dir, "stored-nats-server");
  const contents = `#!/bin/sh
echo 'Starting http monitor on 127.0.0.1:8222'
echo 'Listening for client connections on 127.0.0.1:4222'
echo 'Server is ready'
exec sleep 30
`;
  writeFileSync(binary, contents);
  const digest = new Bun.CryptoHasher("sha256").update(contents).digest("hex");
  const object = "gs://example/shared/nats-server";
  writeFileSync(
    join(bin, "gcloud"),
    `#!/bin/bash
shift 2
if [ "$1" = "${object}#42" ]; then
  echo "$1" > "$COPY_MARKER"
  cp "$NATS_COPY" "$2"
elif [ "$1" = --recursive ]; then
  cp -R "$2" "$3"
else
  cp "$1" "$2"
fi
`,
    { mode: 0o755 }
  );
  const config = join(dir, "config.json");
  writeFileSync(
    config,
    JSON.stringify({
      env: {},
      nats: true,
      race: false,
      timeout: "60m",
      ...postgresConfig,
      steps: [{ dir: "packages/daemon", packages: ["./internal/intake"], tests: ["TestFake"] }],
      nats_server: { object, generation: "42", sha256: valid ? digest : "e".repeat(64) },
    })
  );
  const staged = stagedRunner(dir);
  const buildMarker = join(dir, "build-called");
  const copyMarker = join(dir, "copy-called");
  const result = Bun.spawnSync(["bash", staged, config, out, remote, work], {
    // A checkout without the NATS image helper, so the runner builds none (the helper's own test).
    cwd: dir,
    env: {
      ...process.env,
      NATS_COPY: binary,
      COPY_MARKER: copyMarker,
      BUILD_MARKER: buildMarker,
      PATH: `${bin}:${process.env.PATH}`,
    },
    stdout: "pipe",
    stderr: "pipe",
  });
  return { result, out, remote, work, buildMarker, copyMarker, contents, object };
}

test("the runner uses the configured nats-server copy without building one", () => {
  const { result, remote, work, buildMarker, copyMarker, contents, object } = runWithNatsCopy(true);
  expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
    code: 0,
    stderr: "",
  });
  expect(readFileSync(copyMarker, "utf8")).toBe(`${object}#42\n`);
  expect(existsSync(buildMarker)).toBe(false);
  expect(readFileSync(join(work, "bin/nats-server"), "utf8")).toBe(contents);
  expect(readFileSync(join(remote, "artifacts/go-ran.txt"), "utf8")).toBe("ran\n");
  expect(readFileSync(join(remote, "verdict.tsv"), "utf8")).toBe(
    "1\tTestFake\tPASS\t./internal/intake\n"
  );
});

test("the runner refuses a configured nats-server copy with the wrong digest before any step", () => {
  const { result, out, remote, work, buildMarker, copyMarker, object } = runWithNatsCopy(false);
  expect(result.exitCode).toBe(3);
  expect(result.stderr.toString()).toContain("the nats-server copy is not the binary of sha256");
  expect(readFileSync(copyMarker, "utf8")).toBe(`${object}#42\n`);
  expect(existsSync(buildMarker)).toBe(false);
  expect(existsSync(join(work, "bin/nats-server"))).toBe(false);
  expect(existsSync(join(out, "artifacts/go-ran.txt"))).toBe(false);
  expect(existsSync(join(remote, "verdict.tsv"))).toBe(false);
});

test("a nats-server packages/envoy/go.mod names that Go cannot build stops the runner before any step", () => {
  const dir = scratch();
  const bin = join(dir, "bin");
  const out = join(dir, "out");
  const remote = join(dir, "remote");
  mkdirSync(bin);
  mkdirSync(remote);
  fakePostgres(bin);
  // The go stand-in fails the build, and reads packages/envoy's go.mod for the runner as
  // natsBuild's does, so the runner sees the fork's replace the checkout's go.mod holds.
  writeFileSync(
    join(bin, "go"),
    `#!/bin/bash
if [ "$1" = -C ] && [ "$3" = build ]; then
  echo 'go: downloading github.com/sjawhar/nats-server/v2 v2.0.0-20261220173909-151face59cee'
  echo 'go: github.com/sjawhar/nats-server/v2@v2.0.0-20261220173909-151face59cee: unknown revision' >&2
  exit 1
fi
${natsBuild(dir, forkPin)}
if [[ "$*" == *"mod edit -json"* ]]; then echo '{"Module":{"Path":"example.test/daemon"}}'; exit 0; fi
echo ran > "$LEGION_GO_JOB_ARTIFACTS/go-ran.txt"
`,
    { mode: 0o755 }
  );
  writeFileSync(
    join(bin, "gcloud"),
    '#!/bin/bash\nshift 2; if [ "$1" = --recursive ]; then shift; cp -R "$1" "$2"; else cp "$1" "$2"; fi',
    { mode: 0o755 }
  );
  const { ref } = envoyCheckout(dir, forkPin);
  const config = join(dir, "run.json");
  writeFileSync(
    config,
    JSON.stringify({
      env: {},
      nats: true,
      race: false,
      timeout: "60m",
      ...postgresConfig,
      steps: [{ dir: "packages/daemon", packages: ["./internal/intake"], tests: ["TestFake"] }],
    })
  );
  const work = join(dir, "work");
  const result = Bun.spawnSync(["bash", stagedRunner(dir), config, out, remote, work], {
    cwd: ref,
    env: { ...process.env, PATH: `${bin}:${process.env.PATH}` },
    stdout: "pipe",
    stderr: "pipe",
  });
  expect(result.exitCode).toBe(3);
  expect(result.stderr.toString()).toBe(
    "go: downloading github.com/sjawhar/nats-server/v2 v2.0.0-20261220173909-151face59cee\n" +
      "go: github.com/sjawhar/nats-server/v2@v2.0.0-20261220173909-151face59cee: unknown revision\n" +
      "the nats-server packages/envoy/go.mod names could not be built (above)\n"
  );
  expect(existsSync(join(work, "bin", "nats-server"))).toBe(false);
  expect(existsSync(join(out, "step-1.log"))).toBe(false);
  expect(existsSync(join(out, "artifacts", "go-ran.txt"))).toBe(false);
});
test("a step list past the 128 KiB argument limit reaches the Job's configuration whole", () => {
  const dir = scratch();
  const repo = checkout(dir);
  const bin = join(dir, "bin");
  mkdirSync(bin);
  writeFileSync(join(bin, "kubectl"), "#!/bin/sh\nprintf kueue.x-k8s.io/multikueue\n", {
    mode: 0o755,
  });
  // Each step stays under the limit, as one argument must; together they pass it.
  const steps = Array.from({ length: 5 }, (_, step) =>
    Array.from(
      { length: 800 },
      (_, index) => `TestAStepListLongerThanOneArgumentMayBe_${step}_${index}`
    )
  );
  const listed = steps.flat();
  expect(listed.join(",").length).toBeGreaterThan(128 * 1024);
  const out = join(dir, "out");
  const result = client(
    repo,
    [
      "--ref",
      "HEAD",
      ...steps.flatMap((tests) => [
        "--step",
        `packages/daemon:./internal/admit:${tests.join(",")}`,
      ]),
      "--session",
      "abc",
      "--dry-run",
      "--out",
      out,
    ],
    { LEGION_BUILD_JOB_SETTINGS: validSettings(dir), PATH: `${bin}:${process.env.PATH}` }
  );
  expect(result.stderr.toString()).toBe("");
  expect(result.exitCode).toBe(0);
  const config = JSON.parse(readFileSync(join(out, "config.json"), "utf8"));
  expect(config.steps.flatMap((step: { tests: string[] }) => step.tests)).toEqual(listed);
  // The client checks each of the 4,000 names in bash, which takes seconds on a busy runner.
}, 60_000);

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
    'echo "the runner ran legion-testpg, whose database is not the one CI runs: $*" >&2; exit 1'
  );
  program(
    "go",
    `if [ "$1" = install ]; then echo "the runner ran go install: $*" >&2; exit 1; fi
${natsBuild(dir, forkPin)}
if [[ "$*" == *"mod edit -json"* ]]; then echo '{"Module":{"Path":"example.test/daemon"}}'; exit 0; fi
test -z "\${OUTPUT+x}\${INPUT+x}"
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
      ...postgresConfig,
      steps: [
        { dir: "packages/daemon", packages: ["./internal/admit"], tests: ["TestFirst"] },
        { dir: "packages/daemon", packages: ["./internal/intake"], tests: ["TestSecond"] },
        { dir: "packages/daemon", packages: ["./internal/intake"], tests: ["TestThird"] },
      ],
    })
  );
  const result = Bun.spawnSync(
    ["bash", stagedRunner(dir), config, out, remote, join(dir, "work")],
    {
      // packages/envoy's module files alone: the runner builds its nats-server from them, and the
      // checkout holds no NATS image helper, so it builds none (the helper's own test).
      cwd: envoyCheckout(dir, forkPin).ref,
      env: {
        ...process.env,
        LEGION_EXAMPLE: "value with spaces",
        LEGION_COMPLEX: complexEnv,
        OUTPUT: "private-output",
        INPUT: "private-input",
        CGO_ENABLED: "0",
        PATH: `${bin}:${process.env.PATH}`,
      },
      stdout: "pipe",
      stderr: "pipe",
    }
  );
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
  // What the runner read back from each server: its settings, its role and its database's locale.
  const [serviceRead, pgStatRead] = [postgresSettings, pgStatSettings].map((settings) => ({
    rolsuper: true,
    settings: Object.fromEntries(
      settings.map((setting) => [
        setting.slice(0, setting.indexOf("=")),
        setting.slice(setting.indexOf("=") + 1),
      ])
    ),
    datcollate: "en_US.utf8",
    datctype: "en_US.utf8",
    datlocprovider: "c",
  }));
  expect(JSON.parse(readFileSync(join(remote, "run.json"), "utf8")).postgresql).toEqual({
    postgres: serviceRead,
    postgres_pg_stat: pgStatRead,
  });
  expect(JSON.parse(readFileSync(join(remote, "run.json"), "utf8")).step_exit_codes).toEqual([
    0, 1, 1,
  ]);
  expect(JSON.parse(readFileSync(join(remote, "run.json"), "utf8")).env).toEqual({
    LEGION_EXAMPLE: "value with spaces",
    LEGION_COMPLEX: complexEnv,
  });
});

/** Runs the runner from tools.tar with NATS on and one step, in a checkout that holds nothing but
 *  packages/envoy's go.mod, which names `pin`, and its go.sum, under a `go` stand-in that builds
 *  nats-server as natsBuild says and passes the step's test. */
function runFromEnvoyCheckout(pin: NatsPin) {
  const dir = scratch();
  const bin = join(dir, "bin");
  const remote = join(dir, "remote");
  const work = join(dir, "work");
  mkdirSync(bin);
  mkdirSync(remote);
  fakePostgres(bin);
  writeFileSync(
    join(bin, "go"),
    `#!/bin/bash
${natsBuild(dir, pin)}
if [[ "$*" == *"mod edit -json"* ]]; then echo '{"Module":{"Path":"example.test/daemon"}}'; exit 0; fi
echo '{"Action":"pass","Package":"example.test/daemon/internal/intake","Test":"TestFake"}'
`,
    { mode: 0o755 }
  );
  writeFileSync(
    join(bin, "gcloud"),
    '#!/bin/bash\nshift 2; if [ "$1" = --recursive ]; then shift; cp -R "$1" "$2"; else cp "$1" "$2"; fi',
    { mode: 0o755 }
  );
  const checkout = envoyCheckout(dir, pin);
  const config = join(dir, "run.json");
  writeFileSync(
    config,
    JSON.stringify({
      env: {},
      nats: true,
      race: false,
      timeout: "60m",
      ...postgresConfig,
      steps: [{ dir: "packages/daemon", packages: ["./internal/intake"], tests: ["TestFake"] }],
    })
  );
  const result = Bun.spawnSync(
    ["bash", stagedRunner(dir), config, join(dir, "out"), remote, work],
    {
      cwd: checkout.ref,
      env: { ...process.env, PATH: `${bin}:${process.env.PATH}` },
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  return { ...checkout, result, record: join(dir, "nats-build"), remote, work };
}

test("the runner builds the nats-server packages/envoy/go.mod names from a copy of it, and starts that build", () => {
  const { result, ref, goMod, goSum, record, remote, work } = runFromEnvoyCheckout(forkPin);
  expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
    code: 0,
    stderr: "",
  });
  const modfile = readFileSync(join(record, "modfile"), "utf8").trim();
  const server = join(work, "bin", "nats-server");
  expect(readFileSync(join(record, "args"), "utf8")).toBe(
    `-C packages/envoy build -modfile=${modfile} -o ${server} github.com/nats-io/nats-server/v2\n`
  );
  expect(readFileSync(join(record, "env"), "utf8")).toBe(
    "CGO_ENABLED=0 GOWORK=off GOFLAGS=-mod=mod\n"
  );
  // The build read a copy of the module's two files, outside the checkout, which the runner
  // removed after the build.
  expect(modfile.startsWith(`${ref}/`)).toBe(false);
  expect(readFileSync(join(record, "go.mod"), "utf8")).toBe(goMod);
  expect(readFileSync(join(record, "go.sum"), "utf8")).toBe(goSum);
  // The runner read the copy's require and replace, and raised nothing: the replace keeps the fork.
  expect(readFileSync(join(record, "edits"), "utf8")).toBe(`mod edit -json ${modfile}\n`);
  expect(existsSync(dirname(modfile))).toBe(false);
  // The stand-in added a line to each file it read, and the checkout's files are as they were.
  expect(readFileSync(join(ref, "packages/envoy/go.mod"), "utf8")).toBe(goMod);
  expect(readFileSync(join(ref, "packages/envoy/go.sum"), "utf8")).toBe(goSum);
  expect(readFileSync(join(record, "started"), "utf8")).toBe(`${server}\n`);
  expect(result.stdout.toString()).toContain(
    "nats-server: v2.15.4, built from packages/envoy/go.mod: github.com/nats-io/nats-server/v2 v2.15.4 => github.com/sjawhar/nats-server/v2 v2.0.0-20261220173909-151face59cee\n"
  );
  expect(readFileSync(join(remote, "verdict.tsv"), "utf8")).toBe(
    "1\tTestFake\tPASS\t./internal/intake\n"
  );
});

// The Job checks out REF and runs the runner from tools.tar, so the runner reads nothing of REF
// but packages/envoy's module files, and a REF whose go.mod replaces nothing gets the release it
// requires where that release is not older than the stock v2.15.4.
test("the runner needs nothing of the checkout but packages/envoy's go.mod and go.sum", () => {
  const { result, ref, goMod, record, remote, work } = runFromEnvoyCheckout({ version: "v2.15.4" });
  expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
    code: 0,
    stderr: "",
  });
  expect(readdirSync(ref, { recursive: true }).sort()).toEqual([
    "packages",
    "packages/envoy",
    "packages/envoy/go.mod",
    "packages/envoy/go.sum",
  ]);
  const modfile = readFileSync(join(record, "modfile"), "utf8").trim();
  expect(readFileSync(join(record, "edits"), "utf8")).toBe(`mod edit -json ${modfile}\n`);
  expect(readFileSync(join(record, "go.mod"), "utf8")).toBe(goMod);
  expect(result.stdout.toString()).toContain(
    "nats-server: v2.15.4, built from packages/envoy/go.mod: github.com/nats-io/nats-server/v2 v2.15.4\n"
  );
  expect(readFileSync(join(record, "started"), "utf8")).toBe(
    `${join(work, "bin", "nats-server")}\n`
  );
  expect(readFileSync(join(remote, "verdict.tsv"), "utf8")).toBe(
    "1\tTestFake\tPASS\t./internal/intake\n"
  );
});

// A go.mod with no replace can require a release older than the oldest server the daemon's NATS
// test pool accepts (oldestServer). The runner builds v2.15.4, the daemon testnats Release, there,
// and raises the require only in its copy.
test("the runner raises a require older than the stock v2.15.4 in its copy, and the checkout keeps its own", () => {
  const { result, ref, goMod, goSum, record, remote } = runFromEnvoyCheckout({
    version: "v2.15.1",
  });
  expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
    code: 0,
    stderr: "",
  });
  const modfile = readFileSync(join(record, "modfile"), "utf8").trim();
  expect(readFileSync(join(record, "edits"), "utf8")).toBe(
    `mod edit -json ${modfile}\nmod edit -require=github.com/nats-io/nats-server/v2@v2.15.4 ${modfile}\n`
  );
  expect(readFileSync(join(record, "go.mod"), "utf8")).toBe(
    "module github.com/sjawhar/envoy\n\ngo 1.27.3\n\nrequire github.com/nats-io/nats-server/v2 v2.15.4\n"
  );
  expect(readFileSync(join(ref, "packages/envoy/go.mod"), "utf8")).toBe(goMod);
  expect(goMod).toContain("require github.com/nats-io/nats-server/v2 v2.15.1\n");
  expect(readFileSync(join(ref, "packages/envoy/go.sum"), "utf8")).toBe(goSum);
  expect(result.stdout.toString()).toContain(
    "nats-server: v2.15.4, built from packages/envoy/go.mod: github.com/nats-io/nats-server/v2 v2.15.4, raised from v2.15.1 to the stock v2.15.4 the daemon pool accepts\n"
  );
  expect(readFileSync(join(remote, "verdict.tsv"), "utf8")).toBe(
    "1\tTestFake\tPASS\t./internal/intake\n"
  );
});

// The order is semantic versioning's: a lexical one puts v2.9.29 after v2.15.4, and one that drops
// the prerelease puts v2.15.4-RC.1 level with it. A replace keeps the fork whatever the require.
// A go.mod that requires no nats-server, as packages/envoy's did before 2026-10-25, would leave
// `go build -mod=mod` to take whatever release the module proxy calls newest on the day the Job
// runs, so the runner requires the stock v2.15.4 in its copy there too.
test("the runner raises a missing require or one older than v2.15.4, and only where go.mod replaces nothing", () => {
  const cases: [NatsPin, string][] = [
    [{ version: "v2.9.29" }, "v2.15.4"],
    [{ version: "v2.15.3" }, "v2.15.4"],
    [{ version: "v2.15.4-RC.1" }, "v2.15.4"],
    [{ version: "v2.15.4" }, "v2.15.4"],
    [{ version: "v2.15.5" }, "v2.15.5"],
    [{ version: "v2.16.0" }, "v2.16.0"],
    [{ ...forkPin, version: "v2.15.1" }, "v2.15.1"],
    [{}, "v2.15.4"],
  ];
  for (const [pin, built] of cases) {
    const dir = scratch();
    const bin = join(dir, "bin");
    mkdirSync(bin);
    mkdirSync(join(dir, "server"));
    writeFileSync(join(bin, "go"), `#!/bin/bash\n${natsBuild(dir, pin)}\nexit 2\n`, {
      mode: 0o755,
    });
    const { ref, goMod } = envoyCheckout(dir, pin);
    const result = Bun.spawnSync(
      ["bash", "-c", 'source "$1" && daemon_go_nats_server "$2"', "_", runner, join(dir, "server")],
      {
        cwd: ref,
        env: { ...process.env, PATH: `${bin}:${process.env.PATH}` },
        stdout: "pipe",
        stderr: "pipe",
      }
    );
    const replaced = pin.replacement ? ` => ${pin.replacement}` : "";
    const raised =
      built === pin.version
        ? ""
        : `, raised from ${pin.version ?? "no require"} to the stock v2.15.4 the daemon pool accepts`;
    expect({
      pin,
      code: result.exitCode,
      stderr: result.stderr.toString(),
      stdout: result.stdout.toString(),
      read: readFileSync(join(dir, "nats-build", "version"), "utf8"),
      checkout: readFileSync(join(ref, "packages/envoy/go.mod"), "utf8"),
    }).toEqual({
      pin,
      code: 0,
      stderr: "",
      stdout: `nats-server: ${built}, built from packages/envoy/go.mod: github.com/nats-io/nats-server/v2 ${built}${replaced}${raised}\n`,
      read: `${built}\n`,
      checkout: goMod,
    });
  }
});

// The pod has no Docker, so a test of a nats-server release itself (testnats.StartContainer) runs
// the nats-server the runner built through the tested tree's image helper; a tree without the
// helper gets none.
test("the runner builds the tested tree's NATS image helper and names it and the release's binary to each step", () => {
  for (const name of ["with-helper", "without-helper"]) {
    const dir = join(scratch(), name);
    const bin = join(dir, "bin");
    const remote = join(dir, "remote");
    const { ref } = envoyCheckout(dir, forkPin);
    const work = join(dir, "work");
    const builds = join(dir, "builds");
    mkdirSync(bin, { recursive: true });
    mkdirSync(remote);
    mkdirSync(join(ref, "packages/daemon"), { recursive: true });
    if (name === "with-helper") {
      mkdirSync(join(ref, "packages/envoy/internal/testnats/cmd/natsimage"), { recursive: true });
    }
    fakePostgres(bin);
    writeFileSync(
      join(bin, "go"),
      `#!/bin/bash
if [ "$3" = build ] && [ "$5" = "$WORK/bin/natsimage" ]; then printf '%s %s\\n' "$PWD" "$*" >> "$BUILDS"; : > "$5"; exit 0; fi
${natsBuild(dir, forkPin)}
if [[ "$*" == *"mod edit -json"* ]]; then echo '{"Module":{"Path":"example.test/daemon"}}'; exit 0; fi
printf '%s\\n' "\${LEGION_TEST_NATS_IMAGE_HELPER-unset}" "\${TESTNATS_SERVER_2_15_4-unset}" > "$LEGION_GO_JOB_ARTIFACTS/helper-env.txt"
echo '{"Action":"pass","Package":"example.test/daemon/internal/daemon","Test":"TestFake"}'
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
        nats: true,
        race: false,
        timeout: "60m",
        ...postgresConfig,
        steps: [{ dir: "packages/daemon", packages: ["./internal/daemon"], tests: ["TestFake"] }],
      })
    );
    const env = Object.fromEntries(
      Object.entries(process.env).filter(([key]) => !key.startsWith("LEGION_TEST_NATS_"))
    );
    const result = Bun.spawnSync(
      ["bash", stagedRunner(dir), config, join(dir, "out"), remote, work],
      {
        cwd: ref,
        env: {
          ...env,
          BUILDS: builds,
          WORK: work,
          PATH: `${bin}:${process.env.PATH}`,
        },
        stdout: "pipe",
        stderr: "pipe",
      }
    );
    expect({ name, code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
      name,
      code: 0,
      stderr: "",
    });
    const helperEnv = readFileSync(join(remote, "artifacts/helper-env.txt"), "utf8");
    if (name === "with-helper") {
      expect(readFileSync(builds, "utf8")).toBe(
        `${ref} -C packages/envoy build -o ${join(work, "bin/natsimage")} ./internal/testnats/cmd/natsimage\n`
      );
      expect(helperEnv).toBe(`${join(work, "bin/natsimage")}\n${join(work, "bin/nats-server")}\n`);
    } else {
      expect(existsSync(builds)).toBe(false);
      expect(helperEnv).toBe("unset\nunset\n");
    }
  }
});

test("the runner puts the jj copy first on PATH only when it has the digest the client read", () => {
  const dir = scratch();
  const bin = join(dir, "bin");
  mkdirSync(bin);
  fakePostgres(bin);
  // The worker image's own jj, which the pinned copy must come before on PATH.
  writeFileSync(join(bin, "jj"), "#!/bin/sh\necho image jj\n", { mode: 0o755 });
  writeFileSync(
    join(bin, "go"),
    `#!/bin/bash
if [[ "$*" == *"mod edit -json"* ]]; then echo '{"Module":{"Path":"example.test/daemon"}}'; exit 0; fi
{ command -v jj; jj; } > "$LEGION_GO_JOB_ARTIFACTS/jj.txt"
echo '{"Action":"pass","Package":"example.test/daemon/internal/daemon","Test":"TestFake"}'
`,
    { mode: 0o755 }
  );
  writeFileSync(
    join(bin, "gcloud"),
    `#!/bin/bash\nshift 2; if [ "$1" = --recursive ]; then shift; cp -R "$1" "$2"; else cp "\${1%%#*}" "$2"; fi`,
    { mode: 0o755 }
  );
  const pinned = join(dir, "pinned-jj");
  writeFileSync(pinned, "#!/bin/sh\necho pinned jj\n");
  const digest = new Bun.CryptoHasher("sha256").update("#!/bin/sh\necho pinned jj\n").digest("hex");
  const env = Object.fromEntries(
    Object.entries(process.env).filter(([key]) => key !== "BUILD_IO_BUCKET")
  );
  for (const [name, sha256] of [
    ["kept", digest],
    ["other", "e".repeat(64)],
  ]) {
    const out = join(dir, `out-${name}`);
    const remote = join(dir, `remote-${name}`);
    const work = join(dir, `work-${name}`);
    mkdirSync(remote);
    const config = join(dir, `run-${name}.json`);
    writeFileSync(
      config,
      JSON.stringify({
        env: {},
        nats: false,
        race: false,
        timeout: "60m",
        ...postgresConfig,
        steps: [{ dir: "packages/daemon", packages: ["./internal/daemon"], tests: ["TestFake"] }],
        jj: { object: pinned, generation: "7", sha256 },
      })
    );
    const result = Bun.spawnSync(["bash", runner, config, out, remote, work], {
      cwd: dir,
      env: { ...env, PATH: `${bin}:${process.env.PATH}` },
      stdout: "pipe",
      stderr: "pipe",
    });
    if (name === "kept") {
      expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
        code: 0,
        stderr: "",
      });
      expect(readFileSync(join(remote, "artifacts/jj.txt"), "utf8")).toBe(
        `${join(work, "jj/jj")}\npinned jj\n`
      );
    } else {
      expect(result.exitCode).toBe(3);
      expect(result.stderr.toString()).toContain(
        `the jj copy is not the binary of sha256 ${sha256} that the client read`
      );
      expect(existsSync(join(out, "artifacts/jj.txt"))).toBe(false);
      expect(existsSync(join(remote, "verdict.tsv"))).toBe(false);
    }
  }
});

test("the runner exports CI's database URLs, and a pg_stat step reads the pg_stat server", () => {
  const dir = scratch();
  const bin = join(dir, "bin");
  const out = join(dir, "out");
  const remote = join(dir, "remote");
  mkdirSync(bin);
  mkdirSync(remote);
  fakePostgres(bin);
  writeFileSync(
    join(bin, "go"),
    `#!/bin/bash
if [[ "$*" == *"mod edit -json"* ]]; then echo '{"Module":{"Path":"example.test/daemon"}}'; exit 0; fi
printf '%s\\n' "\${LEGION_TEST_PG_DSN-}" "\${DISPATCH_TEST_DATABASE_URL-}" "\${BROKER_TEST_DATABASE_URL-}" "\${LEGION_E2E_PG_DSN-}" "\${DISPATCH_PG_STAT_DATABASE_URL-}" "from=\${DISPATCH_TEST_DATABASE_URL_FROM-}" >> "$LEGION_GO_JOB_ARTIFACTS/database-env.txt"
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
      ...postgresConfig,
      steps: [
        { dir: "packages/daemon", packages: ["./internal/intake"], tests: ["TestFake"] },
        {
          dir: "packages/daemon",
          packages: ["./internal/intake"],
          tests: ["TestFake"],
          database: "pg_stat",
        },
      ],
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
  const pgStatDatabase = ciDatabase.replace(":5432/", ":5433/");
  const exported = `${ciDatabase}\n${ciDatabase}\n${ciDatabase}\n${ciDatabase}\n${pgStatDatabase}\n`;
  expect(readFileSync(join(remote, "artifacts/database-env.txt"), "utf8")).toBe(
    `${exported}from=\n${exported}from=DISPATCH_PG_STAT_DATABASE_URL\n`
  );
});

function runLegionFixtureJob(scenario: string, value: string) {
  const dir = scratch();
  const bin = join(dir, "bin");
  const remote = join(dir, "remote");
  const repo = checkout(dir);
  mkdirSync(bin);
  mkdirSync(remote);
  fakePostgres(bin);
  const fixture = join(dir, "exec/bin/fixture");
  mkdirSync(dirname(fixture), { recursive: true });
  writeFileSync(fixture, "#!/bin/sh\nprintf 'test fixture\\n'\n", { mode: 0o755 });
  const fixtureRule = JSON.stringify({
    type: "RULE",
    rule: {
      name: "//packages/daemon/cmd/legion:legion_test",
      ruleClass: "sh_test",
      attribute: [
        {
          name: "env",
          stringDictValue:
            scenario === "empty"
              ? []
              : [
                  { key: "LEGION_TEST_FIXTURE_BASE", value: "$(rlocationpath :new_fixture)" },
                  { key: "LEGION_TEST_FIXTURE_EXTRA", value },
                ],
        },
      ],
    },
  });
  writeFileSync(
    join(bin, "bazel"),
    `#!/bin/bash
set -eu
[[ "$PWD" = "$REPO" ]]
shift
case "$1" in
  query)
    subject="\${@: -1}"
    if [[ "$subject" = --query_file=* ]]; then subject=$(cat "\${subject#*=}"); fi
    [[ "$subject" = //packages/daemon/cmd/legion:legion_test ]]
    printf '%s\\n' "$FIXTURE_RULE" ;;
  build)
    if [[ "$SCENARIO" = build ]]; then echo 'fixture compilation failed' >&2; exit 1; fi
    [[ "$*" = *"//packages/daemon/cmd/legion:new_fixture"* ]]
    if [[ "$SCENARIO" = race ]]; then [[ " $* " = *" --config=race "* ]]; fi
    echo built >> "$REPO/builds" ;;
  cquery)
    printf '@@//packages/daemon/cmd/legion:new_fixture\\tbin/fixture\\n'
    if [[ "$SCENARIO" = ready || "$SCENARIO" = race ]]; then printf '@@//other/path:path\\tbin/fixture\\n'; fi ;;
  info) printf '%s\\n' "$EXEC_ROOT" ;;
  *) exit 3 ;;
esac`,
    { mode: 0o755 }
  );
  writeFileSync(
    join(bin, "go"),
    `#!/bin/bash
set -eu
if [[ "$3" = mod ]]; then echo '{"Module":{"Path":"example.test/daemon"}}'; exit 0; fi
echo ran >> "$REPO/go-tests"
if [[ "\${@: -1}" = ./internal/intake || "$SCENARIO" = empty ]]; then
  [[ -z "\${LEGION_TEST_FIXTURE_EXTRA-}\${LEGION_TEST_FIXTURE_BASE-}" ]]
else
  [[ -x "\${LEGION_TEST_FIXTURE_EXTRA-}" && $("$LEGION_TEST_FIXTURE_EXTRA") = 'test fixture' ]]
  [[ -x "\${LEGION_TEST_FIXTURE_BASE-}" && $("$LEGION_TEST_FIXTURE_BASE") = 'test fixture' ]]
fi
echo '{"Action":"pass","Package":"example.test/daemon","Test":"TestFixture"}'`,
    { mode: 0o755 }
  );
  writeFileSync(join(bin, "gcloud"), '#!/bin/bash\nshift 2; cp "$1" "$2"\n', { mode: 0o755 });
  const config = join(dir, "run.json");
  writeFileSync(
    config,
    JSON.stringify({
      ...postgresConfig,
      env: {},
      nats: false,
      race: scenario === "race",
      timeout: "60m",
      steps: ["./internal/intake", "./cmd/legion", "./cmd/legion/"].map((pkg) => ({
        dir: "packages/daemon",
        packages: [pkg],
        tests: ["TestFixture"],
        legion_fixtures: pkg !== "./internal/intake",
      })),
    })
  );
  const result = Bun.spawnSync(
    ["bash", stagedRunner(dir), config, join(dir, "out"), remote, join(dir, "work")],
    {
      cwd: repo,
      env: {
        ...process.env,
        BAZEL: join(bin, "bazel"),
        PATH: `${bin}:${process.env.PATH}`,
        REPO: repo,
        EXEC_ROOT: join(dir, "exec"),
        FIXTURE_RULE: fixtureRule,
        SCENARIO: scenario,
      },
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  return { result, repo, remote };
}

test.each([
  ["ready", "$(rlocationpath //other/path)"],
  ["race", "$(rlocationpath @//other/path:path)"],
])(
  "the runner sets the CLI fixture paths from the tested checkout's Bazel target (%s)",
  (scenario, value) => {
    const { result, repo, remote } = runLegionFixtureJob(scenario, value);
    expect(result.exitCode, result.stderr.toString()).toBe(0);
    expect(readFileSync(join(remote, "verdict.tsv"), "utf8")).toBe(
      "1\tTestFixture\tPASS\t.\n2\tTestFixture\tPASS\t.\n3\tTestFixture\tPASS\t.\n"
    );
    expect(readFileSync(join(repo, "builds"), "utf8")).toBe("built\n");
  }
);

test.each([
  ["plural", "$(rlocationpaths :new_fixture)", "LEGION_TEST_FIXTURE_EXTRA"],
  ["execpath", "$(execpath :new_fixture)", "LEGION_TEST_FIXTURE_EXTRA"],
  ["missing", "$(rlocationpath :not_an_executable)", "LEGION_TEST_FIXTURE_EXTRA"],
  ["build", "$(rlocationpath :new_fixture)", "fixture compilation failed"],
] as const)(
  "the runner stops before any tests on CLI fixture setup failure (%s)",
  (scenario, value, message) => {
    const { result, repo, remote } = runLegionFixtureJob(scenario, value);
    expect(result.exitCode, result.stderr.toString()).toBe(3);
    expect(result.stderr.toString()).toContain(message);
    expect(result.stderr.toString()).toContain("cmd/legion fixture setup failed");
    expect(existsSync(join(repo, "go-tests"))).toBe(false);
    expect(existsSync(join(remote, "verdict.tsv"))).toBe(false);
  }
);

test("the runner reports an empty CLI fixture inventory without building", () => {
  const { result, repo, remote } = runLegionFixtureJob("empty", "");
  expect(result.exitCode, result.stderr.toString()).toBe(0);
  expect(result.stderr.toString()).toContain("declares no LEGION_TEST_FIXTURE_ variables");
  expect(existsSync(join(repo, "builds"))).toBe(false);
  expect(existsSync(join(remote, "verdict.tsv"))).toBe(true);
});

test.each([
  ["matching", "8.9.0", "image"],
  ["other architecture", "8.9.1", ""],
  ["uncached", "9.1.0", ""],
])("the resolver uses the image cache only on a match (%s)", (_, version, expected) => {
  requireHostTools("python3");
  const dir = scratch();
  const cache = join(dir, "image-bazelisk");
  const metadata = join(cache, "downloads/metadata/bazelbuild");
  const arch = process.arch === "arm64" ? "arm64" : "x86_64";
  const otherArch = arch === "arm64" ? "x86_64" : "arm64";
  mkdirSync(metadata, { recursive: true });
  writeFileSync(join(metadata, `bazel-8.9.0-linux-${arch}`), "a".repeat(64));
  writeFileSync(join(metadata, `bazel-8.9.1-linux-${otherArch}`), "b".repeat(64));
  writeFileSync(join(dir, ".bazelversion"), `${version}\n`);
  const tool = join(dirname(stagedRunner(dir)), "scripts/e2e/lib/daemon-go-job-fixtures.py");
  const result = Bun.spawnSync(
    [
      "python3",
      "-c",
      `import os, runpy, sys
from pathlib import Path

cache = Path(sys.argv[2])
build = runpy.run_path(sys.argv[1])["build_fixtures"]
build.__globals__["Path"] = lambda path: cache if path == "/opt/bazelisk" else Path(path)
build.__globals__["fixture_bindings"] = dict
os.environ.pop("BAZELISK_HOME", None)
build(False)
home = os.environ.get("BAZELISK_HOME", "")
print("image" if home in (str(cache), "/opt/bazelisk") else home)`,
      tool,
      cache,
    ],
    { cwd: dir, stdout: "pipe", stderr: "pipe" }
  );
  expect(result.exitCode, result.stderr.toString()).toBe(0);
  expect(result.stdout.toString().trim()).toBe(expected);
});

test.each([
  ["missing", [], ["example.test/Tools@v1.0.0"]],
  ["partially cached", ["info", "mod"], ["example.test/Tools@v1.0.0"]],
  ["cached", ["info", "mod", "zip"], []],
] as const)("the runner reports module cache misses when a module is %s", (_, cached, misses) => {
  requireHostTools("go", "python3");
  const dir = scratch();
  const bin = join(dir, "bin");
  const remote = join(dir, "remote");
  const cache = join(dir, "gomod", "cache");
  const modulePath = "example.test/Tools";
  const escaped = "example.test/!tools/@v";
  const version = "v1.0.0";
  const proxy = join(dir, "proxy", escaped);
  const staged = join(cache, "download", escaped);
  mkdirSync(bin);
  mkdirSync(remote);
  mkdirSync(proxy, { recursive: true });
  mkdirSync(staged, { recursive: true });
  fakePostgres(bin);
  writeFileSync(join(bin, "gcloud"), '#!/bin/bash\nshift 2\ncp "$1" "$2"\n', { mode: 0o755 });

  const depMod = `module ${modulePath}\n\ngo 1.24\n`;
  writeFileSync(join(proxy, `${version}.mod`), depMod);
  writeFileSync(join(proxy, `${version}.info`), JSON.stringify({ Version: version }));
  const zip = Bun.spawnSync([
    "python3",
    "-c",
    `import sys, zipfile
with zipfile.ZipFile(sys.argv[1], "w") as z:
    z.writestr(sys.argv[2] + "/go.mod", sys.argv[3])
    z.writestr(sys.argv[2] + "/tools.go", "package tools\\n")`,
    join(proxy, `${version}.zip`),
    `${modulePath}@${version}`,
    depMod,
  ]);
  expect(zip.exitCode).toBe(0);
  for (const ext of cached) {
    copyFileSync(join(proxy, `${version}.${ext}`), join(staged, `${version}.${ext}`));
  }
  writeFileSync(
    join(dir, "go.mod"),
    `module example.test/fixture\n\ngo 1.24\n\nrequire ${modulePath} ${version}\n`
  );
  writeFileSync(
    join(dir, "fixture_test.go"),
    `package fixture\nimport ("testing"; _ "${modulePath}")\nfunc TestModule(t *testing.T) {}\n`
  );
  const config = join(dir, "config.json");
  writeFileSync(
    config,
    JSON.stringify({
      nats: false,
      race: false,
      timeout: "1m",
      ...postgresConfig,
      steps: [{ dir: ".", packages: ["."], tests: ["TestModule"] }],
    })
  );
  const result = Bun.spawnSync(
    ["bash", stagedRunner(dir), config, join(dir, "out"), remote, join(dir, "work")],
    {
      cwd: dir,
      env: {
        ...process.env,
        PATH: `${bin}:${process.env.PATH}`,
        GOENV: "off",
        GOFLAGS: "-mod=mod",
        GOMODCACHE: dirname(cache),
        GONOPROXY: "",
        GOPRIVATE: "",
        GOPROXY: cached.length === 3 ? "off" : pathToFileURL(join(dir, "proxy")).href,
        GOSUMDB: "off",
        GOTOOLCHAIN: "local",
        GOWORK: "off",
      },
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  expect(result.exitCode, result.stderr.toString()).toBe(0);
  expect(
    readFileSync(join(remote, "verdict.tsv"), "utf8"),
    readFileSync(join(remote, "step-1.stderr.log"), "utf8")
  ).toBe("1\tTestModule\tPASS\t.\n");
  expect(existsSync(join(cache, "download", escaped, `${version}.zip`))).toBe(true);
  expect(JSON.parse(readFileSync(join(remote, "run.json"), "utf8"))).toMatchObject({
    step_exit_codes: [0],
    go_module_cache_miss_count: misses.length,
    go_module_cache_misses: misses,
  });
});

test.each(["before the step", "after the step", "at comparison"])(
  "the runner still publishes evidence when cache telemetry fails %s",
  (fault) => {
    const dir = scratch();
    const bin = join(dir, "bin");
    const out = join(dir, "out");
    const remote = join(dir, "remote");
    const cache = join(dir, "gomod");
    const evidence = join(out, "artifacts/evidence.txt");
    const injected = join(dir, "injected");
    mkdirSync(bin);
    mkdirSync(remote);
    mkdirSync(join(cache, "cache/download"), { recursive: true });
    fakePostgres(bin);
    writeFileSync(
      join(bin, "gcloud"),
      '#!/bin/sh\nshift 2\nif [ "$1" = --recursive ]; then shift; cp -R "$1" "$2"; else cp "$1" "$2"; fi\n',
      { mode: 0o755 }
    );
    writeFileSync(
      join(bin, "go"),
      `#!/bin/bash
if [[ "$*" == *"mod edit -json"* ]]; then echo '{"Module":{"Path":"example.test/fixture"}}'; exit 0; fi
printf 'step evidence\\n' > "$STEP_EVIDENCE"
echo '{"Action":"pass","Package":"example.test/fixture","Test":"TestCache"}'
`,
      { mode: 0o755 }
    );
    const fail = 'printf "injected cache failure\\n" > "$CACHE_FAULT"; exit 42';
    if (fault === "at comparison") {
      writeFileSync(join(bin, "comm"), `#!/bin/bash\n${fail}\n`, { mode: 0o755 });
    } else {
      const trigger = fault === "after the step" ? '-f "$STEP_EVIDENCE"' : '! -f "$STEP_EVIDENCE"';
      writeFileSync(
        join(bin, "find"),
        `#!/bin/bash
if [[ "$1" == "$GOMODCACHE/cache/download" && ${trigger} ]]; then ${fail}; fi
PATH=\${PATH#*:}
exec find "$@"
`,
        { mode: 0o755 }
      );
    }
    const config = join(dir, "config.json");
    writeFileSync(
      config,
      JSON.stringify({
        nats: false,
        race: false,
        timeout: "1m",
        ...postgresConfig,
        steps: [{ dir: ".", packages: ["."], tests: ["TestCache"] }],
      })
    );
    const result = Bun.spawnSync(
      ["bash", stagedRunner(dir), config, out, remote, join(dir, "work")],
      {
        cwd: dir,
        env: {
          ...process.env,
          PATH: `${bin}:${process.env.PATH}`,
          GOMODCACHE: cache,
          STEP_EVIDENCE: evidence,
          CACHE_FAULT: injected,
        },
        stdout: "pipe",
        stderr: "pipe",
      }
    );
    expect(readFileSync(injected, "utf8")).toBe("injected cache failure\n");
    expect(result.exitCode, result.stderr.toString()).toBe(0);
    expect(result.stderr.toString()).toContain("Go module cache misses not reported");
    const record = JSON.parse(readFileSync(join(remote, "run.json"), "utf8"));
    expect(record.step_exit_codes).toEqual([0]);
    expect(record).not.toHaveProperty("go_module_cache_miss_count");
    expect(record).not.toHaveProperty("go_module_cache_misses");
    expect(readFileSync(join(remote, "verdict.tsv"), "utf8")).toBe("1\tTestCache\tPASS\t.\n");
    expect(readFileSync(join(remote, "step-1.log"), "utf8")).toContain('"Action":"pass"');
    expect(readFileSync(join(remote, "artifacts/evidence.txt"), "utf8")).toBe("step evidence\n");
    const archive = Bun.spawnSync([
      "tar",
      "-xOf",
      join(remote, "artifacts.tar"),
      "artifacts/evidence.txt",
    ]);
    expect(archive.exitCode).toBe(0);
    expect(archive.stdout.toString()).toBe("step evidence\n");
  }
);

test("the runner sets LEGION_PREPUSH_STRACE to the recorder it fetched only when it has the digest the client read", () => {
  const dir = scratch();
  const bin = join(dir, "bin");
  mkdirSync(bin);
  fakePostgres(bin);
  writeFileSync(
    join(bin, "go"),
    `#!/bin/bash
if [[ "$*" == *"mod edit -json"* ]]; then echo '{"Module":{"Path":"example.test/daemon"}}'; exit 0; fi
{ printf '%s\\n' "\${LEGION_PREPUSH_STRACE-unset}"; if [ -x "\${LEGION_PREPUSH_STRACE-}" ]; then echo executable; fi; } > "$LEGION_GO_JOB_ARTIFACTS/strace-env.txt"
echo '{"Action":"pass","Package":"example.test/daemon/internal/leakguard","Test":"TestFake"}'
`,
    { mode: 0o755 }
  );
  writeFileSync(
    join(bin, "gcloud"),
    `#!/bin/bash\nshift 2; if [ "$1" = --recursive ]; then shift; cp -R "$1" "$2"; else cp "\${1%%#*}" "$2"; fi`,
    { mode: 0o755 }
  );
  const recorder = join(dir, "recorder");
  writeFileSync(recorder, "a recorder\n");
  const digest = new Bun.CryptoHasher("sha256").update("a recorder\n").digest("hex");
  const env = Object.fromEntries(
    Object.entries(process.env).filter(([key]) => key !== "LEGION_PREPUSH_STRACE")
  );
  for (const [name, sha256] of [
    ["kept", digest],
    ["other", "e".repeat(64)],
  ]) {
    const out = join(dir, `out-${name}`);
    const remote = join(dir, `remote-${name}`);
    const work = join(dir, `work-${name}`);
    mkdirSync(remote);
    const config = join(dir, `run-${name}.json`);
    writeFileSync(
      config,
      JSON.stringify({
        env: {},
        nats: false,
        race: false,
        timeout: "60m",
        ...postgresConfig,
        steps: [
          { dir: "packages/daemon", packages: ["./internal/leakguard"], tests: ["TestFake"] },
        ],
        prepush_strace: { object: recorder, generation: "7", sha256, inputs: straceInputs },
      })
    );
    const result = Bun.spawnSync(["bash", runner, config, out, remote, work], {
      cwd: root,
      env: { ...env, PATH: `${bin}:${process.env.PATH}` },
      stdout: "pipe",
      stderr: "pipe",
    });
    if (name === "kept") {
      expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
        code: 0,
        stderr: "",
      });
      expect(readFileSync(join(remote, "artifacts/strace-env.txt"), "utf8")).toBe(
        `${join(work, "bin/prepush-strace")}\nexecutable\n`
      );
    } else {
      expect(result.exitCode).toBe(3);
      expect(result.stderr.toString()).toContain(
        `the prepush strace recorder is not the build of sha256 ${sha256} that the client read`
      );
      expect(existsSync(join(out, "artifacts/strace-env.txt"))).toBe(false);
      expect(existsSync(join(remote, "verdict.tsv"))).toBe(false);
    }
  }
});

test("a server off CI's settings, a role that is no superuser, or no settings list produces no verdict", () => {
  const dir = scratch();
  const bin = join(dir, "bin");
  mkdirSync(bin);
  fakePostgres(bin);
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
      ...postgresConfig,
      steps: [{ dir: "packages/daemon", packages: ["./internal/intake"], tests: ["TestFake"] }],
    })
  );
  for (const [name, settings, expected] of [
    ["role", { PG_SUPER: "f" }, "rolsuper=f"],
    [
      "compression",
      { FAKE_PG_SHOW: "pg_textsearch.compress_segments=on" },
      "pg_textsearch.compress_segments=on, not off",
    ],
    [
      "connections",
      { FAKE_PG_SHOW: "max_connections=1015" },
      `max_connections=1015, not ${maxConnections}`,
    ],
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
  // A configuration that names no settings would hold the server to nothing: refused, not passed.
  const unlisted = join(dir, "unlisted.json");
  writeFileSync(
    unlisted,
    JSON.stringify({ ...JSON.parse(readFileSync(config, "utf8")), postgres_settings: [] })
  );
  const remote = join(dir, "remote-unlisted");
  mkdirSync(remote);
  const result = Bun.spawnSync(
    ["bash", runner, unlisted, join(dir, "out-unlisted"), remote, join(dir, "work-unlisted")],
    {
      cwd: root,
      env: { ...process.env, PATH: `${bin}:${process.env.PATH}` },
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  expect(result.exitCode).toBe(3);
  expect(result.stderr.toString()).toContain("names no PostgreSQL settings in postgres_settings");
  expect(() => readFileSync(join(remote, "verdict.tsv"))).toThrow();
});

test("a failed log writer produces no verdict", () => {
  const dir = scratch();
  const bin = join(dir, "bin");
  const out = join(dir, "out");
  const remote = join(dir, "remote");
  mkdirSync(bin);
  fakePostgres(bin);
  mkdirSync(remote);
  writeFileSync(
    join(bin, "go"),
    `#!/bin/bash\nif [[ "$*" == *"mod edit -json"* ]]; then echo '{"Module":{"Path":"example.test/daemon"}}'; else echo '{"Action":"pass","Package":"example.test/daemon/internal/intake","Test":"TestLog"}'; fi\n`,
    { mode: 0o755 }
  );
  writeFileSync(join(bin, "tee"), "#!/bin/sh\nexit 1\n", { mode: 0o755 });
  writeFileSync(join(bin, "gcloud"), '#!/bin/bash\nshift 2; cp "$1" "$2"\n', { mode: 0o755 });
  const config = join(dir, "run.json");
  writeFileSync(
    config,
    JSON.stringify({
      env: {},
      nats: false,
      race: false,
      timeout: "60m",
      ...postgresConfig,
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
      ...postgresConfig,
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
