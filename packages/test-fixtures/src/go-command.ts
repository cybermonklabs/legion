import { spawn } from "node:child_process";
import { existsSync, mkdtempSync, readFileSync, rmSync } from "node:fs";
import { constants, tmpdir } from "node:os";
import { join, resolve } from "node:path";

export interface GoCommand {
  readonly cwd: string;
}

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

export type GoCommandSync = GoCommand & {
  readonly env?: Readonly<Record<string, string | undefined>>;
  readonly stdin?: Uint8Array;
  readonly quiet?: boolean;
};

export function goOutputSync(args: readonly string[], command: GoCommandSync): string {
  const run = goSpawnSync(args, command);
  if (run.exitCode !== 0) {
    throw failure(args, command, run.exitCode ?? run.signalCode, run.stdout, run.stderr);
  }
  return run.stdout;
}

export type GoRun = { readonly stdout: string; readonly stderr: string } & (
  | { readonly exitCode: number; readonly signalCode: null }
  | { readonly exitCode: null; readonly signalCode: string }
);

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
    if (run.signalCode)
      return { exitCode: null, signalCode: String(run.signalCode), stdout, stderr };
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
