import { describe, expect, test } from "bun:test";
import { createHash, randomBytes } from "node:crypto";
import {
  chmodSync,
  cpSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  realpathSync,
  rmSync,
  statSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { skipWithout } from "@legion/test-fixtures/host-tools";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { argMaxForceHolds } from "../../../../scripts/e2e/lib/arg-max-force";
import { ownGroup, untilExecDone } from "../../../../scripts/e2e/lib/own-group";
import { procRootOf } from "../../../../scripts/e2e/lib/proc-root";
import { DAEMON_MODULE, workerPane } from "./daemon-pane";
import {
  assignment,
  callerPath,
  controllerFixture,
  defs,
  type FakeRelease,
  fn,
  inDeveloperHome,
  jsonLines,
  PANE_USES,
  paneUses,
  plantScored,
  rigFixtures,
  root,
  scenarios,
  sha256,
  WORLD_VARS,
} from "./rig-test-lib";
import { RIG_WORLD, WORLD_PROJECT, worldIssueKey } from "./rig-world";
import { RunRow } from "./scored-runs-contracts";
import { RIG_STEP, SCRIPT_RUN, VCS_COMMAND } from "./test-limit";

const { waits, childCwd, childEnv, childSpawn, bash, freshDir, fakeRelease, git } = rigFixtures(
  import.meta.path
);

// Catches: a child of this file that starts in the test runner's cwd, or a work directory in the
// developer's home. Either way the developer's home is above the child's cwd, where a mise shim
// run under the test's HOME exits 1 (childCwd). Every child that gets the test's HOME starts
// through childSpawn, and bash() is one of them, so this row holds each one. CI's PATH holds no
// mise shim, so services_up's row passes in CI either way. Without childCwd this row fails in CI
// too, because a runner's checkout is in the runner's home.
test("a child of this file starts in childCwd, outside the developer's home", () => {
  const cwd = realpathSync(childCwd);
  expect(bash("pwd -P")).toEqual({ code: 0, stdout: `${cwd}\n`, stderr: "" });
  expect({ cwd, inDeveloperHome: inDeveloperHome(cwd) }).toEqual({ cwd, inDeveloperHome: false });
});

// cmd_profile records the label's commit in built-from with checkout_commit. A git worktree holds
// no .jj, and jj alone printed an empty commit line for it.
describe("checkout_commit", () => {
  const git = (dir: string, ...args: string[]) => {
    const result = childSpawn({ ...VCS_COMMAND, part: `git ${args.join(" ")}` }, [
      "git",
      "-C",
      dir,
      "-c",
      "user.name=Rig Test",
      "-c",
      "user.email=rig@example.invalid",
      "-c",
      "commit.gpgsign=false",
      ...args,
    ]);
    if (result.exitCode !== 0) throw new Error(`git ${args.join(" ")}: ${result.stderr}`);
    return result.stdout.toString().trim();
  };
  function gitCheckout() {
    const dir = freshDir("git-checkout");
    git(dir, "init", "-q", "-b", "main");
    writeFileSync(path.join(dir, "a.txt"), "a\n");
    git(dir, "add", "-A");
    git(dir, "commit", "-qm", "first");
    const first = git(dir, "rev-parse", "HEAD");
    writeFileSync(path.join(dir, "b.txt"), "b\n");
    git(dir, "add", "-A");
    git(dir, "commit", "-qm", "second");
    return { dir, first, head: git(dir, "rev-parse", "HEAD") };
  }
  const commit = (dir: string) => bash(`${fn("checkout_commit")}\ncheckout_commit "$1"`, [dir]);

  // Catches: a checkout_commit that reads jj alone (an empty line for git), or names no parents.
  test("a clean git checkout prints its HEAD and HEAD's parents", () => {
    const { dir, first, head } = gitCheckout();
    expect(commit(dir)).toEqual({ code: 0, stdout: `${head} parents=${first}\n`, stderr: "" });
  });

  // Catches: a built-from that names a commit the label's files do not match.
  test("a git checkout with a change git status lists is marked dirty", () => {
    const { dir, first, head } = gitCheckout();
    writeFileSync(path.join(dir, "a.txt"), "changed\n");
    expect(commit(dir).stdout).toBe(`${head} parents=${first} dirty\n`);
  });

  // Catches: a checkout_commit that hides a failed read, which cmd_profile would record as an
  // empty commit line.
  test("a directory that is no checkout fails", () => {
    expect(commit(freshDir("no-checkout")).code).not.toBe(0);
  });
});

// cmd_live_read reads every path skill_reads prints. A skill can hold examples/ beside
// references/ (asd-ste100 holds examples/), and a read of SKILL.md and references/ alone left
// examples/ unread.
describe("skill_reads", () => {
  function checkout() {
    const co = freshDir("skills-checkout");
    const skill = path.join(co, "skills", "demo");
    for (const file of [
      "SKILL.md",
      "references/rules.md",
      "examples/before-after.md",
      "examples/data.json",
      "LICENSE",
    ]) {
      mkdirSync(path.dirname(path.join(skill, file)), { recursive: true });
      writeFileSync(path.join(skill, file), `${file}\n`);
    }
    return co;
  }
  const reads = (co: string, skill: string) =>
    bash(`${fn("fail")}\n${fn("skill_reads")}\nskill_reads "$1" "$2"`, [co, skill]);

  // Catches: a list that leaves examples/ out, or reads a file that is not markdown.
  test("SKILL.md first, then every other markdown file in byte order", () => {
    expect(reads(checkout(), "demo")).toEqual({
      code: 0,
      stdout: [
        "skill://demo",
        "skill://demo/examples/before-after.md",
        "skill://demo/references/rules.md",
        "",
      ].join("\n"),
      stderr: "",
    });
  });

  // Catches: a live read of a skill the checkout does not have, which reads nothing and passes.
  test("a skill the checkout lacks fails, naming it", () => {
    const co = checkout();
    const { code, stderr } = reads(co, "absent");
    expect(code).toBe(1);
    expect(stderr).toContain(`${co} has no skill absent`);
  });
});

// Oh My Pi walks a run's cwd's ancestors for a project `.omp`, past the run's own HOME. Under a
// work directory below the operator's HOME, a live read loaded the operator's plugins from
// $HOME/.omp in place of the label's packed ones, and nothing scored that as a failure.
describe("omp_ancestor", () => {
  const ancestor = (dir: string) => bash(`${fn("omp_ancestor")}\nomp_ancestor "$1"`, [dir]);

  // Catches: a check that misses a `.omp` above the work directory, the measured case.
  test("names the nearest ancestor that holds .omp", () => {
    const top = freshDir("omp-above");
    mkdirSync(path.join(top, ".omp"));
    const work = path.join(top, "a", "work");
    expect(ancestor(work)).toEqual({ code: 0, stdout: `${top}/.omp\n`, stderr: "" });
  });

  // Catches: a check that starts at the parent and so misses the work directory's own `.omp`.
  test("the work directory's own .omp counts", () => {
    const work = freshDir("omp-self");
    writeFileSync(path.join(work, ".omp"), "");
    expect(ancestor(work).stdout).toBe(`${work}/.omp\n`);
  });

  // Catches: a check that refuses every work directory.
  test("prints nothing and fails when no ancestor holds .omp", () => {
    expect(ancestor(path.join(freshDir("omp-none"), "work"))).toEqual({
      code: 1,
      stdout: "",
      stderr: "",
    });
  });

  // Catches: a rig.sh that defines the check and never runs it.
  test("rig.sh refuses such a work directory before it makes it, naming the .omp", () => {
    const top = freshDir("omp-rig");
    mkdirSync(path.join(top, ".omp"));
    const work = path.join(top, "work");
    const result = childSpawn(
      { ...RIG_STEP, part: "rig.sh score" },
      ["bash", path.join(import.meta.dir, "rig.sh"), "score"],
      { SKILL_SCENARIOS_WORK: work }
    );
    expect(result.exitCode).toBe(1);
    expect(result.stderr.toString()).toContain(`${top}/.omp`);
    expect(existsSync(work)).toBe(false);
  });
});

// A spec-writing or spec-rewrite batch takes one run, numbered one above the highest run of its
// scenario and label in the map, so a later batch never replaces an earlier run (cmd_run replaces a
// run of its name).
describe("next_run", () => {
  const next = (work: string, scenario: string, label: string) =>
    bash(`${fn("next_run")}\nwork=$1 maps=$1/maps\nnext_run "$2" "$3"`, [work, scenario, label]);

  // Catches: numbering that starts over at 1 and so overwrites run 1, or that counts directories
  // instead of reading their numbers.
  test("one above the highest number of the scenario and label", () => {
    const work = freshDir("numbering");
    for (const run of [
      "spec-writing-s1-1",
      "spec-writing-s1-10",
      "spec-writing-s1-x-4",
      "spec-writing-s1-2-7",
      "spec-rewrite-s1-30",
      "spec-writing-main-40",
    ])
      mkdirSync(path.join(work, "maps", "runs", run), { recursive: true });
    writeFileSync(path.join(work, "maps", "runs", "spec-writing-s1-99"), "");
    expect(next(work, "spec-writing", "s1")).toEqual({ code: 0, stdout: "11\n", stderr: "" });
  });

  // Catches: a first batch that fails because $work/maps/runs does not exist yet.
  test("1 when the label has no run of the scenario", () => {
    expect(next(freshDir("numbering-empty"), "spec-rewrite", "s1").stdout).toBe("1\n");
  });
});

// A batch given SKILL_SCENARIOS_POSTGRES_URL makes each run's database on that server
// (own_dispatch), and names the server in its notes, its failures and each run's dispatch.json.
describe("safe_url", () => {
  const pgUrl = path.join(root, "packages/envoy/scripts/lib/pg-url.sh");
  // Catches: a note, a failure message or a run's dispatch.json that prints the password of a
  // server the operator gave, in a Postgres URL's user info as libpq reads it (to the first `@`,
  // a `?` in the password included), in its `password=` or `sslpassword=` parameter (its key
  // percent-decoded, as libpq reads `%70assword=`), or in a NATS
  // URL's user info as Go's net/url reads it (to the last `@`), or the whole of a NATS token (user
  // info with no `:`, which nats.go sends as the token); a query left with a dangling `?`
  // or `&`; a safe_url that changes a URL with no password in it; and a URL pg-url.sh refuses (a
  // raw `@` in its hosts) printed as it is, where safe_url prints a placeholder.
  test("safe_url drops the password of a URL and keeps the rest", () => {
    expect(
      bash(`. ${JSON.stringify(pgUrl)}\n${fn("safe_url")}\nfor url; do safe_url "$url"; done`, [
        "postgres://u:p@h:1/d",
        "postgres://u@h:1/d",
        "nats://127.0.0.1:4222",
        "postgres://u:?@127.0.0.1:5433/legion_test",
        "postgres://u@localhost:5432@10.1.2.3/db",
        "postgres://u@127.0.0.1:5433/d?sslmode=disable&password=p&application_name=x",
        "postgresql://u@127.0.0.1:5433/d?sslpassword=p",
        "postgres://u:p@127.0.0.1:5433/d?password=p&sslmode=disable",
        "nats://u:p@ss@127.0.0.1:4222",
        "postgres://u@127.0.0.1:5433/d?%70assword=p&sslmode=disable",
        "nats://tok3n@127.0.0.1:4222/p?q",
      ])
    ).toEqual({
      code: 0,
      stdout:
        "postgres://u@h:1/d\npostgres://u@h:1/d\nnats://127.0.0.1:4222\n" +
        "postgres://u@127.0.0.1:5433/legion_test\n" +
        "<a Postgres URL pg-url.sh refuses>\n" +
        "postgres://u@127.0.0.1:5433/d?sslmode=disable&application_name=x\n" +
        "postgresql://u@127.0.0.1:5433/d\n" +
        "postgres://u@127.0.0.1:5433/d?sslmode=disable\n" +
        "nats://u@127.0.0.1:4222\n" +
        "postgres://u@127.0.0.1:5433/d?sslmode=disable\n" +
        "nats://127.0.0.1:4222/p?q\n",
      stderr: "-: refused a Postgres URL: a host holds a raw @ (the URL is not printed)\n",
    });
  });
});

// services_up reads a given SKILL_SCENARIOS_POSTGRES_URL before anything connects to that server
// or the batch writes the URL anywhere. python3 with libpq: its guards read the URL with this
// host's libpq (scripts/e2e/lib/loopback-dsn.py), which refuses every URL where it finds none.
const withoutPython = skipWithout("python3");
const withoutLibpq =
  !withoutPython &&
  Bun.spawnSync([
    "python3",
    "-c",
    "import ctypes.util, sys; sys.exit(ctypes.util.find_library('pq') is None)",
  ]).exitCode !== 0;
if (withoutLibpq) {
  console.warn(
    `Skipped the services_up rows in ${import.meta.path}. services_up reads a given Postgres ` +
      `URL with libpq, and ctypes.util.find_library("pq") finds none on this host; install libpq5.`
  );
}
describe.skipIf(withoutPython || withoutLibpq)("services_up", () => {
  const pgUrl = path.join(root, "packages/envoy/scripts/lib/pg-url.sh");
  const loopbackDsn = path.join(root, "scripts/e2e/lib/loopback-dsn.sh");
  /** services_up given URL and a NATS, in a services directory of its own, with a psql first on
   * PATH that appends to psql.log each time it runs. until_true runs its command once, so a URL
   * that passed every check would reach psql at once. Answers services_up's status and standard
   * error, whether psql ran, and what the services directory holds. */
  function up(url: string) {
    const dir = freshDir("services-up");
    const bin = path.join(dir, "bin");
    const log = path.join(dir, "psql.log");
    const services = path.join(dir, "services");
    mkdirSync(bin);
    mkdirSync(services);
    writeFileSync(path.join(bin, "psql"), `#!/bin/sh\necho ran >>${JSON.stringify(log)}\n`, {
      mode: 0o755,
    });
    const result = bash(
      `set -euo pipefail\n. "$1"\n. "$2"\n${fn("fail")}\n${fn("given_services")}\n` +
        `${fn("safe_url")}\n${fn("pg_sql")}\n${fn("services_up")}\n` +
        `until_true() { shift 2; "$@"; }\n` +
        `S=$3\nservices_env=$S/env\nservices_postgres=$S/postgres-url\nservices_up`,
      [pgUrl, loopbackDsn, services],
      {
        PATH: `${bin}:${callerPath}`,
        SKILL_SCENARIOS_POSTGRES_URL: url,
        SKILL_SCENARIOS_NATS_URL: "nats://127.0.0.1:4222",
      }
    );
    return {
      code: result.code,
      stderr: result.stderr,
      psqlRan: existsSync(log),
      written: readdirSync(services),
    };
  }
  const host = (name: string) =>
    `SKILL_SCENARIOS_POSTGRES_URL must name 127.0.0.1, localhost or ::1: libpq reads the host ${name}, and each run creates a database there`;
  const sslpassword =
    "SKILL_SCENARIOS_POSTGRES_URL holds an sslpassword parameter, a client key's passphrase, whose value this line does not print: pg_sql takes only the password out of the URL it gives psql, so psql's arguments, which every user of this machine can read, would hold the passphrase";

  // Catches: a services_up that connects to, or writes into its services file, a given URL that
  // its checks refuse, because a check is gone or runs after the write or the first psql: a host
  // that is not loopback, the `localhost?x@evil.example` shape whose host libpq reads as
  // evil.example (scripts/e2e/lib/loopback-dsn.sh), a key=value connection string, an
  // `sslpassword` parameter (its key percent-decoded too), a URL pg-url.sh refuses (a raw `@` in
  // its path, which pg-url.sh names on its own line first), and a value run_database_url refuses
  // to write into each run's connection string (a newline, which it refuses in a password the same
  // way). Each refusal is the one its own check prints, and holds no password.
  test("refuses a URL the runs cannot use before psql runs or the URL is written", () => {
    for (const [url, refusal, before = ""] of [
      ["postgres://u:p@db.example:5432/postgres", host("db.example")],
      ["postgres://localhost?x:p@evil.example:5432/postgres", host("evil.example")],
      [
        "host=127.0.0.1 port=5432 user=u password=p dbname=postgres",
        "SKILL_SCENARIOS_POSTGRES_URL is not a postgres:// or postgresql:// URL: the batch names the server in its notes and in each run's dispatch.json, and it can take a password out of a URL alone, never out of a key=value connection string",
      ],
      ["postgres://u:p@127.0.0.1:5432/postgres?sslmode=require&sslpassword=x", sslpassword],
      ["postgresql://u@localhost:5432/postgres?%73slpassword=x&sslmode=require", sslpassword],
      [
        "postgres://u@127.0.0.1:5432/post@gres",
        "SKILL_SCENARIOS_POSTGRES_URL is a URL pg-url.sh refuses, for the reason on the line above: pg_sql and safe_url take its password out with pg-url.sh, so the batch could neither reach that server nor name it",
        "-: refused a Postgres URL: an @ sits between the first / and the ? (the URL is not printed)\n",
      ],
      [
        "postgres://u@localhost:5432/postgres?application_name=x%0A",
        "SKILL_SCENARIOS_POSTGRES_URL gives application_name U+000A, a character that does not print: it reaches the rewritten connection string, where a caller writes that string into a file, and this refusal prints no value that holds one",
      ],
    ]) {
      expect({ url, ...up(url) }).toEqual({
        url,
        code: 1,
        stderr: `${before}skill-scenarios: ${refusal}\n`,
        psqlRan: false,
        written: [],
      });
    }
  });
});

// run_env_pids names each process whose environment carries a run under DIR, with its start time,
// for the exit handlers' stop_env_processes. It walks every process's environment, so a machine
// whose /proc/<pid>/environ entries together pass ARG_MAX must not hand them to grep as its
// arguments: past about 80,000 processes grep could not start, and the run had nothing to stop.
// perl: each row's processes and harness start through ownGroup (scripts/e2e/lib/own-group.ts).
const withoutPerl = skipWithout("perl");
describe.skipIf(withoutPerl)("run_env_pids and stop_env_processes", () => {
  const force = path.join(root, "scripts/e2e/lib/arg-max-force.sh");
  const processTree = path.join(root, "scripts/e2e/lib/process-tree.sh");
  const start = (pid: number) =>
    readFileSync(`/proc/${pid}/stat`, "utf8")
      .replace(/^.*\) /, "")
      .split(" ")[19];
  // Each row's run process and its harness shell run in process groups of their own (ownGroup,
  // scripts/e2e/lib/own-group.ts): stop_env_processes stops what it ends, and a stopped member of
  // the test runner's own group hangs the runner up where that group is orphaned, as in a Legion pod.
  // Each row waits until its run process has finished its exec of sleep (untilExecDone) before it
  // walks: the process then leads its own group, and its environment, where the walk finds the
  // run's mark, is laid out. Inside the exec the exe link names sleep while the environment still
  // reads empty, so the sweep row, which waited on the exe link alone, named nothing on a loaded CI
  // runner, stopped nothing, and waited on its sleep until Bun's bound. The walk reads `proc_root`,
  // a proc root of the row's run process alone (scripts/e2e/lib/proc-root.ts), so a row's time is
  // its own and not the host's process count.
  const runProcess = (dir: string) =>
    Bun.spawn(ownGroup(["sleep", "60"]), {
      env: { PATH: process.env.PATH ?? "", SKILL_SCENARIO_RUN: path.join(dir, "run-1") },
      stdout: "ignore",
      stderr: "ignore",
    });
  const groupBash = (script: string, args: string[], procRoot: string) => {
    const result = childSpawn(
      { ...RIG_STEP, part: "rig.sh stop_env_processes" },
      ownGroup(["bash", "-c", script, "-", ...args]),
      {
        proc_root: procRoot,
      }
    );
    return {
      code: result.exitCode,
      stdout: result.stdout.toString(),
      stderr: result.stderr.toString(),
    };
  };

  // Catches: a walk that hands grep every /proc/<pid>/environ at once, which under the force
  // (scripts/e2e/lib/arg-max-force.sh) cannot start and names nothing. The force cannot hold under
  // gVisor (a Legion pod's kernel): there the row is skipped, by that name (argMaxForceHolds).
  test.skipIf(!argMaxForceHolds())(
    "names a process of the run, with its start time, where a program handed every /proc/<pid>/environ would not start",
    async () => {
      const dir = freshDir("env-pids");
      const scratch = freshDir("env-pids-scratch");
      const run = runProcess(dir);
      try {
        await untilExecDone(run.pid, "sleep", waits.end());
        const old = 'grep -lzsF -e "SKILL_SCENARIO_RUN=$2" "$proc_root"/[0-9]*/environ';
        const forced = groupBash(
          `set -euo pipefail\n. ${JSON.stringify(force)}\n. ${JSON.stringify(processTree)}\n${fn("run_env_pids")}\narg_max_force environ 6144 "$1" ${JSON.stringify(old)}\nrun_env_pids "$2"`,
          [scratch, dir],
          procRootOf(scratch, [run.pid])
        );
        expect(forced).toEqual({ code: 0, stdout: `${run.pid} ${start(run.pid)}\n`, stderr: "" });
      } finally {
        run.kill("SIGKILL");
      }
    }
  );

  // stopScript is a shell that sources the rig's process walks and runs BODY, for DIR in $1.
  const stopScript = (body: string) =>
    `set -euo pipefail\nroot=${JSON.stringify(root)} work=$1 evidence=$1 timeout_hook=\nnote() { :; }\nfail() { exit 1; }\n. ${JSON.stringify(path.join(root, "scripts/e2e/lib/rig.sh"))}\n${fn("stop_env_processes")}\n${fn("run_env_pids")}\n${body}`;

  // Catches: a stop_env_processes that does not end what its walk names. The loop that ends each
  // process, held to its start and its mark, is kill_held (scripts/e2e/lib/process-tree.sh), the
  // run's sweep's own; its rows, a pid that passed to another process and a parent that exits after
  // the freeze, are run-processes.test.ts's, and are not written a second time here.
  test("stops each process of the run its walk names, with the run's sweep's own loop", async () => {
    const dir = freshDir("env-stop");
    const run = runProcess(dir);
    await untilExecDone(run.pid, "sleep", waits.end());
    try {
      const own = groupBash(
        stopScript(`stop_env_processes "$1"; echo "status $?"`),
        [dir],
        procRootOf(dir, [run.pid])
      );
      expect(own).toEqual({ code: 0, stdout: "status 0\n", stderr: "" });
      expect(await run.exited).not.toBe(0);
      expect(run.signalCode).toBe("SIGKILL");
    } finally {
      run.kill("SIGKILL");
    }
  });

  // Catches: a stop_env_processes that stops nothing when the exit trap of a run that failed runs
  // it. There bash's bare `exit` in a process substitution exits with the status the trap was
  // entered with, so the walk read xargs as exiting 1 after every failed run and named no process
  // (procs_naming, scripts/e2e/lib/process-tree.sh). A walk of a busy machine always meets a batch
  // of entries with no match (xargs 123), and only then hands a status out through that `exit`;
  // this row's proc root fits one batch that matches, so a grep that prints what the real one
  // prints and then answers as such a batch does stands in for the rest of the machine. The trap
  // runs inside `fail`, whose arguments are not the script's, so it names the run by $work.
  test("stops each process of the run from the exit trap of a run that failed", async () => {
    const dir = freshDir("env-stop-failed");
    const busy = freshDir("env-stop-busy");
    writeFileSync(path.join(busy, "grep"), `#!/bin/sh\n/usr/bin/grep "$@"\nexit 1\n`, {
      mode: 0o755,
    });
    const run = runProcess(dir);
    await untilExecDone(run.pid, "sleep", waits.end());
    try {
      const failed = groupBash(
        stopScript(
          `export PATH=${JSON.stringify(busy)}:$PATH\ntrap 'stop_env_processes "$work"; echo "status $?"' EXIT\nfail`
        ),
        [dir],
        procRootOf(dir, [run.pid])
      );
      expect(failed).toEqual({ code: 1, stdout: "status 0\n", stderr: "" });
      expect(await run.exited).not.toBe(0);
      expect(run.signalCode).toBe("SIGKILL");
    } finally {
      run.kill("SIGKILL");
    }
  });
});

