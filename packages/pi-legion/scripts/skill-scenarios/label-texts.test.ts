import { expect, test } from "bun:test";
import { chmodSync, copyFileSync, existsSync, mkdirSync, writeFileSync } from "node:fs";
import path from "node:path";
import { hostTool, requireHostTools } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { REQUEST_TIMEOUT_MS } from "./production-dispatch";
import { hostToolsBin, realGit } from "./tree-key-fixtures";

// The test copies the entry into a checkout it owns so it can run without the label's binaries.
const entry = path.join(import.meta.dir, "label-texts.sh");
const scripts = path.join("packages", "pi-legion", "scripts", "skill-scenarios");
const tests = [
  ["workflow", "rig_world_test.go"],
  ["daemon", "rig_launch_test.go"],
  ["api", "rig_plan_test.go"],
  ["daemon", "rig_daemon_test.go"],
  ["daemon", "rig_daemon_live_test.go"],
] as const;

const directory = temporaryDirectories("label-texts");
/** The host's own bash and git, read here, before any directory of a row's own goes first on a
 * child's PATH (docs/testing/bun-tests.md, hostTool): each row's child runs under a HOME of its own
 * (bareLabel), where a mise shim of one of them finds no configuration it trusts and exits before
 * the program runs. */
const HOST_TOOLS = { bash: hostTool("bash"), git: realGit };
/** A directory of a link to each of HOST_TOOLS, first on each child's PATH (bareLabel). */
const hostBin = hostToolsBin("label-texts-tools", HOST_TOOLS);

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

/** Commits the label with the files the entry expects to find in it. */
function committedLabel() {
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
  return { label, script, env, commit: git("rev-parse", "HEAD") };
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

// The run's two URLs, which the daemon verb takes from its environment alone: the request names
// neither, since either can carry a credential and the rig keeps the request with the run.
const DAEMON_URLS = {
  RIG_TEXTS_NATS_URL: "nats://rig-nats.invalid:4222",
  RIG_TEXTS_POSTGRES_URL: "postgres://rig@rig-pg.invalid:5432/postgres",
} as const;

/** A label whose built daemon binary is the planted text daemon, and the four files of its run.
 * `verb` runs the daemon verb with DAEMON_URLS in its environment, but for each name in `unset`. */
function daemonRun(daemon: string) {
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
  const verb = (unset: readonly (keyof typeof DAEMON_URLS)[]) => {
    const given: Environment = { ...env, RIG_TEXTS_BIN: texts, ...DAEMON_URLS };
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
  return { files: { ready: files.ready }, verb };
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
