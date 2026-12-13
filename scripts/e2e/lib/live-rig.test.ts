import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import {
  type Dirent,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  writeFileSync,
} from "node:fs";
import { join, relative } from "node:path";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { ownGroup, untilExecDone } from "./own-group";
import { procRootOf } from "./proc-root";
import { libRowBoundMs, rowWaits, untilGone } from "./row-waits";
import {
  expectNoMissingHelpers,
  nameMissingHelpers,
  scriptAssignments,
  scriptFunctions,
} from "./script-functions";

// lib/live-rig.sh's three reads that decide a rig run, and its EXIT trap, each taken from the
// library by name and run under the entry scripts' `set -euo pipefail`: live_rig_model, the model
// a proof's panes take and the inputs it refuses with exit 2; live_rig_fetch_source and
// live_rig_fetch, where a pinned commit is fetched from and that a fetch from the checkout leaves
// the checkout's git as it was; live_rig_leftovers, the teardown's read of the processes that
// carry the run's mark (marked_processes, lib/process-tree.sh); and live_rig_cleanup, the EXIT
// trap, with lib/process-tree.sh and lib/run-verdict.sh sourced and its shell the leader of a
// session of its own (`setsid --wait`), which ends every marked process, one of the shell's own
// process group among them, and prints the run's last line though that group is sent SIGHUP in
// its sweep. The fetch rows read a scratch repository of their own, and none reaches the network:
// the public repository's row only reads what live_rig_fetch_source prints.

const lib = join(import.meta.dir, "live-rig.sh");
const processTree = join(import.meta.dir, "process-tree.sh");
const runVerdict = join(import.meta.dir, "run-verdict.sh");
const fn = scriptFunctions(lib);
const assigned = scriptAssignments(lib);

// Every row's bound (rowWaits sets it), registered before the hooks of temporaryDirectories, whose
// removals run under it.
const waits = rowWaits(libRowBoundMs);
const scratch = temporaryDirectories("live-rig-test");
// perl: the row that starts a process starts it in a group of its own (ownGroup, lib/own-group.ts).
const host = hostGate({ programs: ["bash", "git", "perl", "sleep"] });
// setsid: the EXIT trap's row runs its shell as the leader of a session of its own, as an agent's
// bash tool runs an entry script in an issue pod.
const session = hostGate({ programs: ["python3", "setsid"] });
const metadata = hostGate({ programs: ["python3"] });

/** Runs BODY under the entry scripts' options with the functions NAMES of live-rig.sh above it
 * and, when SOURCES is given, those libraries sourced first, in an environment of PATH and ENV
 * alone, so no variable of the host's (an issue pod's ANTHROPIC_BASE_URL among them) reaches it.
 * LAUNCHER, when given, is the command bash runs under (`setsid --wait`). */
function harness(
  names: readonly string[],
  body: string,
  env: Record<string, string> = {},
  sources: readonly string[] = [],
  launcher: readonly string[] = []
) {
  const script = `set -euo pipefail
${nameMissingHelpers(lib)}
${sources.map((source) => `. ${JSON.stringify(source)}`).join("\n")}
${assigned("live_rig_repository")}
${names.map(fn).join("\n")}
${body}`;
  const result = Bun.spawnSync([...launcher, "bash", "-c", script], {
    env: { PATH: process.env.PATH ?? "", ...env },
    stdout: "pipe",
    stderr: "pipe",
  });
  const run = {
    code: result.exitCode,
    out: result.stdout.toString(),
    err: result.stderr.toString(),
  };
  expectNoMissingHelpers(run.out, run.err);
  return run;
}

/** live_rig_model MODEL under ENV: its status, what it printed and its reason. */
function model(name: string, env: Record<string, string> = {}) {
  return harness(["live_rig_model"], `live_rig_model ${JSON.stringify(name)}`, env);
}

