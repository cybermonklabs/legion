import { afterEach, beforeEach, describe, expect, jest, spyOn, test } from "bun:test";
import {
  chmodSync,
  existsSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  realpathSync,
  rmSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  completedShellOutput,
  isShellCommandReport,
  SHELL_COMMAND_REPORT_TEXT,
  SHELL_OUTPUT_MAX,
  shellCommandFrom,
} from "@legion/contracts/agent-stream";
import { shellQuote } from "@legion/pi-shared/test/test-paths";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { turnsUntil } from "@legion/test-fixtures/fake-clock";
import { processEnded } from "@legion/test-fixtures/process-end";
import { settled } from "@legion/test-fixtures/wait";
import { procmgr } from "@oh-my-pi/pi-utils";
import {
  runShellCommand,
  type ShellCommandResult,
  shellCommandBusyReport,
  shellCommandMessage,
  shellCommandMovedReport,
  shellCommandReport,
  shellCommandShutdownReport,
  shellCommandWithheldReport,
} from "./typed-shell";

/** A directory of this machine's own, so a command that prints its working directory proves the
 *  session's is the one it ran in. */
function scratch(): string {
  return mkdtempSync(join(tmpdir(), "typed-shell-test-"));
}

/** Whether `pid` is still in this machine's process table. */
function alive(pid: number): boolean {
  try {
    process.kill(pid, 0);
    return true;
  } catch {
    return false;
  }
}

/** One move a row makes while its command runs: once `holds`, `act` runs with the command's stop.
 *  `what` names the moment, as a failure that comes before it says. */
interface HeldStep {
  readonly what: string;
  readonly holds: () => boolean;
  readonly act: (stop: () => void) => void;
}

/**
 * Runs `command` in `directory` with the module's own timers, its limit and the grace its reads get
 * after a stop, held on Bun's fake clock, and turns the real event loop until the command's answer
 * is in: the command, its streams and its kill still run for real
 * (`@legion/test-fixtures/fake-clock`), and no clock moves unless the row moves it. Each of `steps`
 * is taken in order, once, before the next turn after its `holds` does: the row's own moves, made
 * while the module has not answered yet. The wait's one bound is the row's deadline, read in real
 * time. A command answered before every step was taken fails here, naming the first step not taken,
 * with its answer; a wait that fails stops the command and fails at once.
 */
async function answerOnHeldClock(options: {
  readonly command: string;
  readonly directory: string;
  readonly limitMs: number;
  readonly steps: readonly HeldStep[];
}): Promise<ShellCommandResult> {
  const seen: { answer?: ShellCommandResult; taken: number } = { taken: 0 };
  let stop = (): void => {};
  jest.useFakeTimers();
  const running = runShellCommand(options.command, {
    cwd: options.directory,
    limitMs: options.limitMs,
    started: (kill) => {
      stop = kill;
    },
  }).then((answer) => {
    seen.answer = answer;
    return answer;
  });
  const next = (): HeldStep | undefined => options.steps[seen.taken];
  try {
    await turnsUntil("the command's answer", () => seen.answer !== undefined, {
      state: () => `waiting for ${next()?.what ?? "the answer after every step"}`,
      each: () => {
        const step = next();
        if (step === undefined || !step.holds()) return;
        seen.taken += 1;
        step.act(stop);
      },
    });
  } finally {
    // A wait that failed leaves the command running: stop it and fire its held limit and its
    // reads' grace, but wait for no answer. A process the command left holding its pipe ends with
    // the row's directory, which the row removes once this throws; a module whose reads never end
    // would otherwise hold the row to bun's timeout, and its cleanup would never run.
    if (seen.answer === undefined) {
      stop();
      jest.runOnlyPendingTimers();
      void running.catch(() => undefined);
    }
    jest.useRealTimers();
  }
  const answer = await running;
  const missed = next();
  if (missed !== undefined) {
    throw new Error(`the command was answered before ${missed.what}: ${Bun.inspect(answer)}`);
  }
  return answer;
}

/** Whether the command has written `name` in `directory`, a mark of its own. */
function wroteIn(directory: string, name: string): () => boolean {
  return () => existsSync(join(directory, name));
}

/** The tail of a command that runs until it is killed and answers each `ping` the row writes in
 *  its directory with a `pong`: a row reads that answer as the command still running then. */
const ANSWERS_PINGS = "while :; do if [ -f ping ]; then rm -f ping; : > pong; fi; sleep 0.01; done";

