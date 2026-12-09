import { afterAll, beforeAll, describe, expect, setDefaultTimeout, test } from "bun:test";
import {
  constants,
  copyFileSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { dirname, join } from "node:path";
import {
  type AppCredentialSource,
  type AppRole,
  appCredentialSources,
  appLogin,
  DEFAULT_DRAIN_LIMIT_MS,
  firstInstallationToken,
  MAX_DRAIN_LIMIT_MS,
} from "./app-logins";
import {
  appPrivateKey,
  holdsNoKey,
  holdsNoToken,
  release,
  standInGitHub,
  tokenOf,
} from "./stand-in-github-fixtures";

// Each row and hook waits on its own processes' exits and on the stand-in GitHub's answers, and on
// no clock of its own. At Bun's 5 s default, with the run confined to one CPU beside 32 busy loops,
// the file failed in a hook ("a beforeEach/afterEach hook timed out", at 6.68 s); unconfined, at a
// load average near 900 on this box, six of its rows exited 143. The limit below is a hang guard,
// not a budget: with no limit, under the 32 loops, the module and its hooks took 7.47 s and
// 5.72 s before the first row in two runs, and the slowest row without a limit of its own took
// 3.41 s. This is three times the slowest of those, rounded up. It fires only if a child never
// exits or the stand-in never answers. It is set before `standInGitHub` registers its hooks below:
// in Bun 1.4.4 a hook takes the default timeout of the moment it is registered, so a hook
// registered first keeps 5 s.
setDefaultTimeout(30_000);

// lib/app-logins.ts run as the stage proofs run it, against the stand-in GitHub of
// stand-in-github-fixtures.ts, which answers GraphQL's viewer and GET /apps/<slug> under an
// installation token of one of its Apps, and the two App-JWT routes a key-configured App is
// proved through to a request signed with that App's own key; it refuses every other request,
// GET /app among them.
const { url: standIn, seen, verified, dir } = standInGitHub("app-logins-test");
const script = join(import.meta.dir, "app-logins.ts");
// The home every child of this file runs under, so none of them reads the caller's.
const home = join(dir, "home");
// The PATH every child of this file gets: the caller's, behind this Bun's own directory. A child
// shell runs `bun` by name under `home`, where a `bun` that is a mise shim has no version ("bun is
// not a valid shim").
const childPath = `${dirname(process.execPath)}:${process.env.PATH ?? ""}`;

// A GitHub that never answers: a listener of this file's own, held until the file ends, that closes
// every connection it accepts before a byte of an answer (fetch reads ECONNRESET). The port of a
// server stopped before any run, which this was, is free for any process to take, and under
// `bun test --parallel` another file's stand-in GitHub, which accepts these tokens, can take it.
const closed = Bun.listen({
  hostname: "127.0.0.1",
  port: 0,
  socket: {
    open(socket) {
      socket.end();
    },
    data() {},
  },
});
const unreachable = `http://127.0.0.1:${closed.port}/`;
afterAll(() => closed.stop(true));

const releaseIDs = [101, 202, 303, 404];
// The stand-in Apps whose own key a row puts behind a private_key_command.
const keyIDs = [101, 202, 404];
// The home, the releases and the keys this file's children read, staged before the first row:
// `dir` is reserved where `standInGitHub` was called and made by the hook that reservation
// registered, so a run that selects no row of this file stages nothing and leaves nothing behind.
beforeAll(() => {
  mkdirSync(home);
  for (const id of releaseIDs) {
    writeFileSync(join(dir, `release-${id}.json`), release({ sjawhar: tokenOf(id) }));
  }
  for (const id of keyIDs) {
    writeFileSync(join(dir, `key-${id}.pem`), appPrivateKey(id), { mode: 0o600 });
  }
});

let configs = 0;
function config(implement: string, review: string): string {
  const path = join(dir, `legion-${++configs}.yaml`);
  writeFileSync(
    path,
    `project: ACME\ngithub_apps:\n  implement:\n${implement}\n  review:\n${review}\n`
  );
  return path;
}
const app = (id: string, command = `cat ${join(dir, `release-${id}.json`)}`) =>
  `    app_id: "${id}"\n    token_command: ${JSON.stringify(command)}`;
/** The `github_apps` entry of an App proved from its key: its id and a private_key_command that
 * reads that App's PEM out of a file of this test's own, the `cat --` shape
 * lib/github-apps.sh writes under --key-dir. */
const keyApp = (id: string, command = `cat -- ${join(dir, `key-${id}.pem`)}`) =>
  `    app_id: "${id}"\n    private_key_command: ${JSON.stringify(command)}`;

// The run is asynchronous: the stand-in GitHub answers from this test's own event loop. The child
// gets PATH, a home of the test's own and `env`, never the caller's whole environment. The helper
// is given stdin, so a token command that inherited it would read `stdin-leak` where the
// closed-stdin case expects nothing.
async function run(path: string, env: Record<string, string> = {}, api = standIn) {
  const child = Bun.spawn([process.execPath, script, path, api], {
    env: { PATH: childPath, HOME: home, ...env },
    stdin: new Blob(["stdin-leak"]),
    stdout: "pipe",
    stderr: "pipe",
  });
  const [stdout, stderr, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  return { code, stdout: stdout.trim(), stderr: stderr.trim() };
}

// read_app_logins as a stage proof calls it: lib/workflow.sh sourced under the stage scripts' shell
// options and check helpers (the lib reads repo as it is sourced), with the config as
// $work/github-apps.yaml, the file write_github_apps writes, then `then`. The one seam is bun,
// which is handed `api` after the helper's own arguments, the GitHub API URL the helper takes.
async function readAppLogins(path: string, then: string, api = standIn) {
  const work = mkdtempSync(join(dir, "work."));
  copyFileSync(path, join(work, "github-apps.yaml"));
  const shell = `set -Eeuo pipefail
check=boot repo=sjawhar/legion-smoke
note() { printf '   %s\\n' "$*"; }
fail() { printf 'FAIL %s: %s\\n' "$check" "$*" >&2; exit 1; }
bun() { command bun "$@" "$API"; }
. "$LIB"
read_app_logins
${then}`;
  const child = Bun.spawn(["bash", "-c", shell], {
    env: {
      PATH: process.env.PATH ?? "",
      HOME: home,
      LIB: join(import.meta.dir, "workflow.sh"),
      work,
      API: api,
    },
    stdout: "pipe",
    stderr: "pipe",
  });
  const [stdout, stderr, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  return { code, stdout: stdout.trimEnd(), stderr: stderr.trim() };
}

// A failure names the App it could not read by its role and app id, on one line of stderr.
const namesApp = (role: string, id: string) => new RegExp(`\\b${role} App\\b.*\\bapp_id ${id}\\b`);

/** How a recorded process ended: the pid file was never written, what it held was no pid to
 * signal, the kernel refused the signal because the process had gone, or the signal ended a
 * process that was still running. */
type ProcessEnding = "no pid file" | "unusable pid" | "already gone" | "killed";

/** Ends the process whose pid the file holds, and answers which of those four endings it came
 * to. */
function endRecordedProcess(pidFile: string): ProcessEnding {
  if (!existsSync(pidFile)) return "no pid file";
  const pid = Number.parseInt(readFileSync(pidFile, "utf8").trim(), 10);
  rmSync(pidFile, { force: true });
  if (!Number.isInteger(pid) || pid <= 1) return "unusable pid";
  try {
    process.kill(pid, "SIGKILL");
    return "killed";
  } catch {
    return "already gone";
  }
}

/**
 * Runs `body` against a pid file of its own, `name` under `dir`, ends whatever process that file
 * names once `body` is over, and asserts that the ending was `killed`, the one of the four that
 * means a running process was ended here. A command that escapes its caller's session outlives
 * the run that started it, so a row that starts one has it write down the pid it ends up with
 * and ends it here; a descendant that ended before the run did would leave the row proving
 * nothing, and the assertion prints the ending it came to instead.
 *
 * A descendant that writes must ignore `SIGPIPE`. Its output goes into the socket whose only
 * reader is the helper, and the row waits for the helper to exit, so on a stock kernel the next
 * write after that exit ends the writer and `endRecordedProcess` answers `already gone`. The
 * writing row below carries the measurement.
 */
async function withEscapedDescendant(
  name: string,
  body: (pidFile: string) => Promise<void>
): Promise<void> {
  const pidFile = join(dir, name);
  let ending: ProcessEnding | undefined;
  try {
    await body(pidFile);
  } finally {
    ending = endRecordedProcess(pidFile);
  }
  expect(ending).toBe("killed");
}

describe("app-logins.ts", () => {
  // The token command the two rows below both run, and the failure line the helper ends on when
  // it fails: its whole stderr is quoted there, so that line is about a megabyte long, written
  // in one go before the exit.
  const noisy = "printf '%01000000d' 0 >&2; printf 'END-OF-STDERR\\n' >&2; exit 3";
  const failure = `app-logins: the implement App (app_id 101): github_apps.implement.token_command failed (exit 3): ${"0".repeat(1_000_000)}END-OF-STDERR`;
  /** Asserts that the last line of `printed` is the whole of that failure, by length and by both
   * ends: a mismatch between two megabyte-long lines prints no diff anyone can read. */
  const expectFailureLine = (printed: string) => {
    const last = printed.trimEnd().split("\n").at(-1) ?? "";
    expect(last.length).toBe(failure.length);
    expect(last.slice(0, 120)).toBe(failure.slice(0, 120));
    expect(last.slice(-40)).toBe(failure.slice(-40));
  };
  /** What one shell group prints when its own stdout and stderr meet a reader that sleeps
   * `stall` seconds before it reads a byte: `body`'s output, in the order the group wrote it. The
   * group gets PATH and a home of the test's own, as every other child of this file does. */
  const behindReader = async (body: string, stall: number) => {
    const shell = `{\n${body}\n} 2>&1 | { sleep ${stall}; cat; }`;
    const child = Bun.spawn(["bash", "-c", shell], {
      env: { PATH: process.env.PATH ?? "", HOME: home },
      stdout: "pipe",
      stderr: "pipe",
    });
    const [printed] = await Promise.all([new Response(child.stdout).text(), child.exited]);
    return printed;
  };

  test("prints each App's bot login from GraphQL's viewer, proved by GET /apps/<slug> under its own token", async () => {
    seen.length = 0;
    const { code, stdout, stderr } = await run(config(app("101"), app("202")));
    expect(stderr).toBe("");
    expect(code).toBe(0);
    expect(JSON.parse(stdout)).toEqual({
      implement: "example-implement[bot]",
      review: "example-review[bot]",
    });
    // No JWT route is asked: the proof holds no key.
    expect(seen).toEqual([
      "POST /graphql",
      "GET /apps/example-implement",
      "POST /graphql",
      "GET /apps/example-review",
    ]);
    holdsNoToken(stdout);
  });

  test("an App whose id is not the configured one is refused, naming both ids and no token", async () => {
    const { code, stdout, stderr } = await run(config(app("101"), app("404")));
    expect(code).toBe(1);
    expect(stdout).toBe("");
    expect(stderr).toMatch(namesApp("review", "404"));
    expect(stderr).toContain("answered App id 405, want 404");
    holdsNoToken(stderr);
  });

  test("an App without its role's write permission is refused, the two Apps swapped whole too", async () => {
    const { code, stdout, stderr } = await run(
      config(app("202", `cat ${join(dir, "release-202.json")}`), app("101"))
    );
    expect(code).toBe(1);
    expect(stdout).toBe("");
    // The implement role on the review App passes (contents: write); the review role on the
    // implement App does not.
    expect(stderr).toMatch(namesApp("review", "101"));
    expect(stderr).toContain('answered permissions.checks "read", want write');
    holdsNoToken(stderr);
  });

  test("a token command that fails is named by its field, exit code and stderr, its stdout never quoted", async () => {
    const { code, stderr } = await run(
      config(app("101", `echo ${tokenOf(101)}; echo grant denied >&2; exit 3`), app("202"))
    );
    expect(code).toBe(1);
    // The stderr reaches the operator as it is written, then again in the failure.
    expect(stderr).toBe(
      "grant denied\napp-logins: the implement App (app_id 101): github_apps.implement.token_command failed (exit 3): grant denied"
    );
    holdsNoToken(stderr);
  });

  test("a token command runs as the daemon runs it: no NATS seed, stdin closed, owner and read-only set empty, and no inherited LEGION_GITHUB_ value", async () => {
    // An unset variable prints `unset`, so a set-empty owner and read-only flag each print
    // nothing. The third name is any name under the LEGION_GITHUB_ prefix that no mint sets: the
    // runner drops what it inherited there, as the daemon does, so a command never reads a
    // narrowing value no mint gave it. The name this change deleted is one such name, and it is
    // written nowhere in this tree (INFRA-2543 R7), which is why this row writes another.
    const probe =
      // biome-ignore lint/suspicious/noTemplateCurlyInString: a shell parameter expansion, not a template
      'printf "%s|%s|%s|%s|%s|%s|%s" "$NATS_NKEY_SEED" "$NATS_DAEMON_NKEY_SEED" "$NATS_NKEY_SEED_FILE" "${LEGION_GITHUB_OWNER-unset}" "${LEGION_GITHUB_READ_ONLY-unset}" "${LEGION_GITHUB_INHERITED-unset}" "$(cat)" >&2; exit 4';
    const { code, stderr } = await run(config(app("101", probe), app("202")), {
      NATS_NKEY_SEED: "pane-seed",
      NATS_DAEMON_NKEY_SEED: "daemon-seed",
      NATS_NKEY_SEED_FILE: "/seed-file",
      LEGION_GITHUB_OWNER: "leaked-owner",
      LEGION_GITHUB_READ_ONLY: "1",
      LEGION_GITHUB_INHERITED: "leaked-owner/leaked-repo",
    });
    expect(code).toBe(1);
    expect(stderr).toBe(
      "||/seed-file|||unset|app-logins: the implement App (app_id 101): github_apps.implement.token_command failed (exit 4): ||/seed-file|||unset|"
    );
  });

  test("a token command's stderr reaches the operator on success too", async () => {
    const pending = `printf 'request req-42 pending\\n' >&2; cat ${join(dir, "release-101.json")}`;
    const { code, stdout, stderr } = await run(config(app("101", pending), app("202")));
    expect(code).toBe(0);
    expect(stderr).toBe("request req-42 pending");
    expect(JSON.parse(stdout).implement).toBe("example-implement[bot]");
  });

  test("a token command whose newline-delimited stderr exceeds the cap is killed", async () => {
    const overCap =
      "i=0; while [ \"$i\" -lt 257 ]; do printf '%04095d\\n' 0 >&2; i=$((i + 1)); done; exit 3";
    const { code, stderr } = await run(config(app("101", overCap), app("202")));
    expect(code).toBe(1);
    expect(stderr.slice(-1000)).toContain("wrote more than 1048576 bytes to stderr");
  });

  // An exit that does not wait for that megabyte-long write discards most of it, and the caller
  // is left with the command's noise and no reason for the run's failure.
  test("the failure a token command's stderr is quoted in reaches the caller whole, and last", async () => {
    const { code, stderr } = await run(config(app("101", noisy), app("202")));
    expect(code).toBe(1);
    expectFailureLine(stderr);
  });

  // The relay write sits inside the `for await` over the child's stderr, so an `EPIPE` it let out
  // would reject that loop's promise, leave runTokenCommand through its `Promise.all`, and reach
  // the `catch` that writes its diagnosis to the same dead descriptor and throws again: a caller
  // that stopped reading stderr would get a stack trace and the wrong exit code where the helper
  // promises the logins and exit 0, and lib/github-apps.sh's check_github_apps reads both. What
  // the row guards is the writer: no `EPIPE` may leave it.
  test("a caller that stopped reading stderr still gets the logins and exit 0", async () => {
    const relayed = `printf 'relayed\\n' >&2; cat ${join(dir, "release-101.json")}`;
    const child = Bun.spawn(["bun", script, config(app("101", relayed), app("202")), standIn], {
      env: { PATH: process.env.PATH ?? "", HOME: home },
      stdout: "pipe",
      stderr: "pipe",
    });
    // The read end is closed before the child has finished starting, let alone written: every
    // write the helper makes to fd 2 from here on meets a reader that is gone.
    await child.stderr.cancel();
    const [stdout, code] = await Promise.all([new Response(child.stdout).text(), child.exited]);
    expect(code).toBe(0);
    expect(JSON.parse(stdout).implement).toBe("example-implement[bot]");
  });

  // A stage proof runs many bun commands in one shell group, and bun leaves `O_NONBLOCK` set on
  // the pipe that fd 2 names when it exits, so a later writer on that pipe meets `EAGAIN` where
  // a blocking descriptor waits (writeAll's comment in app-logins.ts holds the mechanism and
  // what letting the `EAGAIN` out cost). What this row adds: the megabyte-long failure reaches
  // such a caller whole, rather than ending after 66,381 bytes with a stack in its place.
  test("the failure reaches a caller whose fd 2 an earlier bun left non-blocking, whole", async () => {
    // A bound of its own: the row holds the reader for a second on purpose.
    const path = config(app("101", noisy), app("202"));
    // Only the first bun's stdout is redirected: a `2>/dev/null` on it would flip a descriptor
    // of its own and leave this pipe blocking, and the row would then prove nothing (measured).
    // Both runs share the group, so the flag the first bun leaves is the one the helper writes
    // under, and the printed flags refuse the row when a later bun stops setting them.
    const printed = await behindReader(
      `  bun -e 'process.stderr' >/dev/null
  sed -n 's/^flags:/fd2 flags:/p' /proc/self/fdinfo/2
  bun "${script}" --roles implement "${path}" "${standIn}" >/dev/null`,
      1
    );
    const flags =
      printed.split("\n").find((line) => line.startsWith("fd2 flags:")) ?? "fd2 flags: none";
    const bits = Number.parseInt(flags.slice("fd2 flags:".length).trim(), 8);
    // The `O_NONBLOCK` bit alone, since another flag on the pipe is no business of this row's.
    expect(bits & constants.O_NONBLOCK, flags).toBe(constants.O_NONBLOCK);
    expectFailureLine(printed);
  }, 30_000);

  // The drain rows run the helper at a drain bound of two seconds (APP_LOGINS_DRAIN_MS) in place
  // of its five. A span a row's verdict hangs on is measured against the bound and moves with it;
  // a span that is only a margin keeps its length (the reader's stall stays three seconds past the
  // bound, the descendant's late newline half a second after the exit). The row just below holds
  // the five-second default, which the rows after it no longer run at.
  const drainMs = 2000;
  const drainEnv = { APP_LOGINS_DRAIN_MS: String(drainMs) };

  // A pin of the production default: before the override, every drain row ran at it and failed
  // when it changed, and a change to it is a change of the bound a token command gets.
  test("the drain bound's default is five seconds", () => {
    expect(DEFAULT_DRAIN_LIMIT_MS).toBe(5000);
  });

  test("with no APP_LOGINS_DRAIN_MS the drain bound in effect is five seconds", async () => {
    // The silent escaped descendant of the row below, run with no override: the run ends once five
    // seconds have run and before seven and a half, written as numbers rather than read from the
    // constant, so a run whose bound in effect is not five seconds (1.5 s or 15 s, say) fails here
    // whatever the constant says.
    await withEscapedDescendant("escaped-default.pid", async (pidFile) => {
      const escaped = `setsid sh -c 'echo $$ >${pidFile}; exec sleep 60' >&2 & exit 0`;
      const started = Date.now();
      const { code, stderr } = await run(config(app("101", escaped), app("202")));
      const elapsed = Date.now() - started;
      expect(code).toBe(1);
      expect(stderr).toContain("still held its output open");
      expect(elapsed, `${elapsed} ms`).toBeGreaterThanOrEqual(5_000);
      expect(elapsed, `${elapsed} ms`).toBeLessThan(7_500);
    });
  }, 30_000);

  test("a token command whose escaped descendant holds its output open fails within the drain bound", async () => {
    // The pid the descendant records is the one it ends up with: `sh` prints its own, then
    // becomes the `sleep` through `exec`, so what the row ends is what held the output open for
    // the whole drain.
    await withEscapedDescendant("escaped.pid", async (pidFile) => {
      const escaped = `setsid sh -c 'echo $$ >${pidFile}; exec sleep 60' >&2 & exit 0`;
      const started = Date.now();
      const { code, stderr } = await run(config(app("101", escaped), app("202")), drainEnv);
      expect(code).toBe(1);
      expect(stderr).toContain("still held its output open");
      expect(Date.now() - started).toBeLessThan(30_000);
    });
  }, 30_000);

  // The same shape with a descendant that prints while it holds the pipes open: its output is
  // not the command's progress and must not push the bound out, which the silent row above
  // cannot catch.
  test("a token command whose escaped descendant writes while it holds its output open fails within the drain bound too", async () => {
    // The descendant is a loop, so it cannot become its payload through `exec` as the silent
    // row's does: the `sh` that prints `$$` is the `sh` that then runs the loop, and the pid
    // therefore names the writer itself. Killing it ends the writing and leaves the `sleep` of
    // the iteration it stood in, which holds the inherited stderr for the rest of its half second
    // and then exits. `setsid` puts the loop in a session of its own, so no process group the helper
    // kills reaches it. Its fd 1 and fd 2 are the one socket whose only reader is the helper,
    // and this row waits for the helper's exit, so that reader has always gone before the
    // cleanup kills the loop. That is why the loop ignores `SIGPIPE`: on a stock Linux kernel
    // the next write into a socket whose reader has gone raises it, and its default disposition
    // ends the `sh` the loop runs in, which is what failed this row at random on CI's
    // ubuntu-24.04 runners; under this repository's gVisor sandboxes that write fails with
    // `EPIPE` but raises no `SIGPIPE`, so the loop survives. `trap "" PIPE` makes the two
    // kernels agree (measured both ways: the same loop against a closed reader is ended with
    // exit status 141, 128 + `SIGPIPE`, without it and runs to its end with it). It writes four
    // times in each drain bound, as it wrote five times in the five-second one, and counts its
    // writes rather than looping for ever, so a run that never reaches the cleanup still ends
    // it, as the silent row's `sleep 60` ends itself; thirty seconds is fifteen times the bound
    // it must not push out.
    await withEscapedDescendant("escaped-writing.pid", async (pidFile) => {
      const escaped =
        `setsid sh -c 'trap "" PIPE; echo $$ >${pidFile}; i=0; while [ $i -lt 60 ]; do` +
        " printf x >&2; sleep 0.5; i=$((i + 1)); done' >&2 & exit 3";
      const started = Date.now();
      const { code, stderr } = await run(config(app("101", escaped), app("202")), drainEnv);
      expect(code).toBe(1);
      expect(stderr).toContain("still held its output open");
      expect(Date.now() - started).toBeLessThan(20_000);
    });
  }, 25_000);

  // The drain bound must not count this process's own blocked writes, which the relay's
  // synchronous writer holds for as long as a caller stays behind. Each shape here is one group
  // whose stdout and stderr meet a reader that sleeps five seconds, three past the bound, and
  // whose token command writes one 300,008-byte line, its newline left to a descendant half a
  // second later: the relay issues that line in a single write, far larger than the 64 KiB pipe,
  // and it blocks until the reader wakes. The row checks that each shape still ends on the token
  // command's own verdict: the failing one on its exit 3 and the stderr quoted in it, the
  // succeeding one on the release it printed and its exit 0.
  test("a reader that falls behind still gets the token command's own verdict", async () => {
    // A bound of its own: the row holds a reader for five seconds on purpose.
    const held = "printf 'denied-%0300000d' 0 >&2; (sleep 0.5; printf '\\n' >&2) &";
    const succeeding = join(dir, "behind-succeeding.json");
    // Both shapes at once, so the row costs one stall rather than two.
    const stalled = (command: string, out: string) => {
      const path = config(app("101", command), app("202"));
      return behindReader(
        `  APP_LOGINS_DRAIN_MS=${drainMs} bun "${script}" --roles implement "${path}" "${standIn}" >"${out}"
  echo "exit=$?"`,
        5
      );
    };
    const [bad, good] = await Promise.all([
      stalled(`${held} exit 3`, "/dev/null"),
      stalled(`${held} cat ${join(dir, "release-101.json")}`, succeeding),
    ]);
    expect(bad).toContain("failed (exit 3): denied-");
    expect(bad).not.toContain("still held its output open");
    expect(bad.split("\n")).toContain("exit=1");
    expect(good.split("\n")).toContain("exit=0");
    expect(JSON.parse(readFileSync(succeeding, "utf8")).implement).toBe("example-implement[bot]");
  }, 30_000);

  // The same five-second stall, with a whole 300,002-byte line written before the command
  // exits rather than after it: the relay blocks on that line, the exit is read only once the
  // reader wakes, and the stall has therefore already pushed the exit out. The bound counts the
  // blocked time after the exit alone, so a bound that counted this block too would hand the
  // escaped descendant a second stall to hold the pipes in, and hide its diagnosis for it.
  test("a reader that falls behind before the exit does not buy an escaped descendant a second stall", async () => {
    // A bound of its own: the row holds a reader for five seconds on purpose and then waits out
    // the two the drain gives the descendant.
    // The pid the descendant records is the one it ends up with: `sh` prints its own, then
    // becomes the `sleep` through `exec`.
    await withEscapedDescendant("escaped-before-exit.pid", async (pidFile) => {
      const escaped =
        `printf 'a%0300000d\\n' 0 >&2; sleep 3; setsid sh -c 'echo $$ >${pidFile}; exec sleep 40'` +
        " >&2 & exit 3";
      const path = config(app("101", escaped), app("202"));
      const stallMs = 5000;
      const started = Date.now();
      const printed = await behindReader(
        `  APP_LOGINS_DRAIN_MS=${drainMs} bun "${script}" --roles implement "${path}" "${standIn}" >/dev/null
  echo "exit=$?"`,
        stallMs / 1000
      );
      const elapsed = Date.now() - started;
      expect(printed).toContain("still held its output open");
      expect(printed.split("\n")).toContain("exit=1");
      // The stall the exit waits out plus one bound, 7 s, is the only end the window takes: it
      // refuses an end at the stall itself (5 s, the bound never run), a drain that ran twice its
      // bound (9 s), and the stall counted a second time (12 s), as a bound that gave back every
      // block since the spawn counts it. Half a bound of room on each side.
      expect(elapsed, `${elapsed} ms`).toBeGreaterThan(stallMs + drainMs / 2);
      expect(elapsed, `${elapsed} ms`).toBeLessThan(stallMs + drainMs * 1.5);
    });
  }, 30_000);

  test("a drain bound that is no whole number of milliseconds from 1 to the timer's longest is refused before any App is read", async () => {
    const tooLong = String(MAX_DRAIN_LIMIT_MS + 1);
    // Twenty-five digits: Number() reads it as 1e24, past every whole number a double holds.
    const overLong = "1".repeat(25);
    // The implement App's token command leaves a file when it runs, so the row reads that no
    // credential command ran, as well as that GitHub was asked nothing.
    const ran = join(dir, "drain-refusal-ran");
    const command = `touch ${ran}; cat ${join(dir, "release-101.json")}`;
    for (const value of ["0", "1.5", "-1", "two", "", tooLong, overLong]) {
      seen.length = 0;
      const { code, stdout, stderr } = await run(config(app("101", command), app("202")), {
        APP_LOGINS_DRAIN_MS: value,
      });
      expect(code, value).toBe(2);
      expect(stdout, value).toBe("");
      expect(stderr, value).toBe(
        `app-logins: APP_LOGINS_DRAIN_MS is '${value}', not a whole number of milliseconds from 1 to ${MAX_DRAIN_LIMIT_MS}`
      );
      expect(seen, value).toEqual([]);
      expect(existsSync(ran), value).toBe(false);
    }
    // The same command with a bound it takes does run, so the file above is one the command writes.
    const { code } = await run(config(app("101", command), app("202")), drainEnv);
    expect(code).toBe(0);
    expect(existsSync(ran)).toBe(true);
  });

  test("output that is no release, an expired token, or no installation is refused without quoting it", async () => {
    const cases: [string, string][] = [
      [`echo '{"token":"${tokenOf(101)}"'`, "printed no release"],
      [`echo '${release({ sjawhar: tokenOf(101) }, "2000-01-01T00:00:00Z")}'`, "expired at"],
      [`echo '{"installations":{}}'`, "released no installation"],
    ];
    for (const [command, want] of cases) {
      const { code, stderr } = await run(config(app("101", command), app("202")));
      expect(code).toBe(1);
      expect(stderr).toMatch(namesApp("implement", "101"));
      expect(stderr).toContain(want);
      holdsNoToken(stderr);
    }
  });

  test("the first installation by login is the one read, as the daemon's AppLogin reads it", async () => {
    const two = join(dir, "release-two.json");
    writeFileSync(two, release({ zeta: "ghs_unknown_token", Alpha: tokenOf(101) }));
    const { code, stdout, stderr } = await run(config(app("101", `cat ${two}`), app("202")));
    expect(stderr).toBe("");
    expect(code).toBe(0);
    expect(JSON.parse(stdout).implement).toBe("example-implement[bot]");
  });

  // As the daemon's own reader is proved (internal/appauth,
  // TestTokenModeReleaseKeysAreGitHubLogins): a managed user's login, which ends in
  // `_<shortcode>`, is read like any other, up to GitHub's 39 characters, and so is one that merely
  // opens like a token while holding no token form. What no login can be is refused by the one
  // message that names no key, a token form shorter than a real token among them, which the
  // underscore a login holds would otherwise let through, so no refusal quotes what may be a token.
  test("a release keyed by a managed user's login is read, and a key no login can be is refused without naming it", () => {
    const field = "github_apps.implement.token_command";
    const now = new Date("2026-11-16T12:00:00Z");
    for (const owner of ["mona-cat_octo", "Mona-Cat_Octo", "ghs_acme", "a".repeat(39)]) {
      expect(firstInstallationToken(release({ [owner]: tokenOf(101) }), field, now), owner).toBe(
        tokenOf(101)
      );
    }
    for (const owner of [
      "a.b",
      "a/b",
      "-acme",
      "_acme",
      "a".repeat(40),
      "",
      "ghs_0123456789abcdef",
      "github_pat_0123456789abcdef",
    ]) {
      let refusal = "";
      try {
        firstInstallationToken(release({ [owner]: tokenOf(101) }), field, now);
      } catch (error) {
        refusal = (error as Error).message;
      }
      expect(refusal, JSON.stringify(owner)).toBe(
        `${field} released an installation whose account is not a GitHub login`
      );
    }
  });

  test("a token GitHub refuses is named by the App and GitHub's status, its echo of the token masked", async () => {
    const unknown = join(dir, "release-unknown.json");
    writeFileSync(unknown, release({ sjawhar: "ghs_unknown_token" }));
    const { code, stderr } = await run(config(app("101", `cat ${unknown}`), app("202")));
    expect(code).toBe(1);
    expect(stderr).toMatch(namesApp("implement", "101"));
    expect(stderr).toContain("401");
    expect(stderr).not.toContain("ghs_unknown_token");
  });

  test("a token that acts as a person, not an App's bot, is refused", async () => {
    const { code, stderr } = await run(config(app("101"), app("303")));
    expect(code).toBe(1);
    expect(stderr).toMatch(namesApp("review", "303"));
    expect(stderr).toContain("acts as a-person, not an App's bot");
  });

  test("a GitHub that never answers is named by the App's role and app id, as one that did not answer", async () => {
    const { code, stdout, stderr } = await run(config(app("101"), app("202")), {}, unreachable);
    expect(code).toBe(1);
    expect(stdout).toBe("");
    expect(stderr).toMatch(namesApp("implement", "101"));
    expect(stderr).toContain(": GitHub did not answer (");
  });

  // The control of the row above: a GitHub that answers, but with nothing the run can read (a 200
  // whose body is `{}`), also fails the run naming the App, so only the text above tells the two
  // apart. A run that named an answer as no answer, or no answer as a wrong answer, fails one of
  // these two rows.
  test("a GitHub that answers with nothing readable is named by the App, and not as one that did not answer", async () => {
    const answering = Bun.serve({ port: 0, fetch: () => Response.json({}) });
    try {
      const { code, stdout, stderr } = await run(
        config(app("101"), app("202")),
        {},
        `http://127.0.0.1:${answering.port}/`
      );
      expect(code).toBe(1);
      expect(stdout).toBe("");
      expect(stderr).toMatch(namesApp("implement", "101"));
      expect(stderr).toContain("answered no login: {}");
      expect(stderr).not.toContain("GitHub did not answer");
    } finally {
      await answering.stop(true);
    }
  });

  test("two roles on one App are refused, as the daemon refuses them at boot", async () => {
    const { code, stderr } = await run(config(app("202"), app("202")));
    expect(code).toBe(1);
    expect(stderr).toContain("both github_apps roles are the App example-review[bot]");
  });

  // The daemon's own setting for a test deployment that runs one App in both roles, as the Claude
  // Code test deployment's proxy route does (lib/github-apps.sh, write_github_apps --proxy). App 202
  // holds contents and checks at write, as Legion's own implement App does on GitHub, so both roles'
  // write checks pass and the one-App rule alone decides each run: the setting takes one login for
  // both roles, and a block that sets it false, or not at all, is refused as above.
  test("two roles on one App are taken where github_apps sets one_app_for_both_roles: true, and refused where it does not", async () => {
    const oneApp = (setting: string) => {
      const path = join(dir, `legion-${++configs}.yaml`);
      writeFileSync(
        path,
        `project: ACME\ngithub_apps:\n  implement:\n${app("202")}\n  review:\n${app("202")}\n${setting}`
      );
      return path;
    };
    const taken = await run(oneApp("  one_app_for_both_roles: true\n"));
    expect(taken.stderr).toBe("");
    expect(taken.code).toBe(0);
    expect(JSON.parse(taken.stdout)).toEqual({
      implement: "example-review[bot]",
      review: "example-review[bot]",
    });
    holdsNoToken(taken.stdout);
    for (const setting of ["", "  one_app_for_both_roles: false\n"]) {
      const refused = await run(oneApp(setting));
      expect(refused.code).toBe(1);
      expect(refused.stdout).toBe("");
      expect(refused.stderr).toContain(
        "both github_apps roles are the App example-review[bot]: the workflow needs two, unless github_apps.one_app_for_both_roles is true"
      );
    }
  });

  test("--roles reads only the roles it names, and refuses one it does not know", async () => {
    const path = join(dir, `legion-${++configs}.yaml`);
    writeFileSync(path, `github_apps:\n  implement:\n${app("101")}\n`);
    const one = Bun.spawn(["bun", script, "--roles", "implement", path, standIn], {
      env: { PATH: process.env.PATH ?? "", HOME: home },
      stdout: "pipe",
      stderr: "pipe",
    });
    const [stdout, stderr, code] = await Promise.all([
      new Response(one.stdout).text(),
      new Response(one.stderr).text(),
      one.exited,
    ]);
    expect(stderr).toBe("");
    expect(code).toBe(0);
    expect(JSON.parse(stdout)).toEqual({ implement: "example-implement[bot]" });
    for (const roles of ["merger", "implement,implement", ""]) {
      const bad = Bun.spawnSync(["bun", script, "--roles", roles, path], {
        env: { PATH: process.env.PATH ?? "", HOME: home },
        stderr: "pipe",
      });
      expect(bad.exitCode).toBe(2);
      expect(bad.stderr.toString()).toContain("usage:");
    }
  });

  // The key path, which lib/github-apps.sh writes for the review role: the App's own key behind
  // a private_key_command, out of which this mints the App's installation token and then proves
  // exactly what the token path proves.
  test("an App proved from its key prints its bot login, its two JWT routes asked before the viewer", async () => {
    seen.length = 0;
    const { code, stdout, stderr } = await run(config(app("101"), keyApp("202")));
    expect(stderr).toBe("");
    expect(code).toBe(0);
    expect(JSON.parse(stdout)).toEqual({
      implement: "example-implement[bot]",
      review: "example-review[bot]",
    });
    // The token path's two reads, then the key path's four: the App JWT lists the App's
    // installations and mints that installation's token, each asked once for that role, and the
    // viewer and GET /apps/<slug> follow under the token it minted.
    expect(seen).toEqual([
      "POST /graphql",
      "GET /apps/example-implement",
      "GET /app/installations",
      "POST /app/installations/2020/access_tokens",
      "POST /graphql",
      "GET /apps/example-review",
    ]);
    holdsNoToken(stdout);
    holdsNoKey(stdout, keyIDs);
  });

  test("an App whose GET /apps/<slug> answers another id is refused from its key too, naming both ids", async () => {
    const { code, stdout, stderr } = await run(config(app("101"), keyApp("404")));
    expect(code).toBe(1);
    expect(stdout).toBe("");
    expect(stderr).toMatch(namesApp("review", "404"));
    expect(stderr).toContain("answered App id 405, want 404");
    // The field the credential was read from is the one the message names.
    expect(stderr).toContain(
      "github_apps.review.private_key_command's key minted another App's token"
    );
    holdsNoToken(stderr);
    holdsNoKey(stderr, keyIDs);
  });

  test("an App without its role's write permission is refused from its key", async () => {
    // The two Apps swapped, the review role on the implement App's key: GitHub answers that
    // App's id, and checks: read.
    const { code, stdout, stderr } = await run(config(app("202"), keyApp("101")));
    expect(code).toBe(1);
    expect(stdout).toBe("");
    expect(stderr).toMatch(namesApp("review", "101"));
    expect(stderr).toContain('answered permissions.checks "read", want write');
    holdsNoToken(stderr);
    holdsNoKey(stderr, keyIDs);
  });

  test("a key command that fails is named by its field, exit code and stderr, its key never quoted", async () => {
    // It prints the key on stdout before it fails, so the row says what becomes of that too.
    const failing = `cat -- ${join(dir, "key-202.pem")}; echo 'the key command refused' >&2; exit 5`;
    const { code, stderr } = await run(config(app("101"), keyApp("202", failing)));
    expect(code).toBe(1);
    expect(stderr).toBe(
      "the key command refused\napp-logins: the review App (app_id 202): github_apps.review.private_key_command failed (exit 5): the key command refused"
    );
    holdsNoToken(stderr);
    holdsNoKey(stderr, keyIDs);
  });

  test("a key command that prints nothing is refused", async () => {
    const { code, stderr } = await run(config(app("101"), keyApp("202", "true")));
    expect(code).toBe(1);
    expect(stderr).toBe(
      "app-logins: the review App (app_id 202): github_apps.review.private_key_command produced empty output"
    );
    holdsNoToken(stderr);
    holdsNoKey(stderr, keyIDs);
  });

  test("a key command runs as the daemon runs it: no NATS seed, stdin closed, owner and read-only untouched", async () => {
    // The daemon sets neither narrowing variable for a key command, so each reaches it with the
    // value the caller set, where the token command's row above reads them empty.
    const probe =
      // biome-ignore lint/suspicious/noTemplateCurlyInString: a shell parameter expansion, not a template
      'printf "%s|%s|%s|%s|%s|%s" "$NATS_NKEY_SEED" "$NATS_DAEMON_NKEY_SEED" "$NATS_NKEY_SEED_FILE" "${LEGION_GITHUB_OWNER-unset}" "${LEGION_GITHUB_READ_ONLY-unset}" "$(cat)" >&2; exit 4';
    const { code, stderr } = await run(config(app("101"), keyApp("202", probe)), {
      NATS_NKEY_SEED: "pane-seed",
      NATS_DAEMON_NKEY_SEED: "daemon-seed",
      NATS_NKEY_SEED_FILE: "/seed-file",
      LEGION_GITHUB_OWNER: "kept-owner",
      LEGION_GITHUB_READ_ONLY: "1",
    });
    expect(code).toBe(1);
    expect(stderr).toBe(
      "||/seed-file|kept-owner|1|app-logins: the review App (app_id 202): github_apps.review.private_key_command failed (exit 4): ||/seed-file|kept-owner|1|"
    );
  });

  // The clock the App JWT is signed from is read after the key command returns, not before it:
  // a command may wait 35 minutes on a person where the JWT it signs lives nine, so a reading
  // taken before a slow command would sign a JWT that expired while that command waited, and
  // GitHub's 401 would stand in for the run's real cause. The row drives appLogin directly,
  // since the clock is that function's parameter, and hands it a clock that runs twenty minutes
  // behind until the key command has written its marker: a reading taken before the command is
  // stale by those twenty minutes, and one taken after it is the real time. What it reads back
  // is the `exp` of the JWT the stand-in verified, which the stand-in hands over in `verified`,
  // so the assertion is about what that server accepted rather than about a JWT derived again
  // here.
  test("the App JWT is signed from a clock read after the key command, so a command that waits mints no expired JWT", async () => {
    const marker = join(dir, "key-command-ran");
    rmSync(marker, { force: true });
    const staleBy = 20 * 60 * 1000;
    // The marker is written before the key is printed, so every reading of this clock after the
    // command returns sees it and every reading before the command runs does not.
    const command = `touch -- ${marker}; cat -- ${join(dir, "key-202.pem")}`;
    const source: AppCredentialSource = { appId: "202", kind: "private_key_command", command };
    const now = () => new Date(existsSync(marker) ? Date.now() : Date.now() - staleBy);
    verified.length = 0;
    const login = await appLogin("review", source, standIn, now);
    // Every answer the stand-in gave came before this instant, so a JWT still live now was live
    // for each of them.
    const answered = Date.now();
    expect(login).toBe("example-review[bot]");
    expect(existsSync(marker)).toBe(true);
    // The one JWT, verified by both of the App-JWT routes the key path asks.
    expect(verified.length).toBe(2);
    for (const claims of verified) {
      const expires = Number(claims.exp) * 1000;
      const expired = Math.round((answered - expires) / 1000);
      expect(
        expires,
        `the App JWT the stand-in verified carried exp ${claims.exp} with iat ${claims.iat}, which had expired ${expired} seconds before the stand-in answered: its clock was read ${staleBy / 60_000} minutes before the key command rather than after it`
      ).toBeGreaterThan(answered);
    }
  });

  // What `agent-secrets` prints when this deployment's broker holds no secret under the name it
  // was given, the one failure of this helper whose fix is an input of the run rather than
  // anything on GitHub.
  const unknownSecret =
    "echo 'agent-secrets: no agent secret has this name (UNKNOWN_SECRET)' >&2; exit 1";
  /** The message appLogin ends on when `role`'s token command is refused that way. */
  const refusalOf = async (role: AppRole, appId: string) => {
    const source: AppCredentialSource = { appId, kind: "token_command", command: unknownSecret };
    return await appLogin(role, source, standIn).then(
      (login) => `appLogin answered ${login} where it had to refuse`,
      (error: unknown) => (error instanceof Error ? error.message : String(error))
    );
  };

  test("a broker that serves no secret for the implement App names the input that names that secret", async () => {
    const message = await refusalOf("implement", "101");
    expect(message).toContain("(UNKNOWN_SECRET)");
    expect(message).toContain(
      "set LEGION_E2E_IMPLEMENT_APP_SECRET to the name of a github-app secret"
    );
  });

  test("the same refusal for a review token_command names the key command, never the input require_app_inputs refuses", async () => {
    const message = await refusalOf("review", "202");
    expect(message).toContain("(UNKNOWN_SECRET)");
    expect(message).toContain("set LEGION_E2E_REVIEW_APP_KEY_COMMAND");
    // lib/github-apps.sh's require_app_inputs refuses LEGION_E2E_REVIEW_APP_SECRET by name, so
    // an operator told to set it would be refused for doing as this said.
    expect(message).not.toContain("LEGION_E2E_REVIEW_APP_SECRET");
  });

  test("an App configured with neither credential field is refused by name, as is a config with no github_apps", () => {
    expect(() =>
      appCredentialSources(
        'github_apps:\n  implement: { app_id: "1" }\n  review: { app_id: "2", token_command: "true" }\n'
      )
    ).toThrow(
      "github_apps.implement names its credential without a token_command or a private_key_command"
    );
    expect(() => appCredentialSources("project: ACME\n")).toThrow("the config has no github_apps");
  });

  test("an App configured with both credential fields is refused by name", () => {
    expect(() =>
      appCredentialSources(
        'github_apps:\n  implement: { app_id: "1", token_command: "true", private_key_command: "true" }\n  review: { app_id: "2", token_command: "true" }\n'
      )
    ).toThrow("github_apps.implement names both a token_command and a private_key_command");
  });
});

describe("read_app_logins", () => {
  test("gives each role its App's login as GitHub answered it", async () => {
    const roles = [
      "implementer",
      "merger",
      "planner",
      "tester",
      "reviewer",
      "architect",
      "controller",
    ];
    const { code, stdout, stderr } = await readAppLogins(
      config(app("101"), app("202")),
      `for role in ${roles.join(" ")}; do echo "$role $(role_app "$role")"; done`
    );
    expect(stderr).toBe("");
    expect(code).toBe(0);
    const answers = stdout.split("\n").filter((line) => roles.includes(line.split(" ")[0]));
    expect(answers).toEqual([
      "implementer example-implement[bot]",
      "merger example-implement[bot]",
      "planner example-review[bot]",
      "tester example-review[bot]",
      "reviewer example-review[bot]",
      "architect example-review[bot]",
      "controller example-review[bot]",
    ]);
  });

  test("a GitHub that never answers fails the run, naming the App it could not read and that GitHub did not answer", async () => {
    const { code, stdout, stderr } = await readAppLogins(
      config(app("101"), app("202")),
      "echo after-read",
      unreachable
    );
    expect(code).toBe(1);
    expect(stdout).not.toContain("after-read");
    expect(stderr).toMatch(namesApp("implement", "101"));
    expect(stderr).toContain(": GitHub did not answer (");
    expect(stderr).toMatch(/^FAIL boot: /m);
  });
});