host.describe("live_rig_model", () => {
  const base = { LEGION_E2E_MODEL_BASE_URL: "http://127.0.0.1:9/v1" };

  test("takes the stand-in for either when the run names no key", () => {
    expect(model("either")).toEqual({ code: 0, out: "standin\n", err: "" });
  });

  test("takes the gateway for either when the run names a key file", () => {
    const keyFile = join(scratch(), "key");
    writeFileSync(keyFile, "a key\n");
    expect(model("either", { ...base, LEGION_E2E_MODEL_KEY_FILE: keyFile })).toEqual({
      code: 0,
      out: "gateway\n",
      err: "",
    });
  });

  test("takes the gateway for either when the run names a key command", () => {
    expect(model("either", { ...base, LEGION_E2E_MODEL_KEY_COMMAND: "!printf key" })).toEqual({
      code: 0,
      out: "gateway\n",
      err: "",
    });
  });

  test("takes ANTHROPIC_BASE_URL as the gateway's base URL where the run names none", () => {
    expect(
      model("gateway", {
        ANTHROPIC_BASE_URL: "http://127.0.0.1:9/v1",
        LEGION_E2E_MODEL_KEY_COMMAND: "!printf key",
      })
    ).toEqual({ code: 0, out: "gateway\n", err: "" });
  });

  test("refuses the gateway with exit 2 for a run that names no base URL", () => {
    const run = model("gateway", { LEGION_E2E_MODEL_KEY_COMMAND: "!printf key" });
    expect(run.code).toBe(2);
    expect(run.out).toBe("");
    expect(run.err).toContain("names no base URL");
    expect(run.err).toContain("LEGION_E2E_MODEL_BASE_URL");
  });

  test("refuses the gateway with exit 2 for a run that names no key", () => {
    const run = model("gateway", base);
    expect(run.code).toBe(2);
    expect(run.out).toBe("");
    expect(run.err).toContain("names no key");
    expect(run.err).toContain("LEGION_E2E_MODEL_KEY_COMMAND");
    expect(run.err).toContain("LEGION_E2E_MODEL_KEY_FILE");
  });

  test("refuses the stand-in with exit 2 for a run that names a key", () => {
    const run = model("standin", { LEGION_E2E_MODEL_KEY_FILE: "/nonexistent/key" });
    expect(run.code).toBe(2);
    expect(run.out).toBe("");
    expect(run.err).toContain("reads no key");
  });

  test("refuses a model it does not know with exit 2", () => {
    const run = model("bogus", { ...base, LEGION_E2E_MODEL_KEY_COMMAND: "!printf key" });
    expect(run.code).toBe(2);
    expect(run.out).toBe("");
    expect(run.err).toBe(
      "the proof asks for the model 'bogus': it is standin, gateway or either\n"
    );
  });
});

/** A git command in HOME's own environment (versionControlEnvironment(home)), which throws on failure. */
function git(home: string, args: readonly string[], input?: string): string {
  const result = Bun.spawnSync(["git", ...args], {
    env: {
      PATH: process.env.PATH ?? "",
      ...versionControlEnvironment(home),
      GIT_AUTHOR_NAME: "Legion Test",
      GIT_AUTHOR_EMAIL: "legion-test@example.invalid",
      GIT_COMMITTER_NAME: "Legion Test",
      GIT_COMMITTER_EMAIL: "legion-test@example.invalid",
    },
    stdin: input === undefined ? "ignore" : new TextEncoder().encode(input),
    stdout: "pipe",
    stderr: "pipe",
  });
  if (result.exitCode !== 0) {
    throw new Error(`git ${args.join(" ")} exited ${result.exitCode}: ${result.stderr.toString()}`);
  }
  return result.stdout.toString().trim();
}

/**
 * A scratch checkout under DIR: a repository on `main` of two commits, each with a file of its own,
 * made with git's plumbing (no `git commit`, which an issue pod's git wrapper hands to Legion).
 * The first commit is no ref's tip, as a pinned commit is none of the checkout's.
 */
function scratchCheckout(dir: string) {
  const home = join(dir, "home");
  mkdirSync(home);
  const checkout = join(dir, "checkout");
  git(home, ["init", "--quiet", "--initial-branch=main", checkout]);
  const commit = (content: string, parent?: string) => {
    const blob = git(home, ["-C", checkout, "hash-object", "-w", "--stdin"], content);
    const tree = git(home, ["-C", checkout, "mktree"], `100644 blob ${blob}\tREADME\n`);
    const made = git(home, [
      "-C",
      checkout,
      "commit-tree",
      ...(parent === undefined ? [] : ["-p", parent]),
      "-m",
      content,
      tree,
    ]);
    git(home, ["-C", checkout, "update-ref", "refs/heads/main", made]);
    return made;
  };
  const pinned = commit("the pinned commit\n");
  const tip = commit("the checkout's head\n", pinned);
  return { home, checkout, pinned, tip };
}

/** Everything a checkout's git holds: its refs, its objects, and each file under .git by its
 * path and the hash of its bytes, so a write of any kind there shows. */
