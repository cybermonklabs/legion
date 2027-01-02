import { captureCommand, dispatchApiAnswer } from "./commands.ts";
import { requireDispatchReadAnswer } from "./judge-read-failures.ts";
import { timestampMicros } from "./timestamp.ts";
import { checkWakeDeadline, WakeDeadlineExceeded } from "./wake-deadline.ts";

export interface DispatchListResponse {
  body: unknown;
  headers: Headers;
}

export type DispatchListGet = (path: string, asOf?: string) => Promise<DispatchListResponse>;

export type DispatchProofScope = {
  issue?: string;
  artifact?: string;
  project?: readonly string[];
  waitingOn?: string;
  ids?: readonly number[];
  types?: readonly string[];
};

export class DispatchListReadError extends Error {
  constructor(
    readonly path: string,
    readonly scope: DispatchProofScope,
    readonly asOf: string | undefined,
    cause: unknown
  ) {
    super(`${path}: ${cause instanceof Error ? cause.message : String(cause)}`, { cause });
  }
}

export class DispatchHistoricalCliReadError extends Error {
  constructor(
    readonly path: string,
    readonly asOf: string
  ) {
    super(`The Dispatch CLI cannot attest the historical read ${path} at ${asOf}`);
  }
}

export interface CliDispatchListOptions extends Omit<Parameters<typeof captureCommand>[1], "stdin"> {
  command?: readonly string[];
}

export function cliDispatchListGet({
  command = ["dispatch", "api"],
  ...options
}: CliDispatchListOptions): DispatchListGet {
  return async (path, asOf) => {
    if (asOf !== undefined) throw new DispatchHistoricalCliReadError(path, asOf);
    const result = await captureCommand([...command, "--path", path], options);
    if (result.timedOut) throw new Error(`Dispatch read timed out: ${path}`);
    const answer = dispatchApiAnswer(result.code, result.stdout, result.stderr);
    return { body: requireDispatchReadAnswer(path, answer), headers: new Headers() };
  };
}

export async function readDispatchList<T>(
  get: DispatchListGet,
  path: string,
  scope: DispatchProofScope,
  asOf: string | undefined,
  decode: (body: unknown, headers: Headers) => T
): Promise<{ value: T; headers: Headers }> {
  checkWakeDeadline();
  try {
    const { body, headers } = await get(path, asOf);
    checkWakeDeadline();
    if (asOf !== undefined) {
      const cut = timestampMicros(asOf);
      if (cut === undefined || cut !== timestampMicros(headers.get("Dispatch-As-Of"))) {
        throw new Error("Dispatch did not attest the requested historical cutoff");
      }
    }
    return { value: decode(body, headers), headers };
  } catch (error) {
    if (error instanceof WakeDeadlineExceeded) throw error;
    throw new DispatchListReadError(path, scope, asOf, error);
  }
}