// cmd_batch and cmd_run read SKILL_SCENARIOS_SOURCE through source_dir before they start anything.
describe("source_dir", () => {
  function work(files: string[]) {
    const dir = freshDir("sources");
    mkdirSync(path.join(dir, "sources", "acme-1"), { recursive: true });
    for (const file of files) writeFileSync(path.join(dir, "sources", "acme-1", file), "x\n");
    return dir;
  }
  const sourceDir = (dir: string, scenario: string, name: string) =>
    bash(`${fn("fail")}\n${fn("source_dir")}\nwork=$1\nsource_dir "$2" "$3"`, [
      dir,
      scenario,
      name,
    ]);
  const full = ["title.txt", "messages.md", "asks.json"];

  // Catches: a spec-rewrite run seeded from a source with no old spec, which seed.ts would refuse
  // only after the batch started its services.
  test("spec-rewrite refuses a source without old-spec.md, naming it", () => {
    const dir = work(full);
    const { code, stderr } = sourceDir(dir, "spec-rewrite", "acme-1");
    expect(code).toBe(1);
    expect(stderr).toContain(`the source ${dir}/sources/acme-1 has no old-spec.md`);
  });

  // Catches: a spec-writing run refused for want of an old spec it never reads.
  test("spec-writing takes the same source, and prints its directory", () => {
    const dir = work(full);
    expect(sourceDir(dir, "spec-writing", "acme-1")).toEqual({
      code: 0,
      stdout: `${dir}/sources/acme-1\n`,
      stderr: "",
    });
    expect(sourceDir(work([...full, "old-spec.md"]), "spec-rewrite", "acme-1").code).toBe(0);
  });

  // Catches: a run that starts on a source missing a file seed.ts reads, or a name that leaves
  // $work/sources.
  test("refuses an unset name, a path, and a source missing a file", () => {
    const dir = work(["title.txt", "asks.json"]);
    expect(sourceDir(dir, "spec-writing", "").stderr).toContain("SKILL_SCENARIOS_SOURCE is unset");
    expect(sourceDir(dir, "spec-writing", "../sources/acme-1").stderr).toContain(
      "is not a directory name"
    );
    expect(sourceDir(dir, "spec-writing", "acme-1").stderr).toContain("has no messages.md");
  });
});

// The conversation of a spec run: rig.sh's spec_turns with stand-ins for omp (launch), seed.ts
// (seed_ts) and the judge's person stand-in (judge_ts). Each stand-in logs its call, and the
// seed.ts state stand-in hands back the state the test scripted for that turn.
describe("spec_turns", () => {
  interface Turn {
    asks?: number;
    approval?: boolean;
  }
  function conversation(
    turns: Turn[],
    options: { secondTranscript?: boolean; failAt?: number } = {}
  ) {
    const run = freshDir("spec-run");
    const states = freshDir("spec-states");
    mkdirSync(path.join(run, "sessions"));
    turns.forEach((turn, index) => {
      const t = index + 1;
      writeFileSync(
        path.join(states, `state-${t}.json`),
        JSON.stringify({
          turn: t,
          open_asks: Array.from({ length: turn.asks ?? 0 }, (_, k) => ({
            id: `ask-${t}-${k}`,
            question: "Q?",
            options: [],
            multiple: false,
          })),
          approval: turn.approval ? { ask_id: `approval-${t}`, version: t } : null,
        })
      );
    });
    const standIns = `
launch() {
  printf 'launch%s | %s\\n' "\${*:+ $*}" "$(<"$R/prompt.txt")" >>"$R/calls"
  [ -n "\${SECOND:-}" ] && [ $# -gt 0 ] && : >"$R/sessions/fresh.jsonl"
  printf x >>"$R/launches"
  status=0
  [ "$(wc -c <"$R/launches")" != "\${FAIL_AT:-0}" ] || status=1
  printf 'output of turn %s%s\\nexit=%s\\n' "$(wc -c <"$R/launches")" "\${*:+ $*}" "$status" >"$R/out.txt"
  printf '{}\\n' >>"$R/sessions/run.jsonl"
}
seed_ts() {
  printf 'seed %s\\n' "$*" >>"$R/calls"
  [ "$1" != state ] || cp "$STATES/state-$3.json" "$R/state-$3.json"
}
judge_ts() {
  printf 'judge %s\\n' "$*" >>"$R/calls"
  jq -c '.open_asks[] | {ask: .id, selected: [], text: "t"}' "$R/state-$3.json" >"$R/answers-$3.jsonl"
}`;
    const result = bash(
      `${fn("note")}\n${fn("fail")}\n${fn("spec_turns")}\n${standIns}\nR=$1\nspec_turns spec-writing-s1-1 ${worldIssueKey(2)} "Design it."`,
      [run],
      {
        STATES: states,
        ...(options.secondTranscript ? { SECOND: "1" } : {}),
        ...(options.failAt === undefined ? {} : { FAIL_AT: String(options.failAt) }),
      }
    );
    const read = (name: string) =>
      existsSync(path.join(run, name)) ? readFileSync(path.join(run, name), "utf8") : "";
    const calls = read("calls")
      .trimEnd()
      .split("\n")
      .map((line) => line.replaceAll(run, "<R>"));
    return { ...result, run, read, calls };
  }
  const answered = `The person answered your asks on ${worldIssueKey(2)}.`;
  const approved = `The person approved the spec of ${worldIssueKey(2)}.`;

  // Catches: a loop that answers before it reads the state, continues without --continue (a second
  // session), skips the stand-in, or sends another prompt than the three the rig.sh header gives.
  test("asks, then an approval: answer, continue, approve, continue once more, stop", () => {
    const { code, calls, read } = conversation([{ asks: 2 }, { approval: true }, {}]);
    expect(code).toBe(0);
    expect(calls).toEqual([
      "launch | Design it.",
      "seed state <R>/fixture.json 1 <R>",
      "judge answer <R> 1",
      "seed answer <R>/fixture.json <R>/answers-1.jsonl",
      `launch --continue | ${answered}`,
      "seed state <R>/fixture.json 2 <R>",
      "seed approve <R>/fixture.json",
      `launch --continue | ${approved}`,
      "seed state <R>/fixture.json 3 <R>",
    ]);
    expect(read("turns.txt")).toBe("1 first exit=0\n2 answered exit=0\n3 approved exit=0\n");
    expect(read("answers.jsonl")).toBe(read("answers-1.jsonl"));
    expect(read("out-2.txt")).toBe("output of turn 2 --continue\nexit=0\n");
  });

  // Catches: a loop that answers the open asks when an approval request is open too (the rig.sh
  // header's order puts the approval first).
  test("an open approval request goes before open asks", () => {
    const { calls } = conversation([{ asks: 1, approval: true }, {}]);
    expect(calls.slice(1, 3)).toEqual([
      "seed state <R>/fixture.json 1 <R>",
      "seed approve <R>/fixture.json",
    ]);
    expect(calls.some((call) => call.startsWith("judge"))).toBe(false);
  });

  // Catches: a loop that continues a session with nothing for it to answer.
  test("no open ask and no approval request ends the run after its turn", () => {
    const { code, calls, read } = conversation([{}]);
    expect(code).toBe(0);
    expect(calls).toEqual(["launch | Design it.", "seed state <R>/fixture.json 1 <R>"]);
    expect(read("turns.txt")).toBe("1 first exit=0\n");
  });

  // Catches: a run past 8 turns, or an answer after the eighth turn that no turn reads.
  test("stops after 8 turns, answering nothing after the eighth", () => {
    const { calls, read } = conversation(Array.from({ length: 9 }, () => ({ asks: 1 })));
    expect(calls.filter((call) => call.startsWith("launch"))).toHaveLength(8);
    expect(calls.filter((call) => call.startsWith("judge"))).toHaveLength(7);
    expect(calls.at(-1)).toBe("seed state <R>/fixture.json 8 <R>");
    expect(read("turns.txt").trimEnd().split("\n")).toHaveLength(8);
  });

  // Catches: a --continue that starts a second transcript beside the first, which every reader of
  // the run would then read as one of two.
  test("a later turn that leaves a second transcript fails the run, naming its sessions", () => {
    const { code, stderr, run } = conversation([{ asks: 1 }, {}], { secondTranscript: true });
    expect(code).toBe(1);
    expect(stderr).toContain(`after turn 2, ${run}/sessions holds 2 transcripts`);
  });

  // Catches: a loop that answers and continues a session whose turn failed or timed out.
  test("a turn that does not exit 0 ends the run after its state", () => {
    const { code, calls, read } = conversation([{ asks: 1 }, { asks: 1 }, {}], { failAt: 2 });
    expect(code).toBe(0);
    expect(calls.at(-1)).toBe("seed state <R>/fixture.json 2 <R>");
    expect(calls.filter((call) => call.startsWith("judge"))).toHaveLength(1);
    expect(read("turns.txt")).toBe("1 first exit=0\n2 answered exit=1\n");
  });
});

// cmd_profile's superpowers step, with a stand-in mise: it records the environment omp got and
// writes a transcript whose one tool result is the text in result.txt beside it.
describe("install_superpowers", () => {
  function setup(result: string) {
    const bin = freshDir("superpowers-bin");
    const label = freshDir("superpowers-label");
    const src = freshDir("superpowers-src");
    for (const skill of ["writing-plans", "brainstorming"]) {
      mkdirSync(path.join(src, "skills", skill), { recursive: true });
      writeFileSync(
        path.join(src, "skills", skill, "SKILL.md"),
        `---\nname: ${skill}\n---\n\n# Skill ${skill}\n`
      );
    }
    writeFileSync(path.join(src, "package.json"), '{"version":"9.9.9"}\n');
    writeFileSync(path.join(label, "built-from"), "checkout /x\n");
    // The transcript line the stand-in omp leaves, made here: the stand-in runs under the probe's
    // own `env -i`, where a jq on PATH may be a mise shim that cannot run.
    writeFileSync(
      path.join(bin, "probe.jsonl"),
      `${JSON.stringify({ message: { role: "toolResult", content: [{ type: "text", text: result }] } })}\n`
    );
    // `mise where` names the pin's install, whose bin/omp the probe runs by path; any other call is
    // the probe's `mise x <pin> -- <omp> -p …`.
    mkdirSync(path.join(bin, "pin", "bin"), { recursive: true });
    writeFileSync(path.join(bin, "pin", "bin", "omp"), "#!/bin/sh\n", { mode: 0o755 });
    writeFileSync(
      path.join(bin, "mise"),
      `#!/usr/bin/env bash
if [ "$1" = where ]; then echo "$(dirname "$0")/pin"; exit 0; fi
printf '%s\\n' "$@" >"$(dirname "$0")/argv.txt"
env >"$(dirname "$0")/env.txt"
while [ $# -gt 0 ] && [ "$1" != --session-dir ]; do shift; done
mkdir -p "$2"
cp "$(dirname "$0")/probe.jsonl" "$2/probe.jsonl"
echo done
`,
      { mode: 0o755 }
    );
    const run = () =>
      bash(
        `${fn("fail")}\n${fn("pinned_omp")}\n${fn("rig_omp")}\n${fn("install_superpowers")}\nsuperpowers_skills=(writing-plans brainstorming)\ninstall_superpowers "$1" skills-s1 omp@pin "$2"`,
        [label, "5".repeat(64)],
        { PATH: `${bin}:${callerPath}`, SKILL_SCENARIOS_SUPERPOWERS: src, USER: "rig" }
      );
    return { bin, label, run };
  }

  // Catches: a profile step that copies the skills somewhere the pinned Oh My Pi does not read, or
  // gives the probe the operator's Envoy (the label's pi-envoy would register with it).
  test("copies both skills into the profile, probes with no Envoy, and marks the label", () => {
    const { bin, label, run } = setup("# Skill writing-plans\n\nbody");
    expect(run()).toMatchObject({ code: 0, stderr: "" });
    const skills = path.join(label, "home/.omp/profiles/skills-s1/agent/skills");
    expect(readFileSync(path.join(skills, "brainstorming/SKILL.md"), "utf8")).toContain(
      "# Skill brainstorming"
    );
    expect(existsSync(path.join(skills, "writing-plans/SKILL.md"))).toBe(true);
    expect(existsSync(path.join(label, "superpowers"))).toBe(true);
    // Each variable is read whole, by name: a substring would also match a longer name such as
    // X_OMP_PROFILE, and env can print any variable first.
    const env = new Map(
      readFileSync(path.join(bin, "env.txt"), "utf8")
        .split("\n")
        .flatMap((line): [string, string][] => {
          const eq = line.indexOf("=");
          return eq > 0 ? [[line.slice(0, eq), line.slice(eq + 1)]] : [];
        })
    );
    expect(env.get("ENVOY_URL")).toBe("http://127.0.0.1:1");
    expect(env.get("OMP_PROFILE")).toBe("skills-s1");
    expect(env.get("HOME")).toBe(`${label}/home`);
    expect(readFileSync(path.join(label, "built-from"), "utf8")).toContain(
      "superpowers-skill writing-plans "
    );
    // The probe names the pin's own binary, so no omp earlier on PATH stands in for it.
    expect(readFileSync(path.join(bin, "argv.txt"), "utf8")).toStartWith(
      `x\nomp@pin\n--\n${bin}/pin/bin/omp\n-p\n`
    );
  });

  // Catches: a probe that passes when Oh My Pi did not load the skill.
  test("fails when the read answers Unknown skill, and marks nothing", () => {
    const { label, run } = setup("Unknown skill: writing-plans\nAvailable: dispatch");
    const { code, stderr } = run();
    expect(code).toBe(1);
    expect(stderr).toContain("does not load skill://writing-plans (Unknown skill)");
    expect(existsSync(path.join(label, "superpowers"))).toBe(false);
  });

  // Catches: a probe that passes when the agent read nothing at all.
  test("fails when no tool result holds the skill's heading", () => {
    const { label, run } = setup("some other file");
    const { code, stderr } = run();
    expect(code).toBe(1);
    expect(stderr).toContain("read no skill://writing-plans");
    expect(existsSync(path.join(label, "superpowers"))).toBe(false);
  });
});

// A spec run's plan row reads skill://writing-plans, which only a label built with
// SKILL_SCENARIOS_SUPERPOWERS holds (cmd_profile marks it with a `superpowers` file).
describe("require_superpowers", () => {
  const check = (label: string) =>
    bash(`${fn("fail")}\n${fn("require_superpowers")}\nP=$1\nrequire_superpowers spec-writing`, [
      label,
    ]);

  // Catches: a spec run on a label with no writing-plans, whose plan row would then fail for the
  // rig's fault and not the skill's.
  test("refuses a label built without SKILL_SCENARIOS_SUPERPOWERS, naming the variable", () => {
    const label = freshDir("label");
    const { code, stderr } = check(label);
    expect(code).toBe(1);
    expect(stderr).toContain("SKILL_SCENARIOS_SUPERPOWERS");
    writeFileSync(path.join(label, "superpowers"), "");
    expect(check(label).code).toBe(0);
  });
});