function gitState(home: string, checkout: string) {
  const gitDir = join(checkout, ".git");
  const entries: Dirent[] = readdirSync(gitDir, { recursive: true, withFileTypes: true });
  const files = entries
    .filter((entry) => entry.isFile())
    .map((entry) => {
      const path = join(entry.parentPath, entry.name);
      return `${relative(gitDir, path)} ${createHash("sha256").update(readFileSync(path)).digest("hex")}`;
    })
    .sort();
  return {
    head: git(home, ["-C", checkout, "symbolic-ref", "HEAD"]),
    refs: git(home, ["-C", checkout, "for-each-ref", "--format=%(objectname) %(refname)"]),
    objects: git(home, [
      "-C",
      checkout,
      "cat-file",
      "--batch-all-objects",
      "--batch-check=%(objectname) %(objecttype)",
    ]),
    files,
  };
}

host.describe("where the run fetches a pinned commit from", () => {
  test("is the checkout for a commit its git holds", () => {
    const { home, checkout, pinned } = scratchCheckout(scratch());
    const run = harness(
      ["live_rig_fetch_source"],
      `live_rig_fetch_source ${JSON.stringify(checkout)} ${pinned}`,
      versionControlEnvironment(home)
    );
    expect(run).toEqual({ code: 0, out: "checkout\n", err: "" });
  });

  test("is the public repository for a commit the checkout's git does not hold", () => {
    const { home, checkout } = scratchCheckout(scratch());
    const absent = "0123456789abcdef0123456789abcdef01234567";
    const run = harness(
      ["live_rig_fetch_source"],
      `live_rig_fetch_source ${JSON.stringify(checkout)} ${absent}`,
      versionControlEnvironment(home)
    );
    expect(run).toEqual({ code: 0, out: "https://github.com/cybermonklabs/legion.git\n", err: "" });
  });

  test("and a fetch from the checkout checks the commit out in the run's own repository and leaves the checkout's git as it was", () => {
    const dir = scratch();
    const { home, checkout, pinned } = scratchCheckout(dir);
    const before = gitState(home, checkout);
    const repo = join(dir, "work", "pinned");
    const tree = join(dir, "work", "listener-src");
    const run = harness(
      ["live_rig_fetch_source", "live_rig_fetch"],
      `git init --quiet ${JSON.stringify(repo)}
live_rig_fetch ${JSON.stringify(repo)} ${JSON.stringify(checkout)} ${pinned} ${JSON.stringify(tree)}`,
      versionControlEnvironment(home)
    );
    expect(run).toEqual({ code: 0, out: "checkout\n", err: "" });
    expect(git(home, ["-C", tree, "rev-parse", "HEAD"])).toBe(pinned);
    expect(readFileSync(join(tree, "README"), "utf8")).toBe("the pinned commit\n");
    // Detached, one commit deep, and in the run's own repository, not the checkout's.
    expect(git(home, ["-C", tree, "rev-parse", "--abbrev-ref", "HEAD"])).toBe("HEAD");
    expect(git(home, ["-C", repo, "rev-parse", "--is-shallow-repository"])).toBe("true");
    expect(git(home, ["-C", tree, "rev-parse", "--path-format=absolute", "--git-common-dir"])).toBe(
      join(repo, ".git")
    );
    expect(gitState(home, checkout)).toEqual(before);
  });
});

host.describe("live_rig_leftovers, the teardown's read", () => {
  test("names a process that carries the run's mark, and none once it has ended", async () => {
    const dir = scratch();
    const work = join(dir, "work");
    mkdirSync(work);
    // The teardown's read as the run makes it, in a shell that marks its own run, over a proc
    // root of the row's own processes (lib/proc-root.ts).
    const body = `export LEGION_E2E_RUN=$WORK
live_rig_leftovers "$WORK"`;
    const child = Bun.spawn(ownGroup(["sleep", "600"]), {
      env: { PATH: process.env.PATH ?? "", LEGION_E2E_RUN: work },
      stdout: "ignore",
      stderr: "ignore",
    });
    try {
      // The walk names the process only once its exec of sleep has laid out its environment
      // (untilExecDone, lib/own-group.ts).
      await untilExecDone(child.pid, "sleep", waits.end());
      const alive = harness(
        ["live_rig_leftovers"],
        body,
        { WORK: work, proc_root: procRootOf(dir, [child.pid, process.pid]) },
        [processTree]
      );
      expect(alive.err).toBe("");
      expect(alive.code).toBe(0);
      expect(alive.out).toMatch(
        new RegExp(`^${child.pid} ppid \\d+ pgid ${child.pid} .*: sleep 600\\n$`)
      );
    } finally {
      child.kill("SIGKILL");
    }
    await untilGone(child.pid, "the marked sleep", waits.end());
    const ended = harness(
      ["live_rig_leftovers"],
      body,
      { WORK: work, proc_root: procRootOf(dir, [child.pid, process.pid]) },
      [processTree]
    );
    expect(ended).toEqual({ code: 0, out: "", err: "" });
  });
});

