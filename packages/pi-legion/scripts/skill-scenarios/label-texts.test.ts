import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import {
  chmodSync,
  copyFileSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  realpathSync,
  renameSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import { hostTool, requireHostTools } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { REQUEST_TIMEOUT_MS } from "./production-dispatch";
import { failingStep, hostToolsBin, KEY_STEPS, realGit } from "./tree-key-fixtures";

// label-texts.sh is the one entry the rig calls in a label's checkout. Each row copies it into a
// label of its own, a directory laid out as a checkout, so the row decides what that label holds.
const entry = path.join(import.meta.dir, "label-texts.sh");
const scripts = path.join("packages", "pi-legion", "scripts", "skill-scenarios");
const tests = [
  ["workflow", "rig_world_test.go", "TestRigWorld"],
  ["daemon", "rig_launch_test.go", "TestRigLaunch"],
  ["api", "rig_plan_test.go", "TestRigPlanCheck"],
  ["daemon", "rig_daemon_test.go", "TestRigDaemon"],
  ["daemon", "rig_daemon_live_test.go", "TestRigDaemonLive"],
] as const;
// The tests whose own cases build runs: the three that read a request. TestRigDaemonLive has none,
// and TestRigDaemon is a check of its own (//packages/daemon/internal/daemon:daemon_test), never a
// step of a label's build.
const ownCases = tests.filter(
  ([, , name]) => name !== "TestRigDaemonLive" && name !== "TestRigDaemon"
);

const directory = temporaryDirectories("label-texts");
/** The host's own bash and git, read here, before any directory of a row's own goes first on a
 * child's PATH (docs/testing/bun-tests.md, hostTool): each row's child runs under a HOME of its own
 * (bareLabel), where a mise shim of one of them finds no configuration it trusts and exits before
 * the program runs. */
const HOST_TOOLS = { bash: hostTool("bash"), git: realGit };
/** A directory of a link to each of HOST_TOOLS, first on each child's PATH (bareLabel). */
const hostBin = hostToolsBin("label-texts-tools", HOST_TOOLS);

type Environment = Record<string, string | undefined>;
type Test = (typeof tests)[number];

/** A label holding label-texts.sh and nothing else, and its own home for git, with the host's own
 * bash and git first on its PATH. */
function bareLabel(): { label: string; script: string; env: Environment } {
  const label = directory("label");
  mkdirSync(path.join(label, scripts), { recursive: true });
  const script = path.join(label, scripts, "label-texts.sh");
  copyFileSync(entry, script);
  const env = {
    ...process.env,
    ...versionControlEnvironment(directory("home")),
    PATH: `${hostBin}:${process.env.PATH ?? ""}`,
  };
  return { label, script, env };
}

/** Commits the label with the listed test files, copied from `checkout` when given. */
function committedLabel(held: readonly Test[] = tests, checkout?: string) {
  const { label, script, env } = bareLabel();
  for (const [pkg, file] of held) {
    const dir = path.join(label, "packages", "daemon", "internal", pkg);
    mkdirSync(dir, { recursive: true });
    if (checkout === undefined) writeFileSync(path.join(dir, file), `package ${pkg}\n`);
    else
      copyFileSync(
        path.join(checkout, "packages", "daemon", "internal", pkg, file),
        path.join(dir, file)
      );
  }
  const identity = ["-c", "user.name=Label Test", "-c", "user.email=label@example.invalid"];
  const git = (...args: string[]) => {
    const ran = run(label, env, "git", ...identity, ...args);
    if (ran.status !== 0) throw new Error(`git ${args.join(" ")}: ${ran.status} ${ran.stderr}`);
    return ran.stdout.trim();
  };
  git("-c", "init.defaultBranch=main", "init", "-q");
  git("add", "-A");
  git("commit", "-qm", "label");
  return { label, script, env, git, commit: git("rev-parse", "HEAD") };
}

function run(cwd: string, env: Environment, ...argv: string[]) {
  const ran = Bun.spawnSync(argv, {
    cwd,
    env,
    stdout: "pipe",
    stderr: "pipe",
    timeout: REQUEST_TIMEOUT_MS,
  });
  return { status: ran.exitCode, stdout: ran.stdout.toString(), stderr: ran.stderr.toString() };
}

/** Writes text as the executable file at file. */
function plant(file: string, text: string) {
  writeFileSync(file, text);
  chmodSync(file, 0o755);
}

// RIG_TEXTS_BIN is set, outside the label, so require_tests alone can refuse the label: with it
// unset, require_bin's own exit 2 would pass the row whatever require_tests does.
test("build in a label without the five test files exits 2, naming each missing test", () => {
  requireHostTools("bash");
  const { label, script, env } = bareLabel();

  const built = run(label, { ...env, RIG_TEXTS_BIN: directory("bin") }, "bash", script, "build");

  expect(built.status).toBe(2);
  for (const [pkg, file, name] of tests) {
    expect(built.stderr).toContain(`packages/daemon/internal/${pkg}/${file}`);
    expect(built.stderr).toContain(name);
  }
});

// Catches: a label whose daemon moved the engine's package, as a refactor would, built as if the
// entry's test were still there. The label holds this checkout's own five test files at their
// own paths; with them all, the build gets past the tests' check to the compile (the planted go
// fails it, exit 1); with internal/workflow moved, it stops at the check, exit 2, naming the file
// and its test. A refactor of this checkout that moves a test file fails the copy below by name.
test("a label whose engine's package moved is refused by name, and one with this checkout's five tests is not", () => {
  requireHostTools("bash", "git");
  const { label, script, env } = committedLabel(
    tests,
    path.resolve(import.meta.dir, "../../../..")
  );
  const tools = directory("go-fails");
  writeFileSync(path.join(tools, "go"), "#!/bin/sh\necho 'go: planted failure' >&2\nexit 1\n", {
    mode: 0o755,
  });
  const withGo = { ...env, PATH: `${tools}:${env.PATH ?? ""}`, RIG_TEXTS_BIN: directory("bin") };

  const whole = run(label, withGo, "bash", script, "build");
  expect({ status: whole.status, stderr: whole.stderr }).toEqual({
    status: 1,
    stderr: expect.stringContaining("go test -c of the three packages failed"),
  });

  const internal = path.join(label, "packages", "daemon", "internal");
  renameSync(path.join(internal, "workflow"), path.join(internal, "engine"));
  const moved = run(label, withGo, "bash", script, "build");
  expect(moved.status).toBe(2);
  expect(moved.stderr).toContain("packages/daemon/internal/workflow/rig_world_test.go");
  expect(moved.stderr).toContain("TestRigWorld");
});

test("a label that lacks rig_daemon_test.go exits 2 naming it", () => {
  requireHostTools("bash", "git");
  const { label, script, env } = committedLabel(
    tests.filter(([, file]) => file !== "rig_daemon_test.go")
  );
  const withBin = { ...env, RIG_TEXTS_BIN: directory("texts") };

  for (const argv of [["build"], ["build", "--compile"]]) {
    const built = run(label, withBin, "bash", script, ...argv);
    expect({ argv, status: built.status }).toEqual({ argv, status: 2 });
    expect(built.stderr).toContain("packages/daemon/internal/daemon/rig_daemon_test.go");
    expect(built.stderr).toContain("TestRigDaemon");
    expect(built.stderr).not.toContain("rig_launch_test.go");
  }
});

// A test binary exits 0 when -test.run selects nothing, printing a warning and PASS. The label
// below holds the five test files, and its built world binary is such a binary: a planted
// executable that prints what a Go test binary prints when it selects no test, so the row needs
// no Go toolchain and controls exactly that output.
test("world refuses a binary that ran no test, naming the missing PASS line", () => {
  requireHostTools("bash", "git");
  const { label, script, env, commit } = committedLabel();
  const texts = directory("texts");
  const bin = path.join(texts, commit);
  mkdirSync(bin, { recursive: true });
  plant(
    path.join(bin, "workflow.test"),
    "#!/bin/sh\necho 'testing: warning: no tests to run'\necho PASS\nexit 0\n"
  );
  const work = directory("run");
  const request = path.join(work, "world-request.json");
  const answer = path.join(work, "world-answer.json");
  writeFileSync(request, "{}\n");

  const world = run(
    label,
    { ...env, RIG_TEXTS_BIN: texts },
    "bash",
    script,
    "world",
    request,
    answer
  );

  expect(world.stderr).toContain("testing: warning: no tests to run");
  expect(world.stderr).toContain("--- PASS: TestRigWorld");
  expect(world.status).toBe(1);
});

// A go that answers the entry's one compile, `go test -c ... -o <dir>/ <packages>`, with a
// stand-in binary for each package, named as go names them, that prints the PASS line of the test
// its -test.run names. The go writes its own argv to GO_ARGV_LOG, and each binary a line to
// RAN_LOG when it runs, where those are set.
const GO = `#!/bin/sh
[ -z "$GO_ARGV_LOG" ] || printf '%s\\n' "$*" >>"$GO_ARGV_LOG"
while [ "$#" -gt 0 ]; do
  if [ "$1" = -o ]; then out=$2; fi
  shift
done
for pkg in workflow daemon api; do
  cat >"\${out}\${pkg}.test" <<'EOF'
#!/bin/sh
[ -z "$RAN_LOG" ] || echo ran >>"$RAN_LOG"
while [ "$#" -gt 0 ]; do
  if [ "$1" = -test.run ]; then name=$2; fi
  shift
done
name=\${name#^}
name=\${name%\\$}
echo "--- PASS: $name (0.00s)"
EOF
  chmod +x "\${out}\${pkg}.test"
done
`;

/** The environment of a label whose PATH starts with the planted go (GO). */
function withPlantedGo(env: Environment): Environment {
  const tools = directory("go");
  writeFileSync(path.join(tools, "go"), GO, { mode: 0o755 });
  return { ...env, PATH: `${tools}:${env.PATH ?? ""}` };
}

// A supplied binary must run the label's own cases and answer requests without consulting Go.
// A different checkout must still compile its own tree, even when the caller supplies binaries.

function checkPrebuiltTexts() {
  requireHostTools("bash", "git");
  const current = committedLabel();
  const historical = committedLabel();
  const tools = directory("go-refuses");
  plant(path.join(tools, "go"), "#!/bin/sh\necho unexpected-go >&2\nexit 1\n");
  const binaries = directory("prebuilt");
  for (const pkg of ["workflow", "daemon", "api"]) {
    plant(
      path.join(binaries, `${pkg}.test`),
      `#!/bin/sh
if [ "\${GO_TEST_WRAP:-}" != 0 ] && [ -n "\${XML_OUTPUT_FILE:-}" ]; then
  echo wrapped >"$XML_OUTPUT_FILE"
  printf '\\026--- PASS: wrapped (0.00s)\\n'
  exit 1
fi
if env | grep -qE '^(TEST_TIMEOUT|TESTBRIDGE_TEST_ONLY|TEST_SRCDIR|TEST_WORKSPACE|TEST_TARGET)='; then
  echo "the outer test's environment reached the binary" >&2
  exit 1
fi
while [ "$#" -gt 0 ]; do
  if [ "$1" = -test.run ]; then name=$2; fi
  shift
done
name=\${name#^}
name=\${name%\\$}
[ -z "\${RIG_TEXTS_ANSWER:-}" ] || echo '{"from":"prebuilt"}' >"$RIG_TEXTS_ANSWER"
echo "--- PASS: $name (0.00s)"
`
    );
  }
  const prebuilt = {
    RIG_TEXTS_PREBUILT_CHECKOUT: current.label,
    RIG_TEXTS_PREBUILT_KEY: current.commit,
    RIG_TEXTS_PREBUILT_DIR: binaries,
    RIG_TEXTS_REQUIRE_PREBUILT: "1",
  };
  const xml = path.join(directory("xml"), "test.xml");
  writeFileSync(xml, "outer test report");
  const env = {
    ...current.env,
    ...prebuilt,
    PATH: `${tools}:${current.env.PATH ?? ""}`,
    RIG_TEXTS_BIN: directory("current-texts"),
    GO_TEST_WRAP: undefined,
    GO_TEST_WRAP_TESTV: "1",
    XML_OUTPUT_FILE: xml,
    ...OUTER_TEST_ENV,
  };
  const built = run(current.label, env, "bash", current.script, "build");
  expect({ status: built.status, stderr: built.status === 0 ? "" : built.stderr }).toEqual({
    status: 0,
    stderr: "",
  });
  for (const [, , name] of ownCases) expect(built.stdout).toContain(`--- PASS: ${name} (`);
  expect(readFileSync(xml, "utf8")).toBe("outer test report");
  const request = path.join(directory("request"), "request.json");
  const answer = path.join(directory("answer"), "answer.json");
  writeFileSync(request, "{}");
  const world = run(current.label, env, "bash", current.script, "world", request, answer);
  expect(world.status).toBe(0);
  expect(JSON.parse(readFileSync(answer, "utf8"))).toEqual({ from: "prebuilt" });

  const missingDir = directory("missing-prebuilt");
  const missing = run(
    current.label,
    { ...env, RIG_TEXTS_PREBUILT_DIR: missingDir },
    "bash",
    current.script,
    "build"
  );
  expect(missing.status).toBe(1);
  expect(missing.stderr).toContain(path.join(missingDir, "workflow.test"));
  expect(missing.stderr).not.toContain("unexpected-go");
  const absent = run(
    current.label,
    { ...env, RIG_TEXTS_PREBUILT_DIR: undefined, RIG_TEXTS_REQUIRE_PREBUILT: "1" },
    "bash",
    current.script,
    "build"
  );
  expect(absent.status).toBe(1);
  expect(absent.stderr).toContain("RIG_TEXTS_PREBUILT_DIR");
  expect(absent.stderr).not.toContain("unexpected-go");

  const goLog = path.join(directory("historical-log"), "go.log");
  const oldEnv = {
    ...withPlantedGo(historical.env),
    ...prebuilt,
    RIG_TEXTS_BIN: directory("historical-texts"),
    GO_ARGV_LOG: goLog,
  };
  const old = run(historical.label, oldEnv, "bash", historical.script, "build");
  expect({ status: old.status, stderr: old.status === 0 ? "" : old.stderr }).toEqual({
    status: 0,
    stderr: "",
  });
  expect(readFileSync(goLog, "utf8")).toContain("test -c -tags e2e");
  for (const [, , name] of ownCases) expect(old.stdout).toContain(`--- PASS: ${name} (`);

  writeFileSync(path.join(current.label, "changed.txt"), "changed\n");
  const changedLog = path.join(directory("changed-log"), "go.log");
  const changed = run(
    current.label,
    {
      ...withPlantedGo(current.env),
      ...prebuilt,
      RIG_TEXTS_REQUIRE_PREBUILT: undefined,
      RIG_TEXTS_BIN: directory("changed-texts"),
      GO_ARGV_LOG: changedLog,
    },
    "bash",
    current.script,
    "build"
  );
  expect(changed.status).toBe(0);
  expect(readFileSync(changedLog, "utf8")).toContain("test -c -tags e2e");
  const refusedLog = path.join(directory("refused-changed-log"), "go.log");
  const refusedChanged = run(
    current.label,
    {
      ...withPlantedGo(current.env),
      ...prebuilt,
      RIG_TEXTS_BIN: directory("refused-changed-texts"),
      GO_ARGV_LOG: refusedLog,
    },
    "bash",
    current.script,
    "build"
  );
  expect(refusedChanged.status).toBe(1);
  expect(refusedChanged.stderr).toContain("current tree");
  expect(refusedChanged.stderr).not.toContain("go test -c");
  expect(existsSync(refusedLog)).toBe(false);
}
// Catches: a build that writes its binaries into the label's checkout, where git status lists them
// and jj snapshots them into the developer's working-copy commit, and one that takes a directory
// inside the checkout or none at all.
test("build compiles into RIG_TEXTS_BIN and leaves the label's checkout as it was, and refuses a RIG_TEXTS_BIN inside it or unset", () => {
  checkPrebuiltTexts();
  requireHostTools("bash", "git");
  const { label, script, env, git, commit } = committedLabel();
  const withGo = withPlantedGo(env);
  const out = directory("texts");

  const built = run(label, { ...withGo, RIG_TEXTS_BIN: out }, "bash", script, "build");

  expect({ status: built.status, stderr: built.status === 0 ? "" : built.stderr }).toEqual({
    status: 0,
    stderr: "",
  });
  for (const [, , name] of ownCases) expect(built.stdout).toContain(`--- PASS: ${name} (`);
  expect(built.stdout).not.toContain("TestRigDaemonLive");
  // Catches: a build that runs the daemon rig, whose shared NATS or missing route then makes a label
  // that compiles read red.
  expect(built.stdout).not.toContain("--- PASS: TestRigDaemon (");
  expect(git("status", "--porcelain", "--untracked-files=all", "--ignored")).toBe("");
  expect(existsSync(path.join(out, commit, "built"))).toBe(true);

  const insideDir = path.join(label, "texts");
  const inside = run(label, { ...withGo, RIG_TEXTS_BIN: insideDir }, "bash", script, "build");
  expect(inside.status).toBe(2);
  expect(inside.stderr).toContain(`RIG_TEXTS_BIN ${insideDir} is inside the label's checkout`);
  const unset = run(label, withGo, "bash", script, "build");
  expect(unset.status).toBe(2);
  expect(unset.stderr).toContain("RIG_TEXTS_BIN is unset");
  expect(existsSync(insideDir)).toBe(false);
});

// Catches: a tree key whose git step or hash failed and that still names binaries or a feature
// record. bash runs a command substitution without set -e, and build and each verb but key run
// tree_key in one: unchecked, a failed status would give the clean commit's key, a failed diff or
// untracked listing the key of part of the changes, and a failed hash `<commit>-`, so build would
// compile under another tree's key, a verb would run whatever binary that key held, and the
// feature reader, which keys its records with this checkout's own `key` verb (label-features.ts
// labelTree), would keep one under it. The label has a changed tracked file and an untracked one,
// so the diff and the listing both count. The controls: with no failing step, build compiles under
// exactly the commit and the digest of those changes, world runs the binary held there, which is
// the same planted binary held under the clean commit's key and under `<commit>-`, and `key`
// prints that key, from the label's own script and from this checkout's alike.
test("a tree key whose git step or hash fails builds nothing, runs no binary and prints no key, and a whole key builds, runs and is printed", () => {
  requireHostTools("bash", "git", "sha256sum", "xargs");
  const { label, script, env } = bareLabel();
  for (const [pkg, file] of tests) {
    const dir = path.join(label, "packages", "daemon", "internal", pkg);
    mkdirSync(dir, { recursive: true });
    writeFileSync(path.join(dir, file), `package ${pkg}\n`);
  }
  const identity = ["-c", "user.name=Label Test", "-c", "user.email=label@example.invalid"];
  const git = (...args: string[]) => {
    const ran = run(label, env, "git", ...identity, ...args);
    if (ran.status !== 0) throw new Error(`git ${args.join(" ")}: ${ran.status} ${ran.stderr}`);
    return ran.stdout;
  };
  git("-c", "init.defaultBranch=main", "init", "-q");
  git("add", "-A");
  git("commit", "-qm", "label");
  const commit = git("rev-parse", "HEAD").trim();
  writeFileSync(
    path.join(label, "packages", "daemon", "internal", "workflow", "rig_world_test.go"),
    "package workflow\n\n// changed\n"
  );
  writeFileSync(path.join(label, "untracked.txt"), "untracked\n");
  const untracked = createHash("sha256")
    .update(readFileSync(path.join(label, "untracked.txt")))
    .digest("hex");
  const changes = `${git("diff", "HEAD", "--binary")}${untracked}  untracked.txt\n`.replace(
    /\n+$/,
    ""
  );
  const key = `${commit}-${createHash("sha256").update(changes).digest("hex").slice(0, 12)}`;
  const tools = directory("go");
  writeFileSync(path.join(tools, "go"), GO, { mode: 0o755 });
  // Not made yet: a key that fails makes nothing under RIG_TEXTS_BIN, not even the directory.
  const texts = path.join(directory("texts"), "bin");
  const held = directory("held");
  const ran = path.join(directory("ran"), "ran.log");
  for (const at of [commit, `${commit}-`, key]) {
    mkdirSync(path.join(held, at));
    writeFileSync(
      path.join(held, at, "workflow.test"),
      `#!/bin/sh\necho '${at}' >>'${ran}'\necho '{}' >"$RIG_TEXTS_ANSWER"\necho '--- PASS: TestRigWorld (0.00s)'\n`,
      { mode: 0o755 }
    );
  }
  const request = path.join(directory("request"), "world-request.json");
  writeFileSync(request, "{}\n");
  const answer = path.join(path.dirname(request), "world-answer.json");

  for (const step of KEY_STEPS) {
    const failing = `${failingStep(directory, step)}:${tools}:${env.PATH ?? ""}`;
    const built = run(
      label,
      { ...env, PATH: failing, RIG_TEXTS_BIN: texts },
      "bash",
      script,
      "build"
    );
    expect({
      step,
      status: built.status,
      planted: built.stderr.includes(`${step}: planted failure`),
    }).toEqual({ step, status: 1, planted: true });
    expect({ step, made: existsSync(texts) }).toEqual({ step, made: false });
    const world = run(
      label,
      { ...env, PATH: failing, RIG_TEXTS_BIN: held },
      "bash",
      script,
      "world",
      request,
      answer
    );
    expect({
      step,
      status: world.status,
      ran: existsSync(ran),
      answered: existsSync(answer),
    }).toEqual({ step, status: 1, ran: false, answered: false });
    const daemon = run(
      label,
      { ...env, PATH: failing, RIG_TEXTS_BIN: held },
      "bash",
      script,
      "daemon",
      request,
      answer,
      `${answer}.status`,
      `${answer}.record`
    );
    expect({
      step,
      status: daemon.status,
      planted: daemon.stderr.includes(`${step}: planted failure`),
      triedBinary: daemon.stderr.includes("there is no"),
    }).toEqual({ step, status: 1, planted: true, triedBinary: false });
    const keyed = run(label, { ...env, PATH: failing }, "bash", entry, "key", label);
    expect({
      step,
      status: keyed.status,
      stdout: keyed.stdout,
      planted: keyed.stderr.includes(`${step}: planted failure`),
    }).toEqual({ step, status: 1, stdout: "", planted: true });
  }

  const whole = { ...env, PATH: `${tools}:${env.PATH ?? ""}` };
  const built = run(label, { ...whole, RIG_TEXTS_BIN: texts }, "bash", script, "build");
  expect({ status: built.status, stderr: built.status === 0 ? "" : built.stderr }).toEqual({
    status: 0,
    stderr: "",
  });
  expect(readdirSync(texts)).toEqual([key]);
  expect(existsSync(path.join(texts, key, "built"))).toBe(true);
  const world = run(
    label,
    { ...whole, RIG_TEXTS_BIN: held },
    "bash",
    script,
    "world",
    request,
    answer
  );
  expect({ status: world.status, stderr: world.status === 0 ? "" : world.stderr }).toEqual({
    status: 0,
    stderr: "",
  });
  expect(readFileSync(ran, "utf8")).toBe(`${key}\n`);
  for (const keyScript of [script, entry]) {
    const keyed = run(directory("elsewhere"), whole, "bash", keyScript, "key", label);
    expect({ keyScript, status: keyed.status, stdout: keyed.stdout, stderr: keyed.stderr }).toEqual(
      { keyScript, status: 0, stdout: `${key}\n`, stderr: "" }
    );
  }
  const nowhere = run(label, whole, "bash", entry, "key", path.join(label, "no-such-checkout"));
  expect({ status: nowhere.status, stderr: nowhere.stderr }).toEqual({
    status: 2,
    stderr: `label-texts: no checkout ${path.join(label, "no-such-checkout")}\n`,
  });
});

// Catches: a --compile that runs a test (the route case, which fails on a label without the
// route, would stop a path check before its pane), and a compile that leaves the daemon binary
// without its e2e-tagged test.
test("build --compile makes the binaries and runs no test", () => {
  requireHostTools("bash", "git");
  const { label, script, env, commit } = committedLabel();
  const out = directory("texts");
  const logs = directory("logs");
  const argvLog = path.join(logs, "go-argv.log");
  const ranLog = path.join(logs, "ran.log");

  const built = run(
    label,
    { ...withPlantedGo(env), RIG_TEXTS_BIN: out, GO_ARGV_LOG: argvLog, RAN_LOG: ranLog },
    "bash",
    script,
    "build",
    "--compile"
  );

  expect({ status: built.status, stderr: built.status === 0 ? "" : built.stderr }).toEqual({
    status: 0,
    stderr: "",
  });
  for (const pkg of ["workflow", "daemon", "api"]) {
    expect(existsSync(path.join(out, commit, `${pkg}.test`))).toBe(true);
  }
  expect(existsSync(path.join(out, commit, "built"))).toBe(true);
  expect(existsSync(ranLog)).toBe(false);
  expect(built.stdout).not.toContain("--- PASS");
  const argv = readFileSync(argvLog, "utf8").trim().split(" ");
  expect(argv.slice(0, 4)).toEqual(["test", "-c", "-tags", "e2e"]);
  expect(argv.slice(-3)).toEqual(["./internal/workflow", "./internal/daemon", "./internal/api"]);
});

// The run's two URLs, which the daemon verb takes from its environment alone: the request names
// neither, since either can carry a credential and the rig keeps the request with the run.
const DAEMON_URLS = {
  RIG_TEXTS_NATS_URL: "nats://rig-nats.invalid:4222",
  RIG_TEXTS_POSTGRES_URL: "postgres://rig@rig-pg.invalid:5432/postgres",
} as const;

/** A label whose built daemon binary is the planted text daemon, and the four files of its run.
 * `verb` runs the daemon verb with DAEMON_URLS in its environment, but for each name in `unset`. */
function daemonRun(daemon: string, extraEnv: Environment = {}) {
  const { label, script, env, commit } = committedLabel();
  const texts = directory("texts");
  const bin = path.join(texts, commit);
  mkdirSync(bin, { recursive: true });
  plant(path.join(bin, "daemon.test"), daemon);
  const work = directory("run");
  const files = {
    request: path.join(work, "request.json"),
    ready: path.join(work, "ready.json"),
    status: path.join(work, "status.json"),
    record: path.join(work, "record.json"),
  };
  writeFileSync(files.request, "{}\n");
  const verb = (unset: readonly (keyof typeof DAEMON_URLS)[] = []) => {
    const given: Environment = { ...env, ...extraEnv, RIG_TEXTS_BIN: texts, ...DAEMON_URLS };
    for (const name of unset) delete given[name];
    return run(
      label,
      given,
      "bash",
      script,
      "daemon",
      files.request,
      files.ready,
      files.status,
      files.record
    );
  };
  return { files, verb };
}

// The planted daemon binary of a whole run: it writes the three files, each holding what the
// entry handed it (the database server and the NATS, its argv, the request's path), and prints its
// PASS line.
const WHOLE_RUN = `#!/bin/sh
printf '%s\\n' "$LEGION_TEST_PG_DSN" "$RIG_TEXTS_NATS_URL" >"$RIG_TEXTS_READY"
printf '%s\\n' "$*" >"$RIG_TEXTS_STATUS"
printf '%s\\n' "$RIG_TEXTS_REQUEST" >"$RIG_TEXTS_RECORD"
echo "--- PASS: TestRigDaemonLive (0.01s)"
`;

/** What a Bazel test action sets for its own test, which the Bun test that runs label-texts.sh
 *  passes on and a rules_go test main would read: label-texts.sh must keep each from the binaries. */
const OUTER_TEST_ENV = {
  TEST_TIMEOUT: "300",
  TESTBRIDGE_TEST_ONLY: "NoSuchOuterTest",
  TEST_SRCDIR: "/outer/test.runfiles",
  TEST_WORKSPACE: "_main",
  TEST_TARGET: "//outer:test",
};

function checkDaemonReport() {
  requireHostTools("bash", "git");
  const xml = path.join(directory("daemon-xml"), "test.xml");
  writeFileSync(xml, "outer test report");
  const daemon = daemonRun(
    `#!/bin/sh
if [ "\${GO_TEST_WRAP:-}" != 0 ] && [ -n "\${XML_OUTPUT_FILE:-}" ]; then
  echo wrapped >"$XML_OUTPUT_FILE"
  exit 1
fi
if env | grep -qE '^(TEST_TIMEOUT|TESTBRIDGE_TEST_ONLY|TEST_SRCDIR|TEST_WORKSPACE|TEST_TARGET)='; then
  echo "the outer test's environment reached the binary" >&2
  exit 1
fi
${WHOLE_RUN.split("\n").slice(1).join("\n")}`,
    { GO_TEST_WRAP: undefined, GO_TEST_WRAP_TESTV: "1", XML_OUTPUT_FILE: xml, ...OUTER_TEST_ENV }
  );
  const result = daemon.verb();
  expect(result.status).toBe(0);
  expect(result.stdout).toContain("--- PASS: TestRigDaemonLive (");
  expect(readFileSync(xml, "utf8")).toBe("outer test report");
}
test("the daemon verb needs the PASS line and its three files", () => {
  checkDaemonReport();
  requireHostTools("bash", "git");

  const whole = daemonRun(WHOLE_RUN);
  const passed = whole.verb();
  expect({ status: passed.status, stderr: passed.status === 0 ? "" : passed.stderr }).toEqual({
    status: 0,
    stderr: "",
  });
  expect(passed.stdout).toContain("--- PASS: TestRigDaemonLive (");
  expect(readFileSync(whole.files.ready, "utf8")).toBe(
    `${DAEMON_URLS.RIG_TEXTS_POSTGRES_URL}\n${DAEMON_URLS.RIG_TEXTS_NATS_URL}\n`
  );
  expect(readFileSync(whole.files.status, "utf8")).toBe("-test.run ^TestRigDaemonLive$ -test.v\n");
  expect(readFileSync(whole.files.record, "utf8")).toBe(`${realpathSync(whole.files.request)}\n`);

  const noRecord = daemonRun(WHOLE_RUN.replace(/^.*RIG_TEXTS_RECORD.*\n/m, ""));
  const unrecorded = noRecord.verb();
  expect(unrecorded.status).toBe(1);
  expect(unrecorded.stderr).toContain(
    `wrote no record file ${realpathSync(path.dirname(noRecord.files.record))}/record.json`
  );

  const noPass = daemonRun(
    WHOLE_RUN.replace(/^echo .*\n/m, "echo 'testing: warning: no tests to run'\necho PASS\n")
  );
  const unpassed = noPass.verb();
  expect(unpassed.status).toBe(1);
  expect(unpassed.stderr).toContain("printed no '--- PASS: TestRigDaemonLive' line");
});

// The request names neither URL, so a run without either variable has no server to run on: the
// verb refuses it before the binary starts, naming the variable and printing no URL.
test("the daemon verb refuses a run with RIG_TEXTS_NATS_URL or RIG_TEXTS_POSTGRES_URL unset", () => {
  requireHostTools("bash", "git");
  // One run serves both refusals: the verb refuses before it touches the run's directory.
  const lacking = daemonRun(WHOLE_RUN);
  for (const name of ["RIG_TEXTS_NATS_URL", "RIG_TEXTS_POSTGRES_URL"] as const) {
    const refused = lacking.verb([name]);
    expect({ name, status: refused.status, ran: existsSync(lacking.files.ready) }).toEqual({
      name,
      status: 2,
      ran: false,
    });
    expect(refused.stderr).toContain(`label-texts: ${name} is unset`);
    for (const url of Object.values(DAEMON_URLS)) expect(refused.stderr).not.toContain(url);
  }
});

// The planted daemon binary refuses each request key it does not handle, naming it, as
// TestRigDaemonLive does; the row shows the entry hands the binary the request's own path and
// passes the refusal on.
test("a request with an unknown field fails naming the field", () => {
  requireHostTools("bash", "git", "jq");
  const refusing = daemonRun(`#!/bin/sh
extra=$(jq -r 'keys | first // empty' "$RIG_TEXTS_REQUEST")
if [ -n "$extra" ]; then
  echo "the daemon request $RIG_TEXTS_REQUEST: json: unknown field \\"$extra\\""
  echo "--- FAIL: TestRigDaemonLive (0.00s)"
  exit 1
fi
${WHOLE_RUN.split("\n").slice(1).join("\n")}`);
  writeFileSync(
    refusing.files.request,
    `${JSON.stringify({ planGuidanceFile: "/rig/guidance.md" })}\n`
  );

  const refused = refusing.verb();

  expect(refused.status).toBe(1);
  expect(refused.stderr).toContain(
    `the daemon request ${realpathSync(refusing.files.request)}: json: unknown field "planGuidanceFile"`
  );
  expect(existsSync(refusing.files.ready)).toBe(false);
});
