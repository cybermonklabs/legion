import type { DispatchRefusal } from "./dispatch-visible-write.ts";
import { checkWakeDeadline, remainingWakeMs, wakeDeadlineSignal } from "./wake-deadline.ts";

export interface CommandResult {
  code: number | null;
  stdout: string;
  stderr: string;
  timedOut: boolean;
  writeCancelled?: true;
  dispatchPostOmitted?: boolean;
  dispatchRefusal?: DispatchRefusal;
  envoyStubbed?: true;
}

export interface ProcessOptions {
  timeoutMs: number;
  cwd?: string;
  env?: Record<string, string | undefined>;
  stdin?: string;
}

export async function collectProcess(
  cmd: string[],
  options: ProcessOptions
): Promise<CommandResult> {
  checkWakeDeadline();
  const spawn = () =>
    Bun.spawn({
      cmd,
      cwd: options.cwd,
      env: options.env,
      stdin: options.stdin === undefined ? "ignore" : new Blob([options.stdin]),
      stdout: "pipe",
      stderr: "pipe",
    });
  let child: ReturnType<typeof spawn>;
  try {
    child = spawn();
  } catch (error) {
    const why = error instanceof Error ? error.message : String(error);
    return { code: 127, stdout: "", stderr: `${cmd[0]} could not start: ${why}`, timedOut: false };
  }
  const stdoutReader = child.stdout.getReader();
  const stderrReader = child.stderr.getReader();
  const stdout: Uint8Array[] = [];
  const stderr: Uint8Array[] = [];
  const drain = async (reader: ReadableStreamDefaultReader<Uint8Array>, chunks: Uint8Array[]) => {
    while (true) {
      const part = await reader.read();
      if (part.done) return;
      chunks.push(part.value);
    }
  };
  const finished = Promise.all([
    drain(stdoutReader, stdout),
    drain(stderrReader, stderr),
    child.exited,
  ]);
  const limit = Promise.withResolvers<null>();
  const end = wakeDeadlineSignal();
  const onExpiry = () => limit.resolve(null);
  end?.addEventListener("abort", onExpiry, { once: true });
  const timer = setTimeout(onExpiry, Math.min(options.timeoutMs, Math.ceil(remainingWakeMs())));
  try {
    const done = await Promise.race([finished, limit.promise]);
    if (done === null) {
      child.kill("SIGKILL");
      await Promise.all([stdoutReader.cancel(), stderrReader.cancel(), child.exited]);
    }
    checkWakeDeadline();
    return {
      code: done === null ? null : done[2],
      stdout: Buffer.concat(stdout).toString("utf8"),
      stderr: Buffer.concat(stderr).toString("utf8"),
      timedOut: done === null,
    };
  } finally {
    end?.removeEventListener("abort", onExpiry);
    clearTimeout(timer);
  }
}
