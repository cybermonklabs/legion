import { captureCommand } from "../../../skills/owner-proxy/scripts/lib/commands.ts";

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

export const CTX_READ_TIMEOUT_MS = 60_000;

export function spawnCtx(server: string, bin = "ctx"): RunCtx {
  return async (args, options) => {
    const env: Record<string, string | undefined> = { ...process.env, CTX_SERVER: server };
    if (options.session === undefined) delete env.CTX_SESSION;
    else env.CTX_SESSION = options.session;
    return captureCommand([bin, ...args], { ...options, env });
  };
}
