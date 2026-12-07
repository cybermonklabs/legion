import { beforeAll, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import {
  chmodSync,
  copyFileSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  renameSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import { hostTool, requireHostTools } from "@legion/test-fixtures/host-tools";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { failingStep, KEY_STEPS, realGit } from "./tree-key-fixtures";

// label-texts.sh is the one entry the rig calls in a label's checkout. Each row copies it into a
// label of its own, a directory laid out as a checkout, so the row decides what that label holds.
const entry = path.join(import.meta.dir, "label-texts.sh");
const scripts = path.join("packages", "pi-legion", "scripts", "skill-scenarios");
const tests = [
  ["workflow", "rig_world_test.go", "TestRigWorld"],
  ["daemon", "rig_launch_test.go", "TestRigLaunch"],
  ["api", "rig_plan_test.go", "TestRigPlanCheck"],
] as const;

const directory = temporaryDirectories("label-texts");
/** The host's own bash and git, read here, before any directory of a row's own goes first on a
 * child's PATH (docs/testing/bun-tests.md, hostTool): each row's child runs under a HOME of its own
 * (bareLabel), where a mise shim of one of them finds no configuration it trusts and exits before
 * the program runs. */
const HOST_TOOLS = { bash: hostTool("bash"), git: realGit };
/** A directory of a link to each of HOST_TOOLS, first on each child's PATH (bareLabel). */
const hostBin = temporaryDirectory("label-texts-tools");
beforeAll(() => {
  for (const [name, tool] of Object.entries(HOST_TOOLS))
    if (tool !== null) symlinkSync(tool, path.join(hostBin, name));
});

type Environment = Record<string, string | undefined>;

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

function run(cwd: string, env: Environment, ...argv: string[]) {
  const ran = Bun.spawnSync(argv, { cwd, env, stdout: "pipe", stderr: "pipe" });
  return { status: ran.exitCode, stdout: ran.stdout.toString(), stderr: ran.stderr.toString() };
}

// RIG_TEXTS_BIN is set, outside the label, so require_tests alone can refuse the label: with it
// unset, require_bin's own exit 2 would pass the row whatever require_tests does.
test("build in a label without the three test files exits 2, naming each missing test", () => {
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
// entry's test were still there. The label holds this checkout's own three test files at their
// own paths; with them all, the build gets past the tests' check to the compile (the planted go
// fails it, exit 1); with internal/workflow moved, it stops at the check, exit 2, naming the file
// and its test. A refactor of this checkout that moves a test file fails the copy below by name.
test("a label whose engine's package moved is refused by name, and one with this checkout's three tests is not", () => {
  requireHostTools("bash", "git");
  const { label, script, env } = bareLabel();
  const root = path.resolve(import.meta.dir, "../../../..");
  for (const [pkg, file] of tests) {
    const from = path.join(root, "packages", "daemon", "internal", pkg, file);
    const dir = path.join(label, "packages", "daemon", "internal", pkg);
    mkdirSync(dir, { recursive: true });
    copyFileSync(from, path.join(dir, file));
  }
  const identity = ["-c", "user.name=Label Test", "-c", "user.email=label@example.invalid"];
  for (const args of [
    ["-c", "init.defaultBranch=main", "init", "-q"],
    ["add", "-A"],
    ["commit", "-qm", "label"],
  ]) {
    const ran = run(label, env, "git", ...identity, ...args);
    if (ran.status !== 0) throw new Error(`git ${args.join(" ")}: ${ran.status} ${ran.stderr}`);
  }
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

// A test binary exits 0 when -test.run selects nothing, printing a warning and PASS. The label
// below holds the three test files, and its built world binary is such a binary: a planted
// executable that prints what a Go test binary prints when it selects no test, so the row needs
// no Go toolchain and controls exactly that output.
test("world refuses a binary that ran no test, naming the missing PASS line", () => {
  requireHostTools("bash", "git");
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
    return ran.stdout.trim();
  };
  git("-c", "init.defaultBranch=main", "init", "-q");
  git("add", "-A");
  git("commit", "-qm", "label");
  const texts = directory("texts");
  const bin = path.join(texts, git("rev-parse", "HEAD"));
  mkdirSync(bin, { recursive: true });
  const binary = path.join(bin, "workflow.test");
  writeFileSync(binary, "#!/bin/sh\necho 'testing: warning: no tests to run'\necho PASS\nexit 0\n");
  chmodSync(binary, 0o755);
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

// A go that answers the entry's one compile, `go test -c -o <dir>/ <packages>`, with a stand-in
// binary for each package, named as go names them, that prints its test's PASS line.
const GO = `#!/bin/sh
while [ "$#" -gt 0 ]; do
  if [ "$1" = -o ]; then out=$2; fi
  shift
done
for pair in workflow:TestRigWorld daemon:TestRigLaunch api:TestRigPlanCheck; do
  printf '#!/bin/sh\\necho "--- PASS: %s (0.00s)"\\n' "\${pair#*:}" >"\${out}\${pair%%:*}.test"
  chmod +x "\${out}\${pair%%:*}.test"
done
`;

// Catches: a build that writes its binaries into the label's checkout, where git status lists them
// and jj snapshots them into the developer's working-copy commit, and one that takes a directory
// inside the checkout or none at all.
test("build compiles into RIG_TEXTS_BIN and leaves the label's checkout as it was, and refuses a RIG_TEXTS_BIN inside it or unset", () => {
  requireHostTools("bash", "git");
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
    return ran.stdout.trim();
  };
  git("-c", "init.defaultBranch=main", "init", "-q");
  git("add", "-A");
  git("commit", "-qm", "label");
  const tools = directory("go");
  writeFileSync(path.join(tools, "go"), GO, { mode: 0o755 });
  const withGo = { ...env, PATH: `${tools}:${env.PATH ?? ""}` };
  const out = directory("texts");

  const built = run(label, { ...withGo, RIG_TEXTS_BIN: out }, "bash", script, "build");

  expect({ status: built.status, stderr: built.status === 0 ? "" : built.stderr }).toEqual({
    status: 0,
    stderr: "",
  });
  for (const [, , name] of tests) expect(built.stdout).toContain(`--- PASS: ${name} (`);
  expect(git("status", "--porcelain", "--untracked-files=all", "--ignored")).toBe("");
  expect(existsSync(path.join(out, git("rev-parse", "HEAD"), "built"))).toBe(true);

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
