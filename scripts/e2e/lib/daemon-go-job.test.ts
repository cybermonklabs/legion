import { expect, test } from "bun:test";
import {
  copyFileSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  writeFileSync,
} from "node:fs";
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
here=${JSON.stringify(dirname(jobScript))}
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

/** The `inputs` hash that the fixture checkout's install-strace prints, and the digest of the
 *  prepush strace recorder that the fixture bucket keeps under it. */
const straceInputs = "a".repeat(64);
const straceDigest = "b".repeat(64);

/** The first lines of a fixture gcloud: they answer the client's read and copy of the recorder the
 *  bucket keeps under straceInputs, and leave every other call to the lines after them. */
const straceAnswers = `for arg; do last=$arg; done
case "$*" in
  *"/prepush-strace/${straceInputs}/install-identity.json "*) printf '%s' '${JSON.stringify({ inputs_sha256: straceInputs, binary_sha256: straceDigest })}' > "$last"; exit 0;;
  *"/prepush-strace/${straceInputs}/strace gs://"*) exit 0;;
  *"objects describe"*"/prepush-strace"*) echo 7; exit 0;;
esac
`;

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
    "lib/daemon-go-job-checkout.sh",
    "lib/report-port.sh",
  ]) {
    copyFileSync(join(root, "scripts/e2e", file), join(e2e, file));
  }
  // install-strace's identity, whose inputs hash names the recorder the client reads.
  mkdirSync(join(repo, ".github/actions/install-strace"), { recursive: true });
  writeFileSync(
    join(repo, ".github/actions/install-strace/install.sh"),
    `#!/bin/bash\n[ "$*" = --identity ] || exit 2\nprintf 'platform=%s\\ninputs=%s\\n' ${"c".repeat(32)} ${straceInputs}\n`
  );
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

