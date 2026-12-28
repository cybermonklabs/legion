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
  // Bun.spawn, not node:child_process: Bun 1.4.4's node:child_process reports a signal it names by
  // number, such as a real-time signal, as exit 0. Bun.spawn's own default environment is the one
  // the process started with, so the environment is copied as it is now.
  const child = Bun.spawn(["go", ...args], {
    cwd: command.cwd,
    stdin: "ignore",
    stdout: "pipe",
    stderr: "pipe",
    env: { ...(command.env ?? process.env) },
    ...(command.signal === undefined ? {} : { signal: command.signal, killSignal: "SIGINT" }),
  });
  const errors: Uint8Array[] = [];
  const teeErrors = async () => {
    const reader = child.stderr.getReader();
    for (let read = await reader.read(); !read.done; read = await reader.read()) {
      process.stderr.write(read.value);
      errors.push(read.value);
    }
  };
  const [out] = await Promise.all([new Response(child.stdout).text(), teeErrors(), child.exited]);
  if (child.exitCode !== 0) {
    throw failure(args, command, child, out, Buffer.concat(errors).toString());
  }
  return out;
}

export type GoCommandSync = GoCommand & {
  readonly env?: Readonly<Record<string, string | undefined>>;
  readonly stdin?: Uint8Array;
  readonly quiet?: boolean;
};

export function goOutputSync(args: readonly string[], command: GoCommandSync): string {
  const run = goSpawnSync(args, command);
  if (run.exitCode !== 0) throw failure(args, command, run, run.stdout, run.stderr);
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
  ended: {
    readonly exitCode: number | null;
    readonly signalCode: NodeJS.Signals | number | string | null;
  },
  stdout: string,
  stderr: string
) {
  const how =
    ended.signalCode === null
      ? `exited ${ended.exitCode}`
      : `was killed by signal ${ended.signalCode}`;
  const out = stdout === "" || stdout.endsWith("\n") ? stdout : `${stdout}\n`;
  return Object.assign(
    new Error(`go ${args.join(" ")} in ${command.cwd} ${how}:\n${out}--- standard error ---\n${stderr}`),
    { stderr }
  );
}
