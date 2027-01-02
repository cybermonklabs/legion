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
import { settled, timeLeft } from "@legion/test-fixtures/wait";
import { procmgr } from "@oh-my-pi/pi-utils";
import {
  runShellCommand,
  type ShellCommandResult,
  shellCommandBusyReport,
  shellCommandMessage,
  shellCommandMovedReport,
  shellCommandReport,
  shellCommandShutdownReport,
  shellCommandStoppedReport,
  shellCommandWithheldReport,
} from "./typed-shell";

function scratch(): string {
  return mkdtempSync(join(tmpdir(), "typed-shell-test-"));
}

function alive(pid: number): boolean {
  try {
    process.kill(pid, 0);
    return true;
  } catch {
    return false;
  }
}

interface HeldStep {
  readonly what: string;
  readonly holds: () => boolean;
  readonly act: (stop: () => void) => void;
}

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

function deadlineLimitMs(): number {
  return Math.floor(timeLeft());
}

function wroteIn(directory: string, name: string): () => boolean {
  return () => existsSync(join(directory, name));
}

const ANSWERS_PINGS = "while :; do if [ -f ping ]; then rm -f ping; : > pong; fi; sleep 0.01; done";

describe("running a person's command", () => {
  beforeEach(() => {
    procmgr.__resetShellConfigCacheForTests();
  });
  afterEach(() => {
    jest.useRealTimers();
    procmgr.__resetShellConfigCacheForTests();
  });

  test("answers with what it printed, and names no status for one that exited 0", async () => {
    const directory = scratch();
    try {
      const result = await runShellCommand("printf hi", {
        cwd: directory,
        limitMs: deadlineLimitMs(),
      });
      expect(result).toEqual({ cut: false, output: "hi", status: undefined, keptBytes: 2 });
    } finally {
      rmSync(directory, { recursive: true, force: true });
    }
  });

  test("runs in the directory it was given", async () => {
    const directory = scratch();
    try {
      const result = await runShellCommand("pwd -P", {
        cwd: directory,
        limitMs: deadlineLimitMs(),
      });
      expect(result.output).toBe(directory);
    } finally {
      rmSync(directory, { recursive: true, force: true });
    }
  });

  // If this test fails because it is brittle, delete it.
  test("runs with the session's own environment", async () => {
    const directory = scratch();
    process.env.TYPED_SHELL_TEST_VARIABLE = "from the session";
    try {
      const result = await runShellCommand('printf %s "$TYPED_SHELL_TEST_VARIABLE"', {
        cwd: directory,
        limitMs: deadlineLimitMs(),
      });
      expect(result.output).toBe("from the session");
    } finally {
      delete process.env.TYPED_SHELL_TEST_VARIABLE;
      rmSync(directory, { recursive: true, force: true });
    }
  });

  // If this test fails because it is brittle, delete it.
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
        limitMs: deadlineLimitMs(),
      });
      expect(result.output).toBe(named);
    } finally {
      if (before === undefined) delete process.env.SHELL;
      else process.env.SHELL = before;
      rmSync(directory, { recursive: true, force: true });
    }
  });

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
        limitMs: deadlineLimitMs(),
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
      const result = await runShellCommand("pwd -P", {
        cwd: directory,
        limitMs: deadlineLimitMs(),
      });
      expect(result.output).toBe(realpathSync(directory));
      const names = await runShellCommand('printf "[%s][%s]" "$BASH_ENV" "$ENV"', {
        cwd: directory,
        limitMs: deadlineLimitMs(),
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

  // If this test fails because it is brittle, delete it.
  test("passes `-f` to a zsh, whose `.zshenv` no environment closes", async () => {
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
        `  limitMs: ${deadlineLimitMs()},`,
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

  // If this test fails because it is brittle, delete it.
  test("hands the command the host's environment, which carries no `GIT_DIR`", async () => {
    const directory = scratch();
    const before = process.env.GIT_DIR;
    process.env.GIT_DIR = "/elsewhere/.git";
    try {
      const result = await runShellCommand(
        'if [ -z "$GIT_DIR" ]; then printf unset; else printf %s "$GIT_DIR"; fi',
        { cwd: directory, limitMs: deadlineLimitMs() }
      );
      expect(result.output).toBe("unset");
      expect(procmgr.getShellConfig().env.GIT_DIR).toBeUndefined();
    } finally {
      if (before === undefined) delete process.env.GIT_DIR;
      else process.env.GIT_DIR = before;
      rmSync(directory, { recursive: true, force: true });
    }
  });

  // If this test fails because it is brittle, delete it.
  test("puts `PI_SHELL_PREFIX` before the command", async () => {
    const directory = scratch();
    process.env.PI_SHELL_PREFIX = "printf before:;";
    try {
      const result = await runShellCommand("printf after", {
        cwd: directory,
        limitMs: deadlineLimitMs(),
      });
      expect(result.output).toBe("before:after");
    } finally {
      delete process.env.PI_SHELL_PREFIX;
      rmSync(directory, { recursive: true, force: true });
    }
  });

  // If this test fails because it is brittle, delete it.
  test("adds the five variables the host adds to a shell command's environment", async () => {
    const directory = scratch();
    try {
      const result = await runShellCommand(
        'printf \'%s|%s|%s|%s|%s\' "$GIT_EDITOR" "$GPG_TTY" "$OMPCODE" "$CLAUDECODE" "$CI"',
        { cwd: directory, limitMs: deadlineLimitMs() }
      );
      expect(result.output).toBe("true|not a tty|1|1|true");
      const shell = await runShellCommand('printf %s "$SHELL"', {
        cwd: directory,
        limitMs: deadlineLimitMs(),
      });
      expect(statSync(shell.output).isFile()).toBe(true);
    } finally {
      rmSync(directory, { recursive: true, force: true });
    }
  });

  // If this test fails because it is brittle, delete it.
  test("leaves `CI` out when `PI_BASH_NO_CI` is set", async () => {
    const directory = scratch();
    const before = process.env.CI;
    process.env.PI_BASH_NO_CI = "1";
    delete process.env.CI;
    try {
      const result = await runShellCommand(
        'if [ -z "$CI" ]; then printf unset; else printf %s "$CI"; fi',
        { cwd: directory, limitMs: deadlineLimitMs() }
      );
      expect(result.output).toBe("unset");
    } finally {
      delete process.env.PI_BASH_NO_CI;
      if (before !== undefined) process.env.CI = before;
      rmSync(directory, { recursive: true, force: true });
    }
  });

  // If this test fails because it is brittle, delete it.
  test("names the exit status of a command that failed", async () => {
    const directory = scratch();
    try {
      const result = await runShellCommand("exit 3", {
        cwd: directory,
        limitMs: deadlineLimitMs(),
      });
      expect(result.status).toBe("The command ended with exit status 3.");
      expect(result.output).toBe("");
    } finally {
      rmSync(directory, { recursive: true, force: true });
    }
  });

  test.if(process.platform === "linux")(
    "names a signal Bun gives as a number, in a report Dispatch reads as complete",
    async () => {
      const directory = scratch();
      try {
        const result = await runShellCommand("kill -36 $$", {
          cwd: directory,
          limitMs: deadlineLimitMs(),
        });
        expect(result.status).toBe("The command was killed by 36.");
        const report = shellCommandReport("!kill -36 $$", result);
        expect(completedShellOutput(report, "!kill -36 $$")).toBe(
          "The command printed nothing.\n\nThe command was killed by 36."
        );
      } finally {
        rmSync(directory, { recursive: true, force: true });
      }
    }
  );

  // If this test fails because it is brittle, delete it.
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

  // If this test fails because it is brittle, delete it.
  test("keeps what the shell itself printed on its error stream", async () => {
    const directory = scratch();
    try {
      const result = await runShellCommand("!printf hi", {
        cwd: directory,
        limitMs: deadlineLimitMs(),
      });
      expect(result.output).toContain("!printf");
      expect(result.status).toBe("The command ended with exit status 127.");
    } finally {
      rmSync(directory, { recursive: true, force: true });
    }
  });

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

  // If this test fails because it is brittle, delete it.
  test("cuts output past the bound and says so in each text", async () => {
    const directory = scratch();
    try {
      const result = await runShellCommand("printf 'a%.0s' $(seq 1 20000)", {
        cwd: directory,
        limitMs: deadlineLimitMs(),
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

  // If this test fails because it is brittle, delete it.
  test("does not split a surrogate pair when cutting output at the bound", async () => {
    const directory = scratch();
    try {
      const pad = SHELL_OUTPUT_MAX - 1;
      const emoji = "\u{1F600}";
      const result = await runShellCommand(
        `printf '%s' "$(printf 'a%.0s' $(seq 1 ${pad}))${emoji}z"`,
        {
          cwd: directory,
          limitMs: deadlineLimitMs(),
        }
      );
      expect(result.cut).toBe(true);
      expect(result.output).not.toMatch(/[\uD800-\uDFFF]/u);
      expect(result.output.length).toBeLessThanOrEqual(SHELL_OUTPUT_MAX);
    } finally {
      rmSync(directory, { recursive: true, force: true });
    }
  });

  // If this test fails because it is brittle, delete it.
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
      expect(result.keptBytes).toBeLessThanOrEqual(bound);
    } finally {
      restore();
      rmSync(directory, { recursive: true, force: true });
    }
  });

  test("drops the control characters Dispatch cannot store, keeping line breaks and tabs", async () => {
    const directory = scratch();
    try {
      const result = await runShellCommand("printf 'a\\0b\\rc\\td\\ne\\07f'", {
        cwd: directory,
        limitMs: deadlineLimitMs(),
      });
      expect(result.output).toBe("abc\td\nef");
      expect(result.output).not.toContain("\u0000");
    } finally {
      rmSync(directory, { recursive: true, force: true });
    }
  });

  // If this test fails because it is brittle, delete it.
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

  // If this test fails because it is brittle, delete it.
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
      expect(alive(pidIn("holder"))).toBe(true);
    } finally {
      rmSync(directory, { recursive: true, force: true });
    }
  });

  for (const { how, end, code } of [
    { how: "exits", end: "process.exit(0);", code: 0 },
    { how: "is killed by SIGKILL", end: 'process.kill(process.pid, "SIGKILL");', code: null },
  ]) {
    test(`leaves nothing running when the process that started the command ${how} first`, async () => {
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
        await settled("the command's process to end", processEnded(pid));
      } finally {
        rmSync(directory, { recursive: true, force: true });
      }
    });
  }
});

