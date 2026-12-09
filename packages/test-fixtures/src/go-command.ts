/**
 * A go command a test starts, run so that what go writes on its standard error reaches this
 * process's as go writes it. A test that only collects go's standard error shows nothing until go
 * exits, and a module download that stalls into the test's timeout never exits: the timeout ends
 * the test with the bytes unread, and the log does not name the download.
 *
 * {@link goOutput} runs under Node as well as Bun: Playwright's runner loads the Dispatch e2e
 * harness (packages/dispatch/e2e/harness-postgres.ts) under Node, which takes this module through
 * the package's `default` export condition. {@link goOutputSync} needs Bun.
 */
import { spawn } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

/** The directory a go command runs in. */
export interface GoCommand {
  readonly cwd: string;
}

/**
 * Runs `go <args>` and returns its standard output, with go's standard error going to this
 * process's as go writes it. It throws when go exits non-zero, naming the command and carrying
 * what go wrote on both streams. `command.env`, when set, is go's whole environment; left out, go
 * inherits this process's. An abort of `command.signal` sends go SIGINT, not SIGTERM: cmd/go
 * handles it, waiting for its compile and link and removing $WORK, and goOutput waits for go to
 * exit before it throws, as for any exit but 0.
 */
export async function goOutput(
  args: readonly string[],
  command: GoCommand & {
    readonly env?: Readonly<Record<string, string>>;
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

/**
 * {@link goOutput} for a caller that cannot wait on a promise, with `stdin` as go's standard
 * input (this process's when unset). A synchronous spawn hands back a pipe's bytes only once go
 * exits, so bash tees go's standard error: to this process's as go writes it, and to a file the
 * failure reads.
 */
export function goOutputSync(
  args: readonly string[],
  command: GoCommand & { readonly stdin?: Uint8Array }
): string {
  const scratch = mkdtempSync(join(tmpdir(), "go-output-"));
  try {
    const kept = join(scratch, "stderr");
    const run = Bun.spawnSync(["bash", "-c", TEE, kept, ...args], {
      cwd: command.cwd,
      stdin: command.stdin ?? "inherit",
      stdout: "pipe",
      stderr: "inherit",
    });
    const stdout = run.stdout.toString();
    if (run.exitCode !== 0) {
      throw failure(args, command, run.exitCode, stdout, readFileSync(kept, "utf8"));
    }
    return stdout;
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
}

/**
 * go with its standard error piped through tee, which writes it to bash's own standard error and
 * to the file named by $0, while go's standard output keeps bash's (fd 3 carries it past the
 * pipe). A pipeline is waited for whole, so the file is complete when bash exits with go's status.
 */
const TEE =
  '{ go "$@" 2>&1 1>&3 3>&- | tee -- "$0" >&2 3>&-; status=$PIPESTATUS; } 3>&1; exit "$status"';

function failure(
  args: readonly string[],
  command: GoCommand,
  code: number | NodeJS.Signals | null,
  stdout: string,
  stderr: string
) {
  return new Error(`go ${args.join(" ")} in ${command.cwd} exited ${code}:\n${stdout}${stderr}`);
}
