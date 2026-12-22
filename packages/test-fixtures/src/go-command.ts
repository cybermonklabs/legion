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
import { existsSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { constants, tmpdir } from "node:os";
import { join, resolve } from "node:path";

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
 * A synchronous spawn hands back a pipe's bytes only once go exits, so a bun child (TEE) runs go
 * and copies its standard error to this process's as go writes it, and to a file this reads once
 * go has ended. go's environment reaches no argument of any process, since any user of the host
 * can read a process's arguments in /proc/<pid>/cmdline: this writes it to a file only its owner
 * reads, in a directory of its own, and the child hands it to go as go's environment. The child
 * starts with an empty environment, since bun acts on variables of its own (BUN_OPTIONS can make
 * it preload a script), in that directory, where no bunfig.toml preloads one, and with
 * --no-env-file, so it reads no .env file. A signal that ends go reaches this process as the
 * child's exit status 128 + n, which is read back as that signal: go's own exit codes stay below
 * 128. A signal that ends the child itself is Bun's signalCode.
 */
export function goSpawnSync(args: readonly string[], command: GoCommandSync): GoRun {
  const scratch = mkdtempSync(join(tmpdir(), "go-output-"));
  try {
    const kept = join(scratch, "stderr");
    const environment = join(scratch, "environment.json");
    writeFileSync(environment, JSON.stringify(command.env ?? process.env), { mode: 0o600 });
    const run = Bun.spawnSync(
      [
        process.execPath,
        "--no-env-file",
        "-e",
        TEE,
        environment,
        kept,
        resolve(command.cwd),
        ...args,
      ],
      {
        cwd: scratch,
        stdin: command.stdin ?? "ignore",
        stdout: "pipe",
        stderr: "inherit",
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

/**
 * The program goSpawnSync's bun child runs: go with the arguments after the first three, in the
 * directory the third names, with the environment the JSON file the first names holds, and the
 * child's standard input. go's standard output is the child's, and its standard error goes to the
 * child's and to the file the second names. The child exits with go's status, or 128 + n where
 * signal n ended go; where go does not start, it writes why to both and exits 127, as a shell does.
 */
const TEE = `
const [environment, kept, cwd, ...args] = process.argv.slice(1);
const env = JSON.parse(require("node:fs").readFileSync(environment, "utf8"));
let go;
try {
  go = Bun.spawn(["go", ...args], { cwd, env, stdin: "inherit", stdout: "inherit", stderr: "pipe" });
} catch (error) {
  const why = \`go did not start: \${error instanceof Error ? error.message : error}\\n\`;
  require("node:fs").writeFileSync(kept, why);
  process.stderr.write(why);
  process.exit(127);
}
const file = Bun.file(kept).writer();
for await (const chunk of go.stderr) {
  process.stderr.write(chunk);
  file.write(chunk);
}
await file.end();
await go.exited;
process.exit(go.signalCode === null ? go.exitCode : 128 + require("node:os").constants.signals[go.signalCode]);
`;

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
