export interface CtxResult {
  code: number | null;
  stdout: string;
  stderr: string;
  timedOut: boolean;
}

export type RunCtx = (
  args: readonly string[],
  options: { timeoutMs: number; session?: string; stdin?: string }
) => Promise<CtxResult>;

/** The limit of one ctx read; the server can hold a reader behind a long write. */
export const CTX_READ_TIMEOUT_MS = 60_000;

/**
 * Runs `bin` with `CTX_SERVER=server`, and `CTX_SESSION=session` when given, so a write names
 * the judgement that made it in its commit. A run past its limit is killed and answers at once:
 * a process it started can still hold the output pipes open.
 */
export function spawnCtx(server: string, bin = "ctx"): RunCtx {
  return async (args, options) => {
    const env: Record<string, string | undefined> = { ...process.env, CTX_SERVER: server };
    if (options.session === undefined) delete env.CTX_SESSION;
    else env.CTX_SESSION = options.session;
    const child = Bun.spawn({
      cmd: [bin, ...args],
      env,
      stdin: options.stdin === undefined ? "ignore" : new Blob([options.stdin]),
      stdout: "pipe",
      stderr: "pipe",
    });
    const finished = Promise.all([
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
      child.exited,
    ]);
    const limit = Promise.withResolvers<null>();
    const timer = setTimeout(() => limit.resolve(null), options.timeoutMs);
    try {
      const done = await Promise.race([finished, limit.promise]);
      if (done === null) {
        child.kill("SIGKILL");
        return { code: null, stdout: "", stderr: "", timedOut: true };
      }
      const [stdout, stderr, code] = done;
      return { code, stdout, stderr, timedOut: false };
    } finally {
      clearTimeout(timer);
    }
  };
}
