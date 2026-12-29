import { z } from "zod";
import { outage } from "../../packages/contracts/src/http-status";
import type { ActiveDispatchConfig } from "../../packages/envoy-client/src/dispatch-config";
import {
  DISPATCH_TOOL_DEADLINE_MS,
  DispatchServiceError,
  DispatchWriteLandedError,
  DispatchWriteUnsettledError,
} from "../../packages/envoy-client/src/dispatch-http";
import {
  sessionConfigFile,
  sessionDispatchSettings,
} from "../../packages/envoy-client/src/session-settings";

export const ISSUE_KEY = /^[A-Z][A-Z0-9]*-[1-9][0-9]*$/;

export type Verdict = "pass" | "fail" | "unavailable";

export type Category =
  | "auth"
  | "refused"
  | "transport"
  | "malformed"
  | "not-found"
  | "landed"
  | "unconfirmed"
  | "config";

export const EXIT_CODE = { pass: 0, fail: 1, unavailable: 2 } as const satisfies Record<
  Verdict,
  0 | 1 | 2
>;

export class UsageError extends Error {
  override readonly name = "UsageError";
}

export class HttpStatusError extends Error {
  override readonly name = "HttpStatusError";

  constructor(readonly status: number) {
    super(`HTTP ${status}`);
  }
}

export function errorCategory(error: unknown): Category {
  if (error instanceof z.ZodError) return "malformed";
  if (error instanceof DispatchWriteLandedError) return "landed";
  if (error instanceof DispatchWriteUnsettledError) return "unconfirmed";
  if (!(error instanceof DispatchServiceError || error instanceof HttpStatusError)) {
    return "transport";
  }
  if (outage(error.status)) return "transport";
  if (error.status === 401 || error.status === 403) return "auth";
  if (error.status === 404) return "not-found";
  if (error.status >= 400 && error.status < 500) return "refused";
  return "transport";
}

export const Health = z.looseObject({
  ok: z.boolean(),
  commit: z
    .string()
    .regex(/^[0-9a-f]{7,40}$/)
    .nullable(),
  schema_version: z.int().min(0).nullable(),
});
export type Health = z.infer<typeof Health>;

export async function readJson(
  url: string,
  headers: Record<string, string>,
  accept: (status: number) => boolean,
  deadline: AbortSignal = AbortSignal.timeout(DISPATCH_TOOL_DEADLINE_MS)
): Promise<unknown> {
  const response = await fetch(url, {
    headers: { Accept: "application/json", ...headers },
    signal: deadline,
  });
  if (!accept(response.status)) throw new HttpStatusError(response.status);
  const text = await response.text();
  try {
    return JSON.parse(text);
  } catch {
    return text;
  }
}

export type DispatchConfig = Pick<ActiveDispatchConfig, "url" | "credential">;

export async function resolveDispatch(): Promise<DispatchConfig | null> {
  try {
    const { dispatch } = await sessionDispatchSettings(
      sessionConfigFile("command", process.env),
      process.env,
      { cwd: process.cwd() }
    );
    return dispatch.enabled ? dispatch : null;
  } catch {
    return null;
  }
}

interface HealthRead {
  healthz(): Promise<unknown>;
}

export async function checkBuild(
  dispatch: HealthRead,
  out: (line: string) => void
): Promise<Verdict> {
  let health: Health;
  try {
    health = Health.parse(await dispatch.healthz());
  } catch (error) {
    out(`build unavailable: ${errorCategory(error)}`);
    return "unavailable";
  }
  const schema = health.schema_version ?? "null";
  out(`build commit=${health.commit ?? "null"} schema=${schema} ok=${health.ok}`);
  return "pass";
}

export function overallVerdict(verdicts: readonly Verdict[]): Verdict {
  if (verdicts.includes("unavailable")) return "unavailable";
  if (verdicts.includes("fail")) return "fail";
  return "pass";
}

export type Prelude<Options> =
  | { readonly ready: true; readonly options: Options; readonly config: DispatchConfig }
  | { readonly ready: false; readonly code: number };

export async function readCommandLine<Options>(
  argv: readonly string[],
  parse: (argv: readonly string[]) => Options,
  unavailable: Category
): Promise<Prelude<Options>> {
  let options: Options;
  try {
    options = parse(argv);
  } catch (error) {
    if (!(error instanceof UsageError)) throw error;
    console.error(`usage: ${error.message}`);
    return { ready: false, code: 2 };
  }
  const config = await resolveDispatch();
  if (config === null) {
    console.error(`unavailable: ${unavailable}`);
    return { ready: false, code: 2 };
  }
  return { ready: true, options, config };
}

export async function runScript(
  main: (argv: readonly string[]) => Promise<number>
): Promise<never> {
  let code: number;
  try {
    code = await main(Bun.argv.slice(2));
  } catch (error) {
    console.error(`unavailable: ${errorCategory(error)}`);
    code = 2;
  }
  process.exit(code);
}
