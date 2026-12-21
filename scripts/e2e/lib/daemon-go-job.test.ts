import { expect, test } from "bun:test";
import { copyFileSync, existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { scriptFunctions } from "./script-functions";

const scratch = temporaryDirectories("daemon-go-job");
const root = join(import.meta.dir, "../../..");
const runner = join(import.meta.dir, "daemon-go-job-run.sh");
const jobScript = join(root, "scripts/e2e/daemon-go-job.sh");
const jobFunctions = scriptFunctions(jobScript);

/** The runner as the Job runs it: tools.tar, written by daemon-go-job.sh's daemon_go_tools_tar,
 *  unpacked into `dir`/tools, so the runner fetches nats-server with the fetch files beside it
 *  and none of the checkout it runs in. Returns the unpacked runner's path. */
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
 *  recorder the bucket keeps in straceStore, and leave every other call to the lines after them. */
const straceAnswers = `for arg; do last=$arg; done
case "$*" in
  "storage objects list ${straceStore}/install-identity.json "*) ${straceListed}; exit 0;;
  "storage cp ${straceStore}/install-identity.json "*) ${straceIdentity}; exit 0;;
  "storage cp --if-generation-match=0 ${straceStore}/strace gs://"*) exit 0;;
  *"objects describe"*"/prepush-strace"*) echo 7; exit 0;;
esac
`;

// A small checkout with its own origin/main makes the client's history checks independent of CI checkout depth.
// `files` are more files of its one commit, by path.
function checkout(dir: string, files: Record<string, string> = {}): string {
  const repo = join(dir, "repo");
  const e2e = join(repo, "scripts/e2e");
  mkdirSync(join(e2e, "lib"), { recursive: true });
  mkdirSync(join(repo, "packages/daemon"), { recursive: true });
  writeFileSync(join(repo, "packages/daemon/go.mod"), "module example.test/daemon\n\ngo 1.24\n");
  for (const file of [
    "daemon-go-job.sh",
    "daemon-go-job.yaml",
    "lib/daemon-go-job-run.sh",
    "lib/daemon-go-job-checkout.sh",
    "lib/report-port.sh",
  ]) {
    copyFileSync(join(root, "scripts/e2e", file), join(e2e, file));
  }
  // The fetch files daemon_go_tools_tar puts in tools.tar beside the runner.
  mkdirSync(join(repo, ".github/scripts"), { recursive: true });
  for (const file of [
    ".github/ci-tools.yaml",
    ".github/scripts/ci-tools.sh",
    ".github/scripts/fetch-ci-tool.sh",
    ".github/scripts/postgres-service-settings.sh",
    "bazel/postgres/BUILD.bazel",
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
  for (const name of ["LEGION_TEST_PG_DSN", "LEGION_PREPUSH_STRACE"]) {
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
    expect(result.stderr.toString()).toContain(name);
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
    "TestPass\tPASS\t./a\nTestFail\tFAIL\t./a\nTestSkip\tSKIP\t./a\nTestMissing\tMISSING\tnone\nTestSharedSkip\tSKIP\t./a,./b\nTestSharedFail\tFAIL\t./a,./b\nTestParent\tMISSING\tnone\n"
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
  expect(result.stdout.toString()).toBe(names.map((name) => `${name}\tPASS\t./a\n`).join(""));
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
    `#!/bin/bash\n${straceAnswers}case "$*" in *legion.bundle*) git bundle list-heads "$4" > "$BUNDLE_MARKER"; exit 1;; esac\n`,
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

/** The Job's checkout of `ref` into `dir`/pod by lib/daemon-go-job-checkout.sh, unpacked from
 *  tools.tar as the Job runs it, with GitHub's URL served from `origin` as GitHub serves it: a
 *  fetch of any commit id it holds, at a depth or under a filter. */
function podCheckout(dir: string, origin: string, ref: string, bundle?: string) {
  const config = join(dir, "pod.gitconfig");
  writeFileSync(
    config,
    `[url "file://${origin}"]\n\tinsteadOf = https://github.com/cybermonklabs/legion\n` +
      "[uploadpack]\n\tallowFilter = true\n\tallowReachableSHA1InWant = true\n"
  );
  const pod = join(dir, "pod");
  const result = Bun.spawnSync(
    [
      "bash",
      join(dirname(stagedRunner(dir)), "daemon-go-job-checkout.sh"),
      pod,
      ref,
      ...(bundle ? [bundle] : []),
    ],
    { env: gitEnvironment(config), stdout: "pipe", stderr: "pipe" }
  );
  return { pod, config, code: result.exitCode, stderr: result.stderr.toString() };
}

// Every byte from GitHub crosses the cluster's NAT, where a clone takes every branch and tag: the
// Job holds the commit it tests and main's commits down to it, and reads other objects on demand.
test("the Job's checkout of a commit of main holds it at depth 1 and main's commits without trees", () => {
  const dir = scratch();
  const repo = checkout(dir);
  const [first, second, tip] = mainHistory(repo);
  const { pod, config, ...ran } = podCheckout(dir, repo, second);
  expect(ran).toMatchObject({ code: 0 });
  expect(fixtureGit(pod, ["rev-parse", "HEAD"], config)).toBe(second);
  expect(readFileSync(join(pod, "lines.txt"), "utf8")).toBe("v2\n");
  expect(fixtureGit(pod, ["rev-parse", "--is-shallow-repository"], config)).toBe("true");
  expect(fixtureGit(pod, ["rev-parse", "refs/remotes/origin/main"], config)).toBe(tip);
  expect(fixtureGit(pod, ["merge-base", "--all", "HEAD", "refs/remotes/origin/main"], config)).toBe(
    second
  );
  // The objects the pod holds, listed without a fetch: neither main's tip's tree nor the commit
  // beneath HEAD is among them, and reading that commit fetches it.
  const held = fixtureGit(
    pod,
    ["cat-file", "--batch-all-objects", "--batch-check=%(objectname)"],
    config
  ).split("\n");
  const tipTree = fixtureGit(pod, ["rev-parse", `${tip}^{tree}`], config);
  expect([tipTree, first].filter((object) => held.includes(object))).toEqual([]);
  expect(fixtureGit(pod, ["show", `${first}:lines.txt`], config)).toBe("v1");
});

// The Job holds the bundle's prerequisites at depth 1 and nothing beneath them, so the bundle
// carries each object of the input that their trees lack: here lines.txt restored to the version
// main held before them.
test("an unpushed ref that restores an older file reaches the Job's checkout whole", () => {
  const dir = scratch();
  const repo = checkout(dir);
  const [, second, tip] = mainHistory(repo);
  fixtureGit(repo, ["checkout", "-q", "-b", "work", second]);
  writeFileSync(join(repo, "lines.txt"), "v1\n");
  fixtureGit(repo, ["commit", "-qam", "restore lines.txt"]);
  fixtureGit(repo, ["merge", "-q", "--no-edit", tip]);
  const head = fixtureGit(repo, ["rev-parse", "HEAD"]);
  const bin = join(dir, "bin");
  mkdirSync(bin);
  writeFileSync(
    join(bin, "gcloud"),
    `#!/bin/bash\n${straceAnswers}case "$*" in *legion.bundle*) cp "$4" "$BUNDLE_COPY"; exit 1;; esac\n`,
    { mode: 0o755 }
  );
  const bundle = join(dir, "legion.bundle");
  const sent = client(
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
      BUNDLE_COPY: bundle,
      PATH: `${bin}:${process.env.PATH}`,
    }
  );
  expect(sent.exitCode).toBe(3);
  const { pod, config, ...ran } = podCheckout(dir, repo, head, bundle);
  expect(ran).toMatchObject({ code: 0 });
  expect(fixtureGit(pod, ["rev-parse", "HEAD"], config)).toBe(head);
  expect(readFileSync(join(pod, "lines.txt"), "utf8")).toBe("v1\n");
  expect(readFileSync(join(pod, "other.txt"), "utf8")).toBe("main moved\n");
  expect(fixtureGit(pod, ["merge-base", "--all", "HEAD", "refs/remotes/origin/main"], config)).toBe(
    tip
  );
});

test("an upload failure has no verdict and exits 3", () => {
  const dir = scratch();
  const repo = checkout(dir);
  const bin = join(dir, "bin");
  mkdirSync(bin);
  writeFileSync(
    join(bin, "gcloud"),
    `#!/bin/sh\n${straceAnswers}echo reached > "$UPLOAD_MARKER"\nexit 1\n`,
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
  expect(readFileSync(join(dir, "job-copies"), "utf8")).toBe("attempted\nattempted\n");
  expect(result.stdout.toString()).toContain("Job admission: suspended=false start=not-started");
  expect(result.stdout.toString()).not.toContain("VERDICT");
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
});

function artifactJob() {
  const dir = scratch();
  const repo = checkout(dir);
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
  const step = (out: string, env: Record<string, string> = {}, tests = "TestArtifact") =>
    client(
      repo,
      [
        "--ref",
        "HEAD",
        "--step",
        `packages/daemon:./internal/intake:${tests}`,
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
      }
    );
  return { dir, bin, fixture, step };
}

test("the client downloads the step's artifacts to its output directory", () => {
  const { dir, step } = artifactJob();
  const out = join(dir, "out");
  const result = step(out);
  expect(result.exitCode).toBe(0);
  expect(result.stdout.toString()).toContain("VERDICT pass");
  expect(result.stdout.toString()).toContain("Job failed pods: 2");
  expect(JSON.parse(readFileSync(join(out, "run.json"), "utf8")).job_failed_pods).toBe(2);
  expect(JSON.parse(readFileSync(join(out, "run.json"), "utf8")).forged).toBeUndefined();
  expect(readFileSync(join(out, "artifacts/evidence.txt"), "utf8")).toBe("step evidence\n");
  expect(result.stdout.toString()).toContain("RESULT TestArtifact pass packages=./internal/intake");
});

test("the client exits 3 on a failed Job and prints its failure reason", () => {
  const { dir, step } = artifactJob();
  const failedJob = step(join(dir, "failed-job"), { JOB_FAILED: "1" });
  expect(failedJob.exitCode).toBe(3);
  expect(failedJob.stdout.toString()).not.toContain("VERDICT pass");
  expect(failedJob.stderr.toString()).toContain("PodFailurePolicy");
  expect(failedJob.stderr.toString()).toContain("test process exited 137");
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
    "RESULT TestArtifact skip packages=./internal/intake\n"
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
  // A dry run uploads nothing, so it copies no recorder into the run's input.
  expect(config.prepush_strace).toBeNull();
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

test("a step the client splits in two reaches a verdict, with both steps' logs", () => {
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
    "1\tTestFirst\tPASS\t./internal/admit\n2\tTestSecond\tPASS\t./internal/admit\n"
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
  // The client's reads of the prepush strace recorder are answered first (straceAnswers). Other
  // uploads succeed and read nothing; a download of an output object copies the fixture's file of
  // that name.
  writeFileSync(
    join(bin, "gcloud"),
    `#!/bin/bash
${straceAnswers}if [[ "$last" == gs://* ]]; then exit 0; fi
case "$*" in
  *"objects describe"*) echo 1;;
  *"/out/builds/"*) source=\${*: -2:1}; cp "$FIXTURE/\${source##*/}" "$last";;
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
  expect(result.stderr.toString()).toBe("");
  expect(result.exitCode).toBe(0);
  expect(result.stdout.toString()).toContain("VERDICT pass");
  expect(readFileSync(join(out, "step-2.log"), "utf8")).toBe("step 2\n");
});

/**
 * Writes a ci-tools manifest beside `dir` whose nats-server rows name release tarballs of `server`,
 * at the github.com addresses of the real rows, which the CI_TOOLS_GITHUB_BASE seam set to
 * `file://${release}` serves from `release`. With `wrongDigest`, each row's digest is that of
 * other bytes. Returns the manifest's path.
 */
function natsManifest(dir: string, server: string, release: string, wrongDigest = false): string {
  const rows = [
    ["nats-server", "amd64"],
    ["nats-server-aarch64", "arm64"],
  ].map(([row, arch]) => {
    const top = `nats-server-v2.15.3-linux-${arch}`;
    mkdirSync(join(dir, "tarball", top), { recursive: true });
    copyFileSync(server, join(dir, "tarball", top, "nats-server"));
    const path = `nats-io/nats-server/releases/download/v2.15.3/${top}.tar.gz`;
    mkdirSync(dirname(join(release, path)), { recursive: true });
    const packed = Bun.spawnSync([
      "tar",
      "-czf",
      join(release, path),
      "-C",
      join(dir, "tarball"),
      top,
    ]);
    if (packed.exitCode !== 0) throw new Error(`tar: ${packed.stderr.toString()}`);
    const bytes = wrongDigest ? Buffer.from("other bytes") : readFileSync(join(release, path));
    const digest = new Bun.CryptoHasher("sha256").update(bytes).digest("hex");
    return `  - name: ${row}
    version: 2.15.3
    digest: "${digest}"
    primary_source: github-release
    primary: https://github.com/${path}
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: ghcr-mirror
    max_time: 60
`;
  });
  const manifest = join(dir, "ci-tools.yaml");
  writeFileSync(manifest, `registry: ghcr.io/example/ci-tools\ntools:\n${rows.join("")}`);
  return manifest;
}

test("the runner refuses a nats-server tarball of another digest and starts no step", () => {
  const dir = scratch();
  const bin = join(dir, "bin");
  const remote = join(dir, "remote");
  mkdirSync(bin);
  mkdirSync(remote);
  fakePostgres(bin);
  writeFileSync(join(bin, "nats-server"), "#!/bin/sh\necho 'Server is ready'\nexec sleep 30\n", {
    mode: 0o755,
  });
  writeFileSync(
    join(bin, "go"),
    `#!/bin/bash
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
  const release = join(dir, "release");
  const manifest = natsManifest(dir, join(bin, "nats-server"), release, true);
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
  const result = Bun.spawnSync(
    ["bash", stagedRunner(dir), config, join(dir, "out"), remote, work],
    {
      cwd: root,
      env: {
        ...process.env,
        CI_TOOLS_MANIFEST: manifest,
        CI_TOOLS_GITHUB_BASE: `file://${release}`,
        PATH: `${bin}:${process.env.PATH}`,
      },
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  expect(result.exitCode).not.toBe(0);
  expect(result.stderr.toString()).toContain("could not be fetched");
  expect(existsSync(join(work, "bin", "nats-server"))).toBe(false);
  expect(existsSync(join(dir, "out", "artifacts", "go-ran.txt"))).toBe(false);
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
    "nats-server",
    `echo 'Starting http monitor on 127.0.0.1:8222'
echo 'Listening for client connections on 127.0.0.1:4222'
echo 'Server is ready'
exec sleep 30`
  );
  // The runner takes the nats-server release .github/ci-tools.yaml pins through ci-tools.sh, which
  // holds it to that row's digest: here a manifest whose rows name tarballs of the stand-in above,
  // served from a directory through the CI_TOOLS_GITHUB_BASE seam.
  const release = join(dir, "release");
  const manifest = natsManifest(dir, join(bin, "nats-server"), release);
  program(
    "go",
    `if [ "$1" = install ]; then echo "the runner ran go install: $*" >&2; exit 1; fi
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
      cwd: root,
      env: {
        ...process.env,
        LEGION_EXAMPLE: "value with spaces",
        LEGION_COMPLEX: complexEnv,
        OUTPUT: "private-output",
        INPUT: "private-input",
        CGO_ENABLED: "0",
        CI_TOOLS_MANIFEST: manifest,
        CI_TOOLS_GITHUB_BASE: `file://${release}`,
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

// The Job checks out REF and runs the runner from tools.tar: a REF from before the fetch helper
// holds no .github/scripts/fetch-ci-tool.sh, so the runner must take the fetch from beside itself.
test("the runner fetches nats-server with the files beside it, from a checkout that has none", () => {
  const dir = scratch();
  const bin = join(dir, "bin");
  const remote = join(dir, "remote");
  const ref = join(dir, "ref");
  mkdirSync(bin);
  mkdirSync(remote);
  mkdirSync(join(ref, "packages/daemon"), { recursive: true });
  fakePostgres(bin);
  writeFileSync(
    join(bin, "nats-server"),
    `#!/bin/sh
echo 'Starting http monitor on 127.0.0.1:8222'
echo 'Listening for client connections on 127.0.0.1:4222'
echo 'Server is ready'
exec sleep 30
`,
    { mode: 0o755 }
  );
  writeFileSync(
    join(bin, "go"),
    `#!/bin/bash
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
  const release = join(dir, "release");
  const manifest = natsManifest(dir, join(bin, "nats-server"), release);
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
  const result = Bun.spawnSync(
    ["bash", stagedRunner(dir), config, join(dir, "out"), remote, work],
    {
      cwd: ref,
      env: {
        ...process.env,
        CI_TOOLS_MANIFEST: manifest,
        CI_TOOLS_GITHUB_BASE: `file://${release}`,
        PATH: `${bin}:${process.env.PATH}`,
      },
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  expect(existsSync(join(ref, ".github"))).toBe(false);
  expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
    code: 0,
    stderr: "",
  });
  expect(result.stdout.toString()).toContain("nats-server 2.15.3, the nats-server");
  expect(existsSync(join(work, "bin", "nats-server"))).toBe(true);
  expect(readFileSync(join(remote, "verdict.tsv"), "utf8")).toBe(
    "1\tTestFake\tPASS\t./internal/intake\n"
  );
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