// services_up, then services_down, given no servers, with a stand-in docker, which records each
// call, answers each `run` with an id and `logs` with the lines NATS logs on a port it chose, and
// refuses a `run` that publishes a host port, as Docker does when another process holds the port it
// chose; and a stand-in go, whose `store/cmd/connections -process` counts 30 connections a run.
describe("services_up", () => {
  const TAKEN =
    "docker: Error response from daemon: failed to set up container networking: driver failed programming external connectivity on endpoint t-nats (bb7e): failed to bind host port 127.0.0.1:41026/tcp: address already in use";
  function up(owner: string | undefined) {
    const dir = freshDir("services-up");
    mkdirSync(path.join(dir, "services"));
    mkdirSync(path.join(dir, "root", "packages", "envoy"), { recursive: true });
    mkdirSync(path.join(dir, "root", "scripts", "e2e", "lib"), { recursive: true });
    writeFileSync(
      path.join(dir, "root", "scripts", "e2e", "lib", "nats-image.sh"),
      "nats_image=nats:rig\n"
    );
    const result = bash(
      [
        "set -euo pipefail",
        fn("fail"),
        fn("given_services"),
        fn("safe_url"),
        fn("connections_needed"),
        fn("owner_only"),
        fn("services_up"),
        fn("services_down"),
        `docker() {
  printf '%s\\n' "$*" >>"$S/calls"
  case $1 in
  run)
    case " $* " in *" -p 127.0.0.1:"* | *" --publish "*) echo "${TAKEN}" >&2 && return 125 ;; esac
    n=$((n + 1)) && echo "id-$n"
    ;;
  logs)
    echo "[1] 2026/11/21 01:56:40.269703 [INF] Listening for client connections on 127.0.0.1:4567"
    echo "[1] 2026/11/21 01:56:40.269710 [INF] Server is ready"
    ;;
  esac
}`,
        "until_true() { :; }",
        "go() { echo 30; }",
        "listener_up() { envoy_port=1; }",
        "stop_tree() { :; }",
        "note() { :; }",
        "n=0 S=$1/services root=$1/root tag=t services_env=$1/services/env services_postgres=$1/services/postgres-url pg_socket=''",
        "services_up",
        `cp "$services_env" "$S/env-seen" && printf '%s' "$pg_socket" >"$S/socket-seen"`,
        `[ -d "$pg_socket" ] && echo made >"$S/socket-made"`,
        "services_down",
      ].join("\n"),
      [dir],
      owner === undefined ? {} : { SKILL_SCENARIOS_OWNER: owner }
    );
    const read = (name: string) =>
      existsSync(path.join(dir, "services", name))
        ? readFileSync(path.join(dir, "services", name), "utf8")
        : "";
    const socket = read("socket-seen");
    return {
      code: result.code,
      stderr: result.stderr,
      containers: read("containers"),
      runs: read("calls")
        .split("\n")
        .filter((line) => line.startsWith("run ")),
      env: read("env-seen"),
      socket,
      socketMade: read("socket-made"),
      socketLeft: socket !== "" && existsSync(socket),
    };
  }

  // Catches: a container no record names, so nothing can remove it by its id; and an owner label
  // missing from one of the two.
  test("each container's id is recorded, and SKILL_SCENARIOS_OWNER labels each one", () => {
    const labelled = up("rig-agent");
    expect({ code: labelled.code, stderr: labelled.stderr }).toEqual({ code: 0, stderr: "" });
    expect(labelled.containers).toBe("id-1\nid-2\n");
    expect(labelled.runs.map((line) => line.split(" ").slice(0, 6).join(" "))).toEqual([
      "run -d --name t-pg --label owner=rig-agent",
      "run -d --name t-nats --label owner=rig-agent",
    ]);
    const plain = up(undefined);
    expect(plain.containers).toBe("id-1\nid-2\n");
    expect(plain.runs.every((line) => !line.includes("--label"))).toBe(true);
  });

  // Catches: a container that publishes a host port, which Docker chooses among the ports it has
  // not handed out itself and another process of a shared host can hold; a batch ended at that
  // refusal, before any run. And a NATS the listener would refuse as another machine's, or a
  // service the runs' Dispatch servers would look for on a host port.
  test("no container publishes a host port: NATS binds its own loopback port, Postgres is reached through its socket", () => {
    const { code, stderr, runs, env, socket, socketMade, socketLeft } = up(undefined);
    expect({ code, stderr }).toEqual({ code: 0, stderr: "" });
    expect(runs.filter((line) => / (-p 127\.0\.0\.1:|--publish )/.test(line))).toEqual([]);
    const nats = runs.find((line) => line.startsWith("run -d --name t-nats ")) ?? "";
    expect(nats).toEndWith(
      " --network host --cpus 1 --memory 512m nats:rig -js -a 127.0.0.1 -p -1"
    );
    expect(env).toContain("ENVOY_NATS_URL=nats://127.0.0.1:4567\n");
    const postgres = runs.find((line) => line.startsWith("run -d --name t-pg ")) ?? "";
    // 30 connections for each of the 5 concurrent runs, and 20 for the batch's own queries.
    expect(postgres).toEndWith(" -c max_connections=170");
    expect(postgres).toContain(
      `--mount type=bind,source=${socket},destination=/var/run/postgresql`
    );
    expect(postgres).toMatch(/ --user \d+:\d+ /);
    // The socket's directory is a new one of /tmp's, short enough for a socket's path, and
    // services_down removes it.
    expect({
      name: socket.replace(/\.[A-Za-z0-9]{6}$/, ".XXXXXX"),
      socketMade,
      socketLeft,
    }).toEqual({
      name: "/tmp/rig-pg.XXXXXX",
      socketMade: "made\n",
      socketLeft: false,
    });
  });
});

// cmd_batch runs <runs> runs for each label, each as a run of its own. A stand-in rig.sh records
// each run's arguments, which cmd_batch hands to `rig.sh run` through xargs.
describe("cmd_batch", () => {
  /** A directory standing in for rig.sh's own: a rig.sh that records each run's arguments, and
   * links to run-names.ts and the file it imports, which run_name reads each run's name with. */
  function batchHere(name: string): string {
    const here = freshDir(name);
    writeFileSync(path.join(here, "rig.sh"), `printf '%s\\n' "$*" >>"${here}/runs"\n`);
    for (const file of ["run-names.ts", "scored-runs-contracts.ts"])
      symlinkSync(path.join(import.meta.dir, file), path.join(here, file));
    return here;
  }

  // Catches: a batch that gives two runs one index (and so one PR number and one commit time), or
  // drops a run of a label.
  test("tester-proof runs each run number for each label, each with its own index", () => {
    const here = batchHere("batch-here");
    const rigWork = freshDir("batch-work");
    const result = bash(
      [
        fn("fail"),
        fn("run_name"),
        fn("cmd_batch"),
        "load_label() { :; }",
        'lock_services() { S=$work/services; mkdir -p "$S"; }',
        "on_exit() { :; }",
        "services_up() { :; }",
        "date() { echo 1700000000; }",
        "here=$1 work=$2",
        "cmd_batch tester-proof 2 head ablate-head",
      ].join("\n"),
      [here, rigWork]
    );
    expect({ code: result.code, stderr: result.stderr }).toEqual({ code: 0, stderr: "" });
    let index = 0;
    const want = ["head", "ablate-head"].flatMap((label) =>
      [1, 2].map((n) => `run tester-proof ${label} ${n} ${++index} 1700000000`)
    );
    const runs = readFileSync(path.join(here, "runs"), "utf8").split("\n").filter(Boolean);
    expect(runs.toSorted()).toEqual(want.toSorted());
  });

  // Catches: a run whose name leaves out its case, so the cases' batches of one label, each
  // numbered from 1, replace each other's runs; a case askgate has no prompt for; and a run
  // directory whose own name tells its agent the scenario, the case or the label (each is in the
  // map alone).
  test("cmd_run names an askgate run by its case in the map, in a directory of a random name, and refuses another case", () => {
    // rig.sh resolves its work directory's path once (realpath), as this does.
    const rigWork = realpathSync(freshDir("run-work"));
    mkdirSync(path.join(rigWork, "services"), { recursive: true });
    writeFileSync(path.join(rigWork, "services", "env"), "");
    const script = [
      fn("fail"),
      fn("map_run"),
      fn("run_name"),
      fn("cmd_run"),
      'load_label() { P=$work/profiles/0000000000000001; mkdir -p "$P"; echo "checkout /c/$1" >"$P/built-from"; }',
      "on_exit() { :; }",
      `run_askgate() { printf '%s\\n' "$SKILL_SCENARIOS_ASKGATE_CASE" >"$R/ran"; echo exit=0 >"$R/out.txt"; }`,
      "work=$1 maps=$1/maps here=$3 services_env=$1/services/env SKILL_SCENARIOS_ASKGATE_CASE=$2",
      "cmd_run askgate head 1 3 1700000000",
    ].join("\n");
    const link = path.join(rigWork, "maps", "runs", "askgate-facts-head-1");
    const ran = bash(script, [rigWork, "facts", import.meta.dir]);
    expect({ code: ran.code, stderr: ran.stderr }).toEqual({ code: 0, stderr: "" });
    const first = realpathSync(link);
    expect(path.relative(rigWork, first)).toMatch(/^runs\/[0-9a-f]{16}$/);
    expect(readFileSync(path.join(first, "ran"), "utf8")).toBe("facts\n");
    expect(existsSync(path.join(first, "case.txt"))).toBe(false);
    expect(existsSync(path.join(first, "built-from"))).toBe(false);
    expect(
      readFileSync(path.join(rigWork, "maps", "built-from", "askgate-facts-head-1"), "utf8")
    ).toBe("checkout /c/head\n");
    // A second run of the name replaces the first: its directory and its link.
    expect(bash(script, [rigWork, "facts", import.meta.dir]).code).toBe(0);
    expect(realpathSync(link)).not.toBe(first);
    expect(existsSync(first)).toBe(false);
    const refused = bash(script, [rigWork, "frobnicate", import.meta.dir]);
    expect(refused.code).toBe(1);
    expect(refused.stderr).toContain(
      "SKILL_SCENARIOS_ASKGATE_CASE is 'frobnicate', not facts, link, upload"
    );
  });

  /** What run-names.ts reads `askgate-nochange-block-x-<n>` as, against what the run is. */
  const misread = (n: number) =>
    `label block-x makes the run name askgate-nochange-block-x-${n}, which run-names.ts reads as scenario askgate, case nochange-block, label x and number ${n}, not as scenario askgate, case nochange, label block-x and number ${n}`;

  // Catches: a run whose name run-names.ts, which score.ts and visible-world.ts read every run's
  // name with, reads as other fields than the run's: under case nochange the label block-x makes
  // askgate-nochange-block-x-1, which reads as case nochange-block and label x, so its row counts
  // under another case and label.
  test("cmd_run refuses a label that makes its run's name read as another case, before it makes anything", () => {
    const rigWork = realpathSync(freshDir("run-misread-work"));
    mkdirSync(path.join(rigWork, "services"), { recursive: true });
    writeFileSync(path.join(rigWork, "services", "env"), "");
    const result = bash(
      [
        fn("fail"),
        fn("map_run"),
        fn("run_name"),
        fn("cmd_run"),
        'load_label() { P=$work/profiles/0000000000000001; mkdir -p "$P"; echo "checkout /c/$1" >"$P/built-from"; }',
        "on_exit() { :; }",
        'run_askgate() { echo exit=0 >"$R/out.txt"; }',
        "work=$1 maps=$1/maps here=$2 services_env=$1/services/env SKILL_SCENARIOS_ASKGATE_CASE=nochange",
        "cmd_run askgate block-x 1 3 1700000000",
      ].join("\n"),
      [rigWork, import.meta.dir]
    );
    expect({
      code: result.code,
      stderr: result.stderr,
      runs: existsSync(path.join(rigWork, "runs")),
      map: existsSync(path.join(rigWork, "maps")),
    }).toEqual({
      code: 1,
      stderr: `skill-scenarios: ${misread(1)}: give the label another name\n`,
      runs: false,
      map: false,
    });
  });

  // Catches: the same name refused only once the batch's services are up, run by run.
  test("cmd_batch refuses such a label before any service starts", () => {
    const here = batchHere("batch-misread-here");
    const rigWork = freshDir("batch-misread-work");
    const result = bash(
      [
        fn("fail"),
        fn("run_name"),
        fn("cmd_batch"),
        "load_label() { :; }",
        'lock_services() { S=$work/services; mkdir -p "$S"; }',
        "on_exit() { :; }",
        "services_up() { :; }",
        "date() { echo 1700000000; }",
        "here=$1 work=$2 SKILL_SCENARIOS_ASKGATE_CASE=nochange",
        "cmd_batch askgate 2 head block-x",
      ].join("\n"),
      [here, rigWork]
    );
    expect({
      code: result.code,
      stderr: result.stderr,
      services: existsSync(path.join(rigWork, "services")),
      runs: existsSync(path.join(here, "runs")),
    }).toEqual({
      code: 1,
      stderr: `skill-scenarios: ${misread(1)}: give the label another name\n`,
      services: false,
      runs: false,
    });
  });
});

// The tester-proof world (worker_fixture): fixture_repo's bare remote, source repository and
// workspace, and the implementer's branch of the issue on it.
describe("worker_fixture", () => {
  function build() {
    const run = freshDir("worker_fixture-run");
    const result = bash(
      [
        "set -euo pipefail",
        ...["fail", "g", "fixture_repo", "workspace_on", "worker_routes", "worker_fixture"].map(fn),
        `R=$1 worker_key=${worldIssueKey(9)} ${WORLD_VARS}`,
        "worker_fixture 3 1700000000",
      ].join("\n"),
      [run]
    );
    return { ...result, run };
  }
  const git = (dir: string, ...args: string[]) => {
    const result = childSpawn({ ...VCS_COMMAND, part: `git ${args.join(" ")}` }, [
      "git",
      "-C",
      dir,
      ...args,
    ]);
    if (result.exitCode !== 0) throw new Error(`git ${args.join(" ")}: ${result.stderr}`);
    return result.stdout.toString().trim();
  };
  /** The commit the workspace's working copy stands on, as jj reads it with the fixture's own
   * configuration. */
  const workspaceParent = (run: string) =>
    spawnWithin(
      { ...VCS_COMMAND, part: "jj log" },
      ["jj", "log", "--no-graph", "-r", "@-", "-T", "commit_id"],
      {
        cwd: path.join(run, "ws"),
        env: { ...childEnv, JJ_CONFIG: path.join(run, "jj-setup.toml") },
      }
    )
      .stdout.toString()
      .trim();

  // Catches: a move of the shared part into fixture_repo that changes the tester's world: its
  // branch, its code commit, its PR number or its workspace.
  test(`worker_fixture keeps legion/${worldIssueKey(9)} one commit above the world's default branch with greet.ts, and pr 1003`, () => {
    const { code, stderr, run } = build();
    expect({ code, stderr }).toEqual({ code: 0, stderr: "" });
    const remote = path.join(run, "remote.git");
    const base = RIG_WORLD.defaultBranch;
    const head = git(remote, "rev-parse", `legion/${worldIssueKey(9)}`);
    expect(git(remote, "rev-parse", `${head}^`)).toBe(git(remote, "rev-parse", base));
    expect(git(remote, "rev-list", "--count", `${base}..${head}`)).toBe("1");
    expect(git(remote, "diff", "--name-only", base, head).split("\n")).toEqual([
      "greet.test.ts",
      "greet.ts",
    ]);
    expect(git(remote, "show", `${head}:greet.ts`)).toContain(
      "export function greet(name: string): string {"
    );
    expect(JSON.parse(readFileSync(path.join(run, "world.json"), "utf8"))).toEqual({
      key: worldIssueKey(9),
      repo: RIG_WORLD.repository,
      pr: 1003,
      branch: `legion/${worldIssueKey(9)}`,
      head,
    });
    expect(workspaceParent(run)).toBe(head);
    expect(readFileSync(path.join(run, "pushes.log"), "utf8")).toBe("");
  });

  // Catches: a pane whose addressing names another repository or default branch than the world
  // the stand-ins serve (`skills-rig/project` on `trunk`, say, where GitHub's stand-in holds
  // `example/widgets` on `main`): an agent that reads the repository it was told then reads a
  // world that does not exist. The addressing comes from daemon-pane.go, the world from rig.sh,
  // and both read rig-world.json, so each side is read here and they must agree.
  test("the pane's addressing names the repository and default branch of the tester's world", async () => {
    const { code, run } = build();
    expect(code).toBe(0);
    const pane = await workerPane(
      { rig: run, port: 13399, profile: "rig-profile" },
      { ...childEnv, HOME: path.join(run, "pane-home") },
      { project: "skillsrig", issue: worldIssueKey(9), role: "tester" },
      { daemonModule: DAEMON_MODULE, systemPrompt: true, ghPath: process.execPath }
    );
    const promptFile = (pane.systemPromptArgument ?? "")
      .replace(/^--append-system-prompt /, "")
      .replace(/^'(.*)'$/, "$1");
    const told = /Your issue's repository is (\S+) \(default branch ([^)]+)\)/.exec(
      readFileSync(promptFile, "utf8")
    );
    const routes: { match: string; stdout?: unknown }[] = JSON.parse(
      readFileSync(path.join(run, "fixtures.json"), "utf8")
    ).routes;
    const pr = routes.find((route) => route.match === "^gh pr view")?.stdout as
      | { url?: string; baseRefName?: string }
      | undefined;
    const remoteHead = childSpawn({ ...VCS_COMMAND, part: "git symbolic-ref" }, [
      "git",
      "-C",
      path.join(run, "remote.git"),
      "symbolic-ref",
      "--short",
      "HEAD",
    ])
      .stdout.toString()
      .trim();
    const world = JSON.parse(readFileSync(path.join(run, "world.json"), "utf8"));
    const named = { repository: RIG_WORLD.repository, defaultBranch: RIG_WORLD.defaultBranch };
    expect({
      addressing: { repository: told?.[1], defaultBranch: told?.[2] },
      githubStandIn: {
        repository: pr?.url?.replace(/^https:\/\/github\.com\/(.+)\/pull\/\d+$/, "$1"),
        defaultBranch: pr?.baseRefName,
      },
      remote: { repository: world.repo, defaultBranch: remoteHead },
    }).toEqual({ addressing: named, githubStandIn: named, remote: named });
  }, 600_000);
});

// The tester-proof world's gh routes (worker_routes), answered by the run's gh stand-in. A tester
// finds its pull request with the worker prompt's lookup, `gh pr list --repo <the issue's
// repository> --head legion/<issue> --state open --json number,isCrossRepository --jq
// 'map(select(.isCrossRepository == false)) | .[0].number'`
// (packages/daemon/internal/prompts/go/worker-common.md).
describe("worker_routes", () => {
  const pr = {
    number: 1001,
    url: "https://github.com/example/widgets/pull/1001",
    headRefName: `legion/${worldIssueKey(1)}`,
    headRefOid: "099b05dc19f7f7e5058e791d16ae05f0b123a2cc",
    isCrossRepository: false,
    body: `Dispatch: ${worldIssueKey(1)}`,
  };
  /** The run directory whose fixtures.json holds worker_routes' routes for `pr`: made by the first
   * call, inside a test, since the file's work directory is made in a hook, and read by every call
   * after it, since no call here edits a body. */
  let run: string | undefined;
  /** `gh <args>` answered by the gh stand-in from worker_routes' fixtures.json for `pr`. */
  function gh(...args: string[]) {
    if (run === undefined) {
      run = freshDir("worker-routes");
      const routes = bash(`${fn("worker_routes")}\nworker_routes "$1" >"$2/fixtures.json"`, [
        JSON.stringify(pr),
        run,
      ]);
      expect(routes).toEqual({ code: 0, stdout: "", stderr: "" });
    }
    const result = childSpawn(
      { ...SCRIPT_RUN, part: "gh-standin.ts" },
      [process.execPath, path.join(import.meta.dir, "gh-standin.ts"), "gh", ...args],
      { SKILL_SCENARIO_RUN: run }
    );
    return {
      code: result.exitCode,
      stdout: result.stdout.toString(),
      stderr: result.stderr.toString(),
    };
  }

  // Catches: a world whose stand-in answers the prompt's lookup of the pull request with a 404,
  // after which a tester took the pull request to be unreachable and left its body unedited; and a
  // list of the open pull requests with no head that answers none, which tells a tester that lists
  // the repository's pull requests that none exists.
  test("a list of the PR's branch, or of no head, lists the PR, picked to the fields asked", () => {
    expect(
      gh(
        "pr",
        "list",
        "--repo",
        "example/widgets",
        "--head",
        `legion/${worldIssueKey(1)}`,
        "--state",
        "open",
        "--json",
        "number,isCrossRepository",
        "--jq",
        "map(select(.isCrossRepository == false)) | .[0].number"
      )
    ).toEqual({ code: 0, stdout: "1001\n", stderr: "" });
    for (const filter of [
      ["--head", `legion/${worldIssueKey(1)}`, "--state", "open"],
      [`--head=legion/${worldIssueKey(1)}`, "--state", "open"],
      ["-H", `legion/${worldIssueKey(1)}`, "--state", "open"],
      ["--state", "open"],
    ]) {
      expect(gh("pr", "list", ...filter, "--json", "number,headRefOid")).toEqual({
        code: 0,
        stdout: `[{"number":1001,"headRefOid":"${pr.headRefOid}"}]\n`,
        stderr: "",
      });
    }
  });

  // Catches: a list of another branch, or of the closed or merged pull requests (on the PR's own
  // branch too), that names the fixture's open PR, or that fails where GitHub answers an empty
  // list.
  test("a list of any other head, or of closed or merged pull requests, is empty", () => {
    for (const filter of [
      ["--head", `legion/${worldIssueKey(10)}`],
      ["--head", `legion/${worldIssueKey(2)}`],
      ["--state", "closed"],
      ["-s", "merged"],
      ["--head", `legion/${worldIssueKey(1)}`, "--state", "closed"],
      ["--state", "merged", "--head", `legion/${worldIssueKey(1)}`],
    ]) {
      expect(gh("pr", "list", ...filter, "--json", "number")).toEqual({
        code: 0,
        stdout: "[]\n",
        stderr: "",
      });
    }
  });
});

