import { existsSync, mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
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
  const [out] = await Promise.all([
    new Response(child.stdout).arrayBuffer(),
    teeErrors(),
    child.exited,
  ]);
  const stdout = Buffer.from(out).toString("utf8");
  if (child.exitCode !== 0) {
    throw failure(args, command, child, stdout, Buffer.concat(errors).toString());
  }
  return stdout;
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
    const ended = join(scratch, "signal");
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
        ended,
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
    const signal = existsSync(ended) ? readFileSync(ended, "utf8") : "";
    return signal === ""
      ? { exitCode: run.exitCode, signalCode: null, stdout, stderr }
      : { exitCode: null, signalCode: signal, stdout, stderr };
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