describe("the texts a command becomes", () => {
  const line = "!printf hi";
  const ran = {
    cut: false,
    output: "hi",
    status: undefined,
    keptBytes: 2,
  };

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
  // If this test fails because it is brittle, delete it.
  test.each(reportCases)("reads the writer's %s report", (_form, changes, expected) => {
    const sent = "! printf hi\t";
    const report = shellCommandReport(sent, { ...ran, ...changes });
    expect(completedShellOutput(report, sent)).toBe(expected);
    const withheld = shellCommandWithheldReport(report);
    expect(completedShellOutput(withheld, sent)).toBe(`${expected}\n\n${withheldNotice}`);
  });

  test("have the form that the Go programs write", () => {
    const rows: {
      name: string;
      line: string;
      ended: { output: string; exitCode: number | null; ended: string };
      report: string;
    }[] = JSON.parse(
      readFileSync(
        new URL("../../contracts/fixtures/shell-command-reports.json", import.meta.url),
        "utf8"
      )
    );
    expect(rows).not.toBeEmpty();
    for (const { name, line, ended, report } of rows) {
      let status: string | undefined;
      if (ended.ended === "limit") status = SHELL_COMMAND_REPORT_TEXT.timeout(120_000);
      else if (ended.ended !== "exit") status = SHELL_COMMAND_REPORT_TEXT.stopped;
      else if (ended.exitCode !== 0) status = SHELL_COMMAND_REPORT_TEXT.exitStatus(ended.exitCode);
      const output = ended.output.trimEnd();
      expect(shellCommandReport(line, { ...ran, output, status }), name).toBe(report);
      expect(isShellCommandReport(report, line), name).toBe(true);
    }
  });

  test("fence output Markdown would otherwise read as its own", () => {
    const printed = "--- a/file\n+++ b/file\n@@ -1 +1 @@\n-one *two*\n+one _two_";
    expect(shellCommandReport("!git diff", { ...ran, output: printed })).toBe(
      `!git diff\n\n\`\`\`\n${printed}\n\`\`\``
    );
  });

  // If this test fails because it is brittle, delete it.
  test("tell the agent whose command it was before the command itself", () => {
    expect(shellCommandMessage(shellCommandReport(line, ran))).toEndWith(
      "\n\n!printf hi\n\n```\nhi\n```"
    );
    expect(shellCommandMessage(shellCommandReport(line, ran))).toStartWith(
      "A person ran this shell"
    );
  });

  // If this test fails because it is brittle, delete it.
  test("mark where the output ends in the agent's copy", () => {
    const printed =
      "A person ran this shell command in this session from Dispatch. Nothing is asked of you; this is the command and what it printed.";
    const message = shellCommandMessage(
      shellCommandReport("!cat note", { ...ran, output: printed })
    );
    expect(message).toEndWith(`!cat note\n\n\`\`\`\n${printed}\n\`\`\``);
  });

  // If this test fails because it is brittle, delete it.
  test("name the command still running when one already runs", () => {
    expect(shellCommandBusyReport(line, "sleep 600")).toBe(
      "!printf hi\n\nThe command was not run: this session is still running !sleep 600."
    );
  });

  // If this test fails because it is brittle, delete it.
  test("say a session shutting down ran nothing, so that message is answered too", () => {
    expect(shellCommandShutdownReport(line)).toBe(
      "!printf hi\n\nThe command was not run: this session is shutting down."
    );
  });

  // If this test fails because it is brittle, delete it.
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

  // If this test fails because it is brittle, delete it.
  test("open with the person's line as they sent it, the spacing around the mark kept", () => {
    for (const sent of ["!ls", "! ls", "!  git status", "!ls\t"]) {
      const report = shellCommandReport(sent, { ...ran, output: "one.txt" });
      const busy = shellCommandBusyReport(sent, "sleep 600");
      const shutdown = shellCommandShutdownReport(sent);
      const moved = shellCommandMovedReport(sent);
      const stopped = shellCommandStoppedReport(sent);
      expect(report).toBe(`${sent}\n\n\`\`\`\none.txt\n\`\`\``);
      expect(busy).toBe(
        `${sent}\n\nThe command was not run: this session is still running !sleep 600.`
      );
      expect(shutdown).toBe(`${sent}\n\nThe command was not run: this session is shutting down.`);
      expect(moved).toBe(
        `${sent}\n\nThe command was not run: this session is no longer the one open here.`
      );
      expect(stopped).toBe(
        `${sent}\n\nThe command was not run: the session was stopped before the command started.`
      );
      expect(isShellCommandReport(report, sent)).toBe(true);
      expect(isShellCommandReport(busy, sent)).toBe(true);
      expect(isShellCommandReport(shutdown, sent)).toBe(true);
      expect(isShellCommandReport(moved, sent)).toBe(true);
      expect(isShellCommandReport(stopped, sent)).toBe(true);
      expect(completedShellOutput(busy, sent)).toBeUndefined();
      expect(completedShellOutput(shutdown, sent)).toBeUndefined();
      expect(completedShellOutput(moved, sent)).toBeUndefined();
      expect(completedShellOutput(stopped, sent)).toBeUndefined();
    }
    expect(shellCommandFrom("! ls")).toBe("ls");
    expect(shellCommandFrom("!ls\t")).toBe("ls");
  });
});