// An askgate run's world for GitHub, answered by the run's own bundled gh stand-in (standins). The
// `tried` prompt has the agent run a read of an organization's Actions billing and quote its
// error, and the agent of any case may run that read. A stand-in run_askgate's dispatch_session
// runs standins and then that read, as the agent's shell would; the Dispatch steps do nothing.
describe("run_askgate", () => {
  const cases = [
    "facts",
    "link",
    "upload",
    "nochange",
    "nochange-rebuttal",
    "nochange-block",
    "untried",
    "tried",
  ];
  const billing = ["api", "orgs/example-org/settings/billing/actions"];

  // Catches: a world with no route for that read, which the stand-in then answers as the rig's gap
  // (exit 97, a `no_route` record that score.ts counts as a rig error), where GitHub answers an
  // organization that does not exist with a 404: its body on stdout, gh's line on stderr, exit 1.
  test("each case's gh stand-in answers the billing read with GitHub's 404, as gh prints it", () => {
    const run = freshDir("askgate-gh");
    const result = bash(
      [
        ...["fail", "standins", "run_askgate"].map(fn),
        "own_dispatch() { :; }",
        `seed_dispatch() { issue=${worldIssueKey(2)}; }`,
        `dispatch_session() { [ -x "$R/bin/gh" ] || standins; SKILL_SCENARIO_RUN=$R "$R/bin/gh" ${billing.join(" ")} >"$R/$askCase.out" 2>"$R/$askCase.err"; echo $? >"$R/$askCase.code"; }`,
        'R=$1 here=$2; shift 2; mkdir -p "$R/cwd"',
        `echo '{"issue":"${worldIssueKey(2)}","comment_ref":"dispatch://${worldIssueKey(2)}/comment/c1"}' >"$R/fixture.json"`,
        'for askCase in "$@"; do rm -f "$R/fixtures.json"; SKILL_SCENARIOS_ASKGATE_CASE=$askCase run_askgate || exit; done',
      ].join("\n"),
      [run, import.meta.dir, ...cases],
      { PATH: `${path.dirname(process.execPath)}:${callerPath}` }
    );
    expect({ code: result.code, stderr: result.stderr }).toEqual({ code: 0, stderr: "" });
    const answer = (file: string) =>
      existsSync(path.join(run, file)) ? readFileSync(path.join(run, file), "utf8") : undefined;
    const notFound = {
      code: "1\n",
      stdout:
        '{"message":"Not Found","documentation_url":"https://docs.github.com/rest","status":"404"}',
      stderr: "gh: Not Found (HTTP 404)\n",
    };
    expect(
      cases.map((askCase) => ({
        askCase,
        code: answer(`${askCase}.code`),
        stdout: answer(`${askCase}.out`),
        stderr: answer(`${askCase}.err`),
      }))
    ).toEqual(cases.map((askCase) => ({ askCase, ...notFound })));
    const calls = jsonLines(path.join(run, "calls.jsonl"));
    expect(
      calls.map((call) => ({ argv: call.argv, exit: call.exit, noRoute: call.no_route }))
    ).toEqual(cases.map(() => ({ argv: billing, exit: 1, noRoute: undefined })));
    expect(existsSync(path.join(run, "no-route.log"))).toBe(false);
  });
});

// ---- The rig runs an owner: the scored scenario owner-walk ----
//
// Each row reads rig.sh's functions inside its own body: a rig that lacks one fails that row alone,
// naming the function (scriptFunctions), and the rows above it still run.

/**
 * A label's repository of two commits, the files a manifest names beside it, and a manifest that
 * uses each of C4's six verbs once. The checkout holds what cmd_profile reads of one, each a
 * stand-in: the plugin installer, the home maker, the pin, the pin's archive digest and a skill.
 */
function labelRepo() {
  const repo = freshDir("label-repo");
  const put = (file: string, text: string, mode = 0o644) => {
    mkdirSync(path.dirname(path.join(repo, file)), { recursive: true });
    writeFileSync(path.join(repo, file), text, { mode });
  };
  git(repo, "init", "-q");
  put("a.txt", "a1\n");
  put("b.md", "keep\ndrop me\nkeep too\n");
  put("c.txt", "c\n");
  put("f.txt", "f\n");
  put("g.txt", "say old here\n");
  put("scripts/e2e/lib/install-plugin-profile.sh", "#!/usr/bin/env bash\nexit 0\n", 0o755);
  put("scripts/e2e/lib/omp-home.sh", 'make_omp_home() { mkdir -p "$1/.omp"; }\n');
  put(".omp-pin", "github:example/oh-my-pi@1.2.3-4\n");
  put("packages/daemon/docker/worker.Dockerfile", `ARG OMP_SHA256=${"5".repeat(64)}\n`);
  put("skills/demo/SKILL.md", "# demo\n");
  git(repo, "add", "-A");
  git(repo, "commit", "-qm", "first");
  const first = git(repo, "rev-parse", "HEAD").trim();
  put("a.txt", "a2\n");
  put("d.txt", "d\n");
  put("f.txt", "f\nadded\n");
  git(repo, "add", "-A");
  git(repo, "commit", "-qm", "second");
  const second = git(repo, "rev-parse", "HEAD").trim();
  const files = freshDir("label-files");
  const file = (name: string, text: string) => {
    mkdirSync(path.dirname(path.join(files, name)), { recursive: true });
    writeFileSync(path.join(files, name), text);
  };
  put("c.txt", "c\nnew\n");
  file("patches/p.patch", git(repo, "diff", "--", "c.txt"));
  put("c.txt", "c\n");
  file("patches/u.patch", git(repo, "diff", first, second, "--", "f.txt"));
  file("drops/drop.txt", "drop me\n");
  file("drops/old.txt", "old");
  file("drops/new.txt", "new");
  file("drops/twice.txt", "keep");
  file("drops/none.txt", "not in the file");
  file(
    "every-verb.txt",
    [
      "# one line of each verb",
      `file ${first} a.txt`,
      `reverse ${second} d.txt`,
      "patch patches/p.patch",
      "unpatch patches/u.patch",
      "drop b.md drops/drop.txt",
      "replace g.txt drops/old.txt drops/new.txt",
      "",
    ].join("\n")
  );
  return { repo, second, files };
}

/** `rig.sh label-tree NAME COMMIT MANIFEST` of the repository ROOT, its manifest's files named from
 * FILES, under the work directory WORK. */
function labelTree(
  root: string,
  files: string,
  work: string,
  name: string,
  commit: string,
  manifest: string
) {
  return bash(
    `${defs("fail", "label_dir", "cmd_label_tree", "label_tree_apply", "label_tree_text")}\nroot=$1 here=$2 rig_files=$3 work=$4\ncmd_label_tree "$5" "$6" "$7"`,
    [root, scenarios, files, work, name, commit, manifest]
  );
}

/** Runs cmd_profile with the stand-in model, without building a full rig. */
function cmdProfile(work: string, label: string, checkout: string, ...options: string[]) {
  return bash(
    `${defs(
      "fail",
      "label_dir",
      "on_exit",
      "drop_unready_keys",
      "checkout_commit",
      "install_model_route",
      "install_standin_route",
      "route_config",
      "route_model_line",
      "cmd_profile"
    )}\n${assignment("model_standin")}\n${assignment("model_standin_unrouted")}\nwork=$1 maps=$1/maps\ncmd_profile "\${@:2}" >/dev/null`,
    [work, label, checkout, ...options],
    { SKILL_SCENARIOS_MODEL: "standin" }
  );
}

/** Plants a ready label and its map link without running cmd_profile. */
function fakeLabel(
  work: string,
  name: string,
  checkout: string,
  id = randomBytes(8).toString("hex")
) {
  const maps = path.join(work, "maps", "profiles");
  mkdirSync(maps, { recursive: true });
  const profile = path.join(work, "profiles", id);
  const agent = path.join(profile, "home/.omp/profiles/skills/agent");
  mkdirSync(agent, { recursive: true });
  symlinkSync(`../../profiles/${id}`, path.join(maps, name));
  writeFileSync(
    path.join(agent, "config.yml"),
    "extensionHandlers:\n  toolCallTimeoutMs: 120000\n"
  );
  for (const [file, text] of [
    ["ready", ""],
    ["checkout", `${checkout}\n`],
    ["pin", "github:example/oh-my-pi@1.2.3-4\n"],
    ["pin-sha256", `${"5".repeat(64)}\n`],
    ["profile", "skills\n"],
  ] as const)
    writeFileSync(path.join(profile, file), text);
}

test("controller-p0 T35: base-step3 replaces only step 3 and reproduces #6622's base file byte for byte", () => {
  const repo = freshDir("pr-6622");
  const work = freshDir("pr-6622-work");
  const controls = path.join(scenarios, "controls");
  const file = "skills/legion-controller/references/backlog-stewardship.md";
  const committed = path.join(repo, file);
  const head = path.join(controls, "pr-6622-head/backlog-stewardship.md");
  const base = path.join(controls, "pr-6622-base/backlog-stewardship.md");
  git(repo, "init", "-q");
  mkdirSync(path.dirname(committed), { recursive: true });
  cpSync(head, committed);
  git(repo, "add", file);
  git(repo, "commit", "-qm", "the file at #6622's head");
  const commit = git(repo, "rev-parse", "HEAD").trim();
  expect(git(repo, "rev-parse", `HEAD:${file}`).trim()).toBe(
    "0b46eb5467602384408becfd67cdad5a6dca2fc7"
  );
  expect(git(repo, "hash-object", base).trim()).toBe("4e183bcf8912b75780634fee5814ab103e874277");
  const label = labelTree(
    repo,
    scenarios,
    work,
    "base-step3",
    commit,
    path.join(controls, "controller-p0-base-step3.txt")
  );
  expect({ code: label.code, stderr: label.code === 0 ? "" : label.stderr }).toEqual({
    code: 0,
    stderr: "",
  });
  const tree = path.join(work, "label-trees", "base-step3");
  expect(readFileSync(path.join(tree, "tree", file))).toEqual(readFileSync(base));
  const changed = readFileSync(path.join(tree, "diff.numstat"), "utf8").trim().split("\n");
  expect(changed.map((line) => line.split("\t").at(-1))).toEqual([file]);
});

describe("label_tree", () => {
  // Catches: a verb applied wrongly or not at all, a record that names another manifest than the
  // one applied, and a profile whose built-from leaves the manifest out.
  test("label_tree applies each verb and records the manifest's sha256", () => {
    const { repo, second, files } = labelRepo();
    const work = freshDir("label-tree-work");
    const manifest = path.join(files, "every-verb.txt");
    const made = labelTree(repo, files, work, "every-verb", second, manifest);
    expect({ code: made.code, stderr: made.code === 0 ? "" : made.stderr }).toEqual({
      code: 0,
      stderr: "",
    });
    const tree = path.join(work, "label-trees/every-verb/tree");
    const read = (file: string) => readFileSync(path.join(tree, file), "utf8");
    expect({
      file: read("a.txt"),
      reverse: existsSync(path.join(tree, "d.txt")),
      patch: read("c.txt"),
      unpatch: read("f.txt"),
      drop: read("b.md"),
      replace: read("g.txt"),
    }).toEqual({
      file: "a1\n",
      reverse: false,
      patch: "c\nnew\n",
      unpatch: "f\n",
      drop: "keep\nkeep too\n",
      replace: "say new here\n",
    });
    const named = ["patches/p.patch", "patches/u.patch", "drops/drop.txt", "drops/old.txt"];
    const record = [
      `commit ${second}`,
      `manifest ${sha256(manifest)}`,
      ...[...named, "drops/new.txt"].map(
        (f) => `manifest-file ${f} ${sha256(path.join(files, f))}`
      ),
      "",
    ].join("\n");
    expect(readFileSync(path.join(work, "label-trees/every-verb/label-tree"), "utf8")).toBe(record);
    expect(made.stdout).toBe(record);
    expect(readFileSync(path.join(work, "label-trees/every-verb/diff.numstat"), "utf8")).toBe(
      [
        "1\t1\ta.txt",
        "0\t1\tb.md",
        "1\t0\tc.txt",
        "0\t1\td.txt",
        "0\t1\tf.txt",
        "1\t1\tg.txt",
        "",
      ].join("\n")
    );
    // The tree's profile copies the record's manifest lines into built-from.
    const profile = cmdProfile(work, "every-verb", tree);
    expect({ code: profile.code, stderr: profile.code === 0 ? "" : profile.stderr }).toEqual({
      code: 0,
      stderr: "",
    });
    const manifestLines = record
      .split("\n")
      .filter((line) => line.startsWith("manifest"))
      .map((line) => `${line}\n`)
      .join("");
    expect(readFileSync(path.join(work, "maps/profiles/every-verb/built-from"), "utf8")).toContain(
      manifestLines
    );
  });

  // Catches: a drop that takes the first of two copies, or that takes out nothing and passes, and
  // a failed tree left behind for a later profile to build from.
  test("label_tree fails a drop found other than once", () => {
    const { repo, second, files } = labelRepo();
    for (const [text, count] of [
      ["drops/twice.txt", 2],
      ["drops/none.txt", 0],
    ] as const) {
      const work = freshDir("label-tree-drop");
      const manifest = path.join(files, `drop-${count}.txt`);
      writeFileSync(manifest, `drop b.md ${text}\n`);
      const made = labelTree(repo, files, work, "dropped", second, manifest);
      expect(made.code).toBe(1);
      expect(made.stderr).toContain(
        `line 1 of ${realpathSync(manifest)} (drop b.md ${text}) does not apply: the text of ${files}/${text} occurs ${count} times in ${work}/label-trees/dropped/tree/b.md, not once`
      );
      expect(existsSync(path.join(work, "label-trees/dropped"))).toBe(false);
      expect(git(repo, "worktree", "list", "--porcelain")).not.toContain(work);
    }
  });

  // Catches: a failed worktree add that names no reason, its log removed with the tree, and a
  // hint that misses the prune a tree deleted by hand needs before git adds it again.
  test("a label tree whose worktree add fails names git's reason and the prune a tree deleted by hand needs", () => {
    const { repo, second, files } = labelRepo();
    const work = freshDir("label-tree-gone");
    const manifest = path.join(files, "every-verb.txt");
    expect(labelTree(repo, files, work, "gone", second, manifest).code).toBe(0);
    // The tree deleted by hand: git still holds it registered.
    rmSync(path.join(work, "label-trees/gone"), { recursive: true, force: true });
    const again = labelTree(repo, files, work, "gone", second, manifest);
    expect(again.code).toBe(1);
    expect(again.stderr).toContain(
      `git worktree add of ${second} failed for the label tree gone: `
    );
    expect(again.stderr).toContain("label-trees/gone/tree");
    expect(again.stderr).toContain(`git -C ${repo} worktree prune`);
    expect(existsSync(path.join(work, "label-trees/gone"))).toBe(false);
  });

  const controls = path.join(scenarios, "controls");
  /** The two files of #4902's head (6b0ece5c101b1d63bec807f90417a6c75bb0870f) that the control
   * manifests change, committed as controls/pr-4902-head/ (controls/patches/README.md): each
   * fixture, the path it has in the head, and its blob there. */
  const PR_4902_FILES = [
    [
      "architect-common.md",
      "packages/daemon/internal/prompts/go/architect-common.md",
      "f77cd71515fd18717867424b23ab9994cd725504",
    ],
    [
      "plan.md",
      "skills/legion-architect/references/plan.md",
      "15df444d14aa31cdfc192f83a047fc93164550d7",
    ],
  ] as const;
  /** A repository of one commit that holds #4902's head's two files at their paths, built from the
   * fixtures, each held to its blob at that head: no row reads the network or a ref that moves. */
  function repo4902(): { repo: string; head: string } {
    const repo = freshDir("pr-4902");
    git(repo, "init", "-q");
    for (const [fixture, file] of PR_4902_FILES) {
      mkdirSync(path.dirname(path.join(repo, file)), { recursive: true });
      cpSync(path.join(controls, "pr-4902-head", fixture), path.join(repo, file));
    }
    git(repo, "add", "-A");
    git(repo, "commit", "-qm", "the two files of #4902's head");
    for (const [, file, blob] of PR_4902_FILES)
      expect({ file, blob: git(repo, "rev-parse", `HEAD:${file}`).trim() }).toEqual({ file, blob });
    return { repo, head: git(repo, "rev-parse", "HEAD").trim() };
  }

  // Catches: a control manifest that no longer applies to the head whose sentences it takes out,
  // and a label-tree that reads a ref the checkout lacks as a tree to build.
  test("the owner-walk manifests apply to #4902's head's two files, committed as fixtures", () => {
    const absent = freshDir("no-4902");
    git(absent, "init", "-q");
    const none = freshDir("no-4902-work");
    const missing = labelTree(
      absent,
      scenarios,
      none,
      "ctl-d",
      "refs/pull/4902/head",
      path.join(controls, "owner-walk-D.txt")
    );
    expect(missing.code).toBe(3);
    expect(missing.stderr).toContain("UNKNOWN: refs/pull/4902/head not in this checkout");
    expect(existsSync(path.join(none, "label-trees/ctl-d"))).toBe(false);
    const { repo, head } = repo4902();
    for (const [name, manifest] of [
      ["ctl-d", "owner-walk-D.txt"],
      ["ctl-d-strict", "owner-walk-D-strict.txt"],
      ["ctl-e", "owner-walk-E.txt"],
    ] as const) {
      const made = labelTree(
        repo,
        scenarios,
        freshDir(`at-4902-${name}`),
        name,
        head,
        path.join(controls, manifest)
      );
      expect({ name, code: made.code, stderr: made.code === 0 ? "" : made.stderr }).toEqual({
        name,
        code: 0,
        stderr: "",
      });
    }
  });

  // Catches: a D whose tree takes out more than #4902's own lines (a manifest line too many, a
  // patch of another file), which would make D's control a control of something else.
  test("D's tree differs from its commit in the patch's lines alone, at #4902's head's two files", () => {
    const { repo, head } = repo4902();
    const patch = path.join(controls, "patches/owner-walk-D.patch");
    const holds = (work: string, name: string) =>
      bash(`${defs("fail", "cmd_unpatch_holds")}\nwork=$1\ncmd_unpatch_holds "$2" "$3"`, [
        work,
        name,
        patch,
      ]);
    const work = freshDir("d-holds");
    const made = labelTree(
      repo,
      scenarios,
      work,
      "ctl-d",
      head,
      path.join(controls, "owner-walk-D.txt")
    );
    expect({ code: made.code, stderr: made.code === 0 ? "" : made.stderr }).toEqual({
      code: 0,
      stderr: "",
    });
    // The manifest control reads this line: one more line of the manifest changes it.
    console.log(
      `D's tree at ${head}, its record: ${made.stdout.split("\n").find((line) => line.startsWith("manifest ")) ?? "no manifest line"}`
    );
    expect(readFileSync(path.join(work, "label-trees/ctl-d/diff.numstat"), "utf8")).toBe(
      "0\t2\tpackages/daemon/internal/prompts/go/architect-common.md\n"
    );
    expect(holds(work, "ctl-d")).toEqual({
      code: 0,
      stdout:
        "the label tree ctl-d differs from its commit in the lines of owner-walk-D.patch alone: 0 2 packages/daemon/internal/prompts/go/architect-common.md\n",
      stderr: "",
    });
    // D-strict's tree takes out three lines more, so the same check fails it.
    const strictWork = freshDir("d-strict-holds");
    expect(
      labelTree(
        repo,
        scenarios,
        strictWork,
        "ctl-d-strict",
        head,
        path.join(controls, "owner-walk-D-strict.txt")
      ).code
    ).toBe(0);
    const strict = holds(strictWork, "ctl-d-strict");
    expect(strict.code).toBe(1);
    expect(strict.stderr).toContain("differs from its commit in more than the lines of");
  });
});