describe("running a person's command", () => {
  // The host builds its shell configuration once and keeps it until it refreshes it
  // (`procmgr.refreshShellConfigCache()`: the host after a session event, `extensions/envoy.ts`
  // after a move with no event), so a row that changes this process's environment must drop
  // what was built before it, and leave nothing of its own behind for the next row or the next
  // file.
  beforeEach(() => {
    procmgr.__resetShellConfigCacheForTests();
  });
  // A row that holds its run on Bun's fake clock and is ended by the command's guard never
  // reaches its own `finally`, so the real clock comes back here too, before the next row.
  afterEach(() => {
    jest.useRealTimers();
    procmgr.__resetShellConfigCacheForTests();
  });

  test("answers with what it printed, and names no status for one that exited 0", async () => {
    const directory = scratch();
    try {
      const result = await runShellCommand("printf hi", { cwd: directory, limitMs: 10_000 });
      expect(result).toEqual({ cut: false, output: "hi", status: undefined, keptBytes: 2 });
    } finally {
      rmSync(directory, { recursive: true, force: true });
    }
  });

  test("runs in the directory it was given", async () => {
    const directory = scratch();
    try {
      const result = await runShellCommand("pwd -P", { cwd: directory, limitMs: 10_000 });
      expect(result.output).toBe(directory);
    } finally {
      rmSync(directory, { recursive: true, force: true });
    }
  });

  test("runs with the session's own environment", async () => {
    const directory = scratch();
    process.env.TYPED_SHELL_TEST_VARIABLE = "from the session";
    try {
      const result = await runShellCommand('printf %s "$TYPED_SHELL_TEST_VARIABLE"', {
        cwd: directory,
        limitMs: 10_000,
      });
      expect(result.output).toBe("from the session");
    } finally {
      delete process.env.TYPED_SHELL_TEST_VARIABLE;
      rmSync(directory, { recursive: true, force: true });
    }
  });

  // The command runs under the shell the host resolved, which this module takes from the host's
  // own configuration rather than resolving again: `SHELL` when it names a shell this machine
  // can run, and not the `/bin/sh` this module used to start. The shell the command really ran
  // under is the one it reads back out of its own `SHELL`, which that configuration sets to it.
  test("starts the shell the host's own configuration resolved", async () => {
    const directory = scratch();
    const named = Bun.which("bash") ?? Bun.which("zsh");
    if (named === null) throw new Error("this machine has neither a bash nor a zsh to name");
    const before = process.env.SHELL;
    process.env.SHELL = named;
    try {
      expect(procmgr.getShellConfig().shell).toBe(named);
      const result = await runShellCommand('printf %s "$SHELL"', {
        cwd: directory,
        limitMs: 10_000,
      });
      expect(result.output).toBe(named);
    } finally {
      if (before === undefined) delete process.env.SHELL;
      else process.env.SHELL = before;
      rmSync(directory, { recursive: true, force: true });
    }
  });

  // No login shell, which the host's own args would start (`-l -c`): a login shell reads the
  // profile of the HOME it runs with, and a profile that prints a banner and runs a `cd` of its
  // own would answer the person in place of their command and move it out of the session's
  // directory. bash falls back to `.profile` with no `.bash_profile` beside it, dash reads
  // `.profile`, and zsh reads `.zprofile`, so a profile under each name covers the shells this
  // machine resolves.
  test("starts no login shell, so a profile answers nothing in the command's place", async () => {
    const directory = scratch();
    const home = scratch();
    const profile = `printf 'banner\\n'\ncd ${shellQuote(home)}\nTYPED_SHELL_TEST_PROFILE=read\n`;
    await Bun.write(join(home, ".profile"), profile);
    await Bun.write(join(home, ".zprofile"), profile);
    const before = process.env.HOME;
    const beforeCache = process.env.BUN_RUNTIME_TRANSPILER_CACHE_PATH;
    process.env.HOME = home;
    Object.assign(process.env, bunCacheOff);
    try {
      const result = await runShellCommand('pwd -P; printf %s "$TYPED_SHELL_TEST_PROFILE"', {
        cwd: directory,
        limitMs: 10_000,
      });
      expect(result.output).toBe(realpathSync(directory));
    } finally {
      if (before === undefined) delete process.env.HOME;
      else process.env.HOME = before;
      if (beforeCache === undefined) delete process.env.BUN_RUNTIME_TRANSPILER_CACHE_PATH;
      else process.env.BUN_RUNTIME_TRANSPILER_CACHE_PATH = beforeCache;
      rmSync(home, { recursive: true, force: true });
      rmSync(directory, { recursive: true, force: true });
    }
  });

  // The row above closes the login shell's door; `BASH_ENV` is the one a non-login,
  // non-interactive bash still reads, and the shell this caller starts is exactly that. A
  // session launched with it set hands the command a file that runs before it, so the person
  // reads a banner they did not ask for and the command runs wherever that file left it - the
  // two things the architect ruled on 2026-11-09 that R4 forbids, through another door.
  // With `BASH_ENV` naming a file that prints and runs a `cd`, the command `pwd -P` would answer
  // that file's banner and that file's directory. This row holds both `BASH_ENV` and `ENV` out
  // of the environment the command runs with, and reads the claim where a person meets it: the
  // command itself sees neither name. A zsh's own door, `~/.zshenv`, is the next row's.
  test("reads no `BASH_ENV` file, so nothing runs before the command", async () => {
    const directory = scratch();
    const home = scratch();
    const startup = join(home, "startup.sh");
    await Bun.write(startup, `printf 'banner\\n'\ncd ${shellQuote(home)}\n`);
    const beforeBashEnv = process.env.BASH_ENV;
    const beforeEnv = process.env.ENV;
    process.env.BASH_ENV = startup;
    process.env.ENV = startup;
    try {
      const result = await runShellCommand("pwd -P", { cwd: directory, limitMs: 10_000 });
      expect(result.output).toBe(realpathSync(directory));
      const names = await runShellCommand('printf "[%s][%s]" "$BASH_ENV" "$ENV"', {
        cwd: directory,
        limitMs: 10_000,
      });
      expect(names.output).toBe("[][]");
    } finally {
      if (beforeBashEnv === undefined) delete process.env.BASH_ENV;
      else process.env.BASH_ENV = beforeBashEnv;
      if (beforeEnv === undefined) delete process.env.ENV;
      else process.env.ENV = beforeEnv;
      rmSync(home, { recursive: true, force: true });
      rmSync(directory, { recursive: true, force: true });
    }
  });

  // zsh reads `~/.zshenv` whatever its other arguments, and no variable closes that door, so a
  // zsh is given `-f`. This image has no zsh, so the row stands one in: a file named `zsh` that
  // prints the arguments it was handed. `getShellConfig` resolves it from `SHELL` alone, which
  // it takes as given once this machine can run it, so the row sets no `PATH` for it, and it
  // caches what it resolved, so the variables are set for a process of its own that is started
  // with them rather than for this one. What the row proves is that the flag is passed first;
  // that a real zsh then reads no `.zshenv` is zsh's own behaviour, which no row on this image
  // can show. Where `-f` sits is the whole of it: in `zsh -c <command> -f` the `-f` is the
  // shell's own `$0` and not a flag, and `~/.zshenv` is read all the same. The last argument is
  // the command with the host's shell prefix before it, so the row reads the first two
  // arguments rather than the whole list.
  test("passes `-f` to a zsh, whose `.zshenv` no environment closes", async () => {
    // The runner below is a module Bun loads, so its path holds no '?' or '\' (`bunModuleRoot`).
    const directory = mkdtempSync(
      join(bunModuleRoot({ from: import.meta.dir }), "typed-shell-test-")
    );
    const shell = join(directory, "zsh");
    await Bun.write(
      shell,
      ["#!/bin/sh", 'for argument in "$@"; do printf "%s\\n" "$argument"; done', ""].join("\n")
    );
    chmodSync(shell, 0o755);
    const printed = join(directory, "argv");
    const runner = join(directory, "runner.ts");
    await Bun.write(
      runner,
      [
        `import { runShellCommand } from ${JSON.stringify(join(import.meta.dir, "typed-shell.ts"))};`,
        'const result = await runShellCommand("printf hi", {',
        `  cwd: ${JSON.stringify(directory)},`,
        "  limitMs: 10_000,",
        "});",
        `await Bun.write(${JSON.stringify(printed)}, result.output);`,
        "process.exit(0);",
      ].join("\n")
    );
    try {
      const runs = Bun.spawn([process.execPath, runner], {
        env: { ...process.env, SHELL: shell },
        stderr: "pipe",
        stdout: "ignore",
      });
      await runs.exited;
      expect(await new Response(runs.stderr).text()).toBe("");
      expect(runs.exitCode).toBe(0);
      expect(readFileSync(printed, "utf8").split("\n").slice(0, 2)).toEqual(["-f", "-c"]);
    } finally {
      rmSync(directory, { recursive: true, force: true });
    }
  });

  // The environment is the host's own for a child shell, not this process's: the host drops the
  // git location variables from it (`filterChildShellEnv`), because forwarding them makes `git`
  // ignore the command's `cwd` and write to the worktree or index they name. A session launched
  // under a `GIT_DIR` hands the command none.
  test("hands the command the host's environment, which carries no `GIT_DIR`", async () => {
    const directory = scratch();
    const before = process.env.GIT_DIR;
    process.env.GIT_DIR = "/elsewhere/.git";
    try {
      const result = await runShellCommand(
        'if [ -z "$GIT_DIR" ]; then printf unset; else printf %s "$GIT_DIR"; fi',
        { cwd: directory, limitMs: 10_000 }
      );
      expect(result.output).toBe("unset");
      expect(procmgr.getShellConfig().env.GIT_DIR).toBeUndefined();
    } finally {
      if (before === undefined) delete process.env.GIT_DIR;
      else process.env.GIT_DIR = before;
      rmSync(directory, { recursive: true, force: true });
    }
  });

  // The host's shell prefix goes before the command on the same line, which is how the host's own
  // helper applies it.
  test("puts `PI_SHELL_PREFIX` before the command", async () => {
    const directory = scratch();
    process.env.PI_SHELL_PREFIX = "printf before:;";
    try {
      const result = await runShellCommand("printf after", { cwd: directory, limitMs: 10_000 });
      expect(result.output).toBe("before:after");
    } finally {
      delete process.env.PI_SHELL_PREFIX;
      rmSync(directory, { recursive: true, force: true });
    }
  });

  // The five the host adds over the session's environment for every shell command it runs.
  test("adds the five variables the host adds to a shell command's environment", async () => {
    const directory = scratch();
    try {
      const result = await runShellCommand(
        'printf \'%s|%s|%s|%s|%s\' "$GIT_EDITOR" "$GPG_TTY" "$OMPCODE" "$CLAUDECODE" "$CI"',
        { cwd: directory, limitMs: 10_000 }
      );
      expect(result.output).toBe("true|not a tty|1|1|true");
      // The fifth is `SHELL`, which the host sets to the shell it started.
      const shell = await runShellCommand('printf %s "$SHELL"', {
        cwd: directory,
        limitMs: 10_000,
      });
      expect(statSync(shell.output).isFile()).toBe(true);
    } finally {
      rmSync(directory, { recursive: true, force: true });
    }
  });

  // `CI` is the one of the five the host leaves out when it is told to; the session's own `CI`,
  // if it has one, still reaches the command, so this row runs with none.
  test("leaves `CI` out when `PI_BASH_NO_CI` is set", async () => {
    const directory = scratch();
    const before = process.env.CI;
    process.env.PI_BASH_NO_CI = "1";
    delete process.env.CI;
    try {
      const result = await runShellCommand(
        'if [ -z "$CI" ]; then printf unset; else printf %s "$CI"; fi',
        { cwd: directory, limitMs: 10_000 }
      );
      expect(result.output).toBe("unset");
    } finally {
      delete process.env.PI_BASH_NO_CI;
      if (before !== undefined) process.env.CI = before;
      rmSync(directory, { recursive: true, force: true });
    }
  });

  test("names the exit status of a command that failed", async () => {
    const directory = scratch();
    try {
      const result = await runShellCommand("exit 3", { cwd: directory, limitMs: 10_000 });
      expect(result.status).toBe("The command ended with exit status 3.");
      expect(result.output).toBe("");
    } finally {
      rmSync(directory, { recursive: true, force: true });
    }
  });

  test("puts multiline spawn errors on one line in the completed report", async () => {
    const spawn = spyOn(Bun, "spawn").mockImplementationOnce(() => {
      throw new Error("shell not found\r\nCheck settings.\nTry another shell");
    });
    try {
      const result = await runShellCommand("pwd", { cwd: process.cwd(), limitMs: 10_000 });
      const report = shellCommandReport("!pwd", result);
      const output =
        "The command printed nothing.\n\nThe command could not start: shell not found Check settings. Try another shell.";
      expect(report).toBe(`!pwd\n\n${output}`);
      expect(completedShellOutput(report, "!pwd")).toBe(output);
    } finally {
      spawn.mockRestore();
    }
  });

  test("keeps what the shell itself printed on its error stream", async () => {
    const directory = scratch();
    try {
      const result = await runShellCommand("!printf hi", { cwd: directory, limitMs: 10_000 });
      expect(result.output).toContain("!printf");
      expect(result.status).toBe("The command ended with exit status 127.");
    } finally {
      rmSync(directory, { recursive: true, force: true });
    }
  });

  // The limit is the module's own timer, so the row holds it (`answerOnHeldClock`) and judges it
  // from both sides: once the command has printed and written its mark, the clock moves to 1 ms
  // short of the limit and the command must still answer a ping, and only then does the clock
  // move past the limit. A limit that fires early - at half of it, say - kills the command before
  // that answer, and the row fails naming it. On the real clock a 1,000 ms limit decided this row:
  // a shell that starts later than that is stopped before it has printed anything, and the row
  // read "" where it wanted "early".
  test("stops a command past its limit and keeps what it printed", async () => {
    const directory = scratch();
    try {
      const result = await answerOnHeldClock({
        command: `printf early; : > printed; ${ANSWERS_PINGS}`,
        directory,
        limitMs: 1_000,
        steps: [
          {
            what: "the command's mark that it printed",
            holds: wroteIn(directory, "printed"),
            act: () => {
              jest.advanceTimersByTime(999);
              writeFileSync(join(directory, "ping"), "");
            },
          },
          {
            what: "the command's answer to a ping 1 ms short of its limit",
            holds: wroteIn(directory, "pong"),
            act: () => {
              jest.advanceTimersByTime(1);
            },
          },
        ],
      });
      expect(result.output).toBe("early");
      expect(result.status).toBe("The command was stopped after 1000 ms.");
    } finally {
      rmSync(directory, { recursive: true, force: true });
    }
  });

  test("cuts output past the bound and says so in each text", async () => {
    const directory = scratch();
    try {
      const result = await runShellCommand("printf 'a%.0s' $(seq 1 20000)", {
        cwd: directory,
        limitMs: 20_000,
      });
      expect(result.cut).toBe(true);
      expect(result.output).toHaveLength(SHELL_OUTPUT_MAX);
      expect(shellCommandReport("!printf 'a%.0s' $(seq 1 20000)", result)).toContain(
        `The output was cut at ${SHELL_OUTPUT_MAX} characters.`
      );
    } finally {
      rmSync(directory, { recursive: true, force: true });
    }
  });

  // An earlier shape of the module pointed both streams at a file under `envoy-shell-*` and read
  // back `4 * SHELL_OUTPUT_MAX` bytes of it, so nothing bounded what the shell wrote there: `!yes`,
  // `!cat /dev/urandom` or an ordinary `!grep -r … /` wrote until the limit (120 s by default) or
  // until the filesystem was full. Measured at c974ed1e653a on the issue pod: 376,043,850 bytes in
  // 1.5 s, which the default limit scales to about 28 GiB. The bound here is sixteen times the
  // character cut, far above anything a fix that caps the writer would leave.
  //
  // The command prints twice the bound, writes a mark, and then prints without end; the row reads
  // the disk at that mark, while the command still runs, and then stops it. The module's timers
  // are held (`answerOnHeldClock`) and never moved, so neither its limit nor the grace its reads
  // get after the stop decides the verdict: it reads the command's streams to their end. On the
  // real clock a 400 ms limit decided this row: it came back uncut after 401.87 ms on a loaded CI
  // runner (job 138403370168), as it does when the shell starts later than the limit. A file
  // holding what the command printed is read at twice the bound, and the module's temporary
  // directory is this row's own, so no other process's files are read. The finite part reads
  // `/dev/zero` rather than cutting `yes` short, which a host prefix that sets `-e -o pipefail`
  // would end at its SIGPIPE before the mark.
  test("bounds what an endless command writes to disk, not only what it reads back", async () => {
    const directory = scratch();
    const bound = 16 * SHELL_OUTPUT_MAX;
    const restore = captureEnvironment(["TMPDIR"]);
    let written = 0;
    try {
      process.env.TMPDIR = directory;
      const result = await answerOnHeldClock({
        command: `head -c ${2 * bound} /dev/zero | tr '\\000' l; : > printed; yes legion`,
        directory,
        limitMs: 1_000,
        steps: [
          {
            what: "the command's mark that it printed twice the bound",
            holds: wroteIn(directory, "printed"),
            act: (stop) => {
              for (const name of readdirSync(tmpdir())) {
                if (!name.startsWith("envoy-shell-")) continue;
                const output = statSync(join(tmpdir(), name, "output"), { throwIfNoEntry: false });
                written = Math.max(written, output?.size ?? 0);
              }
              stop();
            },
          },
        ],
      });
      expect(result.status).toBe("The command was stopped.");
      expect(result.cut).toBe(true);
      expect(written).toBeLessThanOrEqual(bound);
      // The module's own count of what it held of the output, which only grows, so it is the
      // most it held at once.
      expect(result.keptBytes).toBeLessThanOrEqual(bound);
    } finally {
      restore();
      rmSync(directory, { recursive: true, force: true });
    }
  });

  // Dispatch cannot store U+0000 and refuses a whole reply that holds one (400 NUL_CHARACTER),
  // so `!head -c 64 /dev/urandom` or `!find . -print0` would leave the person with no answer at
  // all. Every other control character goes with it, the line break and the tab apart.
  test("drops the control characters Dispatch cannot store, keeping line breaks and tabs", async () => {
    const directory = scratch();
    try {
      const result = await runShellCommand("printf 'a\\0b\\rc\\td\\ne\\07f'", {
        cwd: directory,
        limitMs: 10_000,
      });
      expect(result.output).toBe("abc\td\nef");
      expect(result.output).not.toContain("\u0000");
    } finally {
      rmSync(directory, { recursive: true, force: true });
    }
  });

  // The session holds the kill of a running command's group, which is what a shutdown stops it
  // with: nothing it started is left running, and what it printed is still its answer. The row
  // stops the command once it has printed and written its mark, with the module's limit held
  // (`answerOnHeldClock`); a fixed 20 s wait for that mark, after which the row stopped it anyway,
  // decided this row on a machine that started the shell later than that.
  test("stops a command, and everything it started, when the caller's `stop` is called", async () => {
    const directory = scratch();
    try {
      const result = await answerOnHeldClock({
        command: "printf early; : > printed; sleep 600",
        directory,
        limitMs: 1_000,
        steps: [
          {
            what: "the command's mark that it printed",
            holds: wroteIn(directory, "printed"),
            act: (stop) => stop(),
          },
        ],
      });
      expect(result.output).toBe("early");
      expect(result.status).toBe("The command was stopped.");
    } finally {
      rmSync(directory, { recursive: true, force: true });
    }
  });

  // A `stop` the session hands in after the command has already ended is nothing: a command that
  // ended well is never reported as stopped, whichever moment a shutdown lands in. And a process
  // the command left behind holding its pipe holds the answer no longer than the grace the module
  // gives its reads once the command has ended (`SHELL_DRAIN_GRACE_MS`, 1 s). The row is both. The
  // command leaves a process of its own session holding its pipe, which the kill of the command's
  // group cannot reach, so the module is still reading after the command's own shell is gone. The
  // module's limit and that grace are held (`answerOnHeldClock`): the stop is handed in once this
  // machine's process table no longer holds the shell, the clock moves through the grace a turn
  // later, and the answer must then be in while the process holding the pipe still runs. A fixed
  // 20 s wait for the shell's end once decided the row, and a grace on the real clock can cancel
  // the reads on a loaded machine before they have taken what the shell printed. The shell leaves
  // the process table when it is reaped, which is what resolves the module's wait on it, so by the
  // time the row sees it gone the module has started its grace.
  test("ignores a `stop` that arrives after the command has already ended", async () => {
    const directory = scratch();
    const setsid = Bun.which("setsid");
    if (setsid === null) throw new Error("this machine has no setsid to leave a group with");
    const pidIn = (name: string): number => {
      try {
        return Number(readFileSync(join(directory, name), "utf8").trim());
      } catch {
        return 0;
      }
    };
    try {
      const result = await answerOnHeldClock({
        // The escaped process holds the pipe until the row's directory is gone with the
        // `escaped` it wrote, so the row leaves it no loop, whether it passes or fails.
        command:
          `echo $$ > pid; ${setsid} sh -c 'echo $$ > holder; printf gone > escaped;` +
          ` while [ -f escaped ]; do sleep 0.02; done' &` +
          " while [ ! -f escaped ]; do sleep 0.02; done; printf hi",
        directory,
        limitMs: 1_000,
        steps: [
          {
            what: "the command's shell leaving the process table",
            holds: () => {
              const pid = pidIn("pid");
              return pid > 0 && !alive(pid);
            },
            act: (stop) => stop(),
          },
          {
            what: "a turn after the stop",
            holds: () => true,
            act: () => {
              jest.advanceTimersByTime(1_000);
            },
          },
        ],
      });
      expect(result.output).toBe("hi");
      expect(result.status).toBeUndefined();
      // Answered by the grace, not by the end of the pipe: what holds it still runs.
      expect(alive(pidIn("holder"))).toBe(true);
    } finally {
      rmSync(directory, { recursive: true, force: true });
    }
  });

  // The command's group is its own, so nothing but this module's own kill ends it: an `/exit` or
  // a crash during `!while :; do :; done` must leave no process behind, and so must a SIGKILL of
  // the session, which runs nothing as it goes. Proved as the reviewer proved the defect - a
  // process that ends well before the command's limit, which is the case the limit cannot cover -
  // and read off this machine's own process table, which again no fake clock can drive.
  for (const { how, end, code } of [
    { how: "exits", end: "process.exit(0);", code: 0 },
    { how: "is killed by SIGKILL", end: 'process.kill(process.pid, "SIGKILL");', code: null },
  ]) {
    test(`leaves nothing running when the process that started the command ${how} first`, async () => {
      // The runner below is a module Bun loads, so its path holds no '?' or '\' (`bunModuleRoot`).
      const directory = mkdtempSync(
        join(bunModuleRoot({ from: import.meta.dir }), "typed-shell-test-")
      );
      const pidFile = join(directory, "pid");
      const runner = join(directory, "runner.ts");
      await Bun.write(
        runner,
        [
          `import { runShellCommand } from ${JSON.stringify(join(import.meta.dir, "typed-shell.ts"))};`,
          `void runShellCommand(${JSON.stringify("echo $$ > pid; exec sleep 600")}, {`,
          `  cwd: ${JSON.stringify(directory)},`,
          "  limitMs: 600_000,",
          "});",
          "// Gone as soon as the command is really running, with six hundred seconds of its limit",
          "// left and nothing but this process holding a handle on its group.",
          `while (!(await Bun.file(${JSON.stringify(pidFile)}).text().catch(() => "")).trim()) {`,
          "  await Bun.sleep(10);",
          "}",
          end,
        ].join("\n")
      );
      try {
        const runs = Bun.spawn([process.execPath, runner], { stderr: "pipe", stdout: "ignore" });
        await runs.exited;
        expect(await new Response(runs.stderr).text()).toBe("");
        if (code === null) expect(runs.signalCode).toBe("SIGKILL");
        else expect(runs.exitCode).toBe(code);
        const pid = Number(readFileSync(pidFile, "utf8").trim());
        // Its end is the event: a zombie the process it was handed to has not reaped yet has
        // ended, though `kill(pid, 0)` still answers for it. The shared wait's deadline is the
        // only bound.
        await settled("the command's process to end", processEnded(pid));
      } finally {
        rmSync(directory, { recursive: true, force: true });
      }
    });
  }
});

