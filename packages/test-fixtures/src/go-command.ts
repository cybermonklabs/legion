/**
 * A go command a test starts, run so that what go writes on its standard error reaches this
 * process's as go writes it. A test that only collects go's standard error shows nothing until go
 * exits, and a module download that stalls into the test's timeout never exits: the timeout ends
 * the test with the bytes unread, and the log does not name the download.
 *
 * {@link goOutput} runs under Node as well as Bun: Playwright's runner loads the Dispatch e2e
 * harness (packages/dispatch/e2e/harness-postgres.ts) under Node, which takes this module through
 * the package's `default` export condition. {@link goOutputSync} and {@link goSpawnSync} need Bun.
 */
import { spawn } from "node:child_process";
import { existsSync, mkdtempSync, readFileSync, rmSync } from "node:fs";
import { constants, tmpdir } from "node:os";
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

/** A synchronous go command's directory, environment and standard input (goSpawnSync). */
export type GoCommandSync = GoCommand & {
  readonly env?: Readonly<Record<string, string | undefined>>;
  readonly stdin?: Uint8Array | "inherit" | "ignore";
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
 * throwing; go's standard error also reaches this process's as go writes it. `command.stdin` is
 * go's standard input: bytes, "inherit" for this process's, or "ignore" for none, which is what
 * it is when left out, as for Bun.spawnSync. `command.env`, when set, is go's whole environment;
 * left out, go inherits this process's.
 *
 * A synchronous spawn hands back a pipe's bytes only once go exits, so bash tees go's standard
 * error (TEE): to this process's as go writes it, and to a file this reads once go has ended.
 * bash takes state of its own from the environment it starts in and adds variables to the
 * environment of each command it runs, so it starts with PATH alone, which finds env and tee, and
 * gets the environment go is given only as arguments, from which `env -i` makes go's whole
 * environment. A signal that ends go reaches this process as bash's exit status 128 + n, which is
 * read back as that signal: go's own exit codes stay below 128. A signal that ends bash itself is
 * Bun's signalCode.
 */
export function goSpawnSync(args: readonly string[], command: GoCommandSync): GoRun {
  const scratch = mkdtempSync(join(tmpdir(), "go-output-"));
  try {
    const kept = join(scratch, "stderr");
    const environment = command.env ?? process.env;
    const assigned = Object.entries(environment).flatMap(([name, value]) =>
      value === undefined ? [] : [`${name}=${value}`]
    );
    const path = environment["PATH"];
    const run = Bun.spawnSync(
      ["bash", "-c", TEE, kept, String(assigned.length), ...assigned, ...args],
      {
        cwd: command.cwd,
        stdin: command.stdin ?? "ignore",
        stdout: "pipe",
        stderr: "inherit",
        env: path === undefined ? {} : { PATH: path },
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

/**
 * go with its standard error piped through tee, which writes it to bash's own standard error and
 * to the file named by $0, while go's standard output keeps bash's (fd 3 carries it past the
 * pipe). $1 counts the NAME=VALUE arguments after it, which `env -i` makes go's whole environment,
 * and the arguments after those are go's; `--` keeps a name that begins with `-` from reading as an
 * option of env. A pipeline is waited for whole, so the file is complete when bash exits with go's
 * status.
 */
const TEE = [
  // biome-ignore lint/suspicious/noTemplateCurlyInString: bash's own array expansion, not a template.
  'assigned=("${@:2:$1}")',
  'shift "$((1 + $1))"',
  // biome-ignore lint/suspicious/noTemplateCurlyInString: bash's own array expansion, not a template.
  '{ env -i -- "${assigned[@]}" go "$@" 2>&1 1>&3 3>&- | tee -- "$0" >&2 3>&-; status=$PIPESTATUS; } 3>&1',
  'exit "$status"',
].join("\n");

function failure(
  args: readonly string[],
  command: GoCommand,
  code: number | string | null,
  stdout: string,
  stderr: string
) {
  const out = stdout === "" || stdout.endsWith("\n") ? stdout : `${stdout}\n`;
  return new Error(
    `go ${args.join(" ")} in ${command.cwd} exited ${code}:\n${out}--- standard error ---\n${stderr}`
  );
}