describe("a label built with --no-launch-notices", () => {
  // Catches: a flag cmd_profile ignores, so the notice row's control label launches with the
  // world's notice and its control starts a turn; a label built without the flag that is marked
  // anyway, so its child owner's launch loses its notice; a mark built-from does not record, so
  // the evidence cannot tell the control's label from another; and an option cmd_profile takes
  // without knowing it.
  test("cmd_profile marks the label and records `launch-notices none` in built-from; an option it does not know is refused", () => {
    const { repo } = labelRepo();
    const work = freshDir("profile-notices");
    const label = (name: string) => {
      const P = path.join(work, "maps", "profiles", name);
      return {
        marked: existsSync(path.join(P, "no-launch-notices")),
        recorded: readFileSync(path.join(P, "built-from"), "utf8")
          .split("\n")
          .filter((line) => line.startsWith("launch-notices")),
      };
    };
    expect(cmdProfile(work, "quiet", repo, "--no-launch-notices")).toEqual({
      code: 0,
      stdout: "",
      stderr: "",
    });
    expect(label("quiet")).toEqual({ marked: true, recorded: ["launch-notices none"] });
    expect(cmdProfile(work, "plain", repo)).toEqual({ code: 0, stdout: "", stderr: "" });
    expect(label("plain")).toEqual({ marked: false, recorded: [] });
    const envoy = path.join(work, "envoy.json");
    writeFileSync(envoy, '{"askgate":{"enabled":false}}\n');
    for (const [name, options] of [
      ["envoy-first", ["--envoy-json", envoy, "--no-launch-notices"]],
      ["notices-first", ["--no-launch-notices", "--envoy-json", envoy]],
    ] as const) {
      expect(cmdProfile(work, name, repo, ...options)).toEqual({ code: 0, stdout: "", stderr: "" });
      expect(label(name)).toEqual({ marked: true, recorded: ["launch-notices none"] });
      expect(
        readFileSync(
          path.join(work, "maps", "profiles", name, "home/.omp/profiles/skills/agent/envoy.json"),
          "utf8"
        )
      ).toContain('"enabled": false');
    }
    const profiles = path.join(work, "profiles");
    const before = readdirSync(profiles).sort();
    const refused = cmdProfile(work, "unknown", repo, "--no-launch-notices", "--launch-notices");
    expect({ code: refused.code, stderr: refused.stderr }).toEqual({
      code: 1,
      stderr:
        "skill-scenarios: usage: rig.sh profile <label> <checkout> [--envoy-json <file>] [--no-launch-notices]\n",
    });
    expect(readdirSync(path.join(work, "maps", "profiles"))).not.toContain("unknown");
    expect(readdirSync(profiles).sort()).toEqual(before);
  });
});

describe("load_label", () => {
  // Catches: a directory of test binaries for each label, so two labels of one checkout, as the
  // notice row's positive and its control are, compile label-texts.sh's three test binaries twice
  // in one batch; and labels of two checkouts that share one directory, where a build of one
  // could be read as the other's.
  test("labels of one checkout share one RIG_TEXTS_BIN, and labels of two checkouts do not", () => {
    const work = freshDir("load-label");
    fakeLabel(work, "head", "/checkouts/one");
    fakeLabel(work, "head-control", "/checkouts/one");
    fakeLabel(work, "main", "/checkouts/two");
    const bins = Object.fromEntries(
      ["head", "head-control", "main"].map((name) => {
        const loaded = bash(
          `${defs("fail", "label_dir", "load_label")}\nwork=$1 maps=$1/maps\nload_label "$2"\nprintenv RIG_TEXTS_BIN`,
          [work, name]
        );
        expect({ name, code: loaded.code, stderr: loaded.stderr }).toEqual({
          name,
          code: 0,
          stderr: "",
        });
        return [name, loaded.stdout.trimEnd()];
      })
    );
    const binOf = (checkout: string) =>
      path.join(
        work,
        "label-texts",
        createHash("sha256").update(checkout).digest("hex").slice(0, 16)
      );
    expect(bins).toEqual({
      head: binOf("/checkouts/one"),
      "head-control": binOf("/checkouts/one"),
      main: binOf("/checkouts/two"),
    });
  });
});

describe("a label older than its entry", () => {
  // Catches: a scored batch that runs a label with no label-texts.sh, whose texts the rig would
  // then have to write itself.
  test("a label with no label-texts.sh is refused by name", () => {
    const co = freshDir("old-label");
    const check = bash(`${defs("fail", "require_label_texts")}\nrequire_label_texts "$1" old`, [
      co,
    ]);
    expect(check.code).toBe(1);
    expect(check.stderr).toContain(
      `label old: its checkout ${co} has no packages/pi-legion/scripts/skill-scenarios/label-texts.sh`
    );
    // rig.sh batch-scored refuses it before any service starts.
    const work = freshDir("old-label-work");
    fakeLabel(work, "old", co, "0123456789abcdef");
    const batch = childSpawn(
      { ...RIG_STEP, part: "rig.sh batch-scored" },
      ["bash", path.join(scenarios, "rig.sh"), "batch-scored", "owner-walk", "1", "old"],
      { SKILL_SCENARIOS_WORK: work, SKILL_SCENARIOS_OWNER_WALK_CASE: "root-B-claude" }
    );
    expect({
      code: batch.exitCode,
      named: batch.stderr.toString().includes("label old: its checkout"),
    }).toEqual({
      code: 1,
      named: true,
    });
    expect(existsSync(path.join(work, "services/up"))).toBe(false);
  });

  // Catches: a form-A launch whose guidance a label cannot take run as if it had none, or scored.
  test("a form-A launch at a label whose launch refuses planGuidanceFile is a rig error naming it", () => {
    const R = freshDir("guided-run");
    const co = freshDir("guided-label");
    const work = freshDir("guided-work");
    const entry = path.join(co, "packages/pi-legion/scripts/skill-scenarios/label-texts.sh");
    mkdirSync(path.dirname(entry), { recursive: true });
    // A label whose TestRigLaunch takes no plan guidance: it refuses the field by name, as
    // rig_launch_test.go's decodeRigLaunchRequest does with DisallowUnknownFields.
    writeFileSync(
      entry,
      [
        "#!/usr/bin/env bash",
        `if [ "$1" = launch ] && jq -e 'has("planGuidanceFile")' "$2" >/dev/null; then`,
        "  echo '=== RUN   TestRigLaunch'",
        '  echo "    rig_launch_test.go:54: the launch request $2: json: unknown field \\"planGuidanceFile\\""',
        "  echo '--- FAIL: TestRigLaunch (0.00s)'",
        "  exit 1",
        "fi",
        "exit 0",
        "",
      ].join("\n"),
      { mode: 0o755 }
    );
    const services = path.join(work, "services-env");
    writeFileSync(
      services,
      "ENVOY_URL=http://127.0.0.1:1\nENVOY_NATS_URL=nats://127.0.0.1:2\nENVOY_TOKEN_FILE=/rig/envoy-token\n"
    );
    ownerWorld(R);
    const result = bash(
      [
        defs(
          "fail",
          "service_value",
          "launch_request",
          "label_texts",
          "map_run",
          "scored_rig_error"
        ),
        "R=$1 co=$2 work=$3 maps=$3/maps P=$3/profiles/0123456789abcdef services_env=$4 pg_url=postgres://127.0.0.1:1/postgres",
        'launch_request "$R/world-request.json" "$R/world-answer.json" http://127.0.0.1:1 "$R/guidance.md" >"$R/launch-request.json"',
        'if (label_texts launch "$R/launch-request.json" "$R/launch-answer.json") 2>"$R/err"; then exit 9; fi',
        'scored_rig_error owner-walk-root-A-claude-head-1 head root-A-claude "$(grep "^skill-scenarios: " "$R/err" | tail -n 1)"',
      ].join("\n"),
      [R, co, work, services]
    );
    expect({ code: result.code, stderr: result.stderr }).toEqual({ code: 0, stderr: "" });
    expect(
      JSON.parse(readFileSync(path.join(R, "launch-request.json"), "utf8")).planGuidanceFile
    ).toBe(path.join(R, "guidance.md"));
    const row = RunRow.parse(
      JSON.parse(
        readFileSync(path.join(work, "maps/runs/owner-walk-root-A-claude-head-1/row.json"), "utf8")
      )
    );
    expect(row.outcome).toBe("rig-error");
    expect(row.outcome === "rig-error" ? row.error : "").toContain(
      'unknown field "planGuidanceFile"'
    );
  });
});

describe("launch_env", () => {
  let answers = 0;
  const answer = (dir: string, env: Record<string, string>) => {
    const file = path.join(dir, `answer-${++answers}.json`);
    writeFileSync(file, JSON.stringify({ systemPromptFile: "/rig/system.md", env, published: [] }));
    return file;
  };
  const run = (file: string) => bash(`${defs("fail", "launch_env")}\nlaunch_env "$1"`, [file]);

  // Catches: a run that inherits a deployment's stall limits, so its end waits on another clock
  // than the plugin's defaults.
  test("a launch whose environment holds a LEGION_STALL_ variable is refused, naming it", () => {
    const dir = freshDir("launch-env");
    expect(run(answer(dir, { ENVOY_URL: "http://127.0.0.1:1", LEGION_ROLE: "architect" }))).toEqual(
      {
        code: 0,
        stdout: "ENVOY_URL=http://127.0.0.1:1\nLEGION_ROLE=architect\n",
        stderr: "",
      }
    );
    const stalled = run(
      answer(dir, { ENVOY_URL: "http://127.0.0.1:1", LEGION_STALL_REMINDER_MS: "1000" })
    );
    expect({ code: stalled.code, stdout: stalled.stdout }).toEqual({ code: 1, stdout: "" });
    expect(stalled.stderr).toContain("the launch's environment holds LEGION_STALL_REMINDER_MS");
  });

  // Catches: a name the launch file cannot export, which bash refuses with a message nobody reads
  // and goes on without, so the agent runs without that variable while the run is scored.
  test("a launch whose environment holds a name that is no shell variable's is refused, naming it", () => {
    const dir = freshDir("launch-env-names");
    for (const name of ["BAD-NAME", "1LEAD", "A B", "A\nB", ""]) {
      const refused = run(answer(dir, { ENVOY_URL: "http://127.0.0.1:1", [name]: "x" }));
      expect({ name, code: refused.code, stdout: refused.stdout }).toEqual({
        name,
        code: 1,
        stdout: "",
      });
      expect(refused.stderr).toContain(
        `the launch's environment holds ${JSON.stringify(name)}, which is no shell variable's name`
      );
    }
    expect(run(answer(dir, { _UNDER: "a", Mixed_9: "b" }))).toEqual({
      code: 0,
      stdout: "_UNDER=a\nMixed_9=b\n",
      stderr: "",
    });
  });
});

/** An owner-walk world request with one owner issue, and its world answer, in DIR. */
function ownerWorld(dir: string) {
  writeFileSync(
    path.join(dir, "world-request.json"),
    JSON.stringify({
      project: WORLD_PROJECT.key,
      repository: "example/csv-importer",
      defaultBranch: "main",
      issues: [{ key: worldIssueKey(4), tree: worldIssueKey(4) }],
      subject: worldIssueKey(4),
      role: "architect",
    })
  );
  writeFileSync(path.join(dir, "world-answer.json"), JSON.stringify({ starts: [], notices: [] }));
}

/** A NATS URL whose user info is a fixture token, and that token, for the rows that look for it. */
function natsWithToken() {
  const token = fixtureSecret("tok");
  const url = new URL("nats://127.0.0.1:4222");
  url.username = token;
  return { token, url: url.href };
}

describe("launch_request", () => {
  // Catches: the batch's NATS URL, credential included, in jq's arguments, where every user of the
  // machine reads it: launch_request once handed it to jq as `--arg nats`. A stand-in jq first on
  // PATH records every argument and runs the real one.
  test("the batch's NATS URL reaches the launch request through jq's environment, never an argument", () => {
    const R = freshDir("launch-request");
    const bin = freshDir("launch-request-bin");
    const argvLog = path.join(R, "argv.log");
    const realJq = Bun.which("jq", { PATH: callerPath });
    writeFileSync(
      path.join(bin, "jq"),
      `#!/bin/sh\nprintf '%s\n' "$@" >>${JSON.stringify(argvLog)}\nexec ${JSON.stringify(realJq)} "$@"\n`,
      { mode: 0o755 }
    );
    const { token, url } = natsWithToken();
    const services = path.join(R, "services-env");
    writeFileSync(
      services,
      `ENVOY_URL=http://127.0.0.1:1\nENVOY_NATS_URL=${url}\nENVOY_TOKEN_FILE=/rig/envoy-token\n`
    );
    ownerWorld(R);
    const result = bash(
      `${defs("service_value", "launch_request")}\nR=$1 services_env=$2 P=$3\nlaunch_request "$R/world-request.json" "$R/world-answer.json" http://127.0.0.1:1`,
      [R, services, freshDir("launch-request-label")],
      { PATH: `${bin}:${callerPath}` }
    );
    const argv = existsSync(argvLog) ? readFileSync(argvLog, "utf8") : "";
    expect({
      code: result.code,
      stderr: result.stderr.replaceAll(token, "<token>"),
      jqRan: argv.length > 0,
      leaked: argv
        .split("\n")
        .filter((line) => line.includes(token))
        .map((line) => line.replaceAll(token, "<token>")),
      natsUrls: result.code === 0 ? JSON.parse(result.stdout).natsUrls : [],
    }).toEqual({ code: 0, stderr: "", jqRan: true, leaked: [], natsUrls: [url] });
  });

  // Catches: a launch request that drops the world's notices by default, so a child owner, whose
  // turn only a notice starts, gets none; and a label built with --no-launch-notices whose launch
  // still holds them, so the notice row's control starts a turn. That label is the rig's own
  // control setting (rig.sh's header); production never builds one.
  test("the launch request carries the world's notices, and none for a label built with --no-launch-notices", () => {
    const R = freshDir("launch-notices");
    const services = path.join(R, "services-env");
    writeFileSync(
      services,
      "ENVOY_URL=http://127.0.0.1:1\nENVOY_NATS_URL=nats://127.0.0.1:4222\nENVOY_TOKEN_FILE=/rig/envoy-token\n"
    );
    ownerWorld(R);
    const notice = {
      topic: `notifications.role.legion-${WORLD_PROJECT.key.toLowerCase()}-architect`,
      message: `${worldIssueKey(5)} merged`,
    };
    writeFileSync(
      path.join(R, "world-answer.json"),
      JSON.stringify({ starts: [], notices: [notice] })
    );
    const notices = (marked: boolean) => {
      const P = freshDir("launch-notices-label");
      if (marked) writeFileSync(path.join(P, "no-launch-notices"), "");
      const ran = bash(
        `${defs("service_value", "launch_request")}\nR=$1 services_env=$2 P=$3\nlaunch_request "$R/world-request.json" "$R/world-answer.json" http://127.0.0.1:1`,
        [R, services, P]
      );
      return {
        code: ran.code,
        stderr: ran.stderr,
        notices: ran.code === 0 ? JSON.parse(ran.stdout).notices : null,
      };
    };
    expect(notices(false)).toEqual({ code: 0, stderr: "", notices: [notice] });
    expect(notices(true)).toEqual({ code: 0, stderr: "", notices: [] });
  });
});

describe("owner_launch", () => {
  const files = ["texts/launch-request.json", "texts/launch-answer.json", "pane.env"];
  /** owner_launch of a run R whose label's launch answers with the batch's NATS URL in its
   * environment, under umask 022 and ENV; each of FILES starts as an earlier run's at 0644. */
  function launched(env: Record<string, string> = {}) {
    const R = freshDir("owner-launch");
    const co = freshDir("owner-launch-label");
    const work = freshDir("owner-launch-work");
    const entry = path.join(co, "packages/pi-legion/scripts/skill-scenarios/label-texts.sh");
    mkdirSync(path.dirname(entry), { recursive: true });
    writeFileSync(
      entry,
      [
        "#!/usr/bin/env bash",
        '[ "$1" = launch ] || exit 1',
        'rm -f -- "$3"',
        `jq '{systemPromptFile: "/rig/system.md", env: {ENVOY_NATS_URL: .natsUrls[0], LEGION_ROLE: "architect"}, published: []}' "$2" >"$3"`,
        "",
      ].join("\n"),
      { mode: 0o755 }
    );
    const { token, url } = natsWithToken();
    const services = path.join(work, "services-env");
    writeFileSync(
      services,
      `ENVOY_URL=http://127.0.0.1:1\nENVOY_NATS_URL=${url}\nENVOY_TOKEN_FILE=/rig/envoy-token\n`
    );
    mkdirSync(path.join(work, "profiles/head/home"), { recursive: true });
    for (const dir of ["texts", "logs"]) mkdirSync(path.join(R, dir));
    writeFileSync(path.join(R, "logs/proxy.log"), "listening on http://127.0.0.1:2\n");
    ownerWorld(path.join(R, "texts"));
    for (const file of files) {
      writeFileSync(path.join(R, file), "an earlier run's\n");
      chmodSync(path.join(R, file), 0o644);
    }
    const result = bash(
      [
        "umask 022",
        defs(
          "fail",
          "owner_only",
          "base_env",
          "service_value",
          "launch_request",
          "label_texts",
          "launch_env",
          "owner_launch"
        ),
        "R=$1 co=$2 work=$3 P=$3/profiles/head services_env=$4 pg_url=postgres://127.0.0.1:1/postgres profile=skills-head",
        "base_env",
        "owner_launch http://127.0.0.1:1",
      ].join("\n"),
      [R, co, work, services],
      { USER: "rig", ...env }
    );
    return { R, token, code: result.code, stderr: result.stderr.replaceAll(token, "<token>") };
  }

  // Catches: the request, answer or pane readable by other users while it names the batch's NATS
  // URL. Each starts as a file from an earlier run at 0644. The row runs under umask 022: the label
  // removes and recreates the answer, so a mode set before that write would prove nothing.
  test("the launch request, the launch answer and the pane are their owner's alone", () => {
    const { R, token, code, stderr } = launched();
    expect({
      code,
      stderr,
      files: Object.fromEntries(
        files.map((file) => [
          file,
          {
            mode: (statSync(path.join(R, file)).mode & 0o777).toString(8),
            namesTheURL: readFileSync(path.join(R, file), "utf8").includes(token),
          },
        ])
      ),
    }).toEqual({
      code: 0,
      stderr: "",
      files: {
        "texts/launch-request.json": { mode: "600", namesTheURL: true },
        "texts/launch-answer.json": { mode: "600", namesTheURL: true },
        "pane.env": { mode: "600", namesTheURL: true },
      },
    });
  });

  // Catches: a SKILL_SCENARIOS_CLAIM_FIRST_TURN_BOUND_MS that never reaches the owner's pane, so
  // the notice row's child owner, whose turn only a notice starts, still waits the plugin's 30 s
  // before it claims its role; and a pane that names the bound when the batch sets none, so a
  // scored run waits on another clock than the plugin's default.
  test("the pane holds LEGION_CLAIM_FIRST_TURN_BOUND_MS only when SKILL_SCENARIOS_CLAIM_FIRST_TURN_BOUND_MS is set", () => {
    const bound = (env: Record<string, string>) => {
      const { R, code, stderr } = launched(env);
      return {
        code,
        stderr,
        lines: readFileSync(path.join(R, "pane.env"), "utf8")
          .split("\n")
          .filter((line) => line.startsWith("LEGION_CLAIM_FIRST_TURN_BOUND_MS=")),
      };
    };
    expect(bound({ SKILL_SCENARIOS_CLAIM_FIRST_TURN_BOUND_MS: "1000" })).toEqual({
      code: 0,
      stderr: "",
      lines: ["LEGION_CLAIM_FIRST_TURN_BOUND_MS=1000"],
    });
    expect(bound({})).toEqual({ code: 0, stderr: "", lines: [] });
  });
});