// A person's own `!dispatch …` line is the person's text, not the agent's: its `dispatch` runs
// with `DISPATCH_PERSON_TYPED=1`, set as an assignment before that one command, so the command
// marks its writes as the person's. Nothing else the line runs, and no other line, sees the
// variable: an agent a person starts with `!claude -p …` writes as an agent. Each row runs a real
// shell of each kind this machine has, with a `dispatch`, a `dispatcher` and a `claude` of the
// row's own on PATH that print the variable as they see it, and `env`, the real one, printing the
// environment of a command after `;` or `|`. The rows run with a small environment of their own,
// so all of what `env` prints fits inside the output bound and nothing past the cut goes unread.
describe("a person's typed dispatch line", () => {
  const shells = ["sh", "bash", "zsh", "fish"].flatMap((name) => {
    const path = Bun.which(name);
    return path === null ? [] : [path];
  });
  let directory: string;
  let saved: Record<string, string | undefined>;

  beforeEach(async () => {
    directory = scratch();
    const bin = join(directory, "bin");
    for (const name of ["dispatch", "dispatcher", "claude"]) {
      const program = join(bin, name);
      await Bun.write(
        program,
        ["#!/bin/sh", `printf '${name}:%s\\n' "\${DISPATCH_PERSON_TYPED-unset}"`, ""].join("\n")
      );
      chmodSync(program, 0o755);
    }
    saved = { ...process.env };
    for (const name of Object.keys(process.env)) {
      if (name !== "HOME" && name !== "PATH" && name !== "TMPDIR") delete process.env[name];
    }
    process.env.PATH = `${bin}:${saved.PATH ?? ""}`;
    procmgr.__resetShellConfigCacheForTests();
  });
  afterEach(() => {
    for (const name of Object.keys(process.env)) delete process.env[name];
    for (const [name, value] of Object.entries(saved)) {
      if (value !== undefined) process.env[name] = value;
    }
    procmgr.__resetShellConfigCacheForTests();
    rmSync(directory, { recursive: true, force: true });
  });

  /** Runs `line` under the shell the host resolves with `SHELL` naming `shell`, as a person's
   *  `!line` runs, and answers all it printed. */
  async function typed(shell: string, line: string): Promise<string> {
    process.env.SHELL = shell;
    procmgr.__resetShellConfigCacheForTests();
    const result = await runShellCommand(line, { cwd: directory, limitMs: 10_000 });
    expect(result.status).toBeUndefined();
    expect(result.cut).toBe(false);
    return result.output;
  }

  test("runs on a real shell of this machine", () => {
    expect(shells.length).toBeGreaterThan(0);
  });

  test("hands dispatch the assignment, and the session keeps no copy", async () => {
    for (const shell of shells) {
      expect(await typed(shell, "dispatch comment ACME-1 --body 'This names the problem.'")).toBe(
        "dispatch:1"
      );
      expect(await typed(shell, "dispatch")).toBe("dispatch:1");
      expect(process.env.DISPATCH_PERSON_TYPED).toBeUndefined();
      expect(procmgr.getShellConfig().env.DISPATCH_PERSON_TYPED).toBeUndefined();
    }
  });

  test("hands no other first word the variable: !claude -p hi runs with none", async () => {
    for (const shell of shells) {
      expect(await typed(shell, "claude -p hi")).toBe("claude:unset");
      // A word that only starts with `dispatch` is another command.
      expect(await typed(shell, "dispatcher -p hi")).toBe("dispatcher:unset");
      expect(await typed(shell, "env")).not.toContain("DISPATCH_PERSON_TYPED");
    }
  });

  test("runs dispatch function declarations unchanged without marking their calls", async () => {
    for (const shell of shells.filter((path) => !path.endsWith("/fish"))) {
      for (const declaration of ["dispatch()", "dispatch ()"]) {
        expect(
          await typed(
            shell,
            `${declaration} { printf 'function:%s\\n' "\${DISPATCH_PERSON_TYPED-unset}"; }; dispatch; claude -p hi`
          )
        ).toBe("function:unset\nclaude:unset");
      }
    }
  });

  test("reaches no command after ; or |", async () => {
    for (const shell of shells) {
      const listed = await typed(shell, "dispatch --help; env");
      expect(listed.split("\n")[0]).toBe("dispatch:1");
      expect(listed).toContain("PATH=");
      expect(listed).not.toContain("DISPATCH_PERSON_TYPED");
      const piped = await typed(shell, "dispatch read X | env");
      expect(piped).toContain("PATH=");
      expect(piped).not.toContain("DISPATCH_PERSON_TYPED");
      expect(await typed(shell, "dispatch read X && claude -p hi")).toBe(
        "dispatch:1\nclaude:unset"
      );
    }
  });

  // The host's prefix ends in `&&`: an assignment put before it would reach the prefix's own
  // first step, and `dispatch` would print `unset`.
  test("goes after the host's prefix, so it reaches dispatch and not the prefix", async () => {
    process.env.PI_SHELL_PREFIX = "printf before: &&";
    for (const shell of shells) {
      expect(await typed(shell, "dispatch read X")).toBe("before:dispatch:1");
    }
  });
});