test("the client refuses before any upload, with the command that builds and uploads one, where the bucket keeps no prepush strace recorder of install-strace's inputs", () => {
  const dir = scratch();
  const repo = checkout(dir);
  const bin = join(dir, "bin");
  mkdirSync(bin);
  const store = `gs://example/out/builds/infra/prepush-strace/${straceInputs}`;
  const rows: [string, string, string][] = [
    [
      "none",
      "exit 1",
      `the bucket holds no prepush strace recorder of install-strace inputs ${straceInputs}.`,
    ],
    [
      "other",
      `printf '%s' '${JSON.stringify({ inputs_sha256: "d".repeat(64), binary_sha256: straceDigest })}' > "$last"`,
      `${store}/install-identity.json does not record a build of install-strace inputs ${straceInputs}.`,
    ],
  ];
  for (const [name, answer, message] of rows) {
    const calls = join(dir, `calls-${name}`);
    writeFileSync(
      join(bin, "gcloud"),
      `#!/bin/bash\necho "$*" >> "$CALLS"\nfor arg; do last=$arg; done\ncase "$*" in *install-identity.json*) ${answer};; esac\n`,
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
        join(dir, `out-${name}`),
      ],
      {
        LEGION_BUILD_JOB_SETTINGS: validSettings(dir),
        CALLS: calls,
        PATH: `${bin}:${process.env.PATH}`,
      }
    );
    expect(result.exitCode).toBe(2);
    const stderr = result.stderr.toString();
    expect(stderr).toContain(message);
    expect(stderr).toContain(
      `bash .github/actions/install-strace/install.sh "$dir" && gcloud storage cp --if-generation-match=0 "$dir/bin/strace" "$dir/install-identity.json" ${store}/`
    );
    const made = readFileSync(calls, "utf8").trim().split("\n");
    expect(made).toHaveLength(1);
    expect(made[0]).toStartWith(`storage cp ${store}/install-identity.json `);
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

test("the client copies the recorder of install-strace's inputs into the run's input and names it, with the digest kept beside it, in the Job's configuration", () => {
  const dir = scratch();
  const repo = checkout(dir);
  const bin = join(dir, "bin");
  mkdirSync(bin);
  writeFileSync(join(bin, "kubectl"), "#!/bin/sh\nexit 1\n", { mode: 0o755 });
  const calls = join(dir, "calls");
  writeFileSync(
    join(bin, "gcloud"),
    `#!/bin/bash\necho "$*" >> "$CALLS"\n${straceAnswers}case "$*" in *"objects describe"*) echo 1;; esac\n`,
    { mode: 0o755 }
  );
  const out = join(dir, "out");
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
      LEGION_BUILD_JOB_SETTINGS: validSettings(dir),
      CALLS: calls,
      PATH: `${bin}:${process.env.PATH}`,
    }
  );
  expect(result.exitCode).toBe(3);
  const config = JSON.parse(readFileSync(join(out, "config.json"), "utf8"));
  const object = `gs://example/in/builds/infra/${config.run}/prepush-strace`;
  expect(config.prepush_strace).toEqual({
    object,
    generation: "7",
    sha256: straceDigest,
    inputs: straceInputs,
  });
  expect(readFileSync(calls, "utf8")).toContain(
    `storage cp --if-generation-match=0 gs://example/out/builds/infra/prepush-strace/${straceInputs}/strace ${object}\n`
  );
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
  const verdictOf = (rows: string, out: string, tests = "TestArtifact") => {
    writeFileSync(join(fixture, "verdict.tsv"), rows);
    const run = client(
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
        join(dir, out),
      ],
      { LEGION_BUILD_JOB_SETTINGS: settings, FIXTURE: fixture, PATH: `${bin}:${process.env.PATH}` }
    );
    return { code: run.exitCode, stdout: run.stdout.toString() };
  };
  for (const verdict of ["FAIL", "MISSING"]) {
    const where = verdict === "MISSING" ? "none" : "./internal/intake";
    const failed = verdictOf(`1\tTestArtifact\t${verdict}\t${where}`, verdict);
    expect(failed.code).toBe(1);
    expect(failed.stdout).toContain(`RESULT TestArtifact ${verdict.toLowerCase()}`);
    expect(failed.stdout).toContain("VERDICT fail");
  }
  // A requested test that skipped is no pass, and no failure either: the verdict names it apart.
  const skipped = verdictOf("1\tTestArtifact\tSKIP\t./internal/intake\n", "SKIP");
  expect(skipped.code).toBe(4);
  expect(skipped.stdout).toContain("RESULT TestArtifact skip packages=./internal/intake\n");
  expect(skipped.stdout).toContain("VERDICT skip tests=TestArtifact\n");
  expect(skipped.stdout).not.toContain("VERDICT fail");
  const besidePass = verdictOf(
    "1\tTestArtifact\tSKIP\t./internal/intake\n1\tTestOther\tPASS\t./internal/intake\n",
    "skip-beside-pass",
    "TestArtifact,TestOther"
  );
  expect(besidePass.code).toBe(4);
  expect(besidePass.stdout).toContain("VERDICT skip tests=TestArtifact\n");
  const besideFail = verdictOf(
    "1\tTestArtifact\tSKIP\t./internal/intake\n1\tTestOther\tFAIL\t./internal/intake\n",
    "skip-beside-fail",
    "TestArtifact,TestOther"
  );
  expect(besideFail.code).toBe(1);
  expect(besideFail.stdout).toContain("VERDICT fail");
  writeFileSync(join(fixture, "run.json"), '{"step_exit_codes":[1]}\n');
  const skippedInAFailedStep = verdictOf(
    "1\tTestArtifact\tSKIP\t./internal/intake\n",
    "skip-failed-step"
  );
  expect(skippedInAFailedStep.code).toBe(1);
  expect(skippedInAFailedStep.stdout).toContain("VERDICT fail");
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
          volumes: { name: string; emptyDir?: unknown }[];
          containers: {
            securityContext: unknown;
            env: { name: string; value?: string }[];
            volumeMounts: { name: string; mountPath: string }[];
          }[];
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
  const secondConfig = JSON.parse(readFileSync(join(secondOut, "config.json"), "utf8"));
  expect(secondConfig.run).not.toBe(config.run);
});

/** The nats-server a REF's packages/envoy/go.mod names: the version its require gives, and the
 *  module and version its replace gives where it has one. */
interface NatsPin {
  version: string;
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
    `module github.com/sjawhar/envoy\n\ngo 1.27.3\n\nrequire github.com/nats-io/nats-server/v2 ${pin.version}\n` +
    (pin.replacement ? `\nreplace github.com/nats-io/nats-server/v2 => ${pin.replacement}\n` : "");
  const goSum = `github.com/nats-io/nats-server/v2 ${pin.version}/go.mod h1:fixture=\n`;
  mkdirSync(join(ref, "packages/envoy"), { recursive: true });
  writeFileSync(join(ref, "packages/envoy/go.mod"), goMod);
  writeFileSync(join(ref, "packages/envoy/go.sum"), goSum);
  return { ref, goMod, goSum };
}