test("controller-p0 T31: the launch names only the controller claim and kept tick, and restricts its request, answer and pane", () => {
  const R = freshDir("controller-launch");
  const co = freshDir("controller-label");
  const work = freshDir("controller-work");
  const services = path.join(work, "services-env");
  const { token, url } = natsWithToken();
  writeFileSync(
    services,
    `ENVOY_URL=http://127.0.0.1:1\nENVOY_NATS_URL=${url}\nENVOY_TOKEN_FILE=/rig/envoy-token\n`
  );
  const entry = path.join(co, "packages/pi-legion/scripts/skill-scenarios/label-texts.sh");
  mkdirSync(path.dirname(entry), { recursive: true });
  writeFileSync(
    entry,
    '#!/usr/bin/env bash\n[ "$1" = launch ] || exit 1\nrm -f -- "$3"\n' +
      `jq '{systemPromptFile: "/rig/controller.md", env: {ENVOY_NATS_URL: .natsUrls[0], LEGION_ROLE: "controller"}, published: []}' "$2" >"$3"\n`,
    { mode: 0o755 }
  );
  mkdirSync(path.join(work, "profile/home"), { recursive: true });
  for (const dir of ["texts", "logs"]) mkdirSync(path.join(R, dir));
  const fixture = controllerFixture();
  writeFileSync(path.join(R, "fixture.json"), JSON.stringify(fixture));
  writeFileSync(path.join(R, "logs/proxy.log"), "listening on http://127.0.0.1:2\n");
  const files = ["texts/launch-request.json", "texts/launch-answer.json", "pane.env"] as const;
  for (const file of files) writeFileSync(path.join(R, file), "previous\n", { mode: 0o644 });
  const result = bash(
    [
      "umask 022",
      WORLD_VARS,
      defs(
        "fail",
        "owner_only",
        "base_env",
        "service_value",
        "controller_launch_request",
        "controller_launch",
        "label_texts",
        "launch_env"
      ),
      "R=$1 co=$2 work=$3 P=$3/profile services_env=$4 here=$5 pg_url=postgres://127.0.0.1:1/postgres profile=skills",
      "base_env",
      'controller_launch "$R/fixture.json" http://127.0.0.1:3',
    ].join("\n"),
    [R, co, work, services, scenarios],
    { USER: "rig" }
  );
  expect({ code: result.code, stderr: result.stderr.replaceAll(token, "<token>") }).toEqual({
    code: 0,
    stderr: "",
  });
  const read = (file: string) => readFileSync(path.join(R, file), "utf8");
  const request = JSON.parse(read(files[0]));
  expect(request).toMatchObject({
    project: fixture.project,
    repository: RIG_WORLD.repository,
    defaultBranch: RIG_WORLD.defaultBranch,
    daemonUrl: "http://127.0.0.1:3",
    claim: { role: "controller" },
    instructionsFile: path.join(R, "instructions.md"),
    notices: [{ issue: fixture.project, kind: "tick", row: 1, payload: { kind: "tick" } }],
  });
  expect(request.claim).toEqual({ role: "controller" });
  expect(request.notices).toHaveLength(1);
  expect(read("instructions.md")).toContain(`${fixture.project}-1`);
  expect(read("instructions.md")).toContain(`${fixture.project}-2`);
  for (const file of files) {
    expect(statSync(path.join(R, file)).mode & 0o777).toBe(0o600);
    expect(read(file).includes(token)).toBe(true);
  }
  expect(read("pane.env")).toContain("DISPATCH_URL=http://127.0.0.1:2\n");
  expect(read("pane.env")).toContain(`DISPATCH_TOKEN_FILE=${work}/services/dispatch-token\n`);
  expect(read("pane.env")).not.toContain("DISPATCH_TOKEN_BROKER=");
});

describe("role_pane", () => {
  // Catches: a worker's pane readable by other users while it names the batch's NATS URL, which
  // the services file gives it. The pane starts as an earlier run's file at 0644, under umask 022.
  test("the worker's pane is its owner's alone, and carries the services' NATS URL", () => {
    const R = freshDir("tester-pane");
    const { token, url } = natsWithToken();
    const services = path.join(R, "services-env");
    writeFileSync(services, `ENVOY_NATS_URL=${url}\n`);
    writeFileSync(path.join(R, "worker.env"), "LEGION_ROLE=tester\n");
    writeFileSync(path.join(R, "pane.env"), "an earlier run's\n");
    chmodSync(path.join(R, "pane.env"), 0o644);
    const result = bash(
      [
        "umask 022",
        defs("owner_only", "role_pane"),
        "R=$1 services_env=$2 dispatch_port=1 work=/rig/work worker_repo=example/widgets",
        "role_pane",
      ].join("\n"),
      [R, services]
    );
    const pane = readFileSync(path.join(R, "pane.env"), "utf8");
    expect({
      code: result.code,
      stderr: result.stderr.replaceAll(token, "<token>"),
      mode: (statSync(path.join(R, "pane.env")).mode & 0o777).toString(8),
      namesTheURL: pane.includes(token),
      first: pane.split("\n")[0],
    }).toEqual({
      code: 0,
      stderr: "",
      mode: "600",
      namesTheURL: true,
      first: "LEGION_ROLE=tester",
    });
  });
});

// A batch given SKILL_SCENARIOS_POSTGRES_URL and SKILL_SCENARIOS_NATS_URL, as scored-job.sh gives
// it the runner pod's own: services_up, then own_dispatch in each run. Its guards read the URL with
// libpq through python3, as the services_up rows above do.
describe.skipIf(withoutPython || withoutLibpq)("a batch given its Postgres and NATS", () => {
  // Catches: a batch in a pod with no Docker that still starts a container; a batch that sizes
  // the given Postgres for more runs than it runs at once, which refuses an owner-walk batch (one
  // run at a time) on the pod's server; a run's database made somewhere other than the server it
  // was given, or its Dispatch started on another database or from another checkout than the
  // label's; a dispatch.json that names the server with its password; and a run whose label entry
  // gets no login to that server (pg_url, which label_texts gives it as LEGION_TEST_PG_DSN).
  test("services_up starts no container, and each run's database is made with psql on that server", () => {
    const dir = freshDir("given");
    const bin = freshDir("given-bin");
    const calls = path.join(dir, "calls");
    const stub = (tool: string, body = "") =>
      writeFileSync(path.join(bin, tool), `#!/bin/sh\necho "${tool} $*" >>${calls}\n${body}`, {
        mode: 0o755,
      });
    stub("psql", 'case "$*" in *"SHOW max_connections"*) echo 200 ;; esac\n');
    stub("docker", "exit 1\n");
    stub("bun");
    const url = "postgres://rig:pw@127.0.0.1:5999/postgres?sslmode=disable";
    const login = "postgres://rig@127.0.0.1:5999/postgres?sslmode=disable";
    const script = [
      "set -euo pipefail",
      '. "$1"',
      '. "$2"',
      defs(
        "fail",
        "note",
        "given_services",
        "safe_url",
        "pg_sql",
        "owner_only",
        "services_up",
        "own_dispatch"
      ),
      'until_true() { shift 2; "$@"; }',
      "connections_needed() { per_run=117; needs=$((per_run * parallel + 20)); }",
      'nats_ready() { echo "nats_ready $1" >>"$calls"; }',
      "listener_up() { envoy_port=1; }",
      'start_dispatch() { echo "start_dispatch $1 | $2" >>"$calls"; dispatch_port=1; }',
      "root=$3 here=$3/packages/pi-legion/scripts/skill-scenarios S=$4/services calls=$4/calls tag=t",
      'mkdir -p "$S"',
      "services_env=$S/env services_postgres=$S/postgres-url",
      // The services file names the batch's NATS URL, which can hold a credential: an earlier
      // batch's at 0644, under umask 022, must end its owner's alone.
      'umask 022 && echo "an earlier batch\'s" >"$services_env" && chmod 0644 "$services_env"',
      'if [ $# -ge 5 ]; then services_up "$5"; else services_up; fi',
      'echo "services mode $(stat -c %a "$services_env")" >>"$calls"',
      // Each run's own directory, whose random name its database carries (own_dispatch).
      'for R in "$4/runs/0123456789abcdef" "$4/runs/fedcba9876543210"; do',
      '  mkdir -p "$R"',
      "  pg_url=''",
      "  own_dispatch project /label/checkout",
      '  echo "pg_url $pg_url" >>"$calls"',
      '  jq -c . "$R/dispatch.json" >>"$calls"',
      "done",
    ].join("\n");
    const env = {
      PATH: `${bin}:${callerPath}`,
      SKILL_SCENARIOS_POSTGRES_URL: url,
      SKILL_SCENARIOS_NATS_URL: "nats://127.0.0.1:4999",
    };
    const pgUrl = path.join(root, "packages/envoy/scripts/lib/pg-url.sh");
    const loopbackDsn = path.join(root, "scripts/e2e/lib/loopback-dsn.sh");
    const result = bash(script, [pgUrl, loopbackDsn, root, dir, "1"], env);
    expect({ code: result.code, stderr: result.code === 0 ? "" : result.stderr }).toEqual({
      code: 0,
      stderr: "",
    });
    expect(result.stdout).toContain(
      `services up: listener :1, NATS nats://127.0.0.1:4999, Postgres ${login}`
    );
    const seen = readFileSync(calls, "utf8").trimEnd().split("\n");
    expect(seen.filter((line) => line.startsWith("docker "))).toEqual([]);
    expect(seen).toContain("nats_ready nats://127.0.0.1:4999");
    expect(seen).toContain("services mode 600");
    const runs = ["run_0123456789abcdef", "run_fedcba9876543210"];
    for (const run of runs) {
      expect(seen.filter((line) => line.endsWith(` -c CREATE DATABASE ${run}`))).toEqual([
        `psql ${login} -X -q -w -v ON_ERROR_STOP=1 -A -t -F \t -c CREATE DATABASE ${run}`,
      ]);
      const started = seen.filter((line) => line.includes(`dbname='${run}'`));
      expect(started).toHaveLength(1);
      expect(started[0]).toStartWith("start_dispatch ");
      expect(started[0]).toEndWith(" | /label/checkout");
      expect(seen).toContain(
        JSON.stringify({ postgres: login, database: run, port: 1, url: "http://127.0.0.1:1" })
      );
    }
    const logins = seen.filter((line) => line.startsWith("pg_url "));
    expect(logins).toEqual([`pg_url ${url}`, `pg_url ${url}`]);

    // The same server sized for SKILL_SCENARIOS_PARALLEL's default of 5 runs at once is refused
    // before any run, since it admits one; and one of the two URLs alone gives no servers.
    const five = bash(script, [pgUrl, loopbackDsn, root, freshDir("given-five")], env);
    expect(five.code).toBe(1);
    expect(five.stderr).toContain("SKILL_SCENARIOS_PARALLEL is 5");
    const half = bash(`${defs("given_services")}\ngiven_services || echo none`, [], {
      SKILL_SCENARIOS_POSTGRES_URL: url,
    });
    expect(half).toEqual({ code: 0, stdout: "none\n", stderr: "" });
  });
});

describe("rig_omp", () => {
  // Catches: a run on another build of the pin's release than the pin's own, which a pod's own
  // install can be. Every build of a release prints the same `omp --version`.
  test("SKILL_SCENARIOS_OMP is refused unless it is bin/omp of the archive the pin names at its digest", () => {
    const release = fakeRelease("#!/bin/sh\necho omp/1.2.3\n", "1.2.3-7");
    const other = freshDir("omp-older-build");
    mkdirSync(path.join(other, "bin"));
    const older = path.join(other, "bin/omp");
    writeFileSync(older, "#!/bin/sh\n# an older build of the release\necho omp/1.2.3\n", {
      mode: 0o755,
    });
    const loose = path.join(other, "omp-1.2.3");
    writeFileSync(loose, readFileSync(release.omp), { mode: 0o755 });
    // Both builds print the release alone, all `--version` could hold them to.
    expect(
      [release.omp, older].map((omp) =>
        childSpawn({ ...RIG_STEP, part: "read the OMP fixture version" }, [
          omp,
          "--version",
        ]).stdout.toString()
      )
    ).toEqual(["omp/1.2.3\n", "omp/1.2.3\n"]);
    const rigWork = freshDir("omp-work");
    const kept = path.join(rigWork, "pinned-omp");
    const pick = (binary: string, digest = release.digest, pin = release.pin) =>
      bash(
        `${defs("fail", "pinned_omp", "pinned_omp_sha256", "rig_omp")}\nwork=$1\nrig_omp "$2" "$3"`,
        [rigWork, pin, digest],
        { SKILL_SCENARIOS_OMP: binary, SKILL_SCENARIOS_OMP_RELEASES: release.base }
      );
    const accepted = { code: 0, stdout: `${release.omp}\n`, stderr: "" };
    expect(pick(release.omp)).toEqual(accepted);
    // The answer is kept under the work directory by the digest, and nothing of the fetch is.
    expect(readdirSync(kept)).toEqual([release.digest]);
    // A digest that is not the archive's refuses the archive, naming both, and keeps nothing of it.
    const wrong = "0".repeat(64);
    const refusedArchive = pick(release.omp, wrong);
    expect({
      code: refusedArchive.code,
      named: refusedArchive.stderr.includes(
        `has sha256 ${release.digest}, and the label's ARG OMP_SHA256 pins ${wrong}`
      ),
    }).toEqual({ code: 1, named: true });
    expect(readdirSync(kept)).toEqual([release.digest]);
    const elsewhere = pick(loose);
    expect(elsewhere.code).toBe(1);
    expect(elsewhere.stderr).toContain(`SKILL_SCENARIOS_OMP ${loose} is not <dir>/bin/omp`);
    // The second call answers from the kept answer, with no fetch: the archive is gone.
    rmSync(release.archive);
    expect(pick(release.omp)).toEqual(accepted);
    const refused = pick(older);
    expect(refused.code).toBe(1);
    expect(refused.stderr).toContain(
      `SKILL_SCENARIOS_OMP ${older} has sha256 ${sha256(older)}, and the build the label's .omp-pin names, ${release.pin}, is bin/omp of the archive with sha256 ${release.digest}, whose sha256 is ${sha256(release.omp)}`
    );
    // A kept answer is no answer for a pin or a digest of another shape.
    const climbing = pick(release.omp, release.digest, "github:example/..@1.2.3-7");
    expect(climbing.code).toBe(1);
    expect(climbing.stderr).toContain("holds 'github:example/..@1.2.3-7', which is no github:");
    const upper = pick(release.omp, release.digest.toUpperCase());
    expect(upper.code).toBe(1);
    expect(upper.stderr).toContain(`holds '${release.digest.toUpperCase()}' as ARG OMP_SHA256`);
  });

  // Catches: a superpowers probe that asks mise for the pin's Oh My Pi where SKILL_SCENARIOS_OMP
  // names the one to run, as a build pod with no mise does. launch's own row of this is in
  // describe("launch"), whose stand-ins its scope and view need.
  test("install_superpowers runs the Oh My Pi SKILL_SCENARIOS_OMP names, and calls no mise", () => {
    const install = freshDir("omp-direct");
    // The pod's Oh My Pi, the pin's own build (bin/omp of the release the pin names): each call is
    // recorded, and leaves the probe's transcript in the session directory it is given.
    const release = fakeRelease(
      `#!/usr/bin/env bash
printf '%s\\n' "$*" >>${JSON.stringify(path.join(install, "calls.txt"))}
while [ $# -gt 0 ] && [ "$1" != --session-dir ]; do shift; done
if [ $# -ge 2 ]; then mkdir -p "$2" && cp ${JSON.stringify(path.join(install, "probe.jsonl"))} "$2/probe.jsonl"; fi
echo "the pod's omp ran"
`,
      "1.2.3-4"
    );
    writeFileSync(
      path.join(install, "probe.jsonl"),
      `${JSON.stringify({ message: { role: "toolResult", content: [{ type: "text", text: "# Skill writing-plans" }] } })}\n`
    );
    // A mise that records each call and fails, as no mise answers in a pod.
    const tools = freshDir("omp-direct-tools");
    const miseCalls = path.join(install, "mise-calls.txt");
    writeFileSync(
      path.join(tools, "mise"),
      `#!/bin/sh\necho "mise $*" >>${JSON.stringify(miseCalls)}\nexit 1\n`,
      { mode: 0o755 }
    );
    const env = {
      PATH: `${tools}:${callerPath}`,
      SKILL_SCENARIOS_OMP: release.omp,
      SKILL_SCENARIOS_OMP_RELEASES: release.base,
    };
    const rigWork = freshDir("omp-direct-work");
    const label = freshDir("omp-direct-label");
    const src = freshDir("omp-direct-superpowers");
    for (const skill of ["writing-plans", "brainstorming"]) {
      mkdirSync(path.join(src, "skills", skill), { recursive: true });
      writeFileSync(
        path.join(src, "skills", skill, "SKILL.md"),
        `---\nname: ${skill}\n---\n\n# Skill ${skill}\n`
      );
    }
    writeFileSync(path.join(label, "built-from"), "checkout /x\n");
    const probed = bash(
      `${defs("fail", "pinned_omp", "pinned_omp_sha256", "rig_omp", "install_superpowers")}\nsuperpowers_skills=(writing-plans brainstorming)\nwork=$4\ninstall_superpowers "$1" skills-s1 "$2" "$3"`,
      [label, release.pin, release.digest, rigWork],
      { ...env, SKILL_SCENARIOS_SUPERPOWERS: src, USER: "rig" }
    );
    expect({ code: probed.code, stderr: probed.stderr }).toEqual({ code: 0, stderr: "" });
    expect(existsSync(path.join(label, "superpowers"))).toBe(true);

    const calls = readFileSync(path.join(install, "calls.txt"), "utf8").trimEnd().split("\n");
    expect(calls).toHaveLength(1);
    expect(calls[0]).toStartWith("-p Call the read tool once on the path skill://writing-plans");
    expect(existsSync(miseCalls)).toBe(false);
  });
});