host.describe("the rig's final evidence", () => {
  const proof = [
    "=== RUN   TestReconnect",
    "ok delivery (1s)",
    "a driver note",
    "FAIL original-launch: the launch ended",
    "    reconnect violation delivery: message 4 missing",
    "--- FAIL: TestReconnect (1.00s)",
    "",
  ].join("\n");
  const outcome =
    "ok delivery (1s)\nFAIL original-launch: the launch ended\n    reconnect violation delivery: message 4 missing\n";
  const passedProof =
    "=== RUN   TestReconnect\nok delivery (1s)\n--- PASS: TestReconnect (1.00s)\n";

  for (const row of [
    { name: "a passing driver", driver: "0", check: "teardown", end: true, status: 0, code: 0 },
    {
      name: "a failed base driver",
      driver: "17",
      check: "proof",
      end: false,
      status: 1,
      code: 17,
      preserve: true,
    },
    {
      name: "a failed driver under the default wrapper status",
      driver: "17",
      check: "proof",
      end: false,
      status: 1,
      code: 1,
    },
    {
      name: "a teardown failure after a passing driver",
      driver: "0",
      check: "teardown",
      end: false,
      status: 3,
      code: 3,
    },
    {
      name: "a setup refusal before the driver",
      driver: "not-started",
      check: "prerequisites",
      end: false,
      status: 2,
      code: 2,
    },
    {
      name: "an exit zero before the end",
      driver: "0",
      check: "proof",
      end: false,
      status: 0,
      code: 1,
    },
    {
      name: "an expected driver failure",
      driver: "17",
      check: "teardown",
      end: true,
      status: 0,
      code: 0,
      preserve: true,
    },
  ]) {
    metadata.test(`records ${row.name} before its final verdict`, () => {
      const dir = scratch();
      const work = join(dir, "work");
      mkdirSync(join(work, "base-tree"), { recursive: true });
      if (row.driver !== "not-started") {
        writeFileSync(join(dir, "proof.log"), row.driver === "0" ? passedProof : proof);
      }
      const run = harness(
        ["live_rig_write_evidence", "live_rig_cleanup"],
        `work=$WORK evidence=$EVIDENCE proof_label='live rig evidence' check=$CHECK started=$SECONDS
live_rig_driver_status=$DRIVER_STATUS
${"preserve" in row ? "live_rig_preserve_driver_status=yes" : ""}
trap live_rig_cleanup EXIT
${row.end ? "run_end" : `exit ${row.status}`}`,
        { WORK: work, EVIDENCE: dir, CHECK: row.check, DRIVER_STATUS: row.driver },
        [runVerdict]
      );
      expect(run.code).toBe(row.code);
      expect(existsSync(work)).toBe(false);
      expect(readFileSync(join(dir, "driver-exit-status.txt"), "utf8")).toBe(`${row.driver}\n`);
      if (row.driver === "not-started") {
        expect(existsSync(join(dir, "outcome.txt"))).toBe(false);
      } else {
        expect(readFileSync(join(dir, "outcome.txt"), "utf8")).toBe(
          row.driver === "0" ? "ok delivery (1s)\n" : outcome
        );
      }
      if (row.code === 0) {
        expect(run.err).toBe("");
        expect(run.out).toMatch(/^live rig evidence e2e: PASS in \d+s \(evidence: .+\)\n$/);
      } else {
        expect(run.out).not.toContain("e2e: PASS");
        expect(run.err).toMatch(
          new RegExp(
            `live rig evidence e2e: FAIL at ${row.check} after \\d+s \\(evidence: .+\\)\\n$`
          )
        );
      }
    });
  }

  metadata.test(
    "fails before PASS when it cannot write the outcome, after removing the work tree",
    () => {
      const dir = scratch();
      const work = join(dir, "work");
      mkdirSync(join(work, "base-tree"), { recursive: true });
      mkdirSync(join(dir, "outcome.txt"));
      writeFileSync(join(dir, "proof.log"), passedProof);
      const run = harness(
        ["live_rig_write_evidence", "live_rig_cleanup"],
        `work=$WORK evidence=$EVIDENCE proof_label='live rig evidence' check=teardown started=$SECONDS
live_rig_driver_status=0
trap live_rig_cleanup EXIT
run_end`,
        { WORK: work, EVIDENCE: dir },
        [runVerdict]
      );
      expect(run.code).toBe(1);
      expect(existsSync(work)).toBe(false);
      expect(readFileSync(join(dir, "driver-exit-status.txt"), "utf8")).toBe("0\n");
      expect(run.out).not.toContain("e2e: PASS");
      expect(run.err).toContain("outcome.txt");
      expect(run.err).toMatch(
        /live rig evidence e2e: FAIL at evidence after \d+s \(evidence: .+\)\n$/
      );
    }
  );
});