/**
 * Lines for a `go` stand-in that answer the runner's nats-server build of `pin` and keep what the
 * build received in `dir`/nats-build. `go mod edit -json <file>` prints the module, requires and
 * replaces of <file> as Go's JSON names them, and `go mod edit -require=<module>@<version> <file>`
 * sets <module>'s require in <file> to <version>; each writes its arguments as a line of edits.
 * `go -C <module> build -modfile=<file> -o <path> <package>` writes its arguments to args, its
 * GOWORK and GOFLAGS to env, the path -modfile names to modfile, that file and the go.sum beside
 * it, as the build found them, to go.mod and go.sum, and the version that file requires
 * nats-server at to version. It then adds a line to each file, as -mod=mod adds a requirement and
 * its sum, and writes at <path> a stand-in server. The server answers --version with the version
 * the build read; started, it writes its own path to started and prints the lines the runner reads
 * its readiness and ports from. `go version -m <path>` prints the build information Go records in a
 * server built from that version, replaced as `pin` says.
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
  return `if [ "\${1-}" = version ] && [ "\${2-}" = -m ]; then printf '%s: go1.27.3\\n' "$3"; sed "s/@VERSION@/$(cat ${at("version")})/" ${at("build-info")}; exit 0; fi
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
      sed -i "s|^require \${wanted%@*} .*|require \${wanted%@*} \${wanted#*@}|" "$4" ;;
    *) echo "the stand-in answers no go $*" >&2; exit 2 ;;
  esac
  exit 0
fi
if [ "\${1-}" = -C ] && [ "\${3-}" = build ]; then
  printf '%s\\n' "$*" > ${at("args")}
  printf 'GOWORK=%s GOFLAGS=%s\\n' "\${GOWORK-unset}" "\${GOFLAGS-unset}" > ${at("env")}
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

test("a nats-server packages/envoy/go.mod names that Go cannot build stops the runner before any step", () => {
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
if [ "$1" = -C ] && [ "$3" = build ]; then
  echo 'go: downloading github.com/sjawhar/nats-server/v2 v2.0.0-20261220173909-151face59cee'
  echo 'go: github.com/sjawhar/nats-server/v2@v2.0.0-20261220173909-151face59cee: unknown revision' >&2
  exit 1
fi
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
    `test "$LEGION_TESTPG_DIR" = ${JSON.stringify(join(dir, "work", "testpg"))}`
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
  writeFileSync(join(bin, "legion-testpg"), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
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
  expect(readFileSync(join(record, "env"), "utf8")).toBe("GOWORK=off GOFLAGS=-mod=mod\n");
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

// A REF from before the replace can require a release the daemon's NATS test pool refuses, which
// takes nothing older than its oldestServer, 2.15.3: 8cfff6ebb9c^ requires v2.15.1. The runner
// builds v2.15.4 there, the release the removed nats-server row of .github/ci-tools.yaml gave every
// REF, and raises the require only in its copy.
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
test("the runner raises only a require older than v2.15.4, and only where go.mod replaces nothing", () => {
  const cases: [NatsPin, string][] = [
    [{ version: "v2.9.29" }, "v2.15.4"],
    [{ version: "v2.15.3" }, "v2.15.4"],
    [{ version: "v2.15.4-RC.1" }, "v2.15.4"],
    [{ version: "v2.15.4" }, "v2.15.4"],
    [{ version: "v2.15.5" }, "v2.15.5"],
    [{ version: "v2.16.0" }, "v2.16.0"],
    [{ ...forkPin, version: "v2.15.1" }, "v2.15.1"],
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
        : `, raised from ${pin.version} to the stock v2.15.4 the daemon pool accepts`;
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

test("the runner sets LEGION_PREPUSH_STRACE to the recorder it fetched only when it has the digest the client read", () => {
  const dir = scratch();
  const bin = join(dir, "bin");
  mkdirSync(bin);
  fakePostgres(bin);
  writeFileSync(join(bin, "legion-testpg"), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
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
    ["connections", { PG_CONNECTIONS: "1030" }, "max_connections=1030"],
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
