/**
 * A go command a test starts, run so that what go writes on its standard error reaches this
 * process's as go writes it. A test that only collects go's standard error shows nothing until go
 * exits, and a module download that stalls into the test's timeout never exits: the timeout ends
 * the test with the bytes unread, and the log does not name the download. A synchronous run given
 * `quiet` ({@link goSpawnSync}) gives that up: go's standard error reaches only what the run
 * answers and the error a failure throws, so a download that stalls shows nothing until go exits.
 *
 * {@link goOutput} runs under Node as well as Bun: Playwright's runner loads the Dispatch e2e
 * harness (packages/dispatch/e2e/harness-postgres.ts) under Node, which takes this module through
 * the package's `default` export condition. {@link goOutputSync} and {@link goSpawnSync} need Bun.
 */
import { spawn } from "node:child_process";
import { existsSync, mkdtempSync, readFileSync, rmSync } from "node:fs";
import { constants, tmpdir } from "node:os";
import { join, resolve } from "node:path";

/** The directory a go command runs in. */
export interface GoCommand {
  readonly cwd: string;
}

/**
 * Runs `go <args>` and returns its standard output, with go's standard error going to this
 * process's as go writes it. It throws when go exits non-zero, naming the command and carrying
 * what go wrote on both streams, with go's standard error alone as the error's `stderr`, for a
 * caller whose command line holds a secret that its own message leaves out. `command.env`, when
 * set, is go's whole environment; left out, go inherits this process's. An abort of
 * `command.signal` sends go SIGINT, not SIGTERM: cmd/go handles it, waiting for its compile and
 * link and removing $WORK, and goOutput waits for go to exit before it throws, as for any exit
 * but 0.
 */
export async function goOutput(
  args: readonly string[],
  command: GoCommand & {
    readonly env?: Readonly<Record<string, string | undefined>>;
    readonly signal?: AbortSignal;
  }
): Promise<string> {
  const child = spawn("go", args, {
    cwd: command.cwd,
    stdio: ["ignore", "pipe", "pipe"],
    ...(command.env === undefined ? {} : { env: { ...command.env } }),
    ...(command.signal === undefined ? {} : { signal: command.signal, killSignal: "SIGINT" }),
  });
  const stdout: Buffer[] = [];
  const errors: Buffer[] = [];
  child.stdout.on("data", (chunk: Buffer) => stdout.push(chunk));
  child.stderr.on("data", (chunk: Buffer) => {
    process.stderr.write(chunk);
    errors.push(chunk);
  });
  // `close` comes once go has exited and both of its streams have ended, so every byte is read;
  // `error` comes instead when go could not be started. An abort of the signal also comes as
  // `error`, while go still runs, so then its `close` ends the wait.
  const ended = Promise.withResolvers<number | NodeJS.Signals | null>();
  child.once("error", (error) => {
    if (child.pid === undefined || command.signal?.aborted !== true) ended.reject(error);
  });
  child.once("close", (status, signal) => ended.resolve(status ?? signal));
  const code = await ended.promise;
  const out = Buffer.concat(stdout).toString();
  if (code !== 0) throw failure(args, command, code, out, Buffer.concat(errors).toString());
  return out;
}

/** A synchronous go command's directory, environment and standard input (goSpawnSync), and
 * whether go's standard error stays off this process's own (`quiet`). */
export type GoCommandSync = GoCommand & {
  readonly env?: Readonly<Record<string, string | undefined>>;
  readonly stdin?: Uint8Array;
  readonly quiet?: boolean;
};

/**
 * {@link goOutput} for a caller that cannot wait on a promise: {@link goSpawnSync}'s run of go,
 * returning its standard output, and throwing as goOutput does when go ends any way but exit 0.
 */
export function goOutputSync(args: readonly string[], command: GoCommandSync): string {
  const run = goSpawnSync(args, command);
  if (run.exitCode !== 0) {
    throw failure(args, command, run.exitCode ?? run.signalCode, run.stdout, run.stderr);
  }
  return run.stdout;
}

/** How a go command goSpawnSync ran ended: its exit code, or the signal that ended it. */
export type GoRun = { readonly stdout: string; readonly stderr: string } & (
  | { readonly exitCode: number; readonly signalCode: null }
  | { readonly exitCode: null; readonly signalCode: string }
);

/**
 * Runs `go <args>` and answers how it ended, its standard output and its standard error, without
 * throwing; go's standard error also reaches this process's as go writes it, unless
 * `command.quiet`, for a caller whose own standard error is part of what it answers, such as the
 * skill-scenario rig's panes. `command.stdin` is go's standard input, which is none when it is
 * left out or empty.
 * `command.env`, when set, is go's whole environment; left out, go inherits this process's.
 *
 * A synchronous spawn hands back a pipe's bytes only once go exits, so a bun child (go-tee.ts) runs
 * go and copies its standard error to this process's as go writes it, and to a file this reads once
 * go has ended. go's environment is often a secret, so it lives only in this process, on the
 * child's standard input, a memory file that Bun makes, which no path names and which ends with the
 * child, and in go's own environment: never in a process's arguments, which any user of the host
 * reads in /proc/<pid>/cmdline, and never in a file on disk, which another process of the same user
 * could read, and which a caller killed mid-run would leave behind. This writes it on the child's
 * standard input, framed ahead of go's own (go-tee.ts says how). The child starts with an empty
 * environment, since bun acts on variables of its own (BUN_OPTIONS can make it preload a script),
 * in a directory of its own, where no bunfig.toml preloads one, and with --no-env-file, so it reads
 * no .env file. A signal that ends go reaches this process as the child's exit status 128 + n,
 * which is read back as that signal: go's own exit codes stay below 128. A signal that ends the
 * child itself is Bun's signalCode.
 */
export function goSpawnSync(args: readonly string[], command: GoCommandSync): GoRun {
  const scratch = mkdtempSync(join(tmpdir(), "go-output-"));
  try {
    const kept = join(scratch, "stderr");
    const environment = Buffer.from(JSON.stringify(command.env ?? process.env));
    const frame = Buffer.concat([
      Buffer.from(`${environment.length}\n`),
      environment,
      command.stdin ?? Buffer.alloc(0),
    ]);
    const run = Bun.spawnSync(
      [
        process.execPath,
        "--no-env-file",
        join(import.meta.dir, "go-tee.ts"),
        kept,
        resolve(command.cwd),
        ...args,
      ],
      {
        cwd: scratch,
        stdin: frame,
        stdout: "pipe",
        stderr: command.quiet ? "ignore" : "inherit",
        env: {},
      }
    );
    const stdout = run.stdout.toString();
    const stderr = existsSync(kept) ? readFileSync(kept, "utf8") : "";
    if (run.signalCode) return { exitCode: null, signalCode: run.signalCode, stdout, stderr };
    const killedBy = run.exitCode - 128;
    const signal = Object.entries(constants.signals).find(
      ([, n]) => killedBy > 0 && n === killedBy
    );
    return signal === undefined
      ? { exitCode: run.exitCode, signalCode: null, stdout, stderr }
      : { exitCode: null, signalCode: signal[0], stdout, stderr };
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
}

function failure(
  args: readonly string[],
  command: GoCommand,
  code: number | string | null,
  stdout: string,
  stderr: string
) {
  const out = stdout === "" || stdout.endsWith("\n") ? stdout : `${stdout}\n`;
  return Object.assign(
    new Error(
      `go ${args.join(" ")} in ${command.cwd} exited ${code}:\n${out}--- standard error ---\n${stderr}`
    ),
    { stderr }
  );
}