host.describe("live_rig_cleanup, the run's EXIT trap", () => {
  // The sweep a run's EXIT trap makes (stop_marked_processes) over the processes a run leaves when
  // it ends by a signal: one in the run's own process group, as the driver and the nats-server it
  // starts are, which here ignores SIGHUP as the nats-server does (a reload), and one in a group
  // of its own, as each pane is. The shell is the leader of a session of its own, as an agent's
  // bash tool runs live-rig-smoke.sh in an issue pod, so its group is orphaned. An issue pod's
  // kernel sends that group SIGHUP and then SIGCONT when the sweep's next read exits after a
  // SIGSTOP (live_rig_cleanup's comment), and Linux, CI's kernel, sends nothing then, so the row
  // sends them itself, on every run and on any kernel: its `kill`, a function over the builtin
  // that freeze_if and stop_tree call by name, sends them to the shell's group (`kill 0`) right
  // after each SIGSTOP of a process of that group. It reads the process's group before the stop,
  // so no read of its own exits while that process is stopped. A watcher that read the process's
  // state could miss a stop that the sweep turns into a kill within a millisecond. The sweep reads
  // a proc root of the row's own processes (lib/proc-root.ts), which the shell makes with one
  // `ln -s` an entry.
  session.test(
    "ends every marked process, one of the run's own process group among them, and prints the run's last line",
    async () => {
      const dir = scratch();
      const work = join(dir, "work");
      mkdirSync(work);
      const body = `export LEGION_E2E_RUN=$WORK
work=$WORK evidence=$EVIDENCE proof_label='live rig cleanup' check=proof started=$SECONDS
shell_group=$(proc_group "$$")
kill() {
  local group=
  [ "$1" != -STOP ] || group=$(proc_group "$2")
  builtin kill "$@" || return
  [ -n "$group" ] && [ "$group" = "$shell_group" ] || return 0
  echo "sent the shell's group SIGHUP and SIGCONT after stopping $2"
  builtin kill -HUP 0
  builtin kill -CONT 0
}
( trap '' HUP; exec sleep 600 ) </dev/null >/dev/null 2>&1 {harness_stderr}>&- &
echo "group $!"
setsid sleep 600 </dev/null >/dev/null 2>&1 {harness_stderr}>&- &
echo "own $!"
mkdir "$PROCROOT"
ln -s "/proc/$$" "$PROCROOT/$$"
for pid in $(jobs -p); do
  ln -s "/proc/$pid" "$PROCROOT/$pid"
  for try in $(seq 200); do
    environ=$(tr '\\0' '\\n' <"/proc/$pid/environ" 2>/dev/null) || environ=
    [[ $'\\n'$environ$'\\n' == *$'\\n'"LEGION_E2E_RUN=$WORK"$'\\n'* ]] && break
    [ "$try" -lt 200 ] || { echo "no mark on $pid" >&2; exit 1; }
    sleep 0.05
  done
done
proc_root=$PROCROOT
live_rig_cleanup`;
      const run = harness(
        ["live_rig_write_evidence", "live_rig_cleanup"],
        body,
        { WORK: work, EVIDENCE: dir, PROCROOT: join(dir, "proc") },
        [processTree, runVerdict],
        ["setsid", "--wait"]
      );
      const pids = [...run.out.matchAll(/^(?:group|own) (\d+)$/gm)].map((found) =>
        Number(found[1])
      );
      try {
        expect(pids).toHaveLength(2);
        expect(run.err).toContain("live rig cleanup e2e: FAIL at proof after ");
        expect(readFileSync(join(dir, "driver-exit-status.txt"), "utf8")).toBe("not-started\n");
        // The row's SIGHUP reached the shell's group inside the sweep, and the line above came after.
        expect(run.out).toContain(
          `sent the shell's group SIGHUP and SIGCONT after stopping ${pids[0]}\n`
        );
        for (const pid of pids)
          await untilGone(pid, "a marked process the EXIT trap swept", waits.end());
      } finally {
        for (const pid of pids) {
          try {
            process.kill(pid, "SIGKILL");
          } catch {
            // ended already
          }
        }
      }
    }
  );
});
