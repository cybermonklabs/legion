import { join } from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { settled } from "@legion/test-fixtures/wait";

export async function runReportingProcess(options: {
  readonly script: string;
  readonly args: readonly string[];
  readonly marker: string;
  readonly what: string;
  readonly env?: Record<string, string | undefined>;
  readonly cwd?: string;
}): Promise<unknown> {
  const started = Bun.spawn(
    [
      process.execPath,
      "--preload",
      join(import.meta.dir, "..", "scripts", "role-takeover", "host-stub.ts"),
      join(import.meta.dir, options.script),
      ...options.args,
    ],
    {
      stdout: "pipe",
      stderr: "pipe",
      ...(options.cwd === undefined ? {} : { cwd: options.cwd }),
      ...(options.env === undefined ? {} : { env: { ...options.env, ...bunCacheOff } }),
    }
  );
  let read: [string, string, number];
  try {
    read = await settled(
      `${options.what} to report and exit`,
      Promise.all([
        new Response(started.stdout).text(),
        new Response(started.stderr).text(),
        started.exited,
      ])
    );
  } catch (error) {
    started.kill("SIGKILL");
    throw error;
  }
  const [stdout, stderr, exitCode] = read;
  const line = stdout.split("\n").find((entry) => entry.startsWith(options.marker));
  if (exitCode !== 0 || line === undefined) {
    throw new Error(`${options.what} reported nothing (exit ${exitCode}): ${stderr}`);
  }
  return JSON.parse(line.slice(options.marker.length));
}