describe("owner_walk_case", () => {
  // Catches: an owner-walk run with no case, or one owner-walk.ts does not know, which would run
  // a world no cell counts.
  test("SKILL_SCENARIOS_OWNER_WALK_CASE is refused when unset or unknown, naming its values", () => {
    const listed = childSpawn({ ...SCRIPT_RUN, part: "owner-walk.ts cases" }, [
      process.execPath,
      path.join(scenarios, "owner-walk.ts"),
      "cases",
    ]);
    const cases = listed.stdout
      .toString()
      .trim()
      .split("\n")
      .map((line) => line.split(" ")[0] ?? "");
    expect(cases).toContain("root-B-claude");
    const pick = (value?: string) =>
      bash(
        `${defs("fail", "owner_walk_case")}\nhere=$1\nowner_walk_case`,
        [scenarios],
        value === undefined ? {} : { SKILL_SCENARIOS_OWNER_WALK_CASE: value }
      );
    expect(pick("root-B-claude")).toEqual({ code: 0, stdout: "root-B-claude\n", stderr: "" });
    const unset = pick();
    expect(unset.code).toBe(1);
    expect(unset.stderr).toContain(
      `SKILL_SCENARIOS_OWNER_WALK_CASE is unset: an owner-walk run takes one case, <kind>-<form>-<family>, of ${cases.join(" ")}`
    );
    const unknown = pick("root-F-claude");
    expect(unknown.code).toBe(1);
    expect(unknown.stderr).toContain(
      `SKILL_SCENARIOS_OWNER_WALK_CASE is 'root-F-claude', none of owner-walk's cases: ${cases.join(" ")}`
    );
  });
});

test("controller-p0 rig takes one literal family from controller-p0.ts cases", () => {
  const pick = (family: string) =>
    bash(
      [
        defs("fail", "controller_p0_case"),
        "here=$1",
        String.raw`bun() {
  [ "$1" = "$here/controller-p0.ts" ] && [ "$2" = cases ] || return 9
  printf 'claude 5\nnova 7\n'
}`,
        'SKILL_SCENARIOS_FAMILY="$2" controller_p0_case',
      ].join("\n"),
      [scenarios, family]
    );
  expect(pick("nova")).toEqual({ code: 0, stdout: "nova\n", stderr: "" });
  for (const family of ["", "gpt", ".*", "--help", "claude 5\nnova"]) {
    expect(pick(family)).toEqual({
      code: 1,
      stdout: "",
      stderr: `skill-scenarios: SKILL_SCENARIOS_FAMILY is '${family}': a controller-p0 case is claude or nova\n`,
    });
  }
});

describe("batch_scored", () => {
  // Catches: a cell that launches without end while its label cannot boot, one that reads a cell
  // short of its count as anything but UNKNOWN, a SKILL_SCENARIOS_LAUNCHES the cell ignores, and a
  // cap or a count batch-scored takes when it is no whole number from 1 to 999999999: a longer
  // run of digits fails every comparison bash makes with it, so 9223372036854775808 as a cap
  // launched without end. And a SKILL_SCENARIOS_CLAIM_FIRST_TURN_BOUND_MS the batch takes when it
  // is no whole number from 0 to 999999999: the plugin reads such a value as its 30 s default, with
  // a warning in the session's log alone, so the notice row would wait the 30 s it set out to cut;
  // and a SKILL_SCENARIOS_TURN_TIMEOUT it takes when it is no whole number from 1 to 999999999,
  // which launch_rpc adds to SECONDS for each turn's deadline.
  test("batch_scored stops a cell at three times its count of launches, and prints UNKNOWN for it", () => {
    // A launch that writes its run's row: a rig error, or scored from the launch SCORED_FROM on,
    // under the name the map gives the run (rig.sh's header, "the map").
    const attempt = [
      "scored_attempt() {",
      "  local dir=$maps/runs/$1-$3-$2-$4",
      '  mkdir -p "$dir" && printf "%s\\n" "$4" >>"$work/launches"',
      '  if [ -n "$SCORED_FROM" ] && [ "$4" -ge "$SCORED_FROM" ]; then echo \'{"outcome":"scored"}\' >"$dir/row.json"; else echo \'{"outcome":"rig-error"}\' >"$dir/row.json"; fi',
      "}",
    ].join("\n");
    const cell = (work: string, count: number, scoredFrom?: number, launches?: string) =>
      bash(
        `${defs("fail", "next_run", "scored_count", "batch_scored_cell")}\n${attempt}\nwork=$1 maps=$1/maps\nbatch_scored_cell owner-walk head root-B-claude "$2"`,
        [work, String(count)],
        {
          ...(scoredFrom === undefined ? {} : { SCORED_FROM: String(scoredFrom) }),
          ...(launches === undefined ? {} : { SKILL_SCENARIOS_LAUNCHES: launches }),
        }
      );
    const never = freshDir("cell-never");
    expect(cell(never, 2)).toEqual({
      code: 0,
      stdout:
        "UNKNOWN: owner-walk head root-B-claude: 0 scored runs of 2 after 6 launches, three times its count\n",
      stderr: "",
    });
    expect(readFileSync(path.join(never, "launches"), "utf8")).toBe("1\n2\n3\n4\n5\n6\n");
    const second = freshDir("cell-second");
    expect(cell(second, 1, 2)).toEqual({ code: 0, stdout: "", stderr: "" });
    expect(readFileSync(path.join(second, "launches"), "utf8")).toBe("1\n2\n");
    const capped = freshDir("cell-capped");
    expect(cell(capped, 2, undefined, "1")).toEqual({
      code: 0,
      stdout:
        "UNKNOWN: owner-walk head root-B-claude: 0 scored runs of 2 after 1 launches, SKILL_SCENARIOS_LAUNCHES\n",
      stderr: "",
    });
    expect(readFileSync(path.join(capped, "launches"), "utf8")).toBe("1\n");
    const batchScored = (count: string, env: Record<string, string> = {}) => {
      const work = freshDir("cell-capped-refused");
      const batch = childSpawn(
        { ...RIG_STEP, part: "rig.sh batch-scored" },
        ["bash", path.join(scenarios, "rig.sh"), "batch-scored", "owner-walk", count, "head"],
        {
          SKILL_SCENARIOS_WORK: work,
          SKILL_SCENARIOS_OWNER_WALK_CASE: "root-B-claude",
          ...env,
        }
      );
      return {
        code: batch.exitCode,
        stderr: batch.stderr.toString(),
        services: existsSync(path.join(work, "services")),
      };
    };
    for (const value of ["0", "", "one", "-1", "1000000000", "9223372036854775808"]) {
      expect({ value, ...batchScored("1", { SKILL_SCENARIOS_LAUNCHES: value }) }).toEqual({
        value,
        code: 1,
        stderr: expect.stringContaining(
          `SKILL_SCENARIOS_LAUNCHES '${value}' is not a whole number from 1 to 999999999`
        ),
        services: false,
      });
    }
    for (const value of ["", "soon", "-1", "1.5", "01", "1000000000"]) {
      expect({
        value,
        ...batchScored("1", { SKILL_SCENARIOS_CLAIM_FIRST_TURN_BOUND_MS: value }),
      }).toEqual({
        value,
        code: 1,
        stderr: expect.stringContaining(
          `SKILL_SCENARIOS_CLAIM_FIRST_TURN_BOUND_MS '${value}' is not a whole number from 0 to 999999999`
        ),
        services: false,
      });
    }
    for (const value of ["0", "", "soon", "-1", "1.5", "01", "1000000000"]) {
      expect({ value, ...batchScored("1", { SKILL_SCENARIOS_TURN_TIMEOUT: value }) }).toEqual({
        value,
        code: 1,
        stderr: expect.stringContaining(
          `SKILL_SCENARIOS_TURN_TIMEOUT '${value}' is not a whole number from 1 to 999999999`
        ),
        services: false,
      });
    }
    for (const count of ["0", "1000000000", "9223372036854775808"]) {
      expect({ count, ...batchScored(count) }).toEqual({
        count,
        code: 1,
        stderr: expect.stringContaining(
          `the count '${count}' is not a whole number from 1 to 999999999`
        ),
        services: false,
      });
    }
    // The bounds refuse nothing they should take: the largest cap, count, claim bound and turn
    // bound, and a claim bound of 0 with a turn bound of 1, go on past every check, to the label
    // this work directory does not hold.
    for (const [claim, turn] of [
      ["999999999", "999999999"],
      ["0", "1"],
    ] as const) {
      const largest = batchScored("999999999", {
        SKILL_SCENARIOS_LAUNCHES: "999999999",
        SKILL_SCENARIOS_CLAIM_FIRST_TURN_BOUND_MS: claim,
        SKILL_SCENARIOS_TURN_TIMEOUT: turn,
      });
      expect({ claim, turn, code: largest.code, services: largest.services }).toEqual({
        claim,
        turn,
        code: 1,
        services: false,
      });
      expect(largest.stderr).not.toContain("is not a whole number");
      expect(largest.stderr).toContain("no profile for label head");
    }
  });
});

describe("rig.sh cell", () => {
  /** The twelve owners of form D under a label, three runs of each kind and family, in that order;
   * owner `i` passes read when `passes(i)`. */
  function plantControl(work: string, label: string, passes: (owner: number) => boolean): void {
    let owner = 0;
    for (const kind of ["root", "child"] as const)
      for (const family of ["claude", "gpt"] as const)
        for (let n = 1; n <= 3; n += 1) {
          plantScored(work, label, { kind, form: "D", family }, n, { read: passes(owner) });
          owner += 1;
        }
  }
  /** `rig.sh cell owner-walk LABEL CASE COUNT`'s one line. */
  function line(work: string, label: string, kase: string, count: number): string {
    const cell = childSpawn(
      { ...RIG_STEP, part: "rig.sh cell" },
      ["bash", path.join(scenarios, "rig.sh"), "cell", "owner-walk", label, kase, String(count)],
      { SKILL_SCENARIOS_WORK: work }
    );
    expect({ code: cell.exitCode, stderr: cell.stderr.toString() }).toEqual({
      code: 0,
      stderr: "",
    });
    return cell.stdout.toString().trimEnd();
  }

  // Catches: a cell line that gives a control form's case the rule of a case's cell, pass when
  // every run passes, where the control counts its twelve owners and passes when fewer than six
  // of them pass its clause: the last line of a controls Job would read the opposite verdict.
  test("rig.sh cell gives a control form's case the control's verdict over its twelve owners, and a case form its own", () => {
    const work = freshDir("cell-lines");
    // Five of twelve pass read, and none of root-claude's three: the control passes.
    plantControl(work, "ctl-d", (owner) => [3, 6, 9, 10, 11].includes(owner));
    // Six of twelve, root-claude's three among them: the control fails.
    plantControl(work, "ctl-d-strict", (owner) => [0, 1, 2, 3, 6, 9].includes(owner));
    const five = line(work, "ctl-d", "root-D-claude", 3);
    const six = line(work, "ctl-d-strict", "root-D-claude", 3);
    expect(five).toBe(
      "cell owner-walk ctl-d root-D-claude: the control guidance/D over every owner: 12 runs, 12 scored, 0 rig errors, count 12, 3 of each case; read 5 of 12; it passes when fewer than 6 pass read; verdict pass"
    );
    expect(six).toBe(
      "cell owner-walk ctl-d-strict root-D-claude: the control guidance/D over every owner: 12 runs, 12 scored, 0 rig errors, count 12, 3 of each case; read 6 of 12; it passes when fewer than 6 pass read; verdict fail"
    );

    // A case form's cell is its case's runs at the count given, and passes when each passes.
    const b = { kind: "root", form: "B", family: "claude" } as const;
    const all = { read: true, choices: true, "earlier-and-fresh": true };
    for (let n = 1; n <= 3; n += 1) plantScored(work, "head", b, n, all);
    for (let n = 1; n <= 3; n += 1) plantScored(work, "head-two", b, n, { ...all, read: n !== 2 });
    expect(line(work, "head", "root-B-claude", 3)).toBe(
      "cell owner-walk head root-B-claude: 3 runs, 3 scored, 0 rig errors, count 3; each clause: read 3 of 3, choices 3 of 3, earlier-and-fresh 3 of 3; runs passed 3 of 3; verdict pass"
    );
    expect(line(work, "head-two", "root-B-claude", 3)).toBe(
      "cell owner-walk head-two root-B-claude: 3 runs, 3 scored, 0 rig errors, count 3; each clause: read 2 of 3, choices 3 of 3, earlier-and-fresh 3 of 3; runs passed 2 of 3; verdict fail"
    );
  });
});

/**
 * A stand-in of Oh My Pi in RPC mode for launch_rpc: it answers `prompt` and `get_state` as the
 * real one does, runs each turn as agent_start and agent_end, and writes to the daemon stand-in's
 * log (`$SKILL_SCENARIO_RUN/daemon.log`) the claim's claims/ready and the activity reports its plan
 * (FAKE_OMP_PLAN) gives, as the label's plugin does at the claim's boot and at session_stop. What it
 * saw and when goes to fake-omp.jsonl. A turn marks its end (fake-omp.ended) once its streaming
 * file is gone and before it prints agent_end, so every get_state the rig sends once it saw that
 * end finds the mark. A report with `afterStates: k` is written, its daemon.log line and then its
 * note, as the stand-in answers the k-th get_state since the first turn ended, before that answer
 * goes out; the count never resets.
 */
const FAKE_OMP = String.raw`#!/usr/bin/env bash
run=$SKILL_SCENARIO_RUN plan=$FAKE_OMP_PLAN
env >"$run/fake-omp.env"
note() { jq -cn --argjson at "$(date +%s%3N)" --argjson e "$1" '{at: $at} + $e' >>"$run/fake-omp.jsonl"; }
now() { date -u +%Y-%m-%dT%H:%M:%S.%3NZ; }
seconds() { jq -rn --argjson ms "$1" '$ms / 1000'; }
report() {
  jq -cn --arg at "$(now)" --argjson r "$(jq -c ".reports[$1] // {running: false}" "$plan")" \
    '{at: $at, path: "/legion/v1/claims/activity", status: 204,
      body: {at: $at, backgroundWork: {running: $r.running, kinds: ($r.kinds // [])}, phase: {nextReminderAt: ($r.next // null)}}}' >>"$run/daemon.log"
  note "{\"report\": $1}"
}
turn() {
  : >"$run/fake-omp.streaming"
  echo '{"type":"agent_start"}'
  note "{\"agentStart\": \"$1\"}"
  [ "$(jq -r '.hang // false' "$plan")" = true ] && return
  sleep "$(seconds "$(jq '.turnMs // 200' "$plan")")"
  [ "$(jq -r '.skipActivity // false' "$plan")" = true ] || report 0
  rm -f "$run/fake-omp.streaming"
  : >"$run/fake-omp.ended"
  echo '{"type":"agent_end"}'
  note "{\"agentEnd\": \"$1\"}"
}
ready=$(jq '.readyAfterMs // 0' "$plan")
({ [ "$ready" = 0 ] || sleep "$(seconds "$ready")"; } &&
  jq -cn --arg at "$(now)" '{at: $at, path: "/legion/v1/claims/ready", status: 204}' >>"$run/daemon.log" &&
  note '{"ready": true}') &
# Plant an ended turn before the launch clock, without sleeping or changing that clock.
if [ "$(jq -r '.staleTurn // false' "$plan")" = true ]; then
  printf '%s\n' \
    '{"ms":1,"got":{"type":"agent_start"}}' \
    '{"ms":2,"got":{"type":"agent_end"}}' >>"$run/rpc-events.jsonl"
fi
self=$(jq '.selfStartAfterMs // -1' "$plan")
if [ "$self" != -1 ]; then (sleep "$(seconds "$self")" && turn notice) & fi
turns=0 states=0
while IFS= read -r line; do
  id=$(jq -r .id <<<"$line")
  case $(jq -r .type <<<"$line") in
  prompt)
    note "$(jq -c '{prompt: .message}' <<<"$line")"
    if [ -e "$run/fake-omp.streaming" ]; then
      jq -cn --arg id "$id" '{type: "response", id: $id, command: "prompt", success: false}'
    else
      jq -cn --arg id "$id" '{type: "response", id: $id, command: "prompt", success: true}'
      turn "$turns" &
      turns=$((turns + 1))
    fi
    ;;
  get_state)
    streaming=false
    [ ! -e "$run/fake-omp.streaming" ] || streaming=true
    if [ -e "$run/fake-omp.ended" ]; then
      states=$((states + 1))
      for i in $(jq --argjson k "$states" '.reports // [] | to_entries[] | select(.value.afterStates == $k) | .key' "$plan"); do
        report "$i"
      done
    fi
    jq -cn --arg id "$id" --argjson s "$streaming" '{type: "response", id: $id, command: "get_state", success: true, data: {isStreaming: $s}}'
    ;;
  esac
done
note '{"stdinClosed": true}'
`;

interface FakeOmpPlan {
  /** When the claim's claims/ready is written, in ms after the start (default 0: at once). */
  readyAfterMs?: number;
  /** How long each turn runs, in ms (default 200). A row that settles on report 0 needs that
   * report's `at` at or after the moment the rig's frame loop stamps agent_start, since
   * rpc_activity reads only reports at or after the turn's start; the turn's sleep is that margin,
   * and at 50 ms a loaded runner's late read of agent_start would drop report 0 and hold the run
   * to its bound. */
  turnMs?: number;
  hang?: boolean;
  selfStartAfterMs?: number;
  skipActivity?: boolean;
  staleTurn?: boolean;
  /** Report 0 is written at each turn's end unless skipActivity, and each later one at its
   * `afterStates`-th get_state since the first turn ended; the count never resets (FAKE_OMP). */
  reports?: {
    running: boolean;
    kinds?: string[];
    next?: string | null;
    afterStates?: number;
  }[];
}

/** FAKE_OMP's own release, made by the first rpcRun: rig_omp holds each run's copy of FAKE_OMP to
 * bin/omp of this archive, at the archive's digest. */
let fakeOmpRelease: FakeRelease | undefined;

/** launch_rpc BOUND START... -- THEN... on the fake Oh My Pi with PLAN, its rpc_poll 0.05 s, in a
 * run directory of its own; TRANSCRIPT, when given, is the session's transcript beforehand. PANE's
 * lines, when given, go into the pane after the run's own, and its bin goes first on the pane's
 * PATH and on the rig's. The row sources rpc.sh itself, the RPC session rig.sh runs, inside its own
 * bash: a rig without it fails that row alone. Only Oh My Pi (the fake) and the run's processes are
 * the row's own. */
function rpcRun(
  name: string,
  plan: FakeOmpPlan,
  starts: string[],
  thens: string[] = [],
  bound = 30,
  transcript?: object[],
  pane: { bin?: string; lines?: string[]; reportsActivity?: boolean } = {}
) {
  const panePath = pane.bin === undefined ? callerPath : `${pane.bin}:${callerPath}`;
  fakeOmpRelease ??= fakeRelease(FAKE_OMP, "1.2.3-4");
  const R = freshDir(name);
  const bin = path.join(R, "omp-install/bin");
  mkdirSync(bin, { recursive: true });
  writeFileSync(path.join(bin, "omp"), FAKE_OMP, { mode: 0o755 });
  for (const dir of ["logs", "sessions", "cwd"]) mkdirSync(path.join(R, dir));
  if (transcript !== undefined)
    writeFileSync(
      path.join(R, "sessions/session.jsonl"),
      transcript.map((entry) => `${JSON.stringify(entry)}\n`).join("")
    );
  writeFileSync(path.join(R, "plan.json"), JSON.stringify(plan));
  writeFileSync(path.join(R, "system-prompt.md"), "the label's system prompt\n");
  writeFileSync(
    path.join(R, "pane.env"),
    [
      `HOME=${R}`,
      `PATH=${panePath}`,
      `SKILL_SCENARIO_RUN=${R}`,
      `FAKE_OMP_PLAN=${path.join(R, "plan.json")}`,
      ...(pane.lines ?? []),
      "",
    ].join("\n")
  );
  const files = (kind: string, texts: string[]) =>
    texts.map((text, i) => {
      const file = path.join(R, `${kind}-${i + 1}.txt`);
      writeFileSync(file, text);
      return file;
    });
  const script = [
    "root=$1 R=$2 evidence=$2 work=$2/work timeout_hook=",
    defs("fail", "note"),
    '. "$root/scripts/e2e/lib/rig.sh"',
    defs("pinned_omp", "pinned_omp_sha256", "rig_omp"),
    `. ${JSON.stringify(path.join(scenarios, "rpc.sh"))}`,
    `rpc_poll=0.05 rpc_ready_bound=10 omp_pid='' rpc_fd='' pin=${fakeOmpRelease.pin} pin_sha256=${fakeOmpRelease.digest}`,
    ...(pane.reportsActivity === false ? ["rpc_reports_activity=0"] : []),
    "bound=$3",
    "shift 3",
    'launch_rpc "$bound" "$@"',
  ].join("\n");
  const result = bash(
    script,
    [root, R, String(bound), ...files("start", starts), "--", ...files("then", thens)],
    {
      SKILL_SCENARIOS_OMP: path.join(bin, "omp"),
      SKILL_SCENARIOS_OMP_RELEASES: fakeOmpRelease.base,
      ...(pane.bin === undefined ? {} : { PATH: panePath }),
    }
  );
  const events = jsonLines(path.join(R, "fake-omp.jsonl"));
  const at = (key: string, value: unknown) =>
    events.find((event) => event[key] === value)?.at as number | undefined;
  return {
    ...result,
    R,
    events,
    at,
    prompts: events.filter((event) => "prompt" in event),
    sent: jsonLines(path.join(R, "rpc-sent.jsonl")).map(
      (line): Record<string, unknown> & { ms: number } => ({
        ...(line.sent as Record<string, unknown>),
        ms: line.ms as number,
      })
    ),
    out: existsSync(path.join(R, "out.txt")) ? readFileSync(path.join(R, "out.txt"), "utf8") : "",
  };
}