describe("the texts a command becomes", () => {
  /** The person's line, as they sent it and as Dispatch stored it. */
  const line = "!printf hi";
  const ran = {
    cut: false,
    output: "hi",
    status: undefined,
    keptBytes: 2,
  };

  test("carry the person's line and what the command printed, fenced", () => {
    const report = shellCommandReport(line, ran);
    expect(report).toBe("!printf hi\n\n```\nhi\n```");
    expect(completedShellOutput(report, line)).toBe("```\nhi\n```");
  });

  const nothingPrinted = "The command printed nothing.";
  const fencedHi = "```\nhi\n```";
  const cutAtLimit = "The output was cut at 8000 characters.";
  const withheldNotice =
    "The agent was not handed this output: this session is no longer the one open here.";
  const reportCases: [form: string, changes: Partial<ShellCommandResult>, expected: string][] = [
    ["empty", { output: "" }, nothingPrinted],
    ["ordinary fence", {}, fencedHi],
    [
      "nested backticks",
      { output: "```sh\nprintf hi\n```\n````\nouter\n````" },
      "`````\n```sh\nprintf hi\n```\n````\nouter\n````\n`````",
    ],
    ["cut", { cut: true }, `${fencedHi}\n\n${cutAtLimit}`],
    [
      "exit status",
      { output: "", status: SHELL_COMMAND_REPORT_TEXT.exitStatus(3) },
      `${nothingPrinted}\n\nThe command ended with exit status 3.`,
    ],
    [
      "signal",
      { status: SHELL_COMMAND_REPORT_TEXT.signal("SIGTERM") },
      `${fencedHi}\n\nThe command was killed by SIGTERM.`,
    ],
    [
      "stopped",
      { status: SHELL_COMMAND_REPORT_TEXT.stopped },
      `${fencedHi}\n\nThe command was stopped.`,
    ],
    [
      "timeout",
      { status: SHELL_COMMAND_REPORT_TEXT.timeout(120_000) },
      `${fencedHi}\n\nThe command was stopped after 120000 ms.`,
    ],
    [
      "cut plus status",
      { cut: true, status: SHELL_COMMAND_REPORT_TEXT.timeout(120_000) },
      `${fencedHi}\n\n${cutAtLimit}\n\nThe command was stopped after 120000 ms.`,
    ],
    [
      "spawn failure",
      { output: "", status: SHELL_COMMAND_REPORT_TEXT.spawnFailure("shell not found") },
      `${nothingPrinted}\n\nThe command could not start: shell not found.`,
    ],
  ];
  test.each(reportCases)("reads the writer's %s report", (_form, changes, expected) => {
    const sent = "! printf hi\t";
    const report = shellCommandReport(sent, { ...ran, ...changes });
    expect(completedShellOutput(report, sent)).toBe(expected);
    const withheld = shellCommandWithheldReport(report);
    expect(completedShellOutput(withheld, sent)).toBe(`${expected}\n\n${withheldNotice}`);
  });

  // Every surface this text reaches reads it as Markdown, so output nobody fenced is read as
  // whatever it looks like: this diff's `---` line is a heading and its `*` an emphasis mark.
  test("fence output Markdown would otherwise read as its own", () => {
    const printed = "--- a/file\n+++ b/file\n@@ -1 +1 @@\n-one *two*\n+one _two_";
    expect(shellCommandReport("!git diff", { ...ran, output: printed })).toBe(
      `!git diff\n\n\`\`\`\n${printed}\n\`\`\``
    );
  });

  // Output that is itself fenced stays whole: the fence that holds it is longer than the longest
  // run of backticks it carries.
  test("grow the fence past a run of backticks in the output", () => {
    const printed = "```sh\nprintf hi\n```\n````\nouter\n````";
    expect(shellCommandReport("!cat note.md", { ...ran, output: printed })).toBe(
      `!cat note.md\n\n\`\`\`\`\`\n${printed}\n\`\`\`\`\``
    );
  });

  test("say so for a command that printed nothing, so every message has an answer", () => {
    expect(shellCommandReport("!true", { ...ran, output: "" })).toBe(
      "!true\n\nThe command printed nothing."
    );
  });

  test("end with the status of a command that did not exit 0", () => {
    expect(
      shellCommandReport("!exit 3", {
        ...ran,
        output: "",
        status: "The command ended with exit status 3.",
      })
    ).toBe("!exit 3\n\nThe command printed nothing.\n\nThe command ended with exit status 3.");
  });

  test("tell the agent whose command it was before the command itself", () => {
    expect(shellCommandMessage(shellCommandReport(line, ran))).toEndWith(
      "\n\n!printf hi\n\n```\nhi\n```"
    );
    expect(shellCommandMessage(shellCommandReport(line, ran))).toStartWith(
      "A person ran this shell"
    );
  });

  // The fence marks where the output ends in the agent's copy too: a file or a `curl` response
  // that prints the heading's own line must not reach the agent as if Dispatch had written it.
  test("mark where the output ends in the agent's copy", () => {
    const printed =
      "A person ran this shell command in this session from Dispatch. Nothing is asked of you; this is the command and what it printed.";
    const message = shellCommandMessage(
      shellCommandReport("!cat note", { ...ran, output: printed })
    );
    expect(message).toEndWith(`!cat note\n\n\`\`\`\n${printed}\n\`\`\``);
  });

  test("name the command still running when one already runs", () => {
    expect(shellCommandBusyReport(line, "sleep 600")).toBe(
      "!printf hi\n\nThe command was not run: this session is still running !sleep 600."
    );
  });

  test("say a session shutting down ran nothing, so that message is answered too", () => {
    expect(shellCommandShutdownReport(line)).toBe(
      "!printf hi\n\nThe command was not run: this session is shutting down."
    );
  });

  // The command ran, and the agent of the session it was asked of was handed no copy: the host
  // had moved to another conversation by the time it ended (the `sessionOpen` guard in
  // `runShellCommandTurn`). The person reading the reply, and the live view of the session that
  // ran it, are told that rather than left to assume the agent read the output. The text still
  // opens with the person's line, so the view reads it back as this message's own report.
  test("say the agent was handed no output, keeping the person's line at the opening", () => {
    expect(shellCommandWithheldReport(shellCommandReport(line, ran))).toBe(
      "!printf hi\n\n```\nhi\n```\n\nThe agent was not handed this output: this session is no longer the one open here."
    );
    for (const sent of ["!ls", "! ls", "!  git status", "!ls\t"]) {
      const withheld = shellCommandWithheldReport(
        shellCommandReport(sent, { ...ran, output: "one.txt" })
      );
      expect(completedShellOutput(withheld, sent)).toBe(
        "```\none.txt\n```\n\nThe agent was not handed this output: this session is no longer the one open here."
      );
    }
  });

  // The space a person typed after the mark is theirs, and so is a tab after the command: the
  // live view reads each of these texts back against the message's stored body
  // (`isShellCommandReport`), so one opening with the trimmed command matches nothing there and
  // the person's line is drawn a second time, once as their message and once as the report.
  test("open with the person's line as they sent it, the spacing around the mark kept", () => {
    for (const sent of ["!ls", "! ls", "!  git status", "!ls\t"]) {
      const report = shellCommandReport(sent, { ...ran, output: "one.txt" });
      const busy = shellCommandBusyReport(sent, "sleep 600");
      const shutdown = shellCommandShutdownReport(sent);
      const moved = shellCommandMovedReport(sent);
      expect(report).toBe(`${sent}\n\n\`\`\`\none.txt\n\`\`\``);
      expect(busy).toBe(
        `${sent}\n\nThe command was not run: this session is still running !sleep 600.`
      );
      expect(shutdown).toBe(`${sent}\n\nThe command was not run: this session is shutting down.`);
      expect(moved).toBe(
        `${sent}\n\nThe command was not run: this session is no longer the one open here.`
      );
      expect(isShellCommandReport(report, sent)).toBe(true);
      expect(isShellCommandReport(busy, sent)).toBe(true);
      expect(isShellCommandReport(shutdown, sent)).toBe(true);
      expect(isShellCommandReport(moved, sent)).toBe(true);
      expect(completedShellOutput(busy, sent)).toBeUndefined();
      expect(completedShellOutput(shutdown, sent)).toBeUndefined();
      expect(completedShellOutput(moved, sent)).toBeUndefined();
    }
    // What ran is still the trimmed command, which is what the CLI's own bang handler runs.
    expect(shellCommandFrom("! ls")).toBe("ls");
    expect(shellCommandFrom("!ls\t")).toBe("ls");
  });
});