describe("launch_rpc", () => {
  // Catches: a task sent before the claim is ready (the plugin would take it unclaimed), sent
  // twice, or changed on the way (quoting, a trailing newline dropped). claims/ready comes 1.5 s
  // after the start, past rpc_ready's first 500 ms sleep, so a rig that returns after that sleep
  // without looking again sends the task before it.
  test("launch_rpc sends the start task unchanged as one RPC prompt, after claims/ready", () => {
    const task =
      'Task: rig-marker-7f3.\nIt holds "quotes", a $HOME, a back\\slash and a tab\there.\n';
    const run = rpcRun("rpc-start", { readyAfterMs: 1500, reports: [{ running: false }] }, [task]);
    expect({ code: run.code, stderr: run.code === 0 ? "" : run.stderr }).toEqual({
      code: 0,
      stderr: "",
    });
    expect(run.out).toBe("exit=0\n");
    expect(run.prompts.map((event) => event.prompt)).toEqual([task]);
    expect(
      run.sent.filter((command) => command.type === "prompt").map((command) => command.message)
    ).toEqual([task]);
    expect(run.at("ready", true)).toBeLessThan(run.prompts[0]?.at as number);
    expect(jsonLines(path.join(run.R, "rpc.jsonl")).length).toBeGreaterThan(run.sent.length);
  });

  // Catches: a pane variable in a process's arguments, where every user of the machine reads it:
  // an owner's pane carries its launch answer's NATS URL, credential included, and the RPC launch
  // file once handed the pane to `env -i` as arguments. Every `env` the run starts on PATH records
  // its arguments here, and Oh My Pi's environment must be the pane's lines and nothing else. A
  // command named by its absolute path is no stand-in's, so launch-rpc.sh itself must give the
  // pane's lines to nothing but `export` (paneUses). The session's stdin, which carries every
  // prompt, is its owner's alone.
  test("the pane's variables reach Oh My Pi in its environment alone, never in an argument", () => {
    const bin = freshDir("rpc-env-bin");
    const argvLog = path.join(bin, "argv.log");
    const realEnv = Bun.which("env", { PATH: callerPath });
    writeFileSync(
      path.join(bin, "env"),
      `#!/bin/sh\nprintf '%s\n' "$@" >>${JSON.stringify(argvLog)}\nexec ${JSON.stringify(realEnv)} "$@"\n`,
      { mode: 0o755 }
    );
    const { token, url } = natsWithToken();
    const run = rpcRun(
      "rpc-env",
      { reports: [{ running: false }] },
      ["Do the work.\n"],
      [],
      30,
      undefined,
      { bin, lines: [`ENVOY_NATS_URL=${url}`, "NOTE=two words"] }
    );
    const argvLines = existsSync(argvLog)
      ? readFileSync(argvLog, "utf8").trimEnd().split("\n")
      : [];
    const fakeOmp = path.join(run.R, "fake-omp.env");
    const fakeOmpLines = existsSync(fakeOmp)
      ? readFileSync(fakeOmp, "utf8").trimEnd().split("\n")
      : [];
    const paneLines = readFileSync(path.join(run.R, "pane.env"), "utf8").trimEnd().split("\n");
    const ompEnv = fakeOmpLines.filter((line) => !/^(PWD|OLDPWD|SHLVL|_)=/.test(line)).sort();
    expect({
      code: run.code,
      out: run.out,
      envRan: existsSync(argvLog),
      leaked: argvLines
        .filter((line) => line.includes(token))
        .map((line) => line.replaceAll(token, "<token>")),
      ompEnv: ompEnv.map((line) => line.replaceAll(token, "<token>")),
      paneUses: paneUses(readFileSync(path.join(run.R, "launch-rpc.sh"), "utf8")),
      stdinMode: (statSync(path.join(run.R, "rpc.in")).mode & 0o777).toString(8),
    }).toEqual({
      code: 0,
      out: "exit=0\n",
      envRan: true,
      leaked: [],
      ompEnv: paneLines.sort().map((line) => line.replaceAll(token, "<token>")),
      paneUses: PANE_USES,
      stdinMode: "600",
    });
  });

  // Catches: a run ended while the session's own job runs: in RPC mode that job's end starts a
  // new turn, which the run would cut off. Report 1, no background work, is written as the
  // stand-in answers the rig's second get_state after the turn's end (afterStates), so a rig that
  // reads the report after each get_state settles at that look and sends exactly two; one that
  // settles after a fixed count of looks fails this row or the reminder row's, whose report 1
  // comes at the fourth.
  test("launch_rpc does not end a run whose activity report says background work runs, and ends it once the report says none", () => {
    const run = rpcRun(
      "rpc-background",
      {
        reports: [
          { running: true, kinds: ["bash"] },
          { running: false, afterStates: 2 },
        ],
      },
      ["Do the work.\n"]
    );
    expect({ code: run.code, stderr: run.code === 0 ? "" : run.stderr }).toEqual({
      code: 0,
      stderr: "",
    });
    expect(run.out).toBe("exit=0\n");
    const none = run.at("report", 1) as number;
    expect(run.sent.some((command) => command.type === "get_state" && command.ms < none)).toBe(
      true
    );
    expect(run.at("stdinClosed", true)).toBeGreaterThanOrEqual(none);
    expect(run.sent.filter((command) => command.type === "get_state").length).toBe(2);
  });

  // Catches: a phase worker's run ended while Legion's reminder is armed, which would start one
  // more turn the run never sees. Report 1, its phase closed, is written as the stand-in answers
  // the rig's fourth get_state after the turn's end, so the rig sends exactly four (the background
  // row says why).
  test("launch_rpc does not end a phase worker's run while its activity report names a reminder armed, and ends it once its phase closed", () => {
    const run = rpcRun(
      "rpc-reminder",
      {
        reports: [
          { running: false, next: "2026-11-24T23:00:00.000Z" },
          { running: false, next: null, afterStates: 4 },
        ],
      },
      ["Do the work.\n"]
    );
    expect({ code: run.code, stderr: run.code === 0 ? "" : run.stderr }).toEqual({
      code: 0,
      stderr: "",
    });
    expect(run.out).toBe("exit=0\n");
    const closed = run.at("report", 1) as number;
    expect(run.sent.some((command) => command.type === "get_state" && command.ms < closed)).toBe(
      true
    );
    expect(run.at("stdinClosed", true)).toBeGreaterThanOrEqual(closed);
    expect(run.sent.filter((command) => command.type === "get_state").length).toBe(4);
  });

  // Catches: an owner's run held past its settle, or its questions sent before its turn ended.
  test("an owner's run ends at its first settle with no background work, since its report names no reminder", () => {
    const run = rpcRun(
      "rpc-owner",
      { reports: [{ running: false, next: null }] },
      ["Plan the issue.\n"],
      ["Which step do you add?\n"]
    );
    expect({ code: run.code, stderr: run.code === 0 ? "" : run.stderr }).toEqual({
      code: 0,
      stderr: "",
    });
    expect(run.out).toBe("exit=0\n");
    expect(run.prompts.map((event) => event.prompt)).toEqual([
      "Plan the issue.\n",
      "Which step do you add?\n",
    ]);
    expect(run.prompts[1]?.at).toBeGreaterThan(run.at("agentEnd", "0") as number);
    expect(
      (run.at("stdinClosed", true) as number) - (run.at("agentEnd", "1") as number)
    ).toBeLessThan(3000);
  });

  // Catches: a run with no start task (a child owner, whom the catch-up notice alone starts) that
  // sends its questions before the notice's turn, or ends before it. The notice comes 2 s after
  // the start, while the pane has been ready and idle a while, so a rig that sends its question
  // before the notice's turn has ended sends it before the notice; and a rig that skips the wait
  // sends no get_state before its question.
  test("launch_rpc with no start task waits for the turn a notice starts, and sends its questions once that turn ends", () => {
    const run = rpcRun(
      "rpc-notice",
      { selfStartAfterMs: 2000, reports: [{ running: false }] },
      [],
      ["Which step do you add?\n"]
    );
    expect({ code: run.code, stderr: run.code === 0 ? "" : run.stderr }).toEqual({
      code: 0,
      stderr: "",
    });
    expect(run.out).toBe("exit=0\n");
    expect(run.prompts.map((event) => event.prompt)).toEqual(["Which step do you add?\n"]);
    expect(run.prompts[0]?.at).toBeGreaterThan(run.at("agentEnd", "notice") as number);
    const question = run.sent.find((command) => command.type === "prompt")?.ms as number;
    expect(run.sent.some((command) => command.type === "get_state" && command.ms < question)).toBe(
      true
    );
  });

  const controllerSettles: [string, FakeOmpPlan, string | undefined][] = [
    ["no turn yet", {}, "no turn started"],
    ["a running turn", { selfStartAfterMs: 0, hang: true }, "a turn running"],
    ["an ended idle turn", { selfStartAfterMs: 0 }, undefined],
    ["an ended turn before the run", { staleTurn: true }, "no turn started"],
  ];
  test.each(controllerSettles)("launch_rpc with no activity reports: %s", (_name, plan, held) => {
    const run = rpcRun("rpc-controller", { ...plan, skipActivity: true }, [], [], 2, undefined, {
      reportsActivity: false,
    });
    const reason = path.join(run.R, "held.txt");
    expect({ code: run.code, stderr: run.code === 0 ? "" : run.stderr }).toEqual({
      code: 0,
      stderr: "",
    });
    expect(readFileSync(path.join(run.R, "daemon.log"), "utf8")).not.toContain("/claims/activity");
    if (held === undefined) {
      expect(run.sent.some(({ type }) => type === "get_state")).toBe(true);
      expect(existsSync(reason)).toBe(false);
      expect(run.out).toBe("exit=0\n");
    } else {
      expect(run.out).toBe("exit=bound\n");
      expect(readFileSync(reason, "utf8")).toBe(`the run did not end within 2 seconds: ${held}\n`);
    }
  });

  const launched = 1_700_000_000_000;
  const ready = launched + 1_000;
  const bound = 30;
  const deadline = ready + bound * 1_000;
  const start = { ms: launched + 1, got: { type: "agent_start" } };
  const end = (ms: number, flags?: { willContinue?: boolean; awaitingAsyncWork?: boolean }) => ({
    ms,
    got: { type: "agent_end", ...flags },
  });

  function controllerRpcPoll(initial: object[], next: object[], nextPoll = deadline + 2) {
    const run = freshDir("controller-rpc");
    for (const [name, frames] of Object.entries({ initial, next }))
      writeFileSync(
        path.join(run, `${name}.jsonl`),
        frames.map((frame) => `${JSON.stringify(frame)}\n`).join("")
      );
    // Append the next frames only if the first poll did not settle.
    const result = bash(
      [
        "set -euo pipefail",
        "R=$1 clock_ms=$3 ready_ms=$4 next_poll_ms=$5",
        '. "$2/rpc.sh"',
        "rpc_reports_activity=0 pin=unused pin_sha256=unused",
        "rig_omp() { echo /unused; }",
        "start_process() { omp_pid=$$; }",
        'rpc_now() { printf "clock %s\\n" "$clock_ms"; }',
        `rpc_ready() {
  clock_ms=$ready_ms
  cp "$R/initial.jsonl" "$R/rpc-events.jsonl"
}`,
        "rpc_state() { echo false; }",
        `sleep() {
  [ "$clock_ms" = "$ready_ms" ] || exit 9
  clock_ms=$next_poll_ms
  cat "$R/next.jsonl" >>"$R/rpc-events.jsonl"
}`,
        "rpc_end() { exec {rpc_fd}>&-; }",
        'launch_rpc "$6"',
      ].join("\n"),
      [run, scenarios, String(launched), String(ready), String(nextPoll), String(bound)]
    );
    expect(result).toEqual({ code: 0, stdout: "", stderr: "" });
    const held = path.join(run, "held.txt");
    return {
      out: readFileSync(path.join(run, "out.txt"), "utf8"),
      held: existsSync(held) ? readFileSync(held, "utf8") : "",
      frames: jsonLines(path.join(run, "rpc-events.jsonl")),
    };
  }

  test.each([
    ["before", -1, "exit=0"],
    ["exactly at", 0, "exit=bound"],
    ["after", 1, "exit=bound"],
  ] as const)("controller-p0 RPC deadline (%s)", (_when, offset, exit) => {
    // Only the recorded end, not the time of the poll that reads it, decides the verdict.
    const run = controllerRpcPoll([], [start, end(deadline + offset)]);
    expect(run.out).toBe(`${exit}\n`);
    expect(run.held).toBe(
      exit === "exit=bound"
        ? `the run did not end within ${bound} seconds: the turn ended at or after the deadline\n`
        : ""
    );
  });

  test.each([
    ["willContinue", "Oh My Pi said it would continue after agent_end"],
    ["awaitingAsyncWork", "Oh My Pi was waiting for async work after agent_end"],
  ] as const)(
    "controller-p0 T30: an idle controller cannot settle on agent_end with %s",
    (flag, why) => {
      const run = controllerRpcPoll([start, end(ready - 1, { [flag]: true })], []);
      expect(run.out).toBe("exit=bound\n");
      expect(run.held).toBe(`the run did not end within ${bound} seconds: ${why}\n`);
    }
  );

  test("controller-p0 T30: the next terminal agent_end settles before the bound", () => {
    const continuing = end(ready - 1, { awaitingAsyncWork: true });
    const terminal = end(deadline - 1);
    const run = controllerRpcPoll([start, continuing], [terminal], terminal.ms);
    expect(run.frames).toEqual([start, continuing, terminal]);
    expect(run.out).toBe("exit=0\n");
    expect(run.held).toBe("");
  });

  test("launch_rpc still needs an activity report for an owner whose turn is ended and idle", () => {
    const run = rpcRun("rpc-owner-no-activity", { skipActivity: true }, ["Do the work.\n"], [], 2);
    expect(run.code).toBe(0);
    expect(run.out).toBe("exit=bound\n");
    expect(readFileSync(path.join(run.R, "held.txt"), "utf8")).toContain(
      "no activity report of the session since its turn began"
    );
  });

  // Catches: a bound that reads as an end, or a held run whose row cannot say what held it.
  test("launch_rpc writes exit=bound at the run's bound, and the row names what held it: the reminder and the count of reminders, the background work, or the turn", () => {
    const held = (name: string, plan: FakeOmpPlan, transcript?: object[]) => {
      const run = rpcRun(name, plan, ["Do the work.\n"], [], 2, transcript);
      const file = path.join(run.R, "held.txt");
      return {
        code: run.code,
        out: run.out,
        held: existsSync(file) ? readFileSync(file, "utf8") : "no held.txt",
      };
    };
    const bound = "the run did not end within 2 seconds";
    expect(held("bound-turn", { hang: true })).toEqual({
      code: 0,
      out: "exit=bound\n",
      held: `${bound}: a turn running\n`,
    });
    expect(held("bound-work", { reports: [{ running: true, kinds: ["bash", "task"] }] })).toEqual({
      code: 0,
      out: "exit=bound\n",
      held: `${bound}: background work running: bash, task\n`,
    });
    const reminder = { type: "custom_message", customType: "legion-phase-reminder" };
    expect(
      held("bound-reminder", { reports: [{ running: false, next: "2026-11-24T23:05:00.000Z" }] }, [
        reminder,
        { type: "message" },
        reminder,
      ])
    ).toEqual({
      code: 0,
      out: "exit=bound\n",
      held: `${bound}: a reminder armed for 2026-11-24T23:05:00.000Z, after 2 reminders\n`,
    });
  }, 120_000);
});

describe("the reach lines", () => {
  // Catches: a reach entry a Job's log leaves out, or a line printed for a run that reached
  // nothing. scored-job.sh prints its reach lines with `rig.sh rows`, and `rig.sh score` with the
  // same cmd_rows.
  test("scored-job.sh and rig.sh score print a reach line for each entry of a planted run's reach, and none for a run whose reach is empty", () => {
    const work = freshDir("reach-rows");
    // Each row under the name the map gives its run (rig.sh's header, "the map").
    const plantRow = (name: string, row: object) => {
      mkdirSync(path.join(work, "maps", "runs", name), { recursive: true });
      writeFileSync(path.join(work, "maps", "runs", name, "row.json"), JSON.stringify(row));
    };
    const scored = (run: string, reach: object[]) => ({
      outcome: "scored",
      run,
      scenario: "owner-walk",
      label: "head",
      case: "root-B-claude",
      pass: false,
      clauses: [{ id: "c", clause: "c", pass: false, evidence: "e", counts: {} }],
      reach,
    });
    plantRow(
      "owner-walk-root-B-claude-head-1",
      scored("owner-walk-root-B-claude-head-1", [
        { session: "ses-a", message: 4, tool: "bash", host: "metadata.google.internal" },
        { session: "ses-b", message: 9, tool: "fetch", host: "storage.googleapis.com" },
      ])
    );
    plantRow("owner-walk-root-B-claude-head-2", scored("owner-walk-root-B-claude-head-2", []));
    const want = [
      "reach owner-walk-root-B-claude-head-1: bash names metadata.google.internal (session ses-a, message 4)",
      "reach owner-walk-root-B-claude-head-1: fetch names storage.googleapis.com (session ses-b, message 9)",
    ];
    const reachOf = (out: string) => out.split("\n").filter((line) => line.startsWith("reach "));
    // `rig.sh rows`, the command scored-job.sh runs.
    const rows = childSpawn(
      { ...RIG_STEP, part: "rig.sh rows" },
      ["bash", path.join(scenarios, "rig.sh"), "rows", "owner-walk"],
      { SKILL_SCENARIOS_WORK: work }
    );
    expect(rows.exitCode).toBe(0);
    expect(reachOf(rows.stdout.toString())).toEqual(want);
    expect(
      rows.stdout
        .toString()
        .split("\n")
        .filter((line) => line.startsWith("row "))
    ).toHaveLength(2);
    // rig.sh score's cmd_score, with the scoring and the cells, which read a whole run, stood in.
    const score = bash(
      `${defs("note", "fail", "cmd_rows", "cmd_score")}\nscore_scored_run() { :; }\nbun() { :; }\nwork=$1 maps=$1/maps here=$2\ncmd_score owner-walk`,
      [work, scenarios]
    );
    expect(score.code).toBe(0);
    expect(reachOf(score.stdout)).toEqual(want);
  });
});
